package io.qzz.ifly.agychat.data

import android.os.Handler
import android.os.Looper
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.BuildConfig
import io.qzz.ifly.agychat.HostSwitchingException
import io.qzz.ifly.agychat.HostTag
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import java.util.concurrent.ConcurrentHashMap

/**
 * Tracks per-host desktop server versions, proactively asks outdated servers to
 * self-upgrade via POST /api/server/upgrade, and surfaces a subtle host-status
 * warning whenever an outdated server cannot be upgraded automatically.
 */
object ServerUpgradeManager {

    // Servers below this version lack core features (e.g. remote upgrade / drafts / slash catalog)
    // and always warrant a warning if they cannot upgrade.
    const val MIN_COMPATIBLE_SERVER_VERSION = "0.6.0"

    private const val MAX_AUTO_ATTEMPTS = 2
    private const val AUTO_RETRY_COOLDOWN_MS = 120_000L
    private const val CHANNEL_SYNC_COOLDOWN_MS = 60_000L
    private const val REQUESTING_TIMEOUT_MS = 45_000L
    // Must exceed server remoteUpgradeStaleTimeout (6m) so slow networks never oscillate
    // between client timeout and server "running".
    private const val UPGRADE_STUCK_TIMEOUT_MS = 420_000L
    private const val SUCCEEDED_RESTART_GRACE_MS = 35_000L
    private const val LEGACY_FROM_SENTINEL = "__legacy_missing__"

    enum class StatusKind {
        OK,
        UPGRADING,
        WARNING_OUTDATED
    }

    data class HostVersionStatus(
        val kind: StatusKind,
        val shortLabel: String = "",
        val detailMessage: String = "",
        val currentVersion: String = "",
        val expectedVersion: String = "",
        val canRemoteRetry: Boolean = false
    )

    private enum class TrackPhase {
        IDLE,
        REQUESTING,
        UPGRADING,
        UP_TO_DATE,
        UNSUPPORTED,
        FAILED
    }

    private data class HostTrack(
        val observedVersion: String = "",
        val observedChannel: String = "",
        val observedStagedVersion: String = "",
        val phase: TrackPhase = TrackPhase.IDLE,
        val attempts: Int = 0,
        val lastAttemptMs: Long = 0L,
        val upgradeStartedMs: Long = 0L,
        val succeededSeenMs: Long = 0L,
        val upgradedFromVersion: String = "",
        val lastError: String = ""
    )

    private val trackLock = Any()
    private val tracks = ConcurrentHashMap<String, HostTrack>()
    private val channelSyncLastMs = HashMap<String, Long>()
    private val channelSyncUnsupportedHosts = HashSet<String>()
    // Application-scoped coroutine so navigating away from a child Activity or rotating
    // never cancels an in-flight POST /api/server/upgrade or rolls back its track state.
    private val appUpgradeScope by lazy { CoroutineScope(SupervisorJob() + Dispatchers.IO) }
    private val mainHandler by lazy { Handler(Looper.getMainLooper()) }

    fun expectedServerVersion(): String {
        val appVer = BuildConfig.VERSION_NAME.trim()
        return if (parseSemver(appVer) != null && compareSemver(appVer, MIN_COMPATIBLE_SERVER_VERSION) >= 0) {
            normalizeDisplayVersion(appVer)
        } else {
            normalizeDisplayVersion(MIN_COMPATIBLE_SERVER_VERSION)
        }
    }

    fun isDevVersion(raw: String): Boolean = UpdateChannelLogic.isDevVersion(raw)

    fun normalizeDisplayVersion(raw: String): String {
        val s = raw.trim()
        if (s.isEmpty()) return ""
        if (s == LEGACY_FROM_SENTINEL) return "旧版"
        return if (s.startsWith("v", ignoreCase = true) || isDevVersion(s)) s else "v$s"
    }

    fun parseSemver(raw: String): IntArray? {
        val p = UpdateChannelLogic.parseSemverFull(raw) ?: return null
        return intArrayOf(p.major, p.minor, p.patch)
    }

    fun hasSemverPrerelease(raw: String): Boolean = UpdateChannelLogic.hasSemverPrerelease(raw)

    fun compareSemver(a: String, b: String): Int =
        UpdateChannelLogic.compareSemverFull(a, b) ?: 0

    fun isOutdated(health: ServerHealthInfo?): Boolean {
        if (health == null) return false
        if (health.versionMissing) return true
        val ver = health.serverVersion.trim()
        if (ver.isEmpty() || isDevVersion(ver)) return false
        if (parseSemver(ver) == null) return false
        return compareSemver(ver, expectedServerVersion()) < 0
    }

