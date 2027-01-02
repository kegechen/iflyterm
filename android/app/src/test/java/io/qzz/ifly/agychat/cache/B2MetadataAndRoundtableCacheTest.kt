package io.qzz.ifly.agychat.cache

import io.qzz.ifly.agychat.AStudioCacheLogic
import io.qzz.ifly.agychat.DoctorCacheLogic
import io.qzz.ifly.agychat.HostTag
import io.qzz.ifly.agychat.MonitorCacheLogic
import io.qzz.ifly.agychat.PathCompletionCacheLogic
import io.qzz.ifly.agychat.RoundtableSnapshotCacheLogic
import io.qzz.ifly.agychat.SessionRoleCacheLogic
import io.qzz.ifly.agychat.Wave3AndroidLogic
import io.qzz.ifly.agychat.data.AStudioModelOption
import io.qzz.ifly.agychat.data.AStudioModelsPayload
import io.qzz.ifly.agychat.data.AStudioPermissionMode
import io.qzz.ifly.agychat.data.AStudioSessionSettings
import io.qzz.ifly.agychat.data.AStudioStatusSummary
import io.qzz.ifly.agychat.data.AgyContextStats
import io.qzz.ifly.agychat.data.FsCompleteEntry
import io.qzz.ifly.agychat.data.FsCompletePayload
import io.qzz.ifly.agychat.data.MonitorPayload
import io.qzz.ifly.agychat.data.SessionRoleDetail
import io.qzz.ifly.agychat.data.SessionRolePreset
import io.qzz.ifly.agychat.data.SessionRolePresetsPayload
import io.qzz.ifly.agychat.data.SessionRoleSummary
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicLong

/**
 * Pure-JVM unit tests for Track B2 Worker 3 (6 business panel caches + T14 red-line guards).
 * Zero `org.json.*` or Android runtime dependencies.
 */
class B2MetadataAndRoundtableCacheTest {

    private class TestHarness(
        initialNowMs: Long = 1_750_000_000_000L
    ) {
        val rootDir: File = File(
            System.getProperty("java.io.tmpdir"),
            "ift-b2-panel-cache-test-${System.nanoTime()}"
        ).apply { mkdirs() }
        val contentDir = File(rootDir, "preview_cache")
        val snapshotDir = File(rootDir, "struct_cache")

        val nowMs = AtomicLong(initialNowMs)
        val activeHostEpoch = AtomicLong(1L)
        val hostNoLocalCacheMap = ConcurrentHashMap<String, Boolean>()

        val prefs = InMemoryCachePrefsStore()
        val keyProvider = InMemoryCacheKeyProvider()
        val privacyConfig = CachePrivacyConfig(
            prefs = prefs,
            freeBytesProvider = { 20L * 1024L * 1024L * 1024L },
            hostNoLocalCacheProvider = { hostNoLocalCacheMap[it] == true }
        )
        val crypto = ChunkedCacheCrypto(keyProvider, privacyConfig)
        val contentCache = LocalContentCache(
            rootDir = contentDir,
            crypto = crypto,
            privacyConfig = privacyConfig,
            currentHostEpochProvider = { activeHostEpoch.get() },
            clockMs = { nowMs.get() }
        )
        val snapshotCache = EncryptedSnapshotCache(
            rootDir = snapshotDir,
            crypto = crypto,
            privacyConfig = privacyConfig,
            currentHostEpochProvider = { activeHostEpoch.get() },
            clockMs = { nowMs.get() }
        )
        val ramCache = HostMetadataRamCache(
            privacyConfig = privacyConfig,
            currentHostEpochProvider = { activeHostEpoch.get() },
            clockMs = { nowMs.get() }
        )

        fun hostTag(hostId: String = "host_alpha"): HostTag = HostTag(hostId, activeHostEpoch.get())

        fun advanceMs(delta: Long) {
            nowMs.addAndGet(delta)
        }

        fun cleanup() {
            CachePrivacyConfig.deleteRecursively(rootDir)
        }
    }

    // =========================================================================
    // 1. PathCompletion: 30s TTL, 64-directory LRU cap, host switch wipe
    // =========================================================================

