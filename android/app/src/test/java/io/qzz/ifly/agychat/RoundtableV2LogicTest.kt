package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyApiClient
import io.qzz.ifly.agychat.data.AgyJsonParser
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pure-JVM unit tests for Roundtable 2.0 (`RoundtableV2Logic` + `AgyJsonParser` RFC 8259 parsers).
 * Covers:
 * - 7-state seat parsing (including `queued`, `failed` + `error_reason`, `skipped`, `timed_out`)
 * - 5-state `round_phase` parsing & legacy server derivation
 * - Structured debate sections (`agrees`/`disagrees`/`additions`) & plain-text fallback
 * - 3-section `summary_card` (`consensus` + `divergences`/`dissents` merge + `decisions_needed`)
 * - WS `roundtable_updated` monotonic `event_seq` dedup & delta merge
 * - `interject` anti-409 auto-downgrade during `RUNNING` / `CONVERGING` & 6-round / 4-interject cap
 * - `@member` mention extraction & idempotent insertion
 */
class RoundtableV2LogicTest {

    @Test
    fun parsesFullV2RoundtableJsonWith7SeatStates5PhasesSectionsAndDissents() {
        val raw = """
            {
              "ok": true,
              "roundtable": {
                "roundtable_id": "rt_a01c9b9f",
                "topic": "支付回调幂等与并发锁方案",
                "mode": "review",
                "status": "DONE",
                "round_phase": "completed",
                "current_round": 2,
                "max_rounds": 2,
                "auto_advance": true,
                "auto_converge": true,
                "interject_count": 1,
                "event_seq": 14,
                "round_timeout_sec": 180,
                "round_deadline_ms": 1798800000000,
                "seats": [
                  {"seat_id":"s1","wt_pid":101,"alias":"架构师","role_badge":"架构","color_slot":"blue","state":"replied","reply_count":2},
                  {"seat_id":"s2","wt_pid":102,"alias":"安全官","role_badge":"安全","color_slot":"emerald","state":"queued"},
                  {"seat_id":"s3","wt_pid":103,"alias":"后端开发","role_badge":"后端","color_slot":"amber","state":"thinking"},
                  {"seat_id":"s4","wt_pid":104,"alias":"测试","role_badge":"测试","color_slot":"rose","state":"failed","error_reason":"目标终端离线或不可用"},
                  {"seat_id":"s5","wt_pid":105,"alias":"运维","role_badge":"运维","color_slot":"slate","state":"skipped"}
                ],
                "messages": [
                  {
                    "msg_id": "m_1",
                    "round": 1,
                    "seat_id": "s1",
                    "alias": "架构师",
                    "role_badge": "架构",
                    "color_slot": "blue",
                    "kind": "opinion",
                    "content": "建议数据库唯一索引 + 状态机条件更新，再加 5 秒 Redis 防重。"
                  },
                  {
                    "msg_id": "m_2",
                    "round": 2,
                    "seat_id": "s3",
                    "alias": "后端开发",
                    "role_badge": "后端",
                    "color_slot": "amber",
                    "kind": "rebuttal",
                    "content": "【认同】认同 @架构师 的唯一索引方案。\n【反驳/保留意见】对 Redis 前置层有保留意见，当前 QPS 不高。\n【补充】上线前补压测。",
                    "structured_sections": {
                      "agrees": ["认同 @架构师 的唯一索引与状态机更新"],
                      "disagrees": ["对 @架构师 的 Redis 前置层持保留意见：当前 QPS 不高"],
                      "additions": ["补齐并发回调压测与告警监控"]
                    }
                  },
                  {
                    "msg_id": "m_3",
                    "round": 2,
                    "kind": "user_interject",
                    "content": "优先简单稳定，先不引入新中间件"
                  }
                ],
                "summary_card": {
                  "consensus": ["以数据库唯一索引 + 状态机条件更新作为强一致防线"],
                  "divergences": [
                    {
                      "point": "是否现在就加 5 秒 Redis 预防重",
                      "positions": [
                        {"seat":"@后端开发","color_slot":"amber","stance":"反对：当前 QPS 较低，直连 DB 最稳"}
                      ]
                    }
                  ],
                  "dissents": [
                    {
                      "seat": "架构师",
                      "color_slot": "blue",
                      "point": "是否现在就加 5 秒 Redis 预防重",
                      "reason": "担心大促瞬时重试打高 DB 连接数"
                    }
                  ],
                  "decisions_needed": ["本阶段是否暂不上 Redis，先落地 DB 唯一索引方案？"],
                  "recommended_next_action": "先落地 DB 唯一索引并补监控，大促前再评估 Redis",
                  "generated_by": "voice_llm"
                }
              }
            }
        """.trimIndent()

        val rt = AgyJsonParser.parseRoundtableRecordFromJson(raw)
        assertEquals("rt_a01c9b9f", rt.roundtableId)
        assertEquals("DONE", rt.status)
        assertEquals(RoundtableV2Logic.PHASE_COMPLETED, rt.roundPhase)
        assertTrue(rt.autoAdvance)
        assertTrue(rt.autoConverge)
        assertEquals(1, rt.interjectCount)
        assertEquals(14L, rt.eventSeq)
        assertEquals(5, rt.seats.size)
        assertEquals(RoundtableV2Logic.SEAT_REPLIED, rt.seats[0].state)
        assertEquals(RoundtableV2Logic.SEAT_QUEUED, rt.seats[1].state)
        assertEquals(RoundtableV2Logic.SEAT_THINKING, rt.seats[2].state)
        assertEquals(RoundtableV2Logic.SEAT_FAILED, rt.seats[3].state)
        assertEquals("目标终端离线或不可用", rt.seats[3].errorReason)
        assertEquals(RoundtableV2Logic.SEAT_SKIPPED, rt.seats[4].state)

        // Message structured sections & stance badges & reply quote
        assertEquals(3, rt.messages.size)
        val r2Msg = rt.messages[1]
        assertNotNull(r2Msg.structuredSections)
        assertEquals(1, r2Msg.structuredSections!!.agrees.size)
        assertEquals(1, r2Msg.structuredSections!!.disagrees.size)
        assertEquals(1, r2Msg.structuredSections!!.additions.size)

        val stances = RoundtableV2Logic.resolveMessageStances(r2Msg)
        assertTrue(stances.any { it.kind == RoundtableV2Logic.StanceKind.AGREE && it.label.contains("架构师") })
        assertTrue(stances.any { it.kind == RoundtableV2Logic.StanceKind.RESERVE })

        val quote = RoundtableV2Logic.extractReplyQuote(r2Msg, listOf(rt.messages[0]))
        assertNotNull(quote)
        assertEquals("回应 @架构师", quote!!.targetLabel)
        assertTrue(quote.excerpt.contains("数据库唯一索引"))

        // 3-section summary card merges divergences + dissents under the same point cleanly
        val card = rt.summaryCard
        assertNotNull(card)
        assertEquals(1, card!!.dissents.size)
        val mergedDivs = RoundtableV2Logic.buildMergedDivergenceRows(card)
        assertEquals(1, mergedDivs.size)
        assertEquals(2, mergedDivs[0].items.size)
        assertEquals("@后端开发", mergedDivs[0].items[0].seat)
        assertEquals("@架构师", mergedDivs[0].items[1].seat)
        assertEquals("保留意见", mergedDivs[0].items[1].stanceTag)

        val md = RoundtableV2Logic.buildFullConclusionMarkdown(rt)
        assertTrue(md.contains("1. 达成共识"))
        assertTrue(md.contains("2. 保留意见与分歧"))
        assertTrue(md.contains("3. 待你决策"))
        assertTrue(md.contains("@架构师"))
    }

