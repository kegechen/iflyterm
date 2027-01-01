package io.qzz.ifly.agychat

import android.app.Activity
import android.content.Context
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.text.Editable
import android.text.TextUtils
import android.text.TextWatcher
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.TextView
import androidx.core.content.ContextCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import io.qzz.ifly.agychat.data.AgySlashArgOption
import io.qzz.ifly.agychat.data.AgySlashCommand
import io.qzz.ifly.agychat.data.AgyTabSummary
import io.qzz.ifly.agychat.data.FedExposedSessionSummary
import io.qzz.ifly.agychat.data.FedHostStatusView
import io.qzz.ifly.agychat.data.SessionStateHelper
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap

/**
 * Multi-stage real-time "/" slash command, skill, and argument autocomplete helper.
 *
 * Supports:
 * - Stage 1: "/" + command/skill prefix, substring, or Chinese keyword filtering
 * - Stage 2: command subcommands/arguments (e.g. "/mcp restart", "/mcp disable", "/rbuild status")
 * - Stage 3: chained argument targets (e.g. "/mcp restart <server-name>")
 */
object SlashCompletionHelper {

    private const val CACHE_TTL_MS = 60_000L
    private const val MAX_CACHE_ENTRIES = 32

    val BTW_BUILTIN_COMMAND = AgySlashCommand(
        command = "/btw",
        name = "btw",
        title = "旁路提问",
        description = "不打断主线，浮层快速旁路问答",
        category = "builtin",
        source = "app",
        needsArgs = true
    )

    fun ensureBtwCommand(commands: List<AgySlashCommand>): List<AgySlashCommand> {
        if (commands.any { it.command.equals("/btw", ignoreCase = true) || it.name.equals("btw", ignoreCase = true) }) {
            return commands
        }
        return listOf(BTW_BUILTIN_COMMAND) + commands
    }

    private data class CachedCatalog(
        val items: List<AgySlashCommand>,
        val fetchedAtMs: Long
    )

    private val catalogCache = ConcurrentHashMap<String, CachedCatalog>()

    fun clearHostCache(hostId: String) {
        if (hostId.isBlank()) return
        val prefix = "$hostId::"
        catalogCache.keys.removeAll { it.startsWith(prefix) }
    }

    fun getCachedCatalog(hostId: String, provider: String, cwd: String): List<AgySlashCommand>? {
        val key = "$hostId::${provider.lowercase(Locale.US)}::${cwd.trim()}"
        val entry = catalogCache[key] ?: return null
        if (System.currentTimeMillis() - entry.fetchedAtMs > CACHE_TTL_MS) return null
        return entry.items
    }

    fun putCachedCatalog(hostId: String, provider: String, cwd: String, items: List<AgySlashCommand>) {
        if (hostId.isBlank()) return
        if (catalogCache.size >= MAX_CACHE_ENTRIES) {
            val now = System.currentTimeMillis()
            catalogCache.entries.removeIf { now - it.value.fetchedAtMs > CACHE_TTL_MS }
            if (catalogCache.size >= MAX_CACHE_ENTRIES) {
                catalogCache.clear()
            }
        }
        val key = "$hostId::${provider.lowercase(Locale.US)}::${cwd.trim()}"
        catalogCache[key] = CachedCatalog(items = items, fetchedAtMs = System.currentTimeMillis())
    }

