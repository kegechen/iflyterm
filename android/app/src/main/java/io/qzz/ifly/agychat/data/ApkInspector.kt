package io.qzz.ifly.agychat.data

import android.content.Context
import android.content.pm.ApplicationInfo
import android.content.pm.PackageInfo
import android.content.pm.PackageManager
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.drawable.Drawable
import android.net.Uri
import android.os.Build
import android.provider.MediaStore
import android.provider.OpenableColumns
import android.util.LruCache
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.security.MessageDigest
import java.util.Locale
import java.util.UUID
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong
import java.util.zip.ZipFile
import kotlin.coroutines.coroutineContext

enum class ApkInstallComparison {
    NOT_INSTALLED,
    UPGRADE,
    SAME_VERSION,
    DOWNGRADE,
    SIGNATURE_MISMATCH
}

data class ApkInspectResult(
    val cacheKey: String,
    val filePath: String,
    val publicUri: String = "",
    val resolvedFromPublicUri: Boolean = false,
    val fileMissing: Boolean = false,
    val fileSize: Long,
    val lastModified: Long,
    val valid: Boolean,
    val errorReason: String = "",
    val appLabel: String = "",
    val packageName: String = "",
    val versionName: String = "",
    val versionCode: Long = 0L,
    val minSdk: Int = 0,
    val targetSdk: Int = 0,
    val isDebuggable: Boolean = false,
    val abis: List<String> = emptyList(),
    val abiCompatible: Boolean = true,
    val sdkCompatible: Boolean = true,
    val signingCertSha256List: List<String> = emptyList(),
    val hasMultipleSigners: Boolean = false,
    val requestedPermissions: List<String> = emptyList(),
    val installedVersionName: String = "",
    val installedVersionCode: Long = 0L,
    val comparison: ApkInstallComparison = ApkInstallComparison.NOT_INSTALLED,
    val iconBitmap: Bitmap? = null,
    val inspectVersion: Long = 0L
) {
    private fun stripVersionPrefix(raw: String): String {
        val t = raw.trim()
        return if (t.length > 1 && (t[0] == 'v' || t[0] == 'V') && t[1].isDigit()) {
            t.substring(1)
        } else {
            t
        }
    }

    fun versionDisplay(): String {
        val vn = stripVersionPrefix(versionName)
        return when {
            vn.isNotEmpty() && versionCode > 0L -> "v$vn ($versionCode)"
            vn.isNotEmpty() -> "v$vn"
            versionCode > 0L -> "Build $versionCode"
            else -> "未知版本"
        }
    }

    fun shortVersionLabel(): String {
        val vn = stripVersionPrefix(versionName)
        return when {
            vn.isNotEmpty() -> "v$vn"
            versionCode > 0L -> "b$versionCode"
            else -> "APK"
        }
    }

    fun installedVersionDisplay(): String {
        val vn = stripVersionPrefix(installedVersionName)
        return when {
            vn.isNotEmpty() && installedVersionCode > 0L -> "v$vn ($installedVersionCode)"
            vn.isNotEmpty() -> "v$vn"
            installedVersionCode > 0L -> "Build $installedVersionCode"
            else -> ""
        }
    }

    fun installedShortVersionLabel(): String {
        val vn = stripVersionPrefix(installedVersionName)
        return when {
            vn.isNotEmpty() -> "v$vn"
            installedVersionCode > 0L -> "b$installedVersionCode"
            else -> ""
        }
    }
}

private data class PublicUriMeta(
    val readable: Boolean,
    val size: Long,
    val lastModifiedMs: Long
)

private data class SignerExtract(
    val sha256List: List<String>,
    val hasMultipleSigners: Boolean
)

/**
 * Local native APK metadata & icon inspector backed by Android's PackageManager and ZipFile.
 * - All disk/ZIP/PackageManager operations run on a bounded IO dispatcher (max 2 concurrent).
 * - Caches both positive and negative results in LruCache keyed by pure in-memory task keys so
 *   RecyclerView binding never touches the filesystem on the main thread.
 * - Stores square rasterized bitmaps (<=144px) detached from Resources/AssetManager to avoid leaks.
 */
object ApkInspector {
    private const val MAX_CACHE_ENTRIES = 24
    private const val MAX_ZIP_ENTRIES = 50_000
    private const val MAX_ICON_PX = 144
    private const val MAX_PUBLIC_APK_STAGE_BYTES = 512L * 1024L * 1024L
    private const val STALE_STAGE_MAX_AGE_MS = 10L * 60L * 1000L
    private const val STAGE_DIR_NAME = "apk_inspect_tmp"

    private val KNOWN_ABIS = setOf(
        "arm64-v8a",
        "armeabi-v7a",
        "armeabi",
        "x86_64",
        "x86",
        "mips",
        "mips64",
        "riscv64"
    )

