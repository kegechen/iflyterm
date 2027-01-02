package io.qzz.ifly.agychat.voice

import android.app.Activity
import android.app.Application
import android.content.Intent
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable
import android.os.Bundle
import android.text.TextUtils
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.FrameLayout
import android.widget.ImageButton
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsCompat
import io.qzz.ifly.agychat.ChatActivity
import io.qzz.ifly.agychat.MainActivity
import io.qzz.ifly.agychat.QrScanActivity
import io.qzz.ifly.agychat.R
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import java.util.Locale

/**
 * Global ongoing voice-call indicator attached across foreground Activities whenever a voice call
 * is active and the user navigates away from the bound conversation page.
 *
 * Visibility policy:
 * - Visible on MainActivity (home), VoicePluginSettingsActivity, DownloadManagerActivity,
 *   FilePreviewActivity, TerminalActivity, DiagLogActivity, and any ChatActivity showing a
 *   different conversation than the active call's bound session.
 * - Automatically hidden on the active call's own ChatActivity (which already hosts the inline
 *   voice call dock), VoiceCallActivity (full-screen call page), and QrScanActivity.
 * - Lazily mounted only when VoiceSessionService.state.running == true, incurring zero view
 *   overhead when no voice call is active.
 */
object GlobalVoiceCallBanner {

