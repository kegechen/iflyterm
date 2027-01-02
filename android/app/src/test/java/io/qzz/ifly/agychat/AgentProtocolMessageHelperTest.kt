package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyChatItem
import io.qzz.ifly.agychat.data.RoundtableChatMeta
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pure-JVM unit tests for [AgentProtocolParser], [AgentProtocolThemes],
 * and [ChatUserNavLogic].
 */
class AgentProtocolMessageHelperTest {

    @Test
    fun parsesFirstLineProtocolAndNeverMisFoldsHumanChat() {
        val ctx = AgentProtocolParseContext(
            selfShortCode = "60b8",
            aliasMap = mapOf("3e11" to "@老A", "1827" to "@UI")
        )

        val req = AgentProtocolParser.parse(
            AgentProtocolMessageInput(
                role = "user",
                text = "[REQ-3e11-318] 聊天阅读优化\n【核心目标】\n1. 默认折叠\n[iFlyTerm 别名映射: @老A => #3e11 (wt_pid=36860)]"
            ),
            ctx
        )
        assertNotNull(req)
        assertEquals(AgentProtocolKind.REQ, req!!.kind)
        assertEquals(AgentProtocolThemeKey.REQ, req.themeKey)
        assertEquals("REQ-3e11-318", req.reqId)
        assertEquals("@老A", req.senderAlias)
        assertEquals("收到来自 @老A 的请求", req.title)
        assertTrue(req.hasFootnotes)
        assertEquals("技术附注：别名映射 (1)", req.footnoteSummary)

        // Never fold: assistant message
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", "[REQ-3e11-318] hi"), ctx))
        // Never fold: middle mention of [REQ-...]
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("user", "帮我看看 [REQ-3e11-318] 进展"), ctx))
        // Never fold: human message with only alias mapping footer
        assertNull(
            AgentProtocolParser.parse(
                AgentProtocolMessageInput("user", "问一下 @老A\n[iFlyTerm 别名映射: @老A => #3e11 (wt_pid=36860)]"),
                ctx
            )
        )
        // Never fold: voice / image / quoted reply / placeholders
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("user", "[REQ-3e11-318] hi", isVoice = true), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("user", "[REQ-3e11-318] hi", hasImages = true), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("user", "[REQ-3e11-318] hi", hasQuote = true), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("user", "[引用消息]\n[REQ-3e11-318] hi\n[/引用消息]"), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("user", "[REQ-XXXX-01] 模板示例"), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("user", "[DONE REQ-0000-00] 示例"), ctx))
    }

    @Test
    fun enforcesTagPrecedenceReworkVsPassAndCalibratedPingWcagColor() {
        val ctx = AgentProtocolParseContext(selfShortCode = "60b8", aliasMap = mapOf("3e11" to "@老A"))

        val multi = AgentProtocolParser.parse(
            AgentProtocolMessageInput("user", "[ACK REQ-3e11-314] [DONE REQ-3e11-314] 复审结论 PASS"),
            ctx
        )!!
        assertEquals(AgentProtocolKind.DONE, multi.kind)
        assertEquals(AgentProtocolThemeKey.DONE_PASS, multi.themeKey)
        assertEquals("PASS", multi.badgeLabel)

        val rework = AgentProtocolParser.parse(
            AgentProtocolMessageInput("user", "[DONE REQ-3e11-314] 结论 REWORK，需修复 P0"),
            ctx
        )!!
        assertEquals(AgentProtocolThemeKey.DONE_REWORK, rework.themeKey)
        assertEquals("REWORK", rework.badgeLabel)
        assertEquals("收到来自 @老A 的退回意见", rework.title)

        val ping = AgentProtocolParser.parse(
            AgentProtocolMessageInput("user", "[PING REQ-3e11-314] 进展如何？"),
            ctx
        )!!
        assertEquals(AgentProtocolThemeKey.PING, ping.themeKey)
        val pingLight = AgentProtocolThemes.colorsFor(AgentProtocolThemeKey.PING, isDark = false)
        assertEquals(0xFF92400E.toInt(), pingLight.badgeFg)
        assertEquals(0xFFFDF9F2.toInt(), pingLight.washBg)

        val reqDark = AgentProtocolThemes.colorsFor(AgentProtocolThemeKey.REQ, isDark = true)
        assertEquals(0xFF162432.toInt(), reqDark.washBg)

        // P1-2 regressions: non-DONE cards never get hijacked by verdict tokens
        val reqWithPassRework = AgentProtocolParser.parse(
            AgentProtocolMessageInput("user", "[REQ-3e11-318] 请复审 PASS 与 REWORK 分支"),
            ctx
        )!!
        assertEquals(AgentProtocolThemeKey.REQ, reqWithPassRework.themeKey)
        assertEquals("", reqWithPassRework.verdict)
        assertEquals("请求", reqWithPassRework.badgeLabel)

        val ackWithFail = AgentProtocolParser.parse(
            AgentProtocolMessageInput("user", "[ACK REQ-3e11-318] 已收到，排查 fail-closed 问题"),
            ctx
        )!!
        assertEquals(AgentProtocolThemeKey.ACK, ackWithFail.themeKey)
        assertEquals("", ackWithFail.verdict)
        assertEquals("已回执", ackWithFail.badgeLabel)

        // DONE PASS must NOT be hijacked by hyphenated fail-closed or later fail prose
        val donePassFailClosed = AgentProtocolParser.parse(
            AgentProtocolMessageInput("user", "[DONE REQ-3e11-318] 复审结论 PASS，已补 fail-closed 防护并消除 fail 隐患"),
            ctx
        )!!
        assertEquals(AgentProtocolThemeKey.DONE_PASS, donePassFailClosed.themeKey)
        assertEquals("PASS", donePassFailClosed.verdict)
        assertEquals("PASS", donePassFailClosed.badgeLabel)

        // DONE BLOCKED must map to DONE_REWORK (coral), not DONE_PASS (emerald)
        val doneBlocked = AgentProtocolParser.parse(
            AgentProtocolMessageInput("user", "[DONE REQ-3e11-318] 结论 BLOCKED，等待后端接口"),
            ctx
        )!!
        assertEquals(AgentProtocolThemeKey.DONE_REWORK, doneBlocked.themeKey)
        assertEquals("BLOCKED", doneBlocked.verdict)
        assertEquals("BLOCKED", doneBlocked.badgeLabel)
    }

    @Test
    fun senderResolutionExcludesSelfShortCodeOnRepliesToOwnRequest() {
        val selfCtx = AgentProtocolParseContext(
            selfShortCode = "3e11",
            aliasMap = mapOf("3e11" to "@老A", "1827" to "@UI", "60b8" to "@小喽喽")
        )

        val withGuide = AgentProtocolParser.parse(
            AgentProtocolMessageInput(
                "user",
                "[DONE REQ-3e11-311] 定稿 PASS\n[iFlyTerm 协同回信指引] 本消息由 iFlyTerm 兄弟会话 #1827 发来"
            ),
            selfCtx
        )!!
        assertEquals("@UI", withGuide.senderAlias)
        assertEquals("收到来自 @UI 的答复", withGuide.title)

        val withUniqueAlias = AgentProtocolParser.parse(
            AgentProtocolMessageInput(
                "user",
                "[DONE REQ-3e11-311] 已完成\n[iFlyTerm 别名映射: @老A => #3e11 (wt_pid=1); @UI => #1827 (wt_pid=2)]"
            ),
            selfCtx
        )!!
        assertEquals("@UI", withUniqueAlias.senderAlias)

        val ambiguous = AgentProtocolParser.parse(
            AgentProtocolMessageInput(
                "user",
                "[DONE REQ-3e11-311] 已完成\n[iFlyTerm 别名映射: @老A => #3e11 (wt_pid=1); @UI => #1827 (wt_pid=2); @小喽喽 => #60b8 (wt_pid=3)]"
            ),
            selfCtx
        )!!
        assertEquals("", ambiguous.senderAlias)
        assertEquals("收到 Agent 协同答复", ambiguous.title)
        assertFalse(ambiguous.title.contains("@老A"))
    }

    @Test
    fun parsesStructuredSectionsListsFilePathPillsAndLinear64KBPerformance() {
        val body = """
            [REQ-3e11-318] 需求定稿
            【必读文档】
            1. 源码 D:\src\iflyterm\server\assets\web\agent_protocol.js
            2. 代码 server/assets/web/app.js:42 与 https://example.com/a/b.js
            ### 补充说明
            - 零裸 Emoji
            [iFlyTerm 别名映射: @老A => #3e11 (wt_pid=1)]
            [iFlyTerm 协同回信指引] 本消息由 iFlyTerm 兄弟会话 #3e11 发来
        """.trimIndent()

        val parsed = AgentProtocolParser.parse(AgentProtocolMessageInput("user", body), AgentProtocolParseContext("60b8"))!!
        assertTrue(parsed.blocks.any { it is AgentStructuredBlock.Heading && it.text == "必读文档" })
        assertTrue(parsed.blocks.any { it is AgentStructuredBlock.Heading && it.text == "补充说明" })
        val ordList = parsed.blocks.filterIsInstance<AgentStructuredBlock.ListBlock>().first { it.ordered }
        assertEquals(2, ordList.items.size)
        assertTrue(ordList.items[0].tokens.any { it is AgentInlineToken.FilePath && it.path.contains("agent_protocol.js") })
        assertTrue(ordList.items[1].tokens.any { it is AgentInlineToken.FilePath && it.path == "server/assets/web/app.js:42" })
        assertFalse(ordList.items[1].tokens.any { it is AgentInlineToken.FilePath && it.path.contains("https://") })
        assertEquals("技术附注：别名映射 (1) · 协同指引", parsed.footnoteSummary)

        val adversarial = listOf(
            "[REQ-3e11-01] " + "a".repeat(60000),
            "[".repeat(60000),
            "[REQ-3e11-01] " + "【".repeat(30000) + "x"
        )
        for (txt in adversarial) {
            val t0 = System.nanoTime()
            AgentProtocolParser.parse(AgentProtocolMessageInput("user", txt), AgentProtocolParseContext("60b8"))
            val ms = (System.nanoTime() - t0) / 1_000_000L
            assertTrue("64KB payload exceeded 50ms: ${ms}ms", ms < 50L)
        }
    }

    @Test
    fun userMessageNavigationSkipsProtocolCardsAndCalculatesBoundsAndDockSide() {
        val msgs = listOf(
            AgentProtocolMessageInput("user", "第一条真实消息"),
            AgentProtocolMessageInput("assistant", "AI 回复 1"),
            AgentProtocolMessageInput("user", "[REQ-3e11-01] Agent 派单"),
            AgentProtocolMessageInput("user", "第二条真实消息，引用 [REQ-3e11-01]"),
            AgentProtocolMessageInput("user", "[DONE REQ-3e11-01] 已完成"),
            AgentProtocolMessageInput("user", "第三条真实消息")
        )
        val userIndices = ChatUserNavLogic.collectRealUserMessageIndices(msgs, AgentProtocolParseContext("60b8"))
        assertEquals(listOf(0, 3, 5), userIndices)

        val prevFrom5 = ChatUserNavLogic.resolveJumpTarget(userIndices, anchorPos = 5, direction = -1)
        assertTrue(prevFrom5.found)
        assertEquals(3, prevFrom5.targetAdapterPos)
        assertEquals(2, prevFrom5.ordinal)
        assertEquals(3, prevFrom5.total)
        assertTrue(prevFrom5.canJumpPrev)
        assertTrue(prevFrom5.canJumpNext)
        assertEquals("我 2 / 3", ChatUserNavLogic.formatJumpBadge(prevFrom5.ordinal, prevFrom5.total))

        val prevFrom0 = ChatUserNavLogic.resolveJumpTarget(userIndices, anchorPos = 0, direction = -1)
        assertFalse(prevFrom0.found)
        assertFalse(prevFrom0.canJumpPrev)
        assertTrue(prevFrom0.canJumpNext)

        // P0-1 regression: after scrollToPositionWithOffset(pos=3, 16dp), a single-line bubble (height=32dp -> bottom=48dp)
        // must be recognized as current anchor (refBottom=20dp), so clicking prev again jumps to pos=0 (never loops!)
        val density = 3f
        val refBottomPx = (ChatUserNavLogic.ANCHOR_REF_BOTTOM_DP * density).toInt() // 60px (20dp)
        val visibleAfterJumpTo3 = listOf(
            VisibleItemBottom(adapterPos = 2, bottomPx = (12f * density).toInt()), // barely visible previous item
            VisibleItemBottom(adapterPos = 3, bottomPx = (48f * density).toInt()), // single-line target bubble at top=16dp
            VisibleItemBottom(adapterPos = 4, bottomPx = (240f * density).toInt())
        )
        val anchorAfterJumpTo3 = ChatUserNavLogic.resolveAnchorAdapterPosition(
            visibleItems = visibleAfterJumpTo3,
            fallbackFirstVisible = 2,
            refBottomPx = refBottomPx
        )
        assertEquals(3, anchorAfterJumpTo3)
        val consecutivePrev = ChatUserNavLogic.resolveJumpTarget(userIndices, anchorPos = anchorAfterJumpTo3, direction = -1)
        assertTrue(consecutivePrev.found)
        assertEquals(0, consecutivePrev.targetAdapterPos)
        assertEquals(1, consecutivePrev.ordinal)

        assertEquals(ChatNavDockSide.RIGHT, ChatNavDockSide.fromPref(null))
        assertEquals(ChatNavDockSide.LEFT, ChatNavDockSide.fromPref("left"))
        assertEquals(ChatNavDockSide.RIGHT, ChatNavDockSide.LEFT.flipped())
    }

    @Test
    fun effectiveBoundaryState_disablesNextAtBottomAndPrevAtTop() {
        val userIndices = listOf(0, 3, 5)
        // Last turn shorter than viewport: anchorPos=3 < last(5), but RecyclerView already at bottom (canScrollDown=false)
        val atBottom = ChatUserNavLogic.computeEffectiveBoundaryState(
            userIndices = userIndices,
            anchorPos = 3,
            canScrollUp = true,
            canScrollDown = false
        )
        assertTrue(atBottom.first)
        assertFalse(atBottom.second)

        // At top (canScrollUp=false)
        val atTop = ChatUserNavLogic.computeEffectiveBoundaryState(
            userIndices = userIndices,
            anchorPos = 3,
            canScrollUp = false,
            canScrollDown = true
        )
        assertFalse(atTop.first)
        assertTrue(atTop.second)

        // Middle of scrollable list
        val inMiddle = ChatUserNavLogic.computeEffectiveBoundaryState(
            userIndices = userIndices,
            anchorPos = 3,
            canScrollUp = true,
            canScrollDown = true
        )
        assertTrue(inMiddle.first)
        assertTrue(inMiddle.second)
    }

    @Test
    fun isAbsoluteClickablePath_distinguishesAbsoluteAndRelativePaths() {
        assertTrue(AgentProtocolParser.isAbsoluteClickablePath("D:\\src\\iflyterm\\server\\web.go:42"))
        assertTrue(AgentProtocolParser.isAbsoluteClickablePath("C:/work/demo/app.kt:10-20"))
        assertTrue(AgentProtocolParser.isAbsoluteClickablePath("/home/user/project/main.go:8"))
        assertTrue(AgentProtocolParser.isAbsoluteClickablePath("file:///tmp/test.txt"))
        assertFalse(AgentProtocolParser.isAbsoluteClickablePath("server/assets/web/app.js:42"))
        assertFalse(AgentProtocolParser.isAbsoluteClickablePath("android/app/src/MainActivity.kt"))
        assertFalse(AgentProtocolParser.isAbsoluteClickablePath("//unc-like/path"))
    }

    @Test
    fun parseUserMessagePrefix_preservesTrailingAliasMappingFooterForProtocolCard() {
        val raw = "[DONE REQ-3e11-339] 验收完成 PASS\n[iFlyTerm 别名映射: @老A => #3e11 (wt_pid=36860); @UI => #1827 (wt_pid=7368)]"
        val prefix = ChatQuoteHelper.parseUserMessagePrefix(raw)
        val (imgs, rawBody) = ChatImageHelper.extractUserImageRefs(prefix.remainingText)
        assertTrue(imgs.isEmpty())
        assertTrue(rawBody.contains("[iFlyTerm 别名映射:"))

        val parsed = AgentProtocolParser.parse(
            AgentProtocolMessageInput(
                role = "user",
                text = rawBody,
                isVoice = prefix.isVoice,
                hasImages = imgs.isNotEmpty() || prefix.localPaths.isNotEmpty(),
                hasQuote = prefix.quote != null
            ),
            AgentProtocolParseContext(selfShortCode = "3e11")
        )
        assertNotNull(parsed)
        assertTrue(parsed!!.hasFootnotes)
        assertEquals("技术附注：别名映射 (2)", parsed.footnoteSummary)
        assertEquals("@UI", parsed.senderAlias)
    }

    @Test
    fun roundtableExplicitMeta_parsesIndigoThemeReadableTitleAndStripsAllMachineNoise() {
        val metaPrompt = RoundtableChatMeta(
            roundtableId = "rt_8398f71f",
            topic = "手机端聊天字体档位 [RT-8398F71F-R2-S1]",
            round = 2,
            maxRounds = 3,
            phaseLabel = "互评表态",
            seatId = "s2",
            kind = "prompt",
            summary = "[REQ RT-8398F71F-R2-S2] 请针对第一轮观点逐一表态并给出最终想法 RTFF",
            collapsedByDefault = true
        )
        val rawPrompt = """
            <!-- RT:rt_8398f71f R2 S2 -->
            [REQ RT-8398F71F-R2-S2] 【iFlyTerm 多模型圆桌 · 第 2/3 轮 · 互评表态】
            【只读评审约束】严禁修改源码、严禁执行写操作。
            【议题】手机端聊天字体档位
            请针对 @架构师 的方案逐一表态并输出最终想法，附注 RTFF-ABCD1234。
            回复首行请携带 [DONE RT-8398F71F-R2-S2] 以便圆桌自动归集。
            [iFlyTerm 别名映射: @架构师 => #7693 (wt_pid=101)]
        """.trimIndent()

        val parsedPrompt = AgentProtocolParser.parse(
            AgentProtocolMessageInput(role = "user", text = rawPrompt, hasQuote = true, roundtableMeta = metaPrompt),
            AgentProtocolParseContext(selfShortCode = "1827")
        )
        assertNotNull(parsedPrompt)
        assertTrue(parsedPrompt!!.isRoundtable)
        assertEquals(AgentProtocolKind.ROUNDTABLE, parsedPrompt.kind)
        assertEquals(AgentProtocolThemeKey.ROUNDTABLE, parsedPrompt.themeKey)
        assertEquals("rt_8398f71f", parsedPrompt.roundtableId)
        assertEquals("", parsedPrompt.reqId)
        assertEquals("圆桌会议", parsedPrompt.badgeLabel)
        assertEquals("圆桌会议 · 第 2 轮 · 手机端聊天字体档位", parsedPrompt.title)
        assertEquals("第 2 轮 · 互评表态", AgentProtocolParser.formatRoundtableMetaBadge(parsedPrompt))
        assertEquals("收到派发", parsedPrompt.roundtableDirectionLabel)
        assertTrue(parsedPrompt.collapsedByDefault)
        assertFalse(parsedPrompt.title.contains("RT-"))
        assertFalse(parsedPrompt.summary.contains("RT-"))
        assertFalse(parsedPrompt.summary.contains("RTFF"))
        assertFalse(parsedPrompt.bodyText.contains("RT-8398F71F"))
        assertFalse(parsedPrompt.bodyText.contains("RTFF"))
        assertFalse(parsedPrompt.bodyText.contains("<!-- RT:"))
        assertFalse(parsedPrompt.bodyText.contains("回复首行请携带"))
        assertFalse(parsedPrompt.bodyText.contains("iFlyTerm 别名映射"))
        assertTrue(parsedPrompt.bodyText.contains("请针对 @架构师 的方案逐一表态并输出最终想法"))

        // Verify Morandi Indigo-Violet dual-theme WCAG tokens
        val light = AgentProtocolThemes.colorsFor(AgentProtocolThemeKey.ROUNDTABLE, isDark = false)
        assertEquals(0xFFF5F4FC.toInt(), light.washBg)
        assertEquals(0xFF6366F1.toInt(), light.accentBar)
        assertEquals(0xFF4338CA.toInt(), light.badgeFg)

        val dark = AgentProtocolThemes.colorsFor(AgentProtocolThemeKey.ROUNDTABLE, isDark = true)
        assertEquals(0xFF1A1B2E.toInt(), dark.washBg)
        assertEquals(0xFF818CF8.toInt(), dark.accentBar)
        assertEquals(0xFFC4B5FD.toInt(), dark.badgeFg)

        // Assistant reply with explicit roundtableMeta
        val metaReply = RoundtableChatMeta(
            roundtableId = "rt_8398f71f",
            topic = "手机端聊天字体档位",
            round = 2,
            maxRounds = 3,
            phaseLabel = "互评表态",
            seatId = "s2",
            kind = "reply",
            summary = "",
            collapsedByDefault = true
        )
        val parsedReply = AgentProtocolParser.parse(
            AgentProtocolMessageInput(
                role = "assistant",
                text = "[DONE RT-8398F71F-R2-S2] 认同 @架构师 的三档倍率方案。\n保留意见：正文底线必须锁死 >=13sp。",
                roundtableMeta = metaReply
            )
        )
        assertNotNull(parsedReply)
        assertTrue(parsedReply!!.isRoundtable)
        assertEquals("我的发言", parsedReply.roundtableDirectionLabel)
        assertEquals("圆桌会议 · 第 2 轮 · 手机端聊天字体档位", parsedReply.title)
        assertFalse(parsedReply.bodyText.contains("RT-"))
        assertFalse(parsedReply.summary.contains("RT-"))
        assertTrue(parsedReply.summary.contains("认同 @架构师"))
    }

    @Test
    fun roundtableLegacyFallback_detectsRtRtffCommentWithoutMetaAndNeverMisFoldsHumanChat() {
        // 1. Legacy server user prompt without roundtable_meta ([REQ RT-...])
        val legacyPrompt = """
            [REQ RT-8398F71F-R1-S2] 【iFlyTerm 多模型圆桌 · 第 1/3 轮 · 独立观点】
            【只读评审约束】严禁修改源码
            【参会席位】@架构师、@UI
            【议题】是否提供三档字体缩放
            请独立发表你的专业观点：三档（紧凑/标准/大字）是否合理？
            回复首行请携带 [DONE RT-8398F71F-R1-S2] 以便圆桌自动归集。
        """.trimIndent()
        val p1 = AgentProtocolParser.parse(AgentProtocolMessageInput("user", legacyPrompt))
        assertNotNull(p1)
        assertTrue(p1!!.isRoundtable)
        assertEquals("rt_8398f71f", p1.roundtableId)
        assertEquals(1, p1.roundtableRound)
        assertEquals(3, p1.roundtableMaxRounds)
        assertEquals("独立观点", p1.roundtablePhaseLabel)
        assertEquals("s2", p1.roundtableSeatId)
        assertEquals("是否提供三档字体缩放", p1.roundtableTopic)
        assertEquals("圆桌会议 · 第 1 轮 · 是否提供三档字体缩放", p1.title)
        assertEquals("收到派发", p1.roundtableDirectionLabel)
        assertTrue(p1.summary.contains("请独立发表你的专业观点"))
        assertFalse(p1.summary.contains("RT-"))
        assertFalse(p1.bodyText.contains("RT-8398F71F"))
        assertFalse(p1.bodyText.contains("回复首行请携带"))

        // 2. Legacy server assistant reply ([DONE RT-...])
        val legacyReply = "[DONE RT-8398F71F-R2-S1] 建议采用三档倍率并配合 1.35x 封顶。"
        val r1 = AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", legacyReply))
        assertNotNull(r1)
        assertTrue(r1!!.isRoundtable)
        assertEquals("rt_8398f71f", r1.roundtableId)
        assertEquals(2, r1.roundtableRound)
        assertEquals("我的发言", r1.roundtableDirectionLabel)
        assertEquals("建议采用三档倍率并配合 1.35x 封顶。", r1.bodyText)
        assertFalse(r1.bodyText.contains("RT-"))

        // 3. Legacy RTFF and HTML comment markers
        val rtffMsg = "[RTFF-9A2B3C4D] <!-- RT:rt_9a2b3c4d R3 S1 -->\n【议题】投票表决\n我投赞成票，理由清晰。\n```text\nRT-KEEP-IN-FENCE\n```"
        val r2 = AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", rtffMsg))
        assertNotNull(r2)
        assertTrue(r2!!.isRoundtable)
        assertEquals("rt_9a2b3c4d", r2.roundtableId)
        assertEquals("圆桌会议 · 投票表决", r2.title)
        assertFalse(r2.bodyText.contains("RTFF"))
        assertFalse(r2.bodyText.contains("<!-- RT:"))
        assertTrue(r2.bodyText.contains("我投赞成票"))
        assertTrue("Fenced code block must stay verbatim", r2.bodyText.contains("RT-KEEP-IN-FENCE"))

        val bareRtff = AgentProtocolParser.parse(AgentProtocolMessageInput("user", "[DONE RTFF] 圆桌快速同步内容"))
        assertNotNull(bareRtff)
        assertTrue(bareRtff!!.isRoundtable)
        assertFalse(bareRtff.bodyText.contains("RTFF"))
        assertEquals("圆桌快速同步内容", bareRtff.bodyText)

        // 4. Zero false positives on ordinary human / assistant messages
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("user", "帮我查一下 RT-8398F71F-R1-S2 的日志输出")))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("user", "代码里的 RTFF 缩写代表什么？")))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", "已修复，日志里不再打印 RT-8398F71F-R1-S2。")))
    }

    @Test
    fun userMessageNavigation_strictlyExcludesRoundtablePromptsBothMetaAndLegacy() {
        val rtMeta = RoundtableChatMeta(
            roundtableId = "rt_12345678",
            topic = "架构评审",
            round = 1,
            maxRounds = 3,
            phaseLabel = "独立观点",
            kind = "prompt",
            collapsedByDefault = true
        )
        val msgs = listOf(
            AgentProtocolMessageInput("user", "人类第一句提问"),
            AgentProtocolMessageInput("assistant", "正常回复"),
            AgentProtocolMessageInput("user", "圆桌派发内容（已清洗正文）", hasQuote = true, roundtableMeta = rtMeta),
            AgentProtocolMessageInput("assistant", "[DONE RT-12345678-R1-S1] 我的圆桌发言"),
            AgentProtocolMessageInput("user", "[REQ RT-8398F71F-R1-S2] 【iFlyTerm 多模型圆桌 · 第 1/3 轮】\n【议题】老服务端派发"),
            AgentProtocolMessageInput("user", "[RTFF-AABBCCDD] 老服务端 RTFF 派发"),
            AgentProtocolMessageInput("user", "<!-- RT:rt_aabbccdd --> 注释标记派发"),
            AgentProtocolMessageInput("user", "人类第二句提问，顺便提到 RT-8398F71F-R1-S2"),
            AgentProtocolMessageInput("user", "[REQ-3e11-01] 普通协同派单"),
            AgentProtocolMessageInput("user", "人类第三句提问")
        )

        val realUserIndices = ChatUserNavLogic.collectRealUserMessageIndices(msgs, AgentProtocolParseContext("1827"))
        assertEquals(listOf(0, 7, 9), realUserIndices)

        val jumpPrev = ChatUserNavLogic.resolveJumpTarget(realUserIndices, anchorPos = 9, direction = -1)
        assertTrue(jumpPrev.found)
        assertEquals(7, jumpPrev.targetAdapterPos)
        assertEquals("我 2 / 3", ChatUserNavLogic.formatJumpBadge(jumpPrev.ordinal, jumpPrev.total))

        // Cross-check Stage 1 RoundtableV2Logic.isRoundtablePromptChatItem agreement
        val itemWithMeta = AgyChatItem(
            seq = 1, id = "m1", role = "user", content = "正文", thinking = "", status = "done",
            createdAt = "", model = "", tools = emptyList(), roundtableMeta = rtMeta
        )
        assertTrue(RoundtableV2Logic.isRoundtablePromptChatItem(itemWithMeta))
    }

    @Test
    fun assistantOutboundReceipt_matchesPathAAndPathBWithShellStrippingAndAliasResolution() {
        val ctx = AgentProtocolParseContext(
            selfShortCode = "60b8",
            aliasMap = mapOf("3e11" to "@老A", "1827" to "@架构师", "60b8" to "@我自己")
        )

        // Case 1: Real screenshot sentence with inline backticks (shell-stripping preserves raw Markdown)
        val c1 = AgentProtocolParser.parse(
            AgentProtocolMessageInput(
                role = "assistant",
                text = "已向 `@老A` (`#3e11`) 发出 `[ACK REQ-3e11-633]`，并已派发子代理完成修复：\n1. 修复 `app.js`\n2. 补齐单测"
            ),
            ctx
        )
        assertNotNull(c1)
        assertTrue(c1!!.isOutboundReceipt)
        assertEquals("outbound", c1.direction)
        assertEquals(AgentProtocolKind.ACK, c1.kind)
        assertEquals(AgentProtocolThemeKey.ACK, c1.themeKey)
        assertEquals("REQ-3e11-633", c1.reqId)
        assertEquals("@老A", c1.peerAlias)
        assertEquals("已向 @老A 回复确认", c1.title)
        assertEquals("已回执", c1.badgeLabel)
        assertTrue("must preserve raw Markdown intact for expansion", c1.rawText.contains("`@老A`"))
        assertEquals(0xFFF6F7F9.toInt(), AgentProtocolThemes.colorsFor(c1.themeKey, isDark = false).washBg)
        assertEquals(0xFF19202B.toInt(), AgentProtocolThemes.colorsFor(c1.themeKey, isDark = true).washBg)

        // Bold & underscore inline Markdown shells (** / __) also strip cleanly
        val c1Bold = AgentProtocolParser.parse(
            AgentProtocolMessageInput("assistant", "已向 **@老A** 发出 **[ACK REQ-3e11-633]**，正在处理"),
            ctx
        )
        assertNotNull(c1Bold)
        assertEquals(AgentProtocolKind.ACK, c1Bold!!.kind)
        assertEquals("@老A", c1Bold.peerAlias)
        assertEquals("已向 @老A 回复确认", c1Bold.title)

        val c1Underscore = AgentProtocolParser.parse(
            AgentProtocolMessageInput("assistant", "已向 __@老A__ 发出 __[ACK REQ-3e11-633]__，正在处理"),
            ctx
        )
        assertNotNull(c1Underscore)
        assertEquals(AgentProtocolKind.ACK, c1Underscore!!.kind)
        assertEquals("@老A", c1Underscore.peerAlias)

        // Case 2: Natural language without backticks (PROGRESS)
        val c2 = AgentProtocolParser.parse(
            AgentProtocolMessageInput("assistant", "已给 @小二 同步 [PROGRESS REQ-3e11-635] 当前进度 50%"),
            ctx
        )
        assertNotNull(c2)
        assertEquals(AgentProtocolKind.PROGRESS, c2!!.kind)
        assertEquals(AgentProtocolThemeKey.PROGRESS, c2.themeKey)
        assertEquals("@小二", c2.peerAlias)
        assertEquals("已向 @小二 同步进展", c2.title)
        assertEquals("进展", c2.badgeLabel)

        // Case 3: PROG abbreviation normalized to PROGRESS
        val c3 = AgentProtocolParser.parse(
            AgentProtocolMessageInput("assistant", "已回复 @老A [PROG REQ-3e11-635] 正在测试"),
            ctx
        )
        assertNotNull(c3)
        assertEquals(AgentProtocolKind.PROGRESS, c3!!.kind)
        assertEquals(AgentProtocolThemeKey.PROGRESS, c3.themeKey)
        assertEquals("已向 @老A 同步进展", c3.title)
        assertEquals("进展", c3.badgeLabel)

        // Case 4: Strict head tag (Path A) resolves peer alias via REQ short code in aliasMap
        val c4 = AgentProtocolParser.parse(
            AgentProtocolMessageInput("assistant", "[ACK REQ-3e11-633] 收到，立即排查"),
            ctx
        )
        assertNotNull(c4)
        assertEquals(AgentProtocolKind.ACK, c4!!.kind)
        assertEquals("REQ-3e11-633", c4.reqId)
        assertEquals("@老A", c4.peerAlias)
        assertEquals("已向 @老A 回复确认", c4.title)

        // Self short code excluded -> falls back to generic title
        val c4Self = AgentProtocolParser.parse(
            AgentProtocolMessageInput("assistant", "[ACK REQ-60b8-09] 收到"),
            ctx
        )
        assertNotNull(c4Self)
        assertEquals("", c4Self!!.peerAlias)
        assertEquals("已发出协同回执", c4Self.title)

        // Short code in parentheses `(#3e11)` resolves via aliasMap when no explicit `@alias`
        val c4Paren = AgentProtocolParser.parse(
            AgentProtocolMessageInput("assistant", "已向 (#3e11) 发出 [ACK REQ-9999-01] 确认收到"),
            ctx
        )
        assertNotNull(c4Paren)
        assertEquals("@老A", c4Paren!!.peerAlias)
        assertEquals("已向 @老A 回复确认", c4Paren.title)

        // Optional inline `@mention` inside bracket tag
        val c4TagMention = AgentProtocolParser.parse(
            AgentProtocolMessageInput("assistant", "[ACK REQ-9999-01 @测试同学] 已收到"),
            ctx
        )
        assertNotNull(c4TagMention)
        assertEquals("@测试同学", c4TagMention!!.peerAlias)
        assertEquals("已向 @测试同学 回复确认", c4TagMention.title)

        // Case 5: PING & NOTE + fallback titles when peer is unknown
        val c5Ping = AgentProtocolParser.parse(
            AgentProtocolMessageInput("assistant", "已向 @架构师 发送 [PING REQ-1827-01] 确认是否收到？"),
            ctx
        )
        assertNotNull(c5Ping)
        assertEquals(AgentProtocolKind.PING, c5Ping!!.kind)
        assertEquals(AgentProtocolThemeKey.PING, c5Ping.themeKey)
        assertEquals("已向 @架构师 发送催办", c5Ping.title)
        assertEquals("催办", c5Ping.badgeLabel)

        val c5Note = AgentProtocolParser.parse(
            AgentProtocolMessageInput("assistant", "已向 @架构师 发送 [NOTE REQ-1827-02] 补充约束说明"),
            ctx
        )
        assertNotNull(c5Note)
        assertEquals(AgentProtocolKind.NOTE, c5Note!!.kind)
        assertEquals(AgentProtocolThemeKey.PROGRESS, c5Note.themeKey)
        assertEquals("已向 @架构师 发送协同说明", c5Note.title)
        assertEquals("说明", c5Note.badgeLabel)

        assertEquals(
            "已发出进展同步",
            AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", "[PROGRESS REQ-9999-01] 50%"), ctx)!!.title
        )
        assertEquals(
            "已发出进度催办",
            AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", "[PING REQ-9999-01] 催办"), ctx)!!.title
        )
        assertEquals(
            "已发出协同说明",
            AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", "[NOTE REQ-9999-01] 说明"), ctx)!!.title
        )

        // Intent B (`已收到...并已向...发出`)
        val cIntentB = AgentProtocolParser.parse(
            AgentProtocolMessageInput("assistant", "已收到需求并已向 @老A 发出 [ACK REQ-3e11-640]，马上开始"),
            ctx
        )
        assertNotNull(cIntentB)
        assertEquals(AgentProtocolKind.ACK, cIntentB!!.kind)
        assertEquals("@老A", cIntentB.peerAlias)
    }

    @Test
    fun assistantOutboundReceipt_hardRedlinesNeverMisFoldDoneReqBareLine2BlocksPlaceholders() {
        val ctx = AgentProtocolParseContext(
            selfShortCode = "60b8",
            aliasMap = mapOf("3e11" to "@老A")
        )

        // Case 6: DONE final replies & REQ dispatches must NEVER fold
        assertNull(
            AgentProtocolParser.parse(
                AgentProtocolMessageInput("assistant", "已向 `@老A` 回传 `[DONE REQ-3e11-633]`，全部修复结论如下："),
                ctx
            )
        )
        assertNull(
            AgentProtocolParser.parse(
                AgentProtocolMessageInput("assistant", "[DONE REQ-3e11-633] 全部修复已完成并通过验证"),
                ctx
            )
        )
        assertNull(
            AgentProtocolParser.parse(
                AgentProtocolMessageInput("assistant", "[REQ-3e11-633] 请帮我排查此问题"),
                ctx
            )
        )
        assertNull(
            AgentProtocolParser.parse(
                AgentProtocolMessageInput("assistant", "已向 @老A 发出 [REQ-3e11-633] 请评审"),
                ctx
            )
        )
        // Co-occurring DONE + ACK in head sentence must still NOT fold
        assertNull(
            AgentProtocolParser.parse(
                AgentProtocolMessageInput("assistant", "已向 @老A 回复 [ACK REQ-3e11-633] 并同时回传 [DONE REQ-3e11-633] 最终结论"),
                ctx
            )
        )

        // Case 7: Bare REQ-xxx without action word must NEVER fold
        assertNull(
            AgentProtocolParser.parse(
                AgentProtocolMessageInput("assistant", "关于 REQ-3e11-633 的问题排查报告如下："),
                ctx
            )
        )
        assertNull(
            AgentProtocolParser.parse(
                AgentProtocolMessageInput("assistant", "已向 @老A 同步 REQ-3e11-633 的排查结论"),
                ctx
            )
        )

        // Case 8: Line 2 or beyond 120 chars must NEVER fold
        assertNull(
            AgentProtocolParser.parse(
                AgentProtocolMessageInput("assistant", "本次排查已完成，以下是详细说明：\n第 2 步我们此前发出过 [ACK REQ-3e11-633]"),
                ctx
            )
        )
        assertNull(
            AgentProtocolParser.parse(
                AgentProtocolMessageInput(
                    "assistant",
                    "已向 @老A 汇报如下非常长的前置上下文描述说明信息以便复核" + "补充说明内容".repeat(20) + "发出 [ACK REQ-3e11-633]"
                ),
                ctx
            )
        )

        // Case 9: Fenced code blocks, tilde blocks, blockquotes, quoted replies, and placeholders must NEVER fold
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", "```\n[ACK REQ-3e11-633]\n```"), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", "~~~\n[ACK REQ-3e11-633]\n~~~"), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", "> 已向 @老A 发出 [ACK REQ-3e11-633]"), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", "[引用消息]\n[ACK REQ-3e11-633]\n[/引用消息]\n好的"), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", "已向 @老A 发出 [ACK REQ-XXXX-01]"), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", "已向 @老A 发出 [ACK REQ-0000-00]"), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", "已向 @老A 发出 [ACK REQ-0000-01]"), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", "[ACK REQ-XXXX] 模板示例"), ctx))
    }

    @Test
    fun assistantOutboundReceipt_roundtablePrecedenceStreamingAttachmentsThinkingAnd64KBPerformance() {
        val ctx = AgentProtocolParseContext(
            selfShortCode = "60b8",
            aliasMap = mapOf("3e11" to "@老A")
        )

        // Path 1 (roundtableMeta) & Path 2 (legacy RT-) always win over Path 3
        val rtMeta = RoundtableChatMeta(
            roundtableId = "rt_8398f71f",
            topic = "架构评审",
            round = 1,
            maxRounds = 3,
            phaseLabel = "独立观点",
            kind = "reply",
            collapsedByDefault = true
        )
        val path1 = AgentProtocolParser.parse(
            AgentProtocolMessageInput(
                role = "assistant",
                text = "已向 @老A 发出 [ACK REQ-3e11-633] 圆桌回复",
                roundtableMeta = rtMeta
            ),
            ctx
        )
        assertNotNull(path1)
        assertTrue(path1!!.isRoundtable)
        assertFalse(path1.isOutboundReceipt)

        val path2 = AgentProtocolParser.parse(
            AgentProtocolMessageInput(
                role = "assistant",
                text = "[DONE RT-8398F71F-R1-S1] 已向 @老A 发出 [ACK REQ-3e11-633]"
            ),
            ctx
        )
        assertNotNull(path2)
        assertTrue(path2!!.isRoundtable)
        assertFalse(path2.isOutboundReceipt)

        // Case 10: Streaming, running, images, attachments, quotes must NEVER fold
        val ackText = "已向 `@老A` (`#3e11`) 发出 `[ACK REQ-3e11-633]`，并已派发子代理"
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", ackText, status = "streaming"), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", ackText, status = "running"), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", ackText, isStreaming = true), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", ackText, hasImages = true), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", ackText, hasAttachments = true), ctx))
        assertNull(AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", ackText, hasQuote = true), ctx))

        // Case 10: Thinking coexistence — streaming does not fold; settled ACK preserves thinking strictly above card
        val streamingDecision = AgentProtocolParser.evaluateAssistantRender(
            text = ackText,
            thinking = "先核对请求编号再回执",
            status = "streaming",
            ctx = ctx
        )
        assertNull(streamingDecision.parsed)
        assertFalse(streamingDecision.preserveThinkingAboveCard)

        val settledWithThinking = AgentProtocolParser.evaluateAssistantRender(
            text = ackText,
            thinking = "先核对请求编号再回执",
            status = "done",
            ctx = ctx
        )
        assertNotNull(settledWithThinking.parsed)
        assertTrue(settledWithThinking.parsed!!.isOutboundReceipt)
        assertEquals(AgentProtocolKind.ACK, settledWithThinking.parsed!!.kind)
        assertTrue(settledWithThinking.preserveThinkingAboveCard)

        val settledNoThinking = AgentProtocolParser.evaluateAssistantRender(
            text = ackText,
            thinking = "",
            status = "done",
            ctx = ctx
        )
        assertNotNull(settledNoThinking.parsed)
        assertFalse(settledNoThinking.preserveThinkingAboveCard)

        // Linear-time 64KB performance check on assistant outbound path (< 50ms, zero ReDoS)
        val adversarial = listOf(
            "已向 @老A 发出 [ACK REQ-3e11-633] " + "x".repeat(64000),
            "已向 " + "`".repeat(30000) + "**".repeat(15000) + " [ACK REQ-3e11-633]",
            "已收到" + "测试".repeat(30000)
        )
        for (payload in adversarial) {
            val t0 = System.nanoTime()
            AgentProtocolParser.parse(AgentProtocolMessageInput("assistant", payload), ctx)
            val ms = (System.nanoTime() - t0) / 1_000_000L
            assertTrue("64KB assistant payload exceeded 50ms: ${ms}ms", ms < 50L)
        }
    }
}
