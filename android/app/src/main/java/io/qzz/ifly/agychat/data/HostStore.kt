package io.qzz.ifly.agychat.data

import android.content.Context
import android.content.SharedPreferences
import android.net.Uri
import android.system.Os
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.ConnectionMode
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.io.IOException
import java.util.Locale
import java.util.UUID

/**
 * Metadata for one managed remote computer (Windows / macOS / Linux).
 * SECURITY:
 * - relay_token is NEVER stored here or in SharedPreferences; it lives exclusively in
 *   noBackupFilesDir/hosts/<hostId>/secret.json (0600 atomic write).
 * - tsAuthKey is NEVER persisted anywhere.
 * - Mobile device E2EE identity remains global at noBackupFilesDir/relay-state/device-identity.{key,crt}.
 */
data class HostProfile(
    val id: String,
    val name: String,
    val osHint: String = "", // "windows" | "darwin" | "linux" | ""
    val mode: ConnectionMode,
    // RELAY
    val relayUrl: String = "",
    val relayNodeId: String = "",
    val relayPcFp: String = "",
    val relayDeviceId: String = "",
    val relaySub: String = "", // non-empty for official ift1 passport hosts routed via RelayAccountStore
    // TSNET
    val tsTargetAddr: String = "",
    val tsTargetHost: String = "",
    val tsHostname: String = AgyChatApp.DEFAULT_HOSTNAME,
    // DIRECT
    val directUrl: String = "",
    // Per-host launch defaults
    val launchCmd: String = AgyChatApp.DEFAULT_LAUNCH_CMD,
    val launchArgs: String = "",
    val launchCwd: String = "",
    val lastUsedAt: Long = 0L,
    val noLocalCache: Boolean = false
) {
    fun hasRelayConfigured(): Boolean =
        relayUrl.isNotBlank() && relayNodeId.length == 32 && relayPcFp.length == 64

    fun hasServerConfigured(): Boolean = when (mode) {
        ConnectionMode.RELAY -> hasRelayConfigured()
        ConnectionMode.TSNET -> tsTargetAddr.isNotBlank()
        ConnectionMode.DIRECT -> directUrl.isNotBlank()
    }

    fun osBadge(): String = when (osHint.lowercase(Locale.US)) {
        "windows" -> "Win"
        "darwin", "macos", "mac" -> "Mac"
        "linux" -> "Linux"
        else -> "PC"
    }

    fun shortSummary(): String = when (mode) {
        ConnectionMode.RELAY -> {
            val host = runCatching { Uri.parse(relayUrl).host }.getOrNull().orEmpty()
            "中转 · ${host.ifBlank { relayNodeId.take(10) }}"
        }
        ConnectionMode.TSNET -> "TS · ${tsTargetHost.ifBlank { tsTargetAddr }}"
        ConnectionMode.DIRECT -> "直连 · $directUrl"
    }
}

sealed class DuplicateHostMatch {
    data object None : DuplicateHostMatch()
    data class Exact(val existing: HostProfile) : DuplicateHostMatch()
    data class RelayFingerprintConflict(val existing: HostProfile, val newPcFp: String) : DuplicateHostMatch()
}

object HostStore {
    const val KEY_HOSTS_V1 = "hosts_v1_json"
    const val KEY_ACTIVE_HOST_ID = "active_host_id"
    const val KEY_MIGRATED_LEGACY_HOST_ID = "migrated_legacy_host_id"

    private val VALID_HOST_ID_RE = Regex("^[A-Za-z0-9_-]{8,64}$")

    private val lock = Any()
    private val hosts = mutableListOf<HostProfile>()

    @Volatile
    private var appContext: Context? = null

    @Volatile
    private var prefsRef: SharedPreferences? = null

    @Volatile
    private var activeId: String = ""

    @Volatile
    var migratedLegacyHostId: String = ""
        private set

    fun isValidHostId(id: String): Boolean = VALID_HOST_ID_RE.matches(id)

