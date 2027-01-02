package io.qzz.ifly.agychat

import android.annotation.SuppressLint
import android.app.Activity
import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.ColorFilter
import android.graphics.Paint
import android.graphics.Path
import android.graphics.PixelFormat
import android.graphics.Typeface
import android.graphics.drawable.Drawable
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable
import android.text.Editable
import android.text.InputFilter
import android.text.InputType
import android.text.TextUtils
import android.text.TextWatcher
import android.view.Gravity
import android.view.MotionEvent
import android.view.View
import android.view.ViewGroup
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.widget.TooltipCompat
import androidx.core.content.ContextCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import com.google.android.material.materialswitch.MaterialSwitch
import io.qzz.ifly.agychat.cache.HostMetadataRamCache
import io.qzz.ifly.agychat.data.ChatSessionStore
import io.qzz.ifly.agychat.data.HostStore
import io.qzz.ifly.agychat.data.SessionRoleDetail
import io.qzz.ifly.agychat.data.SessionRolePreset
import io.qzz.ifly.agychat.data.SessionRolePresetsPayload
import io.qzz.ifly.agychat.data.SessionRoleSummary
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.Locale
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Pure-JVM RAM metadata cache helper for `/api/agy/roles/presets` (5 min TTL) and
 * `/api/agy/role` (2 min TTL) under [HostMetadataRamCache.NS_CONFIG].
 * Write operations (save/clear) immediately invalidate the entire `agy_role|` prefix on the host.
 */
internal object SessionRoleCacheLogic {
    const val ROLE_CACHE_KEY_PREFIX = "agy_role|"
    const val PRESETS_CACHE_KEY = "${ROLE_CACHE_KEY_PREFIX}presets"

    data class RoleDetailCacheBox(val detail: SessionRoleDetail?)

    fun roleDetailKey(conversationId: String, wtPid: Long): String {
        return "${ROLE_CACHE_KEY_PREFIX}detail|${conversationId.trim()}|$wtPid"
    }

    fun lookupPresets(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag
    ): SessionRolePresetsPayload? {
        return ramCache.getFreshOrNull(
            hostTag = hostTag,
            key = PRESETS_CACHE_KEY,
            namespace = HostMetadataRamCache.NS_CONFIG
        )
    }

    fun storePresets(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag,
        payload: SessionRolePresetsPayload
    ): Boolean {
        val estBytes = (1024L + payload.presets.size * 512L).coerceAtLeast(1024L)
        return ramCache.put(
            hostTag = hostTag,
            key = PRESETS_CACHE_KEY,
            value = payload,
            ttlMs = HostMetadataRamCache.TTL_CONFIG_DEFAULT_MS,
            namespace = HostMetadataRamCache.NS_CONFIG,
            estimatedBytes = estBytes
        )
    }

    fun lookupRoleDetail(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag,
        conversationId: String,
        wtPid: Long
    ): RoleDetailCacheBox? {
        return ramCache.getFreshOrNull(
            hostTag = hostTag,
            key = roleDetailKey(conversationId, wtPid),
            namespace = HostMetadataRamCache.NS_CONFIG
        )
    }

    fun storeRoleDetail(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag,
        conversationId: String,
        wtPid: Long,
        detail: SessionRoleDetail?
    ): Boolean {
        val estBytes = (512L + (detail?.prompt?.length ?: 0) * 2L + (detail?.extraConstraints?.length ?: 0) * 2L)
            .coerceAtLeast(512L)
        return ramCache.put(
            hostTag = hostTag,
            key = roleDetailKey(conversationId, wtPid),
            value = RoleDetailCacheBox(detail),
            ttlMs = HostMetadataRamCache.TTL_CONFIG_SHORT_MS,
            namespace = HostMetadataRamCache.NS_CONFIG,
            estimatedBytes = estBytes
        )
    }

    fun isDetailConsistentWithSummary(
        detail: SessionRoleDetail?,
        summary: SessionRoleSummary?
    ): Boolean {
        if (summary == null) return detail == null
        if (detail == null) return false
        return detail.roleId.equals(summary.roleId, ignoreCase = true) &&
            detail.badge == summary.badge &&
            detail.color.equals(summary.color, ignoreCase = true) &&
            detail.enforcement.equals(summary.enforcement, ignoreCase = true) &&
            (detail.extraConstraints.isNotBlank() == summary.hasExtraConstraints)
    }

    fun invalidateRoleMetadata(ramCache: HostMetadataRamCache, hostId: String): Int {
        return ramCache.invalidatePrefix(hostId, ROLE_CACHE_KEY_PREFIX, HostMetadataRamCache.NS_CONFIG)
    }
}

/**
 * Reusable BottomSheet for configuring or clearing a Session Role from Home cards or ChatActivity.
 * Renders offline fallback presets immediately, asynchronously syncs authoritative presets and the
 * current session's full role details (including prompt & extra_constraints), and enforces strict
 * hostEpoch isolation + lifecycle cleanup to prevent WindowLeaked.
 */
object SessionRoleSheetHelper {

    private const val MAX_BADGE_LEN = 12
    private const val MAX_EXTRA_CONSTRAINTS_LEN = 800
    private const val MAX_CUSTOM_PROMPT_LEN = 1200

    private val DEFAULT_COLORS = UiFormatHelper.ROLE_COLOR_KEYS

    private val DEFAULT_CLI_SUPPORT = mapOf(
        "agy" to "hook",
        "claude" to "hook",
        "codex" to "send_compat",
        "pi" to "send_compat",
        "astudio" to "send_compat"
    )

    private val OFFLINE_FALLBACK_PRESETS = listOf(
        SessionRolePreset(
            roleId = "coordinator",
            name = "话事人（调度者）",
            badge = "话事人",
            color = "amber",
            prompt = "你是本会话的【话事人（调度者）】，只做需求拆解、技术拍板、委派子 Agent 或跨会话 peer 执行、跟进状态与最终质量把关；禁止主会话亲自修改业务代码、直接跑构建/测试或逐行代码细审；收到用户或其他 Agent 的开发、调研或评审任务一律合理派发并在交付前汇总把关。",
            supportsGuardWrite = true,
            defaultEnforcement = "prompt_only"
        ),
        SessionRolePreset(
            roleId = "architect",
            name = "架构师",
            badge = "架构师",
            color = "indigo",
            prompt = "你是本会话的【架构师】，负责系统边界设计、技术方案选型、接口契约与数据结构定稿以及风险评估。优先输出清晰的架构方案、权衡依据与可执行契约，不在主会话直接编写大段业务实现代码；需要编码落地时交由研发执行。",
            supportsGuardWrite = true,
            defaultEnforcement = "prompt_only"
        ),
        SessionRolePreset(
            roleId = "reviewer",
            name = "独立评审官",
            badge = "评审官",
            color = "emerald",
            prompt = "你是本会话的【独立评审官】，负责对代码改动、架构方案与测试验证进行独立客观审查，重点排查逻辑缺陷、并发与状态安全、边界条件、资源生命周期与回归风险。只输出基于源码与证据的分级评审意见及复审结论，不直接代改业务代码。",
            supportsGuardWrite = true,
            defaultEnforcement = "prompt_only"
        ),
        SessionRolePreset(
            roleId = "engineer",
            name = "研发工程师",
            badge = "研发",
            color = "sky",
            prompt = "你是本会话的【研发工程师】，负责按既定契约与最小改动原则完成编码实现、单元测试与构建验证。修改前先读相关实现与既有约定，严格把控边界条件与错误处理，验证通过后再汇报交付结果。",
            supportsGuardWrite = false,
            defaultEnforcement = "prompt_only"
        ),
        SessionRolePreset(
            roleId = "custom",
            name = "自定义角色",
            badge = "自定义",
            color = "slate",
            prompt = "",
            supportsGuardWrite = true,
            defaultEnforcement = "prompt_only"
        )
    )

