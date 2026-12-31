package io.qzz.ifly.agychat

import android.animation.ValueAnimator
import android.content.Context
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.DashPathEffect
import android.graphics.Matrix
import android.graphics.Paint
import android.graphics.RectF
import android.graphics.SweepGradient
import android.graphics.Typeface
import android.os.Build
import android.os.SystemClock
import android.provider.Settings
import android.util.AttributeSet
import android.view.View
import android.view.animation.LinearInterpolator
import androidx.appcompat.widget.AppCompatTextView
import androidx.core.content.ContextCompat
import androidx.core.graphics.ColorUtils
import io.qzz.ifly.agychat.data.SessionStateHelper
import kotlin.math.PI
import kotlin.math.cos
import kotlin.math.sin

private const val ORBIT_PERIOD_MS = 2000L
private const val PULSE_PERIOD_MS = 1800L
private const val REVIEW_PERIOD_MS = 2400L
private const val WAITING_PERIOD_MS = 4000L

enum class SessionVisualState {
    RUNNING,
    NEEDS_REVIEW,
    ERROR,
    WAITING,
    IDLE,
    TERM,
    HISTORY;

    val isFiveState: Boolean
        get() = this == RUNNING || this == NEEDS_REVIEW || this == ERROR || this == WAITING || this == IDLE

    val isAnimated: Boolean
        get() = this == RUNNING || this == NEEDS_REVIEW || this == WAITING

    companion object {
        fun resolve(runState: String, hasAgy: Boolean = true, isHistory: Boolean = false): SessionVisualState {
            if (isHistory) return HISTORY
            if (!hasAgy && runState != SessionStateHelper.STATE_NEEDS_REVIEW && runState != SessionStateHelper.STATE_ERROR) {
                return TERM
            }
            return when (runState) {
                SessionStateHelper.STATE_NEEDS_REVIEW -> NEEDS_REVIEW
                SessionStateHelper.STATE_ERROR -> ERROR
                SessionStateHelper.STATE_RUNNING -> RUNNING
                SessionStateHelper.STATE_WAITING -> WAITING
                else -> IDLE
            }
        }
    }
}

private val SEMI_BOLD_TYPEFACE: Typeface by lazy {
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
        Typeface.create(Typeface.SANS_SERIF, 600, false)
    } else {
        Typeface.DEFAULT_BOLD
    }
}

internal fun areSystemAnimatorsEnabled(context: Context): Boolean {
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
        return ValueAnimator.areAnimatorsEnabled()
    }
    return runCatching {
        Settings.Global.getFloat(context.contentResolver, Settings.Global.ANIMATOR_DURATION_SCALE, 1f) > 0f
    }.getOrDefault(true)
}

private fun reviewDoublePulseScale(t: Float): Float = when {
    t < 0.14f -> 1f + (t / 0.14f) * 0.22f
    t < 0.28f -> 1.22f - ((t - 0.14f) / 0.14f) * 0.27f
    t < 0.42f -> 0.95f + ((t - 0.28f) / 0.14f) * 0.23f
    t < 0.62f -> 1.18f - ((t - 0.42f) / 0.20f) * 0.18f
    else -> 1f
}

private fun reviewDoublePulseAlpha(t: Float): Int {
    val f = when {
        t < 0.14f -> 0.85f + (t / 0.14f) * 0.15f
        t < 0.28f -> 1.0f - ((t - 0.14f) / 0.14f) * 0.22f
        t < 0.42f -> 0.78f + ((t - 0.28f) / 0.14f) * 0.22f
        t < 0.62f -> 1.0f - ((t - 0.42f) / 0.20f) * 0.15f
        else -> 0.85f
    }
    return (f * 255f).toInt().coerceIn(0, 255)
}

private fun smoothBreathWave(nowMs: Long, periodMs: Long): Float {
    val phase = (nowMs % periodMs).toDouble() / periodMs.toDouble() * 2.0 * PI
    return (0.5 - 0.5 * cos(phase)).toFloat()
}

