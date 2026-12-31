package io.qzz.ifly.agychat

import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.drawable.Drawable
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable
import android.widget.TextView
import androidx.annotation.ColorRes
import androidx.annotation.DrawableRes
import androidx.core.content.ContextCompat
import androidx.core.graphics.drawable.DrawableCompat
import io.qzz.ifly.agychat.data.FedActiveTurnSummary
import io.qzz.ifly.agychat.data.FedExposedSessionSummary
import io.qzz.ifly.agychat.data.FedExposureSummary
import io.qzz.ifly.agychat.data.FedHostStatusView
import io.qzz.ifly.agychat.data.FedHostsPayload
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap

/**
 * Pure domain logic + lightweight caches + accessible visual helpers for
 * Cross-Host Agent Federation (M3 Android).
 *
 * Strictly aligned with server/fed_store.go, server/fed_proto.go, server/fed_privacy.go,
 * and server/fed_server.go. Pure functions have zero Android framework dependencies so
 * JVM unit tests can verify them directly without Robolectric.
 */
object FedUiHelper {

    private const val MAX_HANDLE_CODEPOINTS = 16
    private val RESERVED_HANDLES = setOf("local", "self", "all", "host", "guest")
    private val SOFT_CLI_PROVIDERS = setOf("codex", "pi", "astudio")
    private val CANONICAL_PRINCIPAL_RE = Regex("^host:[0-9a-f]{64}$")
    private val LOWER_HEX_64_RE = Regex("^[0-9a-f]{64}$")
    private val FP_SUFFIX_RE = Regex("\\s*\\(fp=[^)]*\\)\\s*$")
    private val PAYLOAD_OPEN_TAG_RE = Regex("(?i)^<iflyterm_fed_payload\\b[^>]*>\\r?\\n?")
    private val PAYLOAD_CLOSE_AND_FOOTER_RE = Regex("(?is)\\r?\\n?</iflyterm_fed_payload>[\\s\\S]*$")
    private val SECURITY_FOOTER_RE = Regex("(?m)^\\[安全边界提示][\\s\\S]*$")
    private const val REMOTE_SESSION_CACHE_TTL_MS = 10_000L

    data class HandleValidationResult(
        val valid: Boolean,
        val normalized: String,
        val error: String = ""
    )

    data class DirectCrossHostCommand(
        val hostHandle: String,
        val targetSession: String,
        val body: String
    )

    data class InboundFedParsed(
        val fromHost: String,
        val fromSession: String,
        val tier: String,
        val reqId: String,
        val body: String,
        val hop: String = "",
        val trust: String = ""
    )

    enum class HostStatusTone {
        GREEN,
        L1,
        BLUE,
        AMBER,
        RED,
        MUTED
    }

    data class HostStatusDesc(
        val label: String,
        val detail: String,
        val tone: HostStatusTone,
        val transportBadge: String = ""
    )

    data class RecoveryInfo(
        val title: String,
        val summary: String,
        val guidance: String,
        val tone: HostStatusTone,
        val canQueueRetry: Boolean = false,
        val copyCommand: String = "",
        val ruleId: String = "",
        val errorCode: String = ""
    )

    private val PRIV_RULE_META: Map<String, Pair<String, String>> = mapOf(
        "PRIV_PEM_PRIVATE_KEY" to ("私钥或证书内容" to "检测到 PEM 私钥/证书片段，严禁跨机传出。请移除密钥文本后重试。"),
        "PRIV_IFLYTERM_SECRET" to ("iFlyTerm 凭据或本机令牌" to "检测到 iFlyTerm 通行证、邀请码、签名头或本机守护令牌，已强阻断。"),
        "PRIV_ENCODED_SECRET" to ("编码混淆的敏感凭据" to "在 Base64/Hex/URL 解码内容中检测到敏感凭据或超额编码载荷，请改发纯文本摘要。"),
        "PRIV_API_KEY" to ("多处 API 密钥" to "检测到多处 API Key，已按 strict 策略阻断发送；请删除明文秘钥后重试。"),
        "PRIV_AUTH_TOKEN" to ("认证 Token 或含密连接串" to "检测到 Bearer/Basic Token 或带明文密码的 URL，请移除凭据后再发送。"),
        "PRIV_SECRET_ASSIGN" to ("敏感密钥赋值表达式" to "检测到疑似 password/secret/token 赋值内容，请脱敏后重试。"),
        "PRIV_RUNTIME_ENV" to ("本机运行时环境变量" to "检测到与本机进程环境变量匹配的敏感值，禁止跨主机传出。"),
        "PRIV_HIGH_ENTROPY" to ("高熵疑似随机密钥" to "检测到高熵随机凭据字符串，请确认并替换为占位符后重试。"),
        "PRIV_SENSITIVE_PATH" to ("敏感凭据路径" to "检测到 .ssh / .env / wt-mirror 等受保护路径，请勿引用敏感目录。"),
        "PRIV_HOST_PATH" to ("本机绝对路径" to "包含受限本机路径已被处理，请仅使用工作区相对路径。"),
        "PRIV_PRIVATE_NET" to ("内网地址或主机标识" to "包含受限内网地址或主机标识，请去除具体内网地址后重试。"),
        "PAYLOAD_TOO_LARGE" to ("消息超过 64 KiB 安全上限" to "单条跨机消息不可超过 64 KiB，请精简内容或分步提问。"),
        "PRIV_INTERNAL_ERROR" to ("隐私网关 Fail-Closed 熔断" to "脱敏网关触发 Fail-Closed 安全保护，已阻断发送；请简化内容后重试。")
    )

