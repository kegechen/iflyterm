package io.qzz.ifly.agychat.cache

import io.qzz.ifly.agychat.HostTag
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.yield
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

/**
 * Pure-JVM unit tests covering architecture verification matrix T6, T7, T8, T9, T10 (cache layers),
 * T13, and T14 (no `conversations` caching). Zero `org.json.*` dependencies.
 */
class LocalCacheFoundationTest {

    private class TestHarness(
        freeBytes: Long = 20L * 1024L * 1024L * 1024L, // 20 GB -> 5% cap = 1 GB
        initialNowMs: Long = 1_700_000_000_000L
    ) {
        val rootDir: File = File(
            System.getProperty("java.io.tmpdir"),
            "ift-cache-test-${System.nanoTime()}"
        ).apply { mkdirs() }
        val contentDir = File(rootDir, "preview_cache")
        val snapshotDir = File(rootDir, "struct_cache")
        val appCacheDir = File(rootDir, "app_cache").apply { mkdirs() }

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

        init {
            privacyConfig.onDiskShredRequested = { _, _ ->
                contentCache.wipeDiskOnly()
                snapshotCache.wipeDiskOnly()
            }
        }

        fun hostTag(hostId: String = "host_alpha_01"): HostTag = HostTag(hostId, activeHostEpoch.get())

        fun cleanup() {
            CachePrivacyConfig.deleteRecursively(rootDir)
        }
    }

    // =========================================================================
    // T6: 4-Way Commit Gate, Immutable Blob Filenames, Encrypted Index Healing
    // =========================================================================

