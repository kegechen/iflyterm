package io.qzz.ifly.agychat.voice

import io.qzz.ifly.agychat.data.VoiceAuthOption
import io.qzz.ifly.agychat.data.VoiceFocusStateEvent
import io.qzz.ifly.agychat.data.VoicePendingAuthSummary
import io.qzz.ifly.agychat.data.VoicePendingQuestionSummary
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class VoiceWave2LogicTest {

    @Test
    fun freeThinkingMode_periodDoesNotShortCircuitExtensionWindow() {
        val utterance = "我想先把语音模块重构一下。"
        assertFalse(
            "Standard mode treats trailing period as complete",
            VoiceTurnController.looksIncomplete(utterance, freeThinkingMode = false)
        )
        assertTrue(
            "Free-thinking mode must NOT short-circuit extension on trailing period",
            VoiceTurnController.looksIncomplete(utterance, freeThinkingMode = true)
        )
        val stdWait = VoiceTurnController.requiredSilenceBeforeBufferMs(1000L, utterance, freeThinkingMode = false)
        val freeWait = VoiceTurnController.requiredSilenceBeforeBufferMs(1500L, utterance, freeThinkingMode = true)
        assertTrue("Free-thinking silence ($freeWait) should exceed standard ($stdWait)", freeWait > stdWait)
        // Fast commands remain snappy even in free-thinking mode
        val fastWait = VoiceTurnController.requiredSilenceBeforeBufferMs(1500L, "确认发送", hasPendingDispatch = true, freeThinkingMode = true)
        assertEquals(VoiceTurnController.FAST_COMMAND_SILENCE_MS, fastWait)
    }

    @Test
    fun freeThinkingSilenceMs_clampedToSpecRange() {
        assertEquals(1200L, VoiceWave2Logic.clampFreeThinkingSilenceMs(500L))
        assertEquals(1500L, VoiceWave2Logic.clampFreeThinkingSilenceMs(1500L))
        assertEquals(2000L, VoiceWave2Logic.clampFreeThinkingSilenceMs(4500L))
    }

    @Test
    fun dictationBackend_followsTieredPriority() {
        assertEquals(
            VoiceWave2Logic.DictationBackend.SHERPA_LOCAL,
            VoiceWave2Logic.resolveDictationBackend(hasSherpaInstalled = true, hasSystemSpeechRecognizer = true, serverSttEnabled = true)
        )
        assertEquals(
            VoiceWave2Logic.DictationBackend.SYSTEM_SPEECH,
            VoiceWave2Logic.resolveDictationBackend(hasSherpaInstalled = false, hasSystemSpeechRecognizer = true, serverSttEnabled = true)
        )
        assertEquals(
            VoiceWave2Logic.DictationBackend.SERVER_STT,
            VoiceWave2Logic.resolveDictationBackend(hasSherpaInstalled = false, hasSystemSpeechRecognizer = false, serverSttEnabled = true)
        )
        assertEquals(
            VoiceWave2Logic.DictationBackend.UNAVAILABLE,
            VoiceWave2Logic.resolveDictationBackend(hasSherpaInstalled = false, hasSystemSpeechRecognizer = false, serverSttEnabled = false)
        )
    }

    @Test
    fun sse404Recovery_rebuildsOnVoiceSessionNotFoundWithBackoffAndStopsAfter3Attempts() {
        val r0 = VoiceWave2Logic.evaluateSse404Recovery(404, "voice_session_not_found", 0)
        assertTrue(r0.shouldRebuildSession)
        assertEquals(1000L, r0.delayMs)
        assertFalse(r0.stopPermanently)

        val r1 = VoiceWave2Logic.evaluateSse404Recovery(404, "voice_session_not_found", 1)
        assertTrue(r1.shouldRebuildSession)
        assertEquals(2000L, r1.delayMs)

        val r2 = VoiceWave2Logic.evaluateSse404Recovery(404, "voice_session_not_found", 2)
        assertTrue(r2.shouldRebuildSession)
        assertEquals(4000L, r2.delayMs)

        val r3 = VoiceWave2Logic.evaluateSse404Recovery(404, "voice_session_not_found", 3)
        assertFalse(r3.shouldRebuildSession)
        assertTrue(r3.stopPermanently)

        // Legacy server non-JSON 404 stops permanently without looping
        val legacy = VoiceWave2Logic.evaluateSse404Recovery(404, "", 0)
        assertFalse(legacy.shouldRebuildSession)
        assertTrue(legacy.stopPermanently)

        // HTTP 405 stops permanently
        val m405 = VoiceWave2Logic.evaluateSse404Recovery(405, "", 0)
        assertFalse(m405.shouldRebuildSession)
        assertTrue(m405.stopPermanently)
    }

    @Test
    fun authDecisionCard_failClosedForHighRiskPasswordAndNonApprovable() {
        val options = listOf(
            VoiceAuthOption(key = "trust", label = "允许", style = "primary"),
            VoiceAuthOption(key = "exit", label = "拒绝", style = "danger")
        )

        // Primary gate: voiceApprovable == false
        val blockedByFlag = VoiceWave2Logic.evaluateAuthDecisionCard(
            VoicePendingAuthSummary(
                promptId = "p1",
                kind = "tui_confirm",
                title = "rm -rf /tmp/demo",
                voiceApprovable = false,
                options = options
            )
        )
        assertFalse(blockedByFlag.showApproveButton)
        assertFalse(blockedByFlag.canApproveByVoice)
        assertEquals("blocked_high_risk", blockedByFlag.blockedReasonCode)
        assertEquals("", blockedByFlag.approveOptionKey)
        assertEquals("exit", blockedByFlag.rejectOptionKey)

        // Defense-in-depth gate: askpass / pty_secret / oauth_handoff blocked EVEN IF voiceApprovable were true
        for (hardKind in listOf("askpass", "pty_secret", "oauth_handoff")) {
            val blockedHard = VoiceWave2Logic.evaluateAuthDecisionCard(
                VoicePendingAuthSummary(
                    promptId = "p_$hardKind",
                    kind = hardKind,
                    title = "Enter password",
                    voiceApprovable = true,
                    options = options
                )
            )
            assertFalse("kind=$hardKind must never show approve button", blockedHard.showApproveButton)
            assertFalse("kind=$hardKind must never allow voice approval", blockedHard.canApproveByVoice)
            assertEquals("blocked_high_risk", blockedHard.blockedReasonCode)
        }

        // Medium/low risk approvable prompt shows both approve and reject keys
        val allowed = VoiceWave2Logic.evaluateAuthDecisionCard(
            VoicePendingAuthSummary(
                promptId = "p2",
                kind = "tui_confirm",
                title = "信任当前工作目录？",
                voiceApprovable = true,
                options = options
            )
        )
        assertTrue(allowed.showApproveButton)
        assertTrue(allowed.canApproveByVoice)
        assertEquals("trust", allowed.approveOptionKey)
        assertEquals("exit", allowed.rejectOptionKey)
    }

    @Test
    fun polishGatingAndErrorMapping_matchContract() {
        assertFalse(VoiceWave2Logic.shouldShowPolishPill(polishEnabled = false, text = "这是一段超过十五个字的测试输入内容"))
        assertFalse(VoiceWave2Logic.shouldShowPolishPill(polishEnabled = true, text = "太短了"))
        assertTrue(VoiceWave2Logic.shouldShowPolishPill(polishEnabled = true, text = "帮我把聊天页的语音听写按钮和整理预览条做好"))
        assertTrue(
            VoiceWave2Logic.shouldShowPolishPill(
                polishEnabled = true,
                text = "帮我重构一下这个模块",
                justFinishedDictationChars = 10
            )
        )
        assertFalse(VoiceWave2Logic.isPolishInputTooLong("a".repeat(2000)))
        assertTrue(VoiceWave2Logic.isPolishInputTooLong("a".repeat(2001)))

        val e422 = VoiceWave2Logic.mapPolishError(422, "forbidden_command")
        assertFalse(e422.retryable)
        assertTrue(e422.message.contains("受限"))

        val e429 = VoiceWave2Logic.mapPolishError(429, "rate_limited", retryAfterSec = 7)
        assertEquals(7, e429.cooldownSec)
        assertTrue(e429.retryable)

        val e503 = VoiceWave2Logic.mapPolishError(503, "voice_llm_unavailable")
        assertTrue(e503.shouldHidePolishEntry)

        val e504 = VoiceWave2Logic.mapPolishError(504, "upstream_timeout")
        assertTrue(e504.retryable)
    }

    @Test
    fun hotwordsReloadAndFormatting_sanitizeAndDeduplicate() {
        val items = listOf(
            VoiceWave2Logic.HotwordItem("iFlyTerm", 2.0f),
            VoiceWave2Logic.HotwordItem("iflyterm", 1.5f), // duplicate case-insensitive
            VoiceWave2Logic.HotwordItem("a", 1.5f), // too short (<2 runes)
            VoiceWave2Logic.HotwordItem("VoiceCallActivity\nInjected:9.9", 3.5f),
            VoiceWave2Logic.HotwordItem("SherpaONNX", 9.0f) // score clamped to 5.0
        )
        assertFalse(VoiceWave2Logic.shouldReloadHotwords("abc123", "abc123", items))
        assertTrue(VoiceWave2Logic.shouldReloadHotwords("abc123", "def456", items))
        assertFalse(VoiceWave2Logic.shouldReloadHotwords("abc123", "", items))

        val formatted = VoiceWave2Logic.formatSherpaHotwordsFile(items)
        val lines = formatted.lines()
        assertEquals(3, lines.size)
        assertEquals("iFlyTerm :2.0", lines[0])
        assertEquals("VoiceCallActivity Injected9.9 :3.5", lines[1])
        assertEquals("SherpaONNX :5.0", lines[2])
    }

    @Test
    fun wavEncodingAndDecisionCardPresence() {
        val pcm = ByteArray(320) { (it % 127).toByte() }
        val wav = ComposerDictationEngine.encodePcm16MonoToWav(pcm, sampleRate = 16000)
        assertEquals(44 + pcm.size, wav.size)
        assertEquals("RIFF", String(wav, 0, 4))
        assertEquals("WAVE", String(wav, 8, 4))
        assertEquals("fmt ", String(wav, 12, 4))
        assertEquals("data", String(wav, 36, 4))

        val emptyState = VoiceFocusStateEvent(wtPid = 100L)
        assertFalse(VoiceWave2Logic.hasActiveDecisionCard(emptyState))
        val qState = emptyState.copy(
            pendingQuestionSummary = VoicePendingQuestionSummary(
                questionHash = "h1",
                count = 1,
                firstQuestion = "选哪个方案？",
                isMultiSelect = false,
                options = listOf("方案 A", "方案 B")
            )
        )
        assertTrue(VoiceWave2Logic.hasActiveDecisionCard(qState))
    }

    @Test
    fun forbiddenResetCommand_blocksClearResetNewAndAllowsNormalText() {
        assertTrue(VoiceWave2Logic.isForbiddenResetCommand("/clear"))
        assertTrue(VoiceWave2Logic.isForbiddenResetCommand("  /CLEAR  "))
        assertTrue(VoiceWave2Logic.isForbiddenResetCommand("/reset now"))
        assertTrue(VoiceWave2Logic.isForbiddenResetCommand("/new\tchat"))
        assertTrue(VoiceWave2Logic.isForbiddenResetCommand("请先帮我分析一下\n  /clear"))
        assertTrue(VoiceWave2Logic.isForbiddenResetCommand("line1\r\n/reset"))
        assertFalse(VoiceWave2Logic.isForbiddenResetCommand(""))
        assertFalse(VoiceWave2Logic.isForbiddenResetCommand("请帮我清理 clear 缓存并排查 /api/reset 接口"))
        assertFalse(VoiceWave2Logic.isForbiddenResetCommand("/clearcache"))
    }
}
