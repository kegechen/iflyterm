package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyApiClient
import io.qzz.ifly.agychat.data.AgyChatItem
import io.qzz.ifly.agychat.data.AgyJsonParser
import io.qzz.ifly.agychat.data.AgyTabSummary
import io.qzz.ifly.agychat.data.RoundtableChatMeta
import io.qzz.ifly.agychat.data.SessionStateHelper
import java.util.TimeZone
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

    // =========================================================================
    // Roundtable 3.0 Pure-JVM Unit Tests
    // =========================================================================

    @Test
    fun v3_parsesFullV3RecordListPayloadConversationsActiveRoundtablesAndChatMeta() {
        val v3Raw = """
            {
              "ok": true,
              "roundtable": {
                "roundtable_id": "rt_v3_001",
                "schema_version": 3,
                "topic": "手机端聊天字体档位方案",
                "mode": "review",
                "status": "DONE",
                "round_phase": "completed",
                "current_round": 3,
                "max_rounds": 3,
                "auto_advance": true,
                "auto_converge": true,
                "interject_count": 0,
                "note_interject_count": 1,
                "event_seq": 42,
                "speak_queue": ["s3", "s4"],
                "active_speaker_seat_id": "s2",
                "speak_pacing_ms": 600,
                "created_at_ms": 1735776724000,
                "updated_at_ms": 1735776938000,
                "message_count": 9,
                "latest_message_preview": "赞成三档方案",
                "vote_proposals": [
                  {"proposal_id": "p1", "title": "采用紧凑/标准/大字三档 + 1.35x 封顶", "summary": "控制字号上限"},
                  {"proposal_id": "p2", "title": "紧凑档正文下限锁定 13sp", "summary": "避免中文粘连"}
                ],
                "seats": [
                  {"seat_id":"s1","wt_pid":101,"alias":"架构师","role_badge":"架构","color_slot":"blue","state":"replied","reply_count":3,"speak_order":1,"thinking_duration_ms":8400,"spoken_at_ms":1735776732000},
                  {"seat_id":"s2","wt_pid":102,"alias":"UI设计","role_badge":"UI","color_slot":"emerald","state":"speaking","reply_count":2,"speak_order":2,"thinking_started_at_ms":1735776725000,"thought_completed_at_ms":1735776739000,"thinking_duration_ms":14000},
                  {"seat_id":"s3","wt_pid":103,"alias":"后端开发","role_badge":"后端","color_slot":"amber","state":"queued_to_speak","queue_position":1},
                  {"seat_id":"s4","wt_pid":104,"alias":"测试","role_badge":"测试","color_slot":"rose","state":"thinking"}
                ],
                "messages": [
                  {
                    "msg_id": "m_r2_1",
                    "round": 2,
                    "seat_id": "s2",
                    "alias": "UI设计",
                    "role_badge": "UI",
                    "color_slot": "emerald",
                    "kind": "rebuttal",
                    "speak_order": 2,
                    "thinking_duration_ms": 14000,
                    "spoken_at_ms": 1735776800000,
                    "content": "支持三档方案，但正文不能低于 13sp。",
                    "stances": [
                      {"target_seat": "@架构师", "position": "support", "reason": "三档与 1.35x 封顶合理"},
                      {"target_seat": "后端开发", "position": "oppose", "reason": "统一 12sp 会导致中文粘连"}
                    ],
                    "final_thought": "分层字号（正文>=13sp / 代码 11.5sp）+ 仅作用于消息流"
                  },
                  {
                    "msg_id": "m_r3_1",
                    "round": 3,
                    "seat_id": "s1",
                    "alias": "架构师",
                    "role_badge": "架构",
                    "color_slot": "blue",
                    "kind": "vote",
                    "speak_order": 1,
                    "thinking_duration_ms": 6200,
                    "spoken_at_ms": 1735776900000,
                    "content": "对两项议案均投赞成票。",
                    "votes": [
                      {"proposal_id": "p1", "title": "采用三档 + 1.35x 封顶", "choice": "approve", "reason": "兼顾信息密度与可读性"},
                      {"proposal_id": "p2", "proposal_title": "紧凑档正文下限 13sp", "ballot": "abstain", "reason": "需实机验证 360dp 表现"}
                    ]
                  }
                ],
                "summary_card": {
                  "consensus": ["提供三档字体，总倍率封顶 1.35x"],
                  "decisions_needed": ["拍板紧凑档正文下限 13sp 还是 12sp"],
                  "recommended_next_action": "优先按三档 + 分层下限落地",
                  "generated_by": "vote_tally",
                  "vote_tally": [
                    {
                      "proposal_id": "p1",
                      "topic": "采用三档 + 1.35x 封顶",
                      "approve_count": 3,
                      "reject_count": 0,
                      "reserve_count": 1,
                      "total_voters": 4,
                      "unvoted_seats": [],
                      "outcome": "agreed",
                      "voters": [
                        {"seat_id":"s1","alias":"架构师","color_slot":"blue","choice":"approve","reason":"稳妥"},
                        {"seat_id":"s2","alias":"UI设计","color_slot":"emerald","choice":"approve","reason":"清晰"},
                        {"seat_id":"s4","alias":"测试","color_slot":"rose","choice":"approve","reason":"可测"},
                        {"seat_id":"s3","alias":"后端开发","color_slot":"amber","choice":"reserve","reason":"关注复杂度"}
                      ]
                    },
                    {
                      "proposal_id": "p2",
                      "title": "紧凑档正文下限 13sp vs 12sp",
                      "approve_count": 2,
                      "reject_count": 1,
                      "abstain_count": 1,
                      "total_voters": 4,
                      "outcome": "disputed",
                      "outcome_reason": "has_rejection",
                      "decision_prompt": "是否锁死正文 >=13sp 而仅代码块 11.5sp？",
                      "ballots": [
                        {"seat_id":"s2","alias":"UI设计","color_slot":"emerald","ballot":"approve","reason":"防粘连"},
                        {"seat_id":"s3","alias":"后端开发","color_slot":"amber","ballot":"reject","reason":"希望统一 12sp"}
                      ]
                    }
                  ],
                  "agreed_items": [
                    {"proposal_id":"p1","topic":"采用三档 + 1.35x 封顶","approve_count":3,"reject_count":0,"reserve_count":1,"total_voters":4,"outcome":"agreed"}
                  ],
                  "disputed_items": [
                    {
                      "proposal_id":"p2",
                      "topic":"紧凑档正文下限 13sp vs 12sp",
                      "approve_count":2,
                      "reject_count":1,
                      "reserve_count":1,
                      "total_voters":4,
                      "outcome":"disputed",
                      "decision_prompt":"请拍板分层 13sp 还是统一 12sp",
                      "positions":[
                        {"seat":"@UI设计","color_slot":"emerald","stance":"正文锁死>=13sp"},
                        {"seat":"@后端开发","color_slot":"amber","stance":"统一12sp换取单行字数"}
                      ]
                    }
                  ],
                  "rejected_items": [
                    {"proposal_id":"p3","topic":"取消紧凑档","approve_count":0,"reject_count":3,"reserve_count":1,"total_voters":4,"outcome":"rejected"}
                  ]
                }
              }
            }
        """.trimIndent()

        val rt = AgyJsonParser.parseRoundtableRecordFromJson(v3Raw)
        assertEquals(3, rt.schemaVersion)
        assertTrue(RoundtableV2Logic.isV3Roundtable(rt))
        assertEquals(3, rt.maxRounds)
        assertEquals(listOf("s3", "s4"), rt.speakQueue)
        assertEquals("s2", rt.activeSpeakerSeatId)
        assertEquals(600L, rt.speakPacingMs)
        assertEquals(2, rt.voteProposals.size)
        assertEquals("p1", rt.voteProposals[0].proposalId)
        assertEquals(9, rt.effectiveMessageCount)
        assertEquals("赞成三档方案", rt.latestMessagePreview)
        assertEquals(1, rt.noteInterjectCount)

        // Seats 3.0 fields
        assertEquals(1, rt.seats[0].speakOrder)
        assertEquals(8400L, rt.seats[0].thinkingDurationMs)
        assertEquals(RoundtableV2Logic.SEAT_SPEAKING, rt.seats[1].state)
        assertEquals(RoundtableV2Logic.SEAT_QUEUED_TO_SPEAK, rt.seats[2].state)
        assertEquals(1, rt.seats[2].queuePosition)

        // R2 stances & final_thought / finalView alias
        val r2 = rt.messages[0]
        assertEquals(2, r2.stances.size)
        assertEquals("support", r2.stances[0].position)
        assertEquals("oppose", r2.stances[1].position)
        assertEquals(r2.finalThought, r2.finalView)
        assertTrue(r2.finalView.contains("分层字号"))

        // R3 votes (including proposal_title + ballot: abstain -> reserve compatibility)
        val r3 = rt.messages[1]
        assertEquals("vote", r3.kind)
        assertEquals(2, r3.votes.size)
        assertEquals("approve", r3.votes[0].choice)
        assertEquals("reserve", r3.votes[1].choice)
        assertEquals("紧凑档正文下限 13sp", r3.votes[1].title)

        // Summary card 3.0 fields
        val sc = rt.summaryCard!!
        assertEquals(2, sc.voteTally.size)
        assertEquals(1, sc.voteTally[1].reserveCount) // parsed from abstain_count
        assertEquals(2, sc.voteTally[1].voters.size) // parsed from ballots[]
        assertEquals(1, sc.agreedItems.size)
        assertEquals(1, sc.disputedItems.size)
        assertEquals(1, sc.rejectedItems.size)

        // Paginated list payload
        val listPayloadRaw = """
            {
              "ok": true,
              "total": 12,
              "active_count": 2,
              "history_count": 10,
              "has_more": true,
              "roundtables": [
                {"roundtable_id":"rt_1","schema_version":3,"topic":"议题1","status":"RUNNING","current_round":2,"max_rounds":3,"message_count":5,"latest_message_preview":"最新摘要"}
              ]
            }
        """.trimIndent()
        val page = AgyJsonParser.parseRoundtableListPayloadFromJson(listPayloadRaw)
        assertEquals(12, page.total)
        assertEquals(2, page.activeCount)
        assertEquals(10, page.historyCount)
        assertTrue(page.hasMore)
        assertEquals(5, page.roundtables[0].effectiveMessageCount)

        // Conversations active_roundtables[] + tab roundtable fields
        val convsRaw = """
            {
              "active_roundtables": [
                {
                  "roundtable_id": "rt_v3_001",
                  "topic": "字体档位方案",
                  "status": "RUNNING",
                  "current_round": 2,
                  "max_rounds": 3,
                  "round_phase": "cross_debate",
                  "speaking_alias": "架构师",
                  "queued_count": 1,
                  "thinking_count": 2,
                  "seat_count": 4,
                  "updated_at_ms": 1735776900000
                }
              ],
              "tabs": [
                {
                  "wt_pid": 101,
                  "in_roundtable": true,
                  "active_roundtable_id": "rt_v3_001",
                  "active_roundtable_count": 2,
                  "roundtable_topic": "字体档位方案",
                  "roundtable_round": 2,
                  "roundtable_max_rounds": 3,
                  "roundtable_phase": "cross_debate",
                  "roundtable_seat_state": "speaking"
                },
                {
                  "wt_pid": 102,
                  "in_roundtable": false,
                  "active_roundtable_id": "stale_should_ignore"
                }
              ]
            }
        """.trimIndent()
        val (overviews, tabStates) = AgyJsonParser.parseConversationsRoundtableFieldsFromJson(convsRaw)
        assertEquals(1, overviews.size)
        assertEquals("rt_v3_001", overviews[0].roundtableId)
        assertEquals("架构师", overviews[0].speakingAlias)
        assertTrue(tabStates[101L]!!.inRoundtable)
        assertEquals("speaking", tabStates[101L]!!.roundtableSeatState)
        assertEquals(2, tabStates[101L]!!.activeRoundtableCount)
        assertFalse(tabStates[102L]!!.inRoundtable)
        assertEquals("", tabStates[102L]!!.activeRoundtableId)

        // Personal chat item roundtable_meta & WS explicit in_roundtable=false clearing
        val metaRaw = """
            {
              "seq": 10,
              "role": "assistant",
              "roundtable_meta": {
                "roundtable_id": "rt_v3_001",
                "topic": "字体档位方案",
                "round": 2,
                "max_rounds": 3,
                "phase_label": "互评",
                "seat_id": "s2",
                "kind": "reply",
                "summary": "赞成三档方案，正文不低于 13sp",
                "collapsed_by_default": true
              }
            }
        """.trimIndent()
        val meta = AgyJsonParser.parseChatItemRoundtableMetaFromJson(metaRaw)
        assertNotNull(meta)
        assertEquals("rt_v3_001", meta!!.roundtableId)
        assertEquals("reply", meta.kind)
        assertTrue(meta.collapsedByDefault)
        assertEquals("第 2 轮 · 互评", RoundtableV2Logic.formatPersonalChatCardBadge(meta))

        val (hasClearField, clearedState) = AgyJsonParser.parseChatSnapshotRoundtableStateFromJson(
            """{"type":"tail","in_roundtable":false,"active_roundtable_id":"","roundtable_topic":"旧议题"}"""
        )
        assertTrue(hasClearField)
        assertFalse(clearedState.inRoundtable)
        assertEquals("", clearedState.activeRoundtableId)
        assertEquals("", clearedState.roundtableTopic)
    }

    @Test
    fun v3_wsExplicitClearSpeakQueueAndActiveSpeakerDoesNotLeakStaleSpeaker() {
        val base = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = "rt_ws_v3",
            topic = "队列清空验证",
            schemaVersion = 3,
            status = "RUNNING",
            roundPhase = RoundtableV2Logic.PHASE_CROSS_DEBATE,
            currentRound = 2,
            maxRounds = 3,
            eventSeq = 10L,
            activeSpeakerSeatId = "s1",
            speakQueue = listOf("s2", "s3")
        )
        // Explicit empty active_speaker_seat_id & speak_queue MUST clear previous speaker/queue
        val clearEv = AgyJsonParser.parseRoundtableUpdateEventFromJson(
            """
            {
              "type": "roundtable_updated",
              "roundtable_id": "rt_ws_v3",
              "event_seq": 11,
              "status": "RUNNING",
              "active_speaker_seat_id": "",
              "speak_queue": []
            }
            """.trimIndent()
        )!!
        assertTrue(clearEv.hasActiveSpeakerSeatId)
        assertTrue(clearEv.hasSpeakQueue)
        val merged = RoundtableV2Logic.mergeRoundtableUpdateEvent(base, clearEv)
        assertTrue(merged.applied)
        assertEquals("", merged.roundtable.activeSpeakerSeatId)
        assertTrue(merged.roundtable.speakQueue.isEmpty())

        // Legacy frame omitting active_speaker_seat_id/speak_queue preserves existing values
        val omitEv = AgyJsonParser.parseRoundtableUpdateEventFromJson(
            """{"type":"roundtable_updated","roundtable_id":"rt_ws_v3","event_seq":12,"status":"RUNNING"}"""
        )!!
        assertFalse(omitEv.hasActiveSpeakerSeatId)
        assertFalse(omitEv.hasSpeakQueue)
        val keepRes = RoundtableV2Logic.mergeRoundtableUpdateEvent(base, omitEv)
        assertEquals("s1", keepRes.roundtable.activeSpeakerSeatId)
        assertEquals(listOf("s2", "s3"), keepRes.roundtable.speakQueue)
    }

    @Test
    fun v3_homeSingleSlotBannerHandlesZeroOneMultiUnreadDoneAndHistoryExclusion() {
        val now = 1_735_777_000_000L
        // 0 active & 0 done -> HIDDEN
        assertEquals(
            RoundtableV2Logic.HomeBannerMode.HIDDEN,
            RoundtableV2Logic.computeHomeSingleSlotBanner(emptyList(), nowMs = now).mode
        )

        val running1 = Wave3AndroidLogic.RoundtableOverview(
            roundtableId = "rt_run_1",
            topic = "[RT-8398F71F] 手机端聊天字体档位",
            status = "RUNNING",
            currentRound = 2,
            maxRounds = 3,
            speakingAlias = "架构师",
            queuedCount = 1,
            thinkingCount = 2,
            seatCount = 4,
            updatedAtMs = now - 5_000L
        )
        val converging2 = Wave3AndroidLogic.RoundtableOverview(
            roundtableId = "rt_conv_2",
            topic = "网关重连策略",
            status = "CONVERGING",
            currentRound = 3,
            maxRounds = 3,
            seatCount = 3,
            updatedAtMs = now - 1_000L // newer timestamp, but RUNNING still beats CONVERGING
        )
        val doneRecent = Wave3AndroidLogic.RoundtableOverview(
            roundtableId = "rt_done_3",
            topic = "旧结束圆桌",
            status = "DONE",
            currentRound = 3,
            maxRounds = 3,
            seatCount = 4,
            agreedCount = 2,
            disputedCount = 1,
            updatedAtMs = now - 60_000L
        )
        val stopped = Wave3AndroidLogic.RoundtableOverview(
            roundtableId = "rt_stop_4",
            topic = "已停止圆桌",
            status = "STOPPED",
            updatedAtMs = now - 10_000L
        )

        // 1 active + 1 DONE + 1 STOPPED -> strictly single slot ACTIVE, DONE does NOT count as extra
        val oneActive = RoundtableV2Logic.computeHomeSingleSlotBanner(
            listOf(doneRecent, stopped, running1),
            nowMs = now
        )
        assertEquals(RoundtableV2Logic.HomeBannerMode.ACTIVE, oneActive.mode)
        assertEquals("rt_run_1", oneActive.primaryRoundtableId)
        assertEquals(0, oneActive.extraActiveCount)
        assertEquals("", oneActive.extraBadgeText)
        assertFalse(oneActive.titleText.contains("RT-"))
        assertEquals("第 2/3 轮", oneActive.roundBadgeText)
        assertTrue(oneActive.subtitleText.contains("@架构师 正在发言"))
        assertTrue(oneActive.subtitleText.contains("1 人排队"))

        // 2 active -> STILL single slot, deterministic primary (RUNNING > CONVERGING), +1 场 badge
        val multiActive = RoundtableV2Logic.computeHomeSingleSlotBanner(
            listOf(converging2, running1, doneRecent),
            nowMs = now
        )
        assertEquals(RoundtableV2Logic.HomeBannerMode.ACTIVE, multiActive.mode)
        assertEquals("rt_run_1", multiActive.primaryRoundtableId)
        assertEquals(1, multiActive.extraActiveCount)
        assertEquals("+1 场", multiActive.extraBadgeText)
        assertEquals(2, multiActive.activeCount)

        // 0 active + recent unread DONE -> reuses SAME single slot in emerald UNREAD_DONE mode
        val unread = RoundtableV2Logic.computeHomeSingleSlotBanner(
            listOf(stopped, doneRecent),
            nowMs = now
        )
        assertEquals(RoundtableV2Logic.HomeBannerMode.UNREAD_DONE, unread.mode)
        assertEquals("rt_done_3", unread.primaryRoundtableId)
        assertTrue(unread.showDismissButton)
        assertTrue(unread.subtitleText.contains("达成一致 2 项"))
        assertTrue(unread.subtitleText.contains("待拍板 1 项"))

        // Marked seen or dismissed -> HIDDEN
        assertEquals(
            RoundtableV2Logic.HomeBannerMode.HIDDEN,
            RoundtableV2Logic.computeHomeSingleSlotBanner(
                listOf(doneRecent),
                seenSummaryAtById = mapOf("rt_done_3" to doneRecent.updatedAtMs),
                nowMs = now
            ).mode
        )
        assertEquals(
            RoundtableV2Logic.HomeBannerMode.HIDDEN,
            RoundtableV2Logic.computeHomeSingleSlotBanner(
                listOf(doneRecent),
                dismissedDoneAtById = mapOf("rt_done_3" to doneRecent.updatedAtMs),
                nowMs = now
            ).mode
        )

        // Member "会议中" chip respects hard blocking primary badge flag
        val blockedTab = AgyTabSummary(
            wtPid = 201L,
            agyPid = 202L,
            hasAgy = true,
            title = "架构师",
            cwd = "/repo",
            conversationId = "c1",
            bindSource = "hook",
            runState = SessionStateHelper.STATE_NEEDS_REVIEW,
            preview = "",
            updatedAt = "",
            inRoundtable = true,
            activeRoundtableId = "rt_run_1",
            roundtableTopic = "字体档位",
            roundtableRound = 2,
            roundtableMaxRounds = 3,
            roundtableSeatState = RoundtableV2Logic.SEAT_SPEAKING
        )
        val chip = RoundtableV2Logic.buildHomeMemberRoundtableChip(blockedTab)
        assertNotNull(chip)
        assertEquals("会议中", chip!!.label)
        assertEquals("发言中", chip.seatStateLabel)
        assertTrue(chip.hasHardBlockingPrimaryBadge)

        // Mutually exclusive queued_to_speak vs thinking/pending/queued counts (1:1 with Go buildRoundtableOverview)
        val queuedAndThinkingRt = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = "rt_qt",
            topic = "互斥计数回归",
            status = "RUNNING",
            speakQueue = listOf("s1", "s2"),
            seats = listOf(
                Wave3AndroidLogic.RoundtableSeat(seatId = "s1", alias = "甲", state = RoundtableV2Logic.SEAT_QUEUED_TO_SPEAK),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s2", alias = "乙", state = RoundtableV2Logic.SEAT_QUEUED_TO_SPEAK),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s3", alias = "丙", state = RoundtableV2Logic.SEAT_THINKING),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s4", alias = "丁", state = RoundtableV2Logic.SEAT_THINKING)
            )
        )
        val qtOverview = queuedAndThinkingRt.toOverview()
        assertEquals(2, qtOverview.queuedCount)
        assertEquals(2, qtOverview.thinkingCount)
        val qtSub = RoundtableV2Logic.formatHomeBannerSubtitle(qtOverview)
        assertTrue(qtSub.contains("2 人排队待发"))
        assertTrue(qtSub.contains("2 人思考中"))
    }

    @Test
    fun v3_threeStepAgendaProgressAndPreparingVoteAnti409Policy() {
        val r1 = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = "rt_step",
            topic = "三步议程",
            schemaVersion = 3,
            status = "RUNNING",
            roundPhase = RoundtableV2Logic.PHASE_INITIAL_OPINIONS,
            currentRound = 1,
            maxRounds = 3
        )
        val p1 = RoundtableV2Logic.computeAgendaProgress(r1)
        assertEquals(3, p1.steps.size)
        assertEquals(RoundtableV2Logic.StepState.CURRENT, p1.steps[0].state)
        assertEquals(RoundtableV2Logic.StepState.PENDING, p1.steps[1].state)
        assertEquals(RoundtableV2Logic.StepState.PENDING, p1.steps[2].state)

        val prep = r1.copy(roundPhase = RoundtableV2Logic.PHASE_PREPARING_VOTE, currentRound = 2)
        val pPrep = RoundtableV2Logic.computeAgendaProgress(prep)
        assertEquals(RoundtableV2Logic.StepState.COMPLETED, pPrep.steps[0].state)
        assertEquals(RoundtableV2Logic.StepState.COMPLETED, pPrep.steps[1].state)
        assertEquals(RoundtableV2Logic.StepState.CURRENT, pPrep.steps[2].state)
        assertTrue(pPrep.preparingVoteBanner.contains("提炼第 3 轮投票议案"))

        // preparing_vote must disable composer to prevent 409 proposal_preparing
        val prepPolicy = RoundtableV2Logic.resolveInterjectPolicy(prep)
        assertFalse(prepPolicy.inputEnabled)
        assertFalse(prepPolicy.sendEnabled)
        assertEquals("提炼中", prepPolicy.buttonLabel)

        val prepErr = AgyApiClient.classifyRoundtableHttpError(
            httpCode = 409,
            contentType = "application/json",
            body = """{"ok":false,"code":"proposal_preparing"}""",
            legacyUnsupportedMessage = "旧版不支持"
        )
        assertFalse(prepErr.isLegacyRouteMissing)
        assertTrue(prepErr.readableMessage.contains("提炼第 3 轮投票议案"))

        val done = r1.copy(status = "DONE", roundPhase = RoundtableV2Logic.PHASE_COMPLETED, currentRound = 3)
        val pDone = RoundtableV2Logic.computeAgendaProgress(done)
        assertTrue(pDone.allCompleted)
        assertTrue(pDone.steps.all { it.state == RoundtableV2Logic.StepState.COMPLETED })

        // V3 validation allows 3 and 4 rounds, default is 3
        assertEquals(3, RoundtableV2Logic.DEFAULT_MAX_ROUNDS)
        assertNull(RoundtableV2Logic.validateRoundtableV3Create("议题", listOf("@a", "@b"), 3))
        assertNull(RoundtableV2Logic.validateRoundtableV3Create("议题", listOf("@a", "@b"), 4))
        assertNotNull(RoundtableV2Logic.validateRoundtableV3Create("议题", listOf("@a", "@b"), 5))
    }

    @Test
    fun v3_fourStageSpeakQueueEnforcesSingleActiveSpeakerAndCompactStatusBar() {
        // Even if two seats anomalously carry state="speaking", only activeSpeakerSeatId stays SPEAKING
        val rt = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = "rt_q",
            topic = "顺序发言队列",
            schemaVersion = 3,
            status = "RUNNING",
            roundPhase = RoundtableV2Logic.PHASE_FORMAL_VOTE,
            currentRound = 3,
            maxRounds = 3,
            activeSpeakerSeatId = "s2",
            speakQueue = listOf("s3"),
            seats = listOf(
                Wave3AndroidLogic.RoundtableSeat(seatId = "s1", alias = "架构师", state = "spoken", speakOrder = 1),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s2", alias = "UI设计", state = "speaking", speakOrder = 2),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s3", alias = "后端开发", state = "speaking"), // anomalous duplicate speaking -> demoted to queued #1
                Wave3AndroidLogic.RoundtableSeat(seatId = "s4", alias = "测试", state = "thinking")
            )
        )
        val snap = RoundtableV2Logic.computeSpeakQueueSnapshot(rt)
        assertEquals("s2", snap.activeSpeakerSeatId)
        assertEquals(1, snap.seatEntries.count { it.stage == RoundtableV2Logic.SeatStage4.SPEAKING })
        assertEquals(1, snap.seatEntries.count { it.isActiveSpeaker })
        assertEquals(RoundtableV2Logic.SeatStage4.SPOKEN, snap.seatEntries[0].stage)
        assertEquals(RoundtableV2Logic.SeatStage4.SPEAKING, snap.seatEntries[1].stage)
        assertEquals("发言中", snap.seatEntries[1].stateLabel)
        assertEquals(RoundtableV2Logic.SeatStage4.QUEUED_TO_SPEAK, snap.seatEntries[2].stage)
        assertEquals("排队 #1", snap.seatEntries[2].stateLabel)
        assertEquals(RoundtableV2Logic.SeatStage4.THINKING, snap.seatEntries[3].stage)

        assertTrue(snap.statusBar.visible)
        assertEquals("@UI设计", snap.statusBar.activeSpeakerLabel)
        assertTrue(snap.statusBar.singleLineText.contains("排队待发：#3 @后端开发"))
        assertTrue(snap.statusBar.singleLineText.contains("思考中：@测试"))

        // When nobody is speaking or queued and everyone is thinking -> parallel thinking text
        val allThinkRt = rt.copy(
            activeSpeakerSeatId = "",
            speakQueue = emptyList(),
            seats = listOf(
                Wave3AndroidLogic.RoundtableSeat(seatId = "s1", alias = "架构师", state = "thinking"),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s2", alias = "UI设计", state = "thinking")
            )
        )
        val thinkSnap = RoundtableV2Logic.computeSpeakQueueSnapshot(allThinkRt)
        assertTrue(thinkSnap.statusBar.allParallelThinking)
        assertTrue(thinkSnap.statusBar.singleLineText.contains("全员并行思考中"))
        assertTrue(thinkSnap.statusBar.singleLineText.contains("@架构师、@UI设计"))
    }

    @Test
    fun v3_round2StancesFinalThoughtAndLegacyFallback() {
        val structuredMsg = Wave3AndroidLogic.RoundtableMessage(
            msgId = "m_s",
            round = 2,
            alias = "UI设计",
            kind = "rebuttal",
            content = "详细互评内容",
            stances = listOf(
                Wave3AndroidLogic.RoundtableStance(targetSeat = "架构师", position = "support", reason = "三档清晰"),
                Wave3AndroidLogic.RoundtableStance(targetSeat = "@后端开发", position = "oppose", reason = "12sp 易粘连"),
                Wave3AndroidLogic.RoundtableStance(targetSeat = "测试", position = "reserve", reason = "需补自动化用例")
            ),
            finalThought = "分层字号方案"
        )
        val model = RoundtableV2Logic.resolveR2MessageModel(structuredMsg)
        assertTrue(model.fromStructured)
        assertEquals(3, model.stanceChips.size)
        assertEquals("支持 @架构师", model.stanceChips[0].label)
        assertEquals("反驳 @后端开发", model.stanceChips[1].label)
        assertEquals("保留意见 · @测试", model.stanceChips[2].label)
        assertEquals("分层字号方案", model.finalThought)

        // Legacy plain text + v2 structured_sections fallback
        val legacyMsg = Wave3AndroidLogic.RoundtableMessage(
            msgId = "m_legacy",
            round = 2,
            alias = "后端开发",
            kind = "rebuttal",
            content = "同意 @架构师 方案。\n【我的最终想法】优先按最小改动灰度上线",
            structuredSections = Wave3AndroidLogic.RoundtableDebateSections(
                agrees = listOf("认同 @架构师 的主方案"),
                disagrees = listOf("对 @UI设计 的方案持保留意见")
            )
        )
        val fallback = RoundtableV2Logic.resolveR2MessageModel(legacyMsg)
        assertFalse(fallback.fromStructured)
        assertEquals(2, fallback.stanceChips.size)
        assertEquals(RoundtableV2Logic.R2StancePosition.SUPPORT, fallback.stanceChips[0].position)
        assertEquals(RoundtableV2Logic.R2StancePosition.RESERVE, fallback.stanceChips[1].position)
        assertEquals("优先按最小改动灰度上线", fallback.finalThought)
    }

    @Test
    fun v3_round3VotesTallyRatiosPartitionsLiveAggregationAndZeroVoteFallback() {
        // 1. Live vote aggregation during Round 3 before summaryCard exists
        val liveRt = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = "rt_live_vote",
            topic = "字体档位",
            schemaVersion = 3,
            status = "RUNNING",
            roundPhase = RoundtableV2Logic.PHASE_FORMAL_VOTE,
            currentRound = 3,
            maxRounds = 3,
            voteProposals = listOf(
                Wave3AndroidLogic.RoundtableVoteProposal(proposalId = "p1", title = "三档方案")
            ),
            seats = listOf(
                Wave3AndroidLogic.RoundtableSeat(seatId = "s1", alias = "架构师", colorSlot = "blue", state = "replied"),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s2", alias = "UI设计", colorSlot = "emerald", state = "replied"),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s3", alias = "后端", colorSlot = "amber", state = "replied"),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s4", alias = "测试", colorSlot = "rose", state = "thinking")
            ),
            messages = listOf(
                Wave3AndroidLogic.RoundtableMessage(
                    msgId = "v1", round = 3, seatId = "s1", alias = "架构师", kind = "vote",
                    votes = listOf(Wave3AndroidLogic.RoundtableVote(proposalId = "p1", title = "三档方案", choice = "approve"))
                ),
                Wave3AndroidLogic.RoundtableMessage(
                    msgId = "v2", round = 3, seatId = "s2", alias = "UI设计", kind = "vote",
                    votes = listOf(Wave3AndroidLogic.RoundtableVote(proposalId = "p1", title = "三档方案", choice = "reserve"))
                ),
                Wave3AndroidLogic.RoundtableMessage(
                    msgId = "v3", round = 3, seatId = "s3", alias = "后端", kind = "vote",
                    votes = listOf(Wave3AndroidLogic.RoundtableVote(proposalId = "p1", title = "三档方案", choice = "reject"))
                )
            )
        )
        val badges = RoundtableV2Logic.resolveMessageVoteBadges(liveRt.messages[0])
        assertEquals(1, badges.size)
        assertEquals("✓\uFE0E 赞成", badges[0].label)

        val liveTallies = RoundtableV2Logic.computeLiveVoteTallies(liveRt)
        assertEquals(1, liveTallies.size)
        val bar = liveTallies[0]
        assertEquals(1, bar.approveCount)
        assertEquals(1, bar.reserveCount)
        assertEquals(1, bar.rejectCount)
        assertEquals(4, bar.totalVoters)
        assertEquals(listOf("@测试"), bar.unvotedSeats)
        assertEquals(1f / 3f, bar.approveRatio, 0.001f)
        assertEquals(1f / 3f, bar.reserveRatio, 0.001f)
        assertEquals(1f / 3f, bar.rejectRatio, 0.001f)
        assertTrue(RoundtableV2Logic.buildAdoptMajorityPrompt(bar).contains("三档方案"))
        assertTrue(RoundtableV2Logic.buildFollowupDisputePrompt(bar).contains("@后端"))

        // 2. Two-seat insufficient_votes distinction
        val twoSeatDispute = RoundtableV2Logic.buildVoteTallyBarModel(
            Wave3AndroidLogic.RoundtableVoteTally(
                proposalId = "p_2seat",
                topic = "2 席局测试",
                approveCount = 1,
                reserveCount = 1,
                rejectCount = 0,
                totalVoters = 2,
                outcome = "disputed",
                outcomeReason = "insufficient_votes"
            )
        )
        assertEquals("票数不足 · 待拍板", twoSeatDispute.outcomeBadgeLabel)

        // 3. Zero-vote fail-safe falls back cleanly to v2 consensus/divergences without empty card
        val zeroVoteRt = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = "rt_zero_vote",
            topic = "0 票兜底",
            status = "DONE",
            summaryCard = Wave3AndroidLogic.RoundtableSummaryCard(
                consensus = listOf("兜底共识 1"),
                decisionsNeeded = listOf("待决策 1"),
                recommendedNextAction = "按兜底方案推进",
                generatedBy = "rule_fallback"
            )
        )
        val part = RoundtableV2Logic.buildConclusionPartition(zeroVoteRt)
        assertFalse(part.hasVoteData)
        assertEquals(listOf("兜底共识 1"), part.fallbackConsensus)
        assertEquals(listOf("待决策 1"), part.fallbackDecisionsNeeded)
        assertEquals("按兜底方案推进", part.recommendedNextAction)
    }

    @Test
    fun v3_replayAbsoluteTimeThinkingDurationSeatFilterAndZeroNoiseMinutesMarkdown() {
        val tz = TimeZone.getTimeZone("GMT+08:00")
        // 2025-01-02 08:12:04 +08:00 = 1735776724000L
        val startMs = 1735776724000L
        val endMs = startMs + 214_000L // +3m34s -> 08:15:38
        val nextDayMs = startMs + 24 * 3600_000L

        assertEquals("08:12:04", RoundtableV2Logic.formatAbsoluteSpeakTime(startMs, referenceDayMs = startMs, timeZone = tz))
        assertEquals("01-03 08:12", RoundtableV2Logic.formatAbsoluteSpeakTime(nextDayMs, referenceDayMs = startMs, timeZone = tz))
        assertEquals("08:12:04 – 08:15:38（耗时 3分34秒）", RoundtableV2Logic.formatMeetingDurationSummary(startMs, endMs, timeZone = tz))
        assertEquals("#2", RoundtableV2Logic.formatSpeakOrderTag(2))
        assertEquals("思考 14s", RoundtableV2Logic.formatThinkingDurationShort(14_000L))
        assertEquals("思考 1m15s", RoundtableV2Logic.formatThinkingDurationShort(75_000L))

        // Noise stripping removes RT-/RTFF protocol headers & footers while preserving code fences
        val noisy = """
            [DONE RT-8398F71F-R1-S2]
            这是正文观点，不含跟踪码 RTFF1234AB。
            ```bash
            echo "[DONE RT-8398F71F-R1-S2] inside code block preserved"
            ```
            回复首行请携带 [DONE RT-8398F71F-R1-S2] 以便圆桌自动归集。
            [iFlyTerm 别名映射: @架构师 -> s1]
        """.trimIndent()
        val clean = RoundtableV2Logic.stripMachineProtocolNoise(noisy)
        assertTrue(clean.contains("这是正文观点"))
        assertTrue(clean.contains("inside code block preserved"))
        assertFalse(clean.contains("RTFF1234AB"))
        assertFalse(clean.contains("以便圆桌自动归集"))
        assertFalse(clean.contains("别名映射"))

        val rt = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = "rt_replay",
            schemaVersion = 3,
            topic = "[RT-AABBCCDD] 字体档位方案",
            status = "DONE",
            currentRound = 3,
            maxRounds = 3,
            createdAtMs = startMs,
            updatedAtMs = endMs,
            seats = listOf(
                Wave3AndroidLogic.RoundtableSeat(seatId = "s1", alias = "架构师", state = "replied"),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s2", alias = "UI设计", state = "replied")
            ),
            messages = listOf(
                Wave3AndroidLogic.RoundtableMessage(
                    msgId = "m1", round = 1, seatId = "s1", alias = "架构师", kind = "opinion",
                    speakOrder = 1, spokenAtMs = startMs + 5_000L, thinkingDurationMs = 5_000L,
                    content = "[DONE RT-AABBCCDD-R1-S1]\n建议三档字体方案。"
                ),
                Wave3AndroidLogic.RoundtableMessage(
                    msgId = "m2", round = 2, seatId = "s2", alias = "UI设计", kind = "rebuttal",
                    speakOrder = 2, spokenAtMs = startMs + 25_000L, thinkingDurationMs = 12_000L,
                    content = "支持三档，但正文下限 13sp。",
                    stances = listOf(Wave3AndroidLogic.RoundtableStance(targetSeat = "架构师", position = "support", reason = "结构合理")),
                    finalThought = "正文>=13sp"
                )
            ),
            summaryCard = Wave3AndroidLogic.RoundtableSummaryCard(
                agreedItems = listOf(
                    Wave3AndroidLogic.RoundtableVoteTally(
                        proposalId = "p1", topic = "采用三档字体方案",
                        approveCount = 2, rejectCount = 0, reserveCount = 0, totalVoters = 2, outcome = "agreed"
                    )
                ),
                disputedItems = listOf(
                    Wave3AndroidLogic.RoundtableVoteTally(
                        proposalId = "p2", topic = "紧凑档下限 13sp",
                        approveCount = 1, rejectCount = 1, reserveCount = 0, totalVoters = 2, outcome = "disputed",
                        decisionPrompt = "请拍板 13sp 或 12sp"
                    )
                )
            )
        )

        // Seat filtering
        assertEquals(2, RoundtableV2Logic.filterMessagesBySeat(rt.messages, null).size)
        val s2Only = RoundtableV2Logic.filterMessagesBySeat(rt.messages, "s2")
        assertEquals(1, s2Only.size)
        assertEquals("m2", s2Only[0].msgId)

        // Full Markdown minutes export contains zero RT-/RTFF machine strings
        val minutes = RoundtableV2Logic.buildFullMinutesMarkdown(rt, timeZone = tz)
        assertFalse(minutes.contains("RT-AABBCCDD"))
        assertFalse(minutes.contains("RTFF"))
        assertTrue(minutes.contains("# 圆桌会议纪要 · 字体档位方案"))
        assertTrue(minutes.contains("#1 · @架构师 · 08:12:09 · 思考 5s"))
        assertTrue(minutes.contains("支持 @架构师"))
        assertTrue(minutes.contains("最终想法：正文>=13sp"))
        assertTrue(minutes.contains("## 达成一致项"))
        assertTrue(minutes.contains("## 争议保留 · 待拍板"))

        // Personal chat "My Messages" filter excludes roundtable prompt items
        val promptItem = AgyChatItem(
            seq = 1, id = "u1", role = "user", content = "圆桌派发内容", thinking = "", status = "done",
            createdAt = "", model = "", tools = emptyList(),
            roundtableMeta = RoundtableChatMeta(roundtableId = "rt_replay", kind = "prompt")
        )
        val replyItem = promptItem.copy(
            seq = 2, id = "a1", role = "assistant",
            roundtableMeta = RoundtableChatMeta(roundtableId = "rt_replay", kind = "reply")
        )
        val normalUserItem = AgyChatItem(
            seq = 3, id = "u2", role = "user", content = "正常人类提问", thinking = "", status = "done",
            createdAt = "", model = "", tools = emptyList()
        )
        assertTrue(RoundtableV2Logic.isRoundtablePromptChatItem(promptItem))
        assertFalse(RoundtableV2Logic.isRoundtablePromptChatItem(replyItem))
        assertFalse(RoundtableV2Logic.isRoundtablePromptChatItem(normalUserItem))
    }

    @Test
    fun v3_hostRoundtableCacheEnforcesHostTagEpochIsolationAndClearsOnSwitch() {
        val cache = RoundtableV2Logic.HostRoundtableCache()
        val hostA = HostTag("host-a", 1L)
        val hostB = HostTag("host-b", 2L)
        val ovA = Wave3AndroidLogic.RoundtableOverview(roundtableId = "rt_a", topic = "A 机圆桌")
        val ovB = Wave3AndroidLogic.RoundtableOverview(roundtableId = "rt_b", topic = "B 机圆桌")

        cache.onHostSwitched("host-a", 1L)
        assertTrue(cache.putIfCurrent(hostA, listOf(ovA)))
        assertEquals(listOf(ovA), cache.getForActiveHost())

        // Switch to host-b (epoch 2): host-a cache cleared & late host-a callback rejected
        cache.onHostSwitched("host-b", 2L)
        assertTrue(cache.getForHost("host-a").isEmpty())
        assertTrue(cache.getForActiveHost().isEmpty())
        assertFalse("stale host-a callback must be rejected", cache.putIfCurrent(hostA, listOf(ovA)))
        assertFalse("stale epoch for host-b must be rejected", cache.putIfCurrent(HostTag("host-b", 1L), listOf(ovB)))

        assertTrue(cache.putIfCurrent(hostB, listOf(ovB)))
        assertEquals(listOf(ovB), cache.getForActiveHost())
        // Repeated putIfCurrent with identical host/epoch is idempotent
        assertTrue(cache.putIfCurrent(hostB, listOf(ovB)))
        assertEquals(listOf(ovB), cache.getForActiveHost())
    }

    @Test
    fun v3_stripMachineProtocolNoiseRemovesReqBracketWithoutResidue() {
        val raw = """
            [REQ RT-8398F71F-R1-S1]
            请结合 [REQ RT-8398F71F-R1-S1] 与 [NOTE RT-8398F71F-R1-S2] 给出方案。
            [req rt-abcd1234-r1-s1] 第二行观点
        """.trimIndent()
        val cleaned = RoundtableV2Logic.stripMachineProtocolNoise(raw)
        assertFalse("must not leave [REQ ] residue: $cleaned", cleaned.contains("[REQ", ignoreCase = true))
        assertFalse("must not leave [NOTE ] residue: $cleaned", cleaned.contains("[NOTE", ignoreCase = true))
        assertFalse("must not leave raw RT id: $cleaned", cleaned.contains("RT-", ignoreCase = true))
        assertTrue(cleaned.contains("请结合"))
        assertTrue(cleaned.contains("给出方案。"))
        assertTrue(cleaned.contains("第二行观点"))

        val fallbackReqPrompt = AgyChatItem(
            seq = 9, id = "u_req", role = "user",
            content = "[REQ RT-8398F71F-R1-S1]\n【iFlyTerm 多模型圆桌 · 第 1 轮】",
            thinking = "", status = "done", createdAt = "", model = "", tools = emptyList()
        )
        assertTrue(RoundtableV2Logic.isRoundtablePromptChatItem(fallbackReqPrompt))
    }

    @Test
    fun v3_preparingVoteGuardsNextRoundAndRetrySeat() {
        val r2SettledSeats = listOf(
            Wave3AndroidLogic.RoundtableSeat(seatId = "s1", alias = "架构师", state = RoundtableV2Logic.SEAT_REPLIED, replyCount = 2),
            Wave3AndroidLogic.RoundtableSeat(seatId = "s2", alias = "测试", state = RoundtableV2Logic.SEAT_FAILED, errorReason = "连接异常")
        )
        val preparingRt = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = "rt_prep",
            topic = "提炼投票议案过渡态",
            schemaVersion = 3,
            status = "RUNNING",
            roundPhase = RoundtableV2Logic.PHASE_PREPARING_VOTE,
            currentRound = 2,
            maxRounds = 3,
            seats = r2SettledSeats
        )
        assertTrue(Wave3AndroidLogic.isRoundtablePreparingVote(preparingRt))
        assertTrue(Wave3AndroidLogic.isRoundtablePreparingVote(preparingRt.copy(roundPhase = "PREPARING_VOTE")))
        assertFalse(Wave3AndroidLogic.canTriggerAnotherRound(preparingRt))
        assertFalse(Wave3AndroidLogic.canRetryRoundtableSeat(preparingRt))
        assertEquals(Wave3AndroidLogic.ROUNDTABLE_PREPARING_VOTE_TOAST, Wave3AndroidLogic.nextRoundBlockedReason(preparingRt))
        assertEquals(Wave3AndroidLogic.ROUNDTABLE_PREPARING_VOTE_TOAST, Wave3AndroidLogic.retrySeatBlockedReason(preparingRt))

        // Settled RUNNING outside preparing_vote allows both next round and seat retry
        val settledCrossDebate = preparingRt.copy(roundPhase = RoundtableV2Logic.PHASE_CROSS_DEBATE)
        assertFalse(Wave3AndroidLogic.isRoundtablePreparingVote(settledCrossDebate))
        assertTrue(Wave3AndroidLogic.canTriggerAnotherRound(settledCrossDebate))
        assertTrue(Wave3AndroidLogic.canRetryRoundtableSeat(settledCrossDebate))
        assertNull(Wave3AndroidLogic.nextRoundBlockedReason(settledCrossDebate))
        assertNull(Wave3AndroidLogic.retrySeatBlockedReason(settledCrossDebate))

        // In-flight seat blocks next round while still allowing retry on a failed seat
        val inFlightRt = settledCrossDebate.copy(
            seats = listOf(
                Wave3AndroidLogic.RoundtableSeat(seatId = "s1", alias = "架构师", state = RoundtableV2Logic.SEAT_THINKING, replyCount = 1),
                Wave3AndroidLogic.RoundtableSeat(seatId = "s2", alias = "测试", state = RoundtableV2Logic.SEAT_FAILED)
            )
        )
        assertFalse(Wave3AndroidLogic.canTriggerAnotherRound(inFlightRt))
        assertTrue(Wave3AndroidLogic.canRetryRoundtableSeat(inFlightRt))

        // CONVERGING blocks both next round and seat retry
        val convergingRt = settledCrossDebate.copy(status = "CONVERGING", roundPhase = RoundtableV2Logic.PHASE_CONVERGING)
        assertFalse(Wave3AndroidLogic.canTriggerAnotherRound(convergingRt))
        assertFalse(Wave3AndroidLogic.canRetryRoundtableSeat(convergingRt))
        assertEquals(Wave3AndroidLogic.ROUNDTABLE_CONVERGING_TOAST, Wave3AndroidLogic.nextRoundBlockedReason(convergingRt))
        assertEquals(Wave3AndroidLogic.ROUNDTABLE_CONVERGING_TOAST, Wave3AndroidLogic.retrySeatBlockedReason(convergingRt))

        // STOPPED (even if roundPhase remained preparing_vote) is not actively preparing_vote
        val stoppedRt = preparingRt.copy(status = "STOPPED")
        assertFalse(Wave3AndroidLogic.isRoundtablePreparingVote(stoppedRt))
        assertTrue(Wave3AndroidLogic.canTriggerAnotherRound(stoppedRt))
        assertTrue(Wave3AndroidLogic.canRetryRoundtableSeat(stoppedRt))
        assertNull(Wave3AndroidLogic.nextRoundBlockedReason(stoppedRt))
        assertNull(Wave3AndroidLogic.retrySeatBlockedReason(stoppedRt))

        // DONE respects interject cap for next round while keeping retry/followup entry available
        val doneUnderCap = settledCrossDebate.copy(status = "DONE", interjectCount = 1)
        assertTrue(Wave3AndroidLogic.canTriggerAnotherRound(doneUnderCap))
        assertTrue(Wave3AndroidLogic.canRetryRoundtableSeat(doneUnderCap))
        val doneAtCap = doneUnderCap.copy(interjectCount = Wave3AndroidLogic.ROUNDTABLE_INTERJECT_HARD_MAX_COUNT)
        assertFalse(Wave3AndroidLogic.canTriggerAnotherRound(doneAtCap))
        assertTrue(Wave3AndroidLogic.canRetryRoundtableSeat(doneAtCap))
    }

    @Test
    fun v3_summaryConclusionCountsFollowHasVoteSummaryAcrossOverviewAndWsSync() {
        val baseRt = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = "rt_counts",
            topic = "汇总计数口径测试",
            schemaVersion = 3,
            status = "DONE",
            currentRound = 3,
            maxRounds = 3
        )
        val dummyTally = Wave3AndroidLogic.RoundtableVoteTally(
            proposalId = "p1",
            topic = "议案 1",
            approveCount = 0,
            rejectCount = 3,
            totalVoters = 3,
            outcome = "rejected"
        )
        val agreedTally1 = dummyTally.copy(proposalId = "p_a1", outcome = "agreed", approveCount = 3, rejectCount = 0)
        val agreedTally2 = dummyTally.copy(proposalId = "p_a2", outcome = "agreed", approveCount = 2, rejectCount = 1)
        val disputedTally = dummyTally.copy(proposalId = "p_d1", outcome = "disputed", approveCount = 1, rejectCount = 1)
        val legacyDissent = Wave3AndroidLogic.RoundtableDissent(seat = "测试", point = "分歧点", reason = "保留")
        val legacyDivergence = Wave3AndroidLogic.RoundtableDivergence(point = "旧分歧")

        // 1. Only voteTally present (e.g. all rejected) -> strictly 0 agreed / 0 disputed, must NOT leak legacy consensus/dissents
        val voteTallyOnlyCard = Wave3AndroidLogic.RoundtableSummaryCard(
            consensus = listOf("旧共识 1", "旧共识 2"),
            divergences = listOf(legacyDivergence),
            dissents = listOf(legacyDissent),
            voteTally = listOf(dummyTally)
        )
        assertEquals(0 to 0, Wave3AndroidLogic.computeSummaryConclusionCounts(voteTallyOnlyCard))
        val ov1 = baseRt.copy(summaryCard = voteTallyOnlyCard).toOverview()
        assertEquals(0, ov1.agreedCount)
        assertEquals(0, ov1.disputedCount)
        assertEquals(
            0 to 0,
            Wave3AndroidLogic.resolveOverviewConclusionCounts(voteTallyOnlyCard, existingAgreedCount = 3, existingDisputedCount = 2)
        )

        // 2. Only agreedItems present -> 2 agreed / 0 disputed, must NOT fall back to legacy dissents/divergences
        val agreedOnlyCard = Wave3AndroidLogic.RoundtableSummaryCard(
            consensus = listOf("旧共识"),
            divergences = listOf(legacyDivergence, legacyDivergence),
            dissents = listOf(legacyDissent),
            agreedItems = listOf(agreedTally1, agreedTally2)
        )
        assertEquals(2 to 0, Wave3AndroidLogic.computeSummaryConclusionCounts(agreedOnlyCard))
        val ov2 = baseRt.copy(summaryCard = agreedOnlyCard).toOverview()
        assertEquals(2, ov2.agreedCount)
        assertEquals(0, ov2.disputedCount)
        assertEquals(2 to 0, Wave3AndroidLogic.resolveOverviewConclusionCounts(agreedOnlyCard, existingAgreedCount = 0, existingDisputedCount = 5))

        // 3. Only disputedItems present -> 0 agreed / 1 disputed, must NOT fall back to legacy consensus
        val disputedOnlyCard = Wave3AndroidLogic.RoundtableSummaryCard(
            consensus = listOf("旧共识 1", "旧共识 2"),
            dissents = listOf(legacyDissent, legacyDissent),
            disputedItems = listOf(disputedTally)
        )
        assertEquals(0 to 1, Wave3AndroidLogic.computeSummaryConclusionCounts(disputedOnlyCard))
        val ov3 = baseRt.copy(summaryCard = disputedOnlyCard).toOverview()
        assertEquals(0, ov3.agreedCount)
        assertEquals(1, ov3.disputedCount)
        assertEquals(0 to 1, Wave3AndroidLogic.resolveOverviewConclusionCounts(disputedOnlyCard, existingAgreedCount = 4, existingDisputedCount = 0))

        // 4. All vote arrays empty -> falls back to legacy non-blank consensus & dissents (1:1 with Go/Web)
        val fallbackCard = Wave3AndroidLogic.RoundtableSummaryCard(
            consensus = listOf("共识 1", "   ", "共识 2"),
            divergences = listOf(legacyDivergence, legacyDivergence, legacyDivergence),
            dissents = listOf(legacyDissent)
        )
        assertEquals(2 to 1, Wave3AndroidLogic.computeSummaryConclusionCounts(fallbackCard))
        val ov4 = baseRt.copy(summaryCard = fallbackCard).toOverview()
        assertEquals(2, ov4.agreedCount)
        assertEquals(1, ov4.disputedCount)
        assertEquals(2 to 1, Wave3AndroidLogic.resolveOverviewConclusionCounts(fallbackCard, existingAgreedCount = 0, existingDisputedCount = 0))

        // 5. Null summaryCard -> toOverview is (0, 0), WS delta preserves cached counts
        assertEquals(0 to 0, Wave3AndroidLogic.computeSummaryConclusionCounts(null))
        val ovNull = baseRt.copy(summaryCard = null).toOverview()
        assertEquals(0, ovNull.agreedCount)
        assertEquals(0, ovNull.disputedCount)
        assertEquals(2 to 1, Wave3AndroidLogic.resolveOverviewConclusionCounts(null, existingAgreedCount = 2, existingDisputedCount = 1))
    }
}
