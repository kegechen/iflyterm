package io.qzz.ifly.agychat.voice

import kotlinx.coroutines.CancellationException
import okhttp3.OkHttpClient
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.BufferedReader
import java.io.File
import java.io.IOException
import java.io.InputStreamReader
import java.io.OutputStream
import java.net.InetAddress
import java.net.ServerSocket
import java.security.MessageDigest
import java.util.Locale
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger

/**
 * Pure-JVM tests for REQ-1827-12 unified model download engine:
 * - EWMA transfer speed smoothing, stall decay & non-monotonic reset
 * - Unified badge (`5%` / `校验中` / `已暂停`) and meta (`1.4 / 27.0 MB · 1.8 MB/s`) formatting
 * - True HTTP Range 206 Partial Content resume, 200 OK full rewrite, 416 Range recovery
 * - Fail-Closed 206 missing/misaligned Content-Range, premature EOF preserving `.part`,
 *   pause keeping `.part` & resume, mirror fallback + Fail-Closed SHA-256
 */
class VoiceModelDownloadLogicTest {

    @get:Rule
    val tempFolder = TemporaryFolder()

    private val client = OkHttpClient.Builder()
        .connectTimeout(5, TimeUnit.SECONDS)
        .readTimeout(5, TimeUnit.SECONDS)
        .build()

    private data class MiniReq(
        val path: String,
        val headers: Map<String, String>
    ) {
        fun header(name: String): String? = headers[name.lowercase(Locale.US)]
    }

    /**
     * Minimal pure-JDK `ServerSocket` HTTP/1.1 test server (compatible with Android unit test
     * bootclasspath where `com.sun.net.httpserver` is excluded).
     */
    private class MiniHttpServer(
        private val handler: (req: MiniReq, out: OutputStream) -> Unit
    ) : AutoCloseable {
        private val socket = ServerSocket(0, 16, InetAddress.getByName("127.0.0.1"))
        @Volatile
        private var closed = false
        val port: Int get() = socket.localPort

        private val acceptThread = Thread({
            while (!closed) {
                val conn = try {
                    socket.accept()
                } catch (_: Throwable) {
                    break
                }
                Thread({
                    conn.use { s ->
                        s.soTimeout = 5000
                        val reader = BufferedReader(InputStreamReader(s.getInputStream(), Charsets.ISO_8859_1))
                        val reqLine = reader.readLine() ?: return@use
                        val path = reqLine.split(' ').getOrNull(1) ?: "/"
                        val headers = LinkedHashMap<String, String>()
                        while (true) {
                            val line = reader.readLine() ?: break
                            if (line.isEmpty()) break
                            val idx = line.indexOf(':')
                            if (idx > 0) {
                                headers[line.substring(0, idx).trim().lowercase(Locale.US)] =
                                    line.substring(idx + 1).trim()
                            }
                        }
                        runCatching {
                            handler(MiniReq(path, headers), s.getOutputStream())
                            s.getOutputStream().flush()
                        }
                    }
                }, "mini-http-worker").apply { isDaemon = true; start() }
            }
        }, "mini-http-accept").apply { isDaemon = true; start() }

        override fun close() {
            closed = true
            runCatching { socket.close() }
            runCatching { acceptThread.interrupt() }
        }
    }

    private fun writeHttpResponse(
        out: OutputStream,
        statusLine: String,
        extraHeaders: List<String> = emptyList(),
        contentLength: Long? = null,
        bodyWriter: ((OutputStream) -> Unit)? = null
    ) {
        val sb = StringBuilder()
        sb.append("HTTP/1.1 ").append(statusLine).append("\r\n")
        sb.append("Connection: close\r\n")
        if (contentLength != null) {
            sb.append("Content-Length: ").append(contentLength).append("\r\n")
        }
        for (h in extraHeaders) {
            sb.append(h).append("\r\n")
        }
        sb.append("\r\n")
        out.write(sb.toString().toByteArray(Charsets.ISO_8859_1))
        out.flush()
        bodyWriter?.invoke(out)
        out.flush()
    }

    private fun sha256Hex(bytes: ByteArray): String {
        val digest = MessageDigest.getInstance("SHA-256").digest(bytes)
        return digest.joinToString("") { "%02x".format(it) }
    }

    // ── 1. EWMA Speed Tracker & Formatting ───────────────────────────────────

