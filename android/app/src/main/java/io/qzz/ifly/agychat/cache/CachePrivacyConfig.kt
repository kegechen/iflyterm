package io.qzz.ifly.agychat.cache

import android.content.SharedPreferences
import java.io.File
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Global local cache privacy mode (user-configurable in "存储与隐私缓存" settings sheet).
 */
enum class CachePrivacyMode(val prefValue: String) {
    /** Default: AES-256-GCM chunked encrypted disk cache + RAM L1. */
    ENCRYPTED_DISK("encrypted_disk"),

    /** Zero disk writes; RAM-only LRU (cleared on process exit / host switch). */
    MEMORY_ONLY("memory_only"),

    /** Zero disk & zero RAM cache; every preview fetches directly from PC. */
    DISABLED("disabled");

    companion object {
        fun fromPref(raw: String?): CachePrivacyMode {
            return when (raw?.trim()?.lowercase(Locale.US)) {
                MEMORY_ONLY.prefValue -> MEMORY_ONLY
                DISABLED.prefValue -> DISABLED
                else -> ENCRYPTED_DISK
            }
        }
    }
}

/**
 * Minimal key-value preference store abstraction so [CachePrivacyConfig] and
 * [AndroidKeystoreCacheKeyProvider] are 100% pure-JVM testable without Android SharedPreferences.
 */
interface CachePrefsStore {
    fun getString(key: String, defaultValue: String): String
    fun putString(key: String, value: String)
    fun getLong(key: String, defaultValue: Long): Long
    fun putLong(key: String, value: Long)
    fun getInt(key: String, defaultValue: Int): Int
    fun putInt(key: String, value: Int)
}

class SharedPreferencesCachePrefsStore(
    private val prefs: SharedPreferences
) : CachePrefsStore {
    override fun getString(key: String, defaultValue: String): String =
        prefs.getString(key, defaultValue) ?: defaultValue

    override fun putString(key: String, value: String) {
        prefs.edit().putString(key, value).apply()
    }

    override fun getLong(key: String, defaultValue: Long): Long =
        prefs.getLong(key, defaultValue)

    override fun putLong(key: String, value: Long) {
        prefs.edit().putLong(key, value).apply()
    }

    override fun getInt(key: String, defaultValue: Int): Int =
        prefs.getInt(key, defaultValue)

    override fun putInt(key: String, value: Int) {
        prefs.edit().putInt(key, value).apply()
    }
}

class InMemoryCachePrefsStore : CachePrefsStore {
    private val map = ConcurrentHashMap<String, Any>()

    override fun getString(key: String, defaultValue: String): String =
        (map[key] as? String) ?: defaultValue

    override fun putString(key: String, value: String) {
        map[key] = value
    }

    override fun getLong(key: String, defaultValue: Long): Long =
        (map[key] as? Long) ?: defaultValue

    override fun putLong(key: String, value: Long) {
        map[key] = value
    }

    override fun getInt(key: String, defaultValue: Int): Int =
        (map[key] as? Int) ?: defaultValue

    override fun putInt(key: String, value: Int) {
        map[key] = value
    }
}

/**
 * Provides usable storage bytes on the partition hosting the cache directory.
 * Defaults to `java.io.File.usableSpace` (works identically on Android and pure JVM).
 */
fun interface StorageFreeBytesProvider {
    fun usableBytes(): Long
}

/**
 * Aggregated cache storage statistics model consumed directly by the "存储与隐私缓存" settings UI
 * (3-segment bar: preview+media, snapshots, sound+temp; plus quota clamp & degraded hints).
 */
