package io.qzz.ifly.agychat

import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.text.SpannableStringBuilder
import android.text.Spanned
import android.text.TextUtils
import android.text.style.ForegroundColorSpan
import android.text.style.StyleSpan
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import com.google.android.material.bottomsheet.BottomSheetBehavior
import com.google.android.material.button.MaterialButton
import io.qzz.ifly.agychat.cache.CacheLookupResult
import io.qzz.ifly.agychat.cache.CacheVariant
import io.qzz.ifly.agychat.cache.ContentCategory
import io.qzz.ifly.agychat.cache.HostMetadataRamCache
import io.qzz.ifly.agychat.cache.LocalContentCache
import io.qzz.ifly.agychat.cache.RamCacheLookup
import io.qzz.ifly.agychat.data.AgyBgTask
import io.qzz.ifly.agychat.data.AgyContextStats
import io.qzz.ifly.agychat.data.AgySessionEntry
import io.qzz.ifly.agychat.data.AgyTaskSummary
import io.qzz.ifly.agychat.data.AgyTimerSummary
import io.qzz.ifly.agychat.data.ExternalBuildStatus
import io.qzz.ifly.agychat.data.MonitorPayload
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.text.SimpleDateFormat
import java.util.Locale
import java.util.TimeZone

/**
 * Pure-JVM pagination helpers for MonitorSheetHelper (sessions & background tasks lazy loading).
 * Matches server GET /api/agy/monitor contract (default 5, step +10, hard cap 200).
 */
object MonitorPaginationLogic {
    const val DEFAULT_LIMIT = 5
    const val PAGE_STEP = 10
    const val MAX_LIMIT = 200

    fun nextLimit(currentLimit: Int): Int {
        val base = currentLimit.coerceAtLeast(DEFAULT_LIMIT)
        return (base + PAGE_STEP).coerceAtMost(MAX_LIMIT)
    }

    /**
     * Guards against double-tap re-entrancy or redundant requests once MAX_LIMIT is already shown.
     */
    fun canRequestLoadMore(
        hasMore: Boolean,
        isLoadingAny: Boolean,
        currentLimit: Int,
        shown: Int
    ): Boolean {
        if (!hasMore || isLoadingAny) return false
        val next = nextLimit(currentLimit)
        return !(next == currentLimit && shown >= MAX_LIMIT)
    }

    fun remainingCount(total: Int, shown: Int): Int {
        val cappedTotal = minOf(total.coerceAtLeast(0), MAX_LIMIT)
        val safeShown = shown.coerceAtLeast(0)
        return (cappedTotal - safeShown).coerceAtLeast(1)
    }

    fun formatLoadMoreSessionsLabel(total: Int, shown: Int, isLoading: Boolean): String {
        if (isLoading) return "加载中…"
        return "加载更多历史会话（还有 ${remainingCount(total, shown)} 条）"
    }

    fun formatLoadMoreTasksLabel(total: Int, shown: Int, isLoading: Boolean): String {
        if (isLoading) return "加载中…"
        return "加载更多历史任务（还有 ${remainingCount(total, shown)} 条）"
    }

    /**
     * Concise progress subtitle when completed history is partially displayed.
     * Returns empty string for legacy servers that omit history totals or when all history is visible.
     */
    fun formatHistoryProgressHint(total: Int, shown: Int, hasMore: Boolean): String {
        val safeTotal = total.coerceAtLeast(0)
        val safeShown = shown.coerceAtLeast(0)
        if (safeTotal <= 0) return ""
        if (!hasMore && safeShown >= safeTotal) return ""
        return "已完成（已显示 $safeShown / 共 $safeTotal）"
    }
}

/**
 * Pure-JVM RAM SWR helper for `/api/agy/monitor` (15s fresh TTL, zero disk persistence) and
 * background task `.log` reconciliation against [LocalContentCache] (60s [ContentCategory.ACTIVE_TEXT]).
 */
internal object MonitorCacheLogic {
    const val SWR_STALE_WINDOW_MS: Long = 5L * 60_000L

    fun buildCacheKey(
        conversationId: String,
        rootConversationId: String,
        wtPid: Long,
        subagentHistoryLimit: Int,
        taskHistoryLimit: Int
    ): String {
        return "monitor|${conversationId.trim()}|${rootConversationId.trim()}|$wtPid|$subagentHistoryLimit|$taskHistoryLimit"
    }

    fun lookupSwr(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag,
        conversationId: String,
        rootConversationId: String,
        wtPid: Long,
        subagentHistoryLimit: Int,
        taskHistoryLimit: Int
    ): RamCacheLookup<MonitorPayload> {
        return ramCache.get(
            hostTag = hostTag,
            key = buildCacheKey(conversationId, rootConversationId, wtPid, subagentHistoryLimit, taskHistoryLimit),
            namespace = HostMetadataRamCache.NS_MONITOR,
            allowStale = true
        )
    }

    fun store(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag,
        conversationId: String,
        rootConversationId: String,
        wtPid: Long,
        subagentHistoryLimit: Int,
        taskHistoryLimit: Int,
        payload: MonitorPayload
    ): Boolean {
        val estBytes = (1024L + (payload.sessions.size + payload.tasks.size) * 256L).coerceAtLeast(1024L)
        return ramCache.put(
            hostTag = hostTag,
            key = buildCacheKey(conversationId, rootConversationId, wtPid, subagentHistoryLimit, taskHistoryLimit),
            value = payload,
            ttlMs = HostMetadataRamCache.TTL_MONITOR_MS,
            namespace = HostMetadataRamCache.NS_MONITOR,
            estimatedBytes = estBytes,
            staleWindowMs = SWR_STALE_WINDOW_MS
        )
    }

    fun invalidateHost(ramCache: HostMetadataRamCache, hostId: String): Int {
        return ramCache.invalidateNamespace(hostId, HostMetadataRamCache.NS_MONITOR)
    }

    /**
     * Reconciles a background task `.log` entry in [LocalContentCache] before opening preview:
     * - Completed tasks (or unchanged byte length) keep their 60s `ACTIVE_TEXT` cache for instant open + SWR.
     * - Actively running tasks whose `logBytes` grew beyond the cached size evict stale bytes immediately.
     * Returns `true` if a stale cached log entry was evicted.
     */
    fun reconcileTaskLogCache(
        contentCache: LocalContentCache,
        hostTag: HostTag,
        logPath: String,
        logBytes: Long,
        isRunning: Boolean
    ): Boolean {
        if (logPath.isBlank()) return false
        val hit = contentCache.lookup(
            hostTag = hostTag,
            remotePath = logPath,
            variant = CacheVariant.ORIG,
            categoryOverride = ContentCategory.ACTIVE_TEXT
        )
        if (isRunning && logBytes > 0L && hit is CacheLookupResult.Hit && hit.entry.plainSize != logBytes) {
            return contentCache.evictAllVariants(hostTag, logPath) > 0
        }
        return false
    }
}

object MonitorSheetHelper {

    const val TAB_SESSIONS = 0
    const val TAB_TASKS = 1
    const val TAB_CONTEXT = 2

    fun formatTokens(n: Int): String {
        return when {
            n >= 1_000_000 -> String.format(Locale.US, "%.2fM", n / 1_000_000.0)
            n >= 1_000 -> String.format(Locale.US, "%.1fK", n / 1_000.0)
            else -> "$n"
        }
    }

    /**
     * 4-tier terminal-aligned context usage color:
     * green (<50%) -> yellow (50-69%) -> deep yellow/orange (70-84%) -> red (>=85%).
     */
    fun resolveContextColor(context: Context, pct: Double): Int {
        val v = if (pct.isFinite()) pct.coerceIn(0.0, 100.0) else 0.0
        return when {
            v >= 85.0 -> ContextCompat.getColor(context, R.color.status_red_text)
            v >= 70.0 -> ContextCompat.getColor(context, R.color.status_orange_text)
            v >= 50.0 -> ContextCompat.getColor(context, R.color.status_amber_text)
            else -> ContextCompat.getColor(context, R.color.status_green_text)
        }
    }

