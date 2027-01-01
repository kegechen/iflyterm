package io.qzz.ifly.agychat.data

import java.util.Locale

/**
 * Pure-JVM SemVer 2.0, Beta release tag whitelist, deterministic APK classifier (§3.5),
 * GitHub `releases.atom` parser, and mobile-to-PC update channel sync policy.
 *
 * Zero `android.*` or `org.json` dependencies so every matrix case in §8.2 executes directly
 * under `:app:testStandardDebugUnitTest` and `:app:testVoiceBetaDebugUnitTest`.
 */
object UpdateChannelLogic {

    const val CHANNEL_STABLE = "stable"
    const val CHANNEL_BETA = "beta"

    private val stableReleaseTagRe = Regex("""^v?\d+\.\d+\.\d+$""")
    private val betaReleaseTagRe = Regex("""^v?\d+\.\d+\.\d+(?:-(?:beta|rc)(?:\.\d+)?)?$""")

    // §3.5 Priority 1: Explicit new prerelease naming (forward standard)
    private val apkExplicitVoiceBetaRe = Regex(
        """^iFlyTerm-(v\d+\.\d+\.\d+(?:-(?:beta|rc)(?:\.\d+)?)?)-voicebeta-arm64-release\.apk$""",
        RegexOption.IGNORE_CASE
    )
    private val apkExplicitStandardRe = Regex(
        """^iFlyTerm-(v\d+\.\d+\.\d+(?:-(?:beta|rc)(?:\.\d+)?)?)-standard-arm64-release\.apk$""",
        RegexOption.IGNORE_CASE
    )

    // §3.5 Priority 2: Legacy prerelease double-suffix / RC beta naming (e.g. v1.2.1-beta-beta, v1.2.0-rc.4-beta)
    private val apkLegacyPreBetaRe = Regex(
        """^iFlyTerm-(v\d+\.\d+\.\d+-(?:beta|rc)(?:\.\d+)?)-beta-arm64-release\.apk$""",
        RegexOption.IGNORE_CASE
    )

    // §3.5 Priority 3: Context-disambiguated prerelease or stable-beta naming
    private val apkContextPreOrStableBetaRe = Regex(
        """^iFlyTerm-(v\d+\.\d+\.\d+-(?:beta|rc)(?:\.\d+)?)-arm64-release\.apk$""",
        RegexOption.IGNORE_CASE
    )
    private val stableBetaVersionRe = Regex("""^v\d+\.\d+\.\d+-beta$""", RegexOption.IGNORE_CASE)

    // §3.5 Priority 4: Stable Standard naming
    private val apkStableStandardRe = Regex(
        """^iFlyTerm-(v\d+\.\d+\.\d+)-arm64-release\.apk$""",
        RegexOption.IGNORE_CASE
    )
    private val sumsWhitespaceRe = Regex("""\s+""")

    private val atomLinkHrefRe = Regex("""<link\b[^>]*\bhref\s*=\s*["'](https://github\.com/[^"']+)["']""", RegexOption.IGNORE_CASE)
    private val atomIdTagRe = Regex("""<id>\s*([^<]+?)\s*</id>""", RegexOption.IGNORE_CASE)

    data class ParsedSemver(
        val major: Int,
        val minor: Int,
        val patch: Int,
        val prerelease: List<String> = emptyList()
    ) {
        val hasPrerelease: Boolean get() = prerelease.isNotEmpty()
    }

    data class ClassifiedApkAsset(
        val fileName: String,
        val versionTag: String,
        val isBeta: Boolean,
        val priority: Int
    )

    fun normalizeChannel(raw: String?): String {
        return if (raw?.trim()?.equals(CHANNEL_BETA, ignoreCase = true) == true) {
            CHANNEL_BETA
        } else {
            CHANNEL_STABLE
        }
    }

    fun formatChannelSourceLabel(updatedBy: String?): String {
        return when (updatedBy?.trim()?.lowercase(Locale.ROOT)) {
            "mobile_sync" -> "由手机端同步"
            "web_ui" -> "由电脑网页设置"
            "cli" -> "由命令行设置"
            else -> "本机配置"
        }
    }

    fun isSafeStableReleaseTag(tag: String): Boolean {
        val t = tag.trim()
        if (t.contains('/') || t.contains('\\') || t.contains("..")) return false
        return stableReleaseTagRe.matches(t)
    }

    fun isSafeBetaReleaseTag(tag: String): Boolean {
        val t = tag.trim()
        if (t.contains('/') || t.contains('\\') || t.contains("..")) return false
        return betaReleaseTagRe.matches(t)
    }

