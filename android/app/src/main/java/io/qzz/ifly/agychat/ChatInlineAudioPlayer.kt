package io.qzz.ifly.agychat

import android.content.Context
import android.media.AudioAttributes
import android.media.MediaDataSource
import android.media.MediaPlayer
import android.net.Uri
import io.qzz.ifly.agychat.cache.CacheHitSource
import io.qzz.ifly.agychat.cache.CacheLookupResult
import io.qzz.ifly.agychat.cache.CachePutResult
import io.qzz.ifly.agychat.cache.CacheSensitivityGuard
import io.qzz.ifly.agychat.cache.CacheVariant
import io.qzz.ifly.agychat.cache.ContentCategory
import io.qzz.ifly.agychat.data.ConditionalFileResponseMeta
import io.qzz.ifly.agychat.data.ConditionalFileResult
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
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.IOException
import java.io.InputStream
import java.util.Locale
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference

/**
 * Pure-JVM cache and playback-source decision logic for [ChatInlineAudioPlayer].
 * Enforces zero plaintext temp files on disk across all privacy modes.
 */
object InlineAudioCacheLogic {
    const val MAX_AUDIO_BYTES: Long = 50L * 1024L * 1024L
    const val IN_MEMORY_STREAM_THRESHOLD_BYTES: Long = 8L * 1024L * 1024L
    const val MAX_EPHEMERAL_MEMORY_AUDIO_BYTES: Long = 24L * 1024L * 1024L

    enum class AudioPlaybackSourcePlan {
        /** User already explicitly saved this file to local Downloads via DownloadTaskStore. */
        LOCAL_DOWNLOAD_FILE,

        /** Stream directly from encrypted immutable `.enc` blob via ChunkedEncryptedMediaDataSource. */
        ENCRYPTED_DISK_MEDIA_DATA_SOURCE,

        /** Play directly from decrypted/RAM bytes via ByteArrayMediaDataSource (MEMORY_ONLY). */
        RAM_MEDIA_DATA_SOURCE,

        /** Fetch into bounded memory MediaDataSource without persisting (DISABLED / noLocalCache / sensitive). */
        EPHEMERAL_MEMORY_ONLY
    }

    fun choosePlan(
        hasLocalCompletedFile: Boolean,
        cacheHitSource: CacheHitSource?,
        cacheMemoryAllowed: Boolean,
        cacheDiskAllowed: Boolean,
        isSensitive: Boolean
    ): AudioPlaybackSourcePlan {
        if (hasLocalCompletedFile) return AudioPlaybackSourcePlan.LOCAL_DOWNLOAD_FILE
        if (isSensitive || !cacheMemoryAllowed) return AudioPlaybackSourcePlan.EPHEMERAL_MEMORY_ONLY
        return when (cacheHitSource) {
            CacheHitSource.DISK -> AudioPlaybackSourcePlan.ENCRYPTED_DISK_MEDIA_DATA_SOURCE
            CacheHitSource.RAM -> AudioPlaybackSourcePlan.RAM_MEDIA_DATA_SOURCE
            null -> if (cacheDiskAllowed) {
                AudioPlaybackSourcePlan.ENCRYPTED_DISK_MEDIA_DATA_SOURCE
            } else {
                AudioPlaybackSourcePlan.RAM_MEDIA_DATA_SOURCE
            }
        }
    }

    fun shouldCacheRemoteAudio(
        noCacheHeader: Boolean,
        truncated: Boolean,
        isSensitive: Boolean,
        byteSize: Long,
        maxBytes: Long = MAX_AUDIO_BYTES
    ): Boolean {
        if (noCacheHeader || truncated || isSensitive) return false
        return byteSize in 1L..maxBytes
    }

    enum class StreamSinkPlan {
        /** Stream directly into encrypted LocalContentCache `.enc` blob via putStream (zero plaintext). */
        STREAM_TO_ENCRYPTED_DISK,

