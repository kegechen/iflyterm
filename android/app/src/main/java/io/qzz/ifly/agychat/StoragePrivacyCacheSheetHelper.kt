package io.qzz.ifly.agychat

import android.app.Activity
import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.InsetDrawable
import android.graphics.drawable.RippleDrawable
import android.text.TextUtils
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.FrameLayout
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import com.google.android.material.bottomsheet.BottomSheetBehavior
import com.google.android.material.button.MaterialButton
import com.google.android.material.materialswitch.MaterialSwitch
import io.qzz.ifly.agychat.cache.CachePrivacyConfig
import io.qzz.ifly.agychat.cache.CachePrivacyMode
import io.qzz.ifly.agychat.cache.CacheStorageStats
import io.qzz.ifly.agychat.cache.CacheWipeReport
import io.qzz.ifly.agychat.data.HostStore
import java.lang.ref.WeakReference
import java.util.Locale
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Pure-JVM formatting and presentation logic for the "存储与隐私缓存" settings sheet.
 * Kept strictly free of Android framework types so it can be verified by pure-JVM unit tests.
 */
object StoragePrivacyCacheUiLogic {

    data class SegmentBarRatios(
        val previewWeight: Float,
        val snapshotWeight: Float,
        val auxWeight: Float,
        val freeWeight: Float
    )

    private const val KB = 1024L
    private const val MB = 1024L * 1024L
    private const val GB = 1024L * 1024L * 1024L
    private const val MIN_VISIBLE_SEGMENT_WEIGHT = 0.015f

    fun formatBytes(bytes: Long): String {
        val safe = bytes.coerceAtLeast(0L)
        return when {
            safe == 0L -> "0 B"
            safe < KB -> "$safe B"
            safe < MB -> String.format(Locale.US, "%.1f KB", safe.toDouble() / KB)
            safe < GB -> String.format(Locale.US, "%.1f MB", safe.toDouble() / MB)
            else -> String.format(Locale.US, "%.2f GB", safe.toDouble() / GB)
        }
    }

    fun formatBudgetBytes(bytes: Long): String {
        val safe = bytes.coerceAtLeast(0L)
        if (safe == 0L) return "0 MB"
        if (safe >= MB && safe % MB == 0L) {
            return "${safe / MB} MB"
        }
        return formatBytes(safe)
    }

    fun formatMoreMenuSummary(
        effectiveMode: CachePrivacyMode,
        activeHostNoLocalCache: Boolean,
        totalDiskBytes: Long?
    ): String {
        return when (effectiveMode) {
            CachePrivacyMode.DISABLED -> "已关闭"
            CachePrivacyMode.MEMORY_ONLY -> "仅内存模式"
            CachePrivacyMode.ENCRYPTED_DISK -> {
                if (activeHostNoLocalCache) {
                    "当前主机已禁用"
                } else if (totalDiskBytes == null) {
                    "已开启"
                } else if (totalDiskBytes <= 0L) {
                    "已开启 · 0 B"
                } else {
                    "加密缓存 · ${formatBytes(totalDiskBytes)}"
                }
            }
        }
    }

    fun formatUsageHeaderValue(stats: CacheStorageStats): String {
        return when (stats.effectiveMode) {
            CachePrivacyMode.ENCRYPTED_DISK -> {
                "${formatBytes(stats.totalDiskBytes)} / ${formatBudgetBytes(stats.effectiveBudgetBytes)}"
            }
            CachePrivacyMode.MEMORY_ONLY -> {
                "${formatBytes(stats.totalDiskBytes)} / 0 MB"
            }
            CachePrivacyMode.DISABLED -> {
                "${formatBytes(stats.totalDiskBytes)} / 0 MB"
            }
        }
    }

    fun shouldShowQuotaSection(configuredMode: CachePrivacyMode): Boolean =
        configuredMode == CachePrivacyMode.ENCRYPTED_DISK

    fun isQuotaInteractionEnabled(
        configuredMode: CachePrivacyMode,
        effectiveMode: CachePrivacyMode,
        busy: Boolean
    ): Boolean = !busy &&
        configuredMode == CachePrivacyMode.ENCRYPTED_DISK &&
        effectiveMode == CachePrivacyMode.ENCRYPTED_DISK

    fun shouldToastModeDowngradeWipe(
        previousMode: CachePrivacyMode,
        newMode: CachePrivacyMode,
        report: CacheWipeReport?
    ): Boolean {
        return previousMode == CachePrivacyMode.ENCRYPTED_DISK &&
            newMode != CachePrivacyMode.ENCRYPTED_DISK &&
            (report?.freedDiskBytes ?: 0L) > 0L
    }

    fun formatDegradedBannerText(reason: String): String {
        val clean = reason.trim()
        return if (clean.isNotEmpty()) {
            "检测到系统加密密钥库异常（$clean），已自动降级为「仅内存缓存」模式，绝不写入明文到本地磁盘。"
        } else {
            "检测到系统加密密钥库异常，已自动降级为「仅内存缓存」模式，绝不写入明文到本地磁盘。"
        }
    }

    fun formatHostPrivacySubtitle(
        hostName: String,
        modeDisplayName: String,
        noLocalCache: Boolean
    ): String {
        val safeName = hostName.trim().ifBlank { "未命名主机" }
        val status = if (noLocalCache) "已禁用本地缓存" else modeDisplayName.trim().ifBlank { "允许加密缓存" }
        return "$safeName · $status"
    }

    fun computeBarSegments(stats: CacheStorageStats): SegmentBarRatios {
        val preview = stats.previewTotalBytes.coerceAtLeast(0L)
        val snapshot = stats.snapshotBytes.coerceAtLeast(0L)
        val aux = stats.auxiliaryTempBytes.coerceAtLeast(0L)
        val totalUsed = preview + snapshot + aux
        if (totalUsed <= 0L) {
            return SegmentBarRatios(0f, 0f, 0f, 1f)
        }
        val denom = maxOf(stats.effectiveBudgetBytes.coerceAtLeast(0L), totalUsed).coerceAtLeast(1L)
        var wPreview = if (preview > 0L) {
            (preview.toDouble() / denom.toDouble()).toFloat().coerceAtLeast(MIN_VISIBLE_SEGMENT_WEIGHT)
        } else 0f
        var wSnapshot = if (snapshot > 0L) {
            (snapshot.toDouble() / denom.toDouble()).toFloat().coerceAtLeast(MIN_VISIBLE_SEGMENT_WEIGHT)
        } else 0f
        var wAux = if (aux > 0L) {
            (aux.toDouble() / denom.toDouble()).toFloat().coerceAtLeast(MIN_VISIBLE_SEGMENT_WEIGHT)
        } else 0f

        val usedSum = wPreview + wSnapshot + wAux
        if (usedSum > 1f) {
            val scale = 1f / usedSum
            wPreview *= scale
            wSnapshot *= scale
            wAux *= scale
        }
        val free = (1f - (wPreview + wSnapshot + wAux)).coerceAtLeast(0f)
        return SegmentBarRatios(
            previewWeight = wPreview,
            snapshotWeight = wSnapshot,
            auxWeight = wAux,
            freeWeight = free
        )
    }
}

