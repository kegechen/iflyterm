package io.qzz.ifly.agychat

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Matrix
import android.media.ExifInterface
import android.net.Uri
import android.provider.OpenableColumns
import android.util.LruCache
import androidx.core.content.FileProvider
import io.qzz.ifly.agychat.data.AgyApiClient
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.io.InputStream
import java.security.MessageDigest
import java.util.Locale
import java.util.UUID

data class PreparedUploadImage(
    val bytes: ByteArray,
    val fileName: String,
    val mimeType: String
)

/**
 * Handles mobile image preparation (safe downscaling without OOM), prompt formatting for
 * multimodal CLI agents (agy / claude / codex / pi), user bubble parsing, and host-scoped
 * thumbnail caching.
 */
object ChatImageHelper {
    private const val MAX_DIMENSION = 2048
    private const val PASS_THROUGH_MAX_BYTES = 4 * 1024 * 1024
    private const val MAX_UPLOAD_BYTES = 12 * 1024 * 1024
    private const val MAX_THUMB_FETCH_BYTES = 12 * 1024 * 1024
    private const val MAX_PASTED_COPY_BYTES = 24 * 1024 * 1024
    private const val PASTED_CACHE_DIR = "pasted_images"
    private const val PASTED_CACHE_MAX_AGE_MS = 24L * 60L * 60L * 1000L
    private val cleanupScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val pastedFileNameRe = Regex("""^pasted_([0-9a-f]{16})_[0-9a-f]{8}\.[a-z0-9]+$""")

    private val attachedImageLineRe = Regex("""^\[附图路径:\s*(.+?)]\s*$""")

    // 8 MiB host-scoped thumbnail cache keyed by "hostId|remotePath".
    private val thumbCache = object : LruCache<String, Bitmap>(8 * 1024 * 1024) {
        override fun sizeOf(key: String, value: Bitmap): Int = value.byteCount
    }

    fun clearHostThumbnails(hostId: String) {
        if (hostId.isBlank()) return
        val prefix = "$hostId|"
        for (k in thumbCache.snapshot().keys) {
            if (k.startsWith(prefix)) thumbCache.remove(k)
        }
    }

    fun getCachedThumbnail(hostId: String, remotePath: String): Bitmap? =
        thumbCache.get("$hostId|$remotePath")

    suspend fun loadRemoteThumbnail(
        api: AgyApiClient,
        hostTag: HostTag,
        remotePath: String,
        maxSidePx: Int = 420
    ): Bitmap? {
        val key = "${hostTag.hostId}|$remotePath"
        thumbCache.get(key)?.let { return it }
        return withContext(Dispatchers.IO) {
            val raw = runCatching {
                val baos = ByteArrayOutputStream()
                var written = 0
                val cappedOut = object : java.io.OutputStream() {
                    override fun write(b: Int) {
                        if (written >= MAX_THUMB_FETCH_BYTES) throw IOException("thumb_too_large")
                        baos.write(b)
                        written++
                    }
                    override fun write(b: ByteArray, off: Int, len: Int) {
                        if (written + len > MAX_THUMB_FETCH_BYTES) throw IOException("thumb_too_large")
                        baos.write(b, off, len)
                        written += len
                    }
                }
                api.downloadFile(
                    remotePath = remotePath,
                    outputFactory = { _, _ -> cappedOut },
                    onProgress = { _, _ -> },
                    hostTag = hostTag
                )
                baos.toByteArray()
            }.getOrNull() ?: return@withContext null

            val bmp = decodeSampledBitmap(raw, maxSidePx) ?: return@withContext null
            thumbCache.put(key, bmp)
            bmp
        }
    }

    fun decodeLocalThumbnail(context: Context, uri: Uri, maxSidePx: Int = 240): Bitmap? {
        return runCatching {
            val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
            context.contentResolver.openInputStream(uri)?.use {
                BitmapFactory.decodeStream(it, null, bounds)
            }
            if (bounds.outWidth <= 0 || bounds.outHeight <= 0) return null
            val orientation = readExifOrientation(context, uri)
            val sample = computeInSampleSize(bounds.outWidth, bounds.outHeight, maxSidePx)
            val opts = BitmapFactory.Options().apply { inSampleSize = sample }
            val bmp = context.contentResolver.openInputStream(uri)?.use {
                BitmapFactory.decodeStream(it, null, opts)
            } ?: return null
            applyExifOrientation(bmp, orientation)
        }.getOrNull()
    }

