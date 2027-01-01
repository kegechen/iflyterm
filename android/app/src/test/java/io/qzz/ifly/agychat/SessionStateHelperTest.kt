package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyChatItem
import io.qzz.ifly.agychat.data.AgyJsonParser
import io.qzz.ifly.agychat.data.SessionStateHelper
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class SessionStateHelperTest {

    private fun msg(seq: Int, role: String, content: String = "msg-$seq") = AgyChatItem(
        seq = seq,
        id = "id-$seq",
        role = role,
        content = content,
        thinking = "",
        status = "done",
        createdAt = "",
        model = "",
        tools = emptyList()
    )

    @Test
    fun labelUsesPendingHandlingInsteadOfLegacyWording() {
        assertEquals("待处理", SessionStateHelper.label(SessionStateHelper.STATE_NEEDS_REVIEW))
        assertEquals("待处理 · 方案拍板", SessionStateHelper.labelWithReason(SessionStateHelper.STATE_NEEDS_REVIEW, "方案拍板"))
        assertFalse(SessionStateHelper.label(SessionStateHelper.STATE_NEEDS_REVIEW).contains("待确认"))
    }

    @Test
    fun deriveReviewKindRespectsExplicitServerEnumAndNonReviewClear() {
        assertEquals(
            "",
            SessionStateHelper.deriveReviewKind(
                runState = SessionStateHelper.STATE_IDLE,
                reviewKind = SessionStateHelper.REVIEW_KIND_DECISION_TEXT,
                stateReason = "方案拍板",
                hasPendingAuth = true,
                hasPendingQuestion = true
            )
        )
        assertEquals(
            "",
            SessionStateHelper.deriveReviewKind(
                runState = SessionStateHelper.STATE_RUNNING,
                reviewKind = SessionStateHelper.REVIEW_KIND_PLAN_REVIEW
            )
        )
        for (kind in SessionStateHelper.KNOWN_REVIEW_KINDS) {
            assertEquals(
                kind,
                SessionStateHelper.deriveReviewKind(
                    runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                    reviewKind = kind,
                    stateReason = "任意理由"
                )
            )
        }
    }

    @Test
    fun deriveReviewKindFallsBackCleanlyForLegacyServers() {
        assertEquals(
            SessionStateHelper.REVIEW_KIND_AUTH_PROMPT,
            SessionStateHelper.deriveReviewKind(
                runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                reviewKind = "",
                stateReason = "权限审批",
                hasPendingAuth = true,
                hasPendingQuestion = true
            )
        )
        assertEquals(
            SessionStateHelper.REVIEW_KIND_QUESTION,
            SessionStateHelper.deriveReviewKind(
                runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                reviewKind = "",
                stateReason = "等待选择",
                hasPendingAuth = false,
                hasPendingQuestion = true
            )
        )
        assertEquals(
            SessionStateHelper.REVIEW_KIND_PLAN_REVIEW,
            SessionStateHelper.deriveReviewKind(
                runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                reviewKind = "unknown_future_kind",
                stateReason = "计划审批"
            )
        )
        assertEquals(
            SessionStateHelper.REVIEW_KIND_DECISION_TEXT,
            SessionStateHelper.deriveReviewKind(
                runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                reviewKind = "",
                stateReason = "方案拍板"
            )
        )
        assertEquals(
            SessionStateHelper.REVIEW_KIND_AUTH_PROMPT,
            SessionStateHelper.deriveReviewKind(
                runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                reviewKind = "",
                stateReason = "目录信任"
            )
        )
        assertEquals(
            SessionStateHelper.REVIEW_KIND_PERMISSION_HOOK,
            SessionStateHelper.deriveReviewKind(
                runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                reviewKind = "",
                stateReason = "权限审批"
            )
        )
    }

    @Test
    fun buildReviewBannerSpecMatchesContractAndSuppressesDuplicateCards() {
        // Side session or non-review never shows banner
        assertFalse(
            SessionStateHelper.buildReviewBannerSpec(
                isSide = true,
                runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                reviewKind = SessionStateHelper.REVIEW_KIND_DECISION_TEXT,
                online = true,
                isAStudio = false,
                canDismiss = true,
                authCardVisible = false,
                questionCardVisible = false
            ).visible
        )

        // auth_prompt hides when bottom auth card is visible; shows terminal only when online && !isAStudio
        assertFalse(
            SessionStateHelper.buildReviewBannerSpec(
                isSide = false,
                runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                reviewKind = SessionStateHelper.REVIEW_KIND_AUTH_PROMPT,
                online = true,
                isAStudio = false,
                canDismiss = false,
                authCardVisible = true,
                questionCardVisible = false
            ).visible
        )
        val authFallback = SessionStateHelper.buildReviewBannerSpec(
            isSide = false,
            runState = SessionStateHelper.STATE_NEEDS_REVIEW,
            reviewKind = SessionStateHelper.REVIEW_KIND_AUTH_PROMPT,
            online = true,
            isAStudio = false,
            canDismiss = false,
            authCardVisible = false,
            questionCardVisible = false
        )
        assertTrue(authFallback.visible)
        assertFalse(authFallback.showLocate)
        assertTrue(authFallback.showTerminal)
        assertFalse(authFallback.showDismiss)

        // question hides when bottom question card is visible; otherwise offers locate only
        assertFalse(
            SessionStateHelper.buildReviewBannerSpec(
                isSide = false,
                runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                reviewKind = SessionStateHelper.REVIEW_KIND_QUESTION,
                online = true,
                isAStudio = false,
                canDismiss = true,
                authCardVisible = false,
                questionCardVisible = true
            ).visible
        )
        val qFallback = SessionStateHelper.buildReviewBannerSpec(
            isSide = false,
            runState = SessionStateHelper.STATE_NEEDS_REVIEW,
            reviewKind = SessionStateHelper.REVIEW_KIND_QUESTION,
            online = true,
            isAStudio = true,
            canDismiss = true,
            authCardVisible = false,
            questionCardVisible = false
        )
        assertTrue(qFallback.visible)
        assertTrue(qFallback.showLocate)
        assertFalse(qFallback.showTerminal)
        assertFalse(qFallback.showDismiss)

        // permission_hook hides terminal button on AStudio or offline history
        val hookAStudio = SessionStateHelper.buildReviewBannerSpec(
            isSide = false,
            runState = SessionStateHelper.STATE_NEEDS_REVIEW,
            reviewKind = SessionStateHelper.REVIEW_KIND_PERMISSION_HOOK,
            online = true,
            isAStudio = true,
            canDismiss = true,
            authCardVisible = false,
            questionCardVisible = false
        )
        assertTrue(hookAStudio.visible)
        assertFalse(hookAStudio.showTerminal)
        assertTrue(hookAStudio.showDismiss)
        assertEquals("标为空闲", hookAStudio.dismissLabel)

        // plan_review shows locate + terminal (online non-AStudio) + dismiss (when allowed)
        val planOnline = SessionStateHelper.buildReviewBannerSpec(
            isSide = false,
            runState = SessionStateHelper.STATE_NEEDS_REVIEW,
            reviewKind = SessionStateHelper.REVIEW_KIND_PLAN_REVIEW,
            online = true,
            isAStudio = false,
            canDismiss = true,
            authCardVisible = false,
            questionCardVisible = false
        )
        assertTrue(planOnline.visible)
        assertTrue(planOnline.showLocate)
        assertTrue(planOnline.showTerminal)
        assertTrue(planOnline.showDismiss)
        assertEquals("标为空闲", planOnline.dismissLabel)

        // Cross-type suppression: any visible bottom auth/question card suppresses the top banner
        for (kind in SessionStateHelper.KNOWN_REVIEW_KINDS) {
            assertFalse(
                "authCardVisible=true must suppress banner for $kind",
                SessionStateHelper.buildReviewBannerSpec(
                    isSide = false,
                    runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                    reviewKind = kind,
                    online = true,
                    isAStudio = false,
                    canDismiss = true,
                    authCardVisible = true,
                    questionCardVisible = false
                ).visible
            )
            assertFalse(
                "questionCardVisible=true must suppress banner for $kind",
                SessionStateHelper.buildReviewBannerSpec(
                    isSide = false,
                    runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                    reviewKind = kind,
                    online = true,
                    isAStudio = false,
                    canDismiss = true,
                    authCardVisible = false,
                    questionCardVisible = true
                ).visible
            )
        }

        // decision_text shows locate + 无需确认 (when canDismiss), never terminal
        val decision = SessionStateHelper.buildReviewBannerSpec(
            isSide = false,
            runState = SessionStateHelper.STATE_NEEDS_REVIEW,
            reviewKind = SessionStateHelper.REVIEW_KIND_DECISION_TEXT,
            online = true,
            isAStudio = false,
            canDismiss = true,
            authCardVisible = false,
            questionCardVisible = false
        )
        assertTrue(decision.visible)
        assertTrue(decision.showLocate)
        assertFalse(decision.showTerminal)
        assertTrue(decision.showDismiss)
        assertEquals("无需确认", decision.dismissLabel)
    }

    @Test
    fun resolveReviewFallbackTargetSeqUsesExplicitThenRoleFallback() {
        val items = listOf(
            msg(10, "user"),
            msg(11, "assistant"),
            msg(12, "tool"),
            msg(13, "assistant"),
            msg(14, "user")
        )
        assertEquals(
            42,
            SessionStateHelper.resolveReviewFallbackTargetSeq(
                SessionStateHelper.REVIEW_KIND_DECISION_TEXT,
                explicitTargetSeq = 42,
                items = items
            )
        )
        assertEquals(
            12,
            SessionStateHelper.resolveReviewFallbackTargetSeq(
                SessionStateHelper.REVIEW_KIND_PLAN_REVIEW,
                explicitTargetSeq = 0,
                items = items
            )
        )
        assertEquals(
            12,
            SessionStateHelper.resolveReviewFallbackTargetSeq(
                SessionStateHelper.REVIEW_KIND_QUESTION,
                explicitTargetSeq = 0,
                items = items
            )
        )
        assertEquals(
            13,
            SessionStateHelper.resolveReviewFallbackTargetSeq(
                SessionStateHelper.REVIEW_KIND_DECISION_TEXT,
                explicitTargetSeq = 0,
                items = items
            )
        )
        // No tool item -> question/plan falls back to last non-user
        val noTools = listOf(msg(1, "user"), msg(2, "assistant"), msg(3, "user"))
        assertEquals(
            2,
            SessionStateHelper.resolveReviewFallbackTargetSeq(
                SessionStateHelper.REVIEW_KIND_PLAN_REVIEW,
                explicitTargetSeq = 0,
                items = noTools
            )
        )
        assertEquals(
            0,
            SessionStateHelper.resolveReviewFallbackTargetSeq(
                SessionStateHelper.REVIEW_KIND_PERMISSION_HOOK,
                explicitTargetSeq = 0,
                items = items
            )
        )
    }

    @Test
    fun shouldAutoFocusReviewPrioritizesSearchAndDeduplicatesSameEvent() {
        // Search jump strictly wins over pendingFocusReview
        assertNull(
            SessionStateHelper.shouldAutoFocusReview(
                pendingFocusReview = true,
                pendingJumpSeq = 88,
                initialSearchQuery = "",
                isSide = false,
                runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                reviewKind = SessionStateHelper.REVIEW_KIND_DECISION_TEXT,
                conversationId = "conv-1",
                stateSeq = 120L,
                lastAutoFocusedKey = ""
            )
        )
        assertNull(
            SessionStateHelper.shouldAutoFocusReview(
                pendingFocusReview = true,
                pendingJumpSeq = -1,
                initialSearchQuery = "keyword",
                isSide = false,
                runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                reviewKind = SessionStateHelper.REVIEW_KIND_DECISION_TEXT,
                conversationId = "conv-1",
                stateSeq = 120L,
                lastAutoFocusedKey = ""
            )
        )

        // Non-authoritative cached/stale state must NOT consume auto-focus
        assertNull(
            SessionStateHelper.shouldAutoFocusReview(
                pendingFocusReview = true,
                pendingJumpSeq = -1,
                initialSearchQuery = "",
                isSide = false,
                runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                reviewKind = SessionStateHelper.REVIEW_KIND_DECISION_TEXT,
                conversationId = "conv-1",
                stateSeq = 120L,
                lastAutoFocusedKey = "",
                hasAuthoritativeState = false
            )
        )

        // First eligible entry returns dedup key
        val key = SessionStateHelper.shouldAutoFocusReview(
            pendingFocusReview = true,
            pendingJumpSeq = -1,
            initialSearchQuery = "",
            isSide = false,
            runState = SessionStateHelper.STATE_NEEDS_REVIEW,
            reviewKind = SessionStateHelper.REVIEW_KIND_DECISION_TEXT,
            conversationId = "conv-1",
            stateSeq = 120L,
            lastAutoFocusedKey = ""
        )
        assertNotNull(key)

        // Same (conv, stateSeq, reviewKind) deduplicated
        assertNull(
            SessionStateHelper.shouldAutoFocusReview(
                pendingFocusReview = true,
                pendingJumpSeq = -1,
                initialSearchQuery = "",
                isSide = false,
                runState = SessionStateHelper.STATE_NEEDS_REVIEW,
                reviewKind = SessionStateHelper.REVIEW_KIND_DECISION_TEXT,
                conversationId = "conv-1",
                stateSeq = 120L,
                lastAutoFocusedKey = key!!
            )
        )

        // New stateSeq triggers again
        val nextKey = SessionStateHelper.shouldAutoFocusReview(
            pendingFocusReview = true,
            pendingJumpSeq = -1,
            initialSearchQuery = "",
            isSide = false,
            runState = SessionStateHelper.STATE_NEEDS_REVIEW,
            reviewKind = SessionStateHelper.REVIEW_KIND_PLAN_REVIEW,
            conversationId = "conv-1",
            stateSeq = 121L,
            lastAutoFocusedKey = key
        )
        assertNotNull(nextKey)
        assertFalse(key == nextKey)
    }

    @Test
    fun parseReviewMetaFromJsonNormalizesAndClearsWhenNotNeedsReview() {
        val active = AgyJsonParser.parseReviewMetaFromJson(
            """{"run_state":"needs_review","review_kind":"plan_review","review_target_seq":315}"""
        )
        assertEquals(SessionStateHelper.REVIEW_KIND_PLAN_REVIEW, active.reviewKind)
        assertEquals(315, active.reviewTargetSeq)

        // Leaving needs_review clears review_kind & review_target_seq even if payload carries stale fields
        val idle = AgyJsonParser.parseReviewMetaFromJson(
            """{"run_state":"idle","review_kind":"decision_text","review_target_seq":99}"""
        )
        assertEquals("", idle.reviewKind)
        assertEquals(0, idle.reviewTargetSeq)

        // Unknown review_kind normalized to empty so deriveReviewKind can fall back safely; negative seq clamped to 0
        val unknown = AgyJsonParser.parseReviewMetaFromJson(
            """{"run_state":"needs_review","review_kind":"mystery_kind","review_target_seq":-5}"""
        )
        assertEquals("", unknown.reviewKind)
        assertEquals(0, unknown.reviewTargetSeq)
    }
}
