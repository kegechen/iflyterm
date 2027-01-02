package io.qzz.ifly.agychat.cache

import io.qzz.ifly.agychat.ConnectionMode
import io.qzz.ifly.agychat.HostTag
import io.qzz.ifly.agychat.data.AgyApiClient
import io.qzz.ifly.agychat.data.ConditionalFileResponseMeta
import io.qzz.ifly.agychat.data.ConditionalFileResult
import io.qzz.ifly.agychat.data.HostProfile
import io.qzz.ifly.agychat.data.ResumeMetaView
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.BufferedReader
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.InputStreamReader
import java.net.InetAddress
import java.net.ServerSocket
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference

/**
 * Pure-JVM unit tests for Stage 2A host/cache wiring:
 * - [HostProfile.noLocalCache] default compatibility and privacy isolation
 * - [AgyApiClient.fetchFileConditional] (200 / 304 / 403 / 404 / thumb / no-cache / maxBytes / short-body truncation)
 * - [AgyApiClient.clearHostCaches] & [AgyApiClient.clearInactiveHostCaches]
 * - End-to-end auxiliary temp cleanup & Download/iFlyTerm preservation
 *
 * Strictly zero `org.json.*` and zero Android runtime dependencies.
 */
class HostCacheWiringTest {

    private data class RecordedRequest(
        val requestLine: String,
        val headers: Map<String, String>
    )

    private fun withSingleResponseServer(
        responseWriter: (RecordedRequest, java.io.OutputStream) -> Unit,
        block: (baseUrl: String, recorded: AtomicReference<RecordedRequest?>) -> Unit
    ) {
        val recorded = AtomicReference<RecordedRequest?>(null)
        ServerSocket(0, 4, InetAddress.getByName("127.0.0.1")).use { server ->
            val port = server.localPort
            val worker = Thread {
                runCatching {
                    server.accept().use { sock ->
                        sock.soTimeout = 5_000
                        val reader = BufferedReader(InputStreamReader(sock.getInputStream(), Charsets.ISO_8859_1))
                        val reqLine = reader.readLine().orEmpty()
                        val hdrs = LinkedHashMap<String, String>()
                        while (true) {
                            val line = reader.readLine() ?: break
                            if (line.isEmpty()) break
                            val colon = line.indexOf(':')
                            if (colon > 0) {
                                hdrs[line.substring(0, colon).trim().lowercase()] =
                                    line.substring(colon + 1).trim()
                            }
                        }
                        val req = RecordedRequest(reqLine, hdrs)
                        recorded.set(req)
                        val out = sock.getOutputStream()
                        responseWriter(req, out)
                        runCatching { out.flush() }
                    }
                }
            }.apply {
                isDaemon = true
                start()
            }
            try {
                block("http://127.0.0.1:$port", recorded)
            } finally {
                worker.join(3_000)
            }
        }
    }

    private fun newTestApiClient(baseUrl: String, hostId: String = "host_alpha_01", epoch: Long = 1L): AgyApiClient {
        val tag = HostTag(hostId, epoch)
        return AgyApiClient(
            baseUrlProvider = { baseUrl },
            hostTagProvider = { tag },
            localAuthInterceptor = null
        )
    }

    @Test
    fun hostProfile_noLocalCacheDefaultsFalseAndPreservesOtherFields() {
        val base = HostProfile(
            id = "host_alpha_01",
            name = "DevBox",
            mode = ConnectionMode.RELAY
        )
        assertFalse(base.noLocalCache)
        val privateHost = base.copy(noLocalCache = true)
        assertTrue(privateHost.noLocalCache)
        assertEquals("host_alpha_01", privateHost.id)
        assertEquals("DevBox", privateHost.name)
    }

