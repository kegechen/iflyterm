package io.qzz.ifly.agychat.data

import android.content.Context
import android.content.pm.PackageManager
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.os.Build
import android.util.Log
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.BuildConfig
import io.qzz.ifly.agychat.tsnet.TsnetBridge
import java.io.File
import java.net.NetworkInterface
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap

/**
 * Persistent & in-memory diagnostic logger for TailTerm Android.
 * Captures connection events, current settings, active network/VPN state, and embedded tsnet logs
 * with automatic secret redaction, so users can 1-tap copy/share/upload logs or read via ADB.
 */
object DiagLogStore {
    private const val TAG = "iFlyTermDiag"
    private const val MAX_MEM_LINES = 300
    private const val MAX_FILE_BYTES = 256 * 1024L

    private val lock = Any()
    private val lines = ArrayDeque<String>(MAX_MEM_LINES)
    private var logFile: File? = null
    @Volatile
    private var lastFailureSnapAt: Long = 0L
    private val pendingOfflineErrorHosts = ConcurrentHashMap.newKeySet<String>()

    fun hasPendingOfflineErrorsFor(hostId: String): Boolean {
        if (hostId.isBlank()) return false
        return pendingOfflineErrorHosts.contains(hostId)
    }

    fun clearHostOfflineErrors(hostId: String) {
        if (hostId.isNotBlank()) pendingOfflineErrorHosts.remove(hostId)
    }
    private val tsFmt = object : ThreadLocal<SimpleDateFormat>() {
        override fun initialValue(): SimpleDateFormat = SimpleDateFormat("HH:mm:ss.SSS", Locale.US)
    }
    private val fullDateFmt = object : ThreadLocal<SimpleDateFormat>() {
        override fun initialValue(): SimpleDateFormat = SimpleDateFormat("yyyy-MM-dd HH:mm:ss Z", Locale.US)
    }
    private val secretRe = Regex(
        """(ift1(?:\.|%2e)[A-Za-z0-9_-]+(?:\.|%2e)[A-Za-z0-9_-]+(?:(?:\.|%2e)[A-Za-z0-9_-]+)?|(?-i:eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})|\bsk-(?:proj-|ant-[A-Za-z0-9_-]+-)?[A-Za-z0-9_-]{16,}\b|\b(?-i:(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|(?:AKIA|ASIA)[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{30,})\b|"?(?:Set-Cookie|Cookie)"?\s*:\s*(?:"(?:\\.|[^"\\])*"|[^\r\n]+)|tskey-auth-[A-Za-z0-9_-]+|(?:Bearer|Basic)\s+[A-Za-z0-9._+/=-]+|([?&#](?:code|state|rt|pt|exchange|passport|pair_ticket|transfer_code|nonce|mobile_nonce|local_token|id_token|refresh_token|access_token|token)=)[^&#\s"']+|(?:%3f|%26|%23)(?:code|state|id_token|refresh_token|access_token|token)%3d(?:%(?:0[0-9bce-f]|1[0-9a-f]|2[14589a-f]|[3-9a-f][0-9a-f])|[A-Za-z0-9._~-])+|X-TailTerm-Local-Token:\s*[^\s]+|X-TT-Cert:\s*[^\s]+|X-TT-Sig:\s*[^\s]+|\b(?:IFT|TR)-[0-9A-Za-z-]{8,}\b|(?:(?:[A-Za-z0-9_]*_)?(?:relay_token|relayToken|relay_passport|relayPassport|passport|pair_ticket|pairTicket|transfer_code|transferCode|exchange|device_code|deviceCode|access_token|accessToken|id_token|idToken|refresh_token|refreshToken|code_verifier|codeVerifier|mobile_nonce|mobileNonce|user_seed|userSeed|tt_local_token|localToken|admin_token|adminToken|wt_mirror_token|pair_code|pairCode|auth_key|authKey|callback_url|callbackUrl|passphrase|passcode|verification_code|verificationCode|auth_code|authCode|clientSecret|api[_-]?key|apiKey|password|secret|token|cookie|set_cookie|setCookie)|(?:[A-Za-z0-9_]*_|\b)(?:pin|otp|totp|hotp|2fa|mfa|pat))\b"?\s*[:=]\s*(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s&"',}]+))""",
        RegexOption.IGNORE_CASE
    )

    private fun fmtNowTs(): String = tsFmt.get()!!.format(Date())
    private fun fmtNowFull(): String = fullDateFmt.get()!!.format(Date())

    fun getDeviceLabel(): String = "${Build.MANUFACTURER} ${Build.MODEL} (API ${Build.VERSION.SDK_INT})"

