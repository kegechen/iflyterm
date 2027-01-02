package io.qzz.ifly.agychat.data

import android.content.Context
import android.os.Handler
import android.os.Looper
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.HostTag
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import org.json.JSONObject
import java.util.concurrent.Executors

/**
 * Background diagnostic & real-time session-event WebSocket (/ws/diag/agent).
 * Strictly scoped by (boundHostId, boundEpoch, wsGen) so host switches never leak reports or events.
 */
object DiagSyncAgent {
    private val mainHandler = Handler(Looper.getMainLooper())
    private val worker = Executors.newSingleThreadExecutor { r ->
        Thread(r, "tailterm-diag-agent").apply { isDaemon = true }
    }

    private val stateLock = Any()
    private var ws: WebSocket? = null
    private var wsGen: Long = 0L
    private var boundHostId: String = ""
    private var boundEpoch: Long = 0L
    private var connected: Boolean = false
    private var connecting: Boolean = false
    @Volatile
    private var backgroundPaused: Boolean = false

    @Volatile
    private var lastAutoSyncAt: Long = 0L

    private var retryDelayMs: Long = 5_000L
    private var reconnectRunnable: Runnable? = null

    fun setBackgroundPaused(paused: Boolean) {
        backgroundPaused = paused
        if (paused) {
            cancelRetry()
            val old: WebSocket?
            synchronized(stateLock) {
                wsGen++
                old = ws
                ws = null
                connecting = false
                connected = false
            }
            old?.close(1000, "background_sleep")
        } else {
            val ctx = runCatching { AgyChatApp.instance }.getOrNull() ?: return
            if (ctx.resolveBaseUrl().isNotBlank()) {
                ensureConnected(ctx, "foreground_resume")
            }
        }
    }

    fun onHostSwitched(newHostId: String, newEpoch: Long) {
        cancelRetry()
        val old: WebSocket?
        synchronized(stateLock) {
            wsGen++
            boundHostId = newHostId
            boundEpoch = newEpoch
            old = ws
            ws = null
            connecting = false
            connected = false
            retryDelayMs = 5_000L
        }
        old?.close(1000, "host_switched")
    }

    fun reset() {
        val app = runCatching { AgyChatApp.instance }.getOrNull()
        onHostSwitched(app?.getActiveHostId().orEmpty(), app?.currentHostEpoch() ?: 0L)
    }

    /**
     * Sends a privacy-safe voice E2E performance record over the existing live /ws/diag/agent channel.
     * Returns false when not connected to the target host so caller can fall back to HTTP POST.
     */
    fun sendVoicePerfReport(perfPayload: JSONObject, hostTag: HostTag): Boolean {
        val targetWs = synchronized(stateLock) {
            if (connected && ws != null && boundHostId == hostTag.hostId && boundEpoch == hostTag.epoch) {
                ws
            } else {
                null
            }
        } ?: return false
        val frame = JSONObject().apply {
            put("type", "voice_perf")
            put("device", DiagLogStore.getDeviceLabel())
            put("perf", perfPayload)
        }
        return runCatching { targetWs.send(frame.toString()) }.getOrDefault(false)
    }

