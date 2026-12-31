package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyConversationSummary
import io.qzz.ifly.agychat.data.AgyTabSummary
import io.qzz.ifly.agychat.data.SessionRoleSummary
import java.util.Locale
import kotlin.math.roundToInt

/**
 * Pure-JVM helpers for v1.2.0 Wave 1 W1-E-AND:
 * 1) Main-session idle decoupling (`main_run_state` vs aggregate `run_state`) & WS send_error draft restore
 * 2) On-demand host metrics formatting & WCAG AA load severity tiers
 * 3) Home 12-color Morandi single-row role filter bar aggregation & overflow calculation
 */
object ChatStateDecoupler {
    fun resolveMainRunState(mainRunState: String?, aggregateRunState: String?): String {
        val m = mainRunState?.trim().orEmpty()
        if (m.isNotEmpty()) return m
        val agg = aggregateRunState?.trim().orEmpty()
        return if (agg.isNotEmpty()) agg else "idle"
    }

    fun isMainSessionRunning(mainRunState: String?, aggregateRunState: String?): Boolean {
        return resolveMainRunState(mainRunState, aggregateRunState) == "running"
    }

    fun shouldShowStopButton(
        mainRunState: String?,
        aggregateRunState: String?,
        hasPayload: Boolean,
        isSending: Boolean,
        isImportingImages: Boolean
    ): Boolean {
        return isMainSessionRunning(mainRunState, aggregateRunState) &&
            !hasPayload &&
            !isSending &&
            !isImportingImages
    }

    fun shouldAutoEnqueue(mainRunState: String?, aggregateRunState: String?): Boolean {
        return isMainSessionRunning(mainRunState, aggregateRunState)
    }

    fun shouldRestoreDraftOnSendError(currentInputText: CharSequence?): Boolean {
        return currentInputText.isNullOrBlank()
    }

    /**
     * Guard against duplicate execution on legacy servers (which do not send `send_ack`):
     * WS timeout/disconnect HTTP fallback may ONLY fire when the optimistic prompt is still
     * present in the active list AND still in `"sending"` status.
     */
    fun shouldFallbackWsSendToHttp(
        pendingOptId: String,
        activeOptimisticStatusesById: Map<String, String>
    ): Boolean {
        if (pendingOptId.isBlank()) return false
        return activeOptimisticStatusesById[pendingOptId] == "sending"
    }

    fun formatSendErrorMessage(code: String?, rawError: String?): String {
        val c = code?.trim().orEmpty()
        val msg = rawError?.trim().orEmpty()
        return when (c) {
            "pending_auth_prompt" -> "终端正在等待权限/认证确认，请先处理顶栏提示"
            "session_busy" -> "当前会话正在处理跨机任务，请稍后再试"
            else -> if (msg.isNotEmpty()) "发送失败：$msg" else "发送失败，请重试"
        }
    }
}

enum class MetricLoadTier {
    NORMAL,   // < 80%
    WARN,     // 80% .. < 92%
    CRITICAL  // >= 92%
}

data class HostMetrics(
    val hostOs: String = "",
    val arch: String = "",
    val cpuCores: Int = 0,
    val cpuPercent: Double = -1.0,
    val memUsedBytes: Long = 0L,
    val memTotalBytes: Long = 0L,
    val memPercent: Double = -1.0,
    val uptimeSec: Long = 0L,
    val serverVersion: String = "",
    val liveSessionsCount: Int = 0,
    val sampledAtMs: Long = 0L
)

sealed class HostMetricsFetchResult {
    data class Ok(val metrics: HostMetrics) : HostMetricsFetchResult()
    data object UnsupportedLegacy : HostMetricsFetchResult()
    data class Error(val message: String, val isTimeout: Boolean = false) : HostMetricsFetchResult()
}

object HostMetricsHelper {
    const val REFRESH_COOLDOWN_MS = 2_000L

    fun loadTier(percent: Double): MetricLoadTier {
        if (percent.isNaN() || percent < 0.0) return MetricLoadTier.NORMAL
        return when {
            percent >= 92.0 -> MetricLoadTier.CRITICAL
            percent >= 80.0 -> MetricLoadTier.WARN
            else -> MetricLoadTier.NORMAL
        }
    }

    fun formatPercent(percent: Double): String {
        if (percent.isNaN() || percent < 0.0) return "--"
        val clamped = percent.coerceIn(0.0, 100.0)
        return "${clamped.roundToInt()}%"
    }

    fun progressInt(percent: Double): Int {
        if (percent.isNaN() || percent < 0.0) return 0
        return percent.coerceIn(0.0, 100.0).roundToInt()
    }

    fun formatMemPair(usedBytes: Long, totalBytes: Long): String {
        if (totalBytes <= 0L) return "内存信息暂不可用"
        val gb = 1024.0 * 1024.0 * 1024.0
        val mb = 1024.0 * 1024.0
        return if (totalBytes >= gb) {
            val u = (usedBytes.coerceAtLeast(0L) / gb)
            val t = (totalBytes / gb)
            String.format(Locale.US, "%.1f / %.1f GB", u, t)
        } else {
            val u = (usedBytes.coerceAtLeast(0L) / mb)
            val t = (totalBytes / mb)
            String.format(Locale.US, "%.0f / %.0f MB", u, t)
        }
    }

    fun formatUptimeCn(uptimeSec: Long): String {
        if (uptimeSec <= 0L) return ""
        val days = uptimeSec / 86_400L
        val hours = (uptimeSec % 86_400L) / 3_600L
        val mins = (uptimeSec % 3_600L) / 60L
        return when {
            days > 0L -> if (hours > 0L) "运行 ${days} 天 ${hours} 小时" else "运行 ${days} 天"
            hours > 0L -> "运行 ${hours} 小时"
            mins > 0L -> "运行 ${mins} 分钟"
            else -> "刚刚启动"
        }
    }

