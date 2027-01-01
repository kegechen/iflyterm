package io.qzz.ifly.agychat.data

import android.Manifest
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.BuildConfig
import io.qzz.ifly.agychat.MainActivity
import io.qzz.ifly.agychat.R
import io.qzz.ifly.agychat.voice.VoiceSessionService
import java.util.concurrent.ConcurrentHashMap

/**
 * Local Android notification engine for session state transitions, strictly namespaced by hostId
 * so different hosts sharing the same PID never collide or misroute taps.
 */
object SessionNotifier {
    private const val CHANNEL_ID = "iflyterm_session_events"
    private const val DEDUP_WINDOW_MS = 25_000L

    private data class PolledTabState(
        val convId: String,
        val runState: String
    )

    private val pollLock = Any()
    private var currentPollHostId: String = ""
    private var currentPollEpoch: Long = 0L
    private var pollSeeded: Boolean = false
    private val lastPolledState = HashMap<String, PolledTabState>() // "$hostId:$wtPid" -> state

    @Volatile
    private var activeHostId: String = ""

    @Volatile
    private var activeConvId: String = ""

    @Volatile
    private var activeWtPid: Long = 0L

    private val recentNotified = ConcurrentHashMap<String, Long>()

    private val activeChatLock = Any()

    fun setActiveChat(hostId: String, conversationId: String, wtPid: Long) {
        synchronized(activeChatLock) {
            activeHostId = hostId
            activeConvId = conversationId
            activeWtPid = wtPid
        }
    }

    fun clearActiveChat(hostId: String? = null, conversationId: String? = null, wtPid: Long? = null) {
        synchronized(activeChatLock) {
            if (hostId != null && activeHostId != hostId) return
            if (conversationId != null && activeConvId != conversationId) return
            if (wtPid != null && activeWtPid != wtPid) return
            activeHostId = ""
            activeConvId = ""
            activeWtPid = 0L
        }
    }

    fun onHostSwitched(newHostId: String, newEpoch: Long) {
        synchronized(pollLock) {
            currentPollHostId = newHostId
            currentPollEpoch = newEpoch
            pollSeeded = false
            lastPolledState.clear()
        }
    }

