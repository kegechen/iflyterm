package io.qzz.ifly.agychat.data

import java.math.BigInteger
import java.security.MessageDigest

/**
 * Pure-Kotlin RFC 8032 Ed25519 signature verifier with zero Android API-level restrictions
 * (works identically on Android API 24+ and standard JVM unit tests without JCA Ed25519 provider).
 *
 * Aligns byte-for-byte with server/self_update.go (`iflyterm-ed25519-v1:` signature format and
 * embedded release public key).
 */
object Ed25519Verifier {
    const val RELEASE_SIGN_PREFIX = "iflyterm-ed25519-v1:"
    const val RELEASE_SIGN_PUBKEY_B64 = "cKIE1abIjJqzQAgyp373t/kBeehxCXVhHfjS7y47ock="

    private val P: BigInteger = BigInteger.ONE.shiftLeft(255).subtract(BigInteger.valueOf(19))
    private val L: BigInteger = BigInteger.ONE.shiftLeft(252)
        .add(BigInteger("27742317777372353535851937790883648493"))
    private val D: BigInteger = BigInteger.valueOf(-121665)
        .multiply(BigInteger.valueOf(121666).modInverse(P))
        .mod(P)
    private val TWO_D: BigInteger = D.shiftLeft(1).mod(P)
    private val P_MINUS_5_DIV_8: BigInteger = P.subtract(BigInteger.valueOf(5)).shiftRight(3)
    private val SQRT_M1: BigInteger = BigInteger.valueOf(2)
        .modPow(P.subtract(BigInteger.ONE).shiftRight(2), P)

    private val BASE_X = BigInteger("15112221349535400772501151409588531511454012693041857206046113283949847762202")
    private val BASE_Y = BigInteger("46316835694926478169428394003475163141307993866256225615783033603165251855960")

    private data class ExtPoint(
        val x: BigInteger,
        val y: BigInteger,
        val z: BigInteger,
        val t: BigInteger
    )

    private val IDENTITY = ExtPoint(BigInteger.ZERO, BigInteger.ONE, BigInteger.ONE, BigInteger.ZERO)
    private val BASE = ExtPoint(BASE_X, BASE_Y, BigInteger.ONE, BASE_X.multiply(BASE_Y).mod(P))

    data class VerifyResult(
        val ok: Boolean,
        val error: String = ""
    )

    /**
     * Verifies `SHA256SUMS.txt` raw bytes against `SHA256SUMS.txt.sig` text using the embedded
     * iFlyTerm release Ed25519 public key (Fail-Closed).
     */
    fun verifyReleaseChecksumsSignature(
        sumsBytes: ByteArray,
        sigText: String,
        pubKeyB64: String = RELEASE_SIGN_PUBKEY_B64
    ): VerifyResult {
        if (sumsBytes.isEmpty()) {
            return VerifyResult(false, "SHA256SUMS.txt 内容为空")
        }
        val pubRaw = decodeStdBase64(pubKeyB64.trim())
            ?: return VerifyResult(false, "内置发布签名公钥解码失败")
        if (pubRaw.size != 32) {
            return VerifyResult(false, "内置发布签名公钥长度异常")
        }
        val sigLine = sigText.trim()
        if (!sigLine.startsWith(RELEASE_SIGN_PREFIX)) {
            return VerifyResult(false, "SHA256SUMS.txt.sig 格式无效（缺少签名版本前缀）")
        }
        val sigB64 = sigLine.removePrefix(RELEASE_SIGN_PREFIX).trim()
        val sigRaw = decodeStdBase64(sigB64)
            ?: return VerifyResult(false, "SHA256SUMS.txt.sig 签名解码失败")
        if (sigRaw.size != 64) {
            return VerifyResult(false, "SHA256SUMS.txt.sig 签名长度异常")
        }
        val valid = try {
            verify(pubRaw, sumsBytes, sigRaw)
        } catch (_: Throwable) {
            false
        }
        return if (valid) {
            VerifyResult(true)
        } else {
            VerifyResult(false, "SHA256SUMS.txt Ed25519 签名校验失败，拒绝疑似被篡改的更新")
        }
    }

    /**
     * Raw RFC 8032 Ed25519 signature verification (publicKey = 32B, signature = 64B).
     */
    fun verify(publicKey: ByteArray, message: ByteArray, signature: ByteArray): Boolean {
        if (publicKey.size != 32 || signature.size != 64) return false

        val rBytes = signature.copyOfRange(0, 32)
        val sBytes = signature.copyOfRange(32, 64)
        val s = fromLittleEndian(sBytes)
        if (s.signum() < 0 || s >= L) return false

        val pointA = decodePoint(publicKey) ?: return false
        val pointR = decodePoint(rBytes) ?: return false

        val digest = MessageDigest.getInstance("SHA-512")
        digest.update(rBytes)
        digest.update(publicKey)
        digest.update(message)
        val k = fromLittleEndian(digest.digest()).mod(L)

        val lhs = scalarMult(BASE, s)
        val rhs = pointAdd(pointR, scalarMult(pointA, k))
        return pointEquals(lhs, rhs)
    }

