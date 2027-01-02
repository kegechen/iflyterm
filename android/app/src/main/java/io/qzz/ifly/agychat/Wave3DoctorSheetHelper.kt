package io.qzz.ifly.agychat

import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.InsetDrawable
import android.graphics.drawable.RippleDrawable
import android.text.TextUtils
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import io.qzz.ifly.agychat.cache.HostMetadataRamCache
import io.qzz.ifly.agychat.cache.RamCacheLookup
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * Pure-JVM RAM SWR helper for `GET /api/doctor` (60s TTL in [HostMetadataRamCache.NS_DOCTOR]).
 *
 * HARD RED-LINE: `/api/doctor/bundle` diagnostic bundle exports MUST NEVER be cached in RAM or disk.
 */
internal object DoctorCacheLogic {
    const val REPORT_CACHE_KEY = "doctor_report_v1"
    const val SWR_STALE_WINDOW_MS: Long = 10L * 60_000L

    fun lookupSwr(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag
    ): RamCacheLookup<Wave3AndroidLogic.DoctorReport> {
        return ramCache.get(
            hostTag = hostTag,
            key = REPORT_CACHE_KEY,
            namespace = HostMetadataRamCache.NS_DOCTOR,
            allowStale = true
        )
    }

    fun store(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag,
        report: Wave3AndroidLogic.DoctorReport
    ): Boolean {
        val estBytes = (1024L + report.checks.size * 384L).coerceAtLeast(1024L)
        return ramCache.put(
            hostTag = hostTag,
            key = REPORT_CACHE_KEY,
            value = report,
            ttlMs = HostMetadataRamCache.TTL_DOCTOR_MS,
            namespace = HostMetadataRamCache.NS_DOCTOR,
            estimatedBytes = estBytes,
            staleWindowMs = SWR_STALE_WINDOW_MS
        )
    }

    fun invalidate(ramCache: HostMetadataRamCache, hostId: String): Int {
        return ramCache.invalidateNamespace(hostId, HostMetadataRamCache.NS_DOCTOR)
    }
}

/**
 * Wave 3 W3-B: 5-Item One-Tap Health Diagnostics & Safe Auto-Fix BottomSheet (`DoctorEngine`).
 *
 * Aligns 1:1 with `v1_2_0_wave3_contracts.md` §1 & `v1_2_0_wave3_ui_design.md` §3:
 * - `GET /api/doctor(?refresh=1)`
 * - `POST /api/doctor/fix` (safe `["all_safe"]` + confirm-risk confirmation sheet `confirm_high_impact=true`)
 * - `GET /api/doctor/bundle?format=text` (one-tap copy redacted diagnostic bundle <=64KB)
 * - `ThemeHelper.safeShowSheet`, `MaxHeightScrollView`, `isDraggable = false`, zero bare emoji, >=44dp touch targets.
 */
object Wave3DoctorSheetHelper {

    fun show(
        activity: Activity,
        scope: CoroutineScope,
        initialRefresh: Boolean = true
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        val app = AgyChatApp.instance
        val activeHost = app.getActiveHost()
        if (activeHost == null) {
            Toast.makeText(activity, "请先连接一台电脑主机后再运行系统自检", Toast.LENGTH_SHORT).show()
            return null
        }
        val reqTag = HostTag(activeHost.id, app.currentHostEpoch())
        val dp = activity.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(activity)
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        sheet.behavior.isDraggable = false

        var closed = false
        var activeJob: Job? = null
        var bundleJob: Job? = null
        var lastReport: Wave3AndroidLogic.DoctorReport? = null
        val expandedIds = LinkedHashSet<String>()

        sheet.setOnDismissListener {
            closed = true
            activeJob?.cancel()
            activeJob = null
            bundleJob?.cancel()
            bundleJob = null
        }

        fun boxBg(fill: Int, stroke: Int = Color.TRANSPARENT, radiusDp: Float = 10f): GradientDrawable =
            GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = radiusDp * dp
                setColor(fill)
                if (stroke != Color.TRANSPARENT) {
                    setStroke((1 * dp).toInt().coerceAtLeast(1), stroke)
                }
            }

        fun rippleBg(fill: Int, stroke: Int = Color.TRANSPARENT, radiusDp: Float = 10f): RippleDrawable {
            val content = boxBg(fill, stroke, radiusDp)
            val mask = boxBg(Color.WHITE, Color.TRANSPARENT, radiusDp)
            val rc = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
            return RippleDrawable(ColorStateList.valueOf(rc), content, mask)
        }

