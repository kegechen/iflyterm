package io.qzz.ifly.agychat.voice

import kotlinx.coroutines.CancellationException
import okhttp3.Call
import okhttp3.OkHttpClient
import okhttp3.Request
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.io.IOException
import java.security.MessageDigest
import java.util.Locale
import java.util.concurrent.atomic.AtomicReference

/**
 * Pure-JVM resumable HTTP Range downloader, EWMA transfer-rate tracker, SHA-256 verifier,
 * and unified model download copy/progress formatting shared by ASR & Voiceprint model downloads.
 */
object VoiceModelDownloadLogic {

    private val contentRangeRe = Regex("""^bytes\s+(\d+)-(\d+)/(\d+|\*)$""", RegexOption.IGNORE_CASE)

    /**
     * Smooth exponentially-weighted moving average (EWMA) transfer speed tracker that suppresses
     * micro-burst spikes and cleanly resets on non-monotonic restarts (e.g., HTTP 200 rewrite) or stalls.
     */
    class DownloadSpeedTracker(
        private val alpha: Double = 0.35,
        private val minSampleIntervalMs: Long = 250L,
        private val stallTimeoutMs: Long = 2000L
    ) {
        private var lastTimeMs: Long = -1L
        private var lastBytes: Long = 0L
        private var smoothedBps: Double = 0.0
        private var hasSample: Boolean = false

        fun reset(initialBytes: Long = 0L, nowMs: Long = -1L) {
            lastTimeMs = nowMs
            lastBytes = initialBytes.coerceAtLeast(0L)
            smoothedBps = 0.0
            hasSample = false
        }

        fun onProgress(bytesDone: Long, nowMs: Long): Long {
            val safeBytes = bytesDone.coerceAtLeast(0L)
            if (lastTimeMs < 0L || safeBytes < lastBytes) {
                lastTimeMs = nowMs
                lastBytes = safeBytes
                smoothedBps = 0.0
                hasSample = false
                return 0L
            }
            val dtMs = nowMs - lastTimeMs
            val delta = safeBytes - lastBytes
            if (delta == 0L) {
                if (dtMs >= stallTimeoutMs) {
                    smoothedBps = 0.0
                    hasSample = false
                    lastTimeMs = nowMs
                }
                return smoothedBps.toLong().coerceAtLeast(0L)
            }
            if (dtMs < minSampleIntervalMs) {
                return smoothedBps.toLong().coerceAtLeast(0L)
            }
            val instBps = (delta.toDouble() * 1000.0) / dtMs.toDouble()
            smoothedBps = if (!hasSample) instBps else (alpha * instBps + (1.0 - alpha) * smoothedBps)
            hasSample = true
            lastTimeMs = nowMs
            lastBytes = safeBytes
            return smoothedBps.toLong().coerceAtLeast(0L)
        }

        fun currentSpeedBps(): Long = smoothedBps.toLong().coerceAtLeast(0L)
    }

    fun computePercent(bytesDone: Long, bytesTotal: Long): Int {
        if (bytesTotal <= 0L) return 0
        return ((bytesDone.coerceAtLeast(0L) * 100L) / bytesTotal).toInt().coerceIn(0, 100)
    }

    fun formatSizeMB(bytes: Long): String {
        val mb = bytes.coerceAtLeast(0L) / (1024.0 * 1024.0)
        return String.format(Locale.US, "%.1f", mb)
    }

    fun formatSpeed(bps: Long): String {
        if (bps <= 0L) return ""
        return when {
            bps < 1024L -> "$bps B/s"
            bps < 1024L * 1024L -> {
                val kb = bps / 1024.0
                if (kb < 100.0) String.format(Locale.US, "%.1f KB/s", kb)
                else String.format(Locale.US, "%.0f KB/s", kb)
            }
            else -> String.format(Locale.US, "%.1f MB/s", bps / (1024.0 * 1024.0))
        }
    }

    /**
     * Compact top-right badge text (pure percentage `5%` or `校验中` / `已暂停`, eliminating
     * redundant phrases like "下载中 5%").
     */
    fun formatBadgeText(
        active: Boolean,
        paused: Boolean,
        verifying: Boolean,
        bytesDone: Long,
        bytesTotal: Long
    ): String = when {
        verifying -> "校验中"
        paused -> "已暂停"
        active && bytesTotal > 0L -> "${computePercent(bytesDone, bytesTotal)}%"
        active -> "连接中"
        else -> ""
    }

