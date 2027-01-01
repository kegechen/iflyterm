package io.qzz.ifly.agychat.data

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pure-JVM §8.2 full-matrix unit tests for dual-end Beta update channel sync:
 * - SemVer 2.0 total order & Beta/Stable tag whitelist
 * - §3.5 4-tier APK asset classifier (live v1.2.1-beta/beta-beta, RC, stable, new -standard/-voicebeta)
 * - Fail-Closed `AppUpdateManager.parseFromSha256Sums` locked `assetReleaseTag`
 * - GitHub `releases.atom` parser & Top-3 candidate selection
 * - Android anti-downgrade (`currentIsBeta && !wantBeta`) & Beta->Beta upgrades
 * - PC channel auto-sync (`pendingFollowBeta`, `optOutHosts`, multi-phone anti-overwrite, env lock)
 * - `hasNewerStagedOnBetaChannel` & `ServerUpgradeManager.compareSemver`
 */
class UpdateChannelLogicTest {

    private val shaA = "a".repeat(64)
    private val shaB = "b".repeat(64)

    // ── 1. SemVer 2.0 & Tag Whitelist ─────────────────────────────────────────

    @Test
    fun semverFullOrderingMatchesSpec() {
        val ordered = listOf(
            "v1.2.0",
            "v1.2.1-beta",
            "v1.2.1-beta.1",
            "v1.2.1-beta.2",
            "v1.2.1-beta.10",
            "v1.2.1-rc.1",
            "v1.2.1-rc.2",
            "v1.2.1"
        )
        for (i in 0 until ordered.lastIndex) {
            val lo = ordered[i]
            val hi = ordered[i + 1]
            assertEquals("Expected $lo < $hi", -1, UpdateChannelLogic.compareSemverFull(lo, hi))
            assertEquals("Expected $hi > $lo", 1, UpdateChannelLogic.compareSemverFull(hi, lo))
            assertEquals("Expected ServerUpgradeManager $lo < $hi", -1, ServerUpgradeManager.compareSemver(lo, hi))
        }
        assertEquals(0, UpdateChannelLogic.compareSemverFull("v1.2.1-beta", "1.2.1-beta"))
        assertEquals(0, UpdateChannelLogic.compareSemverFull("v1.2.1-beta+build49", "v1.2.1-beta"))
    }

    @Test
    fun tagWhitelistRejectsUnsafeAndUnknownPrereleases() {
        assertTrue(UpdateChannelLogic.isSafeStableReleaseTag("v1.2.0"))
        assertFalse(UpdateChannelLogic.isSafeStableReleaseTag("v1.2.1-beta"))

        assertTrue(UpdateChannelLogic.isSafeBetaReleaseTag("v1.2.0"))
        assertTrue(UpdateChannelLogic.isSafeBetaReleaseTag("v1.2.1-beta"))
        assertTrue(UpdateChannelLogic.isSafeBetaReleaseTag("v1.2.1-beta.2"))
        assertTrue(UpdateChannelLogic.isSafeBetaReleaseTag("v1.2.0-rc.4"))

        // Rejected: non-beta/rc prereleases, path traversal, double suffix tags
        assertFalse(UpdateChannelLogic.isSafeBetaReleaseTag("v1.2.1-alpha"))
        assertFalse(UpdateChannelLogic.isSafeBetaReleaseTag("v1.2.1-dev"))
        assertFalse(UpdateChannelLogic.isSafeBetaReleaseTag("v1.2.1-beta-beta"))
        assertFalse(UpdateChannelLogic.isSafeBetaReleaseTag("../v1.2.1-beta"))
        assertFalse(UpdateChannelLogic.isSafeBetaReleaseTag("v1.2.1-beta/evil"))
    }

    // ── 2. §3.5 APK Classifier Full Matrix (4 Scenarios + Fail-Closed) ───────

