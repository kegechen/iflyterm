package io.qzz.ifly.agychat

import android.animation.ObjectAnimator
import android.animation.ValueAnimator
import android.app.Activity
import android.content.Context
import android.content.ContextWrapper
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.InsetDrawable
import android.graphics.drawable.RippleDrawable
import android.os.Handler
import android.os.Looper
import android.text.TextUtils
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.ImageButton
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import com.google.android.material.bottomsheet.BottomSheetBehavior
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import io.qzz.ifly.agychat.data.DiagLogStore
import io.qzz.ifly.agychat.data.HostProfile
import io.qzz.ifly.agychat.data.HostStore
import io.qzz.ifly.agychat.data.RelayAccountStore
import io.qzz.ifly.agychat.tsnet.TsnetBridge
import io.qzz.ifly.agychat.tsnet.WebGatewayPostResult
import io.qzz.ifly.agychat.tsnet.WebPCRequestResult
import java.net.URI
import java.net.URLDecoder
import java.text.SimpleDateFormat
import java.util.Calendar
import java.util.Date
import java.util.Locale
import java.util.TimeZone
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.math.max
import kotlin.math.roundToInt

// ============================================================================
// Pure-JVM Protocol, Whitelist, JSON & Rollback Orchestration (100% unit-testable)
// ============================================================================

data class ParsedWebLoginQr(
    val version: Int,
    val gatewayBaseUrl: String, // e.g. "https://app.ifly.qzz.io"
    val gatewayHost: String,    // canonical lowercase host[:port], e.g. "app.ifly.qzz.io"
    val gatewayHostname: String,// lowercase hostname without port
    val loginId: String,        // 32 lowercase hex
    val gwFp: String,           // 64 lowercase hex
    val isOfficialGateway: Boolean
)

data class GatewayWhitelistResult(
    val allowed: Boolean,
    val isOfficial: Boolean,
    val matchingHosts: List<HostProfile>
)

data class WebLoginScanResponse(
    val ok: Boolean,
    val ua: String = "",
    val ipMasked: String = "",
    val region: String = "",
    val gwFp: String = "",
    val confirmChoices: List<String> = emptyList(),
    val expiresAt: Long = 0L,
    val code: String = "",
    val error: String = ""
)

data class WebSessionGrantReceipt(
    val ok: Boolean,
    val webSessionId: String = "",
    val nodeId: String = "",
    val pcName: String = "",
    val pcFp: String = "",
    val expiresAt: Long = 0L,
    val idleTimeoutSec: Long = 0L,
    val sessionCookieOnly: Boolean = true,
    val mode: String = "temp",
    val pcGrantSig: String = "",
    val code: String = "",
    val error: String = ""
)

data class WebSessionItem(
    val webSessionId: String,
    val gatewayHost: String,
    val gwFpShort: String,
    val mode: String, // raw from server ("temp" | "trust" | "trusted")
    val isTemporary: Boolean,
    val sessionCookieOnly: Boolean,
    val idleTimeoutSec: Long,
    val browserSummary: String,
    val clientIpMasked: String,
    val issuedByDeviceName: String,
    val createdAtSec: Long,
    val expiresAtSec: Long,
    val connected: Boolean
)

enum class WebLoginModePreset(
    val wireMode: String,
    val ttlSec: Long,
    val idleTimeoutSec: Long,
    val sessionCookieOnly: Boolean,
    val shortSummaryLabel: String
) {
    TEMP_2H("temp", 7200L, 1800L, true, "临时模式 2 小时"),
    TRUST_24H("trust", 86400L, 7200L, false, "信任模式 24 小时"),
    TRUST_7D("trust", 7L * 86400L, 7200L, false, "信任模式 7 天")
}

data class ApproveFlowResult(
    val ok: Boolean,
    val code: String = "",
    val userMessage: String = "",
    val pcGrantSucceeded: Boolean = false,
    val rollbackAttempted: Boolean = false,
    val rollbackSucceeded: Boolean = false,
    val webSessionId: String = "",
    val pcName: String = ""
)

object WebLoginLogic {
    const val OFFICIAL_WEB_GATEWAY_HOST = "app.ifly.qzz.io"
    const val OFFICIAL_WEB_GATEWAY_URL = "https://app.ifly.qzz.io"
    const val OFFICIAL_RELAY_HOST = "relay-term.ifly.qzz.io"

    const val PATH_LOGIN_SCAN = "/_web/api/login/scan"
    const val PATH_LOGIN_APPROVE = "/_web/api/login/approve"
    const val PATH_LOGIN_REJECT = "/_web/api/login/reject"

    const val PATH_PC_GRANT = "/_iflyterm/web-session/grant"
    const val PATH_PC_LIST = "/_iflyterm/web-session/list"
    const val PATH_PC_REVOKE = "/_iflyterm/web-session/revoke"

    private const val MAX_QR_LEN = 2048
    private val HEX_32_RE = Regex("^[0-9a-f]{32}$")
    private val HEX_64_RE = Regex("^[0-9a-f]{64}$")
    private val HEX_128_RE = Regex("^[0-9a-f]{128}$")
    private val ALLOWED_QR_KEYS = setOf("v", "gw", "lid", "gfp")
    private val RFC3339_RE = Regex(
        """^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2}):(\d{2})(?:\.\d+)?([Zz]|([+-])(\d{2}):(\d{2}))$"""
    )

    fun isWebLoginQrUri(raw: String?): Boolean {
        val trimmed = raw?.trim().orEmpty()
        return trimmed.startsWith("iflyterm://web-login", ignoreCase = true)
    }

    /**
     * Strictly parses and validates `iflyterm://web-login?v=1&gw=...&lid=<32hex>&gfp=<64hex>`.
     * Enforces https:// gateway URL, exact parameter allowlist, no duplicate keys, no userinfo/path/fragment.
     */
    fun parseWebLoginQrUri(raw: String?): ParsedWebLoginQr? {
        val trimmed = raw?.trim().orEmpty()
        if (trimmed.isEmpty() || trimmed.length > MAX_QR_LEN) return null
        if (trimmed.any { it.code < 0x20 || it.code == 0x7F }) return null
        val uri = runCatching { URI(trimmed) }.getOrNull() ?: return null
        if (!"iflyterm".equals(uri.scheme, ignoreCase = true)) return null
        if (!"web-login".equals(uri.host, ignoreCase = true)) return null
        if (!uri.userInfo.isNullOrEmpty() || !uri.fragment.isNullOrEmpty()) return null
        val path = uri.path.orEmpty()
        if (path.isNotEmpty() && path != "/") return null

        val rawQuery = uri.rawQuery ?: return null
        val params = parseStrictQueryParams(rawQuery) ?: return null
        if (params.keys != ALLOWED_QR_KEYS) return null

        val version = params["v"]?.trim()?.toIntOrNull() ?: return null
        if (version != 1) return null

        val lid = params["lid"]?.trim().orEmpty()
        if (!HEX_32_RE.matches(lid)) return null

        val gfp = params["gfp"]?.trim().orEmpty()
        if (!HEX_64_RE.matches(gfp)) return null

        val gwNorm = normalizeHttpsGatewayUrl(params["gw"].orEmpty()) ?: return null
        return ParsedWebLoginQr(
            version = version,
            gatewayBaseUrl = gwNorm.baseUrl,
            gatewayHost = gwNorm.canonicalHost,
            gatewayHostname = gwNorm.hostname,
            loginId = lid,
            gwFp = gfp,
            isOfficialGateway = gwNorm.canonicalHost == OFFICIAL_WEB_GATEWAY_HOST
        )
    }

    private data class NormalizedGateway(
        val baseUrl: String,
        val canonicalHost: String,
        val hostname: String
    )

    private fun normalizeHttpsGatewayUrl(raw: String): NormalizedGateway? {
        val s = raw.trim().trimEnd('/')
        if (s.isEmpty() || s.length > 512) return null
        if (s.any { it.code <= 0x20 || it.code == 0x7F }) return null
        val u = runCatching { URI(s) }.getOrNull() ?: return null
        if (!"https".equals(u.scheme, ignoreCase = true)) return null
        if (!u.userInfo.isNullOrEmpty() || !u.rawQuery.isNullOrEmpty() || !u.fragment.isNullOrEmpty()) return null
        val path = u.path.orEmpty()
        if (path.isNotEmpty() && path != "/") return null
        val host = u.host?.trim()?.lowercase(Locale.US).orEmpty()
        if (host.isEmpty() || host.contains(' ') || host.contains('\\')) return null
        val port = u.port
        if (port != -1 && (port < 1 || port > 65535)) return null
        val canonicalHost = if (port == -1 || port == 443) host else "$host:$port"
        return NormalizedGateway(
            baseUrl = "https://$canonicalHost",
            canonicalHost = canonicalHost,
            hostname = host
        )
    }

    private fun parseStrictQueryParams(rawQuery: String): Map<String, String>? {
        if (rawQuery.isEmpty()) return null
        val out = LinkedHashMap<String, String>()
        for (pair in rawQuery.split('&')) {
            if (pair.isEmpty()) return null
            val eq = pair.indexOf('=')
            if (eq <= 0) return null
            val key = decodeQueryComponent(pair.substring(0, eq)) ?: return null
            val value = decodeQueryComponent(pair.substring(eq + 1)) ?: return null
            if (out.containsKey(key)) return null // reject duplicate parameter injection
            out[key] = value
        }
        return out
    }

    private fun decodeQueryComponent(raw: String): String? =
        runCatching { URLDecoder.decode(raw, "UTF-8") }.getOrNull()

    fun extractHostFromUrl(rawUrl: String): String {
        val trimmed = rawUrl.trim()
        if (trimmed.isEmpty()) return ""
        val u = runCatching { URI(trimmed) }.getOrNull() ?: return ""
        return u.host?.trim()?.lowercase(Locale.US).orEmpty()
    }

    fun isOfficialRelayHost(host: HostProfile): Boolean {
        if (host.mode != ConnectionMode.RELAY) return false
        if (host.relaySub.isNotBlank()) return true
        return extractHostFromUrl(host.relayUrl) == OFFICIAL_RELAY_HOST
    }

    /**
     * Zero-packet anti-phishing gateway whitelist validation (§3.2 & §4.1).
     * Allows ONLY:
     * 1) Built-in official gateway `https://app.ifly.qzz.io`, OR
     * 2) Self-hosted RELAY host whose `relayUrl` shares the exact same hostname or whose
     *    optional `extraWebGatewayUrls[host.id]` explicitly matches `qr.gatewayHost`.
     */
    fun validateGatewayWhitelist(
        qr: ParsedWebLoginQr,
        hosts: List<HostProfile>,
        activeHostId: String = "",
        extraWebGatewayUrls: Map<String, String> = emptyMap()
    ): GatewayWhitelistResult {
        val relayHosts = hosts.filter { it.mode == ConnectionMode.RELAY && it.hasRelayConfigured() }
        val matching = relayHosts.filter { host ->
            if (qr.isOfficialGateway) {
                isOfficialRelayHost(host)
            } else {
                val explicitGw = extraWebGatewayUrls[host.id]?.let { normalizeHttpsGatewayUrl(it) }
                if (explicitGw != null && explicitGw.canonicalHost == qr.gatewayHost) {
                    true
                } else {
                    val relayHost = extractHostFromUrl(host.relayUrl)
                    relayHost.isNotEmpty() &&
                        relayHost != OFFICIAL_RELAY_HOST &&
                        relayHost == qr.gatewayHostname
                }
            }
        }
        val sorted = matching.sortedWith(
            compareByDescending<HostProfile> { it.id == activeHostId }
                .thenByDescending { it.lastUsedAt }
        )
        val allowed = qr.isOfficialGateway || sorted.isNotEmpty()
        return GatewayWhitelistResult(
            allowed = allowed,
            isOfficial = qr.isOfficialGateway,
            matchingHosts = sorted
        )
    }

    /**
     * Resolves the credential used for mobile -> Web gateway requests.
     * SECURITY: Official `ift1.` passports are NEVER returned for non-official gateways.
     */
    fun resolveGatewayToken(
        qr: ParsedWebLoginQr,
        preferredHost: HostProfile?,
        matchingHosts: List<HostProfile>,
        tokenForHost: (HostProfile) -> String,
        primaryOfficialPassport: () -> String
    ): String {
        if (qr.isOfficialGateway) {
            preferredHost?.let { h ->
                val t = tokenForHost(h).trim()
                if (t.isNotEmpty()) return t
            }
            for (h in matchingHosts) {
                val t = tokenForHost(h).trim()
                if (t.isNotEmpty()) return t
            }
            return primaryOfficialPassport().trim()
        }
        // Non-official self-hosted gateway: strictly refuse any official ift1.* passport!
        val candidates = buildList {
            if (preferredHost != null) add(preferredHost)
            for (h in matchingHosts) {
                if (preferredHost == null || h.id != preferredHost.id) add(h)
            }
        }
        for (h in candidates) {
            val t = tokenForHost(h).trim()
            if (t.isNotEmpty() && !t.startsWith("ift1.", ignoreCase = true)) {
                return t
            }
        }
        return ""
    }