    fun buildStyledSubtitle(context: Context, rawText: String, ctx: AgyContextStats?): CharSequence {
        if (ctx == null || ctx.contextUsed <= 0 || ctx.contextLimit <= 0) return rawText
        val start = rawText.indexOf("Ctx ")
        if (start < 0) return rawText
        val sep = rawText.indexOf(" · ", start)
        val end = if (sep > start) sep else rawText.length
        val color = resolveContextColor(context, ctx.contextPercent)
        return SpannableStringBuilder(rawText).apply {
            setSpan(ForegroundColorSpan(color), start, end, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
            setSpan(StyleSpan(Typeface.BOLD), start, end, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
        }
    }

    fun formatCompactSubtitleTelemetry(
        ctx: AgyContextStats?,
        runningTasks: Int,
        runningSubagents: Int = 0,
        includeCtx: Boolean = true
    ): String {
        val parts = mutableListOf<String>()
        if (includeCtx && ctx != null && ctx.contextUsed > 0 && ctx.contextLimit > 0) {
            val pct = String.format(Locale.US, "%.0f%%", ctx.contextPercent.coerceIn(0.0, 100.0))
            parts.add("Ctx $pct")
        }
        if (runningSubagents > 0) {
            parts.add("${runningSubagents}个子Agent")
        }
        if (runningTasks > 0) {
            parts.add("${runningTasks}个后台任务")
        }
        return parts.joinToString(" · ")
    }

    internal fun showLifecycleBoundSheet(
        context: Context,
        dialog: com.google.android.material.bottomsheet.BottomSheetDialog,
        root: View
    ) {
        val act = context as? Activity
        if (act != null && (act.isFinishing || act.isDestroyed)) return
        val app = AgyChatApp.instance
        dialog.setContentView(root)
        dialog.behavior.state = BottomSheetBehavior.STATE_EXPANDED
        dialog.behavior.skipCollapsed = true
        val switchListener = object : HostSwitchListener {
            override fun onHostSwitched(newHostId: String, newEpoch: Long) {
                if (dialog.isShowing) runCatching { dialog.dismiss() }
            }
        }
        app.addHostSwitchListener(switchListener)
        val owner = context as? LifecycleOwner
        if (owner != null) {
            val observer = object : DefaultLifecycleObserver {
                override fun onDestroy(owner: LifecycleOwner) {
                    if (dialog.isShowing) runCatching { dialog.dismiss() }
                }
            }
            owner.lifecycle.addObserver(observer)
            dialog.setOnDismissListener {
                app.removeHostSwitchListener(switchListener)
                owner.lifecycle.removeObserver(observer)
            }
        } else {
            dialog.setOnDismissListener {
                app.removeHostSwitchListener(switchListener)
            }
        }
        ThemeHelper.safeShowSheet(context, dialog)
    }

    private fun formatTimerLeadText(isCron: Boolean, countdown: String): String {
        if (isCron) return "周期 $countdown"
        return if (countdown == "即将触发" || countdown == "定时") countdown else "剩余 $countdown"
    }

    fun showActiveTasksSheet(
        context: Context,
        tasks: List<AgyTaskSummary>,
        onOpenMonitorTasks: (() -> Unit)? = null
    ) {
        if (tasks.isEmpty()) return
        val dp = context.resources.displayMetrics.density
        val (dialog, root) = ThemeHelper.createStyledSheet(context)
        val nowMs = System.currentTimeMillis()

        root.addView(TextView(context).apply {
            text = "活跃后台任务 (${tasks.size})"
            textSize = 16f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
            setPadding(0, 0, 0, (10 * dp).toInt())
        })

        val listBody = LinearLayout(context).apply { orientation = LinearLayout.VERTICAL }
        for (tk in tasks) {
            val (icon, label) = UiFormatHelper.taskKindIconAndLabel(tk.kind, tk.label)
            val elapsed = UiFormatHelper.formatTaskElapsed(tk.startedAt, nowMs)
            val item = LinearLayout(context).apply {
                orientation = LinearLayout.VERTICAL
                setBackgroundResource(R.drawable.bg_option_normal)
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            }
            val head = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            head.addView(TextView(context).apply {
                text = if (icon.isNotEmpty()) "$icon $label" else label
                textSize = 12.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(context, R.color.accent_blue))
            }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            if (elapsed.isNotBlank()) {
                head.addView(TextView(context).apply {
                    text = "已运行 $elapsed"
                    textSize = 12f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(context, R.color.accent_blue))
                })
            }
            item.addView(head)

            val primaryDesc = tk.description.ifBlank { tk.taskId }
            item.addView(TextView(context).apply {
                text = primaryDesc
                textSize = 13.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                setPadding(0, (4 * dp).toInt(), 0, 0)
            })
            if (tk.stage.isNotBlank() && tk.stage != primaryDesc) {
                item.addView(TextView(context).apply {
                    text = tk.stage
                    textSize = 12f
                    setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                    setPadding(0, (3 * dp).toInt(), 0, 0)
                })
            }
            val metaParts = mutableListOf<String>()
            if (tk.taskId.isNotBlank()) metaParts.add(tk.taskId)
            val startedMs = UiFormatHelper.parseIsoUtcMillis(tk.startedAt)
            if (startedMs != null) metaParts.add("启动于 ${UiFormatHelper.formatBubbleTime(startedMs, nowMs)}")
            if (tk.logBytes > 0L) metaParts.add("日志 ${formatBytes(tk.logBytes)}")
            if (metaParts.isNotEmpty()) {
                item.addView(TextView(context).apply {
                    text = metaParts.joinToString(" · ")
                    textSize = 11.5f
                    setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                    setPadding(0, (4 * dp).toInt(), 0, 0)
                })
            }
            listBody.addView(
                item,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (8 * dp).toInt()
                }
            )
        }
        val maxH = (context.resources.displayMetrics.heightPixels * 0.52f).toInt()
        root.addView(MaxHeightScrollView(context, maxH).apply {
            addView(listBody, ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        })

        if (onOpenMonitorTasks != null) {
            root.addView(MaterialButton(context, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
                text = "在监控面板查看任务与日志"
                textSize = 13f
                setOnClickListener {
                    dialog.dismiss()
                    onOpenMonitorTasks()
                }
            }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (6 * dp).toInt()
            })
        }

        showLifecycleBoundSheet(context, dialog, root)
    }

