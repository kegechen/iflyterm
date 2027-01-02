package io.qzz.ifly.agychat

import android.app.Activity
import android.app.Application
import android.content.SharedPreferences
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.system.Os
import android.webkit.CookieManager
import android.webkit.WebStorage
import io.qzz.ifly.agychat.cache.AndroidKeystoreCacheKeyProvider
import io.qzz.ifly.agychat.cache.CachePrivacyConfig
import io.qzz.ifly.agychat.cache.CachePrivacyMode
import io.qzz.ifly.agychat.cache.CacheStorageStats
import io.qzz.ifly.agychat.cache.CacheWipeReport
import io.qzz.ifly.agychat.cache.ChunkedCacheCrypto
import io.qzz.ifly.agychat.cache.EncryptedSnapshotCache
import io.qzz.ifly.agychat.cache.HostMetadataRamCache
import io.qzz.ifly.agychat.cache.LocalContentCache
import io.qzz.ifly.agychat.cache.SharedPreferencesCachePrefsStore
import io.qzz.ifly.agychat.data.AgyApiClient
import io.qzz.ifly.agychat.data.AppUpdateManager
import io.qzz.ifly.agychat.data.ChatSessionStore
import io.qzz.ifly.agychat.data.DiagLogStore
import io.qzz.ifly.agychat.data.DiagSyncAgent
import io.qzz.ifly.agychat.data.DownloadTaskStore
import io.qzz.ifly.agychat.data.DuplicateHostMatch
import io.qzz.ifly.agychat.data.HostProfile
import io.qzz.ifly.agychat.data.HostStore
import io.qzz.ifly.agychat.data.RelayAccountEntry
import io.qzz.ifly.agychat.data.RelayAccountStore
import io.qzz.ifly.agychat.data.ServerHealthInfo
import io.qzz.ifly.agychat.data.ServerUpgradeManager
import io.qzz.ifly.agychat.data.SessionNotifier
import io.qzz.ifly.agychat.data.SoundEffectManager
import io.qzz.ifly.agychat.voice.VoiceModelPluginStore
import io.qzz.ifly.agychat.voice.VoicePersonalRulesCache
import org.json.JSONArray
import org.json.JSONObject
import java.util.concurrent.ConcurrentHashMap
import io.qzz.ifly.agychat.tsnet.RelayPairResult
import io.qzz.ifly.agychat.tsnet.TsnetBridge
import io.qzz.ifly.agychat.tsnet.TsnetStatus
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import okhttp3.Interceptor
import java.io.File
import java.io.IOException
import java.lang.ref.WeakReference
import java.util.Locale
import java.util.concurrent.CopyOnWriteArraySet
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

enum class ConnectionMode(val prefValue: String, val displayName: String) {
    RELAY("relay", "公网加密中转 (E2EE)"),
    TSNET("tsnet", "内置 Tailscale SDK"),
    DIRECT("direct", "直连模式");

    companion object {
        fun fromPref(v: String?): ConnectionMode = when (v?.lowercase(Locale.US)) {
            "relay" -> RELAY
            "direct" -> DIRECT
            else -> TSNET
        }
    }
}

data class HostTag(val hostId: String, val epoch: Long)

class HostSwitchingException(message: String) : IOException(message)

interface HostSwitchListener {
    fun onHostSwitched(newHostId: String, newEpoch: Long)
}

class AgyChatApp : Application() {
    lateinit var prefs: SharedPreferences
        private set

    lateinit var api: AgyApiClient
        private set

    lateinit var cacheCrypto: ChunkedCacheCrypto
        private set

    lateinit var cachePrivacyConfig: CachePrivacyConfig
        private set

    lateinit var localContentCache: LocalContentCache
        private set

    lateinit var encryptedSnapshotCache: EncryptedSnapshotCache
        private set

    lateinit var hostMetadataRamCache: HostMetadataRamCache
        private set

    private val inlineAudioStopHooks = CopyOnWriteArraySet<(hostId: String?) -> Unit>()

    /**
     * Reserved cleanup hook for `VoicePersonalRules` per-host offline cache (coordinated with REQ-3e11-609).
     */
    @Volatile
    var onDeleteHostVoicePersonalRulesHook: ((context: android.content.Context, hostId: String) -> Unit)? = null

    fun registerInlineAudioStopHook(hook: (hostId: String?) -> Unit) {
        inlineAudioStopHooks.add(hook)
    }

    fun unregisterInlineAudioStopHook(hook: (hostId: String?) -> Unit) {
        inlineAudioStopHooks.remove(hook)
    }

    private fun notifyStopInlineAudio(hostId: String?) {
        val task = Runnable {
            for (hook in inlineAudioStopHooks) {
                runCatching { hook(hostId) }
            }
        }
        if (Looper.myLooper() == Looper.getMainLooper()) {
            task.run()
        } else {
            appHandler.post(task)
        }
    }

