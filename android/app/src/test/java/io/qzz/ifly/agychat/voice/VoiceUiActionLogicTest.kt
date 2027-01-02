package io.qzz.ifly.agychat.voice

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pure-JVM unit tests (zero `org.json` dependency) for [VoiceUiActionLogic] and [VoiceUiActionDeduper]:
 * JSON parsing, whitelist/enum validation, LRU-64 deduplication, 60s TTL expiration, cross-host
 * `boundHostId` guard, and complete 30-target + session routing classification.
 */
class VoiceUiActionLogicTest {

    @Test
    fun targetCatalogHasExact30DisjointTargets() {
        assertEquals(16, VoiceUiActionLogic.GLOBAL_SETTING_TARGETS.size)
        assertEquals(8, VoiceUiActionLogic.VOICE_BETA_TARGETS.size)
        assertEquals(6, VoiceUiActionLogic.SESSION_PANEL_TARGETS.size)
        assertEquals(6, VoiceUiActionLogic.HOST_SCOPED_SHEET_TARGETS.size)
        assertEquals(30, VoiceUiActionLogic.ALL_KNOWN_TARGETS.size)
        assertTrue(VoiceUiActionLogic.GLOBAL_SETTING_TARGETS.intersect(VoiceUiActionLogic.VOICE_BETA_TARGETS).isEmpty())
        assertTrue(VoiceUiActionLogic.GLOBAL_SETTING_TARGETS.intersect(VoiceUiActionLogic.SESSION_PANEL_TARGETS).isEmpty())
        assertTrue(VoiceUiActionLogic.VOICE_BETA_TARGETS.intersect(VoiceUiActionLogic.SESSION_PANEL_TARGETS).isEmpty())
        assertTrue(VoiceUiActionLogic.GLOBAL_SETTING_TARGETS.containsAll(VoiceUiActionLogic.HOST_SCOPED_SHEET_TARGETS))
    }

    @Test
    fun parseValidOpenSettingsWithUnknownFieldsIgnored() {
        val raw = """
            {
              "action_id": "uia_turn1_1",
              "turn_id": "turn1",
              "type": "open_settings",
              "target_id": "voice_voiceprint",
              "section": "voiceprint",
              "spoken_hint": "已为你打开声纹设置，挂断当前通话后点击开始录入即可",
              "issued_at_ms": 1700000000000,
              "expires_at_ms": 1700000060000,
              "extra_future_field": {"nested": [1, 2, 3]}
            }
        """.trimIndent()
        val parsed = VoiceUiActionLogic.parseVoiceUiActionJson(raw, nowMs = 1700000010000L)
        assertNotNull(parsed)
        assertEquals("uia_turn1_1", parsed!!.actionId)
        assertEquals("turn1", parsed.turnId)
        assertEquals(VoiceUiActionLogic.TYPE_OPEN_SETTINGS, parsed.type)
        assertEquals(VoiceUiActionLogic.TARGET_VOICE_VOICEPRINT, parsed.targetId)
        assertEquals(VoiceUiActionLogic.SECTION_VOICEPRINT, parsed.section)
        assertEquals("已为你打开声纹设置，挂断当前通话后点击开始录入即可", parsed.spokenHint)
        assertEquals(1700000060000L, parsed.expiresAtMs)
    }