    fun newHostId(): String = UUID.randomUUID().toString()

    fun sanitizeName(raw: String, maxLen: Int = 64): String {
        val sb = StringBuilder()
        for (ch in raw.trim()) {
            if (ch.code < 0x20 || ch.code == 0x7F) continue
            sb.append(ch)
            if (sb.length >= maxLen) break
        }
        return sb.toString().trim()
    }

    fun defaultNameFor(mode: ConnectionMode, pcName: String, nodeId: String, targetAddr: String, targetHost: String, directUrl: String): String {
        val cleanPc = sanitizeName(pcName, 64)
        if (cleanPc.isNotBlank()) return cleanPc
        return when (mode) {
            ConnectionMode.RELAY -> if (nodeId.isNotBlank()) "主机-${nodeId.take(8)}" else "中转主机"
            ConnectionMode.TSNET -> {
                val h = targetHost.ifBlank {
                    runCatching { Uri.parse(if (targetAddr.contains("://")) targetAddr else "http://$targetAddr").host }.getOrNull().orEmpty()
                }
                sanitizeName(h.substringBefore('.'), 48).ifBlank { "Tailscale 主机" }
            }
            ConnectionMode.DIRECT -> {
                val h = runCatching { Uri.parse(directUrl).host }.getOrNull().orEmpty()
                sanitizeName(h, 48).ifBlank { "直连主机" }
            }
        }
    }

    fun initAndMigrate(context: Context, prefs: SharedPreferences) {
        synchronized(lock) {
            appContext = context.applicationContext
            prefsRef = prefs
            migratedLegacyHostId = prefs.getString(KEY_MIGRATED_LEGACY_HOST_ID, "").orEmpty()

            if (!prefs.contains(KEY_HOSTS_V1)) {
                migrateLegacySingleHostLocked(context.applicationContext, prefs)
            }
            loadFromPrefsLocked(prefs)
        }
    }

