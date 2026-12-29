package io.qzz.ifly.agychat.data

import android.content.Context
import android.content.SharedPreferences
import android.media.AudioAttributes
import android.media.AudioFocusRequest
import android.media.AudioManager
import android.media.MediaPlayer
import android.media.ToneGenerator
import android.os.Build
import android.os.Handler
import android.os.Looper
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.HostTag
import java.io.File
import java.security.MessageDigest
import java.util.Locale
import java.util.Random
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicLong

/**
 * Independent mobile voice/sound effect engine (OpenPeon / CESP compatible).
 *
 * - Completely independent from the PC's peon-ping playback (opt-in master toggle, default OFF).
 * - Reuses sound packs already installed on the connected PC via /api/agy/sound-packs & /sound-file
 *   and caches audio clips locally on disk for zero-latency foreground & background playback.
 * - Falls back to lightweight synthesized ToneGenerator tones when no PC pack is installed or chosen.
 * - Deduplicates identical (host, session, category) transitions across WS & tab polling.
 */
object SoundEffectManager {

    const val CAT_COMPLETE = "task.complete"
    const val CAT_INPUT_REQUIRED = "input.required"
    const val CAT_ERROR = "task.error"
    const val CAT_ACKNOWLEDGE = "task.acknowledge"

    const val PACK_AUTO = "__auto__"
    const val PACK_BUILTIN = "__builtin__"
    const val PACK_LOCAL_PREFIX = "local:"

    val CORE_CATEGORIES = listOf(
        CAT_COMPLETE,
        CAT_INPUT_REQUIRED,
        CAT_ERROR,
        CAT_ACKNOWLEDGE
    )

    private const val PREFS_NAME = "iflyterm_sound_prefs"
    private const val KEY_ENABLED = "sound_enabled"
    private const val KEY_PACK = "sound_pack"
    private const val KEY_VOLUME = "sound_volume"
    private const val KEY_RESPECT_SILENT = "sound_respect_silent"
    private const val KEY_PLAY_IN_BG = "sound_play_in_bg"
    private const val KEY_EV_COMPLETE = "sound_ev_complete"
    private const val KEY_EV_INPUT = "sound_ev_input"
    private const val KEY_EV_ERROR = "sound_ev_error"
    private const val KEY_EV_ACK = "sound_ev_ack"
    private const val KEY_EV_DOWNLOAD = "sound_ev_download"

    private const val DEDUP_WINDOW_MS = 12_000L
    private const val PACK_CACHE_TTL_MS = 60_000L
    private const val MAX_DISK_CACHE_BYTES = 30L * 1024L * 1024L

    private data class CachedHostPacks(
        val payload: AgySoundPacksPayload,
        val fetchedAtMs: Long
    )

    @Volatile
    private var appCtx: Context? = null

    @Volatile
    private var voiceCallSuppressed: Boolean = false

    fun setVoiceCallSuppressed(suppressed: Boolean) {
        voiceCallSuppressed = suppressed
        if (suppressed) {
            stopPlaybackAsync()
        }
    }

