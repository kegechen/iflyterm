package io.qzz.ifly.agychat.voice

import io.qzz.ifly.agychat.data.VoiceBehaviorOverrides
import io.qzz.ifly.agychat.data.VoicePersonalRule
import io.qzz.ifly.agychat.data.VoiceRuleApiResult
import io.qzz.ifly.agychat.data.VoiceRuleJsonParser
import io.qzz.ifly.agychat.data.VoiceRulesListResponse
import io.qzz.ifly.agychat.data.VoiceSystemRule
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * T12 Pure-JVM unit tests for voice personal rules DTO parsing, legacy/new `/api/voice/status`
 * summary formatting, 404 vs `rule_not_found` classification, 422 system-rule conflict matching,
 * `DecisionCardSlot` three-level priority truth table, `behavior_overrides` gate config conversion,
 * and `VoicePersonalRulesCache` pure-JVM serialization & per-host deletion isolation.
 *
 * Strictly zero `org.json.*`, zero `Thread.sleep`, zero Android runtime dependencies.
 */
class VoicePersonalRulesLogicTest {

    // =========================================================================
    // 1. VoiceRuleJsonParser full DTO coverage
    // =========================================================================

    @Test
    fun parseFullRulesListAndMutationAndConfirmAndSsePayloads() {
        val listRaw = """
            {
              "ok": true,
              "revision": 7,
              "max_rules": 20,
              "max_rule_chars": 120,
              "system_rules": [
                {
                  "id": "sys_write_confirm",
                  "title": "高风险操作须经确认",
                  "description": "改代码、删文件、发起部署或发送执行派单前，必须先向你明确确认。",
                  "locked": true
                },
                {
                  "id": "sys_no_secret_leak",
                  "title": "敏感信息绝不外泄",
                  "description": "不主动朗读、记录或外传密码、密钥、访问令牌与本机敏感路径。",
                  "locked": true
                }
              ],
              "personal_rules": [
                {
                  "id": "pr_a1b2c3d4",
                  "content": "回复尽量简短，先说结论再说原因",
                  "enabled": true,
                  "source": "manual",
                  "category": "回复风格",
                  "created_at": "2027-01-02T08:00:00Z",
                  "updated_at": "2027-01-02T08:15:00Z",
                  "created_at_ms": 1798876800000,
                  "updated_at_ms": 1798877700000
                },
                {
                  "id": "pr_deadbeef",
                  "content": "播报时跳过大段代码逐行朗读",
                  "enabled": false,
                  "source": "voice_confirmed",
                  "category": "播报习惯",
                  "created_at": "2027-01-02T08:10:00Z",
                  "updated_at": "2027-01-02T08:20:00Z",
                  "created_at_ms": 1798877400000,
                  "updated_at_ms": 1798878000000
                }
              ],
              "behavior_overrides": {
                "proactive_push_idle_sec": 15,
                "proactive_push_idle_sec_default": 30,
                "proactive_push_idle_sec_min": 0,
                "proactive_push_idle_sec_max": 300,
                "proactive_push_enabled": true,
                "proactive_push_enabled_default": true
              }
            }
        """.trimIndent()

        val list = VoiceRuleJsonParser.parseRulesListResponseJson(listRaw)
        assertNotNull(list)
        assertEquals(7L, list!!.revision)
        assertEquals(20, list.maxRules)
        assertEquals(120, list.maxRuleChars)
        assertEquals(2, list.systemRules.size)
        assertEquals("sys_write_confirm", list.systemRules[0].id)
        assertTrue(list.systemRules[0].locked)
        assertEquals(2, list.personalRules.size)
        assertEquals("pr_a1b2c3d4", list.personalRules[0].id)
        assertEquals("manual", list.personalRules[0].source)
        assertTrue(list.personalRules[0].enabled)
        assertEquals("回复风格", list.personalRules[0].category)
        assertEquals("pr_deadbeef", list.personalRules[1].id)
        assertEquals("voice_confirmed", list.personalRules[1].source)
        assertFalse(list.personalRules[1].enabled)
        assertEquals(15, list.behaviorOverrides.proactivePushIdleSec)
        assertTrue(list.behaviorOverrides.proactivePushEnabled)

        // POST/PATCH rule mutation response
        val mutationRaw = """
            {
              "ok": true,
              "revision": 8,
              "rule": {
                "id": "pr_00112233",
                "content": "回复 <= 3 句话",
                "enabled": true,
                "source": "manual",
                "created_at_ms": 1000,
                "updated_at_ms": 2000
              }
            }
        """.trimIndent()
        val mutated = VoiceRuleJsonParser.parseRuleMutationRuleJson(mutationRaw)
        assertNotNull(mutated)
        assertEquals("pr_00112233", mutated!!.id)
        assertEquals("回复 <= 3 句话", mutated.content)
        assertTrue(mutated.enabled)

        // POST /api/voice/rules/confirm result
        val confirmRaw = """
            {
              "ok": true,
              "revision": 9,
              "rule": {
                "id": "pr_ff00aa11",
                "content": "以后播报不要念代码",
                "enabled": true,
                "source": "voice_confirmed"
              },
              "behavior_overrides": {
                "proactive_push_idle_sec": 0,
                "proactive_push_enabled": true
              },
              "personal_rules_count": 3,
              "personal_rules_enabled_count": 2
            }
        """.trimIndent()
        val confirmRes = VoiceRuleJsonParser.parseRuleConfirmResultJson(confirmRaw)
        assertNotNull(confirmRes)
        assertEquals(9L, confirmRes!!.revision)
        assertEquals("pr_ff00aa11", confirmRes.rule?.id)
        assertEquals("voice_confirmed", confirmRes.rule?.source)
        assertEquals(0, confirmRes.behaviorOverrides?.proactivePushIdleSec)
        assertEquals(3, confirmRes.personalRulesCount)
        assertEquals(2, confirmRes.personalRulesEnabledCount)

        // SSE pending_rule_change (top-level & nested inside ready event)
        val pendingRaw = """
            {
              "proposal_id": "vrc_0123456789abcdef0123456789abcdef",
              "op": "update",
              "rule_id": "pr_a1b2c3d4",
              "before_content": "回复简短",
              "after_content": "回复控制在两句话以内",
              "before_enabled": true,
              "after_enabled": true,
              "summary": "修改规则为：回复控制在两句话以内",
              "action_hash": "sha256_abc",
              "expires_at_ms": 1798879900000
            }
        """.trimIndent()
        val pending = VoiceRuleJsonParser.parsePendingRuleChangeJson(pendingRaw, fallbackSessionId = "vs_fallback_1")
        assertNotNull(pending)
        assertEquals("vrc_0123456789abcdef0123456789abcdef", pending!!.proposalId)
        assertEquals("vs_fallback_1", pending.voiceSessionId)
        assertEquals("update", pending.op)
        assertEquals("pr_a1b2c3d4", pending.ruleId)
        assertEquals("回复简短", pending.beforeContent)
        assertEquals("回复控制在两句话以内", pending.afterContent)
        assertEquals(true, pending.beforeEnabled)
        assertEquals(true, pending.afterEnabled)
        assertEquals("sha256_abc", pending.actionHash)
        assertEquals(1798879900000L, pending.expiresAtMs)

        // Ready event with nested behavior_overrides + pending_rule_change
        val readyRaw = """
            {
              "ok": true,
              "behavior_overrides": {
                "proactive_push_idle_sec": 60,
                "proactive_push_enabled": false
              },
              "pending_rule_change": {
                "proposal_id": "vrc_ready_1",
                "voice_session_id": "vs_99",
                "op": "set_behavior",
                "behavior_key": "proactive_push_idle_sec",
                "before_value": "30",
                "after_value": "60",
                "summary": "将空闲门禁调整为 60 秒",
                "action_hash": "hash_ready"
              }
            }
        """.trimIndent()
        val readyOverrides = VoiceRuleJsonParser.parseNestedBehaviorOverridesJson(readyRaw)
        assertNotNull(readyOverrides)
        assertEquals(60, readyOverrides!!.proactivePushIdleSec)
        assertFalse(readyOverrides.proactivePushEnabled)
        val readyPending = VoiceRuleJsonParser.parseNestedPendingRuleChangeJson(readyRaw, fallbackSessionId = "vs_ignored")
        assertNotNull(readyPending)
        assertEquals("vrc_ready_1", readyPending!!.proposalId)
        assertEquals("vs_99", readyPending.voiceSessionId)
        assertEquals("set_behavior", readyPending.op)
        assertEquals("proactive_push_idle_sec", readyPending.behaviorKey)
        assertEquals("60", readyPending.afterValue)

        // SSE rule_change_resolved
        val resolvedRaw = """
            {
              "proposal_id": "vrc_ready_1",
              "status": "committed",
              "deleted_id": "pr_old",
              "behavior_overrides": {
                "proactive_push_idle_sec": 0,
                "proactive_push_enabled": true
              }
            }
        """.trimIndent()
        val resolved = VoiceRuleJsonParser.parseRuleChangeResolvedJson(resolvedRaw)
        assertNotNull(resolved)
        assertEquals("vrc_ready_1", resolved!!.proposalId)
        assertEquals("committed", resolved.status)
        assertEquals("pr_old", resolved.deletedId)
        assertEquals(0, resolved.behaviorOverrides?.proactivePushIdleSec)

        // SSE voice_rules_updated
        val updatedRaw = """
            {
              "revision": 12,
              "personal_rules_count": 4,
              "personal_rules_enabled_count": 3,
              "behavior_overrides": {
                "proactive_push_idle_sec": 45,
                "proactive_push_enabled": true
              }
            }
        """.trimIndent()
        val updatedEv = VoiceRuleJsonParser.parseRulesUpdatedJson(updatedRaw)
        assertNotNull(updatedEv)
        assertEquals(12L, updatedEv!!.revision)
        assertEquals(4, updatedEv.personalRulesCount)
        assertEquals(3, updatedEv.personalRulesEnabledCount)
        assertEquals(45, updatedEv.behaviorOverrides?.proactivePushIdleSec)
    }