    private fun decodePoint(enc: ByteArray): ExtPoint? {
        if (enc.size != 32) return null
        val sign = (enc[31].toInt() ushr 7) and 1
        val yBytes = enc.copyOf()
        yBytes[31] = (yBytes[31].toInt() and 0x7F).toByte()
        val y = fromLittleEndian(yBytes)
        if (y >= P) return null

        val y2 = y.multiply(y).mod(P)
        val u = y2.subtract(BigInteger.ONE).mod(P)
        val v = D.multiply(y2).add(BigInteger.ONE).mod(P)
        val v2 = v.multiply(v).mod(P)
        val v3 = v2.multiply(v).mod(P)
        val v7 = v3.multiply(v3).mod(P).multiply(v).mod(P)

        var x = u.multiply(v3).mod(P)
            .multiply(u.multiply(v7).mod(P).modPow(P_MINUS_5_DIV_8, P))
            .mod(P)

        val check = v.multiply(x).mod(P).multiply(x).mod(P)
        if (check != u) {
            if (check == P.subtract(u).mod(P)) {
                x = x.multiply(SQRT_M1).mod(P)
            } else {
                return null
            }
        }
        if (x.signum() == 0 && sign == 1) return null
        val xBit = if (x.testBit(0)) 1 else 0
        if (xBit != sign) {
            x = P.subtract(x).mod(P)
        }
        val t = x.multiply(y).mod(P)
        return ExtPoint(x, y, BigInteger.ONE, t)
    }

    private fun pointAdd(p1: ExtPoint, p2: ExtPoint): ExtPoint {
        val a = p1.y.subtract(p1.x).mod(P).multiply(p2.y.subtract(p2.x).mod(P)).mod(P)
        val b = p1.y.add(p1.x).mod(P).multiply(p2.y.add(p2.x).mod(P)).mod(P)
        val c = TWO_D.multiply(p1.t).mod(P).multiply(p2.t).mod(P)
        val d = p1.z.multiply(p2.z).shiftLeft(1).mod(P)
        val e = b.subtract(a).mod(P)
        val f = d.subtract(c).mod(P)
        val g = d.add(c).mod(P)
        val h = b.add(a).mod(P)
        val x3 = e.multiply(f).mod(P)
        val y3 = g.multiply(h).mod(P)
        val t3 = e.multiply(h).mod(P)
        val z3 = f.multiply(g).mod(P)
        return ExtPoint(x3, y3, z3, t3)
    }

    private fun scalarMult(point: ExtPoint, scalar: BigInteger): ExtPoint {
        var result = IDENTITY
        var addend = point
        val bits = scalar.bitLength()
        for (i in 0 until bits) {
            if (scalar.testBit(i)) {
                result = pointAdd(result, addend)
            }
            addend = pointAdd(addend, addend)
        }
        return result
    }

    private fun pointEquals(p1: ExtPoint, p2: ExtPoint): Boolean {
        val x1z2 = p1.x.multiply(p2.z).mod(P)
        val x2z1 = p2.x.multiply(p1.z).mod(P)
        if (x1z2 != x2z1) return false
        val y1z2 = p1.y.multiply(p2.z).mod(P)
        val y2z1 = p2.y.multiply(p1.z).mod(P)
        return y1z2 == y2z1
    }

    private fun fromLittleEndian(bytes: ByteArray): BigInteger {
        val be = ByteArray(bytes.size)
        for (i in bytes.indices) {
            be[bytes.size - 1 - i] = bytes[i]
        }
        return BigInteger(1, be)
    }

    /**
     * Pure-Kotlin RFC 4648 standard Base64 decoder (compatible with Android API 24+ and JVM tests).
     */
    internal fun decodeStdBase64(b64: String): ByteArray? {
        val clean = b64.trim()
        if (clean.isEmpty() || clean.length % 4 != 0) return null
        val out = ByteArray((clean.length / 4) * 3)
        var outPos = 0
        var i = 0
        while (i < clean.length) {
            val c0 = base64Val(clean[i])
            val c1 = base64Val(clean[i + 1])
            val ch2 = clean[i + 2]
            val ch3 = clean[i + 3]
            if (c0 < 0 || c1 < 0) return null
            val pad2 = ch2 == '='
            val pad3 = ch3 == '='
            if (pad2 && !pad3) return null
            if ((pad2 || pad3) && i + 4 != clean.length) return null
            val c2 = if (pad2) 0 else base64Val(ch2)
            val c3 = if (pad3) 0 else base64Val(ch3)
            if (c2 < 0 || c3 < 0) return null
            val triple = (c0 shl 18) or (c1 shl 12) or (c2 shl 6) or c3
            out[outPos++] = ((triple shr 16) and 0xFF).toByte()
            if (!pad2) out[outPos++] = ((triple shr 8) and 0xFF).toByte()
            if (!pad3) out[outPos++] = (triple and 0xFF).toByte()
            i += 4
        }
        return out.copyOf(outPos)
    }

    private fun base64Val(c: Char): Int = when (c) {
        in 'A'..'Z' -> c.code - 'A'.code
        in 'a'..'z' -> c.code - 'a'.code + 26
        in '0'..'9' -> c.code - '0'.code + 52
        '+' -> 62
        '/' -> 63
        else -> -1
    }
}
