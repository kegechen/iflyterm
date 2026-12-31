package io.qzz.ifly.agychat.tsnet

import android.content.Context
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import org.json.JSONArray
import org.json.JSONObject
import java.net.Inet4Address
import java.net.NetworkInterface
import java.util.Locale

// SECURITY: local_proxy_token is intentionally NEVER stored in TsnetStatus.
data class TsnetStatus(
    val epoch: Long = 0L,
    val mode: String = "", // tsnet | relay | ""
    val state: String = "stopped", // stopped | starting | pairing | needs_login | running | pc_offline | revoked | error
    val authUrl: String = "",
    val tailscaleIp: String = "",
    val hostname: String = "",
    val proxyPort: Int = 0,
    val targetAddr: String = "",
    val targetHost: String = "",
    val scheme: String = "",
    val dialAddr: String = "",
    val relayUrl: String = "",
    val nodeId: String = "",
    val deviceId: String = "",
    val deviceFp: String = "",
    val pcFp: String = "",
    val rttMs: Int = 0,
    val transportPath: String = "", // "" | "relay" | "lan_p2p" | "wan_p2p"
    val p2pRttMs: Long = 0L,
    val p2pNatType: String = "", // "" | "cone" | "symmetric" | "unknown"
    val p2pStunServer: String = "",
    val p2pMode: String = "", // "" | "auto" | "lan_only" | "off"
    val lastError: String = "",
    val lastLog: String = ""
) {
    companion object {
        const val TRANSPORT_RELAY = "relay"
        const val TRANSPORT_LAN_P2P = "lan_p2p"
        const val TRANSPORT_WAN_P2P = "wan_p2p"

        const val P2P_MODE_AUTO = "auto"
        const val P2P_MODE_LAN_ONLY = "lan_only"
        const val P2P_MODE_OFF = "off"

        const val NAT_CONE = "cone"
        const val NAT_SYMMETRIC = "symmetric"
        const val NAT_UNKNOWN = "unknown"

        fun normalizeP2PMode(raw: String?): String = when (raw?.trim()?.lowercase(Locale.US)) {
            P2P_MODE_LAN_ONLY -> P2P_MODE_LAN_ONLY
            P2P_MODE_OFF -> P2P_MODE_OFF
            else -> P2P_MODE_AUTO
        }
    }
}

data class RelayPairResult(
    val ok: Boolean,
    val deviceId: String = "",
    val pcName: String = "",
    val deviceFp: String = "",
    val relayPassport: String = "",
    val errorCode: String = "",
    val error: String = ""
)

data class RelayUnbindResult(
    val ok: Boolean,
    val status: Int = 0,
    val wasBound: Boolean = false,
    val kickedSessions: Int = 0,
    val error: String = ""
)

data class RelayBindingEntry(
    val nodeId: String,
    val hostLabel: String,
    val online: Boolean,
    val boundAt: Long,
    val lastSeen: Long
)

data class RelayBindingsResult(
    val ok: Boolean,
    val status: Int = 0,
    val sub: String = "",
    val tier: String = "",
    val maxHosts: Int = 0,
    val bindings: List<RelayBindingEntry> = emptyList(),
    val error: String = ""
)

data class SignedAuthPostResult(
    val ok: Boolean,
    val status: Int = 0,
    val body: String = "",
    val code: String = "",
    val error: String = ""
)

data class PassportMetaResult(
    val ok: Boolean,
    val isPassport: Boolean = false,
    val isOfficial: Boolean = false,
    val sub: String = "",
    val tier: String = "",
    val scope: String = "",
    val bindNode: String = "",
    val maxHosts: Int = 0,
    val iat: Long = 0L,
    val exp: Long = 0L,
    val jti: String = "",
    val expired: Boolean = false,
    val sigVerified: Boolean = false,
    val trustEnforced: Boolean = false,
    val error: String = ""
)

