package io.qzz.ifly.agychat

import android.annotation.SuppressLint
import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Handler
import android.os.Looper
import android.text.Editable
import android.text.InputType
import android.text.TextUtils
import android.text.TextWatcher
import android.view.Gravity
import android.view.HapticFeedbackConstants
import android.view.MotionEvent
import android.view.View
import android.view.ViewGroup
import android.view.WindowManager
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.ImageButton
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.RecyclerView
import com.google.android.material.bottomsheet.BottomSheetBehavior
import com.google.android.material.bottomsheet.BottomSheetDialog
import io.noties.markwon.Markwon
import io.qzz.ifly.agychat.data.BtwDoneEvent
import io.qzz.ifly.agychat.data.BtwMetaEvent
import io.qzz.ifly.agychat.data.BtwStreamListener
import io.qzz.ifly.agychat.data.BtwTurnMessage
import okhttp3.Call
import java.util.Locale
import java.util.UUID
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference

/**
 * Unified hybrid `/btw` side-channel Q&A BottomSheet supporting:
 * - Native `agy` `/btw` passthrough and universal sidecar fallback across all CLIs & history sessions
 * - Streaming SSE rendering via Markwon with throttled incremental bubble updates (zero flicker)
 * - In-memory per-(hostId, sessionKey) LRU cache (max 8 sessions, max 6 turns per session)
 * - Copy & "引用到主输入框" actions, Stop button cancellation, strict HostTag + lifecycle cleanup
 */
object BtwSheetHelper {

    private const val MAX_CACHED_SESSIONS = 8
    private const val MAX_TURNS_PER_SESSION = 6
    private const val STREAM_RENDER_THROTTLE_MS = 48L

    private data class BtwMessage(
        val id: String = UUID.randomUUID().toString(),
        val role: String, // "user" | "assistant"
        var content: String = "",
        var streaming: Boolean = false,
        var error: String = "",
        var mode: String = "",
        var engine: String = ""
    )

    private class BtwSessionCache {
        var mode: String = ""
        var engine: String = ""
        var fallbackReason: String = ""
        val messages: MutableList<BtwMessage> = mutableListOf()
    }

    private val cacheLock = Any()
    private val sessionCache = object : LinkedHashMap<String, BtwSessionCache>(16, 0.75f, true) {
        override fun removeEldestEntry(eldest: MutableMap.MutableEntry<String, BtwSessionCache>?): Boolean {
            return size > MAX_CACHED_SESSIONS
        }
    }

    private val mainHandler = Handler(Looper.getMainLooper())

    fun clearHostCache(hostId: String) {
        if (hostId.isBlank()) return
        val prefix = "$hostId::"
        synchronized(cacheLock) {
            val it = sessionCache.entries.iterator()
            while (it.hasNext()) {
                if (it.next().key.startsWith(prefix)) it.remove()
            }
        }
    }

    fun clearPidCache(hostId: String, wtPid: Long) {
        if (hostId.isBlank() || wtPid <= 0L) return
        val key = "$hostId::pid:$wtPid"
        synchronized(cacheLock) {
            sessionCache.remove(key)
        }
    }

    private fun buildCacheKey(hostId: String, conversationId: String, wtPid: Long): String {
        val cid = conversationId.trim()
        val sKey = if (cid.isNotEmpty()) "conv:$cid" else "pid:$wtPid"
        return "$hostId::$sKey"
    }

    private fun getOrCreateCache(key: String): BtwSessionCache {
        synchronized(cacheLock) {
            return sessionCache.getOrPut(key) { BtwSessionCache() }
        }
    }

    private fun trimCacheMessages(cache: BtwSessionCache) {
        val maxMsgs = MAX_TURNS_PER_SESSION * 2
        synchronized(cacheLock) {
            while (cache.messages.size > maxMsgs) {
                cache.messages.removeAt(0)
            }
        }
    }

    private fun snapshotHistoryForRequest(messages: List<BtwMessage>): List<BtwTurnMessage> {
        val valid = mutableListOf<BtwTurnMessage>()
        for (m in messages) {
            if (m.streaming) continue
            if (m.role == "assistant" && m.error.isNotEmpty()) continue
            val text = m.content.trim()
            if (text.isEmpty()) continue
            valid.add(BtwTurnMessage(role = m.role, content = text))
        }
        val maxItems = MAX_TURNS_PER_SESSION * 2
        return if (valid.size > maxItems) valid.takeLast(maxItems) else valid
    }