    @Test
    fun t6_fourWayCommitGate_blocksEveryStaleRaceCondition() {
        val h = TestHarness()
        try {
            val tag = h.hostTag("host_a")

            // 1. KeyEpoch mismatch (wipe/key rotation happened while download was in flight)
            val guard1 = h.contentCache.captureWriteGuard(tag)
            h.crypto.cryptoShredRotateKey("concurrent_wipe")
            val r1 = h.contentCache.putBytes(tag, "/work/a.txt", "hello".toByteArray(), writeGuard = guard1)
            assertTrue("keyEpoch mismatch must reject: $r1", r1 is CachePutResult.Rejected)
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/work/a.txt"))

            // 2. HostGen mismatch (invalidateHost / deleteHost happened in flight)
            val guard2 = h.contentCache.captureWriteGuard(tag)
            h.contentCache.invalidateHost("host_a")
            val r2 = h.contentCache.putBytes(tag, "/work/b.txt", "hello".toByteArray(), writeGuard = guard2)
            assertTrue("hostGen mismatch must reject: $r2", r2 is CachePutResult.Rejected)
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/work/b.txt"))

            // 2b. bumpHostGen (lightweight synchronous hostGen bump) blocks in-flight writes on both caches
            val guard2b = h.contentCache.captureWriteGuard(tag)
            val prevGen = h.contentCache.currentHostGen("host_a")
            assertEquals(prevGen + 1L, h.contentCache.bumpHostGen("host_a"))
            val r2b = h.contentCache.putBytes(tag, "/work/b2.txt", "hello".toByteArray(), writeGuard = guard2b)
            assertTrue("bumpHostGen mismatch must reject content write: $r2b", r2b is CachePutResult.Rejected)
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/work/b2.txt"))

            val snapGuard = h.snapshotCache.captureWriteGuard(tag)
            val prevSnapGen = h.snapshotCache.currentHostGen("host_a")
            assertEquals(prevSnapGen + 1L, h.snapshotCache.bumpHostGen("host_a"))
            assertFalse(
                "bumpHostGen mismatch must reject snapshot write",
                h.snapshotCache.putUtf8(tag, SnapshotNamespace.CHAT_TAIL, "conv_race", "payload", writeGuard = snapGuard)
            )
            assertNull(h.snapshotCache.get(tag, SnapshotNamespace.CHAT_TAIL, "conv_race"))

            // 3. Disk disallowed mid-flight (hostNoLocalCache flipped ON)
            val guard3 = h.contentCache.captureWriteGuard(tag)
            h.hostNoLocalCacheMap["host_a"] = true
            val r3 = h.contentCache.putBytes(tag, "/work/c.txt", "hello".toByteArray(), writeGuard = guard3)
            assertTrue("noLocalCache must reject: $r3", r3 is CachePutResult.Rejected)
            h.hostNoLocalCacheMap["host_a"] = false

            // 4. HostTag.epoch mismatch (user switched active host while download was in flight)
            val guard4 = h.contentCache.captureWriteGuard(tag)
            h.activeHostEpoch.incrementAndGet()
            val r4 = h.contentCache.putBytes(tag, "/work/d.txt", "hello".toByteArray(), writeGuard = guard4)
            assertTrue("hostTag.epoch mismatch must reject: $r4", r4 is CachePutResult.Rejected)
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(h.hostTag("host_a"), "/work/d.txt"))

            // Verify zero orphan .enc files left behind on disk after all 4 rejections
            val hostDir = File(h.contentDir, "host_a")
            val leftovers = hostDir.listFiles()?.filter { it.name.endsWith(".enc") || it.name.endsWith(".tmp") }.orEmpty()
            assertTrue("rejected writes must delete temp blobs: $leftovers", leftovers.isEmpty())
        } finally {
            h.cleanup()
        }
    }

    @Test
    fun t6_firstWriteToFreshHostId_hitsImmediatelyOnBothEncryptedCaches() {
        val h = TestHarness()
        try {
            val freshTag = h.hostTag("brand_new_host_first_write")
            val contentPayload = "first-write-content-bytes".toByteArray()
            val putRes = h.contentCache.putBytes(freshTag, "/docs/first.txt", contentPayload)
            assertTrue("first write to fresh host must store: $putRes", putRes is CachePutResult.Stored)
            val hit = h.contentCache.lookup(freshTag, "/docs/first.txt")
            assertTrue("first write to fresh host must immediately hit: $hit", hit is CacheLookupResult.Hit)
            assertArrayEquals(contentPayload, h.contentCache.readDecryptedBytes(freshTag, "/docs/first.txt"))

            val snapPayload = """{"items":[1,2,3]}"""
            assertTrue(
                "first snapshot write to fresh host must succeed",
                h.snapshotCache.putUtf8(freshTag, SnapshotNamespace.SESSION_FILES, "conv_fresh:page0", snapPayload)
            )
            val snapRead = h.snapshotCache.get(freshTag, SnapshotNamespace.SESSION_FILES, "conv_fresh:page0")
            assertNotNull("first snapshot write to fresh host must immediately hit", snapRead)
            assertEquals(snapPayload, snapRead!!.payloadUtf8)
        } finally {
            h.cleanup()
        }
    }

    @Test
    fun t6_immutableBlobFilename_protectsOpenRandomReaderDuringSwrUpdate() {
        val h = TestHarness()
        try {
            val tag = h.hostTag("host_media")
            val v1Bytes = ByteArray(70_000) { (it % 251).toByte() }
            val v2Bytes = ByteArray(70_000) { ((it + 99) % 251).toByte() }

            val put1 = h.contentCache.putBytes(tag, "/media/clip.mp3", v1Bytes, etag = "\"v1-1\"", remoteMtimeMs = 1000L)
            assertTrue(put1 is CachePutResult.Stored)
            val entry1 = (put1 as CachePutResult.Stored).entry

            // Open reader on v1 before SWR 200 writes v2
            val readerV1 = h.contentCache.openEncryptedRandomReader(tag, "/media/clip.mp3")
            assertNotNull(readerV1)

            val put2 = h.contentCache.putBytes(tag, "/media/clip.mp3", v2Bytes, etag = "\"v1-2\"", remoteMtimeMs = 2000L)
            assertTrue(put2 is CachePutResult.Stored)
            val entry2 = (put2 as CachePutResult.Stored).entry

            assertNotEquals("immutable blob filename must change on update", entry1.fileName, entry2.fileName)
            assertNotEquals("immutable blobId must change on update", entry1.blobId, entry2.blobId)

            // v1 reader still reads intact v1 bytes across chunk boundary (open fd unharmed)
            readerV1!!.use { r ->
                val out = ByteArray(256)
                assertEquals(256, r.readAt(65_400L, out, 0, 256))
                assertArrayEquals(v1Bytes.copyOfRange(65_400, 65_656), out)
            }

            // New lookups decrypt v2
            val readV2 = h.contentCache.readDecryptedBytes(tag, "/media/clip.mp3")
            assertArrayEquals(v2Bytes, readV2)
        } finally {
            h.cleanup()
        }
    }

    @Test
    fun t6_encryptedIndex_hidesPlaintextPaths_andSelfHealsOnCorruption() {
        val h = TestHarness()
        try {
            val tag = h.hostTag("host_idx")
            val secretLikeNormalPath = "/home/dev/project_unicorn/quarterly_roadmap_2027.md"
            val payload = "# Roadmap Content".toByteArray()
            assertTrue(
                h.contentCache.putBytes(tag, secretLikeNormalPath, payload, etag = "\"v1-abc\"", remoteMtimeMs = 5000L)
                    is CachePutResult.Stored
            )

            val indexFile = File(File(h.contentDir, "host_idx"), LocalContentCache.INDEX_FILE_NAME)
            assertTrue("index.enc must exist", indexFile.exists())
            val rawIndexText = String(indexFile.readBytes(), Charsets.ISO_8859_1)
            assertFalse("index.enc must NOT leak plaintext remotePath", rawIndexText.contains("quarterly_roadmap_2027"))
            assertFalse("index.enc must NOT leak plaintext etag", rawIndexText.contains("v1-abc"))

            // Reload from disk in a fresh LocalContentCache instance -> should hit cleanly
            val coldCache = LocalContentCache(
                rootDir = h.contentDir,
                crypto = h.crypto,
                privacyConfig = h.privacyConfig,
                currentHostEpochProvider = { h.activeHostEpoch.get() },
                clockMs = { h.nowMs.get() }
            )
            val decrypted = coldCache.readDecryptedBytes(tag, secretLikeNormalPath)
            assertArrayEquals(payload, decrypted)

            // Corrupt index.enc + plant an orphan .enc file -> cold reload must Fail-Closed and sweep directory
            val orphan = File(File(h.contentDir, "host_idx"), "orphan_junk.enc").apply { writeText("junk") }
            val corrupted = indexFile.readBytes().also { it[it.size - 1] = (it[it.size - 1].toInt() xor 0xFF).toByte() }
            indexFile.writeBytes(corrupted)

            val healedCache = LocalContentCache(
                rootDir = h.contentDir,
                crypto = h.crypto,
                privacyConfig = h.privacyConfig,
                currentHostEpochProvider = { h.activeHostEpoch.get() },
                clockMs = { h.nowMs.get() }
            )
            assertEquals(CacheLookupResult.Miss, healedCache.lookup(tag, secretLikeNormalPath))
            assertFalse("orphan blob must be swept on corrupted index self-heal", orphan.exists())
            assertTrue(
                "host cache dir should be clean after Fail-Closed recovery",
                File(h.contentDir, "host_idx").listFiles().orEmpty().isEmpty()
            )
        } finally {
            h.cleanup()
        }
    }

    // =========================================================================
    // T7: Anti-Truncation ORIG Guard, Thumb Header Guard, Single-Flight
    // =========================================================================

    @Test
    fun t7_rejectsTruncatedOrIncompleteOrig_andGuardsThumbHeaderMismatch() {
        val h = TestHarness()
        try {
            val tag = h.hostTag("host_t7")

            // 1. Truncated 1MB preview text MUST NOT enter ORIG
            val truncRes = h.contentCache.putBytes(
                hostTag = tag,
                remotePath = "/repo/huge.log",
                bytes = "partial-1mb-text".toByteArray(),
                variant = CacheVariant.ORIG,
                truncated = true
            )
            assertTrue("truncated ORIG must be rejected", truncRes is CachePutResult.Rejected)
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/repo/huge.log", CacheVariant.ORIG))

            // 2. Content-Length mismatch MUST NOT enter ORIG
            val shortRes = h.contentCache.putBytes(
                hostTag = tag,
                remotePath = "/repo/full.bin",
                bytes = ByteArray(100),
                variant = CacheVariant.ORIG,
                truncated = false,
                expectedContentLength = 200L
            )
            assertTrue("short ORIG must be rejected", shortRes is CachePutResult.Rejected)

            // 3. Missing/mismatched X-iFlyTerm-Thumb header must NOT pollute THUMB_360 bucket
            //    even when requireThumbHeaderForThumbVariant is omitted (Fail-Closed default = true).
            val defaultMissingThumb = h.contentCache.putBytes(
                hostTag = tag,
                remotePath = "/img/default_missing.webp",
                bytes = ByteArray(512),
                variant = CacheVariant.THUMB_360
            )
            assertTrue("default Fail-Closed must reject THUMB_360 without responseThumbPx", defaultMissingThumb is CachePutResult.Rejected)
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/img/default_missing.webp", CacheVariant.THUMB_360))

            val defaultMismatchThumb = h.contentCache.putBytes(
                hostTag = tag,
                remotePath = "/img/default_mismatch.jpg",
                bytes = ByteArray(512),
                variant = CacheVariant.THUMB_360,
                responseThumbPx = 144
            )
            assertTrue("default Fail-Closed must reject THUMB_360 with mismatched responseThumbPx", defaultMismatchThumb is CachePutResult.Rejected)
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/img/default_mismatch.jpg", CacheVariant.THUMB_360))

            val badThumb = h.contentCache.putBytes(
                hostTag = tag,
                remotePath = "/img/photo.webp",
                bytes = ByteArray(512),
                variant = CacheVariant.THUMB_360,
                responseThumbPx = null,
                requireThumbHeaderForThumbVariant = true
            )
            assertTrue("missing X-iFlyTerm-Thumb must reject THUMB_360", badThumb is CachePutResult.Rejected)

            val wrongThumbPx = h.contentCache.putBytes(
                hostTag = tag,
                remotePath = "/img/photo.jpg",
                bytes = ByteArray(512),
                variant = CacheVariant.THUMB_360,
                responseThumbPx = 144,
                requireThumbHeaderForThumbVariant = true
            )
            assertTrue("mismatched thumb px must reject THUMB_360", wrongThumbPx is CachePutResult.Rejected)

            // Valid X-iFlyTerm-Thumb=360 succeeds (with default requireThumbHeaderForThumbVariant = true)
            val okThumb = h.contentCache.putBytes(
                hostTag = tag,
                remotePath = "/img/photo.jpg",
                bytes = ByteArray(512),
                variant = CacheVariant.THUMB_360,
                responseThumbPx = 360
            )
            assertTrue("valid THUMB_360 must store", okThumb is CachePutResult.Stored)
        } finally {
            h.cleanup()
        }
    }

    @Test
    fun t7_singleFlight_coalescesConcurrentCallsAndIsolatesWaiterCancellation() = runBlocking {
        val h = TestHarness()
        try {
            val tag = h.hostTag("host_sf")
            val executions = AtomicInteger(0)
            val gate = CompletableDeferred<Unit>()
            val started = CompletableDeferred<Unit>()

            val caller1 = async(Dispatchers.Default) {
                h.contentCache.singleFlight(tag, "/docs/spec.pdf", CacheVariant.ORIG) {
                    executions.incrementAndGet()
                    started.complete(Unit)
                    gate.await()
                    "pdf-payload-v1"
                }
            }
            started.await()

            val caller2 = async(Dispatchers.Default) {
                h.contentCache.singleFlight(tag, "/docs/spec.pdf", CacheVariant.ORIG) {
                    executions.incrementAndGet()
                    "should-not-run"
                }
            }
            val caller3 = async(Dispatchers.Default) {
                h.contentCache.singleFlight(tag, "/docs/spec.pdf", CacheVariant.ORIG) {
                    executions.incrementAndGet()
                    "should-not-run-either"
                }
            }

            // Wait deterministically until all 3 callers have registered as waiters on the shared flight
            while (h.contentCache.activeFlightWaitersTotal() < 3) {
                yield()
            }

            // Cancel caller1 while caller2 & caller3 are still waiting -> underlying flight MUST survive!
            caller1.cancel(CancellationException("caller1 left screen"))
            gate.complete(Unit)

            assertEquals("pdf-payload-v1", caller2.await())
            assertEquals("pdf-payload-v1", caller3.await())
            assertEquals("underlying fetch must execute exactly once", 1, executions.get())

            // When the sole waiter cancels, a subsequent caller must start a fresh flight (not reuse cancelled holder)
            val gate2 = CompletableDeferred<Unit>()
            val started2 = CompletableDeferred<Unit>()
            val solo = async(Dispatchers.Default) {
                h.contentCache.singleFlight(tag, "/docs/cancel_then_retry.pdf", CacheVariant.ORIG) {
                    started2.complete(Unit)
                    gate2.await()
                    "stale"
                }
            }
            started2.await()
            solo.cancel(CancellationException("sole waiter cancelled"))
            runCatching { solo.await() }

            val fresh = h.contentCache.singleFlight(tag, "/docs/cancel_then_retry.pdf", CacheVariant.ORIG) {
                "fresh-after-cancel"
            }
            assertEquals("fresh-after-cancel", fresh)
        } finally {
            h.cleanup()
        }
    }

    // =========================================================================
    // T8: Tiered Freshness Window (300s / 60s / known mtimeMs), SWR, Dual-Bucket LRU/TTL
    // =========================================================================

    @Test
    fun t8_tieredFreshnessWindows_swr304_evict403_andDualBucketLruTtl() {
        val h = TestHarness()
        try {
            val tag = h.hostTag("host_t8")
            val imgBytes = "fake-jpg-bytes".toByteArray()
            val codeBytes = "fun main() = Unit".toByteArray()

            h.contentCache.putBytes(tag, "/pics/banner.jpg", imgBytes, CacheVariant.ORIG, etag = "\"v1-img\"", remoteMtimeMs = 10_000L)
            h.contentCache.putBytes(tag, "/src/Main.kt", codeBytes, CacheVariant.ORIG, etag = "\"v1-code\"", remoteMtimeMs = 20_000L)
            h.contentCache.putBytes(
                tag,
                "/pics/banner.jpg",
                "thumb".toByteArray(),
                CacheVariant.THUMB_360,
                etag = "\"t1-360\"",
                remoteMtimeMs = 10_000L,
                responseThumbPx = 360
            )

            // +59s: both media (300s) and active text (60s) are fresh
            h.nowMs.addAndGet(59_000L)
            assertTrue((h.contentCache.lookup(tag, "/pics/banner.jpg") as CacheLookupResult.Hit).fresh)
            assertTrue((h.contentCache.lookup(tag, "/src/Main.kt") as CacheLookupResult.Hit).fresh)

            // +2s (total 61s): text becomes STALE, media still FRESH
            h.nowMs.addAndGet(2_000L)
            assertTrue((h.contentCache.lookup(tag, "/pics/banner.jpg") as CacheLookupResult.Hit).fresh)
            assertFalse((h.contentCache.lookup(tag, "/src/Main.kt") as CacheLookupResult.Hit).fresh)

            // +240s (total 301s): media becomes STALE when no known mtime is passed
            h.nowMs.addAndGet(240_000L)
            assertFalse((h.contentCache.lookup(tag, "/pics/banner.jpg") as CacheLookupResult.Hit).fresh)

            // Known matching (size, mtimeMs) overrides freshness window -> 0-request FRESH!
            val knownFresh = h.contentCache.lookup(
                tag,
                "/pics/banner.jpg",
                knownSizeBytes = imgBytes.size.toLong(),
                knownMtimeMs = 10_000L
            ) as CacheLookupResult.Hit
            assertTrue("known matching size+mtimeMs must be fresh regardless of window", knownFresh.fresh)

            // Known changed mtimeMs immediately marks STALE even after 304 refresh
            assertTrue(h.contentCache.markVerifiedNotModified(tag, "/src/Main.kt", CacheVariant.ORIG))
            assertTrue((h.contentCache.lookup(tag, "/src/Main.kt") as CacheLookupResult.Hit).fresh)
            val changedMtime = h.contentCache.lookup(tag, "/src/Main.kt", knownMtimeMs = 99_999L) as CacheLookupResult.Hit
            assertFalse("changed remote mtimeMs must force SWR revalidation", changedMtime.fresh)

            // 403/404 evicts ALL variants (ORIG + THUMB_360)
            assertTrue(h.contentCache.evictOnGoneOrForbidden(tag, "/pics/banner.jpg") >= 2)
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/pics/banner.jpg", CacheVariant.ORIG))
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/pics/banner.jpg", CacheVariant.THUMB_360))

            // Bucket classification & legacy wire-name compatibility
            assertEquals(
                CacheBucket.HOT_PREVIEW,
                LocalContentCache.classifyBucket(CacheVariant.THUMB_360, "/docs/huge.pdf", 20L * 1024L * 1024L)
            )
            assertEquals(
                CacheBucket.LARGE_MEDIA,
                LocalContentCache.classifyBucket(CacheVariant.ORIG, "/docs/spec.PDF", 1024L)
            )
            assertEquals(
                CacheBucket.LARGE_MEDIA,
                LocalContentCache.classifyBucket(
                    CacheVariant.ORIG,
                    "/media/clip.mp4",
                    LocalContentCache.LARGE_MEDIA_THRESHOLD_BYTES
                )
            )
            assertEquals(
                CacheBucket.HOT_PREVIEW,
                LocalContentCache.classifyBucket(CacheVariant.ORIG, "/src/A.kt", 1024L)
            )
            assertEquals(CacheBucket.HOT_PREVIEW, CacheBucket.fromWireName("ORIG"))
            assertEquals(CacheBucket.HOT_PREVIEW, CacheBucket.fromWireName("THUMB"))
            assertEquals(CacheBucket.HOT_PREVIEW, CacheBucket.fromWireName("HOT_PREVIEW"))
            assertEquals(CacheBucket.LARGE_MEDIA, CacheBucket.fromWireName("LARGE_MEDIA"))

            // TTL: LARGE_MEDIA (.pdf / >= 15 MiB) expires after 3 days;
            // HOT_PREVIEW (thumbnails + regular originals) survives 3 days and expires after 7 days
            val putPdf = h.contentCache.putBytes(tag, "/docs/report.pdf", "pdf-bytes".toByteArray(), CacheVariant.ORIG)
            assertTrue(putPdf is CachePutResult.Stored && putPdf.entry.bucket == CacheBucket.LARGE_MEDIA)
            val putThumb = h.contentCache.putBytes(
                tag,
                "/pics/t.jpg",
                "t".toByteArray(),
                CacheVariant.THUMB_144,
                responseThumbPx = 144
            )
            assertTrue(putThumb is CachePutResult.Stored && putThumb.entry.bucket == CacheBucket.HOT_PREVIEW)
            val putCode = h.contentCache.putBytes(tag, "/src/A.kt", "a".toByteArray(), CacheVariant.ORIG)
            assertTrue(putCode is CachePutResult.Stored && putCode.entry.bucket == CacheBucket.HOT_PREVIEW)

            h.nowMs.addAndGet(3L * 24L * 3600L * 1000L + 1000L)
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/docs/report.pdf", CacheVariant.ORIG))
            assertTrue(h.contentCache.lookup(tag, "/pics/t.jpg", CacheVariant.THUMB_144) is CacheLookupResult.Hit)
            assertTrue(h.contentCache.lookup(tag, "/src/A.kt", CacheVariant.ORIG) is CacheLookupResult.Hit)

            h.nowMs.addAndGet(4L * 24L * 3600L * 1000L + 1000L)
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/pics/t.jpg", CacheVariant.THUMB_144))
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/src/A.kt", CacheVariant.ORIG))

            // Dual-bucket independent LRU eviction under tight 5% free-space cap:
            // usableBytes = 600 KB -> 5% cap = 30 KB -> HOT_PREVIEW budget = 20 KB (2/3), LARGE_MEDIA budget = 10 KB (1/3)
            h.usableBytes.set(600L * 1024L)
            val (hotBudget, largeBudget) = h.privacyConfig.computeBucketBudgets()
            assertEquals(20L * 1024L, hotBudget)
            assertEquals(10L * 1024L, largeBudget)

            val hotChunk8k = ByteArray(8 * 1024) { 7 }
            val pdfChunk4k = ByteArray(4 * 1024) { 9 }

            // Populate HOT_PREVIEW (2x ~8 KB) and LARGE_MEDIA (2x ~4 KB)
            assertTrue(h.contentCache.putBytes(tag, "/lru/1.bin", hotChunk8k, CacheVariant.ORIG) is CachePutResult.Stored)
            assertTrue(h.contentCache.putBytes(tag, "/lru/2.bin", hotChunk8k, CacheVariant.ORIG) is CachePutResult.Stored)
            assertTrue(h.contentCache.putBytes(tag, "/pdf/p1.pdf", pdfChunk4k, CacheVariant.ORIG) is CachePutResult.Stored)
            assertTrue(h.contentCache.putBytes(tag, "/pdf/p2.pdf", pdfChunk4k, CacheVariant.ORIG) is CachePutResult.Stored)

            val bucketStats = h.contentCache.stats()
            assertTrue(bucketStats.hotPreviewDiskBytes > 0L)
            assertTrue(bucketStats.largeMediaDiskBytes > 0L)

            // Touch /lru/1.bin so /lru/2.bin becomes LRU in HOT_PREVIEW; insert /lru/3.bin -> evicts /lru/2.bin ONLY,
            // LARGE_MEDIA (.pdf) entries stay completely untouched!
            assertTrue(h.contentCache.lookup(tag, "/lru/1.bin") is CacheLookupResult.Hit)
            assertTrue(h.contentCache.putBytes(tag, "/lru/3.bin", hotChunk8k, CacheVariant.ORIG) is CachePutResult.Stored)
            assertTrue(h.contentCache.lookup(tag, "/lru/1.bin") is CacheLookupResult.Hit)
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/lru/2.bin"))
            assertTrue(h.contentCache.lookup(tag, "/lru/3.bin") is CacheLookupResult.Hit)
            assertTrue(h.contentCache.lookup(tag, "/pdf/p1.pdf") is CacheLookupResult.Hit)
            assertTrue(h.contentCache.lookup(tag, "/pdf/p2.pdf") is CacheLookupResult.Hit)

            // Touch /pdf/p1.pdf so /pdf/p2.pdf becomes LRU in LARGE_MEDIA; insert /pdf/p3.pdf -> evicts /pdf/p2.pdf ONLY,
            // HOT_PREVIEW entries (/lru/1.bin, /lru/3.bin) stay completely untouched!
            assertTrue(h.contentCache.lookup(tag, "/pdf/p1.pdf") is CacheLookupResult.Hit)
            assertTrue(h.contentCache.putBytes(tag, "/pdf/p3.pdf", pdfChunk4k, CacheVariant.ORIG) is CachePutResult.Stored)
            assertTrue(h.contentCache.lookup(tag, "/pdf/p1.pdf") is CacheLookupResult.Hit)
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/pdf/p2.pdf"))
            assertTrue(h.contentCache.lookup(tag, "/pdf/p3.pdf") is CacheLookupResult.Hit)
            assertTrue(h.contentCache.lookup(tag, "/lru/1.bin") is CacheLookupResult.Hit)
            assertTrue(h.contentCache.lookup(tag, "/lru/3.bin") is CacheLookupResult.Hit)
        } finally {
            h.cleanup()
        }
    }

    @Test
    fun t8_coldStartCrossHostBudget_loadsExistingHostEvictsOverBudgetAndPersistsDirtyHostIndex() {
        // usableBytes = 600 KB -> 5% effective cap = 30 KB -> HOT_PREVIEW budget = 20 KB (2/3)
        val h = TestHarness(freeBytes = 600L * 1024L)
        try {
            val (hotBudget, _) = h.privacyConfig.computeBucketBudgets()
            assertEquals(20L * 1024L, hotBudget)

            val hostATag = h.hostTag("host_a")
            val payloadA1 = ByteArray(8 * 1024) { 11 }
            val payloadA2 = ByteArray(8 * 1024) { 22 }
            assertTrue(h.contentCache.putBytes(hostATag, "/a/file1.bin", payloadA1, CacheVariant.ORIG) is CachePutResult.Stored)
            assertTrue(h.contentCache.putBytes(hostATag, "/a/file2.bin", payloadA2, CacheVariant.ORIG) is CachePutResult.Stored)

            // Cold-start instance #2: never accessed Host A, writes Host B pushing combined usage > 20 KB.
            val coldCache2 = LocalContentCache(
                rootDir = h.contentDir,
                crypto = h.crypto,
                privacyConfig = h.privacyConfig,
                currentHostEpochProvider = { h.activeHostEpoch.get() },
                clockMs = { h.nowMs.get() }
            )
            h.activeHostEpoch.incrementAndGet()
            val hostBTag = h.hostTag("host_b")
            val payloadB1 = ByteArray(8 * 1024) { 33 }
            assertTrue(coldCache2.putBytes(hostBTag, "/b/file1.bin", payloadB1, CacheVariant.ORIG) is CachePutResult.Stored)

            val statsAfterWrite = coldCache2.stats()
            assertTrue(
                "Cross-host HOT_PREVIEW bytes (${statsAfterWrite.hotPreviewDiskBytes}) must stay <= $hotBudget",
                statsAfterWrite.hotPreviewDiskBytes <= hotBudget
            )

            // Cold-start instance #3: reload every host's persisted index.enc from disk and verify
            // Host A's index.enc persisted the eviction of /a/file1.bin while keeping /a/file2.bin.
            val coldCache3 = LocalContentCache(
                rootDir = h.contentDir,
                crypto = h.crypto,
                privacyConfig = h.privacyConfig,
                currentHostEpochProvider = { h.activeHostEpoch.get() },
                clockMs = { h.nowMs.get() }
            )
            val hostATag3 = h.hostTag("host_a")
            val hostBTag3 = h.hostTag("host_b")
            assertEquals(
                "Evicted Host A entry must remain Miss after cold reload (dirty index persisted)",
                CacheLookupResult.Miss,
                coldCache3.lookup(hostATag3, "/a/file1.bin")
            )
            assertArrayEquals(payloadA2, coldCache3.readDecryptedBytes(hostATag3, "/a/file2.bin"))
            assertArrayEquals(payloadB1, coldCache3.readDecryptedBytes(hostBTag3, "/b/file1.bin"))
            assertTrue(coldCache3.stats().hotPreviewDiskBytes <= hotBudget)
        } finally {
            h.cleanup()
        }
    }

    // =========================================================================
    // T9 & T10: Privacy Modes, 5% Free Space Clamp, Sensitive Paths, Crypto-Shredding, Host Isolation
    // =========================================================================

    @Test
    fun t9_privacyModes_5PercentClamp_sensitivePaths_noCacheHeader_andCryptoShredding() {
        val h = TestHarness()
        try {
            val tag = h.hostTag("host_priv")

            // 1. Quota tiers & 5% dynamic free-space clamp
            assertEquals(CachePrivacyConfig.QUOTA_150_MB, h.privacyConfig.getConfiguredQuotaBytes())
            h.privacyConfig.setQuotaBytes(CachePrivacyConfig.QUOTA_300_MB)
            assertEquals(CachePrivacyConfig.QUOTA_300_MB, h.privacyConfig.getConfiguredQuotaBytes())
            // Device usable = 2 GB -> 5% cap = ~102.4 MB < 300 MB
            h.usableBytes.set(2L * 1024L * 1024L * 1024L)
            assertTrue(h.privacyConfig.isQuotaClampedByDeviceSpace())
            assertEquals((2L * 1024L * 1024L * 1024L * 0.05).toLong(), h.privacyConfig.computeEffectiveBudgetBytes())

            // Restore plenty of free space
            h.usableBytes.set(20L * 1024L * 1024L * 1024L)
            assertFalse(h.privacyConfig.isQuotaClampedByDeviceSpace())

            // 2. Sensitive paths & X-iFlyTerm-No-Cache MUST never persist and MUST purge existing cached copies
            val sensitiveSamples = listOf(
                "/app/.env",
                "/app/.env.production",
                "/app/.envrc",
                "/app/.env_local",
                "/app/.env-prod",
                "/home/u/.ssh/id_ed25519",
                "/home/u/.ssh/id_rsa.pub",
                "/certs/server.pem",
                "/certs/release.jks",
                "/certs/app.keystore",
                "/certs/vault.kdbx",
                "/certs/profile.mobileprovision",
                "/certs/backup.age",
                "/cfg/my_api_key.txt",
                "/cfg/db_password_dump.json",
                "/cfg/client_secret.yaml",
                "/cfg/auth_token.txt",
                "C:\\Users\\k\\.iflyterm\\web.json",
                "C:\\Users\\k\\.iflyterm\\admin.json",
                "C:\\Users\\k\\.iflyterm\\relay-secret.json",
                "C:\\Users\\k\\.iflyterm\\relay-identity.key",
                "/home/u/.claude/settings.json"
            )
            for (p in sensitiveSamples) {
                assertTrue("must detect sensitive path: $p", CacheSensitivityGuard.isSensitivePath(p))
                val res = h.contentCache.putBytes(tag, p, "sensitive-data".toByteArray())
                assertTrue("sensitive path must be rejected: $p", res is CachePutResult.Rejected)
            }

            // Normal file cached, then re-fetched with X-iFlyTerm-No-Cache: 1 -> old disk copy purged!
            assertTrue(h.contentCache.putBytes(tag, "/docs/report.txt", "v1".toByteArray()) is CachePutResult.Stored)
            assertTrue(h.contentCache.lookup(tag, "/docs/report.txt") is CacheLookupResult.Hit)
            val noCacheRes = h.contentCache.putBytes(
                tag,
                "/docs/report.txt",
                "v2-sensitive".toByteArray(),
                noCacheHeader = CacheSensitivityGuard.isNoCacheHeaderSet("1")
            )
            assertTrue(noCacheRes is CachePutResult.Rejected)
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/docs/report.txt"))

            // 3. Per-host noLocalCache equivalent to DISABLED
            val host2 = h.hostTag("host_other")
            assertTrue(h.contentCache.putBytes(tag, "/docs/keep.txt", "ok".toByteArray()) is CachePutResult.Stored)
            assertTrue(h.contentCache.putBytes(host2, "/docs/other.txt", "ok2".toByteArray()) is CachePutResult.Stored)
            h.hostNoLocalCacheMap["host_priv"] = true
            h.contentCache.invalidateHost("host_priv")
            assertFalse(h.privacyConfig.isDiskAllowed("host_priv"))
            assertFalse(h.privacyConfig.isMemoryAllowed("host_priv"))
            assertEquals(CacheLookupResult.Miss, h.contentCache.lookup(tag, "/docs/keep.txt"))
            // Other host untouched!
            assertTrue(h.contentCache.lookup(host2, "/docs/other.txt") is CacheLookupResult.Hit)
            h.hostNoLocalCacheMap["host_priv"] = false

            // 4. Switch ENCRYPTED_DISK -> MEMORY_ONLY shreds disk & writes only RAM
            val ephemFile = h.contentCache.createEphemeralTempFile(h.appCacheDir, ".pdf")
            ephemFile.writeBytes("temp-pdf".toByteArray())
            val legacyAudio = File(File(h.appCacheDir, LocalContentCache.DIR_LEGACY_INLINE_AUDIO), "old.mp3").apply {
                parentFile?.mkdirs()
                writeBytes("legacy".toByteArray())
            }
            val sharedTmp = File(File(h.appCacheDir, LocalContentCache.DIR_SHARED_TMP), "share.png").apply {
                parentFile?.mkdirs()
                writeBytes("share".toByteArray())
            }

            val switchReport = h.privacyConfig.switchModeWithCleanup(
                newMode = CachePrivacyMode.MEMORY_ONLY,
                crypto = h.crypto,
                contentCache = h.contentCache,
                snapshotCache = h.snapshotCache,
                ramCache = h.ramCache,
                auxiliaryDirsToClean = listOf(
                    File(h.appCacheDir, LocalContentCache.DIR_PREVIEW_EPHEMERAL),
                    File(h.appCacheDir, LocalContentCache.DIR_LEGACY_INLINE_AUDIO),
                    File(h.appCacheDir, LocalContentCache.DIR_SHARED_TMP)
                )
            )
            assertNotNull(switchReport)
            assertTrue(switchReport!!.newKeyEpoch > 1)
            assertFalse(ephemFile.exists())
            assertFalse(legacyAudio.exists())
            assertFalse(sharedTmp.exists())
            assertEquals(0L, h.contentCache.stats().totalDiskBytes)

            // In MEMORY_ONLY: put goes to RAM, zero disk files written
            val ramPut = h.contentCache.putBytes(tag, "/docs/ram.txt", "in-memory".toByteArray())
            assertTrue(ramPut is CachePutResult.Stored && ramPut.source == CacheHitSource.RAM)
            assertEquals(0L, h.contentCache.stats().totalDiskBytes)
            assertTrue(h.contentCache.stats().ramBytes > 0L)

            // 5. Switch to DISABLED clears RAM + blocks all caching
            h.privacyConfig.switchModeWithCleanup(
                newMode = CachePrivacyMode.DISABLED,
                crypto = h.crypto,
                contentCache = h.contentCache,
                snapshotCache = h.snapshotCache,
                ramCache = h.ramCache
            )
            assertEquals(0L, h.contentCache.stats().ramBytes)
            assertTrue(h.contentCache.putBytes(tag, "/docs/none.txt", "no".toByteArray()) is CachePutResult.Rejected)

            // 6. sweepLegacyAndEphemeral cleans legacy inline_audio and ephemeral dirs without touching external paths
            val eph2 = h.contentCache.createEphemeralTempFile(h.appCacheDir, ".mp4")
            val legacy2 = File(File(h.appCacheDir, LocalContentCache.DIR_LEGACY_INLINE_AUDIO), "a.mp3").apply {
                parentFile?.mkdirs()
                writeBytes("x".toByteArray())
            }
            val userDownloads = File(h.rootDir, "Download/iFlyTerm/saved_export.pdf").apply {
                parentFile?.mkdirs()
                writeBytes("user-owned".toByteArray())
            }
            h.contentCache.sweepLegacyAndEphemeral(h.appCacheDir, includeSharedExports = true)
            assertFalse(eph2.exists())
            assertFalse(legacy2.exists())
            assertTrue("user Download/iFlyTerm/ export must NEVER be touched", userDownloads.exists())
        } finally {
            h.cleanup()
        }
    }

    // =========================================================================
    // T11/T13/T14: EncryptedSnapshotCache + HostMetadataRamCache + Conversations Red-Line
    // =========================================================================

    @Test
    fun t14_encryptedSnapshotCache_namespacesIsolationAndConversationsForbidden() {
        val h = TestHarness()
        try {
            val tagA = h.hostTag("host_snap_a")
            val tagB = h.hostTag("host_snap_b")

            // Policy helpers
            assertTrue(EncryptedSnapshotCache.isSessionFilesCacheable(offset = 0, query = ""))
            assertFalse(EncryptedSnapshotCache.isSessionFilesCacheable(offset = 20, query = ""))
            assertFalse(EncryptedSnapshotCache.isSessionFilesCacheable(offset = 0, query = "foo"))
            assertTrue(EncryptedSnapshotCache.isRoundtableFinishedState("DONE"))
            assertTrue(EncryptedSnapshotCache.isRoundtableFinishedState("stopped"))
            assertFalse(EncryptedSnapshotCache.isRoundtableFinishedState("RUNNING"))

            // Hard red-line: GET /api/agy/conversations and real-time security endpoints MUST be rejected!
            val forbiddenKeys = listOf(
                "/api/agy/conversations",
                "conversations",
                "conversation_list",
                "/api/auth/pending",
                "/api/fed/approvals",
                "/api/fed/req/status",
                "/api/host/metrics",
                "/api/fed/audit",
                "/api/doctor/bundle"
            )
            for (fk in forbiddenKeys) {
                assertFalse(
                    "forbidden key must be rejected by EncryptedSnapshotCache: $fk",
                    h.snapshotCache.putUtf8(tagA, SnapshotNamespace.CHAT_TAIL, fk, "payload")
                )
                assertNull(h.snapshotCache.get(tagA, SnapshotNamespace.CHAT_TAIL, fk))
            }

            // Store all 3+1 supported namespaces and verify encrypted round-trip + host isolation
            assertTrue(h.snapshotCache.putUtf8(tagA, SnapshotNamespace.SESSION_FILES, "conv_1:page0", "files_json_a"))
            assertTrue(h.snapshotCache.putUtf8(tagA, SnapshotNamespace.CHAT_TAIL, "conv_1", "tail_items_a"))
            assertTrue(h.snapshotCache.putUtf8(tagA, SnapshotNamespace.ROUNDTABLE_FINISHED, "rt_99", "rt_done_a"))
            assertTrue(h.snapshotCache.putUtf8(tagB, SnapshotNamespace.CHAT_TAIL, "conv_1", "tail_items_b"))

            assertEquals("files_json_a", h.snapshotCache.get(tagA, SnapshotNamespace.SESSION_FILES, "conv_1:page0")?.payloadUtf8)
            assertEquals("tail_items_a", h.snapshotCache.get(tagA, SnapshotNamespace.CHAT_TAIL, "conv_1")?.payloadUtf8)
            assertEquals("rt_done_a", h.snapshotCache.get(tagA, SnapshotNamespace.ROUNDTABLE_FINISHED, "rt_99")?.payloadUtf8)
            assertEquals("tail_items_b", h.snapshotCache.get(tagB, SnapshotNamespace.CHAT_TAIL, "conv_1")?.payloadUtf8)

            // Stats aggregation across content + snapshot + auxiliary
            val stats = h.privacyConfig.collectStorageStats(
                contentCache = h.contentCache,
                snapshotCache = h.snapshotCache,
                ramCache = h.ramCache
            )
            assertTrue(stats.snapshotBytes > 0L)
            assertEquals(4, stats.snapshotEntryCount)

            // invalidateHost(host_snap_a) clears host A only, preserves host B
            h.snapshotCache.invalidateHost("host_snap_a")
            assertNull(h.snapshotCache.get(tagA, SnapshotNamespace.CHAT_TAIL, "conv_1"))
            assertEquals("tail_items_b", h.snapshotCache.get(tagB, SnapshotNamespace.CHAT_TAIL, "conv_1")?.payloadUtf8)
        } finally {
            h.cleanup()
        }
    }

    @Test
    fun t13_hostMetadataRamCache_ttlSwrPostWriteInvalidationHostSwitchAndForbiddenEndpoints() {
        val h = TestHarness()
        try {
            val tag = h.hostTag("host_ram_1")

            // Forbidden endpoints rejected
            assertFalse(h.ramCache.put(tag, "/api/agy/conversations", listOf("bad")))
            assertFalse(h.ramCache.put(tag, "/api/auth/pending", "secret"))
            assertFalse(h.ramCache.put(tag, "/api/doctor/bundle", "zip"))

            // Config metadata: fresh within 5 min, invalidated on write
            assertTrue(
                h.ramCache.put(
                    tag,
                    "/api/agy/roles/presets",
                    listOf("architect", "reviewer"),
                    ttlMs = HostMetadataRamCache.TTL_CONFIG_DEFAULT_MS,
                    namespace = HostMetadataRamCache.NS_CONFIG
                )
            )
            val hit1 = h.ramCache.get<List<String>>(tag, "/api/agy/roles/presets", HostMetadataRamCache.NS_CONFIG)
            assertTrue(hit1 is RamCacheLookup.Hit && hit1.fresh && hit1.value == listOf("architect", "reviewer"))

            // Post-write exact invalidation
            assertTrue(h.ramCache.invalidate("host_ram_1", "/api/agy/roles/presets", HostMetadataRamCache.NS_CONFIG))
            assertEquals(
                RamCacheLookup.Miss,
                h.ramCache.get<List<String>>(tag, "/api/agy/roles/presets", HostMetadataRamCache.NS_CONFIG)
            )

            // Monitor SWR: 15s fresh + 60s stale window
            assertTrue(
                h.ramCache.put(
                    tag,
                    "/api/agy/monitor",
                    "monitor-v1",
                    ttlMs = HostMetadataRamCache.TTL_MONITOR_MS,
                    namespace = HostMetadataRamCache.NS_MONITOR,
                    staleWindowMs = 60_000L
                )
            )
            h.nowMs.addAndGet(20_000L)
            assertEquals(
                RamCacheLookup.Miss,
                h.ramCache.get<String>(tag, "/api/agy/monitor", HostMetadataRamCache.NS_MONITOR, allowStale = false)
            )
            val staleHit = h.ramCache.get<String>(
                tag,
                "/api/agy/monitor",
                HostMetadataRamCache.NS_MONITOR,
                allowStale = true
            )
            assertTrue("expected stale SWR hit", staleHit is RamCacheLookup.Hit && !staleHit.fresh && staleHit.value == "monitor-v1")

            // Path completion cap (64 dirs max)
            for (i in 1..70) {
                assertTrue(
                    h.ramCache.put(
                        tag,
                        "dir:/work/d$i",
                        "entries_$i",
                        ttlMs = HostMetadataRamCache.TTL_FS_COMPLETE_MS,
                        namespace = HostMetadataRamCache.NS_FS_COMPLETE
                    )
                )
            }
            // Oldest entries (1..6) evicted, newest (70) retained
            assertNull(h.ramCache.getFreshOrNull<String>(tag, "dir:/work/d1", HostMetadataRamCache.NS_FS_COMPLETE))
            assertEquals(
                "entries_70",
                h.ramCache.getFreshOrNull<String>(tag, "dir:/work/d70", HostMetadataRamCache.NS_FS_COMPLETE)
            )

            // Host switch clears RAM metadata and epoch mismatch blocks stale writes
            h.ramCache.onHostSwitched("host_ram_2")
            assertEquals(0, h.ramCache.stats().entryCount)
            val staleTag = HostTag("host_ram_1", h.activeHostEpoch.get())
            h.activeHostEpoch.incrementAndGet()
            assertFalse(h.ramCache.put(staleTag, "/api/agy/commands", listOf("/help")))
        } finally {
            h.cleanup()
        }
    }
}
