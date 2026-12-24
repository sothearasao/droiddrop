package dev.droiddrop.core

import java.io.Closeable
import java.io.DataInputStream
import java.io.IOException
import java.io.InputStream
import java.util.zip.DataFormatException
import java.util.zip.Inflater

/** Reads the block format of docs/protocol.md, unpacking blocks that were compressed. */
class BlockInput(input: InputStream) : InputStream(), Closeable {
    private val source = DataInputStream(input)
    private val inflater = Inflater(true)
    private val packed = ByteArray(MAX_BLOCK)
    private val block = ByteArray(MAX_BLOCK)
    private var pos = 0
    private var size = 0

    override fun read(): Int {
        if (pos == size) next()
        return block[pos++].toInt() and 0xff
    }

    override fun read(b: ByteArray, off: Int, len: Int): Int {
        if (len == 0) return 0
        if (pos == size) next()
        val n = minOf(len, size - pos)
        System.arraycopy(block, pos, b, off, n)
        pos += n
        return n
    }

    private fun next() {
        val real = source.readInt()
        val sent = source.readInt()
        if (real !in 1..MAX_BLOCK || sent !in 1..real) throw IOException("bad block")
        if (sent == real) {
            source.readFully(block, 0, real)
        } else {
            source.readFully(packed, 0, sent)
            inflater.reset()
            inflater.setInput(packed, 0, sent)
            var n = 0
            try {
                while (n < real) {
                    val got = inflater.inflate(block, n, real - n)
                    if (got == 0) throw IOException("bad block")
                    n += got
                }
            } catch (e: DataFormatException) {
                throw IOException("bad block", e)
            }
        }
        pos = 0
        size = real
    }

    override fun close() = inflater.end()

    companion object { const val MAX_BLOCK = 256 * 1024 }
}
