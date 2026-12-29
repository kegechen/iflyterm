package io.qzz.ifly.agychat.voice

import android.content.Context
import android.graphics.Canvas
import android.graphics.Paint
import android.util.AttributeSet
import android.view.View
import kotlin.math.abs
import kotlin.math.sin

/**
 * Lightweight 7-bar audio level waveform driven strictly by real-time local microphone amplitude
 * (0..1) while listening. Decays smoothly to a low flat baseline during pauses/silence and stays
 * completely still outside listening mode (decoupled from PC thinking/speaking).
 */
class VoiceLevelWaveView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null
) : View(context, attrs) {

    private val barCount = 7
    private val baseline = 0.14f
    private val barWeights = floatArrayOf(0.42f, 0.70f, 0.92f, 1.0f, 0.92f, 0.70f, 0.42f)
    private val barFreqs = floatArrayOf(1.05f, 1.32f, 0.94f, 1.18f, 1.02f, 1.28f, 0.88f)
    private val barPhases = floatArrayOf(0.0f, 1.1f, 2.3f, 0.6f, 1.9f, 3.1f, 1.4f)
    private val displayedLevels = FloatArray(barCount) { baseline }
    private var tickPhase = 0f
    private var smoothedEnvelope = 0f
    private var activeMode = Mode.IDLE

    enum class Mode {
        LISTENING,
        IDLE,
        MUTED
    }

    private val paint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
        color = 0xFF16A34A.toInt()
    }

    fun updateAudio(level: Float, mode: Mode) {
        val safeLevel = if (level.isFinite()) level.coerceIn(0f, 1f) else 0f
        val prevMode = activeMode
        activeMode = mode
        paint.color = when (mode) {
            Mode.LISTENING -> 0xFF16A34A.toInt()
            Mode.IDLE -> 0xFF64748B.toInt()
            Mode.MUTED -> 0xFF94A3B8.toInt()
        }

        if (mode != Mode.LISTENING) {
            resetToIdle(muted = mode == Mode.MUTED)
            return
        }

        // Fast attack so opening one's mouth lifts bars immediately; smooth release on silence.
        val alpha = if (safeLevel > smoothedEnvelope) 0.62f else 0.22f
        smoothedEnvelope = smoothedEnvelope + (safeLevel - smoothedEnvelope) * alpha
        if (smoothedEnvelope < 0.004f && safeLevel == 0f) {
            smoothedEnvelope = 0f
        }

        if (smoothedEnvelope > 0.004f) {
            tickPhase += 0.34f + smoothedEnvelope * 0.26f
        }

        var changed = prevMode != mode
        for (i in 0 until barCount) {
            val desired = if (smoothedEnvelope <= 0.004f) {
                baseline
            } else {
                // Multi-frequency per-bar modulation scaled strictly by real microphone envelope
                // so silence always settles flat while live speech produces clear, lively motion.
                val harmonic = 0.58f + 0.42f * (0.5f + 0.5f * sin(tickPhase * barFreqs[i] + barPhases[i]))
                (baseline + smoothedEnvelope * (1f - baseline) * barWeights[i] * harmonic)
                    .coerceIn(baseline, 1f)
            }
            val barAlpha = if (desired > displayedLevels[i]) 0.64f else 0.26f
            val next = displayedLevels[i] + (desired - displayedLevels[i]) * barAlpha
            val snapped = if (smoothedEnvelope == 0f && abs(next - baseline) < 0.005f) baseline else next
            if (abs(snapped - displayedLevels[i]) >= 0.002f) {
                changed = true
            }
            displayedLevels[i] = snapped
        }
        if (changed) {
            invalidate()
        }
    }

    fun resetToIdle(muted: Boolean = false) {
        val nextMode = if (muted) Mode.MUTED else Mode.IDLE
        val nextColor = if (muted) 0xFF94A3B8.toInt() else 0xFF64748B.toInt()
        var changed = activeMode != nextMode || paint.color != nextColor || smoothedEnvelope != 0f
        activeMode = nextMode
        paint.color = nextColor
        smoothedEnvelope = 0f
        for (i in 0 until barCount) {
            if (displayedLevels[i] != baseline) {
                displayedLevels[i] = baseline
                changed = true
            }
        }
        if (changed) {
            invalidate()
        }
    }

    override fun onDraw(canvas: Canvas) {
        super.onDraw(canvas)
        val w = width.toFloat()
        val h = height.toFloat()
        if (w <= 0f || h <= 0f) return
        val slotW = w / barCount
        val barW = (slotW * 0.42f).coerceAtLeast(3f)
        val radius = barW / 2f
        val cy = h / 2f
        val minH = barW.coerceAtMost(h)
        for (i in 0 until barCount) {
            val barH = (h * displayedLevels[i]).coerceIn(minH, h)
            val cx = slotW * i + slotW / 2f
            canvas.drawRoundRect(
                cx - barW / 2f,
                cy - barH / 2f,
                cx + barW / 2f,
                cy + barH / 2f,
                radius,
                radius,
                paint
            )
        }
    }
}
