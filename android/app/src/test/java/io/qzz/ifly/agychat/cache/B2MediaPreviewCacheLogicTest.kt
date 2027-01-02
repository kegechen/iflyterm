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
import java.io.ByteArrayInputStream
import java.io.File
import java.io.IOException
import java.util.concurrent.atomic.AtomicBoolean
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

    @Test
    fun chatImage_oversizedOrigOver12MbDowngradesThumbSwrToThumbVariant() {
        val twelveMb = ChatImageCacheLogic.MAX_ORIG_SWR_REVALIDATE_BYTES
        assertEquals(12L * 1024L * 1024L, twelveMb)

        // Existing THUMB_360 -> revalidate THUMB_360 with its ETag.
        val thumbPlan = ChatImageCacheLogic.decideThumbSwrRevalidatePlan(
            staleVariant = CacheVariant.THUMB_360,
            stalePlainSize = 48_000L,
            staleEtag = "\"t-1\"",
            preferredThumb = CacheVariant.THUMB_360
        )
        assertEquals(CacheVariant.THUMB_360, thumbPlan.targetVariant)
        assertEquals(360, thumbPlan.requestThumbPx)
        assertEquals("\"t-1\"", thumbPlan.ifNoneMatch)
        assertFalse(thumbPlan.evictStaleOrigOnUpdate)

        // ORIG <= 12 MiB (exact boundary included) -> revalidate ORIG directly.
        val smallOrigPlan = ChatImageCacheLogic.decideThumbSwrRevalidatePlan(
            staleVariant = CacheVariant.ORIG,
            stalePlainSize = twelveMb,
            staleEtag = "\"o-1\"",
            preferredThumb = CacheVariant.THUMB_480
        )
        assertEquals(CacheVariant.ORIG, smallOrigPlan.targetVariant)
        assertEquals(0, smallOrigPlan.requestThumbPx)
        assertEquals("\"o-1\"", smallOrigPlan.ifNoneMatch)
        assertFalse(smallOrigPlan.evictStaleOrigOnUpdate)

        // ORIG > 12 MiB -> NEVER refetch >12 MiB ORIG during thumbnail SWR; downgrade to ?thumb=<bucketPx>.
        val hugeOrigPlan = ChatImageCacheLogic.decideThumbSwrRevalidatePlan(
            staleVariant = CacheVariant.ORIG,
            stalePlainSize = twelveMb + 1L,
            staleEtag = "\"o-big\"",
            preferredThumb = CacheVariant.THUMB_480
        )
        assertEquals(CacheVariant.THUMB_480, hugeOrigPlan.targetVariant)
        assertEquals(480, hugeOrigPlan.requestThumbPx)
        assertNull(hugeOrigPlan.ifNoneMatch)
        assertTrue(hugeOrigPlan.evictStaleOrigOnUpdate)

        val hugeOrigListPlan = ChatImageCacheLogic.decideThumbSwrRevalidatePlan(
            staleVariant = CacheVariant.ORIG,
            stalePlainSize = 20L * 1024L * 1024L,
            staleEtag = "\"o-list\"",
            preferredThumb = CacheVariant.THUMB_144
        )
        assertEquals(CacheVariant.THUMB_144, hugeOrigListPlan.targetVariant)
        assertEquals(144, hugeOrigListPlan.requestThumbPx)
        assertTrue(hugeOrigListPlan.evictStaleOrigOnUpdate)

        // Post-thumb-SWR eviction rule for oversized ORIG:
        assertFalse(ChatImageCacheLogic.shouldEvictStaleOrigAfterThumbSwr(1000L, 1000L))
        assertTrue(ChatImageCacheLogic.shouldEvictStaleOrigAfterThumbSwr(1000L, 2000L))
        assertTrue(ChatImageCacheLogic.shouldEvictStaleOrigAfterThumbSwr(1000L, -1L))
        assertTrue(ChatImageCacheLogic.shouldEvictStaleOrigAfterThumbSwr(0L, 2000L))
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

    @Test
    fun filePreview_remoteAudioZeroPlaintextRoutingCoversAllLimitsAndPrivacyModes() {
        val sixteenMb = FilePreviewCacheLogic.MAX_AUDIO_RAM_PLAYBACK_BYTES
        val fiftyMb = FilePreviewCacheLogic.MAX_AUDIO_PREVIEW_BYTES
        assertEquals(16L * 1024L * 1024L, sixteenMb)
        assertEquals(50L * 1024L * 1024L, fiftyMb)

        // Disk allowed + non-sensitive + !noCache:
        // <= 16 MiB -> memory MediaDataSource (+ sync encrypted putBytes)
        assertEquals(
            FilePreviewCacheLogic.RemoteAudioSinkPlan.BUFFER_TO_MEMORY,
            FilePreviewCacheLogic.decideRemoteAudioSinkPlan(
                allowDisk = true,
                isSensitive = false,
                metaNoCache = false,
                contentLength = sixteenMb
            )
        )
        // Unknown Content-Length with knownSizeBytes <= 16 MiB -> memory
        assertEquals(
            FilePreviewCacheLogic.RemoteAudioSinkPlan.BUFFER_TO_MEMORY,
            FilePreviewCacheLogic.decideRemoteAudioSinkPlan(
                allowDisk = true,
                isSensitive = false,
                metaNoCache = false,
                contentLength = -1L,
                knownSizeBytes = 4L * 1024L * 1024L
            )
        )
        // Unknown Content-Length & unknown knownSizeBytes (or 0) -> encrypted disk stream
        assertEquals(
            FilePreviewCacheLogic.RemoteAudioSinkPlan.STREAM_TO_ENCRYPTED_DISK,
            FilePreviewCacheLogic.decideRemoteAudioSinkPlan(
                allowDisk = true,
                isSensitive = false,
                metaNoCache = false,
                contentLength = -1L,
                knownSizeBytes = -1L
            )
        )
        assertEquals(
            FilePreviewCacheLogic.RemoteAudioSinkPlan.STREAM_TO_ENCRYPTED_DISK,
            FilePreviewCacheLogic.decideRemoteAudioSinkPlan(
                allowDisk = true,
                isSensitive = false,
                metaNoCache = false,
                contentLength = -1L,
                knownSizeBytes = 0L
            )
        )
        // > 16 MiB and <= 50 MiB -> direct encrypted disk putStream (zero plaintext temp file)
        assertEquals(
            FilePreviewCacheLogic.RemoteAudioSinkPlan.STREAM_TO_ENCRYPTED_DISK,
            FilePreviewCacheLogic.decideRemoteAudioSinkPlan(
                allowDisk = true,
                isSensitive = false,
                metaNoCache = false,
                contentLength = 25L * 1024L * 1024L
            )
        )
        assertEquals(
            FilePreviewCacheLogic.RemoteAudioSinkPlan.STREAM_TO_ENCRYPTED_DISK,
            FilePreviewCacheLogic.decideRemoteAudioSinkPlan(
                allowDisk = true,
                isSensitive = false,
                metaNoCache = false,
                contentLength = fiftyMb
            )
        )
        // > 50 MiB -> reject without touching disk
        assertEquals(
            FilePreviewCacheLogic.RemoteAudioSinkPlan.REJECT_TOO_LARGE,
            FilePreviewCacheLogic.decideRemoteAudioSinkPlan(
                allowDisk = true,
                isSensitive = false,
                metaNoCache = false,
                contentLength = fiftyMb + 1L
            )
        )

        // !allowDisk / sensitive / meta.noCache -> NEVER stream to disk; <= 16 MiB memory, > 16 MiB reject.
        for (triple in listOf(
            Triple(false, false, false),
            Triple(true, true, false),
            Triple(true, false, true)
        )) {
            assertEquals(
                FilePreviewCacheLogic.RemoteAudioSinkPlan.BUFFER_TO_MEMORY,
                FilePreviewCacheLogic.decideRemoteAudioSinkPlan(
                    allowDisk = triple.first,
                    isSensitive = triple.second,
                    metaNoCache = triple.third,
                    contentLength = sixteenMb
                )
            )
            assertEquals(
                FilePreviewCacheLogic.RemoteAudioSinkPlan.REJECT_TOO_LARGE,
                FilePreviewCacheLogic.decideRemoteAudioSinkPlan(
                    allowDisk = triple.first,
                    isSensitive = triple.second,
                    metaNoCache = triple.third,
                    contentLength = sixteenMb + 1L
                )
            )
        }
    }

    @Test
    fun filePreview_topBarRefreshVisibilityRespects360dpNarrowTextAndWideOrMediaModes() {
        // Local-only file never shows top-bar refresh button.
        assertFalse(
            FilePreviewCacheLogic.shouldShowTopBarRefreshButton(
                screenWidthDp = 600,
                hasRemotePath = false,
                isTextOrMarkdownWithActions = false
            )
        )
        // Narrow (< 420dp, e.g. 360dp) + text/Markdown actions visible -> hidden from top bar (pinned in More menu).
        assertFalse(
            FilePreviewCacheLogic.shouldShowTopBarRefreshButton(
                screenWidthDp = 360,
                hasRemotePath = true,
                isTextOrMarkdownWithActions = true
            )
        )
        assertFalse(
            FilePreviewCacheLogic.shouldShowTopBarRefreshButton(
                screenWidthDp = 419,
                hasRemotePath = true,
                isTextOrMarkdownWithActions = true
            )
        )
        // Narrow (< 420dp) + image / audio / video / PDF (no text/Markdown actions) -> visible on top bar.
        assertTrue(
            FilePreviewCacheLogic.shouldShowTopBarRefreshButton(
                screenWidthDp = 360,
                hasRemotePath = true,
                isTextOrMarkdownWithActions = false
            )
        )
        // Wide (>= 420dp) + text/Markdown -> visible on top bar.
        assertTrue(
            FilePreviewCacheLogic.shouldShowTopBarRefreshButton(
                screenWidthDp = 420,
                hasRemotePath = true,
                isTextOrMarkdownWithActions = true
            )
        )
        assertTrue(
            FilePreviewCacheLogic.shouldShowTopBarRefreshButton(
                screenWidthDp = 600,
                hasRemotePath = true,
                isTextOrMarkdownWithActions = true
            )
        )
    }

    @Test
    fun filePreview_swrTruncatedTextOver1MbTriggersOldOrigEviction() {
        assertFalse(
            FilePreviewCacheLogic.shouldEvictStaleCacheOnOk(
                noCache = false,
                isSensitive = false,
                truncated = false
            )
        )
        assertTrue(
            FilePreviewCacheLogic.shouldEvictStaleCacheOnOk(
                noCache = true,
                isSensitive = false,
                truncated = false
            )
        )
        assertTrue(
            FilePreviewCacheLogic.shouldEvictStaleCacheOnOk(
                noCache = false,
                isSensitive = true,
                truncated = false
            )
        )
        assertTrue(
            FilePreviewCacheLogic.shouldEvictStaleCacheOnOk(
                noCache = false,
                isSensitive = false,
                truncated = true
            )
        )

        // End-to-end cache verification: old 500B ORIG entry evicted when SWR observes >1MB truncated 200 OK.
        val (_, contentCache, _) = newCacheStack()
        val hostTag = HostTag("h-trunc", 1L)
        val logPath = "/repo/server.log"
        contentCache.putBytes(
            hostTag = hostTag,
            remotePath = logPath,
            bytes = "old small log".toByteArray(),
            variant = CacheVariant.ORIG,
            etag = "\"v1-small\"",
            remoteMtimeMs = 1000L
        )
        assertTrue(contentCache.lookup(hostTag, logPath, CacheVariant.ORIG) is CacheLookupResult.Hit)

        val truncatedOk = ConditionalFileResult.Ok(
            etag = "\"v2-huge\"",
            mtimeMs = 2000L,
            noCache = false,
            thumbPx = 0,
            contentType = "text/plain",
            contentLength = 2L * 1024L * 1024L,
            writtenBytes = 1024L * 1024L,
            truncated = true
        )
        assertFalse(
            FilePreviewCacheLogic.shouldPersistOrig(
                truncated = truncatedOk.truncated,
                noCache = truncatedOk.noCache,
                contentLength = truncatedOk.contentLength,
                writtenBytes = truncatedOk.writtenBytes
            )
        )
        assertTrue(
            FilePreviewCacheLogic.shouldEvictStaleCacheOnOk(
                noCache = truncatedOk.noCache,
                isSensitive = false,
                truncated = truncatedOk.truncated
            )
        )
        val evicted = contentCache.evictAllVariants(hostTag, logPath)
        assertTrue(evicted >= 1)
        assertTrue(contentCache.lookup(hostTag, logPath, CacheVariant.ORIG) is CacheLookupResult.Miss)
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

    @Test
    fun inlineAudio_streamSinkPlanZeroDiskOnNoCacheAndBoundedCaps() {
        val twentyFourMb = InlineAudioCacheLogic.MAX_EPHEMERAL_MEMORY_AUDIO_BYTES
        val fiftyMb = InlineAudioCacheLogic.MAX_AUDIO_BYTES
        assertEquals(24L * 1024L * 1024L, twentyFourMb)
        assertEquals(50L * 1024L * 1024L, fiftyMb)

        // meta.noCache == true MUST NEVER write to disk: <=24MB ephemeral RAM, >24MB reject.
        assertEquals(
            InlineAudioCacheLogic.StreamSinkPlan.BUFFER_IN_EPHEMERAL_MEMORY_NO_DISK,
            InlineAudioCacheLogic.decideStreamSinkPlan(
                allowDisk = true,
                allowMemory = true,
                isSensitive = false,
                metaNoCache = true,
                contentLength = twentyFourMb
            )
        )
        assertEquals(
            InlineAudioCacheLogic.StreamSinkPlan.REJECT_EXCEEDS_LIMIT,
            InlineAudioCacheLogic.decideStreamSinkPlan(
                allowDisk = true,
                allowMemory = true,
                isSensitive = false,
                metaNoCache = true,
                contentLength = twentyFourMb + 1L
            )
        )
        // Sensitive path follows the exact same zero-disk rule.
        assertEquals(
            InlineAudioCacheLogic.StreamSinkPlan.BUFFER_IN_EPHEMERAL_MEMORY_NO_DISK,
            InlineAudioCacheLogic.decideStreamSinkPlan(
                allowDisk = true,
                allowMemory = true,
                isSensitive = true,
                metaNoCache = false,
                contentLength = 1024L
            )
        )
        // MEMORY_ONLY (!allowDisk, allowMemory) -> <=24MB RAM cache, >24MB reject.
        assertEquals(
            InlineAudioCacheLogic.StreamSinkPlan.BUFFER_IN_MEMORY_AND_CACHE,
            InlineAudioCacheLogic.decideStreamSinkPlan(
                allowDisk = false,
                allowMemory = true,
                isSensitive = false,
                metaNoCache = false,
                contentLength = twentyFourMb
            )
        )
        assertEquals(
            InlineAudioCacheLogic.StreamSinkPlan.REJECT_EXCEEDS_LIMIT,
            InlineAudioCacheLogic.decideStreamSinkPlan(
                allowDisk = false,
                allowMemory = true,
                isSensitive = false,
                metaNoCache = false,
                contentLength = twentyFourMb + 1L
            )
        )
        // ENCRYPTED_DISK: <=8MB memory+cache, >8MB..50MB (or unknown -1) direct encrypted stream, >50MB reject.
        assertEquals(
            InlineAudioCacheLogic.StreamSinkPlan.BUFFER_IN_MEMORY_AND_CACHE,
            InlineAudioCacheLogic.decideStreamSinkPlan(
                allowDisk = true,
                allowMemory = true,
                isSensitive = false,
                metaNoCache = false,
                contentLength = InlineAudioCacheLogic.IN_MEMORY_STREAM_THRESHOLD_BYTES
            )
        )
        assertEquals(
            InlineAudioCacheLogic.StreamSinkPlan.STREAM_TO_ENCRYPTED_DISK,
            InlineAudioCacheLogic.decideStreamSinkPlan(
                allowDisk = true,
                allowMemory = true,
                isSensitive = false,
                metaNoCache = false,
                contentLength = fiftyMb
            )
        )
        assertEquals(
            InlineAudioCacheLogic.StreamSinkPlan.STREAM_TO_ENCRYPTED_DISK,
            InlineAudioCacheLogic.decideStreamSinkPlan(
                allowDisk = true,
                allowMemory = true,
                isSensitive = false,
                metaNoCache = false,
                contentLength = -1L
            )
        )
        assertEquals(
            InlineAudioCacheLogic.StreamSinkPlan.REJECT_EXCEEDS_LIMIT,
            InlineAudioCacheLogic.decideStreamSinkPlan(
                allowDisk = true,
                allowMemory = true,
                isSensitive = false,
                metaNoCache = false,
                contentLength = fiftyMb + 1L
            )
        )
    }

    @Test
    fun inlineAudio_sizeCappedStreamThrowsOverCapAndPreventsTruncatedOrigCommit() {
        val capBytes = 64L * 1024L
        val oversizedPayload = ByteArray((capBytes + 1L).toInt()) { (it % 251).toByte() }
        val exceededFired = AtomicBoolean(false)

        // Direct read throws exact IOException("Audio exceeds 50MB cache limit") past cap.
        val directStream = InlineAudioCacheLogic.SizeCappedAudioInputStream(
            delegate = ByteArrayInputStream(oversizedPayload),
            maxBytes = capBytes,
            onExceeded = { exceededFired.set(true) }
        )
        var thrown: IOException? = null
        try {
            val buf = ByteArray(16 * 1024)
            while (directStream.read(buf) >= 0) {
                // drain until cap triggers
            }
        } catch (ioe: IOException) {
            thrown = ioe
        }
        assertNotNull(thrown)
        assertEquals("Audio exceeds 50MB cache limit", thrown!!.message)
        assertTrue(directStream.exceededLimit)
        assertTrue(exceededFired.get())

        // Streaming into LocalContentCache.putStream MUST reject & delete uncommitted .enc blob (zero ORIG pollution).
        val (_, contentCache, _) = newCacheStack()
        val hostTag = HostTag("h-audio-cap", 1L)
        val overPath = "/media/oversized_voice.mp3"
        val guardedOver = InlineAudioCacheLogic.SizeCappedAudioInputStream(
            delegate = ByteArrayInputStream(oversizedPayload),
            maxBytes = capBytes
        )
        val putOver = contentCache.putStream(
            hostTag = hostTag,
            remotePath = overPath,
            input = guardedOver,
            knownPlainSize = -1L,
            variant = CacheVariant.ORIG,
            etag = "\"v-over\"",
            remoteMtimeMs = 1234L,
            contentType = "audio/mpeg",
            expectedContentLength = -1L
        )
        assertTrue(putOver is CachePutResult.Rejected)
        assertTrue(guardedOver.exceededLimit)
        assertTrue(contentCache.lookup(hostTag, overPath, CacheVariant.ORIG) is CacheLookupResult.Miss)

        // Exact cap boundary commits cleanly into ORIG and round-trips intact.
        val exactPayload = ByteArray(capBytes.toInt()) { ((it * 7) % 251).toByte() }
        val exactPath = "/media/exact_voice.mp3"
        val guardedExact = InlineAudioCacheLogic.SizeCappedAudioInputStream(
            delegate = ByteArrayInputStream(exactPayload),
            maxBytes = capBytes
        )
        val putExact = contentCache.putStream(
            hostTag = hostTag,
            remotePath = exactPath,
            input = guardedExact,
            knownPlainSize = capBytes,
            variant = CacheVariant.ORIG,
            etag = "\"v-exact\"",
            remoteMtimeMs = 5678L,
            contentType = "audio/mpeg",
            expectedContentLength = capBytes
        )
        assertTrue(putExact is CachePutResult.Stored)
        assertFalse(guardedExact.exceededLimit)
        val hit = contentCache.lookup(hostTag, exactPath, CacheVariant.ORIG)
        assertTrue(hit is CacheLookupResult.Hit)
        assertEquals("\"v-exact\"", (hit as CacheLookupResult.Hit).entry.etag)
        assertEquals(5678L, hit.entry.remoteMtimeMs)
        assertEquals("audio/mpeg", hit.entry.contentType)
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
