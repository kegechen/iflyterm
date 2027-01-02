package io.qzz.ifly.agychat.voice

import android.animation.ValueAnimator
import android.content.Context
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.util.AttributeSet
import android.view.View
import kotlin.math.abs
import kotlin.math.sin

/**
 * Lightweight audio waveform supporting configurable bar count (default 7 for inline voice call,
 * 9 for composer dictation) and custom per-mode palette:
 * - LISTENING: lively multi-bar wave driven by real-time local microphone amplitude (0..1).
 * - SPEAKING: exact same lively wave driven by real-time TTS playback output amplitude (0..1).
 * - THINKING: calm, low-amplitude, slow breathing pulse visually distinct from active speech.
 * - IDLE / MUTED: completely still flat baseline.
 * Automatically degrades to a single calm horizontal level bar when system reduced-motion is enabled.
 */
class VoiceLevelWaveView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null
) : View(context, attrs) {

    private var barCount = 7
    private var barWidthRatio = 0.42f
    private var minBarHeightDp = 0f
    private val baseline = 0.14f
    private val thinkingMaxLift = 0.20f // Center bar gently breathes 0.14..0.34 (well below speaking 1.0)
    private var barWeights = WEIGHTS_7.copyOf()
    private var barFreqs = FREQS_7.copyOf()
    private var barPhases = PHASES_7.copyOf()
    private var displayedLevels = FloatArray(barCount) { baseline }
    private var tickPhase = 0f
    private var breathPhase = 0f
    private var smoothedEnvelope = 0f
    private var activeMode = Mode.IDLE

    private var colorListening = COLOR_LISTENING
    private var colorSpeaking = COLOR_SPEAKING
    private var colorThinking = COLOR_THINKING
    private var colorIdle = COLOR_IDLE
    private var colorMuted = COLOR_MUTED
    private var neutralFlashAnimator: ValueAnimator? = null
    private var neutralFlashFraction = 0f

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
        private const val COLOR_NEUTRAL_FLASH = 0xFF94A3B8.toInt()
        private const val NEUTRAL_FLASH_DURATION_MS = 600L

        private val WEIGHTS_7 = floatArrayOf(0.42f, 0.70f, 0.92f, 1.0f, 0.92f, 0.70f, 0.42f)
        private val FREQS_7 = floatArrayOf(1.05f, 1.32f, 0.94f, 1.18f, 1.02f, 1.28f, 0.88f)
        private val PHASES_7 = floatArrayOf(0.0f, 1.1f, 2.3f, 0.6f, 1.9f, 3.1f, 1.4f)

        // v1.1 composer dictation 9-bar bell profile (108dp x 28dp)
        private val WEIGHTS_9 = floatArrayOf(0.34f, 0.56f, 0.78f, 0.94f, 1.0f, 0.94f, 0.78f, 0.56f, 0.34f)
        private val FREQS_9 = floatArrayOf(0.96f, 1.18f, 1.34f, 0.92f, 1.15f, 1.04f, 1.28f, 0.88f, 1.10f)
        private val PHASES_9 = floatArrayOf(0.0f, 0.85f, 1.7f, 2.55f, 0.4f, 1.25f, 2.1f, 2.95f, 1.5f)
    }

    /**
     * Configures bar count and bar proportions (default 7 keeps inline voice call unchanged;
     * pass `barCount = 9, barWidthRatio = 0.36f, minBarHeightDp = 4.5f` for composer dictation).
     */
    fun configureBars(
        count: Int = 7,
        widthRatio: Float = 0.42f,
        minHeightDp: Float = 0f
    ) {
        val safeCount = count.coerceIn(3, 15)
        barCount = safeCount
        barWidthRatio = widthRatio.coerceIn(0.2f, 0.7f)
        minBarHeightDp = minHeightDp.coerceAtLeast(0f)
        when (safeCount) {
            7 -> {
                barWeights = WEIGHTS_7.copyOf()
                barFreqs = FREQS_7.copyOf()
                barPhases = PHASES_7.copyOf()
            }
            9 -> {
                barWeights = WEIGHTS_9.copyOf()
                barFreqs = FREQS_9.copyOf()
                barPhases = PHASES_9.copyOf()
            }
            else -> {
                val mid = (safeCount - 1) / 2f
                barWeights = FloatArray(safeCount) { i ->
                    val dist = if (mid > 0f) abs(i - mid) / mid else 0f
                    (1f - 0.66f * dist * dist).coerceIn(0.32f, 1f)
                }
                barFreqs = FloatArray(safeCount) { i -> 0.90f + ((i * 37) % 45) / 100f }
                barPhases = FloatArray(safeCount) { i -> (i * 0.85f) % 3.14f }
            }
        }
        displayedLevels = FloatArray(barCount) { baseline }
        invalidate()
    }

    fun setModeColors(
        listening: Int = COLOR_LISTENING,
        speaking: Int = COLOR_SPEAKING,
        thinking: Int = COLOR_THINKING,
        idle: Int = COLOR_IDLE,
        muted: Int = COLOR_MUTED
    ) {
        colorListening = listening
        colorSpeaking = speaking
        colorThinking = thinking
        colorIdle = idle
        colorMuted = muted
        paint.color = resolveColorForMode(activeMode)
        invalidate()
    }

    private fun resolveColorForMode(mode: Mode): Int = when (mode) {
        Mode.LISTENING -> colorListening
        Mode.SPEAKING -> colorSpeaking
        Mode.THINKING -> colorThinking
        Mode.IDLE -> colorIdle
        Mode.MUTED -> colorMuted
    }

    fun updateAudio(level: Float, mode: Mode) {
        val safeLevel = if (level.isFinite()) level.coerceIn(0f, 1f) else 0f
        val prevMode = activeMode
        val nextColor = resolveColorForMode(mode)
        val colorChanged = paint.color != nextColor
        activeMode = mode
        paint.color = nextColor

        if (mode == Mode.IDLE || mode == Mode.MUTED) {
            resetToIdle(muted = mode == Mode.MUTED)
            return
        }

        if (mode == Mode.THINKING) {
            // Reset speech envelope so exiting thinking into speech starts cleanly from live audio.
            smoothedEnvelope = 0f
            if (!ValueAnimator.areAnimatorsEnabled()) {
                if (prevMode != mode || colorChanged) {
                    invalidate()
                }
                return
            }
            // Slow ~3.3s breathing cycle at ~30fps: gentle, low-amplitude wave that never distracts.
            breathPhase += 0.062f
            var changed = prevMode != mode || colorChanged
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

        var changed = prevMode != mode || colorChanged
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

    /**
     * Triggers a single gentle neutral-gray pulse when non-owner speech is silently ignored.
     * Strictly respects system reduced-motion (`ValueAnimator.areAnimatorsEnabled()`).
     */
    fun flashNeutralOnce() {
        if (!ValueAnimator.areAnimatorsEnabled()) return
        neutralFlashAnimator?.cancel()
        neutralFlashAnimator = ValueAnimator.ofFloat(0f, 1f, 0f).apply {
            duration = NEUTRAL_FLASH_DURATION_MS
            addUpdateListener { anim ->
                neutralFlashFraction = (anim.animatedValue as? Float) ?: 0f
                invalidate()
            }
            start()
        }
    }

    override fun onDetachedFromWindow() {
        neutralFlashAnimator?.cancel()
        neutralFlashAnimator = null
        neutralFlashFraction = 0f
        super.onDetachedFromWindow()
    }

    fun resetToIdle(muted: Boolean = false) {
        neutralFlashAnimator?.cancel()
        neutralFlashAnimator = null
        val hadFlash = neutralFlashFraction != 0f
        neutralFlashFraction = 0f
        val nextMode = if (muted) Mode.MUTED else Mode.IDLE
        val nextColor = resolveColorForMode(nextMode)
        var changed = activeMode != nextMode || paint.color != nextColor || smoothedEnvelope != 0f || hadFlash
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
        val padL = paddingLeft.toFloat()
        val padR = paddingRight.toFloat()
        val padT = paddingTop.toFloat()
        val padB = paddingBottom.toFloat()
        val w = (width - padL - padR).coerceAtLeast(0f)
        val h = (height - padT - padB).coerceAtLeast(0f)
        if (w <= 0f || h <= 0f) return

        val density = resources.displayMetrics.density
        val cy = padT + h / 2f

        // Reduced-motion accessibility fallback: single calm horizontal level bar.
        if (!ValueAnimator.areAnimatorsEnabled()) {
            val barH = (6f * density).coerceAtMost(h)
            val fillFrac = when (activeMode) {
                Mode.LISTENING, Mode.SPEAKING -> (0.20f + smoothedEnvelope * 0.80f).coerceIn(0.20f, 1f)
                Mode.THINKING -> 0.45f
                Mode.IDLE, Mode.MUTED -> 0.22f
            }
            val barW = (w * fillFrac).coerceAtLeast(barH)
            val cx = padL + w / 2f
            val r = barH / 2f
            canvas.drawRoundRect(
                cx - barW / 2f,
                cy - barH / 2f,
                cx + barW / 2f,
                cy + barH / 2f,
                r,
                r,
                paint
            )
            return
        }

        val slotW = w / barCount
        val barW = (slotW * barWidthRatio).coerceAtLeast(3f)
        val radius = barW / 2f
        val minH = maxOf(barW, minBarHeightDp * density).coerceAtMost(h)
        val baseColor = paint.color
        val flashFrac = neutralFlashFraction.coerceIn(0f, 1f)
        if (flashFrac > 0.001f) {
            paint.color = blendColors(baseColor, COLOR_NEUTRAL_FLASH, flashFrac)
        }
        for (i in 0 until barCount) {
            val level = if (flashFrac > 0.001f) {
                maxOf(displayedLevels[i], baseline + 0.14f * barWeights[i] * flashFrac).coerceIn(baseline, 1f)
            } else {
                displayedLevels[i]
            }
            val barH = (h * level).coerceIn(minH, h)
            val cx = padL + slotW * i + slotW / 2f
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
        if (flashFrac > 0.001f) {
            paint.color = baseColor
        }
    }

    private fun blendColors(from: Int, to: Int, ratio: Float): Int {
        val inv = 1f - ratio
        val a = (Color.alpha(from) * inv + Color.alpha(to) * ratio).toInt().coerceIn(0, 255)
        val r = (Color.red(from) * inv + Color.red(to) * ratio).toInt().coerceIn(0, 255)
        val g = (Color.green(from) * inv + Color.green(to) * ratio).toInt().coerceIn(0, 255)
        val b = (Color.blue(from) * inv + Color.blue(to) * ratio).toInt().coerceIn(0, 255)
        return Color.argb(a, r, g, b)
    }
}