    fun showActiveTimersSheet(
        context: Context,
        timers: List<AgyTimerSummary>,
        onOpenMonitorTasks: (() -> Unit)? = null
    ) {
        if (timers.isEmpty()) return
        val dp = context.resources.displayMetrics.density
        val (dialog, root) = ThemeHelper.createStyledSheet(context)
        val nowMs = System.currentTimeMillis()

        root.addView(TextView(context).apply {
            text = "活跃定时任务 (${timers.size})"
            textSize = 16f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
            setPadding(0, 0, 0, (10 * dp).toInt())
        })

        val listBody = LinearLayout(context).apply { orientation = LinearLayout.VERTICAL }
        for (tm in timers) {
            val isCron = tm.cronExpression.isNotBlank()
            val cd = UiFormatHelper.formatTimerCountdown(tm, nowMs)
            val tag = when {
                tm.isDaemon -> "常驻"
                isCron -> "循环"
                else -> "一次性"
            }
            val item = LinearLayout(context).apply {
                orientation = LinearLayout.VERTICAL
                setBackgroundResource(R.drawable.bg_option_normal)
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            }
            val head = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            head.addView(TextView(context).apply {
                text = formatTimerLeadText(isCron, cd)
                textSize = 12.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(context, R.color.status_indigo))
            }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            head.addView(TextView(context).apply {
                text = tag
                textSize = 11f
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            })
            item.addView(head)

            item.addView(TextView(context).apply {
                text = tm.description.ifBlank { tm.taskId }
                textSize = 13f
                setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                setPadding(0, (4 * dp).toInt(), 0, 0)
            })
            val metaParts = mutableListOf<String>()
            val startedMs = UiFormatHelper.parseIsoUtcMillis(tm.startedAt)
            if (startedMs != null) metaParts.add("创建于 ${UiFormatHelper.formatBubbleTime(startedMs, nowMs)}")
            val condLabel = UiFormatHelper.formatTimerConditionLabel(tm.timerCondition)
            if (condLabel.isNotBlank()) metaParts.add(condLabel)
            if (metaParts.isNotEmpty()) {
                item.addView(TextView(context).apply {
                    text = metaParts.joinToString(" · ")
                    textSize = 11.5f
                    setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                    setPadding(0, (4 * dp).toInt(), 0, 0)
                })
            }
            listBody.addView(
                item,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (8 * dp).toInt()
                }
            )
        }
        val maxH = (context.resources.displayMetrics.heightPixels * 0.52f).toInt()
        root.addView(MaxHeightScrollView(context, maxH).apply {
            addView(listBody, ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        })

        if (onOpenMonitorTasks != null) {
            root.addView(MaterialButton(context, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
                text = "在监控面板查看任务详情"
                textSize = 13f
                setOnClickListener {
                    dialog.dismiss()
                    onOpenMonitorTasks()
                }
            }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (6 * dp).toInt()
            })
        }