    @Test
    fun fetchFileConditional_200Original_parsesHeadersAndStreamsExactBytes() {
        val payload = "hello encrypted local cache".toByteArray(Charsets.UTF_8)
        withSingleResponseServer(
            responseWriter = { _, out ->
                val header = buildString {
                    append("HTTP/1.1 200 OK\r\n")
                    append("Content-Type: text/plain; charset=utf-8\r\n")
                    append("Content-Length: ${payload.size}\r\n")
                    append("ETag: \"v1-abcdef0123456789\"\r\n")
                    append("X-File-Mtime-Ms: 1735689600123\r\n")
                    append("Cache-Control: private, no-store\r\n")
                    append("Connection: close\r\n\r\n")
                }
                out.write(header.toByteArray(Charsets.ISO_8859_1))
                out.write(payload)
            }
        ) { baseUrl, recorded ->
            val api = newTestApiClient(baseUrl)
            val baos = ByteArrayOutputStream()
            val res = api.fetchFileConditional(
                remotePath = "/work/notes.txt",
                hostTag = HostTag("host_alpha_01", 1L),
                output = baos
            )
            assertTrue("Expected Ok but got $res", res is ConditionalFileResult.Ok)
            val ok = res as ConditionalFileResult.Ok
            assertEquals("\"v1-abcdef0123456789\"", ok.etag)
            assertEquals(1735689600123L, ok.mtimeMs)
            assertFalse(ok.noCache)
            assertEquals(0, ok.thumbPx)
            assertEquals("text/plain", ok.contentType)
            assertEquals(payload.size.toLong(), ok.contentLength)
            assertEquals(payload.size.toLong(), ok.writtenBytes)
            assertFalse(ok.truncated)
            assertArrayEquals(payload, baos.toByteArray())
            val req = recorded.get()
            assertNotNull(req)
            assertTrue(req!!.requestLine.contains("/api/agy/file?path="))
            assertFalse(req.requestLine.contains("thumb="))
        }
    }

    @Test
    fun fetchFileConditional_200ThumbAndNoCacheHeadersParsedCorrectly() {
        val thumbBytes = ByteArray(128) { (it and 0xFF).toByte() }
        withSingleResponseServer(
            responseWriter = { _, out ->
                val header = buildString {
                    append("HTTP/1.1 200 OK\r\n")
                    append("Content-Type: image/jpeg\r\n")
                    append("Content-Length: ${thumbBytes.size}\r\n")
                    append("ETag: \"t1-360-1122334455667788\"\r\n")
                    append("X-File-Mtime-Ms: 1735689600999\r\n")
                    append("X-iFlyTerm-Thumb: 360\r\n")
                    append("X-iFlyTerm-No-Cache: 1\r\n")
                    append("Connection: close\r\n\r\n")
                }
                out.write(header.toByteArray(Charsets.ISO_8859_1))
                out.write(thumbBytes)
            }
        ) { baseUrl, recorded ->
            val api = newTestApiClient(baseUrl)
            val baos = ByteArrayOutputStream()
            val res = api.fetchFileConditional(
                remotePath = "/photos/pic.jpg",
                hostTag = HostTag("host_alpha_01", 1L),
                output = baos,
                thumbPx = 360
            )
            assertTrue("Expected Ok but got $res", res is ConditionalFileResult.Ok)
            val ok = res as ConditionalFileResult.Ok
            assertEquals(360, ok.thumbPx)
            assertTrue(ok.noCache)
            assertEquals("image/jpeg", ok.contentType)
            assertFalse(ok.truncated)
            assertArrayEquals(thumbBytes, baos.toByteArray())
            val req = recorded.get()
            assertNotNull(req)
            assertTrue(req!!.requestLine.contains("&thumb=360"))
        }
    }