    // =========================================================================
    // 2. /api/voice/status new vs legacy server & formatSettingsEntrySummary
    // =========================================================================

    @Test
    fun parseVoiceStatusNewVsLegacyServerAndFormatSummary() {
        val newServerStatusJson = """
            {
              "enabled": true,
              "api_base_host": "local",
              "model": "qwen-plus",
              "no_key": false,
              "active_voice_sessions": 1,
              "personal_rules_count": 4,
              "personal_rules_enabled_count": 3,
              "behavior_overrides": {
                "proactive_push_idle_sec": 15,
                "proactive_push_enabled": true
              }
            }
        """.trimIndent()
        val newStatus = VoiceRuleJsonParser.parseVoiceStatusJson(newServerStatusJson)
        assertEquals(4, newStatus.personalRulesCount)
        assertEquals(3, newStatus.personalRulesEnabledCount)
        assertEquals(15, newStatus.behaviorOverrides?.proactivePushIdleSec)

        // Partial enabled -> "3/4 条生效"
        assertEquals(
            "3/4 条生效",
            VoicePersonalRulesLogic.formatSettingsEntrySummary(
                personalRulesCount = newStatus.personalRulesCount,
                personalRulesEnabledCount = newStatus.personalRulesEnabledCount,
                cached = null,
                serverReachable = true
            )
        )
        // All enabled -> "已启用 3 条"
        assertEquals(
            "已启用 3 条",
            VoicePersonalRulesLogic.formatSettingsEntrySummary(
                personalRulesCount = 3,
                personalRulesEnabledCount = 3,
                cached = null,
                serverReachable = true
            )
        )
        // Zero enabled out of 2 -> "共 2 条（已全部停用）"
        assertEquals(
            "共 2 条（已全部停用）",
            VoicePersonalRulesLogic.formatSettingsEntrySummary(
                personalRulesCount = 2,
                personalRulesEnabledCount = 0,
                cached = null,
                serverReachable = true
            )
        )
        // Zero total -> "未添加"
        assertEquals(
            "未添加",
            VoicePersonalRulesLogic.formatSettingsEntrySummary(
                personalRulesCount = 0,
                personalRulesEnabledCount = 0,
                cached = null,
                serverReachable = true
            )
        )

        // Legacy PC server missing personal_rules_count / personal_rules_enabled_count -> MUST be null & NEVER show "未添加"
        val legacyServerStatusJson = """
            {
              "enabled": true,
              "api_base_host": "local",
              "model": "qwen-plus",
              "no_key": false,
              "active_voice_sessions": 0
            }
        """.trimIndent()
        val legacyStatus = VoiceRuleJsonParser.parseVoiceStatusJson(legacyServerStatusJson)
        assertNull(legacyStatus.personalRulesCount)
        assertNull(legacyStatus.personalRulesEnabledCount)
        assertNull(legacyStatus.behaviorOverrides)
        val legacySummary = VoicePersonalRulesLogic.formatSettingsEntrySummary(
            personalRulesCount = legacyStatus.personalRulesCount,
            personalRulesEnabledCount = legacyStatus.personalRulesEnabledCount,
            cached = null,
            serverReachable = true
        )
        assertEquals("", legacySummary)
        assertFalse(legacySummary.contains("未添加"))

        // Offline states
        assertEquals(
            "离线只读",
            VoicePersonalRulesLogic.formatSettingsEntrySummary(
                personalRulesCount = null,
                personalRulesEnabledCount = null,
                cached = null,
                serverReachable = false
            )
        )
        assertEquals(
            "离线只读",
            VoicePersonalRulesLogic.formatSettingsEntrySummary(
                personalRulesCount = null,
                personalRulesEnabledCount = null,
                cached = VoiceRulesListResponse(personalRules = emptyList()),
                serverReachable = false
            )
        )
        val cachedTwo = VoiceRulesListResponse(
            personalRules = listOf(
                VoicePersonalRule(id = "pr_1", content = "规则一"),
                VoicePersonalRule(id = "pr_2", content = "规则二")
            )
        )
        assertEquals(
            "离线只读 · 共 2 条",
            VoicePersonalRulesLogic.formatSettingsEntrySummary(
                personalRulesCount = null,
                personalRulesEnabledCount = null,
                cached = cachedTwo,
                serverReachable = false
            )
        )
    }

