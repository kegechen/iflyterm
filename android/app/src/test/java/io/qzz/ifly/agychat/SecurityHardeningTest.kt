package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AppUpdateManager
import io.qzz.ifly.agychat.data.DiagLogStore
import io.qzz.ifly.agychat.data.Ed25519Verifier
import io.qzz.ifly.agychat.data.SecureFileStore
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import java.security.KeyPairGenerator
import java.security.SecureRandom
import java.security.Signature
import javax.crypto.spec.SecretKeySpec

/**
 * Pure-JVM unit tests for v1.2.0 Wave 1 W1-D hardening:
 * 1. RFC 8032 Ed25519 verification + `iflyterm-ed25519-v1:` signature envelope + `custom_gh_proxy` untrusted tier
 * 2. Envelope AES-256-GCM encryption (`IFTENC1\n`), tamper rejection, and transparent legacy plaintext migration
 * 3. `DiagLogStore.redact` coverage for JWT, sk-, ghp_/github_pat_, AKIA, AIza, and Cookie/Set-Cookie headers
 * 4. `TerminalStickyModifierState` single-tap ARMED, double-tap LOCKED, slow-tap cancel, Ctrl/Alt combos
 */
class SecurityHardeningTest {

    private fun hexToBytes(hex: String): ByteArray {
        val clean = hex.replace(" ", "").trim()
        require(clean.length % 2 == 0)
        return ByteArray(clean.length / 2) { i ->
            clean.substring(i * 2, i * 2 + 2).toInt(16).toByte()
        }
    }

    @Test
    fun ed25519Verifier_passesRfc8032OfficialTestVectors() {
        // RFC 8032 §7.1 TEST 1 (empty message)
        val pub1 = hexToBytes("d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a")
        val sig1 = hexToBytes(
            "e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e06522490155" +
                "5fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b"
        )
        assertTrue(Ed25519Verifier.verify(pub1, ByteArray(0), sig1))
        assertFalse(Ed25519Verifier.verify(pub1, byteArrayOf(0x01), sig1))

        // RFC 8032 §7.1 TEST 2 (1-byte message 0x72)
        val pub2 = hexToBytes("3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c")
        val msg2 = hexToBytes("72")
        val sig2 = hexToBytes(
            "92a009a9f0d4cab8720e820b5f642540a2b27b5416503f8fb3762223ebdb69da" +
                "085ac1e43e15996e458f3613d0f11d8c387b2eaeb4302aeeb00d291612bb0c00"
        )
        assertTrue(Ed25519Verifier.verify(pub2, msg2, sig2))

        // RFC 8032 §7.1 TEST 3 (2-byte message 0xaf82)
        val pub3 = hexToBytes("fc51cd8e6218a1a38da47ed00230f0580816ed13ba3303ac5deb911548908025")
        val msg3 = hexToBytes("af82")
        val sig3 = hexToBytes(
            "6291d657deec24024827e69c3abe01a30ce548a284743a445e3680d7db5ac3ac" +
                "18ff9b538d16f290ae67f760984dc6594a7c15e9716ed28dc027beceea1ec40a"
        )
        assertTrue(Ed25519Verifier.verify(pub3, msg3, sig3))
    }