        /** Buffer in bounded RAM and persist to LocalContentCache (encrypted disk or RAM LRU). */
        BUFFER_IN_MEMORY_AND_CACHE,

        /** Buffer in bounded ephemeral RAM (<= 24 MiB) with ZERO disk/RAM cache persistence. */
        BUFFER_IN_EPHEMERAL_MEMORY_NO_DISK,

        /** Reject immediately without writing to disk (exceeds disk 50 MiB or memory 24 MiB cap). */
        REJECT_EXCEEDS_LIMIT
    }

    /**
     * Pure-JVM stream-entry routing decision executed as soon as HTTP response headers
     * ([ConditionalFileResponseMeta]) arrive — before a single byte is written to disk.
     * Guarantees `meta.noCache == true` or sensitive paths NEVER write `.enc` then delete.
     */
    fun decideStreamSinkPlan(
        allowDisk: Boolean,
        allowMemory: Boolean,
        isSensitive: Boolean,
        metaNoCache: Boolean,
        contentLength: Long,
        maxDiskBytes: Long = MAX_AUDIO_BYTES,
        maxMemoryBytes: Long = MAX_EPHEMERAL_MEMORY_AUDIO_BYTES,
        streamThresholdBytes: Long = IN_MEMORY_STREAM_THRESHOLD_BYTES
    ): StreamSinkPlan {
        if (metaNoCache || isSensitive) {
            return if (contentLength > maxMemoryBytes) {
                StreamSinkPlan.REJECT_EXCEEDS_LIMIT
            } else {
                StreamSinkPlan.BUFFER_IN_EPHEMERAL_MEMORY_NO_DISK
            }
        }
        if (!allowDisk) {
            if (contentLength > maxMemoryBytes) {
                return StreamSinkPlan.REJECT_EXCEEDS_LIMIT
            }
            return if (allowMemory) {
                StreamSinkPlan.BUFFER_IN_MEMORY_AND_CACHE
            } else {
                StreamSinkPlan.BUFFER_IN_EPHEMERAL_MEMORY_NO_DISK
            }
        }
        if (contentLength > maxDiskBytes) {
            return StreamSinkPlan.REJECT_EXCEEDS_LIMIT
        }
        return if (contentLength < 0L || contentLength > streamThresholdBytes) {
            StreamSinkPlan.STREAM_TO_ENCRYPTED_DISK
        } else {
            StreamSinkPlan.BUFFER_IN_MEMORY_AND_CACHE
        }
    }

    /**
     * Counting + cancellation-aware [InputStream] wrapper that actively throws
     * `IOException("Audio exceeds 50MB cache limit")` when streaming past [maxBytes], causing
     * `LocalContentCache.putStream` to abort and delete the uncommitted `.enc` temp blob so
     * truncated audio NEVER enters the `ORIG` bucket.
     */
    class SizeCappedAudioInputStream(
        private val delegate: InputStream,
        private val maxBytes: Long = MAX_AUDIO_BYTES,
        private val onCancelCheck: (() -> Unit)? = null,
        private val onExceeded: (() -> Unit)? = null
    ) : InputStream() {
        var bytesRead: Long = 0L
            private set
        var exceededLimit: Boolean = false
            private set

        override fun read(): Int {
            onCancelCheck?.invoke()
            val v = delegate.read()
            if (v >= 0) {
                bytesRead += 1L
                if (bytesRead > maxBytes) {
                    exceededLimit = true
                    onExceeded?.invoke()
                    throw IOException("Audio exceeds 50MB cache limit")
                }
            }
            return v
        }

        override fun read(b: ByteArray, off: Int, len: Int): Int {
            onCancelCheck?.invoke()
            if (len == 0) return 0
            val n = delegate.read(b, off, len)
            if (n > 0) {
                bytesRead += n.toLong()
                if (bytesRead > maxBytes) {
                    exceededLimit = true
                    onExceeded?.invoke()
                    throw IOException("Audio exceeds 50MB cache limit")
                }
            }
            return n
        }

        override fun close() = delegate.close()
    }

