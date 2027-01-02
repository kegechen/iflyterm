package io.qzz.ifly.agychat.voice

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.ColorStateList
import android.content.res.Configuration
import android.graphics.Color
import android.graphics.Rect
import android.graphics.Typeface
import android.graphics.drawable.ClipDrawable
import android.graphics.drawable.Drawable
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.InsetDrawable
import android.graphics.drawable.LayerDrawable
import android.graphics.drawable.RippleDrawable
import android.media.AudioAttributes
import android.media.MediaPlayer
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.os.Build
import android.os.Bundle
import android.text.Editable
import android.text.InputType
import android.text.TextUtils
import android.text.TextWatcher
import android.util.TypedValue
import android.view.Gravity
import android.view.TouchDelegate
import android.view.View
import android.view.ViewGroup
import android.view.WindowManager
import android.view.inputmethod.InputMethodManager
import android.widget.FrameLayout
import android.widget.ImageButton
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import com.google.android.material.checkbox.MaterialCheckBox
import com.google.android.material.materialswitch.MaterialSwitch
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.BuildConfig
import io.qzz.ifly.agychat.HostTag
import io.qzz.ifly.agychat.MaxHeightScrollView
import io.qzz.ifly.agychat.R
import io.qzz.ifly.agychat.ThemeHelper
import io.qzz.ifly.agychat.data.VoiceConciergeStatus
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.File
import java.util.Locale

/**
 * Clean, grouped settings page for the on-demand voice plugin.
 * Strictly uses ThemeHelper bottom sheets (zero native AlertDialog) and adapts to DayNight themes.
 */
class VoicePluginSettingsActivity : AppCompatActivity() {

    companion object {
        const val EXTRA_FOCUS_SECTION = "focus_section"
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)

    // Scroll & voice-navigation section highlight targets
    private lateinit var mainScrollView: ScrollView
    private lateinit var sectionVoiceTtsView: View
    private lateinit var sectionPersonalRulesView: View
    private lateinit var sectionPerfTraceView: View
    private lateinit var sectionBargeInView: View
    private lateinit var sectionVoiceprintView: View
    private lateinit var sectionModelsView: View
    private lateinit var sectionPcRouteView: View
    private var highlightResetRunnable: Runnable? = null
    private var highlightedView: View? = null
    private var highlightedOrigBg: Drawable? = null

    // Hero status card views
    private lateinit var heroIconBg: FrameLayout
    private lateinit var heroIcon: ImageView
    private lateinit var heroTitle: TextView
    private lateinit var heroSub: TextView
    private lateinit var heroBadge: TextView
    private lateinit var heroDownloadPanel: ModelDownloadPanelViews

    // Grouped setting value views
    private lateinit var valAssistantName: TextView
    private lateinit var valVoiceName: TextView
    private lateinit var btnPreviewPill: TextView
    private lateinit var valPersonalRules: TextView
    private lateinit var valEouSilence: TextView
    private lateinit var valMutedSpeechReminder: TextView
    private lateinit var valNavFilter: TextView
    private lateinit var valPerfTrace: TextView
    private lateinit var valMirrorHost: TextView
    private lateinit var valEngineMode: TextView
    private lateinit var valPcRoute: TextView
    private lateinit var packsContainer: LinearLayout
    private val packRowPills = LinkedHashMap<String, TextView>()
    private lateinit var uninstallCard: LinearLayout
    private lateinit var tvUninstallLabel: TextView

    // Standalone "播报防打断与声纹" card views
    private lateinit var swAutoBargeIn: MaterialSwitch
    private lateinit var tvAutoBargeInSub: TextView
    private lateinit var sensDivider: View
    private lateinit var sensSection: LinearLayout
    private lateinit var sensButtons: List<Pair<VoiceBargeInConfig.BargeInSensitivity, TextView>>
    private lateinit var tvSensDesc: TextView
    private lateinit var vpIcon: ImageView
    private lateinit var tvVoiceprintBadge: TextView
    private lateinit var vpBodyContainer: LinearLayout
    private var vpDownloadPanel: ModelDownloadPanelViews? = null
    private var lastVpLayoutKey: String = ""
    private var updatingBargeInSwitch: Boolean = false
    private var pendingEnrollVerifyMode: Boolean = false
    private var lastObservedSpeakerKey: String = ""

    private var cachedPcStatus: VoiceConciergeStatus? = null
    private var pcStatusError: String = ""
    private var pcStatusLoading: Boolean = true
    private var personalRulesCountStale: Boolean = false
    private var pcStatusJob: Job? = null
    private var pcStatusSeq: Long = 0L
    private var savingExternalConfig: Boolean = false
    private var resettingExternalConfig: Boolean = false

    private enum class PreviewPlaybackState {
        IDLE,
        SYNTHESIZING,
        PLAYING
    }

    private class VoiceRowViews(
        val opt: VoiceModelPluginStore.TtsVoiceOption,
        val row: LinearLayout,
        val tvTitle: TextView,
        val tvBadge: TextView
    )

    private enum class CapsuleBtnTone {
        PRIMARY_BLUE,
        TONAL_BLUE,
        NEUTRAL
    }

    private class ModelDownloadPanelViews(
        val root: LinearLayout,
        val tvError: TextView,
        val progressBar: ProgressBar,
        val tvMeta: TextView,
        val btnRow: LinearLayout,
        val btnSecondary: TextView,
        val btnPrimary: TextView,
        var lastBarToneKey: String = "",
        var lastActionKey: String = ""
    )