    fun hasNewerStagedOnBetaChannel(health: ServerHealthInfo?): Boolean =
        UpdateChannelLogic.hasNewerStagedOnBetaChannel(health)

    fun needsUpgrade(health: ServerHealthInfo?): Boolean =
        isOutdated(health) || hasNewerStagedOnBetaChannel(health)

    fun isBelowMinCompatible(health: ServerHealthInfo?): Boolean {
        if (health == null) return false
        if (health.versionMissing) return true
        val ver = health.serverVersion.trim()
        if (ver.isEmpty() || isDevVersion(ver)) return false
        if (parseSemver(ver) == null) return false
        return compareSemver(ver, MIN_COMPATIBLE_SERVER_VERSION) < 0
    }

    fun isChannelSyncUnsupported(hostId: String): Boolean {
        if (hostId.isBlank()) return false
        return synchronized(trackLock) { hostId in channelSyncUnsupportedHosts }
    }

    fun markChannelSyncUnsupported(hostId: String) {
        if (hostId.isBlank()) return
        synchronized(trackLock) { channelSyncUnsupportedHosts.add(hostId) }
    }

    fun clearChannelSyncUnsupported(hostId: String) {
        if (hostId.isBlank()) return
        synchronized(trackLock) { channelSyncUnsupportedHosts.remove(hostId) }
    }

    /**
     * Resets stale UP_TO_DATE / FAILED attempt state for [hostId] when the host's update
     * channel changes (e.g. stable -> beta), so Scene C auto-upgrade can fire immediately.
     */
    fun onHostChannelChanged(hostId: String, newChannel: String) {
        if (hostId.isBlank()) return
        val normChannel = UpdateChannelLogic.normalizeChannel(newChannel)
        synchronized(trackLock) {
            val prev = tracks[hostId] ?: return
            if (prev.phase != TrackPhase.REQUESTING && prev.phase != TrackPhase.UPGRADING) {
                tracks[hostId] = HostTrack(
                    observedVersion = prev.observedVersion,
                    observedChannel = normChannel,
                    observedStagedVersion = "",
                    phase = TrackPhase.IDLE
                )
            } else {
                tracks[hostId] = prev.copy(observedChannel = normChannel)
            }
        }
    }

    fun clearHost(hostId: String) {
        if (hostId.isBlank()) return
        synchronized(trackLock) {
            tracks.remove(hostId)
            channelSyncLastMs.remove(hostId)
            channelSyncUnsupportedHosts.remove(hostId)
        }
    }

