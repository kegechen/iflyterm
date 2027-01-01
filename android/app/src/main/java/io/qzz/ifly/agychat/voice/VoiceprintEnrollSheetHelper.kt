package io.qzz.ifly.agychat.voice

import android.Manifest
import android.animation.ValueAnimator
import android.app.Activity
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.ColorStateList
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.RectF
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable
import android.net.Uri
import android.os.Handler
import android.os.Looper
import android.provider.Settings
import android.text.TextUtils
import android.view.Gravity
import android.view.HapticFeedbackConstants
import android.view.KeyEvent
import android.view.MotionEvent
import android.view.View
import android.view.ViewGroup
import android.widget.FrameLayout
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.app.ActivityCompat
import androidx.core.content.ContextCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import com.google.android.material.bottomsheet.BottomSheetDialog
import io.qzz.ifly.agychat.MaxHeightScrollView
import io.qzz.ifly.agychat.R
import io.qzz.ifly.agychat.ThemeHelper
import kotlinx.coroutines.CoroutineScope
import java.util.Locale
import kotlin.math.abs

/**
 * Single-layer BottomSheet for 3–5 sentence on-device voiceprint enrollment & instant match
 * verification (`voice_bargein_voiceprint_ui_design.md` §3).
 *
 * Guarantees:
 * - Always shown via `ThemeHelper.safeShowSheet(activity, sheet)` (zero bare `.show()`).
 * - `isDraggable = false` so press-and-hold recording never accidentally drags the sheet down.
 * - Binds `LifecycleOwner` (`onStop` / `onDismiss`) to guarantee immediate AudioRecord & engine release.
 * - Atomic commit: abandoning before 3 sentences NEVER overwrites any existing saved voiceprint.
 */
object VoiceprintEnrollSheetHelper {

    const val REQ_RECORD_AUDIO_ENROLL = 4921

    fun show(
        activity: Activity,
        scope: CoroutineScope,
        startInVerifyMode: Boolean = false,
        onProfileChanged: () -> Unit = {}
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        if (VoiceSessionService.isRunning()) {
            Toast.makeText(activity, "请先挂断通话后再录入或试测声纹", Toast.LENGTH_SHORT).show()
            return null
        }
        val dp = activity.resources.displayMetrics.density
        fun px(v: Int): Int = (v * dp).toInt()
        val night = ThemeHelper.isNightMode(activity)
        val mainHandler = Handler(Looper.getMainLooper())

        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        sheet.behavior.isDraggable = false

        val controller = VoiceprintEnrollmentController(activity.applicationContext, scope)
        var stepVerify = startInVerifyMode && VoiceprintStore.isEnrolled(activity)
        var currentPromptIdx = 0
        var analyzing = false
        var closeConfirmPending = false
        var autoAdvanceRunnable: Runnable? = null
        var lastLevelStateMs = 0L
        var lastLevelState = VoiceprintEnrollmentController.LiveLevelState.IDLE
        var holdStartMs = 0L
        var holdActive = false
        var released = false

        fun cleanupResources() {
            if (released) return
            released = true
            autoAdvanceRunnable?.let { mainHandler.removeCallbacks(it) }
            autoAdvanceRunnable = null
            controller.release()
        }

        lateinit var renderStage: () -> Unit

        val lifecycleOwner = activity as? LifecycleOwner
        val lifecycleObserver = object : DefaultLifecycleObserver {
            override fun onStop(owner: LifecycleOwner) {
                autoAdvanceRunnable?.let { mainHandler.removeCallbacks(it) }
                autoAdvanceRunnable = null
                controller.cancelActiveCapture()
                analyzing = false
                holdActive = false
                if (!released && sheet.isShowing) {
                    renderStage()
                }
            }

            override fun onDestroy(owner: LifecycleOwner) {
                cleanupResources()
                runCatching { sheet.dismiss() }
            }
        }
        lifecycleOwner?.lifecycle?.addObserver(lifecycleObserver)
        sheet.setOnDismissListener {
            lifecycleOwner?.lifecycle?.removeObserver(lifecycleObserver)
            cleanupResources()
        }

        fun boxBg(fill: Int, stroke: Int = Color.TRANSPARENT, radiusDp: Float = 12f): GradientDrawable =
            GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = radiusDp * dp
                setColor(fill)
                if (stroke != Color.TRANSPARENT) {
                    setStroke(px(1).coerceAtLeast(1), stroke)
                }
            }