    // =========================================================================
    // 3. HTTP 404 legacy plain text vs structured rule_not_found
    // =========================================================================

    @Test
    fun parseRuleApiErrorDistinguishesLegacy404FromStructuredRuleNotFound() {
        val legacy404 = VoiceRuleJsonParser.parseRuleApiError(404, "404 page not found\n")
        assertTrue(legacy404 is VoiceRuleApiResult.NotSupported404)

        val empty404 = VoiceRuleJsonParser.parseRuleApiError(404, "")
        assertTrue(empty404 is VoiceRuleApiResult.NotSupported404)

        val structured404 = VoiceRuleJsonParser.parseRuleApiError(
            404,
            """{"ok":false,"code":"rule_not_found","error":"该条个性化规则不存在"}"""
        )
        assertTrue(structured404 is VoiceRuleApiResult.Error)
        val err = structured404 as VoiceRuleApiResult.Error
        assertEquals(404, err.httpCode)
        assertEquals("rule_not_found", err.errorCode)
        assertEquals("该条个性化规则不存在", err.message)

        val forbiddenSys = VoiceRuleJsonParser.parseRuleApiError(
            403,
            """{"ok":false,"code":"cannot_modify_system_rule","error":"系统安全底线不可修改或删除"}"""
        )
        assertTrue(forbiddenSys is VoiceRuleApiResult.Error)
        assertEquals("cannot_modify_system_rule", (forbiddenSys as VoiceRuleApiResult.Error).errorCode)

        // HTTP 501 with empty code (plain text, empty body, or JSON without code) -> NotSupported404
        val legacy501Plain = VoiceRuleJsonParser.parseRuleApiError(501, "501 Not Implemented\n")
        assertTrue(legacy501Plain is VoiceRuleApiResult.NotSupported404)

        val legacy501Empty = VoiceRuleJsonParser.parseRuleApiError(501, "")
        assertTrue(legacy501Empty is VoiceRuleApiResult.NotSupported404)

        val legacy501JsonNoCode = VoiceRuleJsonParser.parseRuleApiError(
            501,
            """{"ok":false,"error":"not implemented on legacy host"}"""
        )
        assertTrue(legacy501JsonNoCode is VoiceRuleApiResult.NotSupported404)
        assertEquals(
            "not implemented on legacy host",
            (legacy501JsonNoCode as VoiceRuleApiResult.NotSupported404).message
        )

        // HTTP 501 with structured error code -> Error(501, code, message)
        val structured501 = VoiceRuleJsonParser.parseRuleApiError(
            501,
            """{"ok":false,"code":"voice_rules_disabled","error":"服务端未开启个性化规则"}"""
        )
        assertTrue(structured501 is VoiceRuleApiResult.Error)
        val err501 = structured501 as VoiceRuleApiResult.Error
        assertEquals(501, err501.httpCode)
        assertEquals("voice_rules_disabled", err501.errorCode)
        assertEquals("服务端未开启个性化规则", err501.message)
    }