    @Test
    fun ed25519Verifier_crossChecksWithJdk17Ed25519AndRejectsTampering() {
        // Embedded production release key must decode to exact 32-byte raw Ed25519 public key.
        val prodPub = Ed25519Verifier.decodeStdBase64(Ed25519Verifier.RELEASE_SIGN_PUBKEY_B64)
        assertEquals(32, prodPub?.size)

        // Generate an ephemeral Ed25519 keypair via JDK 17 JCA and verify via our pure-Kotlin verifier.
        val kpg = KeyPairGenerator.getInstance("Ed25519")
        val kp = kpg.generateKeyPair()
        val x509Encoded = kp.public.encoded
        // RFC 8410 X.509 SubjectPublicKeyInfo for Ed25519 ends with the exact 32-byte raw public key.
        val rawPub = x509Encoded.copyOfRange(x509Encoded.size - 32, x509Encoded.size)
        val pubB64 = SecureFileStore.encodeStdBase64(rawPub)

        val sumsContent = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  iFlyTerm-v1.2.0-arm64-release.apk\n"
        val sumsBytes = sumsContent.toByteArray(Charsets.UTF_8)

        val signer = Signature.getInstance("Ed25519")
        signer.initSign(kp.private)
        signer.update(sumsBytes)
        val sigBytes = signer.sign()
        val sigFileText = "${Ed25519Verifier.RELEASE_SIGN_PREFIX}${SecureFileStore.encodeStdBase64(sigBytes)}\n"

        // Valid signature passes
        val okRes = Ed25519Verifier.verifyReleaseChecksumsSignature(sumsBytes, sigFileText, pubB64)
        assertTrue("Valid Ed25519 signature must pass: ${okRes.error}", okRes.ok)

        // 1-bit tampered SHA256SUMS.txt MUST fail closed
        val tamperedSums = sumsBytes.copyOf().also { it[0] = (it[0].toInt() xor 0x01).toByte() }
        assertFalse(Ed25519Verifier.verifyReleaseChecksumsSignature(tamperedSums, sigFileText, pubB64).ok)

        // 1-bit tampered signature MUST fail closed
        val tamperedSig = sigBytes.copyOf().also { it[10] = (it[10].toInt() xor 0x80).toByte() }
        val tamperedSigText = "${Ed25519Verifier.RELEASE_SIGN_PREFIX}${SecureFileStore.encodeStdBase64(tamperedSig)}"
        assertFalse(Ed25519Verifier.verifyReleaseChecksumsSignature(sumsBytes, tamperedSigText, pubB64).ok)

        // Missing version prefix MUST fail closed
        val noPrefixText = SecureFileStore.encodeStdBase64(sigBytes)
        assertFalse(Ed25519Verifier.verifyReleaseChecksumsSignature(sumsBytes, noPrefixText, pubB64).ok)

        // Wrong public key (production key vs ephemeral signature) MUST fail closed
        assertFalse(Ed25519Verifier.verifyReleaseChecksumsSignature(sumsBytes, sigFileText).ok)
    }

    @Test
    fun appUpdateManager_customProxyIsNeverTrustedForUnsignedMetadata() {
        val tiers = AppUpdateManager.buildProxyTiersForConfig("https://mirror.example.org/")
        val custom = tiers.first { it.prefix == "https://mirror.example.org/" }
        assertFalse("custom_gh_proxy must have trustedForMetadata=false", custom.trustedForMetadata)

        val defaultCf = tiers.first { it.prefix == AppUpdateManager.DEFAULT_CF_PROXY }
        assertTrue("default CF proxy remains trusted", defaultCf.trustedForMetadata)

        val direct = tiers.last()
        assertEquals("", direct.prefix)
        assertTrue("direct GitHub remains trusted", direct.trustedForMetadata)
    }

    @Test
    fun secureFileStore_envelopeRoundTripTamperRejectionAndLegacyMigration() {
        val rng = SecureRandom()
        val kekBytes = ByteArray(32).also { rng.nextBytes(it) }
        val kek = SecretKeySpec(kekBytes, "AES")

        val secretJson = """{"primary_sub":"usr_123","accounts":{"usr_123":{"passport":"ift1.secret.token"}}}"""
        val sealed1 = SecureFileStore.sealEnvelope(secretJson.toByteArray(Charsets.UTF_8), kek)
        val sealed2 = SecureFileStore.sealEnvelope(secretJson.toByteArray(Charsets.UTF_8), kek)

        assertTrue(SecureFileStore.isEncryptedEnvelope(sealed1))
        assertFalse("ciphertext must not contain plaintext passport", String(sealed1, Charsets.US_ASCII).contains("ift1.secret.token"))
        assertNotEquals("fresh DEK+IV must yield distinct envelopes", String(sealed1, Charsets.US_ASCII), String(sealed2, Charsets.US_ASCII))

        val opened = SecureFileStore.openEnvelope(sealed1, kek)
        assertArrayEquals(secretJson.toByteArray(Charsets.UTF_8), opened)

        // Tamper ciphertext byte -> GCM tag mismatch must throw
        val tampered = sealed1.copyOf()
        tampered[tampered.size - 5] = if (tampered[tampered.size - 5] == 'A'.code.toByte()) 'B'.code.toByte() else 'A'.code.toByte()
        var threw = false
        try {
            SecureFileStore.openEnvelope(tampered, kek)
        } catch (_: Throwable) {
            threw = true
        }
        assertTrue("tampered envelope must fail GCM authentication", threw)

        // Legacy plaintext transparent migration on disk
        val tmpDir = File(System.getProperty("java.io.tmpdir"), "ift-sec-test-${System.nanoTime()}").apply { mkdirs() }
        try {
            val file = File(tmpDir, "passports.json")
            file.writeText(secretJson, Charsets.UTF_8)
            assertFalse(SecureFileStore.isEncryptedEnvelope(file.readBytes()))

            val firstRead = SecureFileStore.readTextWithAutoMigrate(file, kekOverride = kek)
            assertEquals(secretJson, firstRead)

            val onDiskAfterMigration = file.readBytes()
            assertTrue("legacy plaintext must auto-migrate to IFTENC1 envelope", SecureFileStore.isEncryptedEnvelope(onDiskAfterMigration))
            assertFalse(String(onDiskAfterMigration, Charsets.US_ASCII).contains("ift1.secret.token"))

            val secondRead = SecureFileStore.readTextWithAutoMigrate(file, kekOverride = kek)
            assertEquals(secretJson, secondRead)

            // P0-1 regression: when Keystore KEK is unavailable (kekOverride=null in JVM),
            // writeTextAtomic0600 MUST fail closed (return false) and preserve existing IFTENC1 ciphertext on disk.
            val beforeBytes = file.readBytes()
            assertFalse(SecureFileStore.writeTextAtomic0600(file, """{"accounts":{}}""", kekOverride = null))
            assertArrayEquals(
                "existing IFTENC1 ciphertext must never be overwritten with cleartext or empty payload",
                beforeBytes,
                file.readBytes()
            )
            // Reading with wrong/unavailable KEK must throw rather than silently clearing disk file
            var readThrew = false
            try {
                SecureFileStore.readTextWithAutoMigrate(file, kekOverride = null)
            } catch (_: Throwable) {
                readThrew = true
            }
            assertTrue("reading ciphertext without KEK must fail closed", readThrew)
            assertArrayEquals(beforeBytes, file.readBytes())
        } finally {
            tmpDir.deleteRecursively()
        }
    }

