package io.qzz.ifly.agychat.voice

import android.content.Context
import android.graphics.Canvas
import android.graphics.Paint
import android.util.AttributeSet
import android.view.View
import kotlin.math.abs
import kotlin.math.sin

/**
 * Lightweight 7-bar audio waveform supporting:
 * - LISTENING: lively multi-bar wave driven by real-time local microphone amplitude (0..1).
 * - SPEAKING: exact same lively wave driven by real-time TTS playback output amplitude (0..1).
 * - THINKING: calm, low-amplitude, slow breathing pulse visually distinct from active speech.
 * - IDLE / MUTED: completely still flat baseline.
 */
class VoiceLevelWaveView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null
) : View(context, attrs) {

    private val barCount = 7
    private val baseline = 0.14f
    private val thinkingMaxLift = 0.20f // Center bar gently breathes 0.14..0.34 (well below speaking 1.0)
    private val barWeights = floatArrayOf(0.42f, 0.70f, 0.92f, 1.0f, 0.92f, 0.70f, 0.42f)
    private val barFreqs = floatArrayOf(1.05f, 1.32f, 0.94f, 1.18f, 1.02f, 1.28f, 0.88f)
    private val barPhases = floatArrayOf(0.0f, 1.1f, 2.3f, 0.6f, 1.9f, 3.1f, 1.4f)
    private val displayedLevels = FloatArray(barCount) { baseline }
    private var tickPhase = 0f
    private var breathPhase = 0f
    private var smoothedEnvelope = 0f
    private var activeMode = Mode.IDLE

    enum class Mode {
        LISTENING,
        SPEAKING,
        THINKING,
        IDLE,
        MUTED
    }

    private val paint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
        color = COLOR_LISTENING
    }

    companion object {
        private const val COLOR_LISTENING = 0xFF16A34A.toInt()
        private const val COLOR_SPEAKING = 0xFF0EA5E9.toInt()
        private const val COLOR_THINKING = 0xB30EA5E9.toInt()
        private const val COLOR_IDLE = 0xFF64748B.toInt()
        private const val COLOR_MUTED = 0xFF94A3B8.toInt()
    }

    fun updateAudio(level: Float, mode: Mode) {
        val safeLevel = if (level.isFinite()) level.coerceIn(0f, 1f) else 0f
        val prevMode = activeMode
        activeMode = mode
        paint.color = when (mode) {
            Mode.LISTENING -> COLOR_LISTENING
            Mode.SPEAKING -> COLOR_SPEAKING
            Mode.THINKING -> COLOR_THINKING
            Mode.IDLE -> COLOR_IDLE
            Mode.MUTED -> COLOR_MUTED
        }

        if (mode == Mode.IDLE || mode == Mode.MUTED) {
            resetToIdle(muted = mode == Mode.MUTED)
            return
        }

        if (mode == Mode.THINKING) {
            // Reset speech envelope so exiting thinking into speech starts cleanly from live audio.
            smoothedEnvelope = 0f
            // Slow ~3.3s breathing cycle at ~30fps: gentle, low-amplitude wave that never distracts.
            breathPhase += 0.062f
            var changed = prevMode != mode
            for (i in 0 until barCount) {
                val wave = 0.5f + 0.5f * sin(breathPhase - i * 0.42f)
                val desired = (baseline + thinkingMaxLift * barWeights[i] * wave)
                    .coerceIn(baseline, 0.36f)
                val next = displayedLevels[i] + (desired - displayedLevels[i]) * 0.16f
                if (abs(next - displayedLevels[i]) >= 0.0015f) {
                    changed = true
                }
                displayedLevels[i] = next
            }
            if (changed) {
                invalidate()
            }
            return
        }

        // Shared lively audio-driven wave for both LISTENING (mic) and SPEAKING (TTS playback).
        if (prevMode != mode && prevMode != Mode.LISTENING && prevMode != Mode.SPEAKING) {
            smoothedEnvelope = 0f
        }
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
                // Multi-frequency per-bar modulation scaled strictly by real audio envelope
                // so silence always settles flat while active speech/TTS produces lively motion.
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
        val nextColor = if (muted) COLOR_MUTED else COLOR_IDLE
        var changed = activeMode != nextMode || paint.color != nextColor || smoothedEnvelope != 0f
        activeMode = nextMode
        paint.color = nextColor
        smoothedEnvelope = 0f
        breathPhase = 0f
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