    // =========================================================================
    // 4. HTTP 422 conflicts_system_rule + conflicting_system_rule_id matching
    // =========================================================================

    @Test
    fun parse422ConflictSystemRuleMatchesAllFourDefaultBaselines() {
        val fallbackIds = VoicePersonalRulesLogic.defaultFallbackSystemRules().map { it.id }.toSet()
        assertEquals(
            setOf(
                "sys_write_confirm",
                "sys_no_secret_leak",
                "sys_rule_change_confirm",
                "sys_safety_priority"
            ),
            fallbackIds
        )

        for (targetId in fallbackIds) {
            val raw = """
                {
                  "ok": false,
                  "code": "conflicts_system_rule",
                  "error": "该规则与系统安全底线（$targetId）冲突，无法保存",
                  "conflicting_system_rule_id": "$targetId"
                }
            """.trimIndent()
            val parsed = VoiceRuleJsonParser.parseRuleApiError(422, raw)
            assertTrue("expected ConflictSystemRule for $targetId", parsed is VoiceRuleApiResult.ConflictSystemRule)
            val conflict = parsed as VoiceRuleApiResult.ConflictSystemRule
            assertEquals(targetId, conflict.conflictingSystemRuleId)
            assertTrue(conflict.conflictingSystemRuleId in fallbackIds)
            assertTrue(conflict.error.contains(targetId))
        }
    }