    private val SENSITIVE_PERMISSION_LABELS: LinkedHashMap<String, String> = linkedMapOf(
        "android.permission.REQUEST_INSTALL_PACKAGES" to "安装未知应用",
        "android.permission.SYSTEM_ALERT_WINDOW" to "悬浮窗显示",
        "android.permission.CAMERA" to "相机",
        "android.permission.RECORD_AUDIO" to "麦克风录音",
        "android.permission.ACCESS_FINE_LOCATION" to "精确定位",
        "android.permission.ACCESS_COARSE_LOCATION" to "大致定位",
        "android.permission.ACCESS_BACKGROUND_LOCATION" to "后台定位",
        "android.permission.READ_CONTACTS" to "读取通讯录",
        "android.permission.WRITE_CONTACTS" to "修改通讯录",
        "android.permission.READ_SMS" to "读取短信",
        "android.permission.SEND_SMS" to "发送短信",
        "android.permission.RECEIVE_SMS" to "接收短信",
        "android.permission.CALL_PHONE" to "拨打电话",
        "android.permission.READ_PHONE_STATE" to "读取手机状态",
        "android.permission.READ_CALL_LOG" to "读取通话记录",
        "android.permission.MANAGE_EXTERNAL_STORAGE" to "管理所有文件",
        "android.permission.READ_EXTERNAL_STORAGE" to "读取存储",
        "android.permission.WRITE_EXTERNAL_STORAGE" to "写入存储",
        "android.permission.READ_MEDIA_IMAGES" to "读取相册图片",
        "android.permission.READ_MEDIA_VIDEO" to "读取媒体视频",
        "android.permission.READ_MEDIA_AUDIO" to "读取音频文件",
        "android.permission.QUERY_ALL_PACKAGES" to "读取已安装应用列表",
        "android.permission.POST_NOTIFICATIONS" to "发送通知",
        "android.permission.BLUETOOTH_CONNECT" to "蓝牙连接",
        "android.permission.BLUETOOTH_SCAN" to "蓝牙扫描"
    )

    private val NORMAL_PERMISSION_LABELS: Map<String, String> = mapOf(
        "android.permission.INTERNET" to "访问网络",
        "android.permission.ACCESS_NETWORK_STATE" to "查看网络状态",
        "android.permission.ACCESS_WIFI_STATE" to "查看 Wi-Fi 状态",
        "android.permission.CHANGE_WIFI_STATE" to "切换 Wi-Fi 状态",
        "android.permission.WAKE_LOCK" to "防止休眠",
        "android.permission.VIBRATE" to "控制震动",
        "android.permission.FOREGROUND_SERVICE" to "前台服务",
        "android.permission.RECEIVE_BOOT_COMPLETED" to "开机自启",
        "android.permission.REQUEST_DELETE_PACKAGES" to "请求卸载应用",
        "android.permission.NFC" to "使用 NFC"
    )

    @OptIn(ExperimentalCoroutinesApi::class)
    private val inspectDispatcher = Dispatchers.IO.limitedParallelism(2)

    private val versionCounter = AtomicLong(1L)
    private val invalidationGen = AtomicLong(0L)
    private val cleanedStaleStageOnce = AtomicBoolean(false)
    private val cacheLock = Any()
    private val inspectCache = LruCache<String, ApkInspectResult>(MAX_CACHE_ENTRIES)
    private val sha256Cache = LruCache<String, String>(MAX_CACHE_ENTRIES)

    fun isInspectableApkTask(task: DownloadTask): Boolean {
        return task.status == DownloadTask.STATUS_COMPLETED &&
            task.fileName.endsWith(".apk", ignoreCase = true) &&
            (task.localPath.isNotBlank() ||
                (task.sourceType != DownloadTask.SOURCE_APP_UPDATE && task.publicUri.isNotBlank()))
    }

    /** Pure in-memory key safe to compute on the main thread during RecyclerView binding. */
    fun memoryCacheKey(task: DownloadTask): String {
        val effectivePublicUri = if (task.sourceType != DownloadTask.SOURCE_APP_UPDATE) task.publicUri else ""
        return "${task.id}|${task.localPath}|$effectivePublicUri|${task.totalBytes}|${task.completedAt}"
    }

    fun getCached(cacheKey: String): ApkInspectResult? = synchronized(cacheLock) {
        inspectCache.get(cacheKey)
    }

    fun snapshotCache(): Map<String, ApkInspectResult> = synchronized(cacheLock) {
        inspectCache.snapshot()
    }

    fun invalidateByPath(filePath: String) {
        val norm = filePath.trim()
        if (norm.isEmpty()) return
        invalidationGen.incrementAndGet()
        synchronized(cacheLock) {
            val inspectSnap = inspectCache.snapshot()
            for ((k, v) in inspectSnap) {
                if (v.filePath == norm) {
                    inspectCache.remove(k)
                }
            }
            val shaPrefix = "$norm|"
            val shaSnap = sha256Cache.snapshot()
            for (k in shaSnap.keys) {
                if (k.startsWith(shaPrefix)) {
                    sha256Cache.remove(k)
                }
            }
        }
    }

