package io.qzz.ifly.agychat.voice

import android.app.Activity
import android.content.Context
import android.content.Intent
import android.os.Handler
import android.os.Looper
import android.widget.Toast
import androidx.appcompat.app.AppCompatActivity
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.BuildConfig
import io.qzz.ifly.agychat.ChatActivity
import io.qzz.ifly.agychat.ConnectionMode
import io.qzz.ifly.agychat.DiagLogActivity
import io.qzz.ifly.agychat.DownloadManagerActivity
import io.qzz.ifly.agychat.FedSheetHelper
import io.qzz.ifly.agychat.GlobalMoreSheetHelper
import io.qzz.ifly.agychat.MainActivity
import io.qzz.ifly.agychat.QrScanActivity
import io.qzz.ifly.agychat.RelayAccountHelper
import io.qzz.ifly.agychat.SoundSettingsSheetHelper
import io.qzz.ifly.agychat.TerminalActivity
import io.qzz.ifly.agychat.Wave3DoctorSheetHelper
import io.qzz.ifly.agychat.Wave3RoundtableSheetHelper
import io.qzz.ifly.agychat.WebLoginSheetHelper
import io.qzz.ifly.agychat.data.ChatSessionStore
import io.qzz.ifly.agychat.data.DiagLogStore
import io.qzz.ifly.agychat.data.HostStore
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import java.util.WeakHashMap

/**
 * Runtime dispatcher for server-validated `ui_action` SSE events.
 *
 * Guardrails:
 * 1. Dual flavor runtime gate (`BuildConfig.IS_VOICE_BETA && VoicePluginProvider.isSupportedInBuild()`).
 * 2. Cross-host `boundHostId` guard blocking 6 host-scoped sheets when active host changed.
 * 3. Strict `AppCompatActivity` foreground check + explicit `QrScanActivity` skip.
 * 4. Android 14/15 BAL safety: never launches activities from background/lockscreen; queues a single
 *    60s TTL slot and consumes via `decorView.post` on resume to prevent `BadTokenException`.
 * 5. All sheets flow through `GlobalMoreSheetHelper` / `MenuBackStack` (zero bare `Dialog.show()`).
 */
object VoiceUiActionRouter {

    private data class PendingUiAction(
        val action: VoiceUiAction,
        val boundHostId: String
    )

    private val mainHandler = Handler(Looper.getMainLooper())
    private val deduper = VoiceUiActionDeduper()
    private val pendingLock = Any()
    private val activityScopes = WeakHashMap<AppCompatActivity, CoroutineScope>()

    @Volatile
    private var pendingAction: PendingUiAction? = null

    private fun isVoiceBetaRuntimeSupported(): Boolean {
        return BuildConfig.IS_VOICE_BETA && VoicePluginProvider.isSupportedInBuild()
    }

    /**
     * Thread-safe entry point invoked from SSE callbacks or service layer.
     */
    fun enqueueOrDispatch(
        @Suppress("UNUSED_PARAMETER") context: Context,
        action: VoiceUiAction,
        boundHostId: String = ""
    ) {
        val nowMs = System.currentTimeMillis()
        if (!deduper.shouldAccept(action, nowMs)) {
            DiagLogStore.log(
                "VoiceUiAction",
                "ignored duplicate/expired id=${action.actionId} type=${action.type} target=${action.targetId}"
            )
            return
        }
        val effectiveBoundHostId = boundHostId.trim().ifBlank {
            VoiceSessionService.state.value.boundHostId.trim()
        }
        val entry = PendingUiAction(action = action, boundHostId = effectiveBoundHostId)
        val runOnMain = Runnable { dispatchOrDeferOnMain(entry) }
        if (Looper.myLooper() == Looper.getMainLooper()) {
            runOnMain.run()
        } else {
            mainHandler.post(runOnMain)
        }
    }

    /**
     * Called from [AgyChatApp] `onActivityResumed`. Strictly skips [QrScanActivity] and non-AppCompat
     * activities without clearing the queued action, and consumes via `decorView.post` to guarantee
     * window attachment and prevent `BadTokenException`.
     */
    fun consumePendingIfResumed(activity: Activity) {
        if (activity is QrScanActivity) return
        val act = activity as? AppCompatActivity ?: return
        if (act.isFinishing || act.isDestroyed) return

        val snap = synchronized(pendingLock) { pendingAction } ?: return
        val nowMs = System.currentTimeMillis()
        if (VoiceUiActionLogic.isExpired(snap.action, nowMs)) {
            synchronized(pendingLock) {
                if (pendingAction === snap) pendingAction = null
            }
            DiagLogStore.log("VoiceUiAction", "dropped expired pending id=${snap.action.actionId}")
            return
        }

        val decorView = act.window?.decorView ?: return
        decorView.post {
            if (act.isFinishing || act.isDestroyed) return@post
            if (act !== AgyChatApp.instance.getCurrentResumedActivity()) return@post
            val claimed = synchronized(pendingLock) {
                if (pendingAction === snap) {
                    pendingAction = null
                    snap
                } else {
                    null
                }
            } ?: return@post
            if (VoiceUiActionLogic.isExpired(claimed.action, System.currentTimeMillis())) {
                DiagLogStore.log("VoiceUiAction", "dropped expired pending on post id=${claimed.action.actionId}")
                return@post
            }
            executeOnActivity(act, claimed.action, claimed.boundHostId)
        }
    }