data class RelayDirectorySyncResult(
    val ok: Boolean,
    val status: Int = 0,
    val serial: Long = 0L,
    val expiresAt: Long = 0L,
    val issuerCount: Int = 0,
    val nodeCount: Int = 0,
    val error: String = ""
)

data class WebGatewayPostResult(
    val ok: Boolean,
    val status: Int = 0,
    val body: String = "",
    val code: String = "",
    val error: String = ""
)

data class WebPCRequestResult(
    val ok: Boolean,
    val status: Int = 0,
    val body: String = "",
    val code: String = "",
    val error: String = "",
    val reusedActive: Boolean = false,
    val transport: String = ""
)

object TsnetBridge {
    @Volatile
    var loaded: Boolean = false
        private set

    @Volatile
    var loadError: String = ""
        private set

    @Volatile
    private var appContext: Context? = null

    init {
        try {
            System.loadLibrary("tsnetbridge")
            loaded = true
        } catch (t: Throwable) {
            loaded = false
            loadError = t.message ?: t.toString()
        }
    }

    external fun nativeStart(
        stateDir: String,
        hostname: String,
        targetAddr: String,
        targetHost: String,
        authKey: String,
        epoch: Long
    ): Int

    external fun nativeStartRelay(
        stateDir: String,
        relayUrl: String,
        nodeId: String,
        pcFp: String,
        relayToken: String,
        deviceId: String,
        epoch: Long
    ): Int

    external fun nativePairRelayBytes(
        stateDir: String,
        relayUrl: String,
        nodeId: String,
        pcFp: String,
        relayToken: String,
        pairCode: String,
        devName: String,
        devModel: String,
        appVer: String,
        needPassport: Boolean
    ): ByteArray

    external fun nativeUpdateRelayToken(relayToken: String, nodeId: String, stateDir: String, epoch: Long): Boolean
    external fun nativeSyncRelayDirectoryBytes(stateDir: String, dirUrl: String): ByteArray
    external fun nativeRelayUnbindBytes(relayUrl: String, relayToken: String, nodeId: String): ByteArray
    external fun nativeRelayListBindingsBytes(relayUrl: String, relayToken: String): ByteArray
    external fun nativeSignedAuthPostBytes(authBaseUrl: String, path: String, bodyJson: String, passport: String): ByteArray
    external fun nativeWebGatewayPostBytes(gatewayBaseUrl: String, path: String, bodyJson: String, relayToken: String): ByteArray
    external fun nativeWebPCRequestBytes(
        stateDir: String,
        relayUrl: String,
        nodeId: String,
        pcFp: String,
        relayToken: String,
        method: String,
        path: String,
        bodyJson: String,
        activeEpoch: Long
    ): ByteArray
    external fun nativeWebGrantPCBytes(
        stateDir: String,
        relayUrl: String,
        nodeId: String,
        pcFp: String,
        relayToken: String,
        bodyJson: String,
        activeEpoch: Long
    ): ByteArray
    external fun nativeParsePassportBytes(token: String, stateDir: String, relayUrl: String, nodeId: String): ByteArray

    external fun nativeCancelPair()
    external fun nativeResetRelayIdentity(stateDir: String)
    external fun nativeStop()
    external fun nativeLogout()
    external fun nativeStatusJsonBytes(): ByteArray
    external fun nativeLocalProxyTokenBytes(): ByteArray
    external fun nativeLogsTextBytes(): ByteArray
    external fun nativeClearLogs()
    external fun nativeUpdateInterfaces(ifacesJson: String)
    external fun nativeNotifyNetworkChange()
    external fun nativeNotifyNetworkChangeEx(reason: String)
    external fun nativeSetP2PMode(mode: String): Int
    external fun nativeSetForeground(foreground: Boolean)

    fun setP2PMode(mode: String): Boolean {
        if (!loaded) return false
        val normalized = TsnetStatus.normalizeP2PMode(mode)
        return runCatching {
            nativeSetP2PMode(normalized) == 0
        }.getOrDefault(false)
    }