    private fun migrateLegacySingleHostLocked(ctx: Context, prefs: SharedPreferences) {
        val relayUrl = prefs.getString(AgyChatApp.KEY_RELAY_URL, "").orEmpty().trim()
        val relayNode = prefs.getString(AgyChatApp.KEY_RELAY_NODE_ID, "").orEmpty().trim().lowercase(Locale.US)
        val relayFp = prefs.getString(AgyChatApp.KEY_RELAY_PC_FP, "").orEmpty().trim().lowercase(Locale.US)
        val relayDevId = prefs.getString(AgyChatApp.KEY_RELAY_DEVICE_ID, "").orEmpty().trim()
        val relayPcName = prefs.getString(AgyChatApp.KEY_RELAY_PC_NAME, "").orEmpty().trim()
        val targetAddr = prefs.getString(AgyChatApp.KEY_TARGET_ADDR, "").orEmpty().trim()
        val targetHost = prefs.getString(AgyChatApp.KEY_TARGET_HOST, "").orEmpty().trim()
        val directUrl = prefs.getString(AgyChatApp.KEY_DIRECT_URL, "").orEmpty().trim()
        val hostname = prefs.getString(AgyChatApp.KEY_HOSTNAME, AgyChatApp.DEFAULT_HOSTNAME).orEmpty().trim()
            .ifBlank { AgyChatApp.DEFAULT_HOSTNAME }
        val launchCmd = prefs.getString(AgyChatApp.KEY_LAUNCH_CMD, AgyChatApp.DEFAULT_LAUNCH_CMD).orEmpty().trim()
            .ifBlank { AgyChatApp.DEFAULT_LAUNCH_CMD }
        val launchArgs = prefs.getString(AgyChatApp.KEY_LAUNCH_ARGS, "").orEmpty().trim()
        val launchCwd = prefs.getString(AgyChatApp.KEY_LAUNCH_CWD, "").orEmpty().trim()
        val mode = ConnectionMode.fromPref(prefs.getString(AgyChatApp.KEY_CONN_MODE, ConnectionMode.TSNET.prefValue))

        val hasAnyLegacy = relayUrl.isNotBlank() || relayNode.isNotBlank() || targetAddr.isNotBlank() || directUrl.isNotBlank()
        if (!hasAnyLegacy) {
            prefs.edit().putString(KEY_HOSTS_V1, "[]").commit()
            return
        }

        val legacyId = newHostId()
        val legacySecretFile = File(File(ctx.noBackupFilesDir, "relay-state"), "relay-secret.json")
        if (legacySecretFile.exists()) {
            val tok = runCatching {
                JSONObject(legacySecretFile.readText(Charsets.UTF_8)).optString("relay_token", "")
            }.getOrDefault("")
            if (tok.isNotEmpty()) {
                // Step 1: Atomically write per-host secret first; abort migration on failure so next launch retries.
                if (!writeHostSecretAtomic(ctx, legacyId, tok)) {
                    DiagLogStore.log("HostStore", "legacy secret migration failed; deferring to next launch")
                    return
                }
            }
        }

        val profile = HostProfile(
            id = legacyId,
            name = defaultNameFor(mode, relayPcName, relayNode, targetAddr, targetHost, directUrl),
            osHint = "",
            mode = mode,
            relayUrl = relayUrl,
            relayNodeId = relayNode,
            relayPcFp = relayFp,
            relayDeviceId = relayDevId,
            tsTargetAddr = targetAddr,
            tsTargetHost = targetHost,
            tsHostname = hostname,
            directUrl = directUrl,
            launchCmd = launchCmd,
            launchArgs = launchArgs,
            launchCwd = launchCwd,
            lastUsedAt = System.currentTimeMillis()
        )
        val arr = JSONArray().put(profileToJson(profile))
        // Step 2: Synchronous commit() before removing legacy secret file.
        val committed = prefs.edit()
            .putString(KEY_HOSTS_V1, arr.toString())
            .putString(KEY_ACTIVE_HOST_ID, legacyId)
            .putString(KEY_MIGRATED_LEGACY_HOST_ID, legacyId)
            .commit()
        if (committed) {
            migratedLegacyHostId = legacyId
            if (legacySecretFile.exists()) {
                runCatching { legacySecretFile.delete() }
            }
            DiagLogStore.log("HostStore", "migrated legacy host to id=$legacyId name=${profile.name}")
        }
    }

