package io.qzz.ifly.agychat.cache

import io.qzz.ifly.agychat.ChatImageCacheLogic
import io.qzz.ifly.agychat.FilePreviewCacheLogic
import io.qzz.ifly.agychat.HostTag
import io.qzz.ifly.agychat.InlineAudioCacheLogic
import io.qzz.ifly.agychat.SessionFilesCacheLogic
import io.qzz.ifly.agychat.data.ConditionalFileResult
import io.qzz.ifly.agychat.data.SessionFileCounts
import io.qzz.ifly.agychat.data.SessionFileItem
import io.qzz.ifly.agychat.data.SessionFilesResponse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File
import java.util.concurrent.atomic.AtomicLong

/**
 * Pure-JVM unit tests for Track B2 Worker 1 (media & file preview cache integration):
 * - [ChatImageCacheLogic]: L1 sizing, resolution-bucket key isolation, X-iFlyTerm-Thumb routing
 * - [FilePreviewCacheLogic]: SWR 304/200/403-404 decisions, anti-truncation ORIG gate
 * - [InlineAudioCacheLogic]: zero-plaintext source planning & stop-hook host matching
 * - [SessionFilesCacheLogic]: page-0 guard, pure-JVM binary codec, encrypted snapshot round-trip,
 *   and `mtime_ms` reverse-calibration against [LocalContentCache]
 *
 * Strictly zero `org.json.*` or Android runtime dependencies.
 */
class B2MediaPreviewCacheLogicTest {

    @get:Rule
    val tempFolder = TemporaryFolder()

    private class TestClock(initial: Long = 1_700_000_000_000L) {
        val now = AtomicLong(initial)
        fun get(): Long = now.get()
        fun advance(deltaMs: Long) {
            now.addAndGet(deltaMs)
        }
    }

    private fun newCacheStack(
        clock: TestClock = TestClock(),
        activeEpoch: AtomicLong = AtomicLong(1L),
        noCacheHosts: Set<String> = emptySet()
    ): Triple<ChunkedCacheCrypto, LocalContentCache, EncryptedSnapshotCache> {
        val prefs = InMemoryCachePrefsStore()
        val privacy = CachePrivacyConfig(
            prefs = prefs,
            freeBytesProvider = { 10L * 1024L * 1024L * 1024L }, // 10 GiB -> 5% cap = 512 MiB
            hostNoLocalCacheProvider = { it in noCacheHosts }
        )
        val crypto = ChunkedCacheCrypto(
            keyProvider = InMemoryCacheKeyProvider(),
            recoveryListener = privacy
        )
        val contentRoot = File(tempFolder.newFolder("preview_cache_root"), "preview_cache")
        val structRoot = File(tempFolder.newFolder("struct_cache_root"), "struct_cache")
        val contentCache = LocalContentCache(
            rootDir = contentRoot,
            crypto = crypto,
            privacyConfig = privacy,
            currentHostEpochProvider = { activeEpoch.get() },
            clockMs = { clock.get() }
        )
        val snapshotCache = EncryptedSnapshotCache(
            rootDir = structRoot,
            crypto = crypto,
            privacyConfig = privacy,
            currentHostEpochProvider = { activeEpoch.get() },
            clockMs = { clock.get() }
        )
        return Triple(crypto, contentCache, snapshotCache)
    }

    // -------------------------------------------------------------------------
    // 1. ChatImageCacheLogic: L1 budget, resolution bucket isolation, thumb header guard
    // -------------------------------------------------------------------------

