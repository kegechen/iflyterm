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
}
