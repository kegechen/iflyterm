package io.qzz.ifly.agychat.voice

import io.qzz.ifly.agychat.SlashCompletionHelper
import io.qzz.ifly.agychat.data.AgySlashCommand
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
    fun freeThinkingMode_completeSentenceCommitsWithoutPenaltyWhileShortOrTailExtends() {
        val completeUtterance = "我想先把语音模块重构一下。"
        assertFalse(
            "Standard mode treats trailing period as complete",
            VoiceTurnController.looksIncomplete(completeUtterance, freeThinkingMode = false)
        )
        assertFalse(
            "Free-thinking mode must commit complete declarative sentence (>=6 chars, no incomplete tail) without +850ms penalty",
            VoiceTurnController.looksIncomplete(completeUtterance, freeThinkingMode = true)
        )

        // Short fragment (<6 effective chars) with period still stays conservative in free-thinking mode
        val shortFragment = "先看一下。"
        assertTrue(
            "Short fragment (<6 chars) with period remains incomplete in free-thinking mode",
            VoiceTurnController.looksIncomplete(shortFragment, freeThinkingMode = true)
        )
        assertFalse(
            "Short fragment with period commits in standard mode",
            VoiceTurnController.looksIncomplete(shortFragment, freeThinkingMode = false)
        )

        // Utterance ending with conjunction/comma (even with whitespace before period) stays incomplete
        val conjunctionTail = "我想把语音模块改一下，因为。"
        assertTrue(
            "Conjunction tail before period remains incomplete in free-thinking mode",
            VoiceTurnController.looksIncomplete(conjunctionTail, freeThinkingMode = true)
        )
        assertTrue(
            "Comma + space + period remains incomplete in free-thinking mode",
            VoiceTurnController.looksIncomplete("我想把语音模块改一下， 。", freeThinkingMode = true)
        )
        assertTrue(
            "5 effective chars with period still stays conservative in free-thinking mode",
            VoiceTurnController.looksIncomplete("先重构语音。", freeThinkingMode = true)
        )
        assertFalse(
            "Exactly 6 effective chars complete sentence commits in free-thinking mode",
            VoiceTurnController.looksIncomplete("先重构语音吧。", freeThinkingMode = true)
        )

        // Optimized latency constants match agreed spec
        assertEquals(1200L, VoiceWave2Logic.FREE_THINKING_DEFAULT_MS)
        assertEquals(250L, VoiceTurnController.COMMIT_BUFFER_MS)
        assertEquals(200L, VoiceTurnController.FAST_COMMAND_BUFFER_MS)
        assertEquals(850L, VoiceTurnController.INCOMPLETE_EXTENSION_MS)

        // Complete sentence waits base free-thinking silence (1200ms); short fragment adds +850ms
        val completeWait = VoiceTurnController.requiredSilenceBeforeBufferMs(
            VoiceWave2Logic.FREE_THINKING_DEFAULT_MS,
            completeUtterance,
            freeThinkingMode = true
        )
        val shortWait = VoiceTurnController.requiredSilenceBeforeBufferMs(
            VoiceWave2Logic.FREE_THINKING_DEFAULT_MS,
            shortFragment,
            freeThinkingMode = true
        )
        assertEquals(1200L, completeWait)
        assertEquals(1200L + 850L, shortWait)

        // Fast commands remain snappy even in free-thinking mode
        val fastWait = VoiceTurnController.requiredSilenceBeforeBufferMs(1200L, "确认发送", hasPendingDispatch = true, freeThinkingMode = true)
        assertEquals(VoiceTurnController.FAST_COMMAND_SILENCE_MS, fastWait)
    }

    @Test
    fun ttsBudgetPolicy_prioritizesFirstSentenceAndRespectsSystemLock() {
        // First sentence: 2.8s single attempt + first_sentence flag
        val first = VoiceWave2Logic.resolveTtsBudget(isFirstSentence = true)
        assertFalse(first.skipEdge)
        assertEquals(2800L, first.effectiveTimeoutMs)
        assertEquals(1, first.maxAttempts)
        assertTrue(first.sendFirstFlag)

        // Subsequent sentence: standard 2-attempt Edge without first flag
        val next = VoiceWave2Logic.resolveTtsBudget(isFirstSentence = false)
        assertFalse(next.skipEdge)
        assertEquals(0L, next.effectiveTimeoutMs)
        assertEquals(2, next.maxAttempts)
        assertFalse(next.sendFirstFlag)

        // Explicit farewell timeout overrides 2.8s cap while preserving first flag
        val farewell = VoiceWave2Logic.resolveTtsBudget(isFirstSentence = true, explicitTimeoutMs = 1500L)
        assertFalse(farewell.skipEdge)
        assertEquals(1500L, farewell.effectiveTimeoutMs)
        assertEquals(1, farewell.maxAttempts)
        assertTrue(farewell.sendFirstFlag)

        // Locked to system TTS skips Edge immediately
        val locked = VoiceWave2Logic.resolveTtsBudget(isFirstSentence = false, lockedToSystem = true)
        assertTrue(locked.skipEdge)
        assertEquals(0, locked.maxAttempts)
    }

    @Test
    fun ttsFailureLockTracker_locksAfterTwoConsecutiveRealFailuresAndIgnoresUserCancel() {
        val tracker = VoiceWave2Logic.VoiceTtsFailureLockTracker()
        tracker.resetForGeneration(10L)
        assertFalse(tracker.isLockedToSystem(10L))

        // Deliberate barge-in / user cancellation must NEVER count toward lockout
        assertFalse(tracker.recordEdgeFailure(10L, isUserCancellation = true))
        assertFalse(tracker.recordEdgeFailure(10L, isUserCancellation = true))
        assertEquals(0, tracker.consecutiveFailureCount(10L))
        assertFalse(tracker.isLockedToSystem(10L))

        // 1st real failure -> not locked yet; success resets consecutive count
        assertFalse(tracker.recordEdgeFailure(10L, isUserCancellation = false))
        assertEquals(1, tracker.consecutiveFailureCount(10L))
        tracker.recordEdgeSuccess(10L)
        assertEquals(0, tracker.consecutiveFailureCount(10L))

        // 2 consecutive real failures within same gen -> locks remainder of turn to system TTS
        assertFalse(tracker.recordEdgeFailure(10L, isUserCancellation = false))
        assertTrue(tracker.recordEdgeFailure(10L, isUserCancellation = false))
        assertTrue(tracker.isLockedToSystem(10L))

        // New turn generation is completely isolated and starts unlocked
        assertFalse(tracker.isLockedToSystem(11L))
        tracker.resetForGeneration(11L)
        assertFalse(tracker.isLockedToSystem(11L))
        assertEquals(0, tracker.consecutiveFailureCount(11L))

        // Out-of-order late callback from stale generation (10L) must NEVER regress/clear newer generation (11L)
        assertFalse(tracker.recordEdgeFailure(11L, isUserCancellation = false))
        assertTrue(tracker.recordEdgeFailure(11L, isUserCancellation = false))
        assertTrue(tracker.isLockedToSystem(11L))
        tracker.recordEdgeSuccess(10L)
        tracker.resetForGeneration(10L)
        tracker.recordEdgeFailure(10L, isUserCancellation = false)
        assertTrue("Stale gen=10 callbacks must not overwrite gen=11 lockout", tracker.isLockedToSystem(11L))
        assertEquals(2, tracker.consecutiveFailureCount(11L))
    }

    @Test
    fun wsSendHttpFallbackTimeout_isRaisedToTenSeconds() {
        assertEquals(10_000L, io.qzz.ifly.agychat.data.ChatSessionStore.WS_SEND_HTTP_FALLBACK_TIMEOUT_MS)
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

    @Test
    fun offlineComposerVoiceMode_strictlyOfflineAndHonestDegradation() {
        // 1. Voice Beta + offline model installed -> OFFLINE_READY
        // v1.1 redesign: "长按语音转文字" moved to bottom blank zone (`tvEmptyVoiceHoldZone`);
        // `etMessage` keeps native left-aligned placeholder for 0ms tap-to-type & native paste.
        val ready = VoiceWave2Logic.resolveOfflineComposerVoiceMode(isVoiceBeta = true, hasSherpaInstalled = true)
        assertEquals(VoiceWave2Logic.OfflineComposerVoiceMode.OFFLINE_READY, ready)
        assertEquals(
            "输入消息（/ 命令 · @ 会话）",
            VoiceWave2Logic.resolveEmptyComposerPlaceholder(ready, false, false, false, false, false)
        )
        assertEquals(
            "追加消息（/ 命令 · @ 会话）",
            VoiceWave2Logic.resolveEmptyComposerPlaceholder(ready, false, false, false, false, isMainRunning = true)
        )
        assertFalse(VoiceWave2Logic.shouldCenterEmptyComposerPlaceholder(ready, "", false, false, false, false, false))
        assertTrue(VoiceWave2Logic.shouldShowBottomVoiceHoldZone(ready, "", false, false, false, false, false))
        assertTrue(VoiceWave2Logic.shouldAllowEmptyComposerLongPressVoice(ready, "", false, false, false, false, false))
        // Empty composer with active quote hides bottom hold zone and yields to toolbar compact mic
        assertFalse(VoiceWave2Logic.shouldShowBottomVoiceHoldZone(ready, "", false, hasQuote = true, false, false, false))
        assertFalse(VoiceWave2Logic.shouldAllowEmptyComposerLongPressVoice(ready, "", false, hasQuote = true, false, false, false))
        // Empty OFFLINE_READY hides toolbar compact mic (bottom blank zone is the hold target); non-empty shows compact mic for hold-to-append
        assertFalse(VoiceWave2Logic.shouldShowCompactMicInToolbar(ready, hasPayload = false))
        assertTrue(VoiceWave2Logic.shouldShowCompactMicInToolbar(ready, hasPayload = true))
        // Whitespace-only draft ("   ") is strictly complementary: bottom blank zone hides and compact mic shows
        val spacesDraft = "   "
        assertFalse(VoiceWave2Logic.shouldShowBottomVoiceHoldZone(ready, spacesDraft, false, false, false, false, false))
        assertTrue(VoiceWave2Logic.shouldShowCompactMicInToolbar(ready, hasPayload = spacesDraft.isNotEmpty()))
        // Once user types 1 char, bottom blank zone hides to make room for Polish / Queue-Steer tools
        assertFalse(VoiceWave2Logic.shouldShowBottomVoiceHoldZone(ready, "a", false, false, false, false, false))
        assertFalse(VoiceWave2Logic.shouldAllowEmptyComposerLongPressVoice(ready, "a", false, false, false, false, false))

        // 2. Voice Beta without downloaded model -> honest standard placeholder + mic icon to open download
        val needDl = VoiceWave2Logic.resolveOfflineComposerVoiceMode(isVoiceBeta = true, hasSherpaInstalled = false)
        assertEquals(VoiceWave2Logic.OfflineComposerVoiceMode.NEEDS_MODEL_DOWNLOAD, needDl)
        assertEquals(
            "输入消息（/ 命令 · @ 会话）",
            VoiceWave2Logic.resolveEmptyComposerPlaceholder(needDl, false, false, false, false, false)
        )
        assertFalse(VoiceWave2Logic.shouldCenterEmptyComposerPlaceholder(needDl, "", false, false, false, false, false))
        assertFalse(VoiceWave2Logic.shouldShowBottomVoiceHoldZone(needDl, "", false, false, false, false, false))
        assertTrue(VoiceWave2Logic.shouldShowCompactMicInToolbar(needDl, hasPayload = false))

        // 3. Standard flavor -> UNAVAILABLE, zero misleading voice placeholder or mic button
        val std = VoiceWave2Logic.resolveOfflineComposerVoiceMode(isVoiceBeta = false, hasSherpaInstalled = true)
        assertEquals(VoiceWave2Logic.OfflineComposerVoiceMode.UNAVAILABLE, std)
        assertEquals(
            "输入消息（/ 命令 · @ 会话）",
            VoiceWave2Logic.resolveEmptyComposerPlaceholder(std, false, false, false, false, false)
        )
        assertFalse(VoiceWave2Logic.shouldShowBottomVoiceHoldZone(std, "", false, false, false, false, false))
        assertFalse(VoiceWave2Logic.shouldShowCompactMicInToolbar(std, hasPayload = false))
        assertFalse(VoiceWave2Logic.shouldShowCompactMicInToolbar(std, hasPayload = true))
    }

    @Test
    fun polishLoadingSubtitle_twoTierStyleAwareAndSanitizedErrorCopy() {
        assertEquals("正在提炼关键信息并梳理结构…", VoiceWave2Logic.polishLoadingSubtitle("structured", 0L))
        assertEquals("正在提炼关键信息并梳理结构…", VoiceWave2Logic.polishLoadingSubtitle("structured", 2999L))
        assertEquals("内容较丰富，正在完善细节与约束…", VoiceWave2Logic.polishLoadingSubtitle("structured", 3000L))
        assertEquals("正在精简冗余表达并提炼要点…", VoiceWave2Logic.polishLoadingSubtitle("concise", 500L))
        assertEquals("正在进一步凝练表达，请稍候…", VoiceWave2Logic.polishLoadingSubtitle("concise", 3500L))

        val errors = listOf(
            VoiceWave2Logic.mapPolishError(422, "forbidden_command"),
            VoiceWave2Logic.mapPolishError(429, "rate_limited", retryAfterSec = 8),
            VoiceWave2Logic.mapPolishError(503, "voice_llm_unavailable"),
            VoiceWave2Logic.mapPolishError(504, "upstream_timeout"),
            VoiceWave2Logic.mapPolishError(0, "client_timeout"),
            VoiceWave2Logic.mapPolishError(502, "upstream_error", rawError = "EOFException: raw stack"),
            VoiceWave2Logic.mapPolishError(400, "input_too_long")
        )
        val banned = listOf("口水词", "润色", "纠偏", "原文听写", "轻量整理模型", "Exception", "EOF")
        for (e in errors) {
            for (b in banned) {
                assertFalse("Polish error must not contain '$b': ${e.message}", e.message.contains(b))
            }
        }
    }

    @Test
    fun runningSendBarS1b_visibilityModeAndSafeResetContract() {
        // Idle -> hidden & reset to QUEUE
        val idle = VoiceWave2Logic.resolveRunningSendBarState(
            isMainRunning = false,
            hasPayload = true,
            boundPid = 123L,
            isSending = false,
            isImportingImages = false,
            isDictating = false,
            selectedMode = VoiceWave2Logic.RunningSendMode.STEER
        )
        assertFalse(idle.visible)
        assertEquals(VoiceWave2Logic.RunningSendMode.QUEUE, idle.mode)

        // Running with empty composer -> hidden (stop button shown instead)
        val runningEmpty = VoiceWave2Logic.resolveRunningSendBarState(
            isMainRunning = true,
            hasPayload = false,
            boundPid = 123L,
            isSending = false,
            isImportingImages = false,
            isDictating = false,
            selectedMode = VoiceWave2Logic.RunningSendMode.STEER
        )
        assertFalse(runningEmpty.visible)

        // Running with payload in default QUEUE mode
        val queueState = VoiceWave2Logic.resolveRunningSendBarState(
            isMainRunning = true,
            hasPayload = true,
            boundPid = 123L,
            isSending = false,
            isImportingImages = false,
            isDictating = false,
            selectedMode = VoiceWave2Logic.RunningSendMode.QUEUE
        )
        assertTrue(queueState.visible)
        assertEquals(VoiceWave2Logic.RunningSendMode.QUEUE, queueState.mode)
        assertEquals("AI 运行中 · 发送方式", queueState.headerText)
        assertEquals("排队", queueState.primaryButtonLabel)

        // Running with payload switched to STEER mode
        val steerState = VoiceWave2Logic.resolveRunningSendBarState(
            isMainRunning = true,
            hasPayload = true,
            boundPid = 123L,
            isSending = false,
            isImportingImages = false,
            isDictating = false,
            selectedMode = VoiceWave2Logic.RunningSendMode.STEER
        )
        assertTrue(steerState.visible)
        assertEquals(VoiceWave2Logic.RunningSendMode.STEER, steerState.mode)
        assertEquals("AI 运行中 · 立即插话引导", steerState.headerText)
        assertEquals("引导", steerState.primaryButtonLabel)

        // Dictating hides the bar so hold-to-speak stays unobstructed
        val dictatingState = VoiceWave2Logic.resolveRunningSendBarState(
            isMainRunning = true,
            hasPayload = true,
            boundPid = 123L,
            isSending = false,
            isImportingImages = false,
            isDictating = true,
            selectedMode = VoiceWave2Logic.RunningSendMode.STEER
        )
        assertFalse(dictatingState.visible)
    }

    @Test
    fun slashCompletion_supportsFullWidthChineseSlashAndNormalizesReplacement() {
        assertEquals("/review", SlashCompletionHelper.normalizeLeadingSlash("／review"))
        assertEquals("/btw hello", SlashCompletionHelper.normalizeLeadingSlash("  ／btw hello"))
        assertEquals("hello", SlashCompletionHelper.normalizeLeadingSlash("hello"))

        val catalog = listOf(
            AgySlashCommand(name = "review", command = "/review", title = "代码评审", description = "评审改动", category = "builtin"),
            AgySlashCommand(name = "btw", command = "/btw", title = "旁路问答", description = "不打断主会话", category = "builtin")
        )
        val allOnFullWidth = SlashCompletionHelper.resolveSuggestions("／", catalog)
        assertTrue(allOnFullWidth != null && allOnFullWidth.rows.size == 2)
        assertTrue(allOnFullWidth!!.rows.all { it.replacementText.startsWith("/") })

        val filtered = SlashCompletionHelper.resolveSuggestions("／rev", catalog)
        assertTrue(filtered != null && filtered.rows.size == 1)
        assertEquals("/review", filtered!!.rows[0].replacementText)
    }

    @Test
    fun bargeInSensitivityLabels_unifiedAcrossSettingsAndSummary() {
        assertEquals("防误触", VoiceBargeInConfig.BargeInSensitivity.CONSERVATIVE.displayLabel)
        assertEquals("均衡", VoiceBargeInConfig.BargeInSensitivity.DEFAULT.displayLabel)
        assertEquals("灵敏", VoiceBargeInConfig.BargeInSensitivity.FLEXIBLE.displayLabel)
    }

    @Test
    fun emptyComposerZeroShiftTouchStateMachine_coversInterceptTapDragHoldAndCancel() {
        // Intercept ACTION_DOWN whenever eligible and IME is not already open on focused EditText
        assertTrue(VoiceWave2Logic.shouldInterceptEmptyComposerDown(eligible = true, hasFocus = false, isImeVisible = false))
        assertTrue(VoiceWave2Logic.shouldInterceptEmptyComposerDown(eligible = true, hasFocus = true, isImeVisible = false))
        assertTrue(VoiceWave2Logic.shouldInterceptEmptyComposerDown(eligible = true, hasFocus = false, isImeVisible = true))
        assertFalse(VoiceWave2Logic.shouldInterceptEmptyComposerDown(eligible = true, hasFocus = true, isImeVisible = true))
        assertFalse(VoiceWave2Logic.shouldInterceptEmptyComposerDown(eligible = false, hasFocus = false, isImeVisible = false))

        // Quick tap (<220ms & <18dp) on intercepted empty box -> focus + pop IME
        assertEquals(
            VoiceWave2Logic.EmptyComposerTouchUpOutcome.TAP_TO_TYPE,
            VoiceWave2Logic.resolveEmptyComposerTouchUp(
                holdRecordingActive = false,
                dictationCancelArmed = false,
                isActionCancel = false,
                interceptedDown = true,
                heldMs = 120L,
                movedBeyondSlop = false
            )
        )
        // Dragged beyond 18dp before 220ms -> NOOP (no accidental IME pop)
        assertEquals(
            VoiceWave2Logic.EmptyComposerTouchUpOutcome.NOOP,
            VoiceWave2Logic.resolveEmptyComposerTouchUp(
                holdRecordingActive = false,
                dictationCancelArmed = false,
                isActionCancel = false,
                interceptedDown = true,
                heldMs = 100L,
                movedBeyondSlop = true
            )
        )
        // ACTION_CANCEL before hold -> NOOP
        assertEquals(
            VoiceWave2Logic.EmptyComposerTouchUpOutcome.NOOP,
            VoiceWave2Logic.resolveEmptyComposerTouchUp(
                holdRecordingActive = false,
                dictationCancelArmed = false,
                isActionCancel = true,
                interceptedDown = true,
                heldMs = 80L,
                movedBeyondSlop = false
            )
        )
        // Hold >=220ms started dictation -> release finishes dictation
        assertEquals(
            VoiceWave2Logic.EmptyComposerTouchUpOutcome.FINISH_DICTATION,
            VoiceWave2Logic.resolveEmptyComposerTouchUp(
                holdRecordingActive = true,
                dictationCancelArmed = false,
                isActionCancel = false,
                interceptedDown = true,
                heldMs = 1500L,
                movedBeyondSlop = false
            )
        )
        // Hold + swipe-up cancel armed -> release cancels dictation
        assertEquals(
            VoiceWave2Logic.EmptyComposerTouchUpOutcome.CANCEL_DICTATION,
            VoiceWave2Logic.resolveEmptyComposerTouchUp(
                holdRecordingActive = true,
                dictationCancelArmed = true,
                isActionCancel = false,
                interceptedDown = true,
                heldMs = 1500L,
                movedBeyondSlop = false
            )
        )
    }

    @Test
    fun bottomThumbHoldZoneStateMachine_hysteresisPreparingReleaseAndCountdownWarn() {
        assertEquals(110L, VoiceWave2Logic.BOTTOM_VOICE_HOLD_MS)
        assertEquals(16f, VoiceWave2Logic.BOTTOM_VOICE_HOLD_SLOP_DP)

        // 12dp cancel hysteresis: trigger >= 48dp, release < 36dp
        assertFalse(VoiceWave2Logic.resolveHoldCancelArmed(currentlyArmed = false, upwardDragDp = 47.9f))
        assertTrue(VoiceWave2Logic.resolveHoldCancelArmed(currentlyArmed = false, upwardDragDp = 48.0f))
        assertTrue(VoiceWave2Logic.resolveHoldCancelArmed(currentlyArmed = true, upwardDragDp = 40.0f))
        assertTrue(VoiceWave2Logic.resolveHoldCancelArmed(currentlyArmed = true, upwardDragDp = 36.0f))
        assertFalse(VoiceWave2Logic.resolveHoldCancelArmed(currentlyArmed = true, upwardDragDp = 35.9f))

        // Short tap (<110ms & <16dp) -> pulse feedback only (no IME pop)
        assertEquals(
            VoiceWave2Logic.BottomHoldReleaseAction.SHORT_TAP_PULSE,
            VoiceWave2Logic.resolveBottomHoldRelease(
                holdRecordingActive = false,
                captureReady = false,
                dictationCancelArmed = false,
                isActionCancel = false,
                heldMs = 80L,
                movedBeyondSlop = false
            )
        )
        // Dragged beyond slop before 110ms -> NOOP
        assertEquals(
            VoiceWave2Logic.BottomHoldReleaseAction.NOOP,
            VoiceWave2Logic.resolveBottomHoldRelease(
                holdRecordingActive = false,
                captureReady = false,
                dictationCancelArmed = false,
                isActionCancel = false,
                heldMs = 80L,
                movedBeyondSlop = true
            )
        )
        // Released during PREPARING (<600ms) -> silent cancel + gentle prepare toast
        assertEquals(
            VoiceWave2Logic.BottomHoldReleaseAction.CANCEL_SHOW_PREPARE_HINT,
            VoiceWave2Logic.resolveBottomHoldRelease(
                holdRecordingActive = true,
                captureReady = false,
                dictationCancelArmed = false,
                isActionCancel = false,
                heldMs = 350L,
                movedBeyondSlop = false
            )
        )
        // Released during PREPARING (>=600ms) -> silent cancel without toast
        assertEquals(
            VoiceWave2Logic.BottomHoldReleaseAction.CANCEL_SILENT_PREPARING,
            VoiceWave2Logic.resolveBottomHoldRelease(
                holdRecordingActive = true,
                captureReady = false,
                dictationCancelArmed = false,
                isActionCancel = false,
                heldMs = 700L,
                movedBeyondSlop = false
            )
        )
        // Released after captureReady -> finish & transcribe
        assertEquals(
            VoiceWave2Logic.BottomHoldReleaseAction.FINISH_TRANSCRIBE,
            VoiceWave2Logic.resolveBottomHoldRelease(
                holdRecordingActive = true,
                captureReady = true,
                dictationCancelArmed = false,
                isActionCancel = false,
                heldMs = 1500L,
                movedBeyondSlop = false
            )
        )
        // Swipe-up cancel armed -> explicit cancel
        assertEquals(
            VoiceWave2Logic.BottomHoldReleaseAction.CANCEL_EXPLICIT,
            VoiceWave2Logic.resolveBottomHoldRelease(
                holdRecordingActive = true,
                captureReady = true,
                dictationCancelArmed = true,
                isActionCancel = false,
                heldMs = 1500L,
                movedBeyondSlop = false
            )
        )

        // ACTION_CANCEL while recording -> explicit cancel
        assertEquals(
            VoiceWave2Logic.BottomHoldReleaseAction.CANCEL_EXPLICIT,
            VoiceWave2Logic.resolveBottomHoldRelease(
                holdRecordingActive = true,
                captureReady = true,
                dictationCancelArmed = false,
                isActionCancel = true,
                heldMs = 900L,
                movedBeyondSlop = false
            )
        )

        // 120s local STT warning appears strictly from 110s onward
        assertEquals(0, VoiceWave2Logic.resolveLocalSttWarnRemainingSec(0))
        assertEquals(0, VoiceWave2Logic.resolveLocalSttWarnRemainingSec(109))
        assertEquals(10, VoiceWave2Logic.resolveLocalSttWarnRemainingSec(110))
        assertEquals(1, VoiceWave2Logic.resolveLocalSttWarnRemainingSec(119))
        assertEquals(0, VoiceWave2Logic.resolveLocalSttWarnRemainingSec(120))
    }

    @Test
    fun pcmBoundedChunkQueue_buffersColdStartDropsOldestOnOverflowAndAbortsCleanly() {
        val q = VoiceWave2Logic.PcmBoundedChunkQueue(maxChunks = 3)
        assertTrue(q.offer(floatArrayOf(1f)))
        assertTrue(q.offer(floatArrayOf(2f)))
        assertTrue(q.offer(floatArrayOf(3f)))
        // 4th chunk overflows maxChunks=3 -> drops oldest (1f) without blocking
        assertTrue(q.offer(floatArrayOf(4f)))
        assertEquals(1, q.droppedOldestCount)
        assertEquals(3, q.size())

        q.markEndOfStream()
        assertFalse("Offer after EOF must be rejected", q.offer(floatArrayOf(5f)))

        val drained = mutableListOf<Float>()
        while (true) {
            when (val r = q.takeNext(timeoutMs = 10L)) {
                is VoiceWave2Logic.PcmBoundedChunkQueue.PollResult.Chunk -> drained.add(r.samples[0])
                VoiceWave2Logic.PcmBoundedChunkQueue.PollResult.EndOfStream -> break
                else -> throw AssertionError("Unexpected poll result: $r")
            }
        }
        assertEquals(listOf(2f, 3f, 4f), drained)

        // Abort clears queued chunks immediately and wakes consumer with Aborted
        val q2 = VoiceWave2Logic.PcmBoundedChunkQueue(maxChunks = 4)
        assertTrue(q2.offer(floatArrayOf(9f)))
        q2.abort()
        assertEquals(0, q2.size())
        assertEquals(VoiceWave2Logic.PcmBoundedChunkQueue.PollResult.Aborted, q2.takeNext(timeoutMs = 10L))
        assertFalse(q2.offer(floatArrayOf(10f)))

        // Concurrent producer + consumer catch-up verifies zero lost frames across threads
        val q3 = VoiceWave2Logic.PcmBoundedChunkQueue(maxChunks = 64)
        val total = 40
        val producer = Thread {
            for (i in 1..total) {
                q3.offer(floatArrayOf(i.toFloat()))
                if (i % 10 == 0) Thread.sleep(2L)
            }
            q3.markEndOfStream()
        }
        producer.start()
        val received = mutableListOf<Int>()
        while (true) {
            when (val r = q3.takeNext(timeoutMs = 200L)) {
                is VoiceWave2Logic.PcmBoundedChunkQueue.PollResult.Chunk -> received.add(r.samples[0].toInt())
                VoiceWave2Logic.PcmBoundedChunkQueue.PollResult.EndOfStream -> break
                VoiceWave2Logic.PcmBoundedChunkQueue.PollResult.Timeout -> continue
                VoiceWave2Logic.PcmBoundedChunkQueue.PollResult.Aborted -> throw AssertionError("Unexpected abort")
            }
        }
        producer.join(2000L)
        assertEquals((1..total).toList(), received)
    }

    @Test
    fun dictationEngineCacheKeyTailSilenceAndAudioNormalization_matchSpec() {
        // Tail silence >= 500ms (default 600ms = 9600 samples @ 16kHz > 480ms Zipformer chunk)
        assertEquals(9600, VoiceWave2Logic.tailSilenceSampleCount(16000))
        assertEquals(8000, VoiceWave2Logic.tailSilenceSampleCount(16000, minSilenceMs = 200)) // clamped >= 500ms

        val k1 = VoiceWave2Logic.buildDictationEngineCacheKey(
            packId = "zh-zipformer",
            encoderPath = "/models/encoder.onnx",
            encoderLastModified = 1000L,
            hotwordsPath = "/hw/hw_v2_a.txt",
            hotwordsLength = 128L,
            hotwordsLastModified = 2000L
        )
        val kSame = VoiceWave2Logic.buildDictationEngineCacheKey(
            packId = " zh-zipformer ",
            encoderPath = "/models/encoder.onnx",
            encoderLastModified = 1000L,
            hotwordsPath = "/hw/hw_v2_a.txt",
            hotwordsLength = 128L,
            hotwordsLastModified = 2000L
        )
        val kDiffPack = k1.copy(packId = "bilingual-zipformer")
        val kDiffHw = VoiceWave2Logic.buildDictationEngineCacheKey(
            packId = "zh-zipformer",
            encoderPath = "/models/encoder.onnx",
            encoderLastModified = 1000L,
            hotwordsPath = "/hw/hw_v2_a.txt",
            hotwordsLength = 256L,
            hotwordsLastModified = 2500L
        )
        val kDiffBpe = k1.copy(bpeVocabLastModified = 3000L)
        val kDiffScore = k1.copy(hotwordsScore = 2.5f)
        assertEquals(k1, kSame)
        assertFalse(k1 == kDiffPack)
        assertFalse(k1 == kDiffHw)
        assertFalse(k1 == kDiffBpe)
        assertFalse(k1 == kDiffScore)
        assertFalse(k1.enableVad)

        // Audio dBFS normalization: silence/noise floor snaps to 0, speech rises monotonically, NaN safe
        assertEquals(0f, VoiceWave2Logic.normalizeAudioRmsPeak(0f, 0f), 0.0001f)
        assertEquals(0f, VoiceWave2Logic.normalizeAudioRmsPeak(Float.NaN, Float.POSITIVE_INFINITY), 0.0001f)
        val quiet = VoiceWave2Logic.normalizeAudioRmsPeak(0.02f, 0.04f)
        val loud = VoiceWave2Logic.normalizeAudioRmsPeak(0.20f, 0.45f)
        assertTrue("Quiet speech ($quiet) should be > 0", quiet > 0f)
        assertTrue("Loud speech ($loud) should exceed quiet ($quiet)", loud > quiet)
        assertTrue("Normalized level must clamp <= 1.0", loud <= 1f)
    }

    @Test
    fun warmDictationEnginePool_blocks2xRamRaceOnMidInitPendingReleaseAndCancelledInit() {
        val dummyFile = java.io.File("dummy.onnx")
        val dummyFiles = VoicePluginEngine.InstalledModelFiles(
            vadModelFile = dummyFile,
            encoderFile = dummyFile,
            decoderFile = dummyFile,
            joinerFile = dummyFile,
            tokensFile = dummyFile
        )
        val key = VoiceWave2Logic.buildDictationEngineCacheKey(
            packId = "zh-zipformer",
            encoderPath = "dummy.onnx",
            encoderLastModified = 1L,
            hotwordsPath = null,
            hotwordsLength = 0L,
            hotwordsLastModified = 0L
        )

        // Scenario 1: releaseCachedEngine(awaitMs) arrives during cold initialize() ->
        // poolInUse MUST stay true until returnWarmEngine(), AND releaseCachedEngine(awaitMs) MUST NOT
        // return before engine.release() has finished (FIFO ordering guaranteed before notifyAll).
        val initEntered = java.util.concurrent.CountDownLatch(1)
        val allowInitFinish = java.util.concurrent.CountDownLatch(1)
        val leaseAcquired = java.util.concurrent.CountDownLatch(1)
        val allowTurnReturn = java.util.concurrent.CountDownLatch(1)
        val releaseCompleted = java.util.concurrent.atomic.AtomicBoolean(false)
        val releaseCount = java.util.concurrent.atomic.AtomicInteger(0)

        val fakeEngine1 = object : VoicePluginEngine {
            override fun isRuntimeAvailable(): Boolean = true
            override fun initialize(files: VoicePluginEngine.InstalledModelFiles, sampleRate: Int, enableVad: Boolean) {
                initEntered.countDown()
                allowInitFinish.await(2, java.util.concurrent.TimeUnit.SECONDS)
            }
            override fun feedAudio(samples: FloatArray, sampleRate: Int) = VoicePluginEngine.FeedResult(false, "", false)
            override fun detectSpeechOnly(samples: FloatArray) = false
            override fun finishAndResetUtterance() = ""
            override fun resetUtterance() = Unit
            override fun release() {
                Thread.sleep(80L) // simulate native JNI teardown latency
                releaseCount.incrementAndGet()
                releaseCompleted.set(true)
            }
        }
        val pool = WarmDictationEnginePool(engineFactory = { fakeEngine1 })

        val workerErr = java.util.concurrent.atomic.AtomicReference<Throwable?>(null)
        val worker = Thread {
            try {
                val lease = pool.acquireWarmEngine(key, dummyFiles, 16000) { false }
                assertTrue("Lease must stay cachedSlot=true even when pendingPoolRelease fired mid-init", lease.cachedSlot)
                assertTrue("poolInUse must remain true while lease is active", pool.isPoolInUseForTest())
                leaseAcquired.countDown()
                allowTurnReturn.await(2, java.util.concurrent.TimeUnit.SECONDS)
                pool.returnWarmEngine(lease, keepInCache = true)
            } catch (t: Throwable) {
                workerErr.set(t)
            }
        }
        worker.start()
        assertTrue(initEntered.await(2, java.util.concurrent.TimeUnit.SECONDS))

        // VoiceSessionService calls releaseCachedEngine(awaitMs = 1500L) while cold init is in flight
        val releaserDone = java.util.concurrent.CountDownLatch(1)
        val releasedObservedAtReleaserExit = java.util.concurrent.atomic.AtomicBoolean(false)
        val releaser = Thread {
            pool.releaseCachedEngine(awaitMs = 1500L)
            releasedObservedAtReleaserExit.set(releaseCompleted.get())
            releaserDone.countDown()
        }
        releaser.start()
        Thread.sleep(50L) // ensure releaser entered wait loop with pendingPoolRelease = true

        // Let cold init complete; releaser MUST still be blocked while worker holds the lease!
        allowInitFinish.countDown()
        assertTrue(leaseAcquired.await(2, java.util.concurrent.TimeUnit.SECONDS))
        assertFalse("releaseCachedEngine(awaitMs) must wait while active turn holds engine", releaserDone.await(60, java.util.concurrent.TimeUnit.MILLISECONDS))

        // Now turn ends and returns engine -> releaser wakes, drains FIFO releaseExecutor, and sees release completed!
        allowTurnReturn.countDown()
        assertTrue(releaserDone.await(2, java.util.concurrent.TimeUnit.SECONDS))
        worker.join(2000L)
        assertEquals(null, workerErr.get())
        assertTrue("releaseCachedEngine(awaitMs) must observe engine.release() completed before returning", releasedObservedAtReleaserExit.get())
        assertEquals(1, releaseCount.get())
        assertFalse(pool.isPoolInUseForTest())
        assertFalse(pool.hasCachedEngineForTest())

        // Scenario 2: Turn becomes cancelled right after cold initialize() finishes ->
        // fresh.release() runs synchronously BEFORE poolInUse resets and throws CancellationException.
        val cancelled = java.util.concurrent.atomic.AtomicBoolean(false)
        val cancelReleaseCount = java.util.concurrent.atomic.AtomicInteger(0)
        val fakeEngine2 = object : VoicePluginEngine {
            override fun isRuntimeAvailable(): Boolean = true
            override fun initialize(files: VoicePluginEngine.InstalledModelFiles, sampleRate: Int, enableVad: Boolean) {
                cancelled.set(true)
            }
            override fun feedAudio(samples: FloatArray, sampleRate: Int) = VoicePluginEngine.FeedResult(false, "", false)
            override fun detectSpeechOnly(samples: FloatArray) = false
            override fun finishAndResetUtterance() = ""
            override fun resetUtterance() = Unit
            override fun release() {
                cancelReleaseCount.incrementAndGet()
            }
        }
        val pool2 = WarmDictationEnginePool(engineFactory = { fakeEngine2 })
        var threwCancel = false
        try {
            pool2.acquireWarmEngine(key, dummyFiles, 16000) { cancelled.get() }
        } catch (_: kotlinx.coroutines.CancellationException) {
            threwCancel = true
        }
        assertTrue("acquireWarmEngine must throw CancellationException when cancelled post-init", threwCancel)
        assertEquals(1, cancelReleaseCount.get())
        assertFalse(pool2.isPoolInUseForTest())
        assertFalse(pool2.hasCachedEngineForTest())
    }
}