    fun prepareImageForUpload(context: Context, uri: Uri): PreparedUploadImage {
        val cr = context.contentResolver
        val rawMime = cr.getType(uri)?.lowercase(Locale.ROOT).orEmpty()
        val displayName = queryDisplayName(context, uri).ifBlank { "image.png" }

        val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        cr.openInputStream(uri)?.use { BitmapFactory.decodeStream(it, null, bounds) }
        if (bounds.outWidth <= 0 || bounds.outHeight <= 0) {
            throw IOException("无法解析所选图片")
        }
        val orientation = readExifOrientation(context, uri)

        // Preserve original bytes for sharp screenshots / animated GIFs when already within size & resolution limits
        // and no EXIF rotation correction is needed (bounded read prevents OOM on huge files).
        val isSupportedNative = rawMime in setOf("image/png", "image/jpeg", "image/webp", "image/gif")
        if (isSupportedNative &&
            orientation == ExifInterface.ORIENTATION_NORMAL &&
            bounds.outWidth <= MAX_DIMENSION &&
            bounds.outHeight <= MAX_DIMENSION
        ) {
            val origBytes = cr.openInputStream(uri)?.use { readBoundedBytes(it, PASS_THROUGH_MAX_BYTES) }
            if (origBytes != null && origBytes.isNotEmpty()) {
                return PreparedUploadImage(origBytes, displayName, rawMime)
            }
        }

        // Decode downsampled bitmap safely without OOM, then apply EXIF orientation.
        val sample = computeInSampleSize(bounds.outWidth, bounds.outHeight, MAX_DIMENSION)
        val decoded = cr.openInputStream(uri)?.use {
            BitmapFactory.decodeStream(it, null, BitmapFactory.Options().apply { inSampleSize = sample })
        } ?: throw IOException("解码图片失败")

        val oriented = applyExifOrientation(decoded, orientation)
        val scaled = scaleDownIfNeeded(oriented, MAX_DIMENSION)
        if (scaled !== oriented) oriented.recycle()

        try {
            // Keep crisp PNG for screenshots/alpha if small enough; otherwise high-quality JPEG.
            if (rawMime == "image/png" || scaled.hasAlpha()) {
                val pngOut = ByteArrayOutputStream()
                scaled.compress(Bitmap.CompressFormat.PNG, 100, pngOut)
                val pngBytes = pngOut.toByteArray()
                if (pngBytes.size <= PASS_THROUGH_MAX_BYTES) {
                    val name = replaceExtension(displayName, ".png")
                    return PreparedUploadImage(pngBytes, name, "image/png")
                }
            }

            var quality = 88
            var jpgBytes = ByteArray(0)
            while (quality >= 60) {
                val jpgOut = ByteArrayOutputStream()
                scaled.compress(Bitmap.CompressFormat.JPEG, quality, jpgOut)
                jpgBytes = jpgOut.toByteArray()
                if (jpgBytes.size <= MAX_UPLOAD_BYTES) break
                quality -= 10
            }
            if (jpgBytes.isEmpty() || jpgBytes.size > MAX_UPLOAD_BYTES) {
                throw IOException("图片压缩后仍超过 12 MB 上限")
            }
            val name = replaceExtension(displayName, ".jpg")
            return PreparedUploadImage(jpgBytes, name, "image/jpeg")
        } finally {
            scaled.recycle()
        }
    }

    fun buildPromptWithImages(uploadedPaths: List<String>, userText: String): String {
        val sb = StringBuilder()
        for (p in uploadedPaths) {
            sb.append("[附图路径: ").append(p).append("]\n")
        }
        val trimmed = userText.trim()
        if (trimmed.isNotEmpty()) {
            sb.append(trimmed)
        } else {
            sb.append("请读取并查看上述图片。")
        }
        return sb.toString()
    }

    /**
     * Parses `[附图路径: <path>]` lines from user messages so the bubble renders thumbnails + clean text.
     */
    fun extractUserImageRefs(content: String): Pair<List<String>, String> {
        if (!content.contains("[附图路径:")) return emptyList<String>() to content
        val paths = mutableListOf<String>()
        val keptLines = mutableListOf<String>()
        for (line in content.replace("\r\n", "\n").split('\n')) {
            val m = attachedImageLineRe.matchEntire(line.trim())
            if (m != null) {
                val p = m.groupValues[1].trim()
                if (p.isNotEmpty()) paths.add(p)
            } else {
                keptLines.add(line)
            }
        }
        return paths to keptLines.joinToString("\n").trim()
    }

