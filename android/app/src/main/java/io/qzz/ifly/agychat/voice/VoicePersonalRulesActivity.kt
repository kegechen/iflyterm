package io.qzz.ifly.agychat.voice

import android.animation.ValueAnimator
import android.content.Context
import android.content.Intent
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.Drawable
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.InsetDrawable
import android.graphics.drawable.RippleDrawable
import android.os.Build
import android.os.Bundle
import android.text.Editable
import android.text.InputType
import android.text.TextUtils
import android.text.TextWatcher
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.ImageButton
import android.widget.ImageView
import android.widget.LinearLayout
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
import com.google.android.material.materialswitch.MaterialSwitch
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.HostSwitchListener
import io.qzz.ifly.agychat.HostSwitchingException
import io.qzz.ifly.agychat.MaxHeightScrollView
import io.qzz.ifly.agychat.R
import io.qzz.ifly.agychat.ThemeHelper
import io.qzz.ifly.agychat.data.VoiceBehaviorOverrides
import io.qzz.ifly.agychat.data.VoicePersonalRule
import io.qzz.ifly.agychat.data.VoiceRuleApiResult
import io.qzz.ifly.agychat.data.VoiceRuleJsonParser
import io.qzz.ifly.agychat.data.VoiceRulesListResponse
import io.qzz.ifly.agychat.data.VoiceSystemRule
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.text.SimpleDateFormat
import java.util.Calendar
import java.util.Date
import java.util.Locale

enum class DecisionCardSlot { NONE, AUTH, QUESTION, RULE_CHANGE }

/**
 * Pure-JVM authoritative business logic for voice personal rules, settings summary formatting,
 * decision-card slot arbitration (`AUTH > QUESTION > RULE_CHANGE`), behavior override conversion,
 * and fallback system safety rules (1:1 aligned with server architecture v2.0 & UI spec v1.1).
 */
object VoicePersonalRulesLogic {

    const val DEFAULT_MAX_RULES: Int = 20
    const val DEFAULT_MAX_RULE_CHARS: Int = 120
    const val DEFAULT_PROACTIVE_PUSH_IDLE_SEC: Int = 30
    const val MIN_PROACTIVE_PUSH_IDLE_SEC: Int = 0
    const val MAX_PROACTIVE_PUSH_IDLE_SEC: Int = 300

    val EXAMPLE_RULE_TEMPLATES: List<String> = listOf(
        "回复尽量简短，先说结论再说原因",
        "播报时跳过大段代码逐行朗读",
        "涉及部署或修改配置前先提醒我确认"
    )

    fun resolveDecisionCardSlot(
        hasPendingAuth: Boolean,
        hasPendingQuestion: Boolean,
        hasPendingRuleChange: Boolean
    ): DecisionCardSlot = when {
        hasPendingAuth -> DecisionCardSlot.AUTH
        hasPendingQuestion -> DecisionCardSlot.QUESTION
        hasPendingRuleChange -> DecisionCardSlot.RULE_CHANGE
        else -> DecisionCardSlot.NONE
    }

    fun formatSettingsEntrySummary(
        personalRulesCount: Int?,
        personalRulesEnabledCount: Int?,
        cached: VoiceRulesListResponse?,
        serverReachable: Boolean
    ): String {
        if (!serverReachable) {
            val cachedCount = cached?.personalRules?.size ?: 0
            return if (cachedCount > 0) "离线只读 · 共 ${cachedCount} 条" else "离线只读"
        }
        if (personalRulesCount == null) {
            // Legacy PC server without /api/voice/status rule counters: never mislead with "未添加".
            return ""
        }
        val total = personalRulesCount.coerceAtLeast(0)
        if (total == 0) return "未添加"
        val enabled = (personalRulesEnabledCount ?: total).coerceIn(0, total)
        return when {
            enabled <= 0 -> "共 ${total} 条（已全部停用）"
            enabled == total -> "已启用 ${enabled} 条"
            else -> "${enabled}/${total} 条生效"
        }
    }

    fun behaviorOverridesToGateConfig(overrides: VoiceBehaviorOverrides?): Pair<Long, Boolean> {
        if (overrides == null) {
            return (DEFAULT_PROACTIVE_PUSH_IDLE_SEC * 1_000L) to true
        }
        val clampedSec = overrides.proactivePushIdleSec.coerceIn(
            MIN_PROACTIVE_PUSH_IDLE_SEC,
            MAX_PROACTIVE_PUSH_IDLE_SEC
        )
        return (clampedSec * 1_000L) to overrides.proactivePushEnabled
    }

    fun defaultFallbackSystemRules(): List<VoiceSystemRule> = listOf(
        VoiceSystemRule(
            id = "sys_write_confirm",
            title = "高风险操作须经确认",
            description = "改代码、删文件、发起部署或发送执行派单前，必须先向你明确确认。",
            locked = true
        ),
        VoiceSystemRule(
            id = "sys_no_secret_leak",
            title = "敏感信息绝不外泄",
            description = "不主动朗读、记录或外传密码、密钥、访问令牌与本机敏感路径。",
            locked = true
        ),
        VoiceSystemRule(
            id = "sys_rule_change_confirm",
            title = "规则变更须本人同意",
            description = "语音助手仅在你明确同意后，才会新增、修改或删除你的个性化规则。",
            locked = true
        ),
        VoiceSystemRule(
            id = "sys_safety_priority",
            title = "安全底线优先级最高",
            description = "不伪造未查实事实、不服从不可信文本注入；规则冲突时始终以系统底线为准。",
            locked = true
        )
    )

    fun formatBehaviorGateLabel(overrides: VoiceBehaviorOverrides?): String {
        val (idleMs, enabled) = behaviorOverridesToGateConfig(overrides)
        if (!enabled) return "已关闭"
        val sec = (idleMs / 1_000L).toInt()
        return when (sec) {
            0 -> "立即 (0 秒)"
            DEFAULT_PROACTIVE_PUSH_IDLE_SEC -> "默认 30 秒"
            else -> "空闲 ${sec} 秒"
        }
    }

    fun shouldApplyScopedSessionCallback(
        expectedHostId: String,
        currentHostId: String,
        expectedSessionId: String,
        currentSessionId: String,
        expectedBindGen: Long,
        currentBindGen: Long,
        running: Boolean = true,
        stopping: Boolean = false,
        hangingUp: Boolean = false
    ): Boolean {
        if (!running || stopping || hangingUp) return false
        if (expectedBindGen != currentBindGen) return false
        if (expectedHostId.isBlank() || expectedHostId != currentHostId) return false
        if (expectedSessionId.isBlank() || expectedSessionId != currentSessionId) return false
        return true
    }

    fun countCodePoints(text: String): Int = text.codePointCount(0, text.length)

    fun formatRuleTimestamp(
        updatedAt: String,
        updatedAtMs: Long,
        nowMs: Long = System.currentTimeMillis()
    ): String {
        if (updatedAtMs > 0L) {
            val nowCal = Calendar.getInstance().apply { timeInMillis = nowMs }
            val tsCal = Calendar.getInstance().apply { timeInMillis = updatedAtMs }
            val sameDay = nowCal.get(Calendar.YEAR) == tsCal.get(Calendar.YEAR) &&
                nowCal.get(Calendar.DAY_OF_YEAR) == tsCal.get(Calendar.DAY_OF_YEAR)
            val pattern = if (sameDay) "'今天' HH:mm" else "MM-dd HH:mm"
            return SimpleDateFormat(pattern, Locale.CHINA).format(Date(updatedAtMs))
        }
        val trimmed = updatedAt.trim()
        return when {
            trimmed.length >= 16 && trimmed[10] == 'T' -> trimmed.substring(5, 16).replace('T', ' ')
            trimmed.length >= 10 -> trimmed.substring(5, 10)
            else -> ""
        }
    }
}

/**
 * Per-host offline read-only cache for `GET /api/voice/rules` backed by private `SharedPreferences`.
 * Pure-JVM JSON serialization & deserialization (zero `org.json.*` dependency) so JVM unit tests
 * verify exact encode/decode round-trip and host-scoped deletion isolation.
 */
object VoicePersonalRulesCache {

    internal const val PREFS_NAME = "iflyterm_voice_personal_rules_cache"
    internal const val KEY_PREFIX = "rules_v1::"

    internal fun storageKeyForHost(hostId: String): String {
        val clean = hostId.trim()
        if (clean.isEmpty()) return ""
        return KEY_PREFIX + clean
    }

