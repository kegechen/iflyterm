package io.qzz.ifly.agychat

import android.content.Context
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.DashPathEffect
import android.graphics.Paint
import android.graphics.Path
import android.graphics.RectF
import android.graphics.Typeface
import android.util.AttributeSet
import android.view.View
import kotlin.math.ceil
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt

/**
 * Self-contained, allocation-free Canvas painter for [SeqDiagramLayout].
 *
 * Each thread (UI thread view vs. background PNG export thread) owns its own
 * [SequenceDiagramCanvasPainter] instance so mutable [Paint]/[Path]/[RectF] state
 * is never shared across threads.
 */
class SequenceDiagramCanvasPainter {
    private val fillPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply { style = Paint.Style.FILL }
    private val strokePaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.STROKE
        strokeCap = Paint.Cap.ROUND
        strokeJoin = Paint.Join.ROUND
    }
    private val textPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
        typeface = Typeface.DEFAULT
    }
    private val measurePaint = Paint(Paint.ANTI_ALIAS_FLAG)
    private val lifelineDash = DashPathEffect(floatArrayOf(4f, 4f), 0f)
    private val arrowDash = DashPathEffect(floatArrayOf(5f, 3.5f), 0f)
    private val dividerDash = DashPathEffect(floatArrayOf(5f, 4f), 0f)
    private val workRect = RectF()
    private val workPath = Path()

    val textMeasurer = SeqTextMeasurer { text, fontSize, bold ->
        measurePaint.textSize = fontSize
        measurePaint.typeface = if (bold) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
        measurePaint.measureText(text)
    }

    /**
     * Draws a precomputed [SeqDiagramLayout] in its logical unit coordinate system directly onto [canvas].
     * Zero regex execution, zero string formatting, and zero object allocation during draw.
     */
    fun drawDiagramUnits(
        canvas: Canvas,
        layout: SeqDiagramLayout,
        theme: SeqThemeColors,
        shareCardBg: Boolean = false
    ) {
        fillPaint.color = if (shareCardBg) theme.shareCardBg else theme.canvasBg
        if (shareCardBg) {
            workRect.set(0f, 0f, layout.width, layout.height)
            canvas.drawRoundRect(workRect, 10f, 10f, fillPaint)
        } else {
            canvas.drawRect(0f, 0f, layout.width, layout.height, fillPaint)
        }

        if (layout.titleText.isNotEmpty()) {
            textPaint.color = theme.titleText
            textPaint.textSize = 13.5f
            textPaint.typeface = Typeface.DEFAULT_BOLD
            textPaint.textAlign = Paint.Align.CENTER
            canvas.drawText(layout.titleText, layout.titleX, layout.titleY, textPaint)
        }

        // Layer 1: precomputed rect highlights (strictly beneath lifelines)
        for (i in layout.groups.indices) {
            val g = layout.groups[i]
            if (g.kind != SeqGroupKind.RECT) continue
            fillPaint.color = if (theme.isDark) g.rectColorDarkArgb else g.rectColorLightArgb
            workRect.set(g.x, g.y, g.x + g.w, g.y + g.h)
            canvas.drawRoundRect(workRect, 6f, 6f, fillPaint)
        }

        // Layer 2: group frame backgrounds
        strokePaint.pathEffect = null
        strokePaint.strokeWidth = 1.25f
        for (i in layout.groups.indices) {
            val g = layout.groups[i]
            if (g.kind == SeqGroupKind.RECT) continue
            val style = theme.groupStyleFor(g.kind)
            workRect.set(g.x, g.y, g.x + g.w, g.y + g.h)
            fillPaint.color = style.fill
            canvas.drawRoundRect(workRect, 8f, 8f, fillPaint)
            strokePaint.color = style.border
            canvas.drawRoundRect(workRect, 8f, 8f, strokePaint)
        }

        // Layer 3: vertical dashed lifelines
        strokePaint.color = theme.lifeline
        strokePaint.strokeWidth = 1.5f
        strokePaint.pathEffect = lifelineDash
        for (i in layout.participants.indices) {
            val p = layout.participants[i]
            workPath.reset()
            workPath.moveTo(p.cx, layout.lifelineTopY)
            workPath.lineTo(p.cx, layout.lifelineBottomY)
            canvas.drawPath(workPath, strokePaint)
        }
        strokePaint.pathEffect = null

        // Layer 4: activation bars
        strokePaint.strokeWidth = 1f
        for (i in layout.activations.indices) {
            val act = layout.activations[i]
            val sw = theme.palette[act.colorIndex % theme.palette.size]
            workRect.set(act.x, act.y, act.x + act.w, act.y + act.h)
            fillPaint.color = SequenceDiagramThemes.withAlpha(sw.dot, theme.activationFillAlpha)
            canvas.drawRoundRect(workRect, 2f, 2f, fillPaint)
            strokePaint.color = SequenceDiagramThemes.withAlpha(sw.dot, theme.activationStrokeAlpha)
            canvas.drawRoundRect(workRect, 2f, 2f, strokePaint)
        }

        // Layer 5: group pentagon badges & dashed dividers (all display strings precomputed in Layouter)
        for (i in layout.groups.indices) {
            val g = layout.groups[i]
            if (g.kind == SeqGroupKind.RECT) continue
            val style = theme.groupStyleFor(g.kind)
            val tagW = g.tagW
            val tagH = 22f
            val cut = 8f
            val x0 = g.x
            val y0 = g.y

            workPath.reset()
            workPath.moveTo(x0, y0)
            workPath.lineTo(x0 + tagW, y0)
            workPath.lineTo(x0 + tagW, y0 + tagH - cut)
            workPath.lineTo(x0 + tagW - cut, y0 + tagH)
            workPath.lineTo(x0, y0 + tagH)
            workPath.close()

            fillPaint.color = style.tagBg
            canvas.drawPath(workPath, fillPaint)
            strokePaint.pathEffect = null
            strokePaint.color = style.border
            strokePaint.strokeWidth = 1f
            canvas.drawPath(workPath, strokePaint)

            textPaint.color = style.tagFg
            textPaint.textSize = 11f
            textPaint.typeface = Typeface.DEFAULT_BOLD
            textPaint.textAlign = Paint.Align.LEFT
            canvas.drawText(g.kind.keyword, x0 + 9f, y0 + 14.5f, textPaint)

            if (g.condDisplayText.isNotEmpty()) {
                textPaint.color = theme.groupCondText
                textPaint.typeface = Typeface.DEFAULT
                canvas.drawText(g.condDisplayText, x0 + tagW + 8f, y0 + 14.5f, textPaint)
            }

            for (di in g.dividers.indices) {
                val d = g.dividers[di]
                strokePaint.color = style.border
                strokePaint.strokeWidth = 1.25f
                strokePaint.pathEffect = dividerDash
                workPath.reset()
                workPath.moveTo(x0 + 1f, d.y)
                workPath.lineTo(x0 + g.w - 1f, d.y)
                canvas.drawPath(workPath, strokePaint)
                strokePaint.pathEffect = null

                textPaint.color = theme.groupCondText
                textPaint.typeface = Typeface.DEFAULT
                textPaint.textSize = 11f
                canvas.drawText(d.displayText, x0 + 10f, d.y + 15f, textPaint)
            }
        }

        // Layer 6: notes & messages
        for (i in layout.events.indices) {
            when (val ev = layout.events[i]) {
                is SeqEventLayout.Note -> drawNote(canvas, ev, theme)
                is SeqEventLayout.Message -> drawMessage(canvas, ev, theme)
            }
        }

        // Layer 7: top & smart-mirrored bottom participant boxes
        for (i in layout.participants.indices) {
            val p = layout.participants[i]
            drawParticipantBox(canvas, p, p.topY, theme)
            if (layout.showBottomBoxes) {
                drawParticipantBox(canvas, p, p.bottomY, theme)
            }
        }
    }

    fun drawShareLayout(
        canvas: Canvas,
        sl: SeqShareLayout,
        theme: SeqThemeColors,
        offsetX: Float,
        offsetY: Float,
        unitPx: Float
    ) {
        canvas.save()
        canvas.translate(offsetX, offsetY)
        canvas.scale(unitPx, unitPx)

        workRect.set(0f, 0f, sl.targetWidth, sl.totalHeight)
        fillPaint.color = theme.shareCardBg
        canvas.drawRoundRect(workRect, 10f, 10f, fillPaint)

        if (sl.captionH > 0f) {
            textPaint.color = theme.mutedText
            textPaint.textSize = 9.5f
            textPaint.typeface = Typeface.DEFAULT_BOLD
            textPaint.textAlign = Paint.Align.LEFT
            canvas.drawText(sl.captionText, 12f, 13f, textPaint)
        }

        val diagramDrawW = sl.layout.width * sl.scale
        val dx = max(0f, (sl.targetWidth - diagramDrawW) / 2f)
        canvas.save()
        canvas.translate(dx, sl.captionH)
        canvas.scale(sl.scale, sl.scale)
        drawDiagramUnits(canvas, sl.layout, theme, shareCardBg = true)
        canvas.restore()

        if (sl.showScaleHint && sl.scaleHintText.isNotEmpty()) {
            textPaint.color = theme.mutedText
            textPaint.textSize = 9.5f
            textPaint.typeface = Typeface.DEFAULT
            textPaint.textAlign = Paint.Align.CENTER
            canvas.drawText(sl.scaleHintText, sl.targetWidth / 2f, sl.totalHeight - 5f, textPaint)
        }

        workRect.set(0.5f, 0.5f, sl.targetWidth - 0.5f, sl.totalHeight - 0.5f)
        strokePaint.pathEffect = null
        strokePaint.color = theme.shareCardBorder
        strokePaint.strokeWidth = 1f
        canvas.drawRoundRect(workRect, 10f, 10f, strokePaint)

        canvas.restore()
    }

    private fun drawNote(canvas: Canvas, ev: SeqEventLayout.Note, theme: SeqThemeColors) {
        val fold = 10f
        val x = ev.x
        val y = ev.y
        val w = ev.w
        val h = ev.h

        workPath.reset()
        workPath.moveTo(x + 6f, y)
        workPath.lineTo(x + w - fold, y)
        workPath.lineTo(x + w, y + fold)
        workPath.lineTo(x + w, y + h - 6f)
        workPath.quadTo(x + w, y + h, x + w - 6f, y + h)
        workPath.lineTo(x + 6f, y + h)
        workPath.quadTo(x, y + h, x, y + h - 6f)
        workPath.lineTo(x, y + 6f)
        workPath.quadTo(x, y, x + 6f, y)
        workPath.close()

        fillPaint.color = theme.noteBg
        canvas.drawPath(workPath, fillPaint)
        strokePaint.pathEffect = null
        strokePaint.color = theme.noteBorder
        strokePaint.strokeWidth = 1.2f
        canvas.drawPath(workPath, strokePaint)

        workPath.reset()
        workPath.moveTo(x + w - fold, y)
        workPath.lineTo(x + w - fold, y + fold)
        workPath.lineTo(x + w, y + fold)
        workPath.close()
        fillPaint.color = theme.noteFold
        canvas.drawPath(workPath, fillPaint)
        strokePaint.strokeWidth = 0.9f
        canvas.drawPath(workPath, strokePaint)

        textPaint.color = theme.noteText
        textPaint.textSize = ev.fontSize
        textPaint.typeface = Typeface.DEFAULT
        textPaint.textAlign = Paint.Align.LEFT
        for (li in ev.lines.indices) {
            canvas.drawText(ev.lines[li], x + 10f, y + 17f + li * 16f, textPaint)
        }
    }

    private fun drawArrowHead(canvas: Canvas, tipX: Float, tipY: Float, dir: Float, head: SeqArrowHead, color: Int) {
        strokePaint.pathEffect = null
        strokePaint.color = color
        fillPaint.color = color
        when (head) {
            SeqArrowHead.CROSS -> {
                val s = 4f
                val cx = tipX - dir * 5f
                strokePaint.strokeWidth = 1.8f
                canvas.drawLine(cx - s, tipY - s, cx + s, tipY + s, strokePaint)
                canvas.drawLine(cx + s, tipY - s, cx - s, tipY + s, strokePaint)
            }
            SeqArrowHead.ASYNC -> {
                val bx = tipX - dir * 9f
                strokePaint.strokeWidth = 1.8f
                canvas.drawLine(bx, tipY - 4.5f, tipX, tipY, strokePaint)
            }
            SeqArrowHead.OPEN -> {
                val bx = tipX - dir * 8.5f
                strokePaint.strokeWidth = 1.6f
                workPath.reset()
                workPath.moveTo(bx, tipY - 3.8f)
                workPath.lineTo(tipX, tipY)
                workPath.lineTo(bx, tipY + 3.8f)
                canvas.drawPath(workPath, strokePaint)
            }
            SeqArrowHead.FILLED -> {
                val bx = tipX - dir * 9f
                workPath.reset()
                workPath.moveTo(tipX, tipY)
                workPath.lineTo(bx, tipY - 3.5f)
                workPath.lineTo(bx, tipY + 3.5f)
                workPath.close()
                canvas.drawPath(workPath, fillPaint)
            }
        }
    }

    private fun drawMessage(canvas: Canvas, ev: SeqEventLayout.Message, theme: SeqThemeColors) {
        val isFail = ev.head == SeqArrowHead.CROSS
        val strokeColor = when {
            isFail -> theme.failArrow
            ev.dashed -> theme.dashedArrow
            else -> theme.syncArrow
        }
        val textColor = when {
            isFail -> theme.failArrow
            ev.dashed -> theme.msgTextDashed
            else -> theme.msgTextSolid
        }
        val strokeW = if (ev.dashed && !isFail) 1.5f else 1.6f

        strokePaint.color = strokeColor
        strokePaint.strokeWidth = strokeW
        strokePaint.pathEffect = if (ev.dashed) arrowDash else null

        if (ev.isSelf) {
            val sx = ev.fromX
            val sy = ev.y
            val ey = ev.endY
            val rx = sx + ev.selfLoopW
            val r = 6f
            val endTipX = sx + if (ev.head == SeqArrowHead.CROSS) 3f else 2f

            workPath.reset()
            workPath.moveTo(sx, sy)
            workPath.lineTo(rx - r, sy)
            workPath.quadTo(rx, sy, rx, sy + r)
            workPath.lineTo(rx, ey - r)
            workPath.quadTo(rx, ey, rx - r, ey)
            workPath.lineTo(endTipX, ey)
            canvas.drawPath(workPath, strokePaint)
            strokePaint.pathEffect = null
            drawArrowHead(canvas, sx + 1f, ey, -1f, ev.head, strokeColor)
        } else {
            val dir = if (ev.toX >= ev.fromX) 1f else -1f
            val lineEndX = when (ev.head) {
                SeqArrowHead.FILLED -> ev.toX - dir * 8f
                SeqArrowHead.CROSS -> ev.toX - dir * 5f
                else -> ev.toX - dir * 1f
            }
            val lineStartX = if (ev.bidirectional) ev.fromX + dir * 8f else ev.fromX
            workPath.reset()
            workPath.moveTo(lineStartX, ev.y)
            workPath.lineTo(lineEndX, ev.y)
            canvas.drawPath(workPath, strokePaint)
            strokePaint.pathEffect = null
            drawArrowHead(canvas, ev.toX, ev.y, dir, ev.head, strokeColor)
            if (ev.bidirectional) {
                drawArrowHead(canvas, ev.fromX, ev.y, -dir, ev.head, strokeColor)
            }
        }

        if (ev.labelW > 0f && ev.labelH > 0f) {
            workRect.set(ev.labelX, ev.labelY, ev.labelX + ev.labelW, ev.labelY + ev.labelH)
            fillPaint.color = theme.msgLabelBg
            canvas.drawRoundRect(workRect, 4f, 4f, fillPaint)
            strokePaint.pathEffect = null
            strokePaint.color = theme.msgLabelBorder
            strokePaint.strokeWidth = 0.75f
            canvas.drawRoundRect(workRect, 4f, 4f, strokePaint)

            var textStartX = ev.labelX + 6f
            if (ev.numberText.isNotEmpty()) {
                val cx = ev.labelX + 14f
                val cy = ev.labelY + ev.labelH / 2f
                fillPaint.color = theme.autonumberBg
                canvas.drawCircle(cx, cy, 8.5f, fillPaint)
                textPaint.color = theme.autonumberFg
                textPaint.textSize = 9.5f
                textPaint.typeface = Typeface.DEFAULT_BOLD
                textPaint.textAlign = Paint.Align.CENTER
                canvas.drawText(ev.numberText, cx, cy + 3.4f, textPaint)
                textStartX += 22f
            }

            textPaint.color = textColor
            textPaint.textSize = ev.fontSize
            textPaint.typeface = Typeface.DEFAULT
            textPaint.textAlign = Paint.Align.LEFT
            val firstBaseline = ev.labelY + (ev.labelH - ev.lines.size * 16f) / 2f + 12.2f
            for (li in ev.lines.indices) {
                canvas.drawText(ev.lines[li], textStartX, firstBaseline + li * 16f, textPaint)
            }
        }
    }

    private fun drawParticipantBox(canvas: Canvas, p: SeqParticipantLayout, boxY: Float, theme: SeqThemeColors) {
        val sw = theme.palette[p.participant.colorIndex % theme.palette.size]
        val x = (p.cx - p.boxW / 2f).roundToInt().toFloat()
        val y = boxY.roundToInt().toFloat()
        val w = p.boxW
        val h = p.boxH

        strokePaint.pathEffect = null
        if (p.participant.kind == SeqParticipantKind.ACTOR) {
            val iconR = 11f
            val iconCx = p.cx
            val iconCy = y + iconR + 3f
            fillPaint.color = sw.bg
            canvas.drawCircle(iconCx, iconCy, iconR, fillPaint)
            strokePaint.color = sw.dot
            strokePaint.strokeWidth = 1.5f
            canvas.drawCircle(iconCx, iconCy, iconR, strokePaint)

            strokePaint.strokeWidth = 1.4f
            canvas.drawCircle(iconCx, iconCy - 3.2f, 3.1f, strokePaint)
            workRect.set(iconCx - 5.6f, iconCy + 1.2f, iconCx + 5.6f, iconCy + 11.6f)
            canvas.drawArc(workRect, 180f, 180f, false, strokePaint)

            val labelBoxY = y + 26f
            val labelBoxH = max(22f, h - 26f)
            workRect.set(x, labelBoxY, x + w, labelBoxY + labelBoxH)
            fillPaint.color = sw.bg
            canvas.drawRoundRect(workRect, 7f, 7f, fillPaint)
            strokePaint.color = sw.border
            strokePaint.strokeWidth = 1f
            canvas.drawRoundRect(workRect, 7f, 7f, strokePaint)

            textPaint.color = sw.fg
            textPaint.textSize = 12f
            textPaint.typeface = Typeface.DEFAULT_BOLD
            textPaint.textAlign = Paint.Align.CENTER
            val textStartY = labelBoxY + (labelBoxH - p.wrappedLines.size * 15f) / 2f + 11.5f
            for (li in p.wrappedLines.indices) {
                canvas.drawText(p.wrappedLines[li], p.cx, textStartY + li * 15f, textPaint)
            }
        } else {
            workRect.set(x, y, x + w, y + h)
            fillPaint.color = sw.bg
            canvas.drawRoundRect(workRect, 8f, 8f, fillPaint)

            canvas.save()
            workPath.reset()
            workPath.addRoundRect(workRect, 8f, 8f, Path.Direction.CW)
            canvas.clipPath(workPath)
            fillPaint.color = sw.dot
            canvas.drawRect(x, y, x + w, y + 3f, fillPaint)
            canvas.restore()

            strokePaint.color = sw.border
            strokePaint.strokeWidth = 1f
            canvas.drawRoundRect(workRect, 8f, 8f, strokePaint)

            textPaint.color = sw.fg
            textPaint.textSize = 12.5f
            textPaint.typeface = Typeface.DEFAULT_BOLD
            textPaint.textAlign = Paint.Align.CENTER
            val lineH = 16f
            val textStartY = y + 3f + (h - 3f - p.wrappedLines.size * lineH) / 2f + 12f
            for (li in p.wrappedLines.indices) {
                canvas.drawText(p.wrappedLines[li], p.cx, textStartY + li * lineH, textPaint)
            }
        }
    }

    /**
     * Thread-safe isolated bitmap renderer with strict dimension/pixel bounds and OOM protection.
     */
    fun renderToBitmap(
        diagram: SeqDiagram,
        scale: Float = 2f,
        maxWidthPx: Int = 0,
        isDark: Boolean = false,
        forShareCard: Boolean = false,
        shareTargetWidthDp: Float = 456f,
        shareShowCaption: Boolean = true
    ): Bitmap? {
        val theme = SequenceDiagramThemes.forNightMode(isDark)
        var bmp: Bitmap? = null
        return try {
            if (forShareCard) {
                val requestedScale = scale.coerceAtLeast(SequenceDiagramLimits.MIN_EXPORT_SCALE)
                val targetW = if (maxWidthPx > 0) {
                    (maxWidthPx.toFloat() / requestedScale).coerceAtLeast(180f)
                } else {
                    shareTargetWidthDp
                }
                val sl = SequenceDiagramLayouter.computeShareLayout(
                    diagram = diagram,
                    targetWidth = targetW,
                    showCaption = shareShowCaption,
                    measurer = textMeasurer
                )
                val dims = computeSafeBitmapDimensions(sl.targetWidth, sl.totalHeight, requestedScale)
                bmp = Bitmap.createBitmap(dims.width, dims.height, Bitmap.Config.ARGB_8888)
                val c = Canvas(bmp)
                drawShareLayout(c, sl, theme, 0f, 0f, dims.scale)
                bmp
            } else {
                val layout = SequenceDiagramLayouter.layout(diagram, compact = false, measurer = textMeasurer)
                val baseScale = if (maxWidthPx > 0 && layout.width > 0f) {
                    min(scale, maxWidthPx.toFloat() / layout.width)
                } else {
                    scale
                }.coerceAtLeast(SequenceDiagramLimits.MIN_EXPORT_SCALE)
                val dims = computeSafeBitmapDimensions(layout.width, layout.height, baseScale)
                bmp = Bitmap.createBitmap(dims.width, dims.height, Bitmap.Config.ARGB_8888)
                val c = Canvas(bmp)
                c.scale(dims.scale, dims.scale)
                drawDiagramUnits(c, layout, theme, shareCardBg = false)
                bmp
            }
        } catch (_: OutOfMemoryError) {
            bmp?.recycle()
            null
        }
    }
}

