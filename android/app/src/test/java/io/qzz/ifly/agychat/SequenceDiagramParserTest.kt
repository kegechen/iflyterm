package io.qzz.ifly.agychat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pure-JVM unit tests for [SequenceDiagramParser], [SequenceDiagramLayouter],
 * [SequenceDiagramThemes], and [computeSafeBitmapDimensions].
 */
class SequenceDiagramParserTest {

    @Test
    fun detectsMermaidAndBareSequenceDiagramFences() {
        assertTrue(SequenceDiagramParser.isSequenceDiagramBlock("mermaid", "sequenceDiagram\nA->>B: hi"))
        assertTrue(SequenceDiagramParser.isSequenceDiagramBlock("MERMAID", "\n%% comment\n  sequenceDiagram\nA->>B: hi"))
        assertTrue(SequenceDiagramParser.isSequenceDiagramBlock("", "sequenceDiagram\nA->>B: hi"))
        assertTrue(SequenceDiagramParser.isSequenceDiagramBlock(null, "sequenceDiagram\nA->B: hi"))

        assertFalse(SequenceDiagramParser.isSequenceDiagramBlock("mermaid", "flowchart TD\nA-->B"))
        assertFalse(SequenceDiagramParser.isSequenceDiagramBlock("kotlin", "sequenceDiagram\nA->>B: hi"))
        assertFalse(SequenceDiagramParser.isSequenceDiagramBlock("", "fun main() {}"))
    }

    @Test
    fun parsesParticipantsActorsAliasesBrAutonumberAllArrowsBidirectionalAndBodyPercent() {
        val src = """
            %% handshake
            sequenceDiagram
              title: iFlyTerm 建连时序
              autonumber
              actor U as 用户<br/>终端
              participant API Gateway as 中转网关
              participant PC as 办公室PC

              U->>+API Gateway: 扫码登录 100%%20ok<br/>一次性 Token
              API Gateway-->>PC: 校验会话
              PC-)API Gateway: 异步心跳
              API Gateway--)U: 异步通知
              U->API Gateway: 实线开放
              API Gateway-->U: 虚线开放
              API Gateway<<->>PC: 双向实线
              API Gateway<<-->>PC: 双向虚线
              API Gateway->>API Gateway: 签名验签
              PC-xAPI Gateway: 鉴权失败
              API Gateway--xU: 拒绝连接
              API Gateway-->>-U: 完成
        """.trimIndent()

        val res = SequenceDiagramParser.parse(src)
        assertTrue(res.errorMessage, res.ok)
        val d = res.diagram!!
        assertEquals("iFlyTerm 建连时序", d.title)
        assertTrue(d.autonumber)
        assertEquals(3, d.participantCount)
        assertEquals(SeqParticipantKind.ACTOR, d.participants[0].kind)
        assertEquals(listOf("用户", "终端"), d.participants[0].labelLines)
        assertEquals("API Gateway", d.participants[1].id)
        assertEquals("中转网关", d.participants[1].label)

        val msgs = d.events.filterIsInstance<SeqEvent.Message>()
        assertEquals(12, msgs.size)
        assertEquals(1, msgs[0].number)
        assertEquals(SeqArrowHead.FILLED, msgs[0].head)
        assertFalse(msgs[0].dashed)
        assertEquals(listOf("扫码登录 100%%20ok", "一次性 Token"), msgs[0].lines)

        assertTrue(msgs[6].bidirectional)
        assertFalse(msgs[6].dashed)
        assertTrue(msgs[7].bidirectional)
        assertTrue(msgs[7].dashed)
        assertTrue(msgs[8].isSelf)
        assertEquals(SeqArrowHead.CROSS, msgs[9].head)
        assertEquals(SeqArrowHead.CROSS, msgs[10].head)
        assertTrue(msgs[10].dashed)
    }

    @Test
    fun hyphenatedIdsLikeLinuxX64NeverMisSplitOnCrossArrow() {
        val src = """
            sequenceDiagram
              participant linux-x64
              participant win-x64
              linux-x64->>win-x64: connect
              win-x64-->>linux-x64: ack
              linux-x64 -x win-x64: reset
              linux-x64-xwin-x64: hard fail
        """.trimIndent()

        val res = SequenceDiagramParser.parse(src)
        assertTrue(res.errorMessage, res.ok)
        val msgs = res.diagram!!.events.filterIsInstance<SeqEvent.Message>()
        assertEquals(4, msgs.size)

        assertEquals("linux-x64", msgs[0].from)
        assertEquals("win-x64", msgs[0].to)
        assertEquals(SeqArrowHead.FILLED, msgs[0].head)

        assertEquals("win-x64", msgs[1].from)
        assertEquals("linux-x64", msgs[1].to)
        assertTrue(msgs[1].dashed)

        assertEquals("linux-x64", msgs[2].from)
        assertEquals("win-x64", msgs[2].to)
        assertEquals(SeqArrowHead.CROSS, msgs[2].head)

        assertEquals("linux-x64", msgs[3].from)
        assertEquals("win-x64", msgs[3].to)
        assertEquals(SeqArrowHead.CROSS, msgs[3].head)
    }

