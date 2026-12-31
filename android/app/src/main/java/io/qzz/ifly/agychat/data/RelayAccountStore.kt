package io.qzz.ifly.agychat.data

import android.content.Context
import android.net.Uri
import android.os.SystemClock
import android.system.Os
import android.util.Base64
import io.qzz.ifly.agychat.tsnet.TsnetBridge
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject
import java.io.File
import java.security.MessageDigest
import java.security.SecureRandom
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

data class RelayAccountEntry(
    val sub: String,
    val passport: String,
    val tier: String,
    val maxHosts: Int,
    val iat: Long,
    val exp: Long,
    val jti: String = ""
) {
    fun isExpired(nowSec: Long = System.currentTimeMillis() / 1000L): Boolean = exp <= nowSec
    fun remainingSec(nowSec: Long = System.currentTimeMillis() / 1000L): Long = (exp - nowSec).coerceAtLeast(0L)
}

data class PendingPkceSession(
    val codeVerifier: String,
    val codeChallenge: String,
    val mobileNonce: String,
    val expiresAtMs: Long
)

data class AuthOpResult(
    val ok: Boolean,
    val account: RelayAccountEntry? = null,
    val code: String = "",
    val error: String = ""
)

/**
 * Multi-account official Relay passport store (noBackupFilesDir/relay-account/passports.json, 0600 atomic write),
 * in-memory PKCE + mobile_nonce session guard, App QR approval, and weekly jittered background auto-renew.
 */
object RelayAccountStore {
    const val AUTH_BASE_URL = "https://auth.ifly.qzz.io"
    const val DEFAULT_OFFICIAL_RELAY_URL = "wss://relay-term.ifly.qzz.io:18445/v1"

    private const val AUTO_RENEW_BASE_SEC = 7L * 86400L
    private const val AUTO_RENEW_JITTER_MAX_SEC = 48L * 3600L
    private const val AUTO_RENEW_EARLY_MARGIN_SEC = 30L * 86400L
    private const val AUTO_RENEW_MIN_AGE_SEC = 86400L
    private const val PKCE_TTL_MS = 5L * 60_000L

    private val USER_CODE_RE = Regex("^[A-Z2-9]{4}-[A-Z2-9]{4}$")
    private val JSON_MEDIA = "application/json; charset=utf-8".toMediaType()
    private val rng = SecureRandom()
    private val lock = Any()

    @Volatile
    private var appContext: Context? = null

