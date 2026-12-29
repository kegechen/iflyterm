package io.qzz.ifly.agychat.voice

import android.content.Context
import android.graphics.Canvas
import android.graphics.Paint
import android.util.AttributeSet
import android.view.View
import kotlin.math.sin

/**
 * Lightweight 7-bar audio level waveform driven by real microphone RMS level (0..1)
 * or gentle phase breathing during thinking/speaking.
 */
class VoiceLevelWaveView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null
) : View(context, attrs) {

    private val barCount = 7
    private val barWeights = floatArrayOf(0.45f, 0.72f, 0.92f, 1.0f, 0.90f, 0.70f, 0.45f)
    private val displayedLevels = FloatArray(barCount) { 0.14f }
    private var tickPhase = 0f
    private var targetLevel = 0f
    private var activeMode = Mode.LISTENING

    enum class Mode {
        LISTENING,
        THINKING,
        SPEAKING,
        MUTED
    }

    private val paint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.FILL
        color = 0xFF16A34A.toInt()
    }

    fun updateAudio(level: Float, mode: Mode) {
        activeMode = mode
        targetLevel = level.coerceIn(0f, 1f)
        tickPhase += 0.55f
        paint.color = when (mode) {
            Mode.LISTENING -> 0xFF16A34A.toInt()
            Mode.THINKING -> 0xFF6366F1.toInt()
            Mode.SPEAKING -> 0xFF0EA5E9.toInt()
            Mode.MUTED -> 0xFF94A3B8.toInt()
        }
        for (i in 0 until barCount) {
            val desired = when (mode) {
                Mode.MUTED -> 0.12f
                Mode.LISTENING -> {
                    val wave = 0.72f + 0.28f * sin(tickPhase + i * 0.9f)
                    (0.14f + targetLevel * 0.86f * barWeights[i] * wave).coerceIn(0.12f, 1f)
                }
                Mode.THINKING -> {
                    val wave = 0.5f + 0.5f * sin(tickPhase * 1.1f + i * 0.75f)
                    (0.18f + 0.36f * wave * barWeights[i]).coerceIn(0.14f, 0.72f)
                }
                Mode.SPEAKING -> {
                    val wave = 0.5f + 0.5f * sin(tickPhase * 1.6f + i * 1.05f)
                    (0.22f + 0.68f * wave * barWeights[i]).coerceIn(0.18f, 0.96f)
                }
            }
            displayedLevels[i] = displayedLevels[i] * 0.42f + desired * 0.58f
        }
        invalidate()
    }

    override fun onDraw(canvas: Canvas) {
        super.onDraw(canvas)
        val w = width.toFloat()
        val h = height.toFloat()
        if (w <= 0f || h <= 0f) return
        val slotW = w / barCount
        val barW = (slotW * 0.46f).coerceAtLeast(3f)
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