    fun clearPending() {
        synchronized(pendingLock) {
            pendingAction = null
        }
    }

    private fun getEligibleForegroundActivity(): AppCompatActivity? {
        val app = AgyChatApp.instance
        if (!app.isAppInForeground()) return null
        val raw = app.getCurrentResumedActivity() ?: return null
        if (raw is QrScanActivity) return null
        val act = raw as? AppCompatActivity ?: return null
        if (act.isFinishing || act.isDestroyed) return null
        return act
    }

    private fun dispatchOrDeferOnMain(entry: PendingUiAction) {
        if (VoiceUiActionLogic.isExpired(entry.action, System.currentTimeMillis())) {
            DiagLogStore.log("VoiceUiAction", "dropped expired action id=${entry.action.actionId}")
            return
        }
        val act = getEligibleForegroundActivity()
        if (act == null) {
            synchronized(pendingLock) {
                pendingAction = entry
            }
            DiagLogStore.log(
                "VoiceUiAction",
                "deferred until foreground resume id=${entry.action.actionId} type=${entry.action.type} target=${entry.action.targetId}"
            )
            return
        }
        val decorView = act.window?.decorView
        if (decorView != null) {
            decorView.post {
                if (act.isFinishing || act.isDestroyed || act !== AgyChatApp.instance.getCurrentResumedActivity()) {
                    synchronized(pendingLock) {
                        pendingAction = entry
                    }
                    getEligibleForegroundActivity()?.let { nextAct ->
                        if (nextAct !== act) {
                            consumePendingIfResumed(nextAct)
                        }
                    }
                    return@post
                }
                if (VoiceUiActionLogic.isExpired(entry.action, System.currentTimeMillis())) return@post
                executeOnActivity(act, entry.action, entry.boundHostId)
            }
        } else {
            executeOnActivity(act, entry.action, entry.boundHostId)
        }
    }

    private fun scopeFor(act: AppCompatActivity): CoroutineScope {
        activityScopes[act]?.let { return it }
        val created = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        activityScopes[act] = created
        act.lifecycle.addObserver(object : DefaultLifecycleObserver {
            override fun onDestroy(owner: LifecycleOwner) {
                activityScopes.remove(act)?.cancel()
            }
        })
        return created
    }

    private fun executeOnActivity(
        act: AppCompatActivity,
        action: VoiceUiAction,
        boundHostId: String
    ) {
        if (act.isFinishing || act.isDestroyed) return
        val app = AgyChatApp.instance
        val activeHostId = app.getActiveHostId()
        val route = VoiceUiActionLogic.classifyAndroidUiRoute(
            action = action,
            isVoiceBetaSupported = isVoiceBetaRuntimeSupported(),
            boundHostId = boundHostId,
            activeHostId = activeHostId,
            isVoiceCallRunning = VoiceSessionService.isRunning()
        )
        DiagLogStore.log(
            "VoiceUiAction",
            "dispatch id=${action.actionId} route=${route::class.java.simpleName} target=${action.targetId} host=$activeHostId bound=$boundHostId"
        )

        when (route) {
            is AndroidUiRoute.HostScopeBlocked -> {
                Toast.makeText(
                    act,
                    "当前已切换其他主机，请切回通话主机后再打开",
                    Toast.LENGTH_LONG
                ).show()
            }

            is AndroidUiRoute.Unsupported -> {
                if (route.reason == "voice_call_not_running") {
                    Toast.makeText(act, "当前不在语音通话中，无法切换音频路由", Toast.LENGTH_SHORT).show()
                }
            }

            is AndroidUiRoute.GlobalSheet -> executeGlobalSheet(act, route)

            is AndroidUiRoute.MainActivityPanel -> executeMainActivityPanel(act, route)

            is AndroidUiRoute.GlobalActivity -> executeGlobalActivity(act, route)

            is AndroidUiRoute.VoicePluginSettings -> executeVoicePluginSettings(act, route)

            AndroidUiRoute.VoiceAudioRoute -> executeVoiceAudioRoute(act)

            is AndroidUiRoute.SessionPanel -> executeSessionPanel(act, route)

            is AndroidUiRoute.OpenChatSession -> executeOpenChatSession(act, route)

            is AndroidUiRoute.OpenTerminalSession -> executeOpenTerminalSession(act, route)
        }
    }

