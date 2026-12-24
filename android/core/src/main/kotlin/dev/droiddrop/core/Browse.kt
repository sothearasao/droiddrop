package dev.droiddrop.core

import org.json.JSONObject
import java.io.File
import java.io.InputStream
import java.io.OutputStream
import java.security.MessageDigest

/** One line in a file browser, on either device. */
data class Entry(val name: String, val dir: Boolean, val size: Long, val mtime: Long) {
    fun json(): JSONObject = JSONObject().put("name", name).put("dir", dir).put("size", size).put("mtime", mtime)

    companion object {
        fun of(m: JSONObject) = Entry(m.getString("name"), m.optBoolean("dir"), m.optLong("size"), m.optLong("mtime"))
        /** Folders first, then by name, with 2 before 10. */
        val ORDER: Comparator<Entry> = compareByDescending<Entry> { it.dir }.thenComparator { a, b -> natural(a.name.lowercase(), b.name.lowercase()) }

        private fun natural(a: String, b: String): Int {
            var i = 0
            var j = 0
            while (i < a.length && j < b.length) {
                if (a[i].isDigit() && b[j].isDigit()) {
                    val x = a.substring(i).takeWhile { it.isDigit() }
                    val y = b.substring(j).takeWhile { it.isDigit() }
                    val p = x.trimStart('0')
                    val q = y.trimStart('0')
                    val c = if (p.length != q.length) p.length - q.length else p.compareTo(q)
                    if (c != 0) return c
                    i += x.length
                    j += y.length
                } else {
                    if (a[i] != b[j]) return a[i].compareTo(b[j])
                    i++
                    j++
                }
            }
            return (a.length - i) - (b.length - j)
        }
    }
}

object Browse {
    private val JUNK = setOf(Store.TEMP_DIR, ".thumbnails", ".nomedia")

    fun at(base: File, path: String): File {
        if (path.isEmpty()) return base
        Store.checkPath(path)
        return File(base, path)
    }

    fun list(base: File, path: String): List<Entry> {
        val found = at(base, path).listFiles() ?: throw Refused("This folder cannot be opened")
        return found.filter { !it.name.startsWith(".") }.map(::entry).sortedWith(Entry.ORDER)
    }

    private fun entry(f: File): Entry {
        val dir = f.isDirectory
        return Entry(f.name, dir, if (dir) 0 else f.length(), f.lastModified() / 1000)
    }

    /** Calls [each] for every file at or below [start], with its path from the parent of [start]. */
    fun walk(start: File, each: (String, File) -> Unit) {
        if (!start.exists()) throw Refused("${start.name} is no longer there")
        val parent = start.parentFile ?: start
        // Android's own leftovers, which nobody means to send.
        val junk = { f: File -> f.name in JUNK || f.name.startsWith(".trashed-") || f.name.startsWith(".pending-") }
        start.walkTopDown().onEnter { it == start || !junk(it) }.filter { it.isFile && !junk(it) }.forEach { each(it.relativeTo(parent).path, it) }
    }

    /**
     * Sends [length] bytes from [offset] and their SHA-256. The length was
     * promised already, so if reading fails the rest is zeros and the checksum
     * is spoiled, which makes the other side drop it.
     */
    fun copyOut(open: () -> InputStream, offset: Long, length: Long, out: OutputStream, buf: ByteArray, onBytes: (Long) -> Unit) {
        val digest = MessageDigest.getInstance("SHA-256")
        var good = true
        val input = try {
            open().also { i ->
                var skip = offset
                while (skip > 0) { val n = i.skip(skip); if (n <= 0) { good = false; break }; skip -= n }
            }
        } catch (e: Exception) { good = false; null }
        try {
            var left = length
            while (left > 0) {
                val want = minOf(left, buf.size.toLong()).toInt()
                var n = if (good) try { input!!.read(buf, 0, want) } catch (e: Exception) { -1 } else -1
                if (n <= 0) { good = false; buf.fill(0, 0, want); n = want }
                digest.update(buf, 0, n)
                out.write(buf, 0, n)
                left -= n
                onBytes(n.toLong())
            }
        } finally {
            runCatching { input?.close() }
        }
        val sum = digest.digest()
        if (!good) sum[0] = (sum[0] + 1).toByte()
        out.write(sum)
    }
}
