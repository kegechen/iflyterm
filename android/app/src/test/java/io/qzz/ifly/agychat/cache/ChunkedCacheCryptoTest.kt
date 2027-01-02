package io.qzz.ifly.agychat.cache

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import java.io.ByteArrayInputStream
import java.io.File
import java.io.IOException
import java.io.RandomAccessFile
import java.security.InvalidKeyException
import java.security.KeyStoreException
import java.security.ProviderException
import java.security.SecureRandom
import java.security.UnrecoverableKeyException
import java.util.concurrent.atomic.AtomicInteger
import javax.crypto.AEADBadTagException
import javax.crypto.SecretKey

/**
 * Pure-JVM red-team unit tests for [ChunkedCacheCrypto] and [ChunkedEncryptedRandomReader] (T5).
 * Strictly zero `org.json.*` or Android runtime dependencies.
 */
class ChunkedCacheCryptoTest {

    private fun newTempDir(prefix: String): File {
        val dir = File(System.getProperty("java.io.tmpdir"), "$prefix-${System.nanoTime()}")
        assertTrue(dir.mkdirs())
        return dir
    }

    private fun deterministicBytes(len: Int, seed: Int = 17): ByteArray {
        return ByteArray(len) { idx -> ((idx * 31 + seed) and 0xFF).toByte() }
    }

    @Test
    fun roundTrip_zeroSingleExactAndMultiChunkBoundaries() {
        val kp = InMemoryCacheKeyProvider()
        val crypto = ChunkedCacheCrypto(kp)
        val aad = CacheCryptoAad(
            hostId = "host_alpha_01",
            cacheKey = "abc123",
            variant = "orig",
            fileId = "blob_1"
        )
        val sizes = listOf(
            0,
            1,
            17,
            ChunkedCacheCrypto.CHUNK_PLAIN_BYTES - 1,
            ChunkedCacheCrypto.CHUNK_PLAIN_BYTES,
            ChunkedCacheCrypto.CHUNK_PLAIN_BYTES + 1,
            ChunkedCacheCrypto.CHUNK_PLAIN_BYTES * 3 + 513
        )
        for (sz in sizes) {
            val plain = deterministicBytes(sz, seed = sz + 5)
            val enc = crypto.encryptBytes(plain, aad)
            assertEquals(1, enc.keyEpoch)
            assertEquals(
                "encrypted size must match exact formula for plainSize=$sz",
                ChunkedCacheCrypto.expectedEncryptedFileLength(sz.toLong()),
                enc.bytes.size.toLong()
            )
            // Ciphertext must never leak plaintext chunks
            if (sz >= 32) {
                val sample = String(plain.copyOfRange(0, 32), Charsets.ISO_8859_1)
                assertFalse(String(enc.bytes, Charsets.ISO_8859_1).contains(sample))
            }
            val dec = crypto.decryptBytes(enc.bytes, aad, expectedKeyEpoch = 1)
            assertArrayEquals("round-trip mismatch at size=$sz", plain, dec)
        }
    }

    @Test
    fun unknownLengthLargeStream_encryptsViaZeroPlaintextStagingAndRoundTrips() {
        val tmp = newTempDir("ift-chunk-stage")
        try {
            val kp = InMemoryCacheKeyProvider()
            val crypto = ChunkedCacheCrypto(kp)
            val aad = CacheCryptoAad("host_1", "k_large", "orig", "b_99")
            // > 256 KiB triggers encrypted staging path for unknown length (-1L)
            val plain = deterministicBytes(320 * 1024 + 777, seed = 91)
            val dest = File(tmp, "large.enc")

            val res = crypto.encryptStreamToFile(
                input = ByteArrayInputStream(plain),
                knownPlainSize = -1L,
                destFile = dest,
                aad = aad
            )
            assertEquals(plain.size.toLong(), res.plainSize)
            assertEquals(ChunkedCacheCrypto.expectedEncryptedFileLength(plain.size.toLong()), res.encryptedSize)
            assertEquals(1, res.keyEpoch)
            // Staging temp file must be cleaned up
            val leftover = tmp.listFiles()?.filter { it.name.startsWith(".stage.") }.orEmpty()
            assertTrue("staging temp file leaked: $leftover", leftover.isEmpty())

            val decrypted = crypto.decryptFileToBytes(dest, aad, expectedKeyEpoch = 1)
            assertArrayEquals(plain, decrypted)
        } finally {
            CachePrivacyConfig.deleteRecursively(tmp)
        }
    }

