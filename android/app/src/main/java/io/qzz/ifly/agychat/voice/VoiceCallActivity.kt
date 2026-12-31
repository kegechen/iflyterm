package io.qzz.ifly.agychat.voice

import android.Manifest
import android.animation.ObjectAnimator
import android.animation.PropertyValuesHolder
import android.animation.ValueAnimator
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.ColorStateList
import android.content.res.Configuration
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.provider.Settings
import android.text.TextUtils
import android.view.Gravity
import android.view.KeyEvent
import android.view.View
import android.view.animation.AccelerateDecelerateInterpolator
import android.widget.FrameLayout
import android.widget.ImageButton
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.core.app.ActivityCompat
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import com.google.android.material.bottomsheet.BottomSheetDialog
import io.qzz.ifly.agychat.R
import io.qzz.ifly.agychat.ThemeHelper
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import java.util.Locale

/**
 * WeChat / Doubao inspired full-screen dark immersive voice call screen.
 *
 * Layout:
 * - Minimal top bar: minimize button, assistant codename + live call timer + status dot,
 *   voice selector pill & settings icon.
 * - Centerpiece: animated breathing voice orb + clean real-time transcript stream + floating live caption.
 * - Bottom classic 3-button call dock: Microphone (Mute/Unmute) · Hang Up (Red) · Speaker/Earpiece.
 */
class VoiceCallActivity : AppCompatActivity() {

    companion object {
        const val EXTRA_FOCUS_CONV_ID = "focus_conv_id"
        const val EXTRA_FOCUS_WT_PID = "focus_wt_pid"
        const val EXTRA_FOCUS_TITLE = "focus_title"
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)

    private lateinit var rootLayout: LinearLayout
    private lateinit var topBar: LinearLayout
    private lateinit var bottomDock: LinearLayout

    private lateinit var headerTitleText: TextView
    private lateinit var callTimerText: TextView
    private lateinit var focusSessionBadge: TextView
    private var lastFocusBadgeLevel: VoiceFocusStateHelper.FocusStatusLevel? = null
    private lateinit var voicePickerPill: TextView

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

    private lateinit var dispatchCard: LinearLayout
    private lateinit var mutedSpeechBanner: LinearLayout
    private lateinit var mutedSpeechBannerBtn: TextView
    private lateinit var dispatchTitle: TextView
    private lateinit var dispatchBody: TextView
    private lateinit var dispatchCountdownText: TextView
    private lateinit var dispatchConfirmBtn: TextView
    private lateinit var dispatchQueueBtn: TextView
    private lateinit var dispatchCancelBtn: TextView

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
    private var baseTopBarTopPad: Int = 0
    private var baseBottomDockBottomPad: Int = 0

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
            liveCaptionCard.visibility = View.VISIBLE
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

