package io.qzz.ifly.agychat.cache

import io.qzz.ifly.agychat.HostTag
import io.qzz.ifly.agychat.data.AgyChatItem
import io.qzz.ifly.agychat.data.AgyChatTool
import io.qzz.ifly.agychat.data.CachedChatTailPayload
import io.qzz.ifly.agychat.data.ChatIncrementalSyncLogic
import io.qzz.ifly.agychat.data.ChatSessionStore
import io.qzz.ifly.agychat.data.ChatSnapshot
import io.qzz.ifly.agychat.data.DiskHydrationGuard
import io.qzz.ifly.agychat.data.OptimisticPromptReconciler
import io.qzz.ifly.agychat.data.RoundtableChatMeta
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
 * Pure-JVM unit tests covering architecture verification matrix T11 / T12 / T14:
 * - Cold-start disk hydration isolation (`hydratedFromDiskCache = true`, `initialized = false`,
 *   `needsStateResync = true`, `createOptimisticPrompt` keeps `baselineKnown = false`)
 * - Incremental `/api/agy/chat?after_seq=&after_id=` anchor rollback for `running` cards
 * - `hasMore` invariant (`incremental && !fullResetRequired` NEVER overwrites local `hasMore`)
 * - `fullResetRequired` full replacement & deep-history (`around_seq`) isolation
 * - 4-way hydration guard (`hostEpoch`, `hostGen`, `keyEpoch`, `isDiskAllowed`, `!initialized`)
 * - End-to-end encrypted `CHAT_TAIL` / `CHAT_HISTORY_PAGE` round-trip & T14 `conversations` block
 *
 * Strictly zero `org.json.*` or Android runtime dependencies.
 */
class ChatIncrementalSyncTest {

    private class SnapshotTestHarness(
        freeBytes: Long = 20L * 1024L * 1024L * 1024L,
        initialNowMs: Long = 1_750_000_000_000L
    ) {
        val rootDir: File = File(
            System.getProperty("java.io.tmpdir"),
            "ift-chat-sync-test-${System.nanoTime()}"
        ).apply { mkdirs() }
        val snapshotDir = File(rootDir, "struct_cache")

        val nowMs = AtomicLong(initialNowMs)
        val activeHostEpoch = AtomicLong(1L)
        val usableBytes = AtomicLong(freeBytes)
        val hostNoLocalCacheMap = ConcurrentHashMap<String, Boolean>()

        val prefs = InMemoryCachePrefsStore()
        val keyProvider = InMemoryCacheKeyProvider()
        val privacyConfig = CachePrivacyConfig(
            prefs = prefs,
            freeBytesProvider = { usableBytes.get() },
            hostNoLocalCacheProvider = { hostNoLocalCacheMap[it] == true }
        )
        val crypto = ChunkedCacheCrypto(keyProvider, privacyConfig)
        val snapshotCache = EncryptedSnapshotCache(
            rootDir = snapshotDir,
            crypto = crypto,
            privacyConfig = privacyConfig,
            currentHostEpochProvider = { activeHostEpoch.get() },
            clockMs = { nowMs.get() }
        )

        init {
            privacyConfig.onDiskShredRequested = { _, _ ->
                snapshotCache.wipeDiskOnly()
            }
        }

        fun hostTag(hostId: String = "host_alpha"): HostTag = HostTag(hostId, activeHostEpoch.get())

        fun cleanup() {
            CachePrivacyConfig.deleteRecursively(rootDir)
        }
    }

    private fun makeItem(
        seq: Int,
        id: String = "msg-$seq",
        role: String = "assistant",
        content: String = "content-$seq",
        status: String = "done",
        createdAt: String = "2026-04-20T12:00:00Z",
        tools: List<AgyChatTool> = emptyList(),
        roundtableMeta: RoundtableChatMeta? = null
    ): AgyChatItem = AgyChatItem(
        seq = seq,
        id = id,
        role = role,
        content = content,
        thinking = "",
        status = status,
        createdAt = createdAt,
        model = "claude-sonnet",
        tools = tools,
        roundtableMeta = roundtableMeta
    )