    fun isSafeReleaseTag(tag: String, allowBeta: Boolean = true): Boolean {
        return if (allowBeta) isSafeBetaReleaseTag(tag) else isSafeStableReleaseTag(tag)
    }

    fun hasSemverPrerelease(raw: String): Boolean {
        val base = raw.trim().substringBefore('+')
        val dash = base.indexOf('-')
        return dash in 0 until base.lastIndex
    }

    fun isDevVersion(raw: String): Boolean {
        val s = raw.trim().lowercase(Locale.ROOT)
        return s == "dev" || s.startsWith("dev-") || s == "voicebeta" ||
            s.contains("-voice") || s.contains("+voice")
    }

    /**
     * Parses a strict SemVer 2.0 version string into `(major, minor, patch, prerelease)`.
     * Strips optional leading `v`/`V` and build metadata (`+...`).
     */
    fun parseSemverFull(raw: String): ParsedSemver? {
        val trimmed = raw.trim()
        if (trimmed.isEmpty() || trimmed.contains('/') || trimmed.contains('\\') || trimmed.contains("..")) {
            return null
        }
        val noBuild = trimmed.removePrefix("v").removePrefix("V").substringBefore('+')
        if (noBuild.isEmpty()) return null
        val dash = noBuild.indexOf('-')
        val corePart = if (dash >= 0) noBuild.substring(0, dash) else noBuild
        val prePart = if (dash >= 0) noBuild.substring(dash + 1) else ""
        if (dash >= 0 && prePart.isEmpty()) return null

        val coreSegs = corePart.split('.')
        if (coreSegs.size != 3) return null
        val nums = IntArray(3)
        for (i in 0..2) {
            val v = coreSegs[i].toIntOrNull() ?: return null
            if (v < 0) return null
            nums[i] = v
        }
        val preSegs = if (prePart.isEmpty()) {
            emptyList()
        } else {
            val list = prePart.split('.')
            if (list.any { it.isEmpty() }) return null
            list
        }
        return ParsedSemver(nums[0], nums[1], nums[2], preSegs)
    }

    /**
     * Compares only the `(major, minor, patch)` triple of two SemVer strings.
     */
    fun compareSemverBase(a: String, b: String): Int? {
        val pa = parseSemverFull(a) ?: return null
        val pb = parseSemverFull(b) ?: return null
        if (pa.major != pb.major) return if (pa.major > pb.major) 1 else -1
        if (pa.minor != pb.minor) return if (pa.minor > pb.minor) 1 else -1
        if (pa.patch != pb.patch) return if (pa.patch > pb.patch) 1 else -1
        return 0
    }

    /**
     * Full SemVer 2.0 total-order comparison aligned 1:1 with Go server `compareSemverFull`:
     * - `v1.2.1 > v1.2.1-rc.2 > v1.2.1-rc.1 > v1.2.1-beta.2 > v1.2.1-beta > v1.2.0`
     * - Numeric identifiers compare numerically (`beta.10 > beta.2`); numeric < alphanumeric;
     *   alphanumeric compares ASCII case-insensitively (`rc > beta`); longer list > shorter prefix (`beta.1 > beta`).
     */
    fun compareSemverFull(a: String, b: String): Int? {
        val pa = parseSemverFull(a) ?: return null
        val pb = parseSemverFull(b) ?: return null
        if (pa.major != pb.major) return if (pa.major > pb.major) 1 else -1
        if (pa.minor != pb.minor) return if (pa.minor > pb.minor) 1 else -1
        if (pa.patch != pb.patch) return if (pa.patch > pb.patch) 1 else -1

        val preA = pa.prerelease
        val preB = pb.prerelease
        if (preA.isEmpty() && preB.isEmpty()) return 0
        if (preA.isEmpty()) return 1
        if (preB.isEmpty()) return -1

        val minLen = minOf(preA.size, preB.size)
        for (i in 0 until minLen) {
            val sa = preA[i]
            val sb = preB[i]
            val na = parseNonNegLong(sa)
            val nb = parseNonNegLong(sb)
            val cmp = when {
                na != null && nb != null -> na.compareTo(nb)
                na != null && nb == null -> -1
                na == null && nb != null -> 1
                else -> sa.lowercase(Locale.ROOT).compareTo(sb.lowercase(Locale.ROOT))
            }
            if (cmp != 0) return if (cmp > 0) 1 else -1
        }
        return when {
            preA.size > preB.size -> 1
            preA.size < preB.size -> -1
            else -> 0
        }
    }