    @Test
    fun apkClassifierHandlesLiveV121BetaDoubleSuffix() {
        val names = listOf(
            "iFlyTerm-v1.2.1-beta-arm64-release.apk",
            "iFlyTerm-v1.2.1-beta-beta-arm64-release.apk"
        )
        val betaPick = UpdateChannelLogic.selectBestApkFromNames(names, "v1.2.1-beta", preferBeta = true)
        assertNotNull(betaPick)
        assertEquals("iFlyTerm-v1.2.1-beta-beta-arm64-release.apk", betaPick!!.fileName)
        assertEquals("v1.2.1-beta", betaPick.versionTag)
        assertTrue(betaPick.isBeta)

        val stdPick = UpdateChannelLogic.selectBestApkFromNames(names, "v1.2.1-beta", preferBeta = false)
        assertNotNull(stdPick)
        assertEquals("iFlyTerm-v1.2.1-beta-arm64-release.apk", stdPick!!.fileName)
        assertEquals("v1.2.1-beta", stdPick.versionTag)
        assertFalse(stdPick.isBeta)
    }

    @Test
    fun apkClassifierFailClosedWhenBetaMissingOnPrerelease() {
        // Live v1.2.1-beta release missing its VoiceBeta APK: MUST return null when preferBeta=true
        // rather than silently downgrading Beta users to Standard.
        val onlyStandard = listOf("iFlyTerm-v1.2.1-beta-arm64-release.apk")
        val betaPick = UpdateChannelLogic.selectBestApkFromNames(onlyStandard, "v1.2.1-beta", preferBeta = true)
        assertNull("Must fail closed instead of installing Standard APK for Beta channel", betaPick)
    }

    @Test
    fun apkClassifierHandlesHistoricalRcRelease() {
        val names = listOf(
            "iFlyTerm-v1.2.0-rc.4-arm64-release.apk",
            "iFlyTerm-v1.2.0-rc.4-beta-arm64-release.apk"
        )
        val betaPick = UpdateChannelLogic.selectBestApkFromNames(names, "v1.2.0-rc.4", preferBeta = true)
        assertNotNull(betaPick)
        assertEquals("iFlyTerm-v1.2.0-rc.4-beta-arm64-release.apk", betaPick!!.fileName)
        assertEquals("v1.2.0-rc.4", betaPick.versionTag)
        assertTrue(betaPick.isBeta)

        val stdPick = UpdateChannelLogic.selectBestApkFromNames(names, "v1.2.0-rc.4", preferBeta = false)
        assertNotNull(stdPick)
        assertEquals("iFlyTerm-v1.2.0-rc.4-arm64-release.apk", stdPick!!.fileName)
        assertFalse(stdPick.isBeta)
    }

    @Test
    fun apkClassifierHandlesStableReleaseDualFlavor() {
        val names = listOf(
            "iFlyTerm-v1.2.0-arm64-release.apk",
            "iFlyTerm-v1.2.0-beta-arm64-release.apk"
        )
        val betaPick = UpdateChannelLogic.selectBestApkFromNames(names, "v1.2.0", preferBeta = true)
        assertNotNull(betaPick)
        assertEquals("iFlyTerm-v1.2.0-beta-arm64-release.apk", betaPick!!.fileName)
        assertEquals("v1.2.0-beta", betaPick.versionTag)
        assertTrue(betaPick.isBeta)

        val stdPick = UpdateChannelLogic.selectBestApkFromNames(names, "v1.2.0", preferBeta = false)
        assertNotNull(stdPick)
        assertEquals("iFlyTerm-v1.2.0-arm64-release.apk", stdPick!!.fileName)
        assertEquals("v1.2.0", stdPick.versionTag)
        assertFalse(stdPick.isBeta)
    }

    @Test
    fun apkClassifierHandlesNewExplicitStandardAndVoiceBetaNaming() {
        val names = listOf(
            "iFlyTerm-v1.2.2-beta-standard-arm64-release.apk",
            "iFlyTerm-v1.2.2-beta-voicebeta-arm64-release.apk"
        )
        val betaPick = UpdateChannelLogic.selectBestApkFromNames(names, "v1.2.2-beta", preferBeta = true)
        assertNotNull(betaPick)
        assertEquals("iFlyTerm-v1.2.2-beta-voicebeta-arm64-release.apk", betaPick!!.fileName)
        assertEquals("v1.2.2-beta", betaPick.versionTag)
        assertTrue(betaPick.isBeta)

        val stdPick = UpdateChannelLogic.selectBestApkFromNames(names, "v1.2.2-beta", preferBeta = false)
        assertNotNull(stdPick)
        assertEquals("iFlyTerm-v1.2.2-beta-standard-arm64-release.apk", stdPick!!.fileName)
        assertEquals("v1.2.2-beta", stdPick.versionTag)
        assertFalse(stdPick.isBeta)
    }