    /**
     * Unified progress metadata line aligned with DownloadManagerActivity:
     * - Downloading: `1.4 / 27.0 MB · 1.8 MB/s` (or `0.0 / 27.0 MB · 连接中`)
     * - Verifying: `正在校验文件完整性…`
     * - Paused: `已暂停 · 1.4 / 27.0 MB`
     */
    fun formatProgressMeta(
        bytesDone: Long,
        bytesTotal: Long,
        speedBps: Long,
        verifying: Boolean,
        paused: Boolean,
        stageHint: String = ""
    ): String {
        if (verifying) {
            return stageHint.ifBlank { "正在校验文件完整性…" }
        }
        if (paused) {
            return if (bytesTotal > 0L) {
                "已暂停 · ${formatSizeMB(bytesDone)} / ${formatSizeMB(bytesTotal)} MB"
            } else {
                "已暂停"
            }
        }
        if (bytesTotal > 0L) {
            val rate = formatSpeed(speedBps).ifEmpty { "连接中" }
            return "${formatSizeMB(bytesDone)} / ${formatSizeMB(bytesTotal)} MB · $rate"
        }
        return stageHint.ifBlank { "连接中…" }
    }

    fun parseContentRangeStart(header: String?): Long? {
        val m = contentRangeRe.matchEntire(header?.trim().orEmpty()) ?: return null
        return m.groupValues[1].toLongOrNull()
    }

    fun parseContentRangeTotal(header: String?): Long? {
        val m = contentRangeRe.matchEntire(header?.trim().orEmpty()) ?: return null
        val totalStr = m.groupValues[3]
        if (totalStr == "*") return null
        return totalStr.toLongOrNull()?.takeIf { it > 0L }
    }

    fun computeFileSha256(file: File): String {
        val md = MessageDigest.getInstance("SHA-256")
        FileInputStream(file).use { fis ->
            val buf = ByteArray(64 * 1024)
            while (true) {
                val n = fis.read(buf)
                if (n <= 0) break
                md.update(buf, 0, n)
            }
        }
        return md.digest().joinToString("") { "%02x".format(it) }
    }

    /**
     * Downloads [url] into [destPartFile] with true HTTP Range resume semantics:
     * - Existing valid `.part` sends `Range: bytes=<offset>-`.
     * - `206 Partial Content`: validates `Content-Range` start offset matches `<offset>` (if mismatched,
     *   truncates and restarts cleanly from 0), then appends.
     * - `200 OK`: rewrites cleanly from byte 0 (`append = false`).
     * - `416 Range Not Satisfiable`: deletes stale `.part` and retries once cleanly from byte 0.
     * - Cancellation / pause flushes written bytes and preserves `.part` on disk for future resume.
     */
    fun downloadSingleUrlWithResume(
        client: OkHttpClient,
        url: String,
        destPartFile: File,
        expectedBytes: Long,
        isCancelled: () -> Boolean,
        callRef: AtomicReference<Call?> = AtomicReference(null),
        nowProvider: () -> Long = System::currentTimeMillis,
        onProgress: (bytesDone: Long, bytesTotal: Long, speedBps: Long) -> Unit
    ) {
        if (isCancelled()) throw CancellationException("下载已取消")
        destPartFile.parentFile?.mkdirs()

        // Oversized corrupted .part cannot be resumed; reset cleanly.
        if (expectedBytes > 0L && destPartFile.isFile && destPartFile.length() > expectedBytes) {
            runCatching { destPartFile.delete() }
        }

        var attempt = 0
        while (attempt < 2) {
            attempt++
            if (isCancelled()) throw CancellationException("下载已取消")
            val existingLen = if (destPartFile.isFile) destPartFile.length() else 0L
            val sendRange = existingLen > 0L && (expectedBytes <= 0L || existingLen < expectedBytes)
            val reqBuilder = Request.Builder().url(url).get()
            if (sendRange) {
                reqBuilder.header("Range", "bytes=$existingLen-")
            }
            val call = client.newCall(reqBuilder.build())
            callRef.set(call)
            if (isCancelled()) {
                call.cancel()
                callRef.compareAndSet(call, null)
                throw CancellationException("下载已取消")
            }

            var retryFromScratch = false
            try {
                call.execute().use { resp ->
                    if (resp.code == 416) {
                        runCatching { destPartFile.delete() }
                        if (attempt == 1 && sendRange) {
                            retryFromScratch = true
                            return@use
                        }
                        throw IOException("HTTP 416")
                    }
                    if (!resp.isSuccessful) {
                        throw IOException("HTTP ${resp.code}")
                    }
                    val body = resp.body ?: throw IOException("空响应体")
                    val contentRange = resp.header("Content-Range")
                    val append = if (resp.code == 206 && sendRange) {
                        val rangeStart = parseContentRangeStart(contentRange)
                        if (rangeStart == null || rangeStart != existingLen) {
                            // Missing or misaligned Content-Range on 206 (RFC 9110 §15.3.7 Fail-Closed):
                            // delete .part and retry once from byte 0; fail fast on repeat so next mirror takes over.
                            runCatching { destPartFile.delete() }
                            if (attempt == 1) {
                                retryFromScratch = true
                                return@use
                            }
                            throw IOException("HTTP 206 Content-Range 偏移不匹配: ${contentRange ?: "缺失"}")
                        }
                        true
                    } else {
                        false
                    }

                    if (isCancelled() || Thread.currentThread().isInterrupted || call.isCanceled()) {
                        throw CancellationException("下载已取消")
                    }

                    var downloaded = if (append) existingLen else 0L
                    val contentLen = body.contentLength()
                    val total = when {
                        append -> parseContentRangeTotal(contentRange)
                            ?: if (contentLen > 0L) existingLen + contentLen else expectedBytes.coerceAtLeast(0L)
                        contentLen > 0L -> contentLen
                        expectedBytes > 0L -> expectedBytes
                        else -> 0L
                    }

                    val speedTracker = DownloadSpeedTracker()
                    speedTracker.reset(initialBytes = downloaded, nowMs = nowProvider())
                    onProgress(downloaded, total, 0L)

                    FileOutputStream(destPartFile, append).use { fos ->
                        body.byteStream().use { input ->
                            val buf = ByteArray(64 * 1024)
                            var lastEmitMs = nowProvider()
                            while (true) {
                                if (isCancelled() || Thread.currentThread().isInterrupted || call.isCanceled()) {
                                    runCatching { fos.flush() }
                                    throw CancellationException("下载已取消")
                                }
                                val n = input.read(buf)
                                if (n <= 0) break
                                fos.write(buf, 0, n)
                                downloaded += n
                                val now = nowProvider()
                                val bps = speedTracker.onProgress(downloaded, now)
                                if (now - lastEmitMs >= 150L) {
                                    lastEmitMs = now
                                    onProgress(downloaded, total, bps)
                                }
                            }
                            runCatching { fos.flush() }
                            val finalBps = speedTracker.onProgress(downloaded, nowProvider())
                            onProgress(downloaded, total, finalBps)
                        }
                    }
                }
            } finally {
                callRef.compareAndSet(call, null)
            }
            if (!retryFromScratch) return
        }
    }