    private val CATEGORY_LABELS: Map<String, String> = mapOf(
        "PRIV_HOST_PATH" to "本机路径",
        "PRIV_PRIVATE_NET" to "内网地址",
        "PRIV_API_KEY" to "API 密钥",
        "PRIV_AUTH_TOKEN" to "认证令牌",
        "PRIV_SECRET_ASSIGN" to "密钥赋值",
        "PRIV_HIGH_ENTROPY" to "高熵串",
        "PRIV_SENSITIVE_PATH" to "敏感路径",
        "host_path" to "本机路径",
        "private_ip" to "内网 IP",
        "host_identity" to "主机标识",
        "email" to "邮箱",
        "phone" to "手机号",
        "token" to "凭据",
        "secret" to "密钥",
        "env" to "环境变量"
    )

    // -------------------------------------------------------------------------
    // Lightweight in-memory caches (keyed by active PC hostId)
    // -------------------------------------------------------------------------

    private val hostsCache = ConcurrentHashMap<String, FedHostsPayload>()

    private data class CachedRemoteSessions(
        val items: List<FedExposedSessionSummary>,
        val fetchedAtMs: Long
    )

    private val remoteSessionsCache = ConcurrentHashMap<String, CachedRemoteSessions>()

    fun getCachedHosts(hostId: String): FedHostsPayload? {
        if (hostId.isBlank()) return null
        return hostsCache[hostId]
    }

    fun putCachedHosts(hostId: String, payload: FedHostsPayload) {
        if (hostId.isBlank()) return
        hostsCache[hostId] = payload
    }

    fun clearHostCache(hostId: String) {
        if (hostId.isBlank()) return
        hostsCache.remove(hostId)
        val prefix = "$hostId::"
        remoteSessionsCache.keys.removeAll { it.startsWith(prefix) }
    }

    fun getCachedRemoteSessions(hostId: String, peerHandle: String, nowMs: Long = System.currentTimeMillis()): List<FedExposedSessionSummary>? {
        if (hostId.isBlank() || peerHandle.isBlank()) return null
        val key = "$hostId::${peerHandle.trim().lowercase(Locale.ROOT)}"
        val entry = remoteSessionsCache[key] ?: return null
        if (nowMs - entry.fetchedAtMs > REMOTE_SESSION_CACHE_TTL_MS) return null
        return entry.items
    }

    fun putCachedRemoteSessions(hostId: String, peerHandle: String, items: List<FedExposedSessionSummary>, nowMs: Long = System.currentTimeMillis()) {
        if (hostId.isBlank() || peerHandle.isBlank()) return
        if (remoteSessionsCache.size > 64) {
            remoteSessionsCache.entries.removeIf { nowMs - it.value.fetchedAtMs > REMOTE_SESSION_CACHE_TTL_MS }
        }
        val key = "$hostId::${peerHandle.trim().lowercase(Locale.ROOT)}"
        remoteSessionsCache[key] = CachedRemoteSessions(items = items, fetchedAtMs = nowMs)
    }

    fun invalidateRemoteSessions(hostId: String, peerHandle: String) {
        if (hostId.isBlank() || peerHandle.isBlank()) return
        remoteSessionsCache.remove("$hostId::${peerHandle.trim().lowercase(Locale.ROOT)}")
    }

    // -------------------------------------------------------------------------
    // Pure logic helpers (JVM unit-testable)
    // -------------------------------------------------------------------------

    fun isSoftCliProvider(provider: String): Boolean {
        return provider.trim().lowercase(Locale.ROOT) in SOFT_CLI_PROVIDERS
    }

    fun isReqTerminalState(state: String): Boolean {
        return when (state.trim().uppercase(Locale.ROOT)) {
            "DONE", "REJECTED", "TIMED_OUT", "FAILED", "CLOSED", "CANCELLED" -> true
            else -> false
        }
    }

