package io.qzz.ifly.agychat

import android.animation.ValueAnimator
import android.content.Context
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.RectF
import android.graphics.Typeface
import android.util.AttributeSet
import android.view.View
import android.view.animation.LinearInterpolator
import androidx.annotation.ColorInt
import androidx.core.content.ContextCompat

enum class NetworkSignalState {
    ONLINE_STRONG,
    ONLINE_MEDIUM,
    ONLINE_WEAK,
    CONNECTING,
    RECONNECTING,
    OFFLINE,
    ERROR;

    val isAnimated: Boolean
        get() = this == CONNECTING || this == RECONNECTING
}

/**
 * Minimal Apple/iOS-inspired 4-bar cellular signal icon with optional tiny channel badge:
 * - RELAY (default): no badge (cleanest)
 * - TSNET: "TS" badge
 * - DIRECT: "LAN" badge
 *
 * Visually encodes:
 * - ONLINE_STRONG / MEDIUM / WEAK: static 4/2/1 active bars
 * - CONNECTING (initial cold start / host switch): blue step-fill climb animation (bar 1 -> 2 -> 3 -> 4)
 * - RECONNECTING (transient drop after loaded): amber step-fill climb animation
 * - OFFLINE: muted bars with diagonal slash
 * - ERROR: red bars with outlined red "!" badge
 */