        showLifecycleBoundSheet(context, dialog, root)
    }

    fun show(
        context: Context,
        scope: CoroutineScope,
        conversationId: String = "",
        rootConversationId: String = "",
        wtPid: Long = 0L,
        initialContext: AgyContextStats? = null,
        initialTab: Int = -1,
        onSelectSession: ((AgySessionEntry) -> Unit)? = null
    ) {
        val dp = context.resources.displayMetrics.density
        val app = AgyChatApp.instance
        val openedHostId = app.getActiveHostId()
        val openedEpoch = app.currentHostEpoch()
        val openedHostTag = HostTag(openedHostId, openedEpoch)
        val (dialog, root) = ThemeHelper.createStyledSheet(context)

        val hasSessionContext = conversationId.isNotBlank() || rootConversationId.isNotBlank() || wtPid > 0L
        var activeTab = when {
            !hasSessionContext -> TAB_TASKS
            initialTab in TAB_SESSIONS..TAB_CONTEXT -> initialTab
            else -> TAB_SESSIONS
        }

        // Header row
        val hostActivity = context as? Activity
        val header = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        if (hostActivity != null && GlobalMoreSheetHelper.willHaveBackParent(hostActivity, "monitor")) {
            header.addView(
                ThemeHelper.createHeaderBackButton(hostActivity) {
                    GlobalMoreSheetHelper.navigateBack(hostActivity)
                },
                LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                    marginStart = (-10 * dp).toInt()
                    marginEnd = (4 * dp).toInt()
                }
            )
        }
        val tvTitle = TextView(context).apply {
            text = if (hasSessionContext) "会话与任务监控" else "本机与远端构建监控"
            textSize = 16.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
        }
        val btnRefresh = MaterialButton(
            context,
            null,
            com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "刷新"
            textSize = 12f
            minWidth = 0
            minimumWidth = 0
            insetTop = 0
            insetBottom = 0
            setPadding((12 * dp).toInt(), (4 * dp).toInt(), (12 * dp).toInt(), (4 * dp).toInt())
        }
        header.addView(tvTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        header.addView(btnRefresh, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, (34 * dp).toInt()))
        if (hostActivity != null) {
            header.addView(
                ThemeHelper.createHeaderCloseButton(hostActivity) {
                    GlobalMoreSheetHelper.dismissAllMenuSheets(hostActivity)
                },
                LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                    marginStart = (4 * dp).toInt()
                    marginEnd = (-10 * dp).toInt()
                }
            )
        }
        root.addView(header)

        val tvStatus = TextView(context).apply {
            text = "正在拉取实时状态..."
            textSize = 12f
            setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            setPadding(0, (4 * dp).toInt(), 0, (8 * dp).toInt())
        }
        root.addView(tvStatus)

        // 3-Tab sliding segmented switcher + 1:1 horizontal swipe pager (when inside a session)
        val maxH = (context.resources.displayMetrics.heightPixels * 0.68f).toInt()
        var tabBar: SlidingSegmentedTabBar? = null
        var tabPager: SwipeableTabPager? = null
        val sessionsBody = LinearLayout(context).apply { orientation = LinearLayout.VERTICAL }
        val tasksBody = LinearLayout(context).apply { orientation = LinearLayout.VERTICAL }
        val contextBody = LinearLayout(context).apply { orientation = LinearLayout.VERTICAL }

        if (hasSessionContext) {
            val segmentedBar = SlidingSegmentedTabBar(
                context = context,
                items = listOf(
                    SlidingSegmentedTabBar.TabItem("会话"),
                    SlidingSegmentedTabBar.TabItem("任务"),
                    SlidingSegmentedTabBar.TabItem("上下文")
                ),
                initialIndex = activeTab
            )
            tabBar = segmentedBar
            root.addView(
                segmentedBar,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (10 * dp).toInt()
                }
            )

            val pageViews = listOf(sessionsBody, tasksBody, contextBody).map { body ->
                MaxHeightScrollView(context, maxH).apply {
                    isFillViewport = false
                    addView(body, ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
                }
            }
            val pager = SwipeableTabPager(
                context = context,
                pages = pageViews,
                initialPage = activeTab,
                uniformHeight = true
            )
            pager.attachTabBar(segmentedBar)
            tabPager = pager
            root.addView(
                pager,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
        } else {
            val singleScroll = MaxHeightScrollView(context, maxH).apply {
                isFillViewport = false
                addView(tasksBody, ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            }
            root.addView(
                singleScroll,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
        }

        var latestPayload: MonitorPayload? = null
        var lastRbuildLoaded = false
        var isLoadingBuilds = false
        var subagentHistoryLimit = MonitorPaginationLogic.DEFAULT_LIMIT
        var taskHistoryLimit = MonitorPaginationLogic.DEFAULT_LIMIT
        var isLoadingMoreSessions = false
        var isLoadingMoreTasks = false
        var reqSerial = 0
        var fetchJob: Job? = null

        fun updateTabStyles() {
            val bar = tabBar ?: return
            val p = latestPayload
            val sessCount = p?.sessions?.size ?: 0
            val runningTasks = (p?.tasks?.count { it.status == "running" } ?: 0) + (p?.localBuilds?.size ?: 0)
            val ctxPct = p?.context?.let {
                if (it.contextUsed > 0 && it.contextLimit > 0) {
                    " ${String.format(Locale.US, "%.0f%%", it.contextPercent.coerceIn(0.0, 100.0))}"
                } else ""
            }.orEmpty()

            bar.updateTabTitle(TAB_SESSIONS, if (sessCount > 1) "会话 ($sessCount)" else "会话")
            bar.updateTabTitle(TAB_TASKS, if (runningTasks > 0) "任务 ($runningTasks)" else "任务")
            bar.updateTabTitle(TAB_CONTEXT, "上下文$ctxPct")
        }

        lateinit var loadData: (Boolean, String?, Int?) -> Unit
        lateinit var renderCurrentTab: () -> Unit

        fun requestLoadMoreSessions() {
            val current = latestPayload ?: return
            if (!MonitorPaginationLogic.canRequestLoadMore(
                    hasMore = current.subagentsHistoryHasMore,
                    isLoadingAny = isLoadingMoreSessions || isLoadingMoreTasks,
                    currentLimit = subagentHistoryLimit,
                    shown = current.subagentsHistoryShown
                )
            ) return
            val prevLimit = subagentHistoryLimit
            subagentHistoryLimit = MonitorPaginationLogic.nextLimit(prevLimit)
            isLoadingMoreSessions = true
            renderCurrentTab()
            loadData(false, "sessions", prevLimit)
        }

        fun requestLoadMoreTasks() {
            val current = latestPayload ?: return
            if (!MonitorPaginationLogic.canRequestLoadMore(
                    hasMore = current.tasksHistoryHasMore,
                    isLoadingAny = isLoadingMoreSessions || isLoadingMoreTasks,
                    currentLimit = taskHistoryLimit,
                    shown = current.tasksHistoryShown
                )
            ) return
            val prevLimit = taskHistoryLimit
            taskHistoryLimit = MonitorPaginationLogic.nextLimit(prevLimit)
            isLoadingMoreTasks = true
            renderCurrentTab()
            loadData(false, "tasks", prevLimit)
        }

        fun addLoadingHint(container: LinearLayout) {
            container.addView(TextView(context).apply {
                text = "正在加载实时数据..."
                textSize = 13f
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                setPadding((4 * dp).toInt(), (12 * dp).toInt(), (4 * dp).toInt(), (12 * dp).toInt())
            })
        }

        renderCurrentTab = {
            updateTabStyles()
            sessionsBody.removeAllViews()
            tasksBody.removeAllViews()
            contextBody.removeAllViews()
            val payload = latestPayload
            if (payload == null) {
                if (hasSessionContext) {
                    addLoadingHint(sessionsBody)
                    addLoadingHint(tasksBody)
                    if (initialContext != null && initialContext.contextUsed > 0) {
                        renderContextTab(context, contextBody, initialContext, conversationId, rootConversationId, emptyList())
                    } else {
                        addLoadingHint(contextBody)
                    }
                } else {
                    addLoadingHint(tasksBody)
                }
            } else {
                val onOpenLog: (AgyBgTask) -> Unit = { task ->
                    if (task.logPath.isBlank()) {
                        Toast.makeText(context, "该任务暂无日志文件", Toast.LENGTH_SHORT).show()
                    } else if (app.currentHostEpoch() == openedEpoch && app.getActiveHostId() == openedHostId) {
                        MonitorCacheLogic.reconcileTaskLogCache(
                            contentCache = app.localContentCache,
                            hostTag = openedHostTag,
                            logPath = task.logPath,
                            logBytes = task.logBytes,
                            isRunning = task.status == "running"
                        )
                        context.startActivity(
                            Intent(context, FilePreviewActivity::class.java).apply {
                                putExtra(FilePreviewActivity.EXTRA_HOST_ID, openedHostId)
                                putExtra(FilePreviewActivity.EXTRA_REMOTE_PATH, task.logPath)
                                putExtra(FilePreviewActivity.EXTRA_FILE_NAME, "${task.taskId}.log")
                            }
                        )
                    }
                }

                if (hasSessionContext) {
                    val activeId = conversationId.ifBlank { payload.conversationId }
                    renderSessionsTab(
                        context = context,
                        parent = sessionsBody,
                        payload = payload,
                        activeConversationId = activeId,
                        loadingMore = isLoadingMoreSessions,
                        anyLoadingMore = isLoadingMoreSessions || isLoadingMoreTasks,
                        onSelect = { entry ->
                            dialog.dismiss()
                            onSelectSession?.invoke(entry)
                        },
                        onLoadMore = { requestLoadMoreSessions() }
                    )
                    renderTasksCard(
                        context = context,
                        parent = tasksBody,
                        payload = payload,
                        loadingMore = isLoadingMoreTasks,
                        anyLoadingMore = isLoadingMoreSessions || isLoadingMoreTasks,
                        onOpenLog = onOpenLog,
                        onLoadMore = { requestLoadMoreTasks() }
                    )
                    renderBuildsCard(
                        context = context,
                        parent = tasksBody,
                        payload = payload,
                        rbuildQueried = lastRbuildLoaded,
                        loadingBuilds = isLoadingBuilds,
                        onQueryRbuild = { loadData(true, null, null) }
                    )
                    renderContextTab(
                        context = context,
                        parent = contextBody,
                        ctx = payload.context,
                        activeConvId = conversationId.ifBlank { payload.conversationId },
                        rootConvId = rootConversationId.ifBlank { payload.rootConversationId },
                        sessions = payload.sessions
                    )
                } else {
                    renderBuildsCard(
                        context = context,
                        parent = tasksBody,
                        payload = payload,
                        rbuildQueried = lastRbuildLoaded,
                        loadingBuilds = isLoadingBuilds,
                        onQueryRbuild = { loadData(true, null, null) }
                    )
                }
            }
        }

        loadData = { includeRbuild, loadMoreTarget, rollbackLimit ->
            val mySerial = ++reqSerial
            fetchJob?.cancel()
            val hadLoadingMore = isLoadingMoreSessions || isLoadingMoreTasks
            isLoadingBuilds = includeRbuild
            isLoadingMoreSessions = loadMoreTarget == "sessions"
            isLoadingMoreTasks = loadMoreTarget == "tasks"
            val reqSubagentLimit = subagentHistoryLimit
            val reqTaskLimit = taskHistoryLimit
            val isBackgroundSwr = latestPayload != null && loadMoreTarget == null && !includeRbuild
            tvStatus.text = when {
                loadMoreTarget == "sessions" -> "正在加载更多历史会话..."
                loadMoreTarget == "tasks" -> "正在加载更多历史任务..."
                includeRbuild -> "正在查询会话与远端构建节点状态..."
                isBackgroundSwr -> "已秒显缓存 · 正在后台静默刷新..."
                else -> "正在刷新实时状态..."
            }
            btnRefresh.isEnabled = false
            if (latestPayload != null && ((activeTab == TAB_TASKS && includeRbuild) || (hadLoadingMore && loadMoreTarget == null))) {
                renderCurrentTab()
            }
            val reqTag = openedHostTag
            fetchJob = scope.launch {
                try {
                    val payload = withContext(Dispatchers.IO) {
                        AgyChatApp.instance.api.fetchMonitor(
                            conversationId = conversationId,
                            rootConversationId = rootConversationId,
                            wtPid = wtPid,
                            includeRbuild = includeRbuild,
                            hostTag = reqTag,
                            subagentHistoryLimit = reqSubagentLimit,
                            taskHistoryLimit = reqTaskLimit
                        )
                    }
                    if (!dialog.isShowing || app.currentHostEpoch() != openedEpoch || mySerial != reqSerial) {
                        return@launch
                    }
                    if (includeRbuild) {
                        lastRbuildLoaded = true
                        isLoadingBuilds = false
                    }
                    isLoadingMoreSessions = false
                    isLoadingMoreTasks = false
                    // Preserve previously loaded external build statuses on lightweight refreshes.
                    val merged = if (!includeRbuild && latestPayload != null &&
                        payload.externalBuilds.isEmpty() && payload.rbuildStatus.isBlank()
                    ) {
                        payload.copy(
                            externalBuilds = latestPayload!!.externalBuilds,
                            rbuildStatus = latestPayload!!.rbuildStatus
                        )
                    } else {
                        payload
                    }
                    latestPayload = merged
                    MonitorCacheLogic.store(
                        ramCache = app.hostMetadataRamCache,
                        hostTag = reqTag,
                        conversationId = conversationId,
                        rootConversationId = rootConversationId,
                        wtPid = wtPid,
                        subagentHistoryLimit = reqSubagentLimit,
                        taskHistoryLimit = reqTaskLimit,
                        payload = merged
                    )
                    tvStatus.text = "已更新 · ${formatShortTime(merged.serverTime)}"
                    renderCurrentTab()
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (!dialog.isShowing || mySerial != reqSerial) return@launch
                    if (rollbackLimit != null) {
                        if (loadMoreTarget == "sessions") subagentHistoryLimit = rollbackLimit
                        if (loadMoreTarget == "tasks") taskHistoryLimit = rollbackLimit
                    }
                    isLoadingBuilds = false
                    isLoadingMoreSessions = false
                    isLoadingMoreTasks = false
                    tvStatus.text = if (latestPayload != null) {
                        "后台刷新失败（当前展示缓存）: ${t.message}"
                    } else {
                        "获取失败: ${t.message}"
                    }
                    if (latestPayload != null) renderCurrentTab()
                } finally {
                    if (mySerial == reqSerial) {
                        isLoadingBuilds = false
                        isLoadingMoreSessions = false
                        isLoadingMoreTasks = false
                        btnRefresh.isEnabled = true
                    }
                }
            }
        }

        tabPager?.onPageSelected = { idx, _ ->
            if (activeTab != idx) {
                activeTab = idx
                if (activeTab == TAB_TASKS && !lastRbuildLoaded && !isLoadingBuilds) {
                    loadData(true, null, null)
                }
            }
        }

        btnRefresh.setOnClickListener {
            MonitorCacheLogic.invalidateHost(app.hostMetadataRamCache, openedHostId)
            loadData(activeTab == TAB_TASKS || lastRbuildLoaded, null, null)
        }

        // Pure-RAM SWR instant hydration (15s fresh TTL, zero disk write, explicit HostTag)
        val swrHit = MonitorCacheLogic.lookupSwr(
            ramCache = app.hostMetadataRamCache,
            hostTag = openedHostTag,
            conversationId = conversationId,
            rootConversationId = rootConversationId,
            wtPid = wtPid,
            subagentHistoryLimit = subagentHistoryLimit,
            taskHistoryLimit = taskHistoryLimit
        )
        if (swrHit is RamCacheLookup.Hit) {
            latestPayload = swrHit.value
            if (swrHit.value.externalBuilds.isNotEmpty() || swrHit.value.rbuildStatus.isNotBlank()) {
                lastRbuildLoaded = true
            }
            tvStatus.text = if (swrHit.fresh) {
                "缓存秒开 · 正在后台静默校验..."
            } else {
                "已秒显缓存 · 正在后台静默刷新..."
            }
        }

        updateTabStyles()
        renderCurrentTab()

        dialog.setContentView(root)
        dialog.behavior.state = BottomSheetBehavior.STATE_EXPANDED
        dialog.behavior.skipCollapsed = true
        val switchListener = object : HostSwitchListener {
            override fun onHostSwitched(newHostId: String, newEpoch: Long) {
                if (dialog.isShowing) runCatching { dialog.dismiss() }
            }
        }
        app.addHostSwitchListener(switchListener)
        val owner = context as? LifecycleOwner
        if (owner != null) {
            val observer = object : DefaultLifecycleObserver {
                override fun onDestroy(owner: LifecycleOwner) {
                    if (dialog.isShowing) {
                        runCatching { dialog.dismiss() }
                    }
                }
            }
            owner.lifecycle.addObserver(observer)
            dialog.setOnDismissListener {
                fetchJob?.cancel()
                fetchJob = null
                app.removeHostSwitchListener(switchListener)
                owner.lifecycle.removeObserver(observer)
            }
        } else {
            dialog.setOnDismissListener {
                fetchJob?.cancel()
                fetchJob = null
                app.removeHostSwitchListener(switchListener)
            }
        }
        val shown = if (hostActivity != null) {
            GlobalMoreSheetHelper.pushPageAndShow(
                activity = hostActivity,
                routeKey = "monitor",
                dialog = dialog,
                reopenSelf = {
                    show(
                        context = context,
                        scope = scope,
                        conversationId = conversationId,
                        rootConversationId = rootConversationId,
                        wtPid = wtPid,
                        initialContext = initialContext,
                        initialTab = activeTab,
                        onSelectSession = onSelectSession
                    )
                }
            )
        } else {
            ThemeHelper.safeShowSheet(context, dialog)
        }
        if (shown) {
            loadData(activeTab == TAB_TASKS && !lastRbuildLoaded, null, null)
        }
    }

    private fun makeLoadMoreButton(
        context: Context,
        label: String,
        isLoading: Boolean,
        enabled: Boolean,
        onClick: () -> Unit
    ): TextView {
        val dp = context.resources.displayMetrics.density
        val textColor = ContextCompat.getColor(context, R.color.fed_blue_text)
        val bgColor = ContextCompat.getColor(context, R.color.fed_blue_bg)
        val borderColor = ContextCompat.getColor(context, R.color.fed_blue_border)
        val rippleColor = ContextCompat.getColor(context, R.color.fed_ripple_blue)
        return TextView(context).apply {
            text = label
            textSize = 12.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(textColor)
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            minimumHeight = (44 * dp).toInt()
            background = FedUiHelper.buildPillRippleDrawable(
                context = context,
                fillColor = bgColor,
                strokeColor = borderColor,
                rippleColor = rippleColor,
                cornerRadiusDp = 999f
            )
            setPadding(
                (18 * dp).toInt(),
                (10 * dp).toInt(),
                (18 * dp).toInt(),
                (10 * dp).toInt()
            )
            isEnabled = enabled && !isLoading
            isClickable = enabled && !isLoading
            isFocusable = enabled && !isLoading
            alpha = if (isLoading || !enabled) 0.55f else 1f
            contentDescription = label
            setOnClickListener {
                if (!isLoading && enabled) {
                    onClick()
                }
            }
        }
    }

    private fun makeSectionCard(context: Context): LinearLayout {
        val dp = context.resources.displayMetrics.density
        return LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_card_surface)
            setPadding((14 * dp).toInt(), (12 * dp).toInt(), (14 * dp).toInt(), (12 * dp).toInt())
        }
    }

    private fun makeSectionTitle(context: Context, title: String): TextView {
        val dp = context.resources.displayMetrics.density
        return TextView(context).apply {
            text = title
            textSize = 13.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.accent_blue))
            setPadding(0, 0, 0, (8 * dp).toInt())
        }
    }

    private fun renderSessionsTab(
        context: Context,
        parent: LinearLayout,
        payload: MonitorPayload,
        activeConversationId: String,
        loadingMore: Boolean,
        anyLoadingMore: Boolean,
        onSelect: (AgySessionEntry) -> Unit,
        onLoadMore: () -> Unit
    ) {
        val dp = context.resources.displayMetrics.density
        val sessions = if (payload.sessions.isNotEmpty()) {
            payload.sessions
        } else if (payload.conversationId.isNotBlank()) {
            listOf(
                AgySessionEntry(
                    conversationId = payload.conversationId,
                    kind = "main",
                    title = payload.context.activeTitle.ifBlank { "当前主会话" },
                    status = "idle",
                    model = payload.context.model,
                    stepCount = payload.context.totalSteps
                )
            )
        } else {
            emptyList()
        }

        val card = makeSectionCard(context)
        val subCount = sessions.count { it.kind == "subagent" }
        val btwCount = sessions.count { it.kind == "btw" }
        val runningCount = sessions.count { it.status == "running" }
        val summaryBits = mutableListOf<String>()
        if (subCount > 0) summaryBits.add("${subCount} 个子 Agent")
        if (btwCount > 0) summaryBits.add("${btwCount} 条 /btw")
        if (runningCount > 0) summaryBits.add("${runningCount} 运行中")
        val headerTitle = if (summaryBits.isEmpty()) {
            "会话切换（点击快速切换视图）"
        } else {
            "会话切换 · ${summaryBits.joinToString(" · ")}"
        }
        val historyHint = MonitorPaginationLogic.formatHistoryProgressHint(
            total = payload.subagentsHistoryTotal,
            shown = payload.subagentsHistoryShown,
            hasMore = payload.subagentsHistoryHasMore
        )
        card.addView(makeSectionTitle(context, headerTitle).apply {
            if (historyHint.isNotBlank()) {
                setPadding(0, 0, 0, (2 * dp).toInt())
            }
        })
        if (historyHint.isNotBlank()) {
            card.addView(TextView(context).apply {
                text = historyHint
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                setPadding(0, 0, 0, (8 * dp).toInt())
            })
        }

        if (sessions.isEmpty()) {
            card.addView(TextView(context).apply {
                text = "当前为全新空白会话，发送首条消息后即可查看主会话、子 Agent 与 /btw 分支。"
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            })
        } else {
            for (entry in sessions) {
                val isCurrent = activeConversationId.isNotBlank() && entry.conversationId == activeConversationId
                val item = LinearLayout(context).apply {
                    orientation = LinearLayout.VERTICAL
                    setBackgroundResource(if (isCurrent) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
                    setPadding((11 * dp).toInt(), (9 * dp).toInt(), (11 * dp).toInt(), (9 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener { onSelect(entry) }
                }

                // Top badge row: [Kind Pill] [Current Pill] ... [Status]
                val topRow = LinearLayout(context).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                val (kindLabel, kindColor) = when (entry.kind) {
                    "main" -> "主会话" to ContextCompat.getColor(context, R.color.accent_blue)
                    "btw" -> "/btw 旁路" to ContextCompat.getColor(context, R.color.status_amber)
                    else -> {
                        val suffix = if (entry.agentType.isNotBlank()) " · ${entry.agentType}" else ""
                        "子 Agent$suffix" to ContextCompat.getColor(context, R.color.accent_blue)
                    }
                }
                topRow.addView(TextView(context).apply {
                    text = kindLabel
                    textSize = 11f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(kindColor)
                    setBackgroundResource(R.drawable.bg_badge_version)
                    setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
                })

                if (isCurrent) {
                    topRow.addView(
                        TextView(context).apply {
                            text = "当前"
                            textSize = 10.5f
                            setTypeface(typeface, Typeface.BOLD)
                            setTextColor(ContextCompat.getColor(context, R.color.status_green))
                            setPadding((6 * dp).toInt(), (2 * dp).toInt(), (4 * dp).toInt(), (2 * dp).toInt())
                        }
                    )
                }

                topRow.addView(View(context), LinearLayout.LayoutParams(0, 1, 1f))

                val (statusLabel, statusColor) = when (entry.status) {
                    "needs_review" -> "● 待确认" to ContextCompat.getColor(context, R.color.status_amber)
                    "error" -> "● 出错" to ContextCompat.getColor(context, R.color.status_red)
                    "running" -> "● 运行中" to ContextCompat.getColor(context, R.color.status_blue)
                    "waiting" -> "● 等待中" to ContextCompat.getColor(context, R.color.status_indigo)
                    "idle" -> "● 空闲" to ContextCompat.getColor(context, R.color.status_green)
                    "killed" -> "○ 已结束" to ContextCompat.getColor(context, R.color.text_muted)
                    else -> "✓ 已完成" to ContextCompat.getColor(context, R.color.status_green)
                }
                topRow.addView(TextView(context).apply {
                    text = statusLabel
                    textSize = 11.5f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(statusColor)
                })
                item.addView(topRow)

                // Title
                item.addView(TextView(context).apply {
                    text = entry.title.ifBlank { entry.conversationId.take(8) }
                    textSize = 13.5f
                    setTypeface(typeface, Typeface.BOLD)
                    maxLines = 2
                    ellipsize = TextUtils.TruncateAt.END
                    setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                    setPadding(0, (5 * dp).toInt(), 0, 0)
                })

                // Preview
                if (entry.preview.isNotBlank()) {
                    item.addView(TextView(context).apply {
                        text = entry.preview
                        textSize = 12f
                        maxLines = 2
                        ellipsize = TextUtils.TruncateAt.END
                        setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                        setPadding(0, (3 * dp).toInt(), 0, 0)
                    })
                }

                // Meta line
                val metaParts = mutableListOf<String>()
                if (entry.model.isNotBlank()) metaParts.add(entry.model)
                if (entry.stepCount > 0) metaParts.add("${entry.stepCount} 步")
                if (entry.updatedAt.isNotBlank()) {
                    metaParts.add(formatShortTime(entry.updatedAt))
                }
                metaParts.add(if (isCurrent) "当前查看中" else "点击切换 ›")
                item.addView(TextView(context).apply {
                    text = metaParts.joinToString(" · ")
                    textSize = 11f
                    setTextColor(
                        ContextCompat.getColor(
                            context,
                            if (isCurrent) R.color.text_secondary else R.color.text_muted
                        )
                    )
                    setPadding(0, (4 * dp).toInt(), 0, 0)
                })

                card.addView(
                    item,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (7 * dp).toInt()
                    }
                )
            }

            if (payload.subagentsHistoryHasMore) {
                val btnLoadMore = makeLoadMoreButton(
                    context = context,
                    label = MonitorPaginationLogic.formatLoadMoreSessionsLabel(
                        total = payload.subagentsHistoryTotal,
                        shown = payload.subagentsHistoryShown,
                        isLoading = loadingMore
                    ),
                    isLoading = loadingMore,
                    enabled = !anyLoadingMore,
                    onClick = onLoadMore
                )
                card.addView(
                    btnLoadMore,
                    LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.WRAP_CONTENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    ).apply {
                        gravity = Gravity.CENTER_HORIZONTAL
                        topMargin = (4 * dp).toInt()
                        bottomMargin = (2 * dp).toInt()
                    }
                )
            }

            if (subCount == 0 && btwCount == 0 && !payload.subagentsHistoryHasMore) {
                card.addView(TextView(context).apply {
                    text = "提示：使用 /btw 旁路提问或触发子 Agent 后，分支会话会自动出现在此处，点击即可像终端上下键一样快速切换。"
                    textSize = 11.5f
                    setLineSpacing(0f, 1.2f)
                    setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                    setPadding((2 * dp).toInt(), (4 * dp).toInt(), (2 * dp).toInt(), 0)
                })
            }
        }

        parent.addView(
            card,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )
    }

    private fun renderContextTab(
        context: Context,
        parent: LinearLayout,
        ctx: AgyContextStats,
        activeConvId: String,
        rootConvId: String,
        sessions: List<AgySessionEntry>
    ) {
        val dp = context.resources.displayMetrics.density
        val activeEntry = sessions.firstOrNull { it.conversationId == activeConvId }
        val kindTag = when (activeEntry?.kind) {
            "subagent" -> "子 Agent"
            "btw" -> "/btw 旁路"
            else -> "主会话"
        }

        // Card 1: Token Usage
        val usageCard = makeSectionCard(context)
        usageCard.addView(makeSectionTitle(context, "上下文用量（$kindTag）"))

        if (ctx.contextUsed <= 0 && ctx.totalSteps <= 0) {
            usageCard.addView(TextView(context).apply {
                text = "暂无 Token 统计数据（发送首条消息后展示）"
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            })
        } else {
            val topRow = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            val pctVal = ctx.contextPercent.coerceIn(0.0, 100.0)
            val barColor = resolveContextColor(context, pctVal)
            val usagePrefix = "${formatTokens(ctx.contextUsed)} / ${formatTokens(ctx.contextLimit)} "
            val usagePctText = "(${String.format(Locale.US, "%.1f%%", pctVal)})"
            val tvUsage = TextView(context).apply {
                text = SpannableStringBuilder(usagePrefix + usagePctText).apply {
                    setSpan(
                        ForegroundColorSpan(barColor),
                        usagePrefix.length,
                        length,
                        Spanned.SPAN_EXCLUSIVE_EXCLUSIVE
                    )
                }
                textSize = 14.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(context, R.color.text_primary))
            }
            val tvModel = TextView(context).apply {
                text = ctx.model.ifBlank { "未知模型" }
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                setBackgroundResource(R.drawable.bg_badge_version)
                setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
            }
            topRow.addView(tvUsage, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            topRow.addView(tvModel)
            usageCard.addView(topRow)

            val pb = ProgressBar(context, null, android.R.attr.progressBarStyleHorizontal).apply {
                max = 1000
                progress = (pctVal * 10).toInt().coerceIn(0, 1000)
                progressTintList = ColorStateList.valueOf(barColor)
                progressBackgroundTintList = ColorStateList.valueOf(ContextCompat.getColor(context, R.color.bg_badge))
            }
            usageCard.addView(
                pb,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (8 * dp).toInt()).apply {
                    topMargin = (8 * dp).toInt()
                    bottomMargin = (8 * dp).toInt()
                }
            )

            val detail1 = "输入 ${formatTokens(ctx.inputTokens)} · 缓存命中 ${formatTokens(ctx.cacheReadTokens)} (${String.format(Locale.US, "%.0f%%", ctx.cacheHitPercent)}) · 输出 ${formatTokens(ctx.outputTokens)}"
            usageCard.addView(TextView(context).apply {
                text = detail1
                textSize = 12f
                setLineSpacing(0f, 1.25f)
                setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            })
        }
        parent.addView(
            usageCard,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )

        // Card 2: Agent Session Summary Grid + Metadata
        val summaryCard = makeSectionCard(context)
        summaryCard.addView(makeSectionTitle(context, "Agent 会话信息汇总"))

        fun addMetricRow(leftLabel: String, leftVal: String, rightLabel: String, rightVal: String) {
            val row = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
            }
            fun makeTile(label: String, value: String): LinearLayout {
                return LinearLayout(context).apply {
                    orientation = LinearLayout.VERTICAL
                    setBackgroundResource(R.drawable.bg_option_normal)
                    setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                    addView(TextView(context).apply {
                        text = label
                        textSize = 11f
                        setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                    })
                    addView(TextView(context).apply {
                        text = value
                        textSize = 14.5f
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                        setPadding(0, (2 * dp).toInt(), 0, 0)
                    })
                }
            }
            row.addView(
                makeTile(leftLabel, leftVal),
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = (6 * dp).toInt()
                }
            )
            row.addView(
                makeTile(rightLabel, rightVal),
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            )
            summaryCard.addView(
                row,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (6 * dp).toInt()
                }
            )
        }

        addMetricRow("用户轮次", "${ctx.userTurns}", "总步骤", "${ctx.totalSteps}")
        addMetricRow("累计工具调用", "${ctx.toolCallsCount}", "上下文压缩", "${ctx.compactCount} 次")
        addMetricRow("子 Agent 会话", "${ctx.subagentCount}", "/btw 旁路", "${ctx.btwCount}")

        fun addInfoLine(label: String, value: String, copyable: Boolean = false) {
            if (value.isBlank()) return
            val row = LinearLayout(context).apply {
                orientation = LinearLayout.VERTICAL
                setPadding((2 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt(), (2 * dp).toInt())
                if (copyable) {
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                        cm.setPrimaryClip(ClipData.newPlainText(label, value))
                        Toast.makeText(context, "已复制 $label", Toast.LENGTH_SHORT).show()
                    }
                }
            }
            row.addView(TextView(context).apply {
                text = if (copyable) "$label（点击复制）" else label
                textSize = 11f
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            })
            row.addView(TextView(context).apply {
                text = value
                textSize = 12f
                typeface = if (copyable) Typeface.MONOSPACE else Typeface.DEFAULT
                setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                setPadding(0, (2 * dp).toInt(), 0, 0)
            })
            summaryCard.addView(row)
        }

        addInfoLine("当前会话标题", ctx.activeTitle)
        addInfoLine("工作目录", ctx.cwd, copyable = true)
        addInfoLine("当前会话 ID", activeConvId, copyable = true)
        if (rootConvId.isNotBlank() && rootConvId != activeConvId) {
            addInfoLine("主会话 ID", rootConvId, copyable = true)
        }

        parent.addView(
            summaryCard,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )
    }

    private fun renderTasksCard(
        context: Context,
        parent: LinearLayout,
        payload: MonitorPayload,
        loadingMore: Boolean,
        anyLoadingMore: Boolean,
        onOpenLog: (AgyBgTask) -> Unit,
        onLoadMore: () -> Unit
    ) {
        val tasks = payload.tasks
        val dp = context.resources.displayMetrics.density
        val card = makeSectionCard(context)
        val runningCnt = tasks.count { it.status == "running" }
        val historyHint = MonitorPaginationLogic.formatHistoryProgressHint(
            total = payload.tasksHistoryTotal,
            shown = payload.tasksHistoryShown,
            hasMore = payload.tasksHistoryHasMore
        )
        val headerText = if (runningCnt > 0) {
            if (historyHint.isNotBlank()) {
                "后台命令与工作流任务（${runningCnt} 运行中）"
            } else {
                "后台命令与工作流任务（${runningCnt} 运行中 / 共 ${tasks.size}）"
            }
        } else if (historyHint.isNotBlank()) {
            "后台命令与工作流任务"
        } else {
            "后台命令与工作流任务（最近 ${tasks.size} 条）"
        }
        card.addView(makeSectionTitle(context, headerText).apply {
            if (historyHint.isNotBlank()) {
                setPadding(0, 0, 0, (2 * dp).toInt())
            }
        })
        if (historyHint.isNotBlank()) {
            card.addView(TextView(context).apply {
                text = historyHint
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                setPadding(0, 0, 0, (8 * dp).toInt())
            })
        }

        if (tasks.isEmpty()) {
            card.addView(TextView(context).apply {
                text = "当前会话暂无后台任务记录"
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            })
        } else {
            for (t in tasks) {
                val item = LinearLayout(context).apply {
                    orientation = LinearLayout.VERTICAL
                    setBackgroundResource(R.drawable.bg_option_normal_ripple)
                    setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener { onOpenLog(t) }
                }

                val row1 = LinearLayout(context).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                val (badgeText, badgeColor) = when {
                    t.status == "running" && t.isTimer -> {
                        val tLabel = if (t.cronExpression.isNotBlank()) "循环定时" else "定时等待"
                        tLabel to ContextCompat.getColor(context, R.color.status_indigo)
                    }
                    t.status == "running" -> {
                        val stageLabel = if (t.stage.isNotBlank()) "● ${t.stage}" else "● 运行中"
                        stageLabel to ContextCompat.getColor(context, R.color.accent_blue)
                    }
                    t.status == "failed" -> "✗ 失败(${t.exitCode ?: -1})" to ContextCompat.getColor(context, R.color.status_red)
                    else -> "✓ 完成" to ContextCompat.getColor(context, R.color.status_green)
                }
                val tvBadge = TextView(context).apply {
                    text = badgeText
                    textSize = 11.5f
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                    maxWidth = (124 * dp).toInt()
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(badgeColor)
                    setPadding(0, 0, (8 * dp).toInt(), 0)
                }
                val descPrefix = if (!t.isTimer && t.label.isNotBlank()) {
                    val (icon, lbl) = UiFormatHelper.taskKindIconAndLabel(t.kind, t.label)
                    if (icon.isNotBlank()) "$icon [$lbl] " else "[$lbl] "
                } else ""
                val tvDesc = TextView(context).apply {
                    text = descPrefix + t.description.ifBlank { t.taskId }
                    textSize = 13f
                    maxLines = 2
                    ellipsize = TextUtils.TruncateAt.END
                    setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                }
                row1.addView(tvBadge)
                row1.addView(tvDesc, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                item.addView(row1)

                val metaParts = mutableListOf<String>()
                metaParts.add(t.taskId)
                if (t.status == "running" && t.isTimer) {
                    val tmSummary = AgyTimerSummary(
                        taskId = t.taskId,
                        description = t.description,
                        durationSeconds = t.durationSeconds,
                        cronExpression = t.cronExpression,
                        timerCondition = t.timerCondition,
                        isDaemon = t.isDaemon,
                        startedAt = t.startedAt,
                        fireAt = t.fireAt
                    )
                    val cd = UiFormatHelper.formatTimerCountdown(tmSummary)
                    metaParts.add(formatTimerLeadText(t.cronExpression.isNotBlank(), cd))
                    val cond = UiFormatHelper.formatTimerConditionLabel(t.timerCondition)
                    if (cond.isNotBlank()) metaParts.add(cond)
                } else if (t.status == "running") {
                    val elapsed = UiFormatHelper.formatTaskElapsed(t.startedAt)
                    if (elapsed.isNotBlank()) metaParts.add("已运行 $elapsed")
                }
                if (t.duration.isNotBlank()) metaParts.add("耗时 ${t.duration}")
                if (t.logBytes > 0L) metaParts.add("日志 ${formatBytes(t.logBytes)}")
                metaParts.add("点击查看日志 ›")

                item.addView(TextView(context).apply {
                    text = metaParts.joinToString(" · ")
                    textSize = 11.5f
                    setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                    setPadding(0, (4 * dp).toInt(), 0, 0)
                })

                card.addView(
                    item,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (6 * dp).toInt()
                    }
                )
            }
        }

        if (payload.tasksHistoryHasMore) {
            val btnLoadMore = makeLoadMoreButton(
                context = context,
                label = MonitorPaginationLogic.formatLoadMoreTasksLabel(
                    total = payload.tasksHistoryTotal,
                    shown = payload.tasksHistoryShown,
                    isLoading = loadingMore
                ),
                isLoading = loadingMore,
                enabled = !anyLoadingMore,
                onClick = onLoadMore
            )
            card.addView(
                btnLoadMore,
                LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.WRAP_CONTENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply {
                    gravity = Gravity.CENTER_HORIZONTAL
                    topMargin = (4 * dp).toInt()
                    bottomMargin = (2 * dp).toInt()
                }
            )
        }

        parent.addView(
            card,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )
    }

    private fun renderBuildsCard(
        context: Context,
        parent: LinearLayout,
        payload: MonitorPayload,
        rbuildQueried: Boolean,
        loadingBuilds: Boolean,
        onQueryRbuild: () -> Unit
    ) {
        val dp = context.resources.displayMetrics.density
        val card = makeSectionCard(context)

        val titleRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val tvTitle = makeSectionTitle(context, "构建任务监控（本机与远端构建节点）").apply {
            setPadding(0, 0, 0, 0)
        }
        val btnRbuild = MaterialButton(
            context,
            null,
            com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = when {
                loadingBuilds -> "查询中..."
                rbuildQueried -> "刷新构建"
                else -> "查远端构建"
            }
            isEnabled = !loadingBuilds
            textSize = 11.5f
            minWidth = 0
            minimumWidth = 0
            insetTop = 0
            insetBottom = 0
            setPadding((10 * dp).toInt(), (2 * dp).toInt(), (10 * dp).toInt(), (2 * dp).toInt())
            setOnClickListener { onQueryRbuild() }
        }
        titleRow.addView(tvTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        titleRow.addView(btnRbuild, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, (32 * dp).toInt()))
        card.addView(
            titleRow,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (8 * dp).toInt()
            }
        )

        if (payload.localBuilds.isEmpty()) {
            card.addView(TextView(context).apply {
                text = "本机电脑：当前无活跃构建进程（Gradle / MSBuild / Go / Flutter）"
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            })
        } else {
            val grouped = payload.localBuilds.groupBy { "${it.kind} (${it.name})" }
            for ((label, list) in grouped) {
                val pids = list.take(4).joinToString(", ") { "PID ${it.pid}" } +
                    if (list.size > 4) " 等 ${list.size} 个" else ""
                card.addView(TextView(context).apply {
                    text = "● $label — $pids"
                    textSize = 12.5f
                    setTextColor(ContextCompat.getColor(context, R.color.status_amber))
                    setPadding(0, (2 * dp).toInt(), 0, (2 * dp).toInt())
                })
            }
        }

        if (payload.externalBuilds.isNotEmpty()) {
            for (eb in payload.externalBuilds) {
                renderExternalBuildSubCard(context, card, eb)
            }
        } else if (payload.rbuildStatus.isNotBlank()) {
            card.addView(TextView(context).apply {
                text = "外部构建状态："
                textSize = 12f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                setPadding(0, (10 * dp).toInt(), 0, (4 * dp).toInt())
            })
            card.addView(TextView(context).apply {
                text = payload.rbuildStatus
                textSize = 11.5f
                typeface = Typeface.MONOSPACE
                setTextIsSelectable(true)
                setBackgroundResource(R.drawable.bg_option_normal)
                setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                setTextColor(ContextCompat.getColor(context, R.color.text_primary))
            })
        } else if (loadingBuilds) {
            card.addView(TextView(context).apply {
                text = "正在查询远端构建节点状态..."
                textSize = 12f
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                setPadding(0, (8 * dp).toInt(), 0, 0)
            })
        } else if (rbuildQueried) {
            card.addView(TextView(context).apply {
                text = "未检测到远端构建节点配置（也可通过自定义状态脚本接入）"
                textSize = 12f
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                setPadding(0, (8 * dp).toInt(), 0, 0)
            })
        }

        parent.addView(
            card,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (8 * dp).toInt()
            }
        )
    }

    private fun renderExternalBuildSubCard(
        context: Context,
        parent: LinearLayout,
        eb: ExternalBuildStatus
    ) {
        val dp = context.resources.displayMetrics.density
        val box = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_option_normal)
            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
        }
        val row = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        row.addView(TextView(context).apply {
            text = eb.name
            textSize = 12.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
        }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

        val (stLabel, stColor) = when (eb.status) {
            "ok" -> "● 在线" to ContextCompat.getColor(context, R.color.status_green)
            "timeout" -> "● 超时" to ContextCompat.getColor(context, R.color.status_amber)
            else -> "○ 离线/不可达" to ContextCompat.getColor(context, R.color.text_muted)
        }
        row.addView(TextView(context).apply {
            text = stLabel
            textSize = 11.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(stColor)
        })
        box.addView(row)

        if (eb.output.isNotBlank()) {
            box.addView(TextView(context).apply {
                text = eb.output
                textSize = 11f
                typeface = Typeface.MONOSPACE
                setTextIsSelectable(true)
                setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                setPadding(0, (6 * dp).toInt(), 0, 0)
            })
        }

        parent.addView(
            box,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (8 * dp).toInt()
            }
        )
    }

    private fun formatShortTime(iso: String): String {
        if (iso.isBlank()) return ""
        val parsed = runCatching {
            val clean = iso.replace(Regex("\\.\\d+Z$"), "Z")
            val parser = SimpleDateFormat("yyyy-MM-dd'T'HH:mm:ss'Z'", Locale.US).apply {
                timeZone = TimeZone.getTimeZone("UTC")
            }
            parser.parse(clean)
        }.getOrNull()
        if (parsed != null) {
            val fmt = SimpleDateFormat("HH:mm:ss", Locale.getDefault()).apply {
                timeZone = TimeZone.getDefault()
            }
            return fmt.format(parsed)
        }
        val tPart = iso.substringAfter('T', "")
        if (tPart.length >= 5) return tPart.take(5)
        return iso.take(16)
    }

    private fun formatBytes(bytes: Long): String {
        return when {
            bytes >= 1024L * 1024L -> String.format(Locale.US, "%.1f MB", bytes / (1024.0 * 1024.0))
            bytes >= 1024L -> String.format(Locale.US, "%.1f KB", bytes / 1024.0)
            else -> "$bytes B"
        }
    }
}