    // =========================================================================
    // 5. DecisionCardSlot three-level priority exhaustive truth table
    // =========================================================================

    @Test
    fun resolveDecisionCardSlotFollowsStrictAuthOverQuestionOverRuleChangePriority() {
        // AUTH wins whenever hasPendingAuth is true (all 4 combinations)
        assertEquals(DecisionCardSlot.AUTH, VoicePersonalRulesLogic.resolveDecisionCardSlot(true, true, true))
        assertEquals(DecisionCardSlot.AUTH, VoicePersonalRulesLogic.resolveDecisionCardSlot(true, true, false))
        assertEquals(DecisionCardSlot.AUTH, VoicePersonalRulesLogic.resolveDecisionCardSlot(true, false, true))
        assertEquals(DecisionCardSlot.AUTH, VoicePersonalRulesLogic.resolveDecisionCardSlot(true, false, false))

        // QUESTION wins when auth is false and question is true (both combinations)
        assertEquals(DecisionCardSlot.QUESTION, VoicePersonalRulesLogic.resolveDecisionCardSlot(false, true, true))
        assertEquals(DecisionCardSlot.QUESTION, VoicePersonalRulesLogic.resolveDecisionCardSlot(false, true, false))

        // RULE_CHANGE renders only when auth & question are both false (never cleared by empty focus_state)
        assertEquals(DecisionCardSlot.RULE_CHANGE, VoicePersonalRulesLogic.resolveDecisionCardSlot(false, false, true))

        // NONE when all three are false
        assertEquals(DecisionCardSlot.NONE, VoicePersonalRulesLogic.resolveDecisionCardSlot(false, false, false))
    }

    // =========================================================================
    // 6. behaviorOverridesToGateConfig ms conversion, clamping & gate handoff
    // =========================================================================