    @Test
    fun speedTrackerSmoothsWithEwmaAndResetsOnStallOrRestart() {
        val tracker = VoiceModelDownloadLogic.DownloadSpeedTracker(
            alpha = 0.5,
            minSampleIntervalMs = 250L,
            stallTimeoutMs = 2000L
        )
        tracker.reset(initialBytes = 0L, nowMs = 1000L)
        assertEquals(0L, tracker.onProgress(100_000L, nowMs = 1100L))
        assertEquals(1_000_000L, tracker.onProgress(1_000_000L, nowMs = 2000L))
        assertEquals(1_500_000L, tracker.onProgress(3_000_000L, nowMs = 3000L))
        assertEquals(0L, tracker.onProgress(3_000_000L, nowMs = 5500L))
        assertEquals(0L, tracker.onProgress(500_000L, nowMs = 6000L))
        assertEquals(500_000L, tracker.onProgress(1_000_000L, nowMs = 7000L))
    }

    @Test
    fun formattingProducesExactDownloadManagerAlignedStrings() {
        assertEquals("", VoiceModelDownloadLogic.formatSpeed(0L))
        assertEquals("512 B/s", VoiceModelDownloadLogic.formatSpeed(512L))
        assertEquals("64.0 KB/s", VoiceModelDownloadLogic.formatSpeed(64L * 1024L))
        assertEquals("512 KB/s", VoiceModelDownloadLogic.formatSpeed(512L * 1024L))
        assertEquals("1.8 MB/s", VoiceModelDownloadLogic.formatSpeed((1.8 * 1024 * 1024).toLong()))

        val total = 27L * 1024L * 1024L
        val done = (1.4 * 1024 * 1024).toLong()
        assertEquals("5%", VoiceModelDownloadLogic.formatBadgeText(active = true, paused = false, verifying = false, bytesDone = done, bytesTotal = total))
        assertFalse(VoiceModelDownloadLogic.formatBadgeText(active = true, paused = false, verifying = false, bytesDone = done, bytesTotal = total).contains("下载中"))
        assertEquals("校验中", VoiceModelDownloadLogic.formatBadgeText(active = true, paused = false, verifying = true, bytesDone = total, bytesTotal = total))
        assertEquals("已暂停", VoiceModelDownloadLogic.formatBadgeText(active = false, paused = true, verifying = false, bytesDone = done, bytesTotal = total))
        assertEquals("连接中", VoiceModelDownloadLogic.formatBadgeText(active = true, paused = false, verifying = false, bytesDone = 0L, bytesTotal = 0L))

        assertEquals(
            "1.4 / 27.0 MB · 1.8 MB/s",
            VoiceModelDownloadLogic.formatProgressMeta(done, total, (1.8 * 1024 * 1024).toLong(), verifying = false, paused = false)
        )
        assertEquals(
            "1.4 / 27.0 MB · 连接中",
            VoiceModelDownloadLogic.formatProgressMeta(done, total, 0L, verifying = false, paused = false)
        )
        assertEquals(
            "已暂停 · 1.4 / 27.0 MB",
            VoiceModelDownloadLogic.formatProgressMeta(done, total, 0L, verifying = false, paused = true)
        )
        assertEquals(
            "正在校验文件完整性…",
            VoiceModelDownloadLogic.formatProgressMeta(total, total, 0L, verifying = true, paused = false)
        )
    }

    // ── 2. HTTP Range 206 Partial Content Resume ─────────────────────────────

    @Test
    fun httpRange206AppendsFromPartOffsetAndVerifiesSha256() {
        val payload = ByteArray(128 * 1024) { (it * 31 + 7).toByte() }
        val expectedSha = sha256Hex(payload)
        val initialChunk = 40 * 1024
        val seenRange = AtomicBoolean(false)

        MiniHttpServer { req, out ->
            if (req.header("Range") == "bytes=$initialChunk-") {
                seenRange.set(true)
                val slice = payload.copyOfRange(initialChunk, payload.size)
                writeHttpResponse(
                    out = out,
                    statusLine = "206 Partial Content",
                    extraHeaders = listOf("Content-Range: bytes $initialChunk-${payload.size - 1}/${payload.size}"),
                    contentLength = slice.size.toLong()
                ) { it.write(slice) }
            } else {
                writeHttpResponse(out, "200 OK", contentLength = payload.size.toLong()) { it.write(payload) }
            }
        }.use { server ->
            val partFile = File(tempFolder.root, "speaker.onnx.part")
            partFile.writeBytes(payload.copyOfRange(0, initialChunk))

            val url = "http://127.0.0.1:${server.port}/model.onnx"
            VoiceModelDownloadLogic.downloadFromMirrorsWithResumeAndSha256(
                client = client,
                urls = listOf(url),
                destPartFile = partFile,
                expectedBytes = payload.size.toLong(),
                expectedSha256 = expectedSha,
                stageLabel = "声纹模型",
                isCancelled = { false }
            ) { _, _, _ -> }

            assertTrue("Expected Range header on resume", seenRange.get())
            assertArrayEquals(payload, partFile.readBytes())
        }
    }

