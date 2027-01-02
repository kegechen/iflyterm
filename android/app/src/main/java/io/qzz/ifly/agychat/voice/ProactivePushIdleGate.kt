package io.qzz.ifly.agychat.voice

import io.qzz.ifly.agychat.data.VoiceMainReplyEvent
import java.util.Locale

/**
 * Pure-JVM authoritative state machine and hard gate for proactive main-session voice pushes.
 *
 * Enforces:
 * - Level 1 (zero exemptions, including `direct_main_reply`): system readiness + transient
 *   activity mutual exclusion (fail-closed).
 * - Level 2: continuous two-party dialog idle gate (default 30s, dynamically overridable via
 *   personalized rules) + 2s breathing gap between consecutive proactive pushes.
 * - Coalescing queue keyed by `(wtPid, convId, source)` with max size 6 and monotonic 5m TTL.
 * - Fallback announcement eviction on real `main_session` arrival and SSE reconnect deduplication.
 * - Zero Android runtime dependencies so all 11 scenarios run cleanly in pure-JVM unit tests.
 */
class ProactivePushIdleGate(
    private val nowMs: () -> Long = { System.nanoTime() / 1_000_000L },
    initialIdleGateMs: Long = DEFAULT_PROACTIVE_IDLE_GATE_MS,
    initialProactivePushEnabled: Boolean = true
) {

    enum class GatePhase {
        IDLE,
        INITIALIZING,
        LISTENING,
        BUFFERING_SEND,
        THINKING,
        SPEAKING,
        HANGING_UP,
        PAUSED,
        ERROR
    }

    enum class ActiveSpeechOrigin {
        NONE,
        DIALOG_TURN,
        GREETING,
        PROACTIVE_PUSH,
        SYSTEM_REMINDER
    }

    data class DialogActivitySnapshot(
        val running: Boolean,
        val stopping: Boolean,
        val hangingUp: Boolean,
        val audioFocusLost: Boolean,
        val pushBroadcastInFlight: Boolean,
        val phase: GatePhase,
        val pttHolding: Boolean,
        val hasPendingMuteFlush: Boolean,
        val micMuted: Boolean,
        val latestPartial: String,
        val lastVadSpeechAtMs: Long,
        val hasActiveDialogTurn: Boolean,
        val ttsPendingUtterances: Int,
        val revokeCountdownMs: Long,
        val confirmingDispatch: Boolean,
        val lastDialogActivityAtMs: Long,
        val lastProactivePushEndedAtMs: Long,
        val isDirectMainSyncReply: Boolean
    )

    sealed class GateDecision {
        data object AllowNow : GateDecision()
        data class Suppress(val retryAfterMs: Long) : GateDecision()
        data object DropDisabled : GateDecision()
    }

    data class QueuedProactivePush(
        val event: VoiceMainReplyEvent,
        val sessionGen: Long,
        val enqueuedAtMs: Long,
        val mergedCount: Int = 1,
        val normalizedSource: String = SOURCE_MAIN_SESSION
    )

    data class EnqueueResult(
        val accepted: Boolean,
        val duplicate: Boolean = false,
        val merged: Boolean = false,
        val mergedCount: Int = 0,
        val droppedForDisabled: Boolean = false,
        val droppedFallbackWhileConnected: Boolean = false,
        val evictedFallbackCount: Int = 0,
        val expiredDroppedCount: Int = 0
    )

    data class PeekResult(
        val candidate: QueuedProactivePush?,
        val expiredCount: Int = 0,
        val staleOrFallbackDroppedCount: Int = 0
    )

    private data class MergeKey(
        val wtPid: Long,
        val convId: String,
        val source: String
    )

    companion object {
        const val DEFAULT_PROACTIVE_IDLE_GATE_MS: Long = 30_000L
        const val PROACTIVE_CHAIN_GAP_MS: Long = 2_000L
        const val VAD_SPEECH_HARD_BLOCK_MS: Long = 1_500L
        const val DIRECT_MAIN_RETRY_MS: Long = 500L
        const val PROACTIVE_QUEUE_MAX_SIZE: Int = 6
        const val PROACTIVE_QUEUE_TTL_MS: Long = 300_000L
        const val MAX_ANNOUNCED_KEYS: Int = 64

        const val ENGINE_DIRECT_MAIN: String = "direct_main"

        const val SOURCE_MAIN_SESSION: String = "main_session"
        const val SOURCE_READONLY_ANALYSIS: String = "readonly_analysis"
        const val SOURCE_DIRECT_MAIN_REPLY: String = "direct_main_reply"
        const val SOURCE_MAIN_SESSION_FALLBACK: String = "main_session_fallback"

        /**
         * Identifies whether a `main_reply` push is a synchronous `direct_main` reply, including
         * legacy server fallback when `source` is omitted (`source.isBlank()`).
         */
        fun isDirectMainSyncReply(
            event: VoiceMainReplyEvent,
            currentEngineMode: String
        ): Boolean {
            val src = event.source.trim()
            if (src.equals(SOURCE_DIRECT_MAIN_REPLY, ignoreCase = true)) {
                return true
            }
            if (src.isNotBlank()) {
                return false
            }
            val key = event.messageKey.trim()
            val isReadOnlyKey = key.startsWith("ro_analysis:", ignoreCase = true) ||
                key.startsWith("readonly_analysis", ignoreCase = true)
            if (isReadOnlyKey) {
                return false
            }
            return currentEngineMode.trim().equals(ENGINE_DIRECT_MAIN, ignoreCase = true) &&
                event.fromVoiceDispatch
        }

        fun normalizeSource(
            event: VoiceMainReplyEvent,
            currentEngineMode: String
        ): String {
            val src = event.source.trim().lowercase(Locale.ROOT)
            if (src.isNotEmpty()) {
                return src
            }
            if (isDirectMainSyncReply(event, currentEngineMode)) {
                return SOURCE_DIRECT_MAIN_REPLY
            }
            val key = event.messageKey.trim()
            if (key.startsWith("ro_analysis:", ignoreCase = true) ||
                key.startsWith("readonly_analysis", ignoreCase = true)
            ) {
                return SOURCE_READONLY_ANALYSIS
            }
            return SOURCE_MAIN_SESSION
        }

        /**
         * Pure two-level gate evaluation function.
         *
         * Level 1 has zero exemptions (even `direct_main_reply` must wait for transient readiness).
         * Level 2 exempts only `isDirectMainSyncReply`; all other proactive pushes strictly obey
         * both `idleGateMs` and `PROACTIVE_CHAIN_GAP_MS`.
         */
        fun evaluateGate(
            snapshot: DialogActivitySnapshot,
            nowMs: Long,
            idleGateMs: Long = DEFAULT_PROACTIVE_IDLE_GATE_MS,
            proactivePushEnabled: Boolean = true
        ): GateDecision {
            if (!proactivePushEnabled && !snapshot.isDirectMainSyncReply) {
                return GateDecision.DropDisabled
            }

            // Level 1 (0 exemptions, including direct_main): system readiness + transient mutual exclusion.
            val phaseReady = snapshot.phase == GatePhase.LISTENING || snapshot.phase == GatePhase.PAUSED
            val vadElapsedMs = if (!snapshot.micMuted && snapshot.lastVadSpeechAtMs > 0L) {
                (nowMs - snapshot.lastVadSpeechAtMs).coerceAtLeast(0L)
            } else {
                Long.MAX_VALUE
            }
            val vadRecentlyActive = vadElapsedMs < VAD_SPEECH_HARD_BLOCK_MS
            val otherHardBlocked = !snapshot.running ||
                snapshot.stopping ||
                snapshot.hangingUp ||
                snapshot.audioFocusLost ||
                snapshot.pushBroadcastInFlight ||
                !phaseReady ||
                snapshot.pttHolding ||
                snapshot.hasPendingMuteFlush ||
                (!snapshot.micMuted && snapshot.latestPartial.isNotBlank()) ||
                snapshot.hasActiveDialogTurn ||
                snapshot.ttsPendingUtterances > 0 ||
                snapshot.revokeCountdownMs > 0L ||
                snapshot.confirmingDispatch
            if (otherHardBlocked) {
                return GateDecision.Suppress(
                    retryAfterMs = if (snapshot.isDirectMainSyncReply) {
                        DIRECT_MAIN_RETRY_MS
                    } else {
                        idleGateMs.coerceAtLeast(1_000L)
                    }
                )
            }

            if (vadRecentlyActive) {
                if (snapshot.isDirectMainSyncReply) {
                    return GateDecision.Suppress(retryAfterMs = DIRECT_MAIN_RETRY_MS)
                }
                val vadRemainingMs = (VAD_SPEECH_HARD_BLOCK_MS - vadElapsedMs).coerceAtLeast(1L)
                val effectiveGateMs = idleGateMs.coerceAtLeast(0L)
                val dialogIdleMs = (nowMs - snapshot.lastDialogActivityAtMs).coerceAtLeast(0L)
                val chainIdleMs = if (snapshot.lastProactivePushEndedAtMs > 0L) {
                    (nowMs - snapshot.lastProactivePushEndedAtMs).coerceAtLeast(0L)
                } else {
                    Long.MAX_VALUE
                }
                val waitDialog = (effectiveGateMs - dialogIdleMs).coerceAtLeast(0L)
                val waitChain = (PROACTIVE_CHAIN_GAP_MS - chainIdleMs).coerceAtLeast(0L)
                return GateDecision.Suppress(retryAfterMs = maxOf(vadRemainingMs, waitDialog, waitChain))
            }

            // Level 2: only direct_main synchronous replies skip idle gate & chain breathing gap.
            if (snapshot.isDirectMainSyncReply) {
                return GateDecision.AllowNow
            }

            val effectiveGateMs = idleGateMs.coerceAtLeast(0L)
            val dialogIdleMs = (nowMs - snapshot.lastDialogActivityAtMs).coerceAtLeast(0L)
            val chainIdleMs = if (snapshot.lastProactivePushEndedAtMs > 0L) {
                (nowMs - snapshot.lastProactivePushEndedAtMs).coerceAtLeast(0L)
            } else {
                Long.MAX_VALUE
            }

            val waitDialog = (effectiveGateMs - dialogIdleMs).coerceAtLeast(0L)
            val waitChain = (PROACTIVE_CHAIN_GAP_MS - chainIdleMs).coerceAtLeast(0L)
            val waitMs = maxOf(waitDialog, waitChain)
            return if (waitMs > 0L) {
                GateDecision.Suppress(retryAfterMs = waitMs)
            } else {
                GateDecision.AllowNow
            }
        }
    }

    @Volatile
    var idleGateMs: Long = initialIdleGateMs.coerceAtLeast(0L)
        private set

    @Volatile
    var proactivePushEnabled: Boolean = initialProactivePushEnabled
        private set

    @Volatile
    var lastDialogActivityAtMs: Long = 0L
        private set

    @Volatile
    var lastProactivePushEndedAtMs: Long = 0L
        private set

    @Volatile
    var lastVadSpeechAtMs: Long = 0L
        private set

    @Volatile
    var activeSpeechOrigin: ActiveSpeechOrigin = ActiveSpeechOrigin.NONE
        private set

    private val clockLock = Any()
    private var tentativeListeningActive: Boolean = false
    private var preUtteranceDialogActivityAtMs: Long = 0L

    private val announcedKeys = LinkedHashSet<String>()
    private val queue = ArrayList<QueuedProactivePush>()

    fun updateBehaviorConfig(
        idleGateMs: Long = this.idleGateMs,
        proactivePushEnabled: Boolean = this.proactivePushEnabled
    ) {
        this.idleGateMs = idleGateMs.coerceAtLeast(0L)
        this.proactivePushEnabled = proactivePushEnabled
        if (!proactivePushEnabled) {
            queue.removeAll { it.normalizedSource != SOURCE_DIRECT_MAIN_REPLY }
        }
    }

    fun setIdleGateMs(ms: Long) {
        updateBehaviorConfig(idleGateMs = ms, proactivePushEnabled = this.proactivePushEnabled)
    }

    fun setProactivePushEnabled(enabled: Boolean) {
        updateBehaviorConfig(idleGateMs = this.idleGateMs, proactivePushEnabled = enabled)
    }

    /**
     * Records tentative listening-phase partial/ASR activity before the utterance is verified and
     * committed. Captures a one-shot snapshot of [lastDialogActivityAtMs] so rejected bystander,
     * navigation, or empty-ASR utterances can roll the clock back without starving proactive pushes.
     */
    fun markTentativeListeningActivity(now: Long = nowMs()) {
        synchronized(clockLock) {
            if (!tentativeListeningActive) {
                preUtteranceDialogActivityAtMs = lastDialogActivityAtMs
                tentativeListeningActive = true
            }
            lastDialogActivityAtMs = maxOf(lastDialogActivityAtMs, now)
        }
    }

    /**
     * Records tentative listening-phase VAD speech activity before the utterance is verified and
     * committed, advancing both [lastVadSpeechAtMs] and [lastDialogActivityAtMs] reversibly.
     */
    fun markTentativeVadSpeech(now: Long = nowMs()) {
        synchronized(clockLock) {
            if (!tentativeListeningActive) {
                preUtteranceDialogActivityAtMs = lastDialogActivityAtMs
                tentativeListeningActive = true
            }
            lastVadSpeechAtMs = maxOf(lastVadSpeechAtMs, now)
            lastDialogActivityAtMs = maxOf(lastDialogActivityAtMs, now)
        }
    }

    /**
     * Rolls back an uncommitted tentative listening utterance (empty ASR, voiceprint rejection,
     * navigation filter, or wake-word miss), restoring [lastDialogActivityAtMs] to the pre-utterance
     * snapshot and clearing [lastVadSpeechAtMs].
     *
     * Returns `true` if a tentative window was active and rolled back; returns `false` without
     * touching clocks if real confirmed dialog activity already locked the timestamp.
     */
    fun rollbackTentativeListeningActivity(): Boolean {
        synchronized(clockLock) {
            if (!tentativeListeningActive) {
                return false
            }
            lastDialogActivityAtMs = preUtteranceDialogActivityAtMs
            lastVadSpeechAtMs = 0L
            tentativeListeningActive = false
            return true
        }
    }

    fun markDialogActivity(now: Long = nowMs()) {
        synchronized(clockLock) {
            tentativeListeningActive = false
            lastDialogActivityAtMs = now
        }
    }

    fun markVadSpeech(now: Long = nowMs()) {
        synchronized(clockLock) {
            tentativeListeningActive = false
            lastVadSpeechAtMs = now
            lastDialogActivityAtMs = now
        }
    }

    fun markBargeIn(now: Long = nowMs()) {
        synchronized(clockLock) {
            tentativeListeningActive = false
            lastDialogActivityAtMs = now
        }
    }

    fun setActiveSpeechOrigin(origin: ActiveSpeechOrigin) {
        activeSpeechOrigin = origin
    }

    /**
     * Applies strict per-origin clock updates when a TTS turn completes:
     * - `DIALOG_TURN` / `GREETING` -> refresh `lastDialogActivityAtMs` only.
     * - `PROACTIVE_PUSH` -> refresh `lastProactivePushEndedAtMs` only (never resets dialog idle window).
     * - `SYSTEM_REMINDER` / `NONE` -> refresh neither clock.
     */
    fun onSpeechTurnEnded(
        origin: ActiveSpeechOrigin = activeSpeechOrigin,
        now: Long = nowMs()
    ) {
        when (origin) {
            ActiveSpeechOrigin.DIALOG_TURN,
            ActiveSpeechOrigin.GREETING -> {
                synchronized(clockLock) {
                    tentativeListeningActive = false
                    lastDialogActivityAtMs = now
                }
            }
            ActiveSpeechOrigin.PROACTIVE_PUSH -> {
                lastProactivePushEndedAtMs = now
            }
            ActiveSpeechOrigin.SYSTEM_REMINDER,
            ActiveSpeechOrigin.NONE -> Unit
        }
        activeSpeechOrigin = ActiveSpeechOrigin.NONE
    }

    fun resetForSessionSwitch(now: Long = nowMs()) {
        queue.clear()
        announcedKeys.clear()
        activeSpeechOrigin = ActiveSpeechOrigin.NONE
        lastProactivePushEndedAtMs = 0L
        synchronized(clockLock) {
            tentativeListeningActive = false
            preUtteranceDialogActivityAtMs = now
            lastVadSpeechAtMs = 0L
            lastDialogActivityAtMs = now
        }
    }

    fun hasPendingItems(): Boolean = queue.isNotEmpty()

    fun queueSize(): Int = queue.size

    fun evaluateGate(
        snapshot: DialogActivitySnapshot,
        now: Long = nowMs()
    ): GateDecision {
        return Companion.evaluateGate(
            snapshot = snapshot,
            nowMs = now,
            idleGateMs = idleGateMs,
            proactivePushEnabled = proactivePushEnabled
        )
    }

    fun enqueue(
        event: VoiceMainReplyEvent,
        sessionGen: Long,
        currentEngineMode: String,
        pushStreamConnected: Boolean,
        now: Long = nowMs()
    ): EnqueueResult {
        val expiredCount = pruneExpiredLocked(now)
        val key = event.messageKey.trim()
        if (key.isNotEmpty() && key in announcedKeys) {
            return EnqueueResult(
                accepted = false,
                duplicate = true,
                expiredDroppedCount = expiredCount
            )
        }

        val isDirectMain = isDirectMainSyncReply(event, currentEngineMode)
        val normSource = normalizeSource(event, currentEngineMode)

        if (!proactivePushEnabled && !isDirectMain) {
            if (key.isNotEmpty()) {
                recordAnnouncedKey(key)
            }
            return EnqueueResult(
                accepted = false,
                droppedForDisabled = true,
                expiredDroppedCount = expiredCount
            )
        }

        if (normSource == SOURCE_MAIN_SESSION_FALLBACK && pushStreamConnected) {
            return EnqueueResult(
                accepted = false,
                droppedFallbackWhileConnected = true,
                expiredDroppedCount = expiredCount
            )
        }

        if (key.isNotEmpty()) {
            recordAnnouncedKey(key)
        }

        var evictedFallbacks = 0
        if (normSource == SOURCE_MAIN_SESSION) {
            val before = queue.size
            queue.removeAll { existing ->
                existing.normalizedSource == SOURCE_MAIN_SESSION_FALLBACK &&
                    matchesFallbackTarget(existing.event, event)
            }
            evictedFallbacks = before - queue.size
        }

        val mergeKey = MergeKey(
            wtPid = event.wtPid,
            convId = event.conversationId.trim(),
            source = normSource
        )
        val existingIdx = queue.indexOfFirst { item ->
            item.sessionGen == sessionGen &&
                item.event.wtPid == mergeKey.wtPid &&
                item.event.conversationId.trim() == mergeKey.convId &&
                item.normalizedSource == mergeKey.source
        }
        if (existingIdx >= 0) {
            val prev = queue[existingIdx]
            val nextCount = prev.mergedCount + 1
            queue[existingIdx] = QueuedProactivePush(
                event = event,
                sessionGen = sessionGen,
                enqueuedAtMs = now,
                mergedCount = nextCount,
                normalizedSource = normSource
            )
            return EnqueueResult(
                accepted = true,
                merged = true,
                mergedCount = nextCount,
                evictedFallbackCount = evictedFallbacks,
                expiredDroppedCount = expiredCount
            )
        }

        while (queue.size >= PROACTIVE_QUEUE_MAX_SIZE) {
            val evictIdx = queue.indexOfFirst { it.normalizedSource != SOURCE_DIRECT_MAIN_REPLY }
                .takeIf { it >= 0 } ?: 0
            queue.removeAt(evictIdx)
        }

        queue.add(
            QueuedProactivePush(
                event = event,
                sessionGen = sessionGen,
                enqueuedAtMs = now,
                mergedCount = 1,
                normalizedSource = normSource
            )
        )
        return EnqueueResult(
            accepted = true,
            merged = false,
            mergedCount = 1,
            evictedFallbackCount = evictedFallbacks,
            expiredDroppedCount = expiredCount
        )
    }

    /**
     * Removes all stale `main_session_fallback` announcements once SSE `/api/voice/events`
     * reconnects (`onReady()`), preventing duplicate announcements.
     */
    fun onPushStreamReconnected(): Int {
        val before = queue.size
        queue.removeAll { it.normalizedSource == SOURCE_MAIN_SESSION_FALLBACK }
        return before - queue.size
    }

    /**
     * Prunes expired, cross-session, cross-focus, disabled, and stale-fallback items, then returns
     * the next candidate (prioritizing `direct_main_reply` so synchronous replies are never blocked
     * behind a cooled-down proactive push).
     */
    fun pruneAndPeekNext(
        currentSessionGen: Long,
        focusWtPid: Long,
        currentEngineMode: String,
        pushStreamConnected: Boolean,
        now: Long = nowMs()
    ): PeekResult {
        val expiredCount = pruneExpiredLocked(now)
        var staleDropped = 0
        val iter = queue.iterator()
        while (iter.hasNext()) {
            val item = iter.next()
            val isDirectMain = isDirectMainSyncReply(item.event, currentEngineMode)
            val wrongSession = item.sessionGen != currentSessionGen
            val wrongFocus = focusWtPid > 0L && item.event.wtPid > 0L && item.event.wtPid != focusWtPid
            val staleFallback = pushStreamConnected && item.normalizedSource == SOURCE_MAIN_SESSION_FALLBACK
            val disabledDrop = !proactivePushEnabled && !isDirectMain
            if (wrongSession || wrongFocus || staleFallback || disabledDrop) {
                iter.remove()
                staleDropped++
            }
        }
        val candidate = queue.firstOrNull { isDirectMainSyncReply(it.event, currentEngineMode) }
            ?: queue.firstOrNull()
        return PeekResult(
            candidate = candidate,
            expiredCount = expiredCount,
            staleOrFallbackDroppedCount = staleDropped
        )
    }

    fun removeQueued(item: QueuedProactivePush): Boolean {
        val idx = queue.indexOfFirst { it === item }
        if (idx >= 0) {
            queue.removeAt(idx)
            return true
        }
        return queue.remove(item)
    }

    fun formatSpokenSummary(
        item: QueuedProactivePush,
        currentEngineMode: String
    ): String {
        val summary = item.event.spokenSummary.trim()
        if (summary.isEmpty()) return ""
        if (item.mergedCount <= 1) return summary
        if (isDirectMainSyncReply(item.event, currentEngineMode) ||
            item.normalizedSource == SOURCE_MAIN_SESSION_FALLBACK
        ) {
            return summary
        }
        val prefix = if (item.normalizedSource == SOURCE_READONLY_ANALYSIS) {
            "刚才有${item.mergedCount}条只读分析新进展，最新结果是："
        } else {
            "主会话刚有${item.mergedCount}条新进展，最新结果是："
        }
        return prefix + summary
    }

    private fun pruneExpiredLocked(now: Long): Int {
        var expired = 0
        val iter = queue.iterator()
        while (iter.hasNext()) {
            val item = iter.next()
            if (now - item.enqueuedAtMs >= PROACTIVE_QUEUE_TTL_MS) {
                iter.remove()
                expired++
            }
        }
        return expired
    }

    private fun recordAnnouncedKey(key: String) {
        while (announcedKeys.size >= MAX_ANNOUNCED_KEYS) {
            val oldest = announcedKeys.iterator()
            if (oldest.hasNext()) {
                oldest.next()
                oldest.remove()
            } else {
                break
            }
        }
        announcedKeys.add(key)
    }

    private fun matchesFallbackTarget(
        fallback: VoiceMainReplyEvent,
        realMain: VoiceMainReplyEvent
    ): Boolean {
        val fConv = fallback.conversationId.trim()
        val rConv = realMain.conversationId.trim()
        val samePid = fallback.wtPid > 0L && realMain.wtPid > 0L && fallback.wtPid == realMain.wtPid
        val sameConv = fConv.isNotEmpty() && rConv.isNotEmpty() && fConv == rConv
        return when {
            fConv.isNotEmpty() && rConv.isNotEmpty() && fallback.wtPid > 0L && realMain.wtPid > 0L ->
                samePid && sameConv
            sameConv -> true
            samePid -> true
            else -> false
        }
    }
}