    @Test
    fun behaviorOverridesToGateConfigConvertsClampsAndIntegratesWithProactiveGate() {
        // Null fallback -> 30s, enabled = true
        assertEquals(30_000L to true, VoicePersonalRulesLogic.behaviorOverridesToGateConfig(null))
        assertEquals("默认 30 秒", VoicePersonalRulesLogic.formatBehaviorGateLabel(null))

        // Standard tiers: 0s, 15s, 30s, 60s
        assertEquals(
            0L to true,
            VoicePersonalRulesLogic.behaviorOverridesToGateConfig(
                VoiceBehaviorOverrides(proactivePushIdleSec = 0, proactivePushEnabled = true)
            )
        )
        assertEquals(
            "立即 (0 秒)",
            VoicePersonalRulesLogic.formatBehaviorGateLabel(
                VoiceBehaviorOverrides(proactivePushIdleSec = 0, proactivePushEnabled = true)
            )
        )
        assertEquals(
            15_000L to true,
            VoicePersonalRulesLogic.behaviorOverridesToGateConfig(
                VoiceBehaviorOverrides(proactivePushIdleSec = 15, proactivePushEnabled = true)
            )
        )
        assertEquals(
            30_000L to true,
            VoicePersonalRulesLogic.behaviorOverridesToGateConfig(
                VoiceBehaviorOverrides(proactivePushIdleSec = 30, proactivePushEnabled = true)
            )
        )
        assertEquals(
            60_000L to true,
            VoicePersonalRulesLogic.behaviorOverridesToGateConfig(
                VoiceBehaviorOverrides(proactivePushIdleSec = 60, proactivePushEnabled = true)
            )
        )

        // Disabled flag preserved
        assertEquals(
            30_000L to false,
            VoicePersonalRulesLogic.behaviorOverridesToGateConfig(
                VoiceBehaviorOverrides(proactivePushIdleSec = 30, proactivePushEnabled = false)
            )
        )
        assertEquals(
            "已关闭",
            VoicePersonalRulesLogic.formatBehaviorGateLabel(
                VoiceBehaviorOverrides(proactivePushIdleSec = 30, proactivePushEnabled = false)
            )
        )

        // Out-of-range clamping [0..300s]
        assertEquals(
            0L to true,
            VoicePersonalRulesLogic.behaviorOverridesToGateConfig(
                VoiceBehaviorOverrides(proactivePushIdleSec = -15, proactivePushEnabled = true)
            )
        )
        assertEquals(
            300_000L to true,
            VoicePersonalRulesLogic.behaviorOverridesToGateConfig(
                VoiceBehaviorOverrides(proactivePushIdleSec = 999, proactivePushEnabled = true)
            )
        )

        // Direct handoff into ProactivePushIdleGate
        val gate = ProactivePushIdleGate(nowMs = { 10_000L })
        val (idleMs, enabled) = VoicePersonalRulesLogic.behaviorOverridesToGateConfig(
            VoiceBehaviorOverrides(proactivePushIdleSec = 15, proactivePushEnabled = false)
        )
        gate.updateBehaviorConfig(idleGateMs = idleMs, proactivePushEnabled = enabled)
        assertEquals(15_000L, gate.idleGateMs)
        assertFalse(gate.proactivePushEnabled)
    }

    // =========================================================================
    // 7. VoicePersonalRulesCache round-trip & per-host deletion isolation
    // =========================================================================

    @Test
    fun cacheRoundTripPreservesAllFieldsAndDeletesOnlyTargetHost() {
        val hostAResp = VoiceRulesListResponse(
            revision = 42L,
            maxRules = 20,
            maxRuleChars = 120,
            systemRules = VoicePersonalRulesLogic.defaultFallbackSystemRules(),
            personalRules = listOf(
                VoicePersonalRule(
                    id = "pr_11223344",
                    content = "回复 <= 3 句话，包含 \"引号\" 与 \\反斜杠\n换行测试",
                    enabled = true,
                    source = "manual",
                    category = "回复风格",
                    createdAt = "2027-01-02T08:00:00Z",
                    updatedAt = "2027-01-02T08:15:00Z",
                    createdAtMs = 1798876800000L,
                    updatedAtMs = 1798877700000L
                ),
                VoicePersonalRule(
                    id = "pr_55667788",
                    content = "播报时跳过大段代码逐行朗读",
                    enabled = false,
                    source = "voice_confirmed",
                    category = "",
                    createdAt = "2027-01-02T08:10:00Z",
                    updatedAt = "2027-01-02T08:20:00Z",
                    createdAtMs = 1798877400000L,
                    updatedAtMs = 1798878000000L
                )
            ),
            behaviorOverrides = VoiceBehaviorOverrides(
                proactivePushIdleSec = 60,
                proactivePushIdleSecDefault = 30,
                proactivePushIdleSecMin = 0,
                proactivePushIdleSecMax = 300,
                proactivePushEnabled = false,
                proactivePushEnabledDefault = true
            )
        )
        val hostBResp = VoiceRulesListResponse(
            revision = 3L,
            maxRules = 20,
            maxRuleChars = 120,
            systemRules = listOf(
                VoiceSystemRule(
                    id = "sys_write_confirm",
                    title = "高风险操作须经确认",
                    description = "确认门禁",
                    locked = true
                )
            ),
            personalRules = listOf(
                VoicePersonalRule(
                    id = "pr_bbbb0001",
                    content = "主机 B 独立规则",
                    enabled = true,
                    source = "manual"
                )
            ),
            behaviorOverrides = VoiceBehaviorOverrides(proactivePushIdleSec = 15, proactivePushEnabled = true)
        )

        val store = LinkedHashMap<String, String>()
        VoicePersonalRulesCache.saveToMap(store, "host-A", hostAResp)
        VoicePersonalRulesCache.saveToMap(store, "host-B", hostBResp)
        assertEquals(2, store.size)

        val decodedA = VoicePersonalRulesCache.loadFromMap(store, "host-A")
        assertEquals(hostAResp, decodedA)
        val decodedB = VoicePersonalRulesCache.loadFromMap(store, "host-B")
        assertEquals(hostBResp, decodedB)

        // Blank hostId operations must be no-op and never disturb existing hosts
        VoicePersonalRulesCache.saveToMap(store, "   ", hostAResp)
        VoicePersonalRulesCache.clearHostFromMap(store, "")
        assertEquals(2, store.size)
        assertNull(VoicePersonalRulesCache.loadFromMap(store, ""))

        // Deleting host-A clears ONLY host-A while leaving host-B intact
        VoicePersonalRulesCache.clearHostFromMap(store, "host-A")
        assertNull(VoicePersonalRulesCache.loadFromMap(store, "host-A"))
        assertEquals(hostBResp, VoicePersonalRulesCache.loadFromMap(store, "host-B"))
        assertEquals(1, store.size)

        // Corrupt JSON fails closed to null
        assertNull(VoicePersonalRulesCache.decodeRulesListFromJson("{broken json"))
        assertNull(VoicePersonalRulesCache.decodeRulesListFromJson(null))
    }

