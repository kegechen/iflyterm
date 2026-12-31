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
    private const val AUTO_CHECK_INTERVAL_MS = 6L * 3600L * 1000L
    private const val MAX_CHECKSUMS_SIZE = 256L * 1024L
    private const val MAX_SIGNATURE_SIZE = 4L * 1024L
    private const val MAX_RELEASE_METADATA_SIZE = 2L * 1024L * 1024L
    private const val MAX_ERROR_BODY_PREVIEW_BYTES = 4L * 1024L
    private const val METADATA_ENRICH_BUDGET_MS = 3_000L
    private const val METADATA_ENRICH_MIN_REMAINING_MS = 400L

    private val safeApkNameRe = Regex("""^[A-Za-z0-9._-]+\.apk$""")
    private val safeReleaseTagRe = Regex("""^v?\d+\.\d+\.\d+$""")
    private val safeApkVersionTagRe = Regex("""^v?\d+\.\d+\.\d+(-beta)?$""", RegexOption.IGNORE_CASE)
    private val apkVersionExactRe = Regex("""^iFlyTerm-(v\d+\.\d+\.\d+)-arm64-release\.apk$""", RegexOption.IGNORE_CASE)
    private val apkBetaVersionExactRe = Regex("""^iFlyTerm-(v\d+\.\d+\.\d+)-beta-arm64-release\.apk$""", RegexOption.IGNORE_CASE)
    private val whitespaceRe = Regex("""\s+""")

    private val isChecking = AtomicBoolean(false)

    private val checkClient: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(8, TimeUnit.SECONDS)
            .readTimeout(12, TimeUnit.SECONDS)
            .followRedirects(true)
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
        safeReleaseTagRe.matches(tag.trim())

    internal fun isSafeApkVersionTag(tag: String): Boolean =
        safeApkVersionTagRe.matches(tag.trim())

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

    internal fun compareSemver(remoteTag: String, currentVersion: String): Int? {
        val r = parseSemver(remoteTag) ?: return null
        val c = parseSemver(currentVersion) ?: return null
        for (i in 0 until 3) {
            if (r[i] != c[i]) return if (r[i] > c[i]) 1 else -1
        }
        return 0
    }

    internal fun shouldOfferUpdate(
        remoteInfo: ReleaseUpdateInfo,
        currentVersion: String,
        currentIsBeta: Boolean,
        wantBeta: Boolean
    ): Boolean {
        val cmp = compareSemver(remoteInfo.versionTag, currentVersion) ?: return false
        if (wantBeta && remoteInfo.isBetaPackage) {
            // Standard -> Beta on same base version (e.g. 1.1.1 code 46 -> 1.1.1-beta code 47) is a
            // strict versionCode upgrade; Beta -> Beta requires a strictly higher base version.
            return if (!currentIsBeta) cmp >= 0 else cmp > 0
        }
        // Standard package (normal update, switching Beta -> Standard on next release, or future
        // unified release without a separate -beta APK): strictly require higher base SemVer so
        // Beta (odd versionCode) never attempts a same-version downgrade to Standard (even code).
        return cmp > 0
    }

    private fun parseSemver(raw: String): IntArray? {
        val trimmed = raw.trim()
        if (trimmed.contains('/') || trimmed.contains('\\') || trimmed.contains("..")) return null
        val cleaned = trimmed.removePrefix("v").removePrefix("V").substringBefore('-').substringBefore('+')
        val parts = cleaned.split('.')
        if (parts.size != 3) return null
        val nums = IntArray(3)
        for (i in 0 until 3) {
            val v = parts[i].toIntOrNull() ?: return null
            if (v < 0) return null
            nums[i] = v
        }
        return nums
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
        data class Ok(val text: String) : VerifiedSumsResult()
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
                                        "已切回正式版渠道，将在下个正式版发布时自动切回标准版 (当前 v$currentVer)"
                                    !currentIsBeta && preferBeta && !result.isBetaPackage ->
                                        "当前已是最新版本 (v$currentVer)，最新发行版暂未提供体验包"
                                    else ->
                                        "当前已是最新版本 (v$currentVer)"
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
     * Fetch release metadata ONLY via trusted tiers (primary CF proxy -> direct GitHub)
     * so an untrusted public proxy can never forge both version metadata and SHA-256 digests.
     *
     * Probe order (zero-rate-limit first):
     * 1. Trusted tiers -> releases/latest/download/SHA256SUMS.txt (zero GitHub API rate limit).
     * 2. If a newer non-skipped release is found, best-effort 3s-capped API call to enrich releaseNotes & apkSizeBytes.
     * 3. Fallback to api.github.com ONLY if all trusted tiers fail on SHA256SUMS.txt.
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

        // 1. Primary channel (zero GitHub API rate limit): SHA256SUMS.txt + SHA256SUMS.txt.sig
        //    with mandatory Fail-Closed Ed25519 verification against the embedded release public key.
        //    SECURITY (P1-7): Only traverse trustedTiers for latest-release discovery so an untrusted
        //    custom proxy cannot replay an older legitimately signed SHA256SUMS.txt to freeze updates.
        val sumsRawUrl = "https://github.com/$REPO_SLUG/releases/latest/download/SHA256SUMS.txt"
        for (tier in trustedTiers) {
            when (val res = fetchVerifiedSha256Sums(tier, sumsRawUrl, ua)) {
                is VerifiedSumsResult.Failure -> {
                    if (res.rateLimited) hitRateLimit = true
                    failureReasons.add(res.reason)
                }
                is VerifiedSumsResult.Ok -> {
                    val parsed = parseFromSha256Sums(res.text, tier.label, preferBeta)
                    if (parsed != null) {
                        DiagLogStore.log(
                            "Update",
                            "Verified SHA256SUMS (Ed25519 OK) via ${tier.label}: ${parsed.versionTag} (beta=${parsed.isBetaPackage})"
                        )
                        val needsEnrich = shouldOfferUpdate(parsed, currentVersion, currentIsBeta, preferBeta) &&
                            !skippedVersion.equals(parsed.versionTag, ignoreCase = true)
                        val finalInfo = if (needsEnrich) {
                            enrichReleaseMetadataBestEffort(trustedTiers, ua, parsed)
                        } else {
                            parsed
                        }
                        return ReleaseFetchResult.Success(finalInfo)
                    }
                    failureReasons.add("${tier.label} 校验清单未包含有效安装包条目")
                }
            }
        }

        // 2. Last-resort fallback: GitHub Releases API via trusted tiers ONLY when SHA256SUMS.txt failed everywhere.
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
                            val parsed = parseReleaseApiJson(readRes.text, tier.label, preferBeta)
                            if (parsed != null) {
                                DiagLogStore.log("Update", "Fallback API check succeeded via ${tier.label}: ${parsed.versionTag} (beta=${parsed.isBetaPackage})")
                                return ReleaseFetchResult.Success(parsed)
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

    private fun parseReleaseApiJson(
        bodyStr: String,
        checkedVia: String,
        preferBeta: Boolean = false
    ): ReleaseUpdateInfo? {
        return try {
            val root = JSONObject(bodyStr)
            val tag = root.optString("tag_name").trim()
            if (!isSafeReleaseTag(tag) || parseSemver(tag) == null) return null
            val notes = root.optString("body").trim()
            // Always pin release page URL to the canonical GitHub repo tag URL.
            val canonicalReleasePage = "https://github.com/$REPO_SLUG/releases/tag/$tag"
            val assets = root.optJSONArray("assets") ?: return null

            data class ApkCandidate(
                val name: String,
                val url: String,
                val size: Long,
                val versionTag: String,
                val isBeta: Boolean
            )

            var preferredStd: ApkCandidate? = null
            var carriedStd: ApkCandidate? = null
            var preferredBeta: ApkCandidate? = null
            var carriedBeta: ApkCandidate? = null
            var fallbackStd: ApkCandidate? = null
            var shaUrl = ""

            for (i in 0 until assets.length()) {
                val a = assets.optJSONObject(i) ?: continue
                val name = a.optString("name").trim()
                val dl = a.optString("browser_download_url").trim()
                if (name == "SHA256SUMS.txt" &&
                    isValidReleaseAssetUrl(dl, tag, "SHA256SUMS.txt")
                ) {
                    shaUrl = dl
                }
                if (isSafeApkName(name) &&
                    !name.contains("unsigned", ignoreCase = true) &&
                    !name.contains("debug", ignoreCase = true) &&
                    isValidReleaseAssetUrl(dl, tag, name)
                ) {
                    val sz = a.optLong("size", 0L).coerceAtLeast(0L)
                    val betaMatch = apkBetaVersionExactRe.matchEntire(name)
                    val stdMatch = if (betaMatch == null) apkVersionExactRe.matchEntire(name) else null
                    when {
                        betaMatch != null -> {
                            val baseTag = betaMatch.groupValues[1].trim()
                            if (isSafeReleaseTag(baseTag) && parseSemver(baseTag) != null) {
                                val cand = ApkCandidate(name, dl, sz, "$baseTag-beta", isBeta = true)
                                if (baseTag.equals(tag, ignoreCase = true)) {
                                    preferredBeta = cand
                                } else if (carriedBeta == null) {
                                    carriedBeta = cand
                                }
                            }
                        }
                        stdMatch != null -> {
                            val baseTag = stdMatch.groupValues[1].trim()
                            if (isSafeReleaseTag(baseTag) && parseSemver(baseTag) != null) {
                                val cand = ApkCandidate(name, dl, sz, baseTag, isBeta = false)
                                if (baseTag.equals(tag, ignoreCase = true)) {
                                    preferredStd = cand
                                } else if (carriedStd == null) {
                                    carriedStd = cand
                                }
                            }
                        }
                        fallbackStd == null && !name.contains("-beta", ignoreCase = true) -> {
                            fallbackStd = ApkCandidate(name, dl, sz, tag, isBeta = false)
                        }
                    }
                }
            }

            val chosen = if (preferBeta) {
                preferredBeta ?: carriedBeta ?: preferredStd ?: carriedStd ?: fallbackStd
            } else {
                preferredStd ?: carriedStd ?: fallbackStd
            } ?: return null

            val canonicalShaUrl = "$ALLOWED_DOWNLOAD_PREFIX$tag/SHA256SUMS.txt"
            if (!isValidReleaseAssetUrl(canonicalShaUrl, tag, "SHA256SUMS.txt")) return null

            ReleaseUpdateInfo(
                versionTag = chosen.versionTag,
                releaseNotes = notes,
                apkName = chosen.name,
                apkRawUrl = chosen.url,
                apkSizeBytes = chosen.size,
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

    private fun parseFromSha256Sums(
        text: String,
        checkedVia: String,
        preferBeta: Boolean = false
    ): ReleaseUpdateInfo? {
        var standardInfo: ReleaseUpdateInfo? = null
        var betaInfo: ReleaseUpdateInfo? = null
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
            val betaMatch = apkBetaVersionExactRe.matchEntire(targetName)
            val stdMatch = if (betaMatch == null) apkVersionExactRe.matchEntire(targetName) else null
            val match = betaMatch ?: stdMatch ?: continue
            val isBeta = betaMatch != null
            val baseTag = match.groupValues[1].trim()
            val apkName = match.value
            if (!isSafeReleaseTag(baseTag) || parseSemver(baseTag) == null) continue
            if (!isSafeApkName(apkName)) continue
            val apkRawUrl = "$ALLOWED_DOWNLOAD_PREFIX$baseTag/$apkName"
            val sha256RawUrl = "$ALLOWED_DOWNLOAD_PREFIX$baseTag/SHA256SUMS.txt"
            if (!isValidReleaseAssetUrl(apkRawUrl, baseTag, apkName)) continue
            if (!isValidReleaseAssetUrl(sha256RawUrl, baseTag, "SHA256SUMS.txt")) continue
            val info = ReleaseUpdateInfo(
                versionTag = if (isBeta) "$baseTag-beta" else baseTag,
                releaseNotes = "",
                apkName = apkName,
                apkRawUrl = apkRawUrl,
                apkSizeBytes = 0L,
                sha256RawUrl = sha256RawUrl,
                expectedSha256 = sha,
                releasePageUrl = "https://github.com/$REPO_SLUG/releases/tag/$baseTag",
                checkedVia = checkedVia,
                assetReleaseTag = baseTag,
                isBetaPackage = isBeta
            )
            if (isBeta && betaInfo == null) {
                betaInfo = info
            } else if (!isBeta && standardInfo == null) {
                standardInfo = info
            }
        }
        return if (preferBeta) (betaInfo ?: standardInfo) else standardInfo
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

        val sigText: String = try {
            val req = Request.Builder()
                .url(reqSigUrl)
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
        return VerifiedSumsResult.Ok(String(sumsBytes, Charsets.UTF_8))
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
        for (tier in buildProxyTiers(context)) {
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
        val isSwitchToBeta = !BuildConfig.IS_VOICE_BETA && info.isBetaPackage
        val isSwitchToStd = BuildConfig.IS_VOICE_BETA && !info.isBetaPackage
        val msg = buildString {
            append("安装包：${info.apkName} ($sizeText)\n")
            when {
                isSwitchToBeta ->
                    append("同包名原地升级到体验版（保留所有已绑定主机与设置），图标将切换为蓝青体验版并开放语音插件入口。\n\n")
                isSwitchToStd ->
                    append("同包名原地切换回标准正式版（保留所有已绑定主机与设置）。\n\n")
                else ->
                    append("支持后台断点续传，下载完成后将自动校验安装包完整性。\n\n")
            }
            append("更新内容：\n")
            append(notes)
        }
        val title = when {
            isSwitchToBeta -> "升级到体验版 ${info.versionTag}"
            isSwitchToStd -> "切换回正式版 ${info.versionTag}"
            else -> "发现新版本 ${info.versionTag}"
        }
        val positiveText = if (isSwitchToBeta) "后台下载体验版" else "后台下载更新"
        ThemeHelper.showConfirmSheet(
            context = activity,
            title = title,
            subtitle = "当前版本 v${BuildConfig.VERSION_NAME}",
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
