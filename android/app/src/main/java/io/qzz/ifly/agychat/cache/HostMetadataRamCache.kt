package io.qzz.ifly.agychat.cache

import io.qzz.ifly.agychat.HostTag

/**
 * Lookup result from [HostMetadataRamCache], distinguishing fresh hits from stale SWR hits
 * (e.g., `/api/agy/monitor` 15s and `/api/doctor` 60s instant render + background refresh).
 */
sealed class RamCacheLookup<out T> {
    data object Miss : RamCacheLookup<Nothing>()
    data class Hit<T>(
        val value: T,
        val savedAtMs: Long,
        val ageMs: Long,
        val fresh: Boolean
    ) : RamCacheLookup<T>()
}

data class HostMetadataRamCacheStats(
    val entryCount: Int,
    val estimatedBytes: Long
)

/**
 * Pure-RAM TTL cache for low-volatility per-host metadata, path completion, and monitor/doctor SWR.
 *
 * Strict invariants:
 * - Zero disk I/O (lost automatically on process kill / host switch / host delete / DISABLED mode).
 * - Respects [CachePrivacyConfig.isMemoryAllowed] (per-host `noLocalCache` and global `DISABLED`).
 * - Enforces [HostTag.epoch] matching [currentHostEpochProvider] to prevent cross-host leaks
 *   during rapid host switching.
 * - Hard red-line: rejects `/api/agy/conversations` and real-time security endpoints
 *   (`auth/pending`, `fed/approvals`, `fed/req/status`, `host/metrics`, `fed/audit`, `doctor/bundle`).
 * - Supports per-namespace entry caps (e.g., 64 directories for `/api/fs/complete`) and global
 *   estimated byte cap with LRU eviction.
 */