data class CacheStorageStats(
    val configuredMode: CachePrivacyMode,
    val effectiveMode: CachePrivacyMode,
    val configuredQuotaBytes: Long,
    val effectiveBudgetBytes: Long,
    val isClampedByDeviceSpace: Boolean,
    val hotPreviewBucketBytes: Long,
    val largeMediaBucketBytes: Long,
    val hotPreviewBucketBudgetBytes: Long,
    val largeMediaBucketBudgetBytes: Long,
    val previewEntryCount: Int,
    val snapshotBytes: Long,
    val snapshotEntryCount: Int,
    val auxiliaryTempBytes: Long,
    val memoryRamBytes: Long,
    val memoryEntryCount: Int,
    val availableDeviceBytes: Long,
    val freeSpaceLimitBytes: Long,
    val degradedToMemoryOnly: Boolean,
    val degradedReason: String
) {
    /** Segment 1 (blue): file previews & media (HOT_PREVIEW + LARGE_MEDIA buckets). */
    val previewTotalBytes: Long
        get() = hotPreviewBucketBytes + largeMediaBucketBytes

    /** Total local disk footprint across all 3 UI segments. */
    val totalDiskBytes: Long
        get() = previewTotalBytes + snapshotBytes + auxiliaryTempBytes

    /** Ratio of total disk usage to effective budget in [0.0, 1.0]. */
    val usageRatio: Double
        get() = if (effectiveBudgetBytes <= 0L) 0.0
        else (totalDiskBytes.toDouble() / effectiveBudgetBytes.toDouble()).coerceIn(0.0, 1.0)
}

/**
 * Outcome returned after executing a full Crypto-Shredding wipe or mode downgrade wipe.
 */
data class CacheWipeReport(
    val newKeyEpoch: Int,
    val freedDiskBytes: Long,
    val clearedPreviewEntries: Int,
    val clearedSnapshotEntries: Int,
    val clearedRamEntries: Int,
    val durationMs: Long
)

/**
 * Unified local cache privacy configuration, dynamic 5%-of-free-space quota calculation,
 * per-host `noLocalCache` resolution, Keystore degradation tracking, and Crypto-Shredding
 * wipe orchestration.
 */
