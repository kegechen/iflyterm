package io.qzz.ifly.agychat.data

import org.json.JSONArray
import org.json.JSONObject

object SessionStateHelper {
    const val STATE_NEEDS_REVIEW = "needs_review"
    const val STATE_ERROR = "error"
    const val STATE_RUNNING = "running"
    const val STATE_WAITING = "waiting"
    const val STATE_IDLE = "idle"

    const val REVIEW_KIND_AUTH_PROMPT = "auth_prompt"
    const val REVIEW_KIND_PERMISSION_HOOK = "permission_hook"
    const val REVIEW_KIND_QUESTION = "question"
    const val REVIEW_KIND_PLAN_REVIEW = "plan_review"
    const val REVIEW_KIND_DECISION_TEXT = "decision_text"

    val KNOWN_REVIEW_KINDS = setOf(
        REVIEW_KIND_AUTH_PROMPT,
        REVIEW_KIND_PERMISSION_HOOK,
        REVIEW_KIND_QUESTION,
        REVIEW_KIND_PLAN_REVIEW,
        REVIEW_KIND_DECISION_TEXT
    )

    private val HARD_BLOCK_REASONS = setOf("目录信任", "凭据验证", "OAuth 授权", "认证确认")

    fun isHardBlockReason(reason: String): Boolean = reason.trim() in HARD_BLOCK_REASONS

    fun canDismiss(runState: String, stateReason: String, hasPendingAuthPrompt: Boolean = false): Boolean {
        return runState == STATE_NEEDS_REVIEW && !hasPendingAuthPrompt && !isHardBlockReason(stateReason)
    }

    fun deriveReviewKind(
        runState: String,
        reviewKind: String = "",
        stateReason: String = "",
        hasPendingAuth: Boolean = false,
        hasPendingQuestion: Boolean = false
    ): String {
        if (runState != STATE_NEEDS_REVIEW) return ""
        val explicit = reviewKind.trim()
        if (explicit in KNOWN_REVIEW_KINDS) return explicit
        if (hasPendingAuth) return REVIEW_KIND_AUTH_PROMPT
        if (hasPendingQuestion) return REVIEW_KIND_QUESTION
        val reason = stateReason.trim()
        return when {
            reason == "计划审批" -> REVIEW_KIND_PLAN_REVIEW
            reason == "方案拍板" -> REVIEW_KIND_DECISION_TEXT
            isHardBlockReason(reason) -> REVIEW_KIND_AUTH_PROMPT
            else -> REVIEW_KIND_PERMISSION_HOOK
        }
    }

    data class ReviewBannerSpec(
        val visible: Boolean = false,
        val text: String = "",
        val showLocate: Boolean = false,
        val showTerminal: Boolean = false,
        val showDismiss: Boolean = false,
        val dismissLabel: String = ""
    )

    fun buildReviewBannerSpec(
        isSide: Boolean,
        runState: String,
        reviewKind: String,
        online: Boolean,
        isAStudio: Boolean,
        canDismiss: Boolean,
        authCardVisible: Boolean,
        questionCardVisible: Boolean
    ): ReviewBannerSpec {
        if (isSide || runState != STATE_NEEDS_REVIEW || authCardVisible || questionCardVisible) {
            return ReviewBannerSpec(visible = false)
        }
        val canOpenTerminal = online && !isAStudio
        return when (reviewKind.trim()) {
            REVIEW_KIND_AUTH_PROMPT -> ReviewBannerSpec(
                visible = true,
                text = "终端正在等待身份/目录确认",
                showLocate = false,
                showTerminal = canOpenTerminal,
                showDismiss = false,
                dismissLabel = ""
            )
            REVIEW_KIND_QUESTION -> ReviewBannerSpec(
                visible = true,
                text = "有待选择的问题",
                showLocate = true,
                showTerminal = false,
                showDismiss = false,
                dismissLabel = ""
            )
            REVIEW_KIND_PERMISSION_HOOK -> ReviewBannerSpec(
                visible = true,
                text = "终端正在等待权限审批（请在终端确认）",
                showLocate = false,
                showTerminal = canOpenTerminal,
                showDismiss = canDismiss,
                dismissLabel = if (canDismiss) "标为空闲" else ""
            )
            REVIEW_KIND_PLAN_REVIEW -> ReviewBannerSpec(
                visible = true,
                text = "等待计划审批",
                showLocate = true,
                showTerminal = canOpenTerminal,
                showDismiss = canDismiss,
                dismissLabel = if (canDismiss) "标为空闲" else ""
            )
            REVIEW_KIND_DECISION_TEXT -> ReviewBannerSpec(
                visible = true,
                text = "系统识别到回复可能需你决策",
                showLocate = true,
                showTerminal = false,
                showDismiss = canDismiss,
                dismissLabel = if (canDismiss) "无需确认" else ""
            )
            else -> ReviewBannerSpec(visible = false)
        }
    }

    fun resolveReviewFallbackTargetSeq(
        reviewKind: String,
        explicitTargetSeq: Int,
        items: List<AgyChatItem>
    ): Int {
        if (explicitTargetSeq > 0) return explicitTargetSeq
        return when (reviewKind.trim()) {
            REVIEW_KIND_QUESTION, REVIEW_KIND_PLAN_REVIEW -> {
                items.lastOrNull { it.role == "tool" && it.seq > 0 }?.seq
                    ?: items.lastOrNull { it.role != "user" && it.seq > 0 }?.seq
                    ?: 0
            }
            REVIEW_KIND_DECISION_TEXT -> {
                items.lastOrNull { it.role == "assistant" && it.seq > 0 }?.seq
                    ?: items.lastOrNull { it.role != "user" && it.seq > 0 }?.seq
                    ?: 0
            }
            else -> 0
        }
    }

    fun buildAutoFocusReviewKey(conversationId: String, stateSeq: Long, reviewKind: String): String {
        return "${conversationId.trim()}|$stateSeq|${reviewKind.trim()}"
    }

    fun shouldAutoFocusReview(
        pendingFocusReview: Boolean,
        pendingJumpSeq: Int,
        initialSearchQuery: String,
        isSide: Boolean,
        runState: String,
        reviewKind: String,
        conversationId: String,
        stateSeq: Long,
        lastAutoFocusedKey: String,
        hasAuthoritativeState: Boolean = true
    ): String? {
        if (!pendingFocusReview || !hasAuthoritativeState) return null
        if (pendingJumpSeq > 0 || initialSearchQuery.isNotBlank()) return null
        if (isSide || runState != STATE_NEEDS_REVIEW) return null
        val cleanKind = reviewKind.trim()
        if (cleanKind.isEmpty()) return null
        val key = buildAutoFocusReviewKey(conversationId, stateSeq, cleanKind)
        return if (key == lastAutoFocusedKey) null else key
    }

    fun label(runState: String): String = when (runState) {
        STATE_NEEDS_REVIEW -> "待处理"
        STATE_ERROR -> "出错"
        STATE_RUNNING -> "运行中"
        STATE_WAITING -> "等待中"
        else -> "空闲"
    }

    fun labelWithReason(runState: String, stateReason: String): String {
        val base = label(runState)
        val r = stateReason.trim()
        return if (r.isNotEmpty()) "$base · $r" else base
    }

    fun urgencyRank(runState: String): Int = when (runState) {
        STATE_NEEDS_REVIEW -> 0
        STATE_ERROR -> 1
        STATE_RUNNING -> 2
        STATE_WAITING -> 3
        else -> 4
    }

    fun isFiveStateTab(hasAgy: Boolean, runState: String): Boolean {
        return hasAgy || runState == STATE_NEEDS_REVIEW || runState == STATE_ERROR
    }
}

data class DismissSessionStateResult(
    val ok: Boolean = true,
    val conversationId: String = "",
    val wtPid: Long = 0L,
    val dismissedSeq: Long = 0L,
    val runState: String = SessionStateHelper.STATE_IDLE,
    val stateReason: String = "",
    val stateSeq: Long = 0L,
    val reviewKind: String = "",
    val reviewTargetSeq: Int = 0
)

data class SessionRoleSummary(
    val roleId: String,
    val name: String,
    val badge: String,
    val color: String,
    val enforcement: String = "prompt_only",
    val hasExtraConstraints: Boolean = false,
    val hasCustomPrompt: Boolean = false,
    val rev: Long = 0L
)

data class SessionRoleDetail(
    val roleId: String,
    val name: String,
    val badge: String,
    val color: String,
    val prompt: String = "",
    val extraConstraints: String = "",
    val enforcement: String = "prompt_only",
    val rev: Long = 0L,
    val updatedAt: String = ""
) {
    fun toSummary(): SessionRoleSummary = SessionRoleSummary(
        roleId = roleId,
        name = name,
        badge = badge,
        color = color,
        enforcement = enforcement,
        hasExtraConstraints = extraConstraints.isNotBlank(),
        rev = rev
    )
}

data class SessionRolePreset(
    val roleId: String,
    val name: String,
    val badge: String,
    val color: String,
    val prompt: String = "",
    val supportsGuardWrite: Boolean = false,
    val defaultEnforcement: String = "prompt_only"
)

data class SessionRolePresetsPayload(
    val presets: List<SessionRolePreset> = emptyList(),
    val colors: List<String> = emptyList(),
    val cliSupport: Map<String, String> = emptyMap()
)

data class SessionRoleSaveResult(
    val ok: Boolean = true,
    val role: SessionRoleDetail? = null,
    val summary: SessionRoleSummary? = null
)

data class SessionAliasConflict(
    val ownerConvId: String = "",
    val ownerShortId: String = "",
    val ownerPid: Long = 0L,
    val ownerTitle: String = "",
    val ownerActive: Boolean = true,
    val errorMessage: String = ""
)

data class SessionAliasSaveResult(
    val ok: Boolean = true,
    val alias: String = "",
    val conversationId: String = "",
    val pid: Long = 0L,
    val transferredFrom: String = "",
    val conflict: SessionAliasConflict? = null,
    val errorMessage: String = "",
    val errorCode: String = ""
)

data class AgyTeamMemberSummary(
    val conversationId: String = "",
    val shortId: String = "",
    val alias: String = "",
    val wtPid: Long = 0L,
    val title: String = "",
    val direct: Boolean = false
)

data class SessionTeamInfo(
    val teamId: String,
    val colorIndex: Int,
    val memberCount: Int,
    val directPeers: List<String> = emptyList(),
    val peers: List<String> = emptyList(),
    val directPeerLabels: List<String> = emptyList(),
    val peerLabels: List<String> = emptyList(),
    val peerAliases: Map<String, String> = emptyMap(),
    val summaryText: String = "",
    val members: List<AgyTeamMemberSummary> = emptyList(),
    val lastActiveAt: Long = 0L
)

data class AgyTimerSummary(
    val taskId: String,
    val description: String,
    val durationSeconds: Int = 0,
    val cronExpression: String = "",
    val timerCondition: String = "",
    val isDaemon: Boolean = false,
    val startedAt: String = "",
    val fireAt: String = ""
)

data class AgyTaskSummary(
    val taskId: String,
    val kind: String = "",
    val label: String = "",
    val description: String,
    val stage: String = "",
    val isDaemon: Boolean = false,
    val startedAt: String = "",
    val logBytes: Long = 0L
)

data class ResumeMetaView(
    val resumeCwd: String = "",
    val resumeCwdSource: String = "", // "manual"|"hook"|"transcript"|"api"|"tab"|""
    val resumeCmd: String = "",
    val resumeArgs: String = "",
    val resumeArgsList: List<String> = emptyList(),
    val resumeCmdSource: String = "", // "manual"|"api"|"env"|"proc_tree"|""
    val resumeLocked: Boolean = false
) {
    fun hasAny(): Boolean =
        resumeCwd.isNotBlank() ||
            resumeCwdSource.isNotBlank() ||
            resumeCmd.isNotBlank() ||
            resumeArgs.isNotBlank() ||
            resumeArgsList.isNotEmpty() ||
            resumeCmdSource.isNotBlank() ||
            resumeLocked

    fun effectiveArgs(): String =
        resumeArgs.trim().ifEmpty { resumeArgsList.joinToString(" ").trim() }

    /**
     * Unified 3-state badge mapping:
     * - "locked": manual lock on CWD or launch command
     * - "auto": auto-detected via hook / transcript / api / env / proc_tree / tab
     * - "default": system/provider default (no recorded source)
     */
    fun badgeState(): String = when {
        resumeLocked ||
            resumeCwdSource.equals("manual", ignoreCase = true) ||
            resumeCmdSource.equals("manual", ignoreCase = true) -> "locked"
        resumeCwdSource.isNotBlank() || resumeCmdSource.isNotBlank() -> "auto"
        else -> "default"
    }
}

data class TabRoundtableState(
    val inRoundtable: Boolean = false,
    val activeRoundtableId: String = "",
    val activeRoundtableCount: Int = 0,
    val roundtableTopic: String = "",
    val roundtableRound: Int = 0,
    val roundtableMaxRounds: Int = 0,
    val roundtablePhase: String = "",
    val roundtableSeatState: String = ""
)

data class RoundtableChatMeta(
    val roundtableId: String = "",
    val topic: String = "",
    val round: Int = 0,
    val maxRounds: Int = 0,
    val phaseLabel: String = "",
    val seatId: String = "",
    val kind: String = "", // "prompt" | "reply"
    val summary: String = "",
    val collapsedByDefault: Boolean = true
)

data class AgyTabSummary(
    val wtPid: Long,
    val agyPid: Long,
    val hasAgy: Boolean,
    val provider: String = "",
    val title: String,
    val cwd: String,
    val conversationId: String,
    val bindSource: String,
    val runState: String,
    val mainRunState: String = "",
    val stateReason: String = "",
    val stateSeq: Long = 0L,
    val reviewKind: String = "",
    val reviewTargetSeq: Int = 0,
    val waitingTimers: Int = 0,
    val hasPendingAuth: Boolean = false,
    val preview: String,
    val updatedAt: String,
    val startedAt: Long = 0L,
    val lastActiveAt: Long = 0L,
    val pinned: Boolean = false,
    val pinnedAt: Long = 0L,
    val team: SessionTeamInfo? = null,
    val activeTimers: List<AgyTimerSummary> = emptyList(),
    val activeTasks: List<AgyTaskSummary> = emptyList(),
    val draftText: String = "",
    val draftUpdatedAt: Long = 0L,
    val alias: String = "",
    val mentionLabel: String = "",
    val role: SessionRoleSummary? = null,
    val fedExposure: FedExposureSummary? = null,
    val activeFedTurn: FedActiveTurnSummary? = null,
    val resumeCwd: String = "",
    val resumeCwdSource: String = "",
    val resumeCmd: String = "",
    val resumeArgs: String = "",
    val resumeArgsList: List<String> = emptyList(),
    val resumeCmdSource: String = "",
    val resumeLocked: Boolean = false,
    val inRoundtable: Boolean = false,
    val activeRoundtableId: String = "",
    val activeRoundtableCount: Int = 0,
    val roundtableTopic: String = "",
    val roundtableRound: Int = 0,
    val roundtableMaxRounds: Int = 0,
    val roundtablePhase: String = "",
    val roundtableSeatState: String = ""
) {
    fun effectiveMainRunState(): String = mainRunState.ifBlank { runState.ifBlank { "idle" } }

    fun roundtableState(): TabRoundtableState = TabRoundtableState(
        inRoundtable = inRoundtable,
        activeRoundtableId = activeRoundtableId,
        activeRoundtableCount = activeRoundtableCount,
        roundtableTopic = roundtableTopic,
        roundtableRound = roundtableRound,
        roundtableMaxRounds = roundtableMaxRounds,
        roundtablePhase = roundtablePhase,
        roundtableSeatState = roundtableSeatState
    )

    fun resumeMeta(): ResumeMetaView = ResumeMetaView(
        resumeCwd = resumeCwd,
        resumeCwdSource = resumeCwdSource,
        resumeCmd = resumeCmd,
        resumeArgs = resumeArgs,
        resumeArgsList = resumeArgsList,
        resumeCmdSource = resumeCmdSource,
        resumeLocked = resumeLocked
    )
}

data class AgyConversationSummary(
    val conversationId: String,
    val provider: String = "",
    val title: String,
    val cwd: String = "",
    val preview: String,
    val updatedAt: String,
    val lastActiveAt: Long = 0L,
    val pinned: Boolean = false,
    val pinnedAt: Long = 0L,
    val messageCount: Int,
    val boundPid: Long,
    val runState: String,
    val mainRunState: String = "",
    val stateReason: String = "",
    val stateSeq: Long = 0L,
    val reviewKind: String = "",
    val reviewTargetSeq: Int = 0,
    val waitingTimers: Int = 0,
    val hasPendingAuth: Boolean = false,
    val draftText: String = "",
    val draftUpdatedAt: Long = 0L,
    val alias: String = "",
    val role: SessionRoleSummary? = null,
    val fedExposure: FedExposureSummary? = null,
    val activeFedTurn: FedActiveTurnSummary? = null,
    val resumeCwd: String = "",
    val resumeCwdSource: String = "",
    val resumeCmd: String = "",
    val resumeArgs: String = "",
    val resumeArgsList: List<String> = emptyList(),
    val resumeCmdSource: String = "",
    val resumeLocked: Boolean = false,
    val inRoundtable: Boolean = false,
    val activeRoundtableId: String = "",
    val activeRoundtableCount: Int = 0,
    val roundtableTopic: String = "",
    val roundtableRound: Int = 0,
    val roundtableMaxRounds: Int = 0,
    val roundtablePhase: String = "",
    val roundtableSeatState: String = ""
) {
    fun roundtableState(): TabRoundtableState = TabRoundtableState(
        inRoundtable = inRoundtable,
        activeRoundtableId = activeRoundtableId,
        activeRoundtableCount = activeRoundtableCount,
        roundtableTopic = roundtableTopic,
        roundtableRound = roundtableRound,
        roundtableMaxRounds = roundtableMaxRounds,
        roundtablePhase = roundtablePhase,
        roundtableSeatState = roundtableSeatState
    )

    fun resumeMeta(): ResumeMetaView = ResumeMetaView(
        resumeCwd = resumeCwd,
        resumeCwdSource = resumeCwdSource,
        resumeCmd = resumeCmd,
        resumeArgs = resumeArgs,
        resumeArgsList = resumeArgsList,
        resumeCmdSource = resumeCmdSource,
        resumeLocked = resumeLocked
    )
}

