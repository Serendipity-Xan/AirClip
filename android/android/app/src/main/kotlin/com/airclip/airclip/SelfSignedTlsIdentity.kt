package com.airclip.airclip

import android.content.Context
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.File
import java.security.KeyFactory
import java.security.KeyPair
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.PrivateKey
import java.security.SecureRandom
import java.security.Signature
import java.security.cert.CertificateFactory
import java.security.cert.X509Certificate
import java.security.spec.ECGenParameterSpec
import java.security.spec.PKCS8EncodedKeySpec
import java.text.SimpleDateFormat
import java.util.Calendar
import java.util.Date
import java.util.Locale
import java.util.TimeZone
import javax.net.ssl.KeyManagerFactory
import javax.net.ssl.SSLContext

/**
 * Zero-dependency pure-Kotlin ECDSA P-256 self-signed X.509v3 certificate builder & store.
 *
 * Persists the private key (PKCS#8 DER) and certificate (X.509 DER) in app-private storage so
 * Android's `lan_cert_fp` (64-char lowercase SHA-256 hex) stays stable across receiver restarts.
 */
data class TlsServerIdentity(
    val certificate: X509Certificate,
    val privateKey: PrivateKey,
    val certFingerprintHex: String,
    val sslContext: SSLContext
)

object SelfSignedTlsIdentity {
    private const val CERT_FILE_NAME = "airclip_lan_cert.der"
    private const val KEY_FILE_NAME = "airclip_lan_key.pk8"

    @Volatile
    private var cached: TlsServerIdentity? = null
    private val lock = Any()

    fun getOrCreate(context: Context): TlsServerIdentity {
        cached?.let {
            if (isValidNow(it.certificate)) return it
        }
        synchronized(lock) {
            cached?.let {
                if (isValidNow(it.certificate)) return it
            }
            val dir = context.applicationContext.filesDir
            val loaded = loadFromDir(dir)
            if (loaded != null && isValidNow(loaded.certificate)) {
                cached = loaded
                return loaded
            }
            val generated = generateNew("AirClip Android")
            saveToDir(dir, generated)
            cached = generated
            return generated
        }
    }

    fun generateNew(commonName: String = "AirClip Android"): TlsServerIdentity {
        val kpg = KeyPairGenerator.getInstance("EC")
        kpg.initialize(ECGenParameterSpec("secp256r1"), SecureRandom())
        val keyPair = kpg.generateKeyPair()
        val certDer = buildSelfSignedX509Der(keyPair, commonName)
        val cert = CertificateFactory.getInstance("X.509")
            .generateCertificate(ByteArrayInputStream(certDer)) as X509Certificate
        cert.verify(keyPair.public)
        return buildIdentity(cert, keyPair.private)
    }

    private fun buildIdentity(cert: X509Certificate, privateKey: PrivateKey): TlsServerIdentity {
        val fp = AirClipNet.sha256Hex(cert.encoded)
        val ks = KeyStore.getInstance(KeyStore.getDefaultType())
        ks.load(null, null)
        ks.setKeyEntry("airclip-lan", privateKey, charArrayOf(), arrayOf(cert))

        val kmf = KeyManagerFactory.getInstance(KeyManagerFactory.getDefaultAlgorithm())
        kmf.init(ks, charArrayOf())

        val sslContext = SSLContext.getInstance("TLS")
        sslContext.init(kmf.keyManagers, null, SecureRandom())
        return TlsServerIdentity(
            certificate = cert,
            privateKey = privateKey,
            certFingerprintHex = fp,
            sslContext = sslContext
        )
    }

    private fun loadFromDir(dir: File): TlsServerIdentity? {
        val certFile = File(dir, CERT_FILE_NAME)
        val keyFile = File(dir, KEY_FILE_NAME)
        if (!certFile.exists() || !keyFile.exists()) return null
        return try {
            val certDer = certFile.readBytes()
            val keyDer = keyFile.readBytes()
            val cert = CertificateFactory.getInstance("X.509")
                .generateCertificate(ByteArrayInputStream(certDer)) as X509Certificate
            val privKey = KeyFactory.getInstance("EC")
                .generatePrivate(PKCS8EncodedKeySpec(keyDer))
            cert.verify(cert.publicKey)
            buildIdentity(cert, privKey)
        } catch (_: Exception) {
            null
        }
    }