class CachePrivacyConfig(
    private val prefs: CachePrefsStore,
    private val freeBytesProvider: StorageFreeBytesProvider,
    private val hostNoLocalCacheProvider: (String) -> Boolean = { false }
) : CacheKeyRecoveryListener {

    private val lock = Any()
    private val listeners = CopyOnWriteArrayList<Listener>()

    @Volatile
    private var mode: CachePrivacyMode = CachePrivacyMode.fromPref(
        prefs.getString(PREF_CACHE_MODE, CachePrivacyMode.ENCRYPTED_DISK.prefValue)
    )

    @Volatile
    private var quotaBytes: Long = normalizeQuotaTier(
        prefs.getLong(PREF_DISK_QUOTA_BYTES, DEFAULT_QUOTA_BYTES)
    )

    private val degradedFlag = AtomicBoolean(false)

    @Volatile
    private var degradedReasonText: String = ""

    /** Optional hook invoked when Keystore recovery requires wiping stale disk blobs. */
    @Volatile
    var onDiskShredRequested: ((newKeyEpoch: Int, reason: String) -> Unit)? = null

    interface Listener {
        fun onPrivacyConfigChanged(
            previousMode: CachePrivacyMode,
            newMode: CachePrivacyMode,
            newQuotaBytes: Long
        )
    }

    fun addListener(listener: Listener) {
        listeners.addIfAbsent(listener)
    }

    fun removeListener(listener: Listener) {
        listeners.remove(listener)
    }

    /** User-configured mode persisted in preferences. */
    fun getConfiguredMode(): CachePrivacyMode = mode

    /**
     * Effective runtime mode: falls back to [CachePrivacyMode.MEMORY_ONLY] when Android Keystore
     * is permanently unavailable on the device (Fail-Closed: NEVER writes plaintext to disk).
     */
    fun getEffectiveMode(): CachePrivacyMode {
        val m = mode
        return if (m == CachePrivacyMode.ENCRYPTED_DISK && degradedFlag.get()) {
            CachePrivacyMode.MEMORY_ONLY
        } else {
            m
        }
    }

    fun isDegradedToMemoryOnly(): Boolean = degradedFlag.get()

    fun getDegradedReason(): String = degradedReasonText

    /**
     * Updates the persisted cache privacy mode and notifies listeners.
     * Note: switching away from [CachePrivacyMode.ENCRYPTED_DISK] should be paired with
     * [wipeAllCryptoShred] (or via a coordinator) to immediately shred disk blobs.
     */
    fun setMode(newMode: CachePrivacyMode): Boolean {
        val prev: CachePrivacyMode
        synchronized(lock) {
            prev = mode
            if (prev == newMode) return false
            mode = newMode
            prefs.putString(PREF_CACHE_MODE, newMode.prefValue)
        }
        notifyListeners(prev, newMode, quotaBytes)
        return true
    }

    /** Returns the user-selected quota tier (`50 MB`, `150 MB`, or `300 MB`). */
    fun getConfiguredQuotaBytes(): Long = quotaBytes

    fun setQuotaBytes(requestedBytes: Long): Long {
        val normalized = normalizeQuotaTier(requestedBytes)
        val curMode: CachePrivacyMode
        synchronized(lock) {
            curMode = mode
            if (quotaBytes == normalized) return normalized
            quotaBytes = normalized
            prefs.putLong(PREF_DISK_QUOTA_BYTES, normalized)
        }
        notifyListeners(curMode, curMode, normalized)
        return normalized
    }

    /**
     * Computes the actual enforced disk budget:
     * `min(configuredQuotaBytes, floor(deviceUsableBytes * 0.05))`.
     * Returns `0` when [getEffectiveMode] != [CachePrivacyMode.ENCRYPTED_DISK].
     */
    fun computeEffectiveBudgetBytes(): Long {
        if (getEffectiveMode() != CachePrivacyMode.ENCRYPTED_DISK) return 0L
        return computeEffectiveBudgetForQuota(quotaBytes, freeBytesProvider.usableBytes())
    }

    /**
     * Computes whether the device's 5% free-space cap is currently restricting [quotaBytes].
     */
    fun isQuotaClampedByDeviceSpace(): Boolean {
        if (getEffectiveMode() != CachePrivacyMode.ENCRYPTED_DISK) return false
        val usable = freeBytesProvider.usableBytes().coerceAtLeast(0L)
        val cap = computeFreeSpaceCapBytes(usable)
        return cap < quotaBytes
    }

    /**
     * Splits [effectiveBudgetBytes] into the two content buckets (`HOT_PREVIEW` 2/3, `LARGE_MEDIA` 1/3).
     */
    fun computeBucketBudgets(): Pair<Long, Long> {
        val total = computeEffectiveBudgetBytes()
        if (total <= 0L) return 0L to 0L
        val hotPreview = (total * HOT_PREVIEW_BUCKET_RATIO_NUM) / BUCKET_RATIO_DEN
        val largeMedia = (total - hotPreview).coerceAtLeast(0L)
        return hotPreview to largeMedia
    }

    /**
     * Returns whether encrypted disk caching is permitted for [hostId].
     * Respects global effective mode AND per-host `HostProfile.noLocalCache`.
     */
    fun isDiskAllowed(hostId: String, hostNoLocalCacheOverride: Boolean? = null): Boolean {
        if (hostId.isBlank()) return false
        if (getEffectiveMode() != CachePrivacyMode.ENCRYPTED_DISK) return false
        val noCache = hostNoLocalCacheOverride ?: runCatching { hostNoLocalCacheProvider(hostId) }.getOrDefault(false)
        return !noCache
    }

    /**
     * Returns whether in-memory caching (RAM L1 / metadata / MEMORY_ONLY) is permitted for [hostId].
     * Per-host `noLocalCache == true` is strictly equivalent to `DISABLED` (zero disk, zero RAM).
     */
    fun isMemoryAllowed(hostId: String, hostNoLocalCacheOverride: Boolean? = null): Boolean {
        if (hostId.isBlank()) return false
        if (getEffectiveMode() == CachePrivacyMode.DISABLED) return false
        val noCache = hostNoLocalCacheOverride ?: runCatching { hostNoLocalCacheProvider(hostId) }.getOrDefault(false)
        return !noCache
    }

    /**
     * Marks Android Keystore permanently unavailable for this process and forces safe fallback to
     * [CachePrivacyMode.MEMORY_ONLY] (zero plaintext disk writes).
     */
    fun markKeystoreDegradedToMemoryOnly(reason: String) {
        val prevEffective = getEffectiveMode()
        degradedReasonText = reason.trim()
        val changed = degradedFlag.compareAndSet(false, true)
        if (changed) {
            onDiskShredRequested?.invoke(0, reason)
            notifyListeners(prevEffective, getEffectiveMode(), quotaBytes)
        }
    }

    /** Clears degraded state (for tests or explicit recovery). */
    fun clearDegradedStateForTest() {
        degradedFlag.set(false)
        degradedReasonText = ""
    }

    override fun onKeyRotatedCryptoShred(newKeyEpoch: Int, reason: String) {
        onDiskShredRequested?.invoke(newKeyEpoch, reason)
    }

    override fun onKeystoreUnavailableDegradeToMemoryOnly(reason: String) {
        markKeystoreDegradedToMemoryOnly(reason)
    }

    /**
     * Collects a unified [CacheStorageStats] snapshot across [LocalContentCache],
     * [EncryptedSnapshotCache], [HostMetadataRamCache], and auxiliary temp/sound directories.
     */
    fun collectStorageStats(
        contentCache: LocalContentCache? = null,
        snapshotCache: EncryptedSnapshotCache? = null,
        ramCache: HostMetadataRamCache? = null,
        auxiliaryDirs: List<File> = emptyList()
    ): CacheStorageStats {
        val usable = freeBytesProvider.usableBytes().coerceAtLeast(0L)
        val freeCap = computeFreeSpaceCapBytes(usable)
        val effMode = getEffectiveMode()
        val effBudget = if (effMode == CachePrivacyMode.ENCRYPTED_DISK) {
            minOf(quotaBytes, freeCap)
        } else {
            0L
        }
        val (hotPreviewBudget, largeMediaBudget) = if (effBudget > 0L) {
            val hotPreview = (effBudget * HOT_PREVIEW_BUCKET_RATIO_NUM) / BUCKET_RATIO_DEN
            hotPreview to (effBudget - hotPreview)
        } else {
            0L to 0L
        }
        val cStats = contentCache?.stats()
        val sStats = snapshotCache?.stats()
        val rStats = ramCache?.stats()
        val auxBytes = auxiliaryDirs.sumOf { dirSizeBytes(it) }

        return CacheStorageStats(
            configuredMode = mode,
            effectiveMode = effMode,
            configuredQuotaBytes = quotaBytes,
            effectiveBudgetBytes = effBudget,
            isClampedByDeviceSpace = effMode == CachePrivacyMode.ENCRYPTED_DISK && freeCap < quotaBytes,
            hotPreviewBucketBytes = cStats?.hotPreviewDiskBytes ?: 0L,
            largeMediaBucketBytes = cStats?.largeMediaDiskBytes ?: 0L,
            hotPreviewBucketBudgetBytes = hotPreviewBudget,
            largeMediaBucketBudgetBytes = largeMediaBudget,
            previewEntryCount = cStats?.diskEntryCount ?: 0,
            snapshotBytes = sStats?.diskBytes ?: 0L,
            snapshotEntryCount = sStats?.diskEntryCount ?: 0,
            auxiliaryTempBytes = auxBytes,
            memoryRamBytes = (cStats?.ramBytes ?: 0L) + (sStats?.ramBytes ?: 0L) + (rStats?.estimatedBytes ?: 0L),
            memoryEntryCount = (cStats?.ramEntryCount ?: 0) + (sStats?.ramEntryCount ?: 0) + (rStats?.entryCount ?: 0),
            availableDeviceBytes = usable,
            freeSpaceLimitBytes = freeCap,
            degradedToMemoryOnly = degradedFlag.get(),
            degradedReason = degradedReasonText
        )
    }

    /**
     * Orchestrates one-click Crypto-Shredding across all cache layers and ephemeral temp dirs:
     * 1. Rotates/destroys the KEK & bumps `keyEpoch` (instantly invalidates all ciphertext);
     * 2. Deletes encrypted disk blobs & RAM entries in [contentCache], [snapshotCache], [ramCache];
     * 3. Clears auxiliary temporary directories (e.g. `cacheDir/shared`, `preview_ephemeral`,
     *    `preview_tmp`, `inline_audio`, sound cache) — NEVER touches user exports in `Download/iFlyTerm/`.
     */
    fun orchestrateCryptoShredAll(
        crypto: ChunkedCacheCrypto,
        contentCache: LocalContentCache? = null,
        snapshotCache: EncryptedSnapshotCache? = null,
        ramCache: HostMetadataRamCache? = null,
        auxiliaryDirsToClean: List<File> = emptyList(),
        extraCleaner: (() -> Unit)? = null,
        reason: String = "user_wipe_all"
    ): CacheWipeReport {
        val startNs = System.nanoTime()
        val before = collectStorageStats(contentCache, snapshotCache, ramCache, auxiliaryDirsToClean)
        val newEpoch = crypto.cryptoShredRotateKey(reason)
        contentCache?.wipeAllDiskAndMemory()
        snapshotCache?.wipeAll()
        ramCache?.clearAll()
        for (dir in auxiliaryDirsToClean) {
            deleteDirectoryContents(dir)
        }
        runCatching { extraCleaner?.invoke() }
        val elapsedMs = ((System.nanoTime() - startNs) / 1_000_000L).coerceAtLeast(0L)
        return CacheWipeReport(
            newKeyEpoch = newEpoch,
            freedDiskBytes = before.totalDiskBytes,
            clearedPreviewEntries = before.previewEntryCount,
            clearedSnapshotEntries = before.snapshotEntryCount,
            clearedRamEntries = before.memoryEntryCount,
            durationMs = elapsedMs
        )
    }

    /**
     * Convenience helper for UI mode transitions: updates [mode] and immediately performs
     * Crypto-Shredding when leaving [CachePrivacyMode.ENCRYPTED_DISK], and also wipes all RAM
     * caches when entering [CachePrivacyMode.DISABLED].
     */
    fun switchModeWithCleanup(
        newMode: CachePrivacyMode,
        crypto: ChunkedCacheCrypto,
        contentCache: LocalContentCache? = null,
        snapshotCache: EncryptedSnapshotCache? = null,
        ramCache: HostMetadataRamCache? = null,
        auxiliaryDirsToClean: List<File> = emptyList(),
        extraRamCleaner: (() -> Unit)? = null
    ): CacheWipeReport? {
        val prev = mode
        setMode(newMode)
        return when (newMode) {
            CachePrivacyMode.DISABLED -> {
                orchestrateCryptoShredAll(
                    crypto = crypto,
                    contentCache = contentCache,
                    snapshotCache = snapshotCache,
                    ramCache = ramCache,
                    auxiliaryDirsToClean = auxiliaryDirsToClean,
                    extraCleaner = extraRamCleaner,
                    reason = "mode_switched_disabled"
                )
            }
            CachePrivacyMode.MEMORY_ONLY -> {
                if (prev == CachePrivacyMode.ENCRYPTED_DISK) {
                    val startNs = System.nanoTime()
                    val before = collectStorageStats(contentCache, snapshotCache, null, auxiliaryDirsToClean)
                    val newEpoch = crypto.cryptoShredRotateKey("mode_switched_memory_only")
                    contentCache?.wipeDiskOnly()
                    snapshotCache?.wipeDiskOnly()
                    for (dir in auxiliaryDirsToClean) {
                        deleteDirectoryContents(dir)
                    }
                    val elapsedMs = ((System.nanoTime() - startNs) / 1_000_000L).coerceAtLeast(0L)
                    CacheWipeReport(
                        newKeyEpoch = newEpoch,
                        freedDiskBytes = before.totalDiskBytes,
                        clearedPreviewEntries = before.previewEntryCount,
                        clearedSnapshotEntries = before.snapshotEntryCount,
                        clearedRamEntries = 0,
                        durationMs = elapsedMs
                    )
                } else {
                    null
                }
            }
            CachePrivacyMode.ENCRYPTED_DISK -> null
        }
    }

    private fun notifyListeners(
        prev: CachePrivacyMode,
        current: CachePrivacyMode,
        quota: Long
    ) {
        for (l in listeners) {
            runCatching { l.onPrivacyConfigChanged(prev, current, quota) }
        }
    }

    companion object {
        const val PREF_CACHE_MODE = "local_cache_privacy_mode_v1"
        const val PREF_DISK_QUOTA_BYTES = "local_cache_disk_quota_bytes_v1"

        const val QUOTA_50_MB: Long = 50L * 1024L * 1024L
        const val QUOTA_150_MB: Long = 150L * 1024L * 1024L
        const val QUOTA_300_MB: Long = 300L * 1024L * 1024L
        const val DEFAULT_QUOTA_BYTES: Long = QUOTA_150_MB
        const val MEMORY_ONLY_RAM_LIMIT_BYTES: Long = 24L * 1024L * 1024L

        val ALLOWED_QUOTA_TIERS_BYTES: List<Long> = listOf(QUOTA_50_MB, QUOTA_150_MB, QUOTA_300_MB)

        const val MAX_FREE_SPACE_RATIO: Double = 0.05
        private const val HOT_PREVIEW_BUCKET_RATIO_NUM: Long = 2L
        private const val BUCKET_RATIO_DEN: Long = 3L

        fun normalizeQuotaTier(requestedBytes: Long): Long {
            return when {
                requestedBytes <= QUOTA_50_MB -> QUOTA_50_MB
                requestedBytes <= QUOTA_150_MB -> QUOTA_150_MB
                else -> QUOTA_300_MB
            }
        }

        fun computeFreeSpaceCapBytes(usableBytes: Long): Long {
            if (usableBytes <= 0L) return 0L
            return (usableBytes.toDouble() * MAX_FREE_SPACE_RATIO).toLong().coerceAtLeast(0L)
        }

        fun computeEffectiveBudgetForQuota(configuredQuotaBytes: Long, usableBytes: Long): Long {
            val normalized = normalizeQuotaTier(configuredQuotaBytes)
            return minOf(normalized, computeFreeSpaceCapBytes(usableBytes)).coerceAtLeast(0L)
        }

        internal fun dirSizeBytes(file: File): Long {
            if (!file.exists()) return 0L
            if (file.isFile) return file.length().coerceAtLeast(0L)
            var sum = 0L
            val children = file.listFiles() ?: return 0L
            for (child in children) {
                sum += dirSizeBytes(child)
            }
            return sum
        }

        internal fun deleteDirectoryContents(dir: File) {
            if (!dir.exists()) return
            if (dir.isFile) {
                runCatching { dir.delete() }
                return
            }
            val children = dir.listFiles() ?: return
            for (child in children) {
                deleteRecursively(child)
            }
        }

        internal fun deleteRecursively(file: File) {
            if (!file.exists()) return
            if (file.isDirectory) {
                file.listFiles()?.forEach { deleteRecursively(it) }
            }
            runCatching { file.delete() }
        }
    }
}