    private var previewPlayer: MediaPlayer? = null
    private var previewTempFile: File? = null
    private var previewBusy: Boolean = false
    private var previewJob: Job? = null
    private var previewGeneration: Long = 0L
    private var previewingVoiceId: String? = null
    private var previewFromSheet: Boolean = false
    private var previewStateListener: ((voiceId: String?, state: PreviewPlaybackState) -> Unit)? = null
    private var activeSheet: BottomSheetDialog? = null
    private var mirrorRaceJob: Job? = null
    private var lastObservedInstallKey: String = ""

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        WindowCompat.setDecorFitsSystemWindows(window, false)
        window.statusBarColor = Color.TRANSPARENT
        window.navigationBarColor = Color.TRANSPARENT
        ThemeHelper.applySystemBars(this)

        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(colorOf(R.color.bg_root))
        }

        val (topBarWrapper, topBarInner) = buildTopBar()
        root.addView(topBarWrapper)

        val content = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(16), dp(8), dp(16), dp(28))
        }

        content.addView(buildHeroCard())
        content.addView(sectionHeader("语音与交互"))
        val voicePrefsGroup = buildVoicePrefsGroup()
        sectionVoiceTtsView = voicePrefsGroup
        content.addView(voicePrefsGroup)
        content.addView(sectionHeader("播报防打断与声纹"))
        val bargeInVoiceprintGroup = buildBargeInVoiceprintGroup()
        sectionBargeInView = bargeInVoiceprintGroup
        content.addView(bargeInVoiceprintGroup)
        content.addView(sectionHeader("离线语音模型"))
        val modelsGroup = buildModelsGroup()
        sectionModelsView = modelsGroup
        content.addView(modelsGroup)
        content.addView(sectionHeader("电脑端模型"))
        val pcRouteGroup = buildPcRouteGroup()
        sectionPcRouteView = pcRouteGroup
        content.addView(pcRouteGroup)
        content.addView(buildUninstallCard())

        val scroll = ScrollView(this).apply {
            isVerticalScrollBarEnabled = false
            addView(content)
        }
        mainScrollView = scroll
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f)
        )

        val baseBarLeft = topBarInner.paddingLeft
        val baseBarTop = topBarInner.paddingTop
        val baseBarRight = topBarInner.paddingRight
        val baseBarBottom = topBarInner.paddingBottom
        val baseContentLeft = content.paddingLeft
        val baseContentTop = content.paddingTop
        val baseContentRight = content.paddingRight
        val baseContentBottom = content.paddingBottom
        ViewCompat.setOnApplyWindowInsetsListener(root) { _, insets ->
            val topBars = insets.getInsets(
                WindowInsetsCompat.Type.statusBars() or WindowInsetsCompat.Type.displayCutout()
            )
            val navBars = insets.getInsets(
                WindowInsetsCompat.Type.navigationBars() or WindowInsetsCompat.Type.displayCutout()
            )
            val sideLeft = maxOf(topBars.left, navBars.left)
            val sideRight = maxOf(topBars.right, navBars.right)
            topBarInner.setPadding(
                baseBarLeft + sideLeft,
                baseBarTop + topBars.top,
                baseBarRight + sideRight,
                baseBarBottom
            )
            content.setPadding(
                baseContentLeft + sideLeft,
                baseContentTop,
                baseContentRight + sideRight,
                baseContentBottom + navBars.bottom
            )
            WindowInsetsCompat.CONSUMED
        }

        setContentView(root)
        ViewCompat.requestApplyInsets(root)

        refreshUi()
        refreshPcStatus()
        observeInstallState()
        if (savedInstanceState == null) {
            consumeFocusSectionIntent(intent)
        } else {
            intent?.removeExtra(EXTRA_FOCUS_SECTION)
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        consumeFocusSectionIntent(intent)
    }

    private fun consumeFocusSectionIntent(targetIntent: Intent?) {
        val section = targetIntent?.getStringExtra(EXTRA_FOCUS_SECTION).orEmpty().trim().lowercase(Locale.US)
        if (section.isNotEmpty()) {
            targetIntent?.removeExtra(EXTRA_FOCUS_SECTION)
            mainScrollView.post {
                if (isActivityAlive()) {
                    scrollToAndHighlightSection(section)
                }
            }
        }
    }

    private fun clearSectionHighlight() {
        highlightResetRunnable?.let {
            if (::mainScrollView.isInitialized) mainScrollView.removeCallbacks(it)
        }
        highlightResetRunnable = null
        highlightedView?.let { v ->
            val pL = v.paddingLeft
            val pT = v.paddingTop
            val pR = v.paddingRight
            val pB = v.paddingBottom
            v.background = highlightedOrigBg
            v.setPadding(pL, pT, pR, pB)
        }
        highlightedView = null
        highlightedOrigBg = null
    }

    /**
     * Scrolls to and gently highlights the requested settings section.
     * Strictly read-only navigation: NEVER launches voiceprint enrollment sheet automatically
     * (especially unsafe/forbidden while a voice call is active).
     */
    private fun scrollToAndHighlightSection(section: String) {
        val targetView: View = when (section) {
            VoiceUiActionLogic.SECTION_VOICE_TTS -> if (::sectionVoiceTtsView.isInitialized) sectionVoiceTtsView else return
            VoiceUiActionLogic.SECTION_PERSONAL_RULES -> if (::sectionPersonalRulesView.isInitialized) sectionPersonalRulesView else return
            VoiceUiActionLogic.SECTION_PERF_TRACE -> if (::sectionPerfTraceView.isInitialized) sectionPerfTraceView else return
            VoiceUiActionLogic.SECTION_BARGE_IN -> if (::sectionBargeInView.isInitialized) sectionBargeInView else return
            VoiceUiActionLogic.SECTION_VOICEPRINT -> if (::sectionVoiceprintView.isInitialized) sectionVoiceprintView else return
            VoiceUiActionLogic.SECTION_MODELS -> if (::sectionModelsView.isInitialized) sectionModelsView else return
            VoiceUiActionLogic.SECTION_PC_ROUTE -> if (::sectionPcRouteView.isInitialized) sectionPcRouteView else return
            else -> return
        }
        val scrollChild = mainScrollView.getChildAt(0) ?: return
        var offsetTop = 0
        var cur: View? = targetView
        while (cur != null && cur !== scrollChild) {
            offsetTop += cur.top
            cur = cur.parent as? View
        }
        mainScrollView.smoothScrollTo(0, (offsetTop - dp(12)).coerceAtLeast(0))

        clearSectionHighlight()
        val night = ThemeHelper.isNightMode(this)
        val highlightFill = Color.parseColor(if (night) "#263B82F6" else "#1A2563EB")
        val highlightStroke = Color.parseColor(if (night) "#60A5FA" else "#2563EB")
        val flashDrawable = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(12).toFloat()
            setColor(highlightFill)
            setStroke(dp(2), highlightStroke)
        }
        highlightedView = targetView
        highlightedOrigBg = targetView.background
        val pL = targetView.paddingLeft
        val pT = targetView.paddingTop
        val pR = targetView.paddingRight
        val pB = targetView.paddingBottom
        targetView.background = flashDrawable
        targetView.setPadding(pL, pT, pR, pB)
        val reset = Runnable {
            if (isActivityAlive()) {
                clearSectionHighlight()
            }
        }
        highlightResetRunnable = reset
        mainScrollView.postDelayed(reset, 1600L)
    }

    override fun onResume() {
        super.onResume()
        lastVpLayoutKey = ""
        refreshUi()
        if (personalRulesCountStale) {
            refreshPcStatus(showToast = false, silent = true)
        }
    }

    override fun onPause() {
        super.onPause()
        stopVoicePreviewUi()
    }

    override fun onDestroy() {
        clearSectionHighlight()
        mirrorRaceJob?.cancel()
        mirrorRaceJob = null
        pcStatusJob?.cancel()
        pcStatusJob = null
        dismissActiveSheet()
        previewStateListener = null
        stopVoicePreviewUi()
        scope.cancel()
        super.onDestroy()
    }

    private fun isActivityAlive(): Boolean = !isFinishing && !isDestroyed

    private fun dismissActiveSheet() {
        runCatching { activeSheet?.dismiss() }
        activeSheet = null
    }

    private fun showTrackedSheet(factory: () -> BottomSheetDialog) {
        if (!isActivityAlive()) return
        dismissActiveSheet()
        activeSheet = factory()
    }

    private fun stopVoicePreviewUi() {
        previewGeneration += 1L
        previewJob?.cancel()
        previewJob = null
        releasePreviewPlayer()
        previewBusy = false
        previewingVoiceId = null
        previewFromSheet = false
        if (::btnPreviewPill.isInitialized) {
            btnPreviewPill.text = "试听"
        }
        previewStateListener?.invoke(null, PreviewPlaybackState.IDLE)
    }

    private fun buildTopBar(): Pair<LinearLayout, LinearLayout> {
        val bar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setBackgroundColor(colorOf(R.color.bg_surface))
            setPadding(dp(4), dp(4), dp(4), dp(4))
        }

        val btnBack = ImageButton(this).apply {
            setImageResource(R.drawable.ic_arrow_back)
            setColorFilter(colorOf(R.color.icon_primary))
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            background = selectableBorderlessDrawable()
            contentDescription = "返回"
            setPadding(dp(12), dp(12), dp(12), dp(12))
            setOnClickListener { finish() }
        }
        bar.addView(btnBack, LinearLayout.LayoutParams(dp(48), dp(48)))

        val tvTitle = TextView(this).apply {
            text = "语音助手"
            textSize = 17f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(colorOf(R.color.text_primary))
            setPadding(dp(4), 0, 0, 0)
        }
        bar.addView(tvTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

        val btnRefresh = ImageButton(this).apply {
            setImageResource(R.drawable.ic_refresh)
            setColorFilter(colorOf(R.color.icon_secondary))
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            background = selectableBorderlessDrawable()
            contentDescription = "刷新状态"
            setPadding(dp(12), dp(12), dp(12), dp(12))
            setOnClickListener {
                refreshPcStatus(showToast = true)
            }
        }
        bar.addView(btnRefresh, LinearLayout.LayoutParams(dp(48), dp(48)))

        val wrapper = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            addView(bar)
            addView(dividerLine())
        }
        return wrapper to bar
    }

    private fun buildHeroCard(): LinearLayout {
        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_settings_group)
            setPadding(dp(14), dp(14), dp(14), dp(14))
        }

        val topRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }

        heroIconBg = FrameLayout(this).apply {
            background = roundedRect(colorOf(R.color.bg_empty_icon), dp(12).toFloat())
        }
        heroIcon = ImageView(this).apply {
            setImageResource(R.drawable.ic_voice_call)
            setColorFilter(colorOf(R.color.accent_blue))
        }
        heroIconBg.addView(
            heroIcon,
            FrameLayout.LayoutParams(dp(22), dp(22), Gravity.CENTER)
        )
        topRow.addView(heroIconBg, LinearLayout.LayoutParams(dp(42), dp(42)).apply {
            marginEnd = dp(12)
        })

        val textCol = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
        }
        heroTitle = TextView(this).apply {
            textSize = 15.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(colorOf(R.color.text_primary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        heroSub = TextView(this).apply {
            textSize = 12f
            setTextColor(colorOf(R.color.text_secondary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setPadding(0, dp(3), 0, 0)
        }
        textCol.addView(heroTitle)
        textCol.addView(heroSub)
        topRow.addView(textCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

        heroBadge = TextView(this).apply {
            textSize = 11.5f
            setTypeface(typeface, Typeface.BOLD)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setPadding(dp(10), dp(4), dp(10), dp(4))
        }
        topRow.addView(heroBadge, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            marginStart = dp(8)
        })
        card.addView(topRow)

        heroDownloadPanel = createUnifiedDownloadPanel(topPaddingDp = 12)
        heroDownloadPanel.root.visibility = View.GONE
        card.addView(heroDownloadPanel.root)

        card.layoutParams = lp(top = 6)
        return card
    }

    private fun makeCapsuleProgressDrawable(trackColor: Int, fillColor: Int): Drawable {
        val radius = dp(99).toFloat()
        val track = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radius
            setColor(trackColor)
        }
        val fillShape = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radius
            setColor(fillColor)
        }
        val progressClip = ClipDrawable(fillShape, Gravity.START, ClipDrawable.HORIZONTAL)
        return LayerDrawable(arrayOf<Drawable>(track, progressClip)).apply {
            setId(0, android.R.id.background)
            setId(1, android.R.id.progress)
        }
    }

    /**
     * Lightweight capsule button aligned with DownloadManagerActivity:
     * 34dp visual pill height + 5dp top/bottom InsetDrawable = 44dp touch target.
     * Padding is ALWAYS applied AFTER setting background to avoid InsetDrawable clobbering.
     */
    private fun styleDownloadCapsuleButton(
        btn: TextView,
        label: String,
        tone: CapsuleBtnTone,
        night: Boolean,
        onClick: () -> Unit
    ) {
        val (fg, bg) = when (tone) {
            CapsuleBtnTone.PRIMARY_BLUE -> Color.WHITE to Color.parseColor("#2563EB")
            CapsuleBtnTone.TONAL_BLUE -> if (night) {
                Color.parseColor("#93C5FD") to Color.parseColor("#172554")
            } else {
                Color.parseColor("#1D4ED8") to Color.parseColor("#EFF6FF")
            }
            CapsuleBtnTone.NEUTRAL -> if (night) {
                Color.parseColor("#CBD5E1") to Color.parseColor("#1E293B")
            } else {
                Color.parseColor("#475569") to Color.parseColor("#F1F5F9")
            }
        }
        val radius = dp(99).toFloat()
        val content = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radius
            setColor(bg)
        }
        val mask = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radius
            setColor(Color.WHITE)
        }
        val ripple = RippleDrawable(ColorStateList.valueOf(withAlpha(fg, 40)), content, mask)
        val insetV = dp(5) // 44dp touch target - 34dp visual capsule = 10dp total vertical inset
        btn.text = label
        btn.textSize = 12.5f
        btn.setTypeface(null, Typeface.BOLD)
        btn.setTextColor(fg)
        btn.gravity = Gravity.CENTER
        btn.maxLines = 1
        btn.ellipsize = TextUtils.TruncateAt.END
        btn.minimumHeight = dp(44)
        btn.background = InsetDrawable(ripple, 0, insetV, 0, insetV)
        // Always setPadding AFTER InsetDrawable background!
        btn.setPadding(dp(14), dp(10), dp(14), dp(10))
        btn.isClickable = true
        btn.isFocusable = true
        btn.setOnClickListener { onClick() }
    }

    private fun createUnifiedDownloadPanel(topPaddingDp: Int = 0): ModelDownloadPanelViews {
        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            if (topPaddingDp > 0) setPadding(0, dp(topPaddingDp), 0, 0)
        }
        val tvError = TextView(this).apply {
            textSize = 12f
            maxLines = 2
            ellipsize = TextUtils.TruncateAt.END
            visibility = View.GONE
            setPadding(dp(10), dp(7), dp(10), dp(7))
        }
        root.addView(
            tvError,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = dp(8)
            }
        )

        val progressBar = ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal).apply {
            max = 100
        }
        root.addView(
            progressBar,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, dp(6))
        )

        val tvMeta = TextView(this).apply {
            textSize = 12f
            setTextColor(colorOf(R.color.text_secondary))
            fontFeatureSettings = "tnum"
            maxLines = 2
            ellipsize = TextUtils.TruncateAt.END
            setPadding(0, dp(7), 0, 0)
        }
        root.addView(
            tvMeta,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        val btnRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.END or Gravity.CENTER_VERTICAL
            setPadding(0, dp(4), 0, 0)
        }
        val btnSecondary = TextView(this).apply { visibility = View.GONE }
        val btnPrimary = TextView(this).apply { visibility = View.GONE }
        btnRow.addView(
            btnSecondary,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginEnd = dp(8)
            }
        )
        btnRow.addView(
            btnPrimary,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        root.addView(
            btnRow,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        return ModelDownloadPanelViews(
            root = root,
            tvError = tvError,
            progressBar = progressBar,
            tvMeta = tvMeta,
            btnRow = btnRow,
            btnSecondary = btnSecondary,
            btnPrimary = btnPrimary
        )
    }

    private fun bindUnifiedDownloadPanel(
        panel: ModelDownloadPanelViews,
        bindingTag: String = "",
        active: Boolean,
        paused: Boolean,
        verifying: Boolean,
        bytesDone: Long,
        bytesTotal: Long,
        speedBps: Long,
        stageHint: String,
        errorMessage: String,
        hasPartialCache: Boolean,
        onPause: () -> Unit,
        onResumeOrRetry: () -> Unit,
        onCancel: () -> Unit,
        onMirror: () -> Unit
    ) {
        val night = ThemeHelper.isNightMode(this)
        val isFailed = !active && !paused && errorMessage.isNotEmpty()
        val pct = VoiceModelDownloadLogic.computePercent(bytesDone, bytesTotal)

        // 1. Error box (only on failure)
        if (isFailed) {
            panel.tvError.visibility = View.VISIBLE
            panel.tvError.text = errorMessage
            panel.tvError.setTextColor(Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"))
            panel.tvError.background = roundedRect(
                Color.parseColor(if (night) "#29EF4444" else "#FEF2F2"),
                dp(8).toFloat()
            )
        } else {
            panel.tvError.visibility = View.GONE
        }

        // 2. Capsule progress bar
        val showBar = active || paused || (isFailed && hasPartialCache && bytesTotal > 0L)
        panel.progressBar.visibility = if (showBar) View.VISIBLE else View.GONE
        if (showBar) {
            val barTone = when {
                paused -> "paused"
                isFailed -> "failed"
                else -> "active"
            }
            val barToneKey = "$barTone:$night"
            if (panel.lastBarToneKey != barToneKey) {
                panel.lastBarToneKey = barToneKey
                val trackColor = Color.parseColor(if (night) "#334155" else "#E2E8F0")
                val fillColor = when (barTone) {
                    "paused" -> Color.parseColor(if (night) "#FBBF24" else "#D97706")
                    "failed" -> Color.parseColor(if (night) "#64748B" else "#94A3B8")
                    else -> Color.parseColor(if (night) "#60A5FA" else "#2563EB")
                }
                panel.progressBar.progressDrawable = makeCapsuleProgressDrawable(trackColor, fillColor)
                panel.progressBar.indeterminateTintList = ColorStateList.valueOf(fillColor)
            }
            val indeterminate = active && (verifying || bytesTotal <= 0L)
            panel.progressBar.isIndeterminate = indeterminate
            if (!indeterminate) {
                panel.progressBar.progress = pct
            }
        }

        // 3. Meta line (`1.4 / 27.0 MB · 1.8 MB/s` or `已暂停 · ...` or `已保存 ...，可断点续传`)
        val metaText = if (isFailed) {
            if (hasPartialCache && bytesTotal > 0L) {
                "已保存 ${VoiceModelDownloadLogic.formatSizeMB(bytesDone)} / ${VoiceModelDownloadLogic.formatSizeMB(bytesTotal)} MB，可断点续传"
            } else {
                ""
            }
        } else {
            VoiceModelDownloadLogic.formatProgressMeta(
                bytesDone = bytesDone,
                bytesTotal = bytesTotal,
                speedBps = speedBps,
                verifying = verifying,
                paused = paused,
                stageHint = stageHint
            )
        }
        panel.tvMeta.visibility = if (metaText.isNotEmpty()) View.VISIBLE else View.GONE
        if (metaText.isNotEmpty()) {
            panel.tvMeta.text = metaText
        }

        // 4. Lightweight capsule action buttons
        val actionKey = "$bindingTag:$active:$paused:$verifying:$isFailed:$hasPartialCache:$night"
        if (panel.lastActionKey != actionKey) {
            panel.lastActionKey = actionKey
            when {
                active && verifying -> {
                    panel.btnRow.visibility = View.GONE
                }
                active -> {
                    panel.btnRow.visibility = View.VISIBLE
                    panel.btnSecondary.visibility = View.GONE
                    panel.btnPrimary.visibility = View.VISIBLE
                    styleDownloadCapsuleButton(panel.btnPrimary, "暂停", CapsuleBtnTone.TONAL_BLUE, night, onPause)
                }
                paused -> {
                    panel.btnRow.visibility = View.VISIBLE
                    panel.btnSecondary.visibility = View.VISIBLE
                    panel.btnPrimary.visibility = View.VISIBLE
                    styleDownloadCapsuleButton(panel.btnSecondary, "取消", CapsuleBtnTone.NEUTRAL, night, onCancel)
                    styleDownloadCapsuleButton(panel.btnPrimary, "继续", CapsuleBtnTone.PRIMARY_BLUE, night, onResumeOrRetry)
                }
                isFailed -> {
                    panel.btnRow.visibility = View.VISIBLE
                    panel.btnSecondary.visibility = View.VISIBLE
                    panel.btnPrimary.visibility = View.VISIBLE
                    styleDownloadCapsuleButton(panel.btnSecondary, "切换镜像源", CapsuleBtnTone.NEUTRAL, night, onMirror)
                    styleDownloadCapsuleButton(
                        panel.btnPrimary,
                        if (hasPartialCache) "继续续传" else "重试下载",
                        CapsuleBtnTone.PRIMARY_BLUE,
                        night,
                        onResumeOrRetry
                    )
                }
                else -> {
                    panel.btnRow.visibility = View.GONE
                }
            }
        }
    }

    private fun buildVoicePrefsGroup(): LinearLayout {
        val group = settingsGroupContainer()

        // Row 1: Assistant Name
        val (nameRow, nameVal) = buildSettingRow("助手称呼", "9527") { showRenameSheet() }
        valAssistantName = nameVal
        group.addView(nameRow)
        group.addView(insetDivider())

        // Row 2: TTS Voice + inline preview pill (expanded 48dp hit box prevents accidental row selection)
        val voiceRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = dp(48)
            background = selectableRectDrawable()
            isClickable = true
            isFocusable = true
            setPadding(dp(14), dp(4), dp(6), dp(4))
            setOnClickListener { showVoiceSelectSheet() }
        }
        voiceRow.addView(TextView(this).apply {
            text = "播报音色"
            textSize = 14.5f
            setTextColor(colorOf(R.color.text_primary))
            setPadding(0, dp(9), 0, dp(9))
        }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

        valVoiceName = TextView(this).apply {
            textSize = 13.5f
            setTextColor(colorOf(R.color.text_secondary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setPadding(0, dp(9), 0, dp(9))
        }
        voiceRow.addView(valVoiceName, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = dp(4)
        })

        btnPreviewPill = TextView(this).apply {
            text = "试听"
            textSize = 12f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(colorOf(R.color.accent_blue_text))
            setBackgroundResource(R.drawable.bg_pill_ripple)
            gravity = Gravity.CENTER
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            contentDescription = "试听当前播报音色"
            setPadding(dp(12), dp(6), dp(12), dp(6))
            isClickable = true
            isFocusable = true
            setOnClickListener { toggleVoicePreview() }
        }
        val previewHitBox = FrameLayout(this).apply {
            minimumWidth = dp(48)
            minimumHeight = dp(48)
            setPadding(dp(6), dp(4), dp(8), dp(4))
            isClickable = true
            isFocusable = false
            setOnClickListener { btnPreviewPill.performClick() }
            addView(
                btnPreviewPill,
                FrameLayout.LayoutParams(
                    ViewGroup.LayoutParams.WRAP_CONTENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT,
                    Gravity.CENTER
                )
            )
            addOnLayoutChangeListener { v, _, _, _, _, _, _, _, _ ->
                if (v.width > 0 && v.height > 0) {
                    v.touchDelegate = TouchDelegate(Rect(0, 0, v.width, v.height), btnPreviewPill)
                }
            }
        }
        voiceRow.addView(
            previewHitBox,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        group.addView(voiceRow)
        group.addView(insetDivider())

        // Row 3: Personal rules entry (>=52dp touch target, sole entry point in voice settings)
        val (personalRulesRow, personalRulesVal) = buildSettingRow("个性化规则", "检测中") {
            personalRulesCountStale = true
            startActivity(VoicePersonalRulesActivity.createIntent(this))
        }
        personalRulesRow.minimumHeight = dp(52)
        valPersonalRules = personalRulesVal
        sectionPersonalRulesView = personalRulesRow
        group.addView(personalRulesRow)
        group.addView(insetDivider())

        // Row 4: EOU silence tolerance
        val (eouRow, eouVal) = buildSettingRow("说话停顿", "1.3 秒") { showEouSilenceSheet() }
        valEouSilence = eouVal
        group.addView(eouRow)
        group.addView(insetDivider())

        // Row 5: Soft-mute speech attempt reminder switch
        val (mutedRemRow, mutedRemVal) = buildSettingRow("静音时开口提醒", "已开启（软静音开口提醒）") {
            showMutedSpeechReminderSheet()
        }
        valMutedSpeechReminder = mutedRemVal
        group.addView(mutedRemRow)
        group.addView(insetDivider())

        // Row 6: Driving navigation broadcast interference filter
        val (navRow, navVal) = buildSettingRow("驾驶防干扰", "智能过滤导航（推荐）") { showNavFilterSheet() }
        valNavFilter = navVal
        group.addView(navRow)
        group.addView(insetDivider())

        // Row 7: End-to-end voice performance trace toggle (zero overhead when off)
        val (perfRow, perfVal) = buildSettingRow("性能耗时记录", "已关闭（零开销）") { showPerfTraceSheet() }
        valPerfTrace = perfVal
        sectionPerfTraceView = perfRow
        group.addView(perfRow)

        return group
    }

    private fun buildBargeInVoiceprintGroup(): LinearLayout {
        val group = settingsGroupContainer()

        // Row 1: Total barge-in switch (MaterialSwitch, 48dp hit target, instant persist)
        val toggleRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = dp(56)
            background = selectableRectDrawable()
            isClickable = true
            isFocusable = true
            setPadding(dp(14), dp(10), dp(10), dp(10))
            setOnClickListener {
                swAutoBargeIn.isChecked = !swAutoBargeIn.isChecked
            }
        }
        val toggleTextCol = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
        }
        toggleTextCol.addView(TextView(this).apply {
            text = "允许语音打断播报"
            textSize = 14.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(colorOf(R.color.text_primary))
        })
        tvAutoBargeInSub = TextView(this).apply {
            textSize = 12f
            setTextColor(colorOf(R.color.text_secondary))
            maxLines = 2
            setLineSpacing(0f, 1.35f)
            setPadding(0, dp(3), 0, 0)
        }
        toggleTextCol.addView(tvAutoBargeInSub)
        toggleRow.addView(
            toggleTextCol,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = dp(10)
            }
        )
        swAutoBargeIn = MaterialSwitch(this).apply {
            isClickable = false
            isFocusable = false
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            setOnCheckedChangeListener { _, checked ->
                if (updatingBargeInSwitch) return@setOnCheckedChangeListener
                VoiceModelPluginStore.setAutoBargeInEnabled(this@VoicePluginSettingsActivity, checked)
                if (VoiceSessionService.isRunning()) {
                    VoiceSessionService.sendCommand(
                        this@VoicePluginSettingsActivity,
                        VoiceSessionService.ACTION_REFRESH_PREFS
                    )
                }
                refreshBargeInVoiceprintCard()
            }
        }
        toggleRow.addView(swAutoBargeIn)
        group.addView(toggleRow)

        // Row 2: 3-tier sensitivity segmented control (collapses to GONE when Row 1 OFF)
        sensDivider = insetDivider()
        group.addView(sensDivider)

        sensSection = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(14), dp(12), dp(14), dp(12))
        }
        sensSection.addView(TextView(this).apply {
            text = "打断灵敏度"
            textSize = 13.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(colorOf(R.color.text_primary))
        })

        val segTrack = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            background = roundedRect(colorOf(R.color.bg_input), dp(10).toFloat())
            setPadding(dp(3), dp(3), dp(3), dp(3))
        }
        val tiers = listOf(
            VoiceBargeInConfig.BargeInSensitivity.CONSERVATIVE to "防误触",
            VoiceBargeInConfig.BargeInSensitivity.DEFAULT to "均衡",
            VoiceBargeInConfig.BargeInSensitivity.FLEXIBLE to "灵敏"
        )
        sensButtons = tiers.map { (tier, label) ->
            val btn = TextView(this).apply {
                text = label
                textSize = 13f
                gravity = Gravity.CENTER
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                minimumHeight = dp(44)
                isClickable = true
                isFocusable = true
                contentDescription = "打断灵敏度：$label"
                setOnClickListener {
                    VoiceModelPluginStore.setBargeInSensitivityEnum(this@VoicePluginSettingsActivity, tier)
                    if (VoiceSessionService.isRunning()) {
                        VoiceSessionService.sendCommand(
                            this@VoicePluginSettingsActivity,
                            VoiceSessionService.ACTION_REFRESH_PREFS
                        )
                    }
                    refreshBargeInVoiceprintCard()
                }
            }
            segTrack.addView(btn, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            tier to btn
        }
        sensSection.addView(
            segTrack,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = dp(8)
            }
        )

        val descRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, dp(8), 0, 0)
        }
        descRow.addView(View(this).apply {
            background = roundedRect(colorOf(R.color.accent_blue), dp(2).toFloat())
        }, LinearLayout.LayoutParams(dp(3), dp(16)).apply {
            marginEnd = dp(8)
        })
        tvSensDesc = TextView(this).apply {
            textSize = 12f
            setTextColor(colorOf(R.color.text_secondary))
            setLineSpacing(0f, 1.3f)
        }
        descRow.addView(tvSensDesc, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        sensSection.addView(descRow)
        group.addView(sensSection)

        // Row 3: On-device voiceprint protection (4-state card + privacy subtitle)
        group.addView(insetDivider())

        val vpSection = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(14), dp(12), dp(14), dp(14))
        }
        val vpHeader = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        vpIcon = ImageView(this).apply {
            setImageResource(R.drawable.ic_voice_speaker_id)
            setColorFilter(colorOf(R.color.accent_blue))
        }
        vpHeader.addView(vpIcon, LinearLayout.LayoutParams(dp(20), dp(20)).apply {
            marginEnd = dp(8)
        })
        vpHeader.addView(TextView(this).apply {
            text = "本人声纹"
            textSize = 14.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(colorOf(R.color.text_primary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
            marginEnd = dp(8)
        })
        tvVoiceprintBadge = TextView(this).apply {
            textSize = 11.5f
            setTypeface(typeface, Typeface.BOLD)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            fontFeatureSettings = "tnum"
            setPadding(dp(10), dp(4), dp(10), dp(4))
        }
        vpHeader.addView(tvVoiceprintBadge)
        vpSection.addView(vpHeader)

        vpSection.addView(TextView(this).apply {
            text = "声纹模型与模板仅存手机本地，不上传服务器"
            textSize = 11.5f
            setTextColor(colorOf(R.color.text_muted))
            setPadding(0, dp(4), 0, 0)
        })

        vpBodyContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, dp(10), 0, 0)
        }
        vpSection.addView(vpBodyContainer)
        sectionVoiceprintView = vpSection
        group.addView(vpSection)

        return group
    }

    private fun buildModelsGroup(): LinearLayout {
        val group = settingsGroupContainer()

        packsContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
        }
        group.addView(packsContainer)
        group.addView(insetDivider())

        val (mirrorRow, mirrorVal) = buildSettingRow("镜像源列表", "自动竞速") { showMirrorSheet() }
        valMirrorHost = mirrorVal
        group.addView(mirrorRow)

        return group
    }

    private fun buildPcRouteGroup(): LinearLayout {
        val group = settingsGroupContainer()
        val (engineRow, engineVal) = buildSettingRow("对话模式", "轻量助手（默认）") { showEngineModeSheet() }
        valEngineMode = engineVal
        group.addView(engineRow)
        group.addView(insetDivider())
        val (routeRow, routeVal) = buildSettingRow("模型来源", "检测中") { showPcRouteSheet() }
        valPcRoute = routeVal
        group.addView(routeRow)
        return group
    }

    private fun buildUninstallCard(): LinearLayout {
        uninstallCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_settings_group)
            visibility = View.GONE
            layoutParams = lp(top = 18)
        }
        tvUninstallLabel = TextView(this).apply {
            text = "清理离线模型"
            textSize = 14f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(colorOf(R.color.danger_text))
            gravity = Gravity.CENTER
            background = selectableRectDrawable()
            isClickable = true
            isFocusable = true
            setPadding(dp(14), dp(13), dp(14), dp(13))
            setOnClickListener { confirmUninstallAll() }
        }
        uninstallCard.addView(
            tvUninstallLabel,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        return uninstallCard
    }

    private fun sectionHeader(title: String): TextView = TextView(this).apply {
        text = title
        textSize = 12f
        setTypeface(typeface, Typeface.BOLD)
        setTextColor(colorOf(R.color.text_muted))
        setPadding(dp(4), dp(18), dp(4), dp(6))
    }

    private fun settingsGroupContainer(): LinearLayout = LinearLayout(this).apply {
        orientation = LinearLayout.VERTICAL
        setBackgroundResource(R.drawable.bg_settings_group)
    }

    private fun buildSettingRow(
        label: String,
        initialValue: String,
        onClick: () -> Unit
    ): Pair<LinearLayout, TextView> {
        val row = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            background = selectableRectDrawable()
            isClickable = true
            isFocusable = true
            setPadding(dp(14), dp(13), dp(14), dp(13))
            setOnClickListener { onClick() }
        }
        val tvLabel = TextView(this).apply {
            text = label
            textSize = 14.5f
            setTextColor(colorOf(R.color.text_primary))
        }
        val tvValue = TextView(this).apply {
            text = initialValue
            textSize = 13.5f
            setTextColor(colorOf(R.color.text_secondary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            gravity = Gravity.END
        }
        val tvArrow = TextView(this).apply {
            text = "›"
            textSize = 17f
            setTextColor(colorOf(R.color.text_muted))
            setPadding(dp(6), 0, 0, 0)
        }
        row.addView(tvLabel, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = dp(12)
        })
        row.addView(tvValue, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        row.addView(tvArrow)
        return row to tvValue
    }

    private fun dividerLine(): View = View(this).apply {
        setBackgroundColor(colorOf(R.color.border_subtle))
        layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 1)
    }

    private fun insetDivider(): View = View(this).apply {
        setBackgroundColor(colorOf(R.color.border_subtle))
        layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 1).apply {
            marginStart = dp(14)
        }
    }

    private fun refreshUi() {
        val assistantName = VoiceModelPluginStore.getAssistantName(this)
        val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this)
        val activeId = VoiceModelPluginStore.getActivePackId(this)
        val installedIds = VoiceModelPluginStore.installedPackIds(this)
        val hasInstalled = VoiceModelPluginStore.hasAnyInstalledPack(this)
        val diskMB = VoiceModelPluginStore.totalDiskUsageBytes(this) / (1024.0 * 1024.0)
        val eouMs = VoiceModelPluginStore.getEouSilenceMs(this)
        val silenceSec = eouMs / 1000.0
        val stInstall = VoiceModelPluginStore.installState.value
        val installing = stInstall.active
        val installPaused = stInstall.paused
        val installFailed = !installing && !installPaused && stInstall.errorMessage.isNotEmpty()
        val coldPartialPack = if (!installing && !installPaused && !installFailed) {
            VoiceModelPluginStore.BUILTIN_PACKS.firstOrNull { p ->
                p.id !in installedIds && VoiceModelPluginStore.getPackPartialBytes(this, p) > 0L
            }
        } else null
        val effectivePaused = installPaused || coldPartialPack != null
        val effectivePausedPackName = if (installPaused) {
            stInstall.packName.ifBlank { "离线语音模型" }
        } else {
            coldPartialPack?.displayName.orEmpty().ifBlank { "离线语音模型" }
        }

        // Hero card
        val pc = cachedPcStatus
        val isDirectMain = VoiceModelPluginStore.getEngineMode(this) == VoiceModelPluginStore.ENGINE_DIRECT_MAIN
        val gatewayDown = !isDirectMain && pc != null && pc.enabled && !pc.gatewayReachable
        heroTitle.text = if (hasInstalled) {
            "$assistantName · 语音通话已启用"
        } else {
            "$assistantName · 尚未安装离线模型"
        }
        heroSub.text = when {
            installing -> stInstall.packName.ifBlank { "离线语音模型" }
            effectivePaused -> "$effectivePausedPackName · 已保留断点进度"
            installFailed -> "${stInstall.packName.ifBlank { "离线语音模型" }} · 下载中断"
            pcStatusLoading -> "正在检查电脑端连接..."
            gatewayDown -> pc?.hint?.ifBlank { "电脑端本地模型网关未启动，请先启动本地模型代理服务" }
                ?: "电脑端本地模型网关未启动，请先启动本地模型代理服务"
            pc != null && pc.enabled -> {
                if (pc.routeMode == "external") {
                    "自定义外部模型 · ${shortModelLabel(pc.model)}"
                } else {
                    "按会话自动分配轻量助手 · 默认 ${shortModelLabel(pc.model)}"
                }
            }
            pc != null -> "电脑端未配置模型，点下方「模型来源」选择"
            pcStatusError.isNotBlank() -> "未连接电脑 · 仍可管理离线模型"
            else -> "安装后会话输入框旁自动出现通话按钮"
        }
        val ready = hasInstalled && (pc == null || (pc.enabled && !gatewayDown))
        heroBadge.fontFeatureSettings = "tnum"
        heroBadge.text = when {
            installing || effectivePaused -> VoiceModelDownloadLogic.formatBadgeText(
                active = installing,
                paused = effectivePaused,
                verifying = stInstall.verifying,
                bytesDone = if (installing || installPaused) stInstall.bytesDone else coldPartialPack?.let { VoiceModelPluginStore.getPackPartialBytes(this, it) } ?: 0L,
                bytesTotal = if (installing || installPaused) stInstall.bytesTotal else coldPartialPack?.let { VoiceModelPluginStore.getPackExpectedTotalBytes(it) } ?: 0L
            )
            installFailed -> "下载失败"
            !hasInstalled -> "未安装"
            gatewayDown -> "网关未启动"
            else -> "已就绪"
        }
        val badgeTextColor = when {
            installing -> colorOf(R.color.accent_blue_text)
            effectivePaused -> colorOf(R.color.status_amber_text)
            installFailed -> colorOf(R.color.danger_text)
            ready -> colorOf(R.color.status_green_text)
            hasInstalled -> colorOf(R.color.status_amber_text)
            else -> colorOf(R.color.text_muted)
        }
        val badgeTintColor = when {
            installing -> colorOf(R.color.accent_blue)
            effectivePaused -> colorOf(R.color.status_amber)
            installFailed -> colorOf(R.color.danger_fill)
            ready -> colorOf(R.color.status_green)
            hasInstalled -> colorOf(R.color.status_amber)
            else -> colorOf(R.color.text_muted)
        }
        heroBadge.setTextColor(badgeTextColor)
        heroBadge.background = roundedRect(withAlpha(badgeTintColor, 24), dp(99).toFloat())
        heroIcon.setColorFilter(if (hasInstalled) colorOf(R.color.status_green) else colorOf(R.color.accent_blue))
        if (coldPartialPack != null) {
            heroDownloadPanel.root.visibility = View.VISIBLE
            bindUnifiedDownloadPanel(
                panel = heroDownloadPanel,
                bindingTag = "cold:${coldPartialPack.id}",
                active = false,
                paused = true,
                verifying = false,
                bytesDone = VoiceModelPluginStore.getPackPartialBytes(this, coldPartialPack),
                bytesTotal = VoiceModelPluginStore.getPackExpectedTotalBytes(coldPartialPack),
                speedBps = 0L,
                stageHint = "",
                errorMessage = "",
                hasPartialCache = true,
                onPause = {},
                onResumeOrRetry = { ensurePrivacyConsentThenInstall(coldPartialPack) },
                onCancel = {
                    VoiceModelPluginStore.cancelBackgroundInstall(this, explicitPackId = coldPartialPack.id)
                    refreshUi()
                },
                onMirror = { showMirrorSheet() }
            )
        } else if (!installing && !installPaused && !installFailed) {
            heroDownloadPanel.root.visibility = View.GONE
        }

        // Grouped values
        valAssistantName.text = assistantName
        valVoiceName.text = voiceOpt.shortLabel
        val activeHostId = AgyChatApp.instance.getActiveHostId()
        val cachedPersonalRules = VoicePersonalRulesCache.load(this, activeHostId)
        valPersonalRules.text = if (pc == null && pcStatusLoading && cachedPersonalRules == null) {
            "检测中"
        } else {
            val rulesCount = if (personalRulesCountStale) {
                cachedPersonalRules?.personalRules?.size
            } else {
                pc?.personalRulesCount
            }
            val rulesEnabledCount = if (personalRulesCountStale) {
                cachedPersonalRules?.personalRules?.count { it.enabled }
            } else {
                pc?.personalRulesEnabledCount
            }
            VoicePersonalRulesLogic.formatSettingsEntrySummary(
                personalRulesCount = rulesCount,
                personalRulesEnabledCount = rulesEnabledCount,
                cached = cachedPersonalRules,
                serverReachable = pc != null || pcStatusLoading
            )
        }
        valEouSilence.text = if (eouMs % 100L == 0L) {
            String.format(Locale.US, "%.1f 秒", silenceSec)
        } else {
            String.format(Locale.US, "%.2f 秒", silenceSec)
        }
        refreshBargeInVoiceprintCard()
        valMutedSpeechReminder.text = VoiceModelPluginStore.getMutedSpeechReminderSummary(this)
        valNavFilter.text = VoiceModelPluginStore.getNavFilterSummary(this)
        valPerfTrace.text = VoiceModelPluginStore.getPerfTraceSummary(this)

        valMirrorHost.text = VoiceModelPluginStore.getMirrorListSummary(this)
        valEngineMode.text = VoiceModelPluginStore.getEngineModeShortLabel(this)

        valPcRoute.text = when {
            isDirectMain -> "主会话直通（无需额外模型）"
            pcStatusLoading -> "检测中"
            gatewayDown -> "本地网关未启动"
            pc != null && pc.enabled -> {
                if (pc.routeMode == "external") {
                    "外部 · ${shortModelLabel(pc.model)}"
                } else {
                    "自动 · 按会话分配"
                }
            }
            pc != null -> "未配置"
            else -> "未连接"
        }

        // Model rows
        packsContainer.removeAllViews()
        packRowPills.clear()
        VoiceModelPluginStore.BUILTIN_PACKS.forEachIndexed { idx, pack ->
            if (idx > 0) packsContainer.addView(insetDivider())
            val isInst = pack.id in installedIds
            val isAct = pack.id == activeId && isInst

            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                background = selectableRectDrawable()
                isClickable = !installing
                isFocusable = !installing
                setPadding(dp(14), dp(12), dp(14), dp(12))
                setOnClickListener {
                    if (installing) return@setOnClickListener
                    onModelRowClicked(pack, isInst, isAct)
                }
            }

            val leftCol = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
            }
            leftCol.addView(TextView(this).apply {
                text = pack.displayName
                textSize = 14.5f
                setTextColor(colorOf(R.color.text_primary))
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
            })
            leftCol.addView(TextView(this).apply {
                text = if (isInst) {
                    "约 ${pack.totalSizeMB} MB · 覆盖更新保留"
                } else {
                    "约 ${pack.totalSizeMB} MB · 端侧离线听写"
                }
                textSize = 12f
                setTextColor(colorOf(R.color.text_secondary))
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                setPadding(0, dp(2), 0, 0)
            })
            row.addView(leftCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = dp(10)
            })

            val partialBytes = if (!isInst) VoiceModelPluginStore.getPackPartialBytes(this, pack) else 0L
            val isThisActive = installing && stInstall.packId == pack.id
            val isThisPaused = installPaused && stInstall.packId == pack.id
            val pillText = when {
                isThisActive -> VoiceModelDownloadLogic.formatBadgeText(
                    active = true,
                    paused = false,
                    verifying = stInstall.verifying,
                    bytesDone = stInstall.bytesDone,
                    bytesTotal = stInstall.bytesTotal
                )
                isThisPaused -> "已暂停"
                isAct -> "已安装"
                isInst -> "启用"
                partialBytes > 0L -> "继续续传"
                else -> "下载"
            }
            val pillTextColor = when {
                isThisPaused -> colorOf(R.color.status_amber_text)
                isAct -> colorOf(R.color.status_green_text)
                else -> colorOf(R.color.accent_blue_text)
            }
            val pillTintColor = when {
                isThisPaused -> colorOf(R.color.status_amber)
                isAct -> colorOf(R.color.status_green)
                else -> colorOf(R.color.accent_blue)
            }
            val pill = TextView(this).apply {
                text = pillText
                textSize = 12f
                fontFeatureSettings = "tnum"
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(pillTextColor)
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                background = roundedRect(withAlpha(pillTintColor, 24), dp(99).toFloat())
                setPadding(dp(12), dp(5), dp(12), dp(5))
            }
            row.addView(pill)
            packRowPills[pack.id] = pill
            packsContainer.addView(row)
        }

        // Uninstall danger row
        if (hasInstalled || diskMB > 0.1) {
            uninstallCard.visibility = View.VISIBLE
            tvUninstallLabel.text = String.format(Locale.US, "清理离线模型 (%.1f MB)", diskMB)
        } else {
            uninstallCard.visibility = View.GONE
        }
    }

    private fun shortModelLabel(raw: String): String {
        val clean = raw.trim()
        if (clean.isEmpty()) return "默认模型"
        return clean.substringAfterLast('/').take(26)
    }

    private fun onModelRowClicked(
        pack: VoiceModelPluginStore.VoiceModelPack,
        isInstalled: Boolean,
        isActive: Boolean
    ) {
        when {
            isInstalled && !isActive -> {
                VoiceModelPluginStore.setActivePackId(this, pack.id)
                refreshUi()
                Toast.makeText(this, "已切换为 ${pack.displayName}", Toast.LENGTH_SHORT).show()
            }
            isActive -> {
                showTrackedSheet {
                    ThemeHelper.showActionSheet(
                        context = this,
                        title = pack.displayName,
                        subtitle = "当前已启用 · 约 ${pack.totalSizeMB} MB",
                        options = listOf(
                            ThemeHelper.SheetAction(
                                title = "重新校验并修复模型",
                                subtitle = "仅在识别异常时重新下载校验",
                                onClick = { ensurePrivacyConsentThenInstall(pack) }
                            )
                        )
                    )
                }
            }
            else -> ensurePrivacyConsentThenInstall(pack)
        }
    }

    private fun observeInstallState() {
        scope.launch {
            VoiceModelPluginStore.installState.collectLatest { st ->
                if (!isActivityAlive()) return@collectLatest
                val stateKey = "${st.active}:${st.paused}:${st.verifying}:${st.packId}:${st.errorMessage.isNotEmpty()}"
                val stateTransition = lastObservedInstallKey != stateKey
                lastObservedInstallKey = stateKey
                val showPanel = st.active || st.paused || st.errorMessage.isNotEmpty()
                if (showPanel) {
                    val pack = VoiceModelPluginStore.BUILTIN_PACKS.firstOrNull { it.id == st.packId }
                        ?: VoiceModelPluginStore.BUILTIN_PACKS.first()
                    heroDownloadPanel.root.visibility = View.VISIBLE
                    bindUnifiedDownloadPanel(
                        panel = heroDownloadPanel,
                        bindingTag = pack.id,
                        active = st.active,
                        paused = st.paused,
                        verifying = st.verifying,
                        bytesDone = st.bytesDone,
                        bytesTotal = st.bytesTotal,
                        speedBps = st.speedBps,
                        stageHint = st.stage,
                        errorMessage = st.errorMessage,
                        hasPartialCache = st.hasPartialCache,
                        onPause = {
                            VoiceModelPluginStore.pauseBackgroundInstall(this@VoicePluginSettingsActivity)
                        },
                        onResumeOrRetry = {
                            VoiceModelPluginStore.startBackgroundInstall(this@VoicePluginSettingsActivity, pack)
                        },
                        onCancel = {
                            VoiceModelPluginStore.cancelBackgroundInstall(this@VoicePluginSettingsActivity)
                        },
                        onMirror = { showMirrorSheet() }
                    )
                    val liveBadge = if (st.errorMessage.isNotEmpty() && !st.active && !st.paused) {
                        "下载失败"
                    } else {
                        VoiceModelDownloadLogic.formatBadgeText(
                            active = st.active,
                            paused = st.paused,
                            verifying = st.verifying,
                            bytesDone = st.bytesDone,
                            bytesTotal = st.bytesTotal
                        )
                    }
                    heroBadge.text = liveBadge
                    if (st.active && st.packId.isNotBlank()) {
                        packRowPills[st.packId]?.text = liveBadge
                    }
                    if (stateTransition) refreshUi()
                } else {
                    if (st.completedPackId.isNotEmpty()) {
                        VoiceModelPluginStore.clearInstallFeedback()
                        Toast.makeText(this@VoicePluginSettingsActivity, "离线模型已就绪，进入会话即可语音通话", Toast.LENGTH_LONG).show()
                    }
                    // Always invoke refreshUi() on transition/idle so cold-reentry .part detection stays authoritative.
                    if (stateTransition || st.completedPackId.isNotEmpty()) {
                        refreshUi()
                    }
                }
            }
        }
        scope.launch {
            VoiceModelPluginStore.speakerModelInstallState.collectLatest { st ->
                if (!isActivityAlive()) return@collectLatest
                val key = "${st.active}:${st.paused}:${st.verifying}:${st.errorMessage.isNotEmpty()}"
                val transitioned = lastObservedSpeakerKey != key
                lastObservedSpeakerKey = key
                if (!st.active && !st.paused && st.completed) {
                    VoiceModelPluginStore.clearSpeakerModelFeedback()
                    Toast.makeText(
                        this@VoicePluginSettingsActivity,
                        "声纹模型已就绪，点击「开始录入声纹」完成录入",
                        Toast.LENGTH_LONG
                    ).show()
                }
                if (st.active || st.paused || transitioned || st.completed || st.errorMessage.isNotEmpty()) {
                    refreshBargeInVoiceprintCard()
                }
            }
        }
    }

    override fun onRequestPermissionsResult(
        requestCode: Int,
        permissions: Array<out String>,
        grantResults: IntArray
    ) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        if (requestCode == VoiceprintEnrollSheetHelper.REQ_RECORD_AUDIO_ENROLL) {
            val granted = grantResults.isNotEmpty() && grantResults[0] == PackageManager.PERMISSION_GRANTED
            if (granted && isActivityAlive()) {
                openVoiceprintEnrollSheet(pendingEnrollVerifyMode)
            } else if (isActivityAlive()) {
                Toast.makeText(this, "需要麦克风权限才能录入本人声纹", Toast.LENGTH_SHORT).show()
            }
        }
    }

    private fun refreshBargeInVoiceprintCard() {
        if (!::swAutoBargeIn.isInitialized) return
        val night = ThemeHelper.isNightMode(this)
        val bargeEnabled = VoiceModelPluginStore.isAutoBargeInEnabled(this)
        val sens = VoiceModelPluginStore.getBargeInSensitivityEnum(this)

        // Row 1
        updatingBargeInSwitch = true
        if (swAutoBargeIn.isChecked != bargeEnabled) {
            swAutoBargeIn.isChecked = bargeEnabled
        }
        updatingBargeInSwitch = false
        tvAutoBargeInSub.text = if (bargeEnabled) {
            "AI 播报时开口说话可自动打断并切入收音"
        } else {
            "已关闭语音打断，播报期间仅支持点按「停止播报」或按住长说"
        }
        (swAutoBargeIn.parent as? View)?.contentDescription =
            "允许语音打断播报，${if (bargeEnabled) "已开启" else "已关闭"}"

        // Row 2: collapse cleanly when total switch is OFF
        val sensVis = if (bargeEnabled) View.VISIBLE else View.GONE
        sensDivider.visibility = sensVis
        sensSection.visibility = sensVis
        if (bargeEnabled) {
            val selectedFill = Color.parseColor("#2563EB")
            val rippleColor = ColorStateList.valueOf(withAlpha(colorOf(R.color.accent_blue), 36))
            sensButtons.forEach { (tier, btn) ->
                val selected = tier == sens
                if (selected) {
                    val shape = roundedRect(selectedFill, dp(8).toFloat())
                    btn.background = InsetDrawable(shape, 0, dp(3), 0, dp(3))
                    btn.setPadding(dp(6), dp(8), dp(6), dp(8))
                    btn.setTextColor(Color.WHITE)
                    btn.setTypeface(null, Typeface.BOLD)
                } else {
                    val mask = roundedRect(Color.WHITE, dp(8).toFloat())
                    val ripple = RippleDrawable(rippleColor, null, mask)
                    btn.background = InsetDrawable(ripple, 0, dp(3), 0, dp(3))
                    btn.setPadding(dp(6), dp(8), dp(6), dp(8))
                    btn.setTextColor(colorOf(R.color.text_secondary))
                    btn.setTypeface(null, Typeface.NORMAL)
                }
                btn.isSelected = selected
            }
            tvSensDesc.text = when (sens) {
                VoiceBargeInConfig.BargeInSensitivity.CONSERVATIVE ->
                    "车载 / 高噪推荐 · 强过滤车噪、电视与旁人交谈，需靠近麦克风清晰开口才打断"
                VoiceBargeInConfig.BargeInSensitivity.DEFAULT ->
                    "均衡推荐 · 兼顾响应速度与抗误触，适合日常办公与居家环境"
                VoiceBargeInConfig.BargeInSensitivity.FLEXIBLE ->
                    "安静室内推荐 · 轻声开口即可快速打断播报，外放或嘈杂环境易误触"
            }
        }

        // Row 3: Voiceprint 4-state card
        val isBeta = BuildConfig.IS_VOICE_BETA && VoicePluginProvider.isSupportedInBuild()
        val spState = VoiceModelPluginStore.speakerModelInstallState.value
        val modelInstalled = isBeta && VoiceModelPluginStore.isSpeakerModelInstalled(this)
        val enrolledCount = if (modelInstalled) VoiceprintStore.enrolledSampleCount(this) else 0
        val vpEnabled = VoiceModelPluginStore.isVoiceprintEnabled(this)
        val speakerFilterEnabled = VoiceModelPluginStore.isVoiceprintSpeakerFilterEnabled(this)
        val ignoreToneEnabled = VoiceModelPluginStore.isVoiceprintIgnoreToneEnabled(this)

        // Exact WCAG AA pill helpers from voice_bargein_voiceprint_ui_design.md & voiceprint_speaker_filter_ui_design.md
        fun applyBadge(text: String, lightFg: String, lightBg: String, darkFg: String, darkBg: String) {
            tvVoiceprintBadge.text = text
            tvVoiceprintBadge.setTextColor(Color.parseColor(if (night) darkFg else lightFg))
            tvVoiceprintBadge.background = roundedRect(
                Color.parseColor(if (night) darkBg else lightBg),
                dp(99).toFloat()
            )
        }

        fun makeActionPill(
            label: String,
            fgHex: String,
            bgHex: String,
            strokeHex: String? = null,
            minH: Int = 44,
            horizPadDp: Int = 12,
            bold: Boolean = true,
            onClick: () -> Unit
        ): TextView {
            val fill = Color.parseColor(bgHex)
            val bgDrawable = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = dp(10).toFloat()
                setColor(fill)
                if (strokeHex != null) {
                    setStroke(dp(1).coerceAtLeast(1), Color.parseColor(strokeHex))
                }
            }
            val mask = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = dp(10).toFloat()
                setColor(Color.WHITE)
            }
            val ripple = RippleDrawable(
                ColorStateList.valueOf(withAlpha(Color.parseColor(fgHex), 36)),
                bgDrawable,
                mask
            )
            return TextView(this).apply {
                text = label
                textSize = 13f
                setTypeface(null, if (bold) Typeface.BOLD else Typeface.NORMAL)
                setTextColor(Color.parseColor(fgHex))
                gravity = Gravity.CENTER
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                minimumHeight = dp(minH)
                background = ripple
                setPadding(dp(horizPadDp), dp(8), dp(horizPadDp), dp(8))
                isClickable = true
                isFocusable = true
                setOnClickListener { onClick() }
            }
        }

        fun addVpSectionDivider(topDp: Int = 10, bottomDp: Int = 10) {
            vpBodyContainer.addView(
                View(this).apply {
                    setBackgroundColor(colorOf(R.color.border_subtle))
                },
                LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    dp(1).coerceAtLeast(1)
                ).apply {
                    topMargin = dp(topDp)
                    bottomMargin = dp(bottomDp)
                }
            )
        }

        fun addVoiceprintSwitchRow(
            title: String,
            subtitle: String,
            checked: Boolean,
            enabled: Boolean = true,
            dimmed: Boolean = false,
            indentStartDp: Int = 0,
            bottomMarginDp: Int = 8,
            onDisabledClick: (() -> Unit)? = null,
            onToggle: ((Boolean) -> Unit)? = null
        ) {
            val rowContent = roundedRect(colorOf(R.color.bg_input), dp(10).toFloat())
            val rowMask = roundedRect(Color.WHITE, dp(10).toFloat())
            val rowRipple = RippleDrawable(
                ColorStateList.valueOf(withAlpha(colorOf(R.color.accent_blue), 32)),
                rowContent,
                rowMask
            )
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                minimumHeight = dp(52)
                background = rowRipple
                alpha = if (dimmed) 0.64f else 1f
                isClickable = true
                isFocusable = true
                contentDescription = if (enabled) {
                    "$title，${if (checked) "已开启" else "已关闭"}"
                } else {
                    "$title，$subtitle"
                }
                setPadding(dp(12), dp(8), dp(8), dp(8))
            }
            val textCol = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
            }
            textCol.addView(TextView(this).apply {
                text = title
                textSize = 13.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(colorOf(R.color.text_primary))
            })
            textCol.addView(TextView(this).apply {
                text = subtitle
                textSize = 12f
                setTextColor(colorOf(R.color.text_secondary))
                setLineSpacing(0f, 1.32f)
                setPadding(0, dp(3), 0, 0)
            })
            row.addView(
                textCol,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = dp(10)
                }
            )
            val sw = MaterialSwitch(this).apply {
                isChecked = checked
                isEnabled = enabled
                isClickable = false
                isFocusable = false
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            }
            if (enabled && onToggle != null) {
                sw.setOnCheckedChangeListener { _, isNow ->
                    row.contentDescription = "$title，${if (isNow) "已开启" else "已关闭"}"
                    onToggle(isNow)
                }
                row.setOnClickListener { sw.isChecked = !sw.isChecked }
            } else {
                row.setOnClickListener { onDisabledClick?.invoke() }
            }
            row.addView(sw)
            vpBodyContainer.addView(
                row,
                LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply {
                    marginStart = dp(indentStartDp)
                    bottomMargin = dp(bottomMarginDp)
                }
            )
        }

        fun showBetaVersionInfoSheet() {
            showTrackedSheet {
                ThemeHelper.showConfirmSheet(
                    context = this,
                    title = "端侧声纹版本说明",
                    message = "当前安装的是轻量正式版（Standard），不包含离线语音与声纹引擎。\n\n如需使用端侧声纹防误打断与本人音色识别功能，可在「设置 → 实验性功能 / 版本更新」切换至语音 Beta 版（同包名平滑升级，不丢失已有主机配置）。",
                    positiveText = "知道了",
                    negativeText = null,
                    onPositive = {}
                )
            }
        }

        when {
            // State A: Standard build unavailable
            !isBeta -> {
                vpIcon.setColorFilter(colorOf(R.color.text_muted))
                applyBadge("仅体验版", "#475569", "#EEF2F7", "#CBD5E1", "#1F2736")
                val layoutKey = "A:$night"
                if (lastVpLayoutKey != layoutKey) {
                    lastVpLayoutKey = layoutKey
                    vpDownloadPanel = null
                    vpBodyContainer.removeAllViews()
                    vpBodyContainer.addView(TextView(this).apply {
                        text = "端侧声纹识别依赖离线语音引擎，仅在语音 Beta 版可用"
                        textSize = 12.5f
                        setTextColor(colorOf(R.color.text_secondary))
                        setLineSpacing(0f, 1.35f)
                    })
                    val linkBtn = makeActionPill(
                        label = "查看版本说明",
                        fgHex = if (night) "#60A5FA" else "#1D4ED8",
                        bgHex = if (night) "#243B82F6" else "#EFF6FF",
                        minH = 44
                    ) { showBetaVersionInfoSheet() }
                    vpBodyContainer.addView(
                        linkBtn,
                        LinearLayout.LayoutParams(
                            ViewGroup.LayoutParams.WRAP_CONTENT,
                            ViewGroup.LayoutParams.WRAP_CONTENT
                        ).apply { topMargin = dp(10) }
                    )
                    addVpSectionDivider(topDp = 12, bottomDp = 10)
                    addVoiceprintSwitchRow(
                        title = "仅本人可语音对话",
                        subtitle = "录入本人声纹后可开启（仅语音 Beta 版可用）",
                        checked = false,
                        enabled = false,
                        dimmed = true,
                        bottomMarginDp = 0,
                        onDisabledClick = { showBetaVersionInfoSheet() }
                    )
                }
            }

            // State B2 / B2-paused / B3: Unified download / paused / failed panel
            spState.active || spState.paused || (!modelInstalled && spState.errorMessage.isNotEmpty()) -> {
                val isFailed = !spState.active && !spState.paused && spState.errorMessage.isNotEmpty()
                when {
                    spState.active -> {
                        vpIcon.setColorFilter(colorOf(R.color.accent_blue))
                        val badgeText = VoiceModelDownloadLogic.formatBadgeText(
                            active = true,
                            paused = false,
                            verifying = spState.verifying,
                            bytesDone = spState.bytesDone,
                            bytesTotal = spState.bytesTotal
                        )
                        applyBadge(badgeText, "#1D4ED8", "#EFF6FF", "#93C5FD", "#172554")
                    }
                    spState.paused -> {
                        vpIcon.setColorFilter(Color.parseColor(if (night) "#FBBF24" else "#D97706"))
                        applyBadge("已暂停", "#92400E", "#FFFBEB", "#FCD34D", "#2E2009")
                    }
                    else -> {
                        vpIcon.setColorFilter(Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"))
                        applyBadge("下载失败", "#B91C1C", "#FEF2F2", "#FCA5A5", "#29EF4444")
                    }
                }
                val layoutKey = "DL:$night"
                val panel = if (lastVpLayoutKey == layoutKey && vpDownloadPanel != null) {
                    vpDownloadPanel!!
                } else {
                    lastVpLayoutKey = layoutKey
                    vpBodyContainer.removeAllViews()
                    createUnifiedDownloadPanel().also { created ->
                        vpDownloadPanel = created
                        vpBodyContainer.addView(created.root)
                        addVpSectionDivider(topDp = 10, bottomDp = 10)
                        addVoiceprintSwitchRow(
                            title = "仅本人可语音对话",
                            subtitle = "录入本人声纹后可开启",
                            checked = false,
                            enabled = false,
                            dimmed = true,
                            bottomMarginDp = 0,
                            onDisabledClick = {
                                val cur = VoiceModelPluginStore.speakerModelInstallState.value
                                if (cur.active) {
                                    Toast.makeText(
                                        this,
                                        "声纹模型正在下载中，完成后即可录入本人声纹",
                                        Toast.LENGTH_SHORT
                                    ).show()
                                } else {
                                    startSpeakerModelDownloadWithNetworkCheck()
                                }
                            }
                        )
                    }
                }
                bindUnifiedDownloadPanel(
                    panel = panel,
                    bindingTag = "speaker",
                    active = spState.active,
                    paused = spState.paused,
                    verifying = spState.verifying,
                    bytesDone = spState.bytesDone,
                    bytesTotal = spState.bytesTotal,
                    speedBps = spState.speedBps,
                    stageHint = spState.stage,
                    errorMessage = if (isFailed) spState.errorMessage else "",
                    hasPartialCache = spState.hasPartialCache,
                    onPause = {
                        VoiceModelPluginStore.pauseSpeakerModelDownload(this)
                        refreshBargeInVoiceprintCard()
                    },
                    onResumeOrRetry = {
                        startSpeakerModelDownloadWithNetworkCheck()
                    },
                    onCancel = {
                        VoiceModelPluginStore.cancelSpeakerModelDownload(this)
                        refreshBargeInVoiceprintCard()
                    },
                    onMirror = { showMirrorSheet() }
                )
            }

            // State B1: Model not downloaded (supports resuming pre-existing .part on cold re-entry)
            !modelInstalled -> {
                val partialBytes = VoiceModelPluginStore.getSpeakerModelPartialBytes(this)
                val hasPart = partialBytes > 0L
                vpIcon.setColorFilter(Color.parseColor(if (night) "#FBBF24" else "#92400E"))
                applyBadge(
                    if (hasPart) "已暂停" else "未下载 28MB",
                    "#92400E",
                    "#FFFBEB",
                    "#FCD34D",
                    "#2E2009"
                )
                val layoutKey = "B1:$night:$hasPart:${partialBytes / (100 * 1024)}"
                if (lastVpLayoutKey != layoutKey) {
                    lastVpLayoutKey = layoutKey
                    vpDownloadPanel = null
                    vpBodyContainer.removeAllViews()
                    if (hasPart) {
                        val panel = createUnifiedDownloadPanel()
                        vpDownloadPanel = panel
                        vpBodyContainer.addView(panel.root)
                        bindUnifiedDownloadPanel(
                            panel = panel,
                            active = false,
                            paused = true,
                            verifying = false,
                            bytesDone = partialBytes,
                            bytesTotal = VoiceModelPluginStore.SPEAKER_MODEL_ARTIFACT.sizeBytes,
                            speedBps = 0L,
                            stageHint = "",
                            errorMessage = "",
                            hasPartialCache = true,
                            onPause = {},
                            onResumeOrRetry = { startSpeakerModelDownloadWithNetworkCheck() },
                            onCancel = {
                                VoiceModelPluginStore.cancelSpeakerModelDownload(this)
                                lastVpLayoutKey = ""
                                refreshBargeInVoiceprintCard()
                            },
                            onMirror = { showMirrorSheet() }
                        )
                    } else {
                        vpBodyContainer.addView(TextView(this).apply {
                            text = "按需下载离线声纹模型（约 28 MB），录入后可开启防打断与仅本人语音对话"
                            textSize = 12.5f
                            setTextColor(colorOf(R.color.text_secondary))
                            setLineSpacing(0f, 1.35f)
                        })
                        val dlRow = LinearLayout(this).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.END
                            setPadding(0, dp(6), 0, 0)
                        }
                        val dlBtn = TextView(this)
                        styleDownloadCapsuleButton(
                            dlBtn,
                            "下载声纹模型 (28 MB)",
                            CapsuleBtnTone.PRIMARY_BLUE,
                            night
                        ) { startSpeakerModelDownloadWithNetworkCheck() }
                        dlRow.addView(dlBtn)
                        vpBodyContainer.addView(dlRow)
                    }
                    addVpSectionDivider(topDp = 10, bottomDp = 10)
                    addVoiceprintSwitchRow(
                        title = "仅本人可语音对话",
                        subtitle = "录入本人声纹后可开启",
                        checked = false,
                        enabled = false,
                        dimmed = true,
                        bottomMarginDp = 0,
                        onDisabledClick = { startSpeakerModelDownloadWithNetworkCheck() }
                    )
                }
            }

            // State C: Installed, not enrolled
            enrolledCount < VoiceprintMatcher.MIN_ENROLL_SAMPLES -> {
                vpIcon.setColorFilter(colorOf(R.color.accent_blue))
                applyBadge("未录入", "#1D4ED8", "#EFF6FF", "#60A5FA", "#243B82F6")
                val layoutKey = "C:$night"
                if (lastVpLayoutKey != layoutKey) {
                    lastVpLayoutKey = layoutKey
                    vpDownloadPanel = null
                    vpBodyContainer.removeAllViews()
                    vpBodyContainer.addView(TextView(this).apply {
                        text = "离线声纹模型已就绪，朗读 3~5 句完成本人声纹录入（约 15 秒）"
                        textSize = 12.5f
                        setTextColor(colorOf(R.color.text_secondary))
                        setLineSpacing(0f, 1.35f)
                    })
                    val enrollBtn = makeActionPill(
                        label = "立即录入本人声纹（约 15 秒）",
                        fgHex = "#FFFFFF",
                        bgHex = "#2563EB",
                        minH = 48
                    ) { openVoiceprintEnrollSheet(startInVerifyMode = false) }
                    vpBodyContainer.addView(
                        enrollBtn,
                        LinearLayout.LayoutParams(
                            ViewGroup.LayoutParams.MATCH_PARENT,
                            ViewGroup.LayoutParams.WRAP_CONTENT
                        ).apply { topMargin = dp(10) }
                    )
                    val delModelRow = LinearLayout(this).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_HORIZONTAL
                        setPadding(0, dp(4), 0, 0)
                    }
                    val delModelBtn = TextView(this).apply {
                        text = "删除模型 (28 MB)"
                        textSize = 12f
                        setTextColor(colorOf(R.color.text_muted))
                        gravity = Gravity.CENTER
                        minimumHeight = dp(44)
                        background = selectableRectDrawable()
                        setPadding(dp(12), dp(8), dp(12), dp(8))
                        isClickable = true
                        isFocusable = true
                        setOnClickListener { confirmDeleteSpeakerModel() }
                    }
                    delModelRow.addView(delModelBtn)
                    vpBodyContainer.addView(delModelRow)
                    addVpSectionDivider(topDp = 8, bottomDp = 10)
                    addVoiceprintSwitchRow(
                        title = "仅本人可语音对话",
                        subtitle = "录入本人声纹后可开启",
                        checked = false,
                        enabled = false,
                        dimmed = true,
                        bottomMarginDp = 0,
                        onDisabledClick = {
                            if (VoiceSessionService.isRunning()) {
                                Toast.makeText(
                                    this,
                                    "请先挂断当前通话后再录入本人声纹",
                                    Toast.LENGTH_SHORT
                                ).show()
                            } else {
                                openVoiceprintEnrollSheet(startInVerifyMode = false)
                            }
                        }
                    )
                }
            }

            // State D: Enrolled (N sentences)
            else -> {
                val anyVpActive = (bargeEnabled && vpEnabled) || speakerFilterEnabled
                if (anyVpActive) {
                    vpIcon.setColorFilter(Color.parseColor(if (night) "#6EE7B7" else "#047857"))
                    applyBadge("已录入 $enrolledCount 句", "#047857", "#ECFDF5", "#6EE7B7", "#0D2B22")
                } else {
                    vpIcon.setColorFilter(colorOf(R.color.text_muted))
                    applyBadge("已录入 $enrolledCount 句", "#475569", "#EEF2F7", "#CBD5E1", "#1F2736")
                }
                val layoutKey =
                    "D:$night:$bargeEnabled:$vpEnabled:$speakerFilterEnabled:$ignoreToneEnabled:$enrolledCount"
                if (lastVpLayoutKey != layoutKey) {
                    lastVpLayoutKey = layoutKey
                    vpDownloadPanel = null
                    vpBodyContainer.removeAllViews()

                    val actionsRow = LinearLayout(this).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_VERTICAL
                    }
                    val btnVerify = makeActionPill(
                        label = "试测匹配",
                        fgHex = if (night) "#60A5FA" else "#1D4ED8",
                        bgHex = if (night) "#243B82F6" else "#EFF6FF",
                        minH = 44,
                        horizPadDp = 6
                    ) { openVoiceprintEnrollSheet(startInVerifyMode = true) }
                    val btnReEnroll = makeActionPill(
                        label = "重新录入",
                        fgHex = if (night) "#CBD5E1" else "#475569",
                        bgHex = if (night) "#1F2736" else "#EEF2F7",
                        minH = 44,
                        horizPadDp = 6
                    ) { openVoiceprintEnrollSheet(startInVerifyMode = false) }
                    val btnDelete = makeActionPill(
                        label = "删除声纹",
                        fgHex = if (night) "#FCA5A5" else "#B91C1C",
                        bgHex = if (night) "#29EF4444" else "#FEF2F2",
                        minH = 44,
                        horizPadDp = 6
                    ) { confirmDeleteVoiceprint() }

                    actionsRow.addView(
                        btnVerify,
                        LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                            marginEnd = dp(8)
                        }
                    )
                    actionsRow.addView(
                        btnReEnroll,
                        LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                            marginEnd = dp(8)
                        }
                    )
                    actionsRow.addView(
                        btnDelete,
                        LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
                    )
                    vpBodyContainer.addView(actionsRow)

                    addVpSectionDivider(topDp = 12, bottomDp = 10)

                    // Switch 1: Only owner can barge in (linked to autoBargeInEnabled)
                    addVoiceprintSwitchRow(
                        title = "仅本人可打断播报",
                        subtitle = if (bargeEnabled) {
                            "播报回复期间，忽略旁人或车载导航插话，避免误打断"
                        } else {
                            "已关闭全部语音打断，本项暂不生效"
                        },
                        checked = vpEnabled,
                        enabled = bargeEnabled,
                        dimmed = !bargeEnabled,
                        bottomMarginDp = 8,
                        onDisabledClick = {
                            Toast.makeText(
                                this,
                                "已关闭全部语音打断，请先开启上方「允许语音打断播报」",
                                Toast.LENGTH_SHORT
                            ).show()
                        },
                        onToggle = { checked ->
                            VoiceModelPluginStore.setVoiceprintEnabled(this@VoicePluginSettingsActivity, checked)
                            if (VoiceSessionService.isRunning()) {
                                VoiceSessionService.sendCommand(
                                    this@VoicePluginSettingsActivity,
                                    VoiceSessionService.ACTION_REFRESH_PREFS
                                )
                            }
                            refreshBargeInVoiceprintCard()
                        }
                    )

                    // Switch 2: Only owner can speak in dialogue (orthogonal to autoBargeInEnabled)
                    addVoiceprintSwitchRow(
                        title = "仅本人可语音对话",
                        subtitle = "聆听阶段仅响应本人声音，自动忽略旁人说话；极短口令或强噪时自动放行",
                        checked = speakerFilterEnabled,
                        enabled = true,
                        dimmed = false,
                        bottomMarginDp = if (speakerFilterEnabled) 6 else 0,
                        onToggle = { checked ->
                            VoiceModelPluginStore.setVoiceprintSpeakerFilterEnabled(
                                this@VoicePluginSettingsActivity,
                                checked
                            )
                            if (VoiceSessionService.isRunning()) {
                                VoiceSessionService.sendCommand(
                                    this@VoicePluginSettingsActivity,
                                    VoiceSessionService.ACTION_REFRESH_PREFS
                                )
                            }
                            refreshBargeInVoiceprintCard()
                        }
                    )

                    // Dependent sub-switch: gentle tone when ignoring non-owner (expanded only when Switch 2 ON)
                    if (speakerFilterEnabled) {
                        addVoiceprintSwitchRow(
                            title = "忽略旁人时轻提示音",
                            subtitle = "判定非本人时播放极轻短音（不打断当前播报），适合免看屏场景",
                            checked = ignoreToneEnabled,
                            enabled = true,
                            dimmed = false,
                            indentStartDp = 12,
                            bottomMarginDp = 0,
                            onToggle = { checked ->
                                VoiceModelPluginStore.setVoiceprintIgnoreToneEnabled(
                                    this@VoicePluginSettingsActivity,
                                    checked
                                )
                                if (VoiceSessionService.isRunning()) {
                                    VoiceSessionService.sendCommand(
                                        this@VoicePluginSettingsActivity,
                                        VoiceSessionService.ACTION_REFRESH_PREFS
                                    )
                                }
                                refreshBargeInVoiceprintCard()
                            }
                        )
                    }
                }
            }
        }
    }

    private fun isOnUnmeteredWifi(): Boolean {
        val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager ?: return true
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
            val net = cm.activeNetwork ?: return true
            val caps = cm.getNetworkCapabilities(net) ?: return true
            if (caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) ||
                caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET)
            ) {
                return true
            }
            return !caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR)
        }
        return true
    }

    private fun startSpeakerModelDownloadWithNetworkCheck() {
        if (isOnUnmeteredWifi()) {
            VoiceModelPluginStore.startSpeakerModelDownload(this)
            refreshBargeInVoiceprintCard()
            return
        }
        showTrackedSheet {
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "使用移动网络下载",
                message = "当前未连接 Wi-Fi，下载离线声纹模型约消耗 28 MB 移动流量，是否继续下载？",
                positiveText = "继续下载 (28 MB)",
                negativeText = "稍后",
                onPositive = {
                    VoiceModelPluginStore.startSpeakerModelDownload(this)
                    refreshBargeInVoiceprintCard()
                }
            )
        }
    }

    private fun openVoiceprintEnrollSheet(startInVerifyMode: Boolean) {
        if (VoiceSessionService.isRunning()) {
            Toast.makeText(
                this,
                if (startInVerifyMode) "请先挂断当前通话后再试测声纹" else "请先挂断当前通话后再录入本人声纹",
                Toast.LENGTH_SHORT
            ).show()
            return
        }
        pendingEnrollVerifyMode = startInVerifyMode
        if (!isActivityAlive()) return
        dismissActiveSheet()
        activeSheet = VoiceprintEnrollSheetHelper.show(
            activity = this,
            scope = scope,
            startInVerifyMode = startInVerifyMode
        ) {
            if (isActivityAlive()) {
                lastVpLayoutKey = ""
                refreshBargeInVoiceprintCard()
            }
        }
    }

    private fun confirmDeleteSpeakerModel() {
        showTrackedSheet {
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "删除离线声纹模型",
                message = "将清理本地约 28 MB 声纹模型文件，不会影响现有离线语音听写模型。后续如需使用可重新按需下载。",
                positiveText = "删除模型",
                negativeText = "取消",
                isDangerous = true,
                onPositive = {
                    VoiceModelPluginStore.uninstallSpeakerModel(this)
                    if (VoiceSessionService.isRunning()) {
                        VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
                    }
                    lastVpLayoutKey = ""
                    refreshBargeInVoiceprintCard()
                    Toast.makeText(this, "已清理声纹模型", Toast.LENGTH_SHORT).show()
                }
            )
        }
    }

    private fun confirmDeleteVoiceprint() {
        showTrackedSheet {
            val (sheet, root) = ThemeHelper.createStyledSheet(this)
            root.addView(
                ThemeHelper.createSheetHeader(
                    this,
                    title = "删除已录入声纹",
                    subtitle = "删除后声纹防打断与本人收音过滤将自动停用，不保留任何声纹特征"
                )
            )
            val cbAlsoModel = MaterialCheckBox(this).apply {
                text = "同时清理 28 MB 离线声纹模型"
                textSize = 13.5f
                setTextColor(colorOf(R.color.text_primary))
                isChecked = false
                minimumHeight = dp(48)
            }
            root.addView(
                cbAlsoModel,
                LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply { topMargin = dp(4); bottomMargin = dp(12) }
            )
            val btnRow = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            val btnCancel = MaterialButton(this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
                text = "取消"
                minHeight = dp(48)
                setOnClickListener { sheet.dismiss() }
            }
            val btnConfirm = MaterialButton(this).apply {
                text = "确认删除"
                minHeight = dp(48)
                backgroundTintList = ColorStateList.valueOf(colorOf(R.color.danger_fill))
                setTextColor(Color.WHITE)
                setOnClickListener {
                    val alsoModel = cbAlsoModel.isChecked
                    VoiceprintStore.clear(this@VoicePluginSettingsActivity)
                    if (alsoModel) {
                        VoiceModelPluginStore.uninstallSpeakerModel(this@VoicePluginSettingsActivity)
                    }
                    if (VoiceSessionService.isRunning()) {
                        VoiceSessionService.sendCommand(
                            this@VoicePluginSettingsActivity,
                            VoiceSessionService.ACTION_REFRESH_PREFS
                        )
                    }
                    sheet.dismiss()
                    lastVpLayoutKey = ""
                    refreshBargeInVoiceprintCard()
                    Toast.makeText(
                        this@VoicePluginSettingsActivity,
                        if (alsoModel) "已删除声纹与离线声纹模型" else "已删除本人声纹",
                        Toast.LENGTH_SHORT
                    ).show()
                }
            }
            btnRow.addView(
                btnCancel,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = dp(10)
                }
            )
            btnRow.addView(
                btnConfirm,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            )
            root.addView(btnRow)
            ThemeHelper.applyBottomSheetInsets(root)
            sheet.setContentView(root)
            ThemeHelper.safeShowSheet(this, sheet)
            sheet
        }
    }

    private fun refreshPcStatus(showToast: Boolean = false, silent: Boolean = false) {
        val reqTag = AgyChatApp.instance.currentHostTag()
        val seq = ++pcStatusSeq
        pcStatusJob?.cancel()
        if (!silent) {
            pcStatusLoading = true
            refreshUi()
        }
        pcStatusJob = scope.launch {
            val res = withContext(Dispatchers.IO) {
                runCatching { AgyChatApp.instance.api.fetchVoiceStatus(reqTag) }
            }
            if (!isActivityAlive() || seq != pcStatusSeq || AgyChatApp.instance.currentHostTag() != reqTag) {
                return@launch
            }
            pcStatusLoading = false
            personalRulesCountStale = false
            res.onSuccess { st ->
                cachedPcStatus = st
                pcStatusError = ""
                // Sync PC CLI/MCP perf toggle with local store unless user has an unsynced offline toggle.
                if (VoiceModelPluginStore.isPerfTraceDirty(this@VoicePluginSettingsActivity)) {
                    val localOn = VoiceModelPluginStore.isPerfTraceEnabled(this@VoicePluginSettingsActivity)
                    VoiceTurnPerfTracker.syncConfigAsync(applicationContext, localOn)
                } else if (st.perfTraceEnabled != null &&
                    st.perfTraceEnabled != VoiceModelPluginStore.isPerfTraceEnabled(this@VoicePluginSettingsActivity)
                ) {
                    VoiceModelPluginStore.setPerfTraceEnabled(
                        this@VoicePluginSettingsActivity,
                        st.perfTraceEnabled,
                        markDirty = false
                    )
                    if (VoiceSessionService.isRunning()) {
                        VoiceSessionService.sendCommand(this@VoicePluginSettingsActivity, VoiceSessionService.ACTION_REFRESH_PREFS)
                    }
                }
                if (showToast) {
                    Toast.makeText(this@VoicePluginSettingsActivity, "状态已刷新", Toast.LENGTH_SHORT).show()
                }
            }.onFailure { e ->
                cachedPcStatus = null
                pcStatusError = e.message ?: "未连接"
                if (showToast) {
                    Toast.makeText(this@VoicePluginSettingsActivity, "暂未连接到电脑端", Toast.LENGTH_SHORT).show()
                }
            }
            refreshUi()
        }
    }

    private fun showRenameSheet() {
        val current = VoiceModelPluginStore.getAssistantName(this)
        showTrackedSheet {
            ThemeHelper.showInputSheet(
                context = this,
                title = "修改助手称呼",
                subtitle = "留空则恢复默认「${VoiceModelPluginStore.DEFAULT_ASSISTANT_NAME}」",
                fields = listOf(
                    ThemeHelper.SheetInputField(
                        label = "称呼（最多 16 字）",
                        hint = VoiceModelPluginStore.DEFAULT_ASSISTANT_NAME,
                        initialValue = current,
                        singleLine = true
                    )
                ),
                positiveText = "保存",
                onSubmit = { vals ->
                    val raw = vals.firstOrNull().orEmpty()
                    VoiceModelPluginStore.setAssistantName(this, raw)
                    if (VoiceSessionService.isRunning()) {
                        VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
                    }
                    refreshUi()
                    Toast.makeText(this, "已设为：${VoiceModelPluginStore.getAssistantName(this)}", Toast.LENGTH_SHORT).show()
                }
            )
        }
    }

    private fun showVoiceSelectSheet() {
        val options = VoiceModelPluginStore.TTS_VOICE_OPTIONS
        val originalId = VoiceModelPluginStore.getTtsVoice(this)
        val assistantName = VoiceModelPluginStore.getAssistantName(this)
        stopVoicePreviewUi()

        showTrackedSheet {
            val (sheet, root) = ThemeHelper.createStyledSheet(this)
            root.addView(
                ThemeHelper.createSheetHeader(
                    this,
                    title = "选择播报音色",
                    subtitle = "点选音色即可自动试听，点击「确认」后生效"
                )
            )

            var pendingVoiceId = originalId
            var activePreviewVoiceId: String? = null
            var activePreviewState = PreviewPlaybackState.IDLE
            val isNight = (resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK) ==
                Configuration.UI_MODE_NIGHT_YES
            val badgeAccentColor = colorOf(R.color.accent_blue_text)
            val rowRippleColor = withAlpha(colorOf(R.color.accent_blue), if (isNight) 44 else 32)
            fun makeOptionBackground(selected: Boolean): RippleDrawable {
                val content = ContextCompat.getDrawable(
                    this,
                    if (selected) R.drawable.bg_option_selected else R.drawable.bg_option_normal
                )?.mutate()
                val mask = roundedRect(Color.WHITE, dp(10).toFloat())
                return RippleDrawable(ColorStateList.valueOf(rowRippleColor), content, mask)
            }

            val rows = mutableListOf<VoiceRowViews>()
            val listBox = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
            }
            var btnConfirmRef: MaterialButton? = null

            fun renderRows() {
                for (r in rows) {
                    val isSelected = r.opt.id == pendingVoiceId
                    val isOriginal = r.opt.id == originalId
                    val isThisPreviewing = r.opt.id == activePreviewVoiceId &&
                        activePreviewState != PreviewPlaybackState.IDLE
                    if (r.row.tag != isSelected) {
                        r.row.tag = isSelected
                        r.row.background = makeOptionBackground(isSelected)
                    }
                    r.tvTitle.setTextColor(colorOf(R.color.text_primary))
                    r.tvBadge.text = when {
                        isThisPreviewing && activePreviewState == PreviewPlaybackState.SYNTHESIZING -> "合成中…"
                        isThisPreviewing && activePreviewState == PreviewPlaybackState.PLAYING -> "\u25A0 播报中"
                        isSelected -> "✓\uFE0E"
                        isOriginal -> "当前"
                        else -> ""
                    }
                    r.tvBadge.setTextColor(
                        if (isThisPreviewing || isSelected) badgeAccentColor else colorOf(R.color.text_muted)
                    )
                }
                val hasChanged = pendingVoiceId != originalId
                btnConfirmRef?.apply {
                    isEnabled = hasChanged
                    alpha = if (hasChanged) 1f else 0.5f
                }
            }

            options.forEachIndexed { idx, opt ->
                val row = LinearLayout(this).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    minimumHeight = dp(48)
                    val initialSelected = opt.id == pendingVoiceId
                    tag = initialSelected
                    background = makeOptionBackground(initialSelected)
                    setPadding(dp(14), dp(12), dp(14), dp(12))
                    isClickable = true
                    isFocusable = true
                }
                val tvTitle = TextView(this).apply {
                    text = opt.label
                    textSize = 14f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(colorOf(R.color.text_primary))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                }
                val tvBadge = TextView(this).apply {
                    textSize = 12f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(badgeAccentColor)
                    gravity = Gravity.END
                }
                row.addView(tvTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                row.addView(
                    tvBadge,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        marginStart = dp(8)
                    }
                )
                row.setOnClickListener {
                    val sameAndActive = pendingVoiceId == opt.id &&
                        previewingVoiceId == opt.id &&
                        (previewBusy || previewPlayer != null)
                    pendingVoiceId = opt.id
                    if (sameAndActive) {
                        stopVoicePreviewUi()
                    } else {
                        renderRows()
                        startVoicePreview(
                            voiceId = opt.id,
                            text = "你好，我是你的语音助手$assistantName",
                            fromSheet = true
                        )
                    }
                }
                rows.add(VoiceRowViews(opt, row, tvTitle, tvBadge))
                listBox.addView(
                    row,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        if (idx > 0) topMargin = dp(8)
                    }
                )
            }

            val sheetListener: (String?, PreviewPlaybackState) -> Unit = { voiceId, st ->
                if (sheet.isShowing) {
                    activePreviewVoiceId = voiceId
                    activePreviewState = st
                    renderRows()
                }
            }
            previewStateListener = sheetListener

            val maxH = (resources.displayMetrics.heightPixels * 0.52f).toInt()
            root.addView(
                MaxHeightScrollView(this, maxH).apply {
                    isVerticalScrollBarEnabled = true
                    addView(listBox)
                },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )

            val btnRow = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                setPadding(0, dp(12), 0, 0)
            }
            val btnCancel = MaterialButton(
                this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
            ).apply {
                text = "取消"
                textSize = 13.5f
                setTextColor(colorOf(R.color.text_secondary))
                setOnClickListener { sheet.dismiss() }
            }
            val btnConfirm = MaterialButton(this).apply {
                text = "确认"
                textSize = 13.5f
                setOnClickListener {
                    val chosen = options.firstOrNull { it.id == pendingVoiceId }
                    if (chosen != null && chosen.id != originalId) {
                        VoiceModelPluginStore.setTtsVoice(this@VoicePluginSettingsActivity, chosen.id)
                        if (VoiceSessionService.isRunning()) {
                            VoiceSessionService.sendCommand(
                                this@VoicePluginSettingsActivity,
                                VoiceSessionService.ACTION_REFRESH_PREFS
                            )
                        }
                        refreshUi()
                        Toast.makeText(
                            this@VoicePluginSettingsActivity,
                            "已切换为 ${chosen.shortLabel}",
                            Toast.LENGTH_SHORT
                        ).show()
                    }
                    sheet.dismiss()
                }
            }
            btnConfirmRef = btnConfirm
            renderRows()
            btnRow.addView(
                btnCancel,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = dp(8)
                }
            )
            btnRow.addView(
                btnConfirm,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.3f)
            )
            root.addView(btnRow)

            sheet.setOnDismissListener {
                if (previewStateListener === sheetListener) {
                    previewStateListener = null
                    stopVoicePreviewUi()
                }
                if (activeSheet === sheet) {
                    activeSheet = null
                }
            }
            sheet.setContentView(root)
            ThemeHelper.safeShowSheet(this, sheet)
            sheet
        }
    }

    private fun showEouSilenceSheet() {
        val cur = VoiceModelPluginStore.getEouSilenceMs(this)
        val presets = listOf(
            650L to ("0.65 秒 · 极速响应" to "短句快问快答，说完即发"),
            850L to ("0.85 秒 · 流畅推荐" to "自然对话默认节奏，兼顾防截断"),
            1400L to ("1.4 秒 · 边想边说" to "思考停顿时不易抢发"),
            2200L to ("2.2 秒 · 深度思考" to "适合长段架构讨论")
        )
        showTrackedSheet {
            ThemeHelper.showActionSheet(
                context = this,
                title = "说话停顿时长",
                subtitle = "停顿超过该时长后自动提交本句话",
                options = presets.map { (ms, pair) ->
                    val selected = kotlin.math.abs(cur - ms) < 150L
                    ThemeHelper.SheetAction(
                        title = if (selected) "✓\uFE0E ${pair.first}" else pair.first,
                        subtitle = pair.second,
                        onClick = {
                            VoiceModelPluginStore.setEouSilenceMs(this, ms)
                            refreshUi()
                        }
                    )
                }
            )
        }
    }

    private fun showMutedSpeechReminderSheet() {
        val enabled = VoiceModelPluginStore.isMutedSpeechReminderEnabled(this)
        val choices = listOf(
            true to ("开启（推荐 · 软静音开口提醒）" to "关闭麦克风期间仅做本地开口说话检测（不转写、不上传），检测到开口说话时提醒你打开麦克风"),
            false to ("关闭（静音期间静默）" to "关闭麦克风期间完全跳过本地检测，不再提示打开麦克风（零额外开销）")
        )
        showTrackedSheet {
            ThemeHelper.showActionSheet(
                context = this,
                title = "静音时开口提醒",
                subtitle = "闭麦时检测到开口会轻提醒开麦，绝不自动开麦",
                options = choices.map { (on, pair) ->
                    val selected = enabled == on
                    ThemeHelper.SheetAction(
                        title = if (selected) "✓\uFE0E ${pair.first}" else pair.first,
                        subtitle = pair.second,
                        onClick = {
                            VoiceModelPluginStore.setMutedSpeechReminderEnabled(this, on)
                            if (VoiceSessionService.isRunning()) {
                                VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
                            }
                            refreshUi()
                            Toast.makeText(
                                this,
                                "静音时开口提醒：${VoiceModelPluginStore.getMutedSpeechReminderSummary(this)}",
                                Toast.LENGTH_SHORT
                            ).show()
                        }
                    )
                }
            )
        }
    }

    private fun showPerfTraceSheet() {
        val enabled = VoiceModelPluginStore.isPerfTraceEnabled(this)
        val choices = listOf(
            true to ("开启全链路耗时记录" to "记录收音、语音识别、网络传输、服务端处理与语音播报各阶段耗时，仅含脱敏指标，不含语音与正文"),
            false to ("关闭（默认 · 零开销）" to "不采集、不上报任何性能指标，不影响通话延迟")
        )
        showTrackedSheet {
            ThemeHelper.showActionSheet(
                context = this,
                title = "语音性能耗时记录",
                subtitle = "通过诊断通道自动保存至电脑端供分析，可在电脑端执行 iflyterm voice perf report 查看统计",
                options = choices.map { (on, pair) ->
                    val selected = enabled == on
                    ThemeHelper.SheetAction(
                        title = if (selected) "✓\uFE0E ${pair.first}" else pair.first,
                        subtitle = pair.second,
                        onClick = {
                            VoiceModelPluginStore.setPerfTraceEnabled(this, on, markDirty = true)
                            if (VoiceSessionService.isRunning()) {
                                VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
                            }
                            refreshUi()
                            VoiceTurnPerfTracker.syncConfigAsync(applicationContext, on)
                            Toast.makeText(
                                this,
                                if (on) "已开启性能耗时记录" else "已关闭性能耗时记录（零开销）",
                                Toast.LENGTH_SHORT
                            ).show()
                        }
                    )
                }
            )
        }
    }

    private fun showNavFilterSheet() {
        val cur = VoiceModelPluginStore.getNavFilterMode(this)
        val assistantName = VoiceModelPluginStore.getAssistantName(this)
        val options = listOf(
            Triple(
                VoiceModelPluginStore.NAV_FILTER_SMART,
                "智能过滤导航播报（推荐）",
                "自动拦截「前方多少米左转/限速/测速/拥堵」等车机与手机导航播报，正常聊天直说无需喊名字"
            ),
            Triple(
                VoiceModelPluginStore.NAV_FILTER_WAKE_WORD,
                "驾驶严控（仅响应含「$assistantName」或控制词）",
                "除导航外同时屏蔽副驾闲聊与电台；需带称呼开口，发吧/取消/挂了吧仍可直接响应"
            ),
            Triple(
                VoiceModelPluginStore.NAV_FILTER_OFF,
                "关闭过滤",
                "所有识别文本直接发送给语音助手"
            )
        )
        showTrackedSheet {
            ThemeHelper.showActionSheet(
                context = this,
                title = "驾驶导航语音过滤",
                subtitle = "不影响端侧实时识别；仅在提交闸门拦截车机或手机导航干扰",
                options = options.map { (mode, title, sub) ->
                    ThemeHelper.SheetAction(
                        title = if (mode == cur) "✓\uFE0E $title" else title,
                        subtitle = sub,
                        onClick = {
                            VoiceModelPluginStore.setNavFilterMode(this, mode)
                            if (VoiceSessionService.isRunning()) {
                                VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
                            }
                            refreshUi()
                            Toast.makeText(
                                this,
                                "驾驶防干扰：${VoiceModelPluginStore.getNavFilterSummary(this)}",
                                Toast.LENGTH_SHORT
                            ).show()
                        }
                    )
                }
            )
        }
    }

    private fun showMirrorSheet() {
        val options = VoiceModelPluginStore.allMirrorOptions(this)
        val raceMap = VoiceModelPluginStore.getLastRaceResultMap()
        val fastestUrl = raceMap.values.filter { it.ok }.minByOrNull { it.latencyMs }?.option?.url

        val actions = ArrayList<ThemeHelper.SheetAction>(options.size + 2)
        for (opt in options) {
            val race = raceMap[opt.url]
            val speedTag = when {
                race == null -> ""
                race.ok && opt.url == fastestUrl -> " · 最快 ${race.latencyMs}ms"
                race.ok -> " · ${race.latencyMs}ms"
                else -> " · ${race.error.ifBlank { "不可用" }}"
            }
            actions.add(
                ThemeHelper.SheetAction(
                    title = opt.name + speedTag,
                    subtitle = if (opt.isCustom) "${opt.url}（点击修改或删除）" else opt.subtitle,
                    onClick = {
                        if (opt.isCustom) {
                            showSingleCustomMirrorActionSheet(opt)
                        } else {
                            Toast.makeText(this, "内置镜像源，下载模型前自动参与竞速", Toast.LENGTH_SHORT).show()
                        }
                    }
                )
            )
        }

        actions.add(
            ThemeHelper.SheetAction(
                title = "立即竞速测速",
                subtitle = "并发测试以上全部 ${options.size} 个镜像源的实际下载速度",
                onClick = { runMirrorSpeedTest() }
            )
        )

        actions.add(
            ThemeHelper.SheetAction(
                title = "＋ 添加自定义镜像源",
                subtitle = "加入竞速测试列表，下载前自动比速",
                onClick = { showAddOrEditCustomMirrorSheet(editOldUrl = null) }
            )
        )

        showTrackedSheet {
            ThemeHelper.showActionSheet(
                context = this,
                title = "镜像源列表",
                subtitle = "下载离线模型前自动竞速，优先从最快节点下载并校验 SHA-256",
                options = actions
            )
        }
    }

    private fun runMirrorSpeedTest() {
        if (mirrorRaceJob?.isActive == true) {
            Toast.makeText(this, "正在测速中，请稍候...", Toast.LENGTH_SHORT).show()
            return
        }
        Toast.makeText(this, "正在并发测速，请稍候...", Toast.LENGTH_SHORT).show()
        mirrorRaceJob = scope.launch {
            val results = try {
                VoiceModelPluginStore.raceMirrors(this@VoicePluginSettingsActivity, forceFresh = true)
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: Throwable) {
                emptyList()
            }
            if (!isActivityAlive()) return@launch
            refreshUi()
            val winner = results.firstOrNull { it.ok }
            if (winner != null) {
                Toast.makeText(
                    this@VoicePluginSettingsActivity,
                    "测速完成：最快 ${winner.option.shortName} (${winner.latencyMs}ms)",
                    Toast.LENGTH_SHORT
                ).show()
            } else {
                Toast.makeText(this@VoicePluginSettingsActivity, "测速未检测到可用节点，请检查网络", Toast.LENGTH_LONG).show()
            }
            if (activeSheet?.isShowing != true) {
                showMirrorSheet()
            }
        }
    }

    private fun showAddOrEditCustomMirrorSheet(editOldUrl: String?) {
        val isEdit = !editOldUrl.isNullOrBlank()
        showTrackedSheet {
            ThemeHelper.showInputSheet(
                context = this,
                title = if (isEdit) "修改自定义镜像源" else "添加自定义镜像源",
                subtitle = "请输入 https:// 开头的 GitHub 文件加速前缀，将自动加入下载竞速列表",
                fields = listOf(
                    ThemeHelper.SheetInputField(
                        label = "HTTPS 镜像源地址",
                        hint = "https://your-mirror.example.com/",
                        initialValue = editOldUrl.orEmpty(),
                        singleLine = true
                    )
                ),
                positiveText = if (isEdit) "保存修改" else "加入列表",
                onSubmit = { vals ->
                    runCatching {
                        val saved = VoiceModelPluginStore.addOrUpdateCustomMirror(
                            context = this,
                            newRaw = vals.firstOrNull().orEmpty(),
                            replaceOldUrl = editOldUrl
                        )
                        refreshUi()
                        Toast.makeText(
                            this,
                            "已加入竞速列表：${saved.removePrefix("https://").trimEnd('/')}",
                            Toast.LENGTH_SHORT
                        ).show()
                    }.onFailure {
                        Toast.makeText(this, it.message ?: "镜像源地址无效", Toast.LENGTH_SHORT).show()
                    }
                }
            )
        }
    }

    private fun showSingleCustomMirrorActionSheet(opt: VoiceModelPluginStore.MirrorSourceOption) {
        showTrackedSheet {
            ThemeHelper.showActionSheet(
                context = this,
                title = opt.shortName,
                subtitle = opt.url,
                options = listOf(
                    ThemeHelper.SheetAction(
                        title = "修改镜像源地址",
                        subtitle = "编辑后自动参与下载竞速",
                        onClick = { showAddOrEditCustomMirrorSheet(editOldUrl = opt.url) }
                    ),
                    ThemeHelper.SheetAction(
                        title = "从列表删除",
                        subtitle = "移除该自定义镜像源",
                        isDangerous = true,
                        onClick = {
                            VoiceModelPluginStore.removeCustomMirror(this, opt.url)
                            refreshUi()
                            Toast.makeText(this, "已删除自定义镜像源", Toast.LENGTH_SHORT).show()
                        }
                    )
                )
            )
        }
    }

    private fun showEngineModeSheet() {
        val cur = VoiceModelPluginStore.getEngineMode(this)
        val isDirect = cur == VoiceModelPluginStore.ENGINE_DIRECT_MAIN
        val isLight = cur == VoiceModelPluginStore.ENGINE_LIGHT_HTTP
        showTrackedSheet {
            ThemeHelper.showActionSheet(
                context = this,
                title = "选择语音对话模式",
                subtitle = "默认使用轻量助手（先讨论整理、省主模型额度、确认再派单）；需要直接对话主会话时可切直通",
                options = listOf(
                    ThemeHelper.SheetAction(
                        title = if (isLight) "✓\uFE0E 轻量助手 · 省额度快速对话（默认）" else "轻量助手 · 省额度快速对话（默认）",
                        subtitle = "使用独立轻量模型 1~2 秒快速响应、只读省主模型额度，确认后再派发给主会话",
                        onClick = {
                            VoiceModelPluginStore.setEngineMode(this, VoiceModelPluginStore.ENGINE_LIGHT_HTTP)
                            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
                            refreshUi()
                            Toast.makeText(this, "已切换为轻量助手（默认）", Toast.LENGTH_SHORT).show()
                        }
                    ),
                    ThemeHelper.SheetAction(
                        title = if (isDirect) "✓\uFE0E 主会话直通 · 需求整理模式" else "主会话直通 · 需求整理模式",
                        subtitle = "保留完整上下文，先梳理需求不改动代码，确认后再派发子 Agent 后台处理，回复自动语音播报",
                        onClick = {
                            VoiceModelPluginStore.setEngineMode(this, VoiceModelPluginStore.ENGINE_DIRECT_MAIN)
                            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
                            refreshUi()
                            Toast.makeText(this, "已切换为主会话直通（需求整理模式）", Toast.LENGTH_SHORT).show()
                        }
                    )
                )
            )
        }
    }

    private fun showPcRouteSheet() {
        val st = cachedPcStatus
        val sub = when {
            st != null && st.enabled && st.routeMode == "external" ->
                "当前已锁定外部模型：${shortModelLabel(st.model)}（所有会话共用）"
            st != null && st.enabled -> {
                val fallbackSrc = st.routeSource.removePrefix("agent:").ifBlank { st.provider }
                val fallbackDesc = if (fallbackSrc.isNotBlank()) {
                    "$fallbackSrc · ${shortModelLabel(st.model)}"
                } else {
                    shortModelLabel(st.model)
                }
                "通话时按当前会话自动分配轻量助手（备用模型：$fallbackDesc）。Claude / Pi / Codex 优先用各自轻量模型，自动复用本机最快轻量模型。"
            }
            else -> "通话时按当前会话自动分配语音助手，无需单独配置"
        }
        showTrackedSheet {
            val actions = mutableListOf(
                ThemeHelper.SheetAction(
                    title = "自定义 API（OpenAI / Anthropic / Ollama）",
                    subtitle = "无本机 Agent 时填写自己的接口地址与密钥，保存后立即生效",
                    onClick = { showCustomExternalApiSheet() }
                ),
                ThemeHelper.SheetAction(
                    title = "从本机 Agent 导入",
                    subtitle = "扫描本机 pi / Claude / Codex 轻量配置",
                    onClick = { scanAndPickAgentProfile() }
                )
            )
            if (st != null && st.routeMode == "external") {
                actions.add(
                    ThemeHelper.SheetAction(
                        title = "恢复自动路由（本机 Agent）",
                        subtitle = "清除自定义外部锁定，恢复按会话自动分配轻量助手",
                        onClick = { confirmResetRouteToAuto() }
                    )
                )
            }
            actions.add(
                ThemeHelper.SheetAction(
                    title = "复制电脑端配置命令",
                    subtitle = "iflyterm voice setup",
                    onClick = {
                        val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                        cm.setPrimaryClip(ClipData.newPlainText("iflyterm-voice-cmd", "iflyterm voice setup"))
                        Toast.makeText(this, "已复制命令", Toast.LENGTH_SHORT).show()
                    }
                )
            )
            ThemeHelper.showActionSheet(
                context = this,
                title = "电脑端模型路由",
                subtitle = sub,
                options = actions
            )
        }
    }

    private fun normalizeOriginForKeyReuse(raw: String): String? {
        val uri = runCatching { android.net.Uri.parse(raw.trim()) }.getOrNull() ?: return null
        val scheme = uri.scheme?.lowercase(Locale.ROOT)?.trim().orEmpty()
        val host = uri.host?.lowercase(Locale.ROOT)?.trim()?.trim('[', ']').orEmpty()
        if (scheme.isEmpty() || host.isEmpty()) return null
        val port = when {
            uri.port > 0 -> uri.port
            scheme == "https" -> 443
            scheme == "http" -> 80
            else -> return null
        }
        return "$scheme://$host:$port"
    }

    private fun extractCleanApiError(e: Throwable, fallback: String): String {
        val raw = e.message?.trim().orEmpty()
        val stripped = raw.replace(Regex("^HTTP\\s+\\d+:\\s*"), "").trim()
        return stripped.ifBlank { fallback }
    }

    private fun showCustomExternalApiSheet() {
        if (savingExternalConfig) {
            Toast.makeText(this, "正在保存自定义配置，请稍候…", Toast.LENGTH_SHORT).show()
            return
        }
        val reqTag = AgyChatApp.instance.currentHostTag()
        val st = cachedPcStatus
        val wasExternal = st != null && st.routeMode == "external"
        val existingFormat = if (wasExternal && st.apiFormat == "anthropic") "anthropic" else "openai"
        val existingHasKey = wasExternal && st.hasKey && !st.noKey
        val isNight = (resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK) ==
            Configuration.UI_MODE_NIGHT_YES
        val badgeAccentColor = colorOf(R.color.accent_blue_text)
        val rowRippleColor = withAlpha(colorOf(R.color.accent_blue), if (isNight) 44 else 32)
        fun makeChoiceBg(selected: Boolean): RippleDrawable {
            val content = ContextCompat.getDrawable(
                this,
                if (selected) R.drawable.bg_option_selected else R.drawable.bg_option_normal
            )?.mutate()
            val mask = roundedRect(Color.WHITE, dp(10).toFloat())
            return RippleDrawable(ColorStateList.valueOf(rowRippleColor), content, mask)
        }

        showTrackedSheet {
            val (sheet, root) = ThemeHelper.createStyledSheet(this)
            sheet.window?.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
            root.addView(
                ThemeHelper.createSheetHeader(
                    this,
                    title = "自定义语音助手模型 API",
                    subtitle = "支持任意 OpenAI 兼容、Anthropic 接口或本机 Ollama；密钥仅保存于电脑端受保护配置，保存后立即生效"
                )
            )

            var selectedFormat = existingFormat

            val form = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                setPadding(0, 0, 0, dp(6))
            }

            form.addView(ThemeHelper.createFieldLabel(this, "接口协议"))
            val formatRow = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
            }
            fun buildFormatChip(id: String, label: String): TextView {
                val initSelected = selectedFormat == id
                return TextView(this).apply {
                    text = if (initSelected) "$label  ✓\uFE0E" else label
                    textSize = 13f
                    setTypeface(typeface, Typeface.BOLD)
                    gravity = Gravity.CENTER
                    minimumHeight = dp(48)
                    setTextColor(colorOf(R.color.text_primary))
                    tag = initSelected
                    background = makeChoiceBg(initSelected)
                    setPadding(dp(10), dp(10), dp(10), dp(10))
                    isClickable = true
                    isFocusable = true
                }
            }
            val chipOpenAi = buildFormatChip("openai", "OpenAI 兼容")
            val chipAnthropic = buildFormatChip("anthropic", "Anthropic")

            val initialBase = if (wasExternal) {
                st.apiBaseDisplay.takeIf { it.isNotBlank() } ?: run {
                    val h = st.apiBaseHost.trim()
                    when {
                        h.isBlank() || h == "local-gateway" || h == "ip-gateway" -> ""
                        h.startsWith("http://", true) || h.startsWith("https://", true) -> h
                        h.startsWith("127.0.0.1") || h.startsWith("localhost") || h.startsWith("[::1]") -> "http://$h/v1"
                        selectedFormat == "anthropic" -> "https://$h"
                        else -> "https://$h/v1"
                    }
                }
            } else {
                ""
            }
            val initialOrigin = if (existingHasKey) normalizeOriginForKeyReuse(initialBase) else null

            form.addView(ThemeHelper.createFieldLabel(this, "API Base URL"))
            val etBase = ThemeHelper.createStyledEditText(
                this,
                hintText = "https://api.deepseek.com/v1 或 http://127.0.0.1:11434/v1",
                initialValue = initialBase
            ).apply {
                isSingleLine = true
                inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_URI or InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
            }
            form.addView(etBase, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

            form.addView(ThemeHelper.createFieldLabel(this, "模型 ID"))
            val etModel = ThemeHelper.createStyledEditText(
                this,
                hintText = "deepseek-chat / gpt-4o-mini / qwen2.5:7b",
                initialValue = if (wasExternal) st.model else ""
            ).apply {
                isSingleLine = true
                inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
            }
            form.addView(etModel, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

            val cbNoKey = MaterialCheckBox(this).apply {
                text = "本机服务免 Key（仅限 127.0.0.1 / localhost，如 Ollama）"
                textSize = 12.5f
                setTextColor(colorOf(R.color.text_secondary))
                isChecked = wasExternal && st.noKey
                minimumHeight = dp(48)
            }
            form.addView(
                cbNoKey,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = dp(6)
                }
            )

            val tvKeyLabel = ThemeHelper.createFieldLabel(this, "API Key")
            form.addView(tvKeyLabel)
            val etKey = ThemeHelper.createStyledEditText(
                this,
                hintText = "sk-...（外网接口必填，仅保存于电脑本地）",
                initialValue = ""
            ).apply {
                isSingleLine = true
                inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_PASSWORD
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                    importantForAutofill = View.IMPORTANT_FOR_AUTOFILL_NO
                }
            }
            form.addView(etKey, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

            fun canReuseKeyNow(): Boolean {
                if (!existingHasKey || initialOrigin == null || cbNoKey.isChecked) return false
                if (selectedFormat != existingFormat) return false
                val curOrigin = normalizeOriginForKeyReuse(etBase.text?.toString().orEmpty()) ?: return false
                return curOrigin == initialOrigin
            }

            fun updateKeyHint() {
                etKey.hint = if (canReuseKeyNow()) {
                    "已保存密钥，同地址同协议仅改模型可留空沿用"
                } else {
                    "sk-...（外网接口必填，仅保存于电脑本地）"
                }
            }

            fun renderFormatChips() {
                listOf(
                    Triple("openai", "OpenAI 兼容", chipOpenAi),
                    Triple("anthropic", "Anthropic", chipAnthropic)
                ).forEach { (id, label, view) ->
                    val sel = selectedFormat == id
                    if (view.tag != sel) {
                        view.tag = sel
                        view.background = makeChoiceBg(sel)
                    }
                    view.text = if (sel) "$label  ✓\uFE0E" else label
                    view.setTextColor(if (sel) badgeAccentColor else colorOf(R.color.text_primary))
                }
                updateKeyHint()
            }
            chipOpenAi.setOnClickListener {
                if (savingExternalConfig) return@setOnClickListener
                selectedFormat = "openai"
                renderFormatChips()
            }
            chipAnthropic.setOnClickListener {
                if (savingExternalConfig) return@setOnClickListener
                selectedFormat = "anthropic"
                renderFormatChips()
            }
            formatRow.addView(
                chipOpenAi,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(8) }
            )
            formatRow.addView(
                chipAnthropic,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            )
            form.addView(formatRow, 1)

            etBase.addTextChangedListener(object : TextWatcher {
                override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
                override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
                override fun afterTextChanged(s: Editable?) {
                    updateKeyHint()
                }
            })

            fun syncNoKeyUi(checked: Boolean) {
                etKey.isEnabled = !checked && !savingExternalConfig
                etKey.alpha = if (checked) 0.45f else 1f
                tvKeyLabel.alpha = if (checked) 0.55f else 1f
                if (checked) {
                    etKey.setText("")
                    etBase.hint = "http://127.0.0.1:11434/v1"
                } else {
                    etBase.hint = "https://api.deepseek.com/v1 或 http://127.0.0.1:11434/v1"
                }
                updateKeyHint()
            }
            renderFormatChips()
            syncNoKeyUi(cbNoKey.isChecked)
            cbNoKey.setOnCheckedChangeListener { _, isChecked -> syncNoKeyUi(isChecked) }

            val maxH = (resources.displayMetrics.heightPixels * 0.58f).toInt()
            val scroll = MaxHeightScrollView(this, maxH).apply {
                isVerticalScrollBarEnabled = true
                addView(form)
            }
            root.addView(
                scroll,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
            ThemeHelper.applyBottomSheetInsets(root, root.paddingBottom, scrollView = scroll, imeScrollReserveDp = 220f)

            fun hideIme() {
                runCatching {
                    val imm = getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager
                    val focused = sheet.currentFocus
                    focused?.clearFocus()
                    val tok = focused?.windowToken ?: sheet.window?.decorView?.windowToken ?: root.windowToken
                    if (tok != null) imm?.hideSoftInputFromWindow(tok, 0)
                }
            }

            val btnRow = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                setPadding(0, dp(12), 0, 0)
            }
            val btnCancel = MaterialButton(
                this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
            ).apply {
                text = "取消"
                textSize = 13.5f
                setTextColor(colorOf(R.color.text_secondary))
                setOnClickListener {
                    if (savingExternalConfig) return@setOnClickListener
                    hideIme()
                    sheet.dismiss()
                }
            }
            val btnSave = MaterialButton(this).apply {
                text = "保存并生效"
                textSize = 13.5f
            }

            fun setFormLocked(locked: Boolean) {
                sheet.setCancelable(!locked)
                sheet.setCanceledOnTouchOutside(!locked)
                chipOpenAi.isEnabled = !locked
                chipAnthropic.isEnabled = !locked
                etBase.isEnabled = !locked
                etModel.isEnabled = !locked
                cbNoKey.isEnabled = !locked
                etKey.isEnabled = !locked && !cbNoKey.isChecked
                btnSave.isEnabled = !locked
                btnSave.text = if (locked) "保存中…" else "保存并生效"
                btnCancel.isEnabled = !locked
            }

            btnSave.setOnClickListener {
                if (savingExternalConfig) return@setOnClickListener
                if (AgyChatApp.instance.currentHostTag() != reqTag) {
                    Toast.makeText(this, "当前主机已切换，请重新打开配置", Toast.LENGTH_SHORT).show()
                    sheet.dismiss()
                    return@setOnClickListener
                }
                val apiBase = etBase.text?.toString()?.trim().orEmpty()
                val model = etModel.text?.toString()?.trim().orEmpty()
                val apiKey = etKey.text?.toString()?.trim().orEmpty()
                val noKey = cbNoKey.isChecked
                if (apiBase.isBlank()) {
                    Toast.makeText(this, "请填写 API Base URL", Toast.LENGTH_SHORT).show()
                    return@setOnClickListener
                }
                if (model.isBlank()) {
                    Toast.makeText(this, "请填写模型 ID", Toast.LENGTH_SHORT).show()
                    return@setOnClickListener
                }
                if (!noKey && apiKey.isBlank() && !canReuseKeyNow()) {
                    Toast.makeText(this, "请填写 API Key，或勾选本机免 Key", Toast.LENGTH_SHORT).show()
                    return@setOnClickListener
                }
                savingExternalConfig = true
                setFormLocked(true)
                hideIme()
                scope.launch {
                    val res = withContext(Dispatchers.IO) {
                        runCatching {
                            AgyChatApp.instance.api.saveVoiceExternalConfig(
                                apiBase = apiBase,
                                model = model,
                                apiKey = apiKey,
                                apiFormat = selectedFormat,
                                noKey = noKey,
                                hostTag = reqTag
                            )
                        }
                    }
                    savingExternalConfig = false
                    if (!isActivityAlive() || AgyChatApp.instance.currentHostTag() != reqTag) {
                        if (sheet.isShowing) runCatching { sheet.dismiss() }
                        return@launch
                    }
                    res.onSuccess { saved ->
                        cachedPcStatus = saved
                        pcStatusError = ""
                        refreshUi()
                        val directModeHint = if (VoiceModelPluginStore.getEngineMode(this@VoicePluginSettingsActivity) == VoiceModelPluginStore.ENGINE_DIRECT_MAIN) {
                            "（当前为直连主会话，切至轻量助手即可使用）"
                        } else {
                            ""
                        }
                        Toast.makeText(
                            this@VoicePluginSettingsActivity,
                            "已启用自定义模型：${shortModelLabel(saved.model)}$directModeHint",
                            Toast.LENGTH_SHORT
                        ).show()
                        if (sheet.isShowing) sheet.dismiss()
                        refreshPcStatus()
                    }.onFailure { e ->
                        if (sheet.isShowing) {
                            setFormLocked(false)
                        }
                        val msg = extractCleanApiError(e, "请检查参数与电脑连接")
                        Toast.makeText(
                            this@VoicePluginSettingsActivity,
                            "保存失败：$msg",
                            Toast.LENGTH_LONG
                        ).show()
                    }
                }
            }
            btnRow.addView(
                btnCancel,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(8) }
            )
            btnRow.addView(
                btnSave,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.3f)
            )
            root.addView(btnRow)

            sheet.setOnDismissListener {
                hideIme()
                if (activeSheet === sheet) activeSheet = null
            }
            sheet.setContentView(root)
            ThemeHelper.safeShowSheet(this, sheet)
            sheet
        }
    }

    private fun confirmResetRouteToAuto() {
        if (resettingExternalConfig) return
        val reqTag = AgyChatApp.instance.currentHostTag()
        showTrackedSheet {
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "恢复自动路由",
                message = "将清除电脑端自定义 API 配置（voice.json），并恢复自动探测本机 pi / Claude / Codex 轻量模型。是否继续？",
                positiveText = "确认恢复",
                negativeText = "取消",
                isDangerous = true,
                onPositive = { triggerResetRouteToAuto(reqTag) }
            )
        }
    }

    private fun triggerResetRouteToAuto(reqTag: HostTag = AgyChatApp.instance.currentHostTag()) {
        if (resettingExternalConfig) return
        if (AgyChatApp.instance.currentHostTag() != reqTag) {
            Toast.makeText(this, "当前主机已切换，请重试", Toast.LENGTH_SHORT).show()
            return
        }
        resettingExternalConfig = true
        scope.launch {
            val res = withContext(Dispatchers.IO) {
                runCatching { AgyChatApp.instance.api.resetVoiceRouteToAuto(reqTag) }
            }
            resettingExternalConfig = false
            if (!isActivityAlive() || AgyChatApp.instance.currentHostTag() != reqTag) return@launch
            res.onSuccess { restored ->
                cachedPcStatus = restored
                pcStatusError = ""
                refreshUi()
                Toast.makeText(this@VoicePluginSettingsActivity, "已恢复自动路由", Toast.LENGTH_SHORT).show()
                refreshPcStatus()
            }.onFailure { e ->
                val msg = extractCleanApiError(e, "请检查电脑连接")
                Toast.makeText(
                    this@VoicePluginSettingsActivity,
                    "恢复失败：$msg",
                    Toast.LENGTH_LONG
                ).show()
            }
        }
    }

    private fun scanAndPickAgentProfile() {
        Toast.makeText(this, "正在扫描电脑端可用模型...", Toast.LENGTH_SHORT).show()
        scope.launch {
            val res = withContext(Dispatchers.IO) {
                runCatching { AgyChatApp.instance.api.fetchVoiceAgentProfiles() }
            }
            if (!isActivityAlive()) return@launch
            res.onFailure { e ->
                Toast.makeText(this@VoicePluginSettingsActivity, "扫描失败：${e.message ?: "请检查电脑连接"}", Toast.LENGTH_LONG).show()
            }.onSuccess { profiles ->
                val available = profiles.filter { it.available }
                if (available.isEmpty()) {
                    val reasons = profiles.joinToString("\n") { "• ${it.label}：${it.reason}" }
                    showTrackedSheet {
                        ThemeHelper.showConfirmSheet(
                            context = this@VoicePluginSettingsActivity,
                            title = "未发现可用本机 Agent",
                            message = (reasons.ifBlank { "电脑端暂未检测到 pi / Claude / Codex 配置。" }) +
                                "\n\n你可以直接填写自己的 OpenAI 兼容 / Anthropic API 或本机 Ollama。",
                            positiveText = "配置自定义 API",
                            negativeText = "取消",
                            onPositive = { showCustomExternalApiSheet() }
                        )
                    }
                    return@onSuccess
                }
                showTrackedSheet {
                    ThemeHelper.showActionSheet(
                        context = this@VoicePluginSettingsActivity,
                        title = "选择电脑端模型源",
                        subtitle = "仅在电脑本地生效，密钥不回传手机",
                        options = available.map { p ->
                            ThemeHelper.SheetAction(
                                title = p.label,
                                subtitle = "${shortModelLabel(p.model)} · ${p.hostLabel}",
                                onClick = { triggerImportFromAgent(p.source) }
                            )
                        }
                    )
                }
            }
        }
    }

    private fun triggerImportFromAgent(source: String) {
        scope.launch {
            val result = withContext(Dispatchers.IO) {
                runCatching { AgyChatApp.instance.api.importVoiceConfigFromAgent(source = source) }
            }
            if (!isActivityAlive()) return@launch
            result.onSuccess { imported ->
                val toastMsg = if (!imported.gatewayReachable && imported.hint.isNotBlank()) {
                    imported.hint
                } else {
                    "已切换为 $source 模型源"
                }
                Toast.makeText(
                    this@VoicePluginSettingsActivity,
                    toastMsg,
                    if (!imported.gatewayReachable) Toast.LENGTH_LONG else Toast.LENGTH_SHORT
                ).show()
                refreshPcStatus()
            }.onFailure { e ->
                Toast.makeText(this@VoicePluginSettingsActivity, "切换失败：${e.message ?: "请检查电脑连接"}", Toast.LENGTH_LONG).show()
            }
        }
    }

    private fun ensurePrivacyConsentThenInstall(pack: VoiceModelPluginStore.VoiceModelPack) {
        if (VoiceModelPluginStore.isPrivacyAccepted(this)) {
            VoiceModelPluginStore.startBackgroundInstall(this, pack)
            return
        }
        showTrackedSheet {
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "语音识别隐私说明",
                message = "语音录音全程在手机端离线识别，原始音频不会上传；仅转写文字经加密通道发往你的电脑端模型整理与回复。",
                positiveText = "开始下载 (~${pack.totalSizeMB} MB)",
                negativeText = "取消",
                onPositive = {
                    VoiceModelPluginStore.setPrivacyAccepted(this, true)
                    VoiceModelPluginStore.startBackgroundInstall(this, pack)
                }
            )
        }
    }

    private fun confirmUninstallAll() {
        showTrackedSheet {
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "清理离线模型",
                message = "将删除本地下载的语音模型文件并释放空间，聊天输入框的通话按钮将暂时隐藏，随时可重新下载。",
                positiveText = "确认清理",
                negativeText = "取消",
                isDangerous = true,
                onPositive = {
                    stopVoicePreviewUi()
                    VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_STOP)
                    VoiceModelPluginStore.cancelBackgroundInstall(this)
                    VoiceModelPluginStore.uninstallAll(this)
                    refreshUi()
                    Toast.makeText(this, "已清理全部离线模型", Toast.LENGTH_SHORT).show()
                }
            )
        }
    }

    private fun toggleVoicePreview() {
        if (!previewFromSheet && (previewPlayer != null || previewBusy)) {
            stopVoicePreviewUi()
            return
        }
        val name = VoiceModelPluginStore.getAssistantName(this)
        val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this)
        startVoicePreview(
            voiceId = voiceOpt.id,
            text = "你好，我是$name，有什么想法直接跟我说就行。",
            fromSheet = false
        )
    }

    private fun startVoicePreview(voiceId: String, text: String, fromSheet: Boolean) {
        stopVoicePreviewUi()
        val gen = previewGeneration
        previewBusy = true
        previewingVoiceId = voiceId
        previewFromSheet = fromSheet
        if (fromSheet) {
            previewStateListener?.invoke(voiceId, PreviewPlaybackState.SYNTHESIZING)
        } else if (::btnPreviewPill.isInitialized) {
            btnPreviewPill.text = "合成中"
        }

        previewJob = scope.launch {
            val bytes = withContext(Dispatchers.IO) {
                runCatching {
                    AgyChatApp.instance.api.synthesizeVoiceTts(
                        text = text,
                        voice = voiceId,
                        rate = "+5%"
                    )
                }
            }
            if (!isActivityAlive() || gen != previewGeneration) return@launch
            bytes.onFailure { e ->
                previewBusy = false
                previewingVoiceId = null
                previewFromSheet = false
                if (fromSheet) {
                    previewStateListener?.invoke(null, PreviewPlaybackState.IDLE)
                } else if (::btnPreviewPill.isInitialized) {
                    btnPreviewPill.text = "试听"
                }
                Toast.makeText(
                    this@VoicePluginSettingsActivity,
                    "试听失败：${e.message ?: "请检查电脑连接"}",
                    Toast.LENGTH_LONG
                ).show()
            }.onSuccess { mp3 ->
                releasePreviewPlayer()
                val prepared = withContext(Dispatchers.IO) {
                    var localMp: MediaPlayer? = null
                    var tmpFile: File? = null
                    try {
                        val f = File(cacheDir, "voice_preview_${gen}_${System.currentTimeMillis()}.mp3")
                        f.writeBytes(mp3)
                        tmpFile = f
                        val mp = MediaPlayer()
                        localMp = mp
                        mp.apply {
                            setAudioAttributes(
                                AudioAttributes.Builder()
                                    .setUsage(AudioAttributes.USAGE_MEDIA)
                                    .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                                    .build()
                            )
                            setDataSource(f.absolutePath)
                            prepare()
                        }
                        currentCoroutineContext().ensureActive()
                        Result.success(Pair(mp, f))
                    } catch (ce: CancellationException) {
                        runCatching { localMp?.release() }
                        runCatching { tmpFile?.delete() }
                        throw ce
                    } catch (e: Throwable) {
                        runCatching { localMp?.release() }
                        runCatching { tmpFile?.delete() }
                        Result.failure(e)
                    }
                }
                if (!isActivityAlive() || gen != previewGeneration) {
                    prepared.onSuccess { (mp, f) ->
                        runCatching { mp.release() }
                        runCatching { f.delete() }
                    }
                    return@launch
                }
                previewBusy = false
                prepared.onFailure { e ->
                    previewingVoiceId = null
                    previewFromSheet = false
                    if (fromSheet) {
                        previewStateListener?.invoke(null, PreviewPlaybackState.IDLE)
                    } else if (::btnPreviewPill.isInitialized) {
                        btnPreviewPill.text = "试听"
                    }
                    Toast.makeText(
                        this@VoicePluginSettingsActivity,
                        "播放失败：${e.message}",
                        Toast.LENGTH_SHORT
                    ).show()
                }.onSuccess { (mp, f) ->
                    previewTempFile = f
                    previewPlayer = mp
                    if (fromSheet) {
                        previewStateListener?.invoke(voiceId, PreviewPlaybackState.PLAYING)
                    } else if (::btnPreviewPill.isInitialized) {
                        btnPreviewPill.text = "停止"
                    }
                    mp.setOnCompletionListener {
                        if (gen != previewGeneration) return@setOnCompletionListener
                        releasePreviewPlayer()
                        previewingVoiceId = null
                        previewFromSheet = false
                        if (isActivityAlive()) {
                            if (fromSheet) {
                                previewStateListener?.invoke(null, PreviewPlaybackState.IDLE)
                            } else if (::btnPreviewPill.isInitialized) {
                                btnPreviewPill.text = "试听"
                            }
                        }
                    }
                    mp.setOnErrorListener { _, _, _ ->
                        if (gen != previewGeneration) return@setOnErrorListener true
                        releasePreviewPlayer()
                        previewingVoiceId = null
                        previewFromSheet = false
                        if (isActivityAlive()) {
                            if (fromSheet) {
                                previewStateListener?.invoke(null, PreviewPlaybackState.IDLE)
                            } else if (::btnPreviewPill.isInitialized) {
                                btnPreviewPill.text = "试听"
                            }
                        }
                        true
                    }
                    val started = runCatching { mp.start() }
                    if (started.isFailure) {
                        releasePreviewPlayer()
                        previewingVoiceId = null
                        previewFromSheet = false
                        if (isActivityAlive()) {
                            if (fromSheet) {
                                previewStateListener?.invoke(null, PreviewPlaybackState.IDLE)
                            } else if (::btnPreviewPill.isInitialized) {
                                btnPreviewPill.text = "试听"
                            }
                            Toast.makeText(
                                this@VoicePluginSettingsActivity,
                                "播放失败：${started.exceptionOrNull()?.message ?: "音频启动失败"}",
                                Toast.LENGTH_SHORT
                            ).show()
                        }
                    }
                }
            }
        }
    }

    private fun releasePreviewPlayer() {
        val player = previewPlayer
        previewPlayer = null
        if (player != null) {
            runCatching {
                if (player.isPlaying) player.stop()
            }
            runCatching {
                player.release()
            }
        }
        runCatching { previewTempFile?.delete() }
        previewTempFile = null
    }

    private fun colorOf(resId: Int): Int = ContextCompat.getColor(this, resId)

    private fun withAlpha(color: Int, alpha: Int): Int =
        Color.argb(alpha.coerceIn(0, 255), Color.red(color), Color.green(color), Color.blue(color))

    private fun roundedRect(fillColor: Int, radiusPx: Float): GradientDrawable =
        GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusPx
            setColor(fillColor)
        }

    private fun selectableRectDrawable(): android.graphics.drawable.Drawable? {
        val tv = TypedValue()
        return if (theme.resolveAttribute(android.R.attr.selectableItemBackground, tv, true) && tv.resourceId != 0) {
            ContextCompat.getDrawable(this, tv.resourceId)
        } else null
    }

    private fun selectableBorderlessDrawable(): android.graphics.drawable.Drawable? {
        val tv = TypedValue()
        return if (theme.resolveAttribute(android.R.attr.selectableItemBackgroundBorderless, tv, true) && tv.resourceId != 0) {
            ContextCompat.getDrawable(this, tv.resourceId)
        } else null
    }

    private fun dp(v: Int): Int = (v * resources.displayMetrics.density).toInt()

    private fun lp(top: Int = 0, bottom: Int = 0) =
        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            topMargin = dp(top)
            bottomMargin = dp(bottom)
        }
}