    /**
     * Reconciles observed server health with local upgrade tracking and, if the
     * server is outdated or has a newer staged Beta update, proactively fires
     * POST /api/server/upgrade (throttled) and handles offline/first-connect
     * Beta channel sync safely.
     */
    fun onServerHealthObserved(
        app: AgyChatApp,
        scope: CoroutineScope,
        hostEpoch: Long,
        health: ServerHealthInfo,
        onStateChanged: () -> Unit,
        onUpgraded: (fromVersion: String, toVersion: String) -> Unit,
        onChannelSynced: ((hostName: String, channel: String) -> Unit)? = null
    ) {
        val hostId = health.hostId
        if (hostId.isBlank()) return

        val observedVer = if (health.versionMissing) "" else health.serverVersion.trim()
        val observedChannel = UpdateChannelLogic.normalizeChannel(health.updateChannel)
        val observedStaged = health.stagedUpdateVersion.trim()
        val now = System.currentTimeMillis()
        var upgradedNotice: Pair<String, String>? = null
        var shouldTriggerAuto = false
        var shouldAutoSyncBeta = false
        var rollbackSnapshot: HostTrack? = null

        val candidateForBetaSync = UpdateChannelLogic.shouldAutoSyncHostToBeta(
            betaChannelEnabled = AppUpdateManager.isBetaChannelEnabled(app),
            syncBetaToPcEnabled = AppUpdateManager.isSyncBetaToPcEnabled(app),
            hostId = hostId,
            health = health,
            pendingFollowBeta = AppUpdateManager.isPendingFollowBeta(app),
            syncedHosts = AppUpdateManager.getSyncedBetaHosts(app),
            optOutHosts = AppUpdateManager.getOptOutBetaHosts(app)
        )

        synchronized(trackLock) {
            var tr = tracks[hostId] ?: HostTrack()

            // Dev builds are never auto-upgraded or flagged as outdated.
            if (!health.versionMissing && isDevVersion(observedVer)) {
                tracks.remove(hostId)
                return
            }

            // Detect completed upgrade (either from legacy missing version or from a lower semver).
            val upgradedFromLegacy = tr.upgradedFromVersion == LEGACY_FROM_SENTINEL &&
                observedVer.isNotBlank() &&
                parseSemver(observedVer) != null
            val upgradedFromSemver = tr.upgradedFromVersion.isNotBlank() &&
                tr.upgradedFromVersion != LEGACY_FROM_SENTINEL &&
                observedVer.isNotBlank() &&
                compareSemver(observedVer, tr.upgradedFromVersion) > 0
            val channelSwitchedToBeta = tr.observedChannel.isNotBlank() &&
                tr.observedChannel != UpdateChannelLogic.CHANNEL_BETA &&
                observedChannel == UpdateChannelLogic.CHANNEL_BETA
            val newerStagedAppeared = observedStaged.isNotBlank() &&
                observedStaged != tr.observedStagedVersion &&
                hasNewerStagedOnBetaChannel(health)
            if (upgradedFromLegacy || upgradedFromSemver) {
                upgradedNotice = tr.upgradedFromVersion to observedVer
                tr = HostTrack(
                    observedVersion = observedVer,
                    observedChannel = observedChannel,
                    observedStagedVersion = observedStaged,
                    phase = TrackPhase.IDLE
                )
                channelSyncUnsupportedHosts.remove(hostId)
                channelSyncLastMs.remove(hostId)
            } else if (tr.observedVersion != observedVer && observedVer.isNotBlank() && tr.observedVersion.isNotBlank()) {
                // Server version changed externally; reset attempt counters for the new version.
                tr = HostTrack(
                    observedVersion = observedVer,
                    observedChannel = observedChannel,
                    observedStagedVersion = observedStaged,
                    phase = TrackPhase.IDLE
                )
                channelSyncUnsupportedHosts.remove(hostId)
                channelSyncLastMs.remove(hostId)
            } else if ((channelSwitchedToBeta || newerStagedAppeared) &&
                tr.phase != TrackPhase.REQUESTING &&
                tr.phase != TrackPhase.UPGRADING
            ) {
                // Host switched to Beta or staged a newer Beta package; clear stale UP_TO_DATE / FAILED.
                tr = HostTrack(
                    observedVersion = observedVer,
                    observedChannel = observedChannel,
                    observedStagedVersion = observedStaged,
                    phase = TrackPhase.IDLE
                )
            } else {
                tr = tr.copy(
                    observedVersion = observedVer,
                    observedChannel = observedChannel,
                    observedStagedVersion = observedStaged
                )
            }

            if (candidateForBetaSync && hostId !in channelSyncUnsupportedHosts) {
                val lastSync = channelSyncLastMs[hostId] ?: 0L
                if (lastSync == 0L || now - lastSync >= CHANNEL_SYNC_COOLDOWN_MS) {
                    shouldAutoSyncBeta = true
                    channelSyncLastMs[hostId] = now
                }
            }

            val requiresUpgrade = needsUpgrade(health)
            if (!requiresUpgrade) {
                tracks[hostId] = HostTrack(
                    observedVersion = observedVer,
                    observedChannel = observedChannel,
                    observedStagedVersion = observedStaged,
                    phase = TrackPhase.IDLE
                )
            } else {
                var suppressAutoThisTick = false
                // Guard against stuck REQUESTING (e.g. Activity destroyed before finally ran).
                val inFlightRequesting = tr.phase == TrackPhase.REQUESTING &&
                    tr.lastAttemptMs > 0L &&
                    now - tr.lastAttemptMs <= REQUESTING_TIMEOUT_MS
                if (tr.phase == TrackPhase.REQUESTING && !inFlightRequesting) {
                    tr = tr.copy(
                        phase = TrackPhase.FAILED,
                        lastError = "向服务端发送升级指令超时，请稍后重试"
                    )
                }

                // Sync server-reported remote upgrade state first.
                // While a trigger call is actively in flight (REQUESTING), only accept server "running"
                // confirmation; ignore stale pre-request "failed"/"up_to_date"/"succeeded" poll snapshots.
                val srvState = health.remoteUpgradeState.trim().lowercase()
                when {
                    srvState == "running" -> {
                        val startedAt = if (tr.upgradeStartedMs > 0L) tr.upgradeStartedMs else now
                        if (now - startedAt > UPGRADE_STUCK_TIMEOUT_MS) {
                            suppressAutoThisTick = true
                            tr = tr.copy(
                                phase = TrackPhase.FAILED,
                                attempts = maxOf(tr.attempts, MAX_AUTO_ATTEMPTS),
                                lastError = "服务端升级耗时过长，请在电脑端手动执行 iflyterm upgrade"
                            )
                        } else {
                            tr = tr.copy(
                                phase = TrackPhase.UPGRADING,
                                upgradeStartedMs = startedAt,
                                succeededSeenMs = 0L,
                                upgradedFromVersion = tr.upgradedFromVersion.ifBlank {
                                    observedVer.ifBlank { LEGACY_FROM_SENTINEL }
                                },
                                lastError = ""
                            )
                        }
                    }
                    inFlightRequesting -> {
                        // Keep REQUESTING intact until the in-flight HTTP call settles.
                    }
                    srvState == "succeeded" -> {
                        val seenAt = if (tr.succeededSeenMs > 0L) tr.succeededSeenMs else now
                        if (now - seenAt > SUCCEEDED_RESTART_GRACE_MS) {
                            suppressAutoThisTick = true
                            tr = tr.copy(
                                phase = TrackPhase.FAILED,
                                attempts = maxOf(tr.attempts, MAX_AUTO_ATTEMPTS),
                                succeededSeenMs = seenAt,
                                lastError = "新版本已安装，但旧服务未能自动重启，请在电脑端手动重启 web 服务"
                            )
                        } else {
                            tr = tr.copy(
                                phase = TrackPhase.UPGRADING,
                                upgradeStartedMs = if (tr.upgradeStartedMs > 0L) tr.upgradeStartedMs else now,
                                succeededSeenMs = seenAt,
                                upgradedFromVersion = tr.upgradedFromVersion.ifBlank {
                                    observedVer.ifBlank { LEGACY_FROM_SENTINEL }
                                },
                                lastError = ""
                            )
                        }
                    }
                    srvState == "failed" -> {
                        tr = tr.copy(
                            phase = TrackPhase.FAILED,
                            succeededSeenMs = 0L,
                            lastError = health.remoteUpgradeError.ifBlank { "服务端自动升级失败，请手动执行 iflyterm upgrade" }
                        )
                    }
                    srvState == "up_to_date" -> {
                        tr = if (isBelowMinCompatible(health)) {
                            suppressAutoThisTick = true
                            tr.copy(
                                phase = TrackPhase.FAILED,
                                attempts = maxOf(tr.attempts, MAX_AUTO_ATTEMPTS),
                                succeededSeenMs = 0L,
                                lastError = "服务端未获取到更高版本，请前往 Releases 手动更新"
                            )
                        } else {
                            tr.copy(phase = TrackPhase.UP_TO_DATE, succeededSeenMs = 0L, lastError = "")
                        }
                    }
                    else -> {
                        // If we previously thought it was upgrading, enforce a client-side timeout.
                        if (tr.phase == TrackPhase.UPGRADING &&
                            tr.upgradeStartedMs > 0L &&
                            now - tr.upgradeStartedMs > UPGRADE_STUCK_TIMEOUT_MS
                        ) {
                            suppressAutoThisTick = true
                            tr = tr.copy(
                                phase = TrackPhase.FAILED,
                                attempts = maxOf(tr.attempts, MAX_AUTO_ATTEMPTS),
                                lastError = "服务端未能在预期时间内完成升级，请手动执行 iflyterm upgrade"
                            )
                        }
                    }
                }

                // Decide whether to automatically request a remote upgrade.
                val canAutoTrigger = !suppressAutoThisTick &&
                    tr.phase != TrackPhase.REQUESTING &&
                    tr.phase != TrackPhase.UPGRADING &&
                    tr.phase != TrackPhase.UP_TO_DATE &&
                    tr.phase != TrackPhase.UNSUPPORTED &&
                    health.frozenVersions.isEmpty() &&
                    tr.attempts < MAX_AUTO_ATTEMPTS &&
                    (tr.lastAttemptMs == 0L || now - tr.lastAttemptMs >= AUTO_RETRY_COOLDOWN_MS)

                if (canAutoTrigger) {
                    shouldTriggerAuto = true
                    rollbackSnapshot = tr
                    tr = tr.copy(
                        phase = TrackPhase.REQUESTING,
                        attempts = tr.attempts + 1,
                        lastAttemptMs = now,
                        succeededSeenMs = 0L,
                        upgradedFromVersion = tr.upgradedFromVersion.ifBlank {
                            observedVer.ifBlank { LEGACY_FROM_SENTINEL }
                        }
                    )
                }
                tracks[hostId] = tr
            }
        }

        upgradedNotice?.let { (fromV, toV) ->
            DiagLogStore.log("Upgrade", "host=$hostId server upgraded $fromV -> $toV")
            onUpgraded(normalizeDisplayVersion(fromV), normalizeDisplayVersion(toV))
        }

        if (shouldTriggerAuto) {
            launchUpgradeCall(
                app = app,
                scope = scope,
                hostId = hostId,
                hostEpoch = hostEpoch,
                observedVer = observedVer,
                manual = false,
                requestStartedMs = now,
                rollbackTrack = rollbackSnapshot,
                syncBetaChannelFirst = shouldAutoSyncBeta,
                onStateChanged = onStateChanged,
                onFeedback = null,
                onChannelSynced = onChannelSynced
            )
        } else if (shouldAutoSyncBeta) {
            launchAutoChannelSyncToBeta(
                app = app,
                hostId = hostId,
                hostEpoch = hostEpoch,
                syncStartedMs = now,
                onStateChanged = onStateChanged,
                onChannelSynced = onChannelSynced
            )
        }
    }

