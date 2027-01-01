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
        val eClientTo = VoiceWave2Logic.mapPolishError(0, "client_timeout")
        assertTrue(eClientTo.retryable)
        assertTrue(eClientTo.message.contains("超时"))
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

    @Test
    fun sherpaHotwordsSafety_rejectsBinaryBpeModelBlankUnitAndOovTokens() {
        // Binary bpe.model, empty, NUL, non-NUL control bytes, or malformed text MUST be rejected.
        assertFalse(VoiceWave2Logic.isValidTextBpeVocab("bpe.model", "▁hello -1.2\n".toByteArray()))
        assertFalse(VoiceWave2Logic.isValidTextBpeVocab("bpe.vocab", ByteArray(0)))
        assertFalse(VoiceWave2Logic.isValidTextBpeVocab("bpe.vocab", byteArrayOf(0x0A, 0x00, 0x12)))
        assertFalse(VoiceWave2Logic.isValidTextBpeVocab("bpe.vocab", "▁hello -1.2\u0001\n".toByteArray()))
        assertFalse(VoiceWave2Logic.isValidTextBpeVocab("bpe.vocab", "not a valid vocab header\n".toByteArray()))
        assertFalse(VoiceWave2Logic.isValidTextBpeVocab("bpe.vocab", "▁hello NaN\n".toByteArray()))
        assertTrue(VoiceWave2Logic.isValidTextBpeVocab("bpe.vocab", "▁hello -1.2\n▁world -2.0\n".toByteArray()))

        // NaN / Infinity scores MUST NEVER emit `:NaN` or `:Infinity`.
        val nonFiniteFormatted = VoiceWave2Logic.formatSherpaHotwordsFile(
            listOf(
                VoiceWave2Logic.HotwordItem("架构师", Float.NaN),
                VoiceWave2Logic.HotwordItem("小助手", Float.POSITIVE_INFINITY)
            )
        )
        assertEquals("架构师 :1.5\n小助手 :1.5", nonFiniteFormatted)

        val tokens = VoiceWave2Logic.parseSherpaTokensSet(
            "架 1\n构 2\n师 3\n老 4\n▁A 5\n▁IFLY 6\nTERM 7\n"
        )
        val bpeVocab = VoiceWave2Logic.parseSherpaBpeVocabTokens(
            "▁A -1.0\n▁IFLY -2.0\nTERM -2.5\n"
        )
        assertEquals(3, bpeVocab.size)
        assertTrue(VoiceWave2Logic.parseSherpaBpeVocabTokens("▁A -1.0\nmalformed\n").isEmpty())
        assertTrue(VoiceWave2Logic.parseSherpaBpeVocabTokens("▁A -1.0\u0000\n").isEmpty())

        val rawHw = "老A :2.0\n架 :2.0\n架构师 :NaN\niFlyTerm :Infinity\nOovWord99 :2.0\n"

        // Empty tokensSet MUST fail closed.
        val emptyTokens = VoiceWave2Logic.evaluateSherpaHotwordsSafety("cjkchar", false, emptySet(), rawHw)
        assertFalse(emptyTokens.enableBeamSearch)

        // Blank modelingUnit (legacy .installed.json) MUST fall back to greedy_search.
        val blankUnit = VoiceWave2Logic.evaluateSherpaHotwordsSafety("", false, tokens, rawHw)
        assertFalse(blankUnit.enableBeamSearch)

        // cjkchar+bpe without full verified bpe.vocab tokens MUST fall back to greedy_search.
        val noVocab = VoiceWave2Logic.evaluateSherpaHotwordsSafety("cjkchar+bpe", false, tokens, rawHw)
        assertFalse(noVocab.enableBeamSearch)
        assertEquals("missing_text_bpe_vocab", noVocab.reason)
        val emptyBpeVocab = VoiceWave2Logic.evaluateSherpaHotwordsSafety("cjkchar+bpe", true, tokens, rawHw, emptySet())
        assertFalse(emptyBpeVocab.enableBeamSearch)
        assertEquals("missing_text_bpe_vocab", emptyBpeVocab.reason)

        // cjkchar+bpe WITH verified bpe.vocab allows ONLY in-vocab CJK+BPE hotwords, rejecting OOV ASCII (OovWord99) & 1-char!
        val bpeOk = VoiceWave2Logic.evaluateSherpaHotwordsSafety(
            "cjkchar+bpe",
            true,
            tokens,
            "a :2.0\n老A :2.0\n架构师 :NaN\niFlyTerm :Infinity\nOovWord99 :2.0\n",
            bpeVocab
        )
        assertTrue(bpeOk.enableBeamSearch)
        assertEquals(3, bpeOk.validLineCount)
        assertEquals("老A :2.0\n架构师 :1.5\niFlyTerm :1.5", bpeOk.formattedContent)

        // cjkchar space-separates pure in-vocab CJK hotwords (>=2 chars), filters 1-char & mixed ASCII, sanitizes NaN.
        val cjkOk = VoiceWave2Logic.evaluateSherpaHotwordsSafety("cjkchar", false, tokens, rawHw)
        assertTrue(cjkOk.enableBeamSearch)
        assertEquals(1, cjkOk.validLineCount)
        assertEquals("架 构 师 :1.5", cjkOk.formattedContent)

        // All OOV hotwords safely fall back instead of passing an empty/bad file.
        val allOov = VoiceWave2Logic.evaluateSherpaHotwordsSafety("cjkchar", false, tokens, "iFlyTerm :1.5\n未知词 :2.0\n")
        assertFalse(allOov.enableBeamSearch)
    }

    @Test
    fun planAPlusComposerToolbar_hidesVoiceCallOnDraftAndCompactsPolishOnlyWhenNeeded() {
        // 1. Voice call icon shows when draft is empty, hides from the very first non-blank char, restores when cleared.
        assertTrue(
            VoiceWave2Logic.shouldShowVoiceCallButtonInComposer(
                isVoiceBeta = true,
                isMainSession = true,
                boundPid = 1234L,
                hasInstalledPack = true,
                draftText = ""
            )
        )
        assertTrue(
            VoiceWave2Logic.shouldShowVoiceCallButtonInComposer(
                isVoiceBeta = true,
                isMainSession = true,
                boundPid = 1234L,
                hasInstalledPack = true,
                draftText = "   "
            )
        )
        assertFalse(
            VoiceWave2Logic.shouldShowVoiceCallButtonInComposer(
                isVoiceBeta = true,
                isMainSession = true,
                boundPid = 1234L,
                hasInstalledPack = true,
                draftText = "a"
            )
        )
        // Guard clauses: non-beta, non-main session, unbound pid, or missing pack all hide the voice call icon.
        assertFalse(
            VoiceWave2Logic.shouldShowVoiceCallButtonInComposer(
                isVoiceBeta = false,
                isMainSession = true,
                boundPid = 1234L,
                hasInstalledPack = true,
                draftText = ""
            )
        )
        assertFalse(
            VoiceWave2Logic.shouldShowVoiceCallButtonInComposer(
                isVoiceBeta = true,
                isMainSession = false,
                boundPid = 1234L,
                hasInstalledPack = true,
                draftText = ""
            )
        )
        assertFalse(
            VoiceWave2Logic.shouldShowVoiceCallButtonInComposer(
                isVoiceBeta = true,
                isMainSession = true,
                boundPid = 0L,
                hasInstalledPack = true,
                draftText = ""
            )
        )
        assertFalse(
            VoiceWave2Logic.shouldShowVoiceCallButtonInComposer(
                isVoiceBeta = true,
                isMainSession = true,
                boundPid = 1234L,
                hasInstalledPack = false,
                draftText = ""
            )
        )

        // 2. 360dp @ 1.0x (density=3 -> 1dp=3px) with voice call hidden & steer visible:
        //    available = 624px (208dp), siblings = 324px (108dp), margin = 12px (4dp), full "整理需求" = 258px (86dp) -> needed = 594px <= 624px -> stays full "整理需求"!
        assertFalse(
            VoiceWave2Logic.shouldUseCompactPolishLabel(
                availableWidthPx = 624,
                siblingToolsWidthPx = 324,
                fullLabelWidthPx = 258,
                polishMarginStartPx = 12,
                currentlyCompact = false,
                hysteresisPx = 36
            )
        )

        // 3. 360dp @ 1.3x large font: full "整理需求" grows to 318px (106dp) -> needed = 654px > 624px -> switches to 2-char compact "整理"!
        assertTrue(
            VoiceWave2Logic.shouldUseCompactPolishLabel(
                availableWidthPx = 624,
                siblingToolsWidthPx = 324,
                fullLabelWidthPx = 318,
                polishMarginStartPx = 12,
                currentlyCompact = false,
                hysteresisPx = 36
            )
        )

        // 4. Hysteresis prevents oscillation near boundary: once compact, 670px (< 654+36=690px) stays compact; 700px restores full "整理需求".
        assertTrue(
            VoiceWave2Logic.shouldUseCompactPolishLabel(
                availableWidthPx = 670,
                siblingToolsWidthPx = 324,
                fullLabelWidthPx = 318,
                polishMarginStartPx = 12,
                currentlyCompact = true,
                hysteresisPx = 36
            )
        )
        assertFalse(
            VoiceWave2Logic.shouldUseCompactPolishLabel(
                availableWidthPx = 700,
                siblingToolsWidthPx = 324,
                fullLabelWidthPx = 318,
                polishMarginStartPx = 12,
                currentlyCompact = true,
                hysteresisPx = 36
            )
        )

        // 5. Unmeasured container (availableWidthPx <= 0) keeps current state unchanged.
        assertFalse(
            VoiceWave2Logic.shouldUseCompactPolishLabel(
                availableWidthPx = 0,
                siblingToolsWidthPx = 324,
                fullLabelWidthPx = 318,
                polishMarginStartPx = 12,
                currentlyCompact = false
            )
        )
    }

    @Test
    fun draftUndoAutoDismiss_clearsWhenComposerBecomesBlankOutsideDictation() {
        assertTrue(
            VoiceWave2Logic.shouldClearDraftUndoOnTextChange(
                isDictating = false,
                currentText = "",
                hasLocalUndo = true,
                hasServerUndoOrVisible = false
            )
        )
        assertTrue(
            VoiceWave2Logic.shouldClearDraftUndoOnTextChange(
                isDictating = false,
                currentText = "   \n ",
                hasLocalUndo = false,
                hasServerUndoOrVisible = true
            )
        )
        // Non-empty draft keeps undo banner available
        assertFalse(
            VoiceWave2Logic.shouldClearDraftUndoOnTextChange(
                isDictating = false,
                currentText = "已整理后的需求内容",
                hasLocalUndo = true,
                hasServerUndoOrVisible = true
            )
        )
        // Active dictation does not prematurely clear banner
        assertFalse(
            VoiceWave2Logic.shouldClearDraftUndoOnTextChange(
                isDictating = true,
                currentText = "",
                hasLocalUndo = true,
                hasServerUndoOrVisible = true
            )
        )
        // No undo state present -> returns false even when blank
        assertFalse(
            VoiceWave2Logic.shouldClearDraftUndoOnTextChange(
                isDictating = false,
                currentText = "",
                hasLocalUndo = false,
                hasServerUndoOrVisible = false
            )
        )
    }
}
