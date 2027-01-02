package io.qzz.ifly.agychat

import android.annotation.SuppressLint
import android.animation.Animator
import android.animation.AnimatorListenerAdapter
import android.animation.ValueAnimator
import android.app.Activity
import android.content.Context
import android.content.SharedPreferences
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Rect
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable
import android.os.Handler
import android.os.Looper
import android.view.Gravity
import android.view.HapticFeedbackConstants
import android.view.MotionEvent
import android.view.TouchDelegate
import android.view.View
import android.view.ViewConfiguration
import android.view.ViewGroup
import android.view.ViewTreeObserver
import android.view.animation.DecelerateInterpolator
import android.widget.FrameLayout
import android.widget.ImageButton
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.RecyclerView
import kotlin.math.abs
import kotlin.math.max
import kotlin.math.roundToInt

/**
 * Unified floating chat navigation dock helper for Android (`ChatActivity` Stage 2 integration).
 *
 * Strictly aligned with `chat_reading_navigation_ui_design.md` v1.1 §2:
 * - Mounted inside the same `FrameLayout` parent as `rvMessages` (naturally sits above pending
 *   cards, selection bar, resume bar, and input composer with zero overlap).
 * - Vertical position locked (`marginBottom = 14dp`); horizontal left/right dock switching via
 *   horizontal swipe gesture (`|dx| > 28dp && |dx| > |dy| * 1.5` toward opposite side + haptic +
 *   dashed landing ring), long-press on bottom/anchor button, or TalkBack custom action.
 * - Persists side preference to `prefs` (`chat_nav_dock_side`, default `"right"`).
 * - 1800ms idle fade to 0.45 alpha (disabled nav buttons stay at 0.42 so they remain legible);
 *   140ms restore to 1.0 on scroll/interaction.
 * - Inward-sliding user jump counter pill (`我 3 / 12`, auto-fades after 1600ms, never overflows edge).
 * - Full [LifecycleOwner] cleanup to avoid Handler/Animator/Listener leaks.
 */
internal data class ChatNavViewportState(
    val currentIdx: Int,
    val prevIdx: Int,
    val nextIdx: Int,
    val canPrev: Boolean,
    val canNext: Boolean
) {
    fun targetAdapterPos(userIndices: List<Int>, direction: Int): Int {
        val idx = if (direction < 0) prevIdx else nextIdx
        return if (idx in userIndices.indices) userIndices[idx] else -1
    }

    fun targetOrdinal(userIndices: List<Int>, direction: Int): Int {
        val idx = if (direction < 0) prevIdx else nextIdx
        return if (idx in userIndices.indices) idx + 1 else 0
    }
}

/**
 * Pure-JVM viewport top-reference resolver for user-message prev/next navigation.
 * Aligns 1:1 with `LinearLayoutManager.scrollToPositionWithOffset(pos, jumpTopOffsetPx)`
 * where the jumped-to item's top lands at `refTopPx = recyclerView.paddingTop + jumpTopOffsetPx`.
 */
internal object ChatNavViewportResolver {
    const val VIEWPORT_EPS_DP = 8f

    fun resolve(
        userIndices: List<Int>,
        firstVis: Int,
        lastVis: Int,
        visibleUserTops: Map<Int, Int>,
        refTopPx: Int,
        epsPx: Int,
        canScrollUp: Boolean,
        canScrollDown: Boolean
    ): ChatNavViewportState {
        if (userIndices.isEmpty() || firstVis < 0 || lastVis < firstVis) {
            return ChatNavViewportState(
                currentIdx = -1,
                prevIdx = -1,
                nextIdx = -1,
                canPrev = false,
                canNext = false
            )
        }

        val safeEps = max(0, epsPx)
        var currentIdx = -1
        var currentDist = Int.MAX_VALUE
        var prevIdx = -1
        var nextIdx = -1

        for (i in userIndices.indices) {
            val uPos = userIndices[i]
            when {
                uPos < firstVis -> {
                    prevIdx = i
                }
                uPos > lastVis -> {
                    if (nextIdx == -1) nextIdx = i
                }
                else -> {
                    val top = visibleUserTops[uPos]
                    if (top == null) {
                        if (uPos == firstVis) {
                            if (currentIdx == -1) {
                                currentIdx = i
                                currentDist = Int.MAX_VALUE
                            }
                        } else if (nextIdx == -1) {
                            nextIdx = i
                        }
                    } else {
                        val dist = abs(top - refTopPx)
                        when {
                            top < refTopPx - safeEps -> {
                                prevIdx = i
                            }
                            dist <= safeEps -> {
                                if (currentIdx == -1 || dist < currentDist) {
                                    currentIdx = i
                                    currentDist = dist
                                }
                            }
                            else -> {
                                if (nextIdx == -1) nextIdx = i
                            }
                        }
                    }
                }
            }
        }

        if (currentIdx >= 0) {
            prevIdx = if (currentIdx > 0) currentIdx - 1 else -1
            nextIdx = if (currentIdx < userIndices.lastIndex) currentIdx + 1 else -1
        }

        return ChatNavViewportState(
            currentIdx = currentIdx,
            prevIdx = prevIdx,
            nextIdx = nextIdx,
            canPrev = prevIdx >= 0 && canScrollUp,
            canNext = nextIdx >= 0 && canScrollDown
        )
    }
}