    private fun performBetaChannelSyncBlocking(
        app: AgyChatApp,
        hostId: String,
        hostEpoch: Long,
        triggerCheck: Boolean
    ): Pair<Boolean, String?> {
        val tag = HostTag(hostId, hostEpoch)
        val res = app.api.setServerUpdateChannel(
            channel = UpdateChannelLogic.CHANNEL_BETA,
            triggerCheck = triggerCheck,
            source = "mobile_sync",
            deviceLabel = android.os.Build.MODEL?.take(32)?.ifBlank { "Android" } ?: "Android",
            hostTag = tag
        )
        if (app.currentHostEpoch() != hostEpoch || app.getActiveHostId() != hostId) {
            return false to null
        }
        when {
            res.ok -> {
                AppUpdateManager.markHostBetaSynced(app, hostId)
                app.updateServerHealthChannel(
                    hostId = hostId,
                    channel = res.channel,
                    locked = res.lockedByEnv,
                    updatedBy = res.updatedBy.ifBlank { "mobile_sync" }
                )
                onHostChannelChanged(hostId, res.channel)
                DiagLogStore.log("Upgrade", "Auto-synced host=$hostId channel=${res.channel} triggerCheck=$triggerCheck")
                return true to app.getActiveHostName()
            }
            res.unsupported -> {
                markChannelSyncUnsupported(hostId)
                DiagLogStore.log("Upgrade", "Host=$hostId does not support update-channel sync (${res.httpCode})")
                return false to null
            }
            res.lockedByEnv -> {
                app.updateServerHealthChannel(
                    hostId = hostId,
                    channel = res.channel,
                    locked = true,
                    updatedBy = res.updatedBy
                )
                DiagLogStore.log("Upgrade", "Host=$hostId update channel locked by env (channel=${res.channel})")
                return false to null
            }
            else -> {
                DiagLogStore.log("Upgrade", "Auto-sync channel failed host=$hostId: ${res.error}")
                return false to null
            }
        }
    }