    @Test
    fun chatImage_l1BudgetClampedBetween4MiBAnd16MiB() {
        assertEquals(
            ChatImageCacheLogic.MIN_L1_THUMB_CACHE_BYTES,
            ChatImageCacheLogic.computeL1ThumbCacheBudgetBytes(0L)
        )
        assertEquals(
            ChatImageCacheLogic.MIN_L1_THUMB_CACHE_BYTES,
            ChatImageCacheLogic.computeL1ThumbCacheBudgetBytes(24L * 1024L * 1024L)
        )
        // 120 MiB heap -> 1/12 = 10 MiB
        assertEquals(
            10 * 1024 * 1024,
            ChatImageCacheLogic.computeL1ThumbCacheBudgetBytes(120L * 1024L * 1024L)
        )
        // 512 MiB heap -> capped at 16 MiB
        assertEquals(
            ChatImageCacheLogic.MAX_L1_THUMB_CACHE_BYTES,
            ChatImageCacheLogic.computeL1ThumbCacheBudgetBytes(512L * 1024L * 1024L)
        )
    }

    @Test
    fun chatImage_l1KeyIsolatesResolutionBucketsPreventingLowResPollution() {
        val k144 = ChatImageCacheLogic.buildThumbCacheKey("hostA", "/img/photo.png", 144)
        val k360 = ChatImageCacheLogic.buildThumbCacheKey("hostA", "/img/photo.png", 360)
        val k420 = ChatImageCacheLogic.buildThumbCacheKey("hostA", "/img/photo.png", 420)
        val k480 = ChatImageCacheLogic.buildThumbCacheKey("hostA", "/img/photo.png", 480)
        val kOtherHost = ChatImageCacheLogic.buildThumbCacheKey("hostB", "/img/photo.png", 420)

        assertEquals("hostA|/img/photo.png|144", k144)
        assertEquals("hostA|/img/photo.png|360", k360)
        assertEquals("hostA|/img/photo.png|420", k420)
        assertEquals("hostA|/img/photo.png|480", k480)

        assertNotEquals(k144, k360)
        assertNotEquals(k144, k420)
        assertNotEquals(k360, k420)
        assertNotEquals(k420, k480)
        assertNotEquals(k420, kOtherHost)
    }

    @Test
    fun chatImage_thumbVariantSelectionAndResponseHeaderRouting() {
        assertEquals(CacheVariant.THUMB_144, ChatImageCacheLogic.selectPreferredThumbVariant(120))
        assertEquals(CacheVariant.THUMB_144, ChatImageCacheLogic.selectPreferredThumbVariant(144))
        assertEquals(CacheVariant.THUMB_360, ChatImageCacheLogic.selectPreferredThumbVariant(360))
        assertEquals(CacheVariant.THUMB_480, ChatImageCacheLogic.selectPreferredThumbVariant(420))
        assertEquals(CacheVariant.THUMB_480, ChatImageCacheLogic.selectPreferredThumbVariant(480))

        // Matching X-iFlyTerm-Thumb routes to requested THUMB_* bucket.
        assertEquals(
            CacheVariant.THUMB_360,
            ChatImageCacheLogic.resolveStorageVariantForThumbResponse(CacheVariant.THUMB_360, 360)
        )
        // Missing X-iFlyTerm-Thumb (0) means server passed through original -> route to ORIG, NEVER THUMB_*.
        assertEquals(
            CacheVariant.ORIG,
            ChatImageCacheLogic.resolveStorageVariantForThumbResponse(CacheVariant.THUMB_360, 0)
        )
        // Invalid unknown thumb header -> reject (null).
        assertNull(
            ChatImageCacheLogic.resolveStorageVariantForThumbResponse(CacheVariant.THUMB_360, 999)
        )
    }

