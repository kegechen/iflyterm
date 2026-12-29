package io.qzz.ifly.agychat.voice

import android.Manifest
import android.annotation.SuppressLint
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.PackageManager
import android.content.pm.ServiceInfo
import android.media.AudioAttributes
import android.media.AudioFormat
import android.media.AudioFocusRequest
import android.media.AudioManager
import android.media.AudioRecord
import android.media.MediaRecorder
import android.media.audiofx.AcousticEchoCanceler
import android.media.audiofx.NoiseSuppressor
import android.os.Build
import android.os.Bundle
import android.os.IBinder
import android.speech.tts.TextToSpeech
import android.speech.tts.UtteranceProgressListener
import androidx.core.app.NotificationCompat
import androidx.core.content.ContextCompat
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.BuildConfig
import io.qzz.ifly.agychat.R
import io.qzz.ifly.agychat.data.SoundEffectManager
import io.qzz.ifly.agychat.data.VoiceChatStreamListener
import io.qzz.ifly.agychat.data.VoicePendingDispatch
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import okhttp3.Call
import java.util.Locale
import java.util.UUID
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

/**
 * Foreground microphone service powering hands-free / walking voice concierge sessions.
 *
 * Key invariants (aligned with v2 design):
 * - Started ONLY from foreground UI after RECORD_AUDIO permission is granted (Android 15 compliant).
 * - Keeps AgyChatApp bridge alive during screen-off via setVoiceSessionActive(true).
 * - Suppresses SoundEffectManager during active calls to prevent AudioFocus collisions.
 * - Uses 3-layer anti-early-send EOU + Barge-in interruption + 4s-pinged SSE + turn_id retry.
 * - Never auto-confirms dispatches; hands-free voice confirmation enforces multi-char short-code
 *   matching + 3s revocable countdown.
 */
class VoiceSessionService : Service() {

    enum class Phase {
        IDLE,
        INITIALIZING,
        LISTENING,
        BUFFERING_SEND,
        THINKING,
        SPEAKING,
        PAUSED,
        ERROR
    }

    data class TranscriptEntry(
        val id: String,
        val role: String, // "user" | "assistant" | "system"
        val text: String,
        val timestampMs: Long = System.currentTimeMillis()
    )

    data class UiState(
        val running: Boolean = false,
        val phase: Phase = Phase.IDLE,
        val mode: String = "brainstorm", // "brainstorm" | "handsfree"
        val voiceSessionId: String = "",
        val livePartialText: String = "",
        val statusHint: String = "未启动",
        val commitBufferProgress: Float = 0f, // 0..1 during 1.8s anti-early-send countdown
        val bluetoothScoActive: Boolean = false,
        val entries: List<TranscriptEntry> = emptyList(),
        val pendingDispatch: VoicePendingDispatch? = null,
        val revokeCountdownMs: Long = 0L,
        val lastFailedTurnText: String = "",
        val lastFailedTurnId: String = ""
    )

    companion object {
        private const val CHANNEL_ID = "iflyterm_voice_session"
        private const val NOTIF_ID = 4901

        const val ACTION_START = "io.qzz.ifly.agychat.voice.START"
        const val ACTION_STOP = "io.qzz.ifly.agychat.voice.STOP"
        const val ACTION_TOGGLE_PAUSE = "io.qzz.ifly.agychat.voice.TOGGLE_PAUSE"
        const val ACTION_SEND_NOW = "io.qzz.ifly.agychat.voice.SEND_NOW"
        const val ACTION_SET_MODE = "io.qzz.ifly.agychat.voice.SET_MODE"
        const val ACTION_RESET_SESSION = "io.qzz.ifly.agychat.voice.RESET_SESSION"
        const val ACTION_CONFIRM_DISPATCH = "io.qzz.ifly.agychat.voice.CONFIRM_DISPATCH"
        const val ACTION_CANCEL_DISPATCH = "io.qzz.ifly.agychat.voice.CANCEL_DISPATCH"
        const val ACTION_RETRY_FAILED_TURN = "io.qzz.ifly.agychat.voice.RETRY_FAILED"
        const val ACTION_HARDWARE_DOUBLE_TAP = "io.qzz.ifly.agychat.voice.HW_DOUBLE_TAP"
        const val EXTRA_MODE = "mode"
        const val EXTRA_ENQUEUE_IF_BUSY = "enqueue_if_busy"

        private val _state = MutableStateFlow(UiState())
        val state: StateFlow<UiState> = _state

        fun isRunning(): Boolean = _state.value.running

        fun sendCommand(context: Context, action: String, extras: (Intent.() -> Unit)? = null) {
            if (action == ACTION_START) {
                val micGranted = ContextCompat.checkSelfPermission(
                    context,
                    Manifest.permission.RECORD_AUDIO
                ) == PackageManager.PERMISSION_GRANTED
                if (!micGranted) {
                    _state.update {
                        it.copy(
                            running = false,
                            phase = Phase.ERROR,
                            statusHint = "缺少麦克风权限，无法启动语音前厅"
                        )
                    }
                    return
                }
            }
            val intent = Intent(context, VoiceSessionService::class.java).apply {
                this.action = action
                extras?.invoke(this)
            }
            if (action == ACTION_START) {
                ContextCompat.startForegroundService(context, intent)
            } else if (_state.value.running) {
                context.startService(intent)
            }
        }
    }

