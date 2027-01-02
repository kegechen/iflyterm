package io.qzz.ifly.agychat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import kotlin.math.roundToInt

/**
 * Pure-JVM unit tests for [ChatNavViewportResolver] and [ChatNavViewportState].
 */
class ChatFloatingNavDockLogicTest {

    private val density = 3f
    private val paddingTopPx = (8f * density).roundToInt() // 24px (8dp)
    private val jumpTopOffsetPx = (ChatUserNavLogic.JUMP_TOP_OFFSET_DP * density).roundToInt() // 48px (16dp)
    private val refTopPx = paddingTopPx + jumpTopOffsetPx // 72px (24dp)
    private val epsPx = (ChatNavViewportResolver.VIEWPORT_EPS_DP * density).roundToInt() // 24px (8dp)

    @Test
    fun jumpToAdjacentUserMessageWithPaddingTop_hitsCurrentWithoutOffsetOrLoop() {
        val userIndices = listOf(1, 2, 5)
        // After scrollToPositionWithOffset(pos=2, 16dp) with rvMessages paddingTop=8dp:
        // child(2).top lands at 24dp (72px), while child(1).bottom is 24dp and child(1).top is -80px.
        val state = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 1,
            lastVis = 4,
            visibleUserTops = mapOf(1 to -80, 2 to refTopPx),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )

        assertEquals(1, state.currentIdx)
        assertEquals(0, state.prevIdx)
        assertEquals(2, state.nextIdx)
        assertTrue(state.canPrev)
        assertTrue(state.canNext)
        assertEquals(1, state.targetAdapterPos(userIndices, -1))
        assertEquals(1, state.targetOrdinal(userIndices, -1))
        assertEquals(5, state.targetAdapterPos(userIndices, +1))
        assertEquals(3, state.targetOrdinal(userIndices, +1))
    }

    @Test
    fun longOrFirstUserMessageTopScrolledOff_allowsPrevBackToMessageStart() {
        val userIndices = listOf(0, 3, 5)
        // Earliest user message is long: its top scrolled off (-200px) while its tail is still visible.
        val midScroll = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 0,
            lastVis = 2,
            visibleUserTops = mapOf(0 to -200),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )

        assertEquals(-1, midScroll.currentIdx)
        assertEquals(0, midScroll.prevIdx)
        assertEquals(1, midScroll.nextIdx)
        assertTrue(midScroll.canPrev)
        assertTrue(midScroll.canNext)
        assertEquals(0, midScroll.targetAdapterPos(userIndices, -1))
        assertEquals(1, midScroll.targetOrdinal(userIndices, -1))
        assertEquals(3, midScroll.targetAdapterPos(userIndices, +1))
        assertEquals(2, midScroll.targetOrdinal(userIndices, +1))

        // Short 1.5-screen chat scrolled to bottom: u0 tail still visible (top=-120), u3 & u5 below ref line.
        val shortChatAtBottom = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 0,
            lastVis = 6,
            visibleUserTops = mapOf(0 to -120, 3 to 420, 5 to 900),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = false
        )

        assertEquals(0, shortChatAtBottom.prevIdx)
        assertTrue(shortChatAtBottom.canPrev)
        assertFalse(shortChatAtBottom.canNext)
        assertEquals(0, shortChatAtBottom.targetAdapterPos(userIndices, -1))
    }

    @Test
    fun continuousPrevFromBottomToTop_andNextFromTopToBottom_neverStuckOrLooping() {
        val userIndices = listOf(0, 2, 3, 6)

        // Start at bottom: pos 0 offscreen above, pos 2 scrolled above refTopPx, pos 3 & 6 visible below.
        val atBottom = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 2,
            lastVis = 7,
            visibleUserTops = mapOf(2 to -40, 3 to 260, 6 to 720),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = false
        )
        assertTrue(atBottom.canPrev)
        assertFalse(atBottom.canNext)
        assertEquals(2, atBottom.targetAdapterPos(userIndices, -1))
        assertEquals(2, atBottom.targetOrdinal(userIndices, -1))

        // Step Prev #1 -> landed on pos=2 at refTopPx
        val atPos2 = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 1,
            lastVis = 5,
            visibleUserTops = mapOf(2 to refTopPx, 3 to 240),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )
        assertEquals(1, atPos2.currentIdx)
        assertTrue(atPos2.canPrev)
        assertTrue(atPos2.canNext)
        assertEquals(0, atPos2.targetAdapterPos(userIndices, -1))
        assertEquals(1, atPos2.targetOrdinal(userIndices, -1))

        // Step Prev #2 -> landed on pos=0 clamped at very top (top=paddingTopPx, canScrollUp=false)
        val atTop = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 0,
            lastVis = 3,
            visibleUserTops = mapOf(0 to paddingTopPx, 2 to 420, 3 to 640),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = false,
            canScrollDown = true
        )
        assertFalse(atTop.canPrev)
        assertTrue(atTop.canNext)
        assertEquals(2, atTop.targetAdapterPos(userIndices, +1))
        assertEquals(2, atTop.targetOrdinal(userIndices, +1))

        // Now walk Next all the way down: 0 -> 2 -> 3 -> 6
        val nextFromPos2 = atPos2.targetAdapterPos(userIndices, +1)
        assertEquals(3, nextFromPos2)

        // Landed on adjacent pos=3 at refTopPx (pos=2 directly above it)
        val atPos3 = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 2,
            lastVis = 6,
            visibleUserTops = mapOf(2 to -90, 3 to refTopPx, 6 to 520),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )
        assertEquals(2, atPos3.currentIdx)
        assertTrue(atPos3.canPrev)
        assertTrue(atPos3.canNext)
        assertEquals(2, atPos3.targetAdapterPos(userIndices, -1))
        assertEquals(6, atPos3.targetAdapterPos(userIndices, +1))
        assertEquals(4, atPos3.targetOrdinal(userIndices, +1))

        // Landed on last user message pos=6 at refTopPx (or clamped at bottom)
        val atPos6 = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 5,
            lastVis = 7,
            visibleUserTops = mapOf(6 to refTopPx),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = false
        )
        assertEquals(3, atPos6.currentIdx)
        assertTrue(atPos6.canPrev)
        assertFalse(atPos6.canNext)
        assertEquals(3, atPos6.targetAdapterPos(userIndices, -1))
        assertEquals(-1, atPos6.targetAdapterPos(userIndices, +1))
    }

    @Test
    fun boundaryDisablingRespectsScrollCapabilitiesAndAlignedFirstOrLastMessage() {
        val userIndices = listOf(1, 4, 7)

        // At top (canScrollUp=false) even when u0 has top < refTopPx - epsPx
        val clampedTop = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 0,
            lastVis = 5,
            visibleUserTops = mapOf(1 to 24, 4 to 360),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = false,
            canScrollDown = true
        )
        assertFalse(clampedTop.canPrev)
        assertTrue(clampedTop.canNext)
        assertEquals(4, clampedTop.targetAdapterPos(userIndices, +1))

        // Aligned on earliest user message while non-user item exists above (canScrollUp=true)
        val alignedFirst = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 0,
            lastVis = 5,
            visibleUserTops = mapOf(1 to refTopPx, 4 to 400),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )
        assertEquals(0, alignedFirst.currentIdx)
        assertEquals(-1, alignedFirst.prevIdx)
        assertFalse(alignedFirst.canPrev)
        assertTrue(alignedFirst.canNext)
        assertEquals(4, alignedFirst.targetAdapterPos(userIndices, +1))

        // Aligned on latest user message while long assistant reply exists below (canScrollDown=true)
        val alignedLast = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 6,
            lastVis = 8,
            visibleUserTops = mapOf(7 to refTopPx),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )
        assertEquals(2, alignedLast.currentIdx)
        assertEquals(-1, alignedLast.nextIdx)
        assertTrue(alignedLast.canPrev)
        assertFalse(alignedLast.canNext)
        assertEquals(4, alignedLast.targetAdapterPos(userIndices, -1))

        // At bottom (canScrollDown=false) even when later user message is below refTopPx
        val clampedBottom = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 3,
            lastVis = 8,
            visibleUserTops = mapOf(4 to 240, 7 to 600),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = false
        )
        assertTrue(clampedBottom.canPrev)
        assertFalse(clampedBottom.canNext)
        assertEquals(1, clampedBottom.targetAdapterPos(userIndices, -1))
    }

    @Test
    fun multipleVisibleUserMessagesAllBelowOrAllAboveRefLine_resolvesNearestTarget() {
        // All visible user messages are below refTopPx + epsPx -> next points to earliest one below
        val allBelowIndices = listOf(2, 4, 6)
        val allBelow = ChatNavViewportResolver.resolve(
            userIndices = allBelowIndices,
            firstVis = 0,
            lastVis = 7,
            visibleUserTops = mapOf(2 to 180, 4 to 420, 6 to 760),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )
        assertEquals(-1, allBelow.currentIdx)
        assertEquals(-1, allBelow.prevIdx)
        assertEquals(0, allBelow.nextIdx)
        assertFalse(allBelow.canPrev)
        assertTrue(allBelow.canNext)
        assertEquals(2, allBelow.targetAdapterPos(allBelowIndices, +1))

        // All user messages are above refTopPx - epsPx -> prev points to latest (closest) one above
        val allAboveIndices = listOf(0, 2, 4)
        val allAbove = ChatNavViewportResolver.resolve(
            userIndices = allAboveIndices,
            firstVis = 2,
            lastVis = 9,
            visibleUserTops = mapOf(2 to -320, 4 to -30),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )
        assertEquals(-1, allAbove.currentIdx)
        assertEquals(2, allAbove.prevIdx)
        assertEquals(-1, allAbove.nextIdx)
        assertTrue(allAbove.canPrev)
        assertFalse(allAbove.canNext)
        assertEquals(4, allAbove.targetAdapterPos(allAboveIndices, -1))

        // Tolerance band boundary checks around refTopPx +/- epsPx
        val userIndices = listOf(1, 3, 5)
        val onUpperEdge = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 1,
            lastVis = 5,
            visibleUserTops = mapOf(1 to -200, 3 to refTopPx - epsPx, 5 to 500),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )
        assertEquals(1, onUpperEdge.currentIdx)

        val justAboveUpperEdge = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 1,
            lastVis = 5,
            visibleUserTops = mapOf(1 to -200, 3 to refTopPx - epsPx - 1, 5 to 500),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )
        assertEquals(-1, justAboveUpperEdge.currentIdx)
        assertEquals(1, justAboveUpperEdge.prevIdx)
        assertEquals(2, justAboveUpperEdge.nextIdx)
    }

    @Test
    fun invalidViewportAndTransientMissingTop_fallbackSafely() {
        val userIndices = listOf(1, 3, 5)

        // NO_POSITION (-1) returns empty disabled state (caller skips overwriting UI state)
        val noPos = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = -1,
            lastVis = -1,
            visibleUserTops = emptyMap(),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )
        assertEquals(-1, noPos.currentIdx)
        assertEquals(-1, noPos.prevIdx)
        assertEquals(-1, noPos.nextIdx)
        assertFalse(noPos.canPrev)
        assertFalse(noPos.canNext)

        // Missing child top during transient frame: uPos == firstVis acts as currentIdx
        val missingTop = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 3,
            lastVis = 6,
            visibleUserTops = emptyMap(),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )
        assertEquals(1, missingTop.currentIdx)
        assertEquals(0, missingTop.prevIdx)
        assertEquals(2, missingTop.nextIdx)
        assertTrue(missingTop.canPrev)
        assertTrue(missingTop.canNext)

        // Missing top fallback on firstVis must NOT suppress a real aligned item (dist == 0)
        val realMatchOverridesMissingFirstVis = ChatNavViewportResolver.resolve(
            userIndices = listOf(1, 2, 5),
            firstVis = 1,
            lastVis = 5,
            visibleUserTops = mapOf(2 to refTopPx, 5 to 600),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )
        assertEquals(1, realMatchOverridesMissingFirstVis.currentIdx)
        assertEquals(0, realMatchOverridesMissingFirstVis.prevIdx)
        assertEquals(2, realMatchOverridesMissingFirstVis.nextIdx)
        assertEquals(1, realMatchOverridesMissingFirstVis.targetAdapterPos(listOf(1, 2, 5), -1))
        assertEquals(5, realMatchOverridesMissingFirstVis.targetAdapterPos(listOf(1, 2, 5), +1))
    }

    @Test
    fun bottomClampedAfterJumpToLastUserMessage_disablesNextAndPrevReturnsToEarlierMessage() {
        val userIndices = listOf(1, 3, 5)

        // Jump Next from pos=3 -> pos=5, but tail after pos=5 is shorter than viewport so
        // LinearLayoutManager clamps at bottom (canScrollDown=false): pos=5 sits below refTopPx,
        // while pos=3 moved just above refTopPx - epsPx.
        val clampedWithPrevJustAbove = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 3,
            lastVis = 6,
            visibleUserTops = mapOf(3 to -20, 5 to 460),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = false
        )
        assertFalse(clampedWithPrevJustAbove.canNext)
        assertTrue(clampedWithPrevJustAbove.canPrev)
        assertEquals(3, clampedWithPrevJustAbove.targetAdapterPos(userIndices, -1))
        assertEquals(2, clampedWithPrevJustAbove.targetOrdinal(userIndices, -1))

        // After clicking Prev back to pos=3 (lands at refTopPx), next is re-enabled and points to pos=5,
        // prev points cleanly to pos=1 (zero in-place loop).
        val returnedToPos3 = ChatNavViewportResolver.resolve(
            userIndices = userIndices,
            firstVis = 2,
            lastVis = 6,
            visibleUserTops = mapOf(3 to refTopPx, 5 to 580),
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = true,
            canScrollDown = true
        )
        assertEquals(1, returnedToPos3.currentIdx)
        assertTrue(returnedToPos3.canPrev)
        assertTrue(returnedToPos3.canNext)
        assertEquals(1, returnedToPos3.targetAdapterPos(userIndices, -1))
        assertEquals(5, returnedToPos3.targetAdapterPos(userIndices, +1))
    }
}