    @Test
    fun parseValidOpenSessionChatAndTerminal() {
        val chatRaw = """
            {
              "action_id": "uia_chat_1",
              "type": "open_session",
              "target_kind": "chat",
              "has_agy": true,
              "wt_pid": 12345,
              "conversation_id": "conv-abc-001",
              "title": "后端重构会话",
              "cwd": "/workspace/demo",
              "already_focused": false,
              "switch_voice_focus": true,
              "issued_at_ms": 1000
            }
        """.trimIndent()
        val chat = VoiceUiActionLogic.parseVoiceUiActionJson(chatRaw, nowMs = 2000L)
        assertNotNull(chat)
        assertEquals(VoiceUiActionLogic.TARGET_KIND_CHAT, chat!!.targetKind)
        assertTrue(chat.hasAgy)
        assertEquals(12345L, chat.wtPid)
        assertEquals("conv-abc-001", chat.conversationId)
        assertEquals("/workspace/demo", chat.cwd)
        assertTrue(chat.switchVoiceFocus)
        assertEquals(61_000L, chat.expiresAtMs)
        assertTrue(VoiceUiActionLogic.shouldDeferVoiceFocusSwitch(chat))

        val termRaw = """
            {
              "action_id": "uia_term_1",
              "type": "open_session",
              "target_kind": "terminal",
              "has_agy": false,
              "wt_pid": 8899,
              "title": "PowerShell",
              "switch_voice_focus": true
            }
        """.trimIndent()
        val term = VoiceUiActionLogic.parseVoiceUiActionJson(termRaw, nowMs = 5000L)
        assertNotNull(term)
        assertEquals(VoiceUiActionLogic.TARGET_KIND_TERMINAL, term!!.targetKind)
        assertFalse(term.hasAgy)
        assertEquals(8899L, term.wtPid)
        assertEquals(65_000L, term.expiresAtMs)
        assertFalse(VoiceUiActionLogic.shouldDeferVoiceFocusSwitch(term))

        // wt_pid == 0L must NEVER trigger deferred voice focus switch even with conversationId + hasAgy
        val noPidChat = chat.copy(wtPid = 0L, conversationId = "conv-no-pid", hasAgy = true, switchVoiceFocus = true)
        assertFalse(VoiceUiActionLogic.shouldDeferVoiceFocusSwitch(noPidChat))
        assertFalse(VoiceUiActionLogic.shouldDeferVoiceFocusSwitch(chat.copy(switchVoiceFocus = false)))
        assertTrue(VoiceUiActionLogic.shouldDeferVoiceFocusSwitch(chat))
    }

    @Test
    fun parseRejectsMissingMalformedAndNonWhitelistedPayloads() {
        assertNull(VoiceUiActionLogic.parseVoiceUiActionJson(""))
        assertNull(VoiceUiActionLogic.parseVoiceUiActionJson("not json"))
        assertNull(VoiceUiActionLogic.parseVoiceUiActionJson("[]"))
        // Missing action_id
        assertNull(
            VoiceUiActionLogic.parseVoiceUiActionJson(
                """{"type":"open_settings","target_id":"appearance_theme"}"""
            )
        )
        // Invalid type
        assertNull(
            VoiceUiActionLogic.parseVoiceUiActionJson(
                """{"action_id":"a1","type":"restart_server","target_id":"appearance_theme"}"""
            )
        )
        // Non-whitelisted target_id
        assertNull(
            VoiceUiActionLogic.parseVoiceUiActionJson(
                """{"action_id":"a2","type":"open_settings","target_id":"privacy_screenshot"}"""
            )
        )
        // open_settings missing target_id
        assertNull(
            VoiceUiActionLogic.parseVoiceUiActionJson(
                """{"action_id":"a3","type":"open_settings"}"""
            )
        )
        // open_session missing both wt_pid and conversation_id
        assertNull(
            VoiceUiActionLogic.parseVoiceUiActionJson(
                """{"action_id":"a4","type":"open_session","target_kind":"chat","has_agy":true}"""
            )
        )
        // open_session invalid target_kind
        assertNull(
            VoiceUiActionLogic.parseVoiceUiActionJson(
                """{"action_id":"a5","type":"open_session","target_kind":"browser","wt_pid":101}"""
            )
        )
    }

    @Test
    fun parseTruncatesOverlongTitleAndHandlesNegativePid() {
        val longTitle = "A".repeat(120)
        val raw = """{"action_id":"a6","type":"open_session","target_kind":"chat","has_agy":true,"wt_pid":-5,"conversation_id":"c1","title":"$longTitle"}"""
        val parsed = VoiceUiActionLogic.parseVoiceUiActionJson(raw, nowMs = 1000L)
        assertNotNull(parsed)
        assertEquals(64, parsed!!.title.length)
        assertEquals(0L, parsed.wtPid)
    }