    private fun launchAutoChannelSyncToBeta(
        app: AgyChatApp,
        hostId: String,
        hostEpoch: Long,
        syncStartedMs: Long,
        onStateChanged: () -> Unit,
        onChannelSynced: ((hostName: String, channel: String) -> Unit)?
    ) {
        appUpgradeScope.launch {
            var completed = false
            try {
                val (synced, hostName) = performBetaChannelSyncBlocking(
                    app = app,
                    hostId = hostId,
                    hostEpoch = hostEpoch,
                    triggerCheck = true
                )
                completed = true
                if (synced && hostName != null) {
                    mainHandler.post {
                        if (app.currentHostEpoch() == hostEpoch && app.getActiveHostId() == hostId) {
                            onStateChanged()
                            onChannelSynced?.invoke(hostName, UpdateChannelLogic.CHANNEL_BETA)
                        }
                    }
                } else {
                    mainHandler.post {
                        if (app.currentHostEpoch() == hostEpoch && app.getActiveHostId() == hostId) {
                            onStateChanged()
                        }
                    }
                }
            } catch (t: Throwable) {
                if (t is CancellationException || t is HostSwitchingException) {
                    // Aborted by host switch: roll back throttle timestamp so re-entering retries promptly.
                    synchronized(trackLock) {
                        if (channelSyncLastMs[hostId] == syncStartedMs) {
                            channelSyncLastMs.remove(hostId)
                        }
                    }
                    return@launch
                }
                completed = true
                DiagLogStore.log("Upgrade", "Auto-sync channel exception host=$hostId: ${t.message}")
            } finally {
                if (!completed) {
                    synchronized(trackLock) {
                        if (channelSyncLastMs[hostId] == syncStartedMs) {
                            channelSyncLastMs.remove(hostId)
                        }
                    }
                }
            }
        }
    }