    fun defaultLocalCatalog(provider: String = "agy"): List<AgySlashCommand> {
        val mcpArgs = listOf(
            AgySlashArgOption("status", "查看状态", "查看全部 MCP 服务连接与工具状态"),
            AgySlashArgOption("list", "列出服务", "列出已配置的 MCP Server 列表"),
            AgySlashArgOption("restart", "重启服务", "重启指定 MCP Server 进程"),
            AgySlashArgOption("disable", "禁用服务", "临时禁用指定 MCP Server"),
            AgySlashArgOption("enable", "启用服务", "重新启用指定 MCP Server"),
            AgySlashArgOption("reconnect", "重新连接", "重连断开的 MCP Server"),
            AgySlashArgOption("auth", "重新授权", "刷新 MCP Server 凭证授权")
        )
        return when (provider.lowercase(Locale.US)) {
            "claude" -> listOf(
                AgySlashCommand("/resume", "resume", "恢复 / 搜索历史会话", "打开交互列表搜索并切换历史对话", "builtin", "claude", interactiveTui = true),
                BTW_BUILTIN_COMMAND,
                AgySlashCommand("/mcp", "mcp", "MCP 服务管理", "查看、重启、启用或禁用 MCP Server", "builtin", "claude", needsArgs = true, interactiveTui = true, args = mcpArgs),
                AgySlashCommand("/model", "model", "切换模型", "交互选择或切换当前使用的模型", "builtin", "claude", needsArgs = true, interactiveTui = true, args = listOf(
                    AgySlashArgOption("sonnet", "Sonnet", "均衡速度与推理能力"),
                    AgySlashArgOption("opus", "Opus", "复杂任务高强度推理"),
                    AgySlashArgOption("haiku", "Haiku", "轻量快速响应")
                )),
                AgySlashCommand("/plan", "plan", "规划模式", "先制定分步计划再执行改动", "builtin", "claude", needsArgs = true),
                AgySlashCommand("/compact", "compact", "压缩上下文", "总结当前会话以释放上下文窗口", "builtin", "claude"),
                AgySlashCommand("/clear", "clear", "清空对话", "清理当前上下文重新开始对话", "builtin", "claude", confirm = true),
                AgySlashCommand("/config", "config", "配置与偏好", "打开交互设置面板调整偏好项", "builtin", "claude", interactiveTui = true),
                AgySlashCommand("/permissions", "permissions", "权限管理", "查看与调整工具调用审批权限规则", "builtin", "claude", interactiveTui = true),
                AgySlashCommand("/agents", "agents", "子代理管理", "查看与切换自定义 Agent 及子代理", "builtin", "claude", interactiveTui = true),
                AgySlashCommand("/hooks", "hooks", "Hook 管理", "查看或配置生命周期事件 Hook", "builtin", "claude", interactiveTui = true),
                AgySlashCommand("/theme", "theme", "切换终端主题", "交互选择 CLI 终端配色主题", "builtin", "claude", interactiveTui = true),
                AgySlashCommand("/rewind", "rewind", "回退检查点", "交互回退到先前的对话与代码检查点", "builtin", "claude", interactiveTui = true),
                AgySlashCommand("/context", "context", "上下文用量", "查看当前会话 Token 与上下文分布", "builtin", "claude", interactiveTui = true),
                AgySlashCommand("/cost", "cost", "费用统计", "查看本次会话的 Token 消耗与费用", "builtin", "claude", interactiveTui = true),
                AgySlashCommand("/review", "review", "代码评审", "对当前改动或 PR 进行代码审查", "builtin", "claude", needsArgs = true),
                AgySlashCommand("/memory", "memory", "记忆管理", "查看或编辑 CLAUDE.md 持久化记忆", "builtin", "claude", interactiveTui = true),
                AgySlashCommand("/status", "status", "会话状态", "查看版本、模型、账号与连接状态", "builtin", "claude", interactiveTui = true),
                AgySlashCommand("/doctor", "doctor", "环境自检", "检查 Claude Code 安装与配置健康状态", "builtin", "claude", interactiveTui = true),
                AgySlashCommand("/init", "init", "初始化项目指南", "为当前仓库生成 CLAUDE.md 项目规范", "builtin", "claude"),
                AgySlashCommand("/help", "help", "查看帮助", "显示所有可用斜杠命令与快捷键", "builtin", "claude", interactiveTui = true),
                AgySlashCommand("/exit", "exit", "退出会话", "退出当前终端里的 CLI 会话", "builtin", "claude", confirm = true),
                AgySlashCommand("/rename", "rename", "名称与别名", "修改会话别名（用于 @ 提及）或自定义/自动更新标题", "builtin", "app")
            )
            "codex" -> listOf(
                AgySlashCommand("/resume", "resume", "恢复 / 搜索历史会话", "打开交互列表搜索并恢复历史会话", "builtin", "codex", interactiveTui = true),
                BTW_BUILTIN_COMMAND,
                AgySlashCommand("/new", "new", "新建对话", "开启一个全新的空白会话", "builtin", "codex", confirm = true),
                AgySlashCommand("/clear", "clear", "清空对话", "清理当前上下文重新开始", "builtin", "codex", confirm = true),
                AgySlashCommand("/compact", "compact", "压缩上下文", "总结历史消息释放上下文窗口", "builtin", "codex"),
                AgySlashCommand("/model", "model", "切换模型", "交互切换推理模型与思考强度", "builtin", "codex", interactiveTui = true),
                AgySlashCommand("/approvals", "approvals", "审批模式", "调整命令执行与文件写入审批策略", "builtin", "codex", needsArgs = true, interactiveTui = true, args = listOf(
                    AgySlashArgOption("suggest", "建议模式", "执行前询问确认"),
                    AgySlashArgOption("auto-edit", "自动编辑", "自动改文件，命令需确认"),
                    AgySlashArgOption("full-auto", "全自动", "沙箱内自动执行命令与修改")
                )),
                AgySlashCommand("/permissions", "permissions", "权限与沙箱", "查看或调整沙箱与审批策略", "builtin", "codex", interactiveTui = true),
                AgySlashCommand("/mcp", "mcp", "MCP 服务管理", "查看或管理已配置的 MCP Server", "builtin", "codex", needsArgs = true, interactiveTui = true, args = mcpArgs),
                AgySlashCommand("/diff", "diff", "查看 Git Diff", "展示当前工作区未提交的改动差异", "builtin", "codex", interactiveTui = true),
                AgySlashCommand("/review", "review", "代码评审", "审查当前分支或工作区改动", "builtin", "codex", needsArgs = true),
                AgySlashCommand("/status", "status", "会话状态", "查看模型、上下文与工作目录状态", "builtin", "codex", interactiveTui = true),
                AgySlashCommand("/exit", "exit", "退出会话", "退出当前终端里的 Codex 会话", "builtin", "codex", confirm = true),
                AgySlashCommand("/rename", "rename", "名称与别名", "修改会话别名（用于 @ 提及）或自定义/自动更新标题", "builtin", "app")
            )
            "pi" -> listOf(
                AgySlashCommand("/resume", "resume", "恢复 / 搜索历史会话", "打开交互列表搜索并切换历史会话", "builtin", "pi", interactiveTui = true),
                BTW_BUILTIN_COMMAND,
                AgySlashCommand("/new", "new", "新建对话", "开启全新空白会话", "builtin", "pi", confirm = true),
                AgySlashCommand("/compact", "compact", "压缩上下文", "压缩当前上下文历史", "builtin", "pi"),
                AgySlashCommand("/model", "model", "切换模型", "交互查看或切换当前模型", "builtin", "pi", interactiveTui = true),
                AgySlashCommand("/settings", "settings", "配置偏好", "打开交互设置面板调整选项", "builtin", "pi", interactiveTui = true),
                AgySlashCommand("/session", "session", "会话信息", "查看当前会话路径与统计信息", "builtin", "pi", interactiveTui = true),
                AgySlashCommand("/tree", "tree", "会话分支树", "交互浏览并切换会话分支树", "builtin", "pi", interactiveTui = true),
                AgySlashCommand("/fork", "fork", "分叉会话", "交互选择节点分叉出新会话", "builtin", "pi", interactiveTui = true),
                AgySlashCommand("/reload", "reload", "重载配置与扩展", "重新加载本地 Skill、扩展与主题", "builtin", "pi"),
                AgySlashCommand("/hotkeys", "hotkeys", "查看快捷键", "显示终端内置快捷键列表", "builtin", "pi", interactiveTui = true),
                AgySlashCommand("/exit", "exit", "退出会话", "退出当前终端里的 Pi 会话", "builtin", "pi", confirm = true),
                AgySlashCommand("/rename", "rename", "名称与别名", "修改会话别名（用于 @ 提及）或自定义/自动更新标题", "builtin", "app")
            )
            "astudio" -> listOf(
                BTW_BUILTIN_COMMAND,
                AgySlashCommand("/rename", "rename", "名称与别名", "修改会话别名（用于 @ 提及）或自定义/自动更新标题", "builtin", "app")
            )
            else -> listOf(
                AgySlashCommand("/resume", "resume", "恢复 / 搜索历史会话", "打开终端交互会话选择器，支持搜索、分组与切换", "builtin", "agy", interactiveTui = true),
                BTW_BUILTIN_COMMAND,
                AgySlashCommand("/mcp", "mcp", "MCP 服务管理", "查看、重启、启用或禁用 MCP Server", "builtin", "agy", needsArgs = true, interactiveTui = true, args = mcpArgs),
                AgySlashCommand("/model", "model", "切换模型", "打开交互列表切换当前对话使用的模型与思考强度", "builtin", "agy", interactiveTui = true),
                AgySlashCommand("/plan", "plan", "规划模式", "复杂任务先做分步方案设计再执行", "builtin", "agy", needsArgs = true),
                AgySlashCommand("/boost", "boost", "深度模式", "深度思考、多视角分析与严格验证", "builtin", "agy", needsArgs = true),
                AgySlashCommand("/grill-me", "grill-me", "需求澄清", "通过交互式追问对齐关键设计决策", "builtin", "agy", needsArgs = true),
                AgySlashCommand("/goal", "goal", "长程目标模式", "持续推进直至目标彻底完成", "builtin", "agy", needsArgs = true),
                AgySlashCommand("/compact", "compact", "压缩上下文", "总结历史上下文以释放窗口空间", "builtin", "agy"),
                AgySlashCommand("/new", "new", "新建对话", "在当前终端开启全新空白对话", "builtin", "agy", confirm = true),
                AgySlashCommand("/clear", "clear", "清空对话", "清理当前会话上下文重新开始", "builtin", "agy", confirm = true),
                AgySlashCommand("/config", "config", "交互配置面板", "打开全屏配置面板修改 settings.json 偏好项", "builtin", "agy", interactiveTui = true),
                AgySlashCommand("/settings", "settings", "打开设置面板", "同 /config，交互调整 CLI 偏好、权限与界面", "builtin", "agy", interactiveTui = true),
                AgySlashCommand("/permissions", "permissions", "权限与沙箱管理", "交互配置工具调用权限、审批边界与沙箱规则", "builtin", "agy", interactiveTui = true),
                AgySlashCommand("/agents", "agents", "Agent 管理面板", "切换自定义 Agent 或查看后台子代理", "builtin", "agy", interactiveTui = true),
                AgySlashCommand("/skills", "skills", "查看已加载 Skill", "打开列表查看与检索当前工作区可用 Skill", "builtin", "agy", interactiveTui = true),
                AgySlashCommand("/hooks", "hooks", "Hook 钩子管理", "查看与配置工具执行生命周期 Hook", "builtin", "agy", interactiveTui = true),
                AgySlashCommand("/plugin", "plugin", "插件管理", "安装、启用、禁用或查看已装插件", "builtin", "agy", needsArgs = true, interactiveTui = true, args = listOf(
                    AgySlashArgOption("list", "列出插件", "查看已安装的插件清单"),
                    AgySlashArgOption("install", "安装插件", "安装指定插件"),
                    AgySlashArgOption("uninstall", "卸载插件", "卸载指定插件"),
                    AgySlashArgOption("enable", "启用插件", "启用指定插件"),
                    AgySlashArgOption("disable", "禁用插件", "禁用指定插件")
                )),
                AgySlashCommand("/theme", "theme", "切换终端主题", "交互选择 CLI 终端配色主题", "builtin", "agy", interactiveTui = true, args = listOf(
                    AgySlashArgOption("system", "跟随系统", "自动适配系统明暗主题"),
                    AgySlashArgOption("light", "浅色主题", "切换为浅色配色"),
                    AgySlashArgOption("dark", "深色主题", "切换为深色配色")
                )),
                AgySlashCommand("/usage", "usage", "用量与额度统计", "查看当前账号配额、5 小时/周用量汇总", "builtin", "agy", interactiveTui = true),
                AgySlashCommand("/credits", "credits", "AI 积分余额", "查看剩余 AI Credits 及充值入口", "builtin", "agy", interactiveTui = true),
                AgySlashCommand("/statusline", "statusline", "状态栏配置", "交互开关或定制终端底部状态栏元素", "builtin", "agy", interactiveTui = true),
                AgySlashCommand("/title", "title", "终端标题配置", "配置动态窗口标题或自定义标题脚本", "builtin", "agy", interactiveTui = true),
                AgySlashCommand("/schedule", "schedule", "定时与周期任务", "设置一次性定时器或周期巡检计划", "builtin", "agy", needsArgs = true),
                AgySlashCommand("/browser", "browser", "浏览器模式", "搜索网页或自动化交互 Web 应用", "builtin", "agy", needsArgs = true),
                AgySlashCommand("/teamwork", "teamwork", "团队多代理模式", "大型任务拆分给多个自治代理协同完成", "builtin", "agy", needsArgs = true),
                AgySlashCommand("/learn", "learn", "沉淀规则经验", "把刚解决的偏好或规则持久化到记忆中", "builtin", "agy", needsArgs = true),
                AgySlashCommand("/help", "help", "帮助与快捷键", "显示全部可用斜杠命令与快捷键列表", "builtin", "agy", interactiveTui = true),
                AgySlashCommand("/exit", "exit", "退出会话", "退出当前终端里的 CLI 会话", "builtin", "agy", confirm = true),
                AgySlashCommand("/rename", "rename", "名称与别名", "修改会话别名（用于 @ 提及）或自定义/自动更新标题", "builtin", "app")
            )
        }
    }

