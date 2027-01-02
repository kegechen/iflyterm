package io.qzz.ifly.agychat.data

import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.content.SharedPreferences
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.os.Handler
import android.os.Looper
import android.provider.MediaStore
import android.view.View
import android.view.ViewGroup
import androidx.core.app.NotificationCompat
import androidx.core.content.ContextCompat
import androidx.core.content.FileProvider
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsCompat
import com.google.android.material.snackbar.Snackbar
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.DownloadManagerActivity
import io.qzz.ifly.agychat.HostTag
import io.qzz.ifly.agychat.R
import okhttp3.Call
import okhttp3.OkHttpClient
import okhttp3.Request
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.io.IOException
import java.net.URLDecoder
import java.net.URLEncoder
import java.util.Locale
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CopyOnWriteArraySet
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

data class DownloadTask(
    val id: String = UUID.randomUUID().toString(),
    var fileName: String,
    val remotePath: String,
    var hostId: String = "",
    var hostName: String = "",
    var mimeType: String = "application/octet-stream",
    var localPath: String = "",
    var partPath: String = "",
    var publicUri: String = "",
    var etag: String = "",
    var lastModified: String = "",
    var downloadedBytes: Long = 0L,
    var totalBytes: Long = -1L,
    var speedBps: Long = 0L,
    var status: String = STATUS_DOWNLOADING, // downloading | paused | completed | failed
    var errorMsg: String = "",
    val createdAt: Long = System.currentTimeMillis(),
    var completedAt: Long = 0L,
    val sourceType: String = SOURCE_HOST_FILE, // host_file | app_update
    var updateRawUrl: String = "",
    var updateSha256Url: String = "",
    var updateExpectedSha256: String = "",
    var updateReleasePageUrl: String = "",
    var updateVersionTag: String = "",
    var updateAssetReleaseTag: String = "",
    var activeTierLabel: String = ""
) {
    companion object {
        const val STATUS_DOWNLOADING = "downloading"
        const val STATUS_PAUSED = "paused"
        const val STATUS_COMPLETED = "completed"
        const val STATUS_FAILED = "failed"
        const val SOURCE_HOST_FILE = "host_file"
        const val SOURCE_APP_UPDATE = "app_update"
    }
}

/**
 * Chrome-style non-blocking background download engine with true HTTP Range pause/resume,
 * persistent task history, public Download/AgyChat export, and Android progress/completion notifications.
 */
object DownloadTaskStore {
    private const val CHANNEL_PROGRESS = "agy_downloads_progress"
    private const val CHANNEL_DONE = "agy_downloads_done"
    private const val PREF_NAME = "agy_download_manager"
    private const val KEY_TASKS = "tasks_json"
    private const val MAX_AUTO_RETRIES = 3

    private class HttpStatusException(val code: Int, message: String) : IOException(message)