    private fun makeSnapshot(
        conversationId: String = "claude:conv-1",
        items: List<AgyChatItem>,
        hasMore: Boolean = false,
        incremental: Boolean = false,
        fullResetRequired: Boolean = false,
        type: String = "snapshot",
        title: String = "会话标题"
    ): ChatSnapshot = ChatSnapshot(
        type = type,
        conversationId = conversationId,
        provider = "claude",
        title = title,
        boundPid = 1001L,
        runState = "idle",
        lastSeq = items.maxOfOrNull { it.seq } ?: 0,
        totalCount = items.size,
        hasMore = hasMore,
        items = items,
        incremental = incremental,
        fullResetRequired = fullResetRequired
    )

    private fun makeColdSession(
        hostId: String = "host_alpha",
        conversationId: String = "claude:conv-1"
    ): ChatSessionStore.WarmSession = ChatSessionStore.WarmSession(
        hostId = hostId,
        key = "$hostId::conv:$conversationId"
    ).apply {
        this.conversationId = conversationId
        this.boundPid = 1001L
        this.title = ""
        this.initialized = false
        this.hydratedFromDiskCache = false
        this.needsStateResync = false
    }

    // =========================================================================
    // 1. Cold-start disk hydration isolation + Optimistic prompt baselineKnown=false
    // =========================================================================

    @Test
    fun t12_diskHydrationKeepsUninitializedAndOptimisticBaselineUnknown() {
        val hostId = "host_alpha"
        val tag = HostTag(hostId, 7L)
        val guard = DiskHydrationGuard(hostTag = tag, keyEpoch = 2, hostGen = 1L)
        val session = makeColdSession(hostId = hostId, conversationId = "claude:conv-cold")
        val cachedPayload = CachedChatTailPayload(
            conversationId = "claude:conv-cold",
            title = "缓存恢复的会话标题",
            hasMore = true,
            items = listOf(
                makeItem(10, role = "user", content = "你好"),
                makeItem(11, role = "assistant", content = "历史回复")
            ),
            provider = "claude"
        )

        val applied = ChatIncrementalSyncLogic.applyDiskHydration(
            session = session,
            payload = cachedPayload,
            guard = guard,
            currentHostId = hostId,
            currentHostEpoch = 7L,
            currentHostGen = 1L,
            currentKeyEpoch = 2,
            isDiskAllowed = true
        )

        assertTrue("disk hydration should succeed when all guards match", applied)
        assertTrue("hydratedFromDiskCache must be true", session.hydratedFromDiskCache)
        assertFalse("initialized MUST remain false after disk hydration", session.initialized)
        assertTrue("needsStateResync MUST be true after disk hydration", session.needsStateResync)
        assertEquals("缓存恢复的会话标题", session.title)
        assertTrue(session.hasMore)
        assertEquals(2, session.items.size)
        assertEquals("idle", session.runState)
        assertEquals(0L, session.authoritativeSnapshotSeq)

        // Sending an optimistic prompt while hydratedFromDiskCache=true MUST keep baselineKnown=false.
        val opt = ChatIncrementalSyncLogic.createOptimisticPrompt(session, "继续帮我查一下", steer = false)
        assertFalse("baselineKnown MUST be false when !initialized / hydratedFromDiskCache", opt.baselineKnown)
        assertEquals(-1, opt.baselineLastSeq)

        // Once authoritative network snapshot arrives, baselineKnown becomes true for subsequent prompts.
        val netSnap = makeSnapshot(
            conversationId = "claude:conv-cold",
            items = listOf(
                makeItem(10, role = "user", content = "你好"),
                makeItem(11, role = "assistant", content = "历史回复"),
                makeItem(12, role = "user", content = "继续帮我查一下")
            ),
            hasMore = true,
            incremental = false,
            fullResetRequired = false
        )
        ChatIncrementalSyncLogic.applyNetworkSnapshotItems(session, netSnap)
        assertTrue(session.initialized)
        assertFalse(session.hydratedFromDiskCache)
        assertFalse(session.needsStateResync)

        // Reconciler matches the pre-init optimistic prompt cleanly without losing it.
        val prompts = mutableListOf(opt.apply { status = "sent" })
        OptimisticPromptReconciler.reconcile(
            prompts = prompts,
            items = session.items,
            runState = "running",
            nowMs = opt.createdAt + 2_000L,
            reconcileDelayMs = 12_000L,
            runningGraceMs = 22_000L,
            parseIsoUtcMillis = { opt.createdAt + 500L }
        )
        assertTrue("pre-init optimistic prompt should reconcile once authoritative item arrives", prompts.isEmpty())

        val postInitOpt = ChatIncrementalSyncLogic.createOptimisticPrompt(session, "第二条消息", steer = false)
        assertTrue("initialized session must have baselineKnown=true", postInitOpt.baselineKnown)
        assertEquals(12, postInitOpt.baselineLastSeq)
    }

