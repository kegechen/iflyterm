package io.qzz.ifly.agychat.voice

import android.Manifest
import android.animation.ValueAnimator
import android.annotation.SuppressLint
import android.app.Activity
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
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.HorizontalScrollView
import android.widget.ImageButton
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsCompat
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
import kotlin.math.abs

/**
 * Encapsulates redesigned Chat Composer voice & requirement-polish workflow:
 * 1) Strict on-device offline hold-to-speak (`SHERPA_LOCAL` only, zero silent cloud fallback):
 *    - Empty composer: hold >=220ms anywhere on `etMessage` -> in-place recording with blue border,
 *      `离线识别` badge + wave bars, borderless bottom hint `松手完成转写 · 手指上滑取消`, swipe up >=48dp to cancel.
 *    - Non-empty composer: `etMessage` long-press 100% returned to system selection/paste; compact mic icon
 *      supports one-press hold-to-append.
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

    // One-press hold-to-speak state (shared between empty EditText hold & compact mic hold)
    private var preDictationPrefix: String = ""
    private var preDictationSuffix: String = ""
    private var dictationCancelArmed: Boolean = false
    private var holdRecordingActive: Boolean = false
    private var holdStartRawX: Float = 0f
    private var holdStartRawY: Float = 0f
    private var holdMovedBeyondSlop: Boolean = false
    private var emptyHoldIntercepted: Boolean = false
    private var holdPressRunnable: Runnable? = null
    private var emptyHoldDownEligible: Boolean = false
    private var pendingPermRetryFromHold: Boolean = false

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

    // Dictation status bar dynamic views (compact top strip inside composer card)
    private lateinit var tvDictStatusDot: View
    private lateinit var tvDictTimer: TextView
    private lateinit var dictWaveBars: List<View>
    private lateinit var tvDictSourceBadge: TextView
    private lateinit var tvDictHoldNote: TextView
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

    fun isDictating(): Boolean = engine.isRunning()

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
            Toast.makeText(activity, "已获得麦克风权限，长按输入框或麦克风即可离线语音转文字", Toast.LENGTH_SHORT).show()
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

    fun onPauseOrStop() {
        clearHoldPendingRunnable()
        holdRecordingActive = false
        dictationCancelArmed = false
        emptyHoldIntercepted = false
        holdMovedBeyondSlop = false
        etMessage.parent?.requestDisallowInterceptTouchEvent(false)
        btnVoiceDictate.parent?.requestDisallowInterceptTouchEvent(false)
        if (!engine.isRunning()) return
        // Preserve partial on-device recognition and immediately release AudioRecord on background.
        engine.finish()
    }

    fun dispose() {
        clearTimersAndHoldState()
        reconcileLabelPending = false
        unregisterReconcilePreDrawListener()
        hsvComposerTools.removeCallbacks(reconcileLabelRunnable)
        hsvComposerTools.removeOnLayoutChangeListener(toolbarLayoutChangeListener)
        (hsvComposerTools.parent as? View)?.removeOnLayoutChangeListener(toolbarLayoutChangeListener)
        stopPolishGuidePulse()
        statusFetchJob?.cancel()
        polishJob?.cancel()
        undoJob?.cancel()
        engine.release()
    }

    private fun clearHoldPendingRunnable() {
        holdPressRunnable?.let { mainHandler.removeCallbacks(it) }
        holdPressRunnable = null
        emptyHoldDownEligible = false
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
        dictationCancelArmed = false
        emptyHoldIntercepted = false
        holdMovedBeyondSlop = false
    }

    fun updateVisibility() {
        val voiceMode = currentOfflineVoiceMode()
        val curText = etMessage.text?.toString().orEmpty()
        val hasPayload = curText.trim().isNotEmpty() || hasPendingImagesProvider()
        val dictating = engine.isRunning()

        // Bottom toolbar stays INVISIBLE (never GONE) while dictating so active touch target keeps receiving MOVE/UP.
        llComposerToolbar.visibility = if (dictating) View.INVISIBLE else View.VISIBLE
        tvDictationGestureHint.visibility = if (dictating) View.VISIBLE else View.GONE

        // Compact mic in toolbar: hidden on empty OFFLINE_READY (empty EditText IS the hold target);
        // shown when text/images/quote exist (hold-to-append/reply) or when model download is needed (tap to download).
        // Never flip btnVoiceDictate to GONE while dictating (would detach active touch target on hold-to-append).
        val showCompactMic = VoiceWave2Logic.shouldShowCompactMicInToolbar(
            voiceMode,
            hasPayload || hasPendingQuoteProvider()
        )
        if (!dictating) {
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

    private fun isImeVisible(view: View): Boolean {
        return ViewCompat.getRootWindowInsets(view)?.isVisible(WindowInsetsCompat.Type.ime()) == true
    }

    private fun focusAndShowIme() {
        if (activity.isFinishing || activity.isDestroyed) return
        etMessage.requestFocus()
        val imm = activity.getSystemService(Activity.INPUT_METHOD_SERVICE) as? InputMethodManager ?: return
        if (!imm.showSoftInput(etMessage, InputMethodManager.SHOW_IMPLICIT)) {
            etMessage.post {
                if (!activity.isFinishing && !activity.isDestroyed && etMessage.hasFocus()) {
                    imm.showSoftInput(etMessage, InputMethodManager.SHOW_IMPLICIT)
                }
            }
        }
    }

    private fun applyComposerCardRecordingChrome(cancelArmed: Boolean) {
        val night = ThemeHelper.isNightMode(activity)
        val cardFill = if (cancelArmed) {
            Color.parseColor(if (night) "#3B1519" else "#FEF2F2")
        } else {
            ContextCompat.getColor(activity, R.color.bg_input)
        }
        val cardStroke = if (cancelArmed) {
            Color.parseColor(if (night) "#FCA5A5" else "#B91C1C")
        } else {
            Color.parseColor("#2563EB")
        }
        cardComposer.background = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 18f * dp
            setColor(cardFill)
            setStroke((1.5f * dp).toInt().coerceAtLeast(2), cardStroke)
        }
        if (cancelArmed) {
            tvDictationGestureHint.text = "松开手指，取消本次离线语音"
            tvDictationGestureHint.setTextColor(Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"))
            tvDictHoldNote.text = "松手即取消"
            tvDictHoldNote.setTextColor(Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"))
        } else {
            tvDictationGestureHint.text = "松手完成转写 · 手指上滑取消"
            tvDictationGestureHint.setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            tvDictHoldNote.text = "手指保持按住…"
            tvDictHoldNote.setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
        }
    }

    private fun restoreComposerCardNormalChrome() {
        cardComposer.setBackgroundResource(R.drawable.bg_composer_card)
        tvDictationGestureHint.visibility = View.GONE
        llComposerToolbar.visibility = View.VISIBLE
        btnVoiceDictate.imageTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.icon_secondary))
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

        // Empty-composer one-press hold-to-speak (>=220ms) with zero-shift IME invariance:
        // - Never calls hideIme() during hold recording (IME open stays open; IME closed stays closed).
        // - When unfocused or IME hidden, intercepts ACTION_DOWN so keyboard does not pop prematurely;
        //   quick tap (<220ms & <18dp) focuses EditText + pops IME on ACTION_UP.
        // - Non-empty composer returns false to preserve system text selection/paste.
        etMessage.setOnTouchListener { v, event ->
            val voiceMode = currentOfflineVoiceMode()
            val curText = etMessage.text?.toString().orEmpty()
            when (event.actionMasked) {
                MotionEvent.ACTION_DOWN -> {
                    clearHoldPendingRunnable()
                    holdRecordingActive = false
                    dictationCancelArmed = false
                    holdMovedBeyondSlop = false
                    emptyHoldIntercepted = false
                    val eligible = VoiceWave2Logic.shouldAllowEmptyComposerLongPressVoice(
                        voiceMode = voiceMode,
                        draftText = curText,
                        hasImages = hasPendingImagesProvider(),
                        hasQuote = hasPendingQuoteProvider(),
                        isSending = isBusyImportingOrSendingProvider(),
                        isImportingImages = false,
                        isDictating = engine.isRunning()
                    )
                    emptyHoldDownEligible = eligible
                    if (eligible) {
                        holdStartRawX = event.rawX
                        holdStartRawY = event.rawY
                        emptyHoldIntercepted = VoiceWave2Logic.shouldInterceptEmptyComposerDown(
                            eligible = true,
                            hasFocus = etMessage.hasFocus(),
                            isImeVisible = isImeVisible(v)
                        )
                        val r = Runnable {
                            holdPressRunnable = null
                            if (!emptyHoldDownEligible || activity.isFinishing || activity.isDestroyed) return@Runnable
                            if (etMessage.text?.toString().orEmpty().isNotEmpty() ||
                                hasPendingImagesProvider() ||
                                hasPendingQuoteProvider()
                            ) return@Runnable
                            // Cancel EditText's native CheckForLongPress so Android never pops Paste/Selection menu at ~400ms!
                            v.cancelLongPress()
                            v.isPressed = false
                            v.parent?.requestDisallowInterceptTouchEvent(true)
                            v.performHapticFeedback(HapticFeedbackConstants.LONG_PRESS)
                            holdRecordingActive = true
                            ensureMicPermissionAndStartOfflineHold()
                        }
                        holdPressRunnable = r
                        mainHandler.postDelayed(r, VoiceWave2Logic.EMPTY_COMPOSER_HOLD_MS)
                    }
                    emptyHoldIntercepted
                }
                MotionEvent.ACTION_MOVE -> {
                    if (holdRecordingActive && engine.isRunning()) {
                        val dy = holdStartRawY - event.rawY
                        val wantCancel = dy >= (48 * dp)
                        if (wantCancel != dictationCancelArmed) {
                            dictationCancelArmed = wantCancel
                            v.performHapticFeedback(HapticFeedbackConstants.KEYBOARD_TAP)
                            applyComposerCardRecordingChrome(cancelArmed = wantCancel)
                        }
                        true
                    } else if (emptyHoldDownEligible && holdPressRunnable != null) {
                        val slopPx = VoiceWave2Logic.EMPTY_COMPOSER_SLOP_DP * dp
                        val moveX = abs(event.rawX - holdStartRawX)
                        val moveY = abs(event.rawY - holdStartRawY)
                        if (moveX >= slopPx || moveY >= slopPx) {
                            holdMovedBeyondSlop = true
                            clearHoldPendingRunnable()
                        }
                        emptyHoldIntercepted
                    } else {
                        emptyHoldIntercepted
                    }
                }
                MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                    val wasIntercepted = emptyHoldIntercepted
                    val wasRecording = holdRecordingActive
                    val wasCancelArmed = dictationCancelArmed
                    val wasMoved = holdMovedBeyondSlop
                    val heldMs = (event.eventTime - event.downTime).coerceAtLeast(0L)
                    clearHoldPendingRunnable()
                    holdRecordingActive = false
                    dictationCancelArmed = false
                    emptyHoldIntercepted = false
                    holdMovedBeyondSlop = false

                    val outcome = VoiceWave2Logic.resolveEmptyComposerTouchUp(
                        holdRecordingActive = wasRecording,
                        dictationCancelArmed = wasCancelArmed,
                        isActionCancel = event.actionMasked == MotionEvent.ACTION_CANCEL,
                        interceptedDown = wasIntercepted,
                        heldMs = heldMs,
                        movedBeyondSlop = wasMoved
                    )
                    when (outcome) {
                        VoiceWave2Logic.EmptyComposerTouchUpOutcome.FINISH_DICTATION -> {
                            v.parent?.requestDisallowInterceptTouchEvent(false)
                            v.cancelLongPress()
                            v.isPressed = false
                            if (engine.isRunning()) engine.finish()
                            true
                        }
                        VoiceWave2Logic.EmptyComposerTouchUpOutcome.CANCEL_DICTATION -> {
                            v.parent?.requestDisallowInterceptTouchEvent(false)
                            v.cancelLongPress()
                            v.isPressed = false
                            if (engine.isRunning()) engine.cancel()
                            true
                        }
                        VoiceWave2Logic.EmptyComposerTouchUpOutcome.TAP_TO_TYPE -> {
                            focusAndShowIme()
                            true
                        }
                        VoiceWave2Logic.EmptyComposerTouchUpOutcome.NOOP -> wasIntercepted
                    }
                }
                else -> emptyHoldIntercepted
            }
        }

        // Compact mic icon in toolbar (visible when text exists for hold-to-append, or when model needs download)
        btnVoiceDictate.setOnClickListener { v ->
            val mode = currentOfflineVoiceMode()
            if (mode == VoiceWave2Logic.OfflineComposerVoiceMode.NEEDS_MODEL_DOWNLOAD) {
                v.performHapticFeedback(HapticFeedbackConstants.KEYBOARD_TAP)
                onOpenVoiceModelDownload()
            } else if (mode == VoiceWave2Logic.OfflineComposerVoiceMode.OFFLINE_READY) {
                Toast.makeText(activity, "按住麦克风说话，松手追加到输入框", Toast.LENGTH_SHORT).show()
            }
        }

        btnVoiceDictate.setOnTouchListener { v, event ->
            val mode = currentOfflineVoiceMode()
            if (mode != VoiceWave2Logic.OfflineComposerVoiceMode.OFFLINE_READY) {
                // Delegate clicks cleanly to OnClickListener (e.g. NEEDS_MODEL_DOWNLOAD opens download settings).
                return@setOnTouchListener false
            }
            when (event.actionMasked) {
                MotionEvent.ACTION_DOWN -> {
                    clearHoldPendingRunnable()
                    holdStartRawX = event.rawX
                    holdStartRawY = event.rawY
                    holdRecordingActive = false
                    dictationCancelArmed = false
                    if (!engine.isRunning()) {
                        val r = Runnable {
                            holdPressRunnable = null
                            if (activity.isFinishing || activity.isDestroyed) return@Runnable
                            v.parent?.requestDisallowInterceptTouchEvent(true)
                            v.performHapticFeedback(HapticFeedbackConstants.LONG_PRESS)
                            holdRecordingActive = true
                            ensureMicPermissionAndStartOfflineHold()
                        }
                        holdPressRunnable = r
                        mainHandler.postDelayed(r, 150L)
                    }
                    true
                }
                MotionEvent.ACTION_MOVE -> {
                    if (holdRecordingActive && engine.isRunning()) {
                        val dy = holdStartRawY - event.rawY
                        val wantCancel = dy >= (48 * dp)
                        if (wantCancel != dictationCancelArmed) {
                            dictationCancelArmed = wantCancel
                            v.performHapticFeedback(HapticFeedbackConstants.KEYBOARD_TAP)
                            applyComposerCardRecordingChrome(cancelArmed = wantCancel)
                        }
                    } else if (holdPressRunnable != null) {
                        val moveX = abs(event.rawX - holdStartRawX)
                        val moveY = abs(event.rawY - holdStartRawY)
                        if (moveX > 18 * dp || moveY > 18 * dp) {
                            clearHoldPendingRunnable()
                        }
                    }
                    true
                }
                MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                    clearHoldPendingRunnable()
                    if (holdRecordingActive) {
                        v.parent?.requestDisallowInterceptTouchEvent(false)
                        val wasCancel = dictationCancelArmed || event.actionMasked == MotionEvent.ACTION_CANCEL
                        holdRecordingActive = false
                        dictationCancelArmed = false
                        if (engine.isRunning()) {
                            if (wasCancel) engine.cancel() else engine.finish()
                        }
                    } else if (event.actionMasked == MotionEvent.ACTION_UP && abs(event.rawY - holdStartRawY) < 24 * dp) {
                        v.performClick()
                    }
                    true
                }
                else -> false
            }
        }
    }

    private fun ensureMicPermissionAndStartOfflineHold() {
        if (VoiceSessionService.isRunning()) {
            holdRecordingActive = false
            dictationCancelArmed = false
            etMessage.parent?.requestDisallowInterceptTouchEvent(false)
            btnVoiceDictate.parent?.requestDisallowInterceptTouchEvent(false)
            Toast.makeText(activity, "语音通话进行中，请先挂断或直接说话", Toast.LENGTH_SHORT).show()
            return
        }
        val granted = ContextCompat.checkSelfPermission(activity, Manifest.permission.RECORD_AUDIO) ==
            PackageManager.PERMISSION_GRANTED
        if (!granted) {
            holdRecordingActive = false
            dictationCancelArmed = false
            etMessage.parent?.requestDisallowInterceptTouchEvent(false)
            btnVoiceDictate.parent?.requestDisallowInterceptTouchEvent(false)
            pendingPermRetryFromHold = true
            requestMicPermission()
            return
        }
        startOfflineDictationNow()
    }

    private fun startOfflineDictationNow() {
        if (engine.isRunning()) return
        if (VoiceSessionService.isRunning()) {
            holdRecordingActive = false
            dictationCancelArmed = false
            etMessage.parent?.requestDisallowInterceptTouchEvent(false)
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
                    applyComposerCardRecordingChrome(cancelArmed = false)
                    tvDictTimer.text = "00:00"
                    tvDictSourceBadge.text = "离线识别"
                    btnVoiceDictate.imageTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.status_red))
                    onDictationActiveChanged(true)
                    updateVisibility()
                }

                override fun onPartial(text: String) {
                    if (isStaleContext()) return
                    applyDictationTextIntoComposer(text)
                }

                override fun onLevel(level01: Float) {
                    if (isStaleContext()) return
                    val norm = level01.coerceIn(0f, 1f)
                    val scale = 0.85f + (norm * 0.45f)
                    tvDictStatusDot.scaleX = scale
                    tvDictStatusDot.scaleY = scale
                    if (dictWaveBars.size >= 3) {
                        val h0 = (5f + norm * 9f).coerceIn(4f, 15f)
                        val h1 = (7f + norm * 12f).coerceIn(5f, 17f)
                        val h2 = (4f + norm * 8f).coerceIn(4f, 14f)
                        val heights = floatArrayOf(h0, h1, h2)
                        for (i in 0 until 3) {
                            val lp = dictWaveBars[i].layoutParams
                            val nextH = (heights[i] * dp).toInt().coerceAtLeast(4)
                            if (lp.height != nextH) {
                                lp.height = nextH
                                dictWaveBars[i].layoutParams = lp
                            }
                        }
                    }
                }

                override fun onElapsedSeconds(elapsedSec: Int, warnCountdownSec: Int) {
                    if (isStaleContext()) return
                    val night = ThemeHelper.isNightMode(activity)
                    tvDictTimer.text = String.format(Locale.US, "%02d:%02d", elapsedSec / 60, elapsedSec % 60)
                    tvDictTimer.setTextColor(Color.parseColor(if (night) "#F87171" else "#B91C1C"))
                }

                override fun onTranscribing() {
                    if (isStaleContext()) return
                    tvDictHoldNote.text = "正在完成转写…"
                }

                override fun onFinal(text: String, backend: VoiceWave2Logic.DictationBackend) {
                    if (activity.isFinishing || activity.isDestroyed) return
                    holdRecordingActive = false
                    dictationCancelArmed = false
                    barDictation.visibility = View.GONE
                    restoreComposerCardNormalChrome()
                    onDictationActiveChanged(false)
                    if (!isStaleContext() && text.isNotBlank()) {
                        applyDictationTextIntoComposer(text)
                        justDictatedChars = text.codePointCount(0, text.length)
                        schedulePolishGuidePulse()
                    }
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
        val night = ThemeHelper.isNightMode(activity)
        barDictation.background = null
        barDictation.visibility = View.VISIBLE
        tvDictStatusDot.visibility = View.VISIBLE
        tvDictTimer.visibility = View.VISIBLE
        for (b in dictWaveBars) b.visibility = View.VISIBLE
        tvDictSourceBadge.visibility = View.VISIBLE
        tvDictSourceBadge.text = "离线识别"
        tvDictSourceBadge.setTextColor(Color.parseColor(if (night) "#6EE7B7" else "#047857"))
        tvDictSourceBadge.background = GradientDrawable().apply {
            cornerRadius = 999f * dp
            setColor(Color.parseColor(if (night) "#0D2B22" else "#ECFDF5"))
        }
        tvDictHoldNote.visibility = View.VISIBLE
        tvDictHoldNote.gravity = Gravity.END or Gravity.CENTER_VERTICAL
        tvDictHoldNote.text = "手指保持按住…"
        tvDictHoldNote.setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
        btnDictPermAction.visibility = View.GONE
        btnDictPermClose.visibility = View.GONE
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
        tvDictStatusDot.visibility = View.GONE
        tvDictTimer.visibility = View.GONE
        for (b in dictWaveBars) b.visibility = View.GONE
        tvDictSourceBadge.visibility = View.GONE
        tvDictHoldNote.visibility = View.VISIBLE
        tvDictHoldNote.gravity = Gravity.START or Gravity.CENTER_VERTICAL
        tvDictHoldNote.text = "需要麦克风权限才能使用离线语音转文字"
        tvDictHoldNote.setTextColor(Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"))
        btnDictPermAction.visibility = View.VISIBLE
        btnDictPermAction.text = "去开启"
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
        btnDictPermClose.visibility = View.VISIBLE
        btnDictPermClose.text = "关闭"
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
        btnToggleOriginal.text = if (showingOriginalInPreview) "收起原文 ▴" else "查看原文 ▾"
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
        val night = ThemeHelper.isNightMode(activity)
        barDictation.removeAllViews()
        barDictation.orientation = LinearLayout.HORIZONTAL
        barDictation.gravity = Gravity.CENTER_VERTICAL
        barDictation.minimumHeight = (36 * dp).toInt()
        barDictation.setPadding((10 * dp).toInt(), (4 * dp).toInt(), (10 * dp).toInt(), (2 * dp).toInt())

        tvDictStatusDot = View(activity).apply {
            background = GradientDrawable().apply {
                shape = GradientDrawable.OVAL
                setColor(Color.parseColor(if (night) "#F87171" else "#DC2626"))
            }
        }
        tvDictTimer = TextView(activity).apply {
            text = "00:00"
            textSize = 12f
            fontFeatureSettings = "tnum"
            setTypeface(null, Typeface.BOLD)
            setTextColor(Color.parseColor(if (night) "#F87171" else "#B91C1C"))
        }
        val waveTint = Color.parseColor("#2563EB")
        dictWaveBars = List(3) { idx ->
            View(activity).apply {
                background = GradientDrawable().apply {
                    cornerRadius = 2f * dp
                    setColor(waveTint)
                }
                layoutParams = LinearLayout.LayoutParams(
                    (2.5f * dp).toInt().coerceAtLeast(2),
                    ((if (idx == 1) 11 else 7) * dp).toInt()
                ).apply {
                    marginEnd = (2 * dp).toInt()
                }
            }
        }
        tvDictSourceBadge = TextView(activity).apply {
            text = "离线识别"
            textSize = 10.5f
            setTypeface(null, Typeface.BOLD)
            setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
        }
        tvDictHoldNote = TextView(activity).apply {
            textSize = 11.5f
            maxLines = 2
            ellipsize = TextUtils.TruncateAt.END
            gravity = Gravity.END or Gravity.CENTER_VERTICAL
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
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
            visibility = View.GONE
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
            visibility = View.GONE
        }

        barDictation.addView(tvDictStatusDot, LinearLayout.LayoutParams((7 * dp).toInt(), (7 * dp).toInt()).apply { marginEnd = (6 * dp).toInt() })
        barDictation.addView(tvDictTimer, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (6 * dp).toInt() })
        val waveRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            for (b in dictWaveBars) addView(b)
        }
        barDictation.addView(waveRow, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, (18 * dp).toInt()).apply { marginEnd = (6 * dp).toInt() })
        barDictation.addView(tvDictSourceBadge, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (6 * dp).toInt() })
        barDictation.addView(tvDictHoldNote, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (4 * dp).toInt() })
        barDictation.addView(btnDictPermClose)
        barDictation.addView(btnDictPermAction, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginStart = (4 * dp).toInt() })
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
            text = "查看原文 ▾"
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
                text = if (showingOriginalInPreview) "收起原文 ▴" else "查看原文 ▾"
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