    private val mainHandler = Handler(Looper.getMainLooper())
    private val pool = Executors.newFixedThreadPool(2) { r ->
        Thread(r, "agy-bg-download").apply { isDaemon = true }
    }
    private val client: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .addInterceptor(AgyChatApp.instance.localProxyAuthInterceptor)
            .connectTimeout(15, TimeUnit.SECONDS)
            .readTimeout(5, TimeUnit.MINUTES)
            .writeTimeout(30, TimeUnit.SECONDS)
            .build()
    }

    private val updateClient: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(15, TimeUnit.SECONDS)
            .readTimeout(90, TimeUnit.SECONDS)
            .followRedirects(true)
            .followSslRedirects(false)
            .build()
    }

    private val lock = Any()
    private val tasks = mutableListOf<DownloadTask>()
    private val taskLocks = ConcurrentHashMap<String, Any>()
    private val activeCalls = ConcurrentHashMap<String, Call>()
    private val activeRunTokens = ConcurrentHashMap<String, String>()
    private val pausedFlags = ConcurrentHashMap<String, Boolean>()
    private val deletedFlags = ConcurrentHashMap<String, Boolean>()
    private val listeners = CopyOnWriteArraySet<() -> Unit>()

    @Volatile
    private var initialized = false

    @Volatile
    private var hostTaskSnapshot: List<DownloadTask> = emptyList()

    private fun refreshHostTaskSnapshotLocked() {
        hostTaskSnapshot = tasks
            .filter { it.sourceType == DownloadTask.SOURCE_HOST_FILE }
            .map { it.copy() }
    }

    fun init(context: Context) {
        if (initialized) return
        synchronized(lock) {
            if (initialized) return
            ensureNotificationChannels(context.applicationContext)
            loadFromPrefs(context.applicationContext)
            // Any task that was "downloading" before app process died becomes "paused" so user can resume cleanly.
            // Also backfill legacy tasks missing hostId to migratedLegacyHostId.
            val legacyHostId = HostStore.migratedLegacyHostId
            val legacyHostName = if (legacyHostId.isNotBlank()) HostStore.getHost(legacyHostId)?.name.orEmpty() else ""
            var changed = false
            for (t in tasks) {
                if (t.status == DownloadTask.STATUS_DOWNLOADING) {
                    t.status = DownloadTask.STATUS_PAUSED
                    t.speedBps = 0L
                    changed = true
                }
                if (t.sourceType == DownloadTask.SOURCE_HOST_FILE &&
                    t.hostId.isBlank() &&
                    t.status != DownloadTask.STATUS_COMPLETED &&
                    legacyHostId.isNotBlank()
                ) {
                    t.hostId = legacyHostId
                    t.hostName = legacyHostName
                    changed = true
                }
            }
            if (changed) saveToPrefsLocked(context.applicationContext)
            refreshHostTaskSnapshotLocked()
            initialized = true
        }
    }

    fun onHostSwitched(context: Context, newHostId: String) {
        val appCtx = context.applicationContext
        val toPauseIds = mutableListOf<String>()
        synchronized(lock) {
            var changed = false
            for (t in tasks) {
                // Only pause host-bound file downloads on host switch; internet app updates keep running.
                if (t.sourceType == DownloadTask.SOURCE_HOST_FILE && t.status == DownloadTask.STATUS_DOWNLOADING) {
                    t.status = DownloadTask.STATUS_PAUSED
                    t.speedBps = 0L
                    t.activeTierLabel = ""
                    t.errorMsg = if (t.hostId != newHostId) "已切换主机，下载已暂停" else "连接已重建，请点击继续"
                    toPauseIds.add(t.id)
                    changed = true
                }
            }
            if (changed) saveToPrefsLocked(appCtx)
        }
        for (id in toPauseIds) {
            pausedFlags[id] = true
            activeRunTokens.remove(id)
            activeCalls.remove(id)?.cancel()
            cancelNotification(appCtx, id)
        }
        Thread {
            runCatching { client.connectionPool.evictAll() }
        }.apply { isDaemon = true }.start()
        if (toPauseIds.isNotEmpty()) {
            notifyListeners()
        }
    }

    fun addListener(cb: () -> Unit) {
        listeners.add(cb)
    }

    fun removeListener(cb: () -> Unit) {
        listeners.remove(cb)
    }

    private fun notifyListeners() {
        synchronized(lock) { refreshHostTaskSnapshotLocked() }
        mainHandler.post {
            for (cb in listeners) {
                runCatching { cb() }
            }
        }
    }

    fun listTasks(): List<DownloadTask> = synchronized(lock) {
        tasks.map { it.copy() }
    }

    fun activeDownloadCount(): Int = synchronized(lock) {
        tasks.count { it.status == DownloadTask.STATUS_DOWNLOADING }
    }

    fun normalizeRemotePathKey(remotePath: String): String {
        var s = remotePath.trim().substringBefore('#')
        if (s.startsWith("file://", ignoreCase = true)) {
            s = s.substring(7)
            s = runCatching { URLDecoder.decode(s, "UTF-8") }.getOrDefault(s)
            if (s.length >= 3 && s[0] == '/' && s[2] == ':') {
                s = s.substring(1)
            }
        }
        s = s.replace('\\', '/')
        if (s.length >= 3 && s[0].isLetter() && s[1] == ':' && s[2] == '/') {
            s = s.lowercase(Locale.ROOT)
        }
        return s
    }

    /**
     * Pure in-memory lookup (zero disk I/O) returning the active downloading task for (hostId, remotePath)
     * if one exists, otherwise the most recent task in [tasks] (newest-first).
     * Fail-closed when [hostId] is blank to guarantee strict multi-host isolation.
     */
    fun findLatestForRemotePath(hostId: String, remotePath: String): DownloadTask? {
        if (hostId.isBlank()) return null
        val normKey = normalizeRemotePathKey(remotePath)
        if (normKey.isEmpty()) return null
        return synchronized(lock) {
            var newestMatch: DownloadTask? = null
            for (t in tasks) {
                if (t.sourceType != DownloadTask.SOURCE_HOST_FILE) continue
                if (t.hostId != hostId) continue
                if (normalizeRemotePathKey(t.remotePath) != normKey) continue
                if (t.status == DownloadTask.STATUS_DOWNLOADING) {
                    return@synchronized t.copy()
                }
                if (newestMatch == null) {
                    newestMatch = t
                }
            }
            newestMatch?.copy()
        }
    }

    /**
     * Returns a single-lock in-memory map of normalized remotePath -> best DownloadTask for [hostId],
     * prioritizing any active downloading task over the newest historical task.
     * Fail-closed when [hostId] is blank.
     */
    fun snapshotByRemotePathForHost(hostId: String): Map<String, DownloadTask> {
        if (hostId.isBlank()) return emptyMap()
        return synchronized(lock) {
            val bestByKey = HashMap<String, DownloadTask>()
            for (t in tasks) {
                if (t.sourceType != DownloadTask.SOURCE_HOST_FILE) continue
                if (t.hostId != hostId) continue
                val key = normalizeRemotePathKey(t.remotePath)
                if (key.isEmpty()) continue
                val existing = bestByKey[key]
                if (existing == null ||
                    (t.status == DownloadTask.STATUS_DOWNLOADING && existing.status != DownloadTask.STATUS_DOWNLOADING)
                ) {
                    bestByKey[key] = t.copy()
                }
            }
            bestByKey
        }
    }

    fun enqueue(context: Context, remotePath: String, suggestedName: String, knownTotalBytes: Long = -1L): DownloadTask {
        val appCtx = context.applicationContext
        init(appCtx)

        val activeHost = AgyChatApp.instance.getActiveHost()
        val activeHostId = activeHost?.id.orEmpty()
        val normPath = normalizeRemotePathKey(remotePath)
        // Reuse an in-progress, paused, or failed task for the exact same (hostId, normalized remotePath)
        // so re-tapping a failed file link resumes its .part breakpoint instead of creating duplicates.
        val reusable: DownloadTask? = synchronized(lock) {
            tasks.find {
                it.sourceType == DownloadTask.SOURCE_HOST_FILE &&
                    it.hostId == activeHostId &&
                    normalizeRemotePathKey(it.remotePath) == normPath &&
                    it.status != DownloadTask.STATUS_COMPLETED
            }?.copy()
        }
        if (reusable != null) {
            if (reusable.status == DownloadTask.STATUS_DOWNLOADING) {
                return reusable
            }
            val partFile = File(reusable.partPath.ifBlank { "${reusable.localPath}.part" })
            val savedBytes = if (partFile.exists()) partFile.length() else 0L
            var shouldStart = false
            var reusedCopy: DownloadTask? = null
            synchronized(lock) {
                val cur = tasks.find { it.id == reusable.id }
                if (cur != null) {
                    when (cur.status) {
                        DownloadTask.STATUS_DOWNLOADING -> reusedCopy = cur.copy()
                        DownloadTask.STATUS_PAUSED, DownloadTask.STATUS_FAILED -> {
                            cur.downloadedBytes = savedBytes
                            if (cur.totalBytes <= 0L && knownTotalBytes > 0L) {
                                cur.totalBytes = knownTotalBytes
                            }
                            cur.status = DownloadTask.STATUS_DOWNLOADING
                            cur.errorMsg = ""
                            cur.speedBps = 0L
                            cur.activeTierLabel = ""
                            saveToPrefsLocked(appCtx)
                            reusedCopy = cur.copy()
                            shouldStart = true
                        }
                    }
                }
            }
            if (reusedCopy != null) {
                if (shouldStart) {
                    pausedFlags.remove(reusable.id)
                    deletedFlags.remove(reusable.id)
                    notifyListeners()
                    startWorker(appCtx, reusable.id)
                }
                return reusedCopy!!
            }
        }

        val rawName = suggestedName.ifBlank {
            remotePath.substringBefore('#').substringAfterLast('/').substringAfterLast('\\')
        }
        val cleanName = sanitizeFileName(rawName)
        val dir = downloadWorkDir(appCtx)
        val taskId = UUID.randomUUID().toString()
        val finalFile = uniqueFile(dir, cleanName)
        val partFile = File(dir, "${finalFile.name}.part")

        val task = DownloadTask(
            id = taskId,
            fileName = finalFile.name,
            remotePath = remotePath,
            hostId = activeHostId,
            hostName = activeHost?.name.orEmpty(),
            localPath = finalFile.absolutePath,
            partPath = partFile.absolutePath,
            totalBytes = if (knownTotalBytes > 0L) knownTotalBytes else -1L,
            status = DownloadTask.STATUS_DOWNLOADING
        )
        synchronized(lock) {
            tasks.add(0, task)
            saveToPrefsLocked(appCtx)
        }
        notifyListeners()
        startWorker(appCtx, task.id)
        return task.copy()
    }

    /**
     * Enqueue an official app self-update APK into the background Download Manager with
     * multi-tier proxy fallback and Fail-Closed SHA-256 verification.
     * MUST be called off the main thread because verifying a cached APK hashes the file on disk.
     * Returns (task, alreadyVerifiedReady).
     */
    fun enqueueAppUpdate(context: Context, info: ReleaseUpdateInfo): Pair<DownloadTask, Boolean> {
        val appCtx = context.applicationContext
        init(appCtx)
        val cleanName = sanitizeFileName(info.apkName)
        val dir = updatesWorkDir(appCtx)

        // Step 1: Inspect existing task under lock WITHOUT doing disk I/O.
        var candidateTask: DownloadTask? = null
        synchronized(lock) {
            val existing = tasks.find {
                it.sourceType == DownloadTask.SOURCE_APP_UPDATE && it.fileName.equals(cleanName, ignoreCase = true)
            }
            if (existing != null) {
                if (existing.status == DownloadTask.STATUS_DOWNLOADING) {
                    return existing.copy() to false
                }
                if (existing.status == DownloadTask.STATUS_COMPLETED && existing.localPath.isNotBlank()) {
                    candidateTask = existing.copy()
                }
            }
        }

        // Step 2: Verify cached APK hash strictly off-lock (Fail-Closed, checking info.expectedSha256 too).
        candidateTask?.let { cand ->
            val f = File(cand.localPath)
            val requiredSha = info.expectedSha256.trim().lowercase(Locale.ROOT)
                .ifBlank { cand.updateExpectedSha256.trim().lowercase(Locale.ROOT) }
            val infoMatchesCand = info.expectedSha256.isBlank() ||
                cand.updateExpectedSha256.equals(info.expectedSha256, ignoreCase = true)
            if (infoMatchesCand && requiredSha.length == 64 && f.isFile && f.length() >= 100_000L) {
                val actual = runCatching { AppUpdateManager.sha256File(f) }.getOrDefault("")
                if (actual.equals(requiredSha, ignoreCase = true) &&
                    AppUpdateManager.verifyApkPackageAndSignature(appCtx, f, deleteOnMismatch = true).ok
                ) {
                    return cand to true
                }
            }
        }

        // Step 3: Replace stale entry and enqueue fresh download in private updates dir.
        val finalFile = File(dir, cleanName)
        val partFile = File(dir, "$cleanName.part")
        var stalePartPath = ""
        val task = DownloadTask(
            id = UUID.randomUUID().toString(),
            fileName = cleanName,
            remotePath = info.apkRawUrl,
            hostId = "",
            hostName = "",
            mimeType = "application/vnd.android.package-archive",
            localPath = finalFile.absolutePath,
            partPath = partFile.absolutePath,
            totalBytes = if (info.apkSizeBytes > 0) info.apkSizeBytes else -1L,
            status = DownloadTask.STATUS_DOWNLOADING,
            sourceType = DownloadTask.SOURCE_APP_UPDATE,
            updateRawUrl = info.apkRawUrl,
            updateSha256Url = info.sha256RawUrl,
            updateExpectedSha256 = info.expectedSha256,
            updateReleasePageUrl = info.releasePageUrl,
            updateVersionTag = info.versionTag,
            updateAssetReleaseTag = info.effectiveAssetTag(),
            activeTierLabel = "准备下载"
        )
        synchronized(lock) {
            val existing = tasks.find {
                it.sourceType == DownloadTask.SOURCE_APP_UPDATE && it.fileName.equals(cleanName, ignoreCase = true)
            }
            if (existing != null) {
                if (existing.status == DownloadTask.STATUS_DOWNLOADING) {
                    return existing.copy() to false
                }
                stalePartPath = existing.partPath
                tasks.remove(existing)
            }
            tasks.add(0, task)
            saveToPrefsLocked(appCtx)
        }
        if (stalePartPath.isNotBlank()) runCatching { File(stalePartPath).delete() }
        notifyListeners()
        startWorker(appCtx, task.id)
        return task.copy() to false
    }

    fun pause(context: Context, taskId: String) {
        val appCtx = context.applicationContext
        pausedFlags[taskId] = true
        activeRunTokens.remove(taskId)
        activeCalls.remove(taskId)?.cancel()
        synchronized(lock) {
            val t = tasks.find { it.id == taskId } ?: return
            if (t.status == DownloadTask.STATUS_DOWNLOADING) {
                t.status = DownloadTask.STATUS_PAUSED
                t.speedBps = 0L
                t.activeTierLabel = ""
                saveToPrefsLocked(appCtx)
            }
        }
        cancelNotification(appCtx, taskId)
        notifyListeners()
    }

    fun resume(context: Context, taskId: String) {
        val appCtx = context.applicationContext
        init(appCtx)
        pausedFlags.remove(taskId)
        deletedFlags.remove(taskId)
        synchronized(lock) {
            val t = tasks.find { it.id == taskId } ?: return
            if (t.status == DownloadTask.STATUS_DOWNLOADING || t.status == DownloadTask.STATUS_COMPLETED) return
            t.status = DownloadTask.STATUS_DOWNLOADING
            t.errorMsg = ""
            t.speedBps = 0L
            t.activeTierLabel = ""
            saveToPrefsLocked(appCtx)
        }
        notifyListeners()
        startWorker(appCtx, taskId)
    }

    fun delete(context: Context, taskId: String, deleteFile: Boolean = true) {
        val appCtx = context.applicationContext
        deletedFlags[taskId] = true
        pausedFlags[taskId] = true
        activeCalls.remove(taskId)?.cancel()
        var removed: DownloadTask? = null
        synchronized(lock) {
            val idx = tasks.indexOfFirst { it.id == taskId }
            if (idx >= 0) {
                removed = tasks.removeAt(idx)
                saveToPrefsLocked(appCtx)
            }
        }
        cancelNotification(appCtx, taskId)
        if (removed != null) {
            val r = removed!!
            if (r.localPath.isNotBlank()) {
                ApkInspector.invalidateByPath(r.localPath)
            }
            if (r.publicUri.isNotBlank()) {
                ApkInspector.invalidateByPublicUri(r.publicUri)
            }
            if (deleteFile) {
                if (r.partPath.isNotBlank()) runCatching { File(r.partPath).delete() }
                if (r.localPath.isNotBlank()) runCatching { File(r.localPath).delete() }
                if (r.publicUri.isNotBlank()) {
                    runCatching { appCtx.contentResolver.delete(Uri.parse(r.publicUri), null, null) }
                }
            }
        }
        activeRunTokens.remove(taskId)
        taskLocks.remove(taskId)
        notifyListeners()
    }

    fun clearCompleted(context: Context) {
        val appCtx = context.applicationContext
        synchronized(lock) {
            tasks.removeAll { it.status == DownloadTask.STATUS_COMPLETED }
            saveToPrefsLocked(appCtx)
        }
        notifyListeners()
    }

    /**
     * Host-deletion cleanup: cancels any in-flight tasks for [hostId], removes that host's task
     * history records, and deletes internal `.part` breakpoint temp files.
     *
     * RED-LINE: NEVER deletes completed files or user-exported files in public `Download/iFlyTerm/`
     * (`publicUri` and completed `localPath` files are strictly untouched).
     */
    fun clearHostPendingDownloads(context: Context, hostId: String) {
        if (hostId.isBlank()) return
        val appCtx = context.applicationContext
        init(appCtx)
        val removedTasks = mutableListOf<DownloadTask>()
        synchronized(lock) {
            val it = tasks.iterator()
            while (it.hasNext()) {
                val t = it.next()
                if (t.sourceType == DownloadTask.SOURCE_HOST_FILE && t.hostId == hostId) {
                    removedTasks.add(t.copy())
                    it.remove()
                }
            }
            if (removedTasks.isNotEmpty()) {
                saveToPrefsLocked(appCtx)
            }
        }
        if (removedTasks.isEmpty()) return

        for (r in removedTasks) {
            deletedFlags[r.id] = true
            pausedFlags[r.id] = true
            activeRunTokens.remove(r.id)
            activeCalls.remove(r.id)?.cancel()
            cancelNotification(appCtx, r.id)
            if (r.localPath.isNotBlank()) {
                ApkInspector.invalidateByPath(r.localPath)
            }
            if (r.publicUri.isNotBlank()) {
                ApkInspector.invalidateByPublicUri(r.publicUri)
            }
            // Only remove internal .part temporary files; NEVER touch completed localPath or publicUri.
            if (r.partPath.isNotBlank()) {
                val pf = File(r.partPath)
                if (pf.name.endsWith(".part", ignoreCase = true)) {
                    runCatching { if (pf.exists()) pf.delete() }
                }
            }
            if (r.localPath.isNotBlank()) {
                val fallbackPart = File("${r.localPath}.part")
                if (fallbackPart.name.endsWith(".part", ignoreCase = true)) {
                    runCatching { if (fallbackPart.exists()) fallbackPart.delete() }
                }
            }
            taskLocks.remove(r.id)
        }
        notifyListeners()
    }

    internal fun isPublicUriReadable(context: Context, uriStr: String): Boolean {
        val trimmed = uriStr.trim()
        if (trimmed.isEmpty()) return false
        return runCatching {
            val uri = Uri.parse(trimmed)
            context.contentResolver.openFileDescriptor(uri, "r")?.use { pfd ->
                // statSize is -1 for unknown-length streams and >= 0 for regular MediaStore files;
                // reject explicitly 0-byte truncated entries.
                pfd.statSize != 0L
            } ?: false
        }.getOrDefault(false)
    }

    fun resolveOpenUri(context: Context, task: DownloadTask): Uri? {
        if (task.localPath.isNotBlank()) {
            val f = File(task.localPath)
            if (f.isFile && f.length() > 0L) {
                val fpUri = runCatching {
                    FileProvider.getUriForFile(context, "${context.packageName}.fileprovider", f)
                }.getOrNull()
                if (fpUri != null) return fpUri
            }
        }
        // App updates must NEVER fall back to world-writable public MediaStore URIs.
        if (task.sourceType == DownloadTask.SOURCE_APP_UPDATE) {
            return null
        }
        if (task.publicUri.isNotBlank() && isPublicUriReadable(context, task.publicUri)) {
            return runCatching { Uri.parse(task.publicUri) }.getOrNull()
        }
        return null
    }

    fun isLocalFileAvailable(context: Context, task: DownloadTask): Boolean {
        if (task.status != DownloadTask.STATUS_COMPLETED) return false
        if (task.localPath.isNotBlank()) {
            val f = File(task.localPath)
            if (f.isFile && f.length() > 0L) return true
        }
        if (task.sourceType != DownloadTask.SOURCE_APP_UPDATE && task.publicUri.isNotBlank()) {
            if (isPublicUriReadable(context, task.publicUri)) return true
        }
        return false
    }

    private fun normalizeRemoteMatchPath(raw: String): String {
        var s = raw.trim().substringBefore('#')
        if (s.startsWith("file:///", ignoreCase = true)) {
            s = s.removePrefix("file:///")
        } else if (s.startsWith("file://", ignoreCase = true)) {
            s = s.removePrefix("file://")
        }
        s = runCatching { URLDecoder.decode(s, "UTF-8") }.getOrDefault(s)
        s = s.replace('\\', '/')
        if (s.length >= 3 && s[0] == '/' && s[2] == ':') {
            s = s.substring(1)
        }
        return s.lowercase(Locale.ROOT)
    }

    enum class OpenTaskResult {
        OPENED,
        NEED_INSTALL_PERMISSION,
        FILE_MISSING,
        FAILED
    }

    /**
     * Checks whether a completed local download task is stale relative to the remote file referenced
     * by a chat message (same host + same remote path, e.g. rebuilt APK overwriting the same path).
     *
     * Priority:
     * 1. Content/metadata comparison when remote HEAD metadata is available (size / ETag / Last-Modified).
     *    Any mismatch immediately marks the local copy stale.
     * 2. Fallback to timestamp comparison when content metadata is unavailable: if local download
     *    completed BEFORE the chat message was sent, treat the local copy as stale.
     */
    fun isCompletedTaskStale(
        task: DownloadTask,
        remoteMeta: AgyApiClient.RemoteFileMeta?,
        messageCreatedAtMs: Long?
    ): Boolean {
        if (task.status != DownloadTask.STATUS_COMPLETED) return false
        var comparedAnyContent = false
        if (remoteMeta != null && remoteMeta.hasContentIdentity()) {
            if (remoteMeta.bytes >= 0L && task.totalBytes > 0L) {
                comparedAnyContent = true
                if (remoteMeta.bytes != task.totalBytes) return true
            }
            if (remoteMeta.etag.isNotBlank() && task.etag.isNotBlank()) {
                comparedAnyContent = true
                if (remoteMeta.etag != task.etag) return true
            }
            if (remoteMeta.lastModified.isNotBlank() && task.lastModified.isNotBlank()) {
                comparedAnyContent = true
                if (remoteMeta.lastModified != task.lastModified) return true
            }
            if (comparedAnyContent) {
                return false
            }
        }
        val msgMs = messageCreatedAtMs ?: return false
        if (msgMs <= 0L) return false
        val taskDoneMs = if (task.completedAt > 0L) task.completedAt else task.createdAt
        return taskDoneMs in 1L until msgMs
    }

    /**
     * Lock-free, zero-I/O memory lookup safe for RecyclerView onBindViewHolder on the main thread.
     */
    fun peekLatestHostFileTask(hostId: String, remotePath: String): DownloadTask? {
        val normTarget = normalizeRemoteMatchPath(remotePath)
        if (normTarget.isEmpty()) return null
        val snapshot = hostTaskSnapshot
        if (snapshot.isEmpty()) return null
        val matched = snapshot.filter { t ->
            (hostId.isBlank() || t.hostId.isBlank() || t.hostId == hostId) &&
                normalizeRemoteMatchPath(t.remotePath) == normTarget
        }
        matched.firstOrNull { it.status == DownloadTask.STATUS_DOWNLOADING }?.let { return it }
        return matched
            .filter { it.status == DownloadTask.STATUS_COMPLETED && (it.localPath.isNotBlank() || it.publicUri.isNotBlank()) }
            .maxByOrNull { if (it.completedAt > 0L) it.completedAt else it.createdAt }
    }

    /**
     * Finds the most relevant host-file download task for [remotePath] on [hostId] with live local file check
     * (use on explicit user click rather than RecyclerView bind).
     */
    fun findLatestHostFileTask(context: Context, hostId: String, remotePath: String): DownloadTask? {
        init(context)
        val normTarget = normalizeRemoteMatchPath(remotePath)
        if (normTarget.isEmpty()) return null
        val snapshot = synchronized(lock) { tasks.map { it.copy() } }
        val matched = snapshot.filter { t ->
            t.sourceType == DownloadTask.SOURCE_HOST_FILE &&
                (hostId.isBlank() || t.hostId.isBlank() || t.hostId == hostId) &&
                normalizeRemoteMatchPath(t.remotePath) == normTarget
        }
        matched.firstOrNull { it.status == DownloadTask.STATUS_DOWNLOADING }?.let { return it }
        return matched
            .filter { it.status == DownloadTask.STATUS_COMPLETED }
            .sortedByDescending { if (it.completedAt > 0L) it.completedAt else it.createdAt }
            .firstOrNull { isLocalFileAvailable(context, it) }
    }

    /**
     * Launches the system installer (for APK, with unknown-sources permission check) or external viewer
     * for a completed host-file download task.
     */
    fun openDownloadedHostTask(context: Context, task: DownloadTask): OpenTaskResult {
        if (!isLocalFileAvailable(context, task)) return OpenTaskResult.FILE_MISSING
        val uri = resolveOpenUri(context, task) ?: return OpenTaskResult.FILE_MISSING
        val isApk = task.fileName.endsWith(".apk", ignoreCase = true)
        if (isApk && Build.VERSION.SDK_INT >= Build.VERSION_CODES.O &&
            !context.packageManager.canRequestPackageInstalls()
        ) {
            runCatching {
                context.startActivity(
                    Intent(
                        android.provider.Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                        Uri.parse("package:${context.packageName}")
                    ).apply { addFlags(Intent.FLAG_ACTIVITY_NEW_TASK) }
                )
            }
            return OpenTaskResult.NEED_INSTALL_PERMISSION
        }
        val resolvedMime = when {
            isApk -> "application/vnd.android.package-archive"
            task.mimeType.isNotBlank() && task.mimeType != "application/octet-stream" -> task.mimeType
            else -> "*/*"
        }
        val intent = Intent(Intent.ACTION_VIEW).apply {
            setDataAndType(uri, resolvedMime)
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        return runCatching {
            context.startActivity(intent)
            OpenTaskResult.OPENED
        }.getOrElse {
            runCatching {
                val fallback = Intent(Intent.ACTION_VIEW).apply {
                    setDataAndType(uri, "*/*")
                    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
                }
                context.startActivity(Intent.createChooser(fallback, "选择打开方式").apply {
                    addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                })
                OpenTaskResult.OPENED
            }.getOrDefault(OpenTaskResult.FAILED)
        }
    }

    private fun startWorker(appCtx: Context, taskId: String) {
        val runToken = UUID.randomUUID().toString()
        activeRunTokens[taskId] = runToken
        pool.execute {
            val taskLock = taskLocks.computeIfAbsent(taskId) { Any() }
            synchronized(taskLock) {
                runWorkerLocked(appCtx, taskId, runToken)
            }
        }
    }

    private fun syncPausedPartBytes(appCtx: Context, taskId: String, runToken: String, partFile: File) {
        if (deletedFlags[taskId] == true) return
        val curToken = activeRunTokens[taskId]
        if (curToken != null && curToken != runToken) return
        if (!partFile.exists()) return
        val len = partFile.length()
        var updated = false
        synchronized(lock) {
            tasks.find { it.id == taskId }?.let { item ->
                if (item.status == DownloadTask.STATUS_PAUSED && item.downloadedBytes != len) {
                    item.downloadedBytes = len
                    saveToPrefsLocked(appCtx)
                    updated = true
                }
            }
        }
        if (updated) notifyListeners()
    }

    private fun runWorkerLocked(appCtx: Context, taskId: String, runToken: String) {
        if (activeRunTokens[taskId] != runToken || pausedFlags[taskId] == true || deletedFlags[taskId] == true) return
        val snapshot = synchronized(lock) { tasks.find { it.id == taskId }?.copy() } ?: return
        if (snapshot.status != DownloadTask.STATUS_DOWNLOADING) return

        if (snapshot.sourceType == DownloadTask.SOURCE_APP_UPDATE) {
            runAppUpdateWorker(appCtx, taskId, runToken, snapshot)
            return
        }

        val partFile = File(snapshot.partPath.ifBlank { "${snapshot.localPath}.part" })
        partFile.parentFile?.mkdirs()
        var existingBytes = if (partFile.exists()) partFile.length() else 0L
        var retried416 = false
        var autoRetryCount = 0
        var currentCall: Call? = null

        try {
            val app = AgyChatApp.instance
            val expectedHostId = snapshot.hostId.ifBlank { app.getActiveHostId() }
            val encoded = URLEncoder.encode(snapshot.remotePath, "UTF-8")

            while (true) {
                if (activeRunTokens[taskId] != runToken || pausedFlags[taskId] == true || deletedFlags[taskId] == true) {
                    syncPausedPartBytes(appCtx, taskId, runToken, partFile)
                    return
                }
                try {
                    val expectedEpoch = app.currentHostEpoch()
                    if (expectedHostId.isNotBlank() && app.getActiveHostId() != expectedHostId) {
                        throw IOException("该下载属于主机「${snapshot.hostName.ifBlank { expectedHostId.take(8) }}」，请先切换回该主机再继续")
                    }
                    val base = app.resolveBaseUrl().trim().trimEnd('/')
                    if (base.isEmpty()) {
                        throw IOException("尚未连接到电脑（请先等待加密隧道就绪）")
                    }
                    val hostTag = HostTag(expectedHostId, expectedEpoch)
                    existingBytes = if (partFile.exists()) partFile.length() else 0L
                    val latestMeta = synchronized(lock) { tasks.find { it.id == taskId }?.copy() } ?: snapshot

                    val reqBuilder = Request.Builder()
                        .url("$base/api/agy/file?path=$encoded")
                        .tag(HostTag::class.java, hostTag)
                        .header("Accept-Encoding", "identity")
                        .get()
                    if (existingBytes > 0L) {
                        reqBuilder.header("Range", "bytes=$existingBytes-")
                        val ifRange = latestMeta.etag.ifBlank { latestMeta.lastModified }
                        if (ifRange.isNotBlank()) {
                            reqBuilder.header("If-Range", ifRange)
                        }
                    }

                    val call = client.newCall(reqBuilder.build())
                    currentCall = call
                    activeCalls[taskId] = call
                    showProgressNotification(appCtx, latestMeta)

                    var retry416Now = false
                    call.execute().use { resp ->
                        if (resp.code == 416 && existingBytes > 0L && !retried416) {
                            // Remote file changed or shrunk; discard stale .part and restart cleanly from byte 0.
                            retried416 = true
                            retry416Now = true
                            runCatching { partFile.delete() }
                            existingBytes = 0L
                            synchronized(lock) {
                                tasks.find { it.id == taskId }?.let { t ->
                                    t.etag = ""
                                    t.lastModified = ""
                                    t.downloadedBytes = 0L
                                }
                            }
                            return@use
                        }
                        if (!resp.isSuccessful && resp.code != 206) {
                            val errBody = resp.body?.string().orEmpty().take(160)
                            throw HttpStatusException(resp.code, "HTTP ${resp.code}: $errBody")
                        }

                        val body = resp.body ?: throw IOException("空响应体")
                        val isPartial = resp.code == 206
                        val rangeStart = parseRangeStart(resp.header("Content-Range"))
                        val appendMode = isPartial && existingBytes > 0L && rangeStart == existingBytes
                        val startOffset = if (appendMode) existingBytes else 0L
                        val contentLen = body.contentLength()
                        val totalBytes = parseTotalFromRange(resp.header("Content-Range"))
                            ?: if (contentLen > 0) startOffset + contentLen else -1L
                        val mimeType = resp.header("Content-Type")?.substringBefore(';')?.trim()
                            ?.ifBlank { "application/octet-stream" } ?: "application/octet-stream"
                        val respEtag = resp.header("ETag").orEmpty().trim()
                        val respLastMod = resp.header("Last-Modified").orEmpty().trim()
                        val serverName = sanitizeFileName(parseFileName(resp.header("Content-Disposition"), snapshot.fileName))

                        if (existingBytes > 0L) {
                            DiagLogStore.log(
                                "Download",
                                "resume ${snapshot.fileName} offset=$existingBytes http=${resp.code} append=$appendMode range=${resp.header("Content-Range").orEmpty()}"
                            )
                        }

                        synchronized(lock) {
                            tasks.find { it.id == taskId }?.let { t ->
                                t.totalBytes = totalBytes
                                t.downloadedBytes = startOffset
                                t.mimeType = mimeType
                                t.activeTierLabel = ""
                                if (appendMode) {
                                    if (respEtag.isNotBlank()) t.etag = respEtag
                                    if (respLastMod.isNotBlank()) t.lastModified = respLastMod
                                } else {
                                    t.etag = respEtag
                                    t.lastModified = respLastMod
                                }
                                if (t.fileName.isBlank()) t.fileName = serverName
                            }
                        }
                        notifyListeners()

                        var written = startOffset
                        var windowBytes = 0L
                        var windowStart = System.currentTimeMillis()
                        var lastUiEmit = 0L
                        var lastNotifEmit = 0L

                        FileOutputStream(partFile, appendMode).use { out ->
                            body.byteStream().use { input ->
                                val buf = ByteArray(32 * 1024)
                                while (true) {
                                    if (activeRunTokens[taskId] != runToken || pausedFlags[taskId] == true || deletedFlags[taskId] == true) {
                                        out.flush()
                                        syncPausedPartBytes(appCtx, taskId, runToken, partFile)
                                        return
                                    }
                                    val n = input.read(buf)
                                    if (n <= 0) break
                                    out.write(buf, 0, n)
                                    written += n
                                    windowBytes += n

                                    val now = System.currentTimeMillis()
                                    val elapsed = (now - windowStart).coerceAtLeast(1L)
                                    val bps = if (elapsed >= 350L) {
                                        val rate = (windowBytes * 1000L) / elapsed
                                        windowBytes = 0L
                                        windowStart = now
                                        rate
                                    } else -1L

                                    if (now - lastUiEmit >= 200L) {
                                        lastUiEmit = now
                                        var updatedSnap: DownloadTask? = null
                                        synchronized(lock) {
                                            tasks.find { it.id == taskId }?.let { t ->
                                                t.downloadedBytes = written
                                                if (totalBytes > 0) t.totalBytes = totalBytes
                                                if (bps >= 0) t.speedBps = bps
                                                updatedSnap = t.copy()
                                            }
                                        }
                                        notifyListeners()
                                        if (updatedSnap != null && now - lastNotifEmit >= 650L) {
                                            lastNotifEmit = now
                                            showProgressNotification(appCtx, updatedSnap!!)
                                        }
                                    }
                                }
                                out.flush()
                            }
                        }

                        if (activeRunTokens[taskId] != runToken || pausedFlags[taskId] == true || deletedFlags[taskId] == true) {
                            syncPausedPartBytes(appCtx, taskId, runToken, partFile)
                            return
                        }
                        if (totalBytes > 0L && written < totalBytes) {
                            throw IOException("连接提前断开，已保留断点 (${formatBytes(written)} / ${formatBytes(totalBytes)})")
                        }
                        finalizeDownload(appCtx, taskId, partFile, snapshot.fileName, mimeType, written)
                        return
                    }
                    if (retry416Now) continue
                } catch (err: Throwable) {
                    currentCall?.let { activeCalls.remove(taskId, it) }
                    if (activeRunTokens[taskId] != runToken || pausedFlags[taskId] == true || deletedFlags[taskId] == true) {
                        throw err
                    }
                    val nonRetryable = err is io.qzz.ifly.agychat.HostSwitchingException ||
                        (err is HttpStatusException && err.code in 400..499) ||
                        (expectedHostId.isNotBlank() && app.getActiveHostId() != expectedHostId)
                    if (nonRetryable || autoRetryCount >= MAX_AUTO_RETRIES) {
                        throw err
                    }
                    autoRetryCount++
                    val savedBytes = if (partFile.exists()) partFile.length() else 0L
                    var retrySnap: DownloadTask? = null
                    synchronized(lock) {
                        tasks.find { it.id == taskId }?.let { t ->
                            t.downloadedBytes = savedBytes
                            t.speedBps = 0L
                            t.activeTierLabel = "网络波动，正在断点续传 ($autoRetryCount/$MAX_AUTO_RETRIES)"
                            retrySnap = t.copy()
                        }
                    }
                    notifyListeners()
                    retrySnap?.let { showProgressNotification(appCtx, it) }
                    DiagLogStore.log("Download", "transient error (${err.message}), auto-resuming $autoRetryCount/$MAX_AUTO_RETRIES from ${savedBytes}B")
                    app.pokeNetworkAsync()
                    val backoffMs = when (autoRetryCount) {
                        1 -> 1500L
                        2 -> 2500L
                        else -> 4000L
                    }
                    if (!sleepInterruptibly(taskId, runToken, backoffMs)) {
                        syncPausedPartBytes(appCtx, taskId, runToken, partFile)
                        return
                    }
                }
            }
        } catch (t: Throwable) {
            currentCall?.let { activeCalls.remove(taskId, it) }
            if (deletedFlags[taskId] == true) {
                deletedFlags.remove(taskId)
                pausedFlags.remove(taskId)
                return
            }
            if (pausedFlags[taskId] == true) {
                syncPausedPartBytes(appCtx, taskId, runToken, partFile)
                cancelNotification(appCtx, taskId)
                return
            }
            if (activeRunTokens[taskId] != runToken) return
            val errMsg = t.message ?: "下载失败"
            var failedSnap: DownloadTask? = null
            synchronized(lock) {
                tasks.find { it.id == taskId }?.let { item ->
                    item.status = DownloadTask.STATUS_FAILED
                    item.errorMsg = errMsg
                    item.speedBps = 0L
                    item.activeTierLabel = ""
                    if (partFile.exists()) item.downloadedBytes = partFile.length()
                    saveToPrefsLocked(appCtx)
                    failedSnap = item.copy()
                }
            }
            cancelNotification(appCtx, taskId)
            failedSnap?.let {
                showFailedNotification(appCtx, it)
                showInAppDownloadTip(it, success = false)
                SoundEffectManager.onDownloadEvent(appCtx, it.hostId, it.id, success = false)
            }
            notifyListeners()
        } finally {
            currentCall?.let { activeCalls.remove(taskId, it) }
            activeRunTokens.remove(taskId, runToken)
        }
    }

    private fun hasValidApkZipHeader(file: File): Boolean {
        if (!file.isFile || file.length() < 4L) return false
        return runCatching {
            FileInputStream(file).use { fis ->
                val hdr = ByteArray(4)
                fis.read(hdr) == 4 &&
                    hdr[0] == 0x50.toByte() &&
                    hdr[1] == 0x4B.toByte() &&
                    hdr[2] == 0x03.toByte() &&
                    hdr[3] == 0x04.toByte()
            }
        }.getOrDefault(false)
    }

    private fun isRejectedUpdateContentType(contentType: String?): Boolean {
        val ct = contentType?.substringBefore(';')?.trim()?.lowercase(Locale.ROOT).orEmpty()
        if (ct.isEmpty()) return false
        return ct.startsWith("text/") ||
            ct == "application/json" ||
            ct == "application/xml" ||
            ct == "application/xhtml+xml"
    }

    private fun runAppUpdateWorker(
        appCtx: Context,
        taskId: String,
        runToken: String,
        initialSnap: DownloadTask
    ) {
        val partFile = File(initialSnap.partPath.ifBlank { "${initialSnap.localPath}.part" })
        partFile.parentFile?.mkdirs()
        var currentCall: Call? = null
        try {
            if (!AppUpdateManager.isSafeApkName(initialSnap.fileName) ||
                !initialSnap.updateRawUrl.startsWith(AppUpdateManager.ALLOWED_DOWNLOAD_PREFIX)
            ) {
                throw IOException("更新包元信息校验失败，已中止下载")
            }

            // 1. Obtain authoritative SHA-256 strictly from trusted tiers (primary CF proxy / direct GitHub).
            var expectedSha = initialSnap.updateExpectedSha256.trim().lowercase(Locale.ROOT)
            if (expectedSha.length != 64) {
                synchronized(lock) {
                    tasks.find { it.id == taskId }?.activeTierLabel = "正在获取更新信息"
                }
                notifyListeners()
                val metaInfo = ReleaseUpdateInfo(
                    versionTag = initialSnap.updateVersionTag,
                    releaseNotes = "",
                    apkName = initialSnap.fileName,
                    apkRawUrl = initialSnap.updateRawUrl,
                    apkSizeBytes = initialSnap.totalBytes.coerceAtLeast(0L),
                    sha256RawUrl = initialSnap.updateSha256Url,
                    expectedSha256 = "",
                    releasePageUrl = initialSnap.updateReleasePageUrl,
                    checkedVia = "",
                    assetReleaseTag = initialSnap.updateAssetReleaseTag
                )
                expectedSha = AppUpdateManager.fetchExpectedSha256(appCtx, metaInfo)
                if (expectedSha.length != 64) {
                    throw IOException("无法获取权威 SHA-256 校验值，已拒绝不安全下载")
                }
                synchronized(lock) {
                    tasks.find { it.id == taskId }?.let { t ->
                        t.updateExpectedSha256 = expectedSha
                        saveToPrefsLocked(appCtx)
                    }
                }
            }

            if (activeRunTokens[taskId] != runToken || pausedFlags[taskId] == true || deletedFlags[taskId] == true) {
                return
            }

            // Reuse already verified final APK if present on disk (SHA-256 + package & cert match).
            val existingFinal = File(initialSnap.localPath)
            if (existingFinal.isFile && existingFinal.length() >= 100_000L) {
                val existingSha = runCatching { AppUpdateManager.sha256File(existingFinal) }.getOrDefault("")
                if (existingSha.equals(expectedSha, ignoreCase = true) &&
                    AppUpdateManager.verifyApkPackageAndSignature(appCtx, existingFinal, deleteOnMismatch = true).ok
                ) {
                    DiagLogStore.log("Update", "Reusing verified APK in download manager: ${initialSnap.fileName}")
                    var doneSnap: DownloadTask? = null
                    synchronized(lock) {
                        tasks.find { it.id == taskId }?.let { item ->
                            item.status = DownloadTask.STATUS_COMPLETED
                            item.downloadedBytes = existingFinal.length()
                            item.totalBytes = existingFinal.length()
                            item.speedBps = 0L
                            item.errorMsg = ""
                            item.activeTierLabel = ""
                            item.completedAt = System.currentTimeMillis()
                            saveToPrefsLocked(appCtx)
                            doneSnap = item.copy()
                        }
                    }
                    cancelNotification(appCtx, taskId)
                    doneSnap?.let {
                        showCompletedNotification(appCtx, it)
                        showInAppDownloadTip(it, success = true)
                        SoundEffectManager.onDownloadEvent(appCtx, it.hostId, it.id, success = true)
                    }
                    notifyListeners()
                    return
                }
            }

            val tiers = AppUpdateManager.buildProxyTiers(appCtx)
            val ua = "iFlyTerm-Android/${io.qzz.ifly.agychat.BuildConfig.VERSION_NAME}"
            var lastErr: Throwable? = null

            for (tier in tiers) {
                if (activeRunTokens[taskId] != runToken || pausedFlags[taskId] == true || deletedFlags[taskId] == true) {
                    return
                }
                DiagLogStore.log("Update", "Downloading ${initialSnap.fileName} via ${tier.label}")
                synchronized(lock) {
                    tasks.find { it.id == taskId }?.let { t ->
                        t.activeTierLabel = ""
                        t.speedBps = 0L
                    }
                }
                notifyListeners()
                val progressSnap = synchronized(lock) { tasks.find { it.id == taskId }?.copy() }
                if (progressSnap != null) showProgressNotification(appCtx, progressSnap)

                try {
                    var existingBytes = if (partFile.exists()) partFile.length() else 0L
                    if (existingBytes > 0L && !hasValidApkZipHeader(partFile)) {
                        runCatching { partFile.delete() }
                        existingBytes = 0L
                    }
                    var retriedRange = false
                    while (true) {
                        if (activeRunTokens[taskId] != runToken || pausedFlags[taskId] == true || deletedFlags[taskId] == true) {
                            syncPausedPartBytes(appCtx, taskId, runToken, partFile)
                            return
                        }
                        val reqBuilder = Request.Builder()
                            .url(AppUpdateManager.buildTierUrl(tier.prefix, initialSnap.updateRawUrl))
                            .header("User-Agent", ua)
                            .header("Accept-Encoding", "identity")
                        if (existingBytes > 0L) {
                            reqBuilder.header("Range", "bytes=$existingBytes-")
                        }
                        val call = updateClient.newCall(reqBuilder.build())
                        currentCall = call
                        activeCalls[taskId] = call

                        var retryFromZero = false
                        var usedAppend = false
                        var written = 0L
                        var expectedTotal = -1L
                        call.execute().use { resp ->
                            if (!resp.request.url.isHttps) {
                                throw IOException("拒绝降级重定向到非 HTTPS 下载地址")
                            }
                            if (resp.code == 416 && existingBytes > 0L && !retriedRange) {
                                retriedRange = true
                                runCatching { partFile.delete() }
                                existingBytes = 0L
                                retryFromZero = true
                                return@use
                            }
                            if (!resp.isSuccessful && resp.code != 206) {
                                throw IOException("HTTP ${resp.code}")
                            }
                            val respCt = resp.header("Content-Type")
                            if (isRejectedUpdateContentType(respCt)) {
                                throw IOException("代理返回非二进制页面 (${respCt.orEmpty()})")
                            }
                            val body = resp.body ?: throw IOException("空响应体")
                            val isPartial = resp.code == 206
                            val rangeStart = parseRangeStart(resp.header("Content-Range"))
                            val parsedRangeTotal = parseTotalFromRange(resp.header("Content-Range"))
                            val contentLen = body.contentLength()
                            if (isPartial) {
                                if (initialSnap.totalBytes > 0L && parsedRangeTotal != null && parsedRangeTotal != initialSnap.totalBytes) {
                                    throw IOException("代理返回异常分片总大小 ($parsedRangeTotal)")
                                }
                            } else {
                                if (contentLen in 1 until 100_000L) {
                                    throw IOException("代理返回体积过小 (${contentLen}B)")
                                }
                                if (initialSnap.totalBytes > 0L && contentLen > 0L && contentLen != initialSnap.totalBytes) {
                                    throw IOException("代理返回大小与预期不符 ($contentLen)")
                                }
                            }
                            val appendMode = isPartial && existingBytes > 0L && rangeStart == existingBytes
                            usedAppend = appendMode
                            val startOffset = if (appendMode) existingBytes else 0L
                            val totalBytes = parsedRangeTotal
                                ?: if (contentLen > 0) startOffset + contentLen else initialSnap.totalBytes
                            expectedTotal = totalBytes

                            body.byteStream().use { input ->
                                // When starting from byte 0, verify the 4-byte ZIP/APK magic header BEFORE
                                // opening FileOutputStream(partFile, false) so a chunked HTML 200 error page
                                // can never overwrite or corrupt a valid existing .part breakpoint.
                                var leadBuf: ByteArray? = null
                                var leadCount = 0
                                if (!appendMode) {
                                    val hdr = ByteArray(4)
                                    while (leadCount < 4) {
                                        if (activeRunTokens[taskId] != runToken || pausedFlags[taskId] == true || deletedFlags[taskId] == true) {
                                            syncPausedPartBytes(appCtx, taskId, runToken, partFile)
                                            return
                                        }
                                        val r = input.read(hdr, leadCount, 4 - leadCount)
                                        if (r <= 0) break
                                        leadCount += r
                                    }
                                    if (leadCount < 4 ||
                                        hdr[0] != 0x50.toByte() ||
                                        hdr[1] != 0x4B.toByte() ||
                                        hdr[2] != 0x03.toByte() ||
                                        hdr[3] != 0x04.toByte()
                                    ) {
                                        throw IOException("通道返回内容非有效 APK 文件")
                                    }
                                    leadBuf = hdr
                                }

                                synchronized(lock) {
                                    tasks.find { it.id == taskId }?.let { t ->
                                        t.downloadedBytes = startOffset
                                        if (totalBytes > 0) t.totalBytes = totalBytes
                                    }
                                }

                                written = startOffset
                                var windowBytes = 0L
                                var windowStart = System.currentTimeMillis()
                                var lastUiEmit = 0L
                                var lastNotifEmit = 0L

                                FileOutputStream(partFile, appendMode).use { out ->
                                    if (leadBuf != null && leadCount > 0) {
                                        out.write(leadBuf, 0, leadCount)
                                        written += leadCount
                                        windowBytes += leadCount
                                    }
                                    val buf = ByteArray(32 * 1024)
                                    while (true) {
                                        if (activeRunTokens[taskId] != runToken || pausedFlags[taskId] == true || deletedFlags[taskId] == true) {
                                            out.flush()
                                            syncPausedPartBytes(appCtx, taskId, runToken, partFile)
                                            return
                                        }
                                        val n = input.read(buf)
                                        if (n <= 0) break
                                        out.write(buf, 0, n)
                                        written += n
                                        windowBytes += n

                                        val now = System.currentTimeMillis()
                                        val elapsed = (now - windowStart).coerceAtLeast(1L)
                                        val bps = if (elapsed >= 350L) {
                                            val rate = (windowBytes * 1000L) / elapsed
                                            windowBytes = 0L
                                            windowStart = now
                                            rate
                                        } else -1L

                                        if (now - lastUiEmit >= 200L) {
                                            lastUiEmit = now
                                            var updatedSnap: DownloadTask? = null
                                            synchronized(lock) {
                                                tasks.find { it.id == taskId }?.let { t ->
                                                    t.downloadedBytes = written
                                                    if (totalBytes > 0) t.totalBytes = totalBytes
                                                    if (bps >= 0) t.speedBps = bps
                                                    updatedSnap = t.copy()
                                                }
                                            }
                                            notifyListeners()
                                            if (updatedSnap != null && now - lastNotifEmit >= 650L) {
                                                lastNotifEmit = now
                                                showProgressNotification(appCtx, updatedSnap!!)
                                            }
                                        }
                                    }
                                    out.flush()
                                }
                            }
                        }
                        if (retryFromZero) continue

                        if (activeRunTokens[taskId] != runToken || pausedFlags[taskId] == true || deletedFlags[taskId] == true) {
                            syncPausedPartBytes(appCtx, taskId, runToken, partFile)
                            return
                        }
                        if (expectedTotal > 0L && written < expectedTotal) {
                            throw IOException("连接提前断开，已保留断点 (${formatBytes(written)} / ${formatBytes(expectedTotal)})")
                        }
                        if (written < 100_000L) {
                            runCatching { partFile.delete() }
                            throw IOException("安装包体积异常 (${written}B)")
                        }
                        synchronized(lock) {
                            tasks.find { it.id == taskId }?.activeTierLabel = "正在校验安装包"
                        }
                        notifyListeners()
                        val actualSha = AppUpdateManager.sha256File(partFile)
                        if (!actualSha.equals(expectedSha, ignoreCase = true)) {
                            runCatching { partFile.delete() }
                            if (usedAppend && !retriedRange) {
                                // Existing .part may have been corrupted by an earlier tier; self-heal on this
                                // healthy tier from byte 0 before giving up on it.
                                retriedRange = true
                                existingBytes = 0L
                                DiagLogStore.log("Update", "SHA mismatch after resume on ${tier.label}; retrying from byte 0")
                                synchronized(lock) {
                                    tasks.find { it.id == taskId }?.let { t ->
                                        t.activeTierLabel = ""
                                        t.speedBps = 0L
                                        t.downloadedBytes = 0L
                                    }
                                }
                                notifyListeners()
                                continue
                            }
                            DiagLogStore.log("Update", "SHA-256 mismatch on ${tier.label}; switching tier")
                            throw IOException("安装包校验未通过")
                        }
                        val sigVerify = AppUpdateManager.verifyApkPackageAndSignature(appCtx, partFile, deleteOnMismatch = true)
                        if (!sigVerify.ok) {
                            DiagLogStore.log("UpdateSecurity", "APK signature/package check failed on ${tier.label}: ${sigVerify.error}")
                            throw IOException(sigVerify.error.ifBlank { "安装包签名校验失败，已拦截安装" })
                        }
                        DiagLogStore.log(
                            "Update",
                            "Verified ${initialSnap.fileName} via ${tier.label} (${written}B, sha=${actualSha.take(12)}, cert=OK)"
                        )
                        synchronized(lock) {
                            tasks.find { it.id == taskId }?.activeTierLabel = ""
                        }
                        finalizeDownload(
                            appCtx,
                            taskId,
                            partFile,
                            initialSnap.fileName,
                            "application/vnd.android.package-archive",
                            written
                        )
                        return
                    }
                } catch (t: Throwable) {
                    currentCall?.let { activeCalls.remove(taskId, it) }
                    if (activeRunTokens[taskId] != runToken || pausedFlags[taskId] == true || deletedFlags[taskId] == true) {
                        throw t
                    }
                    // Keep partial .part across proxy fallback & manual retries since all mirrors serve the
                    // exact same immutable SHA-256 verified APK; corrupted/mismatched files are deleted on 416 or SHA mismatch.
                    lastErr = t
                    DiagLogStore.log("Update", "Tier ${tier.label} failed: ${t.message}")
                }
            }
            throw lastErr ?: IOException("所有更新下载通道均失败")
        } catch (t: Throwable) {
            currentCall?.let { activeCalls.remove(taskId, it) }
            if (deletedFlags[taskId] == true) {
                deletedFlags.remove(taskId)
                pausedFlags.remove(taskId)
                return
            }
            if (pausedFlags[taskId] == true) {
                syncPausedPartBytes(appCtx, taskId, runToken, partFile)
                cancelNotification(appCtx, taskId)
                return
            }
            if (activeRunTokens[taskId] != runToken) return
            val errMsg = t.message ?: "更新下载失败"
            var failedSnap: DownloadTask? = null
            synchronized(lock) {
                tasks.find { it.id == taskId }?.let { item ->
                    item.status = DownloadTask.STATUS_FAILED
                    item.errorMsg = errMsg
                    item.speedBps = 0L
                    item.activeTierLabel = ""
                    if (partFile.exists()) item.downloadedBytes = partFile.length()
                    saveToPrefsLocked(appCtx)
                    failedSnap = item.copy()
                }
            }
            cancelNotification(appCtx, taskId)
            failedSnap?.let {
                showFailedNotification(appCtx, it)
                showInAppDownloadTip(it, success = false)
                SoundEffectManager.onDownloadEvent(appCtx, it.hostId, it.id, success = false)
            }
            notifyListeners()
        } finally {
            currentCall?.let { activeCalls.remove(taskId, it) }
            activeRunTokens.remove(taskId, runToken)
        }
    }

    private fun finalizeDownload(
        appCtx: Context,
        taskId: String,
        partFile: File,
        fileName: String,
        mimeType: String,
        totalWritten: Long
    ) {
        val taskSnap = synchronized(lock) { tasks.find { it.id == taskId }?.copy() } ?: return
        val finalFile = File(taskSnap.localPath)
        if (finalFile.exists()) finalFile.delete()
        if (!partFile.renameTo(finalFile)) {
            partFile.copyTo(finalFile, overwrite = true)
            partFile.delete()
        }
        ApkInspector.invalidateByPath(finalFile.absolutePath)

        // Export host-downloaded files into public Download/iFlyTerm/ via MediaStore on Android 10+.
        // Keep app self-update APKs strictly inside app-private cacheDir/updates to prevent TOCTOU tampering.
        var publicUriStr = ""
        if (taskSnap.sourceType != DownloadTask.SOURCE_APP_UPDATE && Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            runCatching {
                val values = ContentValues().apply {
                    put(MediaStore.Downloads.DISPLAY_NAME, finalFile.name)
                    put(MediaStore.Downloads.MIME_TYPE, mimeType)
                    put(MediaStore.Downloads.RELATIVE_PATH, Environment.DIRECTORY_DOWNLOADS + "/iFlyTerm")
                    put(MediaStore.Downloads.IS_PENDING, 1)
                }
                val uri = appCtx.contentResolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values)
                if (uri != null) {
                    appCtx.contentResolver.openOutputStream(uri)?.use { out ->
                        FileInputStream(finalFile).use { input ->
                            input.copyTo(out, 32 * 1024)
                        }
                    }
                    appCtx.contentResolver.update(
                        uri,
                        ContentValues().apply { put(MediaStore.Downloads.IS_PENDING, 0) },
                        null,
                        null
                    )
                    publicUriStr = uri.toString()
                    ApkInspector.invalidateByPublicUri(publicUriStr)
                }
            }
        }

        var doneSnap: DownloadTask? = null
        synchronized(lock) {
            tasks.find { it.id == taskId }?.let { item ->
                item.status = DownloadTask.STATUS_COMPLETED
                item.downloadedBytes = totalWritten
                item.totalBytes = totalWritten
                item.speedBps = 0L
                item.errorMsg = ""
                item.publicUri = publicUriStr
                item.completedAt = System.currentTimeMillis()
                saveToPrefsLocked(appCtx)
                doneSnap = item.copy()
            }
        }
        cancelNotification(appCtx, taskId)
        doneSnap?.let { done ->
            if (done.sourceType == DownloadTask.SOURCE_HOST_FILE &&
                done.hostId.isNotBlank() &&
                done.remotePath.isNotBlank()
            ) {
                val meta = AgyApiClient.RemoteFileMeta(
                    bytes = done.totalBytes,
                    etag = done.etag,
                    lastModified = done.lastModified
                )
                if (meta.hasContentIdentity()) {
                    AgyChatApp.instance.api.updateCachedFileMeta(done.hostId, done.remotePath, meta)
                } else {
                    AgyChatApp.instance.api.invalidateCachedFileMeta(done.hostId, done.remotePath)
                }
            }
            showCompletedNotification(appCtx, done)
            showInAppDownloadTip(done, success = true)
            SoundEffectManager.onDownloadEvent(appCtx, done.hostId, done.id, success = true)
        }
        notifyListeners()
    }

    private fun sleepInterruptibly(taskId: String, runToken: String, durationMs: Long): Boolean {
        val deadline = System.currentTimeMillis() + durationMs
        while (System.currentTimeMillis() < deadline) {
            if (activeRunTokens[taskId] != runToken || pausedFlags[taskId] == true || deletedFlags[taskId] == true) {
                return false
            }
            val step = (deadline - System.currentTimeMillis()).coerceIn(50L, 200L)
            try {
                Thread.sleep(step)
            } catch (_: InterruptedException) {
                return false
            }
        }
        return activeRunTokens[taskId] == runToken && pausedFlags[taskId] != true && deletedFlags[taskId] != true
    }

    private fun showInAppDownloadTip(task: DownloadTask, success: Boolean) {
        mainHandler.post {
            val act = AgyChatApp.instance.getCurrentResumedActivity() ?: return@post
            val anchor = act.findViewById<View>(android.R.id.content) ?: return@post
            val isApk = task.fileName.endsWith(".apk", ignoreCase = true)
            val hasPart = task.downloadedBytes > 0L
            val hostMismatch = task.sourceType == DownloadTask.SOURCE_HOST_FILE &&
                task.hostId.isNotBlank() &&
                task.hostId != AgyChatApp.instance.getActiveHostId()
            val msg = if (success) {
                "下载完成：${task.fileName} (${formatBytes(task.totalBytes)})"
            } else {
                val kept = if (hasPart) "（已保留 ${formatBytes(task.downloadedBytes)}）" else ""
                "下载中断：${task.fileName}$kept"
            }
            val openManager: () -> Unit = {
                if (!act.isFinishing && !act.isDestroyed) {
                    act.startActivity(
                        Intent(act, DownloadManagerActivity::class.java).apply {
                            putExtra(DownloadManagerActivity.EXTRA_HIGHLIGHT_TASK_ID, task.id)
                            flags = Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP
                        }
                    )
                }
            }
            runCatching {
                val sb = Snackbar.make(anchor, msg, Snackbar.LENGTH_LONG)
                sb.setBackgroundTint(ContextCompat.getColor(act, R.color.bg_card))
                sb.setTextColor(ContextCompat.getColor(act, R.color.text_primary))
                if (Build.VERSION.SDK_INT < Build.VERSION_CODES.R) {
                    val navBottom = ViewCompat.getRootWindowInsets(anchor)
                        ?.getInsets(WindowInsetsCompat.Type.navigationBars())?.bottom ?: 0
                    if (navBottom > 0) {
                        (sb.view.layoutParams as? ViewGroup.MarginLayoutParams)?.let { lp ->
                            lp.bottomMargin += navBottom
                            sb.view.layoutParams = lp
                        }
                    }
                }
                if (success) {
                    if (act !is DownloadManagerActivity) {
                        sb.setAction(if (isApk) "去安装" else "去查看") { openManager() }
                        sb.setActionTextColor(ContextCompat.getColor(act, R.color.accent_blue))
                    }
                } else if (hostMismatch) {
                    if (act !is DownloadManagerActivity) {
                        sb.setAction("去查看") { openManager() }
                        sb.setActionTextColor(ContextCompat.getColor(act, R.color.status_amber))
                    }
                } else {
                    sb.setAction(if (hasPart) "继续续传" else "重试") {
                        val stillSameHost = task.sourceType != DownloadTask.SOURCE_HOST_FILE ||
                            task.hostId.isBlank() ||
                            task.hostId == AgyChatApp.instance.getActiveHostId()
                        if (stillSameHost) {
                            resume(act.applicationContext, task.id)
                        } else if (act !is DownloadManagerActivity) {
                            openManager()
                        }
                    }
                    sb.setActionTextColor(ContextCompat.getColor(act, R.color.status_amber))
                }
                sb.show()
            }
        }
    }

    private fun downloadWorkDir(ctx: Context): File {
        val base = ctx.getExternalFilesDir(Environment.DIRECTORY_DOWNLOADS) ?: ctx.filesDir
        return File(base, "iFlyTerm").apply { mkdirs() }
    }

    private fun updatesWorkDir(ctx: Context): File =
        File(ctx.cacheDir, "updates").apply { mkdirs() }

    /** Strips directory traversal components and OS-illegal filename characters. */
    fun sanitizeFileName(raw: String): String {
        var name = raw.trim().substringAfterLast('/').substringAfterLast('\\')
        name = name.replace(Regex("[\\x00-\\x1F\\x7F/:*?\"<>|\\\\]"), "_")
        name = name.trim().trimStart('.')
        if (name.isBlank() || name == "." || name == "..") {
            return "download.bin"
        }
        return name.take(180)
    }

    private fun uniqueFile(dir: File, rawName: String): File {
        val name = sanitizeFileName(rawName)
        val dirCanon = dir.canonicalFile
        fun safeChild(n: String): File {
            val f = File(dir, n)
            if (f.canonicalFile.parentFile != dirCanon) {
                return File(dir, "${System.currentTimeMillis()}_download.bin")
            }
            return f
        }
        var candidate = safeChild(name)
        if (!candidate.exists() && !File(dir, "${candidate.name}.part").exists()) return candidate
        val dot = name.lastIndexOf('.')
        val stem = if (dot > 0) name.substring(0, dot) else name
        val ext = if (dot > 0) name.substring(dot) else ""
        for (i in 1..99) {
            candidate = safeChild("$stem ($i)$ext")
            if (!candidate.exists() && !File(dir, "${candidate.name}.part").exists()) {
                return candidate
            }
        }
        return safeChild("${System.currentTimeMillis()}_$name")
    }

    private fun parseTotalFromRange(contentRange: String?): Long? {
        if (contentRange.isNullOrBlank()) return null
        val slash = contentRange.lastIndexOf('/')
        if (slash < 0) return null
        return contentRange.substring(slash + 1).trim().toLongOrNull()
    }

    private fun parseRangeStart(contentRange: String?): Long? {
        if (contentRange.isNullOrBlank()) return null
        val match = Regex("""bytes\s+(\d+)-""", RegexOption.IGNORE_CASE).find(contentRange) ?: return null
        return match.groupValues[1].toLongOrNull()
    }

    private fun parseFileName(disposition: String?, fallback: String): String {
        if (!disposition.isNullOrBlank()) {
            val utf8Match = Regex("filename\\*=UTF-8''([^;]+)", RegexOption.IGNORE_CASE).find(disposition)
            if (utf8Match != null) {
                val decoded = runCatching { URLDecoder.decode(utf8Match.groupValues[1], "UTF-8") }.getOrNull()
                if (!decoded.isNullOrBlank()) return sanitizeFileName(decoded)
            }
        }
        return sanitizeFileName(fallback)
    }

    private fun ensureNotificationChannels(ctx: Context) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return
        val nm = ctx.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
        val progressCh = NotificationChannel(
            CHANNEL_PROGRESS,
            "后台下载进度",
            NotificationManager.IMPORTANCE_LOW
        ).apply {
            description = "显示文件后台下载实时进度"
        }
        val doneCh = NotificationChannel(
            CHANNEL_DONE,
            "下载完成通知",
            NotificationManager.IMPORTANCE_DEFAULT
        ).apply {
            description = "文件下载完成或失败提醒"
        }
        nm.createNotificationChannel(progressCh)
        nm.createNotificationChannel(doneCh)
    }

    private fun notifId(taskId: String): Int = 30000 + (taskId.hashCode() and 0x7FFF)

    private fun openManagerPendingIntent(ctx: Context, taskId: String): PendingIntent {
        val intent = Intent(ctx, DownloadManagerActivity::class.java).apply {
            putExtra(DownloadManagerActivity.EXTRA_HIGHLIGHT_TASK_ID, taskId)
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
        }
        val flags = PendingIntent.FLAG_UPDATE_CURRENT or
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) PendingIntent.FLAG_IMMUTABLE else 0
        return PendingIntent.getActivity(ctx, notifId(taskId), intent, flags)
    }

    private fun showProgressNotification(ctx: Context, task: DownloadTask) {
        runCatching {
            val nm = ctx.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
            val pct = if (task.totalBytes > 0) ((task.downloadedBytes * 100L) / task.totalBytes).toInt().coerceIn(0, 100) else 0
            val text = buildString {
                if (task.totalBytes > 0) {
                    append("$pct% · ${formatBytes(task.downloadedBytes)} / ${formatBytes(task.totalBytes)}")
                } else {
                    append("已下载 ${formatBytes(task.downloadedBytes)}")
                }
                if (task.speedBps > 0) {
                    append(" · ${formatBytes(task.speedBps)}/s")
                }
            }
            val builder = NotificationCompat.Builder(ctx, CHANNEL_PROGRESS)
                .setSmallIcon(R.drawable.ic_downloads_toolbar)
                .setContentTitle("正在下载 ${task.fileName}")
                .setContentText(text)
                .setOngoing(true)
                .setOnlyAlertOnce(true)
                .setContentIntent(openManagerPendingIntent(ctx, task.id))
            if (task.totalBytes > 0) {
                builder.setProgress(100, pct, false)
            } else {
                builder.setProgress(0, 0, true)
            }
            nm.notify(notifId(task.id), builder.build())
        }
    }

    private fun showCompletedNotification(ctx: Context, task: DownloadTask) {
        runCatching {
            val nm = ctx.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
            val actionHint = if (task.fileName.endsWith(".apk", ignoreCase = true)) {
                "点击进入下载管理安装 (${formatBytes(task.totalBytes)})"
            } else {
                "点击进入下载管理预览或打开 (${formatBytes(task.totalBytes)})"
            }
            val n = NotificationCompat.Builder(ctx, CHANNEL_DONE)
                .setSmallIcon(R.drawable.ic_downloads_toolbar)
                .setContentTitle("下载完成：${task.fileName}")
                .setContentText(actionHint)
                .setAutoCancel(true)
                .setContentIntent(openManagerPendingIntent(ctx, task.id))
                .build()
            nm.notify(notifId(task.id) + 100000, n)
        }
    }

    private fun showFailedNotification(ctx: Context, task: DownloadTask) {
        runCatching {
            val nm = ctx.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
            val n = NotificationCompat.Builder(ctx, CHANNEL_DONE)
                .setSmallIcon(R.drawable.ic_downloads_toolbar)
                .setContentTitle("下载失败：${task.fileName}")
                .setContentText(task.errorMsg.ifBlank { "点击进入下载管理重试" })
                .setAutoCancel(true)
                .setContentIntent(openManagerPendingIntent(ctx, task.id))
                .build()
            nm.notify(notifId(task.id) + 100000, n)
        }
    }

    private fun cancelNotification(ctx: Context, taskId: String) {
        runCatching {
            val nm = ctx.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
            nm.cancel(notifId(taskId))
        }
    }

    private fun prefs(ctx: Context): SharedPreferences =
        ctx.getSharedPreferences(PREF_NAME, Context.MODE_PRIVATE)

    private fun loadFromPrefs(ctx: Context) {
        val raw = prefs(ctx).getString(KEY_TASKS, null) ?: return
        runCatching {
            val arr = JSONArray(raw)
            tasks.clear()
            for (i in 0 until arr.length()) {
                val o = arr.getJSONObject(i)
                tasks.add(
                    DownloadTask(
                        id = o.optString("id", UUID.randomUUID().toString()),
                        fileName = o.optString("fileName", "download.bin"),
                        remotePath = o.optString("remotePath", ""),
                        hostId = o.optString("hostId", ""),
                        hostName = o.optString("hostName", ""),
                        mimeType = o.optString("mimeType", "application/octet-stream"),
                        localPath = o.optString("localPath", ""),
                        partPath = o.optString("partPath", ""),
                        publicUri = o.optString("publicUri", ""),
                        etag = o.optString("etag", ""),
                        lastModified = o.optString("lastModified", ""),
                        downloadedBytes = o.optLong("downloadedBytes", 0L),
                        totalBytes = o.optLong("totalBytes", -1L),
                        status = o.optString("status", DownloadTask.STATUS_PAUSED),
                        errorMsg = o.optString("errorMsg", ""),
                        createdAt = o.optLong("createdAt", System.currentTimeMillis()),
                        completedAt = o.optLong("completedAt", 0L),
                        sourceType = o.optString("sourceType", DownloadTask.SOURCE_HOST_FILE),
                        updateRawUrl = o.optString("updateRawUrl", ""),
                        updateSha256Url = o.optString("updateSha256Url", ""),
                        updateExpectedSha256 = o.optString("updateExpectedSha256", ""),
                        updateReleasePageUrl = o.optString("updateReleasePageUrl", ""),
                        updateVersionTag = o.optString("updateVersionTag", ""),
                        updateAssetReleaseTag = o.optString("updateAssetReleaseTag", "")
                    )
                )
            }
        }
    }

    private fun saveToPrefsLocked(ctx: Context) {
        val arr = JSONArray()
        for (t in tasks.take(80)) {
            arr.put(
                JSONObject().apply {
                    put("id", t.id)
                    put("fileName", t.fileName)
                    put("remotePath", t.remotePath)
                    put("hostId", t.hostId)
                    put("hostName", t.hostName)
                    put("mimeType", t.mimeType)
                    put("localPath", t.localPath)
                    put("partPath", t.partPath)
                    put("publicUri", t.publicUri)
                    put("etag", t.etag)
                    put("lastModified", t.lastModified)
                    put("downloadedBytes", t.downloadedBytes)
                    put("totalBytes", t.totalBytes)
                    put("status", t.status)
                    put("errorMsg", t.errorMsg)
                    put("createdAt", t.createdAt)
                    put("completedAt", t.completedAt)
                    put("sourceType", t.sourceType)
                    put("updateRawUrl", t.updateRawUrl)
                    put("updateSha256Url", t.updateSha256Url)
                    put("updateExpectedSha256", t.updateExpectedSha256)
                    put("updateReleasePageUrl", t.updateReleasePageUrl)
                    put("updateVersionTag", t.updateVersionTag)
                    put("updateAssetReleaseTag", t.updateAssetReleaseTag)
                }
            )
        }
        prefs(ctx).edit().putString(KEY_TASKS, arr.toString()).apply()
    }

    fun formatBytes(bytes: Long): String {
        if (bytes < 0) return "--"
        return when {
            bytes >= 1024L * 1024L -> String.format(Locale.US, "%.2f MB", bytes / (1024.0 * 1024.0))
            bytes >= 1024L -> String.format(Locale.US, "%.1f KB", bytes / 1024.0)
            else -> "$bytes B"
        }
    }
}