    @Test
    fun fetchFileConditionalWithMeta_deliversParsedMetaBeforeReadingFirstBodyByte() {
        val payload = ByteArray(256) { ((it * 7 + 3) and 0xFF).toByte() }
        withSingleResponseServer(
            responseWriter = { _, out ->
                val header = buildString {
                    append("HTTP/1.1 200 OK\r\n")
                    append("Content-Type: image/jpeg; charset=binary\r\n")
                    append("Content-Length: ${payload.size}\r\n")
                    append("ETag: \"t1-360-meta123456\"\r\n")
                    append("X-File-Mtime-Ms: 1735689800456\r\n")
                    append("X-iFlyTerm-Thumb: 360\r\n")
                    append("X-iFlyTerm-No-Cache: 1\r\n")
                    append("Connection: close\r\n\r\n")
                }
                out.write(header.toByteArray(Charsets.ISO_8859_1))
                out.write(payload)
            }
        ) { baseUrl, recorded ->
            val api = newTestApiClient(baseUrl)
            val metaBeforeFirstByte = AtomicReference<ConditionalFileResponseMeta?>(null)
            val bodyOut = ByteArrayOutputStream()
            val res = api.fetchFileConditionalWithMeta(
                remotePath = "/photos/secret_thumb.jpg",
                hostTag = HostTag("host_alpha_01", 1L),
                thumbPx = 360
            ) { input, meta ->
                // Inspect response metadata BEFORE reading a single byte from input.
                assertEquals("bodyOut must be empty before first read", 0, bodyOut.size())
                metaBeforeFirstByte.set(meta)
                val buf = ByteArray(64)
                var total = 0L
                while (true) {
                    val n = input.read(buf)
                    if (n <= 0) break
                    bodyOut.write(buf, 0, n)
                    total += n
                }
                total
            }
            val meta = metaBeforeFirstByte.get()
            assertNotNull("sink must receive ConditionalFileResponseMeta before reading body", meta)
            assertTrue(meta!!.noCache)
            assertEquals("\"t1-360-meta123456\"", meta.etag)
            assertEquals(1735689800456L, meta.mtimeMs)
            assertEquals("image/jpeg", meta.contentType)
            assertEquals(360, meta.thumbPx)
            assertEquals(payload.size.toLong(), meta.contentLength)

            assertTrue("Expected Ok but got $res", res is ConditionalFileResult.Ok)
            val ok = res as ConditionalFileResult.Ok
            assertTrue(ok.noCache)
            assertEquals("\"t1-360-meta123456\"", ok.etag)
            assertEquals(1735689800456L, ok.mtimeMs)
            assertEquals("image/jpeg", ok.contentType)
            assertEquals(360, ok.thumbPx)
            assertEquals(payload.size.toLong(), ok.contentLength)
            assertEquals(payload.size.toLong(), ok.writtenBytes)
            assertFalse(ok.truncated)
            assertArrayEquals(payload, bodyOut.toByteArray())
            assertTrue(recorded.get()!!.requestLine.contains("&thumb=360"))
        }
    }

    @Test
    fun fetchFileConditional_304NotModified_sendsIfNoneMatchAndSkipsSink() {
        val sinkCalled = AtomicBoolean(false)
        withSingleResponseServer(
            responseWriter = { _, out ->
                val header = buildString {
                    append("HTTP/1.1 304 Not Modified\r\n")
                    append("ETag: \"v1-sameetag12345678\"\r\n")
                    append("X-File-Mtime-Ms: 1735689700000\r\n")
                    append("Connection: close\r\n\r\n")
                }
                out.write(header.toByteArray(Charsets.ISO_8859_1))
            }
        ) { baseUrl, recorded ->
            val api = newTestApiClient(baseUrl)
            val res = api.fetchFileConditional(
                remotePath = "/work/code.kt",
                hostTag = HostTag("host_alpha_01", 1L),
                ifNoneMatch = "\"v1-sameetag12345678\""
            ) { _, _ ->
                sinkCalled.set(true)
                0L
            }
            assertTrue("Expected NotModified but got $res", res is ConditionalFileResult.NotModified)
            val nm = res as ConditionalFileResult.NotModified
            assertEquals("\"v1-sameetag12345678\"", nm.etag)
            assertEquals(1735689700000L, nm.mtimeMs)
            assertFalse(sinkCalled.get())
            assertEquals("\"v1-sameetag12345678\"", recorded.get()?.headers?.get("if-none-match"))
        }
    }

    @Test
    fun fetchFileConditional_403And404_returnGoneOrForbidden() {
        for (statusCode in listOf(403, 404)) {
            val body = "denied_$statusCode".toByteArray(Charsets.UTF_8)
            withSingleResponseServer(
                responseWriter = { _, out ->
                    val header = buildString {
                        append("HTTP/1.1 $statusCode Error\r\n")
                        append("Content-Type: text/plain\r\n")
                        append("Content-Length: ${body.size}\r\n")
                        append("Connection: close\r\n\r\n")
                    }
                    out.write(header.toByteArray(Charsets.ISO_8859_1))
                    out.write(body)
                }
            ) { baseUrl, _ ->
                val api = newTestApiClient(baseUrl)
                val res = api.fetchFileConditional(
                    remotePath = "/work/gone.txt",
                    hostTag = HostTag("host_alpha_01", 1L),
                    output = ByteArrayOutputStream()
                )
                assertTrue("Expected GoneOrForbidden for $statusCode, got $res", res is ConditionalFileResult.GoneOrForbidden)
                val gof = res as ConditionalFileResult.GoneOrForbidden
                assertEquals(statusCode, gof.httpCode)
                assertEquals("denied_$statusCode", gof.message)
            }
        }
    }