    // ── 3. AppUpdateManager.parseFromSha256Sums Locked assetReleaseTag ────────

    @Test
    fun parseFromSha256SumsLocksAssetReleaseTagForPrerelease() {
        val sums = """
            $shaA  iFlyTerm-v1.2.1-beta-arm64-release.apk
            $shaB  iFlyTerm-v1.2.1-beta-beta-arm64-release.apk
        """.trimIndent()

        val info = AppUpdateManager.parseFromSha256Sums(
            text = sums,
            checkedVia = "Cloudflare 加速",
            preferBeta = true,
            sourceReleaseTag = "v1.2.1-beta"
        )
        assertNotNull(info)
        assertEquals("v1.2.1-beta", info!!.assetReleaseTag)
        assertEquals("v1.2.1-beta", info.effectiveAssetTag())
        assertEquals("iFlyTerm-v1.2.1-beta-beta-arm64-release.apk", info.apkName)
        assertEquals(shaB, info.expectedSha256)
        assertEquals(
            "https://github.com/kegechen/iflyterm/releases/download/v1.2.1-beta/iFlyTerm-v1.2.1-beta-beta-arm64-release.apk",
            info.apkRawUrl
        )
        assertEquals(
            "https://github.com/kegechen/iflyterm/releases/download/v1.2.1-beta/SHA256SUMS.txt",
            info.sha256RawUrl
        )
        assertTrue(info.isBetaPackage)
    }

    @Test
    fun parseFromSha256SumsSkipsIncompletePrereleaseWithoutVoiceBeta() {
        val incomplete = "$shaA  iFlyTerm-v1.2.2-beta-arm64-release.apk\n"
        val info = AppUpdateManager.parseFromSha256Sums(
            text = incomplete,
            checkedVia = "GitHub 直连",
            preferBeta = true,
            sourceReleaseTag = "v1.2.2-beta"
        )
        assertNull(info)
    }

    // ── 4. Atom XML Parser & Top-3 Candidate Probe Selection ─────────────────

    @Test
    fun atomXmlParserFiltersWhitelistAndSortsSemverDescending() {
        val xml = """
            <?xml version="1.0" encoding="UTF-8"?>
            <feed xmlns="http://www.w3.org/2005/Atom">
              <entry><link rel="alternate" type="text/html" href="https://github.com/kegechen/iflyterm/releases/tag/v1.2.0"/></entry>
              <entry><link rel="alternate" type="text/html" href="https://github.com/kegechen/iflyterm/releases/tag/v1.2.1-beta"/></entry>
              <entry><link rel="alternate" type="text/html" href="https://github.com/kegechen/iflyterm/releases/tag/v1.2.1-beta.2"/></entry>
              <entry><link rel="alternate" type="text/html" href="https://github.com/kegechen/iflyterm/releases/tag/v1.2.1-rc.1"/></entry>
              <entry><link rel="alternate" type="text/html" href="https://github.com/kegechen/iflyterm/releases/tag/v1.2.2-alpha"/></entry>
              <entry><link rel="alternate" type="text/html" href="https://evil.example.com/kegechen/iflyterm/releases/tag/v9.9.9-beta"/></entry>
            </feed>
        """.trimIndent()

        val betaTags = UpdateChannelLogic.parseReleaseTagsFromAtomXml(xml, "kegechen/iflyterm", allowBeta = true)
        assertEquals(listOf("v1.2.1-rc.1", "v1.2.1-beta.2", "v1.2.1-beta", "v1.2.0"), betaTags)

        val probes = UpdateChannelLogic.selectCandidateTagsToProbe(
            sortedDescTags = betaTags,
            currentVersion = "1.2.0",
            currentIsBeta = false,
            preferBeta = true,
            maxProbes = 3
        )
        assertEquals(listOf("v1.2.1-rc.1", "v1.2.1-beta.2", "v1.2.1-beta"), probes)
    }

