package io.qzz.ifly.agychat.voice

import android.Manifest
import android.animation.ObjectAnimator
import android.animation.PropertyValuesHolder
import android.animation.ValueAnimator
import android.annotation.SuppressLint
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.ColorStateList
import android.content.res.Configuration
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.InsetDrawable
import android.graphics.drawable.RippleDrawable
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.provider.Settings
import android.text.InputType
import android.text.TextUtils
import android.view.Gravity
import android.view.HapticFeedbackConstants
import android.view.KeyEvent
import android.view.MotionEvent
import android.view.View
import android.view.animation.AccelerateDecelerateInterpolator
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.HorizontalScrollView
import android.widget.ImageButton
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import androidx.activity.OnBackPressedCallback
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.core.app.ActivityCompat
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import com.google.android.material.bottomsheet.BottomSheetDialog
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.HostSwitchingException
import io.qzz.ifly.agychat.HostTag
import io.qzz.ifly.agychat.R
import io.qzz.ifly.agychat.ThemeHelper
import io.qzz.ifly.agychat.data.AgyAnswerItem
import io.qzz.ifly.agychat.data.DraftUndoFetchResult
import io.qzz.ifly.agychat.data.VoicePendingAuthSummary
import io.qzz.ifly.agychat.data.VoicePendingQuestionSummary
import io.qzz.ifly.agychat.data.VoicePendingRuleChange
import io.qzz.ifly.agychat.data.VoicePolishFetchResult
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.Locale

/**
 * VoiceCallActivity 2.0 — full-screen dark immersive voice call screen.
 *
 * Wave 2 upgrades:
 * - Top 3-pill hardware & link status bar (audio route / mic-mute+free-thinking / SSE reconnect or offline).
 * - Upgraded pending dispatch card with 2+2 actions (Send / Cancel / Edit Inline / Save to Draft) +
 *   same-layer IME-safe edit overlay (supporting AI revise & undo) + server draft undo banner.
 * - 64dp blind-op Auth Approval & Multiple-Choice Question decision cards driven by SSE `focus_state`
 *   with strict Fail-Closed red shield blocking for high-risk / password / non-approvable prompts.
 * - One-handed Driving Blind Mode toggle (22sp central caption + 2x 72dp bottom blocks:
 *   Press-and-Hold PTT / Tap Mute + Hang Up).
 */
class VoiceCallActivity : AppCompatActivity() {

    companion object {
        const val EXTRA_FOCUS_CONV_ID = "focus_conv_id"
        const val EXTRA_FOCUS_WT_PID = "focus_wt_pid"
        const val EXTRA_FOCUS_TITLE = "focus_title"
        private const val PTT_HOLD_THRESHOLD_MS = 220L
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)

    private lateinit var rootFrame: FrameLayout
    private lateinit var rootLayout: LinearLayout
    private lateinit var topBar: LinearLayout
    private lateinit var bottomDock: LinearLayout

    private lateinit var headerTitleText: TextView
    private lateinit var callTimerText: TextView
    private lateinit var focusSessionBadge: TextView
    private var lastFocusBadgeLevel: VoiceFocusStateHelper.FocusStatusLevel? = null
    private lateinit var drivingModeBtn: ImageButton
    private lateinit var voicePickerPill: TextView

    private enum class TempGuardHintScope {
        NONE,
        SPEAKING,
        LISTENING
    }

    // Top hardware & link status bar (conditional 4th pill hwBargeInGuardPill hidden by default)
    private lateinit var hardwareStatusScroll: HorizontalScrollView
    private lateinit var hwAudioRoutePill: TextView
    private lateinit var hwMicStatusPill: TextView
    private lateinit var hwBargeInGuardPill: TextView
    private lateinit var hwLinkStatusPill: TextView
    private var lastHandledNoiseRejectAtMs: Long = 0L
    private var lastHandledGrayZoneAtMs: Long = 0L
    private var lastHandledSpeakerIgnoredSeq: Long = VoiceSessionService.state.value.speakerIgnoredEventSeq
    private var tempGuardHintUntilMs: Long = 0L
    private var tempGuardHintText: String = ""
    private var tempGuardHintScope: TempGuardHintScope = TempGuardHintScope.NONE
    private var guardPillPulseAnimator: ObjectAnimator? = null

    // Anti-lockout warm amber recovery strip (shown at most once per voice call on >=3 consecutive ignores)
    private lateinit var antiLockoutCard: LinearLayout
    private var antiLockoutShownVoiceSessionId: String = ""
    private var antiLockoutShownCallStartMs: Long = 0L
    private var antiLockoutHideJob: Job? = null
    private var antiLockoutFadeAnimator: ObjectAnimator? = null

    private lateinit var orbContainer: LinearLayout
    private lateinit var orbStack: FrameLayout
    private lateinit var orbOuterGlow: View
    private lateinit var orbInnerCircle: FrameLayout
    private lateinit var orbCenterText: TextView
    private lateinit var statusLineText: TextView
    private var orbAnimator: ObjectAnimator? = null
    private var lastOrbPhase: VoiceSessionService.Phase? = null

    private lateinit var permissionDeniedCard: LinearLayout
    private lateinit var permissionRetryBtn: TextView

    private lateinit var transcriptScroll: ScrollView
    private lateinit var transcriptContainer: LinearLayout
    private lateinit var liveCaptionCard: LinearLayout
    private lateinit var liveCaptionText: TextView
    private lateinit var commitBufferBar: ProgressBar

    private lateinit var draftUndoBanner: LinearLayout
    private lateinit var draftUndoBtn: TextView

    private lateinit var dispatchCard: LinearLayout
    private lateinit var mutedSpeechBanner: LinearLayout
    private lateinit var mutedSpeechBannerBtn: TextView
    private lateinit var dispatchTitle: TextView
    private lateinit var dispatchBody: TextView
    private lateinit var dispatchCountdownText: TextView
    private lateinit var dispatchConfirmBtn: TextView
    private lateinit var dispatchEditBtn: TextView
    private lateinit var dispatchSaveDraftBtn: TextView
    private lateinit var dispatchCancelBtn: TextView

    // 64dp blind-op decision card container
    private lateinit var decisionCardScroll: ScrollView
    private lateinit var decisionCardContainer: LinearLayout

    // Driving Blind Mode views
    private lateinit var drivingBigCaptionWrap: LinearLayout
    private lateinit var drivingBigCaptionText: TextView
    private lateinit var drivingSubStatusText: TextView
    private lateinit var drivingBottomDock: LinearLayout
    private lateinit var drivingPttBtn: TextView
    private lateinit var drivingHangupBtn: TextView

    // Same-layer inline edit overlay for Pending Dispatch
    private lateinit var editDispatchOverlay: LinearLayout
    private lateinit var editDispatchInput: EditText
    private lateinit var editOverlayUndoBtn: TextView
    private lateinit var editOverlayPolishBtn: TextView
    private lateinit var editOverlayStatusText: TextView
    private lateinit var editOverlaySaveDraftBtn: TextView
    private lateinit var editOverlaySendBtn: TextView
    private var editOverlayPrevDraft: String = ""
    private var editPolishJob: Job? = null

    private lateinit var ctxRow: LinearLayout
    private lateinit var retryFailedPill: TextView
    private lateinit var quickInterruptPill: TextView

    private lateinit var micBtnCircle: FrameLayout
    private lateinit var micBtnIcon: ImageView
    private lateinit var micBtnLabel: TextView
    private lateinit var hangupBtnCircle: FrameLayout
    private lateinit var hangupBtnIcon: ImageView
    private lateinit var hangupBtnLabel: TextView
    private lateinit var speakerBtnCircle: FrameLayout
    private lateinit var speakerBtnIcon: ImageView
    private lateinit var speakerBtnLabel: TextView

    private var lastMediaKeyDownAtMs: Long = 0L
    private var pendingSingleTapJob: Job? = null
    private var timerTickerJob: Job? = null
    private var pttHoldJob: Job? = null
    private var pttHoldTriggered: Boolean = false
    private var decisionSubmitJob: Job? = null
    private var undoDraftJob: Job? = null

    private var drivingBlindMode: Boolean = false
    private var dismissedUndoBanner: Boolean = false
    private var renderedDecisionKey: String = ""
    private var dismissedDecisionKey: String = ""
    private var lastAnnouncedDecisionKey: String = ""
    private var decisionSubmitting: Boolean = false
    private var ruleChangeConfirmBtn: TextView? = null
    private var ruleChangeCancelBtn: TextView? = null
    private var ruleChangeConfirmIdleLabel: String = ""
    private val selectedQuestionIndices = LinkedHashSet<Int>()
    private val hardwarePillKeys = java.util.IdentityHashMap<TextView, String>()
    private var latestUiState: VoiceSessionService.UiState = VoiceSessionService.state.value

    private var lastRenderedEntries: List<VoiceSessionService.TranscriptEntry> = emptyList()
    private var lastRenderedAssistantName: String = ""
    private var pendingFocusConvId: String = ""
    private var pendingFocusWtPid: Long = 0L
    private var pendingFocusTitle: String = ""
    private var activeSheet: BottomSheetDialog? = null
    private var micPermissionDenied: Boolean = false
    private var compactOrbApplied: Boolean? = null
    private var lastInsetsTop: Int = 0
    private var lastInsetsBottom: Int = 0
    private var lastImeBottom: Int = 0
    private var baseTopBarTopPad: Int = 0
    private var baseBottomDockBottomPad: Int = 0

    private var tempGuardHintJob: Job? = null

    private val darkIconTint = 0xFF0F172A.toInt()
    private val lightIconTint = Color.WHITE

    private val permissionLauncher = registerForActivityResult(
        ActivityResultContracts.RequestMultiplePermissions()
    ) { grants ->
        val micOk = grants[Manifest.permission.RECORD_AUDIO] == true ||
            ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED
        if (micOk) {
            micPermissionDenied = false
            permissionDeniedCard.visibility = View.GONE
            applyDrivingModeLayout(latestUiState)
            startVoiceServiceIfReady()
        } else {
            micPermissionDenied = true
            renderMicPermissionDeniedState()
            Toast.makeText(this, "需要麦克风权限才能发起语音通话", Toast.LENGTH_LONG).show()
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        WindowCompat.setDecorFitsSystemWindows(window, false)
        window.statusBarColor = Color.TRANSPARENT
        window.navigationBarColor = Color.TRANSPARENT
        WindowInsetsControllerCompat(window, window.decorView).apply {
            isAppearanceLightStatusBars = false
            isAppearanceLightNavigationBars = false
        }

        pendingFocusConvId = intent.getStringExtra(EXTRA_FOCUS_CONV_ID).orEmpty().trim()
        pendingFocusWtPid = intent.getLongExtra(EXTRA_FOCUS_WT_PID, 0L)
        pendingFocusTitle = intent.getStringExtra(EXTRA_FOCUS_TITLE).orEmpty().trim()
        drivingBlindMode = VoiceModelPluginStore.isDrivingBlindMode(this)

        buildImmersiveCallUi()
        onBackPressedDispatcher.addCallback(this, object : OnBackPressedCallback(true) {
            override fun handleOnBackPressed() {
                if (editDispatchOverlay.visibility == View.VISIBLE) {
                    closeEditDispatchOverlay()
                } else {
                    isEnabled = false
                    onBackPressedDispatcher.onBackPressed()
                }
            }
        })
        observeServiceState()
        startCallTimerTicker()

        if (!VoiceModelPluginStore.hasAnyInstalledPack(this)) {
            Toast.makeText(this, "请先下载端侧开源语音模型包", Toast.LENGTH_SHORT).show()
            startActivity(Intent(this, VoicePluginSettingsActivity::class.java))
            finish()
            return
        }

        if (!VoiceSessionService.isRunning()) {
            requestPermissionsAndStart()
        } else if (pendingFocusWtPid > 0L) {
            startVoiceServiceIfReady()
        }
    }

    override fun onResume() {
        super.onResume()
        val name = VoiceModelPluginStore.getAssistantName(this)
        val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this)
        headerTitleText.text = name
        orbCenterText.text = name.take(4)
        voicePickerPill.text = "${voiceOpt.shortLabel} ▾\uFE0E"
        voicePickerPill.contentDescription = "切换播报音色，当前${voiceOpt.shortLabel}"
        if (micPermissionDenied &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED
        ) {
            micPermissionDenied = false
            permissionDeniedCard.visibility = View.GONE
            applyDrivingModeLayout(latestUiState)
            if (!VoiceSessionService.isRunning()) {
                startVoiceServiceIfReady()
            }
        }
        if (VoiceSessionService.isRunning()) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        val pid = intent.getLongExtra(EXTRA_FOCUS_WT_PID, 0L)
        val ttl = intent.getStringExtra(EXTRA_FOCUS_TITLE).orEmpty().trim()
        if (pid > 0L) {
            pendingFocusWtPid = pid
            pendingFocusTitle = ttl
            if (VoiceSessionService.isRunning()) {
                startVoiceServiceIfReady()
            }
        }
    }

