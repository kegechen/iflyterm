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
import io.qzz.ifly.agychat.data.SkeletonBlueprint
import io.qzz.ifly.agychat.data.SkeletonRowSpec

/**
 * Zero-allocation single-Canvas skeleton placeholder matching item_conversation.xml geometry
 * (12dp margins, symmetric 14dp card corners, active + history section rhythm) with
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
        14f * dp, 14f * dp,
        14f * dp, 14f * dp,
        14f * dp, 14f * dp,
        14f * dp, 14f * dp
    )
    private val shaderMatrix = Matrix()
    private var shimmerShader: LinearGradient? = null
    private var shimmerBandW: Float = 0f

    private var shimmerProgress: Float = 0f
    private var aggregatedVisible: Boolean = false
    private var animatorsEnabled: Boolean = true
    private var shimmerAnimator: ValueAnimator? = null
    private var blueprint: SkeletonBlueprint? = null

    fun setBlueprint(bp: SkeletonBlueprint?) {
        if (blueprint == bp) return
        blueprint = bp
        invalidate()
    }

    fun hasBlueprint(): Boolean = blueprint?.rows?.isNotEmpty() == true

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

        val bp = blueprint
        if (bp != null && bp.rows.isNotEmpty()) {
            drawBlueprint(canvas, w, h, bp)
        } else {
            drawDefaultSkeleton(canvas, w, h)
        }

        cardFillPaint.alpha = 255
        cardStrokePaint.alpha = 255
        shimmerPaint.alpha = 255
    }

    private fun drawDefaultSkeleton(canvas: Canvas, w: Float, h: Float) {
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
    }

    /**
     * Draws a layout-matched skeleton from the host's last observed list geometry.
     * Coordinates align directly with rvConversations (paddingTop=4dp, item_section_header,
     * and item_conversation 12dp/4dp margins) so real cards fade in cleanly on top of the slots.
     */
    private fun drawBlueprint(canvas: Canvas, w: Float, h: Float, bp: SkeletonBlueprint) {
        val sideMargin = 12f * dp
        val cardLeft = sideMargin
        val cardRight = (w - sideMargin).coerceAtLeast(cardLeft + 1f)
        val cardPad = 12f * dp
        val innerLeft = cardLeft + cardPad
        val innerRight = (cardRight - cardPad).coerceAtLeast(innerLeft + 1f)
        val innerW = (innerRight - innerLeft).coerceAtLeast(1f)
        val cardVertMargin = 4f * dp

        // Match rvConversations android:paddingTop="4dp"
        var y = 4f * dp
        var cardIndex = 0

        for (i in 0 until bp.rows.size) {
            val spec = bp.rows[i]
            if (y > h) break
            // Subtle vertical attenuation (1.0 -> 0.62) so cards feel anchored and ready to fill
            val progressY = (y / h.coerceAtLeast(1f)).coerceIn(0f, 1f)
            val alphaFactor = 1.0f - progressY * 0.36f
            when (spec.type) {
                SkeletonRowSpec.TYPE_HEADER -> {
                    val rowH = spec.heightDp * dp
                    // item_section_header has paddingTop=14dp, paddingBottom=6dp, 12sp text
                    val barH = 10f * dp
                    val barTop = y + (14f * dp + ((rowH - 20f * dp - barH) / 2f).coerceAtLeast(0f))
                    val barW = (spec.headerWidthDp * dp).coerceAtMost(innerW)
                    drawSectionHeader(canvas, 16f * dp, barTop, barW, alphaFactor)
                    y += rowH
                }
                SkeletonRowSpec.TYPE_CARD -> {
                    val cardTop = y + cardVertMargin
                    val cardH = spec.heightDp * dp
                    if (cardTop > h) break
                    drawBlueprintCard(
                        canvas = canvas,
                        cardLeft = cardLeft,
                        top = cardTop,
                        cardRight = cardRight,
                        cardH = cardH,
                        innerLeft = innerLeft,
                        innerRight = innerRight,
                        innerW = innerW,
                        alphaFactor = alphaFactor,
                        spec = spec,
                        cardIndex = cardIndex
                    )
                    cardIndex++
                    y = cardTop + cardH + cardVertMargin
                }
                SkeletonRowSpec.TYPE_LOAD_MORE -> {
                    val rowH = spec.heightDp * dp
                    val pillW = (116f * dp).coerceAtMost(innerW * 0.55f)
                    val pillH = 26f * dp
                    val left = (w - pillW) / 2f
                    val top = y + ((rowH - pillH) / 2f).coerceAtLeast(0f)
                    shimmerPaint.alpha = (255f * alphaFactor * 0.85f).toInt().coerceIn(0, 255)
                    barRect.set(left, top, left + pillW, top + pillH)
                    canvas.drawRoundRect(barRect, pillH / 2f, pillH / 2f, shimmerPaint)
                    y += rowH
                }
            }
        }
    }

    private fun drawBlueprintCard(
        canvas: Canvas,
        cardLeft: Float,
        top: Float,
        cardRight: Float,
        cardH: Float,
        innerLeft: Float,
        innerRight: Float,
        innerW: Float,
        alphaFactor: Float,
        spec: SkeletonRowSpec,
        cardIndex: Int
    ) {
        val a = (255f * alphaFactor).toInt().coerceIn(0, 255)
        cardFillPaint.alpha = a
        cardStrokePaint.alpha = a
        shimmerPaint.alpha = a

        val cardBottom = top + cardH
        cardRect.set(cardLeft, top, cardRight, cardBottom)
        cardPath.rewind()
        cardPath.addRoundRect(cardRect, cardRadii, Path.Direction.CW)
        canvas.drawPath(cardPath, cardFillPaint)
        canvas.drawPath(cardPath, cardStrokePaint)

        // Row 1: provider icon + title + right status badge (Plan A+: no redundant left status dot)
        val pad = 12f * dp
        val row1Y = top + pad + 2f * dp
        val titleH = 13.5f * dp
        val iconSize = 13f * dp
        barRect.set(innerLeft, row1Y + (titleH - iconSize) / 2f, innerLeft + iconSize, row1Y + (titleH + iconSize) / 2f)
        canvas.drawRoundRect(barRect, 3.5f * dp, 3.5f * dp, shimmerPaint)
        val titleLeft = innerLeft + iconSize + 6f * dp

        val pillW = (if (spec.isHistory) 34f else 46f) * dp
        val pillH = 16f * dp
        val pillTop = row1Y - 1.2f * dp
        barRect.set(innerRight - pillW, pillTop, innerRight, pillTop + pillH)
        canvas.drawRoundRect(barRect, pillH / 2f, pillH / 2f, shimmerPaint)

        val maxTitleW = (innerRight - titleLeft - pillW - 10f * dp).coerceAtLeast(0f)
        if (maxTitleW > 1f) {
            val minTitleW = (36f * dp).coerceAtMost(maxTitleW)
            val titleW = (maxTitleW * spec.titleFrac).coerceIn(minTitleW, maxTitleW)
            barRect.set(titleLeft, row1Y, titleLeft + titleW, row1Y + titleH)
            canvas.drawRoundRect(barRect, 6f * dp, 6f * dp, shimmerPaint)
        }

        // Anchor bottom meta row to bottom padding so middle content can never overflow
        val metaH = 9.5f * dp
        val metaY = (cardBottom - pad - metaH).coerceAtLeast(row1Y + titleH + 8f * dp)
        val middleLimitY = metaY - 5f * dp

        var curY = row1Y + titleH + 6f * dp

        // Row 2 (optional): unified FlowChipLayout placeholder below title row
        if (spec.hasChipRow) {
            val chipH = 18f * dp
            if (curY + chipH <= middleLimitY) {
                val chip1W = (54f * dp).coerceAtMost(innerW * 0.35f)
                barRect.set(innerLeft, curY, innerLeft + chip1W, curY + chipH)
                canvas.drawRoundRect(barRect, chipH / 2f, chipH / 2f, shimmerPaint)
                val chip2Left = innerLeft + chip1W + 5f * dp
                val chip2W = (76f * dp).coerceAtMost((innerRight - chip2Left).coerceAtLeast(0f))
                if (chip2W >= 24f * dp) {
                    barRect.set(chip2Left, curY, chip2Left + chip2W, curY + chipH)
                    canvas.drawRoundRect(barRect, chipH / 2f, chipH / 2f, shimmerPaint)
                }
                curY += chipH + 6f * dp
            }
        }

        // Row 3 (optional): state reason bar (e.g. "等待中 · 定时等待 [⏰ 02:06]")
        if (spec.hasStateBar) {
            val barH = 22f * dp
            if (curY + barH <= middleLimitY) {
                shimmerPaint.alpha = (a * 0.72f).toInt().coerceIn(0, 255)
                barRect.set(innerLeft, curY, innerRight, curY + barH)
                canvas.drawRoundRect(barRect, 7f * dp, 7f * dp, shimmerPaint)
                shimmerPaint.alpha = a
                curY += barH + 6f * dp
            }
        }

        // Row 4: Preview line 1 (and optional line 2)
        val previewH = 10.5f * dp
        val p1Frac = PREVIEW_FRACTIONS[cardIndex % PREVIEW_FRACTIONS.size]
        if (curY + previewH <= middleLimitY) {
            val line1W = if (spec.previewLines >= 2) innerW * (0.86f + (cardIndex % 3) * 0.04f).coerceAtMost(0.96f) else innerW * p1Frac
            barRect.set(innerLeft, curY, innerLeft + line1W, curY + previewH)
            canvas.drawRoundRect(barRect, 5f * dp, 5f * dp, shimmerPaint)
            curY += previewH + 5f * dp
        }
        if (spec.previewLines >= 2 && curY + previewH <= middleLimitY) {
            val line2W = innerW * (0.48f + ((cardIndex + 1) % 3) * 0.14f).coerceAtMost(0.80f)
            barRect.set(innerLeft, curY, innerLeft + line2W, curY + previewH)
            canvas.drawRoundRect(barRect, 5f * dp, 5f * dp, shimmerPaint)
        }

        // Row 5: Pure bottom meta row
        val availMetaW = innerW.coerceAtLeast(0f)
        if (availMetaW > 1f) {
            val minMetaW = (28f * dp).coerceAtMost(availMetaW)
            val metaW = (availMetaW * spec.metaFrac).coerceIn(minMetaW, availMetaW)
            barRect.set(innerLeft, metaY, innerLeft + metaW, metaY + metaH)
            canvas.drawRoundRect(barRect, 4.5f * dp, 4.5f * dp, shimmerPaint)
        }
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
        val iconSize = 13f * dp
        barRect.set(innerLeft, row1Y + (titleH - iconSize) / 2f, innerLeft + iconSize, row1Y + (titleH + iconSize) / 2f)
        canvas.drawRoundRect(barRect, 3.5f * dp, 3.5f * dp, shimmerPaint)
        val titleLeft = innerLeft + iconSize + 6f * dp

        // Right status capsule placeholder
        val pillW = (if (isHistory) 34f else 46f) * dp
        val pillH = 16f * dp
        val pillTop = row1Y - 1.5f * dp
        barRect.set(innerRight - pillW, pillTop, innerRight, pillTop + pillH)
        canvas.drawRoundRect(barRect, pillH / 2f, pillH / 2f, shimmerPaint)

        val maxTitleW = (innerRight - titleLeft - pillW - 10f * dp).coerceAtLeast(0f)
        if (maxTitleW > 1f) {
            val minTitleW = (36f * dp).coerceAtMost(maxTitleW)
            val titleW = (innerW * titleFrac).coerceIn(minTitleW, maxTitleW)
            barRect.set(titleLeft, row1Y, titleLeft + titleW, row1Y + titleH)
            canvas.drawRoundRect(barRect, 6f * dp, 6f * dp, shimmerPaint)
        }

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