    private fun executeGlobalSheet(act: AppCompatActivity, route: AndroidUiRoute.GlobalSheet) {
        GlobalMoreSheetHelper.dismissAllMenuSheets(act)
        val scope = scopeFor(act)
        when (route.targetId) {
            VoiceUiActionLogic.TARGET_APPEARANCE_THEME -> {
                GlobalMoreSheetHelper.show(
                    context = act,
                    scope = scope,
                    pageSubtitle = "全局设置",
                    pageGroups = emptyList(),
                    collapseSystemSettings = false,
                    isRoot = true
                )
            }
            VoiceUiActionLogic.TARGET_SOUND_SETTINGS -> {
                SoundSettingsSheetHelper.show(act, scope)
            }
            VoiceUiActionLogic.TARGET_P2P_STRATEGY -> {
                GlobalMoreSheetHelper.showP2PModeSheet(act)
            }
            VoiceUiActionLogic.TARGET_AUTO_RETRY -> {
                GlobalMoreSheetHelper.showAutoRetrySettingsSheet(act, scope)
            }
            VoiceUiActionLogic.TARGET_RELAY_QUOTA -> {
                RelayAccountHelper.showRelayQuotaManagementDialog(act)
            }
            VoiceUiActionLogic.TARGET_WEB_SESSIONS -> {
                val host = HostStore.getHost(route.targetHostId)
                if (host == null || host.mode != ConnectionMode.RELAY || !host.hasRelayConfigured()) {
                    Toast.makeText(act, "当前主机未配置公网加密中转，无法管理网页会话", Toast.LENGTH_SHORT).show()
                    return
                }
                WebLoginSheetHelper.showWebSessionsSheet(act, host, onSessionsChanged = null)
            }
            VoiceUiActionLogic.TARGET_FEDERATION_HUB -> {
                FedSheetHelper.showFedHubSheet(act, scope, initialTab = route.initialTab)
            }
            VoiceUiActionLogic.TARGET_FEDERATION_AUDIT -> {
                FedSheetHelper.showFedHubSheet(act, scope, initialTab = 1)
            }
            VoiceUiActionLogic.TARGET_ROUNDTABLE_HUB -> {
                val activeTabs = ChatSessionStore.getCachedConversations(route.targetHostId)?.tabs.orEmpty()
                Wave3RoundtableSheetHelper.showRoundtableHubSheet(act, scope, activeTabs)
            }
            VoiceUiActionLogic.TARGET_DOCTOR_HEALTH -> {
                Wave3DoctorSheetHelper.show(act, scope, initialRefresh = true)
            }
            VoiceUiActionLogic.TARGET_BETA_CHANNEL -> {
                GlobalMoreSheetHelper.showExperimentalFeaturesSheet(act, scope)
            }
            VoiceUiActionLogic.TARGET_ABOUT_UPGRADE -> {
                GlobalMoreSheetHelper.showAboutSheet(act, scope)
            }
        }
    }