    private fun parseNonNegLong(s: String): Long? {
        if (s.isEmpty() || !s.all { it in '0'..'9' }) return null
        return s.toLongOrNull()
    }

    /**
     * Classifies an APK asset filename using the §3.5 4-tier priority matrix.
     */
    fun classifyApkAsset(
        fileName: String,
        sourceReleaseTag: String,
        releaseHasExplicitBetaApk: Boolean = false
    ): ClassifiedApkAsset? {
        val name = fileName.trim()
        if (name.isEmpty() || name.contains('/') || name.contains('\\') || name.contains("..")) return null
        if (name.contains("unsigned", ignoreCase = true) || name.contains("debug", ignoreCase = true)) return null

        apkExplicitVoiceBetaRe.matchEntire(name)?.let { m ->
            val v = m.groupValues[1].trim()
            if (isSafeBetaReleaseTag(v) && parseSemverFull(v) != null) {
                return ClassifiedApkAsset(name, v, isBeta = true, priority = 1)
            }
        }
        apkExplicitStandardRe.matchEntire(name)?.let { m ->
            val v = m.groupValues[1].trim()
            if (isSafeBetaReleaseTag(v) && parseSemverFull(v) != null) {
                return ClassifiedApkAsset(name, v, isBeta = false, priority = 1)
            }
        }
        apkLegacyPreBetaRe.matchEntire(name)?.let { m ->
            val v = m.groupValues[1].trim()
            if (isSafeBetaReleaseTag(v) && parseSemverFull(v) != null) {
                return ClassifiedApkAsset(name, v, isBeta = true, priority = 2)
            }
        }
        apkContextPreOrStableBetaRe.matchEntire(name)?.let { m ->
            val v = m.groupValues[1].trim()
            if (isSafeBetaReleaseTag(v) && parseSemverFull(v) != null) {
                val sourceIsPre = hasSemverPrerelease(sourceReleaseTag)
                val isBeta = !sourceIsPre && !releaseHasExplicitBetaApk && stableBetaVersionRe.matches(v)
                return ClassifiedApkAsset(name, v, isBeta = isBeta, priority = 3)
            }
        }
        apkStableStandardRe.matchEntire(name)?.let { m ->
            val v = m.groupValues[1].trim()
            if (isSafeStableReleaseTag(v) && parseSemverFull(v) != null) {
                return ClassifiedApkAsset(name, v, isBeta = false, priority = 4)
            }
        }
        return null
    }

    /**
     * Classifies a batch of APK names belonging to [sourceReleaseTag] with full two-pass context
     * disambiguation, and applies the §3.5 Fail-Closed selection rule:
     * - When `preferBeta == true` and `sourceReleaseTag` is a prerelease, MUST pick a VoiceBeta
     *   package (`isBeta == true`); returns `null` rather than downgrading a Beta user to Standard.
     */
    fun selectBestApkFromNames(
        apkNames: List<String>,
        sourceReleaseTag: String,
        preferBeta: Boolean
    ): ClassifiedApkAsset? {
        if (apkNames.isEmpty()) return null
        // Pass 1: detect whether this release contains any Priority 1/2 explicit VoiceBeta APK.
        val hasExplicitBeta = apkNames.any { n ->
            val trimmed = n.trim()
            !trimmed.contains("unsigned", ignoreCase = true) &&
                !trimmed.contains("debug", ignoreCase = true) &&
                (apkExplicitVoiceBetaRe.matches(trimmed) || apkLegacyPreBetaRe.matches(trimmed))
        }
        val classified = apkNames.mapNotNull { classifyApkAsset(it, sourceReleaseTag, hasExplicitBeta) }
        if (classified.isEmpty()) return null

        val betaBest = classified.filter { it.isBeta }.minWithOrNull(
            compareBy<ClassifiedApkAsset>(
                { it.priority },
                { if (it.versionTag.equals(sourceReleaseTag, ignoreCase = true)) 0 else 1 }
            )
        )
        val stdBest = classified.filter { !it.isBeta }.minWithOrNull(
            compareBy<ClassifiedApkAsset>(
                { it.priority },
                { if (it.versionTag.equals(sourceReleaseTag, ignoreCase = true)) 0 else 1 }
            )
        )

        return if (preferBeta) {
            if (hasSemverPrerelease(sourceReleaseTag)) {
                // Fail-Closed: prerelease MUST provide a verified VoiceBeta package for Beta channel.
                betaBest
            } else {
                betaBest ?: stdBest
            }
        } else {
            stdBest
        }
    }