    private fun saveToDir(dir: File, identity: TlsServerIdentity) {
        try {
            val certFile = File(dir, CERT_FILE_NAME)
            val keyFile = File(dir, KEY_FILE_NAME)
            certFile.writeBytes(identity.certificate.encoded)
            keyFile.writeBytes(identity.privateKey.encoded)
            keyFile.setReadable(false, false)
            keyFile.setReadable(true, true)
            keyFile.setWritable(false, false)
            keyFile.setWritable(true, true)
        } catch (_: Exception) {
        }
    }

    private fun isValidNow(cert: X509Certificate): Boolean {
        return try {
            // Ensure at least 30 days left before expiry
            val checkDate = Date(System.currentTimeMillis() + 30L * 24L * 3600L * 1000L)
            cert.checkValidity(Date())
            cert.checkValidity(checkDate)
            true
        } catch (_: Exception) {
            false
        }
    }

    internal fun buildSelfSignedX509Der(keyPair: KeyPair, commonName: String): ByteArray {
        val now = Calendar.getInstance(TimeZone.getTimeZone("UTC"))
        val notBefore = (now.clone() as Calendar).apply { add(Calendar.DAY_OF_YEAR, -1) }.time
        val notAfter = (now.clone() as Calendar).apply { add(Calendar.YEAR, 10) }.time

        val serialBytes = ByteArray(16)
        SecureRandom().nextBytes(serialBytes)
        serialBytes[0] = (serialBytes[0].toInt() and 0x7F).toByte()
        if (serialBytes.all { it == 0.toByte() }) serialBytes[15] = 1

        // ecdsa-with-SHA256: 1.2.840.10045.4.3.2 (no NULL params per RFC 5758)
        val sigAlgId = derSequence(derOid(1, 2, 840, 10045, 4, 3, 2))

        // Subject / Issuer: CN=<commonName>
        val cnAttr = derSequence(
            derOid(2, 5, 4, 3),
            derUtf8String(commonName.ifBlank { "AirClip Android" })
        )
        val name = derSequence(derSet(cnAttr))

        val validity = derSequence(
            derTime(notBefore),
            derTime(notAfter)
        )

        // X.509v3 extensions: BasicConstraints(CA=false), KeyUsage(digitalSignature), ExtKeyUsage(serverAuth)
        val extBasicConstraints = derSequence(
            derOid(2, 5, 29, 19),
            derBoolean(true),
            derOctetString(derSequence())
        )
        val extKeyUsage = derSequence(
            derOid(2, 5, 29, 15),
            derBoolean(true),
            derOctetString(derBitString(byteArrayOf(0x80.toByte()), unusedBits = 7))
        )
        val extExtKeyUsage = derSequence(
            derOid(2, 5, 29, 37),
            derOctetString(derSequence(derOid(1, 3, 6, 1, 5, 5, 7, 3, 1)))
        )
        val extensions = derContextExplicit(
            3,
            derSequence(extBasicConstraints, extKeyUsage, extExtKeyUsage)
        )

        val versionV3 = derContextExplicit(0, derInteger(byteArrayOf(2)))
        val tbsCertificate = derSequence(
            versionV3,
            derInteger(serialBytes),
            sigAlgId,
            name,
            validity,
            name,
            keyPair.public.encoded, // Already valid ASN.1 DER SubjectPublicKeyInfo
            extensions
        )

        val signer = Signature.getInstance("SHA256withECDSA")
        signer.initSign(keyPair.private)
        signer.update(tbsCertificate)
        val sigBytes = signer.sign()

        return derSequence(
            tbsCertificate,
            sigAlgId,
            derBitString(sigBytes, unusedBits = 0)
        )
    }

