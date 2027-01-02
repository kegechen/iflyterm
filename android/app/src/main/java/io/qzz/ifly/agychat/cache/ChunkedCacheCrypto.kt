package io.qzz.ifly.agychat.cache

import android.media.MediaDataSource
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyPermanentlyInvalidatedException
import android.security.keystore.KeyProperties
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.Closeable
import java.io.DataOutputStream
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.io.RandomAccessFile
import java.nio.ByteBuffer
import java.security.GeneralSecurityException
import java.security.InvalidKeyException
import java.security.KeyStore
import java.security.KeyStoreException
import java.security.ProviderException
import java.security.SecureRandom
import java.security.UnrecoverableKeyException
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import javax.crypto.AEADBadTagException
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec
import javax.crypto.spec.SecretKeySpec

/**
 * Authenticated context bound into both the wrapped-DEK header AAD and every 64 KiB chunk AAD.
 *
 * Length-prefixed serialization prevents boundary/concatenation ambiguity across fields, so
 * swapping ciphertext or chunks across hosts, cache keys, variants, or immutable blob file IDs
 * always fails AES-GCM authentication with [AEADBadTagException].
 */
data class CacheCryptoAad(
    val hostId: String,
    val cacheKey: String,
    val variant: String,
    val fileId: String = ""
) {
    internal fun encodeCanonical(): ByteArray {
        val baos = ByteArrayOutputStream(96)
        val dos = DataOutputStream(baos)
        writeUtf8(dos, hostId)
        writeUtf8(dos, cacheKey)
        writeUtf8(dos, variant)
        writeUtf8(dos, fileId)
        dos.flush()
        return baos.toByteArray()
    }

    private fun writeUtf8(dos: DataOutputStream, value: String) {
        val bytes = value.toByteArray(Charsets.UTF_8)
        dos.writeInt(bytes.size)
        dos.write(bytes)
    }
}

/**
 * Parsed immutable header of an `IFTC1` chunked encrypted cache blob.
 */
data class ChunkedBlobHeader(
    val version: Int,
    val keyEpoch: Int,
    val plainSize: Long,
    val headerPrefix: ByteArray,
    val kekIv: ByteArray,
    val wrappedDek: ByteArray
) {
    val chunkCount: Int
        get() = ChunkedCacheCrypto.expectedChunkCount(plainSize)

    val expectedFileSize: Long
        get() = ChunkedCacheCrypto.expectedEncryptedFileLength(plainSize)

    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is ChunkedBlobHeader) return false
        return version == other.version &&
            keyEpoch == other.keyEpoch &&
            plainSize == other.plainSize &&
            headerPrefix.contentEquals(other.headerPrefix) &&
            kekIv.contentEquals(other.kekIv) &&
            wrappedDek.contentEquals(other.wrappedDek)
    }

    override fun hashCode(): Int {
        var result = version
        result = 31 * result + keyEpoch
        result = 31 * result + plainSize.hashCode()
        result = 31 * result + headerPrefix.contentHashCode()
        result = 31 * result + kekIv.contentHashCode()
        result = 31 * result + wrappedDek.contentHashCode()
        return result
    }
}

/**
 * Signals that the KEK provider (e.g., Android Keystore) cannot supply or create a valid KEK.
 */
class CacheKeyUnavailableException(message: String, cause: Throwable? = null) :
    IOException(message, cause)

/**
 * Injectable KEK provider decoupling [ChunkedCacheCrypto] from Android Keystore for pure-JVM tests.
 */
interface CacheKeyProvider {
    /** Monotonically increasing key generation epoch; bumped on every crypto-shredding rotation. */
    val currentKeyEpoch: Int

    /** Returns an existing KEK or creates one when none exists yet. */
    @Throws(CacheKeyUnavailableException::class)
    fun getOrCreateKey(): SecretKey

    /** Read-only lookup for decryption; MUST NOT silently generate a fresh key. */
    @Throws(CacheKeyUnavailableException::class)
    fun getExistingKey(): SecretKey?

    /**
     * Crypto-shredding rotation: deletes the current KEK, bumps [currentKeyEpoch], and generates
     * a brand-new KEK. Returns the new [currentKeyEpoch].
     */
    @Throws(CacheKeyUnavailableException::class)
    fun rotateKey(): Int

    /**
     * Deletes the current KEK and bumps [currentKeyEpoch] without immediately creating a replacement.
     */
    fun destroyKey(): Int
}

/**
 * Pure-JVM in-memory AES-256 KEK provider for unit tests (also supports fault injection).
 */
class InMemoryCacheKeyProvider(
    initialEpoch: Int = 1,
    initialKey: SecretKey? = null,
    private val rng: SecureRandom = SecureRandom()
) : CacheKeyProvider {
    private val lock = Any()
    private val epoch = AtomicInteger(initialEpoch.coerceAtLeast(1))

    @Volatile
    private var key: SecretKey? = initialKey ?: generateAes256Key(rng)

    @Volatile
    var failGetOrCreate: Throwable? = null

    @Volatile
    var failGetExisting: Throwable? = null

    @Volatile
    var failRotate: Throwable? = null

    override val currentKeyEpoch: Int
        get() = epoch.get()

    override fun getOrCreateKey(): SecretKey {
        failGetOrCreate?.let { throw CacheKeyUnavailableException("injected getOrCreate failure", it) }
        synchronized(lock) {
            key?.let { return it }
            val created = generateAes256Key(rng)
            key = created
            return created
        }
    }

    override fun getExistingKey(): SecretKey? {
        failGetExisting?.let { throw CacheKeyUnavailableException("injected getExisting failure", it) }
        synchronized(lock) {
            return key
        }
    }

    override fun rotateKey(): Int {
        failRotate?.let { throw CacheKeyUnavailableException("injected rotate failure", it) }
        synchronized(lock) {
            val next = epoch.incrementAndGet()
            key = generateAes256Key(rng)
            return next
        }
    }

    override fun destroyKey(): Int {
        synchronized(lock) {
            key = null
            return epoch.incrementAndGet()
        }
    }

    fun forceReplaceKeyWithoutEpochBump(newKey: SecretKey = generateAes256Key(rng)) {
        synchronized(lock) {
            key = newKey
        }
    }

    companion object {
        fun generateAes256Key(rng: SecureRandom = SecureRandom()): SecretKey {
            val raw = ByteArray(32).also { rng.nextBytes(it) }
            return SecretKeySpec(raw, "AES")
        }
    }
}

/**
 * Production Android Keystore KEK provider using dedicated alias `iflyterm_preview_cache_kek_v1`
 * (strictly isolated from `iflyterm_secret_kek_v1` credentials KEK).
 *
 * Intentionally does NOT set `setUserAuthenticationRequired(true)` so lock-screen/background audio
 * playback via [ChunkedEncryptedMediaDataSource] continues uninterrupted.
 */