    private class ActivityBannerHolder(
        val activity: AppCompatActivity
    ) {
        var scope: CoroutineScope? = null
        var waveJob: Job? = null
        var timerJob: Job? = null

        var mounted: Boolean = false
        var wrapperView: View? = null
        var cardView: LinearLayout? = null
        var waveView: VoiceLevelWaveView? = null
        var tvTitle: TextView? = null
        var tvSubtitle: TextView? = null
        var btnMute: ImageButton? = null
        var btnHangup: ImageButton? = null
        var lastAccent: Int = 0
        var lastMuted: Boolean? = null
        var latestState: VoiceSessionService.UiState = VoiceSessionService.UiState()
        var lastHandledSpeakerIgnoredSeq: Long = VoiceSessionService.state.value.speakerIgnoredEventSeq
        var speakerIgnoredHintUntilMs: Long = 0L
        var speakerIgnoredResetRunnable: Runnable? = null

        fun startObserving() {
            stopObserving()
            val sc = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
            scope = sc
            sc.launch {
                VoiceSessionService.state.collect { st ->
                    if (activity.isFinishing || activity.isDestroyed) return@collect
                    latestState = st
                    render(st)
                }
            }
        }

        fun stopObserving() {
            cancelSpeakerIgnoredHint()
            waveJob?.cancel()
            waveJob = null
            timerJob?.cancel()
            timerJob = null
            scope?.cancel()
            scope = null
            waveView?.resetToIdle(muted = false)
        }

        private fun cancelSpeakerIgnoredHint() {
            speakerIgnoredResetRunnable?.let { r ->
                wrapperView?.removeCallbacks(r)
            }
            speakerIgnoredResetRunnable = null
            speakerIgnoredHintUntilMs = 0L
        }

        private fun scheduleSpeakerIgnoredReset() {
            val host = wrapperView ?: return
            speakerIgnoredResetRunnable?.let { host.removeCallbacks(it) }
            val reset = Runnable {
                speakerIgnoredResetRunnable = null
                speakerIgnoredHintUntilMs = 0L
                if (!activity.isFinishing && !activity.isDestroyed && wrapperView?.visibility == View.VISIBLE) {
                    updateTitleAndSubtitle(latestState)
                }
            }
            speakerIgnoredResetRunnable = reset
            host.postDelayed(reset, 2050L)
        }

        fun detach() {
            stopObserving()
            wrapperView?.let { v ->
                (v.parent as? ViewGroup)?.removeView(v)
            }
            wrapperView = null
            cardView = null
            waveView = null
            tvTitle = null
            tvSubtitle = null
            btnMute = null
            btnHangup = null
            lastAccent = 0
            lastMuted = null
            mounted = false
        }

        fun refreshNow() {
            if (activity.isFinishing || activity.isDestroyed) return
            val st = VoiceSessionService.state.value
            latestState = st
            render(st)
        }

        private fun shouldShow(st: VoiceSessionService.UiState): Boolean {
            if (!st.running) return false
            if (activity is VoiceCallActivity) return false
            if (activity is ChatActivity &&
                activity.isVoiceCallTargetChat(st.boundHostId, st.focusWtPid, st.focusConvId)
            ) {
                return false
            }
            return true
        }

        private fun ensureMounted(): Boolean {
            if (mounted && wrapperView != null) return true
            val content = activity.findViewById<ViewGroup>(android.R.id.content) ?: return false
            val rootChild = content.getChildAt(0)

            val useInlineTopSlot = rootChild is LinearLayout &&
                rootChild.orientation == LinearLayout.VERTICAL &&
                rootChild.childCount >= 2

            val wrapper = FrameLayout(activity).apply {
                visibility = View.GONE
                if (useInlineTopSlot) {
                    setBackgroundColor(ContextCompat.getColor(activity, R.color.bg_surface))
                    setPadding(dp(12), dp(4), dp(12), dp(8))
                } else {
                    setPadding(dp(12), dp(6), dp(12), dp(12))
                }
            }

            val card = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(dp(12), dp(8), dp(10), dp(8))
                isClickable = true
                isFocusable = true
                if (!useInlineTopSlot) {
                    elevation = dp(6).toFloat()
                }
                setOnClickListener {
                    resumeActiveVoiceChat(activity, latestState)
                }
            }

            val wave = VoiceLevelWaveView(activity).apply {
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            }
            card.addView(wave, LinearLayout.LayoutParams(dp(38), dp(22)).apply {
                marginEnd = dp(9)
            })

            val textCol = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
            }
            val title = TextView(activity).apply {
                textSize = 13f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
            }
            val subtitle = TextView(activity).apply {
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                setPadding(0, dp(1), 0, 0)
            }
            textCol.addView(title)
            textCol.addView(subtitle)
            card.addView(textCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = dp(8)
            })

            val muteBtn = ImageButton(activity).apply {
                setImageResource(R.drawable.ic_call_mic_on)
                scaleType = ImageView.ScaleType.CENTER_INSIDE
                setPadding(dp(11), dp(11), dp(11), dp(11))
                contentDescription = "静音或恢复麦克风"
                setOnClickListener {
                    VoiceSessionService.sendCommand(activity, VoiceSessionService.ACTION_TOGGLE_PAUSE)
                }
            }
            card.addView(muteBtn, LinearLayout.LayoutParams(dp(44), dp(44)).apply {
                marginEnd = dp(12)
            })

            val hangupBtn = ImageButton(activity).apply {
                setImageResource(R.drawable.ic_call_hangup)
                setColorFilter(Color.WHITE)
                scaleType = ImageView.ScaleType.CENTER_INSIDE
                setPadding(dp(11), dp(11), dp(11), dp(11))
                background = circleRippleDrawable(
                    ContextCompat.getColor(activity, R.color.status_red),
                    Color.argb(68, 255, 255, 255)
                )
                contentDescription = "挂断语音通话"
                setOnClickListener {
                    VoiceSessionService.sendCommand(activity, VoiceSessionService.ACTION_STOP)
                }
            }
            card.addView(hangupBtn, LinearLayout.LayoutParams(dp(44), dp(44)))

            wrapper.addView(
                card,
                FrameLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                )
            )

            if (useInlineTopSlot) {
                (rootChild as LinearLayout).addView(
                    wrapper,
                    1,
                    LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    )
                )
            } else {
                val lp = FrameLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT,
                    Gravity.BOTTOM
                )
                content.addView(wrapper, lp)
                ViewCompat.setOnApplyWindowInsetsListener(wrapper) { v, insets ->
                    val safeBars = insets.getInsets(
                        WindowInsetsCompat.Type.navigationBars() or WindowInsetsCompat.Type.displayCutout()
                    )
                    val imeBottom = insets.getInsets(WindowInsetsCompat.Type.ime()).bottom
                    val extraBottom = maxOf(safeBars.bottom, imeBottom)
                    v.setPadding(
                        dp(12) + safeBars.left,
                        dp(6),
                        dp(12) + safeBars.right,
                        extraBottom + dp(12)
                    )
                    insets
                }
                ViewCompat.requestApplyInsets(wrapper)
            }

            wrapperView = wrapper
            cardView = card
            waveView = wave
            tvTitle = title
            tvSubtitle = subtitle
            btnMute = muteBtn
            btnHangup = hangupBtn
            mounted = true
            return true
        }

        private fun render(st: VoiceSessionService.UiState) {
            if (!shouldShow(st)) {
                cancelSpeakerIgnoredHint()
                wrapperView?.visibility = View.GONE
                stopWaveAndTimer()
                return
            }
            if (!ensureMounted()) return
            wrapperView?.visibility = View.VISIBLE

            val muted = st.micMuted || st.phase == VoiceSessionService.Phase.PAUSED
            val nowMs = System.currentTimeMillis()
            if (st.speakerIgnoredEventSeq > lastHandledSpeakerIgnoredSeq) {
                lastHandledSpeakerIgnoredSeq = st.speakerIgnoredEventSeq
                val ageMs = if (st.lastSpeakerIgnoredAtMs > 0L) nowMs - st.lastSpeakerIgnoredAtMs else 0L
                val inListening = st.phase == VoiceSessionService.Phase.LISTENING ||
                    st.phase == VoiceSessionService.Phase.BUFFERING_SEND
                if (ageMs in 0L..3000L && inListening && !muted) {
                    speakerIgnoredHintUntilMs = nowMs + 2000L
                    waveView?.flashNeutralOnce()
                    scheduleSpeakerIgnoredReset()
                }
            }
            val accent = when {
                st.phase == VoiceSessionService.Phase.SPEAKING ||
                    st.phase == VoiceSessionService.Phase.HANGING_UP -> ContextCompat.getColor(activity, R.color.accent_blue)
                st.phase == VoiceSessionService.Phase.THINKING ||
                    st.phase == VoiceSessionService.Phase.INITIALIZING -> ContextCompat.getColor(activity, R.color.status_indigo)
                st.phase == VoiceSessionService.Phase.ERROR -> ContextCompat.getColor(activity, R.color.status_red)
                muted -> ContextCompat.getColor(activity, R.color.status_amber)
                st.phase == VoiceSessionService.Phase.LISTENING ||
                    st.phase == VoiceSessionService.Phase.BUFFERING_SEND -> ContextCompat.getColor(activity, R.color.status_green)
                else -> ContextCompat.getColor(activity, R.color.text_muted)
            }

            if (lastAccent != accent) {
                lastAccent = accent
                val contentBg = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = dp(12).toFloat()
                    setColor(blendAlpha(accent, 22))
                    setStroke(dp(1), blendAlpha(accent, 88))
                }
                val maskBg = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = dp(12).toFloat()
                    setColor(Color.WHITE)
                }
                cardView?.background = RippleDrawable(
                    ColorStateList.valueOf(blendAlpha(accent, 42)),
                    contentBg,
                    maskBg
                )
            }

            if (lastMuted != muted) {
                lastMuted = muted
                btnMute?.apply {
                    setImageResource(if (muted) R.drawable.ic_call_mic_off else R.drawable.ic_call_mic_on)
                    setColorFilter(
                        if (muted) ContextCompat.getColor(activity, R.color.status_amber_text)
                        else ContextCompat.getColor(activity, R.color.icon_primary)
                    )
                    val fillColor = if (muted) {
                        blendAlpha(ContextCompat.getColor(activity, R.color.status_amber), 38)
                    } else {
                        ContextCompat.getColor(activity, R.color.bg_surface)
                    }
                    val rippleColor = if (muted) {
                        blendAlpha(ContextCompat.getColor(activity, R.color.status_amber), 68)
                    } else {
                        blendAlpha(ContextCompat.getColor(activity, R.color.text_primary), 36)
                    }
                    background = circleRippleDrawable(fillColor, rippleColor)
                    contentDescription = if (muted) "恢复麦克风收音" else "静音麦克风（保留播报）"
                }
            }

            updateTitleAndSubtitle(st)
            syncWaveAndTimer(st)
        }

        private fun updateTitleAndSubtitle(st: VoiceSessionService.UiState) {
            val name = st.assistantName.ifBlank { VoiceModelPluginStore.getAssistantName(activity) }
            val muted = st.micMuted || st.phase == VoiceSessionService.Phase.PAUSED
            val phaseLabel = when (st.phase) {
                VoiceSessionService.Phase.INITIALIZING -> "连接中"
                VoiceSessionService.Phase.LISTENING -> if (muted) "麦已静音" else "聆听中"
                VoiceSessionService.Phase.BUFFERING_SEND -> if (muted) "麦已静音" else "即将发送"
                VoiceSessionService.Phase.THINKING -> if (muted) "思考中·麦静音" else "思考中"
                VoiceSessionService.Phase.SPEAKING -> if (muted) "讲话中·麦静音" else "讲话中"
                VoiceSessionService.Phase.HANGING_UP -> "正在挂断"
                VoiceSessionService.Phase.PAUSED -> "麦已静音"
                VoiceSessionService.Phase.ERROR -> "通话异常"
                VoiceSessionService.Phase.IDLE -> "已挂断"
            }
            val elapsedSec = if (st.startedAtMs > 0L) {
                ((System.currentTimeMillis() - st.startedAtMs) / 1000L).coerceAtLeast(0L)
            } else 0L
            val timerStr = String.format(Locale.US, "%02d:%02d", elapsedSec / 60L, elapsedSec % 60L)
            tvTitle?.text = "$name · $phaseLabel · $timerStr"

            val subView = tvSubtitle ?: return
            val inListening = st.phase == VoiceSessionService.Phase.LISTENING ||
                st.phase == VoiceSessionService.Phase.BUFFERING_SEND
            val showSpeakerIgnored = st.pendingDispatch == null &&
                !muted &&
                inListening &&
                System.currentTimeMillis() < speakerIgnoredHintUntilMs
            when {
                st.pendingDispatch != null -> {
                    subView.text = "⚡ 有待确认派发指令 · 点此返回对话"
                    subView.setTextColor(ContextCompat.getColor(activity, R.color.status_amber_text))
                }
                showSpeakerIgnored -> {
                    subView.text = "已忽略旁人声音"
                    subView.setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                }
                muted && st.phase != VoiceSessionService.Phase.SPEAKING -> {
                    val target = st.focusTitle.ifBlank { "当前会话" }
                    subView.text = "仅停麦克风 · 播报正常 · $target"
                    subView.setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                }
                st.livePartialText.isNotBlank() -> {
                    subView.text = "正在识别：${st.livePartialText}"
                    subView.setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                }
                st.focusTitle.isNotBlank() -> {
                    subView.text = "会话：${st.focusTitle} · 点此返回对话"
                    subView.setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                }
                else -> {
                    subView.text = "后台持续通话中 · 点此返回对话"
                    subView.setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                }
            }
        }

        private fun resolveWaveMode(st: VoiceSessionService.UiState): VoiceLevelWaveView.Mode {
            val muted = st.micMuted || st.phase == VoiceSessionService.Phase.PAUSED
            return when (st.phase) {
                VoiceSessionService.Phase.SPEAKING,
                VoiceSessionService.Phase.HANGING_UP -> VoiceLevelWaveView.Mode.SPEAKING
                VoiceSessionService.Phase.THINKING,
                VoiceSessionService.Phase.INITIALIZING -> VoiceLevelWaveView.Mode.THINKING
                VoiceSessionService.Phase.LISTENING,
                VoiceSessionService.Phase.BUFFERING_SEND ->
                    if (muted) VoiceLevelWaveView.Mode.MUTED else VoiceLevelWaveView.Mode.LISTENING
                VoiceSessionService.Phase.PAUSED -> VoiceLevelWaveView.Mode.MUTED
                else -> VoiceLevelWaveView.Mode.IDLE
            }
        }

        private fun syncWaveAndTimer(st: VoiceSessionService.UiState) {
            val sc = scope ?: return
            val waveMode = resolveWaveMode(st)

            if (waveMode == VoiceLevelWaveView.Mode.IDLE || waveMode == VoiceLevelWaveView.Mode.MUTED) {
                waveJob?.cancel()
                waveJob = null
                waveView?.resetToIdle(muted = waveMode == VoiceLevelWaveView.Mode.MUTED)
            } else if (waveJob?.isActive != true) {
                waveJob = sc.launch {
                    while (isActive) {
                        val cur = latestState
                        val m = resolveWaveMode(cur)
                        if (m == VoiceLevelWaveView.Mode.IDLE || m == VoiceLevelWaveView.Mode.MUTED) {
                            waveView?.resetToIdle(muted = m == VoiceLevelWaveView.Mode.MUTED)
                            break
                        }
                        val level = when (m) {
                            VoiceLevelWaveView.Mode.LISTENING -> VoiceSessionService.peekLiveMicLevel()
                            VoiceLevelWaveView.Mode.SPEAKING -> VoiceSessionService.peekLivePlaybackLevel()
                            else -> 0f
                        }
                        waveView?.updateAudio(level, m)
                        delay(33L)
                    }
                }
            }

            if (timerJob?.isActive != true) {
                timerJob = sc.launch {
                    while (isActive) {
                        delay(1000L)
                        if (wrapperView?.visibility == View.VISIBLE && latestState.running) {
                            updateTitleAndSubtitle(latestState)
                        } else {
                            break
                        }
                    }
                }
            }
        }

        private fun stopWaveAndTimer() {
            waveJob?.cancel()
            waveJob = null
            timerJob?.cancel()
            timerJob = null
            waveView?.resetToIdle(muted = false)
        }

        private fun dp(v: Int): Int = TypedValue.applyDimension(
            TypedValue.COMPLEX_UNIT_DIP,
            v.toFloat(),
            activity.resources.displayMetrics
        ).toInt()

        private fun circleRippleDrawable(fillColor: Int, rippleColor: Int): RippleDrawable {
            val content = GradientDrawable().apply {
                shape = GradientDrawable.OVAL
                setColor(fillColor)
            }
            val mask = GradientDrawable().apply {
                shape = GradientDrawable.OVAL
                setColor(Color.WHITE)
            }
            return RippleDrawable(ColorStateList.valueOf(rippleColor), content, mask)
        }

        private fun blendAlpha(color: Int, alpha: Int): Int = Color.argb(
            alpha.coerceIn(0, 255),
            Color.red(color),
            Color.green(color),
            Color.blue(color)
        )
    }

    private val holders = HashMap<Activity, ActivityBannerHolder>()
    private var installed = false

    fun refreshFor(activity: Activity) {
        holders[activity]?.refreshNow()
    }

    fun install(app: Application) {
        if (installed) return
        installed = true
        app.registerActivityLifecycleCallbacks(object : Application.ActivityLifecycleCallbacks {
            override fun onActivityCreated(activity: Activity, savedInstanceState: Bundle?) = Unit

            override fun onActivityStarted(activity: Activity) {
                if (activity is QrScanActivity || activity is VoiceCallActivity) return
                val appCompat = activity as? AppCompatActivity ?: return
                val holder = holders.getOrPut(appCompat) { ActivityBannerHolder(appCompat) }
                holder.startObserving()
            }

            override fun onActivityResumed(activity: Activity) = Unit
            override fun onActivityPaused(activity: Activity) = Unit

            override fun onActivityStopped(activity: Activity) {
                holders[activity]?.stopObserving()
            }

            override fun onActivitySaveInstanceState(activity: Activity, outState: Bundle) = Unit

            override fun onActivityDestroyed(activity: Activity) {
                holders.remove(activity)?.detach()
            }
        })
    }

    private fun resumeActiveVoiceChat(activity: Activity, st: VoiceSessionService.UiState) {
        if (st.focusWtPid > 0L || st.focusConvId.isNotBlank()) {
            // Reuse MainActivity's unified notification router so back stack is cleared cleanly
            // and deleted hosts show a clear toast instead of flashing an empty ChatActivity.
            val routeIntent = Intent(activity, MainActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
                putExtra(MainActivity.EXTRA_ROUTE_HOST_ID, st.boundHostId)
                putExtra(MainActivity.EXTRA_ROUTE_CONV_ID, st.focusConvId)
                putExtra(MainActivity.EXTRA_ROUTE_WT_PID, st.focusWtPid)
                putExtra(MainActivity.EXTRA_ROUTE_TITLE, st.focusTitle)
            }
            activity.startActivity(routeIntent)
            return
        }
        val fallback = Intent(activity, VoiceCallActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
        }
        activity.startActivity(fallback)
    }
}