    private fun derTlv(tag: Int, content: ByteArray): ByteArray {
        val out = ByteArrayOutputStream(content.size + 6)
        out.write(tag)
        writeLength(out, content.size)
        out.write(content)
        return out.toByteArray()
    }

    private fun writeLength(out: ByteArrayOutputStream, length: Int) {
        if (length < 0x80) {
            out.write(length)
            return
        }
        val bytes = ByteArray(4)
        var n = 0
        var v = length
        while (v > 0) {
            bytes[3 - n] = (v and 0xFF).toByte()
            v = v ushr 8
            n++
        }
        out.write(0x80 or n)
        out.write(bytes, 4 - n, n)
    }

    private fun derSequence(vararg items: ByteArray): ByteArray {
        val body = ByteArrayOutputStream()
        for (item in items) body.write(item)
        return derTlv(0x30, body.toByteArray())
    }

    private fun derSet(vararg items: ByteArray): ByteArray {
        val body = ByteArrayOutputStream()
        for (item in items) body.write(item)
        return derTlv(0x31, body.toByteArray())
    }

    private fun derContextExplicit(tagNumber: Int, inner: ByteArray): ByteArray {
        return derTlv(0xA0 or (tagNumber and 0x1F), inner)
    }

    private fun derBoolean(value: Boolean): ByteArray {
        return derTlv(0x01, byteArrayOf(if (value) 0xFF.toByte() else 0x00))
    }

    private fun derInteger(unsignedBigEndian: ByteArray): ByteArray {
        var offset = 0
        while (offset < unsignedBigEndian.size - 1 && unsignedBigEndian[offset] == 0.toByte()) {
            offset++
        }
        val needsZeroPad = (unsignedBigEndian[offset].toInt() and 0x80) != 0
        val out = ByteArrayOutputStream()
        if (needsZeroPad) out.write(0x00)
        out.write(unsignedBigEndian, offset, unsignedBigEndian.size - offset)
        return derTlv(0x02, out.toByteArray())
    }

    private fun derBitString(bytes: ByteArray, unusedBits: Int): ByteArray {
        val out = ByteArrayOutputStream(bytes.size + 1)
        out.write(unusedBits and 0xFF)
        out.write(bytes)
        return derTlv(0x03, out.toByteArray())
    }

    private fun derOctetString(bytes: ByteArray): ByteArray = derTlv(0x04, bytes)

    private fun derUtf8String(value: String): ByteArray = derTlv(0x0C, value.toByteArray(Charsets.UTF_8))

    private fun derOid(vararg arcs: Int): ByteArray {
        require(arcs.size >= 2)
        val out = ByteArrayOutputStream()
        out.write(arcs[0] * 40 + arcs[1])
        for (i in 2 until arcs.size) {
            encodeBase128(out, arcs[i])
        }
        return derTlv(0x06, out.toByteArray())
    }

    private fun encodeBase128(out: ByteArrayOutputStream, value: Int) {
        if (value < 0x80) {
            out.write(value)
            return
        }
        val buf = ByteArray(5)
        var count = 0
        var v = value
        while (v > 0) {
            buf[count++] = (v and 0x7F).toByte()
            v = v ushr 7
        }
        for (i in count - 1 downTo 0) {
            val b = buf[i].toInt() and 0x7F
            out.write(if (i > 0) (b or 0x80) else b)
        }
    }

    private fun derTime(date: Date): ByteArray {
        val cal = Calendar.getInstance(TimeZone.getTimeZone("UTC")).apply { time = date }
        val year = cal.get(Calendar.YEAR)
        return if (year in 1950..2049) {
            val fmt = SimpleDateFormat("yyMMddHHmmss'Z'", Locale.US).apply {
                timeZone = TimeZone.getTimeZone("UTC")
            }
            derTlv(0x17, fmt.format(date).toByteArray(Charsets.US_ASCII))
        } else {
            val fmt = SimpleDateFormat("yyyyMMddHHmmss'Z'", Locale.US).apply {
                timeZone = TimeZone.getTimeZone("UTC")
            }
            derTlv(0x18, fmt.format(date).toByteArray(Charsets.US_ASCII))
        }
    }
}
