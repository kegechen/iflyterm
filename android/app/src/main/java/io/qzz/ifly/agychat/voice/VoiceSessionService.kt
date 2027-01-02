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
import android.media.AudioDeviceCallback
import android.media.AudioDeviceInfo
import android.media.AudioFormat
import android.media.AudioFocusRequest
import android.media.AudioManager
import android.media.AudioRecord
import android.media.AudioTrack
import android.media.MediaCodec
import android.media.MediaDataSource
import android.media.MediaExtractor
import android.media.MediaFormat
import android.media.MediaMetadata
import android.media.MediaPlayer
import android.media.MediaRecorder
import android.media.session.MediaSession
import android.media.session.PlaybackState
import android.view.KeyEvent
import android.media.audiofx.AcousticEchoCanceler
import android.media.audiofx.NoiseSuppressor
import android.media.audiofx.Visualizer
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.speech.tts.TextToSpeech
import android.speech.tts.UtteranceProgressListener
import androidx.core.app.NotificationCompat
import androidx.core.content.ContextCompat
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.BuildConfig
import io.qzz.ifly.agychat.MainActivity
import io.qzz.ifly.agychat.R
import io.qzz.ifly.agychat.data.DiagLogStore
import io.qzz.ifly.agychat.data.SoundEffectManager
import io.qzz.ifly.agychat.data.VoiceBehaviorOverrides
import io.qzz.ifly.agychat.data.VoiceChatStreamListener
import io.qzz.ifly.agychat.data.VoiceDraftUpdatedEvent
import io.qzz.ifly.agychat.data.VoiceFocusStateEvent
import io.qzz.ifly.agychat.data.VoiceMainReplyEvent
import io.qzz.ifly.agychat.data.VoicePendingDispatch
import io.qzz.ifly.agychat.data.VoicePendingRuleChange
import io.qzz.ifly.agychat.data.VoicePushEventListener
import io.qzz.ifly.agychat.data.VoiceRuleApiResult
import io.qzz.ifly.agychat.data.VoiceRuleChangeResolvedEvent
import io.qzz.ifly.agychat.data.VoiceRuleJsonParser
import io.qzz.ifly.agychat.data.VoiceRulesUpdatedEvent
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancel
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.getAndUpdate
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withPermit
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import okhttp3.Call
import java.io.File
import java.nio.ByteOrder
import java.util.Locale
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference

/**
 * Foreground microphone service powering hands-free / walking / direct-call voice sessions.
 *
 * Key invariants:
 * - Started ONLY from foreground UI after RECORD_AUDIO permission is granted (Android 15 compliant).
 * - Keeps AgyChatApp bridge alive during screen-off via setVoiceSessionActive(true).
 * - Suppresses SoundEffectManager during active calls to prevent AudioFocus collisions.
 * - Uses 3-layer anti-early-send EOU + Barge-in interruption + 4s-pinged SSE + turn_id retry.
 * - Natural speech playback powered by Microsoft Edge Neural TTS via PC server (/api/voice/tts)
 *   with pipelined sentence pre-fetching, instant Barge-in stop, and Android TTS fallback.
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
        HANGING_UP,
        PAUSED,
        ERROR
    }

    enum class AudioOutputRoute {
        BLUETOOTH,
        WIRED,
        SPEAKER,
        EARPIECE
    }

    enum class AudioInputRoute {
        BLUETOOTH,
        WIRED,
        PHONE_MIC
    }

    data class TranscriptEntry(
        val id: String,
        val role: String, // "user" | "assistant" | "system"
        val text: String,
        val timestampMs: Long = System.currentTimeMillis(),
        val isGreeting: Boolean = false
    )

    data class UiState(
        val running: Boolean = false,
        val phase: Phase = Phase.IDLE,
        val mode: String = "brainstorm", // "brainstorm" | "handsfree"
        val assistantName: String = VoiceModelPluginStore.DEFAULT_ASSISTANT_NAME,
        val ttsVoiceLabel: String = "女声·晓晓",
        val boundHostId: String = "",
        val focusConvId: String = "",
        val focusWtPid: Long = 0L,
        val focusTitle: String = "",
        val focusState: VoiceFocusStateEvent? = null,
        val voiceSessionId: String = "",
        val startedAtMs: Long = 0L,
        val speakerOn: Boolean = true,
        val micMuted: Boolean = false,
        val mutedSpeechHintVisible: Boolean = false,
        val micLevel: Float = 0f,
        val livePartialText: String = "",
        val statusHint: String = "未启动",
        val commitBufferProgress: Float = 0f, // 0..1 during 1.8s anti-early-send countdown
        val bluetoothScoActive: Boolean = false,
        val bluetoothA2dpMode: Boolean = false,
        val freeThinkingMode: Boolean = true,
        val pttHolding: Boolean = false,
        val bargeInEnabled: Boolean = true,
        val bargeInSensitivity: VoiceBargeInConfig.BargeInSensitivity = VoiceBargeInConfig.BargeInSensitivity.DEFAULT,
        val voiceprintActive: Boolean = false,
        val lastNoiseOrSpeakerRejectedAtMs: Long = 0L,
        val lastGrayZoneHintAtMs: Long = 0L,
        val speakerFilterActive: Boolean = false,
        val speakerFilterSessionBypassed: Boolean = false,
        val speakerIgnoredEventSeq: Long = 0L,
        val lastSpeakerIgnoredAtMs: Long = 0L,
        val consecutiveSpeakerIgnoreCount: Int = 0,
        val sseReconnecting: Boolean = false,
        val offlineFallbackActive: Boolean = false,
        val draftUndoAvailable: Boolean = false,
        val audioOutputRoute: AudioOutputRoute = AudioOutputRoute.SPEAKER,
        val audioInputRoute: AudioInputRoute = AudioInputRoute.PHONE_MIC,
        val bluetoothHeadsetAvailable: Boolean = false,
        val bluetoothHeadsetName: String = "",
        val wiredHeadsetAvailable: Boolean = false,
        val wiredHeadsetHasMic: Boolean = false,
        val entries: List<TranscriptEntry> = emptyList(),
        val pendingDispatch: VoicePendingDispatch? = null,
        val pendingRuleChange: VoicePendingRuleChange? = null,
        val ruleChangeSubmitting: Boolean = false,
        val revokeCountdownMs: Long = 0L,
        val lastFailedTurnText: String = "",
        val lastFailedTurnId: String = "",
        val handoffDraftSeq: Long = 0L,
        val handoffDraftHostId: String = "",
        val handoffDraftHostEpoch: Long = 0L,
        val handoffDraftConvId: String = "",
        val handoffDraftPid: Long = 0L,
        val handoffDraftText: String = ""
    )

    private data class TtsQueueItem(
        val gen: Long,
        val text: String,
        val voiceId: String,
        val audioDeferred: Deferred<ByteArray?>,
        val activeCall: AtomicReference<Call?>,
        val perf: VoiceTurnPerfTracker? = null,
        val isFirstSentence: Boolean = false
    )

    private data class UtterancePerfSnapshot(
        val captureStartMono: Long,
        val captureEndMono: Long,
        val asrStartMono: Long,
        val asrEndMono: Long,
        val asrCpuMs: Long,
        val asrFinalizeMs: Long,
        val commitMono: Long
    )

    companion object {
        private const val CHANNEL_ID = "iflyterm_voice_session"
        private const val NOTIF_ID = 4901

        const val ACTION_START = "io.qzz.ifly.agychat.voice.START"
        const val ACTION_STOP = "io.qzz.ifly.agychat.voice.STOP"
        const val ACTION_TOGGLE_PAUSE = "io.qzz.ifly.agychat.voice.TOGGLE_PAUSE"
        const val ACTION_UNMUTE_MIC = "io.qzz.ifly.agychat.voice.UNMUTE_MIC"
        const val ACTION_TOGGLE_SPEAKER = "io.qzz.ifly.agychat.voice.TOGGLE_SPEAKER"
        const val ACTION_SET_AUDIO_OUTPUT = "io.qzz.ifly.agychat.voice.SET_AUDIO_OUTPUT"
        const val ACTION_SET_AUDIO_INPUT = "io.qzz.ifly.agychat.voice.SET_AUDIO_INPUT"
        const val ACTION_SEND_NOW = "io.qzz.ifly.agychat.voice.SEND_NOW"
        const val ACTION_REFRESH_PREFS = "io.qzz.ifly.agychat.voice.REFRESH_PREFS"
        const val ACTION_CONFIRM_DISPATCH = "io.qzz.ifly.agychat.voice.CONFIRM_DISPATCH"
        const val ACTION_CANCEL_DISPATCH = "io.qzz.ifly.agychat.voice.CANCEL_DISPATCH"
        const val ACTION_CONFIRM_RULE_CHANGE = "io.qzz.ifly.agychat.voice.CONFIRM_RULE_CHANGE"
        const val ACTION_CANCEL_RULE_CHANGE = "io.qzz.ifly.agychat.voice.CANCEL_RULE_CHANGE"
        const val ACTION_SYNC_BEHAVIOR_OVERRIDES = "io.qzz.ifly.agychat.voice.SYNC_BEHAVIOR_OVERRIDES"
        const val ACTION_RETRY_FAILED_TURN = "io.qzz.ifly.agychat.voice.RETRY_FAILED"
        const val ACTION_HARDWARE_DOUBLE_TAP = "io.qzz.ifly.agychat.voice.HW_DOUBLE_TAP"
        const val ACTION_ANNOUNCE_EVENT = "io.qzz.ifly.agychat.voice.ANNOUNCE_EVENT"
        const val ACTION_PTT_HOLD_START = "io.qzz.ifly.agychat.voice.PTT_HOLD_START"
        const val ACTION_PTT_HOLD_END = "io.qzz.ifly.agychat.voice.PTT_HOLD_END"
        const val ACTION_SET_BT_A2DP_DECOUPLED = "io.qzz.ifly.agychat.voice.SET_BT_A2DP"
        const val ACTION_SET_FREE_THINKING_MODE = "io.qzz.ifly.agychat.voice.SET_FREE_THINKING"
        const val ACTION_PAUSE_DISPATCH_COUNTDOWN = "io.qzz.ifly.agychat.voice.PAUSE_DISPATCH_COUNTDOWN"
        const val ACTION_UPDATE_DISPATCH_PROMPT = "io.qzz.ifly.agychat.voice.UPDATE_DISPATCH_PROMPT"
        const val ACTION_SAVE_DISPATCH_TO_DRAFT = "io.qzz.ifly.agychat.voice.SAVE_DISPATCH_TO_DRAFT"
        const val ACTION_TOGGLE_SPEAKER_FILTER_BYPASS = "io.qzz.ifly.agychat.voice.TOGGLE_SPEAKER_FILTER_BYPASS"
        const val EXTRA_ENABLED = "enabled"
        const val EXTRA_BYPASS = "bypass"
        const val EXTRA_PROMPT_TEXT = "prompt_text"
        const val EXTRA_RULE_CHANGE_ID = "rule_change_id"
        const val EXTRA_PROACTIVE_IDLE_SEC = "proactive_idle_sec"
        const val EXTRA_PROACTIVE_ENABLED = "proactive_enabled"
        const val EXTRA_MODE = "mode"
        const val EXTRA_HOST_ID = "host_id"
        const val EXTRA_HOST_EPOCH = "host_epoch"
        const val EXTRA_FOCUS_CONV_ID = "focus_conv_id"
        const val EXTRA_FOCUS_WT_PID = "focus_wt_pid"
        const val EXTRA_FOCUS_TITLE = "focus_title"
        const val EXTRA_ENQUEUE_IF_BUSY = "enqueue_if_busy"
        const val EXTRA_ANNOUNCE_TEXT = "announce_text"
        const val EXTRA_ANNOUNCE_EVENT_TYPE = "announce_event_type"
        const val EXTRA_AUDIO_ROUTE = "audio_route"
        const val ROUTE_BLUETOOTH = "bluetooth"
        const val ROUTE_WIRED = "wired"
        const val ROUTE_SPEAKER = "speaker"
        const val ROUTE_EARPIECE = "earpiece"
        const val ROUTE_PHONE_MIC = "phone_mic"
        private const val PLAYBACK_ENVELOPE_BUCKET_MS = 33
        private const val BARGE_IN_PREROLL_FRAMES = 10 // 10 * 40ms = 400ms pre-roll
        private const val SPEAKER_AEC_CONVERGENCE_MS = 400L
        private const val IDLE_AUTO_STOP_MS = 15L * 60_000L // auto-hangup after 15m of zero speech/activity when mic is active
        private const val IDLE_AUTO_STOP_MUTED_MS = 60L * 60_000L // extend to 60m in muted listen-only mode (resets on every incoming push)

        // Soft-mute speech attempt detection & anti-nagging reminder constants (local VAD-only, zero ASR/upload)
        private const val MUTED_SPEECH_PROMPT_TEXT = "你没开麦克风，请打开麦克风交流。"
        private const val MUTED_SPEECH_BANNER_HINT = "你没开麦克风，请打开麦克风交流"
        private const val MUTED_SPEECH_REQUIRED_FRAMES_PRIVATE = 13 // ~520ms @ 40ms
        private const val MUTED_SPEECH_REQUIRED_FRAMES_SPEAKER = 15 // ~600ms @ 40ms
        private const val MUTED_SPEECH_MIN_LEVEL_PRIVATE = 0.14f
        private const val MUTED_SPEECH_MIN_LEVEL_SPEAKER = 0.24f
        private const val MUTED_SPEECH_VOICE_COOLDOWN_MS = 30_000L
        private const val MUTED_SPEECH_UI_COOLDOWN_MS = 6_000L
        private const val MUTED_SPEECH_MAX_VOICE_REMINDERS_PER_MUTE = 2
        private const val MUTED_SPEECH_BANNER_AUTO_HIDE_MS = 10_000L

        private val _state = MutableStateFlow(UiState())
        val state: StateFlow<UiState> = _state
        private val handoffDraftSeqCounter = AtomicLong(0L)
        private val speakerIgnoredEventSeqCounter = AtomicLong(0L)
        private val hasOfflineRecordedDraft = AtomicBoolean(false)
        private val announceDedupLock = Any()
        private var lastAnnouncedKey: String = ""
        private var lastAnnouncedAtMs: Long = 0L

        fun announceBoundSessionEvent(
            context: Context,
            hostId: String,
            wtPid: Long,
            conversationId: String,
            event: String,
            title: String = "",
            stateReason: String = ""
        ) {
            val st = _state.value
            if (!st.running) return
            if (st.boundHostId.isBlank() || hostId != st.boundHostId) return
            val matchPid = st.focusWtPid > 0L && wtPid > 0L && st.focusWtPid == wtPid
            val matchConv = st.focusConvId.isNotBlank() && conversationId.isNotBlank() && st.focusConvId == conversationId
            if (!matchPid && !matchConv) return

            val key = "$hostId:$wtPid:$conversationId:$event"
            val now = System.currentTimeMillis()
            synchronized(announceDedupLock) {
                if (key == lastAnnouncedKey && now - lastAnnouncedAtMs < 15_000L) return
                lastAnnouncedKey = key
                lastAnnouncedAtMs = now
            }

            val cleanReason = stateReason.replace(Regex("\\s+"), " ").trim()
            val spoken = when (event) {
                "completed" -> "当前会话刚刚完成了这一轮任务，随时可以问我结果。"
                "needs_review" -> if (cleanReason.isNotBlank()) {
                    "当前会话需要你确认，原因是：${cleanReason.take(36)}。"
                } else {
                    "当前会话正在等你确认，需要我帮你看看吗？"
                }
                "error" -> "当前会话执行遇到了一点异常，需要我帮你查一下吗？"
                else -> return
            }
            sendCommand(context, ACTION_ANNOUNCE_EVENT) {
                putExtra(EXTRA_ANNOUNCE_TEXT, spoken)
                putExtra(EXTRA_FOCUS_WT_PID, wtPid)
                putExtra(EXTRA_FOCUS_CONV_ID, conversationId)
                putExtra(EXTRA_ANNOUNCE_EVENT_TYPE, event)
            }
        }

        // High-frequency local microphone level channel (0f..1f) strictly decoupled from PC turns.
        private val liveMicLevelBits = AtomicInteger(0)
        private val liveMicLevelAtMs = AtomicLong(0L)

        // High-frequency TTS playback output level channel (0f..1f) driven by real playback audio.
        private val livePlaybackLevelBits = AtomicInteger(0)
        private val livePlaybackLevelAtMs = AtomicLong(0L)

        fun peekLiveMicLevel(): Float {
            val ts = liveMicLevelAtMs.get()
            if (ts <= 0L || System.currentTimeMillis() - ts > 320L) return 0f
            val v = java.lang.Float.intBitsToFloat(liveMicLevelBits.get())
            return if (v.isFinite()) v.coerceIn(0f, 1f) else 0f
        }

        private fun publishLiveMicLevel(level: Float) {
            val clamped = if (level.isFinite()) level.coerceIn(0f, 1f) else 0f
            liveMicLevelBits.set(java.lang.Float.floatToRawIntBits(clamped))
            liveMicLevelAtMs.set(if (clamped > 0f) System.currentTimeMillis() else 0L)
        }

        fun peekLivePlaybackLevel(): Float {
            val ts = livePlaybackLevelAtMs.get()
            if (ts <= 0L || System.currentTimeMillis() - ts > 350L) return 0f
            val v = java.lang.Float.intBitsToFloat(livePlaybackLevelBits.get())
            return if (v.isFinite()) v.coerceIn(0f, 1f) else 0f
        }

        private fun publishLivePlaybackLevel(level: Float) {
            val clamped = if (level.isFinite()) level.coerceIn(0f, 1f) else 0f
            livePlaybackLevelBits.set(java.lang.Float.floatToRawIntBits(clamped))
            livePlaybackLevelAtMs.set(if (clamped > 0f) System.currentTimeMillis() else 0L)
        }

        private fun normalizeAudioRmsPeak(rms: Float, peak: Float): Float =
            VoiceWave2Logic.normalizeAudioRmsPeak(rms, peak)

        fun isRunning(): Boolean = _state.value.running

        fun syncBehaviorOverridesIfActive(
            context: Context,
            hostId: String,
            overrides: VoiceBehaviorOverrides
        ) {
            val st = _state.value
            if (!st.running) return
            val cleanHostId = hostId.trim()
            if (cleanHostId.isEmpty() || st.boundHostId != cleanHostId) return
            sendCommand(context, ACTION_SYNC_BEHAVIOR_OVERRIDES) {
                putExtra(EXTRA_HOST_ID, cleanHostId)
                putExtra(EXTRA_PROACTIVE_IDLE_SEC, overrides.proactivePushIdleSec)
                putExtra(EXTRA_PROACTIVE_ENABLED, overrides.proactivePushEnabled)
            }
        }

        fun sendCommand(context: Context, action: String, extras: (Intent.() -> Unit)? = null) {
            if (action == ACTION_START) {
                val micGranted = ContextCompat.checkSelfPermission(
                    context,
                    Manifest.permission.RECORD_AUDIO
                ) == PackageManager.PERMISSION_GRANTED
                if (!micGranted) {
                    publishLiveMicLevel(0f)
                    _state.update {
                        it.copy(
                            running = false,
                            phase = Phase.ERROR,
                            micLevel = 0f,
                            statusHint = "缺少麦克风权限，无法启动语音通话"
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
                runCatching { ContextCompat.startForegroundService(context, intent) }
                    .onFailure { DiagLogStore.log("Voice", "startForegroundService($action) failed: ${it.message}") }
            } else if (_state.value.running) {
                runCatching { context.startService(intent) }
                    .onFailure { DiagLogStore.log("Voice", "startService($action) ignored: ${it.message}") }
            }
        }
    }

    private val serviceScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var initJob: Job? = null
    private var identitySyncJob: Job? = null
    private var ttsWorkerJob: Job? = null
    @Volatile
    private var engine: VoicePluginEngine? = null
    @Volatile
    private var audioRecord: AudioRecord? = null
    private var aec: AcousticEchoCanceler? = null
    private var ns: NoiseSuppressor? = null
    @Volatile
    private var audioThread: Thread? = null
    private val recording = AtomicBoolean(false)
    private val stopping = AtomicBoolean(false)
    private val hangingUp = AtomicBoolean(false)
    private var hangupWatchdogJob: Job? = null
    private var idleWatchdogJob: Job? = null
    private val mutedBannerHideJobRef = AtomicReference<Job?>(null)
    @Volatile
    private var pendingCancelSyncJob: Job? = null
    @Volatile
    private var lastVoiceActivityAtMs: Long = 0L

    @Volatile
    private var remindedPendingDispatchId: String = ""
    @Volatile
    private var lastSyncedVoiceId: String = ""
    private var lastSyncedEngineMode: String = ""
    @Volatile
    private var autoBargeInEnabled: Boolean = true
    @Volatile
    private var bargeInSensitivity: String = VoiceModelPluginStore.BARGE_IN_SENS_BALANCED
    @Volatile
    private var voiceprintEnabledFlag: Boolean = true
    @Volatile
    private var speakerFilterEnabledFlag: Boolean = false
    @Volatile
    private var speakerIgnoreToneEnabledFlag: Boolean = false
    @Volatile
    private var drivingBlindModeFlag: Boolean = false
    @Volatile
    private var svEngine: SpeakerVerifyEngine? = null
    @Volatile
    private var ownerVoiceprintProfile: VoiceprintMatcher.OwnerVoiceprintProfile? = null
    private val bargeInGate = BargeInGate()
    private val listeningFilter = ListeningSpeakerFilter()
    private val ignoreTonePlayer = SpeakerIgnoreTonePlayer()
    private val svRingBuffer = SpscFloatRingBuffer(32_000)
    private val speakingTurnGen = AtomicLong(0L)
    private val svWakeLock = Object()
    private val svPending = AtomicBoolean(false)
    @Volatile
    private var svWorkerRunning: Boolean = false
    private var svWorkerThread: Thread? = null
    private var svReloadJob: Job? = null
    private val svPendingRequest = AtomicReference<SvVerifyRequest?>(null)
    private val listeningSvQueue =
        ListeningSpeakerFilter.SingleSlotSvRequestQueue<ListeningSpeakerFilter.ListeningSvRequest> {
            it.complete()
        }
    private val svLastTriggerAtMs = AtomicLong(0L)

    private data class SvVerifyRequest(
        val turnGen: Long,
        val effectiveSnrDb: Float,
        val profile: VoiceBargeInConfig.BargeInProfile,
        val sensitivity: VoiceBargeInConfig.BargeInSensitivity
    )

    /**
     * Reusable single-instance `MODE_STATIC` AudioTrack playing a gentle 75ms low-pitched tone
     * strictly on `USAGE_VOICE_COMMUNICATION + CONTENT_TYPE_SONIFICATION` without AudioFocus so
     * hardware VoIP AEC cancels it cleanly and never self-triggers VAD/ASR.
     */
    private class SpeakerIgnoreTonePlayer {
        private val lock = Any()
        private var track: AudioTrack? = null
        private var released = false

        private fun buildPcm16Tone(): ShortArray {
            val sampleRate = ListeningSpeakerFilter.SAMPLE_RATE_HZ
            val totalSamples = ((sampleRate * ListeningSpeakerFilter.IGNORE_TONE_DURATION_MS) / 1000)
                .coerceAtLeast(160)
            val fadeSamples = (sampleRate * 12) / 1000
            val gain = ListeningSpeakerFilter.IGNORE_TONE_GAIN.toDouble()
            val pcm = ShortArray(totalSamples)
            var phase = 0.0
            for (i in 0 until totalSamples) {
                val progress = i.toDouble() / totalSamples.toDouble()
                val freqHz = 330.0 - 55.0 * progress
                phase += 2.0 * kotlin.math.PI * freqHz / sampleRate.toDouble()
                val env = when {
                    i < fadeSamples ->
                        0.5 * (1.0 - kotlin.math.cos(kotlin.math.PI * i.toDouble() / fadeSamples.toDouble()))
                    i >= totalSamples - fadeSamples -> {
                        val rem = (totalSamples - 1 - i).coerceAtLeast(0)
                        0.5 * (1.0 - kotlin.math.cos(kotlin.math.PI * rem.toDouble() / fadeSamples.toDouble()))
                    }
                    else -> 1.0
                }
                val sample = (kotlin.math.sin(phase) * gain * env * Short.MAX_VALUE.toDouble())
                    .toInt()
                    .coerceIn(Short.MIN_VALUE.toInt(), Short.MAX_VALUE.toInt())
                pcm[i] = sample.toShort()
            }
            return pcm
        }

        private fun ensureTrackLocked(): AudioTrack? {
            if (released) return null
            val existing = track
            if (existing != null && existing.state == AudioTrack.STATE_INITIALIZED) {
                return existing
            }
            if (existing != null) {
                runCatching { existing.release() }
                track = null
            }
            val pcm = buildPcm16Tone()
            val bufBytes = pcm.size * 2
            val created = runCatching {
                AudioTrack.Builder()
                    .setAudioAttributes(
                        AudioAttributes.Builder()
                            .setUsage(AudioAttributes.USAGE_VOICE_COMMUNICATION)
                            .setContentType(AudioAttributes.CONTENT_TYPE_SONIFICATION)
                            .build()
                    )
                    .setAudioFormat(
                        AudioFormat.Builder()
                            .setEncoding(AudioFormat.ENCODING_PCM_16BIT)
                            .setSampleRate(ListeningSpeakerFilter.SAMPLE_RATE_HZ)
                            .setChannelMask(AudioFormat.CHANNEL_OUT_MONO)
                            .build()
                    )
                    .setBufferSizeInBytes(bufBytes)
                    .setTransferMode(AudioTrack.MODE_STATIC)
                    .build()
            }.getOrNull() ?: return null
            if (created.state != AudioTrack.STATE_INITIALIZED) {
                runCatching { created.release() }
                return null
            }
            val written = runCatching { created.write(pcm, 0, pcm.size) }.getOrDefault(-1)
            if (written <= 0) {
                runCatching { created.release() }
                return null
            }
            track = created
            return created
        }

        fun resetForNewCall() {
            synchronized(lock) {
                released = false
            }
        }

        fun playAsync(scope: CoroutineScope) {
            scope.launch(Dispatchers.IO) {
                synchronized(lock) {
                    val t = ensureTrackLocked() ?: return@launch
                    runCatching {
                        if (t.playState != AudioTrack.PLAYSTATE_STOPPED) {
                            t.stop()
                        }
                        t.reloadStaticData()
                        t.play()
                    }
                }
            }
        }

        fun release() {
            synchronized(lock) {
                released = true
                val t = track
                track = null
                if (t != null) {
                    runCatching {
                        if (t.playState != AudioTrack.PLAYSTATE_STOPPED) {
                            t.stop()
                        }
                    }
                    runCatching { t.release() }
                }
            }
        }
    }

    private val svResetPending = AtomicBoolean(false)
    private val svEngineLock = Any()
    private val svLifecycleLock = Any()

    private fun currentVoiceprintActivation(): ListeningSpeakerFilter.VoiceprintActivationState {
        return ListeningSpeakerFilter.computeActivationState(
            supportedInBuild = VoicePluginProvider.isSupportedInBuild(),
            autoBargeInEnabled = autoBargeInEnabled,
            voiceprintBargeInEnabled = voiceprintEnabledFlag,
            voiceprintSpeakerFilterEnabled = speakerFilterEnabledFlag,
            hasEnrolledProfile = ownerVoiceprintProfile != null,
            svEngineReady = svEngine != null,
            speakerFilterSessionBypassed = listeningFilter.isSessionBypassed(),
            circuitBroken = listeningFilter.circuitBreaker.isBroken()
        )
    }

    private fun isVoiceprintGuardActiveNow(): Boolean =
        currentVoiceprintActivation().bargeInVoiceprintActive

    private fun isListeningSpeakerFilterActiveNow(): Boolean =
        currentVoiceprintActivation().speakerFilterActive

    private fun syncBargeInGuardUiState() {
        val en = autoBargeInEnabled
        val sens = VoiceBargeInConfig.BargeInSensitivity.fromPref(bargeInSensitivity)
        val act = currentVoiceprintActivation()
        val bypassed = listeningFilter.isSessionBypassed()
        updateState {
            it.copy(
                bargeInEnabled = en,
                bargeInSensitivity = sens,
                voiceprintActive = act.bargeInVoiceprintActive,
                speakerFilterActive = act.speakerFilterActive,
                speakerFilterSessionBypassed = bypassed
            )
        }
    }

    private fun resolveCurrentBargeInRoute(): VoiceBargeInConfig.BargeInAudioRoute {
        val st = _state.value
        return VoiceBargeInConfig.resolveAudioRoute(
            outputRouteName = st.audioOutputRoute.name,
            btA2dpDecoupled = st.bluetoothA2dpMode,
            drivingMode = drivingBlindModeFlag,
            hardwareAecActive = isHardwareAecActive(),
            speakerOn = st.speakerOn,
            bluetoothScoActive = st.bluetoothScoActive
        )
    }

    private fun handleListeningSvRequest(
        req: ListeningSpeakerFilter.ListeningSvRequest,
        scratchBuf: FloatArray
    ) {
        try {
            if (!svWorkerRunning || stopping.get() || hangingUp.get()) return
            if (!ListeningSpeakerFilter.isListeningEpochStillValid(
                    requestEpoch = req.epoch,
                    currentUtteranceEpoch = utteranceEpoch.get(),
                    pendingCommitEpoch = pendingCommitEpoch.get()
                )
            ) {
                return
            }
            val commitInFlight = pendingCommitEpoch.get() == req.epoch
            val curPhase = _state.value.phase
            if (!commitInFlight && curPhase != Phase.LISTENING && curPhase != Phase.BUFFERING_SEND) {
                return
            }
            if (!isListeningSpeakerFilterActiveNow()) {
                return
            }
            val engSv = svEngine ?: return
            val ownerProf = ownerVoiceprintProfile ?: return

            if (req.slot.verdictRef.get()?.verdict == ListeningSpeakerFilter.Verdict.OWNER_CONFIRMED) {
                return
            }

            val copied = ListeningSpeakerFilter.readWindowForListening(
                svRingBuffer = svRingBuffer,
                scratchBuf = scratchBuf,
                avgSnrDb = req.avgSnrDb
            )
            if (copied < ListeningSpeakerFilter.MIN_VERIFY_SAMPLES) {
                return
            }

            val startedNs = System.nanoTime()
            val emb = try {
                val windowSlice = if (copied == scratchBuf.size) scratchBuf else scratchBuf.copyOf(copied)
                try {
                    runCatching {
                        engSv.extractEmbedding(windowSlice, ListeningSpeakerFilter.SAMPLE_RATE_HZ)
                    }.getOrNull()
                } finally {
                    if (windowSlice !== scratchBuf) java.util.Arrays.fill(windowSlice, 0f)
                }
            } finally {
                java.util.Arrays.fill(scratchBuf, 0, copied, 0f)
            }
            val costMs = (System.nanoTime() - startedNs) / 1_000_000L

            val wasBroken = listeningFilter.circuitBreaker.isBroken()
            val nowBroken = listeningFilter.circuitBreaker.record(embeddingPresent = emb != null, costMs = costMs)
            if (emb == null || costMs > ListeningSpeakerFilter.SV_TIMEOUT_THRESHOLD_MS) {
                DiagLogStore.log(
                    "Voice",
                    "listening sv slow/fail epoch=${req.epoch} cost=${costMs}ms embNull=${emb == null} streak=${listeningFilter.circuitBreaker.consecutiveFailureStreak()}"
                )
            }
            if (nowBroken) {
                if (!wasBroken) {
                    DiagLogStore.log("Voice", "sv circuit breaker tripped -> Fail-Open & sync speakerFilterActive=false")
                    syncBargeInGuardUiState()
                }
                return
            }
            if (emb == null) {
                listeningFilter.evaluateListeningEmbedding(
                    request = req,
                    probeEmbedding = null,
                    profile = ownerProf
                )
                return
            }

            if (!ListeningSpeakerFilter.isListeningEpochStillValid(
                    requestEpoch = req.epoch,
                    currentUtteranceEpoch = utteranceEpoch.get(),
                    pendingCommitEpoch = pendingCommitEpoch.get()
                )
            ) {
                return
            }

            val verdict = listeningFilter.evaluateListeningEmbedding(
                request = req,
                probeEmbedding = emb,
                profile = ownerProf
            )
            DiagLogStore.log(
                "Voice",
                "listening sv epoch=${req.epoch} verdict=${verdict.verdict} score=${if (verdict.score.isFinite()) String.format(Locale.US, "%.2f", verdict.score) else "NaN"} snr=${if (req.avgSnrDb.isFinite()) String.format(Locale.US, "%.1f", req.avgSnrDb) else "NaN"}dB speechMs=${req.speechMs} cost=${costMs}ms"
            )
        } catch (t: Throwable) {
            DiagLogStore.log(
                "Voice",
                "listening sv err epoch=${req.epoch}: ${t.javaClass.simpleName}:${t.message?.take(80)}"
            )
        } finally {
            req.complete()
        }
    }

    private fun startSvWorkerIfNeeded() {
        synchronized(svWakeLock) {
            if (svWorkerRunning && svWorkerThread?.isAlive == true) return
            svWorkerRunning = true
            val th = Thread({
                val scratchBuf = FloatArray(24_000) // up to 1.5s @ 16kHz, reused zero-alloc
                var lowSnrHits = 0
                var lastLowSnrTurnGen = -1L
                try {
                    while (svWorkerRunning) {
                        synchronized(svWakeLock) {
                            while (svWorkerRunning && !svPending.getAndSet(false)) {
                                try {
                                    svWakeLock.wait(1000L)
                                } catch (_: InterruptedException) {
                                    break
                                }
                            }
                        }
                        if (!svWorkerRunning) break

                        // 1. Process LISTENING speaker-filter request first (bounded commit waiter may be waiting).
                        val listeningReq = listeningSvQueue.poll()
                        if (listeningReq != null) {
                            handleListeningSvRequest(listeningReq, scratchBuf)
                        }

                        // 2. Process SPEAKING barge-in voiceprint request (serialized on same SV thread).
                        val req = svPendingRequest.getAndSet(null) ?: continue
                        if (req.turnGen != speakingTurnGen.get() ||
                            _state.value.phase != Phase.SPEAKING ||
                            !isVoiceprintGuardActiveNow()
                        ) {
                            continue
                        }
                        val engSv = svEngine ?: continue
                        val ownerProf = ownerVoiceprintProfile ?: continue
                        if (lastLowSnrTurnGen != req.turnGen) {
                            lowSnrHits = 0
                            lastLowSnrTurnGen = req.turnGen
                        }
                        val wantMs = if (req.effectiveSnrDb < 15.0f) 1200 else req.profile.voiceprintWindowMs
                        val wantSamples = ((wantMs * VoiceBargeInConfig.SAMPLE_RATE_HZ) / 1000)
                            .coerceIn(6_400, scratchBuf.size)
                        val avail = svRingBuffer.availableSamples()
                        val copyLen = if (avail >= wantSamples) wantSamples else avail
                        if (copyLen < 6_400) continue
                        val copied = svRingBuffer.copyLatestWindow(scratchBuf, copyLen)
                        if (copied < 6_400) continue

                        val startedNs = System.nanoTime()
                        val emb = try {
                            val windowSlice = if (copied == scratchBuf.size) scratchBuf else scratchBuf.copyOf(copied)
                            try {
                                engSv.extractEmbedding(windowSlice, VoiceBargeInConfig.SAMPLE_RATE_HZ)
                            } finally {
                                if (windowSlice !== scratchBuf) java.util.Arrays.fill(windowSlice, 0f)
                            }
                        } finally {
                            java.util.Arrays.fill(scratchBuf, 0, copied, 0f)
                        }
                        val costMs = (System.nanoTime() - startedNs) / 1_000_000L
                        val wasBroken = listeningFilter.circuitBreaker.isBroken()
                        val nowBroken = listeningFilter.circuitBreaker.record(embeddingPresent = emb != null, costMs = costMs)
                        if (emb == null || costMs > ListeningSpeakerFilter.SV_TIMEOUT_THRESHOLD_MS) {
                            DiagLogStore.log(
                                "Voice",
                                "sv slow/fail cost=${costMs}ms embNull=${emb == null} streak=${listeningFilter.circuitBreaker.consecutiveFailureStreak()}"
                            )
                        }
                        if (nowBroken) {
                            if (!wasBroken) {
                                DiagLogStore.log("Voice", "sv circuit breaker tripped -> fallback to hardened acoustic gate")
                                syncBargeInGuardUiState()
                            }
                            continue
                        }
                        if (emb == null) continue

                        // Discard stale inference if playback ended or switched turn during compute.
                        if (req.turnGen != speakingTurnGen.get() || _state.value.phase != Phase.SPEAKING) {
                            continue
                        }

                        val match = VoiceprintMatcher.evaluateMatch(
                            probe = emb,
                            profile = ownerProf,
                            snrDb = req.effectiveSnrDb,
                            sensitivity = req.sensitivity,
                            consecutiveLowSnrHits = lowSnrHits
                        )
                        val nowMs = System.currentTimeMillis()
                        when (match.outcome) {
                            VoiceprintMatcher.MatchOutcome.MATCHED -> {
                                lowSnrHits = 0
                                // Atomically validate turnGen + apply cooldown + arm 4s single-utterance grace inside bargeInLock.
                                val fired = performBargeIn(
                                    source = "auto_voiceprint",
                                    preRoll = emptyList(),
                                    eng = engine,
                                    expectedTurnGen = req.turnGen,
                                    onConfirmedInLock = {
                                        bargeInGate.clearVoiceprintGrayZone()
                                        listeningFilter.onOwnerBargeInConfirmed(nowMs)
                                        bargeInGate.onAutoBargeInFired(nowMs, req.profile)
                                    }
                                )
                                if (fired) {
                                    DiagLogStore.log(
                                        "Voice",
                                        "sv matched score=${String.format(Locale.US, "%.2f", match.score)} thresh=${String.format(Locale.US, "%.2f", match.effectiveThreshold)} snr=${String.format(Locale.US, "%.1f", req.effectiveSnrDb)}dB cost=${costMs}ms"
                                    )
                                }
                            }
                            VoiceprintMatcher.MatchOutcome.NEED_SECOND_PASS -> {
                                lowSnrHits++
                            }
                            VoiceprintMatcher.MatchOutcome.REJECTED_GRAY_ZONE -> {
                                lowSnrHits = 0
                                val showAntiLockout = bargeInGate.recordVoiceprintGrayZoneRejection(nowMs)
                                DiagLogStore.log(
                                    "Voice",
                                    "sv gray_zone score=${String.format(Locale.US, "%.2f", match.score)} thresh=${String.format(Locale.US, "%.2f", match.effectiveThreshold)} hint=$showAntiLockout"
                                )
                                updateState {
                                    it.copy(
                                        lastNoiseOrSpeakerRejectedAtMs = nowMs,
                                        lastGrayZoneHintAtMs = if (showAntiLockout) nowMs else it.lastGrayZoneHintAtMs
                                    )
                                }
                            }
                            VoiceprintMatcher.MatchOutcome.REJECTED_OTHER_SPEAKER,
                            VoiceprintMatcher.MatchOutcome.REJECTED_INVALID -> {
                                lowSnrHits = 0
                                bargeInGate.clearVoiceprintGrayZone()
                                DiagLogStore.log(
                                    "Voice",
                                    "sv rejected outcome=${match.outcome} score=${String.format(Locale.US, "%.2f", match.score)} thresh=${String.format(Locale.US, "%.2f", match.effectiveThreshold)}"
                                )
                                updateState { it.copy(lastNoiseOrSpeakerRejectedAtMs = nowMs) }
                            }
                        }
                    }
                } finally {
                    listeningSvQueue.clearAndRelease()
                    svPendingRequest.set(null)
                }
            }, "iflyterm-voice-sv")
            th.isDaemon = true
            th.start()
            svWorkerThread = th
        }
    }

    private fun stopSvWorkerAndReleaseEngine(clearRingBuffer: Boolean = false) {
        synchronized(svLifecycleLock) {
            val th: Thread?
            synchronized(svWakeLock) {
                svWorkerRunning = false
                svPending.set(false)
                svPendingRequest.set(null)
                listeningSvQueue.clearAndRelease()
                th = svWorkerThread
                svWorkerThread = null
                svWakeLock.notifyAll()
            }
            // Release any active utterance slot latch before join so commit gate can never deadlock.
            listeningFilter.activeUtteranceSvSlot.getAndSet(null)?.completeInFlight()
            runCatching { th?.join(800L) }
            listeningSvQueue.clearAndRelease()
            listeningFilter.activeUtteranceSvSlot.getAndSet(null)?.completeInFlight()
            // SPSC producer invariant: only clear ring buffer directly after audio thread has joined;
            // otherwise schedule producer-side reset via svResetPending.
            if (clearRingBuffer) {
                svRingBuffer.clearAndZero()
            } else {
                svResetPending.set(true)
            }
            val old = synchronized(svEngineLock) {
                val prev = svEngine
                svEngine = null
                ownerVoiceprintProfile = null
                prev
            }
            listeningSvQueue.clearAndRelease()
            listeningFilter.activeUtteranceSvSlot.getAndSet(null)?.completeInFlight()
            runCatching { old?.release() }
        }
    }

    private fun reloadSpeakerVerifierAsync() {
        svReloadJob?.cancel()
        svReloadJob = serviceScope.launch(Dispatchers.IO) {
            val supported = VoicePluginProvider.isSupportedInBuild()
            val wantedByPrefs = ListeningSpeakerFilter.computeActivationState(
                supportedInBuild = supported,
                autoBargeInEnabled = autoBargeInEnabled,
                voiceprintBargeInEnabled = voiceprintEnabledFlag,
                voiceprintSpeakerFilterEnabled = speakerFilterEnabledFlag,
                hasEnrolledProfile = true,
                svEngineReady = true,
                speakerFilterSessionBypassed = false,
                circuitBroken = false
            ).svEngineWanted
            val anyEffective = VoiceModelPluginStore.isAnyVoiceprintFeatureEffectivelyActive(this@VoiceSessionService)
            if (!wantedByPrefs || !anyEffective) {
                synchronized(svLifecycleLock) {
                    if (!isActive || stopping.get()) return@launch
                    val stillWantedCheck = ListeningSpeakerFilter.computeActivationState(
                        supportedInBuild = VoicePluginProvider.isSupportedInBuild(),
                        autoBargeInEnabled = autoBargeInEnabled,
                        voiceprintBargeInEnabled = voiceprintEnabledFlag,
                        voiceprintSpeakerFilterEnabled = speakerFilterEnabledFlag,
                        hasEnrolledProfile = true,
                        svEngineReady = true,
                        speakerFilterSessionBypassed = false,
                        circuitBroken = false
                    ).svEngineWanted && VoiceModelPluginStore.isAnyVoiceprintFeatureEffectivelyActive(this@VoiceSessionService)
                    if (!stillWantedCheck) {
                        stopSvWorkerAndReleaseEngine(clearRingBuffer = false)
                    }
                }
                syncBargeInGuardUiState()
                return@launch
            }
            val modelFile = VoiceModelPluginStore.resolveSpeakerModelFile(this@VoiceSessionService, verifyDiskSha256 = true)
            val profile = VoiceprintStore.load(this@VoiceSessionService)
            if (modelFile == null || profile == null) {
                synchronized(svLifecycleLock) {
                    if (!isActive || stopping.get()) return@launch
                    stopSvWorkerAndReleaseEngine(clearRingBuffer = false)
                }
                syncBargeInGuardUiState()
                return@launch
            }
            val needCreate = synchronized(svEngineLock) { svEngine == null }
            val created = if (needCreate) {
                runCatching {
                    VoicePluginProvider.createSpeakerVerifyEngine().apply {
                        initialize(modelFile, numThreads = 2)
                    }
                }.onFailure { err ->
                    DiagLogStore.log("Voice", "sv init skipped: ${err.javaClass.simpleName}:${err.message?.take(80)}")
                }.getOrNull()
            } else {
                null
            }
            var discardCreated = false
            synchronized(svLifecycleLock) {
                val stillWanted = isActive &&
                    !stopping.get() &&
                    _state.value.running &&
                    ListeningSpeakerFilter.computeActivationState(
                        supportedInBuild = VoicePluginProvider.isSupportedInBuild(),
                        autoBargeInEnabled = autoBargeInEnabled,
                        voiceprintBargeInEnabled = voiceprintEnabledFlag,
                        voiceprintSpeakerFilterEnabled = speakerFilterEnabledFlag,
                        hasEnrolledProfile = true,
                        svEngineReady = true,
                        speakerFilterSessionBypassed = false,
                        circuitBroken = false
                    ).svEngineWanted
                if (!stillWanted) {
                    discardCreated = (created != null)
                } else {
                    synchronized(svEngineLock) {
                        if (created != null) {
                            if (svEngine == null) {
                                svEngine = created
                            } else {
                                discardCreated = true
                            }
                        }
                        if (svEngine != null) {
                            ownerVoiceprintProfile = profile
                            listeningFilter.circuitBreaker.reset()
                        }
                    }
                    if (svEngine != null) {
                        startSvWorkerIfNeeded()
                    }
                }
            }
            if (discardCreated && created != null) {
                runCatching { created.release() }
            }
            syncBargeInGuardUiState()
        }
    }
    @Volatile
    private var mutedSpeechReminderEnabled: Boolean = true
    @Volatile
    private var navFilterMode: String = VoiceModelPluginStore.NAV_FILTER_SMART
    @Volatile
    private var perfTraceEnabled: Boolean = false
    @Volatile
    private var micMutedFlag: Boolean = false
    private data class PendingFocusSwitch(
        val turnGen: Long,
        val targetHostId: String,
        val targetHostEpoch: Long,
        val wtPid: Long,
        val conversationId: String,
        val title: String
    )

    @Volatile
    private var hangupRequestedByServer: Boolean = false
    @Volatile
    private var hangupServerFarewell: String = ""
    @Volatile
    private var pendingFocusSwitch: PendingFocusSwitch? = null

    // Soft-mute speech-attempt reminder state (audio thread resets via mutedSpeechResetPending;
    // cooldowns & counters use atomics so UI/serviceScope and audio thread never race).
    private val mutedSpeechResetPending = AtomicBoolean(false)
    private val mutedSpeechVoiceCount = AtomicInteger(0)
    private val mutedSpeechLastVoiceAtMs = AtomicLong(0L)
    private val mutedSpeechLastUiAtMs = AtomicLong(0L)
    private val mutedReminderPlaying = AtomicBoolean(false)

    // Privacy-safe E2E performance tracking state (unused / zero-alloc when perfTraceEnabled == false)
    // Utterance counters updated on audioThread and read under utteranceCommitLock on commit/flush.
    @Volatile
    private var utteranceCaptureStartMono: Long = 0L
    @Volatile
    private var utteranceCaptureEndMono: Long = 0L
    @Volatile
    private var utteranceAsrStartMono: Long = 0L
    @Volatile
    private var utteranceAsrCpuNs: Long = 0L
    private val utterancePerfResetPending = AtomicBoolean(false)
    private val activeTurnPerfRef = AtomicReference<VoiceTurnPerfTracker?>(null)
    private val pendingPushPerfByTrace = ConcurrentHashMap<String, VoiceTurnPerfTracker>()

    private fun resetUtterancePerfCounters() {
        utterancePerfResetPending.set(true)
    }

    private fun putPendingPushPerf(tracker: VoiceTurnPerfTracker) {
        val nowMono = android.os.SystemClock.elapsedRealtime()
        val ttlMs = 180_000L
        val it = pendingPushPerfByTrace.entries.iterator()
        while (it.hasNext()) {
            val entry = it.next()
            if (nowMono - entry.value.createdAtMono > ttlMs) {
                it.remove()
                entry.value.markError("push", "push_wait_timeout")
                entry.value.finishAndReport("timeout")
            }
        }
        while (pendingPushPerfByTrace.size >= 16) {
            val oldest = pendingPushPerfByTrace.entries.minByOrNull { it.value.createdAtMono } ?: break
            if (pendingPushPerfByTrace.remove(oldest.key, oldest.value)) {
                oldest.value.markError("push", "push_queue_evicted")
                oldest.value.finishAndReport("cancelled")
            }
        }
        pendingPushPerfByTrace[tracker.traceId] = tracker
    }

    private fun syncPerfToggleWithHostResponse(resp: org.json.JSONObject?, hostTag: io.qzz.ifly.agychat.HostTag) {
        val localOn = VoiceModelPluginStore.isPerfTraceEnabled(this)
        val dirty = VoiceModelPluginStore.isPerfTraceDirty(this)
        val hasServerFlag = resp != null && resp.has("perf_trace_enabled")
        val serverOn = if (hasServerFlag) resp!!.optBoolean("perf_trace_enabled", false) else null
        when {
            dirty || (localOn && serverOn == false) -> {
                perfTraceEnabled = localOn
                VoiceTurnPerfTracker.syncConfigAsync(applicationContext, localOn, hostTag)
            }
            serverOn != null && serverOn != localOn -> {
                // Local is clean and server has a newer CLI/MCP toggle (serverOn == true while localOn == false).
                perfTraceEnabled = serverOn
                VoiceModelPluginStore.setPerfTraceEnabled(this, serverOn, markDirty = false)
            }
        }
    }

    // Natural neural TTS pipeline + system TTS fallback
    private val ttsLock = Any()
    private val playerLock = Any()
    private val bargeInLock = Any()
    private val audioLifecycleLock = Any()
    private val ttsPrefetchSemaphore = Semaphore(2)
    private val mp3EnvelopeDecodeSemaphore = Semaphore(1)
    private val ttsFailureLockTracker = VoiceWave2Logic.VoiceTtsFailureLockTracker()
    private var ttsEnqueuedGen: Long = -1L
    private var ttsEnqueuedCountInGen: Int = 0
    private var ttsChannel = Channel<TtsQueueItem>(Channel.UNLIMITED)
    private val inFlightTtsItems = ConcurrentHashMap.newKeySet<TtsQueueItem>()
    private var activePlayer: MediaPlayer? = null
    private var activePlayerDone: CompletableDeferred<Boolean>? = null
    private val ttsSeq = AtomicLong(0L)
    @Volatile
    private var playbackStartedAtMs: Long = 0L
    @Volatile
    private var currentAssistantEntryId: String = ""
    @Volatile
    private var currentAssistantTurnId: String = ""
    @Volatile
    private var currentAssistantPlayedText: String = ""
    @Volatile
    private var pendingInterruptedSpokenText: String = ""
    @Volatile
    private var pendingInterruptedTurnId: String = ""

    private var tts: TextToSpeech? = null
    private val ttsReady = AtomicBoolean(false)
    private val fallbackUtteranceWaiters = ConcurrentHashMap<String, CompletableDeferred<Unit>>()

    private val ttsPendingUtterances = AtomicInteger(0)
    private val ttsGeneration = AtomicLong(0L)
    private val confirmingDispatchId = AtomicReference<String?>(null)
    private val confirmingRuleChangeId = AtomicReference<String?>(null)
    private val sseTurnDone = AtomicBoolean(true)
    private val sentenceChunker = SpokenSentenceChunker()

    private var audioManager: AudioManager? = null
    private var focusRequest: AudioFocusRequest? = null
    private var focusRequestUsage: Int = -1
    private var scoReceiverRegistered = false
    private var commDeviceListener: Any? = null
    private var audioDeviceCallback: AudioDeviceCallback? = null

    @Volatile
    private var audioFocusLost: Boolean = false

    private val audioFocusListener = AudioManager.OnAudioFocusChangeListener { focusChange ->
        when (focusChange) {
            AudioManager.AUDIOFOCUS_LOSS,
            AudioManager.AUDIOFOCUS_LOSS_TRANSIENT -> {
                // System phone call or higher-priority audio took focus: release MODE_IN_COMMUNICATION
                // and stop current TTS playback so phone calls are never disrupted.
                audioFocusLost = true
                stopPlaybackOnly()
                recoverStuckSpeakingPhaseIfIdle("audio_focus_loss")
                audioManager?.let { am ->
                    runCatching {
                        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                            am.clearCommunicationDevice()
                        }
                        am.mode = AudioManager.MODE_NORMAL
                    }
                }
            }
            AudioManager.AUDIOFOCUS_GAIN -> {
                audioFocusLost = false
                if (_state.value.running && !stopping.get() && !hangingUp.get()) {
                    applyAudioOutputRoute()
                    recoverStuckSpeakingPhaseIfIdle("audio_focus_gain")
                    tryDrainOrScheduleProactivePush()
                }
            }
        }
    }

    private fun monotonicNowMs(): Long = android.os.SystemClock.elapsedRealtime()

    private fun Phase.toGatePhase(): ProactivePushIdleGate.GatePhase = when (this) {
        Phase.IDLE -> ProactivePushIdleGate.GatePhase.IDLE
        Phase.INITIALIZING -> ProactivePushIdleGate.GatePhase.INITIALIZING
        Phase.LISTENING -> ProactivePushIdleGate.GatePhase.LISTENING
        Phase.BUFFERING_SEND -> ProactivePushIdleGate.GatePhase.BUFFERING_SEND
        Phase.THINKING -> ProactivePushIdleGate.GatePhase.THINKING
        Phase.SPEAKING -> ProactivePushIdleGate.GatePhase.SPEAKING
        Phase.HANGING_UP -> ProactivePushIdleGate.GatePhase.HANGING_UP
        Phase.PAUSED -> ProactivePushIdleGate.GatePhase.PAUSED
        Phase.ERROR -> ProactivePushIdleGate.GatePhase.ERROR
    }

    @Volatile
    private var activeSseCall: Call? = null
    private val pushStreamLock = Any()
    private val pushStreamGen = AtomicLong(0L)
    @Volatile
    private var pushEventsCall: Call? = null
    private var pushReconnectJob: Job? = null
    @Volatile
    private var pushStreamConnected: Boolean = false
    private val pushQueueLock = Any()
    private var pushBroadcastInFlight: Boolean = false
    private val pushSlotGen = AtomicLong(0L)
    private val sessionBindGen = AtomicLong(0L)
    private var proactivePushTimerJob: Job? = null
    private val proactivePushGate = ProactivePushIdleGate(
        nowMs = { android.os.SystemClock.elapsedRealtime() }
    )

    internal fun updateProactivePushConfig(
        idleGateMs: Long = proactivePushGate.idleGateMs,
        proactivePushEnabled: Boolean = proactivePushGate.proactivePushEnabled
    ) {
        synchronized(pushQueueLock) {
            proactivePushGate.updateBehaviorConfig(
                idleGateMs = idleGateMs,
                proactivePushEnabled = proactivePushEnabled
            )
        }
        tryDrainOrScheduleProactivePush()
    }

    private fun applyBehaviorOverrides(
        overrides: VoiceBehaviorOverrides?,
        source: String,
        resetToDefaultIfNull: Boolean = false
    ) {
        if (overrides == null) {
            if (!resetToDefaultIfNull) return
            updateProactivePushConfig(
                idleGateMs = ProactivePushIdleGate.DEFAULT_PROACTIVE_IDLE_GATE_MS,
                proactivePushEnabled = true
            )
            DiagLogStore.log(
                "Voice",
                "behavior_overrides reset to default ($source): idleSec=${ProactivePushIdleGate.DEFAULT_PROACTIVE_IDLE_GATE_MS / 1000L} pushEnabled=true"
            )
            return
        }
        val idleGateMs = overrides.proactivePushIdleSec.coerceIn(0, 300) * 1000L
        updateProactivePushConfig(
            idleGateMs = idleGateMs,
            proactivePushEnabled = overrides.proactivePushEnabled
        )
        DiagLogStore.log(
            "Voice",
            "behavior_overrides applied ($source): idleSec=${overrides.proactivePushIdleSec} pushEnabled=${overrides.proactivePushEnabled}"
        )
    }
    private var revokeCountdownJob: Job? = null
    private var hotwordsRefreshJob: Job? = null
    @Volatile
    private var mediaSession: MediaSession? = null
    @Volatile
    private var pttHoldingFlag: Boolean = false
    private var pttWatchdogJob: Job? = null
    @Volatile
    private var freeThinkingModeFlag: Boolean = true
    @Volatile
    private var btA2dpDecoupledFlag: Boolean = false
    private val sse404RebuildAttempts = AtomicInteger(0)
    @Volatile
    private var voiceSessionId: String = "v_" + UUID.randomUUID().toString().replace("-", "").take(12)
    private var currentMode: String = "brainstorm"
    @Volatile
    private var boundHostId: String = ""
    @Volatile
    private var boundHostEpoch: Long = 0L
    @Volatile
    private var focusConvId: String = ""
    @Volatile
    private var focusWtPid: Long = 0L
    @Volatile
    private var focusTitle: String = ""

    // EOU & utterance commit coordination:
    // - utteranceCommitLock + utteranceEpoch serialize commit vs reset so no utterance double-commits.
    // - pendingMuteFlushEpoch (-1L = none, >= 0L = target epoch) is a single atomic claim for mute-flush.
    // - utteranceResetPending lets the main thread schedule async ASR/VAD reset on audioThread without JNI blocking.
    private val utteranceCommitLock = Any()
    private val utteranceEpoch = AtomicLong(0L)
    private val pendingCommitEpoch = AtomicLong(-1L)
    private val pendingMuteFlushEpoch = AtomicLong(-1L)
    private val utteranceResetPending = AtomicBoolean(false)
    @Volatile
    private var lastSpeechAtMs: Long = 0L

    private fun hasPendingMuteFlush(): Boolean = pendingMuteFlushEpoch.get() >= 0L
    @Volatile
    private var bufferStartedAtMs: Long = 0L
    @Volatile
    private var echoGuardUntilMs: Long = 0L
    @Volatile
    private var latestPartial: String = ""
    @Volatile
    private var forceSendRequested: Boolean = false
    @Volatile
    private var revokeListeningArmed: Boolean = false
    private var bargeInSpeechFrames: Int = 0

    @Volatile
    private var desiredOutputRoute: AudioOutputRoute = AudioOutputRoute.SPEAKER
    @Volatile
    private var desiredInputRoute: AudioInputRoute = AudioInputRoute.PHONE_MIC
    @Volatile
    private var usingLegacyScoFallback: Boolean = false
    private var legacyScoTimeoutJob: Job? = null
    private val knownBtDeviceIds = HashSet<Int>()
    private val knownWiredDeviceIds = HashSet<Int>()

    private val scoReceiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context?, intent: Intent?) {
            if (intent?.action != AudioManager.ACTION_SCO_AUDIO_STATE_UPDATED) return
            val st = intent.getIntExtra(AudioManager.EXTRA_SCO_AUDIO_STATE, -1)
            val connected = st == AudioManager.SCO_AUDIO_STATE_CONNECTED
            val am = audioManager ?: return
            if (st == AudioManager.SCO_AUDIO_STATE_DISCONNECTED) {
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                    val commType = runCatching { am.communicationDevice?.type }.getOrNull()
                    if (commType == AudioDeviceInfo.TYPE_BLUETOOTH_SCO || commType == AudioDeviceInfo.TYPE_BLE_HEADSET) {
                        // Modern API 31+ communication device owns the Bluetooth route; ignore stale/sticky SCO disconnect.
                        return
                    }
                }
                refreshAvailableAudioDevices(am)
                if (desiredOutputRoute == AudioOutputRoute.BLUETOOTH || desiredInputRoute == AudioInputRoute.BLUETOOTH) {
                    // Bluetooth SCO dropped or rejected while BT was requested: fall back cleanly to wired/speaker + phone mic.
                    val btStillAvail = _state.value.bluetoothHeadsetAvailable
                    if (!btStillAvail || usingLegacyScoFallback) {
                        usingLegacyScoFallback = false
                        legacyScoTimeoutJob?.cancel()
                        legacyScoTimeoutJob = null
                        desiredOutputRoute = if (_state.value.wiredHeadsetAvailable) AudioOutputRoute.WIRED else AudioOutputRoute.SPEAKER
                        desiredInputRoute = if (_state.value.wiredHeadsetHasMic) AudioInputRoute.WIRED else AudioInputRoute.PHONE_MIC
                        if (_state.value.running && !stopping.get()) {
                            applyAudioRoutes(desiredOutputRoute, desiredInputRoute, announceHint = false)
                        }
                    } else {
                        updateState { it.copy(bluetoothScoActive = false) }
                    }
                } else {
                    updateState { it.copy(bluetoothScoActive = false) }
                    if (_state.value.running && !stopping.get()) {
                        runCatching { am.isBluetoothScoOn = false }
                    }
                }
                return
            }
            if (connected && _state.value.running && !stopping.get()) {
                legacyScoTimeoutJob?.cancel()
                legacyScoTimeoutJob = null
                refreshAvailableAudioDevices(am)
                if (desiredOutputRoute == AudioOutputRoute.BLUETOOTH || desiredInputRoute == AudioInputRoute.BLUETOOTH) {
                    updateState {
                        it.copy(
                            bluetoothScoActive = true,
                            speakerOn = false,
                            audioOutputRoute = AudioOutputRoute.BLUETOOTH,
                            audioInputRoute = desiredInputRoute
                        )
                    }
                    synchronized(audioLifecycleLock) {
                        if (!stopping.get() && _state.value.running) {
                            applyPreferredMicInput(am, desiredInputRoute)
                        }
                    }
                }
            }
        }
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        audioManager = getSystemService(Context.AUDIO_SERVICE) as? AudioManager
        currentMode = VoiceModelPluginStore.getDefaultMode(this)
        lastSyncedVoiceId = VoiceModelPluginStore.getTtsVoice(this)
        lastSyncedEngineMode = VoiceModelPluginStore.getEngineMode(this)
        autoBargeInEnabled = VoiceModelPluginStore.isAutoBargeInEnabled(this)
        bargeInSensitivity = VoiceModelPluginStore.getBargeInSensitivity(this)
        voiceprintEnabledFlag = VoiceModelPluginStore.isVoiceprintEnabled(this)
        speakerFilterEnabledFlag = VoiceModelPluginStore.isVoiceprintSpeakerFilterEnabled(this)
        speakerIgnoreToneEnabledFlag = VoiceModelPluginStore.isVoiceprintIgnoreToneEnabled(this)
        drivingBlindModeFlag = VoiceModelPluginStore.isDrivingBlindMode(this)
        mutedSpeechReminderEnabled = VoiceModelPluginStore.isMutedSpeechReminderEnabled(this)
        navFilterMode = VoiceModelPluginStore.getNavFilterMode(this)
        perfTraceEnabled = VoiceModelPluginStore.isPerfTraceEnabled(this)
        freeThinkingModeFlag = VoiceModelPluginStore.isFreeThinkingMode(this)
        btA2dpDecoupledFlag = VoiceModelPluginStore.isBluetoothA2dpDecoupled(this)
        initSystemTtsFallback()
        startTtsPlaybackWorker()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_START -> handleStart(
                requestedMode = intent.getStringExtra(EXTRA_MODE),
                requestedHostId = intent.getStringExtra(EXTRA_HOST_ID).orEmpty(),
                requestedHostEpoch = intent.getLongExtra(EXTRA_HOST_EPOCH, -1L),
                requestedFocusConvId = intent.getStringExtra(EXTRA_FOCUS_CONV_ID).orEmpty(),
                requestedFocusPid = intent.getLongExtra(EXTRA_FOCUS_WT_PID, 0L),
                requestedFocusTitle = intent.getStringExtra(EXTRA_FOCUS_TITLE).orEmpty()
            )
            ACTION_STOP -> stopSessionAndSelf()
            ACTION_TOGGLE_PAUSE -> handleTogglePause()
            ACTION_UNMUTE_MIC -> handleUnmuteMicOnly()
            ACTION_TOGGLE_SPEAKER -> handleToggleSpeaker()
            ACTION_SET_AUDIO_OUTPUT -> handleSetAudioOutput(intent.getStringExtra(EXTRA_AUDIO_ROUTE).orEmpty())
            ACTION_SET_AUDIO_INPUT -> handleSetAudioInput(intent.getStringExtra(EXTRA_AUDIO_ROUTE).orEmpty())
            ACTION_SET_BT_A2DP_DECOUPLED -> handleSetBtA2dpDecoupled(intent.getBooleanExtra(EXTRA_ENABLED, false))
            ACTION_SET_FREE_THINKING_MODE -> handleSetFreeThinkingMode(intent.getBooleanExtra(EXTRA_ENABLED, true))
            ACTION_PTT_HOLD_START -> handlePttHoldStart()
            ACTION_PTT_HOLD_END -> handlePttHoldEnd()
            ACTION_PAUSE_DISPATCH_COUNTDOWN -> handlePauseDispatchCountdown()
            ACTION_UPDATE_DISPATCH_PROMPT -> handleUpdateDispatchPrompt(intent.getStringExtra(EXTRA_PROMPT_TEXT).orEmpty())
            ACTION_SAVE_DISPATCH_TO_DRAFT -> handleSaveDispatchToDraft(intent.getStringExtra(EXTRA_PROMPT_TEXT).orEmpty())
            ACTION_TOGGLE_SPEAKER_FILTER_BYPASS -> handleToggleSpeakerFilterBypass(
                intent.getBooleanExtra(EXTRA_BYPASS, true)
            )
            ACTION_SEND_NOW -> handleManualSendNow()
            ACTION_REFRESH_PREFS -> {
                val name = VoiceModelPluginStore.getAssistantName(this)
                val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this)
                val engineMode = VoiceModelPluginStore.getEngineMode(this)
                autoBargeInEnabled = VoiceModelPluginStore.isAutoBargeInEnabled(this)
                bargeInSensitivity = VoiceModelPluginStore.getBargeInSensitivity(this)
                voiceprintEnabledFlag = VoiceModelPluginStore.isVoiceprintEnabled(this)
                speakerFilterEnabledFlag = VoiceModelPluginStore.isVoiceprintSpeakerFilterEnabled(this)
                speakerIgnoreToneEnabledFlag = VoiceModelPluginStore.isVoiceprintIgnoreToneEnabled(this)
                drivingBlindModeFlag = VoiceModelPluginStore.isDrivingBlindMode(this)
                VoiceprintStore.invalidateMemoryCache()
                listeningFilter.onPrefsRefreshed()
                if (!autoBargeInEnabled) {
                    bargeInGate.requestResetFromAnyThread()
                }
                svResetPending.set(true)
                listeningSvQueue.clearAndRelease()
                updateState {
                    it.copy(
                        speakerFilterSessionBypassed = false,
                        consecutiveSpeakerIgnoreCount = 0
                    )
                }
                reloadSpeakerVerifierAsync()
                syncBargeInGuardUiState()
                val newMutedReminderOn = VoiceModelPluginStore.isMutedSpeechReminderEnabled(this)
                mutedSpeechReminderEnabled = newMutedReminderOn
                if (!newMutedReminderOn) {
                    resetMutedSpeechReminderState(hideBanner = true)
                }
                navFilterMode = VoiceModelPluginStore.getNavFilterMode(this)
                val newPerfOn = VoiceModelPluginStore.isPerfTraceEnabled(this)
                perfTraceEnabled = newPerfOn
                if (!newPerfOn) {
                    activeTurnPerfRef.getAndSet(null)?.discardWithoutReporting()
                    pendingPushPerfByTrace.values.forEach { it.discardWithoutReporting() }
                    pendingPushPerfByTrace.clear()
                    resetUtterancePerfCounters()
                }
                val cur = _state.value
                val identityChanged = cur.assistantName != name ||
                    lastSyncedVoiceId != voiceOpt.id ||
                    cur.ttsVoiceLabel != voiceOpt.shortLabel
                val modeChanged = lastSyncedEngineMode != engineMode
                if (identityChanged || modeChanged) {
                    lastSyncedVoiceId = voiceOpt.id
                    lastSyncedEngineMode = engineMode
                    val modeLabel = VoiceModelPluginStore.getEngineModeShortLabel(this)
                    val nextHint = when {
                        modeChanged && !identityChanged -> "已切换对话模式：$modeLabel"
                        modeChanged -> "已更新设置：$name · $modeLabel"
                        else -> "已更新设置：$name · ${voiceOpt.shortLabel}"
                    }
                    updateState {
                        it.copy(
                            assistantName = name,
                            ttsVoiceLabel = voiceOpt.shortLabel,
                            statusHint = nextHint
                        )
                    }
                    updateNotification(
                        if (micMutedFlag) "麦已静音 · 持续播报主会话新回复" else "聆听中 · 麦克风收音中"
                    )
                    val sidNow = voiceSessionId
                    val hId = boundHostId
                    val hEpoch = boundHostEpoch
                    if (cur.running && sidNow.isNotBlank() && hId.isNotBlank()) {
                        // Latest-wins: cancel any in-flight identity sync so older switches cannot overwrite newer ones.
                        identitySyncJob?.cancel()
                        identitySyncJob = serviceScope.launch(Dispatchers.IO) {
                            runCatching {
                                AgyChatApp.instance.api.updateVoiceSessionIdentity(
                                    voiceSessionId = sidNow,
                                    assistantName = name,
                                    ttsVoice = voiceOpt.id,
                                    ttsVoiceLabel = voiceOpt.shortLabel,
                                    engineMode = engineMode,
                                    hostTag = io.qzz.ifly.agychat.HostTag(hId, hEpoch)
                                )
                            }
                        }
                    }
                }
            }
            ACTION_CONFIRM_DISPATCH -> {
                val enqueue = intent.getBooleanExtra(EXTRA_ENQUEUE_IF_BUSY, true)
                val overridePrompt = intent.getStringExtra(EXTRA_PROMPT_TEXT).orEmpty().trim()
                if (overridePrompt.isNotEmpty()) {
                    if (VoiceWave2Logic.isForbiddenResetCommand(overridePrompt)) {
                        updateState {
                            it.copy(statusHint = "安全策略禁止通过语音派发重置类指令（/clear、/reset、/new）")
                        }
                    } else {
                        handleUpdateDispatchPrompt(overridePrompt)
                        confirmPendingDispatchNow(enqueue)
                    }
                } else {
                    confirmPendingDispatchNow(enqueue)
                }
            }
            ACTION_CANCEL_DISPATCH -> {
                cancelPendingDispatch("已取消派发草稿")
                tryDrainOrScheduleProactivePush()
            }
            ACTION_CONFIRM_RULE_CHANGE -> {
                confirmPendingRuleChangeNow(intent.getStringExtra(EXTRA_RULE_CHANGE_ID).orEmpty())
            }
            ACTION_CANCEL_RULE_CHANGE -> {
                cancelPendingRuleChangeNow(intent.getStringExtra(EXTRA_RULE_CHANGE_ID).orEmpty())
            }
            ACTION_SYNC_BEHAVIOR_OVERRIDES -> {
                val targetHostId = intent.getStringExtra(EXTRA_HOST_ID).orEmpty().trim()
                if (_state.value.running &&
                    !stopping.get() &&
                    !hangingUp.get() &&
                    targetHostId.isNotEmpty() &&
                    boundHostId == targetHostId
                ) {
                    val idleSec = intent.getIntExtra(
                        EXTRA_PROACTIVE_IDLE_SEC,
                        VoicePersonalRulesLogic.DEFAULT_PROACTIVE_PUSH_IDLE_SEC
                    )
                    val enabled = intent.getBooleanExtra(EXTRA_PROACTIVE_ENABLED, true)
                    applyBehaviorOverrides(
                        VoiceBehaviorOverrides(
                            proactivePushIdleSec = idleSec,
                            proactivePushEnabled = enabled
                        ),
                        "local_activity_sync"
                    )
                }
            }
            ACTION_RETRY_FAILED_TURN -> retryLastFailedTurn()
            ACTION_HARDWARE_DOUBLE_TAP -> handleHardwareDoubleTap()
            ACTION_ANNOUNCE_EVENT -> {
                val spoken = intent.getStringExtra(EXTRA_ANNOUNCE_TEXT).orEmpty().trim()
                if (spoken.isNotEmpty()) {
                    val evWtPid = intent.getLongExtra(EXTRA_FOCUS_WT_PID, 0L).let { if (it > 0L) it else focusWtPid }
                    val evConvId = intent.getStringExtra(EXTRA_FOCUS_CONV_ID).orEmpty().ifBlank { focusConvId }
                    val evType = intent.getStringExtra(EXTRA_ANNOUNCE_EVENT_TYPE).orEmpty().ifBlank { "event" }
                    handleAnnounceEvent(spoken, evWtPid, evConvId, evType)
                }
            }
        }
        return START_NOT_STICKY
    }

    private fun handleStart(
        requestedMode: String?,
        requestedHostId: String,
        requestedHostEpoch: Long,
        requestedFocusConvId: String,
        requestedFocusPid: Long,
        requestedFocusTitle: String
    ) {
        if (!hasRecordAudioPermission()) {
            updateState {
                it.copy(
                    running = false,
                    phase = Phase.ERROR,
                    statusHint = "缺少麦克风权限，无法启动语音通话"
                )
            }
            stopSelf()
            return
        }
        val app = AgyChatApp.instance
        val effHostId = requestedHostId.ifBlank { app.getActiveHostId() }
        val effHostEpoch = if (requestedHostEpoch >= 0L) requestedHostEpoch else app.currentHostEpoch()

        if (requestedMode != null) {
            currentMode = if (requestedMode == "handsfree") "handsfree" else "brainstorm"
        }
        val switchedSession = (requestedFocusPid > 0L && requestedFocusPid != focusWtPid) ||
            (effHostId.isNotBlank() && boundHostId.isNotBlank() && effHostId != boundHostId)
        boundHostId = effHostId
        boundHostEpoch = effHostEpoch
        if (requestedFocusConvId.isNotBlank() || switchedSession) {
            focusConvId = requestedFocusConvId.trim()
        }
        if (requestedFocusPid > 0L) {
            focusWtPid = requestedFocusPid
            focusTitle = requestedFocusTitle.trim()
        }
        if (switchedSession) {
            voiceSessionId = "v_" + UUID.randomUUID().toString().replace("-", "").take(12)
            remindedPendingDispatchId = ""
        }
        hangingUp.set(false)
        audioFocusLost = false
        hangupRequestedByServer = false
        hangupServerFarewell = ""
        pendingFocusSwitch = null
        hangupWatchdogJob?.cancel()
        hangupWatchdogJob = null
        if (switchedSession || !_state.value.running) {
            pendingCancelSyncJob?.cancel()
            pendingCancelSyncJob = null
        }

        val assistantName = VoiceModelPluginStore.getAssistantName(this)
        val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this)
        lastSyncedVoiceId = voiceOpt.id
        lastSyncedEngineMode = VoiceModelPluginStore.getEngineMode(this)
        autoBargeInEnabled = VoiceModelPluginStore.isAutoBargeInEnabled(this)
        bargeInSensitivity = VoiceModelPluginStore.getBargeInSensitivity(this)
        voiceprintEnabledFlag = VoiceModelPluginStore.isVoiceprintEnabled(this)
        speakerFilterEnabledFlag = VoiceModelPluginStore.isVoiceprintSpeakerFilterEnabled(this)
        speakerIgnoreToneEnabledFlag = VoiceModelPluginStore.isVoiceprintIgnoreToneEnabled(this)
        drivingBlindModeFlag = VoiceModelPluginStore.isDrivingBlindMode(this)
        listeningFilter.circuitBreaker.reset()
        mutedSpeechReminderEnabled = VoiceModelPluginStore.isMutedSpeechReminderEnabled(this)
        navFilterMode = VoiceModelPluginStore.getNavFilterMode(this)
        perfTraceEnabled = VoiceModelPluginStore.isPerfTraceEnabled(this)
        lastVoiceActivityAtMs = System.currentTimeMillis()
        if (switchedSession || !_state.value.running) {
            resetMutedSpeechReminderState(hideBanner = true)
        }

        val notif = buildNotification("正在连接 $assistantName...")
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                startForeground(NOTIF_ID, notif, ServiceInfo.FOREGROUND_SERVICE_TYPE_MICROPHONE)
            } else {
                startForeground(NOTIF_ID, notif)
            }
        } catch (t: Throwable) {
            DiagLogStore.log("Voice", "startForeground rejected: ${t.javaClass.simpleName}: ${t.message?.take(120)}")
            updateState {
                it.copy(
                    running = false,
                    phase = Phase.ERROR,
                    statusHint = "系统限制后台启动麦克风服务，请切回前台后重试"
                )
            }
            stopSelf()
            return
        }

        if (_state.value.running) {
            if (switchedSession) {
                stopVoicePushStream()
                interruptPlaybackAndUpstream()
                cancelRevokeCountdown()
                resetAssistantTurnTracking(clearPendingInterrupted = true)
                activeTurnPerfRef.getAndSet(null)?.finishAndReport("cancelled")
                pendingPushPerfByTrace.values.forEach { it.finishAndReport("cancelled") }
                pendingPushPerfByTrace.clear()
                resetUtterancePerfCounters()
                confirmingRuleChangeId.set(null)
                val expectedBindGen = synchronized(pushQueueLock) {
                    val gen = sessionBindGen.incrementAndGet()
                    proactivePushTimerJob?.cancel()
                    proactivePushTimerJob = null
                    pushSlotGen.incrementAndGet()
                    pushBroadcastInFlight = false
                    proactivePushGate.resetForSessionSwitch(monotonicNowMs())
                    proactivePushGate.updateBehaviorConfig(
                        idleGateMs = ProactivePushIdleGate.DEFAULT_PROACTIVE_IDLE_GATE_MS,
                        proactivePushEnabled = true
                    )
                    gen
                }
                listeningFilter.clearConsecutiveIgnores()
                svResetPending.set(true)
                listeningSvQueue.clearAndRelease()
                updateState {
                    it.copy(
                        assistantName = assistantName,
                        ttsVoiceLabel = voiceOpt.shortLabel,
                        boundHostId = boundHostId,
                        focusConvId = focusConvId,
                        focusWtPid = focusWtPid,
                        focusTitle = focusTitle,
                        focusState = null,
                        voiceSessionId = voiceSessionId,
                        entries = emptyList(),
                        pendingDispatch = null,
                        pendingRuleChange = null,
                        ruleChangeSubmitting = false,
                        revokeCountdownMs = 0L,
                        consecutiveSpeakerIgnoreCount = 0,
                        phase = Phase.LISTENING,
                        statusHint = "已切换到会话：${focusTitle.ifBlank { "#$focusWtPid" }}"
                    )
                }
                val expectedSid = voiceSessionId
                val expectedPid = focusWtPid
                val startTag = io.qzz.ifly.agychat.HostTag(boundHostId, boundHostEpoch)
                val engineMode = VoiceModelPluginStore.getEngineMode(this@VoiceSessionService)
                serviceScope.launch {
                    val resp = runCatching {
                        app.api.startVoiceSession(
                            voiceSessionId = expectedSid,
                            focusWtPid = expectedPid,
                            mode = currentMode,
                            assistantName = assistantName,
                            ttsVoice = voiceOpt.id,
                            ttsVoiceLabel = voiceOpt.shortLabel,
                            engineMode = engineMode,
                            hostTag = startTag
                        )
                    }.getOrNull()
                    if (!VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                            expectedHostId = startTag.hostId,
                            currentHostId = boundHostId,
                            expectedSessionId = expectedSid,
                            currentSessionId = voiceSessionId,
                            expectedBindGen = expectedBindGen,
                            currentBindGen = sessionBindGen.get(),
                            running = _state.value.running,
                            stopping = stopping.get(),
                            hangingUp = hangingUp.get()
                        )
                    ) {
                        return@launch
                    }
                    syncPerfToggleWithHostResponse(resp, startTag)
                    applyBehaviorOverrides(
                        VoiceRuleJsonParser.parseBehaviorOverridesFromOrgJson(resp),
                        "session_start_switch",
                        resetToDefaultIfNull = true
                    )
                    startVoicePushStream()
                }
            } else {
                updateState {
                    it.copy(
                        assistantName = assistantName,
                        ttsVoiceLabel = voiceOpt.shortLabel,
                        boundHostId = boundHostId,
                        focusConvId = focusConvId,
                        focusWtPid = focusWtPid,
                        focusTitle = focusTitle
                    )
                }
            }
            return
        }
        stopping.set(false)
        micMutedFlag = false
        confirmingRuleChangeId.set(null)
        val expectedBindGen = synchronized(pushQueueLock) {
            val gen = sessionBindGen.incrementAndGet()
            proactivePushTimerJob?.cancel()
            proactivePushTimerJob = null
            pushSlotGen.incrementAndGet()
            pushBroadcastInFlight = false
            proactivePushGate.resetForSessionSwitch(monotonicNowMs())
            proactivePushGate.updateBehaviorConfig(
                idleGateMs = ProactivePushIdleGate.DEFAULT_PROACTIVE_IDLE_GATE_MS,
                proactivePushEnabled = true
            )
            gen
        }
        val expectedSid = voiceSessionId
        val expectedHostId = boundHostId
        val expectedHostEpoch = boundHostEpoch
        val expectedFocusPid = focusWtPid
        resetAssistantTurnTracking(clearPendingInterrupted = true)
        listeningFilter.onCallEnded()
        ignoreTonePlayer.resetForNewCall()
        svResetPending.set(true)

        app.setVoiceSessionActive(true)
        SoundEffectManager.setVoiceCallSuppressed(true)
        updateState { prev ->
            UiState(
                running = true,
                phase = Phase.INITIALIZING,
                mode = currentMode,
                assistantName = assistantName,
                ttsVoiceLabel = voiceOpt.shortLabel,
                boundHostId = boundHostId,
                focusConvId = focusConvId,
                focusWtPid = focusWtPid,
                focusTitle = focusTitle,
                voiceSessionId = voiceSessionId,
                startedAtMs = System.currentTimeMillis(),
                speakerOn = true,
                statusHint = "正在唤醒 $assistantName...",
                speakerFilterActive = false,
                speakerFilterSessionBypassed = false,
                speakerIgnoredEventSeq = prev.speakerIgnoredEventSeq,
                lastSpeakerIgnoredAtMs = 0L,
                consecutiveSpeakerIgnoreCount = 0,
                handoffDraftSeq = prev.handoffDraftSeq,
                handoffDraftHostId = prev.handoffDraftHostId,
                handoffDraftHostEpoch = prev.handoffDraftHostEpoch,
                handoffDraftConvId = prev.handoffDraftConvId,
                handoffDraftPid = prev.handoffDraftPid,
                handoffDraftText = prev.handoffDraftText
            )
        }

        initJob?.cancel()
        initJob = serviceScope.launch {
            var created: VoicePluginEngine? = null
            try {
                if (!VoicePluginProvider.isSupportedInBuild()) {
                    throw IllegalStateException("当前构建不含语音插件运行时")
                }
                // Synchronously reclaim any cached composer dictation recognizer before loading voice-call engine so RAM never doubles.
                ComposerDictationEngine.releaseCachedEngine(awaitMs = 1500L)
                val packId = VoiceModelPluginStore.getActivePackId(this@VoiceSessionService)
                val rawFiles = VoiceModelPluginStore.resolveInstalledFiles(this@VoiceSessionService, packId)
                    ?: throw IllegalStateException("尚未安装端侧语音模型包，请先在插件设置中下载")
                val cachedHotwords = VoiceModelPluginStore.getCachedHotwordsFile(this@VoiceSessionService, boundHostId)
                val files = rawFiles.copy(hotwordsFile = cachedHotwords)

                val eng = VoicePluginProvider.createEngine()
                eng.initialize(files, 16000)
                created = eng
                if (!isActive || !_state.value.running || stopping.get()) {
                    eng.release()
                    return@launch
                }
                engine = eng
                setupMediaSession()
                reloadSpeakerVerifierAsync()
                syncBargeInGuardUiState()
                sse404RebuildAttempts.set(0)
                freeThinkingModeFlag = VoiceModelPluginStore.isFreeThinkingMode(this@VoiceSessionService)
                btA2dpDecoupledFlag = VoiceModelPluginStore.isBluetoothA2dpDecoupled(this@VoiceSessionService)
                updateState {
                    it.copy(
                        freeThinkingMode = freeThinkingModeFlag,
                        bluetoothA2dpMode = btA2dpDecoupledFlag && it.audioOutputRoute == AudioOutputRoute.BLUETOOTH,
                        sseReconnecting = false,
                        offlineFallbackActive = false,
                        pttHolding = false
                    )
                }
                refreshHotwordsAsync(boundHostId, focusWtPid, io.qzz.ifly.agychat.HostTag(boundHostId, boundHostEpoch))

                val startTag = io.qzz.ifly.agychat.HostTag(expectedHostId, expectedHostEpoch)
                val engineMode = VoiceModelPluginStore.getEngineMode(this@VoiceSessionService)
                var serverGreeting = ""
                val statusHint = runCatching {
                    val resp = app.api.startVoiceSession(
                        voiceSessionId = expectedSid,
                        focusWtPid = expectedFocusPid,
                        mode = currentMode,
                        assistantName = assistantName,
                        ttsVoice = voiceOpt.id,
                        ttsVoiceLabel = voiceOpt.shortLabel,
                        engineMode = engineMode,
                        hostTag = startTag
                    )
                    val sameScope = VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                        expectedHostId = startTag.hostId,
                        currentHostId = boundHostId,
                        expectedSessionId = expectedSid,
                        currentSessionId = voiceSessionId,
                        expectedBindGen = expectedBindGen,
                        currentBindGen = sessionBindGen.get(),
                        running = _state.value.running,
                        stopping = stopping.get(),
                        hangingUp = hangingUp.get()
                    )
                    if (sameScope) {
                        syncPerfToggleWithHostResponse(resp, startTag)
                        applyBehaviorOverrides(
                            VoiceRuleJsonParser.parseBehaviorOverridesFromOrgJson(resp),
                            "session_start",
                            resetToDefaultIfNull = true
                        )
                        serverGreeting = if (resp.isNull("greeting")) "" else resp.optString("greeting", "").trim().take(120)
                    }
                    val bootstrapped = resp.optBoolean("subagent_bootstrapped", false)
                    val respEngine = resp.optString("engine_mode", engineMode).trim()
                    val assignedModel = resp.optString("model", "").trim()
                    when {
                        respEngine == VoiceModelPluginStore.ENGINE_DIRECT_MAIN ->
                            "主会话直通已就绪（需求整理模式），请直接说话"
                        bootstrapped -> "$assistantName 已就绪（已唤醒 agy 子代理，请直接说话）"
                        assignedModel.isNotEmpty() -> "$assistantName 已就绪 ($assignedModel)，请直接说话"
                        else -> "$assistantName 已就绪，请直接说话"
                    }
                }.getOrElse {
                    if (engineMode == VoiceModelPluginStore.ENGINE_DIRECT_MAIN) {
                        "主会话直通已就绪，请直接说话"
                    } else {
                        runCatching {
                            val st = app.api.fetchVoiceStatus()
                            if (!st.enabled) {
                                "电脑端未检测到轻量模型源，可切换为「主会话直通」或配置轻量模型"
                            } else {
                                "$assistantName 已就绪 (${st.model})，请直接说话"
                            }
                        }.getOrElse { "聆听中（等待连接电脑端）" }
                    }
                }

                val startedAudio = synchronized(audioLifecycleLock) {
                    if (!isActive || !_state.value.running || stopping.get()) {
                        false
                    } else {
                        setupBluetoothAudioIfConnected()
                        startAudioCaptureLoop()
                        true
                    }
                }
                if (!startedAudio) {
                    return@launch
                }
                startIdleBatteryWatchdog()
                updateState {
                    it.copy(
                        phase = Phase.LISTENING,
                        statusHint = statusHint
                    )
                }
                updateNotification("聆听中 · 麦克风收音中")
                startVoicePushStream()
                val curSt = _state.value
                val pushInFlight = synchronized(pushQueueLock) { pushBroadcastInFlight || proactivePushGate.hasPendingItems() }
                if (curSt.running && curSt.phase == Phase.LISTENING &&
                    !micMutedFlag && !audioFocusLost && !stopping.get() && !hangingUp.get() &&
                    latestPartial.isBlank() && !pushInFlight
                ) {
                    val hour = java.util.Calendar.getInstance().get(java.util.Calendar.HOUR_OF_DAY)
                    val greeting = serverGreeting.ifBlank {
                        VoiceTurnController.buildWarmGreeting(assistantName, hour)
                    }
                    if (greeting.isNotBlank()) {
                        appendEntry("assistant", greeting, isGreeting = true)
                        updateState { st ->
                            if (st.phase == Phase.LISTENING) {
                                st.copy(phase = Phase.SPEAKING, statusHint = statusHint)
                            } else {
                                st
                            }
                        }
                        if (!speakQuickPrompt(greeting, ProactivePushIdleGate.ActiveSpeechOrigin.GREETING)) {
                            if (!stopping.get() && !hangingUp.get() && _state.value.phase == Phase.SPEAKING) {
                                updateState { it.copy(phase = Phase.LISTENING, statusHint = statusHint) }
                            }
                            tryDrainOrScheduleProactivePush()
                        }
                    } else {
                        tryDrainOrScheduleProactivePush()
                    }
                } else {
                    tryDrainOrScheduleProactivePush()
                }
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

    private fun resetMutedSpeechReminderState(hideBanner: Boolean) {
        mutedBannerHideJobRef.getAndSet(null)?.cancel()
        mutedSpeechResetPending.set(true)
        mutedSpeechVoiceCount.set(0)
        mutedSpeechLastVoiceAtMs.set(0L)
        mutedSpeechLastUiAtMs.set(0L)
        if (hideBanner && _state.value.mutedSpeechHintVisible) {
            updateState { it.copy(mutedSpeechHintVisible = false) }
        }
    }

    private fun handleToggleSpeakerFilterBypass(bypass: Boolean) {
        if (hangingUp.get() || stopping.get() || !_state.value.running) return
        lastVoiceActivityAtMs = System.currentTimeMillis()
        listeningFilter.setSessionBypassed(bypass)
        listeningFilter.clearConsecutiveIgnores()
        svResetPending.set(true)
        if (bypass) {
            listeningSvQueue.clearAndRelease()
        }
        val act = currentVoiceprintActivation()
        DiagLogStore.log(
            "Voice",
            "speaker_filter session bypass=$bypass active=${act.speakerFilterActive}"
        )
        updateState { cur ->
            val nextHint = if (cur.phase == Phase.LISTENING && !cur.micMuted) {
                if (bypass) "本次通话已暂停仅本人收音" else "已恢复仅本人收音"
            } else {
                cur.statusHint
            }
            cur.copy(
                speakerFilterSessionBypassed = bypass,
                speakerFilterActive = act.speakerFilterActive,
                consecutiveSpeakerIgnoreCount = 0,
                statusHint = nextHint
            )
        }
    }

    private fun handleUnmuteMicOnly() {
        if (hangingUp.get() || stopping.get() || !_state.value.running || !micMutedFlag) return
        handleTogglePause()
    }

    private fun handleTogglePause() {
        if (hangingUp.get() || stopping.get() || !_state.value.running) return
        lastVoiceActivityAtMs = System.currentTimeMillis()
        // Decoupled uplink-only microphone mute: muting ONLY stops new ASR/barge-in uplink,
        // NEVER drops an already-spoken utterance waiting on EOU or interrupts downlink TTS playback.
        val nextMuted = !micMutedFlag
        if (nextMuted) {
            resetMutedSpeechReminderState(hideBanner = false)
            publishLiveMicLevel(0f)
            bargeInSpeechFrames = 0
            val initialPhase = _state.value.phase
            val canHaveUncommittedSpeech = initialPhase == Phase.LISTENING || initialPhase == Phase.BUFFERING_SEND
            if (canHaveUncommittedSpeech && engine != null) {
                val hasVisibleSpeech = latestPartial.isNotBlank() || lastSpeechAtMs > 0L
                val epochNow = utteranceEpoch.get()
                bufferStartedAtMs = 0L
                forceSendRequested = false
                // Arm pendingMuteFlushEpoch BEFORE setting micMutedFlag=true so push/announce idle gates
                // never see (micMutedFlag==true && !hasPendingMuteFlush()) and preempt the spoken utterance.
                utteranceResetPending.set(false)
                pendingMuteFlushEpoch.set(epochNow)
                micMutedFlag = true
                var notifHint: String? = null
                updateState { cur ->
                    when (cur.phase) {
                        Phase.LISTENING, Phase.BUFFERING_SEND -> {
                            if (hasVisibleSpeech) {
                                notifHint = "麦已静音 · 正在发送..."
                                cur.copy(
                                    micMuted = true,
                                    mutedSpeechHintVisible = false,
                                    micLevel = 0f,
                                    commitBufferProgress = 0f,
                                    statusHint = "麦已静音 · 正在识别并发送..."
                                )
                            } else {
                                notifHint = "麦已静音 · 持续播报主会话新回复"
                                cur.copy(
                                    phase = Phase.LISTENING,
                                    micMuted = true,
                                    mutedSpeechHintVisible = false,
                                    micLevel = 0f,
                                    livePartialText = "",
                                    commitBufferProgress = 0f,
                                    statusHint = notifHint!!
                                )
                            }
                        }
                        Phase.THINKING -> {
                            notifHint = "思考中（麦已静音）"
                            cur.copy(micMuted = true, mutedSpeechHintVisible = false, micLevel = 0f, statusHint = notifHint!!)
                        }
                        Phase.SPEAKING -> {
                            notifHint = "讲话中（麦已静音）"
                            cur.copy(micMuted = true, mutedSpeechHintVisible = false, micLevel = 0f, statusHint = notifHint!!)
                        }
                        else -> cur.copy(micMuted = true, mutedSpeechHintVisible = false, micLevel = 0f)
                    }
                }
                notifHint?.let { updateNotification(it) }
                // Fallback if audioThread is not actively looping so a spoken utterance is never stranded.
                if (audioThread?.isAlive != true || !recording.get()) {
                    serviceScope.launch(Dispatchers.IO) {
                        consumeMuteFlushIfPending(engine)
                    }
                }
                return
            }

            pendingMuteFlushEpoch.set(-1L)
            micMutedFlag = true
            utteranceEpoch.incrementAndGet()
            utteranceResetPending.set(true)
            svResetPending.set(true)
            listeningSvQueue.clearAndRelease()
            resetUtterancePerfCounters()
            latestPartial = ""
            lastSpeechAtMs = 0L
            bufferStartedAtMs = 0L
            forceSendRequested = false
            var notifHint = "麦已静音 · 持续播报主会话新回复"
            var settledListening = false
            updateState { cur ->
                val nextPhase = if (cur.phase == Phase.BUFFERING_SEND || cur.phase == Phase.PAUSED) Phase.LISTENING else cur.phase
                settledListening = nextPhase == Phase.LISTENING
                val hint = when (nextPhase) {
                    Phase.SPEAKING -> "讲话中（麦已静音）"
                    Phase.THINKING -> "思考中（麦已静音）"
                    else -> "麦已静音 · 持续播报主会话新回复"
                }
                notifHint = hint
                cur.copy(
                    phase = nextPhase,
                    micMuted = true,
                    mutedSpeechHintVisible = false,
                    micLevel = 0f,
                    livePartialText = "",
                    commitBufferProgress = 0f,
                    statusHint = hint
                )
            }
            updateNotification(notifHint)
            if (settledListening) {
                tryDrainOrScheduleProactivePush()
            }
        } else {
            // Strict unmute ordering (P1-2): stop any active reminder TTS + arm 250ms echo guard.
            // Only keep an in-flight mute-flush if real speech is buffered; if it was a silent mute
            // followed by quick unmute, clear pendingMuteFlushEpoch so opening speech isn't truncated.
            val interruptedMutedReminder = mutedReminderPlaying.compareAndSet(true, false)
            if (interruptedMutedReminder) {
                stopPlaybackOnly()
                echoGuardUntilMs = maxOf(echoGuardUntilMs, System.currentTimeMillis() + 250L)
            }
            resetMutedSpeechReminderState(hideBanner = false)
            val preserveSpeechFlush = hasPendingMuteFlush() && (latestPartial.isNotBlank() || lastSpeechAtMs > 0L)
            if (!preserveSpeechFlush) {
                pendingMuteFlushEpoch.set(-1L)
                utteranceEpoch.incrementAndGet()
                utteranceResetPending.set(true)
                svResetPending.set(true)
                listeningSvQueue.clearAndRelease()
                resetUtterancePerfCounters()
                latestPartial = ""
                lastSpeechAtMs = 0L
                bufferStartedAtMs = 0L
                forceSendRequested = false
            }
            var notifText = "聆听中 · 麦克风收音中"
            var settledListening = false
            updateState { cur ->
                val nextPhase = if (cur.phase == Phase.PAUSED || interruptedMutedReminder) Phase.LISTENING else cur.phase
                settledListening = nextPhase == Phase.LISTENING
                val hint = when {
                    preserveSpeechFlush && (nextPhase == Phase.LISTENING || nextPhase == Phase.BUFFERING_SEND) ->
                        "正在识别并发送..."
                    nextPhase == Phase.SPEAKING -> "播报中..."
                    nextPhase == Phase.THINKING -> "思考中..."
                    else -> "麦克风已打开，请说"
                }
                notifText = if (nextPhase == Phase.LISTENING) "聆听中 · 麦克风收音中" else hint
                cur.copy(
                    phase = nextPhase,
                    micMuted = false,
                    mutedSpeechHintVisible = false,
                    livePartialText = if (preserveSpeechFlush) cur.livePartialText else "",
                    commitBufferProgress = 0f,
                    statusHint = hint
                )
            }
            micMutedFlag = false
            updateNotification(notifText)
            if (interruptedMutedReminder && !preserveSpeechFlush && settledListening) {
                tryDrainOrScheduleProactivePush()
            }
        }
    }

    /**
     * Triggered when soft-mute local VAD detects sustained human speech while the mic is muted.
     * Shows a one-tap unmute banner + notification update, and speaks a polite reminder within
     * anti-nagging cooldown and per-mute cap without EVER auto-unmuting the microphone.
     */
    private fun onMutedSpeechAttemptDetected() {
        val snap = _state.value
        if (!snap.running || !micMutedFlag || !mutedSpeechReminderEnabled ||
            stopping.get() || hangingUp.get() || snap.phase != Phase.LISTENING
        ) {
            return
        }
        val now = System.currentTimeMillis()

        // 1) Visual banner + notification hint (6s re-pulse cooldown, only while running & muted & LISTENING).
        val lastUi = mutedSpeechLastUiAtMs.get()
        if (now - lastUi >= MUTED_SPEECH_UI_COOLDOWN_MS && mutedSpeechLastUiAtMs.compareAndSet(lastUi, now)) {
            var uiUpdated = false
            updateState { cur ->
                if (!cur.running || !cur.micMuted || cur.phase != Phase.LISTENING) {
                    cur
                } else {
                    uiUpdated = true
                    cur.copy(
                        mutedSpeechHintVisible = true,
                        statusHint = MUTED_SPEECH_BANNER_HINT
                    )
                }
            }
            if (uiUpdated) {
                updateNotification("你没开麦克风 · 点此恢复麦克风")
                val hideJob = serviceScope.launch {
                    delay(MUTED_SPEECH_BANNER_AUTO_HIDE_MS)
                    if (micMutedFlag && !stopping.get() && !hangingUp.get()) {
                        var restoredListening = false
                        updateState { cur ->
                            if (!cur.running || !cur.micMuted) {
                                cur
                            } else {
                                val restoreHint = if (cur.phase == Phase.LISTENING) {
                                    restoredListening = true
                                    "麦已静音 · 持续播报主会话新回复"
                                } else {
                                    cur.statusHint
                                }
                                cur.copy(
                                    mutedSpeechHintVisible = false,
                                    statusHint = restoreHint
                                )
                            }
                        }
                        if (restoredListening) {
                            updateNotification("麦已静音 · 持续播报主会话新回复")
                        }
                    }
                }
                mutedBannerHideJobRef.getAndSet(hideJob)?.cancel()
            }
        }

        // 2) Spoken reminder (30s cooldown, max 2 per mute cycle, never interrupts main-session replies).
        val prevCount = mutedSpeechVoiceCount.get()
        val lastVoice = mutedSpeechLastVoiceAtMs.get()
        if (prevCount >= MUTED_SPEECH_MAX_VOICE_REMINDERS_PER_MUTE ||
            now - lastVoice < MUTED_SPEECH_VOICE_COOLDOWN_MS
        ) {
            return
        }
        serviceScope.launch {
            // Atomically verify all gates & transition LISTENING -> SPEAKING under pushQueueLock (P1-3b)
            // so we can never speak over an unmuted user or clobber a concurrent main_reply push.
            var transitioned = false
            synchronized(pushQueueLock) {
                val nowCheck = System.currentTimeMillis()
                val cur = _state.value
                val c = mutedSpeechVoiceCount.get()
                val lv = mutedSpeechLastVoiceAtMs.get()
                if (cur.running && micMutedFlag && mutedSpeechReminderEnabled &&
                    !stopping.get() && !hangingUp.get() && !audioFocusLost &&
                    cur.phase == Phase.LISTENING &&
                    !pushBroadcastInFlight && !proactivePushGate.hasPendingItems() &&
                    nowCheck >= echoGuardUntilMs &&
                    c < MUTED_SPEECH_MAX_VOICE_REMINDERS_PER_MUTE &&
                    nowCheck - lv >= MUTED_SPEECH_VOICE_COOLDOWN_MS
                ) {
                    updateState { st ->
                        if (!st.running || !st.micMuted || st.phase != Phase.LISTENING ||
                            stopping.get() || hangingUp.get()
                        ) {
                            st
                        } else {
                            transitioned = true
                            st.copy(
                                phase = Phase.SPEAKING,
                                mutedSpeechHintVisible = true,
                                statusHint = MUTED_SPEECH_BANNER_HINT
                            )
                        }
                    }
                    if (transitioned) {
                        mutedReminderPlaying.set(true)
                        mutedSpeechLastVoiceAtMs.set(nowCheck)
                        mutedSpeechVoiceCount.incrementAndGet()
                    }
                }
            }
            if (!transitioned) return@launch
            val queued = speakQuickPrompt(
                MUTED_SPEECH_PROMPT_TEXT,
                ProactivePushIdleGate.ActiveSpeechOrigin.SYSTEM_REMINDER
            )
            DiagLogStore.log(
                "Voice",
                "muted speech reminder spoken=#${mutedSpeechVoiceCount.get()} queued=$queued"
            )
            if (!queued) {
                mutedReminderPlaying.set(false)
                mutedSpeechVoiceCount.updateAndGet { (it - 1).coerceAtLeast(0) }
                if (!stopping.get() && !hangingUp.get() && _state.value.phase == Phase.SPEAKING) {
                    updateState {
                        it.copy(
                            phase = Phase.LISTENING,
                            statusHint = if (it.micMuted) MUTED_SPEECH_BANNER_HINT else "聆听中..."
                        )
                    }
                    tryDrainOrScheduleProactivePush()
                }
            }
        }
    }

    private fun handleAnnounceEvent(
        spoken: String,
        wtPid: Long,
        conversationId: String,
        eventType: String
    ) {
        if (hangingUp.get() || stopping.get() || !_state.value.running || audioFocusLost) return
        // When the PC server's active /api/voice/events push channel is connected, it delivers
        // rich 2-3 sentence spoken summaries directly; skip generic canned SessionNotifier lines to avoid double-speaking.
        if (pushStreamConnected) return
        val bucket = monotonicNowMs() / 15_000L
        val fallbackEvent = VoiceMainReplyEvent(
            messageKey = "notifier:$wtPid:$conversationId:$eventType:$bucket",
            traceId = "",
            wtPid = wtPid,
            conversationId = conversationId,
            runState = eventType,
            stateReason = "",
            fromVoiceDispatch = false,
            hasDecision = eventType == "needs_review",
            hasMoreDetails = false,
            spokenSummary = spoken,
            source = ProactivePushIdleGate.SOURCE_MAIN_SESSION_FALLBACK
        )
        handleIncomingMainReplyPush(fallbackEvent)
    }

    private fun startVoicePushStream(backoffMs: Long = 0L) {
        val sid = voiceSessionId
        val pid = focusWtPid
        val hId = boundHostId
        val hEpoch = boundHostEpoch
        if (sid.isBlank() || pid <= 0L || hId.isBlank() || stopping.get() || hangingUp.get()) return
        val gen = pushStreamGen.incrementAndGet()
        synchronized(pushStreamLock) {
            pushReconnectJob?.cancel()
            pushReconnectJob = null
            runCatching { pushEventsCall?.cancel() }
            pushEventsCall = null
            pushStreamConnected = false
        }
        val job = serviceScope.launch(Dispatchers.IO) {
            if (backoffMs > 0L) delay(backoffMs)
            if (!isActive || gen != pushStreamGen.get() || stopping.get() || hangingUp.get() || !_state.value.running) return@launch
            if (voiceSessionId != sid || focusWtPid != pid || boundHostId != hId) return@launch
            val tag = io.qzz.ifly.agychat.HostTag(hId, hEpoch)
            val everConnected = AtomicBoolean(false)
            val call = runCatching {
                AgyChatApp.instance.api.subscribeVoiceEvents(
                    voiceSessionId = sid,
                    focusWtPid = pid,
                    hostTag = tag,
                    listener = object : VoicePushEventListener {
                        override fun onReady() {
                            if (gen != pushStreamGen.get() || stopping.get() || hangingUp.get() || voiceSessionId != sid) return
                            everConnected.set(true)
                            pushStreamConnected = true
                            val clearedFallback = synchronized(pushQueueLock) {
                                proactivePushGate.onPushStreamReconnected()
                            }
                            if (clearedFallback > 0) {
                                DiagLogStore.log(
                                    "Voice",
                                    "push SSE onReady cleared $clearedFallback stale fallback announcements"
                                )
                            }
                            sse404RebuildAttempts.set(0)
                            val hadOfflineDraft = hasOfflineRecordedDraft.getAndSet(false)
                            updateState {
                                it.copy(
                                    sseReconnecting = false,
                                    offlineFallbackActive = false,
                                    statusHint = if (hadOfflineDraft) "已恢复连接 · 离线口述已存入草稿" else it.statusHint
                                )
                            }
                            if (hadOfflineDraft) {
                                appendEntry("system", "网络已恢复，离线口述内容已保存至当前会话草稿，可随时编辑或发送")
                            }
                            DiagLogStore.log("Voice", "active push stream connected sid=$sid pid=$pid")
                        }

                        override fun onReadyBehaviorOverrides(overrides: VoiceBehaviorOverrides) {
                            if (gen != pushStreamGen.get() || stopping.get() || hangingUp.get() || voiceSessionId != sid) return
                            applyBehaviorOverrides(overrides, "events_ready")
                        }

                        override fun onMainReply(event: VoiceMainReplyEvent) {
                            if (gen != pushStreamGen.get() || stopping.get() || hangingUp.get() || voiceSessionId != sid) return
                            handleIncomingMainReplyPush(event)
                        }

                        override fun onFocusState(event: VoiceFocusStateEvent) {
                            if (gen != pushStreamGen.get() || stopping.get() || hangingUp.get() || voiceSessionId != sid) return
                            if (!VoiceFocusStateHelper.acceptsForFocus(event, focusWtPid)) return
                            updateState { cur ->
                                if (cur.focusWtPid != event.wtPid) cur else cur.copy(focusState = event)
                            }
                            syncMediaSessionState()
                        }

                        override fun onDraftUpdated(event: VoiceDraftUpdatedEvent) {
                            if (gen != pushStreamGen.get() || stopping.get() || hangingUp.get() || voiceSessionId != sid) return
                            if (event.wtPid <= 0L || event.wtPid != focusWtPid) return
                            updateState { cur ->
                                val next = VoiceFocusStateHelper.applyDraftUpdate(cur.focusState, event, cur.focusWtPid)
                                cur.copy(
                                    focusState = next,
                                    draftUndoAvailable = event.undoAvailable || (event.mode == "revise")
                                )
                            }
                        }

                        override fun onPendingRuleChange(change: VoicePendingRuleChange) {
                            if (gen != pushStreamGen.get() || stopping.get() || hangingUp.get() || voiceSessionId != sid) return
                            handleIncomingPendingRuleChange(change, "events_sse")
                        }

                        override fun onRuleChangeResolved(event: VoiceRuleChangeResolvedEvent) {
                            if (gen != pushStreamGen.get() || stopping.get() || hangingUp.get() || voiceSessionId != sid) return
                            handleRuleChangeResolvedEvent(event, "events_sse")
                        }

                        override fun onVoiceRulesUpdated(event: VoiceRulesUpdatedEvent) {
                            if (gen != pushStreamGen.get() || stopping.get() || hangingUp.get() || voiceSessionId != sid) return
                            applyBehaviorOverrides(event.behaviorOverrides, "voice_rules_updated")
                        }

                        override fun onError(message: String, httpCode: Int, errorCode: String) {
                            if (gen != pushStreamGen.get()) return
                            pushStreamConnected = false
                            updateState { cur ->
                                if (cur.focusState == null) cur else cur.copy(focusState = null)
                            }
                            if (stopping.get() || hangingUp.get() || !_state.value.running || voiceSessionId != sid) return
                            if (httpCode == 404 || httpCode == 405) {
                                val attempt = sse404RebuildAttempts.get()
                                val decision = VoiceWave2Logic.evaluateSse404Recovery(httpCode, errorCode, attempt)
                                if (decision.shouldRebuildSession) {
                                    sse404RebuildAttempts.incrementAndGet()
                                    updateState { it.copy(sseReconnecting = true, statusHint = "语音通道重连中…") }
                                    DiagLogStore.log(
                                        "Voice",
                                        "push SSE 404 voice_session_not_found -> rebuilding session in ${decision.delayMs}ms (attempt=${attempt + 1})"
                                    )
                                    rebuildVoiceSessionAndReconnectSse(decision.delayMs)
                                    return
                                }
                                updateState { it.copy(sseReconnecting = false) }
                                DiagLogStore.log("Voice", "active push endpoint unavailable (HTTP $httpCode code=$errorCode), using fallback")
                                return
                            }
                            val nextDelay = when {
                                everConnected.get() || backoffMs <= 0L -> 2000L
                                backoffMs < 5000L -> 5000L
                                else -> 10_000L
                            }
                            updateState { it.copy(sseReconnecting = true, offlineFallbackActive = (httpCode == 0)) }
                            DiagLogStore.log("Voice", "push stream closed ($message), reconnecting in ${nextDelay}ms")
                            startVoicePushStream(backoffMs = nextDelay)
                        }
                    }
                )
            }.getOrNull()
            val shouldCancelOrphan = synchronized(pushStreamLock) {
                if (gen != pushStreamGen.get() || stopping.get() || hangingUp.get() || !_state.value.running) {
                    true
                } else {
                    pushEventsCall = call
                    false
                }
            }
            if (shouldCancelOrphan) {
                runCatching { call?.cancel() }
            } else if (call == null && gen == pushStreamGen.get() && !stopping.get() && !hangingUp.get() && _state.value.running) {
                val nextDelay = when {
                    backoffMs <= 0L -> 2000L
                    backoffMs < 5000L -> 5000L
                    else -> 10_000L
                }
                DiagLogStore.log("Voice", "push stream subscribe returned null, retrying in ${nextDelay}ms")
                startVoicePushStream(backoffMs = nextDelay)
            }
        }
        synchronized(pushStreamLock) {
            if (gen == pushStreamGen.get()) {
                pushReconnectJob = job
            } else {
                job.cancel()
            }
        }
    }

    private fun rebuildVoiceSessionAndReconnectSse(delayMs: Long) {
        val gen = pushStreamGen.incrementAndGet()
        synchronized(pushStreamLock) {
            pushReconnectJob?.cancel()
            pushReconnectJob = null
            runCatching { pushEventsCall?.cancel() }
            pushEventsCall = null
            pushStreamConnected = false
        }
        val hId = boundHostId
        val hEpoch = boundHostEpoch
        val pid = focusWtPid
        val expectedOldSid = voiceSessionId
        val expectedBindGen = sessionBindGen.get()
        val job = serviceScope.launch(Dispatchers.IO) {
            if (delayMs > 0L) delay(delayMs)
            if (!isActive || gen != pushStreamGen.get() || boundHostEpoch != hEpoch ||
                !VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                    expectedHostId = hId,
                    currentHostId = boundHostId,
                    expectedSessionId = expectedOldSid,
                    currentSessionId = voiceSessionId,
                    expectedBindGen = expectedBindGen,
                    currentBindGen = sessionBindGen.get(),
                    running = _state.value.running,
                    stopping = stopping.get(),
                    hangingUp = hangingUp.get()
                )
            ) return@launch
            val newSid = "v_" + UUID.randomUUID().toString().replace("-", "").take(12)
            val app = AgyChatApp.instance
            val tag = io.qzz.ifly.agychat.HostTag(hId, hEpoch)
            val name = VoiceModelPluginStore.getAssistantName(this@VoiceSessionService)
            val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this@VoiceSessionService)
            val engineMode = VoiceModelPluginStore.getEngineMode(this@VoiceSessionService)
            val rebuiltResp = runCatching {
                app.api.startVoiceSession(
                    voiceSessionId = newSid,
                    focusWtPid = pid,
                    mode = currentMode,
                    assistantName = name,
                    ttsVoice = voiceOpt.id,
                    ttsVoiceLabel = voiceOpt.shortLabel,
                    engineMode = engineMode,
                    hostTag = tag
                )
            }.getOrNull()
            if (!isActive || gen != pushStreamGen.get() || boundHostEpoch != hEpoch ||
                !VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                    expectedHostId = hId,
                    currentHostId = boundHostId,
                    expectedSessionId = expectedOldSid,
                    currentSessionId = voiceSessionId,
                    expectedBindGen = expectedBindGen,
                    currentBindGen = sessionBindGen.get(),
                    running = _state.value.running,
                    stopping = stopping.get(),
                    hangingUp = hangingUp.get()
                )
            ) return@launch
            if (rebuiltResp != null) {
                confirmingRuleChangeId.set(null)
                voiceSessionId = newSid
                applyBehaviorOverrides(
                    VoiceRuleJsonParser.parseBehaviorOverridesFromOrgJson(rebuiltResp),
                    "session_rebuild",
                    resetToDefaultIfNull = true
                )
                updateState {
                    it.copy(
                        voiceSessionId = newSid,
                        pendingRuleChange = null,
                        ruleChangeSubmitting = false,
                        sseReconnecting = false,
                        offlineFallbackActive = false
                    )
                }
                syncMediaSessionState()
                startVoicePushStream(backoffMs = 0L)
            } else {
                val attempt = sse404RebuildAttempts.get()
                val nextDecision = VoiceWave2Logic.evaluateSse404Recovery(404, "voice_session_not_found", attempt)
                if (nextDecision.shouldRebuildSession) {
                    sse404RebuildAttempts.incrementAndGet()
                    rebuildVoiceSessionAndReconnectSse(nextDecision.delayMs)
                } else {
                    updateState { it.copy(sseReconnecting = false, offlineFallbackActive = true) }
                }
            }
        }
        synchronized(pushStreamLock) {
            if (gen == pushStreamGen.get()) pushReconnectJob = job else job.cancel()
        }
    }

    private fun refreshHotwordsAsync(hostId: String, pid: Long, tag: io.qzz.ifly.agychat.HostTag) {
        if (!VoicePluginProvider.isSupportedInBuild()) return
        hotwordsRefreshJob?.cancel()
        hotwordsRefreshJob = serviceScope.launch(Dispatchers.IO) {
            val payload = runCatching {
                AgyChatApp.instance.api.fetchVoiceHotwords(focusWtPid = pid, limit = 50, hostTag = tag)
            }.getOrNull() ?: return@launch
            if (!isActive || stopping.get() || !_state.value.running || boundHostId != hostId) return@launch
            val updatedFile = VoiceModelPluginStore.saveHotwordsIfChanged(
                context = this@VoiceSessionService,
                hostId = hostId,
                versionHash = payload.versionHash,
                items = payload.items
            )
            if (updatedFile != null) {
                val ok = runCatching { engine?.updateHotwords(updatedFile, 1.5f) == true }.getOrDefault(false)
                DiagLogStore.log("Voice", "hotwords refreshed hash=${payload.versionHash} count=${payload.items.size} reloaded=$ok")
            }
        }
    }

    private val mainLooperHandler = Handler(Looper.getMainLooper())

    private fun setupMediaSession() {
        mainLooperHandler.post {
            releaseMediaSessionInternal()
            if (stopping.get() || !_state.value.running) return@post
            try {
                val ms = MediaSession(this, "iFlyTermVoiceCall")
                ms.setCallback(object : MediaSession.Callback() {
                    override fun onPlay() {
                        if (micMutedFlag) handleUnmuteMicOnly() else handleTogglePause()
                    }

                    override fun onPause() {
                        if (_state.value.phase == Phase.SPEAKING) {
                            handleManualSendNow()
                        } else {
                            handleTogglePause()
                        }
                    }

                    override fun onStop() {
                        stopSessionAndSelf()
                    }

                    override fun onMediaButtonEvent(mediaButtonIntent: Intent): Boolean {
                        @Suppress("DEPRECATION")
                        val ev = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                            mediaButtonIntent.getParcelableExtra(Intent.EXTRA_KEY_EVENT, KeyEvent::class.java)
                        } else {
                            mediaButtonIntent.getParcelableExtra(Intent.EXTRA_KEY_EVENT)
                        }
                        if (ev != null && ev.action == KeyEvent.ACTION_DOWN && ev.repeatCount == 0) {
                            when (ev.keyCode) {
                                KeyEvent.KEYCODE_HEADSETHOOK, KeyEvent.KEYCODE_MEDIA_PLAY_PAUSE -> {
                                    if (_state.value.phase == Phase.SPEAKING) {
                                        handleManualSendNow()
                                    } else {
                                        handleTogglePause()
                                    }
                                    return true
                                }
                                KeyEvent.KEYCODE_MEDIA_STOP -> {
                                    stopSessionAndSelf()
                                    return true
                                }
                            }
                        }
                        return super.onMediaButtonEvent(mediaButtonIntent)
                    }
                }, mainLooperHandler)
                ms.isActive = true
                mediaSession = ms
                syncMediaSessionState()
            } catch (t: Throwable) {
                DiagLogStore.log("Voice", "MediaSession setup failed: ${t.javaClass.simpleName}: ${t.message?.take(100)}")
            }
        }
    }

    private fun syncMediaSessionState() {
        val ms = mediaSession ?: return
        val st = _state.value
        val pbState = when {
            !st.running -> PlaybackState.STATE_STOPPED
            st.micMuted || st.phase == Phase.PAUSED -> PlaybackState.STATE_PAUSED
            else -> PlaybackState.STATE_PLAYING
        }
        val statusLabel = when {
            st.focusState?.pendingAuthSummary != null -> "待审批确认"
            st.focusState?.pendingQuestionSummary != null -> "待回答选择题"
            st.pendingRuleChange != null -> "请确认规则变更"
            st.pttHolding -> "长说收音中"
            st.micMuted -> "已静音"
            st.phase == Phase.SPEAKING -> "播报中"
            else -> "拾音中"
        }
        runCatching {
            ms.setMetadata(
                MediaMetadata.Builder()
                    .putString(MediaMetadata.METADATA_KEY_TITLE, "iFlyTerm 语音 · $statusLabel")
                    .putString(MediaMetadata.METADATA_KEY_ARTIST, st.focusTitle.ifBlank { st.assistantName })
                    .build()
            )
            ms.setPlaybackState(
                PlaybackState.Builder()
                    .setActions(
                        PlaybackState.ACTION_PLAY or
                            PlaybackState.ACTION_PAUSE or
                            PlaybackState.ACTION_PLAY_PAUSE or
                            PlaybackState.ACTION_STOP
                    )
                    .setState(pbState, PlaybackState.PLAYBACK_POSITION_UNKNOWN, 1.0f)
                    .build()
            )
        }
    }

    private fun releaseMediaSessionInternal() {
        val ms = mediaSession ?: return
        mediaSession = null
        runCatching { ms.isActive = false }
        runCatching { ms.release() }
    }

    private fun releaseMediaSession() {
        if (Looper.myLooper() == Looper.getMainLooper()) {
            releaseMediaSessionInternal()
        } else {
            mainLooperHandler.post { releaseMediaSessionInternal() }
        }
    }

    private fun handleSetBtA2dpDecoupled(enabled: Boolean) {
        btA2dpDecoupledFlag = enabled
        VoiceModelPluginStore.setBluetoothA2dpDecoupled(this, enabled)
        val st = _state.value
        if (enabled && st.bluetoothHeadsetAvailable) {
            applyAudioRoutes(AudioOutputRoute.BLUETOOTH, AudioInputRoute.PHONE_MIC, announceHint = true)
        } else {
            applyAudioRoutes(desiredOutputRoute, desiredInputRoute, announceHint = true)
        }
    }

    private fun handleSetFreeThinkingMode(enabled: Boolean) {
        freeThinkingModeFlag = enabled
        VoiceModelPluginStore.setFreeThinkingMode(this, enabled)
        updateState {
            it.copy(
                freeThinkingMode = enabled,
                statusHint = if (enabled) "已开启长停顿思考模式（不易提前截断）" else "已切回标准停顿切分"
            )
        }
    }

    private fun handlePttHoldStart() {
        lastVoiceActivityAtMs = System.currentTimeMillis()
        proactivePushGate.markDialogActivity(monotonicNowMs())
        if (!_state.value.running || stopping.get()) return
        if (micMutedFlag) {
            handleUnmuteMicOnly()
        }
        pttHoldingFlag = true
        pttWatchdogJob?.cancel()
        pttWatchdogJob = serviceScope.launch {
            delay(120_000L)
            if (pttHoldingFlag && !stopping.get()) {
                DiagLogStore.log("Voice", "ptt watchdog auto-released after 120s")
                handlePttHoldEnd()
            }
        }
        val curPhase = _state.value.phase
        if (curPhase == Phase.SPEAKING || curPhase == Phase.THINKING) {
            updateState {
                it.copy(
                    pttHolding = true,
                    commitBufferProgress = 0f,
                    statusHint = "正在长说（松手立即发送）…"
                )
            }
            serviceScope.launch(Dispatchers.IO) {
                performBargeIn(
                    source = "manual_ptt",
                    preRoll = emptyList(),
                    eng = engine,
                    resetHint = "正在长说（松手立即发送）…"
                )
            }
            syncMediaSessionState()
            return
        }
        updateState {
            it.copy(
                pttHolding = true,
                commitBufferProgress = 0f,
                statusHint = "正在长说（松手立即发送）…"
            )
        }
        syncMediaSessionState()
    }

    private fun handlePttHoldEnd() {
        lastVoiceActivityAtMs = System.currentTimeMillis()
        proactivePushGate.markDialogActivity(monotonicNowMs())
        pttWatchdogJob?.cancel()
        pttWatchdogJob = null
        if (!pttHoldingFlag) return
        pttHoldingFlag = false
        updateState { it.copy(pttHolding = false) }
        if (_state.value.livePartialText.isNotBlank() && !micMutedFlag) {
            forceSendRequested = true
        }
        syncMediaSessionState()
    }

    private fun handlePauseDispatchCountdown() {
        if (_state.value.pendingDispatch == null) return
        cancelRevokeCountdown()
        updateState {
            it.copy(
                revokeCountdownMs = 0L,
                statusHint = "自动派发倒计时已暂停，可编辑微调或存入草稿"
            )
        }
    }

    private fun handleUpdateDispatchPrompt(newPrompt: String) {
        val clean = newPrompt.trim()
        val curDispatch = _state.value.pendingDispatch ?: return
        if (clean.isEmpty()) return
        if (VoiceWave2Logic.isForbiddenResetCommand(clean)) {
            updateState {
                it.copy(statusHint = "安全策略禁止将待派发指令修改为重置类命令（/clear、/reset、/new）")
            }
            return
        }
        cancelRevokeCountdown()
        val updated = curDispatch.copy(
            prompt = clean,
            summary = clean.take(120)
        )
        updateState {
            it.copy(
                pendingDispatch = updated,
                revokeCountdownMs = 0L,
                statusHint = "已更新待派发内容"
            )
        }
    }

    private fun handleSaveDispatchToDraft(overrideText: String) {
        val curDispatch = _state.value.pendingDispatch
        val draftText = overrideText.trim().ifEmpty { curDispatch?.prompt?.trim().orEmpty() }
        if (draftText.isEmpty()) return
        if (VoiceWave2Logic.isForbiddenResetCommand(draftText)) {
            updateState {
                it.copy(statusHint = "安全策略禁止将重置类指令（/clear、/reset、/new）写入草稿箱")
            }
            return
        }
        cancelRevokeCountdown()
        val targetConvId = curDispatch?.targetConvId?.ifBlank { focusConvId } ?: focusConvId
        val targetPid = curDispatch?.targetWtPid?.takeIf { it > 0L } ?: focusWtPid
        val hostId = boundHostId
        val hostEpoch = boundHostEpoch
        val persistedText = if (hostId.isNotBlank()) {
            io.qzz.ifly.agychat.data.ChatSessionStore.appendAndSaveVoiceDraft(
                hostId = hostId,
                hostEpoch = hostEpoch,
                conversationId = targetConvId,
                wtPid = targetPid,
                voiceText = draftText
            ) ?: draftText
        } else {
            draftText
        }
        val nextSeq = handoffDraftSeqCounter.incrementAndGet()
        updateState {
            it.copy(
                pendingDispatch = null,
                revokeCountdownMs = 0L,
                handoffDraftSeq = nextSeq,
                handoffDraftHostId = hostId,
                handoffDraftHostEpoch = hostEpoch,
                handoffDraftConvId = targetConvId,
                handoffDraftPid = targetPid,
                handoffDraftText = persistedText,
                statusHint = "已存入输入框草稿，可随时编辑或发送"
            )
        }
        serviceScope.launch(Dispatchers.IO) {
            runCatching {
                val tag = io.qzz.ifly.agychat.HostTag(hostId, hostEpoch)
                AgyChatApp.instance.api.saveServerDraft(
                    wtPid = targetPid,
                    conversationId = targetConvId,
                    text = persistedText,
                    hostTag = tag
                )
            }
        }
    }

    private fun stopVoicePushStream() {
        pushStreamGen.incrementAndGet()
        val oldCall: Call?
        synchronized(pushStreamLock) {
            pushStreamConnected = false
            pushReconnectJob?.cancel()
            pushReconnectJob = null
            oldCall = pushEventsCall
            pushEventsCall = null
        }
        runCatching { oldCall?.cancel() }
        updateState { cur ->
            if (cur.focusState == null) cur else cur.copy(focusState = null)
        }
    }

    private fun buildProactiveGateSnapshotLocked(
        isDirectMainSyncReply: Boolean
    ): ProactivePushIdleGate.DialogActivitySnapshot {
        val st = _state.value
        return ProactivePushIdleGate.DialogActivitySnapshot(
            running = st.running,
            stopping = stopping.get(),
            hangingUp = hangingUp.get(),
            audioFocusLost = audioFocusLost,
            pushBroadcastInFlight = pushBroadcastInFlight,
            phase = st.phase.toGatePhase(),
            pttHolding = pttHoldingFlag,
            hasPendingMuteFlush = hasPendingMuteFlush(),
            micMuted = micMutedFlag,
            latestPartial = latestPartial,
            lastVadSpeechAtMs = proactivePushGate.lastVadSpeechAtMs,
            hasActiveDialogTurn = !sseTurnDone.get() || activeSseCall != null,
            ttsPendingUtterances = ttsPendingUtterances.get(),
            revokeCountdownMs = st.revokeCountdownMs,
            confirmingDispatch = confirmingDispatchId.get() != null,
            lastDialogActivityAtMs = proactivePushGate.lastDialogActivityAtMs,
            lastProactivePushEndedAtMs = proactivePushGate.lastProactivePushEndedAtMs,
            isDirectMainSyncReply = isDirectMainSyncReply
        )
    }

    private fun handleIncomingMainReplyPush(event: VoiceMainReplyEvent) {
        val enqueueResult = synchronized(pushQueueLock) {
            proactivePushGate.enqueue(
                event = event,
                sessionGen = sessionBindGen.get(),
                currentEngineMode = VoiceModelPluginStore.getEngineMode(this),
                pushStreamConnected = pushStreamConnected,
                now = monotonicNowMs()
            )
        }
        if (enqueueResult.expiredDroppedCount > 0) {
            DiagLogStore.log(
                "Voice",
                "proactive push expired on enqueue count=${enqueueResult.expiredDroppedCount}"
            )
        }
        if (enqueueResult.duplicate ||
            enqueueResult.droppedForDisabled ||
            enqueueResult.droppedFallbackWhileConnected
        ) {
            if (event.traceId.isNotBlank()) {
                pendingPushPerfByTrace.remove(event.traceId)?.discardWithoutReporting()
            }
            return
        }
        tryDrainOrScheduleProactivePush()
    }

    private fun tryDrainOrScheduleProactivePush(): Boolean {
        var itemToSpeak: ProactivePushIdleGate.QueuedProactivePush? = null
        var reservedSlotGen = 0L
        var expiredDropped = 0
        var staleDropped = 0

        synchronized(pushQueueLock) {
            val nowMono = monotonicNowMs()
            val curSessionGen = sessionBindGen.get()
            val curEngineMode = VoiceModelPluginStore.getEngineMode(this)
            val peekRes = proactivePushGate.pruneAndPeekNext(
                currentSessionGen = curSessionGen,
                focusWtPid = focusWtPid,
                currentEngineMode = curEngineMode,
                pushStreamConnected = pushStreamConnected,
                now = nowMono
            )
            expiredDropped = peekRes.expiredCount
            staleDropped = peekRes.staleOrFallbackDroppedCount
            val candidate = peekRes.candidate
            if (candidate == null) {
                proactivePushTimerJob?.cancel()
                proactivePushTimerJob = null
            } else {
                val isDirectMain = ProactivePushIdleGate.isDirectMainSyncReply(candidate.event, curEngineMode)
                val snapshot = buildProactiveGateSnapshotLocked(isDirectMainSyncReply = isDirectMain)
                when (val decision = proactivePushGate.evaluateGate(snapshot, nowMono)) {
                    is ProactivePushIdleGate.GateDecision.AllowNow -> {
                        // Atomically claim playback slot under pushQueueLock to prevent TOCTOU double-broadcast.
                        proactivePushGate.removeQueued(candidate)
                        proactivePushTimerJob?.cancel()
                        proactivePushTimerJob = null
                        reservedSlotGen = pushSlotGen.incrementAndGet()
                        pushBroadcastInFlight = true
                        proactivePushGate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.PROACTIVE_PUSH)
                        updateState { cur ->
                            if (cur.phase == Phase.LISTENING || cur.phase == Phase.PAUSED) {
                                cur.copy(phase = Phase.SPEAKING)
                            } else {
                                cur
                            }
                        }
                        itemToSpeak = candidate
                    }
                    is ProactivePushIdleGate.GateDecision.Suppress -> {
                        val delayMs = decision.retryAfterMs.coerceAtLeast(50L)
                        proactivePushTimerJob?.cancel()
                        proactivePushTimerJob = serviceScope.launch(Dispatchers.IO) {
                            delay(delayMs)
                            if (!isActive || stopping.get() || hangingUp.get() || !_state.value.running) {
                                return@launch
                            }
                            if (curSessionGen != sessionBindGen.get()) {
                                return@launch
                            }
                            tryDrainOrScheduleProactivePush()
                        }
                    }
                    is ProactivePushIdleGate.GateDecision.DropDisabled -> {
                        proactivePushGate.removeQueued(candidate)
                        proactivePushTimerJob?.cancel()
                        proactivePushTimerJob = null
                    }
                }
            }
        }

        if (expiredDropped > 0 || staleDropped > 0) {
            DiagLogStore.log(
                "Voice",
                "proactive push pruned expired=$expiredDropped stale=$staleDropped"
            )
        }

        val ready = itemToSpeak ?: return false
        speakMainReplyPush(ready, reservedSlotGen)
        return true
    }

    private fun clearPushBroadcastInFlight() {
        synchronized(pushQueueLock) {
            pushBroadcastInFlight = false
            pushSlotGen.incrementAndGet()
            if (proactivePushGate.activeSpeechOrigin == ProactivePushIdleGate.ActiveSpeechOrigin.PROACTIVE_PUSH) {
                proactivePushGate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.NONE)
            }
        }
    }

    private fun releasePushSlotIfOwned(slotGen: Long) {
        synchronized(pushQueueLock) {
            if (pushSlotGen.get() == slotGen) {
                pushBroadcastInFlight = false
                pushSlotGen.incrementAndGet()
                if (proactivePushGate.activeSpeechOrigin == ProactivePushIdleGate.ActiveSpeechOrigin.PROACTIVE_PUSH) {
                    proactivePushGate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.NONE)
                }
            }
        }
    }

    /**
     * Safely recovers from a stranded [Phase.SPEAKING] / [Phase.THINKING] state (e.g. when
     * `AUDIOFOCUS_LOSS` or a generation race aborts [speakMainReplyPush] or an in-flight SSE turn
     * before any TTS drains) strictly when no dialog turn, proactive push slot, or pending TTS
     * utterance remains active.
     */
    private fun recoverStuckSpeakingPhaseIfIdle(reason: String) {
        var recovered = false
        var prevPhase = Phase.SPEAKING
        val targetPhase = Phase.LISTENING
        synchronized(pushQueueLock) {
            val curPhase = _state.value.phase
            val isStuckActivePhase = curPhase == Phase.SPEAKING || curPhase == Phase.THINKING
            if (!stopping.get() &&
                !hangingUp.get() &&
                _state.value.running &&
                isStuckActivePhase &&
                !pushBroadcastInFlight &&
                sseTurnDone.get() &&
                activeSseCall == null &&
                ttsPendingUtterances.get() == 0
            ) {
                val muted = micMutedFlag
                val fallbackHint = if (muted) "麦已静音 · 持续播报主会话新回复" else "聆听中..."
                proactivePushGate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.NONE)
                updateState { cur ->
                    val stillStuck = cur.phase == Phase.SPEAKING || cur.phase == Phase.THINKING
                    if (!stillStuck || !cur.running || stopping.get() || hangingUp.get()) {
                        cur
                    } else {
                        prevPhase = cur.phase
                        recovered = true
                        cur.copy(
                            phase = targetPhase,
                            livePartialText = "",
                            commitBufferProgress = 0f,
                            statusHint = fallbackHint
                        )
                    }
                }
            }
        }
        if (recovered) {
            DiagLogStore.log(
                "Voice",
                "recovered stuck $prevPhase phase -> $targetPhase reason=$reason micMuted=$micMutedFlag"
            )
            updateNotification(
                if (micMutedFlag) "麦已静音 · 持续播报主会话新回复" else "聆听中 · 麦克风收音中"
            )
        }
    }

    private fun speakMainReplyPush(
        queued: ProactivePushIdleGate.QueuedProactivePush,
        slotGen: Long
    ) {
        val event = queued.event
        val removedPushPerf = if (event.traceId.isNotBlank()) {
            pendingPushPerfByTrace.remove(event.traceId)
        } else {
            null
        }
        if (slotGen != pushSlotGen.get() ||
            queued.sessionGen != sessionBindGen.get() ||
            hangingUp.get() || stopping.get() || !_state.value.running || audioFocusLost
        ) {
            removedPushPerf?.finishAndReport("cancelled")
            releasePushSlotIfOwned(slotGen)
            recoverStuckSpeakingPhaseIfIdle("push_entry_abort")
            return
        }
        val summary = proactivePushGate.formatSpokenSummary(
            item = queued,
            currentEngineMode = VoiceModelPluginStore.getEngineMode(this)
        )
        if (summary.isEmpty()) {
            removedPushPerf?.finishAndReport("cancelled")
            releasePushSlotIfOwned(slotGen)
            if (_state.value.phase == Phase.SPEAKING) {
                enterListeningAfterTurn()
            } else {
                tryDrainOrScheduleProactivePush()
            }
            return
        }
        lastVoiceActivityAtMs = System.currentTimeMillis()
        val entryId = "push_${event.messageKey.takeLast(12)}"
        val pushPerf = if (perfTraceEnabled && removedPushPerf != null) {
            removedPushPerf.also {
                it.markPushReceived(summary.length)
                activeTurnPerfRef.getAndSet(it)?.finishAndReport("interrupted")
            }
        } else {
            removedPushPerf?.discardWithoutReporting()
            null
        }
        DiagLogStore.log(
            "Voice",
            "broadcasting main_reply key=${event.messageKey} src=${event.source} merged=${queued.mergedCount} pid=${event.wtPid} fromDispatch=${event.fromVoiceDispatch} decision=${event.hasDecision} chars=${summary.length}"
        )
        // Re-verify slotGen immediately before stopping playback (TOCTOU guard #1) and atomically
        // inside stopPlaybackOnly under ttsLock/playerLock so a stale push can never kill a new turn.
        if (slotGen != pushSlotGen.get() || queued.sessionGen != sessionBindGen.get()) {
            pushPerf?.finishAndReport("cancelled")
            releasePushSlotIfOwned(slotGen)
            recoverStuckSpeakingPhaseIfIdle("push_pre_stop_stale")
            return
        }
        if (!stopPlaybackOnly(preservePushSlot = true, expectedPushSlotGen = slotGen)) {
            pushPerf?.finishAndReport("cancelled")
            releasePushSlotIfOwned(slotGen)
            recoverStuckSpeakingPhaseIfIdle("push_stop_playback_stale")
            return
        }
        var abortedInBargeIn = false
        synchronized(bargeInLock) {
            if (slotGen != pushSlotGen.get() || queued.sessionGen != sessionBindGen.get()) {
                abortedInBargeIn = true
            } else {
                currentAssistantEntryId = entryId
                currentAssistantTurnId = "" // Do not overwrite previous user-initiated turn_id on barge-in.
                currentAssistantPlayedText = ""
            }
        }
        if (abortedInBargeIn) {
            pushPerf?.finishAndReport("cancelled")
            releasePushSlotIfOwned(slotGen)
            recoverStuckSpeakingPhaseIfIdle("push_bargein_stale")
            return
        }
        upsertAssistantEntry(entryId, "[播报] $summary")
        val assistantName = _state.value.assistantName.ifBlank { VoiceModelPluginStore.getAssistantName(this) }
        val speakHint = when {
            micMutedFlag -> "$assistantName 汇报主会话（麦已静音）"
            event.hasDecision -> "$assistantName 汇报待决策事项（开口可打断）"
            else -> "$assistantName 汇报主会话进展（开口可打断）"
        }
        updateState {
            if (slotGen != pushSlotGen.get()) {
                it
            } else {
                it.copy(
                    phase = Phase.SPEAKING,
                    statusHint = speakHint
                )
            }
        }
        updateNotification(if (micMutedFlag) "汇报中（麦已静音）" else "$assistantName 汇报主会话进展...")

        // Re-verify slotGen under ttsLock right before enqueueTtsSentence (TOCTOU guard #2).
        val gen = synchronized(ttsLock) {
            if (slotGen != pushSlotGen.get() ||
                queued.sessionGen != sessionBindGen.get() ||
                stopping.get() ||
                hangingUp.get()
            ) {
                -1L
            } else {
                sseTurnDone.set(true)
                ttsGeneration.get()
            }
        }
        if (gen < 0L) {
            pushPerf?.finishAndReport("cancelled")
            releasePushSlotIfOwned(slotGen)
            recoverStuckSpeakingPhaseIfIdle("push_pre_enqueue_stale")
            return
        }
        val chunker = SpokenSentenceChunker()
        val chunks = ArrayList<String>()
        chunks.addAll(chunker.push(summary))
        val tail = chunker.flush()
        if (tail.isNotEmpty()) chunks.add(tail)
        var enqueuedAny = false
        for (c in chunks) {
            if (slotGen != pushSlotGen.get()) break
            if (enqueueTtsSentence(c, gen, perf = pushPerf)) enqueuedAny = true
        }
        if (!enqueuedAny) {
            if (slotGen == pushSlotGen.get()) {
                pushPerf?.finishAndReport("ok")
                enterListeningAfterTurn()
            } else {
                pushPerf?.finishAndReport("cancelled")
                releasePushSlotIfOwned(slotGen)
                recoverStuckSpeakingPhaseIfIdle("push_enqueue_stale")
            }
        }
    }

    private fun startIdleBatteryWatchdog() {
        idleWatchdogJob?.cancel()
        idleWatchdogJob = serviceScope.launch {
            while (isActive && !stopping.get() && !hangingUp.get()) {
                delay(30_000L)
                if (stopping.get() || hangingUp.get()) break
                val st = _state.value
                if (!st.running) break
                val idleEligible = st.phase == Phase.LISTENING || st.phase == Phase.PAUSED
                if (idleEligible && lastVoiceActivityAtMs > 0L) {
                    val nowMs = System.currentTimeMillis()
                    val idleMs = nowMs - lastVoiceActivityAtMs
                    // Gentle one-time reminder (~90s) if a non-expired requirement draft has been left unanswered.
                    val pending = st.pendingDispatch
                    val pushInFlight = synchronized(pushQueueLock) { pushBroadcastInFlight }
                    if (st.phase == Phase.LISTENING && !micMutedFlag && !audioFocusLost &&
                        latestPartial.isBlank() && st.livePartialText.isBlank() &&
                        st.revokeCountdownMs == 0L && confirmingDispatchId.get() == null && !pushInFlight &&
                        pending != null &&
                        (pending.expiresAtMs <= 0L || nowMs < pending.expiresAtMs) &&
                        idleMs >= 90_000L &&
                        remindedPendingDispatchId != pending.dispatchId
                    ) {
                        remindedPendingDispatchId = pending.dispatchId
                        val reminder = VoiceTurnController.buildPendingDraftIdleReminder(pending.summary)
                        appendEntry("assistant", reminder)
                        // Switch to SPEAKING before enqueueing so speaker AEC/barge-in gate protects
                        // against self-capture, without refreshing lastVoiceActivityAtMs (preserves 15m auto-stop).
                        updateState {
                            it.copy(
                                phase = Phase.SPEAKING,
                                statusHint = "提醒待确认需求..."
                            )
                        }
                        if (!speakQuickPrompt(reminder, ProactivePushIdleGate.ActiveSpeechOrigin.SYSTEM_REMINDER)) {
                            updateState {
                                it.copy(
                                    phase = Phase.LISTENING,
                                    statusHint = "聆听中..."
                                )
                            }
                            tryDrainOrScheduleProactivePush()
                        }
                        continue
                    }
                    val limitMs = if (micMutedFlag) IDLE_AUTO_STOP_MUTED_MS else IDLE_AUTO_STOP_MS
                    if (idleMs >= limitMs) {
                        DiagLogStore.log("Voice", "idle timeout (${idleMs / 1000}s, muted=$micMutedFlag), auto-stopping voice call to save battery")
                        val timeoutMsg = if (micMutedFlag) {
                            "静音收听已连续 60 分钟无新回复，已自动挂断省电"
                        } else {
                            "已连续 15 分钟无语音交互，已自动挂断省电"
                        }
                        appendEntry("system", timeoutMsg)
                        stopSessionAndSelf()
                        break
                    }
                }
            }
        }
    }

    private fun handleToggleSpeaker() {
        lastVoiceActivityAtMs = System.currentTimeMillis()
        val am = audioManager ?: return
        refreshAvailableAudioDevices(am)
        val st = _state.value
        val nextOutput = when {
            st.bluetoothHeadsetAvailable -> when (st.audioOutputRoute) {
                AudioOutputRoute.BLUETOOTH -> AudioOutputRoute.SPEAKER
                AudioOutputRoute.SPEAKER -> AudioOutputRoute.EARPIECE
                else -> AudioOutputRoute.BLUETOOTH
            }
            st.wiredHeadsetAvailable -> when (st.audioOutputRoute) {
                AudioOutputRoute.WIRED -> AudioOutputRoute.SPEAKER
                else -> AudioOutputRoute.WIRED
            }
            else -> if (st.audioOutputRoute == AudioOutputRoute.SPEAKER) {
                AudioOutputRoute.EARPIECE
            } else {
                AudioOutputRoute.SPEAKER
            }
        }
        val nextInput = when (nextOutput) {
            AudioOutputRoute.BLUETOOTH -> AudioInputRoute.BLUETOOTH
            AudioOutputRoute.WIRED -> if (st.wiredHeadsetHasMic) AudioInputRoute.WIRED else AudioInputRoute.PHONE_MIC
            AudioOutputRoute.SPEAKER, AudioOutputRoute.EARPIECE ->
                if (desiredInputRoute == AudioInputRoute.BLUETOOTH) AudioInputRoute.PHONE_MIC else desiredInputRoute
        }
        applyAudioRoutes(nextOutput, nextInput, announceHint = true)
    }

    private fun handleSetAudioOutput(routeKey: String) {
        lastVoiceActivityAtMs = System.currentTimeMillis()
        val am = audioManager ?: return
        refreshAvailableAudioDevices(am)
        val st = _state.value
        val targetOut = when (routeKey) {
            ROUTE_BLUETOOTH -> if (st.bluetoothHeadsetAvailable) AudioOutputRoute.BLUETOOTH else return
            ROUTE_WIRED -> if (st.wiredHeadsetAvailable) AudioOutputRoute.WIRED else return
            ROUTE_EARPIECE -> AudioOutputRoute.EARPIECE
            else -> AudioOutputRoute.SPEAKER
        }
        val targetIn = when (targetOut) {
            AudioOutputRoute.BLUETOOTH -> {
                // Keep PHONE_MIC if user already explicitly chose phone mic; otherwise auto-pair BT mic too.
                if (desiredInputRoute == AudioInputRoute.PHONE_MIC && st.audioOutputRoute == AudioOutputRoute.BLUETOOTH) {
                    AudioInputRoute.PHONE_MIC
                } else {
                    AudioInputRoute.BLUETOOTH
                }
            }
            AudioOutputRoute.WIRED -> {
                if (st.wiredHeadsetHasMic && desiredInputRoute != AudioInputRoute.PHONE_MIC) {
                    AudioInputRoute.WIRED
                } else {
                    AudioInputRoute.PHONE_MIC
                }
            }
            AudioOutputRoute.SPEAKER, AudioOutputRoute.EARPIECE -> {
                // Leaving Bluetooth SCO disables BT HFP mic on Android; fall back mic to wired/phone cleanly.
                if (desiredInputRoute == AudioInputRoute.BLUETOOTH) {
                    if (st.wiredHeadsetHasMic) AudioInputRoute.WIRED else AudioInputRoute.PHONE_MIC
                } else {
                    desiredInputRoute
                }
            }
        }
        applyAudioRoutes(targetOut, targetIn, announceHint = true)
    }

    private fun handleSetAudioInput(routeKey: String) {
        lastVoiceActivityAtMs = System.currentTimeMillis()
        val am = audioManager ?: return
        refreshAvailableAudioDevices(am)
        val st = _state.value
        val targetIn = when (routeKey) {
            ROUTE_BLUETOOTH -> if (st.bluetoothHeadsetAvailable) AudioInputRoute.BLUETOOTH else return
            ROUTE_WIRED -> if (st.wiredHeadsetHasMic) AudioInputRoute.WIRED else return
            else -> AudioInputRoute.PHONE_MIC
        }
        // On Android HFP/BLE, using the Bluetooth headset microphone requires activating the
        // Bluetooth communication device (which simultaneously routes call output to the Bluetooth headset).
        val targetOut = if (targetIn == AudioInputRoute.BLUETOOTH) {
            AudioOutputRoute.BLUETOOTH
        } else {
            desiredOutputRoute
        }
        applyAudioRoutes(targetOut, targetIn, announceHint = true)
    }

    private fun applyAudioOutputRoute() {
        applyAudioRoutes(desiredOutputRoute, desiredInputRoute, announceHint = false)
    }

    private fun applyAudioRoutes(
        targetOutput: AudioOutputRoute,
        targetInput: AudioInputRoute,
        announceHint: Boolean
    ) {
        val am = audioManager ?: return
        refreshAvailableAudioDevices(am)
        val stNow = _state.value

        var effOut = targetOutput
        if (effOut == AudioOutputRoute.BLUETOOTH && !stNow.bluetoothHeadsetAvailable) {
            effOut = if (stNow.wiredHeadsetAvailable) AudioOutputRoute.WIRED else AudioOutputRoute.SPEAKER
        } else if (effOut == AudioOutputRoute.WIRED && !stNow.wiredHeadsetAvailable) {
            effOut = AudioOutputRoute.SPEAKER
        }

        var effIn = targetInput
        val useBtA2dpDecoupled = btA2dpDecoupledFlag && effOut == AudioOutputRoute.BLUETOOTH && stNow.bluetoothHeadsetAvailable
        if (useBtA2dpDecoupled) {
            effIn = AudioInputRoute.PHONE_MIC
        } else {
            if (effIn == AudioInputRoute.BLUETOOTH && !stNow.bluetoothHeadsetAvailable) {
                effIn = if (stNow.wiredHeadsetHasMic) AudioInputRoute.WIRED else AudioInputRoute.PHONE_MIC
            } else if (effIn == AudioInputRoute.WIRED && !stNow.wiredHeadsetHasMic) {
                effIn = AudioInputRoute.PHONE_MIC
            }
            // Enforce HFP duplex invariant: BT mic requires BT comm link.
            if (effIn == AudioInputRoute.BLUETOOTH) {
                effOut = AudioOutputRoute.BLUETOOTH
            }
        }

        desiredOutputRoute = effOut
        desiredInputRoute = effIn
        bargeInGate.requestResetFromAnyThread()
        svResetPending.set(true)

        var btRouted = false
        var appliedInputType = -1
        var legacyScoPending = false
        synchronized(audioLifecycleLock) {
            if (stopping.get() || !_state.value.running) return
            legacyScoTimeoutJob?.cancel()
            legacyScoTimeoutJob = null
            usingLegacyScoFallback = false
            runCatching {
                if (useBtA2dpDecoupled) {
                    // Bluetooth A2DP high-fidelity output + phone built-in mic decoupling (avoids low-bitrate HFP SCO).
                    am.isBluetoothScoOn = false
                    am.stopBluetoothSco()
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                        am.clearCommunicationDevice()
                    }
                    @Suppress("DEPRECATION")
                    am.isSpeakerphoneOn = false
                    am.mode = AudioManager.MODE_NORMAL
                    btRouted = true
                } else {
                    // Always stay in MODE_IN_COMMUNICATION during a voice call so Android HAL hardware
                    // AcousticEchoCanceler and Bluetooth HFP/BLE communication routing work cleanly.
                    am.mode = AudioManager.MODE_IN_COMMUNICATION
                }

                if (effOut == AudioOutputRoute.BLUETOOTH && !useBtA2dpDecoupled) {
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                        val btDev = findBluetoothCommDevice(am)
                        if (btDev != null) {
                            @Suppress("DEPRECATION")
                            am.isSpeakerphoneOn = false
                            btRouted = runCatching { am.setCommunicationDevice(btDev) }.getOrDefault(false)
                        }
                    }
                    if (!btRouted) {
                        val canLegacySco = Build.VERSION.SDK_INT < Build.VERSION_CODES.S ||
                            ContextCompat.checkSelfPermission(this, Manifest.permission.BLUETOOTH_CONNECT) == PackageManager.PERMISSION_GRANTED
                        if (canLegacySco && am.isBluetoothScoAvailableOffCall && hasConnectedBluetoothScoHeadset(am)) {
                            runCatching {
                                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                                    am.clearCommunicationDevice()
                                }
                                @Suppress("DEPRECATION")
                                am.isSpeakerphoneOn = false
                                am.startBluetoothSco()
                                am.isBluetoothScoOn = true
                                usingLegacyScoFallback = true
                                legacyScoPending = true
                                btRouted = true
                            }
                        }
                    }
                    if (!btRouted) {
                        // Fallback gracefully if BT headset refused communication link.
                        effOut = if (stNow.wiredHeadsetAvailable) AudioOutputRoute.WIRED else AudioOutputRoute.SPEAKER
                        effIn = if (effIn == AudioInputRoute.BLUETOOTH) {
                            if (stNow.wiredHeadsetHasMic) AudioInputRoute.WIRED else AudioInputRoute.PHONE_MIC
                        } else effIn
                        desiredOutputRoute = effOut
                        desiredInputRoute = effIn
                    }
                }

                if (effOut != AudioOutputRoute.BLUETOOTH) {
                    runCatching {
                        am.isBluetoothScoOn = false
                        am.stopBluetoothSco()
                    }
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                        val avail = runCatching { am.availableCommunicationDevices }.getOrDefault(emptyList())
                        val targetDev = when (effOut) {
                            AudioOutputRoute.WIRED -> avail.firstOrNull {
                                it.type == AudioDeviceInfo.TYPE_WIRED_HEADSET ||
                                    it.type == AudioDeviceInfo.TYPE_WIRED_HEADPHONES ||
                                    it.type == AudioDeviceInfo.TYPE_USB_HEADSET
                            }
                            AudioOutputRoute.SPEAKER -> avail.firstOrNull {
                                it.type == AudioDeviceInfo.TYPE_BUILTIN_SPEAKER
                            }
                            AudioOutputRoute.EARPIECE -> avail.firstOrNull {
                                it.type == AudioDeviceInfo.TYPE_BUILTIN_EARPIECE
                            }
                            AudioOutputRoute.BLUETOOTH -> null
                        }
                        if (targetDev != null) {
                            runCatching { am.setCommunicationDevice(targetDev) }
                        } else {
                            runCatching { am.clearCommunicationDevice() }
                        }
                        @Suppress("DEPRECATION")
                        am.isSpeakerphoneOn = (effOut == AudioOutputRoute.SPEAKER)
                    } else {
                        @Suppress("DEPRECATION")
                        am.isSpeakerphoneOn = (effOut == AudioOutputRoute.SPEAKER)
                    }
                }
            }
            appliedInputType = applyPreferredMicInput(am, effIn)
            if (legacyScoPending) {
                legacyScoTimeoutJob = serviceScope.launch {
                    delay(3000L)
                    if (!stopping.get() && _state.value.running && usingLegacyScoFallback) {
                        usingLegacyScoFallback = false
                        val fbOut = if (_state.value.wiredHeadsetAvailable) AudioOutputRoute.WIRED else AudioOutputRoute.SPEAKER
                        val fbIn = if (_state.value.wiredHeadsetHasMic) AudioInputRoute.WIRED else AudioInputRoute.PHONE_MIC
                        applyAudioRoutes(fbOut, fbIn, announceHint = false)
                    }
                }
            }
        }
        val btLabel = stNow.bluetoothHeadsetName.ifBlank { "蓝牙耳机" }
        val hint = if (announceHint) {
            val outText = when (effOut) {
                AudioOutputRoute.BLUETOOTH -> btLabel
                AudioOutputRoute.WIRED -> "有线耳机"
                AudioOutputRoute.SPEAKER -> "扬声器"
                AudioOutputRoute.EARPIECE -> "手机听筒"
            }
            val inText = when (effIn) {
                AudioInputRoute.BLUETOOTH -> "蓝牙耳机麦"
                AudioInputRoute.WIRED -> "有线耳机麦"
                AudioInputRoute.PHONE_MIC -> "手机麦克风"
            }
            "已切换：输出 $outText · 麦克风 $inText"
        } else {
            null
        }
        DiagLogStore.log(
            "Voice",
            "audioRoute out=$effOut in=$effIn btRouted=$btRouted btAvail=${stNow.bluetoothHeadsetAvailable} wiredAvail=${stNow.wiredHeadsetAvailable} recPref=$appliedInputType"
        )
        updateState {
            it.copy(
                bluetoothScoActive = btRouted && !useBtA2dpDecoupled,
                bluetoothA2dpMode = useBtA2dpDecoupled,
                speakerOn = (effOut == AudioOutputRoute.SPEAKER),
                audioOutputRoute = effOut,
                audioInputRoute = effIn,
                statusHint = hint ?: it.statusHint
            )
        }
    }

    private fun applyPreferredMicInput(am: AudioManager, inputRoute: AudioInputRoute): Int {
        val rec = audioRecord ?: return -1
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.M) return -1
        val inputs = runCatching { am.getDevices(AudioManager.GET_DEVICES_INPUTS) }.getOrNull().orEmpty()
        val preferred: AudioDeviceInfo? = when (inputRoute) {
            AudioInputRoute.BLUETOOTH -> inputs.firstOrNull {
                it.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                    (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S && it.type == AudioDeviceInfo.TYPE_BLE_HEADSET)
            }
            AudioInputRoute.WIRED -> inputs.firstOrNull {
                it.type == AudioDeviceInfo.TYPE_WIRED_HEADSET ||
                    it.type == AudioDeviceInfo.TYPE_USB_HEADSET
            }
            AudioInputRoute.PHONE_MIC -> inputs.firstOrNull {
                it.type == AudioDeviceInfo.TYPE_BUILTIN_MIC
            }
        }
        runCatching { rec.preferredDevice = preferred }
        return preferred?.type ?: -1
    }

    private fun findBluetoothCommDevice(am: AudioManager): AudioDeviceInfo? {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.S) return null
        val avail = runCatching { am.availableCommunicationDevices }.getOrDefault(emptyList())
        return avail.firstOrNull { it.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO }
            ?: avail.firstOrNull { it.type == AudioDeviceInfo.TYPE_BLE_HEADSET }
    }

    private fun refreshAvailableAudioDevices(am: AudioManager) {
        var btAvail = false
        var btName = ""
        var wiredAvail = false
        var wiredHasMic = false

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            val commDevs = runCatching { am.availableCommunicationDevices }.getOrDefault(emptyList())
            val btComm = commDevs.firstOrNull {
                it.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO || it.type == AudioDeviceInfo.TYPE_BLE_HEADSET
            }
            if (btComm != null) {
                btAvail = true
                btName = btComm.productName?.toString()?.trim().orEmpty().take(24)
            }
            if (commDevs.any {
                    it.type == AudioDeviceInfo.TYPE_WIRED_HEADSET ||
                        it.type == AudioDeviceInfo.TYPE_WIRED_HEADPHONES ||
                        it.type == AudioDeviceInfo.TYPE_USB_HEADSET
                }
            ) {
                wiredAvail = true
            }
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
            val outputs = runCatching { am.getDevices(AudioManager.GET_DEVICES_OUTPUTS) }.getOrNull().orEmpty()
            val btOut = outputs.firstOrNull {
                it.type == AudioDeviceInfo.TYPE_BLUETOOTH_A2DP ||
                    it.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                    (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S && it.type == AudioDeviceInfo.TYPE_BLE_HEADSET)
            }
            if (btOut != null) {
                btAvail = true
                if (btName.isBlank()) {
                    btName = btOut.productName?.toString()?.trim().orEmpty().take(24)
                }
            }
            if (outputs.any {
                    it.type == AudioDeviceInfo.TYPE_WIRED_HEADSET ||
                        it.type == AudioDeviceInfo.TYPE_WIRED_HEADPHONES ||
                        it.type == AudioDeviceInfo.TYPE_USB_HEADSET
                }
            ) {
                wiredAvail = true
            }
            val inputs = runCatching { am.getDevices(AudioManager.GET_DEVICES_INPUTS) }.getOrNull().orEmpty()
            wiredHasMic = inputs.any {
                it.type == AudioDeviceInfo.TYPE_WIRED_HEADSET || it.type == AudioDeviceInfo.TYPE_USB_HEADSET
            }
        }
        updateState {
            it.copy(
                bluetoothHeadsetAvailable = btAvail,
                bluetoothHeadsetName = btName,
                wiredHeadsetAvailable = wiredAvail,
                wiredHeadsetHasMic = wiredHasMic
            )
        }
    }

    private fun hasWiredHeadsetConnected(am: AudioManager): Boolean {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
            val devices = runCatching { am.getDevices(AudioManager.GET_DEVICES_OUTPUTS) }.getOrNull() ?: return false
            return devices.any { dev ->
                dev.type == AudioDeviceInfo.TYPE_WIRED_HEADSET ||
                    dev.type == AudioDeviceInfo.TYPE_WIRED_HEADPHONES ||
                    dev.type == AudioDeviceInfo.TYPE_USB_HEADSET
            }
        }
        return false
    }

    private fun resetAssistantTurnTracking(clearPendingInterrupted: Boolean) {
        synchronized(bargeInLock) {
            currentAssistantEntryId = ""
            currentAssistantTurnId = ""
            currentAssistantPlayedText = ""
            playbackStartedAtMs = 0L
            if (clearPendingInterrupted) {
                pendingInterruptedSpokenText = ""
                pendingInterruptedTurnId = ""
            }
        }
    }

    private fun isHardwareAecActive(): Boolean {
        val a = aec ?: return false
        return runCatching { a.enabled }.getOrDefault(false)
    }

    private fun handleManualSendNow() {
        if (hangingUp.get() || stopping.get()) return
        lastVoiceActivityAtMs = System.currentTimeMillis()
        val cur = _state.value.phase
        if (cur == Phase.SPEAKING || cur == Phase.THINKING) {
            val stopHint = if (micMutedFlag) "已停止播报（麦仍静音）" else "已打断，请说"
            serviceScope.launch(Dispatchers.IO) {
                performBargeIn(
                    source = "manual",
                    preRoll = emptyList(),
                    eng = engine,
                    resetHint = stopHint
                )
            }
            return
        }
        if (micMutedFlag || cur == Phase.PAUSED) {
            return
        }
        if (latestPartial.isNotBlank()) {
            forceSendRequested = true
        }
    }

    private fun performBargeIn(
        source: String,
        preRoll: List<FloatArray>,
        eng: VoicePluginEngine?,
        resetHint: String = "已打断，继续听你说...",
        echoGuardMs: Long = 0L,
        expectedTurnGen: Long? = null,
        onConfirmedInLock: (() -> Long)? = null
    ): Boolean {
        synchronized(bargeInLock) {
            if (hangingUp.get() || stopping.get()) return false
            val prevPhase = _state.value.phase
            if (prevPhase != Phase.SPEAKING && prevPhase != Phase.THINKING) return false
            if (expectedTurnGen != null && expectedTurnGen != speakingTurnGen.get()) return false
            val resolvedEchoGuardMs = onConfirmedInLock?.invoke() ?: echoGuardMs
            speakingTurnGen.incrementAndGet()
            val isManual = source == "manual" || source == "manual_ptt"
            if (isManual) {
                bargeInGate.onManualBargeIn()
            }
            activeTurnPerfRef.getAndSet(null)?.finishAndReport("barge_in")
            resetUtterancePerfCounters()
            DiagLogStore.log(
                "Voice",
                "bargeIn source=$source prevPhase=$prevPhase preRollFrames=${preRoll.size} echoGuardMs=$resolvedEchoGuardMs aec=${isHardwareAecActive()}"
            )
            interruptPlaybackAndUpstream()

            // Annotate the interrupted assistant reply in local transcript & queue server annotation for next turn.
            // Quick system receipts (currentAssistantTurnId == "") never corrupt prior completed assistant turns.
            val interruptedEntryId = currentAssistantEntryId
            val interruptedTurnId = currentAssistantTurnId
            val playedSoFar = currentAssistantPlayedText.trim()
            currentAssistantEntryId = ""
            currentAssistantTurnId = ""
            currentAssistantPlayedText = ""
            if (interruptedEntryId.isNotBlank()) {
                markAssistantEntryInterrupted(interruptedEntryId, playedSoFar)
            }
            if (interruptedTurnId.isNotBlank()) {
                pendingInterruptedTurnId = interruptedTurnId
                pendingInterruptedSpokenText = when {
                    playedSoFar.isNotEmpty() -> playedSoFar.take(180)
                    prevPhase == Phase.THINKING -> "[思考阶段被打断]"
                    else -> "[播报初期被打断]"
                }
            }

            pendingMuteFlushEpoch.set(-1L)
            utteranceResetPending.set(false)
            synchronized(utteranceCommitLock) {
                utteranceEpoch.incrementAndGet()
                svResetPending.set(true)
                listeningSvQueue.clearAndRelease()
                eng?.resetUtterance()
                latestPartial = ""
                bufferStartedAtMs = 0L
                forceSendRequested = false
                val nowMs = System.currentTimeMillis()
                // Manual barge-in captures immediately; auto barge-in retains 140..260ms echo guard.
                echoGuardUntilMs = if (!isManual && resolvedEchoGuardMs > 0L) nowMs + resolvedEchoGuardMs else 0L
                lastSpeechAtMs = if (!micMutedFlag && preRoll.isNotEmpty()) nowMs else 0L
                lastVoiceActivityAtMs = nowMs
                proactivePushGate.markBargeIn(monotonicNowMs())
            }

            // Replay short clean pre-roll frames (headset or hardware-AEC active) only if uplink mic is active.
            var recoveredPartial = ""
            if (!micMutedFlag && eng != null && preRoll.isNotEmpty()) {
                for (frame in preRoll) {
                    if (micMutedFlag) break
                    val res = eng.feedAudio(frame, 16000)
                    if (res.partialText.isNotBlank()) {
                        recoveredPartial = res.partialText
                    }
                }
            }
            val mutedNow = micMutedFlag
            val effectivePartial = if (mutedNow) "" else recoveredPartial
            if (effectivePartial.isNotBlank()) {
                latestPartial = effectivePartial
            } else if (mutedNow) {
                latestPartial = ""
                lastSpeechAtMs = 0L
            }

            updateState {
                it.copy(
                    phase = Phase.LISTENING,
                    livePartialText = effectivePartial,
                    commitBufferProgress = 0f,
                    statusHint = if (mutedNow) "已停止播报（麦仍静音）" else resetHint
                )
            }
            updateNotification(if (mutedNow) "麦已静音 · 播报正常" else "聆听中 · 麦克风收音中")
            return true
        }
    }

    private fun markAssistantEntryInterrupted(entryId: String, playedSoFar: String) {
        updateState { st ->
            val idx = st.entries.indexOfLast { it.id == entryId }
            if (idx < 0) return@updateState st
            val old = st.entries[idx]
            if (old.text.endsWith("[已打断]")) return@updateState st
            val displayBase = if (playedSoFar.isNotBlank() && playedSoFar.length < old.text.length) {
                playedSoFar
            } else {
                old.text.trimEnd()
            }
            val annotated = if (displayBase.isBlank()) "[已打断]" else "$displayBase [已打断]"
            val list = st.entries.toMutableList()
            list[idx] = old.copy(text = annotated)
            st.copy(entries = list)
        }
    }

    private fun handleHardwareDoubleTap() {
        if (hangingUp.get() || stopping.get()) return
        lastVoiceActivityAtMs = System.currentTimeMillis()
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
        audioManager?.let { applyPreferredMicInput(it, desiredInputRoute) }
        recording.set(true)
        rec.startRecording()

        val t = Thread({
            runCatching { android.os.Process.setThreadPriority(android.os.Process.THREAD_PRIORITY_AUDIO) }
            val shortBuf = ShortArray(640) // 40ms @ 16kHz (~25Hz low-latency local level & ASR feed)
            val floatBuf = FloatArray(640)
            val preRollBuf = ArrayDeque<FloatArray>(BARGE_IN_PREROLL_FRAMES + 2)
            var mutedSpeechFrames = 0
            var wasSpeaking = false
            var listeningNeedsReset = true
            try {
                while (recording.get()) {
                    val read = try {
                        rec.read(shortBuf, 0, shortBuf.size)
                    } catch (_: Throwable) {
                        -1
                    }
                    if (read <= 0) {
                        publishLiveMicLevel(0f)
                        if (read < 0) {
                            runCatching { Thread.sleep(20L) }
                        }
                        continue
                    }
                    val phase = _state.value.phase
                    if (hangingUp.get() ||
                        phase == Phase.HANGING_UP ||
                        phase == Phase.PAUSED ||
                        phase == Phase.ERROR ||
                        phase == Phase.INITIALIZING ||
                        phase == Phase.IDLE
                    ) {
                        val resetRequested = svResetPending.getAndSet(false)
                        if (wasSpeaking || resetRequested || !listeningNeedsReset) {
                            wasSpeaking = false
                            listeningNeedsReset = true
                            speakingTurnGen.incrementAndGet()
                            bargeInGate.resetForPlayback()
                            svRingBuffer.clearAndZero()
                            listeningSvQueue.clearAndRelease()
                            listeningFilter.resetUtteranceState(-1L)
                        }
                        bargeInSpeechFrames = 0
                        mutedSpeechFrames = 0
                        preRollBuf.clear()
                        publishLiveMicLevel(0f)
                        continue
                    }
                    if (mutedSpeechResetPending.getAndSet(false)) {
                        mutedSpeechFrames = 0
                    }
                    if (hasPendingMuteFlush()) {
                        consumeMuteFlushIfPending(engine)
                        listeningNeedsReset = true
                        bargeInSpeechFrames = 0
                        mutedSpeechFrames = 0
                        preRollBuf.clear()
                        publishLiveMicLevel(0f)
                        continue
                    }
                    if (utteranceResetPending.getAndSet(false)) {
                        synchronized(utteranceCommitLock) {
                            engine?.resetUtterance()
                        }
                        listeningNeedsReset = true
                    }
                    if (micMutedFlag) {
                        val resetRequested = svResetPending.getAndSet(false)
                        if (wasSpeaking || resetRequested || !listeningNeedsReset) {
                            wasSpeaking = false
                            listeningNeedsReset = true
                            speakingTurnGen.incrementAndGet()
                            bargeInGate.resetForPlayback()
                            svRingBuffer.clearAndZero()
                            listeningSvQueue.clearAndRelease()
                            listeningFilter.resetUtteranceState(-1L)
                        }
                        bargeInSpeechFrames = 0
                        preRollBuf.clear()
                        publishLiveMicLevel(0f)
                        // Soft-mute local VAD-only probe: never runs ASR, never stores/uploads audio,
                        // and stays zero-overhead when mutedSpeechReminderEnabled == false or while speaking.
                        if (!mutedSpeechReminderEnabled ||
                            phase != Phase.LISTENING ||
                            audioFocusLost ||
                            System.currentTimeMillis() < echoGuardUntilMs
                        ) {
                            mutedSpeechFrames = 0
                            continue
                        }
                        val pushBusy = synchronized(pushQueueLock) {
                            pushBroadcastInFlight || proactivePushGate.hasPendingItems()
                        }
                        if (pushBusy) {
                            mutedSpeechFrames = 0
                            continue
                        }
                        val engMuted = engine
                        if (engMuted == null) {
                            mutedSpeechFrames = 0
                            continue
                        }
                        var mSumSq = 0.0
                        var mPeak = 0f
                        for (i in 0 until read) {
                            val v = shortBuf[i] / 32768.0f
                            floatBuf[i] = v
                            val av = kotlin.math.abs(v)
                            if (av > mPeak) mPeak = av
                            mSumSq += (v * v).toDouble()
                        }
                        val mRms = kotlin.math.sqrt(mSumSq / read.coerceAtLeast(1)).toFloat()
                        val mLevel = normalizeAudioRmsPeak(mRms, mPeak)
                        val privateRoute = hasPrivateHeadsetConnected() || !_state.value.speakerOn
                        val minLevel = if (privateRoute) MUTED_SPEECH_MIN_LEVEL_PRIVATE else MUTED_SPEECH_MIN_LEVEL_SPEAKER
                        val reqFrames = if (privateRoute) MUTED_SPEECH_REQUIRED_FRAMES_PRIVATE else MUTED_SPEECH_REQUIRED_FRAMES_SPEAKER
                        val mSamples = if (read == floatBuf.size) floatBuf else floatBuf.copyOf(read)
                        val speechDetected = mLevel >= minLevel && engMuted.detectSpeechOnly(mSamples)
                        if (speechDetected) {
                            mutedSpeechFrames++
                            if (mutedSpeechFrames >= reqFrames) {
                                mutedSpeechFrames = 0
                                onMutedSpeechAttemptDetected()
                            }
                        } else if (mutedSpeechFrames > 0) {
                            mutedSpeechFrames = (mutedSpeechFrames - 1).coerceAtLeast(0)
                        }
                        continue
                    }
                    mutedSpeechFrames = 0
                    // Priority 2 (true zero-overhead short-circuit): skip PCM float conversion,
                    // sqrt/log10, VAD, SV ring-buffer, and pre-roll when auto barge-in is disabled.
                    if (phase == Phase.SPEAKING && !autoBargeInEnabled) {
                        publishLiveMicLevel(0f)
                        val resetRequested = svResetPending.getAndSet(false)
                        if (!wasSpeaking || resetRequested) {
                            wasSpeaking = true
                            listeningNeedsReset = true
                            speakingTurnGen.incrementAndGet()
                            bargeInGate.resetForPlayback()
                            svRingBuffer.clearAndZero()
                            listeningSvQueue.clearAndRelease()
                            listeningFilter.resetUtteranceState(-1L)
                            preRollBuf.clear()
                        }
                        bargeInSpeechFrames = 0
                        preRollBuf.clear()
                        continue
                    }
                    var sumSq = 0.0
                    var peak = 0f
                    for (i in 0 until read) {
                        val v = shortBuf[i] / 32768.0f
                        floatBuf[i] = v
                        val av = kotlin.math.abs(v)
                        if (av > peak) peak = av
                        sumSq += (v * v).toDouble()
                    }
                    val rms = kotlin.math.sqrt(sumSq / read.coerceAtLeast(1)).toFloat()
                    // Blend RMS and transient peak on a logarithmic dBFS scale (-50..-14 dBFS -> 0..1)
                    // so normal speech under VoIP AEC/NS visibly drives the waveform while quiet room noise settles to 0.
                    val normLevel = normalizeAudioRmsPeak(rms, peak)
                    val samples = if (read == floatBuf.size) floatBuf else floatBuf.copyOf(read)
                    val eng = engine
                    if (eng == null) {
                        publishLiveMicLevel(0f)
                        continue
                    }

                    if (phase == Phase.SPEAKING) {
                        publishLiveMicLevel(0f)
                        val resetRequested = svResetPending.getAndSet(false)
                        if (!wasSpeaking || resetRequested) {
                            wasSpeaking = true
                            listeningNeedsReset = true
                            speakingTurnGen.incrementAndGet()
                            bargeInGate.resetForPlayback()
                            svRingBuffer.clearAndZero()
                            listeningSvQueue.clearAndRelease()
                            listeningFilter.resetUtteranceState(-1L)
                            preRollBuf.clear()
                        }
                        // Priority 2: Total switch OFF -> strict 0-overhead short-circuit (0 VAD / 0 SV / 0 preRoll).
                        if (!autoBargeInEnabled) {
                            bargeInSpeechFrames = 0
                            preRollBuf.clear()
                            continue
                        }
                        val nowMs = System.currentTimeMillis()
                        val route = resolveCurrentBargeInRoute()
                        val sens = VoiceBargeInConfig.BargeInSensitivity.fromPref(bargeInSensitivity)
                        val vpActive = isVoiceprintGuardActiveNow()
                        val playbackLevel = peekLivePlaybackLevel()

                        // Continuous lock-free 40ms PCM ring-buffer feed (<1us) while SV is active so
                        // the recent 2.0s window is strictly contiguous (no splice distortion, stale
                        // bystander/navigation speech ages out naturally).
                        if (vpActive) {
                            svRingBuffer.write(samples, samples.size)
                        }

                        // Stage 1: <0.2ms pure-math acoustic pre-check (EMA noise floor, SNR, 300-3400Hz band, ZCR, Crest, cooldown).
                        val pre = bargeInGate.evaluateAcousticPreCheck(
                            samples = samples,
                            length = samples.size,
                            nowMs = nowMs,
                            playbackStartedAtMs = playbackStartedAtMs,
                            playbackLevel = playbackLevel,
                            route = route,
                            sensitivity = sens,
                            autoBargeInEnabled = true,
                            voiceprintActive = vpActive
                        )
                        if (!pre.shouldRunVad) {
                            bargeInSpeechFrames = bargeInGate.currentSpeechFrames()
                            if (bargeInSpeechFrames == 0) {
                                preRollBuf.clear()
                            }
                            continue
                        }

                        // Stage 2: Silero VAD + strict 2-non-speech hard reset.
                        val vadSpeech = eng.detectSpeechOnly(samples)
                        if (vadSpeech && pre.profile.allowPreRoll) {
                            if (preRollBuf.size >= BARGE_IN_PREROLL_FRAMES) {
                                preRollBuf.removeFirst()
                            }
                            preRollBuf.addLast(samples.copyOf())
                        }
                        val decision = bargeInGate.onVadFrameResult(vadSpeech, pre.stats, pre.profile)
                        bargeInSpeechFrames = bargeInGate.currentSpeechFrames()
                        if (bargeInSpeechFrames == 0) {
                            preRollBuf.clear()
                        }

                        when (decision.action) {
                            BargeInAction.TRIGGER_IMMEDIATE -> {
                                val replay = if (pre.profile.allowPreRoll) preRollBuf.toList() else emptyList()
                                val echoGuardMs = bargeInGate.onAutoBargeInFired(nowMs, pre.profile)
                                bargeInSpeechFrames = 0
                                preRollBuf.clear()
                                performBargeIn(
                                    source = "auto_acoustic_${route.name.lowercase(Locale.ROOT)}",
                                    preRoll = replay,
                                    eng = eng,
                                    echoGuardMs = echoGuardMs
                                )
                            }
                            BargeInAction.NEED_VOICEPRINT_VERIFY -> {
                                // Non-blocking single-slot coalesced wakeup of background iflyterm-voice-sv thread (>=200ms step).
                                val lastTrig = svLastTriggerAtMs.get()
                                if (nowMs - lastTrig >= 200L && svLastTriggerAtMs.compareAndSet(lastTrig, nowMs)) {
                                    svPendingRequest.set(
                                        SvVerifyRequest(
                                            turnGen = speakingTurnGen.get(),
                                            effectiveSnrDb = decision.effectiveSnrDb,
                                            profile = pre.profile,
                                            sensitivity = sens
                                        )
                                    )
                                    svPending.set(true)
                                    synchronized(svWakeLock) { svWakeLock.notify() }
                                }
                            }
                            BargeInAction.NONE -> Unit
                        }
                        continue
                    }
                    if (wasSpeaking) {
                        wasSpeaking = false
                        listeningNeedsReset = true
                        speakingTurnGen.incrementAndGet()
                        bargeInGate.resetForPlayback()
                        svRingBuffer.clearAndZero()
                    }
                    bargeInSpeechFrames = 0
                    preRollBuf.clear()

                    if (phase == Phase.THINKING) {
                        val resetRequested = svResetPending.getAndSet(false)
                        if (resetRequested || !listeningNeedsReset) {
                            listeningNeedsReset = true
                            svRingBuffer.clearAndZero()
                            listeningSvQueue.clearAndRelease()
                            listeningFilter.resetUtteranceState(-1L)
                        }
                        publishLiveMicLevel(0f)
                        continue
                    }

                    // Ignore trailing loudspeaker reverberation right after playback stops,
                    // while still completing any pending SPSC producer-side reset cleanly.
                    val nowBeforeFeed = System.currentTimeMillis()
                    if (nowBeforeFeed < echoGuardUntilMs) {
                        val forceGuardReset = svResetPending.getAndSet(false) || listeningNeedsReset
                        if (forceGuardReset) {
                            listeningNeedsReset = false
                            listeningFilter.onListeningAudioFrame(
                                epoch = utteranceEpoch.get(),
                                forceReset = true,
                                samples = samples,
                                length = samples.size,
                                speechDetected = false,
                                partialTextBlank = true,
                                inBufferingSend = false,
                                nowMs = nowBeforeFeed,
                                echoGuardUntilMs = echoGuardUntilMs,
                                svRingBuffer = svRingBuffer,
                                filterActive = false
                            )
                        }
                        publishLiveMicLevel(0f)
                        continue
                    }

                    publishLiveMicLevel(normLevel)

                    if (utterancePerfResetPending.getAndSet(false)) {
                        utteranceCaptureStartMono = 0L
                        utteranceCaptureEndMono = 0L
                        utteranceAsrStartMono = 0L
                        utteranceAsrCpuNs = 0L
                    }
                    val feedStartNs = if (perfTraceEnabled) System.nanoTime() else 0L
                    val feed = eng.feedAudio(samples, sampleRate)
                    val now = System.currentTimeMillis()
                    val textChanged = feed.partialText != latestPartial && feed.partialText.isNotEmpty()
                    if (perfTraceEnabled) {
                        val feedCostNs = (System.nanoTime() - feedStartNs).coerceAtLeast(0L)
                        if (feed.speechDetected || textChanged) {
                            val nowMono = android.os.SystemClock.elapsedRealtime()
                            if (utteranceCaptureStartMono == 0L) {
                                utteranceCaptureStartMono = nowMono
                                utteranceAsrStartMono = nowMono
                            }
                            utteranceCaptureEndMono = nowMono
                        }
                        if (feed.speechDetected || feed.partialText.isNotBlank()) {
                            utteranceAsrCpuNs += feedCostNs
                        }
                    }
                    if (feed.speechDetected || feed.partialText.isNotBlank()) {
                        lastVoiceActivityAtMs = now
                    }
                    if (!micMutedFlag) {
                        if (feed.speechDetected) {
                            proactivePushGate.markTentativeVadSpeech(monotonicNowMs())
                        } else if (textChanged) {
                            proactivePushGate.markTentativeListeningActivity(monotonicNowMs())
                        }
                    }

                    // During 3s dispatch revoke countdown (ONLY after prompt TTS finishes so echo cannot self-cancel).
                    if (revokeListeningArmed && _state.value.revokeCountdownMs > 0L) {
                        val curName = _state.value.assistantName
                        if (VoiceTurnController.matchesHangupCommand(feed.partialText, curName)) {
                            eng.resetUtterance()
                            latestPartial = ""
                            initiateLocalFastHangup()
                            continue
                        }
                        if (VoiceTurnController.matchesCancelCommand(feed.partialText)) {
                            eng.resetUtterance()
                            latestPartial = ""
                            cancelPendingDispatch("已语音中止派发")
                            if (!speakQuickPrompt("已中止派发。", ProactivePushIdleGate.ActiveSpeechOrigin.DIALOG_TURN)) {
                                tryDrainOrScheduleProactivePush()
                            }
                            continue
                        }
                    }

                    // SPSC single-producer listening speaker filter frame feed (6-frame pre-VAD lookback,
                    // 10ms splice fade-in, independent listeningNoiseTracker, 1500ms empty-ASR reset).
                    val forceListeningReset = svResetPending.getAndSet(false) || listeningNeedsReset
                    listeningNeedsReset = false
                    val listeningFrameRes = listeningFilter.onListeningAudioFrame(
                        epoch = utteranceEpoch.get(),
                        forceReset = forceListeningReset,
                        samples = samples,
                        length = samples.size,
                        speechDetected = feed.speechDetected,
                        partialTextBlank = latestPartial.isBlank() && feed.partialText.isBlank(),
                        inBufferingSend = (_state.value.phase == Phase.BUFFERING_SEND) || (bufferStartedAtMs != 0L),
                        nowMs = now,
                        echoGuardUntilMs = echoGuardUntilMs,
                        svRingBuffer = svRingBuffer,
                        filterActive = isListeningSpeakerFilterActiveNow()
                    )
                    listeningFrameRes.dispatchRequest?.let { req ->
                        listeningSvQueue.offerReplacing(req)
                        svPending.set(true)
                        synchronized(svWakeLock) { svWakeLock.notify() }
                    }

                    if (feed.speechDetected || textChanged) {
                        lastSpeechAtMs = now
                        if (bufferStartedAtMs != 0L) {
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
                    } else if (!pttHoldingFlag && !micMutedFlag && latestPartial.isBlank()) {
                        // Suspected false-trigger backoff: if an auto barge-in yielded zero speech
                        // for >= 1.5s in LISTENING, append +1500ms cooldown.
                        if (bargeInGate.checkIdleFalseTriggerBackoff(now)) {
                            DiagLogStore.log("Voice", "barge_in idle false-trigger backoff (+1500ms cooldown)")
                        }
                        // Empty-ASR >=1500ms silence reset (both speaker-filter ON and OFF):
                        // roll back tentative VAD timestamp so ambient noise never starves proactive pushes.
                        val emptyAsrTimedOut = listeningFrameRes.emptyAsrResetTriggered ||
                            (!feed.speechDetected &&
                                lastSpeechAtMs > 0L &&
                                (now - lastSpeechAtMs) >= ListeningSpeakerFilter.EMPTY_ASR_SILENCE_RESET_MS)
                        if (emptyAsrTimedOut) {
                            lastSpeechAtMs = 0L
                            bufferStartedAtMs = 0L
                            if (proactivePushGate.rollbackTentativeListeningActivity()) {
                                tryDrainOrScheduleProactivePush()
                            }
                        }
                    }

                    if (micMutedFlag) {
                        if (hasPendingMuteFlush()) {
                            consumeMuteFlushIfPending(eng)
                        } else {
                            latestPartial = ""
                            bufferStartedAtMs = 0L
                            lastSpeechAtMs = 0L
                            if (proactivePushGate.rollbackTentativeListeningActivity()) {
                                tryDrainOrScheduleProactivePush()
                            }
                        }
                        continue
                    }

                    val manualTail = currentMode == "brainstorm" && VoiceTurnController.hasManualSendTail(latestPartial)
                    if ((forceSendRequested || manualTail) && latestPartial.isNotBlank()) {
                        val explicitManualSend = forceSendRequested
                        forceSendRequested = false
                        if (!micMutedFlag) {
                            commitCurrentUtterance(eng, bypassSpeakerFilter = explicitManualSend)
                        }
                        continue
                    }

                    if (pttHoldingFlag) {
                        // PTT hold mode: suspend all EOU splitting until user releases hold.
                        bufferStartedAtMs = 0L
                        continue
                    }

                    if (latestPartial.isNotBlank() && lastSpeechAtMs > 0L) {
                        val freeThinking = freeThinkingModeFlag
                        val baseSilence = if (freeThinking) {
                            VoiceModelPluginStore.getFreeThinkingSilenceMs(this@VoiceSessionService)
                        } else {
                            VoiceModelPluginStore.getEouSilenceMs(this@VoiceSessionService)
                        }
                        val pendingNow = _state.value.pendingDispatch
                        val hasPending = (pendingNow != null && (pendingNow.expiresAtMs <= 0L || now <= pendingNow.expiresAtMs)) ||
                            lastAssistantAskedToSend()
                        val needSilence = VoiceTurnController.requiredSilenceBeforeBufferMs(
                            baseSilenceMs = baseSilence,
                            partialText = latestPartial,
                            hasPendingDispatch = hasPending,
                            freeThinkingMode = freeThinking
                        )
                        val needBuffer = VoiceTurnController.requiredCommitBufferMs(latestPartial, hasPending)
                        val silentFor = now - lastSpeechAtMs
                        if (silentFor >= needSilence && !micMutedFlag) {
                            if (bufferStartedAtMs == 0L) {
                                bufferStartedAtMs = now
                            }
                            val elapsedBuf = now - bufferStartedAtMs
                            val progress = (elapsedBuf.toFloat() / needBuffer).coerceIn(0f, 1f)
                            updateState {
                                it.copy(
                                    phase = Phase.BUFFERING_SEND,
                                    commitBufferProgress = progress,
                                    statusHint = "即将发送（继续说话可接上）..."
                                )
                            }
                            if (elapsedBuf >= needBuffer && !micMutedFlag) {
                                commitCurrentUtterance(eng)
                            }
                        }
                    }
                }
            } finally {
                publishLiveMicLevel(0f)
            }
        }, "iflyterm-voice-audio")
        t.start()
        audioThread = t
    }

    private fun consumeMuteFlushIfPending(eng: VoicePluginEngine?) {
        val expectedEpoch = pendingMuteFlushEpoch.getAndSet(-1L)
        if (expectedEpoch < 0L) return
        if (hangingUp.get() || stopping.get()) return
        if (eng == null) {
            clearAbortedMuteFlushUi()
            return
        }
        val hasSpeech = latestPartial.isNotBlank() || lastSpeechAtMs > 0L
        if (!hasSpeech) {
            var shouldSettleUi = false
            synchronized(utteranceCommitLock) {
                if (utteranceEpoch.get() != expectedEpoch) {
                    // EOU already consumed this epoch; settle UI OUTSIDE lock if phase remained LISTENING/BUFFERING_SEND.
                    shouldSettleUi = true
                } else {
                    val curPhase = _state.value.phase
                    if (curPhase == Phase.LISTENING || curPhase == Phase.BUFFERING_SEND) {
                        utteranceEpoch.incrementAndGet()
                        eng.resetUtterance()
                        resetUtterancePerfCounters()
                        latestPartial = ""
                        lastSpeechAtMs = 0L
                        bufferStartedAtMs = 0L
                        forceSendRequested = false
                        shouldSettleUi = true
                    }
                }
            }
            if (shouldSettleUi) {
                clearAbortedMuteFlushUi()
            }
            return
        }
        DiagLogStore.log("Voice", "mute-flush committing utterance partialChars=${latestPartial.length} lastSpeechMs=$lastSpeechAtMs")
        commitCurrentUtterance(eng, allowWhileMuted = true, expectedEpoch = expectedEpoch)
    }

    private fun clearAbortedMuteFlushUi() {
        if (hangingUp.get() || stopping.get()) return
        val curMuted = micMutedFlag
        val idleHint = if (curMuted) "麦已静音 · 持续播报主会话新回复" else "聆听中..."
        var settled = false
        updateState { cur ->
            if (cur.phase != Phase.LISTENING && cur.phase != Phase.BUFFERING_SEND) {
                settled = false
                cur
            } else {
                settled = true
                cur.copy(
                    phase = Phase.LISTENING,
                    livePartialText = "",
                    commitBufferProgress = 0f,
                    statusHint = idleHint
                )
            }
        }
        if (!settled) return
        updateNotification(if (curMuted) "麦已静音 · 持续播报主会话新回复" else "聆听中 · 麦克风收音中")
        tryDrainOrScheduleProactivePush()
    }

    private fun commitCurrentUtterance(
        eng: VoicePluginEngine,
        allowWhileMuted: Boolean = false,
        expectedEpoch: Long = -1L,
        bypassSpeakerFilter: Boolean = false
    ) {
        var finalText = ""
        var perfSnap: UtterancePerfSnapshot? = null
        var aborted = false
        var needSettleOnAbort = false
        var committedEpoch = -1L
        synchronized(utteranceCommitLock) {
            if (hangingUp.get() || stopping.get()) {
                aborted = true
            } else if (!allowWhileMuted && micMutedFlag) {
                aborted = true
            } else if (expectedEpoch >= 0L && utteranceEpoch.get() != expectedEpoch) {
                aborted = true
                needSettleOnAbort = allowWhileMuted
            } else {
                val curPhase = _state.value.phase
                val fallbackPartial = latestPartial
                val hadSpeech = fallbackPartial.isNotBlank() || lastSpeechAtMs > 0L
                if ((curPhase != Phase.LISTENING && curPhase != Phase.BUFFERING_SEND) || (!hadSpeech && !allowWhileMuted)) {
                    aborted = true
                } else {
                    // Snapshot committedEpoch BEFORE incrementing utteranceEpoch so in-flight SV
                    // inference for this utterance remains valid during the bounded <=80ms gate wait.
                    committedEpoch = utteranceEpoch.get()
                    pendingCommitEpoch.set(committedEpoch)
                    // Claim this utterance atomically so concurrent EOU and mute-flush can never double-commit.
                    utteranceEpoch.incrementAndGet()
                    pendingMuteFlushEpoch.set(-1L)
                    utteranceResetPending.set(false)
                    publishLiveMicLevel(0f)
                    val perfOn = perfTraceEnabled
                    val finalizeStartNs = if (perfOn) System.nanoTime() else 0L
                    finalText = eng.finishAndResetUtterance().ifBlank { fallbackPartial }.trim()
                    perfSnap = if (perfOn) {
                        val nowMono = android.os.SystemClock.elapsedRealtime()
                        val finMs = ((System.nanoTime() - finalizeStartNs) / 1_000_000L).coerceAtLeast(0L)
                        val cpuMs = (utteranceAsrCpuNs / 1_000_000L) + finMs
                        val snap = UtterancePerfSnapshot(
                            captureStartMono = utteranceCaptureStartMono,
                            captureEndMono = utteranceCaptureEndMono,
                            asrStartMono = utteranceAsrStartMono,
                            asrEndMono = nowMono,
                            asrCpuMs = cpuMs,
                            asrFinalizeMs = finMs,
                            commitMono = nowMono
                        )
                        utteranceCaptureStartMono = 0L
                        utteranceCaptureEndMono = 0L
                        utteranceAsrStartMono = 0L
                        utteranceAsrCpuNs = 0L
                        snap
                    } else {
                        null
                    }
                    latestPartial = ""
                    bufferStartedAtMs = 0L
                    lastSpeechAtMs = 0L
                    forceSendRequested = false
                }
            }
        }
        if (aborted) {
            if (needSettleOnAbort) {
                clearAbortedMuteFlushUi()
            }
            return
        }
        try {
            updateState { it.copy(livePartialText = "", commitBufferProgress = 0f) }
            if (finalText.isEmpty()) {
                bargeInGate.onSuspectedFalseTriggerBackoff(System.currentTimeMillis())
                proactivePushGate.rollbackTentativeListeningActivity()
                clearAbortedMuteFlushUi()
                return
            }

            // Highest priority (F4): strict anchored local hangup command (P1-3).
            // Even if a pendingDispatch exists, hang up gracefully and save pendingDispatch.prompt to draft
            // without ever sending the hangup command to the LLM.
            val assistantName = _state.value.assistantName.ifBlank { VoiceModelPluginStore.getAssistantName(this) }
            if (VoiceTurnController.matchesHangupCommand(finalText, assistantName)) {
                appendEntry("user", finalText)
                initiateLocalFastHangup()
                return
            }

            // Immediate stop-broadcast fast path (F4): ("打断" / "别念了" / "停")
            // Stop playback & in-flight SSE cleanly without sending noise to LLM.
            if (VoiceTurnController.matchesStopSpeakingCommand(finalText, assistantName)) {
                proactivePushGate.markBargeIn(monotonicNowMs())
                activeTurnPerfRef.getAndSet(null)?.finishAndReport("barge_in")
                interruptPlaybackAndUpstream()
                resetAssistantTurnTracking(clearPendingInterrupted = false)
                updateState {
                    it.copy(
                        phase = Phase.LISTENING,
                        statusHint = if (micMutedFlag) "麦已静音 · 已停止播报" else "已停止播报"
                    )
                }
                updateNotification(if (micMutedFlag) "麦已静音 · 播报正常" else "聆听中 · 已停止播报")
                tryDrainOrScheduleProactivePush()
                return
            }

            // On-device Listening Speaker Verification Gate (bounded <=80ms wait, Fail-Open by default).
            val nowGateMs = System.currentTimeMillis()
            val gateDecision = listeningFilter.evaluateCommitGate(
                committedEpoch = committedEpoch,
                nowMs = nowGateMs,
                filterActive = isListeningSpeakerFilterActiveNow(),
                sessionBypassed = listeningFilter.isSessionBypassed(),
                bypassSpeakerFilter = bypassSpeakerFilter,
                isSafetyControlCommand = false,
                circuitBroken = listeningFilter.circuitBreaker.isBroken(),
                waitTimeoutMs = ListeningSpeakerFilter.COMMIT_WAIT_TIMEOUT_MS
            )
            pendingCommitEpoch.compareAndSet(committedEpoch, -1L)
            if (gateDecision.verdict == ListeningSpeakerFilter.Verdict.OWNER_CONFIRMED) {
                updateState { cur ->
                    if (cur.consecutiveSpeakerIgnoreCount != 0) {
                        cur.copy(consecutiveSpeakerIgnoreCount = 0)
                    } else {
                        cur
                    }
                }
            }
            if (gateDecision.shouldReject) {
                val rejectNowMs = System.currentTimeMillis()
                svResetPending.set(true)
                bargeInGate.onSuspectedFalseTriggerBackoff(rejectNowMs)
                proactivePushGate.rollbackTentativeListeningActivity()
                val nextSeq = speakerIgnoredEventSeqCounter.incrementAndGet()
                DiagLogStore.log(
                    "Voice",
                    "speaker_filter rejected epoch=$committedEpoch score=${if (gateDecision.score.isFinite()) String.format(Locale.US, "%.2f", gateDecision.score) else "NaN"} snr=${if (gateDecision.avgSnrDb.isFinite()) String.format(Locale.US, "%.1f", gateDecision.avgSnrDb) else "NaN"}dB speechMs=${gateDecision.speechMs} streak=${gateDecision.consecutiveIgnoreCount} seq=$nextSeq chars=${finalText.length}"
                )
                updateState {
                    it.copy(
                        speakerIgnoredEventSeq = nextSeq,
                        lastSpeakerIgnoredAtMs = rejectNowMs,
                        consecutiveSpeakerIgnoreCount = gateDecision.consecutiveIgnoreCount
                    )
                }
                clearAbortedMuteFlushUi()
                val toneDecision = listeningFilter.ignoreToneGuard.tryAcquirePlay(
                    nowMs = rejectNowMs,
                    ignoreToneEnabled = speakerIgnoreToneEnabledFlag,
                    audioFocusLost = audioFocusLost,
                    micMuted = micMutedFlag,
                    isListeningPhase = !allowWhileMuted &&
                        !stopping.get() &&
                        !hangingUp.get() &&
                        _state.value.phase == Phase.LISTENING,
                    currentEchoGuardUntilMs = echoGuardUntilMs
                )
                if (toneDecision.shouldPlay) {
                    echoGuardUntilMs = toneDecision.nextEchoGuardUntilMs
                    ignoreTonePlayer.playAsync(serviceScope)
                }
                return
            }

            // Pure voice dispatch confirmation/cancel whenever a NON-EXPIRED pending draft exists
            // (no screen tap or short-code memorization required during a voice call!).
            val rawPending = _state.value.pendingDispatch
            val pending = if (rawPending != null && rawPending.expiresAtMs > 0L && System.currentTimeMillis() > rawPending.expiresAtMs) {
                updateState { it.copy(pendingDispatch = null, revokeCountdownMs = 0L) }
                null
            } else {
                rawPending
            }
            val askedToSend = lastAssistantAskedToSend()
            if (pending != null) {
                if (VoiceTurnController.matchesCancelCommand(finalText)) {
                    appendEntry("user", finalText)
                    cancelPendingDispatch("已语音取消派发")
                    if (!speakQuickPrompt("好的，已经取消了。", ProactivePushIdleGate.ActiveSpeechOrigin.DIALOG_TURN)) {
                        tryDrainOrScheduleProactivePush()
                    }
                    return
                }
                if (VoiceTurnController.matchesNaturalVoiceDispatchConfirm(finalText)) {
                    appendEntry("user", finalText)
                    // User already reviewed the draft and gave an explicit send command: dispatch immediately without extra nagging.
                    if (!confirmPendingDispatchNow(enqueueIfBusy = true)) {
                        clearAbortedMuteFlushUi()
                    }
                    return
                }
            } else if (!askedToSend &&
                VoiceModelPluginStore.getEngineMode(this) != VoiceModelPluginStore.ENGINE_DIRECT_MAIN &&
                VoiceTurnController.matchesSingleCharPendingConfirm(finalText)
            ) {
                // Guard against race where pendingDispatch expired (and assistant did NOT just ask "要发吗")
                // right before bare single-char "发" committed (concierge mode only).
                proactivePushGate.rollbackTentativeListeningActivity()
                updateState {
                    it.copy(
                        phase = Phase.LISTENING,
                        statusHint = if (micMutedFlag) "麦已静音 · 当前没有待确认的派发草稿" else "当前没有待确认的派发草稿"
                    )
                }
                updateNotification(if (micMutedFlag) "麦已静音 · 持续播报主会话新回复" else "聆听中 · 麦克风收音中")
                tryDrainOrScheduleProactivePush()
                return
            }

            // Driving navigation & ambient interference gate (does not alter on-device streaming ASR).
            val navMode = navFilterMode
            if (navMode != VoiceModelPluginStore.NAV_FILTER_OFF &&
                VoiceTurnController.isLikelyNavigationPrompt(finalText, assistantName)
            ) {
                bargeInGate.onSuspectedFalseTriggerBackoff(System.currentTimeMillis())
                proactivePushGate.rollbackTentativeListeningActivity()
                DiagLogStore.log("Voice", "filtered navigation prompt: ${finalText.take(40)}")
                updateState {
                    it.copy(
                        phase = Phase.LISTENING,
                        statusHint = if (micMutedFlag) "麦已静音 · 已过滤导航播报" else "已过滤导航播报"
                    )
                }
                updateNotification(if (micMutedFlag) "麦已静音 · 持续播报主会话新回复" else "聆听中 · 麦克风收音中")
                tryDrainOrScheduleProactivePush()
                return
            }
            if (navMode == VoiceModelPluginStore.NAV_FILTER_WAKE_WORD &&
                !VoiceTurnController.passesDrivingWakeWordGate(finalText, assistantName, pending != null || askedToSend)
            ) {
                bargeInGate.onSuspectedFalseTriggerBackoff(System.currentTimeMillis())
                proactivePushGate.rollbackTentativeListeningActivity()
                DiagLogStore.log("Voice", "driving wake-word gate ignored: ${finalText.take(40)}")
                updateState {
                    it.copy(
                        phase = Phase.LISTENING,
                        statusHint = if (micMutedFlag) "麦已静音 · 驾驶严控未命中唤醒词" else "驾驶严控：请带「$assistantName」开口"
                    )
                }
                updateNotification(if (micMutedFlag) "麦已静音 · 持续播报主会话新回复" else "聆听中 · 麦克风收音中")
                tryDrainOrScheduleProactivePush()
                return
            }

            bargeInGate.clearPendingFalseTriggerWindow()
            proactivePushGate.markDialogActivity(monotonicNowMs())
            val turnId = "t_" + UUID.randomUUID().toString().replace("-", "").take(10)
            appendEntry("user", finalText)
            if (_state.value.offlineFallbackActive) {
                persistOfflineUtteranceToLocalDraft(finalText)
                return
            }
            sendTurnToConcierge(finalText, turnId, allowAutoRetry = true, perfSnap = perfSnap, askedToSendBeforeTurn = askedToSend)
        } finally {
            pendingCommitEpoch.compareAndSet(committedEpoch, -1L)
        }
    }

    private fun persistOfflineUtteranceToLocalDraft(spokenText: String) {
        val clean = spokenText.trim()
        if (clean.isEmpty()) return
        val hostId = boundHostId
        val hostEpoch = boundHostEpoch
        val targetConvId = focusConvId
        val targetPid = focusWtPid
        val merged = if (hostId.isNotBlank()) {
            io.qzz.ifly.agychat.data.ChatSessionStore.appendAndSaveVoiceDraft(
                hostId = hostId,
                hostEpoch = hostEpoch,
                conversationId = targetConvId,
                wtPid = targetPid,
                voiceText = clean
            ) ?: clean
        } else {
            clean
        }
        hasOfflineRecordedDraft.set(true)
        val nextSeq = handoffDraftSeqCounter.incrementAndGet()
        appendEntry("system", "断网本地记录：已追加保存到会话草稿")
        updateState {
            it.copy(
                phase = Phase.LISTENING,
                offlineFallbackActive = true,
                statusHint = "断网 · 已记录到本地草稿，可继续口述",
                handoffDraftSeq = nextSeq,
                handoffDraftHostId = hostId,
                handoffDraftHostEpoch = hostEpoch,
                handoffDraftConvId = targetConvId,
                handoffDraftPid = targetPid,
                handoffDraftText = merged
            )
        }
        updateNotification("断网本地记录中 · 已保存草稿")
        tryDrainOrScheduleProactivePush()
    }

    private fun lastAssistantAskedToSend(): Boolean {
        val nowMs = System.currentTimeMillis()
        val entries = _state.value.entries
        for (i in entries.indices.reversed()) {
            val e = entries[i]
            if (e.role == "user") {
                return false
            }
            if (e.role == "system") {
                val t = e.text
                if (t.startsWith("[已确认]") || t.startsWith("[只读直发]") ||
                    t.startsWith("[已派发]") || t.startsWith("[警告]") ||
                    t.contains("取消") || t.contains("中止") ||
                    t.contains("派发未完成") || t.contains("请求失败")
                ) {
                    return false
                }
                continue
            }
            if (e.role == "assistant" && e.text.isNotBlank()) {
                if (e.isGreeting || e.id.startsWith("greeting_")) {
                    return false
                }
                val t = e.text.trim()
                if (t.startsWith("[播报]") || t.contains("[已打断]")) {
                    return false
                }
                if (e.timestampMs <= 0L || nowMs - e.timestampMs > 5 * 60 * 1000L || e.timestampMs > nowMs + 60_000L) {
                    return false
                }
                return VoiceTurnController.looksLikeAssistantAskedToSend(t)
            }
        }
        return false
    }

    private fun initiateLocalFastHangup() {
        // Atomically enter HANGING_UP, immediately cancel any 3s dispatch countdown & disable mic/barge-in (P0-4).
        if (!hangingUp.compareAndSet(false, true)) return
        activeTurnPerfRef.getAndSet(null)?.finishAndReport("hangup")
        cancelRevokeCountdown()
        publishLiveMicLevel(0f)
        interruptPlaybackAndUpstream()

        val cur = _state.value
        val nowMs = System.currentTimeMillis()
        val activePending = cur.pendingDispatch?.takeIf {
            it.prompt.isNotBlank() && (it.expiresAtMs <= 0L || nowMs < it.expiresAtMs)
        }
        val recentUserTexts = cur.entries.filter { it.role == "user" }.map { it.text }
        val hour = java.util.Calendar.getInstance().get(java.util.Calendar.HOUR_OF_DAY)
        val farewell = VoiceTurnController.buildWarmFarewell(
            mode = currentMode,
            bluetoothScoActive = cur.bluetoothScoActive,
            recentTexts = recentUserTexts,
            hourOfDay = hour,
            hasPendingDraft = activePending != null,
            pendingDraftSummary = activePending?.summary.orEmpty()
        )
        appendEntry("assistant", farewell)
        updateState {
            it.copy(
                phase = Phase.HANGING_UP,
                revokeCountdownMs = 0L,
                statusHint = farewell
            )
        }
        updateNotification("正在挂断...")

        val gen = synchronized(ttsLock) {
            sseTurnDone.set(true)
            ttsGeneration.get()
        }
        scheduleHangupWatchdog(if (activePending != null) 8500L else 6000L)
        val enqueued = enqueueTtsSentence(farewell, gen, edgeTimeoutMs = 1500L)
        if (!enqueued) {
            stopSessionAndSelf()
        }
    }

    private fun scheduleHangupWatchdog(timeoutMs: Long) {
        hangupWatchdogJob?.cancel()
        hangupWatchdogJob = serviceScope.launch {
            delay(timeoutMs)
            if (hangingUp.get() && !stopping.get()) {
                DiagLogStore.log("Voice", "hangup farewell watchdog reached (${timeoutMs}ms), stopping call")
                stopSessionAndSelf()
            }
        }
    }

    private fun sendTurnToConcierge(
        text: String,
        turnId: String,
        allowAutoRetry: Boolean,
        perfSnap: UtterancePerfSnapshot? = null,
        askedToSendBeforeTurn: Boolean = false
    ) {
        publishLiveMicLevel(0f)
        // Atomically revoke any proactive push slot and hold sseTurnDone=false across upstream
        // interruption so tryDrainOrScheduleProactivePush sees hasActiveDialogTurn=true with zero gap.
        interruptPlaybackAndUpstream(keepTurnOpen = true)
        sentenceChunker.clear()
        val turnGen = synchronized(ttsLock) {
            sseTurnDone.set(false)
            ttsGeneration.get()
        }
        hangupRequestedByServer = false
        hangupServerFarewell = ""
        pendingFocusSwitch = null
        val assistantName = VoiceModelPluginStore.getAssistantName(this)
        val thinkingHint = if (micMutedFlag) "$assistantName 思考中（麦已静音）..." else "$assistantName 思考中..."
        updateState {
            it.copy(
                phase = Phase.THINKING,
                assistantName = assistantName,
                statusHint = thinkingHint,
                lastFailedTurnText = "",
                lastFailedTurnId = ""
            )
        }
        updateNotification(thinkingHint)

        val assistantEntryId = "a_$turnId"
        val (interruptedPrev, interruptedPrevTurn) = synchronized(bargeInLock) {
            currentAssistantEntryId = assistantEntryId
            currentAssistantTurnId = turnId
            currentAssistantPlayedText = ""
            val prevText = pendingInterruptedSpokenText
            val prevTid = pendingInterruptedTurnId
            pendingInterruptedSpokenText = ""
            pendingInterruptedTurnId = ""
            Pair(prevText, prevTid)
        }
        val accumulated = StringBuilder()
        // Any unambiguous explicit send command ("确认发送", "没问题，确认发送", "直接发吧", etc.)
        // immediately executes without asking for confirmation again ONLY when prior assistant context exists.
        val askedToSend = askedToSendBeforeTurn
        val hasPriorAssistantContext = _state.value.pendingDispatch != null ||
            _state.value.entries.any {
                it.role == "assistant" &&
                    !it.isGreeting &&
                    !it.id.startsWith("greeting_") &&
                    it.text.isNotBlank() &&
                    !it.text.trimStart().startsWith("[播报]")
            }
        val explicitSendByUser = (hasPriorAssistantContext && VoiceTurnController.hasExplicitVoiceSendCommand(text)) ||
            (askedToSend && VoiceTurnController.matchesNaturalVoiceDispatchConfirm(text))
        val autoConfirmedThisTurn = AtomicBoolean(false)
        val turnCallRef = AtomicReference<Call?>(null)
        val turnStreamEnded = AtomicBoolean(false)
        lastVoiceActivityAtMs = System.currentTimeMillis()
        proactivePushGate.markDialogActivity(monotonicNowMs())
        proactivePushGate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.DIALOG_TURN)
        val speakingHint = when {
            !autoBargeInEnabled -> "$assistantName 播报中（点「打断」可插话）"
            hasPrivateHeadsetConnected() || !_state.value.speakerOn || isHardwareAecActive() ->
                "$assistantName 播报中（开口可直接打断）"
            else -> "$assistantName 播报中（开口或点打断可插话）"
        }
        DiagLogStore.log(
            "Voice",
            "sendTurn id=$turnId pid=$focusWtPid chars=${text.length} explicitSend=$explicitSendByUser interruptedPrev=${interruptedPrev.isNotEmpty()} headset=${hasPrivateHeadsetConnected()} aec=${isHardwareAecActive()}"
        )

        val engineMode = VoiceModelPluginStore.getEngineMode(this)
        val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this)
        val boundTag = io.qzz.ifly.agychat.HostTag(boundHostId, boundHostEpoch)
        val turnPerf = if (perfTraceEnabled) {
            val routeTag = when (_state.value.audioOutputRoute) {
                AudioOutputRoute.BLUETOOTH -> "bluetooth"
                AudioOutputRoute.WIRED -> "headset"
                AudioOutputRoute.EARPIECE -> "earpiece"
                AudioOutputRoute.SPEAKER -> "speaker"
            }
            VoiceTurnPerfTracker(
                traceId = VoiceTurnPerfTracker.newTraceId(),
                turnId = turnId,
                voiceSessionId = voiceSessionId,
                engineMode = engineMode,
                audioRoute = routeTag,
                hostTag = boundTag,
                appVersion = DiagLogStore.getVersionLabel(this),
                deviceLabel = DiagLogStore.getDeviceLabel()
            ).also { tracker ->
                if (perfSnap != null) {
                    tracker.setCaptureAndAsrMetrics(
                        captureStartMonoMs = perfSnap.captureStartMono,
                        captureEndMonoMs = perfSnap.captureEndMono,
                        asrStartMonoMs = perfSnap.asrStartMono,
                        asrEndMonoMs = perfSnap.asrEndMono,
                        asrCpuMs = perfSnap.asrCpuMs,
                        asrFinalizeDurationMs = perfSnap.asrFinalizeMs,
                        asrCharCount = text.length,
                        commitMonoMs = perfSnap.commitMono
                    )
                }
                activeTurnPerfRef.getAndSet(tracker)?.finishAndReport("cancelled")
            }
        } else {
            null
        }
        fun handleTurnStreamError(message: String, errorCode: String) {
            var clearedOwnCall = false
            synchronized(ttsLock) {
                turnStreamEnded.set(true)
                val myCall = turnCallRef.get()
                val ownsActive = (myCall != null && activeSseCall === myCall) ||
                    (myCall == null && turnGen == ttsGeneration.get())
                if (ownsActive) {
                    activeSseCall = null
                    clearedOwnCall = true
                    sseTurnDone.set(true)
                } else if (turnGen == ttsGeneration.get()) {
                    sseTurnDone.set(true)
                }
            }
            if (turnGen != ttsGeneration.get() || stopping.get() || autoConfirmedThisTurn.get()) {
                if (clearedOwnCall && !stopping.get() && !hangingUp.get()) {
                    recoverStuckSpeakingPhaseIfIdle("sse_stale_error")
                    if (!audioFocusLost) {
                        tryDrainOrScheduleProactivePush()
                    }
                }
                return
            }
            proactivePushGate.markDialogActivity(monotonicNowMs())
            pendingFocusSwitch = null
            if (hangingUp.get()) {
                turnPerf?.finishAndReport("hangup")
                stopSessionAndSelf()
                return
            }
            DiagLogStore.log("Voice", "sse onError: code=$errorCode msg=$message")
            val presentation = VoiceTurnController.classifyVoiceTurnError(message, errorCode)
            val shouldRetry = allowAutoRetry &&
                accumulated.isEmpty() &&
                presentation.retryableTransport
            if (shouldRetry) {
                // Discard failed-attempt tracker silently so retry produces a single clean perf record.
                turnPerf?.discardWithoutReporting()
                turnPerf?.let { activeTurnPerfRef.compareAndSet(it, null) }
                serviceScope.launch {
                    delay(600)
                    if (_state.value.running && turnGen == ttsGeneration.get()) {
                        sendTurnToConcierge(text, turnId, allowAutoRetry = false, perfSnap = perfSnap)
                    }
                }
                return
            }
            if (turnPerf != null) {
                turnPerf.markError(presentation.perfStage, presentation.perfKind)
                turnPerf.finishAndReport()
                activeTurnPerfRef.compareAndSet(turnPerf, null)
            }
            if (presentation.retryableTransport) {
                persistOfflineUtteranceToLocalDraft(text)
                return
            }
            appendEntry("system", "请求失败：$message")
            updateState {
                it.copy(
                    phase = Phase.LISTENING,
                    statusHint = presentation.statusHint,
                    lastFailedTurnText = text,
                    lastFailedTurnId = turnId
                )
            }
            if (!speakQuickPrompt(presentation.spokenPrompt, ProactivePushIdleGate.ActiveSpeechOrigin.DIALOG_TURN)) {
                tryDrainOrScheduleProactivePush()
            }
        }
        val startStreamCall: () -> Call = {
            turnPerf?.markNetRequestStart()
            AgyChatApp.instance.api.streamVoiceChat(
                voiceSessionId = voiceSessionId,
                turnId = turnId,
                text = text,
                focusWtPid = focusWtPid,
                mode = currentMode,
                assistantName = assistantName,
                ttsVoice = voiceOpt.id,
                ttsVoiceLabel = voiceOpt.shortLabel,
                engineMode = engineMode,
                interruptedPrevSpokenText = interruptedPrev,
                interruptedPrevTurnId = interruptedPrevTurn,
                traceId = turnPerf?.traceId.orEmpty(),
                hostTag = boundTag,
                listener = object : VoiceChatStreamListener {
                override fun onFirstResponseByte() {
                    turnPerf?.markNetFirstByte()
                }

                override fun onEngineInfo(engineMode: String, model: String, routeSource: String) {
                    if (turnGen != ttsGeneration.get() || stopping.get() || autoConfirmedThisTurn.get()) return
                    turnPerf?.markEngineInfo(engineMode, model, routeSource)
                    DiagLogStore.log("Voice", "engine=$engineMode model=$model src=$routeSource")
                    val tag = when (engineMode) {
                        VoiceModelPluginStore.ENGINE_DIRECT_MAIN -> "主会话直通"
                        VoiceModelPluginStore.ENGINE_AGY_SUBAGENT -> "agy 子代理"
                        "agy_subagent_fallback_http" -> "轻量助手（备用）"
                        else -> ""
                    }
                    if (tag.isNotEmpty() && _state.value.phase == Phase.THINKING) {
                        val suffix = if (micMutedFlag) "（麦已静音）" else ""
                        updateState { cur ->
                            if (cur.phase == Phase.THINKING) {
                                cur.copy(statusHint = "$assistantName ($tag) 思考中$suffix...")
                            } else {
                                cur
                            }
                        }
                    }
                }

                override fun onToolStatus(tool: String, message: String) {
                    if (turnGen != ttsGeneration.get() || stopping.get() || autoConfirmedThisTurn.get()) return
                    DiagLogStore.log("Voice", "tool=$tool msg=$message")
                    updateState { it.copy(statusHint = message.ifBlank { "正在查询电脑状态..." }) }
                }

                override fun onDelta(delta: String) {
                    if (turnGen != ttsGeneration.get() || stopping.get() || autoConfirmedThisTurn.get()) return
                    turnPerf?.markNetFirstDelta()
                    val isHangingUp = hangingUp.get() || hangupRequestedByServer
                    accumulated.append(delta)
                    upsertAssistantEntry(assistantEntryId, accumulated.toString())
                    val sentences = sentenceChunker.push(delta)
                    if (sentences.isNotEmpty()) {
                        var enqueuedAny = false
                        val edgeCap = if (isHangingUp) 1500L else 0L
                        for (s in sentences) {
                            if (enqueueTtsSentence(s, turnGen, edgeTimeoutMs = edgeCap, perf = turnPerf)) enqueuedAny = true
                        }
                        if (enqueuedAny && turnGen == ttsGeneration.get() && !stopping.get() && !isHangingUp) {
                            val liveHint = if (micMutedFlag) "$assistantName 讲话中（麦已静音）" else speakingHint
                            updateState { it.copy(phase = Phase.SPEAKING, statusHint = liveHint) }
                            updateNotification(if (micMutedFlag) "讲话中（麦已静音）" else "$assistantName 播报中...")
                        }
                    }
                }

                override fun onPendingDispatch(draft: VoicePendingDispatch) {
                    if (turnGen != ttsGeneration.get() || stopping.get() || hangingUp.get()) return
                    DiagLogStore.log("Voice", "pending_dispatch id=${draft.dispatchId} pid=${draft.targetWtPid} autoConfirm=$explicitSendByUser")
                    updateState { it.copy(pendingDispatch = draft) }
                    if (explicitSendByUser && autoConfirmedThisTurn.compareAndSet(false, true)) {
                        turnPerf?.finishAndReport("ok")
                        turnPerf?.let { activeTurnPerfRef.compareAndSet(it, null) }
                        interruptPlaybackAndUpstream()
                        confirmPendingDispatchNow(enqueueIfBusy = true)
                    }
                }

                override fun onAutoDispatched(deliveryMode: String, summary: String, reason: String) {
                    if (turnGen != ttsGeneration.get() || stopping.get() || hangingUp.get()) return
                    if (reason == "user_confirmed") {
                        cancelRevokeCountdown()
                        updateState { it.copy(pendingDispatch = null, revokeCountdownMs = 0L) }
                    }
                    val modeTag = if (deliveryMode == "queued") "已排入待发队列" else "已直接发给主会话"
                    val desc = summary.ifBlank { if (reason == "user_confirmed") "已确认派发任务" else "只读查询指令" }
                    DiagLogStore.log("Voice", "auto_dispatched reason=$reason mode=$deliveryMode summary=$desc")
                    val label = if (reason == "user_confirmed") {
                        "[已确认] 已确认直发（$modeTag）：$desc"
                    } else {
                        "[只读直发] 免确认只读直发（$modeTag）：$desc"
                    }
                    appendEntry("system", label)
                }

                override fun onPendingRuleChange(change: VoicePendingRuleChange) {
                    if (turnGen != ttsGeneration.get() || stopping.get() || hangingUp.get()) return
                    handleIncomingPendingRuleChange(change, "chat_sse")
                }

                override fun onRuleChangeResolved(event: VoiceRuleChangeResolvedEvent) {
                    if (turnGen != ttsGeneration.get() || stopping.get()) return
                    handleRuleChangeResolvedEvent(event, "chat_sse")
                }

                override fun onUiAction(action: VoiceUiAction) {
                    if (turnGen != ttsGeneration.get() || stopping.get() || autoConfirmedThisTurn.get()) return
                    DiagLogStore.log(
                        "Voice",
                        "ui_action id=${action.actionId} type=${action.type} target=${action.targetId} kind=${action.targetKind} pid=${action.wtPid} switchFocus=${action.switchVoiceFocus}"
                    )
                    VoiceUiActionRouter.enqueueOrDispatch(
                        context = applicationContext,
                        action = action,
                        boundHostId = boundHostId
                    )
                    if (VoiceUiActionLogic.shouldDeferVoiceFocusSwitch(action) &&
                        !hangingUp.get() &&
                        !hangupRequestedByServer
                    ) {
                        val isSameFocus = action.wtPid == focusWtPid &&
                            (action.conversationId.isBlank() || focusConvId.isBlank() || action.conversationId == focusConvId)
                        if (!isSameFocus) {
                            val targetHost = boundHostId.ifBlank { AgyChatApp.instance.getActiveHostId() }
                            val targetEpoch = if (boundHostEpoch > 0L) boundHostEpoch else AgyChatApp.instance.currentHostEpoch()
                            synchronized(ttsLock) {
                                if (turnGen == ttsGeneration.get() && !stopping.get() && !hangingUp.get() && !hangupRequestedByServer) {
                                    pendingFocusSwitch = PendingFocusSwitch(
                                        turnGen = turnGen,
                                        targetHostId = targetHost,
                                        targetHostEpoch = targetEpoch,
                                        wtPid = action.wtPid,
                                        conversationId = action.conversationId,
                                        title = action.title
                                    )
                                }
                            }
                        }
                    }
                }

                override fun onHangup(reason: String, farewell: String) {
                    if (turnGen != ttsGeneration.get() || stopping.get() || autoConfirmedThisTurn.get()) return
                    DiagLogStore.log("Voice", "server hangup reason=$reason")
                    cancelRevokeCountdown()
                    publishLiveMicLevel(0f)
                    hangupRequestedByServer = true
                    hangupServerFarewell = farewell.trim()
                    pendingFocusSwitch = null
                    hangingUp.set(true)
                    updateState {
                        it.copy(
                            phase = Phase.HANGING_UP,
                            revokeCountdownMs = 0L,
                            statusHint = farewell.ifBlank { "正在挂断..." }
                        )
                    }
                    updateNotification("正在挂断...")
                    scheduleHangupWatchdog(if (farewell.length > 24 || _state.value.pendingDispatch != null) 8500L else 6000L)
                }

                override fun onDone(fullText: String, deferredToPush: Boolean) {
                    var clearedOwnCall = false
                    synchronized(ttsLock) {
                        turnStreamEnded.set(true)
                        val myCall = turnCallRef.get()
                        val ownsActive = (myCall != null && activeSseCall === myCall) ||
                            (myCall == null && turnGen == ttsGeneration.get())
                        if (ownsActive) {
                            activeSseCall = null
                            clearedOwnCall = true
                            if (turnGen != ttsGeneration.get()) {
                                sseTurnDone.set(true)
                            }
                        }
                    }
                    if (turnGen != ttsGeneration.get() || stopping.get() || autoConfirmedThisTurn.get()) {
                        if (clearedOwnCall && !stopping.get() && !hangingUp.get()) {
                            recoverStuckSpeakingPhaseIfIdle("sse_stale_done")
                            if (!audioFocusLost) {
                                tryDrainOrScheduleProactivePush()
                            }
                        }
                        return
                    }
                    proactivePushGate.markDialogActivity(monotonicNowMs())
                    turnPerf?.markNetDone(deferredToPush, fullText.length)
                    val isHangingUp = hangingUp.get() || hangupRequestedByServer
                    val tail = sentenceChunker.flush()
                    if (tail.isNotEmpty()) {
                        val enq = enqueueTtsSentence(
                            tail,
                            turnGen,
                            edgeTimeoutMs = if (isHangingUp) 1500L else 0L,
                            perf = turnPerf
                        )
                        if (enq && turnGen == ttsGeneration.get() && !stopping.get() && !isHangingUp) {
                            val liveHint = if (micMutedFlag) "$assistantName 讲话中（麦已静音）" else speakingHint
                            updateState { it.copy(phase = Phase.SPEAKING, statusHint = liveHint) }
                            updateNotification(if (micMutedFlag) "讲话中（麦已静音）" else "$assistantName 播报中...")
                        }
                    } else if (isHangingUp && accumulated.isEmpty() && hangupServerFarewell.isNotBlank()) {
                        enqueueTtsSentence(hangupServerFarewell, turnGen, edgeTimeoutMs = 1500L, perf = turnPerf)
                    }
                    if (fullText.isNotBlank()) {
                        upsertAssistantEntry(assistantEntryId, fullText)
                    }
                    DiagLogStore.log("Voice", "onDone chars=${fullText.length} pendingTts=${ttsPendingUtterances.get()} hangup=$isHangingUp deferred=$deferredToPush")
                    val allPlaybackDone = synchronized(ttsLock) {
                        if (turnGen != ttsGeneration.get() || stopping.get()) {
                            false
                        } else {
                            sseTurnDone.set(true)
                            ttsPendingUtterances.get() <= 0
                        }
                    }
                    if (allPlaybackDone) {
                        if (isHangingUp) {
                            pendingFocusSwitch = null
                            turnPerf?.finishAndReport("hangup")
                            stopSessionAndSelf()
                        } else {
                            if (deferredToPush && turnPerf != null) {
                                // Direct-main mode (both idle & queued): hold tracker until main_reply push finishes TTS playback.
                                putPendingPushPerf(turnPerf)
                                activeTurnPerfRef.compareAndSet(turnPerf, null)
                            } else {
                                turnPerf?.finishAndReport("ok")
                                activeTurnPerfRef.compareAndSet(turnPerf, null)
                            }
                            if (!consumeAndTriggerPendingFocusSwitchIfReady()) {
                                val idleHint = if (deferredToPush && fullText.isBlank()) {
                                    if (micMutedFlag) "已发给主会话，回复后自动播报（麦已静音）" else "已发给主会话，回复后自动播报"
                                } else {
                                    null
                                }
                                enterListeningAfterTurn(customIdleHint = idleHint)
                            }
                        }
                    }
                }

                override fun onError(message: String, errorCode: String) {
                    handleTurnStreamError(message, errorCode)
                }
            }
            )
        }
        // Coordinate activeSseCall assignment with interruptPlaybackAndUpstream under ttsLock (P1-1),
        // and guard synchronous launch failures so sseTurnDone / THINKING never wedge (P1-2).
        fun launchStreamForTurn() {
            var createdCall: Call? = null
            try {
                val canStart = synchronized(ttsLock) {
                    turnGen == ttsGeneration.get() && !stopping.get() && !hangingUp.get()
                }
                if (!canStart) return
                createdCall = startStreamCall()
                turnCallRef.set(createdCall)
                val stale = synchronized(ttsLock) {
                    if (turnGen != ttsGeneration.get() || stopping.get() || hangingUp.get()) {
                        true
                    } else {
                        if (!turnStreamEnded.get()) {
                            activeSseCall = createdCall
                        }
                        false
                    }
                }
                if (stale) {
                    runCatching { createdCall.cancel() }
                }
            } catch (t: Throwable) {
                runCatching { createdCall?.cancel() }
                val errCode = if (t is java.io.IOException) "transport_error" else "launch_exception"
                val errMsg = t.message?.takeIf { it.isNotBlank() } ?: t.javaClass.simpleName
                DiagLogStore.log("Voice", "launchStreamForTurn sync exception: code=$errCode msg=$errMsg")
                handleTurnStreamError(errMsg, errCode)
                if (t is Error) {
                    throw t
                }
            }
        }
        val cancelJob = pendingCancelSyncJob
        if (cancelJob != null && cancelJob.isActive) {
            serviceScope.launch(Dispatchers.IO) {
                withTimeoutOrNull(400L) { cancelJob.join() }
                launchStreamForTurn()
            }
        } else {
            launchStreamForTurn()
        }
    }

    private fun retryLastFailedTurn() {
        if (hangingUp.get() || stopping.get()) return
        lastVoiceActivityAtMs = System.currentTimeMillis()
        val text = _state.value.lastFailedTurnText
        val turnId = _state.value.lastFailedTurnId.ifBlank { "t_" + UUID.randomUUID().toString().take(8) }
        if (text.isNotBlank()) {
            sendTurnToConcierge(text, turnId, allowAutoRetry = false)
        }
    }

    private fun startHandsfreeRevokeCountdown(draft: VoicePendingDispatch) {
        cancelRevokeCountdown()
        revokeListeningArmed = false
        // Avoid speaking any cancel keyword in TTS AND wait 450ms tail guard before arming mic cancel.
        speakQuickPrompt("好的，三秒后发给电脑执行。", ProactivePushIdleGate.ActiveSpeechOrigin.DIALOG_TURN)
        revokeCountdownJob = serviceScope.launch {
            var waited = 0L
            while (ttsPendingUtterances.get() > 0 && waited < 4500L) {
                delay(100)
                waited += 100
            }
            delay(450L)
            engine?.resetUtterance()
            latestPartial = ""
            revokeListeningArmed = true
            var left = VoiceTurnController.DISPATCH_REVOKE_COUNTDOWN_MS
            while (left > 0L) {
                updateState { it.copy(revokeCountdownMs = left, statusHint = "派发倒计时 ${((left + 999) / 1000)} 秒，说「取消」可撤回") }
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

    private fun confirmPendingDispatchNow(enqueueIfBusy: Boolean): Boolean {
        if (hangingUp.get() || stopping.get()) return false
        lastVoiceActivityAtMs = System.currentTimeMillis()
        proactivePushGate.markDialogActivity(monotonicNowMs())
        cancelRevokeCountdown()
        val draft = _state.value.pendingDispatch ?: return false
        if (VoiceWave2Logic.isForbiddenResetCommand(draft.prompt)) {
            updateState {
                it.copy(
                    pendingDispatch = null,
                    revokeCountdownMs = 0L,
                    statusHint = "安全策略禁止通过语音派发重置类指令（/clear、/reset、/new）"
                )
            }
            return false
        }
        if (!confirmingDispatchId.compareAndSet(null, draft.dispatchId)) return false
        updateState { it.copy(statusHint = "正在确认派发到 #${draft.targetShortCode}...") }
        val boundTag = io.qzz.ifly.agychat.HostTag(boundHostId, boundHostEpoch)
        serviceScope.launch {
            try {
                val res = AgyChatApp.instance.api.confirmVoiceDispatch(
                    voiceSessionId = draft.voiceSessionId,
                    dispatchId = draft.dispatchId,
                    expectedHash = draft.expectedHash,
                    enqueueIfBusy = enqueueIfBusy,
                    hostTag = boundTag
                )
                if (hangingUp.get() || stopping.get()) return@launch
                val msg = if (res.deliveryMode == "queued") {
                    "已加入 #${draft.targetShortCode} 的待发队列"
                } else {
                    "已发送给 #${draft.targetShortCode} 执行"
                }
                val spokenReceipt = if (res.deliveryMode == "queued") {
                    "好的，已加入待发队列。"
                } else {
                    "好的，已经发过去了。"
                }
                appendEntry("system", "[已派发] $msg")
                updateState {
                    it.copy(
                        pendingDispatch = null,
                        revokeCountdownMs = 0L,
                        phase = Phase.SPEAKING,
                        statusHint = msg
                    )
                }
                if (!speakQuickPrompt(spokenReceipt, ProactivePushIdleGate.ActiveSpeechOrigin.DIALOG_TURN)) {
                    updateState {
                        if (it.phase == Phase.SPEAKING) it.copy(phase = Phase.LISTENING) else it
                    }
                }
            } catch (t: Throwable) {
                if (hangingUp.get() || stopping.get()) return@launch
                val err = t.message ?: "派发失败"
                appendEntry("system", "[警告] 派发未完成：$err")
                updateState {
                    it.copy(
                        pendingDispatch = null,
                        revokeCountdownMs = 0L,
                        phase = Phase.SPEAKING,
                        statusHint = "派发失败：$err"
                    )
                }
                if (!speakQuickPrompt("派发失败，请稍后查看。", ProactivePushIdleGate.ActiveSpeechOrigin.DIALOG_TURN)) {
                    updateState {
                        if (it.phase == Phase.SPEAKING) it.copy(phase = Phase.LISTENING) else it
                    }
                }
            } finally {
                confirmingDispatchId.compareAndSet(draft.dispatchId, null)
                if (!hangingUp.get() && !stopping.get() && _state.value.phase == Phase.LISTENING) {
                    tryDrainOrScheduleProactivePush()
                }
            }
        }
        return true
    }

    private fun handleIncomingPendingRuleChange(change: VoicePendingRuleChange, source: String) {
        if (change.proposalId.isBlank()) return
        DiagLogStore.log(
            "Voice",
            "pending_rule_change ($source) id=${change.proposalId} op=${change.op} summary=${change.summary.take(48)}"
        )
        updateState { cur ->
            cur.copy(
                pendingRuleChange = change,
                ruleChangeSubmitting = false
            )
        }
        syncMediaSessionState()
    }

    private fun handleRuleChangeResolvedEvent(event: VoiceRuleChangeResolvedEvent, source: String) {
        DiagLogStore.log(
            "Voice",
            "rule_change_resolved ($source) id=${event.proposalId} status=${event.status} code=${event.code}"
        )
        applyBehaviorOverrides(event.behaviorOverrides, "rule_change_resolved:$source")
        updateState { cur ->
            val current = cur.pendingRuleChange
            val shouldClear = current != null &&
                (event.proposalId.isBlank() || current.proposalId == event.proposalId)
            if (shouldClear) {
                cur.copy(pendingRuleChange = null, ruleChangeSubmitting = false)
            } else {
                cur
            }
        }
        syncMediaSessionState()
    }

    private fun confirmPendingRuleChangeNow(requestedProposalId: String) {
        if (hangingUp.get() || stopping.get()) return
        val pending = _state.value.pendingRuleChange ?: return
        val cleanRequestedId = requestedProposalId.trim()
        if (cleanRequestedId.isNotEmpty() && pending.proposalId != cleanRequestedId) return
        if (!confirmingRuleChangeId.compareAndSet(null, pending.proposalId)) return
        val reqSessionId = voiceSessionId
        val reqHostId = boundHostId
        val reqHostEpoch = boundHostEpoch
        val reqBindGen = sessionBindGen.get()
        lastVoiceActivityAtMs = System.currentTimeMillis()
        proactivePushGate.markDialogActivity(monotonicNowMs())
        updateState { cur ->
            if (cur.pendingRuleChange?.proposalId == pending.proposalId) {
                cur.copy(ruleChangeSubmitting = true, statusHint = "正在保存个性化规则...")
            } else {
                cur
            }
        }
        val apiSessionId = pending.voiceSessionId.ifBlank { reqSessionId }
        val boundTag = io.qzz.ifly.agychat.HostTag(reqHostId, reqHostEpoch)
        serviceScope.launch(Dispatchers.IO) {
            fun isSameScope(): Boolean = VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                expectedHostId = reqHostId,
                currentHostId = boundHostId,
                expectedSessionId = reqSessionId,
                currentSessionId = voiceSessionId,
                expectedBindGen = reqBindGen,
                currentBindGen = sessionBindGen.get(),
                running = _state.value.running,
                stopping = stopping.get(),
                hangingUp = hangingUp.get()
            )
            try {
                val res = AgyChatApp.instance.api.confirmVoiceRuleChange(
                    voiceSessionId = apiSessionId,
                    proposalId = pending.proposalId,
                    expectedHash = pending.actionHash,
                    hostTag = boundTag
                )
                if (!isSameScope()) return@launch
                when (res) {
                    is VoiceRuleApiResult.Success -> {
                        applyBehaviorOverrides(res.data.behaviorOverrides, "rule_confirm_http")
                        val desc = pending.summary.ifBlank { "个性化规则已更新" }
                        appendEntry("system", "[规则已保存] $desc")
                        updateState { cur ->
                            val clearCard = cur.pendingRuleChange?.proposalId == pending.proposalId
                            cur.copy(
                                pendingRuleChange = if (clearCard) null else cur.pendingRuleChange,
                                ruleChangeSubmitting = false,
                                statusHint = "个性化规则已保存"
                            )
                        }
                        syncMediaSessionState()
                    }
                    is VoiceRuleApiResult.ConflictSystemRule -> {
                        appendEntry("system", "[规则未保存] ${res.error}")
                        updateState { cur ->
                            val clearCard = cur.pendingRuleChange?.proposalId == pending.proposalId
                            cur.copy(
                                pendingRuleChange = if (clearCard) null else cur.pendingRuleChange,
                                ruleChangeSubmitting = false,
                                statusHint = res.error
                            )
                        }
                        syncMediaSessionState()
                    }
                    is VoiceRuleApiResult.NotSupported404 -> {
                        updateState { cur ->
                            val clearCard = cur.pendingRuleChange?.proposalId == pending.proposalId
                            cur.copy(
                                pendingRuleChange = if (clearCard) null else cur.pendingRuleChange,
                                ruleChangeSubmitting = false,
                                statusHint = res.message
                            )
                        }
                        syncMediaSessionState()
                    }
                    is VoiceRuleApiResult.Error -> {
                        val terminal = res.errorCode in setOf(
                            "proposal_expired",
                            "proposal_already_resolved",
                            "rule_changed_since_proposal",
                            "hash_mismatch",
                            "rule_limit_reached",
                            "rule_duplicate",
                            "rule_empty",
                            "rule_too_long",
                            "invalid_behavior_override",
                            "cannot_modify_system_rule"
                        )
                        if (terminal) {
                            appendEntry("system", "[规则未保存] ${res.message}")
                        }
                        updateState { cur ->
                            val clearCard = terminal && cur.pendingRuleChange?.proposalId == pending.proposalId
                            cur.copy(
                                pendingRuleChange = if (clearCard) null else cur.pendingRuleChange,
                                ruleChangeSubmitting = false,
                                statusHint = res.message
                            )
                        }
                        syncMediaSessionState()
                    }
                }
            } catch (t: Throwable) {
                DiagLogStore.log("Voice", "confirmVoiceRuleChange failed: ${t.message}")
                if (isSameScope()) {
                    updateState { cur ->
                        cur.copy(
                            ruleChangeSubmitting = false,
                            statusHint = "保存规则失败，请稍后重试"
                        )
                    }
                }
            } finally {
                if (isSameScope()) {
                    confirmingRuleChangeId.compareAndSet(pending.proposalId, null)
                }
            }
        }
    }

    private fun cancelPendingRuleChangeNow(requestedProposalId: String) {
        if (hangingUp.get() || stopping.get()) return
        val pending = _state.value.pendingRuleChange ?: return
        val cleanRequestedId = requestedProposalId.trim()
        if (cleanRequestedId.isNotEmpty() && pending.proposalId != cleanRequestedId) return
        if (confirmingRuleChangeId.get() == pending.proposalId) return
        val reqSessionId = voiceSessionId
        val reqHostId = boundHostId
        val reqHostEpoch = boundHostEpoch
        val reqBindGen = sessionBindGen.get()
        lastVoiceActivityAtMs = System.currentTimeMillis()
        proactivePushGate.markDialogActivity(monotonicNowMs())
        updateState { cur ->
            if (cur.pendingRuleChange?.proposalId == pending.proposalId) {
                cur.copy(
                    pendingRuleChange = null,
                    ruleChangeSubmitting = false,
                    statusHint = "已取消规则变更"
                )
            } else {
                cur
            }
        }
        appendEntry("system", "已取消规则变更")
        syncMediaSessionState()
        val apiSessionId = pending.voiceSessionId.ifBlank { reqSessionId }
        val boundTag = io.qzz.ifly.agychat.HostTag(reqHostId, reqHostEpoch)
        if (apiSessionId.isNotBlank()) {
            serviceScope.launch(Dispatchers.IO) {
                val res = runCatching {
                    AgyChatApp.instance.api.cancelVoiceRuleChange(
                        voiceSessionId = apiSessionId,
                        proposalId = pending.proposalId,
                        hostTag = boundTag
                    )
                }
                if (!VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                        expectedHostId = reqHostId,
                        currentHostId = boundHostId,
                        expectedSessionId = reqSessionId,
                        currentSessionId = voiceSessionId,
                        expectedBindGen = reqBindGen,
                        currentBindGen = sessionBindGen.get(),
                        running = _state.value.running,
                        stopping = stopping.get(),
                        hangingUp = hangingUp.get()
                    )
                ) {
                    return@launch
                }
                res.onFailure {
                    DiagLogStore.log("Voice", "cancelVoiceRuleChange sync failed: ${it.message}")
                }
            }
        }
    }

    private fun cancelPendingDispatch(reason: String) {
        lastVoiceActivityAtMs = System.currentTimeMillis()
        proactivePushGate.markDialogActivity(monotonicNowMs())
        cancelRevokeCountdown()
        // Atomically claim pendingDispatch once so concurrent cancel paths cannot double-sync (P1-2b).
        // Never overwrite Phase.SPEAKING -> LISTENING here so an active proactive push never leaks
        // pushBroadcastInFlight = true (P0-3).
        val prevState = _state.getAndUpdate { cur ->
            val keepSpeaking = cur.phase == Phase.SPEAKING
            cur.copy(
                pendingDispatch = null,
                revokeCountdownMs = 0L,
                phase = if (keepSpeaking) Phase.SPEAKING else Phase.LISTENING,
                statusHint = if (keepSpeaking) cur.statusHint else reason
            )
        }
        val cancelledDraft = prevState.pendingDispatch
        appendEntry("system", reason)
        if (prevState.phase != Phase.SPEAKING) {
            updateNotification(if (micMutedFlag) "麦已静音 · 持续播报主会话新回复" else "聆听中 · 麦克风收音中")
            tryDrainOrScheduleProactivePush()
        }
        if (cancelledDraft != null) {
            val sid = cancelledDraft.voiceSessionId.ifBlank { voiceSessionId }
            val did = cancelledDraft.dispatchId
            val boundTag = io.qzz.ifly.agychat.HostTag(boundHostId, boundHostEpoch)
            if (sid.isNotBlank()) {
                pendingCancelSyncJob?.cancel()
                var launchedJob: Job? = null
                launchedJob = serviceScope.launch(Dispatchers.IO) {
                    try {
                        runCatching {
                            AgyChatApp.instance.api.cancelVoiceDispatch(
                                voiceSessionId = sid,
                                dispatchId = did,
                                reason = reason,
                                hostTag = boundTag
                            )
                        }.onFailure {
                            DiagLogStore.log("Voice", "cancelVoiceDispatch sync failed: ${it.message}")
                        }
                    } finally {
                        if (pendingCancelSyncJob === launchedJob) {
                            pendingCancelSyncJob = null
                        }
                    }
                }
                pendingCancelSyncJob = launchedJob
            }
        }
    }

    private fun cancelRevokeCountdown() {
        revokeListeningArmed = false
        revokeCountdownJob?.cancel()
        revokeCountdownJob = null
    }

    // --- Natural Neural TTS Playback Pipeline (Edge Neural TTS primary + System TTS fallback) ---

    private fun startTtsPlaybackWorker() {
        ttsWorkerJob?.cancel()
        ttsWorkerJob = serviceScope.launch(Dispatchers.IO) {
            for (item in ttsChannel) {
                try {
                    if (item.gen != ttsGeneration.get() || stopping.get()) {
                        item.audioDeferred.cancel()
                        runCatching { item.activeCall.get()?.cancel() }
                        continue
                    }
                    val mp3Bytes = runCatching { item.audioDeferred.await() }.getOrNull()
                    if (item.gen != ttsGeneration.get() || stopping.get()) {
                        continue
                    }
                    requestTransientDuckAudioFocus()
                    // Track sentences that actually started playing so barge-in can annotate the exact cutoff.
                    synchronized(bargeInLock) {
                        if (item.gen == ttsGeneration.get() && currentAssistantEntryId.isNotBlank()) {
                            val prev = currentAssistantPlayedText
                            currentAssistantPlayedText = if (prev.isBlank()) item.text else "$prev ${item.text}"
                        }
                    }
                    val playedNeural = if (mp3Bytes != null && mp3Bytes.isNotEmpty()) {
                        DiagLogStore.log("Voice", "playMP3 bytes=${mp3Bytes.size} chars=${item.text.length}")
                        val ok = playMp3BytesSuspending(mp3Bytes, item.gen) {
                            item.perf?.markPlayStart("edge")
                        }
                        if (ok) item.perf?.markPlayEnd()
                        ok
                    } else {
                        DiagLogStore.log("Voice", "TTS empty/failed, falling back to system TTS chars=${item.text.length}")
                        false
                    }
                    if (!playedNeural && item.gen == ttsGeneration.get() && !stopping.get()) {
                        item.perf?.markTtsSynthEnd(
                            provider = "system",
                            audioBytes = 0,
                            isFirstSentence = item.isFirstSentence,
                            fallbackToSystem = item.isFirstSentence
                        )
                        item.perf?.markPlayStart("system")
                        playSystemTtsFallbackSuspending(item.text, item.gen)
                        item.perf?.markPlayEnd()
                    }
                } catch (_: Throwable) {
                    // Best-effort single sentence playback; keep worker loop alive.
                } finally {
                    inFlightTtsItems.remove(item)
                    val finishedAll = synchronized(ttsLock) {
                        if (item.gen == ttsGeneration.get()) {
                            val left = ttsPendingUtterances.decrementAndGet().coerceAtLeast(0)
                            left == 0
                        } else {
                            false
                        }
                    }
                    if (finishedAll) {
                        releaseAudioFocus()
                        if (hangingUp.get() || _state.value.phase == Phase.HANGING_UP) {
                            pendingFocusSwitch = null
                            clearPushBroadcastInFlight()
                            if (sseTurnDone.get() && !stopping.get()) {
                                item.perf?.finishAndReport("hangup")
                                stopSessionAndSelf()
                            }
                        } else if (sseTurnDone.get() && _state.value.phase == Phase.SPEAKING) {
                            val perfItem = item.perf
                            if (perfItem != null && perfItem.isDeferredWaitingPush()) {
                                // Direct-main queued ack finished speaking; hold tracker until main_reply push arrives.
                                putPendingPushPerf(perfItem)
                                activeTurnPerfRef.compareAndSet(perfItem, null)
                            } else {
                                perfItem?.finishAndReport("ok")
                                perfItem?.let { activeTurnPerfRef.compareAndSet(it, null) }
                            }
                            if (!consumeAndTriggerPendingFocusSwitchIfReady()) {
                                enterListeningAfterTurn()
                            }
                        } else if (sseTurnDone.get() && !stopping.get()) {
                            // Defensive slot & origin cleanup (P0-3 / P2-1): even when phase is
                            // LISTENING (e.g. speakQuickPrompt invoked while LISTENING) or diverged
                            // from SPEAKING as TTS drains, settle push slot, activeSpeechOrigin,
                            // and reschedule proactive push draining.
                            val clearedPush = synchronized(pushQueueLock) {
                                if (pushBroadcastInFlight) {
                                    pushBroadcastInFlight = false
                                    pushSlotGen.incrementAndGet()
                                    true
                                } else {
                                    false
                                }
                            }
                            val originBeforeEnd = proactivePushGate.activeSpeechOrigin
                            val needsOriginSettle = clearedPush ||
                                originBeforeEnd != ProactivePushIdleGate.ActiveSpeechOrigin.NONE
                            if (needsOriginSettle) {
                                val effectiveOrigin = if (clearedPush &&
                                    originBeforeEnd == ProactivePushIdleGate.ActiveSpeechOrigin.NONE
                                ) {
                                    ProactivePushIdleGate.ActiveSpeechOrigin.PROACTIVE_PUSH
                                } else {
                                    originBeforeEnd
                                }
                                proactivePushGate.onSpeechTurnEnded(
                                    origin = effectiveOrigin,
                                    now = monotonicNowMs()
                                )
                            }
                            if (pendingFocusSwitch != null) {
                                consumeAndTriggerPendingFocusSwitchIfReady()
                            } else if (needsOriginSettle) {
                                tryDrainOrScheduleProactivePush()
                            }
                        }
                    }
                }
            }
        }
    }

    private suspend fun playMp3BytesSuspending(
        mp3Bytes: ByteArray,
        gen: Long,
        onActualPlayStart: (() -> Unit)? = null
    ): Boolean {
        val tmpFile = File(cacheDir, "voice_tts_${gen}_${ttsSeq.incrementAndGet()}.mp3")
        val done = CompletableDeferred<Boolean>()
        val cleanedUp = AtomicBoolean(false)
        val envelopeRef = AtomicReference<FloatArray?>(null)
        val visualizerRef = AtomicReference<Visualizer?>(null)
        var localPlayer: MediaPlayer? = null
        var published = false
        var samplerJob: Job? = null
        var envelopeJob: Job? = null
        return try {
            // Write short MP3 to tmpFile (~1-3ms) to preserve MediaPlayer compatibility across
            // domestic ROM NuPlayer implementations, WITHOUT blocking playback on waveform decoding.
            withContext(Dispatchers.IO) {
                tmpFile.writeBytes(mp3Bytes)
            }
            if (gen != ttsGeneration.get() || stopping.get()) {
                return true
            }
            // Use USAGE_MEDIA in Bluetooth A2DP decoupled mode so audio routes cleanly through A2DP
            // instead of silent/unrouted HFP voice-call stream; use USAGE_VOICE_COMMUNICATION otherwise for HAL AEC.
            val mp = MediaPlayer()
            localPlayer = mp
            mp.apply {
                setAudioAttributes(
                    AudioAttributes.Builder()
                        .setUsage(currentPlaybackAudioUsage())
                        .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                        .build()
                )
                setDataSource(tmpFile.absolutePath)
                setOnCompletionListener { done.complete(true) }
                setOnErrorListener { _, _, _ ->
                    done.complete(false)
                    true
                }
                prepare()
            }
            val audioSessionId = runCatching { mp.audioSessionId }.getOrDefault(0)
            val started = synchronized(playerLock) {
                if (gen != ttsGeneration.get() || stopping.get()) {
                    false
                } else {
                    activePlayer = mp
                    activePlayerDone = done
                    published = true
                    playbackStartedAtMs = System.currentTimeMillis()
                    onActualPlayStart?.invoke()
                    mp.start()
                    true
                }
            }
            if (!started) {
                return true
            }
            // Decode MP3 amplitude envelope asynchronously from in-memory bytes under Semaphore(1)
            // so playback starts immediately without waiting 150~350ms and never races with tmpFile deletion.
            envelopeJob = serviceScope.launch(Dispatchers.Default) {
                mp3EnvelopeDecodeSemaphore.withPermit {
                    if (!isActive || cleanedUp.get() || done.isCompleted || gen != ttsGeneration.get() || stopping.get()) {
                        return@withPermit
                    }
                    val decoded = extractMp3AmplitudeEnvelope(mp3Bytes) {
                        !isActive || cleanedUp.get() || done.isCompleted || gen != ttsGeneration.get() || stopping.get()
                    }
                    if (cleanedUp.get() || done.isCompleted || gen != ttsGeneration.get() || stopping.get()) {
                        return@withPermit
                    }
                    if (decoded != null && decoded.isNotEmpty()) {
                        envelopeRef.set(decoded)
                    } else if (audioSessionId > 0) {
                        // Protect BargeInGate speaker echo threshold when envelope decoding fails/times out.
                        val vis = attachVisualizerLevelSampler(audioSessionId)
                        if (vis != null) {
                            val prev = visualizerRef.getAndSet(vis)
                            if (prev != null && prev !== vis) {
                                releaseVisualizerSafely(prev)
                            }
                            if (cleanedUp.get() || done.isCompleted || gen != ttsGeneration.get() || stopping.get()) {
                                releaseVisualizerSafely(visualizerRef.getAndSet(null))
                            }
                        }
                    }
                }
            }
            samplerJob = serviceScope.launch {
                try {
                    while (isActive && !done.isCompleted && gen == ttsGeneration.get() && !stopping.get()) {
                        val posMs = synchronized(playerLock) {
                            if (activePlayer === mp) {
                                runCatching { if (mp.isPlaying) mp.currentPosition else -1 }.getOrDefault(-1)
                            } else {
                                -1
                            }
                        }
                        if (posMs < 0) {
                            publishLivePlaybackLevel(0f)
                            if (synchronized(playerLock) { activePlayer !== mp }) break
                        } else {
                            val env = envelopeRef.get()
                            if (env != null && env.isNotEmpty()) {
                                val idx = (posMs / PLAYBACK_ENVELOPE_BUCKET_MS).coerceIn(0, env.lastIndex)
                                publishLivePlaybackLevel(env[idx])
                            } else if (visualizerRef.get() == null) {
                                // Smooth transition floor while async envelope decode finishes (~150ms)
                                // so BargeInGate never mistakes active playback for silence.
                                publishLivePlaybackLevel(0.26f)
                            }
                        }
                        delay(PLAYBACK_ENVELOPE_BUCKET_MS.toLong())
                    }
                } finally {
                    publishLivePlaybackLevel(0f)
                }
            }
            val result = withTimeoutOrNull(35_000L) { done.await() }
            result ?: false
        } catch (_: Throwable) {
            false
        } finally {
            cleanedUp.set(true)
            envelopeJob?.cancel()
            samplerJob?.cancel()
            releaseVisualizerSafely(visualizerRef.getAndSet(null))
            publishLivePlaybackLevel(0f)
            val toRelease = synchronized(playerLock) {
                val lp = localPlayer
                when {
                    lp == null -> null
                    !published -> lp
                    activePlayer === lp -> {
                        activePlayer = null
                        activePlayerDone = null
                        lp
                    }
                    else -> null
                }
            }
            toRelease?.let { mp ->
                runCatching {
                    if (mp.isPlaying) mp.stop()
                }
                runCatching { mp.release() }
            }
            runCatching { tmpFile.delete() }
        }
    }

    private suspend fun playSystemTtsFallbackSuspending(text: String, gen: Long) {
        val engineTts = tts ?: return
        if (!ttsReady.get() || text.isBlank() || gen != ttsGeneration.get() || stopping.get()) return
        val id = "$gen:fb_${ttsSeq.incrementAndGet()}"
        val waiter = CompletableDeferred<Unit>()
        fallbackUtteranceWaiters[id] = waiter
        var vis: Visualizer? = null
        try {
            if (gen != ttsGeneration.get() || stopping.get()) return
            vis = attachVisualizerLevelSampler(0)
            val usage = currentPlaybackAudioUsage()
            val stream = if (usage == AudioAttributes.USAGE_MEDIA) {
                AudioManager.STREAM_MUSIC
            } else {
                AudioManager.STREAM_VOICE_CALL
            }
            runCatching {
                engineTts.setAudioAttributes(
                    AudioAttributes.Builder()
                        .setUsage(usage)
                        .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                        .build()
                )
            }
            val params = Bundle().apply {
                putInt(TextToSpeech.Engine.KEY_PARAM_STREAM, stream)
            }
            playbackStartedAtMs = System.currentTimeMillis()
            val rc = engineTts.speak(text, TextToSpeech.QUEUE_FLUSH, params, id)
            if (rc == TextToSpeech.SUCCESS) {
                withTimeoutOrNull(25_000L) { waiter.await() }
            }
        } finally {
            fallbackUtteranceWaiters.remove(id)
            releaseVisualizerSafely(vis)
            publishLivePlaybackLevel(0f)
        }
    }

    /**
     * Decodes a short TTS MP3 byte array in memory via API 23+ [MediaDataSource] into 33ms-bucket
     * normalized PCM output amplitudes (0..1) so playback starts without blocking and decoding
     * never races with `tmpFile.delete()`. Checks [shouldAbort] every iteration to exit immediately
     * on barge-in or completion.
     */
    private fun extractMp3AmplitudeEnvelope(
        mp3Bytes: ByteArray,
        shouldAbort: () -> Boolean = { false }
    ): FloatArray? {
        if (mp3Bytes.isEmpty() || shouldAbort()) return null
        var extractor: MediaExtractor? = null
        var codec: MediaCodec? = null
        return runCatching {
            val ex = MediaExtractor()
            extractor = ex
            ex.setDataSource(object : MediaDataSource() {
                override fun readAt(position: Long, buffer: ByteArray, offset: Int, size: Int): Int {
                    if (position < 0L || position >= mp3Bytes.size) return -1
                    if (size <= 0 || offset < 0 || offset >= buffer.size) return 0
                    val avail = (mp3Bytes.size.toLong() - position).toInt()
                    val toCopy = minOf(size, avail, buffer.size - offset)
                    if (toCopy <= 0) return 0
                    System.arraycopy(mp3Bytes, position.toInt(), buffer, offset, toCopy)
                    return toCopy
                }

                override fun getSize(): Long = mp3Bytes.size.toLong()

                override fun close() = Unit
            })
            var trackIndex = -1
            var format: MediaFormat? = null
            for (i in 0 until ex.trackCount) {
                if (shouldAbort()) return@runCatching null
                val fmt = ex.getTrackFormat(i)
                val mime = fmt.getString(MediaFormat.KEY_MIME).orEmpty()
                if (mime.startsWith("audio/")) {
                    trackIndex = i
                    format = fmt
                    break
                }
            }
            if (trackIndex < 0 || format == null || shouldAbort()) return@runCatching null
            ex.selectTrack(trackIndex)
            val mime = format.getString(MediaFormat.KEY_MIME) ?: return@runCatching null
            var sampleRate = runCatching { format.getInteger(MediaFormat.KEY_SAMPLE_RATE) }.getOrDefault(24000).coerceAtLeast(8000)
            var channels = runCatching { format.getInteger(MediaFormat.KEY_CHANNEL_COUNT) }.getOrDefault(1).coerceIn(1, 2)

            val mc = MediaCodec.createDecoderByType(mime)
            codec = mc
            mc.configure(format, null, null, 0)
            mc.start()

            var bucketSampleTarget = ((sampleRate * channels * PLAYBACK_ENVELOPE_BUCKET_MS) / 1000).coerceAtLeast(128)
            val buckets = ArrayList<Float>(128)
            val bufInfo = MediaCodec.BufferInfo()
            var sawInputEos = false
            var sawOutputEos = false
            var sumSq = 0.0
            var peak = 0f
            var count = 0
            val deadlineMs = System.currentTimeMillis() + 350L

            while (!sawOutputEos && buckets.size < 1500 && System.currentTimeMillis() < deadlineMs && !shouldAbort()) {
                if (!sawInputEos) {
                    val inIdx = mc.dequeueInputBuffer(5_000L)
                    if (inIdx >= 0) {
                        val inBuf = mc.getInputBuffer(inIdx)
                        if (inBuf != null) {
                            val sampleSize = ex.readSampleData(inBuf, 0)
                            if (sampleSize < 0) {
                                mc.queueInputBuffer(inIdx, 0, 0, 0L, MediaCodec.BUFFER_FLAG_END_OF_STREAM)
                                sawInputEos = true
                            } else {
                                mc.queueInputBuffer(inIdx, 0, sampleSize, ex.sampleTime, 0)
                                ex.advance()
                            }
                        }
                    }
                }
                val outIdx = mc.dequeueOutputBuffer(bufInfo, 5_000L)
                if (outIdx == MediaCodec.INFO_OUTPUT_FORMAT_CHANGED) {
                    val outFmt = mc.outputFormat
                    sampleRate = runCatching { outFmt.getInteger(MediaFormat.KEY_SAMPLE_RATE) }.getOrDefault(sampleRate).coerceAtLeast(8000)
                    channels = runCatching { outFmt.getInteger(MediaFormat.KEY_CHANNEL_COUNT) }.getOrDefault(channels).coerceIn(1, 2)
                    bucketSampleTarget = ((sampleRate * channels * PLAYBACK_ENVELOPE_BUCKET_MS) / 1000).coerceAtLeast(128)
                } else if (outIdx >= 0) {
                    val outBuf = mc.getOutputBuffer(outIdx)
                    if (outBuf != null && bufInfo.size > 0 && bufInfo.offset >= 0 &&
                        bufInfo.offset + bufInfo.size <= outBuf.capacity()
                    ) {
                        val slice = outBuf.duplicate().apply {
                            clear()
                            limit(bufInfo.offset + bufInfo.size)
                            position(bufInfo.offset)
                            order(ByteOrder.LITTLE_ENDIAN)
                        }
                        val shortView = slice.asShortBuffer()
                        val remaining = shortView.remaining()
                        for (i in 0 until remaining) {
                            val v = shortView.get() / 32768.0f
                            val av = kotlin.math.abs(v)
                            if (av > peak) peak = av
                            sumSq += (v * v).toDouble()
                            count++
                            if (count >= bucketSampleTarget) {
                                val rms = kotlin.math.sqrt(sumSq / count).toFloat()
                                buckets.add(normalizeAudioRmsPeak(rms, peak))
                                sumSq = 0.0
                                peak = 0f
                                count = 0
                                if (buckets.size >= 1500) break
                            }
                        }
                    }
                    mc.releaseOutputBuffer(outIdx, false)
                    if ((bufInfo.flags and MediaCodec.BUFFER_FLAG_END_OF_STREAM) != 0) {
                        sawOutputEos = true
                    }
                }
            }
            if (shouldAbort()) {
                return@runCatching null
            }
            if (!sawOutputEos && buckets.size < 1500) {
                // Timed out before full decode: return null to fall back cleanly to live Visualizer.
                return@runCatching null
            }
            if (count > 0 && buckets.size < 1500) {
                val rms = kotlin.math.sqrt(sumSq / count).toFloat()
                buckets.add(normalizeAudioRmsPeak(rms, peak))
            }
            if (buckets.isEmpty()) null else buckets.toFloatArray()
        }.getOrNull().also {
            runCatching { codec?.stop() }
            runCatching { codec?.release() }
            runCatching { extractor?.release() }
        }
    }

    private fun attachVisualizerLevelSampler(audioSessionId: Int): Visualizer? {
        if (ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) != PackageManager.PERMISSION_GRANTED) {
            return null
        }
        var vis: Visualizer? = null
        return try {
            val created = Visualizer(audioSessionId)
            vis = created
            val range = Visualizer.getCaptureSizeRange()
            val targetSize = 256.coerceIn(range[0], range[1])
            created.captureSize = targetSize
            val rate = Visualizer.getMaxCaptureRate().coerceAtMost(20_000)
            created.setDataCaptureListener(
                object : Visualizer.OnDataCaptureListener {
                    override fun onWaveFormDataCapture(visualizer: Visualizer?, waveform: ByteArray?, samplingRate: Int) {
                        if (waveform == null || waveform.isEmpty()) return
                        var sumSq = 0.0
                        var peak = 0f
                        for (b in waveform) {
                            val centered = ((b.toInt() and 0xFF) - 128) / 128.0f
                            val av = kotlin.math.abs(centered)
                            if (av > peak) peak = av
                            sumSq += (centered * centered).toDouble()
                        }
                        val rms = kotlin.math.sqrt(sumSq / waveform.size).toFloat()
                        publishLivePlaybackLevel(normalizeAudioRmsPeak(rms, peak))
                    }

                    override fun onFftDataCapture(visualizer: Visualizer?, fft: ByteArray?, samplingRate: Int) = Unit
                },
                rate,
                true,
                false
            )
            created.enabled = true
            created
        } catch (_: Throwable) {
            releaseVisualizerSafely(vis)
            null
        }
    }

    private fun releaseVisualizerSafely(vis: Visualizer?) {
        if (vis == null) return
        runCatching { vis.enabled = false }
        runCatching { vis.release() }
    }

    private fun initSystemTtsFallback() {
        tts = TextToSpeech(this) { status ->
            if (status == TextToSpeech.SUCCESS) {
                tts?.language = Locale.SIMPLIFIED_CHINESE
                tts?.setSpeechRate(1.08f)
                tts?.setOnUtteranceProgressListener(object : UtteranceProgressListener() {
                    override fun onStart(utteranceId: String?) = Unit
                    override fun onDone(utteranceId: String?) {
                        utteranceId?.let { fallbackUtteranceWaiters.remove(it)?.complete(Unit) }
                    }
                    override fun onStop(utteranceId: String?, interrupted: Boolean) {
                        utteranceId?.let { fallbackUtteranceWaiters.remove(it)?.complete(Unit) }
                    }
                    @Deprecated("Deprecated in Java")
                    override fun onError(utteranceId: String?) {
                        utteranceId?.let { fallbackUtteranceWaiters.remove(it)?.complete(Unit) }
                    }
                })
                ttsReady.set(true)
            }
        }
    }

    private fun enterListeningAfterTurn(customIdleHint: String? = null) {
        if (hangingUp.get() || stopping.get() || _state.value.phase == Phase.HANGING_UP) {
            clearPushBroadcastInFlight()
            return
        }
        val wasMutedReminder = mutedReminderPlaying.getAndSet(false)
        synchronized(ttsLock) {
            if (sseTurnDone.get()) {
                activeSseCall = null
            }
        }
        publishLivePlaybackLevel(0f)
        pendingMuteFlushEpoch.set(-1L)
        utteranceResetPending.set(false)
        synchronized(utteranceCommitLock) {
            utteranceEpoch.incrementAndGet()
            svResetPending.set(true)
            listeningSvQueue.clearAndRelease()
            engine?.resetUtterance()
            resetUtterancePerfCounters()
            latestPartial = ""
            lastSpeechAtMs = 0L
            bufferStartedAtMs = 0L
            forceSendRequested = false
        }
        resetAssistantTurnTracking(clearPendingInterrupted = false)
        if (!wasMutedReminder) {
            lastVoiceActivityAtMs = System.currentTimeMillis()
        }
        echoGuardUntilMs = System.currentTimeMillis() + 450L
        val originBeforeEnd = if (wasMutedReminder) {
            ProactivePushIdleGate.ActiveSpeechOrigin.SYSTEM_REMINDER
        } else {
            proactivePushGate.activeSpeechOrigin
        }
        proactivePushGate.onSpeechTurnEnded(origin = originBeforeEnd, now = monotonicNowMs())
        clearPushBroadcastInFlight()
        val keepMutedBanner = micMutedFlag && _state.value.mutedSpeechHintVisible
        val resolvedHint = when {
            !customIdleHint.isNullOrBlank() -> customIdleHint
            keepMutedBanner -> MUTED_SPEECH_BANNER_HINT
            micMutedFlag -> "麦已静音 · 持续播报主会话新回复"
            else -> "聆听中..."
        }
        updateState {
            it.copy(
                phase = Phase.LISTENING,
                livePartialText = "",
                commitBufferProgress = 0f,
                statusHint = resolvedHint
            )
        }
        if (tryDrainOrScheduleProactivePush()) {
            return
        }
        DiagLogStore.log("Voice", "enterListeningAfterTurn micMuted=$micMutedFlag")
        updateNotification(
            when {
                keepMutedBanner -> "你没开麦克风 · 点此恢复麦克风"
                micMutedFlag -> "麦已静音 · 持续播报主会话新回复"
                else -> "聆听中 · 麦克风收音中"
            }
        )
    }

    private fun enqueueTtsSentence(
        sentence: String,
        expectedGen: Long,
        edgeTimeoutMs: Long = 0L,
        perf: VoiceTurnPerfTracker? = null
    ): Boolean {
        val clean = VoiceTurnController.dedupSpokenText(sentence)
        if (clean.isEmpty() || stopping.get()) return false
        val voiceId = VoiceModelPluginStore.getTtsVoice(this)
        val callRef = AtomicReference<Call?>(null)
        val traceIdForTts = perf?.traceId.orEmpty()
        synchronized(ttsLock) {
            if (expectedGen != ttsGeneration.get() || stopping.get()) return false
            if (ttsEnqueuedGen != expectedGen) {
                ttsEnqueuedGen = expectedGen
                ttsEnqueuedCountInGen = 0
                ttsFailureLockTracker.resetForGeneration(expectedGen)
            }
            val isFirstSentence = (ttsEnqueuedCountInGen == 0)
            ttsEnqueuedCountInGen++
            perf?.markTtsSynthStart()

            suspend fun synthesizeEdge(): ByteArray? {
                if (expectedGen != ttsGeneration.get() || stopping.get()) return null
                val budget = VoiceWave2Logic.resolveTtsBudget(
                    isFirstSentence = isFirstSentence,
                    explicitTimeoutMs = edgeTimeoutMs,
                    lockedToSystem = ttsFailureLockTracker.isLockedToSystem(expectedGen)
                )
                if (budget.skipEdge) {
                    DiagLogStore.log("Voice", "TTS skip Edge (locked to system TTS for gen=$expectedGen)")
                    return null
                }
                if (budget.effectiveTimeoutMs > 0L) {
                    val t0 = System.currentTimeMillis()
                    val bytes = withTimeoutOrNull(budget.effectiveTimeoutMs) {
                        try {
                            AgyChatApp.instance.api.synthesizeVoiceTtsSuspending(
                                text = clean,
                                voice = voiceId,
                                rate = "+5%",
                                traceId = traceIdForTts,
                                isFirstSentence = budget.sendFirstFlag,
                                callTimeoutMs = budget.effectiveTimeoutMs,
                                onCallCreated = { c ->
                                    callRef.set(c)
                                    if (expectedGen != ttsGeneration.get() || stopping.get()) {
                                        runCatching { c.cancel() }
                                    }
                                }
                            )
                        } catch (e: CancellationException) {
                            throw e
                        } catch (_: Throwable) {
                            null
                        }
                    }
                    if (expectedGen != ttsGeneration.get() || stopping.get()) {
                        runCatching { callRef.get()?.cancel() }
                        return null
                    }
                    if (bytes != null && bytes.isNotEmpty()) {
                        ttsFailureLockTracker.recordEdgeSuccess(expectedGen)
                        perf?.markTtsSynthEnd("edge", bytes.size, isFirstSentence = isFirstSentence)
                        DiagLogStore.log("Voice", "TTS ok first=$isFirstSentence ${bytes.size}B in ${System.currentTimeMillis() - t0}ms")
                        return bytes
                    }
                    runCatching { callRef.get()?.cancel() }
                    val userCanceled = (expectedGen != ttsGeneration.get() || stopping.get())
                    val locked = ttsFailureLockTracker.recordEdgeFailure(expectedGen, isUserCancellation = userCanceled)
                    DiagLogStore.log("Voice", "TTS timeout/empty first=$isFirstSentence cap=${budget.effectiveTimeoutMs}ms locked=$locked")
                    return null
                }
                var lastErr: Throwable? = null
                for (attempt in 1..budget.maxAttempts) {
                    if (expectedGen != ttsGeneration.get() || stopping.get()) return null
                    if (ttsFailureLockTracker.isLockedToSystem(expectedGen)) return null
                    val t0 = System.currentTimeMillis()
                    val bytes = try {
                        AgyChatApp.instance.api.synthesizeVoiceTtsSuspending(
                            text = clean,
                            voice = voiceId,
                            rate = "+5%",
                            traceId = traceIdForTts,
                            isFirstSentence = budget.sendFirstFlag,
                            callTimeoutMs = 0L,
                            onCallCreated = { c ->
                                callRef.set(c)
                                if (expectedGen != ttsGeneration.get() || stopping.get()) {
                                    runCatching { c.cancel() }
                                }
                            }
                        )
                    } catch (e: CancellationException) {
                        throw e
                    } catch (t: Throwable) {
                        lastErr = t
                        DiagLogStore.log("Voice", "TTS err try=$attempt: ${lastErr?.message?.take(100)}")
                        null
                    }
                    if (expectedGen != ttsGeneration.get() || stopping.get()) {
                        runCatching { callRef.get()?.cancel() }
                        return null
                    }
                    if (bytes != null && bytes.isNotEmpty()) {
                        ttsFailureLockTracker.recordEdgeSuccess(expectedGen)
                        perf?.markTtsSynthEnd("edge", bytes.size, isFirstSentence = isFirstSentence)
                        DiagLogStore.log("Voice", "TTS ok try=$attempt ${bytes.size}B in ${System.currentTimeMillis() - t0}ms")
                        return bytes
                    }
                    if (attempt < budget.maxAttempts) delay(300L)
                }
                val userCanceled = (expectedGen != ttsGeneration.get() || stopping.get())
                ttsFailureLockTracker.recordEdgeFailure(expectedGen, isUserCancellation = userCanceled)
                // Recoverable fallback to system TTS: do not poison turn status with error_stage;
                // tts_provider="system"/"mixed" captures the fallback cleanly.
                return null
            }

            // First sentence bypasses ttsPrefetchSemaphore so it never queues behind subsequent chunks,
            // while remaining strictly async on Dispatchers.IO (never UNDISPATCHED inside ttsLock).
            val deferred = serviceScope.async(Dispatchers.IO) {
                if (isFirstSentence) {
                    synthesizeEdge()
                } else {
                    ttsPrefetchSemaphore.withPermit {
                        synthesizeEdge()
                    }
                }
            }
            val item = TtsQueueItem(expectedGen, clean, voiceId, deferred, callRef, perf, isFirstSentence = isFirstSentence)
            inFlightTtsItems.add(item)
            ttsPendingUtterances.incrementAndGet()
            ttsChannel.trySend(item)
            return true
        }
    }

    private fun speakQuickPrompt(
        text: String,
        origin: ProactivePushIdleGate.ActiveSpeechOrigin = ProactivePushIdleGate.ActiveSpeechOrigin.DIALOG_TURN
    ): Boolean {
        val clean = text.trim()
        if (clean.isEmpty() || stopping.get()) return false
        resetAssistantTurnTracking(clearPendingInterrupted = false)
        stopPlaybackOnly()
        proactivePushGate.setActiveSpeechOrigin(origin)
        val gen = synchronized(ttsLock) {
            sseTurnDone.set(true)
            ttsGeneration.get()
        }
        val queued = enqueueTtsSentence(clean, gen)
        if (!queued) {
            proactivePushGate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.NONE)
        }
        return queued
    }

    private fun stopPlaybackOnly(
        preservePushSlot: Boolean = false,
        expectedPushSlotGen: Long? = null,
        keepTurnOpen: Boolean = false
    ): Boolean {
        if (!preservePushSlot) {
            clearPushBroadcastInFlight()
        }
        val staleItems = ArrayList<TtsQueueItem>()
        val proceeded = synchronized(ttsLock) {
            if (expectedPushSlotGen != null && expectedPushSlotGen != pushSlotGen.get()) {
                false
            } else {
                ttsGeneration.incrementAndGet()
                sseTurnDone.set(!keepTurnOpen)
                ttsPendingUtterances.set(0)
                while (true) {
                    val stale = ttsChannel.tryReceive().getOrNull() ?: break
                    staleItems.add(stale)
                    inFlightTtsItems.remove(stale)
                }
                for (item in inFlightTtsItems.toList()) {
                    staleItems.add(item)
                    inFlightTtsItems.remove(item)
                }
                true
            }
        }
        if (!proceeded) {
            return false
        }
        for (stale in staleItems) {
            stale.audioDeferred.cancel()
            runCatching { stale.activeCall.get()?.cancel() }
        }
        val (ownedPlayer, ownedDone, stillOwned) = synchronized(playerLock) {
            if (expectedPushSlotGen != null && expectedPushSlotGen != pushSlotGen.get()) {
                Triple(null, null, false)
            } else {
                val mp = activePlayer
                val done = activePlayerDone
                activePlayer = null
                activePlayerDone = null
                Triple(mp, done, true)
            }
        }
        if (!stillOwned) {
            return false
        }
        ownedPlayer?.let { mp ->
            runCatching {
                if (mp.isPlaying) mp.stop()
            }
            runCatching { mp.release() }
        }
        ownedDone?.complete(true)
        if (expectedPushSlotGen != null && expectedPushSlotGen != pushSlotGen.get()) {
            return false
        }
        for ((k, w) in fallbackUtteranceWaiters.entries.toList()) {
            fallbackUtteranceWaiters.remove(k)
            w.complete(Unit)
        }
        runCatching { tts?.stop() }
        playbackStartedAtMs = 0L
        publishLivePlaybackLevel(0f)
        releaseAudioFocus()
        return true
    }

    private fun consumeAndTriggerPendingFocusSwitchIfReady(): Boolean {
        val pending = synchronized(ttsLock) {
            val p = pendingFocusSwitch ?: return false
            if (stopping.get() || hangingUp.get() || hangupRequestedByServer) {
                pendingFocusSwitch = null
                return false
            }
            if (p.turnGen != ttsGeneration.get()) {
                pendingFocusSwitch = null
                return false
            }
            if (!sseTurnDone.get() || ttsPendingUtterances.get() > 0) {
                return false
            }
            pendingFocusSwitch = null
            p
        }
        DiagLogStore.log(
            "Voice",
            "deferred voice focus switch (in-process) host=${pending.targetHostId} pid=${pending.wtPid} conv=${pending.conversationId}"
        )
        serviceScope.launch(Dispatchers.Main.immediate) {
            applyDeferredVoiceFocusSwitch(pending)
        }
        return true
    }

    /**
     * In-process hot-switch for deferred `switch_voice_focus` after TTS drains.
     * Avoids `startForegroundService(ACTION_START)` / `startForeground(MICROPHONE)` re-entry on
     * Android 12+/14+ background/lockscreen calls and always restores listening state cleanly.
     */
    private fun applyDeferredVoiceFocusSwitch(pending: PendingFocusSwitch) {
        if (!_state.value.running || stopping.get() || hangingUp.get()) return
        val sameTarget = pending.wtPid <= 0L || (
            pending.wtPid == focusWtPid &&
                (pending.conversationId.isBlank() || pending.conversationId == focusConvId) &&
                (pending.targetHostId.isBlank() || pending.targetHostId == boundHostId)
            )
        if (sameTarget) {
            enterListeningAfterTurn()
            return
        }

        val app = AgyChatApp.instance
        val effHostId = pending.targetHostId.ifBlank { boundHostId }.ifBlank { app.getActiveHostId() }
        val effHostEpoch = when {
            pending.targetHostEpoch > 0L -> pending.targetHostEpoch
            boundHostEpoch > 0L -> boundHostEpoch
            else -> app.currentHostEpoch()
        }
        val prevVoiceSid = voiceSessionId
        val prevHostId = boundHostId
        val prevHostEpoch = boundHostEpoch

        boundHostId = effHostId
        boundHostEpoch = effHostEpoch
        focusWtPid = pending.wtPid
        focusConvId = pending.conversationId.trim()
        focusTitle = pending.title.trim()
        voiceSessionId = "v_" + UUID.randomUUID().toString().replace("-", "").take(12)
        remindedPendingDispatchId = ""
        pendingCancelSyncJob?.cancel()
        pendingCancelSyncJob = null
        resetMutedSpeechReminderState(hideBanner = true)

        stopVoicePushStream()
        interruptPlaybackAndUpstream()
        cancelRevokeCountdown()
        resetAssistantTurnTracking(clearPendingInterrupted = true)
        activeTurnPerfRef.getAndSet(null)?.finishAndReport("cancelled")
        pendingPushPerfByTrace.values.forEach { it.finishAndReport("cancelled") }
        pendingPushPerfByTrace.clear()
        resetUtterancePerfCounters()
        confirmingRuleChangeId.set(null)
        val expectedBindGen = synchronized(pushQueueLock) {
            val gen = sessionBindGen.incrementAndGet()
            proactivePushTimerJob?.cancel()
            proactivePushTimerJob = null
            pushSlotGen.incrementAndGet()
            pushBroadcastInFlight = false
            proactivePushGate.resetForSessionSwitch(monotonicNowMs())
            proactivePushGate.updateBehaviorConfig(
                idleGateMs = ProactivePushIdleGate.DEFAULT_PROACTIVE_IDLE_GATE_MS,
                proactivePushEnabled = true
            )
            gen
        }
        listeningFilter.clearConsecutiveIgnores()
        svResetPending.set(true)
        listeningSvQueue.clearAndRelease()
        if (prevVoiceSid.isNotBlank() && prevHostId.isNotBlank()) {
            app.deleteVoiceSessionAsync(prevVoiceSid, io.qzz.ifly.agychat.HostTag(prevHostId, prevHostEpoch))
        }

        val assistantName = VoiceModelPluginStore.getAssistantName(this)
        val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this)
        val switchedHint = "已切换到会话：${focusTitle.ifBlank { "#$focusWtPid" }}"
        updateState {
            it.copy(
                assistantName = assistantName,
                ttsVoiceLabel = voiceOpt.shortLabel,
                boundHostId = boundHostId,
                focusConvId = focusConvId,
                focusWtPid = focusWtPid,
                focusTitle = focusTitle,
                focusState = null,
                voiceSessionId = voiceSessionId,
                entries = emptyList(),
                pendingDispatch = null,
                pendingRuleChange = null,
                ruleChangeSubmitting = false,
                revokeCountdownMs = 0L,
                consecutiveSpeakerIgnoreCount = 0
            )
        }

        val newSid = voiceSessionId
        val newPid = focusWtPid
        val startTag = io.qzz.ifly.agychat.HostTag(boundHostId, boundHostEpoch)
        val engineMode = VoiceModelPluginStore.getEngineMode(this@VoiceSessionService)
        serviceScope.launch {
            val resp = runCatching {
                app.api.startVoiceSession(
                    voiceSessionId = newSid,
                    focusWtPid = newPid,
                    mode = currentMode,
                    assistantName = assistantName,
                    ttsVoice = voiceOpt.id,
                    ttsVoiceLabel = voiceOpt.shortLabel,
                    engineMode = engineMode,
                    hostTag = startTag
                )
            }.getOrNull()
            if (!VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                    expectedHostId = startTag.hostId,
                    currentHostId = boundHostId,
                    expectedSessionId = newSid,
                    currentSessionId = voiceSessionId,
                    expectedBindGen = expectedBindGen,
                    currentBindGen = sessionBindGen.get(),
                    running = _state.value.running,
                    stopping = stopping.get(),
                    hangingUp = hangingUp.get()
                )
            ) {
                return@launch
            }
            syncPerfToggleWithHostResponse(resp, startTag)
            applyBehaviorOverrides(
                VoiceRuleJsonParser.parseBehaviorOverridesFromOrgJson(resp),
                "session_focus_switch",
                resetToDefaultIfNull = true
            )
            startVoicePushStream()
        }
        enterListeningAfterTurn(customIdleHint = switchedHint)
    }

    private fun interruptPlaybackAndUpstream(keepTurnOpen: Boolean = false) {
        if (keepTurnOpen) {
            // Step 1 (pushQueueLock): invalidate any in-flight proactive push slotGen and arm
            // sseTurnDone=false before acquiring ttsLock (zero nested locks, zero race gap).
            synchronized(pushQueueLock) {
                proactivePushTimerJob?.cancel()
                proactivePushTimerJob = null
                pushSlotGen.incrementAndGet()
                sseTurnDone.set(false)
            }
        }
        val prevCall = synchronized(ttsLock) {
            ttsGeneration.incrementAndGet()
            pendingFocusSwitch = null
            val c = activeSseCall
            activeSseCall = null
            sseTurnDone.set(!keepTurnOpen)
            c
        }
        if (keepTurnOpen) {
            // Step 3 (pushQueueLock): clear pushBroadcastInFlight only after ttsLock has
            // permanently established sseTurnDone=false so no concurrent push can sneak in.
            synchronized(pushQueueLock) {
                pushBroadcastInFlight = false
                if (proactivePushGate.activeSpeechOrigin == ProactivePushIdleGate.ActiveSpeechOrigin.PROACTIVE_PUSH) {
                    proactivePushGate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.NONE)
                }
            }
        }
        runCatching { prevCall?.cancel() }
        sentenceChunker.clear()
        stopPlaybackOnly(preservePushSlot = keepTurnOpen, keepTurnOpen = keepTurnOpen)
    }

    private fun hasPrivateHeadsetConnected(): Boolean {
        val st = _state.value
        return st.audioOutputRoute == AudioOutputRoute.BLUETOOTH ||
            st.audioOutputRoute == AudioOutputRoute.WIRED ||
            st.audioOutputRoute == AudioOutputRoute.EARPIECE ||
            st.bluetoothScoActive
    }

    private fun hasConnectedBluetoothScoHeadset(am: AudioManager): Boolean {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            if (findBluetoothCommDevice(am) != null) return true
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
            val devices = runCatching { am.getDevices(AudioManager.GET_DEVICES_OUTPUTS) }.getOrNull() ?: return false
            return devices.any { dev ->
                dev.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                    (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S && dev.type == AudioDeviceInfo.TYPE_BLE_HEADSET)
            }
        }
        return false
    }

    private fun setupBluetoothAudioIfConnected() {
        val am = audioManager ?: return
        if (!scoReceiverRegistered) {
            runCatching {
                registerReceiver(scoReceiver, IntentFilter(AudioManager.ACTION_SCO_AUDIO_STATE_UPDATED))
                scoReceiverRegistered = true
            }
        }
        registerAudioDeviceWatchers(am)
        // Enter communication mode before querying availableCommunicationDevices so Android exposes BT HFP/BLE endpoints.
        runCatching { am.mode = AudioManager.MODE_IN_COMMUNICATION }
        refreshAvailableAudioDevices(am)
        val st = _state.value
        val initOut = when {
            st.bluetoothHeadsetAvailable -> AudioOutputRoute.BLUETOOTH
            st.wiredHeadsetAvailable -> AudioOutputRoute.WIRED
            st.speakerOn -> AudioOutputRoute.SPEAKER
            else -> AudioOutputRoute.EARPIECE
        }
        val initIn = when (initOut) {
            AudioOutputRoute.BLUETOOTH -> AudioInputRoute.BLUETOOTH
            AudioOutputRoute.WIRED -> if (st.wiredHeadsetHasMic) AudioInputRoute.WIRED else AudioInputRoute.PHONE_MIC
            else -> AudioInputRoute.PHONE_MIC
        }
        applyAudioRoutes(initOut, initIn, announceHint = false)
    }

    private fun registerAudioDeviceWatchers(am: AudioManager) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            if (commDeviceListener == null) {
                val listener = AudioManager.OnCommunicationDeviceChangedListener { dev ->
                    if (stopping.get() || !_state.value.running) return@OnCommunicationDeviceChangedListener
                    refreshAvailableAudioDevices(am)
                    val isBt = dev?.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                        dev?.type == AudioDeviceInfo.TYPE_BLE_HEADSET
                    val wasBt = _state.value.bluetoothScoActive
                    if (wasBt != isBt) {
                        updateState { it.copy(bluetoothScoActive = isBt) }
                        if (wasBt && !isBt && desiredOutputRoute == AudioOutputRoute.BLUETOOTH && !_state.value.bluetoothHeadsetAvailable) {
                            // BLE / BT headset disconnected mid-call: restore wired/speaker route & phone mic cleanly.
                            val fbOut = if (_state.value.wiredHeadsetAvailable) AudioOutputRoute.WIRED else AudioOutputRoute.SPEAKER
                            val fbIn = if (_state.value.wiredHeadsetHasMic) AudioInputRoute.WIRED else AudioInputRoute.PHONE_MIC
                            applyAudioRoutes(fbOut, fbIn, announceHint = true)
                        }
                    }
                }
                runCatching {
                    am.addOnCommunicationDeviceChangedListener(mainExecutor, listener)
                    commDeviceListener = listener
                }
            }
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M && audioDeviceCallback == null) {
            // Seed currently attached external headset IDs BEFORE registering AudioDeviceCallback so
            // Android's initial sticky onAudioDevicesAdded replay and BT profile churn never clobber
            // the user's chosen route or initial ready hint (P1-1).
            synchronized(knownBtDeviceIds) {
                knownBtDeviceIds.clear()
                knownWiredDeviceIds.clear()
                val existing = runCatching { am.getDevices(AudioManager.GET_DEVICES_ALL) }.getOrNull().orEmpty()
                for (dev in existing) {
                    if (dev.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                        (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S && dev.type == AudioDeviceInfo.TYPE_BLE_HEADSET)
                    ) {
                        knownBtDeviceIds.add(dev.id)
                    } else if (dev.type == AudioDeviceInfo.TYPE_WIRED_HEADSET ||
                        dev.type == AudioDeviceInfo.TYPE_WIRED_HEADPHONES ||
                        dev.type == AudioDeviceInfo.TYPE_USB_HEADSET
                    ) {
                        knownWiredDeviceIds.add(dev.id)
                    }
                }
            }
            val cb = object : AudioDeviceCallback() {
                override fun onAudioDevicesRemoved(removedDevices: Array<out AudioDeviceInfo>?) {
                    if (stopping.get() || !_state.value.running || removedDevices.isNullOrEmpty()) return
                    var btRemoved = false
                    var wiredRemoved = false
                    synchronized(knownBtDeviceIds) {
                        for (dev in removedDevices) {
                            if (dev.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                                (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S && dev.type == AudioDeviceInfo.TYPE_BLE_HEADSET)
                            ) {
                                knownBtDeviceIds.remove(dev.id)
                                btRemoved = true
                            } else if (dev.type == AudioDeviceInfo.TYPE_WIRED_HEADSET ||
                                dev.type == AudioDeviceInfo.TYPE_WIRED_HEADPHONES ||
                                dev.type == AudioDeviceInfo.TYPE_USB_HEADSET
                            ) {
                                knownWiredDeviceIds.remove(dev.id)
                                wiredRemoved = true
                            }
                        }
                    }
                    refreshAvailableAudioDevices(am)
                    if (btRemoved && !_state.value.bluetoothHeadsetAvailable &&
                        (desiredOutputRoute == AudioOutputRoute.BLUETOOTH || desiredInputRoute == AudioInputRoute.BLUETOOTH)
                    ) {
                        val fbOut = if (_state.value.wiredHeadsetAvailable) AudioOutputRoute.WIRED else AudioOutputRoute.SPEAKER
                        val fbIn = if (_state.value.wiredHeadsetHasMic) AudioInputRoute.WIRED else AudioInputRoute.PHONE_MIC
                        applyAudioRoutes(fbOut, fbIn, announceHint = true)
                    } else if (wiredRemoved && !_state.value.wiredHeadsetAvailable &&
                        (desiredOutputRoute == AudioOutputRoute.WIRED || desiredInputRoute == AudioInputRoute.WIRED)
                    ) {
                        val fbOut = if (_state.value.bluetoothHeadsetAvailable) AudioOutputRoute.BLUETOOTH else AudioOutputRoute.SPEAKER
                        val fbIn = if (fbOut == AudioOutputRoute.BLUETOOTH) AudioInputRoute.BLUETOOTH else AudioInputRoute.PHONE_MIC
                        applyAudioRoutes(fbOut, fbIn, announceHint = true)
                    }
                }

                override fun onAudioDevicesAdded(addedDevices: Array<out AudioDeviceInfo>?) {
                    if (stopping.get() || !_state.value.running || addedDevices.isNullOrEmpty()) return
                    var brandNewBt = false
                    var brandNewWired = false
                    synchronized(knownBtDeviceIds) {
                        for (dev in addedDevices) {
                            if (dev.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                                (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S && dev.type == AudioDeviceInfo.TYPE_BLE_HEADSET)
                            ) {
                                if (knownBtDeviceIds.add(dev.id)) {
                                    brandNewBt = true
                                }
                            } else if (dev.type == AudioDeviceInfo.TYPE_WIRED_HEADSET ||
                                dev.type == AudioDeviceInfo.TYPE_WIRED_HEADPHONES ||
                                dev.type == AudioDeviceInfo.TYPE_USB_HEADSET
                            ) {
                                if (knownWiredDeviceIds.add(dev.id)) {
                                    brandNewWired = true
                                }
                            }
                        }
                    }
                    refreshAvailableAudioDevices(am)
                    if (brandNewBt && _state.value.bluetoothHeadsetAvailable) {
                        // Automatically switch both output & mic only when a genuinely new Bluetooth headset connects.
                        applyAudioRoutes(AudioOutputRoute.BLUETOOTH, AudioInputRoute.BLUETOOTH, announceHint = true)
                    } else if (brandNewWired && _state.value.wiredHeadsetAvailable && desiredOutputRoute != AudioOutputRoute.BLUETOOTH) {
                        val nextIn = if (_state.value.wiredHeadsetHasMic) AudioInputRoute.WIRED else AudioInputRoute.PHONE_MIC
                        applyAudioRoutes(AudioOutputRoute.WIRED, nextIn, announceHint = true)
                    }
                }
            }
            runCatching {
                am.registerAudioDeviceCallback(cb, null)
                audioDeviceCallback = cb
            }
        }
    }

    private fun teardownBluetoothAudio() {
        val am = audioManager ?: return
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            (commDeviceListener as? AudioManager.OnCommunicationDeviceChangedListener)?.let { l ->
                runCatching { am.removeOnCommunicationDeviceChangedListener(l) }
            }
            commDeviceListener = null
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
            audioDeviceCallback?.let { cb ->
                runCatching { am.unregisterAudioDeviceCallback(cb) }
            }
            audioDeviceCallback = null
        }
        runCatching {
            am.isBluetoothScoOn = false
            am.stopBluetoothSco()
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                am.clearCommunicationDevice()
            }
            @Suppress("DEPRECATION")
            am.isSpeakerphoneOn = false
            am.mode = AudioManager.MODE_NORMAL
        }
        if (scoReceiverRegistered) {
            runCatching { unregisterReceiver(scoReceiver) }
            scoReceiverRegistered = false
        }
    }

    private fun currentPlaybackAudioUsage(): Int =
        if (btA2dpDecoupledFlag && _state.value.bluetoothA2dpMode) {
            AudioAttributes.USAGE_MEDIA
        } else {
            AudioAttributes.USAGE_VOICE_COMMUNICATION
        }

    private fun requestTransientDuckAudioFocus() {
        val am = audioManager ?: return
        val desiredUsage = currentPlaybackAudioUsage()
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            if (focusRequest == null || focusRequestUsage != desiredUsage) {
                focusRequest?.let { runCatching { am.abandonAudioFocusRequest(it) } }
                focusRequestUsage = desiredUsage
                focusRequest = AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK)
                    .setAudioAttributes(
                        AudioAttributes.Builder()
                            .setUsage(desiredUsage)
                            .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                            .build()
                    )
                    .setOnAudioFocusChangeListener(audioFocusListener)
                    .build()
            }
            focusRequest?.let { runCatching { am.requestAudioFocus(it) } }
        } else {
            val stream = if (desiredUsage == AudioAttributes.USAGE_MEDIA) {
                AudioManager.STREAM_MUSIC
            } else {
                AudioManager.STREAM_VOICE_CALL
            }
            @Suppress("DEPRECATION")
            runCatching {
                am.requestAudioFocus(
                    audioFocusListener,
                    stream,
                    AudioManager.AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK
                )
            }
        }
    }

    private fun releaseAudioFocus() {
        val am = audioManager ?: return
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            focusRequest?.let { runCatching { am.abandonAudioFocusRequest(it) } }
        } else {
            @Suppress("DEPRECATION")
            runCatching { am.abandonAudioFocus(audioFocusListener) }
        }
    }

    private fun stopSessionAndSelf() {
        if (!stopping.compareAndSet(false, true)) return
        hangingUp.set(true)
        pendingFocusSwitch = null
        activeTurnPerfRef.getAndSet(null)?.finishAndReport("hangup")
        pendingPushPerfByTrace.values.forEach { it.finishAndReport("hangup") }
        pendingPushPerfByTrace.clear()
        micMutedFlag = false
        pendingMuteFlushEpoch.set(-1L)
        utteranceResetPending.set(false)
        mutedReminderPlaying.set(false)
        resetMutedSpeechReminderState(hideBanner = false)
        remindedPendingDispatchId = ""
        confirmingRuleChangeId.set(null)
        hangupWatchdogJob?.cancel()
        hangupWatchdogJob = null
        pendingCancelSyncJob?.cancel()
        pendingCancelSyncJob = null
        idleWatchdogJob?.cancel()
        idleWatchdogJob = null
        identitySyncJob?.cancel()
        identitySyncJob = null
        hotwordsRefreshJob?.cancel()
        hotwordsRefreshJob = null
        pttWatchdogJob?.cancel()
        pttWatchdogJob = null
        pttHoldingFlag = false
        releaseMediaSession()
        stopVoicePushStream()
        synchronized(pushQueueLock) {
            sessionBindGen.incrementAndGet()
            proactivePushTimerJob?.cancel()
            proactivePushTimerJob = null
            pushSlotGen.incrementAndGet()
            pushBroadcastInFlight = false
            proactivePushGate.resetForSessionSwitch(monotonicNowMs())
            proactivePushGate.updateBehaviorConfig(
                idleGateMs = ProactivePushIdleGate.DEFAULT_PROACTIVE_IDLE_GATE_MS,
                proactivePushEnabled = true
            )
        }
        initJob?.cancel()
        initJob = null
        recording.set(false)
        publishLiveMicLevel(0f)
        cancelRevokeCountdown()
        interruptPlaybackAndUpstream()
        resetAssistantTurnTracking(clearPendingInterrupted = true)

        // Snapshot unsent draft BEFORE clearing UiState (Reminder #1 & P0-5):
        // Stop audio capture & join audioThread first so any in-flight feedAudio frame finishes
        // before we check speech presence and flush trailing Zipformer tokens.
        val snapBeforeStop = _state.value
        val assistantName = snapBeforeStop.assistantName.ifBlank { VoiceModelPluginStore.getAssistantName(this) }
        val pendingPrompt = snapBeforeStop.pendingDispatch?.prompt?.trim().orEmpty()

        val snapHostId = boundHostId
        val snapHostEpoch = boundHostEpoch
        val snapConvId = focusConvId
        val snapPid = focusWtPid
        val snapVoiceSid = voiceSessionId

        // Schedule server session cleanup on application-scoped IO scope so onDestroy() cannot cancel it (P0-4c).
        if (snapVoiceSid.isNotBlank() && snapHostId.isNotBlank()) {
            AgyChatApp.instance.deleteVoiceSessionAsync(
                snapVoiceSid,
                io.qzz.ifly.agychat.HostTag(snapHostId, snapHostEpoch)
            )
        }

        // Synchronize teardown with initJob audio startup under audioLifecycleLock so a concurrent
        // initJob can never re-enter MODE_IN_COMMUNICATION or start an orphan AudioRecord (P0-1).
        val (rec, t, aecToRel, nsToRel, eng) = synchronized(audioLifecycleLock) {
            val r = audioRecord
            audioRecord = null
            val th = audioThread
            audioThread = null
            val a = aec
            aec = null
            val n = ns
            ns = null
            val e = engine
            engine = null
            runCatching { r?.stop() }
            teardownBluetoothAudio()
            Tuple5(r, th, a, n, e)
        }
        runCatching { t?.join(1500) }
        val hadUncommittedSpeech = (snapBeforeStop.phase == Phase.LISTENING || snapBeforeStop.phase == Phase.BUFFERING_SEND) &&
            (lastSpeechAtMs > 0L || latestPartial.isNotBlank() || snapBeforeStop.livePartialText.isNotBlank())
        val flushedOnStop = if (pendingPrompt.isEmpty() && hadUncommittedSpeech && eng != null) {
            runCatching { eng.finishAndResetUtterance().trim() }.getOrDefault("")
        } else {
            ""
        }
        val rawPartial = flushedOnStop.ifBlank {
            snapBeforeStop.livePartialText.trim().ifBlank { latestPartial.trim() }
        }
        // Hangup draft guard: never persist a bystander's rejected partial into ChatSessionStore.
        val currentEpochRejected = listeningFilter.isEpochRejectedOtherSpeaker(utteranceEpoch.get())
        val usablePartial = if (!currentEpochRejected &&
            rawPartial.isNotEmpty() &&
            !VoiceTurnController.matchesHangupCommand(rawPartial, assistantName)
        ) {
            rawPartial
        } else ""
        val unsentDraft = pendingPrompt.ifBlank { usablePartial }
        latestPartial = ""
        lastSpeechAtMs = 0L
        bufferStartedAtMs = 0L
        forceSendRequested = false
        hasOfflineRecordedDraft.set(false)

        // Persist directly into ChatSessionStore so lock-screen / notification hangup never drops drafts (P0-5).
        val mergedDraft = if (unsentDraft.isNotEmpty() && snapHostId.isNotBlank()) {
            io.qzz.ifly.agychat.data.ChatSessionStore.appendAndSaveVoiceDraft(
                hostId = snapHostId,
                hostEpoch = snapHostEpoch,
                conversationId = snapConvId,
                wtPid = snapPid,
                voiceText = unsentDraft
            )
        } else null

        runCatching { rec?.release() }
        runCatching { aecToRel?.release() }
        runCatching { nsToRel?.release() }
        runCatching { eng?.release() }
        svReloadJob?.cancel()
        svReloadJob = null
        stopSvWorkerAndReleaseEngine(clearRingBuffer = true)
        listeningFilter.onCallEnded()
        ignoreTonePlayer.release()
        SoundEffectManager.setVoiceCallSuppressed(false)
        AgyChatApp.instance.setVoiceSessionActive(false)
        legacyScoTimeoutJob?.cancel()
        legacyScoTimeoutJob = null
        usingLegacyScoFallback = false
        desiredOutputRoute = AudioOutputRoute.SPEAKER
        desiredInputRoute = AudioInputRoute.PHONE_MIC
        synchronized(knownBtDeviceIds) {
            knownBtDeviceIds.clear()
            knownWiredDeviceIds.clear()
        }
        val nextDraftSeq = if (!mergedDraft.isNullOrEmpty()) handoffDraftSeqCounter.incrementAndGet() else 0L
        updateState { prev ->
            prev.copy(
                running = false,
                phase = Phase.IDLE,
                boundHostId = "",
                focusConvId = "",
                micMuted = false,
                mutedSpeechHintVisible = false,
                micLevel = 0f,
                livePartialText = "",
                commitBufferProgress = 0f,
                voiceprintActive = false,
                speakerFilterActive = false,
                speakerFilterSessionBypassed = false,
                speakerIgnoredEventSeq = prev.speakerIgnoredEventSeq,
                lastSpeakerIgnoredAtMs = 0L,
                consecutiveSpeakerIgnoreCount = 0,
                bluetoothScoActive = false,
                audioOutputRoute = AudioOutputRoute.SPEAKER,
                audioInputRoute = AudioInputRoute.PHONE_MIC,
                bluetoothHeadsetAvailable = false,
                bluetoothHeadsetName = "",
                wiredHeadsetAvailable = false,
                wiredHeadsetHasMic = false,
                pendingDispatch = null,
                pendingRuleChange = null,
                ruleChangeSubmitting = false,
                revokeCountdownMs = 0L,
                statusHint = "已结束通话",
                handoffDraftSeq = if (nextDraftSeq > 0L) nextDraftSeq else prev.handoffDraftSeq,
                handoffDraftHostId = if (nextDraftSeq > 0L) snapHostId else prev.handoffDraftHostId,
                handoffDraftHostEpoch = if (nextDraftSeq > 0L) snapHostEpoch else prev.handoffDraftHostEpoch,
                handoffDraftConvId = if (nextDraftSeq > 0L) snapConvId else prev.handoffDraftConvId,
                handoffDraftPid = if (nextDraftSeq > 0L) snapPid else prev.handoffDraftPid,
                handoffDraftText = if (nextDraftSeq > 0L) mergedDraft.orEmpty() else prev.handoffDraftText
            )
        }
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    override fun onDestroy() {
        stopSessionAndSelf()
        synchronized(pushQueueLock) {
            proactivePushTimerJob?.cancel()
            proactivePushTimerJob = null
        }
        ignoreTonePlayer.release()
        releaseMediaSession()
        ttsWorkerJob?.cancel()
        ttsChannel.close()
        runCatching { tts?.shutdown() }
        tts = null
        serviceScope.cancel()
        super.onDestroy()
    }

    private fun hasRecordAudioPermission(): Boolean =
        ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED

    private fun appendEntry(role: String, text: String, isGreeting: Boolean = false) {
        updateState { st ->
            val id = if (isGreeting) "greeting_" + UUID.randomUUID().toString() else UUID.randomUUID().toString()
            val list = (st.entries + TranscriptEntry(id, role, text, isGreeting = isGreeting)).takeLast(40)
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
                    "语音通话",
                    NotificationManager.IMPORTANCE_LOW
                )
            )
        }
    }

    private fun buildNotification(subtitle: String): Notification {
        ensureNotifChannel()
        val openIntent = if (focusWtPid > 0L || focusConvId.isNotBlank()) {
            Intent(this, MainActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
                putExtra(MainActivity.EXTRA_ROUTE_HOST_ID, boundHostId)
                putExtra(MainActivity.EXTRA_ROUTE_CONV_ID, focusConvId)
                putExtra(MainActivity.EXTRA_ROUTE_WT_PID, focusWtPid)
                putExtra(MainActivity.EXTRA_ROUTE_TITLE, focusTitle)
            }
        } else {
            Intent(this, VoiceCallActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
            }
        }
        val openPi = PendingIntent.getActivity(
            this,
            1,
            openIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        val isPaused = _state.value.micMuted || _state.value.phase == Phase.PAUSED
        val pauseLabel = if (isPaused) "恢复麦克风" else "静音麦克风"
        val togglePausePi = PendingIntent.getService(
            this,
            3,
            Intent(this, VoiceSessionService::class.java).apply {
                action = if (isPaused) ACTION_UNMUTE_MIC else ACTION_TOGGLE_PAUSE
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
        val assistantName = VoiceModelPluginStore.getAssistantName(this)
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_terminal)
            .setContentTitle("${titlePrefix}$assistantName 语音通话")
            .setContentText(subtitle)
            .setOngoing(true)
            .setContentIntent(openPi)
            .addAction(0, pauseLabel, togglePausePi)
            .addAction(0, "挂断", stopPi)
            .build()
    }

    private data class Tuple5<A, B, C, D, E>(val a: A, val b: B, val c: C, val d: D, val e: E)

    private fun updateNotification(subtitle: String) {
        val nm = getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
        runCatching { nm.notify(NOTIF_ID, buildNotification(subtitle)) }
    }
}