    @Test
    fun chatImage_localContentCacheRejectsThumbWithoutMatchingHeaderAndReusesOrigFirst() {
        val (_, contentCache, _) = newCacheStack()
        val hostTag = HostTag("h1", 1L)
        val path = "/work/demo.png"
        val payload = ByteArray(1024) { (it % 251).toByte() }

        // Missing X-iFlyTerm-Thumb MUST be rejected when requireThumbHeaderForThumbVariant=true.
        val rejected = contentCache.putBytes(
            hostTag = hostTag,
            remotePath = path,
            bytes = payload,
            variant = CacheVariant.THUMB_360,
            responseThumbPx = null,
            requireThumbHeaderForThumbVariant = true
        )
        assertTrue(rejected is CachePutResult.Rejected)

        // Matching header stores into THUMB_360.
        val storedThumb = contentCache.putBytes(
            hostTag = hostTag,
            remotePath = path,
            bytes = payload,
            variant = CacheVariant.THUMB_360,
            responseThumbPx = 360,
            requireThumbHeaderForThumbVariant = true
        )
        assertTrue(storedThumb is CachePutResult.Stored)

        // Once ORIG is cached, lookupBestForThumbnail MUST prefer ORIG (zero network reuse).
        val origBytes = ByteArray(4096) { 0x42 }
        val storedOrig = contentCache.putBytes(
            hostTag = hostTag,
            remotePath = path,
            bytes = origBytes,
            variant = CacheVariant.ORIG,
            etag = "\"v1-orig\""
        )
        assertTrue(storedOrig is CachePutResult.Stored)

        val best = contentCache.lookupBestForThumbnail(hostTag, path, CacheVariant.THUMB_360)
        assertTrue(best is CacheLookupResult.Hit)
        assertEquals(CacheVariant.ORIG, (best as CacheLookupResult.Hit).entry.variant)
    }

    // -------------------------------------------------------------------------
    // 2. FilePreviewCacheLogic: anti-truncation ORIG gate & SWR 304/200/403-404
    // -------------------------------------------------------------------------

    @Test
    fun filePreview_truncatedTextAndNoCacheStrictlyRejectedFromOrig() {
        // >1MB truncated text preview MUST NEVER persist into ORIG.
        assertFalse(
            FilePreviewCacheLogic.shouldPersistOrig(
                truncated = true,
                noCache = false,
                contentLength = 2L * 1024L * 1024L,
                writtenBytes = 1024L * 1024L
            )
        )
        // X-iFlyTerm-No-Cache MUST NEVER persist into ORIG.
        assertFalse(
            FilePreviewCacheLogic.shouldPersistOrig(
                truncated = false,
                noCache = true,
                contentLength = 4096L,
                writtenBytes = 4096L
            )
        )
        // Content-Length mismatch MUST NEVER persist into ORIG.
        assertFalse(
            FilePreviewCacheLogic.shouldPersistOrig(
                truncated = false,
                noCache = false,
                contentLength = 8192L,
                writtenBytes = 4096L
            )
        )
        // >50MB video exceeds max disk entry -> rejected.
        assertFalse(
            FilePreviewCacheLogic.shouldPersistOrig(
                truncated = false,
                noCache = false,
                contentLength = 60L * 1024L * 1024L,
                writtenBytes = 60L * 1024L * 1024L
            )
        )
        // Complete normal file -> allowed.
        assertTrue(
            FilePreviewCacheLogic.shouldPersistOrig(
                truncated = false,
                noCache = false,
                contentLength = 2048L,
                writtenBytes = 2048L
            )
        )
    }