    // =========================================================================
    // 2. hasMore iron rule on incremental responses
    // =========================================================================

    @Test
    fun t12_incrementalResponseWithHasMoreFalseNeverOverwritesLocalHasMoreTrue() {
        assertTrue(
            "incremental=true && !fullResetRequired must preserve existing hasMore=true",
            ChatIncrementalSyncLogic.resolveMergedHasMore(
                existingHasMore = true,
                respHasMore = false,
                incremental = true,
                fullResetRequired = false
            )
        )
        assertFalse(
            "incremental=true && !fullResetRequired must preserve existing hasMore=false",
            ChatIncrementalSyncLogic.resolveMergedHasMore(
                existingHasMore = false,
                respHasMore = true,
                incremental = true,
                fullResetRequired = false
            )
        )

        val session = makeColdSession()
        session.items.addAll(listOf(makeItem(20), makeItem(21)))
        session.hasMore = true
        session.initialized = false
        session.hydratedFromDiskCache = true
        session.needsStateResync = true

        // Server sliceChatItemsAfterAnchor always returns has_more=false when incremental=true!
        val deltaSnap = makeSnapshot(
            items = listOf(makeItem(22, content = "delta-22")),
            hasMore = false,
            incremental = true,
            fullResetRequired = false
        )
        val isInc = ChatIncrementalSyncLogic.applyNetworkSnapshotItems(session, deltaSnap)

        assertTrue("verified incremental response should return isIncremental=true", isInc)
        assertTrue("local session.hasMore=true MUST NOT be overwritten by incremental has_more=false", session.hasMore)
        assertTrue(session.initialized)
        assertFalse(session.hydratedFromDiskCache)
        assertFalse(session.needsStateResync)
        assertEquals(listOf(20, 21, 22), session.items.map { it.seq })
    }

    // =========================================================================
    // 3. fullResetRequired replaces items & hasMore; deep-history isolation
    // =========================================================================

    @Test
    fun t12_fullResetRequiredReplacesItemsAndHasMoreAndProtectsDeepHistory() {
        val session = makeColdSession()
        session.items.addAll(listOf(makeItem(1, content = "stale-1"), makeItem(2, content = "stale-2")))
        session.hasMore = true
        session.initialized = false
        session.hydratedFromDiskCache = true
        session.needsStateResync = true

        val resetSnap = makeSnapshot(
            items = listOf(makeItem(100, content = "fresh-100"), makeItem(101, content = "fresh-101")),
            hasMore = false,
            incremental = false,
            fullResetRequired = true
        )
        val isInc = ChatIncrementalSyncLogic.applyNetworkSnapshotItems(session, resetSnap)

        assertFalse("fullResetRequired must trigger full replacement (isIncremental=false)", isInc)
        assertFalse("fullResetRequired must replace session.hasMore with resp.hasMore", session.hasMore)
        assertEquals(listOf(100, 101), session.items.map { it.seq })
        assertTrue(session.initialized)
        assertFalse(session.hydratedFromDiskCache)
        assertFalse(session.needsStateResync)

        // Deep history window (around_seq with hasMoreNewer=true) must NOT be clobbered by live WS tail/snapshot.
        session.historyWindowMode = "around_seq"
        session.historyAnchorSeq = 50
        session.historyHasMoreNewer = true
        session.items.clear()
        session.items.addAll(listOf(makeItem(49), makeItem(50), makeItem(51)))
        session.hasMore = true

        val liveSnap = makeSnapshot(
            items = listOf(makeItem(200), makeItem(201)),
            hasMore = false,
            incremental = false,
            fullResetRequired = false
        )
        ChatIncrementalSyncLogic.applyNetworkSnapshotItems(session, liveSnap)
        assertEquals("around_seq deep-history items must stay untouched", listOf(49, 50, 51), session.items.map { it.seq })
    }

