package io.qzz.ifly.agychat.voice

import android.content.Context
import io.qzz.ifly.agychat.data.SecureFileStore
import java.io.File
import java.util.Arrays
import javax.crypto.SecretKey

/**
 * Encrypted local store for the owner's 192-dim L2-normalized voiceprint profile.
 *
 * Security & privacy invariants:
 * - Persists ONLY `noBackupFilesDir/voice_security/owner_voiceprint_v1.enc` via `SecureFileStore`
 *   (Android Keystore AES-256-GCM envelope encryption, `IFTENC1\n`, 0600 atomic write).
 * - NEVER stores raw PCM/WAV audio and NEVER uploads voiceprints to any server.
 * - Supports explicit `fileOverride` & `kekOverride` for 100% pure-JVM JUnit testing.
 */
object VoiceprintStore {

    private const val DIR_NAME = "voice_security"
    private const val FILE_NAME = "owner_voiceprint_v1.enc"

    private val lock = Any()

    @Volatile
    private var cachedProfile: VoiceprintMatcher.OwnerVoiceprintProfile? = null

    @Volatile
    private var cacheLoaded: Boolean = false

    fun storageFile(context: Context): File {
        val dir = File(context.noBackupFilesDir, DIR_NAME)
        if (!dir.exists()) {
            dir.mkdirs()
            runCatching {
                dir.setReadable(false, false)
                dir.setWritable(false, false)
                dir.setExecutable(false, false)
                dir.setReadable(true, true)
                dir.setWritable(true, true)
                dir.setExecutable(true, true)
            }
        }
        return File(dir, FILE_NAME)
    }

    fun load(context: Context): VoiceprintMatcher.OwnerVoiceprintProfile? {
        synchronized(lock) {
            if (!cacheLoaded) {
                cachedProfile = loadFromFile(storageFile(context), kekOverride = null)
                cacheLoaded = true
            }
            return cachedProfile?.let { deepCopyProfile(it) }
        }
    }

    fun loadFromFile(
        file: File,
        kekOverride: SecretKey? = null,
        expectedModelId: String = VoiceprintMatcher.DEFAULT_MODEL_ID,
        expectedDim: Int = VoiceprintMatcher.DEFAULT_EMBEDDING_DIM
    ): VoiceprintMatcher.OwnerVoiceprintProfile? {
        if (!file.isFile) return null
        // Strict Fail-Closed: voiceprint files MUST be IFTENC1 encrypted envelopes (never plaintext).
        val isEncrypted = runCatching {
            val head = ByteArray(16)
            file.inputStream().use { ins ->
                val n = ins.read(head)
                n > 0 && SecureFileStore.isEncryptedEnvelope(head.copyOf(n))
            }
        }.getOrDefault(false)
        if (!isEncrypted) return null

        val text = runCatching {
            SecureFileStore.readTextWithAutoMigrate(file, kekOverride = kekOverride)
        }.getOrNull() ?: return null
        return VoiceprintMatcher.fromJson(text, expectedModelId = expectedModelId, expectedDim = expectedDim)
    }

    fun save(context: Context, profile: VoiceprintMatcher.OwnerVoiceprintProfile): Boolean {
        synchronized(lock) {
            val ok = saveToFile(storageFile(context), profile, kekOverride = null)
            if (ok) {
                zeroProfileInMemory(cachedProfile)
                cachedProfile = deepCopyProfile(profile)
                cacheLoaded = true
            }
            return ok
        }
    }

    fun saveToFile(
        file: File,
        profile: VoiceprintMatcher.OwnerVoiceprintProfile,
        kekOverride: SecretKey? = null
    ): Boolean {
        file.parentFile?.mkdirs()
        val json = VoiceprintMatcher.toJson(profile)
        return SecureFileStore.writeTextAtomic0600(file, json, kekOverride = kekOverride)
    }

    fun clear(context: Context): Boolean {
        synchronized(lock) {
            val ok = clearFile(storageFile(context))
            zeroProfileInMemory(cachedProfile)
            cachedProfile = null
            cacheLoaded = true
            return ok
        }
    }

    fun clearFile(file: File): Boolean {
        if (!file.exists()) return true
        return runCatching { file.delete() }.getOrDefault(false)
    }

    fun isEnrolled(context: Context): Boolean = synchronized(lock) {
        if (!cacheLoaded) {
            cachedProfile = loadFromFile(storageFile(context), kekOverride = null)
            cacheLoaded = true
        }
        (cachedProfile?.samples?.size ?: 0) >= VoiceprintMatcher.MIN_ENROLL_SAMPLES
    }

    fun enrolledSampleCount(context: Context): Int = synchronized(lock) {
        if (!cacheLoaded) {
            cachedProfile = loadFromFile(storageFile(context), kekOverride = null)
            cacheLoaded = true
        }
        cachedProfile?.samples?.size ?: 0
    }

    fun invalidateMemoryCache() {
        synchronized(lock) {
            zeroProfileInMemory(cachedProfile)
            cachedProfile = null
            cacheLoaded = false
        }
    }

    private fun deepCopyProfile(p: VoiceprintMatcher.OwnerVoiceprintProfile): VoiceprintMatcher.OwnerVoiceprintProfile {
        return p.copy(
            centroid = p.centroid.copyOf(),
            samples = p.samples.map { it.copy(embedding = it.embedding.copyOf()) }
        )
    }

    private fun zeroProfileInMemory(profile: VoiceprintMatcher.OwnerVoiceprintProfile?) {
        if (profile == null) return
        runCatching {
            Arrays.fill(profile.centroid, 0f)
            for (s in profile.samples) {
                Arrays.fill(s.embedding, 0f)
            }
        }
    }
}