    @Test
    fun pathCompletion_30sTtl_64DirLruCap_andHostSwitchWipe() {
        val h = TestHarness()
        try {
            val tagA = h.hostTag("host_a")
            val sampleDir = FsCompletePayload(
                os = "linux",
                sep = "/",
                baseDir = "/work/proj",
                parentDir = "/work",
                entries = listOf(FsCompleteEntry("src", "/work/proj/src", isDir = true))
            )
            val sampleAll = sampleDir.copy(
                entries = listOf(FsCompleteEntry("README.md", "/work/proj/README.md", isDir = false, size = 128L))
            )

            assertTrue(PathCompletionCacheLogic.store(h.ramCache, tagA, "dir", "/work/proj/", sampleDir))
            assertTrue(PathCompletionCacheLogic.store(h.ramCache, tagA, "all", "/work/proj/", sampleAll))

            // Mode isolation ("dir" vs "all") and fresh hit within 30s
            assertEquals(sampleDir, PathCompletionCacheLogic.lookupFresh(h.ramCache, tagA, "dir", "/work/proj/"))
            assertEquals(sampleAll, PathCompletionCacheLogic.lookupFresh(h.ramCache, tagA, "all", "/work/proj/"))

            // Still fresh at 30,000ms; expired at 30,001ms
            h.advanceMs(HostMetadataRamCache.TTL_FS_COMPLETE_MS)
            assertNotNull(PathCompletionCacheLogic.lookupFresh(h.ramCache, tagA, "dir", "/work/proj/"))
            h.advanceMs(1L)
            assertNull(PathCompletionCacheLogic.lookupFresh(h.ramCache, tagA, "dir", "/work/proj/"))

            // 64-directory LRU cap eviction
            for (i in 0 until 68) {
                val p = FsCompletePayload(os = "linux", baseDir = "/dir_$i")
                assertTrue(PathCompletionCacheLogic.store(h.ramCache, tagA, "dir", "/dir_$i", p))
            }
            for (i in 0 until 4) {
                assertNull("oldest dir_$i must be evicted over 64 cap", PathCompletionCacheLogic.lookupFresh(h.ramCache, tagA, "dir", "/dir_$i"))
            }
            for (i in 4 until 68) {
                assertNotNull("recent dir_$i must remain cached", PathCompletionCacheLogic.lookupFresh(h.ramCache, tagA, "dir", "/dir_$i"))
            }

            // Host switch wipes RAM cache immediately
            h.activeHostEpoch.incrementAndGet()
            h.ramCache.onHostSwitched("host_b")
            val tagB = h.hostTag("host_b")
            assertNull(PathCompletionCacheLogic.lookupFresh(h.ramCache, tagA, "dir", "/dir_67"))
            assertNull(PathCompletionCacheLogic.lookupFresh(h.ramCache, tagB, "dir", "/dir_67"))

            // Per-host noLocalCache blocks RAM caching cleanly
            h.hostNoLocalCacheMap["host_b"] = true
            assertFalse(PathCompletionCacheLogic.store(h.ramCache, tagB, "dir", "/priv", sampleDir))
            assertNull(PathCompletionCacheLogic.lookupFresh(h.ramCache, tagB, "dir", "/priv"))
        } finally {
            h.cleanup()
        }
    }

    // =========================================================================
    // 2. Monitor: 15s RAM SWR hit/stale/expiry + .log 60s LocalContentCache reconciliation
    // =========================================================================