    @Test
    fun deduperEnforcesLru64And60sTtlExpiry() {
        val deduper = VoiceUiActionDeduper()
        val now = 1_000_000L

        val expiredAtBoundary = VoiceUiAction(
            actionId = "exp_eq",
            type = VoiceUiActionLogic.TYPE_OPEN_SETTINGS,
            targetId = VoiceUiActionLogic.TARGET_ABOUT_UPGRADE,
            issuedAtMs = now - 60_000L,
            expiresAtMs = now
        )
        assertTrue(VoiceUiActionLogic.isExpired(expiredAtBoundary, now))
        assertFalse(deduper.shouldAccept(expiredAtBoundary, now))
        assertEquals(0, deduper.size())

        val validBeforeBoundary = expiredAtBoundary.copy(actionId = "valid_1", expiresAtMs = now + 1L)
        assertFalse(VoiceUiActionLogic.isExpired(validBeforeBoundary, now))
        assertTrue(deduper.shouldAccept(validBeforeBoundary, now))
        assertFalse(deduper.shouldAccept(validBeforeBoundary, now))

        // Fill up to 64 total entries (1 already inserted -> add 63 more)
        for (i in 2..64) {
            val a = validBeforeBoundary.copy(actionId = "valid_$i", expiresAtMs = now + 60_000L)
            assertTrue("id valid_$i should be accepted", deduper.shouldAccept(a, now))
        }
        assertEquals(64, deduper.size())

        // Insert 65th -> evicts eldest ("valid_1") while keeping "valid_2".."valid_65"
        val sixtyFifth = validBeforeBoundary.copy(actionId = "valid_65", expiresAtMs = now + 60_000L)
        assertTrue(deduper.shouldAccept(sixtyFifth, now))
        assertEquals(64, deduper.size())

        // valid_2 is still deduplicated
        assertFalse(deduper.shouldAccept(validBeforeBoundary.copy(actionId = "valid_2", expiresAtMs = now + 60_000L), now))
        // valid_1 was evicted by LRU-64, so if still unexpired it is accepted again
        assertTrue(deduper.shouldAccept(validBeforeBoundary.copy(actionId = "valid_1", expiresAtMs = now + 60_000L), now))
    }

    @Test
    fun crossHostGuardBlocksAll6HostScopedSheetsFailClosed() {
        for (targetId in VoiceUiActionLogic.HOST_SCOPED_SHEET_TARGETS) {
            val action = VoiceUiAction(
                actionId = "h_$targetId",
                type = VoiceUiActionLogic.TYPE_OPEN_SETTINGS,
                targetId = targetId,
                expiresAtMs = 999_999L
            )
            assertTrue(VoiceUiActionLogic.isHostScopeMismatch(targetId, "host-A", "host-B"))
            val blocked = VoiceUiActionLogic.classifyAndroidUiRoute(
                action = action,
                isVoiceBetaSupported = true,
                boundHostId = "host-A",
                activeHostId = "host-B",
                isVoiceCallRunning = true
            )
            assertTrue("expected HostScopeBlocked for $targetId", blocked is AndroidUiRoute.HostScopeBlocked)

            val allowed = VoiceUiActionLogic.classifyAndroidUiRoute(
                action = action,
                isVoiceBetaSupported = true,
                boundHostId = "host-A",
                activeHostId = "host-A",
                isVoiceCallRunning = true
            )
            assertTrue("expected GlobalSheet for $targetId on matching host", allowed is AndroidUiRoute.GlobalSheet)
            val sheet = allowed as AndroidUiRoute.GlobalSheet
            assertEquals("host-A", sheet.targetHostId)
            if (targetId == VoiceUiActionLogic.TARGET_FEDERATION_AUDIT) {
                assertEquals(1, sheet.initialTab)
            } else {
                assertEquals(0, sheet.initialTab)
            }

            val noHost = VoiceUiActionLogic.classifyAndroidUiRoute(
                action = action,
                isVoiceBetaSupported = true,
                boundHostId = "",
                activeHostId = "",
                isVoiceCallRunning = true
            )
            assertTrue("expected Unsupported(no_active_host) for $targetId", noHost is AndroidUiRoute.Unsupported)
        }

        // Non-host-scoped global targets must NOT be blocked by host mismatch
        val themeAction = VoiceUiAction(
            actionId = "g_theme",
            type = VoiceUiActionLogic.TYPE_OPEN_SETTINGS,
            targetId = VoiceUiActionLogic.TARGET_APPEARANCE_THEME
        )
        assertFalse(VoiceUiActionLogic.isHostScopeMismatch(VoiceUiActionLogic.TARGET_APPEARANCE_THEME, "host-A", "host-B"))
        val themeRoute = VoiceUiActionLogic.classifyAndroidUiRoute(
            action = themeAction,
            isVoiceBetaSupported = false,
            boundHostId = "host-A",
            activeHostId = "host-B",
            isVoiceCallRunning = false
        )
        assertTrue(themeRoute is AndroidUiRoute.GlobalSheet)
    }