data class ResumeConversationResult(
    val wtPid: Long,
    val conversationId: String = "",
    val cwd: String = "",
    val cwdFallback: Boolean = false,
    val origCwd: String = "",
    val reused: Boolean = false,
    val resumeCwd: String = "",
    val resumeCwdSource: String = "",
    val resumeCmd: String = "",
    val resumeArgs: String = "",
    val resumeArgsList: List<String> = emptyList(),
    val resumeCmdSource: String = "",
    val resumeLocked: Boolean = false
) {
    fun resumeMeta(): ResumeMetaView = ResumeMetaView(
        resumeCwd = resumeCwd,
        resumeCwdSource = resumeCwdSource,
        resumeCmd = resumeCmd,
        resumeArgs = resumeArgs,
        resumeArgsList = resumeArgsList,
        resumeCmdSource = resumeCmdSource,
        resumeLocked = resumeLocked
    )
}

data class AutoRetryConfig(
    val enabled: Boolean = true,
    val maxAttempts: Int = 3,
    val baseDelaySec: Int = 10,
    val cooldownSec: Int = 15,
    val prompt: String = "继续",
    val envForcedOff: Boolean = false
)

data class ServerRollbackInfo(
    val fromVersion: String = "",
    val toVersion: String = "",
    val reason: String = "",
    val at: String = ""
)

data class ServerHealthInfo(
    val hostId: String = "",
    val hostOs: String = "",
    val hostName: String = "",
    val serverVersion: String = "",
    val versionMissing: Boolean = false,
    val updateChannel: String = UpdateChannelLogic.CHANNEL_STABLE,
    val updateChannelLocked: Boolean = false,
    val updateChannelUpdatedBy: String = "",
    val stagedUpdateVersion: String = "",
    val remoteUpgradeState: String = "",
    val remoteUpgradeTarget: String = "",
    val remoteUpgradeError: String = "",
    val lkgVersion: String = "",
    val frozenVersions: List<String> = emptyList(),
    val lastRollback: ServerRollbackInfo? = null,
    val updatedAtMs: Long = 0L
)

data class ServerUpdateChannelResult(
    val ok: Boolean,
    val channel: String = UpdateChannelLogic.CHANNEL_STABLE,
    val persistedChannel: String = "",
    val lockedByEnv: Boolean = false,
    val changed: Boolean = false,
    val checkTriggered: Boolean = false,
    val updatedAt: String = "",
    val updatedBy: String = "",
    val currentVersion: String = "",
    val autoUpdateEnabled: Boolean = true,
    val unsupported: Boolean = false,
    val errorCode: String = "",
    val error: String = "",
    val httpCode: Int = 200
)

data class ServerUpgradeTriggerResult(
    val ok: Boolean,
    val status: String,
    val currentVersion: String = "",
    val targetVersion: String = "",
    val error: String = "",
    val httpCode: Int = 200
)

data class FsCompleteEntry(
    val name: String,
    val path: String,
    val isDir: Boolean,
    val size: Long = 0L
)

data class FsCompletePayload(
    val os: String = "",
    val sep: String = "/",
    val baseDir: String = "",
    val parentDir: String = "",
    val homeDir: String = "",
    val defaultCwd: String = "",
    val defaultCwdIsHome: Boolean = false,
    val entries: List<FsCompleteEntry> = emptyList(),
    val truncated: Boolean = false
)

data class ConversationsPayload(
    val tabs: List<AgyTabSummary>,
    val conversations: List<AgyConversationSummary>,
    val hostOs: String = "",
    val hostName: String = "",
    val serverVersion: String = "",
    val updateChannel: String = UpdateChannelLogic.CHANNEL_STABLE,
    val updateChannelLocked: Boolean = false,
    val updateChannelUpdatedBy: String = "",
    val stagedUpdateVersion: String = "",
    val remoteUpgradeState: String = "",
    val remoteUpgradeTarget: String = "",
    val remoteUpgradeError: String = "",
    val lkgVersion: String = "",
    val frozenVersions: List<String> = emptyList(),
    val lastRollback: ServerRollbackInfo? = null,
    val astudioAvailable: Boolean = false,
    val activeRoundtables: List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview> = emptyList()
)

data class AStudioDesktopDevice(
    val deviceId: String,
    val name: String = "",
    val online: Boolean = false,
    val remoteEnabled: Boolean = false
)

data class AStudioStatusSummary(
    val configured: Boolean = false,
    val signedIn: Boolean = false,
    val uid: String = "",
    val displayName: String = "",
    val targetDeviceId: String = "",
    val targetDeviceName: String = "",
    val connected: Boolean = false,
    val desktopOnline: Boolean = false,
    val sessionCount: Int = 0,
    val lastError: String = "",
    val devices: List<AStudioDesktopDevice> = emptyList(),
    val localInstalled: Boolean = false,
    val localRunning: Boolean = false,
    val localVersion: String = "",
    val localVersionSupported: Boolean = false,
    val available: Boolean = false,
    val canLaunch: Boolean = false
)

data class AStudioWechatQRResult(
    val fd: String,
    val imageUrl: String = "",
    val imageDataUrl: String = "",
    val expiresInMs: Long = 60_000L
)

data class AStudioWechatAccountChoice(
    val accountId: String,
    val username: String = ""
)

data class AStudioWechatPollResult(
    val status: String, // "pending" | "unbound" | "select_account" | "authenticated"
    val accounts: List<AStudioWechatAccountChoice> = emptyList()
)

data class AStudioModelOption(
    val modelId: String,
    val name: String = "",
    val group: String = "",
    val disabled: Boolean = false,
    val reasoningEfforts: List<String> = emptyList()
)

data class AStudioProjectOption(
    val id: String,
    val title: String = "",
    val workspaceRoot: String = ""
)

data class AStudioPermissionMode(
    val value: String,
    val label: String = ""
)

data class AStudioSessionSettings(
    val modelId: String = "",
    val reasoningEffort: String = "",
    val permissionMode: String = ""
)

data class AStudioModelsPayload(
    val models: List<AStudioModelOption> = emptyList(),
    val projects: List<AStudioProjectOption> = emptyList(),
    val permissionModes: List<AStudioPermissionMode> = emptyList(),
    val settings: AStudioSessionSettings = AStudioSessionSettings()
)

data class AStudioCreateResult(
    val conversationId: String,
    val wtPid: Long = 0L,
    val modelId: String = ""
)

data class AgySearchHit(
    val conversationId: String,
    val boundPid: Long = 0L,
    val provider: String = "",
    val title: String = "",
    val updatedAt: String = "",
    val lastActiveAt: Long = 0L,
    val matchCount: Int = 0,
    val bestSeq: Int = 0,
    val bestRole: String = "",
    val matchField: String = "",
    val snippet: String = ""
)

data class AgySearchPayload(
    val query: String,
    val truncated: Boolean = false,
    val scanned: Int = 0,
    val hits: List<AgySearchHit> = emptyList(),
    val supported: Boolean = true
)

data class AgyChatTool(
    val name: String,
    val summary: String,
    val argsPreview: String,
    val outputPreview: String,
    val exitCode: Int?,
    val status: String
)

data class AgyChatItem(
    val seq: Int,
    val id: String,
    val role: String, // user | assistant | tool | system
    val content: String,
    val thinking: String,
    val status: String,
    val createdAt: String,
    val model: String,
    val tools: List<AgyChatTool>,
    val roundtableMeta: RoundtableChatMeta? = null
)

data class AgyQuestion(
    val question: String,
    val isMultiSelect: Boolean,
    val options: List<String>
)

data class AgyPendingQuestion(
    val seq: Int,
    val id: String,
    val questions: List<AgyQuestion>
)

data class PendingAuthField(
    val key: String,
    val label: String,
    val kind: String, // "text" | "password" | "otp" | "callback_url"
    val placeholder: String = "",
    val required: Boolean = true,
    val value: String = ""
) {
    override fun toString(): String =
        "PendingAuthField(key=$key, label=$label, kind=$kind, required=$required)"
}

data class PendingAuthOption(
    val key: String,
    val label: String,
    val rawLabel: String = "",
    val style: String = "",
    val index: Int = 0
)

data class PendingAuthPrompt(
    val promptId: String,
    val wtPid: Long,
    val kind: String, // "askpass" | "pty_secret" | "oauth_handoff" | "tui_confirm"
    val title: String,
    val sourceHint: String = "",
    val processName: String = "",
    val fields: List<PendingAuthField> = emptyList(),
    val options: List<PendingAuthOption> = emptyList(),
    val selectedIndex: Int = 0,
    val authorizeUrl: String = "",
    val deviceCode: String = "",
    val callbackPort: Int = 0,
    val callbackPath: String = "",
    val echoState: String = "unknown", // "disabled" | "enabled" | "unknown"
    val createdAtMs: Long = 0L,
    val expiresAtMs: Long = 0L
) {
    override fun toString(): String =
        "PendingAuthPrompt(promptId=$promptId, wtPid=$wtPid, kind=$kind, title=$title, selectedIndex=$selectedIndex, callbackPort=$callbackPort, echoState=$echoState)"
}

data class AuthSubmitResult(
    val ok: Boolean,
    val code: String = "",
    val error: String = "",
    val httpCode: Int = 0
)

data class OAuthCallbackResult(
    val ok: Boolean,
    val code: String = "",
    val httpStatus: Int = 0,
    val message: String = "",
    val error: String = ""
)

data class AgyAnswerItem(
    val selectedIndices: List<Int>,
    val useOther: Boolean,
    val otherText: String
)

data class AgyContextStats(
    val model: String = "",
    val inputTokens: Int = 0,
    val cacheReadTokens: Int = 0,
    val outputTokens: Int = 0,
    val contextUsed: Int = 0,
    val contextLimit: Int = 1_000_000,
    val contextPercent: Double = 0.0,
    val cacheHitPercent: Double = 0.0,
    val userTurns: Int = 0,
    val compactCount: Int = 0,
    val totalSteps: Int = 0,
    val toolCallsCount: Int = 0,
    val subagentCount: Int = 0,
    val btwCount: Int = 0,
    val activeTitle: String = "",
    val cwd: String = ""
)

data class AgySessionEntry(
    val conversationId: String,
    val kind: String, // main | subagent | btw
    val title: String,
    val role: String = "",
    val agentType: String = "",
    val status: String = "done", // running | idle | done | killed
    val preview: String = "",
    val model: String = "",
    val stepCount: Int = 0,
    val updatedAt: String = ""
)

data class ExternalBuildStatus(
    val name: String,
    val status: String, // ok | offline | timeout
    val output: String
)

data class AgyBgTask(
    val taskId: String,
    val kind: String = "",
    val label: String = "",
    val description: String,
    val stage: String = "",
    val status: String, // running | done | failed
    val isDaemon: Boolean = false,
    val isTimer: Boolean = false,
    val durationSeconds: Int = 0,
    val cronExpression: String = "",
    val timerCondition: String = "",
    val fireAt: String = "",
    val exitCode: Int?,
    val duration: String,
    val logPath: String,
    val logBytes: Long,
    val startedAt: String,
    val updatedAt: String
)

data class LocalBuildProc(
    val pid: Long,
    val name: String,
    val kind: String
)

data class AgySlashArgOption(
    val value: String,
    val title: String = "",
    val description: String = "",
    val nextArgs: List<AgySlashArgOption> = emptyList()
)

data class AgySlashCommand(
    val command: String,
    val name: String,
    val title: String = "",
    val description: String = "",
    val category: String = "builtin", // builtin | skill | command
    val source: String = "",
    val needsArgs: Boolean = false,
    val confirm: Boolean = false,
    val interactiveTui: Boolean = false,
    val args: List<AgySlashArgOption> = emptyList()
)

data class AgySoundClip(
    val file: String,
    val label: String = ""
)

data class AgySoundPack(
    val name: String,
    val displayName: String,
    val language: String = "",
    val categories: Map<String, List<AgySoundClip>> = emptyMap()
)

data class AgySoundPacksPayload(
    val available: Boolean = false,
    val defaultPack: String = "",
    val packs: List<AgySoundPack> = emptyList()
)

data class MonitorPayload(
    val conversationId: String,
    val rootConversationId: String = "",
    val boundPid: Long,
    val sessions: List<AgySessionEntry> = emptyList(),
    val context: AgyContextStats,
    val tasks: List<AgyBgTask>,
    val localBuilds: List<LocalBuildProc>,
    val externalBuilds: List<ExternalBuildStatus> = emptyList(),
    val rbuildStatus: String,
    val serverTime: String,
    val subagentsHistoryTotal: Int = 0,
    val subagentsHistoryShown: Int = 0,
    val subagentsHistoryHasMore: Boolean = false,
    val subagentsHistoryLimit: Int = 0,
    val tasksHistoryTotal: Int = 0,
    val tasksHistoryShown: Int = 0,
    val tasksHistoryHasMore: Boolean = false,
    val tasksHistoryLimit: Int = 0
)

data class QueueStatusItem(
    val id: String = "",
    val position: Int = 0,
    val summary: String = "",
    val submittedAt: Long = 0L,
    val submittedIso: String = "",
    val dispatchedAt: Long = 0L,
    val source: String = ""
)

data class SessionQueueStatus(
    val runState: String = "idle",
    val stateReason: String = "",
    val pendingCount: Int = 0,
    val inProgress: QueueStatusItem? = null,
    val pendingItems: List<QueueStatusItem> = emptyList()
)

data class AgyPlanStep(
    val title: String,
    val status: String // done | in_progress | pending | skipped | failed
)

data class SessionFileCounts(
    val all: Int = 0,
    val image: Int = 0,
    val doc: Int = 0,
    val code: Int = 0,
    val other: Int = 0
) {
    fun countFor(category: String): Int = when (category) {
        "image" -> image
        "doc" -> doc
        "code" -> code
        "other" -> other
        else -> all
    }
}

data class SessionFileItem(
    val id: String = "",
    val path: String = "",
    val displayPath: String = "",
    val name: String = "",
    val ext: String = "",
    val category: String = "other", // image | doc | code | other
    val mimeType: String = "",
    val sizeBytes: Long = 0L,
    val mtimeMs: Long = 0L,
    val exists: Boolean = true,
    val downloadable: Boolean = true,
    val previewable: Boolean = false,
    val sourceKind: String = "", // user_upload | tool_write | tool_read | tool_generated | message_ref | astudio_attachment
    val toolName: String = "",
    val latestSeq: Int = 0,
    val latestMsgId: String = "",
    val latestRole: String = "",
    val latestAt: String = "",
    val occurrenceCount: Int = 1,
    val recentSeqs: List<Int> = emptyList()
)

data class SessionFilesResponse(
    val ok: Boolean = true,
    val conversationId: String = "",
    val boundPid: Long = 0L,
    val category: String = "all",
    val query: String = "",
    val counts: SessionFileCounts = SessionFileCounts(),
    val total: Int = 0,
    val offset: Int = 0,
    val limit: Int = 30,
    val hasMore: Boolean = false,
    val items: List<SessionFileItem> = emptyList()
)

sealed class SessionFilesFetchResult {
    data class Success(val response: SessionFilesResponse) : SessionFilesFetchResult()
    object UnsupportedLegacy : SessionFilesFetchResult()
    data class Error(val message: String, val isTimeout: Boolean = false) : SessionFilesFetchResult()
}

data class ChatSnapshot(
    val type: String, // snapshot | tail | page
    val conversationId: String,
    val provider: String = "",
    val title: String,
    val boundPid: Long,
    val runState: String,
    val mainRunState: String = "",
    val stateReason: String = "",
    val stateSeq: Long = 0L,
    val reviewKind: String = "",
    val reviewTargetSeq: Int = 0,
    val lastSeq: Int,
    val totalCount: Int,
    val hasMore: Boolean,
    val windowMode: String = "", // "" | "tail" | "around_seq"
    val anchorSeq: Int = 0,
    val hasMoreOlder: Boolean = false,
    val hasMoreNewer: Boolean = false,
    val items: List<AgyChatItem>,
    val pendingQuestion: AgyPendingQuestion? = null,
    val pendingAuthPrompt: PendingAuthPrompt? = null,
    val context: AgyContextStats? = null,
    val runningTasksCount: Int = 0,
    val runningSubagentsCount: Int = 0,
    val waitingTimers: Int = 0,
    val hasPendingAuth: Boolean = false,
    val hasActiveTimers: Boolean = false,
    val activeTimers: List<AgyTimerSummary> = emptyList(),
    val hasActiveTasks: Boolean = false,
    val activeTasks: List<AgyTaskSummary> = emptyList(),
    val hasPlanSteps: Boolean = false,
    val planSteps: List<AgyPlanStep> = emptyList(),
    val queuedPrompts: List<QueuedPrompt>? = null,
    val queueStatus: SessionQueueStatus? = null,
    val hasServerDraft: Boolean = false,
    val draftText: String = "",
    val draftUpdatedAt: Long = 0L,
    val hasAliasField: Boolean = false,
    val alias: String = "",
    val hasRoleField: Boolean = false,
    val role: SessionRoleSummary? = null,
    val hasTeamField: Boolean = false,
    val team: SessionTeamInfo? = null,
    val hasFedExposureField: Boolean = false,
    val fedExposure: FedExposureSummary? = null,
    val hasActiveFedTurnField: Boolean = false,
    val activeFedTurn: FedActiveTurnSummary? = null,
    val hasResumeMetaFields: Boolean = false,
    val resumeCwd: String = "",
    val resumeCwdSource: String = "",
    val resumeCmd: String = "",
    val resumeArgs: String = "",
    val resumeArgsList: List<String> = emptyList(),
    val resumeCmdSource: String = "",
    val resumeLocked: Boolean = false,
    val hasRoundtableStateField: Boolean = false,
    val inRoundtable: Boolean = false,
    val activeRoundtableId: String = "",
    val activeRoundtableCount: Int = 0,
    val roundtableTopic: String = "",
    val roundtableRound: Int = 0,
    val roundtableMaxRounds: Int = 0,
    val roundtablePhase: String = "",
    val roundtableSeatState: String = "",
    val incremental: Boolean = false,
    val fullResetRequired: Boolean = false
) {
    fun effectiveMainRunState(): String = mainRunState.ifBlank { runState.ifBlank { "idle" } }

    fun roundtableState(): TabRoundtableState = TabRoundtableState(
        inRoundtable = inRoundtable,
        activeRoundtableId = activeRoundtableId,
        activeRoundtableCount = activeRoundtableCount,
        roundtableTopic = roundtableTopic,
        roundtableRound = roundtableRound,
        roundtableMaxRounds = roundtableMaxRounds,
        roundtablePhase = roundtablePhase,
        roundtableSeatState = roundtableSeatState
    )

    fun resumeMeta(): ResumeMetaView = ResumeMetaView(
        resumeCwd = resumeCwd,
        resumeCwdSource = resumeCwdSource,
        resumeCmd = resumeCmd,
        resumeArgs = resumeArgs,
        resumeArgsList = resumeArgsList,
        resumeCmdSource = resumeCmdSource,
        resumeLocked = resumeLocked
    )
}