    @Test
    fun classicActivateAnchorsToPrecedingMessageAndFailsClosedOnDepthLimits() {
        val src = """
            sequenceDiagram
              A->>B: req
              activate B
              B-->>A: resp
              deactivate B
        """.trimIndent()
        val res = SequenceDiagramParser.parse(src)
        assertTrue(res.errorMessage, res.ok)
        val acts = res.diagram!!.activations
        assertEquals(1, acts.size)
        assertEquals(0, acts[0].startEventIndex)
        assertEquals(1, acts[0].endEventIndex)

        val tooDeepAct = buildString {
            appendLine("sequenceDiagram")
            appendLine("A->>B: start")
            repeat(SequenceDiagramLimits.MAX_ACTIVATION_DEPTH + 1) {
                appendLine("activate B")
            }
        }
        val actFail = SequenceDiagramParser.parse(tooDeepAct)
        assertFalse(actFail.ok)
        assertEquals(SeqErrorReason.LIMIT_EXCEEDED, actFail.reason)
        assertEquals(3 + SequenceDiagramLimits.MAX_ACTIVATION_DEPTH, actFail.errorLine)

        val tooDeepGroup = buildString {
            appendLine("sequenceDiagram")
            for (i in 0..SequenceDiagramLimits.MAX_NESTING_DEPTH) appendLine("loop L$i")
            appendLine("A->>B: x")
            for (i in 0..SequenceDiagramLimits.MAX_NESTING_DEPTH) appendLine("end")
        }
        val grpFail = SequenceDiagramParser.parse(tooDeepGroup)
        assertFalse(grpFail.ok)
        assertEquals(SeqErrorReason.LIMIT_EXCEEDED, grpFail.reason)
        assertEquals(2 + SequenceDiagramLimits.MAX_NESTING_DEPTH, grpFail.errorLine)
    }

    @Test
    fun parsesNotesAndAllGroupKindsIncludingBreakWithOuterNoteMarginSafety() {
        val src = """
            sequenceDiagram
              participant A
              participant B
              participant C
              Note left of A: 左侧很长的说明文字绝不能覆盖首列生命线
              Note right of C: 右侧很长的说明文字绝不能被画布裁切
              Note over A,C: 跨列提示<br/>第二行
              rect rgba(37, 99, 235, 0.85)
                loop 重试
                  A->>B: ping
                  alt 在线
                    B-->>A: pong
                  else 离线
                    break 超时中止
                      B--xA: timeout
                    end
                  end
                end
              end
              opt 调试
                B->>C: trace
              end
              par 并行
                A->>B: push1
              and 推送2
                A->>C: push2
              end
              critical 加密握手
                A->>B: ECDH
              option 证书过期
                B--xA: reject
              end
        """.trimIndent()

        val res = SequenceDiagramParser.parse(src)
        assertTrue(res.errorMessage, res.ok)
        val d = res.diagram!!

        val notes = d.events.filterIsInstance<SeqEvent.Note>()
        assertEquals(3, notes.size)
        assertEquals(SeqNotePosition.LEFT, notes[0].position)
        assertEquals(SeqNotePosition.RIGHT, notes[1].position)
        assertEquals(SeqNotePosition.OVER, notes[2].position)

        assertEquals(
            listOf(
                SeqGroupKind.RECT,
                SeqGroupKind.LOOP,
                SeqGroupKind.ALT,
                SeqGroupKind.BREAK,
                SeqGroupKind.OPT,
                SeqGroupKind.PAR,
                SeqGroupKind.CRITICAL
            ),
            d.groups.map { it.kind }
        )
        assertEquals(3, d.groups[3].depth)

        val layout = SequenceDiagramLayouter.layout(d)
        val leftNote = layout.events.filterIsInstance<SeqEventLayout.Note>().first { it.position == SeqNotePosition.LEFT }
        val rightNote = layout.events.filterIsInstance<SeqEventLayout.Note>().first { it.position == SeqNotePosition.RIGHT }
        assertTrue(leftNote.x + leftNote.w <= layout.participants[0].cx - 10f)
        assertTrue(rightNote.x >= layout.participants[2].cx + 10f)
        assertTrue(rightNote.x + rightNote.w <= layout.width - layout.padding + 1f)

        val lightRect = SequenceDiagramThemes.parseRectColorArgb("rgba(37, 99, 235, 0.85)", isDark = false)
        val darkRect = SequenceDiagramThemes.parseRectColorArgb("rgba(37, 99, 235, 0.85)", isDark = true)
        assertTrue(((lightRect ushr 24) and 0xFF) <= 26)
        assertTrue(((darkRect ushr 24) and 0xFF) <= 41)
    }