    fun resolveHostPrincipalId(host: FedHostStatusView): String {
        val pid = host.principalId.trim().lowercase(Locale.ROOT)
        if (CANONICAL_PRINCIPAL_RE.matches(pid)) return pid
        val fp = host.hostFp.trim().lowercase(Locale.ROOT)
        if (LOWER_HEX_64_RE.matches(fp)) return "host:$fp"
        return ""
    }

    /**
     * Strictly mirrors server/fed_store.go `NormalizeAndValidateHostHandle`:
     * 1~16 codepoints, Unicode letters/digits/_/-, no leading '-', at least 1 letter/digit,
     * no all-digits, no 4-char ASCII hex, and not in reserved words (local/self/all/host/guest).
     */
    fun validateFedHostHandle(
        raw: String,
        existingHandles: Collection<String> = emptyList(),
        currentHandle: String = ""
    ): HandleValidationResult {
        val cleaned = raw.trim().trimStart('@')
        if (cleaned.isEmpty()) {
            return HandleValidationResult(false, "", "主机短别名不能为空")
        }
        val cpCount = cleaned.codePointCount(0, cleaned.length)
        if (cpCount > MAX_HANDLE_CODEPOINTS) {
            return HandleValidationResult(false, cleaned, "主机短别名长度不能超过 $MAX_HANDLE_CODEPOINTS 个字符")
        }
        if (cleaned.startsWith("-")) {
            return HandleValidationResult(false, cleaned, "主机短别名不能以连字符(-)开头")
        }
        var allDigits = true
        var allAsciiHex = true
        var hasAlphaNum = false
        var idx = 0
        while (idx < cleaned.length) {
            val cp = cleaned.codePointAt(idx)
            idx += Character.charCount(cp)
            val isLetter = Character.isLetter(cp)
            val isDigit = Character.isDigit(cp)
            val isSep = cp == '_'.code || cp == '-'.code
            if (!isLetter && !isDigit && !isSep) {
                return HandleValidationResult(false, cleaned, "仅支持中英文、数字、下划线(_)和连字符(-)")
            }
            if (isLetter || isDigit) hasAlphaNum = true
            if (!isDigit) allDigits = false
            val isHex = (cp in '0'.code..'9'.code) || (cp in 'a'.code..'f'.code) || (cp in 'A'.code..'F'.code)
            if (!isHex) allAsciiHex = false
        }
        if (!hasAlphaNum) {
            return HandleValidationResult(false, cleaned, "主机短别名至少包含 1 个字母或数字")
        }
        if (allDigits) {
            return HandleValidationResult(false, cleaned, "主机短别名不能为纯数字")
        }
        if (cpCount == 4 && allAsciiHex) {
            return HandleValidationResult(false, cleaned, "主机短别名不能为 4 位纯十六进制字符")
        }
        val norm = cleaned.lowercase(Locale.ROOT)
        if (norm in RESERVED_HANDLES) {
            return HandleValidationResult(false, cleaned, "主机短别名 \"$cleaned\" 为系统保留词")
        }
        val curNorm = currentHandle.trim().trimStart('@').lowercase(Locale.ROOT)
        if (norm != curNorm && existingHandles.any { it.trim().trimStart('@').lowercase(Locale.ROOT) == norm }) {
            return HandleValidationResult(false, cleaned, "与已配对主机 @$cleaned 重名")
        }
        return HandleValidationResult(true, cleaned)
    }

    fun middleTruncatePath(raw: String, maxLen: Int = 38): String {
        val s = raw.trim()
        if (s.length <= maxLen || maxLen < 10) return s
        val keepHead = (maxLen - 1) / 2
        val keepTail = maxLen - 1 - keepHead
        return s.substring(0, keepHead) + "…" + s.substring(s.length - keepTail)
    }

    /**
     * Matches [seg1] strictly against locally paired host handles (case-insensitive).
     * Never matches arbitrary npm scopes like `@types/node` or `@scope/pkg`.
     */
    fun matchPairedCrossHost(seg1: String, pairedHosts: List<FedHostStatusView>): FedHostStatusView? {
        val q = seg1.trim().lowercase(Locale.ROOT)
        if (q.isEmpty() || pairedHosts.isEmpty()) return null
        return pairedHosts.firstOrNull { it.handle.trim().lowercase(Locale.ROOT) == q }
    }