/**
 * Unified sensitive-path, header (`X-iFlyTerm-No-Cache`), and forbidden-endpoint guard shared by
 * [LocalContentCache], [EncryptedSnapshotCache], and [HostMetadataRamCache].
 *
 * Mirrors both the architecture spec §6.3 red-line regex list and PC server `downloadFilePolicy`
 * (`server/agy_chat.go`). Any hit is strictly prohibited from disk persistence.
 */
object CacheSensitivityGuard {
    const val HEADER_NO_CACHE = "X-iFlyTerm-No-Cache"
    const val HEADER_FILE_MTIME_MS = "X-File-Mtime-Ms"
    const val HEADER_THUMB_PX = "X-iFlyTerm-Thumb"

    private val EXACT_SENSITIVE_BASENAMES = setOf(
        ".env",
        "web.json",
        "admin.json",
        "web-token",
        "hook-token",
        "relay-secret.json",
        "relay-config.json",
        "relay-identity.key",
        "relay-identity.crt",
        "authorized_devices.json",
        "web_sessions.json",
        "voice.json",
        "fed_hosts.json",
        "fed_exposures.json",
        "paired_hosts.json",
        "fed-exposures.json",
        "fed-config.json",
        "fed-audit.jsonl",
        "fed-reqs-state.json",
        ".credentials.json",
        "oauth_creds.json",
        "id_rsa",
        "id_ed25519",
        "id_ecdsa",
        "id_dsa",
        "authorized_keys",
        "known_hosts",
        "credentials",
        ".git-credentials",
        ".npmrc",
        ".netrc",
        ".pypirc",
        ".pgpass",
        ".my.cnf",
        ".bash_history",
        ".zsh_history",
        "shadow",
        "sudoers"
    )