class HostMetadataRamCache(
    private val privacyConfig: CachePrivacyConfig,
    private val currentHostEpochProvider: () -> Long,
    private val clockMs: () -> Long = System::currentTimeMillis,
    private val maxTotalBytes: Long = DEFAULT_MAX_TOTAL_BYTES,
    private val namespaceEntryCaps: Map<String, Int> = DEFAULT_NAMESPACE_CAPS
) {
    private val lock = Any()

    /** Access-ordered LRU map keyed by `hostId|namespace|key`. */
    private val entries = LinkedHashMap<String, Entry>(64, 0.75f, true)
    private var totalEstimatedBytes: Long = 0L

    private data class Entry(
        val hostId: String,
        val namespace: String,
        val key: String,
        val value: Any,
        val savedAtMs: Long,
        val ttlMs: Long,
        val staleWindowMs: Long,
        val estimatedBytes: Long
    )

    /**
     * Stores [value] in RAM for `(hostTag.hostId, namespace, key)` with [ttlMs] fresh window
     * and optional [staleWindowMs] (after [ttlMs] expires, [get] with `allowStale = true` can
     * still return a stale hit for SWR until `ttlMs + staleWindowMs`).
     */
    fun <T : Any> put(
        hostTag: HostTag,
        key: String,
        value: T,
        ttlMs: Long = TTL_CONFIG_DEFAULT_MS,
        namespace: String = NS_CONFIG,
        estimatedBytes: Long = DEFAULT_ENTRY_ESTIMATE_BYTES,
        staleWindowMs: Long = 0L
    ): Boolean {
        val hostId = hostTag.hostId
        val cleanNs = namespace.trim().ifEmpty { NS_CONFIG }
        val cleanKey = key.trim()
        if (hostId.isBlank() || cleanKey.isEmpty() || ttlMs <= 0L) return false
        if (CacheSensitivityGuard.isForbiddenEndpointOrKey(cleanKey) ||
            CacheSensitivityGuard.isForbiddenEndpointOrKey(cleanNs)
        ) {
            return false
        }
        if (!privacyConfig.isMemoryAllowed(hostId)) return false

        val bytes = estimatedBytes.coerceAtLeast(64L)
        if (bytes > maxTotalBytes) return false

        val now = clockMs()
        val mapKey = composeKey(hostId, cleanNs, cleanKey)

        synchronized(lock) {
            if (currentHostEpochProvider() != hostTag.epoch) return false
            if (!privacyConfig.isMemoryAllowed(hostId)) return false

            removeEntryLocked(mapKey)
            entries[mapKey] = Entry(
                hostId = hostId,
                namespace = cleanNs,
                key = cleanKey,
                value = value,
                savedAtMs = now,
                ttlMs = ttlMs,
                staleWindowMs = staleWindowMs.coerceAtLeast(0L),
                estimatedBytes = bytes
            )
            totalEstimatedBytes += bytes
            evictIfNeededLocked(hostId, cleanNs, now)
            return entries.containsKey(mapKey)
        }
    }

    /**
     * Retrieves a typed value for `(hostTag.hostId, namespace, key)`.
     * - Returns [RamCacheLookup.Hit] with `fresh = true` when within `ttlMs`.
     * - Returns [RamCacheLookup.Hit] with `fresh = false` when past `ttlMs`, within
     *   `ttlMs + staleWindowMs`, and [allowStale] is `true`.
     * - Otherwise evicts expired items and returns [RamCacheLookup.Miss].
     */
    @Suppress("UNCHECKED_CAST")
    fun <T : Any> get(
        hostTag: HostTag,
        key: String,
        namespace: String = NS_CONFIG,
        allowStale: Boolean = false
    ): RamCacheLookup<T> {
        val hostId = hostTag.hostId
        val cleanNs = namespace.trim().ifEmpty { NS_CONFIG }
        val cleanKey = key.trim()
        if (hostId.isBlank() || cleanKey.isEmpty()) return RamCacheLookup.Miss
        if (CacheSensitivityGuard.isForbiddenEndpointOrKey(cleanKey) ||
            CacheSensitivityGuard.isForbiddenEndpointOrKey(cleanNs)
        ) {
            return RamCacheLookup.Miss
        }
        if (!privacyConfig.isMemoryAllowed(hostId)) return RamCacheLookup.Miss

        val now = clockMs()
        val mapKey = composeKey(hostId, cleanNs, cleanKey)

        synchronized(lock) {
            if (currentHostEpochProvider() != hostTag.epoch) return RamCacheLookup.Miss
            val entry = entries[mapKey] ?: return RamCacheLookup.Miss
            val age = now - entry.savedAtMs
            if (age < 0L) {
                removeEntryLocked(mapKey)
                return RamCacheLookup.Miss
            }
            if (age <= entry.ttlMs) {
                val typed = entry.value as? T ?: return RamCacheLookup.Miss
                return RamCacheLookup.Hit(typed, entry.savedAtMs, age, fresh = true)
            }
            if (allowStale && entry.staleWindowMs > 0L && age <= entry.ttlMs + entry.staleWindowMs) {
                val typed = entry.value as? T ?: return RamCacheLookup.Miss
                return RamCacheLookup.Hit(typed, entry.savedAtMs, age, fresh = false)
            }
            if (age > entry.ttlMs + entry.staleWindowMs) {
                removeEntryLocked(mapKey)
            }
            return RamCacheLookup.Miss
        }
    }

    /** Convenience helper returning the fresh value directly or `null`. */
    fun <T : Any> getFreshOrNull(
        hostTag: HostTag,
        key: String,
        namespace: String = NS_CONFIG
    ): T? {
        val res = get<T>(hostTag, key, namespace, allowStale = false)
        return (res as? RamCacheLookup.Hit<T>)?.value
    }

    /** Post-write exact invalidation for a single key on [hostId]. */
    fun invalidate(hostId: String, key: String, namespace: String = NS_CONFIG): Boolean {
        if (hostId.isBlank() || key.isBlank()) return false
        val cleanNs = namespace.trim().ifEmpty { NS_CONFIG }
        val mapKey = composeKey(hostId, cleanNs, key.trim())
        synchronized(lock) {
            return removeEntryLocked(mapKey)
        }
    }

    /** Post-write prefix invalidation (e.g., all role entries or path completions under a prefix). */
    fun invalidatePrefix(hostId: String, keyPrefix: String, namespace: String = NS_CONFIG): Int {
        if (hostId.isBlank() || keyPrefix.isBlank()) return 0
        val cleanNs = namespace.trim().ifEmpty { NS_CONFIG }
        val prefix = "$hostId|$cleanNs|${keyPrefix.trim()}"
        synchronized(lock) {
            val targets = entries.keys.filter { it.startsWith(prefix) }
            for (k in targets) removeEntryLocked(k)
            return targets.size
        }
    }

    /** Invalidates an entire namespace on [hostId] (e.g., `NS_FS_COMPLETE`). */
    fun invalidateNamespace(hostId: String, namespace: String): Int {
        if (hostId.isBlank() || namespace.isBlank()) return 0
        val prefix = "$hostId|${namespace.trim()}|"
        synchronized(lock) {
            val targets = entries.keys.filter { it.startsWith(prefix) }
            for (k in targets) removeEntryLocked(k)
            return targets.size
        }
    }

    /** Clears all RAM entries belonging to [hostId] (host delete or `noLocalCache` toggle ON). */
    fun invalidateHost(hostId: String): Int {
        if (hostId.isBlank()) return 0
        val prefix = "$hostId|"
        synchronized(lock) {
            val targets = entries.keys.filter { it.startsWith(prefix) }
            for (k in targets) removeEntryLocked(k)
            return targets.size
        }
    }

    /**
     * Host switch hook (matches `HostSwitchListener`): clears all cached metadata for hosts other
     * than [newHostId] (or clears everything when [clearAllOnSwitch] is true, per spec "切主机即清").
     */
    fun onHostSwitched(newHostId: String, clearAllOnSwitch: Boolean = true): Int {
        synchronized(lock) {
            if (clearAllOnSwitch || newHostId.isBlank()) {
                val count = entries.size
                entries.clear()
                totalEstimatedBytes = 0L
                return count
            }
            val keepPrefix = "$newHostId|"
            val toDrop = entries.keys.filter { !it.startsWith(keepPrefix) }
            for (k in toDrop) removeEntryLocked(k)
            return toDrop.size
        }
    }

    fun clearAll(): Int {
        synchronized(lock) {
            val count = entries.size
            entries.clear()
            totalEstimatedBytes = 0L
            return count
        }
    }

    fun stats(): HostMetadataRamCacheStats {
        synchronized(lock) {
            return HostMetadataRamCacheStats(
                entryCount = entries.size,
                estimatedBytes = totalEstimatedBytes
            )
        }
    }

    private fun evictIfNeededLocked(hostId: String, namespace: String, nowMs: Long) {
        // 1. Purge fully expired entries (past ttlMs + staleWindowMs).
        val expired = entries.entries
            .filter { (_, e) ->
                val age = nowMs - e.savedAtMs
                age < 0L || age > e.ttlMs + e.staleWindowMs
            }
            .map { it.key }
        for (k in expired) removeEntryLocked(k)

        // 2. Enforce per-namespace entry cap on this host (e.g., 64 dirs for fs/complete).
        val nsCap = namespaceEntryCaps[namespace]
        if (nsCap != null && nsCap > 0) {
            var count = entries.values.count { it.hostId == hostId && it.namespace == namespace }
            if (count > nsCap) {
                val it = entries.entries.iterator()
                while (it.hasNext() && count > nsCap) {
                    val (_, e) = it.next()
                    if (e.hostId != hostId || e.namespace != namespace) continue
                    totalEstimatedBytes = (totalEstimatedBytes - e.estimatedBytes).coerceAtLeast(0L)
                    it.remove()
                    count--
                }
            }
        }

        // 3. Enforce global memory cap via LRU order.
        val it = entries.entries.iterator()
        while (it.hasNext() && totalEstimatedBytes > maxTotalBytes) {
            val (_, e) = it.next()
            totalEstimatedBytes = (totalEstimatedBytes - e.estimatedBytes).coerceAtLeast(0L)
            it.remove()
        }
    }

    private fun removeEntryLocked(mapKey: String): Boolean {
        val prev = entries.remove(mapKey) ?: return false
        totalEstimatedBytes = (totalEstimatedBytes - prev.estimatedBytes).coerceAtLeast(0L)
        return true
    }

    private fun composeKey(hostId: String, namespace: String, key: String): String {
        return "$hostId|$namespace|$key"
    }

    companion object {
        const val NS_CONFIG = "config"
        const val NS_FS_COMPLETE = "fs_complete"
        const val NS_MONITOR = "monitor"
        const val NS_DOCTOR = "doctor"

        const val TTL_CONFIG_DEFAULT_MS: Long = 5L * 60_000L
        const val TTL_CONFIG_SHORT_MS: Long = 2L * 60_000L
        const val TTL_CONFIG_LONG_MS: Long = 10L * 60_000L
        const val TTL_FS_COMPLETE_MS: Long = 30_000L
        const val TTL_MONITOR_MS: Long = 15_000L
        const val TTL_DOCTOR_MS: Long = 60_000L

        const val MAX_FS_COMPLETE_ENTRIES: Int = 64
        const val DEFAULT_MAX_TOTAL_BYTES: Long = 4L * 1024L * 1024L
        const val DEFAULT_ENTRY_ESTIMATE_BYTES: Long = 2048L

        val DEFAULT_NAMESPACE_CAPS: Map<String, Int> = mapOf(
            NS_FS_COMPLETE to MAX_FS_COMPLETE_ENTRIES,
            NS_CONFIG to 128,
            NS_MONITOR to 8,
            NS_DOCTOR to 8
        )
    }
}