/**
 * Unified 5-state capsule badge aligned 1:1 with the Web UI:
 * - All 5 AI states (running / needs_review / error / waiting / idle) share one consistent
 *   full-pill skeleton: 1.5dp semantic border, left 6dp status dot, and 11sp SemiBold text.
 * - Zero heap allocations in [onDraw]; all paints, rects, matrices, and PathEffects are reused.
 * - Phase-synchronized across sibling RecyclerView rows via [SystemClock.uptimeMillis].
 * - Automatically starts/stops animations on attach/detach/visibility and respects system animator scale.
 */
class RunningOrbitBadgeView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null,
    defStyleAttr: Int = android.R.attr.textViewStyle
) : AppCompatTextView(context, attrs, defStyleAttr) {

    private val dp = resources.displayMetrics.density
    private val strokePx = 1.5f * dp
    private val termStrokePx = 1.0f * dp
    private val dotRadiusPx = 3f * dp
    private val dotGapPx = 5f * dp
    private val dotMarginStartPx = 7.5f * dp

    private val fiveStatePadStart = (dotMarginStartPx + dotRadiusPx * 2f + dotGapPx).toInt()
    private val fiveStatePadTop = (2.5f * dp).toInt()
    private val fiveStatePadEnd = (9f * dp).toInt()
    private val fiveStatePadBottom = (2.5f * dp).toInt()

    private val nonFivePadStart = (8f * dp).toInt()
    private val nonFivePadTop = (2.5f * dp).toInt()
    private val nonFivePadEnd = (8f * dp).toInt()
    private val nonFivePadBottom = (2.5f * dp).toInt()

    private val normalBgColor = ContextCompat.getColor(context, R.color.bg_badge)
    private val pillFillColor = ContextCompat.getColor(context, R.color.bg_card)
    private val borderSubtleColor = ContextCompat.getColor(context, R.color.border_subtle)
    private val textSecondaryColor = ContextCompat.getColor(context, R.color.text_secondary)
    private val textMutedColor = ContextCompat.getColor(context, R.color.text_muted)

    private val statusBlue = ContextCompat.getColor(context, R.color.status_blue)
    private val accentBlueText = ContextCompat.getColor(context, R.color.accent_blue_text)
    private val statusAmber = ContextCompat.getColor(context, R.color.status_amber)
    private val statusAmberText = ContextCompat.getColor(context, R.color.status_amber_text)
    private val statusRed = ContextCompat.getColor(context, R.color.status_red)
    private val statusRedText = ContextCompat.getColor(context, R.color.status_red_text)
    private val statusIndigo = ContextCompat.getColor(context, R.color.status_indigo)
    private val statusGreen = ContextCompat.getColor(context, R.color.status_green)
    private val statusGreenText = ContextCompat.getColor(context, R.color.status_green_text)

    private val isDarkTheme = ColorUtils.calculateLuminance(pillFillColor) <= 0.5

    private val fillPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
    }
    private val strokePaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.STROKE
        strokeWidth = strokePx
    }
    private val dashedStrokePaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.STROKE
        strokeWidth = strokePx
        pathEffect = DashPathEffect(floatArrayOf(3.5f * dp, 2.5f * dp), 0f)
    }
    private val glowStrokePaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.STROKE
        strokeWidth = 3.0f * dp
    }
    private val orbitPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.STROKE
        strokeWidth = strokePx
        strokeCap = Paint.Cap.ROUND
    }
    private val dotPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
    }
    private val dotHaloPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
    }

    private val drawRect = RectF()
    private val shaderMatrix = Matrix()
    private var sweepShader: SweepGradient? = null
    private var shaderWidth = 0
    private var shaderHeight = 0
    private var shaderColor = 0

    private var visualState: SessionVisualState = SessionVisualState.IDLE
    private var customRunningColor: Int = statusBlue
    private var aggregatedVisible = false
    private var animatorsEnabled = true
    private var animator: ValueAnimator? = null

    init {
        background = null
        includeFontPadding = false
        applyPaddingForState(visualState)
    }

    /**
     * Binds this capsule badge to the unified 5-state system (or non-AI term/history pills).
     */
    fun setSessionState(
        runState: String,
        label: String = SessionStateHelper.label(runState),
        hasAgy: Boolean = true,
        isHistory: Boolean = false
    ) {
        val nextVisual = SessionVisualState.resolve(runState, hasAgy, isHistory)
        val stateChanged = (visualState != nextVisual) || (nextVisual == SessionVisualState.RUNNING && customRunningColor != statusBlue)
        visualState = nextVisual
        if (nextVisual == SessionVisualState.RUNNING) {
            customRunningColor = statusBlue
            if (shaderColor != customRunningColor) {
                sweepShader = null
            }
        }

        val resolvedLabel = when (nextVisual) {
            SessionVisualState.HISTORY -> label.ifBlank { "历史" }
            SessionVisualState.TERM -> label.ifBlank { ">_ 终端" }
            else -> label.ifBlank { SessionStateHelper.label(runState) }
        }
        if (text?.toString() != resolvedLabel) {
            text = resolvedLabel
        }
        val targetTypeface = if (nextVisual.isFiveState) SEMI_BOLD_TYPEFACE else Typeface.DEFAULT
        if (typeface != targetTypeface) {
            typeface = targetTypeface
        }
        setTextColor(resolveTextColor(nextVisual))
        applyPaddingForState(nextVisual)

        if (nextVisual.isAnimated) {
            updateAnimatorState()
        } else {
            stopAnimation()
        }
        if (stateChanged) {
            invalidate()
        }
    }

    /** Backward-compatible overload kept for callers toggling running orbit directly. */
    fun setRunningOrbit(enabled: Boolean, color: Int = statusBlue) {
        val nextState = if (enabled) SessionVisualState.RUNNING else SessionVisualState.HISTORY
        val changed = (visualState != nextState) || (enabled && customRunningColor != color)
        visualState = nextState
        if (enabled) {
            customRunningColor = color
            if (shaderColor != customRunningColor) {
                sweepShader = null
            }
        }
        applyPaddingForState(nextState)
        if (nextState.isAnimated) {
            updateAnimatorState()
        } else {
            stopAnimation()
        }
        if (changed) {
            invalidate()
        }
    }

    private fun resolveTextColor(state: SessionVisualState): Int = when (state) {
        SessionVisualState.RUNNING -> accentBlueText
        SessionVisualState.NEEDS_REVIEW -> statusAmberText
        SessionVisualState.ERROR -> statusRedText
        SessionVisualState.WAITING -> statusIndigo
        SessionVisualState.IDLE -> statusGreenText
        SessionVisualState.TERM -> textSecondaryColor
        SessionVisualState.HISTORY -> textMutedColor
    }

    private fun applyPaddingForState(state: SessionVisualState) {
        val ps: Int
        val pt: Int
        val pe: Int
        val pb: Int
        if (state.isFiveState) {
            ps = fiveStatePadStart
            pt = fiveStatePadTop
            pe = fiveStatePadEnd
            pb = fiveStatePadBottom
        } else {
            ps = nonFivePadStart
            pt = nonFivePadTop
            pe = nonFivePadEnd
            pb = nonFivePadBottom
        }
        if (paddingLeft != ps || paddingTop != pt || paddingRight != pe || paddingBottom != pb) {
            setPadding(ps, pt, pe, pb)
        }
    }

    fun stopAnimation() {
        animator?.let {
            it.removeAllUpdateListeners()
            it.cancel()
        }
        animator = null
    }

    private fun updateAnimatorState() {
        animatorsEnabled = areSystemAnimatorsEnabled(context)
        val shouldRun = visualState.isAnimated && isAttachedToWindow && aggregatedVisible && animatorsEnabled
        if (!shouldRun) {
            stopAnimation()
            return
        }
        if (animator?.isRunning == true) return
        stopAnimation()
        animator = ValueAnimator.ofFloat(0f, 1f).apply {
            duration = ORBIT_PERIOD_MS
            repeatCount = ValueAnimator.INFINITE
            repeatMode = ValueAnimator.RESTART
            interpolator = LinearInterpolator()
            addUpdateListener { postInvalidateOnAnimation() }
            start()
        }
    }

    override fun onAttachedToWindow() {
        super.onAttachedToWindow()
        aggregatedVisible = isShown && windowVisibility == View.VISIBLE
        updateAnimatorState()
    }

    override fun onDetachedFromWindow() {
        aggregatedVisible = false
        stopAnimation()
        super.onDetachedFromWindow()
    }

    override fun onVisibilityAggregated(isVisible: Boolean) {
        super.onVisibilityAggregated(isVisible)
        aggregatedVisible = isVisible
        updateAnimatorState()
    }

    override fun onSizeChanged(w: Int, h: Int, oldw: Int, oldh: Int) {
        super.onSizeChanged(w, h, oldw, oldh)
        if (w != oldw || h != oldh) {
            sweepShader = null
        }
    }

    private fun ensureSweepShader(w: Int, h: Int): SweepGradient {
        val existing = sweepShader
        if (existing != null && shaderWidth == w && shaderHeight == h && shaderColor == customRunningColor) {
            return existing
        }
        val brightHead = ColorUtils.blendARGB(customRunningColor, Color.WHITE, if (isDarkTheme) 0.45f else 0.18f)
        val tailMid = ColorUtils.setAlphaComponent(customRunningColor, 0x8F)
        val colors = intArrayOf(
            Color.TRANSPARENT,
            Color.TRANSPARENT,
            tailMid,
            customRunningColor,
            brightHead,
            Color.TRANSPARENT
        )
        val positions = floatArrayOf(0f, 0.62f, 0.78f, 0.89f, 0.96f, 1f)
        return SweepGradient(w * 0.5f, h * 0.5f, colors, positions).also {
            sweepShader = it
            shaderWidth = w
            shaderHeight = h
            shaderColor = customRunningColor
        }
    }

    override fun onDraw(canvas: Canvas) {
        val w = width
        val h = height
        if (w > 0 && h > 0) {
            val now = SystemClock.uptimeMillis()
            val animOn = animatorsEnabled
            val dotCx = dotMarginStartPx + dotRadiusPx
            val dotCy = h * 0.5f

            when (visualState) {
                SessionVisualState.RUNNING -> {
                    val inset = strokePx * 0.5f
                    drawRect.set(inset, inset, w - inset, h - inset)
                    val radius = drawRect.height() * 0.5f

                    fillPaint.color = pillFillColor
                    canvas.drawRoundRect(drawRect, radius, radius, fillPaint)

                    strokePaint.strokeWidth = strokePx
                    strokePaint.color = ColorUtils.setAlphaComponent(customRunningColor, if (isDarkTheme) 0x48 else 0x3D)
                    canvas.drawRoundRect(drawRect, radius, radius, strokePaint)

                    val angle = if (animOn) {
                        (now % ORBIT_PERIOD_MS).toFloat() / ORBIT_PERIOD_MS.toFloat() * 360f
                    } else {
                        320f
                    }
                    val shader = ensureSweepShader(w, h)
                    shaderMatrix.setRotate(angle, w * 0.5f, h * 0.5f)
                    shader.setLocalMatrix(shaderMatrix)
                    orbitPaint.shader = shader
                    canvas.drawRoundRect(drawRect, radius, radius, orbitPaint)

                    val breathAlpha = if (animOn) {
                        val phase = (now % ORBIT_PERIOD_MS).toDouble() / ORBIT_PERIOD_MS.toDouble() * 2.0 * PI
                        val wave = 0.5 + 0.5 * sin(phase)
                        (115 + (140 * wave)).toInt().coerceIn(0, 255)
                    } else {
                        255
                    }
                    dotPaint.color = ColorUtils.setAlphaComponent(customRunningColor, breathAlpha)
                    canvas.drawCircle(dotCx, dotCy, dotRadiusPx, dotPaint)
                }

                SessionVisualState.NEEDS_REVIEW -> {
                    val inset = strokePx * 0.5f
                    drawRect.set(inset, inset, w - inset, h - inset)
                    val radius = drawRect.height() * 0.5f
                    val breath = if (animOn) smoothBreathWave(now, REVIEW_PERIOD_MS) else 0.5f

                    val baseFillAlpha = if (isDarkTheme) 38 else 26 // ~15% dark / ~10% light
                    fillPaint.color = ColorUtils.setAlphaComponent(statusAmber, (baseFillAlpha + (breath * 10f).toInt()).coerceIn(0, 255))
                    canvas.drawRoundRect(drawRect, radius, radius, fillPaint)

                    // Gentle inner/edge breathing aura strictly inside view bounds (never clipped).
                    if (animOn && breath > 0.05f) {
                        val glowInset = 1.5f * dp
                        drawRect.set(glowInset, glowInset, w - glowInset, h - glowInset)
                        val glowRadius = (drawRect.height() * 0.5f).coerceAtLeast(0f)
                        glowStrokePaint.color = ColorUtils.setAlphaComponent(statusAmber, (breath * 42f).toInt().coerceIn(0, 255))
                        canvas.drawRoundRect(drawRect, glowRadius, glowRadius, glowStrokePaint)
                        drawRect.set(inset, inset, w - inset, h - inset)
                    }

                    val borderAlpha = if (animOn) {
                        (117 + (138 * breath)).toInt().coerceIn(0, 255) // 0.46 .. 1.0
                    } else {
                        if (isDarkTheme) 190 else 170
                    }
                    strokePaint.strokeWidth = strokePx
                    strokePaint.color = ColorUtils.setAlphaComponent(statusAmber, borderAlpha)
                    canvas.drawRoundRect(drawRect, radius, radius, strokePaint)

                    val t = (now % REVIEW_PERIOD_MS).toFloat() / REVIEW_PERIOD_MS.toFloat()
                    val dotScale = if (animOn) reviewDoublePulseScale(t) else 1f
                    val dotAlpha = if (animOn) reviewDoublePulseAlpha(t) else 255
                    dotPaint.color = ColorUtils.setAlphaComponent(statusAmber, dotAlpha)
                    canvas.drawCircle(dotCx, dotCy, dotRadiusPx * dotScale, dotPaint)
                }

                SessionVisualState.ERROR -> {
                    val inset = strokePx * 0.5f
                    drawRect.set(inset, inset, w - inset, h - inset)
                    val radius = drawRect.height() * 0.5f

                    fillPaint.color = ColorUtils.setAlphaComponent(statusRed, if (isDarkTheme) 33 else 20) // ~13% / ~8%
                    canvas.drawRoundRect(drawRect, radius, radius, fillPaint)

                    strokePaint.strokeWidth = strokePx
                    strokePaint.color = ColorUtils.setAlphaComponent(statusRed, if (isDarkTheme) 153 else 138) // ~60% / ~54%
                    canvas.drawRoundRect(drawRect, radius, radius, strokePaint)

                    // Calm static red halo + crisp solid red dot (no jarring blink).
                    dotHaloPaint.color = ColorUtils.setAlphaComponent(statusRed, if (isDarkTheme) 72 else 56) // ~28% / ~22%
                    canvas.drawCircle(dotCx, dotCy, dotRadiusPx + 2.0f * dp, dotHaloPaint)
                    dotPaint.color = statusRed
                    canvas.drawCircle(dotCx, dotCy, dotRadiusPx, dotPaint)
                }

                SessionVisualState.WAITING -> {
                    val inset = strokePx * 0.5f
                    drawRect.set(inset, inset, w - inset, h - inset)
                    val radius = drawRect.height() * 0.5f

                    fillPaint.color = ColorUtils.setAlphaComponent(statusIndigo, if (isDarkTheme) 31 else 18) // ~12% / ~7%
                    canvas.drawRoundRect(drawRect, radius, radius, fillPaint)

                    dashedStrokePaint.color = ColorUtils.setAlphaComponent(statusIndigo, if (isDarkTheme) 133 else 117) // ~52% / ~46%
                    canvas.drawRoundRect(drawRect, radius, radius, dashedStrokePaint)

                    val dotAlpha = if (animOn) {
                        val wave = smoothBreathWave(now, WAITING_PERIOD_MS)
                        (89 + (153 * wave)).toInt().coerceIn(0, 255) // 0.35 .. 0.95
                    } else {
                        255
                    }
                    dotPaint.color = ColorUtils.setAlphaComponent(statusIndigo, dotAlpha)
                    canvas.drawCircle(dotCx, dotCy, dotRadiusPx, dotPaint)
                }

                SessionVisualState.IDLE -> {
                    val inset = strokePx * 0.5f
                    drawRect.set(inset, inset, w - inset, h - inset)
                    val radius = drawRect.height() * 0.5f

                    fillPaint.color = ColorUtils.setAlphaComponent(statusGreen, if (isDarkTheme) 26 else 15) // ~10% / ~6%
                    canvas.drawRoundRect(drawRect, radius, radius, fillPaint)

                    strokePaint.strokeWidth = strokePx
                    strokePaint.color = ColorUtils.setAlphaComponent(statusGreen, if (isDarkTheme) 87 else 77) // ~34% / ~30%
                    canvas.drawRoundRect(drawRect, radius, radius, strokePaint)

                    dotPaint.color = statusGreen
                    canvas.drawCircle(dotCx, dotCy, dotRadiusPx, dotPaint)
                }

                SessionVisualState.TERM -> {
                    val inset = termStrokePx * 0.5f
                    drawRect.set(inset, inset, w - inset, h - inset)
                    val radius = drawRect.height() * 0.5f

                    fillPaint.color = normalBgColor
                    canvas.drawRoundRect(drawRect, radius, radius, fillPaint)

                    strokePaint.strokeWidth = termStrokePx
                    strokePaint.color = borderSubtleColor
                    canvas.drawRoundRect(drawRect, radius, radius, strokePaint)
                }

                SessionVisualState.HISTORY -> {
                    drawRect.set(0f, 0f, w.toFloat(), h.toFloat())
                    val radius = drawRect.height() * 0.5f

                    fillPaint.color = normalBgColor
                    canvas.drawRoundRect(drawRect, radius, radius, fillPaint)
                }
            }
        }
        super.onDraw(canvas)
    }
}