    // ── 3. HTTP 200 OK Rewrite From Byte 0 ───────────────────────────────────

    @Test
    fun http200IgnoresRangeAndRewritesCleanlyFromZero() {
        val payload = ByteArray(64 * 1024) { (it * 17 + 3).toByte() }
        val expectedSha = sha256Hex(payload)

        MiniHttpServer { _, out ->
            writeHttpResponse(out, "200 OK", contentLength = payload.size.toLong()) { it.write(payload) }
        }.use { server ->
            val partFile = File(tempFolder.root, "partial_200.part")
            partFile.writeBytes(ByteArray(12_345) { 0x55 })

            val url = "http://127.0.0.1:${server.port}/no-range.onnx"
            VoiceModelDownloadLogic.downloadFromMirrorsWithResumeAndSha256(
                client = client,
                urls = listOf(url),
                destPartFile = partFile,
                expectedBytes = payload.size.toLong(),
                expectedSha256 = expectedSha,
                stageLabel = "声纹模型",
                isCancelled = { false }
            ) { _, _, _ -> }

            assertArrayEquals(payload, partFile.readBytes())
        }
    }

    // ── 4. HTTP 416 Range Not Satisfiable Cleanup + Auto-Retry From 0 ────────

    @Test
    fun http416DeletesStalePartAndRetriesCleanlyFromZero() {
        val payload = ByteArray(48 * 1024) { (it * 13 + 9).toByte() }
        val expectedSha = sha256Hex(payload)
        val reqCount = AtomicInteger(0)

        MiniHttpServer { req, out ->
            val n = reqCount.incrementAndGet()
            if (n == 1 && req.header("Range") != null) {
                writeHttpResponse(out, "416 Range Not Satisfiable", contentLength = 0L)
            } else {
                writeHttpResponse(out, "200 OK", contentLength = payload.size.toLong()) { it.write(payload) }
            }
        }.use { server ->
            val partFile = File(tempFolder.root, "stale_416.part")
            partFile.writeBytes(ByteArray(20 * 1024) { 0x7A })

            val url = "http://127.0.0.1:${server.port}/range416.onnx"
            VoiceModelDownloadLogic.downloadFromMirrorsWithResumeAndSha256(
                client = client,
                urls = listOf(url),
                destPartFile = partFile,
                expectedBytes = payload.size.toLong(),
                expectedSha256 = expectedSha,
                stageLabel = "声纹模型",
                isCancelled = { false }
            ) { _, _, _ -> }

            assertEquals(2, reqCount.get())
            assertArrayEquals(payload, partFile.readBytes())
        }
    }

    // ── 5. Pause Preserves .part & Resume Completes ──────────────────────────