    @Test
    fun legacyServerPayloadWithoutV2FieldsFallsBackCleanly() {
        val legacyRaw = """
            {
              "roundtable_id": "rt_legacy01",
              "topic": "旧版服务端圆桌",
              "status": "RUNNING",
              "current_round": 2,
              "max_rounds": 2,
              "auto_advance": false,
              "seats": [
                {"seat_id":"s1","alias":"研发","state":"thinking"},
                {"seat_id":"s2","alias":"测试","state":"replied"}
              ],
              "messages": [
                {"msg_id":"m1","round":2,"seat_id":"s2","alias":"测试","kind":"rebuttal","content":"纯文本互评回复，没有 structured_sections"}
              ]
            }
        """.trimIndent()

        val rt = AgyJsonParser.parseRoundtableRecordFromJson(legacyRaw)
        assertEquals("", rt.roundPhase)
        assertEquals(RoundtableV2Logic.PHASE_CROSS_DEBATE, RoundtableV2Logic.resolveEffectivePhase(rt))
        assertEquals("第 2 轮 · 交叉辩论", RoundtableV2Logic.phaseBadgeLabel(rt))
        assertFalse(rt.autoAdvance)
        assertFalse(rt.autoConverge)
        assertEquals(0, rt.interjectCount)
        assertEquals(0L, rt.eventSeq)
        assertNull(rt.messages[0].structuredSections)
        assertEquals("补充建议", RoundtableV2Logic.resolveMessageStances(rt.messages[0]).first().label)
    }