    fun formatCpuSubtitle(cores: Int, uptimeSec: Long): String {
        val parts = mutableListOf<String>()
        if (cores > 0) parts.add("$cores 核")
        val up = formatUptimeCn(uptimeSec)
        if (up.isNotEmpty()) parts.add(up)
        return parts.joinToString(" · ").ifEmpty { "主机运行中" }
    }

    fun formatVersionAndSessions(serverVersion: String, liveSessionsCount: Int): String {
        val parts = mutableListOf<String>()
        val v = serverVersion.trim()
        if (v.isNotEmpty()) {
            parts.add(if (v.startsWith("v", ignoreCase = true)) v else "v$v")
        }
        if (liveSessionsCount >= 0) {
            parts.add("$liveSessionsCount 活跃会话")
        }
        return parts.joinToString(" · ")
    }

    fun formatOsArch(hostOs: String, arch: String): String {
        val o = when (hostOs.trim().lowercase(Locale.ROOT)) {
            "windows" -> "Windows"
            "darwin" -> "macOS"
            "linux" -> "Linux"
            else -> hostOs.trim()
        }
        val a = arch.trim()
        return listOf(o, a).filter { it.isNotEmpty() }.joinToString(" / ")
    }

    fun canTriggerManualRefresh(lastRefreshElapsedMs: Long, nowElapsedMs: Long, isLoading: Boolean): Boolean {
        if (isLoading) return false
        if (lastRefreshElapsedMs <= 0L) return true
        return (nowElapsedMs - lastRefreshElapsedMs) >= REFRESH_COOLDOWN_MS
    }
}

data class RoleFilterEntry(
    val key: String,
    val badge: String,
    val name: String,
    val color: String,
    val count: Int
)

data class RoleFilterPackResult(
    val visible: List<RoleFilterEntry>,
    val overflow: List<RoleFilterEntry>,
    val resolvedActiveKey: String
)

object RoleFilterLogic {
    fun roleFilterKey(role: SessionRoleSummary?): String {
        if (role == null) return ""
        val id = role.roleId.trim().lowercase(Locale.ROOT)
        val badge = role.badge.trim().ifEmpty { role.name.trim() }
        if (id.isNotEmpty() && id != "custom") {
            return "id:$id"
        }
        if (badge.isEmpty()) return ""
        return "custom:${badge.lowercase(Locale.ROOT)}"
    }

    fun collectEntries(
        tabs: List<AgyTabSummary>,
        conversations: List<AgyConversationSummary>
    ): List<RoleFilterEntry> {
        val seenConvIds = HashSet<String>()
        val counts = LinkedHashMap<String, RoleFilterEntry>()

        fun addRole(role: SessionRoleSummary?) {
            val k = roleFilterKey(role)
            if (k.isEmpty() || role == null) return
            val existing = counts[k]
            if (existing == null) {
                counts[k] = RoleFilterEntry(
                    key = k,
                    badge = role.badge.trim().ifEmpty { role.name.trim() },
                    name = role.name.trim().ifEmpty { role.badge.trim() },
                    color = role.color.trim().ifEmpty { "slate" },
                    count = 1
                )
            } else {
                counts[k] = existing.copy(count = existing.count + 1)
            }
        }

        for (t in tabs) {
            if (t.conversationId.isNotBlank()) seenConvIds.add(t.conversationId)
            addRole(t.role)
        }
        for (c in conversations) {
            if (c.conversationId.isNotBlank() && !seenConvIds.add(c.conversationId)) continue
            addRole(c.role)
        }
        return counts.values.sortedWith(
            compareByDescending<RoleFilterEntry> { it.count }
                .thenBy { it.badge.lowercase(Locale.ROOT) }
        )
    }

    /**
     * Packs role chips into a single-row budget while guaranteeing that any active selected role
     * is promoted right after "全部" and never folded into overflow.
     */
    fun packSingleRow(
        entries: List<RoleFilterEntry>,
        activeKey: String,
        maxVisibleChips: Int
    ): RoleFilterPackResult {
        if (entries.isEmpty()) {
            return RoleFilterPackResult(emptyList(), emptyList(), "")
        }
        val resolvedActive = if (activeKey.isNotEmpty() && entries.any { it.key == activeKey }) activeKey else ""
        val cap = maxVisibleChips.coerceAtLeast(1)
        if (entries.size <= cap) {
            return RoleFilterPackResult(entries, emptyList(), resolvedActive)
        }
        val ordered = if (resolvedActive.isNotEmpty()) {
            val idx = entries.indexOfFirst { it.key == resolvedActive }
            if (idx >= cap) {
                buildList(entries.size) {
                    add(entries[idx])
                    for (i in entries.indices) {
                        if (i != idx) add(entries[i])
                    }
                }
            } else entries
        } else entries
        val visible = ordered.take(cap)
        val overflow = ordered.drop(cap)
        return RoleFilterPackResult(visible, overflow, resolvedActive)
    }

    fun matchesRoleFilter(role: SessionRoleSummary?, activeKey: String): Boolean {
        if (activeKey.isEmpty()) return true
        return roleFilterKey(role) == activeKey
    }

    private val PLAIN_SHELL_BASE_CMDS = setOf(
        "pwsh", "powershell", "cmd", "zsh", "bash", "sh", "fish"
    )

    fun isPlainShellCommand(rawCommand: String): Boolean {
        val base = rawCommand.trim()
            .lowercase(Locale.ROOT)
            .substringBefore(' ')
            .substringAfterLast('\\')
            .substringAfterLast('/')
            .removeSuffix(".exe")
        return base in PLAIN_SHELL_BASE_CMDS
    }
}