    @Test
    fun filePreview_initialLoadAndSwr304_200_403_404Decisions() {
        val clock = TestClock()
        val (_, contentCache, _) = newCacheStack(clock = clock)
        val hostTag = HostTag("h1", 1L)
        val textPath = "/repo/README.md"

        // Miss -> FETCH_FROM_NETWORK
        assertEquals(
            FilePreviewCacheLogic.InitialLoadAction.FETCH_FROM_NETWORK,
            FilePreviewCacheLogic.decideInitialLoad(CacheLookupResult.Miss, forceRefresh = false)
        )

        contentCache.putBytes(
            hostTag = hostTag,
            remotePath = textPath,
            bytes = "# Hello".toByteArray(),
            variant = CacheVariant.ORIG,
            etag = "\"v1-1\"",
            remoteMtimeMs = 1000L
        )

        // Within 60s active text window -> fresh -> zero network instant open.
        val freshHit = contentCache.lookup(hostTag, textPath, CacheVariant.ORIG)
        assertEquals(
            FilePreviewCacheLogic.InitialLoadAction.SHOW_FRESH_CACHE_NO_NET,
            FilePreviewCacheLogic.decideInitialLoad(freshHit, forceRefresh = false)
        )
        // Manual force refresh bypasses freshness window.
        assertEquals(
            FilePreviewCacheLogic.InitialLoadAction.FETCH_FROM_NETWORK,
            FilePreviewCacheLogic.decideInitialLoad(freshHit, forceRefresh = true)
        )

        // Advance past 60s active text freshness window -> stale -> SWR open + revalidate.
        clock.advance(65_000L)
        val staleHit = contentCache.lookup(hostTag, textPath, CacheVariant.ORIG)
        assertEquals(
            FilePreviewCacheLogic.InitialLoadAction.SHOW_STALE_CACHE_AND_REVALIDATE,
            FilePreviewCacheLogic.decideInitialLoad(staleHit, forceRefresh = false)
        )

        // SWR outcome matrix: 304 / 200 (SWR vs manual) / 403 / 404 / Error.
        assertEquals(
            FilePreviewCacheLogic.SwrRevalidateAction.SILENT_MARK_VERIFIED,
            FilePreviewCacheLogic.decideSwrOutcome(
                ConditionalFileResult.NotModified("\"v1-1\"", 1000L),
                isManualRefresh = false
            )
        )
        val ok200 = ConditionalFileResult.Ok(
            etag = "\"v1-2\"",
            mtimeMs = 2000L,
            noCache = false,
            thumbPx = 0,
            contentType = "text/markdown",
            contentLength = 12L,
            writtenBytes = 12L,
            truncated = false
        )
        assertEquals(
            FilePreviewCacheLogic.SwrRevalidateAction.SHOW_UPDATE_BANNER,
            FilePreviewCacheLogic.decideSwrOutcome(ok200, isManualRefresh = false)
        )
        assertEquals(
            FilePreviewCacheLogic.SwrRevalidateAction.APPLY_IMMEDIATELY,
            FilePreviewCacheLogic.decideSwrOutcome(ok200, isManualRefresh = true)
        )
        assertEquals(
            FilePreviewCacheLogic.SwrRevalidateAction.EVICT_AND_SHOW_GONE,
            FilePreviewCacheLogic.decideSwrOutcome(
                ConditionalFileResult.GoneOrForbidden(404, "not found"),
                isManualRefresh = false
            )
        )
        assertEquals(
            FilePreviewCacheLogic.SwrRevalidateAction.EVICT_AND_SHOW_GONE,
            FilePreviewCacheLogic.decideSwrOutcome(
                ConditionalFileResult.GoneOrForbidden(403, "forbidden"),
                isManualRefresh = true
            )
        )
        assertEquals(
            FilePreviewCacheLogic.SwrRevalidateAction.KEEP_CURRENT_ON_ERROR,
            FilePreviewCacheLogic.decideSwrOutcome(
                ConditionalFileResult.Error(0, "timeout"),
                isManualRefresh = false
            )
        )

        // Verify 403/404 physically evicts all cached variants.
        contentCache.putBytes(
            hostTag = hostTag,
            remotePath = "/repo/pic.png",
            bytes = ByteArray(128) { 1 },
            variant = CacheVariant.ORIG
        )
        contentCache.putBytes(
            hostTag = hostTag,
            remotePath = "/repo/pic.png",
            bytes = ByteArray(64) { 2 },
            variant = CacheVariant.THUMB_360,
            responseThumbPx = 360,
            requireThumbHeaderForThumbVariant = true
        )
        val removed = contentCache.evictOnGoneOrForbidden(hostTag, "/repo/pic.png")
        assertTrue(removed >= 2)
        assertTrue(contentCache.lookup(hostTag, "/repo/pic.png", CacheVariant.ORIG) is CacheLookupResult.Miss)
        assertTrue(contentCache.lookup(hostTag, "/repo/pic.png", CacheVariant.THUMB_360) is CacheLookupResult.Miss)
    }

