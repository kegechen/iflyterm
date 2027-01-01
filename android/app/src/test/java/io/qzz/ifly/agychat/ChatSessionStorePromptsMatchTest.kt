package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyChatItem
import io.qzz.ifly.agychat.data.OptimisticPrompt
import io.qzz.ifly.agychat.data.OptimisticPromptReconciler
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ChatSessionStorePromptsMatchTest {

    private val human51 =
        "请先帮我排查一下刚刚那条人类消息为什么会被合并，然后顺便确认一下前端重复气泡的问题，先不要直接提交代码"

    private fun makeItem(
        seq: Int,
        role: String,
        content: String,
        createdAt: String = "2026-04-20T12:00:00Z"
    ): AgyChatItem = AgyChatItem(
        seq = seq,
        id = "item-$seq",
        role = role,
        content = content,
        thinking = "",
        status = "done",
        createdAt = createdAt,
        model = "",
        tools = emptyList()
    )

    @Test
    fun promptsMatchReconcilesMergedTrailingLeadingAndMiddlePeerLines() {
        assertTrue(
            "test prompt must be shorter than 64-char truncation threshold",
            human51.length in 45 until 64
        )

        // 1. Trailing [PING ...] merged after human prompt
        val mergedTrailing = "$human51\n[PING REQ-1827-13] 当前进展如何，是否阻塞？"
        assertTrue(OptimisticPromptReconciler.promptsMatch(human51, mergedTrailing))

        // 2. Leading [PING ...] merged before human prompt
        val mergedLeading = "[PING REQ-1827-13] 当前进展如何，是否阻塞？\n$human51"
        assertTrue(OptimisticPromptReconciler.promptsMatch(human51, mergedLeading))

        // 3. Middle segment bounded by leading & trailing peer lines (incl. case-insensitive PROGRESS)
        val mergedMiddle = "[PING REQ-1827-13] 进展？\n$human51\n[progress REQ-1827-13] 处理中"
        assertTrue(OptimisticPromptReconciler.promptsMatch(human51, mergedMiddle))
    }

    @Test
    fun promptsMatchSupportsMultilineSlidingWindowAndPunctuationDrop() {
        // 3. Multi-line human prompt merged with [PING ...] (and whitespace variation)
        val multiHuman = "第一行：先看 agy_queue.go\n第二行：再看 store.js"
        assertTrue(
            OptimisticPromptReconciler.promptsMatch(
                multiHuman,
                "[PING REQ-1827-13] 进展？\n第一行：先看  agy_queue.go\n第二行：再看 store.js"
            )
        )

        // Multi-line human prompt with ConPTY punctuation drop inside sliding window
        val multiPunctHuman = "第一行——先看 agy_queue.go\n第二行——再看 store.js"
        assertTrue(
            OptimisticPromptReconciler.promptsMatch(
                multiPunctHuman,
                "[PING REQ-1827-13] 进展？\n第一行先看 agy_queue.go\n第二行再看 store.js\n[DONE REQ-1827-13] 完成"
            )
        )

        // 4. ConPTY punctuation drop (missing em-dash) inside a single merged line (>= 8 symbol-stripped chars)
        val punctHuman = "排查方案——确认 S1 与 S2 根因并补单测"
        assertTrue(
            OptimisticPromptReconciler.promptsMatch(
                punctHuman,
                "[PING REQ-1827-13] 确认进展\n排查方案确认 S1 与 S2 根因并补单测"
            )
        )

        // Single merged line >= 64 char truncation prefix with trailing ellipsis
        val long70 = "请帮我核对服务端与客户端在队列合并后的乐观气泡精确核销逻辑并补充完整的边界条件单元测试以覆盖所有异常分支场景从而彻底避免线上回归问题再次发生"
        assertTrue("expected >= 64 chars, got ${long70.length}", long70.length >= 64)
        val truncated64 = long70.take(64) + "..."
        assertTrue(
            OptimisticPromptReconciler.promptsMatch(
                long70,
                "[PING REQ-1827-13] 确认进展\n$truncated64"
            )
        )
        // Truncated line shorter than 64 chars must NOT false-match
        val truncatedShort = long70.take(50) + "..."
        assertFalse(
            OptimisticPromptReconciler.promptsMatch(
                long70,
                "[PING REQ-1827-13] 确认进展\n$truncatedShort"
            )
        )
    }

    @Test
    fun promptsMatchGuardsShortTokensAndSubstringCollisions() {
        // 5. Short reply ("好"/"ok") merged with a peer protocol line (incl. case-insensitive PROGRESS) reconciles
        assertTrue(OptimisticPromptReconciler.promptsMatch("好", "[PING REQ-1827-13] 进展？\n好"))
        assertTrue(OptimisticPromptReconciler.promptsMatch("ok", "[progress REQ-1827-13] 阶段同步\nok"))
        assertTrue(OptimisticPromptReconciler.promptsMatch("1", "1\n[ping REQ-1827-13] 确认收到"))

        // Short tokens NEVER false-match unrelated multi-line docs
        assertFalse(OptimisticPromptReconciler.promptsMatch("好", "第一行需求说明\n好\n第三行总结"))
        assertFalse(OptimisticPromptReconciler.promptsMatch("1", "选项列表：\n1\n2"))
        assertFalse(OptimisticPromptReconciler.promptsMatch("ok", "步骤一\nok\n步骤二"))

        // 6. Substring inside a longer line must NOT false-match (must respect newline segment boundary)
        assertFalse(OptimisticPromptReconciler.promptsMatch("不要直接提交代码", "说明文档\n请不要直接提交代码到主分支"))
        assertFalse(OptimisticPromptReconciler.promptsMatch("不要直接提交代码", "[PING REQ-1827-13] 进展？\n请不要直接提交代码到主分支"))
    }

    @Test
    fun reconcilePass1aAndPass1bReconcileAndSelfHealMergedPeerPrompts() {
        val nowMs = 1_760_000_000_000L
        val mergedLeading = "[PING REQ-1827-13] 当前进展如何，是否阻塞？\n$human51"
        val mergedTrailing = "$human51\n[PING REQ-1827-13] 当前进展如何，是否阻塞？"

        // 7. Pass 1a: immediate reconciliation for active sent prompt when CLI merged [PING ...] before human text
        val opt1 = OptimisticPrompt(
            id = "opt-pass1a",
            text = human51,
            createdAt = nowMs,
            status = "sent",
            sentAt = nowMs,
            baselineLastSeq = 10,
            baselineKnown = true
        )
        val prompts1 = mutableListOf(opt1)
        val consumed1 = mutableSetOf<Int>()
        val items1 = listOf(
            makeItem(10, "assistant", "上一轮完成"),
            makeItem(11, "user", mergedLeading)
        )
        OptimisticPromptReconciler.reconcile(
            prompts = prompts1,
            items = items1,
            runState = "running",
            nowMs = nowMs + 2_000L,
            reconcileDelayMs = 12_000L,
            runningGraceMs = 22_000L,
            consumedUserSeqs = consumed1,
            parseIsoUtcMillis = { nowMs + 1_000L }
        )
        assertEquals("Pass 1a must immediately reconcile merged leading-PING prompt", 0, prompts1.size)
        assertTrue(consumed1.contains(11))

        // 8. Pass 1b: self-heal an optimistic prompt that already degraded to unconfirmed before merged item arrived
        val opt2 = OptimisticPrompt(
            id = "opt-pass1b",
            text = human51,
            createdAt = nowMs,
            status = "unconfirmed",
            errorMsg = "终端未确认收到该消息，请检查终端状态或点击重发",
            sentAt = nowMs,
            baselineLastSeq = 20,
            baselineKnown = true
        )
        val prompts2 = mutableListOf(opt2)
        val consumed2 = mutableSetOf<Int>()
        val items2 = listOf(
            makeItem(20, "assistant", "上一轮完成"),
            makeItem(21, "user", mergedTrailing)
        )
        OptimisticPromptReconciler.reconcile(
            prompts = prompts2,
            items = items2,
            runState = "idle",
            nowMs = nowMs + 14_000L,
            reconcileDelayMs = 12_000L,
            runningGraceMs = 22_000L,
            consumedUserSeqs = consumed2,
            parseIsoUtcMillis = { nowMs + 13_000L }
        )
        assertEquals("Pass 1b must self-heal unconfirmed bubble once merged user item appears", 0, prompts2.size)
        assertTrue(consumed2.contains(21))
    }

    @Test
    fun reconcilePass2BlocksUnrelatedCaseInsensitiveProgressPeerInjection() {
        val nowMs = 1_760_000_000_000L
        val opt = OptimisticPrompt(
            id = "opt-progress-guard",
            text = "请帮我检查构建状态",
            createdAt = nowMs,
            status = "sent",
            sentAt = nowMs,
            baselineLastSeq = 30,
            baselineKnown = true
        )
        val prompts = mutableListOf(opt)
        val items = listOf(
            makeItem(30, "assistant", "上一轮完成"),
            makeItem(31, "user", "[progress REQ-1827-99] 子任务正在编译"),
            makeItem(32, "assistant", "收到进度更新")
        )
        OptimisticPromptReconciler.reconcile(
            prompts = prompts,
            items = items,
            runState = "idle",
            nowMs = nowMs + 2_000L,
            reconcileDelayMs = 12_000L,
            runningGraceMs = 22_000L,
            consumedUserSeqs = mutableSetOf(),
            parseIsoUtcMillis = { nowMs + 1_000L }
        )
        assertEquals(
            "Pass 2 must not falsely retire human prompt using an unrelated [progress ...] injection",
            1,
            prompts.size
        )
        assertEquals("sent", prompts[0].status)
    }

    @Test
    fun promptsMatchAdversarial400LineInputCompletesUnder50ms() {
        val bigRealLines = (0 until 400).map { i ->
            "日志行_${i}——包含大量中英文与符号：abc_def_ghi_jkl_mno_${i}"
        }
        val bigOptLines = (0 until 120).map { i ->
            "日志行_${i}——包含大量中英文与符号：abc_def_ghi_jkl_mno_${i}"
        }.toMutableList()
        bigOptLines[119] = "不匹配的尾行——触发完整滑窗遍历与符号预处理校验"
        val bigReal = bigRealLines.joinToString("\n")
        val bigOpt = bigOptLines.joinToString("\n")

        // Warm up JVM classloading & tiered JIT before measuring steady-state latency
        repeat(3) {
            OptimisticPromptReconciler.promptsMatch(bigOpt, bigReal)
        }

        val startNs = System.nanoTime()
        val matchedBig = OptimisticPromptReconciler.promptsMatch(bigOpt, bigReal)
        val elapsedMs = (System.nanoTime() - startNs) / 1_000_000L
        assertFalse(matchedBig)
        assertTrue(
            "400-line adversarial promptsMatch should finish within 50ms, took ${elapsedMs}ms",
            elapsedMs < 50L
        )

        // Also verify 120-line symbol-dropped tail match inside 400-line document hits accurately and fast
        val tailOpt = (280 until 400).joinToString("\n") { i ->
            "日志行_${i}包含大量中英文与符号：abc_def_ghi_jkl_mno_${i}"
        }
        val t1 = System.nanoTime()
        val matchedTail = OptimisticPromptReconciler.promptsMatch(tailOpt, bigReal)
        val tailMs = (System.nanoTime() - t1) / 1_000_000L
        assertTrue(matchedTail)
        assertTrue(
            "400-line tail symbol-tolerant promptsMatch should finish within 50ms, took ${tailMs}ms",
            tailMs < 50L
        )
    }
}