    @Test
    fun antiTruncation_cutLastChunkTailAndDropFinalChunk_alwaysThrowAEADBadTag() {
        val kp = InMemoryCacheKeyProvider()
        val crypto = ChunkedCacheCrypto(kp)
        val aad = CacheCryptoAad("host_1", "file_k", "orig", "blob_7")
        val plain = deterministicBytes(ChunkedCacheCrypto.CHUNK_PLAIN_BYTES * 2 + 1234)
        val enc = crypto.encryptBytes(plain, aad).bytes

        // 1. Cut 1 byte off the tail of the final chunk
        assertThrowsAEAD("tail 1B truncation") {
            crypto.decryptBytes(enc.copyOf(enc.size - 1), aad)
        }

        // 2. Drop the entire final chunk (leaving only header + chunk 0 + chunk 1)
        val droppedLastChunkLen = ChunkedCacheCrypto.FIXED_HEADER_BYTES +
            ChunkedCacheCrypto.FULL_CHUNK_CIPHER_BYTES * 2
        assertThrowsAEAD("dropped final chunk") {
            crypto.decryptBytes(enc.copyOf(droppedLastChunkLen), aad)
        }

        // 3. Even if an attacker also rewrites PlainSize in header to match 2 chunks,
        //    wrapped-DEK AAD binds PlainSize AND chunk 1 was authenticated with isFinal=0!
        val forged = enc.copyOf(droppedLastChunkLen)
        val forgedPlainSize = ChunkedCacheCrypto.CHUNK_PLAIN_BYTES.toLong() * 2L
        for (i in 0 until 8) {
            forged[10 + i] = (forgedPlainSize ushr ((7 - i) * 8)).toByte()
        }
        assertThrowsAEAD("forged header plainSize truncation") {
            crypto.decryptBytes(forged, aad)
        }

        // 4. Appending trailing garbage byte must also fail closed
        val appended = enc + byteArrayOf(0x42)
        assertThrowsAEAD("trailing byte append") {
            crypto.decryptBytes(appended, aad)
        }
    }

    @Test
    fun tamperAndSwap_middleChunkMutation_chunkSwap_crossFileAndCrossEpoch_throwAEADBadTag() {
        val kp = InMemoryCacheKeyProvider()
        val crypto = ChunkedCacheCrypto(kp)
        val aadA = CacheCryptoAad("host_1", "path_a", "orig", "blob_a")
        val aadB = CacheCryptoAad("host_1", "path_b", "orig", "blob_b")
        val aadOtherHost = CacheCryptoAad("host_2", "path_a", "orig", "blob_a")
        val aadOtherVariant = CacheCryptoAad("host_1", "path_a", "thumb_360", "blob_a")

        val plain = deterministicBytes(ChunkedCacheCrypto.CHUNK_PLAIN_BYTES * 2 + 500)
        val encA = crypto.encryptBytes(plain, aadA).bytes

        // 1. Flip 1 bit in middle chunk (chunk 1)
        val mutatedMid = encA.copyOf()
        val chunk1Start = ChunkedCacheCrypto.FIXED_HEADER_BYTES + ChunkedCacheCrypto.FULL_CHUNK_CIPHER_BYTES
        mutatedMid[chunk1Start + 100] = (mutatedMid[chunk1Start + 100].toInt() xor 0x01).toByte()
        assertThrowsAEAD("middle chunk 1-bit flip") {
            crypto.decryptBytes(mutatedMid, aadA)
        }

        // 2. Swap chunk 0 and chunk 1 (both are full 64 KiB chunks)
        val swapped = encA.copyOf()
        val chunk0Start = ChunkedCacheCrypto.FIXED_HEADER_BYTES
        val chunkLen = ChunkedCacheCrypto.FULL_CHUNK_CIPHER_BYTES
        val tmpChunk = swapped.copyOfRange(chunk0Start, chunk0Start + chunkLen)
        System.arraycopy(swapped, chunk1Start, swapped, chunk0Start, chunkLen)
        System.arraycopy(tmpChunk, 0, swapped, chunk1Start, chunkLen)
        assertThrowsAEAD("swapped chunk 0 and chunk 1") {
            crypto.decryptBytes(swapped, aadA)
        }

        // 3. Cross-file / cross-host / cross-variant transplant
        assertThrowsAEAD("cross-file transplant") { crypto.decryptBytes(encA, aadB) }
        assertThrowsAEAD("cross-host transplant") { crypto.decryptBytes(encA, aadOtherHost) }
        assertThrowsAEAD("cross-variant transplant") { crypto.decryptBytes(encA, aadOtherVariant) }

        // 4. Cross-epoch replay rejection (both via expectedKeyEpoch check AND via KEK rotation)
        assertThrowsAEAD("wrong expectedKeyEpoch") {
            crypto.decryptBytes(encA, aadA, expectedKeyEpoch = 2)
        }
        val newEpoch = crypto.cryptoShredRotateKey("test_shred")
        assertEquals(2, newEpoch)
        assertThrowsAEAD("crypto-shredded old ciphertext") {
            crypto.decryptBytes(encA, aadA, expectedKeyEpoch = null)
        }
    }