    fun setForeground(foreground: Boolean) {
        if (!loaded) return
        runCatching {
            nativeSetForeground(foreground)
        }
    }

    fun pairRelay(
        stateDir: String,
        relayUrl: String,
        nodeId: String,
        pcFp: String,
        relayToken: String,
        pairCode: String,
        devName: String,
        devModel: String,
        appVer: String,
        needPassport: Boolean = false
    ): RelayPairResult {
        if (!loaded) {
            return RelayPairResult(ok = false, error = "libtsnetbridge.so 未加载: $loadError")
        }
        return try {
            val raw = String(
                nativePairRelayBytes(stateDir, relayUrl, nodeId, pcFp, relayToken, pairCode, devName, devModel, appVer, needPassport),
                Charsets.UTF_8
            )
            val obj = JSONObject(raw)
            RelayPairResult(
                ok = obj.optBoolean("ok", false),
                deviceId = obj.optString("device_id", ""),
                pcName = obj.optString("pc_name", ""),
                deviceFp = obj.optString("device_fp", ""),
                relayPassport = obj.optString("relay_passport", ""),
                errorCode = obj.optString("error_code", ""),
                error = obj.optString("error", "")
            )
        } catch (t: Throwable) {
            RelayPairResult(ok = false, error = t.message ?: "pair exception")
        }
    }

    fun updateRelayToken(relayToken: String, nodeId: String, stateDir: String, epoch: Long): Boolean {
        if (!loaded || relayToken.isBlank() || nodeId.isBlank() || epoch <= 0L) return false
        return runCatching {
            nativeUpdateRelayToken(relayToken, nodeId, stateDir, epoch)
        }.getOrDefault(false)
    }

    fun syncRelayDirectory(stateDir: String, dirUrl: String = ""): RelayDirectorySyncResult {
        if (!loaded) return RelayDirectorySyncResult(ok = false, error = "libtsnetbridge.so 未加载")
        if (stateDir.isBlank()) return RelayDirectorySyncResult(ok = false, error = "empty stateDir")
        return runCatching {
            val obj = JSONObject(String(nativeSyncRelayDirectoryBytes(stateDir, dirUrl), Charsets.UTF_8))
            RelayDirectorySyncResult(
                ok = obj.optBoolean("ok", false),
                status = obj.optInt("status", 0),
                serial = obj.optLong("serial", 0L),
                expiresAt = obj.optLong("expires_at", 0L),
                issuerCount = obj.optInt("issuer_count", 0),
                nodeCount = obj.optInt("node_count", 0),
                error = obj.optString("error", "")
            )
        }.getOrElse { RelayDirectorySyncResult(ok = false, error = it.message ?: "sync directory exception") }
    }

    fun unbindRelayHost(relayUrl: String, relayToken: String, nodeId: String): RelayUnbindResult {
        if (!loaded) return RelayUnbindResult(ok = false, error = "libtsnetbridge.so 未加载")
        return runCatching {
            val obj = JSONObject(String(nativeRelayUnbindBytes(relayUrl, relayToken, nodeId), Charsets.UTF_8))
            RelayUnbindResult(
                ok = obj.optBoolean("ok", false),
                status = obj.optInt("status", 0),
                wasBound = obj.optBoolean("was_bound", false),
                kickedSessions = obj.optInt("kicked_sessions", 0),
                error = obj.optString("error", "")
            )
        }.getOrElse { RelayUnbindResult(ok = false, error = it.message ?: "unbind exception") }
    }

