package io.qzz.ifly.agychat.cache

import io.qzz.ifly.agychat.HostTag
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.File
import java.io.IOException
import java.security.SecureRandom
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicLong

/**
 * Structured snapshot namespaces persisted under `noBackupFilesDir/struct_cache/<hostId>/`.
 *
 * HARD RED-LINE: `GET /api/agy/conversations` (conversation list) is strictly excluded and has
 * NO namespace here; any attempt to store/read keys referencing `conversations` or security
 * endpoints is rejected unconditionally.
 */
enum class SnapshotNamespace(
    val wireName: String,
    val maxEntriesPerHost: Int,
    val maxBytesPerHost: Long,
    val ttlMs: Long
) {
    /** Session files first page ONLY (`offset == 0 && q.isBlank()`). */
    SESSION_FILES(
        wireName = "session_files",
        maxEntriesPerHost = 32,
        maxBytesPerHost = 5L * 1024L * 1024L,
        ttlMs = 7L * 24L * 3600L * 1000L
    ),

    /** Recent 12 conversations tail window (<= 40 items). */
    CHAT_TAIL(
        wireName = "chat_tail",
        maxEntriesPerHost = 12,
        maxBytesPerHost = 15L * 1024L * 1024L,
        ttlMs = 7L * 24L * 3600L * 1000L
    ),

    /** Immutable historical pages keyed by `(conversationId, before_seq)`. */
    CHAT_HISTORY_PAGE(
        wireName = "chat_history",
        maxEntriesPerHost = 48,
        maxBytesPerHost = 15L * 1024L * 1024L,
        ttlMs = 7L * 24L * 3600L * 1000L
    ),

    /** Finished roundtable details ONLY (`DONE` / `STOPPED`). */
    ROUNDTABLE_FINISHED(
        wireName = "roundtable_finished",
        maxEntriesPerHost = 16,
        maxBytesPerHost = 5L * 1024L * 1024L,
        ttlMs = 7L * 24L * 3600L * 1000L
    );

    companion object {
        fun fromWireName(raw: String): SnapshotNamespace? = values().firstOrNull { it.wireName == raw }
    }
}

data class SnapshotWriteGuard(
    val hostTag: HostTag,
    val keyEpoch: Int,
    val hostGen: Long
)

data class EncryptedSnapshotRecord(
    val hostId: String,
    val namespace: SnapshotNamespace,
    val key: String,
    val keyHash: String,
    val blobId: String,
    val fileName: String,
    val plainSize: Long,
    val encryptedSize: Long,
    val savedAtMs: Long,
    val lastAccessAtMs: Long,
    val ttlMs: Long,
    val keyEpoch: Int,
    val schemaVersion: Int
)

data class SnapshotReadResult(
    val payloadBytes: ByteArray,
    val savedAtMs: Long,
    val schemaVersion: Int,
    val source: CacheHitSource
) {
    val payloadUtf8: String
        get() = String(payloadBytes, Charsets.UTF_8)

    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is SnapshotReadResult) return false
        return savedAtMs == other.savedAtMs &&
            schemaVersion == other.schemaVersion &&
            source == other.source &&
            payloadBytes.contentEquals(other.payloadBytes)
    }

    override fun hashCode(): Int {
        var result = payloadBytes.contentHashCode()
        result = 31 * result + savedAtMs.hashCode()
        result = 31 * result + schemaVersion
        result = 31 * result + source.hashCode()
        return result
    }
}

data class EncryptedSnapshotCacheStats(
    val diskBytes: Long,
    val diskEntryCount: Int,
    val ramBytes: Long,
    val ramEntryCount: Int
)

/**
 * Encrypted structured snapshot cache for:
 * - Session files page 0 (`offset == 0 && q.isBlank()`)
 * - Chat tail window & immutable `before_seq` history pages
 * - Finished roundtables (`DONE` / `STOPPED`)
 *
 * Enforces the exact same privacy controls, 4-way atomic commit gate (`keyEpoch`, `hostGen`,
 * `isDiskAllowed`, `hostTag.epoch`), encrypted `index.enc`, sensitive-path protection, and hard
 * prohibition against caching `GET /api/agy/conversations`.
 */