    // -------------------------------------------------------------------------
    // 3. InlineAudioCacheLogic: zero-plaintext playback plan & stop-hook matching
    // -------------------------------------------------------------------------

    @Test
    fun inlineAudio_zeroPlaintextPlaybackPlanCoversAllPrivacyModes() {
        // Explicit user download takes priority.
        assertEquals(
            InlineAudioCacheLogic.AudioPlaybackSourcePlan.LOCAL_DOWNLOAD_FILE,
            InlineAudioCacheLogic.choosePlan(
                hasLocalCompletedFile = true,
                cacheHitSource = null,
                cacheMemoryAllowed = false,
                cacheDiskAllowed = false,
                isSensitive = true
            )
        )
        // ENCRYPTED_DISK -> stream directly via ChunkedEncryptedMediaDataSource (zero plaintext).
        assertEquals(
            InlineAudioCacheLogic.AudioPlaybackSourcePlan.ENCRYPTED_DISK_MEDIA_DATA_SOURCE,
            InlineAudioCacheLogic.choosePlan(
                hasLocalCompletedFile = false,
                cacheHitSource = CacheHitSource.DISK,
                cacheMemoryAllowed = true,
                cacheDiskAllowed = true,
                isSensitive = false
            )
        )
        // MEMORY_ONLY -> play from RAM MediaDataSource (zero plaintext).
        assertEquals(
            InlineAudioCacheLogic.AudioPlaybackSourcePlan.RAM_MEDIA_DATA_SOURCE,
            InlineAudioCacheLogic.choosePlan(
                hasLocalCompletedFile = false,
                cacheHitSource = CacheHitSource.RAM,
                cacheMemoryAllowed = true,
                cacheDiskAllowed = false,
                isSensitive = false
            )
        )
        // DISABLED / noLocalCache / sensitive -> ephemeral memory-only MediaDataSource (zero disk).
        assertEquals(
            InlineAudioCacheLogic.AudioPlaybackSourcePlan.EPHEMERAL_MEMORY_ONLY,
            InlineAudioCacheLogic.choosePlan(
                hasLocalCompletedFile = false,
                cacheHitSource = null,
                cacheMemoryAllowed = false,
                cacheDiskAllowed = false,
                isSensitive = false
            )
        )
        assertEquals(
            InlineAudioCacheLogic.AudioPlaybackSourcePlan.EPHEMERAL_MEMORY_ONLY,
            InlineAudioCacheLogic.choosePlan(
                hasLocalCompletedFile = false,
                cacheHitSource = CacheHitSource.DISK,
                cacheMemoryAllowed = true,
                cacheDiskAllowed = true,
                isSensitive = true
            )
        )

        assertFalse(InlineAudioCacheLogic.shouldCacheRemoteAudio(noCacheHeader = true, truncated = false, isSensitive = false, byteSize = 1024L))
        assertFalse(InlineAudioCacheLogic.shouldCacheRemoteAudio(noCacheHeader = false, truncated = true, isSensitive = false, byteSize = 1024L))
        assertFalse(InlineAudioCacheLogic.shouldCacheRemoteAudio(noCacheHeader = false, truncated = false, isSensitive = true, byteSize = 1024L))
        assertFalse(InlineAudioCacheLogic.shouldCacheRemoteAudio(noCacheHeader = false, truncated = false, isSensitive = false, byteSize = InlineAudioCacheLogic.MAX_AUDIO_BYTES + 1L))
        assertTrue(InlineAudioCacheLogic.shouldCacheRemoteAudio(noCacheHeader = false, truncated = false, isSensitive = false, byteSize = 1024L))
    }

    @Test
    fun inlineAudio_stopHookMatchesTargetHostAndGlobalWipeWithoutAffectingOtherHosts() {
        val activeKey = "host-1|/tmp/voice.mp3"
        assertTrue(InlineAudioCacheLogic.shouldStopForHostEvent(activeKey, null))
        assertTrue(InlineAudioCacheLogic.shouldStopForHostEvent(activeKey, ""))
        assertTrue(InlineAudioCacheLogic.shouldStopForHostEvent(activeKey, "host-1"))
        assertFalse(InlineAudioCacheLogic.shouldStopForHostEvent(activeKey, "host-2"))
        assertFalse(InlineAudioCacheLogic.shouldStopForHostEvent("", null))
    }