/**
 * Unified 5-state status dot used in conversation cards (14dp box / 8dp core) and chat header (12dp box).
 * - running: 1.8s expanding blue radar ring
 * - needs_review: 2.4s amber double-beat pulse + double soft expanding ring
 * - error: calm static red core + soft red halo (no blink)
 * - waiting: 4.0s quiet indigo slow breathing dot
 * - idle: calm static solid green dot
 */
class StatusDotView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null,
    defStyleAttr: Int = 0
) : View(context, attrs, defStyleAttr) {

    private val dp = resources.displayMetrics.density
    private val coreRadiusPx = 4f * dp
    private val ringStrokePx = 1.4f * dp

    private val statusBlue = ContextCompat.getColor(context, R.color.status_blue)
    private val statusAmber = ContextCompat.getColor(context, R.color.status_amber)
    private val statusRed = ContextCompat.getColor(context, R.color.status_red)
    private val statusIndigo = ContextCompat.getColor(context, R.color.status_indigo)
    private val statusGreen = ContextCompat.getColor(context, R.color.status_green)
    private val textSecondaryColor = ContextCompat.getColor(context, R.color.text_secondary)
    private val textMutedColor = ContextCompat.getColor(context, R.color.text_muted)
    private val isDarkTheme = ColorUtils.calculateLuminance(ContextCompat.getColor(context, R.color.bg_card)) <= 0.5

    private val corePaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
    }
    private val ringPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.STROKE
        strokeWidth = ringStrokePx
    }
    private val haloPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
    }

    private var visualState: SessionVisualState = SessionVisualState.IDLE
    private var dotColor = statusGreen
    private var aggregatedVisible = false
    private var animatorsEnabled = true
    private var animator: ValueAnimator? = null

    fun setSessionState(
        runState: String,
        hasAgy: Boolean = true,
        isHistory: Boolean = false
    ) {
        val nextVisual = SessionVisualState.resolve(runState, hasAgy, isHistory)
        val nextColor = when (nextVisual) {
            SessionVisualState.RUNNING -> statusBlue
            SessionVisualState.NEEDS_REVIEW -> statusAmber
            SessionVisualState.ERROR -> statusRed
            SessionVisualState.WAITING -> statusIndigo
            SessionVisualState.IDLE -> statusGreen
            SessionVisualState.TERM -> textSecondaryColor
            SessionVisualState.HISTORY -> ColorUtils.setAlphaComponent(textMutedColor, 153)
        }
        val changed = (visualState != nextVisual) || (dotColor != nextColor)
        visualState = nextVisual
        dotColor = nextColor
        if (nextVisual.isAnimated) {
            updateAnimatorState()
        } else {
            stopAnimation()
        }
        if (changed) {
            invalidate()
        }
    }

    /** Backward-compatible overload for direct color + pulse calls. */
    fun setStatusDot(color: Int, pulsing: Boolean) {
        val nextVisual = if (pulsing) SessionVisualState.RUNNING else SessionVisualState.IDLE
        val changed = (dotColor != color) || (visualState != nextVisual)
        dotColor = color
        visualState = nextVisual
        if (pulsing) {
            updateAnimatorState()
        } else {
            stopAnimation()
        }
        if (changed) {
            invalidate()
        }
    }

    fun stopAnimation() {
        animator?.let {
            it.removeAllUpdateListeners()
            it.cancel()
        }
        animator = null
    }

    private fun updateAnimatorState() {
        animatorsEnabled = areSystemAnimatorsEnabled(context)
        val shouldRun = visualState.isAnimated && isAttachedToWindow && aggregatedVisible && animatorsEnabled
        if (!shouldRun) {
            stopAnimation()
            return
        }
        if (animator?.isRunning == true) return
        stopAnimation()
        animator = ValueAnimator.ofFloat(0f, 1f).apply {
            duration = PULSE_PERIOD_MS
            repeatCount = ValueAnimator.INFINITE
            repeatMode = ValueAnimator.RESTART
            interpolator = LinearInterpolator()
            addUpdateListener { postInvalidateOnAnimation() }
            start()
        }
    }

    override fun onAttachedToWindow() {
        super.onAttachedToWindow()
        aggregatedVisible = isShown && windowVisibility == View.VISIBLE
        updateAnimatorState()
    }

    override fun onDetachedFromWindow() {
        aggregatedVisible = false
        stopAnimation()
        super.onDetachedFromWindow()
    }

    override fun onVisibilityAggregated(isVisible: Boolean) {
        super.onVisibilityAggregated(isVisible)
        aggregatedVisible = isVisible
        updateAnimatorState()
    }

    override fun onDraw(canvas: Canvas) {
        val w = width.toFloat()
        val h = height.toFloat()
        if (w <= 0f || h <= 0f) return
        val cx = w * 0.5f
        val cy = h * 0.5f
        val maxR = (minOf(w, h) * 0.5f) - ringStrokePx * 0.5f
        val innerR = minOf(coreRadiusPx, maxR * 0.68f).coerceAtLeast(1.5f * dp)
        val now = SystemClock.uptimeMillis()

        when (visualState) {
            SessionVisualState.RUNNING -> {
                if (maxR > innerR) {
                    if (animatorsEnabled) {
                        val t = (now % PULSE_PERIOD_MS).toFloat() / PULSE_PERIOD_MS.toFloat()
                        if (t < 0.78f) {
                            val p = t / 0.78f
                            val eased = 1f - (1f - p) * (1f - p)
                            val r = innerR + (maxR - innerR) * eased
                            val alpha = ((1f - eased) * 185f).toInt().coerceIn(0, 255)
                            ringPaint.color = ColorUtils.setAlphaComponent(dotColor, alpha)
                            canvas.drawCircle(cx, cy, r, ringPaint)
                        }
                    } else {
                        ringPaint.color = ColorUtils.setAlphaComponent(dotColor, 95)
                        canvas.drawCircle(cx, cy, (innerR + maxR) * 0.55f, ringPaint)
                    }
                }
                corePaint.color = dotColor
                canvas.drawCircle(cx, cy, innerR, corePaint)
            }

            SessionVisualState.NEEDS_REVIEW -> {
                val t = (now % REVIEW_PERIOD_MS).toFloat() / REVIEW_PERIOD_MS.toFloat()
                if (maxR > innerR) {
                    if (animatorsEnabled) {
                        val ringProgress: Float
                        val ringPeakAlpha: Float
                        when {
                            t < 0.28f -> {
                                ringProgress = t / 0.28f
                                ringPeakAlpha = 166f // ~0.65
                            }
                            t in 0.36f..0.68f -> {
                                ringProgress = (t - 0.36f) / 0.32f
                                ringPeakAlpha = 140f // ~0.55
                            }
                            else -> {
                                ringProgress = -1f
                                ringPeakAlpha = 0f
                            }
                        }
                        if (ringProgress >= 0f) {
                            val eased = 1f - (1f - ringProgress) * (1f - ringProgress)
                            val r = innerR + (maxR - innerR) * eased
                            val alpha = ((1f - eased) * ringPeakAlpha).toInt().coerceIn(0, 255)
                            ringPaint.color = ColorUtils.setAlphaComponent(dotColor, alpha)
                            canvas.drawCircle(cx, cy, r, ringPaint)
                        }
                    } else {
                        ringPaint.color = ColorUtils.setAlphaComponent(dotColor, 95)
                        canvas.drawCircle(cx, cy, (innerR + maxR) * 0.55f, ringPaint)
                    }
                }
                val coreScale = if (animatorsEnabled) {
                    // Subtle double-beat core scale bounded so core stays crisp inside container.
                    1f + (reviewDoublePulseScale(t) - 1f) * 0.65f
                } else {
                    1f
                }
                val coreAlpha = if (animatorsEnabled) reviewDoublePulseAlpha(t) else 255
                corePaint.color = ColorUtils.setAlphaComponent(dotColor, coreAlpha)
                canvas.drawCircle(cx, cy, (innerR * coreScale).coerceAtMost(maxR), corePaint)
            }

            SessionVisualState.ERROR -> {
                if (maxR > innerR) {
                    val haloR = minOf(innerR + 2.4f * dp, maxR + ringStrokePx * 0.4f)
                    haloPaint.color = ColorUtils.setAlphaComponent(dotColor, if (isDarkTheme) 72 else 56)
                    canvas.drawCircle(cx, cy, haloR, haloPaint)
                }
                corePaint.color = dotColor
                canvas.drawCircle(cx, cy, innerR, corePaint)
            }

            SessionVisualState.WAITING -> {
                val alpha = if (animatorsEnabled) {
                    val wave = smoothBreathWave(now, WAITING_PERIOD_MS)
                    (89 + (153 * wave)).toInt().coerceIn(0, 255)
                } else {
                    255
                }
                corePaint.color = ColorUtils.setAlphaComponent(dotColor, alpha)
                canvas.drawCircle(cx, cy, innerR, corePaint)
            }

            else -> {
                corePaint.color = dotColor
                canvas.drawCircle(cx, cy, innerR, corePaint)
            }
        }
    }
}