        // --- Header ---
        val headerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, (10 * dp).toInt())
        }
        val titleCol = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        titleCol.addView(TextView(activity).apply {
            text = "系统健康自检"
            textSize = 17f
            setTypeface(null, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
        })
        titleCol.addView(TextView(activity).apply {
            text = "${activeHost.name} · 5 项核心链路体检与自愈"
            textSize = 12f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        })
        val btnRefresh = TextView(activity).apply {
            text = "重新检测"
            textSize = 12.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            val insetV = (6 * dp).toInt()
            background = InsetDrawable(rippleBg(Color.TRANSPARENT, Color.TRANSPARENT, 8f), 0, insetV, 0, insetV)
            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        val btnClose = TextView(activity).apply {
            text = "✕\uFE0E"
            textSize = 15f
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            gravity = Gravity.CENTER
            minWidth = (48 * dp).toInt()
            minHeight = (48 * dp).toInt()
            contentDescription = "关闭系统健康自检"
            background = rippleBg(Color.TRANSPARENT, Color.TRANSPARENT, 10f)
            isClickable = true
            isFocusable = true
            setOnClickListener { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
        }
        if (GlobalMoreSheetHelper.willHaveBackParent(activity, "doctor")) {
            headerRow.addView(
                ThemeHelper.createHeaderBackButton(activity) { GlobalMoreSheetHelper.navigateBack(activity) },
                LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                    marginStart = (-10 * dp).toInt()
                    marginEnd = (4 * dp).toInt()
                }
            )
        }
        headerRow.addView(titleCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        headerRow.addView(btnRefresh)
        headerRow.addView(btnClose)
        root.addView(headerRow)

        // --- Summary Banner ---
        val summaryBanner = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
        }
        val summaryIcon = ImageView(activity).apply {
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        val summarySpinner = ProgressBar(activity).apply {
            isIndeterminate = true
            visibility = View.GONE
        }
        val summaryText = TextView(activity).apply {
            text = "正在巡检 5 项核心链路…"
            textSize = 13f
            setTypeface(null, Typeface.BOLD)
            setLineSpacing(0f, 1.25f)
        }
        summaryBanner.addView(summaryIcon, LinearLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt()).apply { marginEnd = (8 * dp).toInt() })
        summaryBanner.addView(summarySpinner, LinearLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt()).apply { marginEnd = (8 * dp).toInt() })
        summaryBanner.addView(summaryText, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        root.addView(
            summaryBanner,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )

        // --- Checks Container inside MaxHeightScrollView ---
        val checksContainer = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }
        val maxScrollH = (activity.resources.displayMetrics.heightPixels * 0.56f).toInt()
        val scroll = MaxHeightScrollView(activity, maxScrollH).apply {
            isVerticalScrollBarEnabled = true
            addView(checksContainer)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        // --- Footer Action Row (48dp buttons) ---
        val footerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (12 * dp).toInt(), 0, 0)
        }
        val btnCopyBundle = MaterialButton(activity).apply {
            text = "复制脱敏诊断包"
            textSize = 13f
            minHeight = (48 * dp).toInt()
            insetTop = 0
            insetBottom = 0
            setPadding((10 * dp).toInt(), 0, (10 * dp).toInt(), 0)
            backgroundTintList = ColorStateList.valueOf(Color.parseColor(if (night) "#1E293B" else "#E8EEF6"))
            setTextColor(Color.parseColor(if (night) "#E2E8F0" else "#1E293B"))
            strokeColor = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.border_subtle))
            strokeWidth = (1 * dp).toInt().coerceAtLeast(1)
        }
        val btnFixAllSafe = MaterialButton(activity).apply {
            text = "一键自愈安全项"
            textSize = 13f
            minHeight = (48 * dp).toInt()
            insetTop = 0
            insetBottom = 0
            setPadding((10 * dp).toInt(), 0, (10 * dp).toInt(), 0)
        }
        fun styleFixAllSafeButton(enabled: Boolean) {
            btnFixAllSafe.isEnabled = enabled
            btnFixAllSafe.alpha = 1f
            if (enabled) {
                btnFixAllSafe.backgroundTintList = ColorStateList.valueOf(Color.parseColor("#2563EB"))
                btnFixAllSafe.setTextColor(Color.WHITE)
                btnFixAllSafe.strokeWidth = 0
            } else {
                btnFixAllSafe.backgroundTintList = ColorStateList.valueOf(
                    Color.parseColor(if (night) "#1E293B" else "#E2E8F0")
                )
                btnFixAllSafe.setTextColor(
                    Color.parseColor(if (night) "#94A3B8" else "#475569")
                )
                btnFixAllSafe.strokeColor = ColorStateList.valueOf(
                    ContextCompat.getColor(activity, R.color.border_subtle)
                )
                btnFixAllSafe.strokeWidth = (1 * dp).toInt().coerceAtLeast(1)
            }
        }
        styleFixAllSafeButton(false)
        footerRow.addView(btnCopyBundle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (10 * dp).toInt() })
        footerRow.addView(btnFixAllSafe, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.1f))
        root.addView(footerRow)

        fun isAlive(): Boolean =
            !closed && !activity.isFinishing && !activity.isDestroyed &&
                app.currentHostEpoch() == reqTag.epoch && app.getActiveHostId() == reqTag.hostId

        var isBusy = false
        val rowFixButtons = mutableListOf<TextView>()
        lateinit var renderReport: (Wave3AndroidLogic.DoctorReport) -> Unit
        lateinit var executeFix: (List<String>, Boolean) -> Unit

        fun setRowFixButtonsEnabled(enabled: Boolean) {
            for (btn in rowFixButtons) {
                btn.isEnabled = enabled
                btn.alpha = if (enabled) 1f else 0.5f
            }
        }

        fun renderLoading(msg: String) {
            isBusy = true
            summarySpinner.visibility = View.VISIBLE
            summaryIcon.visibility = View.GONE
            summaryText.text = msg
            summaryText.setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            summaryBanner.background = boxBg(
                ContextCompat.getColor(activity, R.color.bg_card_tool),
                ContextCompat.getColor(activity, R.color.border_subtle),
                10f
            )
            btnRefresh.isEnabled = false
            btnRefresh.alpha = 0.5f
            styleFixAllSafeButton(false)
            setRowFixButtonsEnabled(false)
        }

        fun renderError(errMsg: String) {
            isBusy = false
            summarySpinner.visibility = View.GONE
            summaryIcon.visibility = View.VISIBLE
            val failFg = Color.parseColor(if (night) "#FCA5A5" else "#B91C1C")
            val failBg = Color.parseColor(if (night) "#29EF4444" else "#FEF2F2")
            summaryIcon.setImageDrawable(FedUiHelper.buildTintedIcon(activity, R.drawable.ic_doctor_fail, failFg, 18f))
            summaryText.text = "自检请求失败：$errMsg"
            summaryText.setTextColor(failFg)
            summaryBanner.background = boxBg(failBg, Color.TRANSPARENT, 10f)
            btnRefresh.isEnabled = true
            btnRefresh.alpha = 1f
            rowFixButtons.clear()
            checksContainer.removeAllViews()
            checksContainer.addView(TextView(activity).apply {
                text = "若电脑端版本较旧尚未支持系统健康自检，请先升级电脑端 iFlyTerm，或点击「连接诊断日志」查看本地连接日志。"
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setLineSpacing(0f, 1.3f)
                setPadding((4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt())
            })
        }

        renderReport = { report ->
            isBusy = false
            lastReport = report
            summarySpinner.visibility = View.GONE
            summaryIcon.visibility = View.VISIBLE
            btnRefresh.isEnabled = true
            btnRefresh.alpha = 1f

            val (bannerIconRes, bannerFg, bannerBg) = when (report.overallStatus) {
                "error" -> Triple(
                    R.drawable.ic_doctor_fail,
                    Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"),
                    Color.parseColor(if (night) "#29EF4444" else "#FEF2F2")
                )
                "warn" -> Triple(
                    R.drawable.ic_doctor_warn,
                    Color.parseColor(if (night) "#FBBF24" else "#92400E"),
                    Color.parseColor(if (night) "#24F59E0B" else "#FFFBEB")
                )
                else -> Triple(
                    R.drawable.ic_doctor_pass,
                    Color.parseColor(if (night) "#4ADE80" else "#166534"),
                    Color.parseColor(if (night) "#2422C55E" else "#F0FDF4")
                )
            }
            summaryIcon.setImageDrawable(FedUiHelper.buildTintedIcon(activity, bannerIconRes, bannerFg, 18f))
            val durSuffix = if (report.durationMs > 0L) "（${report.durationMs}ms）" else ""
            summaryText.text = Wave3AndroidLogic.summarizeDoctorReport(report) + durSuffix
            summaryText.setTextColor(bannerFg)
            summaryBanner.background = boxBg(bannerBg, Color.TRANSPARENT, 10f)

            val safeFixCount = Wave3AndroidLogic.countSafeFixable(report)
            val hasAnyIssue = report.checks.any { it.status != "ok" }
            btnFixAllSafe.text = when {
                safeFixCount > 0 -> "一键自愈安全项（$safeFixCount）"
                hasAnyIssue -> "无安全自动修复项"
                else -> "安全项均健康"
            }
            styleFixAllSafeButton(safeFixCount > 0)

            rowFixButtons.clear()
            checksContainer.removeAllViews()
            val cardBg = ContextCompat.getColor(activity, R.color.bg_card)
            val border = ContextCompat.getColor(activity, R.color.border_subtle)
            val primaryFg = ContextCompat.getColor(activity, R.color.text_primary)
            val secFg = ContextCompat.getColor(activity, R.color.text_secondary)
            val mutedFg = ContextCompat.getColor(activity, R.color.text_muted)

            for (item in report.checks) {
                val (stIconRes, stFg) = when (item.status) {
                    "error" -> R.drawable.ic_doctor_fail to Color.parseColor(if (night) "#FCA5A5" else "#B91C1C")
                    "warn" -> R.drawable.ic_doctor_warn to Color.parseColor(if (night) "#FBBF24" else "#92400E")
                    else -> R.drawable.ic_doctor_pass to Color.parseColor(if (night) "#4ADE80" else "#166534")
                }
                val hasFixBtn = item.fixable && item.status != "ok" && item.fixActionId.isNotBlank()
                val rowCard = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    background = boxBg(cardBg, border, 10f)
                    setPadding((12 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt())
                }
                val topRow = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    minimumHeight = (56 * dp).toInt()
                    if (!hasFixBtn) {
                        background = rippleBg(Color.TRANSPARENT, Color.TRANSPARENT, 8f)
                        setPadding((2 * dp).toInt(), (4 * dp).toInt(), (2 * dp).toInt(), (4 * dp).toInt())
                    }
                    isClickable = !hasFixBtn
                    isFocusable = !hasFixBtn
                }
                val ivStatus = ImageView(activity).apply {
                    setImageDrawable(FedUiHelper.buildTintedIcon(activity, stIconRes, stFg, 20f))
                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                }
                val formattedSummary = Wave3AndroidLogic.formatDoctorSummary(item.summary, item.status)
                val textCol = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
                textCol.addView(TextView(activity).apply {
                    text = item.title.ifBlank { item.id }
                    textSize = 13.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(primaryFg)
                })
                textCol.addView(TextView(activity).apply {
                    text = formattedSummary
                    textSize = 12f
                    setTextColor(secFg)
                    maxLines = 2
                    ellipsize = TextUtils.TruncateAt.END
                    if (android.os.Build.VERSION.SDK_INT >= android.os.Build.VERSION_CODES.M) {
                        breakStrategy = android.text.Layout.BREAK_STRATEGY_SIMPLE
                        hyphenationFrequency = android.text.Layout.HYPHENATION_FREQUENCY_NONE
                    }
                    setLineSpacing(0f, 1.24f)
                    setPadding(0, (2 * dp).toInt(), 0, 0)
                })

                val detailTv = TextView(activity).apply {
                    text = item.detail.ifBlank { "无附加技术详情" }
                    textSize = 11.5f
                    typeface = Typeface.MONOSPACE
                    setTextColor(mutedFg)
                    setTextIsSelectable(true)
                    setLineSpacing(0f, 1.3f)
                    setPadding((30 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt(), (2 * dp).toInt())
                    visibility = if (expandedIds.contains(item.id)) View.VISIBLE else View.GONE
                }

                if (hasFixBtn) {
                    // Wrap [ivStatus + textCol] in a sibling horizontal toggle container (zero nested clickables)
                    val leftToggleBox = LinearLayout(activity).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_VERTICAL
                        minimumHeight = (44 * dp).toInt()
                        background = rippleBg(Color.TRANSPARENT, Color.TRANSPARENT, 8f)
                        setPadding((2 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                        contentDescription = "${item.title}，$formattedSummary，点击展开或收起技术详情"
                        setOnClickListener {
                            if (expandedIds.contains(item.id)) {
                                expandedIds.remove(item.id)
                                detailTv.visibility = View.GONE
                            } else {
                                expandedIds.add(item.id)
                                detailTv.visibility = View.VISIBLE
                            }
                        }
                    }
                    leftToggleBox.addView(
                        ivStatus,
                        LinearLayout.LayoutParams((20 * dp).toInt(), (20 * dp).toInt()).apply { marginEnd = (10 * dp).toInt() }
                    )
                    leftToggleBox.addView(
                        textCol,
                        LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
                    )
                    topRow.addView(
                        leftToggleBox,
                        LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() }
                    )

                    // Fail-closed allowlist: only explicit fixRisk == "safe" bypasses confirm dialog.
                    val isConfirm = item.fixRisk != "safe"
                    val btnFill = if (isConfirm) Color.parseColor("#B45309") else Color.parseColor("#2563EB")
                    val btnFix = TextView(activity).apply {
                        text = Wave3AndroidLogic.compactDoctorFixLabel(item.fixActionId, item.fixLabel)
                        textSize = 12f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(Color.WHITE)
                        gravity = Gravity.CENTER
                        maxLines = 1
                        ellipsize = TextUtils.TruncateAt.END
                        maxWidth = (144 * dp).toInt()
                        minHeight = (44 * dp).toInt()
                        val insetV = (5 * dp).toInt()
                        background = InsetDrawable(rippleBg(btnFill, Color.TRANSPARENT, 8f), 0, insetV, 0, insetV)
                        setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                        setOnClickListener {
                            if (isBusy) return@setOnClickListener
                            if (isConfirm) {
                                val confirmDlg = ThemeHelper.showConfirmSheet(
                                    context = activity,
                                    title = "确认执行高影响修复？",
                                    subtitle = item.title,
                                    message = "即将执行「${item.fixLabel.ifBlank { "修复操作" }}」，可能短暂重连本地守护服务（不会终止正在运行的终端）。确认继续？",
                                    positiveText = "确认执行",
                                    isDangerous = true,
                                    onPositive = { executeFix(listOf(item.fixActionId), true) }
                                )
                                GlobalMoreSheetHelper.showOverlaySheet(activity, confirmDlg)
                            } else {
                                executeFix(listOf(item.fixActionId), false)
                            }
                        }
                    }
                    rowFixButtons.add(btnFix)
                    topRow.addView(btnFix)
                } else {
                    topRow.addView(ivStatus, LinearLayout.LayoutParams((20 * dp).toInt(), (20 * dp).toInt()).apply { marginEnd = (10 * dp).toInt() })
                    topRow.addView(textCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
                    val tvToggle = TextView(activity).apply {
                        text = if (expandedIds.contains(item.id)) "收起 ▴" else "详情 ▾"
                        textSize = 11.5f
                        setTextColor(mutedFg)
                        gravity = Gravity.CENTER
                        minHeight = (44 * dp).toInt()
                        setPadding((8 * dp).toInt(), 0, (4 * dp).toInt(), 0)
                    }
                    topRow.addView(tvToggle)
                    topRow.setOnClickListener {
                        if (expandedIds.contains(item.id)) {
                            expandedIds.remove(item.id)
                            detailTv.visibility = View.GONE
                            tvToggle.text = "详情 ▾"
                        } else {
                            expandedIds.add(item.id)
                            detailTv.visibility = View.VISIBLE
                            tvToggle.text = "收起 ▴"
                        }
                    }
                }
                rowCard.addView(topRow)
                rowCard.addView(detailTv)
                checksContainer.addView(
                    rowCard,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (8 * dp).toInt()
                    }
                )
            }
        }

        fun loadDoctor(refresh: Boolean, force: Boolean = false, backgroundSwr: Boolean = false) {
            if (isBusy && !force) return
            activeJob?.cancel()
            if (backgroundSwr && lastReport != null) {
                isBusy = true
                summarySpinner.visibility = View.VISIBLE
                summaryIcon.visibility = View.GONE
                btnRefresh.isEnabled = false
                btnRefresh.alpha = 0.5f
            } else {
                renderLoading("正在巡检 5 项核心链路…")
            }
            activeJob = scope.launch {
                try {
                    val report = withContext(Dispatchers.IO) { app.api.fetchDoctorReport(refresh, reqTag) }
                    if (!isAlive()) return@launch
                    if (refresh) {
                        DoctorCacheLogic.invalidate(app.hostMetadataRamCache, reqTag.hostId)
                    }
                    DoctorCacheLogic.store(app.hostMetadataRamCache, reqTag, report)
                    renderReport(report)
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (t is HostSwitchingException || !isAlive()) return@launch
                    val prev = lastReport
                    if (backgroundSwr && prev != null) {
                        renderReport(prev)
                        Toast.makeText(activity, "后台刷新失败，当前显示缓存自检结果", Toast.LENGTH_SHORT).show()
                    } else {
                        renderError(t.message?.take(80) ?: "网络异常")
                    }
                }
            }
        }

        executeFix = { actionIds, confirmHighImpact ->
            if (!isBusy) {
                activeJob?.cancel()
                renderLoading(if (confirmHighImpact) "正在执行高影响修复…" else "正在执行安全自愈修复…")
                activeJob = scope.launch {
                    try {
                        val res = withContext(Dispatchers.IO) {
                            app.api.runDoctorFix(actionIds, confirmHighImpact, reqTag)
                        }
                        // Immediately invalidate NS_DOCTOR after fix even if sheet was dismissed mid-flight.
                        DoctorCacheLogic.invalidate(app.hostMetadataRamCache, reqTag.hostId)
                        if (!isAlive()) return@launch
                        val okCount = res.results.count { it.ok }
                        val msgSummary = res.results.joinToString("；") { it.message.ifBlank { "已执行修复" } }
                        Toast.makeText(
                            activity,
                            if (msgSummary.isNotBlank()) msgSummary.take(80) else "已完成 $okCount 项修复",
                            Toast.LENGTH_LONG
                        ).show()
                        if (res.report != null) {
                            DoctorCacheLogic.store(app.hostMetadataRamCache, reqTag, res.report)
                            renderReport(res.report)
                        } else {
                            loadDoctor(refresh = true, force = true, backgroundSwr = false)
                        }
                    } catch (e: CancellationException) {
                        throw e
                    } catch (t: Throwable) {
                        if (t is HostSwitchingException || !isAlive()) return@launch
                        Toast.makeText(activity, "修复失败：${t.message}", Toast.LENGTH_LONG).show()
                        lastReport?.let { renderReport(it) } ?: renderError(t.message ?: "修复失败")
                    }
                }
            }
        }

        btnRefresh.setOnClickListener {
            DoctorCacheLogic.invalidate(app.hostMetadataRamCache, reqTag.hostId)
            loadDoctor(refresh = true, force = true, backgroundSwr = false)
        }
        btnFixAllSafe.setOnClickListener { executeFix(listOf("all_safe"), false) }
        btnCopyBundle.setOnClickListener {
            // HARD RED-LINE: /api/doctor/bundle MUST NEVER be cached in RAM or disk.
            bundleJob?.cancel()
            btnCopyBundle.isEnabled = false
            btnCopyBundle.text = "生成中…"
            bundleJob = scope.launch {
                try {
                    val text = withContext(Dispatchers.IO) { app.api.fetchDoctorBundleText(reqTag) }
                    if (!isAlive()) return@launch
                    val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                    cm?.setPrimaryClip(ClipData.newPlainText("iflyterm_doctor_bundle", text))
                    Toast.makeText(activity, "已复制脱敏诊断报告（已隐藏敏感信息）", Toast.LENGTH_SHORT).show()
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (t !is HostSwitchingException && isAlive()) {
                        Toast.makeText(activity, "获取诊断包失败：${t.message}", Toast.LENGTH_LONG).show()
                    }
                } finally {
                    if (isAlive()) {
                        btnCopyBundle.isEnabled = true
                        btnCopyBundle.text = "复制脱敏诊断包"
                    }
                }
            }
        }

        sheet.setContentView(root)
        if (!GlobalMoreSheetHelper.pushPageAndShow(
                activity = activity,
                routeKey = "doctor",
                dialog = sheet,
                reopenSelf = { show(activity, scope, initialRefresh = false) }
            )
        ) {
            closed = true
            return null
        }

        // Pure-RAM SWR (60s TTL, zero disk persistence): render cached report immediately and refresh silently.
        val swrHit = DoctorCacheLogic.lookupSwr(app.hostMetadataRamCache, reqTag)
        if (swrHit is RamCacheLookup.Hit) {
            renderReport(swrHit.value)
            if (!swrHit.fresh || initialRefresh) {
                loadDoctor(refresh = initialRefresh, force = true, backgroundSwr = true)
            }
        } else {
            loadDoctor(refresh = initialRefresh, force = false, backgroundSwr = false)
        }
        return sheet
    }
}