object AgyJsonParser {
    fun hasResumeMetaKeys(o: JSONObject?): Boolean {
        if (o == null) return false
        return o.has("resume_cwd") ||
            o.has("resume_cwd_source") ||
            o.has("resume_cmd") ||
            o.has("resume_args") ||
            o.has("resume_args_list") ||
            o.has("resume_cmd_source") ||
            o.has("resume_locked")
    }

    fun parseResumeMeta(o: JSONObject?): ResumeMetaView {
        if (o == null) return ResumeMetaView()
        val argsArr = o.optJSONArray("resume_args_list")
        val argsList = if (argsArr != null && argsArr.length() > 0) {
            ArrayList<String>(argsArr.length()).apply {
                for (i in 0 until argsArr.length()) {
                    val item = argsArr.optString(i, "").trim()
                    if (item.isNotEmpty()) add(item)
                }
            }
        } else {
            emptyList()
        }
        val rawArgs = o.optString("resume_args", "").trim()
        val cwdSource = o.optString("resume_cwd_source", "").trim()
        val cmdSource = o.optString("resume_cmd_source", "").trim()
        val locked = o.optBoolean("resume_locked", false) ||
            cwdSource.equals("manual", ignoreCase = true) ||
            cmdSource.equals("manual", ignoreCase = true)
        return ResumeMetaView(
            resumeCwd = o.optString("resume_cwd", "").trim(),
            resumeCwdSource = cwdSource,
            resumeCmd = o.optString("resume_cmd", "").trim(),
            resumeArgs = rawArgs.ifEmpty { argsList.joinToString(" ").trim() },
            resumeArgsList = argsList,
            resumeCmdSource = cmdSource,
            resumeLocked = locked
        )
    }

    fun parseResumeConversationResult(raw: String): ResumeConversationResult {
        val obj = JSONObject(raw)
        val metaObj = if (hasResumeMetaKeys(obj)) obj else obj.optJSONObject("meta")
        val meta = parseResumeMeta(metaObj)
        return ResumeConversationResult(
            wtPid = obj.optLong("wt_pid", 0),
            conversationId = obj.optString("conversation_id", ""),
            cwd = obj.optString("cwd", ""),
            cwdFallback = obj.optBoolean("cwd_fallback", false),
            origCwd = obj.optString("orig_cwd", ""),
            reused = obj.optBoolean("reused", false),
            resumeCwd = meta.resumeCwd,
            resumeCwdSource = meta.resumeCwdSource,
            resumeCmd = meta.resumeCmd,
            resumeArgs = meta.resumeArgs,
            resumeArgsList = meta.resumeArgsList,
            resumeCmdSource = meta.resumeCmdSource,
            resumeLocked = meta.resumeLocked
        )
    }

    fun parseConversations(raw: String): ConversationsPayload {
        val root = JSONObject(raw)
        val tabs = mutableListOf<AgyTabSummary>()
        val tArr = root.optJSONArray("tabs") ?: JSONArray()
        for (i in 0 until tArr.length()) {
            val o = tArr.getJSONObject(i)
            val teamObj = o.optJSONObject("team")
            val teamInfo = teamObj?.let { parseSessionTeam(it) }
            val rMeta = parseResumeMeta(o)
            val tabRunState = o.optString("run_state", "idle")
            val tabReview = normalizeReviewMeta(
                runState = tabRunState,
                reviewKind = o.optString("review_kind", ""),
                reviewTargetSeq = o.optInt("review_target_seq", 0)
            )
            tabs.add(
                AgyTabSummary(
                    wtPid = o.optLong("wt_pid", 0),
                    agyPid = o.optLong("agy_pid", 0),
                    hasAgy = o.optBoolean("has_agy", false),
                    provider = o.optString("provider", ""),
                    title = o.optString("title", ""),
                    cwd = o.optString("cwd", ""),
                    conversationId = o.optString("conversation_id", ""),
                    bindSource = o.optString("bind_source", ""),
                    runState = tabRunState,
                    mainRunState = o.optString("main_run_state", "").ifBlank { tabRunState },
                    stateReason = o.optString("state_reason", ""),
                    stateSeq = o.optLong("state_seq", 0L),
                    reviewKind = tabReview.reviewKind,
                    reviewTargetSeq = tabReview.reviewTargetSeq,
                    waitingTimers = o.optInt("waiting_timers", 0),
                    hasPendingAuth = o.optBoolean("has_pending_auth", false),
                    preview = o.optString("preview", ""),
                    updatedAt = o.optString("updated_at", ""),
                    startedAt = o.optLong("started_at", 0L),
                    lastActiveAt = o.optLong("last_active_at", 0L),
                    pinned = o.optBoolean("pinned", false),
                    pinnedAt = o.optLong("pinned_at", 0L),
                    team = teamInfo,
                    activeTimers = parseActiveTimers(o.optJSONArray("active_timers")),
                    activeTasks = parseActiveTasks(o.optJSONArray("active_tasks")),
                    draftText = o.optString("draft_text", ""),
                    draftUpdatedAt = o.optLong("draft_updated_at", 0L),
                    alias = o.optString("alias", "").trim(),
                    mentionLabel = o.optString("mention_label", "").trim(),
                    role = parseSessionRoleSummary(o.optJSONObject("role")),
                    fedExposure = parseFedExposureSummary(o.optJSONObject("fed_exposure")),
                    activeFedTurn = parseFedActiveTurnSummary(o.optJSONObject("active_fed_turn")),
                    resumeCwd = rMeta.resumeCwd,
                    resumeCwdSource = rMeta.resumeCwdSource,
                    resumeCmd = rMeta.resumeCmd,
                    resumeArgs = rMeta.resumeArgs,
                    resumeArgsList = rMeta.resumeArgsList,
                    resumeCmdSource = rMeta.resumeCmdSource,
                    resumeLocked = rMeta.resumeLocked,
                    inRoundtable = o.optBoolean("in_roundtable", false),
                    activeRoundtableId = o.optString("active_roundtable_id", "").trim(),
                    activeRoundtableCount = o.optInt("active_roundtable_count", 0).coerceAtLeast(0),
                    roundtableTopic = o.optString("roundtable_topic", "").trim(),
                    roundtableRound = o.optInt("roundtable_round", 0).coerceAtLeast(0),
                    roundtableMaxRounds = o.optInt("roundtable_max_rounds", 0).coerceAtLeast(0),
                    roundtablePhase = o.optString("roundtable_phase", "").trim(),
                    roundtableSeatState = o.optString("roundtable_seat_state", "").trim()
                )
            )
        }
        val convs = mutableListOf<AgyConversationSummary>()
        val cArr = root.optJSONArray("conversations") ?: JSONArray()
        for (i in 0 until cArr.length()) {
            val o = cArr.getJSONObject(i)
            val rMeta = parseResumeMeta(o)
            val convRunState = o.optString("run_state", "idle")
            val convReview = normalizeReviewMeta(
                runState = convRunState,
                reviewKind = o.optString("review_kind", ""),
                reviewTargetSeq = o.optInt("review_target_seq", 0)
            )
            convs.add(
                AgyConversationSummary(
                    conversationId = o.optString("conversation_id", ""),
                    provider = o.optString("provider", ""),
                    title = o.optString("title", ""),
                    cwd = o.optString("cwd", ""),
                    preview = o.optString("preview", ""),
                    updatedAt = o.optString("updated_at", ""),
                    lastActiveAt = o.optLong("last_active_at", 0L),
                    pinned = o.optBoolean("pinned", false),
                    pinnedAt = o.optLong("pinned_at", 0L),
                    messageCount = o.optInt("message_count", 0),
                    boundPid = o.optLong("bound_pid", 0),
                    runState = convRunState,
                    mainRunState = o.optString("main_run_state", "").ifBlank { convRunState },
                    stateReason = o.optString("state_reason", ""),
                    stateSeq = o.optLong("state_seq", 0L),
                    reviewKind = convReview.reviewKind,
                    reviewTargetSeq = convReview.reviewTargetSeq,
                    waitingTimers = o.optInt("waiting_timers", 0),
                    hasPendingAuth = o.optBoolean("has_pending_auth", false),
                    draftText = o.optString("draft_text", ""),
                    draftUpdatedAt = o.optLong("draft_updated_at", 0L),
                    alias = o.optString("alias", "").trim(),
                    role = parseSessionRoleSummary(o.optJSONObject("role")),
                    resumeCwd = rMeta.resumeCwd,
                    resumeCwdSource = rMeta.resumeCwdSource,
                    resumeCmd = rMeta.resumeCmd,
                    resumeArgs = rMeta.resumeArgs,
                    resumeArgsList = rMeta.resumeArgsList,
                    resumeCmdSource = rMeta.resumeCmdSource,
                    resumeLocked = rMeta.resumeLocked,
                    inRoundtable = o.optBoolean("in_roundtable", false),
                    activeRoundtableId = o.optString("active_roundtable_id", "").trim(),
                    activeRoundtableCount = o.optInt("active_roundtable_count", 0).coerceAtLeast(0),
                    roundtableTopic = o.optString("roundtable_topic", "").trim(),
                    roundtableRound = o.optInt("roundtable_round", 0).coerceAtLeast(0),
                    roundtableMaxRounds = o.optInt("roundtable_max_rounds", 0).coerceAtLeast(0),
                    roundtablePhase = o.optString("roundtable_phase", "").trim(),
                    roundtableSeatState = o.optString("roundtable_seat_state", "").trim()
                )
            )
        }
        val frozenList = mutableListOf<String>()
        val fArr = root.optJSONArray("frozen_versions")
        if (fArr != null) {
            for (i in 0 until fArr.length()) {
                val v = fArr.optString(i, "").trim()
                if (v.isNotEmpty()) frozenList.add(v)
            }
        }
        val rbObj = root.optJSONObject("last_rollback")
        val lastRollback = rbObj?.let {
            val fromV = it.optString("from_version", "").trim()
            val toV = it.optString("to_version", "").trim()
            if (fromV.isNotEmpty() || toV.isNotEmpty()) {
                ServerRollbackInfo(
                    fromVersion = fromV,
                    toVersion = toV,
                    reason = it.optString("reason", ""),
                    at = it.optString("at", "")
                )
            } else null
        }
        val activeRoundtables = parseRoundtableOverviewJsonArray(root.optJSONArray("active_roundtables"))
        return ConversationsPayload(
            tabs = tabs,
            conversations = convs,
            hostOs = root.optString("host_os", ""),
            hostName = root.optString("host_name", ""),
            serverVersion = root.optString("server_version", ""),
            updateChannel = UpdateChannelLogic.normalizeChannel(root.optString("update_channel", "")),
            updateChannelLocked = root.optBoolean("update_channel_locked", false),
            updateChannelUpdatedBy = root.optString("update_channel_updated_by", "").trim(),
            stagedUpdateVersion = root.optString("staged_update_version", ""),
            remoteUpgradeState = root.optString("remote_upgrade_state", ""),
            remoteUpgradeTarget = root.optString("remote_upgrade_target", ""),
            remoteUpgradeError = root.optString("remote_upgrade_error", ""),
            lkgVersion = root.optString("lkg_version", ""),
            frozenVersions = frozenList,
            lastRollback = lastRollback,
            astudioAvailable = root.optBoolean("astudio_available", false),
            activeRoundtables = activeRoundtables
        )
    }

    private fun parseRoundtableOverviewJsonArray(
        arr: JSONArray?
    ): List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview> {
        if (arr == null || arr.length() == 0) return emptyList()
        val out = ArrayList<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview>(arr.length())
        for (i in 0 until arr.length()) {
            val o = arr.optJSONObject(i) ?: continue
            val id = o.optString("roundtable_id", "").trim()
            if (id.isEmpty()) continue
            val maxR = o.optInt("max_rounds", o.optInt("total_rounds", io.qzz.ifly.agychat.Wave3AndroidLogic.ROUNDTABLE_DEFAULT_ROUNDS))
                .coerceAtLeast(1)
            out.add(
                io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview(
                    roundtableId = id,
                    topic = o.optString("topic", "").trim(),
                    status = o.optString("status", "RUNNING").trim().ifEmpty { "RUNNING" },
                    currentRound = o.optInt("current_round", 1).coerceAtLeast(1),
                    maxRounds = maxR,
                    roundPhase = o.optString("round_phase", "").trim(),
                    speakingAlias = o.optString("speaking_alias", "").trim(),
                    queuedCount = o.optInt("queued_count", 0).coerceAtLeast(0),
                    thinkingCount = o.optInt("thinking_count", 0).coerceAtLeast(0),
                    seatCount = o.optInt("seat_count", 0).coerceAtLeast(0),
                    agreedCount = o.optInt("agreed_count", 0).coerceAtLeast(0),
                    disputedCount = o.optInt("disputed_count", 0).coerceAtLeast(0),
                    updatedAtMs = o.optLong("updated_at_ms", 0L).coerceAtLeast(0L)
                )
            )
        }
        return out
    }

    private fun parseRoundtableChatMetaJson(o: JSONObject?): RoundtableChatMeta? {
        if (o == null) return null
        val rtId = o.optString("roundtable_id", "").trim()
        val topic = o.optString("topic", "").trim()
        val kind = o.optString("kind", "").trim()
        val summary = o.optString("summary", "").trim()
        if (rtId.isEmpty() && topic.isEmpty() && kind.isEmpty() && summary.isEmpty()) return null
        return RoundtableChatMeta(
            roundtableId = rtId,
            topic = topic,
            round = o.optInt("round", 0).coerceAtLeast(0),
            maxRounds = o.optInt("max_rounds", 0).coerceAtLeast(0),
            phaseLabel = o.optString("phase_label", "").trim(),
            seatId = o.optString("seat_id", "").trim(),
            kind = kind,
            summary = summary,
            collapsedByDefault = o.optBoolean("collapsed_by_default", true)
        )
    }

    fun parseSearchPayload(raw: String): AgySearchPayload {
        val root = JSONObject(raw)
        val arr = root.optJSONArray("hits") ?: JSONArray()
        val hits = ArrayList<AgySearchHit>(arr.length())
        for (i in 0 until arr.length()) {
            val o = arr.optJSONObject(i) ?: continue
            val cid = o.optString("conversation_id", "").trim()
            if (cid.isEmpty()) continue
            hits.add(
                AgySearchHit(
                    conversationId = cid,
                    boundPid = o.optLong("bound_pid", 0L),
                    provider = o.optString("provider", ""),
                    title = o.optString("title", ""),
                    updatedAt = o.optString("updated_at", ""),
                    lastActiveAt = o.optLong("last_active_at", 0L),
                    matchCount = o.optInt("match_count", 0),
                    bestSeq = o.optInt("best_seq", 0),
                    bestRole = o.optString("best_role", ""),
                    matchField = o.optString("match_field", ""),
                    snippet = o.optString("snippet", "")
                )
            )
        }
        return AgySearchPayload(
            query = root.optString("query", ""),
            truncated = root.optBoolean("truncated", false),
            scanned = root.optInt("scanned", 0),
            hits = hits,
            supported = true
        )
    }

    fun parseSessionRoleSummary(o: JSONObject?): SessionRoleSummary? {
        if (o == null) return null
        val roleId = o.optString("role_id", "").trim()
        val name = o.optString("name", "").trim()
        val badge = o.optString("badge", "").trim()
        if (roleId.isEmpty() && name.isEmpty() && badge.isEmpty()) return null
        val color = o.optString("color", "slate").trim().ifEmpty { "slate" }
        val enforcement = o.optString("enforcement", "prompt_only").trim().ifEmpty { "prompt_only" }
        val hasExtra = if (o.has("has_extra_constraints")) {
            o.optBoolean("has_extra_constraints", false)
        } else {
            o.optString("extra_constraints", "").trim().isNotEmpty()
        }
        return SessionRoleSummary(
            roleId = roleId.ifEmpty { "custom" },
            name = name.ifEmpty { badge.ifEmpty { roleId } },
            badge = badge.ifEmpty { name.ifEmpty { roleId } },
            color = color,
            enforcement = enforcement,
            hasExtraConstraints = hasExtra,
            hasCustomPrompt = o.optBoolean("has_custom_prompt", false),
            rev = o.optLong("rev", 0L)
        )
    }

    fun parseSessionRoleDetail(o: JSONObject?): SessionRoleDetail? {
        if (o == null) return null
        val roleId = o.optString("role_id", "").trim()
        val name = o.optString("name", "").trim()
        val badge = o.optString("badge", "").trim()
        if (roleId.isEmpty() && name.isEmpty() && badge.isEmpty()) return null
        val color = o.optString("color", "slate").trim().ifEmpty { "slate" }
        val enforcement = o.optString("enforcement", "prompt_only").trim().ifEmpty { "prompt_only" }
        return SessionRoleDetail(
            roleId = roleId.ifEmpty { "custom" },
            name = name.ifEmpty { badge.ifEmpty { roleId } },
            badge = badge.ifEmpty { name.ifEmpty { roleId } },
            color = color,
            prompt = o.optString("prompt", ""),
            extraConstraints = o.optString("extra_constraints", ""),
            enforcement = enforcement,
            rev = o.optLong("rev", 0L),
            updatedAt = o.optString("updated_at", "")
        )
    }

    fun parseRolePresetsPayload(raw: String): SessionRolePresetsPayload {
        val root = JSONObject(raw)
        val presetsArr = root.optJSONArray("presets") ?: JSONArray()
        val presets = ArrayList<SessionRolePreset>(presetsArr.length())
        for (i in 0 until presetsArr.length()) {
            val o = presetsArr.optJSONObject(i) ?: continue
            val roleId = o.optString("role_id", "").trim()
            if (roleId.isEmpty()) continue
            val name = o.optString("name", "").trim().ifEmpty { roleId }
            val badge = o.optString("badge", "").trim().ifEmpty { name }
            presets.add(
                SessionRolePreset(
                    roleId = roleId,
                    name = name,
                    badge = badge,
                    color = o.optString("color", "slate").trim().ifEmpty { "slate" },
                    prompt = o.optString("prompt", ""),
                    supportsGuardWrite = o.optBoolean("supports_guard_write", false),
                    defaultEnforcement = o.optString("default_enforcement", "prompt_only").trim().ifEmpty { "prompt_only" }
                )
            )
        }
        val colorsArr = root.optJSONArray("colors")
        val colors = mutableListOf<String>()
        if (colorsArr != null) {
            for (i in 0 until colorsArr.length()) {
                val c = colorsArr.optString(i, "").trim()
                if (c.isNotEmpty()) colors.add(c)
            }
        }
        val cliObj = root.optJSONObject("cli_support")
        val cliSupport = LinkedHashMap<String, String>()
        if (cliObj != null) {
            val keys = cliObj.keys()
            while (keys.hasNext()) {
                val k = keys.next().trim()
                val v = cliObj.optString(k, "").trim()
                if (k.isNotEmpty() && v.isNotEmpty()) {
                    cliSupport[k] = v
                }
            }
        }
        return SessionRolePresetsPayload(
            presets = presets,
            colors = colors,
            cliSupport = cliSupport
        )
    }