    fun invalidateByPublicUri(publicUri: String) {
        val norm = publicUri.trim()
        if (norm.isEmpty()) return
        invalidationGen.incrementAndGet()
        synchronized(cacheLock) {
            val inspectSnap = inspectCache.snapshot()
            for ((k, v) in inspectSnap) {
                if (v.publicUri == norm) {
                    inspectCache.remove(k)
                }
            }
            val shaPrefix = "uri|$norm|"
            val shaSnap = sha256Cache.snapshot()
            for (k in shaSnap.keys) {
                if (k.startsWith(shaPrefix)) {
                    sha256Cache.remove(k)
                }
            }
        }
    }

    suspend fun inspect(context: Context, task: DownloadTask): ApkInspectResult {
        val key = memoryCacheKey(task)
        getCached(key)?.let { return it }
        val appCtx = context.applicationContext
        // App self-update APKs must NEVER fall back to world-writable public MediaStore URIs.
        val effectivePublicUri = if (task.sourceType != DownloadTask.SOURCE_APP_UPDATE) task.publicUri.trim() else ""
        return withContext(inspectDispatcher) {
            getCached(key)?.let { return@withContext it }
            val startGen = invalidationGen.get()
            val result = inspectOnIo(appCtx, key, task.localPath.trim(), effectivePublicUri)
            synchronized(cacheLock) {
                if (invalidationGen.get() == startGen) {
                    inspectCache.put(key, result)
                }
            }
            result
        }
    }

    /**
     * Runs on bounded IO dispatcher (e.g. from DownloadManagerActivity.onResume):
     * - Evicts cached entries whose underlying local file or publicUri changed or switched sources;
     * - Marks entries missing only when BOTH localPath and publicUri (for non-app-update tasks) are unavailable;
     * - Refreshes installed version & signature comparison for valid cached APKs without
     *   re-parsing the APK archive or re-decoding icons.
     * Returns true if any cached entry changed or was evicted.
     */
    suspend fun refreshCachedStates(context: Context): Boolean {
        val appCtx = context.applicationContext
        return withContext(inspectDispatcher) {
            val snap = synchronized(cacheLock) { inspectCache.snapshot() }
            if (snap.isEmpty()) return@withContext false
            var anyChanged = false
            val pm = appCtx.packageManager
            for ((key, entry) in snap) {
                coroutineContext.ensureActive()
                val localFile = if (entry.filePath.isNotBlank()) File(entry.filePath) else null
                val localAvailable = localFile != null && localFile.isFile && localFile.length() > 0L

                if (localAvailable) {
                    val curSize = localFile!!.length()
                    val curMtime = localFile.lastModified()
                    if (entry.resolvedFromPublicUri ||
                        entry.fileMissing ||
                        curSize != entry.fileSize ||
                        curMtime != entry.lastModified
                    ) {
                        invalidationGen.incrementAndGet()
                        synchronized(cacheLock) { inspectCache.remove(key) }
                        invalidateShaForEntry(entry.filePath, entry.publicUri)
                        anyChanged = true
                        continue
                    }
                } else if (entry.publicUri.isNotBlank()) {
                    val pubMeta = probePublicUriMeta(appCtx, entry.publicUri)
                    if (!pubMeta.readable) {
                        if (!entry.fileMissing || entry.valid) {
                            val next = entry.copy(
                                valid = false,
                                fileMissing = true,
                                fileSize = 0L,
                                lastModified = 0L,
                                errorReason = "本地安装包不存在，可能已被移动或删除",
                                iconBitmap = null,
                                inspectVersion = versionCounter.incrementAndGet()
                            )
                            synchronized(cacheLock) { inspectCache.put(key, next) }
                            invalidateShaForEntry(entry.filePath, entry.publicUri)
                            anyChanged = true
                        }
                        continue
                    }
                    val sizeChanged = pubMeta.size > 0L && entry.fileSize > 0L && pubMeta.size != entry.fileSize
                    val mtimeChanged = pubMeta.lastModifiedMs > 0L && entry.lastModified > 0L && pubMeta.lastModifiedMs != entry.lastModified
                    if (!entry.resolvedFromPublicUri || entry.fileMissing || sizeChanged || mtimeChanged) {
                        invalidationGen.incrementAndGet()
                        synchronized(cacheLock) { inspectCache.remove(key) }
                        invalidateShaForEntry(entry.filePath, entry.publicUri)
                        anyChanged = true
                        continue
                    }
                } else {
                    if (!entry.fileMissing || entry.valid) {
                        val next = entry.copy(
                            valid = false,
                            fileMissing = true,
                            fileSize = 0L,
                            lastModified = 0L,
                            errorReason = "本地安装包不存在，可能已被移动或删除",
                            iconBitmap = null,
                            inspectVersion = versionCounter.incrementAndGet()
                        )
                        synchronized(cacheLock) { inspectCache.put(key, next) }
                        invalidateShaForEntry(entry.filePath, entry.publicUri)
                        anyChanged = true
                    }
                    continue
                }

                if (!entry.valid || entry.packageName.isBlank()) continue
                val (instVerName, instVerCode, cmp) = compareWithInstalled(
                    pm = pm,
                    packageName = entry.packageName,
                    apkVersionCode = entry.versionCode,
                    apkSigners = entry.signingCertSha256List,
                    apkMultipleSigners = entry.hasMultipleSigners
                )
                if (instVerName != entry.installedVersionName ||
                    instVerCode != entry.installedVersionCode ||
                    cmp != entry.comparison
                ) {
                    val updated = entry.copy(
                        installedVersionName = instVerName,
                        installedVersionCode = instVerCode,
                        comparison = cmp,
                        inspectVersion = versionCounter.incrementAndGet()
                    )
                    synchronized(cacheLock) { inspectCache.put(key, updated) }
                    anyChanged = true
                }
            }
            anyChanged
        }
    }