    @Test
    fun adversarial64KBReDoSPayloadsCompleteUnder50Ms() {
        val pad60k = " ".repeat(60000)
        val payloads = listOf(
            "sequenceDiagram\nrect rgba(1,2,3,${"0".repeat(60000)}x)\nA->>B: hi\nend",
            "sequenceDiagram\nNote over A${pad60k}no_colon_here",
            "sequenceDiagram\n${"-".repeat(60000)}: bad"
        )
        for (payload in payloads) {
            val t0 = System.nanoTime()
            SequenceDiagramParser.parse(payload)
            val elapsedMs = (System.nanoTime() - t0) / 1_000_000L
            assertTrue("ReDoS payload exceeded 50ms: ${elapsedMs}ms", elapsedMs < 50L)
        }
    }

    @Test
    fun safeBitmapDimensionsStrictlyPreventOOMOnGiantDiagrams() {
        val giant = computeSafeBitmapDimensions(20000f, 10000f, 2f)
        assertTrue(giant.width <= SequenceDiagramLimits.MAX_BITMAP_EDGE_PX)
        assertTrue(giant.height <= SequenceDiagramLimits.MAX_BITMAP_EDGE_PX)
        assertTrue(giant.width.toLong() * giant.height.toLong() <= SequenceDiagramLimits.MAX_BITMAP_PIXELS.toLong())
        assertTrue(giant.scale < 0.5f)

        val tall = computeSafeBitmapDimensions(800f, 40000f, 2f)
        assertTrue(tall.height <= SequenceDiagramLimits.MAX_BITMAP_EDGE_PX)
        assertTrue(tall.width.toLong() * tall.height.toLong() <= SequenceDiagramLimits.MAX_BITMAP_PIXELS.toLong())
    }

    @Test
    fun rejectsUnclosedStreamingSyntaxErrorsAndHardLimitsSafely() {
        val unclosed = SequenceDiagramParser.parse("sequenceDiagram\nA->>B: hi", closed = false)
        assertFalse(unclosed.ok)
        assertEquals(SeqErrorReason.UNCLOSED, unclosed.reason)
        assertNull(unclosed.diagram)

        val empty = SequenceDiagramParser.parse("sequenceDiagram\nparticipant A")
        assertFalse(empty.ok)
        assertEquals(SeqErrorReason.EMPTY, empty.reason)

        val extraEnd = SequenceDiagramParser.parse("sequenceDiagram\nA->>B: hi\nend")
        assertFalse(extraEnd.ok)
        assertEquals(SeqErrorReason.SYNTAX_ERROR, extraEnd.reason)
        assertEquals(3, extraEnd.errorLine)

        val unclosedGroup = SequenceDiagramParser.parse("sequenceDiagram\nloop x\nA->>B: hi")
        assertFalse(unclosedGroup.ok)
        assertEquals(SeqErrorReason.SYNTAX_ERROR, unclosedGroup.reason)
        assertEquals(2, unclosedGroup.errorLine)

        val strayElse = SequenceDiagramParser.parse("sequenceDiagram\nloop x\nelse bad\nend")
        assertFalse(strayElse.ok)
        assertEquals(SeqErrorReason.SYNTAX_ERROR, strayElse.reason)
        assertEquals(3, strayElse.errorLine)

        val huge = "sequenceDiagram\nA->>B: " + "x".repeat(SequenceDiagramLimits.MAX_SOURCE_BYTES + 16)
        assertEquals(SeqErrorReason.LIMIT_EXCEEDED, SequenceDiagramParser.parse(huge).reason)

        val manyP = buildString {
            appendLine("sequenceDiagram")
            for (i in 0 until 65) appendLine("participant P$i")
            appendLine("P0->>P1: hi")
        }
        assertEquals(SeqErrorReason.LIMIT_EXCEEDED, SequenceDiagramParser.parse(manyP).reason)

        val manySteps = buildString {
            appendLine("sequenceDiagram")
            for (i in 0 until 405) appendLine("A->>B: s$i")
        }
        assertEquals(SeqErrorReason.LIMIT_EXCEEDED, SequenceDiagramParser.parse(manySteps).reason)
    }