/**
 * Native zero-WebView Canvas renderer View for Mermaid sequenceDiagram.
 *
 * - Allocation-free 60fps [onDraw] delegating to a dedicated UI-thread [SequenceDiagramCanvasPainter].
 * - Supports Share Studio offscreen measurement (`MeasureSpec(912, EXACTLY) x UNSPECIFIED`),
 *   row-level safe cut positions ([getRowCutYPositions]), and OOM-safe [renderToBitmap].
 */
class SequenceDiagramView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null,
    defStyleAttr: Int = 0
) : View(context, attrs, defStyleAttr) {

    private val density = resources.displayMetrics.density
    private val painter = SequenceDiagramCanvasPainter()

    private var diagram: SeqDiagram? = null
    private var cachedLayout: SeqDiagramLayout? = null
    private var cachedShareLayout: SeqShareLayout? = null
    private var isDarkTheme: Boolean = ThemeHelper.isNightMode(context)
    private var shareMode: Boolean = false
    private var shareShowCaption: Boolean = true
    private var shareTargetWidthDp: Float = 456f
    private var drawScalePxPerUnit: Float = density
    private var drawOffsetX: Float = 0f
    private var drawOffsetY: Float = 0f

    fun setDiagram(newDiagram: SeqDiagram?) {
        diagram = newDiagram
        rebuildLayout()
        requestLayout()
        invalidate()
    }

    fun setSource(source: String, closed: Boolean = true): SeqParseResult {
        val result = SequenceDiagramParser.parse(source, closed)
        setDiagram(if (result.ok) result.diagram else null)
        return result
    }

    fun setDarkTheme(isDark: Boolean) {
        if (isDarkTheme != isDark) {
            isDarkTheme = isDark
            invalidate()
        }
    }

    fun isDarkTheme(): Boolean = isDarkTheme

    fun setShareMode(enabled: Boolean, targetWidthDp: Float = 456f, showCaption: Boolean = true) {
        shareMode = enabled
        shareTargetWidthDp = targetWidthDp.coerceAtLeast(180f)
        shareShowCaption = showCaption
        rebuildLayout()
        requestLayout()
        invalidate()
    }

    fun getCurrentLayout(): SeqDiagramLayout? = cachedLayout

    fun getDiagram(): SeqDiagram? = diagram

    private fun rebuildLayout() {
        val d = diagram
        if (d == null) {
            cachedLayout = null
            cachedShareLayout = null
            return
        }
        if (shareMode) {
            val sl = SequenceDiagramLayouter.computeShareLayout(
                diagram = d,
                targetWidth = shareTargetWidthDp,
                showCaption = shareShowCaption,
                measurer = painter.textMeasurer
            )
            cachedShareLayout = sl
            cachedLayout = sl.layout
        } else {
            cachedShareLayout = null
            cachedLayout = SequenceDiagramLayouter.layout(
                diagram = d,
                compact = false,
                measurer = painter.textMeasurer
            )
        }
    }

    /**
     * Exposes row-level Y coordinates (in measured View pixel coordinates) between steps
     * for Share Studio pagination (`MessageShareHelper.collectSafeCutYPositions`), ensuring
     * page breaks never bisect arrows or notes.
     */
    fun getRowCutYPositions(): List<Int> {
        val sl = cachedShareLayout
        if (shareMode && sl != null) {
            val scale = if (measuredWidth > 0 && sl.targetWidth > 0f) {
                measuredWidth.toFloat() / sl.targetWidth
            } else {
                density
            }
            return sl.safeCuts.map { (paddingTop + it * scale).roundToInt() }
        }
        val layout = cachedLayout ?: return emptyList()
        return layout.safeCuts.map { (paddingTop + it * drawScalePxPerUnit).roundToInt() }
    }

    override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
        val layout = cachedLayout
        if (layout == null) {
            setMeasuredDimension(
                resolveSize(paddingLeft + paddingRight, widthMeasureSpec),
                resolveSize(paddingTop + paddingBottom, heightMeasureSpec)
            )
            return
        }

        val wMode = MeasureSpec.getMode(widthMeasureSpec)
        val wSize = MeasureSpec.getSize(widthMeasureSpec)

        if (shareMode) {
            val sl = cachedShareLayout!!
            val desiredW = if (wMode == MeasureSpec.EXACTLY && wSize > 0) {
                wSize
            } else {
                ceil(sl.targetWidth * density).toInt() + paddingLeft + paddingRight
            }
            val availW = max(1, desiredW - paddingLeft - paddingRight)
            val unitPx = availW.toFloat() / sl.targetWidth
            drawScalePxPerUnit = unitPx * sl.scale
            val desiredH = ceil(sl.totalHeight * unitPx).toInt() + paddingTop + paddingBottom
            setMeasuredDimension(desiredW, resolveSize(desiredH, heightMeasureSpec))
            return
        }

        drawScalePxPerUnit = density
        val naturalW = ceil(layout.width * density).toInt() + paddingLeft + paddingRight
        val naturalH = ceil(layout.height * density).toInt() + paddingTop + paddingBottom
        val measuredW = when (wMode) {
            MeasureSpec.EXACTLY -> wSize
            MeasureSpec.AT_MOST -> resolveSize(naturalW, widthMeasureSpec)
            else -> naturalW
        }
        val measuredH = resolveSize(naturalH, heightMeasureSpec)
        setMeasuredDimension(measuredW, measuredH)
    }

    override fun onDraw(canvas: Canvas) {
        super.onDraw(canvas)
        val layout = cachedLayout ?: return
        val theme = SequenceDiagramThemes.forNightMode(isDarkTheme)

        if (shareMode) {
            val sl = cachedShareLayout ?: return
            val availW = max(1, width - paddingLeft - paddingRight)
            val unitPx = availW.toFloat() / sl.targetWidth
            painter.drawShareLayout(canvas, sl, theme, paddingLeft.toFloat(), paddingTop.toFloat(), unitPx)
            return
        }

        val scaledW = layout.width * drawScalePxPerUnit
        val availW = (width - paddingLeft - paddingRight).toFloat()
        drawOffsetX = paddingLeft + if (availW > scaledW) (availW - scaledW) / 2f else 0f
        drawOffsetY = paddingTop.toFloat()

        canvas.save()
        canvas.translate(drawOffsetX, drawOffsetY)
        canvas.scale(drawScalePxPerUnit, drawScalePxPerUnit)
        painter.drawDiagramUnits(canvas, layout, theme, shareCardBg = false)
        canvas.restore()
    }

    /**
     * Renders the sequence diagram to an offscreen [Bitmap.Config.ARGB_8888] bitmap using a
     * dedicated isolated [SequenceDiagramCanvasPainter] (safe even if called off the UI thread).
     */
    fun renderToBitmap(
        scale: Float = 2f,
        maxWidthPx: Int = 0,
        isDark: Boolean = isDarkTheme,
        forShareCard: Boolean = false
    ): Bitmap? {
        val d = diagram ?: return null
        return SequenceDiagramCanvasPainter().renderToBitmap(
            diagram = d,
            scale = scale,
            maxWidthPx = maxWidthPx,
            isDark = isDark,
            forShareCard = forShareCard,
            shareTargetWidthDp = shareTargetWidthDp,
            shareShowCaption = shareShowCaption
        )
    }
}