    fun shouldStopForHostEvent(activeKey: String, stoppedHostId: String?): Boolean {
        if (activeKey.isBlank()) return false
        if (stoppedHostId.isNullOrBlank()) return true
        return activeKey.startsWith("$stoppedHostId|")
    }
}

/**
 * In-memory [MediaDataSource] for `MEMORY_ONLY` / `DISABLED` / sensitive audio playback so
 * zero plaintext audio bytes are ever written to disk. Zeroes its backing buffer on [close].
 */
private class ByteArrayMediaDataSource(bytes: ByteArray) : MediaDataSource() {
    private val lock = Any()
    private var data: ByteArray? = bytes

    override fun readAt(position: Long, buffer: ByteArray, offset: Int, size: Int): Int {
        if (position < 0L || offset < 0 || size < 0 || offset > buffer.size - size) {
            throw IllegalArgumentException("Invalid readAt arguments")
        }
        if (size == 0) return 0
        synchronized(lock) {
            val arr = data ?: return -1
            if (position >= arr.size) return -1
            val posInt = position.toInt()
            val toCopy = minOf(size, arr.size - posInt)
            if (toCopy <= 0) return -1
            System.arraycopy(arr, posInt, buffer, offset, toCopy)
            return toCopy
        }
    }

    override fun getSize(): Long = synchronized(lock) { data?.size?.toLong() ?: -1L }

    override fun close() {
        synchronized(lock) {
            data?.fill(0)
            data = null
        }
    }
}