    // =========================================================================
    // 8. Scoped session callback guard (anti cross-host / cross-session pollution)
    // =========================================================================

    @Test
    fun shouldApplyScopedSessionCallbackRejectsCrossHostSessionBindGenAndStoppingStates() {
        // Exact match with default lifecycle flags (6-arg call) -> true
        assertTrue(
            VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                expectedHostId = "host-A",
                currentHostId = "host-A",
                expectedSessionId = "v_session_1",
                currentSessionId = "v_session_1",
                expectedBindGen = 3L,
                currentBindGen = 3L
            )
        )

        // Cross-host slow response -> false
        assertFalse(
            VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                expectedHostId = "host-A",
                currentHostId = "host-B",
                expectedSessionId = "v_session_1",
                currentSessionId = "v_session_1",
                expectedBindGen = 3L,
                currentBindGen = 3L
            )
        )

        // Cross-session (or rebuilt session) slow response -> false
        assertFalse(
            VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                expectedHostId = "host-A",
                currentHostId = "host-A",
                expectedSessionId = "v_session_1",
                currentSessionId = "v_session_2",
                expectedBindGen = 3L,
                currentBindGen = 3L
            )
        )

        // Stale bindGen (e.g. session restarted on same host) -> false
        assertFalse(
            VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                expectedHostId = "host-A",
                currentHostId = "host-A",
                expectedSessionId = "v_session_1",
                currentSessionId = "v_session_1",
                expectedBindGen = 3L,
                currentBindGen = 4L
            )
        )

        // Lifecycle teardown states -> false
        assertFalse(
            VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                expectedHostId = "host-A",
                currentHostId = "host-A",
                expectedSessionId = "v_session_1",
                currentSessionId = "v_session_1",
                expectedBindGen = 3L,
                currentBindGen = 3L,
                running = false
            )
        )
        assertFalse(
            VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                expectedHostId = "host-A",
                currentHostId = "host-A",
                expectedSessionId = "v_session_1",
                currentSessionId = "v_session_1",
                expectedBindGen = 3L,
                currentBindGen = 3L,
                stopping = true
            )
        )
        assertFalse(
            VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                expectedHostId = "host-A",
                currentHostId = "host-A",
                expectedSessionId = "v_session_1",
                currentSessionId = "v_session_1",
                expectedBindGen = 3L,
                currentBindGen = 3L,
                hangingUp = true
            )
        )

        // Blank expected identifiers fail closed
        assertFalse(
            VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                expectedHostId = "",
                currentHostId = "",
                expectedSessionId = "v_session_1",
                currentSessionId = "v_session_1",
                expectedBindGen = 3L,
                currentBindGen = 3L
            )
        )
        assertFalse(
            VoicePersonalRulesLogic.shouldApplyScopedSessionCallback(
                expectedHostId = "host-A",
                currentHostId = "host-A",
                expectedSessionId = "   ",
                currentSessionId = "   ",
                expectedBindGen = 3L,
                currentBindGen = 3L
            )
        )
    }
}
