package io.qzz.ifly.agychat

import android.content.Context
import android.util.AttributeSet
import android.view.View
import android.widget.LinearLayout

/**
 * Horizontal row for the conversation card state bar:
 * - Child 0 (state reason TextView, width=wrap_content) hugs its text when short so trailing
 *   inline chips (e.g. timer countdown) sit immediately beside "等待中 · 定时等待".
 * - When child 0's text is long, it shrinks with ellipsis to the remaining width after reserving
 *   space for visible sibling badges/buttons, so trailing chips are never clipped off-screen.
 */
class StateBarRowLayout @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null,
    defStyleAttr: Int = 0
) : LinearLayout(context, attrs, defStyleAttr) {

    private var constrainedFirstMaxWidth: Int = -1

    override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
        constrainedFirstMaxWidth = -1
        if (orientation == HORIZONTAL && childCount > 1 && MeasureSpec.getMode(widthMeasureSpec) != MeasureSpec.UNSPECIFIED) {
            val first = getChildAt(0)
            if (first != null && first.visibility != GONE) {
                val availW = (MeasureSpec.getSize(widthMeasureSpec) - paddingLeft - paddingRight).coerceAtLeast(0)
                val firstLp = first.layoutParams as? MarginLayoutParams
                var reserved = (firstLp?.leftMargin ?: 0) + (firstLp?.rightMargin ?: 0)
                val hMode = MeasureSpec.getMode(heightMeasureSpec)
                for (i in 1 until childCount) {
                    val child = getChildAt(i)
                    if (child.visibility == GONE) continue
                    val lp = child.layoutParams as? MarginLayoutParams
                    if (lp is LayoutParams && lp.weight > 0f && lp.width == 0) continue
                    val childW = lp?.width ?: LayoutParams.WRAP_CONTENT
                    val wSpec = if (childW >= 0) {
                        MeasureSpec.makeMeasureSpec(childW.coerceAtMost(availW), MeasureSpec.EXACTLY)
                    } else {
                        MeasureSpec.makeMeasureSpec(availW, MeasureSpec.AT_MOST)
                    }
                    val childH = lp?.height ?: LayoutParams.WRAP_CONTENT
                    val hSpec = when {
                        childH >= 0 -> MeasureSpec.makeMeasureSpec(childH, MeasureSpec.EXACTLY)
                        hMode == MeasureSpec.UNSPECIFIED -> MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
                        else -> getChildMeasureSpec(
                            heightMeasureSpec,
                            paddingTop + paddingBottom + (lp?.topMargin ?: 0) + (lp?.bottomMargin ?: 0),
                            childH
                        )
                    }
                    child.measure(wSpec, hSpec)
                    reserved += child.measuredWidth + (lp?.leftMargin ?: 0) + (lp?.rightMargin ?: 0)
                }
                constrainedFirstMaxWidth = (availW - reserved).coerceAtLeast(0)
            }
        }
        try {
            super.onMeasure(widthMeasureSpec, heightMeasureSpec)
        } finally {
            constrainedFirstMaxWidth = -1
        }
    }

    override fun measureChildWithMargins(
        child: View,
        parentWidthMeasureSpec: Int,
        widthUsed: Int,
        parentHeightMeasureSpec: Int,
        heightUsed: Int
    ) {
        if (child === getChildAt(0) && constrainedFirstMaxWidth >= 0) {
            val lp = child.layoutParams as MarginLayoutParams
            val wSpec = MeasureSpec.makeMeasureSpec(constrainedFirstMaxWidth, MeasureSpec.AT_MOST)
            val hSpec = getChildMeasureSpec(
                parentHeightMeasureSpec,
                paddingTop + paddingBottom + lp.topMargin + lp.bottomMargin + heightUsed,
                lp.height
            )
            child.measure(wSpec, hSpec)
            return
        }
        super.measureChildWithMargins(child, parentWidthMeasureSpec, widthUsed, parentHeightMeasureSpec, heightUsed)
    }
}