    data class SuggestionRow(
        val primary: String,
        val badge: String,
        val title: String,
        val description: String,
        val replacementText: String,
        val hasNextStage: Boolean = false,
        val isRenameAction: Boolean = false,
        val replaceStart: Int = -1,
        val replaceEnd: Int = -1,
        val isSectionHeader: Boolean = false,
        val isCrossHostStage2Trigger: Boolean = false,
        val isDisabled: Boolean = false,
        val isDangerHeader: Boolean = false,
        val fedStage2Action: String = "",
        val fedStage2HostHandle: String = "",
        val stateKey: String = "",
        val roleBadge: String = "",
        val tierBadge: String = ""
    )

    sealed class CrossHostMentionStage {
        data object None : CrossHostMentionStage()
        /** Input contains `@seg1/...` where `seg1` is NOT a locally paired host (e.g. `@types/node`) -> silently close with zero network calls. */
        data object UnpairedSlashToken : CrossHostMentionStage()
        data class Stage2(
            val token: MentionToken,
            val host: FedHostStatusView,
            val sessionQuery: String
        ) : CrossHostMentionStage()
    }

    /**
     * Checks whether the active `@` token is in Stage 2 (`@<paired_host>/<sessionQuery>`).
     * Strictly matches only locally paired host handles (zero false positive on `@types/node`).
     */
    fun detectCrossHostMentionStage(
        rawText: String,
        cursorPos: Int,
        pairedHosts: List<FedHostStatusView>
    ): CrossHostMentionStage {
        val tok = extractMentionToken(rawText, cursorPos) ?: return CrossHostMentionStage.None
        if (tok.hasHashPrefix) return CrossHostMentionStage.None
        val rawAfter = rawText.substring(tok.atIndex + 1, tok.endIndex)
        val slash = rawAfter.indexOf('/')
        if (slash < 0) return CrossHostMentionStage.None
        val seg1 = rawAfter.substring(0, slash)
        val matched = FedUiHelper.matchPairedCrossHost(seg1, pairedHosts)
            ?: return CrossHostMentionStage.UnpairedSlashToken
        val sessionQ = rawAfter.substring(slash + 1).lowercase(Locale.ROOT)
        return CrossHostMentionStage.Stage2(
            token = tok,
            host = matched,
            sessionQuery = sessionQ
        )
    }

    /**
     * Dual-group Stage 1 "@" mention resolver:
     * Group 1: Local active sessions (always prioritized)
     * Group 2: Locally paired cross-host peers (only when [pairedHosts] is non-empty)
     */
    fun resolveDualGroupMentions(
        rawText: String,
        cursorPos: Int,
        currentConvId: String,
        currentBoundPid: Long,
        tabs: List<AgyTabSummary>,
        pairedHosts: List<FedHostStatusView>,
        lockdown: Boolean = false
    ): SuggestionResult? {
        val token = extractMentionToken(rawText, cursorPos) ?: return null
        val localRes = resolveSessionMentions(rawText, cursorPos, currentConvId, currentBoundPid, tabs)
        val localRows = localRes?.rows.orEmpty()

        val hostRows = if (!token.hasHashPrefix && pairedHosts.isNotEmpty()) {
            val q = token.query
            pairedHosts.filter { h ->
                val hl = h.handle.trim().lowercase(Locale.ROOT)
                q.isEmpty() || hl.startsWith(q) || hl.contains(q)
            }.take(6).map { h ->
                val desc = FedUiHelper.describeFedHostStatus(h)
                SuggestionRow(
                    primary = "@${h.handle}/",
                    badge = if (lockdown) "急停中" else desc.transportBadge.ifBlank { desc.label },
                    title = if (lockdown) "跨机已急停（不可派发）" else "跨主机 · ${desc.label}",
                    description = if (lockdown) "全局急停生效中，请先在「跨主机协同与互信」解除急停" else "选择后展开 @${h.handle} 已暴露会话 · ${desc.detail}",
                    replacementText = if (lockdown) "" else "@${h.handle}/",
                    hasNextStage = !lockdown,
                    replaceStart = token.atIndex,
                    replaceEnd = token.endIndex,
                    isCrossHostStage2Trigger = !lockdown,
                    isDisabled = lockdown
                )
            }
        } else {
            emptyList()
        }

        if (localRows.isEmpty() && hostRows.isEmpty()) return null
        if (hostRows.isEmpty()) return localRes

        val combined = mutableListOf<SuggestionRow>()
        if (localRows.isNotEmpty()) {
            combined.add(
                SuggestionRow(
                    primary = "本机会话 (${localRows.size})",
                    badge = "",
                    title = "",
                    description = "",
                    replacementText = "",
                    isSectionHeader = true
                )
            )
            combined.addAll(localRows)
        }
        combined.add(
            SuggestionRow(
                primary = if (lockdown) "跨机主机 · 急停生效中（已禁发）" else "跨机主机 · 已配对 (${hostRows.size})",
                badge = "",
                title = "",
                description = "",
                replacementText = "",
                isSectionHeader = true,
                isDangerHeader = lockdown
            )
        )
        combined.addAll(hostRows)

        val header = if (token.query.isEmpty()) {
            "提及本机会话或跨主机（${localRows.size} 本机 · ${hostRows.size} 跨机）"
        } else {
            "@ 匹配 \"${token.query}\"（${localRows.size} 本机 · ${hostRows.size} 跨机）"
        }
        return SuggestionResult(headerTitle = header, rows = combined)
    }