    private val serviceScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var initJob: Job? = null
    private var engine: VoicePluginEngine? = null
    private var audioRecord: AudioRecord? = null
    private var aec: AcousticEchoCanceler? = null
    private var ns: NoiseSuppressor? = null
    private var audioThread: Thread? = null
    private val recording = AtomicBoolean(false)
    private val stopping = AtomicBoolean(false)

    private var tts: TextToSpeech? = null
    private val ttsReady = AtomicBoolean(false)
    private val ttsPendingUtterances = AtomicInteger(0)
    private val ttsGeneration = AtomicLong(0L)
    private val sentenceChunker = SpokenSentenceChunker()

    private var audioManager: AudioManager? = null
    private var focusRequest: AudioFocusRequest? = null
    private var scoReceiverRegistered = false

    @Volatile
    private var activeSseCall: Call? = null
    private var revokeCountdownJob: Job? = null
    private var voiceSessionId: String = "v_" + UUID.randomUUID().toString().replace("-", "").take(12)
    private var currentMode: String = "brainstorm"

    // EOU tracking accessed on audio thread
    @Volatile
    private var lastSpeechAtMs: Long = 0L
    @Volatile
    private var bufferStartedAtMs: Long = 0L
    @Volatile
    private var latestPartial: String = ""
    @Volatile
    private var forceSendRequested: Boolean = false
    @Volatile
    private var revokeListeningArmed: Boolean = false
    private var bargeInSpeechFrames: Int = 0