    /**
     * Cancellable 64KB streaming SHA-256 calculation supporting both localPath and publicUri fallback
     * (caller must pass blank publicUri for SOURCE_APP_UPDATE tasks).
     */
    suspend fun computeFileSha256(
        context: Context,
        filePath: String,
        publicUri: String = "",
        fileSize: Long,
        lastModified: Long
    ): String {
        val normPath = filePath.trim()
        val normUri = publicUri.trim()
        val appCtx = context.applicationContext
        return withContext(inspectDispatcher) {
            val file = if (normPath.isNotBlank()) File(normPath) else null
            if (file != null && file.isFile && file.length() > 0L) {
                val actualSize = file.length()
                val actualMtime = file.lastModified()
                val actualKey = "$normPath|$actualSize|$actualMtime"
                synchronized(cacheLock) { sha256Cache.get(actualKey) }?.let { return@withContext it }

                val digest = MessageDigest.getInstance("SHA-256")
                val buf = ByteArray(64 * 1024)
                FileInputStream(file).use { input ->
                    while (true) {
                        coroutineContext.ensureActive()
                        val n = input.read(buf)
                        if (n <= 0) break
                        digest.update(buf, 0, n)
                    }
                }
                val hex = bytesToUpperHex(digest.digest())
                synchronized(cacheLock) { sha256Cache.put(actualKey, hex) }
                return@withContext hex
            }

            if (normUri.isNotBlank()) {
                val pubMeta = probePublicUriMeta(appCtx, normUri)
                if (!pubMeta.readable) return@withContext ""
                val keySize = if (pubMeta.size > 0L) pubMeta.size else fileSize
                val keyMtime = if (pubMeta.lastModifiedMs > 0L) pubMeta.lastModifiedMs else lastModified
                val uriKey = "uri|$normUri|$keySize|$keyMtime"
                synchronized(cacheLock) { sha256Cache.get(uriKey) }?.let { return@withContext it }

                val digest = MessageDigest.getInstance("SHA-256")
                val buf = ByteArray(64 * 1024)
                val uri = Uri.parse(normUri)
                val stream = appCtx.contentResolver.openInputStream(uri) ?: return@withContext ""
                stream.use { input ->
                    while (true) {
                        coroutineContext.ensureActive()
                        val n = input.read(buf)
                        if (n <= 0) break
                        digest.update(buf, 0, n)
                    }
                }
                val hex = bytesToUpperHex(digest.digest())
                synchronized(cacheLock) { sha256Cache.put(uriKey, hex) }
                return@withContext hex
            }

            ""
        }
    }

    fun isSensitivePermission(perm: String): Boolean = SENSITIVE_PERMISSION_LABELS.containsKey(perm)

    fun permissionLabel(perm: String): String {
        SENSITIVE_PERMISSION_LABELS[perm]?.let { return it }
        NORMAL_PERMISSION_LABELS[perm]?.let { return it }
        return perm.substringAfterLast('.')
    }

    fun formatCertFingerprintShort(sha256: String): String {
        val clean = sha256.trim()
        if (clean.length < 16) return clean
        return "${clean.take(8)}:${clean.substring(8, 16)}…${clean.takeLast(8)}"
    }

    private fun invalidateShaForEntry(filePath: String, publicUri: String) {
        val pathPrefix = if (filePath.isNotBlank()) "$filePath|" else ""
        val uriPrefix = if (publicUri.isNotBlank()) "uri|$publicUri|" else ""
        if (pathPrefix.isEmpty() && uriPrefix.isEmpty()) return
        synchronized(cacheLock) {
            val snap = sha256Cache.snapshot()
            for (k in snap.keys) {
                if ((pathPrefix.isNotEmpty() && k.startsWith(pathPrefix)) ||
                    (uriPrefix.isNotEmpty() && k.startsWith(uriPrefix))
                ) {
                    sha256Cache.remove(k)
                }
            }
        }
    }