    fun triggerManualUpgrade(
        app: AgyChatApp,
        scope: CoroutineScope,
        hostId: String,
        onStateChanged: () -> Unit,
        onFeedback: (String) -> Unit
    ) {
        if (hostId.isBlank()) return
        val hostEpoch = app.currentHostEpoch()
        if (app.getActiveHostId() != hostId) {
            onFeedback("请先切换到该主机后再触发远程升级")
            return
        }
        val health = app.getServerHealth(hostId)
        val observedVer = if (health == null || health.versionMissing) "" else health.serverVersion.trim()
        val now = System.currentTimeMillis()
        var alreadyRequesting = false
        var rollbackSnapshot: HostTrack? = null
        synchronized(trackLock) {
            val prev = tracks[hostId] ?: HostTrack(observedVersion = observedVer)
            if (prev.phase == TrackPhase.REQUESTING && now - prev.lastAttemptMs <= REQUESTING_TIMEOUT_MS) {
                alreadyRequesting = true
            } else {
                rollbackSnapshot = prev
                tracks[hostId] = prev.copy(
                    observedVersion = observedVer,
                    phase = TrackPhase.REQUESTING,
                    lastAttemptMs = now,
                    upgradeStartedMs = 0L,
                    succeededSeenMs = 0L,
                    upgradedFromVersion = observedVer.ifBlank {
                        prev.upgradedFromVersion.ifBlank { LEGACY_FROM_SENTINEL }
                    },
                    lastError = ""
                )
            }
        }
        if (alreadyRequesting) {
            onFeedback("正在向电脑端发送升级指令，请稍候…")
            return
        }
        onStateChanged()
        launchUpgradeCall(
            app = app,
            scope = scope,
            hostId = hostId,
            hostEpoch = hostEpoch,
            observedVer = observedVer,
            manual = true,
            requestStartedMs = now,
            rollbackTrack = rollbackSnapshot,
            syncBetaChannelFirst = false,
            onStateChanged = onStateChanged,
            onFeedback = onFeedback,
            onChannelSynced = null
        )
    }