    @Test
    fun voiceBetaTargetsGatedInStandardFlavorAndMappedInVoiceBeta() {
        val expectedSections = mapOf(
            VoiceUiActionLogic.TARGET_VOICE_SETTINGS to "",
            VoiceUiActionLogic.TARGET_VOICE_MODELS to VoiceUiActionLogic.SECTION_MODELS,
            VoiceUiActionLogic.TARGET_VOICE_BARGEIN to VoiceUiActionLogic.SECTION_BARGE_IN,
            VoiceUiActionLogic.TARGET_VOICE_VOICEPRINT to VoiceUiActionLogic.SECTION_VOICEPRINT,
            VoiceUiActionLogic.TARGET_VOICE_TTS_AND_NAME to VoiceUiActionLogic.SECTION_VOICE_TTS,
            VoiceUiActionLogic.TARGET_VOICE_PC_MODEL to VoiceUiActionLogic.SECTION_PC_ROUTE,
            VoiceUiActionLogic.TARGET_VOICE_PERF_TRACE to VoiceUiActionLogic.SECTION_PERF_TRACE
        )

        for (targetId in VoiceUiActionLogic.VOICE_BETA_TARGETS) {
            val action = VoiceUiAction(
                actionId = "vb_$targetId",
                type = VoiceUiActionLogic.TYPE_OPEN_SETTINGS,
                targetId = targetId
            )
            // Standard flavor -> all 8 fail closed
            val stdRoute = VoiceUiActionLogic.classifyAndroidUiRoute(
                action = action,
                isVoiceBetaSupported = false,
                boundHostId = "h1",
                activeHostId = "h1",
                isVoiceCallRunning = true
            )
            assertEquals(
                AndroidUiRoute.Unsupported("voice_beta_required", targetId),
                stdRoute
            )

            // VoiceBeta flavor
            val betaRoute = VoiceUiActionLogic.classifyAndroidUiRoute(
                action = action,
                isVoiceBetaSupported = true,
                boundHostId = "h1",
                activeHostId = "h1",
                isVoiceCallRunning = true
            )
            if (targetId == VoiceUiActionLogic.TARGET_VOICE_AUDIO_ROUTE) {
                assertEquals(AndroidUiRoute.VoiceAudioRoute, betaRoute)
                val idleAudio = VoiceUiActionLogic.classifyAndroidUiRoute(
                    action = action,
                    isVoiceBetaSupported = true,
                    boundHostId = "h1",
                    activeHostId = "h1",
                    isVoiceCallRunning = false
                )
                assertEquals(AndroidUiRoute.Unsupported("voice_call_not_running", targetId), idleAudio)
            } else {
                assertEquals(
                    AndroidUiRoute.VoicePluginSettings(targetId, expectedSections.getValue(targetId)),
                    betaRoute
                )
            }
        }
    }

