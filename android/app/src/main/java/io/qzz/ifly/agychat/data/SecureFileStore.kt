package io.qzz.ifly.agychat.data

import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.system.Os
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.security.KeyStore
import java.security.SecureRandom
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec
import javax.crypto.spec.SecretKeySpec

/**
 * Envelope-encrypted local credential store backed by Android Keystore AES-256-GCM.
 *
 * File format (`IFTENC1\n` magic header):
 *   IFTENC1
 *   <base64(wrapIv 12B)>
 *   <base64(AES-GCM(KEK, wrapIv, randomDEK 32B))>
 *   <base64(dataIv 12B)>
 *   <base64(AES-GCM(DEK, dataIv, plaintextBytes))>
 *
 * Design guarantees:
 * - Fresh 256-bit random DEK and fresh 96-bit random IVs on every write (zero IV reuse).
 * - Legacy plaintext files without the `IFTENC1\n` magic header are read transparently and
 *   automatically migrated back to disk in encrypted envelope format on read.
 * - All disk writes use temp file + chmod 0600 before write + fsync + atomic rename.
 * - Core envelope crypto (`sealEnvelope` / `openEnvelope`) is pure JVM with injectable KEK
 *   so unit tests verify encryption, decryption, tamper rejection, and migration without Android.
 */
object SecureFileStore {
    const val MAGIC_LINE = "IFTENC1"
    private val MAGIC_PREFIX_BYTES = "$MAGIC_LINE\n".toByteArray(Charsets.US_ASCII)
    private const val KEYSTORE_PROVIDER = "AndroidKeyStore"
    private const val KEY_ALIAS = "iflyterm_secret_kek_v1"
    private const val AES_GCM = "AES/GCM/NoPadding"
    private const val GCM_TAG_BITS = 128
    private const val GCM_IV_BYTES = 12
    private const val DEK_BYTES = 32

    private val rng = SecureRandom()
    private val keyLock = Any()
    private val fileIoLock = Any()

    @Volatile
    private var cachedKek: SecretKey? = null

    fun isEncryptedEnvelope(bytes: ByteArray): Boolean {
        if (bytes.size < MAGIC_PREFIX_BYTES.size) return false
        for (i in MAGIC_PREFIX_BYTES.indices) {
            if (bytes[i] != MAGIC_PREFIX_BYTES[i]) return false
        }
        return true
    }

    /**
     * Encrypts [plaintext] using envelope encryption: random 256-bit DEK wrapped by [kek] via AES-GCM.
     */
    fun sealEnvelope(plaintext: ByteArray, kek: SecretKey): ByteArray {
        val dekBytes = ByteArray(DEK_BYTES)
        rng.nextBytes(dekBytes)
        try {
            val wrapCipher = Cipher.getInstance(AES_GCM)
            try {
                // Android Keystore with setRandomizedEncryptionRequired(true) generates wrapIv itself.
                wrapCipher.init(Cipher.ENCRYPT_MODE, kek)
            } catch (_: Throwable) {
                val fallbackIv = ByteArray(GCM_IV_BYTES).also { rng.nextBytes(it) }
                wrapCipher.init(Cipher.ENCRYPT_MODE, kek, GCMParameterSpec(GCM_TAG_BITS, fallbackIv))
            }
            val wrapIv = wrapCipher.iv ?: throw IOException("wrap IV unavailable")
            val wrappedDek = wrapCipher.doFinal(dekBytes)

            val dataIv = ByteArray(GCM_IV_BYTES).also { rng.nextBytes(it) }
            val dekKey = SecretKeySpec(dekBytes, "AES")
            val dataCipher = Cipher.getInstance(AES_GCM)
            dataCipher.init(Cipher.ENCRYPT_MODE, dekKey, GCMParameterSpec(GCM_TAG_BITS, dataIv))
            val ciphertext = dataCipher.doFinal(plaintext)

            val text = buildString {
                append(MAGIC_LINE).append('\n')
                append(encodeStdBase64(wrapIv)).append('\n')
                append(encodeStdBase64(wrappedDek)).append('\n')
                append(encodeStdBase64(dataIv)).append('\n')
                append(encodeStdBase64(ciphertext)).append('\n')
            }
            return text.toByteArray(Charsets.US_ASCII)
        } finally {
            dekBytes.fill(0)
        }
    }