    private data class SwatchBinding(
        val key: String,
        val view: View,
        val drawable: ColorSwatchDrawable
    )

    private fun normalizeAvailableColors(rawColors: List<String>): List<String> {
        return rawColors
            .map { it.trim().lowercase(Locale.US) }
            .filter { UiFormatHelper.isKnownRoleColor(it) }
            .distinct()
            .ifEmpty { DEFAULT_COLORS }
    }

    fun clearHostCache(hostId: String) {
        if (hostId.isBlank()) return
        runCatching {
            SessionRoleCacheLogic.invalidateRoleMetadata(AgyChatApp.instance.hostMetadataRamCache, hostId)
        }
    }

    fun clearAllCache() {
        runCatching {
            val app = AgyChatApp.instance
            val hostIds = LinkedHashSet<String>()
            app.getActiveHostId().takeIf { it.isNotBlank() }?.let { hostIds.add(it) }
            HostStore.listHosts().forEach { hostIds.add(it.id) }
            for (hid in hostIds) {
                SessionRoleCacheLogic.invalidateRoleMetadata(app.hostMetadataRamCache, hid)
            }
        }
    }

    fun getQuickPresets(hostId: String): List<SessionRolePreset> {
        val fromCache = runCatching {
            val app = AgyChatApp.instance
            if (app.getActiveHostId() == hostId) {
                SessionRoleCacheLogic.lookupPresets(app.hostMetadataRamCache, app.currentHostTag())?.presets
            } else {
                null
            }
        }.getOrNull().orEmpty()
        val source = if (fromCache.isNotEmpty()) fromCache else OFFLINE_FALLBACK_PRESETS
        return source.filter { !it.roleId.equals("custom", ignoreCase = true) }
    }

    fun normalizeCliKey(cliProvider: String, conversationId: String = ""): String {
        val raw = cliProvider.trim().lowercase(Locale.ROOT)
        val candidate = when {
            raw.isNotEmpty() -> raw
            conversationId.contains(':') -> conversationId.substringBefore(':').trim().lowercase(Locale.ROOT)
            else -> ""
        }
        return when (candidate) {
            "agy", "agy-desktop", "antigravity" -> "agy"
            "claude" -> "claude"
            "codex" -> "codex"
            "pi" -> "pi"
            "astudio" -> "astudio"
            else -> candidate
        }
    }