    /**
     * Stage 2 resolver for `@<paired_host>/<sessionQuery>` using remote exposed sessions.
     */
    fun resolveCrossHostStage2Suggestions(
        stage: CrossHostMentionStage.Stage2,
        sessions: List<FedExposedSessionSummary>?,
        loading: Boolean = false,
        errorMsg: String = ""
    ): SuggestionResult {
        val hostHandle = stage.host.handle
        val header = "跨机 · @$hostHandle 已暴露会话"
        val backRow = SuggestionRow(
            primary = "← 返回 @ 列表",
            badge = "返回",
            title = "切换本机会话或其他主机",
            description = "",
            replacementText = "@",
            hasNextStage = true,
            replaceStart = stage.token.atIndex,
            replaceEnd = stage.token.endIndex,
            fedStage2Action = "back",
            fedStage2HostHandle = hostHandle
        )
        if (loading && sessions == null) {
            return SuggestionResult(
                headerTitle = "$header（正在查询…）",
                rows = listOf(
                    backRow,
                    SuggestionRow(
                        primary = "正在向 @$hostHandle 查询已暴露会话…",
                        badge = "",
                        title = "",
                        description = "",
                        replacementText = "",
                        isSectionHeader = true
                    )
                )
            )
        }
        if (errorMsg.isNotBlank() && sessions.isNullOrEmpty()) {
            return SuggestionResult(
                headerTitle = "$header（查询失败）",
                rows = listOf(
                    backRow,
                    SuggestionRow(
                        primary = "↻ 重试查询 @$hostHandle",
                        badge = "重试",
                        title = errorMsg,
                        description = "点击立即重新拉取对端已暴露会话",
                        replacementText = "",
                        fedStage2Action = "retry",
                        fedStage2HostHandle = hostHandle
                    )
                )
            )
        }
        val list = sessions.orEmpty()
        val q = stage.sessionQuery
        val filtered = list.filter { s ->
            if (q.isEmpty()) return@filter true
            s.alias.lowercase(Locale.ROOT).contains(q) ||
                s.shortCode.lowercase(Locale.ROOT).contains(q) ||
                s.title.lowercase(Locale.ROOT).contains(q) ||
                s.workspaceName.lowercase(Locale.ROOT).contains(q) ||
                s.sessionKey.lowercase(Locale.ROOT).contains(q)
        }.sortedWith(
            compareBy<FedExposedSessionSummary>(
                { MentionStateHelper.mentionStateRank(it.runState, it.busy) },
                { it.alias.ifBlank { it.shortCode.ifBlank { it.sessionKey } }.lowercase(Locale.ROOT) }
            )
        ).take(8)

        val refreshRow = SuggestionRow(
            primary = "↻ 刷新 @$hostHandle 会话",
            badge = "刷新",
            title = "实时同步对端暴露列表",
            description = "",
            replacementText = "",
            fedStage2Action = "refresh",
            fedStage2HostHandle = hostHandle
        )
        if (filtered.isEmpty()) {
            return SuggestionResult(
                headerTitle = header,
                rows = listOf(
                    backRow,
                    SuggestionRow(
                        primary = if (list.isEmpty()) "@$hostHandle 当前没有已开启跨机暴露的会话" else "未匹配到符合 \"$q\" 的远端会话",
                        badge = "",
                        title = "",
                        description = "",
                        replacementText = "",
                        isSectionHeader = true
                    ),
                    refreshRow
                )
            )
        }
        val rows = buildList {
            add(backRow)
            for (s in filtered) {
                val seg = s.alias.trim().ifEmpty { s.shortCode.trim().ifEmpty { s.sessionKey.trim() } }
                val tierLabel = FedUiHelper.tierShortLabel(s.tier) + if (s.unsafeSoftCli) "(软)" else ""
                val normState = MentionStateHelper.normalizeStateKey(s.runState, s.busy)
                val stateLabel = MentionStateHelper.label(normState)
                val roleBadge = s.roleBadge.trim()
                val descParts = mutableListOf<String>()
                if (s.workspaceName.isNotBlank()) descParts.add(s.workspaceName)
                descParts.add(FedUiHelper.tierFullLabel(s.tier))
                add(
                    SuggestionRow(
                        primary = "@$hostHandle/$seg",
                        badge = "$tierLabel · $stateLabel",
                        title = s.title.ifBlank { seg },
                        description = descParts.joinToString(" · "),
                        replacementText = "@$hostHandle/$seg ",
                        hasNextStage = false,
                        replaceStart = stage.token.atIndex,
                        replaceEnd = stage.token.endIndex,
                        stateKey = normState,
                        roleBadge = roleBadge,
                        tierBadge = tierLabel
                    )
                )
            }
            add(refreshRow)
        }
        return SuggestionResult(headerTitle = "$header (${filtered.size})", rows = rows)
    }

    data class MentionToken(
        val atIndex: Int,
        val endIndex: Int,
        val query: String,
        val hasHashPrefix: Boolean = false
    )

    /**
     * Detects an active "@" mention token ending at [cursorPos] (e.g. "@", "@c6", "通知 @#c6", "@安卓").
     * Ignores email-like patterns such as "foo@bar.com" where "@" is preceded by a word character.
     */
    fun extractMentionToken(rawText: String, cursorPos: Int): MentionToken? {
        if (rawText.isEmpty()) return null
        val cursor = cursorPos.coerceIn(0, rawText.length)
        if (cursor <= 0) return null
        var idx = cursor - 1
        while (idx >= 0) {
            val ch = rawText[idx]
            if (ch.isWhitespace()) return null
            if (ch == '@') {
                if (idx > 0) {
                    val prev = rawText[idx - 1]
                    val isAsciiEmailLocal = (prev in 'a'..'z') || (prev in 'A'..'Z') || (prev in '0'..'9') ||
                        prev == '_' || prev == '.' || prev == '-' || prev == '+' || prev == '@'
                    if (isAsciiEmailLocal) {
                        return null
                    }
                }
                val after = rawText.substring(idx + 1, cursor)
                if (after.contains('@')) return null
                val hasHash = after.startsWith("#")
                return MentionToken(
                    atIndex = idx,
                    endIndex = cursor,
                    query = after.removePrefix("#").lowercase(Locale.ROOT),
                    hasHashPrefix = hasHash
                )
            }
            idx--
        }
        return null
    }

    fun effectiveProvider(tab: AgyTabSummary): String {
        val raw = tab.provider.trim()
        if (raw.isNotEmpty()) return raw
        return if (tab.conversationId.contains(':')) {
            tab.conversationId.substringBefore(':').trim()
        } else {
            ""
        }
    }