    private var primarySub: String = ""
    private var renewSeed: String = ""
    private var loadFailedDueToStoreError: Boolean = false
    private val accounts = LinkedHashMap<String, RelayAccountEntry>()
    private val backoffUntilSec = ConcurrentHashMap<String, Long>()
    private val renewExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "relay-auto-renew").apply { isDaemon = true }
    }

    @Volatile
    private var pendingPkce: PendingPkceSession? = null

    private val httpClient: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(8, TimeUnit.SECONDS)
            .readTimeout(12, TimeUnit.SECONDS)
            .writeTimeout(8, TimeUnit.SECONDS)
            .followRedirects(false)
            .followSslRedirects(false)
            .build()
    }

    fun init(context: Context) {
        synchronized(lock) {
            appContext = context.applicationContext
            loadLocked(context.applicationContext)
        }
    }

    private fun storeFile(ctx: Context): File {
        val dir = File(ctx.noBackupFilesDir, "relay-account").apply { mkdirs() }
        runCatching { Os.chmod(dir.absolutePath, 0b111_000_000) } // 0700
        return File(dir, "passports.json")
    }

    private fun loadLocked(ctx: Context): Boolean {
        accounts.clear()
        primarySub = ""
        renewSeed = ""
        loadFailedDueToStoreError = false
        val f = storeFile(ctx)
        if (!f.exists()) return true
        return try {
            val rawText = SecureFileStore.readTextWithAutoMigrate(f) ?: return true
            if (rawText.isBlank()) return true
            val root = JSONObject(rawText)
            primarySub = root.optString("primary_sub", "").trim()
            renewSeed = root.optString("renew_seed", "").trim()
            val obj = root.optJSONObject("accounts") ?: return true
            val keys = obj.keys()
            while (keys.hasNext()) {
                val sub = keys.next().trim()
                val item = obj.optJSONObject(sub) ?: continue
                val passport = item.optString("passport", "").trim()
                if (sub.isNotEmpty() && passport.startsWith("ift1.")) {
                    accounts[sub] = RelayAccountEntry(
                        sub = sub,
                        passport = passport,
                        tier = item.optString("tier", "free"),
                        maxHosts = item.optInt("max_hosts", 3),
                        iat = item.optLong("iat", 0L),
                        exp = item.optLong("exp", 0L),
                        jti = item.optString("jti", "")
                    )
                }
            }
            if (primarySub.isEmpty() || !accounts.containsKey(primarySub)) {
                primarySub = accounts.keys.firstOrNull().orEmpty()
            }
            true
        } catch (t: Throwable) {
            // Preserve the existing ciphertext passports.json on disk: never allow background
            // operations (such as renewSeed generation) to overwrite it with an empty account map.
            loadFailedDueToStoreError = true
            DiagLogStore.log("RelayAccountStore", "load passports.json failed (preserving disk file): ${t.message}")
            false
        }
    }

    private fun persistLocked() {
        val ctx = appContext ?: return
        if (loadFailedDueToStoreError) {
            DiagLogStore.log("RelayAccountStore", "skipping persistLocked while loadFailedDueToStoreError is active")
            return
        }
        try {
            val dst = storeFile(ctx)
            val accObj = JSONObject()
            for ((sub, entry) in accounts) {
                accObj.put(sub, JSONObject().apply {
                    put("passport", entry.passport)
                    put("tier", entry.tier)
                    put("max_hosts", entry.maxHosts)
                    put("iat", entry.iat)
                    put("exp", entry.exp)
                    if (entry.jti.isNotEmpty()) put("jti", entry.jti)
                })
            }
            val root = JSONObject().apply {
                put("primary_sub", primarySub)
                if (renewSeed.isNotEmpty()) put("renew_seed", renewSeed)
                put("accounts", accObj)
            }
            if (!SecureFileStore.writeTextAtomic0600(dst, root.toString())) {
                DiagLogStore.log("RelayAccountStore", "persist passports.json failed")
            }
        } catch (t: Throwable) {
            DiagLogStore.log("RelayAccountStore", "persist passports.json failed: ${t.message}")
        }
    }

    fun getOrCreateRenewJitterSeed(): String = synchronized(lock) {
        if (renewSeed.isBlank()) {
            val b = ByteArray(16)
            rng.nextBytes(b)
            renewSeed = b.joinToString("") { "%02x".format(it) }
            if (!loadFailedDueToStoreError) {
                persistLocked()
            }
        }
        renewSeed
    }

    /**
     * Authoritative check for whether relayUrl belongs to the official iFlyTerm Relay domain/directory.
     * Official ift1 passports MUST NEVER be transmitted to any URL where this returns false.
     */
    fun isOfficialRelayUrl(stateDir: String, relayUrl: String): Boolean {
        val trimmed = relayUrl.trim()
        if (trimmed.isEmpty()) return false
        if (TsnetBridge.loaded) {
            return TsnetBridge.parsePassport("", stateDir, trimmed, "").isOfficial
        }
        val u = runCatching { Uri.parse(trimmed) }.getOrNull() ?: return false
        if (!"wss".equals(u.scheme, ignoreCase = true)) return false
        if (!u.userInfo.isNullOrEmpty() || !u.query.isNullOrEmpty() || !u.fragment.isNullOrEmpty()) return false
        val path = u.path.orEmpty().trimEnd('/')
        if (path.isNotEmpty() && path != "/v1") return false
        val host = u.host.orEmpty()
        return "relay-term.ifly.qzz.io".equals(host, ignoreCase = true) && u.port == 18445
    }

    fun getAccount(sub: String): RelayAccountEntry? = synchronized(lock) {
        if (sub.isBlank()) null else accounts[sub.trim()]
    }

    fun getPrimarySub(): String = synchronized(lock) { primarySub }

    fun getPrimaryAccount(): RelayAccountEntry? = synchronized(lock) {
        if (primarySub.isNotBlank()) accounts[primarySub] else accounts.values.firstOrNull()
    }

    fun listAccounts(): List<RelayAccountEntry> = synchronized(lock) {
        accounts.values.toList()
    }

    fun setPrimarySub(sub: String) = synchronized(lock) {
        if (accounts.containsKey(sub)) {
            primarySub = sub
            persistLocked()
        }
    }

    fun upsertAccount(entry: RelayAccountEntry, makePrimaryIfEmpty: Boolean = true): RelayAccountEntry = synchronized(lock) {
        if (loadFailedDueToStoreError) {
            // SECURITY (P1-8): Only clear loadFailedDueToStoreError when reloading previously encrypted
            // passports succeeds; if Keystore is still failing, keep existing disk ciphertext intact.
            val reloaded = appContext?.let { loadLocked(it) } ?: false
            if (reloaded) {
                loadFailedDueToStoreError = false
            }
        }
        accounts[entry.sub] = entry
        backoffUntilSec.remove(entry.sub)
        if (primarySub.isBlank() && makePrimaryIfEmpty) {
            primarySub = entry.sub
        }
        if (!loadFailedDueToStoreError) {
            persistLocked()
        }
        entry
    }

    fun removeAccount(sub: String) = synchronized(lock) {
        val removed = accounts.remove(sub) != null
        backoffUntilSec.remove(sub)
        if (primarySub == sub) {
            primarySub = accounts.keys.firstOrNull().orEmpty()
        }
        // SECURITY: Never clear loadFailedDueToStoreError or overwrite unreadable disk ciphertext
        // when removing an in-memory-only account during a Keystore transient outage.
        if (!loadFailedDueToStoreError && removed) {
            persistLocked()
        }
    }

    /**
     * Strictly validates an authorization QR URL for approving a new PC directly from the App.
     * Enforces exact https://auth.ifly.qzz.io/authorize?code=XXXX-YYYY so X-TT-Cert is never sent elsewhere.
     */
    fun parseAuthorizeQrCode(raw: String): String? {
        val u = runCatching { Uri.parse(raw.trim()) }.getOrNull() ?: return null
        if (!"https".equals(u.scheme, ignoreCase = true)) return null
        if (!u.userInfo.isNullOrEmpty() || !u.fragment.isNullOrEmpty()) return null
        if (!"auth.ifly.qzz.io".equals(u.host, ignoreCase = true)) return null
        if (u.port != -1 && u.port != 443) return null
        if (u.path != "/authorize") return null
        if (u.queryParameterNames != setOf("code")) return null
        val codeValues = u.getQueryParameters("code")
        if (codeValues.size != 1) return null
        val code = codeValues[0].trim().uppercase(Locale.US)
        return if (USER_CODE_RE.matches(code)) code else null
    }

    // =========================================================================
    // In-memory PKCE + mobile_nonce guard for iflyterm://auth deep link
    // =========================================================================

    fun createMobilePkceLoginUrl(): String = synchronized(lock) {
        val verifierBytes = ByteArray(32)
        rng.nextBytes(verifierBytes)
        val verifier = Base64.encodeToString(verifierBytes, Base64.URL_SAFE or Base64.NO_WRAP or Base64.NO_PADDING)
        val sha = MessageDigest.getInstance("SHA-256").digest(verifier.toByteArray(Charsets.US_ASCII))
        val challenge = Base64.encodeToString(sha, Base64.URL_SAFE or Base64.NO_WRAP or Base64.NO_PADDING)
        val nonceBytes = ByteArray(16)
        rng.nextBytes(nonceBytes)
        val mobileNonce = nonceBytes.joinToString("") { "%02x".format(it) }
        pendingPkce = PendingPkceSession(
            codeVerifier = verifier,
            codeChallenge = challenge,
            mobileNonce = mobileNonce,
            expiresAtMs = SystemClock.elapsedRealtime() + PKCE_TTL_MS
        )
        "$AUTH_BASE_URL/mobile/start?code_challenge=${Uri.encode(challenge)}&mobile_nonce=$mobileNonce"
    }

    fun consumePendingPkceForNonce(receivedNonce: String): String? = synchronized(lock) {
        val cur = pendingPkce ?: return null
        if (SystemClock.elapsedRealtime() > cur.expiresAtMs) {
            pendingPkce = null
            return null
        }
        val a = cur.mobileNonce
        val b = receivedNonce.trim().lowercase(Locale.US)
        if (a.length != b.length || a.isEmpty()) return null
        var diff = 0
        for (i in a.indices) diff = diff or (a[i].code xor b[i].code)
        if (diff != 0) return null
        pendingPkce = null
        cur.codeVerifier
    }

    private fun parseIssuedAccountFromJson(bodyText: String, stateDir: String): RelayAccountEntry? {
        val obj = runCatching { JSONObject(bodyText) }.getOrNull() ?: return null
        val passport = obj.optString("passport", "").trim()
        if (!passport.startsWith("ift1.")) return null
        var meta = TsnetBridge.parsePassport(passport, stateDir, DEFAULT_OFFICIAL_RELAY_URL, "")
        if (!meta.trustEnforced || (!meta.ok && !meta.sigVerified && meta.isPassport)) {
            TsnetBridge.syncRelayDirectory(stateDir)
            meta = TsnetBridge.parsePassport(passport, stateDir, DEFAULT_OFFICIAL_RELAY_URL, "")
        }
        if (!meta.ok || !meta.trustEnforced || !meta.sigVerified || meta.scope != "full" || meta.expired || meta.sub.isBlank()) return null
        return RelayAccountEntry(
            sub = meta.sub,
            passport = passport,
            tier = meta.tier,
            maxHosts = meta.maxHosts,
            iat = meta.iat,
            exp = meta.exp,
            jti = meta.jti
        )
    }

    fun exchangeMobilePkce(stateDir: String, exchange: String, codeVerifier: String, mobileNonce: String): AuthOpResult {
        val payload = JSONObject().apply {
            put("exchange", exchange)
            put("code_verifier", codeVerifier)
            put("mobile_nonce", mobileNonce)
        }.toString()
        val req = Request.Builder()
            .url("$AUTH_BASE_URL/v1/auth/mobile/exchange")
            .post(payload.toRequestBody(JSON_MEDIA))
            .build()
        return runCatching {
            httpClient.newCall(req).execute().use { resp ->
                val txt = resp.body?.string().orEmpty()
                if (!resp.isSuccessful) {
                    val errObj = runCatching { JSONObject(txt) }.getOrNull()
                    return AuthOpResult(
                        ok = false,
                        code = errObj?.optString("code", "").orEmpty(),
                        error = errObj?.optString("error", "登录交换失败 (HTTP ${resp.code})").orEmpty()
                    )
                }
                val entry = parseIssuedAccountFromJson(txt, stateDir)
                    ?: return AuthOpResult(ok = false, error = "服务端返回通行证校验失败")
                upsertAccount(entry)
                AuthOpResult(ok = true, account = entry)
            }
        }.getOrElse { AuthOpResult(ok = false, error = it.message ?: "网络请求失败") }
    }

    fun redeemInviteCode(stateDir: String, code: String): AuthOpResult {
        val payload = JSONObject().put("code", code.trim()).toString()
        val req = Request.Builder()
            .url("$AUTH_BASE_URL/v1/auth/invite/redeem")
            .post(payload.toRequestBody(JSON_MEDIA))
            .build()
        return runCatching {
            httpClient.newCall(req).execute().use { resp ->
                val txt = resp.body?.string().orEmpty()
                if (!resp.isSuccessful) {
                    val errObj = runCatching { JSONObject(txt) }.getOrNull()
                    return AuthOpResult(
                        ok = false,
                        code = errObj?.optString("code", "").orEmpty(),
                        error = errObj?.optString("error", "邀请码兑换失败 (HTTP ${resp.code})").orEmpty()
                    )
                }
                val entry = parseIssuedAccountFromJson(txt, stateDir)
                    ?: return AuthOpResult(ok = false, error = "服务端返回通行证校验失败")
                upsertAccount(entry)
                AuthOpResult(ok = true, account = entry)
            }
        }.getOrElse { AuthOpResult(ok = false, error = it.message ?: "网络请求失败") }
    }

    fun approveDeviceByApp(sub: String, userCode: String): AuthOpResult {
        val acc = getAccount(sub) ?: return AuthOpResult(ok = false, error = "未找到账号 $sub")
        if (acc.isExpired()) return AuthOpResult(ok = false, error = "通行证已过期，请先续期")
        val body = JSONObject().put("user_code", userCode).toString()
        val res = TsnetBridge.signedAuthPost(AUTH_BASE_URL, "/v1/auth/device/approve-by-app", body, acc.passport)
        return if (res.ok) {
            AuthOpResult(ok = true, account = acc)
        } else {
            AuthOpResult(ok = false, code = res.code, error = res.error.ifBlank { "批准失败 (HTTP ${res.status})" })
        }
    }

    fun refreshAccount(stateDir: String, sub: String): AuthOpResult {
        val acc = getAccount(sub) ?: return AuthOpResult(ok = false, error = "未找到账号 $sub")
        var res = TsnetBridge.signedAuthPost(AUTH_BASE_URL, "/v1/auth/refresh", "{}", acc.passport)
        if (!res.ok) {
            val ar = TsnetBridge.signedAuthPost(AUTH_BASE_URL, "/v1/auth/auto-renew", "{}", acc.passport)
            if (ar.ok) res = ar
        }
        if (!res.ok) {
            return AuthOpResult(ok = false, code = res.code, error = res.error.ifBlank { "刷新失败 (HTTP ${res.status})" })
        }
        val entry = parseIssuedAccountFromJson(res.body, stateDir)
            ?: return AuthOpResult(ok = false, error = "刷新返回的通行证校验失败")
        if (entry.sub != acc.sub) {
            return AuthOpResult(ok = false, error = "刷新返回的通行证账号不匹配")
        }
        upsertAccount(entry)
        return AuthOpResult(ok = true, account = entry)
    }

    fun renewAccountWithInvite(stateDir: String, sub: String, inviteCode: String): AuthOpResult {
        val acc = getAccount(sub) ?: return AuthOpResult(ok = false, error = "未找到账号 $sub")
        val body = JSONObject().put("code", inviteCode.trim()).toString()
        val res = TsnetBridge.signedAuthPost(AUTH_BASE_URL, "/v1/auth/invite/renew", body, acc.passport)
        if (!res.ok) {
            return AuthOpResult(ok = false, code = res.code, error = res.error.ifBlank { "续期失败 (HTTP ${res.status})" })
        }
        val entry = parseIssuedAccountFromJson(res.body, stateDir)
            ?: return AuthOpResult(ok = false, error = "续期返回的通行证校验失败")
        if (entry.sub != acc.sub) {
            return AuthOpResult(ok = false, error = "续期返回的通行证账号不匹配")
        }
        upsertAccount(entry)
        return AuthOpResult(ok = true, account = entry)
    }

    // =========================================================================
    // Weekly Deterministic Jitter Background Auto-Renew
    // =========================================================================

    fun deterministicJitterSec(seed: String): Long {
        val digest = MessageDigest.getInstance("SHA-256")
            .digest("iflyterm-android-renew:$seed".toByteArray(Charsets.UTF_8))
        var v = 0L
        for (i in 0 until 8) {
            v = (v shl 8) or (digest[i].toLong() and 0xffL)
        }
        val positive = v and Long.MAX_VALUE
        return positive % AUTO_RENEW_JITTER_MAX_SEC
    }

    fun shouldAutoRenew(entry: RelayAccountEntry, seed: String, nowSec: Long = System.currentTimeMillis() / 1000L): Boolean {
        if (entry.isExpired(nowSec)) return false
        val age = nowSec - entry.iat
        if (age < AUTO_RENEW_MIN_AGE_SEC) return false
        val rem = entry.exp - nowSec
        if (rem < AUTO_RENEW_EARLY_MARGIN_SEC) return true
        return age >= AUTO_RENEW_BASE_SEC + deterministicJitterSec(seed)
    }

    private val autoRenewInFlight = java.util.concurrent.atomic.AtomicBoolean(false)

    fun triggerBackgroundAutoRenewAsync(
        stateDir: String,
        deviceSeed: String,
        onAccountUpdated: (RelayAccountEntry) -> Unit
    ) {
        if (!TsnetBridge.loaded) return
        if (!autoRenewInFlight.compareAndSet(false, true)) return
        renewExecutor.execute {
            try {
                val nowSec = System.currentTimeMillis() / 1000L
                for (acc in listAccounts()) {
                    val waitUntil = backoffUntilSec[acc.sub] ?: 0L
                    if (nowSec < waitUntil) continue
                    if (!shouldAutoRenew(acc, "$deviceSeed:${acc.sub}", nowSec)) continue

                    val res = TsnetBridge.signedAuthPost(AUTH_BASE_URL, "/v1/auth/auto-renew", "{}", acc.passport)
                    if (res.ok) {
                        val updated = parseIssuedAccountFromJson(res.body, stateDir)
                        if (updated == null || updated.sub != acc.sub || updated.exp <= nowSec || updated.exp <= acc.exp || updated.jti.isBlank() || (acc.jti.isNotEmpty() && updated.jti == acc.jti)) {
                            backoffUntilSec[acc.sub] = nowSec + 6L * 3600L
                            DiagLogStore.log("RelayAuth", "auto-renew ignored non-advancing response for sub=${acc.sub}")
                            continue
                        }
                        val applied = synchronized(lock) {
                            val cur = accounts[acc.sub]
                            // Do not resurrect removed accounts or downgrade concurrently refreshed credentials.
                            if (cur == null || updated.exp < cur.exp || (updated.exp == cur.exp && cur.jti.isNotEmpty() && updated.jti == cur.jti)) {
                                false
                            } else {
                                accounts[updated.sub] = updated
                                backoffUntilSec.remove(updated.sub)
                                persistLocked()
                                true
                            }
                        }
                        if (applied) {
                            DiagLogStore.log("RelayAuth", "auto-renew succeeded for sub=${updated.sub} exp=${updated.exp}")
                            onAccountUpdated(updated)
                        }
                    } else {
                        val backoffSec = when (res.code) {
                            "star_required", "fixed_term" -> 7L * 86400L
                            "renew_cooldown", "already_renewed" -> 86400L
                            else -> 6L * 3600L
                        }
                        backoffUntilSec[acc.sub] = nowSec + backoffSec
                        DiagLogStore.log("RelayAuth", "auto-renew deferred for sub=${acc.sub}: ${res.code.ifBlank { res.error }}")
                    }
                }
            } finally {
                autoRenewInFlight.set(false)
            }
        }
    }
}