    /**
     * Android dual-flavor update decision (aligned with §2.3 even/odd versionCode rules):
     * - `wantBeta && remoteIsBeta`:
     *   - Standard -> Beta: allow same base or higher (`cmpBase >= 0`, e.g. 1.2.0 -> 1.2.0-beta or 1.2.1-beta)
     *   - Beta -> Beta: strictly require `compareSemverFull(remoteVersionTag, currentVersion) > 0`
     *     (NEVER compare `remoteAssetTag` against `currentVersion`, otherwise `v1.2.1` Stable release
     *     or server-only carry-forward hosting `v1.2.1-beta` would infinitely prompt `1.2.1-beta` users!)
     * - `!wantBeta || !remoteIsBeta` (Standard APK):
     *   - Strictly require `cmpBase > 0` so Android `voiceBeta` (odd `versionCode = std + 1`) NEVER
     *     attempts a same-base downgrade to Standard (even `versionCode`).
     */
    fun shouldOfferAndroidUpdate(
        remoteVersionTag: String,
        @Suppress("UNUSED_PARAMETER") remoteAssetTag: String,
        remoteIsBeta: Boolean,
        currentVersion: String,
        currentIsBeta: Boolean,
        wantBeta: Boolean
    ): Boolean {
        val cmpBase = compareSemverBase(remoteVersionTag, currentVersion) ?: return false
        if (wantBeta && remoteIsBeta) {
            if (!currentIsBeta) {
                return cmpBase >= 0
            }
            val cmpFull = compareSemverFull(remoteVersionTag, currentVersion) ?: return false
            return cmpFull > 0
        }
        return cmpBase > 0
    }

    /**
     * Extracts and validates release tag from a GitHub release tag/redirect URL:
     * `https://github.com/<repoSlug>/releases/tag/<tag>`
     */
    fun parseReleaseTagFromLocationUrl(
        location: String,
        repoSlug: String,
        allowBeta: Boolean
    ): String? {
        val raw = location.trim()
        if (raw.isEmpty() || raw.contains("..")) return null
        val prefix = "https://github.com/$repoSlug/releases/tag/"
        val tagPart = when {
            raw.startsWith(prefix, ignoreCase = true) -> raw.substring(prefix.length)
            raw.startsWith("/$repoSlug/releases/tag/", ignoreCase = true) ->
                raw.substring("/$repoSlug/releases/tag/".length)
            else -> return null
        }
        val cleanTag = tagPart.substringBefore('?').substringBefore('#').trim()
        if (cleanTag.isEmpty() || cleanTag.contains('/') || cleanTag.contains('\\')) return null
        return if (isSafeReleaseTag(cleanTag, allowBeta)) cleanTag else null
    }

    /**
     * Parses candidate release tags from GitHub `releases.atom` XML (§3.3).
     * Strictly validates host `github.com`, repo path `/<repoSlug>/releases/tag/<tag>`, and
     * tag whitelist regex; returns deduplicated tags sorted by SemVer 2.0 descending.
     */
    fun parseReleaseTagsFromAtomXml(
        xml: String,
        repoSlug: String,
        allowBeta: Boolean
    ): List<String> {
        if (xml.isBlank()) return emptyList()
        val found = LinkedHashSet<String>()
        for (m in atomLinkHrefRe.findAll(xml)) {
            val url = m.groupValues[1].trim()
            parseReleaseTagFromLocationUrl(url, repoSlug, allowBeta)?.let { found.add(it) }
        }
        if (found.isEmpty()) {
            // Secondary fallback: GitHub Atom <id>tag:github.com,2008:Repository/<id>/<tag></id>
            for (m in atomIdTagRe.findAll(xml)) {
                val idVal = m.groupValues[1].trim()
                if (idVal.startsWith("tag:github.com,", ignoreCase = true) && idVal.contains(":Repository/")) {
                    val candidate = idVal.substringAfterLast('/').trim()
                    if (isSafeReleaseTag(candidate, allowBeta)) {
                        found.add(candidate)
                    }
                }
            }
        }
        return found.sortedWith { a, b ->
            -(compareSemverFull(a, b) ?: 0)
        }
    }

