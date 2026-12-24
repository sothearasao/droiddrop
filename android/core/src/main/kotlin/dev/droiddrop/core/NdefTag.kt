package dev.droiddrop.core

/**
 * Acts as an NFC Forum Type 4 tag holding one web link, so that an iPhone held
 * against the phone offers to open it. This is only the logic; Android passes
 * the messages in and out.
 */
class NdefTag(url: String) {
    private val message: ByteArray = run {
        val (code, rest) = when {
            url.startsWith("https://") -> 4 to url.removePrefix("https://")
            url.startsWith("http://") -> 3 to url.removePrefix("http://")
            else -> 0 to url
        }
        val payload = byteArrayOf(code.toByte()) + rest.toByteArray()
        require(payload.size < 256) { "link too long" }
        // One short, well-known record of type U (a link).
        val record = byteArrayOf(0xD1.toByte(), 1, payload.size.toByte(), 'U'.code.toByte()) + payload
        byteArrayOf((record.size shr 8).toByte(), record.size.toByte()) + record
    }
    private val capabilities = byteArrayOf(
        0, 15, // length of this file
        0x20, // version 2.0
        0, 0xF0.toByte(), 0, 0x34, // most bytes per read and per write
        4, 6, 0xE1.toByte(), 4, 0x04, 0, // the link's file, and its size limit of 1024
        0, 0xFF.toByte(), // anyone may read, nobody may write
    )
    private var file: ByteArray? = null
    /** Whether another phone has read the link to its end. */
    @Volatile var wasRead = false
        private set

    fun answer(m: ByteArray): ByteArray {
        if (m.size < 4 || m[0] != 0.toByte()) return UNSUPPORTED
        return when (m[1]) {
            0xA4.toByte() -> select(m)
            0xB0.toByte() -> read(m)
            else -> UNSUPPORTED
        }
    }

    private fun select(m: ByteArray): ByteArray {
        val size = m.getOrNull(4)?.toInt()?.and(0xff) ?: return NOT_FOUND
        if (m.size < 5 + size) return NOT_FOUND
        val name = m.copyOfRange(5, 5 + size)
        file = when {
            m[2] == 4.toByte() && name.contentEquals(APPLICATION) -> null
            name.contentEquals(byteArrayOf(0xE1.toByte(), 3)) -> capabilities
            name.contentEquals(byteArrayOf(0xE1.toByte(), 4)) -> message
            else -> return NOT_FOUND
        }
        return OK
    }

    private fun read(m: ByteArray): ByteArray {
        val f = file ?: return NOT_FOUND
        val from = (m[2].toInt() and 0xff shl 8) or (m[3].toInt() and 0xff)
        val asked = m.getOrNull(4)?.toInt()?.and(0xff) ?: 0
        if (from > f.size) return WRONG_OFFSET
        val to = minOf(f.size, from + if (asked == 0) 240 else asked)
        if (f === message && to == f.size) wasRead = true
        return f.copyOfRange(from, to) + OK
    }

    companion object {
        private val APPLICATION = byteArrayOf(0xD2.toByte(), 0x76, 0, 0, 0x85.toByte(), 1, 1)
        private val OK = byteArrayOf(0x90.toByte(), 0)
        private val NOT_FOUND = byteArrayOf(0x6A, 0x82.toByte())
        private val WRONG_OFFSET = byteArrayOf(0x6B, 0)
        private val UNSUPPORTED = byteArrayOf(0x6D, 0)
    }
}