    @Test
    fun randomReader_crossChunkReadsBoundaryEofAndTamperDetection() {
        val tmp = newTempDir("ift-random-read")
        try {
            val kp = InMemoryCacheKeyProvider()
            val crypto = ChunkedCacheCrypto(kp)
            val aad = CacheCryptoAad("host_1", "audio_1", "orig", "blob_audio")
            val plain = deterministicBytes(ChunkedCacheCrypto.CHUNK_PLAIN_BYTES * 2 + 4099, seed = 37)
            val file = File(tmp, "audio.enc")
            crypto.encryptStreamToFile(ByteArrayInputStream(plain), plain.size.toLong(), file, aad)

            crypto.openRandomReader(file, aad, expectedKeyEpoch = 1).use { reader ->
                assertEquals(plain.size.toLong(), reader.size)

                // Read spanning chunk 0 -> chunk 1 boundary
                val boundaryPos = (ChunkedCacheCrypto.CHUNK_PLAIN_BYTES - 128).toLong()
                val buf = ByteArray(512)
                val n1 = reader.readAt(boundaryPos, buf, 0, 512)
                assertEquals(512, n1)
                assertArrayEquals(
                    plain.copyOfRange(boundaryPos.toInt(), boundaryPos.toInt() + 512),
                    buf
                )

                // Read spanning chunk 1 -> chunk 2 (final chunk) with non-zero buffer offset
                val pos2 = (ChunkedCacheCrypto.CHUNK_PLAIN_BYTES * 2 - 50).toLong()
                val buf2 = ByteArray(300)
                val n2 = reader.readAt(pos2, buf2, 20, 200)
                assertEquals(200, n2)
                assertArrayEquals(
                    plain.copyOfRange(pos2.toInt(), pos2.toInt() + 200),
                    buf2.copyOfRange(20, 220)
                )

                // Read past EOF returns partial then -1 at exact EOF
                val tailPos = (plain.size - 10).toLong()
                val tailBuf = ByteArray(64)
                val nTail = reader.readAt(tailPos, tailBuf, 0, 64)
                assertEquals(10, nTail)
                assertArrayEquals(plain.copyOfRange(plain.size - 10, plain.size), tailBuf.copyOf(10))
                assertEquals(-1, reader.readAt(plain.size.toLong(), tailBuf, 0, 10))
                assertEquals(-1, reader.readAt(plain.size.toLong() + 999L, tailBuf, 0, 10))

                // Random backward seek back into chunk 0
                val headBuf = ByteArray(100)
                assertEquals(100, reader.readAt(7L, headBuf, 0, 100))
                assertArrayEquals(plain.copyOfRange(7, 107), headBuf)
            }

            // Truncated file on disk must be rejected at openRandomReader
            val truncatedFile = File(tmp, "audio_trunc.enc")
            truncatedFile.writeBytes(file.readBytes().copyOf(file.length().toInt() - 5))
            assertThrowsAEAD("truncated random reader open") {
                crypto.openRandomReader(truncatedFile, aad, expectedKeyEpoch = 1)
            }

            // Tampered chunk 2 detected when random reader reads chunk 2
            val tamperedFile = File(tmp, "audio_tampered.enc")
            tamperedFile.writeBytes(file.readBytes())
            RandomAccessFile(tamperedFile, "rw").use { raf ->
                val targetOff = raf.length() - 25L
                raf.seek(targetOff)
                val b = raf.read()
                raf.seek(targetOff)
                raf.write(b xor 0xFF)
            }
            crypto.openRandomReader(tamperedFile, aad, expectedKeyEpoch = 1).use { reader ->
                // Chunk 0 still authenticates
                val okBuf = ByteArray(32)
                assertEquals(32, reader.readAt(0L, okBuf, 0, 32))
                // Reading chunk 2 must fail with IOException wrapping AEADBadTagException
                var failedWithAead = false
                try {
                    reader.readAt((ChunkedCacheCrypto.CHUNK_PLAIN_BYTES * 2 + 10).toLong(), okBuf, 0, 32)
                } catch (e: IOException) {
                    failedWithAead = e.cause is AEADBadTagException
                }
                assertTrue("tampered chunk 2 must fail with AEADBadTagException cause", failedWithAead)
            }
        } finally {
            CachePrivacyConfig.deleteRecursively(tmp)
        }
    }