    private fun releasePttHoldIfActive() {
        pttHoldJob?.cancel()
        pttHoldJob = null
        if (pttHoldTriggered) {
            pttHoldTriggered = false
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_PTT_HOLD_END)
            if (::drivingPttBtn.isInitialized) {
                renderDrivingDockState(latestUiState.copy(pttHolding = false))
            }
        }
    }

    override fun onPause() {
        releasePttHoldIfActive()
        super.onPause()
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (!hasFocus) {
            releasePttHoldIfActive()
        }
    }

    override fun onDestroy() {
        releasePttHoldIfActive()
        editPolishJob?.cancel()
        editPolishJob = null
        decisionSubmitJob?.cancel()
        decisionSubmitJob = null
        undoDraftJob?.cancel()
        undoDraftJob = null
        tempGuardHintJob?.cancel()
        tempGuardHintJob = null
        antiLockoutHideJob?.cancel()
        antiLockoutHideJob = null
        antiLockoutFadeAnimator?.cancel()
        antiLockoutFadeAnimator = null
        guardPillPulseAnimator?.cancel()
        guardPillPulseAnimator = null
        VoiceAudioRouteSheet.dismissIfShowing()
        runCatching { activeSheet?.dismiss() }
        activeSheet = null
        orbAnimator?.cancel()
        orbAnimator = null
        timerTickerJob?.cancel()
        scope.cancel()
        super.onDestroy()
    }

    override fun onKeyDown(keyCode: Int, event: KeyEvent?): Boolean {
        if (keyCode == KeyEvent.KEYCODE_HEADSETHOOK || keyCode == KeyEvent.KEYCODE_MEDIA_PLAY_PAUSE) {
            val now = System.currentTimeMillis()
            if (now - lastMediaKeyDownAtMs <= 360L) {
                lastMediaKeyDownAtMs = 0L
                pendingSingleTapJob?.cancel()
                pendingSingleTapJob = null
                VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_HARDWARE_DOUBLE_TAP)
            } else {
                lastMediaKeyDownAtMs = now
                pendingSingleTapJob?.cancel()
                pendingSingleTapJob = scope.launch {
                    delay(370L)
                    lastMediaKeyDownAtMs = 0L
                    VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_SEND_NOW)
                }
            }
            return true
        }
        return super.onKeyDown(keyCode, event)
    }

    private fun requestPermissionsAndStart() {
        val needed = ArrayList<String>()
        if (ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) != PackageManager.PERMISSION_GRANTED) {
            needed.add(Manifest.permission.RECORD_AUDIO)
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.BLUETOOTH_CONNECT) != PackageManager.PERMISSION_GRANTED
        ) {
            needed.add(Manifest.permission.BLUETOOTH_CONNECT)
        }
        if (needed.isEmpty()) {
            startVoiceServiceIfReady()
        } else {
            permissionLauncher.launch(needed.toTypedArray())
        }
    }

    private fun startVoiceServiceIfReady() {
        val mode = VoiceModelPluginStore.getDefaultMode(this)
        val app = AgyChatApp.instance
        VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_START) {
            putExtra(VoiceSessionService.EXTRA_MODE, mode)
            putExtra(VoiceSessionService.EXTRA_HOST_ID, app.getActiveHostId())
            putExtra(VoiceSessionService.EXTRA_HOST_EPOCH, app.currentHostEpoch())
            if (pendingFocusConvId.isNotBlank()) {
                putExtra(VoiceSessionService.EXTRA_FOCUS_CONV_ID, pendingFocusConvId)
            }
            if (pendingFocusWtPid > 0L) {
                putExtra(VoiceSessionService.EXTRA_FOCUS_WT_PID, pendingFocusWtPid)
                putExtra(VoiceSessionService.EXTRA_FOCUS_TITLE, pendingFocusTitle)
            }
        }
    }

    private fun showQuickVoicePicker() {
        if (isFinishing || isDestroyed) return
        runCatching { activeSheet?.dismiss() }
        val options = VoiceModelPluginStore.TTS_VOICE_OPTIONS
        val curId = VoiceModelPluginStore.getTtsVoice(this)
        activeSheet = ThemeHelper.showActionSheet(
            context = this,
            title = "选择播报音色",
            subtitle = "默认自然女声，随时可切换男声",
            options = options.map { opt ->
                val selected = opt.id == curId
                ThemeHelper.SheetAction(
                    title = if (selected) "✓\uFE0E ${opt.label}" else opt.label,
                    onClick = {
                        VoiceModelPluginStore.setTtsVoice(this, opt.id)
                        voicePickerPill.text = "${opt.shortLabel} ▾\uFE0E"
                        voicePickerPill.contentDescription = "切换播报音色，当前${opt.shortLabel}"
                        if (VoiceSessionService.isRunning()) {
                            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
                        }
                        Toast.makeText(this, "已切换：${opt.shortLabel}", Toast.LENGTH_SHORT).show()
                    }
                )
            }
        )
    }

    private fun toggleDrivingBlindMode() {
        drivingBlindMode = !drivingBlindMode
        VoiceModelPluginStore.setDrivingBlindMode(this, drivingBlindMode)
        if (VoiceSessionService.isRunning()) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
        }
        applyDrivingModeLayout(latestUiState)
        Toast.makeText(
            this,
            if (drivingBlindMode) "已开启车载大按钮模式（左下可按住长说）" else "已切回完整通话视图",
            Toast.LENGTH_SHORT
        ).show()
    }

    @SuppressLint("ClickableViewAccessibility")
    private fun buildImmersiveCallUi() {
        val assistantName = VoiceModelPluginStore.getAssistantName(this)
        val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this)

        rootFrame = FrameLayout(this)
        rootLayout = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = GradientDrawable(
                GradientDrawable.Orientation.TOP_BOTTOM,
                intArrayOf(0xFF0A1120.toInt(), 0xFF101C33.toInt(), 0xFF080D18.toInt())
            )
        }

        // --- 1. Minimal Top Bar ---
        topBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(dp(10), dp(8), dp(10), dp(6))
        }
        val minimizeBtn = ImageButton(this).apply {
            setImageResource(R.drawable.ic_voice_chevron_down)
            setColorFilter(0xFFE2E8F0.toInt())
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            setPadding(dp(12), dp(12), dp(12), dp(12))
            background = circleRippleBg(0x1FFFFFFF, 0x44FFFFFF)
            contentDescription = "收起后台继续通话"
            setOnClickListener { finish() }
        }
        topBar.addView(minimizeBtn, LinearLayout.LayoutParams(dp(48), dp(48)))

        val titleCol = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER
            setPadding(dp(6), 0, dp(6), 0)
        }
        headerTitleText = TextView(this).apply {
            text = assistantName
            textSize = 17f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(Color.WHITE)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            gravity = Gravity.CENTER
        }
        callTimerText = TextView(this).apply {
            text = "连接中..."
            textSize = 11.5f
            setTextColor(0xFF94A3B8.toInt())
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            gravity = Gravity.CENTER
        }
        titleCol.addView(headerTitleText)
        titleCol.addView(callTimerText)
        topBar.addView(titleCol, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))

        drivingModeBtn = ImageButton(this).apply {
            setImageResource(R.drawable.ic_voice_driving)
            setColorFilter(0xFFE2E8F0.toInt())
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            setPadding(dp(12), dp(12), dp(12), dp(12))
            background = circleRippleBg(0x1FFFFFFF, 0x44FFFFFF)
            contentDescription = "切换车载大按钮模式"
            setOnClickListener { toggleDrivingBlindMode() }
        }
        voicePickerPill = TextView(this).apply {
            text = "${voiceOpt.shortLabel} ▾\uFE0E"
            textSize = 11.5f
            setTextColor(0xFFE2E8F0.toInt())
            gravity = Gravity.CENTER
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            maxWidth = dp(96)
            minHeight = dp(44)
            background = InsetDrawable(pillRippleBg(0x1FFFFFFF, dp(18).toFloat()), 0, dp(4), 0, dp(4))
            setPadding(dp(10), dp(6), dp(10), dp(6))
            contentDescription = "切换播报音色，当前${voiceOpt.shortLabel}"
            isClickable = true
            isFocusable = true
            setOnClickListener { showQuickVoicePicker() }
        }
        val settingsBtn = ImageButton(this).apply {
            setImageResource(R.drawable.ic_voice_settings)
            setColorFilter(0xFFE2E8F0.toInt())
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            setPadding(dp(12), dp(12), dp(12), dp(12))
            background = circleRippleBg(0x1FFFFFFF, 0x44FFFFFF)
            contentDescription = "语音设置"
            setOnClickListener {
                startActivity(Intent(this@VoiceCallActivity, VoicePluginSettingsActivity::class.java))
            }
        }
        topBar.addView(drivingModeBtn, LinearLayout.LayoutParams(dp(48), dp(48)).apply { marginEnd = dp(4) })
        topBar.addView(voicePickerPill, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = dp(4)
        })
        topBar.addView(settingsBtn, LinearLayout.LayoutParams(dp(48), dp(48)))
        rootLayout.addView(topBar)

        // Optional bound conversation pill (dynamically styled by 5-tier live focus_state)
        focusSessionBadge = TextView(this).apply {
            textSize = 11.5f
            setTextColor(0xFF6EE7B7.toInt())
            background = pillBg(0x2210B981, dp(14).toFloat(), strokeColor = 0x4410B981)
            setPadding(dp(12), dp(5), dp(12), dp(5))
            gravity = Gravity.CENTER
            maxLines = 2
            ellipsize = TextUtils.TruncateAt.END
            visibility = View.GONE
        }
        rootLayout.addView(
            focusSessionBadge,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                gravity = Gravity.CENTER_HORIZONTAL
                marginStart = dp(16)
                marginEnd = dp(16)
                bottomMargin = dp(4)
            }
        )

        // --- 1b. Top 3-Pill Hardware & Link Status Bar (HorizontalScrollView, 44dp touch targets) ---
        val hwRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(dp(14), 0, dp(14), 0)
        }
        hwAudioRoutePill = createHardwarePill("扬声器", R.drawable.ic_call_speaker_on, 0xFF1E293B.toInt(), 0xFFE2E8F0.toInt()) {
            VoiceAudioRouteSheet.show(this)
        }
        hwMicStatusPill = createHardwarePill("拾音中", R.drawable.ic_voice_mic, 0xFF102A22.toInt(), 0xFF4ADE80.toInt()) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_TOGGLE_PAUSE)
        }.apply {
            setOnLongClickListener {
                val nextFree = !latestUiState.freeThinkingMode
                VoiceModelPluginStore.setFreeThinkingMode(this@VoiceCallActivity, nextFree)
                VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_SET_FREE_THINKING_MODE) {
                    putExtra(VoiceSessionService.EXTRA_ENABLED, nextFree)
                }
                Toast.makeText(
                    this@VoiceCallActivity,
                    if (nextFree) "已开启长停顿思考模式（不易提前截断）" else "已切回常规快响应停顿",
                    Toast.LENGTH_SHORT
                ).show()
                true
            }
        }
        hwBargeInGuardPill = createHardwarePill("声纹保护", R.drawable.ic_voice_speaker_id, 0xFF0F2A24.toInt(), 0xFF34D399.toInt()) {
            VoiceAudioRouteSheet.show(this, scrollToBargeIn = true)
        }.apply { visibility = View.GONE }

        hwLinkStatusPill = createHardwarePill("重连中…", R.drawable.ic_voice_offline, 0xFF2E2212.toInt(), 0xFFFBBF24.toInt()) {
            Toast.makeText(this, "正在自动恢复语音链路，断网期间本地听写仍可正常记录", Toast.LENGTH_SHORT).show()
        }.apply { visibility = View.GONE }

        hwRow.addView(hwAudioRoutePill, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = dp(8)
        })
        hwRow.addView(hwMicStatusPill, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = dp(8)
        })
        hwRow.addView(hwBargeInGuardPill, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = dp(8)
        })
        hwRow.addView(hwLinkStatusPill, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT))

        hardwareStatusScroll = HorizontalScrollView(this).apply {
            isHorizontalScrollBarEnabled = false
            isHorizontalFadingEdgeEnabled = true
            setFadingEdgeLength(dp(16))
            addView(hwRow)
        }
        rootLayout.addView(
            hardwareStatusScroll,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = dp(4)
            }
        )

        // --- 2. Compact Animated Voice Orb + Status Line ---
        orbContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER
            setPadding(0, dp(2), 0, dp(6))
        }
        orbStack = FrameLayout(this).apply {
            isClickable = true
            isFocusable = true
            foreground = circleRippleBg(Color.TRANSPARENT, 0x33FFFFFF)
            contentDescription = "语音通话球，点击立即发送当前语音"
            setOnClickListener {
                if (!VoiceSessionService.isRunning()) {
                    retryMicPermissionOrStart()
                } else {
                    VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_SEND_NOW)
                }
            }
        }
        orbOuterGlow = View(this).apply {
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            background = circleGradient(0x4438BDF8, 0x0538BDF8)
        }
        orbInnerCircle = FrameLayout(this).apply {
            background = circleGradient(0xFF2563EB.toInt(), 0xFF0EA5E9.toInt())
        }
        orbCenterText = TextView(this).apply {
            text = assistantName.take(4)
            textSize = 16f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(Color.WHITE)
            gravity = Gravity.CENTER
        }
        orbInnerCircle.addView(orbCenterText, FrameLayout.LayoutParams(FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.MATCH_PARENT))
        orbStack.addView(orbOuterGlow, FrameLayout.LayoutParams(dp(92), dp(92), Gravity.CENTER))
        orbStack.addView(orbInnerCircle, FrameLayout.LayoutParams(dp(64), dp(64), Gravity.CENTER))
        orbContainer.addView(orbStack, LinearLayout.LayoutParams(dp(96), dp(96)))

        statusLineText = TextView(this).apply {
            text = "正在连接..."
            textSize = 13f
            setTextColor(0xFFCBD5E1.toInt())
            gravity = Gravity.CENTER
            setPadding(dp(20), dp(4), dp(20), 0)
        }
        orbContainer.addView(statusLineText)
        rootLayout.addView(orbContainer)

        // --- 2a-0. Anti-Lockout Warm Amber Recovery Strip (embedded below main status, non-modal) ---
        antiLockoutCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
            background = pillBg(0xFF2E2009.toInt(), dp(14).toFloat(), strokeColor = 0x80F59E0B.toInt())
            setPadding(dp(14), dp(10), dp(14), dp(10))
        }
        val antiLockoutHeader = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        antiLockoutHeader.addView(
            ImageView(this).apply {
                setImageResource(R.drawable.ic_fed_warn)
                setColorFilter(0xFFFCD34D.toInt())
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            },
            LinearLayout.LayoutParams(dp(18), dp(18)).apply { marginEnd = dp(8) }
        )
        antiLockoutHeader.addView(
            TextView(this).apply {
                text = "多次未认出你的声音？"
                textSize = 13f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(0xFFFCD34D.toInt())
            },
            LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        )
        antiLockoutCard.addView(antiLockoutHeader)

        val antiLockoutBtnRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, dp(4), 0, 0)
        }
        val btnPauseFilter = createAntiLockoutCapsuleButton(
            label = "本次暂停过滤",
            fgColor = 0xFF93C5FD.toInt(),
            bgColor = 0xFF172554.toInt(),
            strokeColor = 0x6660A5FA
        ) {
            hideAntiLockoutCardImmediate()
            VoiceSessionService.sendCommand(
                this@VoiceCallActivity,
                VoiceSessionService.ACTION_TOGGLE_SPEAKER_FILTER_BYPASS
            ) {
                putExtra(VoiceSessionService.EXTRA_BYPASS, true)
            }
            Toast.makeText(
                this@VoiceCallActivity,
                "本次通话已暂停仅本人对话，挂断后自动恢复",
                Toast.LENGTH_SHORT
            ).show()
        }
        val btnRecalibrate = createAntiLockoutCapsuleButton(
            label = "重新校准",
            fgColor = 0xFFE2E8F0.toInt(),
            bgColor = 0xFF1E293B.toInt(),
            strokeColor = 0xFF475569.toInt()
        ) {
            hideAntiLockoutCardImmediate()
            // Unlock current call immediately BEFORE showing confirm sheet (P0-6 closure)
            VoiceSessionService.sendCommand(
                this@VoiceCallActivity,
                VoiceSessionService.ACTION_TOGGLE_SPEAKER_FILTER_BYPASS
            ) {
                putExtra(VoiceSessionService.EXTRA_BYPASS, true)
            }
            showRecalibrateConfirmSheet()
        }
        antiLockoutBtnRow.addView(
            btnPauseFilter,
            LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = dp(8)
            }
        )
        antiLockoutBtnRow.addView(
            btnRecalibrate,
            LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        )
        antiLockoutCard.addView(antiLockoutBtnRow)
        rootLayout.addView(
            antiLockoutCard,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                setMargins(dp(16), 0, dp(16), dp(8))
            }
        )

        // --- 2a. Mic Permission Denied Recovery Card ---
        permissionDeniedCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
            background = pillBg(0x28EF4444, dp(16).toFloat(), strokeColor = 0x66F87171)
            setPadding(dp(14), dp(12), dp(14), dp(12))
        }
        permissionDeniedCard.addView(TextView(this).apply {
            text = "未获得麦克风权限"
            textSize = 14f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(0xFFFECACA.toInt())
        })
        permissionDeniedCard.addView(TextView(this).apply {
            text = "语音通话需要访问麦克风，当前未授权因此无法建立连接。请重新授权、前往系统设置开启，或返回上一页。"
            textSize = 12.5f
            setTextColor(0xFFF8FAFC.toInt())
            setLineSpacing(0f, 1.28f)
            setPadding(0, dp(4), 0, dp(10))
        })
        val permBtnRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        permissionRetryBtn = createActionChip("重新授权", 0xFF047857.toInt(), Color.WHITE, minHeightDp = 44) {
            retryMicPermissionOrStart()
        }
        val permSettingsBtn = createActionChip("系统设置", 0x33FFFFFF, Color.WHITE, minHeightDp = 44) {
            openAppPermissionSettings()
        }
        val permBackBtn = createActionChip("返回", 0x26EF4444, 0xFFFECACA.toInt(), minHeightDp = 44) {
            finish()
        }
        permBtnRow.addView(permissionRetryBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(8) })
        permBtnRow.addView(permSettingsBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(8) })
        permBtnRow.addView(permBackBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT))
        permissionDeniedCard.addView(permBtnRow)
        rootLayout.addView(
            permissionDeniedCard,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                setMargins(dp(16), 0, dp(16), dp(8))
            }
        )

        // --- 2b. Soft-Mute Speech Reminder Banner ---
        mutedSpeechBanner = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            visibility = View.GONE
            background = pillBg(0x2EF59E0B, dp(14).toFloat(), strokeColor = 0x80FBBF24.toInt())
            setPadding(dp(14), dp(8), dp(10), dp(8))
        }
        val mutedSpeechText = TextView(this).apply {
            text = "当前已静音，点此开麦继续交流"
            textSize = 13f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(0xFFFEF3C7.toInt())
        }
        mutedSpeechBannerBtn = createActionChip("打开麦克风", 0xFF047857.toInt(), Color.WHITE, minHeightDp = 44) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_UNMUTE_MIC)
        }
        mutedSpeechBanner.addView(
            mutedSpeechText,
            LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(10) }
        )
        mutedSpeechBanner.addView(
            mutedSpeechBannerBtn,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT)
        )
        rootLayout.addView(
            mutedSpeechBanner,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                setMargins(dp(16), 0, dp(16), dp(8))
            }
        )

        // --- 2c. Server Draft Undo Banner (triggered when SSE draft_updated sets undo_available=true) ---
        draftUndoBanner = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            visibility = View.GONE
            background = pillBg(0xFF162236.toInt(), dp(12).toFloat(), strokeColor = 0xFF28436B.toInt())
            setPadding(dp(12), dp(6), dp(8), dp(6))
        }
        draftUndoBanner.addView(
            TextView(this).apply {
                text = "已更新会话草稿，可单步撤销"
                textSize = 12.5f
                setTextColor(0xFFE2E8F0.toInt())
            },
            LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(8) }
        )
        draftUndoBtn = createActionChip("撤销", 0xFF1D4ED8.toInt(), Color.WHITE, minHeightDp = 44) {
            performServerDraftUndo()
        }
        val dismissUndoBtn = createActionChip("忽略", 0xFF1E293B.toInt(), 0xFFCBD5E1.toInt(), minHeightDp = 44) {
            dismissedUndoBanner = true
            draftUndoBanner.visibility = View.GONE
        }
        draftUndoBanner.addView(draftUndoBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = dp(6)
        })
        draftUndoBanner.addView(dismissUndoBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT))
        rootLayout.addView(
            draftUndoBanner,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                setMargins(dp(16), 0, dp(16), dp(8))
            }
        )

        // --- 3. Upgraded Pending Dispatch Confirmation Card (2+2 buttons, tap body to pause & edit) ---
        dispatchCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
            background = pillBg(0xFF1F1D18.toInt(), dp(16).toFloat(), strokeColor = 0x80FBBF24.toInt())
            setPadding(dp(14), dp(12), dp(14), dp(12))
        }
        dispatchTitle = TextView(this).apply {
            textSize = 13.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(0xFFFDE68A.toInt())
        }
        dispatchBody = TextView(this).apply {
            textSize = 13f
            setTextColor(0xFFF8FAFC.toInt())
            setLineSpacing(0f, 1.28f)
            maxLines = 4
            ellipsize = TextUtils.TruncateAt.END
            setPadding(0, dp(6), 0, dp(8))
            isClickable = true
            isFocusable = true
            contentDescription = "点击展开编辑微调待派发内容"
            setOnClickListener { openEditDispatchOverlay() }
        }
        dispatchCountdownText = TextView(this).apply {
            textSize = 12f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(0xFFFBBF24.toInt())
            visibility = View.GONE
            setPadding(0, 0, 0, dp(8))
        }
        val dispatchPrimaryRow = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
        dispatchConfirmBtn = createActionChip("发给电脑", 0xFF047857.toInt(), Color.WHITE, minHeightDp = 48) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_CONFIRM_DISPATCH) {
                putExtra(VoiceSessionService.EXTRA_ENQUEUE_IF_BUSY, true)
            }
        }
        dispatchCancelBtn = createActionChip("取消", 0xFF35171F.toInt(), 0xFFFCA5A5.toInt(), minHeightDp = 48) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_CANCEL_DISPATCH)
        }
        dispatchPrimaryRow.addView(dispatchConfirmBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(8) })
        dispatchPrimaryRow.addView(dispatchCancelBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 0.7f))

        val dispatchSecondaryRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, dp(6), 0, 0)
        }
        dispatchEditBtn = createActionChip("编辑微调", 0xFF182844.toInt(), 0xFF93C5FD.toInt(), minHeightDp = 44, iconRes = R.drawable.ic_voice_edit) {
            openEditDispatchOverlay()
        }
        dispatchSaveDraftBtn = createActionChip("存入草稿", 0xFF1E293B.toInt(), 0xFFCBD5E1.toInt(), minHeightDp = 44) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_SAVE_DISPATCH_TO_DRAFT)
            Toast.makeText(this, "正在存入会话草稿…", Toast.LENGTH_SHORT).show()
        }
        dispatchSecondaryRow.addView(dispatchEditBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(8) })
        dispatchSecondaryRow.addView(dispatchSaveDraftBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))

        dispatchCard.addView(dispatchTitle)
        dispatchCard.addView(dispatchBody)
        dispatchCard.addView(dispatchCountdownText)
        dispatchCard.addView(dispatchPrimaryRow)
        dispatchCard.addView(dispatchSecondaryRow)
        rootLayout.addView(
            dispatchCard,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                setMargins(dp(16), 0, dp(16), dp(8))
            }
        )

        // --- 3b. 64dp Blind-Op Decision Card Container (Auth Approval & Multi-Choice Questions) ---
        decisionCardContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(16), dp(4), dp(16), dp(12))
        }
        decisionCardScroll = ScrollView(this).apply {
            visibility = View.GONE
            isVerticalScrollBarEnabled = false
            addView(decisionCardContainer)
        }
        rootLayout.addView(decisionCardScroll, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 0, 1f))

        // --- 3c. Driving Blind Mode Central 22sp Big Caption ---
        drivingBigCaptionWrap = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER
            visibility = View.GONE
            setPadding(dp(24), dp(16), dp(24), dp(16))
        }
        drivingBigCaptionText = TextView(this).apply {
            text = "正在聆听，请直接说话"
            textSize = 22f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(0xFFF8FAFC.toInt())
            gravity = Gravity.CENTER
            maxLines = 4
            ellipsize = TextUtils.TruncateAt.END
            setLineSpacing(0f, 1.32f)
        }
        drivingSubStatusText = TextView(this).apply {
            text = "点按左下静音 · 按住左下可连续长说"
            textSize = 13f
            setTextColor(0xFF94A3B8.toInt())
            gravity = Gravity.CENTER
            setPadding(0, dp(14), 0, 0)
        }
        drivingBigCaptionWrap.addView(drivingBigCaptionText)
        drivingBigCaptionWrap.addView(drivingSubStatusText)
        rootLayout.addView(drivingBigCaptionWrap, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 0, 1f))

        // --- 4. Clean Main Transcript Area ---
        transcriptContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(18), dp(6), dp(18), dp(12))
        }
        transcriptScroll = ScrollView(this).apply {
            isVerticalScrollBarEnabled = false
            addView(transcriptContainer)
        }
        rootLayout.addView(transcriptScroll, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 0, 1f))

        // Floating Live ASR Caption + subtle buffer bar
        liveCaptionCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = pillBg(0x18FFFFFF, dp(14).toFloat(), strokeColor = 0x24FFFFFF)
            setPadding(dp(14), dp(10), dp(14), dp(8))
        }
        liveCaptionText = TextView(this).apply {
            textSize = 14.5f
            setTextColor(0xFFF1F5F9.toInt())
            setHintTextColor(0xFF94A3B8.toInt())
            hint = "直接开口说话，停顿思考不会打断..."
        }
        commitBufferBar = ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal).apply {
            max = 100
            progress = 0
            progressDrawable.setTint(0xFF34D399.toInt())
        }
        liveCaptionCard.addView(liveCaptionText)
        liveCaptionCard.addView(commitBufferBar, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, dp(3)).apply {
            topMargin = dp(6)
        })
        rootLayout.addView(
            liveCaptionCard,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                setMargins(dp(16), dp(4), dp(16), dp(10))
            }
        )

        // Retry or quick interrupt contextual pills
        ctxRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER
            visibility = View.GONE
            setPadding(dp(16), 0, dp(16), dp(8))
        }
        retryFailedPill = createActionChip("重试刚才中断的对话", 0x33F59E0B, 0xFFFDE68A.toInt(), minHeightDp = 44) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_RETRY_FAILED_TURN)
        }.apply { visibility = View.GONE }
        quickInterruptPill = createActionChip("立即发送", 0x2E38BDF8, 0xFFBAE6FD.toInt(), minHeightDp = 44) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_SEND_NOW)
        }.apply { visibility = View.GONE }
        ctxRow.addView(retryFailedPill, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = dp(8)
        })
        ctxRow.addView(quickInterruptPill)
        rootLayout.addView(ctxRow)

        // --- 5. Bottom Classic 3-Button Call Dock ---
        bottomDock = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER
            setPadding(dp(24), dp(4), dp(24), dp(24))
        }

        val micCol = createDockColumn()
        micBtnCircle = FrameLayout(this).apply {
            background = circleRippleBg(0x29FFFFFF, 0x44FFFFFF)
            isClickable = true
            isFocusable = true
            contentDescription = "静音麦克风，长按切换音频路由"
            setOnClickListener {
                VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_TOGGLE_PAUSE)
            }
            setOnLongClickListener {
                VoiceAudioRouteSheet.show(this@VoiceCallActivity)
                true
            }
        }
        micBtnIcon = ImageView(this).apply {
            setImageResource(R.drawable.ic_call_mic_on)
            setColorFilter(lightIconTint)
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        micBtnCircle.addView(micBtnIcon, FrameLayout.LayoutParams(dp(28), dp(28), Gravity.CENTER))
        micBtnLabel = createDockLabel("麦克风已开")
        micCol.addView(micBtnCircle, LinearLayout.LayoutParams(dp(62), dp(62)))
        micCol.addView(micBtnLabel, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply { topMargin = dp(8) })

        val hangupCol = createDockColumn()
        hangupBtnCircle = FrameLayout(this).apply {
            background = circleRippleBg(0xFFDC2626.toInt(), 0x44FFFFFF)
            elevation = dp(6).toFloat()
            isClickable = true
            isFocusable = true
            contentDescription = "挂断语音通话"
            setOnClickListener {
                if (!VoiceSessionService.isRunning()) {
                    retryMicPermissionOrStart()
                } else {
                    VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_STOP)
                    finish()
                }
            }
        }
        hangupBtnIcon = ImageView(this).apply {
            setImageResource(R.drawable.ic_call_hangup)
            setColorFilter(lightIconTint)
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        hangupBtnCircle.addView(hangupBtnIcon, FrameLayout.LayoutParams(dp(32), dp(32), Gravity.CENTER))
        hangupBtnLabel = createDockLabel("挂断")
        hangupCol.addView(hangupBtnCircle, LinearLayout.LayoutParams(dp(72), dp(72)))
        hangupCol.addView(hangupBtnLabel, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply { topMargin = dp(8) })

        val speakerCol = createDockColumn()
        speakerBtnCircle = FrameLayout(this).apply {
            background = circleRippleBg(Color.WHITE, 0x330F172A)
            isClickable = true
            isFocusable = true
            contentDescription = "当前扬声器已开，点击切换扬声器或音频路由，长按打开音频路由选择"
            setOnClickListener {
                if (VoiceAudioRouteSheet.hasAnyExternalHeadset(this@VoiceCallActivity)) {
                    VoiceAudioRouteSheet.show(this@VoiceCallActivity)
                } else {
                    VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_TOGGLE_SPEAKER)
                }
            }
            setOnLongClickListener {
                VoiceAudioRouteSheet.show(this@VoiceCallActivity)
                true
            }
        }
        speakerBtnIcon = ImageView(this).apply {
            setImageResource(R.drawable.ic_call_speaker_on)
            setColorFilter(darkIconTint)
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        speakerBtnCircle.addView(speakerBtnIcon, FrameLayout.LayoutParams(dp(28), dp(28), Gravity.CENTER))
        speakerBtnLabel = createDockLabel("扬声器已开")
        speakerCol.addView(speakerBtnCircle, LinearLayout.LayoutParams(dp(62), dp(62)))
        speakerCol.addView(speakerBtnLabel, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply { topMargin = dp(8) })

        bottomDock.addView(micCol, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        bottomDock.addView(hangupCol, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        bottomDock.addView(speakerCol, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        rootLayout.addView(bottomDock)

        // --- 5b. Driving Blind Mode 2x 72dp Giant Bottom Dock ---
        drivingBottomDock = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            visibility = View.GONE
            setPadding(dp(16), dp(8), dp(16), dp(24))
        }
        drivingPttBtn = TextView(this).apply {
            text = "按住长说 / 静音"
            textSize = 16f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(Color.WHITE)
            gravity = Gravity.CENTER
            minHeight = dp(72)
            background = pillRippleBg(0xFF047857.toInt(), dp(18).toFloat())
            setPadding(dp(14), dp(16), dp(14), dp(16))
            isClickable = true
            isFocusable = true
            contentDescription = "点按切换静音，按住不放可连续长说"
            setOnClickListener {
                VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_TOGGLE_PAUSE)
            }
            setOnTouchListener { v, ev ->
                when (ev.actionMasked) {
                    MotionEvent.ACTION_DOWN -> {
                        pttHoldTriggered = false
                        pttHoldJob?.cancel()
                        pttHoldJob = scope.launch {
                            delay(PTT_HOLD_THRESHOLD_MS)
                            pttHoldTriggered = true
                            v.performHapticFeedback(HapticFeedbackConstants.LONG_PRESS)
                            VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_PTT_HOLD_START)
                            renderDrivingDockState(latestUiState.copy(pttHolding = true))
                        }
                        false
                    }
                    MotionEvent.ACTION_UP -> {
                        pttHoldJob?.cancel()
                        pttHoldJob = null
                        if (pttHoldTriggered) {
                            pttHoldTriggered = false
                            v.performHapticFeedback(HapticFeedbackConstants.KEYBOARD_TAP)
                            VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_PTT_HOLD_END)
                            renderDrivingDockState(latestUiState.copy(pttHolding = false))
                            true
                        } else {
                            false
                        }
                    }
                    MotionEvent.ACTION_CANCEL -> {
                        pttHoldJob?.cancel()
                        pttHoldJob = null
                        if (pttHoldTriggered) {
                            pttHoldTriggered = false
                            VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_PTT_HOLD_END)
                            renderDrivingDockState(latestUiState.copy(pttHolding = false))
                        }
                        false
                    }
                    else -> false
                }
            }
        }
        drivingHangupBtn = TextView(this).apply {
            text = "挂断通话"
            textSize = 16f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(Color.WHITE)
            gravity = Gravity.CENTER
            minHeight = dp(72)
            background = pillRippleBg(0xFFDC2626.toInt(), dp(18).toFloat())
            setPadding(dp(14), dp(16), dp(14), dp(16))
            isClickable = true
            isFocusable = true
            contentDescription = "挂断语音通话"
            setOnClickListener {
                if (!VoiceSessionService.isRunning()) {
                    retryMicPermissionOrStart()
                } else {
                    VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_STOP)
                    finish()
                }
            }
        }
        drivingBottomDock.addView(drivingPttBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply {
            marginEnd = dp(14)
        })
        drivingBottomDock.addView(drivingHangupBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        rootLayout.addView(drivingBottomDock)

        rootFrame.addView(rootLayout, FrameLayout.LayoutParams(FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.MATCH_PARENT))

        // --- 6. Same-Layer Inline Edit Overlay for Pending Dispatch (avoids nested modals & respects IME) ---
        buildEditDispatchOverlay()
        rootFrame.addView(editDispatchOverlay, FrameLayout.LayoutParams(FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.MATCH_PARENT))

        // Apply edge-to-edge + IME insets cleanly
        baseTopBarTopPad = topBar.paddingTop
        baseBottomDockBottomPad = bottomDock.paddingBottom
        ViewCompat.setOnApplyWindowInsetsListener(rootFrame) { _, insets ->
            val bars = insets.getInsets(WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout())
            val ime = insets.getInsets(WindowInsetsCompat.Type.ime())
            lastInsetsTop = bars.top
            lastInsetsBottom = bars.bottom
            lastImeBottom = maxOf(bars.bottom, ime.bottom)
            rootLayout.setPadding(bars.left, 0, bars.right, 0)
            topBar.setPadding(topBar.paddingLeft, baseTopBarTopPad + bars.top, topBar.paddingRight, topBar.paddingBottom)
            bottomDock.setPadding(bottomDock.paddingLeft, bottomDock.paddingTop, bottomDock.paddingRight, baseBottomDockBottomPad + bars.bottom)
            drivingBottomDock.setPadding(drivingBottomDock.paddingLeft, drivingBottomDock.paddingTop, drivingBottomDock.paddingRight, dp(24) + bars.bottom)
            editDispatchOverlay.setPadding(bars.left + dp(16), bars.top + dp(14), bars.right + dp(16), lastImeBottom + dp(14))
            applyResponsiveOrbSizing()
            WindowInsetsCompat.CONSUMED
        }
        rootLayout.addOnLayoutChangeListener { _, _, top, _, bottom, _, oldTop, _, oldBottom ->
            if ((bottom - top) != (oldBottom - oldTop)) {
                applyResponsiveOrbSizing()
            }
        }

        setContentView(rootFrame)
        applyDrivingModeLayout(latestUiState)
        applyResponsiveOrbSizing()
        ViewCompat.requestApplyInsets(rootFrame)
    }

    private fun buildEditDispatchOverlay() {
        editDispatchOverlay = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
            setBackgroundColor(0xF50A1120.toInt())
            isClickable = true
            isFocusable = true
            setPadding(dp(16), dp(14), dp(16), dp(14))
        }
        val header = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(10))
        }
        header.addView(
            TextView(this).apply {
                text = "编辑待派发指令"
                textSize = 16.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(0xFFF8FAFC.toInt())
            },
            LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        )
        editOverlayUndoBtn = createActionChip("撤销上版", 0xFF1E293B.toInt(), 0xFFCBD5E1.toInt(), minHeightDp = 44) {
            if (editOverlayPrevDraft.isNotBlank()) {
                editDispatchInput.setText(editOverlayPrevDraft)
                editDispatchInput.setSelection(editOverlayPrevDraft.length)
                editOverlayPrevDraft = ""
                editOverlayUndoBtn.visibility = View.GONE
                editOverlayStatusText.text = "已恢复整理前原文"
            }
        }.apply { visibility = View.GONE }
        val closeBtn = createActionChip("关闭", 0xFF1E293B.toInt(), 0xFFE2E8F0.toInt(), minHeightDp = 44) {
            closeEditDispatchOverlay()
        }
        header.addView(editOverlayUndoBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = dp(8)
        })
        header.addView(closeBtn)
        editDispatchOverlay.addView(header)

        editDispatchInput = EditText(this).apply {
            textSize = 15f
            setTextColor(0xFFF8FAFC.toInt())
            setHintTextColor(0xFF94A3B8.toInt())
            hint = "在这里微调要发给电脑的指令内容..."
            gravity = Gravity.TOP or Gravity.START
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_MULTI_LINE or InputType.TYPE_TEXT_FLAG_CAP_SENTENCES
            minLines = 5
            background = pillBg(0xFF162033.toInt(), dp(14).toFloat(), strokeColor = 0xFF334155.toInt())
            setPadding(dp(14), dp(12), dp(14), dp(12))
            setLineSpacing(0f, 1.3f)
        }
        editDispatchOverlay.addView(editDispatchInput, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 0, 1f))

        val toolsRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, dp(10), 0, dp(10))
        }
        editOverlayPolishBtn = createActionChip("整理需求", 0xFF182844.toInt(), 0xFF93C5FD.toInt(), minHeightDp = 44, iconRes = R.drawable.ic_voice_polish) {
            runEditOverlayPolish()
        }
        editOverlayStatusText = TextView(this).apply {
            text = "已暂停自动派发倒计时"
            textSize = 12f
            setTextColor(0xFF94A3B8.toInt())
            maxLines = 2
            ellipsize = TextUtils.TruncateAt.END
            setPadding(dp(10), 0, 0, 0)
        }
        toolsRow.addView(editOverlayPolishBtn)
        toolsRow.addView(editOverlayStatusText, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        editDispatchOverlay.addView(toolsRow)

        val btnRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val cancelBtn = createActionChip("取消", 0xFF1E293B.toInt(), 0xFFCBD5E1.toInt(), minHeightDp = 48) {
            closeEditDispatchOverlay()
        }
        editOverlaySaveDraftBtn = createActionChip("存入草稿", 0xFF1D4ED8.toInt(), Color.WHITE, minHeightDp = 48) {
            val edited = editDispatchInput.text?.toString().orEmpty().trim()
            if (edited.isEmpty()) {
                Toast.makeText(this, "指令内容不能为空", Toast.LENGTH_SHORT).show()
                return@createActionChip
            }
            if (VoiceWave2Logic.isForbiddenResetCommand(edited)) {
                Toast.makeText(this, "安全策略禁止将重置类指令（/clear、/reset、/new）写入草稿箱", Toast.LENGTH_LONG).show()
                return@createActionChip
            }
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_SAVE_DISPATCH_TO_DRAFT) {
                putExtra(VoiceSessionService.EXTRA_PROMPT_TEXT, edited)
            }
            closeEditDispatchOverlay()
            Toast.makeText(this, "已更新并存入会话草稿", Toast.LENGTH_SHORT).show()
        }
        editOverlaySendBtn = createActionChip("立即发给电脑", 0xFF047857.toInt(), Color.WHITE, minHeightDp = 48) {
            val edited = editDispatchInput.text?.toString().orEmpty().trim()
            if (edited.isEmpty()) {
                Toast.makeText(this, "指令内容不能为空", Toast.LENGTH_SHORT).show()
                return@createActionChip
            }
            if (VoiceWave2Logic.isForbiddenResetCommand(edited)) {
                Toast.makeText(this, "安全策略禁止通过语音派发重置类指令（/clear、/reset、/new）", Toast.LENGTH_LONG).show()
                return@createActionChip
            }
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_CONFIRM_DISPATCH) {
                putExtra(VoiceSessionService.EXTRA_ENQUEUE_IF_BUSY, true)
                putExtra(VoiceSessionService.EXTRA_PROMPT_TEXT, edited)
            }
            closeEditDispatchOverlay()
        }
        btnRow.addView(cancelBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply { marginEnd = dp(8) })
        btnRow.addView(editOverlaySaveDraftBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(8) })
        btnRow.addView(editOverlaySendBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1.15f))
        editDispatchOverlay.addView(btnRow)
    }

    private fun openEditDispatchOverlay() {
        val d = latestUiState.pendingDispatch ?: return
        VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_PAUSE_DISPATCH_COUNTDOWN)
        editOverlayPrevDraft = ""
        editOverlayUndoBtn.visibility = View.GONE
        editOverlayStatusText.text = "已暂停自动派发倒计时，修改后可直接发给电脑或存草稿"
        editDispatchInput.setText(d.prompt)
        editDispatchInput.setSelection(d.prompt.length)
        editDispatchOverlay.visibility = View.VISIBLE
        editDispatchInput.requestFocus()
        val imm = getSystemService(INPUT_METHOD_SERVICE) as? InputMethodManager
        imm?.showSoftInput(editDispatchInput, InputMethodManager.SHOW_IMPLICIT)
    }

    private fun closeEditDispatchOverlay() {
        editPolishJob?.cancel()
        editPolishJob = null
        editOverlayPolishBtn.isEnabled = true
        editOverlayPolishBtn.alpha = 1f
        val imm = getSystemService(INPUT_METHOD_SERVICE) as? InputMethodManager
        imm?.hideSoftInputFromWindow(editDispatchInput.windowToken, 0)
        editDispatchOverlay.visibility = View.GONE
    }

    private fun runEditOverlayPolish() {
        val text = editDispatchInput.text?.toString().orEmpty().trim()
        if (text.isEmpty()) {
            Toast.makeText(this, "请先输入内容", Toast.LENGTH_SHORT).show()
            return
        }
        if (VoiceWave2Logic.isPolishInputTooLong(text)) {
            editOverlayStatusText.text = "内容超出 2000 字上限，请精简后再整理"
            return
        }
        editPolishJob?.cancel()
        editOverlayPolishBtn.isEnabled = false
        editOverlayPolishBtn.alpha = 0.6f
        editOverlayStatusText.text = "正在整理需求…"
        val app = AgyChatApp.instance
        val tag = HostTag(app.getActiveHostId(), app.currentHostEpoch())
        val reqPid = latestUiState.focusWtPid
        val reqCid = latestUiState.focusConvId
        editPolishJob = scope.launch {
            val res = try {
                withContext(Dispatchers.IO) {
                    app.api.polishDraftText(
                        rawText = text,
                        wtPid = reqPid,
                        conversationId = reqCid,
                        style = "revise",
                        currentDraft = text,
                        hostTag = tag
                    )
                }
            } catch (e: kotlinx.coroutines.CancellationException) {
                throw e
            } catch (_: HostSwitchingException) {
                if (!isFinishing && !isDestroyed) {
                    editOverlayPolishBtn.isEnabled = true
                    editOverlayPolishBtn.alpha = 1f
                }
                return@launch
            } catch (t: Throwable) {
                VoicePolishFetchResult.Err(0, "network_error", t.message?.take(100) ?: "需求整理失败")
            }
            if (isFinishing || isDestroyed ||
                latestUiState.focusWtPid != reqPid ||
                latestUiState.focusConvId != reqCid ||
                AgyChatApp.instance.currentHostEpoch() != tag.epoch
            ) {
                return@launch
            }
            editOverlayPolishBtn.isEnabled = true
            editOverlayPolishBtn.alpha = 1f
            when (res) {
                is VoicePolishFetchResult.Ok -> {
                    editOverlayPrevDraft = text
                    editOverlayUndoBtn.visibility = View.VISIBLE
                    editDispatchInput.setText(res.polishedText)
                    editDispatchInput.setSelection(res.polishedText.length)
                    val termNote = if (res.correctedTerms.isNotEmpty()) {
                        "（已校准 ${res.correctedTerms.size} 处术语）"
                    } else ""
                    editOverlayStatusText.text = "整理完成$termNote，可点右上角撤销"
                }
                is VoicePolishFetchResult.Err -> {
                    val pres = VoiceWave2Logic.mapPolishError(res.httpCode, res.code, res.retryAfterSec, res.message)
                    editOverlayStatusText.text = pres.message
                }
            }
        }
    }

    private fun performServerDraftUndo() {
        val st = latestUiState
        if (st.focusWtPid <= 0L && st.focusConvId.isBlank()) return
        undoDraftJob?.cancel()
        draftUndoBtn.isEnabled = false
        val app = AgyChatApp.instance
        val tag = HostTag(app.getActiveHostId(), app.currentHostEpoch())
        val reqPid = st.focusWtPid
        val reqCid = st.focusConvId
        undoDraftJob = scope.launch {
            val res = try {
                withContext(Dispatchers.IO) {
                    app.api.undoSessionDraft(reqPid, reqCid, tag)
                }
            } catch (e: kotlinx.coroutines.CancellationException) {
                throw e
            } catch (_: HostSwitchingException) {
                if (!isFinishing && !isDestroyed) {
                    draftUndoBtn.isEnabled = true
                }
                return@launch
            } catch (t: Throwable) {
                DraftUndoFetchResult.Err(t.message?.take(100) ?: "撤销失败")
            }
            if (isFinishing || isDestroyed ||
                latestUiState.focusWtPid != reqPid ||
                latestUiState.focusConvId != reqCid ||
                AgyChatApp.instance.currentHostEpoch() != tag.epoch
            ) {
                return@launch
            }
            draftUndoBtn.isEnabled = true
            when (res) {
                is DraftUndoFetchResult.Ok -> {
                    dismissedUndoBanner = true
                    draftUndoBanner.visibility = View.GONE
                    Toast.makeText(this@VoiceCallActivity, "已恢复上一版草稿（${res.draftChars} 字）", Toast.LENGTH_SHORT).show()
                }
                is DraftUndoFetchResult.NoUndoSnapshot -> {
                    dismissedUndoBanner = true
                    draftUndoBanner.visibility = View.GONE
                    Toast.makeText(this@VoiceCallActivity, "没有可撤销的草稿历史", Toast.LENGTH_SHORT).show()
                }
                is DraftUndoFetchResult.Err -> {
                    Toast.makeText(this@VoiceCallActivity, "撤销失败：${res.message}", Toast.LENGTH_SHORT).show()
                }
            }
        }
    }

    private fun retryMicPermissionOrStart() {
        val micGranted = ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) ==
            PackageManager.PERMISSION_GRANTED
        if (micGranted) {
            micPermissionDenied = false
            permissionDeniedCard.visibility = View.GONE
            applyDrivingModeLayout(latestUiState)
            requestPermissionsAndStart()
            return
        }
        if (micPermissionDenied && !ActivityCompat.shouldShowRequestPermissionRationale(this, Manifest.permission.RECORD_AUDIO)) {
            openAppPermissionSettings()
        } else {
            requestPermissionsAndStart()
        }
    }

    private fun openAppPermissionSettings() {
        val intent = Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS).apply {
            data = Uri.fromParts("package", packageName, null)
        }
        runCatching { startActivity(intent) }.onFailure {
            Toast.makeText(this, "无法打开系统应用设置，请手动开启麦克风权限", Toast.LENGTH_LONG).show()
        }
    }

    private fun renderMicPermissionDeniedState() {
        callTimerText.text = "需要麦克风权限"
        statusLineText.text = "麦克风权限被拒绝，无法发起语音通话"
        updateOrbAnimation(VoiceSessionService.Phase.ERROR)
        permissionDeniedCard.visibility = View.VISIBLE
        liveCaptionCard.visibility = View.GONE
        val canRePrompt = ActivityCompat.shouldShowRequestPermissionRationale(this, Manifest.permission.RECORD_AUDIO)
        permissionRetryBtn.text = if (canRePrompt) "重新授权" else "前往授权"
        permissionRetryBtn.contentDescription = permissionRetryBtn.text
        orbStack.contentDescription = "未获得麦克风权限，点击重新申请权限"
        hangupBtnCircle.background = circleRippleBg(0xFF047857.toInt(), 0x44FFFFFF)
        hangupBtnIcon.setColorFilter(lightIconTint)
        hangupBtnLabel.text = "重新授权"
        hangupBtnCircle.contentDescription = "重新请求麦克风权限并开始通话"
    }

    private fun applyDrivingModeLayout(st: VoiceSessionService.UiState) {
        val hasDecision = decisionCardScroll.visibility == View.VISIBLE
        drivingModeBtn.background = circleRippleBg(
            if (drivingBlindMode) 0xFF1D4ED8.toInt() else 0x1FFFFFFF,
            0x44FFFFFF
        )
        drivingModeBtn.setColorFilter(if (drivingBlindMode) Color.WHITE else 0xFFE2E8F0.toInt())
        drivingModeBtn.contentDescription = if (drivingBlindMode) {
            "当前已开启车载大按钮模式，点击切回标准视图"
        } else {
            "切换车载大按钮模式"
        }

        if (drivingBlindMode) {
            orbContainer.visibility = View.GONE
            transcriptScroll.visibility = View.GONE
            liveCaptionCard.visibility = View.GONE
            ctxRow.visibility = View.GONE
            bottomDock.visibility = View.GONE
            drivingBottomDock.visibility = View.VISIBLE
            drivingBigCaptionWrap.visibility = if (hasDecision) View.GONE else View.VISIBLE
            renderDrivingCaption(st)
            renderDrivingDockState(st)
        } else {
            drivingBigCaptionWrap.visibility = View.GONE
            drivingBottomDock.visibility = View.GONE
            bottomDock.visibility = View.VISIBLE
            orbContainer.visibility = if (hasDecision) View.GONE else View.VISIBLE
            transcriptScroll.visibility = if (hasDecision) View.GONE else View.VISIBLE
            liveCaptionCard.visibility = if (micPermissionDenied) View.GONE else View.VISIBLE
        }
    }

    private fun renderDrivingCaption(st: VoiceSessionService.UiState) {
        val muted = st.micMuted || st.phase == VoiceSessionService.Phase.PAUSED
        val lastAssistant = st.entries.lastOrNull { it.role == "assistant" }?.text.orEmpty().trim()
        val mainText = when {
            st.pttHolding -> st.livePartialText.ifBlank { "正在长说，松手立即发送…" }
            st.livePartialText.isNotBlank() -> st.livePartialText
            st.phase == VoiceSessionService.Phase.SPEAKING && lastAssistant.isNotBlank() -> lastAssistant
            st.phase == VoiceSessionService.Phase.THINKING -> "正在思考回复…"
            muted -> "麦克风已静音，点左下角恢复收音"
            lastAssistant.isNotBlank() -> lastAssistant
            else -> st.statusHint.ifBlank { "直接开口说话，按住左下角可连续长说" }
        }
        drivingBigCaptionText.text = mainText
        val nowMs = System.currentTimeMillis()
        val guardHintActive = isTempGuardHintVisible(st, nowMs)
        drivingSubStatusText.text = when {
            guardHintActive -> tempGuardHintText
            st.pttHolding -> "松手后立即发送本段语音"
            muted -> "静默监听模式（电脑新消息仍会自动播报）"
            st.freeThinkingMode -> "长停顿思考模式已开 · 按住左下可连续长说"
            else -> "点按左下静音 · 按住左下强制长说"
        }
    }

    private fun renderDrivingDockState(st: VoiceSessionService.UiState) {
        val muted = st.micMuted || st.phase == VoiceSessionService.Phase.PAUSED
        when {
            st.pttHolding -> {
                drivingPttBtn.text = "正在长说，松手发送"
                drivingPttBtn.background = pillRippleBg(0xFF047857.toInt(), dp(18).toFloat(), strokeColor = 0xFF6EE7B7.toInt())
                drivingPttBtn.setTextColor(Color.WHITE)
                drivingPttBtn.contentDescription = "正在按住长说，松手立即发送"
            }
            muted -> {
                drivingPttBtn.text = "已静音 · 点此开麦"
                drivingPttBtn.background = pillRippleBg(0xFF35171F.toInt(), dp(18).toFloat(), strokeColor = 0xFFF87171.toInt())
                drivingPttBtn.setTextColor(0xFFFCA5A5.toInt())
                drivingPttBtn.contentDescription = "当前已静音，点按取消静音，按住可长说"
            }
            else -> {
                drivingPttBtn.text = "按住长说 / 静音"
                drivingPttBtn.background = pillRippleBg(0xFF047857.toInt(), dp(18).toFloat())
                drivingPttBtn.setTextColor(Color.WHITE)
                drivingPttBtn.contentDescription = "当前拾音中，点按静音，按住不放可连续长说"
            }
        }
        if (!st.running) {
            drivingHangupBtn.text = if (micPermissionDenied) "重新授权" else "重拨"
            drivingHangupBtn.background = pillRippleBg(0xFF047857.toInt(), dp(18).toFloat())
            drivingHangupBtn.contentDescription = drivingHangupBtn.text
        } else {
            drivingHangupBtn.text = "挂断通话"
            drivingHangupBtn.background = pillRippleBg(0xFFDC2626.toInt(), dp(18).toFloat())
            drivingHangupBtn.contentDescription = "挂断语音通话"
        }
    }

    private fun renderHardwareStatusPills(st: VoiceSessionService.UiState) {
        // 1. Audio route pill
        val routeText: String
        val routeIcon: Int
        val routeFill: Int
        val routeFg: Int
        when {
            st.bluetoothA2dpMode -> {
                routeText = "蓝牙听播 · 手机麦"
                routeIcon = R.drawable.ic_voice_bt
                routeFill = 0xFF182844.toInt()
                routeFg = 0xFF60A5FA.toInt()
            }
            st.audioOutputRoute == VoiceSessionService.AudioOutputRoute.BLUETOOTH -> {
                routeText = "蓝牙耳机"
                routeIcon = R.drawable.ic_voice_bt
                routeFill = 0xFF182844.toInt()
                routeFg = 0xFF60A5FA.toInt()
            }
            st.audioOutputRoute == VoiceSessionService.AudioOutputRoute.WIRED -> {
                routeText = "有线耳机"
                routeIcon = R.drawable.ic_call_speaker_on
                routeFill = 0xFF102A22.toInt()
                routeFg = 0xFF34D399.toInt()
            }
            st.audioOutputRoute == VoiceSessionService.AudioOutputRoute.EARPIECE -> {
                routeText = "听筒"
                routeIcon = R.drawable.ic_call_earpiece
                routeFill = 0xFF1E293B.toInt()
                routeFg = 0xFFCBD5E1.toInt()
            }
            else -> {
                routeText = "扬声器"
                routeIcon = R.drawable.ic_call_speaker_on
                routeFill = 0xFF1E293B.toInt()
                routeFg = 0xFFE2E8F0.toInt()
            }
        }
        updateHardwarePill(hwAudioRoutePill, routeText, routeIcon, routeFill, routeFg, 0, "音频通道：$routeText，点击切换")

        // 2. Mic / Mute / Free-Thinking pill
        val muted = st.micMuted || st.phase == VoiceSessionService.Phase.PAUSED
        when {
            st.pttHolding -> {
                updateHardwarePill(
                    hwMicStatusPill,
                    "按住长说中",
                    R.drawable.ic_voice_mic,
                    0xFF047857.toInt(),
                    Color.WHITE,
                    0xFF6EE7B7.toInt(),
                    "正在按住长说"
                )
            }
            muted -> {
                val stroke = if (st.mutedSpeechHintVisible) 0xFFF87171.toInt() else 0x66F87171
                updateHardwarePill(
                    hwMicStatusPill,
                    "已静音",
                    R.drawable.ic_voice_mic_off,
                    0xFF35171F.toInt(),
                    0xFFFCA5A5.toInt(),
                    stroke,
                    "当前已静音，点击取消静音"
                )
            }
            else -> {
                val label = if (st.freeThinkingMode) "拾音中 · 长停顿" else "拾音中"
                updateHardwarePill(
                    hwMicStatusPill,
                    label,
                    R.drawable.ic_voice_mic,
                    0xFF102A22.toInt(),
                    0xFF4ADE80.toInt(),
                    0x4434D399,
                    "当前$label，点击静音，长按切换自由思考长停顿"
                )
            }
        }

        // 2b. Conditional Barge-in / Voiceprint guard pill (strict 1-slot priority:
        //     speakerFilterActive > !bargeInEnabled > voiceprintActive > GONE)
        when {
            st.speakerFilterActive -> {
                hwBargeInGuardPill.visibility = View.VISIBLE
                val pillDesc = if (!st.bargeInEnabled) {
                    "仅本人对话，已禁止打断，点击调整"
                } else {
                    "仅本人对话已生效，点击调整"
                }
                updateHardwarePill(
                    hwBargeInGuardPill,
                    "仅本人对话",
                    R.drawable.ic_voice_speaker_id,
                    0xFF0D2B22.toInt(),
                    0xFF6EE7B7.toInt(),
                    0xFF10B981.toInt(),
                    pillDesc
                )
            }
            !st.bargeInEnabled -> {
                hwBargeInGuardPill.visibility = View.VISIBLE
                updateHardwarePill(
                    hwBargeInGuardPill,
                    "禁止打断",
                    R.drawable.ic_voice_bargein_off,
                    0xFF2A2214.toInt(),
                    0xFFFCD34D.toInt(),
                    0xFFD97706.toInt(),
                    "播报防打断：已禁止语音自动打断，点击调整"
                )
            }
            st.voiceprintActive && st.bargeInSensitivity == VoiceBargeInConfig.BargeInSensitivity.CONSERVATIVE -> {
                hwBargeInGuardPill.visibility = View.VISIBLE
                updateHardwarePill(
                    hwBargeInGuardPill,
                    "声纹 · 防误触",
                    R.drawable.ic_voice_speaker_id,
                    0xFF0F292B.toInt(),
                    0xFF5EEAD4.toInt(),
                    0xFF10B981.toInt(),
                    "播报防打断：本人声纹保护已生效（防误触档），点击调整"
                )
            }
            st.voiceprintActive -> {
                hwBargeInGuardPill.visibility = View.VISIBLE
                updateHardwarePill(
                    hwBargeInGuardPill,
                    "声纹保护",
                    R.drawable.ic_voice_speaker_id,
                    0xFF0F2A24.toInt(),
                    0xFF34D399.toInt(),
                    0xFF10B981.toInt(),
                    "播报防打断：本人声纹保护已生效，点击调整"
                )
            }
            else -> {
                hwBargeInGuardPill.visibility = View.GONE
            }
        }

        // Non-intrusive statusLine / drivingSubStatus feedback for filtered noise, gray-zone, and
        // listening speaker ignore events (scoped cleanly so SPEAKING and LISTENING hints never clash).
        val nowMs = System.currentTimeMillis()
        var hintDelayMs = 0L
        if (st.lastGrayZoneHintAtMs > lastHandledGrayZoneAtMs && st.lastGrayZoneHintAtMs > 0L) {
            val ageMs = nowMs - st.lastGrayZoneHintAtMs
            lastHandledGrayZoneAtMs = st.lastGrayZoneHintAtMs
            lastHandledNoiseRejectAtMs = maxOf(lastHandledNoiseRejectAtMs, st.lastNoiseOrSpeakerRejectedAtMs)
            if (ageMs in 0L..5000L) {
                tempGuardHintScope = TempGuardHintScope.SPEAKING
                tempGuardHintText = "环境较吵未认出声纹，可点屏幕打断或补充声纹"
                tempGuardHintUntilMs = nowMs + 4000L
                hintDelayMs = 4050L
            }
        } else if (st.lastNoiseOrSpeakerRejectedAtMs > lastHandledNoiseRejectAtMs && st.lastNoiseOrSpeakerRejectedAtMs > 0L) {
            val ageMs = nowMs - st.lastNoiseOrSpeakerRejectedAtMs
            lastHandledNoiseRejectAtMs = st.lastNoiseOrSpeakerRejectedAtMs
            if (ageMs in 0L..3000L && nowMs >= tempGuardHintUntilMs) {
                tempGuardHintScope = TempGuardHintScope.SPEAKING
                tempGuardHintText = "已过滤非本人或噪音，继续播报"
                tempGuardHintUntilMs = nowMs + 1800L
                hintDelayMs = 1850L
            }
        }
        if (st.speakerIgnoredEventSeq > lastHandledSpeakerIgnoredSeq) {
            lastHandledSpeakerIgnoredSeq = st.speakerIgnoredEventSeq
            val ageMs = if (st.lastSpeakerIgnoredAtMs > 0L) nowMs - st.lastSpeakerIgnoredAtMs else 0L
            val inListening = st.phase == VoiceSessionService.Phase.LISTENING ||
                st.phase == VoiceSessionService.Phase.BUFFERING_SEND
            if (ageMs in 0L..3000L && inListening && !muted) {
                tempGuardHintScope = TempGuardHintScope.LISTENING
                tempGuardHintText = "已忽略旁人声音"
                tempGuardHintUntilMs = nowMs + 2000L
                hintDelayMs = 2050L
                pulseGuardPillOnce()
            }
        }
        if (hintDelayMs > 0L) {
            tempGuardHintJob?.cancel()
            tempGuardHintJob = scope.launch {
                delay(hintDelayMs)
                if (!isFinishing && !isDestroyed) {
                    val cur = latestUiState
                    if (System.currentTimeMillis() >= tempGuardHintUntilMs) {
                        tempGuardHintText = ""
                        tempGuardHintScope = TempGuardHintScope.NONE
                        statusLineText.text = cur.statusHint
                        statusLineText.setTextColor(0xFFCBD5E1.toInt())
                        if (drivingBlindMode) {
                            renderDrivingCaption(cur)
                        }
                    }
                }
            }
        }

        // 3. Link / Offline pill (hidden when healthy)
        when {
            st.offlineFallbackActive -> {
                hwLinkStatusPill.visibility = View.VISIBLE
                updateHardwarePill(
                    hwLinkStatusPill,
                    "断网 · 本地记录中",
                    R.drawable.ic_voice_offline,
                    0xFF2E2212.toInt(),
                    0xFFFBBF24.toInt(),
                    0x66FBBF24,
                    "当前断网，本地端侧听写记录中"
                )
            }
            st.sseReconnecting -> {
                hwLinkStatusPill.visibility = View.VISIBLE
                updateHardwarePill(
                    hwLinkStatusPill,
                    "重连中…",
                    R.drawable.ic_voice_offline,
                    0xFF2E2212.toInt(),
                    0xFFFBBF24.toInt(),
                    0x66FBBF24,
                    "正在自动重建语音事件连接"
                )
            }
            else -> {
                hwLinkStatusPill.visibility = View.GONE
            }
        }
    }

    private fun clearRuleChangeCardRefs() {
        ruleChangeConfirmBtn = null
        ruleChangeCancelBtn = null
        ruleChangeConfirmIdleLabel = ""
    }

    private fun syncRuleChangeCardSubmittingState(submitting: Boolean) {
        ruleChangeConfirmBtn?.apply {
            isEnabled = !submitting
            alpha = if (submitting) 0.6f else 1f
            text = if (submitting) "保存中…" else ruleChangeConfirmIdleLabel
        }
        ruleChangeCancelBtn?.apply {
            isEnabled = !submitting
            alpha = if (submitting) 0.5f else 1f
        }
    }

    private fun renderDecisionCardIfNeeded(st: VoiceSessionService.UiState) {
        val auth = st.focusState?.pendingAuthSummary
        val question = st.focusState?.pendingQuestionSummary
        val ruleChange = st.pendingRuleChange
        val slot = VoicePersonalRulesLogic.resolveDecisionCardSlot(
            hasPendingAuth = auth != null,
            hasPendingQuestion = question != null,
            hasPendingRuleChange = ruleChange != null
        )
        val key = when (slot) {
            DecisionCardSlot.AUTH -> auth?.let {
                "auth:${it.promptId}:${it.kind}:${it.voiceApprovable}:${it.title}:${it.options.size}"
            }.orEmpty()
            DecisionCardSlot.QUESTION -> question?.let {
                "q:${it.questionHash}:${it.count}:${it.isMultiSelect}:${it.firstQuestion}:${it.options.size}"
            }.orEmpty()
            DecisionCardSlot.RULE_CHANGE -> ruleChange?.let {
                "rule:${it.proposalId}:${it.op}:${it.actionHash}"
            }.orEmpty()
            DecisionCardSlot.NONE -> ""
        }
        if (key.isEmpty()) {
            dismissedDecisionKey = ""
            if (renderedDecisionKey.isNotEmpty() || decisionCardScroll.visibility == View.VISIBLE) {
                renderedDecisionKey = ""
                decisionSubmitting = false
                clearRuleChangeCardRefs()
                selectedQuestionIndices.clear()
                decisionCardContainer.removeAllViews()
                decisionCardScroll.visibility = View.GONE
                applyDrivingModeLayout(st)
            }
            return
        }
        if (key == dismissedDecisionKey) {
            if (decisionCardScroll.visibility != View.GONE) {
                decisionCardScroll.visibility = View.GONE
                applyDrivingModeLayout(st)
            }
            return
        }
        if (key == renderedDecisionKey) {
            decisionCardScroll.visibility = View.VISIBLE
            if (slot == DecisionCardSlot.RULE_CHANGE) {
                syncRuleChangeCardSubmittingState(st.ruleChangeSubmitting)
            }
            return
        }
        dismissedDecisionKey = ""
        renderedDecisionKey = key
        decisionSubmitting = false
        clearRuleChangeCardRefs()
        selectedQuestionIndices.clear()
        decisionCardContainer.removeAllViews()
        decisionCardScroll.visibility = View.VISIBLE

        when (slot) {
            DecisionCardSlot.AUTH -> {
                val curAuth = auth ?: return
                buildAuthDecisionCard(st, curAuth)
                if (lastAnnouncedDecisionKey != key) {
                    lastAnnouncedDecisionKey = key
                    val model = VoiceWave2Logic.evaluateAuthDecisionCard(curAuth)
                    val announce = if (model.showApproveButton) {
                        "收到待确认权限请求：${curAuth.title}，请点击允许或拒绝"
                    } else {
                        "收到高危安全审批：${curAuth.title}，已禁止语音审批，请切回聊天页核对"
                    }
                    decisionCardContainer.announceForAccessibility(announce)
                }
            }
            DecisionCardSlot.QUESTION -> {
                val curQuestion = question ?: return
                buildQuestionDecisionCard(st, curQuestion)
                if (lastAnnouncedDecisionKey != key) {
                    lastAnnouncedDecisionKey = key
                    decisionCardContainer.announceForAccessibility("收到会话提问：${curQuestion.firstQuestion}，请选择答案")
                }
            }
            DecisionCardSlot.RULE_CHANGE -> {
                val curRuleChange = ruleChange ?: return
                buildRuleChangeDecisionCard(st, curRuleChange)
                if (lastAnnouncedDecisionKey != key) {
                    lastAnnouncedDecisionKey = key
                    val label = ruleChangeBadgeTitle(curRuleChange)
                    val detail = curRuleChange.summary.ifBlank {
                        curRuleChange.afterContent.ifBlank { curRuleChange.beforeContent }
                    }
                    decisionCardContainer.announceForAccessibility("收到个性化规则确认：$label，$detail，请点击确认或不用了")
                }
            }
            DecisionCardSlot.NONE -> Unit
        }
        applyDrivingModeLayout(st)
    }

    private fun ruleChangeBadgeTitle(pending: VoicePendingRuleChange): String = when (pending.op.trim().lowercase(Locale.US)) {
        "add" -> "记住新规则"
        "update" -> "修改规则"
        "delete" -> "删除规则"
        "toggle" -> "切换规则状态"
        "set_behavior" -> "调整播报规则"
        else -> "确认规则变更"
    }

    private fun ruleChangeConfirmButtonLabel(pending: VoicePendingRuleChange): String = when (pending.op.trim().lowercase(Locale.US)) {
        "delete" -> "确认删除"
        "update" -> "确认修改"
        "toggle" -> if (pending.afterEnabled == false) "确认停用" else "确认启用"
        "set_behavior" -> "确认调整"
        else -> "确认记住"
    }

    private fun formatRuleBehaviorKeyLabel(key: String): String = when (key.trim().lowercase(Locale.US)) {
        "proactive_push_idle_sec" -> "主会话主动播报空闲门禁"
        "proactive_push_enabled" -> "主会话主动播报"
        else -> key.ifBlank { "播报规则" }
    }

    private fun formatRuleBehaviorValueLabel(key: String, rawValue: String): String {
        val clean = rawValue.trim()
        if (clean.isEmpty()) return "默认"
        return when (key.trim().lowercase(Locale.US)) {
            "proactive_push_idle_sec" -> {
                val sec = clean.toIntOrNull()
                when {
                    sec == null -> clean
                    sec <= 0 -> "立即播报 (0 秒)"
                    else -> "空闲 $sec 秒"
                }
            }
            "proactive_push_enabled" -> when (clean.lowercase(Locale.US)) {
                "true", "1", "on" -> "开启"
                "false", "0", "off" -> "关闭"
                else -> clean
            }
            else -> clean
        }
    }

    private fun buildRuleChangeDecisionCard(
        st: VoiceSessionService.UiState,
        pending: VoicePendingRuleChange
    ) {
        val op = pending.op.trim().lowercase(Locale.US)
        val isDelete = op == "delete"
        val badgeLabel = ruleChangeBadgeTitle(pending)
        val confirmLabel = ruleChangeConfirmButtonLabel(pending)
        val badgeIconRes = when (op) {
            "delete" -> R.drawable.ic_delete
            "update" -> R.drawable.ic_voice_edit
            "toggle" -> R.drawable.ic_check
            "set_behavior" -> R.drawable.ic_voice_settings
            else -> R.drawable.ic_fed_shield
        }
        val badgeFg = if (isDelete) 0xFFFCA5A5.toInt() else 0xFF93C5FD.toInt()
        val badgeBg = if (isDelete) 0xFF3B151B.toInt() else 0xFF182844.toInt()
        val cardBg = if (isDelete) 0xFF1E1318.toInt() else 0xFF131D30.toInt()
        val cardStroke = if (isDelete) 0xFFEF4444.toInt() else 0xFF3B82F6.toInt()
        val confirmBg = if (isDelete) 0xFFDC2626.toInt() else 0xFF2563EB.toInt()

        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = pillBg(cardBg, dp(18).toFloat(), strokeColor = cardStroke)
            setPadding(dp(16), dp(14), dp(16), dp(16))
        }

        // Top badge row (operation type + optional category pill, zero bare emoji)
        val badgeRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val badge = TextView(this).apply {
            text = badgeLabel
            textSize = 12f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(badgeFg)
            background = pillBg(badgeBg, dp(12).toFloat())
            setPadding(dp(10), dp(5), dp(10), dp(5))
            val icon = ContextCompat.getDrawable(this@VoiceCallActivity, badgeIconRes)?.mutate()
            icon?.setTint(badgeFg)
            icon?.setBounds(0, 0, dp(15), dp(15))
            setCompoundDrawablesRelative(icon, null, null, null)
            compoundDrawablePadding = dp(6)
        }
        badgeRow.addView(badge, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT))

        if (pending.category.isNotBlank()) {
            badgeRow.addView(
                TextView(this).apply {
                    text = pending.category
                    textSize = 11.5f
                    setTextColor(0xFFCBD5E1.toInt())
                    background = pillBg(0xFF1E293B.toInt(), dp(10).toFloat())
                    setPadding(dp(8), dp(4), dp(8), dp(4))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                },
                LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                    marginStart = dp(8)
                }
            )
        }
        card.addView(badgeRow)

        // Summary / primary content (expandable on tap)
        val headlineText = pending.summary.ifBlank {
            when (op) {
                "add" -> pending.afterContent.ifBlank { "将新增一条个性化规则" }
                "update" -> pending.afterContent.ifBlank { "将修改已有个性化规则" }
                "delete" -> pending.beforeContent.ifBlank { "将删除这条个性化规则" }
                "toggle" -> {
                    val targetState = if (pending.afterEnabled == false) "停用" else "启用"
                    val body = pending.afterContent.ifBlank { pending.beforeContent }
                    if (body.isNotBlank()) "将${targetState}规则：$body" else "将${targetState}这条个性化规则"
                }
                "set_behavior" -> {
                    val kLabel = formatRuleBehaviorKeyLabel(pending.behaviorKey)
                    val vLabel = formatRuleBehaviorValueLabel(pending.behaviorKey, pending.afterValue)
                    "将「$kLabel」调整为 $vLabel"
                }
                else -> pending.afterContent.ifBlank { pending.beforeContent.ifBlank { "是否确认应用这条个性化规则变更？" } }
            }
        }
        var headlineExpanded = false
        val titleTv = TextView(this).apply {
            text = headlineText
            textSize = 16f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(0xFFF8FAFC.toInt())
            maxLines = 3
            ellipsize = TextUtils.TruncateAt.END
            setLineSpacing(0f, 1.32f)
            setPadding(0, dp(10), 0, dp(10))
            setOnClickListener {
                headlineExpanded = !headlineExpanded
                maxLines = if (headlineExpanded) 20 else 3
            }
        }
        card.addView(titleTv)

        // Structured detail / before -> after diff box
        val detailBoxBg = if (isDelete) 0xFF2A1217.toInt() else 0xFF1C2940.toInt()
        val detailBoxStroke = if (isDelete) 0x66F87171 else 0xFF2D405E.toInt()
        val detailContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = pillBg(detailBoxBg, dp(12).toFloat(), strokeColor = detailBoxStroke)
            setPadding(dp(12), dp(10), dp(12), dp(10))
        }
        var hasDetailContent = false

        when (op) {
            "add" -> {
                val content = pending.afterContent.trim()
                if (content.isNotEmpty() && content != headlineText.trim()) {
                    detailContainer.addView(TextView(this).apply {
                        text = content
                        textSize = 14f
                        setTextColor(0xFFF8FAFC.toInt())
                        setLineSpacing(0f, 1.32f)
                    })
                    hasDetailContent = true
                }
            }
            "update" -> {
                val before = pending.beforeContent.trim()
                val after = pending.afterContent.trim()
                if (before.isNotEmpty()) {
                    detailContainer.addView(TextView(this).apply {
                        text = "原规则：$before"
                        textSize = 13f
                        setTextColor(0xFF94A3B8.toInt())
                        setLineSpacing(0f, 1.28f)
                    })
                    hasDetailContent = true
                }
                if (after.isNotEmpty()) {
                    detailContainer.addView(TextView(this).apply {
                        text = "修改后：$after"
                        textSize = 14f
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(0xFFF8FAFC.toInt())
                        setLineSpacing(0f, 1.32f)
                        if (before.isNotEmpty()) setPadding(0, dp(6), 0, 0)
                    })
                    hasDetailContent = true
                }
            }
            "delete" -> {
                val target = pending.beforeContent.trim().ifEmpty { pending.afterContent.trim() }
                if (target.isNotEmpty() && target != headlineText.trim()) {
                    detailContainer.addView(TextView(this).apply {
                        text = "将删除：$target"
                        textSize = 13.5f
                        setTextColor(0xFFFECACA.toInt())
                        setLineSpacing(0f, 1.32f)
                    })
                    hasDetailContent = true
                }
            }
            "toggle" -> {
                val body = pending.afterContent.trim().ifEmpty { pending.beforeContent.trim() }
                if (body.isNotEmpty() && body != headlineText.trim()) {
                    detailContainer.addView(TextView(this).apply {
                        text = body
                        textSize = 13.5f
                        setTextColor(0xFFF8FAFC.toInt())
                        setLineSpacing(0f, 1.3f)
                    })
                    hasDetailContent = true
                }
                val toggleStatusText = when {
                    pending.beforeEnabled != null && pending.afterEnabled != null -> {
                        val beforeLabel = if (pending.beforeEnabled) "已启用" else "已停用"
                        val afterLabel = if (pending.afterEnabled) "已启用" else "已停用"
                        "状态变更：$beforeLabel → $afterLabel"
                    }
                    pending.afterEnabled != null -> {
                        val afterLabel = if (pending.afterEnabled) "已启用" else "已停用"
                        "状态将变更为：$afterLabel"
                    }
                    pending.beforeEnabled != null -> {
                        val beforeLabel = if (pending.beforeEnabled) "已启用" else "已停用"
                        "当前状态：$beforeLabel"
                    }
                    else -> ""
                }
                if (toggleStatusText.isNotEmpty()) {
                    detailContainer.addView(TextView(this).apply {
                        text = toggleStatusText
                        textSize = 13f
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(0xFF93C5FD.toInt())
                        if (hasDetailContent) setPadding(0, dp(6), 0, 0)
                    })
                    hasDetailContent = true
                }
            }
            "set_behavior" -> {
                if (pending.behaviorKey.isNotBlank() || pending.afterValue.isNotBlank()) {
                    val kLabel = formatRuleBehaviorKeyLabel(pending.behaviorKey)
                    val afterLabel = formatRuleBehaviorValueLabel(pending.behaviorKey, pending.afterValue)
                    val changeLine = if (pending.beforeValue.isNotBlank()) {
                        val beforeLabel = formatRuleBehaviorValueLabel(pending.behaviorKey, pending.beforeValue)
                        "$beforeLabel → $afterLabel"
                    } else {
                        "调整为：$afterLabel"
                    }
                    detailContainer.addView(TextView(this).apply {
                        text = kLabel
                        textSize = 12.5f
                        setTextColor(0xFF94A3B8.toInt())
                    })
                    detailContainer.addView(TextView(this).apply {
                        text = changeLine
                        textSize = 14f
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(0xFFF8FAFC.toInt())
                        setPadding(0, dp(4), 0, 0)
                    })
                    hasDetailContent = true
                }
            }
            else -> {
                val content = pending.afterContent.trim().ifEmpty { pending.beforeContent.trim() }
                if (content.isNotEmpty() && content != headlineText.trim()) {
                    detailContainer.addView(TextView(this).apply {
                        text = content
                        textSize = 14f
                        setTextColor(0xFFF8FAFC.toInt())
                        setLineSpacing(0f, 1.32f)
                    })
                    hasDetailContent = true
                }
            }
        }
        if (hasDetailContent) {
            card.addView(
                detailContainer,
                LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = dp(10)
                }
            )
        }

        // Subtle voice confirmation hint
        card.addView(
            TextView(this).apply {
                text = "可直接点下方大按钮，或口头说「确认 / 不用了」"
                textSize = 12f
                setTextColor(0xFF94A3B8.toInt())
                setPadding(0, 0, 0, dp(12))
            }
        )

        // Bottom 64dp blind-op dual action buttons
        val btnRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val cancelBtn = createRuleBlindOpButton(
            label = "不用了",
            bgColor = 0xFF1E293B.toInt(),
            textColor = 0xFFE2E8F0.toInt(),
            strokeColor = 0xFF475569.toInt()
        ) { anchor ->
            if (latestUiState.ruleChangeSubmitting) return@createRuleBlindOpButton
            anchor.performHapticFeedback(HapticFeedbackConstants.KEYBOARD_TAP)
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_CANCEL_RULE_CHANGE) {
                putExtra(VoiceSessionService.EXTRA_RULE_CHANGE_ID, pending.proposalId)
            }
        }
        val confirmBtn = createRuleBlindOpButton(
            label = confirmLabel,
            bgColor = confirmBg,
            textColor = Color.WHITE
        ) { anchor ->
            if (latestUiState.ruleChangeSubmitting) return@createRuleBlindOpButton
            val feedback = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                HapticFeedbackConstants.CONFIRM
            } else {
                HapticFeedbackConstants.KEYBOARD_TAP
            }
            anchor.performHapticFeedback(feedback)
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_CONFIRM_RULE_CHANGE) {
                putExtra(VoiceSessionService.EXTRA_RULE_CHANGE_ID, pending.proposalId)
            }
        }
        ruleChangeCancelBtn = cancelBtn
        ruleChangeConfirmBtn = confirmBtn
        ruleChangeConfirmIdleLabel = confirmLabel
        syncRuleChangeCardSubmittingState(st.ruleChangeSubmitting)

        btnRow.addView(
            cancelBtn,
            LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = dp(12)
            }
        )
        btnRow.addView(
            confirmBtn,
            LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1.2f)
        )
        card.addView(btnRow)
        decisionCardContainer.addView(card)
    }

    private fun createRuleBlindOpButton(
        label: String,
        bgColor: Int,
        textColor: Int,
        strokeColor: Int = 0,
        onClick: (View) -> Unit
    ): TextView = TextView(this).apply {
        text = label
        textSize = 15.5f
        setTypeface(typeface, Typeface.BOLD)
        setTextColor(textColor)
        gravity = Gravity.CENTER
        maxLines = 1
        ellipsize = TextUtils.TruncateAt.END
        minimumHeight = dp(64)
        isClickable = true
        isFocusable = true
        contentDescription = label
        val ripple = pillRippleBg(bgColor, dp(14).toFloat(), strokeColor = strokeColor)
        background = InsetDrawable(ripple, 0, dp(2), 0, dp(2))
        // Always setPadding AFTER background = InsetDrawable(...) so padding is never clobbered.
        setPadding(dp(12), dp(14), dp(12), dp(14))
        setOnClickListener { onClick(it) }
    }

    private fun buildAuthDecisionCard(st: VoiceSessionService.UiState, auth: VoicePendingAuthSummary) {
        val model = VoiceWave2Logic.evaluateAuthDecisionCard(auth)
        val blocked = !model.showApproveButton

        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = pillBg(
                if (blocked) 0xFF1E1318.toInt() else 0xFF1B1914.toInt(),
                dp(18).toFloat(),
                strokeColor = if (blocked) 0xFFEF4444.toInt() else 0xFFF59E0B.toInt()
            )
            setPadding(dp(16), dp(14), dp(16), dp(16))
        }

        // Badge row
        val badge = TextView(this).apply {
            text = model.badgeText
            textSize = 12f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(if (blocked) 0xFFFCA5A5.toInt() else 0xFFFBBF24.toInt())
            background = pillBg(
                if (blocked) 0xFF3B151B.toInt() else 0xFF2E2212.toInt(),
                dp(12).toFloat()
            )
            setPadding(dp(10), dp(5), dp(10), dp(5))
            val icon = ContextCompat.getDrawable(
                this@VoiceCallActivity,
                if (blocked) R.drawable.ic_voice_shield_lock else R.drawable.ic_fed_warn
            )?.mutate()
            icon?.setTint(if (blocked) 0xFFFCA5A5.toInt() else 0xFFFBBF24.toInt())
            icon?.setBounds(0, 0, dp(15), dp(15))
            setCompoundDrawablesRelative(icon, null, null, null)
            compoundDrawablePadding = dp(6)
        }
        card.addView(badge, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT))

        // Title (expandable on tap)
        var titleExpanded = false
        val titleTv = TextView(this).apply {
            text = auth.title.ifBlank { "电脑端正在等待你的安全确认" }
            textSize = 16f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(0xFFF8FAFC.toInt())
            maxLines = 3
            ellipsize = TextUtils.TruncateAt.END
            setLineSpacing(0f, 1.32f)
            setPadding(0, dp(10), 0, dp(10))
            setOnClickListener {
                titleExpanded = !titleExpanded
                maxLines = if (titleExpanded) 20 else 3
            }
        }
        card.addView(titleTv)

        if (blocked) {
            // Fail-Closed warning strip — NEVER render approve button!
            card.addView(
                TextView(this).apply {
                    text = model.warningBannerText
                    textSize = 13f
                    setTextColor(0xFFFECACA.toInt())
                    setLineSpacing(0f, 1.32f)
                    background = pillBg(0xFF2A1217.toInt(), dp(12).toFloat(), strokeColor = 0x66F87171)
                    setPadding(dp(12), dp(10), dp(12), dp(10))
                },
                LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = dp(14)
                }
            )
            val btnRow = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
            if (model.rejectOptionKey.isNotBlank()) {
                val rejectBtn = createBlindOpButton(model.rejectOptionLabel, 0xFFB91C1C.toInt(), Color.WHITE) {
                    submitAuthDecision(st, auth.promptId, model.rejectOptionKey, it)
                }
                btnRow.addView(rejectBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = dp(12)
                })
            }
            val backToChatBtn = createBlindOpButton("切回聊天页查看", 0xFF1D4ED8.toInt(), Color.WHITE) {
                finish()
            }
            btnRow.addView(backToChatBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1.2f))
            card.addView(btnRow)
        } else {
            val btnRow = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
            if (model.rejectOptionKey.isNotBlank()) {
                val rejectBtn = createBlindOpButton(model.rejectOptionLabel, 0xFFB91C1C.toInt(), Color.WHITE) {
                    submitAuthDecision(st, auth.promptId, model.rejectOptionKey, it)
                }
                btnRow.addView(rejectBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = dp(12)
                })
            }
            val approveBtn = createBlindOpButton(model.approveOptionLabel, 0xFF047857.toInt(), Color.WHITE) {
                val feedback = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                    HapticFeedbackConstants.CONFIRM
                } else {
                    HapticFeedbackConstants.KEYBOARD_TAP
                }
                it.performHapticFeedback(feedback)
                submitAuthDecision(st, auth.promptId, model.approveOptionKey, it)
            }
            btnRow.addView(approveBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
            card.addView(btnRow)
        }

        decisionCardContainer.addView(card)
    }

    private fun setDecisionCardControlsEnabled(root: View, enabled: Boolean) {
        if (root.isClickable) {
            root.isEnabled = enabled
            root.alpha = if (enabled) 1f else 0.55f
        }
        if (root is android.view.ViewGroup) {
            for (i in 0 until root.childCount) {
                setDecisionCardControlsEnabled(root.getChildAt(i), enabled)
            }
        }
    }

    private fun submitAuthDecision(st: VoiceSessionService.UiState, promptId: String, optionKey: String, anchor: View) {
        if (decisionSubmitting || optionKey.isBlank()) return
        decisionSubmitting = true
        val submittedKey = renderedDecisionKey
        val origLabel = (anchor as? TextView)?.text?.toString()
        setDecisionCardControlsEnabled(decisionCardContainer, false)
        if (anchor is TextView) anchor.text = "提交中…"
        val app = AgyChatApp.instance
        val tag = HostTag(app.getActiveHostId(), app.currentHostEpoch())
        val reqPid = st.focusWtPid
        val reqCid = st.focusConvId
        decisionSubmitJob?.cancel()
        decisionSubmitJob = scope.launch {
            val res = withContext(Dispatchers.IO) {
                runCatching {
                    app.api.submitAuthPrompt(
                        promptId = promptId,
                        wtPid = reqPid,
                        manualMode = false,
                        confirmEchoOn = false,
                        values = mapOf("option_key" to optionKey),
                        hostTag = tag
                    )
                }
            }
            if (isFinishing || isDestroyed ||
                latestUiState.focusWtPid != reqPid ||
                latestUiState.focusConvId != reqCid ||
                AgyChatApp.instance.currentHostEpoch() != tag.epoch
            ) {
                decisionSubmitting = false
                return@launch
            }
            decisionSubmitting = false
            res.onSuccess { authRes ->
                if (authRes.ok) {
                    Toast.makeText(this@VoiceCallActivity, "已提交确认结果", Toast.LENGTH_SHORT).show()
                    dismissedDecisionKey = submittedKey
                    decisionCardContainer.removeAllViews()
                    decisionCardScroll.visibility = View.GONE
                    applyDrivingModeLayout(latestUiState)
                } else {
                    setDecisionCardControlsEnabled(decisionCardContainer, true)
                    if (anchor is TextView && origLabel != null) anchor.text = origLabel
                    Toast.makeText(this@VoiceCallActivity, "确认已变更或提交失败：${authRes.error.ifBlank { authRes.code }}", Toast.LENGTH_SHORT).show()
                }
            }.onFailure { err ->
                setDecisionCardControlsEnabled(decisionCardContainer, true)
                if (anchor is TextView && origLabel != null) anchor.text = origLabel
                Toast.makeText(this@VoiceCallActivity, "提交失败：${err.message ?: "网络异常"}", Toast.LENGTH_SHORT).show()
            }
        }
    }

    private fun buildQuestionDecisionCard(st: VoiceSessionService.UiState, q: VoicePendingQuestionSummary) {
        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = pillBg(0xFF131D30.toInt(), dp(18).toFloat(), strokeColor = 0xFF28436B.toInt())
            setPadding(dp(16), dp(14), dp(16), dp(16))
        }

        val headerRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val modeLabel = buildString {
            append(if (q.isMultiSelect) "多选" else "单选")
            if (q.count > 1) append(" · 第 1 / ${q.count} 题")
        }
        headerRow.addView(
            TextView(this).apply {
                text = modeLabel
                textSize = 12f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(0xFF93C5FD.toInt())
                background = pillBg(0xFF182844.toInt(), dp(10).toFloat())
                setPadding(dp(10), dp(4), dp(10), dp(4))
            }
        )
        headerRow.addView(View(this), LinearLayout.LayoutParams(0, 1, 1f))
        if (q.count > 1) {
            val viewAllLink = createActionChip("查看全部", 0xFF1E293B.toInt(), 0xFFCBD5E1.toInt(), minHeightDp = 44) {
                finish()
            }
            headerRow.addView(viewAllLink)
        }
        card.addView(headerRow)
        if (q.count > 1) {
            card.addView(
                TextView(this).apply {
                    text = "共 ${q.count} 题，可逐题作答或切回聊天页查看全部"
                    textSize = 12f
                    setTextColor(0xFF94A3B8.toInt())
                    setPadding(0, dp(6), 0, 0)
                }
            )
        }

        card.addView(
            TextView(this).apply {
                text = q.firstQuestion.ifBlank { "请选择一项回答" }
                textSize = 16f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(0xFFF8FAFC.toInt())
                maxLines = 3
                ellipsize = TextUtils.TruncateAt.END
                setLineSpacing(0f, 1.32f)
                setPadding(0, dp(10), 0, dp(12))
            }
        )

        var multiSubmitBtn: TextView? = null
        val optionRows = ArrayList<Pair<Int, LinearLayout>>()
        for ((idx, optText) in q.options.withIndex()) {
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                minimumHeight = dp(64)
                background = pillRippleBg(0xFF1C2940.toInt(), dp(14).toFloat(), strokeColor = 0xFF2D405E.toInt())
                setPadding(dp(14), dp(12), dp(14), dp(12))
                isClickable = true
                isFocusable = true
                contentDescription = "选项 ${idx + 1}：$optText"
            }
            val numCircle = TextView(this).apply {
                text = "${idx + 1}"
                textSize = 14f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(0xFFF8FAFC.toInt())
                gravity = Gravity.CENTER
                background = pillBg(0xFF2563EB.toInt(), dp(14).toFloat())
            }
            val optTv = TextView(this).apply {
                text = optText
                textSize = 15f
                setTextColor(0xFFF8FAFC.toInt())
                maxLines = 2
                ellipsize = TextUtils.TruncateAt.END
                setLineSpacing(0f, 1.24f)
            }
            row.addView(numCircle, LinearLayout.LayoutParams(dp(28), dp(28)).apply { marginEnd = dp(12) })
            row.addView(optTv, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
            row.setOnClickListener {
                it.performHapticFeedback(HapticFeedbackConstants.KEYBOARD_TAP)
                if (!q.isMultiSelect) {
                    row.background = pillRippleBg(0xFF1D4ED8.toInt(), dp(14).toFloat())
                    submitQuestionDecision(st, q, listOf(idx), row)
                } else {
                    if (selectedQuestionIndices.contains(idx)) {
                        selectedQuestionIndices.remove(idx)
                        row.background = pillRippleBg(0xFF1C2940.toInt(), dp(14).toFloat(), strokeColor = 0xFF2D405E.toInt())
                    } else {
                        selectedQuestionIndices.add(idx)
                        row.background = pillRippleBg(0xFF1D4ED8.toInt(), dp(14).toFloat(), strokeColor = 0xFF60A5FA.toInt())
                    }
                    val count = selectedQuestionIndices.size
                    multiSubmitBtn?.apply {
                        text = if (count > 0) "提交已选（$count 项）" else "请先选择选项"
                        isEnabled = count > 0
                        alpha = if (count > 0) 1f else 0.55f
                    }
                }
            }
            optionRows.add(idx to row)
            card.addView(
                row,
                LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = dp(10)
                }
            )
        }

        if (q.isMultiSelect) {
            val submitBtn = createBlindOpButton("请先选择选项", 0xFF047857.toInt(), Color.WHITE) {
                if (selectedQuestionIndices.isNotEmpty()) {
                    submitQuestionDecision(st, q, selectedQuestionIndices.sorted(), it)
                }
            }.apply {
                isEnabled = false
                alpha = 0.55f
            }
            multiSubmitBtn = submitBtn
            card.addView(
                submitBtn,
                LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = dp(4)
                    bottomMargin = dp(8)
                }
            )
        }

        val voiceSupplementBtn = createActionChip("也可以直接口述补充回答", 0xFF1E293B.toInt(), 0xFFCBD5E1.toInt(), minHeightDp = 48) {
            Toast.makeText(this, "直接说「选第 1 个」或口述补充内容即可", Toast.LENGTH_SHORT).show()
        }
        card.addView(
            voiceSupplementBtn,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                topMargin = dp(2)
            }
        )
        decisionCardContainer.addView(card)
    }

    private fun submitQuestionDecision(
        st: VoiceSessionService.UiState,
        q: VoicePendingQuestionSummary,
        indices: List<Int>,
        anchor: View
    ) {
        if (decisionSubmitting || indices.isEmpty()) return
        decisionSubmitting = true
        val submittedKey = renderedDecisionKey
        val origLabel = (anchor as? TextView)?.text?.toString()
        setDecisionCardControlsEnabled(decisionCardContainer, false)
        if (anchor is TextView) anchor.text = "提交中…"
        val app = AgyChatApp.instance
        val tag = HostTag(app.getActiveHostId(), app.currentHostEpoch())
        val reqPid = st.focusWtPid
        val reqCid = st.focusConvId
        decisionSubmitJob?.cancel()
        decisionSubmitJob = scope.launch {
            val res = withContext(Dispatchers.IO) {
                runCatching {
                    app.api.submitQuestionAnswers(
                        wtPid = reqPid,
                        conversationId = reqCid,
                        answers = listOf(AgyAnswerItem(selectedIndices = indices, useOther = false, otherText = "")),
                        hostTag = tag,
                        questionHash = q.questionHash
                    )
                }
            }
            if (isFinishing || isDestroyed ||
                latestUiState.focusWtPid != reqPid ||
                latestUiState.focusConvId != reqCid ||
                AgyChatApp.instance.currentHostEpoch() != tag.epoch
            ) {
                decisionSubmitting = false
                return@launch
            }
            decisionSubmitting = false
            res.onSuccess {
                val okMsg = if (q.count > 1) {
                    "已提交第 1/${q.count} 题，可继续逐题作答或切回聊天页查看全部"
                } else {
                    "已提交回答"
                }
                Toast.makeText(this@VoiceCallActivity, okMsg, Toast.LENGTH_SHORT).show()
                dismissedDecisionKey = submittedKey
                selectedQuestionIndices.clear()
                decisionCardContainer.removeAllViews()
                decisionCardScroll.visibility = View.GONE
                applyDrivingModeLayout(latestUiState)
            }.onFailure { err ->
                setDecisionCardControlsEnabled(decisionCardContainer, true)
                if (anchor is TextView && origLabel != null) anchor.text = origLabel
                if (!q.isMultiSelect && anchor is LinearLayout) {
                    anchor.background = pillRippleBg(0xFF1C2940.toInt(), dp(14).toFloat(), strokeColor = 0xFF2D405E.toInt())
                }
                val msg = err.message.orEmpty()
                if (msg.contains("question_expired", ignoreCase = true) || msg.contains("409")) {
                    dismissedDecisionKey = submittedKey
                    decisionCardContainer.removeAllViews()
                    decisionCardScroll.visibility = View.GONE
                    applyDrivingModeLayout(latestUiState)
                    Toast.makeText(this@VoiceCallActivity, "题目已更新，请等待最新状态", Toast.LENGTH_SHORT).show()
                } else {
                    Toast.makeText(this@VoiceCallActivity, "提交回答失败：${msg.ifBlank { "网络异常" }}", Toast.LENGTH_SHORT).show()
                }
            }
        }
    }

    private fun applyResponsiveOrbSizing() {
        val totalH = if (rootLayout.height > 0) rootLayout.height else resources.displayMetrics.heightPixels
        val availH = (totalH - lastInsetsTop - lastInsetsBottom).coerceAtLeast(0)
        val isLandscape = resources.configuration.orientation == Configuration.ORIENTATION_LANDSCAPE
        val compact = isLandscape || availH < dp(520)
        if (compactOrbApplied == compact) return
        compactOrbApplied = compact

        val stackPx = dp(if (compact) 64 else 96)
        val glowPx = dp(if (compact) 60 else 92)
        val innerPx = dp(if (compact) 46 else 64)
        val sideBtnPx = dp(if (compact) 52 else 62)
        val mainBtnPx = dp(if (compact) 58 else 72)

        orbContainer.setPadding(0, dp(if (compact) 0 else 2), 0, dp(if (compact) 2 else 6))
        orbStack.layoutParams = (orbStack.layoutParams as LinearLayout.LayoutParams).apply {
            width = stackPx
            height = stackPx
        }
        orbOuterGlow.layoutParams = (orbOuterGlow.layoutParams as FrameLayout.LayoutParams).apply {
            width = glowPx
            height = glowPx
        }
        orbInnerCircle.layoutParams = (orbInnerCircle.layoutParams as FrameLayout.LayoutParams).apply {
            width = innerPx
            height = innerPx
        }
        orbCenterText.textSize = if (compact) 13f else 16f

        micBtnCircle.layoutParams = (micBtnCircle.layoutParams as LinearLayout.LayoutParams).apply {
            width = sideBtnPx
            height = sideBtnPx
        }
        hangupBtnCircle.layoutParams = (hangupBtnCircle.layoutParams as LinearLayout.LayoutParams).apply {
            width = mainBtnPx
            height = mainBtnPx
        }
        speakerBtnCircle.layoutParams = (speakerBtnCircle.layoutParams as LinearLayout.LayoutParams).apply {
            width = sideBtnPx
            height = sideBtnPx
        }
        baseBottomDockBottomPad = dp(if (compact) 10 else 24)
        bottomDock.setPadding(
            bottomDock.paddingLeft,
            bottomDock.paddingTop,
            bottomDock.paddingRight,
            baseBottomDockBottomPad + lastInsetsBottom
        )
    }

    private fun startCallTimerTicker() {
        timerTickerJob?.cancel()
        timerTickerJob = scope.launch {
            while (isActive) {
                val st = VoiceSessionService.state.value
                if (st.running && st.startedAtMs > 0L) {
                    val elapsedSec = ((System.currentTimeMillis() - st.startedAtMs) / 1000L).coerceAtLeast(0L)
                    val mm = elapsedSec / 60L
                    val ss = elapsedSec % 60L
                    val muted = st.micMuted || st.phase == VoiceSessionService.Phase.PAUSED
                    val phaseTag = when (st.phase) {
                        VoiceSessionService.Phase.INITIALIZING -> "连接中"
                        VoiceSessionService.Phase.LISTENING -> if (muted) "麦已静音" else "聆听中"
                        VoiceSessionService.Phase.BUFFERING_SEND -> if (muted) "麦已静音" else "即将发送"
                        VoiceSessionService.Phase.THINKING -> if (muted) "思考中·麦静音" else "思考中"
                        VoiceSessionService.Phase.SPEAKING -> if (muted) "讲话中·麦静音" else "讲话中"
                        VoiceSessionService.Phase.PAUSED -> "麦已静音"
                        VoiceSessionService.Phase.HANGING_UP -> "正在挂断"
                        VoiceSessionService.Phase.ERROR -> "异常"
                        VoiceSessionService.Phase.IDLE -> "已挂断"
                    }
                    callTimerText.text = String.format(Locale.US, "%s · %02d:%02d", phaseTag, mm, ss)
                } else {
                    callTimerText.text = when {
                        micPermissionDenied -> "需要麦克风权限"
                        st.phase == VoiceSessionService.Phase.ERROR -> "连接异常"
                        else -> "未在通话"
                    }
                }
                delay(1000L)
            }
        }
    }

    private fun updateOrbAnimation(phase: VoiceSessionService.Phase) {
        if (lastOrbPhase == phase) return
        lastOrbPhase = phase
        orbAnimator?.cancel()
        orbAnimator = null
        orbOuterGlow.scaleX = 1f
        orbOuterGlow.scaleY = 1f
        orbOuterGlow.alpha = 1f

        val (innerTop, innerBottom, glowStart, durationMs, scaleTo) = when (phase) {
            VoiceSessionService.Phase.LISTENING, VoiceSessionService.Phase.BUFFERING_SEND ->
                OrbStyle(0xFF10B981.toInt(), 0xFF059669.toInt(), 0x5510B981, 1600L, 1.18f)
            VoiceSessionService.Phase.THINKING ->
                OrbStyle(0xFF6366F1.toInt(), 0xFF4F46E5.toInt(), 0x55818CF8, 900L, 1.24f)
            VoiceSessionService.Phase.SPEAKING ->
                OrbStyle(0xFF0EA5E9.toInt(), 0xFF2563EB.toInt(), 0x6638BDF8, 650L, 1.28f)
            VoiceSessionService.Phase.PAUSED, VoiceSessionService.Phase.IDLE ->
                OrbStyle(0xFF475569.toInt(), 0xFF334155.toInt(), 0x22475569, 0L, 1.0f)
            VoiceSessionService.Phase.HANGING_UP ->
                OrbStyle(0xFF64748B.toInt(), 0xFF334155.toInt(), 0x3364748B, 0L, 1.0f)
            VoiceSessionService.Phase.ERROR ->
                OrbStyle(0xFFDC2626.toInt(), 0xFF991B1B.toInt(), 0x44EF4444, 0L, 1.0f)
            VoiceSessionService.Phase.INITIALIZING ->
                OrbStyle(0xFF3B82F6.toInt(), 0xFF1D4ED8.toInt(), 0x443B82F6, 1200L, 1.15f)
        }
        orbInnerCircle.background = circleGradient(innerTop, innerBottom)
        orbOuterGlow.background = circleGradient(glowStart, 0x00000000)
        if (durationMs > 0L) {
            orbAnimator = ObjectAnimator.ofPropertyValuesHolder(
                orbOuterGlow,
                PropertyValuesHolder.ofFloat(View.SCALE_X, 0.94f, scaleTo),
                PropertyValuesHolder.ofFloat(View.SCALE_Y, 0.94f, scaleTo),
                PropertyValuesHolder.ofFloat(View.ALPHA, 0.45f, 0.95f)
            ).apply {
                duration = durationMs
                repeatCount = ValueAnimator.INFINITE
                repeatMode = ValueAnimator.REVERSE
                interpolator = AccelerateDecelerateInterpolator()
                start()
            }
        }
    }

    private data class OrbStyle(
        val innerTop: Int,
        val innerBottom: Int,
        val glowStart: Int,
        val durationMs: Long,
        val scaleTo: Float
    )

    private fun observeServiceState() {
        scope.launch {
            VoiceSessionService.state.collectLatest { st ->
                latestUiState = st
                val activeName = st.assistantName.ifBlank { VoiceModelPluginStore.getAssistantName(this@VoiceCallActivity) }
                headerTitleText.text = activeName
                orbCenterText.text = activeName.take(4)
                if (st.ttsVoiceLabel.isNotBlank()) {
                    voicePickerPill.text = "${st.ttsVoiceLabel} ▾\uFE0E"
                    voicePickerPill.contentDescription = "切换播报音色，当前${st.ttsVoiceLabel}"
                }

                if (st.running && micPermissionDenied) {
                    micPermissionDenied = false
                    permissionDeniedCard.visibility = View.GONE
                }

                if (st.focusWtPid > 0L) {
                    focusSessionBadge.visibility = View.VISIBLE
                    val pres = VoiceFocusStateHelper.formatBadge(
                        focusTitle = st.focusTitle,
                        focusWtPid = st.focusWtPid,
                        state = st.focusState
                    )
                    if (lastFocusBadgeLevel != pres.level) {
                        applyFocusBadgeStyle(pres.level)
                        lastFocusBadgeLevel = pres.level
                    }
                    if (focusSessionBadge.text?.toString() != pres.text) {
                        focusSessionBadge.text = pres.text
                    }
                    if (focusSessionBadge.contentDescription?.toString() != pres.contentDescription) {
                        focusSessionBadge.contentDescription = pres.contentDescription
                    }
                } else {
                    focusSessionBadge.visibility = View.GONE
                    lastFocusBadgeLevel = null
                }

                renderHardwareStatusPills(st)

                val muted = st.micMuted || st.phase == VoiceSessionService.Phase.PAUSED
                if (micPermissionDenied && !st.running) {
                    renderMicPermissionDeniedState()
                } else {
                    val orbPhase = if (muted && (st.phase == VoiceSessionService.Phase.LISTENING || st.phase == VoiceSessionService.Phase.BUFFERING_SEND)) {
                        VoiceSessionService.Phase.PAUSED
                    } else {
                        st.phase
                    }
                    updateOrbAnimation(orbPhase)
                    val guardHintActive = isTempGuardHintVisible(st, System.currentTimeMillis())
                    statusLineText.text = if (guardHintActive) tempGuardHintText else st.statusHint
                    statusLineText.setTextColor(
                        if (guardHintActive && tempGuardHintScope == TempGuardHintScope.LISTENING) {
                            0xFF94A3B8.toInt()
                        } else {
                            0xFFCBD5E1.toInt()
                        }
                    )
                    orbStack.contentDescription = if (st.running) {
                        "语音通话球，点击立即发送当前语音"
                    } else {
                        "语音通话球，点击重新开始通话"
                    }
                }
                renderAntiLockoutCardIfNeeded(st)
                mutedSpeechBanner.visibility = if (st.micMuted && st.mutedSpeechHintVisible) View.VISIBLE else View.GONE

                if (!st.draftUndoAvailable) {
                    dismissedUndoBanner = false
                }
                draftUndoBanner.visibility = if (st.draftUndoAvailable && !dismissedUndoBanner && st.pendingDispatch == null) {
                    View.VISIBLE
                } else {
                    View.GONE
                }

                // Live caption + anti-early-send bar
                liveCaptionText.hint = if (muted) {
                    "麦克风已静音（仍会播报新消息）"
                } else {
                    "直接开口说话，停顿思考不会打断..."
                }
                liveCaptionText.text = st.livePartialText
                commitBufferBar.progress = (st.commitBufferProgress * 100f).toInt().coerceIn(0, 100)
                val showRetry = st.lastFailedTurnText.isNotBlank()
                retryFailedPill.visibility = if (showRetry) View.VISIBLE else View.GONE

                val showInterrupt = when {
                    st.phase == VoiceSessionService.Phase.SPEAKING || st.phase == VoiceSessionService.Phase.THINKING -> {
                        quickInterruptPill.text = if (muted) "停止播报" else "点击打断"
                        true
                    }
                    st.livePartialText.isNotBlank() && !muted -> {
                        quickInterruptPill.text = "立即发送"
                        true
                    }
                    else -> false
                }
                quickInterruptPill.visibility = if (showInterrupt) View.VISIBLE else View.GONE
                ctxRow.visibility = if (!drivingBlindMode && (showRetry || showInterrupt)) View.VISIBLE else View.GONE

                // Bottom 3-button visual states
                val micCircleColor: Int
                val micIsLightFill: Boolean
                when {
                    muted -> {
                        micCircleColor = Color.WHITE
                        micIsLightFill = true
                    }
                    st.audioInputRoute == VoiceSessionService.AudioInputRoute.BLUETOOTH -> {
                        micCircleColor = 0xFF38BDF8.toInt()
                        micIsLightFill = true
                    }
                    st.audioInputRoute == VoiceSessionService.AudioInputRoute.WIRED -> {
                        micCircleColor = 0xFF14B8A6.toInt()
                        micIsLightFill = true
                    }
                    else -> {
                        micCircleColor = 0x29FFFFFF
                        micIsLightFill = false
                    }
                }
                micBtnCircle.background = circleRippleBg(
                    micCircleColor,
                    if (micIsLightFill) 0x330F172A else 0x44FFFFFF
                )
                micBtnIcon.setImageResource(if (muted) R.drawable.ic_call_mic_off else R.drawable.ic_call_mic_on)
                micBtnIcon.setColorFilter(if (micIsLightFill) darkIconTint else lightIconTint)
                micBtnLabel.text = when {
                    muted -> "麦已静音"
                    st.audioInputRoute == VoiceSessionService.AudioInputRoute.BLUETOOTH -> "蓝牙耳机麦"
                    st.audioInputRoute == VoiceSessionService.AudioInputRoute.WIRED -> "有线耳机麦"
                    else -> "麦克风已开"
                }
                micBtnCircle.contentDescription = if (muted) {
                    "当前${micBtnLabel.text}，点击恢复麦克风收音，长按切换音频路由"
                } else {
                    "当前${micBtnLabel.text}，点击静音麦克风，长按切换音频路由"
                }

                if (!st.running) {
                    hangupBtnCircle.background = circleRippleBg(0xFF047857.toInt(), 0x44FFFFFF)
                    hangupBtnIcon.setColorFilter(lightIconTint)
                    hangupBtnLabel.text = if (micPermissionDenied) "重新授权" else "重拨"
                    hangupBtnCircle.contentDescription = if (micPermissionDenied) "重新请求麦克风权限并开始通话" else "重新发起语音通话"
                } else {
                    hangupBtnCircle.background = circleRippleBg(0xFFDC2626.toInt(), 0x44FFFFFF)
                    hangupBtnIcon.setColorFilter(lightIconTint)
                    hangupBtnLabel.text = "挂断"
                    hangupBtnCircle.contentDescription = "挂断语音通话"
                }

                when (st.audioOutputRoute) {
                    VoiceSessionService.AudioOutputRoute.BLUETOOTH -> {
                        speakerBtnCircle.background = circleRippleBg(0xFF38BDF8.toInt(), 0x330F172A)
                        speakerBtnIcon.setImageResource(R.drawable.ic_call_speaker_on)
                        speakerBtnIcon.setColorFilter(darkIconTint)
                        speakerBtnLabel.text = if (st.bluetoothA2dpMode) "蓝牙听播" else "蓝牙耳机"
                    }
                    VoiceSessionService.AudioOutputRoute.WIRED -> {
                        speakerBtnCircle.background = circleRippleBg(0xFF14B8A6.toInt(), 0x330F172A)
                        speakerBtnIcon.setImageResource(R.drawable.ic_call_speaker_on)
                        speakerBtnIcon.setColorFilter(darkIconTint)
                        speakerBtnLabel.text = "有线耳机"
                    }
                    VoiceSessionService.AudioOutputRoute.SPEAKER -> {
                        speakerBtnCircle.background = circleRippleBg(Color.WHITE, 0x330F172A)
                        speakerBtnIcon.setImageResource(R.drawable.ic_call_speaker_on)
                        speakerBtnIcon.setColorFilter(darkIconTint)
                        speakerBtnLabel.text = "扬声器已开"
                    }
                    VoiceSessionService.AudioOutputRoute.EARPIECE -> {
                        speakerBtnCircle.background = circleRippleBg(0x29FFFFFF, 0x44FFFFFF)
                        speakerBtnIcon.setImageResource(R.drawable.ic_call_earpiece)
                        speakerBtnIcon.setColorFilter(lightIconTint)
                        speakerBtnLabel.text = "听筒"
                    }
                }
                speakerBtnCircle.contentDescription = "当前${speakerBtnLabel.text}，点击切换扬声器或音频路由，长按打开音频路由选择"

                // Pending dispatch confirmation card (zero bare emoji)
                val d = st.pendingDispatch
                if (d != null) {
                    dispatchCard.visibility = View.VISIBLE
                    val targetLabel = st.focusTitle.ifBlank { "电脑会话" }
                    val busyNote = if (d.targetState == "running" || d.targetState == "needs_review") {
                        " · 忙碌自动排队"
                    } else ""
                    dispatchTitle.text = "即将发给 $targetLabel$busyNote"
                    dispatchBody.text = d.summary.ifBlank { d.prompt.take(180) }
                    if (st.revokeCountdownMs > 0L) {
                        dispatchCountdownText.visibility = View.VISIBLE
                        dispatchCountdownText.text = "${(st.revokeCountdownMs + 999) / 1000} 秒后自动发给电脑 · 点击正文或编辑微调可暂停"
                    } else {
                        dispatchCountdownText.visibility = View.GONE
                    }
                } else {
                    dispatchCard.visibility = View.GONE
                    if (editDispatchOverlay.visibility == View.VISIBLE) {
                        closeEditDispatchOverlay()
                    }
                }

                // 64dp blind-op decision cards (Auth Approval > Multi-Choice Questions > Pending Rule Change)
                renderDecisionCardIfNeeded(st)

                // Driving blind mode layout sync
                applyDrivingModeLayout(st)

                // Clean transcript bubbles (only re-render on actual changes)
                if (st.entries != lastRenderedEntries || activeName != lastRenderedAssistantName) {
                    lastRenderedEntries = st.entries
                    lastRenderedAssistantName = activeName
                    transcriptContainer.removeAllViews()
                    if (st.entries.isEmpty()) {
                        transcriptContainer.addView(TextView(this@VoiceCallActivity).apply {
                            text = "你可以直接聊想法、问电脑上的会话进度，\n或者聊完让 $activeName 总结好发给电脑执行。"
                            textSize = 14f
                            setLineSpacing(0f, 1.4f)
                            setTextColor(0xFF94A3B8.toInt())
                            gravity = Gravity.CENTER
                            setPadding(dp(12), dp(28), dp(12), dp(12))
                        })
                    } else {
                        for (entry in st.entries) {
                            val row = LinearLayout(this@VoiceCallActivity).apply {
                                orientation = LinearLayout.HORIZONTAL
                                gravity = when (entry.role) {
                                    "user" -> Gravity.END
                                    "assistant" -> Gravity.START
                                    else -> Gravity.CENTER_HORIZONTAL
                                }
                            }
                            val bubble = TextView(this@VoiceCallActivity).apply {
                                text = entry.text
                                textSize = if (entry.role == "system") 12f else 15f
                                setLineSpacing(0f, 1.32f)
                                setTextColor(
                                    when (entry.role) {
                                        "user" -> Color.WHITE
                                        "assistant" -> 0xFFF1F5F9.toInt()
                                        else -> 0xFF94A3B8.toInt()
                                    }
                                )
                                background = when (entry.role) {
                                    "user" -> pillBg(0xCC2563EB.toInt(), dp(16).toFloat())
                                    "assistant" -> pillBg(0x1EFFFFFF, dp(16).toFloat(), strokeColor = 0x1FFFFFFF)
                                    else -> pillBg(0x1464748B, dp(12).toFloat())
                                }
                                setPadding(dp(14), dp(9), dp(14), dp(9))
                                maxWidth = (resources.displayMetrics.widthPixels * 0.78f).toInt()
                            }
                            row.addView(bubble)
                            transcriptContainer.addView(
                                row,
                                LinearLayout.LayoutParams(
                                    LinearLayout.LayoutParams.MATCH_PARENT,
                                    LinearLayout.LayoutParams.WRAP_CONTENT
                                ).apply { bottomMargin = dp(10) }
                            )
                        }
                    }
                    transcriptScroll.post { transcriptScroll.fullScroll(View.FOCUS_DOWN) }
                }
            }
        }
    }

    private fun createHardwarePill(
        text: String,
        iconRes: Int,
        fillColor: Int,
        fgColor: Int,
        onClick: () -> Unit
    ): TextView = TextView(this).apply {
        textSize = 12f
        setTypeface(typeface, Typeface.BOLD)
        gravity = Gravity.CENTER_VERTICAL
        maxLines = 1
        minHeight = dp(44)
        isClickable = true
        isFocusable = true
        updateHardwarePill(this, text, iconRes, fillColor, fgColor, 0, text)
        setOnClickListener { onClick() }
    }

    private fun updateHardwarePill(
        tv: TextView,
        text: String,
        iconRes: Int,
        fillColor: Int,
        fgColor: Int,
        strokeColor: Int,
        desc: String
    ) {
        val styleKey = "$text|$iconRes|$fillColor|$fgColor|$strokeColor|$desc"
        if (hardwarePillKeys[tv] == styleKey) return
        hardwarePillKeys[tv] = styleKey
        tv.text = text
        tv.setTextColor(fgColor)
        tv.contentDescription = desc
        val insetV = dp(4)
        tv.background = InsetDrawable(pillRippleBg(fillColor, dp(18).toFloat(), strokeColor), 0, insetV, 0, insetV)
        // Always setPadding AFTER background = InsetDrawable(...) so horizontal padding is preserved!
        tv.setPadding(dp(12), dp(8), dp(12), dp(8))
        val icon = ContextCompat.getDrawable(this, iconRes)?.mutate()
        icon?.setTint(fgColor)
        icon?.setBounds(0, 0, dp(14), dp(14))
        tv.setCompoundDrawablesRelative(icon, null, null, null)
        tv.compoundDrawablePadding = dp(6)
    }

    private fun createBlindOpButton(
        text: String,
        bgColor: Int,
        textColor: Int,
        onClick: (View) -> Unit
    ): TextView = TextView(this).apply {
        this.text = text
        textSize = 16f
        setTypeface(typeface, Typeface.BOLD)
        setTextColor(textColor)
        gravity = Gravity.CENTER
        minHeight = dp(64)
        isClickable = true
        isFocusable = true
        contentDescription = text
        background = pillRippleBg(bgColor, dp(14).toFloat())
        setPadding(dp(14), dp(14), dp(14), dp(14))
        setOnClickListener { onClick(it) }
    }

    private fun createDockColumn(): LinearLayout = LinearLayout(this).apply {
        orientation = LinearLayout.VERTICAL
        gravity = Gravity.CENTER
    }

    private fun createDockLabel(text: String): TextView = TextView(this).apply {
        this.text = text
        textSize = 11.5f
        setTextColor(0xFFCBD5E1.toInt())
        gravity = Gravity.CENTER
    }

    private fun createActionChip(
        text: String,
        bgColor: Int,
        textColor: Int,
        minHeightDp: Int = 44,
        iconRes: Int = 0,
        onClick: () -> Unit
    ): TextView = TextView(this).apply {
        this.text = text
        textSize = 13f
        setTypeface(typeface, Typeface.BOLD)
        setTextColor(textColor)
        gravity = Gravity.CENTER
        minHeight = dp(minHeightDp)
        isClickable = true
        isFocusable = true
        contentDescription = text
        background = pillRippleBg(bgColor, dp(14).toFloat())
        setPadding(dp(14), dp(10), dp(14), dp(10))
        if (iconRes != 0) {
            val icon = ContextCompat.getDrawable(this@VoiceCallActivity, iconRes)?.mutate()
            icon?.setTint(textColor)
            icon?.setBounds(0, 0, dp(15), dp(15))
            setCompoundDrawablesRelative(icon, null, null, null)
            compoundDrawablePadding = dp(6)
        }
        setOnClickListener { onClick() }
    }

    private fun pillBg(fillColor: Int, radiusPx: Float, strokeColor: Int = 0): GradientDrawable =
        GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusPx
            setColor(fillColor)
            if (strokeColor != 0) setStroke(dp(1), strokeColor)
        }

    private fun pillRippleBg(
        fillColor: Int,
        radiusPx: Float,
        strokeColor: Int = 0,
        rippleColor: Int = 0x38FFFFFF
    ): RippleDrawable {
        val content = pillBg(fillColor, radiusPx, strokeColor)
        val mask = pillBg(Color.WHITE, radiusPx)
        return RippleDrawable(ColorStateList.valueOf(rippleColor), content, mask)
    }

    private fun circleRippleBg(fillColor: Int, rippleColor: Int): RippleDrawable {
        val content = GradientDrawable().apply {
            shape = GradientDrawable.OVAL
            setColor(fillColor)
        }
        val mask = GradientDrawable().apply {
            shape = GradientDrawable.OVAL
            setColor(Color.WHITE)
        }
        return RippleDrawable(ColorStateList.valueOf(rippleColor), content, mask)
    }

    private fun circleGradient(startColor: Int, endColor: Int): GradientDrawable =
        GradientDrawable(GradientDrawable.Orientation.TL_BR, intArrayOf(startColor, endColor)).apply {
            shape = GradientDrawable.OVAL
        }

    private fun applyFocusBadgeStyle(level: VoiceFocusStateHelper.FocusStatusLevel) {
        val textColor: Int
        val fillColor: Int
        val strokeColor: Int
        val dotColor: Int
        val showDot: Boolean
        when (level) {
            VoiceFocusStateHelper.FocusStatusLevel.NEEDS_REVIEW -> {
                textColor = 0xFFFCD34D.toInt()
                fillColor = 0x2EF59E0B
                strokeColor = 0x80FBBF24.toInt()
                dotColor = 0xFFFBBF24.toInt()
                showDot = true
            }
            VoiceFocusStateHelper.FocusStatusLevel.ERROR -> {
                textColor = 0xFFFCA5A5.toInt()
                fillColor = 0x30EF4444
                strokeColor = 0x80F87171.toInt()
                dotColor = 0xFFF87171.toInt()
                showDot = true
            }
            VoiceFocusStateHelper.FocusStatusLevel.MAIN_BUSY -> {
                textColor = 0xFF93C5FD.toInt()
                fillColor = 0x2B3B82F6
                strokeColor = 0x7360A5FA
                dotColor = 0xFF60A5FA.toInt()
                showDot = true
            }
            VoiceFocusStateHelper.FocusStatusLevel.BACKGROUND_BUSY -> {
                textColor = 0xFF67E8F9.toInt()
                fillColor = 0x2906B6D4
                strokeColor = 0x7322D3EE
                dotColor = 0xFF22D3EE.toInt()
                showDot = true
            }
            VoiceFocusStateHelper.FocusStatusLevel.WAITING_TIMER -> {
                textColor = 0xFFC7D2FE.toInt()
                fillColor = 0x266366F1
                strokeColor = 0x66818CF8
                dotColor = 0xFF818CF8.toInt()
                showDot = true
            }
            VoiceFocusStateHelper.FocusStatusLevel.IDLE -> {
                textColor = 0xFF6EE7B7.toInt()
                fillColor = 0x2210B981
                strokeColor = 0x4D34D399
                dotColor = 0xFF34D399.toInt()
                showDot = true
            }
            VoiceFocusStateHelper.FocusStatusLevel.UNKNOWN -> {
                textColor = 0xFF6EE7B7.toInt()
                fillColor = 0x2210B981
                strokeColor = 0x4410B981
                dotColor = 0xFF34D399.toInt()
                showDot = false
            }
        }
        focusSessionBadge.setTextColor(textColor)
        focusSessionBadge.background = pillBg(fillColor, dp(14).toFloat(), strokeColor = strokeColor)
        if (showDot) {
            val dotSize = dp(7)
            val dot = GradientDrawable().apply {
                shape = GradientDrawable.OVAL
                setColor(dotColor)
                setBounds(0, 0, dotSize, dotSize)
            }
            focusSessionBadge.setCompoundDrawablesRelative(dot, null, null, null)
            focusSessionBadge.compoundDrawablePadding = dp(6)
        } else {
            focusSessionBadge.setCompoundDrawablesRelative(null, null, null, null)
            focusSessionBadge.compoundDrawablePadding = 0
        }
    }

    private fun isTempGuardHintVisible(st: VoiceSessionService.UiState, nowMs: Long): Boolean {
        if (nowMs >= tempGuardHintUntilMs || tempGuardHintText.isEmpty()) return false
        val muted = st.micMuted || st.phase == VoiceSessionService.Phase.PAUSED
        return when (tempGuardHintScope) {
            TempGuardHintScope.SPEAKING -> st.phase == VoiceSessionService.Phase.SPEAKING
            TempGuardHintScope.LISTENING ->
                (st.phase == VoiceSessionService.Phase.LISTENING ||
                    st.phase == VoiceSessionService.Phase.BUFFERING_SEND) && !muted
            TempGuardHintScope.NONE -> false
        }
    }

    private fun pulseGuardPillOnce() {
        if (!ValueAnimator.areAnimatorsEnabled()) return
        if (hwBargeInGuardPill.visibility != View.VISIBLE) return
        guardPillPulseAnimator?.cancel()
        hwBargeInGuardPill.alpha = 1f
        guardPillPulseAnimator = ObjectAnimator.ofFloat(hwBargeInGuardPill, View.ALPHA, 1f, 0.52f, 1f).apply {
            duration = 600L
            start()
        }
    }

    private fun renderAntiLockoutCardIfNeeded(st: VoiceSessionService.UiState) {
        if (!st.running || !st.speakerFilterActive || st.speakerFilterSessionBypassed) {
            hideAntiLockoutCardImmediate()
            return
        }
        if (st.consecutiveSpeakerIgnoreCount < 3) return
        val sessionKey = st.voiceSessionId.ifBlank { "started_${st.startedAtMs}" }
        val alreadyShownForCall = antiLockoutShownVoiceSessionId == sessionKey ||
            (st.startedAtMs > 0L && antiLockoutShownCallStartMs == st.startedAtMs)
        if (alreadyShownForCall) return

        antiLockoutShownVoiceSessionId = sessionKey
        antiLockoutShownCallStartMs = st.startedAtMs
        antiLockoutFadeAnimator?.cancel()
        antiLockoutFadeAnimator = null
        antiLockoutCard.alpha = 1f
        antiLockoutCard.visibility = View.VISIBLE
        antiLockoutCard.announceForAccessibility("多次未认出你的声音，可点击本次暂停过滤或重新校准声纹")

        antiLockoutHideJob?.cancel()
        antiLockoutHideJob = scope.launch {
            delay(8_000L)
            if (isFinishing || isDestroyed || antiLockoutCard.visibility != View.VISIBLE) return@launch
            if (!ValueAnimator.areAnimatorsEnabled()) {
                antiLockoutCard.visibility = View.GONE
                antiLockoutCard.alpha = 1f
                return@launch
            }
            antiLockoutFadeAnimator?.cancel()
            antiLockoutFadeAnimator = ObjectAnimator.ofFloat(antiLockoutCard, View.ALPHA, 1f, 0f).apply {
                duration = 250L
                addListener(object : android.animation.AnimatorListenerAdapter() {
                    override fun onAnimationEnd(animation: android.animation.Animator) {
                        if (!isFinishing && !isDestroyed) {
                            antiLockoutCard.visibility = View.GONE
                            antiLockoutCard.alpha = 1f
                        }
                    }
                })
                start()
            }
        }
    }

    private fun hideAntiLockoutCardImmediate() {
        antiLockoutHideJob?.cancel()
        antiLockoutHideJob = null
        antiLockoutFadeAnimator?.cancel()
        antiLockoutFadeAnimator = null
        if (::antiLockoutCard.isInitialized && antiLockoutCard.visibility != View.GONE) {
            antiLockoutCard.visibility = View.GONE
            antiLockoutCard.alpha = 1f
        }
    }

    private fun showRecalibrateConfirmSheet() {
        if (isFinishing || isDestroyed) return
        runCatching { activeSheet?.dismiss() }
        activeSheet = ThemeHelper.showConfirmSheet(
            context = this,
            title = "挂断当前通话并重新校准声纹",
            message = "已为您临时暂停本次通话的声纹过滤，当前可直接畅通说话。\n\n因录入声纹需要独占麦克风，如需立即重新校准声纹，请确认挂断当前通话并前往声纹设置。",
            positiveText = "挂断并去校准",
            negativeText = "保持暂停继续通话",
            onPositive = {
                VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_STOP)
                startActivity(
                    Intent(this, VoicePluginSettingsActivity::class.java).apply {
                        putExtra(
                            VoicePluginSettingsActivity.EXTRA_FOCUS_SECTION,
                            VoiceUiActionLogic.SECTION_VOICEPRINT
                        )
                        addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP)
                    }
                )
                finish()
            }
        )
    }

    private fun createAntiLockoutCapsuleButton(
        label: String,
        fgColor: Int,
        bgColor: Int,
        strokeColor: Int = 0,
        onClick: () -> Unit
    ): TextView = TextView(this).apply {
        text = label
        textSize = 12.5f
        setTypeface(typeface, Typeface.BOLD)
        setTextColor(fgColor)
        gravity = Gravity.CENTER
        maxLines = 1
        ellipsize = TextUtils.TruncateAt.END
        minimumHeight = dp(44)
        isClickable = true
        isFocusable = true
        contentDescription = label
        val insetV = dp(4)
        background = InsetDrawable(
            pillRippleBg(bgColor, dp(99).toFloat(), strokeColor = strokeColor),
            0,
            insetV,
            0,
            insetV
        )
        // Always call setPadding AFTER setting InsetDrawable background
        setPadding(dp(10), dp(8), dp(10), dp(8))
        setOnClickListener { onClick() }
    }

    private fun dp(v: Int): Int = (v * resources.displayMetrics.density).toInt()
}
