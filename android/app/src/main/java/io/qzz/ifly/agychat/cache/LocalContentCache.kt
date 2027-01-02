package io.qzz.ifly.agychat.cache

import io.qzz.ifly.agychat.HostTag
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.File
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.security.MessageDigest
import java.security.SecureRandom
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

/**
 * Content variant stored in [LocalContentCache].
 */
enum class CacheVariant(val wireName: String, val thumbPx: Int) {
    ORIG("orig", 0),
    THUMB_144("thumb_144", 144),
    THUMB_360("thumb_360", 360),
    THUMB_480("thumb_480", 480);

    val isThumb: Boolean
        get() = thumbPx > 0

    companion object {
        fun fromThumbPx(px: Int): CacheVariant? = when (px) {
            144 -> THUMB_144
            360 -> THUMB_360
            480 -> THUMB_480
            else -> null
        }

        fun fromWireName(raw: String): CacheVariant? = values().firstOrNull { it.wireName == raw }
    }
}

/**
 * Dual-bucket quota partition for [LocalContentCache] (Architecture Spec v3.0 §4.2.5):
 * - [HOT_PREVIEW]: 2/3 of effective budget (default 100 MB), 7-day TTL (thumbnails, normal images,
 *   code/text/documents, small audio/media < 15 MiB).
 * - [LARGE_MEDIA]: 1/3 of effective budget (default 50 MB), 3-day TTL (original `.pdf` files or
 *   original files >= 15 MiB).
 */
enum class CacheBucket(val wireName: String) {
    HOT_PREVIEW("HOT_PREVIEW"),
    LARGE_MEDIA("LARGE_MEDIA");

    companion object {
        fun fromWireName(raw: String): CacheBucket? = when (raw.trim().uppercase(Locale.US)) {
            "HOT_PREVIEW", "ORIG", "THUMB" -> HOT_PREVIEW
            "LARGE_MEDIA" -> LARGE_MEDIA
            else -> null
        }
    }
}

/**
 * Content freshness category driving tiered zero-network freshness windows:
 * - [STATIC_MEDIA]: images / PDF / audio / video -> 300s (5 minutes)
 * - [ACTIVE_TEXT]: code / text / markdown / logs -> 60s
 */
enum class ContentCategory(val freshnessWindowMs: Long) {
    STATIC_MEDIA(300_000L),
    ACTIVE_TEXT(60_000L);

    companion object {
        private val STATIC_MEDIA_EXTS = setOf(
            "jpg", "jpeg", "png", "webp", "gif", "bmp", "heic", "heif", "avif", "svg", "ico",
            "pdf",
            "mp3", "wav", "m4a", "aac", "ogg", "opus", "flac", "amr", "3gp",
            "mp4", "webm", "mkv", "mov", "m4v", "avi"
        )

        fun fromPath(remotePath: String): ContentCategory {
            val clean = remotePath.trim().replace('\\', '/')
            val base = clean.substringAfterLast('/')
            val dot = base.lastIndexOf('.')
            if (dot <= 0 || dot >= base.length - 1) return ACTIVE_TEXT
            val ext = base.substring(dot + 1).lowercase(Locale.US)
            return if (ext in STATIC_MEDIA_EXTS) STATIC_MEDIA else ACTIVE_TEXT
        }
    }
}

enum class CacheHitSource {
    DISK,
    RAM
}

/**
 * Metadata record persisted inside each host's encrypted `index.enc` (NEVER written in plaintext).
 */
data class ContentCacheEntry(
    val hostId: String,
    val remotePath: String,
    val cacheKey: String,
    val variant: CacheVariant,
    val bucket: CacheBucket,
    val blobId: String,
    val fileName: String,
    val plainSize: Long,
    val encryptedSize: Long,
    val etag: String,
    val remoteMtimeMs: Long,
    val contentType: String,
    val createdAtMs: Long,
    val verifiedAtMs: Long,
    val lastAccessAtMs: Long,
    val ttlMs: Long,
    val keyEpoch: Int
)

/**
 * Snapshot captured before starting an async network fetch and re-verified atomically under
 * `cacheLock` before committing any downloaded blob into disk index (4-way commit gate).
 */
data class CacheWriteGuard(
    val hostTag: HostTag,
    val keyEpoch: Int,
    val hostGen: Long
)

sealed class CacheLookupResult {
    data object Miss : CacheLookupResult()
    data class Hit(
        val entry: ContentCacheEntry,
        val fresh: Boolean,
        val source: CacheHitSource,
        val diskFile: File? = null,
        val ramBytes: ByteArray? = null
    ) : CacheLookupResult() {
        override fun equals(other: Any?): Boolean {
            if (this === other) return true
            if (other !is Hit) return false
            return entry == other.entry &&
                fresh == other.fresh &&
                source == other.source &&
                diskFile == other.diskFile &&
                ((ramBytes == null && other.ramBytes == null) ||
                    (ramBytes != null && other.ramBytes != null && ramBytes.contentEquals(other.ramBytes)))
        }

        override fun hashCode(): Int {
            var result = entry.hashCode()
            result = 31 * result + fresh.hashCode()
            result = 31 * result + source.hashCode()
            result = 31 * result + (diskFile?.hashCode() ?: 0)
            result = 31 * result + (ramBytes?.contentHashCode() ?: 0)
            return result
        }
    }
}

sealed class CachePutResult {
    data class Stored(
        val entry: ContentCacheEntry,
        val source: CacheHitSource
    ) : CachePutResult()

    data class Rejected(val reason: String) : CachePutResult()
}

data class LocalContentCacheStats(
    val hotPreviewDiskBytes: Long,
    val largeMediaDiskBytes: Long,
    val diskEntryCount: Int,
    val ramBytes: Long,
    val ramEntryCount: Int
) {
    val totalDiskBytes: Long
        get() = hotPreviewDiskBytes + largeMediaDiskBytes
}

/**
 * Unified encrypted local content cache for file previews, thumbnails, inline audio streaming,
 * and background task logs.
 *
 * Security & Concurrency Invariants:
 * 1. Explicit [HostTag] on every read/write API (never reads global active host implicitly).
 * 2. Immutable versioned blob filenames (`<hash>_<variant>_<blobId>.enc`) so SWR 200 updates
 *    never overwrite an open [ChunkedEncryptedMediaDataSource] fd in place.
 * 3. Atomic 4-way commit gate under [cacheLock]:
 *    `keyEpoch == guard.keyEpoch && hostGen[hostId] == guard.hostGen &&
 *     privacyConfig.isDiskAllowed(hostId) && currentHostEpochProvider() == hostTag.epoch`.
 * 4. Encrypted metadata index `index.enc` per host (zero plaintext paths/ETags on disk) with
 *    Fail-Closed recovery and orphan `.enc`/`.tmp` sweeping on corruption.
 * 5. Truncated / incomplete payloads are strictly rejected from [CacheVariant.ORIG].
 * 6. Sensitive paths ([CacheSensitivityGuard]) and `X-iFlyTerm-No-Cache` responses are never
 *    persisted and actively purge any previously cached entries for that path.
 * 7. Dual-bucket (HOT_PREVIEW 2/3 7d TTL; LARGE_MEDIA 1/3 3d TTL) LRU + TTL eviction.
 * 8. Single-Flight deduplication scoped by `(hostId, hostGen, keyEpoch, cacheKey, variant)`
 *    with per-waiter cancellation isolation.
 */
