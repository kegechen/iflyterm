package io.qzz.ifly.agychat

import android.animation.ArgbEvaluator
import android.animation.ValueAnimator
import android.content.Context
import android.graphics.Typeface
import android.text.TextUtils
import android.view.Gravity
import android.view.HapticFeedbackConstants
import android.view.MotionEvent
import android.view.VelocityTracker
import android.view.View
import android.view.ViewConfiguration
import android.view.ViewGroup
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.TextView
import androidx.core.content.ContextCompat
import androidx.interpolator.view.animation.FastOutSlowInInterpolator
import kotlin.math.abs
import kotlin.math.ceil
import kotlin.math.floor
import kotlin.math.max
import kotlin.math.roundToInt

/**
 * Reusable Apple/Telegram-style segmented tab bar with a smooth sliding selection pill
 * that tracks finger drags 1:1 from a linked [SwipeableTabPager] (or animates on tap / direct scrub).
 */
class SlidingSegmentedTabBar(
    context: Context,
    items: List<TabItem>,
    initialIndex: Int = 0
) : FrameLayout(context) {

    data class TabItem(
        val title: String,
        val subtitle: String = ""
    )

    private val dp = resources.displayMetrics.density
    private val padPx = (4 * dp).toInt()
    private val gapPx = (4 * dp).toInt()
    private val touchSlop = ViewConfiguration.get(context).scaledTouchSlop
    private val colorEvaluator = ArgbEvaluator()
    private val activeTitleColor = ContextCompat.getColor(context, R.color.accent_blue_text)
    private val inactiveTitleColor = ContextCompat.getColor(context, R.color.text_secondary)
    private val activeSubColor = ContextCompat.getColor(context, R.color.text_secondary)
    private val inactiveSubColor = ContextCompat.getColor(context, R.color.text_muted)

    private val indicatorView = View(context).apply {
        setBackgroundResource(R.drawable.bg_option_selected)
    }
    private val tabsRow = LinearLayout(context).apply {
        orientation = LinearLayout.HORIZONTAL
        gravity = Gravity.CENTER_VERTICAL
    }
    private val titleViews = mutableListOf<TextView>()
    private val subtitleViews = mutableListOf<TextView?>()
    private val tabHolders = mutableListOf<LinearLayout>()

    private val tabCount = items.size.coerceAtLeast(1)
    private var currentPosition: Float = initialIndex.coerceIn(0, tabCount - 1).toFloat()
    private var selectedIndex: Int = initialIndex.coerceIn(0, tabCount - 1)
    private var slideAnimator: ValueAnimator? = null

    private var scrubDownX = 0f
    private var scrubDownY = 0f
    private var isScrubbing = false
    internal var drivenByPager: Boolean = false
    internal var onScrubPositionChanged: ((Float) -> Unit)? = null

    var onTabSelected: ((index: Int, fromUser: Boolean) -> Unit)? = null

    init {
        setBackgroundResource(R.drawable.bg_option_normal)
        setPadding(padPx, padPx, padPx, padPx)
        clipToPadding = false
        clipChildren = false

        addView(indicatorView, LayoutParams(0, 0))
        addView(tabsRow, LayoutParams(LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT))

        val hasSubtitles = items.any { it.subtitle.isNotBlank() }
        items.forEachIndexed { idx, item ->
            val tvTitle = TextView(context).apply {
                text = item.title
                textSize = if (hasSubtitles) 12.5f else 13f
                gravity = Gravity.CENTER
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
            }
            val tvSub = if (hasSubtitles) {
                TextView(context).apply {
                    text = item.subtitle
                    textSize = 10f
                    gravity = Gravity.CENTER
                    maxLines = 2
                    ellipsize = TextUtils.TruncateAt.END
                    setPadding(0, (2 * dp).toInt(), 0, 0)
                }
            } else {
                null
            }
            val holder = LinearLayout(context).apply {
                orientation = LinearLayout.VERTICAL
                gravity = Gravity.CENTER
                val vPad = if (hasSubtitles) (8 * dp).toInt() else (8 * dp).toInt()
                val hPad = (6 * dp).toInt()
                setPadding(hPad, vPad, hPad, vPad)
                isClickable = true
                isFocusable = true
                addView(tvTitle, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
                if (tvSub != null) {
                    addView(tvSub, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
                }
                setOnClickListener {
                    selectTab(idx, animate = true, notify = true, fromUser = true)
                }
            }
            titleViews.add(tvTitle)
            subtitleViews.add(tvSub)
            tabHolders.add(holder)
            tabsRow.addView(
                holder,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.MATCH_PARENT, 1f).apply {
                    if (idx > 0) marginStart = gapPx
                }
            )
        }
        applyVisualState(currentPosition)
    }

    fun getSelectedIndex(): Int = selectedIndex

    fun updateTabTitle(index: Int, title: String) {
        if (index in titleViews.indices) {
            titleViews[index].text = title
        }
    }

    /**
     * Immediately moves the sliding pill and interpolates tab text colors to match
     * a real-time fractional pager position in [0, tabCount - 1].
     */
    fun setIndicatorPosition(position: Float) {
        slideAnimator?.cancel()
        slideAnimator = null
        val clamped = position.coerceIn(0f, (tabCount - 1).toFloat())
        currentPosition = clamped
        selectedIndex = clamped.roundToInt().coerceIn(0, tabCount - 1)
        applyVisualState(clamped)
    }

    fun selectTab(
        index: Int,
        animate: Boolean = true,
        notify: Boolean = true,
        fromUser: Boolean = false
    ) {
        val target = index.coerceIn(0, tabCount - 1)
        val changed = target != selectedIndex
        selectedIndex = target
        slideAnimator?.cancel()
        if (drivenByPager && notify) {
            onTabSelected?.invoke(target, fromUser)
            return
        }
        if (!animate || width <= 0) {
            currentPosition = target.toFloat()
            applyVisualState(currentPosition)
        } else {
            val start = currentPosition
            val end = target.toFloat()
            if (abs(end - start) < 0.001f) {
                currentPosition = end
                applyVisualState(end)
            } else {
                slideAnimator = ValueAnimator.ofFloat(start, end).apply {
                    duration = 220L
                    interpolator = FastOutSlowInInterpolator()
                    addUpdateListener { anim ->
                        currentPosition = anim.animatedValue as Float
                        applyVisualState(currentPosition)
                    }
                    start()
                }
            }
        }
        if (changed && fromUser) {
            performHapticFeedback(HapticFeedbackConstants.CLOCK_TICK)
        }
        if (notify && (changed || fromUser)) {
            onTabSelected?.invoke(target, fromUser)
        }
    }

    override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
        val padH = paddingLeft + paddingRight
        val padV = paddingTop + paddingBottom
        val wMode = MeasureSpec.getMode(widthMeasureSpec)
        val wSize = MeasureSpec.getSize(widthMeasureSpec)
        val hMode = MeasureSpec.getMode(heightMeasureSpec)
        val hSize = MeasureSpec.getSize(heightMeasureSpec)

        // Measure tabsRow solely to determine natural bar dimensions. Never let the plain
        // indicatorView participate in FrameLayout's AT_MOST measurement because View.getDefaultSize
        // expands a MATCH_PARENT plain View to the entire AT_MOST parent height (e.g. full screen
        // inside a BottomSheetDialog LinearLayout).
        val rowWSpec = if (wMode == MeasureSpec.UNSPECIFIED) {
            MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
        } else {
            MeasureSpec.makeMeasureSpec((wSize - padH).coerceAtLeast(0), wMode)
        }
        val rowHSpec = when (hMode) {
            MeasureSpec.EXACTLY -> MeasureSpec.makeMeasureSpec((hSize - padV).coerceAtLeast(0), MeasureSpec.EXACTLY)
            MeasureSpec.AT_MOST -> MeasureSpec.makeMeasureSpec((hSize - padV).coerceAtLeast(0), MeasureSpec.AT_MOST)
            else -> MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
        }
        tabsRow.measure(rowWSpec, rowHSpec)

        val desiredW = max(tabsRow.measuredWidth + padH, suggestedMinimumWidth)
        val desiredH = max(tabsRow.measuredHeight + padV, suggestedMinimumHeight)
        val finalW = resolveSize(desiredW, widthMeasureSpec)
        val finalH = resolveSize(desiredH, heightMeasureSpec)

        val innerW = (finalW - padH).coerceAtLeast(0)
        val innerH = (finalH - padV).coerceAtLeast(0)
        if (tabsRow.measuredWidth != innerW || tabsRow.measuredHeight != innerH) {
            tabsRow.measure(
                MeasureSpec.makeMeasureSpec(innerW, MeasureSpec.EXACTLY),
                MeasureSpec.makeMeasureSpec(innerH, MeasureSpec.EXACTLY)
            )
        }

        val totalGaps = gapPx * (tabCount - 1)
        val slotW = ((innerW - totalGaps).toFloat() / tabCount).coerceAtLeast(0f).roundToInt()
        indicatorView.measure(
            MeasureSpec.makeMeasureSpec(slotW, MeasureSpec.EXACTLY),
            MeasureSpec.makeMeasureSpec(innerH, MeasureSpec.EXACTLY)
        )
        setMeasuredDimension(finalW, finalH)
    }

    override fun onLayout(changed: Boolean, left: Int, top: Int, right: Int, bottom: Int) {
        val innerW = (right - left - paddingLeft - paddingRight).coerceAtLeast(0)
        val innerH = (bottom - top - paddingTop - paddingBottom).coerceAtLeast(0)
        tabsRow.layout(paddingLeft, paddingTop, paddingLeft + innerW, paddingTop + innerH)
        if (innerW > 0 && innerH > 0) {
            val totalGaps = gapPx * (tabCount - 1)
            val slotW = ((innerW - totalGaps).toFloat() / tabCount).coerceAtLeast(0f)
            val targetW = slotW.roundToInt()
            if (indicatorView.measuredWidth != targetW || indicatorView.measuredHeight != innerH) {
                indicatorView.measure(
                    MeasureSpec.makeMeasureSpec(targetW, MeasureSpec.EXACTLY),
                    MeasureSpec.makeMeasureSpec(innerH, MeasureSpec.EXACTLY)
                )
            }
            indicatorView.layout(paddingLeft, paddingTop, paddingLeft + targetW, paddingTop + innerH)
        } else {
            indicatorView.layout(paddingLeft, paddingTop, paddingLeft, paddingTop)
        }
        updateIndicatorTranslation()
    }

    private fun updateIndicatorTranslation() {
        val innerW = width - paddingLeft - paddingRight
        if (innerW <= 0) return
        val totalGaps = gapPx * (tabCount - 1)
        val slotW = ((innerW - totalGaps).toFloat() / tabCount).coerceAtLeast(0f)
        val stride = slotW + gapPx
        indicatorView.translationX = currentPosition * stride
    }

    private fun applyVisualState(position: Float) {
        updateIndicatorTranslation()
        val nearest = position.roundToInt().coerceIn(0, tabCount - 1)
        titleViews.forEachIndexed { idx, tv ->
            val dist = abs(idx - position).coerceIn(0f, 1f)
            val fraction = 1f - dist
            val color = colorEvaluator.evaluate(fraction, inactiveTitleColor, activeTitleColor) as Int
            tv.setTextColor(color)
            tv.setTypeface(null, if (idx == nearest) Typeface.BOLD else Typeface.NORMAL)
            subtitleViews[idx]?.let { subTv ->
                val subColor = colorEvaluator.evaluate(fraction, inactiveSubColor, activeSubColor) as Int
                subTv.setTextColor(subColor)
            }
        }
    }

    override fun onInterceptTouchEvent(ev: MotionEvent): Boolean {
        if (tabCount <= 1) return false
        when (ev.actionMasked) {
            MotionEvent.ACTION_DOWN -> {
                scrubDownX = ev.x
                scrubDownY = ev.y
                isScrubbing = false
            }
            MotionEvent.ACTION_MOVE -> {
                val dx = abs(ev.x - scrubDownX)
                val dy = abs(ev.y - scrubDownY)
                if (dx > touchSlop && dx > dy * 1.15f) {
                    isScrubbing = true
                    parent?.requestDisallowInterceptTouchEvent(true)
                    return true
                }
            }
            MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                isScrubbing = false
            }
        }
        return false
    }

    override fun onTouchEvent(event: MotionEvent): Boolean {
        if (!isScrubbing && event.actionMasked != MotionEvent.ACTION_DOWN) {
            return super.onTouchEvent(event)
        }
        val innerW = (width - paddingLeft - paddingRight).coerceAtLeast(1)
        val slotW = innerW.toFloat() / tabCount
        when (event.actionMasked) {
            MotionEvent.ACTION_MOVE -> {
                val rawPos = ((event.x - paddingLeft) / slotW - 0.5f).coerceIn(0f, (tabCount - 1).toFloat())
                setIndicatorPosition(rawPos)
                onScrubPositionChanged?.invoke(rawPos)
                return true
            }
            MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                isScrubbing = false
                parent?.requestDisallowInterceptTouchEvent(false)
                val target = currentPosition.roundToInt().coerceIn(0, tabCount - 1)
                selectTab(target, animate = true, notify = true, fromUser = true)
                return true
            }
        }
        return true
    }

    override fun onDetachedFromWindow() {
        slideAnimator?.cancel()
        slideAnimator = null
        super.onDetachedFromWindow()
    }
}