    /**
     * Parses a direct cross-host command at the beginning of the composer:
     * `@<paired_host>/<target_session> <message body>`
     * Returns null when host is not in [pairedHosts] (zero false positive on `@types/node`).
     */
    fun parseDirectCrossHostCommand(rawText: String, pairedHosts: List<FedHostStatusView>): DirectCrossHostCommand? {
        if (pairedHosts.isEmpty()) return null
        val trimmed = rawText.trimStart()
        if (!trimmed.startsWith("@")) return null
        val firstWs = trimmed.indexOfFirst { it.isWhitespace() }
        if (firstWs <= 2) return null
        val token = trimmed.substring(1, firstWs)
        val slash = token.indexOf('/')
        if (slash <= 0 || slash >= token.length - 1) return null
        val segHost = token.substring(0, slash)
        val segSession = token.substring(slash + 1).trim()
        if (segSession.isEmpty()) return null
        val matched = matchPairedCrossHost(segHost, pairedHosts) ?: return null
        val body = trimmed.substring(firstWs).trim()
        if (body.isEmpty()) return null
        return DirectCrossHostCommand(
            hostHandle = matched.handle,
            targetSession = segSession,
            body = body
        )
    }

    /**
     * Parses an inbound cross-host message produced by `WrapUntrustedFedPayload`:
     * `[iFlyTerm Cross-Host Message | trust=owned_host | from=@host/sess (fp=abcd1234) | req_id=... | tier=... | hop=0/3]`
     * `<iflyterm_fed_payload untrusted="true">\n<body>\n</iflyterm_fed_payload>\n[安全边界提示]...`
     */
    fun parseInboundFedMessage(rawText: String): InboundFedParsed? {
        if (!rawText.startsWith("[iFlyTerm Cross-Host")) return null
        val firstNl = rawText.indexOf('\n')
        val headerLine = if (firstNl >= 0) rawText.substring(0, firstNl).trim() else rawText.trim()
        if (!headerLine.endsWith("]")) return null
        val inner = headerLine.removePrefix("[").removeSuffix("]")
        var fromHost = ""
        var fromSession = ""
        var tier = ""
        var reqId = ""
        var hop = ""
        var trust = ""
        val parts = inner.split("|").map { it.trim() }
        for (p in parts.drop(1)) {
            val eq = p.indexOf('=')
            if (eq <= 0) continue
            val k = p.substring(0, eq).trim().lowercase(Locale.ROOT)
            val v = p.substring(eq + 1).trim()
            when (k) {
                "from" -> {
                    val clean = FP_SUFFIX_RE.replace(v, "").trim().removePrefix("@")
                    val sl = clean.indexOf('/')
                    if (sl > 0) {
                        fromHost = clean.substring(0, sl).trim()
                        fromSession = clean.substring(sl + 1).trim()
                    } else {
                        fromHost = clean
                    }
                }
                "host", "from_host" -> fromHost = FP_SUFFIX_RE.replace(v, "").trim().removePrefix("@")
                "session", "from_session" -> fromSession = v
                "tier" -> tier = v
                "req", "req_id" -> reqId = v
                "hop" -> hop = v
                "trust" -> trust = v
            }
        }
        var body = if (firstNl >= 0) rawText.substring(firstNl + 1).trimStart('\r', '\n') else ""
        if (PAYLOAD_OPEN_TAG_RE.containsMatchIn(body)) {
            body = PAYLOAD_OPEN_TAG_RE.replaceFirst(body, "")
            body = PAYLOAD_CLOSE_AND_FOOTER_RE.replaceFirst(body, "")
        } else {
            body = SECURITY_FOOTER_RE.replaceFirst(body, "")
        }
        body = body.trim()
        return InboundFedParsed(
            fromHost = fromHost.ifEmpty { "peer" },
            fromSession = fromSession,
            tier = tier.ifEmpty { "read_only" },
            reqId = reqId,
            body = body,
            hop = hop,
            trust = trust
        )
    }

