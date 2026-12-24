package dev.droiddrop.core

import java.io.File
import java.io.IOException
import java.io.InputStream
import java.io.RandomAccessFile
import java.nio.file.Files
import java.nio.file.StandardCopyOption
import java.security.MessageDigest
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicLong
import kotlin.math.abs

/**
 * Writes incoming files below [root]. Files appear under their real name only
 * once complete; until then they are in [temp], on the same storage.
 */
class Store(
    val root: File,
    private val temp: File = File(root, TEMP_DIR),
    private val onFile: (File) -> Unit = {},
) {
    data class Chunk(val path: String, val size: Long, val mtime: Long, val index: Int, val offset: Long, val length: Long)

    private class Partial(val data: File, val log: File, val total: Int) {
        val have = HashSet<Int>()
        var finished = false
    }

    private val partials = ConcurrentHashMap<String, Partial>()
    private val knownDirs = ConcurrentHashMap.newKeySet<String>()

    init {
        temp.mkdirs()
        runCatching { File(temp, ".nomedia").createNewFile() }
        // Partial files are kept a week so an interrupted transfer can go on.
        val old = System.currentTimeMillis() - 7 * 86_400_000L
        temp.listFiles()?.forEach { if (it.name != ".nomedia" && it.lastModified() < old) it.delete() }
    }

    /** Null if the file is complete; otherwise the chunks already here. */
    fun missing(path: String, size: Long, mtime: Long): List<Int>? {
        if (isComplete(resolve(path), size, mtime)) return null
        if (size <= SPLIT_ABOVE) return emptyList()
        val p = partial(path, size, mtime)
        return synchronized(p) { p.have.sorted() }
    }

    /** SHA-256 of part of a file, or "" if the file is missing or not [size] long. */
    fun hash(path: String, size: Long, offset: Long, length: Long, buf: ByteArray): String {
        val f = resolve(path)
        if (!f.isFile || f.length() != size || offset < 0 || length < 0 || offset > size - length) return ""
        val digest = MessageDigest.getInstance("SHA-256")
        try {
            RandomAccessFile(f, "r").use {
                it.seek(offset)
                var left = length
                while (left > 0) {
                    val n = it.read(buf, 0, minOf(left, buf.size.toLong()).toInt())
                    if (n < 0) return ""
                    digest.update(buf, 0, n)
                    left -= n
                }
            }
        } catch (e: IOException) {
            return "" // unreadable counts as damaged, so the computer sends it again
        }
        return digest.digest().hex()
    }

    fun mkdir(path: String) {
        val dir = resolve(path)
        if (!dir.isDirectory && !dir.mkdirs() && !dir.isDirectory) throw Refused("Could not create folder $path")
    }

    /**
     * Reads the chunk and its checksum from [input] and stores it. It always
     * consumes exactly the promised bytes, even when it throws [Refused], so
     * the connection stays usable. The data itself is read from [body].
     */
    fun receive(c: Chunk, input: InputStream, buf: ByteArray, body: InputStream = input, onBytes: (Long) -> Unit) {
        var problem: Exception? = null
        var out: RandomAccessFile? = null
        var file: File? = null
        var part: Partial? = null
        var target: File? = null
        try {
            validate(c)
            target = resolve(c.path)
            if (c.size > SPLIT_ABOVE) {
                part = partial(c.path, c.size, c.mtime)
                file = part.data
            } else {
                file = File(temp, "t" + counter.incrementAndGet())
            }
            out = RandomAccessFile(file, "rw")
            out.seek(c.offset)
        } catch (e: Exception) {
            problem = e
        }
        val digest = MessageDigest.getInstance("SHA-256")
        try {
            var left = c.length
            while (left > 0) {
                val n = body.read(buf, 0, minOf(left, buf.size.toLong()).toInt())
                if (n < 0) throw java.io.EOFException()
                digest.update(buf, 0, n)
                if (problem == null) try {
                    out!!.write(buf, 0, n)
                } catch (e: IOException) {
                    problem = e
                }
                left -= n
                onBytes(n.toLong())
            }
            val sum = ByteArray(32)
            java.io.DataInputStream(input).readFully(sum)
            if (problem == null && !MessageDigest.isEqual(sum, digest.digest())) {
                problem = Refused("Arrived damaged; send it again")
            }
            try { out?.close() } catch (e: IOException) { problem = problem ?: e }
            if (problem == null) try {
                if (part != null) finishChunk(part, c, target!!) else publish(file!!, target!!, c.mtime)
            } catch (e: IOException) {
                problem = e
            }
        } finally {
            runCatching { out?.close() }
            if (part == null) file?.delete() // already renamed if all went well
        }
        problem?.let { throw it as? Refused ?: Refused(it.message ?: "Could not save the file") }
    }

    private fun validate(c: Chunk) {
        val whole = c.index == 0 && c.offset == 0L && c.length == c.size
        val piece = c.size > SPLIT_ABOVE && c.index >= 0 && c.offset == c.index * CHUNK_SIZE &&
            c.offset < c.size && c.length == minOf(CHUNK_SIZE, c.size - c.offset)
        if (!(if (c.size > SPLIT_ABOVE) piece else whole)) throw Refused("Bad file request")
    }

    private fun finishChunk(p: Partial, c: Chunk, target: File) {
        synchronized(p) {
            // After a reconnection a chunk can arrive twice. If the file was completed
            // meanwhile, writing the same bytes again only disturbed its date.
            if (p.finished) {
                target.setLastModified(c.mtime * 1000)
                return
            }
            if (p.have.add(c.index)) p.log.appendText("${c.index}\n")
            if (p.have.size == p.total) {
                publish(p.data, target, c.mtime)
                p.finished = true
                p.log.delete()
                partials.remove(p.data.name)
            }
        }
    }

    private fun partial(path: String, size: Long, mtime: Long): Partial {
        val name = "p" + MessageDigest.getInstance("SHA-256").digest("$size|$mtime|${root.path}/$path".toByteArray()).hex()
        return partials.computeIfAbsent(name) {
            val p = Partial(File(temp, name), File(temp, "$name.log"), ((size + CHUNK_SIZE - 1) / CHUNK_SIZE).toInt())
            if (p.data.exists() && p.log.exists()) {
                p.log.readLines().mapNotNullTo(p.have) { l -> l.toIntOrNull()?.takeIf { it in 0 until p.total } }
            } else {
                p.log.delete()
            }
            p
        }
    }

    private fun publish(from: File, to: File, mtime: Long) {
        val parent = to.parentFile!!
        if (knownDirs.add(parent.path)) parent.mkdirs()
        from.setLastModified(mtime * 1000)
        try {
            move(from, to)
        } catch (e: java.nio.file.NoSuchFileException) { // the folder was deleted meanwhile
            parent.mkdirs()
            move(from, to)
        }
        onFile(to)
    }

    private fun move(from: File, to: File) {
        if (to.isDirectory) throw Refused("A folder with this name already exists")
        Files.move(from.toPath(), to.toPath(), StandardCopyOption.REPLACE_EXISTING, StandardCopyOption.ATOMIC_MOVE)
    }

    private fun isComplete(f: File, size: Long, mtime: Long) =
        f.isFile && f.length() == size && abs(f.lastModified() / 1000 - mtime) <= 2

    private fun resolve(path: String): File {
        checkPath(path)
        return File(root, path)
    }

    companion object {
        // Shared, because stores for different folders use the same temp folder.
        private val counter = AtomicLong(System.nanoTime())

        fun checkPath(path: String) {
            if (path.split('/').any { it.isEmpty() || it == "." || it == ".." || '\u0000' in it || it.equals(TEMP_DIR, true) }) {
                throw Refused("Unsafe file name")
            }
        }

        const val TEMP_DIR = ".droiddrop-partial"
        const val CHUNK_SIZE = 16L shl 20
        const val SPLIT_ABOVE = 64L shl 20
    }
}