    @Test
    fun layouterComputesBottomMirrorThresholdStrictlyMonotonicSafeCutsAndShareScale() {
        val shortRes = SequenceDiagramParser.parse("sequenceDiagram\nA->>B: 1\nB-->>A: 2")
        val shortLayout = SequenceDiagramLayouter.layout(shortRes.diagram!!)
        assertFalse(shortLayout.showBottomBoxes)
        assertTrue(shortLayout.width > 0f && shortLayout.height > 0f)

        val wideSrc = buildString {
            appendLine("sequenceDiagram")
            for (i in 1..9) appendLine("participant Service$i")
            for (i in 1..8) appendLine("Service$i->>Service${i + 1}: call $i")
        }
        val wideDiagram = SequenceDiagramParser.parse(wideSrc).diagram!!
        val wideLayout = SequenceDiagramLayouter.layout(wideDiagram)
        assertTrue(wideLayout.showBottomBoxes)

        val share = SequenceDiagramLayouter.computeShareLayout(wideDiagram, targetWidth = 456f)
        assertTrue(share.compact)
        assertTrue(share.showScaleHint)
        assertTrue(share.safeCuts.size >= 6)
        for (i in 1 until share.safeCuts.size) {
            assertTrue("safeCuts must be strictly monotonic", share.safeCuts[i] > share.safeCuts[i - 1])
        }
    }

    @Test
    fun themePalettesMatch12ColorMorandiSpecOrder() {
        val expected = listOf(
            "sky", "emerald", "indigo", "amber", "coral", "teal",
            "violet", "sage", "plum", "rose", "stone", "slate"
        )
        assertEquals(expected, SequenceDiagramThemes.PALETTE_LIGHT.map { it.key })
        assertEquals(expected, SequenceDiagramThemes.PALETTE_DARK.map { it.key })
        assertNotNull(SequenceDiagramThemes.forNightMode(false))
        assertNotNull(SequenceDiagramThemes.forNightMode(true))
    }

    @Test
    fun supportsBareSequenceDiagramFenceLangAndPropagatesUnclosedStreamingFlag() {
        // 1. Bare ```sequenceDiagram block omitting repeated header line
        assertTrue(SequenceDiagramParser.isSequenceDiagramBlock("sequenceDiagram", "A->>B: ping"))
        val norm = SequenceDiagramParser.normalizeSource("sequenceDiagram", "A->>B: ping\nB-->>A: pong")
        val res = SequenceDiagramParser.parse(norm, closed = true)
        assertTrue(res.errorMessage, res.ok)
        assertEquals(2, res.diagram!!.stepCount)

        // Already-headed ```sequenceDiagram does not duplicate header
        val alreadyHeaded = "sequenceDiagram\nA->>B: ok"
        assertEquals(alreadyHeaded, SequenceDiagramParser.normalizeSource("sequenceDiagram", alreadyHeaded))

        // 2. Streaming unclosed fence propagates closed == false through MarkdownRichSegmenter
        val unclosedMd = "说明\n\n```mermaid\nsequenceDiagram\nA->>B: streaming"
        val segsUnclosed = MarkdownRichSegmenter.splitSegments(unclosedMd)
        val codeUnclosed = segsUnclosed.filterIsInstance<MarkdownRichSegmenter.Segment.Code>().single()
        assertFalse(codeUnclosed.closed)
        assertTrue(SequenceDiagramParser.isSequenceDiagramBlock(codeUnclosed.lang, codeUnclosed.code))

        // 3. Closed fence propagates closed == true and parses cleanly
        val closedMd = "$unclosedMd\n```"
        val segsClosed = MarkdownRichSegmenter.splitSegments(closedMd)
        val codeClosed = segsClosed.filterIsInstance<MarkdownRichSegmenter.Segment.Code>().single()
        assertTrue(codeClosed.closed)
        val parsedClosed = SequenceDiagramParser.parse(
            SequenceDiagramParser.normalizeSource(codeClosed.lang, codeClosed.code),
            closed = codeClosed.closed
        )
        assertTrue(parsedClosed.ok)
        assertEquals(1, parsedClosed.diagram!!.stepCount)
    }
}