    @Test
    fun wsRoundtableUpdatedEventMergesAndDeduplicatesByMonotonicEventSeq() {
        val base = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = "rt_ws01",
            topic = "WS 去重测试",
            status = "RUNNING",
            roundPhase = RoundtableV2Logic.PHASE_INITIAL_OPINIONS,
            currentRound = 1,
            maxRounds = 2,
            eventSeq = 5L,
            seats = listOf(
                Wave3AndroidLogic.RoundtableSeat(seatId = "s1", alias = "架构师", state = RoundtableV2Logic.SEAT_THINKING),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s2", alias = "测试", state = RoundtableV2Logic.SEAT_QUEUED)
            )
        )

        // Stale event_seq <= 5 must be rejected
        val staleRaw = """
            {"type":"roundtable_updated","roundtable_id":"rt_ws01","event_seq":4,"status":"RUNNING","current_round":1}
        """.trimIndent()
        val staleEv = AgyJsonParser.parseRoundtableUpdateEventFromJson(staleRaw)
        assertNotNull(staleEv)
        val staleRes = RoundtableV2Logic.mergeRoundtableUpdateEvent(base, staleEv!!)
        assertFalse(staleRes.applied)
        assertEquals(5L, staleRes.roundtable.eventSeq)

        // Newer event_seq = 6 updates seat states & appends latest_message
        val newerRaw = """
            {
              "type": "roundtable_updated",
              "roundtable_id": "rt_ws01",
              "event_seq": 6,
              "status": "RUNNING",
              "round_phase": "cross_debate",
              "current_round": 2,
              "max_rounds": 2,
              "changed_seat_id": "s1",
              "seats": [
                {"seat_id":"s1","alias":"架构师","state":"replied","reply_count":1},
                {"seat_id":"s2","alias":"测试","state":"thinking","reply_count":0}
              ],
              "latest_msg_id": "m_006",
              "latest_message": {
                "msg_id": "m_006",
                "round": 2,
                "seat_id": "s1",
                "alias": "架构师",
                "kind": "rebuttal",
                "content": "第 2 轮交叉辩论内容"
              }
            }
        """.trimIndent()
        val newerEv = AgyJsonParser.parseRoundtableUpdateEventFromJson(newerRaw)!!
        val res = RoundtableV2Logic.mergeRoundtableUpdateEvent(base, newerEv)
        assertTrue(res.applied)
        assertFalse(res.needsFullRefresh)
        assertEquals(6L, res.roundtable.eventSeq)
        assertEquals(2, res.roundtable.currentRound)
        assertEquals(RoundtableV2Logic.PHASE_CROSS_DEBATE, res.roundtable.roundPhase)
        assertEquals(RoundtableV2Logic.SEAT_REPLIED, res.roundtable.seats[0].state)
        assertEquals(1, res.roundtable.messages.size)
        assertEquals("m_006", res.roundtable.messages[0].msgId)

        // Duplicate event_seq = 6 ignored
        val dupRes = RoundtableV2Logic.mergeRoundtableUpdateEvent(res.roundtable, newerEv)
        assertFalse(dupRes.applied)

