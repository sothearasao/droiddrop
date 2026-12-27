package dev.droiddrop.core

import org.json.JSONArray
import org.json.JSONException
import org.json.JSONObject
import java.io.BufferedInputStream
import java.io.BufferedOutputStream
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.File
import java.io.IOException
import java.net.BindException
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.InetSocketAddress
import java.net.Socket
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors
import javax.net.ssl.SSLServerSocket
import javax.net.ssl.SSLSocket

/**
 * Where files may go: [default] unless the computer picks a folder inside [shared],
 * which is null when the app may not write there.
 */
class Places(val default: File, val shared: File?)

/** Listens for computers and stores what they send. See docs/protocol.md. */
class Receiver(
    private val name: String,
    private val identity: Identity,
    private val macs: PairedMacs,
    val pairing: Pairing,
    private val places: () -> Places,
    private val events: Events,
    val exchange: Exchange = Exchange(),
) {
    interface Events {
        fun onConnections(count: Int) {}
        fun onBytes(count: Long) {}
        fun onFile(file: File) {}
        /** The file a connection is receiving now, or null once that connection is gone. */
        fun onReceiving(connection: Any, path: String?) {}
        fun onRefused(path: String, reason: String) {}
        fun onPaired(mac: String) {}
    }

    @Volatile private var closed = false
    private var server: SSLServerSocket? = null
    private var udp: DatagramSocket? = null
    private val pool = Executors.newCachedThreadPool { r -> Thread(r, "droiddrop").apply { isDaemon = true } }
    private val open = ConcurrentHashMap.newKeySet<Socket>()
    private val sessions = ConcurrentHashMap.newKeySet<Socket>()
    private val stores = ConcurrentHashMap<String, Store>()

    /** Starts listening and returns the port in use. */
    fun start(port: Int = PORT, discoveryPort: Int = DISCOVERY_PORT): Int {
        val s = identity.sslContext().serverSocketFactory.createServerSocket() as SSLServerSocket
        s.enabledProtocols = arrayOf("TLSv1.3")
        s.reuseAddress = true
        try {
            s.bind(InetSocketAddress(port), 64)
        } catch (e: BindException) {
            s.bind(InetSocketAddress(0), 64)
        }
        server = s
        pool.execute { acceptLoop(s) }
        // Without discovery the computer can still connect by address.
        runCatching {
            val u = DatagramSocket(null as java.net.SocketAddress?).apply {
                reuseAddress = true
                bind(InetSocketAddress("0.0.0.0", discoveryPort))
            }
            udp = u
            pool.execute { discoveryLoop(u, s.localPort) }
        }
        return s.localPort
    }

    fun stop() {
        closed = true
        exchange.close()
        runCatching { server?.close() }
        runCatching { udp?.close() }
        // Closing a TLS socket sends a goodbye, and Android forbids network use on the main thread.
        val toClose = open.toList()
        Thread { toClose.forEach { runCatching { it.close() } } }.start()
        pool.shutdown()
    }

    private fun acceptLoop(s: SSLServerSocket) {
        while (!closed) {
            val sock = try {
                s.accept() as SSLSocket
            } catch (e: IOException) {
                if (closed || s.isClosed) return
                Thread.sleep(100)
                continue
            }
            if (open.size >= MAX_CONNECTIONS) {
                closeRaw(sock)
                continue
            }
            open.add(sock)
            try {
                pool.execute { serve(sock) }
            } catch (e: java.util.concurrent.RejectedExecutionException) {
                closeRaw(sock)
            }
        }
    }

    private fun closeRaw(s: Socket) { runCatching { s.close() } }

    private fun discoveryLoop(u: DatagramSocket, port: Int) {
        val answer = JSONObject().put("id", identity.id).put("name", name).put("port", port).toString().toByteArray()
        val p = DatagramPacket(ByteArray(64), 64)
        while (!closed) {
            try {
                p.length = 64
                u.receive(p)
                if (String(p.data, 0, p.length) == PROBE) u.send(DatagramPacket(answer, answer.size, p.socketAddress))
            } catch (e: IOException) {
                if (closed || u.isClosed) return
                Thread.sleep(100)
            }
        }
    }

    private fun serve(sock: SSLSocket) {
        try {
            sock.soTimeout = 15_000 // strangers do not get to hold a connection open
            sock.tcpNoDelay = true
            sock.startHandshake()
            val input = DataInputStream(BufferedInputStream(sock.inputStream, 256 * 1024))
            val output = DataOutputStream(BufferedOutputStream(sock.outputStream, 64 * 1024))
            val hello = read(input, 64 * 1024)
            when (hello.optString("type")) {
                "pair" -> reply(output, answer { pair(hello) })
                "session" -> {
                    val mac = macs.find(hello.optString("token"))
                    if (mac == null) {
                        reply(output, refusal("This computer is not paired with the phone"))
                    } else {
                        sessions.add(sock)
                        events.onConnections(sessions.size)
                        // An idle computer is waiting on its other connections. It reconnects if this is too short.
                        sock.soTimeout = 15 * 60_000
                        session(input, output, hello.optString("dest"), mac)
                    }
                }
            }
            output.flush()
        } catch (e: IOException) {
            // The computer went away. It reconnects and resends by itself.
        } catch (e: JSONException) {
            // Not a DroidDrop client.
        } finally {
            open.remove(sock)
            if (sessions.remove(sock)) events.onConnections(sessions.size)
            closeRaw(sock)
        }
    }

    private fun pair(m: JSONObject): JSONObject {
        val proof = try {
            pairing.accept(m.getString("nonce").unhex(), m.getString("proof").unhex())
        } catch (e: IllegalArgumentException) {
            throw Refused("Bad pairing request")
        } ?: throw Refused("Wrong code")
        val mac = m.optString("name").filter { !it.isISOControl() }.take(64).ifBlank { "Computer" }
        val token = macs.add(mac)
        events.onPaired(mac)
        return ok().put("proof", proof.hex()).put("token", token)
    }

    private fun shared(places: Places, path: String): File {
        val base = places.shared
            ?: throw Refused("To choose a folder, open DroidDrop on the phone and allow access to all files")
        if (path.isEmpty()) return base
        Store.checkPath(path)
        return File(base, path)
    }

    private fun session(input: DataInputStream, output: DataOutputStream, dest: String, mac: PairedMacs.PairedMac) {
        val places = places()
        val dir = try {
            if (dest.isEmpty()) places.default else shared(places, dest).also {
                if (!it.isDirectory && !it.mkdirs() && !it.isDirectory) throw Refused("Could not create the folder $dest")
            }
        } catch (e: Refused) {
            reply(output, refusal(e.message ?: "Refused"))
            output.flush()
            return
        }
        // Partial files stay in the default folder, so none are left in folders the user picks.
        val temp = File(places.default, Store.TEMP_DIR)
        val store = stores.computeIfAbsent(dir.path + "\n" + temp.path) { Store(dir, temp, events::onFile) }
        val buf = ByteArray(256 * 1024)
        try {
            BlockInput(input).use { requests(input, output, places, dir, store, buf, it, mac) }
        } finally {
            events.onReceiving(input, null)
        }
    }

    private fun requests(
        input: DataInputStream, output: DataOutputStream, places: Places, dir: File, store: Store, buf: ByteArray, blocks: BlockInput, mac: PairedMacs.PairedMac,
    ) {
        val key = mac.tokenHash
        reply(output, ok().put("free", dir.usableSpace).put("version", 5))
        output.flush()
        var flushed = System.nanoTime()
        while (!closed) {
            val m = read(input, MAX_FRAME)
            if (macs.all().none { it.tokenHash == key }) return // removed on the phone meanwhile
            val path = m.optString("path")
            val answer = when (m.optString("type")) {
                "check" -> answer { check(store, m.getJSONArray("files")) }
                "list" -> answer { list(places, path) }
                "hash" -> answer { hash(store, m.getJSONArray("files"), buf) }
                "ls" -> answer { ls(places, path) }
                "tree" -> { tree(places, path, output); continue }
                "get", "take" -> {
                    give(m, places, key, output, buf)
                    if (input.available() == 0) output.flush()
                    continue
                }
                "wait" -> {
                    output.flush()
                    exchange.await(key, mac.name, m)
                }
                "got" -> { exchange.got(key, m); ok() }
                "answer" -> { exchange.answer(key, m); ok() }
                "mkdir" -> answer { store.mkdir(path); ok() }
                "file" -> {
                    val c = Store.Chunk(path, m.getLong("size"), m.getLong("mtime"), m.getInt("index"), m.getLong("offset"), m.getLong("length"))
                    if (c.length < 0) return
                    events.onReceiving(input, path)
                    val body = if (m.optBoolean("blocks")) blocks else input
                    answer { store.receive(c, input, buf, body, events::onBytes); ok() }
                }
                else -> return
            }
            if (!answer.getBoolean("ok")) events.onRefused(path, answer.getString("error"))
            reply(output, answer)
            // While more requests are already waiting, let answers collect, but not for long: until it has an
            // answer, the computer has to send a piece again if the connection drops.
            if (input.available() == 0 || m.optLong("length") >= PROMPT || System.nanoTime() - flushed > 1_000_000_000) {
                output.flush()
                flushed = System.nanoTime()
            }
        }
    }

    private fun list(places: Places, path: String): JSONObject {
        val dir = shared(places, path)
        val found = dir.listFiles() ?: throw Refused("Could not open this folder")
        val names = found.filter { it.isDirectory && !it.name.startsWith(".") }.map { it.name }
        return ok().put("folders", JSONArray(names.sortedBy { it.lowercase() }))
    }

    private fun ls(places: Places, path: String): JSONObject {
        val out = JSONArray()
        Browse.list(shared(places, ""), path).forEach { out.put(it.json()) }
        val disk = shared(places, "")
        return ok().put("entries", out).put("free", disk.usableSpace).put("total", disk.totalSpace)
    }

    /** Lists every file below a path, in as many frames as it takes. */
    private fun tree(places: Places, path: String, output: DataOutputStream) {
        var part = JSONArray()
        try {
            if (path.isEmpty()) throw Refused("Choose a file or folder")
            Browse.walk(Browse.at(shared(places, ""), path)) { rel, f ->
                part.put(JSONObject().put("path", rel).put("size", f.length()).put("mtime", f.lastModified() / 1000))
                if (part.length() == 1000) {
                    reply(output, ok().put("offers", part).put("more", true))
                    part = JSONArray()
                }
            }
            reply(output, ok().put("offers", part))
        } catch (e: Refused) {
            reply(output, refusal(e.message ?: "Refused"))
        }
        output.flush()
    }

    /** Sends part of a file: one named by the computer, or one the owner offered. */
    private fun give(m: JSONObject, places: Places, key: String, output: DataOutputStream, buf: ByteArray) {
        val offset = m.getLong("offset")
        val length = m.getLong("length")
        val offered = m.getString("type") == "take"
        val open: () -> java.io.InputStream
        try {
            val size: Long
            if (offered) {
                val o = exchange.offer(key, m.getString("id"))
                size = o.size
                open = o.open
            } else {
                val f = Browse.at(shared(places, ""), m.getString("path"))
                if (!f.isFile || f.length() != m.getLong("size")) throw Refused("Changed or removed on the phone")
                size = f.length()
                open = { f.inputStream() }
            }
            if (offset < 0 || length < 0 || offset > size - length) throw Refused("Bad request")
        } catch (e: Refused) {
            return reply(output, refusal(e.message ?: "Refused"))
        }
        reply(output, ok())
        Browse.copyOut(open, offset, length, output, buf) { if (offered) exchange.moved(key, it) }
    }

    private fun hash(store: Store, files: JSONArray, buf: ByteArray): JSONObject {
        val out = JSONArray()
        for (i in 0 until files.length()) files.getJSONObject(i).run {
            out.put(store.hash(getString("path"), getLong("size"), getLong("offset"), getLong("length"), buf))
        }
        return ok().put("hashes", out)
    }

    private fun check(store: Store, files: JSONArray): JSONObject {
        val out = JSONArray()
        for (i in 0 until files.length()) {
            val f = files.getJSONObject(i)
            // An unsafe name is refused when the file itself is sent, so the
            // other files in this list are not held up by it.
            val chunks = try {
                store.missing(f.getString("path"), f.getLong("size"), f.getLong("mtime"))
            } catch (e: Refused) {
                emptyList()
            }
            out.put(JSONObject().put("state", if (chunks == null) "done" else "need").put("chunks", JSONArray(chunks ?: emptyList<Int>())))
        }
        return ok().put("files", out)
    }

    private inline fun answer(block: () -> JSONObject): JSONObject =
        try { block() } catch (e: Refused) { refusal(e.message ?: "Refused") }

    private fun ok() = JSONObject().put("ok", true)
    private fun refusal(why: String) = JSONObject().put("ok", false).put("error", why)

    private fun read(input: DataInputStream, max: Int): JSONObject {
        val n = input.readInt()
        if (n < 0 || n > max) throw IOException("bad frame")
        return JSONObject(String(ByteArray(n).also { input.readFully(it) }, Charsets.UTF_8))
    }

    private fun reply(output: DataOutputStream, m: JSONObject) {
        val b = m.toString().toByteArray()
        output.writeInt(b.size)
        output.write(b)
    }

    companion object {
        const val PORT = 47474
        const val DISCOVERY_PORT = 47475
        const val PROBE = "DROIDDROP1?"
        private const val MAX_FRAME = 4 shl 20
        /** Pieces at least this large are answered at once. */
        private const val PROMPT = 1 shl 20
        private const val MAX_CONNECTIONS = 40
    }
}