class LocalContentCache(
    private val rootDir: File,
    private val crypto: ChunkedCacheCrypto,
    private val privacyConfig: CachePrivacyConfig,
    private val currentHostEpochProvider: () -> Long,
    private val clockMs: () -> Long = System::currentTimeMillis,
    private val ramLimitBytes: Long = CachePrivacyConfig.MEMORY_ONLY_RAM_LIMIT_BYTES,
    private val flightScope: CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
) {
    private val cacheLock = Any()
    private val blobSeq = AtomicLong(1L)
    private val rng = SecureRandom()

    private val hostGenerations = ConcurrentHashMap<String, AtomicLong>()
    private val loadedHostDirs = HashSet<String>()

    /** Disk index keyed by `entryKey(hostId, cacheKey, variant)` -> [ContentCacheEntry]. */
    private val diskIndex = LinkedHashMap<String, ContentCacheEntry>(64, 0.75f, true)

    /** RAM LRU keyed by `entryKey(hostId, cacheKey, variant)` -> [RamEntry]. */
    private val ramCache = LinkedHashMap<String, RamEntry>(32, 0.75f, true)
    private var ramTotalBytes: Long = 0L

    private data class RamEntry(
        val meta: ContentCacheEntry,
        val bytes: ByteArray
    )

    private data class SingleFlightKey(
        val hostId: String,
        val hostGen: Long,
        val keyEpoch: Int,
        val cacheKey: String,
        val variant: CacheVariant
    )

    private class FlightHolder<T>(
        val deferred: CompletableDeferred<T>
    ) {
        val waiters = AtomicInteger(0)
        var job: Job? = null
        var cancelled: Boolean = false
    }

    private val singleFlightLock = Any()
    private val activeFlights = HashMap<SingleFlightKey, FlightHolder<*>>()

    init {
        if (!rootDir.exists()) {
            rootDir.mkdirs()
        }
        ChunkedCacheCrypto.chmodBestEffort(rootDir, 0b111_000_000, isDir = true)
    }

    fun currentHostGen(hostId: String): Long {
        if (hostId.isBlank()) return 0L
        return hostGenerations.computeIfAbsent(hostId) { AtomicLong(1L) }.get()
    }

    /**
     * Lightweight, zero-disk-I/O host generation bump used on synchronous paths (e.g. host deletion
     * or enabling `noLocalCache`) to immediately block any in-flight 4-way commits before async
     * disk cleanup executes.
     */
    fun bumpHostGen(hostId: String): Long {
        if (hostId.isBlank()) return 0L
        return hostGenerations.computeIfAbsent(hostId) { AtomicLong(1L) }.incrementAndGet()
    }

    /**
     * Captures a 4-way write guard snapshot BEFORE launching a network request.
     * Pass this snapshot to [putBytes] or [putStream] so any concurrent wipe, host deletion,
     * host switch, or privacy downgrade aborts the in-flight commit cleanly.
     */
    fun captureWriteGuard(hostTag: HostTag): CacheWriteGuard {
        return CacheWriteGuard(
            hostTag = hostTag,
            keyEpoch = crypto.currentKeyEpoch,
            hostGen = currentHostGen(hostTag.hostId)
        )
    }

    /**
     * Evaluates cache hit & tiered freshness for `(hostTag, remotePath, variant)`.
     */
    fun lookup(
        hostTag: HostTag,
        remotePath: String,
        variant: CacheVariant = CacheVariant.ORIG,
        knownSizeBytes: Long = -1L,
        knownMtimeMs: Long = -1L,
        categoryOverride: ContentCategory? = null
    ): CacheLookupResult {
        val hostId = hostTag.hostId
        if (hostId.isBlank() || remotePath.isBlank()) return CacheLookupResult.Miss

        if (CacheSensitivityGuard.isSensitivePath(remotePath)) {
            evictAllVariants(hostTag, remotePath)
            return CacheLookupResult.Miss
        }
        if (!privacyConfig.isMemoryAllowed(hostId)) {
            return CacheLookupResult.Miss
        }

        val now = clockMs()
        val cacheKey = hashRemotePath(remotePath)
        val mapKey = entryMapKey(hostId, cacheKey, variant)
        val category = categoryOverride ?: ContentCategory.fromPath(remotePath)

        synchronized(cacheLock) {
            if (currentHostEpochProvider() != hostTag.epoch) {
                return CacheLookupResult.Miss
            }

            // 1. Check RAM cache first (serves MEMORY_ONLY & hot entries).
            ramCache[mapKey]?.let { ram ->
                if (isExpired(ram.meta, now)) {
                    removeRamEntryLocked(mapKey)
                } else {
                    val touched = ram.meta.copy(lastAccessAtMs = now)
                    ramCache[mapKey] = ram.copy(meta = touched)
                    val fresh = evaluateFreshness(touched, now, category, knownSizeBytes, knownMtimeMs)
                    return CacheLookupResult.Hit(
                        entry = touched,
                        fresh = fresh,
                        source = CacheHitSource.RAM,
                        ramBytes = ram.bytes.copyOf()
                    )
                }
            }

            // 2. Check encrypted disk cache when allowed.
            if (!privacyConfig.isDiskAllowed(hostId)) {
                return CacheLookupResult.Miss
            }
            ensureHostLoadedLocked(hostId)
            val entry = diskIndex[mapKey] ?: return CacheLookupResult.Miss

            if (entry.keyEpoch != crypto.currentKeyEpoch || isExpired(entry, now)) {
                removeDiskEntryLocked(mapKey, persistIndex = true)
                return CacheLookupResult.Miss
            }
            val file = File(hostDir(hostId), entry.fileName)
            if (!file.exists() || !file.isFile) {
                removeDiskEntryLocked(mapKey, persistIndex = true)
                return CacheLookupResult.Miss
            }

            val touched = entry.copy(lastAccessAtMs = now)
            diskIndex[mapKey] = touched
            val fresh = evaluateFreshness(touched, now, category, knownSizeBytes, knownMtimeMs)
            return CacheLookupResult.Hit(
                entry = touched,
                fresh = fresh,
                source = CacheHitSource.DISK,
                diskFile = file
            )
        }
    }

    /**
     * Multi-variant thumbnail helper:
     * Checks local [CacheVariant.ORIG] first (avoiding network if original is already cached),
     * then checks [preferredThumb] (e.g. `THUMB_360` / `THUMB_144`).
     */
    fun lookupBestForThumbnail(
        hostTag: HostTag,
        remotePath: String,
        preferredThumb: CacheVariant = CacheVariant.THUMB_360,
        knownSizeBytes: Long = -1L,
        knownMtimeMs: Long = -1L
    ): CacheLookupResult {
        val origHit = lookup(
            hostTag = hostTag,
            remotePath = remotePath,
            variant = CacheVariant.ORIG,
            knownSizeBytes = knownSizeBytes,
            knownMtimeMs = knownMtimeMs,
            categoryOverride = ContentCategory.STATIC_MEDIA
        )
        if (origHit is CacheLookupResult.Hit) return origHit
        return lookup(
            hostTag = hostTag,
            remotePath = remotePath,
            variant = preferredThumb,
            knownSizeBytes = -1L, // Thumbnail byte size differs from original file size
            knownMtimeMs = knownMtimeMs,
            categoryOverride = ContentCategory.STATIC_MEDIA
        )
    }

    /**
     * Reads and decrypts bytes for a cache entry from RAM or encrypted disk.
     * On authentication failure (`AEADBadTagException`), automatically purges the corrupt entry
     * (Fail-Closed) and returns `null`.
     */
    fun readDecryptedBytes(
        hostTag: HostTag,
        remotePath: String,
        variant: CacheVariant = CacheVariant.ORIG
    ): ByteArray? {
        val hit = lookup(hostTag, remotePath, variant)
        if (hit !is CacheLookupResult.Hit) return null
        return readDecryptedBytes(hit)
    }

    fun readDecryptedBytes(hit: CacheLookupResult.Hit): ByteArray? {
        if (hit.source == CacheHitSource.RAM) {
            return hit.ramBytes?.copyOf()
        }
        val file = hit.diskFile ?: return null
        val aad = buildEntryAad(hit.entry)
        return try {
            crypto.decryptFileToBytes(file, aad, expectedKeyEpoch = crypto.currentKeyEpoch)
        } catch (_: Throwable) {
            purgeCorruptDiskEntry(hit.entry)
            null
        }
    }

    /**
     * Streams decrypted content directly into [output] (peak memory < 256 KiB).
     * Returns decrypted byte count or `-1L` on miss/auth failure.
     */
    fun readDecryptedToStream(hit: CacheLookupResult.Hit, output: OutputStream): Long {
        if (hit.source == CacheHitSource.RAM) {
            val bytes = hit.ramBytes ?: return -1L
            output.write(bytes)
            output.flush()
            return bytes.size.toLong()
        }
        val file = hit.diskFile ?: return -1L
        val aad = buildEntryAad(hit.entry)
        return try {
            crypto.decryptFileToStream(file, output, aad, expectedKeyEpoch = crypto.currentKeyEpoch)
        } catch (_: Throwable) {
            purgeCorruptDiskEntry(hit.entry)
            -1L
        }
    }

    /**
     * Opens a pure-JVM random-access reader over an encrypted disk entry (for unit tests and
     * internal media streaming).
     */
    fun openEncryptedRandomReader(
        hostTag: HostTag,
        remotePath: String,
        variant: CacheVariant = CacheVariant.ORIG
    ): ChunkedEncryptedRandomReader? {
        val hit = lookup(hostTag, remotePath, variant)
        if (hit !is CacheLookupResult.Hit || hit.source != CacheHitSource.DISK) return null
        val file = hit.diskFile ?: return null
        val aad = buildEntryAad(hit.entry)
        return try {
            crypto.openRandomReader(file, aad, expectedKeyEpoch = crypto.currentKeyEpoch)
        } catch (_: Throwable) {
            purgeCorruptDiskEntry(hit.entry)
            null
        }
    }

    /**
     * Opens an Android [ChunkedEncryptedMediaDataSource] streaming directly from the encrypted
     * immutable `.enc` blob on disk (zero plaintext temporary file).
     */
    fun openEncryptedMediaDataSource(
        hostTag: HostTag,
        remotePath: String,
        variant: CacheVariant = CacheVariant.ORIG
    ): ChunkedEncryptedMediaDataSource? {
        val reader = openEncryptedRandomReader(hostTag, remotePath, variant) ?: return null
        return ChunkedEncryptedMediaDataSource(reader)
    }

    /**
     * Writes in-memory [bytes] into encrypted disk cache (or RAM LRU in `MEMORY_ONLY` mode),
     * enforcing all security, anti-truncation, sensitivity, and 4-way commit gates.
     */
    fun putBytes(
        hostTag: HostTag,
        remotePath: String,
        bytes: ByteArray,
        variant: CacheVariant = CacheVariant.ORIG,
        etag: String = "",
        remoteMtimeMs: Long = 0L,
        contentType: String = "",
        truncated: Boolean = false,
        expectedContentLength: Long = bytes.size.toLong(),
        noCacheHeader: Boolean = false,
        responseThumbPx: Int? = null,
        requireThumbHeaderForThumbVariant: Boolean = true,
        writeGuard: CacheWriteGuard? = null
    ): CachePutResult {
        return putStream(
            hostTag = hostTag,
            remotePath = remotePath,
            input = ByteArrayInputStream(bytes),
            knownPlainSize = bytes.size.toLong(),
            variant = variant,
            etag = etag,
            remoteMtimeMs = remoteMtimeMs,
            contentType = contentType,
            truncated = truncated,
            expectedContentLength = expectedContentLength,
            noCacheHeader = noCacheHeader,
            responseThumbPx = responseThumbPx,
            requireThumbHeaderForThumbVariant = requireThumbHeaderForThumbVariant,
            writeGuard = writeGuard
        )
    }

    /**
     * Streams content from [input] into an immutable encrypted `.enc` blob (or RAM LRU in
     * `MEMORY_ONLY` mode) with 4-way atomic commit gating.
     */
    fun putStream(
        hostTag: HostTag,
        remotePath: String,
        input: InputStream,
        knownPlainSize: Long = -1L,
        variant: CacheVariant = CacheVariant.ORIG,
        etag: String = "",
        remoteMtimeMs: Long = 0L,
        contentType: String = "",
        truncated: Boolean = false,
        expectedContentLength: Long = knownPlainSize,
        noCacheHeader: Boolean = false,
        responseThumbPx: Int? = null,
        requireThumbHeaderForThumbVariant: Boolean = true,
        writeGuard: CacheWriteGuard? = null
    ): CachePutResult {
        val hostId = hostTag.hostId
        if (hostId.isBlank() || remotePath.isBlank()) {
            return CachePutResult.Rejected("blank_host_or_path")
        }

        // Red-line #1: Sensitive path or X-iFlyTerm-No-Cache MUST NEVER persist and MUST purge old entries.
        if (noCacheHeader || CacheSensitivityGuard.isSensitivePath(remotePath)) {
            evictAllVariants(hostTag, remotePath)
            return CachePutResult.Rejected("sensitive_or_no_cache")
        }

        // Red-line #2: Truncated/incomplete payloads MUST NEVER enter ORIG.
        if (variant == CacheVariant.ORIG) {
            if (truncated) {
                return CachePutResult.Rejected("truncated_orig_forbidden")
            }
            if (expectedContentLength >= 0L && knownPlainSize >= 0L && knownPlainSize != expectedContentLength) {
                return CachePutResult.Rejected("incomplete_orig_length_mismatch")
            }
        }

        // Red-line #3: Prevent original/thumbnail cross-bucket pollution when X-iFlyTerm-Thumb mismatches.
        if (variant.isThumb) {
            if (requireThumbHeaderForThumbVariant && responseThumbPx != variant.thumbPx) {
                return CachePutResult.Rejected("missing_or_mismatched_thumb_header")
            }
            if (responseThumbPx != null && responseThumbPx != variant.thumbPx) {
                return CachePutResult.Rejected("thumb_px_header_mismatch")
            }
        }

        if (!privacyConfig.isMemoryAllowed(hostId)) {
            return CachePutResult.Rejected("cache_disabled_for_host")
        }

        val guard = writeGuard ?: captureWriteGuard(hostTag)
        if (guard.hostTag != hostTag) {
            return CachePutResult.Rejected("write_guard_host_tag_mismatch")
        }

        val cacheKey = hashRemotePath(remotePath)
        val effectiveMode = privacyConfig.getEffectiveMode()

        // MEMORY_ONLY path: zero disk I/O, bounded RAM LRU.
        if (effectiveMode == CachePrivacyMode.MEMORY_ONLY || !privacyConfig.isDiskAllowed(hostId)) {
            return putRamOnly(
                hostTag = hostTag,
                remotePath = remotePath,
                cacheKey = cacheKey,
                input = input,
                knownPlainSize = knownPlainSize,
                expectedContentLength = expectedContentLength,
                variant = variant,
                etag = etag,
                remoteMtimeMs = remoteMtimeMs,
                contentType = contentType,
                guard = guard
            )
        }

        // ENCRYPTED_DISK path: enforce max single-entry size (50 MB) and effective budget > 0.
        val effectiveBudget = privacyConfig.computeEffectiveBudgetBytes()
        if (effectiveBudget <= 0L) {
            return CachePutResult.Rejected("zero_effective_disk_budget")
        }
        if (knownPlainSize > MAX_DISK_ENTRY_BYTES) {
            return CachePutResult.Rejected("exceeds_max_disk_entry_size")
        }

        // Ensure all known host directory indices are loaded (and any pre-existing crash orphans
        // swept) BEFORE creating/writing destFile so loadHostIndexFromDirLocked cannot delete our
        // brand-new blob and cross-host quota enforcement sees every host's existing entries.
        synchronized(cacheLock) {
            loadAllKnownHostDirsLocked()
            ensureHostLoadedLocked(hostId)
        }

        val blobId = nextBlobId()
        val fileName = "${cacheKey}_${variant.wireName}_$blobId.enc"
        val destFile = File(hostDir(hostId), fileName)
        val aad = CacheCryptoAad(
            hostId = hostId,
            cacheKey = cacheKey,
            variant = variant.wireName,
            fileId = blobId
        )

        val encResult = try {
            crypto.encryptStreamToFile(
                input = input,
                knownPlainSize = knownPlainSize,
                destFile = destFile,
                aad = aad,
                maxPlainBytes = MAX_DISK_ENTRY_BYTES
            )
        } catch (t: Throwable) {
            runCatching { if (destFile.exists()) destFile.delete() }
            return CachePutResult.Rejected("encrypt_failed:${t.javaClass.simpleName}")
        }

        // Post-stream length check for ORIG when knownPlainSize was unknown (-1) at start.
        if (variant == CacheVariant.ORIG &&
            expectedContentLength >= 0L &&
            encResult.plainSize != expectedContentLength
        ) {
            runCatching { destFile.delete() }
            return CachePutResult.Rejected("incomplete_orig_stream_length")
        }

        val now = clockMs()
        val bucket = classifyBucket(variant, remotePath, encResult.plainSize)
        val ttlMs = resolveTtlMs(variant, remotePath, encResult.plainSize)
        val newEntry = ContentCacheEntry(
            hostId = hostId,
            remotePath = remotePath,
            cacheKey = cacheKey,
            variant = variant,
            bucket = bucket,
            blobId = blobId,
            fileName = fileName,
            plainSize = encResult.plainSize,
            encryptedSize = encResult.encryptedSize,
            etag = etag.trim(),
            remoteMtimeMs = remoteMtimeMs.coerceAtLeast(0L),
            contentType = contentType.trim(),
            createdAtMs = now,
            verifiedAtMs = now,
            lastAccessAtMs = now,
            ttlMs = ttlMs,
            keyEpoch = encResult.keyEpoch
        )

        // 4-Way Atomic Commit Gate under cacheLock.
        var oldFileToDelete: File? = null
        val rejection = synchronized(cacheLock) {
            val gateFail = verifyFourWayCommitGateLocked(
                guard = guard,
                writtenKeyEpoch = encResult.keyEpoch,
                requireDiskAllowed = true
            )
            if (gateFail != null) {
                gateFail
            } else {
                loadAllKnownHostDirsLocked()
                ensureHostLoadedLocked(hostId)
                val mapKey = entryMapKey(hostId, cacheKey, variant)
                val prev = diskIndex[mapKey]
                if (prev != null && prev.fileName != fileName) {
                    oldFileToDelete = File(hostDir(hostId), prev.fileName)
                }
                diskIndex[mapKey] = newEntry
                // Also remove any stale RAM copy for this key so disk version is authoritative.
                removeRamEntryLocked(mapKey)
                val dirtyHosts = evictExpiredAndOverBudgetLocked(now)
                for (dirtyHostId in (dirtyHosts + hostId)) {
                    persistHostIndexLocked(dirtyHostId)
                }
                // Check if our brand-new entry was immediately evicted because budget < single blob.
                if (diskIndex[mapKey]?.blobId != blobId) {
                    "evicted_immediately_over_budget"
                } else {
                    null
                }
            }
        }

        if (rejection != null) {
            runCatching { if (destFile.exists()) destFile.delete() }
            return CachePutResult.Rejected(rejection)
        }
        oldFileToDelete?.let { runCatching { if (it.exists()) it.delete() } }
        return CachePutResult.Stored(newEntry, CacheHitSource.DISK)
    }

    /**
     * Marks an existing cache entry fresh after a background `304 Not Modified` validation.
     */
    fun markVerifiedNotModified(
        hostTag: HostTag,
        remotePath: String,
        variant: CacheVariant = CacheVariant.ORIG,
        newRemoteMtimeMs: Long = -1L,
        newEtag: String? = null
    ): Boolean {
        val hostId = hostTag.hostId
        if (hostId.isBlank() || remotePath.isBlank()) return false
        val cacheKey = hashRemotePath(remotePath)
        val mapKey = entryMapKey(hostId, cacheKey, variant)
        val now = clockMs()

        synchronized(cacheLock) {
            if (currentHostEpochProvider() != hostTag.epoch) return false

            ramCache[mapKey]?.let { ram ->
                val updated = ram.meta.copy(
                    verifiedAtMs = now,
                    lastAccessAtMs = now,
                    remoteMtimeMs = if (newRemoteMtimeMs > 0L) newRemoteMtimeMs else ram.meta.remoteMtimeMs,
                    etag = if (!newEtag.isNullOrBlank()) newEtag.trim() else ram.meta.etag
                )
                ramCache[mapKey] = ram.copy(meta = updated)
                return true
            }

            if (!privacyConfig.isDiskAllowed(hostId)) return false
            ensureHostLoadedLocked(hostId)
            val entry = diskIndex[mapKey] ?: return false
            if (entry.keyEpoch != crypto.currentKeyEpoch) {
                removeDiskEntryLocked(mapKey, persistIndex = true)
                return false
            }
            val updated = entry.copy(
                verifiedAtMs = now,
                lastAccessAtMs = now,
                remoteMtimeMs = if (newRemoteMtimeMs > 0L) newRemoteMtimeMs else entry.remoteMtimeMs,
                etag = if (!newEtag.isNullOrBlank()) newEtag.trim() else entry.etag
            )
            diskIndex[mapKey] = updated
            persistHostIndexLocked(hostId)
            return true
        }
    }

    /**
     * Immediately erases all variants (`ORIG`, `THUMB_144`, `THUMB_360`, `THUMB_480`) for
     * `(hostTag.hostId, remotePath)` from both disk and RAM — used on HTTP `403`/`404` or
     * sensitive-path / `X-iFlyTerm-No-Cache` detection.
     */
    fun evictAllVariants(hostTag: HostTag, remotePath: String): Int {
        return evictAllVariantsForHost(hostTag.hostId, remotePath)
    }

    fun evictAllVariantsForHost(hostId: String, remotePath: String): Int {
        if (hostId.isBlank() || remotePath.isBlank()) return 0
        val cacheKey = hashRemotePath(remotePath)
        var removed = 0
        synchronized(cacheLock) {
            ensureHostLoadedLocked(hostId)
            var diskDirty = false
            for (v in CacheVariant.values()) {
                val mapKey = entryMapKey(hostId, cacheKey, v)
                if (removeRamEntryLocked(mapKey)) {
                    removed++
                }
                if (removeDiskEntryLocked(mapKey, persistIndex = false)) {
                    removed++
                    diskDirty = true
                }
            }
            if (diskDirty) {
                persistHostIndexLocked(hostId)
            }
        }
        return removed
    }

    /**
     * Alias for HTTP 403/404 SWR revocation: immediately shreds all cached variants for the file.
     */
    fun evictOnGoneOrForbidden(hostTag: HostTag, remotePath: String): Int {
        return evictAllVariants(hostTag, remotePath)
    }

    /**
     * Single-Flight deduplication scoped by `(hostId, hostGen, keyEpoch, cacheKey, variant)`.
     *
     * Concurrent callers requesting the exact same file variant share a single in-flight execution.
     * Cancellation is isolated per waiter: cancelling one caller does NOT cancel the shared flight
     * while other callers are still awaiting it; only when the last waiter cancels is the
     * underlying coroutine cancelled.
     */
    suspend fun <T> singleFlight(
        hostTag: HostTag,
        remotePath: String,
        variant: CacheVariant = CacheVariant.ORIG,
        block: suspend () -> T
    ): T {
        val sfKey = SingleFlightKey(
            hostId = hostTag.hostId,
            hostGen = currentHostGen(hostTag.hostId),
            keyEpoch = crypto.currentKeyEpoch,
            cacheKey = hashRemotePath(remotePath),
            variant = variant
        )

        val holder: FlightHolder<T>
        val isLeader: Boolean
        synchronized(singleFlightLock) {
            @Suppress("UNCHECKED_CAST")
            val existing = activeFlights[sfKey] as? FlightHolder<T>
            if (existing != null && !existing.cancelled) {
                holder = existing
                holder.waiters.incrementAndGet()
                isLeader = false
            } else {
                holder = FlightHolder(CompletableDeferred())
                holder.waiters.incrementAndGet()
                activeFlights[sfKey] = holder
                isLeader = true
            }
        }

        if (isLeader) {
            val launchedJob = flightScope.launch {
                try {
                    val value = block()
                    holder.deferred.complete(value)
                } catch (ce: CancellationException) {
                    holder.deferred.cancel(ce)
                } catch (t: Throwable) {
                    holder.deferred.completeExceptionally(t)
                } finally {
                    synchronized(singleFlightLock) {
                        if (activeFlights[sfKey] === holder) {
                            activeFlights.remove(sfKey)
                        }
                    }
                }
            }
            val alreadyCancelled = synchronized(singleFlightLock) {
                holder.job = launchedJob
                holder.cancelled
            }
            if (alreadyCancelled) {
                launchedJob.cancel()
            }
        }

        return try {
            holder.deferred.await()
        } catch (ce: CancellationException) {
            var shouldCancel = false
            var jobToCancel: Job? = null
            synchronized(singleFlightLock) {
                if (holder.waiters.decrementAndGet() <= 0) {
                    shouldCancel = true
                    holder.cancelled = true
                    if (activeFlights[sfKey] === holder) {
                        activeFlights.remove(sfKey)
                    }
                    jobToCancel = holder.job
                }
            }
            if (shouldCancel) {
                jobToCancel?.cancel(ce)
                holder.deferred.cancel(ce)
            }
            throw ce
        }
    }

    internal fun activeFlightWaitersTotal(): Int {
        synchronized(singleFlightLock) {
            var sum = 0
            for (h in activeFlights.values) {
                sum += h.waiters.get().coerceAtLeast(0)
            }
            return sum
        }
    }

    /**
     * Invalidates all cached blobs & RAM entries for [hostId] and bumps `hostGen[hostId]` so any
     * in-flight network writes fail the 4-way commit gate.
     */
    fun invalidateHost(hostId: String) {
        if (hostId.isBlank()) return
        hostGenerations.computeIfAbsent(hostId) { AtomicLong(1L) }.incrementAndGet()
        synchronized(cacheLock) {
            val ramKeys = ramCache.keys.filter { it.startsWith("$hostId|") }
            for (k in ramKeys) {
                removeRamEntryLocked(k)
            }
            val diskKeys = diskIndex.keys.filter { it.startsWith("$hostId|") }
            for (k in diskKeys) {
                diskIndex.remove(k)
            }
            loadedHostDirs.remove(sanitizeHostDirName(hostId))
            CachePrivacyConfig.deleteRecursively(hostDir(hostId))
        }
    }

    /**
     * Deletes all encrypted disk blobs while keeping RAM entries (used when switching to `MEMORY_ONLY`).
     */
    fun wipeDiskOnly() {
        bumpAllHostGenerations()
        synchronized(cacheLock) {
            diskIndex.clear()
            loadedHostDirs.clear()
            CachePrivacyConfig.deleteDirectoryContents(rootDir)
        }
    }

    /**
     * Clears both disk and RAM caches without rotating KEK (called by [CachePrivacyConfig.orchestrateCryptoShredAll]).
     */
    fun wipeAllDiskAndMemory() {
        bumpAllHostGenerations()
        synchronized(cacheLock) {
            diskIndex.clear()
            loadedHostDirs.clear()
            ramCache.clear()
            ramTotalBytes = 0L
            CachePrivacyConfig.deleteDirectoryContents(rootDir)
        }
    }

    /**
     * Performs full Crypto-Shredding: rotates KEK + bumps `keyEpoch` + bumps all `hostGen` +
     * wipes all disk and RAM entries.
     */
    fun wipeAllCryptoShred(reason: String = "content_cache_wipe"): Int {
        val newEpoch = crypto.cryptoShredRotateKey(reason)
        wipeAllDiskAndMemory()
        return newEpoch
    }

    /**
     * Re-evaluates TTL and dual-bucket budgets immediately (e.g., after the user lowers the disk
     * quota tier in settings).
     */
    fun trimToBudget() {
        val now = clockMs()
        synchronized(cacheLock) {
            loadAllKnownHostDirsLocked()
            val affectedHosts = evictExpiredAndOverBudgetLocked(now)
            for (h in affectedHosts) {
                persistHostIndexLocked(h)
            }
        }
    }

    /**
     * Returns current disk & RAM usage statistics split across `HOT_PREVIEW` and `LARGE_MEDIA` buckets.
     */
    fun stats(): LocalContentCacheStats {
        synchronized(cacheLock) {
            loadAllKnownHostDirsLocked()
            var hotPreviewBytes = 0L
            var largeMediaBytes = 0L
            for (entry in diskIndex.values) {
                when (entry.bucket) {
                    CacheBucket.HOT_PREVIEW -> hotPreviewBytes += entry.encryptedSize
                    CacheBucket.LARGE_MEDIA -> largeMediaBytes += entry.encryptedSize
                }
            }
            return LocalContentCacheStats(
                hotPreviewDiskBytes = hotPreviewBytes,
                largeMediaDiskBytes = largeMediaBytes,
                diskEntryCount = diskIndex.size,
                ramBytes = ramTotalBytes,
                ramEntryCount = ramCache.size
            )
        }
    }

    /**
     * Sweeps ephemeral decrypt staging files (`preview_ephemeral/`, `preview_tmp/`) and legacy
     * plaintext `inline_audio/` directories under [appCacheDir]. Optionally sweeps `shared/` when
     * [includeSharedExports] is true (e.g., on full user wipe).
     */
    fun sweepLegacyAndEphemeral(appCacheDir: File, includeSharedExports: Boolean = false) {
        CachePrivacyConfig.deleteRecursively(File(appCacheDir, DIR_PREVIEW_EPHEMERAL))
        CachePrivacyConfig.deleteRecursively(File(appCacheDir, DIR_PREVIEW_TMP))
        CachePrivacyConfig.deleteRecursively(File(appCacheDir, DIR_LEGACY_INLINE_AUDIO))
        if (includeSharedExports) {
            CachePrivacyConfig.deleteRecursively(File(appCacheDir, DIR_SHARED_TMP))
        }
    }

    /**
     * Creates a `0600` ephemeral temp file inside `appCacheDir/preview_ephemeral/` for components
     * requiring a `ParcelFileDescriptor` or file path (e.g., `PdfRenderer` / `VideoView`), outside
     * `FileProvider` `file_paths.xml`. Caller must delete in `onDestroy()`.
     */
    fun createEphemeralTempFile(appCacheDir: File, suffix: String = ".tmp"): File {
        val dir = File(appCacheDir, DIR_PREVIEW_EPHEMERAL)
        if (!dir.exists()) dir.mkdirs()
        ChunkedCacheCrypto.chmodBestEffort(dir, 0b111_000_000, isDir = true)
        val cleanSuffix = suffix.ifBlank { ".tmp" }.let { if (it.startsWith(".")) it else ".$it" }
        val file = File(dir, "eph_${nextBlobId()}$cleanSuffix")
        ChunkedCacheCrypto.createPrivateFile(file)
        return file
    }

    private fun putRamOnly(
        hostTag: HostTag,
        remotePath: String,
        cacheKey: String,
        input: InputStream,
        knownPlainSize: Long,
        expectedContentLength: Long,
        variant: CacheVariant,
        etag: String,
        remoteMtimeMs: Long,
        contentType: String,
        guard: CacheWriteGuard
    ): CachePutResult {
        if (ramLimitBytes <= 0L) {
            return CachePutResult.Rejected("zero_ram_budget")
        }
        val maxRead = minOf(ramLimitBytes, MAX_DISK_ENTRY_BYTES)
        if (knownPlainSize > maxRead) {
            return CachePutResult.Rejected("exceeds_ram_budget")
        }
        val bytes = try {
            readBoundedBytes(input, maxRead)
        } catch (t: Throwable) {
            return CachePutResult.Rejected("ram_read_failed:${t.javaClass.simpleName}")
        } ?: return CachePutResult.Rejected("exceeds_ram_budget")

        if (variant == CacheVariant.ORIG &&
            expectedContentLength >= 0L &&
            bytes.size.toLong() != expectedContentLength
        ) {
            return CachePutResult.Rejected("incomplete_orig_stream_length")
        }

        val now = clockMs()
        val entry = ContentCacheEntry(
            hostId = hostTag.hostId,
            remotePath = remotePath,
            cacheKey = cacheKey,
            variant = variant,
            bucket = classifyBucket(variant, remotePath, bytes.size.toLong()),
            blobId = nextBlobId(),
            fileName = "",
            plainSize = bytes.size.toLong(),
            encryptedSize = bytes.size.toLong(),
            etag = etag.trim(),
            remoteMtimeMs = remoteMtimeMs.coerceAtLeast(0L),
            contentType = contentType.trim(),
            createdAtMs = now,
            verifiedAtMs = now,
            lastAccessAtMs = now,
            ttlMs = resolveTtlMs(variant, remotePath, bytes.size.toLong()),
            keyEpoch = guard.keyEpoch
        )

        synchronized(cacheLock) {
            val gateFail = verifyFourWayCommitGateLocked(
                guard = guard,
                writtenKeyEpoch = guard.keyEpoch,
                requireDiskAllowed = false
            )
            if (gateFail != null) {
                return CachePutResult.Rejected(gateFail)
            }
            val mapKey = entryMapKey(hostTag.hostId, cacheKey, variant)
            removeRamEntryLocked(mapKey)
            ramCache[mapKey] = RamEntry(entry, bytes)
            ramTotalBytes += bytes.size
            evictRamOverBudgetLocked(now)
            if (!ramCache.containsKey(mapKey)) {
                return CachePutResult.Rejected("evicted_immediately_over_ram_budget")
            }
        }
        return CachePutResult.Stored(entry, CacheHitSource.RAM)
    }

    private fun verifyFourWayCommitGateLocked(
        guard: CacheWriteGuard,
        writtenKeyEpoch: Int,
        requireDiskAllowed: Boolean
    ): String? {
        val hostId = guard.hostTag.hostId
        if (crypto.currentKeyEpoch != guard.keyEpoch || writtenKeyEpoch != crypto.currentKeyEpoch) {
            return "gate_key_epoch_mismatch"
        }
        if (currentHostGen(hostId) != guard.hostGen) {
            return "gate_host_gen_mismatch"
        }
        if (requireDiskAllowed) {
            if (!privacyConfig.isDiskAllowed(hostId)) {
                return "gate_disk_not_allowed"
            }
        } else {
            if (!privacyConfig.isMemoryAllowed(hostId)) {
                return "gate_memory_not_allowed"
            }
        }
        if (currentHostEpochProvider() != guard.hostTag.epoch) {
            return "gate_host_tag_epoch_mismatch"
        }
        return null
    }

    private fun evaluateFreshness(
        entry: ContentCacheEntry,
        nowMs: Long,
        category: ContentCategory,
        knownSizeBytes: Long,
        knownMtimeMs: Long
    ): Boolean {
        if (knownSizeBytes > 0L && knownMtimeMs > 0L) {
            return entry.plainSize == knownSizeBytes && entry.remoteMtimeMs == knownMtimeMs
        }
        if (knownMtimeMs > 0L && entry.remoteMtimeMs > 0L && entry.remoteMtimeMs != knownMtimeMs) {
            return false
        }
        if (knownSizeBytes > 0L && entry.plainSize != knownSizeBytes) {
            return false
        }
        val age = (nowMs - entry.verifiedAtMs).coerceAtLeast(0L)
        return age <= category.freshnessWindowMs
    }

    private fun isExpired(entry: ContentCacheEntry, nowMs: Long): Boolean {
        val age = nowMs - entry.createdAtMs
        return age < 0L || age > entry.ttlMs
    }

    private fun evictExpiredAndOverBudgetLocked(nowMs: Long): Set<String> {
        val dirtyHosts = HashSet<String>()

        // 1. Purge expired or stale-keyEpoch entries first.
        val curEpoch = crypto.currentKeyEpoch
        val expiredKeys = diskIndex.entries
            .filter { (_, e) -> e.keyEpoch != curEpoch || isExpired(e, nowMs) }
            .map { it.key }
        for (k in expiredKeys) {
            diskIndex[k]?.let { dirtyHosts.add(it.hostId) }
            removeDiskEntryLocked(k, persistIndex = false)
        }

        // 2. Enforce per-bucket budgets via LRU order (LinkedHashMap accessOrder = true).
        val (hotPreviewBudget, largeMediaBudget) = privacyConfig.computeBucketBudgets()
        evictBucketOverBudgetLocked(CacheBucket.HOT_PREVIEW, hotPreviewBudget, dirtyHosts)
        evictBucketOverBudgetLocked(CacheBucket.LARGE_MEDIA, largeMediaBudget, dirtyHosts)
        return dirtyHosts
    }

    private fun evictBucketOverBudgetLocked(
        bucket: CacheBucket,
        budgetBytes: Long,
        dirtyHosts: MutableSet<String>
    ) {
        var bucketSum = 0L
        for (e in diskIndex.values) {
            if (e.bucket == bucket) bucketSum += e.encryptedSize
        }
        if (bucketSum <= budgetBytes) return

        val it = diskIndex.entries.iterator()
        while (it.hasNext() && bucketSum > budgetBytes) {
            val (_, entry) = it.next()
            if (entry.bucket != bucket) continue
            bucketSum -= entry.encryptedSize
            dirtyHosts.add(entry.hostId)
            val file = File(hostDir(entry.hostId), entry.fileName)
            runCatching { if (file.exists()) file.delete() }
            it.remove()
        }
    }

    private fun evictRamOverBudgetLocked(nowMs: Long) {
        val expired = ramCache.entries
            .filter { (_, r) -> isExpired(r.meta, nowMs) }
            .map { it.key }
        for (k in expired) {
            removeRamEntryLocked(k)
        }
        val it = ramCache.entries.iterator()
        while (it.hasNext() && ramTotalBytes > ramLimitBytes) {
            val (_, r) = it.next()
            ramTotalBytes = (ramTotalBytes - r.bytes.size).coerceAtLeast(0L)
            it.remove()
        }
    }

    private fun removeRamEntryLocked(mapKey: String): Boolean {
        val prev = ramCache.remove(mapKey) ?: return false
        ramTotalBytes = (ramTotalBytes - prev.bytes.size).coerceAtLeast(0L)
        return true
    }

    private fun removeDiskEntryLocked(mapKey: String, persistIndex: Boolean): Boolean {
        val prev = diskIndex.remove(mapKey) ?: return false
        val file = File(hostDir(prev.hostId), prev.fileName)
        runCatching { if (file.exists()) file.delete() }
        if (persistIndex) {
            persistHostIndexLocked(prev.hostId)
        }
        return true
    }

    private fun purgeCorruptDiskEntry(entry: ContentCacheEntry) {
        synchronized(cacheLock) {
            val mapKey = entryMapKey(entry.hostId, entry.cacheKey, entry.variant)
            val current = diskIndex[mapKey]
            if (current != null && current.blobId == entry.blobId) {
                removeDiskEntryLocked(mapKey, persistIndex = true)
            } else {
                val f = File(hostDir(entry.hostId), entry.fileName)
                runCatching { if (f.exists()) f.delete() }
            }
        }
    }

    private fun loadAllKnownHostDirsLocked() {
        val dirs = rootDir.listFiles() ?: return
        for (d in dirs) {
            if (!d.isDirectory) continue
            val dirName = d.name
            if (dirName.isBlank() || dirName.startsWith(".")) continue
            // Try loading by hostDir name (safe sanitized hostId).
            ensureHostLoadedByDirLocked(d)
        }
    }

    private fun ensureHostLoadedLocked(hostId: String) {
        val dirName = sanitizeHostDirName(hostId)
        if (dirName in loadedHostDirs) return
        val dir = File(rootDir, dirName)
        loadedHostDirs.add(dirName)
        if (!dir.exists() || !dir.isDirectory) return
        loadHostIndexFromDirLocked(dirName, dir)
    }

    private fun ensureHostLoadedByDirLocked(dir: File) {
        val dirName = dir.name
        if (dirName in loadedHostDirs) return
        loadedHostDirs.add(dirName)
        loadHostIndexFromDirLocked(dirName, dir)
    }

    private fun loadHostIndexFromDirLocked(dirName: String, dir: File) {
        val indexFile = File(dir, INDEX_FILE_NAME)
        val curEpoch = crypto.currentKeyEpoch
        if (!indexFile.exists()) {
            // Sweep any orphan .enc/.tmp files when index.enc is absent.
            CachePrivacyConfig.deleteDirectoryContents(dir)
            return
        }
        val indexAad = indexAadForDir(dirName)
        val decodedEntries = try {
            val plain = crypto.decryptFileToBytes(indexFile, indexAad, expectedKeyEpoch = curEpoch)
            decodeIndexBytes(plain, expectedDirName = dirName)
        } catch (_: Throwable) {
            // Fail-Closed self-healing: purge corrupted/old-epoch index and all orphan blobs.
            CachePrivacyConfig.deleteDirectoryContents(dir)
            return
        }

        val referencedFiles = HashSet<String>(decodedEntries.size + 1)
        referencedFiles.add(INDEX_FILE_NAME)
        val now = clockMs()
        var droppedAny = false
        var recoveredHostId: String? = null

        for (entry in decodedEntries) {
            recoveredHostId = entry.hostId
            if (entry.keyEpoch != curEpoch ||
                isExpired(entry, now) ||
                CacheSensitivityGuard.isSensitivePath(entry.remotePath)
            ) {
                droppedAny = true
                continue
            }
            val blob = File(dir, entry.fileName)
            if (!blob.exists() || !blob.isFile) {
                droppedAny = true
                continue
            }
            val mapKey = entryMapKey(entry.hostId, entry.cacheKey, entry.variant)
            diskIndex[mapKey] = entry
            referencedFiles.add(entry.fileName)
        }

        // Sweep orphan .enc / .tmp files not referenced by the verified index.
        dir.listFiles()?.forEach { f ->
            if (f.name !in referencedFiles) {
                CachePrivacyConfig.deleteRecursively(f)
            }
        }
        if (droppedAny && recoveredHostId != null) {
            persistHostIndexLocked(recoveredHostId)
        }
    }

    private fun persistHostIndexLocked(hostId: String) {
        val dir = hostDir(hostId)
        val hostEntries = diskIndex.values.filter { it.hostId == hostId }
        val indexFile = File(dir, INDEX_FILE_NAME)
        if (hostEntries.isEmpty()) {
            runCatching { if (indexFile.exists()) indexFile.delete() }
            return
        }
        if (!privacyConfig.isDiskAllowed(hostId)) {
            CachePrivacyConfig.deleteRecursively(dir)
            return
        }
        val plainBytes = encodeIndexBytes(hostEntries)
        runCatching {
            crypto.encryptStreamToFile(
                input = ByteArrayInputStream(plainBytes),
                knownPlainSize = plainBytes.size.toLong(),
                destFile = indexFile,
                aad = indexAadForDir(sanitizeHostDirName(hostId))
            )
        }
    }

    private fun encodeIndexBytes(entries: List<ContentCacheEntry>): ByteArray {
        val baos = ByteArrayOutputStream(entries.size * 160 + 16)
        val dos = DataOutputStream(baos)
        dos.writeInt(INDEX_BINARY_MAGIC)
        dos.writeInt(INDEX_BINARY_VERSION)
        dos.writeInt(entries.size)
        for (e in entries) {
            writeUtf(dos, e.hostId)
            writeUtf(dos, e.remotePath)
            writeUtf(dos, e.cacheKey)
            writeUtf(dos, e.variant.wireName)
            writeUtf(dos, e.bucket.wireName)
            writeUtf(dos, e.blobId)
            writeUtf(dos, e.fileName)
            dos.writeLong(e.plainSize)
            dos.writeLong(e.encryptedSize)
            writeUtf(dos, e.etag)
            dos.writeLong(e.remoteMtimeMs)
            writeUtf(dos, e.contentType)
            dos.writeLong(e.createdAtMs)
            dos.writeLong(e.verifiedAtMs)
            dos.writeLong(e.lastAccessAtMs)
            dos.writeLong(e.ttlMs)
            dos.writeInt(e.keyEpoch)
        }
        dos.flush()
        return baos.toByteArray()
    }

    private fun decodeIndexBytes(bytes: ByteArray, expectedDirName: String): List<ContentCacheEntry> {
        val dis = DataInputStream(ByteArrayInputStream(bytes))
        val magic = dis.readInt()
        if (magic != INDEX_BINARY_MAGIC) throw IOException("Invalid content index magic")
        val ver = dis.readInt()
        if (ver != INDEX_BINARY_VERSION_V1 && ver != INDEX_BINARY_VERSION) {
            throw IOException("Unsupported content index version: $ver")
        }
        val count = dis.readInt()
        if (count < 0 || count > 50_000) throw IOException("Invalid content index entry count: $count")
        val result = ArrayList<ContentCacheEntry>(count)
        for (i in 0 until count) {
            val hostId = readUtf(dis)
            val remotePath = readUtf(dis)
            val cacheKey = readUtf(dis)
            val variantWire = readUtf(dis)
            val bucket = if (ver == INDEX_BINARY_VERSION_V1) {
                val bucketOrd = dis.readByte().toInt() and 0xFF
                when (bucketOrd) {
                    0, 1 -> CacheBucket.HOT_PREVIEW
                    else -> throw IOException("Unknown legacy cache bucket ordinal: $bucketOrd")
                }
            } else {
                val bucketWire = readUtf(dis)
                CacheBucket.fromWireName(bucketWire)
                    ?: throw IOException("Unknown cache bucket: $bucketWire")
            }
            val blobId = readUtf(dis)
            val fileName = readUtf(dis)
            val plainSize = dis.readLong()
            val encryptedSize = dis.readLong()
            val etag = readUtf(dis)
            val remoteMtimeMs = dis.readLong()
            val contentType = readUtf(dis)
            val createdAtMs = dis.readLong()
            val verifiedAtMs = dis.readLong()
            val lastAccessAtMs = dis.readLong()
            val ttlMs = dis.readLong()
            val keyEpoch = dis.readInt()

            val variant = CacheVariant.fromWireName(variantWire)
                ?: throw IOException("Unknown cache variant: $variantWire")
            if (sanitizeHostDirName(hostId) != expectedDirName) {
                throw IOException("Index hostId dir mismatch: $hostId vs $expectedDirName")
            }
            if (fileName.contains('/') || fileName.contains('\\') || fileName.contains("..")) {
                throw IOException("Suspicious blob filename in index: $fileName")
            }
            result.add(
                ContentCacheEntry(
                    hostId = hostId,
                    remotePath = remotePath,
                    cacheKey = cacheKey,
                    variant = variant,
                    bucket = bucket,
                    blobId = blobId,
                    fileName = fileName,
                    plainSize = plainSize,
                    encryptedSize = encryptedSize,
                    etag = etag,
                    remoteMtimeMs = remoteMtimeMs,
                    contentType = contentType,
                    createdAtMs = createdAtMs,
                    verifiedAtMs = verifiedAtMs,
                    lastAccessAtMs = lastAccessAtMs,
                    ttlMs = ttlMs,
                    keyEpoch = keyEpoch
                )
            )
        }
        return result
    }

    private fun buildEntryAad(entry: ContentCacheEntry): CacheCryptoAad {
        return CacheCryptoAad(
            hostId = entry.hostId,
            cacheKey = entry.cacheKey,
            variant = entry.variant.wireName,
            fileId = entry.blobId
        )
    }

    private fun indexAadForDir(dirName: String): CacheCryptoAad {
        return CacheCryptoAad(
            hostId = dirName,
            cacheKey = "__content_index__",
            variant = "index",
            fileId = "index_v1"
        )
    }

    private fun bumpAllHostGenerations() {
        for (gen in hostGenerations.values) {
            gen.incrementAndGet()
        }
    }

    private fun hostDir(hostId: String): File {
        return File(rootDir, sanitizeHostDirName(hostId))
    }

    private fun nextBlobId(): String {
        val seq = blobSeq.incrementAndGet()
        val rand = ByteArray(4).also { rng.nextBytes(it) }
        return "${seq}_${toHex(rand)}"
    }

    companion object {
        const val INDEX_FILE_NAME = "index.enc"
        const val DIR_PREVIEW_EPHEMERAL = "preview_ephemeral"
        const val DIR_PREVIEW_TMP = "preview_tmp"
        const val DIR_LEGACY_INLINE_AUDIO = "inline_audio"
        const val DIR_SHARED_TMP = "shared"

        const val MAX_DISK_ENTRY_BYTES: Long = 50L * 1024L * 1024L
        const val LARGE_MEDIA_THRESHOLD_BYTES: Long = 15L * 1024L * 1024L
        const val HOT_PREVIEW_TTL_MS: Long = 7L * 24L * 3600L * 1000L
        const val LARGE_MEDIA_TTL_MS: Long = 3L * 24L * 3600L * 1000L

        private const val INDEX_BINARY_MAGIC = 0x49464349 // "IFCI"
        private const val INDEX_BINARY_VERSION_V1 = 1
        private const val INDEX_BINARY_VERSION = 2

        /**
         * Classifies a cache entry into the two independent LRU+TTL buckets (Spec v3.0 §4.2.5):
         * - All thumbnails (`variant != ORIG`) -> [CacheBucket.HOT_PREVIEW]
         * - Original `.pdf` (case-insensitive) or original payload >= 15 MiB -> [CacheBucket.LARGE_MEDIA]
         * - All other originals (images, code, docs, small audio/media) -> [CacheBucket.HOT_PREVIEW]
         */
        fun classifyBucket(variant: CacheVariant, remotePath: String, plainSize: Long): CacheBucket {
            if (variant != CacheVariant.ORIG) {
                return CacheBucket.HOT_PREVIEW
            }
            val lower = remotePath.trim().lowercase(Locale.US)
            return if (lower.endsWith(".pdf") || plainSize >= LARGE_MEDIA_THRESHOLD_BYTES) {
                CacheBucket.LARGE_MEDIA
            } else {
                CacheBucket.HOT_PREVIEW
            }
        }

        fun resolveTtlMs(variant: CacheVariant, remotePath: String, plainSize: Long): Long {
            return when (classifyBucket(variant, remotePath, plainSize)) {
                CacheBucket.HOT_PREVIEW -> HOT_PREVIEW_TTL_MS
                CacheBucket.LARGE_MEDIA -> LARGE_MEDIA_TTL_MS
            }
        }

        fun hashRemotePath(remotePath: String): String {
            val normalized = remotePath.trim()
            val digest = MessageDigest.getInstance("SHA-256").digest(normalized.toByteArray(Charsets.UTF_8))
            return toHex(digest.copyOf(16))
        }

        internal fun entryMapKey(hostId: String, cacheKey: String, variant: CacheVariant): String {
            return "$hostId|$cacheKey|${variant.wireName}"
        }

        internal fun sanitizeHostDirName(hostId: String): String {
            val clean = hostId.trim().replace(Regex("[^A-Za-z0-9_.-]"), "_")
            if (clean.isEmpty() || clean == "." || clean == "..") {
                return "h_${hashRemotePath(hostId)}"
            }
            return clean
        }

        private fun writeUtf(dos: DataOutputStream, value: String) {
            val bytes = value.toByteArray(Charsets.UTF_8)
            dos.writeInt(bytes.size)
            dos.write(bytes)
        }

        private fun readUtf(dis: DataInputStream): String {
            val len = dis.readInt()
            if (len < 0 || len > 1024 * 1024) throw IOException("Invalid UTF field length: $len")
            val buf = ByteArray(len)
            dis.readFully(buf)
            return String(buf, Charsets.UTF_8)
        }

        private fun readBoundedBytes(input: InputStream, maxBytes: Long): ByteArray? {
            val out = ByteArrayOutputStream(4096)
            val buf = ByteArray(8192)
            var total = 0L
            while (true) {
                val n = input.read(buf)
                if (n < 0) break
                total += n
                if (total > maxBytes) return null
                out.write(buf, 0, n)
            }
            return out.toByteArray()
        }

        private fun toHex(bytes: ByteArray): String {
            val chars = CharArray(bytes.size * 2)
            val hex = "0123456789abcdef"
            for (i in bytes.indices) {
                val v = bytes[i].toInt() and 0xFF
                chars[i * 2] = hex[v ushr 4]
                chars[i * 2 + 1] = hex[v and 0x0F]
            }
            return String(chars)
        }
    }
}