    fun listRelayBindings(relayUrl: String, relayToken: String): RelayBindingsResult {
        if (!loaded) return RelayBindingsResult(ok = false, error = "libtsnetbridge.so 未加载")
        return runCatching {
            val obj = JSONObject(String(nativeRelayListBindingsBytes(relayUrl, relayToken), Charsets.UTF_8))
            val arr = obj.optJSONArray("bindings") ?: obj.optJSONArray("nodes")
            val list = mutableListOf<RelayBindingEntry>()
            if (arr != null) {
                for (i in 0 until arr.length()) {
                    val b = arr.optJSONObject(i) ?: continue
                    list.add(
                        RelayBindingEntry(
                            nodeId = b.optString("node_id", ""),
                            hostLabel = b.optString("host_label", ""),
                            online = b.optBoolean("online", false),
                            boundAt = b.optLong("bound_at", 0L),
                            lastSeen = b.optLong("last_seen", 0L)
                        )
                    )
                }
            }
            RelayBindingsResult(
                ok = obj.optBoolean("ok", false),
                status = obj.optInt("status", 0),
                sub = obj.optString("sub", ""),
                tier = obj.optString("tier", ""),
                maxHosts = obj.optInt("max_hosts", 0),
                bindings = list,
                error = obj.optString("error", "")
            )
        }.getOrElse { RelayBindingsResult(ok = false, error = it.message ?: "list bindings exception") }
    }

    fun signedAuthPost(authBaseUrl: String, path: String, bodyJson: String, passport: String): SignedAuthPostResult {
        if (!loaded) return SignedAuthPostResult(ok = false, error = "libtsnetbridge.so 未加载")
        return runCatching {
            val obj = JSONObject(String(nativeSignedAuthPostBytes(authBaseUrl, path, bodyJson, passport), Charsets.UTF_8))
            SignedAuthPostResult(
                ok = obj.optBoolean("ok", false),
                status = obj.optInt("status", 0),
                body = obj.optString("body", ""),
                code = obj.optString("code", ""),
                error = obj.optString("error", "")
            )
        }.getOrElse { SignedAuthPostResult(ok = false, error = it.message ?: "signed auth post exception") }
    }

    fun webGatewayPost(
        gatewayBaseUrl: String,
        path: String,
        bodyJson: String,
        relayToken: String
    ): WebGatewayPostResult {
        if (!loaded) {
            return WebGatewayPostResult(ok = false, code = "bridge_unloaded", error = "libtsnetbridge.so 未加载")
        }
        return runCatching {
            val raw = String(nativeWebGatewayPostBytes(gatewayBaseUrl, path, bodyJson, relayToken), Charsets.UTF_8)
            val obj = JSONObject(raw)
            WebGatewayPostResult(
                ok = obj.optBoolean("ok", false),
                status = obj.optInt("status", 0),
                body = obj.optString("body", ""),
                code = obj.optString("code", ""),
                error = obj.optString("error", "")
            )
        }.getOrElse {
            WebGatewayPostResult(ok = false, code = "bridge_exception", error = it.message ?: "web gateway post exception")
        }
    }

    fun webPCRequest(
        stateDir: String,
        relayUrl: String,
        nodeId: String,
        pcFp: String,
        relayToken: String,
        method: String,
        path: String,
        bodyJson: String = "",
        activeEpoch: Long = 0L
    ): WebPCRequestResult {
        if (!loaded) {
            return WebPCRequestResult(ok = false, code = "bridge_unloaded", error = "libtsnetbridge.so 未加载")
        }
        return runCatching {
            val raw = String(
                nativeWebPCRequestBytes(stateDir, relayUrl, nodeId, pcFp, relayToken, method, path, bodyJson, activeEpoch),
                Charsets.UTF_8
            )
            val obj = JSONObject(raw)
            WebPCRequestResult(
                ok = obj.optBoolean("ok", false),
                status = obj.optInt("status", 0),
                body = obj.optString("body", ""),
                code = obj.optString("code", ""),
                error = obj.optString("error", ""),
                reusedActive = obj.optBoolean("reused_active", false),
                transport = obj.optString("transport", "")
            )
        }.getOrElse {
            WebPCRequestResult(ok = false, code = "bridge_exception", error = it.message ?: "web pc request exception")
        }
    }