class AndroidKeystoreCacheKeyProvider(
    private val epochStore: CachePrefsStore,
    private val keyAlias: String = DEFAULT_KEY_ALIAS
) : CacheKeyProvider {
    private val lock = Any()
    private val epoch = AtomicInteger(
        epochStore.getInt(PREF_KEY_EPOCH, 1).coerceAtLeast(1)
    )

    @Volatile
    private var cachedKey: SecretKey? = null

    override val currentKeyEpoch: Int
        get() = epoch.get()

    override fun getOrCreateKey(): SecretKey {
        cachedKey?.let { return it }
        synchronized(lock) {
            cachedKey?.let { return it }
            try {
                val ks = KeyStore.getInstance(KEYSTORE_PROVIDER).apply { load(null) }
                val existing = ks.getKey(keyAlias, null) as? SecretKey
                if (existing != null) {
                    cachedKey = existing
                    return existing
                }
                val created = generateKeystoreAes256GcmKey(keyAlias)
                cachedKey = created
                return created
            } catch (t: Throwable) {
                throw CacheKeyUnavailableException("AndroidKeyStore KEK unavailable: ${t.message}", t)
            }
        }
    }

    override fun getExistingKey(): SecretKey? {
        cachedKey?.let { return it }
        synchronized(lock) {
            cachedKey?.let { return it }
            try {
                val ks = KeyStore.getInstance(KEYSTORE_PROVIDER).apply { load(null) }
                val existing = ks.getKey(keyAlias, null) as? SecretKey
                if (existing != null) {
                    cachedKey = existing
                }
                return existing
            } catch (t: Throwable) {
                throw CacheKeyUnavailableException("AndroidKeyStore lookup failed: ${t.message}", t)
            }
        }
    }

    override fun rotateKey(): Int {
        synchronized(lock) {
            cachedKey = null
            runCatching {
                val ks = KeyStore.getInstance(KEYSTORE_PROVIDER).apply { load(null) }
                if (ks.containsAlias(keyAlias)) {
                    ks.deleteEntry(keyAlias)
                }
            }
            val nextEpoch = bumpEpochLocked()
            try {
                cachedKey = generateKeystoreAes256GcmKey(keyAlias)
                return nextEpoch
            } catch (t: Throwable) {
                throw CacheKeyUnavailableException("AndroidKeyStore KEK rotation failed: ${t.message}", t)
            }
        }
    }

    override fun destroyKey(): Int {
        synchronized(lock) {
            cachedKey = null
            runCatching {
                val ks = KeyStore.getInstance(KEYSTORE_PROVIDER).apply { load(null) }
                if (ks.containsAlias(keyAlias)) {
                    ks.deleteEntry(keyAlias)
                }
            }
            return bumpEpochLocked()
        }
    }

    private fun bumpEpochLocked(): Int {
        val next = epoch.incrementAndGet()
        epochStore.putInt(PREF_KEY_EPOCH, next)
        return next
    }

    private fun generateKeystoreAes256GcmKey(alias: String): SecretKey {
        val kg = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE_PROVIDER)
        val spec = KeyGenParameterSpec.Builder(
            alias,
            KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT
        )
            .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
            .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
            .setKeySize(256)
            .setRandomizedEncryptionRequired(true)
            .build()
        kg.init(spec)
        return kg.generateKey()
    }

    companion object {
        const val KEYSTORE_PROVIDER = "AndroidKeyStore"
        const val DEFAULT_KEY_ALIAS = "iflyterm_preview_cache_kek_v1"
        const val PREF_KEY_EPOCH = "cache_crypto_key_epoch_v1"
    }
}

/**
 * Callback invoked when [ChunkedCacheCrypto] recovers from a broken/invalidated Keystore KEK or
 * degrades to [CachePrivacyMode.MEMORY_ONLY] (Fail-Closed: NEVER degrades to plaintext on disk).
 */
interface CacheKeyRecoveryListener {
    /**
     * Called after the KEK is rotated and [newKeyEpoch] is bumped; listener must delete stale
     * on-disk ciphertext encrypted under older epochs.
     */
    fun onKeyRotatedCryptoShred(newKeyEpoch: Int, reason: String)

    /**
     * Called when KEK creation/rotation still fails; listener must force in-process `MEMORY_ONLY`
     * mode and delete any disk cache without ever writing plaintext.
     */
    fun onKeystoreUnavailableDegradeToMemoryOnly(reason: String)
}

/**
 * Truncation-resistant 64 KiB chunked AES-256-GCM encryption engine (`IFTC1`).
 *
 * Binary layout:
 * ```
 * Header (78 bytes):
 *   [0..4]   Magic       = "IFTC1" (5 bytes ASCII)
 *   [5]      Version     = 0x01 (1 byte)
 *   [6..9]   KeyEpoch    = int32 BE (4 bytes)
 *   [10..17] PlainSize   = int64 BE (8 bytes)
 *   [18..29] KEK_IV      = 12 bytes random GCM IV
 *   [30..77] WrappedDEK  = 32B DEK + 16B GCM Tag (48 bytes)
 *                          AAD = headerPrefix(18B) || canonical(aad) || 0x00
 *
 * Body (N = max(1, ceil(PlainSize / 65536)) chunks):
 *   For chunkIndex in 0 until N:
 *     chunkIv    = 12 bytes random GCM IV
 *     ciphertext = AES-256-GCM(DEK, chunkIv, plainChunk,
 *                              AAD = headerPrefix(18B) || canonical(aad) || 0x01 ||
 *                                    chunkIndex(4B BE) || isFinal(1B: 1 iff last chunk else 0))
 *                  (length = plainChunkLen + 16B GCM tag)
 * ```
 *
 * Security guarantees:
 * - Fresh random 256-bit DEK and fresh 96-bit IVs for header wrap and every 64 KiB chunk.
 * - Truncating the final chunk, dropping trailing chunks, reordering chunks, mutating header
 *   fields, or transplanting ciphertext across files/hosts/variants/epochs fails authentication
 *   with [AEADBadTagException].
 * - Peak memory during streaming encrypt/decrypt is bounded (< 256 KiB).
 * - Fail-Closed Keystore recovery: rotates KEK + bumps keyEpoch once on invalidation; if Keystore
 *   remains unusable, forces [CachePrivacyMode.MEMORY_ONLY] and NEVER writes plaintext to disk.
 */