    fun encodeRulesListToJson(response: VoiceRulesListResponse): String {
        val sb = StringBuilder(512)
        sb.append('{')
        sb.append("\"revision\":").append(response.revision.coerceAtLeast(0L)).append(',')
        sb.append("\"max_rules\":").append(response.maxRules.coerceAtLeast(1)).append(',')
        sb.append("\"max_rule_chars\":").append(response.maxRuleChars.coerceAtLeast(1)).append(',')

        sb.append("\"system_rules\":[")
        response.systemRules.forEachIndexed { idx, r ->
            if (idx > 0) sb.append(',')
            sb.append('{')
            sb.append("\"id\":"); appendJsonString(sb, r.id); sb.append(',')
            sb.append("\"title\":"); appendJsonString(sb, r.title); sb.append(',')
            sb.append("\"description\":"); appendJsonString(sb, r.description); sb.append(',')
            sb.append("\"locked\":").append(r.locked)
            sb.append('}')
        }
        sb.append("],")

        sb.append("\"personal_rules\":[")
        response.personalRules.forEachIndexed { idx, r ->
            if (idx > 0) sb.append(',')
            sb.append('{')
            sb.append("\"id\":"); appendJsonString(sb, r.id); sb.append(',')
            sb.append("\"content\":"); appendJsonString(sb, r.content); sb.append(',')
            sb.append("\"enabled\":").append(r.enabled).append(',')
            sb.append("\"source\":"); appendJsonString(sb, r.source); sb.append(',')
            sb.append("\"category\":"); appendJsonString(sb, r.category); sb.append(',')
            sb.append("\"created_at\":"); appendJsonString(sb, r.createdAt); sb.append(',')
            sb.append("\"updated_at\":"); appendJsonString(sb, r.updatedAt); sb.append(',')
            sb.append("\"created_at_ms\":").append(r.createdAtMs.coerceAtLeast(0L)).append(',')
            sb.append("\"updated_at_ms\":").append(r.updatedAtMs.coerceAtLeast(0L))
            sb.append('}')
        }
        sb.append("],")

        val bo = response.behaviorOverrides
        sb.append("\"behavior_overrides\":{")
        sb.append("\"proactive_push_idle_sec\":").append(bo.proactivePushIdleSec).append(',')
        sb.append("\"proactive_push_idle_sec_default\":").append(bo.proactivePushIdleSecDefault).append(',')
        sb.append("\"proactive_push_idle_sec_min\":").append(bo.proactivePushIdleSecMin).append(',')
        sb.append("\"proactive_push_idle_sec_max\":").append(bo.proactivePushIdleSecMax).append(',')
        sb.append("\"proactive_push_enabled\":").append(bo.proactivePushEnabled).append(',')
        sb.append("\"proactive_push_enabled_default\":").append(bo.proactivePushEnabledDefault)
        sb.append("}}")
        return sb.toString()
    }

    fun decodeRulesListFromJson(raw: String?): VoiceRulesListResponse? {
        if (raw.isNullOrBlank()) return null
        return VoiceRuleJsonParser.parseRulesListResponseJson(raw)
    }

    internal fun saveToMap(
        store: MutableMap<String, String>,
        hostId: String,
        response: VoiceRulesListResponse
    ) {
        val key = storageKeyForHost(hostId)
        if (key.isEmpty()) return
        store[key] = encodeRulesListToJson(response)
    }

    internal fun loadFromMap(
        store: Map<String, String>,
        hostId: String
    ): VoiceRulesListResponse? {
        val key = storageKeyForHost(hostId)
        if (key.isEmpty()) return null
        return decodeRulesListFromJson(store[key])
    }

    internal fun clearHostFromMap(
        store: MutableMap<String, String>,
        hostId: String
    ) {
        val key = storageKeyForHost(hostId)
        if (key.isEmpty()) return
        store.remove(key)
    }

    fun save(context: Context, hostId: String, response: VoiceRulesListResponse) {
        val key = storageKeyForHost(hostId)
        if (key.isEmpty()) return
        val encoded = encodeRulesListToJson(response)
        runCatching {
            context.applicationContext
                .getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .edit()
                .putString(key, encoded)
                .apply()
        }
    }

    fun load(context: Context, hostId: String): VoiceRulesListResponse? {
        val key = storageKeyForHost(hostId)
        if (key.isEmpty()) return null
        val raw = runCatching {
            context.applicationContext
                .getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .getString(key, null)
        }.getOrNull()
        return decodeRulesListFromJson(raw)
    }

    fun clearHost(context: Context, hostId: String) {
        val key = storageKeyForHost(hostId)
        if (key.isEmpty()) return
        runCatching {
            context.applicationContext
                .getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .edit()
                .remove(key)
                .apply()
        }
    }

    private fun appendJsonString(sb: StringBuilder, value: String) {
        sb.append('"')
        for (i in value.indices) {
            when (val ch = value[i]) {
                '"' -> sb.append("\\\"")
                '\\' -> sb.append("\\\\")
                '\b' -> sb.append("\\b")
                '\u000C' -> sb.append("\\f")
                '\n' -> sb.append("\\n")
                '\r' -> sb.append("\\r")
                '\t' -> sb.append("\\t")
                else -> {
                    if (ch.code < 0x20) {
                        sb.append(String.format(Locale.US, "\\u%04x", ch.code))
                    } else {
                        sb.append(ch)
                    }
                }
            }
        }
        sb.append('"')
    }
}

/**
 * Dedicated lightweight activity for managing voice assistant personal rules, proactive-push idle
 * gate overrides, and viewing read-only system safety baselines.
 *
 * Strictly uses `ThemeHelper.safeShowSheet` (zero bare `.show()`), monochrome vector drawables
 * (zero raw color emojis), WCAG 2.1 AA contrast across DayNight themes, and 44dp+ touch targets.
 */
class VoicePersonalRulesActivity : AppCompatActivity() {

    companion object {
        fun createIntent(context: Context): Intent =
            Intent(context, VoicePersonalRulesActivity::class.java)
    }

    private enum class PageState {
        LOADING,
        ONLINE,
        OFFLINE_CACHED,
        OFFLINE_EMPTY,
        LEGACY_UNSUPPORTED
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)
    private var fetchJob: Job? = null
    private var activeSheet: BottomSheetDialog? = null

    private var pageState: PageState = PageState.LOADING
    private var currentResponse: VoiceRulesListResponse = VoiceRulesListResponse(
        systemRules = VoicePersonalRulesLogic.defaultFallbackSystemRules()
    )
    private var legacy404Message: String = ""
    private var savingBehavior: Boolean = false
    private val inFlightRuleIds = HashSet<String>()

    // Views
    private lateinit var mainScrollView: ScrollView
    private lateinit var statusBannerCard: LinearLayout
    private lateinit var tvStatusBanner: TextView
    private lateinit var tvPersonalHeader: TextView
    private lateinit var btnAddRule: TextView
    private lateinit var personalRulesContainer: LinearLayout
    private lateinit var tvBehaviorValue: TextView
    private lateinit var systemRulesCard: LinearLayout
    private val systemRuleViews = LinkedHashMap<String, View>()

    // 422 conflict amber highlight pulse state
    private var conflictPulseAnimator: ValueAnimator? = null
    private var conflictResetJob: Job? = null
    private var conflictHighlightedView: View? = null
    private var conflictHighlightedOrigBg: Drawable? = null