    // =========================================================================
    // 4. Running-card anchor rollback & in-place incremental merge
    // =========================================================================

    @Test
    fun t12_runningCardAnchorRollbackAndInPlaceIncrementalMerge() {
        // Dense seqs: earliest running card at seq=12 (before done card seq=13) -> anchor at min(12-1, 13) = 11.
        val denseItems = listOf(
            makeItem(10, id = "m10", role = "user", status = "done"),
            makeItem(11, id = "m11", role = "assistant", status = "done"),
            makeItem(12, id = "m12", role = "tool", status = "running"),
            makeItem(13, id = "m13", role = "assistant", status = "done")
        )
        val denseAnchor = ChatIncrementalSyncLogic.computeIncrementalSyncAnchor(denseItems)
        assertNotNull(denseAnchor)
        assertEquals(11L, denseAnchor!!.afterSeq)
        assertEquals("m11", denseAnchor.afterId)

        // Multiple running cards (11 and 13) -> rolls back before earliest running (11 - 1 = 10).
        val multiRunning = listOf(
            makeItem(10, id = "m10", status = "done"),
            makeItem(11, id = "m11", status = "running"),
            makeItem(12, id = "m12", status = "done"),
            makeItem(13, id = "m13", status = "running"),
            makeItem(14, id = "m14", status = "done")
        )
        val multiAnchor = ChatIncrementalSyncLogic.computeIncrementalSyncAnchor(multiRunning)
        assertNotNull(multiAnchor)
        assertEquals(10L, multiAnchor!!.afterSeq)
        assertEquals("m10", multiAnchor.afterId)

        // Tool-level running status inside an item also triggers rollback.
        val toolRunningItems = listOf(
            makeItem(20, id = "m20", status = "done"),
            makeItem(
                21,
                id = "m21",
                role = "tool",
                status = "done",
                tools = listOf(AgyChatTool("run_command", "build", "", "", null, "running"))
            ),
            makeItem(22, id = "m22", status = "done")
        )
        val toolAnchor = ChatIncrementalSyncLogic.computeIncrementalSyncAnchor(toolRunningItems)
        assertNotNull(toolAnchor)
        assertEquals(20L, toolAnchor!!.afterSeq)
        assertEquals("m20", toolAnchor.afterId)

        // Sparse seqs (10, 12(running), 14): 11 does not exist in visible items -> anchor on nearest predecessor 10
        // so server sliceChatItemsAfterAnchor finds (10, "m10") without falsely triggering full_reset_required.
        val sparseItems = listOf(
            makeItem(10, id = "m10", status = "done"),
            makeItem(12, id = "m12", status = "running"),
            makeItem(14, id = "m14", status = "done")
        )
        val sparseAnchor = ChatIncrementalSyncLogic.computeIncrementalSyncAnchor(sparseItems)
        assertNotNull(sparseAnchor)
        assertEquals(10L, sparseAnchor!!.afterSeq)
        assertEquals("m10", sparseAnchor.afterId)

        // Running card at index 0 (no predecessor in local window) -> empty afterId fails closed to full reset.
        val firstRunning = listOf(
            makeItem(12, id = "m12", status = "running"),
            makeItem(13, id = "m13", status = "done")
        )
        val firstAnchor = ChatIncrementalSyncLogic.computeIncrementalSyncAnchor(firstRunning)
        assertNotNull(firstAnchor)
        assertEquals(11L, firstAnchor!!.afterSeq)
        assertEquals("", firstAnchor.afterId)

        // No running cards -> anchor on last item.
        val allDone = listOf(
            makeItem(10, id = "m10", status = "done"),
            makeItem(11, id = "m11", status = "done"),
            makeItem(12, id = "m12", status = "done")
        )
        val doneAnchor = ChatIncrementalSyncLogic.computeIncrementalSyncAnchor(allDone)
        assertNotNull(doneAnchor)
        assertEquals(12L, doneAnchor!!.afterSeq)
        assertEquals("m12", doneAnchor.afterId)

        // AStudio provider always forces full tail reset -> anchor returns null.
        assertNull(ChatIncrementalSyncLogic.computeIncrementalSyncAnchor(allDone, provider = "astudio"))

        // Incremental merge: updates seq=12 running -> done in-place and appends seq=14, 15 without duplicates.
        val delta = listOf(
            makeItem(12, id = "m12", role = "tool", content = "tool-done", status = "done"),
            makeItem(13, id = "m13", role = "assistant", content = "content-13", status = "done"),
            makeItem(14, id = "m14", role = "user", content = "followup", status = "done"),
            makeItem(15, id = "m15", role = "assistant", content = "final-answer", status = "done")
        )
        val merged = ChatIncrementalSyncLogic.mergeIncrementalChatItems(denseItems, delta)
        assertEquals(listOf(10, 11, 12, 13, 14, 15), merged.map { it.seq })
        assertEquals(listOf("m10", "m11", "m12", "m13", "m14", "m15"), merged.map { it.id })
        assertEquals("done", merged[2].status)
        assertEquals("tool-done", merged[2].content)
        assertEquals("final-answer", merged[5].content)
    }