class ChatFloatingNavDockHelper(
    private val context: Context,
    private val hostFrame: FrameLayout,
    private val recyclerView: RecyclerView,
    private val prefs: SharedPreferences,
    private val lifecycleOwner: LifecycleOwner? = null,
    private val onScrollToBottom: () -> Unit,
    private val onUserJumpRequested: ((targetPos: Int, ordinal: Int, total: Int) -> Unit)? = null
) {

    companion object {
        private const val IDLE_FADE_MS = 1800L
        private const val IDLE_ALPHA = 0.45f
        private const val DISABLED_BUTTON_ALPHA = 0.42f
        private const val RESTORE_ANIM_MS = 140L
        private const val FADE_ANIM_MS = 220L
        private const val BADGE_HOLD_MS = 1600L
        private const val PULSE_DURATION_MS = 1200L
        private const val SWIPE_THRESHOLD_DP = 28f
        private const val FLIP_SLIDE_ANIM_MS = 220L
        private const val DOCK_BOTTOM_MARGIN_DP = 14f
        private const val DOCK_SIDE_MARGIN_DP = 12f
        private const val JUMP_TOP_OFFSET_DP = ChatUserNavLogic.JUMP_TOP_OFFSET_DP
        private const val VIEWPORT_EPS_DP = ChatNavViewportResolver.VIEWPORT_EPS_DP
        private const val BADGE_MARGIN_WITH_BOTTOM_DP = 95f
        private const val BADGE_MARGIN_WITHOUT_BOTTOM_DP = 41f
        private const val MAX_ZERO_SIZE_RELAYOUT_ATTEMPTS = 3
    }

    private val dp = context.resources.displayMetrics.density
    private val touchSlop = ViewConfiguration.get(context).scaledTouchSlop
    private val mainHandler = Handler(Looper.getMainLooper())

    private var dockSide: ChatNavDockSide = ChatNavDockSide.fromPref(
        prefs.getString(ChatNavDockSide.PREF_KEY, ChatNavDockSide.RIGHT.prefValue)
    )
    private var realUserIndices: List<Int> = emptyList()
    private var disposed = false

    // Views
    private val dockRow: LinearLayout
    private val dockColumn: LinearLayout
    private val userNavCapsule: LinearLayout
    private val btnUserPrev: ImageButton
    private val anchorIcon: ImageView
    private val btnUserNext: ImageButton
    private val bottomTouchWrap: FrameLayout
    private val btnScrollBottom: ImageButton
    private val jumpBadgeTv: TextView
    private val dropHintRing: View

    private var activePulseAnim: ValueAnimator? = null
    private var activePulseCleanup: (() -> Unit)? = null
    private var pendingFlipPreDraw: ViewTreeObserver.OnPreDrawListener? = null
    private var windowFocusVto: ViewTreeObserver? = null
    private var pendingRefreshPosted = false
    private var pendingWakeOnRefresh = false
    private var pendingRelayoutPosted = false
    private var pendingViewportStateSync = false
    private var zeroSizeRelayoutAttempts = 0
    private var pendingJumpPostRunnable: Runnable? = null

    private val deferredRefreshRunnable = Runnable {
        pendingRefreshPosted = false
        if (disposed) {
            pendingWakeOnRefresh = false
            return@Runnable
        }
        if (isLayoutInProgress()) {
            scheduleDeferredRefresh(wakeOnRun = pendingWakeOnRefresh)
            return@Runnable
        }
        val shouldWake = pendingWakeOnRefresh
        pendingWakeOnRefresh = false
        refreshVisibilityAndBounds()
        if (shouldWake && dockHasVisibleControls) {
            wakeDock()
        }
    }

    private val deferredRelayoutRunnable = Runnable {
        pendingRelayoutPosted = false
        if (disposed) return@Runnable
        if (!hasZeroSizedVisibleControl()) {
            if (dockRow.width > 0 && dockRow.height > 0 &&
                dockColumn.width > 0 && dockColumn.height > 0
            ) {
                zeroSizeRelayoutAttempts = 0
            }
            return@Runnable
        }
        if (hostFrame.width <= 0 || hostFrame.height <= 0) return@Runnable
        if (isLayoutInProgress()) {
            scheduleDeferredRefresh()
            return@Runnable
        }
        if (zeroSizeRelayoutAttempts >= MAX_ZERO_SIZE_RELAYOUT_ATTEMPTS) return@Runnable
        zeroSizeRelayoutAttempts++
        if (userNavCapsule.visibility == View.VISIBLE &&
            (userNavCapsule.width == 0 || userNavCapsule.height == 0)
        ) {
            userNavCapsule.requestLayout()
        }
        if (bottomTouchWrap.visibility == View.VISIBLE &&
            (bottomTouchWrap.width == 0 || bottomTouchWrap.height == 0)
        ) {
            bottomTouchWrap.requestLayout()
        }
        dockColumn.requestLayout()
        dockRow.requestLayout()
    }

    private val recyclerLayoutChangeListener = View.OnLayoutChangeListener { _, l, t, r, b, oldL, oldT, oldR, oldB ->
        if (disposed) return@OnLayoutChangeListener
        if (l != oldL || t != oldT || r != oldR || b != oldB ||
            hasZeroSizedVisibleControl() || pendingViewportStateSync
        ) {
            scheduleDeferredRefresh()
        }
    }

    private val windowFocusChangeListener = ViewTreeObserver.OnWindowFocusChangeListener { hasFocus ->
        if (disposed || !hasFocus) return@OnWindowFocusChangeListener
        scheduleDeferredRefresh(wakeOnRun = true)
    }

    private val bottomTouchLayoutListener = View.OnLayoutChangeListener { _, _, _, _, _, _, _, _, _ ->
        if (disposed) return@OnLayoutChangeListener
        val w = bottomTouchWrap.width
        val h = bottomTouchWrap.height
        if (w > 0 && h > 0 && btnScrollBottom.width > 0 && btnScrollBottom.height > 0) {
            bottomTouchWrap.touchDelegate = TouchDelegate(Rect(0, 0, w, h), btnScrollBottom)
        }
    }

    private val hostAttachListener = object : View.OnAttachStateChangeListener {
        override fun onViewAttachedToWindow(v: View) = Unit
        override fun onViewDetachedFromWindow(v: View) {
            destroy()
        }
    }

    private val idleFadeRunnable = Runnable {
        if (disposed) return@Runnable
        dockColumn.animate().cancel()
        dockColumn.animate()
            .alpha(IDLE_ALPHA)
            .setDuration(FADE_ANIM_MS)
            .start()
    }

    private val hideBadgeRunnable = Runnable {
        if (disposed) return@Runnable
        jumpBadgeTv.animate().cancel()
        jumpBadgeTv.animate()
            .alpha(0f)
            .setDuration(180L)
            .withEndAction {
                if (!disposed) jumpBadgeTv.visibility = View.GONE
            }
            .start()
    }

    private val scrollListener = object : RecyclerView.OnScrollListener() {
        override fun onScrollStateChanged(rv: RecyclerView, newState: Int) {
            if (disposed) return
            if (newState != RecyclerView.SCROLL_STATE_IDLE) {
                wakeDock()
            } else {
                scheduleIdleFade()
            }
        }

        override fun onScrolled(rv: RecyclerView, dx: Int, dy: Int) {
            if (disposed) return
            if (dy != 0) wakeDock()
            refreshVisibilityAndBounds()
        }
    }

    private val lifecycleObserver = object : DefaultLifecycleObserver {
        override fun onDestroy(owner: LifecycleOwner) {
            destroy()
        }
    }

    init {
        val isDark = ThemeHelper.isNightMode(context)
        val surfaceColor = ContextCompat.getColor(context, R.color.bg_surface)
        val borderColor = ContextCompat.getColor(context, R.color.border_subtle)
        val iconPrimary = ContextCompat.getColor(context, R.color.icon_primary)
        val accentBlue = ContextCompat.getColor(context, R.color.accent_blue_text)

        // Opposite-side dashed landing hint ring (visible only while swiping past threshold)
        dropHintRing = View(context).apply {
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 22f * dp
                setColor(Color.TRANSPARENT)
                setStroke((2 * dp).roundToInt(), accentBlue, 6f * dp, 4f * dp)
            }
            visibility = View.GONE
        }
        hostFrame.addView(
            dropHintRing,
            FrameLayout.LayoutParams((44 * dp).toInt(), (110 * dp).toInt()).apply {
                gravity = oppositeGravity()
                bottomMargin = (DOCK_BOTTOM_MARGIN_DP * dp).toInt()
                marginStart = (DOCK_SIDE_MARGIN_DP * dp).toInt()
                marginEnd = (DOCK_SIDE_MARGIN_DP * dp).toInt()
            }
        )

        // Container holding [jumpBadgeTv, dockColumn] (order flips cleanly with left/right dock side)
        dockRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.BOTTOM
            clipChildren = false
            clipToPadding = false
        }

        // Inward-sliding "我 3 / 12" jump counter pill (light #EFF6FF/#1D4ED8, dark #1E293B/#60A5FA)
        jumpBadgeTv = TextView(context).apply {
            textSize = 11.5f
            setTypeface(typeface, Typeface.BOLD)
            fontFeatureSettings = "tnum"
            setTextColor(if (isDark) Color.parseColor("#60A5FA") else Color.parseColor("#1D4ED8"))
            background = GradientDrawable().apply {
                cornerRadius = 999f * dp
                setColor(if (isDark) Color.parseColor("#1E293B") else Color.parseColor("#EFF6FF"))
                setStroke(max(1, dp.roundToInt()), if (isDark) Color.parseColor("#334155") else Color.parseColor("#BFDBFE"))
            }
            elevation = 3f * dp
            setPadding((10 * dp).toInt(), (5 * dp).toInt(), (10 * dp).toInt(), (5 * dp).toInt())
            visibility = View.GONE
            alpha = 0f
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_YES
        }

        dockColumn = SwipeInterceptDockColumn(context).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_HORIZONTAL
            minimumWidth = (48 * dp).toInt()
            clipChildren = false
            clipToPadding = false
        }

        // Upper capsule: prev (44dp) + minimal user anchor (18dp) + next (44dp)
        userNavCapsule = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_HORIZONTAL
            background = GradientDrawable().apply {
                cornerRadius = 22f * dp
                setColor(surfaceColor)
                setStroke(max(1, dp.roundToInt()), borderColor)
            }
            elevation = 4f * dp
            visibility = View.GONE
        }

        btnUserPrev = ImageButton(context).apply {
            setImageResource(R.drawable.ic_nav_user_prev)
            imageTintList = ColorStateList.valueOf(iconPrimary)
            background = createCircleRipple(isDark, 22f * dp)
            contentDescription = "跳转到上一条我的消息"
            setOnClickListener {
                wakeDock()
                performUserJump(-1)
            }
        }
        anchorIcon = ImageView(context).apply {
            setImageResource(R.drawable.ic_nav_user_anchor)
            imageTintList = ColorStateList.valueOf(accentBlue)
            scaleType = ImageView.ScaleType.CENTER
            contentDescription = "我的消息导航，长按可切换左右停靠"
            isClickable = true
            isLongClickable = true
            setOnLongClickListener {
                flipDockSide(showToast = true)
                true
            }
        }
        btnUserNext = ImageButton(context).apply {
            setImageResource(R.drawable.ic_nav_user_next)
            imageTintList = ColorStateList.valueOf(iconPrimary)
            background = createCircleRipple(isDark, 22f * dp)
            contentDescription = "跳转到下一条我的消息"
            setOnClickListener {
                wakeDock()
                performUserJump(+1)
            }
        }

        userNavCapsule.addView(btnUserPrev, LinearLayout.LayoutParams((44 * dp).toInt(), (44 * dp).toInt()))
        userNavCapsule.addView(anchorIcon, LinearLayout.LayoutParams((44 * dp).toInt(), (18 * dp).toInt()))
        userNavCapsule.addView(btnUserNext, LinearLayout.LayoutParams((44 * dp).toInt(), (44 * dp).toInt()))

        // Bottom circular "scroll to bottom" button (44dp visual, 48dp touch delegate)
        bottomTouchWrap = FrameLayout(context).apply {
            clipChildren = false
            clipToPadding = false
            visibility = View.GONE
        }
        btnScrollBottom = ImageButton(context).apply {
            setImageResource(R.drawable.ic_nav_scroll_bottom)
            imageTintList = ColorStateList.valueOf(iconPrimary)
            background = RippleDrawable(
                ColorStateList.valueOf(if (isDark) Color.argb(46, 255, 255, 255) else Color.argb(28, 37, 99, 235)),
                GradientDrawable().apply {
                    shape = GradientDrawable.OVAL
                    setColor(surfaceColor)
                    setStroke(max(1, dp.roundToInt()), borderColor)
                },
                GradientDrawable().apply {
                    shape = GradientDrawable.OVAL
                    setColor(Color.WHITE)
                }
            )
            elevation = 4f * dp
            contentDescription = "回到底部，长按可切换左右停靠"
            setOnClickListener {
                wakeDock()
                onScrollToBottom()
            }
            setOnLongClickListener {
                flipDockSide(showToast = true)
                true
            }
        }
        bottomTouchWrap.addView(
            btnScrollBottom,
            FrameLayout.LayoutParams((44 * dp).toInt(), (44 * dp).toInt()).apply {
                gravity = Gravity.CENTER
            }
        )
        // Expand scroll-bottom touch hit rect to full 48x48dp whenever bottomTouchWrap lays out (handles initial GONE)
        bottomTouchWrap.addOnLayoutChangeListener(bottomTouchLayoutListener)

        dockColumn.addView(
            userNavCapsule,
            LinearLayout.LayoutParams((44 * dp).toInt(), ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        dockColumn.addView(
            bottomTouchWrap,
            LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                topMargin = (6 * dp).toInt()
            }
        )

        registerAccessibilityFlipAction(btnScrollBottom)
        registerAccessibilityFlipAction(anchorIcon)

        rebuildDockRowOrder()
        hostFrame.addView(
            dockRow,
            FrameLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                gravity = currentGravity()
                bottomMargin = (DOCK_BOTTOM_MARGIN_DP * dp).toInt()
                marginStart = (DOCK_SIDE_MARGIN_DP * dp).toInt()
                marginEnd = (DOCK_SIDE_MARGIN_DP * dp).toInt()
            }
        )

        recyclerView.addOnScrollListener(scrollListener)
        recyclerView.addOnLayoutChangeListener(recyclerLayoutChangeListener)
        val hostVto = hostFrame.viewTreeObserver
        if (hostVto.isAlive) {
            hostVto.addOnWindowFocusChangeListener(windowFocusChangeListener)
            windowFocusVto = hostVto
        }
        if (lifecycleOwner != null) {
            lifecycleOwner.lifecycle.addObserver(lifecycleObserver)
        } else {
            hostFrame.addOnAttachStateChangeListener(hostAttachListener)
        }
        refreshVisibilityAndBounds()
    }

    private var dockHasVisibleControls = false

    fun getDockSide(): ChatNavDockSide = dockSide

    /**
     * Updates the current list of adapter positions corresponding to REAL human user messages
     * (excluding folded Agent protocol messages).
     */
    fun updateRealUserMessagePositions(positions: List<Int>) {
        if (disposed) return
        realUserIndices = positions
        refreshVisibilityAndBounds()
        scheduleDeferredRefresh()
    }

    fun refreshVisibilityAndBounds() {
        if (disposed) return
        if (isLayoutInProgress()) {
            scheduleDeferredRefresh()
            return
        }

        val canScrollUp = recyclerView.canScrollVertically(-1)
        val canScrollDown = recyclerView.canScrollVertically(1)
        val scrollable = canScrollUp || canScrollDown

        val showUserNav = realUserIndices.size >= 2 && scrollable
        val nextUserNavVis = if (showUserNav) View.VISIBLE else View.GONE
        if (userNavCapsule.visibility != nextUserNavVis) {
            userNavCapsule.visibility = nextUserNavVis
        }
        val nextBottomVis = if (canScrollDown) View.VISIBLE else View.GONE
        if (bottomTouchWrap.visibility != nextBottomVis) {
            bottomTouchWrap.visibility = nextBottomVis
            syncJumpBadgeBottomMargin()
        }

        val anyVisibleNow = showUserNav || nextBottomVis == View.VISIBLE
        if (!dockHasVisibleControls && anyVisibleNow) {
            scheduleIdleFade()
        }
        dockHasVisibleControls = anyVisibleNow

        if (hasZeroSizedVisibleControl()) {
            if (hostFrame.width > 0 && hostFrame.height > 0) {
                scheduleZeroSizeRelayout()
            }
        } else if ((dockRow.width > 0 && dockRow.height > 0 &&
                dockColumn.width > 0 && dockColumn.height > 0) || !anyVisibleNow
        ) {
            zeroSizeRelayoutAttempts = 0
        }

        if (showUserNav) {
            val lm = recyclerView.layoutManager as? LinearLayoutManager
            val state = lm?.let { resolveViewportState(it, canScrollUp, canScrollDown) }
            if (state != null) {
                pendingViewportStateSync = false
                setNavButtonEnabled(btnUserPrev, state.canPrev)
                setNavButtonEnabled(btnUserNext, state.canNext)
            } else {
                // When firstVis == RecyclerView.NO_POSITION (state == null), skip overwriting
                // button enabled state and wait for OnLayoutChangeListener once layout settles.
                pendingViewportStateSync = true
            }
        } else {
            pendingViewportStateSync = false
        }
    }

    fun flipDockSide(showToast: Boolean = false) {
        if (disposed) return
        val prevLeft = dockRow.left
        val hadLayout = dockRow.width > 0
        val priorTx = dockRow.translationX

        val nextSide = dockSide.flipped()
        dockSide = nextSide
        prefs.edit().putString(ChatNavDockSide.PREF_KEY, nextSide.prefValue).apply()

        dockColumn.performHapticFeedback(HapticFeedbackConstants.CLOCK_TICK)
        dropHintRing.visibility = View.GONE
        dockRow.animate().cancel()
        dockRow.translationX = 0f

        rebuildDockRowOrder()
        (dockRow.layoutParams as? FrameLayout.LayoutParams)?.let { lp ->
            lp.gravity = currentGravity()
            dockRow.layoutParams = lp
        }
        (dropHintRing.layoutParams as? FrameLayout.LayoutParams)?.let { lp ->
            lp.gravity = oppositeGravity()
            dropHintRing.layoutParams = lp
        }

        // Smooth 220ms horizontal glide from previous edge to new edge
        if (hadLayout) {
            clearPendingFlipPreDraw()
            val vto = dockRow.viewTreeObserver
            if (vto.isAlive) {
                val listener = object : ViewTreeObserver.OnPreDrawListener {
                    override fun onPreDraw(): Boolean {
                        clearPendingFlipPreDraw()
                        if (disposed) return true
                        val deltaX = (prevLeft - dockRow.left).toFloat() + priorTx
                        if (abs(deltaX) > 1f) {
                            dockRow.translationX = deltaX
                            dockRow.animate()
                                .translationX(0f)
                                .setDuration(FLIP_SLIDE_ANIM_MS)
                                .setInterpolator(DecelerateInterpolator())
                                .start()
                        }
                        return true
                    }
                }
                pendingFlipPreDraw = listener
                vto.addOnPreDrawListener(listener)
            }
        }

        wakeDock()
        if (showToast) {
            val act = context as? Activity
            if (act == null || (!act.isFinishing && !act.isDestroyed)) {
                val sideName = if (nextSide == ChatNavDockSide.LEFT) "左侧" else "右侧"
                Toast.makeText(context, "已切换至${sideName}停靠（可横滑或长按切回）", Toast.LENGTH_SHORT).show()
            }
        }
    }

    /**
     * Applies a 1.2s gentle accent outline pulse on the jumped-to user message bubble.
     * Auto-restores immediately on view detach/recycling so outline never leaks onto reused ViewHolders.
     */
    fun pulseUserBubbleView(targetView: View) {
        if (disposed || !targetView.isAttachedToWindow) return
        activePulseAnim?.cancel()
        activePulseCleanup?.invoke()

        val accent = ContextCompat.getColor(context, R.color.accent_blue)
        val originalFg = targetView.foreground
        val r16 = 16f * dp
        val r4 = 4f * dp
        val outlineDrawable = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            if (targetView.id == R.id.boxUserBubble) {
                cornerRadii = floatArrayOf(r16, r16, r16, r16, r4, r4, r16, r16)
            } else {
                cornerRadius = 14f * dp
            }
            setColor(Color.TRANSPARENT)
            setStroke((2 * dp).roundToInt(), accent)
        }
        targetView.foreground = outlineDrawable

        var restored = false
        var animRef: ValueAnimator? = null
        lateinit var detachListener: View.OnAttachStateChangeListener
        lateinit var cleanupRef: () -> Unit

        fun restoreOnce() {
            if (restored) return
            restored = true
            targetView.removeOnAttachStateChangeListener(detachListener)
            if (targetView.foreground === outlineDrawable) {
                targetView.foreground = originalFg
            }
            if (activePulseCleanup === cleanupRef) {
                activePulseCleanup = null
            }
            if (activePulseAnim === animRef) {
                activePulseAnim = null
            }
        }

        cleanupRef = {
            animRef?.cancel()
            restoreOnce()
        }
        detachListener = object : View.OnAttachStateChangeListener {
            override fun onViewAttachedToWindow(v: View) = Unit
            override fun onViewDetachedFromWindow(v: View) {
                cleanupRef()
            }
        }
        targetView.addOnAttachStateChangeListener(detachListener)
        activePulseCleanup = cleanupRef

        animRef = ValueAnimator.ofInt(255, 0).apply {
            duration = PULSE_DURATION_MS
            interpolator = DecelerateInterpolator()
            addUpdateListener { anim ->
                if (!restored) {
                    outlineDrawable.alpha = anim.animatedValue as Int
                    targetView.invalidate()
                }
            }
            addListener(object : AnimatorListenerAdapter() {
                override fun onAnimationEnd(animation: Animator) = restoreOnce()
                override fun onAnimationCancel(animation: Animator) = restoreOnce()
            })
        }
        activePulseAnim = animRef
        animRef.start()
    }

    fun destroy() {
        if (disposed) return
        disposed = true
        clearPendingFlipPreDraw()
        mainHandler.removeCallbacks(idleFadeRunnable)
        mainHandler.removeCallbacks(hideBadgeRunnable)
        hostFrame.removeCallbacks(deferredRefreshRunnable)
        dockRow.removeCallbacks(deferredRelayoutRunnable)
        pendingJumpPostRunnable?.let { recyclerView.removeCallbacks(it) }
        pendingJumpPostRunnable = null
        pendingRefreshPosted = false
        pendingWakeOnRefresh = false
        pendingRelayoutPosted = false
        pendingViewportStateSync = false
        zeroSizeRelayoutAttempts = 0
        dockRow.animate().cancel()
        dockColumn.animate().cancel()
        jumpBadgeTv.animate().cancel()
        activePulseCleanup?.invoke()
        activePulseAnim?.cancel()
        activePulseAnim = null
        activePulseCleanup = null
        bottomTouchWrap.removeOnLayoutChangeListener(bottomTouchLayoutListener)
        recyclerView.removeOnLayoutChangeListener(recyclerLayoutChangeListener)
        val currentHostVto = hostFrame.viewTreeObserver
        if (currentHostVto.isAlive) {
            currentHostVto.removeOnWindowFocusChangeListener(windowFocusChangeListener)
        }
        val savedVto = windowFocusVto
        windowFocusVto = null
        if (savedVto != null && savedVto !== currentHostVto && savedVto.isAlive) {
            savedVto.removeOnWindowFocusChangeListener(windowFocusChangeListener)
        }
        hostFrame.removeOnAttachStateChangeListener(hostAttachListener)
        recyclerView.removeOnScrollListener(scrollListener)
        lifecycleOwner?.lifecycle?.removeObserver(lifecycleObserver)
        hostFrame.removeView(dockRow)
        hostFrame.removeView(dropHintRing)
    }

    private fun isLayoutInProgress(): Boolean =
        recyclerView.isInLayout || recyclerView.isComputingLayout ||
            hostFrame.isInLayout || dockRow.isInLayout

    private fun hasZeroSizedVisibleControl(): Boolean {
        val userVisible = userNavCapsule.visibility == View.VISIBLE
        val bottomVisible = bottomTouchWrap.visibility == View.VISIBLE
        if (!userVisible && !bottomVisible) return false
        val userZero = userVisible && (userNavCapsule.width == 0 || userNavCapsule.height == 0)
        val bottomZero = bottomVisible && (bottomTouchWrap.width == 0 || bottomTouchWrap.height == 0)
        val containerZero = dockRow.width == 0 || dockRow.height == 0 ||
            dockColumn.width == 0 || dockColumn.height == 0
        return userZero || bottomZero || containerZero
    }

    private fun scheduleDeferredRefresh(wakeOnRun: Boolean = false) {
        if (disposed) return
        if (wakeOnRun) pendingWakeOnRefresh = true
        if (pendingRefreshPosted) return
        pendingRefreshPosted = true
        hostFrame.post(deferredRefreshRunnable)
    }

    private fun scheduleZeroSizeRelayout() {
        if (disposed || pendingRelayoutPosted) return
        if (zeroSizeRelayoutAttempts >= MAX_ZERO_SIZE_RELAYOUT_ATTEMPTS) return
        pendingRelayoutPosted = true
        dockRow.post(deferredRelayoutRunnable)
    }

    private fun resolveViewportState(
        lm: LinearLayoutManager,
        canScrollUp: Boolean,
        canScrollDown: Boolean
    ): ChatNavViewportState? {
        val firstVis = lm.findFirstVisibleItemPosition()
        val lastVis = lm.findLastVisibleItemPosition()
        if (firstVis == RecyclerView.NO_POSITION || lastVis == RecyclerView.NO_POSITION || lastVis < firstVis) {
            return null
        }
        val visibleUserTops = HashMap<Int, Int>()
        for (uPos in realUserIndices) {
            if (uPos in firstVis..lastVis) {
                val child = lm.findViewByPosition(uPos)
                if (child != null) {
                    visibleUserTops[uPos] = child.top
                }
            }
        }
        val refTopPx = recyclerView.paddingTop + (JUMP_TOP_OFFSET_DP * dp).roundToInt()
        val epsPx = (VIEWPORT_EPS_DP * dp).roundToInt()
        return ChatNavViewportResolver.resolve(
            userIndices = realUserIndices,
            firstVis = firstVis,
            lastVis = lastVis,
            visibleUserTops = visibleUserTops,
            refTopPx = refTopPx,
            epsPx = epsPx,
            canScrollUp = canScrollUp,
            canScrollDown = canScrollDown
        )
    }

    private fun performUserJump(direction: Int) {
        if (disposed) return
        val canScrollUp = recyclerView.canScrollVertically(-1)
        val canScrollDown = recyclerView.canScrollVertically(1)
        if ((direction < 0 && !canScrollUp) || (direction > 0 && !canScrollDown)) {
            refreshVisibilityAndBounds()
            return
        }
        val lm = recyclerView.layoutManager as? LinearLayoutManager
        if (lm == null) {
            refreshVisibilityAndBounds()
            return
        }
        val state = resolveViewportState(lm, canScrollUp, canScrollDown)
        if (state == null) {
            scheduleDeferredRefresh()
            return
        }

        val targetPos = state.targetAdapterPos(realUserIndices, direction)
        val ordinal = state.targetOrdinal(realUserIndices, direction)
        val total = realUserIndices.size
        if (targetPos < 0 || ordinal <= 0) {
            if (direction < 0 && total > 0) {
                showJumpBadge("已到当前最早 (1/$total)")
            }
            refreshVisibilityAndBounds()
            return
        }

        val topOffsetPx = (JUMP_TOP_OFFSET_DP * dp).roundToInt()
        lm.scrollToPositionWithOffset(targetPos, topOffsetPx)

        showJumpBadge(ChatUserNavLogic.formatJumpBadge(ordinal, total))
        setNavButtonEnabled(btnUserPrev, ordinal > 1)
        setNavButtonEnabled(btnUserNext, ordinal < total)
        onUserJumpRequested?.invoke(targetPos, ordinal, total)

        pendingJumpPostRunnable?.let { recyclerView.removeCallbacks(it) }
        val postRunnable = Runnable {
            pendingJumpPostRunnable = null
            if (disposed) return@Runnable
            recyclerView.findViewHolderForAdapterPosition(targetPos)?.itemView?.let { itemV ->
                val bubbleTarget = itemV.findViewById<View>(R.id.boxUserBubble)
                    ?.takeIf { it.visibility == View.VISIBLE }
                    ?: itemV
                pulseUserBubbleView(bubbleTarget)
            }
            refreshVisibilityAndBounds()
        }
        pendingJumpPostRunnable = postRunnable
        recyclerView.post(postRunnable)
    }

    private fun showJumpBadge(label: String) {
        if (disposed || label.isEmpty()) return
        mainHandler.removeCallbacks(hideBadgeRunnable)
        jumpBadgeTv.animate().cancel()
        jumpBadgeTv.text = label
        jumpBadgeTv.visibility = View.VISIBLE
        val startShift = if (dockSide == ChatNavDockSide.RIGHT) 10f * dp else -10f * dp
        if (jumpBadgeTv.alpha < 0.2f) {
            jumpBadgeTv.translationX = startShift
        }
        jumpBadgeTv.animate()
            .alpha(1f)
            .translationX(0f)
            .setDuration(150L)
            .start()
        mainHandler.postDelayed(hideBadgeRunnable, BADGE_HOLD_MS)
    }

    private fun wakeDock() {
        if (disposed) return
        mainHandler.removeCallbacks(idleFadeRunnable)
        if (dockColumn.alpha < 0.99f) {
            dockColumn.animate().cancel()
            dockColumn.animate()
                .alpha(1f)
                .setDuration(RESTORE_ANIM_MS)
                .start()
        }
        scheduleIdleFade()
    }

    private fun scheduleIdleFade() {
        if (disposed) return
        mainHandler.removeCallbacks(idleFadeRunnable)
        mainHandler.postDelayed(idleFadeRunnable, IDLE_FADE_MS)
    }

    private fun setNavButtonEnabled(btn: ImageButton, enabled: Boolean) {
        btn.isEnabled = enabled
        btn.alpha = if (enabled) 1f else DISABLED_BUTTON_ALPHA
    }

    private fun currentGravity(): Int =
        Gravity.BOTTOM or if (dockSide == ChatNavDockSide.LEFT) Gravity.START else Gravity.END

    private fun oppositeGravity(): Int =
        Gravity.BOTTOM or if (dockSide == ChatNavDockSide.LEFT) Gravity.END else Gravity.START

    private fun computeJumpBadgeBottomMarginPx(): Int {
        val marginDp = if (bottomTouchWrap.visibility == View.VISIBLE) {
            BADGE_MARGIN_WITH_BOTTOM_DP
        } else {
            BADGE_MARGIN_WITHOUT_BOTTOM_DP
        }
        return (marginDp * dp).roundToInt()
    }

    private fun syncJumpBadgeBottomMargin() {
        val lp = jumpBadgeTv.layoutParams as? LinearLayout.LayoutParams ?: return
        val targetBottom = computeJumpBadgeBottomMarginPx()
        if (lp.bottomMargin != targetBottom) {
            lp.bottomMargin = targetBottom
            jumpBadgeTv.layoutParams = lp
        }
    }

    private fun clearPendingFlipPreDraw() {
        val listener = pendingFlipPreDraw ?: return
        pendingFlipPreDraw = null
        val vto = dockRow.viewTreeObserver
        if (vto.isAlive) {
            vto.removeOnPreDrawListener(listener)
        }
    }

    private fun rebuildDockRowOrder() {
        dockRow.removeAllViews()
        val badgeLp = LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = computeJumpBadgeBottomMarginPx()
            if (dockSide == ChatNavDockSide.RIGHT) marginEnd = (8 * dp).toInt() else marginStart = (8 * dp).toInt()
        }
        val colLp = LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        if (dockSide == ChatNavDockSide.RIGHT) {
            // Right dock: badge slides out to the LEFT (inward toward chat center)
            dockRow.addView(jumpBadgeTv, badgeLp)
            dockRow.addView(dockColumn, colLp)
        } else {
            // Left dock: badge slides out to the RIGHT (inward toward chat center)
            dockRow.addView(dockColumn, colLp)
            dockRow.addView(jumpBadgeTv, badgeLp)
        }
    }

    private fun registerAccessibilityFlipAction(target: View) {
        ViewCompat.addAccessibilityAction(target, "切换导航按钮到左侧或右侧") { _, _ ->
            flipDockSide(showToast = true)
            true
        }
    }

    /**
     * Dock column container that intercepts strict horizontal swipes toward the opposite edge
     * (`|dx| > touchSlop && |dx| > |dy| * 1.5f && towardOpposite`), automatically dispatching
     * `ACTION_CANCEL` to children so long-press and ripple never double-trigger on >500ms drags.
     */
    private inner class SwipeInterceptDockColumn(context: Context) : LinearLayout(context) {
        private var downRawX = 0f
        private var downRawY = 0f
        private var swiping = false
        private var crossedThreshold = false
        private val thresholdPx = SWIPE_THRESHOLD_DP * dp

        override fun onInterceptTouchEvent(ev: MotionEvent): Boolean {
            if (disposed) return false
            when (ev.actionMasked) {
                MotionEvent.ACTION_DOWN -> {
                    wakeDock()
                    downRawX = ev.rawX
                    downRawY = ev.rawY
                    swiping = false
                    crossedThreshold = false
                    return false
                }
                MotionEvent.ACTION_MOVE -> {
                    val dx = ev.rawX - downRawX
                    val dy = ev.rawY - downRawY
                    val towardOpposite = (dockSide == ChatNavDockSide.RIGHT && dx < 0f) ||
                        (dockSide == ChatNavDockSide.LEFT && dx > 0f)
                    if (!swiping && abs(dx) > touchSlop && abs(dx) > abs(dy) * 1.5f && towardOpposite) {
                        swiping = true
                        parent?.requestDisallowInterceptTouchEvent(true)
                        return true
                    }
                    return false
                }
                MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                    swiping = false
                    crossedThreshold = false
                    return false
                }
            }
            return false
        }

        @SuppressLint("ClickableViewAccessibility")
        override fun onTouchEvent(ev: MotionEvent): Boolean {
            if (disposed) return false
            when (ev.actionMasked) {
                MotionEvent.ACTION_DOWN -> {
                    wakeDock()
                    downRawX = ev.rawX
                    downRawY = ev.rawY
                    swiping = false
                    crossedThreshold = false
                    return true
                }
                MotionEvent.ACTION_MOVE -> {
                    val dx = ev.rawX - downRawX
                    val dy = ev.rawY - downRawY
                    val towardOpposite = (dockSide == ChatNavDockSide.RIGHT && dx < 0f) ||
                        (dockSide == ChatNavDockSide.LEFT && dx > 0f)
                    if (!swiping && abs(dx) > touchSlop && abs(dx) > abs(dy) * 1.5f && towardOpposite) {
                        swiping = true
                        parent?.requestDisallowInterceptTouchEvent(true)
                    }
                    if (swiping) {
                        // Lock Y axis; apply bounded elastic horizontal translation
                        dockRow.translationX = dx.coerceIn(-48f * dp, 48f * dp)
                        val nowCrossed = abs(dx) >= thresholdPx && towardOpposite
                        if (nowCrossed && !crossedThreshold) {
                            crossedThreshold = true
                            performHapticFeedback(HapticFeedbackConstants.CLOCK_TICK)
                            dropHintRing.visibility = View.VISIBLE
                        } else if (!nowCrossed && crossedThreshold) {
                            crossedThreshold = false
                            dropHintRing.visibility = View.GONE
                        }
                        return true
                    }
                    return false
                }
                MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                    if (swiping) {
                        parent?.requestDisallowInterceptTouchEvent(false)
                        dropHintRing.visibility = View.GONE
                        val shouldFlip = ev.actionMasked == MotionEvent.ACTION_UP && crossedThreshold
                        swiping = false
                        crossedThreshold = false
                        if (shouldFlip) {
                            flipDockSide(showToast = true)
                        } else {
                            dockRow.animate().translationX(0f).setDuration(180L).start()
                        }
                        return true
                    }
                    return false
                }
            }
            return super.onTouchEvent(ev)
        }
    }

    private fun createCircleRipple(isDark: Boolean, radiusPx: Float): RippleDrawable {
        val mask = GradientDrawable().apply {
            cornerRadius = radiusPx
            setColor(Color.WHITE)
        }
        val rippleColor = ColorStateList.valueOf(
            if (isDark) Color.argb(44, 255, 255, 255) else Color.argb(28, 37, 99, 235)
        )
        return RippleDrawable(rippleColor, null, mask)
    }
}
