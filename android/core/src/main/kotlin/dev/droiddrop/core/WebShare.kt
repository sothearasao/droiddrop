package dev.droiddrop.core

import org.json.JSONArray
import org.json.JSONException
import org.json.JSONObject
import java.io.BufferedInputStream
import java.io.BufferedOutputStream
import java.io.EOFException
import java.io.File
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.net.BindException
import java.net.InetSocketAddress
import java.net.ServerSocket
import java.net.Socket
import java.net.URLDecoder
import java.net.URLEncoder
import java.nio.file.Files
import java.security.MessageDigest
import java.security.SecureRandom
import java.util.concurrent.Executors
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.atomic.AtomicInteger
import java.util.zip.Deflater
import java.util.zip.ZipEntry
import java.util.zip.ZipOutputStream

/**
 * A small web site for phones without DroidDrop, such as iPhones. Whoever opens
 * the link becomes a guest. The owner sends files to chosen guests, and guests
 * may send files back once the owner allows it.
 *
 * It is plain HTTP, because no browser accepts a certificate for a local
 * address. The link and each guest's id are unguessable, but on a shared
 * network others could listen in; a hotspot encrypts the air in between.
 */
class WebShare(private val host: String, private val saveTo: () -> File, private val events: Events) {
    interface Events {
        /** Something about the guests changed; read [guests]. */
        fun onChange() {}
        fun onFile(guest: String, file: File) {}
    }

    /** A file to send. [open] must give the content from the start each time. */
    class Item(val name: String, val size: Long, val type: String, val open: () -> InputStream) {
        val id: String = secret(8)
    }

    enum class Permission { NOT_ASKED, ASKING, ALLOWED, DENIED }

    /** What the owner sees of a guest. */
    data class GuestInfo(
        val id: String, val name: String, val online: Boolean, val permission: Permission,
        val askedFiles: Int, val askedBytes: Long,
        val offered: Int, val taken: Int, val sending: Boolean,
        val receivedFiles: Int, val receiving: Boolean, val bytes: Long,
    )

    private class Guest(val id: String, val name: String) {
        val items = LinkedHashMap<String, Item>()
        val taken = HashSet<String>()
        var version = 1
        var permission = Permission.NOT_ASKED
        var askedFiles = 0
        var askedBytes = 0L
        var lastSeen = System.currentTimeMillis()
        var waiting = 0 // open requests
        var downloads = 0
        var uploads = 0
        var received = 0
        var bytes = 0L
    }

    private val token = secret(16)
    private val lock = Object()
    private val guests = LinkedHashMap<String, Guest>()
    private val connections = AtomicInteger()
    private val pool = Executors.newCachedThreadPool { Thread(it, "droiddrop-web").apply { isDaemon = true } }
    @Volatile private var closed = false
    private var server: ServerSocket? = null
    private val page = WebShare::class.java.getResourceAsStream("/dev/droiddrop/core/share.html")!!.use { it.readBytes() }

    val port: Int get() = server?.localPort ?: 0

    fun start(wanted: Int = PORT) {
        val s = ServerSocket()
        s.reuseAddress = true
        try {
            s.bind(InetSocketAddress(wanted), 64)
        } catch (e: BindException) {
            s.bind(InetSocketAddress(0), 64)
        }
        server = s
        pool.execute {
            while (!closed) {
                val c = try { s.accept() } catch (e: IOException) { if (closed || s.isClosed) break else continue }
                if (connections.incrementAndGet() > MAX_CONNECTIONS) { connections.decrementAndGet(); quietly { c.close() }; continue }
                try {
                    pool.execute { try { c.use(::serve) } catch (e: IOException) { /* the guest left */ } finally { connections.decrementAndGet() } }
                } catch (e: RejectedExecutionException) {
                    quietly { c.close() }
                }
            }
        }
    }