    fun decodeOrientedBitmap(
        bytes: ByteArray,
        maxSidePx: Int,
        maxPixels: Int = 9_000_000
    ): Bitmap? {
        val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeByteArray(bytes, 0, bytes.size, bounds)
        if (bounds.outWidth <= 0 || bounds.outHeight <= 0) return null
        var sample = 1
        while (bounds.outWidth / sample > maxSidePx ||
            bounds.outHeight / sample > maxSidePx ||
            (bounds.outWidth.toLong() / sample) * (bounds.outHeight.toLong() / sample) > maxPixels
        ) {
            sample *= 2
        }
        val opts = BitmapFactory.Options().apply { inSampleSize = sample }
        val decoded = BitmapFactory.decodeByteArray(bytes, 0, bytes.size, opts) ?: return null
        val orientation = runCatching {
            ExifInterface(ByteArrayInputStream(bytes)).getAttributeInt(
                ExifInterface.TAG_ORIENTATION,
                ExifInterface.ORIENTATION_NORMAL
            )
        }.getOrDefault(ExifInterface.ORIENTATION_NORMAL)
        return applyExifOrientation(decoded, orientation)
    }

    fun decodeOrientedBitmapFromUri(
        context: Context,
        uri: Uri,
        maxSidePx: Int,
        maxPixels: Int = 9_000_000
    ): Bitmap? {
        return runCatching {
            val cr = context.contentResolver
            val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
            cr.openInputStream(uri)?.use { BitmapFactory.decodeStream(it, null, bounds) }
            if (bounds.outWidth <= 0 || bounds.outHeight <= 0) return null
            var sample = 1
            while (bounds.outWidth / sample > maxSidePx ||
                bounds.outHeight / sample > maxSidePx ||
                (bounds.outWidth.toLong() / sample) * (bounds.outHeight.toLong() / sample) > maxPixels
            ) {
                sample *= 2
            }
            val orientation = readExifOrientation(context, uri)
            val opts = BitmapFactory.Options().apply { inSampleSize = sample }
            val decoded = cr.openInputStream(uri)?.use {
                BitmapFactory.decodeStream(it, null, opts)
            } ?: return null
            applyExifOrientation(decoded, orientation)
        }.getOrNull()
    }

    fun queryUriFileSize(context: Context, uri: Uri): Long {
        return runCatching {
            context.contentResolver.query(uri, arrayOf(OpenableColumns.SIZE), null, null, null)?.use { c ->
                if (c.moveToFirst() && !c.isNull(0)) c.getLong(0) else -1L
            } ?: -1L
        }.getOrDefault(-1L)
    }

    /**
     * Copies a clipboard / IME image URI into app-private cache and returns a stable FileProvider
     * content URI so temporary clipboard/IME read grants never expire before preview or upload.
     * Validates that the payload is a real decodable image and caps reads at 24 MiB.
     */
    fun cachePastedImageUri(
        context: Context,
        sourceUri: Uri,
        fallbackMime: String? = null,
        protectedUris: Collection<String> = emptyList()
    ): Uri? {
        val appCtx = context.applicationContext
        val dir = File(appCtx.cacheDir, PASTED_CACHE_DIR)
        if (!dir.exists() && !dir.mkdirs()) return null
        val protectedNames = protectedUris.mapNotNullTo(HashSet()) { raw ->
            runCatching { pastedImageFileName(appCtx, Uri.parse(raw)) }.getOrNull()
        }
        cleanupOldPastedImages(dir, protectedNames)

        val tmpFile = File(dir, "tmp_${UUID.randomUUID()}.bin")
        return try {
            val md = MessageDigest.getInstance("SHA-256")
            var total = 0L
            val opened = appCtx.contentResolver.openInputStream(sourceUri)?.use { input ->
                FileOutputStream(tmpFile).use { out ->
                    val buf = ByteArray(32 * 1024)
                    while (true) {
                        val n = input.read(buf)
                        if (n < 0) break
                        if (n == 0) continue
                        total += n
                        if (total > MAX_PASTED_COPY_BYTES) {
                            throw IOException("pasted_image_too_large")
                        }
                        md.update(buf, 0, n)
                        out.write(buf, 0, n)
                    }
                    out.flush()
                }
                true
            } ?: false
            if (!opened || total <= 0L) {
                tmpFile.delete()
                return null
            }

            val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
            BitmapFactory.decodeFile(tmpFile.absolutePath, bounds)
            if (bounds.outWidth <= 0 || bounds.outHeight <= 0) {
                tmpFile.delete()
                return null
            }

            val crMime = runCatching { appCtx.contentResolver.getType(sourceUri) }.getOrNull()
            val ext = extensionForImageMime(bounds.outMimeType)
                ?: extensionForImageMime(crMime)
                ?: extensionForImageMime(fallbackMime)
                ?: "png"

            val hashHex = md.digest().take(8).joinToString("") { "%02x".format(it) }
            val nonce = UUID.randomUUID().toString().replace("-", "").take(8)
            val finalFile = File(dir, "pasted_${hashHex}_${nonce}.$ext")
            if (!tmpFile.renameTo(finalFile)) {
                tmpFile.delete()
                return null
            }

            FileProvider.getUriForFile(
                appCtx,
                "${appCtx.packageName}.fileprovider",
                finalFile
            )
        } catch (ce: CancellationException) {
            tmpFile.delete()
            throw ce
        } catch (_: Exception) {
            tmpFile.delete()
            null
        }
    }

