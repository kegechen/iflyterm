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
import android.widget.EditText
import android.widget.HorizontalScrollView
import android.widget.ImageButton
import android.widget.LinearLayout
import android.widget.ScrollView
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
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.Locale
import kotlin.math.abs

/**
 * Encapsulates Wave 2 Chat Composer features for both `standard` and `voiceBeta`:
 * 1) Tiered quick dictation (tap toggle + press-and-hold PTT with swipe-up cancel, 44dp bar)
 * 2) AI one-tap requirement polish (`POST /api/voice/polish`, structured/concise toggle, diff preview,
 *    corrected_terms hint, Replace / Send / Keep buttons, full error code mapping)
 * 3) Gentle single-step undo bar (local polish snapshot + server `POST /api/agy/draft/undo`)
 */
class ComposerVoiceController(
    private val activity: Activity,
    private val scope: CoroutineScope,
    private val etMessage: EditText,
    private val hsvComposerTools: HorizontalScrollView,
    private val llComposerTools: LinearLayout,
    private val btnVoiceDictate: ImageButton,
    private val btnPolishDraft: TextView,
    private val barDictation: LinearLayout,
    private val barPolishPreview: LinearLayout,
    private val barDraftUndo: LinearLayout,
    private val requestMicPermission: () -> Unit,
    private val hostTagProvider: () -> HostTag,
    private val focusWtPidProvider: () -> Long,
    private val conversationIdProvider: () -> String,
    private val canSendDirectProvider: () -> Boolean,
    private val onDictationActiveChanged: (Boolean) -> Unit,
    private val onReplaceDraftText: (String) -> Unit,
    private val onDirectSendText: (String) -> Unit
) {
    private val dp = activity.resources.displayMetrics.density
    private val mainHandler = Handler(Looper.getMainLooper())
    private val engine = ComposerDictationEngine(activity, scope)

    private var serverSttEnabled: Boolean = false
    private var serverPolishEnabled: Boolean = false
    private var sessionEpoch: Long = 0L
    private var statusFetchJob: Job? = null
    private var polishJob: Job? = null
    private var undoJob: Job? = null
    private var polishCooldownUntilMs: Long = 0L
    private var polishCooldownEndRunnable: Runnable? = null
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
                // Toolbar width changed while polish pill is hidden; reconcile cleanly on next show.
                reconcileLabelPending = false
            }
        }
    }

    // Dictation insertion tracking (inserts at cursor without clobbering existing draft)
    private var preDictationPrefix: String = ""
    private var preDictationSuffix: String = ""
    private var dictationCancelArmed: Boolean = false
    private var pttModeActive: Boolean = false
    private var pttStartRawY: Float = 0f
    private var pttPressRunnable: Runnable? = null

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

    // Dictation bar dynamic views
    private lateinit var tvDictStatusDot: View
    private lateinit var tvDictTimer: TextView
    private lateinit var tvDictSourceBadge: TextView
    private lateinit var tvDictPreview: TextView
    private lateinit var btnDictCancel: TextView
    private lateinit var btnDictDone: TextView

    // Polish preview bar dynamic views
    private lateinit var tvPolishTitle: TextView
    private lateinit var btnStyleStructured: TextView
    private lateinit var btnStyleConcise: TextView
    private lateinit var btnToggleOriginal: TextView
    private lateinit var btnPolishClose: TextView
    private lateinit var tvPolishTerms: TextView
    private lateinit var tvPolishOriginal: TextView
    private lateinit var tvPolishBody: TextView
    private lateinit var tvPolishError: TextView
    private lateinit var btnPolishKeep: TextView
    private lateinit var btnPolishReplace: TextView
    private lateinit var btnPolishSend: TextView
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

    fun refreshCapabilities(force: Boolean = false) {
        if (!force && statusFetchJob?.isActive == true) return
        val reqEpoch = sessionEpoch
        val tag = hostTagProvider()
        if (tag.hostId.isBlank()) {
            serverSttEnabled = false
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
                serverSttEnabled = st.sttEnabled
                serverPolishEnabled = st.polishEnabled
            }
            updateVisibility()
        }
    }

    fun onMicPermissionGranted() {
        if (!engine.isRunning()) {
            startDictationNow(ptt = false)
        }
    }

    fun onMicPermissionDenied() {
        showPermissionDeniedInlineBar()
    }

    private fun dismissDraftUndoState() {
        undoJob?.cancel()
        undoJob = null
        localUndoPreviousText = null
        serverUndoAvailable = false
        btnUndoAction.isEnabled = true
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
        polishPulseEndRunnable?.let { mainHandler.removeCallbacks(it) }
        polishPulseEndRunnable = null
        polishCooldownEndRunnable?.let { mainHandler.removeCallbacks(it) }
        polishCooldownEndRunnable = null
        pttPressRunnable?.let { mainHandler.removeCallbacks(it) }
        pttPressRunnable = null
        stopPolishGuidePulse()
        pttModeActive = false
        dictationCancelArmed = false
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
        btnVoiceDictate.imageTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.icon_secondary))
        btnUndoAction.isEnabled = true
        barDictation.visibility = View.GONE
        barPolishPreview.visibility = View.GONE
        barDraftUndo.visibility = View.GONE
        onDictationActiveChanged(false)
        updateVisibility()
        refreshCapabilities(force = true)
    }

    fun onPauseOrStop() {
        if (!engine.isRunning()) return
        if (engine.activeBackend() == VoiceWave2Logic.DictationBackend.SERVER_STT) {
            // Never blindly upload half-recorded audio when going to background.
            engine.cancel()
        } else {
            // For SHERPA_LOCAL / SYSTEM_SPEECH, finish cleanly to preserve partial text and release AudioRecord immediately.
            engine.finish()
        }
    }

    fun dispose() {
        polishPulseEndRunnable?.let { mainHandler.removeCallbacks(it) }
        polishPulseEndRunnable = null
        polishCooldownEndRunnable?.let { mainHandler.removeCallbacks(it) }
        polishCooldownEndRunnable = null
        pttPressRunnable?.let { mainHandler.removeCallbacks(it) }
        pttPressRunnable = null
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

    fun updateVisibility() {
        val backend = engine.resolveAvailableBackend(serverSttEnabled)
        btnVoiceDictate.visibility = if (backend != VoiceWave2Logic.DictationBackend.UNAVAILABLE) View.VISIBLE else View.GONE

        val curText = etMessage.text?.toString().orEmpty()
        val showPolish = VoiceWave2Logic.shouldShowPolishPill(
            polishEnabled = serverPolishEnabled,
            text = curText,
            justFinishedDictationChars = justDictatedChars
        )
        val wantPolishVisible = showPolish || isPolishing
        btnPolishDraft.visibility = if (wantPolishVisible) View.VISIBLE else View.GONE
        val tooLong = VoiceWave2Logic.isPolishInputTooLong(curText)
        val now = SystemClock.elapsedRealtime()
        val cooling = now < polishCooldownUntilMs
        btnPolishDraft.isEnabled = !isPolishing && !tooLong && !cooling && !engine.isRunning()
        btnPolishDraft.alpha = if (btnPolishDraft.isEnabled) 1f else 0.55f
        btnPolishDraft.contentDescription = "AI 一键整理需求"
        btnPolishDraft.text = when {
            isPolishing -> "整理中…"
            tooLong -> "超2000字"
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

        // Measure the full "整理需求" pill width accurately (icon + compoundDrawablePadding + padding + text).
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
        val fg = Color.parseColor(if (night) "#A5B4FC" else "#4F46E5")
        val bg = Color.parseColor(
            if (highlighted) (if (night) "#3D6366F1" else "#E0E7FF")
            else (if (night) "#266366F1" else "#EEF2FF")
        )
        val baseBorder = Color.parseColor(
            if (highlighted) (if (night) "#818CF8" else "#4F46E5")
            else (if (night) "#312E81" else "#C7D2FE")
        )
        val border = if (highlighted) {
            val alphaInt = (pulseAlpha.coerceIn(0.45f, 1f) * 255f).toInt()
            Color.argb(alphaInt, Color.red(baseBorder), Color.green(baseBorder), Color.blue(baseBorder))
        } else baseBorder
        val strokePx = ((if (highlighted) 2f else 1f) * dp).toInt().coerceAtLeast(1)

        val existingBg = polishPillBgDrawable
        if (existingBg != null && polishPillStyledNight == night) {
            // Mutate GradientDrawable in-place during 60fps pulse animation without calling setBackground/requestLayout.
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
                Toast.makeText(activity, "整理过于频繁，请 ${rem} 秒后重试", Toast.LENGTH_SHORT).show()
                return@setOnClickListener
            }
            startPolishRequest(rawText = raw, style = "structured", currentDraft = "")
        }

        // TalkBack / accessibility click handler + single-tap Toggle target
        btnVoiceDictate.setOnClickListener { v ->
            v.performHapticFeedback(HapticFeedbackConstants.KEYBOARD_TAP)
            if (engine.isRunning()) {
                engine.finish()
            } else {
                ensureMicPermissionAndStart(ptt = false)
            }
        }

        // Supports BOTH single-tap Toggle (delegating to performClick) AND press-and-hold PTT (>=220ms) with swipe-up cancel (>48dp)
        btnVoiceDictate.setOnTouchListener { v, event ->
            when (event.actionMasked) {
                MotionEvent.ACTION_DOWN -> {
                    pttStartRawY = event.rawY
                    pttModeActive = false
                    dictationCancelArmed = false
                    if (!engine.isRunning()) {
                        val r = Runnable {
                            pttModeActive = true
                            v.performHapticFeedback(HapticFeedbackConstants.LONG_PRESS)
                            ensureMicPermissionAndStart(ptt = true)
                        }
                        pttPressRunnable = r
                        mainHandler.postDelayed(r, 220L)
                    }
                    true
                }
                MotionEvent.ACTION_MOVE -> {
                    if (pttModeActive && engine.isRunning()) {
                        val dy = pttStartRawY - event.rawY
                        val wantCancel = dy > (48 * dp)
                        if (wantCancel != dictationCancelArmed) {
                            dictationCancelArmed = wantCancel
                            v.performHapticFeedback(HapticFeedbackConstants.KEYBOARD_TAP)
                            updateDictationBarCancelHint(wantCancel)
                        }
                    }
                    true
                }
                MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                    pttPressRunnable?.let { mainHandler.removeCallbacks(it) }
                    pttPressRunnable = null
                    if (pttModeActive) {
                        val wasCancel = dictationCancelArmed || event.actionMasked == MotionEvent.ACTION_CANCEL
                        pttModeActive = false
                        dictationCancelArmed = false
                        if (engine.isRunning()) {
                            if (wasCancel) {
                                engine.cancel()
                            } else {
                                engine.finish()
                            }
                        }
                    } else if (event.actionMasked == MotionEvent.ACTION_UP && abs(event.rawY - pttStartRawY) < 24 * dp) {
                        // Quick tap: delegate to OnClickListener for TalkBack consistency
                        v.performClick()
                    }
                    true
                }
                else -> false
            }
        }
    }

    private fun ensureMicPermissionAndStart(ptt: Boolean) {
        val granted = ContextCompat.checkSelfPermission(activity, Manifest.permission.RECORD_AUDIO) ==
            PackageManager.PERMISSION_GRANTED
        if (!granted) {
            requestMicPermission()
            return
        }
        startDictationNow(ptt)
    }

    private fun startDictationNow(ptt: Boolean) {
        if (engine.isRunning()) return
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

        val started = engine.start(
            hostId = tag.hostId,
            hostTag = tag,
            focusWtPid = reqPid,
            serverSttEnabled = serverSttEnabled,
            listener = object : ComposerDictationEngine.Listener {
                override fun onStarted(backend: VoiceWave2Logic.DictationBackend, maxSeconds: Int) {
                    if (isStaleContext()) return
                    applyDictationBarNormalTheme()
                    barDictation.visibility = View.VISIBLE
                    tvDictTimer.text = "00:00"
                    tvDictSourceBadge.text = when (backend) {
                        VoiceWave2Logic.DictationBackend.SHERPA_LOCAL -> "端侧离线"
                        VoiceWave2Logic.DictationBackend.SYSTEM_SPEECH -> "系统听写"
                        VoiceWave2Logic.DictationBackend.SERVER_STT -> "语音转写"
                        VoiceWave2Logic.DictationBackend.UNAVAILABLE -> ""
                    }
                    val night = ThemeHelper.isNightMode(activity)
                    val isOffline = backend == VoiceWave2Logic.DictationBackend.SHERPA_LOCAL
                    val badgeFg = Color.parseColor(
                        if (isOffline) (if (night) "#34D399" else "#047857")
                        else (if (night) "#A5B4FC" else "#4F46E5")
                    )
                    val badgeBg = Color.parseColor(
                        if (isOffline) (if (night) "#2410B981" else "#ECFDF5")
                        else (if (night) "#266366F1" else "#EEF2FF")
                    )
                    tvDictSourceBadge.setTextColor(badgeFg)
                    tvDictSourceBadge.background = GradientDrawable().apply {
                        cornerRadius = 999f * dp
                        setColor(badgeBg)
                    }
                    tvDictPreview.text = if (ptt) "松手完成，上滑取消…" else "请直接说话…"
                    btnDictDone.visibility = View.VISIBLE
                    btnDictDone.text = "完成"
                    btnDictDone.setOnClickListener { engine.finish() }
                    btnDictCancel.text = "取消"
                    btnDictCancel.setOnClickListener { engine.cancel() }
                    btnVoiceDictate.imageTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.status_red))
                    onDictationActiveChanged(true)
                    updateVisibility()
                }

                override fun onPartial(text: String) {
                    if (isStaleContext()) return
                    if (!dictationCancelArmed) {
                        tvDictPreview.ellipsize = TextUtils.TruncateAt.START
                        tvDictPreview.text = text
                    }
                    applyDictationTextIntoComposer(text)
                }

                override fun onLevel(level01: Float) {
                    if (isStaleContext()) return
                    val scale = 0.85f + (level01.coerceIn(0f, 1f) * 0.5f)
                    tvDictStatusDot.scaleX = scale
                    tvDictStatusDot.scaleY = scale
                }

                override fun onElapsedSeconds(elapsedSec: Int, warnCountdownSec: Int) {
                    if (isStaleContext()) return
                    val night = ThemeHelper.isNightMode(activity)
                    if (warnCountdownSec > 0) {
                        tvDictTimer.text = "剩 ${warnCountdownSec}s"
                        tvDictTimer.setTextColor(Color.parseColor(if (night) "#FBBF24" else "#B45309"))
                    } else {
                        tvDictTimer.text = String.format(Locale.US, "%02d:%02d", elapsedSec / 60, elapsedSec % 60)
                        tvDictTimer.setTextColor(Color.parseColor(if (night) "#F87171" else "#B91C1C"))
                    }
                }

                override fun onTranscribing() {
                    if (isStaleContext()) return
                    tvDictPreview.text = "正在转写…"
                    btnDictDone.visibility = View.GONE
                }

                override fun onFinal(text: String, backend: VoiceWave2Logic.DictationBackend) {
                    if (isStaleContext()) return
                    btnVoiceDictate.imageTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.icon_secondary))
                    barDictation.visibility = View.GONE
                    onDictationActiveChanged(false)
                    if (text.isNotBlank()) {
                        applyDictationTextIntoComposer(text)
                        justDictatedChars = text.codePointCount(0, text.length)
                        schedulePolishGuidePulse()
                    }
                    updateVisibility()
                }

                override fun onError(message: String, canRetry: Boolean) {
                    if (isStaleContext()) return
                    btnVoiceDictate.imageTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.icon_secondary))
                    onDictationActiveChanged(false)
                    if (canRetry && engine.hasRetryableServerAudio()) {
                        barDictation.visibility = View.VISIBLE
                        tvDictPreview.ellipsize = TextUtils.TruncateAt.END
                        tvDictPreview.text = message
                        btnDictDone.visibility = View.VISIBLE
                        btnDictDone.text = "重试"
                        btnDictDone.setOnClickListener {
                            if (!isStaleContext()) engine.retryLastServerStt(this)
                        }
                        btnDictCancel.text = "关闭"
                        btnDictCancel.setOnClickListener {
                            engine.cancel()
                            barDictation.visibility = View.GONE
                        }
                    } else {
                        barDictation.visibility = View.GONE
                        Toast.makeText(activity, message, Toast.LENGTH_SHORT).show()
                    }
                    updateVisibility()
                }

                override fun onCancelled() {
                    if (isStaleContext()) return
                    btnVoiceDictate.imageTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.icon_secondary))
                    barDictation.visibility = View.GONE
                    // Restore pre-dictation text cleanly without polluting existing draft
                    onReplaceDraftText(preDictationPrefix + preDictationSuffix)
                    onDictationActiveChanged(false)
                    updateVisibility()
                }
            }
        )
        if (!started) {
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
            // Reduced-motion fallback: static bold indigo border for 3s
            applyPolishPillStyle(highlighted = true, pulseAlpha = 1f)
        }
        // Only ends the 3s pulse highlight; keeps justDictatedChars so 10-14 char post-dictation pill stays visible until cleared/sent/polished!
        val r = Runnable {
            polishPulseEndRunnable = null
            stopPolishGuidePulse()
            updateVisibility()
        }
        polishPulseEndRunnable = r
        mainHandler.postDelayed(r, 3_000L)
    }

    private fun showPermissionDeniedInlineBar() {
        val night = ThemeHelper.isNightMode(activity)
        barPolishPreview.visibility = View.GONE
        applyDictationBarNormalTheme()
        barDictation.visibility = View.VISIBLE
        tvDictTimer.text = "无权限"
        tvDictSourceBadge.text = "麦克风"
        tvDictSourceBadge.setTextColor(Color.parseColor(if (night) "#F87171" else "#B91C1C"))
        tvDictSourceBadge.background = GradientDrawable().apply {
            cornerRadius = 999f * dp
            setColor(Color.parseColor(if (night) "#29EF4444" else "#FEE2E2"))
        }
        tvDictPreview.ellipsize = TextUtils.TruncateAt.END
        tvDictPreview.text = "需要麦克风权限以使用语音听写"
        btnDictDone.visibility = View.VISIBLE
        btnDictDone.text = "去开启"
        btnDictDone.setOnClickListener {
            barDictation.visibility = View.GONE
            runCatching {
                activity.startActivity(
                    Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS).apply {
                        data = Uri.fromParts("package", activity.packageName, null)
                    }
                )
            }
        }
        btnDictCancel.text = "关闭"
        btnDictCancel.setOnClickListener { barDictation.visibility = View.GONE }
    }

    private fun updateDictationBarCancelHint(armed: Boolean) {
        if (armed) {
            tvDictPreview.text = "松手取消本次录音（保留原草稿）"
        } else {
            tvDictPreview.text = "松手完成，上滑取消…"
        }
    }

    private fun startPolishRequest(rawText: String, style: String, currentDraft: String) {
        if (isPolishing) return
        stopPolishGuidePulse()
        dismissDraftUndoState()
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
                if (activity.isFinishing || activity.isDestroyed ||
                    sessionEpoch != reqEpoch ||
                    hostTagProvider().epoch != tag.epoch ||
                    focusWtPidProvider() != pid ||
                    conversationIdProvider() != cid
                ) {
                    return@launch
                }
                isPolishing = false
                when (res) {
                    is VoicePolishFetchResult.Ok -> {
                        if (res.polishedText.isBlank() || res.polishedText.trim() == rawText.trim()) {
                            barPolishPreview.visibility = View.GONE
                            Toast.makeText(activity, "当前表述已经很清晰，无需整理", Toast.LENGTH_SHORT).show()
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
                            polishCooldownEndRunnable?.let { mainHandler.removeCallbacks(it) }
                            val r = Runnable {
                                polishCooldownEndRunnable = null
                                if (!activity.isFinishing && !activity.isDestroyed) {
                                    updateVisibility()
                                }
                            }
                            polishCooldownEndRunnable = r
                            mainHandler.postDelayed(r, pres.cooldownSec * 1000L + 50L)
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
                if (sessionEpoch == reqEpoch) isPolishing = false
                throw e
            } catch (t: Throwable) {
                if (sessionEpoch == reqEpoch) {
                    isPolishing = false
                    if (t !is HostSwitchingException && !activity.isFinishing && !activity.isDestroyed &&
                        hostTagProvider().epoch == tag.epoch &&
                        focusWtPidProvider() == pid &&
                        conversationIdProvider() == cid
                    ) {
                        renderPolishError(t.message?.take(80) ?: "整理失败，已保留原文")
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
        syncPolishStylePills(style)
        btnStyleStructured.visibility = View.GONE
        btnStyleConcise.visibility = View.GONE
        btnToggleOriginal.visibility = View.GONE
        tvPolishTitle.text = "正在整理需求…"
        tvPolishTerms.visibility = View.GONE
        tvPolishOriginal.visibility = View.GONE
        tvPolishError.visibility = View.GONE
        tvPolishBody.visibility = View.VISIBLE
        tvPolishBody.text = "正在去口水词并提炼清晰结构，请稍候…"
        btnPolishKeep.visibility = View.VISIBLE
        btnPolishKeep.text = "取消"
        btnPolishKeep.setOnClickListener {
            polishJob?.cancel()
            isPolishing = false
            barPolishPreview.visibility = View.GONE
            updateVisibility()
        }
        btnPolishReplace.visibility = View.GONE
        btnPolishSend.visibility = View.GONE
        btnPolishRetry.visibility = View.GONE
    }

    private fun renderPolishReady() {
        barPolishPreview.visibility = View.VISIBLE
        syncPolishStylePills(currentPolishStyle)
        btnStyleStructured.visibility = View.VISIBLE
        btnStyleConcise.visibility = View.VISIBLE
        btnToggleOriginal.visibility = View.VISIBLE
        tvPolishTitle.text = "已整理"
        if (currentPolishTerms.isNotEmpty()) {
            tvPolishTerms.text = "已校准术语：${currentPolishTerms.joinToString("、")}"
            tvPolishTerms.visibility = View.VISIBLE
        } else {
            tvPolishTerms.visibility = View.GONE
        }
        tvPolishOriginal.text = "原文：$currentPolishRaw"
        tvPolishOriginal.visibility = if (showingOriginalInPreview) View.VISIBLE else View.GONE
        btnToggleOriginal.text = if (showingOriginalInPreview) "收起原文 ▴" else "查看原文 ▾"
        tvPolishError.visibility = View.GONE
        tvPolishBody.visibility = View.VISIBLE
        tvPolishBody.text = currentPolishText

        val compact = activity.resources.configuration.screenWidthDp < 380
        btnPolishKeep.visibility = View.VISIBLE
        btnPolishKeep.text = if (compact) "留原文" else "保留原文"
        btnPolishKeep.setOnClickListener { barPolishPreview.visibility = View.GONE }

        btnPolishReplace.visibility = View.VISIBLE
        btnPolishReplace.text = if (compact) "替换" else "替换输入框"
        btnPolishReplace.setOnClickListener {
            localUndoPreviousText = etMessage.text?.toString().orEmpty()
            onReplaceDraftText(currentPolishText)
            barPolishPreview.visibility = View.GONE
            showUndoBar("已替换为整理后的需求")
        }

        val canSend = canSendDirectProvider()
        btnPolishSend.visibility = if (canSend) View.VISIBLE else View.GONE
        btnPolishSend.text = if (compact) "发送" else "直接发送"
        btnPolishSend.setOnClickListener {
            val toSend = currentPolishText
            barPolishPreview.visibility = View.GONE
            dismissDraftUndoState()
            onDirectSendText(toSend)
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
        btnPolishKeep.visibility = View.VISIBLE
        btnPolishKeep.text = "关闭"
        btnPolishKeep.setOnClickListener { barPolishPreview.visibility = View.GONE }
        btnPolishReplace.visibility = View.GONE
        btnPolishSend.visibility = View.GONE
        btnPolishRetry.visibility = View.VISIBLE
        btnPolishRetry.setOnClickListener {
            startPolishRequest(currentPolishRaw, currentPolishStyle, "")
        }
    }

    private fun showUndoBar(label: String) {
        tvUndoHint.text = label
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
                        Toast.makeText(activity, "已撤销上一次草稿更新", Toast.LENGTH_SHORT).show()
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
                }
            }
        }
    }

    private fun applyDictationBarNormalTheme() {
        val night = ThemeHelper.isNightMode(activity)
        val fill = Color.parseColor(if (night) "#29EF4444" else "#FEF2F2")
        val stroke = Color.parseColor(if (night) "#7F1D1D" else "#FECACA")
        barDictation.background = GradientDrawable().apply {
            cornerRadius = 10f * dp
            setColor(fill)
            setStroke((1 * dp).toInt().coerceAtLeast(1), stroke)
        }
    }

    private fun buildDictationBarUi() {
        val night = ThemeHelper.isNightMode(activity)
        barDictation.removeAllViews()
        barDictation.orientation = LinearLayout.HORIZONTAL
        barDictation.gravity = Gravity.CENTER_VERTICAL
        barDictation.minimumHeight = (44 * dp).toInt()
        barDictation.setPadding((10 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt())
        applyDictationBarNormalTheme()

        tvDictStatusDot = View(activity).apply {
            background = GradientDrawable().apply {
                shape = GradientDrawable.OVAL
                setColor(Color.parseColor(if (night) "#F87171" else "#B91C1C"))
            }
        }
        tvDictTimer = TextView(activity).apply {
            text = "00:00"
            textSize = 12f
            fontFeatureSettings = "tnum"
            setTypeface(null, Typeface.BOLD)
            setTextColor(Color.parseColor(if (night) "#F87171" else "#B91C1C"))
        }
        tvDictSourceBadge = TextView(activity).apply {
            text = "语音转写"
            textSize = 10.5f
            setTypeface(null, Typeface.BOLD)
            setPadding((6 * dp).toInt(), (2 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt())
        }
        tvDictPreview = TextView(activity).apply {
            textSize = 12.5f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.START
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
        }
        val ripple = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
        val insetV = (4 * dp).toInt()
        btnDictCancel = TextView(activity).apply {
            text = "取消"
            textSize = 12f
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            background = InsetDrawable(createOpaqueRipple(Color.TRANSPARENT, cornerRadiusDp = 8f, rippleColor = ripple), 0, insetV, 0, insetV)
            setPadding((8 * dp).toInt(), (8 * dp).toInt(), (8 * dp).toInt(), (8 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        btnDictDone = TextView(activity).apply {
            text = "完成"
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

        barDictation.addView(tvDictStatusDot, LinearLayout.LayoutParams((8 * dp).toInt(), (8 * dp).toInt()).apply { marginEnd = (6 * dp).toInt() })
        barDictation.addView(tvDictTimer, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (6 * dp).toInt() })
        barDictation.addView(tvDictSourceBadge, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (6 * dp).toInt() })
        barDictation.addView(tvDictPreview, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (4 * dp).toInt() })
        barDictation.addView(btnDictCancel)
        barDictation.addView(btnDictDone, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginStart = (4 * dp).toInt() })
    }

    private fun syncPolishStylePills(activeStyle: String) {
        val night = ThemeHelper.isNightMode(activity)
        val selBg = Color.parseColor(if (night) "#4F46E5" else "#4F46E5")
        val unselBg = Color.parseColor(if (night) "#1E293B" else "#E8EEF6")
        val unselFg = Color.parseColor(if (night) "#CBD5E1" else "#475569")
        val ripple = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
        val insetV = (6 * dp).toInt()
        val isStruct = activeStyle != "concise"

        btnStyleStructured.minHeight = (44 * dp).toInt()
        btnStyleStructured.gravity = Gravity.CENTER
        btnStyleStructured.setTextColor(if (isStruct) Color.WHITE else unselFg)
        btnStyleStructured.background = InsetDrawable(
            createOpaqueRipple(if (isStruct) selBg else unselBg, cornerRadiusDp = 999f, rippleColor = ripple),
            0, insetV, 0, insetV
        )
        btnStyleStructured.setPadding((10 * dp).toInt(), (9 * dp).toInt(), (10 * dp).toInt(), (9 * dp).toInt())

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
        val cardBorder = Color.parseColor(if (night) "#312E81" else "#C7D2FE")
        val titleFg = Color.parseColor(if (night) "#C7D2FE" else "#3730A3")
        val bodyFg = Color.parseColor(if (night) "#F0F4F8" else "#0F172A")
        val metaFg = Color.parseColor(if (night) "#94A3B8" else "#55657B")
        val secBtnBg = Color.parseColor(if (night) "#1E293B" else "#E8EEF6")
        val secBtnFg = Color.parseColor(if (night) "#E2E8F0" else "#1E293B")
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
            setColor(Color.parseColor(if (night) "#818CF8" else "#4F46E5"))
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
            text = "已整理"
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
            gravity = Gravity.CENTER_VERTICAL
        }
        val insetV = (4 * dp).toInt()
        fun makeActionBtn(label: String, fill: Int, fg: Int): TextView = TextView(activity).apply {
            text = label
            textSize = 12.5f
            setTypeface(null, Typeface.BOLD)
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            setTextColor(fg)
            background = InsetDrawable(createOpaqueRipple(fill, cornerRadiusDp = 9f, rippleColor = ripple), 0, insetV, 0, insetV)
            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        btnPolishKeep = makeActionBtn("保留原文", secBtnBg, secBtnFg)
        btnPolishReplace = makeActionBtn("替换输入框", Color.parseColor("#2563EB"), Color.WHITE)
        btnPolishSend = makeActionBtn("直接发送", Color.parseColor("#047857"), Color.WHITE)
        btnPolishRetry = makeActionBtn("重试", Color.parseColor("#2563EB"), Color.WHITE).apply { visibility = View.GONE }

        actionRow.addView(btnPolishKeep, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() })
        actionRow.addView(btnPolishReplace, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.15f).apply { marginEnd = (6 * dp).toInt() })
        actionRow.addView(btnPolishSend, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        actionRow.addView(btnPolishRetry, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        barPolishPreview.addView(actionRow)
        syncPolishStylePills("structured")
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
            text = "已更新草稿"
            textSize = 12f
            setTextColor(fg)
        }
        btnUndoAction = TextView(activity).apply {
            text = "撤销更新"
            textSize = 12f
            setTypeface(null, Typeface.BOLD)
            setTextColor(accent)
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            background = createOpaqueRipple(Color.TRANSPARENT, cornerRadiusDp = 8f, rippleColor = ripple)
            setPadding((10 * dp).toInt(), 0, (10 * dp).toInt(), 0)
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