        buildImmersiveCallUi()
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
        voicePickerPill.text = "${voiceOpt.shortLabel} ▾"
        voicePickerPill.contentDescription = "切换播报音色，当前${voiceOpt.shortLabel}"
        if (micPermissionDenied &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED
        ) {
            micPermissionDenied = false
            permissionDeniedCard.visibility = View.GONE
            liveCaptionCard.visibility = View.VISIBLE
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

    override fun onDestroy() {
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
        val app = io.qzz.ifly.agychat.AgyChatApp.instance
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
                    title = if (selected) "✓ ${opt.label}" else opt.label,
                    onClick = {
                        VoiceModelPluginStore.setTtsVoice(this, opt.id)
                        voicePickerPill.text = "${opt.shortLabel} ▾"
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

    private fun buildImmersiveCallUi() {
        val assistantName = VoiceModelPluginStore.getAssistantName(this)
        val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this)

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
            setPadding(dp(12), dp(8), dp(12), dp(6))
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
            setPadding(dp(8), 0, dp(8), 0)
        }
        headerTitleText = TextView(this).apply {
            text = assistantName
            textSize = 18f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(Color.WHITE)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            gravity = Gravity.CENTER
        }
        callTimerText = TextView(this).apply {
            text = "连接中..."
            textSize = 12f
            setTextColor(0xFF94A3B8.toInt())
            gravity = Gravity.CENTER
        }
        titleCol.addView(headerTitleText)
        titleCol.addView(callTimerText)
        topBar.addView(titleCol, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))

        voicePickerPill = TextView(this).apply {
            text = "${voiceOpt.shortLabel} ▾"
            textSize = 11.5f
            setTextColor(0xFFE2E8F0.toInt())
            gravity = Gravity.CENTER
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            maxWidth = dp(116)
            minHeight = dp(36)
            background = pillRippleBg(0x1FFFFFFF, dp(18).toFloat())
            contentDescription = "切换播报音色，当前${voiceOpt.shortLabel}"
            setPadding(dp(10), dp(6), dp(10), dp(6))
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
        topBar.addView(voicePickerPill, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = dp(6)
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
                bottomMargin = dp(6)
            }
        )

        // --- 2. Compact Animated Voice Orb + Status Line (Doubao-style) ---
        orbContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER
            setPadding(0, dp(4), 0, dp(8))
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
        permissionRetryBtn = createActionChip("重新授权", 0xFF047857.toInt(), Color.WHITE) {
            retryMicPermissionOrStart()
        }
        val permSettingsBtn = createActionChip("系统设置", 0x33FFFFFF, Color.WHITE) {
            openAppPermissionSettings()
        }
        val permBackBtn = createActionChip("返回", 0x26EF4444, 0xFFFECACA.toInt()) {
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

        // --- 2b. Soft-Mute Speech Reminder Banner (one-tap idempotent unmute recovery) ---
        mutedSpeechBanner = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            visibility = View.GONE
            background = pillBg(0x2EF59E0B, dp(14).toFloat(), strokeColor = 0x80FBBF24.toInt())
            setPadding(dp(14), dp(10), dp(10), dp(10))
        }
        val mutedSpeechText = TextView(this).apply {
            text = "你没开麦克风，请打开麦克风交流"
            textSize = 13f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(0xFFFEF3C7.toInt())
        }
        mutedSpeechBannerBtn = createActionChip("打开麦克风", 0xFF047857.toInt(), Color.WHITE) {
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

        // --- 3. Pending Dispatch Confirmation Card (hidden unless a draft exists) ---
        dispatchCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
            background = pillBg(0x28F59E0B, dp(16).toFloat(), strokeColor = 0x66FBBF24)
            setPadding(dp(14), dp(12), dp(14), dp(12))
        }
        dispatchTitle = TextView(this).apply {
            textSize = 13.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(0xFFFDE68A.toInt())
        }
        dispatchBody = TextView(this).apply {
            textSize = 12.5f
            setTextColor(0xFFF8FAFC.toInt())
            setLineSpacing(0f, 1.25f)
            setPadding(0, dp(4), 0, dp(8))
        }
        dispatchCountdownText = TextView(this).apply {
            textSize = 12.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(0xFFFBBF24.toInt())
            visibility = View.GONE
            setPadding(0, 0, 0, dp(6))
        }
        val dispatchBtnRow = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
        dispatchConfirmBtn = createActionChip("确认派发", 0xFF047857.toInt(), Color.WHITE) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_CONFIRM_DISPATCH) {
                putExtra(VoiceSessionService.EXTRA_ENQUEUE_IF_BUSY, true)
            }
        }
        dispatchQueueBtn = createActionChip("忙碌排队", 0x33FFFFFF, Color.WHITE) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_CONFIRM_DISPATCH) {
                putExtra(VoiceSessionService.EXTRA_ENQUEUE_IF_BUSY, true)
            }
        }.apply { visibility = View.GONE }
        dispatchCancelBtn = createActionChip("取消", 0x26EF4444, 0xFFFCA5A5.toInt()) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_CANCEL_DISPATCH)
        }
        dispatchBtnRow.addView(dispatchConfirmBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(8) })
        dispatchBtnRow.addView(dispatchQueueBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(6) })
        dispatchBtnRow.addView(dispatchCancelBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT))
        dispatchCard.addView(dispatchTitle)
        dispatchCard.addView(dispatchBody)
        dispatchCard.addView(dispatchCountdownText)
        dispatchCard.addView(dispatchBtnRow)
        rootLayout.addView(
            dispatchCard,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                setMargins(dp(16), 0, dp(16), dp(8))
            }
        )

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
                setMargins(dp(16), dp(4), dp(16), dp(12))
            }
        )

        // Retry or quick interrupt contextual pills (collapsed completely when neither is visible)
        ctxRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER
            visibility = View.GONE
            setPadding(dp(16), 0, dp(16), dp(10))
        }
        retryFailedPill = createActionChip("↻ 重试刚才中断的对话", 0x33F59E0B, 0xFFFDE68A.toInt()) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_RETRY_FAILED_TURN)
        }.apply { visibility = View.GONE }
        quickInterruptPill = createActionChip("立即发送", 0x2E38BDF8, 0xFFBAE6FD.toInt()) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_SEND_NOW)
        }.apply { visibility = View.GONE }
        ctxRow.addView(retryFailedPill, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = dp(8)
        })
        ctxRow.addView(quickInterruptPill)
        rootLayout.addView(ctxRow)

        // --- 5. Bottom WeChat / Doubao 3-Button Call Dock ---
        bottomDock = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER
            setPadding(dp(24), dp(4), dp(24), dp(26))
        }

        // Left: Mic Mute / Unmute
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

        // Center: Red Hang Up (or Re-dial when idle)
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

        // Right: Speaker / Earpiece Toggle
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

        // Apply edge-to-edge insets cleanly (including landscape left/right system bars & display cutouts)
        baseTopBarTopPad = topBar.paddingTop
        baseBottomDockBottomPad = bottomDock.paddingBottom
        ViewCompat.setOnApplyWindowInsetsListener(rootLayout) { _, insets ->
            val bars = insets.getInsets(WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout())
            lastInsetsTop = bars.top
            lastInsetsBottom = bars.bottom
            rootLayout.setPadding(bars.left, 0, bars.right, 0)
            topBar.setPadding(topBar.paddingLeft, baseTopBarTopPad + bars.top, topBar.paddingRight, topBar.paddingBottom)
            bottomDock.setPadding(bottomDock.paddingLeft, bottomDock.paddingTop, bottomDock.paddingRight, baseBottomDockBottomPad + bars.bottom)
            applyResponsiveOrbSizing()
            WindowInsetsCompat.CONSUMED
        }
        rootLayout.addOnLayoutChangeListener { _, _, top, _, bottom, _, oldTop, _, oldBottom ->
            if ((bottom - top) != (oldBottom - oldTop)) {
                applyResponsiveOrbSizing()
            }
        }

        setContentView(rootLayout)
        applyResponsiveOrbSizing()
        ViewCompat.requestApplyInsets(rootLayout)
    }

    private fun retryMicPermissionOrStart() {
        val micGranted = ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) ==
            PackageManager.PERMISSION_GRANTED
        if (micGranted) {
            micPermissionDenied = false
            permissionDeniedCard.visibility = View.GONE
            liveCaptionCard.visibility = View.VISIBLE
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

        orbContainer.setPadding(0, dp(if (compact) 0 else 4), 0, dp(if (compact) 2 else 8))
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
        baseBottomDockBottomPad = dp(if (compact) 10 else 26)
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
                val activeName = st.assistantName.ifBlank { VoiceModelPluginStore.getAssistantName(this@VoiceCallActivity) }
                headerTitleText.text = activeName
                orbCenterText.text = activeName.take(4)
                if (st.ttsVoiceLabel.isNotBlank()) {
                    voicePickerPill.text = "${st.ttsVoiceLabel} ▾"
                    voicePickerPill.contentDescription = "切换播报音色，当前${st.ttsVoiceLabel}"
                }

                if (st.running && micPermissionDenied) {
                    micPermissionDenied = false
                    permissionDeniedCard.visibility = View.GONE
                    liveCaptionCard.visibility = View.VISIBLE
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
                    statusLineText.text = st.statusHint
                    orbStack.contentDescription = if (st.running) {
                        "语音通话球，点击立即发送当前语音"
                    } else {
                        "语音通话球，点击重新开始通话"
                    }
                }
                mutedSpeechBanner.visibility = if (st.micMuted && st.mutedSpeechHintVisible) View.VISIBLE else View.GONE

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
                ctxRow.visibility = if (showRetry || showInterrupt) View.VISIBLE else View.GONE

                // Bottom 3-button visual states (contrast-safe icon tint paired with light/dark circle fills)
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
                        speakerBtnLabel.text = "蓝牙耳机"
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

                // Pending dispatch confirmation card (voice-first: say "确认发送 / 发过去吧" or "取消")
                val d = st.pendingDispatch
                if (d != null) {
                    dispatchCard.visibility = View.VISIBLE
                    val busyNote = if (d.targetState == "running" || d.targetState == "needs_review") {
                        " · 电脑忙碌将自动排队"
                    } else ""
                    dispatchTitle.text = "待派发方案$busyNote"
                    dispatchBody.text = "${d.summary.ifBlank { d.prompt.take(120) }}\n直接说「发 / 确认发送 / 直接发」一次即可派发，说「取消」中止"
                    if (st.revokeCountdownMs > 0L) {
                        dispatchCountdownText.visibility = View.VISIBLE
                        dispatchCountdownText.text = "⏳ ${(st.revokeCountdownMs + 999) / 1000} 秒后自动发给电脑，说「取消」可撤回"
                    } else {
                        dispatchCountdownText.visibility = View.GONE
                    }
                } else {
                    dispatchCard.visibility = View.GONE
                }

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
                                text = when (entry.role) {
                                    "user" -> entry.text
                                    "assistant" -> entry.text
                                    else -> entry.text
                                }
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

    private fun createActionChip(text: String, bgColor: Int, textColor: Int, onClick: () -> Unit): TextView =
        TextView(this).apply {
            this.text = text
            textSize = 12.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(textColor)
            gravity = Gravity.CENTER
            minHeight = dp(36)
            isClickable = true
            isFocusable = true
            contentDescription = text
            background = pillRippleBg(bgColor, dp(18).toFloat())
            setPadding(dp(14), dp(8), dp(14), dp(8))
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

    private fun dp(v: Int): Int = (v * resources.displayMetrics.density).toInt()
}
