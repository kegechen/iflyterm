package io.qzz.ifly.agychat.voice

import android.Manifest
import android.animation.ValueAnimator
import android.annotation.SuppressLint
import android.app.Activity
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.InsetDrawable
import android.graphics.drawable.LayerDrawable
import android.graphics.drawable.RippleDrawable
import android.net.Uri
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.provider.Settings
import android.text.TextUtils
import android.view.Gravity
import android.view.HapticFeedbackConstants
import android.view.MotionEvent
import android.view.View
import android.view.ViewGroup
import android.view.ViewTreeObserver
import android.view.accessibility.AccessibilityManager
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.HorizontalScrollView
import android.widget.ImageButton
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.HostSwitchingException
import io.qzz.ifly.agychat.HostTag
import io.qzz.ifly.agychat.MaxHeightScrollView
import io.qzz.ifly.agychat.R
import io.qzz.ifly.agychat.ThemeHelper
import io.qzz.ifly.agychat.UiFormatHelper
import io.qzz.ifly.agychat.data.DiagLogStore
import io.qzz.ifly.agychat.data.DraftUndoFetchResult
import io.qzz.ifly.agychat.data.VoicePolishFetchResult
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.Locale
import java.util.concurrent.atomic.AtomicInteger
import kotlin.math.abs

/**
 * Encapsulates redesigned Chat Composer voice & requirement-polish workflow (v1.1):
 * 1) Strict on-device offline hold-to-speak (`SHERPA_LOCAL` only, zero silent cloud fallback):
 *    - Empty composer: borderless bottom thumb blank zone (`tvEmptyVoiceHoldZone`, 110ms hold,
 *      16dp slop, 0px vertical shift, NEVER calls `hideIme()`); `etMessage` returns 100% to native
 *      typing & long-press paste.
 *    - Non-empty composer: compact mic icon (`btnVoiceDictate`) supports one-press hold-to-append.
 *    - Recording header: zero regular timer; equal-weight 3-slot single row (left status pill,
 *      centered 9-bar 108x28dp 30fps `VoiceLevelWaveView`, right equal-weight spacer or >=110s
 *      countdown warning), driven by `onAudioCaptureReady()` first-frame signal.
 * 2) AI requirement polish (`POST /api/voice/polish`):
 *    - Honest style-aware 2-tier loading copy (0~3s / >3s), cancelable mid-flight.
 *    - Ready preview card strictly converges to 2 buttons (`取消` / `确定`), zero direct-send button.
 * 3) Single-step undo bar (`已替换为整理后的需求 [撤销] [×]`) + server `/api/agy/draft/undo`.
 */