    private fun probePublicUriMeta(appCtx: Context, publicUriStr: String): PublicUriMeta {
        val trimmed = publicUriStr.trim()
        if (trimmed.isEmpty()) return PublicUriMeta(readable = false, size = 0L, lastModifiedMs = 0L)
        return runCatching {
            val uri = Uri.parse(trimmed)
            var statSize = -1L
            val readable = appCtx.contentResolver.openFileDescriptor(uri, "r")?.use { pfd ->
                statSize = pfd.statSize
                statSize != 0L
            } ?: false
            if (!readable) {
                return@runCatching PublicUriMeta(readable = false, size = 0L, lastModifiedMs = 0L)
            }
            var queriedSize = -1L
            var queriedMtimeMs = 0L
            runCatching {
                val projection = arrayOf(OpenableColumns.SIZE, MediaStore.MediaColumns.DATE_MODIFIED)
                appCtx.contentResolver.query(uri, projection, null, null, null)?.use { cursor ->
                    if (cursor.moveToFirst()) {
                        val sizeIdx = cursor.getColumnIndex(OpenableColumns.SIZE)
                        if (sizeIdx >= 0 && !cursor.isNull(sizeIdx)) {
                            queriedSize = cursor.getLong(sizeIdx)
                        }
                        val mtimeIdx = cursor.getColumnIndex(MediaStore.MediaColumns.DATE_MODIFIED)
                        if (mtimeIdx >= 0 && !cursor.isNull(mtimeIdx)) {
                            val sec = cursor.getLong(mtimeIdx)
                            if (sec > 0L) queriedMtimeMs = sec * 1000L
                        }
                    }
                }
            }
            val finalSize = when {
                queriedSize > 0L -> queriedSize
                statSize > 0L -> statSize
                else -> 0L
            }
            PublicUriMeta(readable = true, size = finalSize, lastModifiedMs = queriedMtimeMs)
        }.getOrDefault(PublicUriMeta(readable = false, size = 0L, lastModifiedMs = 0L))
    }

    private fun cleanupStaleStageFilesIfNeeded(stageDir: File) {
        if (!cleanedStaleStageOnce.compareAndSet(false, true)) return
        val cutoff = System.currentTimeMillis() - STALE_STAGE_MAX_AGE_MS
        runCatching {
            stageDir.listFiles()?.forEach { f ->
                if (f.isFile && f.lastModified() < cutoff) {
                    f.delete()
                }
            }
        }
    }