    @Test
    fun classifyMainActivityGlobalActivitySessionPanelAndSessions() {
        val hostMgr = VoiceUiActionLogic.classifyAndroidUiRoute(
            action = VoiceUiAction("m1", type = VoiceUiActionLogic.TYPE_OPEN_SETTINGS, targetId = VoiceUiActionLogic.TARGET_HOST_MANAGER),
            isVoiceBetaSupported = true,
            boundHostId = "h1",
            activeHostId = "h1",
            isVoiceCallRunning = true
        )
        assertEquals(AndroidUiRoute.MainActivityPanel(VoiceUiActionLogic.TARGET_HOST_MANAGER), hostMgr)

        val hostConn = VoiceUiActionLogic.classifyAndroidUiRoute(
            action = VoiceUiAction("m2", type = VoiceUiActionLogic.TYPE_OPEN_SETTINGS, targetId = VoiceUiActionLogic.TARGET_HOST_CONNECTION),
            isVoiceBetaSupported = true,
            boundHostId = "h1",
            activeHostId = "h1",
            isVoiceCallRunning = true
        )
        assertEquals(AndroidUiRoute.MainActivityPanel(VoiceUiActionLogic.TARGET_HOST_CONNECTION), hostConn)

        val diag = VoiceUiActionLogic.classifyAndroidUiRoute(
            action = VoiceUiAction("a1", type = VoiceUiActionLogic.TYPE_OPEN_SETTINGS, targetId = VoiceUiActionLogic.TARGET_DIAG_LOGS),
            isVoiceBetaSupported = false,
            boundHostId = "h1",
            activeHostId = "h1",
            isVoiceCallRunning = false
        )
        assertEquals(AndroidUiRoute.GlobalActivity(VoiceUiActionLogic.TARGET_DIAG_LOGS), diag)

        val downloads = VoiceUiActionLogic.classifyAndroidUiRoute(
            action = VoiceUiAction("a2", type = VoiceUiActionLogic.TYPE_OPEN_SETTINGS, targetId = VoiceUiActionLogic.TARGET_DOWNLOADS),
            isVoiceBetaSupported = false,
            boundHostId = "h1",
            activeHostId = "h1",
            isVoiceCallRunning = false
        )
        assertEquals(AndroidUiRoute.GlobalActivity(VoiceUiActionLogic.TARGET_DOWNLOADS), downloads)

        for (panelId in VoiceUiActionLogic.SESSION_PANEL_TARGETS) {
            val panelRoute = VoiceUiActionLogic.classifyAndroidUiRoute(
                action = VoiceUiAction(
                    actionId = "sp_$panelId",
                    type = VoiceUiActionLogic.TYPE_OPEN_SETTINGS,
                    targetId = panelId,
                    wtPid = 777L,
                    conversationId = "conv-777",
                    title = "前端联调",
                    cwd = "/src/web"
                ),
                isVoiceBetaSupported = true,
                boundHostId = "host-1",
                activeHostId = "host-1",
                isVoiceCallRunning = true
            )
            assertEquals(
                AndroidUiRoute.SessionPanel(
                    targetId = panelId,
                    targetHostId = "host-1",
                    wtPid = 777L,
                    conversationId = "conv-777",
                    title = "前端联调",
                    cwd = "/src/web"
                ),
                panelRoute
            )
        }

        // Pure terminal session routes to TerminalActivity
        val termRoute = VoiceUiActionLogic.classifyAndroidUiRoute(
            action = VoiceUiAction(
                actionId = "s_term",
                type = VoiceUiActionLogic.TYPE_OPEN_SESSION,
                targetKind = VoiceUiActionLogic.TARGET_KIND_TERMINAL,
                hasAgy = false,
                wtPid = 3306L,
                title = "bash"
            ),
            isVoiceBetaSupported = true,
            boundHostId = "host-1",
            activeHostId = "host-2",
            isVoiceCallRunning = true
        )
        assertEquals(
            AndroidUiRoute.OpenTerminalSession(
                targetHostId = "host-1",
                wtPid = 3306L,
                title = "bash"
            ),
            termRoute
        )

        // Chat session routes to ChatActivity with boundHostId preserved
        val chatRoute = VoiceUiActionLogic.classifyAndroidUiRoute(
            action = VoiceUiAction(
                actionId = "s_chat",
                type = VoiceUiActionLogic.TYPE_OPEN_SESSION,
                targetKind = VoiceUiActionLogic.TARGET_KIND_CHAT,
                hasAgy = true,
                wtPid = 4400L,
                conversationId = "conv-4400",
                title = "架构讨论",
                cwd = "/repo",
                alreadyFocused = true
            ),
            isVoiceBetaSupported = true,
            boundHostId = "host-1",
            activeHostId = "host-2",
            isVoiceCallRunning = true
        )
        assertEquals(
            AndroidUiRoute.OpenChatSession(
                targetHostId = "host-1",
                wtPid = 4400L,
                conversationId = "conv-4400",
                title = "架构讨论",
                cwd = "/repo",
                alreadyFocused = true
            ),
            chatRoute
        )

        // Terminal session missing wtPid fails closed
        val badTerm = VoiceUiActionLogic.classifyAndroidUiRoute(
            action = VoiceUiAction(
                actionId = "s_term_bad",
                type = VoiceUiActionLogic.TYPE_OPEN_SESSION,
                targetKind = VoiceUiActionLogic.TARGET_KIND_TERMINAL,
                hasAgy = false,
                wtPid = 0L
            ),
            isVoiceBetaSupported = true,
            boundHostId = "host-1",
            activeHostId = "host-1",
            isVoiceCallRunning = true
        )
        assertEquals(AndroidUiRoute.Unsupported("missing_terminal_pid"), badTerm)

        // Unknown settings target fails closed
        val unknown = VoiceUiActionLogic.classifyAndroidUiRoute(
            action = VoiceUiAction(
                actionId = "u1",
                type = VoiceUiActionLogic.TYPE_OPEN_SETTINGS,
                targetId = "nonexistent_panel"
            ),
            isVoiceBetaSupported = true,
            boundHostId = "host-1",
            activeHostId = "host-1",
            isVoiceCallRunning = true
        )
        assertEquals(AndroidUiRoute.Unsupported("unknown_target", "nonexistent_panel"), unknown)
    }
}