class ComposerVoiceController(
    private val activity: Activity,
    private val scope: CoroutineScope,
    private val cardComposer: LinearLayout,
    private val etMessage: EditText,
    private val llComposerToolbar: LinearLayout,
    private val tvEmptyVoiceHoldZone: TextView,
    private val tvDictationGestureHint: TextView,
    private val hsvComposerTools: HorizontalScrollView,
    private val llComposerTools: LinearLayout,
    private val btnVoiceDictate: ImageButton,
    private val btnPolishDraft: TextView,
    private val barDictation: LinearLayout,
    private val barPolishPreview: LinearLayout,
    private val barDraftUndo: LinearLayout,
    private val requestMicPermission: () -> Unit,
    private val onOpenVoiceModelDownload: () -> Unit,
    private val hostTagProvider: () -> HostTag,
    private val focusWtPidProvider: () -> Long,
    private val conversationIdProvider: () -> String,
    private val hasPendingImagesProvider: () -> Boolean,
    private val hasPendingQuoteProvider: () -> Boolean,
    private val isBusyImportingOrSendingProvider: () -> Boolean,
    private val onDictationActiveChanged: (Boolean) -> Unit,
    private val onReplaceDraftText: (String) -> Unit
) {
    private val dp = activity.resources.displayMetrics.density
    private val mainHandler = Handler(Looper.getMainLooper())
    private val engine = ComposerDictationEngine(activity, scope)

    private var serverPolishEnabled: Boolean = false
    private var sessionEpoch: Long = 0L
    private var statusFetchJob: Job? = null
    private var polishJob: Job? = null
    private var undoJob: Job? = null
    private var polishCooldownUntilMs: Long = 0L
    private var polishCooldownTickRunnable: Runnable? = null
    private var polishLoadingEscalationRunnable: Runnable? = null
    private var justDictatedChars: Int = 0
    private var polishPulseActive: Boolean = false
    private var polishPulseAnimator: ValueAnimator? = null
    private var polishPulseEndRunnable: Runnable? = null
    private var polishPillBgDrawable: GradientDrawable? = null
    private var polishPillStyledNight: Boolean? = null
    private var polishCompactLabel: Boolean = false
    private var lastLoggedPolishLayoutSig: String? = null
    private var reconcileLabelPending: Boolean = false
    private var reconcilePreDrawRegistered: Boolean = false

    private val reconcileLabelRunnable = Runnable {
        reconcileLabelPending = false
        reconcilePolishLabelNow()
    }
    private val reconcilePreDrawListener = object : ViewTreeObserver.OnPreDrawListener {
        override fun onPreDraw(): Boolean {
            unregisterReconcilePreDrawListener()
            reconcileLabelPending = false
            hsvComposerTools.removeCallbacks(reconcileLabelRunnable)
            reconcilePolishLabelNow()
            return true
        }
    }
    private val toolbarLayoutChangeListener = View.OnLayoutChangeListener { _, left, _, right, _, oldLeft, _, oldRight, _ ->
        if ((right - left) != (oldRight - oldLeft)) {
            if (btnPolishDraft.visibility == View.VISIBLE) {
                scheduleReconcilePolishLabel()
            } else {
                reconcileLabelPending = false
            }
        }
    }

    private enum class DictationUiStage {
        IDLE,
        PREPARING,
        LISTENING,
        CANCEL_ARMED,
        TRANSCRIBING
    }

    // One-press hold-to-speak state (shared between bottom blank hold zone & compact mic hold)
    private var preDictationPrefix: String = ""
    private var preDictationSuffix: String = ""
    private var dictationStage: DictationUiStage = DictationUiStage.IDLE
    private var dictationCaptureReady: Boolean = false
    private var dictationCancelArmed: Boolean = false
    private var holdRecordingActive: Boolean = false
    private var holdStartRawX: Float = 0f
    private var holdStartRawY: Float = 0f
    private var holdMovedBeyondSlop: Boolean = false
    private var holdPressRunnable: Runnable? = null
    private var pendingPermRetryFromHold: Boolean = false
    private var holdZoneLayoutActive: Boolean? = null

    // 30fps smooth Canvas wave loop (zero layoutParams.height mutations)
    private val latestWaveLevelBits = AtomicInteger(java.lang.Float.floatToRawIntBits(0f))
    private var waveLoopRunning: Boolean = false
    private val waveFrameRunnable = object : Runnable {
        override fun run() {
            if (!waveLoopRunning || activity.isFinishing || activity.isDestroyed) {
                waveLoopRunning = false
                return
            }
            val level = java.lang.Float.intBitsToFloat(latestWaveLevelBits.get())
            val mode = when (dictationStage) {
                DictationUiStage.LISTENING -> VoiceLevelWaveView.Mode.LISTENING
                DictationUiStage.PREPARING, DictationUiStage.TRANSCRIBING -> VoiceLevelWaveView.Mode.THINKING
                DictationUiStage.CANCEL_ARMED -> VoiceLevelWaveView.Mode.MUTED
                DictationUiStage.IDLE -> VoiceLevelWaveView.Mode.IDLE
            }
            dictWaveView.updateAudio(level, mode)
            if (dictationStage != DictationUiStage.IDLE) {
                mainHandler.postDelayed(this, 33L)
            } else {
                waveLoopRunning = false
            }
        }
    }

    // Polish preview state
    private var currentPolishRaw: String = ""
    private var currentPolishText: String = ""
    private var currentPolishStyle: String = "structured"
    private var currentPolishTerms: List<String> = emptyList()
    private var showingOriginalInPreview: Boolean = false
    private var isPolishing: Boolean = false

    // Local single-step undo snapshot + server undo availability
    private var localUndoPreviousText: String? = null
    private var serverUndoAvailable: Boolean = false

    // Dictation status bar dynamic views (v1.1 equal-weight 3-slot single row + separate perm-denied row)
    private lateinit var llDictThreeSlotRow: LinearLayout
    private lateinit var llDictStatusPill: LinearLayout
    private lateinit var viewDictStatusDot: View
    private lateinit var tvDictStatusLabel: TextView
    private lateinit var dictWaveView: VoiceLevelWaveView
    private lateinit var tvDictCountdownWarn: TextView
    private lateinit var llDictPermDeniedRow: LinearLayout
    private lateinit var tvDictPermText: TextView
    private lateinit var btnDictPermAction: TextView
    private lateinit var btnDictPermClose: TextView

    // Polish preview bar dynamic views (strictly 2 actions: 取消 / 确定)
    private lateinit var tvPolishTitle: TextView
    private lateinit var btnStyleStructured: TextView
    private lateinit var btnStyleConcise: TextView
    private lateinit var btnToggleOriginal: TextView
    private lateinit var btnPolishClose: TextView
    private lateinit var tvPolishTerms: TextView
    private lateinit var tvPolishOriginal: TextView
    private lateinit var tvPolishBody: TextView
    private lateinit var tvPolishError: TextView
    private lateinit var btnPolishCancel: TextView
    private lateinit var btnPolishConfirm: TextView
    private lateinit var btnPolishRetry: TextView

    // Undo bar dynamic views
    private lateinit var tvUndoHint: TextView
    private lateinit var btnUndoAction: TextView
    private lateinit var btnUndoDismiss: TextView

    init {
        buildDictationBarUi()
        buildPolishPreviewBarUi()
        buildDraftUndoBarUi()
        styleToolbarControls()
        bindInteractions()
        hsvComposerTools.addOnLayoutChangeListener(toolbarLayoutChangeListener)
        (hsvComposerTools.parent as? View)?.addOnLayoutChangeListener(toolbarLayoutChangeListener)
    }

    fun isDictating(): Boolean = engine.isRunning() || dictationStage != DictationUiStage.IDLE

    fun currentOfflineVoiceMode(): VoiceWave2Logic.OfflineComposerVoiceMode {
        return VoiceWave2Logic.resolveOfflineComposerVoiceMode(
            isVoiceBeta = VoicePluginProvider.isSupportedInBuild(),
            hasSherpaInstalled = engine.isSherpaOfflineReady()
        )
    }

    fun refreshCapabilities(force: Boolean = false) {
        if (!force && statusFetchJob?.isActive == true) return
        val reqEpoch = sessionEpoch
        val tag = hostTagProvider()
        if (tag.hostId.isBlank()) {
            serverPolishEnabled = false
            updateVisibility()
            return
        }
        statusFetchJob?.cancel()
        statusFetchJob = scope.launch {
            val st = runCatching {
                withContext(Dispatchers.IO) { AgyChatApp.instance.api.fetchVoiceStatus(tag) }
            }.getOrNull()
            if (activity.isFinishing || activity.isDestroyed || sessionEpoch != reqEpoch || hostTagProvider().epoch != tag.epoch) {
                return@launch
            }
            if (st != null) {
                serverPolishEnabled = st.polishEnabled
            }
            updateVisibility()
        }
    }

    fun onMicPermissionGranted() {
        barDictation.visibility = View.GONE
        if (pendingPermRetryFromHold) {
            pendingPermRetryFromHold = false
            Toast.makeText(activity, "已获得麦克风权限，长按底部空白区或麦克风即可离线语音转文字", Toast.LENGTH_SHORT).show()
        }
        updateVisibility()
    }

    fun onMicPermissionDenied() {
        pendingPermRetryFromHold = false
        showPermissionDeniedInlineBar()
    }

    private fun dismissDraftUndoState() {
        undoJob?.cancel()
        undoJob = null
        localUndoPreviousText = null
        serverUndoAvailable = false
        btnUndoAction.isEnabled = true
        btnUndoAction.text = "撤销"
        barDraftUndo.visibility = View.GONE
    }

    fun onComposerTextChanged(text: String) {
        if (!engine.isRunning()) {
            val trimmedLen = text.trim().let { it.codePointCount(0, it.length) }
            if (trimmedLen < VoiceWave2Logic.POLISH_POST_DICTATION_MIN_CHARS) {
                justDictatedChars = 0
                stopPolishGuidePulse()
            }
            if (VoiceWave2Logic.shouldClearDraftUndoOnTextChange(
                    isDictating = false,
                    currentText = text,
                    hasLocalUndo = localUndoPreviousText != null,
                    hasServerUndoOrVisible = serverUndoAvailable || barDraftUndo.visibility == View.VISIBLE
                )
            ) {
                dismissDraftUndoState()
            }
            updateVisibility()
        }
    }

    fun onDraftClearedOrSent() {
        polishPulseEndRunnable?.let { mainHandler.removeCallbacks(it) }
        polishPulseEndRunnable = null
        stopPolishGuidePulse()
        justDictatedChars = 0
        dismissDraftUndoState()
        if (!isPolishing) {
            barPolishPreview.visibility = View.GONE
        }
        updateVisibility()
    }

    fun onToolbarLayoutMayHaveChanged() {
        if (btnPolishDraft.visibility == View.VISIBLE) {
            scheduleReconcilePolishLabel()
        }
    }

    fun dismissDraftUndo() {
        dismissDraftUndoState()
    }

    fun onServerDraftUpdated(undoAvailable: Boolean) {
        serverUndoAvailable = undoAvailable
        if (undoAvailable) {
            localUndoPreviousText = null
            showUndoBar("已更新草稿")
        }
    }

    fun onSessionSwitched() {
        sessionEpoch++
        clearTimersAndHoldState()
        stopWaveLoop()
        stopPolishGuidePulse()
        engine.cancel()
        polishJob?.cancel()
        polishJob = null
        undoJob?.cancel()
        undoJob = null
        isPolishing = false
        justDictatedChars = 0
        localUndoPreviousText = null
        serverUndoAvailable = false
        lastLoggedPolishLayoutSig = null
        restoreComposerCardNormalChrome()
        btnUndoAction.isEnabled = true
        btnUndoAction.text = "撤销"
        barDictation.visibility = View.GONE
        barPolishPreview.visibility = View.GONE
        barDraftUndo.visibility = View.GONE
        onDictationActiveChanged(false)
        updateVisibility()
        refreshCapabilities(force = true)
    }

    fun onPauseOrStop(releaseWarmEngine: Boolean = false) {
        clearHoldPendingRunnable()
        holdRecordingActive = false
        dictationCancelArmed = false
        holdMovedBeyondSlop = false
        tvEmptyVoiceHoldZone.parent?.requestDisallowInterceptTouchEvent(false)
        btnVoiceDictate.parent?.requestDisallowInterceptTouchEvent(false)
        if (engine.isRunning()) {
            if (dictationCaptureReady || engine.isAudioCaptureReady()) {
                // Preserve partial on-device recognition and immediately release AudioRecord on background.
                engine.finish()
            } else {
                engine.cancel()
            }
        } else if (dictationStage != DictationUiStage.IDLE) {
            // TRANSCRIBING in flight: bump runGen via cancel() so late onFinal() cannot overwrite draft/UI after pause/call start.
            engine.cancel()
            stopWaveLoop()
            barDictation.visibility = View.GONE
            restoreComposerCardNormalChrome()
            onDictationActiveChanged(false)
            updateVisibility()
        }
        if (releaseWarmEngine) {
            ComposerDictationEngine.releaseCachedEngine()
        }
    }

    fun dispose() {
        clearTimersAndHoldState()
        stopWaveLoop()
        reconcileLabelPending = false
        unregisterReconcilePreDrawListener()
        hsvComposerTools.removeCallbacks(reconcileLabelRunnable)
        hsvComposerTools.removeOnLayoutChangeListener(toolbarLayoutChangeListener)
        (hsvComposerTools.parent as? View)?.removeOnLayoutChangeListener(toolbarLayoutChangeListener)
        stopPolishGuidePulse()
        statusFetchJob?.cancel()
        polishJob?.cancel()
        undoJob?.cancel()
        engine.release(releaseWarmEngine = true)
    }

    private fun clearHoldPendingRunnable() {
        holdPressRunnable?.let { mainHandler.removeCallbacks(it) }
        holdPressRunnable = null
    }

    private fun clearTimersAndHoldState() {
        polishPulseEndRunnable?.let { mainHandler.removeCallbacks(it) }
        polishPulseEndRunnable = null
        polishCooldownTickRunnable?.let { mainHandler.removeCallbacks(it) }
        polishCooldownTickRunnable = null
        polishLoadingEscalationRunnable?.let { mainHandler.removeCallbacks(it) }
        polishLoadingEscalationRunnable = null
        clearHoldPendingRunnable()
        holdRecordingActive = false
        dictationCaptureReady = false
        dictationCancelArmed = false
        dictationStage = DictationUiStage.IDLE
        holdMovedBeyondSlop = false
    }

    private fun startWaveLoop() {
        if (waveLoopRunning) return
        waveLoopRunning = true
        mainHandler.removeCallbacks(waveFrameRunnable)
        mainHandler.post(waveFrameRunnable)
    }

    private fun stopWaveLoop() {
        waveLoopRunning = false
        mainHandler.removeCallbacks(waveFrameRunnable)
        latestWaveLevelBits.set(java.lang.Float.floatToRawIntBits(0f))
        if (::dictWaveView.isInitialized) {
            dictWaveView.resetToIdle(muted = false)
        }
    }

    fun updateVisibility() {
        val voiceMode = currentOfflineVoiceMode()
        val curText = etMessage.text?.toString().orEmpty()
        val hasImages = hasPendingImagesProvider()
        val hasQuote = hasPendingQuoteProvider()
        val isBusy = isBusyImportingOrSendingProvider()
        val hasPayload = curText.trim().isNotEmpty() || hasImages
        val dictating = isDictating()

        // Bottom toolbar stays INVISIBLE (never GONE) while dictating so active touch target keeps receiving MOVE/UP.
        llComposerToolbar.visibility = if (dictating) View.INVISIBLE else View.VISIBLE
        tvDictationGestureHint.visibility = if (dictating) View.VISIBLE else View.GONE
        val talkBackStopActive = dictating && isTalkBackExplorationEnabled()
        tvDictationGestureHint.isClickable = talkBackStopActive
        tvDictationGestureHint.isFocusable = talkBackStopActive
        tvDictationGestureHint.contentDescription = if (talkBackStopActive) {
            "停止录音并完成转写"
        } else {
            null
        }

        // Touch-stream redline (v1.1 Section II.3 #4): NEVER mutate tvEmptyVoiceHoldZone / hsvComposerTools
        // LayoutParams or btnVoiceDictate visibility while dictating (would detach active MOVE/UP stream).
        if (!dictating) {
            val showHoldZone = VoiceWave2Logic.shouldShowBottomVoiceHoldZone(
                voiceMode = voiceMode,
                draftText = curText,
                hasImages = hasImages,
                hasQuote = hasQuote,
                isSending = isBusy,
                isImportingImages = false,
                isDictating = false
            )
            if (holdZoneLayoutActive != showHoldZone) {
                holdZoneLayoutActive = showHoldZone
                val hsvLp = hsvComposerTools.layoutParams as? LinearLayout.LayoutParams
                if (hsvLp != null) {
                    hsvLp.width = if (showHoldZone) ViewGroup.LayoutParams.WRAP_CONTENT else 0
                    hsvLp.weight = if (showHoldZone) 0f else 1f
                    hsvComposerTools.layoutParams = hsvLp
                }
                tvEmptyVoiceHoldZone.visibility = if (showHoldZone) View.VISIBLE else View.GONE
            }
            // Strictly complementary with `shouldShowBottomVoiceHoldZone` (`draftText.isEmpty()`):
            // even whitespace-only drafts keep the compact mic visible so voice entry never vanishes.
            val showCompactMic = VoiceWave2Logic.shouldShowCompactMicInToolbar(
                voiceMode,
                curText.isNotEmpty() || hasImages || hasQuote
            )
            btnVoiceDictate.visibility = if (showCompactMic) View.VISIBLE else View.GONE
        }
        btnVoiceDictate.contentDescription = when (voiceMode) {
            VoiceWave2Logic.OfflineComposerVoiceMode.OFFLINE_READY -> "按住进行离线语音追加"
            VoiceWave2Logic.OfflineComposerVoiceMode.NEEDS_MODEL_DOWNLOAD -> "下载离线语音模型"
            VoiceWave2Logic.OfflineComposerVoiceMode.UNAVAILABLE -> "离线语音不可用"
        }
        btnVoiceDictate.alpha = if (voiceMode == VoiceWave2Logic.OfflineComposerVoiceMode.NEEDS_MODEL_DOWNLOAD) 0.72f else 1f

        val showPolish = VoiceWave2Logic.shouldShowPolishPill(
            polishEnabled = serverPolishEnabled,
            text = curText,
            justFinishedDictationChars = justDictatedChars
        )
        val wantPolishVisible = (showPolish || isPolishing) && !dictating
        btnPolishDraft.visibility = if (wantPolishVisible) View.VISIBLE else View.GONE
        val tooLong = VoiceWave2Logic.isPolishInputTooLong(curText)
        val now = SystemClock.elapsedRealtime()
        val remCoolSec = if (now < polishCooldownUntilMs) {
            ((polishCooldownUntilMs - now + 999L) / 1000L).toInt().coerceAtLeast(1)
        } else 0
        val cooling = remCoolSec > 0
        btnPolishDraft.isEnabled = !isPolishing && !tooLong && !cooling && !dictating
        btnPolishDraft.alpha = if (btnPolishDraft.isEnabled) 1f else 0.55f
        btnPolishDraft.contentDescription = "AI 整理需求"
        btnPolishDraft.text = when {
            isPolishing -> "整理中…"
            tooLong -> "超 2000 字"
            cooling -> "冷却 ${remCoolSec}s"
            polishCompactLabel -> "整理"
            else -> "整理需求"
        }
        if (wantPolishVisible) {
            if (hsvComposerTools.width > 0 && !hsvComposerTools.isLayoutRequested) {
                reconcilePolishLabelNow()
            }
            scheduleReconcilePolishLabel()
        }
    }

    private fun unregisterReconcilePreDrawListener() {
        if (!reconcilePreDrawRegistered) return
        reconcilePreDrawRegistered = false
        val vto = hsvComposerTools.viewTreeObserver
        if (vto.isAlive) {
            vto.removeOnPreDrawListener(reconcilePreDrawListener)
        }
    }

    private fun scheduleReconcilePolishLabel() {
        if (activity.isFinishing || activity.isDestroyed) return
        val vto = hsvComposerTools.viewTreeObserver
        if (vto.isAlive && !reconcilePreDrawRegistered) {
            reconcilePreDrawRegistered = true
            vto.addOnPreDrawListener(reconcilePreDrawListener)
        }
        if (reconcileLabelPending) return
        reconcileLabelPending = true
        hsvComposerTools.post(reconcileLabelRunnable)
    }

    private fun reconcilePolishLabelNow() {
        if (activity.isFinishing || activity.isDestroyed) return
        if (btnPolishDraft.visibility != View.VISIBLE || isPolishing) return
        val curText = etMessage.text?.toString().orEmpty()
        if (VoiceWave2Logic.isPolishInputTooLong(curText)) return
        if (SystemClock.elapsedRealtime() < polishCooldownUntilMs) return
        val availableW = hsvComposerTools.width - hsvComposerTools.paddingStart - hsvComposerTools.paddingEnd
        if (availableW <= 0) return

        var siblingsW = llComposerTools.paddingStart + llComposerTools.paddingEnd
        for (i in 0 until llComposerTools.childCount) {
            val child = llComposerTools.getChildAt(i)
            if (child === btnPolishDraft || child.visibility == View.GONE) continue
            val lp = child.layoutParams as? ViewGroup.MarginLayoutParams
            val cw = if (child.width > 0) {
                child.width
            } else {
                child.measure(
                    View.MeasureSpec.makeMeasureSpec(0, View.MeasureSpec.UNSPECIFIED),
                    View.MeasureSpec.makeMeasureSpec(0, View.MeasureSpec.UNSPECIFIED)
                )
                child.measuredWidth
            }
            siblingsW += cw + (lp?.marginStart ?: 0) + (lp?.marginEnd ?: 0)
        }

        val iconW = btnPolishDraft.compoundDrawablesRelative[0]?.bounds?.width() ?: (13 * dp).toInt()
        val fullTextW = kotlin.math.ceil(btnPolishDraft.paint.measureText("整理需求").toDouble()).toInt()
        val fullPillW = btnPolishDraft.paddingStart + btnPolishDraft.paddingEnd +
            iconW + btnPolishDraft.compoundDrawablePadding + fullTextW
        val inlineMarginStart = (btnPolishDraft.layoutParams as? ViewGroup.MarginLayoutParams)?.marginStart ?: (4 * dp).toInt()
        val hysteresis = (12 * dp).toInt()

        val wantCompact = VoiceWave2Logic.shouldUseCompactPolishLabel(
            availableWidthPx = availableW,
            siblingToolsWidthPx = siblingsW,
            fullLabelWidthPx = fullPillW,
            polishMarginStartPx = inlineMarginStart,
            currentlyCompact = polishCompactLabel,
            hysteresisPx = hysteresis
        )
        if (wantCompact != polishCompactLabel) {
            polishCompactLabel = wantCompact
            btnPolishDraft.text = if (wantCompact) "整理" else "整理需求"
        }
        val mode = if (wantCompact) "compact" else "full"
        val layoutSig = "$mode:$availableW:$siblingsW:$fullPillW"
        if (layoutSig != lastLoggedPolishLayoutSig) {
            lastLoggedPolishLayoutSig = layoutSig
            DiagLogStore.log(
                "ComposerVoice",
                "polish_label=$mode hsvW=$availableW siblingsW=$siblingsW fullW=$fullPillW screenDp=${activity.resources.configuration.screenWidthDp} fontScale=${activity.resources.configuration.fontScale}"
            )
        }
        if (hsvComposerTools.scrollX != 0) {
            hsvComposerTools.scrollTo(0, 0)
        }
    }

    private fun createOpaqueRipple(
        fillColor: Int,
        strokeColor: Int = Color.TRANSPARENT,
        strokeWidthDp: Float = 0f,
        cornerRadiusDp: Float = 999f,
        rippleColor: Int
    ): RippleDrawable {
        val rPx = cornerRadiusDp * dp
        val content = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = rPx
            setColor(fillColor)
            if (strokeWidthDp > 0f && strokeColor != Color.TRANSPARENT) {
                setStroke((strokeWidthDp * dp).toInt().coerceAtLeast(1), strokeColor)
            }
        }
        val mask = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = rPx
            setColor(Color.WHITE)
        }
        return RippleDrawable(ColorStateList.valueOf(rippleColor), content, mask)
    }

    private fun applyPolishPillStyle(highlighted: Boolean, pulseAlpha: Float = 1f) {
        val night = ThemeHelper.isNightMode(activity)
        // WCAG AA tokens: Light #1D4ED8 on #EFF6FF (6.16:1); Dark #93C5FD on #172554 (8.15:1)
        val fg = Color.parseColor(if (night) "#93C5FD" else "#1D4ED8")
        val bg = Color.parseColor(
            if (highlighted) (if (night) "#1E3A8A" else "#DBEAFE")
            else (if (night) "#172554" else "#EFF6FF")
        )
        val baseBorder = Color.parseColor(
            if (highlighted) (if (night) "#60A5FA" else "#2563EB")
            else (if (night) "#1E3A8A" else "#BFDBFE")
        )
        val border = if (highlighted) {
            val alphaInt = (pulseAlpha.coerceIn(0.45f, 1f) * 255f).toInt()
            Color.argb(alphaInt, Color.red(baseBorder), Color.green(baseBorder), Color.blue(baseBorder))
        } else baseBorder
        val strokePx = ((if (highlighted) 2f else 1f) * dp).toInt().coerceAtLeast(1)

        val existingBg = polishPillBgDrawable
        if (existingBg != null && polishPillStyledNight == night) {
            existingBg.setColor(bg)
            existingBg.setStroke(strokePx, border)
            existingBg.invalidateSelf()
            return
        }

        val ripple = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
        val insetV = (4 * dp).toInt()
        val rPx = 999f * dp
        val content = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = rPx
            setColor(bg)
            setStroke(strokePx, border)
        }
        val mask = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = rPx
            setColor(Color.WHITE)
        }
        polishPillBgDrawable = content
        polishPillStyledNight = night
        btnPolishDraft.minHeight = (44 * dp).toInt()
        btnPolishDraft.background = InsetDrawable(RippleDrawable(ColorStateList.valueOf(ripple), content, mask), 0, insetV, 0, insetV)
        // Always restore padding AFTER setting InsetDrawable background!
        btnPolishDraft.setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
        btnPolishDraft.setTextColor(fg)
        UiFormatHelper.applyTintedChipStartIcon(btnPolishDraft, R.drawable.ic_voice_polish, fg, sizeDp = 13f, gapDp = 4f)
    }

    private fun styleToolbarControls() {
        applyPolishPillStyle(highlighted = false)
        btnVoiceDictate.imageTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.icon_secondary))
    }

    private fun stopPolishGuidePulse() {
        polishPulseAnimator?.cancel()
        polishPulseAnimator = null
        if (polishPulseActive) {
            polishPulseActive = false
            applyPolishPillStyle(highlighted = false)
        }
    }

    private fun performConfirmHaptic(view: View) {
        val code = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            HapticFeedbackConstants.CONFIRM
        } else {
            HapticFeedbackConstants.LONG_PRESS
        }
        view.performHapticFeedback(code)
    }

    private fun performRejectHaptic(view: View) {
        val code = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            HapticFeedbackConstants.REJECT
        } else {
            HapticFeedbackConstants.KEYBOARD_TAP
        }
        view.performHapticFeedback(code)
    }

    private fun pulseShortTapFeedback(target: View) {
        if (!ValueAnimator.areAnimatorsEnabled()) return
        target.animate().cancel()
        target.animate()
            .scaleX(0.94f)
            .scaleY(0.94f)
            .setDuration(70L)
            .withEndAction {
                if (!activity.isFinishing && !activity.isDestroyed) {
                    target.animate().scaleX(1f).scaleY(1f).setDuration(80L).start()
                }
            }
            .start()
    }

    private data class DictStagePillStyle(
        val fg: Int,
        val bg: Int,
        val label: String,
        val showDot: Boolean
    )

    private fun applyDictationStageUi(stage: DictationUiStage) {
        dictationStage = stage
        val night = ThemeHelper.isNightMode(activity)
        val baseInputFill = ContextCompat.getColor(activity, R.color.bg_input)

        val pill = when (stage) {
            DictationUiStage.PREPARING -> DictStagePillStyle(
                fg = Color.parseColor(if (night) "#CBD5E1" else "#475569"),
                bg = Color.parseColor(if (night) "#283347" else "#E2E8F0"),
                label = "启动中…",
                showDot = false
            )
            DictationUiStage.LISTENING -> DictStagePillStyle(
                fg = Color.parseColor(if (night) "#6EE7B7" else "#047857"),
                bg = Color.parseColor(if (night) "#0D2B22" else "#ECFDF5"),
                label = "离线识别",
                showDot = true
            )
            DictationUiStage.CANCEL_ARMED -> DictStagePillStyle(
                fg = Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"),
                bg = Color.parseColor(if (night) "#450A0A" else "#FEE2E2"),
                label = "松手取消",
                showDot = false
            )
            DictationUiStage.TRANSCRIBING -> DictStagePillStyle(
                fg = Color.parseColor(if (night) "#93C5FD" else "#1D4ED8"),
                bg = Color.parseColor(if (night) "#172554" else "#EFF6FF"),
                label = "转写中…",
                showDot = false
            )
            DictationUiStage.IDLE -> return
        }

        llDictStatusPill.background = GradientDrawable().apply {
            cornerRadius = 999f * dp
            setColor(pill.bg)
        }
        viewDictStatusDot.visibility = if (pill.showDot) View.VISIBLE else View.GONE
        if (pill.showDot) {
            viewDictStatusDot.background = GradientDrawable().apply {
                shape = GradientDrawable.OVAL
                setColor(pill.fg)
            }
        }
        tvDictStatusLabel.text = pill.label
        tvDictStatusLabel.setTextColor(pill.fg)

        // Update 9-bar waveform colors for the active stage
        val waveListen = Color.parseColor(if (night) "#60A5FA" else "#2563EB")
        val waveThink = when (stage) {
            DictationUiStage.TRANSCRIBING -> Color.parseColor(if (night) "#B360A5FA" else "#CC2563EB") // 70% dark / 80% light brand blue
            else -> Color.parseColor(if (night) "#B394A3B8" else "#D964748B") // 70% dark / 85% light soft slate blue
        }
        val waveMuted = Color.parseColor(if (night) "#99FCA5A5" else "#CCDC2626") // 60% dark / 80% light coral red
        dictWaveView.setModeColors(
            listening = waveListen,
            speaking = waveListen,
            thinking = waveThink,
            idle = waveThink,
            muted = waveMuted
        )

        // Card border & fill + etMessage & bottom thumb hint
        when (stage) {
            DictationUiStage.PREPARING -> {
                cardComposer.background = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = 18f * dp
                    setColor(baseInputFill)
                    setStroke((1f * dp).toInt().coerceAtLeast(1), Color.parseColor("#64748B"))
                }
                etMessage.maxLines = 3
                etMessage.minHeight = (34 * dp).toInt()
                etMessage.alpha = 1f
                if (etMessage.text.isNullOrEmpty()) {
                    etMessage.hint = "正在启动麦克风…"
                }
                tvDictationGestureHint.text = "保持按住，正在准备…"
                tvDictationGestureHint.setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                tvDictationGestureHint.setTypeface(null, Typeface.NORMAL)
            }
            DictationUiStage.LISTENING -> {
                cardComposer.background = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = 18f * dp
                    setColor(baseInputFill)
                    setStroke((1.5f * dp).toInt().coerceAtLeast(2), Color.parseColor(if (night) "#60A5FA" else "#2563EB"))
                }
                etMessage.maxLines = 3
                etMessage.minHeight = (34 * dp).toInt()
                etMessage.alpha = 1f
                if (etMessage.text.isNullOrEmpty()) {
                    etMessage.hint = "请直接说话…"
                }
                tvDictationGestureHint.text = "松手完成转写 · 上滑取消"
                tvDictationGestureHint.setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                tvDictationGestureHint.setTypeface(null, Typeface.NORMAL)
            }
            DictationUiStage.CANCEL_ARMED -> {
                cardComposer.background = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = 18f * dp
                    setColor(Color.parseColor(if (night) "#3B1519" else "#FEF2F2"))
                    setStroke((1.5f * dp).toInt().coerceAtLeast(2), Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"))
                }
                etMessage.alpha = 0.6f
                tvDictationGestureHint.text = "松开手指，取消本次语音"
                tvDictationGestureHint.setTextColor(Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"))
                tvDictationGestureHint.setTypeface(null, Typeface.BOLD)
            }
            DictationUiStage.TRANSCRIBING -> {
                cardComposer.background = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = 18f * dp
                    setColor(baseInputFill)
                    setStroke((1.5f * dp).toInt().coerceAtLeast(2), Color.parseColor(if (night) "#60A5FA" else "#2563EB"))
                }
                etMessage.alpha = 1f
                tvDictationGestureHint.text = "正在整理识别结果…"
                tvDictationGestureHint.setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                tvDictationGestureHint.setTypeface(null, Typeface.NORMAL)
            }
            DictationUiStage.IDLE -> Unit
        }
    }

    private fun restoreComposerCardNormalChrome() {
        dictationStage = DictationUiStage.IDLE
        dictationCaptureReady = false
        stopWaveLoop()
        cardComposer.setBackgroundResource(R.drawable.bg_composer_card)
        etMessage.maxLines = 5
        etMessage.minHeight = (44 * dp).toInt()
        etMessage.alpha = 1f
        tvDictationGestureHint.visibility = View.GONE
        llComposerToolbar.visibility = View.VISIBLE
        btnVoiceDictate.imageTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.icon_secondary))
    }

    private fun isTalkBackExplorationEnabled(): Boolean {
        val am = activity.getSystemService(Context.ACCESSIBILITY_SERVICE) as? AccessibilityManager ?: return false
        return am.isEnabled && am.isTouchExplorationEnabled
    }

    private fun handleHoldTouchEvent(v: View, event: MotionEvent, isBottomBlankZone: Boolean): Boolean {
        when (event.actionMasked) {
            MotionEvent.ACTION_DOWN -> {
                v.animate().cancel()
                v.scaleX = 1f
                v.scaleY = 1f
                clearHoldPendingRunnable()
                holdStartRawX = event.rawX
                holdStartRawY = event.rawY
                holdRecordingActive = false
                dictationCancelArmed = false
                holdMovedBeyondSlop = false
                if (!isDictating()) {
                    val r = Runnable {
                        holdPressRunnable = null
                        if (activity.isFinishing || activity.isDestroyed) return@Runnable
                        if (isBottomBlankZone) {
                            val eligible = VoiceWave2Logic.shouldShowBottomVoiceHoldZone(
                                voiceMode = currentOfflineVoiceMode(),
                                draftText = etMessage.text?.toString().orEmpty(),
                                hasImages = hasPendingImagesProvider(),
                                hasQuote = hasPendingQuoteProvider(),
                                isSending = isBusyImportingOrSendingProvider(),
                                isImportingImages = false,
                                isDictating = false
                            )
                            if (!eligible) return@Runnable
                        }
                        v.parent?.requestDisallowInterceptTouchEvent(true)
                        v.performHapticFeedback(HapticFeedbackConstants.CLOCK_TICK)
                        holdRecordingActive = true
                        ensureMicPermissionAndStartOfflineHold(anchorView = v)
                    }
                    holdPressRunnable = r
                    mainHandler.postDelayed(r, VoiceWave2Logic.BOTTOM_VOICE_HOLD_MS)
                }
                return true
            }
            MotionEvent.ACTION_MOVE -> {
                if (holdRecordingActive && isDictating()) {
                    val dyDp = (holdStartRawY - event.rawY) / dp
                    val wantCancel = VoiceWave2Logic.resolveHoldCancelArmed(dictationCancelArmed, dyDp)
                    if (wantCancel != dictationCancelArmed) {
                        dictationCancelArmed = wantCancel
                        if (wantCancel) {
                            performRejectHaptic(v)
                            applyDictationStageUi(DictationUiStage.CANCEL_ARMED)
                        } else {
                            v.performHapticFeedback(HapticFeedbackConstants.KEYBOARD_TAP)
                            applyDictationStageUi(
                                if (dictationCaptureReady) DictationUiStage.LISTENING else DictationUiStage.PREPARING
                            )
                        }
                    }
                } else if (holdPressRunnable != null) {
                    val slopPx = VoiceWave2Logic.BOTTOM_VOICE_HOLD_SLOP_DP * dp
                    val moveX = abs(event.rawX - holdStartRawX)
                    val moveY = abs(event.rawY - holdStartRawY)
                    if (moveX >= slopPx || moveY >= slopPx) {
                        holdMovedBeyondSlop = true
                        clearHoldPendingRunnable()
                    }
                }
                return true
            }
            MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                val wasRecording = holdRecordingActive
                val wasCancelArmed = dictationCancelArmed
                val wasCaptureReady = dictationCaptureReady || engine.isAudioCaptureReady()
                val wasMoved = holdMovedBeyondSlop
                val heldMs = (event.eventTime - event.downTime).coerceAtLeast(0L)
                clearHoldPendingRunnable()
                holdRecordingActive = false
                dictationCancelArmed = false
                holdMovedBeyondSlop = false
                if (wasRecording) {
                    v.parent?.requestDisallowInterceptTouchEvent(false)
                }

                val action = VoiceWave2Logic.resolveBottomHoldRelease(
                    holdRecordingActive = wasRecording,
                    captureReady = wasCaptureReady,
                    dictationCancelArmed = wasCancelArmed,
                    isActionCancel = event.actionMasked == MotionEvent.ACTION_CANCEL,
                    heldMs = heldMs,
                    movedBeyondSlop = wasMoved
                )
                when (action) {
                    VoiceWave2Logic.BottomHoldReleaseAction.FINISH_TRANSCRIBE -> {
                        if (engine.isRunning()) {
                            applyDictationStageUi(DictationUiStage.TRANSCRIBING)
                            engine.finish()
                        }
                    }
                    VoiceWave2Logic.BottomHoldReleaseAction.CANCEL_EXPLICIT -> {
                        if (engine.isRunning()) engine.cancel()
                    }
                    VoiceWave2Logic.BottomHoldReleaseAction.CANCEL_SHOW_PREPARE_HINT -> {
                        if (engine.isRunning()) engine.cancel()
                        Toast.makeText(activity, "正在准备麦克风，请稍久按住", Toast.LENGTH_SHORT).show()
                    }
                    VoiceWave2Logic.BottomHoldReleaseAction.CANCEL_SILENT_PREPARING -> {
                        if (engine.isRunning()) engine.cancel()
                    }
                    VoiceWave2Logic.BottomHoldReleaseAction.SHORT_TAP_PULSE -> {
                        if (isBottomBlankZone) {
                            pulseShortTapFeedback(v)
                        } else {
                            v.performClick()
                        }
                    }
                    VoiceWave2Logic.BottomHoldReleaseAction.NOOP -> Unit
                }
                return true
            }
            else -> return false
        }
    }

    @SuppressLint("ClickableViewAccessibility")
    private fun bindInteractions() {
        btnPolishDraft.setOnClickListener {
            val raw = etMessage.text?.toString()?.trim().orEmpty()
            if (raw.isEmpty()) return@setOnClickListener
            if (VoiceWave2Logic.isPolishInputTooLong(raw)) {
                Toast.makeText(activity, "内容超出 2000 字上限，请精简后再整理", Toast.LENGTH_SHORT).show()
                return@setOnClickListener
            }
            if (SystemClock.elapsedRealtime() < polishCooldownUntilMs) {
                val rem = ((polishCooldownUntilMs - SystemClock.elapsedRealtime() + 999L) / 1000L).coerceAtLeast(1L)
                Toast.makeText(activity, "操作过于频繁，请 ${rem} 秒后重试", Toast.LENGTH_SHORT).show()
                return@setOnClickListener
            }
            startPolishRequest(rawText = raw, style = "structured", currentDraft = "")
        }

        // TalkBack accessibility: when touch exploration is active, double-tapping the gesture hint stops dictation cleanly.
        tvDictationGestureHint.setOnClickListener {
            if (!isTalkBackExplorationEnabled() || !isDictating()) return@setOnClickListener
            if (engine.isRunning()) {
                if (dictationCaptureReady || engine.isAudioCaptureReady()) {
                    applyDictationStageUi(DictationUiStage.TRANSCRIBING)
                    engine.finish()
                } else {
                    engine.cancel()
                }
            }
        }

        // v1.1: `etMessage` is completely decoupled (zero touch hijacking -> 0ms tap to type & native paste).
        // Dedicated borderless bottom thumb blank zone handles 110ms hold-to-speak with 0px IME shift.
        tvEmptyVoiceHoldZone.setOnClickListener { v ->
            if (!isTalkBackExplorationEnabled()) return@setOnClickListener
            if (isDictating()) {
                if (engine.isRunning()) {
                    if (dictationCaptureReady || engine.isAudioCaptureReady()) {
                        applyDictationStageUi(DictationUiStage.TRANSCRIBING)
                        engine.finish()
                    } else {
                        engine.cancel()
                    }
                }
            } else {
                v.performHapticFeedback(HapticFeedbackConstants.CLOCK_TICK)
                ensureMicPermissionAndStartOfflineHold(anchorView = v)
            }
        }
        tvEmptyVoiceHoldZone.setOnTouchListener { v, event ->
            if (isTalkBackExplorationEnabled()) return@setOnTouchListener false
            handleHoldTouchEvent(v, event, isBottomBlankZone = true)
        }

        // Compact mic icon in toolbar (visible when text/images/quote exist for hold-to-append, or model download)
        btnVoiceDictate.setOnClickListener { v ->
            val mode = currentOfflineVoiceMode()
            if (mode == VoiceWave2Logic.OfflineComposerVoiceMode.NEEDS_MODEL_DOWNLOAD) {
                v.performHapticFeedback(HapticFeedbackConstants.KEYBOARD_TAP)
                onOpenVoiceModelDownload()
            } else if (mode == VoiceWave2Logic.OfflineComposerVoiceMode.OFFLINE_READY) {
                if (isTalkBackExplorationEnabled()) {
                    if (isDictating()) {
                        if (engine.isRunning()) {
                            if (dictationCaptureReady || engine.isAudioCaptureReady()) {
                                applyDictationStageUi(DictationUiStage.TRANSCRIBING)
                                engine.finish()
                            } else {
                                engine.cancel()
                            }
                        }
                    } else {
                        v.performHapticFeedback(HapticFeedbackConstants.CLOCK_TICK)
                        ensureMicPermissionAndStartOfflineHold(anchorView = v)
                    }
                } else {
                    Toast.makeText(activity, "按住麦克风说话，松手追加到输入框", Toast.LENGTH_SHORT).show()
                }
            }
        }

        btnVoiceDictate.setOnTouchListener { v, event ->
            val mode = currentOfflineVoiceMode()
            if (mode != VoiceWave2Logic.OfflineComposerVoiceMode.OFFLINE_READY || isTalkBackExplorationEnabled()) {
                return@setOnTouchListener false
            }
            handleHoldTouchEvent(v, event, isBottomBlankZone = false)
        }
    }

    private fun ensureMicPermissionAndStartOfflineHold(anchorView: View = tvEmptyVoiceHoldZone) {
        if (VoiceSessionService.isRunning()) {
            holdRecordingActive = false
            dictationCancelArmed = false
            tvEmptyVoiceHoldZone.parent?.requestDisallowInterceptTouchEvent(false)
            btnVoiceDictate.parent?.requestDisallowInterceptTouchEvent(false)
            Toast.makeText(activity, "语音通话进行中，请先挂断或直接说话", Toast.LENGTH_SHORT).show()
            return
        }
        val granted = ContextCompat.checkSelfPermission(activity, Manifest.permission.RECORD_AUDIO) ==
            PackageManager.PERMISSION_GRANTED
        if (!granted) {
            holdRecordingActive = false
            dictationCancelArmed = false
            tvEmptyVoiceHoldZone.parent?.requestDisallowInterceptTouchEvent(false)
            btnVoiceDictate.parent?.requestDisallowInterceptTouchEvent(false)
            pendingPermRetryFromHold = true
            requestMicPermission()
            return
        }
        startOfflineDictationNow(anchorView)
    }

    private fun startOfflineDictationNow(anchorView: View = tvEmptyVoiceHoldZone) {
        if (engine.isRunning()) return
        if (VoiceSessionService.isRunning()) {
            holdRecordingActive = false
            dictationCancelArmed = false
            tvEmptyVoiceHoldZone.parent?.requestDisallowInterceptTouchEvent(false)
            btnVoiceDictate.parent?.requestDisallowInterceptTouchEvent(false)
            Toast.makeText(activity, "语音通话进行中，请先挂断或直接说话", Toast.LENGTH_SHORT).show()
            return
        }
        // Mutual exclusion with polish preview and stale draft-undo banner
        barPolishPreview.visibility = View.GONE
        dismissDraftUndoState()
        val cur = etMessage.text?.toString().orEmpty()
        val selStart = etMessage.selectionStart.coerceIn(0, cur.length)
        val selEnd = etMessage.selectionEnd.coerceIn(selStart, cur.length)
        preDictationPrefix = cur.substring(0, selStart)
        preDictationSuffix = cur.substring(selEnd)
        dictationCaptureReady = false
        latestWaveLevelBits.set(java.lang.Float.floatToRawIntBits(0f))

        val reqEpoch = sessionEpoch
        val tag = hostTagProvider()
        val reqPid = focusWtPidProvider()
        val reqCid = conversationIdProvider()
        fun isStaleContext(): Boolean =
            activity.isFinishing || activity.isDestroyed ||
                sessionEpoch != reqEpoch ||
                hostTagProvider().epoch != tag.epoch ||
                focusWtPidProvider() != reqPid ||
                conversationIdProvider() != reqCid

        // Hard redline: strictly on-device SHERPA_LOCAL only, NEVER fallback to cloud STT!
        val started = engine.startOfflineOnly(
            hostId = tag.hostId,
            listener = object : ComposerDictationEngine.Listener {
                override fun onStarted(backend: VoiceWave2Logic.DictationBackend, maxSeconds: Int) {
                    if (isStaleContext()) return
                    showRecordingDictationStrip()
                    applyDictationStageUi(if (dictationCancelArmed) DictationUiStage.CANCEL_ARMED else DictationUiStage.PREPARING)
                    startWaveLoop()
                    btnVoiceDictate.imageTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.status_red))
                    onDictationActiveChanged(true)
                    updateVisibility()
                }

                override fun onAudioCaptureReady() {
                    if (isStaleContext()) return
                    dictationCaptureReady = true
                    if (!dictationCancelArmed && dictationStage == DictationUiStage.PREPARING) {
                        performConfirmHaptic(anchorView)
                        applyDictationStageUi(DictationUiStage.LISTENING)
                    }
                }

                override fun onPartial(text: String) {
                    if (isStaleContext()) return
                    applyDictationTextIntoComposer(text)
                }

                override fun onLevel(level01: Float) {
                    if (isStaleContext()) return
                    latestWaveLevelBits.set(java.lang.Float.floatToRawIntBits(level01.coerceIn(0f, 1f)))
                }

                override fun onElapsedSeconds(elapsedSec: Int, warnCountdownSec: Int) {
                    if (isStaleContext()) return
                    if (warnCountdownSec > 0) {
                        val night = ThemeHelper.isNightMode(activity)
                        tvDictCountdownWarn.text = "剩余 ${warnCountdownSec}s"
                        tvDictCountdownWarn.setTextColor(Color.parseColor(if (night) "#FCD34D" else "#92400E"))
                        tvDictCountdownWarn.background = GradientDrawable().apply {
                            cornerRadius = 999f * dp
                            setColor(Color.parseColor(if (night) "#2E2009" else "#FFFBEB"))
                        }
                        tvDictCountdownWarn.visibility = View.VISIBLE
                    } else if (tvDictCountdownWarn.visibility != View.GONE) {
                        tvDictCountdownWarn.visibility = View.GONE
                    }
                }

                override fun onTranscribing() {
                    if (isStaleContext()) return
                    applyDictationStageUi(DictationUiStage.TRANSCRIBING)
                }

                override fun onFinal(text: String, backend: VoiceWave2Logic.DictationBackend) {
                    if (activity.isFinishing || activity.isDestroyed) return
                    holdRecordingActive = false
                    dictationCancelArmed = false
                    barDictation.visibility = View.GONE
                    restoreComposerCardNormalChrome()
                    if (!isStaleContext() && text.isNotBlank()) {
                        applyDictationTextIntoComposer(text)
                        justDictatedChars = text.codePointCount(0, text.length)
                        schedulePolishGuidePulse()
                    }
                    onDictationActiveChanged(false)
                    updateVisibility()
                }

                override fun onError(message: String, canRetry: Boolean) {
                    if (activity.isFinishing || activity.isDestroyed) return
                    holdRecordingActive = false
                    dictationCancelArmed = false
                    barDictation.visibility = View.GONE
                    restoreComposerCardNormalChrome()
                    onDictationActiveChanged(false)
                    if (!isStaleContext()) {
                        Toast.makeText(activity, message, Toast.LENGTH_SHORT).show()
                    }
                    updateVisibility()
                }

                override fun onCancelled() {
                    if (activity.isFinishing || activity.isDestroyed) return
                    holdRecordingActive = false
                    dictationCancelArmed = false
                    barDictation.visibility = View.GONE
                    restoreComposerCardNormalChrome()
                    if (!isStaleContext()) {
                        onReplaceDraftText(preDictationPrefix + preDictationSuffix)
                    }
                    onDictationActiveChanged(false)
                    updateVisibility()
                }
            }
        )
        if (!started) {
            holdRecordingActive = false
            dictationCancelArmed = false
            restoreComposerCardNormalChrome()
            onDictationActiveChanged(false)
        }
    }

    private fun applyDictationTextIntoComposer(spoken: String) {
        val clean = spoken.trim()
        val combined = buildString {
            append(preDictationPrefix)
            if (preDictationPrefix.isNotEmpty() && !preDictationPrefix.last().isWhitespace() && clean.isNotEmpty()) {
                val lastCh = preDictationPrefix.last()
                val firstCh = clean.first()
                if (lastCh.isLetterOrDigit() && firstCh.isLetterOrDigit()) append(' ')
            }
            append(clean)
            append(preDictationSuffix)
        }
        onReplaceDraftText(combined)
        val cursor = (combined.length - preDictationSuffix.length).coerceIn(0, combined.length)
        runCatching { etMessage.setSelection(cursor) }
    }

    private fun schedulePolishGuidePulse() {
        polishPulseEndRunnable?.let { mainHandler.removeCallbacks(it) }
        stopPolishGuidePulse()
        if (!serverPolishEnabled || justDictatedChars < VoiceWave2Logic.POLISH_POST_DICTATION_MIN_CHARS) return
        polishPulseActive = true
        if (ValueAnimator.areAnimatorsEnabled()) {
            applyPolishPillStyle(highlighted = true, pulseAlpha = 1f)
            polishPulseAnimator = ValueAnimator.ofFloat(0.45f, 1f).apply {
                duration = 550L
                repeatMode = ValueAnimator.REVERSE
                repeatCount = ValueAnimator.INFINITE
                addUpdateListener { anim ->
                    if (!polishPulseActive || activity.isFinishing || activity.isDestroyed) return@addUpdateListener
                    applyPolishPillStyle(highlighted = true, pulseAlpha = anim.animatedValue as Float)
                }
                start()
            }
        } else {
            applyPolishPillStyle(highlighted = true, pulseAlpha = 1f)
        }
        val r = Runnable {
            polishPulseEndRunnable = null
            stopPolishGuidePulse()
            updateVisibility()
        }
        polishPulseEndRunnable = r
        mainHandler.postDelayed(r, 2_500L)
    }

    private fun showRecordingDictationStrip() {
        barDictation.background = null
        barDictation.visibility = View.VISIBLE
        llDictThreeSlotRow.visibility = View.VISIBLE
        llDictPermDeniedRow.visibility = View.GONE
        tvDictCountdownWarn.visibility = View.GONE
    }

    private fun showPermissionDeniedInlineBar() {
        val night = ThemeHelper.isNightMode(activity)
        barPolishPreview.visibility = View.GONE
        barDictation.background = GradientDrawable().apply {
            cornerRadius = 10f * dp
            setColor(Color.parseColor(if (night) "#3B1519" else "#FEF2F2"))
            setStroke((1 * dp).toInt().coerceAtLeast(1), Color.parseColor(if (night) "#7F1D1D" else "#FECACA"))
        }
        barDictation.visibility = View.VISIBLE
        llDictThreeSlotRow.visibility = View.GONE
        llDictPermDeniedRow.visibility = View.VISIBLE
        tvDictPermText.text = "需要麦克风权限才能使用离线语音转文字"
        tvDictPermText.setTextColor(Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"))
        btnDictPermAction.setOnClickListener {
            barDictation.visibility = View.GONE
            runCatching {
                activity.startActivity(
                    Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS).apply {
                        data = Uri.fromParts("package", activity.packageName, null)
                    }
                )
            }
        }
        btnDictPermClose.setOnClickListener { barDictation.visibility = View.GONE }
    }

    private fun schedulePolishCooldownTicker() {
        polishCooldownTickRunnable?.let { mainHandler.removeCallbacks(it) }
        val r = object : Runnable {
            override fun run() {
                if (activity.isFinishing || activity.isDestroyed) return
                updateVisibility()
                if (SystemClock.elapsedRealtime() < polishCooldownUntilMs) {
                    mainHandler.postDelayed(this, 1000L)
                } else {
                    polishCooldownTickRunnable = null
                }
            }
        }
        polishCooldownTickRunnable = r
        mainHandler.postDelayed(r, 1000L)
    }

    private fun cancelPolishLoadingEscalation() {
        polishLoadingEscalationRunnable?.let { mainHandler.removeCallbacks(it) }
        polishLoadingEscalationRunnable = null
    }

    private fun startPolishRequest(rawText: String, style: String, currentDraft: String) {
        if (isPolishing) return
        stopPolishGuidePulse()
        dismissDraftUndoState()
        cancelPolishLoadingEscalation()
        justDictatedChars = 0
        polishJob?.cancel()
        isPolishing = true
        currentPolishRaw = rawText
        currentPolishStyle = style
        barDictation.visibility = View.GONE
        updateVisibility()
        renderPolishLoading(style)

        val reqEpoch = sessionEpoch
        val tag = hostTagProvider()
        val pid = focusWtPidProvider()
        val cid = conversationIdProvider()

        polishJob = scope.launch {
            try {
                val res = AgyChatApp.instance.api.polishDraftText(
                    rawText = rawText,
                    wtPid = pid,
                    conversationId = cid,
                    style = style,
                    currentDraft = currentDraft,
                    hostTag = tag
                )
                if (activity.isFinishing || activity.isDestroyed || sessionEpoch != reqEpoch) return@launch
                if (hostTagProvider().epoch != tag.epoch ||
                    focusWtPidProvider() != pid ||
                    conversationIdProvider() != cid
                ) {
                    cancelPolishLoadingEscalation()
                    isPolishing = false
                    barPolishPreview.visibility = View.GONE
                    updateVisibility()
                    return@launch
                }
                cancelPolishLoadingEscalation()
                isPolishing = false
                when (res) {
                    is VoicePolishFetchResult.Ok -> {
                        if (res.polishedText.isBlank() || res.polishedText.trim() == rawText.trim()) {
                            barPolishPreview.visibility = View.GONE
                            Toast.makeText(activity, "当前表述已较清晰，无需调整", Toast.LENGTH_SHORT).show()
                        } else {
                            currentPolishText = res.polishedText
                            currentPolishStyle = res.style
                            currentPolishTerms = res.correctedTerms
                            showingOriginalInPreview = false
                            renderPolishReady()
                        }
                    }
                    is VoicePolishFetchResult.Err -> {
                        val pres = VoiceWave2Logic.mapPolishError(res.httpCode, res.code, res.retryAfterSec, res.message)
                        if (pres.shouldHidePolishEntry) {
                            serverPolishEnabled = false
                            barPolishPreview.visibility = View.GONE
                            Toast.makeText(activity, pres.message, Toast.LENGTH_SHORT).show()
                        } else if (pres.cooldownSec > 0) {
                            polishCooldownUntilMs = SystemClock.elapsedRealtime() + pres.cooldownSec * 1000L
                            schedulePolishCooldownTicker()
                            barPolishPreview.visibility = View.GONE
                            Toast.makeText(activity, pres.message, Toast.LENGTH_SHORT).show()
                        } else if (pres.retryable) {
                            renderPolishError(pres.message)
                        } else {
                            barPolishPreview.visibility = View.GONE
                            Toast.makeText(activity, pres.message, Toast.LENGTH_LONG).show()
                        }
                    }
                }
            } catch (e: CancellationException) {
                if (sessionEpoch == reqEpoch) {
                    cancelPolishLoadingEscalation()
                    isPolishing = false
                }
                throw e
            } catch (t: Throwable) {
                if (sessionEpoch == reqEpoch) {
                    cancelPolishLoadingEscalation()
                    isPolishing = false
                    if (t !is HostSwitchingException && !activity.isFinishing && !activity.isDestroyed &&
                        hostTagProvider().epoch == tag.epoch &&
                        focusWtPidProvider() == pid &&
                        conversationIdProvider() == cid
                    ) {
                        renderPolishError("需求整理服务暂时不可用，已保留原内容，请稍后重试")
                    }
                }
            } finally {
                if (sessionEpoch == reqEpoch && !activity.isFinishing && !activity.isDestroyed) {
                    updateVisibility()
                }
            }
        }
    }

    private fun renderPolishLoading(style: String) {
        barPolishPreview.visibility = View.VISIBLE
        syncPolishStylePills(style, enabled = false)
        btnStyleStructured.visibility = View.VISIBLE
        btnStyleConcise.visibility = View.VISIBLE
        btnToggleOriginal.visibility = View.GONE
        tvPolishTitle.text = "正在整理需求…"
        tvPolishTerms.visibility = View.GONE
        tvPolishOriginal.visibility = View.GONE
        tvPolishError.visibility = View.GONE
        tvPolishBody.visibility = View.VISIBLE
        tvPolishBody.text = VoiceWave2Logic.polishLoadingSubtitle(style, elapsedMs = 0L)

        // Honest 2-tier progression: after 3s switch to gentle reassurance without faking backend stages.
        cancelPolishLoadingEscalation()
        val reqEpoch = sessionEpoch
        val esc = Runnable {
            polishLoadingEscalationRunnable = null
            if (!isPolishing || sessionEpoch != reqEpoch || activity.isFinishing || activity.isDestroyed) return@Runnable
            tvPolishBody.text = VoiceWave2Logic.polishLoadingSubtitle(style, elapsedMs = 3_000L)
        }
        polishLoadingEscalationRunnable = esc
        mainHandler.postDelayed(esc, 3_000L)

        btnPolishCancel.visibility = View.VISIBLE
        btnPolishCancel.text = "取消"
        btnPolishCancel.contentDescription = "取消需求整理"
        btnPolishCancel.setOnClickListener {
            cancelPolishLoadingEscalation()
            polishJob?.cancel()
            isPolishing = false
            barPolishPreview.visibility = View.GONE
            updateVisibility()
        }
        btnPolishConfirm.visibility = View.GONE
        btnPolishRetry.visibility = View.GONE
    }

    private fun renderPolishReady() {
        barPolishPreview.visibility = View.VISIBLE
        syncPolishStylePills(currentPolishStyle, enabled = true)
        btnStyleStructured.visibility = View.VISIBLE
        btnStyleConcise.visibility = View.VISIBLE
        btnToggleOriginal.visibility = View.VISIBLE
        val compact = activity.resources.configuration.screenWidthDp < 360
        tvPolishTitle.text = if (compact) "已整理" else "需求已整理"
        if (currentPolishTerms.isNotEmpty()) {
            tvPolishTerms.text = "已校准术语：${currentPolishTerms.joinToString("、")}"
            tvPolishTerms.visibility = View.VISIBLE
        } else {
            tvPolishTerms.visibility = View.GONE
        }
        tvPolishOriginal.text = "整理前原文：$currentPolishRaw"
        tvPolishOriginal.visibility = if (showingOriginalInPreview) View.VISIBLE else View.GONE
        btnToggleOriginal.text = if (showingOriginalInPreview) "收起原文 ▴\uFE0E" else "查看原文 ▾\uFE0E"
        tvPolishError.visibility = View.GONE
        tvPolishBody.visibility = View.VISIBLE
        tvPolishBody.text = currentPolishText

        // Strictly converge to 2 buttons (取消 / 确定) — zero direct-send button!
        btnPolishCancel.visibility = View.VISIBLE
        btnPolishCancel.text = "取消"
        btnPolishCancel.contentDescription = "取消并保留原文"
        btnPolishCancel.setOnClickListener { barPolishPreview.visibility = View.GONE }

        btnPolishConfirm.visibility = View.VISIBLE
        btnPolishConfirm.text = "确定"
        btnPolishConfirm.contentDescription = "采用整理结果替换输入框"
        btnPolishConfirm.setOnClickListener {
            localUndoPreviousText = etMessage.text?.toString().orEmpty()
            onReplaceDraftText(currentPolishText)
            barPolishPreview.visibility = View.GONE
            showUndoBar("已替换为整理后的需求")
        }
        btnPolishRetry.visibility = View.GONE
    }

    private fun renderPolishError(errMsg: String) {
        barPolishPreview.visibility = View.VISIBLE
        btnStyleStructured.visibility = View.GONE
        btnStyleConcise.visibility = View.GONE
        btnToggleOriginal.visibility = View.GONE
        tvPolishTitle.text = "整理未完成"
        tvPolishTerms.visibility = View.GONE
        tvPolishOriginal.visibility = View.GONE
        tvPolishBody.visibility = View.GONE
        tvPolishError.visibility = View.VISIBLE
        tvPolishError.text = errMsg
        btnPolishCancel.visibility = View.VISIBLE
        btnPolishCancel.text = "关闭"
        btnPolishCancel.contentDescription = "关闭错误提示"
        btnPolishCancel.setOnClickListener { barPolishPreview.visibility = View.GONE }
        btnPolishConfirm.visibility = View.GONE
        btnPolishRetry.visibility = View.VISIBLE
        btnPolishRetry.setOnClickListener {
            startPolishRequest(currentPolishRaw, currentPolishStyle, "")
        }
    }

    private fun showUndoBar(label: String) {
        tvUndoHint.text = label
        btnUndoAction.text = "撤销"
        btnUndoAction.isEnabled = true
        barDraftUndo.visibility = View.VISIBLE
    }

    private fun executeUndoDraft() {
        val localPrev = localUndoPreviousText
        if (localPrev != null) {
            localUndoPreviousText = null
            onReplaceDraftText(localPrev)
            barDraftUndo.visibility = View.GONE
            Toast.makeText(activity, "已恢复整理前原文", Toast.LENGTH_SHORT).show()
            return
        }
        if (!serverUndoAvailable) {
            barDraftUndo.visibility = View.GONE
            return
        }
        val reqEpoch = sessionEpoch
        val tag = hostTagProvider()
        val pid = focusWtPidProvider()
        val cid = conversationIdProvider()
        undoJob?.cancel()
        btnUndoAction.isEnabled = false
        btnUndoAction.text = "撤销中…"
        undoJob = scope.launch {
            try {
                val res = AgyChatApp.instance.api.undoSessionDraft(pid, cid, tag)
                if (activity.isFinishing || activity.isDestroyed ||
                    sessionEpoch != reqEpoch ||
                    hostTagProvider().epoch != tag.epoch ||
                    focusWtPidProvider() != pid ||
                    conversationIdProvider() != cid
                ) {
                    return@launch
                }
                when (res) {
                    is DraftUndoFetchResult.Ok -> {
                        serverUndoAvailable = false
                        barDraftUndo.visibility = View.GONE
                        onReplaceDraftText(res.draftText)
                        Toast.makeText(activity, "已恢复整理前原文", Toast.LENGTH_SHORT).show()
                    }
                    is DraftUndoFetchResult.NoUndoSnapshot -> {
                        serverUndoAvailable = false
                        barDraftUndo.visibility = View.GONE
                    }
                    is DraftUndoFetchResult.Err -> {
                        Toast.makeText(activity, res.message, Toast.LENGTH_SHORT).show()
                    }
                }
            } catch (e: CancellationException) {
                throw e
            } finally {
                if (sessionEpoch == reqEpoch && !activity.isFinishing && !activity.isDestroyed) {
                    btnUndoAction.isEnabled = true
                    btnUndoAction.text = "撤销"
                }
            }
        }
    }

    private fun buildDictationBarUi() {
        barDictation.removeAllViews()
        barDictation.orientation = LinearLayout.VERTICAL
        barDictation.setPadding((2 * dp).toInt(), (4 * dp).toInt(), (2 * dp).toInt(), (2 * dp).toInt())

        // --- Row A: Equal-weight 3-slot single row (left status pill · centered 108x28dp 9-bar wave · right equal spacer/warn) ---
        llDictThreeSlotRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (36 * dp).toInt()
        }

        val leftSlot = FrameLayout(activity).apply {
            setPadding(0, 0, (6 * dp).toInt(), 0)
        }
        llDictStatusPill = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((8 * dp).toInt(), (3 * dp).toInt(), (8 * dp).toInt(), (3 * dp).toInt())
        }
        viewDictStatusDot = View(activity)
        tvDictStatusLabel = TextView(activity).apply {
            text = "启动中…"
            textSize = 11.5f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setTypeface(null, Typeface.BOLD)
        }
        llDictStatusPill.addView(
            viewDictStatusDot,
            LinearLayout.LayoutParams((6 * dp).toInt(), (6 * dp).toInt()).apply {
                marginEnd = (5 * dp).toInt()
            }
        )
        llDictStatusPill.addView(
            tvDictStatusLabel,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        leftSlot.addView(
            llDictStatusPill,
            FrameLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                gravity = Gravity.START or Gravity.CENTER_VERTICAL
            }
        )

        dictWaveView = VoiceLevelWaveView(activity).apply {
            configureBars(count = 9, widthRatio = 0.36f, minHeightDp = 4.5f)
            setPadding(0, (1 * dp).toInt(), 0, (1 * dp).toInt())
            contentDescription = "离线语音实时音波"
        }

        val rightSlot = FrameLayout(activity).apply {
            setPadding((6 * dp).toInt(), 0, 0, 0)
        }
        tvDictCountdownWarn = TextView(activity).apply {
            textSize = 11.5f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            fontFeatureSettings = "tnum"
            setTypeface(null, Typeface.BOLD)
            setPadding((8 * dp).toInt(), (3 * dp).toInt(), (8 * dp).toInt(), (3 * dp).toInt())
            visibility = View.GONE
        }
        rightSlot.addView(
            tvDictCountdownWarn,
            FrameLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                gravity = Gravity.END or Gravity.CENTER_VERTICAL
            }
        )

        llDictThreeSlotRow.addView(
            leftSlot,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        llDictThreeSlotRow.addView(
            dictWaveView,
            LinearLayout.LayoutParams((108 * dp).toInt(), (28 * dp).toInt()).apply {
                gravity = Gravity.CENTER_VERTICAL
            }
        )
        llDictThreeSlotRow.addView(
            rightSlot,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )

        // --- Row B: Inline microphone permission denied bar (mutually exclusive with 3-slot row) ---
        llDictPermDeniedRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (44 * dp).toInt()
            setPadding((8 * dp).toInt(), 0, (4 * dp).toInt(), 0)
            visibility = View.GONE
        }
        tvDictPermText = TextView(activity).apply {
            textSize = 12f
            maxLines = 2
            ellipsize = TextUtils.TruncateAt.END
        }
        val ripple = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
        val insetV = (4 * dp).toInt()
        btnDictPermClose = TextView(activity).apply {
            text = "关闭"
            textSize = 12f
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            background = InsetDrawable(createOpaqueRipple(Color.TRANSPARENT, cornerRadiusDp = 8f, rippleColor = ripple), 0, insetV, 0, insetV)
            setPadding((8 * dp).toInt(), (8 * dp).toInt(), (8 * dp).toInt(), (8 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        btnDictPermAction = TextView(activity).apply {
            text = "去开启"
            textSize = 12f
            setTypeface(null, Typeface.BOLD)
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            setTextColor(Color.WHITE)
            background = InsetDrawable(createOpaqueRipple(Color.parseColor("#2563EB"), cornerRadiusDp = 8f, rippleColor = ripple), 0, insetV, 0, insetV)
            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        llDictPermDeniedRow.addView(
            tvDictPermText,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (4 * dp).toInt() }
        )
        llDictPermDeniedRow.addView(btnDictPermClose)
        llDictPermDeniedRow.addView(
            btnDictPermAction,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginStart = (4 * dp).toInt() }
        )

        barDictation.addView(
            llDictThreeSlotRow,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        barDictation.addView(
            llDictPermDeniedRow,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
    }

    private fun syncPolishStylePills(activeStyle: String, enabled: Boolean = true) {
        val night = ThemeHelper.isNightMode(activity)
        val selBg = Color.parseColor("#2563EB")
        val unselBg = Color.parseColor(if (night) "#1E293B" else "#F1F5F9")
        val unselFg = Color.parseColor(if (night) "#CBD5E1" else "#334155")
        val ripple = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
        val insetV = (6 * dp).toInt()
        val isStruct = activeStyle != "concise"

        btnStyleStructured.isEnabled = enabled
        btnStyleStructured.alpha = if (enabled) 1f else 0.65f
        btnStyleStructured.minHeight = (44 * dp).toInt()
        btnStyleStructured.gravity = Gravity.CENTER
        btnStyleStructured.setTextColor(if (isStruct) Color.WHITE else unselFg)
        btnStyleStructured.background = InsetDrawable(
            createOpaqueRipple(if (isStruct) selBg else unselBg, cornerRadiusDp = 999f, rippleColor = ripple),
            0, insetV, 0, insetV
        )
        btnStyleStructured.setPadding((10 * dp).toInt(), (9 * dp).toInt(), (10 * dp).toInt(), (9 * dp).toInt())

        btnStyleConcise.isEnabled = enabled
        btnStyleConcise.alpha = if (enabled) 1f else 0.65f
        btnStyleConcise.minHeight = (44 * dp).toInt()
        btnStyleConcise.gravity = Gravity.CENTER
        btnStyleConcise.setTextColor(if (!isStruct) Color.WHITE else unselFg)
        btnStyleConcise.background = InsetDrawable(
            createOpaqueRipple(if (!isStruct) selBg else unselBg, cornerRadiusDp = 999f, rippleColor = ripple),
            0, insetV, 0, insetV
        )
        btnStyleConcise.setPadding((10 * dp).toInt(), (9 * dp).toInt(), (10 * dp).toInt(), (9 * dp).toInt())
    }

    private fun buildPolishPreviewBarUi() {
        val night = ThemeHelper.isNightMode(activity)
        val cardBg = Color.parseColor(if (night) "#171F33" else "#F5F7FF")
        val cardBorder = Color.parseColor(if (night) "#1E3A8A" else "#BFDBFE")
        val titleFg = Color.parseColor(if (night) "#93C5FD" else "#1D4ED8")
        val bodyFg = Color.parseColor(if (night) "#F0F4F8" else "#0F172A")
        val metaFg = Color.parseColor(if (night) "#94A3B8" else "#475569")
        // WCAG AA tokens: Light #334155/#F1F5F9 (9.45:1); Dark #CBD5E1/#1E293B (9.85:1)
        val secBtnBg = Color.parseColor(if (night) "#1E293B" else "#F1F5F9")
        val secBtnFg = Color.parseColor(if (night) "#CBD5E1" else "#334155")
        val ripple = ContextCompat.getColor(activity, R.color.fed_ripple_blue)

        barPolishPreview.removeAllViews()
        barPolishPreview.orientation = LinearLayout.VERTICAL
        val baseCard = GradientDrawable().apply {
            cornerRadius = 10f * dp
            setColor(cardBg)
            setStroke((1 * dp).toInt().coerceAtLeast(1), cardBorder)
        }
        val stripeW = (3 * dp).toInt().coerceAtLeast(3)
        val stripeInsetStart = (3 * dp).toInt().coerceAtLeast(2)
        val stripeInsetV = (9 * dp).toInt().coerceAtLeast(6)
        val accentStripe = GradientDrawable().apply {
            cornerRadius = 2f * dp
            setColor(Color.parseColor(if (night) "#60A5FA" else "#2563EB"))
        }
        barPolishPreview.background = LayerDrawable(arrayOf(baseCard, accentStripe)).apply {
            setLayerWidth(1, stripeW)
            setLayerGravity(1, Gravity.START or Gravity.FILL_VERTICAL)
            setLayerInsetRelative(1, stripeInsetStart, stripeInsetV, 0, stripeInsetV)
        }
        barPolishPreview.outlineProvider = android.view.ViewOutlineProvider.BACKGROUND
        barPolishPreview.clipToOutline = true
        barPolishPreview.setPaddingRelative((13 * dp).toInt(), (6 * dp).toInt(), (8 * dp).toInt(), (6 * dp).toInt())

        val topRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val leftHeaderRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val leftHeaderScroll = HorizontalScrollView(activity).apply {
            isHorizontalScrollBarEnabled = false
            overScrollMode = View.OVER_SCROLL_NEVER
            addView(leftHeaderRow)
        }
        tvPolishTitle = TextView(activity).apply {
            text = "需求已整理"
            textSize = 12.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(titleFg)
            UiFormatHelper.applyTintedChipStartIcon(this, R.drawable.ic_voice_polish, titleFg, sizeDp = 13f, gapDp = 4f)
        }
        btnStyleStructured = TextView(activity).apply {
            text = "结构化"
            textSize = 11f
            setTypeface(null, Typeface.BOLD)
            isClickable = true
            isFocusable = true
            setOnClickListener {
                if (!isPolishing && currentPolishStyle != "structured" && currentPolishRaw.isNotBlank()) {
                    startPolishRequest(currentPolishRaw, "structured", "")
                }
            }
        }
        btnStyleConcise = TextView(activity).apply {
            text = "精简"
            textSize = 11f
            setTypeface(null, Typeface.BOLD)
            isClickable = true
            isFocusable = true
            setOnClickListener {
                if (!isPolishing && currentPolishStyle != "concise" && currentPolishRaw.isNotBlank()) {
                    startPolishRequest(currentPolishRaw, "concise", "")
                }
            }
        }
        btnToggleOriginal = TextView(activity).apply {
            text = "查看原文 ▾\uFE0E"
            textSize = 11.5f
            setTextColor(metaFg)
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            val toggleInsetV = (6 * dp).toInt()
            background = InsetDrawable(
                createOpaqueRipple(Color.TRANSPARENT, cornerRadiusDp = 8f, rippleColor = ripple),
                0, toggleInsetV, 0, toggleInsetV
            )
            val compact = activity.resources.configuration.screenWidthDp < 380
            val togglePadH = ((if (compact) 4 else 8) * dp).toInt()
            setPadding(togglePadH, (9 * dp).toInt(), (4 * dp).toInt(), (9 * dp).toInt())
            isClickable = true
            isFocusable = true
            setOnClickListener {
                showingOriginalInPreview = !showingOriginalInPreview
                tvPolishOriginal.visibility = if (showingOriginalInPreview) View.VISIBLE else View.GONE
                text = if (showingOriginalInPreview) "收起原文 ▴\uFE0E" else "查看原文 ▾\uFE0E"
            }
        }
        btnPolishClose = TextView(activity).apply {
            text = "✕"
            textSize = 14f
            setTextColor(metaFg)
            gravity = Gravity.CENTER
            minWidth = (44 * dp).toInt()
            minHeight = (44 * dp).toInt()
            contentDescription = "关闭整理预览"
            background = createOpaqueRipple(Color.TRANSPARENT, cornerRadiusDp = 8f, rippleColor = ripple)
            isClickable = true
            isFocusable = true
            setOnClickListener {
                cancelPolishLoadingEscalation()
                polishJob?.cancel()
                isPolishing = false
                barPolishPreview.visibility = View.GONE
                updateVisibility()
            }
        }
        leftHeaderRow.addView(tvPolishTitle, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (6 * dp).toInt() })
        leftHeaderRow.addView(btnStyleStructured, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (4 * dp).toInt() })
        leftHeaderRow.addView(btnStyleConcise, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (4 * dp).toInt() })
        topRow.addView(leftHeaderScroll, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (4 * dp).toInt() })
        topRow.addView(btnToggleOriginal)
        topRow.addView(btnPolishClose)
        barPolishPreview.addView(topRow)

        tvPolishTerms = TextView(activity).apply {
            textSize = 11.5f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setTextColor(metaFg)
            visibility = View.GONE
            setPadding(0, (2 * dp).toInt(), 0, (4 * dp).toInt())
        }
        barPolishPreview.addView(tvPolishTerms)

        val bodyScroll = MaxHeightScrollView(activity, (104 * dp).toInt()).apply {
            isVerticalScrollBarEnabled = true
        }
        val bodyCol = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        tvPolishOriginal = TextView(activity).apply {
            textSize = 12f
            setTypeface(null, Typeface.ITALIC)
            setTextColor(metaFg)
            visibility = View.GONE
            setPadding(0, 0, 0, (6 * dp).toInt())
        }
        tvPolishBody = TextView(activity).apply {
            textSize = 13f
            setLineSpacing(0f, 1.38f)
            setTextColor(bodyFg)
            setTextIsSelectable(true)
        }
        tvPolishError = TextView(activity).apply {
            textSize = 12.5f
            setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
            visibility = View.GONE
        }
        bodyCol.addView(tvPolishOriginal)
        bodyCol.addView(tvPolishBody)
        bodyCol.addView(tvPolishError)
        bodyScroll.addView(bodyCol)
        barPolishPreview.addView(
            bodyScroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (2 * dp).toInt()
                bottomMargin = (6 * dp).toInt()
            }
        )

        val actionRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.END or Gravity.CENTER_VERTICAL
        }
        val insetV = (4 * dp).toInt()
        fun makeActionBtn(label: String, fill: Int, fg: Int): TextView = TextView(activity).apply {
            text = label
            textSize = 12.5f
            setTypeface(null, Typeface.BOLD)
            gravity = Gravity.CENTER
            minWidth = (72 * dp).toInt()
            minHeight = (44 * dp).toInt()
            setTextColor(fg)
            background = InsetDrawable(createOpaqueRipple(fill, cornerRadiusDp = 9f, rippleColor = ripple), 0, insetV, 0, insetV)
            setPadding((16 * dp).toInt(), (8 * dp).toInt(), (16 * dp).toInt(), (8 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        btnPolishCancel = makeActionBtn("取消", secBtnBg, secBtnFg)
        btnPolishConfirm = makeActionBtn("确定", Color.parseColor("#2563EB"), Color.WHITE)
        btnPolishRetry = makeActionBtn("重试", Color.parseColor("#2563EB"), Color.WHITE).apply { visibility = View.GONE }

        actionRow.addView(btnPolishCancel, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (8 * dp).toInt() })
        actionRow.addView(btnPolishConfirm, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        actionRow.addView(btnPolishRetry, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        barPolishPreview.addView(actionRow)
        syncPolishStylePills("structured", enabled = true)
    }

    private fun buildDraftUndoBarUi() {
        val night = ThemeHelper.isNightMode(activity)
        val fill = Color.parseColor(if (night) "#1E293B" else "#EEF2F7")
        val fg = ContextCompat.getColor(activity, R.color.text_secondary)
        val accent = ContextCompat.getColor(activity, R.color.accent_blue_text)
        val ripple = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
        barDraftUndo.removeAllViews()
        barDraftUndo.orientation = LinearLayout.HORIZONTAL
        barDraftUndo.gravity = Gravity.CENTER_VERTICAL
        barDraftUndo.minimumHeight = (40 * dp).toInt()
        barDraftUndo.background = GradientDrawable().apply {
            cornerRadius = 8f * dp
            setColor(fill)
        }
        barDraftUndo.setPadding((10 * dp).toInt(), (2 * dp).toInt(), (4 * dp).toInt(), (2 * dp).toInt())

        tvUndoHint = TextView(activity).apply {
            text = "已替换为整理后的需求"
            textSize = 12f
            setTextColor(fg)
        }
        btnUndoAction = TextView(activity).apply {
            text = "撤销"
            textSize = 12f
            setTypeface(null, Typeface.BOLD)
            setTextColor(accent)
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            background = createOpaqueRipple(Color.TRANSPARENT, cornerRadiusDp = 8f, rippleColor = ripple)
            setPadding((12 * dp).toInt(), 0, (12 * dp).toInt(), 0)
            isClickable = true
            isFocusable = true
            setOnClickListener { executeUndoDraft() }
        }
        btnUndoDismiss = TextView(activity).apply {
            text = "✕"
            textSize = 13f
            setTextColor(fg)
            gravity = Gravity.CENTER
            minWidth = (44 * dp).toInt()
            minHeight = (44 * dp).toInt()
            contentDescription = "关闭撤销提示"
            background = createOpaqueRipple(Color.TRANSPARENT, cornerRadiusDp = 8f, rippleColor = ripple)
            isClickable = true
            isFocusable = true
            setOnClickListener {
                dismissDraftUndoState()
            }
        }
        barDraftUndo.addView(tvUndoHint, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        barDraftUndo.addView(btnUndoAction)
        barDraftUndo.addView(btnUndoDismiss)
    }
}