    fun webGrantPC(
        stateDir: String,
        relayUrl: String,
        nodeId: String,
        pcFp: String,
        relayToken: String,
        bodyJson: String,
        activeEpoch: Long = 0L
    ): WebPCRequestResult {
        if (!loaded) {
            return WebPCRequestResult(ok = false, code = "bridge_unloaded", error = "libtsnetbridge.so 未加载")
        }
        return runCatching {
            val raw = String(
                nativeWebGrantPCBytes(stateDir, relayUrl, nodeId, pcFp, relayToken, bodyJson, activeEpoch),
                Charsets.UTF_8
            )
            val obj = JSONObject(raw)
            WebPCRequestResult(
                ok = obj.optBoolean("ok", false),
                status = obj.optInt("status", 0),
                body = obj.optString("body", ""),
                code = obj.optString("code", ""),
                error = obj.optString("error", ""),
                reusedActive = obj.optBoolean("reused_active", false),
                transport = obj.optString("transport", "")
            )
        }.getOrElse {
            WebPCRequestResult(ok = false, code = "bridge_exception", error = it.message ?: "web grant pc exception")
        }
    }

    fun parsePassport(token: String, stateDir: String, relayUrl: String = "", nodeId: String = ""): PassportMetaResult {
        if (!loaded) return PassportMetaResult(ok = false, error = "libtsnetbridge.so 未加载")
        return runCatching {
            val obj = JSONObject(String(nativeParsePassportBytes(token, stateDir, relayUrl, nodeId), Charsets.UTF_8))
            PassportMetaResult(
                ok = obj.optBoolean("ok", false),
                isPassport = obj.optBoolean("is_passport", false),
                isOfficial = obj.optBoolean("is_official", false),
                sub = obj.optString("sub", ""),
                tier = obj.optString("tier", ""),
                scope = obj.optString("scope", ""),
                bindNode = obj.optString("bind_node", ""),
                maxHosts = obj.optInt("max_hosts", 0),
                iat = obj.optLong("iat", 0L),
                exp = obj.optLong("exp", 0L),
                jti = obj.optString("jti", ""),
                expired = obj.optBoolean("expired", false),
                sigVerified = obj.optBoolean("sig_verified", false),
                trustEnforced = obj.optBoolean("trust_enforced", false),
                error = obj.optString("error", "")
            )
        }.getOrElse { PassportMetaResult(ok = false, error = it.message ?: "parse passport exception") }
    }

    fun getLocalProxyToken(): String {
        if (!loaded) return ""
        return runCatching {
            String(nativeLocalProxyTokenBytes(), Charsets.UTF_8)
        }.getOrDefault("")
    }

    fun getLogsText(): String {
        if (!loaded) return "(libtsnetbridge.so 未加载: $loadError)"
        return runCatching {
            String(nativeLogsTextBytes(), Charsets.UTF_8)
        }.getOrElse { "(读取底层隧道日志失败: ${it.message})" }
    }

    fun clearLogs() {
        if (loaded) runCatching { nativeClearLogs() }
    }

    fun pushAndroidInterfaces() {
        if (!loaded) return
        try {
            val activeIface = runCatching {
                val cm = appContext?.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
                val net = cm?.activeNetwork
                cm?.getLinkProperties(net)?.interfaceName
            }.getOrNull()
            val arr = JSONArray()
            val en = NetworkInterface.getNetworkInterfaces()
            while (en != null && en.hasMoreElements()) {
                val nif = en.nextElement()
                val obj = JSONObject()
                obj.put("name", nif.name ?: "eth0")
                obj.put("index", nif.index)
                obj.put("mtu", if (nif.mtu > 0) nif.mtu else 1500)
                obj.put("up", runCatching { nif.isUp }.getOrDefault(false))
                obj.put("loop", runCatching { nif.isLoopback }.getOrDefault(false))
                obj.put("active", !activeIface.isNullOrBlank() && nif.name == activeIface)
                val addrs = JSONArray()
                for (ia in nif.interfaceAddresses) {
                    val addr = ia.address ?: continue
                    val hostAddr = addr.hostAddress?.substringBefore('%') ?: continue
                    val prefix = ia.networkPrefixLength.toInt()
                    if (prefix > 0) {
                        addrs.put("$hostAddr/$prefix")
                    } else if (addr is Inet4Address) {
                        addrs.put("$hostAddr/32")
                    } else {
                        addrs.put("$hostAddr/128")
                    }
                }
                obj.put("addrs", addrs)
                arr.put(obj)
            }
            nativeUpdateInterfaces(arr.toString())
        } catch (_: Throwable) {
        }
    }