    @Test
    fun fetchFileConditional_maxBytesTruncationAndExactBoundary() {
        val fullPayload = ByteArray(1024) { (it % 251).toByte() }

        // Case 1: maxBytes < payload size -> truncated = true
        withSingleResponseServer(
            responseWriter = { _, out ->
                val header = buildString {
                    append("HTTP/1.1 200 OK\r\n")
                    append("Content-Type: text/plain\r\n")
                    append("Content-Length: ${fullPayload.size}\r\n")
                    append("Connection: close\r\n\r\n")
                }
                out.write(header.toByteArray(Charsets.ISO_8859_1))
                out.write(fullPayload)
            }
        ) { baseUrl, _ ->
            val api = newTestApiClient(baseUrl)
            val baos = ByteArrayOutputStream()
            val res = api.fetchFileConditional(
                remotePath = "/work/large.log",
                hostTag = HostTag("host_alpha_01", 1L),
                output = baos,
                maxBytes = 256L
            )
            assertTrue(res is ConditionalFileResult.Ok)
            val ok = res as ConditionalFileResult.Ok
            assertTrue("Truncated flag must be true when maxBytes reached", ok.truncated)
            assertEquals(256L, ok.writtenBytes)
            assertEquals(1024L, ok.contentLength)
            assertEquals(256, baos.size())
        }

        // Case 2: maxBytes == payload size (no Content-Length) -> truncated = false
        withSingleResponseServer(
            responseWriter = { _, out ->
                val header = buildString {
                    append("HTTP/1.1 200 OK\r\n")
                    append("Content-Type: text/plain\r\n")
                    append("Connection: close\r\n\r\n")
                }
                out.write(header.toByteArray(Charsets.ISO_8859_1))
                out.write(fullPayload)
            }
        ) { baseUrl, _ ->
            val api = newTestApiClient(baseUrl)
            val baos = ByteArrayOutputStream()
            val res = api.fetchFileConditional(
                remotePath = "/work/exact.log",
                hostTag = HostTag("host_alpha_01", 1L),
                output = baos,
                maxBytes = fullPayload.size.toLong()
            )
            assertTrue(res is ConditionalFileResult.Ok)
            val ok = res as ConditionalFileResult.Ok
            assertFalse("Exact maxBytes match must not be marked truncated", ok.truncated)
            assertEquals(fullPayload.size.toLong(), ok.writtenBytes)
            assertArrayEquals(fullPayload, baos.toByteArray())
        }
    }