    /**
     * Selects up to [maxProbes] (default 3) top SemVer-descending candidate tags to probe in Stage 2.
     * Filters to candidates that could plausibly update [currentVersion] (plus always keeps the
     * single highest tag when already up-to-date so callers distinguish "up-to-date" from "network error").
     */
    fun selectCandidateTagsToProbe(
        sortedDescTags: List<String>,
        currentVersion: String,
        currentIsBeta: Boolean,
        preferBeta: Boolean,
        maxProbes: Int = 3
    ): List<String> {
        val valid = sortedDescTags
            .map { it.trim() }
            .filter { isSafeReleaseTag(it, allowBeta = preferBeta) && parseSemverFull(it) != null }
            .distinctBy { it.lowercase(Locale.ROOT) }
            .sortedWith { a, b -> -(compareSemverFull(a, b) ?: 0) }
        if (valid.isEmpty() || maxProbes <= 0) return emptyList()

        val promising = valid.filter { tag ->
            val cmpBase = compareSemverBase(tag, currentVersion) ?: return@filter false
            val cmpFull = compareSemverFull(tag, currentVersion) ?: return@filter false
            when {
                preferBeta && !currentIsBeta -> cmpBase >= 0
                preferBeta && currentIsBeta -> cmpFull > 0 || cmpBase > 0
                else -> cmpBase > 0
            }
        }
        return if (promising.isNotEmpty()) {
            promising.take(maxProbes)
        } else {
            listOf(valid.first())
        }
    }

    /**
     * Decides whether an observed PC host should be automatically synced to Beta on connection
     * (offline compensation + multi-phone/multi-host anti-overwrite safety, §5.2).
     *
     * Key invariant: NEVER returns true when `betaChannelEnabled == false` — a second phone on
     * Stable will never silently revert a Beta PC back to Stable.
     */
    fun shouldAutoSyncHostToBeta(
        betaChannelEnabled: Boolean,
        syncBetaToPcEnabled: Boolean,
        hostId: String,
        health: ServerHealthInfo?,
        pendingFollowBeta: Boolean,
        syncedHosts: Set<String>,
        optOutHosts: Set<String>
    ): Boolean {
        if (!betaChannelEnabled || !syncBetaToPcEnabled) return false
        if (hostId.isBlank() || health == null) return false
        if (health.versionMissing || isDevVersion(health.serverVersion)) return false
        if (health.updateChannelLocked) return false
        if (normalizeChannel(health.updateChannel) != CHANNEL_STABLE) return false
        if (hostId in optOutHosts) return false
        return pendingFollowBeta || hostId !in syncedHosts
    }

    /**
     * Returns true when a PC host on Beta channel has already background-staged a newer Beta/Stable
     * build (even if the mobile app itself is still on an older Stable version), §5.2 Scene C.
     */
    fun hasNewerStagedOnBetaChannel(health: ServerHealthInfo?): Boolean {
        if (health == null || health.versionMissing) return false
        if (normalizeChannel(health.updateChannel) != CHANNEL_BETA) return false
        val staged = health.stagedUpdateVersion.trim()
        val current = health.serverVersion.trim()
        if (staged.isEmpty() || current.isEmpty()) return false
        if (isDevVersion(current) || health.frozenVersions.isNotEmpty()) return false
        if (!isSafeBetaReleaseTag(staged)) return false
        val cmp = compareSemverFull(staged, current) ?: return false
        return cmp > 0
    }

    /**
     * Fallback release tag extractor used ONLY in Stable Stage 1B after Ed25519 signature
     * verification succeeds, when a transparent proxy followed 302 redirects server-side and hid
     * the GitHub release tag URL from the HTTP response chain.
     *
     * Strictly matches pure Stable Standard APK entries (`^iFlyTerm-(v\d+\.\d+\.\d+)-arm64-release\.apk$`)
     * with valid 64-hex SHA-256 and `isSafeStableReleaseTag`, and is NEVER used in Beta Stage 2.
     */
    fun extractStableReleaseTagFromVerifiedSums(sumsText: String): String? {
        var highest: String? = null
        for (rawLine in sumsText.lineSequence()) {
            val line = rawLine.trim()
            if (line.isEmpty() || line.startsWith("#")) continue
            val parts = line.split(sumsWhitespaceRe, limit = 2)
            if (parts.size != 2) continue
            val sha = parts[0].trim()
            if (sha.length != 64 || !sha.all { it in '0'..'9' || it in 'a'..'f' || it in 'A'..'F' }) continue
            val fileName = parts[1].trim()
                .removePrefix("*")
                .replace('\\', '/')
                .substringAfterLast('/')
            val m = apkStableStandardRe.matchEntire(fileName) ?: continue
            val tag = m.groupValues[1].trim()
            if (!isSafeStableReleaseTag(tag) || parseSemverFull(tag) == null) continue
            if (highest == null || (compareSemverFull(tag, highest) ?: 0) > 0) {
                highest = tag
            }
        }
        return highest
    }
}