    private val SENSITIVE_EXTENSIONS = setOf(
        ".key",
        ".pem",
        ".p12",
        ".pfx",
        ".jks",
        ".keystore",
        ".kdbx",
        ".ppk",
        ".mobileprovision",
        ".age"
    )

    private val SENSITIVE_PREFIXES = listOf(
        ".env.",
        "id_rsa",
        "id_ed25519",
        "id_ecdsa",
        "id_dsa"
    )

    private val SENSITIVE_BASENAME_REGEX = Regex(
        pattern = "(secret|token|password|credential|api[_-]?key|private)",
        option = RegexOption.IGNORE_CASE
    )

    private val SENSITIVE_CONFIG_ANCESTOR_DIRS = setOf(
        ".ssh",
        ".gnupg",
        ".aws",
        ".azure",
        ".kube",
        ".docker",
        ".claude",
        ".codex",
        ".gemini",
        ".config",
        "wt-mirror",
        "iflyterm"
    )

    private val FORBIDDEN_ENDPOINT_MARKERS = listOf(
        "/api/agy/conversations",
        "agy/conversations",
        "conversations_list",
        "conversation_list",
        "/api/auth/pending",
        "auth/pending",
        "/api/fed/approvals",
        "fed/approvals",
        "/api/fed/req/status",
        "fed/req/status",
        "/api/host/metrics",
        "host/metrics",
        "/api/fed/audit",
        "fed/audit",
        "/api/doctor/bundle",
        "doctor/bundle",
        "/ws/pty",
        "terminal_pty"
    )

