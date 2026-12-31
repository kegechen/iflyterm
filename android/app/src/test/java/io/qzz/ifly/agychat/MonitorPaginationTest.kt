package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyContextStats
import io.qzz.ifly.agychat.data.MonitorPayload
import io.qzz.ifly.agychat.data.buildMonitorQuery
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pure-JVM unit tests for Monitor Sheet lazy pagination:
 * - stepping (+10) and hard cap (200)
 * - remaining count clamping (min(total, 200) - shown, floor 1)
 * - button labels (normal vs loading) and history progress hint (including legacy server silence)
 * - double-tap / re-entrancy guard
 * - GET /api/agy/monitor query serialization and backwards compatibility
 */
class MonitorPaginationTest {

    @Test
    fun nextLimit_stepsByTenFromDefaultAndCapsAtMax() {
        assertEquals(15, MonitorPaginationLogic.nextLimit(5))
        assertEquals(25, MonitorPaginationLogic.nextLimit(15))
        assertEquals(195, MonitorPaginationLogic.nextLimit(185))
        assertEquals(200, MonitorPaginationLogic.nextLimit(195))
        assertEquals(200, MonitorPaginationLogic.nextLimit(200))
        // Non-positive or sub-default values recover cleanly from DEFAULT_LIMIT (5) -> 15
        assertEquals(15, MonitorPaginationLogic.nextLimit(0))
        assertEquals(15, MonitorPaginationLogic.nextLimit(-3))
    }

    @Test
    fun remainingCount_clampsTotalToMaxAndFloorsAtOne() {
        assertEquals(7, MonitorPaginationLogic.remainingCount(total = 12, shown = 5))
        assertEquals(195, MonitorPaginationLogic.remainingCount(total = 350, shown = 5))
        assertEquals(1, MonitorPaginationLogic.remainingCount(total = 200, shown = 200))
        assertEquals(1, MonitorPaginationLogic.remainingCount(total = 5, shown = 10))
        assertEquals(1, MonitorPaginationLogic.remainingCount(total = 0, shown = 0))
    }

    @Test
    fun loadMoreLabels_switchBetweenCountAndLoadingState() {
        assertEquals(
            "加载更多历史会话（还有 7 条）",
            MonitorPaginationLogic.formatLoadMoreSessionsLabel(total = 12, shown = 5, isLoading = false)
        )
        assertEquals(
            "加载中…",
            MonitorPaginationLogic.formatLoadMoreSessionsLabel(total = 12, shown = 5, isLoading = true)
        )
        assertEquals(
            "加载更多历史任务（还有 185 条）",
            MonitorPaginationLogic.formatLoadMoreTasksLabel(total = 260, shown = 15, isLoading = false)
        )
        assertEquals(
            "加载中…",
            MonitorPaginationLogic.formatLoadMoreTasksLabel(total = 260, shown = 15, isLoading = true)
        )
    }

    @Test
    fun historyProgressHint_showsWhenTruncatedAndSilentOnLegacyOrComplete() {
        assertEquals(
            "已完成（已显示 5 / 共 12）",
            MonitorPaginationLogic.formatHistoryProgressHint(total = 12, shown = 5, hasMore = true)
        )
        // > 200 cap reached: total still exceeds shown -> still inform user
        assertEquals(
            "已完成（已显示 200 / 共 250）",
            MonitorPaginationLogic.formatHistoryProgressHint(total = 250, shown = 200, hasMore = false)
        )
        // Fully loaded -> no redundant progress subtitle
        assertEquals(
            "",
            MonitorPaginationLogic.formatHistoryProgressHint(total = 5, shown = 5, hasMore = false)
        )
        // Legacy server omits fields (defaults to 0 / false) -> silent
        assertEquals(
            "",
            MonitorPaginationLogic.formatHistoryProgressHint(total = 0, shown = 0, hasMore = false)
        )
    }

    @Test
    fun canRequestLoadMore_blocksDoubleTapAndNoMoreAndCapReached() {
        assertTrue(
            MonitorPaginationLogic.canRequestLoadMore(
                hasMore = true,
                isLoadingAny = false,
                currentLimit = 5,
                shown = 5
            )
        )
        assertFalse(
            MonitorPaginationLogic.canRequestLoadMore(
                hasMore = true,
                isLoadingAny = true,
                currentLimit = 5,
                shown = 5
            )
        )
        assertFalse(
            MonitorPaginationLogic.canRequestLoadMore(
                hasMore = false,
                isLoadingAny = false,
                currentLimit = 5,
                shown = 5
            )
        )
        assertFalse(
            MonitorPaginationLogic.canRequestLoadMore(
                hasMore = true,
                isLoadingAny = false,
                currentLimit = 200,
                shown = 200
            )
        )
    }

    @Test
    fun monitorPayload_legacyDefaultsHaveNoPaginationNoise() {
        val legacy = MonitorPayload(
            conversationId = "cid-1",
            boundPid = 1234L,
            context = AgyContextStats(),
            tasks = emptyList(),
            localBuilds = emptyList(),
            rbuildStatus = "",
            serverTime = "2027-01-01T00:00:00Z"
        )
        assertEquals(0, legacy.subagentsHistoryTotal)
        assertEquals(0, legacy.subagentsHistoryShown)
        assertFalse(legacy.subagentsHistoryHasMore)
        assertEquals(0, legacy.subagentsHistoryLimit)
        assertEquals(0, legacy.tasksHistoryTotal)
        assertEquals(0, legacy.tasksHistoryShown)
        assertFalse(legacy.tasksHistoryHasMore)
        assertEquals(0, legacy.tasksHistoryLimit)
    }

    @Test
    fun buildMonitorQuery_appendsValidLimitsAndOmitsNullOrNonPositive() {
        assertEquals("", buildMonitorQuery())
        assertEquals(
            "?conversation_id=cid-1&pid=42",
            buildMonitorQuery(
                conversationId = "cid-1",
                wtPid = 42L,
                subagentHistoryLimit = null,
                taskHistoryLimit = 0
            )
        )
        assertEquals(
            "?conversation_id=cid-1&include_rbuild=1&subagent_history_limit=15&task_history_limit=25",
            buildMonitorQuery(
                conversationId = "cid-1",
                includeRbuild = true,
                subagentHistoryLimit = 15,
                taskHistoryLimit = 25
            )
        )
        assertEquals(
            "?subagent_history_limit=200&task_history_limit=200",
            buildMonitorQuery(
                subagentHistoryLimit = 999,
                taskHistoryLimit = 201
            )
        )
    }
}