    fun parseSessionRoleGetResponse(raw: String): SessionRoleDetail? {
        val root = JSONObject(raw)
        if (!root.has("role") || root.isNull("role")) return null
        return parseSessionRoleDetail(root.optJSONObject("role"))
    }

    fun parseSessionRoleSaveResponse(raw: String): SessionRoleSaveResult {
        val root = JSONObject(raw)
        val detail = if (root.has("role") && !root.isNull("role")) {
            parseSessionRoleDetail(root.optJSONObject("role"))
        } else null
        val summary = if (root.has("summary") && !root.isNull("summary")) {
            parseSessionRoleSummary(root.optJSONObject("summary"))
        } else {
            detail?.toSummary()
        }
        return SessionRoleSaveResult(
            ok = root.optBoolean("ok", true),
            role = detail,
            summary = summary
        )
    }

    private fun parseSessionTeam(o: JSONObject): SessionTeamInfo? {
        val teamId = o.optString("team_id", "").trim()
        val memberCount = o.optInt("member_count", 0)
        if (teamId.isEmpty() || memberCount < 2) return null
        fun readStrings(arr: JSONArray?): List<String> {
            if (arr == null) return emptyList()
            val out = ArrayList<String>(arr.length())
            for (i in 0 until arr.length()) {
                val s = arr.optString(i, "").trim()
                if (s.isNotEmpty()) out.add(s)
            }
            return out
        }
        val peerAliases = LinkedHashMap<String, String>()
        val aliasMapObj = o.optJSONObject("peer_aliases")
        if (aliasMapObj != null) {
            val keys = aliasMapObj.keys()
            while (keys.hasNext()) {
                val k = keys.next().trim()
                val v = aliasMapObj.optString(k, "").trim()
                if (k.isNotEmpty() && v.isNotEmpty()) {
                    peerAliases[k] = v
                }
            }
        }
        val membersArr = o.optJSONArray("members")
        val members = if (membersArr != null && membersArr.length() > 0) {
            ArrayList<AgyTeamMemberSummary>(membersArr.length()).apply {
                for (i in 0 until membersArr.length()) {
                    val m = membersArr.optJSONObject(i) ?: continue
                    val cid = m.optString("conversation_id", "").trim()
                    val shortId = m.optString("short_id", "").trim()
                    if (cid.isEmpty() && shortId.isEmpty()) continue
                    add(
                        AgyTeamMemberSummary(
                            conversationId = cid,
                            shortId = shortId,
                            alias = m.optString("alias", "").trim(),
                            wtPid = m.optLong("wt_pid", 0L),
                            title = m.optString("title", "").trim(),
                            direct = m.optBoolean("direct", false)
                        )
                    )
                }
            }
        } else {
            emptyList()
        }
        return SessionTeamInfo(
            teamId = teamId,
            colorIndex = o.optInt("color_index", 0),
            memberCount = memberCount,
            directPeers = readStrings(o.optJSONArray("direct_peers")),
            peers = readStrings(o.optJSONArray("peers")),
            directPeerLabels = readStrings(o.optJSONArray("direct_peer_labels")),
            peerLabels = readStrings(o.optJSONArray("peer_labels")),
            peerAliases = peerAliases,
            summaryText = o.optString("summary_text", "").trim(),
            members = members,
            lastActiveAt = o.optLong("last_active_at", 0L)
        )
    }

    fun parseActiveTimers(arr: JSONArray?): List<AgyTimerSummary> {
        if (arr == null || arr.length() == 0) return emptyList()
        val out = ArrayList<AgyTimerSummary>(arr.length())
        for (i in 0 until arr.length()) {
            val o = arr.optJSONObject(i) ?: continue
            val tid = o.optString("task_id", "").trim()
            val desc = o.optString("description", "").trim()
            if (tid.isEmpty() && desc.isEmpty()) continue
            out.add(
                AgyTimerSummary(
                    taskId = tid,
                    description = desc.ifBlank { tid },
                    durationSeconds = o.optInt("duration_seconds", 0),
                    cronExpression = o.optString("cron_expression", "").trim(),
                    timerCondition = o.optString("timer_condition", "").trim(),
                    isDaemon = o.optBoolean("is_daemon", false),
                    startedAt = o.optString("started_at", "").trim(),
                    fireAt = o.optString("fire_at", "").trim()
                )
            )
        }
        return out
    }

    fun parseActiveTasks(arr: JSONArray?): List<AgyTaskSummary> {
        if (arr == null || arr.length() == 0) return emptyList()
        val out = ArrayList<AgyTaskSummary>(arr.length())
        for (i in 0 until arr.length()) {
            val o = arr.optJSONObject(i) ?: continue
            val tid = o.optString("task_id", "").trim()
            val desc = o.optString("description", "").trim()
            if (tid.isEmpty() && desc.isEmpty()) continue
            out.add(
                AgyTaskSummary(
                    taskId = tid,
                    kind = o.optString("kind", "").trim(),
                    label = o.optString("label", "").trim(),
                    description = desc.ifBlank { tid },
                    stage = o.optString("stage", "").trim(),
                    isDaemon = o.optBoolean("is_daemon", false),
                    startedAt = o.optString("started_at", "").trim(),
                    logBytes = o.optLong("log_bytes", 0L)
                )
            )
        }
        return out
    }

    fun parseQueuedPrompts(arr: JSONArray?): List<QueuedPrompt> {
        if (arr == null) return emptyList()
        val out = mutableListOf<QueuedPrompt>()
        for (i in 0 until arr.length()) {
            val o = arr.optJSONObject(i) ?: continue
            val txt = o.optString("text", "")
            if (txt.isNotBlank()) {
                out.add(
                    QueuedPrompt(
                        id = o.optString("id", "").ifBlank { "srv-$i" },
                        text = txt,
                        createdAt = o.optLong("created_at", System.currentTimeMillis()),
                        syncedToServer = true
                    )
                )
            }
        }
        return out
    }

    fun parseFsComplete(raw: String): FsCompletePayload {
        val root = JSONObject(raw)
        val entries = mutableListOf<FsCompleteEntry>()
        val arr = root.optJSONArray("entries") ?: JSONArray()
        val maxEntries = 100
        val cap = minOf(arr.length(), maxEntries)
        for (i in 0 until cap) {
            val o = arr.optJSONObject(i) ?: continue
            val name = o.optString("name", "")
            val path = o.optString("path", "")
            if (name.isNotBlank() && path.isNotBlank()) {
                entries.add(
                    FsCompleteEntry(
                        name = name,
                        path = path,
                        isDir = o.optBoolean("is_dir", false),
                        size = o.optLong("size", 0L)
                    )
                )
            }
        }
        val homeDir = root.optString("home_dir", "")
        val defaultCwd = root.optString("default_cwd", "")
        val derivedIsHome = if (root.has("default_cwd_is_home")) {
            root.optBoolean("default_cwd_is_home", false)
        } else {
            val nh = homeDir.trim().replace('\\', '/').let { if (it.length > 1) it.trimEnd('/') else it }.lowercase(java.util.Locale.ROOT)
            val nd = defaultCwd.trim().replace('\\', '/').let { if (it.length > 1) it.trimEnd('/') else it }.lowercase(java.util.Locale.ROOT)
            nh.isNotEmpty() && nh == nd
        }
        return FsCompletePayload(
            os = root.optString("os", ""),
            sep = root.optString("sep", "/").ifBlank { "/" },
            baseDir = root.optString("base_dir", ""),
            parentDir = root.optString("parent_dir", ""),
            homeDir = homeDir,
            defaultCwd = defaultCwd,
            defaultCwdIsHome = derivedIsHome,
            entries = entries,
            truncated = root.optBoolean("truncated", false) || arr.length() > maxEntries
        )
    }

    fun parseChatSnapshot(raw: String): ChatSnapshot {
        val root = JSONObject(raw)
        val items = mutableListOf<AgyChatItem>()
        val arr = root.optJSONArray("items") ?: JSONArray()
        for (i in 0 until arr.length()) {
            val o = arr.getJSONObject(i)
            val tools = mutableListOf<AgyChatTool>()
            val toolArr = o.optJSONArray("tools")
            if (toolArr != null) {
                for (j in 0 until toolArr.length()) {
                    val t = toolArr.getJSONObject(j)
                    tools.add(
                        AgyChatTool(
                            name = t.optString("name", ""),
                            summary = t.optString("summary", ""),
                            argsPreview = t.optString("args_preview", ""),
                            outputPreview = t.optString("output_preview", ""),
                            exitCode = if (t.has("exit_code") && !t.isNull("exit_code")) t.optInt("exit_code") else null,
                            status = t.optString("status", "done")
                        )
                    )
                }
            }
            items.add(
                AgyChatItem(
                    seq = o.optInt("seq", 0),
                    id = o.optString("id", "seq-$i"),
                    role = o.optString("role", "assistant"),
                    content = o.optString("content", ""),
                    thinking = o.optString("thinking", ""),
                    status = o.optString("status", "done"),
                    createdAt = o.optString("created_at", ""),
                    model = o.optString("model", ""),
                    tools = tools,
                    roundtableMeta = parseRoundtableChatMetaJson(o.optJSONObject("roundtable_meta"))
                )
            )
        }
        val pendingObj = root.optJSONObject("pending_question")
        val pendingQuestion = if (pendingObj != null) {
            val qList = mutableListOf<AgyQuestion>()
            val qArr = pendingObj.optJSONArray("questions") ?: JSONArray()
            for (k in 0 until qArr.length()) {
                val qo = qArr.getJSONObject(k)
                val opts = mutableListOf<String>()
                val oArr = qo.optJSONArray("options") ?: JSONArray()
                for (m in 0 until oArr.length()) {
                    opts.add(oArr.optString(m, ""))
                }
                qList.add(
                    AgyQuestion(
                        question = qo.optString("question", ""),
                        isMultiSelect = qo.optBoolean("is_multi_select", false),
                        options = opts
                    )
                )
            }
            if (qList.isNotEmpty()) {
                AgyPendingQuestion(
                    seq = pendingObj.optInt("seq", 0),
                    id = pendingObj.optString("id", ""),
                    questions = qList
                )
            } else null
        } else null

        val pendingAuthPrompt = parsePendingAuthPrompt(root.optJSONObject("pending_auth_prompt"))

        val contextObj = root.optJSONObject("context")
        val contextStats = contextObj?.let { parseContextStats(it) }
        val queuedPrompts = if (root.has("queued_prompts") && !root.isNull("queued_prompts")) {
            parseQueuedPrompts(root.optJSONArray("queued_prompts"))
        } else {
            null
        }
        val queueStatus = parseQueueStatus(root.optJSONObject("queue_status"))

        val hasServerDraft = root.has("draft_text") && !root.isNull("draft_text")
        val serverDraftText = if (hasServerDraft) root.optString("draft_text", "") else ""
        val serverDraftUpdatedAt = if (hasServerDraft) root.optLong("draft_updated_at", 0L) else 0L

        val parsedLastSeq = root.optInt("last_seq", 0)
        val parsedStateSeq = root.optLong("state_seq", 0L).let { if (it > 0L) it else parsedLastSeq.toLong() }

        val hasActiveTimers = root.has("active_timers")
        val activeTimers = if (hasActiveTimers && !root.isNull("active_timers")) parseActiveTimers(root.optJSONArray("active_timers")) else emptyList()
        val hasActiveTasks = root.has("active_tasks")
        val activeTasks = if (hasActiveTasks && !root.isNull("active_tasks")) parseActiveTasks(root.optJSONArray("active_tasks")) else emptyList()
        val hasPlanSteps = root.has("plan_steps")
        val planSteps = if (hasPlanSteps && !root.isNull("plan_steps")) parsePlanSteps(root.optJSONArray("plan_steps")) else emptyList()
        val hasAliasField = root.has("alias")
        val parsedAlias = if (hasAliasField && !root.isNull("alias")) root.optString("alias", "").trim() else ""
        val hasRoleField = root.has("role")
        val parsedRole = if (hasRoleField && !root.isNull("role")) parseSessionRoleSummary(root.optJSONObject("role")) else null
        val hasTeamField = root.has("team")
        val parsedTeam = if (hasTeamField && !root.isNull("team")) root.optJSONObject("team")?.let { parseSessionTeam(it) } else null
        val hasFedExposureField = root.has("fed_exposure")
        val parsedFedExposure = if (hasFedExposureField && !root.isNull("fed_exposure")) {
            parseFedExposureSummary(root.optJSONObject("fed_exposure"))
        } else null
        val hasActiveFedTurnField = root.has("active_fed_turn")
        val parsedActiveFedTurn = if (hasActiveFedTurnField && !root.isNull("active_fed_turn")) {
            parseFedActiveTurnSummary(root.optJSONObject("active_fed_turn"))
        } else null
        val resumeMetaObj = when {
            hasResumeMetaKeys(root) -> root
            hasResumeMetaKeys(root.optJSONObject("meta")) -> root.optJSONObject("meta")
            else -> null
        }
        val hasResumeMetaFields = resumeMetaObj != null
        val parsedResumeMeta = parseResumeMeta(resumeMetaObj)

        val hasRoundtableStateField = root.has("in_roundtable") || root.has("active_roundtable_id")
        val parsedInRoundtable = if (hasRoundtableStateField) root.optBoolean("in_roundtable", false) else false
        val parsedActiveRtId = if (parsedInRoundtable) root.optString("active_roundtable_id", "").trim() else ""
        val parsedActiveRtCount = if (parsedInRoundtable) root.optInt("active_roundtable_count", 0).coerceAtLeast(0) else 0
        val parsedRtTopic = if (parsedInRoundtable) root.optString("roundtable_topic", "").trim() else ""
        val parsedRtRound = if (parsedInRoundtable) root.optInt("roundtable_round", 0).coerceAtLeast(0) else 0
        val parsedRtMaxRounds = if (parsedInRoundtable) root.optInt("roundtable_max_rounds", 0).coerceAtLeast(0) else 0
        val parsedRtPhase = if (parsedInRoundtable) root.optString("roundtable_phase", "").trim() else ""
        val parsedRtSeatState = if (parsedInRoundtable) root.optString("roundtable_seat_state", "").trim() else ""

        val parsedRunState = root.optString("run_state", "idle")
        val parsedMainRunState = root.optString("main_run_state", "").trim().ifEmpty { parsedRunState }
        val parsedRunningTasks = if (root.has("running_tasks")) {
            root.optInt("running_tasks", root.optInt("running_tasks_count", 0))
        } else {
            root.optInt("running_tasks_count", 0)
        }
        val parsedRunningSubagents = if (root.has("running_subagents")) {
            root.optInt("running_subagents", root.optInt("running_subagents_count", 0))
        } else {
            root.optInt("running_subagents_count", 0)
        }
        val parsedWaitingTimers = root.optInt("waiting_timers", activeTimers.size)
        val parsedHasPendingAuth = if (root.has("has_pending_auth")) {
            root.optBoolean("has_pending_auth", pendingAuthPrompt != null)
        } else {
            pendingAuthPrompt != null
        }

        val parsedHasMore = root.optBoolean("has_more", false)
        val windowMeta = normalizeChatWindowMeta(
            windowMode = root.optString("window_mode", ""),
            anchorSeq = root.optInt("anchor_seq", 0),
            hasMore = parsedHasMore,
            hasMoreOlderField = if (root.has("has_more_older")) root.optBoolean("has_more_older", parsedHasMore) else null,
            hasMoreNewer = root.optBoolean("has_more_newer", false)
        )

        val parsedReview = normalizeReviewMeta(
            runState = parsedRunState,
            reviewKind = root.optString("review_kind", ""),
            reviewTargetSeq = root.optInt("review_target_seq", 0)
        )

        return ChatSnapshot(
            type = root.optString("type", "snapshot"),
            conversationId = root.optString("conversation_id", ""),
            provider = root.optString("provider", ""),
            title = root.optString("title", ""),
            boundPid = root.optLong("bound_pid", 0),
            runState = parsedRunState,
            mainRunState = parsedMainRunState,
            stateReason = root.optString("state_reason", ""),
            stateSeq = parsedStateSeq,
            reviewKind = parsedReview.reviewKind,
            reviewTargetSeq = parsedReview.reviewTargetSeq,
            lastSeq = parsedLastSeq,
            totalCount = root.optInt("total_count", items.size),
            hasMore = parsedHasMore,
            windowMode = windowMeta.windowMode,
            anchorSeq = windowMeta.anchorSeq,
            hasMoreOlder = windowMeta.hasMoreOlder,
            hasMoreNewer = windowMeta.hasMoreNewer,
            items = items,
            pendingQuestion = pendingQuestion,
            pendingAuthPrompt = pendingAuthPrompt,
            context = contextStats,
            runningTasksCount = parsedRunningTasks,
            runningSubagentsCount = parsedRunningSubagents,
            waitingTimers = parsedWaitingTimers,
            hasPendingAuth = parsedHasPendingAuth,
            hasActiveTimers = hasActiveTimers,
            activeTimers = activeTimers,
            hasActiveTasks = hasActiveTasks,
            activeTasks = activeTasks,
            hasPlanSteps = hasPlanSteps,
            planSteps = planSteps,
            queuedPrompts = queuedPrompts,
            queueStatus = queueStatus,
            hasServerDraft = hasServerDraft,
            draftText = serverDraftText,
            draftUpdatedAt = serverDraftUpdatedAt,
            hasAliasField = hasAliasField,
            alias = parsedAlias,
            hasRoleField = hasRoleField,
            role = parsedRole,
            hasTeamField = hasTeamField,
            team = parsedTeam,
            hasFedExposureField = hasFedExposureField,
            fedExposure = parsedFedExposure,
            hasActiveFedTurnField = hasActiveFedTurnField,
            activeFedTurn = parsedActiveFedTurn,
            hasResumeMetaFields = hasResumeMetaFields,
            resumeCwd = parsedResumeMeta.resumeCwd,
            resumeCwdSource = parsedResumeMeta.resumeCwdSource,
            resumeCmd = parsedResumeMeta.resumeCmd,
            resumeArgs = parsedResumeMeta.resumeArgs,
            resumeArgsList = parsedResumeMeta.resumeArgsList,
            resumeCmdSource = parsedResumeMeta.resumeCmdSource,
            resumeLocked = parsedResumeMeta.resumeLocked,
            hasRoundtableStateField = hasRoundtableStateField,
            inRoundtable = parsedInRoundtable,
            activeRoundtableId = parsedActiveRtId,
            activeRoundtableCount = parsedActiveRtCount,
            roundtableTopic = parsedRtTopic,
            roundtableRound = parsedRtRound,
            roundtableMaxRounds = parsedRtMaxRounds,
            roundtablePhase = parsedRtPhase,
            roundtableSeatState = parsedRtSeatState,
            incremental = root.optBoolean("incremental", false),
            fullResetRequired = root.optBoolean("full_reset_required", false)
        )
    }