    fun isTemporarySessionMode(mode: String?, sessionCookieOnly: Boolean): Boolean {
        return when (mode?.trim()?.lowercase(Locale.US).orEmpty()) {
            "temp", "temporary" -> true
            "trust", "trusted" -> false
            else -> sessionCookieOnly
        }
    }

    // --- Strict JSON builders (matching DisallowUnknownFields on relay & PC) ---

    fun buildScanRequestJson(loginId: String): String =
        """{"lid":${jsonQuote(loginId)}}"""

    fun buildRejectRequestJson(loginId: String): String =
        """{"lid":${jsonQuote(loginId)}}"""

    fun buildPcGrantRequestJson(
        qr: ParsedWebLoginQr,
        preset: WebLoginModePreset,
        browserSummary: String,
        clientIpMasked: String
    ): String = buildString {
        append('{')
        append("\"login_id\":").append(jsonQuote(qr.loginId))
        append(",\"gateway_host\":").append(jsonQuote(qr.gatewayHost))
        append(",\"gw_fp\":").append(jsonQuote(qr.gwFp))
        append(",\"mode\":").append(jsonQuote(preset.wireMode))
        append(",\"ttl_sec\":").append(preset.ttlSec)
        append(",\"idle_timeout_sec\":").append(preset.idleTimeoutSec)
        append(",\"session_cookie_only\":").append(preset.sessionCookieOnly)
        if (browserSummary.isNotBlank()) {
            append(",\"browser_summary\":").append(jsonQuote(browserSummary.take(128)))
        }
        if (clientIpMasked.isNotBlank()) {
            append(",\"client_ip_masked\":").append(jsonQuote(clientIpMasked.take(64)))
        }
        append('}')
    }

    fun buildGatewayApproveRequestJson(
        loginId: String,
        selectedCode: String,
        receipt: WebSessionGrantReceipt,
        fallbackPcName: String
    ): String {
        val pcName = receipt.pcName.trim().ifBlank { fallbackPcName.trim() }
        return buildString {
            append('{')
            append("\"lid\":").append(jsonQuote(loginId))
            append(",\"selected_code\":").append(jsonQuote(selectedCode.trim()))
            append(",\"node_id\":").append(jsonQuote(receipt.nodeId))
            append(",\"pc_fp\":").append(jsonQuote(receipt.pcFp))
            append(",\"pc_name\":").append(jsonQuote(pcName.take(64)))
            append(",\"web_session_id\":").append(jsonQuote(receipt.webSessionId))
            append(",\"expires_at\":").append(receipt.expiresAt)
            append(",\"idle_timeout_sec\":").append(receipt.idleTimeoutSec)
            append(",\"session_cookie_only\":").append(receipt.sessionCookieOnly)
            append(",\"pc_grant_sig\":").append(jsonQuote(receipt.pcGrantSig))
            append('}')
        }
    }

    fun buildPcRevokeSingleJson(webSessionId: String): String =
        """{"web_session_id":${jsonQuote(webSessionId.trim())}}"""

    fun buildPcRevokeAllJson(): String = """{"all":true}"""

    // --- Strict Response Parsers (pure JVM, zero org.json dependency) ---

    fun parseScanResponse(gwResult: WebGatewayPostResult, expectedGwFp: String): WebLoginScanResponse {
        if (!gwResult.ok) {
            return WebLoginScanResponse(
                ok = false,
                code = gwResult.code,
                error = friendlyGatewayError(gwResult.code, gwResult.status, gwResult.error)
            )
        }
        val obj = parseJsonObject(gwResult.body) ?: return WebLoginScanResponse(
            ok = false,
            code = "invalid_json",
            error = "网关返回格式异常，请刷新二维码重试"
        )
        if (obj.bool("ok") == false) {
            val code = obj.str("code").ifBlank { gwResult.code }
            return WebLoginScanResponse(
                ok = false,
                code = code,
                error = friendlyGatewayError(code, gwResult.status, obj.str("error"))
            )
        }
        val gwFp = obj.str("gw_fp").trim().lowercase(Locale.US)
        if (gwFp != expectedGwFp.trim().lowercase(Locale.US)) {
            return WebLoginScanResponse(
                ok = false,
                code = "gw_fp_mismatch",
                error = "网关密钥指纹与二维码不一致，已安全中止登录"
            )
        }
        val choices = obj.stringList("confirm_choices")
            .map { it.trim() }
            .filter { it.isNotEmpty() }
            .distinct()
        if (choices.size != 3) {
            return WebLoginScanResponse(
                ok = false,
                code = "invalid_choices",
                error = "网关核对码数据异常，请刷新二维码重试"
            )
        }
        val expiresAt = obj.long("expires_at")
        if (expiresAt <= 0L) {
            return WebLoginScanResponse(
                ok = false,
                code = "invalid_expires_at",
                error = "二维码有效期数据异常，请刷新重试"
            )
        }
        return WebLoginScanResponse(
            ok = true,
            ua = obj.str("ua").ifBlank { "桌面浏览器" },
            ipMasked = obj.str("ip_masked"),
            region = obj.str("region"),
            gwFp = gwFp,
            confirmChoices = choices,
            expiresAt = expiresAt
        )
    }

    fun parsePcGrantReceipt(
        pcResult: WebPCRequestResult,
        expectedNodeId: String,
        expectedPcFp: String
    ): WebSessionGrantReceipt {
        if (!pcResult.ok) {
            return WebSessionGrantReceipt(
                ok = false,
                code = pcResult.code,
                error = friendlyPcError(pcResult.code, pcResult.status, pcResult.error)
            )
        }
        val obj = parseJsonObject(pcResult.body) ?: return WebSessionGrantReceipt(
            ok = false,
            code = "invalid_json",
            error = "电脑端返回格式异常，请稍后重试"
        )
        if (obj.bool("ok") == false) {
            val code = obj.str("code").ifBlank { pcResult.code }
            return WebSessionGrantReceipt(
                ok = false,
                code = code,
                error = friendlyPcError(code, pcResult.status, obj.str("error"))
            )
        }
        val sid = obj.str("web_session_id").trim().lowercase(Locale.US)
        val nodeId = obj.str("node_id").trim().lowercase(Locale.US)
        val pcFp = obj.str("pc_fp").trim().lowercase(Locale.US)
        val sig = obj.str("pc_grant_sig").trim().lowercase(Locale.US)
        val expiresAt = obj.long("expires_at")
        if (!HEX_32_RE.matches(sid) || !HEX_32_RE.matches(nodeId) ||
            !HEX_64_RE.matches(pcFp) || !HEX_128_RE.matches(sig) || expiresAt <= 0L
        ) {
            return WebSessionGrantReceipt(
                ok = false,
                code = "invalid_grant_receipt",
                error = "电脑端授权签名回执不完整"
            )
        }
        if (nodeId != expectedNodeId.trim().lowercase(Locale.US) ||
            pcFp != expectedPcFp.trim().lowercase(Locale.US)
        ) {
            return WebSessionGrantReceipt(
                ok = false,
                code = "pc_identity_mismatch",
                error = "目标电脑身份指纹不匹配，已中止授权"
            )
        }
        return WebSessionGrantReceipt(
            ok = true,
            webSessionId = sid,
            nodeId = nodeId,
            pcName = obj.str("pc_name"),
            pcFp = pcFp,
            expiresAt = expiresAt,
            idleTimeoutSec = obj.long("idle_timeout_sec"),
            sessionCookieOnly = obj.bool("session_cookie_only") ?: true,
            mode = obj.str("mode").ifBlank { "temp" },
            pcGrantSig = sig
        )
    }

    fun parseWebSessionListResponse(pcResult: WebPCRequestResult): Pair<List<WebSessionItem>, String?> {
        if (!pcResult.ok) {
            return emptyList<WebSessionItem>() to friendlyPcError(pcResult.code, pcResult.status, pcResult.error)
        }
        val root = parseJsonObject(pcResult.body)
            ?: return emptyList<WebSessionItem>() to "电脑端返回的会话列表格式异常"
        if (root.bool("ok") == false) {
            val code = root.str("code").ifBlank { pcResult.code }
            return emptyList<WebSessionItem>() to friendlyPcError(code, pcResult.status, root.str("error"))
        }
        val list = root.objectList("sessions").mapNotNull { item ->
            val sid = item.str("web_session_id").trim().lowercase(Locale.US)
            if (sid.isEmpty()) return@mapNotNull null
            if (item.bool("revoked") == true) return@mapNotNull null
            val rawMode = item.str("mode")
            val cookieOnly = item.bool("session_cookie_only") ?: true
            val isTemp = isTemporarySessionMode(rawMode, cookieOnly)
            WebSessionItem(
                webSessionId = sid,
                gatewayHost = item.str("gateway_host"),
                gwFpShort = item.str("gw_fp_short"),
                mode = rawMode,
                isTemporary = isTemp,
                sessionCookieOnly = cookieOnly,
                idleTimeoutSec = item.long("idle_timeout_sec"),
                browserSummary = item.str("browser_summary").ifBlank { "桌面浏览器" },
                clientIpMasked = item.str("client_ip_masked"),
                issuedByDeviceName = item.str("issued_by_device_name"),
                createdAtSec = parseTimestampSec(item.raw("created_at")),
                expiresAtSec = parseTimestampSec(item.raw("expires_at")),
                connected = item.bool("connected") == true
            )
        }
        return list to null
    }

    /**
     * Step 3A (PC /grant) + Step 3B (Gateway /approve) with mandatory automatic compensation
     * rollback (`POST /_iflyterm/web-session/revoke`) whenever 3A succeeds and 3B fails (P1-3).
     */
    fun executeApproveWithRollback(
        qr: ParsedWebLoginQr,
        host: HostProfile,
        preset: WebLoginModePreset,
        selectedCode: String,
        scanResp: WebLoginScanResponse,
        grantPc: (bodyJson: String) -> WebPCRequestResult,
        approveGateway: (bodyJson: String) -> WebGatewayPostResult,
        revokePc: (bodyJson: String) -> WebPCRequestResult,
        onCompensatingRollback: () -> Unit = {}
    ): ApproveFlowResult {
        val grantReqJson = buildPcGrantRequestJson(
            qr = qr,
            preset = preset,
            browserSummary = scanResp.ua,
            clientIpMasked = scanResp.ipMasked
        )
        val pcRes = runCatching { grantPc(grantReqJson) }.getOrElse {
            WebPCRequestResult(ok = false, code = "grant_exception", error = it.message.orEmpty())
        }
        val receipt = parsePcGrantReceipt(pcRes, host.relayNodeId, host.relayPcFp)
        if (!receipt.ok) {
            return ApproveFlowResult(
                ok = false,
                code = receipt.code,
                userMessage = receipt.error,
                pcGrantSucceeded = false
            )
        }

        val approveReqJson = buildGatewayApproveRequestJson(
            loginId = qr.loginId,
            selectedCode = selectedCode,
            receipt = receipt,
            fallbackPcName = host.name
        )
        val gwRes = runCatching { approveGateway(approveReqJson) }.getOrElse {
            WebGatewayPostResult(ok = false, code = "approve_exception", error = it.message.orEmpty())
        }
        val gwBodyObj = parseJsonObject(gwRes.body)
        val gwOk = gwRes.ok && (gwBodyObj?.bool("ok") != false)
        if (gwOk) {
            return ApproveFlowResult(
                ok = true,
                pcGrantSucceeded = true,
                webSessionId = receipt.webSessionId,
                pcName = receipt.pcName.ifBlank { host.name }
            )
        }

        // Step 3A succeeded but Step 3B failed -> mandatory automatic rollback on PC!
        onCompensatingRollback()
        val revokeRes = runCatching {
            revokePc(buildPcRevokeSingleJson(receipt.webSessionId))
        }.getOrElse {
            WebPCRequestResult(ok = false, code = "revoke_exception", error = it.message.orEmpty())
        }
        val gwCode = gwBodyObj?.str("code").orEmpty().ifBlank { gwRes.code }
        val gwErr = gwBodyObj?.str("error").orEmpty().ifBlank { gwRes.error }
        val baseMsg = friendlyGatewayError(gwCode, gwRes.status, gwErr)
        val finalMsg = if (revokeRes.ok) {
            baseMsg
        } else {
            "$baseMsg（电脑端临时授权自动撤销未确认，建议在「已授权网页会话」中核查）"
        }
        return ApproveFlowResult(
            ok = false,
            code = gwCode,
            userMessage = finalMsg,
            pcGrantSucceeded = true,
            rollbackAttempted = true,
            rollbackSucceeded = revokeRes.ok,
            webSessionId = receipt.webSessionId,
            pcName = receipt.pcName.ifBlank { host.name }
        )
    }