    fun getVersionLabel(context: Context): String {
        return runCatching {
            val pi = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                context.packageManager.getPackageInfo(context.packageName, PackageManager.PackageInfoFlags.of(0))
            } else {
                @Suppress("DEPRECATION")
                context.packageManager.getPackageInfo(context.packageName, 0)
            }
            val code = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) pi.longVersionCode else {
                @Suppress("DEPRECATION")
                pi.versionCode.toLong()
            }
            "v${pi.versionName} (Build $code)"
        }.getOrDefault("unknown")
    }

    /**
     * Persists an offline failure snapshot (settings + network/VPN + tsnet state/error) to disk
     * so even if the user later changes network or settings to reconnect, the original failure
     * context is preserved and automatically synced to PC/MCP once connectivity returns.
     */
    fun recordFailureSnapshot(context: Context, reason: String) {
        val now = System.currentTimeMillis()
        if (now - lastFailureSnapAt < 20_000L) return
        lastFailureSnapAt = now
        val app = AgyChatApp.instance
        val activeId = app.getActiveHostId()
        if (activeId.isNotBlank()) {
            pendingOfflineErrorHosts.add(activeId)
        }
        val st = app.getActiveTunnelStatus()
        val mode = app.getConnectionMode().prefValue
        val target = when (app.getConnectionMode()) {
            io.qzz.ifly.agychat.ConnectionMode.RELAY -> "${app.getRelayUrl()} (node=${app.getRelayNodeId()})"
            io.qzz.ifly.agychat.ConnectionMode.TSNET -> app.getTargetAddr()
            io.qzz.ifly.agychat.ConnectionMode.DIRECT -> app.getDirectBaseUrl()
        }
        val net = describeActiveNetwork(context)
        log(
            "OfflineSnap",
            "reason=$reason | mode=$mode target=$target | tunnel=${st.state}(ip=${st.tailscaleIp},port=${st.proxyPort},rtt=${st.rttMs}ms,path=${st.transportPath.ifBlank { "-" }},p2pRtt=${st.p2pRttMs}ms,p2pMode=${st.p2pMode.ifBlank { app.getP2PMode() }},nat=${st.p2pNatType.ifBlank { "-" }},stun=${st.p2pStunServer.ifBlank { "-" }},err=${redact(st.lastError).take(100)}) | net=$net"
        )
        flushNativeLogsToDisk("offline_snap")
    }

    /** Persists the last 60 lines of native tsnet/relay logs to disk so crashes/restarts never lose them. */
    fun flushNativeLogsToDisk(reason: String) {
        runCatching {
            val raw = TsnetBridge.getLogsText().trim()
            if (raw.isEmpty() || raw.startsWith("(")) return
            val tail = raw.lines().takeLast(60)
            if (tail.isEmpty()) return
            val header = "[${fmtNowTs()}] [NativeDump:$reason] --- ${tail.size} lines ---"
            synchronized(lock) {
                logFile?.let { f ->
                    if (f.exists() && f.length() > MAX_FILE_BYTES) {
                        val kept = f.readLines().takeLast(150).joinToString("\n") + "\n"
                        f.writeText(kept)
                    }
                    f.appendText(header + "\n" + tail.joinToString("\n") { redact(it) } + "\n")
                }
            }
        }
    }

    fun markOfflineErrorsSynced(hostId: String = AgyChatApp.instance.getActiveHostId()) {
        if (hostId.isNotBlank()) {
            pendingOfflineErrorHosts.remove(hostId)
        }
    }

    fun init(context: Context) {
        synchronized(lock) {
            val dir = File(context.applicationContext.filesDir, "logs").apply { mkdirs() }
            val f = File(dir, "tailterm-diag.log")
            logFile = f
            if (f.exists() && lines.isEmpty()) {
                runCatching {
                    val tail = f.readLines().takeLast(120)
                    lines.addAll(tail)
                }
            }
        }
        log("App", "iFlyTerm started (SDK=${Build.VERSION.SDK_INT}, ${Build.MANUFACTURER} ${Build.MODEL})")
    }

    fun log(category: String, message: String) {
        val safe = redact(message.replace('\r', ' ').trim())
        if (safe.isEmpty()) return
        val entry = "[${fmtNowTs()}] [$category] $safe"
        if (BuildConfig.DEBUG) {
            Log.i(TAG, entry)
        }
        synchronized(lock) {
            if (lines.size >= MAX_MEM_LINES) lines.removeFirst()
            lines.addLast(entry)
            logFile?.let { f ->
                runCatching {
                    if (f.exists() && f.length() > MAX_FILE_BYTES) {
                        val kept = f.readLines().takeLast(150).joinToString("\n") + "\n"
                        f.writeText(kept)
                    }
                    f.appendText(entry + "\n")
                }
            }
        }
    }

    fun clear() {
        synchronized(lock) {
            lines.clear()
            logFile?.let { runCatching { it.writeText("") } }
        }
        TsnetBridge.clearLogs()
        log("Diag", "日志已清空")
    }

    internal fun redact(text: String): String {
        return secretRe.replace(text) { m ->
            val v = m.value
            val low = v.lowercase(Locale.US)
            when {
                low.startsWith("ift1.") || low.startsWith("ift1%2e") -> "ift1.<redacted>"
                low.startsWith("eyj") -> "eyJ.<redacted>"
                low.startsWith("sk-") -> "sk-***"
                low.startsWith("ghp_") || low.startsWith("gho_") || low.startsWith("ghu_") ||
                    low.startsWith("ghs_") || low.startsWith("ghr_") || low.startsWith("github_pat_") -> "gh_***"
                low.startsWith("akia") -> "AKIA***"
                low.startsWith("asia") -> "ASIA***"
                low.startsWith("aiza") -> "AIza***"
                low.trimStart('"').startsWith("set-cookie") && low.trimStart('"').substringBefore(':').trimEnd('"').trim() == "set-cookie" ->
                    if (v.startsWith("\"")) "\"set-cookie\": \"***\"" else "Set-Cookie: ***"
                low.trimStart('"').startsWith("cookie") && low.trimStart('"').substringBefore(':').trimEnd('"').trim() == "cookie" ->
                    if (v.startsWith("\"")) "\"cookie\": \"***\"" else "Cookie: ***"
                low.startsWith("bearer ") -> "Bearer ***"
                low.startsWith("basic ") -> "Basic ***"
                low.startsWith("tskey-auth-") -> "tskey-auth-***"
                low.startsWith("x-tailterm-local-token:") -> "X-TailTerm-Local-Token: ***"
                low.startsWith("x-tt-cert:") -> "X-TT-Cert: ***"
                low.startsWith("x-tt-sig:") -> "X-TT-Sig: ***"
                else -> {
                    val pctEq = low.indexOf("%3d")
                    val colon = v.indexOf(':')
                    val eq = v.indexOf('=')
                    when {
                        pctEq > 0 && (low.startsWith("%3f") || low.startsWith("%26") || low.startsWith("%23")) ->
                            v.substring(0, pctEq + 3) + "***"
                        colon > 0 && (eq < 0 || colon < eq) -> v.substring(0, colon + 1) + " ***"
                        eq > 0 -> v.substring(0, eq + 1) + "***"
                        else -> "***"
                    }
                }
            }
        }
    }

    fun buildFullReport(context: Context): String {
        val app = AgyChatApp.instance
        val st = app.getTsnetStatus()
        val versionStr = runCatching {
            val pi = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                context.packageManager.getPackageInfo(context.packageName, PackageManager.PackageInfoFlags.of(0))
            } else {
                @Suppress("DEPRECATION")
                context.packageManager.getPackageInfo(context.packageName, 0)
            }
            val code = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) pi.longVersionCode else {
                @Suppress("DEPRECATION")
                pi.versionCode.toLong()
            }
            "v${pi.versionName} (Build $code)"
        }.getOrDefault("unknown")

        val sb = StringBuilder(4096)
        sb.appendLine("================ iFlyTerm 诊断日志 ================")
        sb.appendLine("导出时间: ${fmtNowFull()}")
        sb.appendLine("应用版本: $versionStr")
        sb.appendLine("设备型号: ${Build.MANUFACTURER} ${Build.MODEL} (Android ${Build.VERSION.RELEASE} / API ${Build.VERSION.SDK_INT})")
        sb.appendLine()

        sb.appendLine("=== 1. 当前连接设置 ===")
        sb.appendLine("已托管主机数: ${app.listHosts().size}")
        sb.appendLine("当前主机: ${app.getActiveHostName()} (id=${app.getActiveHostId().take(8)}, os=${app.getActiveHost()?.osHint.orEmpty().ifBlank { "unknown" }}, epoch=${app.currentHostEpoch()})")
        sb.appendLine("连接模式: ${app.getConnectionMode().displayName}")
        sb.appendLine("p2pMode(pref): ${app.getP2PMode()}")
        sb.appendLine("relayUrl: ${app.getRelayUrl().ifBlank { "(未配置)" }}")
        sb.appendLine("relayNodeId: ${app.getRelayNodeId().ifBlank { "(未配置)" }}")
        sb.appendLine("relayDeviceId: ${app.getRelayDeviceId().ifBlank { "(未配对)" }}")
        sb.appendLine("relayPcFp: ${app.getRelayPcFp().take(12).ifBlank { "(无)" }}")
        sb.appendLine("targetAddr: ${app.getTargetAddr().ifBlank { "(未配置)" }}")
        sb.appendLine("targetHost: ${app.getTargetHost().ifBlank { "(空)" }}")
        sb.appendLine("directBaseUrl: ${app.getDirectBaseUrl().ifBlank { "(未配置)" }}")
        sb.appendLine("hostname: ${app.getHostname()}")
        sb.appendLine("launchCommand: ${app.getLaunchCommand()}")
        sb.appendLine("launchArgs: ${app.getLaunchArgs().ifBlank { "(无)" }}")
        sb.appendLine("launchCwd: ${app.getLaunchCwd().ifBlank { "(电脑默认)" }}")
        sb.appendLine("resolveBaseUrl(): ${app.resolveBaseUrl().ifBlank { "(未就绪)" }}")
        sb.appendLine()

        sb.appendLine("=== 2. 内置隧道引擎状态 (${st.mode.ifBlank { app.getConnectionMode().prefValue }}) ===")
        sb.appendLine("nativeLoaded: ${TsnetBridge.loaded}${if (TsnetBridge.loadError.isNotBlank()) " (err=${TsnetBridge.loadError})" else ""}")
        sb.appendLine("state: ${st.state}")
        sb.appendLine("tailscaleIp: ${st.tailscaleIp.ifBlank { "(无)" }}")
        sb.appendLine("deviceFp: ${st.deviceFp.take(12).ifBlank { "(无)" }}")
        sb.appendLine("rttMs: ${st.rttMs}")
        sb.appendLine("transportPath: ${st.transportPath.ifBlank { "(无)" }} (p2pRttMs=${st.p2pRttMs})")
        sb.appendLine("p2pMode: ${st.p2pMode.ifBlank { "(未上报)" }}")
        sb.appendLine("p2pNatType: ${st.p2pNatType.ifBlank { "(无)" }}")
        sb.appendLine("p2pStunServer: ${st.p2pStunServer.ifBlank { "(无)" }}")
        sb.appendLine("proxyPort: ${st.proxyPort}")
        sb.appendLine("scheme/dialAddr: ${st.scheme.ifBlank { "?" }}://${st.dialAddr.ifBlank { "?" }} (host=${st.targetHost.ifBlank { "?" }})")
        sb.appendLine("lastError: ${st.lastError.ifBlank { "(无)" }}")
        sb.appendLine("lastLog: ${st.lastLog.ifBlank { "(无)" }}")
        sb.appendLine()

        sb.appendLine("=== 3. 手机当前网络与网卡 ===")
        sb.appendLine("ActiveNetwork: ${describeActiveNetwork(context)}")
        sb.appendLine(describeNetworkInterfaces())
        sb.appendLine()

        sb.appendLine("=== 4. 应用层连接日志 ===")
        val appLines = synchronized(lock) { lines.toList() }
        if (appLines.isEmpty()) {
            sb.appendLine("(暂无)")
        } else {
            appLines.forEach { sb.appendLine(it) }
        }
        sb.appendLine()

        sb.appendLine("=== 5. tsnet 底层日志（最近 250 条） ===")
        val tsLogs = TsnetBridge.getLogsText().trim()
        sb.appendLine(tsLogs.ifBlank { "(暂无)" })
        sb.appendLine("==================================================")
        return redact(sb.toString())
    }

    private fun describeActiveNetwork(context: Context): String {
        return runCatching {
            val cm = context.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
                ?: return "ConnectivityManager unavailable"
            val net = cm.activeNetwork ?: return "NO ACTIVE NETWORK"
            val caps = cm.getNetworkCapabilities(net) ?: return "No capabilities"
            val lp = cm.getLinkProperties(net)
            val transports = mutableListOf<String>()
            if (caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)) transports.add("WIFI")
            if (caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR)) transports.add("CELLULAR")
            if (caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN)) transports.add("VPN(系统VPN已开启!)")
            if (caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET)) transports.add("ETHERNET")
            val validated = caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)
            "transports=${transports.joinToString("+")} validated=$validated iface=${lp?.interfaceName ?: "?"}"
        }.getOrElse { "error: ${it.message}" }
    }

    private fun describeNetworkInterfaces(): String {
        return runCatching {
            val sb = StringBuilder()
            val en = NetworkInterface.getNetworkInterfaces()
            while (en != null && en.hasMoreElements()) {
                val nif = en.nextElement()
                val up = runCatching { nif.isUp }.getOrDefault(false)
                val addrs = nif.interfaceAddresses.mapNotNull { ia ->
                    ia.address?.hostAddress?.substringBefore('%')?.let { "$it/${ia.networkPrefixLength}" }
                }
                if (up && addrs.isNotEmpty()) {
                    sb.appendLine("  - ${nif.name} (up=$up, loop=${runCatching { nif.isLoopback }.getOrDefault(false)}): ${addrs.joinToString(", ")}")
                }
            }
            sb.toString().trimEnd().ifBlank { "  (无活跃网卡)" }
        }.getOrElse { "  (枚举失败: ${it.message})" }
    }
}