    /**
     * Decrypts and authenticates an `IFTENC1\n` envelope using [kek].
     * Throws IOException on malformed header, truncated payload, or GCM tag mismatch.
     */
    fun openEnvelope(sealed: ByteArray, kek: SecretKey): ByteArray {
        if (!isEncryptedEnvelope(sealed)) {
            throw IOException("missing IFTENC1 envelope header")
        }
        val lines = String(sealed, Charsets.US_ASCII)
            .split('\n')
            .map { it.trimEnd('\r') }
            .filter { it.isNotEmpty() }
        if (lines.size != 5 || lines[0] != MAGIC_LINE) {
            throw IOException("invalid IFTENC1 envelope structure")
        }
        val wrapIv = Ed25519Verifier.decodeStdBase64(lines[1])
            ?: throw IOException("invalid wrapIv base64")
        val wrappedDek = Ed25519Verifier.decodeStdBase64(lines[2])
            ?: throw IOException("invalid wrappedDek base64")
        val dataIv = Ed25519Verifier.decodeStdBase64(lines[3])
            ?: throw IOException("invalid dataIv base64")
        val ciphertext = Ed25519Verifier.decodeStdBase64(lines[4])
            ?: throw IOException("invalid ciphertext base64")
        if (wrapIv.size != GCM_IV_BYTES || dataIv.size != GCM_IV_BYTES) {
            throw IOException("invalid GCM IV length")
        }

        val wrapCipher = Cipher.getInstance(AES_GCM)
        wrapCipher.init(Cipher.DECRYPT_MODE, kek, GCMParameterSpec(GCM_TAG_BITS, wrapIv))
        val dekBytes = wrapCipher.doFinal(wrappedDek)
        try {
            if (dekBytes.size != DEK_BYTES) {
                throw IOException("unexpected unwrapped DEK length")
            }
            val dekKey = SecretKeySpec(dekBytes, "AES")
            val dataCipher = Cipher.getInstance(AES_GCM)
            dataCipher.init(Cipher.DECRYPT_MODE, dekKey, GCMParameterSpec(GCM_TAG_BITS, dataIv))
            return dataCipher.doFinal(ciphertext)
        } finally {
            dekBytes.fill(0)
        }
    }

    /**
     * Reads UTF-8 text from [file]. Supports both `IFTENC1\n` encrypted files and legacy plaintext
     * files; legacy plaintext files are transparently re-written encrypted in place under [fileIoLock].
     * Retries once with a refreshed Keystore KEK handle on transient Keystore errors.
     */
    fun readTextWithAutoMigrate(file: File, kekOverride: SecretKey? = null): String? {
        return synchronized(fileIoLock) {
            if (!file.exists()) return@synchronized null
            val raw = file.readBytes()
            if (raw.isEmpty()) return@synchronized ""
            if (isEncryptedEnvelope(raw)) {
                val plain = openEnvelopeWithRetry(raw, kekOverride, file.name)
                return@synchronized String(plain, Charsets.UTF_8)
            }
            // Legacy plaintext: decode immediately and attempt Fail-Closed encrypted migration in place.
            val legacyText = String(raw, Charsets.UTF_8)
            runCatching {
                writeTextAtomic0600Locked(file, legacyText, kekOverride = kekOverride)
            }
            legacyText
        }
    }

    /**
     * Encrypts [plaintext] with Keystore AES-256-GCM envelope and atomically writes to [file]
     * with 0600 permissions.
     *
     * Security invariant (Fail-Closed): NEVER downgrades to cleartext if Keystore KEK is unavailable
     * or sealing fails, and NEVER overwrites an existing `IFTENC1\n` ciphertext file on disk.
     */
    fun writeTextAtomic0600(
        file: File,
        plaintext: String,
        kekOverride: SecretKey? = null
    ): Boolean {
        return synchronized(fileIoLock) {
            writeTextAtomic0600Locked(file, plaintext, kekOverride)
        }
    }