    internal data class ReviewMeta(
        val reviewKind: String = "",
        val reviewTargetSeq: Int = 0
    )

    internal fun normalizeReviewMeta(
        runState: String?,
        reviewKind: String?,
        reviewTargetSeq: Int
    ): ReviewMeta {
        if (runState.orEmpty().trim() != SessionStateHelper.STATE_NEEDS_REVIEW) {
            return ReviewMeta()
        }
        val k = reviewKind.orEmpty().trim()
        return ReviewMeta(
            reviewKind = if (k in SessionStateHelper.KNOWN_REVIEW_KINDS) k else "",
            reviewTargetSeq = reviewTargetSeq.coerceAtLeast(0)
        )
    }

    /**
     * Pure-JVM helper for parsing `review_kind` and `review_target_seq` from chat/dismiss JSON
     * payloads (shares `normalizeReviewMeta` with `parseChatSnapshot` / `parseConversations`).
     */
    internal fun parseReviewMetaFromJson(raw: String): ReviewMeta {
        val root = PureJsonReader(raw).parseRootObject()
        return normalizeReviewMeta(
            runState = root.strField("run_state", ""),
            reviewKind = root.strField("review_kind", ""),
            reviewTargetSeq = root.intField("review_target_seq", 0)
        )
    }

    internal data class ChatWindowMeta(
        val windowMode: String = "",
        val anchorSeq: Int = 0,
        val hasMoreOlder: Boolean = false,
        val hasMoreNewer: Boolean = false
    )

    internal fun normalizeChatWindowMeta(
        windowMode: String?,
        anchorSeq: Int,
        hasMore: Boolean,
        hasMoreOlderField: Boolean?,
        hasMoreNewer: Boolean
    ): ChatWindowMeta {
        return ChatWindowMeta(
            windowMode = windowMode.orEmpty().trim(),
            anchorSeq = anchorSeq.coerceAtLeast(0),
            hasMoreOlder = hasMoreOlderField ?: hasMore,
            hasMoreNewer = hasMoreNewer
        )
    }

    /**
     * Pure-JVM helper for parsing `around_seq` window metadata directly from a `/api/agy/chat` JSON
     * payload (shares `normalizeChatWindowMeta` with `parseChatSnapshot`).
     */
    internal fun parseChatWindowMetaFromJson(raw: String): ChatWindowMeta {
        val root = PureJsonReader(raw).parseRootObject()
        val hasMore = root.boolField("has_more", false)
        val hasMoreOlderField = if (root.containsKey("has_more_older") && root["has_more_older"] != null) {
            root.boolField("has_more_older", hasMore)
        } else {
            null
        }
        return normalizeChatWindowMeta(
            windowMode = root.strField("window_mode", ""),
            anchorSeq = root.intField("anchor_seq", 0),
            hasMore = hasMore,
            hasMoreOlderField = hasMoreOlderField,
            hasMoreNewer = root.boolField("has_more_newer", false)
        )
    }

    /**
     * Pure-JVM JSON object key probe used by `AgyApiClient.isLegacySessionFilesNotFound` so HTTP 404
     * legacy-route vs structured-JSON error detection is directly testable on pure JVM.
     */
    internal fun parseJsonObjectKeysOrNull(raw: String): Set<String>? {
        return runCatching { PureJsonReader(raw).parseRootObject().keys }.getOrNull()
    }

    /**
     * Pure-JVM JSON object top-level parser returning stringified scalar fields (used to classify
     * structured business 404 JSON responses vs legacy plain-text 404 on pure JVM).
     */
    internal fun parseJsonObjectMapOrNull(raw: String): Map<String, Any?>? {
        return runCatching { PureJsonReader(raw).parseRootObject() }.getOrNull()
    }

    /**
     * Pure-JVM RFC 8259 parser for Roundtable 2.0 / 3.0 record payloads (zero `org.json` dependency
     * so unit tests verify the exact production parser across 9+1 seat states, 7 round_phase values,
     * speak queue, R2 stances/final_thought, R3 votes/vote_tally/agreed/disputed/rejected,
     * `event_seq` & legacy v2 server compatibility).
     */
    fun parseRoundtableRecordFromJson(raw: String): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableRecord {
        val root = PureJsonReader(raw).parseRootObject()
        val target = root.objField("roundtable") ?: root
        return parseRoundtableRecordMap(target)
    }

    fun parseRoundtableListPayloadFromJson(raw: String): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableListPayload {
        val root = PureJsonReader(raw).parseRootObject()
        val arr = if (root.containsKey("roundtables")) root.listField("roundtables") else root.listField("items")
        val out = ArrayList<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableRecord>(arr.size)
        for (entry in arr) {
            @Suppress("UNCHECKED_CAST")
            val m = entry as? Map<String, Any?> ?: continue
            out.add(parseRoundtableRecordMap(m))
        }
        val derivedActive = out.count {
            it.status.equals("RUNNING", ignoreCase = true) || it.status.equals("CONVERGING", ignoreCase = true)
        }
        val derivedHistory = out.size - derivedActive
        return io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableListPayload(
            ok = root.boolField("ok", true),
            roundtables = out,
            total = root.intField("total", out.size).coerceAtLeast(0),
            activeCount = root.intField("active_count", derivedActive).coerceAtLeast(0),
            historyCount = root.intField("history_count", derivedHistory).coerceAtLeast(0),
            hasMore = root.boolField("has_more", false)
        )
    }

    fun parseRoundtableListFromJson(raw: String): List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableRecord> {
        return parseRoundtableListPayloadFromJson(raw).roundtables
    }

    fun parseRoundtableOverviewListFromJson(raw: String): List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview> {
        val root = PureJsonReader(raw).parseRootObject()
        val arr = root.listField("active_roundtables")
        val out = ArrayList<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview>(arr.size)
        for (entry in arr) {
            @Suppress("UNCHECKED_CAST")
            val m = entry as? Map<String, Any?> ?: continue
            parseRoundtableOverviewMap(m)?.let { out.add(it) }
        }
        return out
    }

    /**
     * Pure-JVM helper parsing `active_roundtables[]` and per-tab roundtable state from a
     * `GET /api/agy/conversations` JSON payload (zero `org.json` dependency for unit testing).
     */
    internal fun parseConversationsRoundtableFieldsFromJson(
        raw: String
    ): Pair<List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview>, Map<Long, TabRoundtableState>> {
        val root = PureJsonReader(raw).parseRootObject()
        val overviews = ArrayList<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview>()
        for (entry in root.listField("active_roundtables")) {
            @Suppress("UNCHECKED_CAST")
            val m = entry as? Map<String, Any?> ?: continue
            parseRoundtableOverviewMap(m)?.let { overviews.add(it) }
        }
        val tabStates = LinkedHashMap<Long, TabRoundtableState>()
        for (entry in root.listField("tabs")) {
            @Suppress("UNCHECKED_CAST")
            val t = entry as? Map<String, Any?> ?: continue
            val pid = t.longField("wt_pid", 0L)
            val inRt = t.boolField("in_roundtable", false)
            tabStates[pid] = TabRoundtableState(
                inRoundtable = inRt,
                activeRoundtableId = if (inRt) t.strField("active_roundtable_id", "").trim() else "",
                activeRoundtableCount = if (inRt) t.intField("active_roundtable_count", 0).coerceAtLeast(0) else 0,
                roundtableTopic = if (inRt) t.strField("roundtable_topic", "").trim() else "",
                roundtableRound = if (inRt) t.intField("roundtable_round", 0).coerceAtLeast(0) else 0,
                roundtableMaxRounds = if (inRt) t.intField("roundtable_max_rounds", 0).coerceAtLeast(0) else 0,
                roundtablePhase = if (inRt) t.strField("roundtable_phase", "").trim() else "",
                roundtableSeatState = if (inRt) t.strField("roundtable_seat_state", "").trim() else ""
            )
        }
        return overviews to tabStates
    }

    /**
     * Pure-JVM helper parsing `roundtable_meta` from a single chat item JSON object.
     */
    fun parseChatItemRoundtableMetaFromJson(raw: String): RoundtableChatMeta? {
        val root = runCatching { PureJsonReader(raw).parseRootObject() }.getOrNull() ?: return null
        val target = root.objField("roundtable_meta") ?: root
        return parseRoundtableChatMetaMap(target)
    }

    /**
     * Pure-JVM helper parsing `hasRoundtableStateField` + `TabRoundtableState` from a chat snapshot/WS JSON frame.
     */
    internal fun parseChatSnapshotRoundtableStateFromJson(raw: String): Pair<Boolean, TabRoundtableState> {
        val root = PureJsonReader(raw).parseRootObject()
        val hasField = root.containsKey("in_roundtable") || root.containsKey("active_roundtable_id")
        if (!hasField) return false to TabRoundtableState()
        val inRt = root.boolField("in_roundtable", false)
        if (!inRt) return true to TabRoundtableState(inRoundtable = false)
        return true to TabRoundtableState(
            inRoundtable = true,
            activeRoundtableId = root.strField("active_roundtable_id", "").trim(),
            activeRoundtableCount = root.intField("active_roundtable_count", 0).coerceAtLeast(0),
            roundtableTopic = root.strField("roundtable_topic", "").trim(),
            roundtableRound = root.intField("roundtable_round", 0).coerceAtLeast(0),
            roundtableMaxRounds = root.intField("roundtable_max_rounds", 0).coerceAtLeast(0),
            roundtablePhase = root.strField("roundtable_phase", "").trim(),
            roundtableSeatState = root.strField("roundtable_seat_state", "").trim()
        )
    }

    private fun parseRoundtableOverviewMap(m: Map<String, Any?>): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview? {
        val id = m.strField("roundtable_id", "").trim()
        if (id.isEmpty()) return null
        val maxR = when {
            m.containsKey("max_rounds") && m["max_rounds"] != null -> m.intField("max_rounds", io.qzz.ifly.agychat.Wave3AndroidLogic.ROUNDTABLE_DEFAULT_ROUNDS)
            m.containsKey("total_rounds") && m["total_rounds"] != null -> m.intField("total_rounds", io.qzz.ifly.agychat.Wave3AndroidLogic.ROUNDTABLE_DEFAULT_ROUNDS)
            else -> io.qzz.ifly.agychat.Wave3AndroidLogic.ROUNDTABLE_DEFAULT_ROUNDS
        }.coerceAtLeast(1)
        return io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview(
            roundtableId = id,
            topic = m.strField("topic", "").trim(),
            status = m.strField("status", "RUNNING").trim().ifEmpty { "RUNNING" },
            currentRound = m.intField("current_round", 1).coerceAtLeast(1),
            maxRounds = maxR,
            roundPhase = m.strField("round_phase", "").trim(),
            speakingAlias = m.strField("speaking_alias", "").trim(),
            queuedCount = m.intField("queued_count", 0).coerceAtLeast(0),
            thinkingCount = m.intField("thinking_count", 0).coerceAtLeast(0),
            seatCount = m.intField("seat_count", 0).coerceAtLeast(0),
            agreedCount = m.intField("agreed_count", 0).coerceAtLeast(0),
            disputedCount = m.intField("disputed_count", 0).coerceAtLeast(0),
            updatedAtMs = m.longField("updated_at_ms", 0L).coerceAtLeast(0L)
        )
    }

    private fun parseRoundtableChatMetaMap(m: Map<String, Any?>): RoundtableChatMeta? {
        val rtId = m.strField("roundtable_id", "").trim()
        val topic = m.strField("topic", "").trim()
        val kind = m.strField("kind", "").trim()
        val summary = m.strField("summary", "").trim()
        if (rtId.isEmpty() && topic.isEmpty() && kind.isEmpty() && summary.isEmpty()) return null
        return RoundtableChatMeta(
            roundtableId = rtId,
            topic = topic,
            round = m.intField("round", 0).coerceAtLeast(0),
            maxRounds = m.intField("max_rounds", 0).coerceAtLeast(0),
            phaseLabel = m.strField("phase_label", "").trim(),
            seatId = m.strField("seat_id", "").trim(),
            kind = kind,
            summary = summary,
            collapsedByDefault = m.boolField("collapsed_by_default", true)
        )
    }

    fun parseRoundtableInterjectResultFromJson(raw: String): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableInterjectResult {
        val root = PureJsonReader(raw).parseRootObject()
        val rtMap = root.objField("roundtable") ?: root
        val msgMap = root.objField("message")
        return io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableInterjectResult(
            ok = root.boolField("ok", true),
            roundtable = parseRoundtableRecordMap(rtMap),
            message = msgMap?.let { parseRoundtableMessageMap(it) },
            triggeredRound = root.intField("triggered_round", 0)
        )
    }

    fun parseRoundtableUpdateEventFromJson(raw: String): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableUpdateEvent? {
        val root = runCatching { PureJsonReader(raw).parseRootObject() }.getOrNull() ?: return null
        if (root.strField("type", "") != "roundtable_updated") return null
        val rtId = root.strField("roundtable_id", "").trim()
        if (rtId.isEmpty()) return null
        val seats = if (root.containsKey("seats") && root["seats"] != null) {
            parseRoundtableSeatList(root.listField("seats"))
        } else {
            null
        }
        val latestMsg = root.objField("latest_message")?.let { parseRoundtableMessageMap(it) }
        val summaryCard = root.objField("summary_card")?.let { parseRoundtableSummaryMap(it) }
        val hasSpeakQueue = root.containsKey("speak_queue")
        val speakQueue = if (hasSpeakQueue) parseRoundtableStringList(root.listField("speak_queue")) else emptyList()
        val hasActiveSpeaker = root.containsKey("active_speaker_seat_id")
        val activeSpeaker = if (hasActiveSpeaker) root.strField("active_speaker_seat_id", "").trim() else ""
        val hasVoteProposals = root.containsKey("vote_proposals")
        val voteProposals = if (hasVoteProposals) parseRoundtableVoteProposalList(root.listField("vote_proposals")) else emptyList()
        val schemaVer = root.intField("schema_version", root.intField("protocol_version", 0)).coerceAtLeast(0)
        return io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableUpdateEvent(
            roundtableId = rtId,
            eventSeq = root.longField("event_seq", 0L).coerceAtLeast(0L),
            status = root.strField("status", "").trim(),
            roundPhase = root.strField("round_phase", "").trim(),
            currentRound = root.intField("current_round", 0).coerceAtLeast(0),
            maxRounds = root.intField("max_rounds", 0).coerceAtLeast(0),
            roundDeadlineMs = root.longField("round_deadline_ms", 0L).coerceAtLeast(0L),
            changedSeatId = root.strField("changed_seat_id", "").trim(),
            seats = seats,
            latestMsgId = root.strField("latest_msg_id", "").trim(),
            latestMessage = latestMsg,
            summaryCard = summaryCard,
            schemaVersion = schemaVer,
            hasSpeakQueue = hasSpeakQueue,
            speakQueue = speakQueue,
            hasActiveSpeakerSeatId = hasActiveSpeaker,
            activeSpeakerSeatId = activeSpeaker,
            hasVoteProposals = hasVoteProposals,
            voteProposals = voteProposals,
            updatedAtMs = root.longField("updated_at_ms", 0L).coerceAtLeast(0L),
            topic = root.strField("topic", "").trim()
        )
    }

    private fun parseRoundtableSeatList(arr: List<Any?>): List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableSeat> {
        val seats = ArrayList<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableSeat>(arr.size)
        for (entry in arr) {
            @Suppress("UNCHECKED_CAST")
            val s = entry as? Map<String, Any?> ?: continue
            seats.add(
                io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableSeat(
                    seatId = s.strField("seat_id", ""),
                    wtPid = s.longField("wt_pid", 0L),
                    conversationId = s.strField("conversation_id", ""),
                    shortCode = s.strField("short_code", ""),
                    alias = s.strField("alias", ""),
                    roleBadge = s.strField("role_badge", ""),
                    colorSlot = s.strField("color_slot", "slate").ifBlank { "slate" },
                    provider = s.strField("provider", ""),
                    hostHandle = s.strField("host_handle", ""),
                    state = io.qzz.ifly.agychat.RoundtableV2Logic.normalizeSeatState(s.strField("state", "pending")),
                    errorReason = s.strField("error_reason", ""),
                    lastReqId = s.strField("last_req_id", ""),
                    replyCount = s.intField("reply_count", 0),
                    retryCount = s.intField("retry_count", 0).coerceAtLeast(0),
                    queuePosition = s.intField("queue_position", 0).coerceAtLeast(0),
                    thinkingStartedAtMs = s.longField("thinking_started_at_ms", 0L).coerceAtLeast(0L),
                    thoughtCompletedAtMs = s.longField("thought_completed_at_ms", 0L).coerceAtLeast(0L),
                    spokenAtMs = s.longField("spoken_at_ms", 0L).coerceAtLeast(0L),
                    thinkingDurationMs = s.longField("thinking_duration_ms", 0L).coerceAtLeast(0L),
                    speakOrder = s.intField("speak_order", 0).coerceAtLeast(0)
                )
            )
        }
        return seats
    }

    private fun parseRoundtableStringList(arr: List<Any?>): List<String> {
        val out = ArrayList<String>(arr.size)
        for (entry in arr) {
            val s = entry?.toString()?.trim().orEmpty()
            if (s.isNotEmpty()) out.add(s)
        }
        return out
    }

    private fun parseRoundtableVoteProposalList(
        arr: List<Any?>
    ): List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableVoteProposal> {
        val out = ArrayList<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableVoteProposal>(arr.size)
        for (entry in arr) {
            when (entry) {
                is Map<*, *> -> {
                    @Suppress("UNCHECKED_CAST")
                    val p = entry as Map<String, Any?>
                    val pid = p.strField("proposal_id", p.strField("id", "")).trim()
                    val title = p.strField("title", p.strField("topic", "")).trim()
                    val summary = p.strField("summary", p.strField("description", "")).trim()
                    if (pid.isNotEmpty() || title.isNotEmpty()) {
                        out.add(
                            io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableVoteProposal(
                                proposalId = pid,
                                title = title,
                                summary = summary
                            )
                        )
                    }
                }
                is String -> {
                    val clean = entry.trim()
                    if (clean.isNotEmpty()) {
                        out.add(
                            io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableVoteProposal(
                                proposalId = "p_${out.size + 1}",
                                title = clean
                            )
                        )
                    }
                }
            }
        }
        return out
    }