    // -------------------------------------------------------------------------
    // 4. SessionFilesCacheLogic: offset==0 && q.isBlank() guard, codec, mtime_ms calibration
    // -------------------------------------------------------------------------

    @Test
    fun sessionFiles_onlyPageZeroBlankQueryIsCacheableAndRoundTripsEncryptedSnapshot() {
        assertTrue(SessionFilesCacheLogic.isSnapshotCacheable(0, ""))
        assertTrue(SessionFilesCacheLogic.isSnapshotCacheable(0, "   "))
        assertFalse(SessionFilesCacheLogic.isSnapshotCacheable(30, ""))
        assertFalse(SessionFilesCacheLogic.isSnapshotCacheable(0, "report.md"))
        assertFalse(SessionFilesCacheLogic.isSnapshotCacheable(30, "png"))

        val (_, _, snapshotCache) = newCacheStack()
        val hostTag = HostTag("host-sf", 1L)
        val snapKey = SessionFilesCacheLogic.buildSnapshotKey("cid-abc-123", 4321L, "all")
        assertFalse(EncryptedSnapshotCache.isForbiddenSnapshotKey(snapKey))

        val longDisplayPath = "docs/" + "a".repeat(70_000) + "/设计.md" // >64KB verifies no writeUTF limit crash
        val original = SessionFilesResponse(
            ok = true,
            conversationId = "cid-abc-123",
            boundPid = 4321L,
            category = "all",
            query = "",
            counts = SessionFileCounts(all = 2, image = 1, doc = 1, code = 0, other = 0),
            total = 2,
            offset = 0,
            limit = 30,
            hasMore = false,
            items = listOf(
                SessionFileItem(
                    id = "f1",
                    path = "D:\\proj\\docs\\架构 \"v3\"\\设计.md",
                    displayPath = longDisplayPath,
                    name = "设计.md",
                    ext = ".md",
                    category = "doc",
                    mimeType = "text/markdown",
                    sizeBytes = 12345L,
                    mtimeMs = 1_710_000_000_123L,
                    exists = true,
                    downloadable = true,
                    previewable = true,
                    sourceKind = "tool_write",
                    toolName = "write_file",
                    latestSeq = 18,
                    latestMsgId = "m18",
                    latestRole = "assistant",
                    latestAt = "2026-01-02T03:04:05Z",
                    occurrenceCount = 3,
                    recentSeqs = listOf(18, 12, 5)
                ),
                SessionFileItem(
                    id = "f2",
                    path = "/tmp/snap_1.png",
                    displayPath = "snap_1.png",
                    name = "snap_1.png",
                    ext = ".png",
                    category = "image",
                    mimeType = "image/png",
                    sizeBytes = 54321L,
                    mtimeMs = 1_710_000_050_000L,
                    exists = true,
                    downloadable = true,
                    previewable = true,
                    sourceKind = "user_upload",
                    latestSeq = 20,
                    occurrenceCount = 1,
                    recentSeqs = listOf(20)
                )
            )
        )

        val encoded = SessionFilesCacheLogic.encodeSessionFilesPayload(original)
        assertTrue(
            snapshotCache.putBytes(
                hostTag = hostTag,
                namespace = SnapshotNamespace.SESSION_FILES,
                key = snapKey,
                payloadBytes = encoded,
                schemaVersion = SessionFilesCacheLogic.SNAPSHOT_SCHEMA_VERSION
            )
        )
        val read = snapshotCache.get(
            hostTag = hostTag,
            namespace = SnapshotNamespace.SESSION_FILES,
            key = snapKey,
            expectedSchemaVersion = SessionFilesCacheLogic.SNAPSHOT_SCHEMA_VERSION
        )
        assertNotNull(read)
        val decoded = SessionFilesCacheLogic.decodeSessionFilesPayload(read!!.payloadBytes)
        assertEquals(original, decoded)

        // Corrupt / legacy JSON bytes fail closed cleanly without throwing.
        assertNull(SessionFilesCacheLogic.decodeSessionFilesPayload("{}".toByteArray(Charsets.UTF_8)))
        assertNull(SessionFilesCacheLogic.decodeSessionFilesPayload(ByteArray(0)))
    }