    fun providerDisplayLabel(provider: String): String {
        return when (provider.trim().lowercase(Locale.ROOT)) {
            "agy", "antigravity" -> "AGY"
            "agy-desktop" -> "AGY Desktop"
            "claude" -> "Claude"
            "codex" -> "Codex"
            "pi" -> "Pi"
            "astudio" -> "AStudio"
            "" -> "Agent"
            else -> provider.trim().uppercase(Locale.ROOT)
        }
    }

    fun sessionStateLabel(runState: String): String = MentionStateHelper.label(runState)

    private val genericShellTitles = setOf(
        "pwsh", "powershell", "windows powershell", "cmd", "command prompt",
        "bash", "zsh", "sh", "fish", "dash", "ksh", "tcsh",
        "wt", "windows terminal", "mintty", "terminal"
    )

    private val reservedAliasWords = setOf(
        "all", "self", "here", "everyone", "list", "set", "show", "get", "clear"
    )

    private val spinnerPrefixChars = "⟳↻⏳🔄⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⠁⠂⠐⠈⠠⠄◐◓◑◒✶✻✽✢"

    private fun isAStudioVirtualPid(pid: Long): Boolean = pid in 0x7F000000L..0x7FFFFFFFL

    private fun stripLeadingSpinners(raw: String): String {
        var s = raw.trim()
        while (s.isNotEmpty() && spinnerPrefixChars.indexOf(s[0]) >= 0) {
            s = s.substring(1).trimStart()
        }
        return s
    }

    private fun isGenericBlankTitle(raw: String): Boolean {
        var s = stripLeadingSpinners(raw).lowercase(Locale.ROOT)
        if (s.startsWith("administrator:")) s = s.removePrefix("administrator:").trim()
        if (s.startsWith("管理员:")) s = s.removePrefix("管理员:").trim()
        s = s.trimStart('-')
        if (s.isEmpty()) return true
        val trimmedPath = s.trimEnd('/', '\\')
        val base = trimmedPath.substringAfterLast('/').substringAfterLast('\\')
        val noExe = base.removeSuffix(".exe")
        return noExe in genericShellTitles || s.removeSuffix(".exe") in genericShellTitles
    }

    private fun sanitizeFallbackMentionLabel(raw: String): String {
        var s = stripLeadingSpinners(raw)
        if (s.isEmpty()) return ""
        val looksPath = (s.length >= 3 && s[0].isLetter() && s[1] == ':' && (s[2] == '\\' || s[2] == '/')) ||
            s.startsWith("/") || s.startsWith("~/") || s.contains('\\')
        if (looksPath) {
            val cleanPath = s.trimEnd('/', '\\')
            val lastSep = maxOf(cleanPath.lastIndexOf('/'), cleanPath.lastIndexOf('\\'))
            if (lastSep >= 0 && lastSep + 1 < cleanPath.length) {
                s = cleanPath.substring(lastSep + 1)
            }
        }
        val sb = StringBuilder()
        var pendingSep = false
        var lastAscii = false
        for (ch in s) {
            val isAllowed = ch.isLetterOrDigit() || ch == '_' || ch == '-'
            if (isAllowed) {
                if (pendingSep && sb.isNotEmpty() && lastAscii && ch.code < 0x80 &&
                    sb[sb.length - 1] != '-' && sb[sb.length - 1] != '_'
                ) {
                    if (sb.length + 2 > 16) break
                    sb.append('-')
                } else if (sb.length >= 16) {
                    break
                }
                sb.append(ch)
                pendingSep = false
                lastAscii = ch.code < 0x80
                if (sb.length >= 16) break
            } else if (sb.isNotEmpty()) {
                pendingSep = true
            }
        }
        val res = sb.toString().trim('-', '_')
        if (res.isEmpty()) return ""
        if (res.lowercase(Locale.ROOT) in reservedAliasWords) return ""
        if (res.all { it.isDigit() }) return ""
        if (res.length == 4 && res.all { it in '0'..'9' || it in 'a'..'f' || it in 'A'..'F' }) return ""
        return res
    }

    fun blankTabMentionLabel(tab: AgyTabSummary): String {
        val serverLabel = tab.mentionLabel.trim()
        if (serverLabel.isNotEmpty()) return serverLabel
        val title = stripLeadingSpinners(tab.title)
        if (!isGenericBlankTitle(title)) {
            val fromTitle = sanitizeFallbackMentionLabel(title)
            if (fromTitle.isNotEmpty()) return fromTitle
        }
        val fromCwd = sanitizeFallbackMentionLabel(tab.cwd)
        if (fromCwd.isNotEmpty()) return fromCwd
        return when (effectiveProvider(tab).lowercase(Locale.ROOT)) {
            "agy", "antigravity", "agy-desktop" -> "AGY"
            "claude" -> "Claude"
            "codex" -> "Codex"
            "pi" -> "Pi"
            else -> "新会话"
        }
    }

    private fun shortSessionCodePure(conversationId: String): String {
        val raw = conversationId.substringAfter(':').trim()
        if (raw.isEmpty()) return ""
        val clean = raw.filter { it.isLetterOrDigit() }.lowercase(Locale.US)
        if (clean.isEmpty()) return ""
        return "#${clean.take(4)}"
    }

    /**
     * Returns all other active AI Agent tabs (AGY / Claude / Codex / Pi) eligible for "@" mention,
     * including brand-new unprompted Agent tabs (identified by title-derived mentionLabel rather
     * than raw PID), sorted idle-first (空闲 -> 等待中 -> 运行中 -> 待处理 -> 异常) and PID.
     */
    fun eligibleMentionTabs(
        currentConvId: String,
        currentBoundPid: Long,
        tabs: List<AgyTabSummary>
    ): List<Pair<String, AgyTabSummary>> {
        return tabs.mapNotNull { tab ->
            if (!tab.hasAgy) return@mapNotNull null
            if (tab.conversationId.isBlank()) {
                if (tab.wtPid <= 0L || isAStudioVirtualPid(tab.wtPid) ||
                    effectiveProvider(tab).equals("astudio", ignoreCase = true)
                ) {
                    return@mapNotNull null
                }
            }
            if (currentConvId.isNotBlank() && tab.conversationId == currentConvId) return@mapNotNull null
            if (currentBoundPid > 0L && tab.wtPid == currentBoundPid) return@mapNotNull null
            val code = when {
                tab.conversationId.isNotBlank() -> shortSessionCodePure(tab.conversationId)
                tab.alias.isNotBlank() -> ""
                else -> blankTabMentionLabel(tab)
            }
            if (code.isEmpty() && tab.alias.isBlank()) return@mapNotNull null
            code to tab
        }.sortedWith(
            compareBy<Pair<String, AgyTabSummary>>(
                { (_, t) -> MentionStateHelper.mentionStateRank(t.runState) },
                { (_, t) -> t.wtPid }
            )
        )
    }