    /**
     * R1 dual-dimension host status description:
     * `reachable` (`online` | `offline` | `circuit_open`) + `transport` (`p2p_lan` | `p2p_wan` | `relay` | `idle`).
     * Crucially: `online` + `idle` renders as reassuring green "在线 · 待命" (25s idle pool reclaim is normal).
     */
    fun describeFedHostStatus(host: FedHostStatusView): HostStatusDesc {
        val reach = host.reachable.trim().lowercase(Locale.ROOT)
        val trans = host.transport.trim().lowercase(Locale.ROOT)
        val rttSuffix = if (host.rttMs > 0L) " · ${host.rttMs}ms" else ""
        if (reach == "circuit_open" || host.circuitCooldownSec > 0) {
            val detail = if (host.circuitCooldownSec > 0) {
                "触发保护性熔断，约 ${host.circuitCooldownSec}s 后自动恢复"
            } else {
                "触发保护性熔断，稍后自动探测恢复"
            }
            return HostStatusDesc(
                label = if (host.circuitCooldownSec > 0) "熔断 ${host.circuitCooldownSec}s" else "熔断冷却中",
                detail = detail,
                tone = HostStatusTone.AMBER,
                transportBadge = "熔断"
            )
        }
        if (reach == "online") {
            return when (trans) {
                "p2p_lan" -> HostStatusDesc(
                    label = "在线 · 局域网直连",
                    detail = "L1 局域网端到端 QUIC 直连活跃$rttSuffix",
                    tone = HostStatusTone.L1,
                    transportBadge = "L1 LAN"
                )
                "p2p_wan" -> HostStatusDesc(
                    label = "在线 · P2P 直连",
                    detail = "L1 跨网 P2P 端到端直连活跃$rttSuffix",
                    tone = HostStatusTone.L1,
                    transportBadge = "L1 P2P"
                )
                "relay" -> HostStatusDesc(
                    label = "在线 · 中转加密",
                    detail = "L3 端到端加密中转通道活跃$rttSuffix",
                    tone = HostStatusTone.BLUE,
                    transportBadge = "L3 中转"
                )
                else -> HostStatusDesc(
                    label = "在线 · 待命",
                    detail = "对端在线，按需发起跨机消息时自动建立通道",
                    tone = HostStatusTone.GREEN,
                    transportBadge = "待命"
                )
            }
        }
        return HostStatusDesc(
            label = "离线",
            detail = "对端当前未连接到中转或网络不可达",
            tone = HostStatusTone.MUTED,
            transportBadge = "离线"
        )
    }

    fun formatFedExposureRemaining(
        expiresAtMs: Long,
        sessionLifetime: Boolean,
        nowMs: Long = System.currentTimeMillis(),
        compact: Boolean = false
    ): String {
        if (expiresAtMs <= 0L) {
            return if (sessionLifetime) "随会话" else "生效中"
        }
        val diff = expiresAtMs - nowMs
        if (diff <= 0L) return "即将过期"
        val totalSec = (diff + 999L) / 1000L
        val base = if (totalSec < 600L) {
            val mins = totalSec / 60L
            val secs = totalSec % 60L
            String.format(Locale.US, "%02d:%02d", mins, secs)
        } else {
            val totalMin = (diff + 59_999L) / 60_000L
            val hours = totalMin / 60L
            val mins = totalMin % 60L
            when {
                hours >= 1L && mins > 0L -> "${hours}h${mins}m"
                hours >= 1L -> "${hours}h"
                else -> "${totalMin.coerceAtLeast(1L)}m"
            }
        }
        if (compact) return base
        return if (sessionLifetime) "随会话 · 剩 $base" else "剩 $base"
    }

    fun tierShortLabel(tier: String): String = when (tier.trim().lowercase(Locale.ROOT)) {
        "controlled_task" -> "受控"
        else -> "只读"
    }

    fun tierFullLabel(tier: String): String = when (tier.trim().lowercase(Locale.ROOT)) {
        "controlled_task" -> "受控任务执行 (controlled_task)"
        else -> "只读查询 (read_only)"
    }

    fun formatRedactedCategories(categories: Map<String, Int>): String {
        if (categories.isEmpty()) return ""
        return categories.entries.joinToString(" · ") { (k, v) ->
            val label = CATEGORY_LABELS[k] ?: CATEGORY_LABELS[k.uppercase(Locale.ROOT)] ?: CATEGORY_LABELS[k.lowercase(Locale.ROOT)] ?: k
            "$label ×$v"
        }
    }

