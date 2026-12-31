package io.qzz.ifly.agychat

import android.content.Context
import android.util.AttributeSet
import android.view.View
import android.view.ViewGroup
import kotlin.math.roundToInt

/**
 * Lightweight flow-wrapping container for session card chips (role, compound `@alias | #code`,
 * timer, background task, collaboration team).
 * - Horizontal & vertical gap defaults to 5dp.
 * - Skips GONE children cleanly and supports EXACTLY / AT_MOST / UNSPECIFIED + padding + RTL.
 * - Clamps oversized single children to available width so long pills ellipsize without overflow.
 * - Vertically centers siblings of slightly different heights within each wrapped row.
 */
class FlowChipLayout @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null,
    defStyleAttr: Int = 0
) : ViewGroup(context, attrs, defStyleAttr) {

    private val dp = resources.displayMetrics.density

    var horizontalSpacingPx: Int = (5f * dp).roundToInt()
        set(value) {
            val v = value.coerceAtLeast(0)
            if (field != v) {
                field = v
                requestLayout()
            }
        }

    var verticalSpacingPx: Int = (5f * dp).roundToInt()
        set(value) {
            val v = value.coerceAtLeast(0)
            if (field != v) {
                field = v
                requestLayout()
            }
        }

    // Reusable scratch buffers for zero-allocation onLayout passes during RecyclerView scrolling.
    private var childRowScratch = IntArray(8)
    private var rowHeightScratch = IntArray(4)

    override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
        val widthMode = MeasureSpec.getMode(widthMeasureSpec)
        val widthSize = MeasureSpec.getSize(widthMeasureSpec)
        val unboundedWidth = widthMode == MeasureSpec.UNSPECIFIED
        val availWidth = if (unboundedWidth) {
            Int.MAX_VALUE
        } else {
            (widthSize - paddingLeft - paddingRight).coerceAtLeast(0)
        }

        val count = childCount
        var maxLineWidth = 0
        var totalHeight = 0
        var lineWidth = 0
        var lineHeight = 0
        var itemsInLine = 0

        for (i in 0 until count) {
            val child = getChildAt(i)
            if (child.visibility == View.GONE) continue

            val lp = child.layoutParams
            val childWSpec = when {
                unboundedWidth -> {
                    if (lp != null && lp.width >= 0) {
                        MeasureSpec.makeMeasureSpec(lp.width, MeasureSpec.EXACTLY)
                    } else {
                        MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
                    }
                }
                lp != null && lp.width == LayoutParams.MATCH_PARENT -> {
                    MeasureSpec.makeMeasureSpec(availWidth, MeasureSpec.EXACTLY)
                }
                lp != null && lp.width >= 0 -> {
                    MeasureSpec.makeMeasureSpec(lp.width.coerceAtMost(availWidth), MeasureSpec.EXACTLY)
                }
                else -> {
                    MeasureSpec.makeMeasureSpec(availWidth, MeasureSpec.AT_MOST)
                }
            }
            val childHSpec = if (lp != null && lp.height >= 0) {
                MeasureSpec.makeMeasureSpec(lp.height, MeasureSpec.EXACTLY)
            } else {
                MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
            }

            child.measure(childWSpec, childHSpec)
            if (!unboundedWidth && child.measuredWidth > availWidth) {
                child.measure(
                    MeasureSpec.makeMeasureSpec(availWidth, MeasureSpec.EXACTLY),
                    childHSpec
                )
            }

            val cw = if (unboundedWidth) child.measuredWidth else child.measuredWidth.coerceAtMost(availWidth)
            val ch = child.measuredHeight

            if (itemsInLine > 0 && !unboundedWidth && lineWidth + horizontalSpacingPx + cw > availWidth) {
                if (lineWidth > maxLineWidth) maxLineWidth = lineWidth
                totalHeight += lineHeight + verticalSpacingPx
                lineWidth = cw
                lineHeight = ch
                itemsInLine = 1
            } else {
                if (itemsInLine > 0) lineWidth += horizontalSpacingPx
                lineWidth += cw
                if (ch > lineHeight) lineHeight = ch
                itemsInLine++
            }
        }

        if (itemsInLine > 0) {
            if (lineWidth > maxLineWidth) maxLineWidth = lineWidth
            totalHeight += lineHeight
        }

        val desiredW = (maxLineWidth + paddingLeft + paddingRight).coerceAtLeast(suggestedMinimumWidth)
        val desiredH = (totalHeight + paddingTop + paddingBottom).coerceAtLeast(suggestedMinimumHeight)
        setMeasuredDimension(
            resolveSize(desiredW, widthMeasureSpec),
            resolveSize(desiredH, heightMeasureSpec)
        )
    }

    override fun onLayout(changed: Boolean, l: Int, t: Int, r: Int, b: Int) {
        val count = childCount
        if (count == 0) return

        val availWidth = (r - l - paddingLeft - paddingRight).coerceAtLeast(0)
        if (childRowScratch.size < count) {
            childRowScratch = IntArray(count)
        }

        var rowIdx = 0
        var lineWidth = 0
        var lineHeight = 0
        var itemsInLine = 0

        for (i in 0 until count) {
            val child = getChildAt(i)
            if (child.visibility == View.GONE) {
                childRowScratch[i] = -1
                continue
            }
            val cw = child.measuredWidth.coerceAtMost(availWidth)
            val ch = child.measuredHeight

            if (itemsInLine > 0 && lineWidth + horizontalSpacingPx + cw > availWidth) {
                ensureRowHeightCapacity(rowIdx + 1)
                rowHeightScratch[rowIdx] = lineHeight
                rowIdx++
                lineWidth = cw
                lineHeight = ch
                itemsInLine = 1
            } else {
                if (itemsInLine > 0) lineWidth += horizontalSpacingPx
                lineWidth += cw
                if (ch > lineHeight) lineHeight = ch
                itemsInLine++
            }
            childRowScratch[i] = rowIdx
        }

        if (itemsInLine == 0) return
        ensureRowHeightCapacity(rowIdx + 1)
        rowHeightScratch[rowIdx] = lineHeight

        val isRtl = layoutDirection == View.LAYOUT_DIRECTION_RTL
        val startX = paddingLeft
        val endX = r - l - paddingRight

        var currentRow = -1
        var rowTop = paddingTop
        var cursorX = if (isRtl) endX else startX

        for (i in 0 until count) {
            val rIdx = childRowScratch[i]
            if (rIdx < 0) continue
            val child = getChildAt(i)

            if (rIdx != currentRow) {
                if (currentRow >= 0) {
                    rowTop += rowHeightScratch[currentRow] + verticalSpacingPx
                }
                currentRow = rIdx
                cursorX = if (isRtl) endX else startX
            }

            val cw = child.measuredWidth.coerceAtMost(availWidth)
            val ch = child.measuredHeight
            val rowH = rowHeightScratch[currentRow]
            val childTop = rowTop + (rowH - ch) / 2

            if (isRtl) {
                val childLeft = cursorX - cw
                child.layout(childLeft, childTop, cursorX, childTop + ch)
                cursorX = childLeft - horizontalSpacingPx
            } else {
                child.layout(cursorX, childTop, cursorX + cw, childTop + ch)
                cursorX += cw + horizontalSpacingPx
            }
        }
    }

    private fun ensureRowHeightCapacity(needed: Int) {
        if (rowHeightScratch.size < needed) {
            rowHeightScratch = rowHeightScratch.copyOf(maxOf(needed, rowHeightScratch.size * 2))
        }
    }
}
