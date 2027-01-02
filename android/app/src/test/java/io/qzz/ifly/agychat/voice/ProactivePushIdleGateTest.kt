package io.qzz.ifly.agychat.voice

import io.qzz.ifly.agychat.data.VoiceMainReplyEvent
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pure-JVM unit tests for [ProactivePushIdleGate] covering all 15 scenarios (11 baseline + 4 P0/P1/P2 regressions):
 * 1. 29.9s suppress (exact 100ms remaining) / 30.0s allow.
 * 2. First-turn normal `onDone` clearing `activeSseCall` unlocks at 30s (regression guard for deadlock).
 * 3. `direct_main` protected by Level-1 transient mutex while skipping Level-2 30s, including legacy
 *    blank-`source` fallback (excluding `ro_analysis:` / `readonly_analysis`).
 * 4. Speech at 25s refreshes `lastDialogActivityAtMs` and resets 30s window to 55s.
 * 5. `ActiveSpeechOrigin` four-way refresh boundaries (`DIALOG_TURN`/`GREETING` vs `PROACTIVE_PUSH` vs `SYSTEM_REMINDER`).
 * 6. Consecutive proactive push breathing gap (`PROACTIVE_CHAIN_GAP_MS = 2_000L`): 1.9s suppress, 2.0s allow.
 * 7. Coalescing by `(wtPid, convId, source)` (`mergedCount == 3` + merged prefix) + max size 6 + 5m monotonic TTL.
 * 8. Barge-in resets 30s window and interrupted push is never replayed.
 * 9. Real `main_session` evicts same-target `main_session_fallback` + SSE `onReady()` reconnect clears fallbacks.
 * 10. `sessionBindGen` cross-session generation isolation prevents cross-session leaks.
 * 11. Dynamic `idleGateMs` and `proactivePushEnabled` overrides take effect immediately.
 * 12. P0-1 stale `slotGen` guard rejects late proactive push before mutating new dialog `ttsGeneration`/`sseTurnDone`.
 * 13. P1-1 tentative listening activity rollback (rejected bystander/nav/empty-ASR) vs real confirmed activity lock.
 * 14. P2-3 VAD-only Level-1 suppression returns exact remaining VAD window (`1500 - vadElapsed`) instead of 30s.
 * 15. `hasDecision == true` main_session push strictly obeys the 30s Level-2 idle gate.
 *
 * Strictly zero `org.json.*`, zero `Thread.sleep`, zero Android runtime dependencies.
 */
class ProactivePushIdleGateTest {

    private fun makeEvent(
        key: String = "conv1:1:abc",
        wtPid: Long = 1001L,
        convId: String = "conv-1",
        summary: String = "任务已完成",
        source: String = ProactivePushIdleGate.SOURCE_MAIN_SESSION,
        fromVoiceDispatch: Boolean = false,
        hasDecision: Boolean = false
    ): VoiceMainReplyEvent = VoiceMainReplyEvent(
        messageKey = key,
        traceId = "",
        wtPid = wtPid,
        conversationId = convId,
        runState = "idle",
        stateReason = "",
        fromVoiceDispatch = fromVoiceDispatch,
        hasDecision = hasDecision,
        hasMoreDetails = false,
        spokenSummary = summary,
        source = source
    )

    private fun idleSnapshot(
        gate: ProactivePushIdleGate,
        phase: ProactivePushIdleGate.GatePhase = ProactivePushIdleGate.GatePhase.LISTENING,
        running: Boolean = true,
        stopping: Boolean = false,
        hangingUp: Boolean = false,
        audioFocusLost: Boolean = false,
        pushBroadcastInFlight: Boolean = false,
        pttHolding: Boolean = false,
        hasPendingMuteFlush: Boolean = false,
        micMuted: Boolean = false,
        latestPartial: String = "",
        lastVadSpeechAtMs: Long = gate.lastVadSpeechAtMs,
        hasActiveDialogTurn: Boolean = false,
        ttsPendingUtterances: Int = 0,
        revokeCountdownMs: Long = 0L,
        confirmingDispatch: Boolean = false,
        isDirectMainSyncReply: Boolean = false
    ): ProactivePushIdleGate.DialogActivitySnapshot = ProactivePushIdleGate.DialogActivitySnapshot(
        running = running,
        stopping = stopping,
        hangingUp = hangingUp,
        audioFocusLost = audioFocusLost,
        pushBroadcastInFlight = pushBroadcastInFlight,
        phase = phase,
        pttHolding = pttHolding,
        hasPendingMuteFlush = hasPendingMuteFlush,
        micMuted = micMuted,
        latestPartial = latestPartial,
        lastVadSpeechAtMs = lastVadSpeechAtMs,
        hasActiveDialogTurn = hasActiveDialogTurn,
        ttsPendingUtterances = ttsPendingUtterances,
        revokeCountdownMs = revokeCountdownMs,
        confirmingDispatch = confirmingDispatch,
        lastDialogActivityAtMs = gate.lastDialogActivityAtMs,
        lastProactivePushEndedAtMs = gate.lastProactivePushEndedAtMs,
        isDirectMainSyncReply = isDirectMainSyncReply
    )