    /**
     * Downloads across mirror candidates with `.part` resume and mandatory full-file SHA-256
     * Fail-Closed verification. On SHA-256 mismatch, deletes the corrupted `.part` file.
     */
    fun downloadFromMirrorsWithResumeAndSha256(
        client: OkHttpClient,
        urls: List<String>,
        destPartFile: File,
        expectedBytes: Long,
        expectedSha256: String,
        stageLabel: String,
        isCancelled: () -> Boolean,
        callRef: AtomicReference<Call?> = AtomicReference(null),
        nowProvider: () -> Long = System::currentTimeMillis,
        onVerifying: () -> Unit = {},
        onProgress: (bytesDone: Long, bytesTotal: Long, speedBps: Long) -> Unit
    ) {
        if (isCancelled()) throw CancellationException("下载已取消")
        if (destPartFile.isFile && destPartFile.length() > 0L) {
            if (expectedBytes <= 0L || destPartFile.length() == expectedBytes) {
                if (computeFileSha256(destPartFile).equals(expectedSha256, ignoreCase = true)) {
                    onProgress(destPartFile.length(), destPartFile.length(), 0L)
                    return
                }
                if (expectedBytes > 0L && destPartFile.length() == expectedBytes) {
                    // Full-length corrupted file: remove before downloading fresh.
                    runCatching { destPartFile.delete() }
                }
            }
        }

        var lastErr: Exception? = null
        for (url in urls) {
            if (isCancelled()) throw CancellationException("下载已取消")
            try {
                downloadSingleUrlWithResume(
                    client = client,
                    url = url,
                    destPartFile = destPartFile,
                    expectedBytes = expectedBytes,
                    isCancelled = isCancelled,
                    callRef = callRef,
                    nowProvider = nowProvider,
                    onProgress = onProgress
                )
                if (isCancelled()) throw CancellationException("下载已取消")
                if (expectedBytes > 0L && destPartFile.length() < expectedBytes) {
                    // Proxy closed stream cleanly before EOF: preserve .part so next mirror can Range-resume.
                    throw IOException("$stageLabel 下载连接提前中断（已保留断点）")
                }
                onVerifying()
                val actualSha = computeFileSha256(destPartFile)
                if (!actualSha.equals(expectedSha256, ignoreCase = true)) {
                    runCatching { destPartFile.delete() }
                    throw IOException("$stageLabel SHA-256 校验失败（已自动删除损坏文件）")
                }
                return
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Exception) {
                if (isCancelled()) throw CancellationException("下载已取消")
                lastErr = e
            }
        }
        throw IOException("下载失败（$stageLabel）: ${lastErr?.message ?: "请检查网络或检查镜像源列表"}", lastErr)
    }
}