/**
 * Lightweight zero-dependency horizontal swipe pager that works seamlessly inside
 * [com.google.android.material.bottomsheet.BottomSheetDialog] and [androidx.core.widget.NestedScrollView]
 * without vertical scroll or BottomSheet drag conflicts.
 *
 * Emits 1:1 fractional scroll progress via [onPageScrolled] so a linked [SlidingSegmentedTabBar]
 * glides its selected pill smoothly in lockstep with the user's finger.
 */
class SwipeableTabPager(
    context: Context,
    private val pages: List<View>,
    initialPage: Int = 0,
    private val uniformHeight: Boolean = true
) : FrameLayout(context) {

    private val dp = resources.displayMetrics.density
    private val touchSlop = ViewConfiguration.get(context).scaledTouchSlop
    private val minFlingVelocityPx = 420f * dp

    private val pageCount = pages.size.coerceAtLeast(1)
    private var currentPage: Int = initialPage.coerceIn(0, pageCount - 1)
    private var scrollPosition: Float = currentPage.toFloat()
    private var snapAnimator: ValueAnimator? = null

    private var downX = 0f
    private var downY = 0f
    private var dragStartPosition = 0f
    private var isDragging = false
    private var activePointerId = MotionEvent.INVALID_POINTER_ID
    private var velocityTracker: VelocityTracker? = null

    var onPageScrolled: ((position: Float) -> Unit)? = null
    var onPageSelected: ((index: Int, fromUser: Boolean) -> Unit)? = null

    init {
        clipChildren = true
        clipToPadding = true
        pages.forEach { page ->
            addView(
                page,
                LayoutParams(LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT)
            )
        }
    }

    fun getCurrentPage(): Int = currentPage

    fun attachTabBar(tabBar: SlidingSegmentedTabBar) {
        tabBar.drivenByPager = true
        onPageScrolled = { pos -> tabBar.setIndicatorPosition(pos) }
        tabBar.onScrubPositionChanged = { pos -> scrubToPosition(pos) }
        tabBar.onTabSelected = { idx, fromUser ->
            setCurrentPage(idx, animate = true, fromUser = fromUser)
        }
        tabBar.setIndicatorPosition(scrollPosition)
    }

    internal fun scrubToPosition(pos: Float) {
        snapAnimator?.cancel()
        snapAnimator = null
        scrollPosition = pos.coerceIn(0f, (pageCount - 1).toFloat())
        applyPageTranslations()
        if (!uniformHeight) requestLayout()
    }

    fun setCurrentPage(index: Int, animate: Boolean = true, fromUser: Boolean = false) {
        val target = index.coerceIn(0, pageCount - 1)
        val changed = target != currentPage
        currentPage = target
        snapAnimator?.cancel()
        if (!animate || width <= 0) {
            scrollPosition = target.toFloat()
            applyPageTranslations()
            onPageScrolled?.invoke(scrollPosition)
            if (!uniformHeight) requestLayout()
        } else {
            val start = scrollPosition
            val end = target.toFloat()
            if (abs(end - start) < 0.001f) {
                scrollPosition = end
                applyPageTranslations()
                onPageScrolled?.invoke(end)
                if (!uniformHeight) requestLayout()
            } else {
                snapAnimator = ValueAnimator.ofFloat(start, end).apply {
                    duration = 240L
                    interpolator = FastOutSlowInInterpolator()
                    addUpdateListener { anim ->
                        scrollPosition = anim.animatedValue as Float
                        applyPageTranslations()
                        onPageScrolled?.invoke(scrollPosition)
                        if (!uniformHeight) requestLayout()
                    }
                    start()
                }
            }
        }
        if (changed) {
            if (fromUser) {
                performHapticFeedback(HapticFeedbackConstants.CLOCK_TICK)
            }
            onPageSelected?.invoke(target, fromUser)
        }
    }

    override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
        val wSize = MeasureSpec.getSize(widthMeasureSpec)
        val childWidthSpec = MeasureSpec.makeMeasureSpec(
            (wSize - paddingLeft - paddingRight).coerceAtLeast(0),
            MeasureSpec.EXACTLY
        )
        val hMode = MeasureSpec.getMode(heightMeasureSpec)
        val childHeightSpec = when (hMode) {
            MeasureSpec.EXACTLY -> MeasureSpec.makeMeasureSpec(
                (MeasureSpec.getSize(heightMeasureSpec) - paddingTop - paddingBottom).coerceAtLeast(0),
                MeasureSpec.EXACTLY
            )
            MeasureSpec.AT_MOST -> MeasureSpec.makeMeasureSpec(
                (MeasureSpec.getSize(heightMeasureSpec) - paddingTop - paddingBottom).coerceAtLeast(0),
                MeasureSpec.AT_MOST
            )
            else -> MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
        }

        var maxPageHeight = 0
        for (page in pages) {
            page.measure(childWidthSpec, childHeightSpec)
            if (page.measuredHeight > maxPageHeight) {
                maxPageHeight = page.measuredHeight
            }
        }

        if (uniformHeight && maxPageHeight > 0) {
            val exactHeightSpec = MeasureSpec.makeMeasureSpec(maxPageHeight, MeasureSpec.EXACTLY)
            for (page in pages) {
                if (page.measuredHeight != maxPageHeight) {
                    page.measure(childWidthSpec, exactHeightSpec)
                }
            }
        }

        val resolvedHeight = if (uniformHeight) {
            maxPageHeight
        } else {
            val clamped = scrollPosition.coerceIn(0f, (pageCount - 1).toFloat())
            val lo = floor(clamped).toInt().coerceIn(0, pageCount - 1)
            val hi = ceil(clamped).toInt().coerceIn(0, pageCount - 1)
            val frac = clamped - lo
            val hLo = pages[lo].measuredHeight
            val hHi = pages[hi].measuredHeight
            (hLo + (hHi - hLo) * frac).roundToInt()
        }

        val finalHeight = resolveSize(resolvedHeight + paddingTop + paddingBottom, heightMeasureSpec)
        setMeasuredDimension(resolveSize(wSize, widthMeasureSpec), finalHeight)
    }

    override fun onLayout(changed: Boolean, left: Int, top: Int, right: Int, bottom: Int) {
        val pageW = (right - left - paddingLeft - paddingRight).coerceAtLeast(0)
        for (page in pages) {
            val pageH = if (uniformHeight) {
                max(page.measuredHeight, bottom - top - paddingTop - paddingBottom)
            } else {
                page.measuredHeight
            }
            page.layout(paddingLeft, paddingTop, paddingLeft + pageW, paddingTop + pageH)
        }
        applyPageTranslations()
    }

    private fun applyPageTranslations() {
        val pageW = (width - paddingLeft - paddingRight).toFloat()
        if (pageW <= 0f) return
        pages.forEachIndexed { idx, page ->
            val offset = idx - scrollPosition
            page.translationX = offset * pageW
            // Hide off-screen pages at rest so IME Next/Tab and a11y focus stay on the active page.
            val visible = abs(offset) < 0.999f
            page.visibility = if (visible) View.VISIBLE else View.INVISIBLE
        }
    }

    private fun canChildScrollHorizontallyAt(view: View, dx: Float, x: Float, y: Float): Boolean {
        if (view.visibility != View.VISIBLE) return false
        if (view is ViewGroup) {
            val scrollX = view.scrollX
            val scrollY = view.scrollY
            for (i in view.childCount - 1 downTo 0) {
                val child = view.getChildAt(i)
                val cx = x + scrollX - child.left - child.translationX
                val cy = y + scrollY - child.top - child.translationY
                if (cx >= 0f && cx < child.width && cy >= 0f && cy < child.height) {
                    if (canChildScrollHorizontallyAt(child, dx, cx, cy)) {
                        return true
                    }
                }
            }
        }
        if (view !== this) {
            val direction = if (dx > 0f) -1 else 1
            if (view.canScrollHorizontally(direction)) {
                return true
            }
        }
        return false
    }

    override fun onInterceptTouchEvent(ev: MotionEvent): Boolean {
        if (pageCount <= 1) return false
        when (ev.actionMasked) {
            MotionEvent.ACTION_DOWN -> {
                snapAnimator?.cancel()
                snapAnimator = null
                activePointerId = ev.getPointerId(0)
                downX = ev.x
                downY = ev.y
                dragStartPosition = scrollPosition
                isDragging = false
                recycleVelocityTracker()
                velocityTracker = VelocityTracker.obtain().apply { addMovement(ev) }
            }
            MotionEvent.ACTION_MOVE -> {
                val pIdx = ev.findPointerIndex(activePointerId)
                if (pIdx < 0) return false
                velocityTracker?.addMovement(ev)
                val x = ev.getX(pIdx)
                val y = ev.getY(pIdx)
                val dx = x - downX
                val dy = y - downY
                if (abs(dx) > touchSlop && abs(dx) > abs(dy) * 1.15f) {
                    // Let horizontally scrollable child views (e.g. horizontal tables / EditText) scroll first.
                    val activeView = pages.getOrNull(currentPage)
                    if (activeView != null) {
                        val localX = x - activeView.left - activeView.translationX
                        val localY = y - activeView.top - activeView.translationY
                        if (canChildScrollHorizontallyAt(activeView, dx, localX, localY)) {
                            return false
                        }
                    }
                    isDragging = true
                    downX = x
                    dragStartPosition = scrollPosition
                    parent?.requestDisallowInterceptTouchEvent(true)
                    return true
                }
            }
            MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                isDragging = false
                activePointerId = MotionEvent.INVALID_POINTER_ID
                recycleVelocityTracker()
            }
        }
        return isDragging
    }

    override fun onTouchEvent(event: MotionEvent): Boolean {
        if (pageCount <= 1) return false
        if (velocityTracker == null) {
            velocityTracker = VelocityTracker.obtain()
        }
        velocityTracker?.addMovement(event)
        val pageW = (width - paddingLeft - paddingRight).toFloat().coerceAtLeast(1f)
        when (event.actionMasked) {
            MotionEvent.ACTION_DOWN -> {
                snapAnimator?.cancel()
                snapAnimator = null
                activePointerId = event.getPointerId(0)
                downX = event.x
                downY = event.y
                dragStartPosition = scrollPosition
                isDragging = false
                return true
            }
            MotionEvent.ACTION_MOVE -> {
                val pIdx = event.findPointerIndex(activePointerId)
                if (pIdx < 0) return true
                val x = event.getX(pIdx)
                val y = event.getY(pIdx)
                if (!isDragging) {
                    val dx0 = x - downX
                    val dy0 = y - downY
                    if (abs(dx0) > touchSlop && abs(dx0) > abs(dy0) * 1.15f) {
                        isDragging = true
                        downX = x
                        dragStartPosition = scrollPosition
                        parent?.requestDisallowInterceptTouchEvent(true)
                    } else {
                        return true
                    }
                }
                val dx = x - downX
                val rawPos = dragStartPosition - (dx / pageW)
                val maxIdx = (pageCount - 1).toFloat()
                // Subtle rubber-band resistance past first/last page.
                scrollPosition = when {
                    rawPos < 0f -> rawPos * 0.32f
                    rawPos > maxIdx -> maxIdx + (rawPos - maxIdx) * 0.32f
                    else -> rawPos
                }
                applyPageTranslations()
                onPageScrolled?.invoke(scrollPosition.coerceIn(0f, maxIdx))
                if (!uniformHeight) requestLayout()
                return true
            }
            MotionEvent.ACTION_POINTER_UP -> {
                val pointerIndex = event.actionIndex
                val pointerId = event.getPointerId(pointerIndex)
                if (pointerId == activePointerId) {
                    val newIdx = if (pointerIndex == 0) 1 else 0
                    activePointerId = event.getPointerId(newIdx)
                    downX = event.getX(newIdx)
                    downY = event.getY(newIdx)
                    dragStartPosition = scrollPosition
                }
                return true
            }
            MotionEvent.ACTION_UP -> {
                val wasDragging = isDragging
                val vx = velocityTracker?.let { vt ->
                    vt.computeCurrentVelocity(1000)
                    vt.getXVelocity(activePointerId)
                } ?: 0f
                recycleVelocityTracker()
                isDragging = false
                activePointerId = MotionEvent.INVALID_POINTER_ID
                parent?.requestDisallowInterceptTouchEvent(false)

                if (wasDragging) {
                    val target = when {
                        vx < -minFlingVelocityPx -> (currentPage + 1).coerceAtMost(pageCount - 1)
                        vx > minFlingVelocityPx -> (currentPage - 1).coerceAtLeast(0)
                        else -> scrollPosition.roundToInt().coerceIn(0, pageCount - 1)
                    }
                    setCurrentPage(target, animate = true, fromUser = true)
                } else {
                    setCurrentPage(currentPage, animate = true, fromUser = false)
                }
                return true
            }
            MotionEvent.ACTION_CANCEL -> {
                recycleVelocityTracker()
                isDragging = false
                activePointerId = MotionEvent.INVALID_POINTER_ID
                parent?.requestDisallowInterceptTouchEvent(false)
                setCurrentPage(currentPage, animate = true, fromUser = false)
                return true
            }
        }
        return true
    }

    private fun recycleVelocityTracker() {
        velocityTracker?.recycle()
        velocityTracker = null
    }

    override fun onDetachedFromWindow() {
        snapAnimator?.cancel()
        snapAnimator = null
        recycleVelocityTracker()
        super.onDetachedFromWindow()
    }
}