    /**
     * Resolves real-time "@" active-session mention suggestions across all supported AI Agent CLIs
     * (AGY / Claude / Codex / Pi / AStudio), prioritizing `tab.alias` and blank-tab title mention
     * labels at Tier-0 and inserting `@alias `, `@#xxxx `, or `@<mentionLabel> `.
     */
    fun resolveSessionMentions(
        rawText: String,
        cursorPos: Int,
        currentConvId: String,
        currentBoundPid: Long,
        tabs: List<AgyTabSummary>
    ): SuggestionResult? {
        val token = extractMentionToken(rawText, cursorPos) ?: return null
        val q = token.query
        val candidates = eligibleMentionTabs(currentConvId, currentBoundPid, tabs).mapNotNull { (code, tab) ->
            val isBlankTab = tab.conversationId.isBlank()
            val cleanAlias = tab.alias.trim()
            val aliasLower = cleanAlias.lowercase(Locale.ROOT)
            val bareCode = code.removePrefix("#").lowercase(Locale.ROOT)
            val titleLower = tab.title.lowercase(Locale.ROOT)
            val cwdLower = tab.cwd.lowercase(Locale.ROOT)
            val roleLower = tab.role?.badge.orEmpty().lowercase(Locale.ROOT)
            val effProv = effectiveProvider(tab)
            val provLower = effProv.lowercase(Locale.ROOT)
            val provLabelLower = providerDisplayLabel(effProv).lowercase(Locale.ROOT)
            val matchTier = when {
                q.isEmpty() -> when {
                    cleanAlias.isNotEmpty() -> 0
                    !isBlankTab -> 1
                    else -> 2
                }
                !token.hasHashPrefix && aliasLower.isNotEmpty() && aliasLower.startsWith(q) -> 0
                !token.hasHashPrefix && isBlankTab && cleanAlias.isEmpty() && bareCode.isNotEmpty() && bareCode.startsWith(q) -> 0
                token.hasHashPrefix && !isBlankTab && bareCode.startsWith(q) -> 0
                !token.hasHashPrefix && aliasLower.isNotEmpty() && aliasLower.contains(q) -> 1
                !token.hasHashPrefix && isBlankTab && cleanAlias.isEmpty() && bareCode.isNotEmpty() && bareCode.contains(q) -> 1
                !isBlankTab && bareCode.startsWith(q) -> 1
                !isBlankTab && bareCode.contains(q) -> 2
                provLower.startsWith(q) || provLabelLower.startsWith(q) -> 2
                roleLower.isNotEmpty() && roleLower.contains(q) -> 2
                titleLower.contains(q) -> 3
                cwdLower.contains(q) -> 4
                else -> return@mapNotNull null
            }
            val stateTier = MentionStateHelper.mentionStateRank(tab.runState)
            Triple(matchTier * 10 + stateTier, code, tab)
        }.sortedWith(
            compareBy<Triple<Int, String, AgyTabSummary>>({ it.first }, { it.third.wtPid })
        ).take(8)

        if (candidates.isEmpty()) return null
        val rows = candidates.map { (_, code, tab) ->
            val isBlankTab = tab.conversationId.isBlank()
            val cleanAlias = tab.alias.trim()
            val roleBadge = tab.role?.badge?.trim().orEmpty()
            val normState = MentionStateHelper.normalizeStateKey(tab.runState)
            val agentLabel = providerDisplayLabel(effectiveProvider(tab))
            val fallbackTitle = tab.cwd.substringAfterLast('\\').substringAfterLast('/')
                .ifBlank { code.removePrefix("#").ifBlank { cleanAlias.ifBlank { "新对话" } } }
            val title = tab.title.ifBlank { fallbackTitle }
            val reason = tab.stateReason.trim()
            val desc = buildString {
                append(agentLabel)
                if (isBlankTab && normState == MentionStateHelper.STATE_IDLE) {
                    append(" · 待首轮对话")
                }
                if (reason.isNotEmpty()) append(" · $reason")
                if (tab.cwd.isNotBlank()) append(" · ${tab.cwd}")
            }
            val primaryLabel = if (cleanAlias.isNotEmpty()) {
                when {
                    code.isNotEmpty() -> "@$cleanAlias · $code"
                    else -> "@$cleanAlias"
                }
            } else {
                "@$code"
            }
            val insertToken = if (cleanAlias.isNotEmpty()) "@$cleanAlias " else "@$code "
            SuggestionRow(
                primary = primaryLabel,
                badge = roleBadge,
                title = title,
                description = desc,
                replacementText = insertToken,
                hasNextStage = false,
                replaceStart = token.atIndex,
                replaceEnd = token.endIndex,
                stateKey = normState,
                roleBadge = roleBadge
            )
        }
        val header = if (q.isEmpty()) {
            "提及活跃会话（匹配别名 / #短码 / 标题 · ${rows.size}）"
        } else {
            "@ 匹配 \"$q\" (${rows.size})"
        }
        return SuggestionResult(headerTitle = header, rows = rows)
    }

    data class SuggestionResult(
        val headerTitle: String,
        val rows: List<SuggestionRow>
    )

    /**
     * Normalizes a leading full-width Chinese slash `／` (U+FF0F) to ASCII `/` so mobile IME users
     * typing `／` trigger slash command completion seamlessly.
     */
    fun normalizeLeadingSlash(raw: String): String {
        val trimmedStart = raw.trimStart()
        return if (trimmedStart.startsWith('\uFF0F')) {
            "/" + trimmedStart.substring(1)
        } else {
            trimmedStart
        }
    }

