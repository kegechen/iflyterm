package io.qzz.ifly.agychat

import android.animation.ValueAnimator
import android.content.Context
import android.graphics.Canvas
import android.graphics.LinearGradient
import android.graphics.Matrix
import android.graphics.Paint
import android.graphics.Path
import android.graphics.RectF
import android.graphics.Shader
import android.util.AttributeSet
import android.view.View
import android.view.animation.LinearInterpolator
import androidx.core.content.ContextCompat

/**
 * Zero-allocation single-Canvas skeleton placeholder matching item_conversation.xml geometry
 * (12dp margins, asymmetric 16/16/16/4dp card corners, active + history section rhythm) with
 * gentle downward fade and optional 1500ms shimmer sweep.
 */
class ColdStartSkeletonView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null,
    defStyleAttr: Int = 0
) : View(context, attrs, defStyleAttr) {

    companion object {
        private const val SHIMMER_PERIOD_MS = 1500L
        private val CARD_ALPHAS = floatArrayOf(1.00f, 0.86f, 0.68f, 0.46f, 0.28f)
        private val TITLE_FRACTIONS = floatArrayOf(0.56f, 0.44f, 0.62f, 0.50f, 0.38f)
        private val PREVIEW_FRACTIONS = floatArrayOf(0.84f, 0.72f, 0.88f, 0.66f, 0.54f)
        private val META_FRACTIONS = floatArrayOf(0.36f, 0.28f, 0.40f, 0.32f, 0.26f)
    }

    private val dp = resources.displayMetrics.density
    private val cardBgColor = ContextCompat.getColor(context, R.color.bg_card)
    private val cardBorderColor = ContextCompat.getColor(context, R.color.border_subtle)
    private val skeletonBaseColor = ContextCompat.getColor(context, R.color.skeleton_base)
    private val skeletonHighlightColor = ContextCompat.getColor(context, R.color.skeleton_highlight)

    private val cardFillPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
        color = cardBgColor
    }
    private val cardStrokePaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.STROKE
        strokeWidth = 1f * dp
        color = cardBorderColor
    }
    private val shimmerPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
        color = skeletonBaseColor
    }

    private val cardRect = RectF()
    private val barRect = RectF()
    private val cardPath = Path()
    private val cardRadii = floatArrayOf(
        16f * dp, 16f * dp,
        16f * dp, 16f * dp,
        16f * dp, 16f * dp,
        4f * dp, 4f * dp
    )
    private val shaderMatrix = Matrix()
    private var shimmerShader: LinearGradient? = null
    private var shimmerBandW: Float = 0f

    private var shimmerProgress: Float = 0f
    private var aggregatedVisible: Boolean = false
    private var animatorsEnabled: Boolean = true
    private var shimmerAnimator: ValueAnimator? = null

    private fun updateAnimator() {
        val shouldAnimate = isAttachedToWindow && aggregatedVisible && animatorsEnabled && width > 0
        if (shouldAnimate) {
            if (shimmerAnimator == null) {
                shimmerAnimator = ValueAnimator.ofFloat(0f, 1f).apply {
                    duration = SHIMMER_PERIOD_MS
                    repeatCount = ValueAnimator.INFINITE
                    repeatMode = ValueAnimator.RESTART
                    interpolator = LinearInterpolator()
                    addUpdateListener { anim ->
                        shimmerProgress = anim.animatedValue as Float
                        invalidate()
                    }
                    start()
                }
            }
        } else {
            val wasAnimating = shimmerAnimator != null || shimmerProgress != 0f
            shimmerAnimator?.removeAllUpdateListeners()
            shimmerAnimator?.cancel()
            shimmerAnimator = null
            shimmerProgress = 0f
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
        shimmerAnimator?.removeAllUpdateListeners()
        shimmerAnimator?.cancel()
        shimmerAnimator = null
        shimmerProgress = 0f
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

    override fun onSizeChanged(w: Int, h: Int, oldw: Int, oldh: Int) {
        super.onSizeChanged(w, h, oldw, oldh)
        if (w <= 0 || h <= 0) {
            shimmerShader = null
            shimmerPaint.shader = null
            return
        }
        shimmerBandW = (w * 0.65f).coerceAtLeast(120f * dp)
        val skewY = shimmerBandW * 0.26f
        shimmerShader = LinearGradient(
            0f,
            0f,
            shimmerBandW,
            skewY,
            intArrayOf(skeletonBaseColor, skeletonHighlightColor, skeletonBaseColor),
            floatArrayOf(0f, 0.5f, 1f),
            Shader.TileMode.CLAMP
        )
        shimmerPaint.shader = if (animatorsEnabled) shimmerShader else null
        updateAnimator()
    }

    override fun onDraw(canvas: Canvas) {
        super.onDraw(canvas)
        val w = width.toFloat()
        val h = height.toFloat()
        if (w <= 0f || h <= 0f) return

        val shader = shimmerShader
        if (animatorsEnabled && shader != null) {
            val dx = -shimmerBandW + shimmerProgress * (w + shimmerBandW * 2f)
            shaderMatrix.setTranslate(dx, 0f)
            shader.setLocalMatrix(shaderMatrix)
            // Re-assign shader explicitly for Android 7-11 HWUI local-matrix invalidation compatibility.
            shimmerPaint.shader = shader
        } else {
            shimmerPaint.shader = null
        }

        val sideMargin = 12f * dp
        val cardLeft = sideMargin
        val cardRight = (w - sideMargin).coerceAtLeast(cardLeft + 1f)
        val cardPad = 12f * dp
        val innerLeft = cardLeft + cardPad
        val innerRight = (cardRight - cardPad).coerceAtLeast(innerLeft + 1f)
        val innerW = (innerRight - innerLeft).coerceAtLeast(1f)
        val cardGap = 8f * dp
        val activeCardH = 84f * dp
        val historyCardH = 66f * dp

        var y = 10f * dp

        // Section header 1 ("活跃终端")
        drawSectionHeader(canvas, sideMargin + 4f * dp, y, 68f * dp, 1.0f)
        y += 20f * dp

        for (i in 0 until CARD_ALPHAS.size) {
            if (i == 3) {
                y += 8f * dp
                if (y > h) break
                drawSectionHeader(canvas, sideMargin + 4f * dp, y, 60f * dp, 0.56f)
                y += 20f * dp
            }
            if (y > h) break
            val isHistory = i >= 3
            val cardH = if (isHistory) historyCardH else activeCardH
            drawSkeletonCard(
                canvas = canvas,
                cardLeft = cardLeft,
                top = y,
                cardRight = cardRight,
                cardH = cardH,
                innerLeft = innerLeft,
                innerRight = innerRight,
                innerW = innerW,
                alphaFactor = CARD_ALPHAS[i],
                titleFrac = TITLE_FRACTIONS[i],
                previewFrac = PREVIEW_FRACTIONS[i],
                metaFrac = META_FRACTIONS[i],
                isHistory = isHistory
            )
            y += cardH + cardGap
        }

        cardFillPaint.alpha = 255
        cardStrokePaint.alpha = 255
        shimmerPaint.alpha = 255
    }

    private fun drawSectionHeader(canvas: Canvas, left: Float, top: Float, widthPx: Float, alphaFactor: Float) {
        val barH = 10f * dp
        val r = barH / 2f
        shimmerPaint.alpha = (255f * alphaFactor).toInt().coerceIn(0, 255)
        barRect.set(left, top, left + widthPx, top + barH)
        canvas.drawRoundRect(barRect, r, r, shimmerPaint)
    }

    private fun drawSkeletonCard(
        canvas: Canvas,
        cardLeft: Float,
        top: Float,
        cardRight: Float,
        cardH: Float,
        innerLeft: Float,
        innerRight: Float,
        innerW: Float,
        alphaFactor: Float,
        titleFrac: Float,
        previewFrac: Float,
        metaFrac: Float,
        isHistory: Boolean
    ) {
        val a = (255f * alphaFactor).toInt().coerceIn(0, 255)
        cardFillPaint.alpha = a
        cardStrokePaint.alpha = a
        shimmerPaint.alpha = a

        cardRect.set(cardLeft, top, cardRight, top + cardH)
        cardPath.rewind()
        cardPath.addRoundRect(cardRect, cardRadii, Path.Direction.CW)
        canvas.drawPath(cardPath, cardFillPaint)
        canvas.drawPath(cardPath, cardStrokePaint)

        val row1Y = top + 13f * dp
        val titleH = 13f * dp
        var titleLeft = innerLeft
        if (!isHistory) {
            // Status dot placeholder
            val dotR = 5.5f * dp
            canvas.drawCircle(innerLeft + dotR, row1Y + titleH / 2f, dotR, shimmerPaint)
            titleLeft = innerLeft + dotR * 2f + 7f * dp

            // Right status capsule placeholder
            val pillW = 42f * dp
            val pillH = 16f * dp
            val pillTop = row1Y - 1.5f * dp
            barRect.set(innerRight - pillW, pillTop, innerRight, pillTop + pillH)
            canvas.drawRoundRect(barRect, pillH / 2f, pillH / 2f, shimmerPaint)
        }

        val maxTitleW = (innerRight - titleLeft - (if (isHistory) 0f else 54f * dp)).coerceAtLeast(36f * dp)
        val titleW = (innerW * titleFrac).coerceAtMost(maxTitleW)
        barRect.set(titleLeft, row1Y, titleLeft + titleW, row1Y + titleH)
        canvas.drawRoundRect(barRect, 6f * dp, 6f * dp, shimmerPaint)

        // Preview line
        val row2Y = row1Y + titleH + 10f * dp
        val previewH = 10.5f * dp
        barRect.set(innerLeft, row2Y, innerLeft + innerW * previewFrac, row2Y + previewH)
        canvas.drawRoundRect(barRect, 5f * dp, 5f * dp, shimmerPaint)

        // Meta row (active cards include full bottom meta + time)
        if (!isHistory) {
            val row3Y = row2Y + previewH + 11f * dp
            val metaH = 9.5f * dp
            barRect.set(innerLeft, row3Y, innerLeft + innerW * metaFrac, row3Y + metaH)
            canvas.drawRoundRect(barRect, 4.5f * dp, 4.5f * dp, shimmerPaint)

            val timeW = 30f * dp
            barRect.set(innerRight - timeW, row3Y, innerRight, row3Y + metaH)
            canvas.drawRoundRect(barRect, 4.5f * dp, 4.5f * dp, shimmerPaint)
        }
    }
}