/**
 * BottomSheet UI for "存储与隐私缓存" settings, aligned with UI/UX spec v1.0 & architecture v3.0:
 * - Mounted under "更多 -> 文件与下载 -> 存储与隐私缓存" via MenuBackStack (`storage_privacy_cache`)
 * - Privacy pledge banner + Keystore degradation amber alert (when degraded to MEMORY_ONLY)
 * - 3-mode radio selector (ENCRYPTED_DISK / MEMORY_ONLY / DISABLED) + 50/150/300 MB quota selector
 * - Real-time 3-segment disk usage visualization & breakdown (excluding Download/iFlyTerm/)
 * - Current host quick clear + Crypto-Shredding wipe-all with `showOverlaySheet` secondary confirm
 * - Per-host `noLocalCache` toggles bidirectionally synced with `MainActivity.showHostEditorSheet`
 */
object StoragePrivacyCacheSheetHelper {

    const val ROUTE_KEY = "storage_privacy_cache"
    const val MENU_TITLE = "存储与隐私缓存"

    private val ioExec = Executors.newSingleThreadExecutor { r ->
        Thread(r, "cache-privacy-ui").apply { isDaemon = true }
    }

    @Volatile
    private var lastKnownTotalDiskBytes: Long? = null

    private fun resolveApp(context: Context): AgyChatApp =
        context.applicationContext as? AgyChatApp ?: AgyChatApp.instance

    /**
     * Synchronous summary string for the "更多" menu row, backed by the latest observed disk usage
     * so returning from this settings sheet reflects changes immediately without blocking UI.
     */
    fun getMoreMenuSummary(context: Context): String {
        val app = resolveApp(context)
        val effectiveMode = app.cachePrivacyConfig.getEffectiveMode()
        val activeHostNoCache = app.getActiveHost()?.noLocalCache == true
        return StoragePrivacyCacheUiLogic.formatMoreMenuSummary(
            effectiveMode = effectiveMode,
            activeHostNoLocalCache = activeHostNoCache,
            totalDiskBytes = lastKnownTotalDiskBytes
        )
    }

    /**
     * Refreshes the "更多" menu right-side summary badge asynchronously on a background thread
     * and updates [valueView] in-place if the sheet is still attached.
     */
    fun refreshMoreMenuSummaryAsync(activity: Activity, valueView: TextView) {
        val app = resolveApp(activity)
        val viewRef = WeakReference(valueView)
        val actRef = WeakReference(activity)
        ioExec.execute {
            val stats = runCatching { app.collectCacheStorageStats() }.getOrNull() ?: return@execute
            lastKnownTotalDiskBytes = stats.totalDiskBytes
            val activeHostNoCache = app.getActiveHost()?.noLocalCache == true
            val summary = StoragePrivacyCacheUiLogic.formatMoreMenuSummary(
                effectiveMode = stats.effectiveMode,
                activeHostNoLocalCache = activeHostNoCache,
                totalDiskBytes = stats.totalDiskBytes
            )
            val act = actRef.get() ?: return@execute
            if (act.isFinishing || act.isDestroyed) return@execute
            act.runOnUiThread {
                val tv = viewRef.get() ?: return@runOnUiThread
                if (tv.isAttachedToWindow && !act.isFinishing && !act.isDestroyed) {
                    tv.text = summary
                }
            }
        }
    }

    fun show(activity: Activity) {
        if (activity.isFinishing || activity.isDestroyed) return
        val app = resolveApp(activity)
        val dp = activity.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(activity)
        val showBack = GlobalMoreSheetHelper.willHaveBackParent(activity, ROUTE_KEY)

        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        // Configure behavior directly without overwriting ThemeHelper.createStyledSheet's OnShowListener.
        sheet.behavior.apply {
            isFitToContents = true
            skipCollapsed = true
            isDraggable = false
            state = BottomSheetBehavior.STATE_EXPANDED
        }

        root.addView(
            ThemeHelper.createSheetHeader(
                context = activity,
                title = MENU_TITLE,
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(activity) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
            )
        )

        val sheetAlive = AtomicBoolean(true)
        val operationInFlight = AtomicBoolean(false)
        var currentStats: CacheStorageStats? = null

        val body = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }

        // --- 1. Restraint privacy pledge banner (WCAG AA: Light 10.17:1 / Dark 12.63:1) ---
        val pledgeFg = Color.parseColor(if (night) "#DBEAFE" else "#1E3A8A")
        val pledgeBg = Color.parseColor(if (night) "#172554" else "#EFF6FF")
        val pledgeBorder = Color.parseColor(if (night) "#1E3A8A" else "#BFDBFE")
        val pledgeBanner = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.TOP
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 10f * dp
                setColor(pledgeBg)
                setStroke(maxOf(1, (1 * dp).toInt()), pledgeBorder)
            }
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
        }
        pledgeBanner.addView(
            ImageView(activity).apply {
                setImageResource(R.drawable.ic_fed_lock)
                imageTintList = ColorStateList.valueOf(pledgeFg)
                scaleType = ImageView.ScaleType.FIT_CENTER
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            },
            LinearLayout.LayoutParams((16 * dp).toInt(), (16 * dp).toInt()).apply {
                topMargin = (2 * dp).toInt()
                marginEnd = (8 * dp).toInt()
            }
        )
        pledgeBanner.addView(
            TextView(activity).apply {
                text = "所有缓存均在手机端 AES-256-GCM 加密存储，永不上传服务器或中转；会话列表不做本地缓存。"
                textSize = 12f
                setTextColor(pledgeFg)
                setLineSpacing(0f, 1.3f)
            },
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        body.addView(
            pledgeBanner,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // --- 1b. Optional Keystore degradation amber banner ---
        val amberFg = ContextCompat.getColor(activity, R.color.fed_amber_text)
        val amberBg = ContextCompat.getColor(activity, R.color.fed_amber_bg)
        val amberBorder = ContextCompat.getColor(activity, R.color.fed_amber_border)
        val tvDegradedText = TextView(activity).apply {
            textSize = 12f
            setTextColor(amberFg)
            setLineSpacing(0f, 1.3f)
        }
        val degradedBanner = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.TOP
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 10f * dp
                setColor(amberBg)
                setStroke(maxOf(1, (1 * dp).toInt()), amberBorder)
            }
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            visibility = View.GONE
        }
        degradedBanner.addView(
            ImageView(activity).apply {
                setImageResource(R.drawable.ic_fed_warn)
                imageTintList = ColorStateList.valueOf(amberFg)
                scaleType = ImageView.ScaleType.FIT_CENTER
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            },
            LinearLayout.LayoutParams((16 * dp).toInt(), (16 * dp).toInt()).apply {
                topMargin = (2 * dp).toInt()
                marginEnd = (8 * dp).toInt()
            }
        )
        degradedBanner.addView(
            tvDegradedText,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        body.addView(
            degradedBanner,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (8 * dp).toInt()
            }
        )

        // --- 2. Cache privacy mode 3-way selector + disk quota ---
        body.addView(createSectionLabel(activity, "缓存模式与上限", topMarginDp = 12f))
        val modeCard = createGroupCard(activity)

        data class ModeRowViews(
            val mode: CachePrivacyMode,
            val row: LinearLayout,
            val tvTitle: TextView,
            val radioOuter: FrameLayout,
            val radioInner: View
        )

        val modeRows = mutableListOf<ModeRowViews>()

        val quotaSection = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding((14 * dp).toInt(), (2 * dp).toInt(), (14 * dp).toInt(), (12 * dp).toInt())
        }
        val quotaButtonsRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }

        data class QuotaTierButton(
            val bytes: Long,
            val view: TextView,
            val label: String,
            val a11yLabel: String
        )

        val quotaButtons = mutableListOf<QuotaTierButton>()
        val tvQuotaClampHint = TextView(activity).apply {
            textSize = 11.5f
            fontFeatureSettings = "tnum"
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            setPadding(0, (6 * dp).toInt(), 0, 0)
            visibility = View.GONE
        }
        val tvQuotaNote = TextView(activity).apply {
            text = "按 2:1 分配常用预览与大媒体双桶，超限按最近最少使用自动回收"
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            setLineSpacing(0f, 1.25f)
            setPadding(0, (6 * dp).toInt(), 0, 0)
        }

        val quotaTiers = listOf(
            Triple(CachePrivacyConfig.QUOTA_50_MB, "50 MB", "50 MB 容量上限"),
            Triple(CachePrivacyConfig.QUOTA_150_MB, "150 MB\n推荐", "150 MB（推荐）容量上限"),
            Triple(CachePrivacyConfig.QUOTA_300_MB, "300 MB", "300 MB 容量上限")
        )

        lateinit var refreshStatsAsync: () -> Unit
        lateinit var renderState: () -> Unit

        quotaTiers.forEachIndexed { idx, (tierBytes, label, a11y) ->
            val btn = TextView(activity).apply {
                text = label
                textSize = 12f
                fontFeatureSettings = "tnum"
                gravity = Gravity.CENTER
                maxLines = 2
                setLineSpacing(0f, 1.05f)
                minimumHeight = (44 * dp).toInt()
                isClickable = true
                isFocusable = true
                contentDescription = a11y
            }
            quotaButtons.add(QuotaTierButton(tierBytes, btn, label, a11y))
            quotaButtonsRow.addView(
                btn,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    if (idx > 0) marginStart = (8 * dp).toInt()
                }
            )
        }
        quotaSection.addView(quotaButtonsRow)
        quotaSection.addView(tvQuotaClampHint)
        quotaSection.addView(tvQuotaNote)

        val modeDefs = listOf(
            Triple(
                CachePrivacyMode.ENCRYPTED_DISK,
                "本地加密缓存（推荐）",
                "预览秒开 · 默认 150 MB 上限，媒体 7 天 / 常用文本自动过期"
            ),
            Triple(
                CachePrivacyMode.MEMORY_ONLY,
                "仅内存缓存（退出即清）",
                "零磁盘写入（24 MB 内存），切换此档将立即擦除现有磁盘缓存"
            ),
            Triple(
                CachePrivacyMode.DISABLED,
                "完全关闭",
                "零磁盘零内存缓存，每次预览均直接向电脑拉取"
            )
        )

        val selectableRippleRes = resolveSelectableItemBackground(activity)

        modeDefs.forEachIndexed { idx, (mode, title, subtitle) ->
            if (idx > 0) {
                modeCard.addView(createDivider(activity))
            }
            val row = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                minimumHeight = (56 * dp).toInt()
                if (selectableRippleRes != 0) setBackgroundResource(selectableRippleRes)
                setPadding((14 * dp).toInt(), (11 * dp).toInt(), (14 * dp).toInt(), (11 * dp).toInt())
                isClickable = true
                isFocusable = true
            }
            val textCol = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
            }
            val tvTitle = TextView(activity).apply {
                text = title
                textSize = 14f
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            }
            val tvSub = TextView(activity).apply {
                text = subtitle
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setLineSpacing(0f, 1.25f)
                setPadding(0, (3 * dp).toInt(), 0, 0)
            }
            textCol.addView(tvTitle)
            textCol.addView(tvSub)
            row.addView(
                textCol,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = (12 * dp).toInt()
                }
            )

            val radioOuterSize = (20 * dp).toInt()
            val radioInnerSize = (10 * dp).toInt()
            val radioInner = View(activity)
            val radioOuter = FrameLayout(activity).apply {
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                addView(
                    radioInner,
                    FrameLayout.LayoutParams(radioInnerSize, radioInnerSize).apply {
                        gravity = Gravity.CENTER
                    }
                )
            }
            row.addView(radioOuter, LinearLayout.LayoutParams(radioOuterSize, radioOuterSize))
            modeRows.add(ModeRowViews(mode, row, tvTitle, radioOuter, radioInner))
            modeCard.addView(row)

            if (mode == CachePrivacyMode.ENCRYPTED_DISK) {
                modeCard.addView(quotaSection)
            }
        }
        body.addView(modeCard)

        // --- 3. Real-time storage usage card + dual clean actions ---
        body.addView(createSectionLabel(activity, "本地存储占用与清理", topMarginDp = 14f))
        val usageCard = createGroupCard(activity)
        val usageInner = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding((14 * dp).toInt(), (13 * dp).toInt(), (14 * dp).toInt(), (13 * dp).toInt())
        }

        val usageHeaderRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val tvUsageTitle = TextView(activity).apply {
            text = "本地加密占用"
            textSize = 14f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
        }
        val tvUsageTotal = TextView(activity).apply {
            text = "统计中…"
            textSize = 13f
            fontFeatureSettings = "tnum"
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        usageHeaderRow.addView(tvUsageTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
            marginEnd = (8 * dp).toInt()
        })
        usageHeaderRow.addView(tvUsageTotal)
        usageInner.addView(usageHeaderRow)

        // 3-segment capsule progress bar (8dp height, 2dp gap between non-zero segments)
        val segPreviewColor = Color.parseColor(if (night) "#60A5FA" else "#2563EB")
        val segSnapshotColor = Color.parseColor(if (night) "#A5B4FC" else "#6366F1")
        val segAuxColor = Color.parseColor(if (night) "#94A3B8" else "#64748B")
        val trackBgColor = Color.parseColor(if (night) "#273142" else "#E2E8F0")

        val progressBarContainer = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 4f * dp
                setColor(trackBgColor)
            }
            clipToOutline = true
        }
        val segPreviewView = View(activity)
        val segGap1 = View(activity)
        val segSnapshotView = View(activity)
        val segGap2 = View(activity)
        val segAuxView = View(activity)
        val segFreeView = View(activity)
        progressBarContainer.addView(segPreviewView)
        progressBarContainer.addView(segGap1)
        progressBarContainer.addView(segSnapshotView)
        progressBarContainer.addView(segGap2)
        progressBarContainer.addView(segAuxView)
        progressBarContainer.addView(segFreeView)

        usageInner.addView(
            progressBarContainer,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (8 * dp).toInt()).apply {
                topMargin = (10 * dp).toInt()
                bottomMargin = (10 * dp).toInt()
            }
        )

        // 3-row breakdown (+ compact sub-line splitting hot preview vs large media/PDF)
        val (rowPreview, tvPreviewVal) = createBreakdownRow(activity, segPreviewColor, "文件预览与媒体")
        val tvPreviewSubDetail = TextView(activity).apply {
            textSize = 11f
            fontFeatureSettings = "tnum"
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            setPadding((16 * dp).toInt(), (1 * dp).toInt(), 0, (4 * dp).toInt())
        }
        val (rowSnapshot, tvSnapshotVal) = createBreakdownRow(activity, segSnapshotColor, "会话与圆桌快照")
        val (rowAux, tvAuxVal) = createBreakdownRow(activity, segAuxColor, "音效与临时文件")
        val tvMemoryNote = TextView(activity).apply {
            textSize = 11.5f
            fontFeatureSettings = "tnum"
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            setPadding(0, (6 * dp).toInt(), 0, 0)
            visibility = View.GONE
        }

        usageInner.addView(rowPreview)
        usageInner.addView(tvPreviewSubDetail)
        usageInner.addView(rowSnapshot)
        usageInner.addView(rowAux)
        usageInner.addView(tvMemoryNote)

        // Dual clean action buttons (44dp touch area via InsetDrawable set BEFORE setPadding)
        val actionsRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val btnClearCurrentHost = createPillActionButton(
            context = activity,
            text = "清空当前主机",
            fgColor = Color.parseColor(if (night) "#CBD5E1" else "#475569"),
            bgColor = Color.parseColor(if (night) "#1E293B" else "#F1F5F9"),
            borderColor = Color.parseColor(if (night) "#334155" else "#CBD5E1"),
            rippleColor = Color.parseColor(if (night) "#33CBD5E1" else "#22475569")
        )
        val btnWipeAll = createPillActionButton(
            context = activity,
            text = "一键清空全部",
            fgColor = Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"),
            bgColor = Color.parseColor(if (night) "#3B1519" else "#FEF2F2"),
            borderColor = Color.parseColor(if (night) "#7F1D1D" else "#FECACA"),
            rippleColor = Color.parseColor(if (night) "#33FCA5A5" else "#24B91C1C")
        )
        val clearCurrentLp = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
            marginEnd = (10 * dp).toInt()
        }
        val wipeAllLp = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.15f)
        actionsRow.addView(btnClearCurrentHost, clearCurrentLp)
        actionsRow.addView(btnWipeAll, wipeAllLp)
        usageInner.addView(
            actionsRow,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (10 * dp).toInt()
            }
        )

        usageInner.addView(
            TextView(activity).apply {
                text = "采用密钥销毁与文件擦除，不会删除你在系统 Download/iFlyTerm/ 目录中主动保存的下载文件。"
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                setLineSpacing(0f, 1.25f)
                setPadding(0, (8 * dp).toInt(), 0, 0)
            }
        )

        usageCard.addView(usageInner)
        body.addView(usageCard)

        // --- 4. Per-host privacy toggles (active host + other paired hosts, synced with HostProfile.noLocalCache) ---
        val tvHostsSectionLabel = createSectionLabel(activity, "单主机隐私策略", topMarginDp = 14f)
        val hostsCard = createGroupCard(activity)
        val hostsContainer = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }
        hostsCard.addView(hostsContainer)
        body.addView(tvHostsSectionLabel)
        body.addView(hostsCard)

        fun renderHostsSection() {
            hostsContainer.removeAllViews()
            val allHosts = HostStore.listHosts()
            val activeHostId = app.getActiveHostId()
            if (allHosts.isEmpty()) {
                tvHostsSectionLabel.visibility = View.GONE
                hostsCard.visibility = View.GONE
                return
            }
            tvHostsSectionLabel.visibility = View.VISIBLE
            hostsCard.visibility = View.VISIBLE

            val orderedHosts = buildList {
                allHosts.firstOrNull { it.id == activeHostId }?.let { add(it) }
                allHosts.filter { it.id != activeHostId }.forEach { add(it) }
            }

            orderedHosts.forEachIndexed { index, host ->
                if (index > 0) {
                    hostsContainer.addView(createDivider(activity))
                }
                val isActive = host.id == activeHostId
                val rowTitle = if (isActive) "当前主机禁用本地缓存" else host.name
                val rowSubLine1 = if (isActive) {
                    StoragePrivacyCacheUiLogic.formatHostPrivacySubtitle(
                        hostName = host.name,
                        modeDisplayName = host.mode.displayName,
                        noLocalCache = host.noLocalCache
                    )
                } else {
                    if (host.noLocalCache) "隐私主机 · 已禁用本地缓存" else "${host.mode.displayName} · 遵循全局缓存策略"
                }
                val rowSubLine2 = if (isActive) {
                    "仅对这台电脑生效：预览与快照绝不落盘，切机即清内存"
                } else ""

                val row = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    minimumHeight = (56 * dp).toInt()
                    if (selectableRippleRes != 0) setBackgroundResource(selectableRippleRes)
                    setPadding((14 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                }
                val col = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
                col.addView(TextView(activity).apply {
                    text = rowTitle
                    textSize = 14f
                    setTypeface(typeface, if (isActive) Typeface.BOLD else Typeface.NORMAL)
                    setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                })
                col.addView(TextView(activity).apply {
                    text = rowSubLine1
                    textSize = 11.5f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                    setPadding(0, (2 * dp).toInt(), 0, 0)
                })
                if (rowSubLine2.isNotBlank()) {
                    col.addView(TextView(activity).apply {
                        text = rowSubLine2
                        textSize = 11.5f
                        setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                        setLineSpacing(0f, 1.22f)
                        setPadding(0, (2 * dp).toInt(), 0, 0)
                    })
                }
                row.addView(
                    col,
                    LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                        marginEnd = (10 * dp).toInt()
                    }
                )

                var suppressEvent = false
                val sw = MaterialSwitch(activity).apply {
                    isChecked = host.noLocalCache
                    isFocusable = false
                    contentDescription = "$rowTitle，${if (host.noLocalCache) "已开启" else "已关闭"}"
                }
                sw.setOnCheckedChangeListener { _, checked ->
                    if (suppressEvent) return@setOnCheckedChangeListener
                    if (!operationInFlight.compareAndSet(false, true)) {
                        suppressEvent = true
                        sw.isChecked = !checked
                        suppressEvent = false
                        return@setOnCheckedChangeListener
                    }
                    sw.isEnabled = false
                    app.setHostNoLocalCacheAsync(host.id, checked) { applied ->
                        activity.runOnUiThread {
                            operationInFlight.set(false)
                            if (!sheetAlive.get() || !sheet.isShowing || activity.isFinishing || activity.isDestroyed) {
                                return@runOnUiThread
                            }
                            sw.isEnabled = true
                            suppressEvent = true
                            sw.isChecked = applied
                            suppressEvent = false
                            val msg = if (applied) {
                                if (isActive) "已停用并清理该主机本地缓存" else "已停用并清理「${host.name}」的本地缓存"
                            } else {
                                if (isActive) "已允许当前主机使用本地缓存" else "已允许「${host.name}」使用本地缓存"
                            }
                            Toast.makeText(activity, msg, Toast.LENGTH_SHORT).show()
                            renderHostsSection()
                            refreshStatsAsync()
                        }
                    }
                }
                row.setOnClickListener {
                    if (sw.isEnabled && !operationInFlight.get()) {
                        sw.toggle()
                    }
                }
                row.addView(sw)
                hostsContainer.addView(row)
            }
        }

        renderState = {
            val cfg = app.cachePrivacyConfig
            val stats = currentStats
            val configuredMode = stats?.configuredMode ?: cfg.getConfiguredMode()
            val effectiveMode = stats?.effectiveMode ?: cfg.getEffectiveMode()
            val configuredQuota = stats?.configuredQuotaBytes ?: cfg.getConfiguredQuotaBytes()
            val degraded = stats?.degradedToMemoryOnly ?: cfg.isDegradedToMemoryOnly()
            val degradedReason = stats?.degradedReason ?: cfg.getDegradedReason()
            val busy = operationInFlight.get()

            // Keystore degraded amber banner
            if (degraded) {
                tvDegradedText.text = StoragePrivacyCacheUiLogic.formatDegradedBannerText(degradedReason)
                degradedBanner.visibility = View.VISIBLE
            } else {
                degradedBanner.visibility = View.GONE
            }

            // 3-mode radio visual states
            val accentBlue = ContextCompat.getColor(activity, R.color.accent_blue)
            val accentBlueText = ContextCompat.getColor(activity, R.color.accent_blue_text)
            val textPrimary = ContextCompat.getColor(activity, R.color.text_primary)
            val selectedRing = if (night) Color.parseColor("#60A5FA") else accentBlue
            val unselectedRing = Color.parseColor(if (night) "#94A3B8" else "#64748B")
            for (mr in modeRows) {
                val selected = mr.mode == configuredMode
                mr.tvTitle.setTextColor(if (selected) accentBlueText else textPrimary)
                mr.tvTitle.setTypeface(null, if (selected) Typeface.BOLD else Typeface.NORMAL)
                mr.radioOuter.background = GradientDrawable().apply {
                    shape = GradientDrawable.OVAL
                    setColor(Color.TRANSPARENT)
                    setStroke((2 * dp).toInt().coerceAtLeast(2), if (selected) selectedRing else unselectedRing)
                }
                mr.radioInner.visibility = if (selected) View.VISIBLE else View.GONE
                mr.radioInner.background = GradientDrawable().apply {
                    shape = GradientDrawable.OVAL
                    setColor(selectedRing)
                }
                mr.row.isEnabled = !busy
                mr.row.contentDescription = "${mr.tvTitle.text}，${if (selected) "已选中" else "未选中"}"
            }

            // Quota pills visibility & interactive state
            val showQuota = StoragePrivacyCacheUiLogic.shouldShowQuotaSection(configuredMode)
            val quotaEnabled = StoragePrivacyCacheUiLogic.isQuotaInteractionEnabled(configuredMode, effectiveMode, busy)
            quotaSection.visibility = if (showQuota) View.VISIBLE else View.GONE
            quotaSection.alpha = if (quotaEnabled) 1f else 0.45f

            val selBg = Color.parseColor("#2563EB")
            val selFg = Color.WHITE
            val unselBg = Color.parseColor(if (night) "#1F2736" else "#EEF2F7")
            val unselFg = Color.parseColor(if (night) "#94A3B8" else "#475569")
            val rippleSel = Color.parseColor("#33FFFFFF")
            val rippleUnsel = Color.parseColor(if (night) "#2660A5FA" else "#202563EB")

            for (qb in quotaButtons) {
                val isSelected = qb.bytes == configuredQuota
                applyPillDrawableWithPadding(
                    view = qb.view,
                    dp = dp,
                    bgColor = if (isSelected) selBg else unselBg,
                    borderColor = Color.TRANSPARENT,
                    rippleColor = if (isSelected) rippleSel else rippleUnsel,
                    cornerDp = 9f,
                    insetVDp = 2f,
                    padHDp = 6f,
                    padVDp = 6f
                )
                qb.view.setTextColor(if (isSelected) selFg else unselFg)
                qb.view.setTypeface(null, if (isSelected) Typeface.BOLD else Typeface.NORMAL)
                qb.view.isEnabled = quotaEnabled
                qb.view.isClickable = quotaEnabled
                qb.view.contentDescription = "${qb.a11yLabel}，${if (isSelected) "已选中" else "未选中"}"
            }

            if (stats != null && showQuota && stats.isClampedByDeviceSpace) {
                tvQuotaClampHint.text = "当前设备实际生效上限：${StoragePrivacyCacheUiLogic.formatBudgetBytes(stats.effectiveBudgetBytes)}（不超过系统剩余空间 5%）"
                tvQuotaClampHint.visibility = View.VISIBLE
            } else {
                tvQuotaClampHint.visibility = View.GONE
            }

            // Storage stats overview & 3-segment capsule bar
            if (stats != null) {
                tvUsageTotal.text = StoragePrivacyCacheUiLogic.formatUsageHeaderValue(stats)
                tvPreviewVal.text = StoragePrivacyCacheUiLogic.formatBytes(stats.previewTotalBytes)
                tvPreviewSubDetail.text = "常用预览 ${StoragePrivacyCacheUiLogic.formatBytes(stats.hotPreviewBucketBytes)} · 大媒体/PDF ${StoragePrivacyCacheUiLogic.formatBytes(stats.largeMediaBucketBytes)}"
                tvSnapshotVal.text = StoragePrivacyCacheUiLogic.formatBytes(stats.snapshotBytes)
                tvAuxVal.text = StoragePrivacyCacheUiLogic.formatBytes(stats.auxiliaryTempBytes)

                if (effectiveMode == CachePrivacyMode.MEMORY_ONLY || stats.memoryRamBytes > 0L) {
                    val ramCap = StoragePrivacyCacheUiLogic.formatBudgetBytes(CachePrivacyConfig.MEMORY_ONLY_RAM_LIMIT_BYTES)
                    tvMemoryNote.text = "当前内存缓存：${StoragePrivacyCacheUiLogic.formatBytes(stats.memoryRamBytes)} / $ramCap（退出即清，不落盘）"
                    tvMemoryNote.visibility = View.VISIBLE
                } else {
                    tvMemoryNote.visibility = View.GONE
                }

                val ratios = StoragePrivacyCacheUiLogic.computeBarSegments(stats)
                val gapPx = (2 * dp).toInt()
                val hasPreview = ratios.previewWeight > 0f
                val hasSnapshot = ratios.snapshotWeight > 0f
                val hasAux = ratios.auxWeight > 0f

                val segGapColor = ContextCompat.getColor(activity, R.color.bg_card)
                segPreviewView.setBackgroundColor(segPreviewColor)
                segSnapshotView.setBackgroundColor(segSnapshotColor)
                segAuxView.setBackgroundColor(segAuxColor)
                segGap1.setBackgroundColor(segGapColor)
                segGap2.setBackgroundColor(segGapColor)
                segFreeView.setBackgroundColor(Color.TRANSPARENT)

                segPreviewView.visibility = if (hasPreview) View.VISIBLE else View.GONE
                segPreviewView.layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.MATCH_PARENT, ratios.previewWeight)

                segGap1.visibility = if (hasPreview && (hasSnapshot || hasAux)) View.VISIBLE else View.GONE
                segGap1.layoutParams = LinearLayout.LayoutParams(gapPx, ViewGroup.LayoutParams.MATCH_PARENT)

                segSnapshotView.visibility = if (hasSnapshot) View.VISIBLE else View.GONE
                segSnapshotView.layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.MATCH_PARENT, ratios.snapshotWeight)

                segGap2.visibility = if (hasSnapshot && hasAux) View.VISIBLE else View.GONE
                segGap2.layoutParams = LinearLayout.LayoutParams(gapPx, ViewGroup.LayoutParams.MATCH_PARENT)

                segAuxView.visibility = if (hasAux) View.VISIBLE else View.GONE
                segAuxView.layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.MATCH_PARENT, ratios.auxWeight)

                segFreeView.visibility = if (ratios.freeWeight > 0f) View.VISIBLE else View.GONE
                segFreeView.layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.MATCH_PARENT, ratios.freeWeight)
            } else {
                tvUsageTotal.text = "统计中…"
                tvPreviewVal.text = "—"
                tvPreviewSubDetail.text = "常用预览 — · 大媒体/PDF —"
                tvSnapshotVal.text = "—"
                tvAuxVal.text = "—"
            }

            val activeHost = app.getActiveHost()
            btnClearCurrentHost.visibility = if (activeHost != null) View.VISIBLE else View.GONE
            btnClearCurrentHost.isEnabled = !busy && activeHost != null
            btnClearCurrentHost.alpha = if (btnClearCurrentHost.isEnabled) 1f else 0.5f
            btnWipeAll.isEnabled = !busy
            btnWipeAll.alpha = if (btnWipeAll.isEnabled) 1f else 0.5f
        }

        refreshStatsAsync = {
            ioExec.execute {
                val stats = runCatching { app.collectCacheStorageStats() }.getOrNull()
                if (stats != null) {
                    lastKnownTotalDiskBytes = stats.totalDiskBytes
                }
                activity.runOnUiThread {
                    if (!sheetAlive.get() || !sheet.isShowing || activity.isFinishing || activity.isDestroyed) {
                        return@runOnUiThread
                    }
                    if (stats != null) {
                        currentStats = stats
                    }
                    renderState()
                }
            }
        }

        // Wire mode clicks
        for (mr in modeRows) {
            mr.row.setOnClickListener {
                val prevMode = app.cachePrivacyConfig.getConfiguredMode()
                if (mr.mode == prevMode) return@setOnClickListener
                if (!operationInFlight.compareAndSet(false, true)) return@setOnClickListener
                renderState()
                app.setCachePrivacyModeAsync(mr.mode) { report ->
                    activity.runOnUiThread {
                        operationInFlight.set(false)
                        if (!sheetAlive.get() || !sheet.isShowing || activity.isFinishing || activity.isDestroyed) {
                            return@runOnUiThread
                        }
                        if (StoragePrivacyCacheUiLogic.shouldToastModeDowngradeWipe(prevMode, mr.mode, report)) {
                            Toast.makeText(activity, "已切换模式并擦除本地磁盘缓存", Toast.LENGTH_SHORT).show()
                        }
                        refreshStatsAsync()
                    }
                }
            }
        }

        // Wire quota clicks
        for (qb in quotaButtons) {
            qb.view.setOnClickListener {
                val cfg = app.cachePrivacyConfig
                if (!StoragePrivacyCacheUiLogic.isQuotaInteractionEnabled(
                        cfg.getConfiguredMode(),
                        cfg.getEffectiveMode(),
                        operationInFlight.get()
                    )
                ) return@setOnClickListener
                if (cfg.getConfiguredQuotaBytes() == qb.bytes) return@setOnClickListener
                app.setCacheQuotaBytes(qb.bytes)
                refreshStatsAsync()
            }
        }

        // Wire "清空当前主机"
        btnClearCurrentHost.setOnClickListener {
            val host = app.getActiveHost() ?: return@setOnClickListener
            if (!operationInFlight.compareAndSet(false, true)) return@setOnClickListener
            renderState()
            app.clearHostLocalCachesAsync(host.id) {
                activity.runOnUiThread {
                    operationInFlight.set(false)
                    if (!sheetAlive.get() || !sheet.isShowing || activity.isFinishing || activity.isDestroyed) {
                        return@runOnUiThread
                    }
                    Toast.makeText(activity, "已清理主机「${host.name}」的本地缓存", Toast.LENGTH_SHORT).show()
                    refreshStatsAsync()
                }
            }
        }

        // Wire "一键清空全部" -> showOverlaySheet Crypto-Shredding confirmation
        btnWipeAll.setOnClickListener {
            if (operationInFlight.get()) return@setOnClickListener
            showCryptoShredConfirmOverlay(
                activity = activity,
                app = app,
                onWipeCompleted = {
                    if (sheetAlive.get() && sheet.isShowing && !activity.isFinishing && !activity.isDestroyed) {
                        lastKnownTotalDiskBytes = 0L
                        Toast.makeText(activity, "已完成加密擦除", Toast.LENGTH_SHORT).show()
                        refreshStatsAsync()
                    }
                }
            )
        }

        val maxH = (activity.resources.displayMetrics.heightPixels * 0.78f).toInt()
        val scroll = MaxHeightScrollView(activity, maxH).apply {
            isVerticalScrollBarEnabled = false
            addView(body)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        ThemeHelper.applyBottomSheetInsets(root, scrollView = scroll)

        renderHostsSection()
        renderState()

        sheet.setContentView(root)
        val switchListener = object : HostSwitchListener {
            override fun onHostSwitched(newHostId: String, newEpoch: Long) {
                activity.runOnUiThread {
                    if (sheetAlive.get() && sheet.isShowing && !activity.isFinishing && !activity.isDestroyed) {
                        if (!operationInFlight.get()) {
                            renderHostsSection()
                        }
                        refreshStatsAsync()
                    }
                }
            }
        }
        val owner = activity as? LifecycleOwner
        val observer = owner?.let {
            object : DefaultLifecycleObserver {
                override fun onDestroy(owner: LifecycleOwner) {
                    if (sheet.isShowing) runCatching { sheet.dismiss() }
                }
            }
        }
        val cleanup = {
            sheetAlive.set(false)
            app.removeHostSwitchListener(switchListener)
            if (owner != null && observer != null) {
                owner.lifecycle.removeObserver(observer)
            }
        }
        app.addHostSwitchListener(switchListener)
        if (owner != null && observer != null) {
            owner.lifecycle.addObserver(observer)
        }
        sheet.setOnDismissListener { cleanup() }

        val shown = GlobalMoreSheetHelper.pushPageAndShow(
            activity = activity,
            routeKey = ROUTE_KEY,
            dialog = sheet,
            reopenSelf = { show(activity) },
            canDismissOnBack = { !operationInFlight.get() }
        )
        if (shown) {
            refreshStatsAsync()
        } else {
            cleanup()
        }
    }

    /**
     * Secondary Crypto-Shredding confirmation overlay via `GlobalMoreSheetHelper.showOverlaySheet`.
     * Pressing Back, Cancel, or tapping scrim dismisses ONLY this overlay without closing the
     * underlying "存储与隐私缓存" settings sheet.
     */
    private fun showCryptoShredConfirmOverlay(
        activity: Activity,
        app: AgyChatApp,
        onWipeCompleted: () -> Unit
    ) {
        if (activity.isFinishing || activity.isDestroyed) return
        val dp = activity.resources.displayMetrics.density
        val (overlay, root) = ThemeHelper.createStyledSheet(activity)
        overlay.behavior.apply {
            isFitToContents = true
            skipCollapsed = true
            isDraggable = false
            state = BottomSheetBehavior.STATE_EXPANDED
        }

        root.addView(
            ThemeHelper.createSheetHeader(
                context = activity,
                title = "确认加密擦除全部本地缓存？"
            )
        )

        root.addView(
            TextView(activity).apply {
                text = "将立即销毁本地加密密钥并清除全部预览缓存、会话快照与临时文件（耗时 <10ms），下次查看自动重新拉取。"
                textSize = 13.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setLineSpacing(0f, 1.35f)
                setPadding(0, (2 * dp).toInt(), 0, (10 * dp).toInt())
            }
        )

        // Green reassurance callout explicitly guaranteeing Download/iFlyTerm/ safety
        val greenFg = ContextCompat.getColor(activity, R.color.fed_green_text)
        val greenBg = ContextCompat.getColor(activity, R.color.fed_green_bg)
        val greenBorder = ContextCompat.getColor(activity, R.color.fed_green_border)
        val safeBox = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.TOP
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 10f * dp
                setColor(greenBg)
                setStroke(maxOf(1, (1 * dp).toInt()), greenBorder)
            }
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
        }
        safeBox.addView(
            ImageView(activity).apply {
                setImageResource(R.drawable.ic_fed_shield)
                imageTintList = ColorStateList.valueOf(greenFg)
                scaleType = ImageView.ScaleType.FIT_CENTER
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            },
            LinearLayout.LayoutParams((16 * dp).toInt(), (16 * dp).toInt()).apply {
                topMargin = (2 * dp).toInt()
                marginEnd = (8 * dp).toInt()
            }
        )
        safeBox.addView(
            TextView(activity).apply {
                text = "不会删除你在系统 Download/iFlyTerm/ 目录中主动保存的下载文件。"
                textSize = 12.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(greenFg)
                setLineSpacing(0f, 1.3f)
            },
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        root.addView(
            safeBox,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (14 * dp).toInt()
            }
        )

        val wiping = AtomicBoolean(false)
        val btnRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val btnHeight = (48 * dp).toInt()

        lateinit var btnConfirm: MaterialButton
        val btnCancel = MaterialButton(
            activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "取消"
            textSize = 14f
            insetTop = 0
            insetBottom = 0
            minimumHeight = btnHeight
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            setOnClickListener {
                if (!wiping.get() && overlay.isShowing) {
                    runCatching { overlay.dismiss() }
                }
            }
        }
        btnConfirm = MaterialButton(activity).apply {
            text = "确认擦除"
            textSize = 14f
            insetTop = 0
            insetBottom = 0
            minimumHeight = btnHeight
            backgroundTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.danger_fill))
            setTextColor(Color.WHITE)
            setOnClickListener {
                if (!wiping.compareAndSet(false, true)) return@setOnClickListener
                isEnabled = false
                btnCancel.isEnabled = false
                text = "正在擦除…"
                overlay.setCancelable(false)
                overlay.setCanceledOnTouchOutside(false)

                app.wipeAllLocalCachesAsync("manual_wipe") { _ ->
                    activity.runOnUiThread {
                        wiping.set(false)
                        if (overlay.isShowing) runCatching { overlay.dismiss() }
                        onWipeCompleted()
                    }
                }
            }
        }
        btnRow.addView(
            btnCancel,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (10 * dp).toInt() }
        )
        btnRow.addView(
            btnConfirm,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        root.addView(btnRow)

        overlay.setContentView(root)
        GlobalMoreSheetHelper.showOverlaySheet(
            activity = activity,
            dialog = overlay,
            canDismissOnBack = { !wiping.get() }
        )
    }

    private fun createSectionLabel(context: Context, label: String, topMarginDp: Float): TextView {
        val dp = context.resources.displayMetrics.density
        return TextView(context).apply {
            text = label
            textSize = 12f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            setPadding((4 * dp).toInt(), (topMarginDp * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt())
        }
    }

    private fun createGroupCard(context: Context): LinearLayout {
        return LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_settings_group)
            clipToOutline = true
        }
    }

    private fun createDivider(context: Context): View {
        val dp = context.resources.displayMetrics.density
        return View(context).apply {
            setBackgroundColor(ContextCompat.getColor(context, R.color.border_subtle))
            layoutParams = LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                maxOf(1, (0.6f * dp).toInt())
            ).apply {
                marginStart = (14 * dp).toInt()
            }
        }
    }

    private fun createBreakdownRow(
        context: Context,
        dotColor: Int,
        label: String
    ): Pair<LinearLayout, TextView> {
        val dp = context.resources.displayMetrics.density
        val row = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (3 * dp).toInt(), 0, (3 * dp).toInt())
        }
        val dot = View(context).apply {
            background = GradientDrawable().apply {
                shape = GradientDrawable.OVAL
                setColor(dotColor)
            }
        }
        row.addView(
            dot,
            LinearLayout.LayoutParams((8 * dp).toInt(), (8 * dp).toInt()).apply {
                marginEnd = (8 * dp).toInt()
            }
        )
        row.addView(
            TextView(context).apply {
                text = label
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
            },
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (8 * dp).toInt()
            }
        )
        val tvVal = TextView(context).apply {
            text = "—"
            textSize = 12.5f
            fontFeatureSettings = "tnum"
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
            maxLines = 1
        }
        row.addView(tvVal)
        return row to tvVal
    }

    private fun createPillActionButton(
        context: Context,
        text: String,
        fgColor: Int,
        bgColor: Int,
        borderColor: Int,
        rippleColor: Int
    ): TextView {
        val dp = context.resources.displayMetrics.density
        return TextView(context).apply {
            this.text = text
            textSize = 13f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(fgColor)
            gravity = Gravity.CENTER
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            minimumHeight = (44 * dp).toInt()
            isClickable = true
            isFocusable = true
            applyPillDrawableWithPadding(
                view = this,
                dp = dp,
                bgColor = bgColor,
                borderColor = borderColor,
                rippleColor = rippleColor,
                cornerDp = 10f,
                insetVDp = 2f,
                padHDp = 10f,
                padVDp = 9f
            )
        }
    }

    /**
     * Applies a masked RippleDrawable wrapped in InsetDrawable and sets view padding AFTERWARD
     * so `setBackground` never clobbers padding and 44dp+ touch height is preserved.
     */
    private fun applyPillDrawableWithPadding(
        view: View,
        dp: Float,
        bgColor: Int,
        borderColor: Int,
        rippleColor: Int,
        cornerDp: Float,
        insetVDp: Float,
        padHDp: Float,
        padVDp: Float
    ) {
        val content = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = cornerDp * dp
            setColor(bgColor)
            if (borderColor != Color.TRANSPARENT) {
                setStroke(maxOf(1, (1 * dp).toInt()), borderColor)
            }
        }
        val mask = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = cornerDp * dp
            setColor(Color.WHITE)
        }
        val ripple = RippleDrawable(ColorStateList.valueOf(rippleColor), content, mask)
        val insetV = (insetVDp * dp).toInt()
        view.background = InsetDrawable(ripple, 0, insetV, 0, insetV)
        view.setPadding(
            (padHDp * dp).toInt(),
            (padVDp * dp).toInt(),
            (padHDp * dp).toInt(),
            (padVDp * dp).toInt()
        )
    }

    private fun resolveSelectableItemBackground(context: Context): Int {
        val outVal = TypedValue()
        return if (context.theme.resolveAttribute(android.R.attr.selectableItemBackground, outVal, true)) {
            outVal.resourceId
        } else {
            0
        }
    }
}