    @Test
    fun keystoreRecovery_rotatesOnceOnTransientInvalidation_andDegradesToMemoryOnlyWithoutPlaintextOnPermanentFailure() {
        val tmp = newTempDir("ift-ks-recovery")
        try {
            // Part A: Transient Keystore invalidation -> rotates keyEpoch and succeeds cleanly.
            val rotatedCalls = AtomicInteger(0)
            val degradedCalls = AtomicInteger(0)
            val rng = SecureRandom()
            var failFirst = true
            val flakyProvider = object : CacheKeyProvider {
                private var ep = 1
                private var k: SecretKey = InMemoryCacheKeyProvider.generateAes256Key(rng)
                override val currentKeyEpoch: Int get() = ep
                override fun getOrCreateKey(): SecretKey {
                    if (failFirst) {
                        failFirst = false
                        throw CacheKeyUnavailableException("simulated invalidated key", UnrecoverableKeyException("invalidated"))
                    }
                    return k
                }
                override fun getExistingKey(): SecretKey = k
                override fun rotateKey(): Int {
                    ep++
                    k = InMemoryCacheKeyProvider.generateAes256Key(rng)
                    return ep
                }
                override fun destroyKey(): Int {
                    ep++
                    return ep
                }
            }
            val listener = object : CacheKeyRecoveryListener {
                override fun onKeyRotatedCryptoShred(newKeyEpoch: Int, reason: String) {
                    rotatedCalls.incrementAndGet()
                }
                override fun onKeystoreUnavailableDegradeToMemoryOnly(reason: String) {
                    degradedCalls.incrementAndGet()
                }
            }
            val cryptoA = ChunkedCacheCrypto(flakyProvider, listener)
            val aad = CacheCryptoAad("host_1", "k1", "orig", "b1")
            val enc = cryptoA.encryptBytes("hello recovered".toByteArray(), aad)
            assertEquals(2, enc.keyEpoch)
            assertEquals(1, rotatedCalls.get())
            assertEquals(0, degradedCalls.get())
            assertEquals("hello recovered", String(cryptoA.decryptBytes(enc.bytes, aad, expectedKeyEpoch = 2)))

            // Part B: Permanent ROM Keystore failure -> degrades privacyConfig to MEMORY_ONLY and writes ZERO plaintext files.
            val prefs = InMemoryCachePrefsStore()
            val privacyConfig = CachePrivacyConfig(
                prefs = prefs,
                freeBytesProvider = { 10L * 1024 * 1024 * 1024 }
            )
            val brokenProvider = InMemoryCacheKeyProvider().apply {
                failGetOrCreate = ProviderException("broken TEE")
                failRotate = KeyStoreException("TEE locked")
            }
            val cryptoB = ChunkedCacheCrypto(brokenProvider, privacyConfig)
            val dest = File(tmp, "must_not_exist.enc")
            var threwUnavailable = false
            try {
                cryptoB.encryptStreamToFile(
                    input = ByteArrayInputStream("top-secret-plaintext".toByteArray()),
                    knownPlainSize = 20L,
                    destFile = dest,
                    aad = aad
                )
            } catch (_: CacheKeyUnavailableException) {
                threwUnavailable = true
            }
            assertTrue("permanent keystore failure must throw CacheKeyUnavailableException", threwUnavailable)
            assertFalse("must NEVER write plaintext or partial file on keystore failure", dest.exists())
            assertTrue("must mark degradedToMemoryOnly=true", privacyConfig.isDegradedToMemoryOnly())
            assertEquals(CachePrivacyMode.MEMORY_ONLY, privacyConfig.getEffectiveMode())
            assertFalse("disk caching must be blocked after degradation", privacyConfig.isDiskAllowed("host_1"))
            assertTrue("memory caching remains available after degradation", privacyConfig.isMemoryAllowed("host_1"))
            assertTrue("tmp dir must remain completely clean", tmp.listFiles().orEmpty().isEmpty())
        } finally {
            CachePrivacyConfig.deleteRecursively(tmp)
        }
    }