    fun ensureChannel(context: Context) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val nm = context.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
            if (nm.getNotificationChannel(CHANNEL_ID) != null) return
            val ch = NotificationChannel(
                CHANNEL_ID,
                "会话状态提醒",
                NotificationManager.IMPORTANCE_HIGH
            ).apply {
                description = "终端 AI 任务完成、等待确认审核或执行出错时推送通知"
                enableVibration(true)
            }
            nm.createNotificationChannel(ch)
        }
    }

    /** Keeps tab-poll baseline synchronized with live Chat WS updates so returning to MainActivity never replays sounds. */
    fun syncStateFromWs(hostId: String, wtPid: Long, conversationId: String, runState: String) {
        if (hostId.isBlank() || wtPid <= 0L) return
        val cur = runState.ifBlank { "idle" }
        synchronized(pollLock) {
            if (hostId != currentPollHostId) return
            lastPolledState["$hostId:$wtPid"] = PolledTabState(conversationId.trim(), cur)
        }
    }

    fun onTabsPolled(context: Context, hostId: String, epoch: Long, tabs: List<AgyTabSummary>) {
        val toNotify = mutableListOf<Pair<String, AgyTabSummary>>()
        val toSound = mutableListOf<Pair<String, AgyTabSummary>>()
        synchronized(pollLock) {
            if (hostId != currentPollHostId || epoch != currentPollEpoch) return
            val liveKeys = HashSet<String>(tabs.size)
            for (t in tabs) {
                if (!SessionStateHelper.isFiveStateTab(t.hasAgy, t.runState)) continue
                val key = "$hostId:${t.wtPid}"
                liveKeys.add(key)
                val cur = t.runState.ifBlank { "idle" }
                val conv = t.conversationId.trim()
                val prev = lastPolledState.put(key, PolledTabState(conv, cur))
                if (!pollSeeded || prev == null) continue
                // If the same terminal tab switched to a different conversation (/clear or /resume), update baseline only.
                if (prev.convId.isNotBlank() && conv.isNotBlank() && prev.convId != conv) continue
                if (prev.runState == cur) continue
                // Strictly silence "waiting" transitions (entering or exiting waiting must never disturb).
                if (cur == SessionStateHelper.STATE_WAITING) continue
                if (prev.runState == SessionStateHelper.STATE_WAITING &&
                    (cur == SessionStateHelper.STATE_IDLE || cur == SessionStateHelper.STATE_RUNNING)
                ) {
                    continue
                }
                val ev = when {
                    cur == SessionStateHelper.STATE_NEEDS_REVIEW -> "needs_review"
                    cur == SessionStateHelper.STATE_ERROR -> "error"
                    prev.runState == SessionStateHelper.STATE_RUNNING && cur == SessionStateHelper.STATE_IDLE -> "completed"
                    else -> ""
                }
                if (ev.isNotEmpty()) {
                    toNotify.add(ev to t)
                }
                val soundCat = when {
                    cur == SessionStateHelper.STATE_NEEDS_REVIEW -> SoundEffectManager.CAT_INPUT_REQUIRED
                    cur == SessionStateHelper.STATE_ERROR -> SoundEffectManager.CAT_ERROR
                    prev.runState == SessionStateHelper.STATE_RUNNING && cur == SessionStateHelper.STATE_IDLE -> SoundEffectManager.CAT_COMPLETE
                    prev.runState != SessionStateHelper.STATE_RUNNING && cur == SessionStateHelper.STATE_RUNNING -> SoundEffectManager.CAT_ACKNOWLEDGE
                    else -> ""
                }
                if (soundCat.isNotEmpty()) {
                    toSound.add(soundCat to t)
                }
            }
            lastPolledState.keys.removeAll { it !in liveKeys }
            pollSeeded = true
        }
        for ((soundCat, t) in toSound) {
            val sKey = if (t.conversationId.isNotBlank()) "conv:${t.conversationId}" else "pid:${t.wtPid}"
            SoundEffectManager.onSessionEvent(context, hostId, sKey, soundCat)
        }
        val hostName = HostStore.getHost(hostId)?.name.orEmpty()
        for ((ev, t) in toNotify) {
            notifyEvent(
                context = context,
                hostId = hostId,
                hostName = hostName,
                event = ev,
                wtPid = t.wtPid,
                conversationId = t.conversationId,
                title = t.title,
                preview = t.preview,
                cwd = t.cwd,
                stateReason = t.stateReason
            )
        }
    }

    fun notifyEvent(
        context: Context,
        hostId: String,
        hostName: String = "",
        event: String,
        wtPid: Long,
        conversationId: String,
        title: String,
        preview: String,
        cwd: String,
        stateReason: String = ""
    ) {
        if (event == SessionStateHelper.STATE_WAITING) return
        val appCtx = context.applicationContext
        val resolvedHostId = hostId.ifBlank { AgyChatApp.instance.getActiveHostId() }
        val resolvedHostName = hostName.ifBlank { HostStore.getHost(resolvedHostId)?.name.orEmpty() }

        // Trigger mobile sound effect for server-pushed session_event (covers background & non-active tabs;
        // deduplicated in SoundEffectManager against live WS & tab polling).
        val pushedSoundCat = when (event) {
            "needs_review" -> SoundEffectManager.CAT_INPUT_REQUIRED
            "error" -> SoundEffectManager.CAT_ERROR
            "completed" -> SoundEffectManager.CAT_COMPLETE
            else -> ""
        }
        if (pushedSoundCat.isNotEmpty()) {
            val sKey = if (conversationId.isNotBlank()) "conv:$conversationId" else "pid:$wtPid"
            SoundEffectManager.onSessionEvent(appCtx, resolvedHostId, sKey, pushedSoundCat)
        }

        // Proactively announce bound session milestones over downlink TTS even when uplink mic is muted.
        if (BuildConfig.IS_VOICE_BETA && VoiceSessionService.isRunning()) {
            VoiceSessionService.announceBoundSessionEvent(
                context = appCtx,
                hostId = resolvedHostId,
                wtPid = wtPid,
                conversationId = conversationId,
                event = event,
                title = title,
                stateReason = stateReason
            )
        }

        // Suppress notification ONLY if user is actively viewing this exact (hostId, session).
        val viewingSame = synchronized(activeChatLock) {
            resolvedHostId == activeHostId && (
                (conversationId.isNotBlank() && conversationId == activeConvId) ||
                    (wtPid > 0L && wtPid == activeWtPid)
                )
        }
        if (viewingSame) return

        val dedupKey = "$resolvedHostId:$wtPid:$conversationId:$event"
        val now = System.currentTimeMillis()
        if (recentNotified.size > 64) {
            recentNotified.entries.removeIf { now - it.value > DEDUP_WINDOW_MS }
        }
        val prevAt = recentNotified[dedupKey]
        if (prevAt != null && now - prevAt < DEDUP_WINDOW_MS) return
        recentNotified[dedupKey] = now

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            val granted = ContextCompat.checkSelfPermission(
                appCtx,
                Manifest.permission.POST_NOTIFICATIONS
            ) == PackageManager.PERMISSION_GRANTED
            if (!granted) return
        }

        ensureChannel(appCtx)

        val cleanTitle = title.trim().ifBlank { "终端会话 #$wtPid" }
        val cleanReason = stateReason.trim()
        val betaPrefix = if (io.qzz.ifly.agychat.BuildConfig.IS_VOICE_BETA) "[Beta] " else ""
        val hostPrefix = betaPrefix + if (resolvedHostName.isNotBlank()) "[$resolvedHostName] " else ""
        val (notifTitle, fallbackBody) = when (event) {
            "needs_review" -> {
                val head = if (cleanReason.isNotEmpty()) "待处理 · $cleanReason" else "待处理"
                val fb = if (cleanReason.isNotEmpty()) {
                    "「$cleanTitle」正在等待处理（$cleanReason），点击前往"
                } else {
                    "会话正在等待你的确认或选择，点击前往处理"
                }
                "${hostPrefix}$head · $cleanTitle" to fb
            }
            "error" -> {
                val head = if (cleanReason.isNotEmpty()) "⚠ 出错 · $cleanReason" else "⚠ 出错"
                val fb = if (cleanReason.isNotEmpty()) {
                    "「$cleanTitle」遇到异常（$cleanReason），点击查看详情"
                } else {
                    "会话执行遇到错误，点击查看详情"
                }
                "${hostPrefix}$head · $cleanTitle" to fb
            }
            "completed" -> "${hostPrefix}✅ 任务完成 · $cleanTitle" to "AI 已完成本轮处理，点击查看结果"
            else -> return
        }
        val body = preview.trim().ifBlank { fallbackBody }

        // Route through MainActivity so tapping a notification from a non-active host switches hosts first.
        val openIntent = Intent(appCtx, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP
            putExtra(MainActivity.EXTRA_ROUTE_HOST_ID, resolvedHostId)
            putExtra(MainActivity.EXTRA_ROUTE_CONV_ID, conversationId)
            putExtra(MainActivity.EXTRA_ROUTE_WT_PID, wtPid)
            putExtra(MainActivity.EXTRA_ROUTE_TITLE, cleanTitle)
            putExtra(MainActivity.EXTRA_ROUTE_CWD, cwd)
            if (event == "needs_review") {
                putExtra(MainActivity.EXTRA_ROUTE_FOCUS_REVIEW, true)
            }
        }
        val hostHash = resolvedHostId.hashCode()
        val baseId = if (wtPid > 0L) (wtPid and 0x7FFF).toInt() else (conversationId.hashCode() and 0x7FFF)
        val reqCode = ((hostHash * 31) + baseId) * 31 + event.hashCode()
        val pi = PendingIntent.getActivity(
            appCtx,
            reqCode,
            openIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        val notif = NotificationCompat.Builder(appCtx, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_terminal)
            .setContentTitle(notifTitle)
            .setContentText(body)
            .setStyle(NotificationCompat.BigTextStyle().bigText(body))
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setAutoCancel(true)
            .setContentIntent(pi)
            .build()

        runCatching {
            val notifId = 1001 + (((hostHash * 31) + baseId) and 0x7FFFFFFF) % 20000
            NotificationManagerCompat.from(appCtx).notify(notifId, notif)
        }
    }
}
