package dev.droiddrop.app

import android.nfc.cardemulation.HostApduService
import android.os.Bundle
import dev.droiddrop.core.NdefTag

/** Hands the sharing link to an iPhone that touches this phone. Does nothing unless sharing is on. */
class LinkTagService : HostApduService() {
    override fun processCommandApdu(command: ByteArray?, extras: Bundle?): ByteArray {
        val t = tag ?: return NOT_FOUND
        val reply = command?.let(t::answer) ?: NOT_FOUND
        if (t.wasRead) NearbyState.touched = true // called on the main thread
        return reply
    }

    override fun onDeactivated(reason: Int) = Unit

    companion object {
        @Volatile var tag: NdefTag? = null
        private val NOT_FOUND = byteArrayOf(0x6A, 0x82.toByte())
    }
}