    fun buildFedRecoveryInfo(
        httpCode: Int,
        errorCode: String,
        ruleId: String = "",
        runState: String = "",
        targetDisplay: String = "",
        rawMessage: String = ""
    ): RecoveryInfo {
        val code = errorCode.trim().lowercase(Locale.ROOT)
        val rule = ruleId.trim().uppercase(Locale.ROOT)
        val target = targetDisplay.ifBlank { "对端会话" }

        if (httpCode == 409 || code == "session_busy") {
            val stateHint = if (runState.isNotBlank()) "（当前状态：$runState）" else ""
            return RecoveryInfo(
                title = "$target 正在处理其他任务",
                summary = "目标会话当前非空闲$stateHint，默认不强行打断正在运行的上下文。",
                guidance = "可点击「加入对端队列」排队投递，或稍后重试；你的输入框草稿已原样保留。",
                tone = HostStatusTone.AMBER,
                canQueueRetry = true,
                errorCode = "session_busy"
            )
        }

        if (rule.isNotEmpty() || code.startsWith("priv_") || code == "privacy_blocked" || code == "payload_too_large") {
            val lookupKey = if (rule.isNotEmpty()) rule else code.uppercase(Locale.ROOT)
            val meta = PRIV_RULE_META[lookupKey]
            val title = if (meta != null) "出站已阻断：${meta.first}" else "出站隐私网关已阻断"
            val guidance = meta?.second ?: "检测到高危敏感内容（规则 ${lookupKey.ifEmpty { "STRICT" }}），已阻止外发。请编辑输入框移除敏感信息后重试。"
            return RecoveryInfo(
                title = title,
                summary = if (lookupKey.isNotEmpty()) "命中规则：$lookupKey（strict 不可降级，已阻止外发）" else "strict 出站脱敏策略已阻止本次外发",
                guidance = guidance,
                tone = HostStatusTone.RED,
                ruleId = lookupKey,
                errorCode = code.ifEmpty { "privacy_blocked" }
            )
        }

        if (code == "hook_not_installed") {
            return RecoveryInfo(
                title = "未检测到强制护栏 Hook",
                summary = "当前 CLI 尚未安装或启用 iFlyTerm PreToolUse/Stop Hook，已按安全策略拒绝开启暴露。",
                guidance = "请在电脑端执行一次 hook 安装后再试：",
                tone = HostStatusTone.AMBER,
                copyCommand = "iflyterm hook install",
                errorCode = code
            )
        }

        if (code == "circuit_open") {
            return RecoveryInfo(
                title = "$target 处于熔断冷却中",
                summary = rawMessage.ifBlank { "对端连续失败已触发保护性熔断，暂拒新请求以防止雪崩。" },
                guidance = "请稍候冷却结束自动恢复，或前往「跨主机协同与互信」查看对端连通状态。",
                tone = HostStatusTone.AMBER,
                errorCode = "circuit_open"
            )
        }

        if (code == "lockdown_active" || httpCode == 503) {
            return RecoveryInfo(
                title = "跨机协作已处于急停状态",
                summary = rawMessage.ifBlank { "已开启全局 Kill Switch，所有入站与出站跨主机消息均已熔断。" },
                guidance = "如需恢复，请在「跨主机协同与互信」面板中手动解除急停。",
                tone = HostStatusTone.RED,
                errorCode = code.ifEmpty { "lockdown_active" }
            )
        }

        if (code == "exposure_closed" || code == "tier_denied" || code == "forbidden_loopback_token" || code == "ui_nonce_expired" || httpCode == 403) {
            val summary = when (code) {
                "exposure_closed" -> "$target 未开启跨机暴露，或授权窗口已过期/未包含本机。"
                "tier_denied" -> "$target 的暴露权限档位低于本次请求所需档位（或当前会话处于只读受控回合）。"
                "forbidden_loopback_token" -> "当前连接方式不支持联邦提权写操作，请通过已配对公网加密中转（mTLS）或电脑端 Web/CLI 操作。"
                "ui_nonce_expired" -> "安全会话已过期，请刷新页面或重新连接后重试。"
                else -> rawMessage.ifBlank { "对端拒绝了本次跨主机请求（HTTP 403）。" }
            }
            return RecoveryInfo(
                title = "跨机访问被拒绝",
                summary = summary,
                guidance = "请检查目标会话是否已暴露、权限档位及本机是否在允许列表内。",
                tone = HostStatusTone.AMBER,
                errorCode = code.ifEmpty { "forbidden" }
            )
        }

        if (code == "invalid_principal") {
            return RecoveryInfo(
                title = "授权主机主体无效",
                summary = rawMessage.ifBlank { "所选指定主机未找到对应的已配对指纹。" },
                guidance = "请刷新已配对主机列表后重新勾选。",
                tone = HostStatusTone.AMBER,
                errorCode = code
            )
        }

        if (httpCode == 422 || code == "loop_detected" || code == "hop_limit_exceeded" || code == "trace_fanout_exceeded" || code == "rate_limited") {
            val detail = when (code) {
                "loop_detected" -> "检测到跨机调用环路，已自动拦截防止死循环。"
                "hop_limit_exceeded" -> "跨机转发跳数已达安全上限，无法继续向下游派发。"
                "trace_fanout_exceeded" -> "单次追踪扇出请求数已达上限，已自动拦截。"
                "rate_limited" -> "跨机请求频率过高，请稍候片刻再试。"
                else -> rawMessage.ifBlank { "请求未通过安全护栏校验（HTTP 422）。" }
            }
            return RecoveryInfo(
                title = "请求未通过安全护栏",
                summary = detail,
                guidance = "输入框草稿已保留，调整目标或频率后可重试。",
                tone = HostStatusTone.AMBER,
                errorCode = code.ifEmpty { "guard_rejected" }
            )
        }

        return RecoveryInfo(
            title = "跨机请求未成功",
            summary = rawMessage.ifBlank { "请求失败（HTTP $httpCode）" },
            guidance = "请确认对端主机在线且目标会话已开启跨机接入，草稿已保留。",
            tone = HostStatusTone.AMBER,
            errorCode = code
        )
    }