    /** Returns the cached file name if [uri] belongs to our pasted_images FileProvider path. */
    fun pastedImageFileName(context: Context, uri: Uri): String? {
        val appCtx = context.applicationContext
        if (uri.scheme != "content" || uri.authority != "${appCtx.packageName}.fileprovider") return null
        val segs = uri.pathSegments
        if (segs.size != 2 || segs[0] != PASTED_CACHE_DIR) return null
        val name = segs[1]
        if (name.isBlank() || name.contains('/') || name.contains('\\') || name.contains("..")) return null
        return name
    }

    /** Extracts the 16-hex content hash for a cached pasted-image URI so duplicates can be detected without sharing files. */
    fun pastedImageHash(context: Context, uri: Uri): String? {
        val name = pastedImageFileName(context, uri) ?: return null
        return pastedFileNameRe.matchEntire(name)?.groupValues?.getOrNull(1)
    }

    /** Fast readability check for persisted draft image URIs (handles OS cache eviction gracefully). */
    fun isDraftImageReadable(context: Context, uri: Uri): Boolean {
        val appCtx = context.applicationContext
        val name = pastedImageFileName(appCtx, uri)
        if (name != null) {
            return runCatching {
                val dir = File(appCtx.cacheDir, PASTED_CACHE_DIR).canonicalFile
                val target = File(dir, name).canonicalFile
                target.parentFile == dir && target.isFile && target.length() > 0L
            }.getOrDefault(false)
        }
        return runCatching {
            appCtx.contentResolver.openAssetFileDescriptor(uri, "r")?.use { afd ->
                afd.length != 0L
            } ?: false
        }.getOrDefault(false)
    }

    /** Asynchronously deletes cached pasted-image files independently of Activity lifecycle cancellation. */
    fun cleanupPastedImageFilesAsync(context: Context, uris: Collection<Uri>) {
        if (uris.isEmpty()) return
        val appCtx = context.applicationContext
        val snapshot = uris.toList()
        cleanupScope.launch {
            for (u in snapshot) {
                cleanupPastedImageFile(appCtx, u)
            }
        }
    }

    /** Deletes a cached pasted-image temp file if [uri] belongs to our pasted_images FileProvider path. */
    fun cleanupPastedImageFile(context: Context, uri: Uri) {
        val appCtx = context.applicationContext
        val name = pastedImageFileName(appCtx, uri) ?: return
        runCatching {
            val dir = File(appCtx.cacheDir, PASTED_CACHE_DIR).canonicalFile
            val target = File(dir, name).canonicalFile
            if (target.parentFile == dir && target.isFile) {
                target.delete()
            }
        }
    }

    private fun cleanupOldPastedImages(dir: File, protectedNames: Set<String> = emptySet()) {
        val cutoff = System.currentTimeMillis() - PASTED_CACHE_MAX_AGE_MS
        runCatching {
            dir.listFiles()?.forEach { f ->
                if (f.isFile && f.name !in protectedNames && f.lastModified() in 1L until cutoff) {
                    f.delete()
                }
            }
        }
    }

    private fun extensionForImageMime(mime: String?): String? {
        return when (mime?.trim()?.lowercase(Locale.ROOT)) {
            "image/png" -> "png"
            "image/jpeg", "image/jpg" -> "jpg"
            "image/webp" -> "webp"
            "image/gif" -> "gif"
            "image/bmp", "image/x-ms-bmp" -> "bmp"
            "image/heic" -> "heic"
            "image/heif" -> "heif"
            "image/avif" -> "avif"
            else -> null
        }
    }

