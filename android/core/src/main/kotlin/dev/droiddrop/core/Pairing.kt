package dev.droiddrop.core

import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.security.MessageDigest
import java.security.SecureRandom
import javax.crypto.Mac
import javax.crypto.SecretKeyFactory
import javax.crypto.spec.PBEKeySpec
import javax.crypto.spec.SecretKeySpec

/** Remembers which computers may send. Only hashes of their tokens are kept. */
class PairedMacs(private val file: File) {
    data class PairedMac(val name: String, val tokenHash: String)

    private var macs: List<PairedMac> = if (!file.exists()) emptyList() else runCatching {
        val a = JSONArray(file.readText())
        List(a.length()) { a.getJSONObject(it).run { PairedMac(getString("name"), getString("hash")) } }
    }.getOrDefault(emptyList())

    @Synchronized fun all(): List<PairedMac> = macs

    /** Adds a computer and returns its new token. */
    @Synchronized fun add(name: String): String {
        val token = ByteArray(32).also { SecureRandom().nextBytes(it) }.hex()
        save(macs + PairedMac(name, hash(token)))
        return token
    }

    @Synchronized fun remove(mac: PairedMac) = save(macs - mac)

    @Synchronized fun find(token: String): PairedMac? {
        val h = hash(token).toByteArray()
        return macs.firstOrNull { MessageDigest.isEqual(it.tokenHash.toByteArray(), h) }
    }

    private fun save(next: List<PairedMac>) {
        val a = JSONArray()
        next.forEach { a.put(JSONObject().put("name", it.name).put("hash", it.tokenHash)) }
        val tmp = File(file.path + ".tmp")
        tmp.writeText(a.toString())
        check(tmp.renameTo(file)) { "could not save paired computers" }
        macs = next
    }

    private fun hash(s: String) = MessageDigest.getInstance("SHA-256").digest(s.toByteArray()).hex()
}

/** A pairing code that works once and expires. */
class Pairing(private val fingerprint: ByteArray, private val now: () -> Long = System::currentTimeMillis) {
    data class Code(val text: String, val expiresAt: Long)

    private var code: Code? = null
    private var tries = 0

    @Synchronized fun current(): Code? = code?.takeIf { now() < it.expiresAt }

    @Synchronized fun open(): Code {
        val random = SecureRandom()
        tries = 0
        return Code(String(CharArray(8) { ALPHABET[random.nextInt(32)] }), now() + LIFETIME_MS).also { code = it }
    }

    @Synchronized fun close() { code = null }

    /** Checks the computer's proof. Returns the phone's own proof, or null if the proof was wrong. */
    @Synchronized fun accept(nonce: ByteArray, proof: ByteArray): ByteArray? {
        val text = current()?.text ?: throw Refused("Tap \"Pair a computer\" in the Android app to get a new code")
        if (nonce.size != 16) throw Refused("Bad pairing request")
        val key = key(text, fingerprint, nonce)
        if (!MessageDigest.isEqual(mac(key, "client"), proof)) {
            if (++tries >= MAX_TRIES) code = null
            return null
        }
        code = null
        return mac(key, "server")
    }

    companion object {
        const val ALPHABET = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // 32 characters, without I, O, 0 and 1
        const val LIFETIME_MS = 5 * 60_000L
        const val MAX_TRIES = 5

        fun key(code: String, fingerprint: ByteArray, nonce: ByteArray): ByteArray =
            SecretKeyFactory.getInstance("PBKDF2WithHmacSHA256")
                .generateSecret(PBEKeySpec(code.toCharArray(), fingerprint + nonce, 100_000, 256)).encoded

        fun mac(key: ByteArray, message: String): ByteArray =
            Mac.getInstance("HmacSHA256").run { init(SecretKeySpec(key, "HmacSHA256")); doFinal(message.toByteArray()) }
    }
}

/** A request the phone turns down; the message is sent to the computer. */
class Refused(message: String) : Exception(message)