    @Test
    fun diagLogStoreRedact_coversJwtApiKeysAndCookiesWithoutFalsePositives() {
        val jwt = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkFsaWNlIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
        val skKey = "sk-proj-abcDEF1234567890xyzABC"
        val ghPat = "ghp_1234567890abcdefABCDEF1234567890ab"
        val awsKey = "AKIAIOSFODNN7EXAMPLE"
        val gcpKey = "AIzaSyD-1234567890abcdefghijkLMNOPQRSTU"
        val cookieLine = "Cookie: iflyterm_ui_sid=supersecret999; tt_local_token=abc"
        val setCookieLine = "Set-Cookie: session=topsecret123; HttpOnly"

        val rJwt = DiagLogStore.redact("auth=$jwt ok")
        assertFalse(rJwt.contains("eyJzdWI"))
        assertTrue(rJwt.contains("eyJ.<redacted>"))

        val rSk = DiagLogStore.redact("key $skKey done")
        assertFalse(rSk.contains("abcDEF1234567890"))
        assertTrue(rSk.contains("sk-***"))

        val rGh = DiagLogStore.redact("pat=$ghPat")
        assertFalse(rGh.contains("1234567890abcdef"))

        val rAws = DiagLogStore.redact("aws $awsKey")
        assertFalse(rAws.contains("IOSFODNN7EXAMPLE"))
        assertTrue(rAws.contains("AKIA***"))

        val rGcp = DiagLogStore.redact("gcp $gcpKey")
        assertFalse(rGcp.contains("abcdefghijkLMNOP"))
        assertTrue(rGcp.contains("AIza***"))

        val rCookie = DiagLogStore.redact(cookieLine)
        assertFalse(rCookie.contains("supersecret999"))
        assertTrue(rCookie.startsWith("Cookie: ***"))

        val rSetCookie = DiagLogStore.redact(setCookieLine)
        assertFalse(rSetCookie.contains("topsecret123"))
        assertTrue(rSetCookie.startsWith("Set-Cookie: ***"))

        // Cookie header with spaces before colon is also normalized and redacted
        val rSpacedCookie = DiagLogStore.redact("Cookie : sid=abc123")
        assertEquals("Cookie: ***", rSpacedCookie)

        // JSON "cookie": "..." and AWS temporary credential ASIA... must be redacted (Part A P2)
        val rJsonCookie = DiagLogStore.redact("""{"cookie": "iflyterm_ui_sid=secret999", "ok": true}""")
        assertFalse(rJsonCookie.contains("secret999"))
        val rAwsTemp = DiagLogStore.redact("temp=ASIAIOSFODNN7EXAMPLE done")
        assertFalse(rAwsTemp.contains("IOSFODNN7EXAMPLE"))
        assertTrue(rAwsTemp.contains("ASIA***"))

        // Case-sensitive prefixes (eyJ / AKIA / AIza) must not false-positive on lowercase words
        val benignLower = "normal word akia0123456789abcdef and aiza1234567890abcdefghijk1234567890"
        assertEquals(benignLower, DiagLogStore.redact(benignLower))

        // Benign diagnostic line stays untouched
        val benign = "Tunnel connected mode=relay rtt=18ms path=p2p_lan"
        assertEquals(benign, DiagLogStore.redact(benign))
    }