    private fun loadFromPrefsLocked(prefs: SharedPreferences) {
        hosts.clear()
        val raw = prefs.getString(KEY_HOSTS_V1, "[]").orEmpty()
        runCatching {
            val arr = JSONArray(raw)
            val seen = HashSet<String>()
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                val p = runCatching { jsonToProfile(obj) }.getOrNull() ?: continue
                if (isValidHostId(p.id) && seen.add(p.id)) {
                    hosts.add(p)
                }
            }
        }
        val savedActive = prefs.getString(KEY_ACTIVE_HOST_ID, "").orEmpty()
        activeId = when {
            savedActive.isNotBlank() && hosts.any { it.id == savedActive } -> savedActive
            hosts.isNotEmpty() -> hosts.first().id
            else -> ""
        }
    }

    private fun persistLocked() {
        val prefs = prefsRef ?: return
        val arr = JSONArray()
        hosts.forEach { arr.put(profileToJson(it)) }
        prefs.edit()
            .putString(KEY_HOSTS_V1, arr.toString())
            .putString(KEY_ACTIVE_HOST_ID, activeId)
            .apply()
    }

    fun listHosts(): List<HostProfile> = synchronized(lock) {
        hosts.sortedByDescending { it.lastUsedAt }
    }

    fun getActiveHostId(): String = activeId

    fun getActiveHost(): HostProfile? = synchronized(lock) {
        hosts.firstOrNull { it.id == activeId }
    }

    fun getHost(hostId: String): HostProfile? = synchronized(lock) {
        hosts.firstOrNull { it.id == hostId }
    }

    fun isHostNoLocalCache(hostId: String): Boolean {
        if (hostId.isBlank()) return false
        return synchronized(lock) {
            hosts.firstOrNull { it.id == hostId }?.noLocalCache == true
        }
    }

    fun setHostNoLocalCache(hostId: String, noLocalCache: Boolean): HostProfile? = synchronized(lock) {
        if (hostId.isBlank()) return null
        val idx = hosts.indexOfFirst { it.id == hostId }
        if (idx < 0) return null
        val cur = hosts[idx]
        if (cur.noLocalCache == noLocalCache) return cur
        val updated = cur.copy(noLocalCache = noLocalCache)
        hosts[idx] = updated
        persistLocked()
        updated
    }

    fun setActiveHostId(hostId: String): HostProfile? = synchronized(lock) {
        val idx = hosts.indexOfFirst { it.id == hostId }
        if (idx < 0) return null
        val updated = hosts[idx].copy(lastUsedAt = System.currentTimeMillis())
        hosts[idx] = updated
        activeId = hostId
        persistLocked()
        updated
    }

    fun upsertHost(profile: HostProfile, relayTokenUpdate: String? = null, stateDir: String = ""): HostProfile = synchronized(lock) {
        val safeId = if (isValidHostId(profile.id)) profile.id else newHostId()
        val trimmedRelayUrl = profile.relayUrl.trim()
        val rawSub = profile.relaySub.trim()
        // Enforce strict official-domain isolation: clear relaySub when not RELAY, when manually
        // setting a static token, or when relayUrl does not belong to the official domain/directory.
        val resolvedSub = if (
            profile.mode == ConnectionMode.RELAY &&
            relayTokenUpdate.isNullOrBlank() &&
            rawSub.isNotEmpty() &&
            RelayAccountStore.isOfficialRelayUrl(stateDir, trimmedRelayUrl)
        ) rawSub else ""
        val clean = profile.copy(
            id = safeId,
            name = sanitizeName(profile.name, 64).ifBlank {
                defaultNameFor(profile.mode, "", profile.relayNodeId, profile.tsTargetAddr, profile.tsTargetHost, profile.directUrl)
            },
            relayUrl = trimmedRelayUrl,
            relayNodeId = profile.relayNodeId.trim().lowercase(Locale.US),
            relayPcFp = profile.relayPcFp.trim().lowercase(Locale.US),
            relayDeviceId = profile.relayDeviceId.trim(),
            relaySub = resolvedSub,
            tsTargetAddr = profile.tsTargetAddr.trim(),
            tsTargetHost = profile.tsTargetHost.trim(),
            tsHostname = profile.tsHostname.trim().ifBlank { AgyChatApp.DEFAULT_HOSTNAME },
            directUrl = profile.directUrl.trim(),
            launchCmd = profile.launchCmd.trim().ifBlank { AgyChatApp.DEFAULT_LAUNCH_CMD },
            launchArgs = profile.launchArgs.trim(),
            launchCwd = profile.launchCwd.trim(),
            lastUsedAt = if (profile.lastUsedAt > 0L) profile.lastUsedAt else System.currentTimeMillis()
        )
        if (relayTokenUpdate != null) {
            if (relayTokenUpdate.trim().startsWith("ift1.", ignoreCase = true)) {
                DiagLogStore.log("HostStore", "blocked writing official ift1 passport into per-host secret.json")
            } else {
                appContext?.let { ctx -> writeHostSecretAtomic(ctx, safeId, relayTokenUpdate) }
            }
        }
        val idx = hosts.indexOfFirst { it.id == safeId }
        if (idx >= 0) {
            hosts[idx] = clean
        } else {
            hosts.add(0, clean)
        }
        if (activeId.isBlank()) {
            activeId = safeId
        }
        persistLocked()
        clean
    }

    fun updateLaunchDefaults(hostId: String, command: String, args: String, cwd: String) = synchronized(lock) {
        val idx = hosts.indexOfFirst { it.id == hostId }
        if (idx < 0) return
        hosts[idx] = hosts[idx].copy(
            launchCmd = command.trim().ifBlank { AgyChatApp.DEFAULT_LAUNCH_CMD },
            launchArgs = args.trim(),
            launchCwd = cwd.trim()
        )
        persistLocked()
    }

    fun updateHostMetaFromServer(hostId: String, hostOs: String, hostName: String) = synchronized(lock) {
        val idx = hosts.indexOfFirst { it.id == hostId }
        if (idx < 0) return
        val cur = hosts[idx]
        val cleanOs = hostOs.trim().lowercase(Locale.US)
        val validOs = if (cleanOs in setOf("windows", "darwin", "linux")) cleanOs else ""
        var updated = cur
        if (validOs.isNotEmpty() && cur.osHint != validOs) {
            updated = updated.copy(osHint = validOs)
        }
        val cleanHostName = sanitizeName(hostName, 64)
        if (cleanHostName.isNotBlank() && (cur.name.startsWith("主机-") || cur.name == "中转主机" || cur.name == "Tailscale 主机" || cur.name == "直连主机")) {
            updated = updated.copy(name = cleanHostName)
        }
        if (updated != cur) {
            hosts[idx] = updated
            persistLocked()
        }
    }

    fun clearAllRelayDeviceIds() = synchronized(lock) {
        var changed = false
        for (i in hosts.indices) {
            if (hosts[i].relayDeviceId.isNotEmpty()) {
                hosts[i] = hosts[i].copy(relayDeviceId = "")
                changed = true
            }
        }
        if (changed) persistLocked()
    }

    /**
     * Deletes host metadata and securely wipes noBackupFilesDir/hosts/<hostId>/.
     * Returns the new active host ID (or "" if no hosts remain).
     */
    fun deleteHost(hostId: String): String = synchronized(lock) {
        val removed = hosts.removeAll { it.id == hostId }
        if (!removed) return activeId
        appContext?.let { ctx -> deleteHostSecretDirSafe(ctx, hostId) }
        if (activeId == hostId) {
            activeId = hosts.maxByOrNull { it.lastUsedAt }?.id.orEmpty()
        }
        persistLocked()
        activeId
    }

    fun getRelayToken(hostId: String): String {
        val ctx = appContext ?: return ""
        if (!isValidHostId(hostId)) return ""
        return runCatching {
            val f = hostSecretFile(ctx, hostId) ?: return ""
            val raw = SecureFileStore.readTextWithAutoMigrate(f) ?: return ""
            JSONObject(raw).optString("relay_token", "")
        }.getOrDefault("")
    }

    fun saveRelayToken(hostId: String, token: String): Boolean {
        val ctx = appContext ?: return false
        if (!isValidHostId(hostId)) return false
        if (token.trim().startsWith("ift1.", ignoreCase = true)) {
            DiagLogStore.log("HostStore", "blocked saveRelayToken for official ift1 passport")
            return false
        }
        return writeHostSecretAtomic(ctx, hostId, token)
    }

    /** Removes legacy per-host secret.json when a host migrates to official RelayAccountStore (relaySub). */
    fun clearHostSecretFile(hostId: String) {
        val ctx = appContext ?: return
        if (!isValidHostId(hostId)) return
        runCatching {
            hostSecretFile(ctx, hostId)?.let { f -> if (f.exists()) f.delete() }
        }
    }

    /**
     * Resolves the effective Relay credential with strict official-domain isolation:
     * official relaySub ONLY resolves passports.json when host.relayUrl is verified official;
     * otherwise falls back to per-host secret.json (never sends an official passport to a non-official URL).
     */
    fun resolveEffectiveRelayToken(host: HostProfile, stateDir: String = ""): String {
        if (host.mode == ConnectionMode.RELAY && host.relaySub.isNotBlank()) {
            if (!RelayAccountStore.isOfficialRelayUrl(stateDir, host.relayUrl)) {
                return ""
            }
            return RelayAccountStore.getAccount(host.relaySub)?.passport.orEmpty()
        }
        return getRelayToken(host.id)
    }

    fun normalizeUrlForDedup(raw: String, defaultScheme: String = "http"): String {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return ""
        val withScheme = if (trimmed.contains("://")) trimmed else "$defaultScheme://$trimmed"
        val uri = runCatching { Uri.parse(withScheme) }.getOrNull() ?: return trimmed.lowercase(Locale.US).trimEnd('/')
        val scheme = uri.scheme?.lowercase(Locale.US).orEmpty().ifBlank { defaultScheme }
        val host = uri.host?.lowercase(Locale.US).orEmpty()
        if (host.isEmpty()) return trimmed.lowercase(Locale.US).trimEnd('/')
        val port = when {
            uri.port > 0 -> uri.port
            scheme == "https" || scheme == "wss" -> 443
            scheme == "http" || scheme == "ws" -> 80
            else -> -1
        }
        val path = uri.path.orEmpty().trimEnd('/')
        return "$scheme://$host${if (port > 0) ":$port" else ""}$path"
    }

    fun findDuplicateForPair(parsed: AgyChatApp.ParsedPair): DuplicateHostMatch = synchronized(lock) {
        when (parsed.mode) {
            ConnectionMode.RELAY -> {
                val node = parsed.nodeId.trim().lowercase(Locale.US)
                val fp = parsed.pcFp.trim().lowercase(Locale.US)
                val byNode = hosts.firstOrNull {
                    it.mode == ConnectionMode.RELAY && it.relayNodeId.equals(node, ignoreCase = true)
                }
                if (byNode != null) {
                    if (byNode.relayPcFp.isNotBlank() && !byNode.relayPcFp.equals(fp, ignoreCase = true)) {
                        return DuplicateHostMatch.RelayFingerprintConflict(byNode, fp)
                    }
                    return DuplicateHostMatch.Exact(byNode)
                }
                DuplicateHostMatch.None
            }
            ConnectionMode.TSNET -> {
                val normTarget = normalizeUrlForDedup(parsed.targetAddr, "http")
                val existing = hosts.firstOrNull {
                    it.mode == ConnectionMode.TSNET && normalizeUrlForDedup(it.tsTargetAddr, "http") == normTarget
                }
                if (existing != null) DuplicateHostMatch.Exact(existing) else DuplicateHostMatch.None
            }
            ConnectionMode.DIRECT -> {
                val normDirect = normalizeUrlForDedup(parsed.directUrl, "https")
                val existing = hosts.firstOrNull {
                    it.mode == ConnectionMode.DIRECT && normalizeUrlForDedup(it.directUrl, "https") == normDirect
                }
                if (existing != null) DuplicateHostMatch.Exact(existing) else DuplicateHostMatch.None
            }
        }
    }

    /**
     * Checks whether an existing Relay host matches exact (nodeId, pcFp) and exact same Relay URL
     * origin+path, which is the ONLY condition under which reusing a stored relay_token is allowed.
     */
    fun findReusableRelayToken(relayUrl: String, nodeId: String, pcFp: String): String {
        val normUrl = normalizeUrlForDedup(relayUrl, "wss")
        val targetHost = synchronized(lock) {
            hosts.firstOrNull {
                it.mode == ConnectionMode.RELAY &&
                    it.relayNodeId.equals(nodeId, ignoreCase = true) &&
                    it.relayPcFp.equals(pcFp, ignoreCase = true) &&
                    normalizeUrlForDedup(it.relayUrl, "wss") == normUrl
            }
        } ?: return ""
        return getRelayToken(targetHost.id)
    }

    private fun hostsRootDir(ctx: Context): File {
        val dir = File(ctx.noBackupFilesDir, "hosts").apply { mkdirs() }
        runCatching { Os.chmod(dir.absolutePath, 0b111_000_000) } // 0700
        return dir
    }

    private fun hostDirSafe(ctx: Context, hostId: String): File? {
        if (!isValidHostId(hostId)) return null
        val root = hostsRootDir(ctx)
        val dir = File(root, hostId)
        val rootCanon = runCatching { root.canonicalPath }.getOrNull() ?: return null
        val dirCanon = runCatching { dir.canonicalPath }.getOrNull() ?: return null
        if (!dirCanon.startsWith(rootCanon + File.separator)) return null
        return dir
    }

    private fun hostSecretFile(ctx: Context, hostId: String): File? {
        val dir = hostDirSafe(ctx, hostId) ?: return null
        return File(dir, "secret.json")
    }

    private fun writeHostSecretAtomic(ctx: Context, hostId: String, token: String): Boolean {
        return runCatching {
            val dir = hostDirSafe(ctx, hostId) ?: throw IOException("invalid hostId")
            dir.mkdirs()
            runCatching { Os.chmod(dir.absolutePath, 0b111_000_000) }
            val dst = File(dir, "secret.json")
            val obj = JSONObject().put("relay_token", token.trim())
            SecureFileStore.writeTextAtomic0600(dst, obj.toString())
        }.getOrDefault(false)
    }

    private fun deleteHostSecretDirSafe(ctx: Context, hostId: String) {
        runCatching {
            val dir = hostDirSafe(ctx, hostId) ?: return
            if (dir.exists()) {
                dir.deleteRecursively()
            }
        }
    }

    private fun profileToJson(p: HostProfile): JSONObject = JSONObject().apply {
        put("id", p.id)
        put("name", p.name)
        put("os_hint", p.osHint)
        put("mode", p.mode.prefValue)
        put("relay_url", p.relayUrl)
        put("relay_node_id", p.relayNodeId)
        put("relay_pc_fp", p.relayPcFp)
        put("relay_device_id", p.relayDeviceId)
        put("relay_sub", p.relaySub)
        put("ts_target_addr", p.tsTargetAddr)
        put("ts_target_host", p.tsTargetHost)
        put("ts_hostname", p.tsHostname)
        put("direct_url", p.directUrl)
        put("launch_cmd", p.launchCmd)
        put("launch_args", p.launchArgs)
        put("launch_cwd", p.launchCwd)
        put("last_used_at", p.lastUsedAt)
        put("no_local_cache", p.noLocalCache)
    }

    private fun jsonToProfile(o: JSONObject): HostProfile {
        val id = o.optString("id", "").trim()
        val mode = ConnectionMode.fromPref(o.optString("mode", ConnectionMode.TSNET.prefValue))
        return HostProfile(
            id = id,
            name = sanitizeName(o.optString("name", ""), 64),
            osHint = o.optString("os_hint", "").trim().lowercase(Locale.US),
            mode = mode,
            relayUrl = o.optString("relay_url", "").trim(),
            relayNodeId = o.optString("relay_node_id", "").trim().lowercase(Locale.US),
            relayPcFp = o.optString("relay_pc_fp", "").trim().lowercase(Locale.US),
            relayDeviceId = o.optString("relay_device_id", "").trim(),
            relaySub = o.optString("relay_sub", "").trim(),
            tsTargetAddr = o.optString("ts_target_addr", "").trim(),
            tsTargetHost = o.optString("ts_target_host", "").trim(),
            tsHostname = o.optString("ts_hostname", AgyChatApp.DEFAULT_HOSTNAME).trim()
                .ifBlank { AgyChatApp.DEFAULT_HOSTNAME },
            directUrl = o.optString("direct_url", "").trim(),
            launchCmd = o.optString("launch_cmd", AgyChatApp.DEFAULT_LAUNCH_CMD).trim()
                .ifBlank { AgyChatApp.DEFAULT_LAUNCH_CMD },
            launchArgs = o.optString("launch_args", "").trim(),
            launchCwd = o.optString("launch_cwd", "").trim(),
            lastUsedAt = o.optLong("last_used_at", 0L),
            noLocalCache = o.optBoolean("no_local_cache", false)
        )
    }
}