    private class MaxHeightLinearLayout(
        context: Context,
        initialMaxHeightPx: Int
    ) : LinearLayout(context) {
        private var maxHeightPx: Int = initialMaxHeightPx

        fun setMaxHeightPx(px: Int) {
            val clamped = px.coerceAtLeast(0)
            if (maxHeightPx != clamped) {
                maxHeightPx = clamped
                requestLayout()
            }
        }

        override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
            val capped = if (maxHeightPx > 0) {
                val mode = MeasureSpec.getMode(heightMeasureSpec)
                val size = MeasureSpec.getSize(heightMeasureSpec)
                when (mode) {
                    MeasureSpec.EXACTLY -> MeasureSpec.makeMeasureSpec(minOf(size, maxHeightPx), MeasureSpec.EXACTLY)
                    MeasureSpec.AT_MOST -> MeasureSpec.makeMeasureSpec(minOf(size, maxHeightPx), MeasureSpec.AT_MOST)
                    else -> MeasureSpec.makeMeasureSpec(maxHeightPx, MeasureSpec.AT_MOST)
                }
            } else {
                heightMeasureSpec
            }
            super.onMeasure(widthMeasureSpec, capped)
        }
    }

    @SuppressLint("ClickableViewAccessibility")
    fun show(
        activity: Activity,
        markwon: Markwon,
        conversationId: String,
        wtPid: Long,
        sessionTitle: String,
        initialQuestion: String = "",
        canQuoteToMain: Boolean = true,
        onQuoteToMain: (String) -> Unit,
        onDismiss: (() -> Unit)? = null
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        val app = AgyChatApp.instance
        val reqHostId = app.getActiveHostId()
        val reqEpoch = app.currentHostEpoch()
        if (reqHostId.isBlank()) {
            Toast.makeText(activity, "当前未连接主机", Toast.LENGTH_SHORT).show()
            return null
        }
        val cleanConvId = conversationId.trim()
        if (cleanConvId.isEmpty() && wtPid <= 0L) {
            Toast.makeText(activity, "当前会话尚未就绪，暂无法使用 /btw 旁路问答", Toast.LENGTH_SHORT).show()
            return null
        }
        val reqTag = HostTag(reqHostId, reqEpoch)
        val cacheKey = buildCacheKey(reqHostId, cleanConvId, wtPid)
        val cache = getOrCreateCache(cacheKey)
        val dp = activity.resources.displayMetrics.density
        val maxSheetH = (activity.resources.displayMetrics.heightPixels * 0.86f).toInt()

        val sheetAlive = AtomicBoolean(true)
        val activeCallRef = AtomicReference<Call?>(null)
        var activeStreamGen = 0L
        var activeAssistantMsg: BtwMessage? = null
        var pendingRenderRunnable: Runnable? = null
        var userScrolledUp = false

        val dialog = BottomSheetDialog(activity, R.style.ThemeOverlay_TailTerm_BottomSheet)
        @Suppress("DEPRECATION")
        dialog.window?.setSoftInputMode(WindowManager.LayoutParams.SOFT_INPUT_ADJUST_RESIZE)

        val baseBottomPad = (12 * dp).toInt()
        val root = MaxHeightLinearLayout(activity, maxSheetH).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_bottom_sheet)
            setPadding((14 * dp).toInt(), (10 * dp).toInt(), (14 * dp).toInt(), baseBottomPad)
        }

        // Handle pill
        root.addView(
            View(activity).apply { setBackgroundResource(R.drawable.bg_sheet_handle) },
            LinearLayout.LayoutParams((38 * dp).toInt(), (4 * dp).toInt()).apply {
                gravity = Gravity.CENTER_HORIZONTAL
                bottomMargin = (8 * dp).toInt()
            }
        )

        // Top bar row 1: Title + Clear + Close
        val topRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val tvTitle = TextView(activity).apply {
            text = "旁路提问 /btw"
            textSize = 16.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val btnClear = TextView(activity).apply {
            text = "清空"
            textSize = 12.5f
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt())
            isClickable = true
            isFocusable = true
            visibility = View.GONE
        }
        val btnClose = TextView(activity).apply {
            text = "关闭"
            textSize = 12.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            setPadding((10 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        if (GlobalMoreSheetHelper.willHaveBackParent(activity, "btw")) {
            topRow.addView(
                ThemeHelper.createHeaderBackButton(activity) {
                    GlobalMoreSheetHelper.navigateBack(activity)
                },
                LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                    marginStart = (-10 * dp).toInt()
                    marginEnd = (4 * dp).toInt()
                }
            )
        }
        topRow.addView(tvTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        topRow.addView(btnClear)
        topRow.addView(btnClose)
        root.addView(topRow)

        // Top bar row 2: Mode badge + session context label
        val metaRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (4 * dp).toInt(), 0, (6 * dp).toInt())
        }
        val tvModeBadge = TextView(activity).apply {
            textSize = 10.5f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            includeFontPadding = false
            maxWidth = (180 * dp).toInt()
            setPadding((7 * dp).toInt(), (2.5f * dp).toInt(), (7 * dp).toInt(), (2.5f * dp).toInt())
        }
        val shortCode = UiFormatHelper.shortSessionCode(cleanConvId)
        val cleanTitle = sessionTitle.trim().ifBlank { if (wtPid > 0L) "PID $wtPid" else "历史对话" }
        val tvSessionCtx = TextView(activity).apply {
            text = if (shortCode.isNotEmpty()) "$shortCode · $cleanTitle" else cleanTitle
            textSize = 11.5f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            setPadding((8 * dp).toInt(), 0, 0, 0)
        }
        metaRow.addView(tvModeBadge)
        metaRow.addView(tvSessionCtx, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        root.addView(metaRow)

        // Optional fallback hint banner (e.g. native_timeout)
        val tvFallbackHint = TextView(activity).apply {
            textSize = 11.5f
            setLineSpacing(0f, 1.25f)
            setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt())
            visibility = View.GONE
        }
        root.addView(
            tvFallbackHint,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (6 * dp).toInt()
            }
        )

        // Subtle divider
        root.addView(
            View(activity).apply {
                setBackgroundColor(ContextCompat.getColor(activity, R.color.border_subtle))
                alpha = 0.7f
            },
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (0.8f * dp).toInt().coerceAtLeast(1))
        )

        // Middle message area (empty placeholder + RecyclerView)
        val defaultContentMinH = (220 * dp).toInt()
        val imeContentMinH = (96 * dp).toInt()
        val contentHost = FrameLayout(activity).apply {
            minimumHeight = defaultContentMinH
        }
        val baseLeftPad = root.paddingLeft
        val baseTopPad = root.paddingTop
        val baseRightPad = root.paddingRight
        ViewCompat.setOnApplyWindowInsetsListener(root) { v, insets ->
            val navBars = insets.getInsets(
                WindowInsetsCompat.Type.navigationBars() or WindowInsetsCompat.Type.displayCutout()
            )
            val topBars = insets.getInsets(
                WindowInsetsCompat.Type.statusBars() or WindowInsetsCompat.Type.displayCutout()
            )
            val ime = insets.getInsets(WindowInsetsCompat.Type.ime())
            val extraBottom = maxOf(navBars.bottom, ime.bottom)
            if (v.paddingBottom != baseBottomPad + extraBottom) {
                v.setPadding(baseLeftPad, baseTopPad, baseRightPad, baseBottomPad + extraBottom)
            }
            if (ime.bottom > 0) {
                val screenH = v.resources.displayMetrics.heightPixels
                root.setMaxHeightPx(minOf(maxSheetH, (screenH - topBars.top - (16 * dp).toInt()).coerceAtLeast((260 * dp).toInt())))
                if (contentHost.minimumHeight != imeContentMinH) {
                    contentHost.minimumHeight = imeContentMinH
                }
            } else {
                root.setMaxHeightPx(maxSheetH)
                if (contentHost.minimumHeight != defaultContentMinH) {
                    contentHost.minimumHeight = defaultContentMinH
                }
            }
            insets
        }
        root.addOnAttachStateChangeListener(object : View.OnAttachStateChangeListener {
            override fun onViewAttachedToWindow(v: View) {
                v.removeOnAttachStateChangeListener(this)
                ViewCompat.requestApplyInsets(v)
            }
            override fun onViewDetachedFromWindow(v: View) = Unit
        })
        val emptyBox = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER
            setPadding((18 * dp).toInt(), (24 * dp).toInt(), (18 * dp).toInt(), (24 * dp).toInt())
        }
        emptyBox.addView(TextView(activity).apply {
            text = "💬 独立旁路问答，不打断主线任务"
            textSize = 13.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            gravity = Gravity.CENTER
        })
        emptyBox.addView(TextView(activity).apply {
            text = "提问不会写入主会话记录；回答完成后可一键复制或引用到主输入框继续协作。"
            textSize = 12f
            setLineSpacing(0f, 1.3f)
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            gravity = Gravity.CENTER
            setPadding(0, (6 * dp).toInt(), 0, 0)
        })

        val rvMessages = RecyclerView(activity).apply {
            clipToPadding = false
            setPadding(0, (8 * dp).toInt(), 0, (8 * dp).toInt())
            itemAnimator = null
            overScrollMode = View.OVER_SCROLL_IF_CONTENT_SCROLLS
        }
        val lm = LinearLayoutManager(activity).apply {
            stackFromEnd = false
        }
        rvMessages.layoutManager = lm

        contentHost.addView(
            rvMessages,
            FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT)
        )
        contentHost.addView(
            emptyBox,
            FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT)
        )
        root.addView(
            contentHost,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f)
        )

        // Bottom composer row: follow-up EditText + Send/Stop circle button
        val composerWrap = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.BOTTOM
            setBackgroundResource(R.drawable.bg_input_field)
            setPadding((10 * dp).toInt(), (5 * dp).toInt(), (6 * dp).toInt(), (5 * dp).toInt())
        }
        val etQuestion = EditText(activity).apply {
            hint = "输入旁路问题，不打断主线…"
            textSize = 13.5f
            isSingleLine = false
            maxLines = 4
            inputType = InputType.TYPE_CLASS_TEXT or
                InputType.TYPE_TEXT_FLAG_MULTI_LINE or
                InputType.TYPE_TEXT_FLAG_CAP_SENTENCES
            imeOptions = EditorInfo.IME_ACTION_SEND
            background = null
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            setHintTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            setPadding((2 * dp).toInt(), (6 * dp).toInt(), (6 * dp).toInt(), (6 * dp).toInt())
            setOnTouchListener { v, event ->
                if (v.canScrollVertically(1) || v.canScrollVertically(-1)) {
                    when (event.actionMasked) {
                        MotionEvent.ACTION_DOWN, MotionEvent.ACTION_MOVE ->
                            v.parent?.requestDisallowInterceptTouchEvent(true)
                        MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL ->
                            v.parent?.requestDisallowInterceptTouchEvent(false)
                    }
                }
                false
            }
        }
        val btnSendOrStop = ImageButton(activity).apply {
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            setPadding((9 * dp).toInt(), (9 * dp).toInt(), (9 * dp).toInt(), (9 * dp).toInt())
            contentDescription = "发送旁路提问"
        }
        composerWrap.addView(
            etQuestion,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                gravity = Gravity.CENTER_VERTICAL
            }
        )
        composerWrap.addView(
            btnSendOrStop,
            LinearLayout.LayoutParams((36 * dp).toInt(), (36 * dp).toInt()).apply {
                marginStart = (6 * dp).toInt()
                bottomMargin = (1 * dp).toInt()
            }
        )
        root.addView(
            composerWrap,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (8 * dp).toInt()
            }
        )

        fun hideIme() {
            val imm = activity.getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager
            val token = dialog.currentFocus?.windowToken ?: root.windowToken
            imm?.hideSoftInputFromWindow(token, 0)
        }

        fun showInputKeyboard() {
            etQuestion.requestFocus()
            etQuestion.postDelayed({
                if (!sheetAlive.get() || activity.isFinishing || activity.isDestroyed) return@postDelayed
                etQuestion.requestFocus()
                val imm = activity.getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager
                imm?.showSoftInput(etQuestion, InputMethodManager.SHOW_IMPLICIT)
            }, 90L)
        }

        fun isContextStillValid(): Boolean {
            return sheetAlive.get() &&
                !activity.isFinishing &&
                !activity.isDestroyed &&
                app.getActiveHostId() == reqHostId &&
                app.currentHostEpoch() == reqEpoch
        }

        val adapter = BtwMessageAdapter(
            markwon = markwon,
            canQuoteToMain = canQuoteToMain,
            onCopy = { answer ->
                val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                cm?.setPrimaryClip(ClipData.newPlainText("btw_answer", answer))
                root.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
                Toast.makeText(activity, "已复制到剪贴板", Toast.LENGTH_SHORT).show()
            },
            onQuote = { answer ->
                hideIme()
                dialog.dismiss()
                onQuoteToMain(answer)
            }
        )
        rvMessages.adapter = adapter
        rvMessages.addOnScrollListener(object : RecyclerView.OnScrollListener() {
            override fun onScrolled(recyclerView: RecyclerView, dx: Int, dy: Int) {
                userScrolledUp = recyclerView.canScrollVertically(1)
            }
        })

        fun updateModeHeaderUi() {
            val night = ThemeHelper.isNightMode(activity)
            val mode = cache.mode.trim().lowercase(Locale.ROOT)
            val engine = cache.engine.trim()
            when (mode) {
                "native_agy", "native" -> {
                    val accent = Color.parseColor(if (night) "#FBBF24" else "#B45309")
                    applyPillStyle(tvModeBadge, accent, night)
                    tvModeBadge.text = "⚡ 原生 /btw"
                }
                "generic", "sidecar" -> {
                    val accent = Color.parseColor(if (night) "#60A5FA" else "#2563EB")
                    applyPillStyle(tvModeBadge, accent, night)
                    tvModeBadge.text = if (engine.isNotEmpty()) "💬 旁路问答 · $engine" else "💬 旁路问答"
                }
                else -> {
                    val accent = ContextCompat.getColor(activity, R.color.text_secondary)
                    applyPillStyle(tvModeBadge, accent, night)
                    tvModeBadge.text = "💬 旁路问答 · 就绪"
                }
            }

            val fb = cache.fallbackReason.trim().lowercase(Locale.ROOT)
            when {
                fb == "native_timeout" -> {
                    val accent = Color.parseColor(if (night) "#FBBF24" else "#B45309")
                    tvFallbackHint.text = "原生 /btw 响应超时，已自动降级通用旁路引擎继续回答"
                    tvFallbackHint.setTextColor(accent)
                    tvFallbackHint.background = buildSoftBannerBg(activity, accent)
                    tvFallbackHint.visibility = View.VISIBLE
                }
                fb == "native_send_failed" -> {
                    val accent = Color.parseColor(if (night) "#FBBF24" else "#B45309")
                    tvFallbackHint.text = "原生 /btw 投递失败，已自动降级通用旁路引擎继续回答"
                    tvFallbackHint.setTextColor(accent)
                    tvFallbackHint.background = buildSoftBannerBg(activity, accent)
                    tvFallbackHint.visibility = View.VISIBLE
                }
                fb.isNotEmpty() -> {
                    val accent = Color.parseColor(if (night) "#FBBF24" else "#B45309")
                    tvFallbackHint.text = "已自动降级通用旁路引擎（$fb）"
                    tvFallbackHint.setTextColor(accent)
                    tvFallbackHint.background = buildSoftBannerBg(activity, accent)
                    tvFallbackHint.visibility = View.VISIBLE
                }
                else -> {
                    tvFallbackHint.visibility = View.GONE
                }
            }
        }

        fun updateActionButtonUi() {
            val streaming = activeCallRef.get() != null
            val hasText = etQuestion.text?.toString()?.trim().orEmpty().isNotEmpty()
            when {
                streaming -> {
                    btnSendOrStop.isEnabled = true
                    btnSendOrStop.setImageResource(R.drawable.ic_stop_square)
                    btnSendOrStop.imageTintList = ColorStateList.valueOf(Color.WHITE)
                    btnSendOrStop.setBackgroundResource(R.drawable.bg_circle_stop)
                    btnSendOrStop.contentDescription = "停止生成"
                }
                hasText -> {
                    btnSendOrStop.isEnabled = true
                    btnSendOrStop.setImageResource(R.drawable.ic_send_up)
                    btnSendOrStop.imageTintList = ColorStateList.valueOf(
                        ContextCompat.getColor(activity, R.color.icon_send_active)
                    )
                    btnSendOrStop.setBackgroundResource(R.drawable.bg_circle_send)
                    btnSendOrStop.contentDescription = "发送旁路提问"
                }
                else -> {
                    btnSendOrStop.isEnabled = false
                    btnSendOrStop.setImageResource(R.drawable.ic_send_up)
                    btnSendOrStop.imageTintList = ColorStateList.valueOf(
                        ContextCompat.getColor(activity, R.color.icon_send_disabled)
                    )
                    btnSendOrStop.setBackgroundResource(R.drawable.bg_circle_disabled)
                    btnSendOrStop.contentDescription = "发送旁路提问"
                }
            }
            val hasMsgs = synchronized(cacheLock) { cache.messages.isNotEmpty() }
            btnClear.visibility = if (hasMsgs) View.VISIBLE else View.GONE
        }

        fun scrollToBottomNow() {
            val count = adapter.itemCount
            if (count > 0) {
                rvMessages.post {
                    if (sheetAlive.get() && adapter.itemCount > 0) {
                        lm.scrollToPositionWithOffset(adapter.itemCount - 1, -1_000_000)
                    }
                }
            }
        }

        fun syncListFull(scrollBottom: Boolean = false) {
            val snapshot = synchronized(cacheLock) { cache.messages.toList() }
            val isEmpty = snapshot.isEmpty()
            emptyBox.visibility = if (isEmpty) View.VISIBLE else View.GONE
            rvMessages.visibility = if (isEmpty) View.GONE else View.VISIBLE
            adapter.submitList(snapshot)
            updateActionButtonUi()
            if (scrollBottom && !isEmpty) {
                userScrolledUp = false
                scrollToBottomNow()
            }
        }

        fun cancelPendingRender() {
            pendingRenderRunnable?.let { mainHandler.removeCallbacks(it) }
            pendingRenderRunnable = null
        }

        fun scheduleStreamingBubbleRefresh() {
            if (pendingRenderRunnable != null) return
            val r = Runnable {
                pendingRenderRunnable = null
                if (!isContextStillValid()) return@Runnable
                val curMsg = activeAssistantMsg ?: return@Runnable
                adapter.notifyStreamingMessageUpdated(curMsg.id)
                if (!userScrolledUp) {
                    scrollToBottomNow()
                }
            }
            pendingRenderRunnable = r
            mainHandler.postDelayed(r, STREAM_RENDER_THROTTLE_MS)
        }

        fun stopActiveStream(fromUserStop: Boolean) {
            cancelPendingRender()
            activeStreamGen++
            val call = activeCallRef.getAndSet(null)
            runCatching { call?.cancel() }
            val curMsg = activeAssistantMsg
            activeAssistantMsg = null
            if (curMsg != null) {
                curMsg.streaming = false
                if (fromUserStop && curMsg.content.isBlank() && curMsg.error.isBlank()) {
                    curMsg.error = "已手动停止生成"
                }
            }
            if (isContextStillValid()) {
                syncListFull(scrollBottom = false)
                if (fromUserStop) {
                    Toast.makeText(activity, "已停止旁路回答", Toast.LENGTH_SHORT).show()
                }
            }
        }

        fun submitQuestion(rawQ: String) {
            val q = rawQ.trim()
            if (q.isEmpty()) return
            if (!isContextStillValid()) return
            if (activeCallRef.get() != null) {
                Toast.makeText(activity, "正在生成上一条回答，请稍候或先点击停止", Toast.LENGTH_SHORT).show()
                return
            }

            val historyToSend = synchronized(cacheLock) {
                snapshotHistoryForRequest(cache.messages)
            }
            val userMsg = BtwMessage(role = "user", content = q)
            val assistantMsg = BtwMessage(
                role = "assistant",
                content = "",
                streaming = true,
                mode = cache.mode,
                engine = cache.engine
            )
            synchronized(cacheLock) {
                cache.messages.add(userMsg)
                cache.messages.add(assistantMsg)
            }
            activeAssistantMsg = assistantMsg
            etQuestion.setText("")
            syncListFull(scrollBottom = true)

            val myGen = ++activeStreamGen
            val startedCall = try {
                app.api.streamBtwAsk(
                    conversationId = cleanConvId,
                    pid = wtPid,
                    question = q,
                    preferMode = "auto",
                    history = historyToSend,
                    hostTag = reqTag,
                    listener = object : BtwStreamListener {
                        override fun onMeta(meta: BtwMetaEvent) {
                            mainHandler.post {
                                if (!isContextStillValid() || myGen != activeStreamGen) return@post
                                if (meta.mode.isNotEmpty()) {
                                    cache.mode = meta.mode
                                    assistantMsg.mode = meta.mode
                                }
                                if (meta.engine.isNotEmpty()) {
                                    cache.engine = meta.engine
                                    assistantMsg.engine = meta.engine
                                }
                                cache.fallbackReason = meta.fallbackReason
                                updateModeHeaderUi()
                                adapter.notifyStreamingMessageUpdated(assistantMsg.id)
                            }
                        }

                        override fun onDelta(text: String) {
                            mainHandler.post {
                                if (!isContextStillValid() || myGen != activeStreamGen) return@post
                                assistantMsg.content += text
                                scheduleStreamingBubbleRefresh()
                            }
                        }

                        override fun onDone(done: BtwDoneEvent) {
                            mainHandler.post {
                                if (!isContextStillValid() || myGen != activeStreamGen) return@post
                                cancelPendingRender()
                                activeCallRef.set(null)
                                activeAssistantMsg = null
                                if (done.mode.isNotEmpty()) {
                                    cache.mode = done.mode
                                    assistantMsg.mode = done.mode
                                }
                                if (done.engine.isNotEmpty()) {
                                    cache.engine = done.engine
                                    assistantMsg.engine = done.engine
                                }
                                if (done.fallbackReason.isNotEmpty()) {
                                    cache.fallbackReason = done.fallbackReason
                                }
                                if (assistantMsg.content.isBlank() && done.answer.isNotBlank()) {
                                    assistantMsg.content = done.answer
                                }
                                assistantMsg.streaming = false
                                if (assistantMsg.content.isBlank() && assistantMsg.error.isBlank()) {
                                    assistantMsg.error = "未返回有效回答内容"
                                }
                                trimCacheMessages(cache)
                                updateModeHeaderUi()
                                syncListFull(scrollBottom = !userScrolledUp)
                            }
                        }

                        override fun onError(message: String, code: String, httpStatus: Int) {
                            mainHandler.post {
                                if (!isContextStillValid() || myGen != activeStreamGen) return@post
                                cancelPendingRender()
                                activeCallRef.set(null)
                                activeAssistantMsg = null
                                assistantMsg.streaming = false
                                assistantMsg.error = message.ifBlank { "旁路问答请求失败" }
                                trimCacheMessages(cache)
                                syncListFull(scrollBottom = !userScrolledUp)
                            }
                        }
                    }
                )
            } catch (t: Throwable) {
                activeAssistantMsg = null
                assistantMsg.streaming = false
                assistantMsg.error = t.message?.ifBlank { "发起旁路问答失败" } ?: "发起旁路问答失败"
                trimCacheMessages(cache)
                syncListFull(scrollBottom = true)
                null
            }
            if (startedCall != null) {
                activeCallRef.set(startedCall)
                updateActionButtonUi()
            }
        }

        // Wire controls
        var activeConfirmDialog: BottomSheetDialog? = null
        fun dismissConfirmDialog() {
            val dlg = activeConfirmDialog
            activeConfirmDialog = null
            if (dlg != null && dlg.isShowing) {
                runCatching { dlg.dismiss() }
            }
        }
        btnClose.setOnClickListener {
            hideIme()
            GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
        }
        btnClear.setOnClickListener {
            if (!isContextStillValid()) return@setOnClickListener
            dismissConfirmDialog()
            activeConfirmDialog = ThemeHelper.showConfirmSheet(
                context = activity,
                title = "清空旁路问答记录？",
                message = "将清除当前会话的旁路问答上下文；如果正在生成回复也会立即停止。",
                positiveText = "确认清空",
                negativeText = "取消",
                isDangerous = true,
                onPositive = {
                    activeConfirmDialog = null
                    if (!isContextStillValid()) return@showConfirmSheet
                    stopActiveStream(fromUserStop = false)
                    synchronized(cacheLock) {
                        cache.messages.clear()
                        cache.mode = ""
                        cache.engine = ""
                        cache.fallbackReason = ""
                    }
                    updateModeHeaderUi()
                    syncListFull(scrollBottom = false)
                    Toast.makeText(activity, "已清空旁路问答记录", Toast.LENGTH_SHORT).show()
                },
                onNegative = { activeConfirmDialog = null },
                onCancel = { activeConfirmDialog = null }
            ).also { GlobalMoreSheetHelper.showOverlaySheet(activity, it) }
        }
        btnSendOrStop.setOnClickListener {
            if (activeCallRef.get() != null) {
                btnSendOrStop.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
                stopActiveStream(fromUserStop = true)
            } else {
                val q = etQuestion.text?.toString()?.trim().orEmpty()
                if (q.isNotEmpty()) {
                    btnSendOrStop.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
                    submitQuestion(q)
                }
            }
        }
        etQuestion.setOnEditorActionListener { _, actionId, _ ->
            if (actionId == EditorInfo.IME_ACTION_SEND && activeCallRef.get() == null) {
                val q = etQuestion.text?.toString()?.trim().orEmpty()
                if (q.isNotEmpty()) {
                    submitQuestion(q)
                }
                true
            } else {
                false
            }
        }
        etQuestion.addTextChangedListener(object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                updateActionButtonUi()
            }
        })

        // Initial render from session cache
        updateModeHeaderUi()
        syncListFull(scrollBottom = true)

        dialog.setOnShowListener {
            val bs = dialog.findViewById<View>(com.google.android.material.R.id.design_bottom_sheet)
            if (bs != null) {
                bs.setBackgroundColor(Color.TRANSPARENT)
                BottomSheetBehavior.from(bs).apply {
                    peekHeight = maxSheetH
                    isFitToContents = true
                    skipCollapsed = true
                    isDraggable = false
                    state = BottomSheetBehavior.STATE_EXPANDED
                }
            }
            val initQ = initialQuestion.trim()
            if (initQ.isNotEmpty()) {
                submitQuestion(initQ)
            } else {
                showInputKeyboard()
            }
        }

        // Lifecycle + HostSwitch binding to prevent WindowLeaked & stray SSE streams
        lateinit var cleanup: () -> Unit

        val switchListener = object : HostSwitchListener {
            override fun onHostSwitched(newHostId: String, newEpoch: Long) {
                runCatching { activeCallRef.getAndSet(null)?.cancel() }
                mainHandler.post {
                    if (dialog.isShowing) {
                        runCatching { dialog.dismiss() }
                    } else {
                        cleanup()
                    }
                }
            }
        }
        app.addHostSwitchListener(switchListener)

        val owner = activity as? LifecycleOwner
        val lifecycleObserver = owner?.let {
            object : DefaultLifecycleObserver {
                override fun onDestroy(owner: LifecycleOwner) {
                    if (dialog.isShowing) runCatching { dialog.dismiss() }
                }
            }
        }
        if (owner != null && lifecycleObserver != null) {
            owner.lifecycle.addObserver(lifecycleObserver)
        }

        cleanup = {
            if (sheetAlive.compareAndSet(true, false)) {
                dismissConfirmDialog()
                cancelPendingRender()
                activeStreamGen++
                val call = activeCallRef.getAndSet(null)
                runCatching { call?.cancel() }
                activeAssistantMsg?.let { cur ->
                    cur.streaming = false
                }
                activeAssistantMsg = null
                hideIme()
                app.removeHostSwitchListener(switchListener)
                if (owner != null && lifecycleObserver != null) {
                    owner.lifecycle.removeObserver(lifecycleObserver)
                }
                onDismiss?.invoke()
            }
        }

        dialog.setContentView(root)
        dialog.setOnDismissListener { cleanup() }
        val shown = GlobalMoreSheetHelper.pushPageAndShow(
            activity = activity,
            routeKey = "btw",
            dialog = dialog,
            reopenSelf = {
                show(
                    activity = activity,
                    markwon = markwon,
                    conversationId = conversationId,
                    wtPid = wtPid,
                    sessionTitle = sessionTitle,
                    initialQuestion = "",
                    canQuoteToMain = canQuoteToMain,
                    onQuoteToMain = onQuoteToMain,
                    onDismiss = onDismiss
                )
            }
        )
        if (!shown) {
            cleanup()
            return null
        }
        return dialog
    }

    private fun applyPillStyle(tv: TextView, accentColor: Int, night: Boolean) {
        val dp = tv.context.resources.displayMetrics.density
        val fill = Color.argb(if (night) 46 else 26, Color.red(accentColor), Color.green(accentColor), Color.blue(accentColor))
        val stroke = Color.argb(if (night) 130 else 96, Color.red(accentColor), Color.green(accentColor), Color.blue(accentColor))
        tv.background = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(fill)
            setStroke((1f * dp).toInt().coerceAtLeast(1), stroke)
        }
        tv.setTextColor(accentColor)
        tv.setTypeface(null, Typeface.BOLD)
    }

    private fun buildSoftBannerBg(context: Context, accentColor: Int): GradientDrawable {
        val dp = context.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(context)
        val fill = Color.argb(if (night) 40 else 22, Color.red(accentColor), Color.green(accentColor), Color.blue(accentColor))
        val stroke = Color.argb(if (night) 110 else 80, Color.red(accentColor), Color.green(accentColor), Color.blue(accentColor))
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 10f * dp
            setColor(fill)
            setStroke((1f * dp).toInt().coerceAtLeast(1), stroke)
        }
    }

    private class BtwMessageAdapter(
        private val markwon: Markwon,
        private val canQuoteToMain: Boolean,
        private val onCopy: (String) -> Unit,
        private val onQuote: (String) -> Unit
    ) : RecyclerView.Adapter<RecyclerView.ViewHolder>() {

        companion object {
            private const val TYPE_USER = 1
            private const val TYPE_ASSISTANT = 2
            private const val PAYLOAD_STREAM_DELTA = "stream_delta"
        }

        private val items = mutableListOf<BtwMessage>()

        fun submitList(newItems: List<BtwMessage>) {
            items.clear()
            items.addAll(newItems)
            notifyDataSetChanged()
        }

        fun notifyStreamingMessageUpdated(msgId: String) {
            val idx = items.indexOfLast { it.id == msgId }
            if (idx >= 0) {
                notifyItemChanged(idx, PAYLOAD_STREAM_DELTA)
            }
        }

        override fun getItemCount(): Int = items.size

        override fun getItemViewType(position: Int): Int {
            return if (items[position].role == "user") TYPE_USER else TYPE_ASSISTANT
        }

        override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): RecyclerView.ViewHolder {
            val ctx = parent.context
            val dp = ctx.resources.displayMetrics.density
            if (viewType == TYPE_USER) {
                val wrap = LinearLayout(ctx).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.END
                    layoutParams = RecyclerView.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    ).apply {
                        bottomMargin = (8 * dp).toInt()
                    }
                    setPadding((36 * dp).toInt(), 0, 0, 0)
                }
                val tv = TextView(ctx).apply {
                    setBackgroundResource(R.drawable.bg_bubble_user)
                    setTextColor(ContextCompat.getColor(ctx, R.color.text_user_bubble))
                    textSize = 13.5f
                    setLineSpacing(0f, 1.28f)
                    setPadding((11 * dp).toInt(), (8 * dp).toInt(), (11 * dp).toInt(), (8 * dp).toInt())
                    setTextIsSelectable(true)
                    highlightColor = ContextCompat.getColor(ctx, R.color.text_highlight)
                }
                wrap.addView(tv, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
                return UserVH(wrap, tv)
            }

            val card = LinearLayout(ctx).apply {
                orientation = LinearLayout.VERTICAL
                setBackgroundResource(R.drawable.bg_bubble_assistant)
                setPadding((11 * dp).toInt(), (9 * dp).toInt(), (11 * dp).toInt(), (9 * dp).toInt())
                layoutParams = RecyclerView.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply {
                    bottomMargin = (10 * dp).toInt()
                    marginEnd = (10 * dp).toInt()
                }
            }
            val headRow = LinearLayout(ctx).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            val tvHeader = TextView(ctx).apply {
                textSize = 11f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
            }
            val tvState = TextView(ctx).apply {
                textSize = 11f
                setTextColor(ContextCompat.getColor(ctx, R.color.accent_blue))
                visibility = View.GONE
            }
            headRow.addView(tvHeader, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            headRow.addView(tvState)
            card.addView(headRow)

            val tvBody = TextView(ctx).apply {
                textSize = 13.5f
                setLineSpacing(0f, 1.32f)
                setTextColor(ContextCompat.getColor(ctx, R.color.text_primary))
                setPadding(0, (5 * dp).toInt(), 0, 0)
                setTextIsSelectable(true)
                highlightColor = ContextCompat.getColor(ctx, R.color.text_highlight)
                movementMethod = SelectableLinkMovementMethod()
            }
            card.addView(tvBody)

            val tvError = TextView(ctx).apply {
                textSize = 12f
                setLineSpacing(0f, 1.25f)
                setTextColor(ContextCompat.getColor(ctx, R.color.status_red))
                setPadding(0, (5 * dp).toInt(), 0, 0)
                visibility = View.GONE
            }
            card.addView(tvError)

            val actionRow = LinearLayout(ctx).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(0, (8 * dp).toInt(), 0, 0)
                visibility = View.GONE
            }
            val btnCopy = TextView(ctx).apply {
                text = "复制"
                textSize = 11.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(ctx, R.color.text_secondary))
                setBackgroundResource(R.drawable.bg_pill)
                setPadding((10 * dp).toInt(), (4 * dp).toInt(), (10 * dp).toInt(), (4 * dp).toInt())
                isClickable = true
                isFocusable = true
            }
            val btnQuote = TextView(ctx).apply {
                text = "引用到主输入框"
                textSize = 11.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(ctx, R.color.accent_blue))
                setBackgroundResource(R.drawable.bg_pill)
                setPadding((10 * dp).toInt(), (4 * dp).toInt(), (10 * dp).toInt(), (4 * dp).toInt())
                isClickable = true
                isFocusable = true
            }
            actionRow.addView(btnCopy)
            actionRow.addView(
                btnQuote,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginStart = (8 * dp).toInt()
                }
            )
            card.addView(actionRow)
            return AssistantVH(card, tvHeader, tvState, tvBody, tvError, actionRow, btnCopy, btnQuote)
        }

        override fun onBindViewHolder(holder: RecyclerView.ViewHolder, position: Int) {
            bindViewHolderInternal(holder, items[position], isDeltaOnly = false)
        }

        override fun onBindViewHolder(
            holder: RecyclerView.ViewHolder,
            position: Int,
            payloads: MutableList<Any>
        ) {
            if (payloads.contains(PAYLOAD_STREAM_DELTA) && holder is AssistantVH) {
                bindViewHolderInternal(holder, items[position], isDeltaOnly = true)
            } else {
                bindViewHolderInternal(holder, items[position], isDeltaOnly = false)
            }
        }

        private fun bindViewHolderInternal(
            holder: RecyclerView.ViewHolder,
            msg: BtwMessage,
            isDeltaOnly: Boolean
        ) {
            if (holder is UserVH) {
                holder.tvText.text = msg.content
                return
            }
            val vh = holder as AssistantVH
            vh.tvHeader.text = when (msg.mode.lowercase(Locale.ROOT)) {
                "native_agy", "native" -> "⚡ 原生 /btw"
                "generic", "sidecar" -> if (msg.engine.isNotBlank()) "💬 旁路 · ${msg.engine}" else "💬 旁路问答"
                else -> "💬 旁路问答"
            }
            if (msg.streaming) {
                vh.tvState.visibility = View.VISIBLE
                vh.tvState.text = if (msg.content.isEmpty()) "思考中…" else "生成中…"
            } else {
                vh.tvState.visibility = View.GONE
            }

            if (msg.content.isNotEmpty()) {
                vh.tvBody.visibility = View.VISIBLE
                markwon.setMarkdown(vh.tvBody, msg.content)
            } else if (msg.streaming) {
                vh.tvBody.visibility = View.VISIBLE
                vh.tvBody.text = "正在连接旁路引擎…"
            } else {
                vh.tvBody.visibility = View.GONE
            }

            if (isDeltaOnly) return

            if (msg.error.isNotEmpty()) {
                vh.tvError.visibility = View.VISIBLE
                vh.tvError.text = "⚠ ${msg.error}"
            } else {
                vh.tvError.visibility = View.GONE
            }

            val showActions = !msg.streaming && msg.content.isNotBlank()
            if (showActions) {
                vh.actionRow.visibility = View.VISIBLE
                val answerSnapshot = msg.content
                vh.btnCopy.setOnClickListener { onCopy(answerSnapshot) }
                if (canQuoteToMain) {
                    vh.btnQuote.visibility = View.VISIBLE
                    vh.btnQuote.setOnClickListener { onQuote(answerSnapshot) }
                } else {
                    vh.btnQuote.visibility = View.GONE
                    vh.btnQuote.setOnClickListener(null)
                }
            } else {
                vh.actionRow.visibility = View.GONE
                vh.btnCopy.setOnClickListener(null)
                vh.btnQuote.setOnClickListener(null)
            }
        }

        private class UserVH(view: View, val tvText: TextView) : RecyclerView.ViewHolder(view)

        private class AssistantVH(
            view: View,
            val tvHeader: TextView,
            val tvState: TextView,
            val tvBody: TextView,
            val tvError: TextView,
            val actionRow: LinearLayout,
            val btnCopy: TextView,
            val btnQuote: TextView
        ) : RecyclerView.ViewHolder(view)
    }
}