    // -------------------------------------------------------------------------
    // Android View & Drawable Helpers (WCAG 2.1 AA, zero bare Emoji, masked Ripple)
    // -------------------------------------------------------------------------

    fun resolveToneColors(context: Context, tone: HostStatusTone): Triple<Int, Int, Int> {
        return when (tone) {
            HostStatusTone.GREEN -> Triple(
                ContextCompat.getColor(context, R.color.fed_green_text),
                ContextCompat.getColor(context, R.color.fed_green_bg),
                ContextCompat.getColor(context, R.color.fed_green_border)
            )
            HostStatusTone.L1 -> Triple(
                ContextCompat.getColor(context, R.color.fed_l1_text),
                ContextCompat.getColor(context, R.color.fed_l1_bg),
                ContextCompat.getColor(context, R.color.fed_l1_border)
            )
            HostStatusTone.BLUE -> Triple(
                ContextCompat.getColor(context, R.color.fed_blue_text),
                ContextCompat.getColor(context, R.color.fed_blue_bg),
                ContextCompat.getColor(context, R.color.fed_blue_border)
            )
            HostStatusTone.AMBER -> Triple(
                ContextCompat.getColor(context, R.color.fed_amber_text),
                ContextCompat.getColor(context, R.color.fed_amber_bg),
                ContextCompat.getColor(context, R.color.fed_amber_border)
            )
            HostStatusTone.RED -> Triple(
                ContextCompat.getColor(context, R.color.fed_red_text),
                ContextCompat.getColor(context, R.color.fed_red_bg),
                ContextCompat.getColor(context, R.color.fed_red_border)
            )
            HostStatusTone.MUTED -> Triple(
                ContextCompat.getColor(context, R.color.text_muted),
                ContextCompat.getColor(context, R.color.bg_badge),
                ContextCompat.getColor(context, R.color.border_subtle)
            )
        }
    }