    /**
     * Resolves real-time inline suggestions for the current composer text.
     * Returns null when the input is not in a slash command / argument completion state.
     */
    fun resolveSuggestions(rawText: String, catalog: List<AgySlashCommand>): SuggestionResult? {
        if (rawText.isEmpty() || rawText.contains('\n')) return null
        val trimmedStart = normalizeLeadingSlash(rawText)
        if (!trimmedStart.startsWith("/")) return null
        if (catalog.isEmpty()) return null

        val endsWithSpace = trimmedStart.last().isWhitespace()
        val tokens = trimmedStart.trim().split(Regex("\\s+")).filter { it.isNotEmpty() }
        if (tokens.isEmpty()) return null

        // Stage 1: completing the "/command" token itself (no trailing space yet).
        if (tokens.size == 1 && !endsWithSpace) {
            val q = tokens[0].removePrefix("/").lowercase(Locale.ROOT)
            val ranked = catalog.mapNotNull { cmd ->
                val n = cmd.name.lowercase(Locale.ROOT)
                val t = cmd.title.lowercase(Locale.ROOT)
                val d = cmd.description.lowercase(Locale.ROOT)
                val matchTier = when {
                    q.isEmpty() -> 0
                    n == q -> 0
                    n.startsWith(q) -> 1
                    n.contains(q) -> 2
                    t.contains(q) || d.contains(q) -> 3
                    else -> return@mapNotNull null
                }
                val catTier = when {
                    cmd.category == "builtin" -> 0
                    cmd.source == "workspace" -> 1
                    cmd.source == "user" -> 2
                    else -> 3
                }
                Triple(matchTier * 10 + catTier, n, cmd)
            }.sortedWith(compareBy<Triple<Int, String, AgySlashCommand>>({ it.first }, { it.second }))
                .take(14)
                .map { it.third }

            if (ranked.isEmpty()) return null
            val rows = ranked.map { cmd ->
                val badge = when {
                    cmd.interactiveTui && cmd.args.isNotEmpty() -> "终端交互 · +参数"
                    cmd.interactiveTui -> "终端交互"
                    cmd.category == "builtin" && cmd.args.isNotEmpty() -> "内置 · +参数"
                    cmd.category == "builtin" -> "内置"
                    cmd.source == "workspace" -> "工作区"
                    cmd.category == "command" -> "命令"
                    cmd.source == "builtin" -> "内置 Skill"
                    else -> "Skill"
                }
                val insert = if (cmd.needsArgs || cmd.args.isNotEmpty()) "${cmd.command} " else cmd.command
                SuggestionRow(
                    primary = cmd.command,
                    badge = badge,
                    title = cmd.title,
                    description = cmd.description,
                    replacementText = insert,
                    hasNextStage = cmd.args.isNotEmpty(),
                    isRenameAction = cmd.command.equals("/rename", ignoreCase = true)
                )
            }
            val header = if (q.isEmpty()) {
                "斜杠指令与 Skill (${rows.size})"
            } else {
                "匹配 \"/$q\" (${rows.size})"
            }
            return SuggestionResult(headerTitle = header, rows = rows)
        }

        // Lookup matched command for Stage 2 / Stage 3 argument recommendations.
        val cmdName = tokens[0].removePrefix("/").lowercase(Locale.ROOT)
        val matchedCmd = catalog.firstOrNull { it.name.equals(cmdName, ignoreCase = true) } ?: return null
        if (matchedCmd.args.isEmpty()) return null

        // Stage 2: 1st argument after "/cmd " (e.g. "/mcp " or "/mcp res").
        if ((tokens.size == 1 && endsWithSpace) || (tokens.size == 2 && !endsWithSpace)) {
            val argQ = if (tokens.size == 2) tokens[1].lowercase(Locale.ROOT) else ""
            val filtered = filterArgs(matchedCmd.args, argQ)
            if (filtered.isEmpty()) return null
            val rows = filtered.map { opt ->
                val hasNext = opt.nextArgs.isNotEmpty()
                val insert = if (hasNext) "${matchedCmd.command} ${opt.value} " else "${matchedCmd.command} ${opt.value}"
                SuggestionRow(
                    primary = opt.value,
                    badge = if (hasNext) "子命令 ›" else "参数",
                    title = opt.title,
                    description = opt.description,
                    replacementText = insert,
                    hasNextStage = hasNext
                )
            }
            return SuggestionResult(
                headerTitle = "${matchedCmd.command} 参数推荐 (${rows.size})",
                rows = rows
            )
        }

        // Stage 3: 2nd argument after "/cmd <subcmd> " (e.g. "/mcp restart " or "/mcp disable rem").
        val subArg = matchedCmd.args.firstOrNull { it.value.equals(tokens[1], ignoreCase = true) }
        if (subArg != null && subArg.nextArgs.isNotEmpty()) {
            val afterSubcmd = trimmedStart.substring(tokens[0].length).trimStart()
            val afterSubArg = if (afterSubcmd.length > tokens[1].length) {
                afterSubcmd.substring(tokens[1].length)
            } else {
                ""
            }
            if (afterSubArg.isNotEmpty() && afterSubArg.first().isWhitespace()) {
                val subQ = afterSubArg.trimStart().lowercase(Locale.ROOT)
                val filtered = filterArgs(subArg.nextArgs, subQ)
                if (filtered.isNotEmpty()) {
                    val rows = filtered.map { opt ->
                        SuggestionRow(
                            primary = opt.value,
                            badge = "目标",
                            title = opt.title,
                            description = opt.description,
                            replacementText = "${matchedCmd.command} ${subArg.value} ${opt.value}",
                            hasNextStage = false
                        )
                    }
                    return SuggestionResult(
                        headerTitle = "${matchedCmd.command} ${subArg.value} 选择目标 (${rows.size})",
                        rows = rows
                    )
                }
            }
        }

        // Fallback for multi-word Stage 2 argument presets (e.g. "/winbuild go test").
        if (matchedCmd.args.any { it.value.contains(' ') }) {
            val remainderQ = trimmedStart.substring(tokens[0].length).trimStart().lowercase(Locale.ROOT)
            if (remainderQ.isNotEmpty()) {
                val filtered = filterArgs(matchedCmd.args, remainderQ)
                if (filtered.isNotEmpty()) {
                    val rows = filtered.map { opt ->
                        val hasNext = opt.nextArgs.isNotEmpty()
                        val insert = if (hasNext) "${matchedCmd.command} ${opt.value} " else "${matchedCmd.command} ${opt.value}"
                        SuggestionRow(
                            primary = opt.value,
                            badge = if (hasNext) "子命令 ›" else "参数",
                            title = opt.title,
                            description = opt.description,
                            replacementText = insert,
                            hasNextStage = hasNext
                        )
                    }
                    return SuggestionResult(
                        headerTitle = "${matchedCmd.command} 参数推荐 (${rows.size})",
                        rows = rows
                    )
                }
            }
        }

        return null
    }

    private fun filterArgs(options: List<AgySlashArgOption>, query: String): List<AgySlashArgOption> {
        if (query.isEmpty()) return options.take(14)
        return options.mapNotNull { opt ->
            val v = opt.value.lowercase(Locale.ROOT)
            val t = opt.title.lowercase(Locale.ROOT)
            val d = opt.description.lowercase(Locale.ROOT)
            val score = when {
                v == query -> 0
                v.startsWith(query) -> 1
                v.contains(query) -> 2
                t.contains(query) || d.contains(query) -> 3
                else -> return@mapNotNull null
            }
            score to opt
        }.sortedBy { it.first }
            .take(14)
            .map { it.second }
    }