    fun stop() {
        closed = true
        quietly { server?.close() }
        synchronized(lock) { guests.clear(); lock.notifyAll() }
        pool.shutdown()
    }

    fun link(address: String) = "http://$address:$port/$token"

    fun guests(): List<GuestInfo> = synchronized(lock) {
        val now = System.currentTimeMillis()
        guests.values.map {
            GuestInfo(it.id, it.name, it.waiting > 0 || now - it.lastSeen < 8000, it.permission, it.askedFiles, it.askedBytes,
                it.items.size, it.taken.size, it.downloads > 0, it.received, it.uploads > 0, it.bytes)
        }
    }

    fun send(guest: String, items: List<Item>) = change(guest) { g -> items.forEach { g.items[it.id] = it }; g.version++ }

    fun answer(guest: String, allow: Boolean) =
        change(guest) { it.permission = if (allow) Permission.ALLOWED else Permission.DENIED; it.version++ }

    fun remove(guest: String) { synchronized(lock) { guests.remove(guest); lock.notifyAll() }; events.onChange() }

    private fun change(id: String, block: (Guest) -> Unit) {
        synchronized(lock) { guests[id]?.let(block); lock.notifyAll() }
        events.onChange()
    }

    // --- HTTP

    private class Request(val method: String, val path: List<String>, val query: Map<String, String>, val headers: Map<String, String>, val body: InputStream) {
        val length = headers["content-length"]?.toLongOrNull() ?: 0
        fun json(): JSONObject {
            if (length !in 1..10_000) throw Stop(400)
            val b = ByteArray(length.toInt())
            var n = 0
            while (n < b.size) { val r = body.read(b, n, b.size - n); if (r < 0) throw EOFException(); n += r }
            return try { JSONObject(String(b)) } catch (e: JSONException) { throw Stop(400) }
        }
    }

    private class Stop(val status: Int) : Exception()

    private fun serve(c: Socket) {
        c.soTimeout = 30_000
        c.tcpNoDelay = true
        val out = BufferedOutputStream(c.getOutputStream(), 64 * 1024)
        try {
            val r = parse(BufferedInputStream(c.getInputStream(), 256 * 1024)) ?: return
            c.soTimeout = 60_000
            route(r, out)
        } catch (e: Stop) {
            val text = if (e.status == 404) "This link has ended. Scan the code on the Android phone again." else "Something went wrong."
            respond(out, e.status, "text/plain; charset=utf-8", text.toByteArray())
        }
        out.flush()
        // Lets the last bytes arrive before the connection closes.
        quietly { c.shutdownOutput(); c.soTimeout = 1000; c.getInputStream().read() }
    }

    private fun parse(input: InputStream): Request? {
        var left = 16 * 1024
        fun line(): String? {
            val b = StringBuilder()
            while (true) {
                val x = input.read()
                if (x < 0 || --left < 0) return null
                if (x == '\n'.code) return b.toString().trimEnd('\r')
                b.append(x.toChar())
            }
        }
        val first = line()?.split(' ') ?: return null
        if (first.size != 3 || !first[2].startsWith("HTTP/1.")) return null
        val headers = HashMap<String, String>()
        while (true) {
            val h = line() ?: return null
            if (h.isEmpty()) break
            headers[h.substringBefore(':').trim().lowercase()] = h.substringAfter(':', "").trim()
        }
        if ("transfer-encoding" in headers) throw Stop(411)
        val path = first[1].substringBefore('?').split('/').filter { it.isNotEmpty() }.map(::decode)
        val query = first[1].substringAfter('?', "").split('&').filter { '=' in it }
            .associate { decode(it.substringBefore('=')) to decode(it.substringAfter('=')) }
        return Request(first[0], path, query, headers, input)
    }

    private fun decode(s: String) = try { URLDecoder.decode(s, "UTF-8") } catch (e: IllegalArgumentException) { throw Stop(400) }