    private val mainHandler = Handler(Looper.getMainLooper())
    private val ioExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "iflyterm-sound-io").apply { isDaemon = true }
    }
    private val playExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "iflyterm-sound-play").apply { isDaemon = true }
    }

    private val hostPacksCache = ConcurrentHashMap<String, CachedHostPacks>()
    private val recentEventsLock = Any()
    private val recentEvents = HashMap<String, Long>()
    private val lastClipByCat = ConcurrentHashMap<String, String>()
    private val playSeq = AtomicLong(0L)
    private val random = Random()

    private val playerLock = Any()
    private var activePlayer: MediaPlayer? = null
    private var activeFocusRequest: AudioFocusRequest? = null
    private var activeLegacyFocusListener: AudioManager.OnAudioFocusChangeListener? = null
    private var activeToneGen: ToneGenerator? = null

    fun init(context: Context) {
        appCtx = context.applicationContext
    }

    private fun prefs(): SharedPreferences? {
        val ctx = appCtx ?: runCatching { AgyChatApp.instance.applicationContext }.getOrNull() ?: return null
        return ctx.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    }

    fun isEnabled(): Boolean = prefs()?.getBoolean(KEY_ENABLED, false) ?: false
    fun setEnabled(enabled: Boolean) {
        prefs()?.edit()?.putBoolean(KEY_ENABLED, enabled)?.apply()
        if (!enabled) stopPlaybackAsync()
    }

    fun getSelectedPack(): String = prefs()?.getString(KEY_PACK, PACK_AUTO).orEmpty().ifBlank { PACK_AUTO }
    fun setSelectedPack(pack: String) {
        prefs()?.edit()?.putString(KEY_PACK, pack.ifBlank { PACK_AUTO })?.apply()
    }

    fun getVolume(): Float = (prefs()?.getFloat(KEY_VOLUME, 0.7f) ?: 0.7f).coerceIn(0f, 1f)
    fun setVolume(vol: Float) {
        prefs()?.edit()?.putFloat(KEY_VOLUME, vol.coerceIn(0f, 1f))?.apply()
    }

    fun isRespectSilentMode(): Boolean = prefs()?.getBoolean(KEY_RESPECT_SILENT, true) ?: true
    fun setRespectSilentMode(respect: Boolean) {
        prefs()?.edit()?.putBoolean(KEY_RESPECT_SILENT, respect)?.apply()
    }

    fun isPlayInBackground(): Boolean = prefs()?.getBoolean(KEY_PLAY_IN_BG, true) ?: true
    fun setPlayInBackground(allow: Boolean) {
        prefs()?.edit()?.putBoolean(KEY_PLAY_IN_BG, allow)?.apply()
    }

    fun isDownloadEventEnabled(): Boolean = prefs()?.getBoolean(KEY_EV_DOWNLOAD, true) ?: true
    fun setDownloadEventEnabled(enabled: Boolean) {
        prefs()?.edit()?.putBoolean(KEY_EV_DOWNLOAD, enabled)?.apply()
    }

    fun isCategoryEnabled(category: String): Boolean {
        val p = prefs() ?: return false
        return when (category) {
            CAT_COMPLETE -> p.getBoolean(KEY_EV_COMPLETE, true)
            CAT_INPUT_REQUIRED -> p.getBoolean(KEY_EV_INPUT, true)
            CAT_ERROR -> p.getBoolean(KEY_EV_ERROR, true)
            CAT_ACKNOWLEDGE -> p.getBoolean(KEY_EV_ACK, true)
            else -> false
        }
    }

    fun setCategoryEnabled(category: String, enabled: Boolean) {
        val key = when (category) {
            CAT_COMPLETE -> KEY_EV_COMPLETE
            CAT_INPUT_REQUIRED -> KEY_EV_INPUT
            CAT_ERROR -> KEY_EV_ERROR
            CAT_ACKNOWLEDGE -> KEY_EV_ACK
            else -> return
        }
        prefs()?.edit()?.putBoolean(key, enabled)?.apply()
    }

    fun summaryBadgeText(): String {
        if (!isEnabled()) return "已关闭"
        return when (val sel = getSelectedPack()) {
            PACK_AUTO -> "已开启 · 自动选择"
            PACK_BUILTIN -> "已开启 · 内置提示音"
            else -> if (sel.startsWith(PACK_LOCAL_PREFIX)) {
                "已开启 · 本机 ${sel.removePrefix(PACK_LOCAL_PREFIX)}"
            } else {
                "已开启 · $sel"
            }
        }
    }

    fun getCachedPacks(hostId: String): AgySoundPacksPayload? {
        if (hostId.isBlank()) return null
        val entry = hostPacksCache[hostId] ?: return null
        if (System.currentTimeMillis() - entry.fetchedAtMs > PACK_CACHE_TTL_MS) return null
        return entry.payload
    }

    fun putCachedPacks(hostId: String, payload: AgySoundPacksPayload) {
        if (hostId.isBlank()) return
        hostPacksCache[hostId] = CachedHostPacks(payload, System.currentTimeMillis())
    }

    fun onHostSwitched() {
        playSeq.incrementAndGet()
        stopPlaybackAsync()
    }

    fun clearHostCache(hostId: String) {
        if (hostId.isBlank()) return
        hostPacksCache.remove(hostId)
        ioExecutor.execute {
            val dir = hostCacheDir(hostId) ?: return@execute
            runCatching { dir.deleteRecursively() }
        }
    }

    fun clearAllDiskCache(onDone: (() -> Unit)? = null) {
        hostPacksCache.clear()
        ioExecutor.execute {
            val ctx = appCtx ?: runCatching { AgyChatApp.instance.applicationContext }.getOrNull()
            if (ctx != null) {
                runCatching { File(ctx.cacheDir, "sound_packs").deleteRecursively() }
            }
            if (onDone != null) {
                mainHandler.post { onDone() }
            }
        }
    }

    /**
     * Entry point called by both ChatSessionStore (live WS) and SessionNotifier (foreground/bg poll).
     * Automatically deduplicates across both sources and honors silent/background/event settings.
     */
    fun onSessionEvent(
        context: Context,
        hostId: String,
        sessionKey: String,
        category: String
    ) {
        if (appCtx == null) appCtx = context.applicationContext
        if (voiceCallSuppressed) return
        if (!isEnabled()) return
        if (!isCategoryEnabled(category)) return
        if (getVolume() <= 0.01f) return

        val app = AgyChatApp.instance
        val inForeground = app.isAppInForeground()
        if (!inForeground && !isPlayInBackground()) return
        if (isRespectSilentMode() && isDeviceSilentOrVibrate(context)) return

        val resolvedHost = hostId.ifBlank { app.getActiveHostId() }
        val dedupKey = "$resolvedHost::$sessionKey::$category"
        val now = System.currentTimeMillis()
        synchronized(recentEventsLock) {
            if (recentEvents.size > 128) {
                val it = recentEvents.entries.iterator()
                while (it.hasNext()) {
                    if (now - it.next().value > DEDUP_WINDOW_MS * 3) it.remove()
                }
            }
            val prev = recentEvents[dedupKey]
            if (prev != null && now - prev < DEDUP_WINDOW_MS) return
            recentEvents[dedupKey] = now
        }

        val reqTag = HostTag(resolvedHost, app.currentHostEpoch())
        triggerPlayForCategory(
            hostId = resolvedHost,
            hostTag = reqTag,
            packChoice = getSelectedPack(),
            category = category,
            allowNetworkFetch = (resolvedHost == app.getActiveHostId()),
            seq = playSeq.incrementAndGet()
        )
    }

    /**
     * Plays a completion or error voice effect for background/foreground file downloads,
     * reusing the active pack's task.complete / task.error clips with an independent toggle.
     */
    fun onDownloadEvent(
        context: Context,
        hostId: String,
        taskId: String,
        success: Boolean
    ) {
        if (appCtx == null) appCtx = context.applicationContext
        if (voiceCallSuppressed) return
        if (!isEnabled()) return
        if (!isDownloadEventEnabled()) return
        if (getVolume() <= 0.01f) return

        val app = AgyChatApp.instance
        val inForeground = app.isAppInForeground()
        if (!inForeground && !isPlayInBackground()) return
        if (isRespectSilentMode() && isDeviceSilentOrVibrate(context)) return

        val category = if (success) CAT_COMPLETE else CAT_ERROR
        val resolvedHost = hostId.ifBlank { app.getActiveHostId() }
        val dedupKey = "download::$taskId::$category"
        val now = System.currentTimeMillis()
        synchronized(recentEventsLock) {
            if (recentEvents.size > 128) {
                val it = recentEvents.entries.iterator()
                while (it.hasNext()) {
                    if (now - it.next().value > DEDUP_WINDOW_MS * 3) it.remove()
                }
            }
            val prev = recentEvents[dedupKey]
            if (prev != null && now - prev < DEDUP_WINDOW_MS) return
            recentEvents[dedupKey] = now
        }

        val reqTag = HostTag(resolvedHost, app.currentHostEpoch())
        triggerPlayForCategory(
            hostId = resolvedHost,
            hostTag = reqTag,
            packChoice = getSelectedPack(),
            category = category,
            allowNetworkFetch = (resolvedHost.isNotBlank() && resolvedHost == app.getActiveHostId()),
            seq = playSeq.incrementAndGet()
        )
    }

    /**
     * Audition a specific pack/mode from Settings UI (ignores master switch & dedup, respects volume).
     */
    fun previewSound(
        hostId: String,
        hostTag: HostTag,
        packChoice: String,
        category: String = CAT_COMPLETE,
        onStatus: ((String) -> Unit)? = null
    ) {
        if (getVolume() <= 0.01f) {
            onStatus?.invoke("当前音量为 0%，请先调高音量后再试听")
            return
        }
        val ctx = appCtx ?: runCatching { AgyChatApp.instance.applicationContext }.getOrNull()
        if (ctx != null && isRespectSilentMode() && isDeviceSilentOrVibrate(ctx)) {
            onStatus?.invoke("当前手机处于静音/震动模式，已按设置跳过外放")
            return
        }
        triggerPlayForCategory(
            hostId = hostId,
            hostTag = hostTag,
            packChoice = packChoice,
            category = category,
            allowNetworkFetch = true,
            seq = playSeq.incrementAndGet(),
            onStatus = onStatus
        )
    }

    /**
     * Pre-downloads all core-category clips of the target pack onto local cache for 0ms offline playback.
     */
    fun precachePack(
        hostId: String,
        hostTag: HostTag,
        pack: AgySoundPack,
        isCancelled: () -> Boolean = { false },
        onProgress: (done: Int, total: Int) -> Unit,
        onFinished: (ok: Int, failed: Int) -> Unit
    ) {
        val allClips = CORE_CATEGORIES.flatMap { cat -> pack.categories[cat].orEmpty() }.distinctBy { it.file }
        if (allClips.isEmpty()) {
            mainHandler.post { onFinished(0, 0) }
            return
        }
        ioExecutor.execute {
            val app = AgyChatApp.instance
            var ok = 0
            var failed = 0
            val total = allClips.size
            for ((idx, clip) in allClips.withIndex()) {
                if (isCancelled() ||
                    app.getActiveHostId() != hostTag.hostId ||
                    app.currentHostEpoch() != hostTag.epoch
                ) {
                    failed += (total - idx)
                    break
                }
                val cached = cacheFileFor(hostId, pack.name, clip.file)
                if (cached != null && cached.exists() && cached.length() > 0L) {
                    ok++
                } else {
                    val fetched = fetchAndCacheClip(hostId, hostTag, pack.name, clip.file)
                    if (fetched != null) ok++ else failed++
                }
                val doneNow = idx + 1
                if (!isCancelled()) {
                    mainHandler.post { onProgress(doneNow, total) }
                }
            }
            pruneDiskCacheIfNeeded()
            if (!isCancelled()) {
                mainHandler.post { onFinished(ok, failed) }
            }
        }
    }

    private fun pickClipsWithFallback(pack: AgySoundPack, category: String): List<AgySoundClip> {
        return pack.categories[category].orEmpty()
            .ifEmpty { pack.categories[CAT_COMPLETE].orEmpty() }
            .ifEmpty { pack.categories.values.firstOrNull { it.isNotEmpty() }.orEmpty() }
    }

    private fun tryPlayLoadedLocalPack(
        ctx: Context,
        localPack: AgySoundPack,
        category: String,
        seq: Long,
        onStatus: ((String) -> Unit)?
    ): Boolean {
        val clips = pickClipsWithFallback(localPack, category)
        if (clips.isEmpty()) return false
        val chosen = pickNonRepeatingClip("local::${localPack.name}::$category", clips)
        val file = OpenPeonPackStore.resolveLocalClipFile(ctx, localPack.name, chosen.file) ?: return false
        if (playSeq.get() != seq) return true
        playFileAsync(file, seq)
        if (onStatus != null && playSeq.get() == seq) {
            val label = chosen.label.ifBlank { localPack.displayName }
            mainHandler.post { onStatus("正在播放：$label") }
        }
        return true
    }

    private fun tryPlayLocalPack(
        ctx: Context,
        packName: String,
        category: String,
        seq: Long,
        onStatus: ((String) -> Unit)?
    ): Boolean {
        val localPack = OpenPeonPackStore.getLocalPack(ctx, packName) ?: return false
        return tryPlayLoadedLocalPack(ctx, localPack, category, seq, onStatus)
    }

    private fun tryPlayAnyLocalPack(
        ctx: Context,
        category: String,
        seq: Long,
        onStatus: ((String) -> Unit)?
    ): Boolean {
        for (lp in OpenPeonPackStore.listLocalPacks(ctx)) {
            if (tryPlayLoadedLocalPack(ctx, lp, category, seq, onStatus)) return true
        }
        return false
    }

    private fun triggerPlayForCategory(
        hostId: String,
        hostTag: HostTag,
        packChoice: String,
        category: String,
        allowNetworkFetch: Boolean,
        seq: Long,
        onStatus: ((String) -> Unit)? = null
    ) {
        if (packChoice == PACK_BUILTIN) {
            playBuiltinToneAsync(category, seq)
            onStatus?.invoke("已播放内置提示音")
            return
        }

        ioExecutor.execute {
            if (playSeq.get() != seq) return@execute
            val ctx = appCtx ?: runCatching { AgyChatApp.instance.applicationContext }.getOrNull()

            // 1. Explicit standalone local Android pack ("local:<name>"): 0 PC dependency!
            if (packChoice.startsWith(PACK_LOCAL_PREFIX)) {
                val localName = packChoice.removePrefix(PACK_LOCAL_PREFIX).trim()
                if (ctx != null && tryPlayLocalPack(ctx, localName, category, seq, onStatus)) {
                    return@execute
                }
                playBuiltinToneAsync(category, seq)
                if (onStatus != null && playSeq.get() == seq) {
                    mainHandler.post { onStatus("本机语音包不可用，已切换内置提示音") }
                }
                return@execute
            }

            // 2. Try connected PC installed packs first ("有现成的直接用").
            val app = AgyChatApp.instance
            var payload = if (hostId.isNotBlank()) getCachedPacks(hostId) else null
            if (payload == null && hostId.isNotBlank() && allowNetworkFetch &&
                app.getActiveHostId() == hostTag.hostId &&
                app.currentHostEpoch() == hostTag.epoch
            ) {
                payload = runCatching { app.api.fetchSoundPacks(refresh = false, hostTag = hostTag) }.getOrNull()
                if (payload != null) {
                    putCachedPacks(hostId, payload)
                }
            }
            if (playSeq.get() != seq) return@execute

            if (payload == null || !payload.available || payload.packs.isEmpty()) {
                // 3. No PC voice packs -> fall back to standalone Android local packs before built-in tone!
                if (ctx != null) {
                    val matchedLocal = if (packChoice != PACK_AUTO) {
                        tryPlayLocalPack(ctx, packChoice, category, seq, onStatus)
                    } else {
                        false
                    }
                    if (matchedLocal || tryPlayAnyLocalPack(ctx, category, seq, onStatus)) {
                        return@execute
                    }
                }
                playBuiltinToneAsync(category, seq)
                if (onStatus != null && playSeq.get() == seq) {
                    mainHandler.post { onStatus("未发现语音包，已使用内置提示音（可在线下载社区语音包）") }
                }
                return@execute
            }

            val pack = resolvePackFromPayload(payload, packChoice)
            if (pack == null) {
                if (ctx != null && tryPlayAnyLocalPack(ctx, category, seq, onStatus)) return@execute
                playBuiltinToneAsync(category, seq)
                if (onStatus != null && playSeq.get() == seq) {
                    mainHandler.post { onStatus("未找到对应语音包，已使用内置提示音") }
                }
                return@execute
            }

            val clips = pickClipsWithFallback(pack, category)
            if (clips.isEmpty()) {
                if (ctx != null && tryPlayAnyLocalPack(ctx, category, seq, onStatus)) return@execute
                playBuiltinToneAsync(category, seq)
                if (onStatus != null && playSeq.get() == seq) {
                    mainHandler.post { onStatus("该语音包无可用音频，已使用内置提示音") }
                }
                return@execute
            }

            val chosen = pickNonRepeatingClip("${pack.name}::$category", clips)
            val localFile = cacheFileFor(hostId, pack.name, chosen.file)
            val playable: File? = when {
                localFile != null && localFile.exists() && localFile.length() > 0L -> localFile
                allowNetworkFetch -> fetchAndCacheClip(hostId, hostTag, pack.name, chosen.file)
                else -> {
                    // Offline/non-active host: try any already-cached clip from this category before falling back.
                    clips.firstNotNullOfOrNull { c ->
                        cacheFileFor(hostId, pack.name, c.file)?.takeIf { it.exists() && it.length() > 0L }
                    }
                }
            }
            if (playSeq.get() != seq) return@execute

            if (playable != null) {
                playFileAsync(playable, seq)
                if (onStatus != null && playSeq.get() == seq) {
                    val label = chosen.label.ifBlank { pack.displayName }
                    mainHandler.post { onStatus("正在播放：$label") }
                }
            } else if (ctx != null && (tryPlayLocalPack(ctx, pack.name, category, seq, onStatus) ||
                    tryPlayAnyLocalPack(ctx, category, seq, onStatus))
            ) {
                return@execute
            } else {
                playBuiltinToneAsync(category, seq)
                if (onStatus != null && playSeq.get() == seq) {
                    mainHandler.post { onStatus("音频拉取失败，已切换内置提示音") }
                }
            }
        }
    }

    private fun resolvePackFromPayload(payload: AgySoundPacksPayload, packChoice: String): AgySoundPack? {
        if (packChoice != PACK_AUTO && packChoice != PACK_BUILTIN) {
            payload.packs.firstOrNull { it.name.equals(packChoice, ignoreCase = true) }?.let { return it }
        }
        if (payload.defaultPack.isNotBlank()) {
            payload.packs.firstOrNull { it.name.equals(payload.defaultPack, ignoreCase = true) }?.let { return it }
        }
        return payload.packs.firstOrNull()
    }

    private fun pickNonRepeatingClip(key: String, clips: List<AgySoundClip>): AgySoundClip {
        if (clips.size == 1) return clips[0]
        val prev = lastClipByCat[key]
        val candidates = if (prev != null) clips.filter { it.file != prev }.ifEmpty { clips } else clips
        val picked = candidates[random.nextInt(candidates.size)]
        lastClipByCat[key] = picked.file
        return picked
    }

    private fun fetchAndCacheClip(hostId: String, hostTag: HostTag, packName: String, relFile: String): File? {
        val target = cacheFileFor(hostId, packName, relFile) ?: return null
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != hostTag.hostId || app.currentHostEpoch() != hostTag.epoch) return null
        return runCatching {
            val bytes = app.api.downloadSoundFile(packName, relFile, hostTag)
            target.parentFile?.mkdirs()
            val tmp = File(target.parentFile, "${target.name}.tmp.${System.nanoTime()}")
            tmp.writeBytes(bytes)
            if (!tmp.renameTo(target)) {
                target.writeBytes(bytes)
                tmp.delete()
            }
            pruneDiskCacheIfNeeded()
            target
        }.getOrNull()
    }

    private fun hostCacheDir(hostId: String): File? {
        val ctx = appCtx ?: runCatching { AgyChatApp.instance.applicationContext }.getOrNull() ?: return null
        val safeHost = hostId.replace(Regex("[^A-Za-z0-9_.-]"), "_").take(48).ifBlank { "default" }
        return File(File(ctx.cacheDir, "sound_packs"), safeHost)
    }

    private fun cacheFileFor(hostId: String, packName: String, relFile: String): File? {
        val base = hostCacheDir(hostId) ?: return null
        val safePack = packName.replace(Regex("[^A-Za-z0-9_.-]"), "_").take(48).ifBlank { "pack" }
        val ext = relFile.substringAfterLast('.', "mp3").lowercase(Locale.US)
            .replace(Regex("[^a-z0-9]"), "").ifBlank { "mp3" }
        val digest = MessageDigest.getInstance("SHA-256")
            .digest(relFile.toByteArray(Charsets.UTF_8))
            .joinToString("") { "%02x".format(it) }
            .take(24)
        return File(File(base, safePack), "$digest.$ext")
    }

    private fun pruneDiskCacheIfNeeded() {
        val ctx = appCtx ?: runCatching { AgyChatApp.instance.applicationContext }.getOrNull() ?: return
        val root = File(ctx.cacheDir, "sound_packs")
        if (!root.exists()) return
        val files = root.walkTopDown().filter { it.isFile }.toMutableList()
        var total = files.sumOf { it.length() }
        if (total <= MAX_DISK_CACHE_BYTES) return
        files.sortBy { it.lastModified() }
        for (f in files) {
            if (total <= MAX_DISK_CACHE_BYTES * 3 / 4) break
            val len = f.length()
            if (f.delete()) {
                total -= len
            }
        }
    }

    private fun isDeviceSilentOrVibrate(context: Context): Boolean {
        val am = context.getSystemService(Context.AUDIO_SERVICE) as? AudioManager ?: return false
        return am.ringerMode != AudioManager.RINGER_MODE_NORMAL
    }

    private fun stopPlaybackAsync() {
        playExecutor.execute { releaseActivePlayerLocked() }
    }

    private fun releaseActivePlayerLocked() {
        synchronized(playerLock) {
            runCatching {
                activePlayer?.let { p ->
                    if (p.isPlaying) p.stop()
                    p.reset()
                    p.release()
                }
            }
            activePlayer = null
            runCatching { activeToneGen?.release() }
            activeToneGen = null
            abandonAudioFocusLocked()
        }
    }

    private fun requestTransientFocusLocked(): AudioManager? {
        val ctx = appCtx ?: runCatching { AgyChatApp.instance.applicationContext }.getOrNull() ?: return null
        val am = ctx.getSystemService(Context.AUDIO_SERVICE) as? AudioManager ?: return null
        abandonAudioFocusLocked()
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val attrs = AudioAttributes.Builder()
                .setUsage(AudioAttributes.USAGE_NOTIFICATION)
                .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                .build()
            val req = AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK)
                .setAudioAttributes(attrs)
                .setWillPauseWhenDucked(false)
                .build()
            activeFocusRequest = req
            runCatching { am.requestAudioFocus(req) }
        } else {
            @Suppress("DEPRECATION")
            val listener = AudioManager.OnAudioFocusChangeListener { }
            activeLegacyFocusListener = listener
            @Suppress("DEPRECATION")
            runCatching {
                am.requestAudioFocus(
                    listener,
                    AudioManager.STREAM_NOTIFICATION,
                    AudioManager.AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK
                )
            }
        }
        return am
    }

    private fun abandonAudioFocusLocked() {
        val ctx = appCtx ?: runCatching { AgyChatApp.instance.applicationContext }.getOrNull() ?: return
        val am = ctx.getSystemService(Context.AUDIO_SERVICE) as? AudioManager ?: return
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            activeFocusRequest?.let { req ->
                runCatching { am.abandonAudioFocusRequest(req) }
            }
            activeFocusRequest = null
        } else {
            activeLegacyFocusListener?.let { l ->
                @Suppress("DEPRECATION")
                runCatching { am.abandonAudioFocus(l) }
            }
            activeLegacyFocusListener = null
        }
    }

    private fun playFileAsync(file: File, seq: Long) {
        playExecutor.execute {
            synchronized(playerLock) {
                if (playSeq.get() != seq) return@execute
                releaseActivePlayerLocked()
                val vol = getVolume()
                if (vol <= 0.01f) return@execute
                requestTransientFocusLocked()
                val mp = MediaPlayer()
                try {
                    mp.setAudioAttributes(
                        AudioAttributes.Builder()
                            .setUsage(AudioAttributes.USAGE_NOTIFICATION)
                            .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                            .build()
                    )
                    mp.setDataSource(file.absolutePath)
                    mp.setVolume(vol, vol)
                    mp.setOnCompletionListener { finished ->
                        playExecutor.execute {
                            synchronized(playerLock) {
                                if (activePlayer === finished) {
                                    activePlayer = null
                                    abandonAudioFocusLocked()
                                }
                                runCatching { finished.release() }
                            }
                        }
                    }
                    mp.setOnErrorListener { failed, _, _ ->
                        playExecutor.execute {
                            synchronized(playerLock) {
                                if (activePlayer === failed) {
                                    activePlayer = null
                                    abandonAudioFocusLocked()
                                }
                                runCatching { failed.release() }
                            }
                        }
                        true
                    }
                    mp.prepare()
                    activePlayer = mp
                    mp.start()
                } catch (_: Throwable) {
                    runCatching { mp.release() }
                    activePlayer = null
                    abandonAudioFocusLocked()
                }
            }
        }
    }

    private fun playBuiltinToneAsync(category: String, seq: Long) {
        playExecutor.execute {
            synchronized(playerLock) {
                if (playSeq.get() != seq) return@execute
                releaseActivePlayerLocked()
                val vol = getVolume()
                if (vol <= 0.01f) return@execute
                val volPct = (vol * 100f).toInt().coerceIn(10, 100)
                val (tone, durationMs) = when (category) {
                    CAT_COMPLETE -> ToneGenerator.TONE_PROP_ACK to 180
                    CAT_INPUT_REQUIRED -> ToneGenerator.TONE_PROP_PROMPT to 260
                    CAT_ERROR -> ToneGenerator.TONE_PROP_NACK to 240
                    CAT_ACKNOWLEDGE -> ToneGenerator.TONE_PROP_BEEP to 110
                    else -> ToneGenerator.TONE_PROP_BEEP to 140
                }
                val tg = runCatching { ToneGenerator(AudioManager.STREAM_NOTIFICATION, volPct) }.getOrNull()
                    ?: return@execute
                activeToneGen = tg
                runCatching { tg.startTone(tone, durationMs) }
                mainHandler.postDelayed({
                    playExecutor.execute {
                        synchronized(playerLock) {
                            if (activeToneGen === tg) {
                                activeToneGen = null
                                runCatching { tg.release() }
                            }
                        }
                    }
                }, durationMs + 180L)
            }
        }
    }
}