    // Serialized background worker for engine start/stop/hot-swap so JNI never blocks Android UI thread.
    private val tunnelExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "tunnel-lifecycle").apply { isDaemon = true }
    }

    // Dedicated non-blocking worker for network-change pokes so they never queue behind slow teardown.
    private val pokeExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "tunnel-net-poke").apply { isDaemon = true }
    }

    private val pokeInFlight = java.util.concurrent.atomic.AtomicBoolean(false)

    // Separate worker for one-time pairing so pairing I/O never blocks host switching or tunnel stop.
    private val pairExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "relay-pair-worker").apply { isDaemon = true }
    }

    // Dedicated worker for cloud unbind-before-delete so it never blocks or contends with pairing.
    private val unbindExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "relay-unbind-worker").apply { isDaemon = true }
    }

    data class ProxyAuth(
        val hostId: String = "",
        val epoch: Long = 0L,
        val port: Int = 0,
        val token: String = ""
    )

    val activeHostEpoch = AtomicLong(1L)

    @Volatile
    private var proxyAuth: ProxyAuth = ProxyAuth()

    @Volatile
    private var lastHostSwitchAtMs: Long = 0L

    @Volatile
    private var missingPassportEpoch: Long = 0L

    @Volatile
    private var lastDirectorySyncAtMs: Long = 0L

    private val directorySyncExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "relay-dir-sync").apply { isDaemon = true }
    }

    private val appIoScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

    private val pairSeq = AtomicLong(0L)
    private val hostSwitchListeners = CopyOnWriteArraySet<HostSwitchListener>()

    @Volatile
    var isPairingInProgress: Boolean = false
        private set

    @Volatile
    var lastPairError: String = ""
        private set

    private val startedActivities = AtomicInteger(0)
    @Volatile
    private var lastReportedForeground: Boolean? = null
    @Volatile
    private var currentResumedActivityRef: WeakReference<Activity>? = null
    private val appHandler = Handler(Looper.getMainLooper())

    fun getCurrentResumedActivity(): Activity? {
        val act = currentResumedActivityRef?.get() ?: return null
        return if (!act.isFinishing && !act.isDestroyed) act else null
    }
    private val bgPauseRunnable = Runnable {
        if (startedActivities.get() <= 0) {
            DiagSyncAgent.setBackgroundPaused(true)
            io.qzz.ifly.agychat.voice.ComposerDictationEngine.releaseCachedEngine()
        }
    }

    override fun onTrimMemory(level: Int) {
        super.onTrimMemory(level)
        if (level >= TRIM_MEMORY_RUNNING_LOW || level >= TRIM_MEMORY_UI_HIDDEN) {
            io.qzz.ifly.agychat.voice.ComposerDictationEngine.releaseCachedEngine()
        }
    }

    override fun onLowMemory() {
        super.onLowMemory()
        io.qzz.ifly.agychat.voice.ComposerDictationEngine.releaseCachedEngine()
    }

    fun currentHostEpoch(): Long = activeHostEpoch.get()

    fun currentHostTag(): HostTag = HostTag(getActiveHostId(), activeHostEpoch.get())

    fun addHostSwitchListener(l: HostSwitchListener) {
        hostSwitchListeners.add(l)
    }

    fun removeHostSwitchListener(l: HostSwitchListener) {
        hostSwitchListeners.remove(l)
    }

    /**
     * Shared OkHttp interceptor mounted on AgyApiClient (API + WS + download) AND DownloadTaskStore (HTTP 206).
     * 1. Enforces cleartext HTTP is ONLY allowed for loopback / RFC1918 LAN / Tailscale CGNAT (100.64.0.0/10).
     * 2. Enforces HostTag(hostId, epoch) across ALL modes (RELAY, TSNET, DIRECT) to eliminate cross-host leaks.
     * 3. Strictly validates atomic proxyAuth (NO fallback to native bridge) when usesLocalTunnel() is true.
     */
    val localProxyAuthInterceptor = Interceptor { chain ->
        val req = chain.request()
        val url = req.url
        if (url.scheme.equals("http", ignoreCase = true) && !isPrivateCleartextHost(url.host)) {
            throw IOException("安全策略禁止通过明文 HTTP 连接公网地址（${url.host}），请改用 HTTPS 或公网加密中转")
        }

        val curEpoch = activeHostEpoch.get()
        val curHostId = getActiveHostId()
        val tag = req.tag(HostTag::class.java)
        if (tag != null && (tag.epoch != curEpoch || tag.hostId != curHostId)) {
            throw HostSwitchingException("主机已切换，已拦截旧主机请求")
        }

        if (usesLocalTunnel()) {
            val snap = proxyAuth
            if (snap.port <= 0 ||
                snap.token.isEmpty() ||
                snap.epoch != curEpoch ||
                snap.hostId != curHostId ||
                url.host != "127.0.0.1" ||
                url.port != snap.port
            ) {
                throw HostSwitchingException("加密隧道正在切换中，请稍候重试")
            }
            val authed = req.newBuilder()
                .header(LOCAL_TOKEN_HEADER, snap.token)
                .build()
            return@Interceptor chain.proceed(authed)
        }
        chain.proceed(req)
    }

    override fun onCreate() {
        super.onCreate()
        instance = this
        prefs = getSharedPreferences("agy_chat_prefs", MODE_PRIVATE)
        ThemeHelper.applySavedTheme(prefs)
        migrateLegacyDefaults()
        DiagLogStore.init(this)
        RelayAccountStore.init(this)
        HostStore.initAndMigrate(this, prefs)
        initLocalCacheSubsystem()
        DownloadTaskStore.init(this)
        SoundEffectManager.init(this)
        TsnetBridge.registerNetworkWatcher(this)
        TsnetBridge.setP2PMode(getP2PMode())
        registerForegroundWatcher()
        if (BuildConfig.IS_VOICE_BETA) {
            io.qzz.ifly.agychat.voice.GlobalVoiceCallBanner.install(this)
        }

        api = AgyApiClient(
            baseUrlProvider = { resolveBaseUrl() },
            hostTagProvider = { currentHostTag() },
            localAuthInterceptor = localProxyAuthInterceptor
        )

        val active = HostStore.getActiveHost()
        val epoch = activeHostEpoch.get()
        SessionNotifier.onHostSwitched(active?.id.orEmpty(), epoch)
        DiagLogStore.log(
            "Config",
            "hosts=${HostStore.listHosts().size} active=${active?.name ?: "(none)"} mode=${getConnectionMode().prefValue}"
        )

        if (active != null && active.hasServerConfigured()) {
            startTunnelForHost(active, epoch, authKey = "")
        }
        syncRelayDirectoryAsync(force = true)
        triggerRelayAutoRenew()
        cleanupTransientCachesAsync()
        appIoScope.launch {
            localContentCache.sweepLegacyAndEphemeral(cacheDir, includeSharedExports = false)
        }
    }

    private fun initLocalCacheSubsystem() {
        val cachePrefs = SharedPreferencesCachePrefsStore(
            getSharedPreferences(CACHE_PREFS_NAME, MODE_PRIVATE)
        )
        val previewCacheRoot = File(noBackupFilesDir, DIR_PREVIEW_CACHE)
        val structCacheRoot = File(noBackupFilesDir, DIR_STRUCT_CACHE)
        cachePrivacyConfig = CachePrivacyConfig(
            prefs = cachePrefs,
            freeBytesProvider = { noBackupFilesDir.usableSpace },
            hostNoLocalCacheProvider = { hostId -> HostStore.isHostNoLocalCache(hostId) }
        )
        val keyProvider = AndroidKeystoreCacheKeyProvider(epochStore = cachePrefs)
        cacheCrypto = ChunkedCacheCrypto(
            keyProvider = keyProvider,
            recoveryListener = cachePrivacyConfig
        )
        localContentCache = LocalContentCache(
            rootDir = previewCacheRoot,
            crypto = cacheCrypto,
            privacyConfig = cachePrivacyConfig,
            currentHostEpochProvider = { currentHostEpoch() }
        )
        encryptedSnapshotCache = EncryptedSnapshotCache(
            rootDir = structCacheRoot,
            crypto = cacheCrypto,
            privacyConfig = cachePrivacyConfig,
            currentHostEpochProvider = { currentHostEpoch() }
        )
        hostMetadataRamCache = HostMetadataRamCache(
            privacyConfig = cachePrivacyConfig,
            currentHostEpochProvider = { currentHostEpoch() }
        )
        cachePrivacyConfig.onDiskShredRequested = { _, _ ->
            localContentCache.wipeDiskOnly()
            encryptedSnapshotCache.wipeDiskOnly()
        }
    }

    private fun auxiliaryCacheDirs(): List<File> = listOf(
        File(cacheDir, LocalContentCache.DIR_PREVIEW_EPHEMERAL),
        File(cacheDir, LocalContentCache.DIR_PREVIEW_TMP),
        File(cacheDir, LocalContentCache.DIR_LEGACY_INLINE_AUDIO),
        File(cacheDir, LocalContentCache.DIR_SHARED_TMP),
        File(cacheDir, DIR_SHARED_EXPORTS),
        File(cacheDir, DIR_INLINE_IMAGES),
        File(cacheDir, DIR_SOUND_PACKS)
    )

    private fun clearAllChatImageThumbnails() {
        val ids = HashSet<String>()
        HostStore.listHosts().forEach { if (it.id.isNotBlank()) ids.add(it.id) }
        getActiveHostId().takeIf { it.isNotBlank() }?.let { ids.add(it) }
        for (id in ids) {
            ChatImageHelper.clearHostThumbnails(id)
        }
    }

    /**
     * Collects unified local cache storage stats across preview dual buckets, encrypted snapshots,
     * private auxiliary temp/sound directories, RAM caches, and usable device storage.
     * NEVER counts or touches user-saved exports in system `Download/iFlyTerm/`.
     */
    fun collectCacheStorageStats(): CacheStorageStats {
        return cachePrivacyConfig.collectStorageStats(
            contentCache = localContentCache,
            snapshotCache = encryptedSnapshotCache,
            ramCache = hostMetadataRamCache,
            auxiliaryDirs = auxiliaryCacheDirs()
        )
    }

    /**
     * Switches global cache privacy mode on a background thread (immediately crypto-shredding
     * encrypted disk caches when leaving `ENCRYPTED_DISK`, and clearing RAM caches on `DISABLED`),
     * then invokes [onDone] on the main thread.
     */
    fun setCachePrivacyModeAsync(
        newMode: CachePrivacyMode,
        onDone: ((CacheWipeReport?) -> Unit)? = null
    ) {
        appIoScope.launch {
            if (newMode != CachePrivacyMode.ENCRYPTED_DISK) {
                notifyStopInlineAudio(null)
            }
            val report = cachePrivacyConfig.switchModeWithCleanup(
                newMode = newMode,
                crypto = cacheCrypto,
                contentCache = localContentCache,
                snapshotCache = encryptedSnapshotCache,
                ramCache = hostMetadataRamCache,
                auxiliaryDirsToClean = auxiliaryCacheDirs(),
                extraRamCleaner = {
                    clearAllChatImageThumbnails()
                    SessionRoleSheetHelper.clearAllCache()
                    api.clearInactiveHostCaches(null)
                    SoundEffectManager.clearAllDiskCache()
                    localContentCache.sweepLegacyAndEphemeral(cacheDir, includeSharedExports = true)
                }
            )
            if (newMode == CachePrivacyMode.MEMORY_ONLY && report != null) {
                SoundEffectManager.clearAllDiskCache()
                localContentCache.sweepLegacyAndEphemeral(cacheDir, includeSharedExports = false)
            }
            DiagLogStore.log(
                "LocalCache",
                "privacy mode set=${newMode.prefValue} effective=${cachePrivacyConfig.getEffectiveMode().prefValue} freed=${report?.freedDiskBytes ?: 0L}"
            )
            if (onDone != null) {
                appHandler.post { onDone(report) }
            }
        }
    }

    /**
     * Updates the disk cache quota tier and triggers background LRU trimming to enforce the new budget.
     */
    fun setCacheQuotaBytes(requestedBytes: Long): Long {
        val normalized = cachePrivacyConfig.setQuotaBytes(requestedBytes)
        appIoScope.launch {
            localContentCache.trimToBudget()
        }
        return normalized
    }

    /**
     * Performs one-click Crypto-Shredding across all encrypted caches, RAM caches, and private
     * auxiliary temporary/sound directories (NEVER touches `Download/iFlyTerm/`), then invokes
     * [onDone] on the main thread.
     */
    fun wipeAllLocalCachesAsync(
        reason: String = "manual_wipe",
        onDone: ((CacheWipeReport) -> Unit)? = null
    ) {
        appIoScope.launch {
            notifyStopInlineAudio(null)
            val report = cachePrivacyConfig.orchestrateCryptoShredAll(
                crypto = cacheCrypto,
                contentCache = localContentCache,
                snapshotCache = encryptedSnapshotCache,
                ramCache = hostMetadataRamCache,
                auxiliaryDirsToClean = auxiliaryCacheDirs(),
                extraCleaner = {
                    localContentCache.sweepLegacyAndEphemeral(cacheDir, includeSharedExports = true)
                    SoundEffectManager.clearAllDiskCache()
                    clearAllChatImageThumbnails()
                    SessionRoleSheetHelper.clearAllCache()
                    api.clearInactiveHostCaches(null)
                },
                reason = reason
            )
            DiagLogStore.log(
                "LocalCache",
                "wipeAll reason=$reason epoch=${report.newKeyEpoch} freed=${report.freedDiskBytes}B duration=${report.durationMs}ms"
            )
            if (onDone != null) {
                appHandler.post { onDone(report) }
            }
        }
    }

    /**
     * Clears all local disk and RAM caches scoped to a single [hostId] in the background, then
     * invokes [onDone] on the main thread.
     */
    fun clearHostLocalCachesAsync(
        hostId: String,
        onDone: (() -> Unit)? = null
    ) {
        appIoScope.launch {
            if (hostId.isNotBlank()) {
                notifyStopInlineAudio(hostId)
                localContentCache.invalidateHost(hostId)
                encryptedSnapshotCache.invalidateHost(hostId)
                hostMetadataRamCache.invalidateHost(hostId)
                api.clearHostCaches(hostId)
                SessionRoleSheetHelper.clearHostCache(hostId)
                ChatImageHelper.clearHostThumbnails(hostId)
                SoundEffectManager.clearHostCache(hostId)
                DiagLogStore.log("LocalCache", "cleared local caches for host=$hostId")
            }
            if (onDone != null) {
                appHandler.post { onDone() }
            }
        }
    }

    /**
     * Updates per-host privacy mode (`HostProfile.noLocalCache`). When turned ON (`true`),
     * immediately invalidates and wipes that host's local disk & RAM caches, then invokes [onDone]
     * on the main thread with the persisted effective flag.
     */
    fun setHostNoLocalCacheAsync(
        hostId: String,
        noLocalCache: Boolean,
        onDone: ((Boolean) -> Unit)? = null
    ) {
        if (noLocalCache && hostId.isNotBlank()) {
            // Synchronously bump hostGen before async cleanup so any in-flight 4-way commit
            // cannot land on disk while noLocalCache is being persisted and old files wiped.
            if (::localContentCache.isInitialized) {
                localContentCache.bumpHostGen(hostId)
            }
            if (::encryptedSnapshotCache.isInitialized) {
                encryptedSnapshotCache.bumpHostGen(hostId)
            }
        }
        appIoScope.launch {
            val updated = HostStore.setHostNoLocalCache(hostId, noLocalCache)
            val effective = updated?.noLocalCache == true
            if (updated != null && effective) {
                notifyStopInlineAudio(hostId)
                localContentCache.invalidateHost(hostId)
                encryptedSnapshotCache.invalidateHost(hostId)
                hostMetadataRamCache.invalidateHost(hostId)
                api.clearHostCaches(hostId)
                SessionRoleSheetHelper.clearHostCache(hostId)
                ChatImageHelper.clearHostThumbnails(hostId)
                SoundEffectManager.clearHostCache(hostId)
                if (getActiveHostId() == hostId) {
                    localContentCache.sweepLegacyAndEphemeral(cacheDir, includeSharedExports = false)
                }
            }
            DiagLogStore.log("LocalCache", "host=$hostId noLocalCache=$effective")
            if (onDone != null) {
                appHandler.post { onDone(effective) }
            }
        }
    }

    fun cleanupTransientCachesAsync(
        maxAgeMs: Long = 60L * 60L * 1000L,
        purgePreviewTmp: Boolean = false
    ) {
        val baseCache = cacheDir
        appIoScope.launch {
            val now = System.currentTimeMillis()
            val sharedDir = File(baseCache, "shared")
            if (sharedDir.isDirectory) {
                val cutoff = now - maxAgeMs
                sharedDir.listFiles()?.forEach { f ->
                    if (f.isFile && f.lastModified() < cutoff) {
                        runCatching { f.delete() }
                    }
                }
            }
            val previewTmpDir = File(baseCache, "preview_tmp")
            if (previewTmpDir.isDirectory) {
                val cutoff = if (purgePreviewTmp) Long.MAX_VALUE else (now - maxAgeMs)
                previewTmpDir.listFiles()?.forEach { f ->
                    if (f.isFile && f.lastModified() < cutoff) {
                        runCatching { f.delete() }
                    }
                }
            }
        }
    }

    fun syncRelayDirectoryAsync(force: Boolean = false) {
        if (!TsnetBridge.loaded) return
        val now = System.currentTimeMillis()
        if (!force && now - lastDirectorySyncAtMs < 10L * 60_000L) return
        lastDirectorySyncAtMs = now
        val stateDir = getRelayStateDir().absolutePath
        directorySyncExecutor.execute {
            val res = TsnetBridge.syncRelayDirectory(stateDir)
            if (res.ok) {
                DiagLogStore.log("Relay", "directory synced serial=${res.serial} issuers=${res.issuerCount} nodes=${res.nodeCount}")
            } else {
                lastDirectorySyncAtMs = 0L
                DiagLogStore.log("Relay", "directory sync skipped/failed: ${res.error}")
            }
        }
    }

    /**
     * Serialized official passport hot-update on tunnelExecutor with strict epoch/nodeId/officialURL checks.
     * Prevents race leaks to self-hosted relays during host switch transitions and revives missing-passport hosts.
     */
    fun hotUpdateActiveRelayTokenAsync(sub: String, passport: String) {
        if (sub.isBlank() || passport.isBlank() || !TsnetBridge.loaded) return
        tunnelExecutor.execute {
            val curEpoch = activeHostEpoch.get()
            val active = getActiveHost() ?: return@execute
            if (active.mode != ConnectionMode.RELAY || active.relaySub != sub) return@execute
            val stateDir = getRelayStateDir().absolutePath
            if (!RelayAccountStore.isOfficialRelayUrl(stateDir, active.relayUrl)) return@execute
            if (missingPassportEpoch == curEpoch) {
                missingPassportEpoch = 0L
                startTunnelForHost(active, curEpoch, authKey = "")
                return@execute
            }
            TsnetBridge.updateRelayToken(passport, active.relayNodeId, stateDir, curEpoch)
        }
    }

    /**
     * Immediately stops the active Relay tunnel when the user removes/logs out of the official
     * account backing the current host, and arms missingPassportEpoch for instant revival on re-login.
     */
    fun disconnectActiveRelayIfSubMatches(sub: String) {
        if (sub.isBlank() || !TsnetBridge.loaded) return
        tunnelExecutor.execute {
            val curEpoch = activeHostEpoch.get()
            val active = getActiveHost() ?: return@execute
            if (active.mode != ConnectionMode.RELAY || active.relaySub != sub) return@execute
            missingPassportEpoch = curEpoch
            stopTunnelForEpoch(curEpoch)
        }
    }

    fun triggerRelayAutoRenew() {
        val stateDir = getRelayStateDir().absolutePath
        val seed = RelayAccountStore.getOrCreateRenewJitterSeed()
        RelayAccountStore.triggerBackgroundAutoRenewAsync(stateDir, seed) { updated ->
            hotUpdateActiveRelayTokenAsync(updated.sub, updated.passport)
        }
    }

    private fun migrateLegacyDefaults() {
        if (!prefs.contains(KEY_CONN_MODE)) {
            val legacyTsnet = prefs.getBoolean(KEY_USE_TSNET, true)
            prefs.edit()
                .putString(KEY_CONN_MODE, if (legacyTsnet) ConnectionMode.TSNET.prefValue else ConnectionMode.DIRECT.prefValue)
                .apply()
        }
    }

    fun getActiveHost(): HostProfile? = HostStore.getActiveHost()
    fun getActiveHostId(): String = HostStore.getActiveHostId()
    fun getActiveHostName(): String = getActiveHost()?.name.orEmpty().ifBlank { "未配置主机" }
    fun listHosts(): List<HostProfile> = HostStore.listHosts()

    fun getConnectionMode(): ConnectionMode = getActiveHost()?.mode ?: ConnectionMode.RELAY
    fun isEmbeddedTsnetEnabled(): Boolean = getConnectionMode() == ConnectionMode.TSNET
    fun isRelayEnabled(): Boolean = getConnectionMode() == ConnectionMode.RELAY
    fun usesLocalTunnel(): Boolean = getActiveHost()?.let { it.mode != ConnectionMode.DIRECT } ?: false

    fun hasRelayConfigured(): Boolean = getActiveHost()?.hasRelayConfigured() ?: false
    fun hasServerConfigured(): Boolean = getActiveHost()?.hasServerConfigured() ?: false

    fun getTargetAddr(): String = getActiveHost()?.tsTargetAddr ?: DEFAULT_TARGET_ADDR
    fun getTargetHost(): String = getActiveHost()?.tsTargetHost ?: DEFAULT_TARGET_HOST
    fun getDirectBaseUrl(): String = getActiveHost()?.directUrl ?: DEFAULT_DIRECT_URL
    fun getHostname(): String = getActiveHost()?.tsHostname?.ifBlank { DEFAULT_HOSTNAME } ?: DEFAULT_HOSTNAME

    fun getRelayUrl(): String = getActiveHost()?.relayUrl.orEmpty()
    fun getRelayNodeId(): String = getActiveHost()?.relayNodeId.orEmpty()
    fun getRelayPcFp(): String = getActiveHost()?.relayPcFp.orEmpty()
    fun getRelayDeviceId(): String = getActiveHost()?.relayDeviceId.orEmpty()
    fun getRelayPcName(): String = getActiveHost()?.name.orEmpty()

    data class LaunchPreset(val command: String, val args: String = "") {
        fun displayLabel(): String = if (args.isBlank()) command else "$command $args"
    }

    data class WebBrowserTarget(
        val baseUrl: String,
        val mode: ConnectionMode,
        val requiresSystemTailscale: Boolean
    )

    private val serverHealthByHost = ConcurrentHashMap<String, ServerHealthInfo>()

    fun updateServerHealth(info: ServerHealthInfo) {
        if (info.hostId.isBlank()) return
        serverHealthByHost[info.hostId] = info
    }

    fun updateServerHealthChannel(
        hostId: String,
        channel: String,
        locked: Boolean,
        updatedBy: String
    ) {
        if (hostId.isBlank()) return
        val normChannel = io.qzz.ifly.agychat.data.UpdateChannelLogic.normalizeChannel(channel)
        serverHealthByHost.computeIfPresent(hostId) { _, prev ->
            prev.copy(
                updateChannel = normChannel,
                updateChannelLocked = locked,
                updateChannelUpdatedBy = updatedBy.ifBlank { prev.updateChannelUpdatedBy },
                stagedUpdateVersion = if (normChannel == io.qzz.ifly.agychat.data.UpdateChannelLogic.CHANNEL_STABLE &&
                    io.qzz.ifly.agychat.data.UpdateChannelLogic.hasSemverPrerelease(prev.stagedUpdateVersion)
                ) {
                    ""
                } else {
                    prev.stagedUpdateVersion
                }
            )
        }
    }

    fun getServerHealth(hostId: String = getActiveHostId()): ServerHealthInfo? {
        if (hostId.isBlank()) return null
        return serverHealthByHost[hostId]
    }

    fun clearServerHealth(hostId: String) {
        if (hostId.isBlank()) return
        serverHealthByHost.remove(hostId)
    }

    fun getLaunchCommand(): String = getActiveHost()?.launchCmd?.ifBlank { DEFAULT_LAUNCH_CMD } ?: DEFAULT_LAUNCH_CMD
    fun getLaunchArgs(): String = getActiveHost()?.launchArgs.orEmpty()
    fun getLaunchCwd(): String = getActiveHost()?.launchCwd.orEmpty()

    fun getLaunchCommand(hostId: String): String {
        if (hostId.isBlank()) return DEFAULT_LAUNCH_CMD
        return HostStore.getHost(hostId)?.launchCmd?.ifBlank { DEFAULT_LAUNCH_CMD } ?: DEFAULT_LAUNCH_CMD
    }

    fun getLaunchArgs(hostId: String): String {
        if (hostId.isBlank()) return ""
        return HostStore.getHost(hostId)?.launchArgs.orEmpty()
    }

    fun getResumeDefaultPreset(provider: String, hostId: String = getActiveHostId()): LaunchPreset? {
        val cleanProv = provider.trim().lowercase(Locale.US)
        if (hostId.isBlank() || cleanProv.isEmpty()) return null
        val raw = prefs.getString("resume_default::$hostId::$cleanProv", null).orEmpty()
        if (raw.isBlank()) return null
        return runCatching {
            val o = JSONObject(raw)
            val cmd = o.optString("command", "").trim()
            val args = o.optString("args", "").trim()
            if (cmd.isNotEmpty()) LaunchPreset(cmd, args) else null
        }.getOrNull()
    }

    fun saveResumeDefaultPreset(
        provider: String,
        command: String,
        args: String,
        hostId: String = getActiveHostId()
    ) {
        val cleanProv = provider.trim().lowercase(Locale.US)
        val cmd = command.trim()
        val argStr = args.trim()
        if (hostId.isBlank() || cleanProv.isEmpty()) return
        val key = "resume_default::$hostId::$cleanProv"
        if (cmd.isEmpty()) {
            prefs.edit().remove(key).apply()
            return
        }
        val json = JSONObject().apply {
            put("command", cmd)
            put("args", argStr)
        }.toString()
        prefs.edit().putString(key, json).apply()
    }

    fun saveLaunchDefaults(command: String, args: String, cwd: String) {
        val activeId = getActiveHostId()
        if (activeId.isNotBlank()) {
            HostStore.updateLaunchDefaults(activeId, command, args, cwd)
            recordRecentLaunchPreset(command, args, activeId)
            recordRecentCwd(cwd, activeId)
        }
    }

    fun getRecentCwds(hostId: String = getActiveHostId()): List<String> {
        if (hostId.isBlank()) return emptyList()
        val raw = prefs.getString("recent_cwds::$hostId", null).orEmpty()
        if (raw.isBlank()) return emptyList()
        val out = mutableListOf<String>()
        runCatching {
            val arr = JSONArray(raw)
            for (i in 0 until arr.length()) {
                val s = arr.optString(i, "").trim()
                if (s.isNotEmpty() && !out.contains(s)) out.add(s)
            }
        }
        return out.take(MAX_RECENT_ITEMS)
    }

    fun recordRecentCwd(cwd: String, hostId: String = getActiveHostId()) {
        val clean = cwd.trim()
        if (hostId.isBlank() || clean.isEmpty()) return
        val list = getRecentCwds(hostId).toMutableList()
        list.removeAll { it.equals(clean, ignoreCase = true) }
        list.add(0, clean)
        val arr = JSONArray()
        list.take(MAX_RECENT_ITEMS).forEach { arr.put(it) }
        prefs.edit().putString("recent_cwds::$hostId", arr.toString()).apply()
    }

    fun getRecentLaunchPresets(hostId: String = getActiveHostId()): List<LaunchPreset> {
        if (hostId.isBlank()) return emptyList()
        val raw = prefs.getString("recent_presets::$hostId", null).orEmpty()
        if (raw.isBlank()) return emptyList()
        val out = mutableListOf<LaunchPreset>()
        runCatching {
            val arr = JSONArray(raw)
            for (i in 0 until arr.length()) {
                val o = arr.optJSONObject(i) ?: continue
                val cmd = o.optString("command", "").trim()
                val args = o.optString("args", "").trim()
                if (cmd.isNotEmpty()) {
                    out.add(LaunchPreset(cmd, args))
                }
            }
        }
        return out.take(MAX_RECENT_ITEMS)
    }

    fun recordRecentLaunchPreset(command: String, args: String, hostId: String = getActiveHostId()) {
        val cmd = command.trim()
        val argStr = args.trim()
        if (hostId.isBlank() || cmd.isEmpty()) return
        val list = getRecentLaunchPresets(hostId).toMutableList()
        list.removeAll { it.command == cmd && it.args == argStr }
        list.add(0, LaunchPreset(cmd, argStr))
        val arr = JSONArray()
        list.take(MAX_RECENT_ITEMS).forEach { p ->
            arr.put(JSONObject().apply {
                put("command", p.command)
                put("args", p.args)
            })
        }
        prefs.edit().putString("recent_presets::$hostId", arr.toString()).apply()
    }

    fun isAppInForeground(): Boolean = startedActivities.get() > 0

    fun getP2PMode(): String =
        TsnetStatus.normalizeP2PMode(prefs.getString(KEY_P2P_MODE, TsnetStatus.P2P_MODE_AUTO))

    fun setP2PMode(mode: String): String {
        val normalized = TsnetStatus.normalizeP2PMode(mode)
        prefs.edit().putString(KEY_P2P_MODE, normalized).apply()
        DiagLogStore.log("P2P", "p2p_mode updated=$normalized")
        if (TsnetBridge.loaded) {
            tunnelExecutor.execute {
                TsnetBridge.setP2PMode(normalized)
            }
        }
        return normalized
    }

    @Volatile
    private var voiceSessionActive: Boolean = false

    fun setVoiceSessionActive(active: Boolean) {
        appHandler.post {
            if (voiceSessionActive == active) return@post
            voiceSessionActive = active
            if (active) {
                appHandler.removeCallbacks(bgPauseRunnable)
                notifyBridgeForeground(true)
                DiagSyncAgent.setBackgroundPaused(false)
            } else if (startedActivities.get() <= 0) {
                notifyBridgeForeground(false)
                appHandler.removeCallbacks(bgPauseRunnable)
                appHandler.postDelayed(bgPauseRunnable, 60_000L)
            }
        }
    }

    fun isVoiceSessionActive(): Boolean = voiceSessionActive

    /**
     * Releases a server-side voice sub-agent session and clears any unconsumed pending dispatches
     * on the application-scoped IO coroutine scope so VoiceSessionService.onDestroy() cannot
     * cancel the cleanup HTTP request in flight (P0-4c).
     */
    fun deleteVoiceSessionAsync(voiceSessionId: String, hostTag: HostTag) {
        val sid = voiceSessionId.trim()
        if (sid.isEmpty() || hostTag.hostId.isBlank()) return
        appIoScope.launch {
            if (getActiveHostId() != hostTag.hostId || currentHostEpoch() != hostTag.epoch) {
                return@launch
            }
            runCatching {
                api.deleteVoiceSession(sid, hostTag)
            }.onFailure { err ->
                DiagLogStore.log("Voice", "deleteVoiceSession($sid) ignored: ${err.message}")
            }
        }
    }

    private fun notifyBridgeForeground(foreground: Boolean) {
        if (lastReportedForeground == foreground) return
        lastReportedForeground = foreground
        DiagLogStore.log("Lifecycle", "app foreground=$foreground")
        if (!TsnetBridge.loaded) return
        tunnelExecutor.execute {
            TsnetBridge.setForeground(foreground)
        }
    }

    private fun registerForegroundWatcher() {
        registerActivityLifecycleCallbacks(object : ActivityLifecycleCallbacks {
            override fun onActivityStarted(activity: Activity) {
                val prev = startedActivities.getAndIncrement()
                appHandler.removeCallbacks(bgPauseRunnable)
                if (prev == 0) {
                    notifyBridgeForeground(true)
                    DiagSyncAgent.setBackgroundPaused(false)
                    syncRelayDirectoryAsync(force = false)
                    triggerRelayAutoRenew()
                }
            }
            override fun onActivityStopped(activity: Activity) {
                if (startedActivities.decrementAndGet() <= 0) {
                    startedActivities.set(0)
                    if (voiceSessionActive) {
                        // Keep bridge/relay alive while hands-free voice session runs with screen off.
                        appHandler.removeCallbacks(bgPauseRunnable)
                        notifyBridgeForeground(true)
                        return
                    }
                    if (!activity.isChangingConfigurations) {
                        notifyBridgeForeground(false)
                    }
                    appHandler.removeCallbacks(bgPauseRunnable)
                    appHandler.postDelayed(bgPauseRunnable, 60_000L)
                }
            }
            override fun onActivityCreated(a: Activity, s: Bundle?) = Unit
            override fun onActivityResumed(a: Activity) {
                currentResumedActivityRef = WeakReference(a)
                if (a !is QrScanActivity) {
                    io.qzz.ifly.agychat.voice.VoiceUiActionRouter.consumePendingIfResumed(a)
                }
            }
            override fun onActivityPaused(a: Activity) {
                if (currentResumedActivityRef?.get() === a) {
                    currentResumedActivityRef = null
                }
            }
            override fun onActivitySaveInstanceState(a: Activity, out: Bundle) = Unit
            override fun onActivityDestroyed(a: Activity) = Unit
        })
    }

    /**
     * Global E2EE mobile identity directory (device-identity.{key,crt} MUST stay at this exact path).
     */
    fun getRelayStateDir(): File {
        val dir = File(noBackupFilesDir, "relay-state").apply { mkdirs() }
        runCatching { Os.chmod(dir.absolutePath, 0b111_000_000) } // 0700
        return dir
    }

    fun getTsnetStateDir(): File {
        val target = File(noBackupFilesDir, "tsnet-state")
        val legacy = File(filesDir, "tsnet-state")
        if (!target.exists() && legacy.exists() && legacy.isDirectory) {
            runCatching {
                if (!legacy.renameTo(target)) {
                    legacy.copyRecursively(target, overwrite = true)
                    legacy.deleteRecursively()
                }
            }
        }
        target.mkdirs()
        runCatching { Os.chmod(target.absolutePath, 0b111_000_000) } // 0700
        return target
    }

    fun getRelayToken(hostId: String = getActiveHostId()): String = HostStore.getRelayToken(hostId)

    data class ParsedPair(
        val mode: ConnectionMode,
        val targetAddr: String = "",
        val targetHost: String = "",
        val directUrl: String = "",
        val relayUrl: String = "",
        val nodeId: String = "",
        val pcFp: String = "",
        val pairCode: String = "",
        val pairTicket: String = "", // pt= short-lived pair_only ticket (memory-only, NEVER persisted)
        val relayToken: String = "", // rt= legacy/self-hosted static token only
        val pcName: String = ""
    )

    private fun isLowerHex(s: String, expectedLen: Int): Boolean {
        if (s.length != expectedLen) return false
        for (c in s) {
            if (!((c in '0'..'9') || (c in 'a'..'f'))) return false
        }
        return true
    }

    fun parsePairUri(raw: String): ParsedPair? {
        val text = raw.trim()
        if (text.isEmpty()) return null
        val uri = runCatching { android.net.Uri.parse(text) }.getOrNull() ?: return null
        if (!uri.scheme.equals("iflyterm", ignoreCase = true) &&
            !uri.scheme.equals("iflyterm-beta", ignoreCase = true) &&
            !uri.scheme.equals("tailterm", ignoreCase = true) &&
            !uri.scheme.equals("agychat", ignoreCase = true)
        ) return null

        val modeParam = uri.getQueryParameter("mode")?.trim()?.lowercase(Locale.US).orEmpty()
        if (modeParam == "relay") {
            val relayUrl = uri.getQueryParameter("relay")?.trim().orEmpty()
            val nodeId = uri.getQueryParameter("node")?.trim()?.lowercase(Locale.US).orEmpty()
            val pcFp = uri.getQueryParameter("fp")?.trim()?.lowercase(Locale.US).orEmpty()
            val code = uri.getQueryParameter("code")?.trim()?.lowercase(Locale.US).orEmpty()
            val pt = uri.getQueryParameter("pt")?.trim().orEmpty()
            val rt = uri.getQueryParameter("rt")?.trim().orEmpty()
            val name = HostStore.sanitizeName(uri.getQueryParameter("name").orEmpty(), 64)

            if (!relayUrl.startsWith("wss://", ignoreCase = true)) return null
            if (!isLowerHex(nodeId, 32) || !isLowerHex(pcFp, 64)) return null
            if (code.isNotEmpty() && !isLowerHex(code, 32)) return null
            // Never accept an ift1 passport via rt= (passports must only travel over E2EE delegate-mobile).
            if (pt.isEmpty() && rt.startsWith("ift1.", ignoreCase = true)) return null

            return ParsedPair(
                mode = ConnectionMode.RELAY,
                relayUrl = relayUrl,
                nodeId = nodeId,
                pcFp = pcFp,
                pairCode = code,
                pairTicket = pt,
                relayToken = if (pt.isNotEmpty()) "" else rt,
                pcName = name
            )
        }

        val addr = uri.getQueryParameter("addr")?.trim().orEmpty()
        val host = uri.getQueryParameter("host")?.trim().orEmpty()
        val direct = uri.getQueryParameter("direct")?.trim().orEmpty()
        if (addr.isBlank() && direct.isBlank()) return null
        if (direct.isNotBlank() && !isValidHttpOrHttpsUrl(direct)) return null
        if (addr.contains("://") && !isValidHttpOrHttpsUrl(addr)) return null
        val cleanAddrNoScheme = addr.removePrefix("http://").removePrefix("https://")
        val resolvedDirect = direct.ifBlank {
            when {
                addr.startsWith("http://", ignoreCase = true) || addr.startsWith("https://", ignoreCase = true) -> addr
                host.isNotBlank() -> "https://$host:${cleanAddrNoScheme.substringAfter(':', "7681")}"
                else -> "http://$cleanAddrNoScheme"
            }
        }
        if (!isValidHttpOrHttpsUrl(resolvedDirect)) return null
        return ParsedPair(
            mode = if (addr.isNotBlank()) ConnectionMode.TSNET else ConnectionMode.DIRECT,
            targetAddr = addr,
            targetHost = host,
            directUrl = resolvedDirect
        )
    }

    private fun teardownActiveSubsystems(targetHostId: String, epoch: Long) {
        ChatSessionStore.onHostSwitched(targetHostId)
        DownloadTaskStore.onHostSwitched(this, targetHostId)
        api.onHostSwitched()
        api.clearInactiveHostCaches(targetHostId)
        if (::hostMetadataRamCache.isInitialized) {
            hostMetadataRamCache.onHostSwitched(targetHostId)
        }
        notifyStopInlineAudio(null)
        DiagSyncAgent.onHostSwitched(targetHostId, epoch)
        SessionNotifier.onHostSwitched(targetHostId, epoch)
        SoundEffectManager.onHostSwitched()
        runCatching { CookieManager.getInstance().removeAllCookies(null) }
        runCatching { WebStorage.getInstance().deleteAllData() }
        val broadcast = Runnable {
            for (l in hostSwitchListeners) {
                runCatching { l.onHostSwitched(targetHostId, epoch) }
            }
        }
        if (Looper.myLooper() == Looper.getMainLooper()) {
            broadcast.run()
        } else {
            appHandler.post(broadcast)
        }
    }

    /**
     * Zero-leak atomic host switch state machine:
     * 1. Bump activeHostEpoch & clear proxyAuth synchronously on caller/main thread.
     * 2. Synchronously tear down all old-host subsystem caches/WS/downloads/notifications & broadcast UI listeners.
     * 3. Serially swap or stop native tunnel on tunnelExecutor.
     */
    fun switchActiveHost(targetHostId: String, tsAuthKey: String = "", forceRestart: Boolean = false) {
        val prevId = getActiveHostId()
        val target = if (targetHostId.isNotBlank()) HostStore.setActiveHostId(targetHostId) else null
        val effectiveId = target?.id.orEmpty()
        if (!forceRestart && prevId == effectiveId && effectiveId.isNotBlank() && activeHostEpoch.get() > 1L) {
            return
        }

        val epoch = activeHostEpoch.incrementAndGet()
        lastHostSwitchAtMs = System.currentTimeMillis()
        proxyAuth = ProxyAuth()
        lastPairError = ""

        DiagLogStore.log(
            "HostSwitch",
            "epoch=$epoch from=$prevId to=$effectiveId (${target?.name ?: "none"}, mode=${target?.mode?.prefValue ?: "none"})"
        )

        teardownActiveSubsystems(effectiveId, epoch)

        if (target != null && target.hasServerConfigured()) {
            startTunnelForHost(target, epoch, tsAuthKey)
        } else {
            stopTunnelForEpoch(epoch)
        }
    }

    fun saveHostProfileAsync(
        profile: HostProfile,
        relayTokenUpdate: String? = null,
        tsAuthKey: String = "",
        switchToIt: Boolean = true
    ): HostProfile {
        val stateDir = getRelayStateDir().absolutePath
        val saved = HostStore.upsertHost(profile, relayTokenUpdate, stateDir)
        clearServerHealth(saved.id)
        ServerUpgradeManager.clearHost(saved.id)
        SlashCompletionHelper.clearHostCache(saved.id)
        SoundEffectManager.clearHostCache(saved.id)
        BtwSheetHelper.clearHostCache(saved.id)
        FedUiHelper.clearHostCache(saved.id)
        if (saved.noLocalCache) {
            clearHostLocalCachesAsync(saved.id)
        }
        DiagLogStore.log(
            "HostStore",
            "upsert id=${saved.id} name=${saved.name} mode=${saved.mode.prefValue} switch=$switchToIt"
        )
        if (switchToIt || getActiveHostId() == saved.id) {
            switchActiveHost(saved.id, tsAuthKey = tsAuthKey, forceRestart = true)
        }
        return saved
    }

    /**
     * Complete 8-item host-deletion cleanup pipeline:
     * 1. Remove host metadata & secret dir via [HostStore.deleteHost] (+ prefs & store caches).
     * 2. Invalidate & wipe [localContentCache] (`preview_cache/<hostId>` + RAM + hostGen bump).
     * 3. Invalidate & wipe [encryptedSnapshotCache] (`struct_cache/<hostId>` + RAM + hostGen bump).
     * 4. Invalidate [hostMetadataRamCache] for [hostId].
     * 5. Clear [AgyApiClient] per-host metadata caches (`fileSizeCache`/`resumeMetaCache`) and stop
     *    active `ChatInlineAudioPlayer` playback for [hostId].
     * 6. Clear [SessionRoleSheetHelper] per-host preset cache.
     * 7. Clear [VoiceModelPluginStore.clearHostHotwords] + reserved [onDeleteHostVoicePersonalRulesHook].
     * 8. Clear [DownloadTaskStore.clearHostPendingDownloads] (ONLY cancels pending tasks, task
     *    records & internal `.part` temp files — NEVER deletes user-saved files in `Download/iFlyTerm/`)
     *    and clear [AppUpdateManager] per-host beta opt-out/synced records.
     *
     * Fast in-memory & [HostStore] deletion runs synchronously so immediate UI callers stay consistent;
     * disk/cache cleanup runs on [appIoScope] and invokes [onDone] on the main thread when complete.
     */
    fun deleteHostAsync(
        hostId: String,
        onDone: (() -> Unit)? = null
    ) {
        if (hostId.isBlank()) {
            if (onDone != null) {
                appHandler.post { onDone() }
            }
            return
        }
        val wasActive = getActiveHostId() == hostId
        // (1) HostStore deletion + fast in-memory/prefs cleanup (synchronous for UI list consistency).
        val nextActiveId = HostStore.deleteHost(hostId)
        // Synchronously bump hostGen on both encrypted disk caches so any in-flight downloads
        // targeting a deleted (including non-active) host fail the 4-way commit gate immediately.
        if (::localContentCache.isInitialized) {
            localContentCache.bumpHostGen(hostId)
        }
        if (::encryptedSnapshotCache.isInitialized) {
            encryptedSnapshotCache.bumpHostGen(hostId)
        }
        notifyStopInlineAudio(hostId)
        serverHealthByHost.remove(hostId)
        val editor = prefs.edit()
            .remove("recent_cwds::$hostId")
            .remove("recent_presets::$hostId")
            .remove(KEY_STATIC_TAB_ORDER_PREFIX + hostId)
        val resumePrefix = "resume_default::$hostId::"
        for (k in prefs.all.keys) {
            if (k.startsWith(resumePrefix)) {
                editor.remove(k)
            }
        }
        editor.apply()
        // (4) HostMetadataRamCache
        if (::hostMetadataRamCache.isInitialized) {
            hostMetadataRamCache.invalidateHost(hostId)
        }
        // (5) AgyApiClient per-host caches
        api.clearHostCaches(hostId)
        // (6) SessionRoleSheetHelper per-host presets
        SessionRoleSheetHelper.clearHostCache(hostId)
        ChatSessionStore.clearHostCache(hostId)
        ChatImageHelper.clearHostThumbnails(hostId)
        SlashCompletionHelper.clearHostCache(hostId)
        BtwSheetHelper.clearHostCache(hostId)
        FedUiHelper.clearHostCache(hostId)
        ServerUpgradeManager.clearHost(hostId)
        DiagLogStore.clearHostOfflineErrors(hostId)
        // (8b) AppUpdateManager per-host beta channel prefs
        AppUpdateManager.clearHostBetaOptOut(this, hostId)
        AppUpdateManager.unmarkHostBetaSynced(this, hostId)

        if (wasActive) {
            switchActiveHost(nextActiveId, forceRestart = true)
        }

        appIoScope.launch {
            // (2) LocalContentCache host invalidation & encrypted blob deletion
            if (::localContentCache.isInitialized) {
                localContentCache.invalidateHost(hostId)
                if (wasActive) {
                    localContentCache.sweepLegacyAndEphemeral(cacheDir, includeSharedExports = false)
                }
            }
            // (3) EncryptedSnapshotCache host invalidation & encrypted blob deletion
            if (::encryptedSnapshotCache.isInitialized) {
                encryptedSnapshotCache.invalidateHost(hostId)
            }
            io.qzz.ifly.agychat.data.ColdStartSkeletonStore.clear(this@AgyChatApp, hostId)
            SoundEffectManager.clearHostCache(hostId)
            // (7) VoiceModelPluginStore hotwords + VoicePersonalRules per-host cache & hook
            VoiceModelPluginStore.clearHostHotwords(this@AgyChatApp, hostId)
            VoicePersonalRulesCache.clearHost(this@AgyChatApp, hostId)
            runCatching { onDeleteHostVoicePersonalRulesHook?.invoke(this@AgyChatApp, hostId) }
            // (8a) DownloadTaskStore: pending tasks, task records & internal .part ONLY (NEVER Download/iFlyTerm/)
            DownloadTaskStore.clearHostPendingDownloads(this@AgyChatApp, hostId)
            cleanupTransientCachesAsync(purgePreviewTmp = wasActive)
            DiagLogStore.log("HostStore", "deleted host=$hostId wasActive=$wasActive nextActive=$nextActiveId")

            appHandler.post {
                if (!wasActive) {
                    val epoch = activeHostEpoch.get()
                    for (l in hostSwitchListeners) {
                        runCatching { l.onHostSwitched(getActiveHostId(), epoch) }
                    }
                }
                onDone?.invoke()
            }
        }
    }

    sealed class UnbindDeleteOutcome {
        data object Deleted : UnbindDeleteOutcome()
        data class PassportExpired(val sub: String) : UnbindDeleteOutcome()
        data class Rejected404(val sub: String) : UnbindDeleteOutcome()
        data class NetworkError(val message: String) : UnbindDeleteOutcome()
    }

    /**
     * Unbinds a Relay host on the server before deleting locally:
     * - Official ift1 host (relaySub non-blank): checks local passport expiry first; ONLY HTTP 200 deletes local.
     *   HTTP 404 is NEVER treated as success (official Relay returns silent 404 on auth/rate/revocation failure).
     * - Self-hosted/static host (relaySub blank): HTTP 200 or 404 (older relay) deletes local cleanly.
     */
    fun unbindAndDeleteRelayHostAsync(
        host: HostProfile,
        onResult: (UnbindDeleteOutcome) -> Unit
    ) {
        if (host.mode != ConnectionMode.RELAY || !host.hasRelayConfigured()) {
            appHandler.post {
                deleteHostAsync(host.id)
                onResult(UnbindDeleteOutcome.Deleted)
            }
            return
        }
        val stateDir = getRelayStateDir().absolutePath
        val isOfficialSub = host.relaySub.isNotBlank()
        val deleteIfUnchangedOnMain = {
            appHandler.post {
                val cur = HostStore.getHost(host.id)
                if (cur != null && cur.mode == ConnectionMode.RELAY &&
                    cur.relayNodeId == host.relayNodeId && cur.relayUrl == host.relayUrl
                ) {
                    deleteHostAsync(host.id)
                }
                onResult(UnbindDeleteOutcome.Deleted)
            }
        }
        if (isOfficialSub) {
            if (!RelayAccountStore.isOfficialRelayUrl(stateDir, host.relayUrl)) {
                appHandler.post { onResult(UnbindDeleteOutcome.NetworkError("中转地址不在官方目录中，已阻止发送官方通行证")) }
                return
            }
            val acc = RelayAccountStore.getAccount(host.relaySub)
            if (acc == null || acc.isExpired()) {
                appHandler.post { onResult(UnbindDeleteOutcome.PassportExpired(host.relaySub)) }
                return
            }
            unbindExecutor.execute {
                val res = TsnetBridge.unbindRelayHost(host.relayUrl, acc.passport, host.relayNodeId)
                when {
                    res.ok && res.status == 200 -> deleteIfUnchangedOnMain()
                    res.status == 404 -> {
                        appHandler.post { onResult(UnbindDeleteOutcome.Rejected404(host.relaySub)) }
                    }
                    else -> {
                        appHandler.post { onResult(UnbindDeleteOutcome.NetworkError(res.error.ifBlank { "网络异常" })) }
                    }
                }
            }
        } else {
            val tok = HostStore.getRelayToken(host.id)
            unbindExecutor.execute {
                val res = TsnetBridge.unbindRelayHost(host.relayUrl, tok, host.relayNodeId)
                if ((res.ok && res.status == 200) || res.status == 404) {
                    deleteIfUnchangedOnMain()
                } else {
                    appHandler.post { onResult(UnbindDeleteOutcome.NetworkError(res.error.ifBlank { "网络异常" })) }
                }
            }
        }
    }

    /**
     * Decoupled one-time E2EE public-key pairing via ALPN tailterm-pair/1.
     * - NEVER calls DiagSyncAgent.reset() or interrupts the currently active host.
     * - Official pt= flow: verifies official relayUrl + pair_only ticket + bind_node + exp, requests
     *   delegate-mobile only if passports.json[pt.sub] is missing or has <= 14 days left, saves under
     *   multi-account passports.json[sub] and wipes legacy hosts/<hostId>/secret.json.
     * - Self-hosted rt= flow: keeps per-host secret.json without touching passports.json.
     */
    fun pairAndStartRelayAsync(
        parsed: ParsedPair,
        overwriteHostId: String? = null,
        onResult: (result: RelayPairResult, savedHost: HostProfile?, autoSwitched: Boolean) -> Unit
    ) {
        if (!TsnetBridge.loaded) {
            onResult(RelayPairResult(ok = false, error = "内置加密连接组件未加载"), null, false)
            return
        }
        val myPairSeq = pairSeq.incrementAndGet()
        val pairStartEpoch = activeHostEpoch.get()
        isPairingInProgress = true
        lastPairError = ""

        pairExecutor.execute {
            val stateDir = getRelayStateDir().absolutePath
            val devName = "${Build.MANUFACTURER} ${Build.MODEL}".trim()
            val devModel = Build.MODEL.orEmpty()
            val appVer = DiagLogStore.getVersionLabel(this)

            var officialSub = ""
            var needPassport = false
            val effectivePairToken: String

            if (parsed.pairTicket.isNotBlank()) {
                var ptMeta = TsnetBridge.parsePassport(parsed.pairTicket, stateDir, parsed.relayUrl, parsed.nodeId)
                // Retry directory sync both when cache is absent AND when signature verification failed
                // under a cached directory (seamlessly handles issuer hot-key rotation k1 -> k2).
                if ((!ptMeta.trustEnforced && (ptMeta.ok || ptMeta.error.isBlank())) ||
                    (ptMeta.trustEnforced && !ptMeta.sigVerified && ptMeta.isPassport)
                ) {
                    TsnetBridge.syncRelayDirectory(stateDir)
                    ptMeta = TsnetBridge.parsePassport(parsed.pairTicket, stateDir, parsed.relayUrl, parsed.nodeId)
                }
                if (!ptMeta.ok || !ptMeta.isOfficial || !ptMeta.trustEnforced || !ptMeta.sigVerified ||
                    ptMeta.scope != "pair_only" || ptMeta.expired || !ptMeta.bindNode.equals(parsed.nodeId, ignoreCase = true)
                ) {
                    val errMsg = when {
                        !ptMeta.trustEnforced && ptMeta.ok -> "无法获取官方签名目录以验证配对票据，请检查网络连接后重试"
                        ptMeta.trustEnforced && !ptMeta.sigVerified -> "官方配对票据签名校验未通过（可能已吊销或被篡改）"
                        else -> "官方配对票据无效、已过期或中转地址不在官方目录中"
                    }
                    if (pairSeq.get() == myPairSeq) {
                        isPairingInProgress = false
                        lastPairError = errMsg
                    }
                    onResult(RelayPairResult(ok = false, error = errMsg), null, false)
                    return@execute
                }
                officialSub = ptMeta.sub
                val existingAcc = RelayAccountStore.getAccount(officialSub)
                val nowSec = System.currentTimeMillis() / 1000L
                needPassport = existingAcc == null || (existingAcc.exp - nowSec) <= 14L * 86400L
                effectivePairToken = parsed.pairTicket
            } else {
                effectivePairToken = when {
                    parsed.relayToken.isNotBlank() -> parsed.relayToken
                    else -> HostStore.findReusableRelayToken(parsed.relayUrl, parsed.nodeId, parsed.pcFp)
                }
            }

            val res = TsnetBridge.pairRelay(
                stateDir = stateDir,
                relayUrl = parsed.relayUrl,
                nodeId = parsed.nodeId,
                pcFp = parsed.pcFp,
                relayToken = effectivePairToken,
                pairCode = parsed.pairCode,
                devName = devName,
                devModel = devModel,
                appVer = appVer,
                needPassport = needPassport
            )

            if (pairSeq.get() == myPairSeq) {
                isPairingInProgress = false
            }
            if (!res.ok) {
                if (pairSeq.get() == myPairSeq) {
                    lastPairError = res.error.ifBlank { "配对失败" }
                }
                DiagLogStore.log("Relay", "pairing failed: ${res.error}")
                onResult(res, null, false)
                return@execute
            }

            if (officialSub.isNotBlank()) {
                if (res.relayPassport.isNotBlank()) {
                    var rpMeta = TsnetBridge.parsePassport(res.relayPassport, stateDir, parsed.relayUrl, "")
                    if ((!rpMeta.trustEnforced && (rpMeta.ok || rpMeta.error.isBlank())) ||
                        (rpMeta.trustEnforced && !rpMeta.sigVerified && rpMeta.isPassport)
                    ) {
                        TsnetBridge.syncRelayDirectory(stateDir)
                        rpMeta = TsnetBridge.parsePassport(res.relayPassport, stateDir, parsed.relayUrl, "")
                    }
                    if (!rpMeta.ok || !rpMeta.isOfficial || !rpMeta.trustEnforced || !rpMeta.sigVerified ||
                        rpMeta.scope != "full" || rpMeta.expired || rpMeta.sub != officialSub
                    ) {
                        val errMsg = when {
                            !rpMeta.trustEnforced && rpMeta.ok -> "无法获取官方目录校验电脑端下发的通行证，请检查网络后重试"
                            rpMeta.trustEnforced && !rpMeta.sigVerified -> "电脑端下发的中转通行证签名校验未通过（可能已吊销或被篡改）"
                            else -> "电脑端下发的中转通行证校验失败（账号或有效期不匹配）"
                        }
                        if (pairSeq.get() == myPairSeq) lastPairError = errMsg
                        onResult(RelayPairResult(ok = false, error = errMsg), null, false)
                        return@execute
                    }
                    RelayAccountStore.upsertAccount(
                        RelayAccountEntry(
                            sub = rpMeta.sub,
                            passport = res.relayPassport,
                            tier = rpMeta.tier,
                            maxHosts = rpMeta.maxHosts,
                            iat = rpMeta.iat,
                            exp = rpMeta.exp,
                            jti = rpMeta.jti
                        )
                    )
                } else if (RelayAccountStore.getAccount(officialSub).let { it == null || it.isExpired() }) {
                    val errMsg = "配对成功但未收到有效的官方中转通行证，请重试"
                    if (pairSeq.get() == myPairSeq) lastPairError = errMsg
                    onResult(RelayPairResult(ok = false, error = errMsg), null, false)
                    return@execute
                }
            }

            if (pairSeq.get() == myPairSeq) {
                lastPairError = ""
            }

            val existing = when {
                !overwriteHostId.isNullOrBlank() -> HostStore.getHost(overwriteHostId)
                else -> when (val dup = HostStore.findDuplicateForPair(parsed)) {
                    is DuplicateHostMatch.Exact -> dup.existing
                    is DuplicateHostMatch.RelayFingerprintConflict -> dup.existing
                    DuplicateHostMatch.None -> null
                }
            }
            val resolvedName = HostStore.sanitizeName(
                res.pcName.ifBlank { parsed.pcName }.ifBlank { existing?.name.orEmpty() },
                64
            ).ifBlank {
                HostStore.defaultNameFor(ConnectionMode.RELAY, "", parsed.nodeId, "", "", "")
            }

            val profile = (existing ?: HostProfile(
                id = HostStore.newHostId(),
                name = resolvedName,
                mode = ConnectionMode.RELAY
            )).copy(
                name = resolvedName,
                mode = ConnectionMode.RELAY,
                relayUrl = parsed.relayUrl,
                relayNodeId = parsed.nodeId,
                relayPcFp = parsed.pcFp,
                relayDeviceId = res.deviceId,
                relaySub = officialSub,
                lastUsedAt = System.currentTimeMillis()
            )
            val saved = if (officialSub.isNotBlank()) {
                val s = HostStore.upsertHost(profile, relayTokenUpdate = null, stateDir = stateDir)
                HostStore.clearHostSecretFile(s.id)
                s
            } else {
                HostStore.upsertHost(profile, relayTokenUpdate = effectivePairToken, stateDir = stateDir)
            }
            clearServerHealth(saved.id)
            ServerUpgradeManager.clearHost(saved.id)
            BtwSheetHelper.clearHostCache(saved.id)
            FedUiHelper.clearHostCache(saved.id)
            DiagLogStore.log("Relay", "pairing succeeded: host=${saved.id} sub=${officialSub.ifBlank { "static" }} deviceId=${res.deviceId} pc=${saved.name}")

            val shouldAutoSwitch = activeHostEpoch.get() == pairStartEpoch || getActiveHostId().isBlank()
            if (shouldAutoSwitch) {
                appHandler.post {
                    switchActiveHost(saved.id, forceRestart = true)
                    onResult(res, saved, true)
                }
            } else {
                onResult(res, saved, false)
            }
        }
    }

    private fun startTunnelForHost(host: HostProfile, epoch: Long, authKey: String) {
        if (host.mode == ConnectionMode.DIRECT) {
            stopTunnelForEpoch(epoch)
            return
        }
        if (!TsnetBridge.loaded) {
            DiagLogStore.log("Tunnel", "skip start: native library not loaded (${TsnetBridge.loadError})")
            return
        }
        tunnelExecutor.execute {
            if (activeHostEpoch.get() != epoch) return@execute
            when (host.mode) {
                ConnectionMode.RELAY -> {
                    val stateDir = getRelayStateDir().absolutePath
                    val tok = HostStore.resolveEffectiveRelayToken(host, stateDir)
                    if (host.relaySub.isNotBlank() && tok.isEmpty()) {
                        // Official host has no usable local passport: stop tunnel and surface token_expired
                        // instead of entering an infinite silent-404 reconnect loop.
                        TsnetBridge.nativeStop()
                        if (activeHostEpoch.get() == epoch) {
                            proxyAuth = ProxyAuth()
                            missingPassportEpoch = epoch
                        }
                        DiagLogStore.log("Relay", "missing local passport for official host=${host.name} sub=${host.relaySub} epoch=$epoch")
                        return@execute
                    }
                    if (missingPassportEpoch == epoch) {
                        missingPassportEpoch = 0L
                    }
                    TsnetBridge.setP2PMode(getP2PMode())
                    TsnetBridge.pushAndroidInterfaces()
                    val port = TsnetBridge.nativeStartRelay(
                        stateDir,
                        host.relayUrl,
                        host.relayNodeId,
                        host.relayPcFp,
                        tok,
                        host.relayDeviceId,
                        epoch
                    )
                    if (activeHostEpoch.get() != epoch) {
                        // Superseded while JNI was starting; stop stale tunnel cleanly.
                        if (port > 0) TsnetBridge.nativeStop()
                        return@execute
                    }
                    val localTok = if (port > 0) TsnetBridge.getLocalProxyToken() else ""
                    proxyAuth = if (port > 0 && localTok.isNotEmpty()) {
                        ProxyAuth(host.id, epoch, port, localTok)
                    } else {
                        ProxyAuth()
                    }
                    DiagLogStore.log("Relay", "nativeStartRelay epoch=$epoch host=${host.name} proxyPort=${proxyAuth.port}")
                }
                ConnectionMode.TSNET -> {
                    DiagLogStore.log("Tsnet", "starting tsnet epoch=$epoch host=${host.name} target=${host.tsTargetAddr}")
                    TsnetBridge.pushAndroidInterfaces()
                    val stateDir = getTsnetStateDir()
                    val port = TsnetBridge.nativeStart(
                        stateDir.absolutePath,
                        host.tsHostname.ifBlank { DEFAULT_HOSTNAME },
                        host.tsTargetAddr,
                        host.tsTargetHost,
                        authKey,
                        epoch
                    )
                    if (activeHostEpoch.get() != epoch) {
                        if (port > 0) TsnetBridge.nativeStop()
                        return@execute
                    }
                    val localTok = if (port > 0) TsnetBridge.getLocalProxyToken() else ""
                    proxyAuth = if (port > 0 && localTok.isNotEmpty()) {
                        ProxyAuth(host.id, epoch, port, localTok)
                    } else {
                        ProxyAuth()
                    }
                    DiagLogStore.log("Tsnet", "nativeStart epoch=$epoch host=${host.name} proxyPort=${proxyAuth.port}")
                }
                ConnectionMode.DIRECT -> Unit
            }
        }
    }

    private fun stopTunnelForEpoch(epoch: Long) {
        if (!TsnetBridge.loaded) return
        tunnelExecutor.execute {
            if (activeHostEpoch.get() != epoch) return@execute
            DiagLogStore.flushNativeLogsToDisk("before_stop")
            DiagLogStore.log("Tunnel", "stopping embedded tunnel epoch=$epoch")
            TsnetBridge.nativeStop()
            if (activeHostEpoch.get() == epoch) {
                proxyAuth = ProxyAuth()
            }
        }
    }

    /** Global Security Action: logout embedded Tailscale identity (affects all TSNET hosts). */
    fun logoutAndRestartTsnetAsync() {
        if (!TsnetBridge.loaded) return
        val epoch = activeHostEpoch.incrementAndGet()
        lastHostSwitchAtMs = System.currentTimeMillis()
        proxyAuth = ProxyAuth()
        teardownActiveSubsystems(getActiveHostId(), epoch)
        tunnelExecutor.execute {
            if (activeHostEpoch.get() != epoch) return@execute
            DiagLogStore.log("Tsnet", "global logoutAndRestartTsnet triggered epoch=$epoch")
            TsnetBridge.nativeLogout()
            val cur = HostStore.getActiveHost()
            if (cur != null && cur.mode == ConnectionMode.TSNET && cur.hasServerConfigured() && activeHostEpoch.get() == epoch) {
                TsnetBridge.pushAndroidInterfaces()
                val port = TsnetBridge.nativeStart(
                    getTsnetStateDir().absolutePath,
                    cur.tsHostname.ifBlank { DEFAULT_HOSTNAME },
                    cur.tsTargetAddr,
                    cur.tsTargetHost,
                    "",
                    epoch
                )
                if (activeHostEpoch.get() == epoch && port > 0) {
                    val tok = TsnetBridge.getLocalProxyToken()
                    proxyAuth = if (tok.isNotEmpty()) ProxyAuth(cur.id, epoch, port, tok) else ProxyAuth()
                }
            }
        }
    }

    /** Global Security Action: reset device E2EE keypair (invalidates ALL paired Relay hosts). */
    fun resetRelayIdentityAsync() {
        if (!TsnetBridge.loaded) return
        val epoch = activeHostEpoch.incrementAndGet()
        lastHostSwitchAtMs = System.currentTimeMillis()
        proxyAuth = ProxyAuth()
        pairSeq.incrementAndGet()
        isPairingInProgress = false
        HostStore.clearAllRelayDeviceIds()
        teardownActiveSubsystems(getActiveHostId(), epoch)
        tunnelExecutor.execute {
            TsnetBridge.nativeCancelPair()
            TsnetBridge.nativeResetRelayIdentity(getRelayStateDir().absolutePath)
            DiagLogStore.log("Relay", "global reset device identity completed epoch=$epoch")
        }
    }

    /** Wakes up active tunnel after sleep / network switch; runs on dedicated pokeExecutor to avoid HOL blocking. */
    fun pokeNetworkAsync() {
        if (!usesLocalTunnel() || !TsnetBridge.loaded) return
        val epoch = activeHostEpoch.get()
        if (System.currentTimeMillis() - lastHostSwitchAtMs < 2_000L) return
        if (proxyAuth.epoch != epoch || proxyAuth.port <= 0) return
        if (!pokeInFlight.compareAndSet(false, true)) return
        pokeExecutor.execute {
            try {
                if (activeHostEpoch.get() != epoch || !usesLocalTunnel()) return@execute
                DiagLogStore.log("Net", "pokeNetworkAsync mode=${getConnectionMode().prefValue} epoch=$epoch")
                TsnetBridge.pushAndroidInterfaces()
                TsnetBridge.nativeNotifyNetworkChangeEx("available")
            } finally {
                pokeInFlight.set(false)
            }
        }
    }

    /**
     * Epoch-verified tunnel status for UI/diagnostics: never leaks an old host's "running" status
     * into the newly selected host during switch windows.
     */
    fun getActiveTunnelStatus(): TsnetStatus {
        val curEpoch = activeHostEpoch.get()
        val active = getActiveHost()
        val modePref = (active?.mode ?: ConnectionMode.RELAY).prefValue
        if (active == null || active.mode == ConnectionMode.DIRECT) {
            return TsnetStatus(
                epoch = curEpoch,
                mode = modePref,
                state = "stopped",
                transportPath = "",
                p2pRttMs = 0L
            )
        }
        if (active.mode == ConnectionMode.RELAY && missingPassportEpoch == curEpoch) {
            return TsnetStatus(
                epoch = curEpoch,
                mode = "relay",
                state = "token_expired",
                relayUrl = active.relayUrl,
                nodeId = active.relayNodeId,
                transportPath = "",
                p2pRttMs = 0L,
                lastError = "本地缺少官方账号（${active.relaySub}）的中转通行证，请点击下方按钮重新登录或兑换邀请码恢复连接"
            )
        }
        if (!TsnetBridge.loaded) {
            return TsnetStatus(
                epoch = curEpoch,
                mode = modePref,
                state = "error",
                relayUrl = if (active.mode == ConnectionMode.RELAY) active.relayUrl else "",
                nodeId = if (active.mode == ConnectionMode.RELAY) active.relayNodeId else "",
                transportPath = "",
                p2pRttMs = 0L,
                lastError = TsnetBridge.loadError.ifBlank { "内置加密连接组件加载失败" }
            )
        }
        val st = TsnetBridge.getStatus()
        if (st.epoch != curEpoch || !st.mode.equals(modePref, ignoreCase = true)) {
            return TsnetStatus(
                epoch = curEpoch,
                mode = modePref,
                state = "starting",
                transportPath = "",
                p2pRttMs = 0L
            )
        }
        val snap = proxyAuth
        if (st.state == "running" && (snap.epoch != curEpoch || snap.port <= 0 || snap.hostId != active.id)) {
            return st.copy(
                state = "starting",
                proxyPort = 0,
                transportPath = "",
                p2pRttMs = 0L,
                p2pNatType = "",
                p2pStunServer = ""
            )
        }
        if (active.mode == ConnectionMode.RELAY &&
            st.nodeId.isNotBlank() &&
            !st.nodeId.equals(active.relayNodeId, ignoreCase = true)
        ) {
            return TsnetStatus(
                epoch = curEpoch,
                mode = "relay",
                state = "starting",
                transportPath = "",
                p2pRttMs = 0L,
                p2pNatType = "",
                p2pStunServer = ""
            )
        }
        val normalizedPath = st.transportPath.trim().lowercase(Locale.US)
        val isRelayRunning = active.mode == ConnectionMode.RELAY && st.state == "running"
        val safePath = when {
            isRelayRunning && (
                normalizedPath == TsnetStatus.TRANSPORT_LAN_P2P ||
                    normalizedPath == TsnetStatus.TRANSPORT_WAN_P2P ||
                    normalizedPath == TsnetStatus.TRANSPORT_RELAY
                ) -> normalizedPath
            active.mode == ConnectionMode.RELAY && normalizedPath == TsnetStatus.TRANSPORT_RELAY ->
                TsnetStatus.TRANSPORT_RELAY
            else -> ""
        }
        val isP2pActive = isRelayRunning &&
            (safePath == TsnetStatus.TRANSPORT_LAN_P2P || safePath == TsnetStatus.TRANSPORT_WAN_P2P)
        val safeP2pRtt = if (isP2pActive) {
            st.p2pRttMs.coerceAtLeast(0L)
        } else {
            0L
        }
        val safeNatType = if (isRelayRunning) st.p2pNatType.trim().lowercase(Locale.US) else ""
        val safeStunServer = if (isRelayRunning) st.p2pStunServer.trim() else ""
        val safeP2pMode = if (active.mode == ConnectionMode.RELAY) {
            st.p2pMode.trim().lowercase(Locale.US).ifEmpty { getP2PMode() }
        } else {
            ""
        }
        return if (safePath == st.transportPath &&
            safeP2pRtt == st.p2pRttMs &&
            safeNatType == st.p2pNatType &&
            safeStunServer == st.p2pStunServer &&
            safeP2pMode == st.p2pMode
        ) {
            st
        } else {
            st.copy(
                transportPath = safePath,
                p2pRttMs = safeP2pRtt,
                p2pNatType = safeNatType,
                p2pStunServer = safeStunServer,
                p2pMode = safeP2pMode
            )
        }
    }

    fun getTsnetStatus(): TsnetStatus = getActiveTunnelStatus()

    /** Strictly read-only access to the active host's local proxy token (zero write-back side effects). */
    fun getLocalProxyToken(): String {
        val snap = proxyAuth
        if (snap.epoch != activeHostEpoch.get() || snap.hostId != getActiveHostId()) return ""
        return snap.token
    }

    fun currentActiveProxyPort(): Int {
        val snap = proxyAuth
        if (snap.epoch != activeHostEpoch.get() || snap.hostId != getActiveHostId()) return 0
        return snap.port
    }

    fun resolveBaseUrl(): String {
        val host = getActiveHost() ?: return ""
        return if (host.mode != ConnectionMode.DIRECT) {
            val curEpoch = activeHostEpoch.get()
            val snap = proxyAuth
            if (snap.epoch != curEpoch || snap.hostId != host.id || snap.port <= 0 || snap.token.isEmpty()) {
                return ""
            }
            val st = TsnetBridge.getStatus()
            if (st.epoch == curEpoch && st.state == "running" && st.proxyPort == snap.port) {
                "http://127.0.0.1:${snap.port}"
            } else {
                ""
            }
        } else {
            val direct = host.directUrl.trim()
            if (isValidHttpOrHttpsUrl(direct)) direct else ""
        }
    }

    private val roleFilterBarListeners = java.util.concurrent.CopyOnWriteArraySet<(Boolean) -> Unit>()

    fun isShowRoleFilterBarEnabled(): Boolean =
        prefs.getBoolean(
            RoleFilterVisibilityLogic.PREF_KEY_SHOW_ROLE_FILTER_BAR,
            RoleFilterVisibilityLogic.DEFAULT_SHOW_ROLE_FILTER_BAR
        )

    fun setShowRoleFilterBarEnabled(enabled: Boolean) {
        prefs.edit()
            .putBoolean(RoleFilterVisibilityLogic.PREF_KEY_SHOW_ROLE_FILTER_BAR, enabled)
            .apply()
        for (listener in roleFilterBarListeners) {
            runCatching { listener(enabled) }
        }
    }

    fun addRoleFilterBarVisibilityListener(listener: (Boolean) -> Unit) {
        roleFilterBarListeners.add(listener)
    }

    fun removeRoleFilterBarVisibilityListener(listener: (Boolean) -> Unit) {
        roleFilterBarListeners.remove(listener)
    }

    fun isDynamicConversationSortEnabled(): Boolean =
        prefs.getBoolean(KEY_DYNAMIC_SORT_CONVERSATIONS, false)

    fun setDynamicConversationSortEnabled(enabled: Boolean) {
        prefs.edit().putBoolean(KEY_DYNAMIC_SORT_CONVERSATIONS, enabled).apply()
    }

    fun getStaticTabOrder(hostId: String): List<Long> {
        if (hostId.isBlank()) return emptyList()
        val raw = prefs.getString(KEY_STATIC_TAB_ORDER_PREFIX + hostId, "").orEmpty()
        if (raw.isBlank()) return emptyList()
        return raw.split(',').mapNotNull { it.trim().toLongOrNull()?.takeIf { pid -> pid > 0L } }
    }

    fun saveStaticTabOrder(hostId: String, pids: List<Long>) {
        if (hostId.isBlank()) return
        val trimmed = pids.asSequence().filter { it > 0L }.distinct().toList().takeLast(128)
        prefs.edit()
            .putString(KEY_STATIC_TAB_ORDER_PREFIX + hostId, trimmed.joinToString(","))
            .apply()
    }

    companion object {
        lateinit var instance: AgyChatApp
            private set

        const val LOCAL_TOKEN_HEADER = "X-TailTerm-Local-Token"

        fun isValidHttpOrHttpsUrl(raw: String): Boolean {
            val trimmed = raw.trim()
            if (trimmed.contains('\\') || trimmed.any { it.code <= 0x20 || it.code == 0x7F }) {
                return false
            }
            val u = runCatching { android.net.Uri.parse(trimmed) }.getOrNull() ?: return false
            val scheme = u.scheme?.lowercase(Locale.US) ?: return false
            if (scheme != "http" && scheme != "https") return false
            if (!u.userInfo.isNullOrEmpty() || u.encodedAuthority?.contains('@') == true) return false
            return !u.host.isNullOrBlank()
        }

        private fun formatHostForAuthority(host: String): String {
            val trimmed = host.trim()
            return if (trimmed.contains(':') && !trimmed.startsWith("[") && !trimmed.endsWith("]")) {
                "[$trimmed]"
            } else {
                trimmed
            }
        }

        private fun parseEndpointUri(raw: String, defaultScheme: String): android.net.Uri? {
            val trimmed = raw.trim()
            if (trimmed.isEmpty()) return null
            if (trimmed.contains('\\') || trimmed.any { it.code <= 0x20 || it.code == 0x7F }) {
                return null
            }
            val hasHttpScheme = trimmed.startsWith("http://", ignoreCase = true) ||
                trimmed.startsWith("https://", ignoreCase = true)
            val candidate = when {
                hasHttpScheme -> trimmed
                trimmed.contains("://") -> return null
                else -> {
                    val slashIdx = trimmed.indexOf('/')
                    val authorityPart = if (slashIdx >= 0) trimmed.substring(0, slashIdx) else trimmed
                    val pathPart = if (slashIdx >= 0) trimmed.substring(slashIdx) else ""
                    val colonCount = authorityPart.count { it == ':' }
                    val normalizedAuthority = if (colonCount >= 2 && !authorityPart.startsWith("[")) {
                        "[$authorityPart]"
                    } else {
                        authorityPart
                    }
                    "$defaultScheme://$normalizedAuthority$pathPart"
                }
            }
            if (!isValidHttpOrHttpsUrl(candidate)) return null
            return runCatching { android.net.Uri.parse(candidate) }.getOrNull()
        }

        private fun buildAuthorityUrl(scheme: String, host: String, port: Int): String {
            val cleanScheme = scheme.lowercase(Locale.US)
            val formattedHost = formatHostForAuthority(host)
            val isDefaultPort = (cleanScheme == "https" && port == 443) || (cleanScheme == "http" && port == 80)
            return if (port > 0 && !isDefaultPort) {
                "$cleanScheme://$formattedHost:$port"
            } else {
                "$cleanScheme://$formattedHost"
            }
        }

        /**
         * Resolves a browser-accessible base URL for the given host.
         * - RELAY always returns null (never reuses stale directUrl or exposes internal 127.0.0.1 proxy).
         * - DIRECT returns validated host.directUrl.
         * - TSNET treats tsTargetAddr/tsTargetHost as the authoritative source (falling back to
         *   directUrl only when both are blank) with requiresSystemTailscale=true.
         */
        fun resolveWebBrowserTarget(host: HostProfile?): WebBrowserTarget? {
            if (host == null) return null
            return when (host.mode) {
                ConnectionMode.RELAY -> null
                ConnectionMode.DIRECT -> {
                    val raw = host.directUrl.trim()
                    if (isValidHttpOrHttpsUrl(raw)) {
                        WebBrowserTarget(baseUrl = raw, mode = ConnectionMode.DIRECT, requiresSystemTailscale = false)
                    } else null
                }
                ConnectionMode.TSNET -> {
                    val addr = host.tsTargetAddr.trim()
                    val tsHost = host.tsTargetHost.trim()
                    val resolved = if (addr.isBlank() && tsHost.isBlank()) {
                        val direct = host.directUrl.trim()
                        if (isValidHttpOrHttpsUrl(direct)) direct else ""
                    } else {
                        val addrHadScheme = addr.startsWith("http://", ignoreCase = true) ||
                            addr.startsWith("https://", ignoreCase = true)
                        val addrUri = if (addr.isNotBlank()) parseEndpointUri(addr, "http") else null
                        val addrScheme = if (addrHadScheme) addrUri?.scheme?.lowercase(Locale.US) else null
                        val addrPort = addrUri?.port ?: -1

                        val tsHostHadScheme = tsHost.startsWith("http://", ignoreCase = true) ||
                            tsHost.startsWith("https://", ignoreCase = true)
                        val tsHostUri = if (tsHost.isNotBlank()) {
                            parseEndpointUri(tsHost, addrScheme ?: "https")
                        } else null

                        when {
                            tsHostUri != null && !tsHostUri.host.isNullOrBlank() -> {
                                val scheme = when {
                                    tsHostHadScheme -> tsHostUri.scheme!!.lowercase(Locale.US)
                                    addrScheme != null -> addrScheme
                                    else -> "https"
                                }
                                val port = when {
                                    tsHostUri.port > 0 -> tsHostUri.port
                                    addrPort > 0 -> addrPort
                                    else -> -1
                                }
                                buildAuthorityUrl(scheme, tsHostUri.host!!, port)
                            }
                            addrUri != null && !addrUri.host.isNullOrBlank() -> {
                                val scheme = addrUri.scheme!!.lowercase(Locale.US)
                                buildAuthorityUrl(scheme, addrUri.host!!, addrPort)
                            }
                            else -> ""
                        }
                    }
                    if (resolved.isNotBlank() && isValidHttpOrHttpsUrl(resolved)) {
                        WebBrowserTarget(baseUrl = resolved, mode = ConnectionMode.TSNET, requiresSystemTailscale = true)
                    } else null
                }
            }
        }

        /**
         * Safely builds a Web Chat (/) or Web Terminal (/terminal) URL using Uri.Builder
         * from a validated scheme://authority base URL.
         */
        fun buildWebSessionUrl(
            baseUrl: String,
            conversationId: String = "",
            wtPid: Long = 0L,
            terminalMode: Boolean = false
        ): String? {
            if (!isValidHttpOrHttpsUrl(baseUrl)) return null
            val parsed = runCatching { android.net.Uri.parse(baseUrl.trim()) }.getOrNull() ?: return null
            val scheme = parsed.scheme?.lowercase(Locale.US) ?: return null
            val authority = parsed.encodedAuthority?.takeIf { it.isNotBlank() && !it.contains('@') } ?: return null
            val builder = android.net.Uri.Builder()
                .scheme(scheme)
                .encodedAuthority(authority)
                .path(if (terminalMode) "/terminal" else "/")
            val cleanConv = conversationId.trim()
            if (!terminalMode && cleanConv.isNotEmpty()) {
                builder.appendQueryParameter("conv", cleanConv)
            }
            if (wtPid > 0L) {
                builder.appendQueryParameter("pid", wtPid.toString())
            }
            return builder.build().toString()
        }

        fun isPrivateCleartextHost(host: String): Boolean {
            val h = host.trim().lowercase(Locale.US).trim('[', ']')
            if (h == "localhost" || h == "127.0.0.1" || h == "::1" || h.endsWith(".local") || h.endsWith(".ts.net")) {
                return true
            }
            val parts = h.split('.')
            if (parts.size == 4) {
                val a = parts[0].toIntOrNull() ?: return false
                val b = parts[1].toIntOrNull() ?: return false
                val c = parts[2].toIntOrNull() ?: return false
                val d = parts[3].toIntOrNull() ?: return false
                if (a !in 0..255 || b !in 0..255 || c !in 0..255 || d !in 0..255) return false
                if (a == 10 || a == 127) return true
                if (a == 192 && b == 168) return true
                if (a == 172 && b in 16..31) return true
                if (a == 100 && b in 64..127) return true // Tailscale CGNAT 100.64.0.0/10
            }
            return false
        }

        const val KEY_PREFS_VER = "prefs_schema_ver"
        const val KEY_CONN_MODE = "connection_mode"
        const val KEY_USE_TSNET = "use_embedded_tsnet"
        const val KEY_TARGET_ADDR = "tsnet_target_addr"
        const val KEY_TARGET_HOST = "tsnet_target_host"
        const val KEY_DIRECT_URL = "direct_base_url"
        const val KEY_HOSTNAME = "tsnet_hostname"
        const val KEY_RELAY_URL = "relay_url"
        const val KEY_RELAY_NODE_ID = "relay_node_id"
        const val KEY_RELAY_PC_FP = "relay_pc_fp"
        const val KEY_RELAY_DEVICE_ID = "relay_device_id"
        const val KEY_RELAY_PC_NAME = "relay_pc_name"
        const val KEY_LAUNCH_CMD = "launch_command"
        const val KEY_LAUNCH_ARGS = "launch_args"
        const val KEY_LAUNCH_CWD = "launch_cwd"
        const val KEY_DYNAMIC_SORT_CONVERSATIONS = "dynamic_sort_conversations"
        const val KEY_SHOW_ROLE_FILTER_BAR = RoleFilterVisibilityLogic.PREF_KEY_SHOW_ROLE_FILTER_BAR
        const val KEY_STATIC_TAB_ORDER_PREFIX = "static_tab_order_"
        const val KEY_P2P_MODE = "p2p_mode"

        const val DEFAULT_TARGET_ADDR = ""
        const val DEFAULT_TARGET_HOST = ""
        const val DEFAULT_DIRECT_URL = ""
        const val DEFAULT_HOSTNAME = "iflyterm-android"
        const val DEFAULT_LAUNCH_CMD = "agy"
        const val DEFAULT_LAUNCH_CWD = ""
        private const val MAX_RECENT_ITEMS = 5
        private const val CACHE_PREFS_NAME = "iflyterm_local_cache_prefs"
        private const val DIR_PREVIEW_CACHE = "preview_cache"
        private const val DIR_STRUCT_CACHE = "struct_cache"
        private const val DIR_SHARED_EXPORTS = "shared_exports"
        private const val DIR_INLINE_IMAGES = "inline_images"
        private const val DIR_SOUND_PACKS = "sound_packs"
    }
}