    private fun executeMainActivityPanel(act: AppCompatActivity, route: AndroidUiRoute.MainActivityPanel) {
        if (act is MainActivity) {
            act.openVoiceRequestedMainPanel(route.targetId)
            return
        }
        GlobalMoreSheetHelper.dismissAllMenuSheets(act)
        val intent = Intent(act, MainActivity::class.java).apply {
            addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP)
            putExtra(MainActivity.EXTRA_ROUTE_MAIN_PANEL, route.targetId)
        }
        runCatching { act.startActivity(intent) }
            .onFailure { DiagLogStore.log("VoiceUiAction", "start MainActivity panel failed: ${it.message}") }
    }

    private fun executeGlobalActivity(act: AppCompatActivity, route: AndroidUiRoute.GlobalActivity) {
        GlobalMoreSheetHelper.dismissAllMenuSheets(act)
        when (route.targetId) {
            VoiceUiActionLogic.TARGET_DIAG_LOGS -> {
                if (act is DiagLogActivity) return
                runCatching { act.startActivity(Intent(act, DiagLogActivity::class.java)) }
                    .onFailure { DiagLogStore.log("VoiceUiAction", "start DiagLogActivity failed: ${it.message}") }
            }
            VoiceUiActionLogic.TARGET_DOWNLOADS -> {
                if (act is DownloadManagerActivity) return
                val intent = Intent(act, DownloadManagerActivity::class.java).apply {
                    addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP)
                }
                runCatching { act.startActivity(intent) }
                    .onFailure { DiagLogStore.log("VoiceUiAction", "start DownloadManagerActivity failed: ${it.message}") }
            }
        }
    }

    private fun executeVoicePluginSettings(
        act: AppCompatActivity,
        route: AndroidUiRoute.VoicePluginSettings
    ) {
        if (!isVoiceBetaRuntimeSupported()) return
        GlobalMoreSheetHelper.dismissAllMenuSheets(act)
        val intent = Intent(act, VoicePluginSettingsActivity::class.java).apply {
            addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP)
            if (route.section.isNotBlank()) {
                putExtra(VoicePluginSettingsActivity.EXTRA_FOCUS_SECTION, route.section)
            }
        }
        runCatching { act.startActivity(intent) }
            .onFailure { DiagLogStore.log("VoiceUiAction", "start VoicePluginSettingsActivity failed: ${it.message}") }
    }

    private fun executeVoiceAudioRoute(act: AppCompatActivity) {
        if (!isVoiceBetaRuntimeSupported() || !VoiceSessionService.isRunning()) return
        GlobalMoreSheetHelper.dismissAllMenuSheets(act)
        VoiceAudioRouteSheet.show(act, scrollToBargeIn = false)
    }

    private fun executeOpenTerminalSession(
        act: AppCompatActivity,
        route: AndroidUiRoute.OpenTerminalSession
    ) {
        GlobalMoreSheetHelper.dismissAllMenuSheets(act)
        val intent = Intent(act, TerminalActivity::class.java).apply {
            putExtra(TerminalActivity.EXTRA_HOST_ID, route.targetHostId)
            putExtra(TerminalActivity.EXTRA_WT_PID, route.wtPid)
            putExtra(TerminalActivity.EXTRA_TITLE, route.title.ifBlank { "原始终端视图" })
        }
        runCatching { act.startActivity(intent) }
            .onFailure { DiagLogStore.log("VoiceUiAction", "start TerminalActivity failed: ${it.message}") }
    }

    private fun executeOpenChatSession(
        act: AppCompatActivity,
        route: AndroidUiRoute.OpenChatSession
    ) {
        if (act is ChatActivity && act.isVoiceCallTargetChat(route.targetHostId, route.wtPid, route.conversationId)) {
            return
        }
        GlobalMoreSheetHelper.dismissAllMenuSheets(act)
        val intent = Intent(act, MainActivity::class.java).apply {
            addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP)
            putExtra(MainActivity.EXTRA_ROUTE_HOST_ID, route.targetHostId)
            putExtra(MainActivity.EXTRA_ROUTE_CONV_ID, route.conversationId)
            putExtra(MainActivity.EXTRA_ROUTE_WT_PID, route.wtPid)
            putExtra(MainActivity.EXTRA_ROUTE_TITLE, route.title)
            putExtra(MainActivity.EXTRA_ROUTE_CWD, route.cwd)
        }
        runCatching { act.startActivity(intent) }
            .onFailure { DiagLogStore.log("VoiceUiAction", "route ChatActivity failed: ${it.message}") }
    }

    private fun executeSessionPanel(
        act: AppCompatActivity,
        route: AndroidUiRoute.SessionPanel
    ) {
        val st = VoiceSessionService.state.value
        val effWtPid = if (route.wtPid > 0L) route.wtPid else st.focusWtPid
        val effConvId = route.conversationId.ifBlank { st.focusConvId }
        val effTitle = route.title.ifBlank { st.focusTitle }
        val effHostId = route.targetHostId.ifBlank { st.boundHostId }

        if (act is ChatActivity) {
            val matchesCurrent = (effWtPid <= 0L && effConvId.isBlank()) ||
                act.isVoiceCallTargetChat(effHostId, effWtPid, effConvId)
            if (matchesCurrent) {
                act.openVoiceRequestedPanel(route.targetId)
                return
            }
        }

        if (effWtPid <= 0L && effConvId.isBlank()) {
            Toast.makeText(act, "请先打开一个会话后再操作该面板", Toast.LENGTH_SHORT).show()
            return
        }

        GlobalMoreSheetHelper.dismissAllMenuSheets(act)
        val intent = Intent(act, MainActivity::class.java).apply {
            addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP)
            putExtra(MainActivity.EXTRA_ROUTE_HOST_ID, effHostId)
            putExtra(MainActivity.EXTRA_ROUTE_CONV_ID, effConvId)
            putExtra(MainActivity.EXTRA_ROUTE_WT_PID, effWtPid)
            putExtra(MainActivity.EXTRA_ROUTE_TITLE, effTitle)
            putExtra(MainActivity.EXTRA_ROUTE_CWD, route.cwd)
            putExtra(MainActivity.EXTRA_ROUTE_SESSION_PANEL, route.targetId)
        }
        runCatching { act.startActivity(intent) }
            .onFailure { DiagLogStore.log("VoiceUiAction", "route session panel failed: ${it.message}") }
    }
}