    // =========================================================================
    // 5. 4-Way Guard blocks stale async disk hydration callbacks
    // =========================================================================

    @Test
    fun t12_fourWayHydrationGuardBlocksAllStaleCallbacks() {
        val hostId = "host_alpha"
        val tag = HostTag(hostId, 10L)
        val guard = DiskHydrationGuard(hostTag = tag, keyEpoch = 3, hostGen = 5L)
        val payload = CachedChatTailPayload(
            conversationId = "claude:conv-guard",
            title = "标题",
            hasMore = true,
            items = listOf(makeItem(1), makeItem(2))
        )

        // 1) hostEpoch changed (host switched)
        val s1 = makeColdSession(hostId, "claude:conv-guard")
        assertFalse(
            ChatIncrementalSyncLogic.applyDiskHydration(
                session = s1, payload = payload, guard = guard,
                currentHostId = hostId, currentHostEpoch = 11L,
                currentHostGen = 5L, currentKeyEpoch = 3, isDiskAllowed = true
            )
        )
        assertTrue(s1.items.isEmpty())
        assertFalse(s1.hydratedFromDiskCache)

        // 2) hostGen changed (host cache cleared / noLocalCache toggled)
        val s2 = makeColdSession(hostId, "claude:conv-guard")
        assertFalse(
            ChatIncrementalSyncLogic.applyDiskHydration(
                session = s2, payload = payload, guard = guard,
                currentHostId = hostId, currentHostEpoch = 10L,
                currentHostGen = 6L, currentKeyEpoch = 3, isDiskAllowed = true
            )
        )
        assertTrue(s2.items.isEmpty())

        // 3) keyEpoch changed (crypto-shred wipe occurred while reading)
        val s3 = makeColdSession(hostId, "claude:conv-guard")
        assertFalse(
            ChatIncrementalSyncLogic.applyDiskHydration(
                session = s3, payload = payload, guard = guard,
                currentHostId = hostId, currentHostEpoch = 10L,
                currentHostGen = 5L, currentKeyEpoch = 4, isDiskAllowed = true
            )
        )
        assertTrue(s3.items.isEmpty())

        // 4) isDiskAllowed flipped false (mode switched to MEMORY_ONLY / DISABLED or noLocalCache)
        val s4 = makeColdSession(hostId, "claude:conv-guard")
        assertFalse(
            ChatIncrementalSyncLogic.applyDiskHydration(
                session = s4, payload = payload, guard = guard,
                currentHostId = hostId, currentHostEpoch = 10L,
                currentHostGen = 5L, currentKeyEpoch = 3, isDiskAllowed = false
            )
        )
        assertTrue(s4.items.isEmpty())

        // 5) Session already network-initialized before disk callback returned
        val s5 = makeColdSession(hostId, "claude:conv-guard").apply {
            initialized = true
            items.add(makeItem(99, content = "authoritative-live"))
        }
        assertFalse(
            ChatIncrementalSyncLogic.applyDiskHydration(
                session = s5, payload = payload, guard = guard,
                currentHostId = hostId, currentHostEpoch = 10L,
                currentHostGen = 5L, currentKeyEpoch = 3, isDiskAllowed = true
            )
        )
        assertEquals(listOf(99), s5.items.map { it.seq })
        assertFalse(s5.hydratedFromDiskCache)

        // 6) Active hostId changed even if epoch matched
        val s6 = makeColdSession(hostId, "claude:conv-guard")
        assertFalse(
            ChatIncrementalSyncLogic.applyDiskHydration(
                session = s6, payload = payload, guard = guard,
                currentHostId = "host_beta", currentHostEpoch = 10L,
                currentHostGen = 5L, currentKeyEpoch = 3, isDiskAllowed = true
            )
        )
        assertTrue(s6.items.isEmpty())
    }