    fun friendlyGatewayError(code: String, status: Int, fallback: String): String = when (code.lowercase(Locale.US)) {
        "invalid_confirm_code" -> "核对码不匹配，本次二维码已安全作废，请在电脑网页刷新后重新扫码"
        "login_not_found", "expired" -> "二维码已过期或不存在，请在电脑网页刷新后重新扫码"
        "invalid_state", "must_scan_first", "login_state_changed" -> "二维码状态已变更，请刷新二维码后重新扫码"
        "scanner_mismatch" -> "该二维码已被其他账号扫描，请刷新后重扫"
        "pc_offline" -> "目标电脑当前未在线，请确认电脑已运行并连入中转后重试"
        "not_bound", "owner_mismatch" -> "当前账号未绑定该电脑或无权访问，请检查中转账号"
        "revoked", "unauthorized", "token_expired" -> "中转通行证已失效或未登录，请重新登录中转账号"
        "rate_limited", "busy" -> "请求过于频繁或网关繁忙，请稍后重试"
        "pc_fp_mismatch", "invalid_pc_grant_sig" -> "电脑身份签名校验未通过，已安全拦截"
        "non_official_gateway" -> "拒绝将官方中转通行证发送至非官方域名"
        "network_error" -> "连接网页网关失败，请检查手机网络后重试"
        else -> when {
            status == 404 -> "二维码已过期或不存在，请刷新后重新扫码"
            status == 429 -> "请求过于频繁，请稍后重试"
            fallback.isNotBlank() -> fallback
            else -> "网关处理失败（$code）"
        }
    }

    fun friendlyPcError(code: String, status: Int, fallback: String): String = when (code.lowercase(Locale.US)) {
        "pc_offline", "dial_error" -> "目标电脑当前离线或无法连接，请确认电脑在线后重试"
        "revoked" -> "此手机设备已被电脑取消授权，请重新扫码配对"
        "not_bound", "unbound" -> "目标电脑尚未绑定当前中转账号"
        "token_expired" -> "中转通行证已过期，请刷新中转账号后重试"
        "tunnel_error", "stream_error", "tls_error" -> "与目标电脑建立加密隧道失败，请稍后重试"
        else -> when {
            status == 403 -> "目标电脑拒绝了该请求（请确认手机配对状态）"
            fallback.isNotBlank() -> fallback
            else -> "连接目标电脑失败，请确认电脑在线后重试"
        }
    }

    fun formatCountdownMmSs(remainingSec: Long): String {
        val sec = remainingSec.coerceAtLeast(0L)
        val m = sec / 60L
        val s = sec % 60L
        return String.format(Locale.US, "%02d:%02d", m, s)
    }

    fun formatSessionRemaining(expiresAtSec: Long, nowSec: Long): Pair<String, Boolean> {
        val rem = expiresAtSec - nowSec
        if (rem <= 0L) return "即将过期" to true
        val expiringSoon = rem < 15L * 60L
        val days = rem / 86400L
        val hours = (rem % 86400L) / 3600L
        val mins = (rem % 3600L) / 60L
        val label = when {
            days > 0L -> "剩余 ${days}天 ${hours}小时 到期"
            hours > 0L -> "剩余 ${hours}h ${mins}m 到期"
            mins > 0L -> "剩余 ${mins} 分钟 到期"
            else -> "不足 1 分钟 到期"
        }
        return label to expiringSoon
    }

    fun formatIssuedClock(createdAtSec: Long): String {
        if (createdAtSec <= 0L) return ""
        val sdf = SimpleDateFormat("HH:mm", Locale.getDefault())
        return sdf.format(Date(createdAtSec * 1000L))
    }

    fun parseTimestampSec(value: Any?): Long {
        when (value) {
            is Number -> {
                val v = value.toLong()
                return if (v > 10_000_000_000L) v / 1000L else v
            }
            is String -> {
                val s = value.trim()
                if (s.isEmpty()) return 0L
                s.toLongOrNull()?.let { v ->
                    return if (v > 10_000_000_000L) v / 1000L else v
                }
                val m = RFC3339_RE.matchEntire(s) ?: return 0L
                val year = m.groupValues[1].toIntOrNull() ?: return 0L
                val month = m.groupValues[2].toIntOrNull() ?: return 0L
                val day = m.groupValues[3].toIntOrNull() ?: return 0L
                val hour = m.groupValues[4].toIntOrNull() ?: return 0L
                val min = m.groupValues[5].toIntOrNull() ?: return 0L
                val sec = m.groupValues[6].toIntOrNull() ?: return 0L
                val cal = Calendar.getInstance(TimeZone.getTimeZone("UTC"))
                cal.clear()
                cal.set(year, month - 1, day, hour, min, sec)
                var epochSec = cal.timeInMillis / 1000L
                val tz = m.groupValues[7]
                if (!tz.equals("Z", ignoreCase = true)) {
                    val sign = if (m.groupValues[8] == "-") -1 else 1
                    val offH = m.groupValues[9].toIntOrNull() ?: 0
                    val offM = m.groupValues[10].toIntOrNull() ?: 0
                    epochSec -= sign * (offH * 3600L + offM * 60L)
                }
                return epochSec
            }
            else -> return 0L
        }
    }

    fun jsonQuote(s: String): String {
        val sb = StringBuilder(s.length + 2)
        sb.append('"')
        for (ch in s) {
            when (ch) {
                '"' -> sb.append("\\\"")
                '\\' -> sb.append("\\\\")
                '\b' -> sb.append("\\b")
                '\u000C' -> sb.append("\\f")
                '\n' -> sb.append("\\n")
                '\r' -> sb.append("\\r")
                '\t' -> sb.append("\\t")
                else -> if (ch.code < 0x20) {
                    sb.append(String.format(Locale.US, "\\u%04x", ch.code))
                } else {
                    sb.append(ch)
                }
            }
        }
        sb.append('"')
        return sb.toString()
    }

    // --- Minimal Self-Contained Pure-JVM JSON Reader (avoids Android org.json stubs in unit tests) ---

    internal class MiniJsonObj(private val map: Map<String, Any?>) {
        fun raw(key: String): Any? = map[key]
        fun str(key: String): String = (map[key] as? String).orEmpty()
        fun bool(key: String): Boolean? = map[key] as? Boolean
        fun long(key: String): Long = (map[key] as? Number)?.toLong() ?: 0L
        fun stringList(key: String): List<String> =
            (map[key] as? List<*>)?.mapNotNull { it as? String } ?: emptyList()

        @Suppress("UNCHECKED_CAST")
        fun objectList(key: String): List<MiniJsonObj> =
            (map[key] as? List<*>)?.mapNotNull {
                (it as? Map<String, Any?>)?.let { m -> MiniJsonObj(m) }
            } ?: emptyList()
    }

    internal fun parseJsonObject(raw: String): MiniJsonObj? {
        if (raw.isBlank() || raw.length > 512 * 1024) return null
        val p = MiniJsonParser(raw)
        val v = runCatching { p.parseRootObject() }.getOrNull() ?: return null
        return MiniJsonObj(v)
    }

    private class MiniJsonParser(private val s: String) {
        private var pos = 0
        private var depth = 0

        fun parseRootObject(): Map<String, Any?> {
            val v = parseValue()
            skipWs()
            if (pos != s.length) throw IllegalArgumentException("trailing garbage")
            @Suppress("UNCHECKED_CAST")
            return v as? Map<String, Any?> ?: throw IllegalArgumentException("root not object")
        }

        private fun skipWs() {
            while (pos < s.length) {
                when (s[pos]) {
                    ' ', '\t', '\n', '\r' -> pos++
                    else -> return
                }
            }
        }

        fun parseValue(): Any? {
            skipWs()
            if (pos >= s.length) throw IllegalArgumentException("EOF")
            if (++depth > 32) throw IllegalArgumentException("JSON too deep")
            val res = when (s[pos]) {
                '{' -> parseObject()
                '[' -> parseArray()
                '"' -> parseString()
                't' -> expectLiteral("true", true)
                'f' -> expectLiteral("false", false)
                'n' -> expectLiteral("null", null)
                else -> parseNumber()
            }
            depth--
            return res
        }

        private fun expectLiteral(lit: String, value: Any?): Any? {
            if (!s.startsWith(lit, pos)) throw IllegalArgumentException("bad literal")
            pos += lit.length
            return value
        }

        private fun parseObject(): Map<String, Any?> {
            pos++ // '{'
            val map = LinkedHashMap<String, Any?>()
            skipWs()
            if (pos < s.length && s[pos] == '}') {
                pos++
                return map
            }
            while (true) {
                skipWs()
                if (pos >= s.length || s[pos] != '"') throw IllegalArgumentException("expected key")
                val k = parseString()
                skipWs()
                if (pos >= s.length || s[pos] != ':') throw IllegalArgumentException("expected ':'")
                pos++
                val v = parseValue()
                map[k] = v
                skipWs()
                if (pos >= s.length) throw IllegalArgumentException("unclosed object")
                when (s[pos]) {
                    ',' -> pos++
                    '}' -> {
                        pos++
                        return map
                    }
                    else -> throw IllegalArgumentException("expected ',' or '}'")
                }
            }
        }

        private fun parseArray(): List<Any?> {
            pos++ // '['
            val list = ArrayList<Any?>()
            skipWs()
            if (pos < s.length && s[pos] == ']') {
                pos++
                return list
            }
            while (true) {
                list.add(parseValue())
                skipWs()
                if (pos >= s.length) throw IllegalArgumentException("unclosed array")
                when (s[pos]) {
                    ',' -> pos++
                    ']' -> {
                        pos++
                        return list
                    }
                    else -> throw IllegalArgumentException("expected ',' or ']'")
                }
            }
        }

        private fun parseString(): String {
            pos++ // '"'
            val sb = StringBuilder()
            while (pos < s.length) {
                val ch = s[pos++]
                when (ch) {
                    '"' -> return sb.toString()
                    '\\' -> {
                        if (pos >= s.length) throw IllegalArgumentException("unterminated escape")
                        when (val esc = s[pos++]) {
                            '"' -> sb.append('"')
                            '\\' -> sb.append('\\')
                            '/' -> sb.append('/')
                            'b' -> sb.append('\b')
                            'f' -> sb.append('\u000C')
                            'n' -> sb.append('\n')
                            'r' -> sb.append('\r')
                            't' -> sb.append('\t')
                            'u' -> {
                                if (pos + 4 > s.length) throw IllegalArgumentException("bad unicode escape")
                                val hex = s.substring(pos, pos + 4)
                                sb.append(hex.toInt(16).toChar())
                                pos += 4
                            }
                            else -> sb.append(esc)
                        }
                    }
                    else -> sb.append(ch)
                }
            }
            throw IllegalArgumentException("unterminated string")
        }

        private fun parseNumber(): Number {
            val start = pos
            if (pos < s.length && s[pos] == '-') pos++
            while (pos < s.length && s[pos] in '0'..'9') pos++
            var isFloat = false
            if (pos < s.length && s[pos] == '.') {
                isFloat = true
                pos++
                while (pos < s.length && s[pos] in '0'..'9') pos++
            }
            if (pos < s.length && (s[pos] == 'e' || s[pos] == 'E')) {
                isFloat = true
                pos++
                if (pos < s.length && (s[pos] == '+' || s[pos] == '-')) pos++
                while (pos < s.length && s[pos] in '0'..'9') pos++
            }
            val token = s.substring(start, pos)
            return if (isFloat) token.toDouble() else (token.toLongOrNull() ?: token.toDouble())
        }
    }
}

// ============================================================================
// Android BottomSheet UI Helpers (Strictly aligned with @UI spec §1, §4, §5)
// ============================================================================

object WebLoginSheetHelper {