    private fun launchUpgradeCall(
        app: AgyChatApp,
        @Suppress("UNUSED_PARAMETER") scope: CoroutineScope,
        hostId: String,
        hostEpoch: Long,
        observedVer: String,
        manual: Boolean,
        requestStartedMs: Long,
        rollbackTrack: HostTrack?,
        syncBetaChannelFirst: Boolean = false,
        onStateChanged: () -> Unit,
        onFeedback: ((String) -> Unit)?,
        onChannelSynced: ((hostName: String, channel: String) -> Unit)? = null
    ) {
        appUpgradeScope.launch {
            var stateUpdated = false
            var channelSyncCompleted = !syncBetaChannelFirst
            try {
                if (syncBetaChannelFirst) {
                    val syncedPair = runCatching {
                        performBetaChannelSyncBlocking(
                            app = app,
                            hostId = hostId,
                            hostEpoch = hostEpoch,
                            triggerCheck = false
                        )
                    }.getOrElse { t ->
                        if (t is CancellationException || t is HostSwitchingException) return@launch
                        false to null
                    }
                    channelSyncCompleted = true
                    if (syncedPair.first && syncedPair.second != null) {
                        val syncedHostName = syncedPair.second!!
                        mainHandler.post {
                            if (app.currentHostEpoch() == hostEpoch && app.getActiveHostId() == hostId) {
                                onChannelSynced?.invoke(syncedHostName, UpdateChannelLogic.CHANNEL_BETA)
                            }
                        }
                    }
                }
                val tag = HostTag(hostId, hostEpoch)
                val result = try {
                    app.api.triggerServerUpgrade(manual = manual, hostTag = tag)
                } catch (t: Throwable) {
                    if (t is CancellationException ||
                        t is HostSwitchingException ||
                        app.currentHostEpoch() != hostEpoch ||
                        app.getActiveHostId() != hostId
                    ) {
                        return@launch
                    }
                    ServerUpgradeTriggerResult(
                        ok = false,
                        status = "network_error",
                        error = t.message?.take(120) ?: "连接服务端失败",
                        httpCode = 0
                    )
                }

                val now = System.currentTimeMillis()
                val health = app.getServerHealth(hostId)
                // Always apply the server response if this track still belongs to this exact request
                // (prevents resurrecting cleared hosts or overwriting newer retries/completed upgrades).
                val feedbackMsg: String? = synchronized(trackLock) {
                    val cur = tracks[hostId]
                    stateUpdated = true
                    if (cur == null || cur.lastAttemptMs != requestStartedMs) {
                        return@synchronized null
                    }
                    when (result.status.lowercase()) {
                        "started", "in_progress" -> {
                            tracks[hostId] = cur.copy(
                                phase = TrackPhase.UPGRADING,
                                upgradeStartedMs = if (cur.upgradeStartedMs > 0L) cur.upgradeStartedMs else now,
                                lastError = ""
                            )
                            if (manual) "已通知电脑端开始升级，完成后将自动重连" else null
                        }
                        "up_to_date" -> {
                            if (isBelowMinCompatible(health)) {
                                val err = "服务端检查已是已发布最新版，仍低于最低兼容版本，请手动更新"
                                tracks[hostId] = cur.copy(
                                    phase = TrackPhase.FAILED,
                                    attempts = maxOf(cur.attempts, MAX_AUTO_ATTEMPTS),
                                    lastError = err
                                )
                                if (manual) err else null
                            } else {
                                tracks[hostId] = cur.copy(phase = TrackPhase.UP_TO_DATE, lastError = "")
                                if (manual) {
                                    if (UpdateChannelLogic.normalizeChannel(health?.updateChannel) == UpdateChannelLogic.CHANNEL_BETA) {
                                        "电脑端当前已是最新体验版本"
                                    } else {
                                        "电脑端当前已是最新正式版本"
                                    }
                                } else {
                                    null
                                }
                            }
                        }
                        "dev_skipped" -> {
                            tracks.remove(hostId)
                            if (manual) "电脑端运行开发版本，已跳过自动升级" else null
                        }
                        "unsupported" -> {
                            val err = "旧版服务端不支持远程自动升级，请在电脑运行 iflyterm upgrade 或重新安装"
                            tracks[hostId] = cur.copy(phase = TrackPhase.UNSUPPORTED, lastError = err)
                            if (manual) err else null
                        }
                        "disabled" -> {
                            val err = result.error.ifBlank { "电脑端已禁用自动升级，请手动执行 iflyterm upgrade" }
                            tracks[hostId] = cur.copy(
                                phase = TrackPhase.FAILED,
                                attempts = maxOf(cur.attempts, MAX_AUTO_ATTEMPTS),
                                lastError = err
                            )
                            if (manual) err else null
                        }
                        "cooldown" -> {
                            val err = result.error.ifBlank { "服务端刚尝试过升级且未成功，请稍后重试或手动升级" }
                            tracks[hostId] = cur.copy(phase = TrackPhase.FAILED, lastError = err)
                            if (manual) err else null
                        }
                        else -> {
                            val err = result.error.ifBlank { "远程触发服务端升级失败，请在电脑端手动升级" }
                            tracks[hostId] = cur.copy(phase = TrackPhase.FAILED, lastError = err)
                            if (manual) err else null
                        }
                    }
                }

                DiagLogStore.log(
                    "Upgrade",
                    "triggerServerUpgrade host=$hostId manual=$manual status=${result.status} ok=${result.ok} err=${result.error}"
                )
                mainHandler.post {
                    if (app.currentHostEpoch() == hostEpoch && app.getActiveHostId() == hostId) {
                        onStateChanged()
                        if (feedbackMsg != null) {
                            onFeedback?.invoke(feedbackMsg)
                        }
                    }
                }
            } finally {
                if (!stateUpdated || (syncBetaChannelFirst && !channelSyncCompleted)) {
                    // Roll back attempts/lastAttemptMs/phase and channel sync throttle on host switch or cancel
                    // so aborted calls never consume auto-retry quota or stall offline compensation.
                    synchronized(trackLock) {
                        if (!stateUpdated) {
                            val cur = tracks[hostId]
                            if (cur != null && cur.phase == TrackPhase.REQUESTING && cur.lastAttemptMs == requestStartedMs) {
                                tracks[hostId] = rollbackTrack ?: cur.copy(phase = TrackPhase.IDLE)
                            }
                        }
                        if (syncBetaChannelFirst && !channelSyncCompleted && channelSyncLastMs[hostId] == requestStartedMs) {
                            channelSyncLastMs.remove(hostId)
                        }
                    }
                }
            }
        }
    }

    fun isUnsupported(hostId: String): Boolean {
        if (hostId.isBlank()) return false
        return synchronized(trackLock) { tracks[hostId]?.phase == TrackPhase.UNSUPPORTED }
    }