    private fun route(r: Request, out: OutputStream) {
        val p = r.path
        when {
            r.method == "GET" && p.size == 1 && same(p[0], token) ->
                respond(out, 200, "text/html; charset=utf-8", page, "Content-Security-Policy" to
                    "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' blob:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
            r.method == "POST" && p.size == 3 && p[0] == "api" && p[2] == "join" && same(p[1], token) -> join(r, out)
            p.size == 3 && p[0] == "api" -> with(guest(p[1])) {
                when {
                    r.method == "GET" && p[2] == "poll" -> poll(this, r, out)
                    r.method == "POST" && p[2] == "ask" -> ask(this, r, out)
                    r.method == "POST" && p[2] == "file" -> receive(this, r, out)
                    else -> throw Stop(404)
                }
            }
            r.method == "GET" && p.size == 4 && p[0] == "get" -> download(guest(p[1]), p[2], r, out)
            r.method == "GET" && p.size == 3 && p[0] == "zip" -> zip(guest(p[1]), out)
            else -> throw Stop(404)
        }
    }

    private fun guest(id: String) = synchronized(lock) { guests[id] } ?: throw Stop(404)

    private fun join(r: Request, out: OutputStream) {
        val name = r.json().optString("name").filter { !it.isISOControl() }.trim().take(40).ifEmpty { "iPhone" }
        val g = Guest(secret(16), name)
        synchronized(lock) {
            if (guests.size >= MAX_GUESTS) guests.values.firstOrNull { it.waiting == 0 }?.let { guests.remove(it.id) } ?: throw Stop(503)
            guests[g.id] = g
        }
        events.onChange()
        json(out, JSONObject().put("guest", g.id))
    }

    /** Answers when something is new for the guest, or after 20 seconds. */
    private fun poll(g: Guest, r: Request, out: OutputStream) {
        val seen = r.query["v"]?.toIntOrNull() ?: 0
        busy(g) {
            val answer = synchronized(lock) {
                val end = System.currentTimeMillis() + 20_000
                while (g.version <= seen && !closed && guests[g.id] === g) {
                    val left = end - System.currentTimeMillis()
                    if (left <= 0) break
                    lock.wait(left)
                }
                if (guests[g.id] !== g) throw Stop(404)
                val items = JSONArray()
                g.items.values.forEach { items.put(JSONObject().put("id", it.id).put("name", it.name).put("size", it.size).put("type", it.type)) }
                JSONObject().put("v", g.version).put("host", host).put("items", items)
            }
            json(out, answer)
        }
    }

    /** Waits for the owner to allow files from this guest. Asked once per guest. */
    private fun ask(g: Guest, r: Request, out: OutputStream) {
        val m = r.json()
        busy(g) {
            synchronized(lock) {
                if (g.permission != Permission.ALLOWED) {
                    g.permission = Permission.ASKING
                    g.askedFiles = m.optInt("files").coerceIn(1, 100_000)
                    g.askedBytes = m.optLong("bytes").coerceAtLeast(0)
                }
            }
            events.onChange()
            val ok = synchronized(lock) {
                val end = System.currentTimeMillis() + 90_000
                while (g.permission == Permission.ASKING && !closed && guests[g.id] === g) {
                    val left = end - System.currentTimeMillis()
                    if (left <= 0) { g.permission = Permission.NOT_ASKED; break }
                    lock.wait(left)
                }
                g.permission == Permission.ALLOWED
            }
            events.onChange()
            json(out, JSONObject().put("ok", ok))
        }
    }

    private fun receive(g: Guest, r: Request, out: OutputStream) {
        if (synchronized(lock) { g.permission } != Permission.ALLOWED) throw Stop(403)
        val size = r.headers["content-length"]?.toLongOrNull() ?: throw Stop(411)
        val dir = saveTo().apply { mkdirs() }
        if (size < 0) throw Stop(400)
        if (size > dir.usableSpace - 50_000_000) return json(out, JSONObject().put("error", "Not enough space on the phone"), 507)
        val temp = File(File(dir, Store.TEMP_DIR).apply { mkdirs() }, "w" + secret(8))
        busy(g) {
            synchronized(lock) { g.uploads++ }
            events.onChange()
            try {
                temp.outputStream().use { f -> copy(r.body, f, size) { n -> synchronized(lock) { g.bytes += n } } }
                val file = keep(temp, dir, r.query["name"] ?: "")
                synchronized(lock) { g.received++ }
                events.onFile(g.name, file)
                json(out, JSONObject().put("ok", true))
            } finally {
                temp.delete()
                synchronized(lock) { g.uploads-- }
                events.onChange()
            }
        }
    }

    /** Guests never replace a file: a name that is taken gets a number. */
    private fun keep(temp: File, dir: File, asked: String): File {
        val name = fileName(asked)
        val dot = name.lastIndexOf('.').takeIf { it > 0 } ?: name.length
        for (i in 1..10_000) {
            val f = File(dir, if (i == 1) name else name.substring(0, dot) + " ($i)" + name.substring(dot))
            // Reserves the name first, as two guests may send the same one at once.
            val mine = try { f.createNewFile() } catch (e: IOException) { throw Stop(500) }
            if (!mine) continue
            Files.move(temp.toPath(), f.toPath(), java.nio.file.StandardCopyOption.REPLACE_EXISTING)
            return f
        }
        throw Stop(500)
    }

    private fun download(g: Guest, id: String, r: Request, out: OutputStream) {
        val item = synchronized(lock) { g.items[id] } ?: throw Stop(404)
        val preview = r.query["view"] == "1" && item.type in PICTURES
        // Safari asks for ranges when it resumes a download.
        val range = Regex("bytes=(\\d{1,18})-(\\d{0,18})").matchEntire(r.headers["range"] ?: "")
        val from = range?.groupValues?.get(1)?.toLong() ?: 0
        val to = minOf(range?.groupValues?.get(2)?.toLongOrNull() ?: Long.MAX_VALUE, item.size - 1)
        if (range != null && (from >= item.size || to < from)) throw Stop(416)
        val length = if (item.size == 0L) 0 else to - from + 1
        val input = try { item.open() } catch (e: Exception) { throw Stop(410) } // no longer readable
        input.use {
            var skip = from
            while (skip > 0) { val n = it.skip(skip); if (n <= 0) throw Stop(410); skip -= n }
            sending(g, out) { o ->
                val how = if (preview) "inline" else "attachment; filename*=UTF-8''" + encode(item.name)
                head(o, if (range != null) 206 else 200, if (preview) item.type else "application/octet-stream", length,
                    "Accept-Ranges" to "bytes", "Content-Disposition" to how,
                    *(if (range != null) arrayOf("Content-Range" to "bytes $from-$to/${item.size}") else emptyArray()))
                copy(it, o, length) { n -> if (!preview) synchronized(lock) { g.bytes += n } }
                o.flush()
                if (!preview && from + length >= item.size) synchronized(lock) { g.taken += id }
            }
        }
    }

    /** All files in one zip, since an iPhone asks about every single download. */
    private fun zip(g: Guest, out: OutputStream) {
        val items = synchronized(lock) { g.items.values.toList() }
        if (items.isEmpty()) throw Stop(404)
        sending(g, out) { o ->
            head(o, 200, "application/zip", null, "Content-Disposition" to "attachment; filename=\"DroidDrop.zip\"")
            val z = ZipOutputStream(o)
            z.setLevel(Deflater.NO_COMPRESSION)
            val used = HashSet<String>()
            for (i in items) {
                val name = fileName(i.name)
                val dot = name.lastIndexOf('.').takeIf { it > 0 } ?: name.length
                var unique = name
                var n = 2
                while (!used.add(unique.lowercase())) unique = name.substring(0, dot) + " (${n++})" + name.substring(dot)
                z.putNextEntry(ZipEntry(unique))
                i.open().use { input -> copy(input, z, i.size) { b -> synchronized(lock) { g.bytes += b } } }
                z.closeEntry()
                synchronized(lock) { g.taken += i.id }
            }
            z.finish()
            o.flush()
        }
    }

    private fun sending(g: Guest, out: OutputStream, block: (OutputStream) -> Unit) = busy(g) {
        synchronized(lock) { g.downloads++ }
        events.onChange()
        try {
            block(out)
        } finally {
            synchronized(lock) { g.downloads-- }
            events.onChange()
        }
    }

    private inline fun busy(g: Guest, block: () -> Unit) {
        synchronized(lock) { g.waiting++ }
        try {
            block()
        } finally {
            synchronized(lock) { g.waiting--; g.lastSeen = System.currentTimeMillis() }
        }
    }

    private fun copy(input: InputStream, out: OutputStream, size: Long, count: (Int) -> Unit) {
        val buf = ByteArray(256 * 1024)
        var left = size
        while (left > 0) {
            val n = input.read(buf, 0, minOf(left, buf.size.toLong()).toInt())
            if (n < 0) throw EOFException()
            out.write(buf, 0, n)
            left -= n
            count(n)
        }
    }

    private fun json(out: OutputStream, m: JSONObject, status: Int = 200) = respond(out, status, "application/json", m.toString().toByteArray())

    private fun respond(out: OutputStream, status: Int, type: String, body: ByteArray, vararg more: Pair<String, String>) {
        head(out, status, type, body.size.toLong(), *more)
        out.write(body)
    }

    private fun head(out: OutputStream, status: Int, type: String, length: Long?, vararg more: Pair<String, String>) {
        val h = StringBuilder("HTTP/1.1 $status ${if (status < 300) "OK" else "Error"}\r\n")
        h.append("Content-Type: $type\r\nConnection: close\r\nCache-Control: no-store\r\nReferrer-Policy: no-referrer\r\nX-Content-Type-Options: nosniff\r\n")
        if (length != null) h.append("Content-Length: $length\r\n")
        more.forEach { (k, v) -> h.append("$k: $v\r\n") }
        out.write(h.append("\r\n").toString().toByteArray(Charsets.ISO_8859_1))
    }

    private inline fun quietly(block: () -> Unit) { try { block() } catch (e: IOException) { /* closing anyway */ } }

    private fun same(a: String, b: String) = MessageDigest.isEqual(a.toByteArray(), b.toByteArray())

    companion object {
        const val PORT = 47480
        private const val MAX_GUESTS = 30
        private const val MAX_CONNECTIONS = 100
        private val PICTURES = setOf("image/jpeg", "image/png", "image/gif", "image/webp", "image/heic", "image/heif")

        private fun encode(s: String) = URLEncoder.encode(s, "UTF-8").replace("+", "%20").replace("*", "%2A")

        private fun secret(bytes: Int) = ByteArray(bytes).also { SecureRandom().nextBytes(it) }.hex()

        /** Makes a name from outside safe: no folders, hidden files or characters Android refuses. */
        fun fileName(asked: String): String {
            val wide = mapOf('"' to '＂', '*' to '＊', ':' to '：', '<' to '＜', '>' to '＞', '?' to '？', '\\' to '＼', '|' to '｜', '/' to '／')
            val clean = asked.filter { !it.isISOControl() }.map { wide[it] ?: it }.joinToString("").trim().trimStart('.')
            if (clean.isEmpty()) return "File"
            if (clean.toByteArray().size <= 200) return clean
            val end = clean.substringAfterLast('.', "").takeIf { it.length in 1..10 }?.let { ".$it" } ?: ""
            var stem = clean.removeSuffix(end)
            while ((stem + end).toByteArray().size > 200) stem = stem.dropLast(if (stem.last().isLowSurrogate()) 2 else 1)
            return stem + end
        }
    }
}