    /**
     * Builds the compact 6dp colored dot + Chinese 5-state pill (WCAG 2.1 AA Day/Night) rendered
     * immediately after an Agent's `@alias` in both inline "@" suggestions and the "@" picker sheet.
     */
    fun buildMentionStatePillView(context: Context, stateKey: String): LinearLayout {
        val dp = context.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(context)
        val spec = MentionStateHelper.visualSpec(stateKey, isNight = night)
        val bgColor = Color.parseColor(spec.bgHex)
        val fgColor = Color.parseColor(spec.fgHex)
        val dotColor = Color.parseColor(spec.dotHex)

        val pill = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 999f * dp
                setColor(bgColor)
            }
            setPadding((6 * dp).toInt(), (1.5f * dp).toInt(), (7 * dp).toInt(), (1.5f * dp).toInt())
        }
        val dotSize = (6 * dp).toInt().coerceAtLeast(1)
        val dot = View(context).apply {
            background = GradientDrawable().apply {
                shape = GradientDrawable.OVAL
                setColor(dotColor)
            }
        }
        pill.addView(
            dot,
            LinearLayout.LayoutParams(dotSize, dotSize).apply {
                marginEnd = (4 * dp).toInt()
            }
        )
        pill.addView(TextView(context).apply {
            text = spec.label
            textSize = 10.5f
            setTypeface(null, Typeface.BOLD)
            maxLines = 1
            includeFontPadding = false
            setTextColor(fgColor)
        })
        return pill
    }

    fun renderInlineSuggestions(
        activity: Activity,
        container: LinearLayout,
        rows: List<SuggestionRow>,
        onPick: (SuggestionRow) -> Unit
    ) {
        container.removeAllViews()
        val dp = activity.resources.displayMetrics.density
        for (row in rows) {
            if (row.isSectionHeader) {
                container.addView(TextView(activity).apply {
                    text = row.primary
                    textSize = 11f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(
                        ContextCompat.getColor(
                            activity,
                            if (row.isDangerHeader) R.color.fed_red_text else R.color.text_muted
                        )
                    )
                    setPadding((4 * dp).toInt(), (4 * dp).toInt(), (4 * dp).toInt(), (3 * dp).toInt())
                })
                continue
            }
            val item = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                gravity = Gravity.CENTER_VERTICAL
                minimumHeight = (48 * dp).toInt()
                setBackgroundResource(R.drawable.bg_option_normal_ripple)
                setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                isClickable = !row.isDisabled
                isFocusable = !row.isDisabled
                alpha = if (row.isDisabled) 0.55f else 1f
                if (!row.isDisabled) {
                    setOnClickListener { onPick(row) }
                }
            }

            val topRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            val hasStatePill = row.stateKey.isNotEmpty()
            topRow.addView(TextView(activity).apply {
                text = row.primary
                textSize = 13.5f
                typeface = Typeface.MONOSPACE
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                maxWidth = ((if (hasStatePill) 132 else 180) * dp).toInt()
            })
            if (hasStatePill) {
                topRow.addView(
                    buildMentionStatePillView(activity, row.stateKey),
                    LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.WRAP_CONTENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    ).apply {
                        marginStart = (6 * dp).toInt()
                    }
                )
            }
            if (row.title.isNotBlank()) {
                topRow.addView(TextView(activity).apply {
                    text = "  ${row.title}"
                    textSize = 12.5f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            } else {
                topRow.addView(View(activity), LinearLayout.LayoutParams(0, 1, 1f))
            }
            // Right-side trailing badge: for mention rows, show role badge (or cross-host tier)
            // without ever overwriting the 5-state pill beside the name.
            val trailingBadge = if (hasStatePill) {
                row.roleBadge.ifBlank { row.tierBadge }
            } else {
                row.badge
            }
            if (trailingBadge.isNotBlank()) {
                topRow.addView(TextView(activity).apply {
                    text = trailingBadge
                    textSize = 10.5f
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                    maxWidth = (76 * dp).toInt()
                    setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                    setBackgroundResource(R.drawable.bg_badge_version)
                    setPadding((6 * dp).toInt(), (1.5f * dp).toInt(), (6 * dp).toInt(), (1.5f * dp).toInt())
                }, LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.WRAP_CONTENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply {
                    marginStart = (6 * dp).toInt()
                })
            }
            item.addView(topRow)

            if (row.description.isNotBlank()) {
                item.addView(TextView(activity).apply {
                    text = row.description
                    textSize = 11.5f
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                    setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                    setPadding(0, (2 * dp).toInt(), 0, 0)
                })
            }

            container.addView(
                item,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (5 * dp).toInt()
                }
            )
        }
    }

    /**
     * Searchable bottom sheet opened when tapping the "/" button in the composer toolbar.
     */
    fun showCatalogSheet(
        activity: Activity,
        catalog: List<AgySlashCommand>,
        onPickCommand: (AgySlashCommand) -> Unit
    ) {
        if (activity.isFinishing || activity.isDestroyed) return
        val dp = activity.resources.displayMetrics.density
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)

        val builtinCount = catalog.count { it.category == "builtin" }
        val skillCount = catalog.size - builtinCount
        val sub = if (skillCount > 0) {
            "内置指令 $builtinCount 项 · 已发现 Skill $skillCount 项（输入 / 也可实时补全）"
        } else {
            "Agent 内置斜杠指令（输入 / 即可实时补全与推荐参数）"
        }
        root.addView(ThemeHelper.createSheetHeader(activity, "斜杠指令与 Skill", sub))

        val (filterBox, etFilter) = ThemeHelper.createClearableSearchBox(activity, "搜索指令名、Skill 或中文关键字…")
        root.addView(
            filterBox,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )

        val listBox = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        val maxH = (activity.resources.displayMetrics.heightPixels * 0.58f).toInt()
        val scroll = MaxHeightScrollView(activity, maxH).apply {
            isVerticalScrollBarEnabled = true
            addView(listBox)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        fun renderList(rawQuery: String) {
            listBox.removeAllViews()
            val q = rawQuery.trim().removePrefix("/").lowercase(Locale.ROOT)
            val filtered = if (q.isEmpty()) {
                catalog
            } else {
                catalog.filter {
                    it.name.lowercase(Locale.ROOT).contains(q) ||
                        it.title.lowercase(Locale.ROOT).contains(q) ||
                        it.description.lowercase(Locale.ROOT).contains(q)
                }
            }
            if (filtered.isEmpty()) {
                listBox.addView(TextView(activity).apply {
                    text = "未找到匹配的指令或 Skill，可直接在输入框输入 /$q"
                    textSize = 12.5f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                    setPadding((4 * dp).toInt(), (12 * dp).toInt(), (4 * dp).toInt(), (12 * dp).toInt())
                })
                return
            }

            fun addGroup(title: String, items: List<AgySlashCommand>) {
                if (items.isEmpty()) return
                listBox.addView(ThemeHelper.createFieldLabel(activity, "$title (${items.size})"))
                for (cmd in items) {
                    val row = LinearLayout(activity).apply {
                        orientation = LinearLayout.VERTICAL
                        setBackgroundResource(R.drawable.bg_option_normal_ripple)
                        setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                        setOnClickListener {
                            sheet.dismiss()
                            onPickCommand(cmd)
                        }
                    }
                    val topRow = LinearLayout(activity).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_VERTICAL
                    }
                    topRow.addView(TextView(activity).apply {
                        text = cmd.command
                        textSize = 13.5f
                        typeface = Typeface.MONOSPACE
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                        maxLines = 1
                        ellipsize = TextUtils.TruncateAt.END
                        maxWidth = (180 * dp).toInt()
                    })
                    if (cmd.title.isNotBlank()) {
                        topRow.addView(TextView(activity).apply {
                            text = "  ${cmd.title}"
                            textSize = 13f
                            setTypeface(typeface, Typeface.BOLD)
                            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                            maxLines = 1
                            ellipsize = TextUtils.TruncateAt.END
                        }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                    } else {
                        topRow.addView(View(activity), LinearLayout.LayoutParams(0, 1, 1f))
                    }
                    val sheetBadge = when {
                        cmd.interactiveTui && cmd.args.isNotEmpty() -> "交互 · +参数 ›"
                        cmd.interactiveTui -> "终端交互 ›"
                        cmd.args.isNotEmpty() -> "+参数 ›"
                        else -> ""
                    }
                    if (sheetBadge.isNotEmpty()) {
                        topRow.addView(TextView(activity).apply {
                            text = sheetBadge
                            textSize = 10.5f
                            setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                            setBackgroundResource(R.drawable.bg_badge_version)
                            setPadding((6 * dp).toInt(), (1.5f * dp).toInt(), (6 * dp).toInt(), (1.5f * dp).toInt())
                        })
                    }
                    row.addView(topRow)

                    if (cmd.description.isNotBlank()) {
                        row.addView(TextView(activity).apply {
                            text = cmd.description
                            textSize = 11.5f
                            maxLines = 2
                            ellipsize = TextUtils.TruncateAt.END
                            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                            setPadding(0, (3 * dp).toInt(), 0, 0)
                        })
                    }
                    listBox.addView(
                        row,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            bottomMargin = (6 * dp).toInt()
                        }
                    )
                }
            }

            addGroup("Agent 内置指令", filtered.filter { it.category == "builtin" })
            addGroup("工作区 Skill / 命令", filtered.filter { it.category != "builtin" && it.source == "workspace" })
            addGroup("已安装 Skill", filtered.filter { it.category != "builtin" && it.source != "workspace" && it.source != "builtin" })
            addGroup("Agent 内置 Skill", filtered.filter { it.category != "builtin" && it.source == "builtin" })
        }

        etFilter.addTextChangedListener(object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                renderList(s?.toString().orEmpty())
            }
        })
        renderList("")

        sheet.setContentView(root)
        val app = AgyChatApp.instance
        val switchListener = object : HostSwitchListener {
            override fun onHostSwitched(newHostId: String, newEpoch: Long) {
                if (sheet.isShowing) runCatching { sheet.dismiss() }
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
        runCatching { sheet.show() }.onFailure { cleanup() }
    }
}