    @Test
    fun pausePreservesPartFileAndResumeCompletesExactPayload() {
        val payload = ByteArray(256 * 1024) { (it * 29 + 5).toByte() }
        val expectedSha = sha256Hex(payload)
        val sawResumeRange = AtomicBoolean(false)

        MiniHttpServer { req, out ->
            val start = req.header("Range")?.removePrefix("bytes=")?.substringBefore('-')?.toIntOrNull() ?: 0
            if (start > 0) {
                sawResumeRange.set(true)
                val slice = payload.copyOfRange(start, payload.size)
                writeHttpResponse(
                    out = out,
                    statusLine = "206 Partial Content",
                    extraHeaders = listOf("Content-Range: bytes $start-${payload.size - 1}/${payload.size}"),
                    contentLength = slice.size.toLong()
                ) { bodyOut ->
                    bodyOut.write(slice)
                }
            } else {
                writeHttpResponse(out, "200 OK", contentLength = payload.size.toLong()) { bodyOut ->
                    // Send 64 KB immediately so client definitely writes >=32 KB to .part, then pace tail chunks
                    // so the deterministic pause predicate triggers well before EOF.
                    bodyOut.write(payload, 0, 64 * 1024)
                    bodyOut.flush()
                    var off = 64 * 1024
                    while (off < payload.size) {
                        Thread.sleep(40)
                        val len = minOf(16 * 1024, payload.size - off)
                        bodyOut.write(payload, off, len)
                        bodyOut.flush()
                        off += len
                    }
                }
            }
        }.use { server ->
            val partFile = File(tempFolder.root, "pausable.part")
            val url = "http://127.0.0.1:${server.port}/stream.onnx"

            var cancelled = false
            try {
                VoiceModelDownloadLogic.downloadFromMirrorsWithResumeAndSha256(
                    client = client,
                    urls = listOf(url),
                    destPartFile = partFile,
                    expectedBytes = payload.size.toLong(),
                    expectedSha256 = expectedSha,
                    stageLabel = "声纹模型",
                    isCancelled = { partFile.isFile && partFile.length() >= 32 * 1024L }
                ) { _, _, _ -> }
            } catch (_: CancellationException) {
                cancelled = true
            }

            assertTrue("Expected CancellationException on pause", cancelled)
            assertTrue("Expected .part preserved on pause", partFile.isFile && partFile.length() >= 32 * 1024L)
            assertTrue("Expected partial bytes < total", partFile.length() < payload.size.toLong())

            VoiceModelDownloadLogic.downloadFromMirrorsWithResumeAndSha256(
                client = client,
                urls = listOf(url),
                destPartFile = partFile,
                expectedBytes = payload.size.toLong(),
                expectedSha256 = expectedSha,
                stageLabel = "声纹模型",
                isCancelled = { false }
            ) { _, _, _ -> }

            assertTrue("Expected Range resume after pause", sawResumeRange.get())
            assertArrayEquals(payload, partFile.readBytes())
        }
    }

    // ── 6. Mirror Fallback & SHA-256 Fail-Closed ─────────────────────────────

    @Test
    fun sha256MismatchDeletesCorruptPartAndFallsBackToHealthyMirror() {
        val goodPayload = ByteArray(32 * 1024) { (it * 7 + 1).toByte() }
        val badPayload = ByteArray(32 * 1024) { 0x11 }
        val expectedSha = sha256Hex(goodPayload)

        MiniHttpServer { req, out ->
            if (req.path == "/bad") {
                writeHttpResponse(out, "200 OK", contentLength = badPayload.size.toLong()) { it.write(badPayload) }
            } else {
                writeHttpResponse(out, "200 OK", contentLength = goodPayload.size.toLong()) { it.write(goodPayload) }
            }
        }.use { server ->
            val partFile = File(tempFolder.root, "fallback.part")
            val badUrl = "http://127.0.0.1:${server.port}/bad"
            val goodUrl = "http://127.0.0.1:${server.port}/good"

            VoiceModelDownloadLogic.downloadFromMirrorsWithResumeAndSha256(
                client = client,
                urls = listOf(badUrl, goodUrl),
                destPartFile = partFile,
                expectedBytes = goodPayload.size.toLong(),
                expectedSha256 = expectedSha,
                stageLabel = "声纹模型",
                isCancelled = { false }
            ) { _, _, _ -> }
            assertArrayEquals(goodPayload, partFile.readBytes())

            val corruptPart = File(tempFolder.root, "corrupt_only.part")
            var threw = false
            try {
                VoiceModelDownloadLogic.downloadFromMirrorsWithResumeAndSha256(
                    client = client,
                    urls = listOf(badUrl),
                    destPartFile = corruptPart,
                    expectedBytes = goodPayload.size.toLong(),
                    expectedSha256 = expectedSha,
                    stageLabel = "声纹模型",
                    isCancelled = { false }
                ) { _, _, _ -> }
            } catch (_: IOException) {
                threw = true
            }
            assertTrue("Expected IOException on SHA-256 mismatch", threw)
            assertFalse("Corrupt .part must be deleted on SHA-256 mismatch", corruptPart.exists())
        }
    }

    // ── 7. Fail-Closed HTTP 206 Missing/Misaligned Content-Range & Premature EOF ──