    fun queryImageDisplayName(context: Context, uri: Uri): String {
        val rawName = queryDisplayName(context, uri).trim()
        val mime = runCatching { context.contentResolver.getType(uri)?.lowercase(Locale.ROOT).orEmpty() }
            .getOrDefault("")
        val extFromMime = when (mime) {
            "image/png" -> "png"
            "image/webp" -> "webp"
            "image/gif" -> "gif"
            "image/bmp" -> "bmp"
            "image/heic" -> "heic"
            "image/heif" -> "heif"
            "image/avif" -> "avif"
            else -> "jpg"
        }
        if (rawName.isBlank()) return "image.$extFromMime"
        return if (CodeHighlighter.isImage(rawName)) rawName else "$rawName.$extFromMime"
    }

    private fun decodeSampledBitmap(bytes: ByteArray, maxSidePx: Int): Bitmap? {
        val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeByteArray(bytes, 0, bytes.size, bounds)
        if (bounds.outWidth <= 0 || bounds.outHeight <= 0) return null
        val sample = computeInSampleSize(bounds.outWidth, bounds.outHeight, maxSidePx)
        val opts = BitmapFactory.Options().apply { inSampleSize = sample }
        return BitmapFactory.decodeByteArray(bytes, 0, bytes.size, opts)
    }

    private fun computeInSampleSize(width: Int, height: Int, maxSide: Int): Int {
        var sample = 1
        val longest = maxOf(width, height)
        while (longest / (sample * 2) >= maxSide) {
            sample *= 2
        }
        return sample
    }

    private fun scaleDownIfNeeded(bmp: Bitmap, maxSide: Int): Bitmap {
        val w = bmp.width
        val h = bmp.height
        val longest = maxOf(w, h)
        if (longest <= maxSide) return bmp
        val ratio = maxSide.toFloat() / longest.toFloat()
        val nw = (w * ratio).toInt().coerceAtLeast(1)
        val nh = (h * ratio).toInt().coerceAtLeast(1)
        return Bitmap.createScaledBitmap(bmp, nw, nh, true)
    }

    private fun queryDisplayName(context: Context, uri: Uri): String {
        return runCatching {
            context.contentResolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)?.use { c ->
                if (c.moveToFirst()) c.getString(0).orEmpty() else ""
            }.orEmpty()
        }.getOrDefault("")
    }

    /** Reads up to maxBytes; returns null immediately if stream exceeds maxBytes (prevents OOM). */
    private fun readBoundedBytes(input: InputStream, maxBytes: Int): ByteArray? {
        val out = ByteArrayOutputStream()
        val buf = ByteArray(32 * 1024)
        var total = 0
        while (true) {
            val n = input.read(buf)
            if (n <= 0) break
            total += n
            if (total > maxBytes) return null
            out.write(buf, 0, n)
        }
        return out.toByteArray()
    }

    private fun readExifOrientation(context: Context, uri: Uri): Int {
        return runCatching {
            context.contentResolver.openInputStream(uri)?.use { stream ->
                ExifInterface(stream).getAttributeInt(
                    ExifInterface.TAG_ORIENTATION,
                    ExifInterface.ORIENTATION_NORMAL
                )
            } ?: ExifInterface.ORIENTATION_NORMAL
        }.getOrDefault(ExifInterface.ORIENTATION_NORMAL)
    }

    private fun applyExifOrientation(bmp: Bitmap, orientation: Int): Bitmap {
        val matrix = Matrix()
        when (orientation) {
            ExifInterface.ORIENTATION_ROTATE_90 -> matrix.postRotate(90f)
            ExifInterface.ORIENTATION_ROTATE_180 -> matrix.postRotate(180f)
            ExifInterface.ORIENTATION_ROTATE_270 -> matrix.postRotate(270f)
            ExifInterface.ORIENTATION_FLIP_HORIZONTAL -> matrix.postScale(-1f, 1f)
            ExifInterface.ORIENTATION_FLIP_VERTICAL -> matrix.postScale(1f, -1f)
            ExifInterface.ORIENTATION_TRANSPOSE -> {
                matrix.postRotate(90f)
                matrix.postScale(-1f, 1f)
            }
            ExifInterface.ORIENTATION_TRANSVERSE -> {
                matrix.postRotate(270f)
                matrix.postScale(-1f, 1f)
            }
            else -> return bmp
        }
        val transformed = Bitmap.createBitmap(bmp, 0, 0, bmp.width, bmp.height, matrix, true)
        if (transformed !== bmp) bmp.recycle()
        return transformed
    }

    private fun replaceExtension(name: String, newExt: String): String {
        val dot = name.lastIndexOf('.')
        val stem = if (dot > 0) name.substring(0, dot) else name
        return "$stem$newExt"
    }
}