    @Test
    fun wrapFreshDek_nonSecretKeySpecKeystoreFailure_neverFallsBackToIv_recoversOnceAndDegradesCleanly() {
        val tmp = newTempDir("ift-ks-nonspec")
        try {
            val aad = CacheCryptoAad("host_1", "k_nonspec", "orig", "b_nonspec")
            val rng = SecureRandom()

            // Part A: Non-SecretKeySpec key failing inside Cipher.init with ProviderException MUST NOT
            // generate a fallbackIv or retry Cipher.init(..., GCMParameterSpec); it must propagate
            // immediately and trigger a single rotateKey() recovery.
            val rotatedA = AtomicInteger(0)
            val degradedA = AtomicInteger(0)
            var fallbackIvAllocatedBeforeRotate = false
            val trackingRng = object : SecureRandom() {
                override fun nextBytes(bytes: ByteArray) {
                    if (rotatedA.get() == 0 && bytes.size == ChunkedCacheCrypto.GCM_IV_BYTES) {
                        fallbackIvAllocatedBeforeRotate = true
                    }
                    rng.nextBytes(bytes)
                }
            }
            val faultyProviderKey = object : SecretKey {
                override fun getAlgorithm(): String = "AES"
                override fun getFormat(): String = "RAW"
                override fun getEncoded(): ByteArray {
                    throw ProviderException("simulated Keystore TEE failure during Cipher.init")
                }
            }
            val providerA = object : CacheKeyProvider {
                private var ep = 1
                private var current: SecretKey = faultyProviderKey
                override val currentKeyEpoch: Int get() = ep
                override fun getOrCreateKey(): SecretKey = current
                override fun getExistingKey(): SecretKey = current
                override fun rotateKey(): Int {
                    ep++
                    current = InMemoryCacheKeyProvider.generateAes256Key(rng)
                    return ep
                }
                override fun destroyKey(): Int {
                    ep++
                    return ep
                }
            }
            val listenerA = object : CacheKeyRecoveryListener {
                override fun onKeyRotatedCryptoShred(newKeyEpoch: Int, reason: String) {
                    rotatedA.incrementAndGet()
                }
                override fun onKeystoreUnavailableDegradeToMemoryOnly(reason: String) {
                    degradedA.incrementAndGet()
                }
            }
            val cryptoA = ChunkedCacheCrypto(providerA, listenerA, trackingRng)
            val encA = cryptoA.encryptBytes("recovered-from-provider-err".toByteArray(), aad)
            assertFalse(
                "non-SecretKeySpec failure must NEVER allocate fallbackIv or retry Cipher.init",
                fallbackIvAllocatedBeforeRotate
            )
            assertEquals(1, rotatedA.get())
            assertEquals(0, degradedA.get())
            assertEquals(2, encA.keyEpoch)
            assertEquals(
                "recovered-from-provider-err",
                String(cryptoA.decryptBytes(encA.bytes, aad, expectedKeyEpoch = 2))
            )

            // Part B: Transient InvalidKeyException from non-SecretKeySpec key triggers single rotateKey() recovery.
            val invalidKeyNonSpec = object : SecretKey {
                override fun getAlgorithm(): String = "AES"
                override fun getFormat(): String = "RAW"
                override fun getEncoded(): ByteArray = ByteArray(3) // Invalid AES key length -> InvalidKeyException
            }
            val rotatedB = AtomicInteger(0)
            val degradedB = AtomicInteger(0)
            val providerB = object : CacheKeyProvider {
                private var ep = 1
                private var current: SecretKey = invalidKeyNonSpec
                override val currentKeyEpoch: Int get() = ep
                override fun getOrCreateKey(): SecretKey = current
                override fun getExistingKey(): SecretKey = current
                override fun rotateKey(): Int {
                    ep++
                    current = InMemoryCacheKeyProvider.generateAes256Key(rng)
                    return ep
                }
                override fun destroyKey(): Int {
                    ep++
                    return ep
                }
            }
            val listenerB = object : CacheKeyRecoveryListener {
                override fun onKeyRotatedCryptoShred(newKeyEpoch: Int, reason: String) {
                    rotatedB.incrementAndGet()
                }
                override fun onKeystoreUnavailableDegradeToMemoryOnly(reason: String) {
                    degradedB.incrementAndGet()
                }
            }
            val cryptoB = ChunkedCacheCrypto(providerB, listenerB)
            val encB = cryptoB.encryptBytes("recovered-from-invalid-key".toByteArray(), aad)
            assertEquals(1, rotatedB.get())
            assertEquals(0, degradedB.get())
            assertEquals(2, encB.keyEpoch)
            assertEquals(
                "recovered-from-invalid-key",
                String(cryptoB.decryptBytes(encB.bytes, aad, expectedKeyEpoch = 2))
            )

            // Part C: Persistent non-SecretKeySpec InvalidKeyException degrades safely to MEMORY_ONLY
            // with ZERO plaintext files on disk and preserves InvalidKeyException as cause.
            val rotateCountC = AtomicInteger(0)
            val destroyCountC = AtomicInteger(0)
            val persistentFaultyProvider = object : CacheKeyProvider {
                private var ep = 1
                override val currentKeyEpoch: Int get() = ep
                override fun getOrCreateKey(): SecretKey = invalidKeyNonSpec
                override fun getExistingKey(): SecretKey = invalidKeyNonSpec
                override fun rotateKey(): Int {
                    rotateCountC.incrementAndGet()
                    ep++
                    return ep
                }
                override fun destroyKey(): Int {
                    destroyCountC.incrementAndGet()
                    ep++
                    return ep
                }
            }
            val privacyConfig = CachePrivacyConfig(
                prefs = InMemoryCachePrefsStore(),
                freeBytesProvider = { 10L * 1024L * 1024L * 1024L }
            )
            val cryptoC = ChunkedCacheCrypto(persistentFaultyProvider, privacyConfig)
            val dest = File(tmp, "must_not_exist_nonspec.enc")
            var caught: CacheKeyUnavailableException? = null
            try {
                cryptoC.encryptStreamToFile(
                    input = ByteArrayInputStream("sensitive-plaintext-must-not-hit-disk".toByteArray()),
                    knownPlainSize = 37L,
                    destFile = dest,
                    aad = aad
                )
            } catch (e: CacheKeyUnavailableException) {
                caught = e
            }
            assertTrue("persistent non-SecretKeySpec failure must throw CacheKeyUnavailableException", caught != null)
            assertTrue(
                "cause must preserve InvalidKeyException (not masked by fallbackIv), got: ${caught!!.cause}",
                caught.cause is InvalidKeyException
            )
            assertEquals(1, rotateCountC.get())
            assertEquals(1, destroyCountC.get())
            assertTrue("must degrade to MEMORY_ONLY", privacyConfig.isDegradedToMemoryOnly())
            assertEquals(CachePrivacyMode.MEMORY_ONLY, privacyConfig.getEffectiveMode())
            assertFalse("disk caching must be disabled after degradation", privacyConfig.isDiskAllowed("host_1"))
            assertFalse("must NEVER write plaintext or partial blob on permanent failure", dest.exists())
            assertTrue("tmp dir must remain completely empty", tmp.listFiles().orEmpty().isEmpty())
        } finally {
            CachePrivacyConfig.deleteRecursively(tmp)
        }
    }

    private fun assertThrowsAEAD(label: String, block: () -> Unit) {
        try {
            block()
            fail("Expected AEADBadTagException for $label")
        } catch (_: AEADBadTagException) {
            // expected
        }
    }
}