    fun getHostStatus(hostId: String, health: ServerHealthInfo?): HostVersionStatus {
        val expected = expectedServerVersion()
        if (hostId.isBlank() || health == null) {
            return HostVersionStatus(StatusKind.OK, expectedVersion = expected)
        }
        if (!health.versionMissing && isDevVersion(health.serverVersion)) {
            return HostVersionStatus(
                kind = StatusKind.OK,
                currentVersion = health.serverVersion.trim(),
                expectedVersion = expected
            )
        }
        val curVer = if (health.versionMissing) "旧版本" else normalizeDisplayVersion(health.serverVersion)
        val outdated = isOutdated(health)
        val betaStaged = hasNewerStagedOnBetaChannel(health)
        if (!outdated && !betaStaged) {
            return HostVersionStatus(
                kind = StatusKind.OK,
                currentVersion = curVer,
                expectedVersion = expected
            )
        }

        val track = synchronized(trackLock) { tracks[hostId] }
        if (!outdated && betaStaged) {
            if (track?.phase == TrackPhase.REQUESTING || track?.phase == TrackPhase.UPGRADING) {
                return HostVersionStatus(
                    kind = StatusKind.UPGRADING,
                    shortLabel = "正在升级服务端…",
                    detailMessage = "已通知电脑端从 $curVer 升级至最新体验版，期间不影响已打开的终端。",
                    currentVersion = curVer,
                    expectedVersion = health.stagedUpdateVersion.ifBlank { expected },
                    canRemoteRetry = false
                )
            }
            return HostVersionStatus(
                kind = StatusKind.OK,
                currentVersion = curVer,
                expectedVersion = health.stagedUpdateVersion.ifBlank { expected },
                canRemoteRetry = health.frozenVersions.isEmpty()
            )
        }
        if (health.frozenVersions.isNotEmpty()) {
            return HostVersionStatus(
                kind = StatusKind.WARNING_OUTDATED,
                shortLabel = "版本过低 · 已冻结更新",
                detailMessage = "服务端当前 $curVer（建议 $expected），新版本因异常已被冻结，请在电脑运行 iflyterm upgrade --unfreeze all 后重试。",
                currentVersion = curVer,
                expectedVersion = expected,
                canRemoteRetry = false
            )
        }
        if (track?.phase == TrackPhase.REQUESTING || track?.phase == TrackPhase.UPGRADING) {
            return HostVersionStatus(
                kind = StatusKind.UPGRADING,
                shortLabel = "正在升级服务端…",
                detailMessage = "已通知电脑端从 $curVer 升级至最新版本，期间不影响已打开的终端。",
                currentVersion = curVer,
                expectedVersion = expected,
                canRemoteRetry = false
            )
        }
        if (track?.phase == TrackPhase.UP_TO_DATE && !isBelowMinCompatible(health)) {
            return HostVersionStatus(
                kind = StatusKind.OK,
                currentVersion = curVer,
                expectedVersion = expected
            )
        }
        if (track?.phase == TrackPhase.UNSUPPORTED) {
            return HostVersionStatus(
                kind = StatusKind.WARNING_OUTDATED,
                shortLabel = "版本过低，需手动升级",
                detailMessage = "服务端当前 $curVer（建议 $expected）。该旧版本不支持远程自动升级，请在电脑运行 iflyterm upgrade 或下载新版安装包更新。",
                currentVersion = curVer,
                expectedVersion = expected,
                canRemoteRetry = false
            )
        }
        if (track?.phase == TrackPhase.FAILED) {
            val reason = track.lastError.ifBlank { "自动升级未能完成" }
            return HostVersionStatus(
                kind = StatusKind.WARNING_OUTDATED,
                shortLabel = "版本过低，升级失败",
                detailMessage = "服务端当前 $curVer（建议 $expected）。$reason",
                currentVersion = curVer,
                expectedVersion = expected,
                canRemoteRetry = true
            )
        }

        // Fallback when outdated and no upgrade is running (e.g. cached older host before switch).
        if (isBelowMinCompatible(health)) {
            return HostVersionStatus(
                kind = StatusKind.WARNING_OUTDATED,
                shortLabel = "版本过低，需升级",
                detailMessage = "服务端当前 $curVer（建议 $expected），部分新特性需要升级电脑端后生效。",
                currentVersion = curVer,
                expectedVersion = expected,
                canRemoteRetry = true
            )
        }
        return HostVersionStatus(
            kind = StatusKind.OK,
            currentVersion = curVer,
            expectedVersion = expected
        )
    }
}