    fun ensureConnected(context: Context, reason: String = "reachable") {
        if (backgroundPaused) return
        val appCtx = context.applicationContext
        val app = AgyChatApp.instance
        val base = app.resolveBaseUrl()
        if (base.isBlank()) return

        val myHostId = app.getActiveHostId()
        val myEpoch = app.currentHostEpoch()
        val myGen: Long
        synchronized(stateLock) {
            val curWs = ws
            if (connected && curWs != null && boundHostId == myHostId && boundEpoch == myEpoch) {
                if (DiagLogStore.hasPendingOfflineErrorsFor(myHostId)) {
                    pushReportAsync(appCtx, curWs, myHostId, myEpoch, wsGen, "offline_recovery:$reason")
                }
                return
            }
            if (connecting && boundHostId == myHostId && boundEpoch == myEpoch) return
            connecting = true
            boundHostId = myHostId
            boundEpoch = myEpoch
            wsGen++
            myGen = wsGen
        }

        cancelRetry()
        val device = DiagLogStore.getDeviceLabel()
        val version = DiagLogStore.getVersionLabel(appCtx)

        try {
            val socket = app.api.openDiagWebSocket(
                device = device,
                version = version,
                hostTag = HostTag(myHostId, myEpoch),
                listener = object : WebSocketListener() {
                    override fun onOpen(webSocket: WebSocket, response: Response) {
                        val valid = synchronized(stateLock) {
                            if (wsGen != myGen || boundEpoch != myEpoch || boundHostId != myHostId || backgroundPaused || app.currentHostEpoch() != myEpoch) {
                                false
                            } else {
                                ws = webSocket
                                connecting = false
                                connected = true
                                retryDelayMs = 5_000L
                                true
                            }
                        }
                        if (!valid) {
                            webSocket.close(1000, "superseded")
                            return
                        }
                        DiagLogStore.log("DiagAgent", "实时诊断通道已连接 host=${app.getActiveHostName()} ($reason)")
                        val now = System.currentTimeMillis()
                        if (DiagLogStore.hasPendingOfflineErrorsFor(myHostId) || now - lastAutoSyncAt >= 45_000L) {
                            pushReportAsync(appCtx, webSocket, myHostId, myEpoch, myGen, "auto_connect:$reason")
                        }
                    }

                    override fun onMessage(webSocket: WebSocket, text: String) {
                        handleServerCommand(appCtx, webSocket, myHostId, myEpoch, myGen, text)
                    }

                    override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                        val shouldRetry = synchronized(stateLock) {
                            if (wsGen != myGen || boundEpoch != myEpoch) return@synchronized false
                            ws = null
                            connecting = false
                            connected = false
                            !backgroundPaused && app.currentHostEpoch() == myEpoch
                        }
                        if (shouldRetry) scheduleReconnect(appCtx, myHostId, myEpoch)
                    }

                    override fun onClosed(webSocket: WebSocket, code: Int, reasonText: String) {
                        val shouldRetry = synchronized(stateLock) {
                            if (wsGen != myGen || boundEpoch != myEpoch) return@synchronized false
                            ws = null
                            connecting = false
                            connected = false
                            !backgroundPaused &&
                                reasonText != "background_sleep" &&
                                reasonText != "host_switched" &&
                                app.currentHostEpoch() == myEpoch
                        }
                        if (shouldRetry) scheduleReconnect(appCtx, myHostId, myEpoch)
                    }
                }
            )
            synchronized(stateLock) {
                if (wsGen == myGen && boundEpoch == myEpoch && !backgroundPaused) {
                    ws = socket
                } else {
                    socket.close(1000, "superseded")
                }
            }
        } catch (_: Throwable) {
            synchronized(stateLock) {
                if (wsGen == myGen) {
                    connecting = false
                    connected = false
                }
            }
            if (!backgroundPaused && app.currentHostEpoch() == myEpoch) {
                scheduleReconnect(appCtx, myHostId, myEpoch)
            }
        }
    }

    private fun isStillValid(hostId: String, epoch: Long, gen: Long): Boolean {
        val app = AgyChatApp.instance
        if (app.currentHostEpoch() != epoch || app.getActiveHostId() != hostId) return false
        return synchronized(stateLock) {
            wsGen == gen && boundEpoch == epoch && boundHostId == hostId
        }
    }

    private fun pushReportAsync(
        appCtx: Context,
        target: WebSocket?,
        hostId: String,
        epoch: Long,
        gen: Long,
        reason: String
    ) {
        if (target == null) return
        worker.execute {
            runCatching {
                if (!isStillValid(hostId, epoch, gen)) return@runCatching
                val report = DiagLogStore.buildFullReport(appCtx)
                val payload = JSONObject().apply {
                    put("type", "report")
                    put("device", DiagLogStore.getDeviceLabel())
                    put("version", DiagLogStore.getVersionLabel(appCtx))
                    put("reason", reason)
                    put("report", report)
                }
                if (isStillValid(hostId, epoch, gen) && target.send(payload.toString())) {
                    lastAutoSyncAt = System.currentTimeMillis()
                    DiagLogStore.markOfflineErrorsSynced(hostId)
                }
            }
        }
    }

    private fun handleServerCommand(
        appCtx: Context,
        target: WebSocket,
        hostId: String,
        epoch: Long,
        gen: Long,
        raw: String
    ) {
        worker.execute {
            runCatching {
                if (!isStillValid(hostId, epoch, gen)) return@runCatching
                val obj = JSONObject(raw)
                val msgType = obj.optString("type")
                if (msgType == "session_event") {
                    SessionNotifier.notifyEvent(
                        context = appCtx,
                        hostId = hostId,
                        event = obj.optString("event", ""),
                        wtPid = obj.optLong("wt_pid", 0L),
                        conversationId = obj.optString("conversation_id", ""),
                        title = obj.optString("title", ""),
                        preview = obj.optString("preview", ""),
                        cwd = obj.optString("cwd", ""),
                        stateReason = obj.optString("state_reason", "")
                    )
                    return@runCatching
                }
                if (msgType == "roundtable_updated") {
                    if (!isStillValid(hostId, epoch, gen)) return@runCatching
                    val ev = AgyJsonParser.parseRoundtableUpdateEventFromJson(raw) ?: return@runCatching
                    mainHandler.post {
                        if (isStillValid(hostId, epoch, gen)) {
                            ChatSessionStore.syncRoundtableUpdateAcrossCaches(hostId, ev)
                            io.qzz.ifly.agychat.RoundtableV2Logic.dispatchEvent(hostId, ev)
                        }
                    }
                    return@runCatching
                }
                if (msgType != "pull") return@runCatching
                val reqId = obj.optString("req_id")
                val action = obj.optString("action", "snapshot")
                val reply = JSONObject().apply {
                    put("type", "reply")
                    put("req_id", reqId)
                    put("device", DiagLogStore.getDeviceLabel())
                    put("version", DiagLogStore.getVersionLabel(appCtx))
                }
                if (action == "clear") {
                    DiagLogStore.clear()
                    reply.put("report", "安卓端诊断日志已清空")
                } else {
                    val report = DiagLogStore.buildFullReport(appCtx)
                    reply.put("report", report)
                    DiagLogStore.markOfflineErrorsSynced(hostId)
                    lastAutoSyncAt = System.currentTimeMillis()
                }
                if (isStillValid(hostId, epoch, gen)) {
                    target.send(reply.toString())
                }
            }
        }
    }

    private fun cancelRetry() {
        val old = synchronized(stateLock) {
            val prev = reconnectRunnable
            reconnectRunnable = null
            prev
        }
        old?.let { mainHandler.removeCallbacks(it) }
    }

    private fun scheduleReconnect(appCtx: Context, hostId: String, epoch: Long) {
        val delay: Long
        val r: Runnable
        val old: Runnable?
        synchronized(stateLock) {
            if (boundHostId != hostId || boundEpoch != epoch) return
            old = reconnectRunnable
            delay = retryDelayMs
            retryDelayMs = (retryDelayMs * 2).coerceAtMost(30_000L)
            r = Runnable {
                val app = AgyChatApp.instance
                if (app.currentHostEpoch() == epoch && app.getActiveHostId() == hostId && app.resolveBaseUrl().isNotBlank()) {
                    ensureConnected(appCtx, "retry")
                }
            }
            reconnectRunnable = r
        }
        old?.let { mainHandler.removeCallbacks(it) }
        mainHandler.postDelayed(r, delay)
    }
}