    // ── 5. Android Anti-Downgrade & Upgrade Decision ──────────────────────────

    @Test
    fun androidUpgradeForbidsSameBaseBetaToStandardDowngrade() {
        // User on 1.2.1-beta (odd versionCode 51) turns off Beta; 1.2.1 Standard (even 50) MUST NOT offer
        assertFalse(
            UpdateChannelLogic.shouldOfferAndroidUpdate(
                remoteVersionTag = "v1.2.1",
                remoteAssetTag = "v1.2.1",
                remoteIsBeta = false,
                currentVersion = "1.2.1-beta",
                currentIsBeta = true,
                wantBeta = false
            )
        )
        // Next higher Stable 1.2.2 (even 52) MUST offer clean migration back to Standard
        assertTrue(
            UpdateChannelLogic.shouldOfferAndroidUpdate(
                remoteVersionTag = "v1.2.2",
                remoteAssetTag = "v1.2.2",
                remoteIsBeta = false,
                currentVersion = "1.2.1-beta",
                currentIsBeta = true,
                wantBeta = false
            )
        )
        // Beta -> newer Beta (1.2.1-beta -> 1.2.1-beta.2) MUST offer
        assertTrue(
            UpdateChannelLogic.shouldOfferAndroidUpdate(
                remoteVersionTag = "v1.2.1-beta.2",
                remoteAssetTag = "v1.2.1-beta.2",
                remoteIsBeta = true,
                currentVersion = "1.2.1-beta",
                currentIsBeta = true,
                wantBeta = true
            )
        )
        // Beta -> same Beta (1.2.1-beta -> 1.2.1-beta) MUST NOT offer
        assertFalse(
            UpdateChannelLogic.shouldOfferAndroidUpdate(
                remoteVersionTag = "v1.2.1-beta",
                remoteAssetTag = "v1.2.1-beta",
                remoteIsBeta = true,
                currentVersion = "1.2.1-beta",
                currentIsBeta = true,
                wantBeta = true
            )
        )
        // P0 regression: VoiceBeta 1.2.1-beta checking Stable v1.2.1 (hosting v1.2.1-beta APK) MUST NOT loop!
        assertFalse(
            UpdateChannelLogic.shouldOfferAndroidUpdate(
                remoteVersionTag = "v1.2.1-beta",
                remoteAssetTag = "v1.2.1",
                remoteIsBeta = true,
                currentVersion = "1.2.1-beta",
                currentIsBeta = true,
                wantBeta = true
            )
        )
        // P0 regression: VoiceBeta 1.2.1-beta checking server-only v1.2.2 carrying forward v1.2.1-beta APK MUST NOT loop!
        assertFalse(
            UpdateChannelLogic.shouldOfferAndroidUpdate(
                remoteVersionTag = "v1.2.1-beta",
                remoteAssetTag = "v1.2.2",
                remoteIsBeta = true,
                currentVersion = "1.2.1-beta",
                currentIsBeta = true,
                wantBeta = true
            )
        )
        // Standard 1.2.0 -> same-base 1.2.0-beta (in-place switch to VoiceBeta) MUST offer
        assertTrue(
            UpdateChannelLogic.shouldOfferAndroidUpdate(
                remoteVersionTag = "v1.2.0-beta",
                remoteAssetTag = "v1.2.0",
                remoteIsBeta = true,
                currentVersion = "1.2.0",
                currentIsBeta = false,
                wantBeta = true
            )
        )
    }

    // ── 6. Mobile-to-PC Auto-Sync Policy & Anti-Overwrite Safety ─────────────