    @Test
    fun fetchFileConditional_shortServerBodyMarksTruncatedAndRejectedByOrigCache() {
        val partial = ByteArray(200) { 0x41 }
        withSingleResponseServer(
            responseWriter = { _, out ->
                val header = buildString {
                    append("HTTP/1.1 200 OK\r\n")
                    append("Content-Type: application/octet-stream\r\n")
                    append("Content-Length: 1000\r\n")
                    append("ETag: \"v1-shortbody1234567\"\r\n")
                    append("Connection: close\r\n\r\n")
                }
                out.write(header.toByteArray(Charsets.ISO_8859_1))
                out.write(partial)
                // Prematurely close socket after 200 of 1000 declared bytes.
            }
        ) { baseUrl, _ ->
            val api = newTestApiClient(baseUrl)
            val baos = ByteArrayOutputStream()
            val res = api.fetchFileConditional(
                remotePath = "/work/cut.bin",
                hostTag = HostTag("host_alpha_01", 1L),
                output = baos
            )
            assertTrue("Expected truncated Ok on premature EOF, got $res", res is ConditionalFileResult.Ok)
            val ok = res as ConditionalFileResult.Ok
            assertTrue(ok.truncated)
            assertEquals(1000L, ok.contentLength)
            assertEquals(200L, ok.writtenBytes)

            // Verify LocalContentCache rejects truncated payload for ORIG.
            val tmpRoot = File(System.getProperty("java.io.tmpdir"), "ift-wiring-test-${System.nanoTime()}").apply { mkdirs() }
            try {
                val cfg = CachePrivacyConfig(
                    prefs = InMemoryCachePrefsStore(),
                    freeBytesProvider = { 20L * 1024L * 1024L * 1024L }
                )
                val crypto = ChunkedCacheCrypto(InMemoryCacheKeyProvider(), cfg)
                val cache = LocalContentCache(
                    rootDir = File(tmpRoot, "preview_cache"),
                    crypto = crypto,
                    privacyConfig = cfg,
                    currentHostEpochProvider = { 1L }
                )
                val putRes = cache.putBytes(
                    hostTag = HostTag("host_alpha_01", 1L),
                    remotePath = "/work/cut.bin",
                    bytes = baos.toByteArray(),
                    variant = CacheVariant.ORIG,
                    etag = ok.etag,
                    truncated = ok.truncated,
                    expectedContentLength = ok.contentLength
                )
                assertTrue("Truncated ORIG must be rejected: $putRes", putRes is CachePutResult.Rejected)
            } finally {
                CachePrivacyConfig.deleteRecursively(tmpRoot)
            }
        }
    }

    @Test
    fun apiClient_clearHostCachesAndClearInactiveHostCaches_isolateActiveHost() {
        val api = newTestApiClient("http://127.0.0.1:1")
        val metaA = AgyApiClient.RemoteFileMeta(bytes = 123L, etag = "\"a\"")
        val metaB = AgyApiClient.RemoteFileMeta(bytes = 456L, etag = "\"b\"")
        val resumeA = ResumeMetaView(resumeCwd = "/a", resumeCmd = "agy")
        val resumeB = ResumeMetaView(resumeCwd = "/b", resumeCmd = "claude")

        api.updateCachedFileMeta("host_a", "/a.txt", metaA)
        api.updateCachedFileMeta("host_b", "/b.txt", metaB)
        api.putCachedResumeMeta("host_a", "conv_1", resumeA)
        api.putCachedResumeMeta("host_b", "conv_2", resumeB)

        // Clear only host_b -> host_a stays intact
        api.clearHostCaches("host_b")
        assertNotNull(api.getCachedFileMeta("host_a", "/a.txt"))
        assertNotNull(api.getCachedResumeMeta("host_a", "conv_1"))
        assertNull(api.getCachedFileMeta("host_b", "/b.txt"))
        assertNull(api.getCachedResumeMeta("host_b", "conv_2"))

        // Re-add host_b, then clearInactiveHostCaches(active = "host_b") -> host_a removed, host_b kept
        api.updateCachedFileMeta("host_b", "/b.txt", metaB)
        api.putCachedResumeMeta("host_b", "conv_2", resumeB)
        api.clearInactiveHostCaches("host_b")
        assertNull(api.getCachedFileMeta("host_a", "/a.txt"))
        assertNull(api.getCachedResumeMeta("host_a", "conv_1"))
        assertNotNull(api.getCachedFileMeta("host_b", "/b.txt"))
        assertNotNull(api.getCachedResumeMeta("host_b", "conv_2"))

        // clearInactiveHostCaches(null) wipes all
        api.clearInactiveHostCaches(null)
        assertNull(api.getCachedFileMeta("host_b", "/b.txt"))
        assertNull(api.getCachedResumeMeta("host_b", "conv_2"))
    }