    @Test
    fun terminalStickyModifiers_singleTapDoubleTapLockAndCombos() {
        val state = TerminalStickyModifierState(doubleTapWindowMs = 400L)

        // Single tap Ctrl -> ARMED -> applies to 'c' -> '\u0003' -> auto-releases to OFF
        assertEquals(0, TerminalStickyModifierState.Mode.OFF.wireLevel)
        assertEquals(1, TerminalStickyModifierState.Mode.ARMED.wireLevel)
        assertEquals(2, TerminalStickyModifierState.Mode.LOCKED.wireLevel)
        assertEquals(TerminalStickyModifierState.Mode.ARMED, state.tapCtrl(1000L))
        val ctrlC = state.applyToInput("c")
        assertEquals("\u0003", ctrlC.output)
        assertTrue(ctrlC.releasedArmed)
        assertEquals(TerminalStickyModifierState.Mode.OFF, state.ctrl)

        // Slow second tap cancels ARMED back to OFF
        assertEquals(TerminalStickyModifierState.Mode.ARMED, state.tapCtrl(2000L))
        assertEquals(TerminalStickyModifierState.Mode.OFF, state.tapCtrl(2600L))

        // Fast double tap locks Ctrl -> LOCKED stays across multiple inputs until tapped again
        assertEquals(TerminalStickyModifierState.Mode.ARMED, state.tapCtrl(3000L))
        assertEquals(TerminalStickyModifierState.Mode.LOCKED, state.tapCtrl(3250L))
        val firstLocked = state.applyToInput("d")
        assertEquals("\u0004", firstLocked.output)
        assertFalse(firstLocked.releasedArmed)
        assertEquals(TerminalStickyModifierState.Mode.LOCKED, state.ctrl)
        val secondLocked = state.applyToInput("l")
        assertEquals("\u000c", secondLocked.output)
        assertEquals(TerminalStickyModifierState.Mode.LOCKED, state.ctrl)
        // Tap while LOCKED -> OFF
        assertEquals(TerminalStickyModifierState.Mode.OFF, state.tapCtrl(4000L))

        // Single tap Alt -> prefixes ESC and auto-releases
        assertEquals(TerminalStickyModifierState.Mode.ARMED, state.tapAlt(5000L))
        val altB = state.applyToInput("b")
        assertEquals("\u001bb", altB.output)
        assertTrue(altB.releasedArmed)
        assertEquals(TerminalStickyModifierState.Mode.OFF, state.alt)

        // Combined Ctrl (LOCKED) + Alt (ARMED) on 'a' -> "\u001b\u0001", Alt releases while Ctrl stays LOCKED
        state.tapCtrl(6000L)
        state.tapCtrl(6150L)
        state.tapAlt(6200L)
        val combo = state.applyToInput("a")
        assertEquals("\u001b\u0001", combo.output)
        assertTrue(combo.releasedArmed)
        assertEquals(TerminalStickyModifierState.Mode.LOCKED, state.ctrl)
        assertEquals(TerminalStickyModifierState.Mode.OFF, state.alt)

        // P0-2 regression: CSI navigation keys synthesize standard xterm modifier sequences
        state.reset()
        state.tapCtrl(7000L)
        val ctrlLeft = state.applyToInput("\u001b[D")
        assertEquals("\u001b[1;5D", ctrlLeft.output)
        assertTrue(ctrlLeft.releasedArmed)
        assertEquals(TerminalStickyModifierState.Mode.OFF, state.ctrl)

        state.tapCtrl(7500L)
        val ctrlRight = state.applyToInput("\u001b[C")
        assertEquals("\u001b[1;5C", ctrlRight.output)

        state.tapAlt(8000L)
        val altUp = state.applyToInput("\u001b[A")
        assertEquals("\u001b[1;3A", altUp.output)

        state.tapCtrl(8500L)
        val ctrlPgUp = state.applyToInput("\u001b[5~")
        assertEquals("\u001b[5;5~", ctrlPgUp.output)

        state.tapCtrl(9000L)
        state.tapAlt(9050L)
        val ctrlAltHome = state.applyToInput("\u001b[H")
        assertEquals("\u001b[1;7H", ctrlAltHome.output)
        assertTrue(ctrlAltHome.releasedArmed)
    }
}