    @Test
    fun http206MissingOrMisalignedContentRangeRestartsSafelyWithoutCorruptingPart() {
        val payload = ByteArray(48 * 1024) { (it * 19 + 11).toByte() }
        val expectedSha = sha256Hex(payload)
        val missingCount = AtomicInteger(0)
        val misalignedCount = AtomicInteger(0)

        MiniHttpServer { req, out ->
            when (req.path) {
                "/missing-cr" -> {
                    val n = missingCount.incrementAndGet()
                    if (n == 1 && req.header("Range") != null) {
                        val bad = ByteArray(1024) { 0x42 }
                        writeHttpResponse(out, "206 Partial Content", contentLength = bad.size.toLong()) { it.write(bad) }
                    } else {
                        writeHttpResponse(out, "200 OK", contentLength = payload.size.toLong()) { it.write(payload) }
                    }
                }
                "/misaligned-cr" -> {
                    val n = misalignedCount.incrementAndGet()
                    if (n == 1 && req.header("Range") != null) {
                        writeHttpResponse(
                            out = out,
                            statusLine = "206 Partial Content",
                            extraHeaders = listOf("Content-Range: bytes 0-${payload.size - 1}/${payload.size}"),
                            contentLength = payload.size.toLong()
                        ) { it.write(payload) }
                    } else {
                        writeHttpResponse(out, "200 OK", contentLength = payload.size.toLong()) { it.write(payload) }
                    }
                }
            }
        }.use { server ->
            val part1 = File(tempFolder.root, "missing_cr.part")
            part1.writeBytes(payload.copyOfRange(0, 10_000))
            VoiceModelDownloadLogic.downloadFromMirrorsWithResumeAndSha256(
                client = client,
                urls = listOf("http://127.0.0.1:${server.port}/missing-cr"),
                destPartFile = part1,
                expectedBytes = payload.size.toLong(),
                expectedSha256 = expectedSha,
                stageLabel = "声纹模型",
                isCancelled = { false }
            ) { _, _, _ -> }
            assertEquals(2, missingCount.get())
            assertArrayEquals(payload, part1.readBytes())

            val part2 = File(tempFolder.root, "misaligned_cr.part")
            part2.writeBytes(payload.copyOfRange(0, 10_000))
            VoiceModelDownloadLogic.downloadFromMirrorsWithResumeAndSha256(
                client = client,
                urls = listOf("http://127.0.0.1:${server.port}/misaligned-cr"),
                destPartFile = part2,
                expectedBytes = payload.size.toLong(),
                expectedSha256 = expectedSha,
                stageLabel = "声纹模型",
                isCancelled = { false }
            ) { _, _, _ -> }
            assertEquals(2, misalignedCount.get())
            assertArrayEquals(payload, part2.readBytes())
        }
    }

    @Test
    fun prematureTruncatedStreamPreservesPartAndResumesOnNextMirror() {
        val payload = ByteArray(64 * 1024) { (it * 23 + 5).toByte() }
        val expectedSha = sha256Hex(payload)
        val half = 30 * 1024
        val mirror2GotRange = AtomicBoolean(false)

        MiniHttpServer { req, out ->
            if (req.path == "/truncated") {
                // Close connection cleanly without Content-Length after writing half the bytes
                writeHttpResponse(out, "200 OK", contentLength = null) { it.write(payload, 0, half) }
            } else {
                if (req.header("Range") == "bytes=$half-") {
                    mirror2GotRange.set(true)
                    val rem = payload.copyOfRange(half, payload.size)
                    writeHttpResponse(
                        out = out,
                        statusLine = "206 Partial Content",
                        extraHeaders = listOf("Content-Range: bytes $half-${payload.size - 1}/${payload.size}"),
                        contentLength = rem.size.toLong()
                    ) { it.write(rem) }
                } else {
                    writeHttpResponse(out, "200 OK", contentLength = payload.size.toLong()) { it.write(payload) }
                }
            }
        }.use { server ->
            val partFile = File(tempFolder.root, "trunc.part")
            VoiceModelDownloadLogic.downloadFromMirrorsWithResumeAndSha256(
                client = client,
                urls = listOf(
                    "http://127.0.0.1:${server.port}/truncated",
                    "http://127.0.0.1:${server.port}/resume-mirror"
                ),
                destPartFile = partFile,
                expectedBytes = payload.size.toLong(),
                expectedSha256 = expectedSha,
                stageLabel = "声纹模型",
                isCancelled = { false }
            ) { _, _, _ -> }
            assertTrue("Expected mirror 2 to resume from truncated .part via Range", mirror2GotRange.get())
            assertArrayEquals(payload, partFile.readBytes())
        }
    }
}