    @Test
    fun autoSyncPolicyCoversOfflineCompensationOptOutEnvLockAndSecondPhone() {
        val stableHealth = ServerHealthInfo(
            hostId = "host-1",
            serverVersion = "v1.2.0",
            updateChannel = "stable",
            updateChannelLocked = false
        )
        val betaHealth = stableHealth.copy(updateChannel = "beta")
        val lockedHealth = stableHealth.copy(updateChannelLocked = true)

        // First connect with Beta enabled & sync enabled -> auto-sync
        assertTrue(
            UpdateChannelLogic.shouldAutoSyncHostToBeta(
                betaChannelEnabled = true,
                syncBetaToPcEnabled = true,
                hostId = "host-1",
                health = stableHealth,
                pendingFollowBeta = true,
                syncedHosts = emptySet(),
                optOutHosts = emptySet()
            )
        )
        // Opted-out host MUST NOT be silently forced back to Beta
        assertFalse(
            UpdateChannelLogic.shouldAutoSyncHostToBeta(
                betaChannelEnabled = true,
                syncBetaToPcEnabled = true,
                hostId = "host-1",
                health = stableHealth,
                pendingFollowBeta = true,
                syncedHosts = emptySet(),
                optOutHosts = setOf("host-1")
            )
        )
        // Env-locked host MUST NOT auto-sync
        assertFalse(
            UpdateChannelLogic.shouldAutoSyncHostToBeta(
                betaChannelEnabled = true,
                syncBetaToPcEnabled = true,
                hostId = "host-1",
                health = lockedHealth,
                pendingFollowBeta = true,
                syncedHosts = emptySet(),
                optOutHosts = emptySet()
            )
        )
        // Already synced host (without pendingFollowBeta) MUST NOT re-sync if user reverted PC locally
        assertFalse(
            UpdateChannelLogic.shouldAutoSyncHostToBeta(
                betaChannelEnabled = true,
                syncBetaToPcEnabled = true,
                hostId = "host-1",
                health = stableHealth,
                pendingFollowBeta = false,
                syncedHosts = setOf("host-1"),
                optOutHosts = emptySet()
            )
        )
        // Already on Beta -> no-op
        assertFalse(
            UpdateChannelLogic.shouldAutoSyncHostToBeta(
                betaChannelEnabled = true,
                syncBetaToPcEnabled = true,
                hostId = "host-1",
                health = betaHealth,
                pendingFollowBeta = true,
                syncedHosts = emptySet(),
                optOutHosts = emptySet()
            )
        )
        // Second phone on Stable connecting to Beta PC -> NEVER auto-syncs / never reverts PC
        assertFalse(
            UpdateChannelLogic.shouldAutoSyncHostToBeta(
                betaChannelEnabled = false,
                syncBetaToPcEnabled = true,
                hostId = "host-1",
                health = betaHealth,
                pendingFollowBeta = false,
                syncedHosts = emptySet(),
                optOutHosts = emptySet()
            )
        )
    }

    // ── 7. Scene C: Staged Beta Auto-Upgrade Detection & Source Labels ───────

    @Test
    fun hasNewerStagedOnBetaChannelDetectsStagedPrerelease() {
        val betaStaged = ServerHealthInfo(
            hostId = "host-1",
            serverVersion = "v1.2.0",
            updateChannel = "beta",
            stagedUpdateVersion = "v1.2.1-beta"
        )
        assertTrue(UpdateChannelLogic.hasNewerStagedOnBetaChannel(betaStaged))
        assertTrue(ServerUpgradeManager.hasNewerStagedOnBetaChannel(betaStaged))

        // Frozen version blocks auto-trigger
        assertFalse(UpdateChannelLogic.hasNewerStagedOnBetaChannel(betaStaged.copy(frozenVersions = listOf("v1.2.1-beta"))))
        // Stable channel does not trigger beta-staged fast path
        assertFalse(UpdateChannelLogic.hasNewerStagedOnBetaChannel(betaStaged.copy(updateChannel = "stable")))
        // Older or equal staged version does not trigger
        assertFalse(UpdateChannelLogic.hasNewerStagedOnBetaChannel(betaStaged.copy(stagedUpdateVersion = "v1.2.0")))
        // Dev server build never auto-triggers
        assertFalse(UpdateChannelLogic.hasNewerStagedOnBetaChannel(betaStaged.copy(serverVersion = "dev")))
    }