    private val scoReceiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context?, intent: Intent?) {
            if (intent?.action != AudioManager.ACTION_SCO_AUDIO_STATE_UPDATED) return
            val st = intent.getIntExtra(AudioManager.EXTRA_SCO_AUDIO_STATE, -1)
            val connected = st == AudioManager.SCO_AUDIO_STATE_CONNECTED
            updateState { it.copy(bluetoothScoActive = connected) }
        }
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        audioManager = getSystemService(Context.AUDIO_SERVICE) as? AudioManager
        currentMode = VoiceModelPluginStore.getDefaultMode(this)
        initTts()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_START -> handleStart(intent.getStringExtra(EXTRA_MODE))
            ACTION_STOP -> stopSessionAndSelf()
            ACTION_TOGGLE_PAUSE -> handleTogglePause()
            ACTION_SEND_NOW -> handleManualSendNow()
            ACTION_SET_MODE -> {
                val m = intent.getStringExtra(EXTRA_MODE) ?: "brainstorm"
                currentMode = if (m == "handsfree") "handsfree" else "brainstorm"
                VoiceModelPluginStore.setDefaultMode(this, currentMode)
                updateState {
                    it.copy(
                        mode = currentMode,
                        statusHint = if (currentMode == "handsfree") "已切换：开车免手模式" else "已切换：散步聊架构模式"
                    )
                }
            }
            ACTION_RESET_SESSION -> handleResetSession()
            ACTION_CONFIRM_DISPATCH -> {
                val enqueue = intent.getBooleanExtra(EXTRA_ENQUEUE_IF_BUSY, false)
                confirmPendingDispatchNow(enqueue)
            }
            ACTION_CANCEL_DISPATCH -> cancelPendingDispatch("已取消派发草稿")
            ACTION_RETRY_FAILED_TURN -> retryLastFailedTurn()
            ACTION_HARDWARE_DOUBLE_TAP -> handleHardwareDoubleTap()
        }
        return START_NOT_STICKY
    }

    private fun handleStart(requestedMode: String?) {
        if (!hasRecordAudioPermission()) {
            // Android 8+/15 requires startForeground() when launched via startForegroundService;
            // sendCommand already guards this, and if still invoked defensively we fail cleanly without FGS crash.
            updateState {
                it.copy(
                    running = false,
                    phase = Phase.ERROR,
                    statusHint = "缺少麦克风权限，无法启动语音前厅"
                )
            }
            stopSelf()
            return
        }
        if (requestedMode != null) {
            currentMode = if (requestedMode == "handsfree") "handsfree" else "brainstorm"
        }

        val notif = buildNotification("正在加载端侧开源语音引擎...")
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            startForeground(NOTIF_ID, notif, ServiceInfo.FOREGROUND_SERVICE_TYPE_MICROPHONE)
        } else {
            startForeground(NOTIF_ID, notif)
        }

        if (_state.value.running) return
        stopping.set(false)

        AgyChatApp.instance.setVoiceSessionActive(true)
        SoundEffectManager.setVoiceCallSuppressed(true)
        updateState {
            UiState(
                running = true,
                phase = Phase.INITIALIZING,
                mode = currentMode,
                voiceSessionId = voiceSessionId,
                statusHint = "正在初始化端侧流式语音引擎..."
            )
        }

        initJob?.cancel()
        initJob = serviceScope.launch {
            var created: VoicePluginEngine? = null
            try {
                if (!VoicePluginProvider.isSupportedInBuild()) {
                    throw IllegalStateException("当前构建不含语音插件运行时")
                }
                val packId = VoiceModelPluginStore.getActivePackId(this@VoiceSessionService)
                val files = VoiceModelPluginStore.resolveInstalledFiles(this@VoiceSessionService, packId)
                    ?: throw IllegalStateException("尚未安装端侧语音模型包，请先在插件管理页下载")

                val eng = VoicePluginProvider.createEngine()
                eng.initialize(files, 16000)
                created = eng
                if (!isActive || !_state.value.running || stopping.get()) {
                    eng.release()
                    return@launch
                }
                engine = eng

                // Check PC concierge status early (non-fatal warning if temporarily unreachable)
                val statusHint = runCatching {
                    val st = AgyChatApp.instance.api.fetchVoiceStatus()
                    if (!st.enabled) {
                        "PC 端未配置语音 API，请在电脑端配置 IFLYTERM_VOICE_API_KEY 或 --voice-api-base"
                    } else {
                        "已连接前厅 (${st.model})，请直接说话"
                    }
                }.getOrElse { "聆听中（等待连接电脑端前厅）" }

                if (!isActive || !_state.value.running || stopping.get()) {
                    return@launch
                }

                setupBluetoothAudioIfAvailable()
                startAudioCaptureLoop()
                updateState {
                    it.copy(
                        phase = Phase.LISTENING,
                        statusHint = statusHint
                    )
                }
                updateNotification("聆听中 · ${if (currentMode == "handsfree") "开车免手" else "散步聊架构"}")
            } catch (t: Throwable) {
                if (!isActive || stopping.get()) {
                    runCatching { created?.release() }
                    return@launch
                }
                runCatching { created?.release() }
                appendEntry("system", "初始化失败：${t.message ?: "未知错误"}")
                updateState {
                    it.copy(
                        phase = Phase.ERROR,
                        statusHint = "启动失败：${t.message ?: "请检查模型包"}"
                    )
                }
                delay(1500)
                stopSessionAndSelf()
            }
        }
    }

    private fun handleTogglePause() {
        val cur = _state.value.phase
        if (cur == Phase.PAUSED) {
            engine?.resetUtterance()
            latestPartial = ""
            bufferStartedAtMs = 0L
            updateState {
                it.copy(
                    phase = Phase.LISTENING,
                    livePartialText = "",
                    commitBufferProgress = 0f,
                    statusHint = "已恢复聆听"
                )
            }
            updateNotification("聆听中")
        } else {
            interruptPlaybackAndUpstream()
            engine?.resetUtterance()
            latestPartial = ""
            bufferStartedAtMs = 0L
            updateState {
                it.copy(
                    phase = Phase.PAUSED,
                    livePartialText = "",
                    commitBufferProgress = 0f,
                    statusHint = "已暂停收音"
                )
            }
            updateNotification("已暂停收音")
        }
    }

    private fun handleManualSendNow() {
        val cur = _state.value.phase
        if (cur == Phase.SPEAKING || cur == Phase.THINKING) {
            // Tap while speaking/thinking acts as instant Barge-in
            interruptPlaybackAndUpstream()
            engine?.resetUtterance()
            updateState {
                it.copy(phase = Phase.LISTENING, livePartialText = "", statusHint = "已打断，请说")
            }
            return
        }
        if (cur == Phase.PAUSED) {
            handleTogglePause()
            return
        }
        if (latestPartial.isNotBlank()) {
            forceSendRequested = true
        }
    }

    private fun handleResetSession() {
        val oldId = voiceSessionId
        voiceSessionId = "v_" + UUID.randomUUID().toString().replace("-", "").take(12)
        interruptPlaybackAndUpstream()
        cancelRevokeCountdown()
        serviceScope.launch {
            runCatching { AgyChatApp.instance.api.resetVoiceSession(oldId) }
        }
        updateState {
            it.copy(
                voiceSessionId = voiceSessionId,
                entries = emptyList(),
                pendingDispatch = null,
                revokeCountdownMs = 0L,
                livePartialText = "",
                statusHint = "已开启全新前厅话题"
            )
        }
    }

    private fun handleHardwareDoubleTap() {
        val pending = _state.value.pendingDispatch ?: return
        if (_state.value.revokeCountdownMs > 0L) {
            cancelPendingDispatch("已通过按键中止派发")
            return
        }
        startHandsfreeRevokeCountdown(pending)
    }

    @SuppressLint("MissingPermission")
    private fun startAudioCaptureLoop() {
        val sampleRate = 16000
        val minBuf = AudioRecord.getMinBufferSize(
            sampleRate,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT
        ).coerceAtLeast(3200)
        val rec = AudioRecord(
            MediaRecorder.AudioSource.VOICE_COMMUNICATION,
            sampleRate,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT,
            minBuf * 2
        )
        if (rec.state != AudioRecord.STATE_INITIALIZED) {
            rec.release()
            throw IllegalStateException("麦克风初始化失败")
        }
        if (AcousticEchoCanceler.isAvailable()) {
            aec = runCatching { AcousticEchoCanceler.create(rec.audioSessionId)?.apply { enabled = true } }.getOrNull()
        }
        if (NoiseSuppressor.isAvailable()) {
            ns = runCatching { NoiseSuppressor.create(rec.audioSessionId)?.apply { enabled = true } }.getOrNull()
        }
        audioRecord = rec
        recording.set(true)
        rec.startRecording()

        val t = Thread({
            val shortBuf = ShortArray(1600) // 100ms @ 16kHz
            val floatBuf = FloatArray(1600)
            while (recording.get()) {
                val read = rec.read(shortBuf, 0, shortBuf.size)
                if (read <= 0) continue
                val phase = _state.value.phase
                if (phase == Phase.PAUSED || phase == Phase.ERROR || phase == Phase.INITIALIZING) {
                    continue
                }
                for (i in 0 until read) {
                    floatBuf[i] = shortBuf[i] / 32768.0f
                }
                val samples = if (read == floatBuf.size) floatBuf else floatBuf.copyOf(read)
                val eng = engine ?: continue

                if (phase == Phase.SPEAKING) {
                    // Barge-in detection while TTS is speaking
                    val speech = eng.detectSpeechOnly(samples)
                    if (speech) {
                        bargeInSpeechFrames++
                        if (bargeInSpeechFrames >= 3) {
                            bargeInSpeechFrames = 0
                            interruptPlaybackAndUpstream()
                            eng.resetUtterance()
                            latestPartial = ""
                            bufferStartedAtMs = 0L
                            lastSpeechAtMs = System.currentTimeMillis()
                            updateState {
                                it.copy(
                                    phase = Phase.LISTENING,
                                    livePartialText = "",
                                    commitBufferProgress = 0f,
                                    statusHint = "已打断，继续听你说..."
                                )
                            }
                        }
                    } else {
                        bargeInSpeechFrames = 0
                    }
                    continue
                }
                bargeInSpeechFrames = 0

                if (phase == Phase.THINKING) {
                    continue
                }

                val feed = eng.feedAudio(samples, sampleRate)
                val now = System.currentTimeMillis()

                // During 3s dispatch revoke countdown (ONLY after prompt TTS finishes so echo cannot self-cancel).
                if (revokeListeningArmed && _state.value.revokeCountdownMs > 0L && VoiceTurnController.matchesCancelCommand(feed.partialText)) {
                    eng.resetUtterance()
                    latestPartial = ""
                    cancelPendingDispatch("已语音中止派发")
                    speakQuickPrompt("已中止派发。")
                    continue
                }

                val textChanged = feed.partialText != latestPartial && feed.partialText.isNotEmpty()
                if (feed.speechDetected || textChanged) {
                    lastSpeechAtMs = now
                    if (bufferStartedAtMs != 0L) {
                        // Seamless continuation: speaker resumed during 1.8s buffer!
                        bufferStartedAtMs = 0L
                        updateState {
                            it.copy(
                                phase = Phase.LISTENING,
                                commitBufferProgress = 0f,
                                statusHint = "继续聆听中..."
                            )
                        }
                    }
                }
                if (feed.partialText.isNotEmpty()) {
                    latestPartial = feed.partialText
                    updateState { it.copy(livePartialText = feed.partialText) }
                }

                // Manual instant send or explicit voice tail trigger
                val manualTail = currentMode == "brainstorm" && VoiceTurnController.hasManualSendTail(latestPartial)
                if ((forceSendRequested || manualTail) && latestPartial.isNotBlank()) {
                    forceSendRequested = false
                    commitCurrentUtterance(eng)
                    continue
                }

                if (latestPartial.isNotBlank() && lastSpeechAtMs > 0L) {
                    val baseSilence = VoiceModelPluginStore.getEouSilenceMs(this@VoiceSessionService)
                    val needSilence = VoiceTurnController.requiredSilenceBeforeBufferMs(baseSilence, latestPartial)
                    val silentFor = now - lastSpeechAtMs
                    if (silentFor >= needSilence) {
                        if (bufferStartedAtMs == 0L) {
                            bufferStartedAtMs = now
                        }
                        val elapsedBuf = now - bufferStartedAtMs
                        val progress = (elapsedBuf.toFloat() / VoiceTurnController.COMMIT_BUFFER_MS).coerceIn(0f, 1f)
                        updateState {
                            it.copy(
                                phase = Phase.BUFFERING_SEND,
                                commitBufferProgress = progress,
                                statusHint = "即将发送（继续说话可接上）..."
                            )
                        }
                        if (elapsedBuf >= VoiceTurnController.COMMIT_BUFFER_MS) {
                            commitCurrentUtterance(eng)
                        }
                    }
                }
            }
        }, "iflyterm-voice-audio")
        t.start()
        audioThread = t
    }

    private fun commitCurrentUtterance(eng: VoicePluginEngine) {
        val finalText = eng.finishAndResetUtterance().ifBlank { latestPartial }.trim()
        latestPartial = ""
        bufferStartedAtMs = 0L
        lastSpeechAtMs = 0L
        updateState { it.copy(livePartialText = "", commitBufferProgress = 0f) }
        if (finalText.isEmpty()) {
            updateState { it.copy(phase = Phase.LISTENING) }
            return
        }

        // Check hands-free dispatch voice confirmation guard BEFORE sending to LLM (P0-1c)
        val pending = _state.value.pendingDispatch
        if (pending != null && currentMode == "handsfree") {
            if (VoiceTurnController.matchesCancelCommand(finalText)) {
                cancelPendingDispatch("已语音取消派发")
                speakQuickPrompt("好的，已取消派发。")
                return
            }
            if (VoiceTurnController.matchesHandsfreeDispatchConfirm(finalText, pending.targetShortCode)) {
                appendEntry("user", finalText)
                startHandsfreeRevokeCountdown(pending)
                return
            }
        }

        val turnId = "t_" + UUID.randomUUID().toString().replace("-", "").take(10)
        appendEntry("user", finalText)
        sendTurnToConcierge(finalText, turnId, allowAutoRetry = true)
    }

    private fun sendTurnToConcierge(text: String, turnId: String, allowAutoRetry: Boolean) {
        interruptPlaybackAndUpstream()
        sentenceChunker.clear()
        updateState {
            it.copy(
                phase = Phase.THINKING,
                statusHint = "前厅思考中...",
                lastFailedTurnText = "",
                lastFailedTurnId = ""
            )
        }
        updateNotification("思考中...")

        val assistantEntryId = "a_$turnId"
        val accumulated = StringBuilder()

        activeSseCall = AgyChatApp.instance.api.streamVoiceChat(
            voiceSessionId = voiceSessionId,
            turnId = turnId,
            text = text,
            mode = currentMode,
            listener = object : VoiceChatStreamListener {
                override fun onToolStatus(tool: String, message: String) {
                    updateState { it.copy(statusHint = message.ifBlank { "正在查询电脑状态..." }) }
                }

                override fun onDelta(delta: String) {
                    accumulated.append(delta)
                    upsertAssistantEntry(assistantEntryId, accumulated.toString())
                    val sentences = sentenceChunker.push(delta)
                    if (sentences.isNotEmpty()) {
                        updateState { it.copy(phase = Phase.SPEAKING, statusHint = "播报中（开口可随时打断）") }
                        updateNotification("播报中...")
                        for (s in sentences) enqueueTtsSentence(s)
                    }
                }

                override fun onPendingDispatch(draft: VoicePendingDispatch) {
                    updateState { it.copy(pendingDispatch = draft) }
                }

                override fun onDone(fullText: String) {
                    val tail = sentenceChunker.flush()
                    if (tail.isNotEmpty()) {
                        updateState { it.copy(phase = Phase.SPEAKING, statusHint = "播报中（开口可随时打断）") }
                        enqueueTtsSentence(tail)
                    }
                    if (fullText.isNotBlank()) {
                        upsertAssistantEntry(assistantEntryId, fullText)
                    }
                    if (ttsPendingUtterances.get() <= 0) {
                        enterListeningAfterTurn()
                    }
                }

                override fun onError(message: String) {
                    val shouldRetry = allowAutoRetry &&
                        currentMode == "handsfree" &&
                        accumulated.isEmpty() &&
                        (message.contains("中断") || message.contains("波动"))
                    if (shouldRetry) {
                        serviceScope.launch {
                            delay(600)
                            if (_state.value.running) {
                                sendTurnToConcierge(text, turnId, allowAutoRetry = false)
                            }
                        }
                        return
                    }
                    appendEntry("system", "前厅请求失败：$message")
                    updateState {
                        it.copy(
                            phase = Phase.LISTENING,
                            statusHint = "请求失败，可点击重试或重新说话",
                            lastFailedTurnText = text,
                            lastFailedTurnId = turnId
                        )
                    }
                    speakQuickPrompt("刚才网络波动了，请再说一次。")
                }
            }
        )
    }

    private fun retryLastFailedTurn() {
        val text = _state.value.lastFailedTurnText
        val turnId = _state.value.lastFailedTurnId.ifBlank { "t_" + UUID.randomUUID().toString().take(8) }
        if (text.isNotBlank()) {
            sendTurnToConcierge(text, turnId, allowAutoRetry = false)
        }
    }

    private fun startHandsfreeRevokeCountdown(draft: VoicePendingDispatch) {
        cancelRevokeCountdown()
        revokeListeningArmed = false
        // Avoid saying any cancel keyword in TTS prompt AND wait until announcement finishes
        // before arming voice-cancel listening so speaker echo never self-cancels dispatch.
        speakQuickPrompt("即将派发给 ${draft.targetShortCode}，三秒倒计时开始。")
        revokeCountdownJob = serviceScope.launch {
            // Wait up to 2.4s for the short TTS prompt to finish before arming mic cancel detection.
            var waited = 0L
            while (ttsPendingUtterances.get() > 0 && waited < 2400L) {
                delay(100)
                waited += 100
            }
            engine?.resetUtterance()
            latestPartial = ""
            revokeListeningArmed = true
            var left = VoiceTurnController.DISPATCH_REVOKE_COUNTDOWN_MS
            while (left > 0L) {
                updateState { it.copy(revokeCountdownMs = left, statusHint = "派发倒计时 ${((left + 999) / 1000)} 秒，说取消或按键可中止") }
                delay(200)
                left -= 200
            }
            revokeListeningArmed = false
            updateState { it.copy(revokeCountdownMs = 0L) }
            val current = _state.value.pendingDispatch
            if (current != null && current.dispatchId == draft.dispatchId) {
                confirmPendingDispatchNow(enqueueIfBusy = true)
            }
        }
    }

    private fun confirmPendingDispatchNow(enqueueIfBusy: Boolean) {
        cancelRevokeCountdown()
        val draft = _state.value.pendingDispatch ?: return
        updateState { it.copy(statusHint = "正在确认派发到 #${draft.targetShortCode}...") }
        serviceScope.launch {
            try {
                val res = AgyChatApp.instance.api.confirmVoiceDispatch(
                    voiceSessionId = draft.voiceSessionId,
                    dispatchId = draft.dispatchId,
                    expectedHash = draft.expectedHash,
                    enqueueIfBusy = enqueueIfBusy
                )
                val msg = if (res.deliveryMode == "queued") {
                    "已加入 #${draft.targetShortCode} 的等待队列"
                } else {
                    "已派发给 #${draft.targetShortCode} 执行"
                }
                appendEntry("system", "✅ $msg")
                updateState {
                    it.copy(
                        pendingDispatch = null,
                        revokeCountdownMs = 0L,
                        phase = Phase.LISTENING,
                        statusHint = msg
                    )
                }
                speakQuickPrompt("$msg。")
            } catch (t: Throwable) {
                val err = t.message ?: "派发失败"
                appendEntry("system", "⚠ 派发未完成：$err")
                updateState {
                    it.copy(
                        pendingDispatch = null,
                        revokeCountdownMs = 0L,
                        phase = Phase.LISTENING,
                        statusHint = "派发失败：$err"
                    )
                }
                speakQuickPrompt("派发失败，请稍后查看。")
            }
        }
    }

    private fun cancelPendingDispatch(reason: String) {
        cancelRevokeCountdown()
        updateState {
            it.copy(
                pendingDispatch = null,
                revokeCountdownMs = 0L,
                phase = Phase.LISTENING,
                statusHint = reason
            )
        }
        appendEntry("system", reason)
    }

    private fun cancelRevokeCountdown() {
        revokeListeningArmed = false
        revokeCountdownJob?.cancel()
        revokeCountdownJob = null
    }

    private fun initTts() {
        tts = TextToSpeech(this) { status ->
            if (status == TextToSpeech.SUCCESS) {
                tts?.language = Locale.SIMPLIFIED_CHINESE
                tts?.setSpeechRate(1.12f)
                tts?.setOnUtteranceProgressListener(object : UtteranceProgressListener() {
                    override fun onStart(utteranceId: String?) = Unit
                    override fun onDone(utteranceId: String?) {
                        onOneTtsFinished(utteranceId)
                    }
                    override fun onStop(utteranceId: String?, interrupted: Boolean) {
                        onOneTtsFinished(utteranceId)
                    }
                    @Deprecated("Deprecated in Java")
                    override fun onError(utteranceId: String?) {
                        onOneTtsFinished(utteranceId)
                    }
                })
                ttsReady.set(true)
            }
        }
    }

    private fun parseUtteranceGen(utteranceId: String?): Long {
        if (utteranceId.isNullOrBlank()) return -1L
        val idx = utteranceId.indexOf(':')
        if (idx <= 0) return -1L
        return utteranceId.substring(0, idx).toLongOrNull() ?: -1L
    }

    private fun onOneTtsFinished(utteranceId: String?) {
        val gen = parseUtteranceGen(utteranceId)
        if (gen != ttsGeneration.get()) {
            // Ignore stale callbacks from previous/flushed generations so counter never desyncs.
            return
        }
        val left = ttsPendingUtterances.decrementAndGet().coerceAtLeast(0)
        if (left == 0) {
            releaseAudioFocus()
            if (_state.value.phase == Phase.SPEAKING) {
                enterListeningAfterTurn()
            }
        }
    }

    private fun enterListeningAfterTurn() {
        engine?.resetUtterance()
        latestPartial = ""
        bufferStartedAtMs = 0L
        updateState {
            it.copy(
                phase = Phase.LISTENING,
                livePartialText = "",
                commitBufferProgress = 0f,
                statusHint = "聆听中..."
            )
        }
        updateNotification("聆听中")
    }

    private fun enqueueTtsSentence(sentence: String) {
        val engineTts = tts ?: return
        if (!ttsReady.get() || sentence.isBlank()) return
        requestTransientDuckAudioFocus()
        val gen = ttsGeneration.get()
        ttsPendingUtterances.incrementAndGet()
        val id = "$gen:u_${System.nanoTime()}"
        val params = Bundle().apply {
            putInt(TextToSpeech.Engine.KEY_PARAM_STREAM, AudioManager.STREAM_VOICE_CALL)
        }
        engineTts.speak(sentence, TextToSpeech.QUEUE_ADD, params, id)
    }

    private fun speakQuickPrompt(text: String) {
        val engineTts = tts ?: return
        if (!ttsReady.get() || text.isBlank()) return
        requestTransientDuckAudioFocus()
        val gen = ttsGeneration.incrementAndGet()
        ttsPendingUtterances.set(1)
        engineTts.speak(text, TextToSpeech.QUEUE_FLUSH, null, "$gen:q_${System.nanoTime()}")
    }

    private fun interruptPlaybackAndUpstream() {
        runCatching { activeSseCall?.cancel() }
        activeSseCall = null
        sentenceChunker.clear()
        ttsGeneration.incrementAndGet()
        ttsPendingUtterances.set(0)
        runCatching { tts?.stop() }
        releaseAudioFocus()
    }

    private fun setupBluetoothAudioIfAvailable() {
        val am = audioManager ?: return
        if (!scoReceiverRegistered) {
            runCatching {
                registerReceiver(scoReceiver, IntentFilter(AudioManager.ACTION_SCO_AUDIO_STATE_UPDATED))
                scoReceiverRegistered = true
            }
        }
        val canConnectBt = Build.VERSION.SDK_INT < Build.VERSION_CODES.S ||
            ContextCompat.checkSelfPermission(this, Manifest.permission.BLUETOOTH_CONNECT) == PackageManager.PERMISSION_GRANTED
        if (!canConnectBt) return
        if (am.isBluetoothScoAvailableOffCall) {
            runCatching {
                am.mode = AudioManager.MODE_IN_COMMUNICATION
                am.startBluetoothSco()
                am.isBluetoothScoOn = true
            }
            // Fallback after 3s if SCO fails to connect
            serviceScope.launch {
                delay(3000)
                if (!_state.value.bluetoothScoActive && _state.value.running) {
                    runCatching {
                        am.isBluetoothScoOn = false
                        am.stopBluetoothSco()
                    }
                }
            }
        }
    }

    private fun teardownBluetoothAudio() {
        val am = audioManager ?: return
        runCatching {
            am.isBluetoothScoOn = false
            am.stopBluetoothSco()
            am.mode = AudioManager.MODE_NORMAL
        }
        if (scoReceiverRegistered) {
            runCatching { unregisterReceiver(scoReceiver) }
            scoReceiverRegistered = false
        }
    }

    private fun requestTransientDuckAudioFocus() {
        val am = audioManager ?: return
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            if (focusRequest == null) {
                focusRequest = AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK)
                    .setAudioAttributes(
                        AudioAttributes.Builder()
                            .setUsage(AudioAttributes.USAGE_ASSISTANT)
                            .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                            .build()
                    )
                    .build()
            }
            focusRequest?.let { runCatching { am.requestAudioFocus(it) } }
        }
    }

    private fun releaseAudioFocus() {
        val am = audioManager ?: return
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            focusRequest?.let { runCatching { am.abandonAudioFocusRequest(it) } }
        }
    }

    private fun stopSessionAndSelf() {
        if (!stopping.compareAndSet(false, true)) return
        initJob?.cancel()
        initJob = null
        recording.set(false)
        cancelRevokeCountdown()
        interruptPlaybackAndUpstream()
        // Stop AudioRecord FIRST to unblock rec.read() immediately before joining the audio thread,
        // preventing native use-after-free when releasing Sherpa-ONNX engine afterwards.
        val rec = audioRecord
        audioRecord = null
        runCatching { rec?.stop() }
        val t = audioThread
        audioThread = null
        runCatching { t?.join(1500) }
        runCatching { rec?.release() }
        runCatching { aec?.release() }
        aec = null
        runCatching { ns?.release() }
        ns = null
        val eng = engine
        engine = null
        runCatching { eng?.release() }
        teardownBluetoothAudio()
        SoundEffectManager.setVoiceCallSuppressed(false)
        AgyChatApp.instance.setVoiceSessionActive(false)
        updateState {
            it.copy(
                running = false,
                phase = Phase.IDLE,
                livePartialText = "",
                commitBufferProgress = 0f,
                bluetoothScoActive = false,
                revokeCountdownMs = 0L,
                statusHint = "已结束通话"
            )
        }
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    override fun onDestroy() {
        stopSessionAndSelf()
        runCatching { tts?.shutdown() }
        tts = null
        serviceScope.cancel()
        super.onDestroy()
    }

    private fun hasRecordAudioPermission(): Boolean =
        ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED

    private fun appendEntry(role: String, text: String) {
        updateState { st ->
            val list = (st.entries + TranscriptEntry(UUID.randomUUID().toString(), role, text)).takeLast(40)
            st.copy(entries = list)
        }
    }

    private fun upsertAssistantEntry(id: String, text: String) {
        updateState { st ->
            val idx = st.entries.indexOfLast { it.id == id }
            val next = if (idx >= 0) {
                st.entries.toMutableList().apply { this[idx] = this[idx].copy(text = text) }
            } else {
                (st.entries + TranscriptEntry(id, "assistant", text)).takeLast(40)
            }
            st.copy(entries = next)
        }
    }

    private fun updateState(transform: (UiState) -> UiState) {
        _state.update(transform)
    }

    private fun ensureNotifChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val nm = getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
            if (nm.getNotificationChannel(CHANNEL_ID) != null) return
            nm.createNotificationChannel(
                NotificationChannel(
                    CHANNEL_ID,
                    "语音前厅通话",
                    NotificationManager.IMPORTANCE_LOW
                )
            )
        }
    }

    private fun buildNotification(subtitle: String): Notification {
        ensureNotifChannel()
        val openPi = PendingIntent.getActivity(
            this,
            1,
            Intent(this, VoiceCallActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
            },
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        val stopPi = PendingIntent.getService(
            this,
            2,
            Intent(this, VoiceSessionService::class.java).apply { action = ACTION_STOP },
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        val titlePrefix = if (BuildConfig.IS_VOICE_BETA) "[Beta] " else ""
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_terminal)
            .setContentTitle("${titlePrefix}iFlyTerm 语音前厅")
            .setContentText(subtitle)
            .setOngoing(true)
            .setContentIntent(openPi)
            .addAction(0, "挂断", stopPi)
            .build()
    }

    private fun updateNotification(subtitle: String) {
        val nm = getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
        runCatching { nm.notify(NOTIF_ID, buildNotification(subtitle)) }
    }
}
