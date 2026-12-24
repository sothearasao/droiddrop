package dev.droiddrop.core

import org.json.JSONArray
import org.json.JSONObject
import java.io.InputStream
import java.security.SecureRandom

/**
 * What the phone wants from its computers. A computer always connects to the phone, never
 * the other way round, so each computer keeps one request open ("wait") and the
 * phone answers it when there are files to fetch or a question to answer.
 */
class Exchange(private val onChange: () -> Unit = {}) {
    /** A file the computer should fetch. [name] may contain folders. */
    class Offer(val name: String, val size: Long, val mtime: Long, val open: () -> InputStream) {
        val id: String = ByteArray(8).also { SecureRandom().nextBytes(it) }.hex()
    }

    data class MacInfo(
        val key: String, val name: String, val connected: Boolean, val browsing: Boolean,
        val files: Int, val filesDone: Int, val filesFailed: Int, val bytes: Long, val bytesDone: Long,
    ) { val busy: Boolean get() = filesDone + filesFailed < files }

    private class Batch(val number: Int, val offers: List<Offer>)

    private class Ask(val id: Int, val message: JSONObject) { var answer: JSONObject? = null }

    private class Mac(var name: String) {
        val batches = LinkedHashMap<Int, Batch>()
        val offers = HashMap<String, Offer>()
        val asks = ArrayList<Ask>()
        val open = HashMap<Int, Ask>()
        var next = 1
        var waiting = 0
        var turn = 0 // the newest waiting request; an older one belongs to a lost connection
        var lastSeen = 0L
        var browsing = false
        var files = 0
        var done = 0
        var failed = 0
        var bytes = 0L
        var bytesDone = 0L
        val connected get() = waiting > 0 || System.currentTimeMillis() - lastSeen < 5000
    }

    private val lock = Object()
    private val macs = HashMap<String, Mac>()
    private var closed = false

    fun close() = synchronized(lock) { closed = true; lock.notifyAll() }

    fun macs(): List<MacInfo> = synchronized(lock) {
        macs.map { (k, m) -> MacInfo(k, m.name, m.connected, m.browsing, m.files, m.done, m.failed, m.bytes, minOf(m.bytesDone, m.bytes)) }
    }

    fun forget(key: String) { synchronized(lock) { macs.remove(key); lock.notifyAll() }; onChange() }

    // --- The phone's side

    /** Queues files. If the computer is away it gets them when it is back, while the app keeps running. */
    fun send(key: String, name: String, offers: List<Offer>) {
        if (offers.isEmpty()) return
        synchronized(lock) {
            val m = macs.getOrPut(key) { Mac(name) }
            if (m.done + m.failed >= m.files) { m.files = 0; m.done = 0; m.failed = 0; m.bytes = 0; m.bytesDone = 0 }
            for (part in offers.chunked(500)) {
                val b = Batch(m.next++, part)
                m.batches[b.number] = b
                part.forEach { m.offers[it.id] = it }
            }
            m.files += offers.size
            m.bytes += offers.sumOf { it.size }
            lock.notifyAll()
        }
        onChange()
    }

    /** Lists a folder on the computer. Blocks, so not for the main thread. */
    fun list(key: String, path: String): List<Entry> {
        val a = ask(key, JSONObject().put("type", "list").put("path", path)).getJSONArray("entries")
        return List(a.length()) { Entry.of(a.getJSONObject(it)) }.sortedWith(Entry.ORDER)
    }

    /** Asks the computer to send files to this phone. */
    fun fetch(key: String, paths: List<String>) { ask(key, JSONObject().put("type", "send").put("paths", JSONArray(paths))) }

    private fun ask(key: String, message: JSONObject): JSONObject = synchronized(lock) {
        val m = macs[key]?.takeIf { it.connected } ?: throw Refused("Open DroidDrop on your computer to connect")
        val ask = Ask(m.next++, message)
        message.put("ask", ask.id)
        m.asks += ask
        m.open[ask.id] = ask
        lock.notifyAll()
        val end = System.currentTimeMillis() + 20_000
        while (ask.answer == null && !closed) {
            val left = end - System.currentTimeMillis()
            if (left <= 0) break
            lock.wait(left)
        }
        m.open.remove(ask.id)
        m.asks.remove(ask)
        val a = ask.answer ?: throw Refused("Your computer did not answer")
        a.optString("error").takeIf { it.isNotEmpty() }?.let { throw Refused(it) }
        a
    }

    // --- The computer's side

    /** Returns when there is something for the computer, or after a while with nothing. */
    fun await(key: String, name: String, m: JSONObject, maxMs: Long = 40_000): JSONObject {
        val after = m.optInt("after")
        val mac: Mac
        val turn: Int
        synchronized(lock) {
            mac = macs.getOrPut(key) { Mac(name) }.also { it.name = name; it.browsing = m.optBoolean("browse"); it.waiting++ }
            turn = ++mac.turn
            lock.notifyAll()
        }
        onChange()
        try {
            synchronized(lock) {
                val end = System.currentTimeMillis() + maxMs
                while (true) {
                    if (mac.turn != turn) return JSONObject().put("ok", true).put("asks", JSONArray())
                    val asks = JSONArray()
                    mac.asks.forEach { asks.put(it.message) }
                    mac.asks.clear()
                    val batch = mac.batches.values.firstOrNull { it.number > after }
                    val left = end - System.currentTimeMillis()
                    if (asks.length() > 0 || batch != null || left <= 0 || closed) {
                        val out = JSONObject().put("ok", true).put("asks", asks)
                        if (batch != null) {
                            val files = JSONArray()
                            batch.offers.forEach { files.put(JSONObject().put("id", it.id).put("path", it.name).put("size", it.size).put("mtime", it.mtime)) }
                            out.put("batch", batch.number).put("offers", files)
                        }
                        return out
                    }
                    lock.wait(left)
                }
            }
        } finally {
            synchronized(lock) { mac.waiting--; mac.lastSeen = System.currentTimeMillis() }
            onChange()
        }
    }

    fun offer(key: String, id: String): Offer =
        synchronized(lock) { macs[key]?.offers?.get(id) } ?: throw Refused("This file is no longer offered")

    fun moved(key: String, bytes: Long) { synchronized(lock) { macs[key]?.let { it.bytesDone += bytes } } }

    /** The computer is done with a batch. */
    fun got(key: String, m: JSONObject) {
        synchronized(lock) {
            val mac = macs[key] ?: return
            val b = mac.batches.remove(m.getInt("batch")) ?: return
            b.offers.forEach { mac.offers.remove(it.id) }
            val failed = m.optInt("failed").coerceIn(0, b.offers.size)
            mac.failed += failed
            mac.done += b.offers.size - failed
        }
        onChange()
    }

    fun answer(key: String, m: JSONObject) {
        synchronized(lock) { macs[key]?.open?.get(m.getInt("ask"))?.answer = m; lock.notifyAll() }
    }
}
