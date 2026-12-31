package io.qzz.ifly.agychat

import android.content.Context
import android.media.AudioAttributes
import android.media.MediaPlayer
import android.net.Uri
import io.qzz.ifly.agychat.data.DownloadTask
import io.qzz.ifly.agychat.data.DownloadTaskStore
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import okhttp3.Call
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.security.MessageDigest
import java.util.Locale
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference

/**
 * In-place chat audio player (WeChat / Feishu voice-bubble style).
 * Plays audio files directly inside ChatActivity without opening a separate preview Activity.
 *
 * Guarantees:
 * - Single active track at a time (tapping another audio stops the previous one cleanly).
 * - Tapping the active track toggles pause/resume immediately.
 * - Prefers locally downloaded files via DownloadTaskStore; otherwise caches remote audio under
 *   cacheDir/inline_audio (bounded to 16 LRU files, capped at 50 MB per track).
 * - Thread-safe MediaPlayer lifecycle guarded by generation token & playerLock; released onDestroy.
 */
class ChatInlineAudioPlayer(
    private val context: Context,
    private val hostTagProvider: () -> HostTag
) {
    enum class Phase {
        IDLE,
        LOADING,
        PLAYING,
        PAUSED
    }

    data class PlaybackState(
        val activeKey: String = "",
        val fileName: String = "",
        val phase: Phase = Phase.IDLE,
        val positionMs: Int = 0,
        val durationMs: Int = 0,
        val errorMessage: String = ""
    )

    companion object {
        private const val CACHE_DIR_NAME = "inline_audio"
        private const val MAX_AUDIO_BYTES = 50L * 1024L * 1024L
        private const val MAX_CACHED_FILES = 16

        fun buildKey(hostId: String, remotePath: String): String = "$hostId|$remotePath"

        fun formatTime(ms: Int): String {
            val sec = (ms / 1000).coerceAtLeast(0)
            return String.format(Locale.US, "%02d:%02d", sec / 60, sec % 60)
        }
    }

    private val appCtx = context.applicationContext
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)
    private val playerLock = Any()
    private val playGen = AtomicLong(0L)
    private val activeDownloadCall = AtomicReference<Call?>(null)

    private var player: MediaPlayer? = null
    private var loadJob: Job? = null
    private var progressJob: Job? = null

    private val _state = MutableStateFlow(PlaybackState())
    val state: StateFlow<PlaybackState> = _state

    fun toggle(remotePath: String, fileName: String) {
        val tag = hostTagProvider()
        val key = buildKey(tag.hostId, remotePath)
        val cur = _state.value

        if (cur.activeKey == key) {
            when (cur.phase) {
                Phase.PLAYING -> {
                    pauseCurrent()
                    return
                }
                Phase.PAUSED -> {
                    resumeCurrent()
                    return
                }
                Phase.LOADING -> {
                    stop()
                    return
                }
                Phase.IDLE -> Unit
            }
        }

        startTrack(key, remotePath, fileName, tag)
    }

    fun seekTo(key: String, positionMs: Int) {
        if (_state.value.activeKey != key) return
        synchronized(playerLock) {
            val mp = player ?: return
            runCatching {
                val target = positionMs.coerceIn(0, mp.duration.coerceAtLeast(0))
                mp.seekTo(target)
                _state.value = _state.value.copy(positionMs = target)
            }
        }
    }

    fun pauseIfPlaying() {
        if (_state.value.phase == Phase.PLAYING) {
            pauseCurrent()
        }
    }

    fun stop() {
        playGen.incrementAndGet()
        loadJob?.cancel()
        loadJob = null
        activeDownloadCall.getAndSet(null)?.let { runCatching { it.cancel() } }
        progressJob?.cancel()
        progressJob = null
        releasePlayer()
        _state.value = PlaybackState()
    }

    fun release() {
        stop()
        scope.cancel()
    }

    private fun pauseCurrent() {
        val paused = synchronized(playerLock) {
            val mp = player ?: return
            runCatching {
                if (mp.isPlaying) {
                    mp.pause()
                    true
                } else false
            }.getOrDefault(false)
        }
        if (paused) {
            progressJob?.cancel()
            progressJob = null
            _state.value = _state.value.copy(phase = Phase.PAUSED)
        }
    }

    private fun resumeCurrent() {
        val resumed = synchronized(playerLock) {
            val mp = player ?: return
            runCatching {
                mp.start()
                true
            }.getOrDefault(false)
        }
        if (resumed) {
            _state.value = _state.value.copy(phase = Phase.PLAYING, errorMessage = "")
            startProgressTicker(playGen.get())
        }
    }

    private fun startTrack(key: String, remotePath: String, fileName: String, tag: HostTag) {
        val myGen = playGen.incrementAndGet()
        loadJob?.cancel()
        loadJob = null
        activeDownloadCall.getAndSet(null)?.let { runCatching { it.cancel() } }
        progressJob?.cancel()
        progressJob = null
        releasePlayer()

        _state.value = PlaybackState(
            activeKey = key,
            fileName = fileName,
            phase = Phase.LOADING,
            positionMs = 0,
            durationMs = 0
        )

        loadJob = scope.launch {
            try {
                val audioFile = withContext(Dispatchers.IO) {
                    resolveOrDownloadAudioFile(remotePath, fileName, tag, myGen)
                }
                if (myGen != playGen.get()) return@launch

                val prepared = withContext(Dispatchers.IO) {
                    var localMp: MediaPlayer? = null
                    try {
                        val mp = MediaPlayer()
                        localMp = mp
                        mp.apply {
                            setAudioAttributes(
                                AudioAttributes.Builder()
                                    .setUsage(AudioAttributes.USAGE_MEDIA)
                                    .setContentType(AudioAttributes.CONTENT_TYPE_MUSIC)
                                    .build()
                            )
                            setDataSource(audioFile.absolutePath)
                            prepare()
                        }
                        currentCoroutineContext().ensureActive()
                        mp
                    } catch (t: Throwable) {
                        runCatching { localMp?.release() }
                        throw t
                    }
                }

                val durationMs = prepared.duration.coerceAtLeast(0)
                val published = synchronized(playerLock) {
                    if (myGen != playGen.get()) {
                        false
                    } else {
                        player = prepared
                        prepared.setOnCompletionListener {
                            if (myGen == playGen.get()) {
                                progressJob?.cancel()
                                progressJob = null
                                _state.value = PlaybackState(
                                    activeKey = key,
                                    fileName = fileName,
                                    phase = Phase.PAUSED,
                                    positionMs = 0,
                                    durationMs = durationMs
                                )
                                synchronized(playerLock) {
                                    runCatching { player?.seekTo(0) }
                                }
                            }
                        }
                        prepared.setOnErrorListener { _, _, _ ->
                            if (myGen == playGen.get()) {
                                stop()
                                _state.value = PlaybackState(
                                    activeKey = key,
                                    fileName = fileName,
                                    phase = Phase.IDLE,
                                    errorMessage = "音频播放出错"
                                )
                            }
                            true
                        }
                        prepared.start()
                        true
                    }
                }
                if (!published) {
                    runCatching { prepared.release() }
                    return@launch
                }

                _state.value = PlaybackState(
                    activeKey = key,
                    fileName = fileName,
                    phase = Phase.PLAYING,
                    positionMs = 0,
                    durationMs = durationMs
                )
                startProgressTicker(myGen)
            } catch (ce: CancellationException) {
                throw ce
            } catch (t: Throwable) {
                if (myGen == playGen.get()) {
                    releasePlayer()
                    _state.value = PlaybackState(
                        activeKey = key,
                        fileName = fileName,
                        phase = Phase.IDLE,
                        errorMessage = t.message ?: "音频加载失败"
                    )
                }
            }
        }
    }

    private fun startProgressTicker(expectedGen: Long) {
        progressJob?.cancel()
        progressJob = scope.launch {
            while (isActive && expectedGen == playGen.get()) {
                val pos = synchronized(playerLock) {
                    val mp = player ?: return@synchronized -1
                    runCatching {
                        if (mp.isPlaying) mp.currentPosition else -1
                    }.getOrDefault(-1)
                }
                if (pos >= 0 && expectedGen == playGen.get()) {
                    val cur = _state.value
                    if (cur.phase == Phase.PLAYING) {
                        _state.value = cur.copy(positionMs = pos.coerceIn(0, cur.durationMs.coerceAtLeast(pos)))
                    }
                }
                delay(200L)
            }
        }
    }

    private fun releasePlayer() {
        val old = synchronized(playerLock) {
            val mp = player
            player = null
            mp
        }
        old?.let { mp ->
            runCatching { if (mp.isPlaying) mp.stop() }
            runCatching { mp.release() }
        }
    }

    private fun resolveOrDownloadAudioFile(
        remotePath: String,
        fileName: String,
        tag: HostTag,
        expectedGen: Long
    ): File {
        // 1. Reuse locally downloaded file if already present via DownloadTaskStore
        val existing = DownloadTaskStore.findLatestHostFileTask(appCtx, tag.hostId, remotePath)
        if (existing != null && existing.status == DownloadTask.STATUS_COMPLETED) {
            if (existing.localPath.isNotBlank()) {
                val f = File(existing.localPath)
                if (f.isFile && f.length() > 0L) return f
            }
        }

        // 2. Check bounded inline audio cache
        val dir = File(appCtx.cacheDir, CACHE_DIR_NAME).apply { mkdirs() }
        val ext = CodeHighlighter.extOf(fileName).filter { it.isLetterOrDigit() }.ifBlank { "mp3" }
        val hash = sha256Hex("${tag.hostId}|$remotePath").take(24)
        val cacheFile = File(dir, "$hash.$ext")
        if (cacheFile.isFile && cacheFile.length() > 0L) {
            cacheFile.setLastModified(System.currentTimeMillis())
            return cacheFile
        }

        // 3. Copy from completed publicUri if available, otherwise download from PC host
        val tmpFile = File(dir, "$hash.${System.nanoTime()}.part")
        var myCall: Call? = null
        try {
            if (existing != null && existing.status == DownloadTask.STATUS_COMPLETED && existing.publicUri.isNotBlank()) {
                appCtx.contentResolver.openInputStream(Uri.parse(existing.publicUri))?.use { input ->
                    FileOutputStream(tmpFile).use { fos ->
                        val buf = ByteArray(32 * 1024)
                        var written = 0L
                        while (true) {
                            if (expectedGen != playGen.get()) throw CancellationException("audio_cancelled")
                            val n = input.read(buf)
                            if (n <= 0) break
                            written += n
                            if (written > MAX_AUDIO_BYTES) throw IOException("音频超过 50 MB 上限")
                            fos.write(buf, 0, n)
                        }
                    }
                } ?: throw IOException("无法读取本地音频文件")
            } else {
                var written = 0L
                AgyChatApp.instance.api.downloadFile(
                    remotePath = remotePath,
                    outputFactory = { _, _ ->
                        val fos = FileOutputStream(tmpFile)
                        object : java.io.OutputStream() {
                            override fun write(b: Int) {
                                if (expectedGen != playGen.get()) {
                                    activeDownloadCall.get()?.cancel()
                                    throw CancellationException("audio_cancelled")
                                }
                                written++
                                if (written > MAX_AUDIO_BYTES) {
                                    activeDownloadCall.get()?.cancel()
                                    throw IOException("音频超过 50 MB 上限，请下载后收听")
                                }
                                fos.write(b)
                            }
                            override fun write(b: ByteArray, off: Int, len: Int) {
                                if (expectedGen != playGen.get()) {
                                    activeDownloadCall.get()?.cancel()
                                    throw CancellationException("audio_cancelled")
                                }
                                written += len
                                if (written > MAX_AUDIO_BYTES) {
                                    activeDownloadCall.get()?.cancel()
                                    throw IOException("音频超过 50 MB 上限，请下载后收听")
                                }
                                fos.write(b, off, len)
                            }
                            override fun flush() = fos.flush()
                            override fun close() = fos.close()
                        }
                    },
                    onProgress = { _, _ -> },
                    onCallCreated = { call ->
                        myCall = call
                        activeDownloadCall.set(call)
                        if (expectedGen != playGen.get()) {
                            runCatching { call.cancel() }
                        }
                    },
                    hostTag = tag
                )
            }
            if (expectedGen != playGen.get()) {
                throw CancellationException("audio_cancelled")
            }
            if (!tmpFile.isFile || tmpFile.length() <= 0L) {
                throw IOException("音频文件为空")
            }
            if (cacheFile.exists()) cacheFile.delete()
            if (!tmpFile.renameTo(cacheFile)) {
                tmpFile.copyTo(cacheFile, overwrite = true)
                tmpFile.delete()
            }
            pruneCacheDir(dir)
            return cacheFile
        } catch (t: Throwable) {
            runCatching { tmpFile.delete() }
            throw t
        } finally {
            myCall?.let { activeDownloadCall.compareAndSet(it, null) }
        }
    }

    private fun pruneCacheDir(dir: File) {
        val now = System.currentTimeMillis()
        dir.listFiles()?.forEach { f ->
            if (f.isFile && f.name.endsWith(".part") && now - f.lastModified() > 10L * 60L * 1000L) {
                runCatching { f.delete() }
            }
        }
        val files = dir.listFiles()?.filter { it.isFile && !it.name.endsWith(".part") } ?: return
        if (files.size <= MAX_CACHED_FILES) return
        files.sortedBy { it.lastModified() }
            .take(files.size - MAX_CACHED_FILES)
            .forEach { runCatching { it.delete() } }
    }

    private fun sha256Hex(raw: String): String {
        val digest = MessageDigest.getInstance("SHA-256").digest(raw.toByteArray(Charsets.UTF_8))
        val sb = StringBuilder(digest.size * 2)
        for (b in digest) {
            sb.append(String.format(Locale.US, "%02x", b))
        }
        return sb.toString()
    }
}