    @SuppressLint("ClickableViewAccessibility")
    fun show(
        activity: Activity,
        scope: CoroutineScope,
        conversationId: String,
        wtPid: Long,
        sessionTitle: String,
        cliProvider: String,
        currentRole: SessionRoleSummary?,
        onRoleSaved: (SessionRoleSummary?) -> Unit
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        val app = AgyChatApp.instance
        val reqHostId = app.getActiveHostId()
        val reqEpoch = app.currentHostEpoch()
        if (reqHostId.isBlank()) {
            Toast.makeText(activity, "当前未连接主机", Toast.LENGTH_SHORT).show()
            return null
        }
        val cleanConvId = conversationId.trim()
        if (cleanConvId.isEmpty() && wtPid <= 0L) {
            Toast.makeText(activity, "该会话尚未就绪，暂无法设置角色", Toast.LENGTH_SHORT).show()
            return null
        }
        val reqTag = HostTag(reqHostId, reqEpoch)
        val dp = activity.resources.displayMetrics.density

        val cachedPayload = SessionRoleCacheLogic.lookupPresets(app.hostMetadataRamCache, reqTag)
        val initialPayload = cachedPayload ?: SessionRolePresetsPayload(
            presets = OFFLINE_FALLBACK_PRESETS,
            colors = DEFAULT_COLORS,
            cliSupport = DEFAULT_CLI_SUPPORT
        )
        var presets: List<SessionRolePreset> = initialPayload.presets.ifEmpty { OFFLINE_FALLBACK_PRESETS }
        var colors: List<String> = normalizeAvailableColors(initialPayload.colors)
        var cliSupport: Map<String, String> = initialPayload.cliSupport.ifEmpty { DEFAULT_CLI_SUPPORT }

        fun findPreset(roleId: String): SessionRolePreset {
            return presets.firstOrNull { it.roleId.equals(roleId, ignoreCase = true) }
                ?: presets.firstOrNull { it.roleId == "custom" }
                ?: OFFLINE_FALLBACK_PRESETS.last()
        }

        val initialPreset = if (currentRole != null) {
            findPreset(currentRole.roleId)
        } else {
            presets.firstOrNull() ?: OFFLINE_FALLBACK_PRESETS.first()
        }

        var selectedRoleId = currentRole?.roleId?.ifBlank { initialPreset.roleId } ?: initialPreset.roleId

        fun resolveValidSelectedColor(candidate: String): String {
            val norm = UiFormatHelper.roleColorSpec(candidate).key
            if (colors.contains(norm)) return norm
            val presetColor = UiFormatHelper.roleColorSpec(findPreset(selectedRoleId).color).key
            if (colors.contains(presetColor)) return presetColor
            return colors.first()
        }

        var selectedColor = resolveValidSelectedColor(
            currentRole?.color?.ifBlank { initialPreset.color } ?: initialPreset.color
        )
        var guardWriteEnabled = when {
            !initialPreset.supportsGuardWrite -> false
            currentRole != null -> currentRole.enforcement.equals("guard_write", ignoreCase = true)
            else -> initialPreset.defaultEnforcement.equals("guard_write", ignoreCase = true)
        }
        var hasExistingRole = currentRole != null
        var detailLoading = (currentRole != null)
        var detailLoadFailed = false
        var detailApplied = false
        val needsDetailGuardOnFail = currentRole != null &&
            (currentRole.hasExtraConstraints ||
                currentRole.hasCustomPrompt ||
                currentRole.roleId.equals("custom", ignoreCase = true))
        var serverUnsupported = false
        var customPromptDraft = ""
        val presetPromptDrafts = mutableMapOf<String, String>()
        var suppressInputFlags = false
        var userTouchedRole = false
        var userEditedBadge = false
        var userTouchedColor = false
        var userTouchedGuard = false
        var userEditedPrompt = false
        var userEditedCustomPrompt = false
        var userEditedExtra = false

        val isSubmitting = AtomicBoolean(false)
        val sheetAlive = AtomicBoolean(true)
        var presetsJob: Job? = null
        var detailJob: Job? = null
        var submitJob: Job? = null

        val (sheet, root) = ThemeHelper.createStyledSheet(activity)

        // Header row: title + live badge preview on right
        val headerWrap = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, 0, 0, (10 * dp).toInt())
        }
        val headerTop = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val tvTitle = TextView(activity).apply {
            text = "设置会话角色"
            textSize = 17.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
        }
        val tvPreviewBadge = TextView(activity).apply {
            textSize = 11f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            includeFontPadding = false
            maxWidth = (132 * dp).toInt()
            setPadding((8 * dp).toInt(), (3 * dp).toInt(), (8 * dp).toInt(), (3 * dp).toInt())
        }
        if (GlobalMoreSheetHelper.willHaveBackParent(activity, "session_role")) {
            headerTop.addView(
                ThemeHelper.createHeaderBackButton(activity) {
                    GlobalMoreSheetHelper.navigateBack(activity)
                },
                LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                    marginStart = (-10 * dp).toInt()
                    marginEnd = (4 * dp).toInt()
                }
            )
        }
        headerTop.addView(tvTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        headerTop.addView(tvPreviewBadge)
        headerTop.addView(
            ThemeHelper.createHeaderCloseButton(activity) {
                GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
            },
            LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                marginStart = (4 * dp).toInt()
                marginEnd = (-10 * dp).toInt()
            }
        )
        headerWrap.addView(headerTop)

        val shortCode = UiFormatHelper.shortSessionCode(cleanConvId)
        val cleanTitle = sessionTitle.trim().ifBlank { if (wtPid > 0L) "PID $wtPid" else shortCode.ifBlank { "当前会话" } }
        val subtitleText = buildString {
            if (shortCode.isNotEmpty()) append("$shortCode · ")
            append(cleanTitle)
        }
        headerWrap.addView(TextView(activity).apply {
            text = subtitleText
            textSize = 12f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            setPadding(0, (3 * dp).toInt(), 0, 0)
        })
        root.addView(headerWrap)

        val body = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, 0, 0, (6 * dp).toInt())
        }

        // Unsupported server warning banner (only visible on 404/405)
        val tvUnsupportedBanner = TextView(activity).apply {
            text = "当前电脑端版本暂不支持会话角色，请先升级电脑端服务。"
            textSize = 12f
            setLineSpacing(0f, 1.25f)
            setTextColor(ContextCompat.getColor(activity, R.color.status_amber_text))
            background = buildSoftBannerBg(activity, ContextCompat.getColor(activity, R.color.status_amber))
            setPadding((12 * dp).toInt(), (8 * dp).toInt(), (12 * dp).toInt(), (8 * dp).toInt())
            visibility = View.GONE
        }
        body.addView(
            tvUnsupportedBanner,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (8 * dp).toInt()
            }
        )

        // CLI enforcement hint banner
        val tvCliHint = TextView(activity).apply {
            textSize = 11.5f
            setLineSpacing(0f, 1.25f)
            setPadding((11 * dp).toInt(), (7 * dp).toInt(), (11 * dp).toInt(), (7 * dp).toInt())
        }
        body.addView(
            tvCliHint,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (4 * dp).toInt()
            }
        )

        // Preset selector section
        body.addView(ThemeHelper.createFieldLabel(activity, "角色预设（一键切换）"))
        val presetContainer = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (2 * dp).toInt(), 0, (4 * dp).toInt())
        }
        body.addView(presetContainer)

        // Badge name + 12-color Morandi swatch grid
        val badgeLabelRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((2 * dp).toInt(), (8 * dp).toInt(), (2 * dp).toInt(), (4 * dp).toInt())
        }
        badgeLabelRow.addView(
            TextView(activity).apply {
                text = "徽标名称（可自由修改）"
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            },
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        val tvBadgeCounter = TextView(activity).apply {
            textSize = 11f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
        }
        badgeLabelRow.addView(tvBadgeCounter)
        body.addView(badgeLabelRow)

        val etBadge = ThemeHelper.createStyledEditText(
            activity,
            "最多 $MAX_BADGE_LEN 字，如：话事人",
            currentRole?.badge?.ifBlank { initialPreset.badge } ?: initialPreset.badge
        ).apply {
            filters = arrayOf(InputFilter.LengthFilter(MAX_BADGE_LEN))
        }
        body.addView(
            etBadge,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        val colorRowWrap = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (8 * dp).toInt(), 0, 0)
        }
        val colorLabelRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((2 * dp).toInt(), 0, (2 * dp).toInt(), (4 * dp).toInt())
        }
        colorLabelRow.addView(
            TextView(activity).apply {
                text = "徽标颜色"
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            },
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        val tvSelectedColorName = TextView(activity).apply {
            textSize = 11f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
        }
        colorLabelRow.addView(tvSelectedColorName)
        colorRowWrap.addView(
            colorLabelRow,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        val colorGrid = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }
        colorRowWrap.addView(
            colorGrid,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        body.addView(
            colorRowWrap,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // Editable base prompt section (always visible for both built-in presets and custom roles)
        val promptSection = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }
        val promptLabelRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((2 * dp).toInt(), (10 * dp).toInt(), (2 * dp).toInt(), (4 * dp).toInt())
        }
        val tvPromptLabel = TextView(activity).apply {
            text = "角色职责与红线"
            textSize = 12f
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
        }
        val tvPromptReset = TextView(activity).apply {
            text = "恢复默认"
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
            setPadding((8 * dp).toInt(), (2 * dp).toInt(), (8 * dp).toInt(), (2 * dp).toInt())
            isClickable = true
            isFocusable = true
            visibility = View.GONE
        }
        val tvPromptCounter = TextView(activity).apply {
            text = "0/$MAX_CUSTOM_PROMPT_LEN"
            textSize = 11f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
        }
        promptLabelRow.addView(tvPromptLabel, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        promptLabelRow.addView(tvPromptReset)
        promptLabelRow.addView(tvPromptCounter)
        val etPrompt = createMultiLineEditText(
            activity = activity,
            hint = "描述该会话的角色定位、核心职责与禁止红线…",
            maxLen = MAX_CUSTOM_PROMPT_LEN,
            minLines = 3,
            maxLines = 6
        )
        promptSection.addView(promptLabelRow)
        promptSection.addView(etPrompt)
        body.addView(promptSection)

        // Extra constraints input (available for both presets and custom)
        val extraLabelRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((2 * dp).toInt(), (10 * dp).toInt(), (2 * dp).toInt(), (4 * dp).toInt())
        }
        extraLabelRow.addView(
            TextView(activity).apply {
                text = "临时附加约束（可选）"
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            },
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        val tvExtraClear = TextView(activity).apply {
            text = "清空"
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
            setPadding((8 * dp).toInt(), (2 * dp).toInt(), (8 * dp).toInt(), (2 * dp).toInt())
            isClickable = true
            isFocusable = true
            visibility = View.GONE
        }
        val tvExtraCounter = TextView(activity).apply {
            text = "0/$MAX_EXTRA_CONSTRAINTS_LEN"
            textSize = 11f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
        }
        extraLabelRow.addView(tvExtraClear)
        extraLabelRow.addView(tvExtraCounter)
        val etExtraConstraints = createMultiLineEditText(
            activity = activity,
            hint = "例如：仅排查 Android 端，禁止修改服务端契约；先给方案再动手…",
            maxLen = MAX_EXTRA_CONSTRAINTS_LEN,
            minLines = 2,
            maxLines = 5
        )
        body.addView(extraLabelRow)
        body.addView(etExtraConstraints)

        // Guard write hard-enforcement toggle card
        val guardCard = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setBackgroundResource(R.drawable.bg_settings_group)
            setPadding((14 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        val guardCol = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        guardCol.addView(TextView(activity).apply {
            text = "写代码硬拦截"
            textSize = 13.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
        })
        guardCol.addView(TextView(activity).apply {
            text = "禁止修改仓库代码，仅放行临时文件与协同命令"
            textSize = 11.5f
            setLineSpacing(0f, 1.22f)
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            setPadding(0, (2 * dp).toInt(), 0, 0)
        })
        val swGuardWrite = MaterialSwitch(activity).apply {
            isChecked = guardWriteEnabled
        }
        guardCard.addView(
            guardCol,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (10 * dp).toInt()
            }
        )
        guardCard.addView(swGuardWrite)
        body.addView(
            guardCard,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (12 * dp).toInt()
            }
        )

        // Loading / error status row with 1-tap retry for detail fetch
        val syncStatusRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((2 * dp).toInt(), (8 * dp).toInt(), (2 * dp).toInt(), 0)
            visibility = if (detailLoading) View.VISIBLE else View.GONE
        }
        val tvSyncStatus = TextView(activity).apply {
            text = "正在同步会话当前角色详情…"
            textSize = 11.5f
            setLineSpacing(0f, 1.2f)
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
        }
        val tvSyncRetry = TextView(activity).apply {
            text = "重试"
            textSize = 12f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
            setPadding((10 * dp).toInt(), (4 * dp).toInt(), (4 * dp).toInt(), (4 * dp).toInt())
            isClickable = true
            isFocusable = true
            visibility = View.GONE
        }
        syncStatusRow.addView(tvSyncStatus, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        syncStatusRow.addView(tvSyncRetry)
        body.addView(syncStatusRow)

        val maxH = (activity.resources.displayMetrics.heightPixels * 0.64f).toInt()
        val scroll = MaxHeightScrollView(activity, maxH).apply {
            isVerticalScrollBarEnabled = true
            addView(body)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // Bottom actions bar
        val bottomRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (12 * dp).toInt(), 0, 0)
        }
        val btnClearOrCancel = MaterialButton(
            activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            textSize = 13.5f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val btnSave = MaterialButton(activity).apply {
            text = "保存生效"
            textSize = 13.5f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        bottomRow.addView(
            btnClearOrCancel,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (10 * dp).toInt()
            }
        )
        bottomRow.addView(
            btnSave,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.45f)
        )
        root.addView(bottomRow)

        fun hideIme() {
            val imm = activity.getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager
            val token = sheet.currentFocus?.windowToken ?: root.windowToken
            imm?.hideSoftInputFromWindow(token, 0)
        }

        fun updateCliHintBanner() {
            val normCli = normalizeCliKey(cliProvider, cleanConvId)
            val cliDisplay = SlashCompletionHelper.providerDisplayLabel(normCli.ifBlank { cliProvider })
            val mode = cliSupport[normCli]?.lowercase(Locale.ROOT).orEmpty()
            val night = ThemeHelper.isNightMode(activity)
            when (mode) {
                "hook" -> {
                    val accent = Color.parseColor(if (night) "#34D399" else "#047857")
                    tvCliHint.text = "✓ $cliDisplay：角色规则原生实时生效"
                    tvCliHint.setTextColor(accent)
                    tvCliHint.background = buildSoftBannerBg(activity, accent)
                }
                "send_compat" -> {
                    val accent = Color.parseColor(if (night) "#FBBF24" else "#B45309")
                    tvCliHint.text = "ℹ $cliDisplay：发消息时自动注入生效"
                    tvCliHint.setTextColor(accent)
                    tvCliHint.background = buildSoftBannerBg(activity, accent)
                }
                else -> {
                    val accent = ContextCompat.getColor(activity, R.color.text_secondary)
                    tvCliHint.text = if (normCli.isNotEmpty()) {
                        "ℹ $cliDisplay：保存后按服务端策略生效"
                    } else {
                        "ℹ 保存后将自动同步至电脑端会话生效"
                    }
                    tvCliHint.setTextColor(accent)
                    tvCliHint.background = buildSoftBannerBg(activity, accent)
                }
            }
        }

        fun updatePreviewBadge() {
            val preset = findPreset(selectedRoleId)
            val badgeVal = etBadge.text?.toString()?.trim().orEmpty()
                .ifBlank { preset.badge.ifBlank { preset.name } }
            val extraNonEmpty = etExtraConstraints.text?.toString()?.trim().orEmpty().isNotEmpty()
            val effectiveEnforcement = if (preset.supportsGuardWrite && guardWriteEnabled) "guard_write" else "prompt_only"
            val previewSummary = SessionRoleSummary(
                roleId = selectedRoleId,
                name = preset.name,
                badge = badgeVal,
                color = selectedColor,
                enforcement = effectiveEnforcement,
                hasExtraConstraints = extraNonEmpty
            )
            UiFormatHelper.applyRoleBadge(tvPreviewBadge, previewSummary)
        }

        fun updateActionButtonsState() {
            val submitting = isSubmitting.get()
            val saveBlockedByDetail = detailLoading || (detailLoadFailed && needsDetailGuardOnFail)
            val saveLocked = submitting || serverUnsupported || saveBlockedByDetail
            val clearLocked = submitting || serverUnsupported
            btnSave.isEnabled = !saveLocked
            btnSave.alpha = if (saveLocked) 0.55f else 1f
            if (!submitting) {
                btnSave.text = when {
                    detailLoading -> "加载详情中…"
                    detailLoadFailed && needsDetailGuardOnFail -> "请先重试加载"
                    else -> "保存生效"
                }
            }

            if (hasExistingRole) {
                btnClearOrCancel.text = if (submitting && btnClearOrCancel.tag == "clearing") "清除中…" else "清除角色"
                btnClearOrCancel.setTextColor(ContextCompat.getColor(activity, R.color.danger_text))
                btnClearOrCancel.isEnabled = !clearLocked
                btnClearOrCancel.alpha = if (clearLocked) 0.55f else 1f
            } else {
                btnClearOrCancel.text = "取消"
                btnClearOrCancel.setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                btnClearOrCancel.isEnabled = !submitting
                btnClearOrCancel.alpha = if (submitting) 0.55f else 1f
            }
        }

        var renderedColorKeys: List<String> = emptyList()
        var renderedNightMode: Boolean? = null
        val swatchBindings = mutableListOf<SwatchBinding>()

        fun renderColorSwatches() {
            tvSelectedColorName.text = UiFormatHelper.roleColorDisplayName(selectedColor)
            val night = ThemeHelper.isNightMode(activity)
            val orderedColors = normalizeAvailableColors(colors)
            if (orderedColors == renderedColorKeys && renderedNightMode == night && swatchBindings.isNotEmpty()) {
                swatchBindings.forEach { binding ->
                    val isSel = binding.key.equals(selectedColor, ignoreCase = true)
                    binding.drawable.setSwatchSelected(isSel)
                    binding.view.isSelected = isSel
                }
                return
            }

            colorGrid.removeAllViews()
            swatchBindings.clear()
            renderedColorKeys = orderedColors
            renderedNightMode = night

            val cols = 6
            val touchSize = (44 * dp).toInt()
            val rowGap = (2 * dp).toInt()
            val rows = orderedColors.chunked(cols)
            rows.forEachIndexed { rIdx, rowKeys ->
                val rowLayout = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                rowKeys.forEach { colorKey ->
                    val selected = colorKey.equals(selectedColor, ignoreCase = true)
                    val resolved = UiFormatHelper.resolveRoleColor(activity, colorKey)
                    val swatchColor = resolved.dot
                    val colorName = resolved.labelZh
                    val rippleColor = ColorStateList.valueOf(
                        Color.argb(
                            if (night) 0x3D else 0x28,
                            Color.red(swatchColor),
                            Color.green(swatchColor),
                            Color.blue(swatchColor)
                        )
                    )
                    val rippleMask = GradientDrawable().apply {
                        shape = GradientDrawable.OVAL
                        setColor(Color.WHITE)
                    }
                    val swatchDrawable = ColorSwatchDrawable(
                        dotColor = swatchColor,
                        initialSelected = selected,
                        night = night,
                        dp = dp
                    )
                    val touchTarget = View(activity).apply {
                        background = RippleDrawable(rippleColor, swatchDrawable, rippleMask)
                        contentDescription = colorName
                        isSelected = selected
                        isClickable = true
                        isFocusable = true
                        TooltipCompat.setTooltipText(this, colorName)
                        setOnClickListener {
                            if (isSubmitting.get()) return@setOnClickListener
                            userTouchedColor = true
                            selectedColor = colorKey
                            renderColorSwatches()
                            updatePreviewBadge()
                        }
                    }
                    swatchBindings.add(SwatchBinding(colorKey, touchTarget, swatchDrawable))
                    val cell = FrameLayout(activity).apply {
                        addView(
                            touchTarget,
                            FrameLayout.LayoutParams(touchSize, touchSize, Gravity.CENTER)
                        )
                    }
                    rowLayout.addView(
                        cell,
                        LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
                    )
                }
                if (rowKeys.size < cols) {
                    repeat(cols - rowKeys.size) {
                        rowLayout.addView(
                            View(activity),
                            LinearLayout.LayoutParams(0, 1, 1f)
                        )
                    }
                }
                colorGrid.addView(
                    rowLayout,
                    LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    ).apply {
                        if (rIdx > 0) topMargin = rowGap
                    }
                )
            }
        }

        fun updatePromptResetVisibility() {
            val preset = findPreset(selectedRoleId)
            val isCustom = selectedRoleId.equals("custom", ignoreCase = true)
            val currentText = etPrompt.text?.toString().orEmpty()
            tvPromptCounter.text = "${currentText.length}/$MAX_CUSTOM_PROMPT_LEN"
            tvPromptReset.visibility = if (!isCustom && currentText.trim() != preset.prompt.trim()) {
                View.VISIBLE
            } else {
                View.GONE
            }
        }

        fun updateRoleSpecificSections() {
            val preset = findPreset(selectedRoleId)
            val isCustom = selectedRoleId.equals("custom", ignoreCase = true)
            tvPromptLabel.text = if (isCustom) "角色职责与红线（必填）" else "角色职责与红线"
            updatePromptResetVisibility()
            if (preset.supportsGuardWrite) {
                guardCard.visibility = View.VISIBLE
                swGuardWrite.isEnabled = !isSubmitting.get()
                if (swGuardWrite.isChecked != guardWriteEnabled) {
                    suppressInputFlags = true
                    swGuardWrite.isChecked = guardWriteEnabled
                    suppressInputFlags = false
                }
            } else {
                guardWriteEnabled = false
                guardCard.visibility = View.GONE
            }
            updatePreviewBadge()
        }

        lateinit var renderPresetChips: () -> Unit
        renderPresetChips = {
            presetContainer.removeAllViews()
            val night = ThemeHelper.isNightMode(activity)
            // Arrange chips into compact rows (3 on first row, remaining on second) so 360dp screens
            // see all 5 presets at a glance without horizontal scrolling.
            val rowChunks = if (presets.size <= 3) {
                listOf(presets)
            } else {
                listOf(presets.take(3), presets.drop(3))
            }
            rowChunks.forEachIndexed { rIdx, chunk ->
                val row = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                chunk.forEachIndexed { cIdx, preset ->
                    val selected = preset.roleId.equals(selectedRoleId, ignoreCase = true)
                    val resolved = UiFormatHelper.resolveRoleColor(activity, preset.color)
                    val chip = TextView(activity).apply {
                        text = preset.badge.ifBlank { preset.name }
                        textSize = 12.5f
                        maxLines = 1
                        ellipsize = TextUtils.TruncateAt.END
                        gravity = Gravity.CENTER
                        setTypeface(null, if (selected) Typeface.BOLD else Typeface.NORMAL)
                        setPadding((10 * dp).toInt(), (7 * dp).toInt(), (10 * dp).toInt(), (7 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                        if (selected) {
                            val stroke = Color.argb(
                                if (night) 0x80 else 0x70,
                                Color.red(resolved.dot),
                                Color.green(resolved.dot),
                                Color.blue(resolved.dot)
                            )
                            background = GradientDrawable().apply {
                                shape = GradientDrawable.RECTANGLE
                                cornerRadius = 10f * dp
                                setColor(resolved.bg)
                                setStroke((1.5f * dp).toInt().coerceAtLeast(2), stroke)
                            }
                            setTextColor(resolved.fg)
                        } else {
                            setBackgroundResource(R.drawable.bg_option_normal_ripple)
                            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                        }
                        setOnClickListener {
                            if (isSubmitting.get()) return@setOnClickListener
                            if (selectedRoleId.equals(preset.roleId, ignoreCase = true)) return@setOnClickListener
                            val prevKey = selectedRoleId.lowercase(Locale.ROOT)
                            if (prevKey != "custom") {
                                val curPromptText = etPrompt.text?.toString().orEmpty()
                                val prevDefaultPrompt = findPreset(prevKey).prompt
                                if (curPromptText.trim() != prevDefaultPrompt.trim()) {
                                    presetPromptDrafts[prevKey] = curPromptText
                                } else {
                                    presetPromptDrafts.remove(prevKey)
                                }
                            }
                            userTouchedRole = true
                            detailApplied = false
                            selectedRoleId = preset.roleId
                            selectedColor = resolveValidSelectedColor(preset.color)
                            userTouchedColor = true
                            guardWriteEnabled = preset.supportsGuardWrite &&
                                preset.defaultEnforcement.equals("guard_write", ignoreCase = true)
                            userTouchedGuard = true
                            val nextBadge = preset.badge.ifBlank { preset.name }.take(MAX_BADGE_LEN)
                            val targetKey = preset.roleId.lowercase(Locale.ROOT)
                            val restoredDraft = if (targetKey != "custom") presetPromptDrafts[targetKey] else null
                            val nextPrompt = when {
                                targetKey == "custom" -> customPromptDraft.take(MAX_CUSTOM_PROMPT_LEN)
                                restoredDraft != null -> restoredDraft.take(MAX_CUSTOM_PROMPT_LEN)
                                else -> preset.prompt.take(MAX_CUSTOM_PROMPT_LEN)
                            }
                            suppressInputFlags = true
                            etBadge.setText(nextBadge)
                            etBadge.setSelection(nextBadge.length)
                            etPrompt.setText(nextPrompt)
                            etPrompt.setSelection(nextPrompt.length)
                            suppressInputFlags = false
                            userEditedBadge = false
                            if (targetKey != "custom") {
                                userEditedPrompt = (restoredDraft != null)
                            }
                            renderPresetChips()
                            renderColorSwatches()
                            updateRoleSpecificSections()
                        }
                    }
                    row.addView(
                        chip,
                        LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                            if (cIdx > 0) marginStart = (7 * dp).toInt()
                        }
                    )
                }
                // Balance trailing row width when 2 items sit below 3 items
                if (rowChunks.size > 1 && chunk.size < 3) {
                    repeat(3 - chunk.size) {
                        row.addView(
                            View(activity),
                            LinearLayout.LayoutParams(0, 1, 1f).apply {
                                marginStart = (7 * dp).toInt()
                            }
                        )
                    }
                }
                presetContainer.addView(
                    row,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        if (rIdx > 0) topMargin = (7 * dp).toInt()
                    }
                )
            }
        }

        // Wire interactive listeners
        tvPromptReset.setOnClickListener {
            if (isSubmitting.get()) return@setOnClickListener
            val preset = findPreset(selectedRoleId)
            if (selectedRoleId.equals("custom", ignoreCase = true)) return@setOnClickListener
            presetPromptDrafts.remove(selectedRoleId.lowercase(Locale.ROOT))
            val defaultPrompt = preset.prompt.take(MAX_CUSTOM_PROMPT_LEN)
            suppressInputFlags = true
            etPrompt.setText(defaultPrompt)
            etPrompt.setSelection(defaultPrompt.length)
            suppressInputFlags = false
            userEditedPrompt = true
            updatePromptResetVisibility()
        }

        etBadge.addTextChangedListener(object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                val len = s?.length ?: 0
                tvBadgeCounter.text = "$len/$MAX_BADGE_LEN"
                if (!suppressInputFlags) userEditedBadge = true
                updatePreviewBadge()
            }
        })

        etPrompt.addTextChangedListener(object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                val textVal = s?.toString().orEmpty()
                if (selectedRoleId.equals("custom", ignoreCase = true)) {
                    customPromptDraft = textVal
                    if (!suppressInputFlags) userEditedCustomPrompt = true
                }
                if (!suppressInputFlags) userEditedPrompt = true
                updatePromptResetVisibility()
            }
        })

        etExtraConstraints.addTextChangedListener(object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                val textVal = s?.toString().orEmpty()
                tvExtraCounter.text = "${textVal.length}/$MAX_EXTRA_CONSTRAINTS_LEN"
                tvExtraClear.visibility = if (textVal.isEmpty()) View.GONE else View.VISIBLE
                if (!suppressInputFlags) userEditedExtra = true
                updatePreviewBadge()
            }
        })

        tvExtraClear.setOnClickListener {
            if (isSubmitting.get()) return@setOnClickListener
            etExtraConstraints.setText("")
            userEditedExtra = true
        }

        swGuardWrite.setOnCheckedChangeListener { _, isChecked ->
            if (suppressInputFlags) return@setOnCheckedChangeListener
            userTouchedGuard = true
            guardWriteEnabled = isChecked
            updatePreviewBadge()
        }
        guardCard.setOnClickListener {
            if (!isSubmitting.get() && guardCard.visibility == View.VISIBLE) {
                swGuardWrite.toggle()
            }
        }

        // Initial synchronous render (0ms)
        if (!selectedRoleId.equals("custom", ignoreCase = true)) {
            val initPrompt = initialPreset.prompt.take(MAX_CUSTOM_PROMPT_LEN)
            suppressInputFlags = true
            etPrompt.setText(initPrompt)
            etPrompt.setSelection(initPrompt.length)
            suppressInputFlags = false
        }
        tvBadgeCounter.text = "${etBadge.text?.length ?: 0}/$MAX_BADGE_LEN"
        updateCliHintBanner()
        renderPresetChips()
        renderColorSwatches()
        updateRoleSpecificSections()
        updateActionButtonsState()

        fun isContextStillValid(): Boolean {
            return sheetAlive.get() &&
                !activity.isFinishing &&
                !activity.isDestroyed &&
                app.getActiveHostId() == reqHostId &&
                app.currentHostEpoch() == reqEpoch
        }

        fun applyFetchedDetail(detail: SessionRoleDetail?) {
            if (!isContextStillValid()) return
            detailLoading = false
            detailLoadFailed = false
            syncStatusRow.visibility = View.GONE
            if (detail == null) {
                detailApplied = false
                hasExistingRole = false
                updateActionButtonsState()
                return
            }
            detailApplied = true
            hasExistingRole = true
            if (!userTouchedRole) {
                selectedRoleId = detail.roleId.ifBlank { selectedRoleId }
            }
            val preset = findPreset(selectedRoleId)
            if (!userTouchedColor && detail.color.isNotBlank()) {
                selectedColor = resolveValidSelectedColor(detail.color)
            } else {
                selectedColor = resolveValidSelectedColor(selectedColor)
            }
            if (!userEditedBadge && detail.badge.isNotBlank()) {
                val safeBadge = detail.badge.take(MAX_BADGE_LEN)
                suppressInputFlags = true
                etBadge.setText(safeBadge)
                etBadge.setSelection(safeBadge.length)
                suppressInputFlags = false
            }
            if (!userTouchedGuard) {
                guardWriteEnabled = preset.supportsGuardWrite &&
                    detail.enforcement.equals("guard_write", ignoreCase = true)
            }
            if (detail.roleId.equals("custom", ignoreCase = true) && !userEditedCustomPrompt) {
                customPromptDraft = detail.prompt.take(MAX_CUSTOM_PROMPT_LEN)
            }
            if (!userEditedPrompt && !userTouchedRole) {
                val isDetailCustom = selectedRoleId.equals("custom", ignoreCase = true)
                val resolvedPrompt = detail.prompt.ifEmpty {
                    if (!isDetailCustom) preset.prompt else ""
                }.take(MAX_CUSTOM_PROMPT_LEN)
                suppressInputFlags = true
                etPrompt.setText(resolvedPrompt)
                etPrompt.setSelection(resolvedPrompt.length)
                suppressInputFlags = false
            }
            if (!userEditedExtra && detail.extraConstraints.isNotEmpty()) {
                val safeExtra = detail.extraConstraints.take(MAX_EXTRA_CONSTRAINTS_LEN)
                suppressInputFlags = true
                etExtraConstraints.setText(safeExtra)
                etExtraConstraints.setSelection(safeExtra.length)
                suppressInputFlags = false
            }
            renderPresetChips()
            renderColorSwatches()
            updateRoleSpecificSections()
            updateActionButtonsState()
        }

        fun markServerUnsupported(msg: String) {
            if (!isContextStillValid()) return
            serverUnsupported = true
            detailLoading = false
            detailLoadFailed = false
            syncStatusRow.visibility = View.GONE
            tvUnsupportedBanner.text = msg.ifBlank { "当前电脑端版本暂不支持会话角色，请先升级电脑端服务。" }
            tvUnsupportedBanner.visibility = View.VISIBLE
            updateActionButtonsState()
        }

        // Async 1: Fetch authoritative presets & cli_support (skip network when RAM cache is fresh)
        if (cachedPayload == null) {
            presetsJob = scope.launch {
                try {
                    val loaded = withContext(Dispatchers.IO) {
                        app.api.fetchRolePresets(hostTag = reqTag)
                    }
                    if (!isContextStillValid()) return@launch
                    if (loaded.presets.isNotEmpty()) {
                        SessionRoleCacheLogic.storePresets(app.hostMetadataRamCache, reqTag, loaded)
                        presets = loaded.presets
                        if (loaded.colors.isNotEmpty()) {
                            colors = normalizeAvailableColors(loaded.colors)
                        }
                        selectedColor = resolveValidSelectedColor(selectedColor)
                        if (loaded.cliSupport.isNotEmpty()) cliSupport = loaded.cliSupport
                        if (!userEditedPrompt && (!detailApplied || userTouchedRole) && !selectedRoleId.equals("custom", ignoreCase = true)) {
                            val authoritativePrompt = findPreset(selectedRoleId).prompt.take(MAX_CUSTOM_PROMPT_LEN)
                            if (etPrompt.text?.toString() != authoritativePrompt) {
                                suppressInputFlags = true
                                etPrompt.setText(authoritativePrompt)
                                etPrompt.setSelection(authoritativePrompt.length)
                                suppressInputFlags = false
                            }
                        }
                        updateCliHintBanner()
                        renderPresetChips()
                        renderColorSwatches()
                        updateRoleSpecificSections()
                    }
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (t is HostSwitchingException) return@launch
                    val msg = t.message.orEmpty()
                    if (msg.contains("暂不支持会话角色") || msg.contains("HTTP 404") || msg.contains("HTTP 405")) {
                        markServerUnsupported(msg)
                    }
                }
            }
        }

        // Async 2: Fetch current session's full role details (extra_constraints + prompt)
        fun fetchRoleDetailAsync(lockSaveWhileLoading: Boolean, forceRefresh: Boolean = false) {
            detailJob?.cancel()
            if (!forceRefresh) {
                val cachedDetailBox = SessionRoleCacheLogic.lookupRoleDetail(
                    ramCache = app.hostMetadataRamCache,
                    hostTag = reqTag,
                    conversationId = cleanConvId,
                    wtPid = wtPid
                )
                if (cachedDetailBox != null &&
                    SessionRoleCacheLogic.isDetailConsistentWithSummary(cachedDetailBox.detail, currentRole)
                ) {
                    applyFetchedDetail(cachedDetailBox.detail)
                    return
                }
            }
            detailLoading = lockSaveWhileLoading
            detailLoadFailed = false
            if (lockSaveWhileLoading) {
                tvSyncStatus.text = "正在同步会话当前角色详情…"
                tvSyncStatus.setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                tvSyncRetry.visibility = View.GONE
                syncStatusRow.visibility = View.VISIBLE
                updateActionButtonsState()
            }
            detailJob = scope.launch {
                try {
                    val detail = withContext(Dispatchers.IO) {
                        app.api.fetchSessionRole(cleanConvId, wtPid, hostTag = reqTag)
                    }
                    if (!isContextStillValid()) return@launch
                    SessionRoleCacheLogic.storeRoleDetail(
                        ramCache = app.hostMetadataRamCache,
                        hostTag = reqTag,
                        conversationId = cleanConvId,
                        wtPid = wtPid,
                        detail = detail
                    )
                    applyFetchedDetail(detail)
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (t is HostSwitchingException) return@launch
                    if (!isContextStillValid()) return@launch
                    val msg = t.message.orEmpty()
                    if (msg.contains("暂不支持会话角色") || msg.contains("HTTP 404") || msg.contains("HTTP 405")) {
                        markServerUnsupported(msg)
                    } else {
                        detailLoading = false
                        detailLoadFailed = true
                        tvSyncStatus.setTextColor(ContextCompat.getColor(activity, R.color.status_amber_text))
                        tvSyncStatus.text = if (needsDetailGuardOnFail) {
                            "当前角色详情加载失败，为防覆盖已有职责或附加约束，请点击重试"
                        } else {
                            "角色详情同步失败，可点击重试或直接保存"
                        }
                        tvSyncRetry.visibility = View.VISIBLE
                        syncStatusRow.visibility = View.VISIBLE
                        updateActionButtonsState()
                    }
                }
            }
        }

        tvSyncRetry.setOnClickListener {
            if (isSubmitting.get() || serverUnsupported) return@setOnClickListener
            fetchRoleDetailAsync(lockSaveWhileLoading = true, forceRefresh = true)
        }

        fetchRoleDetailAsync(lockSaveWhileLoading = (currentRole != null), forceRefresh = false)

        // Bottom button actions with strict duplicate-click lock & hostEpoch verification
        btnClearOrCancel.setOnClickListener {
            hideIme()
            if (!hasExistingRole) {
                sheet.dismiss()
                return@setOnClickListener
            }
            if (serverUnsupported) return@setOnClickListener
            if (app.getActiveHostId() != reqHostId || app.currentHostEpoch() != reqEpoch) {
                sheet.dismiss()
                Toast.makeText(activity, "主机已切换，已取消操作", Toast.LENGTH_SHORT).show()
                return@setOnClickListener
            }
            if (!isSubmitting.compareAndSet(false, true)) return@setOnClickListener
            btnClearOrCancel.tag = "clearing"
            updateActionButtonsState()

            submitJob = scope.launch {
                try {
                    withContext(Dispatchers.IO) {
                        app.api.clearSessionRole(
                            conversationId = cleanConvId,
                            wtPid = wtPid,
                            hostTag = reqTag
                        )
                    }
                    SessionRoleCacheLogic.invalidateRoleMetadata(app.hostMetadataRamCache, reqHostId)
                    if (!isContextStillValid()) return@launch
                    ChatSessionStore.syncSessionRoleAcrossCaches(
                        hostId = reqHostId,
                        conversationId = cleanConvId,
                        wtPid = wtPid,
                        role = null,
                        notifyListener = true
                    )
                    onRoleSaved(null)
                    Toast.makeText(activity, "已清除会话角色", Toast.LENGTH_SHORT).show()
                    sheet.dismiss()
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (t is HostSwitchingException) return@launch
                    if (!isContextStillValid()) return@launch
                    isSubmitting.set(false)
                    btnClearOrCancel.tag = null
                    val msg = t.message.orEmpty()
                    if (msg.contains("暂不支持会话角色") || msg.contains("HTTP 404") || msg.contains("HTTP 405")) {
                        markServerUnsupported(msg)
                    } else {
                        updateActionButtonsState()
                    }
                    Toast.makeText(activity, "清除失败：${msg.ifBlank { "网络异常" }}", Toast.LENGTH_LONG).show()
                }
            }
        }

        btnSave.setOnClickListener {
            hideIme()
            if (serverUnsupported || detailLoading || (detailLoadFailed && needsDetailGuardOnFail)) {
                return@setOnClickListener
            }
            if (app.getActiveHostId() != reqHostId || app.currentHostEpoch() != reqEpoch) {
                sheet.dismiss()
                Toast.makeText(activity, "主机已切换，已取消保存", Toast.LENGTH_SHORT).show()
                return@setOnClickListener
            }
            val preset = findPreset(selectedRoleId)
            val isCustom = selectedRoleId.equals("custom", ignoreCase = true)
            val finalBadge = etBadge.text?.toString()?.trim().orEmpty()
                .take(MAX_BADGE_LEN)
                .ifBlank { preset.badge.ifBlank { preset.name }.take(MAX_BADGE_LEN) }
            val finalName = if (isCustom) finalBadge else preset.name.ifBlank { finalBadge }
            val finalPrompt = etPrompt.text?.toString()?.trim().orEmpty().take(MAX_CUSTOM_PROMPT_LEN)
            val finalExtra = etExtraConstraints.text?.toString()?.trim().orEmpty().take(MAX_EXTRA_CONSTRAINTS_LEN)
            val finalEnforcement = if (preset.supportsGuardWrite && guardWriteEnabled) "guard_write" else "prompt_only"

            if (finalPrompt.isEmpty()) {
                Toast.makeText(activity, "请填写角色职责与红线（内置预设可点恢复默认）", Toast.LENGTH_SHORT).show()
                etPrompt.requestFocus()
                return@setOnClickListener
            }

            if (!isSubmitting.compareAndSet(false, true)) return@setOnClickListener
            btnSave.text = "保存中…"
            updateActionButtonsState()

            submitJob = scope.launch {
                try {
                    val result = withContext(Dispatchers.IO) {
                        app.api.saveSessionRole(
                            conversationId = cleanConvId,
                            wtPid = wtPid,
                            roleId = selectedRoleId,
                            name = finalName,
                            badge = finalBadge,
                            color = selectedColor,
                            prompt = finalPrompt,
                            extraConstraints = finalExtra,
                            enforcement = finalEnforcement,
                            hostTag = reqTag
                        )
                    }
                    SessionRoleCacheLogic.invalidateRoleMetadata(app.hostMetadataRamCache, reqHostId)
                    if (!isContextStillValid()) return@launch
                    val savedSummary = result.summary ?: result.role?.toSummary() ?: SessionRoleSummary(
                        roleId = selectedRoleId,
                        name = finalName,
                        badge = finalBadge,
                        color = selectedColor,
                        enforcement = finalEnforcement,
                        hasExtraConstraints = finalExtra.isNotEmpty(),
                        hasCustomPrompt = !isCustom && finalPrompt != preset.prompt.trim()
                    )
                    ChatSessionStore.syncSessionRoleAcrossCaches(
                        hostId = reqHostId,
                        conversationId = cleanConvId,
                        wtPid = wtPid,
                        role = savedSummary,
                        notifyListener = true
                    )
                    onRoleSaved(savedSummary)
                    Toast.makeText(activity, "已设为「${savedSummary.badge}」角色", Toast.LENGTH_SHORT).show()
                    sheet.dismiss()
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (t is HostSwitchingException) return@launch
                    if (!isContextStillValid()) return@launch
                    isSubmitting.set(false)
                    val msg = t.message.orEmpty()
                    if (msg.contains("暂不支持会话角色") || msg.contains("HTTP 404") || msg.contains("HTTP 405")) {
                        markServerUnsupported(msg)
                    } else {
                        updateActionButtonsState()
                    }
                    Toast.makeText(activity, "保存失败：${msg.ifBlank { "网络异常" }}", Toast.LENGTH_LONG).show()
                }
            }
        }

        // Lifecycle + HostSwitch binding to prevent WindowLeaked & stray jobs
        val switchListener = object : HostSwitchListener {
            override fun onHostSwitched(newHostId: String, newEpoch: Long) {
                if (sheet.isShowing) runCatching { sheet.dismiss() }
            }
        }
        app.addHostSwitchListener(switchListener)

        val owner = activity as? LifecycleOwner
        val lifecycleObserver = owner?.let {
            object : DefaultLifecycleObserver {
                override fun onDestroy(owner: LifecycleOwner) {
                    if (sheet.isShowing) runCatching { sheet.dismiss() }
                }
            }
        }
        if (owner != null && lifecycleObserver != null) {
            owner.lifecycle.addObserver(lifecycleObserver)
        }

        val cleanup = {
            if (sheetAlive.compareAndSet(true, false)) {
                hideIme()
                presetsJob?.cancel()
                detailJob?.cancel()
                submitJob?.cancel()
                app.removeHostSwitchListener(switchListener)
                if (owner != null && lifecycleObserver != null) {
                    owner.lifecycle.removeObserver(lifecycleObserver)
                }
            }
        }

        sheet.setContentView(root)
        sheet.setOnDismissListener { cleanup() }
        val shown = GlobalMoreSheetHelper.pushPageAndShow(
            activity = activity,
            routeKey = "session_role",
            dialog = sheet,
            reopenSelf = {
                show(
                    activity = activity,
                    scope = scope,
                    conversationId = conversationId,
                    wtPid = wtPid,
                    sessionTitle = sessionTitle,
                    cliProvider = cliProvider,
                    currentRole = currentRole,
                    onRoleSaved = onRoleSaved
                )
            }
        )
        if (!shown) {
            cleanup()
            return null
        }
        return sheet
    }

    @SuppressLint("ClickableViewAccessibility")
    private fun createMultiLineEditText(
        activity: Activity,
        hint: String,
        maxLen: Int,
        minLines: Int,
        maxLines: Int
    ): EditText {
        val dp = activity.resources.displayMetrics.density
        return EditText(activity).apply {
            this.hint = hint
            isSingleLine = false
            this.minLines = minLines
            this.maxLines = maxLines
            gravity = Gravity.TOP or Gravity.START
            inputType = InputType.TYPE_CLASS_TEXT or
                InputType.TYPE_TEXT_FLAG_MULTI_LINE or
                InputType.TYPE_TEXT_FLAG_CAP_SENTENCES
            filters = arrayOf(InputFilter.LengthFilter(maxLen))
            textSize = 13f
            setLineSpacing(0f, 1.25f)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            setHintTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            setBackgroundResource(R.drawable.bg_input_field)
            setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
            isVerticalScrollBarEnabled = true
            setOnTouchListener { v, event ->
                if (v.canScrollVertically(1) || v.canScrollVertically(-1)) {
                    when (event.actionMasked) {
                        MotionEvent.ACTION_DOWN, MotionEvent.ACTION_MOVE ->
                            v.parent?.requestDisallowInterceptTouchEvent(true)
                        MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL ->
                            v.parent?.requestDisallowInterceptTouchEvent(false)
                    }
                }
                false
            }
        }
    }

    private fun buildSoftBannerBg(context: Context, accentColor: Int): GradientDrawable {
        val dp = context.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(context)
        val fill = Color.argb(if (night) 40 else 22, Color.red(accentColor), Color.green(accentColor), Color.blue(accentColor))
        val stroke = Color.argb(if (night) 110 else 80, Color.red(accentColor), Color.green(accentColor), Color.blue(accentColor))
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 10f * dp
            setColor(fill)
            setStroke((1f * dp).toInt().coerceAtLeast(1), stroke)
        }
    }

    /**
     * Vector-drawn role color swatch: 24dp solid dot, plus when selected a 2dp surface gap,
     * 2dp matching outer ring, and a crisp centered white vector checkmark.
     */
    private class ColorSwatchDrawable(
        private val dotColor: Int,
        initialSelected: Boolean,
        night: Boolean,
        private val dp: Float
    ) : Drawable() {

        private var selected: Boolean = initialSelected
        private val idleBorderBaseAlpha: Int = if (night) 52 else 34

        private val dotPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            style = Paint.Style.FILL
            color = dotColor
        }

        private val idleBorderPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            style = Paint.Style.STROKE
            strokeWidth = 1f * dp
            color = if (night) Color.argb(idleBorderBaseAlpha, 255, 255, 255) else Color.argb(idleBorderBaseAlpha, 0, 0, 0)
        }

        private val ringPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            style = Paint.Style.STROKE
            strokeWidth = 2f * dp
            color = dotColor
        }

        private val checkPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            style = Paint.Style.STROKE
            strokeWidth = 2.1f * dp
            strokeCap = Paint.Cap.ROUND
            strokeJoin = Paint.Join.ROUND
            color = Color.WHITE
        }

        private val checkPath = Path()

        fun setSwatchSelected(value: Boolean) {
            if (selected != value) {
                selected = value
                invalidateSelf()
            }
        }

        override fun draw(canvas: Canvas) {
            val b = bounds
            if (b.isEmpty) return
            val maxR = minOf(b.width(), b.height()) / 2f
            if (maxR <= 0f) return
            val cx = b.exactCenterX()
            val cy = b.exactCenterY()
            val gap = 2f * dp
            val ringStroke = ringPaint.strokeWidth
            val maxDotRadius = (maxR - gap - ringStroke).coerceAtLeast(maxR * 0.5f)
            val dotRadius = minOf(12f * dp, maxDotRadius) // 24dp diameter clamped to bounds

            if (selected) {
                // 2dp gap between dot (r=12dp) and outer ring inner edge (r=14dp); ring stroke=2dp -> center r=15dp
                val ringRadius = (dotRadius + gap + ringStroke / 2f).coerceAtMost((maxR - ringStroke / 2f).coerceAtLeast(0f))
                if (ringRadius > 0f) {
                    canvas.drawCircle(cx, cy, ringRadius, ringPaint)
                }
            }

            canvas.drawCircle(cx, cy, dotRadius, dotPaint)

            if (selected) {
                checkPath.reset()
                checkPath.moveTo(cx - dotRadius * 0.36f, cy + dotRadius * 0.02f)
                checkPath.lineTo(cx - dotRadius * 0.08f, cy + dotRadius * 0.30f)
                checkPath.lineTo(cx + dotRadius * 0.38f, cy - dotRadius * 0.26f)
                canvas.drawPath(checkPath, checkPaint)
            } else {
                val borderRadius = (dotRadius - idleBorderPaint.strokeWidth / 2f).coerceAtLeast(0f)
                if (borderRadius > 0f) {
                    canvas.drawCircle(cx, cy, borderRadius, idleBorderPaint)
                }
            }
        }

        override fun setAlpha(alpha: Int) {
            dotPaint.alpha = alpha
            ringPaint.alpha = alpha
            checkPaint.alpha = alpha
            idleBorderPaint.alpha = (idleBorderBaseAlpha * alpha) / 255
            invalidateSelf()
        }

        override fun setColorFilter(colorFilter: ColorFilter?) {
            dotPaint.colorFilter = colorFilter
            ringPaint.colorFilter = colorFilter
            checkPaint.colorFilter = colorFilter
            idleBorderPaint.colorFilter = colorFilter
            invalidateSelf()
        }

        @Deprecated("Deprecated in Java")
        override fun getOpacity(): Int = PixelFormat.TRANSLUCENT
    }
}