class ChunkedCacheCrypto(
    private val keyProvider: CacheKeyProvider,
    private val recoveryListener: CacheKeyRecoveryListener? = null,
    private val rng: SecureRandom = SecureRandom()
) {
    val currentKeyEpoch: Int
        get() = keyProvider.currentKeyEpoch

    /**
     * Crypto-shreds all ciphertext encrypted under previous keys by destroying/rotating the KEK
     * and bumping [currentKeyEpoch]. Notifies [recoveryListener] if registered.
     */
    fun cryptoShredRotateKey(reason: String = "manual_wipe"): Int {
        return try {
            val newEpoch = keyProvider.rotateKey()
            recoveryListener?.onKeyRotatedCryptoShred(newEpoch, reason)
            newEpoch
        } catch (t: Throwable) {
            val bumped = runCatching { keyProvider.destroyKey() }.getOrDefault(keyProvider.currentKeyEpoch)
            recoveryListener?.onKeystoreUnavailableDegradeToMemoryOnly(
                "Keystore rotate failed ($reason): ${t.message}"
            )
            bumped
        }
    }

    /**
     * Encrypts [plaintext] into the `IFTC1` chunked binary format.
     * Returns the serialized ciphertext bytes along with the [keyEpoch] stamped into its header.
     */
    @Throws(IOException::class, GeneralSecurityException::class)
    fun encryptBytes(plaintext: ByteArray, aad: CacheCryptoAad): EncryptedBytesResult {
        val out = ByteArrayOutputStream(expectedEncryptedFileLength(plaintext.size.toLong()).toInt())
        val epoch = encryptStream(
            input = ByteArrayInputStream(plaintext),
            plainSize = plaintext.size.toLong(),
            output = out,
            aad = aad
        )
        return EncryptedBytesResult(bytes = out.toByteArray(), keyEpoch = epoch)
    }

    /**
     * Decrypts and authenticates an `IFTC1` byte array, verifying header, chunk count, [isFinal]
     * tag, and [expectedKeyEpoch] (when non-null).
     */
    @Throws(IOException::class, GeneralSecurityException::class)
    fun decryptBytes(
        ciphertext: ByteArray,
        aad: CacheCryptoAad,
        expectedKeyEpoch: Int? = null
    ): ByteArray {
        val out = ByteArrayOutputStream(
            (ciphertext.size - FIXED_HEADER_BYTES).coerceAtLeast(0)
        )
        decryptStream(
            input = ByteArrayInputStream(ciphertext),
            totalEncryptedLength = ciphertext.size.toLong(),
            output = out,
            aad = aad,
            expectedKeyEpoch = expectedKeyEpoch
        )
        return out.toByteArray()
    }

    /**
     * Streams [plainSize] plaintext bytes from [input] into [output] in 64 KiB encrypted chunks.
     * Returns the [keyEpoch] used to wrap the DEK.
     */
    @Throws(IOException::class, GeneralSecurityException::class)
    fun encryptStream(
        input: InputStream,
        plainSize: Long,
        output: OutputStream,
        aad: CacheCryptoAad
    ): Int {
        require(plainSize >= 0L) { "plainSize must be non-negative: $plainSize" }
        val canonicalAad = aad.encodeCanonical()
        val wrapped = wrapFreshDekWithRecovery(plainSize, canonicalAad)
        val dekBytes = wrapped.dekBytes
        try {
            output.write(wrapped.headerBytes)
            val dekKey = SecretKeySpec(dekBytes, "AES")
            val totalChunks = expectedChunkCount(plainSize)
            val plainBuf = ByteArray(CHUNK_PLAIN_BYTES)
            var remaining = plainSize

            for (chunkIndex in 0 until totalChunks) {
                val expectedChunkPlainLen = if (plainSize == 0L) {
                    0
                } else {
                    minOf(remaining, CHUNK_PLAIN_BYTES.toLong()).toInt()
                }
                var filled = 0
                while (filled < expectedChunkPlainLen) {
                    val n = input.read(plainBuf, filled, expectedChunkPlainLen - filled)
                    if (n < 0) {
                        throw IOException(
                            "Unexpected EOF while encrypting chunk $chunkIndex: expected $plainSize bytes, short by ${remaining - filled}"
                        )
                    }
                    filled += n
                }
                remaining -= filled
                val isFinal = chunkIndex == totalChunks - 1
                val chunkIv = ByteArray(GCM_IV_BYTES).also { rng.nextBytes(it) }
                val cipher = Cipher.getInstance(AES_GCM)
                cipher.init(Cipher.ENCRYPT_MODE, dekKey, GCMParameterSpec(GCM_TAG_BITS, chunkIv))
                cipher.updateAAD(
                    buildChunkAad(wrapped.headerPrefix, canonicalAad, chunkIndex, isFinal)
                )
                val encryptedChunk = cipher.doFinal(plainBuf, 0, filled)
                output.write(chunkIv)
                output.write(encryptedChunk)
            }
            // Reject trailing unread bytes so plainSize always matches exact stream length.
            if (input.read() != -1) {
                throw IOException("Input stream exceeded declared plainSize=$plainSize")
            }
            output.flush()
            return wrapped.keyEpoch
        } finally {
            dekBytes.fill(0)
        }
    }

    /**
     * Encrypts an input stream of known OR unknown length directly into [destFile] without ever
     * writing plaintext to disk (peak memory < 256 KiB).
     *
     * When [knownPlainSize] >= 0, streams in a single pass.
     * When [knownPlainSize] < 0:
     * - Streams <= 256 KiB are buffered in RAM and encrypted in a single pass.
     * - Larger streams are staged via a temporary 64 KiB AES-256-GCM encrypted staging file in the
     *   same directory (zero plaintext on disk), then re-wrapped with exact final `PlainSize` AAD.
     */
    @Throws(IOException::class, GeneralSecurityException::class)
    fun encryptStreamToFile(
        input: InputStream,
        knownPlainSize: Long,
        destFile: File,
        aad: CacheCryptoAad,
        maxPlainBytes: Long = Long.MAX_VALUE
    ): EncryptedFileResult {
        ensurePrivateParentDir(destFile)
        if (knownPlainSize >= 0L) {
            if (knownPlainSize > maxPlainBytes) {
                throw IOException("Plaintext size $knownPlainSize exceeds maxPlainBytes=$maxPlainBytes")
            }
            val epoch = writeEncryptedFileAtomic(destFile) { fos ->
                encryptStream(input, knownPlainSize, fos, aad)
            }
            return EncryptedFileResult(
                plainSize = knownPlainSize,
                encryptedSize = destFile.length(),
                keyEpoch = epoch
            )
        }

        // Unknown length: buffer up to 256 KiB in RAM first to keep small payloads single-pass.
        val probeLimit = minOf(UNKNOWN_LEN_RAM_THRESHOLD.toLong(), maxPlainBytes).toInt()
        val ramBuf = ByteArrayOutputStream(minOf(probeLimit, 16 * 1024).coerceAtLeast(64))
        val readBuf = ByteArray(16 * 1024)
        var totalRead = 0L
        var overflowByte: ByteArray? = null
        var overflowLen = 0
        while (true) {
            val n = input.read(readBuf)
            if (n < 0) break
            if (totalRead + n > maxPlainBytes) {
                throw IOException("Stream exceeded maxPlainBytes=$maxPlainBytes")
            }
            if (totalRead + n <= probeLimit) {
                ramBuf.write(readBuf, 0, n)
                totalRead += n
            } else {
                overflowByte = readBuf.copyOf(n)
                overflowLen = n
                break
            }
        }
        if (overflowByte == null) {
            val bytes = ramBuf.toByteArray()
            val epoch = writeEncryptedFileAtomic(destFile) { fos ->
                encryptStream(ByteArrayInputStream(bytes), bytes.size.toLong(), fos, aad)
            }
            return EncryptedFileResult(
                plainSize = bytes.size.toLong(),
                encryptedSize = destFile.length(),
                keyEpoch = epoch
            )
        }

        // Large unknown-length stream (>256 KiB): stage via ephemeral in-memory AES-256-GCM key so
        // ZERO plaintext ever touches disk while measuring exact length.
        val stageFile = File(destFile.parentFile, ".stage.${System.nanoTime()}.${rng.nextInt() and 0x7FFFFFFF}.tmp")
        val stageKeyBytes = ByteArray(DEK_BYTES).also { rng.nextBytes(it) }
        val stageKey = SecretKeySpec(stageKeyBytes, "AES")
        val stageLengths = ArrayList<Int>(32)
        try {
            createPrivateFile(stageFile)
            val prefixBytes = ramBuf.toByteArray()
            var stagePlainTotal = 0L
            FileOutputStream(stageFile).use { stageOut ->
                val chunkBuf = ByteArray(CHUNK_PLAIN_BYTES)
                var chunkFill = 0
                var stageChunkIdx = 0

                fun flushStageChunk() {
                    if (chunkFill <= 0) return
                    val iv = ByteArray(GCM_IV_BYTES).also { rng.nextBytes(it) }
                    val c = Cipher.getInstance(AES_GCM)
                    c.init(Cipher.ENCRYPT_MODE, stageKey, GCMParameterSpec(GCM_TAG_BITS, iv))
                    c.updateAAD(intToBeBytes(stageChunkIdx))
                    val ct = c.doFinal(chunkBuf, 0, chunkFill)
                    stageOut.write(iv)
                    stageOut.write(ct)
                    stageLengths.add(chunkFill)
                    stagePlainTotal += chunkFill
                    stageChunkIdx++
                    chunkFill = 0
                }

                fun feedBuffer(src: ByteArray, len: Int) {
                    var off = 0
                    while (off < len) {
                        val copy = minOf(len - off, CHUNK_PLAIN_BYTES - chunkFill)
                        System.arraycopy(src, off, chunkBuf, chunkFill, copy)
                        chunkFill += copy
                        off += copy
                        if (chunkFill == CHUNK_PLAIN_BYTES) {
                            flushStageChunk()
                        }
                    }
                }

                feedBuffer(prefixBytes, prefixBytes.size)
                feedBuffer(overflowByte, overflowLen)
                while (true) {
                    val n = input.read(readBuf)
                    if (n < 0) break
                    if (stagePlainTotal + chunkFill + n > maxPlainBytes) {
                        throw IOException("Stream exceeded maxPlainBytes=$maxPlainBytes")
                    }
                    feedBuffer(readBuf, n)
                }
                flushStageChunk()
                stageOut.flush()
            }

            // Re-stream decrypted staging chunks directly into final IFTC1 encrypted file.
            val epoch = FileInputStream(stageFile).use { stageIn ->
                val stageDecryptStream = object : InputStream() {
                    private var idx = 0
                    private var cur: ByteArray = ByteArray(0)
                    private var curPos = 0

                    override fun read(): Int {
                        val one = ByteArray(1)
                        val r = read(one, 0, 1)
                        return if (r <= 0) -1 else (one[0].toInt() and 0xFF)
                    }

                    override fun read(b: ByteArray, off: Int, len: Int): Int {
                        if (len == 0) return 0
                        while (curPos >= cur.size) {
                            if (idx >= stageLengths.size) return -1
                            val pLen = stageLengths[idx]
                            val iv = readExactOrThrow(stageIn, GCM_IV_BYTES)
                            val ct = readExactOrThrow(stageIn, pLen + GCM_TAG_BYTES)
                            val c = Cipher.getInstance(AES_GCM)
                            c.init(Cipher.DECRYPT_MODE, stageKey, GCMParameterSpec(GCM_TAG_BITS, iv))
                            c.updateAAD(intToBeBytes(idx))
                            cur = c.doFinal(ct)
                            curPos = 0
                            idx++
                        }
                        val copy = minOf(len, cur.size - curPos)
                        System.arraycopy(cur, curPos, b, off, copy)
                        curPos += copy
                        return copy
                    }
                }
                writeEncryptedFileAtomic(destFile) { fos ->
                    encryptStream(stageDecryptStream, stagePlainTotal, fos, aad)
                }
            }
            return EncryptedFileResult(
                plainSize = stagePlainTotal,
                encryptedSize = destFile.length(),
                keyEpoch = epoch
            )
        } finally {
            stageKeyBytes.fill(0)
            runCatching { if (stageFile.exists()) stageFile.delete() }
        }
    }

    /**
     * Decrypts an encrypted file into [output], authenticating header, keyEpoch, chunk tags, and EOF.
     */
    @Throws(IOException::class, GeneralSecurityException::class)
    fun decryptFileToStream(
        file: File,
        output: OutputStream,
        aad: CacheCryptoAad,
        expectedKeyEpoch: Int? = null
    ): Long {
        val fileLen = file.length()
        FileInputStream(file).use { fis ->
            return decryptStream(fis, fileLen, output, aad, expectedKeyEpoch)
        }
    }

    /**
     * Decrypts an encrypted file into a byte array.
     */
    @Throws(IOException::class, GeneralSecurityException::class)
    fun decryptFileToBytes(
        file: File,
        aad: CacheCryptoAad,
        expectedKeyEpoch: Int? = null
    ): ByteArray {
        val out = ByteArrayOutputStream(
            (file.length() - FIXED_HEADER_BYTES).coerceAtLeast(0L).coerceAtMost(Int.MAX_VALUE.toLong()).toInt()
        )
        decryptFileToStream(file, out, aad, expectedKeyEpoch)
        return out.toByteArray()
    }

    /**
     * Streams decryption from [input] into [output].
     *
     * Any header corruption, keyEpoch mismatch, truncation (missing final chunk or cut tail),
     * extra trailing bytes, or chunk tampering throws [AEADBadTagException].
     */
    @Throws(IOException::class, GeneralSecurityException::class)
    fun decryptStream(
        input: InputStream,
        totalEncryptedLength: Long,
        output: OutputStream,
        aad: CacheCryptoAad,
        expectedKeyEpoch: Int? = null
    ): Long {
        val headerBytes = readExactOrFailClosed(input, FIXED_HEADER_BYTES, "truncated IFTC1 header")
        val header = parseHeader(headerBytes)
        if (expectedKeyEpoch != null && header.keyEpoch != expectedKeyEpoch) {
            throw AEADBadTagException(
                "Key epoch mismatch: header=${header.keyEpoch}, expected=$expectedKeyEpoch"
            )
        }
        val canonicalAad = aad.encodeCanonical()
        val dekBytes = unwrapDek(header, canonicalAad)
        try {
            if (totalEncryptedLength >= 0L && totalEncryptedLength != header.expectedFileSize) {
                throw AEADBadTagException(
                    "Encrypted blob length mismatch (possible truncation/append): actual=$totalEncryptedLength, expected=${header.expectedFileSize}"
                )
            }
            val dekKey = SecretKeySpec(dekBytes, "AES")
            val totalChunks = header.chunkCount
            var remaining = header.plainSize
            var totalWritten = 0L

            for (chunkIndex in 0 until totalChunks) {
                val expectedPlainLen = if (header.plainSize == 0L) {
                    0
                } else {
                    minOf(remaining, CHUNK_PLAIN_BYTES.toLong()).toInt()
                }
                val isFinal = chunkIndex == totalChunks - 1
                val chunkIv = readExactOrFailClosed(
                    input,
                    GCM_IV_BYTES,
                    "truncated chunk $chunkIndex IV"
                )
                val cipherAndTag = readExactOrFailClosed(
                    input,
                    expectedPlainLen + GCM_TAG_BYTES,
                    "truncated chunk $chunkIndex payload/tag"
                )
                val cipher = Cipher.getInstance(AES_GCM)
                cipher.init(Cipher.DECRYPT_MODE, dekKey, GCMParameterSpec(GCM_TAG_BITS, chunkIv))
                cipher.updateAAD(
                    buildChunkAad(header.headerPrefix, canonicalAad, chunkIndex, isFinal)
                )
                val plainChunk = cipher.doFinal(cipherAndTag)
                if (plainChunk.size != expectedPlainLen) {
                    throw AEADBadTagException("Decrypted chunk length mismatch at chunk $chunkIndex")
                }
                if (plainChunk.isNotEmpty()) {
                    output.write(plainChunk)
                    totalWritten += plainChunk.size
                    remaining -= plainChunk.size
                }
            }
            if (input.read() != -1) {
                throw AEADBadTagException("Unexpected trailing bytes after final chunk")
            }
            output.flush()
            return totalWritten
        } finally {
            dekBytes.fill(0)
        }
    }

    /**
     * Opens a pure-JVM random-access reader over an encrypted `IFTC1` file.
     * Validates header, expected file length (anti-truncation), keyEpoch, and unwraps the DEK once.
     */
    @Throws(IOException::class, GeneralSecurityException::class)
    fun openRandomReader(
        file: File,
        aad: CacheCryptoAad,
        expectedKeyEpoch: Int? = null
    ): ChunkedEncryptedRandomReader {
        val raf = RandomAccessFile(file, "r")
        var handedOff = false
        try {
            val fileLen = raf.length()
            if (fileLen < FIXED_HEADER_BYTES) {
                throw AEADBadTagException("Encrypted media blob shorter than IFTC1 header")
            }
            val headerBytes = ByteArray(FIXED_HEADER_BYTES)
            raf.readFully(headerBytes)
            val header = parseHeader(headerBytes)
            if (expectedKeyEpoch != null && header.keyEpoch != expectedKeyEpoch) {
                throw AEADBadTagException(
                    "Media blob keyEpoch mismatch: header=${header.keyEpoch}, expected=$expectedKeyEpoch"
                )
            }
            if (fileLen != header.expectedFileSize) {
                throw AEADBadTagException(
                    "Media blob truncated or corrupted: actual=$fileLen, expected=${header.expectedFileSize}"
                )
            }
            val canonicalAad = aad.encodeCanonical()
            val dekBytes = unwrapDek(header, canonicalAad)
            handedOff = true
            return ChunkedEncryptedRandomReader(
                raf = raf,
                header = header,
                canonicalAad = canonicalAad,
                dekBytes = dekBytes
            )
        } finally {
            if (!handedOff) {
                runCatching { raf.close() }
            }
        }
    }

    /**
     * Opens an Android [MediaDataSource] backed by [ChunkedEncryptedRandomReader] for zero-plaintext
     * encrypted audio/video streaming playback.
     */
    @Throws(IOException::class, GeneralSecurityException::class)
    fun openMediaDataSource(
        file: File,
        aad: CacheCryptoAad,
        expectedKeyEpoch: Int? = null
    ): ChunkedEncryptedMediaDataSource {
        val reader = openRandomReader(file, aad, expectedKeyEpoch)
        return ChunkedEncryptedMediaDataSource(reader)
    }

    private data class WrappedDekHeader(
        val keyEpoch: Int,
        val headerPrefix: ByteArray,
        val headerBytes: ByteArray,
        val dekBytes: ByteArray
    )

    private fun wrapFreshDekWithRecovery(
        plainSize: Long,
        canonicalAad: ByteArray
    ): WrappedDekHeader {
        var firstErr: Throwable? = null
        try {
            return wrapFreshDekOnce(plainSize, canonicalAad)
        } catch (t: Throwable) {
            firstErr = t
            if (!isRecoverableKeystoreFailure(t)) {
                throw t
            }
        }

        // Single Fail-Closed recovery attempt: rotate KEK + bump epoch + shred old ciphertext.
        try {
            val newEpoch = keyProvider.rotateKey()
            recoveryListener?.onKeyRotatedCryptoShred(
                newEpoch,
                "Recovered from Keystore error: ${firstErr?.javaClass?.simpleName}: ${firstErr?.message}"
            )
            return wrapFreshDekOnce(plainSize, canonicalAad)
        } catch (retryErr: Throwable) {
            runCatching { keyProvider.destroyKey() }
            recoveryListener?.onKeystoreUnavailableDegradeToMemoryOnly(
                "Keystore unusable after rotation retry: ${retryErr.javaClass.simpleName}: ${retryErr.message}"
            )
            throw CacheKeyUnavailableException(
                "Keystore encryption unavailable; degraded to MEMORY_ONLY (plaintext disk write refused)",
                retryErr
            )
        }
    }

    private fun wrapFreshDekOnce(
        plainSize: Long,
        canonicalAad: ByteArray
    ): WrappedDekHeader {
        val kek = keyProvider.getOrCreateKey()
        val epoch = keyProvider.currentKeyEpoch
        val headerPrefix = buildHeaderPrefix(epoch, plainSize)
        val dekBytes = ByteArray(DEK_BYTES).also { rng.nextBytes(it) }
        try {
            val wrapCipher = Cipher.getInstance(AES_GCM)
            if (kek is SecretKeySpec) {
                // Pure-JVM software KEK (unit tests): supply explicit 12-byte GCM IV.
                val explicitIv = ByteArray(GCM_IV_BYTES).also { rng.nextBytes(it) }
                wrapCipher.init(Cipher.ENCRYPT_MODE, kek, GCMParameterSpec(GCM_TAG_BITS, explicitIv))
            } else {
                // Android Keystore KEK with setRandomizedEncryptionRequired(true) supplies IV itself.
                // Never catch-and-fallback with an explicit IV here: doing so would mask
                // KeyPermanentlyInvalidatedException / InvalidKeyException / ProviderException
                // behind InvalidAlgorithmParameterException and block Fail-Closed recovery.
                wrapCipher.init(Cipher.ENCRYPT_MODE, kek)
            }
            val kekIv = wrapCipher.iv ?: throw IOException("KEK wrap IV unavailable")
            if (kekIv.size != GCM_IV_BYTES) {
                throw IOException("Unexpected KEK IV length: ${kekIv.size}")
            }
            wrapCipher.updateAAD(buildWrapAad(headerPrefix, canonicalAad))
            val wrappedDek = wrapCipher.doFinal(dekBytes)
            if (wrappedDek.size != WRAPPED_DEK_BYTES) {
                throw IOException("Unexpected wrapped DEK length: ${wrappedDek.size}")
            }
            val headerBytes = ByteArray(FIXED_HEADER_BYTES)
            System.arraycopy(headerPrefix, 0, headerBytes, 0, HEADER_PREFIX_BYTES)
            System.arraycopy(kekIv, 0, headerBytes, HEADER_PREFIX_BYTES, GCM_IV_BYTES)
            System.arraycopy(wrappedDek, 0, headerBytes, HEADER_PREFIX_BYTES + GCM_IV_BYTES, WRAPPED_DEK_BYTES)
            return WrappedDekHeader(
                keyEpoch = epoch,
                headerPrefix = headerPrefix,
                headerBytes = headerBytes,
                dekBytes = dekBytes
            )
        } catch (t: Throwable) {
            dekBytes.fill(0)
            throw t
        }
    }

    private fun unwrapDek(header: ChunkedBlobHeader, canonicalAad: ByteArray): ByteArray {
        val kek = try {
            keyProvider.getExistingKey()
        } catch (t: Throwable) {
            handleDecryptKeystoreFailure(t)
            throw AEADBadTagException("KEK unavailable for decryption: ${t.message}")
        } ?: throw AEADBadTagException("KEK missing for decryption")

        val wrapCipher = Cipher.getInstance(AES_GCM)
        try {
            wrapCipher.init(
                Cipher.DECRYPT_MODE,
                kek,
                GCMParameterSpec(GCM_TAG_BITS, header.kekIv)
            )
            wrapCipher.updateAAD(buildWrapAad(header.headerPrefix, canonicalAad))
            val dekBytes = wrapCipher.doFinal(header.wrappedDek)
            if (dekBytes.size != DEK_BYTES) {
                dekBytes.fill(0)
                throw AEADBadTagException("Invalid unwrapped DEK size: ${dekBytes.size}")
            }
            return dekBytes
        } catch (e: AEADBadTagException) {
            throw e
        } catch (t: Throwable) {
            if (isRecoverableKeystoreFailure(t)) {
                handleDecryptKeystoreFailure(t)
                throw AEADBadTagException("KEK invalidated during unwrap: ${t.message}")
            }
            throw t
        }
    }

    private fun handleDecryptKeystoreFailure(t: Throwable) {
        try {
            val newEpoch = keyProvider.rotateKey()
            recoveryListener?.onKeyRotatedCryptoShred(
                newEpoch,
                "Keystore decryption failure triggered key rotation: ${t.javaClass.simpleName}: ${t.message}"
            )
        } catch (rotateErr: Throwable) {
            runCatching { keyProvider.destroyKey() }
            recoveryListener?.onKeystoreUnavailableDegradeToMemoryOnly(
                "Keystore unusable during decrypt recovery: ${rotateErr.javaClass.simpleName}: ${rotateErr.message}"
            )
        }
    }

    private fun isRecoverableKeystoreFailure(t: Throwable): Boolean {
        var cur: Throwable? = t
        while (cur != null) {
            if (cur is CacheKeyUnavailableException ||
                cur is UnrecoverableKeyException ||
                cur is KeyStoreException ||
                cur is InvalidKeyException ||
                cur is ProviderException
            ) {
                return true
            }
            if (isKeyPermanentlyInvalidated(cur)) {
                return true
            }
            cur = cur.cause
        }
        return false
    }

    private fun isKeyPermanentlyInvalidated(t: Throwable): Boolean {
        // Avoid eager class-loading issues in pure-JVM unit tests by checking class name first.
        if (t.javaClass.name == "android.security.keystore.KeyPermanentlyInvalidatedException") {
            return true
        }
        return runCatching { t is KeyPermanentlyInvalidatedException }.getOrDefault(false)
    }

    companion object {
        val MAGIC_BYTES: ByteArray = "IFTC1".toByteArray(Charsets.US_ASCII)
        const val FORMAT_VERSION: Int = 1
        const val HEADER_PREFIX_BYTES: Int = 5 + 1 + 4 + 8 // 18 bytes
        const val GCM_IV_BYTES: Int = 12
        const val GCM_TAG_BYTES: Int = 16
        const val GCM_TAG_BITS: Int = 128
        const val DEK_BYTES: Int = 32
        const val WRAPPED_DEK_BYTES: Int = DEK_BYTES + GCM_TAG_BYTES // 48 bytes
        const val FIXED_HEADER_BYTES: Int = HEADER_PREFIX_BYTES + GCM_IV_BYTES + WRAPPED_DEK_BYTES // 78 bytes
        const val CHUNK_PLAIN_BYTES: Int = 64 * 1024 // 65,536 bytes
        const val CHUNK_RECORD_OVERHEAD: Int = GCM_IV_BYTES + GCM_TAG_BYTES // 28 bytes
        const val FULL_CHUNK_CIPHER_BYTES: Int = CHUNK_PLAIN_BYTES + CHUNK_RECORD_OVERHEAD // 65,564 bytes
        private const val UNKNOWN_LEN_RAM_THRESHOLD: Int = 256 * 1024
        private const val AES_GCM = "AES/GCM/NoPadding"

        fun expectedChunkCount(plainSize: Long): Int {
            require(plainSize >= 0L) { "plainSize must be >= 0" }
            if (plainSize == 0L) return 1
            val chunks = (plainSize + CHUNK_PLAIN_BYTES - 1L) / CHUNK_PLAIN_BYTES
            require(chunks <= Int.MAX_VALUE) { "File too large for chunked cache: $plainSize" }
            return chunks.toInt()
        }

        fun expectedEncryptedFileLength(plainSize: Long): Long {
            val chunks = expectedChunkCount(plainSize).toLong()
            return FIXED_HEADER_BYTES.toLong() + plainSize + chunks * CHUNK_RECORD_OVERHEAD.toLong()
        }

        fun parseHeader(headerBytes: ByteArray): ChunkedBlobHeader {
            if (headerBytes.size < FIXED_HEADER_BYTES) {
                throw AEADBadTagException("IFTC1 header too short: ${headerBytes.size}")
            }
            for (i in MAGIC_BYTES.indices) {
                if (headerBytes[i] != MAGIC_BYTES[i]) {
                    throw AEADBadTagException("Invalid IFTC1 magic header")
                }
            }
            val version = headerBytes[5].toInt() and 0xFF
            if (version != FORMAT_VERSION) {
                throw AEADBadTagException("Unsupported IFTC1 format version: $version")
            }
            val buf = ByteBuffer.wrap(headerBytes, 6, 12)
            val keyEpoch = buf.int
            val plainSize = buf.long
            if (keyEpoch <= 0 || plainSize < 0L) {
                throw AEADBadTagException("Invalid IFTC1 header fields: keyEpoch=$keyEpoch, plainSize=$plainSize")
            }
            val headerPrefix = headerBytes.copyOfRange(0, HEADER_PREFIX_BYTES)
            val kekIv = headerBytes.copyOfRange(HEADER_PREFIX_BYTES, HEADER_PREFIX_BYTES + GCM_IV_BYTES)
            val wrappedDek = headerBytes.copyOfRange(
                HEADER_PREFIX_BYTES + GCM_IV_BYTES,
                FIXED_HEADER_BYTES
            )
            return ChunkedBlobHeader(
                version = version,
                keyEpoch = keyEpoch,
                plainSize = plainSize,
                headerPrefix = headerPrefix,
                kekIv = kekIv,
                wrappedDek = wrappedDek
            )
        }

        internal fun buildHeaderPrefix(keyEpoch: Int, plainSize: Long): ByteArray {
            val prefix = ByteArray(HEADER_PREFIX_BYTES)
            System.arraycopy(MAGIC_BYTES, 0, prefix, 0, MAGIC_BYTES.size)
            prefix[5] = FORMAT_VERSION.toByte()
            val bb = ByteBuffer.wrap(prefix, 6, 12)
            bb.putInt(keyEpoch)
            bb.putLong(plainSize)
            return prefix
        }

        internal fun buildWrapAad(headerPrefix: ByteArray, canonicalAad: ByteArray): ByteArray {
            val out = ByteArray(headerPrefix.size + canonicalAad.size + 1)
            System.arraycopy(headerPrefix, 0, out, 0, headerPrefix.size)
            System.arraycopy(canonicalAad, 0, out, headerPrefix.size, canonicalAad.size)
            out[out.size - 1] = 0x00
            return out
        }

        internal fun buildChunkAad(
            headerPrefix: ByteArray,
            canonicalAad: ByteArray,
            chunkIndex: Int,
            isFinal: Boolean
        ): ByteArray {
            val out = ByteArray(headerPrefix.size + canonicalAad.size + 1 + 4 + 1)
            var pos = 0
            System.arraycopy(headerPrefix, 0, out, pos, headerPrefix.size)
            pos += headerPrefix.size
            System.arraycopy(canonicalAad, 0, out, pos, canonicalAad.size)
            pos += canonicalAad.size
            out[pos++] = 0x01
            out[pos++] = (chunkIndex ushr 24).toByte()
            out[pos++] = (chunkIndex ushr 16).toByte()
            out[pos++] = (chunkIndex ushr 8).toByte()
            out[pos++] = chunkIndex.toByte()
            out[pos] = if (isFinal) 1 else 0
            return out
        }

        private fun intToBeBytes(v: Int): ByteArray = byteArrayOf(
            (v ushr 24).toByte(),
            (v ushr 16).toByte(),
            (v ushr 8).toByte(),
            v.toByte()
        )

        private fun readExactOrFailClosed(
            input: InputStream,
            length: Int,
            reason: String
        ): ByteArray {
            val buf = ByteArray(length)
            var read = 0
            while (read < length) {
                val n = input.read(buf, read, length - read)
                if (n < 0) {
                    throw AEADBadTagException("$reason (got $read/$length bytes)")
                }
                read += n
            }
            return buf
        }

        private fun readExactOrThrow(input: InputStream, length: Int): ByteArray {
            val buf = ByteArray(length)
            var read = 0
            while (read < length) {
                val n = input.read(buf, read, length - read)
                if (n < 0) throw IOException("Unexpected EOF on staging stream ($read/$length)")
                read += n
            }
            return buf
        }

        internal fun ensurePrivateParentDir(file: File) {
            val parent = file.parentFile ?: return
            if (!parent.exists()) {
                parent.mkdirs()
            }
            chmodBestEffort(parent, 0b111_000_000, isDir = true)
        }

        internal fun createPrivateFile(file: File) {
            ensurePrivateParentDir(file)
            if (!file.exists()) {
                file.createNewFile()
            }
            chmodBestEffort(file, 0b110_000_000, isDir = false)
        }

        internal fun chmodBestEffort(file: File, mode: Int, isDir: Boolean) {
            runCatching {
                android.system.Os.chmod(file.absolutePath, mode)
            }.onFailure {
                runCatching {
                    file.setReadable(false, false)
                    file.setReadable(true, true)
                    file.setWritable(false, false)
                    file.setWritable(true, true)
                    if (isDir) {
                        file.setExecutable(false, false)
                        file.setExecutable(true, true)
                    }
                }
            }
        }

        internal fun <T> writeEncryptedFileAtomic(destFile: File, writer: (FileOutputStream) -> T): T {
            ensurePrivateParentDir(destFile)
            val tmp = File(destFile.parentFile, "${destFile.name}.tmp.${System.nanoTime()}")
            var committed = false
            try {
                createPrivateFile(tmp)
                val result = FileOutputStream(tmp).use { fos ->
                    val r = writer(fos)
                    fos.flush()
                    runCatching { fos.fd.sync() }
                    r
                }
                if (!tmp.renameTo(destFile)) {
                    // On Windows JVM tests, renameTo fails if destFile already exists; replace safely.
                    if (destFile.exists()) {
                        destFile.delete()
                    }
                    if (!tmp.renameTo(destFile)) {
                        throw IOException("Atomic rename failed for ${destFile.name}")
                    }
                }
                committed = true
                return result
            } finally {
                if (!committed) {
                    runCatching { if (tmp.exists()) tmp.delete() }
                }
            }
        }
    }
}