    fun registerNetworkWatcher(context: Context) {
        appContext = context.applicationContext
        if (!loaded) return
        pushAndroidInterfaces()
        try {
            val cm = context.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
                ?: return
            val req = NetworkRequest.Builder()
                .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                .build()
            cm.registerNetworkCallback(req, object : ConnectivityManager.NetworkCallback() {
                override fun onAvailable(network: Network) {
                    io.qzz.ifly.agychat.data.DiagLogStore.log("Net", "Network available: $network")
                    pushAndroidInterfaces()
                    nativeNotifyNetworkChangeEx("available")
                }

                override fun onLinkPropertiesChanged(network: Network, linkProperties: LinkProperties) {
                    io.qzz.ifly.agychat.data.DiagLogStore.log("Net", "LinkProperties changed: iface=${linkProperties.interfaceName}")
                    pushAndroidInterfaces()
                    nativeNotifyNetworkChangeEx("link_changed")
                }

                override fun onLost(network: Network) {
                    // onLost MUST NOT consume onAvailable's debounce window.
                    io.qzz.ifly.agychat.data.DiagLogStore.log("Net", "Network lost: $network")
                    pushAndroidInterfaces()
                    nativeNotifyNetworkChangeEx("lost")
                }
            })
        } catch (_: Throwable) {
        }
    }

    fun getStatus(): TsnetStatus {
        if (!loaded) {
            return TsnetStatus(state = "error", lastError = "libtsnetbridge.so 加载失败: $loadError")
        }
        return try {
            val raw = String(nativeStatusJsonBytes(), Charsets.UTF_8)
            val json = JSONObject(raw)
            TsnetStatus(
                epoch = json.optLong("epoch", 0L),
                mode = json.optString("mode", ""),
                state = json.optString("state", "stopped"),
                authUrl = json.optString("auth_url", ""),
                tailscaleIp = json.optString("tailscale_ip", ""),
                hostname = json.optString("hostname", ""),
                proxyPort = json.optInt("proxy_port", 0),
                targetAddr = json.optString("target_addr", ""),
                targetHost = json.optString("target_host", ""),
                scheme = json.optString("scheme", ""),
                dialAddr = json.optString("dial_addr", ""),
                relayUrl = json.optString("relay_url", ""),
                nodeId = json.optString("node_id", ""),
                deviceId = json.optString("device_id", ""),
                deviceFp = json.optString("device_fp", ""),
                pcFp = json.optString("pc_fp", ""),
                rttMs = json.optInt("rtt_ms", 0),
                transportPath = if (json.isNull("transport_path")) "" else json.optString("transport_path", "").trim(),
                p2pRttMs = if (json.isNull("p2p_rtt_ms")) 0L else json.optLong("p2p_rtt_ms", 0L).coerceAtLeast(0L),
                p2pNatType = if (json.isNull("p2p_nat_type")) "" else json.optString("p2p_nat_type", "").trim(),
                p2pStunServer = if (json.isNull("p2p_stun_server")) "" else json.optString("p2p_stun_server", "").trim(),
                p2pMode = if (json.isNull("p2p_mode")) "" else json.optString("p2p_mode", "").trim(),
                lastError = json.optString("last_error", ""),
                lastLog = json.optString("last_log", "")
            )
        } catch (t: Throwable) {
            TsnetStatus(state = "error", lastError = t.message ?: "status parse error")
        }
    }
}
