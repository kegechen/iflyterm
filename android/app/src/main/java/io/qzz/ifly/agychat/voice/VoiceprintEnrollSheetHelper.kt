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
import io.qzz.ifly.agychat.GlobalMoreSheetHelper
import io.qzz.ifly.agychat.MaxHeightScrollView
import io.qzz.ifly.agychat.R
import io.qzz.ifly.agychat.ThemeHelper
import io.qzz.ifly.agychat.UiFormatHelper
import kotlinx.coroutines.CoroutineScope
import kotlin.math.abs

/**
 * Redesigned single-layer BottomSheet for on-device voiceprint enrollment & instant match
 * verification (`voiceprint_enroll_redesign.md` 1:1 implementation).
 *
 * Key UX & safety guarantees:
 * - 100% pure single-tap (`setOnClickListener` only; zero `setOnTouchListener` / 450ms trap).
 * - Default 3-sentence hands-free continuous flow (~10s) with auto end-of-utterance stop +
 *   "我读完了" manual fallback; optional +2 noise-hardening sentences accessible from Verify page.
 * - Global Single Status Slot inside the prompt card (physically eliminates duplicate red banners).
 * - Shown via `GlobalMoreSheetHelper.safeShowMenuChainSheet` (zero bare `.show()`, `isDraggable = false`).
 * - Atomic commit: abandoning before completion never overwrites an existing saved voiceprint.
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
        var supplementMode = false
        var supplementBaselineCount = 0
        var currentPromptIdx = 0
        var analyzing = false
        var autoStartNextSentence = false
        var justPassedSentenceCount = 0
        var closeConfirmPending = false
        var autoAdvanceRunnable: Runnable? = null
        var lastLevelStateMs = 0L
        var lastLevelState = VoiceprintEnrollmentController.LiveLevelState.IDLE
        var released = false

        fun cancelAutoAdvance() {
            autoAdvanceRunnable?.let { mainHandler.removeCallbacks(it) }
            autoAdvanceRunnable = null
        }

        fun cleanupResources() {
            if (released) return
            released = true
            cancelAutoAdvance()
            controller.release()
        }

        lateinit var renderStage: () -> Unit

        val lifecycleOwner = activity as? LifecycleOwner
        val lifecycleObserver = object : DefaultLifecycleObserver {
            override fun onStop(owner: LifecycleOwner) {
                cancelAutoAdvance()
                autoStartNextSentence = false
                controller.cancelActiveCapture()
                analyzing = false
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

        fun boxBg(fill: Int, stroke: Int = Color.TRANSPARENT, radiusDp: Float = 12f, strokeWidthDp: Float = 1f): GradientDrawable =
            GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = radiusDp * dp
                setColor(fill)
                if (stroke != Color.TRANSPARENT) {
                    setStroke((strokeWidthDp * dp).toInt().coerceAtLeast(1), stroke)
                }
            }

        fun rippleBg(fill: Int, stroke: Int = Color.TRANSPARENT, radiusDp: Float = 12f, strokeWidthDp: Float = 1f): RippleDrawable {
            val content = boxBg(fill, stroke, radiusDp, strokeWidthDp)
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
            text = "✕\uFE0E"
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
            val targetCount = if (supplementMode) VoiceprintMatcher.MAX_ENROLL_SAMPLES else VoiceprintMatcher.MIN_ENROLL_SAMPLES
            val unsavedCount = controller.enrolledCount()
            val hasUnsavedSamples = !stepVerify &&
                ((!supplementMode && unsavedCount in 1 until targetCount) ||
                    (supplementMode && unsavedCount > supplementBaselineCount && unsavedCount < targetCount))
            if (hasActiveRecording) {
                cancelAutoAdvance()
                autoStartNextSentence = false
                controller.cancelActiveCapture()
                analyzing = false
                renderStage()
            }
            if ((hasActiveRecording || hasUnsavedSamples) && !closeConfirmPending) {
                val hadPendingAutoAdvance = autoAdvanceRunnable != null
                cancelAutoAdvance()
                autoStartNextSentence = false
                closeConfirmPending = true
                if (hadPendingAutoAdvance) {
                    renderStage()
                }
                Toast.makeText(
                    activity,
                    "当前录入尚未保存，再次点击关闭退出（原有声纹不受影响）",
                    Toast.LENGTH_SHORT
                ).show()
                return
            }
            sheet.dismiss()
        }

        sheet.setCancelable(false)
        sheet.setCanceledOnTouchOutside(false)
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

        // --- Stage 1: Pure Single-Tap Hands-Free Enrollment View (3 sentences default, 5 in supplement) ---
        fun buildEnrollView(): View {
            val targetCount = if (supplementMode) {
                VoiceprintMatcher.MAX_ENROLL_SAMPLES
            } else {
                VoiceprintMatcher.MIN_ENROLL_SAMPLES
            }
            val doneCount = controller.enrolledCount()
            val idx = currentPromptIdx.coerceIn(0, VoiceprintEnrollmentController.PROMPTS.lastIndex)
            val displayStep = minOf(doneCount + 1, targetCount)
            tvTitle.text = if (supplementMode) {
                "补充抗噪样本（$displayStep / $targetCount）"
            } else {
                "录入本人声纹（$displayStep / $targetCount）"
            }

            val col = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                setPadding(0, px(2), 0, px(6))
            }

            // Capsule Stepper Row (3 big capsules in default mode; 5 compact capsules in supplement mode)
            val stepsRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(0, 0, 0, px(12))
            }
            val dotsRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            val dotSize = px(if (targetCount <= 3) 26 else 22)
            val lineW = px(if (targetCount <= 3) 18 else 10)
            for (i in 0 until targetCount) {
                val isDone = i < doneCount
                val isCurrent = i == idx && !isDone
                val dotBg = when {
                    isDone -> Color.parseColor(if (night) "#0D2B22" else "#ECFDF5")
                    isCurrent -> Color.parseColor("#2563EB")
                    else -> ContextCompat.getColor(activity, R.color.bg_input)
                }
                val dotFg = when {
                    isDone -> Color.parseColor(if (night) "#6EE7B7" else "#047857")
                    isCurrent -> Color.WHITE
                    else -> ContextCompat.getColor(activity, R.color.text_muted)
                }
                val dot = TextView(activity).apply {
                    text = if (isDone) "✓\uFE0E" else "${i + 1}"
                    textSize = if (targetCount <= 3) 12f else 11f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(dotFg)
                    gravity = Gravity.CENTER
                    fontFeatureSettings = "tnum"
                    background = boxBg(dotBg, Color.TRANSPARENT, 999f)
                }
                dotsRow.addView(dot, LinearLayout.LayoutParams(dotSize, dotSize))
                if (i < targetCount - 1) {
                    val connector = View(activity).apply {
                        val lineColor = if (i < doneCount) {
                            Color.parseColor(if (night) "#34D399" else "#047857")
                        } else {
                            ContextCompat.getColor(activity, R.color.border_subtle)
                        }
                        setBackgroundColor(lineColor)
                    }
                    dotsRow.addView(connector, LinearLayout.LayoutParams(lineW, px(2)).apply {
                        marginStart = px(4)
                        marginEnd = px(4)
                    })
                }
            }
            stepsRow.addView(dotsRow, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            val rightHintText = when {
                justPassedSentenceCount > 0 -> "第 $justPassedSentenceCount 句已通过"
                doneCount == 0 && !supplementMode -> "约 10 秒完成"
                else -> "还差 ${(targetCount - doneCount).coerceAtLeast(1)} 句"
            }
            val rightHintColor = if (justPassedSentenceCount > 0) {
                Color.parseColor(if (night) "#6EE7B7" else "#047857")
            } else {
                ContextCompat.getColor(activity, R.color.text_muted)
            }
            stepsRow.addView(TextView(activity).apply {
                text = rightHintText
                textSize = 12f
                setTypeface(null, if (justPassedSentenceCount > 0) Typeface.BOLD else Typeface.NORMAL)
                setTextColor(rightHintColor)
                fontFeatureSettings = "tnum"
            })
            col.addView(stepsRow)

            // Prompt Card with Global Single Status Slot (zero duplicate tvFeedback banner!)
            val cardDefaultBorder = ContextCompat.getColor(activity, R.color.border_subtle)
            val cardListeningBorder = Color.parseColor(if (night) "#34D399" else "#10B981")
            val cardErrorBorder = Color.parseColor(if (night) "#FCA5A5" else "#DC2626")
            val cardFill = ContextCompat.getColor(activity, R.color.bg_card)

            val promptCard = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                gravity = Gravity.CENTER_HORIZONTAL
                background = boxBg(cardFill, cardDefaultBorder, 14f, 1f)
                setPadding(px(16), px(16), px(16), px(16))
            }
            val tvPromptHint = TextView(activity).apply {
                text = if (idx >= 3) "高噪增强句 · 请用平时自然语速朗读" else "请用平时自然语速朗读"
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                gravity = Gravity.CENTER
            }
            promptCard.addView(tvPromptHint)
            promptCard.addView(TextView(activity).apply {
                text = "「${VoiceprintEnrollmentController.PROMPTS[idx]}」"
                textSize = 19f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                gravity = Gravity.CENTER
                setLineSpacing(0f, 1.32f)
                setPadding(0, px(12), 0, px(14))
            })

            val waveView = VoiceLevelWaveView(activity, night).apply {
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            }
            promptCard.addView(waveView, LinearLayout.LayoutParams(px(156), px(46)).apply {
                bottomMargin = px(12)
            })

            // Global Single Status Slot (exact WCAG AA palette from voiceprint_enroll_redesign.md §二.2)
            val tvStatusSlot = TextView(activity).apply {
                textSize = 12.5f
                setTypeface(null, Typeface.BOLD)
                gravity = Gravity.CENTER
                maxLines = 2
                ellipsize = TextUtils.TruncateAt.END
                setLineSpacing(0f, 1.25f)
                setPadding(px(14), px(9), px(14), px(9))
            }
            promptCard.addView(
                tvStatusSlot,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
            col.addView(promptCard, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = px(14)
            })

            fun setSlotStyle(text: String, fgLight: String, bgLight: String, fgDark: String, bgDark: String) {
                tvStatusSlot.text = text
                tvStatusSlot.setTextColor(Color.parseColor(if (night) fgDark else fgLight))
                tvStatusSlot.background = boxBg(Color.parseColor(if (night) bgDark else bgLight), Color.TRANSPARENT, 10f)
            }

            fun setSlotReady() {
                setSlotStyle("点击下方按钮后，用平时语速自然朗读", "#475569", "#F1F5F9", "#CBD5E1", "#1E293B")
            }

            setSlotReady()

            // Single 56dp Primary Capsule Button (100% pure single-tap setOnClickListener!)
            val btnPrimary = TextView(activity).apply {
                textSize = 15f
                setTypeface(null, Typeface.BOLD)
                gravity = Gravity.CENTER
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                fontFeatureSettings = "tnum"
                minHeight = px(56)
                isClickable = true
                isFocusable = true
            }

            val tvBottomHint = TextView(activity).apply {
                text = "纯本地提取声纹特征，原始录音用完即删"
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                gravity = Gravity.CENTER
                setPadding(0, px(8), 0, px(2))
            }

            var hasSpokenInTurn = false
            var lastTurnFailed = false

            fun stylePrimaryReady(retry: Boolean) {
                btnPrimary.isEnabled = true
                btnPrimary.text = if (retry) "重新朗读本句" else "开始录入"
                btnPrimary.setTextColor(Color.WHITE)
                btnPrimary.background = rippleBg(Color.parseColor("#2563EB"), Color.TRANSPARENT, 28f)
                btnPrimary.setPadding(px(16), px(14), px(16), px(14))
                if (!retry) {
                    UiFormatHelper.applyTintedChipStartIcon(btnPrimary, R.drawable.ic_voice_mic, Color.WHITE, sizeDp = 17f, gapDp = 6f)
                } else {
                    btnPrimary.setCompoundDrawablesRelative(null, null, null, null)
                }
                tvBottomHint.text = "纯本地提取声纹特征，原始录音用完即删"
            }

            fun stylePrimaryListeningWaiting() {
                btnPrimary.isEnabled = true
                btnPrimary.text = "暂停录入"
                btnPrimary.setCompoundDrawablesRelative(null, null, null, null)
                val fg = Color.parseColor(if (night) "#E2E8F0" else "#334155")
                val bg = Color.parseColor(if (night) "#1E293B" else "#F1F5F9")
                btnPrimary.setTextColor(fg)
                btnPrimary.background = rippleBg(bg, cardDefaultBorder, 28f, 1f)
                btnPrimary.setPadding(px(16), px(14), px(16), px(14))
                tvBottomHint.text = "自然朗读即可，无需按住屏幕"
            }

            fun stylePrimaryListeningSpoken() {
                btnPrimary.isEnabled = true
                btnPrimary.text = "✓\uFE0E 我读完了"
                btnPrimary.setCompoundDrawablesRelative(null, null, null, null)
                btnPrimary.setTextColor(Color.WHITE)
                btnPrimary.background = rippleBg(Color.parseColor("#047857"), Color.TRANSPARENT, 28f)
                btnPrimary.setPadding(px(16), px(14), px(16), px(14))
                tvBottomHint.text = "读完停顿自动下一句，也可随时点「我读完了」"
            }

            fun stylePrimaryAnalyzing() {
                btnPrimary.isEnabled = false
                btnPrimary.text = "正在处理…"
                btnPrimary.setCompoundDrawablesRelative(null, null, null, null)
                val fg = Color.parseColor(if (night) "#94A3B8" else "#475569")
                val bg = Color.parseColor(if (night) "#1E293B" else "#E2E8F0")
                btnPrimary.setTextColor(fg)
                btnPrimary.background = boxBg(bg, Color.TRANSPARENT, 28f)
                btnPrimary.setPadding(px(16), px(14), px(16), px(14))
            }

            stylePrimaryReady(retry = false)

            fun beginEnrollListening() {
                if (analyzing || controller.isRecording() || controller.isBusy() || released) return
                if (VoiceSessionService.isRunning()) {
                    Toast.makeText(activity, "请先挂断通话后再录入或试测声纹", Toast.LENGTH_SHORT).show()
                    return
                }
                closeConfirmPending = false
                justPassedSentenceCount = 0
                lastTurnFailed = false
                hasSpokenInTurn = false
                cancelAutoAdvance()
                lastLevelState = VoiceprintEnrollmentController.LiveLevelState.IDLE
                lastLevelStateMs = 0L

                tvPromptHint.text = if (idx >= 3) "高噪增强句 · 请继续自然朗读" else "请继续自然朗读"
                promptCard.background = boxBg(cardFill, cardListeningBorder, 14f, 1.5f)
                waveView.setListening(true)
                setSlotStyle("正在等待你开口，请朗读上方句子…", "#1D4ED8", "#EFF6FF", "#93C5FD", "#172554")
                stylePrimaryListeningWaiting()
                btnPrimary.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)

                controller.startEnrollCapture(
                    autoStopOnSilence = true,
                    onLiveFeedback = { fb ->
                        if (released || analyzing) return@startEnrollCapture
                        waveView.setLevel(fb.normalizedLevel)
                        if (fb.hasDetectedSpeech && !hasSpokenInTurn) {
                            hasSpokenInTurn = true
                            stylePrimaryListeningSpoken()
                        }
                        val now = System.currentTimeMillis()
                        if (fb.levelState != lastLevelState && (now - lastLevelStateMs) >= 300L) {
                            lastLevelState = fb.levelState
                            lastLevelStateMs = now
                            when (fb.levelState) {
                                VoiceprintEnrollmentController.LiveLevelState.NORMAL ->
                                    setSlotStyle("正在清晰收音 · 读完稍作停顿即可", "#047857", "#ECFDF5", "#6EE7B7", "#0D2B22")
                                VoiceprintEnrollmentController.LiveLevelState.TOO_QUIET ->
                                    setSlotStyle("声音略轻，请略微靠近手机继续读完", "#92400E", "#FFFBEB", "#FCD34D", "#2E2009")
                                VoiceprintEnrollmentController.LiveLevelState.TOO_NOISY ->
                                    setSlotStyle("背景声音偏大，建议靠近麦克风朗读", "#92400E", "#FFFBEB", "#FCD34D", "#2E2009")
                                VoiceprintEnrollmentController.LiveLevelState.CLIPPING ->
                                    setSlotStyle("声音略近，请稍拿远继续读完", "#92400E", "#FFFBEB", "#FCD34D", "#2E2009")
                                VoiceprintEnrollmentController.LiveLevelState.IDLE -> Unit
                            }
                        }
                    },
                    onAnalyzing = {
                        if (released) return@startEnrollCapture
                        analyzing = true
                        waveView.setListening(false)
                        waveView.setLevel(0f)
                        promptCard.background = boxBg(cardFill, cardDefaultBorder, 14f, 1f)
                        setSlotStyle("正在提取声纹特征…", "#475569", "#F1F5F9", "#CBD5E1", "#1E293B")
                        stylePrimaryAnalyzing()
                    },
                    onFinished = { outcome ->
                        if (released) return@startEnrollCapture
                        // Mandatory reset of live capture state BEFORE writing outcome into the single status slot
                        analyzing = false
                        hasSpokenInTurn = false
                        lastLevelState = VoiceprintEnrollmentController.LiveLevelState.IDLE
                        lastLevelStateMs = 0L
                        waveView.setListening(false)
                        waveView.setLevel(0f)

                        if (outcome.accepted) {
                            lastTurnFailed = false
                            justPassedSentenceCount = outcome.enrolledCount
                            promptCard.background = boxBg(cardFill, cardListeningBorder, 14f, 1.5f)
                            btnPrimary.performHapticFeedback(HapticFeedbackConstants.CONFIRM)
                            if (outcome.warning) {
                                setSlotStyle(
                                    "✓\uFE0E 第 ${outcome.enrolledCount} 句已录入（环境略吵，建议下句靠近麦克风）",
                                    "#92400E", "#FFFBEB", "#FCD34D", "#2E2009"
                                )
                            } else {
                                setSlotStyle(
                                    "✓\uFE0E 第 ${outcome.enrolledCount} 句已录入",
                                    "#047857", "#ECFDF5", "#6EE7B7", "#0D2B22"
                                )
                            }
                            if (outcome.enrolledCount >= targetCount) {
                                val built = controller.commitEnrolledProfile()
                                if (built.profile != null) {
                                    onProfileChanged()
                                    VoiceSessionService.sendCommand(activity, VoiceSessionService.ACTION_REFRESH_PREFS)
                                    supplementMode = false
                                    stepVerify = true
                                    val r = Runnable {
                                        if (!released && sheet.isShowing) renderStage()
                                    }
                                    autoAdvanceRunnable = r
                                    mainHandler.postDelayed(r, 550L)
                                } else {
                                    if (!supplementMode) {
                                        controller.resetSamples()
                                        currentPromptIdx = 0
                                    } else {
                                        while (controller.enrolledCount() >= VoiceprintMatcher.MAX_ENROLL_SAMPLES) {
                                            controller.removeLastSample()
                                        }
                                        currentPromptIdx = controller.enrolledCount()
                                            .coerceAtMost(VoiceprintEnrollmentController.PROMPTS.lastIndex)
                                    }
                                    Toast.makeText(activity, built.errorMessage, Toast.LENGTH_LONG).show()
                                    renderStage()
                                }
                            } else {
                                currentPromptIdx = outcome.enrolledCount
                                autoStartNextSentence = true
                                val r = Runnable {
                                    if (!released && sheet.isShowing) renderStage()
                                }
                                autoAdvanceRunnable = r
                                mainHandler.postDelayed(r, 700L)
                            }
                        } else {
                            lastTurnFailed = true
                            justPassedSentenceCount = 0
                            promptCard.background = boxBg(cardFill, cardErrorBorder, 14f, 1.5f)
                            setSlotStyle(outcome.message, "#B91C1C", "#FEF2F2", "#FCA5A5", "#3B1519")
                            stylePrimaryReady(retry = true)
                        }
                    }
                )
            }

            // Pure single-tap click handler (zero OnTouchListener / zero 450ms trap!)
            btnPrimary.setOnClickListener {
                if (analyzing) return@setOnClickListener
                if (controller.isRecording() || controller.isBusy()) {
                    if (hasSpokenInTurn) {
                        // Synchronously enter analyzing state to eliminate double-tap race before IO loop exits.
                        analyzing = true
                        waveView.setListening(false)
                        waveView.setLevel(0f)
                        promptCard.background = boxBg(cardFill, cardDefaultBorder, 14f, 1f)
                        setSlotStyle("正在提取声纹特征…", "#475569", "#F1F5F9", "#CBD5E1", "#1E293B")
                        stylePrimaryAnalyzing()
                        controller.stopRecordingEarly()
                    } else {
                        // User tapped "暂停录入" before speaking: cancel cleanly back to Ready state
                        cancelAutoAdvance()
                        autoStartNextSentence = false
                        controller.cancelActiveCapture()
                        lastLevelState = VoiceprintEnrollmentController.LiveLevelState.IDLE
                        lastLevelStateMs = 0L
                        waveView.setListening(false)
                        waveView.setLevel(0f)
                        promptCard.background = boxBg(cardFill, cardDefaultBorder, 14f, 1f)
                        tvPromptHint.text = if (idx >= 3) "高噪增强句 · 请用平时自然语速朗读" else "请用平时自然语速朗读"
                        setSlotReady()
                        stylePrimaryReady(retry = lastTurnFailed)
                    }
                } else {
                    beginEnrollListening()
                }
            }

            col.addView(btnPrimary, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            col.addView(tvBottomHint, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

            // Optional secondary action row (重录上一句 / 补充模式提前保存)
            val canRedoPrev = if (supplementMode) doneCount > supplementBaselineCount else doneCount > 0
            val canSaveEarly = supplementMode && doneCount > supplementBaselineCount && controller.canFinishNow()
            if (canRedoPrev || canSaveEarly) {
                val secRow = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER
                    setPadding(0, px(6), 0, 0)
                }
                if (canRedoPrev) {
                    val btnRedoPrev = TextView(activity).apply {
                        text = "重录上一句"
                        textSize = 13f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                        gravity = Gravity.CENTER
                        minHeight = px(44)
                        background = rippleBg(ContextCompat.getColor(activity, R.color.bg_input), Color.TRANSPARENT, 10f)
                        setPadding(px(14), px(10), px(14), px(10))
                        isClickable = true
                        isFocusable = true
                        setOnClickListener {
                            if (analyzing || controller.isRecording() || controller.isBusy()) return@setOnClickListener
                            cancelAutoAdvance()
                            autoStartNextSentence = false
                            justPassedSentenceCount = 0
                            controller.removeLastSample()
                            currentPromptIdx = controller.enrolledCount()
                            renderStage()
                        }
                    }
                    secRow.addView(btnRedoPrev, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                }
                if (canSaveEarly) {
                    val btnSaveNow = TextView(activity).apply {
                        text = "保存当前 ${doneCount} 句"
                        textSize = 13f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(Color.parseColor(if (night) "#6EE7B7" else "#047857"))
                        gravity = Gravity.CENTER
                        minHeight = px(44)
                        background = rippleBg(Color.parseColor(if (night) "#0D2B22" else "#ECFDF5"), Color.TRANSPARENT, 10f)
                        setPadding(px(12), px(10), px(12), px(10))
                        isClickable = true
                        isFocusable = true
                        setOnClickListener {
                            if (analyzing || controller.isRecording() || controller.isBusy()) return@setOnClickListener
                            cancelAutoAdvance()
                            autoStartNextSentence = false
                            val built = controller.commitEnrolledProfile()
                            if (built.profile != null) {
                                onProfileChanged()
                                VoiceSessionService.sendCommand(activity, VoiceSessionService.ACTION_REFRESH_PREFS)
                                supplementMode = false
                                stepVerify = true
                                renderStage()
                            } else {
                                Toast.makeText(activity, built.errorMessage, Toast.LENGTH_LONG).show()
                            }
                        }
                    }
                    secRow.addView(
                        btnSaveNow,
                        LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                            if (canRedoPrev) marginStart = px(8)
                        }
                    )
                }
                col.addView(secRow)
            }

            if (autoStartNextSentence) {
                autoStartNextSentence = false
                col.post {
                    if (!released && sheet.isShowing && !stepVerify && !controller.isRecording() && !analyzing) {
                        beginEnrollListening()
                    }
                }
            }
            return col
        }

        // --- Stage 2: Enrolled Success & Pure Single-Tap Instant Match Verify View ---
        fun buildVerifyView(): View {
            val count = VoiceprintStore.enrolledSampleCount(activity)
            tvTitle.text = "声纹识别试测"

            val col = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                setPadding(0, px(2), 0, px(6))
            }

            // Accomplished banner
            val banner = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = boxBg(
                    Color.parseColor(if (night) "#0D2B22" else "#ECFDF5"),
                    Color.parseColor(if (night) "#1A4D3E" else "#A7F3D0"),
                    12f,
                    1f
                )
                setPadding(px(14), px(11), px(14), px(11))
            }
            banner.addView(TextView(activity).apply {
                text = "✓\uFE0E 本人声纹已生效（已录入 $count 句）"
                textSize = 13.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(Color.parseColor(if (night) "#6EE7B7" else "#047857"))
                fontFeatureSettings = "tnum"
            })
            banner.addView(TextView(activity).apply {
                text = "现在自然说一句即可验证本人识别效果，也可让旁人说话测试防误打断拦截"
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setLineSpacing(0f, 1.3f)
                setPadding(0, px(4), 0, 0)
            })
            col.addView(banner, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = px(12)
            })

            // Verify card
            val card = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = boxBg(
                    ContextCompat.getColor(activity, R.color.bg_card),
                    ContextCompat.getColor(activity, R.color.border_subtle),
                    14f
                )
                setPadding(px(14), px(14), px(14), px(14))
            }
            val waveView = VoiceLevelWaveView(activity, night).apply {
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            }
            card.addView(waveView, LinearLayout.LayoutParams(px(156), px(42)).apply {
                gravity = Gravity.CENTER_HORIZONTAL
                bottomMargin = px(10)
            })

            val sens = VoiceModelPluginStore.getBargeInSensitivityEnum(activity)
            val curProf = VoiceBargeInConfig.profileFor(sens, VoiceBargeInConfig.BargeInAudioRoute.ROUTE_SPEAKER_AEC, true)
            val defaultThreshPct = VoiceprintMatcher.scoreToDisplayPercent(curProf.voiceprintBaseThreshold)

            val metricRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(0, 0, 0, px(4))
            }
            val tvScoreMetric = TextView(activity).apply {
                text = "匹配度 --"
                textSize = 12.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                fontFeatureSettings = "tnum"
            }
            val tvThreshMetric = TextView(activity).apply {
                text = "当前档位放行线 $defaultThreshPct%"
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                fontFeatureSettings = "tnum"
                gravity = Gravity.END
            }
            metricRow.addView(tvScoreMetric, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            metricRow.addView(tvThreshMetric)
            card.addView(metricRow, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

            val gaugeView = MatchGaugeView(activity, night)
            gaugeView.setResult(0, defaultThreshPct, false)
            card.addView(gaugeView, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, px(18)).apply {
                bottomMargin = px(10)
            })

            val tvVerifySlot = TextView(activity).apply {
                text = "点击下方「开始试测」，用平时语速自然说一句"
                textSize = 12.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(Color.parseColor(if (night) "#CBD5E1" else "#475569"))
                background = boxBg(Color.parseColor(if (night) "#1E293B" else "#F1F5F9"), Color.TRANSPARENT, 10f)
                gravity = Gravity.CENTER
                maxLines = 2
                ellipsize = TextUtils.TruncateAt.END
                fontFeatureSettings = "tnum"
                setPadding(px(12), px(9), px(12), px(9))
            }
            card.addView(tvVerifySlot, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = px(12)
            })

            val btnTest = TextView(activity).apply {
                text = "开始试测"
                textSize = 14.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(Color.WHITE)
                gravity = Gravity.CENTER
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                fontFeatureSettings = "tnum"
                minHeight = px(52)
                background = rippleBg(Color.parseColor("#2563EB"), Color.TRANSPARENT, 26f)
                setPadding(px(16), px(12), px(16), px(12))
                isClickable = true
                isFocusable = true
            }
            UiFormatHelper.applyTintedChipStartIcon(btnTest, R.drawable.ic_voice_mic, Color.WHITE, sizeDp = 16f, gapDp = 6f)

            fun styleVerifySlot(text: String, fgLight: String, bgLight: String, fgDark: String, bgDark: String) {
                tvVerifySlot.text = text
                tvVerifySlot.setTextColor(Color.parseColor(if (night) fgDark else fgLight))
                tvVerifySlot.background = boxBg(Color.parseColor(if (night) bgDark else bgLight), Color.TRANSPARENT, 10f)
            }

            fun styleVerifyAnalyzing() {
                analyzing = true
                waveView.setListening(false)
                waveView.setLevel(0f)
                btnTest.isEnabled = false
                btnTest.text = "正在比对声纹…"
                btnTest.setCompoundDrawablesRelative(null, null, null, null)
                val fg = Color.parseColor(if (night) "#94A3B8" else "#475569")
                val bg = Color.parseColor(if (night) "#1E293B" else "#E2E8F0")
                btnTest.setTextColor(fg)
                btnTest.background = boxBg(bg, Color.TRANSPARENT, 26f)
                styleVerifySlot("正在计算声纹匹配度…", "#475569", "#F1F5F9", "#CBD5E1", "#1E293B")
            }

            fun beginVerifyListening() {
                if (analyzing || controller.isRecording() || controller.isBusy() || released) return
                if (VoiceSessionService.isRunning()) {
                    Toast.makeText(activity, "请先挂断通话后再录入或试测声纹", Toast.LENGTH_SHORT).show()
                    return
                }
                var verifySpokenShown = false
                waveView.setListening(true)
                btnTest.text = "说完自动出分 · 点此结束"
                btnTest.setCompoundDrawablesRelative(null, null, null, null)
                btnTest.background = rippleBg(Color.parseColor("#047857"), Color.TRANSPARENT, 26f)
                btnTest.setPadding(px(16), px(12), px(16), px(12))
                styleVerifySlot("正在聆听，请自然说一句话…", "#1D4ED8", "#EFF6FF", "#93C5FD", "#172554")
                btnTest.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)

                controller.startVerifyTestCapture(
                    autoStopOnSilence = true,
                    onLiveFeedback = { fb ->
                        if (released || analyzing) return@startVerifyTestCapture
                        waveView.setLevel(fb.normalizedLevel)
                        if (fb.hasDetectedSpeech && !verifySpokenShown) {
                            verifySpokenShown = true
                            styleVerifySlot("正在清晰收音 · 说完稍作停顿自动出分", "#047857", "#ECFDF5", "#6EE7B7", "#0D2B22")
                        }
                    },
                    onAnalyzing = {
                        if (released) return@startVerifyTestCapture
                        styleVerifyAnalyzing()
                    },
                    onFinished = { out ->
                        if (released) return@startVerifyTestCapture
                        analyzing = false
                        waveView.setListening(false)
                        waveView.setLevel(0f)
                        btnTest.isEnabled = true
                        btnTest.text = "开始试测"
                        btnTest.setTextColor(Color.WHITE)
                        btnTest.background = rippleBg(Color.parseColor("#2563EB"), Color.TRANSPARENT, 26f)
                        btnTest.setPadding(px(16), px(12), px(16), px(12))
                        UiFormatHelper.applyTintedChipStartIcon(btnTest, R.drawable.ic_voice_mic, Color.WHITE, sizeDp = 16f, gapDp = 6f)

                        gaugeView.setResult(out.scorePercent, out.thresholdPercent, out.matched)
                        tvThreshMetric.text = "当前档位放行线 ${out.thresholdPercent}%"
                        if (!out.ok) {
                            tvScoreMetric.text = "匹配度 --"
                            tvScoreMetric.setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                            styleVerifySlot(out.message, "#B91C1C", "#FEF2F2", "#FCA5A5", "#3B1519")
                        } else if (out.matched) {
                            tvScoreMetric.text = "匹配度 ${out.scorePercent}%"
                            tvScoreMetric.setTextColor(Color.parseColor(if (night) "#6EE7B7" else "#047857"))
                            styleVerifySlot(out.message, "#047857", "#ECFDF5", "#6EE7B7", "#0D2B22")
                        } else {
                            tvScoreMetric.text = "匹配度 ${out.scorePercent}%"
                            tvScoreMetric.setTextColor(Color.parseColor(if (night) "#FCD34D" else "#92400E"))
                            styleVerifySlot(out.message, "#92400E", "#FFFBEB", "#FCD34D", "#2E2009")
                        }
                    }
                )
            }

            // Pure single-tap click handler
            btnTest.setOnClickListener {
                if (analyzing) return@setOnClickListener
                if (controller.isRecording() || controller.isBusy()) {
                    styleVerifyAnalyzing()
                    controller.stopRecordingEarly()
                } else {
                    beginVerifyListening()
                }
            }

            card.addView(btnTest, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            col.addView(card, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = px(12)
            })

            // Optional +2 noise-hardening card (only shown when enrolledCount < 5)
            if (count in VoiceprintMatcher.MIN_ENROLL_SAMPLES until VoiceprintMatcher.MAX_ENROLL_SAMPLES) {
                val remain = VoiceprintMatcher.MAX_ENROLL_SAMPLES - count
                val supCard = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    background = rippleBg(
                        ContextCompat.getColor(activity, R.color.bg_card),
                        ContextCompat.getColor(activity, R.color.border_subtle),
                        12f
                    )
                    setPadding(px(14), px(10), px(12), px(10))
                    minimumHeight = px(52)
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        if (analyzing || controller.isRecording()) return@setOnClickListener
                        val loaded = controller.loadExistingSamplesIntoSession()
                        if (loaded >= VoiceprintMatcher.MIN_ENROLL_SAMPLES) {
                            supplementMode = true
                            supplementBaselineCount = loaded
                            currentPromptIdx = loaded.coerceAtMost(VoiceprintEnrollmentController.PROMPTS.lastIndex)
                            justPassedSentenceCount = 0
                            autoStartNextSentence = false
                            stepVerify = false
                            renderStage()
                        }
                    }
                }
                val supTextCol = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
                supTextCol.addView(TextView(activity).apply {
                    text = "补充 $remain 句增强抗噪（可选）"
                    textSize = 13.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                })
                supTextCol.addView(TextView(activity).apply {
                    text = "经常车载或户外使用时推荐"
                    textSize = 11.5f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                    setPadding(0, px(2), 0, 0)
                })
                supCard.addView(supTextCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = px(8)
                })
                supCard.addView(TextView(activity).apply {
                    text = "去补充"
                    textSize = 13f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                    gravity = Gravity.CENTER
                    minHeight = px(44)
                    setPadding(px(8), px(8), px(4), px(8))
                })
                col.addView(supCard, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = px(12)
                })
            }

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
                    cancelAutoAdvance()
                    controller.resetSamples()
                    supplementMode = false
                    supplementBaselineCount = 0
                    currentPromptIdx = 0
                    justPassedSentenceCount = 0
                    autoStartNextSentence = false
                    stepVerify = false
                    renderStage()
                }
            }
            val btnDone = TextView(activity).apply {
                text = "完成"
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
        val shown = GlobalMoreSheetHelper.safeShowMenuChainSheet(
            activity = activity,
            dialog = sheet,
            replacePrevious = false,
            canDismissOnBack = {
                attemptCloseSheet()
                false
            }
        )
        if (!shown) {
            cleanupResources()
            return null
        }
        return sheet
    }

    /**
     * 16-bar symmetric damped 50fps waveform indicator (emerald when listening, muted slate when idle;
     * respects system reduced-motion setting).
     */
    private class VoiceLevelWaveView(context: Context, private val night: Boolean) : View(context) {
        private val barCount = 16
        private val dp = resources.displayMetrics.density
        private val barPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            style = Paint.Style.FILL
            color = Color.parseColor(if (night) "#475569" else "#CBD5E1")
        }
        private val trackPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            color = Color.parseColor(if (night) "#334155" else "#E2E8F0")
        }
        private val rect = RectF()
        private var smoothedLevel = 0f
        private var listening = false

        fun setListening(active: Boolean) {
            if (listening == active) return
            listening = active
            barPaint.color = if (active) {
                Color.parseColor(if (night) "#34D399" else "#047857")
            } else {
                Color.parseColor(if (night) "#475569" else "#CBD5E1")
            }
            invalidate()
        }

        fun setLevel(level: Float) {
            val clamped = level.coerceIn(0f, 1f)
            smoothedLevel = if (ValueAnimator.areAnimatorsEnabled()) {
                smoothedLevel * 0.45f + clamped * 0.55f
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
            if (!ValueAnimator.areAnimatorsEnabled()) {
                val trackH = 8f * dp
                val top = (h - trackH) * 0.5f
                rect.set(0f, top, w, top + trackH)
                canvas.drawRoundRect(rect, trackH * 0.5f, trackH * 0.5f, trackPaint)
                val fillW = (w * smoothedLevel.coerceIn(0.06f, 1f))
                rect.set(0f, top, fillW, top + trackH)
                canvas.drawRoundRect(rect, trackH * 0.5f, trackH * 0.5f, barPaint)
                return
            }
            val barW = 4f * dp
            val gap = 4.5f * dp
            val totalW = barCount * barW + (barCount - 1) * gap
            val startX = ((w - totalW) * 0.5f).coerceAtLeast(0f)
            val centerIdx = (barCount - 1) / 2f
            val minH = 6f * dp
            val maxH = (h - 4f * dp).coerceAtLeast(minH)
            for (i in 0 until barCount) {
                val dist = abs(i - centerIdx) / centerIdx
                val envelope = (1f - dist * 0.62f).coerceIn(0.22f, 1f)
                val barH = (minH + (maxH - minH) * smoothedLevel * envelope).coerceIn(minH, maxH)
                val left = startX + i * (barW + gap)
                val top = (h - barH) * 0.5f
                rect.set(left, top, left + barW, top + barH)
                canvas.drawRoundRect(rect, barW * 0.5f, barW * 0.5f, barPaint)
            }
        }
    }

    /**
     * Horizontal 8dp match gauge with threshold marker.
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
