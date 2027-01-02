package io.qzz.ifly.agychat.data

import android.app.Activity
import android.content.Context
import android.content.Intent
import android.content.pm.PackageInfo
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.provider.Settings
import android.util.Log
import android.view.View
import android.widget.Toast
import androidx.core.content.FileProvider
import com.google.android.material.snackbar.Snackbar
import io.qzz.ifly.agychat.BuildConfig
import io.qzz.ifly.agychat.DownloadManagerActivity
import io.qzz.ifly.agychat.ThemeHelper
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileInputStream
import java.net.SocketTimeoutException
import java.net.UnknownHostException
import java.security.MessageDigest
import java.util.Locale
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import javax.net.ssl.SSLException

data class ReleaseUpdateInfo(
    val versionTag: String,
    val releaseNotes: String,
    val apkName: String,
    val apkRawUrl: String,
    val apkSizeBytes: Long,
    val sha256RawUrl: String,
    val expectedSha256: String,
    val releasePageUrl: String,
    val checkedVia: String,
    val assetReleaseTag: String = "",
    val isBetaPackage: Boolean = false
) {
    fun effectiveAssetTag(): String = assetReleaseTag.ifBlank {
        versionTag.substringBefore('-').trim()
    }
}

/**
 * GitHub Release auto-updater with 3-tier HTTPS download acceleration:
 *   1. Primary Cloudflare Worker proxy (default: https://gh.ifly.qzz.io/)
 *   2. Public GitHub acceleration proxies (https://gh-proxy.com/, https://ghfast.top/)
 *   3. Direct GitHub fallback
 *
 * Security invariants:
 * - Only HTTPS proxy prefixes are permitted (never cleartext HTTP).
 * - Release asset URLs are strictly pinned to https://github.com/kegechen/iflyterm/releases/download/.
 * - Authoritative SHA-256 digests are fetched ONLY from trusted sources (primary proxy or direct GitHub)
 *   and verified Fail-Closed before launching the Android package installer.
 */
object AppUpdateManager {
    const val REPO_SLUG = "kegechen/iflyterm"
    const val DEFAULT_CF_PROXY = "https://gh.ifly.qzz.io/"
    internal const val ALLOWED_DOWNLOAD_PREFIX = "https://github.com/$REPO_SLUG/releases/download/"
    private val PUBLIC_GH_PROXIES = listOf(
        "https://gh-proxy.com/",
        "https://ghfast.top/"
    )

    private const val TAG = "AppUpdateManager"
    private const val PREF_NAME = "iflyterm_update_prefs"
    private const val KEY_LAST_CHECK_MS = "last_check_ms"
    private const val KEY_SKIPPED_VERSION = "skipped_version"
    private const val KEY_CUSTOM_PROXY = "custom_gh_proxy"
    private const val KEY_BETA_CHANNEL_ENABLED = "beta_channel_enabled"
    private const val KEY_SYNC_BETA_TO_PC_ENABLED = "sync_beta_to_pc_enabled"
    private const val KEY_PENDING_FOLLOW_BETA = "pending_follow_beta"
    private const val KEY_PC_CHANNEL_SYNCED_HOSTS = "pc_channel_synced_hosts"
    private const val KEY_PC_CHANNEL_OPT_OUT_HOSTS = "pc_channel_opt_out_hosts"
    private const val AUTO_CHECK_INTERVAL_MS = 6L * 3600L * 1000L
    private const val MAX_CHECKSUMS_SIZE = 256L * 1024L
    private const val MAX_SIGNATURE_SIZE = 4L * 1024L
    private const val MAX_ATOM_FEED_SIZE = 512L * 1024L
    private const val MAX_RELEASE_METADATA_SIZE = 2L * 1024L * 1024L
    private const val MAX_ERROR_BODY_PREVIEW_BYTES = 4L * 1024L
    private const val METADATA_ENRICH_BUDGET_MS = 3_000L
    private const val METADATA_ENRICH_MIN_REMAINING_MS = 400L
    private const val MAX_BETA_CANDIDATE_PROBES = 3

    private val safeApkNameRe = Regex("""^[A-Za-z0-9._-]+\.apk$""")
    private val whitespaceRe = Regex("""\s+""")

    private val isChecking = AtomicBoolean(false)
    private val apiEtagLock = Any()
    private var cachedReleasesApiEtag: String = ""
    private var cachedReleasesApiTags: List<String> = emptyList()