    private suspend fun inspectOnIo(
        appCtx: Context,
        cacheKey: String,
        localPath: String,
        publicUri: String
    ): ApkInspectResult {
        val localFile = if (localPath.isNotBlank()) File(localPath) else null
        if (localFile != null && localFile.isFile && localFile.length() > 0L) {
            return parseApkFile(
                appCtx = appCtx,
                cacheKey = cacheKey,
                filePath = localPath,
                publicUri = publicUri,
                resolvedFromPublicUri = false,
                apkFile = localFile,
                reportedSize = localFile.length(),
                reportedMtime = localFile.lastModified()
            )
        }

        if (publicUri.isNotBlank()) {
            val pubMeta = probePublicUriMeta(appCtx, publicUri)
            if (!pubMeta.readable) {
                return ApkInspectResult(
                    cacheKey = cacheKey,
                    filePath = localPath,
                    publicUri = publicUri,
                    resolvedFromPublicUri = false,
                    fileMissing = true,
                    fileSize = 0L,
                    lastModified = 0L,
                    valid = false,
                    errorReason = "本地安装包不存在，可能已被移动或删除",
                    inspectVersion = versionCounter.incrementAndGet()
                )
            }
            if (pubMeta.size > MAX_PUBLIC_APK_STAGE_BYTES) {
                return ApkInspectResult(
                    cacheKey = cacheKey,
                    filePath = localPath,
                    publicUri = publicUri,
                    resolvedFromPublicUri = true,
                    fileMissing = false,
                    fileSize = pubMeta.size,
                    lastModified = pubMeta.lastModifiedMs,
                    valid = false,
                    errorReason = "安装包体积过大，暂不支持详情解析",
                    inspectVersion = versionCounter.incrementAndGet()
                )
            }

            val stageDir = File(appCtx.cacheDir, STAGE_DIR_NAME).apply { mkdirs() }
            cleanupStaleStageFilesIfNeeded(stageDir)
            val tmpFile = File(stageDir, "inspect_${UUID.randomUUID()}.apk")
            try {
                var copiedBytes = 0L
                val uri = Uri.parse(publicUri)
                val input = appCtx.contentResolver.openInputStream(uri)
                    ?: return ApkInspectResult(
                        cacheKey = cacheKey,
                        filePath = localPath,
                        publicUri = publicUri,
                        resolvedFromPublicUri = false,
                        fileMissing = true,
                        fileSize = 0L,
                        lastModified = 0L,
                        valid = false,
                        errorReason = "本地安装包不存在，可能已被移动或删除",
                        inspectVersion = versionCounter.incrementAndGet()
                    )
                input.use { src ->
                    FileOutputStream(tmpFile).use { dst ->
                        val buf = ByteArray(64 * 1024)
                        while (true) {
                            coroutineContext.ensureActive()
                            val n = src.read(buf)
                            if (n <= 0) break
                            copiedBytes += n
                            if (copiedBytes > MAX_PUBLIC_APK_STAGE_BYTES) {
                                return ApkInspectResult(
                                    cacheKey = cacheKey,
                                    filePath = localPath,
                                    publicUri = publicUri,
                                    resolvedFromPublicUri = true,
                                    fileMissing = false,
                                    fileSize = copiedBytes,
                                    lastModified = pubMeta.lastModifiedMs,
                                    valid = false,
                                    errorReason = "安装包体积过大，暂不支持详情解析",
                                    inspectVersion = versionCounter.incrementAndGet()
                                )
                            }
                            dst.write(buf, 0, n)
                        }
                    }
                }
                if (copiedBytes <= 0L) {
                    return ApkInspectResult(
                        cacheKey = cacheKey,
                        filePath = localPath,
                        publicUri = publicUri,
                        resolvedFromPublicUri = false,
                        fileMissing = true,
                        fileSize = 0L,
                        lastModified = 0L,
                        valid = false,
                        errorReason = "本地安装包不存在，可能已被移动或删除",
                        inspectVersion = versionCounter.incrementAndGet()
                    )
                }
                return parseApkFile(
                    appCtx = appCtx,
                    cacheKey = cacheKey,
                    filePath = localPath,
                    publicUri = publicUri,
                    resolvedFromPublicUri = true,
                    apkFile = tmpFile,
                    reportedSize = if (pubMeta.size > 0L) pubMeta.size else copiedBytes,
                    reportedMtime = pubMeta.lastModifiedMs
                )
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                return ApkInspectResult(
                    cacheKey = cacheKey,
                    filePath = localPath,
                    publicUri = publicUri,
                    resolvedFromPublicUri = true,
                    fileMissing = false,
                    fileSize = pubMeta.size,
                    lastModified = pubMeta.lastModifiedMs,
                    valid = false,
                    errorReason = "安装包解析失败：${t.message?.take(60) ?: t.javaClass.simpleName}",
                    inspectVersion = versionCounter.incrementAndGet()
                )
            } finally {
                runCatching { tmpFile.delete() }
            }
        }

        return ApkInspectResult(
            cacheKey = cacheKey,
            filePath = localPath,
            publicUri = publicUri,
            resolvedFromPublicUri = false,
            fileMissing = true,
            fileSize = 0L,
            lastModified = 0L,
            valid = false,
            errorReason = "本地安装包不存在，可能已被移动或删除",
            inspectVersion = versionCounter.incrementAndGet()
        )
    }

    private fun parseApkFile(
        appCtx: Context,
        cacheKey: String,
        filePath: String,
        publicUri: String,
        resolvedFromPublicUri: Boolean,
        apkFile: File,
        reportedSize: Long,
        reportedMtime: Long
    ): ApkInspectResult {
        val archivePath = apkFile.absolutePath
        val pm = appCtx.packageManager

        return try {
            val baseFlags = PackageManager.GET_PERMISSIONS or
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                    PackageManager.GET_SIGNING_CERTIFICATES
                } else {
                    @Suppress("DEPRECATION")
                    PackageManager.GET_SIGNATURES
                }
            val pkgInfo = getArchivePackageInfoCompat(pm, archivePath, baseFlags)
            val appInfo = pkgInfo?.applicationInfo
            if (pkgInfo == null || appInfo == null || pkgInfo.packageName.isNullOrBlank()) {
                return ApkInspectResult(
                    cacheKey = cacheKey,
                    filePath = filePath,
                    publicUri = publicUri,
                    resolvedFromPublicUri = resolvedFromPublicUri,
                    fileMissing = false,
                    fileSize = reportedSize,
                    lastModified = reportedMtime,
                    valid = false,
                    errorReason = "无法解析安装包清单，文件可能已损坏或不完整",
                    inspectVersion = versionCounter.incrementAndGet()
                )
            }

            // Required for PackageManager to resolve real label & icon from an uninstalled archive.
            appInfo.sourceDir = archivePath
            appInfo.publicSourceDir = archivePath

            val packageName = pkgInfo.packageName.orEmpty().trim()
            val label = runCatching {
                appInfo.loadLabel(pm)?.toString()?.trim().orEmpty()
            }.getOrDefault("").ifBlank { packageName }

            val versionName = pkgInfo.versionName.orEmpty().trim()
            val versionCode = readVersionCodeCompat(pkgInfo)
            val minSdk = appInfo.minSdkVersion
            val targetSdk = appInfo.targetSdkVersion
            val isDebuggable = (appInfo.flags and ApplicationInfo.FLAG_DEBUGGABLE) != 0
            val permissions = pkgInfo.requestedPermissions
                ?.filter { it.isNotBlank() }
                ?.distinct()
                .orEmpty()

            // Dual-stage signer extraction: on Android 9/10, GET_SIGNING_CERTIFICATES may return null
            // for uninstalled APKs; fall back to GET_SIGNATURES ONLY for signatures without clobbering
            // permissions/applicationInfo collected above.
            var signerExtract = extractSigners(pkgInfo)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P && signerExtract.sha256List.isEmpty()) {
                @Suppress("DEPRECATION")
                val legacyInfo = runCatching {
                    getArchivePackageInfoCompat(pm, archivePath, PackageManager.GET_SIGNATURES)
                }.getOrNull()
                if (legacyInfo != null) {
                    val legacyExtract = extractLegacySigners(legacyInfo)
                    if (legacyExtract.sha256List.isNotEmpty()) {
                        signerExtract = legacyExtract
                    }
                }
            }