class NetworkSignalIconView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null,
    defStyleAttr: Int = 0
) : View(context, attrs, defStyleAttr) {

    companion object {
        private val HEIGHT_FRACTIONS = floatArrayOf(0.32f, 0.54f, 0.76f, 1.0f)
        private const val CLIMB_PERIOD_MS = 1280L
        private const val BAR_STEP_SPAN = 0.17f
        private const val HOLD_END = 0.84f
    }

    private val greenColor = ContextCompat.getColor(context, R.color.status_green)
    private val blueColor = ContextCompat.getColor(context, R.color.accent_blue)
    private val amberColor = ContextCompat.getColor(context, R.color.status_amber)
    private val redColor = ContextCompat.getColor(context, R.color.status_red)
    private val mutedColor = ContextCompat.getColor(context, R.color.text_muted)
    private val inactiveColor = ContextCompat.getColor(context, R.color.signal_bar_inactive)
    private val inactiveAlpha = Color.alpha(inactiveColor).coerceIn(64, 160)
    private val surfaceBgColor = ContextCompat.getColor(context, R.color.bg_surface)

    private var signalState: NetworkSignalState = NetworkSignalState.CONNECTING
    private var channelBadge: String = ""
    private var climbPhase: Float = 0f
    private var aggregatedVisible: Boolean = false
    private var animatorsEnabled: Boolean = true

    private var pulseAnimator: ValueAnimator? = null

    private val barPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
    }
    private val slashPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.STROKE
        strokeCap = Paint.Cap.ROUND
    }
    private val badgeTextPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        typeface = Typeface.create(Typeface.SANS_SERIF, Typeface.BOLD)
        textAlign = Paint.Align.LEFT
    }
    private val errCutoutPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
        color = surfaceBgColor
    }
    private val errCirclePaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
        color = redColor
    }
    private val errTextPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        color = Color.WHITE
        typeface = Typeface.create(Typeface.SANS_SERIF, Typeface.BOLD)
        textAlign = Paint.Align.CENTER
    }
    private val barRect = RectF()

    fun setCutoutColor(@ColorInt color: Int) {
        if (errCutoutPaint.color != color) {
            errCutoutPaint.color = color
            invalidate()
        }
    }

    fun setNetworkState(state: NetworkSignalState, badge: String, accessibilityLabel: String) {
        val normBadge = badge.trim()
        val stateChanged = (signalState != state)
        val badgeChanged = (channelBadge != normBadge)
        signalState = state
        channelBadge = normBadge
        contentDescription = accessibilityLabel
        if (stateChanged) {
            updateAnimator()
        }
        if (stateChanged || badgeChanged) {
            invalidate()
        }
    }

    private fun updateAnimator() {
        val shouldAnimate = signalState.isAnimated &&
            isAttachedToWindow &&
            aggregatedVisible &&
            animatorsEnabled
        if (shouldAnimate) {
            // Keep existing running animator phase when switching between CONNECTING and RECONNECTING.
            if (pulseAnimator == null) {
                pulseAnimator = ValueAnimator.ofFloat(0f, 1f).apply {
                    duration = CLIMB_PERIOD_MS
                    repeatCount = ValueAnimator.INFINITE
                    repeatMode = ValueAnimator.RESTART
                    interpolator = LinearInterpolator()
                    addUpdateListener { anim ->
                        climbPhase = anim.animatedValue as Float
                        invalidate()
                    }
                    start()
                }
            }
        } else {
            val wasAnimating = pulseAnimator != null || climbPhase != 0f
            pulseAnimator?.removeAllUpdateListeners()
            pulseAnimator?.cancel()
            pulseAnimator = null
            climbPhase = 0f
            if (wasAnimating) {
                invalidate()
            }
        }
    }

    override fun onAttachedToWindow() {
        super.onAttachedToWindow()
        aggregatedVisible = isShown && windowVisibility == VISIBLE
        animatorsEnabled = areSystemAnimatorsEnabled(context)
        updateAnimator()
    }

    override fun onDetachedFromWindow() {
        aggregatedVisible = false
        pulseAnimator?.removeAllUpdateListeners()
        pulseAnimator?.cancel()
        pulseAnimator = null
        climbPhase = 0f
        super.onDetachedFromWindow()
    }

    override fun onVisibilityAggregated(isVisible: Boolean) {
        super.onVisibilityAggregated(isVisible)
        aggregatedVisible = isVisible
        if (isVisible) {
            animatorsEnabled = areSystemAnimatorsEnabled(context)
        }
        updateAnimator()
    }

    private fun smoothStep(t: Float): Float {
        val x = t.coerceIn(0f, 1f)
        return x * x * (3f - 2f * x)
    }

    private fun animatedBarColor(baseColor: Int, barIdx: Int): Int {
        if (!animatorsEnabled) {
            // Static accessibility fallback when system animations are disabled: highlight first 2 bars.
            return if (barIdx < 2) baseColor else inactiveColor
        }
        val intensity = when {
            climbPhase < HOLD_END -> {
                val start = barIdx * BAR_STEP_SPAN
                if (climbPhase <= start) {
                    0f
                } else {
                    smoothStep((climbPhase - start) / BAR_STEP_SPAN)
                }
            }
            else -> {
                val fadeOutT = ((climbPhase - HOLD_END) / (1f - HOLD_END)).coerceIn(0f, 1f)
                1f - smoothStep(fadeOutT)
            }
        }
        if (intensity <= 0.005f) return inactiveColor
        val alpha = (inactiveAlpha + (255 - inactiveAlpha) * intensity).toInt().coerceIn(inactiveAlpha, 255)
        return withAlpha(baseColor, alpha)
    }

    override fun onDraw(canvas: Canvas) {
        super.onDraw(canvas)
        val dp = resources.displayMetrics.density
        val availW = (width - paddingLeft - paddingRight).toFloat().coerceAtLeast(1f)
        val availH = (height - paddingTop - paddingBottom).toFloat().coerceAtLeast(1f)

        val contentLeft = paddingLeft.toFloat()
        val contentTop = paddingTop.toFloat()
        val contentBottom = contentTop + availH
        val contentRight = contentLeft + availW

        val barCount = 4
        val gap = (2.2f * dp).coerceAtLeast(1.5f)
        val barAreaW = (availW * 0.88f).coerceAtLeast(12f * dp)
        val barStartX = contentLeft + (availW - barAreaW) / 2f
        val barWidth = ((barAreaW - gap * (barCount - 1)) / barCount).coerceAtLeast(2.2f * dp)
        val corner = barWidth * 0.45f
        val maxBarH = (availH * 0.72f).coerceAtLeast(8f * dp)
        val baseY = contentBottom - (1.5f * dp)

        val activeBars: Int
        val activeColor: Int
        when (signalState) {
            NetworkSignalState.ONLINE_STRONG -> {
                activeBars = 4
                activeColor = greenColor
            }
            NetworkSignalState.ONLINE_MEDIUM -> {
                activeBars = 2
                activeColor = amberColor
            }
            NetworkSignalState.ONLINE_WEAK -> {
                activeBars = 1
                activeColor = amberColor
            }
            NetworkSignalState.CONNECTING -> {
                activeBars = 0
                activeColor = blueColor
            }
            NetworkSignalState.RECONNECTING -> {
                activeBars = 0
                activeColor = amberColor
            }
            NetworkSignalState.OFFLINE -> {
                activeBars = 0
                activeColor = mutedColor
            }
            NetworkSignalState.ERROR -> {
                activeBars = 4
                activeColor = withAlpha(redColor, 190)
            }
        }

        for (i in 0 until barCount) {
            val h = maxBarH * HEIGHT_FRACTIONS[i]
            val left = barStartX + i * (barWidth + gap)
            barRect.set(left, baseY - h, left + barWidth, baseY)
            barPaint.color = when {
                signalState.isAnimated -> animatedBarColor(activeColor, i)
                i < activeBars -> activeColor
                else -> inactiveColor
            }
            canvas.drawRoundRect(barRect, corner, corner, barPaint)
        }

        // Tiny channel badge ("TS" / "LAN") positioned cleanly in the upper-left empty space above short bars
        if (channelBadge.isNotEmpty()) {
            badgeTextPaint.textSize = (7.2f * dp)
            badgeTextPaint.color = when (signalState) {
                NetworkSignalState.ONLINE_STRONG -> greenColor
                NetworkSignalState.CONNECTING -> blueColor
                NetworkSignalState.ONLINE_MEDIUM, NetworkSignalState.ONLINE_WEAK, NetworkSignalState.RECONNECTING -> amberColor
                NetworkSignalState.ERROR -> redColor
                NetworkSignalState.OFFLINE -> mutedColor
            }
            val fm = badgeTextPaint.fontMetrics
            val textY = contentTop - fm.ascent + (0.5f * dp)
            canvas.drawText(channelBadge, barStartX - (0.5f * dp), textY, badgeTextPaint)
        }

        // Offline diagonal slash
        if (signalState == NetworkSignalState.OFFLINE) {
            slashPaint.color = mutedColor
            slashPaint.strokeWidth = (1.6f * dp)
            val x1 = barStartX + (1f * dp)
            val y1 = baseY - maxBarH * 0.92f
            val x2 = barStartX + barAreaW - (1f * dp)
            val y2 = baseY - (0.5f * dp)
            canvas.drawLine(x1, y1, x2, y2, slashPaint)
        }

        // Error red exclamation badge with cutout halo to separate cleanly from bar 4
        if (signalState == NetworkSignalState.ERROR) {
            val r = (4.8f * dp)
            val cutoutR = r + (1.2f * dp)
            val cx = (contentRight - r - 0.5f * dp).coerceAtLeast(contentLeft + r)
            val cy = (contentTop + r + 0.5f * dp).coerceAtMost(contentBottom - r)
            canvas.drawCircle(cx, cy, cutoutR, errCutoutPaint)
            canvas.drawCircle(cx, cy, r, errCirclePaint)
            errTextPaint.textSize = (7.2f * dp)
            val fm = errTextPaint.fontMetrics
            val baseline = cy - (fm.ascent + fm.descent) / 2f
            canvas.drawText("!", cx, baseline, errTextPaint)
        }
    }

    private fun withAlpha(color: Int, alpha: Int): Int {
        return (color and 0x00FFFFFF) or ((alpha.coerceIn(0, 255)) shl 24)
    }
}