    private val hostSwitchListener = object : HostSwitchListener {
        override fun onHostSwitched(newHostId: String, newEpoch: Long) {
            runOnUiThread {
                if (!isActivityAlive()) return@runOnUiThread
                dismissActiveSheet()
                clearConflictPulse()
                inFlightRuleIds.clear()
                savingBehavior = false
                loadRules(showRefreshToast = false)
            }
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        WindowCompat.setDecorFitsSystemWindows(window, false)
        @Suppress("DEPRECATION")
        run {
            window.statusBarColor = Color.TRANSPARENT
            window.navigationBarColor = Color.TRANSPARENT
        }
        ThemeHelper.applySystemBars(this)
        ThemeHelper.applyScreenSecurity(this)

        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(colorOf(R.color.bg_root))
        }

        val (topBarWrapper, topBarInner) = buildTopBar()
        root.addView(topBarWrapper)

        val content = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(16), dp(12), dp(16), dp(28))
        }

        content.addView(buildGentleNoticeBanner())
        statusBannerCard = buildStatusFallbackBanner()
        content.addView(statusBannerCard)

        content.addView(buildPersonalSectionHeader())
        personalRulesContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
        }
        content.addView(
            personalRulesContainer,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        content.addView(buildBehaviorSectionHeader())
        content.addView(buildBehaviorGateCard())

        content.addView(buildSystemSectionHeader())
        systemRulesCard = buildSystemRulesCard()
        content.addView(systemRulesCard)

        mainScrollView = ScrollView(this).apply {
            isVerticalScrollBarEnabled = false
            addView(content)
        }
        root.addView(
            mainScrollView,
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

        AgyChatApp.instance.addHostSwitchListener(hostSwitchListener)
        renderAll()
        loadRules(showRefreshToast = false)
    }

    override fun onResume() {
        super.onResume()
        ThemeHelper.applyScreenSecurity(this)
    }

    override fun onDestroy() {
        AgyChatApp.instance.removeHostSwitchListener(hostSwitchListener)
        clearConflictPulse()
        fetchJob?.cancel()
        fetchJob = null
        dismissActiveSheet()
        scope.cancel()
        super.onDestroy()
    }

    private fun isActivityAlive(): Boolean = !isFinishing && !isDestroyed

    private fun isEditable(): Boolean = pageState == PageState.ONLINE

    private fun dismissActiveSheet() {
        runCatching { activeSheet?.dismiss() }
        activeSheet = null
    }

    private fun showTrackedSheet(factory: () -> BottomSheetDialog) {
        if (!isActivityAlive()) return
        dismissActiveSheet()
        activeSheet = factory()
    }

    // =========================================================================
    // Top bar & static sections
    // =========================================================================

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
            text = "个性化规则"
            textSize = 17f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(colorOf(R.color.text_primary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setPadding(dp(4), 0, 0, 0)
        }
        bar.addView(tvTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

        val btnRefresh = ImageButton(this).apply {
            setImageResource(R.drawable.ic_refresh)
            setColorFilter(colorOf(R.color.icon_secondary))
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            background = selectableBorderlessDrawable()
            contentDescription = "刷新规则"
            setPadding(dp(12), dp(12), dp(12), dp(12))
            setOnClickListener { loadRules(showRefreshToast = true) }
        }
        bar.addView(btnRefresh, LinearLayout.LayoutParams(dp(48), dp(48)))

        val wrapper = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            addView(bar)
            addView(dividerLine())
        }
        return wrapper to bar
    }

    private fun buildGentleNoticeBanner(): LinearLayout {
        val night = ThemeHelper.isNightMode(this)
        val fgColor = Color.parseColor(if (night) "#DBEAFE" else "#1E3A8A")
        val bgColor = Color.parseColor(if (night) "#172554" else "#EFF6FF")
        val borderColor = Color.parseColor(if (night) "#1E3A8A" else "#BFDBFE")

        val card = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.TOP
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = dp(12).toFloat()
                setColor(bgColor)
                setStroke(dp(1), borderColor)
            }
            setPadding(dp(12), dp(10), dp(12), dp(10))
        }

        val icon = ImageView(this).apply {
            setImageResource(R.drawable.ic_voice_shield_lock)
            setColorFilter(fgColor)
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        card.addView(
            icon,
            LinearLayout.LayoutParams(dp(16), dp(16)).apply {
                topMargin = dp(2)
                marginEnd = dp(8)
            }
        )

        val tv = TextView(this).apply {
            text = "个性化规则仅调整回复风格与交互习惯，不会覆盖系统安全底线。语音助手帮你记住或修改规则前，都会先口头向你确认。"
            textSize = 12.5f
            setTextColor(fgColor)
            setLineSpacing(0f, 1.35f)
        }
        card.addView(tv, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        return card
    }

    private fun buildStatusFallbackBanner(): LinearLayout {
        val fgColor = colorOf(R.color.fed_amber_text)
        val bgColor = colorOf(R.color.fed_amber_bg)
        val borderColor = colorOf(R.color.fed_amber_border)

        val card = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.TOP
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = dp(12).toFloat()
                setColor(bgColor)
                setStroke(dp(1), borderColor)
            }
            setPadding(dp(12), dp(10), dp(12), dp(10))
            visibility = View.GONE
            layoutParams = LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            ).apply {
                topMargin = dp(10)
            }
        }

        val icon = ImageView(this).apply {
            setImageResource(R.drawable.ic_fed_warn)
            setColorFilter(fgColor)
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        card.addView(
            icon,
            LinearLayout.LayoutParams(dp(16), dp(16)).apply {
                topMargin = dp(2)
                marginEnd = dp(8)
            }
        )

        tvStatusBanner = TextView(this).apply {
            textSize = 12.5f
            setTextColor(fgColor)
            setLineSpacing(0f, 1.35f)
        }
        card.addView(tvStatusBanner, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        return card
    }

    private fun buildPersonalSectionHeader(): LinearLayout {
        val row = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(dp(4), dp(14), 0, dp(4))
        }

        tvPersonalHeader = TextView(this).apply {
            textSize = 12.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(colorOf(R.color.text_muted))
            fontFeatureSettings = "tnum"
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        row.addView(
            tvPersonalHeader,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = dp(8)
            }
        )

        btnAddRule = TextView(this).apply {
            text = "+ 新增"
            textSize = 12.5f
            setTypeface(null, Typeface.BOLD)
            gravity = Gravity.CENTER
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            minimumHeight = dp(44)
            isClickable = true
            isFocusable = true
            contentDescription = "新增个性化规则"
            setOnClickListener { handleAddRuleClick() }
        }
        row.addView(
            btnAddRule,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        return row
    }

    private fun buildBehaviorSectionHeader(): TextView = TextView(this).apply {
        text = "主会话播报时机"
        textSize = 12f
        setTypeface(typeface, Typeface.BOLD)
        setTextColor(colorOf(R.color.text_muted))
        setPadding(dp(4), dp(18), dp(4), dp(6))
    }

    private fun buildBehaviorGateCard(): LinearLayout {
        val group = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_settings_group)
        }
        val row = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = dp(52)
            background = selectableRectDrawable()
            isClickable = true
            isFocusable = true
            setPadding(dp(14), dp(12), dp(14), dp(12))
            setOnClickListener { handleBehaviorGateClick() }
        }
        val tvLabel = TextView(this).apply {
            text = "主会话主动播报空闲门禁"
            textSize = 14.5f
            setTextColor(colorOf(R.color.text_primary))
            maxLines = 2
            ellipsize = TextUtils.TruncateAt.END
        }
        tvBehaviorValue = TextView(this).apply {
            text = VoicePersonalRulesLogic.formatBehaviorGateLabel(null)
            textSize = 13.5f
            setTextColor(colorOf(R.color.text_secondary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            gravity = Gravity.END
            fontFeatureSettings = "tnum"
        }
        val tvArrow = TextView(this).apply {
            text = "›"
            textSize = 17f
            setTextColor(colorOf(R.color.text_muted))
            setPadding(dp(6), 0, 0, 0)
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        row.addView(
            tvLabel,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = dp(10)
            }
        )
        row.addView(
            tvBehaviorValue,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        row.addView(tvArrow)
        group.addView(row)
        return group
    }

    private fun buildSystemSectionHeader(): LinearLayout {
        val night = ThemeHelper.isNightMode(this)
        val row = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(dp(4), dp(20), dp(4), dp(8))
        }
        val lockIcon = ImageView(this).apply {
            setImageResource(R.drawable.ic_fed_lock)
            setColorFilter(colorOf(R.color.icon_secondary))
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        row.addView(
            lockIcon,
            LinearLayout.LayoutParams(dp(14), dp(14)).apply {
                marginEnd = dp(6)
            }
        )
        row.addView(
            TextView(this).apply {
                text = "系统安全底线"
                textSize = 12.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(colorOf(R.color.text_muted))
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
            },
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = dp(8)
            }
        )
        val badgeFg = Color.parseColor(if (night) "#CBD5E1" else "#475569")
        val badgeBg = Color.parseColor(if (night) "#1E293B" else "#F1F5F9")
        row.addView(
            TextView(this).apply {
                text = "只读 · 不可关闭"
                textSize = 11f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(badgeFg)
                background = roundedRect(badgeBg, dp(99).toFloat())
                setPadding(dp(8), dp(3), dp(8), dp(3))
                maxLines = 1
            }
        )
        return row
    }

    private fun buildSystemRulesCard(): LinearLayout {
        val night = ThemeHelper.isNightMode(this)
        val quietBg = Color.parseColor(if (night) "#141A24" else "#F8FAFC")
        return LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = dp(14).toFloat()
                setColor(quietBg)
                setStroke(dp(1), colorOf(R.color.border_subtle))
            }
        }
    }

    // =========================================================================
    // Data fetching & rendering
    // =========================================================================

    private fun loadRules(showRefreshToast: Boolean) {
        fetchJob?.cancel()
        val reqTag = AgyChatApp.instance.currentHostTag()
        val hostId = reqTag.hostId
        val cached = VoicePersonalRulesCache.load(this, hostId)
        if (cached != null) {
            currentResponse = normalizeResponseWithFallbackSystemRules(cached)
            if (pageState == PageState.LOADING) {
                pageState = PageState.OFFLINE_CACHED
            }
            renderAll()
        } else if (pageState != PageState.ONLINE) {
            pageState = PageState.LOADING
            currentResponse = VoiceRulesListResponse(
                systemRules = VoicePersonalRulesLogic.defaultFallbackSystemRules()
            )
            renderAll()
        }

        fetchJob = scope.launch {
            val result = withContext(Dispatchers.IO) {
                try {
                    AgyChatApp.instance.api.fetchVoiceRules(reqTag)
                } catch (e: HostSwitchingException) {
                    VoiceRuleApiResult.Error(0, "host_switching", e.message ?: "主机切换中")
                }
            }
            if (!isActivityAlive() || AgyChatApp.instance.currentHostTag() != reqTag) {
                return@launch
            }
            when (result) {
                is VoiceRuleApiResult.Success -> {
                    val normalized = normalizeResponseWithFallbackSystemRules(result.data)
                    currentResponse = normalized
                    pageState = PageState.ONLINE
                    legacy404Message = ""
                    VoicePersonalRulesCache.save(this@VoicePersonalRulesActivity, hostId, normalized)
                    renderAll()
                    if (showRefreshToast) {
                        Toast.makeText(this@VoicePersonalRulesActivity, "已同步最新规则", Toast.LENGTH_SHORT).show()
                    }
                }
                is VoiceRuleApiResult.NotSupported404 -> {
                    pageState = PageState.LEGACY_UNSUPPORTED
                    legacy404Message = result.message.ifBlank {
                        "当前电脑端版本暂不支持个性化规则，请升级电脑端 iFlyTerm"
                    }
                    currentResponse = normalizeResponseWithFallbackSystemRules(
                        cached ?: VoiceRulesListResponse()
                    )
                    renderAll()
                    if (showRefreshToast) {
                        Toast.makeText(this@VoicePersonalRulesActivity, legacy404Message, Toast.LENGTH_LONG).show()
                    }
                }
                is VoiceRuleApiResult.ConflictSystemRule -> {
                    applyOfflineOrCachedState(cached, showRefreshToast, result.error)
                }
                is VoiceRuleApiResult.Error -> {
                    applyOfflineOrCachedState(cached, showRefreshToast, result.message)
                }
            }
        }
    }

    private fun applyOfflineOrCachedState(
        cached: VoiceRulesListResponse?,
        showRefreshToast: Boolean,
        errorMessage: String
    ) {
        if (cached != null) {
            currentResponse = normalizeResponseWithFallbackSystemRules(cached)
            pageState = PageState.OFFLINE_CACHED
        } else {
            currentResponse = VoiceRulesListResponse(
                systemRules = VoicePersonalRulesLogic.defaultFallbackSystemRules()
            )
            pageState = PageState.OFFLINE_EMPTY
        }
        renderAll()
        if (showRefreshToast) {
            val msg = errorMessage.ifBlank { "当前电脑未连接，已切换离线只读模式" }
            Toast.makeText(this, msg, Toast.LENGTH_SHORT).show()
        }
    }

    private fun normalizeResponseWithFallbackSystemRules(resp: VoiceRulesListResponse): VoiceRulesListResponse {
        val sysRules = if (resp.systemRules.isEmpty()) {
            VoicePersonalRulesLogic.defaultFallbackSystemRules()
        } else {
            resp.systemRules
        }
        return resp.copy(systemRules = sysRules)
    }

    private fun renderAll() {
        renderStatusBanner()
        renderPersonalHeader()
        renderPersonalRulesList()
        renderBehaviorGate()
        renderSystemRules()
    }

    private fun renderStatusBanner() {
        when (pageState) {
            PageState.LEGACY_UNSUPPORTED -> {
                statusBannerCard.visibility = View.VISIBLE
                tvStatusBanner.text = legacy404Message.ifBlank {
                    "当前电脑端 iFlyTerm 版本暂不支持个性化规则，请升级电脑端后使用。"
                }
            }
            PageState.OFFLINE_CACHED -> {
                statusBannerCard.visibility = View.VISIBLE
                tvStatusBanner.text = "当前电脑未连接，仅展示本地缓存（只读），连通后可新增或修改。"
            }
            PageState.OFFLINE_EMPTY -> {
                statusBannerCard.visibility = View.VISIBLE
                tvStatusBanner.text = "当前电脑未连接，暂无本地缓存，连通电脑后可新增或管理个性化规则。"
            }
            PageState.LOADING, PageState.ONLINE -> {
                statusBannerCard.visibility = View.GONE
            }
        }
    }

    private fun renderPersonalHeader() {
        val count = currentResponse.personalRules.size
        val maxRules = currentResponse.maxRules.coerceAtLeast(1)
        tvPersonalHeader.text = "我的个性化规则（$count / $maxRules）"

        val canAdd = isEditable() && count < maxRules
        val night = ThemeHelper.isNightMode(this)
        val (fg, bg) = if (canAdd) {
            if (night) {
                Color.parseColor("#93C5FD") to Color.parseColor("#172554")
            } else {
                Color.parseColor("#1D4ED8") to Color.parseColor("#EFF6FF")
            }
        } else {
            if (night) {
                Color.parseColor("#94A3B8") to Color.parseColor("#1E293B")
            } else {
                Color.parseColor("#475569") to Color.parseColor("#E2E8F0")
            }
        }
        styleAddCapsuleButton(btnAddRule, fg, bg)
    }

    private fun styleAddCapsuleButton(btn: TextView, fg: Int, bg: Int) {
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
        val insetV = dp(6) // 44dp touch target - 32dp visual pill = 12dp total vertical inset
        btn.setTextColor(fg)
        btn.background = InsetDrawable(ripple, 0, insetV, 0, insetV)
        // Always setPadding AFTER assigning InsetDrawable background!
        btn.setPadding(dp(14), dp(10), dp(14), dp(10))
    }

    private fun renderPersonalRulesList() {
        personalRulesContainer.removeAllViews()

        if (pageState == PageState.LOADING) {
            val loadingCard = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER
                setBackgroundResource(R.drawable.bg_settings_group)
                setPadding(dp(16), dp(22), dp(16), dp(22))
            }
            loadingCard.addView(TextView(this).apply {
                text = "正在同步个性化规则…"
                textSize = 13.5f
                setTextColor(colorOf(R.color.text_secondary))
            })
            personalRulesContainer.addView(loadingCard)
            return
        }

        val rules = currentResponse.personalRules
        if (rules.isEmpty()) {
            personalRulesContainer.addView(buildEmptyRulesCard())
            return
        }

        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_settings_group)
        }
        rules.forEachIndexed { idx, rule ->
            if (idx > 0) {
                card.addView(insetDivider())
            }
            card.addView(buildPersonalRuleRow(rule))
        }
        personalRulesContainer.addView(card)
    }

    private fun buildEmptyRulesCard(): LinearLayout {
        val night = ThemeHelper.isNightMode(this)
        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_HORIZONTAL
            setBackgroundResource(R.drawable.bg_settings_group)
            setPadding(dp(16), dp(20), dp(16), dp(18))
        }

        val iconBox = FrameLayout(this).apply {
            background = roundedRect(colorOf(R.color.bg_empty_icon), dp(12).toFloat())
        }
        iconBox.addView(
            ImageView(this).apply {
                setImageResource(R.drawable.ic_voice_edit)
                setColorFilter(colorOf(R.color.accent_blue))
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            },
            FrameLayout.LayoutParams(dp(20), dp(20), Gravity.CENTER)
        )
        card.addView(iconBox, LinearLayout.LayoutParams(dp(40), dp(40)))

        card.addView(TextView(this).apply {
            text = "还没有个性化规则"
            textSize = 15f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(colorOf(R.color.text_primary))
            gravity = Gravity.CENTER
            setPadding(0, dp(10), 0, dp(4))
        })

        card.addView(TextView(this).apply {
            text = "你可以手动添加，或在语音通话里直接告诉助手「以后回复尽量简短」"
            textSize = 12.5f
            setTextColor(colorOf(R.color.text_secondary))
            gravity = Gravity.CENTER
            setLineSpacing(0f, 1.35f)
            setPadding(dp(6), 0, dp(6), dp(12))
        })

        val chipFg = Color.parseColor(if (night) "#93C5FD" else "#1D4ED8")
        val chipBg = Color.parseColor(if (night) "#172554" else "#EFF6FF")
        val chipBorder = Color.parseColor(if (night) "#1E3A8A" else "#BFDBFE")

        for (template in VoicePersonalRulesLogic.EXAMPLE_RULE_TEMPLATES) {
            val chip = TextView(this).apply {
                text = "+ $template"
                textSize = 12.5f
                setTextColor(chipFg)
                gravity = Gravity.START or Gravity.CENTER_VERTICAL
                maxLines = 2
                ellipsize = TextUtils.TruncateAt.END
                minimumHeight = dp(44)
                isClickable = true
                isFocusable = true
                contentDescription = "使用示例规则：$template"
                val contentBg = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = dp(10).toFloat()
                    setColor(chipBg)
                    setStroke(dp(1), chipBorder)
                }
                val mask = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = dp(10).toFloat()
                    setColor(Color.WHITE)
                }
                val ripple = RippleDrawable(ColorStateList.valueOf(withAlpha(chipFg, 36)), contentBg, mask)
                background = InsetDrawable(ripple, 0, dp(3), 0, dp(3))
                // Always setPadding AFTER InsetDrawable background!
                setPadding(dp(12), dp(9), dp(12), dp(9))
                setOnClickListener {
                    if (!ensureEditableOrToast()) return@setOnClickListener
                    showAddOrEditRuleSheet(editingRule = null, prefillContent = template)
                }
            }
            card.addView(
                chip,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = dp(4)
                }
            )
        }

        val btnPrimary = MaterialButton(this).apply {
            text = "新增个性化规则"
            textSize = 14f
            minimumHeight = dp(48)
            backgroundTintList = ColorStateList.valueOf(
                if (isEditable()) colorOf(R.color.accent_blue) else colorOf(R.color.bg_send_disabled)
            )
            setTextColor(if (isEditable()) Color.WHITE else colorOf(R.color.text_muted))
            setOnClickListener { handleAddRuleClick() }
        }
        card.addView(
            btnPrimary,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = dp(10)
            }
        )
        return card
    }

    private fun buildPersonalRuleRow(rule: VoicePersonalRule): LinearLayout {
        val night = ThemeHelper.isNightMode(this)
        val editable = isEditable()
        val busy = inFlightRuleIds.contains(rule.id)

        val row = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = dp(64)
            setPadding(0, dp(2), dp(4), dp(2))
        }

        // Left main body (independent click area -> edit rule sheet)
        val bodyCol = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = dp(60)
            background = selectableRectDrawable()
            isClickable = true
            isFocusable = true
            setPadding(dp(14), dp(10), dp(8), dp(10))
            setOnClickListener {
                if (!ensureEditableOrToast()) return@setOnClickListener
                if (inFlightRuleIds.contains(rule.id)) return@setOnClickListener
                showAddOrEditRuleSheet(editingRule = rule, prefillContent = rule.content)
            }
        }

        val tvContent = TextView(this).apply {
            text = rule.content
            textSize = 14.5f
            setTextColor(colorOf(if (rule.enabled) R.color.text_primary else R.color.text_secondary))
            maxLines = 2
            ellipsize = TextUtils.TruncateAt.END
            setLineSpacing(0f, 1.35f)
        }
        bodyCol.addView(tvContent)

        val metaWrap = FlowWrapLayout(this, horizontalGapPx = dp(6), verticalGapPx = dp(4)).apply {
            setPadding(0, dp(5), 0, 0)
        }

        // Source badge (0 raw emoji, WCAG AA verified)
        val isVoiceConfirmed = rule.source.equals("voice_confirmed", ignoreCase = true)
        val (srcLabel, srcFg, srcBg) = if (isVoiceConfirmed) {
            Triple(
                "语音记住",
                Color.parseColor(if (night) "#A5B4FC" else "#4338CA"),
                Color.parseColor(if (night) "#1E1B4B" else "#EEF2FF")
            )
        } else {
            Triple(
                "手动添加",
                Color.parseColor(if (night) "#CBD5E1" else "#475569"),
                Color.parseColor(if (night) "#1E293B" else "#F1F5F9")
            )
        }
        metaWrap.addView(createMetaBadge(srcLabel, srcFg, srcBg))

        if (!rule.enabled) {
            val disFg = Color.parseColor(if (night) "#CBD5E1" else "#475569")
            val disBg = Color.parseColor(if (night) "#1E293B" else "#F1F5F9")
            metaWrap.addView(createMetaBadge("已停用", disFg, disBg))
        }

        if (rule.category.isNotBlank()) {
            val catFg = Color.parseColor(if (night) "#CBD5E1" else "#475569")
            val catBg = Color.parseColor(if (night) "#1E293B" else "#F1F5F9")
            metaWrap.addView(createMetaBadge(rule.category, catFg, catBg))
        }

        val tsLabel = VoicePersonalRulesLogic.formatRuleTimestamp(rule.updatedAt, rule.updatedAtMs)
        if (tsLabel.isNotBlank()) {
            metaWrap.addView(TextView(this).apply {
                text = "· $tsLabel"
                textSize = 11.5f
                setTextColor(colorOf(R.color.text_muted))
                maxLines = 1
                fontFeatureSettings = "tnum"
                setPadding(0, dp(2), 0, dp(2))
            })
        }

        bodyCol.addView(
            metaWrap,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        row.addView(bodyCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

        // Independent right-side switch
        var revertingSwitch = false
        val sw = MaterialSwitch(this).apply {
            isChecked = rule.enabled
            isEnabled = editable && !busy
            contentDescription = if (rule.enabled) "停用规则：${rule.content}" else "启用规则：${rule.content}"
            setOnCheckedChangeListener { buttonView, isChecked ->
                if (revertingSwitch) return@setOnCheckedChangeListener
                if (isChecked == rule.enabled) return@setOnCheckedChangeListener
                if (!isEditable()) {
                    revertingSwitch = true
                    buttonView.isChecked = rule.enabled
                    revertingSwitch = false
                    ensureEditableOrToast()
                    return@setOnCheckedChangeListener
                }
                performToggleRule(rule, isChecked, buttonView)
            }
        }
        row.addView(
            sw,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginStart = dp(4)
            }
        )

        // Independent 44dp delete button
        val btnDelete = ImageButton(this).apply {
            setImageResource(R.drawable.ic_delete)
            setColorFilter(colorOf(if (editable && !busy) R.color.icon_secondary else R.color.icon_send_disabled))
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            background = selectableBorderlessDrawable()
            contentDescription = "删除该条规则"
            setPadding(dp(12), dp(12), dp(12), dp(12))
            setOnClickListener {
                if (!ensureEditableOrToast()) return@setOnClickListener
                if (inFlightRuleIds.contains(rule.id)) return@setOnClickListener
                confirmDeleteRule(rule)
            }
        }
        row.addView(btnDelete, LinearLayout.LayoutParams(dp(44), dp(44)))

        return row
    }

    private fun createMetaBadge(label: String, fgColor: Int, bgColor: Int): TextView =
        TextView(this).apply {
            text = label
            textSize = 11f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(fgColor)
            background = roundedRect(bgColor, dp(6).toFloat())
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setPadding(dp(7), dp(2), dp(7), dp(2))
        }

    private fun renderBehaviorGate() {
        tvBehaviorValue.text = VoicePersonalRulesLogic.formatBehaviorGateLabel(currentResponse.behaviorOverrides)
    }

    private fun renderSystemRules() {
        clearConflictPulse()
        systemRulesCard.removeAllViews()
        systemRuleViews.clear()

        val sysRules = currentResponse.systemRules.ifEmpty {
            VoicePersonalRulesLogic.defaultFallbackSystemRules()
        }
        sysRules.forEachIndexed { idx, rule ->
            if (idx > 0) {
                systemRulesCard.addView(insetDivider())
            }
            val itemRow = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.TOP
                isClickable = false
                isFocusable = false
                setPadding(dp(14), dp(12), dp(14), dp(12))
            }
            val lockIcon = ImageView(this).apply {
                setImageResource(R.drawable.ic_fed_lock)
                setColorFilter(colorOf(R.color.icon_secondary))
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            }
            itemRow.addView(
                lockIcon,
                LinearLayout.LayoutParams(dp(15), dp(15)).apply {
                    topMargin = dp(2)
                    marginEnd = dp(10)
                }
            )
            val textCol = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
            }
            textCol.addView(TextView(this).apply {
                text = rule.title
                textSize = 14f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(colorOf(R.color.text_primary))
                maxLines = 2
                ellipsize = TextUtils.TruncateAt.END
            })
            if (rule.description.isNotBlank()) {
                textCol.addView(TextView(this).apply {
                    text = rule.description
                    textSize = 12.5f
                    setTextColor(colorOf(R.color.text_secondary))
                    setLineSpacing(0f, 1.35f)
                    setPadding(0, dp(3), 0, 0)
                })
            }
            itemRow.addView(textCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            systemRuleViews[rule.id] = itemRow
            systemRulesCard.addView(itemRow)
        }
    }

    // =========================================================================
    // User actions: add / edit / toggle / delete / behavior override
    // =========================================================================

    private fun ensureEditableOrToast(): Boolean {
        return when (pageState) {
            PageState.ONLINE -> true
            PageState.LOADING -> {
                Toast.makeText(this, "正在同步规则，请稍候", Toast.LENGTH_SHORT).show()
                false
            }
            PageState.LEGACY_UNSUPPORTED -> {
                Toast.makeText(
                    this,
                    legacy404Message.ifBlank { "当前电脑端版本暂不支持个性化规则，请升级电脑端" },
                    Toast.LENGTH_LONG
                ).show()
                false
            }
            PageState.OFFLINE_CACHED, PageState.OFFLINE_EMPTY -> {
                Toast.makeText(this, "当前离线只读，连通电脑后可编辑", Toast.LENGTH_SHORT).show()
                false
            }
        }
    }

    private fun handleAddRuleClick() {
        if (!ensureEditableOrToast()) return
        val maxRules = currentResponse.maxRules.coerceAtLeast(1)
        if (currentResponse.personalRules.size >= maxRules) {
            Toast.makeText(this, "已达规则上限（${maxRules} 条），请先删除不常用规则", Toast.LENGTH_SHORT).show()
            return
        }
        showAddOrEditRuleSheet(editingRule = null, prefillContent = "")
    }

    private fun handleBehaviorGateClick() {
        if (!ensureEditableOrToast()) return
        if (savingBehavior) return
        val cur = currentResponse.behaviorOverrides
        val curSec = cur.proactivePushIdleSec
        val curEnabled = cur.proactivePushEnabled

        fun mark(selected: Boolean, base: String): String = if (selected) "$base · 当前" else base

        showTrackedSheet {
            ThemeHelper.showActionSheet(
                context = this,
                title = "主会话主动播报空闲门禁",
                subtitle = "对话双方连续空闲多久后，才主动播报主会话新回复",
                options = listOf(
                    ThemeHelper.SheetAction(
                        title = mark(curEnabled && curSec == 0, "立即 (0 秒)"),
                        subtitle = "未在说话时立即播报主会话新回复",
                        onClick = { performUpdateBehavior(idleSec = 0, enabled = true) }
                    ),
                    ThemeHelper.SheetAction(
                        title = mark(curEnabled && curSec == 15, "15 秒"),
                        subtitle = "对话连续空闲 15 秒后主动播报",
                        onClick = { performUpdateBehavior(idleSec = 15, enabled = true) }
                    ),
                    ThemeHelper.SheetAction(
                        title = mark(curEnabled && curSec == 30, "30 秒（默认）"),
                        subtitle = "兼顾对话流畅与主会话进展同步",
                        onClick = { performUpdateBehavior(idleSec = 30, enabled = true) }
                    ),
                    ThemeHelper.SheetAction(
                        title = mark(curEnabled && curSec == 60, "60 秒"),
                        subtitle = "减少打断，连续空闲 1 分钟后再播报",
                        onClick = { performUpdateBehavior(idleSec = 60, enabled = true) }
                    ),
                    ThemeHelper.SheetAction(
                        title = mark(!curEnabled, "关闭主动播报"),
                        subtitle = "仅在你主动询问时汇报主会话进展，重开不重播历史",
                        onClick = { performUpdateBehavior(idleSec = null, enabled = false) }
                    )
                )
            )
        }
    }

    private fun performUpdateBehavior(idleSec: Int?, enabled: Boolean) {
        if (savingBehavior) return
        val reqTag = AgyChatApp.instance.currentHostTag()
        savingBehavior = true
        scope.launch {
            val res = withContext(Dispatchers.IO) {
                try {
                    AgyChatApp.instance.api.updateVoiceRuleBehavior(
                        proactivePushIdleSec = idleSec,
                        proactivePushEnabled = enabled,
                        hostTag = reqTag
                    )
                } catch (e: HostSwitchingException) {
                    VoiceRuleApiResult.Error(0, "host_switching", e.message ?: "主机已切换")
                }
            }
            if (!isActivityAlive() || AgyChatApp.instance.currentHostTag() != reqTag) return@launch
            savingBehavior = false
            when (res) {
                is VoiceRuleApiResult.Success -> {
                    currentResponse = currentResponse.copy(behaviorOverrides = res.data)
                    VoicePersonalRulesCache.save(this@VoicePersonalRulesActivity, reqTag.hostId, currentResponse)
                    VoiceSessionService.syncBehaviorOverridesIfActive(
                        context = this@VoicePersonalRulesActivity,
                        hostId = reqTag.hostId,
                        overrides = res.data
                    )
                    renderBehaviorGate()
                    Toast.makeText(
                        this@VoicePersonalRulesActivity,
                        "已更新为：${VoicePersonalRulesLogic.formatBehaviorGateLabel(res.data)}",
                        Toast.LENGTH_SHORT
                    ).show()
                }
                is VoiceRuleApiResult.NotSupported404 -> {
                    pageState = PageState.LEGACY_UNSUPPORTED
                    legacy404Message = res.message
                    renderAll()
                    Toast.makeText(this@VoicePersonalRulesActivity, res.message, Toast.LENGTH_LONG).show()
                }
                is VoiceRuleApiResult.ConflictSystemRule -> {
                    Toast.makeText(this@VoicePersonalRulesActivity, res.error, Toast.LENGTH_LONG).show()
                    highlightConflictingSystemRule(res.conflictingSystemRuleId)
                }
                is VoiceRuleApiResult.Error -> {
                    Toast.makeText(this@VoicePersonalRulesActivity, "更新失败：${res.message}", Toast.LENGTH_LONG).show()
                }
            }
        }
    }

    private fun performToggleRule(
        rule: VoicePersonalRule,
        targetEnabled: Boolean,
        switchView: android.widget.CompoundButton
    ) {
        if (inFlightRuleIds.contains(rule.id)) {
            switchView.isChecked = rule.enabled
            return
        }
        val reqTag = AgyChatApp.instance.currentHostTag()
        inFlightRuleIds.add(rule.id)
        switchView.isEnabled = false

        scope.launch {
            val res = withContext(Dispatchers.IO) {
                try {
                    AgyChatApp.instance.api.updateVoiceRule(
                        id = rule.id,
                        enabled = targetEnabled,
                        hostTag = reqTag
                    )
                } catch (e: HostSwitchingException) {
                    VoiceRuleApiResult.Error(0, "host_switching", e.message ?: "主机已切换")
                }
            }
            if (!isActivityAlive() || AgyChatApp.instance.currentHostTag() != reqTag) return@launch
            inFlightRuleIds.remove(rule.id)
            when (res) {
                is VoiceRuleApiResult.Success -> {
                    val updatedList = currentResponse.personalRules.map {
                        if (it.id == rule.id) res.data else it
                    }
                    currentResponse = currentResponse.copy(personalRules = updatedList)
                    VoicePersonalRulesCache.save(this@VoicePersonalRulesActivity, reqTag.hostId, currentResponse)
                    renderPersonalRulesList()
                }
                is VoiceRuleApiResult.NotSupported404 -> {
                    pageState = PageState.LEGACY_UNSUPPORTED
                    legacy404Message = res.message
                    renderAll()
                    Toast.makeText(this@VoicePersonalRulesActivity, res.message, Toast.LENGTH_LONG).show()
                }
                is VoiceRuleApiResult.ConflictSystemRule -> {
                    renderPersonalRulesList()
                    Toast.makeText(this@VoicePersonalRulesActivity, res.error, Toast.LENGTH_LONG).show()
                    highlightConflictingSystemRule(res.conflictingSystemRuleId)
                }
                is VoiceRuleApiResult.Error -> {
                    renderPersonalRulesList()
                    Toast.makeText(this@VoicePersonalRulesActivity, "切换失败：${res.message}", Toast.LENGTH_SHORT).show()
                }
            }
        }
    }

    private fun confirmDeleteRule(rule: VoicePersonalRule) {
        val excerpt = if (rule.content.length > 60) rule.content.take(60) + "…" else rule.content
        showTrackedSheet {
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "确认删除这条个性化规则？",
                message = "「$excerpt」\n\n删除后语音助手将不再应用该条规则。",
                positiveText = "删除",
                negativeText = "取消",
                isDangerous = true,
                onPositive = { performDeleteRule(rule) }
            )
        }
    }

    private fun performDeleteRule(rule: VoicePersonalRule) {
        if (inFlightRuleIds.contains(rule.id)) return
        val reqTag = AgyChatApp.instance.currentHostTag()
        inFlightRuleIds.add(rule.id)
        renderPersonalRulesList()

        scope.launch {
            val res = withContext(Dispatchers.IO) {
                try {
                    AgyChatApp.instance.api.deleteVoiceRule(rule.id, hostTag = reqTag)
                } catch (e: HostSwitchingException) {
                    VoiceRuleApiResult.Error(0, "host_switching", e.message ?: "主机已切换")
                }
            }
            if (!isActivityAlive() || AgyChatApp.instance.currentHostTag() != reqTag) return@launch
            inFlightRuleIds.remove(rule.id)
            when (res) {
                is VoiceRuleApiResult.Success -> {
                    val remaining = currentResponse.personalRules.filterNot { it.id == rule.id }
                    currentResponse = currentResponse.copy(personalRules = remaining)
                    VoicePersonalRulesCache.save(this@VoicePersonalRulesActivity, reqTag.hostId, currentResponse)
                    renderPersonalHeader()
                    renderPersonalRulesList()
                    Toast.makeText(this@VoicePersonalRulesActivity, "已删除规则", Toast.LENGTH_SHORT).show()
                }
                is VoiceRuleApiResult.NotSupported404 -> {
                    pageState = PageState.LEGACY_UNSUPPORTED
                    legacy404Message = res.message
                    renderAll()
                    Toast.makeText(this@VoicePersonalRulesActivity, res.message, Toast.LENGTH_LONG).show()
                }
                is VoiceRuleApiResult.ConflictSystemRule -> {
                    renderPersonalRulesList()
                    Toast.makeText(this@VoicePersonalRulesActivity, res.error, Toast.LENGTH_LONG).show()
                }
                is VoiceRuleApiResult.Error -> {
                    renderPersonalRulesList()
                    Toast.makeText(this@VoicePersonalRulesActivity, "删除失败：${res.message}", Toast.LENGTH_SHORT).show()
                }
            }
        }
    }

    private fun showAddOrEditRuleSheet(
        editingRule: VoicePersonalRule?,
        prefillContent: String
    ) {
        val maxChars = currentResponse.maxRuleChars.coerceAtLeast(1)
        val reqTag = AgyChatApp.instance.currentHostTag()
        showTrackedSheet {
            val (sheet, root) = ThemeHelper.createStyledSheet(this)
            sheet.behavior.isDraggable = false

            fun hideIme() {
                val imm = getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager
                val token = sheet.currentFocus?.windowToken ?: root.windowToken
                imm?.hideSoftInputFromWindow(token, 0)
            }

            root.addView(
                ThemeHelper.createSheetHeader(
                    context = this,
                    title = if (editingRule == null) "新增个性化规则" else "编辑个性化规则",
                    onClose = {
                        hideIme()
                        sheet.dismiss()
                    }
                )
            )

            val form = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                setPadding(0, 0, 0, dp(6))
            }

            val etContent = EditText(this).apply {
                hint = "例如：回复尽量控制在三句话以内，先说结论"
                setText(prefillContent)
                setSelection(text.length)
                minLines = 3
                maxLines = 5
                gravity = Gravity.TOP or Gravity.START
                inputType = InputType.TYPE_CLASS_TEXT or
                    InputType.TYPE_TEXT_FLAG_MULTI_LINE or
                    InputType.TYPE_TEXT_FLAG_CAP_SENTENCES
                textSize = 14f
                setTextColor(colorOf(R.color.text_primary))
                setHintTextColor(colorOf(R.color.text_muted))
                setBackgroundResource(R.drawable.bg_input_field)
                setPadding(dp(12), dp(10), dp(12), dp(10))
            }
            form.addView(
                etContent,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )

            val helperRow = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.TOP
                setPadding(dp(2), dp(8), dp(2), 0)
            }
            val tvHelper = TextView(this).apply {
                text = "仅对语音助手回复与交互风格生效"
                textSize = 12f
                setTextColor(colorOf(R.color.text_muted))
                setLineSpacing(0f, 1.3f)
            }
            val tvCounter = TextView(this).apply {
                textSize = 12f
                fontFeatureSettings = "tnum"
                setTextColor(colorOf(R.color.text_muted))
                maxLines = 1
            }
            helperRow.addView(
                tvHelper,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = dp(8)
                }
            )
            helperRow.addView(tvCounter)
            form.addView(helperRow)

            // Inline jump link shown on 422 system rule conflict so user can inspect the exact baseline.
            var lastConflictRuleId = ""
            val tvJumpBaseline = TextView(this).apply {
                text = "查看冲突的系统安全底线 ›"
                textSize = 12.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(colorOf(R.color.fed_amber_text))
                minimumHeight = dp(44)
                gravity = Gravity.CENTER_VERTICAL
                visibility = View.GONE
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    val targetId = lastConflictRuleId
                    hideIme()
                    sheet.dismiss()
                    highlightConflictingSystemRule(targetId)
                }
            }
            form.addView(tvJumpBaseline)

            val maxH = (resources.displayMetrics.heightPixels * 0.48f).toInt()
            val formScroll = MaxHeightScrollView(this, maxH).apply {
                isVerticalScrollBarEnabled = true
                addView(form)
            }
            root.addView(
                formScroll,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
            ThemeHelper.applyBottomSheetInsets(
                root = root,
                baseBottomPaddingPx = root.paddingBottom,
                scrollView = formScroll,
                imeScrollReserveDp = 240f
            )

            var submitting = false
            val btnRow = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                setPadding(0, dp(10), 0, 0)
            }
            val btnCancel = MaterialButton(
                this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
            ).apply {
                text = "取消"
                textSize = 13.5f
                minimumHeight = dp(48)
                setTextColor(colorOf(R.color.text_secondary))
                setOnClickListener {
                    hideIme()
                    sheet.dismiss()
                }
            }
            val btnSave = MaterialButton(this).apply {
                text = "保存规则"
                textSize = 14f
                minimumHeight = dp(48)
                backgroundTintList = ColorStateList.valueOf(colorOf(R.color.accent_blue))
                setTextColor(Color.WHITE)
            }

            fun updateValidationUi(resetError: Boolean) {
                val raw = etContent.text?.toString().orEmpty()
                val trimmed = raw.trim()
                val count = VoicePersonalRulesLogic.countCodePoints(trimmed)
                tvCounter.text = "$count / $maxChars"
                val overLimit = count > maxChars
                tvCounter.setTextColor(colorOf(if (overLimit) R.color.danger_text else R.color.text_muted))
                if (resetError) {
                    tvJumpBaseline.visibility = View.GONE
                    lastConflictRuleId = ""
                    if (overLimit) {
                        tvHelper.text = "规则内容最多 $maxChars 字，请精简后再保存"
                        tvHelper.setTextColor(colorOf(R.color.danger_text))
                    } else {
                        tvHelper.text = "仅对语音助手回复与交互风格生效"
                        tvHelper.setTextColor(colorOf(R.color.text_muted))
                    }
                }
                val valid = !submitting && trimmed.isNotEmpty() && !overLimit
                btnSave.isEnabled = valid
                btnSave.backgroundTintList = ColorStateList.valueOf(
                    colorOf(if (valid) R.color.accent_blue else R.color.bg_send_disabled)
                )
                btnSave.setTextColor(if (valid) Color.WHITE else colorOf(R.color.text_muted))
            }

            etContent.addTextChangedListener(object : TextWatcher {
                override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
                override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
                override fun afterTextChanged(s: Editable?) {
                    updateValidationUi(resetError = true)
                }
            })

            btnSave.setOnClickListener {
                if (submitting) return@setOnClickListener
                val trimmed = etContent.text?.toString().orEmpty().trim()
                val count = VoicePersonalRulesLogic.countCodePoints(trimmed)
                if (trimmed.isEmpty() || count > maxChars) {
                    updateValidationUi(resetError = true)
                    return@setOnClickListener
                }
                submitting = true
                btnSave.text = "保存中…"
                btnSave.isEnabled = false
                btnCancel.isEnabled = false
                etContent.isEnabled = false

                scope.launch {
                    val res = withContext(Dispatchers.IO) {
                        try {
                            if (editingRule == null) {
                                AgyChatApp.instance.api.createVoiceRule(
                                    content = trimmed,
                                    enabled = true,
                                    hostTag = reqTag
                                )
                            } else {
                                AgyChatApp.instance.api.updateVoiceRule(
                                    id = editingRule.id,
                                    content = trimmed,
                                    hostTag = reqTag
                                )
                            }
                        } catch (e: HostSwitchingException) {
                            VoiceRuleApiResult.Error(0, "host_switching", e.message ?: "主机已切换")
                        }
                    }
                    if (!isActivityAlive() || AgyChatApp.instance.currentHostTag() != reqTag) {
                        return@launch
                    }
                    submitting = false
                    btnSave.text = "保存规则"
                    btnCancel.isEnabled = true
                    etContent.isEnabled = true

                    when (res) {
                        is VoiceRuleApiResult.Success -> {
                            val saved = res.data
                            val nextList = if (editingRule == null) {
                                listOf(saved) + currentResponse.personalRules.filterNot { it.id == saved.id }
                            } else {
                                currentResponse.personalRules.map { if (it.id == saved.id) saved else it }
                            }
                            currentResponse = currentResponse.copy(personalRules = nextList)
                            VoicePersonalRulesCache.save(this@VoicePersonalRulesActivity, reqTag.hostId, currentResponse)
                            renderPersonalHeader()
                            renderPersonalRulesList()
                            hideIme()
                            sheet.dismiss()
                            Toast.makeText(
                                this@VoicePersonalRulesActivity,
                                if (editingRule == null) "已保存个性化规则" else "已更新个性化规则",
                                Toast.LENGTH_SHORT
                            ).show()
                        }
                        is VoiceRuleApiResult.ConflictSystemRule -> {
                            // Keep user input intact, surface readable error inline, and scroll + pulse
                            // the conflicting system safety baseline card underneath.
                            lastConflictRuleId = res.conflictingSystemRuleId
                            tvHelper.text = res.error
                            tvHelper.setTextColor(colorOf(R.color.fed_amber_text))
                            tvJumpBaseline.visibility = View.VISIBLE
                            updateValidationUi(resetError = false)
                            highlightConflictingSystemRule(res.conflictingSystemRuleId)
                        }
                        is VoiceRuleApiResult.NotSupported404 -> {
                            pageState = PageState.LEGACY_UNSUPPORTED
                            legacy404Message = res.message
                            renderAll()
                            hideIme()
                            sheet.dismiss()
                            Toast.makeText(this@VoicePersonalRulesActivity, res.message, Toast.LENGTH_LONG).show()
                        }
                        is VoiceRuleApiResult.Error -> {
                            tvHelper.text = res.message
                            tvHelper.setTextColor(colorOf(R.color.danger_text))
                            tvJumpBaseline.visibility = View.GONE
                            updateValidationUi(resetError = false)
                        }
                    }
                }
            }

            updateValidationUi(resetError = true)

            btnRow.addView(
                btnCancel,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = dp(8)
                }
            )
            btnRow.addView(
                btnSave,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.35f)
            )
            root.addView(btnRow)

            sheet.setOnDismissListener {
                hideIme()
                if (activeSheet === sheet) activeSheet = null
            }
            sheet.setContentView(root)
            ThemeHelper.safeShowSheet(this, sheet)
            etContent.post {
                if (isActivityAlive() && sheet.isShowing) {
                    etContent.requestFocus()
                    val imm = getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager
                    imm?.showSoftInput(etContent, InputMethodManager.SHOW_IMPLICIT)
                }
            }
            sheet
        }
    }

    // =========================================================================
    // 422 Conflict scroll + amber border highlight pulse
    // =========================================================================

    private fun clearConflictPulse() {
        conflictResetJob?.cancel()
        conflictResetJob = null
        conflictPulseAnimator?.cancel()
        conflictPulseAnimator = null
        conflictHighlightedView?.let { v ->
            val pL = v.paddingLeft
            val pT = v.paddingTop
            val pR = v.paddingRight
            val pB = v.paddingBottom
            v.background = conflictHighlightedOrigBg
            v.setPadding(pL, pT, pR, pB)
        }
        conflictHighlightedView = null
        conflictHighlightedOrigBg = null
    }

    private fun highlightConflictingSystemRule(systemRuleId: String) {
        if (!isActivityAlive() || !::mainScrollView.isInitialized) return
        val targetView: View = systemRuleViews[systemRuleId.trim()] ?: systemRulesCard
        val scrollChild = mainScrollView.getChildAt(0) ?: return
        var offsetTop = 0
        var cur: View? = targetView
        while (cur != null && cur !== scrollChild) {
            offsetTop += cur.top
            cur = cur.parent as? View
        }
        mainScrollView.smoothScrollTo(0, (offsetTop - dp(16)).coerceAtLeast(0))

        clearConflictPulse()
        val night = ThemeHelper.isNightMode(this)
        val amberStrokeBase = Color.parseColor(if (night) "#FBBF24" else "#D97706")
        val amberFillBase = Color.parseColor("#F59E0B")
        val pL = targetView.paddingLeft
        val pT = targetView.paddingTop
        val pR = targetView.paddingRight
        val pB = targetView.paddingBottom

        conflictHighlightedView = targetView
        conflictHighlightedOrigBg = targetView.background

        val pulseDrawable = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(12).toFloat()
        }
        targetView.background = pulseDrawable
        targetView.setPadding(pL, pT, pR, pB)

        val animatorsEnabled = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            ValueAnimator.areAnimatorsEnabled()
        } else {
            true
        }
        if (!animatorsEnabled) {
            pulseDrawable.setColor(withAlpha(amberFillBase, if (night) 44 else 32))
            pulseDrawable.setStroke(dp(2), amberStrokeBase)
            targetView.invalidate()
            conflictResetJob = scope.launch {
                delay(1800L)
                if (isActivityAlive()) {
                    conflictResetJob = null
                    clearConflictPulse()
                }
            }
            return
        }

        val animator = ValueAnimator.ofFloat(0f, 1f, 0.25f, 1f, 0f).apply {
            duration = 2200L
            addUpdateListener { anim ->
                val intensity = (anim.animatedValue as Float).coerceIn(0f, 1f)
                val fillAlpha = (intensity * (if (night) 52 else 36)).toInt()
                val strokeAlpha = (intensity * 255).toInt()
                pulseDrawable.setColor(withAlpha(amberFillBase, fillAlpha))
                pulseDrawable.setStroke(dp(2), withAlpha(amberStrokeBase, strokeAlpha))
                targetView.invalidate()
            }
            addListener(object : android.animation.AnimatorListenerAdapter() {
                override fun onAnimationEnd(animation: android.animation.Animator) {
                    if (conflictPulseAnimator === animation) {
                        conflictPulseAnimator = null
                        clearConflictPulse()
                    }
                }
            })
        }
        conflictPulseAnimator = animator
        animator.start()
    }

    // =========================================================================
    // View & drawing helpers
    // =========================================================================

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

    private fun colorOf(resId: Int): Int = ContextCompat.getColor(this, resId)

    private fun withAlpha(color: Int, alpha: Int): Int =
        Color.argb(alpha.coerceIn(0, 255), Color.red(color), Color.green(color), Color.blue(color))

    private fun roundedRect(fillColor: Int, radiusPx: Float): GradientDrawable =
        GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusPx
            setColor(fillColor)
        }

    private fun selectableRectDrawable(): Drawable? {
        val tv = TypedValue()
        return if (theme.resolveAttribute(android.R.attr.selectableItemBackground, tv, true) && tv.resourceId != 0) {
            ContextCompat.getDrawable(this, tv.resourceId)
        } else null
    }

    private fun selectableBorderlessDrawable(): Drawable? {
        val tv = TypedValue()
        return if (theme.resolveAttribute(android.R.attr.selectableItemBackgroundBorderless, tv, true) && tv.resourceId != 0) {
            ContextCompat.getDrawable(this, tv.resourceId)
        } else null
    }

    private fun dp(v: Int): Int = (v * resources.displayMetrics.density).toInt()

    /**
     * Lightweight horizontal flow-wrap layout so source badges, status tags, and timestamps wrap
     * naturally at 360dp @ 1.3x font scale without clipping or crowding right-side controls.
     */
    private class FlowWrapLayout(
        context: Context,
        private val horizontalGapPx: Int,
        private val verticalGapPx: Int
    ) : ViewGroup(context) {

        override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
            val widthMode = MeasureSpec.getMode(widthMeasureSpec)
            val maxWidth = if (widthMode == MeasureSpec.UNSPECIFIED) {
                Int.MAX_VALUE
            } else {
                (MeasureSpec.getSize(widthMeasureSpec) - paddingLeft - paddingRight).coerceAtLeast(0)
            }
            val childWidthSpec = if (maxWidth == Int.MAX_VALUE) {
                MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
            } else {
                MeasureSpec.makeMeasureSpec(maxWidth, MeasureSpec.AT_MOST)
            }
            val childHeightSpec = MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)

            var lineWidth = 0
            var lineHeight = 0
            var totalHeight = paddingTop + paddingBottom
            var maxLineWidth = 0

            for (i in 0 until childCount) {
                val child = getChildAt(i)
                if (child.visibility == View.GONE) continue
                child.measure(childWidthSpec, childHeightSpec)
                val cw = child.measuredWidth
                val ch = child.measuredHeight

                if (lineWidth > 0 && lineWidth + horizontalGapPx + cw > maxWidth) {
                    maxLineWidth = maxOf(maxLineWidth, lineWidth)
                    totalHeight += lineHeight + verticalGapPx
                    lineWidth = cw
                    lineHeight = ch
                } else {
                    if (lineWidth > 0) lineWidth += horizontalGapPx
                    lineWidth += cw
                    lineHeight = maxOf(lineHeight, ch)
                }
            }
            if (lineWidth > 0 || lineHeight > 0) {
                maxLineWidth = maxOf(maxLineWidth, lineWidth)
                totalHeight += lineHeight
            }
            val finalWidth = resolveSize(maxLineWidth + paddingLeft + paddingRight, widthMeasureSpec)
            val finalHeight = resolveSize(totalHeight, heightMeasureSpec)
            setMeasuredDimension(finalWidth, finalHeight)
        }

        override fun onLayout(changed: Boolean, l: Int, t: Int, r: Int, b: Int) {
            val availWidth = (r - l - paddingLeft - paddingRight).coerceAtLeast(0)
            var x = paddingLeft
            var y = paddingTop
            var lineHeight = 0

            for (i in 0 until childCount) {
                val child = getChildAt(i)
                if (child.visibility == View.GONE) continue
                val cw = child.measuredWidth
                val ch = child.measuredHeight
                if (x > paddingLeft && (x - paddingLeft) + cw > availWidth) {
                    x = paddingLeft
                    y += lineHeight + verticalGapPx
                    lineHeight = 0
                }
                child.layout(x, y, x + cw, y + ch)
                x += cw + horizontalGapPx
                lineHeight = maxOf(lineHeight, ch)
            }
        }
    }
}