    private val checkClient: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(8, TimeUnit.SECONDS)
            .readTimeout(12, TimeUnit.SECONDS)
            .followRedirects(true)
            .followSslRedirects(false)
            .build()
    }

    private val noRedirectClient: OkHttpClient by lazy {
        checkClient.newBuilder()
            .followRedirects(false)
            .followSslRedirects(false)
            .build()
    }

    private fun prefs(context: Context) =
        context.applicationContext.getSharedPreferences(PREF_NAME, Context.MODE_PRIVATE)

    /**
     * Validates and normalizes an HTTPS proxy prefix.
     * Rejects cleartext HTTP, embedded credentials, query/fragment, or malformed hosts.
     */
    fun normalizeHttpsProxyPrefix(raw: String): String? {
        val s = raw.trim()
        if (s.isEmpty()) return ""
        if (s.any { it.isWhitespace() || it.code < 0x20 || it.code == 0x7f }) return null
        if (s.startsWith("http://", ignoreCase = true)) return null
        val candidate = if (s.startsWith("https://", ignoreCase = true)) s else "https://$s"
        val parsed = candidate.toHttpUrlOrNull() ?: return null
        if (!parsed.isHttps) return null
        if (parsed.host.isBlank()) return null
        if (parsed.username.isNotEmpty() || parsed.password.isNotEmpty()) return null
        if (parsed.query != null || parsed.fragment != null) return null
        val base = parsed.toString()
        return if (base.endsWith("/")) base else "$base/"
    }

    fun isValidCustomProxy(raw: String): Boolean = normalizeHttpsProxyPrefix(raw) != null

    fun getPrimaryProxy(context: Context): String {
        val saved = prefs(context).getString(KEY_CUSTOM_PROXY, null)?.trim()
        val raw = if (saved.isNullOrEmpty()) DEFAULT_CF_PROXY else saved
        return normalizeHttpsProxyPrefix(raw)?.ifEmpty { DEFAULT_CF_PROXY } ?: DEFAULT_CF_PROXY
    }

    fun setPrimaryProxy(context: Context, raw: String): Boolean {
        val norm = normalizeHttpsProxyPrefix(raw) ?: return false
        val ed = prefs(context).edit()
        if (norm.isEmpty()) {
            ed.remove(KEY_CUSTOM_PROXY)
        } else {
            ed.putString(KEY_CUSTOM_PROXY, norm)
        }
        ed.apply()
        return true
    }

    fun isBetaChannelEnabled(context: Context): Boolean {
        val p = prefs(context)
        return if (p.contains(KEY_BETA_CHANNEL_ENABLED)) {
            p.getBoolean(KEY_BETA_CHANNEL_ENABLED, BuildConfig.IS_VOICE_BETA)
        } else {
            BuildConfig.IS_VOICE_BETA
        }
    }

    fun setBetaChannelEnabled(context: Context, enabled: Boolean) {
        prefs(context).edit()
            .putBoolean(KEY_BETA_CHANNEL_ENABLED, enabled)
            .remove(KEY_SKIPPED_VERSION)
            .remove(KEY_LAST_CHECK_MS)
            .apply()
    }

    fun isSyncBetaToPcEnabled(context: Context): Boolean =
        prefs(context).getBoolean(KEY_SYNC_BETA_TO_PC_ENABLED, true)

    fun setSyncBetaToPcEnabled(context: Context, enabled: Boolean) {
        prefs(context).edit().putBoolean(KEY_SYNC_BETA_TO_PC_ENABLED, enabled).apply()
    }

    fun isPendingFollowBeta(context: Context): Boolean =
        prefs(context).getBoolean(KEY_PENDING_FOLLOW_BETA, false)

    fun setPendingFollowBeta(context: Context, pending: Boolean) {
        prefs(context).edit().putBoolean(KEY_PENDING_FOLLOW_BETA, pending).apply()
    }

    fun getSyncedBetaHosts(context: Context): Set<String> =
        prefs(context).getStringSet(KEY_PC_CHANNEL_SYNCED_HOSTS, emptySet())?.toSet().orEmpty()

    fun markHostBetaSynced(context: Context, hostId: String) {
        if (hostId.isBlank()) return
        val synced = getSyncedBetaHosts(context).toMutableSet().apply { add(hostId) }
        val optOut = getOptOutBetaHosts(context).toMutableSet().apply { remove(hostId) }
        prefs(context).edit()
            .putStringSet(KEY_PC_CHANNEL_SYNCED_HOSTS, synced)
            .putStringSet(KEY_PC_CHANNEL_OPT_OUT_HOSTS, optOut)
            .putBoolean(KEY_PENDING_FOLLOW_BETA, false)
            .apply()
    }

    fun unmarkHostBetaSynced(context: Context, hostId: String) {
        if (hostId.isBlank()) return
        val synced = getSyncedBetaHosts(context).toMutableSet().apply { remove(hostId) }
        prefs(context).edit()
            .putStringSet(KEY_PC_CHANNEL_SYNCED_HOSTS, synced)
            .apply()
    }

    fun getOptOutBetaHosts(context: Context): Set<String> =
        prefs(context).getStringSet(KEY_PC_CHANNEL_OPT_OUT_HOSTS, emptySet())?.toSet().orEmpty()

    fun markHostBetaOptOut(context: Context, hostId: String) {
        if (hostId.isBlank()) return
        val synced = getSyncedBetaHosts(context).toMutableSet().apply { remove(hostId) }
        val optOut = getOptOutBetaHosts(context).toMutableSet().apply { add(hostId) }
        prefs(context).edit()
            .putStringSet(KEY_PC_CHANNEL_SYNCED_HOSTS, synced)
            .putStringSet(KEY_PC_CHANNEL_OPT_OUT_HOSTS, optOut)
            .apply()
    }

    fun clearHostBetaOptOut(context: Context, hostId: String) {
        if (hostId.isBlank()) return
        val optOut = getOptOutBetaHosts(context).toMutableSet().apply { remove(hostId) }
        prefs(context).edit()
            .putStringSet(KEY_PC_CHANNEL_OPT_OUT_HOSTS, optOut)
            .apply()
    }

    internal data class ProxyTier(val prefix: String, val label: String, val trustedForMetadata: Boolean)

    internal fun buildProxyTiersForConfig(customProxyRaw: String?): List<ProxyTier> {
        val out = mutableListOf<ProxyTier>()
        val seen = mutableSetOf<String>()
        val customNorm = normalizeHttpsProxyPrefix(customProxyRaw.orEmpty()).orEmpty()
        val defaultNorm = normalizeHttpsProxyPrefix(DEFAULT_CF_PROXY).orEmpty()
        if (customNorm.isNotEmpty() && !customNorm.equals(defaultNorm, ignoreCase = true)) {
            if (seen.add(customNorm.lowercase(Locale.ROOT))) {
                val host = customNorm.toHttpUrlOrNull()?.host.orEmpty().ifBlank { customNorm }
                // Security invariant: custom_gh_proxy is acceleration-only and NEVER trusted for
                // unsigned metadata; SHA256SUMS.txt MUST still pass Ed25519 signature verification.
                out.add(ProxyTier(customNorm, "自定义代理 ($host)", trustedForMetadata = false))
            }
        }
        if (defaultNorm.isNotEmpty() && seen.add(defaultNorm.lowercase(Locale.ROOT))) {
            val host = defaultNorm.toHttpUrlOrNull()?.host.orEmpty().ifBlank { defaultNorm }
            out.add(ProxyTier(defaultNorm, "$host 加速", trustedForMetadata = true))
        }
        for (pub in PUBLIC_GH_PROXIES) {
            val norm = normalizeHttpsProxyPrefix(pub).orEmpty()
            if (norm.isNotEmpty() && seen.add(norm.lowercase(Locale.ROOT))) {
                val host = norm.toHttpUrlOrNull()?.host.orEmpty().ifBlank { norm }
                out.add(ProxyTier(norm, "公共代理 ($host)", trustedForMetadata = false))
            }
        }
        out.add(ProxyTier("", "GitHub 直连", trustedForMetadata = true))
        return out
    }

    internal fun buildProxyTiers(context: Context): List<ProxyTier> {
        val saved = prefs(context).getString(KEY_CUSTOM_PROXY, null)?.trim()
        return buildProxyTiersForConfig(saved)
    }

    internal fun buildTierUrl(prefix: String, rawGithubUrl: String): String {
        return if (prefix.isEmpty()) rawGithubUrl else prefix + rawGithubUrl
    }

    internal fun isSafeApkName(name: String): Boolean =
        safeApkNameRe.matches(name) && !name.contains("..")

    internal fun isSafeReleaseTag(tag: String): Boolean =
        UpdateChannelLogic.isSafeBetaReleaseTag(tag)

    internal fun isSafeStableReleaseTag(tag: String): Boolean =
        UpdateChannelLogic.isSafeStableReleaseTag(tag)

    internal fun isSafeApkVersionTag(tag: String): Boolean =
        UpdateChannelLogic.isSafeBetaReleaseTag(tag)

    internal fun isValidHexSha256(sha: String): Boolean =
        sha.length == 64 && sha.all { it in '0'..'9' || it in 'a'..'f' || it in 'A'..'F' }

    internal fun isValidReleaseAssetUrl(rawUrl: String, tag: String, assetName: String): Boolean {
        val cleanTag = tag.trim()
        val cleanAsset = assetName.trim()
        if (!isSafeReleaseTag(cleanTag) || cleanAsset.isEmpty()) return false
        if (cleanAsset.contains('/') || cleanAsset.contains('\\') || cleanAsset.contains("..")) return false
        if (rawUrl.contains("..") || rawUrl.any { it == '\r' || it == '\n' || it == '\u0000' || it == '\\' }) {
            return false
        }
        val parsed = rawUrl.toHttpUrlOrNull() ?: return false
        if (!parsed.isHttps || !parsed.host.equals("github.com", ignoreCase = true)) return false
        if (parsed.username.isNotEmpty() || parsed.password.isNotEmpty()) return false
        if (parsed.query != null || parsed.fragment != null) return false
        val expected = "$ALLOWED_DOWNLOAD_PREFIX$cleanTag/$cleanAsset"
        return rawUrl == expected && parsed.toString() == expected
    }

    fun isNewerVersion(remoteTag: String, currentVersion: String): Boolean {
        return (compareSemver(remoteTag, currentVersion) ?: return false) > 0
    }

    internal fun compareSemver(remoteTag: String, currentVersion: String): Int? =
        UpdateChannelLogic.compareSemverFull(remoteTag, currentVersion)

    internal fun shouldOfferUpdate(
        remoteInfo: ReleaseUpdateInfo,
        currentVersion: String,
        currentIsBeta: Boolean,
        wantBeta: Boolean
    ): Boolean = UpdateChannelLogic.shouldOfferAndroidUpdate(
        remoteVersionTag = remoteInfo.versionTag,
        remoteAssetTag = remoteInfo.effectiveAssetTag(),
        remoteIsBeta = remoteInfo.isBetaPackage,
        currentVersion = currentVersion,
        currentIsBeta = currentIsBeta,
        wantBeta = wantBeta
    )

    private fun parseSemver(raw: String): IntArray? {
        val p = UpdateChannelLogic.parseSemverFull(raw) ?: return null
        return intArrayOf(p.major, p.minor, p.patch)
    }

    private sealed class ReleaseFetchResult {
        data class Success(val info: ReleaseUpdateInfo) : ReleaseFetchResult()
        data class Failure(val userMessage: String) : ReleaseFetchResult()
    }

    private sealed class BoundedReadResult {
        data class Ok(val text: String) : BoundedReadResult()
        object TooLarge : BoundedReadResult()
        data class Failed(val reason: String) : BoundedReadResult()
    }

    private sealed class BoundedBytesResult {
        data class Ok(val bytes: ByteArray) : BoundedBytesResult()
        object TooLarge : BoundedBytesResult()
        data class Failed(val reason: String) : BoundedBytesResult()
    }

    private sealed class VerifiedSumsResult {
        data class Ok(val text: String, val resolvedReleaseTag: String = "") : VerifiedSumsResult()
        data class Failure(val reason: String, val rateLimited: Boolean = false) : VerifiedSumsResult()
    }

    data class ApkVerifyResult(
        val ok: Boolean,
        val error: String = ""
    )

    fun checkAndPromptIfNeeded(
        activity: Activity,
        scope: CoroutineScope,
        manual: Boolean
    ) {
        val appCtx = activity.applicationContext
        val p = prefs(appCtx)
        val preferBeta = isBetaChannelEnabled(appCtx)
        val now = System.currentTimeMillis()
        if (!manual) {
            val last = p.getLong(KEY_LAST_CHECK_MS, 0L)
            if (now - last < AUTO_CHECK_INTERVAL_MS) return
        }
        if (!isChecking.compareAndSet(false, true)) {
            if (manual) Toast.makeText(activity, "正在检查更新，请稍候...", Toast.LENGTH_SHORT).show()
            return
        }
        if (manual) {
            val checkingMsg = if (preferBeta && !BuildConfig.IS_VOICE_BETA) {
                "正在检查体验版 (Beta) 更新..."
            } else {
                "正在检查新版本..."
            }
            Toast.makeText(activity, checkingMsg, Toast.LENGTH_SHORT).show()
        }

        val currentVer = BuildConfig.VERSION_NAME
        val currentIsBeta = BuildConfig.IS_VOICE_BETA
        val skippedForAuto = if (manual) "" else p.getString(KEY_SKIPPED_VERSION, "").orEmpty()

        scope.launch {
            try {
                val outcome = withContext(Dispatchers.IO) {
                    fetchLatestRelease(appCtx, currentVer, currentIsBeta, preferBeta, skippedForAuto)
                }
                if (outcome is ReleaseFetchResult.Success && preferBeta == isBetaChannelEnabled(appCtx)) {
                    p.edit().putLong(KEY_LAST_CHECK_MS, System.currentTimeMillis()).apply()
                }
                if (activity.isFinishing || activity.isDestroyed) return@launch
                when (outcome) {
                    is ReleaseFetchResult.Failure -> {
                        if (manual) {
                            Toast.makeText(activity, outcome.userMessage, Toast.LENGTH_LONG).show()
                        }
                        return@launch
                    }
                    is ReleaseFetchResult.Success -> {
                        if (preferBeta != isBetaChannelEnabled(appCtx)) {
                            return@launch
                        }
                        val result = outcome.info
                        if (!shouldOfferUpdate(result, currentVer, currentIsBeta, preferBeta)) {
                            if (manual) {
                                val msg = when {
                                    currentIsBeta && !preferBeta ->
                                        "已切回正式版通道，当前体验版不会降级，下个正式版发布时将自动回归（当前 v$currentVer）"
                                    !currentIsBeta && preferBeta && !result.isBetaPackage ->
                                        "当前已是最新版本（v$currentVer），最新发行版暂未提供体验包"
                                    preferBeta ->
                                        "当前已是最新体验版（v$currentVer）"
                                    else ->
                                        "当前已是最新版本（v$currentVer）"
                                }
                                Toast.makeText(
                                    activity,
                                    msg,
                                    if (currentIsBeta && !preferBeta) Toast.LENGTH_LONG else Toast.LENGTH_SHORT
                                ).show()
                            }
                            return@launch
                        }

                        val skipped = p.getString(KEY_SKIPPED_VERSION, "").orEmpty()
                        if (!manual && skipped.equals(result.versionTag, ignoreCase = true)) {
                            return@launch
                        }

                        showUpdateDialog(activity, scope, result)
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } finally {
                isChecking.set(false)
            }
        }
    }

    /**
     * Fetch release metadata ONLY via `trustedForMetadata == true` tiers (default CF Worker -> direct GitHub)
     * so untrusted proxies can never forge or replay release metadata / checksums.
     *
     * Beta channel (`preferBeta == true`):
     *   Stage 1A (zero REST API rate limit): `releases.atom` XML feed (512 KiB cap)
     *   Stage 1B (conditional ETag fallback): `api.github.com/repos/.../releases?per_page=10`
     *   Stage 2 (Fail-Closed Ed25519 + Top-3 incomplete-release skip): verify `SHA256SUMS.txt` + `.sig`
     *            for each top SemVer candidate and lock `assetReleaseTag = tag`.
     *   Stage 1C (fallback): fall back to Stable discovery so Beta is never worse than Stable.
     *
     * Stable channel (`preferBeta == false`):
     *   Stage 1A: `/releases/latest` 3xx redirect -> fixed tag -> verified `SHA256SUMS.txt` + `.sig`
     *   Stage 1B: `/releases/latest/download/SHA256SUMS.txt` -> resolve final tag from redirect URL + `.sig`
     *   Stage 1C: `api.github.com/repos/.../releases/latest`
     */
    private fun fetchLatestRelease(
        context: Context,
        currentVersion: String = BuildConfig.VERSION_NAME,
        currentIsBeta: Boolean = BuildConfig.IS_VOICE_BETA,
        preferBeta: Boolean = false,
        skippedVersion: String = ""
    ): ReleaseFetchResult {
        val allTiers = buildProxyTiers(context)
        val trustedTiers = allTiers.filter { it.trustedForMetadata }
        if (trustedTiers.isEmpty()) {
            return ReleaseFetchResult.Failure(
                userMessage = "检查更新失败：未配置可信 HTTPS 更新通道"
            )
        }
        val ua = "iFlyTerm-Android/${BuildConfig.VERSION_NAME}"
        val failureReasons = mutableListOf<String>()
        var hitRateLimit = false

        fun maybeEnrich(baseInfo: ReleaseUpdateInfo): ReleaseUpdateInfo {
            val needsEnrich = shouldOfferUpdate(baseInfo, currentVersion, currentIsBeta, preferBeta) &&
                !skippedVersion.equals(baseInfo.versionTag, ignoreCase = true)
            return if (needsEnrich) enrichReleaseMetadataBestEffort(trustedTiers, ua, baseInfo) else baseInfo
        }

        // ── Beta channel Stage 1 + Stage 2 (Atom -> ETag API -> Top-3 Ed25519 Fail-Closed) ──
        if (preferBeta) {
            val discoveredTags = discoverBetaCandidateTags(trustedTiers, ua, failureReasons) { hitRateLimit = true }
            val probes = UpdateChannelLogic.selectCandidateTagsToProbe(
                sortedDescTags = discoveredTags,
                currentVersion = currentVersion,
                currentIsBeta = currentIsBeta,
                preferBeta = true,
                maxProbes = MAX_BETA_CANDIDATE_PROBES
            )
            for (tag in probes) {
                val sumsRawUrl = "$ALLOWED_DOWNLOAD_PREFIX$tag/SHA256SUMS.txt"
                var verifiedForTag: ReleaseUpdateInfo? = null
                for (tier in trustedTiers) {
                    when (val res = fetchVerifiedSha256Sums(tier, sumsRawUrl, ua)) {
                        is VerifiedSumsResult.Failure -> {
                            if (res.rateLimited) hitRateLimit = true
                            failureReasons.add("[$tag] ${res.reason}")
                        }
                        is VerifiedSumsResult.Ok -> {
                            val parsed = parseFromSha256Sums(
                                text = res.text,
                                checkedVia = tier.label,
                                preferBeta = true,
                                sourceReleaseTag = tag
                            )
                            if (parsed != null) {
                                DiagLogStore.log(
                                    "Update",
                                    "Verified Beta candidate $tag (Ed25519 OK) via ${tier.label}: ${parsed.apkName} (beta=${parsed.isBetaPackage})"
                                )
                                verifiedForTag = parsed
                                break
                            }
                            // Release is incomplete or lacks VoiceBeta APK: fail-closed skip to next candidate.
                            DiagLogStore.log(
                                "Update",
                                "Skipping incomplete Beta candidate $tag via ${tier.label}: missing matching VoiceBeta APK"
                            )
                            failureReasons.add("[$tag] 未包含可用的体验版安装包，已跳过")
                            break
                        }
                    }
                }
                if (verifiedForTag != null) {
                    return ReleaseFetchResult.Success(maybeEnrich(verifiedForTag))
                }
            }
        }

        // ── Stable channel (or Beta fallback so Beta is never worse than Stable) ──
        // Stage 1A: Probe `/releases/latest` 3xx redirect to lock exact `sourceReleaseTag` (zero API rate limit).
        val latestRedirectTag = resolveLatestStableTagViaRedirect(trustedTiers, ua, failureReasons) { hitRateLimit = true }
        if (latestRedirectTag != null) {
            val sumsRawUrl = "$ALLOWED_DOWNLOAD_PREFIX$latestRedirectTag/SHA256SUMS.txt"
            for (tier in trustedTiers) {
                when (val res = fetchVerifiedSha256Sums(tier, sumsRawUrl, ua)) {
                    is VerifiedSumsResult.Failure -> {
                        if (res.rateLimited) hitRateLimit = true
                        failureReasons.add(res.reason)
                    }
                    is VerifiedSumsResult.Ok -> {
                        val parsed = parseFromSha256Sums(
                            text = res.text,
                            checkedVia = tier.label,
                            preferBeta = preferBeta,
                            sourceReleaseTag = latestRedirectTag
                        )
                        if (parsed != null) {
                            DiagLogStore.log(
                                "Update",
                                "Verified Stable tag $latestRedirectTag (Ed25519 OK) via ${tier.label}: ${parsed.versionTag} (beta=${parsed.isBetaPackage})"
                            )
                            return ReleaseFetchResult.Success(maybeEnrich(parsed))
                        }
                        failureReasons.add("${tier.label} 校验清单未包含有效安装包条目")
                    }
                }
            }
        }

        // Stage 1B: Direct `/releases/latest/download/SHA256SUMS.txt` resolving exact release tag from final URL.
        val sumsLatestRawUrl = "https://github.com/$REPO_SLUG/releases/latest/download/SHA256SUMS.txt"
        for (tier in trustedTiers) {
            when (val res = fetchVerifiedSha256Sums(tier, sumsLatestRawUrl, ua)) {
                is VerifiedSumsResult.Failure -> {
                    if (res.rateLimited) hitRateLimit = true
                    failureReasons.add(res.reason)
                }
                is VerifiedSumsResult.Ok -> {
                    val resolvedTag = res.resolvedReleaseTag.takeIf { isSafeStableReleaseTag(it) }
                        ?: UpdateChannelLogic.extractStableReleaseTagFromVerifiedSums(res.text)
                    if (resolvedTag != null) {
                        val parsed = parseFromSha256Sums(
                            text = res.text,
                            checkedVia = tier.label,
                            preferBeta = preferBeta,
                            sourceReleaseTag = resolvedTag
                        )
                        if (parsed != null) {
                            DiagLogStore.log(
                                "Update",
                                "Verified SHA256SUMS (Ed25519 OK) via ${tier.label}: ${parsed.versionTag} @ $resolvedTag (beta=${parsed.isBetaPackage})"
                            )
                            return ReleaseFetchResult.Success(maybeEnrich(parsed))
                        }
                    }
                    failureReasons.add("${tier.label} 校验清单未解析出有效发行标签或安装包")
                }
            }
        }

        // Stage 1C: Last-resort fallback: GitHub Releases API via trusted tiers ONLY.
        val apiRawUrl = "https://api.github.com/repos/$REPO_SLUG/releases/latest"
        for (tier in trustedTiers) {
            val reqUrl = buildTierUrl(tier.prefix, apiRawUrl)
            if (reqUrl.toHttpUrlOrNull()?.isHttps != true) {
                failureReasons.add("${tier.label} GitHub API URL 非 HTTPS")
                continue
            }
            try {
                val req = Request.Builder()
                    .url(reqUrl)
                    .header("User-Agent", ua)
                    .header("Accept", "application/vnd.github+json")
                    .build()
                checkClient.newCall(req).execute().use { resp ->
                    if (isHttpsDowngradeRedirect(resp) || hasNonHttpsHop(resp)) {
                        failureReasons.add("${tier.label} GitHub API 拒绝非 HTTPS 重定向 (HTTP ${resp.code})")
                        return@use
                    }
                    if (!resp.isSuccessful) {
                        val preview = readErrorPreviewIfNeeded(resp)
                        if (isRateLimitResponse(resp, preview)) hitRateLimit = true
                        failureReasons.add(describeHttpFailure(tier.label, "GitHub API", resp, preview))
                        return@use
                    }
                    when (val readRes = readBodyTextBounded(resp, MAX_RELEASE_METADATA_SIZE)) {
                        BoundedReadResult.TooLarge -> {
                            failureReasons.add("${tier.label} GitHub API 元数据超过安全大小上限")
                            return@use
                        }
                        is BoundedReadResult.Failed -> {
                            failureReasons.add("${tier.label} GitHub API 读取失败：${readRes.reason}")
                            return@use
                        }
                        is BoundedReadResult.Ok -> {
                            if (readRes.text.isBlank()) {
                                failureReasons.add("${tier.label} GitHub API 返回空响应")
                                return@use
                            }
                            val parsed = parseReleaseApiJson(
                                bodyStr = readRes.text,
                                checkedVia = tier.label,
                                preferBeta = preferBeta,
                                allowPrerelease = false
                            )
                            if (parsed != null) {
                                // Enforce Fail-Closed Ed25519 verification on the discovered tag's SHA256SUMS.txt
                                val verified = fetchVerifiedSha256Sums(tier, parsed.sha256RawUrl, ua)
                                if (verified is VerifiedSumsResult.Ok) {
                                    val verifiedInfo = parseFromSha256Sums(
                                        text = verified.text,
                                        checkedVia = tier.label,
                                        preferBeta = preferBeta,
                                        sourceReleaseTag = parsed.effectiveAssetTag()
                                    )
                                    if (verifiedInfo != null) {
                                        val merged = verifiedInfo.copy(
                                            releaseNotes = parsed.releaseNotes.ifBlank { verifiedInfo.releaseNotes },
                                            apkSizeBytes = if (parsed.apkName.equals(verifiedInfo.apkName, ignoreCase = true) && parsed.apkSizeBytes > 0L) {
                                                parsed.apkSizeBytes
                                            } else {
                                                verifiedInfo.apkSizeBytes
                                            }
                                        )
                                        DiagLogStore.log("Update", "Fallback API + Ed25519 verified via ${tier.label}: ${merged.versionTag}")
                                        return ReleaseFetchResult.Success(merged)
                                    }
                                }
                                failureReasons.add("${tier.label} GitHub API 候选签名校验未通过")
                                return@use
                            }
                            failureReasons.add("${tier.label} GitHub API 元数据校验未通过")
                        }
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (t: Throwable) {
                failureReasons.add("${tier.label} GitHub API 失败：${describeThrowable(t)}")
            }
        }

        val detailSummary = if (failureReasons.isNotEmpty()) {
            failureReasons.joinToString("；")
        } else {
            "所有可信通道均未返回有效版本信息"
        }
        Log.w(TAG, "检查更新失败，全部可信通道均不可用：$detailSummary")
        DiagLogStore.log("Update", "All update check channels failed: $detailSummary")

        val compactSummary = summarizeFailuresForUser(failureReasons)
        val userMessage = if (hitRateLimit) {
            if (compactSummary.isNotBlank()) {
                "检查更新失败：GitHub API 触发频率限制 (HTTP 403/429)（$compactSummary）"
            } else {
                "检查更新失败：校验清单获取失败且 GitHub API 触发频率限制 (HTTP 403/429)，请稍后重试"
            }
        } else if (compactSummary.isNotBlank()) {
            "检查更新失败：$compactSummary"
        } else {
            "检查更新失败，请稍后重试"
        }
        return ReleaseFetchResult.Failure(userMessage = userMessage)
    }

    /**
     * Best-effort enrichment of releaseNotes and apkSizeBytes for a fixed release tag within a strict 3s total budget.
     * Any HTTP 403 rate limit, 429, timeout, or parse error silently degrades to [baseInfo] without failing the check
     * or altering the locked tag, download URLs, or expectedSha256.
     */
    private fun enrichReleaseMetadataBestEffort(
        trustedTiers: List<ProxyTier>,
        ua: String,
        baseInfo: ReleaseUpdateInfo
    ): ReleaseUpdateInfo {
        val assetTag = baseInfo.effectiveAssetTag()
        if (!isSafeReleaseTag(assetTag)) return baseInfo
        val tagApiRawUrl = "https://api.github.com/repos/$REPO_SLUG/releases/tags/$assetTag"
        val deadlineNs = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(METADATA_ENRICH_BUDGET_MS)

        for (tier in trustedTiers) {
            val remainingMs = TimeUnit.NANOSECONDS.toMillis(deadlineNs - System.nanoTime())
            if (remainingMs < METADATA_ENRICH_MIN_REMAINING_MS) break
            val reqUrl = buildTierUrl(tier.prefix, tagApiRawUrl)
            if (reqUrl.toHttpUrlOrNull()?.isHttps != true) continue
            try {
                val shortClient = checkClient.newBuilder()
                    .connectTimeout(remainingMs, TimeUnit.MILLISECONDS)
                    .readTimeout(remainingMs, TimeUnit.MILLISECONDS)
                    .callTimeout(remainingMs, TimeUnit.MILLISECONDS)
                    .followRedirects(true)
                    .followSslRedirects(false)
                    .build()
                val req = Request.Builder()
                    .url(reqUrl)
                    .header("User-Agent", ua)
                    .header("Accept", "application/vnd.github+json")
                    .build()
                shortClient.newCall(req).execute().use { resp ->
                    if (isHttpsDowngradeRedirect(resp) || hasNonHttpsHop(resp)) return@use
                    if (!resp.isSuccessful) {
                        val preview = readErrorPreviewIfNeeded(resp)
                        if (isRateLimitResponse(resp, preview)) {
                            DiagLogStore.log("Update", "Metadata enrich rate-limited on ${tier.label} (HTTP ${resp.code}), degrading silently")
                        }
                        return@use
                    }
                    val readRes = readBodyTextBounded(resp, MAX_RELEASE_METADATA_SIZE)
                    if (readRes !is BoundedReadResult.Ok || readRes.text.isBlank()) return@use
                    val enriched = parseMetadataSupplementFromApiJson(readRes.text, baseInfo)
                    if (enriched != null) {
                        DiagLogStore.log("Update", "Enriched release metadata via ${tier.label} for ${baseInfo.versionTag}")
                        return enriched
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: Throwable) {
                // Silent degradation: never slow down or fail update check due to optional metadata enrichment.
            }
        }
        return baseInfo
    }

    private fun parseMetadataSupplementFromApiJson(
        bodyStr: String,
        baseInfo: ReleaseUpdateInfo
    ): ReleaseUpdateInfo? {
        return try {
            val root = JSONObject(bodyStr)
            val assetTag = baseInfo.effectiveAssetTag()
            val tag = root.optString("tag_name").trim()
            if (!isSafeReleaseTag(tag) || !tag.equals(assetTag, ignoreCase = true)) return null
            val notes = root.optString("body").trim()
            var matchedSize = baseInfo.apkSizeBytes
            val assets = root.optJSONArray("assets")
            if (assets != null) {
                for (i in 0 until assets.length()) {
                    val a = assets.optJSONObject(i) ?: continue
                    val name = a.optString("name").trim()
                    val dl = a.optString("browser_download_url").trim()
                    if (name.equals(baseInfo.apkName, ignoreCase = true) &&
                        isValidReleaseAssetUrl(dl, assetTag, name)
                    ) {
                        val sz = a.optLong("size", 0L)
                        if (sz > 0L) matchedSize = sz
                        break
                    }
                }
            }
            baseInfo.copy(
                releaseNotes = notes.ifBlank { baseInfo.releaseNotes },
                apkSizeBytes = matchedSize
            )
        } catch (_: Throwable) {
            null
        }
    }

    /**
     * Discovers candidate release tags for Beta channel strictly via `trustedTiers`:
     *   A (Primary, zero REST rate limit): `https://github.com/<repo>/releases.atom` (<= 512 KiB)
     *   B (Fallback, ETag conditional): `https://api.github.com/repos/<repo>/releases?per_page=10`
     */
    private fun discoverBetaCandidateTags(
        trustedTiers: List<ProxyTier>,
        ua: String,
        failureReasons: MutableList<String>,
        onRateLimited: () -> Unit
    ): List<String> {
        val atomRawUrl = "https://github.com/$REPO_SLUG/releases.atom"
        for (tier in trustedTiers) {
            val reqUrl = buildTierUrl(tier.prefix, atomRawUrl)
            if (reqUrl.toHttpUrlOrNull()?.isHttps != true) continue
            try {
                val req = Request.Builder()
                    .url(reqUrl)
                    .header("User-Agent", ua)
                    .header("Accept", "application/atom+xml, application/xml, text/xml")
                    .build()
                checkClient.newCall(req).execute().use { resp ->
                    if (isHttpsDowngradeRedirect(resp) || hasNonHttpsHop(resp)) {
                        failureReasons.add("${tier.label} Atom 拒绝非 HTTPS 重定向")
                        return@use
                    }
                    if (!resp.isSuccessful) {
                        val preview = readErrorPreviewIfNeeded(resp)
                        if (isRateLimitResponse(resp, preview)) onRateLimited()
                        failureReasons.add(describeHttpFailure(tier.label, "Atom 发现源", resp, preview))
                        return@use
                    }
                    when (val readRes = readBodyTextBounded(resp, MAX_ATOM_FEED_SIZE)) {
                        BoundedReadResult.TooLarge -> {
                            failureReasons.add("${tier.label} Atom 超过安全大小上限")
                        }
                        is BoundedReadResult.Failed -> {
                            failureReasons.add("${tier.label} Atom 读取失败：${readRes.reason}")
                        }
                        is BoundedReadResult.Ok -> {
                            val tags = UpdateChannelLogic.parseReleaseTagsFromAtomXml(
                                xml = readRes.text,
                                repoSlug = REPO_SLUG,
                                allowBeta = true
                            )
                            if (tags.isNotEmpty()) {
                                DiagLogStore.log("Update", "Atom discovered ${tags.size} tags via ${tier.label}: top=${tags.first()}")
                                return tags
                            }
                            failureReasons.add("${tier.label} Atom 未解析出合法版本标签")
                        }
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (t: Throwable) {
                failureReasons.add("${tier.label} Atom 失败：${describeThrowable(t)}")
            }
        }

        // Stage 1B fallback: GitHub Releases list API with in-memory ETag (304 consumes zero quota)
        val listApiRawUrl = "https://api.github.com/repos/$REPO_SLUG/releases?per_page=10"
        val prevEtag: String
        val prevTags: List<String>
        synchronized(apiEtagLock) {
            prevEtag = cachedReleasesApiEtag
            prevTags = cachedReleasesApiTags
        }
        for (tier in trustedTiers) {
            val reqUrl = buildTierUrl(tier.prefix, listApiRawUrl)
            if (reqUrl.toHttpUrlOrNull()?.isHttps != true) continue
            try {
                val rb = Request.Builder()
                    .url(reqUrl)
                    .header("User-Agent", ua)
                    .header("Accept", "application/vnd.github+json")
                if (prevEtag.isNotBlank() && prevTags.isNotEmpty()) {
                    rb.header("If-None-Match", prevEtag)
                }
                checkClient.newCall(rb.build()).execute().use { resp ->
                    if (isHttpsDowngradeRedirect(resp) || hasNonHttpsHop(resp)) {
                        failureReasons.add("${tier.label} Releases API 拒绝非 HTTPS 重定向")
                        return@use
                    }
                    if (resp.code == 304 && prevTags.isNotEmpty()) {
                        DiagLogStore.log("Update", "Releases API 304 Not Modified via ${tier.label}, reusing ${prevTags.size} tags")
                        return prevTags
                    }
                    if (!resp.isSuccessful) {
                        val preview = readErrorPreviewIfNeeded(resp)
                        if (isRateLimitResponse(resp, preview)) onRateLimited()
                        failureReasons.add(describeHttpFailure(tier.label, "Releases API", resp, preview))
                        return@use
                    }
                    when (val readRes = readBodyTextBounded(resp, MAX_RELEASE_METADATA_SIZE)) {
                        BoundedReadResult.TooLarge -> {
                            failureReasons.add("${tier.label} Releases API 响应过大")
                        }
                        is BoundedReadResult.Failed -> {
                            failureReasons.add("${tier.label} Releases API 读取失败：${readRes.reason}")
                        }
                        is BoundedReadResult.Ok -> {
                            val tags = parseReleaseTagsFromApiListJson(readRes.text)
                            if (tags.isNotEmpty()) {
                                val etag = resp.header("ETag")?.trim().orEmpty()
                                if (etag.isNotBlank()) {
                                    synchronized(apiEtagLock) {
                                        cachedReleasesApiEtag = etag
                                        cachedReleasesApiTags = tags
                                    }
                                }
                                DiagLogStore.log("Update", "Releases API discovered ${tags.size} tags via ${tier.label}: top=${tags.first()}")
                                return tags
                            }
                            failureReasons.add("${tier.label} Releases API 未返回合法版本")
                        }
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (t: Throwable) {
                failureReasons.add("${tier.label} Releases API 失败：${describeThrowable(t)}")
            }
        }
        return emptyList()
    }

    private fun parseReleaseTagsFromApiListJson(bodyStr: String): List<String> {
        return try {
            val arr = org.json.JSONArray(bodyStr)
            val tags = LinkedHashSet<String>()
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                if (obj.optBoolean("draft", false)) continue
                val tag = obj.optString("tag_name", "").trim()
                if (UpdateChannelLogic.isSafeBetaReleaseTag(tag) && UpdateChannelLogic.parseSemverFull(tag) != null) {
                    tags.add(tag)
                }
            }
            tags.sortedWith { a, b -> -(UpdateChannelLogic.compareSemverFull(a, b) ?: 0) }
        } catch (_: Throwable) {
            emptyList()
        }
    }

    private fun resolveLatestStableTagViaRedirect(
        trustedTiers: List<ProxyTier>,
        ua: String,
        failureReasons: MutableList<String>,
        onRateLimited: () -> Unit
    ): String? {
        val latestRawUrl = "https://github.com/$REPO_SLUG/releases/latest"
        for (tier in trustedTiers) {
            val reqUrl = buildTierUrl(tier.prefix, latestRawUrl)
            if (reqUrl.toHttpUrlOrNull()?.isHttps != true) continue
            try {
                val req = Request.Builder()
                    .url(reqUrl)
                    .get()
                    .header("User-Agent", ua)
                    .build()
                noRedirectClient.newCall(req).execute().use { resp ->
                    if (isHttpsDowngradeRedirect(resp)) {
                        failureReasons.add("${tier.label} 稳定版重定向拒绝非 HTTPS")
                        return@use
                    }
                    if (resp.isRedirect) {
                        val loc = resp.header("Location")?.trim().orEmpty()
                        val stripped = if (tier.prefix.isNotEmpty() && loc.startsWith(tier.prefix, ignoreCase = true)) {
                            loc.substring(tier.prefix.length)
                        } else {
                            loc
                        }
                        val tag = UpdateChannelLogic.parseReleaseTagFromLocationUrl(
                            location = stripped,
                            repoSlug = REPO_SLUG,
                            allowBeta = false
                        )
                        if (tag != null) return tag
                    } else if (resp.code == 429 || resp.code == 403) {
                        if (isRateLimitResponse(resp, "")) onRateLimited()
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: Throwable) {
                // Non-fatal: fall through to Stage 1B
            }
        }
        return null
    }

    internal fun extractReleaseTagFromDownloadUrl(url: String, tierPrefix: String = ""): String {
        val stripped = if (tierPrefix.isNotEmpty() && url.startsWith(tierPrefix, ignoreCase = true)) {
            url.substring(tierPrefix.length)
        } else {
            url
        }
        val parsed = stripped.toHttpUrlOrNull() ?: return ""
        if (!parsed.isHttps || !parsed.host.equals("github.com", ignoreCase = true)) return ""
        val expectedPathPrefix = "/$REPO_SLUG/releases/download/"
        val encodedPath = parsed.encodedPath
        if (!encodedPath.startsWith(expectedPathPrefix, ignoreCase = true)) return ""
        val after = encodedPath.substring(expectedPathPrefix.length)
        val tag = after.substringBefore('/').trim()
        return if (isSafeReleaseTag(tag)) tag else ""
    }

    private fun extractReleaseTagFromResponseChain(resp: Response, tierPrefix: String): String {
        var cur: Response? = resp
        while (cur != null) {
            val fromUrl = extractReleaseTagFromDownloadUrl(cur.request.url.toString(), tierPrefix)
            if (fromUrl.isNotEmpty()) return fromUrl
            val loc = cur.header("Location")?.trim().orEmpty()
            if (loc.isNotEmpty()) {
                val fromLoc = extractReleaseTagFromDownloadUrl(loc, tierPrefix)
                if (fromLoc.isNotEmpty()) return fromLoc
            }
            cur = cur.priorResponse
        }
        return ""
    }

    private fun parseReleaseApiJson(
        bodyStr: String,
        checkedVia: String,
        preferBeta: Boolean = false,
        allowPrerelease: Boolean = preferBeta
    ): ReleaseUpdateInfo? {
        return try {
            val root = JSONObject(bodyStr)
            if (root.optBoolean("draft", false)) return null
            if (!allowPrerelease && root.optBoolean("prerelease", false)) return null
            val tag = root.optString("tag_name").trim()
            if (!UpdateChannelLogic.isSafeReleaseTag(tag, allowBeta = allowPrerelease) || parseSemver(tag) == null) {
                return null
            }
            val notes = root.optString("body").trim()
            val canonicalReleasePage = "https://github.com/$REPO_SLUG/releases/tag/$tag"
            val assets = root.optJSONArray("assets") ?: return null

            val validAssetMap = LinkedHashMap<String, Pair<String, Long>>()
            var shaUrl = ""
            for (i in 0 until assets.length()) {
                val a = assets.optJSONObject(i) ?: continue
                val name = a.optString("name").trim()
                val dl = a.optString("browser_download_url").trim()
                if (name == "SHA256SUMS.txt" && isValidReleaseAssetUrl(dl, tag, "SHA256SUMS.txt")) {
                    shaUrl = dl
                }
                if (isSafeApkName(name) && isValidReleaseAssetUrl(dl, tag, name)) {
                    val sz = a.optLong("size", 0L).coerceAtLeast(0L)
                    validAssetMap[name] = dl to sz
                }
            }
            val chosen = UpdateChannelLogic.selectBestApkFromNames(
                apkNames = validAssetMap.keys.toList(),
                sourceReleaseTag = tag,
                preferBeta = preferBeta
            ) ?: return null
            val (dlUrl, sz) = validAssetMap[chosen.fileName] ?: return null

            val canonicalShaUrl = "$ALLOWED_DOWNLOAD_PREFIX$tag/SHA256SUMS.txt"
            if (!isValidReleaseAssetUrl(canonicalShaUrl, tag, "SHA256SUMS.txt")) return null

            ReleaseUpdateInfo(
                versionTag = chosen.versionTag,
                releaseNotes = notes,
                apkName = chosen.fileName,
                apkRawUrl = dlUrl,
                apkSizeBytes = sz,
                sha256RawUrl = shaUrl.ifBlank { canonicalShaUrl },
                expectedSha256 = "",
                releasePageUrl = canonicalReleasePage,
                checkedVia = checkedVia,
                assetReleaseTag = tag,
                isBetaPackage = chosen.isBeta
            )
        } catch (_: Throwable) {
            null
        }
    }

    /**
     * Parses a verified `SHA256SUMS.txt` under an EXPLICIT locked [sourceReleaseTag] (§3.4 & §3.5).
     * NEVER infers `assetReleaseTag` by stripping `-beta` from APK filenames.
     */
    internal fun parseFromSha256Sums(
        text: String,
        checkedVia: String,
        preferBeta: Boolean = false,
        sourceReleaseTag: String
    ): ReleaseUpdateInfo? {
        val cleanReleaseTag = sourceReleaseTag.trim()
        if (!isSafeReleaseTag(cleanReleaseTag) || parseSemver(cleanReleaseTag) == null) return null

        val shaByName = LinkedHashMap<String, String>()
        for (rawLine in text.lineSequence()) {
            val line = rawLine.trim()
            if (line.isEmpty() || line.startsWith("#")) continue
            val parts = line.split(whitespaceRe, limit = 2)
            if (parts.size != 2) continue
            val sha = parts[0].trim().lowercase(Locale.ROOT)
            if (!isValidHexSha256(sha)) continue
            val targetName = parts[1].trim()
                .removePrefix("*")
                .replace('\\', '/')
                .substringAfterLast('/')
            if (isSafeApkName(targetName) && !shaByName.containsKey(targetName)) {
                shaByName[targetName] = sha
            }
        }
        val chosen = UpdateChannelLogic.selectBestApkFromNames(
            apkNames = shaByName.keys.toList(),
            sourceReleaseTag = cleanReleaseTag,
            preferBeta = preferBeta
        ) ?: return null
        val sha = shaByName[chosen.fileName] ?: return null
        val apkRawUrl = "$ALLOWED_DOWNLOAD_PREFIX$cleanReleaseTag/${chosen.fileName}"
        val sha256RawUrl = "$ALLOWED_DOWNLOAD_PREFIX$cleanReleaseTag/SHA256SUMS.txt"
        if (!isValidReleaseAssetUrl(apkRawUrl, cleanReleaseTag, chosen.fileName)) return null
        if (!isValidReleaseAssetUrl(sha256RawUrl, cleanReleaseTag, "SHA256SUMS.txt")) return null

        return ReleaseUpdateInfo(
            versionTag = chosen.versionTag,
            releaseNotes = "",
            apkName = chosen.fileName,
            apkRawUrl = apkRawUrl,
            apkSizeBytes = 0L,
            sha256RawUrl = sha256RawUrl,
            expectedSha256 = sha,
            releasePageUrl = "https://github.com/$REPO_SLUG/releases/tag/$cleanReleaseTag",
            checkedVia = checkedVia,
            assetReleaseTag = cleanReleaseTag,
            isBetaPackage = chosen.isBeta
        )
    }

    private fun isHttpsDowngradeRedirect(resp: Response): Boolean {
        if (!resp.isRedirect) return false
        val loc = resp.header("Location")?.trim().orEmpty()
        return loc.startsWith("http://", ignoreCase = true)
    }

    private fun hasNonHttpsHop(resp: Response): Boolean {
        var cur: Response? = resp
        while (cur != null) {
            if (!cur.request.url.isHttps) return true
            cur = cur.priorResponse
        }
        return false
    }

    private fun readBodyBytesBounded(resp: Response, maxBytes: Long): BoundedBytesResult {
        val body = resp.body ?: return BoundedBytesResult.Ok(ByteArray(0))
        val declaredLen = body.contentLength()
        if (declaredLen > maxBytes) {
            return BoundedBytesResult.TooLarge
        }
        return try {
            body.byteStream().use { input ->
                val out = ByteArrayOutputStream()
                val buf = ByteArray(8 * 1024)
                var total = 0L
                while (true) {
                    val n = input.read(buf)
                    if (n <= 0) break
                    total += n
                    if (total > maxBytes) {
                        return BoundedBytesResult.TooLarge
                    }
                    out.write(buf, 0, n)
                }
                BoundedBytesResult.Ok(out.toByteArray())
            }
        } catch (ce: CancellationException) {
            throw ce
        } catch (t: Throwable) {
            BoundedBytesResult.Failed(describeThrowable(t))
        }
    }

    private fun readBodyTextBounded(resp: Response, maxBytes: Long): BoundedReadResult {
        return when (val r = readBodyBytesBounded(resp, maxBytes)) {
            is BoundedBytesResult.Ok -> BoundedReadResult.Ok(String(r.bytes, Charsets.UTF_8))
            BoundedBytesResult.TooLarge -> BoundedReadResult.TooLarge
            is BoundedBytesResult.Failed -> BoundedReadResult.Failed(r.reason)
        }
    }

    /**
     * Fetches `SHA256SUMS.txt` and its companion `SHA256SUMS.txt.sig` from [tier] and verifies
     * the exact raw bytes against the embedded Ed25519 release public key (Fail-Closed).
     */
    private fun fetchVerifiedSha256Sums(
        tier: ProxyTier,
        sumsRawUrl: String,
        ua: String
    ): VerifiedSumsResult {
        val reqSumsUrl = buildTierUrl(tier.prefix, sumsRawUrl)
        val reqSigUrl = buildTierUrl(tier.prefix, "$sumsRawUrl.sig")
        if (reqSumsUrl.toHttpUrlOrNull()?.isHttps != true || reqSigUrl.toHttpUrlOrNull()?.isHttps != true) {
            return VerifiedSumsResult.Failure("${tier.label} 校验清单 URL 非 HTTPS")
        }
        var resolvedTag = extractReleaseTagFromDownloadUrl(sumsRawUrl)
        val sumsBytes: ByteArray = try {
            val req = Request.Builder()
                .url(reqSumsUrl)
                .header("User-Agent", ua)
                .build()
            checkClient.newCall(req).execute().use { resp ->
                if (isHttpsDowngradeRedirect(resp) || hasNonHttpsHop(resp)) {
                    return VerifiedSumsResult.Failure("${tier.label} 校验清单拒绝非 HTTPS 重定向 (HTTP ${resp.code})")
                }
                if (!resp.isSuccessful) {
                    val preview = readErrorPreviewIfNeeded(resp)
                    return VerifiedSumsResult.Failure(
                        describeHttpFailure(tier.label, "校验清单", resp, preview),
                        rateLimited = isRateLimitResponse(resp, preview)
                    )
                }
                if (resolvedTag.isEmpty()) {
                    resolvedTag = extractReleaseTagFromResponseChain(resp, tier.prefix)
                }
                when (val readRes = readBodyBytesBounded(resp, MAX_CHECKSUMS_SIZE)) {
                    BoundedBytesResult.TooLarge ->
                        return VerifiedSumsResult.Failure("${tier.label} 校验清单超过安全大小上限")
                    is BoundedBytesResult.Failed ->
                        return VerifiedSumsResult.Failure("${tier.label} 校验清单读取失败：${readRes.reason}")
                    is BoundedBytesResult.Ok -> readRes.bytes
                }
            }
        } catch (ce: CancellationException) {
            throw ce
        } catch (t: Throwable) {
            return VerifiedSumsResult.Failure("${tier.label} 校验清单失败：${describeThrowable(t)}")
        }

        val effectiveSigRawUrl = if (resolvedTag.isNotEmpty()) {
            "$ALLOWED_DOWNLOAD_PREFIX$resolvedTag/SHA256SUMS.txt.sig"
        } else {
            "$sumsRawUrl.sig"
        }
        val effectiveReqSigUrl = buildTierUrl(tier.prefix, effectiveSigRawUrl)
        if (effectiveReqSigUrl.toHttpUrlOrNull()?.isHttps != true) {
            return VerifiedSumsResult.Failure("${tier.label} 签名文件 URL 非 HTTPS")
        }
        val sigText: String = try {
            val req = Request.Builder()
                .url(effectiveReqSigUrl)
                .header("User-Agent", ua)
                .build()
            checkClient.newCall(req).execute().use { resp ->
                if (isHttpsDowngradeRedirect(resp) || hasNonHttpsHop(resp)) {
                    return VerifiedSumsResult.Failure("${tier.label} 签名文件拒绝非 HTTPS 重定向 (HTTP ${resp.code})")
                }
                if (!resp.isSuccessful) {
                    val preview = readErrorPreviewIfNeeded(resp)
                    return VerifiedSumsResult.Failure(
                        describeHttpFailure(tier.label, "签名文件", resp, preview),
                        rateLimited = isRateLimitResponse(resp, preview)
                    )
                }
                when (val readRes = readBodyTextBounded(resp, MAX_SIGNATURE_SIZE)) {
                    BoundedReadResult.TooLarge ->
                        return VerifiedSumsResult.Failure("${tier.label} 签名文件超过安全大小上限")
                    is BoundedReadResult.Failed ->
                        return VerifiedSumsResult.Failure("${tier.label} 签名文件读取失败：${readRes.reason}")
                    is BoundedReadResult.Ok -> readRes.text
                }
            }
        } catch (ce: CancellationException) {
            throw ce
        } catch (t: Throwable) {
            return VerifiedSumsResult.Failure("${tier.label} 签名文件获取失败：${describeThrowable(t)}")
        }

        val verifyRes = Ed25519Verifier.verifyReleaseChecksumsSignature(sumsBytes, sigText)
        if (!verifyRes.ok) {
            DiagLogStore.log("UpdateSecurity", "Ed25519 verify failed on ${tier.label}: ${verifyRes.error}")
            return VerifiedSumsResult.Failure("${tier.label} ${verifyRes.error}")
        }
        return VerifiedSumsResult.Ok(String(sumsBytes, Charsets.UTF_8), resolvedTag)
    }

    private fun readErrorPreviewIfNeeded(resp: Response): String {
        if (resp.code != 403 && resp.code != 429) return ""
        return when (val r = readBodyTextBounded(resp, MAX_ERROR_BODY_PREVIEW_BYTES)) {
            is BoundedReadResult.Ok -> r.text
            else -> ""
        }
    }

    private fun isRateLimitResponse(resp: Response, bodyPreview: String): Boolean {
        if (resp.code == 429) return true
        if (resp.code != 403) return false
        val remaining = resp.header("X-RateLimit-Remaining")?.trim()
        if (remaining == "0") return true
        return bodyPreview.contains("rate limit", ignoreCase = true)
    }

    private fun describeHttpFailure(
        tierLabel: String,
        channelLabel: String,
        resp: Response,
        bodyPreview: String
    ): String {
        return when {
            resp.code == 429 -> "$tierLabel $channelLabel 触发限流 (HTTP 429)"
            resp.code == 403 && isRateLimitResponse(resp, bodyPreview) ->
                "$tierLabel $channelLabel 触发频率限制 (HTTP 403)"
            resp.code == 403 -> "$tierLabel $channelLabel 访问被拒绝 (HTTP 403)"
            else -> "$tierLabel $channelLabel 返回 HTTP ${resp.code}"
        }
    }

    private fun describeThrowable(t: Throwable): String {
        return when (t) {
            is SocketTimeoutException -> "请求超时"
            is UnknownHostException -> "域名解析失败"
            is SSLException -> "HTTPS/TLS 校验失败"
            else -> t.message?.take(60)?.ifBlank { t.javaClass.simpleName } ?: t.javaClass.simpleName
        }
    }

    private fun summarizeFailuresForUser(reasons: List<String>): String {
        if (reasons.isEmpty()) return ""
        return reasons.joinToString("；").take(140)
    }

    /**
     * Fetch authoritative SHA-256 with mandatory Fail-Closed Ed25519 verification of
     * `SHA256SUMS.txt` + `SHA256SUMS.txt.sig`.
     */
    internal fun fetchExpectedSha256(context: Context, info: ReleaseUpdateInfo): String {
        val prefilled = info.expectedSha256.trim().lowercase(Locale.ROOT)
        if (isValidHexSha256(prefilled)) return prefilled
        val assetTag = info.effectiveAssetTag()
        if (!isSafeApkVersionTag(info.versionTag) || !isSafeReleaseTag(assetTag) || !isSafeApkName(info.apkName)) return ""
        if (!isValidReleaseAssetUrl(info.sha256RawUrl, assetTag, "SHA256SUMS.txt")) return ""
        val ua = "iFlyTerm-Android/${BuildConfig.VERSION_NAME}"
        for (tier in buildProxyTiers(context).filter { it.trustedForMetadata }) {
            val verified = fetchVerifiedSha256Sums(tier, info.sha256RawUrl, ua)
            if (verified !is VerifiedSumsResult.Ok) continue
            for (rawLine in verified.text.lineSequence()) {
                val trimmed = rawLine.trim()
                if (trimmed.isEmpty() || trimmed.startsWith("#")) continue
                val parts = trimmed.split(whitespaceRe, limit = 2)
                if (parts.size != 2) continue
                val hex = parts[0].trim().lowercase(Locale.ROOT)
                val fileName = parts[1].trim()
                    .removePrefix("*")
                    .replace('\\', '/')
                    .substringAfterLast('/')
                if (fileName.equals(info.apkName, ignoreCase = true) && isValidHexSha256(hex)) {
                    return hex
                }
            }
        }
        return ""
    }

    /**
     * Fail-Closed verification before installing any self-update APK:
     * 1. Archive packageName MUST equal the currently installed app's packageName.
     * 2. Archive signing certificate SHA-256 set MUST match the installed app's signing certificate set.
     * On any mismatch or unreadable archive, deletes the suspect APK if [deleteOnMismatch] is true.
     */
    internal fun verifyApkPackageAndSignature(
        context: Context,
        apkFile: File,
        deleteOnMismatch: Boolean = true
    ): ApkVerifyResult {
        if (!apkFile.isFile || apkFile.length() <= 0L) {
            return ApkVerifyResult(false, "安装包文件不存在或为空")
        }
        val pm = context.packageManager
        val expectedPkg = context.packageName
        val archiveInfo: PackageInfo? = runCatching {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                pm.getPackageArchiveInfo(
                    apkFile.absolutePath,
                    PackageManager.PackageInfoFlags.of(PackageManager.GET_SIGNING_CERTIFICATES.toLong())
                )
            } else if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                @Suppress("DEPRECATION")
                pm.getPackageArchiveInfo(apkFile.absolutePath, PackageManager.GET_SIGNING_CERTIFICATES)
            } else {
                @Suppress("DEPRECATION")
                pm.getPackageArchiveInfo(apkFile.absolutePath, PackageManager.GET_SIGNATURES)
            }
        }.getOrNull()

        if (archiveInfo == null) {
            if (deleteOnMismatch) runCatching { apkFile.delete() }
            DiagLogStore.log("UpdateSecurity", "Blocked APK install: unreadable archive ${apkFile.name}")
            return ApkVerifyResult(false, "安装包解析失败或已损坏，已拦截并清理")
        }
        if (archiveInfo.packageName != expectedPkg) {
            if (deleteOnMismatch) runCatching { apkFile.delete() }
            DiagLogStore.log("UpdateSecurity", "Blocked APK install: packageName mismatch (${archiveInfo.packageName} != $expectedPkg)")
            return ApkVerifyResult(false, "安装包应用包名不匹配（${archiveInfo.packageName}），已阻止安装并清理")
        }

        val installedInfo: PackageInfo? = runCatching {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                pm.getPackageInfo(
                    expectedPkg,
                    PackageManager.PackageInfoFlags.of(PackageManager.GET_SIGNING_CERTIFICATES.toLong())
                )
            } else if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                @Suppress("DEPRECATION")
                pm.getPackageInfo(expectedPkg, PackageManager.GET_SIGNING_CERTIFICATES)
            } else {
                @Suppress("DEPRECATION")
                pm.getPackageInfo(expectedPkg, PackageManager.GET_SIGNATURES)
            }
        }.getOrNull()

        val archiveDigests = extractSigningCertSha256Set(archiveInfo)
        val installedDigests = installedInfo?.let { extractSigningCertSha256Set(it) }.orEmpty()
        if (archiveDigests.isEmpty() || installedDigests.isEmpty() || archiveDigests != installedDigests) {
            if (deleteOnMismatch) runCatching { apkFile.delete() }
            DiagLogStore.log(
                "UpdateSecurity",
                "Blocked APK install: signing certificate SHA-256 mismatch (archive=${archiveDigests.size}, installed=${installedDigests.size})"
            )
            return ApkVerifyResult(false, "安装包签名证书与当前应用不一致，疑似被重打包篡改，已阻止安装并清理")
        }
        return ApkVerifyResult(true)
    }

    private fun extractSigningCertSha256Set(pi: PackageInfo): Set<String> {
        val rawSigs = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            val si = pi.signingInfo ?: return emptySet()
            if (si.hasMultipleSigners()) si.apkContentsSigners else si.signingCertificateHistory
        } else {
            @Suppress("DEPRECATION")
            pi.signatures
        } ?: return emptySet()
        val md = MessageDigest.getInstance("SHA-256")
        val out = LinkedHashSet<String>(rawSigs.size)
        for (sig in rawSigs) {
            val bytes = sig?.toByteArray() ?: continue
            if (bytes.isEmpty()) continue
            val digest = md.digest(bytes).joinToString("") { "%02x".format(it) }
            out.add(digest)
        }
        return out
    }

    internal fun sha256File(file: File): String {
        val digest = MessageDigest.getInstance("SHA-256")
        FileInputStream(file).use { input ->
            val buf = ByteArray(32 * 1024)
            while (true) {
                val n = input.read(buf)
                if (n <= 0) break
                digest.update(buf, 0, n)
            }
        }
        return digest.digest().joinToString("") { "%02x".format(it) }
    }

    private fun showUpdateDialog(
        activity: Activity,
        scope: CoroutineScope,
        info: ReleaseUpdateInfo
    ) {
        val sizeText = if (info.apkSizeBytes > 0) {
            String.format(Locale.US, "%.1f MB", info.apkSizeBytes / (1024.0 * 1024.0))
        } else {
            "未知大小"
        }
        val notes = info.releaseNotes.ifBlank { "包含体验优化与稳定性修复。" }.take(1200)
        val isBetaRelease = info.isBetaPackage || UpdateChannelLogic.hasSemverPrerelease(info.effectiveAssetTag())
        val isSwitchToBeta = !BuildConfig.IS_VOICE_BETA && isBetaRelease
        val isSwitchToStd = BuildConfig.IS_VOICE_BETA && !isBetaRelease
        val displayTag = if (UpdateChannelLogic.hasSemverPrerelease(info.effectiveAssetTag()) &&
            !UpdateChannelLogic.hasSemverPrerelease(info.versionTag)
        ) {
            info.effectiveAssetTag()
        } else {
            info.versionTag
        }
        val msg = buildString {
            append("安装包：${info.apkName} ($sizeText)\n")
            when {
                isSwitchToBeta ->
                    append("同包名原地升级至体验版（完整保留主机与配置），图标将切换为体验版样式并开放语音插件能力。\n\n")
                isSwitchToStd ->
                    append("同包名原地切换回标准正式版（完整保留主机与配置）。\n\n")
                else ->
                    append("支持后台断点续传，下载完成后将自动校验安装包完整性与签名。\n\n")
            }
            append("更新内容：\n")
            append(notes)
        }
        val title = when {
            isBetaRelease -> "发现体验版新版本"
            isSwitchToStd -> "切换回正式版 $displayTag"
            else -> "发现新版本"
        }
        val subtitle = if (isBetaRelease) {
            "$displayTag · 体验版（当前 v${BuildConfig.VERSION_NAME}）"
        } else {
            "$displayTag · 正式版（当前 v${BuildConfig.VERSION_NAME}）"
        }
        val positiveText = if (isBetaRelease) "后台下载体验版" else "后台下载更新"
        val confirmDlg = ThemeHelper.showConfirmSheet(
            context = activity,
            title = title,
            subtitle = subtitle,
            badgeText = if (isBetaRelease) "体验版" else "",
            message = msg,
            positiveText = positiveText,
            neutralText = "忽略此版本",
            negativeText = "稍后再说",
            onPositive = {
                enqueueUpdateToDownloadManager(activity, scope, info)
            },
            onNeutral = {
                prefs(activity).edit().putString(KEY_SKIPPED_VERSION, info.versionTag).apply()
            }
        )
        io.qzz.ifly.agychat.GlobalMoreSheetHelper.showOverlaySheet(activity, confirmDlg)
    }

    private fun enqueueUpdateToDownloadManager(
        activity: Activity,
        scope: CoroutineScope,
        info: ReleaseUpdateInfo
    ) {
        val assetTag = info.effectiveAssetTag()
        if (!isSafeApkVersionTag(info.versionTag) ||
            !isSafeReleaseTag(assetTag) ||
            !isSafeApkName(info.apkName) ||
            !isValidReleaseAssetUrl(info.apkRawUrl, assetTag, info.apkName)
        ) {
            Toast.makeText(activity, "更新包元信息校验失败，已中止下载", Toast.LENGTH_LONG).show()
            return
        }
        val appCtx = activity.applicationContext
        scope.launch {
            val (task, alreadyVerifiedReady) = withContext(Dispatchers.IO) {
                DownloadTaskStore.enqueueAppUpdate(appCtx, info)
            }
            if (activity.isFinishing || activity.isDestroyed) return@launch
            if (alreadyVerifiedReady && task.localPath.isNotBlank()) {
                launchApkInstaller(activity, File(task.localPath), preVerified = true)
                return@launch
            }
            val anchor: View? = activity.findViewById(android.R.id.content)
            if (anchor != null) {
                Snackbar.make(anchor, "已加入后台下载管理：${info.apkName}", Snackbar.LENGTH_LONG)
                    .setAction("下载管理") {
                        activity.startActivity(
                            Intent(activity, DownloadManagerActivity::class.java).apply {
                                putExtra(DownloadManagerActivity.EXTRA_HIGHLIGHT_TASK_ID, task.id)
                            }
                        )
                    }
                    .show()
            } else {
                Toast.makeText(activity, "已加入后台下载管理：${info.apkName}", Toast.LENGTH_LONG).show()
            }
        }
    }

    internal fun launchApkInstaller(
        activity: Activity,
        apkFile: File,
        preVerified: Boolean = false
    ) {
        if (!preVerified) {
            val verify = verifyApkPackageAndSignature(activity, apkFile, deleteOnMismatch = true)
            if (!verify.ok) {
                Toast.makeText(activity, verify.error.ifBlank { "安装包签名校验失败，已阻止安装" }, Toast.LENGTH_LONG).show()
                return
            }
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O && !activity.packageManager.canRequestPackageInstalls()) {
            Toast.makeText(activity, "请先允许「安装未知应用」权限，返回后可在下载管理中一键安装", Toast.LENGTH_LONG).show()
            runCatching {
                activity.startActivity(
                    Intent(
                        Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                        Uri.parse("package:${activity.packageName}")
                    )
                )
            }
            return
        }
        val uri = FileProvider.getUriForFile(
            activity,
            "${activity.packageName}.fileprovider",
            apkFile
        )
        val intent = Intent(Intent.ACTION_VIEW).apply {
            setDataAndType(uri, "application/vnd.android.package-archive")
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        runCatching {
            activity.startActivity(intent)
        }.onFailure {
            Toast.makeText(activity, "无法调起系统安装器：${it.message}", Toast.LENGTH_LONG).show()
        }
    }
}
