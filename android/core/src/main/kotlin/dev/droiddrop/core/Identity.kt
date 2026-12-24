package dev.droiddrop.core

import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.File
import java.math.BigInteger
import java.security.KeyFactory
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.MessageDigest
import java.security.PrivateKey
import java.security.SecureRandom
import java.security.Signature
import java.security.cert.CertificateFactory
import java.security.cert.X509Certificate
import java.security.spec.ECGenParameterSpec
import java.security.spec.PKCS8EncodedKeySpec
import javax.net.ssl.KeyManagerFactory
import javax.net.ssl.SSLContext

/** The phone's long-lived key and self-signed certificate. */
class Identity private constructor(private val key: PrivateKey, private val cert: X509Certificate) {
    val fingerprint: ByteArray = MessageDigest.getInstance("SHA-256").digest(cert.encoded)
    val id: String = fingerprint.hex()

    fun sslContext(): SSLContext {
        val password = CharArray(0)
        val store = KeyStore.getInstance("PKCS12").apply {
            load(null, null)
            setKeyEntry("droiddrop", key, password, arrayOf(cert))
        }
        val kmf = KeyManagerFactory.getInstance(KeyManagerFactory.getDefaultAlgorithm())
        kmf.init(store, password)
        return SSLContext.getInstance("TLS").apply { init(kmf.keyManagers, null, null) }
    }

    companion object {
        fun loadOrCreate(dir: File): Identity {
            val keyFile = File(dir, "identity.key")
            val certFile = File(dir, "identity.crt")
            if (!keyFile.exists() || !certFile.exists()) {
                dir.mkdirs()
                val pair = KeyPairGenerator.getInstance("EC")
                    .apply { initialize(ECGenParameterSpec("secp256r1")) }.generateKeyPair()
                certFile.writeBytes(selfSigned(pair.public.encoded, pair.private))
                keyFile.writeBytes(pair.private.encoded)
            }
            val key = KeyFactory.getInstance("EC").generatePrivate(PKCS8EncodedKeySpec(keyFile.readBytes()))
            val cert = CertificateFactory.getInstance("X.509")
                .generateCertificate(ByteArrayInputStream(certFile.readBytes())) as X509Certificate
            return Identity(key, cert)
        }

        // Neither Java nor Android has a public API for making a certificate
        // from an ordinary key, so this writes the few DER fields by hand.
        private fun selfSigned(publicKey: ByteArray, key: PrivateKey): ByteArray {
            val ecdsaSha256 = seq(der(0x06, byteArrayOf(0x2a, 0x86.toByte(), 0x48, 0xce.toByte(), 0x3d, 4, 3, 2)))
            val commonName = byteArrayOf(0x55, 4, 3)
            val name = seq(der(0x31, seq(der(0x06, commonName), der(0x0c, "DroidDrop".toByteArray()))))
            val serial = BigInteger(64, SecureRandom()).add(BigInteger.ONE).toByteArray()
            val body = seq(
                der(0xa0, der(0x02, byteArrayOf(2))), // version 3
                der(0x02, serial),
                ecdsaSha256,
                name,
                seq(der(0x17, "250101000000Z".toByteArray()), der(0x17, "491231235959Z".toByteArray())),
                name,
                publicKey,
            )
            val signature = Signature.getInstance("SHA256withECDSA").run { initSign(key); update(body); sign() }
            return seq(body, ecdsaSha256, der(0x03, byteArrayOf(0) + signature))
        }

        private fun seq(vararg parts: ByteArray) = der(0x30, *parts)

        private fun der(tag: Int, vararg parts: ByteArray): ByteArray {
            val size = parts.sumOf { it.size }
            val out = ByteArrayOutputStream()
            out.write(tag)
            when {
                size < 0x80 -> out.write(size)
                size < 0x100 -> { out.write(0x81); out.write(size) }
                else -> { out.write(0x82); out.write(size shr 8); out.write(size and 0xff) }
            }
            parts.forEach { out.write(it) }
            return out.toByteArray()
        }
    }
}

fun ByteArray.hex(): String = joinToString("") { "%02x".format(it) }

fun String.unhex(): ByteArray {
    require(length % 2 == 0) { "bad hex" }
    return ByteArray(length / 2) { substring(it * 2, it * 2 + 2).toInt(16).toByte() }
}