    private val ioExecutor = Executors.newCachedThreadPool { r ->
        Thread(r, "web-login-io").apply { isDaemon = true }
    }

    private fun isActivityAlive(activity: Activity): Boolean =
        !activity.isFinishing && !activity.isDestroyed

    private fun safeShowDialog(activity: Activity, sheet: BottomSheetDialog) {
        if (!isActivityAlive(activity)) return
        ThemeHelper.safeShowSheet(activity, sheet)
    }

    fun isWebLoginQrUri(raw: String?): Boolean = WebLoginLogic.isWebLoginQrUri(raw)

    /**
     * Unified entry point for QR scanner callback (`MainActivity.qrScanLauncher`).
     * Returns `true` if the scanned payload was a `iflyterm://web-login` URI (handled here,
     * either blocked by whitelist with zero packets or opening the confirm sheet).
     */
    fun handleScannedWebLoginQr(
        activity: Activity,
        rawQr: String,
        onRescan: (() -> Unit)? = null,
        extraWebGatewayUrls: Map<String, String> = emptyMap()
    ): Boolean {
        if (!WebLoginLogic.isWebLoginQrUri(rawQr)) return false
        if (!isActivityAlive(activity)) return true
        val parsed = WebLoginLogic.parseWebLoginQrUri(rawQr)
        if (parsed == null) {
            ThemeHelper.showConfirmSheet(
                context = activity,
                title = "无效的网页登录二维码",
                message = "二维码参数不完整或已损坏，请在电脑网页端刷新二维码后重新扫描。",
                positiveText = if (onRescan != null) "重新扫码" else "我知道了",
                negativeText = if (onRescan != null) "取消" else null,
                onPositive = { onRescan?.invoke() }
            )
            return true
        }

        val hosts = HostStore.listHosts()
        val activeHostId = HostStore.getActiveHostId()
        val validation = WebLoginLogic.validateGatewayWhitelist(
            qr = parsed,
            hosts = hosts,
            activeHostId = activeHostId,
            extraWebGatewayUrls = extraWebGatewayUrls
        )
        if (!validation.allowed) {
            // Zero-packet anti-phishing hard block (§4.1)
            DiagLogStore.log("WebLogin", "blocked untrusted web gateway host=${parsed.gatewayHost}")
            if (isActivityAlive(activity)) {
                ThemeHelper.showConfirmSheet(
                    context = activity,
                    title = "已拦截未知网页登录网关",
                    message = "二维码指向未受信任的域名 ${parsed.gatewayHost}，为防止账号凭证泄露，已拒绝发送任何信息。如为自建中转，请先在对应主机设置中配置自建网页域名。",
                    positiveText = "我知道了",
                    negativeText = null,
                    isDangerous = true,
                    onPositive = {}
                )
            }
            return true
        }

        showWebLoginConfirmSheet(
            activity = activity,
            qr = parsed,
            whitelistResult = validation,
            onRescan = onRescan
        )
        return true
    }