    // Scenario 1: 29.9s suppressed with exact 100ms remaining; 30.0s allowed
    @Test
    fun scenario01_suppressAt29_9sReturnsExact100msAndAllowsAt30_0s() {
        var now = 10_000L
        val gate = ProactivePushIdleGate(nowMs = { now })
        gate.markDialogActivity(now)

        now = 39_900L // 29.9s idle
        val dec1 = gate.evaluateGate(idleSnapshot(gate), now)
        assertEquals(ProactivePushIdleGate.GateDecision.Suppress(retryAfterMs = 100L), dec1)

        now = 40_000L // 30.0s idle
        val dec2 = gate.evaluateGate(idleSnapshot(gate), now)
        assertEquals(ProactivePushIdleGate.GateDecision.AllowNow, dec2)
    }

    // Scenario 2: Clearing activeSseCall on normal onDone unblocks proactive push at 30s
    @Test
    fun scenario02_firstTurnOnDoneClearsActiveSseCallAndAllowsAt30s() {
        var now = 5_000L
        val gate = ProactivePushIdleGate(nowMs = { now })
        gate.markDialogActivity(now)

        // Simulate activeSseCall leaked (still non-null) even though sseTurnDone == true
        var sseTurnDone = true
        var activeSseCallNonNull = true
        now = 35_000L
        val blocked = gate.evaluateGate(
            idleSnapshot(gate, hasActiveDialogTurn = !sseTurnDone || activeSseCallNonNull),
            now
        )
        assertTrue(blocked is ProactivePushIdleGate.GateDecision.Suppress)

        // Normal onDone clears activeSseCall = null and refreshes dialog activity at t=35_000
        activeSseCallNonNull = false
        sseTurnDone = true
        gate.markDialogActivity(now)

        // Still suppressed at 29.9s after onDone
        now = 64_900L
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(retryAfterMs = 100L),
            gate.evaluateGate(idleSnapshot(gate, hasActiveDialogTurn = !sseTurnDone || activeSseCallNonNull), now)
        )