    @Test
    fun monitor_15sRamSwr_andTaskLogActiveTextReconciliation() {
        val h = TestHarness()
        try {
            val tag = h.hostTag("host_mon")
            val payload = MonitorPayload(
                conversationId = "conv_1",
                rootConversationId = "conv_root",
                boundPid = 1234L,
                context = AgyContextStats(model = "claude", contextUsed = 12000, contextLimit = 200000),
                tasks = emptyList(),
                localBuilds = emptyList(),
                rbuildStatus = "idle",
                serverTime = "2026-01-01T10:00:00Z"
            )

            assertTrue(MonitorCacheLogic.store(h.ramCache, tag, "conv_1", "conv_root", 1234L, 5, 5, payload))

            // Fresh hit within 15s
            h.advanceMs(10_000L)
            val freshHit = MonitorCacheLogic.lookupSwr(h.ramCache, tag, "conv_1", "conv_root", 1234L, 5, 5)
            assertTrue(freshHit is RamCacheLookup.Hit && freshHit.fresh)
            assertEquals("conv_1", (freshHit as RamCacheLookup.Hit).value.conversationId)

            // Past 15s -> SWR stale hit (instant render + silent refresh)
            h.advanceMs(10_000L) // total 20s > 15s
            val staleHit = MonitorCacheLogic.lookupSwr(h.ramCache, tag, "conv_1", "conv_root", 1234L, 5, 5)
            assertTrue(staleHit is RamCacheLookup.Hit && !staleHit.fresh)

            // Past 15s + staleWindowMs -> Miss
            h.advanceMs(MonitorCacheLogic.SWR_STALE_WINDOW_MS + 1000L)
            assertEquals(
                RamCacheLookup.Miss,
                MonitorCacheLogic.lookupSwr(h.ramCache, tag, "conv_1", "conv_root", 1234L, 5, 5)
            )

            // Explicit HostTag epoch isolation
            assertTrue(MonitorCacheLogic.store(h.ramCache, tag, "conv_1", "conv_root", 1234L, 5, 5, payload))
            h.activeHostEpoch.incrementAndGet()
            assertEquals(
                RamCacheLookup.Miss,
                MonitorCacheLogic.lookupSwr(h.ramCache, tag, "conv_1", "conv_root", 1234L, 5, 5)
            )

            // Background task .log reconciliation with LocalContentCache (60s ACTIVE_TEXT window)
            val tag2 = h.hostTag("host_mon")
            val logPath = "/tmp/bg_tasks/task_42.log"
            val logBytesV1 = "line 1\nline 2\n".toByteArray()
            val putRes = h.contentCache.putBytes(tag2, logPath, logBytesV1, etag = "\"v1-log1\"")
            assertTrue(putRes is CachePutResult.Stored)

            // Completed task keeps cached log for 60s zero-network instant preview
            assertFalse(
                MonitorCacheLogic.reconcileTaskLogCache(
                    contentCache = h.contentCache,
                    hostTag = tag2,
                    logPath = logPath,
                    logBytes = logBytesV1.size.toLong(),
                    isRunning = false
                )
            )
            val completedLookup = h.contentCache.lookup(tag2, logPath, CacheVariant.ORIG, categoryOverride = ContentCategory.ACTIVE_TEXT)
            assertTrue(completedLookup is CacheLookupResult.Hit && completedLookup.fresh)

            // Running task whose logBytes grew evicts stale cached entry immediately
            assertTrue(
                MonitorCacheLogic.reconcileTaskLogCache(
                    contentCache = h.contentCache,
                    hostTag = tag2,
                    logPath = logPath,
                    logBytes = logBytesV1.size.toLong() + 512L,
                    isRunning = true
                )
            )
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag2, logPath))
        } finally {
            h.cleanup()
        }
    }

    // =========================================================================
    // 3. Doctor: 60s RAM SWR + /api/doctor/bundle red-line + post-fix invalidation
    // =========================================================================

    @Test
    fun doctor_60sRamSwr_bundleRedLineBlocked_andFixInvalidatesNamespace() {
        val h = TestHarness()
        try {
            val tag = h.hostTag("host_doc")
            val report = Wave3AndroidLogic.DoctorReport(
                overallStatus = "warn",
                generatedAtMs = h.nowMs.get(),
                appVersion = "1.2.0",
                os = "windows",
                arch = "amd64",
                durationMs = 85L,
                checks = listOf(
                    Wave3AndroidLogic.DoctorCheckItem(
                        id = "relay_link",
                        title = "中转链路",
                        status = "warn",
                        summary = "延迟偏高",
                        fixable = true,
                        fixActionId = "reconnect_relay",
                        fixLabel = "重连中转",
                        fixRisk = "safe"
                    )
                )
            )

            // Also place an unrelated NS_CONFIG entry to verify invalidateNamespace(NS_DOCTOR) isolation
            assertTrue(h.ramCache.put(tag, "other_cfg", "keep_me", namespace = HostMetadataRamCache.NS_CONFIG))
            assertTrue(DoctorCacheLogic.store(h.ramCache, tag, report))

            // Fresh hit at 59s
            h.advanceMs(59_000L)
            val fresh = DoctorCacheLogic.lookupSwr(h.ramCache, tag)
            assertTrue(fresh is RamCacheLookup.Hit && fresh.fresh)
            assertEquals("warn", (fresh as RamCacheLookup.Hit).value.overallStatus)

            // Stale SWR hit at 61s
            h.advanceMs(2_000L)
            val stale = DoctorCacheLogic.lookupSwr(h.ramCache, tag)
            assertTrue(stale is RamCacheLookup.Hit && !stale.fresh)

            // Hard red-line: /api/doctor/bundle MUST NEVER enter RAM or disk cache
            assertTrue(CacheSensitivityGuard.isForbiddenEndpointOrKey("/api/doctor/bundle"))
            assertTrue(CacheSensitivityGuard.isForbiddenEndpointOrKey("/api/doctor/bundle?format=text"))
            assertFalse(h.ramCache.put(tag, "/api/doctor/bundle", "redacted-bundle", namespace = HostMetadataRamCache.NS_DOCTOR))
            assertFalse(h.ramCache.put(tag, "doctor/bundle", "redacted-bundle", namespace = HostMetadataRamCache.NS_CONFIG))
            assertFalse(h.snapshotCache.putUtf8(tag, SnapshotNamespace.SESSION_FILES, "/api/doctor/bundle", "bundle"))

            // Post-fix / manual-refresh active invalidation clears NS_DOCTOR only
            val removed = DoctorCacheLogic.invalidate(h.ramCache, tag.hostId)
            assertEquals(1, removed)
            assertEquals(RamCacheLookup.Miss, DoctorCacheLogic.lookupSwr(h.ramCache, tag))
            assertEquals("keep_me", h.ramCache.getFreshOrNull<String>(tag, "other_cfg", HostMetadataRamCache.NS_CONFIG))
        } finally {
            h.cleanup()
        }
    }

    // =========================================================================
    // 4. Roundtable: DONE/STOPPED only -> EncryptedSnapshotCache + mutation invalidation
    // =========================================================================

    @Test
    fun roundtable_onlyTerminalStatesPersist_andMutationsInvalidateSnapshot() {
        val h = TestHarness()
        try {
            val tag = h.hostTag("host_rt")
            val fullDoneRt = buildSampleRoundtable(rtId = "rt_finished_01", status = "DONE")
            val fullStoppedRt = buildSampleRoundtable(rtId = "rt_stopped_02", status = "STOPPED")
            val runningRt = buildSampleRoundtable(rtId = "rt_running_03", status = "RUNNING")
            val convergingRt = buildSampleRoundtable(rtId = "rt_converging_04", status = "CONVERGING")
            val timedOutRt = buildSampleRoundtable(rtId = "rt_timeout_05", status = "TIMED_OUT")
            val emptyStubDone = Wave3AndroidLogic.RoundtableRecord(
                roundtableId = "rt_stub_06",
                topic = "Stub only",
                status = "DONE"
            )

            // Hard red-line: RUNNING / CONVERGING / TIMED_OUT MUST NEVER persist to disk
            assertFalse(RoundtableSnapshotCacheLogic.saveIfFinished(h.snapshotCache, tag, runningRt))
            assertFalse(RoundtableSnapshotCacheLogic.saveIfFinished(h.snapshotCache, tag, convergingRt))
            assertFalse(RoundtableSnapshotCacheLogic.saveIfFinished(h.snapshotCache, tag, timedOutRt))
            assertFalse(RoundtableSnapshotCacheLogic.saveIfFinished(h.snapshotCache, tag, emptyStubDone))
            assertNull(RoundtableSnapshotCacheLogic.tryReadFinishedSnapshot(h.snapshotCache, tag, runningRt.roundtableId))
            assertNull(RoundtableSnapshotCacheLogic.tryReadFinishedSnapshot(h.snapshotCache, tag, convergingRt.roundtableId))

            // DONE & STOPPED persist encrypted and round-trip losslessly
            assertTrue(RoundtableSnapshotCacheLogic.saveIfFinished(h.snapshotCache, tag, fullDoneRt))
            assertTrue(RoundtableSnapshotCacheLogic.saveIfFinished(h.snapshotCache, tag, fullStoppedRt))

            val restoredDone = RoundtableSnapshotCacheLogic.tryReadFinishedSnapshot(h.snapshotCache, tag, fullDoneRt.roundtableId)
            assertNotNull(restoredDone)
            assertEquals(fullDoneRt, restoredDone)
            assertEquals("DONE", restoredDone!!.status)
            assertEquals(2, restoredDone.seats.size)
            assertEquals(2, restoredDone.messages.size)
            assertEquals("最终结论：采用方案 A", restoredDone.messages[1].finalThought)
            assertEquals(1, restoredDone.messages[1].stances.size)
            assertEquals(1, restoredDone.messages[1].votes.size)
            assertNotNull(restoredDone.summaryCard)
            assertEquals(1, restoredDone.summaryCard!!.agreedItems.size)
            assertEquals(1, restoredDone.summaryCard!!.disputedItems.size)
            assertEquals(1, restoredDone.summaryCard!!.rejectedItems.size)
            assertEquals("采纳多数并推进编码", restoredDone.summaryCard!!.recommendedNextAction)

            val restoredStopped = RoundtableSnapshotCacheLogic.tryReadFinishedSnapshot(h.snapshotCache, tag, fullStoppedRt.roundtableId)
            assertNotNull(restoredStopped)
            assertEquals(fullStoppedRt, restoredStopped)
            assertEquals("STOPPED", restoredStopped!!.status)

            // Large >64KB content round-trip (verifies no DataOutputStream.writeUTF limit) & corrupt-byte guard.
            val hugeContent = "长文评审意见-".repeat(12_000)
            val hugeRt = fullDoneRt.copy(
                roundtableId = "rt_huge_07",
                messages = listOf(fullDoneRt.messages[0].copy(content = hugeContent))
            )
            assertEquals(hugeRt, RoundtableSnapshotCacheLogic.decodeRecordBytes(RoundtableSnapshotCacheLogic.encodeRecordBytes(hugeRt)))
            assertNull(RoundtableSnapshotCacheLogic.decodeRecordBytes("{}".toByteArray(Charsets.UTF_8)))
            assertNull(RoundtableSnapshotCacheLogic.decodeRecordBytes(ByteArray(0)))

            // Mutation invalidation (/interject, /retry, /next, /stop, delete) removes snapshot immediately
            assertTrue(RoundtableSnapshotCacheLogic.invalidate(h.snapshotCache, tag, fullDoneRt.roundtableId))
            assertNull(RoundtableSnapshotCacheLogic.tryReadFinishedSnapshot(h.snapshotCache, tag, fullDoneRt.roundtableId))

            // syncAfterServerFetch purges previous terminal snapshot if server resumed to RUNNING
            assertTrue(RoundtableSnapshotCacheLogic.saveIfFinished(h.snapshotCache, tag, fullDoneRt))
            assertNotNull(RoundtableSnapshotCacheLogic.tryReadFinishedSnapshot(h.snapshotCache, tag, fullDoneRt.roundtableId))
            assertFalse(
                RoundtableSnapshotCacheLogic.syncAfterServerFetch(
                    h.snapshotCache,
                    tag,
                    fullDoneRt.copy(status = "RUNNING")
                )
            )
            assertNull(RoundtableSnapshotCacheLogic.tryReadFinishedSnapshot(h.snapshotCache, tag, fullDoneRt.roundtableId))

            // 4-way SnapshotWriteGuard rejects stale write after crypto shred / key rotation
            val staleGuard = h.snapshotCache.captureWriteGuard(tag)
            h.crypto.cryptoShredRotateKey("wipe_mid_flight")
            assertFalse(RoundtableSnapshotCacheLogic.saveIfFinished(h.snapshotCache, tag, fullDoneRt, writeGuard = staleGuard))
            assertNull(RoundtableSnapshotCacheLogic.tryReadFinishedSnapshot(h.snapshotCache, tag, fullDoneRt.roundtableId))

            // Host privacy toggle noLocalCache prevents writing
            h.hostNoLocalCacheMap["host_rt"] = true
            assertFalse(RoundtableSnapshotCacheLogic.saveIfFinished(h.snapshotCache, tag, fullDoneRt))
            assertNull(RoundtableSnapshotCacheLogic.tryReadFinishedSnapshot(h.snapshotCache, tag, fullDoneRt.roundtableId))
        } finally {
            h.cleanup()
        }
    }

    // =========================================================================
    // 5. SessionRole & AStudio: 2-5min RAM TTL + post-write prefix invalidation
    // =========================================================================

    @Test
    fun sessionRole_andAStudio_ramTtl_andPostWritePrefixInvalidation() {
        val h = TestHarness()
        try {
            val tag = h.hostTag("host_cfg")

            // --- SessionRole ---
            val presetsPayload = SessionRolePresetsPayload(
                presets = listOf(
                    SessionRolePreset("architect", "架构师", "架构师", "indigo", "负责架构设计", true, "prompt_only")
                ),
                colors = listOf("indigo", "sky"),
                cliSupport = mapOf("agy" to "hook")
            )
            val roleDetail = SessionRoleDetail(
                roleId = "architect",
                name = "架构师",
                badge = "架构师",
                color = "indigo",
                prompt = "负责架构设计",
                extraConstraints = "只读输出方案",
                enforcement = "guard_write"
            )
            val matchingSummary = SessionRoleSummary(
                roleId = "architect",
                name = "架构师",
                badge = "架构师",
                color = "indigo",
                enforcement = "guard_write",
                hasExtraConstraints = true
            )
            val mismatchedSummary = matchingSummary.copy(badge = "评审官")

            assertTrue(SessionRoleCacheLogic.storePresets(h.ramCache, tag, presetsPayload))
            assertTrue(SessionRoleCacheLogic.storeRoleDetail(h.ramCache, tag, "conv_a", 101L, roleDetail))
            assertEquals(presetsPayload, SessionRoleCacheLogic.lookupPresets(h.ramCache, tag))
            assertEquals(roleDetail, SessionRoleCacheLogic.lookupRoleDetail(h.ramCache, tag, "conv_a", 101L)?.detail)
            assertTrue(SessionRoleCacheLogic.isDetailConsistentWithSummary(roleDetail, matchingSummary))
            assertFalse(SessionRoleCacheLogic.isDetailConsistentWithSummary(roleDetail, mismatchedSummary))

            // --- AStudio ---
            val modelsPayload = AStudioModelsPayload(
                models = listOf(AStudioModelOption("spark-x2", "Spark X2", "builtin", false, listOf("medium", "high"))),
                permissionModes = listOf(AStudioPermissionMode("auto", "自动")),
                settings = AStudioSessionSettings("spark-x2", "high", "auto")
            )
            val onlineStatus = AStudioStatusSummary(
                configured = true,
                signedIn = true,
                connected = true,
                desktopOnline = true,
                targetDeviceName = "DevPC"
            )
            val offlineStatus = onlineStatus.copy(desktopOnline = false)

            assertTrue(AStudioCacheLogic.storeModels(h.ramCache, tag, "conv_as", modelsPayload))
            assertTrue(AStudioCacheLogic.storeStatus(h.ramCache, tag, onlineStatus))
            assertEquals(modelsPayload, AStudioCacheLogic.lookupModels(h.ramCache, tag, "conv_as"))
            assertEquals(onlineStatus, AStudioCacheLogic.lookupStatus(h.ramCache, tag))

            // Offline status is never cached and evicts stale online status
            assertFalse(AStudioCacheLogic.storeStatus(h.ramCache, tag, offlineStatus))
            assertNull(AStudioCacheLogic.lookupStatus(h.ramCache, tag))

            // Detail & status expire after 2 min; presets & models remain fresh until 5 min
            assertTrue(AStudioCacheLogic.storeStatus(h.ramCache, tag, onlineStatus))
            h.advanceMs(HostMetadataRamCache.TTL_CONFIG_SHORT_MS + 1L)
            assertNull(SessionRoleCacheLogic.lookupRoleDetail(h.ramCache, tag, "conv_a", 101L))
            assertNull(AStudioCacheLogic.lookupStatus(h.ramCache, tag))
            assertNotNull(SessionRoleCacheLogic.lookupPresets(h.ramCache, tag))
            assertNotNull(AStudioCacheLogic.lookupModels(h.ramCache, tag, "conv_as"))

            // Post-write prefix invalidation isolates Role vs AStudio cleanly
            assertTrue(SessionRoleCacheLogic.storeRoleDetail(h.ramCache, tag, "conv_a", 101L, roleDetail))
            assertTrue(SessionRoleCacheLogic.invalidateRoleMetadata(h.ramCache, tag.hostId) >= 2)
            assertNull(SessionRoleCacheLogic.lookupPresets(h.ramCache, tag))
            assertNull(SessionRoleCacheLogic.lookupRoleDetail(h.ramCache, tag, "conv_a", 101L))
            // AStudio models must remain untouched by role invalidation
            assertNotNull(AStudioCacheLogic.lookupModels(h.ramCache, tag, "conv_as"))

            // AStudio write invalidates astudio| prefix only
            assertTrue(SessionRoleCacheLogic.storePresets(h.ramCache, tag, presetsPayload))
            assertTrue(AStudioCacheLogic.invalidateAll(h.ramCache, tag.hostId) >= 1)
            assertNull(AStudioCacheLogic.lookupModels(h.ramCache, tag, "conv_as"))
            assertNotNull(SessionRoleCacheLogic.lookupPresets(h.ramCache, tag))

            // 5-min TTL expiration for presets & models
            assertTrue(AStudioCacheLogic.storeModels(h.ramCache, tag, "conv_as", modelsPayload))
            h.advanceMs(HostMetadataRamCache.TTL_CONFIG_DEFAULT_MS + 1L)
            assertNull(SessionRoleCacheLogic.lookupPresets(h.ramCache, tag))
            assertNull(AStudioCacheLogic.lookupModels(h.ramCache, tag, "conv_as"))
        } finally {
            h.cleanup()
        }
    }

    // =========================================================================
    // 6. T14: Forbidden endpoints (/api/agy/conversations & real-time security endpoints)
    // =========================================================================

    @Test
    fun t14_forbiddenEndpoints_strictlyRejectedAcrossAllCacheLayers() {
        val h = TestHarness()
        try {
            val tag = h.hostTag("host_sec")
            val forbiddenKeys = listOf(
                "/api/agy/conversations",
                "agy/conversations",
                "conversations",
                "conversations_list",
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
                "/ws/pty"
            )
            for (key in forbiddenKeys) {
                assertTrue("must flag forbidden: $key", CacheSensitivityGuard.isForbiddenEndpointOrKey(key))
                assertFalse(
                    "RAM cache must reject forbidden key: $key",
                    h.ramCache.put(tag, key, "blocked", namespace = HostMetadataRamCache.NS_CONFIG)
                )
                assertEquals(
                    "RAM cache get must return Miss for forbidden key: $key",
                    RamCacheLookup.Miss,
                    h.ramCache.get<String>(tag, key, HostMetadataRamCache.NS_CONFIG, allowStale = true)
                )
                assertFalse(
                    "Snapshot cache must reject forbidden key: $key",
                    h.snapshotCache.putUtf8(tag, SnapshotNamespace.ROUNDTABLE_FINISHED, key, "{}")
                )
                assertNull(
                    "Snapshot cache get must return null for forbidden key: $key",
                    h.snapshotCache.get(tag, SnapshotNamespace.ROUNDTABLE_FINISHED, key)
                )
            }
        } finally {
            h.cleanup()
        }
    }

    private fun buildSampleRoundtable(rtId: String, status: String): Wave3AndroidLogic.RoundtableRecord {
        return Wave3AndroidLogic.RoundtableRecord(
            roundtableId = rtId,
            topic = "本地加密缓存架构评估 \"v3.0\"",
            mode = "review",
            status = status,
            roundPhase = if (status == "DONE") "completed" else "formal_vote",
            currentRound = 3,
            maxRounds = 3,
            autoAdvance = true,
            autoConverge = true,
            interjectCount = 1,
            eventSeq = 42L,
            roundTimeoutSec = 180,
            roundDeadlineMs = 0L,
            createdAtMs = 1_750_000_000_000L,
            updatedAtMs = 1_750_000_120_000L,
            schemaVersion = Wave3AndroidLogic.ROUNDTABLE_SCHEMA_VERSION_V3,
            speakQueue = listOf("seat_a", "seat_b"),
            activeSpeakerSeatId = "",
            speakPacingMs = 600L,
            voteProposals = listOf(
                Wave3AndroidLogic.RoundtableVoteProposal("p1", "双桶配额", "按 2:1 分配热预览与大媒体")
            ),
            messageCount = 2,
            latestMessagePreview = "最终结论：采用方案 A",
            noteInterjectCount = 0,
            seats = listOf(
                Wave3AndroidLogic.RoundtableSeat(
                    seatId = "seat_a",
                    wtPid = 1001L,
                    conversationId = "conv_a",
                    shortCode = "#a1b2",
                    alias = "架构师",
                    roleBadge = "架构师",
                    colorSlot = "indigo",
                    provider = "claude",
                    state = "replied",
                    replyCount = 3,
                    speakOrder = 1
                ),
                Wave3AndroidLogic.RoundtableSeat(
                    seatId = "seat_b",
                    wtPid = 1002L,
                    conversationId = "conv_b",
                    shortCode = "#c3d4",
                    alias = "评审官",
                    roleBadge = "评审官",
                    colorSlot = "emerald",
                    provider = "agy",
                    state = "replied",
                    replyCount = 3,
                    speakOrder = 2
                )
            ),
            messages = listOf(
                Wave3AndroidLogic.RoundtableMessage(
                    msgId = "m1",
                    round = 1,
                    seatId = "seat_a",
                    alias = "架构师",
                    roleBadge = "架构师",
                    colorSlot = "indigo",
                    kind = "opinion",
                    content = "建议使用 AES-256-GCM 分块加密。",
                    createdAtMs = 1_750_000_010_000L,
                    structuredSections = Wave3AndroidLogic.RoundtableDebateSections(
                        agrees = listOf("零明文落盘"),
                        disagrees = emptyList(),
                        additions = listOf("4重提交门控")
                    ),
                    speakOrder = 1
                ),
                Wave3AndroidLogic.RoundtableMessage(
                    msgId = "m2",
                    round = 3,
                    seatId = "seat_b",
                    alias = "评审官",
                    roleBadge = "评审官",
                    colorSlot = "emerald",
                    kind = "vote",
                    content = "同意双桶方案。",
                    createdAtMs = 1_750_000_090_000L,
                    speakOrder = 2,
                    stances = listOf(
                        Wave3AndroidLogic.RoundtableStance("seat_a", "support", "安全边界清晰")
                    ),
                    finalThought = "最终结论：采用方案 A",
                    votes = listOf(
                        Wave3AndroidLogic.RoundtableVote("p1", "双桶配额", "approve", "赞成", "容量可控")
                    )
                )
            ),
            summaryCard = Wave3AndroidLogic.RoundtableSummaryCard(
                consensus = listOf("采用 AES-256-GCM 分块加密"),
                divergences = listOf(
                    Wave3AndroidLogic.RoundtableDivergence(
                        point = "默认配额",
                        positions = listOf(Wave3AndroidLogic.RoundtablePosition("架构师", "indigo", "150 MB"))
                    )
                ),
                dissents = listOf(
                    Wave3AndroidLogic.RoundtableDissent("评审官", "emerald", "视频上限", "建议不超过 50 MB")
                ),
                decisionsNeeded = listOf("确认默认配额"),
                recommendedNextAction = "采纳多数并推进编码",
                generatedBy = "vote_tally",
                voteTally = listOf(
                    Wave3AndroidLogic.RoundtableVoteTally(
                        proposalId = "p1",
                        topic = "双桶配额",
                        approveCount = 2,
                        rejectCount = 0,
                        reserveCount = 0,
                        totalVoters = 2,
                        outcome = "agreed",
                        voters = listOf(
                            Wave3AndroidLogic.RoundtableVoterBallot("seat_a", "架构师", "indigo", "approve", "ok"),
                            Wave3AndroidLogic.RoundtableVoterBallot("seat_b", "评审官", "emerald", "approve", "ok")
                        )
                    )
                ),
                agreedItems = listOf(
                    Wave3AndroidLogic.RoundtableVoteTally(
                        proposalId = "p1",
                        topic = "双桶配额",
                        approveCount = 2,
                        totalVoters = 2,
                        outcome = "agreed"
                    )
                ),
                disputedItems = listOf(
                    Wave3AndroidLogic.RoundtableVoteTally(
                        proposalId = "p2",
                        topic = "视频阈值",
                        approveCount = 1,
                        reserveCount = 1,
                        totalVoters = 2,
                        outcome = "disputed",
                        decisionPrompt = "请拍板 50 MB 或 80 MB"
                    )
                ),
                rejectedItems = listOf(
                    Wave3AndroidLogic.RoundtableVoteTally(
                        proposalId = "p3",
                        topic = "明文降级",
                        rejectCount = 2,
                        totalVoters = 2,
                        outcome = "rejected"
                    )
                )
            )
        )
    }
}