    @Test
    fun sessionFiles_reconcileReverseCalibratesMtimeEvictsDeletedAndStaleAndBackfillsMissing() {
        val clock = TestClock()
        val (_, contentCache, _) = newCacheStack(clock = clock)
        val hostTag = HostTag("host-cal", 1L)

        // 1. Cached file that has since been deleted on PC -> must be evicted.
        val deletedPath = "/repo/deleted.txt"
        contentCache.putBytes(hostTag, deletedPath, "bye".toByteArray(), CacheVariant.ORIG, remoteMtimeMs = 100L)

        // 2. Cached file whose mtime_ms changed on PC -> must be evicted across all variants.
        val changedPath = "/repo/changed.png"
        contentCache.putBytes(hostTag, changedPath, ByteArray(100) { 1 }, CacheVariant.ORIG, remoteMtimeMs = 200L)
        contentCache.putBytes(
            hostTag,
            changedPath,
            ByteArray(32) { 2 },
            CacheVariant.THUMB_360,
            remoteMtimeMs = 200L,
            responseThumbPx = 360,
            requireThumbHeaderForThumbVariant = true
        )

        // 3. Cached file missing remoteMtimeMs (0) whose size matches -> backfill mtime_ms.
        val backfillPath = "/repo/stable.md"
        val stableBytes = "stable content".toByteArray()
        contentCache.putBytes(hostTag, backfillPath, stableBytes, CacheVariant.ORIG, remoteMtimeMs = 0L)

        val invalidated = mutableListOf<String>()
        val report = SessionFilesCacheLogic.reconcileItemsWithContentCache(
            hostTag = hostTag,
            items = listOf(
                SessionFileItem(path = deletedPath, exists = false, mtimeMs = 100L, sizeBytes = 3L),
                SessionFileItem(path = changedPath, exists = true, mtimeMs = 999L, sizeBytes = 100L),
                SessionFileItem(path = backfillPath, exists = true, mtimeMs = 5555L, sizeBytes = stableBytes.size.toLong())
            ),
            contentCache = contentCache,
            onPathInvalidated = { invalidated.add(it) }
        )

        assertEquals(1, report.evictedDeleted)
        assertEquals(1, report.evictedStale)
        assertEquals(1, report.refreshedMtime)
        assertTrue(deletedPath in invalidated)
        assertTrue(changedPath in invalidated)
        assertFalse(backfillPath in invalidated)

        assertTrue(contentCache.lookup(hostTag, deletedPath, CacheVariant.ORIG) is CacheLookupResult.Miss)
        assertTrue(contentCache.lookup(hostTag, changedPath, CacheVariant.ORIG) is CacheLookupResult.Miss)
        assertTrue(contentCache.lookup(hostTag, changedPath, CacheVariant.THUMB_360) is CacheLookupResult.Miss)

        // Backfilled file now passes knownMtimeMs + knownSizeBytes freshness even well past 60s window!
        clock.advance(600_000L)
        val hitAfterAdvance = contentCache.lookup(
            hostTag = hostTag,
            remotePath = backfillPath,
            variant = CacheVariant.ORIG,
            knownSizeBytes = stableBytes.size.toLong(),
            knownMtimeMs = 5555L
        )
        assertTrue(hitAfterAdvance is CacheLookupResult.Hit)
        assertTrue((hitAfterAdvance as CacheLookupResult.Hit).fresh)
        assertEquals(5555L, hitAfterAdvance.entry.remoteMtimeMs)
    }
}