    fun buildPillRippleDrawable(
        context: Context,
        fillColor: Int,
        strokeColor: Int,
        rippleColor: Int,
        cornerRadiusDp: Float = 999f,
        strokeWidthDp: Float = 1f
    ): Drawable {
        val dp = context.resources.displayMetrics.density
        val radiusPx = cornerRadiusDp * dp
        val content = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusPx
            setColor(fillColor)
            if (strokeWidthDp > 0f && strokeColor != Color.TRANSPARENT) {
                setStroke((strokeWidthDp * dp).toInt().coerceAtLeast(1), strokeColor)
            }
        }
        val mask = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusPx
            setColor(Color.WHITE) // opaque mask for RippleDrawable clipping
        }
        return RippleDrawable(ColorStateList.valueOf(rippleColor), content, mask)
    }

    fun buildTintedIcon(
        context: Context,
        @DrawableRes iconRes: Int,
        tintColor: Int,
        sizeDp: Float = 12f
    ): Drawable? {
        val raw = ContextCompat.getDrawable(context, iconRes)?.mutate() ?: return null
        val wrapped = DrawableCompat.wrap(raw)
        DrawableCompat.setTint(wrapped, tintColor)
        val px = (sizeDp * context.resources.displayMetrics.density).toInt().coerceAtLeast(1)
        wrapped.setBounds(0, 0, px, px)
        return wrapped
    }

    fun buildColorBox(
        context: Context,
        @ColorRes bgRes: Int,
        @ColorRes borderRes: Int,
        cornerRadiusDp: Float = 12f
    ): GradientDrawable {
        val dp = context.resources.displayMetrics.density
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = cornerRadiusDp * dp
            setColor(ContextCompat.getColor(context, bgRes))
            setStroke((1f * dp).toInt().coerceAtLeast(1), ContextCompat.getColor(context, borderRes))
        }
    }

    fun applyFedExposureBadge(
        tv: TextView,
        exposure: FedExposureSummary?,
        verbose: Boolean = false,
        nowMs: Long = System.currentTimeMillis()
    ) {
        if (exposure == null || !exposure.active) {
            tv.setTag(R.id.tvChatFedBadge, null)
            tv.visibility = android.view.View.GONE
            return
        }
        val ctx = tv.context
        val isControlled = exposure.tier.equals("controlled_task", ignoreCase = true)
        val isSoft = exposure.unsafeSoftCli
        val tierShort = tierShortLabel(exposure.tier)
        val remain = formatFedExposureRemaining(exposure.expiresAtMs, exposure.sessionLifetime, nowMs)
        val compactRemain = formatFedExposureRemaining(exposure.expiresAtMs, exposure.sessionLifetime, nowMs, compact = true)
        val label = if (verbose) {
            if (isSoft) "跨机 · $tierShort（软护栏）· $remain" else "跨机 · $tierShort · $remain"
        } else {
            if (isSoft) "跨机 · $tierShort · 软 · $compactRemain" else "跨机 · $tierShort · $compactRemain"
        }
        val contentDesc = "跨机接入已开启，权限：$tierShort，$remain，点击管理"
        val styleBucket = if (isSoft) 2 else if (isControlled) 1 else 0
        val styleKey = "$styleBucket:${ThemeHelper.isNightMode(ctx)}:$verbose"
        if (tv.visibility == android.view.View.VISIBLE && tv.getTag(R.id.tvChatFedBadge) == styleKey) {
            if (tv.text?.toString() != label) {
                tv.text = label
            }
            if (tv.contentDescription?.toString() != contentDesc) {
                tv.contentDescription = contentDesc
            }
            return
        }

        val dp = ctx.resources.displayMetrics.density
        val textColor: Int
        val bgColor: Int
        val borderColor: Int
        val rippleColor: Int
        when {
            isSoft -> {
                textColor = ContextCompat.getColor(ctx, R.color.fed_red_text)
                bgColor = ContextCompat.getColor(ctx, R.color.fed_red_bg)
                borderColor = ContextCompat.getColor(ctx, R.color.fed_red_border)
                rippleColor = ContextCompat.getColor(ctx, R.color.fed_ripple_red)
            }
            isControlled -> {
                textColor = ContextCompat.getColor(ctx, R.color.fed_amber_text)
                bgColor = ContextCompat.getColor(ctx, R.color.fed_amber_bg)
                borderColor = ContextCompat.getColor(ctx, R.color.fed_amber_border)
                rippleColor = ContextCompat.getColor(ctx, R.color.fed_ripple_amber)
            }
            else -> {
                textColor = ContextCompat.getColor(ctx, R.color.fed_blue_text)
                bgColor = ContextCompat.getColor(ctx, R.color.fed_blue_bg)
                borderColor = ContextCompat.getColor(ctx, R.color.fed_blue_border)
                rippleColor = ContextCompat.getColor(ctx, R.color.fed_ripple_blue)
            }
        }
        val padL = tv.paddingStart.takeIf { it > 0 } ?: (7 * dp).toInt()
        val padT = tv.paddingTop.takeIf { it > 0 } ?: (2 * dp).toInt()
        val padR = tv.paddingEnd.takeIf { it > 0 } ?: (7 * dp).toInt()
        val padB = tv.paddingBottom.takeIf { it > 0 } ?: (2 * dp).toInt()

        tv.text = label
        tv.setTextColor(textColor)
        tv.background = buildPillRippleDrawable(ctx, bgColor, borderColor, rippleColor, cornerRadiusDp = 999f)
        tv.setPaddingRelative(padL, padT, padR, padB)
        val icon = buildTintedIcon(ctx, if (isSoft) R.drawable.ic_fed_warn else R.drawable.ic_fed_globe, textColor, 11f)
        tv.setCompoundDrawablesRelative(icon, null, null, null)
        tv.compoundDrawablePadding = (3 * dp).toInt()
        tv.fontFeatureSettings = "tnum"
        tv.contentDescription = contentDesc
        tv.setTag(R.id.tvChatFedBadge, styleKey)
        tv.visibility = android.view.View.VISIBLE
    }

    fun formatActiveTurnHeadline(turn: FedActiveTurnSummary, nowMs: Long = System.currentTimeMillis()): String {
        val from = buildString {
            append("@")
            append(turn.fromHostHandle.ifBlank { "peer" })
            if (turn.fromSession.isNotBlank()) {
                append("/")
                append(turn.fromSession)
            }
        }
        val tierLabel = tierShortLabel(turn.tier)
        val reqShort = turn.reqId.trim().take(8)
        val elapsedStr = if (turn.startedAtMs > 0L) {
            val sec = ((nowMs - turn.startedAtMs) / 1000L).coerceAtLeast(0L)
            String.format(Locale.US, "%02d:%02d", sec / 60L, sec % 60L)
        } else ""
        val meta = listOfNotNull(
            reqShort.takeIf { it.isNotEmpty() }?.let { "#$it" },
            elapsedStr.takeIf { it.isNotEmpty() }
        ).joinToString(" · ")
        val metaSuffix = if (meta.isNotEmpty()) " · $meta" else ""
        return if (turn.doneSent) {
            "受控跨机响应已回传 · 来源 $from（$tierLabel）$metaSuffix · 护栏收尾中"
        } else {
            "正在受控响应跨机请求 · 来源 $from（$tierLabel）$metaSuffix"
        }
    }
}