    private fun normalizeWireVoteChoice(raw: String): String {
        val clean = raw.trim().lowercase(java.util.Locale.ROOT)
        return when {
            clean == "approve" || clean == "agree" || clean == "support" || clean == "yes" ||
                clean.contains("赞成") || clean.contains("同意") || clean.contains("支持") -> "approve"
            clean == "reject" || clean == "oppose" || clean == "disagree" || clean == "no" ||
                clean.contains("反对") || clean.contains("不同意") || clean.contains("否决") -> "reject"
            clean == "reserve" || clean == "abstain" || clean == "neutral" ||
                clean.contains("保留") || clean.contains("弃权") -> "reserve"
            clean.isNotEmpty() -> "reserve"
            else -> ""
        }
    }

    private fun parseRoundtableStanceList(
        arr: List<Any?>
    ): List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableStance> {
        val out = ArrayList<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableStance>(arr.size)
        for (entry in arr) {
            @Suppress("UNCHECKED_CAST")
            val st = entry as? Map<String, Any?> ?: continue
            val target = st.strField("target_seat", st.strField("target", "")).trim()
            val posRaw = st.strField("position", st.strField("stance", "")).trim().lowercase(java.util.Locale.ROOT)
            val pos = when {
                posRaw == "support" || posRaw == "agree" || posRaw.contains("支持") || posRaw.contains("认同") -> "support"
                posRaw == "oppose" || posRaw == "disagree" || posRaw.contains("反驳") || posRaw.contains("反对") -> "oppose"
                posRaw.isNotEmpty() -> "reserve"
                else -> ""
            }
            val reason = st.strField("reason", "").trim()
            if (target.isNotEmpty() || pos.isNotEmpty() || reason.isNotEmpty()) {
                out.add(
                    io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableStance(
                        targetSeat = target,
                        position = pos.ifEmpty { "reserve" },
                        reason = reason
                    )
                )
            }
        }
        return out
    }

    private fun parseRoundtableVoteList(
        arr: List<Any?>
    ): List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableVote> {
        val out = ArrayList<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableVote>(arr.size)
        for (entry in arr) {
            @Suppress("UNCHECKED_CAST")
            val v = entry as? Map<String, Any?> ?: continue
            val pid = v.strField("proposal_id", "").trim()
            val title = v.strField("title", v.strField("proposal_title", v.strField("topic", ""))).trim()
            val rawChoice = v.strField("choice", v.strField("ballot", "")).trim()
            val rawStance = v.strField("raw_stance", "").trim()
            val choice = normalizeWireVoteChoice(rawChoice.ifEmpty { rawStance })
            val reason = v.strField("reason", "").trim()
            if (pid.isNotEmpty() || title.isNotEmpty() || choice.isNotEmpty()) {
                out.add(
                    io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableVote(
                        proposalId = pid,
                        title = title,
                        choice = choice.ifEmpty { "reserve" },
                        rawStance = rawStance,
                        reason = reason
                    )
                )
            }
        }
        return out
    }

    private fun parseRoundtableVoteTallyList(
        arr: List<Any?>,
        defaultOutcome: String = ""
    ): List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableVoteTally> {
        val out = ArrayList<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableVoteTally>(arr.size)
        for (entry in arr) {
            when (entry) {
                is String -> {
                    val clean = entry.trim()
                    if (clean.isNotEmpty()) {
                        out.add(
                            io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableVoteTally(
                                topic = clean,
                                outcome = defaultOutcome
                            )
                        )
                    }
                }
                is Map<*, *> -> {
                    @Suppress("UNCHECKED_CAST")
                    val t = entry as Map<String, Any?>
                    val votersArr = if (t.containsKey("voters")) t.listField("voters") else t.listField("ballots")
                    val voters = ArrayList<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableVoterBallot>(votersArr.size)
                    for (vEntry in votersArr) {
                        @Suppress("UNCHECKED_CAST")
                        val vb = vEntry as? Map<String, Any?> ?: continue
                        val seatId = vb.strField("seat_id", "").trim()
                        val alias = vb.strField("alias", vb.strField("seat", "")).trim()
                        val choice = normalizeWireVoteChoice(vb.strField("choice", vb.strField("ballot", "")))
                        if (seatId.isNotEmpty() || alias.isNotEmpty() || choice.isNotEmpty()) {
                            voters.add(
                                io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableVoterBallot(
                                    seatId = seatId,
                                    alias = alias,
                                    colorSlot = vb.strField("color_slot", "slate").ifBlank { "slate" },
                                    choice = choice.ifEmpty { "reserve" },
                                    reason = vb.strField("reason", "").trim()
                                )
                            )
                        }
                    }
                    val positions = mutableListOf<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtablePosition>()
                    for (pEntry in t.listField("positions")) {
                        @Suppress("UNCHECKED_CAST")
                        val p = pEntry as? Map<String, Any?> ?: continue
                        positions.add(
                            io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtablePosition(
                                seat = p.strField("seat", p.strField("alias", "")),
                                colorSlot = p.strField("color_slot", "slate").ifBlank { "slate" },
                                stance = p.strField("stance", p.strField("reason", ""))
                            )
                        )
                    }
                    val approve = t.intField("approve_count", 0).coerceAtLeast(0)
                    val reject = t.intField("reject_count", 0).coerceAtLeast(0)
                    val reserve = if (t.containsKey("reserve_count")) {
                        t.intField("reserve_count", 0)
                    } else {
                        t.intField("abstain_count", 0)
                    }.coerceAtLeast(0)
                    val totalVoters = t.intField("total_voters", approve + reject + reserve).coerceAtLeast(0)
                    val topic = t.strField("topic", t.strField("title", "")).trim()
                    val pid = t.strField("proposal_id", "").trim()
                    if (topic.isEmpty() && pid.isEmpty() && totalVoters == 0 && voters.isEmpty()) continue
                    out.add(
                        io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableVoteTally(
                            proposalId = pid,
                            topic = topic,
                            approveCount = approve,
                            rejectCount = reject,
                            reserveCount = reserve,
                            totalVoters = totalVoters,
                            unvotedSeats = parseRoundtableStringList(t.listField("unvoted_seats")),
                            outcome = t.strField("outcome", defaultOutcome).trim().ifEmpty { defaultOutcome },
                            outcomeReason = t.strField("outcome_reason", "").trim(),
                            decisionPrompt = t.strField("decision_prompt", t.strField("decision_note", "")).trim(),
                            voters = voters,
                            positions = positions
                        )
                    )
                }
            }
        }
        return out
    }

    private fun parseRoundtableMessageMap(m: Map<String, Any?>): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableMessage {
        val secObj = m.objField("structured_sections")
        val sections = secObj?.let {
            val parsed = io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableDebateSections(
                agrees = parseRoundtableStringList(it.listField("agrees")),
                disagrees = parseRoundtableStringList(it.listField("disagrees")),
                additions = parseRoundtableStringList(it.listField("additions"))
            )
            if (parsed.isEmpty) null else parsed
        }
        val finalThought = m.strField("final_thought", "").trim()
            .ifEmpty { m.strField("final_view", "").trim() }
        return io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableMessage(
            msgId = m.strField("msg_id", ""),
            round = m.intField("round", 1).coerceAtLeast(1),
            seatId = m.strField("seat_id", ""),
            alias = m.strField("alias", ""),
            roleBadge = m.strField("role_badge", ""),
            colorSlot = m.strField("color_slot", "slate").ifBlank { "slate" },
            kind = m.strField("kind", "opinion").ifBlank { "opinion" },
            content = m.strField("content", ""),
            reqId = m.strField("req_id", ""),
            createdAtMs = m.longField("created_at_ms", 0L),
            structuredSections = sections,
            stance = m.strField("stance", "").trim(),
            speakOrder = m.intField("speak_order", 0).coerceAtLeast(0),
            thoughtCompletedAtMs = m.longField("thought_completed_at_ms", 0L).coerceAtLeast(0L),
            spokenAtMs = m.longField("spoken_at_ms", 0L).coerceAtLeast(0L),
            thinkingDurationMs = m.longField("thinking_duration_ms", 0L).coerceAtLeast(0L),
            stances = parseRoundtableStanceList(m.listField("stances")),
            finalThought = finalThought,
            votes = parseRoundtableVoteList(m.listField("votes"))
        )
    }

    private fun parseRoundtableSummaryMap(sc: Map<String, Any?>): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableSummaryCard {
        val consensus = parseRoundtableStringList(sc.listField("consensus"))
        val decisions = parseRoundtableStringList(sc.listField("decisions_needed")).ifEmpty {
            parseRoundtableStringList(sc.listField("decisions_for_user"))
        }
        val divs = mutableListOf<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableDivergence>()
        for (entry in sc.listField("divergences")) {
            @Suppress("UNCHECKED_CAST")
            val d = entry as? Map<String, Any?> ?: continue
            val posList = mutableListOf<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtablePosition>()
            for (pEntry in d.listField("positions")) {
                @Suppress("UNCHECKED_CAST")
                val p = pEntry as? Map<String, Any?> ?: continue
                posList.add(
                    io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtablePosition(
                        seat = p.strField("seat", ""),
                        colorSlot = p.strField("color_slot", "slate").ifBlank { "slate" },
                        stance = p.strField("stance", "")
                    )
                )
            }
            divs.add(
                io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableDivergence(
                    point = d.strField("point", ""),
                    positions = posList
                )
            )
        }
        val dissents = mutableListOf<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableDissent>()
        for (entry in sc.listField("dissents")) {
            @Suppress("UNCHECKED_CAST")
            val ds = entry as? Map<String, Any?> ?: continue
            dissents.add(
                io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableDissent(
                    seat = ds.strField("seat", ""),
                    colorSlot = ds.strField("color_slot", "slate").ifBlank { "slate" },
                    point = ds.strField("point", ""),
                    reason = ds.strField("reason", "")
                )
            )
        }
        val voteTally = parseRoundtableVoteTallyList(sc.listField("vote_tally"))
        val agreedItems = parseRoundtableVoteTallyList(sc.listField("agreed_items"), defaultOutcome = "agreed")
        val disputedItems = parseRoundtableVoteTallyList(sc.listField("disputed_items"), defaultOutcome = "disputed")
        val rejectedItems = parseRoundtableVoteTallyList(sc.listField("rejected_items"), defaultOutcome = "rejected")
        return io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableSummaryCard(
            consensus = consensus,
            divergences = divs,
            dissents = dissents,
            decisionsNeeded = decisions,
            recommendedNextAction = sc.strField("recommended_next_action", ""),
            generatedBy = sc.strField("generated_by", ""),
            voteTally = voteTally,
            agreedItems = agreedItems,
            disputedItems = disputedItems,
            rejectedItems = rejectedItems
        )
    }

    private fun parseRoundtableRecordMap(obj: Map<String, Any?>): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableRecord {
        val seats = parseRoundtableSeatList(obj.listField("seats"))
        val messages = mutableListOf<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableMessage>()
        for (entry in obj.listField("messages")) {
            @Suppress("UNCHECKED_CAST")
            val m = entry as? Map<String, Any?> ?: continue
            messages.add(parseRoundtableMessageMap(m))
        }
        val summaryCard = obj.objField("summary_card")?.let { parseRoundtableSummaryMap(it) }
        val autoAdv = obj.boolField("auto_advance", false)
        val autoConv = if (obj.containsKey("auto_converge") && obj["auto_converge"] != null) {
            obj.boolField("auto_converge", autoAdv)
        } else {
            autoAdv
        }
        val schemaVer = obj.intField("schema_version", obj.intField("protocol_version", 0)).coerceAtLeast(0)
        val defaultMaxR = if (schemaVer >= io.qzz.ifly.agychat.Wave3AndroidLogic.ROUNDTABLE_SCHEMA_VERSION_V3) {
            io.qzz.ifly.agychat.Wave3AndroidLogic.ROUNDTABLE_DEFAULT_ROUNDS
        } else {
            2
        }
        return io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableRecord(
            roundtableId = obj.strField("roundtable_id", ""),
            topic = obj.strField("topic", ""),
            mode = obj.strField("mode", "review").ifBlank { "review" },
            status = obj.strField("status", "RUNNING").ifBlank { "RUNNING" },
            roundPhase = obj.strField("round_phase", "").trim(),
            currentRound = obj.intField("current_round", 1).coerceAtLeast(1),
            maxRounds = obj.intField("max_rounds", defaultMaxR).coerceAtLeast(1),
            autoAdvance = autoAdv,
            autoConverge = autoConv,
            interjectCount = obj.intField("interject_count", 0).coerceAtLeast(0),
            eventSeq = obj.longField("event_seq", 0L).coerceAtLeast(0L),
            roundTimeoutSec = obj.intField("round_timeout_sec", 180),
            roundDeadlineMs = obj.longField("round_deadline_ms", 0L),
            createdAtMs = obj.longField("created_at_ms", 0L),
            updatedAtMs = obj.longField("updated_at_ms", 0L),
            seats = seats,
            messages = messages,
            summaryCard = summaryCard,
            schemaVersion = schemaVer,
            speakQueue = parseRoundtableStringList(obj.listField("speak_queue")),
            activeSpeakerSeatId = obj.strField("active_speaker_seat_id", "").trim(),
            speakPacingMs = obj.longField("speak_pacing_ms", 0L).coerceAtLeast(0L),
            voteProposals = parseRoundtableVoteProposalList(obj.listField("vote_proposals")),
            messageCount = obj.intField("message_count", messages.size).coerceAtLeast(0),
            latestMessagePreview = obj.strField("latest_message_preview", "").trim(),
            noteInterjectCount = obj.intField("note_interject_count", 0).coerceAtLeast(0)
        )
    }

    /**
     * Pure-JVM RFC 8259 parser for `GET /api/agy/session-files` responses (no Android `org.json`
     * stub dependency so unit tests execute the exact production parser directly).
     */
    fun parseSessionFilesResponse(raw: String): SessionFilesResponse {
        val root = PureJsonReader(raw).parseRootObject()
        val countsObj = root.objField("counts")
        val counts = if (countsObj != null) {
            SessionFileCounts(
                all = countsObj.intField("all", 0),
                image = countsObj.intField("image", 0),
                doc = countsObj.intField("doc", 0),
                code = countsObj.intField("code", 0),
                other = countsObj.intField("other", 0)
            )
        } else {
            SessionFileCounts()
        }
        val itemsArr = root.listField("items")
        val items = ArrayList<SessionFileItem>(itemsArr.size)
        for (entry in itemsArr) {
            @Suppress("UNCHECKED_CAST")
            val o = entry as? Map<String, Any?> ?: continue
            val seqsArr = o.listField("recent_seqs")
            val seqs = if (seqsArr.isNotEmpty()) {
                ArrayList<Int>(seqsArr.size).apply {
                    for (el in seqsArr) {
                        val s = (el as? Number)?.toInt() ?: continue
                        if (s > 0) add(s)
                    }
                }
            } else {
                emptyList()
            }
            val rawPath = o.strField("path", "").trim()
            val rawDisplay = o.strField("display_path", "").trim()
            val rawName = o.strField("name", "").trim()
                .ifEmpty { rawDisplay.substringAfterLast('/').substringAfterLast('\\') }
                .ifEmpty { rawPath.substringAfterLast('/').substringAfterLast('\\') }
            items.add(
                SessionFileItem(
                    id = o.strField("id", "").trim(),
                    path = rawPath,
                    displayPath = rawDisplay.ifEmpty { rawPath },
                    name = rawName,
                    ext = o.strField("ext", "").trim().lowercase(),
                    category = o.strField("category", "other").trim().lowercase()
                        .takeIf { it in setOf("image", "doc", "code", "other") } ?: "other",
                    mimeType = o.strField("mime_type", "").trim(),
                    sizeBytes = o.longField("size_bytes", 0L).coerceAtLeast(0L),
                    mtimeMs = o.longField("mtime_ms", 0L).coerceAtLeast(0L),
                    exists = o.boolField("exists", true),
                    downloadable = o.boolField("downloadable", true),
                    previewable = o.boolField("previewable", false),
                    sourceKind = o.strField("source_kind", "").trim(),
                    toolName = o.strField("tool_name", "").trim(),
                    latestSeq = o.intField("latest_seq", 0).coerceAtLeast(0),
                    latestMsgId = o.strField("latest_msg_id", "").trim(),
                    latestRole = o.strField("latest_role", "").trim(),
                    latestAt = o.strField("latest_at", "").trim(),
                    occurrenceCount = o.intField("occurrence_count", 1).coerceAtLeast(1),
                    recentSeqs = seqs
                )
            )
        }
        return SessionFilesResponse(
            ok = root.boolField("ok", true),
            conversationId = root.strField("conversation_id", "").trim(),
            boundPid = root.longField("bound_pid", 0L),
            category = root.strField("category", "all").trim().lowercase().ifEmpty { "all" },
            query = root.strField("query", ""),
            counts = counts,
            total = root.intField("total", items.size).coerceAtLeast(0),
            offset = root.intField("offset", 0).coerceAtLeast(0),
            limit = root.intField("limit", 30).coerceAtLeast(1),
            hasMore = root.boolField("has_more", false),
            items = items
        )
    }

    @Suppress("UNCHECKED_CAST")
    private fun Map<String, Any?>.objField(key: String): Map<String, Any?>? = this[key] as? Map<String, Any?>

    @Suppress("UNCHECKED_CAST")
    private fun Map<String, Any?>.listField(key: String): List<Any?> = (this[key] as? List<Any?>).orEmpty()

    private fun Map<String, Any?>.strField(key: String, default: String): String = when (val v = this[key]) {
        null -> default
        is String -> v
        else -> v.toString()
    }

    private fun Map<String, Any?>.intField(key: String, default: Int): Int = when (val v = this[key]) {
        is Number -> v.toInt()
        is String -> v.trim().toIntOrNull() ?: default
        else -> default
    }

    private fun Map<String, Any?>.longField(key: String, default: Long): Long = when (val v = this[key]) {
        is Number -> v.toLong()
        is String -> v.trim().toLongOrNull() ?: default
        else -> default
    }

    private fun Map<String, Any?>.boolField(key: String, default: Boolean): Boolean = when (val v = this[key]) {
        is Boolean -> v
        is String -> when (v.trim().lowercase()) {
            "true" -> true
            "false" -> false
            else -> default
        }
        else -> default
    }