        fun rippleBg(fill: Int, stroke: Int = Color.TRANSPARENT, radiusDp: Float = 12f): RippleDrawable {
            val content = boxBg(fill, stroke, radiusDp)
            val mask = boxBg(Color.WHITE, Color.TRANSPARENT, radiusDp)
            val rc = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
            return RippleDrawable(ColorStateList.valueOf(rc), content, mask)
        }

        // --- Header ---
        val headerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, px(6))
        }
        val tvTitle = TextView(activity).apply {
            textSize = 17f
            setTypeface(null, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            fontFeatureSettings = "tnum"
        }
        val btnClose = TextView(activity).apply {
            text = "✕"
            textSize = 15f
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            gravity = Gravity.CENTER
            minWidth = px(48)
            minHeight = px(48)
            contentDescription = "关闭声纹录入"
            background = rippleBg(Color.TRANSPARENT, Color.TRANSPARENT, 10f)
            isClickable = true
            isFocusable = true
        }
        headerRow.addView(tvTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        headerRow.addView(btnClose)
        root.addView(headerRow)

        val stageHost = FrameLayout(activity)
        val maxScrollH = (activity.resources.displayMetrics.heightPixels * 0.78f).toInt()
        val scroll = MaxHeightScrollView(activity, maxScrollH).apply {
            isVerticalScrollBarEnabled = false
            addView(stageHost)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        ThemeHelper.applyBottomSheetInsets(root, scrollView = scroll)

        fun hasMicPerm(): Boolean =
            ContextCompat.checkSelfPermission(activity, Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED

        fun attemptCloseSheet() {
            val hasActiveRecording = controller.isRecording()
            val hasUnsavedSamples = !stepVerify &&
                controller.enrolledCount() in 1 until VoiceprintMatcher.MIN_ENROLL_SAMPLES
            if (hasActiveRecording) {
                autoAdvanceRunnable?.let { mainHandler.removeCallbacks(it) }
                autoAdvanceRunnable = null
                controller.cancelActiveCapture()
                analyzing = false
                holdActive = false
                renderStage()
            }
            if ((hasActiveRecording || hasUnsavedSamples) && !closeConfirmPending) {
                closeConfirmPending = true
                Toast.makeText(
                    activity,
                    "当前录入尚未保存，再次点击关闭退出（原有声纹不受影响）",
                    Toast.LENGTH_SHORT
                ).show()
                return
            }
            sheet.dismiss()
        }

        // Intercept system Back key & outside scrim tap so unsaved enrollment is never silently dropped.
        sheet.setCancelable(false)
        sheet.setCanceledOnTouchOutside(false)
        sheet.setOnKeyListener { _, keyCode, event ->
            if (keyCode == KeyEvent.KEYCODE_BACK && event.action == KeyEvent.ACTION_UP) {
                attemptCloseSheet()
                true
            } else {
                false
            }
        }

        btnClose.setOnClickListener { attemptCloseSheet() }

        // --- Permission Guide Stage ---
        fun buildPermissionView(): View {
            val col = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                gravity = Gravity.CENTER_HORIZONTAL
                setPadding(px(8), px(18), px(8), px(14))
            }
            val icon = ImageView(activity).apply {
                setImageResource(R.drawable.ic_voice_mic)
                setColorFilter(Color.parseColor("#2563EB"))
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            }
            col.addView(icon, LinearLayout.LayoutParams(px(36), px(36)).apply { bottomMargin = px(12) })
            col.addView(TextView(activity).apply {
                text = "需要麦克风权限以本地录入本人声纹"
                textSize = 15f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                gravity = Gravity.CENTER
            })
            col.addView(TextView(activity).apply {
                text = "仅在本地提取声纹特征并加密保存，原始录音用完立即清零，绝不上传云端。"
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                gravity = Gravity.CENTER
                setLineSpacing(0f, 1.35f)
                setPadding(px(8), px(8), px(8), px(16))
            })
            val btnGrant = TextView(activity).apply {
                text = "授权麦克风"
                textSize = 14f
                setTypeface(null, Typeface.BOLD)
                setTextColor(Color.WHITE)
                gravity = Gravity.CENTER
                minHeight = px(48)
                background = rippleBg(Color.parseColor("#2563EB"), Color.TRANSPARENT, 12f)
                setPadding(px(20), px(12), px(20), px(12))
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    ActivityCompat.requestPermissions(activity, arrayOf(Manifest.permission.RECORD_AUDIO), REQ_RECORD_AUDIO_ENROLL)
                    sheet.dismiss()
                }
            }
            col.addView(btnGrant, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = px(8)
            })
            val btnSettings = TextView(activity).apply {
                text = "若已永久拒绝，前往系统权限设置"
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                gravity = Gravity.CENTER
                minHeight = px(44)
                background = rippleBg(Color.TRANSPARENT, Color.TRANSPARENT, 10f)
                setPadding(px(12), px(10), px(12), px(10))
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    runCatching {
                        activity.startActivity(
                            Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS).apply {
                                data = Uri.fromParts("package", activity.packageName, null)
                            }
                        )
                    }
                    sheet.dismiss()
                }
            }
            col.addView(btnSettings)
            return col
        }

        // --- Stage 1: 3-5 Sentence Enrollment View ---
        fun buildEnrollView(): View {
            val total = VoiceprintEnrollmentController.PROMPTS.size
            val doneCount = controller.enrolledCount()
            val idx = currentPromptIdx.coerceIn(0, total - 1)
            tvTitle.text = "录入本人声纹（${minOf(doneCount + 1, total)} / $total 句）"

            val col = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                setPadding(0, px(2), 0, px(8))
            }

            // 5-step progress row
            val stepsRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(0, 0, 0, px(12))
            }
            val dotsRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            for (i in 0 until total) {
                val isDone = i < doneCount
                val isCurrent = i == idx && !isDone
                val dotBg = when {
                    isDone -> Color.parseColor(if (night) "#0F2A24" else "#ECFDF5")
                    isCurrent -> Color.parseColor("#2563EB")
                    else -> ContextCompat.getColor(activity, R.color.bg_input)
                }
                val dotFg = when {
                    isDone -> Color.parseColor(if (night) "#34D399" else "#047857")
                    isCurrent -> Color.WHITE
                    else -> ContextCompat.getColor(activity, R.color.text_muted)
                }
                val dot = TextView(activity).apply {
                    text = if (isDone) "✓\uFE0E" else "${i + 1}"
                    textSize = 11.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(dotFg)
                    gravity = Gravity.CENTER
                    fontFeatureSettings = "tnum"
                    background = boxBg(dotBg, Color.TRANSPARENT, 999f)
                }
                dotsRow.addView(dot, LinearLayout.LayoutParams(px(24), px(24)).apply {
                    marginEnd = px(6)
                })
            }
            stepsRow.addView(dotsRow, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            stepsRow.addView(TextView(activity).apply {
                text = "至少 3 句生效"
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            })
            col.addView(stepsRow)

            // Prompt & live waveform card
            val promptCard = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                gravity = Gravity.CENTER_HORIZONTAL
                background = boxBg(
                    ContextCompat.getColor(activity, R.color.bg_card),
                    ContextCompat.getColor(activity, R.color.border_subtle),
                    14f
                )
                setPadding(px(16), px(16), px(16), px(16))
            }
            promptCard.addView(TextView(activity).apply {
                text = if (idx >= 3) "高噪增强句 · 请用平时对话的自然语速朗读：" else "请用平时对话的自然语速朗读："
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                gravity = Gravity.CENTER
            })
            promptCard.addView(TextView(activity).apply {
                text = "「${VoiceprintEnrollmentController.PROMPTS[idx]}」"
                textSize = 19.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                gravity = Gravity.CENTER
                setLineSpacing(0f, 1.3f)
                setPadding(0, px(12), 0, px(14))
            })

            val waveView = VoiceLevelWaveView(activity, night).apply {
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            }
            promptCard.addView(waveView, LinearLayout.LayoutParams(px(140), px(44)).apply {
                bottomMargin = px(10)
            })

            val tvLivePill = TextView(activity).apply {
                text = "准备就绪 · 点击或按住开始朗读"
                textSize = 12f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                gravity = Gravity.CENTER
                minHeight = px(28)
                background = boxBg(ContextCompat.getColor(activity, R.color.bg_input), Color.TRANSPARENT, 999f)
                setPadding(px(12), px(5), px(12), px(5))
            }
            promptCard.addView(tvLivePill)
            col.addView(promptCard, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = px(14)
            })

            // Quality check feedback banner (shown on error or warning)
            val tvFeedback = TextView(activity).apply {
                textSize = 12.5f
                setLineSpacing(0f, 1.3f)
                visibility = View.GONE
                setPadding(px(12), px(8), px(12), px(8))
            }
            col.addView(tvFeedback, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = px(10)
            })

            fun applyPillStyle(text: String, fgLight: String, bgLight: String, fgDark: String, bgDark: String) {
                tvLivePill.text = text
                tvLivePill.setTextColor(Color.parseColor(if (night) fgDark else fgLight))
                tvLivePill.background = boxBg(Color.parseColor(if (night) bgDark else bgLight), Color.TRANSPARENT, 999f)
            }

            // Dual-mode 56dp primary record button (hold-to-speak OR tap-start / tap-stop)
            val btnRecord = TextView(activity).apply {
                text = "按住说话 / 点击录音"
                textSize = 14.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(Color.WHITE)
                gravity = Gravity.CENTER
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                fontFeatureSettings = "tnum"
                minHeight = px(56)
                background = rippleBg(Color.parseColor("#2563EB"), Color.TRANSPARENT, 28f)
                setPadding(px(14), px(14), px(14), px(14))
                isClickable = true
                isFocusable = true
            }

            fun beginEnrollRecording() {
                if (analyzing || controller.isRecording()) return
                if (VoiceSessionService.isRunning()) {
                    Toast.makeText(activity, "请先挂断通话后再录入或试测声纹", Toast.LENGTH_SHORT).show()
                    return
                }
                closeConfirmPending = false
                autoAdvanceRunnable?.let { mainHandler.removeCallbacks(it) }
                tvFeedback.visibility = View.GONE
                btnRecord.text = "录音中 0.0s · 松手/再点结束"
                btnRecord.background = rippleBg(Color.parseColor("#047857"), Color.TRANSPARENT, 28f)
                btnRecord.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
                lastLevelStateMs = 0L
                controller.startEnrollCapture(
                    onLiveFeedback = { fb ->
                        waveView.setLevel(fb.normalizedLevel)
                        btnRecord.text = String.format(Locale.US, "录音中 %.1fs · 松手/再点结束", fb.elapsedMs / 1000f)
                        val now = System.currentTimeMillis()
                        if (fb.levelState != lastLevelState && (now - lastLevelStateMs) >= 350L) {
                            lastLevelState = fb.levelState
                            lastLevelStateMs = now
                            when (fb.levelState) {
                                VoiceprintEnrollmentController.LiveLevelState.NORMAL ->
                                    applyPillStyle("音量适中 · 保持当前距离", "#166534", "#F0FDF4", "#4ADE80", "#2422C55E")
                                VoiceprintEnrollmentController.LiveLevelState.TOO_QUIET ->
                                    applyPillStyle("声音偏轻 · 请靠近手机麦克风", "#B91C1C", "#FEF2F2", "#FCA5A5", "#29EF4444")
                                VoiceprintEnrollmentController.LiveLevelState.TOO_NOISY ->
                                    applyPillStyle("环境较吵 · 建议换安静处或贴近话筒", "#92400E", "#FFFBEB", "#FBBF24", "#24F59E0B")
                                VoiceprintEnrollmentController.LiveLevelState.CLIPPING ->
                                    applyPillStyle("声音过近 · 略微拿远防失真", "#92400E", "#FFFBEB", "#FBBF24", "#24F59E0B")
                                VoiceprintEnrollmentController.LiveLevelState.IDLE -> Unit
                            }
                        }
                    },
                    onAnalyzing = {
                        analyzing = true
                        waveView.setLevel(0f)
                        btnRecord.isEnabled = false
                        btnRecord.text = "正在分析声纹特征…"
                        btnRecord.background = rippleBg(Color.parseColor("#334155"), Color.TRANSPARENT, 28f)
                    },
                    onFinished = { outcome ->
                        analyzing = false
                        btnRecord.isEnabled = true
                        waveView.setLevel(0f)
                        if (outcome.accepted) {
                            btnRecord.performHapticFeedback(HapticFeedbackConstants.CONFIRM)
                            if (outcome.warning) {
                                tvFeedback.visibility = View.VISIBLE
                                tvFeedback.text = outcome.message
                                tvFeedback.setTextColor(Color.parseColor(if (night) "#FBBF24" else "#92400E"))
                                tvFeedback.background = boxBg(Color.parseColor(if (night) "#24F59E0B" else "#FFFBEB"), Color.TRANSPARENT, 10f)
                            } else {
                                applyPillStyle("第 ${outcome.enrolledCount} 句清晰有效 ✓\uFE0E", "#166534", "#F0FDF4", "#4ADE80", "#2422C55E")
                            }
                            if (outcome.enrolledCount >= total) {
                                val built = controller.commitEnrolledProfile()
                                if (built.profile != null) {
                                    onProfileChanged()
                                    VoiceSessionService.sendCommand(activity, VoiceSessionService.ACTION_REFRESH_PREFS)
                                    stepVerify = true
                                    renderStage()
                                } else {
                                    controller.resetSamples()
                                    currentPromptIdx = 0
                                    Toast.makeText(activity, built.errorMessage, Toast.LENGTH_LONG).show()
                                    renderStage()
                                }
                            } else {
                                currentPromptIdx = outcome.enrolledCount
                                val r = Runnable {
                                    if (!released && sheet.isShowing) renderStage()
                                }
                                autoAdvanceRunnable = r
                                mainHandler.postDelayed(r, 650L)
                            }
                        } else {
                            btnRecord.text = "重录本句（按住或点击）"
                            btnRecord.background = rippleBg(Color.parseColor("#2563EB"), Color.TRANSPARENT, 28f)
                            tvFeedback.visibility = View.VISIBLE
                            tvFeedback.text = outcome.message
                            tvFeedback.setTextColor(Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"))
                            tvFeedback.background = boxBg(Color.parseColor(if (night) "#29EF4444" else "#FEF2F2"), Color.TRANSPARENT, 10f)
                        }
                    }
                )
            }

            var enrollTouchHandled = false
            btnRecord.setOnTouchListener { v, ev ->
                if (analyzing) return@setOnTouchListener true
                when (ev.actionMasked) {
                    MotionEvent.ACTION_DOWN -> {
                        v.drawableHotspotChanged(ev.x, ev.y)
                        v.isPressed = true
                        holdStartMs = System.currentTimeMillis()
                        if (!controller.isRecording()) {
                            holdActive = true
                            beginEnrollRecording()
                        } else {
                            holdActive = false
                        }
                        true
                    }
                    MotionEvent.ACTION_UP -> {
                        v.isPressed = false
                        val heldMs = System.currentTimeMillis() - holdStartMs
                        if (holdActive && heldMs >= 450L) {
                            // Press-and-hold release -> finish recording
                            controller.stopRecordingEarly()
                        } else if (!holdActive && controller.isRecording()) {
                            // Second tap to stop
                            controller.stopRecordingEarly()
                        }
                        holdActive = false
                        enrollTouchHandled = true
                        v.performClick()
                        true
                    }
                    MotionEvent.ACTION_CANCEL -> {
                        v.isPressed = false
                        if (holdActive && controller.isRecording()) {
                            controller.stopRecordingEarly()
                        }
                        holdActive = false
                        true
                    }
                    else -> false
                }
            }
            btnRecord.setOnClickListener {
                // Consume synthetic performClick() from touch; only run toggle on TalkBack/keyboard click.
                if (enrollTouchHandled) {
                    enrollTouchHandled = false
                    return@setOnClickListener
                }
                if (!analyzing) {
                    if (controller.isRecording()) controller.stopRecordingEarly() else beginEnrollRecording()
                }
            }

            col.addView(
                btnRecord,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = px(10)
                }
            )

            // Secondary action row: re-record previous / finish early (>= 3 samples)
            if (doneCount > 0) {
                val secRow = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER
                }
                val btnRedoPrev = TextView(activity).apply {
                    text = "重录上一句"
                    textSize = 13f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                    gravity = Gravity.CENTER
                    minHeight = px(44)
                    background = rippleBg(ContextCompat.getColor(activity, R.color.bg_input), Color.TRANSPARENT, 10f)
                    setPadding(px(12), px(10), px(12), px(10))
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        if (analyzing || controller.isRecording()) return@setOnClickListener
                        controller.removeLastSample()
                        currentPromptIdx = controller.enrolledCount()
                        renderStage()
                    }
                }
                secRow.addView(btnRedoPrev, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

                if (controller.canFinishNow()) {
                    val btnFinishNow = TextView(activity).apply {
                        text = "直接完成（${doneCount}句）"
                        textSize = 13f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(Color.parseColor(if (night) "#34D399" else "#047857"))
                        gravity = Gravity.CENTER
                        maxLines = 1
                        ellipsize = TextUtils.TruncateAt.END
                        minHeight = px(44)
                        background = rippleBg(
                            Color.parseColor(if (night) "#2410B981" else "#ECFDF5"),
                            Color.TRANSPARENT,
                            10f
                        )
                        setPadding(px(8), px(10), px(8), px(10))
                        isClickable = true
                        isFocusable = true
                        setOnClickListener {
                            if (analyzing || controller.isRecording()) return@setOnClickListener
                            val built = controller.commitEnrolledProfile()
                            if (built.profile != null) {
                                onProfileChanged()
                                VoiceSessionService.sendCommand(activity, VoiceSessionService.ACTION_REFRESH_PREFS)
                                stepVerify = true
                                renderStage()
                            } else {
                                Toast.makeText(activity, built.errorMessage, Toast.LENGTH_LONG).show()
                            }
                        }
                    }
                    secRow.addView(
                        btnFinishNow,
                        LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.3f).apply {
                            marginStart = px(8)
                        }
                    )
                }
                col.addView(secRow)
            }
            return col
        }

        // --- Stage 2: Enrolled Success & Instant Match Verify View ---
        fun buildVerifyView(): View {
            val count = VoiceprintStore.enrolledSampleCount(activity)
            tvTitle.text = "声纹识别效果试测"

            val col = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                setPadding(0, px(2), 0, px(8))
            }

            // Summary banner
            val banner = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                background = boxBg(
                    Color.parseColor(if (night) "#2410B981" else "#ECFDF5"),
                    Color.TRANSPARENT,
                    12f
                )
                setPadding(px(12), px(10), px(12), px(10))
            }
            banner.addView(TextView(activity).apply {
                text = "✓\uFE0E"
                textSize = 15f
                setTypeface(null, Typeface.BOLD)
                setTextColor(Color.parseColor(if (night) "#34D399" else "#047857"))
                setPadding(0, 0, px(8), 0)
            })
            val bannerCol = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
            bannerCol.addView(TextView(activity).apply {
                text = "本人声纹已录入（$count 句样本）"
                textSize = 13.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(Color.parseColor(if (night) "#34D399" else "#047857"))
            })
            bannerCol.addView(TextView(activity).apply {
                text = "现在说一句话验证本人命中，也可让旁人或外放说话测试自动拦截"
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setPadding(0, px(2), 0, 0)
            })
            banner.addView(bannerCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            col.addView(banner, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = px(12)
            })

            // Verify card with live gauge
            val card = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = boxBg(
                    ContextCompat.getColor(activity, R.color.bg_card),
                    ContextCompat.getColor(activity, R.color.border_subtle),
                    14f
                )
                setPadding(px(14), px(14), px(14), px(14))
            }
            val waveView = VoiceLevelWaveView(activity, night)
            card.addView(waveView, LinearLayout.LayoutParams(px(140), px(40)).apply {
                gravity = Gravity.CENTER_HORIZONTAL
                bottomMargin = px(10)
            })

            val gaugeView = MatchGaugeView(activity, night)
            val sens = VoiceModelPluginStore.getBargeInSensitivityEnum(activity)
            val curProf = VoiceBargeInConfig.profileFor(sens, VoiceBargeInConfig.BargeInAudioRoute.ROUTE_SPEAKER_AEC, true)
            gaugeView.setResult(0, VoiceprintMatcher.scoreToDisplayPercent(curProf.voiceprintBaseThreshold), false)
            card.addView(gaugeView, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, px(18)).apply {
                bottomMargin = px(8)
            })

            val tvScoreResult = TextView(activity).apply {
                text = "当前档位（${sens.displayLabel}）放行阈值：${VoiceprintMatcher.scoreToDisplayPercent(curProf.voiceprintBaseThreshold)}%"
                textSize = 13f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                gravity = Gravity.CENTER
                fontFeatureSettings = "tnum"
                setLineSpacing(0f, 1.3f)
            }
            card.addView(tvScoreResult, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = px(12)
            })

            val btnTest = TextView(activity).apply {
                text = "按住或点击说一句试测"
                textSize = 14f
                setTypeface(null, Typeface.BOLD)
                setTextColor(Color.WHITE)
                gravity = Gravity.CENTER
                fontFeatureSettings = "tnum"
                minHeight = px(48)
                background = rippleBg(Color.parseColor("#2563EB"), Color.TRANSPARENT, 24f)
                setPadding(px(16), px(12), px(16), px(12))
                isClickable = true
                isFocusable = true
            }

            fun beginVerifyRecording() {
                if (analyzing || controller.isRecording()) return
                if (VoiceSessionService.isRunning()) {
                    Toast.makeText(activity, "请先挂断通话后再录入或试测声纹", Toast.LENGTH_SHORT).show()
                    return
                }
                btnTest.text = "试测录音中 0.0s（松手或再点结束）"
                btnTest.background = rippleBg(Color.parseColor("#047857"), Color.TRANSPARENT, 24f)
                controller.startVerifyTestCapture(
                    onLiveFeedback = { fb ->
                        waveView.setLevel(fb.normalizedLevel)
                        btnTest.text = String.format(Locale.US, "试测录音中 %.1fs（松手或再点结束）", fb.elapsedMs / 1000f)
                    },
                    onAnalyzing = {
                        analyzing = true
                        waveView.setLevel(0f)
                        btnTest.isEnabled = false
                        btnTest.text = "正在比对声纹匹配度…"
                        btnTest.background = rippleBg(Color.parseColor("#334155"), Color.TRANSPARENT, 24f)
                    },
                    onFinished = { out ->
                        analyzing = false
                        btnTest.isEnabled = true
                        btnTest.text = "再次说一句试测"
                        btnTest.background = rippleBg(Color.parseColor("#2563EB"), Color.TRANSPARENT, 24f)
                        waveView.setLevel(0f)
                        gaugeView.setResult(out.scorePercent, out.thresholdPercent, out.matched)
                        tvScoreResult.text = out.message
                        tvScoreResult.setTextColor(
                            if (!out.ok) {
                                Color.parseColor(if (night) "#FCA5A5" else "#B91C1C")
                            } else if (out.matched) {
                                Color.parseColor(if (night) "#34D399" else "#047857")
                            } else {
                                Color.parseColor(if (night) "#FBBF24" else "#B45309")
                            }
                        )
                    }
                )
            }

            var vHoldStart = 0L
            var vHoldActive = false
            var verifyTouchHandled = false
            btnTest.setOnTouchListener { v, ev ->
                if (analyzing) return@setOnTouchListener true
                when (ev.actionMasked) {
                    MotionEvent.ACTION_DOWN -> {
                        v.drawableHotspotChanged(ev.x, ev.y)
                        v.isPressed = true
                        vHoldStart = System.currentTimeMillis()
                        if (!controller.isRecording()) {
                            vHoldActive = true
                            beginVerifyRecording()
                        } else {
                            vHoldActive = false
                        }
                        true
                    }
                    MotionEvent.ACTION_UP -> {
                        v.isPressed = false
                        val held = System.currentTimeMillis() - vHoldStart
                        if (vHoldActive && held >= 450L) {
                            controller.stopRecordingEarly()
                        } else if (!vHoldActive && controller.isRecording()) {
                            controller.stopRecordingEarly()
                        }
                        vHoldActive = false
                        verifyTouchHandled = true
                        v.performClick()
                        true
                    }
                    MotionEvent.ACTION_CANCEL -> {
                        v.isPressed = false
                        if (vHoldActive && controller.isRecording()) controller.stopRecordingEarly()
                        vHoldActive = false
                        true
                    }
                    else -> false
                }
            }
            btnTest.setOnClickListener {
                if (verifyTouchHandled) {
                    verifyTouchHandled = false
                    return@setOnClickListener
                }
                if (!analyzing) {
                    if (controller.isRecording()) controller.stopRecordingEarly() else beginVerifyRecording()
                }
            }

            card.addView(btnTest, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            col.addView(card, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = px(14)
            })

            // Bottom 48dp action bar
            val footer = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
            }
            val btnReenroll = TextView(activity).apply {
                text = "重新录入"
                textSize = 13.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                gravity = Gravity.CENTER
                minHeight = px(48)
                background = rippleBg(
                    ContextCompat.getColor(activity, R.color.bg_input),
                    ContextCompat.getColor(activity, R.color.border_subtle),
                    12f
                )
                setPadding(px(12), px(12), px(12), px(12))
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    if (analyzing || controller.isRecording()) return@setOnClickListener
                    controller.resetSamples()
                    currentPromptIdx = 0
                    stepVerify = false
                    renderStage()
                }
            }
            val btnDone = TextView(activity).apply {
                text = "完成并启用"
                textSize = 13.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(Color.WHITE)
                gravity = Gravity.CENTER
                minHeight = px(48)
                background = rippleBg(Color.parseColor("#2563EB"), Color.TRANSPARENT, 12f)
                setPadding(px(12), px(12), px(12), px(12))
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    VoiceModelPluginStore.setVoiceprintEnabled(activity, true)
                    VoiceSessionService.sendCommand(activity, VoiceSessionService.ACTION_REFRESH_PREFS)
                    onProfileChanged()
                    Toast.makeText(activity, "本人声纹保护已启用", Toast.LENGTH_SHORT).show()
                    sheet.dismiss()
                }
            }
            footer.addView(btnReenroll, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = px(10)
            })
            footer.addView(btnDone, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.3f))
            col.addView(footer)
            return col
        }

        renderStage = {
            stageHost.removeAllViews()
            val v = when {
                !hasMicPerm() -> {
                    tvTitle.text = "麦克风权限授权"
                    buildPermissionView()
                }
                stepVerify -> buildVerifyView()
                else -> buildEnrollView()
            }
            stageHost.addView(v, FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        }
        renderStage()

        sheet.setContentView(root)
        if (!ThemeHelper.safeShowSheet(activity, sheet)) {
            cleanupResources()
            return null
        }
        return sheet
    }

    /**
     * 16-bar symmetric damped audio waveform indicator (respects system reduced-motion setting).
     */
    private class VoiceLevelWaveView(context: Context, private val night: Boolean) : View(context) {
        private val barCount = 16
        private val dp = resources.displayMetrics.density
        private val barPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            style = Paint.Style.FILL
            color = Color.parseColor(if (night) "#60A5FA" else "#2563EB")
        }
        private val rect = RectF()
        private var smoothedLevel = 0f

        fun setLevel(level: Float) {
            val clamped = level.coerceIn(0f, 1f)
            smoothedLevel = if (ValueAnimator.areAnimatorsEnabled()) {
                smoothedLevel * 0.55f + clamped * 0.45f
            } else {
                clamped
            }
            invalidate()
        }

        override fun onDraw(canvas: Canvas) {
            super.onDraw(canvas)
            val w = width.toFloat()
            val h = height.toFloat()
            if (w <= 0f || h <= 0f) return
            // Respect system reduced-motion setting: render a calm static horizontal level meter.
            if (!ValueAnimator.areAnimatorsEnabled()) {
                val trackH = 8f * dp
                val top = (h - trackH) * 0.5f
                val trackPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
                    color = Color.parseColor(if (night) "#334155" else "#E2E8F0")
                }
                rect.set(0f, top, w, top + trackH)
                canvas.drawRoundRect(rect, trackH * 0.5f, trackH * 0.5f, trackPaint)
                val fillW = (w * smoothedLevel.coerceIn(0.06f, 1f))
                rect.set(0f, top, fillW, top + trackH)
                canvas.drawRoundRect(rect, trackH * 0.5f, trackH * 0.5f, barPaint)
                return
            }
            val barW = 4f * dp
            val gap = 4f * dp
            val totalW = barCount * barW + (barCount - 1) * gap
            val startX = ((w - totalW) * 0.5f).coerceAtLeast(0f)
            val centerIdx = (barCount - 1) / 2f
            val minH = 6f * dp
            val maxH = (h - 4f * dp).coerceAtLeast(minH)
            for (i in 0 until barCount) {
                val dist = abs(i - centerIdx) / centerIdx
                val envelope = (1f - dist * 0.65f).coerceIn(0.2f, 1f)
                val barH = (minH + (maxH - minH) * smoothedLevel * envelope).coerceIn(minH, maxH)
                val left = startX + i * (barW + gap)
                val top = (h - barH) * 0.5f
                rect.set(left, top, left + barW, top + barH)
                canvas.drawRoundRect(rect, barW * 0.5f, barW * 0.5f, barPaint)
            }
        }
    }

    /**
     * Horizontal 8dp match gauge with threshold marker (`voice_bargein_voiceprint_ui_design.md` §3.3).
     */
    private class MatchGaugeView(context: Context, private val night: Boolean) : View(context) {
        init {
            importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        private val dp = resources.displayMetrics.density
        private var scorePct = 0
        private var thresholdPct = 56
        private var matched = false

        private val trackPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            color = Color.parseColor(if (night) "#334155" else "#E2E8F0")
        }
        private val fillPaint = Paint(Paint.ANTI_ALIAS_FLAG)
        private val markerPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            color = Color.parseColor(if (night) "#F8FAFC" else "#0F172A")
            strokeWidth = 2f * dp
        }
        private val rect = RectF()

        fun setResult(scorePercent: Int, thresholdPercent: Int, isMatched: Boolean) {
            scorePct = scorePercent.coerceIn(0, 100)
            thresholdPct = thresholdPercent.coerceIn(1, 99)
            matched = isMatched
            fillPaint.color = Color.parseColor(
                when {
                    scorePct == 0 -> if (night) "#334155" else "#E2E8F0"
                    matched -> if (night) "#34D399" else "#047857"
                    else -> if (night) "#FBBF24" else "#B45309"
                }
            )
            invalidate()
        }

        override fun onDraw(canvas: Canvas) {
            super.onDraw(canvas)
            val w = width.toFloat()
            val h = height.toFloat()
            if (w <= 0f || h <= 0f) return
            val barH = 8f * dp
            val top = (h - barH) * 0.5f
            val r = barH * 0.5f
            rect.set(0f, top, w, top + barH)
            canvas.drawRoundRect(rect, r, r, trackPaint)
            if (scorePct > 0) {
                val fillW = (w * (scorePct / 100f)).coerceAtLeast(barH)
                rect.set(0f, top, fillW.coerceAtMost(w), top + barH)
                canvas.drawRoundRect(rect, r, r, fillPaint)
            }
            val mx = w * (thresholdPct / 100f)
            canvas.drawLine(mx, top - 3f * dp, mx, top + barH + 3f * dp, markerPaint)
        }
    }
}