    /**
     * Parses `X-iFlyTerm-No-Cache` response header values (`1`, `true`, `yes` -> true).
     */
    fun isNoCacheHeaderSet(headerValue: String?): Boolean {
        val clean = headerValue?.trim()?.lowercase(Locale.US) ?: return false
        return clean == "1" || clean == "true" || clean == "yes"
    }

    /**
     * Returns true if [remotePath] matches any sensitive filename, extension, keyword pattern,
     * or sensitive config ancestor directory rule.
     */
    fun isSensitivePath(remotePath: String?): Boolean {
        val raw = remotePath?.trim() ?: return false
        if (raw.isEmpty()) return false
        val normalized = raw.replace('\\', '/').trimEnd('/')
        if (normalized.isEmpty()) return false

        val segments = normalized.split('/').filter { it.isNotEmpty() }
        if (segments.isEmpty()) return false

        // Strip trailing dots/spaces (Windows path normalization defense).
        val base = segments.last().trimEnd('.', ' ').lowercase(Locale.US)
        if (base.isEmpty()) return false

        if (base in EXACT_SENSITIVE_BASENAMES) return true
        for (prefix in SENSITIVE_PREFIXES) {
            if (base.startsWith(prefix)) return true
        }
        for (ext in SENSITIVE_EXTENSIONS) {
            if (base.endsWith(ext)) return true
        }
        if (SENSITIVE_BASENAME_REGEX.containsMatchIn(base)) return true

        // Mirror server downloadFilePolicy: sensitive config files inside sensitive ancestor dirs.
        if (base == "settings.json" || base == "auth.json" || base == "models.json" || base.contains("oauth")) {
            val ancestors = segments.dropLast(1).map { it.lowercase(Locale.US) }
            if (ancestors.any { it in SENSITIVE_CONFIG_ANCESTOR_DIRS }) {
                return true
            }
        }
        return false
    }

    /**
     * Hard red-line guard: returns true if [endpointOrKey] refers to `GET /api/agy/conversations`
     * (explicitly excluded from caching) or real-time/security endpoints.
     */
    fun isForbiddenEndpointOrKey(endpointOrKey: String?): Boolean {
        val raw = endpointOrKey?.trim()?.lowercase(Locale.US) ?: return true
        if (raw.isEmpty()) return true
        if (raw == "conversations") return true
        val noQuery = raw.substringBefore('?')
        if (noQuery == "conversations" || noQuery.endsWith("/conversations")) return true
        return FORBIDDEN_ENDPOINT_MARKERS.any { noQuery.contains(it) }
    }
}