class EncryptedSnapshotCache(
    private val rootDir: File,
    private val crypto: ChunkedCacheCrypto,
    private val privacyConfig: CachePrivacyConfig,
    private val currentHostEpochProvider: () -> Long,
    private val clockMs: () -> Long = System::currentTimeMillis,
    private val ramLimitBytes: Long = 8L * 1024L * 1024L
) {
    private val lock = Any()
    private val blobSeq = AtomicLong(1L)
    private val rng = SecureRandom()

    private val hostGenerations = ConcurrentHashMap<String, AtomicLong>()
    private val loadedHostDirs = HashSet<String>()
    private val diskIndex = LinkedHashMap<String, EncryptedSnapshotRecord>(64, 0.75f, true)
    private val ramCache = LinkedHashMap<String, RamSnapshot>(32, 0.75f, true)
    private var ramTotalBytes: Long = 0L

    private data class RamSnapshot(
        val meta: EncryptedSnapshotRecord,
        val bytes: ByteArray
    )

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

    fun captureWriteGuard(hostTag: HostTag): SnapshotWriteGuard {
        return SnapshotWriteGuard(
            hostTag = hostTag,
            keyEpoch = crypto.currentKeyEpoch,
            hostGen = currentHostGen(hostTag.hostId)
        )
    }

    fun putUtf8(
        hostTag: HostTag,
        namespace: SnapshotNamespace,
        key: String,
        payloadUtf8: String,
        schemaVersion: Int = 1,
        sensitivePathHint: String? = null,
        writeGuard: SnapshotWriteGuard? = null
    ): Boolean {
        return putBytes(
            hostTag = hostTag,
            namespace = namespace,
            key = key,
            payloadBytes = payloadUtf8.toByteArray(Charsets.UTF_8),
            schemaVersion = schemaVersion,
            sensitivePathHint = sensitivePathHint,
            writeGuard = writeGuard
        )
    }

    /**
     * Encrypts and stores [payloadBytes] under `(hostTag.hostId, namespace, key)`.
     * Returns `false` (and writes nothing to disk) if rejected by privacy config, forbidden key
     * guard, sensitive path check, size limit, or 4-way commit gate.
     */
    fun putBytes(
        hostTag: HostTag,
        namespace: SnapshotNamespace,
        key: String,
        payloadBytes: ByteArray,
        schemaVersion: Int = 1,
        sensitivePathHint: String? = null,
        writeGuard: SnapshotWriteGuard? = null
    ): Boolean {
        val hostId = hostTag.hostId
        val cleanKey = key.trim()
        if (hostId.isBlank() || cleanKey.isEmpty()) return false
        if (isForbiddenSnapshotKey(cleanKey)) return false
        if (!sensitivePathHint.isNullOrBlank() && CacheSensitivityGuard.isSensitivePath(sensitivePathHint)) {
            remove(hostTag, namespace, cleanKey)
            return false
        }
        if (CacheSensitivityGuard.isSensitivePath(cleanKey)) {
            remove(hostTag, namespace, cleanKey)
            return false
        }
        if (payloadBytes.size.toLong() > namespace.maxBytesPerHost) return false
        if (!privacyConfig.isMemoryAllowed(hostId)) return false

        val guard = writeGuard ?: captureWriteGuard(hostTag)
        if (guard.hostTag != hostTag) return false

        val keyHash = LocalContentCache.hashRemotePath("${namespace.wireName}:$cleanKey")
        val mapKey = entryMapKey(hostId, namespace, keyHash)
        val now = clockMs()

        // MEMORY_ONLY path: RAM only, zero disk I/O.
        if (privacyConfig.getEffectiveMode() == CachePrivacyMode.MEMORY_ONLY || !privacyConfig.isDiskAllowed(hostId)) {
            if (payloadBytes.size.toLong() > ramLimitBytes) return false
            synchronized(lock) {
                if (!verifyCommitGateLocked(guard, guard.keyEpoch, requireDiskAllowed = false)) {
                    return false
                }
                val rec = EncryptedSnapshotRecord(
                    hostId = hostId,
                    namespace = namespace,
                    key = cleanKey,
                    keyHash = keyHash,
                    blobId = nextBlobId(),
                    fileName = "",
                    plainSize = payloadBytes.size.toLong(),
                    encryptedSize = payloadBytes.size.toLong(),
                    savedAtMs = now,
                    lastAccessAtMs = now,
                    ttlMs = namespace.ttlMs,
                    keyEpoch = guard.keyEpoch,
                    schemaVersion = schemaVersion
                )
                removeRamEntryLocked(mapKey)
                ramCache[mapKey] = RamSnapshot(rec, payloadBytes.copyOf())
                ramTotalBytes += payloadBytes.size
                evictRamOverBudgetLocked(now)
                return ramCache.containsKey(mapKey)
            }
        }

        // ENCRYPTED_DISK path: ensure host index is loaded (and any pre-existing crash orphans
        // swept) BEFORE writing destFile so loadHostIndexFromDirLocked cannot delete our new blob.
        synchronized(lock) {
            ensureHostLoadedLocked(hostId)
        }

        // Immutable encrypted blob + 4-way atomic commit gate.
        val blobId = nextBlobId()
        val fileName = "${namespace.wireName}_${keyHash}_$blobId.enc"
        val destFile = File(hostDir(hostId), fileName)
        val aad = CacheCryptoAad(
            hostId = hostId,
            cacheKey = keyHash,
            variant = namespace.wireName,
            fileId = blobId
        )

        val encRes = try {
            crypto.encryptStreamToFile(
                input = ByteArrayInputStream(payloadBytes),
                knownPlainSize = payloadBytes.size.toLong(),
                destFile = destFile,
                aad = aad,
                maxPlainBytes = namespace.maxBytesPerHost
            )
        } catch (_: Throwable) {
            runCatching { if (destFile.exists()) destFile.delete() }
            return false
        }

        val rec = EncryptedSnapshotRecord(
            hostId = hostId,
            namespace = namespace,
            key = cleanKey,
            keyHash = keyHash,
            blobId = blobId,
            fileName = fileName,
            plainSize = encRes.plainSize,
            encryptedSize = encRes.encryptedSize,
            savedAtMs = now,
            lastAccessAtMs = now,
            ttlMs = namespace.ttlMs,
            keyEpoch = encRes.keyEpoch,
            schemaVersion = schemaVersion
        )

        var oldFile: File? = null
        val committed = synchronized(lock) {
            if (!verifyCommitGateLocked(guard, encRes.keyEpoch, requireDiskAllowed = true)) {
                false
            } else {
                ensureHostLoadedLocked(hostId)
                val prev = diskIndex[mapKey]
                if (prev != null && prev.fileName != fileName) {
                    oldFile = File(hostDir(hostId), prev.fileName)
                }
                diskIndex[mapKey] = rec
                removeRamEntryLocked(mapKey)
                evictNamespaceLocked(hostId, namespace, now)
                persistHostIndexLocked(hostId)
                diskIndex[mapKey]?.blobId == blobId
            }
        }

        if (!committed) {
            runCatching { if (destFile.exists()) destFile.delete() }
            return false
        }
        oldFile?.let { runCatching { if (it.exists()) it.delete() } }
        return true
    }

    /**
     * Reads and decrypts a snapshot for `(hostTag, namespace, key)`.
     * Returns `null` on miss, TTL expiry, privacy block, host epoch mismatch, or GCM tamper failure.
     */
    fun get(
        hostTag: HostTag,
        namespace: SnapshotNamespace,
        key: String,
        expectedSchemaVersion: Int? = null
    ): SnapshotReadResult? {
        val hostId = hostTag.hostId
        val cleanKey = key.trim()
        if (hostId.isBlank() || cleanKey.isEmpty()) return null
        if (isForbiddenSnapshotKey(cleanKey)) return null
        if (CacheSensitivityGuard.isSensitivePath(cleanKey)) {
            remove(hostTag, namespace, cleanKey)
            return null
        }
        if (!privacyConfig.isMemoryAllowed(hostId)) return null

        val keyHash = LocalContentCache.hashRemotePath("${namespace.wireName}:$cleanKey")
        val mapKey = entryMapKey(hostId, namespace, keyHash)
        val now = clockMs()

        val diskCandidate: Pair<EncryptedSnapshotRecord, File>? = synchronized(lock) {
            if (currentHostEpochProvider() != hostTag.epoch) return null

            ramCache[mapKey]?.let { ram ->
                if (isExpired(ram.meta, now) ||
                    (expectedSchemaVersion != null && ram.meta.schemaVersion != expectedSchemaVersion)
                ) {
                    removeRamEntryLocked(mapKey)
                } else {
                    val touched = ram.meta.copy(lastAccessAtMs = now)
                    ramCache[mapKey] = ram.copy(meta = touched)
                    return SnapshotReadResult(
                        payloadBytes = ram.bytes.copyOf(),
                        savedAtMs = touched.savedAtMs,
                        schemaVersion = touched.schemaVersion,
                        source = CacheHitSource.RAM
                    )
                }
            }

            if (!privacyConfig.isDiskAllowed(hostId)) return null
            ensureHostLoadedLocked(hostId)
            val rec = diskIndex[mapKey] ?: return null
            if (rec.keyEpoch != crypto.currentKeyEpoch ||
                isExpired(rec, now) ||
                (expectedSchemaVersion != null && rec.schemaVersion != expectedSchemaVersion)
            ) {
                removeDiskEntryLocked(mapKey, persistIndex = true)
                return null
            }
            val file = File(hostDir(hostId), rec.fileName)
            if (!file.exists() || !file.isFile) {
                removeDiskEntryLocked(mapKey, persistIndex = true)
                return null
            }
            diskIndex[mapKey] = rec.copy(lastAccessAtMs = now)
            rec to file
        }

        val (rec, file) = diskCandidate ?: return null
        val aad = CacheCryptoAad(
            hostId = rec.hostId,
            cacheKey = rec.keyHash,
            variant = rec.namespace.wireName,
            fileId = rec.blobId
        )
        return try {
            val plain = crypto.decryptFileToBytes(file, aad, expectedKeyEpoch = crypto.currentKeyEpoch)
            SnapshotReadResult(
                payloadBytes = plain,
                savedAtMs = rec.savedAtMs,
                schemaVersion = rec.schemaVersion,
                source = CacheHitSource.DISK
            )
        } catch (_: Throwable) {
            synchronized(lock) {
                if (diskIndex[mapKey]?.blobId == rec.blobId) {
                    removeDiskEntryLocked(mapKey, persistIndex = true)
                }
            }
            null
        }
    }

    fun remove(hostTag: HostTag, namespace: SnapshotNamespace, key: String): Boolean {
        return removeForHost(hostTag.hostId, namespace, key)
    }

    fun removeForHost(hostId: String, namespace: SnapshotNamespace, key: String): Boolean {
        val cleanKey = key.trim()
        if (hostId.isBlank() || cleanKey.isEmpty()) return false
        val keyHash = LocalContentCache.hashRemotePath("${namespace.wireName}:$cleanKey")
        val mapKey = entryMapKey(hostId, namespace, keyHash)
        synchronized(lock) {
            ensureHostLoadedLocked(hostId)
            val r1 = removeRamEntryLocked(mapKey)
            val r2 = removeDiskEntryLocked(mapKey, persistIndex = true)
            return r1 || r2
        }
    }

    fun invalidateHost(hostId: String) {
        if (hostId.isBlank()) return
        hostGenerations.computeIfAbsent(hostId) { AtomicLong(1L) }.incrementAndGet()
        synchronized(lock) {
            val ramKeys = ramCache.keys.filter { it.startsWith("$hostId|") }
            for (k in ramKeys) {
                removeRamEntryLocked(k)
            }
            val diskKeys = diskIndex.keys.filter { it.startsWith("$hostId|") }
            for (k in diskKeys) {
                diskIndex.remove(k)
            }
            loadedHostDirs.remove(LocalContentCache.sanitizeHostDirName(hostId))
            CachePrivacyConfig.deleteRecursively(hostDir(hostId))
        }
    }

    fun wipeDiskOnly() {
        for (gen in hostGenerations.values) gen.incrementAndGet()
        synchronized(lock) {
            diskIndex.clear()
            loadedHostDirs.clear()
            CachePrivacyConfig.deleteDirectoryContents(rootDir)
        }
    }

    fun wipeAll() {
        for (gen in hostGenerations.values) gen.incrementAndGet()
        synchronized(lock) {
            diskIndex.clear()
            loadedHostDirs.clear()
            ramCache.clear()
            ramTotalBytes = 0L
            CachePrivacyConfig.deleteDirectoryContents(rootDir)
        }
    }

    fun stats(): EncryptedSnapshotCacheStats {
        synchronized(lock) {
            loadAllKnownHostDirsLocked()
            var diskSum = 0L
            for (r in diskIndex.values) {
                diskSum += r.encryptedSize
            }
            return EncryptedSnapshotCacheStats(
                diskBytes = diskSum,
                diskEntryCount = diskIndex.size,
                ramBytes = ramTotalBytes,
                ramEntryCount = ramCache.size
            )
        }
    }

    private fun verifyCommitGateLocked(
        guard: SnapshotWriteGuard,
        writtenKeyEpoch: Int,
        requireDiskAllowed: Boolean
    ): Boolean {
        val hostId = guard.hostTag.hostId
        if (crypto.currentKeyEpoch != guard.keyEpoch || writtenKeyEpoch != crypto.currentKeyEpoch) {
            return false
        }
        if (currentHostGen(hostId) != guard.hostGen) return false
        if (requireDiskAllowed) {
            if (!privacyConfig.isDiskAllowed(hostId)) return false
        } else {
            if (!privacyConfig.isMemoryAllowed(hostId)) return false
        }
        return currentHostEpochProvider() == guard.hostTag.epoch
    }

    private fun isExpired(rec: EncryptedSnapshotRecord, nowMs: Long): Boolean {
        val age = nowMs - rec.savedAtMs
        return age < 0L || age > rec.ttlMs
    }

    private fun evictNamespaceLocked(hostId: String, ns: SnapshotNamespace, nowMs: Long) {
        val curEpoch = crypto.currentKeyEpoch
        val expired = diskIndex.entries
            .filter { (_, r) ->
                r.hostId == hostId && r.namespace == ns && (r.keyEpoch != curEpoch || isExpired(r, nowMs))
            }
            .map { it.key }
        for (k in expired) {
            removeDiskEntryLocked(k, persistIndex = false)
        }

        var count = 0
        var bytes = 0L
        for (r in diskIndex.values) {
            if (r.hostId == hostId && r.namespace == ns) {
                count++
                bytes += r.encryptedSize
            }
        }
        if (count <= ns.maxEntriesPerHost && bytes <= ns.maxBytesPerHost) return

        val it = diskIndex.entries.iterator()
        while (it.hasNext() && (count > ns.maxEntriesPerHost || bytes > ns.maxBytesPerHost)) {
            val (_, r) = it.next()
            if (r.hostId != hostId || r.namespace != ns) continue
            count--
            bytes -= r.encryptedSize
            val f = File(hostDir(hostId), r.fileName)
            runCatching { if (f.exists()) f.delete() }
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
        val f = File(hostDir(prev.hostId), prev.fileName)
        runCatching { if (f.exists()) f.delete() }
        if (persistIndex) {
            persistHostIndexLocked(prev.hostId)
        }
        return true
    }

    private fun loadAllKnownHostDirsLocked() {
        val dirs = rootDir.listFiles() ?: return
        for (d in dirs) {
            if (!d.isDirectory || d.name.isBlank() || d.name.startsWith(".")) continue
            val dirName = d.name
            if (dirName !in loadedHostDirs) {
                loadedHostDirs.add(dirName)
                loadHostIndexFromDirLocked(dirName, d)
            }
        }
    }

    private fun ensureHostLoadedLocked(hostId: String) {
        val dirName = LocalContentCache.sanitizeHostDirName(hostId)
        if (dirName in loadedHostDirs) return
        loadedHostDirs.add(dirName)
        val dir = File(rootDir, dirName)
        if (!dir.exists() || !dir.isDirectory) return
        loadHostIndexFromDirLocked(dirName, dir)
    }

    private fun loadHostIndexFromDirLocked(dirName: String, dir: File) {
        val indexFile = File(dir, INDEX_FILE_NAME)
        val curEpoch = crypto.currentKeyEpoch
        if (!indexFile.exists()) {
            CachePrivacyConfig.deleteDirectoryContents(dir)
            return
        }
        val records = try {
            val plain = crypto.decryptFileToBytes(indexFile, indexAadForDir(dirName), expectedKeyEpoch = curEpoch)
            decodeIndexBytes(plain, expectedDirName = dirName)
        } catch (_: Throwable) {
            CachePrivacyConfig.deleteDirectoryContents(dir)
            return
        }

        val referenced = HashSet<String>(records.size + 1)
        referenced.add(INDEX_FILE_NAME)
        val now = clockMs()
        var dirty = false
        var recoveredHostId: String? = null
        for (r in records) {
            recoveredHostId = r.hostId
            if (r.keyEpoch != curEpoch || isExpired(r, now) || isForbiddenSnapshotKey(r.key)) {
                dirty = true
                continue
            }
            val f = File(dir, r.fileName)
            if (!f.exists() || !f.isFile) {
                dirty = true
                continue
            }
            diskIndex[entryMapKey(r.hostId, r.namespace, r.keyHash)] = r
            referenced.add(r.fileName)
        }
        dir.listFiles()?.forEach { f ->
            if (f.name !in referenced) {
                CachePrivacyConfig.deleteRecursively(f)
            }
        }
        if (dirty && recoveredHostId != null) {
            persistHostIndexLocked(recoveredHostId)
        }
    }

    private fun persistHostIndexLocked(hostId: String) {
        val dir = hostDir(hostId)
        val list = diskIndex.values.filter { it.hostId == hostId }
        val indexFile = File(dir, INDEX_FILE_NAME)
        if (list.isEmpty()) {
            runCatching { if (indexFile.exists()) indexFile.delete() }
            return
        }
        if (!privacyConfig.isDiskAllowed(hostId)) {
            CachePrivacyConfig.deleteRecursively(dir)
            return
        }
        val plain = encodeIndexBytes(list)
        runCatching {
            crypto.encryptStreamToFile(
                input = ByteArrayInputStream(plain),
                knownPlainSize = plain.size.toLong(),
                destFile = indexFile,
                aad = indexAadForDir(LocalContentCache.sanitizeHostDirName(hostId))
            )
        }
    }

    private fun encodeIndexBytes(records: List<EncryptedSnapshotRecord>): ByteArray {
        val baos = ByteArrayOutputStream(records.size * 128 + 16)
        val dos = DataOutputStream(baos)
        dos.writeInt(INDEX_BINARY_MAGIC)
        dos.writeInt(INDEX_BINARY_VERSION)
        dos.writeInt(records.size)
        for (r in records) {
            writeUtf(dos, r.hostId)
            writeUtf(dos, r.namespace.wireName)
            writeUtf(dos, r.key)
            writeUtf(dos, r.keyHash)
            writeUtf(dos, r.blobId)
            writeUtf(dos, r.fileName)
            dos.writeLong(r.plainSize)
            dos.writeLong(r.encryptedSize)
            dos.writeLong(r.savedAtMs)
            dos.writeLong(r.lastAccessAtMs)
            dos.writeLong(r.ttlMs)
            dos.writeInt(r.keyEpoch)
            dos.writeInt(r.schemaVersion)
        }
        dos.flush()
        return baos.toByteArray()
    }

    private fun decodeIndexBytes(bytes: ByteArray, expectedDirName: String): List<EncryptedSnapshotRecord> {
        val dis = DataInputStream(ByteArrayInputStream(bytes))
        if (dis.readInt() != INDEX_BINARY_MAGIC) throw IOException("Invalid snapshot index magic")
        if (dis.readInt() != INDEX_BINARY_VERSION) throw IOException("Unsupported snapshot index version")
        val count = dis.readInt()
        if (count < 0 || count > 10_000) throw IOException("Invalid snapshot index count: $count")
        val out = ArrayList<EncryptedSnapshotRecord>(count)
        for (i in 0 until count) {
            val hostId = readUtf(dis)
            val nsWire = readUtf(dis)
            val key = readUtf(dis)
            val keyHash = readUtf(dis)
            val blobId = readUtf(dis)
            val fileName = readUtf(dis)
            val plainSize = dis.readLong()
            val encryptedSize = dis.readLong()
            val savedAtMs = dis.readLong()
            val lastAccessAtMs = dis.readLong()
            val ttlMs = dis.readLong()
            val keyEpoch = dis.readInt()
            val schemaVersion = dis.readInt()

            val ns = SnapshotNamespace.fromWireName(nsWire)
                ?: throw IOException("Unknown snapshot namespace: $nsWire")
            if (LocalContentCache.sanitizeHostDirName(hostId) != expectedDirName) {
                throw IOException("Snapshot index host dir mismatch")
            }
            if (fileName.contains('/') || fileName.contains('\\') || fileName.contains("..")) {
                throw IOException("Invalid snapshot blob filename")
            }
            out.add(
                EncryptedSnapshotRecord(
                    hostId = hostId,
                    namespace = ns,
                    key = key,
                    keyHash = keyHash,
                    blobId = blobId,
                    fileName = fileName,
                    plainSize = plainSize,
                    encryptedSize = encryptedSize,
                    savedAtMs = savedAtMs,
                    lastAccessAtMs = lastAccessAtMs,
                    ttlMs = ttlMs,
                    keyEpoch = keyEpoch,
                    schemaVersion = schemaVersion
                )
            )
        }
        return out
    }

    private fun indexAadForDir(dirName: String): CacheCryptoAad {
        return CacheCryptoAad(
            hostId = dirName,
            cacheKey = "__snapshot_index__",
            variant = "snapshot_index",
            fileId = "index_v1"
        )
    }

    private fun hostDir(hostId: String): File {
        return File(rootDir, LocalContentCache.sanitizeHostDirName(hostId))
    }

    private fun nextBlobId(): String {
        val seq = blobSeq.incrementAndGet()
        val rand = ByteArray(4).also { rng.nextBytes(it) }
        val hex = StringBuilder(8)
        for (b in rand) {
            hex.append(String.format(Locale.US, "%02x", b.toInt() and 0xFF))
        }
        return "${seq}_$hex"
    }

    companion object {
        const val INDEX_FILE_NAME = "index.enc"
        private const val INDEX_BINARY_MAGIC = 0x49465349 // "IFSI"
        private const val INDEX_BINARY_VERSION = 1

        /**
         * Policy helper for Stage 2B `SessionFilesSheetHelper`:
         * ONLY page 0 without search query may be persisted to [SnapshotNamespace.SESSION_FILES].
         */
        fun isSessionFilesCacheable(offset: Int, query: String): Boolean {
            return offset == 0 && query.isBlank()
        }

        /**
         * Policy helper for Stage 2B `Wave3RoundtableSheetHelper`:
         * ONLY terminal roundtables (`DONE` / `STOPPED`) may enter [SnapshotNamespace.ROUNDTABLE_FINISHED].
         */
        fun isRoundtableFinishedState(state: String?): Boolean {
            val clean = state?.trim()?.uppercase(Locale.US) ?: return false
            return clean == "DONE" || clean == "STOPPED"
        }

        /**
         * Hard red-line guard blocking `GET /api/agy/conversations` and security/realtime endpoints.
         */
        fun isForbiddenSnapshotKey(key: String?): Boolean {
            return CacheSensitivityGuard.isForbiddenEndpointOrKey(key)
        }

        private fun entryMapKey(hostId: String, ns: SnapshotNamespace, keyHash: String): String {
            return "$hostId|${ns.wireName}|$keyHash"
        }

        private fun writeUtf(dos: DataOutputStream, value: String) {
            val bytes = value.toByteArray(Charsets.UTF_8)
            dos.writeInt(bytes.size)
            dos.write(bytes)
        }

        private fun readUtf(dis: DataInputStream): String {
            val len = dis.readInt()
            if (len < 0 || len > 1024 * 1024) throw IOException("Invalid UTF length: $len")
            val buf = ByteArray(len)
            dis.readFully(buf)
            return String(buf, Charsets.UTF_8)
        }
    }
}