    private fun openEnvelopeWithRetry(raw: ByteArray, kekOverride: SecretKey?, fileName: String): ByteArray {
        if (kekOverride != null) {
            return openEnvelope(raw, kekOverride)
        }
        // SECURITY (P0-6): Decryption MUST ONLY read an existing Keystore KEK and NEVER call generateKey()
        // which would overwrite the alias and permanently destroy all encrypted credentials on disk.
        val firstKek = getExistingKeystoreKek(forceRefresh = false)
            ?: throw IOException("Android Keystore KEK unavailable for decrypting $fileName")
        return try {
            openEnvelope(raw, firstKek)
        } catch (firstErr: Throwable) {
            val refreshedKek = getExistingKeystoreKek(forceRefresh = true) ?: throw firstErr
            openEnvelope(raw, refreshedKek)
        }
    }

    private fun sealEnvelopeWithRetry(
        plainBytes: ByteArray,
        kekOverride: SecretKey?,
        targetFile: File
    ): Pair<ByteArray, SecretKey>? {
        val fileName = targetFile.name
        if (kekOverride != null) {
            val sealed = runCatching { sealEnvelope(plainBytes, kekOverride) }.onFailure { err ->
                runCatching { DiagLogStore.log("SecureFileStore", "envelope seal failed for $fileName: ${err.message}") }
            }.getOrNull() ?: return null
            return sealed to kekOverride
        }
        val allowCreate = !hasExistingEncryptedFile(targetFile)
        val firstKek = getOrCreateKeystoreKekForEncrypt(allowCreate = allowCreate, forceRefresh = false)
        if (firstKek != null) {
            val firstSealed = runCatching { sealEnvelope(plainBytes, firstKek) }.getOrNull()
            if (firstSealed != null) return firstSealed to firstKek
        }
        // Clear cached Keystore handle once and retry on transient Keystore invalidation.
        val retryKek = getOrCreateKeystoreKekForEncrypt(allowCreate = allowCreate, forceRefresh = true)
        if (retryKek != null) {
            val retrySealed = runCatching { sealEnvelope(plainBytes, retryKek) }.onFailure { err ->
                runCatching { DiagLogStore.log("SecureFileStore", "envelope seal retry failed for $fileName: ${err.message}") }
            }.getOrNull()
            if (retrySealed != null) return retrySealed to retryKek
        } else {
            runCatching { DiagLogStore.log("SecureFileStore", "Android Keystore KEK unavailable for encrypting $fileName; refusing cleartext write") }
        }
        return null
    }

    private fun hasExistingEncryptedFile(file: File): Boolean {
        if (!file.exists() || !file.isFile) return false
        return runCatching {
            val head = ByteArray(MAGIC_PREFIX_BYTES.size)
            file.inputStream().use { ins ->
                val n = ins.read(head)
                n == MAGIC_PREFIX_BYTES.size && isEncryptedEnvelope(head)
            }
        }.getOrDefault(true) // Fail-Closed on I/O error: do not risk overwriting KEK
    }

    private fun writeTextAtomic0600Locked(
        file: File,
        plaintext: String,
        kekOverride: SecretKey? = null
    ): Boolean {
        val plainBytes = plaintext.toByteArray(Charsets.UTF_8)
        val (sealed, usedKek) = sealEnvelopeWithRetry(plainBytes, kekOverride, file) ?: return false
        // Round-trip verification (P1-9): prove ciphertext decrypts back to exact plaintext before replacing disk file.
        val verified = runCatching { openEnvelope(sealed, usedKek) }.getOrNull()
        if (verified == null || !verified.contentEquals(plainBytes)) {
            runCatching { DiagLogStore.log("SecureFileStore", "envelope round-trip verification failed for ${file.name}; aborting write") }
            return false
        }
        return writeBytesAtomic0600(file, sealed)
    }