    private class PureJsonReader(private val src: String) {
        private var pos = 0

        fun parseRootObject(): Map<String, Any?> {
            skipWs()
            if (pos >= src.length || src[pos] != '{') {
                throw IllegalArgumentException("Expected JSON object")
            }
            val obj = parseObject()
            skipWs()
            if (pos != src.length) {
                throw IllegalArgumentException("Unexpected trailing JSON content at $pos")
            }
            return obj
        }

        private fun skipWs() {
            while (pos < src.length && src[pos].isWhitespace()) pos++
        }

        private fun parseValue(): Any? {
            skipWs()
            if (pos >= src.length) throw IllegalArgumentException("Unexpected EOF in JSON")
            return when (src[pos]) {
                '{' -> parseObject()
                '[' -> parseArray()
                '"' -> parseString()
                't' -> expectLiteral("true", true)
                'f' -> expectLiteral("false", false)
                'n' -> expectLiteral("null", null)
                '-', in '0'..'9' -> parseNumber()
                else -> throw IllegalArgumentException("Unexpected char '${src[pos]}' at $pos")
            }
        }

        private fun expectLiteral(lit: String, value: Any?): Any? {
            if (!src.startsWith(lit, pos)) {
                throw IllegalArgumentException("Expected '$lit' at $pos")
            }
            pos += lit.length
            return value
        }

        private fun parseObject(): Map<String, Any?> {
            pos++ // '{'
            val map = LinkedHashMap<String, Any?>()
            skipWs()
            if (pos < src.length && src[pos] == '}') {
                pos++
                return map
            }
            while (true) {
                skipWs()
                if (pos >= src.length || src[pos] != '"') {
                    throw IllegalArgumentException("Expected string key at $pos")
                }
                val key = parseString()
                skipWs()
                if (pos >= src.length || src[pos] != ':') {
                    throw IllegalArgumentException("Expected ':' at $pos")
                }
                pos++
                map[key] = parseValue()
                skipWs()
                if (pos >= src.length) throw IllegalArgumentException("Unterminated JSON object")
                when (src[pos]) {
                    ',' -> pos++
                    '}' -> {
                        pos++
                        return map
                    }
                    else -> throw IllegalArgumentException("Expected ',' or '}' at $pos")
                }
            }
        }

        private fun parseArray(): List<Any?> {
            pos++ // '['
            val list = ArrayList<Any?>()
            skipWs()
            if (pos < src.length && src[pos] == ']') {
                pos++
                return list
            }
            while (true) {
                list.add(parseValue())
                skipWs()
                if (pos >= src.length) throw IllegalArgumentException("Unterminated JSON array")
                when (src[pos]) {
                    ',' -> pos++
                    ']' -> {
                        pos++
                        return list
                    }
                    else -> throw IllegalArgumentException("Expected ',' or ']' at $pos")
                }
            }
        }

        private fun parseString(): String {
            pos++ // '"'
            val sb = StringBuilder()
            while (pos < src.length) {
                val c = src[pos++]
                when (c) {
                    '"' -> return sb.toString()
                    '\\' -> {
                        if (pos >= src.length) throw IllegalArgumentException("Unterminated escape")
                        when (val e = src[pos++]) {
                            '"' -> sb.append('"')
                            '\\' -> sb.append('\\')
                            '/' -> sb.append('/')
                            'b' -> sb.append('\b')
                            'f' -> sb.append('\u000C')
                            'n' -> sb.append('\n')
                            'r' -> sb.append('\r')
                            't' -> sb.append('\t')
                            'u' -> {
                                if (pos + 4 > src.length) throw IllegalArgumentException("Invalid \\u escape")
                                val hex = src.substring(pos, pos + 4)
                                sb.append(hex.toInt(16).toChar())
                                pos += 4
                            }
                            else -> sb.append(e)
                        }
                    }
                    else -> sb.append(c)
                }
            }
            throw IllegalArgumentException("Unterminated JSON string")
        }

        private fun parseNumber(): Number {
            val start = pos
            if (src[pos] == '-') pos++
            while (pos < src.length && src[pos] in '0'..'9') pos++
            var isFloat = false
            if (pos < src.length && src[pos] == '.') {
                isFloat = true
                pos++
                while (pos < src.length && src[pos] in '0'..'9') pos++
            }
            if (pos < src.length && (src[pos] == 'e' || src[pos] == 'E')) {
                isFloat = true
                pos++
                if (pos < src.length && (src[pos] == '+' || src[pos] == '-')) pos++
                while (pos < src.length && src[pos] in '0'..'9') pos++
            }
            val token = src.substring(start, pos)
            return if (isFloat) {
                token.toDouble()
            } else {
                token.toLongOrNull() ?: token.toDouble()
            }
        }
    }

    fun normalizePlanStepStatus(raw: String?): String {
        return when (raw?.trim()?.lowercase()?.replace('-', '_')?.replace(' ', '_').orEmpty()) {
            "done", "completed", "complete", "finished", "success" -> "done"
            "in_progress", "running", "active", "working" -> "in_progress"
            "failed", "fail", "error" -> "failed"
            "skipped", "skip", "cancelled", "canceled" -> "skipped"
            else -> "pending"
        }
    }

    fun parsePlanSteps(arr: JSONArray?): List<AgyPlanStep> {
        if (arr == null || arr.length() == 0) return emptyList()
        val out = ArrayList<AgyPlanStep>(minOf(arr.length(), 64))
        for (i in 0 until arr.length()) {
            if (out.size >= 64) break
            val o = arr.optJSONObject(i) ?: continue
            val title = o.optString("title", "").trim()
            if (title.isEmpty()) continue
            val status = normalizePlanStepStatus(o.optString("status", ""))
            out.add(AgyPlanStep(title = title, status = status))
        }
        return out
    }

    fun parseQueueStatusItem(o: JSONObject?): QueueStatusItem? {
        if (o == null) return null
        val summary = o.optString("summary", "").trim()
        if (summary.isEmpty()) return null
        return QueueStatusItem(
            id = o.optString("id", ""),
            position = o.optInt("position", 0),
            summary = summary,
            submittedAt = o.optLong("submitted_at", 0L),
            submittedIso = o.optString("submitted_at_iso", ""),
            dispatchedAt = o.optLong("dispatched_at", 0L),
            source = o.optString("source", "")
        )
    }

    fun parseQueueStatus(o: JSONObject?): SessionQueueStatus? {
        if (o == null) return null
        val inProg = parseQueueStatusItem(o.optJSONObject("in_progress"))
        val pending = mutableListOf<QueueStatusItem>()
        val arr = o.optJSONArray("pending_items")
        if (arr != null) {
            for (i in 0 until arr.length()) {
                parseQueueStatusItem(arr.optJSONObject(i))?.let { pending.add(it) }
            }
        }
        return SessionQueueStatus(
            runState = o.optString("run_state", "idle"),
            stateReason = o.optString("state_reason", ""),
            pendingCount = o.optInt("pending_count", pending.size),
            inProgress = inProg,
            pendingItems = pending
        )
    }

    fun parsePendingAuthPrompt(o: JSONObject?): PendingAuthPrompt? {
        if (o == null) return null
        val promptId = o.optString("prompt_id", "").trim()
        val kind = o.optString("kind", "").trim()
        if (promptId.isEmpty() || kind.isEmpty()) return null
        val fields = mutableListOf<PendingAuthField>()
        val fArr = o.optJSONArray("fields")
        if (fArr != null) {
            for (i in 0 until fArr.length()) {
                val fo = fArr.optJSONObject(i) ?: continue
                val key = fo.optString("key", "").trim()
                if (key.isEmpty()) continue
                fields.add(
                    PendingAuthField(
                        key = key,
                        label = fo.optString("label", key),
                        kind = fo.optString("kind", "password"),
                        placeholder = fo.optString("placeholder", ""),
                        required = fo.optBoolean("required", true),
                        value = fo.optString("value", "")
                    )
                )
            }
        }
        val options = mutableListOf<PendingAuthOption>()
        val oArr = o.optJSONArray("options")
        if (oArr != null) {
            for (i in 0 until oArr.length()) {
                val oo = oArr.optJSONObject(i) ?: continue
                val key = oo.optString("key", "").trim()
                if (key.isEmpty()) continue
                options.add(
                    PendingAuthOption(
                        key = key,
                        label = oo.optString("label", key),
                        rawLabel = oo.optString("raw_label", ""),
                        style = oo.optString("style", ""),
                        index = oo.optInt("index", i)
                    )
                )
            }
        }
        return PendingAuthPrompt(
            promptId = promptId,
            wtPid = o.optLong("wt_pid", 0L),
            kind = kind,
            title = o.optString("title", "安全认证"),
            sourceHint = o.optString("source_hint", ""),
            processName = o.optString("process_name", ""),
            fields = fields,
            options = options,
            selectedIndex = o.optInt("selected_index", 0),
            authorizeUrl = o.optString("authorize_url", ""),
            deviceCode = o.optString("device_code", ""),
            callbackPort = o.optInt("callback_port", 0),
            callbackPath = o.optString("callback_path", ""),
            echoState = o.optString("echo_state", "unknown"),
            createdAtMs = o.optLong("created_at_ms", 0L),
            expiresAtMs = o.optLong("expires_at_ms", 0L)
        )
    }

    private fun parseContextStats(o: JSONObject): AgyContextStats {
        return AgyContextStats(
            model = o.optString("model", ""),
            inputTokens = o.optInt("input_tokens", 0),
            cacheReadTokens = o.optInt("cache_read_tokens", 0),
            outputTokens = o.optInt("output_tokens", 0),
            contextUsed = o.optInt("context_used", 0),
            contextLimit = o.optInt("context_limit", 1_000_000),
            contextPercent = o.optDouble("context_percent", 0.0),
            cacheHitPercent = o.optDouble("cache_hit_percent", 0.0),
            userTurns = o.optInt("user_turns", 0),
            compactCount = o.optInt("compact_count", 0),
            totalSteps = o.optInt("total_steps", 0),
            toolCallsCount = o.optInt("tool_calls_count", 0),
            subagentCount = o.optInt("subagent_count", 0),
            btwCount = o.optInt("btw_count", 0),
            activeTitle = o.optString("active_title", ""),
            cwd = o.optString("cwd", "")
        )
    }

    fun parseMonitorPayload(raw: String): MonitorPayload {
        val root = JSONObject(raw)
        val ctx = root.optJSONObject("context")?.let { parseContextStats(it) } ?: AgyContextStats()

        val sessions = mutableListOf<AgySessionEntry>()
        val sArr = root.optJSONArray("sessions") ?: JSONArray()
        for (i in 0 until sArr.length()) {
            val o = sArr.getJSONObject(i)
            sessions.add(
                AgySessionEntry(
                    conversationId = o.optString("conversation_id", ""),
                    kind = o.optString("kind", "main"),
                    title = o.optString("title", ""),
                    role = o.optString("role", ""),
                    agentType = o.optString("agent_type", ""),
                    status = o.optString("status", "done"),
                    preview = o.optString("preview", ""),
                    model = o.optString("model", ""),
                    stepCount = o.optInt("step_count", 0),
                    updatedAt = o.optString("updated_at", "")
                )
            )
        }

        val tasks = mutableListOf<AgyBgTask>()
        val tArr = root.optJSONArray("tasks") ?: JSONArray()
        for (i in 0 until tArr.length()) {
            val o = tArr.getJSONObject(i)
            tasks.add(
                AgyBgTask(
                    taskId = o.optString("task_id", ""),
                    kind = o.optString("kind", ""),
                    label = o.optString("label", ""),
                    description = o.optString("description", ""),
                    stage = o.optString("stage", ""),
                    status = o.optString("status", "done"),
                    isDaemon = o.optBoolean("is_daemon", false),
                    isTimer = o.optBoolean("is_timer", false),
                    durationSeconds = o.optInt("duration_seconds", 0),
                    cronExpression = o.optString("cron_expression", ""),
                    timerCondition = o.optString("timer_condition", ""),
                    fireAt = o.optString("fire_at", ""),
                    exitCode = if (o.has("exit_code") && !o.isNull("exit_code")) o.optInt("exit_code") else null,
                    duration = o.optString("duration", ""),
                    logPath = o.optString("log_path", ""),
                    logBytes = o.optLong("log_bytes", 0L),
                    startedAt = o.optString("started_at", ""),
                    updatedAt = o.optString("updated_at", "")
                )
            )
        }

        val builds = mutableListOf<LocalBuildProc>()
        val bArr = root.optJSONArray("local_builds") ?: JSONArray()
        for (i in 0 until bArr.length()) {
            val o = bArr.getJSONObject(i)
            builds.add(
                LocalBuildProc(
                    pid = o.optLong("pid", 0L),
                    name = o.optString("name", ""),
                    kind = o.optString("kind", "")
                )
            )
        }

        val extBuilds = mutableListOf<ExternalBuildStatus>()
        val eArr = root.optJSONArray("external_builds") ?: JSONArray()
        for (i in 0 until eArr.length()) {
            val o = eArr.getJSONObject(i)
            extBuilds.add(
                ExternalBuildStatus(
                    name = o.optString("name", ""),
                    status = o.optString("status", "ok"),
                    output = o.optString("output", "")
                )
            )
        }

        val convId = root.optString("conversation_id", "")
        return MonitorPayload(
            conversationId = convId,
            rootConversationId = root.optString("root_conversation_id", convId),
            boundPid = root.optLong("bound_pid", 0L),
            sessions = sessions,
            context = ctx,
            tasks = tasks,
            localBuilds = builds,
            externalBuilds = extBuilds,
            rbuildStatus = root.optString("rbuild_status", ""),
            serverTime = root.optString("server_time", ""),
            subagentsHistoryTotal = root.optInt("subagents_history_total", 0).coerceAtLeast(0),
            subagentsHistoryShown = root.optInt("subagents_history_shown", 0).coerceAtLeast(0),
            subagentsHistoryHasMore = root.optBoolean("subagents_history_has_more", false),
            subagentsHistoryLimit = root.optInt("subagents_history_limit", 0).coerceAtLeast(0),
            tasksHistoryTotal = root.optInt("tasks_history_total", 0).coerceAtLeast(0),
            tasksHistoryShown = root.optInt("tasks_history_shown", 0).coerceAtLeast(0),
            tasksHistoryHasMore = root.optBoolean("tasks_history_has_more", false),
            tasksHistoryLimit = root.optInt("tasks_history_limit", 0).coerceAtLeast(0)
        )
    }

    private fun parseSlashArgs(arr: JSONArray?, depth: Int = 0): List<AgySlashArgOption> {
        if (arr == null || depth > 3) return emptyList()
        val out = ArrayList<AgySlashArgOption>(arr.length())
        for (i in 0 until arr.length()) {
            val o = arr.optJSONObject(i) ?: continue
            val v = o.optString("value", "").trim()
            if (v.isEmpty()) continue
            out.add(
                AgySlashArgOption(
                    value = v,
                    title = o.optString("title", ""),
                    description = o.optString("description", ""),
                    nextArgs = parseSlashArgs(o.optJSONArray("next_args"), depth + 1)
                )
            )
        }
        return out
    }

    fun parseSlashCommands(raw: String): List<AgySlashCommand> {
        val root = JSONObject(raw)
        val arr = root.optJSONArray("commands") ?: return emptyList()
        val out = ArrayList<AgySlashCommand>(arr.length())
        for (i in 0 until arr.length()) {
            val o = arr.optJSONObject(i) ?: continue
            val cmd = o.optString("command", "").trim()
            val name = o.optString("name", "").trim().ifBlank { cmd.removePrefix("/") }
            if (cmd.isEmpty() || name.isEmpty()) continue
            out.add(
                AgySlashCommand(
                    command = cmd,
                    name = name,
                    title = o.optString("title", ""),
                    description = o.optString("description", ""),
                    category = o.optString("category", "builtin"),
                    source = o.optString("source", ""),
                    needsArgs = o.optBoolean("needs_args", false),
                    confirm = o.optBoolean("confirm", false),
                    interactiveTui = o.optBoolean("interactive_tui", false),
                    args = parseSlashArgs(o.optJSONArray("args"))
                )
            )
        }
        return out
    }

    fun parseSoundPacks(raw: String): AgySoundPacksPayload {
        val root = JSONObject(raw)
        val packsArr = root.optJSONArray("packs") ?: JSONArray()
        val packs = ArrayList<AgySoundPack>(packsArr.length())
        for (i in 0 until packsArr.length()) {
            val po = packsArr.optJSONObject(i) ?: continue
            val name = po.optString("name", "").trim()
            if (name.isEmpty()) continue
            val display = po.optString("display_name", "").trim().ifBlank { name }
            val lang = po.optString("language", "").trim()
            val catsObj = po.optJSONObject("categories")
            val cats = LinkedHashMap<String, List<AgySoundClip>>()
            if (catsObj != null) {
                val keys = catsObj.keys()
                while (keys.hasNext()) {
                    val catKey = keys.next()
                    val arr = catsObj.optJSONArray(catKey) ?: continue
                    val clips = ArrayList<AgySoundClip>(arr.length())
                    for (j in 0 until arr.length()) {
                        val co = arr.optJSONObject(j) ?: continue
                        val f = co.optString("file", "").trim()
                        if (f.isNotEmpty()) {
                            clips.add(AgySoundClip(file = f, label = co.optString("label", "")))
                        }
                    }
                    if (clips.isNotEmpty()) {
                        cats[catKey] = clips
                    }
                }
            }
            if (cats.isNotEmpty()) {
                packs.add(
                    AgySoundPack(
                        name = name,
                        displayName = display,
                        language = lang,
                        categories = cats
                    )
                )
            }
        }
        return AgySoundPacksPayload(
            available = root.optBoolean("available", packs.isNotEmpty()) && packs.isNotEmpty(),
            defaultPack = root.optString("default_pack", "").trim(),
            packs = packs
        )
    }

    fun parseAStudioStatus(raw: String): AStudioStatusSummary {
        val root = JSONObject(raw)
        val devArr = root.optJSONArray("devices") ?: JSONArray()
        val devs = ArrayList<AStudioDesktopDevice>(devArr.length())
        for (i in 0 until devArr.length()) {
            val d = devArr.optJSONObject(i) ?: continue
            val id = d.optString("device_id", "").trim()
            if (id.isEmpty()) continue
            devs.add(
                AStudioDesktopDevice(
                    deviceId = id,
                    name = d.optString("name", ""),
                    online = d.optBoolean("online", false),
                    remoteEnabled = d.optBoolean("remote_enabled", false)
                )
            )
        }
        return AStudioStatusSummary(
            configured = root.optBoolean("configured", false),
            signedIn = root.optBoolean("signed_in", false),
            uid = root.optString("uid", ""),
            displayName = root.optString("display_name", ""),
            targetDeviceId = root.optString("target_device_id", ""),
            targetDeviceName = root.optString("target_device_name", ""),
            connected = root.optBoolean("connected", false),
            desktopOnline = root.optBoolean("desktop_online", false),
            sessionCount = root.optInt("session_count", 0),
            lastError = root.optString("last_error", ""),
            devices = devs,
            localInstalled = root.optBoolean("local_installed", false),
            localRunning = root.optBoolean("local_running", false),
            localVersion = root.optString("local_version", ""),
            localVersionSupported = root.optBoolean("local_version_supported", false),
            available = root.optBoolean("available", false),
            canLaunch = root.optBoolean("can_launch", false)
        )
    }