            // Icon loading & rasterization are isolated so broken icons never invalidate the whole APK.
            val iconBitmap = runCatching {
                val drawable = appInfo.loadIcon(pm)
                val targetPx = (48f * appCtx.resources.displayMetrics.density).toInt().coerceIn(48, MAX_ICON_PX)
                rasterizeDrawableSquare(drawable, targetPx)
            }.getOrNull()

            val abis = extractAbisSafely(apkFile)
            val supportedAbis = Build.SUPPORTED_ABIS.toSet()
            val abiCompatible = abis.isEmpty() || abis.any { it in supportedAbis }
            val sdkCompatible = minSdk <= 0 || Build.VERSION.SDK_INT >= minSdk

            val (instVerName, instVerCode, comparison) = compareWithInstalled(
                pm = pm,
                packageName = packageName,
                apkVersionCode = versionCode,
                apkSigners = signerExtract.sha256List,
                apkMultipleSigners = signerExtract.hasMultipleSigners
            )

            ApkInspectResult(
                cacheKey = cacheKey,
                filePath = filePath,
                publicUri = publicUri,
                resolvedFromPublicUri = resolvedFromPublicUri,
                fileMissing = false,
                fileSize = reportedSize,
                lastModified = reportedMtime,
                valid = true,
                appLabel = label,
                packageName = packageName,
                versionName = versionName,
                versionCode = versionCode,
                minSdk = minSdk,
                targetSdk = targetSdk,
                isDebuggable = isDebuggable,
                abis = abis,
                abiCompatible = abiCompatible,
                sdkCompatible = sdkCompatible,
                signingCertSha256List = signerExtract.sha256List,
                hasMultipleSigners = signerExtract.hasMultipleSigners,
                requestedPermissions = permissions,
                installedVersionName = instVerName,
                installedVersionCode = instVerCode,
                comparison = comparison,
                iconBitmap = iconBitmap,
                inspectVersion = versionCounter.incrementAndGet()
            )
        } catch (t: Throwable) {
            ApkInspectResult(
                cacheKey = cacheKey,
                filePath = filePath,
                publicUri = publicUri,
                resolvedFromPublicUri = resolvedFromPublicUri,
                fileMissing = false,
                fileSize = reportedSize,
                lastModified = reportedMtime,
                valid = false,
                errorReason = "安装包解析失败：${t.message?.take(60) ?: t.javaClass.simpleName}",
                inspectVersion = versionCounter.incrementAndGet()
            )
        }
    }

    private fun compareWithInstalled(
        pm: PackageManager,
        packageName: String,
        apkVersionCode: Long,
        apkSigners: List<String>,
        apkMultipleSigners: Boolean
    ): Triple<String, Long, ApkInstallComparison> {
        if (packageName.isBlank()) {
            return Triple("", 0L, ApkInstallComparison.NOT_INSTALLED)
        }
        val signFlag = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            PackageManager.GET_SIGNING_CERTIFICATES
        } else {
            @Suppress("DEPRECATION")
            PackageManager.GET_SIGNATURES
        }
        val installed = runCatching {
            getInstalledPackageInfoCompat(pm, packageName, signFlag)
        }.getOrNull() ?: return Triple("", 0L, ApkInstallComparison.NOT_INSTALLED)

        val instVerName = installed.versionName.orEmpty().trim()
        val instVerCode = readVersionCodeCompat(installed)

        var instExtract = extractSigners(installed)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P && instExtract.sha256List.isEmpty()) {
            @Suppress("DEPRECATION")
            val legacyInst = runCatching {
                getInstalledPackageInfoCompat(pm, packageName, PackageManager.GET_SIGNATURES)
            }.getOrNull()
            if (legacyInst != null) {
                val legacy = extractLegacySigners(legacyInst)
                if (legacy.sha256List.isNotEmpty()) {
                    instExtract = legacy
                }
            }
        }

        // Only flag SIGNATURE_MISMATCH when both sides successfully reported signer certs.
        if (apkSigners.isNotEmpty() && instExtract.sha256List.isNotEmpty()) {
            val apkSet = apkSigners.toSet()
            val instSet = instExtract.sha256List.toSet()
            val signaturesCompatible = if (apkMultipleSigners || instExtract.hasMultipleSigners) {
                apkSet == instSet
            } else {
                apkSet.any { it in instSet }
            }
            if (!signaturesCompatible) {
                return Triple(instVerName, instVerCode, ApkInstallComparison.SIGNATURE_MISMATCH)
            }
        }

        val cmp = when {
            apkVersionCode > instVerCode -> ApkInstallComparison.UPGRADE
            apkVersionCode < instVerCode -> ApkInstallComparison.DOWNGRADE
            else -> ApkInstallComparison.SAME_VERSION
        }
        return Triple(instVerName, instVerCode, cmp)
    }

    private fun extractAbisSafely(file: File): List<String> {
        return runCatching {
            val found = LinkedHashSet<String>()
            ZipFile(file).use { zip ->
                val entries = zip.entries()
                var scanned = 0
                while (entries.hasMoreElements() && scanned < MAX_ZIP_ENTRIES) {
                    scanned++
                    val e = entries.nextElement()
                    if (e.isDirectory) continue
                    val name = e.name
                    if (!name.startsWith("lib/") || !name.endsWith(".so")) continue
                    val parts = name.split('/')
                    if (parts.size == 3 && parts[0] == "lib" && parts[2].isNotEmpty()) {
                        val abi = parts[1]
                        if (abi in KNOWN_ABIS) {
                            found.add(abi)
                        }
                    }
                }
            }
            // Prefer arm64-v8a first for concise display.
            val priority = listOf("arm64-v8a", "armeabi-v7a", "x86_64", "x86", "riscv64")
            found.sortedWith(compareBy({
                val idx = priority.indexOf(it)
                if (idx >= 0) idx else priority.size
            }, { it }))
        }.getOrDefault(emptyList())
    }

    private fun rasterizeDrawableSquare(drawable: Drawable, sizePx: Int): Bitmap {
        val bmp = Bitmap.createBitmap(sizePx, sizePx, Bitmap.Config.ARGB_8888)
        val canvas = Canvas(bmp)
        drawable.setBounds(0, 0, sizePx, sizePx)
        drawable.draw(canvas)
        return bmp
    }

    private fun getArchivePackageInfoCompat(pm: PackageManager, apkPath: String, flags: Int): PackageInfo? {
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            pm.getPackageArchiveInfo(apkPath, PackageManager.PackageInfoFlags.of(flags.toLong()))
        } else {
            @Suppress("DEPRECATION")
            pm.getPackageArchiveInfo(apkPath, flags)
        }
    }

    private fun getInstalledPackageInfoCompat(pm: PackageManager, packageName: String, flags: Int): PackageInfo? {
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            pm.getPackageInfo(packageName, PackageManager.PackageInfoFlags.of(flags.toLong()))
        } else {
            @Suppress("DEPRECATION")
            pm.getPackageInfo(packageName, flags)
        }
    }

    private fun readVersionCodeCompat(pkgInfo: PackageInfo): Long {
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            pkgInfo.longVersionCode
        } else {
            @Suppress("DEPRECATION")
            pkgInfo.versionCode.toLong()
        }
    }

    private fun extractSigners(pkgInfo: PackageInfo): SignerExtract {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            val info = pkgInfo.signingInfo
            if (info != null) {
                val multi = info.hasMultipleSigners()
                val rawSigs = if (multi) {
                    info.apkContentsSigners
                } else {
                    info.signingCertificateHistory?.takeIf { it.isNotEmpty() } ?: info.apkContentsSigners
                }
                val hashes = rawSigs?.mapNotNull { sig ->
                    runCatching { sha256UpperHex(sig.toByteArray()) }.getOrNull()
                }?.distinct().orEmpty()
                return SignerExtract(hashes, multi)
            }
            return SignerExtract(emptyList(), false)
        }
        return extractLegacySigners(pkgInfo)
    }

    @Suppress("DEPRECATION")
    private fun extractLegacySigners(pkgInfo: PackageInfo): SignerExtract {
        val rawSigs = pkgInfo.signatures
        val hashes = rawSigs?.mapNotNull { sig ->
            runCatching { sha256UpperHex(sig.toByteArray()) }.getOrNull()
        }?.distinct().orEmpty()
        return SignerExtract(hashes, hashes.size > 1)
    }

    private fun sha256UpperHex(bytes: ByteArray): String {
        val digest = MessageDigest.getInstance("SHA-256").digest(bytes)
        return bytesToUpperHex(digest)
    }

    private fun bytesToUpperHex(bytes: ByteArray): String {
        val sb = StringBuilder(bytes.size * 2)
        for (b in bytes) {
            sb.append(String.format(Locale.US, "%02X", b.toInt() and 0xFF))
        }
        return sb.toString()
    }
}