/**
 * In-place chat audio player (WeChat / Feishu voice-bubble style).
 * Plays audio files directly inside ChatActivity without opening a separate preview Activity.
 *
 * Guarantees:
 * - Single active track at a time (tapping another audio stops the previous one cleanly).
 * - Tapping the active track toggles pause/resume immediately.
 * - ZERO plaintext temporary files on disk: streams cached remote audio directly from encrypted
 *   `IFTC1` blobs via [io.qzz.ifly.agychat.cache.ChunkedEncryptedMediaDataSource], or from a
 *   bounded in-memory [MediaDataSource] under `MEMORY_ONLY` / `DISABLED` / `noLocalCache` /
 *   sensitive paths.
 * - Registers an app-level inline audio stop hook so host deletion, host switch, single-host
 *   no-cache toggle, or crypto-shredding wipe immediately stops playback and closes all fds.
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

    private sealed class ResolvedAudioSource {
        data class LocalFile(val path: String) : ResolvedAudioSource()
        data class ContentUri(val uri: Uri) : ResolvedAudioSource()
        data class EncryptedOrRamDataSource(val dataSource: MediaDataSource) : ResolvedAudioSource()
    }

    companion object {
        private const val MAX_AUDIO_BYTES = InlineAudioCacheLogic.MAX_AUDIO_BYTES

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
    private var activeDataSource: MediaDataSource? = null
    private var loadJob: Job? = null
    private var revalidateJob: Job? = null
    private var progressJob: Job? = null

    private val _state = MutableStateFlow(PlaybackState())
    val state: StateFlow<PlaybackState> = _state

    private val appStopHook: (String?) -> Unit = { stoppedHostId ->
        val curKey = _state.value.activeKey
        if (InlineAudioCacheLogic.shouldStopForHostEvent(curKey, stoppedHostId)) {
            stop()
        }
    }

    init {
        runCatching { AgyChatApp.instance.registerInlineAudioStopHook(appStopHook) }
    }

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
        revalidateJob?.cancel()
        revalidateJob = null
        activeDownloadCall.getAndSet(null)?.let { runCatching { it.cancel() } }
        progressJob?.cancel()
        progressJob = null
        releasePlayer()
        _state.value = PlaybackState()
    }

    fun release() {
        runCatching { AgyChatApp.instance.unregisterInlineAudioStopHook(appStopHook) }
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
        revalidateJob?.cancel()
        revalidateJob = null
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
            var openedDataSource: MediaDataSource? = null
            try {
                val (resolved, staleHit) = withContext(Dispatchers.IO) {
                    resolveOrFetchAudioSource(remotePath, tag, myGen)
                }
                if (resolved is ResolvedAudioSource.EncryptedOrRamDataSource) {
                    openedDataSource = resolved.dataSource
                }
                if (myGen != playGen.get()) {
                    runCatching { openedDataSource?.close() }
                    return@launch
                }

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
                            when (resolved) {
                                is ResolvedAudioSource.LocalFile -> setDataSource(resolved.path)
                                is ResolvedAudioSource.ContentUri -> setDataSource(appCtx, resolved.uri)
                                is ResolvedAudioSource.EncryptedOrRamDataSource -> setDataSource(resolved.dataSource)
                            }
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
                        activeDataSource = openedDataSource
                        openedDataSource = null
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
                    runCatching { openedDataSource?.close() }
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

                if (staleHit != null) {
                    launchStaleAudioRevalidation(key, remotePath, fileName, tag, staleHit, myGen)
                }
            } catch (ce: CancellationException) {
                runCatching { openedDataSource?.close() }
                throw ce
            } catch (t: Throwable) {
                runCatching { openedDataSource?.close() }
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

    private fun launchStaleAudioRevalidation(
        key: String,
        remotePath: String,
        fileName: String,
        tag: HostTag,
        staleHit: CacheLookupResult.Hit,
        expectedGen: Long
    ) {
        revalidateJob?.cancel()
        revalidateJob = scope.launch(Dispatchers.IO) {
            val app = AgyChatApp.instance
            val cache = app.localContentCache
            val writeGuard = cache.captureWriteGuard(tag)
            var putResult: CachePutResult? = null
            var revalCall: Call? = null
            val res = runCatching {
                app.api.fetchFileConditionalWithMeta(
                    remotePath = remotePath,
                    hostTag = tag,
                    ifNoneMatch = staleHit.entry.etag.ifBlank { null },
                    thumbPx = 0,
                    maxBytes = MAX_AUDIO_BYTES + 1L,
                    onCallCreated = { call ->
                        revalCall = call
                        if (expectedGen != playGen.get()) {
                            runCatching { call.cancel() }
                        }
                    }
                ) { input: InputStream, meta: ConditionalFileResponseMeta ->
                    if (expectedGen != playGen.get()) {
                        runCatching { revalCall?.cancel() }
                        throw CancellationException("audio_cancelled")
                    }
                    val allowDisk = app.cachePrivacyConfig.isDiskAllowed(tag.hostId)
                    val allowMemory = app.cachePrivacyConfig.isMemoryAllowed(tag.hostId)
                    val sensitive = CacheSensitivityGuard.isSensitivePath(remotePath)

                    // Immediately respect X-iFlyTerm-No-Cache / sensitive before touching disk.
                    if (meta.noCache || sensitive) {
                        cache.evictAllVariants(tag, remotePath)
                        runCatching { revalCall?.cancel() }
                        return@fetchFileConditionalWithMeta 0L
                    }
                    if (!allowMemory) {
                        runCatching { revalCall?.cancel() }
                        return@fetchFileConditionalWithMeta 0L
                    }

                    if (allowDisk) {
                        if (meta.contentLength > MAX_AUDIO_BYTES) {
                            runCatching { revalCall?.cancel() }
                            throw IOException("Audio exceeds 50MB cache limit")
                        }
                        val guardedInput = InlineAudioCacheLogic.SizeCappedAudioInputStream(
                            delegate = input,
                            maxBytes = MAX_AUDIO_BYTES,
                            onCancelCheck = {
                                if (expectedGen != playGen.get()) {
                                    runCatching { revalCall?.cancel() }
                                    throw CancellationException("audio_cancelled")
                                }
                            },
                            onExceeded = { runCatching { revalCall?.cancel() } }
                        )
                        val r = cache.putStream(
                            hostTag = tag,
                            remotePath = remotePath,
                            input = guardedInput,
                            knownPlainSize = meta.contentLength,
                            variant = CacheVariant.ORIG,
                            etag = meta.etag,
                            remoteMtimeMs = meta.mtimeMs.coerceAtLeast(0L),
                            contentType = meta.contentType,
                            truncated = false,
                            expectedContentLength = meta.contentLength,
                            noCacheHeader = meta.noCache,
                            writeGuard = writeGuard
                        )
                        if (expectedGen != playGen.get()) {
                            throw CancellationException("audio_cancelled")
                        }
                        if (guardedInput.exceededLimit) {
                            throw IOException("Audio exceeds 50MB cache limit")
                        }
                        putResult = r
                        if (r is CachePutResult.Stored) r.entry.plainSize else -1L
                    } else {
                        val maxRam = InlineAudioCacheLogic.MAX_EPHEMERAL_MEMORY_AUDIO_BYTES
                        if (meta.contentLength > maxRam) {
                            runCatching { revalCall?.cancel() }
                            throw IOException("Audio exceeds 24MB memory cache limit")
                        }
                        val bytes = readCappedBytes(input, maxRam, expectedGen, revalCall)
                        putResult = cache.putBytes(
                            hostTag = tag,
                            remotePath = remotePath,
                            bytes = bytes,
                            variant = CacheVariant.ORIG,
                            etag = meta.etag,
                            remoteMtimeMs = meta.mtimeMs.coerceAtLeast(0L),
                            contentType = meta.contentType,
                            truncated = false,
                            expectedContentLength = meta.contentLength,
                            noCacheHeader = false,
                            writeGuard = writeGuard
                        )
                        bytes.size.toLong()
                    }
                }
            }.getOrNull() ?: return@launch

            when (res) {
                is ConditionalFileResult.NotModified -> {
                    cache.markVerifiedNotModified(
                        hostTag = tag,
                        remotePath = remotePath,
                        variant = CacheVariant.ORIG,
                        newRemoteMtimeMs = res.mtimeMs,
                        newEtag = res.etag
                    )
                }
                is ConditionalFileResult.Ok -> {
                    if (res.noCache || res.truncated) {
                        cache.evictAllVariants(tag, remotePath)
                    } else if (putResult is CachePutResult.Stored) {
                        cache.markVerifiedNotModified(
                            hostTag = tag,
                            remotePath = remotePath,
                            variant = CacheVariant.ORIG,
                            newRemoteMtimeMs = res.mtimeMs,
                            newEtag = res.etag
                        )
                    }
                }
                is ConditionalFileResult.GoneOrForbidden -> {
                    cache.evictOnGoneOrForbidden(tag, remotePath)
                    withContext(Dispatchers.Main) {
                        if (expectedGen == playGen.get() && _state.value.activeKey == key) {
                            stop()
                            _state.value = PlaybackState(
                                activeKey = key,
                                fileName = fileName,
                                phase = Phase.IDLE,
                                errorMessage = "远端音频已失效或无权限"
                            )
                        }
                    }
                }
                is ConditionalFileResult.Error -> Unit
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
        val oldMp: MediaPlayer?
        val oldDs: MediaDataSource?
        synchronized(playerLock) {
            oldMp = player
            oldDs = activeDataSource
            player = null
            activeDataSource = null
        }
        oldMp?.let { mp ->
            runCatching { if (mp.isPlaying) mp.stop() }
            runCatching { mp.release() }
        }
        oldDs?.let { ds ->
            runCatching { ds.close() }
        }
    }

    private fun resolveOrFetchAudioSource(
        remotePath: String,
        tag: HostTag,
        expectedGen: Long
    ): Pair<ResolvedAudioSource, CacheLookupResult.Hit?> {
        // 1. Reuse locally downloaded file if already explicitly saved via DownloadTaskStore.
        val existing = DownloadTaskStore.findLatestHostFileTask(appCtx, tag.hostId, remotePath)
        if (existing != null && existing.status == DownloadTask.STATUS_COMPLETED) {
            if (existing.localPath.isNotBlank()) {
                val f = File(existing.localPath)
                if (f.isFile && f.length() > 0L) {
                    return ResolvedAudioSource.LocalFile(f.absolutePath) to null
                }
            }
            if (existing.publicUri.isNotBlank()) {
                val uri = Uri.parse(existing.publicUri)
                val readable = runCatching {
                    appCtx.contentResolver.openAssetFileDescriptor(uri, "r")?.use { it.length != 0L } ?: false
                }.getOrDefault(false)
                if (readable) {
                    return ResolvedAudioSource.ContentUri(uri) to null
                }
            }
        }

        val app = AgyChatApp.instance
        val cache = app.localContentCache
        val privacy = app.cachePrivacyConfig
        val sensitive = CacheSensitivityGuard.isSensitivePath(remotePath)

        // 2. Check unified encrypted LocalContentCache (zero plaintext temp files).
        if (!sensitive) {
            val hit = cache.lookup(
                hostTag = tag,
                remotePath = remotePath,
                variant = CacheVariant.ORIG,
                categoryOverride = ContentCategory.STATIC_MEDIA
            )
            if (hit is CacheLookupResult.Hit) {
                val staleForReval = if (hit.fresh) null else hit
                when (hit.source) {
                    CacheHitSource.DISK -> {
                        val encDs = cache.openEncryptedMediaDataSource(tag, remotePath, CacheVariant.ORIG)
                        if (encDs != null) {
                            return ResolvedAudioSource.EncryptedOrRamDataSource(encDs) to staleForReval
                        }
                    }
                    CacheHitSource.RAM -> {
                        val ramBytes = hit.ramBytes
                        if (ramBytes != null && ramBytes.isNotEmpty()) {
                            return ResolvedAudioSource.EncryptedOrRamDataSource(ByteArrayMediaDataSource(ramBytes)) to staleForReval
                        }
                    }
                }
            }
        }

        // 3. Cache miss (or privacy disabled / sensitive): fetch conditionally with header metadata
        //    so `meta.noCache` is enforced BEFORE any disk write, and >50MB throws inside the stream
        //    before `putStream` can commit a truncated ORIG blob. NEVER writes plaintext to disk.
        val allowMemory = privacy.isMemoryAllowed(tag.hostId)
        val allowDisk = privacy.isDiskAllowed(tag.hostId)
        val writeGuard = cache.captureWriteGuard(tag)
        var myCall: Call? = null

        var bufferedMemoryBytes: ByteArray? = null
        var streamedToEncryptedDisk = false
        var abortErrorMessage: String? = null
        val maxCap = if (allowDisk && !sensitive) {
            MAX_AUDIO_BYTES
        } else {
            InlineAudioCacheLogic.MAX_EPHEMERAL_MEMORY_AUDIO_BYTES
        }

        try {
            val res = app.api.fetchFileConditionalWithMeta(
                remotePath = remotePath,
                hostTag = tag,
                ifNoneMatch = null,
                thumbPx = 0,
                maxBytes = maxCap + 1L,
                onCallCreated = { call ->
                    myCall = call
                    activeDownloadCall.set(call)
                    if (expectedGen != playGen.get()) {
                        runCatching { call.cancel() }
                    }
                }
            ) { input: InputStream, meta: ConditionalFileResponseMeta ->
                if (expectedGen != playGen.get()) {
                    throw CancellationException("audio_cancelled")
                }
                if (meta.noCache || sensitive) {
                    cache.evictAllVariants(tag, remotePath)
                }

                when (InlineAudioCacheLogic.decideStreamSinkPlan(
                    allowDisk = allowDisk,
                    allowMemory = allowMemory,
                    isSensitive = sensitive,
                    metaNoCache = meta.noCache,
                    contentLength = meta.contentLength
                )) {
                    InlineAudioCacheLogic.StreamSinkPlan.REJECT_EXCEEDS_LIMIT -> {
                        runCatching { myCall?.cancel() }
                        val msg = if (meta.noCache || sensitive || !allowDisk) {
                            "该音频禁止本地缓存且体积超过 24 MB，请下载后收听"
                        } else {
                            "音频超过 50 MB 上限，请下载后收听"
                        }
                        abortErrorMessage = msg
                        throw IOException(
                            if (meta.noCache || sensitive || !allowDisk) msg else "Audio exceeds 50MB cache limit"
                        )
                    }
                    InlineAudioCacheLogic.StreamSinkPlan.STREAM_TO_ENCRYPTED_DISK -> {
                        val guardedInput = InlineAudioCacheLogic.SizeCappedAudioInputStream(
                            delegate = input,
                            maxBytes = MAX_AUDIO_BYTES,
                            onCancelCheck = {
                                if (expectedGen != playGen.get()) {
                                    runCatching { myCall?.cancel() }
                                    throw CancellationException("audio_cancelled")
                                }
                            },
                            onExceeded = { runCatching { myCall?.cancel() } }
                        )
                        val putRes = cache.putStream(
                            hostTag = tag,
                            remotePath = remotePath,
                            input = guardedInput,
                            knownPlainSize = meta.contentLength,
                            variant = CacheVariant.ORIG,
                            etag = meta.etag,
                            remoteMtimeMs = meta.mtimeMs.coerceAtLeast(0L),
                            contentType = meta.contentType,
                            truncated = false,
                            expectedContentLength = meta.contentLength,
                            noCacheHeader = meta.noCache,
                            writeGuard = writeGuard
                        )
                        if (expectedGen != playGen.get()) {
                            throw CancellationException("audio_cancelled")
                        }
                        if (guardedInput.exceededLimit) {
                            abortErrorMessage = "音频超过 50 MB 上限，请下载后收听"
                            throw IOException("Audio exceeds 50MB cache limit")
                        }
                        if (putRes is CachePutResult.Stored && putRes.source == CacheHitSource.DISK) {
                            streamedToEncryptedDisk = true
                            putRes.entry.plainSize
                        } else {
                            throw IOException("音频写入加密缓存失败")
                        }
                    }
                    InlineAudioCacheLogic.StreamSinkPlan.BUFFER_IN_MEMORY_AND_CACHE,
                    InlineAudioCacheLogic.StreamSinkPlan.BUFFER_IN_EPHEMERAL_MEMORY_NO_DISK -> {
                        val memCap = if (meta.noCache || sensitive || !allowDisk) {
                            InlineAudioCacheLogic.MAX_EPHEMERAL_MEMORY_AUDIO_BYTES
                        } else {
                            MAX_AUDIO_BYTES
                        }
                        val bytes = try {
                            readCappedBytes(input, memCap, expectedGen, myCall)
                        } catch (ioe: IOException) {
                            if (abortErrorMessage == null && ioe.message?.contains("上限") == true) {
                                abortErrorMessage = if (meta.noCache || sensitive || !allowDisk) {
                                    "该音频禁止本地缓存且体积超过 24 MB，请下载后收听"
                                } else {
                                    "音频超过 50 MB 上限，请下载后收听"
                                }
                            }
                            throw ioe
                        }
                        bufferedMemoryBytes = bytes
                        bytes.size.toLong()
                    }
                }
            }

            if (expectedGen != playGen.get()) {
                if (streamedToEncryptedDisk) {
                    cache.evictAllVariants(tag, remotePath)
                }
                throw CancellationException("audio_cancelled")
            }

            when (res) {
                is ConditionalFileResult.GoneOrForbidden -> {
                    cache.evictOnGoneOrForbidden(tag, remotePath)
                    throw IOException("远端音频已失效或无权限")
                }
                is ConditionalFileResult.Error -> {
                    if (streamedToEncryptedDisk) {
                        cache.evictAllVariants(tag, remotePath)
                    }
                    throw IOException(abortErrorMessage ?: res.message.ifBlank { "音频加载失败" })
                }
                is ConditionalFileResult.NotModified -> {
                    throw IOException("音频响应异常，请重试")
                }
                is ConditionalFileResult.Ok -> {
                    if (res.truncated) {
                        if (streamedToEncryptedDisk) {
                            cache.evictAllVariants(tag, remotePath)
                        }
                        val capMb = (maxCap / (1024L * 1024L)).coerceAtLeast(1L)
                        throw IOException(abortErrorMessage ?: "音频超过 ${capMb} MB 上限，请下载后收听")
                    }

                    if (streamedToEncryptedDisk) {
                        if (res.noCache || sensitive) {
                            cache.evictAllVariants(tag, remotePath)
                            throw IOException("该音频禁止本地缓存且体积较大，请下载后收听")
                        }
                        val encDs = cache.openEncryptedMediaDataSource(tag, remotePath, CacheVariant.ORIG)
                            ?: throw IOException("无法打开加密音频流")
                        return ResolvedAudioSource.EncryptedOrRamDataSource(encDs) to null
                    }

                    val bytes = bufferedMemoryBytes
                    if (bytes == null || bytes.isEmpty()) {
                        throw IOException("音频文件为空")
                    }

                    if (res.noCache || sensitive) {
                        cache.evictAllVariants(tag, remotePath)
                        return ResolvedAudioSource.EncryptedOrRamDataSource(ByteArrayMediaDataSource(bytes)) to null
                    }

                    if (allowMemory && InlineAudioCacheLogic.shouldCacheRemoteAudio(
                            noCacheHeader = res.noCache,
                            truncated = res.truncated,
                            isSensitive = sensitive,
                            byteSize = bytes.size.toLong()
                        )
                    ) {
                        val stored = cache.putBytes(
                            hostTag = tag,
                            remotePath = remotePath,
                            bytes = bytes,
                            variant = CacheVariant.ORIG,
                            etag = res.etag,
                            remoteMtimeMs = res.mtimeMs.coerceAtLeast(0L),
                            contentType = res.contentType,
                            truncated = false,
                            expectedContentLength = res.contentLength,
                            noCacheHeader = false,
                            writeGuard = writeGuard
                        )
                        if (stored is CachePutResult.Stored && stored.source == CacheHitSource.DISK) {
                            val encDs = cache.openEncryptedMediaDataSource(tag, remotePath, CacheVariant.ORIG)
                            if (encDs != null) {
                                bytes.fill(0)
                                return ResolvedAudioSource.EncryptedOrRamDataSource(encDs) to null
                            }
                        }
                    }

                    return ResolvedAudioSource.EncryptedOrRamDataSource(ByteArrayMediaDataSource(bytes)) to null
                }
            }
        } finally {
            myCall?.let { activeDownloadCall.compareAndSet(it, null) }
        }
    }

    private fun readCappedBytes(
        input: InputStream,
        maxBytes: Long,
        expectedGen: Long,
        activeCall: Call? = null
    ): ByteArray {
        val baos = ByteArrayOutputStream(32 * 1024)
        val buf = ByteArray(32 * 1024)
        var total = 0L
        while (true) {
            if (expectedGen != playGen.get()) {
                runCatching { (activeCall ?: activeDownloadCall.get())?.cancel() }
                throw CancellationException("audio_cancelled")
            }
            val n = input.read(buf)
            if (n < 0) break
            if (n == 0) continue
            total += n
            if (total > maxBytes) {
                runCatching { (activeCall ?: activeDownloadCall.get())?.cancel() }
                throw IOException("音频超过上限，请下载后收听")
            }
            baos.write(buf, 0, n)
        }
        return baos.toByteArray()
    }
}