        // Delta frame with only latest_msg_id (no latest_message) triggers needsFullRefresh
        val idOnlyRaw = """
            {"type":"roundtable_updated","roundtable_id":"rt_ws01","event_seq":7,"status":"RUNNING","latest_msg_id":"m_007"}
        """.trimIndent()
        val idOnlyEv = AgyJsonParser.parseRoundtableUpdateEventFromJson(idOnlyRaw)!!
        val idOnlyRes = RoundtableV2Logic.mergeRoundtableUpdateEvent(res.roundtable, idOnlyEv)
        assertTrue(idOnlyRes.applied)
        assertTrue(idOnlyRes.needsFullRefresh)

        // Gap in event_seq (7 -> 10) also flags needsFullRefresh so missed messages are recovered
        val gapRaw = """
            {"type":"roundtable_updated","roundtable_id":"rt_ws01","event_seq":10,"status":"RUNNING","current_round":2}
        """.trimIndent()
        val gapEv = AgyJsonParser.parseRoundtableUpdateEventFromJson(gapRaw)!!
        val gapRes = RoundtableV2Logic.mergeRoundtableUpdateEvent(idOnlyRes.roundtable, gapEv)
        assertTrue(gapRes.applied)
        assertTrue(gapRes.needsFullRefresh)

        // Monotonic guard rejects slower HTTP response with older event_seq while keeping max interjectCount
        val newerLocal = gapRes.roundtable.copy(interjectCount = 1)
        val slowerHttp = newerLocal.copy(eventSeq = 8L, status = "RUNNING", interjectCount = 2)
        val (selected, shouldRender) = RoundtableV2Logic.selectMonotonicRoundtable(newerLocal, slowerHttp)
        assertFalse(shouldRender)
        assertEquals(10L, selected.eventSeq)
        assertEquals(2, selected.interjectCount)
    }

    @Test
    fun interjectPolicyAutoDowngradesDuringRunningAndEnforcesCaps() {
        val runningThinking = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = "rt_1",
            topic = "测试防 409",
            status = "RUNNING",
            currentRound = 1,
            maxRounds = 2,
            seats = listOf(
                Wave3AndroidLogic.RoundtableSeat(seatId = "s1", alias = "架构师", state = RoundtableV2Logic.SEAT_THINKING),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s2", alias = "测试", state = RoundtableV2Logic.SEAT_REPLIED)
            )
        )
        val pRun = RoundtableV2Logic.resolveInterjectPolicy(runningThinking)
        assertTrue(pRun.inputEnabled)
        assertTrue(pRun.sendEnabled)
        assertFalse("RUNNING with thinking seat must auto-downgrade trigger_round=false to prevent 409", pRun.triggerRound)
        assertEquals("发补充", pRun.buttonLabel)

        // RUNNING with pending seat must also auto-downgrade (1:1 with server isRoundtableSeatActive)
        val runningPending = runningThinking.copy(
            seats = listOf(
                Wave3AndroidLogic.RoundtableSeat(seatId = "s1", alias = "架构师", state = RoundtableV2Logic.SEAT_PENDING),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s2", alias = "测试", state = RoundtableV2Logic.SEAT_REPLIED)
            )
        )
        assertFalse(RoundtableV2Logic.resolveInterjectPolicy(runningPending).triggerRound)

        // STOPPED roundtable cannot call /converge (server returns 409 already_stopped)
        val stoppedWithReply = runningThinking.copy(status = "STOPPED")
        assertFalse(RoundtableV2Logic.canConvergeRoundtable(stoppedWithReply))
        assertTrue(RoundtableV2Logic.canConvergeRoundtable(runningThinking))

        val converging = runningThinking.copy(status = "CONVERGING")
        val pConv = RoundtableV2Logic.resolveInterjectPolicy(converging)
        assertFalse(pConv.inputEnabled)
        assertFalse(pConv.sendEnabled)

        val doneReady = runningThinking.copy(
            status = "DONE",
            currentRound = 2,
            interjectCount = 1,
            seats = runningThinking.seats.map { it.copy(state = RoundtableV2Logic.SEAT_REPLIED) }
        )
        val pDone = RoundtableV2Logic.resolveInterjectPolicy(doneReady)
        assertTrue(pDone.inputEnabled)
        assertTrue(pDone.triggerRound)
        assertTrue(pDone.autoConverge)
        assertEquals("发送", pDone.buttonLabel)

        // Hard cap: 4 interjects OR 6 rounds locks triggerRound=false with notice banner
        val atInterjectCap = doneReady.copy(interjectCount = 4)
        val pCap1 = RoundtableV2Logic.resolveInterjectPolicy(atInterjectCap)
        assertTrue(pCap1.inputEnabled)
        assertFalse(pCap1.triggerRound)
        assertTrue(pCap1.limitBanner.contains("6 轮"))

        val atRoundCap = doneReady.copy(currentRound = 6, interjectCount = 2)
        val pCap2 = RoundtableV2Logic.resolveInterjectPolicy(atRoundCap)
        assertFalse(pCap2.triggerRound)
        assertTrue(pCap2.limitBanner.isNotEmpty())
    }

    @Test
    fun mentionExtractionAndHistoricalSummaryTimelinePreservation() {
        val seats = listOf(
            Wave3AndroidLogic.RoundtableSeat(seatId = "s1", alias = "架构师", roleBadge = "架构"),
            Wave3AndroidLogic.RoundtableSeat(seatId = "s2", alias = "test2", roleBadge = "测试")
        )
        assertEquals(
            listOf("架构师", "test2"),
            RoundtableV2Logic.extractTargetSeatsFromInput("请 @架构师 和 @test2 重点评估回滚风险", seats)
        )
        assertTrue(RoundtableV2Logic.extractTargetSeatsFromInput("大家总体上再对齐一下", seats).isEmpty())

        assertEquals("@架构师 ", RoundtableV2Logic.insertMentionToken("", "架构师"))
        assertEquals("@架构师 ", RoundtableV2Logic.insertMentionToken("@架构师", "架构师"))
        assertEquals("优先稳定 @test2 ", RoundtableV2Logic.insertMentionToken("优先稳定", "@test2"))

        // Historical round-2 summary remains in timeline while only the latest summary is deduplicated against summaryCard
        val msgs = listOf(
            Wave3AndroidLogic.RoundtableMessage(msgId = "m1", round = 2, kind = "summary", content = "旧轮结论"),
            Wave3AndroidLogic.RoundtableMessage(msgId = "m2", round = 3, kind = "user_interject", content = "追问"),
            Wave3AndroidLogic.RoundtableMessage(msgId = "m3", round = 3, kind = "summary", content = "最新结论")
        )
        val filtered = RoundtableV2Logic.filterGroupTimelineMessages(msgs, hasSummaryCard = true)
        assertEquals(2, filtered.size)
        assertEquals("m1", filtered[0].msgId)
        assertEquals("m2", filtered[1].msgId)
    }

    @Test
    fun parsesRoundtableListAndInterjectResponsesOnPureJvm() {
        val listRaw = """
            {
              "ok": true,
              "roundtables": [
                {"roundtable_id":"rt_a","topic":"议题A","status":"RUNNING","round_phase":"initial_opinions","current_round":1,"max_rounds":2,"event_seq":3},
                {"roundtable_id":"rt_b","topic":"议题B","status":"DONE","round_phase":"completed","current_round":2,"max_rounds":2,"event_seq":9}
              ]
            }
        """.trimIndent()
        val list = AgyJsonParser.parseRoundtableListFromJson(listRaw)
        assertEquals(2, list.size)
        assertEquals("rt_a", list[0].roundtableId)
        assertEquals(9L, list[1].eventSeq)

        val interjectRaw = """
            {
              "ok": true,
              "triggered_round": 3,
              "message": {
                "msg_id": "m_009",
                "round": 3,
                "kind": "user_interject",
                "content": "请 @测试 评估回滚"
              },
              "roundtable": {
                "roundtable_id": "rt_b",
                "topic": "议题B",
                "status": "RUNNING",
                "round_phase": "followup",
                "current_round": 3,
                "max_rounds": 3,
                "interject_count": 1,
                "event_seq": 10
              }
            }
        """.trimIndent()
        val res = AgyJsonParser.parseRoundtableInterjectResultFromJson(interjectRaw)
        assertTrue(res.ok)
        assertEquals(3, res.triggeredRound)
        assertEquals("m_009", res.message?.msgId)
        assertEquals(RoundtableV2Logic.PHASE_FOLLOWUP, res.roundtable.roundPhase)
        assertEquals(1, res.roundtable.interjectCount)
        assertEquals(10L, res.roundtable.eventSeq)
    }

    @Test
    fun decisionsForUserAliasAndSummaryAuthorFallbackWorkCleanly() {
        val raw = """
            {
              "roundtable_id": "rt_alias",
              "topic": "字段兼容测试",
              "status": "DONE",
              "summary_card": {
                "consensus": ["共识项 1"],
                "decisions_for_user": ["请拍板是否启用灰度发布"]
              }
            }
        """.trimIndent()
        val rt = AgyJsonParser.parseRoundtableRecordFromJson(raw)
        assertEquals(listOf("请拍板是否启用灰度发布"), rt.summaryCard?.decisionsNeeded)

        val emptySummaryMsg = Wave3AndroidLogic.RoundtableMessage(msgId = "m_sum", round = 2, kind = "summary", content = "总结正文")
        assertEquals("圆桌总结", RoundtableV2Logic.messageAuthorDisplayName(emptySummaryMsg))
        val emptyMemberMsg = Wave3AndroidLogic.RoundtableMessage(msgId = "m_mem", round = 1, kind = "opinion", content = "观点正文")
        assertEquals("圆桌成员", RoundtableV2Logic.messageAuthorDisplayName(emptyMemberMsg))
        val namedMsg = Wave3AndroidLogic.RoundtableMessage(msgId = "m_named", round = 1, alias = "架构师", kind = "opinion", content = "观点")
        assertEquals("@架构师", RoundtableV2Logic.messageAuthorDisplayName(namedMsg))

        // Historical round-2 divider stays "互评交锋" even after round 3+ followup starts
        assertTrue(RoundtableV2Logic.roundDividerText(round = 2, seatCount = 3, isFollowup = false).contains("互评交锋"))
        assertTrue(RoundtableV2Logic.roundDividerText(round = 3, seatCount = 3, isFollowup = true).contains("追问续聊"))
    }

    @Test
    fun gapBackfillControllerRetriesWhenOvertakenByNewerWsEventSeq() {
        val ctrl = RoundtableV2Logic.GapBackfillController()
        val rtSeq5 = Wave3AndroidLogic.RoundtableRecord(roundtableId = "rt_gap", topic = "补拉测试", eventSeq = 5L)
        val rtSeq8 = rtSeq5.copy(eventSeq = 8L)
        val rtSeq10 = rtSeq5.copy(eventSeq = 10L)

        // Initial backfill starts
        assertTrue(ctrl.requestBackfill())
        assertTrue(ctrl.inFlight)
        // Concurrent WS gap arrives while first fetch is in flight -> queued as pendingGapBackfill
        assertFalse(ctrl.requestBackfill())
        assertTrue(ctrl.pendingGapBackfill)

        // First fetch returns stale seq=6 after WS already pushed current to seq=8 -> must trigger follow-up fetch
        val res1 = ctrl.onFetchCompleted(current = rtSeq8, fresh = rtSeq5.copy(eventSeq = 6L))
        assertFalse(res1.applySnapshot)
        assertTrue(res1.shouldFollowupBackfill)
        assertTrue(ctrl.inFlight)
        assertEquals(8L, res1.updatedRecord.eventSeq)

        // Follow-up fetch catches up with seq=10 >= 8 -> applied cleanly and clears pending state
        val res2 = ctrl.onFetchCompleted(current = rtSeq8, fresh = rtSeq10)
        assertTrue(res2.applySnapshot)
        assertFalse(res2.shouldFollowupBackfill)
        assertFalse(ctrl.inFlight)
        assertFalse(ctrl.pendingGapBackfill)
        assertEquals(10L, res2.updatedRecord.eventSeq)
    }

    @Test
    fun gapBackfillControllerHandlesErrorsActionInFlightCapResetAndLegacyServer() {
        val ctrl = RoundtableV2Logic.GapBackfillController(maxConsecutiveFollowups = 2)
        val rtSeq5 = Wave3AndroidLogic.RoundtableRecord(roundtableId = "rt_edge", topic = "边界", eventSeq = 5L)
        val rtSeq8 = rtSeq5.copy(eventSeq = 8L)

        // 1. Network error (fresh == null) clears inFlight without deadlock
        assertTrue(ctrl.requestBackfill())
        val errRes = ctrl.onFetchCompleted(current = rtSeq5, fresh = null, actionInFlight = false)
        assertFalse(errRes.applySnapshot)
        assertFalse(errRes.shouldFollowupBackfill)
        assertFalse(ctrl.inFlight)

        // 2. Network error during actionInFlight retains pendingGapBackfill for post-action retry
        assertTrue(ctrl.requestBackfill())
        val actErrRes = ctrl.onFetchCompleted(current = rtSeq5, fresh = null, actionInFlight = true)
        assertFalse(actErrRes.applySnapshot)
        assertFalse(actErrRes.shouldFollowupBackfill)
        assertFalse(ctrl.inFlight)
        assertTrue(ctrl.pendingGapBackfill)

        // 3. Followup cap stops automatic retries, and a new idle requestBackfill() resets the cap
        assertTrue(ctrl.requestBackfill())
        assertTrue(ctrl.onFetchCompleted(current = rtSeq8, fresh = rtSeq5).shouldFollowupBackfill)
        assertTrue(ctrl.onFetchCompleted(current = rtSeq8, fresh = rtSeq5).shouldFollowupBackfill)
        val capped = ctrl.onFetchCompleted(current = rtSeq8, fresh = rtSeq5)
        assertFalse(capped.shouldFollowupBackfill)
        assertFalse(ctrl.inFlight)
        assertTrue(ctrl.pendingGapBackfill)

        // New idle cycle resets consecutiveFollowups so follow-up works again
        assertTrue(ctrl.requestBackfill())
        assertTrue(ctrl.onFetchCompleted(current = rtSeq8, fresh = rtSeq5).shouldFollowupBackfill)
        ctrl.reset()
        assertFalse(ctrl.inFlight)
        assertFalse(ctrl.pendingGapBackfill)

        // 4. Legacy server (eventSeq == 0L) runs one extra pass if another gap arrived mid-fetch
        val legacyRt = Wave3AndroidLogic.RoundtableRecord(roundtableId = "rt_legacy", topic = "旧版", eventSeq = 0L)
        assertTrue(ctrl.requestBackfill())
        assertFalse(ctrl.requestBackfill()) // sets pendingGapBackfill while inFlight
        val legacyRes = ctrl.onFetchCompleted(current = legacyRt, fresh = legacyRt, actionInFlight = false)
        assertTrue(legacyRes.applySnapshot)
        assertTrue(legacyRes.shouldFollowupBackfill)
        assertTrue(ctrl.inFlight)
    }

    @Test
    fun classifyRoundtableHttpErrorDistinguishesBusiness404FromLegacyRoute() {
        val bizRt404 = AgyApiClient.classifyRoundtableHttpError(
            httpCode = 404,
            contentType = "application/json; charset=utf-8",
            body = """{"ok":false,"code":"not_found","error":"未找到圆桌会话"}""",
            legacyUnsupportedMessage = "旧版不支持"
        )
        assertFalse(bizRt404.isLegacyRouteMissing)
        assertTrue(bizRt404.hasServerMessage)
        assertEquals("not_found", bizRt404.errorCode)
        assertEquals("未找到圆桌会话", bizRt404.readableMessage)

        val bizSeat404 = AgyApiClient.classifyRoundtableHttpError(
            httpCode = 404,
            contentType = "application/json",
            body = """{"ok":false,"code":"seat_not_found","error":"未找到目标席位 s9"}""",
            legacyUnsupportedMessage = "旧版不支持"
        )
        assertFalse(bizSeat404.isLegacyRouteMissing)
        assertTrue(bizSeat404.hasServerMessage)
        assertEquals("seat_not_found", bizSeat404.errorCode)
        assertEquals("未找到目标席位 s9", bizSeat404.readableMessage)

        val codeOnlyBiz404 = AgyApiClient.classifyRoundtableHttpError(
            httpCode = 404,
            contentType = "application/json",
            body = """{"ok":false,"code":"seat_not_found"}""",
            legacyUnsupportedMessage = "旧版不支持"
        )
        assertFalse(codeOnlyBiz404.isLegacyRouteMissing)
        assertFalse(codeOnlyBiz404.hasServerMessage)
        assertEquals("未找到目标席位", codeOnlyBiz404.readableMessage)

        val emptyErrField = AgyApiClient.classifyRoundtableHttpError(
            httpCode = 409,
            contentType = "application/json",
            body = """{"ok":false,"code":"invalid_state","error":""}""",
            legacyUnsupportedMessage = "旧版不支持"
        )
        assertFalse(emptyErrField.isLegacyRouteMissing)
        assertFalse(emptyErrField.hasServerMessage)
        assertEquals("invalid_state", emptyErrField.errorCode)

        val legacy404 = AgyApiClient.classifyRoundtableHttpError(
            httpCode = 404,
            contentType = "text/plain; charset=utf-8",
            body = "404 page not found\n",
            legacyUnsupportedMessage = "旧版不支持"
        )
        assertTrue(legacy404.isLegacyRouteMissing)
        assertEquals("旧版不支持", legacy404.readableMessage)

        val empty404 = AgyApiClient.classifyRoundtableHttpError(
            httpCode = 404,
            contentType = null,
            body = "",
            legacyUnsupportedMessage = "旧版不支持"
        )
        assertTrue(empty404.isLegacyRouteMissing)

        val html404 = AgyApiClient.classifyRoundtableHttpError(
            httpCode = 404,
            contentType = "text/html",
            body = "<html><body>404 Not Found</body></html>",
            legacyUnsupportedMessage = "旧版不支持"
        )
        assertTrue(html404.isLegacyRouteMissing)

        val arrayJson404 = AgyApiClient.classifyRoundtableHttpError(
            httpCode = 404,
            contentType = "application/json",
            body = "[]",
            legacyUnsupportedMessage = "旧版不支持"
        )
        assertTrue(arrayJson404.isLegacyRouteMissing)

        val malformedJson404 = AgyApiClient.classifyRoundtableHttpError(
            httpCode = 404,
            contentType = "application/json",
            body = "{broken",
            legacyUnsupportedMessage = "旧版不支持"
        )
        assertTrue(malformedJson404.isLegacyRouteMissing)

        val legacy405 = AgyApiClient.classifyRoundtableHttpError(
            httpCode = 405,
            contentType = "text/plain",
            body = "Method Not Allowed",
            legacyUnsupportedMessage = "旧版不支持"
        )
        assertTrue(legacy405.isLegacyRouteMissing)

        val legacy501 = AgyApiClient.classifyRoundtableHttpError(
            httpCode = 501,
            contentType = "text/plain",
            body = "Not Implemented",
            legacyUnsupportedMessage = "旧版不支持"
        )
        assertTrue(legacy501.isLegacyRouteMissing)
    }

    @Test
    fun mentionShortCodeBoundaryDoneConvergeGuardAndPathEncodingWork() {
        val seats = listOf(
            Wave3AndroidLogic.RoundtableSeat(seatId = "s1", alias = "架构师", shortCode = "7693"),
            Wave3AndroidLogic.RoundtableSeat(seatId = "s2", alias = "测试", shortCode = "ab12")
        )
        // Supports @#shortCode and CJK-adjacent mention, ignores email addresses (including underscore local parts)
        assertEquals(
            listOf("架构师", "测试"),
            RoundtableV2Logic.extractTargetSeatsFromInput(
                "请@#7693 和 @#ab12 核对 user@example.com 回调",
                seats
            )
        )
        assertEquals(
            listOf("架构师"),
            RoundtableV2Logic.extractTargetSeatsFromInput("请@架构师 复核一下", seats)
        )
        assertTrue(
            RoundtableV2Logic.extractTargetSeatsFromInput("联系 dev@7693.io 或 dev_@7693.io 即可", seats).isEmpty()
        )

        // DONE roundtable cannot converge even if summaryCard is absent
        val doneNoCard = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = "rt_done",
            topic = "已结束",
            status = "DONE",
            seats = listOf(Wave3AndroidLogic.RoundtableSeat(seatId = "s1", state = RoundtableV2Logic.SEAT_REPLIED)),
            summaryCard = null
        )
        assertFalse(RoundtableV2Logic.canConvergeRoundtable(doneNoCard))

        // Path segment encodes spaces as %20 instead of +
        assertEquals("seat%201%2Fbeta", AgyApiClient.encodeUrlPathSegment(" seat 1/beta "))
    }
}