    /**
     * Step 1 (/scan) -> Step 2 (confirm host + mode + bottom 3-choose-1 confirm code) ->
     * Step 3A (PC /grant reusing active tunnel) -> Step 3B (gateway /approve + auto rollback on failure).
     */
    fun showWebLoginConfirmSheet(
        activity: Activity,
        qr: ParsedWebLoginQr,
        whitelistResult: GatewayWhitelistResult? = null,
        onRescan: (() -> Unit)? = null,
        extraWebGatewayUrls: Map<String, String> = emptyMap()
    ): BottomSheetDialog {
        val app = activity.applicationContext as AgyChatApp
        val dp = activity.resources.displayMetrics.density
        val mainHandler = Handler(Looper.getMainLooper())
        val disposed = AtomicBoolean(false)
        val inFlight = AtomicBoolean(false)
        val scanRejectedOrApproved = AtomicBoolean(false)

        val validation = whitelistResult ?: WebLoginLogic.validateGatewayWhitelist(
            qr = qr,
            hosts = HostStore.listHosts(),
            activeHostId = app.getActiveHostId(),
            extraWebGatewayUrls = extraWebGatewayUrls
        )
        val activeHostId = app.getActiveHostId()
        val stateDir = app.getRelayStateDir().absolutePath

        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        configureNonDraggableExpandedSheet(sheet)

        var countdownRunnable: Runnable? = null
        fun stopCountdown() {
            countdownRunnable?.let { mainHandler.removeCallbacks(it) }
            countdownRunnable = null
        }

        val lifecycleOwner = findLifecycleOwner(activity)
        val lifecycleObserver = object : DefaultLifecycleObserver {
            override fun onDestroy(owner: LifecycleOwner) {
                disposed.set(true)
                stopCountdown()
                if (sheet.isShowing) runCatching { sheet.dismiss() }
            }
        }
        lifecycleOwner?.lifecycle?.addObserver(lifecycleObserver)
        sheet.setOnDismissListener {
            disposed.set(true)
            stopCountdown()
            lifecycleOwner?.lifecycle?.removeObserver(lifecycleObserver)
        }

        // --- Header row: Title + official/self-hosted gateway badge + 48x48dp close button ---
        val headerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, (10 * dp).toInt())
        }
        val titleCol = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }
        titleCol.addView(TextView(activity).apply {
            text = "授权电脑网页登录"
            textSize = 17.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        })
        val gwRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (3 * dp).toInt(), 0, 0)
        }
        val gwBadgeColor = ContextCompat.getColor(
            activity,
            if (qr.isOfficialGateway) R.color.status_green_text else R.color.accent_blue_text
        )
        gwRow.addView(
            ImageView(activity).apply {
                setImageResource(R.drawable.ic_fed_shield)
                imageTintList = ColorStateList.valueOf(gwBadgeColor)
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            },
            LinearLayout.LayoutParams((14 * dp).toInt(), (14 * dp).toInt()).apply {
                marginEnd = (5 * dp).toInt()
            }
        )
        gwRow.addView(TextView(activity).apply {
            text = if (qr.isOfficialGateway) "官方网关 · ${qr.gatewayHost}" else "自建网关 · ${qr.gatewayHost}"
            textSize = 12f
            setTextColor(gwBadgeColor)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        })
        titleCol.addView(gwRow)
        headerRow.addView(titleCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

        val closeBtn = ImageButton(activity).apply {
            setImageResource(R.drawable.ic_clear_search)
            imageTintList = ContextCompat.getColorStateList(activity, R.color.icon_secondary)
            background = createRoundMaskRipple(activity, dp, 24f, Color.TRANSPARENT)
            contentDescription = "取消并关闭网页登录确认"
            minimumWidth = (48 * dp).toInt()
            minimumHeight = (48 * dp).toInt()
            setOnClickListener {
                if (!inFlight.get()) sheet.dismiss()
            }
        }
        headerRow.addView(closeBtn, LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()))
        root.addView(headerRow)

        val bodyHost = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }
        val maxBodyH = (activity.resources.displayMetrics.heightPixels * 0.72f).toInt()
        val scroll = MaxHeightScrollView(activity, maxBodyH).apply {
            isVerticalScrollBarEnabled = true
            addView(bodyHost)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        ThemeHelper.applyBottomSheetInsets(root, root.paddingBottom, scrollView = scroll)

        fun showErrorResultView(title: String, detail: String, allowRescan: Boolean = true) {
            stopCountdown()
            closeBtn.isEnabled = true
            closeBtn.alpha = 1f
            sheet.setCancelable(true)
            sheet.setCanceledOnTouchOutside(true)
            bodyHost.removeAllViews()
            val card = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = createRoundedBox(
                    ContextCompat.getColor(activity, R.color.bg_state_bar_error),
                    ContextCompat.getColor(activity, R.color.border_state_bar_error),
                    12f * dp,
                    dp
                )
                setPadding((14 * dp).toInt(), (14 * dp).toInt(), (14 * dp).toInt(), (14 * dp).toInt())
            }
            card.addView(TextView(activity).apply {
                text = title
                textSize = 14.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.danger_text))
            })
            card.addView(TextView(activity).apply {
                text = detail
                textSize = 13f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setLineSpacing(0f, 1.3f)
                setPadding(0, (6 * dp).toInt(), 0, 0)
            })
            bodyHost.addView(card, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

            val btnRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                setPadding(0, (14 * dp).toInt(), 0, 0)
            }
            if (allowRescan && onRescan != null) {
                val rescanBtn = createCoreButton(activity, dp, "重新扫码", primary = true) {
                    sheet.dismiss()
                    onRescan.invoke()
                }
                val dismissBtn = createCoreButton(activity, dp, "关闭", primary = false) {
                    sheet.dismiss()
                }
                btnRow.addView(dismissBtn, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = (10 * dp).toInt()
                })
                btnRow.addView(rescanBtn, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.4f))
            } else {
                val dismissBtn = createCoreButton(activity, dp, "关闭", primary = true) {
                    sheet.dismiss()
                }
                btnRow.addView(dismissBtn, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            }
            bodyHost.addView(btnRow)
        }

        // Defense-in-depth anti-phishing whitelist guard even if caller invokes showWebLoginConfirmSheet directly
        if (!validation.allowed) {
            DiagLogStore.log("WebLogin", "defense-in-depth blocked untrusted web gateway host=${qr.gatewayHost}")
            showErrorResultView(
                title = "已拦截未知网页登录网关",
                detail = "二维码指向未受信任的域名 ${qr.gatewayHost}，为防止账号凭证泄露，已拒绝发送任何信息。如为自建中转，请先在对应主机设置中配置自建网页域名。",
                allowRescan = false
            )
            sheet.setContentView(root)
            safeShowDialog(activity, sheet)
            return sheet
        }

        // Handle 0 matching hosts upfront (Spec §4.2: 0 matching hosts shows empty state without 3-code buttons)
        val matchingHosts = validation.matchingHosts
        if (matchingHosts.isEmpty()) {
            val emptyCard = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = createRoundedBox(
                    ContextCompat.getColor(activity, R.color.bg_card_tool),
                    ContextCompat.getColor(activity, R.color.border_subtle),
                    12f * dp,
                    dp
                )
                setPadding((14 * dp).toInt(), (16 * dp).toInt(), (14 * dp).toInt(), (16 * dp).toInt())
            }
            emptyCard.addView(TextView(activity).apply {
                text = "未找到可接入的中转电脑"
                textSize = 14.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            })
            emptyCard.addView(TextView(activity).apply {
                text = "手机端未找到关联此中转网关（${qr.gatewayHost}）的已配对电脑，请先在电脑运行配对并连入同一中转。"
                textSize = 13f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setLineSpacing(0f, 1.32f)
                setPadding(0, (6 * dp).toInt(), 0, 0)
            })
            bodyHost.addView(emptyCard)
            bodyHost.addView(
                createCoreButton(activity, dp, "关闭", primary = false) { sheet.dismiss() },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (14 * dp).toInt()
                }
            )
            sheet.setContentView(root)
            safeShowDialog(activity, sheet)
            return sheet
        }

        // --- Loading View for Step 1 (/scan) ---
        fun showLoadingView(msg: String) {
            bodyHost.removeAllViews()
            val wrap = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                gravity = Gravity.CENTER_HORIZONTAL
                setPadding((12 * dp).toInt(), (24 * dp).toInt(), (12 * dp).toInt(), (16 * dp).toInt())
            }
            wrap.addView(ProgressBar(activity), LinearLayout.LayoutParams((36 * dp).toInt(), (36 * dp).toInt()))
            wrap.addView(TextView(activity).apply {
                text = msg
                textSize = 13.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                gravity = Gravity.CENTER
                setPadding(0, (12 * dp).toInt(), 0, (16 * dp).toInt())
            })
            wrap.addView(
                createCoreButton(activity, dp, "取消", primary = false) {
                    if (!inFlight.get()) sheet.dismiss()
                },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
            bodyHost.addView(wrap)
        }

        fun renderReadyConfirmView(scanResp: WebLoginScanResponse, gwTokenForScan: String) {
            bodyHost.removeAllViews()
            var selectedHost: HostProfile = matchingHosts.first()
            var selectedPreset: WebLoginModePreset = WebLoginModePreset.TEMP_2H
            var trustSubDuration: WebLoginModePreset = WebLoginModePreset.TRUST_24H
            var isExpired = false

            // 1. Source info card + live countdown driven strictly by /scan expires_at (C1)
            val sourceCard = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = createRoundedBox(
                    ContextCompat.getColor(activity, R.color.bg_card_tool),
                    ContextCompat.getColor(activity, R.color.border_subtle),
                    12f * dp,
                    dp
                )
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            }
            val srcTopRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            srcTopRow.addView(
                TextView(activity).apply {
                    text = "登录来源：${scanResp.ua}"
                    textSize = 13f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                },
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = (8 * dp).toInt()
                }
            )
            val countdownTv = TextView(activity).apply {
                textSize = 12f
                setTypeface(typeface, Typeface.BOLD)
                fontFeatureSettings = "tnum"
                setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
            }
            srcTopRow.addView(countdownTv)
            sourceCard.addView(srcTopRow)

            val ipSummary = buildString {
                append("来源 IP：")
                append(scanResp.ipMasked.ifBlank { "已脱敏" })
                if (scanResp.region.isNotBlank()) {
                    append(" · ").append(scanResp.region)
                }
                append("（仅展示脱敏段）")
            }
            sourceCard.addView(TextView(activity).apply {
                text = ipSummary
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                maxLines = 2
                ellipsize = TextUtils.TruncateAt.END
                setPadding(0, (4 * dp).toInt(), 0, 0)
            })
            bodyHost.addView(sourceCard, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

            // 2. Target computer selector (filtered by same relay instance)
            bodyHost.addView(createSectionTitle(activity, dp, "接入目标电脑（已按此网关自动过滤）"))
            val hostOptionViews = ArrayList<Pair<HostProfile, LinearLayout>>()
            val hostListBox = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }

            fun refreshHostSelectionUi() {
                for ((h, cardView) in hostOptionViews) {
                    val sel = h.id == selectedHost.id
                    cardView.setBackgroundResource(
                        if (sel) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple
                    )
                    cardView.findViewWithTag<View>("host_check")?.visibility = if (sel) View.VISIBLE else View.INVISIBLE
                }
            }

            matchingHosts.forEachIndexed { idx, host ->
                val isActive = host.id == activeHostId
                val rowCard = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    minimumHeight = (52 * dp).toInt()
                    setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
                    isClickable = matchingHosts.size > 1
                    isFocusable = matchingHosts.size > 1
                    setOnClickListener {
                        if (inFlight.get() || isExpired) return@setOnClickListener
                        selectedHost = host
                        refreshHostSelectionUi()
                    }
                }
                rowCard.addView(
                    ImageView(activity).apply {
                        setImageResource(R.drawable.ic_host_pc)
                        imageTintList = ContextCompat.getColorStateList(activity, R.color.icon_primary)
                        importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                    },
                    LinearLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt()).apply {
                        marginEnd = (10 * dp).toInt()
                    }
                )
                val infoCol = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
                val nameLine = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                nameLine.addView(
                    TextView(activity).apply {
                        text = host.name
                        textSize = 14f
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                        maxLines = 1
                        ellipsize = TextUtils.TruncateAt.END
                    },
                    LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                        marginEnd = (6 * dp).toInt()
                    }
                )
                nameLine.addView(createMicroPill(
                    activity,
                    dp,
                    host.osBadge(),
                    ContextCompat.getColor(activity, R.color.text_secondary),
                    ContextCompat.getColor(activity, R.color.bg_badge),
                    Color.TRANSPARENT
                ))
                infoCol.addView(nameLine)
                if (isActive) {
                    infoCol.addView(TextView(activity).apply {
                        text = "当前连接 · 复用隧道"
                        textSize = 11.5f
                        setTextColor(ContextCompat.getColor(activity, R.color.status_green_text))
                        setPadding(0, (2 * dp).toInt(), 0, 0)
                    })
                }
                rowCard.addView(infoCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                rowCard.addView(
                    ImageView(activity).apply {
                        tag = "host_check"
                        setImageResource(R.drawable.ic_check)
                        imageTintList = ContextCompat.getColorStateList(activity, R.color.accent_blue_text)
                        importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                    },
                    LinearLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt())
                )
                hostOptionViews.add(host to rowCard)
                hostListBox.addView(
                    rowCard,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        if (idx > 0) topMargin = (8 * dp).toInt()
                    }
                )
            }
            refreshHostSelectionUi()

            if (matchingHosts.size > 2) {
                val hostScroll = MaxHeightScrollView(activity, (160 * dp).toInt()).apply {
                    isVerticalScrollBarEnabled = true
                    addView(hostListBox)
                }
                bodyHost.addView(hostScroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            } else {
                bodyHost.addView(hostListBox, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            }

            // 3. Login mode & duration (default TEMP_2H; TRUST expands 44dp [24小时] / [7天] pills)
            val isDark = ThemeHelper.isNightMode(activity)
            bodyHost.addView(createSectionTitle(activity, dp, "登录模式与有效期"))

            val tempRadioDot = TextView(activity)
            val trustRadioDot = TextView(activity)
            val trustDurationRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                setPadding((12 * dp).toInt(), 0, (12 * dp).toInt(), (10 * dp).toInt())
                visibility = View.GONE
            }
            val pill24h = createDurationPill(activity, dp, "24 小时")
            val pill7d = createDurationPill(activity, dp, "7 天")
            trustDurationRow.addView(pill24h, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (8 * dp).toInt()
            })
            trustDurationRow.addView(pill7d, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

            val tempCard = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                minimumHeight = (54 * dp).toInt()
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                isClickable = true
                isFocusable = true
            }
            val tempTop = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            tempRadioDot.apply {
                textSize = 14f
                setPadding(0, 0, (8 * dp).toInt(), 0)
            }
            tempTop.addView(tempRadioDot)
            tempTop.addView(TextView(activity).apply {
                text = "临时 / 公用电脑（推荐）"
                textSize = 13.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            })
            val tempSubTv = TextView(activity).apply {
                text = "2 小时有效 · 无操作 30 分钟自动登出 · 关闭浏览器即清"
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setPadding((22 * dp).toInt(), (3 * dp).toInt(), 0, 0)
            }
            tempCard.addView(tempTop)
            tempCard.addView(tempSubTv)

            // Non-clickable outer frame to avoid nested clickables with pill24h / pill7d (P1-N4)
            val trustCard = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                isClickable = false
                isFocusable = false
            }
            val trustHeaderBtn = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                minimumHeight = (52 * dp).toInt()
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                background = createRoundMaskRipple(activity, dp, 10f, Color.TRANSPARENT)
                isClickable = true
                isFocusable = true
            }
            val trustTop = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            trustRadioDot.apply {
                textSize = 14f
                setPadding(0, 0, (8 * dp).toInt(), 0)
            }
            trustTop.addView(trustRadioDot)
            trustTop.addView(TextView(activity).apply {
                text = "信任的个人电脑"
                textSize = 13.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            })
            val trustSubTv = TextView(activity).apply {
                text = "适合家用自有电脑 · 无操作 2 小时自动登出"
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setPadding((22 * dp).toInt(), (3 * dp).toInt(), 0, 0)
            }
            trustHeaderBtn.addView(trustTop)
            trustHeaderBtn.addView(trustSubTv)
            trustCard.addView(trustHeaderBtn, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            trustCard.addView(trustDurationRow, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

            fun refreshModeUi() {
                val isTemp = selectedPreset == WebLoginModePreset.TEMP_2H
                val activeAccent = ContextCompat.getColor(activity, R.color.accent_blue_text)
                val muted = ContextCompat.getColor(activity, R.color.text_muted)
                val defaultSubColor = ContextCompat.getColor(activity, R.color.text_secondary)
                val darkSelectedSubColor = Color.parseColor("#CBD5E1")
                tempRadioDot.text = if (isTemp) "◉\uFE0E" else "○\uFE0E"
                tempRadioDot.setTextColor(if (isTemp) activeAccent else muted)
                trustRadioDot.text = if (!isTemp) "◉\uFE0E" else "○\uFE0E"
                trustRadioDot.setTextColor(if (!isTemp) activeAccent else muted)
                tempCard.setBackgroundResource(if (isTemp) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
                trustCard.setBackgroundResource(if (!isTemp) R.drawable.bg_option_selected else R.drawable.bg_option_normal)
                tempSubTv.setTextColor(if (isDark && isTemp) darkSelectedSubColor else defaultSubColor)
                trustSubTv.setTextColor(if (isDark && !isTemp) darkSelectedSubColor else defaultSubColor)
                trustDurationRow.visibility = if (isTemp) View.GONE else View.VISIBLE

                styleDurationPill(activity, dp, pill24h, trustSubDuration == WebLoginModePreset.TRUST_24H)
                styleDurationPill(activity, dp, pill7d, trustSubDuration == WebLoginModePreset.TRUST_7D)
            }

            tempCard.setOnClickListener {
                if (inFlight.get() || isExpired) return@setOnClickListener
                selectedPreset = WebLoginModePreset.TEMP_2H
                refreshModeUi()
            }
            trustHeaderBtn.setOnClickListener {
                if (inFlight.get() || isExpired) return@setOnClickListener
                selectedPreset = trustSubDuration
                refreshModeUi()
            }
            pill24h.setOnClickListener {
                if (inFlight.get() || isExpired) return@setOnClickListener
                trustSubDuration = WebLoginModePreset.TRUST_24H
                selectedPreset = trustSubDuration
                refreshModeUi()
            }
            pill7d.setOnClickListener {
                if (inFlight.get() || isExpired) return@setOnClickListener
                trustSubDuration = WebLoginModePreset.TRUST_7D
                selectedPreset = trustSubDuration
                refreshModeUi()
            }
            refreshModeUi()

            bodyHost.addView(tempCard, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            bodyHost.addView(trustCard, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (8 * dp).toInt()
            })

            // 4. Amber anti-phishing warning bar (§1.1 & §4.2)
            val warnBg = if (isDark) Color.argb(41, 245, 158, 11) else Color.parseColor("#FFFBEB")
            val warnBorder = ContextCompat.getColor(activity, R.color.border_state_bar_review)
            val warnFg = if (isDark) Color.parseColor("#FBBF24") else Color.parseColor("#92400E")

            val warnCard = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.TOP
                background = createRoundedBox(warnBg, warnBorder, 12f * dp, dp)
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            }
            warnCard.addView(
                ImageView(activity).apply {
                    setImageResource(R.drawable.ic_fed_warn)
                    imageTintList = ColorStateList.valueOf(warnFg)
                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                },
                LinearLayout.LayoutParams((16 * dp).toInt(), (16 * dp).toInt()).apply {
                    marginEnd = (8 * dp).toInt()
                    topMargin = (2 * dp).toInt()
                }
            )
            val warnTextCol = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
            val warnTitleTv = TextView(activity).apply {
                text = "核对电脑网页屏幕上的 2 位数字后点选下方一致按钮"
                textSize = 12.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(warnFg)
            }
            val warnSubTv = TextView(activity).apply {
                text = "请勿替他人代扫 · 选错 1 次本次二维码将立即作废"
                textSize = 11.5f
                setTextColor(warnFg)
                setPadding(0, (2 * dp).toInt(), 0, 0)
            }
            warnTextCol.addView(warnTitleTv)
            warnTextCol.addView(warnSubTv)
            warnCard.addView(warnTextCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            bodyHost.addView(warnCard, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (12 * dp).toInt()
            })

            // Live status line (visible during in-flight / rollback compensation)
            val statusBannerTv = TextView(activity).apply {
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                gravity = Gravity.CENTER
                setPadding(0, (8 * dp).toInt(), 0, 0)
                visibility = View.GONE
            }
            bodyHost.addView(statusBannerTv)

            // 5. Bottom 3-choose-1 Confirm Code Buttons (C3: NO default pre-selection, 56dp height, 12dp gap, 22sp mono bold)
            val codeRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                setPadding(0, (12 * dp).toInt(), 0, 0)
            }
            val codeButtons = ArrayList<Triple<LinearLayout, TextView, ProgressBar>>(3)
            val rejectBtn = createCoreButton(activity, dp, "拒绝此次登录", primary = false) {}

            fun setAllInteractiveControlsEnabled(enabled: Boolean, activeCodeBtn: LinearLayout? = null) {
                closeBtn.isEnabled = enabled
                closeBtn.alpha = if (enabled) 1f else 0.4f
                tempCard.isEnabled = enabled
                tempCard.alpha = if (enabled) 1f else 0.55f
                trustHeaderBtn.isEnabled = enabled
                trustCard.alpha = if (enabled) 1f else 0.55f
                pill24h.isEnabled = enabled
                pill7d.isEnabled = enabled
                for ((_, hv) in hostOptionViews) {
                    hv.isEnabled = enabled
                    hv.alpha = if (enabled) 1f else 0.55f
                }
                rejectBtn.isEnabled = enabled
                rejectBtn.alpha = if (enabled) 1f else 0.45f
                for ((btn, tv, spinner) in codeButtons) {
                    btn.isEnabled = enabled
                    if (btn === activeCodeBtn) {
                        btn.alpha = 1f
                        btn.background = createRoundedBox(
                            Color.parseColor("#2563EB"),
                            Color.parseColor("#2563EB"),
                            12f * dp,
                            dp
                        )
                        spinner.visibility = View.VISIBLE
                        tv.setTextColor(Color.WHITE)
                        tv.textSize = 13.5f
                        tv.text = "授权中…"
                    } else {
                        spinner.visibility = View.GONE
                        btn.alpha = if (enabled) 1f else 0.45f
                    }
                }
            }

            scanResp.confirmChoices.forEachIndexed { idx, code ->
                val btnBg = if (isDark) Color.parseColor("#151D2A") else Color.parseColor("#F1F5F9")
                val btnFg = if (isDark) Color.parseColor("#F0F4F8") else Color.parseColor("#0F172A")
                val btnStroke = ContextCompat.getColor(activity, R.color.border_subtle)
                val spinner = ProgressBar(activity, null, android.R.attr.progressBarStyleSmall).apply {
                    isIndeterminate = true
                    indeterminateTintList = ColorStateList.valueOf(Color.WHITE)
                    visibility = View.GONE
                }
                val codeTv = TextView(activity).apply {
                    text = code
                    textSize = 22f
                    typeface = Typeface.create(Typeface.MONOSPACE, Typeface.BOLD)
                    fontFeatureSettings = "tnum"
                    setTextColor(btnFg)
                    gravity = Gravity.CENTER
                }
                val codeBtn = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER
                    minimumHeight = (56 * dp).toInt()
                    isClickable = true
                    isFocusable = true
                    contentDescription = "选择核对码 $code 并立即授权网页登录"
                    background = createRoundMaskRipple(activity, dp, 12f, btnBg, btnStroke)
                    addView(
                        spinner,
                        LinearLayout.LayoutParams((16 * dp).toInt(), (16 * dp).toInt()).apply {
                            marginEnd = (6 * dp).toInt()
                        }
                    )
                    addView(codeTv, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
                }
                codeBtn.setOnClickListener {
                    if (inFlight.get() || isExpired) return@setOnClickListener
                    val nowSec = System.currentTimeMillis() / 1000L
                    if (nowSec >= scanResp.expiresAt) {
                        isExpired = true
                        showErrorResultView("二维码已过期", "本次一次性二维码已过期，请在电脑网页刷新后重新扫码。")
                        return@setOnClickListener
                    }

                    val targetHost = selectedHost
                    val targetPreset = selectedPreset
                    val hostToken = HostStore.resolveEffectiveRelayToken(targetHost, stateDir)
                    val gwToken = WebLoginLogic.resolveGatewayToken(
                        qr = qr,
                        preferredHost = targetHost,
                        matchingHosts = matchingHosts,
                        tokenForHost = { HostStore.resolveEffectiveRelayToken(it, stateDir) },
                        primaryOfficialPassport = { RelayAccountStore.getPrimaryAccount()?.passport.orEmpty() }
                    )
                    if (hostToken.isBlank() || gwToken.isBlank()) {
                        showErrorResultView("缺少中转凭据", "未找到该主机有效的中转通行证或令牌，请先在中转账号中登录或检查主机配置。")
                        return@setOnClickListener
                    }

                    inFlight.set(true)
                    stopCountdown()
                    sheet.setCancelable(false)
                    sheet.setCanceledOnTouchOutside(false)
                    setAllInteractiveControlsEnabled(false, activeCodeBtn = codeBtn)
                    statusBannerTv.text = "正在通过端到端加密通道授权「${targetHost.name}」…"
                    statusBannerTv.visibility = View.VISIBLE

                    // Active host reuses existing P2P/Relay tunnel via activeEpoch; inactive host uses one-shot (-1L)
                    val activeEpochArg = if (targetHost.id == app.getActiveHostId()) app.currentHostEpoch() else -1L

                    ioExecutor.execute {
                        val flowResult = try {
                            WebLoginLogic.executeApproveWithRollback(
                                qr = qr,
                                host = targetHost,
                                preset = targetPreset,
                                selectedCode = code,
                                scanResp = scanResp,
                                grantPc = { bodyJson ->
                                    TsnetBridge.webGrantPC(
                                        stateDir = stateDir,
                                        relayUrl = targetHost.relayUrl,
                                        nodeId = targetHost.relayNodeId,
                                        pcFp = targetHost.relayPcFp,
                                        relayToken = hostToken,
                                        bodyJson = bodyJson,
                                        activeEpoch = activeEpochArg
                                    )
                                },
                                approveGateway = { bodyJson ->
                                    TsnetBridge.webGatewayPost(
                                        gatewayBaseUrl = qr.gatewayBaseUrl,
                                        path = WebLoginLogic.PATH_LOGIN_APPROVE,
                                        bodyJson = bodyJson,
                                        relayToken = gwToken
                                    )
                                },
                                revokePc = { bodyJson ->
                                    TsnetBridge.webPCRequest(
                                        stateDir = stateDir,
                                        relayUrl = targetHost.relayUrl,
                                        nodeId = targetHost.relayNodeId,
                                        pcFp = targetHost.relayPcFp,
                                        relayToken = hostToken,
                                        method = "POST",
                                        path = WebLoginLogic.PATH_PC_REVOKE,
                                        bodyJson = bodyJson,
                                        activeEpoch = activeEpochArg
                                    )
                                },
                                onCompensatingRollback = {
                                    mainHandler.post {
                                        if (!disposed.get() && isActivityAlive(activity) && sheet.isShowing) {
                                            statusBannerTv.setTextColor(ContextCompat.getColor(activity, R.color.status_amber_text))
                                            statusBannerTv.text = "核对失败，正在自动撤销电脑端临时授权…"
                                        }
                                    }
                                }
                            )
                        } catch (t: Throwable) {
                            ApproveFlowResult(
                                ok = false,
                                code = "unexpected_error",
                                userMessage = t.message?.takeIf { it.isNotBlank() } ?: "授权过程发生异常，请重试"
                            )
                        }

                        mainHandler.post {
                            inFlight.set(false)
                            if (disposed.get() || !isActivityAlive(activity) || !sheet.isShowing) return@post
                            sheet.setCancelable(true)
                            sheet.setCanceledOnTouchOutside(true)
                            if (flowResult.ok) {
                                scanRejectedOrApproved.set(true)
                                sheet.dismiss()
                                Toast.makeText(
                                    activity,
                                    "已授权网页登录「${flowResult.pcName}」（${targetPreset.shortSummaryLabel}）",
                                    Toast.LENGTH_LONG
                                ).show()
                            } else {
                                showErrorResultView(
                                    title = if (flowResult.code == "invalid_confirm_code") "核对码验证失败" else "网页登录授权失败",
                                    detail = flowResult.userMessage,
                                    allowRescan = true
                                )
                            }
                        }
                    }
                }
                codeButtons.add(Triple(codeBtn, codeTv, spinner))
                codeRow.addView(
                    codeBtn,
                    LinearLayout.LayoutParams(0, (56 * dp).toInt(), 1f).apply {
                        if (idx > 0) marginStart = (12 * dp).toInt()
                    }
                )
            }
            bodyHost.addView(codeRow, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

            // 6. Reject button (48dp)
            rejectBtn.setOnClickListener {
                if (inFlight.get()) return@setOnClickListener
                inFlight.set(true)
                stopCountdown()
                sheet.setCancelable(false)
                sheet.setCanceledOnTouchOutside(false)
                setAllInteractiveControlsEnabled(false)
                statusBannerTv.text = "正在拒绝此次登录请求…"
                statusBannerTv.visibility = View.VISIBLE
                ioExecutor.execute {
                    runCatching {
                        TsnetBridge.webGatewayPost(
                            gatewayBaseUrl = qr.gatewayBaseUrl,
                            path = WebLoginLogic.PATH_LOGIN_REJECT,
                            bodyJson = WebLoginLogic.buildRejectRequestJson(qr.loginId),
                            relayToken = gwTokenForScan
                        )
                    }
                    mainHandler.post {
                        inFlight.set(false)
                        scanRejectedOrApproved.set(true)
                        if (disposed.get() || !isActivityAlive(activity) || !sheet.isShowing) return@post
                        sheet.setCancelable(true)
                        sheet.setCanceledOnTouchOutside(true)
                        sheet.dismiss()
                        Toast.makeText(activity, "已拒绝此次网页登录请求", Toast.LENGTH_SHORT).show()
                    }
                }
            }
            bodyHost.addView(
                rejectBtn,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (10 * dp).toInt()
                }
            )

            // Live 1s countdown tick driven by /scan expires_at (C1)
            val tick = object : Runnable {
                override fun run() {
                    if (disposed.get() || !isActivityAlive(activity) || !sheet.isShowing || inFlight.get()) return
                    val rem = scanResp.expiresAt - (System.currentTimeMillis() / 1000L)
                    if (rem <= 0L) {
                        isExpired = true
                        setAllInteractiveControlsEnabled(false)
                        showErrorResultView(
                            title = "二维码已过期",
                            detail = "二维码已过期，请在电脑网页端刷新后重新扫描。",
                            allowRescan = true
                        )
                        return
                    }
                    countdownTv.text = "剩余 ${WebLoginLogic.formatCountdownMmSs(rem)}"
                    countdownTv.setTextColor(
                        ContextCompat.getColor(
                            activity,
                            if (rem <= 20L) R.color.status_amber_text else R.color.accent_blue_text
                        )
                    )
                    mainHandler.postDelayed(this, 1000L)
                }
            }
            countdownRunnable = tick
            tick.run()
        }

        // Start Step 1: /_web/api/login/scan
        val gwToken = WebLoginLogic.resolveGatewayToken(
            qr = qr,
            preferredHost = matchingHosts.firstOrNull(),
            matchingHosts = matchingHosts,
            tokenForHost = { HostStore.resolveEffectiveRelayToken(it, stateDir) },
            primaryOfficialPassport = { RelayAccountStore.getPrimaryAccount()?.passport.orEmpty() }
        )
        if (gwToken.isBlank()) {
            showErrorResultView(
                title = "未登录中转账号",
                detail = if (qr.isOfficialGateway) {
                    "请先在「中转账号」中登录您的官方中转账号，再扫描公网网页登录二维码。"
                } else {
                    "未找到该自建中转主机的访问令牌，请检查主机中转配置。"
                },
                allowRescan = false
            )
            sheet.setContentView(root)
            safeShowDialog(activity, sheet)
            return sheet
        }

        showLoadingView("正在向 ${qr.gatewayHost} 验证二维码…")
        sheet.setContentView(root)
        safeShowDialog(activity, sheet)

        ioExecutor.execute {
            val parsed = try {
                val gwRes = TsnetBridge.webGatewayPost(
                    gatewayBaseUrl = qr.gatewayBaseUrl,
                    path = WebLoginLogic.PATH_LOGIN_SCAN,
                    bodyJson = WebLoginLogic.buildScanRequestJson(qr.loginId),
                    relayToken = gwToken
                )
                WebLoginLogic.parseScanResponse(gwRes, qr.gwFp)
            } catch (t: Throwable) {
                WebLoginScanResponse(
                    ok = false,
                    code = "scan_exception",
                    error = t.message?.takeIf { it.isNotBlank() } ?: "二维码验证异常，请重试"
                )
            }
            mainHandler.post {
                if (disposed.get() || !isActivityAlive(activity) || !sheet.isShowing) return@post
                if (!parsed.ok) {
                    showErrorResultView("二维码验证失败", parsed.error, allowRescan = true)
                } else {
                    renderReadyConfirmView(parsed, gwToken)
                }
            }
        }

        return sheet
    }

    /**
     * "已授权网页会话" management BottomSheet for a single RELAY host (§5.2).
     * Reuses active tunnel for current host, supports skeleton/empty/error states,
     * single-session revoke (44dp touch target via InsetDrawable + padding restoration),
     * and fixed bottom "一键全部下线（N 个会话）" with dangerous confirmation + inFlight lock.
     */
    fun showWebSessionsSheet(
        activity: Activity,
        host: HostProfile,
        onSessionsChanged: ((activeCount: Int) -> Unit)? = null
    ): BottomSheetDialog {
        val app = activity.applicationContext as AgyChatApp
        val dp = activity.resources.displayMetrics.density
        val mainHandler = Handler(Looper.getMainLooper())
        val disposed = AtomicBoolean(false)
        val inFlight = AtomicBoolean(false)
        val stateDir = app.getRelayStateDir().absolutePath

        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        configureNonDraggableExpandedSheet(sheet)

        var skeletonPulseAnim: ObjectAnimator? = null
        fun stopSkeletonPulse() {
            skeletonPulseAnim?.cancel()
            skeletonPulseAnim = null
        }

        val lifecycleOwner = findLifecycleOwner(activity)
        val lifecycleObserver = object : DefaultLifecycleObserver {
            override fun onDestroy(owner: LifecycleOwner) {
                disposed.set(true)
                stopSkeletonPulse()
                if (sheet.isShowing) runCatching { sheet.dismiss() }
            }
        }
        lifecycleOwner?.lifecycle?.addObserver(lifecycleObserver)
        sheet.setOnDismissListener {
            disposed.set(true)
            stopSkeletonPulse()
            lifecycleOwner?.lifecycle?.removeObserver(lifecycleObserver)
        }

        // Top bar with 48x48dp refresh & close buttons
        val headerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, (10 * dp).toInt())
        }
        val titleCol = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        titleCol.addView(TextView(activity).apply {
            text = "已授权网页会话"
            textSize = 17.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
        })
        titleCol.addView(TextView(activity).apply {
            text = "${host.name} · 公网中转登录"
            textSize = 12f
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setPadding(0, (2 * dp).toInt(), 0, 0)
        })
        if (GlobalMoreSheetHelper.willHaveBackParent(activity, "web_sessions")) {
            headerRow.addView(
                ThemeHelper.createHeaderBackButton(activity) {
                    if (!inFlight.get()) GlobalMoreSheetHelper.navigateBack(activity)
                },
                LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                    marginStart = (-10 * dp).toInt()
                    marginEnd = (4 * dp).toInt()
                }
            )
        }
        headerRow.addView(titleCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

        lateinit var loadSessions: () -> Unit

        val refreshBtn = ImageButton(activity).apply {
            setImageResource(R.drawable.ic_refresh)
            imageTintList = ContextCompat.getColorStateList(activity, R.color.icon_primary)
            background = createRoundMaskRipple(activity, dp, 24f, Color.TRANSPARENT)
            contentDescription = "刷新已授权网页会话列表"
            minimumWidth = (48 * dp).toInt()
            minimumHeight = (48 * dp).toInt()
            setOnClickListener {
                if (!inFlight.get()) loadSessions()
            }
        }
        val closeBtn = ImageButton(activity).apply {
            setImageResource(R.drawable.ic_clear_search)
            imageTintList = ContextCompat.getColorStateList(activity, R.color.icon_secondary)
            background = createRoundMaskRipple(activity, dp, 24f, Color.TRANSPARENT)
            contentDescription = "关闭已授权网页会话弹窗"
            minimumWidth = (48 * dp).toInt()
            minimumHeight = (48 * dp).toInt()
            setOnClickListener {
                if (!inFlight.get()) GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
            }
        }
        headerRow.addView(refreshBtn, LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()))
        headerRow.addView(closeBtn, LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()))
        root.addView(headerRow)

        val listContainer = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        val maxListH = (activity.resources.displayMetrics.heightPixels * 0.64f).toInt()
        val scroll = MaxHeightScrollView(activity, maxListH).apply {
            isVerticalScrollBarEnabled = true
            addView(listContainer)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        // Fixed bottom "一键全部下线（N 个会话）" bar
        val revokeAllBtn = createCoreButton(activity, dp, "", primary = true, dangerous = true) {}
        revokeAllBtn.visibility = View.GONE
        root.addView(
            revokeAllBtn,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (12 * dp).toInt()
            }
        )
        ThemeHelper.applyBottomSheetInsets(root, root.paddingBottom, scrollView = scroll)

        val currentSessions = mutableListOf<WebSessionItem>()
        val dismissLocked = AtomicBoolean(false)

        fun activeEpochForHost(): Long =
            if (host.id == app.getActiveHostId()) app.currentHostEpoch() else -1L

        fun setSessionOpBusy(busy: Boolean, lockDismiss: Boolean = false) {
            refreshBtn.isEnabled = !busy
            refreshBtn.alpha = if (busy) 0.4f else 1f
            closeBtn.isEnabled = !busy
            closeBtn.alpha = if (busy) 0.4f else 1f
            revokeAllBtn.isEnabled = !busy
            if (lockDismiss || !busy) {
                dismissLocked.set(busy && lockDismiss)
                sheet.setCancelable(!busy)
                sheet.setCanceledOnTouchOutside(!busy)
            }
        }

        fun renderSkeleton() {
            stopSkeletonPulse()
            listContainer.removeAllViews()
            revokeAllBtn.visibility = View.GONE
            val skelColor = ContextCompat.getColor(activity, R.color.skeleton_base)
            val skelWrap = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
            repeat(2) { idx ->
                val card = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    background = createRoundedBox(
                        ContextCompat.getColor(activity, R.color.bg_card_tool),
                        ContextCompat.getColor(activity, R.color.border_subtle),
                        12f * dp,
                        dp
                    )
                    setPadding((12 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt())
                }
                card.addView(
                    View(activity).apply { background = createRoundedBox(skelColor, Color.TRANSPARENT, 4f * dp, dp) },
                    LinearLayout.LayoutParams((160 * dp).toInt(), (14 * dp).toInt())
                )
                card.addView(
                    View(activity).apply { background = createRoundedBox(skelColor, Color.TRANSPARENT, 4f * dp, dp) },
                    LinearLayout.LayoutParams((220 * dp).toInt(), (11 * dp).toInt()).apply { topMargin = (10 * dp).toInt() }
                )
                card.addView(
                    View(activity).apply { background = createRoundedBox(skelColor, Color.TRANSPARENT, 4f * dp, dp) },
                    LinearLayout.LayoutParams((120 * dp).toInt(), (11 * dp).toInt()).apply { topMargin = (10 * dp).toInt() }
                )
                skelWrap.addView(
                    card,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        if (idx > 0) topMargin = (8 * dp).toInt()
                    }
                )
            }
            listContainer.addView(skelWrap, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            skeletonPulseAnim = ObjectAnimator.ofFloat(skelWrap, View.ALPHA, 1f, 0.45f).apply {
                duration = 700L
                repeatMode = ValueAnimator.REVERSE
                repeatCount = ValueAnimator.INFINITE
                start()
            }
        }

        fun renderOfflineError(errMsg: String) {
            stopSkeletonPulse()
            listContainer.removeAllViews()
            revokeAllBtn.visibility = View.GONE
            val card = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = createRoundedBox(
                    ContextCompat.getColor(activity, R.color.bg_state_bar_review),
                    ContextCompat.getColor(activity, R.color.border_state_bar_review),
                    12f * dp,
                    dp
                )
                setPadding((14 * dp).toInt(), (14 * dp).toInt(), (14 * dp).toInt(), (14 * dp).toInt())
            }
            card.addView(TextView(activity).apply {
                text = "无法连接到「${host.name}」"
                textSize = 14f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.status_amber_text))
            })
            card.addView(TextView(activity).apply {
                text = errMsg.ifBlank { "请确认电脑在线后重试" }
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setPadding(0, (5 * dp).toInt(), 0, (12 * dp).toInt())
            })
            card.addView(
                createCoreButton(activity, dp, "重新加载", primary = true) {
                    if (!inFlight.get()) loadSessions()
                },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
            listContainer.addView(card)
        }

        lateinit var renderList: () -> Unit

        fun performRevokeSingle(item: WebSessionItem) {
            if (inFlight.get()) return
            val token = HostStore.resolveEffectiveRelayToken(host, stateDir)
            if (token.isBlank()) {
                Toast.makeText(activity, "未找到该主机的中转凭据", Toast.LENGTH_SHORT).show()
                return
            }
            inFlight.set(true)
            setSessionOpBusy(true, lockDismiss = true)
            ioExecutor.execute {
                val res = try {
                    TsnetBridge.webPCRequest(
                        stateDir = stateDir,
                        relayUrl = host.relayUrl,
                        nodeId = host.relayNodeId,
                        pcFp = host.relayPcFp,
                        relayToken = token,
                        method = "POST",
                        path = WebLoginLogic.PATH_PC_REVOKE,
                        bodyJson = WebLoginLogic.buildPcRevokeSingleJson(item.webSessionId),
                        activeEpoch = activeEpochForHost()
                    )
                } catch (t: Throwable) {
                    WebPCRequestResult(ok = false, code = "revoke_exception", error = t.message.orEmpty())
                }
                mainHandler.post {
                    inFlight.set(false)
                    if (disposed.get() || !isActivityAlive(activity) || !sheet.isShowing) return@post
                    setSessionOpBusy(false)
                    if (res.ok) {
                        currentSessions.removeAll { it.webSessionId == item.webSessionId }
                        onSessionsChanged?.invoke(currentSessions.size)
                        renderList()
                        Toast.makeText(activity, "已下线该网页会话", Toast.LENGTH_SHORT).show()
                    } else {
                        val msg = WebLoginLogic.friendlyPcError(res.code, res.status, res.error)
                        Toast.makeText(activity, "下线失败：$msg", Toast.LENGTH_LONG).show()
                    }
                }
            }
        }

        fun performRevokeAll() {
            if (inFlight.get()) return
            val token = HostStore.resolveEffectiveRelayToken(host, stateDir)
            if (token.isBlank()) {
                Toast.makeText(activity, "未找到该主机的中转凭据", Toast.LENGTH_SHORT).show()
                return
            }
            inFlight.set(true)
            setSessionOpBusy(true, lockDismiss = true)
            revokeAllBtn.text = "正在全部下线…"
            ioExecutor.execute {
                val res = try {
                    TsnetBridge.webPCRequest(
                        stateDir = stateDir,
                        relayUrl = host.relayUrl,
                        nodeId = host.relayNodeId,
                        pcFp = host.relayPcFp,
                        relayToken = token,
                        method = "POST",
                        path = WebLoginLogic.PATH_PC_REVOKE,
                        bodyJson = WebLoginLogic.buildPcRevokeAllJson(),
                        activeEpoch = activeEpochForHost()
                    )
                } catch (t: Throwable) {
                    WebPCRequestResult(ok = false, code = "revoke_exception", error = t.message.orEmpty())
                }
                mainHandler.post {
                    inFlight.set(false)
                    if (disposed.get() || !isActivityAlive(activity) || !sheet.isShowing) return@post
                    setSessionOpBusy(false)
                    if (res.ok) {
                        currentSessions.clear()
                        onSessionsChanged?.invoke(0)
                        renderList()
                        Toast.makeText(activity, "已下线全部网页会话", Toast.LENGTH_SHORT).show()
                    } else {
                        renderList()
                        val msg = WebLoginLogic.friendlyPcError(res.code, res.status, res.error)
                        Toast.makeText(activity, "批量下线失败：$msg", Toast.LENGTH_LONG).show()
                    }
                }
            }
        }

        renderList = {
            stopSkeletonPulse()
            listContainer.removeAllViews()
            if (currentSessions.isEmpty()) {
                revokeAllBtn.visibility = View.GONE
                val emptyCard = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    gravity = Gravity.CENTER_HORIZONTAL
                    background = createRoundedBox(
                        ContextCompat.getColor(activity, R.color.bg_card_tool),
                        ContextCompat.getColor(activity, R.color.border_subtle),
                        12f * dp,
                        dp
                    )
                    setPadding((16 * dp).toInt(), (22 * dp).toInt(), (16 * dp).toInt(), (22 * dp).toInt())
                }
                emptyCard.addView(
                    ImageView(activity).apply {
                        setImageResource(R.drawable.ic_fed_shield)
                        imageTintList = ContextCompat.getColorStateList(activity, R.color.icon_secondary)
                        importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                    },
                    LinearLayout.LayoutParams((28 * dp).toInt(), (28 * dp).toInt())
                )
                emptyCard.addView(TextView(activity).apply {
                    text = "当前电脑暂无活跃的公网网页会话"
                    textSize = 14f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                    gravity = Gravity.CENTER
                    setPadding(0, (10 * dp).toInt(), 0, (4 * dp).toInt())
                })
                emptyCard.addView(TextView(activity).apply {
                    text = "通过公网浏览器扫码授权后，可在此随时查看并一键下线"
                    textSize = 12f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                    gravity = Gravity.CENTER
                })
                listContainer.addView(emptyCard)
            } else {
                val nowSec = System.currentTimeMillis() / 1000L
                val isDark = ThemeHelper.isNightMode(activity)
                currentSessions.forEachIndexed { idx, item ->
                    val card = LinearLayout(activity).apply {
                        orientation = LinearLayout.VERTICAL
                        background = createRoundedBox(
                            ContextCompat.getColor(activity, R.color.bg_card_tool),
                            ContextCompat.getColor(activity, R.color.border_subtle),
                            12f * dp,
                            dp
                        )
                        setPadding((12 * dp).toInt(), (11 * dp).toInt(), (12 * dp).toInt(), (8 * dp).toInt())
                    }

                    // Row 1: Browser summary + Temp/Trust pill
                    val row1 = LinearLayout(activity).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_VERTICAL
                    }
                    row1.addView(
                        TextView(activity).apply {
                            text = item.browserSummary
                            textSize = 14f
                            setTypeface(typeface, Typeface.BOLD)
                            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                            maxLines = 1
                            ellipsize = TextUtils.TruncateAt.END
                        },
                        LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                            marginEnd = (8 * dp).toInt()
                        }
                    )
                    val modeLabel = if (item.isTemporary) {
                        val idleMin = max(1L, (if (item.idleTimeoutSec > 0L) item.idleTimeoutSec else 1800L) / 60L)
                        "临时 · 闲置${idleMin}m"
                    } else {
                        "信任"
                    }
                    val pillFg = if (item.isTemporary) {
                        if (isDark) Color.parseColor("#FBBF24") else Color.parseColor("#92400E")
                    } else {
                        if (isDark) Color.parseColor("#60A5FA") else Color.parseColor("#1D4ED8")
                    }
                    val pillBg = if (item.isTemporary) {
                        if (isDark) Color.argb(41, 245, 158, 11) else Color.argb(31, 217, 119, 6)
                    } else {
                        if (isDark) Color.argb(46, 59, 130, 246) else Color.argb(26, 37, 99, 235)
                    }
                    row1.addView(createMicroPill(activity, dp, modeLabel, pillFg, pillBg, Color.TRANSPARENT))
                    card.addView(row1)

                    // Row 2: Masked IP + issued time
                    val clock = WebLoginLogic.formatIssuedClock(item.createdAtSec)
                    val metaLine = buildString {
                        append("来源 ").append(item.clientIpMasked.ifBlank { "已脱敏" })
                        if (clock.isNotEmpty()) append(" · 签发于 ").append(clock)
                        if (item.connected) append(" · 在线")
                    }
                    card.addView(TextView(activity).apply {
                        text = metaLine
                        textSize = 12f
                        setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                        maxLines = 1
                        ellipsize = TextUtils.TruncateAt.END
                        setPadding(0, (5 * dp).toInt(), 0, (2 * dp).toInt())
                    })

                    // Row 3: Remaining countdown (<15m amber) + 44dp touch-target "踢下线" pill (InsetDrawable + padding restored!)
                    val row3 = LinearLayout(activity).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_VERTICAL
                    }
                    val (remLabel, expiringSoon) = WebLoginLogic.formatSessionRemaining(item.expiresAtSec, nowSec)
                    row3.addView(
                        TextView(activity).apply {
                            text = remLabel
                            textSize = 12f
                            fontFeatureSettings = "tnum"
                            setTextColor(
                                ContextCompat.getColor(
                                    activity,
                                    if (expiringSoon) R.color.status_amber_text else R.color.text_muted
                                )
                            )
                        },
                        LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
                    )
                    val kickBtn = TextView(activity).apply {
                        text = "下线"
                        textSize = 12.5f
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(ContextCompat.getColor(activity, R.color.danger_text))
                        gravity = Gravity.CENTER
                        minimumHeight = (44 * dp).toInt()
                        isClickable = true
                        isFocusable = true
                        contentDescription = "将 ${item.browserSummary} 网页会话下线"
                        // InsetDrawable keeps 32dp visual pill inside 44dp touch target; immediately restore horizontal padding!
                        val insetV = (6 * dp).roundToInt()
                        val visualBg = createRoundMaskRipple(
                            activity,
                            dp,
                            999f,
                            Color.TRANSPARENT,
                            ContextCompat.getColor(activity, R.color.danger_text)
                        )
                        background = InsetDrawable(visualBg, 0, insetV, 0, insetV)
                        setPaddingRelative((12 * dp).toInt(), 0, (12 * dp).toInt(), 0)
                        setOnClickListener {
                            if (inFlight.get() || !isActivityAlive(activity)) return@setOnClickListener
                            val ipPart = if (item.clientIpMasked.isNotBlank()) "（${item.clientIpMasked}）" else ""
                            val confirmDlg = ThemeHelper.showConfirmSheet(
                                context = activity,
                                title = "确认将该网页会话下线？",
                                message = "确认将「${item.browserSummary}」$ipPart 下线？对端浏览器将立即断开并清理缓存。",
                                positiveText = "确认下线",
                                negativeText = "取消",
                                isDangerous = true,
                                onPositive = { performRevokeSingle(item) }
                            )
                            GlobalMoreSheetHelper.showOverlaySheet(activity, confirmDlg)
                        }
                    }
                    row3.addView(kickBtn, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, (44 * dp).toInt()))
                    card.addView(row3)

                    listContainer.addView(
                        card,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            if (idx > 0) topMargin = (8 * dp).toInt()
                        }
                    )
                }

                revokeAllBtn.text = "一键全部下线（${currentSessions.size} 个会话）"
                revokeAllBtn.visibility = View.VISIBLE
                revokeAllBtn.setOnClickListener {
                    if (inFlight.get() || currentSessions.isEmpty() || !isActivityAlive(activity)) return@setOnClickListener
                    val n = currentSessions.size
                    val confirmDlg = ThemeHelper.showConfirmSheet(
                        context = activity,
                        title = "一键全部下线？",
                        message = "立即下线「${host.name}」上全部 $n 个公网网页会话？不影响手机 App 与电脑本地使用。",
                        positiveText = "确认全部下线",
                        negativeText = "取消",
                        isDangerous = true,
                        onPositive = { performRevokeAll() }
                    )
                    GlobalMoreSheetHelper.showOverlaySheet(activity, confirmDlg)
                }
            }
        }

        loadSessions = {
            if (!inFlight.get()) {
                val token = HostStore.resolveEffectiveRelayToken(host, stateDir)
                if (token.isBlank()) {
                    renderOfflineError("未找到该主机的有效中转凭据，请检查中转账号或主机配置。")
                } else {
                    inFlight.set(true)
                    setSessionOpBusy(true, lockDismiss = false)
                    renderSkeleton()
                    ioExecutor.execute {
                        val (items, errMsg) = try {
                            val res = TsnetBridge.webPCRequest(
                                stateDir = stateDir,
                                relayUrl = host.relayUrl,
                                nodeId = host.relayNodeId,
                                pcFp = host.relayPcFp,
                                relayToken = token,
                                method = "GET",
                                path = WebLoginLogic.PATH_PC_LIST,
                                bodyJson = "",
                                activeEpoch = activeEpochForHost()
                            )
                            WebLoginLogic.parseWebSessionListResponse(res)
                        } catch (t: Throwable) {
                            emptyList<WebSessionItem>() to (t.message?.takeIf { it.isNotBlank() } ?: "拉取网页会话异常，请重试")
                        }
                        mainHandler.post {
                            inFlight.set(false)
                            if (disposed.get() || !isActivityAlive(activity) || !sheet.isShowing) return@post
                            setSessionOpBusy(false)
                            if (errMsg != null) {
                                renderOfflineError(errMsg)
                            } else {
                                currentSessions.clear()
                                currentSessions.addAll(items)
                                onSessionsChanged?.invoke(currentSessions.size)
                                renderList()
                            }
                        }
                    }
                }
            }
        }

        sheet.setContentView(root)
        val shown = GlobalMoreSheetHelper.pushPageAndShow(
            activity = activity,
            routeKey = "web_sessions",
            dialog = sheet,
            reopenSelf = { showWebSessionsSheet(activity, host, onSessionsChanged) },
            canDismissOnBack = { !dismissLocked.get() }
        )
        if (shown && isActivityAlive(activity)) {
            loadSessions()
        }
        return sheet
    }

    // --- Reusable styled UI builders ---

    private fun configureNonDraggableExpandedSheet(sheet: BottomSheetDialog) {
        // Configure sheet.behavior directly without overwriting ThemeHelper.createStyledSheet's OnShowListener
        sheet.behavior.apply {
            peekHeight = sheet.context.resources.displayMetrics.heightPixels
            isFitToContents = true
            skipCollapsed = true
            isDraggable = false
            state = BottomSheetBehavior.STATE_EXPANDED
        }
    }

    private fun findLifecycleOwner(context: Context): LifecycleOwner? {
        var cur: Context? = context
        while (cur != null) {
            if (cur is LifecycleOwner) return cur
            cur = (cur as? ContextWrapper)?.baseContext
        }
        return null
    }

    private fun createSectionTitle(context: Context, dp: Float, label: String): TextView =
        TextView(context).apply {
            text = label
            textSize = 12f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            setPadding(0, (12 * dp).toInt(), 0, (6 * dp).toInt())
        }

    private fun createMicroPill(
        context: Context,
        dp: Float,
        label: String,
        fgColor: Int,
        bgColor: Int,
        borderColor: Int
    ): TextView = TextView(context).apply {
        text = label
        textSize = 11f
        setTypeface(typeface, Typeface.BOLD)
        setTextColor(fgColor)
        background = createRoundedBox(bgColor, borderColor, 999f * dp, dp)
        setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
    }

    private fun createDurationPill(context: Context, dp: Float, label: String): TextView =
        TextView(context).apply {
            text = label
            textSize = 13f
            setTypeface(typeface, Typeface.BOLD)
            gravity = Gravity.CENTER
            minimumHeight = (44 * dp).toInt()
            isClickable = true
            isFocusable = true
        }

    private fun styleDurationPill(context: Context, dp: Float, view: TextView, selected: Boolean) {
        val bg = ContextCompat.getColor(context, if (selected) R.color.bg_option_selected else R.color.bg_input)
        val fg = ContextCompat.getColor(context, if (selected) R.color.accent_blue_text else R.color.text_secondary)
        val stroke = ContextCompat.getColor(context, if (selected) R.color.accent_blue else R.color.border_subtle)
        view.setTextColor(fg)
        view.background = createRoundMaskRipple(context, dp, 999f, bg, stroke)
        view.setPaddingRelative((12 * dp).toInt(), 0, (12 * dp).toInt(), 0)
    }

    private fun createCoreButton(
        context: Context,
        dp: Float,
        label: String,
        primary: Boolean,
        dangerous: Boolean = false,
        onClick: () -> Unit
    ): MaterialButton {
        val btn = if (primary) {
            MaterialButton(context)
        } else {
            MaterialButton(context, null, com.google.android.material.R.attr.materialButtonOutlinedStyle)
        }
        return btn.apply {
            text = label
            textSize = 13.5f
            insetTop = 0
            insetBottom = 0
            minHeight = (48 * dp).toInt()
            minimumHeight = (48 * dp).toInt()
            cornerRadius = (10 * dp).toInt()
            if (primary && dangerous) {
                backgroundTintList = ColorStateList.valueOf(ContextCompat.getColor(context, R.color.danger_fill))
                setTextColor(Color.WHITE)
            } else if (!primary) {
                setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            }
            setOnClickListener { onClick() }
        }
    }

    private fun createRoundedBox(bgColor: Int, strokeColor: Int, radiusPx: Float, dp: Float): GradientDrawable =
        GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusPx
            setColor(bgColor)
            if (strokeColor != Color.TRANSPARENT) {
                setStroke(max(1, dp.roundToInt()), strokeColor)
            }
        }

    private fun createRoundMaskRipple(
        context: Context,
        dp: Float,
        radiusDp: Float,
        bgColor: Int,
        strokeColor: Int = Color.TRANSPARENT
    ): RippleDrawable {
        val radiusPx = radiusDp * dp
        val content = createRoundedBox(bgColor, strokeColor, radiusPx, dp)
        val mask = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusPx
            setColor(Color.WHITE) // opaque mask prevents rectangular ripple bleed
        }
        val rippleColor = ColorStateList.valueOf(
            if (ThemeHelper.isNightMode(context)) Color.argb(46, 255, 255, 255)
            else Color.argb(32, 37, 99, 235)
        )
        return RippleDrawable(rippleColor, content, mask)
    }
}