    fun parseAStudioWechatQR(raw: String): AStudioWechatQRResult {
        val root = JSONObject(raw)
        return AStudioWechatQRResult(
            fd = root.optString("fd", "").trim(),
            imageUrl = root.optString("image_url", "").trim(),
            imageDataUrl = root.optString("image_data_url", "").trim(),
            expiresInMs = root.optLong("expires_in_ms", 60_000L).coerceAtLeast(10_000L)
        )
    }

    fun parseAStudioWechatPoll(raw: String): AStudioWechatPollResult {
        val root = JSONObject(raw)
        val arr = root.optJSONArray("accounts") ?: JSONArray()
        val accounts = ArrayList<AStudioWechatAccountChoice>(arr.length())
        for (i in 0 until arr.length()) {
            val a = arr.optJSONObject(i) ?: continue
            val aid = a.optString("account_id", "").trim()
            if (aid.isEmpty()) continue
            accounts.add(
                AStudioWechatAccountChoice(
                    accountId = aid,
                    username = a.optString("username", "").trim()
                )
            )
        }
        return AStudioWechatPollResult(
            status = root.optString("status", "").trim(),
            accounts = accounts
        )
    }

    fun parseAStudioModels(raw: String): AStudioModelsPayload {
        val root = JSONObject(raw)
        val mArr = root.optJSONArray("models") ?: JSONArray()
        val models = ArrayList<AStudioModelOption>(mArr.length())
        for (i in 0 until mArr.length()) {
            val m = mArr.optJSONObject(i) ?: continue
            val id = m.optString("model_id", "").trim()
            if (id.isEmpty()) continue
            val efArr = m.optJSONArray("reasoning_efforts") ?: JSONArray()
            val efforts = ArrayList<String>(efArr.length())
            for (j in 0 until efArr.length()) {
                val ef = efArr.optString(j, "").trim()
                if (ef.isNotEmpty()) efforts.add(ef)
            }
            models.add(
                AStudioModelOption(
                    modelId = id,
                    name = m.optString("name", "").trim(),
                    group = m.optString("group", "").trim(),
                    disabled = m.optBoolean("disabled", false),
                    reasoningEfforts = efforts
                )
            )
        }
        val pArr = root.optJSONArray("projects") ?: JSONArray()
        val projects = ArrayList<AStudioProjectOption>(pArr.length())
        for (i in 0 until pArr.length()) {
            val p = pArr.optJSONObject(i) ?: continue
            val id = p.optString("id", "").trim()
            if (id.isEmpty()) continue
            projects.add(
                AStudioProjectOption(
                    id = id,
                    title = p.optString("title", "").trim(),
                    workspaceRoot = p.optString("workspace_root", "").trim()
                )
            )
        }
        val pmArr = root.optJSONArray("permission_modes") ?: JSONArray()
        val perms = ArrayList<AStudioPermissionMode>(pmArr.length())
        for (i in 0 until pmArr.length()) {
            val pm = pmArr.optJSONObject(i) ?: continue
            val v = pm.optString("value", "").trim()
            if (v.isEmpty()) continue
            perms.add(
                AStudioPermissionMode(
                    value = v,
                    label = pm.optString("label", "").trim().ifBlank { v }
                )
            )
        }
        val sObj = root.optJSONObject("settings")
        val settings = if (sObj != null) {
            AStudioSessionSettings(
                modelId = sObj.optString("model_id", "").trim(),
                reasoningEffort = sObj.optString("reasoning_effort", "").trim(),
                permissionMode = sObj.optString("permission_mode", "").trim()
            )
        } else {
            AStudioSessionSettings()
        }
        return AStudioModelsPayload(
            models = models,
            projects = projects,
            permissionModes = perms,
            settings = settings
        )
    }

    fun parseAStudioCreateResult(raw: String): AStudioCreateResult {
        val root = JSONObject(raw)
        return AStudioCreateResult(
            conversationId = root.optString("conversation_id", "").trim(),
            wtPid = root.optLong("wt_pid", 0L),
            modelId = root.optString("model_id", "").trim()
        )
    }

    private fun parseStringList(arr: JSONArray?): List<String> {
        if (arr == null || arr.length() == 0) return emptyList()
        val out = ArrayList<String>(arr.length())
        for (i in 0 until arr.length()) {
            val s = arr.optString(i, "").trim()
            if (s.isNotEmpty()) out.add(s)
        }
        return out
    }

    private fun parseStringIntMap(obj: JSONObject?): Map<String, Int> {
        if (obj == null) return emptyMap()
        val out = LinkedHashMap<String, Int>()
        val keys = obj.keys()
        while (keys.hasNext()) {
            val k = keys.next().trim()
            if (k.isNotEmpty()) {
                val v = obj.optInt(k, 0)
                if (v > 0) out[k] = v
            }
        }
        return out
    }

    fun parseFedExposureSummary(o: JSONObject?): FedExposureSummary? {
        if (o == null) return null
        val active = if (o.has("active")) o.optBoolean("active", true) else true
        if (!active) return null
        val grantId = o.optString("grant_id", "").trim()
        val tier = o.optString("tier", "").trim()
        val sessionKey = o.optString("session_key", "").trim()
        if (tier.isEmpty() && sessionKey.isEmpty() && grantId.isEmpty()) return null
        val soft = o.optBoolean("unsafe_soft_cli", false) || o.optBoolean("soft_cli", false)
        return FedExposureSummary(
            grantId = grantId,
            active = active,
            sessionKey = sessionKey,
            tier = tier.ifEmpty { "read_only" },
            expiresAtMs = o.optLong("expires_at_ms", 0L),
            sessionLifetime = o.optBoolean("session_lifetime", false),
            unsafeSoftCli = soft,
            allowedRoots = parseStringList(o.optJSONArray("allowed_roots")),
            allowedPrincipals = parseStringList(o.optJSONArray("allowed_principals"))
        )
    }

    fun parseFedActiveTurnSummary(o: JSONObject?): FedActiveTurnSummary? {
        if (o == null) return null
        val reqId = o.optString("req_id", "").trim()
        val fromHost = o.optString("from_host_handle", "").trim()
        if (reqId.isEmpty() && fromHost.isEmpty()) return null
        return FedActiveTurnSummary(
            reqId = reqId,
            fromHostHandle = fromHost,
            fromSession = o.optString("from_session", "").trim(),
            tier = o.optString("tier", "read_only").trim().ifEmpty { "read_only" },
            startedAtMs = o.optLong("started_at_ms", 0L),
            doneSent = o.optBoolean("done_sent", false)
        )
    }

    fun parseFedHostsPayload(raw: String): FedHostsPayload {
        val root = JSONObject(raw)
        val arr = root.optJSONArray("hosts") ?: JSONArray()
        val hosts = ArrayList<FedHostStatusView>(arr.length())
        for (i in 0 until arr.length()) {
            val h = arr.optJSONObject(i) ?: continue
            val handle = h.optString("handle", "").trim()
            val fp = h.optString("host_fp", "").trim().lowercase(java.util.Locale.ROOT)
            val fpShort = h.optString("host_fp_short", "").trim().ifEmpty { fp.take(8) }
            val rawPrincipal = h.optString("principal_id", "").trim().lowercase(java.util.Locale.ROOT)
            val principalId = when {
                rawPrincipal.startsWith("host:") && rawPrincipal.length == 69 -> rawPrincipal
                fp.length == 64 -> "host:$fp"
                else -> ""
            }
            if (handle.isEmpty() && fpShort.isEmpty()) continue
            hosts.add(
                FedHostStatusView(
                    hostFp = fp,
                    hostFpShort = fpShort,
                    principalId = principalId,
                    handle = handle,
                    nodeId = h.optString("node_id", "").trim(),
                    hostLabel = h.optString("host_label", "").trim(),
                    os = h.optString("os", "").trim(),
                    reachable = h.optString("reachable", "offline").trim().ifEmpty { "offline" },
                    transport = h.optString("transport", "idle").trim().ifEmpty { "idle" },
                    rttMs = h.optLong("rtt_ms", 0L),
                    circuitCooldownSec = h.optInt("circuit_cooldown_sec", 0),
                    exposedSessionsCount = h.optInt("exposed_sessions_count", 0),
                    lastSeenMs = h.optLong("last_seen_ms", 0L),
                    pairedAtMs = h.optLong("paired_at_ms", 0L)
                )
            )
        }
        return FedHostsPayload(
            lockdown = root.optBoolean("lockdown", false),
            lockdownAtMs = root.optLong("lockdown_at_ms", 0L),
            lockdownReason = root.optString("lockdown_reason", "").trim(),
            selfHostLabel = root.optString("self_host_label", "").trim()
                .ifEmpty { root.optString("local_handle", "").trim() },
            selfNodeId = root.optString("self_node_id", "").trim()
                .ifEmpty { root.optString("local_node_id", "").trim() },
            hosts = hosts
        )
    }

    fun parseFedExposedSessions(raw: String): List<FedExposedSessionSummary> {
        val root = JSONObject(raw)
        val arr = root.optJSONArray("sessions") ?: JSONArray()
        val out = ArrayList<FedExposedSessionSummary>(arr.length())
        for (i in 0 until arr.length()) {
            val s = arr.optJSONObject(i) ?: continue
            val key = s.optString("session_key", "").trim()
            val alias = s.optString("alias", "").trim()
            val shortCode = s.optString("short_code", "").trim()
                .ifEmpty { s.optString("short_id", "").trim() }
            if (key.isEmpty() && alias.isEmpty() && shortCode.isEmpty()) continue
            val busy = s.optBoolean("busy", false)
            val runState = s.optString("run_state", "").trim()
                .ifEmpty { if (busy) "running" else "idle" }
            out.add(
                FedExposedSessionSummary(
                    sessionKey = key,
                    alias = alias,
                    shortCode = shortCode,
                    title = s.optString("title", "").trim(),
                    workspaceName = s.optString("workspace_name", "").trim(),
                    roleBadge = s.optString("role_badge", "").trim(),
                    provider = s.optString("provider", "").trim(),
                    tier = s.optString("tier", "read_only").trim().ifEmpty { "read_only" },
                    unsafeSoftCli = s.optBoolean("unsafe_soft_cli", false),
                    busy = busy,
                    runState = runState,
                    expiresAtMs = s.optLong("expires_at_ms", 0L)
                )
            )
        }
        return out
    }

    fun parseFedSendResult(raw: String): FedSendResult {
        val root = JSONObject(raw)
        val redactions = parseStringIntMap(
            root.optJSONObject("redaction_summary") ?: root.optJSONObject("redacted_categories")
        )
        val totalRedacted = redactions.values.sum()
        return FedSendResult(
            ok = root.optBoolean("ok", true),
            reqId = root.optString("req_id", "").trim(),
            state = root.optString("state", "OPEN").trim().ifEmpty { "OPEN" },
            eventSeq = root.optLong("event_seq", 0L),
            queued = root.optBoolean("queued", false),
            transport = root.optString("transport", "").trim(),
            privacyDecision = root.optString("privacy_decision", "").trim(),
            redactedCount = totalRedacted,
            redactionSummary = redactions,
            ruleIds = parseStringList(root.optJSONArray("rule_ids"))
        )
    }

    fun parseFedReqRecord(raw: String): FedReqRecord {
        val root = JSONObject(raw)
        val recObj = root.optJSONObject("req") ?: root.optJSONObject("record") ?: root
        val resRedactions = parseStringIntMap(
            recObj.optJSONObject("result_redactions") ?: recObj.optJSONObject("redacted_categories")
        )
        return FedReqRecord(
            reqId = recObj.optString("req_id", "").trim(),
            traceId = recObj.optString("trace_id", "").trim(),
            state = recObj.optString("state", "OPEN").trim().ifEmpty { "OPEN" },
            eventSeq = recObj.optLong("event_seq", 0L),
            principalId = recObj.optString("principal_id", "").trim(),
            peerHandle = recObj.optString("peer_handle", "").trim(),
            targetSession = recObj.optString("target_session", "").trim(),
            tier = recObj.optString("tier", "").trim(),
            hopCount = recObj.optInt("hop_count", 0),
            maxHops = recObj.optInt("max_hops", 3),
            createdAtMs = recObj.optLong("created_at_ms", 0L),
            updatedAtMs = recObj.optLong("updated_at_ms", 0L),
            expiresAtMs = recObj.optLong("expires_at_ms", 0L),
            resultBody = recObj.optString("result_body", ""),
            resultRedactions = resRedactions,
            resultExpiresMs = recObj.optLong("result_expires_ms", 0L),
            errorCode = recObj.optString("error_code", "").trim(),
            ruleId = recObj.optString("rule_id", "").trim()
        )
    }

    fun parseFedAuditPayload(raw: String): FedAuditPayload {
        val root = JSONObject(raw)
        val arr = root.optJSONArray("entries") ?: JSONArray()
        val entries = ArrayList<FedAuditEntry>(arr.length())
        for (i in 0 until arr.length()) {
            val e = arr.optJSONObject(i) ?: continue
            val redactions = parseStringIntMap(e.optJSONObject("redactions"))
            entries.add(
                FedAuditEntry(
                    tsMs = e.optLong("ts", e.optLong("ts_ms", 0L)),
                    direction = e.optString("direction", "").trim(),
                    reqId = e.optString("req_id", "").trim(),
                    msgId = e.optString("msg_id", "").trim(),
                    traceId = e.optString("trace_id", "").trim(),
                    hop = e.optInt("hop", 0),
                    maxHops = e.optInt("max_hops", 3),
                    peerKind = e.optString("peer_kind", "").trim(),
                    peerHostFpShort = e.optString("peer_host_fp_short", "").trim(),
                    peerHandle = e.optString("peer_handle", "").trim(),
                    decision = e.optString("decision", "").trim(),
                    ruleIds = parseStringList(e.optJSONArray("rule_ids")),
                    redactions = redactions,
                    payloadSha256Prefix = e.optString("payload_sha256_prefix", "").trim(),
                    sanitizedPreview = e.optString("sanitized_preview", ""),
                    transport = e.optString("transport", "").trim(),
                    latencyMs = e.optLong("latency_ms", 0L),
                    errorCode = e.optString("error_code", "").trim()
                )
            )
        }
        return FedAuditPayload(entries = entries)
    }
}

data class FedExposureSummary(
    val grantId: String = "",
    val active: Boolean = true,
    val sessionKey: String = "",
    val tier: String = "read_only",
    val expiresAtMs: Long = 0L,
    val sessionLifetime: Boolean = false,
    val unsafeSoftCli: Boolean = false,
    val allowedRoots: List<String> = emptyList(),
    val allowedPrincipals: List<String> = emptyList()
)

data class FedActiveTurnSummary(
    val reqId: String = "",
    val fromHostHandle: String = "",
    val fromSession: String = "",
    val tier: String = "read_only",
    val startedAtMs: Long = 0L,
    val doneSent: Boolean = false
)

data class FedHostStatusView(
    val hostFp: String = "",
    val hostFpShort: String = "",
    val principalId: String = "",
    val handle: String = "",
    val nodeId: String = "",
    val hostLabel: String = "",
    val os: String = "",
    val reachable: String = "offline", // online | offline | circuit_open
    val transport: String = "idle", // p2p_lan | p2p_wan | relay | idle
    val rttMs: Long = 0L,
    val circuitCooldownSec: Int = 0,
    val exposedSessionsCount: Int = 0,
    val lastSeenMs: Long = 0L,
    val pairedAtMs: Long = 0L
)

data class FedHostsPayload(
    val lockdown: Boolean = false,
    val lockdownAtMs: Long = 0L,
    val lockdownReason: String = "",
    val selfHostLabel: String = "",
    val selfNodeId: String = "",
    val hosts: List<FedHostStatusView> = emptyList()
)

data class FedExposedSessionSummary(
    val sessionKey: String = "",
    val alias: String = "",
    val shortCode: String = "",
    val title: String = "",
    val workspaceName: String = "",
    val roleBadge: String = "",
    val provider: String = "",
    val tier: String = "read_only",
    val unsafeSoftCli: Boolean = false,
    val busy: Boolean = false,
    val runState: String = "idle",
    val expiresAtMs: Long = 0L
)

data class FedSendResult(
    val ok: Boolean = true,
    val reqId: String = "",
    val state: String = "OPEN",
    val eventSeq: Long = 0L,
    val queued: Boolean = false,
    val transport: String = "",
    val privacyDecision: String = "",
    val redactedCount: Int = 0,
    val redactionSummary: Map<String, Int> = emptyMap(),
    val ruleIds: List<String> = emptyList()
)

data class FedReqRecord(
    val reqId: String = "",
    val traceId: String = "",
    val state: String = "OPEN",
    val eventSeq: Long = 0L,
    val principalId: String = "",
    val peerHandle: String = "",
    val targetSession: String = "",
    val tier: String = "",
    val hopCount: Int = 0,
    val maxHops: Int = 3,
    val createdAtMs: Long = 0L,
    val updatedAtMs: Long = 0L,
    val expiresAtMs: Long = 0L,
    val resultBody: String = "",
    val resultRedactions: Map<String, Int> = emptyMap(),
    val resultExpiresMs: Long = 0L,
    val errorCode: String = "",
    val ruleId: String = ""
)

data class FedAuditEntry(
    val tsMs: Long = 0L,
    val direction: String = "",
    val reqId: String = "",
    val msgId: String = "",
    val traceId: String = "",
    val hop: Int = 0,
    val maxHops: Int = 3,
    val peerKind: String = "",
    val peerHostFpShort: String = "",
    val peerHandle: String = "",
    val decision: String = "", // ALLOW | MASK | BLOCK | REJECT
    val ruleIds: List<String> = emptyList(),
    val redactions: Map<String, Int> = emptyMap(),
    val payloadSha256Prefix: String = "",
    val sanitizedPreview: String = "",
    val transport: String = "",
    val latencyMs: Long = 0L,
    val errorCode: String = ""
)

data class FedAuditPayload(
    val entries: List<FedAuditEntry> = emptyList()
)