    fun writeBytesAtomic0600(file: File, bytes: ByteArray): Boolean {
        var tmp: File? = null
        return try {
            val parent = file.parentFile
            if (parent != null) {
                parent.mkdirs()
                runCatching { Os.chmod(parent.absolutePath, 0b111_000_000) } // 0700
            }
            tmp = File(parent, "${file.name}.tmp.${System.nanoTime()}")
            tmp.createNewFile()
            runCatching { Os.chmod(tmp.absolutePath, 0b110_000_000) } // 0600 before writing secret
            FileOutputStream(tmp).use { fos ->
                fos.write(bytes)
                fos.flush()
                runCatching { fos.fd.sync() }
            }
            // Fail-Closed (P1-9): never fall back to non-atomic FileOutputStream truncation on target file.
            if (!tmp.renameTo(file)) {
                runCatching { DiagLogStore.log("SecureFileStore", "atomic renameTo failed for ${file.name}; preserving original file") }
                return false
            }
            tmp = null
            true
        } catch (t: Throwable) {
            runCatching { DiagLogStore.log("SecureFileStore", "atomic write failed for ${file.name}: ${t.message}") }
            false
        } finally {
            tmp?.let { runCatching { if (it.exists()) it.delete() } }
        }
    }

    /**
     * Read-only lookup for an existing Android Keystore KEK. Never generates or overwrites a key.
     */
    private fun getExistingKeystoreKek(forceRefresh: Boolean = false): SecretKey? {
        if (!forceRefresh) {
            cachedKek?.let { return it }
        }
        synchronized(keyLock) {
            if (forceRefresh) {
                cachedKek = null
            } else {
                cachedKek?.let { return it }
            }
            return runCatching {
                val ks = KeyStore.getInstance(KEYSTORE_PROVIDER).apply { load(null) }
                val existing = ks.getKey(KEY_ALIAS, null) as? SecretKey
                if (existing != null) {
                    cachedKek = existing
                }
                existing
            }.getOrNull()
        }
    }

    private fun getOrCreateKeystoreKekForEncrypt(allowCreate: Boolean, forceRefresh: Boolean = false): SecretKey? {
        getExistingKeystoreKek(forceRefresh)?.let { return it }
        if (!allowCreate) return null
        synchronized(keyLock) {
            cachedKek?.let { return it }
            return runCatching {
                val ks = KeyStore.getInstance(KEYSTORE_PROVIDER).apply { load(null) }
                val existing = ks.getKey(KEY_ALIAS, null) as? SecretKey
                if (existing != null) {
                    cachedKek = existing
                    return@runCatching existing
                }
                val kg = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE_PROVIDER)
                val spec = KeyGenParameterSpec.Builder(
                    KEY_ALIAS,
                    KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT
                )
                    .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                    .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                    .setKeySize(256)
                    .setRandomizedEncryptionRequired(true)
                    .build()
                kg.init(spec)
                val created = kg.generateKey()
                cachedKek = created
                created
            }.getOrNull()
        }
    }

    private const val B64_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

    internal fun encodeStdBase64(data: ByteArray): String {
        if (data.isEmpty()) return ""
        val sb = StringBuilder(((data.size + 2) / 3) * 4)
        var i = 0
        while (i < data.size) {
            val b0 = data[i].toInt() and 0xFF
            val has1 = i + 1 < data.size
            val has2 = i + 2 < data.size
            val b1 = if (has1) data[i + 1].toInt() and 0xFF else 0
            val b2 = if (has2) data[i + 2].toInt() and 0xFF else 0
            val triple = (b0 shl 16) or (b1 shl 8) or b2
            sb.append(B64_ALPHABET[(triple shr 18) and 0x3F])
            sb.append(B64_ALPHABET[(triple shr 12) and 0x3F])
            sb.append(if (has1) B64_ALPHABET[(triple shr 6) and 0x3F] else '=')
            sb.append(if (has2) B64_ALPHABET[triple and 0x3F] else '=')
            i += 3
        }
        return sb.toString()
    }
}