data class EncryptedBytesResult(
    val bytes: ByteArray,
    val keyEpoch: Int
) {
    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is EncryptedBytesResult) return false
        return keyEpoch == other.keyEpoch && bytes.contentEquals(other.bytes)
    }

    override fun hashCode(): Int = 31 * bytes.contentHashCode() + keyEpoch
}

data class EncryptedFileResult(
    val plainSize: Long,
    val encryptedSize: Long,
    val keyEpoch: Int
)

/**
 * Pure-JVM random-access reader over an `IFTC1` chunked encrypted file.
 *
 * Maps arbitrary `[position, position + size)` reads to exact 64 KiB encrypted chunk records,
 * verifies every chunk's AES-256-GCM tag and AAD (`chunkIndex`, `isFinal`), caches the most
 * recently decrypted single chunk (64 KiB) to avoid re-decrypting sequential small audio frames,
 * and zeroes the unwrapped DEK + cached plaintext chunk on [close].
 */
class ChunkedEncryptedRandomReader internal constructor(
    private val raf: RandomAccessFile,
    val header: ChunkedBlobHeader,
    private val canonicalAad: ByteArray,
    private val dekBytes: ByteArray
) : Closeable {
    private val lock = Any()
    private val closed = AtomicBoolean(false)
    private val dekKey = SecretKeySpec(dekBytes, "AES")
    private var cachedChunkIndex: Int = -1
    private var cachedChunkPlain: ByteArray? = null

    val size: Long
        get() = header.plainSize

    val isClosed: Boolean
        get() = closed.get()

    /**
     * Reads up to [size] decrypted bytes starting at plaintext byte offset [position] into
     * `buffer[offset .. offset + size)`. Returns `-1` at EOF (per [MediaDataSource.readAt]).
     */
    @Throws(IOException::class)
    fun readAt(position: Long, buffer: ByteArray, offset: Int, size: Int): Int {
        if (position < 0L || offset < 0 || size < 0 || offset > buffer.size - size) {
            throw IllegalArgumentException(
                "Invalid readAt args: pos=$position, off=$offset, size=$size, bufLen=${buffer.size}"
            )
        }
        if (size == 0) return 0
        if (position >= header.plainSize) return -1

        synchronized(lock) {
            if (closed.get()) {
                throw IOException("ChunkedEncryptedRandomReader is closed")
            }
            val available = header.plainSize - position
            val toRead = minOf(size.toLong(), available).toInt()
            var copied = 0
            var curPos = position

            while (copied < toRead) {
                val chunkIndex = (curPos / ChunkedCacheCrypto.CHUNK_PLAIN_BYTES).toInt()
                val offsetInChunk = (curPos % ChunkedCacheCrypto.CHUNK_PLAIN_BYTES).toInt()
                val chunkPlain = loadAndVerifyChunkLocked(chunkIndex)
                val step = minOf(toRead - copied, chunkPlain.size - offsetInChunk)
                if (step <= 0) break
                System.arraycopy(chunkPlain, offsetInChunk, buffer, offset + copied, step)
                copied += step
                curPos += step
            }
            return if (copied == 0) -1 else copied
        }
    }

    private fun loadAndVerifyChunkLocked(chunkIndex: Int): ByteArray {
        if (cachedChunkIndex == chunkIndex) {
            cachedChunkPlain?.let { return it }
        }
        val totalChunks = header.chunkCount
        if (chunkIndex < 0 || chunkIndex >= totalChunks) {
            throw IOException("Chunk index out of range: $chunkIndex / $totalChunks")
        }
        val isFinal = chunkIndex == totalChunks - 1
        val expectedPlainLen = if (header.plainSize == 0L) {
            0
        } else if (!isFinal) {
            ChunkedCacheCrypto.CHUNK_PLAIN_BYTES
        } else {
            val rem = (header.plainSize % ChunkedCacheCrypto.CHUNK_PLAIN_BYTES).toInt()
            if (rem == 0) ChunkedCacheCrypto.CHUNK_PLAIN_BYTES else rem
        }
        val fileOffset = ChunkedCacheCrypto.FIXED_HEADER_BYTES.toLong() +
            chunkIndex.toLong() * ChunkedCacheCrypto.FULL_CHUNK_CIPHER_BYTES.toLong()
        val cipherLen = expectedPlainLen + ChunkedCacheCrypto.GCM_TAG_BYTES
        val recordLen = ChunkedCacheCrypto.GCM_IV_BYTES + cipherLen
        val fileLen = raf.length()
        if (fileOffset + recordLen > fileLen) {
            throw IOException(
                "Encrypted chunk $chunkIndex truncated on disk",
                AEADBadTagException("Truncated chunk $chunkIndex in random read")
            )
        }

        val iv = ByteArray(ChunkedCacheCrypto.GCM_IV_BYTES)
        val cipherAndTag = ByteArray(cipherLen)
        raf.seek(fileOffset)
        raf.readFully(iv)
        raf.readFully(cipherAndTag)

        val plain = try {
            val cipher = Cipher.getInstance("AES/GCM/NoPadding")
            cipher.init(
                Cipher.DECRYPT_MODE,
                dekKey,
                GCMParameterSpec(ChunkedCacheCrypto.GCM_TAG_BITS, iv)
            )
            cipher.updateAAD(
                ChunkedCacheCrypto.buildChunkAad(
                    header.headerPrefix,
                    canonicalAad,
                    chunkIndex,
                    isFinal
                )
            )
            cipher.doFinal(cipherAndTag)
        } catch (e: AEADBadTagException) {
            throw IOException("Chunk $chunkIndex authentication failed", e)
        } catch (e: GeneralSecurityException) {
            throw IOException("Chunk $chunkIndex decryption failed", e)
        }
        if (plain.size != expectedPlainLen) {
            throw IOException(
                "Chunk $chunkIndex size mismatch",
                AEADBadTagException("Expected $expectedPlainLen bytes, got ${plain.size}")
            )
        }
        cachedChunkPlain?.fill(0)
        cachedChunkIndex = chunkIndex
        cachedChunkPlain = plain
        return plain
    }

    override fun close() {
        if (!closed.compareAndSet(false, true)) return
        synchronized(lock) {
            cachedChunkPlain?.fill(0)
            cachedChunkPlain = null
            cachedChunkIndex = -1
            dekBytes.fill(0)
            runCatching { raf.close() }
        }
    }
}

/**
 * Android [MediaDataSource] streaming directly from an encrypted `IFTC1` file on disk via
 * [ChunkedEncryptedRandomReader] — zero plaintext temporary files ever written to storage.
 */
class ChunkedEncryptedMediaDataSource(
    private val reader: ChunkedEncryptedRandomReader
) : MediaDataSource() {

    override fun readAt(position: Long, buffer: ByteArray, offset: Int, size: Int): Int {
        return reader.readAt(position, buffer, offset, size)
    }

    override fun getSize(): Long = reader.size

    override fun close() {
        reader.close()
    }
}