    @Test
    fun noLocalCacheToggleAndWipe_cleanAuxiliaryDirsWithoutTouchingUserDownloads() {
        val root = File(System.getProperty("java.io.tmpdir"), "ift-wiring-wipe-${System.nanoTime()}").apply { mkdirs() }
        try {
            val noLocalMap = ConcurrentHashMap<String, Boolean>()
            val epoch = AtomicLong(1L)
            val cfg = CachePrivacyConfig(
                prefs = InMemoryCachePrefsStore(),
                freeBytesProvider = { 20L * 1024L * 1024L * 1024L },
                hostNoLocalCacheProvider = { noLocalMap[it] == true }
            )
            val crypto = ChunkedCacheCrypto(InMemoryCacheKeyProvider(), cfg)
            val contentCache = LocalContentCache(
                rootDir = File(root, "preview_cache"),
                crypto = crypto,
                privacyConfig = cfg,
                currentHostEpochProvider = { epoch.get() }
            )
            val snapshotCache = EncryptedSnapshotCache(
                rootDir = File(root, "struct_cache"),
                crypto = crypto,
                privacyConfig = cfg,
                currentHostEpochProvider = { epoch.get() }
            )
            val ramCache = HostMetadataRamCache(
                privacyConfig = cfg,
                currentHostEpochProvider = { epoch.get() }
            )

            val tagA = HostTag("host_a", 1L)
            val tagB = HostTag("host_b", 1L)
            assertTrue(contentCache.putBytes(tagA, "/a.txt", "AAA".toByteArray()) is CachePutResult.Stored)
            assertTrue(contentCache.putBytes(tagB, "/b.txt", "BBB".toByteArray()) is CachePutResult.Stored)
            assertTrue(snapshotCache.putUtf8(tagA, SnapshotNamespace.SESSION_FILES, "s1", """{"ok":true}"""))
            assertTrue(ramCache.put(tagA, "/api/voice/status", "ok"))

            // Enabling noLocalCache on host_a immediately blocks caching & invalidates host_a without touching host_b
            noLocalMap["host_a"] = true
            contentCache.invalidateHost("host_a")
            snapshotCache.invalidateHost("host_a")
            ramCache.invalidateHost("host_a")

            assertFalse(cfg.isDiskAllowed("host_a"))
            assertFalse(cfg.isMemoryAllowed("host_a"))
            assertEquals(CacheLookupResult.Miss, contentCache.lookup(tagA, "/a.txt"))
            assertNull(snapshotCache.get(tagA, SnapshotNamespace.SESSION_FILES, "s1"))
            assertEquals(RamCacheLookup.Miss, ramCache.get<String>(tagA, "/api/voice/status"))
            assertTrue(contentCache.lookup(tagB, "/b.txt") is CacheLookupResult.Hit)

            // Populate auxiliary temp dirs + simulated user Download/iFlyTerm/ saved file
            val appCache = File(root, "cacheDir").apply { mkdirs() }
            val auxDirs = listOf(
                File(appCache, LocalContentCache.DIR_PREVIEW_EPHEMERAL),
                File(appCache, LocalContentCache.DIR_PREVIEW_TMP),
                File(appCache, LocalContentCache.DIR_LEGACY_INLINE_AUDIO),
                File(appCache, LocalContentCache.DIR_SHARED_TMP),
                File(appCache, "shared_exports"),
                File(appCache, "inline_images"),
                File(appCache, "sound_packs")
            )
            auxDirs.forEach { d ->
                d.mkdirs()
                File(d, "temp.dat").writeBytes(ByteArray(512) { 7 })
            }
            val userSavedFile = File(File(root, "Download/iFlyTerm").apply { mkdirs() }, "report.pdf")
            userSavedFile.writeText("user_exported_document")

            val beforeStats = cfg.collectStorageStats(contentCache, snapshotCache, ramCache, auxDirs)
            assertEquals(512L * auxDirs.size, beforeStats.auxiliaryTempBytes)
            assertTrue(beforeStats.hotPreviewBucketBytes > 0L)

            val report = cfg.orchestrateCryptoShredAll(
                crypto = crypto,
                contentCache = contentCache,
                snapshotCache = snapshotCache,
                ramCache = ramCache,
                auxiliaryDirsToClean = auxDirs,
                reason = "test_wipe"
            )
            assertTrue(report.freedDiskBytes >= 512L * auxDirs.size)
            val afterStats = cfg.collectStorageStats(contentCache, snapshotCache, ramCache, auxDirs)
            assertEquals(0L, afterStats.totalDiskBytes)
            assertEquals(0L, afterStats.memoryRamBytes)

            // Red-line: user-saved Download/iFlyTerm/ file must be completely intact
            assertTrue(userSavedFile.exists())
            assertEquals("user_exported_document", userSavedFile.readText())
        } finally {
            CachePrivacyConfig.deleteRecursively(root)
        }
    }
}