    @Test
    fun formatChannelSourceLabelUsesFriendlyChineseWithoutRawEnums() {
        assertEquals("由手机端同步", UpdateChannelLogic.formatChannelSourceLabel("mobile_sync"))
        assertEquals("由电脑网页设置", UpdateChannelLogic.formatChannelSourceLabel("web_ui"))
        assertEquals("由命令行设置", UpdateChannelLogic.formatChannelSourceLabel("cli"))
        assertEquals("本机配置", UpdateChannelLogic.formatChannelSourceLabel(""))
        assertEquals("本机配置", UpdateChannelLogic.formatChannelSourceLabel("unknown"))
    }

    @Test
    fun extractReleaseTagFromDownloadUrlValidatesHostAndProxyPrefix() {
        assertEquals(
            "v1.2.1",
            AppUpdateManager.extractReleaseTagFromDownloadUrl(
                "https://github.com/kegechen/iflyterm/releases/download/v1.2.1/SHA256SUMS.txt"
            )
        )
        assertEquals(
            "v1.2.1-beta",
            AppUpdateManager.extractReleaseTagFromDownloadUrl(
                "https://gh.ifly.qzz.io/https://github.com/kegechen/iflyterm/releases/download/v1.2.1-beta/SHA256SUMS.txt",
                tierPrefix = "https://gh.ifly.qzz.io/"
            )
        )
        assertEquals(
            "",
            AppUpdateManager.extractReleaseTagFromDownloadUrl(
                "https://evil.example.com/kegechen/iflyterm/releases/download/v1.2.1/SHA256SUMS.txt"
            )
        )
        assertEquals(
            "",
            AppUpdateManager.extractReleaseTagFromDownloadUrl(
                "http://github.com/kegechen/iflyterm/releases/download/v1.2.1/SHA256SUMS.txt"
            )
        )
    }

    @Test
    fun extractStableReleaseTagFromVerifiedSumsAcceptsOnlyPureStableStandardApk() {
        val stableSums = """
            $shaA  iFlyTerm-v1.2.1-arm64-release.apk
            $shaB  iFlyTerm-v1.2.1-beta-arm64-release.apk
        """.trimIndent()
        assertEquals("v1.2.1", UpdateChannelLogic.extractStableReleaseTagFromVerifiedSums(stableSums))

        // Prerelease-only sums MUST NOT be accepted as a Stable fallback tag
        val prereleaseSums = """
            $shaA  iFlyTerm-v1.2.2-beta-arm64-release.apk
            $shaB  iFlyTerm-v1.2.2-beta-beta-arm64-release.apk
        """.trimIndent()
        assertNull(UpdateChannelLogic.extractStableReleaseTagFromVerifiedSums(prereleaseSums))

        // Invalid SHA length or unsafe filename MUST return null
        val invalidSha = "deadbeef  iFlyTerm-v1.2.1-arm64-release.apk"
        assertNull(UpdateChannelLogic.extractStableReleaseTagFromVerifiedSums(invalidSha))
    }

    @Test
    fun clearingOptOutRestoresOfflineReconnectBetaAutoSync() {
        val stableHealth = ServerHealthInfo(
            hostId = "host-1",
            serverVersion = "v1.2.0",
            updateChannel = "stable",
            updateChannelLocked = false
        )
        // Before clearing optOutHosts, host-1 is blocked from auto-sync
        assertFalse(
            UpdateChannelLogic.shouldAutoSyncHostToBeta(
                betaChannelEnabled = true,
                syncBetaToPcEnabled = true,
                hostId = "host-1",
                health = stableHealth,
                pendingFollowBeta = true,
                syncedHosts = emptySet(),
                optOutHosts = setOf("host-1")
            )
        )
        // After clearHostBetaOptOut removes host-1, offline reconnect compensation triggers
        assertTrue(
            UpdateChannelLogic.shouldAutoSyncHostToBeta(
                betaChannelEnabled = true,
                syncBetaToPcEnabled = true,
                hostId = "host-1",
                health = stableHealth,
                pendingFollowBeta = true,
                syncedHosts = emptySet(),
                optOutHosts = emptySet()
            )
        )
    }
}
