package io.qzz.ifly.agychat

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
}