        // Allowed cleanly at exact 30.0s after onDone
        now = 65_000L
        assertEquals(
            ProactivePushIdleGate.GateDecision.AllowNow,
            gate.evaluateGate(idleSnapshot(gate, hasActiveDialogTurn = !sseTurnDone || activeSseCallNonNull), now)
        )
    }

    // Scenario 3: direct_main protected by Level-1 mutex, skips Level-2 30s, plus legacy server fallback
    @Test
    fun scenario03_directMainRespectsLevel1MutexSkipsLevel2AndSupportsLegacyFallback() {
        var now = 10_000L
        val gate = ProactivePushIdleGate(nowMs = { now })
        gate.markDialogActivity(now)

        // Explicit source = direct_main_reply
        val directEv = makeEvent(
            key = "c1:2:d1",
            source = ProactivePushIdleGate.SOURCE_DIRECT_MAIN_REPLY,
            fromVoiceDispatch = true
        )
        assertTrue(ProactivePushIdleGate.isDirectMainSyncReply(directEv, "concierge"))

        // Legacy server (source == "") + ENGINE_DIRECT_MAIN + fromVoiceDispatch == true -> direct_main
        val legacyDirect = makeEvent(
            key = "c1:3:d2",
            source = "",
            fromVoiceDispatch = true
        )
        assertTrue(ProactivePushIdleGate.isDirectMainSyncReply(legacyDirect, ProactivePushIdleGate.ENGINE_DIRECT_MAIN))

        // Legacy server exclusions: ro_analysis:, readonly_analysis, non-direct engine, or fromVoiceDispatch=false
        assertFalse(
            ProactivePushIdleGate.isDirectMainSyncReply(
                makeEvent(key = "ro_analysis:123", source = "", fromVoiceDispatch = true),
                ProactivePushIdleGate.ENGINE_DIRECT_MAIN
            )
        )
        assertFalse(
            ProactivePushIdleGate.isDirectMainSyncReply(
                makeEvent(key = "readonly_analysis:123", source = "", fromVoiceDispatch = true),
                ProactivePushIdleGate.ENGINE_DIRECT_MAIN
            )
        )
        assertFalse(
            ProactivePushIdleGate.isDirectMainSyncReply(
                makeEvent(key = "c1:4:r1", source = ProactivePushIdleGate.SOURCE_READONLY_ANALYSIS, fromVoiceDispatch = true),
                ProactivePushIdleGate.ENGINE_DIRECT_MAIN
            )
        )
        assertFalse(
            ProactivePushIdleGate.isDirectMainSyncReply(
                makeEvent(key = "c1:5:m1", source = "", fromVoiceDispatch = false),
                ProactivePushIdleGate.ENGINE_DIRECT_MAIN
            )
        )
        assertFalse(
            ProactivePushIdleGate.isDirectMainSyncReply(
                makeEvent(key = "c1:6:m2", source = "", fromVoiceDispatch = true),
                "concierge"
            )
        )

        // Level 1 zero-exemption checks for direct_main
        now = 11_000L // only 1s after dialog activity
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(ProactivePushIdleGate.DIRECT_MAIN_RETRY_MS),
            gate.evaluateGate(idleSnapshot(gate, latestPartial = "稍等", isDirectMainSyncReply = true), now)
        )
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(ProactivePushIdleGate.DIRECT_MAIN_RETRY_MS),
            gate.evaluateGate(idleSnapshot(gate, hasActiveDialogTurn = true, isDirectMainSyncReply = true), now)
        )
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(ProactivePushIdleGate.DIRECT_MAIN_RETRY_MS),
            gate.evaluateGate(idleSnapshot(gate, phase = ProactivePushIdleGate.GatePhase.SPEAKING, isDirectMainSyncReply = true), now)
        )
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(ProactivePushIdleGate.DIRECT_MAIN_RETRY_MS),
            gate.evaluateGate(idleSnapshot(gate, lastVadSpeechAtMs = now - 500L, isDirectMainSyncReply = true), now)
        )

        // Once Level 1 is clear, direct_main skips Level 2 30s gate immediately
        assertEquals(
            ProactivePushIdleGate.GateDecision.AllowNow,
            gate.evaluateGate(idleSnapshot(gate, isDirectMainSyncReply = true), now)
        )
    }

    // Scenario 4: Speech at 25s refreshes lastDialogActivityAtMs and resets 30s window to 55s
    @Test
    fun scenario04_speechAt25sResets30sWindowTo55s() {
        var now = 0L
        val gate = ProactivePushIdleGate(nowMs = { now })
        gate.markDialogActivity(0L)

        // User speaks at t = 25s
        now = 25_000L
        gate.markVadSpeech(now)

        // At t = 30s (past VAD 1.5s guard, 5s since speech) -> 25s left
        now = 30_000L
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(retryAfterMs = 25_000L),
            gate.evaluateGate(idleSnapshot(gate), now)
        )

        // At t = 54.9s -> 100ms left
        now = 54_900L
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(retryAfterMs = 100L),
            gate.evaluateGate(idleSnapshot(gate), now)
        )

        // At t = 55.0s -> allowed
        now = 55_000L
        assertEquals(
            ProactivePushIdleGate.GateDecision.AllowNow,
            gate.evaluateGate(idleSnapshot(gate), now)
        )
    }

    // Scenario 5: ActiveSpeechOrigin four-way refresh boundaries
    @Test
    fun scenario05_activeSpeechOriginFourWayClockRefreshBoundaries() {
        var now = 1_000L
        val gate = ProactivePushIdleGate(nowMs = { now })

        // GREETING refreshes lastDialogActivityAtMs only
        gate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.GREETING)
        now = 4_000L
        gate.onSpeechTurnEnded(now = now)
        assertEquals(4_000L, gate.lastDialogActivityAtMs)
        assertEquals(0L, gate.lastProactivePushEndedAtMs)
        assertEquals(ProactivePushIdleGate.ActiveSpeechOrigin.NONE, gate.activeSpeechOrigin)

        // DIALOG_TURN refreshes lastDialogActivityAtMs only
        gate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.DIALOG_TURN)
        now = 10_000L
        gate.onSpeechTurnEnded(now = now)
        assertEquals(10_000L, gate.lastDialogActivityAtMs)
        assertEquals(0L, gate.lastProactivePushEndedAtMs)

        // PROACTIVE_PUSH refreshes lastProactivePushEndedAtMs ONLY (never lastDialogActivityAtMs)
        gate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.PROACTIVE_PUSH)
        now = 45_000L
        gate.onSpeechTurnEnded(now = now)
        assertEquals(10_000L, gate.lastDialogActivityAtMs)
        assertEquals(45_000L, gate.lastProactivePushEndedAtMs)

        // SYSTEM_REMINDER refreshes NEITHER clock
        gate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.SYSTEM_REMINDER)
        now = 90_000L
        gate.onSpeechTurnEnded(now = now)
        assertEquals(10_000L, gate.lastDialogActivityAtMs)
        assertEquals(45_000L, gate.lastProactivePushEndedAtMs)
    }

    // Scenario 6: Consecutive proactive push breathing gap (2.0s)
    @Test
    fun scenario06_proactiveChainBreathingGap1_9sSuppressAnd2_0sAllow() {
        var now = 10_000L
        val gate = ProactivePushIdleGate(nowMs = { now })
        gate.markDialogActivity(10_000L)

        // First proactive push completes at t = 40_000 (dialog has been idle 30s)
        now = 40_000L
        gate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.PROACTIVE_PUSH)
        gate.onSpeechTurnEnded(now = now)

        // At 1.9s after first proactive push -> suppressed for exact 100ms
        now = 41_900L
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(retryAfterMs = 100L),
            gate.evaluateGate(idleSnapshot(gate), now)
        )

        // At 2.0s after first proactive push -> allowed for second proactive push
        now = 42_000L
        assertEquals(
            ProactivePushIdleGate.GateDecision.AllowNow,
            gate.evaluateGate(idleSnapshot(gate), now)
        )
    }

    // Scenario 7: Coalescing 3 same-key updates + merged sentence + queue cap 6 + 5m monotonic TTL
    @Test
    fun scenario07_coalescingQueueCap6And5MinuteMonotonicTtl() {
        var now = 10_000L
        val gate = ProactivePushIdleGate(nowMs = { now })

        // 3 consecutive updates for same (wtPid=1001, convId="c1", source="main_session")
        val r1 = gate.enqueue(makeEvent(key = "k1", wtPid = 1001L, convId = "c1", summary = "进展一"), 1L, "concierge", true, now)
        now += 1_000L
        val r2 = gate.enqueue(makeEvent(key = "k2", wtPid = 1001L, convId = "c1", summary = "进展二"), 1L, "concierge", true, now)
        now += 1_000L
        val r3 = gate.enqueue(makeEvent(key = "k3", wtPid = 1001L, convId = "c1", summary = "最终构建通过"), 1L, "concierge", true, now)

        assertTrue(r1.accepted && !r1.merged && r1.mergedCount == 1)
        assertTrue(r2.accepted && r2.merged && r2.mergedCount == 2)
        assertTrue(r3.accepted && r3.merged && r3.mergedCount == 3)
        assertEquals(1, gate.queueSize())

        val peek = gate.pruneAndPeekNext(1L, 1001L, "concierge", true, now)
        val mergedItem = peek.candidate
        assertNotNull(mergedItem)
        assertEquals(3, mergedItem!!.mergedCount)
        assertEquals("k3", mergedItem.event.messageKey)
        assertEquals(
            "主会话刚有3条新进展，最新结果是：最终构建通过",
            gate.formatSpokenSummary(mergedItem, "concierge")
        )

        // Queue cap of 6 distinct targets (evicts oldest when 7th arrives)
        gate.resetForSessionSwitch(now)
        for (i in 1..7) {
            now += 100L
            gate.enqueue(
                makeEvent(key = "cap_$i", wtPid = 1001L, convId = "conv-$i", summary = "摘要$i"),
                sessionGen = 1L,
                currentEngineMode = "concierge",
                pushStreamConnected = true,
                now = now
            )
        }
        assertEquals(ProactivePushIdleGate.PROACTIVE_QUEUE_MAX_SIZE, gate.queueSize())
        val oldestKept = gate.pruneAndPeekNext(1L, 1001L, "concierge", true, now).candidate
        assertNotNull(oldestKept)
        assertEquals("cap_2", oldestKept!!.event.messageKey) // cap_1 was evicted

        // 5-minute (300_000ms) monotonic TTL expiry
        gate.resetForSessionSwitch(10_000L)
        gate.enqueue(
            makeEvent(key = "ttl_1", wtPid = 1001L, convId = "c_ttl", summary = "旧消息"),
            sessionGen = 1L,
            currentEngineMode = "concierge",
            pushStreamConnected = true,
            now = 10_000L
        )
        // Still valid at 299.999s
        val beforeExpiry = gate.pruneAndPeekNext(1L, 1001L, "concierge", true, 309_999L)
        assertNotNull(beforeExpiry.candidate)
        assertEquals(0, beforeExpiry.expiredCount)

        // Silently dropped at exact 300.000s (5 minutes)
        val atExpiry = gate.pruneAndPeekNext(1L, 1001L, "concierge", true, 310_000L)
        assertNull(atExpiry.candidate)
        assertEquals(1, atExpiry.expiredCount)
        assertEquals(0, gate.queueSize())
    }

    // Scenario 8: Barge-in resets 30s window and interrupted push is never replayed
    @Test
    fun scenario08_bargeInResets30sAndNeverReplaysInterruptedPush() {
        var now = 10_000L
        val gate = ProactivePushIdleGate(nowMs = { now })
        gate.markDialogActivity(0L)

        // Enqueue M1 and M2
        val m1 = makeEvent(key = "m1", wtPid = 1001L, convId = "c1", summary = "第一条播报")
        val m2 = makeEvent(key = "m2", wtPid = 1001L, convId = "c2", summary = "第二条播报")
        assertTrue(gate.enqueue(m1, 1L, "concierge", true, now).accepted)
        assertTrue(gate.enqueue(m2, 1L, "concierge", true, now).accepted)

        // Dequeue M1 to start speaking
        now = 40_000L
        assertEquals(ProactivePushIdleGate.GateDecision.AllowNow, gate.evaluateGate(idleSnapshot(gate), now))
        val first = gate.pruneAndPeekNext(1L, 1001L, "concierge", true, now).candidate!!
        gate.removeQueued(first)
        gate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.PROACTIVE_PUSH)

        // User barges in at t = 50_000
        now = 50_000L
        gate.markBargeIn(now)
        gate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.NONE)

        // M1 must NOT replay if re-delivered (still in announcedKeys)
        val replayAttempt = gate.enqueue(m1, 1L, "concierge", true, now)
        assertTrue(replayAttempt.duplicate)
        assertFalse(replayAttempt.accepted)

        // Remaining M2 waits full 30s from barge-in (t = 80_000)
        now = 79_900L
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(retryAfterMs = 100L),
            gate.evaluateGate(idleSnapshot(gate), now)
        )
        now = 80_000L
        assertEquals(ProactivePushIdleGate.GateDecision.AllowNow, gate.evaluateGate(idleSnapshot(gate), now))
        val remaining = gate.pruneAndPeekNext(1L, 1001L, "concierge", true, now).candidate
        assertNotNull(remaining)
        assertEquals("m2", remaining!!.event.messageKey)
    }

    // Scenario 9: main_session evicts same-target main_session_fallback + SSE onReady() clears fallbacks
    @Test
    fun scenario09_mainSessionEvictsFallbackAndReconnectClearsFallback() {
        val now = 10_000L
        val gate = ProactivePushIdleGate(nowMs = { now })

        // Disconnected: fallback event enqueued
        val fb1 = makeEvent(
            key = "notifier:1001:c1:completed:1",
            wtPid = 1001L,
            convId = "c1",
            summary = "当前会话刚刚完成了这一轮任务",
            source = ProactivePushIdleGate.SOURCE_MAIN_SESSION_FALLBACK
        )
        assertTrue(gate.enqueue(fb1, 1L, "concierge", pushStreamConnected = false, now = now).accepted)
        assertEquals(1, gate.queueSize())

        // Real main_session arrives for same (1001, c1) -> evicts fallback
        val realMain = makeEvent(
            key = "c1:8:real",
            wtPid = 1001L,
            convId = "c1",
            summary = "服务端已编译通过，测试全绿",
            source = ProactivePushIdleGate.SOURCE_MAIN_SESSION
        )
        val resReal = gate.enqueue(realMain, 1L, "concierge", pushStreamConnected = true, now = now + 500L)
        assertTrue(resReal.accepted)
        assertEquals(1, resReal.evictedFallbackCount)
        assertEquals(1, gate.queueSize())
        assertEquals("c1:8:real", gate.pruneAndPeekNext(1L, 1001L, "concierge", true, now + 500L).candidate?.event?.messageKey)

        // Disconnected again with 2 fallbacks; SSE onReady() clears all fallbacks while preserving real main_session
        val fb2 = makeEvent(
            key = "notifier:1001:c2:completed:2",
            wtPid = 1001L,
            convId = "c2",
            summary = "兜底二",
            source = ProactivePushIdleGate.SOURCE_MAIN_SESSION_FALLBACK
        )
        val fb3 = makeEvent(
            key = "notifier:1001:c3:error:2",
            wtPid = 1001L,
            convId = "c3",
            summary = "兜底三",
            source = ProactivePushIdleGate.SOURCE_MAIN_SESSION_FALLBACK
        )
        assertTrue(gate.enqueue(fb2, 1L, "concierge", pushStreamConnected = false, now = now + 1_000L).accepted)
        assertTrue(gate.enqueue(fb3, 1L, "concierge", pushStreamConnected = false, now = now + 1_100L).accepted)
        assertEquals(3, gate.queueSize())

        val cleared = gate.onPushStreamReconnected()
        assertEquals(2, cleared)
        assertEquals(1, gate.queueSize())
        assertEquals("c1:8:real", gate.pruneAndPeekNext(1L, 1001L, "concierge", true, now + 1_200L).candidate?.event?.messageKey)

        // Fallback arriving while connected is rejected immediately
        val fbWhileConnected = makeEvent(
            key = "notifier:1001:c4:completed:3",
            wtPid = 1001L,
            convId = "c4",
            summary = "连上后不应入队",
            source = ProactivePushIdleGate.SOURCE_MAIN_SESSION_FALLBACK
        )
        val dropRes = gate.enqueue(fbWhileConnected, 1L, "concierge", pushStreamConnected = true, now = now + 1_300L)
        assertFalse(dropRes.accepted)
        assertTrue(dropRes.droppedFallbackWhileConnected)
    }

    // Scenario 10: sessionBindGen cross-session isolation prevents leaking session A into session B
    @Test
    fun scenario10_sessionBindGenPreventsCrossSessionLeaks() {
        var now = 10_000L
        val gate = ProactivePushIdleGate(nowMs = { now })

        // Session A (gen=1, wtPid=1001) enqueues a push
        gate.enqueue(
            makeEvent(key = "sessA_1", wtPid = 1001L, convId = "convA", summary = "会话A结果"),
            sessionGen = 1L,
            currentEngineMode = "concierge",
            pushStreamConnected = true,
            now = now
        )

        // Even before explicit reset, peeking under Session B (gen=2, wtPid=2002) drops stale gen=1 item
        val peekB = gate.pruneAndPeekNext(
            currentSessionGen = 2L,
            focusWtPid = 2002L,
            currentEngineMode = "concierge",
            pushStreamConnected = true,
            now = now + 35_000L
        )
        assertNull(peekB.candidate)
        assertEquals(1, peekB.staleOrFallbackDroppedCount)
        assertEquals(0, gate.queueSize())

        // Cross-focus wtPid within same gen is also rejected
        gate.enqueue(
            makeEvent(key = "sessA_2", wtPid = 1001L, convId = "convA", summary = "旧PID结果"),
            sessionGen = 2L,
            currentEngineMode = "concierge",
            pushStreamConnected = true,
            now = now + 36_000L
        )
        val peekWrongPid = gate.pruneAndPeekNext(
            currentSessionGen = 2L,
            focusWtPid = 2002L,
            currentEngineMode = "concierge",
            pushStreamConnected = true,
            now = now + 70_000L
        )
        assertNull(peekWrongPid.candidate)
        assertEquals(1, peekWrongPid.staleOrFallbackDroppedCount)

        // resetForSessionSwitch clears queue/dedup and resets dialog clock to now
        now = 100_000L
        gate.resetForSessionSwitch(now)
        assertEquals(100_000L, gate.lastDialogActivityAtMs)
        assertEquals(0L, gate.lastProactivePushEndedAtMs)
        assertEquals(0, gate.queueSize())
    }

    // Scenario 11: Dynamic idleGateMs and proactivePushEnabled overrides take immediate effect
    @Test
    fun scenario11_dynamicIdleGateMsAndProactivePushEnabledTakeImmediateEffect() {
        var now = 10_000L
        val gate = ProactivePushIdleGate(nowMs = { now })
        gate.markDialogActivity(now)

        // Override idleGateMs to 10s
        gate.setIdleGateMs(10_000L)
        now = 19_900L
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(retryAfterMs = 100L),
            gate.evaluateGate(idleSnapshot(gate), now)
        )
        now = 20_000L
        assertEquals(
            ProactivePushIdleGate.GateDecision.AllowNow,
            gate.evaluateGate(idleSnapshot(gate), now)
        )

        // Override idleGateMs to 0s -> immediate allow when dialog idle is 0ms (still respects Level 1)
        gate.setIdleGateMs(0L)
        gate.markDialogActivity(now)
        assertEquals(
            ProactivePushIdleGate.GateDecision.AllowNow,
            gate.evaluateGate(idleSnapshot(gate), now)
        )
        assertTrue(
            gate.evaluateGate(idleSnapshot(gate, hasActiveDialogTurn = true), now)
                is ProactivePushIdleGate.GateDecision.Suppress
        )

        // Disable proactivePushEnabled -> evicts queued non-direct pushes & blocks new ones,
        // while keeping direct_main_reply unaffected
        gate.setIdleGateMs(30_000L)
        gate.enqueue(
            makeEvent(key = "queued_normal", wtPid = 1001L, convId = "c1", source = ProactivePushIdleGate.SOURCE_MAIN_SESSION),
            1L, "concierge", true, now
        )
        gate.enqueue(
            makeEvent(key = "queued_direct", wtPid = 1001L, convId = "c1", source = ProactivePushIdleGate.SOURCE_DIRECT_MAIN_REPLY, fromVoiceDispatch = true),
            1L, ProactivePushIdleGate.ENGINE_DIRECT_MAIN, true, now
        )
        assertEquals(2, gate.queueSize())

        gate.setProactivePushEnabled(false)
        assertEquals(1, gate.queueSize()) // normal push purged, direct_main kept
        assertEquals(
            ProactivePushIdleGate.GateDecision.DropDisabled,
            gate.evaluateGate(idleSnapshot(gate, isDirectMainSyncReply = false), now + 60_000L)
        )
        assertEquals(
            ProactivePushIdleGate.GateDecision.AllowNow,
            gate.evaluateGate(idleSnapshot(gate, isDirectMainSyncReply = true), now)
        )

        val droppedNew = gate.enqueue(
            makeEvent(key = "new_while_disabled", wtPid = 1001L, convId = "c1", source = ProactivePushIdleGate.SOURCE_MAIN_SESSION),
            1L, "concierge", true, now + 1_000L
        )
        assertFalse(droppedNew.accepted)
        assertTrue(droppedNew.droppedForDisabled)

        // Re-enable -> new pushes accepted again (disabled backlog never replays)
        gate.setProactivePushEnabled(true)
        val acceptedAfterReenable = gate.enqueue(
            makeEvent(key = "new_after_reenable", wtPid = 1001L, convId = "c1", source = ProactivePushIdleGate.SOURCE_MAIN_SESSION),
            1L, "concierge", true, now + 2_000L
        )
        assertTrue(acceptedAfterReenable.accepted)
        // Message dropped while disabled stays deduplicated
        val replayDisabled = gate.enqueue(
            makeEvent(key = "new_while_disabled", wtPid = 1001L, convId = "c1", source = ProactivePushIdleGate.SOURCE_MAIN_SESSION),
            1L, "concierge", true, now + 2_100L
        )
        assertTrue(replayDisabled.duplicate)
    }

    // Scenario 12 (P0-1): Stale slotGen guard prevents late proactive push from killing a new dialog turn
    @Test
    fun scenario12_stalePushSlotGenRejectedWithoutMutatingNewDialogTurn() {
        val now = 40_000L
        val gate = ProactivePushIdleGate(nowMs = { now })
        gate.markDialogActivity(0L)

        var pushSlotGen = 1L
        var ttsGeneration = 10L
        var sseTurnDone = true
        var pushBroadcastInFlight = true
        val claimedSlotGen = pushSlotGen

        fun guardedStopPlaybackOnly(expectedPushSlotGen: Long?, keepTurnOpen: Boolean = false): Boolean {
            if (expectedPushSlotGen != null && expectedPushSlotGen != pushSlotGen) {
                return false
            }
            ttsGeneration++
            sseTurnDone = !keepTurnOpen
            return true
        }

        // User starts a new dialog turn: preempts slotGen and locks sseTurnDone = false
        pushSlotGen++ // 1 -> 2
        sseTurnDone = false
        ttsGeneration++ // 10 -> 11
        pushBroadcastInFlight = false
        assertTrue(
            gate.evaluateGate(
                idleSnapshot(
                    gate,
                    pushBroadcastInFlight = pushBroadcastInFlight,
                    hasActiveDialogTurn = !sseTurnDone
                ),
                now
            ) is ProactivePushIdleGate.GateDecision.Suppress
        )

        // Late proactive push holding stale claimedSlotGen=1 attempts stopPlaybackOnly -> rejected
        val stopped = guardedStopPlaybackOnly(expectedPushSlotGen = claimedSlotGen)
        assertFalse(stopped)
        assertEquals(11L, ttsGeneration)
        assertFalse(sseTurnDone)

        // Valid owner (current slotGen) or unguarded call (null) succeeds normally
        assertTrue(guardedStopPlaybackOnly(expectedPushSlotGen = pushSlotGen, keepTurnOpen = true))
        assertEquals(12L, ttsGeneration)
        assertFalse(sseTurnDone)
        assertTrue(guardedStopPlaybackOnly(expectedPushSlotGen = null, keepTurnOpen = false))
        assertEquals(13L, ttsGeneration)
        assertTrue(sseTurnDone)
    }

    // Scenario 13 (P1-1): Tentative listening activity rolls back on rejection vs locks on confirmed dialog activity
    @Test
    fun scenario13_tentativeListeningRollbackRestoresClockWhileConfirmedActivityLocksIt() {
        var now = 0L
        val gate = ProactivePushIdleGate(nowMs = { now })
        gate.markDialogActivity(0L)

        // At t=28s, bystander speech / empty ASR triggers tentative VAD + partial updates
        now = 28_000L
        gate.markTentativeVadSpeech(now)
        now = 28_400L
        gate.markTentativeListeningActivity(now)
        assertEquals(28_400L, gate.lastDialogActivityAtMs)
        assertEquals(28_000L, gate.lastVadSpeechAtMs)

        // At t=29s, voiceprint rejection / nav filter / empty ASR rolls back tentative activity
        now = 29_000L
        assertTrue(gate.rollbackTentativeListeningActivity())
        assertEquals(0L, gate.lastDialogActivityAtMs)
        assertEquals(0L, gate.lastVadSpeechAtMs)
        // Idempotent second rollback returns false
        assertFalse(gate.rollbackTentativeListeningActivity())

        // Proactive push still honors original 30s deadline (29.9s suppress 100ms, 30.0s allow)
        now = 29_900L
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(retryAfterMs = 100L),
            gate.evaluateGate(idleSnapshot(gate), now)
        )
        now = 30_000L
        assertEquals(
            ProactivePushIdleGate.GateDecision.AllowNow,
            gate.evaluateGate(idleSnapshot(gate), now)
        )

        // Contrast 1: real submission via markDialogActivity() locks timestamp so rollback is a no-op
        gate.resetForSessionSwitch(0L)
        now = 28_000L
        gate.markTentativeVadSpeech(now)
        gate.markTentativeListeningActivity(28_200L)
        gate.markDialogActivity(28_000L)
        now = 29_000L
        assertFalse(gate.rollbackTentativeListeningActivity())
        assertEquals(28_000L, gate.lastDialogActivityAtMs)
        now = 57_900L
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(retryAfterMs = 100L),
            gate.evaluateGate(idleSnapshot(gate), now)
        )
        now = 58_000L
        assertEquals(
            ProactivePushIdleGate.GateDecision.AllowNow,
            gate.evaluateGate(idleSnapshot(gate), now)
        )

        // Contrast 2: markBargeIn() also clears tentative state and locks new timestamp
        gate.resetForSessionSwitch(0L)
        gate.markTentativeVadSpeech(28_000L)
        gate.markBargeIn(28_500L)
        assertFalse(gate.rollbackTentativeListeningActivity())
        assertEquals(28_500L, gate.lastDialogActivityAtMs)

        // Contrast 3: onSpeechTurnEnded(DIALOG_TURN / GREETING) clears tentative state and locks timestamp
        gate.resetForSessionSwitch(0L)
        gate.markTentativeVadSpeech(28_000L)
        gate.setActiveSpeechOrigin(ProactivePushIdleGate.ActiveSpeechOrigin.DIALOG_TURN)
        gate.onSpeechTurnEnded(now = 29_000L)
        assertFalse(gate.rollbackTentativeListeningActivity())
        assertEquals(29_000L, gate.lastDialogActivityAtMs)
    }

    // Scenario 14 (P2-3): VAD-only Level-1 block returns exact remaining VAD window instead of 30s
    @Test
    fun scenario14_vadOnlyHardBlockReturnsRemainingVadWindowInsteadOfIdleGateMs() {
        var now = 0L
        val gate = ProactivePushIdleGate(nowMs = { now })
        gate.markDialogActivity(0L)

        // Dialog already idle for 35s, with a transient VAD pulse 400ms ago and no other blockers
        now = 35_000L
        val decision = gate.evaluateGate(
            idleSnapshot(gate, lastVadSpeechAtMs = 34_600L),
            now
        )
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(retryAfterMs = 1_100L),
            decision
        )

        // Once 1500ms VAD window expires, push is allowed immediately
        now = 36_100L
        assertEquals(
            ProactivePushIdleGate.GateDecision.AllowNow,
            gate.evaluateGate(idleSnapshot(gate, lastVadSpeechAtMs = 34_600L), now)
        )

        // When another Level-1 blocker (hasActiveDialogTurn) is also active, still backs off to idleGateMs
        now = 35_000L
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(retryAfterMs = ProactivePushIdleGate.DEFAULT_PROACTIVE_IDLE_GATE_MS),
            gate.evaluateGate(idleSnapshot(gate, lastVadSpeechAtMs = 34_600L, hasActiveDialogTurn = true), now)
        )
    }

    // Scenario 15: hasDecision == true main_session push strictly obeys the 30s Level-2 idle gate
    @Test
    fun scenario15_hasDecisionMainSessionPushObeys30sIdleGate() {
        var now = 10_000L
        val gate = ProactivePushIdleGate(nowMs = { now })
        gate.markDialogActivity(now)

        val decisionEv = makeEvent(
            key = "c1:9:decision",
            wtPid = 1001L,
            convId = "c1",
            summary = "发现方案A与方案B，需要你决定",
            source = ProactivePushIdleGate.SOURCE_MAIN_SESSION,
            fromVoiceDispatch = true,
            hasDecision = true
        )
        assertFalse(ProactivePushIdleGate.isDirectMainSyncReply(decisionEv, "concierge"))
        assertFalse(
            ProactivePushIdleGate.isDirectMainSyncReply(
                decisionEv,
                ProactivePushIdleGate.ENGINE_DIRECT_MAIN
            )
        )
        assertTrue(gate.enqueue(decisionEv, 1L, "concierge", true, now).accepted)

        // 29.9s after dialog activity -> strictly suppressed with 100ms remaining
        now = 39_900L
        val isDirect = ProactivePushIdleGate.isDirectMainSyncReply(decisionEv, "concierge")
        assertEquals(
            ProactivePushIdleGate.GateDecision.Suppress(retryAfterMs = 100L),
            gate.evaluateGate(idleSnapshot(gate, isDirectMainSyncReply = isDirect), now)
        )

        // 30.0s -> allowed and peek returns the decision event
        now = 40_000L
        assertEquals(
            ProactivePushIdleGate.GateDecision.AllowNow,
            gate.evaluateGate(idleSnapshot(gate, isDirectMainSyncReply = isDirect), now)
        )
        val peeked = gate.pruneAndPeekNext(1L, 1001L, "concierge", true, now).candidate
        assertNotNull(peeked)
        assertTrue(peeked!!.event.hasDecision)
        assertEquals("c1:9:decision", peeked.event.messageKey)
    }
}