    // =========================================================================
    // 6. Encrypted CHAT_TAIL & CHAT_HISTORY_PAGE round-trip + T14 red line
    // =========================================================================

    @Test
    fun t11_t12_t14_encryptedTailAndHistoryPageRoundTripAndConversationsRedLine() {
        val h = SnapshotTestHarness()
        try {
            val tag = h.hostTag("host_alpha")
            val longContent = "L".repeat(80_000) // > 64KB verifies no DataOutputStream.writeUTF limit crash
            val items50 = (1..50).map { seq ->
                makeItem(
                    seq = seq,
                    id = "id-$seq",
                    role = if (seq % 2 == 1) "user" else "assistant",
                    content = if (seq == 50) longContent else "消息内容-$seq",
                    status = "done",
                    tools = if (seq == 48) {
                        listOf(
                            AgyChatTool(
                                name = "shell",
                                summary = "go test",
                                argsPreview = "go test ./...",
                                outputPreview = "PASS",
                                exitCode = 0,
                                status = "done"
                            )
                        )
                    } else emptyList(),
                    roundtableMeta = if (seq == 49) {
                        RoundtableChatMeta(
                            roundtableId = "rt-1",
                            topic = "缓存方案评审",
                            round = 2,
                            maxRounds = 3,
                            phaseLabel = "交叉互评",
                            seatId = "seat-arch",
                            kind = "reply",
                            summary = "同意增量锚点设计",
                            collapsedByDefault = true
                        )
                    } else null
                )
            }

            // Persist 50 items with hasMore=false -> codec trims to last 40 and flips persisted hasMore=true!
            val writeGuard = h.snapshotCache.captureWriteGuard(tag)
            val saved = ChatIncrementalSyncLogic.persistTailSnapshot(
                cache = h.snapshotCache,
                hostTag = tag,
                payload = CachedChatTailPayload(
                    conversationId = "claude:conv-rt",
                    title = "加密尾窗测试",
                    hasMore = false,
                    items = items50,
                    provider = "claude"
                ),
                writeGuard = writeGuard
            )
            assertTrue("encrypted CHAT_TAIL persist must succeed", saved)

            val restored = ChatIncrementalSyncLogic.readTailSnapshot(
                cache = h.snapshotCache,
                hostTag = tag,
                conversationId = "claude:conv-rt"
            )
            assertNotNull("encrypted CHAT_TAIL read must succeed", restored)
            assertEquals("claude:conv-rt", restored!!.conversationId)
            assertEquals("加密尾窗测试", restored.title)
            assertEquals("claude", restored.provider)
            assertEquals(ChatIncrementalSyncLogic.MAX_PERSISTED_TAIL_ITEMS, restored.items.size)
            assertEquals(11, restored.items.first().seq)
            assertEquals(50, restored.items.last().seq)
            assertTrue("trimming 50 -> 40 items must set persisted hasMore=true", restored.hasMore)
            assertEquals(longContent, restored.items.last().content)

            val toolItem = restored.items.first { it.seq == 48 }
            assertEquals(1, toolItem.tools.size)
            assertEquals("shell", toolItem.tools[0].name)
            assertEquals(0, toolItem.tools[0].exitCode)

            val rtItem = restored.items.first { it.seq == 49 }
            assertNotNull(rtItem.roundtableMeta)
            assertEquals("rt-1", rtItem.roundtableMeta!!.roundtableId)
            assertEquals("缓存方案评审", rtItem.roundtableMeta!!.topic)

            // Immutable history page round-trip (completed page succeeds; running or astudio rejected).
            val pageSaved = ChatIncrementalSyncLogic.persistHistoryPage(
                cache = h.snapshotCache,
                hostTag = tag,
                conversationId = "claude:conv-rt",
                beforeSeq = 11,
                limit = 25,
                items = items50.take(10),
                hasMore = false
            )
            assertTrue(pageSaved)
            val pageRead = ChatIncrementalSyncLogic.readHistoryPage(
                cache = h.snapshotCache,
                hostTag = tag,
                conversationId = "claude:conv-rt",
                beforeSeq = 11,
                limit = 25
            )
            assertNotNull(pageRead)
            assertEquals(10, pageRead!!.items.size)
            assertFalse(pageRead.hasMore)

            assertFalse(
                "history page with running item must NOT be cached",
                ChatIncrementalSyncLogic.persistHistoryPage(
                    cache = h.snapshotCache,
                    hostTag = tag,
                    conversationId = "claude:conv-rt",
                    beforeSeq = 11,
                    limit = 25,
                    items = listOf(makeItem(5, status = "running")),
                    hasMore = false
                )
            )
            assertFalse(
                "astudio history page must NOT be cached",
                ChatIncrementalSyncLogic.persistHistoryPage(
                    cache = h.snapshotCache,
                    hostTag = tag,
                    conversationId = "astudio:conv-as",
                    beforeSeq = 11,
                    limit = 25,
                    items = listOf(makeItem(5, status = "done")),
                    hasMore = false
                )
            )

            // Privacy mode DISABLED shreds disk and blocks subsequent reads/writes.
            h.privacyConfig.switchModeWithCleanup(
                newMode = CachePrivacyMode.DISABLED,
                crypto = h.crypto,
                snapshotCache = h.snapshotCache
            )
            assertNull(ChatIncrementalSyncLogic.readTailSnapshot(h.snapshotCache, tag, "claude:conv-rt"))

            // T14 hard red line: GET /api/agy/conversations MUST NEVER enter EncryptedSnapshotCache.
            h.privacyConfig.setMode(CachePrivacyMode.ENCRYPTED_DISK)
            assertTrue(EncryptedSnapshotCache.isForbiddenSnapshotKey("/api/agy/conversations"))
            assertTrue(EncryptedSnapshotCache.isForbiddenSnapshotKey("conversations"))
            assertFalse(
                h.snapshotCache.putUtf8(tag, SnapshotNamespace.CHAT_TAIL, "/api/agy/conversations", "{}")
            )
            assertNull(
                h.snapshotCache.get(tag, SnapshotNamespace.CHAT_TAIL, "/api/agy/conversations")
            )
        } finally {
            h.cleanup()
        }
    }
}
