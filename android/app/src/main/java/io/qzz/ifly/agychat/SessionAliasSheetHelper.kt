package io.qzz.ifly.agychat

import android.app.Activity
import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Handler
import android.os.Looper
import android.text.Editable
import android.text.InputFilter
import android.text.InputType
import android.text.TextUtils
import android.text.TextWatcher
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.view.WindowManager
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import io.qzz.ifly.agychat.data.ChatSessionStore
import io.qzz.ifly.agychat.data.SessionAliasConflict
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Unified "名称与别名" BottomSheet shared by Home cards and ChatActivity.
 * Supports setting/clearing a global unique session alias (1~16 chars, even on blank tabs
 * without a conversationId), handling HTTP 409 active-session conflicts with inline
 * force-transfer UI, and editing/resetting/auto-summarizing the conversation title.
 */
object SessionAliasSheetHelper {

    private const val MAX_ALIAS_CHARS = 16
    private val mainHandler = Handler(Looper.getMainLooper())

    fun show(
        activity: Activity,
        scope: CoroutineScope,
        conversationId: String,
        wtPid: Long,
        currentTitle: String,
        currentAlias: String,
        focusAlias: Boolean = false,
        onAliasChanged: (newAlias: String, clearOwnerConvId: String, clearOwnerPid: Long) -> Unit = { _, _, _ -> },
        onTitleChanged: (newTitle: String) -> Unit = {},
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
            Toast.makeText(activity, "当前会话尚未就绪，暂无法编辑名称与别名", Toast.LENGTH_SHORT).show()
            return null
        }

        val dp = activity.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(activity)
        val shortCode = UiFormatHelper.shortSessionCode(cleanConvId)
        val canEditTitle = cleanConvId.isNotEmpty()

        var initialAlias = currentAlias.trim().trimStart('@', '#')
        var initialTitle = currentTitle.trim()
        var pendingConflict: SessionAliasConflict? = null
        var activeJob: Job? = null
        val inFlight = AtomicBoolean(false)
        val cleanedUp = AtomicBoolean(false)

        val (dialog, root) = ThemeHelper.createStyledSheet(activity)
        @Suppress("DEPRECATION")
        dialog.window?.setSoftInputMode(WindowManager.LayoutParams.SOFT_INPUT_ADJUST_RESIZE)

        fun isContextStillValid(): Boolean {
            return !activity.isFinishing &&
                !activity.isDestroyed &&
                app.getActiveHostId() == reqHostId &&
                app.currentHostEpoch() == reqEpoch
        }

        // Top header row: optional ← + "名称与别名" + 48dp close button
        val headerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, (10 * dp).toInt())
        }
        if (GlobalMoreSheetHelper.willHaveBackParent(activity, "session_alias")) {
            headerRow.addView(
                ThemeHelper.createHeaderBackButton(activity) {
                    GlobalMoreSheetHelper.navigateBack(activity)
                },
                LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                    marginStart = (-10 * dp).toInt()
                    marginEnd = (4 * dp).toInt()
                }
            )
        }
        headerRow.addView(
            TextView(activity).apply {
                text = "名称与别名"
                textSize = 18f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            },
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        headerRow.addView(
            ThemeHelper.createHeaderCloseButton(activity) {
                GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
            },
            LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                marginStart = (4 * dp).toInt()
                marginEnd = (-10 * dp).toInt()
            }
        )
        root.addView(headerRow)

        val scrollContent = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }
        val maxScrollH = (activity.resources.displayMetrics.heightPixels * 0.68f).toInt()
        val scroll = MaxHeightScrollView(activity, maxScrollH).apply {
            isVerticalScrollBarEnabled = true
            addView(scrollContent)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // ── Quick Copy Row (@alias / #shortCode) ─────────────────────────────────
        if (initialAlias.isNotEmpty() || shortCode.isNotEmpty()) {
            val copyRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(0, 0, 0, (10 * dp).toInt())
            }
            if (initialAlias.isNotEmpty()) {
                val btnCopyAlias = TextView(activity).apply {
                    text = "复制 @$initialAlias"
                    textSize = 12f
                    setTypeface(typeface, Typeface.BOLD)
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                    background = FedUiHelper.buildPillRippleDrawable(
                        context = activity,
                        fillColor = ContextCompat.getColor(activity, R.color.bg_alias_chip),
                        strokeColor = ContextCompat.getColor(activity, R.color.border_alias_chip),
                        rippleColor = ContextCompat.getColor(activity, R.color.ripple_alias_chip),
                        cornerRadiusDp = 8f
                    )
                    setPadding((12 * dp).toInt(), (8 * dp).toInt(), (12 * dp).toInt(), (8 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        UiFormatHelper.copySessionAlias(activity, initialAlias)
                    }
                }
                copyRow.addView(
                    btnCopyAlias,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        marginEnd = (8 * dp).toInt()
                    }
                )
            }
            if (shortCode.isNotEmpty()) {
                val btnCopyShort = TextView(activity).apply {
                    text = "复制短码 $shortCode"
                    textSize = 12f
                    typeface = Typeface.MONOSPACE
                    setTypeface(typeface, Typeface.BOLD)
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                    background = FedUiHelper.buildPillRippleDrawable(
                        context = activity,
                        fillColor = ContextCompat.getColor(activity, R.color.bg_input),
                        strokeColor = ContextCompat.getColor(activity, R.color.border_subtle),
                        rippleColor = ContextCompat.getColor(activity, R.color.ripple_alias_chip),
                        cornerRadiusDp = 8f
                    )
                    setPadding((12 * dp).toInt(), (8 * dp).toInt(), (12 * dp).toInt(), (8 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        UiFormatHelper.copySessionCode(activity, cleanConvId)
                    }
                }
                copyRow.addView(btnCopyShort)
            }
            scrollContent.addView(copyRow)
        }

        // ── Section 1: Session Alias ─────────────────────────────────────────────
        val aliasLabelRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (2 * dp).toInt(), 0, (6 * dp).toInt())
        }
        aliasLabelRow.addView(
            TextView(activity).apply {
                text = "会话别名（短代号，用于 @ 提及）"
                textSize = 13f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            },
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        val tvAliasCount = TextView(activity).apply {
            text = "${initialAlias.codePointCount(0, initialAlias.length)}/$MAX_ALIAS_CHARS"
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
        }
        aliasLabelRow.addView(tvAliasCount)
        scrollContent.addView(aliasLabelRow)

        val aliasInputRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val aliasInputBg = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 10f * dp
            setColor(ContextCompat.getColor(activity, R.color.bg_surface))
            setStroke((1.5f * dp).toInt().coerceAtLeast(1), ContextCompat.getColor(activity, R.color.accent_blue))
        }
        val etAlias = EditText(activity).apply {
            hint = "如 安卓端 / 服务端 / 话事人"
            setText(initialAlias)
            setSelection(text.length)
            isSingleLine = true
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
            filters = arrayOf(InputFilter.LengthFilter(20))
            textSize = 14f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            setHintTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            background = aliasInputBg
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
        }
        aliasInputRow.addView(
            etAlias,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )

        val tvAliasPreview = TextView(activity).apply {
            textSize = 12f
            includeFontPadding = false
            maxLines = 1
            maxWidth = (104 * dp).toInt()
            ellipsize = TextUtils.TruncateAt.END
            setPadding((9 * dp).toInt(), (5 * dp).toInt(), (9 * dp).toInt(), (5 * dp).toInt())
            visibility = View.GONE
        }
        aliasInputRow.addView(
            tvAliasPreview,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginStart = (6 * dp).toInt()
            }
        )

        val btnClearAlias = TextView(activity).apply {
            text = "清空"
            textSize = 12.5f
            gravity = Gravity.CENTER
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 8f * dp
                setColor(ContextCompat.getColor(activity, R.color.bg_input))
                setStroke((1f * dp).toInt().coerceAtLeast(1), ContextCompat.getColor(activity, R.color.border_subtle))
            }
            setPadding((10 * dp).toInt(), (7 * dp).toInt(), (10 * dp).toInt(), (7 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        aliasInputRow.addView(
            btnClearAlias,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginStart = (6 * dp).toInt()
            }
        )
        scrollContent.addView(aliasInputRow)

        val defaultAliasHint = buildString {
            append("1～16 字，支持中英文/数字/_/-，全局唯一")
            if (shortCode.isNotEmpty()) append("，保留 $shortCode 短码")
            append("，/clear 自动延续")
        }
        val tvAliasHint = TextView(activity).apply {
            text = defaultAliasHint
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            setPadding((2 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt(), 0)
        }
        scrollContent.addView(tvAliasHint)

        // Inline 409 Active-Conflict Warning Card (amber)
        val conflictCard = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 10f * dp
                setColor(Color.parseColor(if (night) "#2A2010" else "#FFFBEB"))
                setStroke(
                    (1f * dp).toInt().coerceAtLeast(1),
                    Color.parseColor(if (night) "#B45309" else "#F59E0B")
                )
            }
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            visibility = View.GONE
        }
        val tvConflictMsg = TextView(activity).apply {
            textSize = 12.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(Color.parseColor(if (night) "#FCD34D" else "#B45309"))
        }
        conflictCard.addView(tvConflictMsg)

        val tvConflictSub = TextView(activity).apply {
            textSize = 11.5f
            setTextColor(Color.parseColor(if (night) "#FDE68A" else "#92400E"))
            setPadding(0, (3 * dp).toInt(), 0, 0)
            visibility = View.GONE
        }
        conflictCard.addView(tvConflictSub)

        val btnTransfer = TextView(activity).apply {
            text = "迁移到当前会话"
            textSize = 12.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(Color.parseColor(if (night) "#FCD34D" else "#B45309"))
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 8f * dp
                setColor(Color.parseColor(if (night) "#3D2B10" else "#FFFFFF"))
                setStroke(
                    (1f * dp).toInt().coerceAtLeast(1),
                    Color.parseColor(if (night) "#D97706" else "#F59E0B")
                )
            }
            setPadding((12 * dp).toInt(), (6 * dp).toInt(), (12 * dp).toInt(), (6 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        conflictCard.addView(
            btnTransfer,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (8 * dp).toInt()
            }
        )
        scrollContent.addView(
            conflictCard,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (10 * dp).toInt()
            }
        )

        // ── Section 2: Session Title ─────────────────────────────────────────────
        val tvTitleLabel = TextView(activity).apply {
            text = "会话标题（任务描述）"
            textSize = 13f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            setPadding(0, (16 * dp).toInt(), 0, (6 * dp).toInt())
        }
        scrollContent.addView(tvTitleLabel)

        val etTitle = ThemeHelper.createStyledEditText(
            activity,
            if (canEditTitle) "输入自定义标题（留空恢复默认）" else "发送首条消息生成对话后可修改标题",
            if (canEditTitle) initialTitle else ""
        ).apply {
            isEnabled = canEditTitle
            alpha = if (canEditTitle) 1f else 0.55f
            if (canEditTitle) setSelection(text.length)
        }
        scrollContent.addView(etTitle)

        val titleQuickRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (8 * dp).toInt(), 0, 0)
        }
        val btnResetTitle = TextView(activity).apply {
            text = "恢复默认"
            textSize = 12.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 8f * dp
                setColor(ContextCompat.getColor(activity, R.color.bg_input))
                setStroke((1f * dp).toInt().coerceAtLeast(1), ContextCompat.getColor(activity, R.color.border_subtle))
            }
            setPadding((12 * dp).toInt(), (7 * dp).toInt(), (12 * dp).toInt(), (7 * dp).toInt())
            isEnabled = canEditTitle
            alpha = if (canEditTitle) 1f else 0.45f
            isClickable = canEditTitle
            isFocusable = canEditTitle
        }
        val btnAutoTitle = TextView(activity).apply {
            text = "✨ AI 总结"
            textSize = 12.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 8f * dp
                setColor(Color.parseColor(if (night) "#1A2942" else "#EFF6FF"))
                setStroke(
                    (1f * dp).toInt().coerceAtLeast(1),
                    if (night) Color.argb(128, 59, 130, 246) else Color.parseColor("#BFDBFE")
                )
            }
            setPadding((12 * dp).toInt(), (7 * dp).toInt(), (12 * dp).toInt(), (7 * dp).toInt())
            isEnabled = canEditTitle
            alpha = if (canEditTitle) 1f else 0.45f
            isClickable = canEditTitle
            isFocusable = canEditTitle
        }
        titleQuickRow.addView(btnResetTitle)
        titleQuickRow.addView(
            btnAutoTitle,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginStart = (8 * dp).toInt()
            }
        )
        scrollContent.addView(titleQuickRow)

        // ── Bottom Full-Width Primary Save Button ────────────────────────────────
        val btnSave = MaterialButton(activity).apply {
            text = "保存生效"
            textSize = 14.5f
            setTypeface(typeface, Typeface.BOLD)
            cornerRadius = (12 * dp).toInt()
            insetTop = 0
            insetBottom = 0
            minHeight = (46 * dp).toInt()
            backgroundTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.accent_blue))
            setTextColor(Color.WHITE)
        }
        root.addView(
            btnSave,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (14 * dp).toInt()
            }
        )

        fun setBusy(busy: Boolean, label: String = "保存生效") {
            btnSave.isEnabled = !busy
            btnSave.alpha = if (busy) 0.65f else 1f
            btnSave.text = if (busy) label else "保存生效"
            btnTransfer.isEnabled = !busy
            btnTransfer.alpha = if (busy) 0.55f else 1f
            btnClearAlias.isEnabled = !busy
            etAlias.isEnabled = !busy
            if (canEditTitle) {
                etTitle.isEnabled = !busy
                btnResetTitle.isEnabled = !busy
                btnAutoTitle.isEnabled = !busy
            }
        }

        fun hideConflictCard() {
            pendingConflict = null
            conflictCard.visibility = View.GONE
        }

        fun showConflictCard(aliasVal: String, conflict: SessionAliasConflict) {
            pendingConflict = conflict
            val ownerRef = conflict.ownerShortId.ifBlank {
                if (conflict.ownerPid > 0L) "PID ${conflict.ownerPid}" else "另一活跃会话"
            }
            tvConflictMsg.text = "⚠ 别名「$aliasVal」正被活跃会话 $ownerRef 占用"
            if (conflict.ownerTitle.isNotBlank()) {
                tvConflictSub.visibility = View.VISIBLE
                tvConflictSub.text = "占用会话：${conflict.ownerTitle}"
            } else {
                tvConflictSub.visibility = View.GONE
            }
            conflictCard.visibility = View.VISIBLE
        }

        fun updateAliasPreviewUi() {
            val raw = etAlias.text?.toString().orEmpty()
            val (cleaned, errMsg) = UiFormatHelper.validateSessionAliasLocal(raw)
            val cpLen = cleaned.codePointCount(0, cleaned.length)
            tvAliasCount.text = "$cpLen/$MAX_ALIAS_CHARS"
            if (errMsg != null) {
                tvAliasCount.setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                tvAliasHint.text = errMsg
                tvAliasHint.setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                tvAliasPreview.visibility = View.GONE
            } else {
                tvAliasCount.setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                tvAliasHint.text = defaultAliasHint
                tvAliasHint.setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                if (cleaned.isNotEmpty()) {
                    tvAliasPreview.visibility = View.VISIBLE
                    UiFormatHelper.applyAliasBadge(tvAliasPreview, cleaned)
                } else {
                    tvAliasPreview.visibility = View.GONE
                }
            }
            val canClear = raw.isNotEmpty() || initialAlias.isNotEmpty()
            btnClearAlias.alpha = if (canClear) 1f else 0.45f
        }

        etAlias.addTextChangedListener(object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                hideConflictCard()
                updateAliasPreviewUi()
            }
        })
        btnClearAlias.setOnClickListener {
            if (inFlight.get()) return@setOnClickListener
            hideConflictCard()
            etAlias.setText("")
            etAlias.requestFocus()
            updateAliasPreviewUi()
        }
        updateAliasPreviewUi()

        fun executeTitleQuickAction(mode: String, okToast: String) {
            if (!canEditTitle || !inFlight.compareAndSet(false, true)) return
            val reqTag = HostTag(reqHostId, reqEpoch)
            setBusy(true, if (mode == "auto") "AI 总结中…" else "恢复默认中…")
            activeJob = scope.launch {
                try {
                    val updatedTitle = withContext(Dispatchers.IO) {
                        app.api.updateConversationTitle(
                            conversationId = cleanConvId,
                            title = "",
                            mode = mode,
                            hostTag = reqTag
                        )
                    }
                    if (!isContextStillValid()) return@launch
                    val display = updatedTitle.trim()
                    if (display.isNotEmpty()) {
                        initialTitle = display
                        etTitle.setText(display)
                        etTitle.setSelection(display.length)
                        ChatSessionStore.syncSessionTitleAcrossCaches(
                            hostId = reqHostId,
                            conversationId = cleanConvId,
                            wtPid = wtPid,
                            title = display
                        )
                        onTitleChanged(display)
                    }
                    Toast.makeText(activity, okToast, Toast.LENGTH_SHORT).show()
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (t !is HostSwitchingException && isContextStillValid()) {
                        Toast.makeText(activity, "更新标题失败：${t.message ?: "网络异常"}", Toast.LENGTH_LONG).show()
                    }
                } finally {
                    inFlight.set(false)
                    if (isContextStillValid() && dialog.isShowing) {
                        setBusy(false)
                    }
                }
            }
        }

        btnResetTitle.setOnClickListener { executeTitleQuickAction("reset", "已恢复默认标题") }
        btnAutoTitle.setOnClickListener { executeTitleQuickAction("auto", "已按最新话题自动总结标题") }

        fun submitSave(forceTransfer: Boolean) {
            val rawAlias = etAlias.text?.toString().orEmpty()
            val (normalizedAlias, aliasErr) = UiFormatHelper.validateSessionAliasLocal(rawAlias)
            if (aliasErr != null) {
                updateAliasPreviewUi()
                etAlias.requestFocus()
                Toast.makeText(activity, aliasErr, Toast.LENGTH_SHORT).show()
                return
            }
            val newTitle = if (canEditTitle) etTitle.text?.toString()?.trim().orEmpty() else initialTitle
            val aliasChanged = forceTransfer || (normalizedAlias != initialAlias)
            val titleChanged = canEditTitle && (newTitle != initialTitle)
            if (!aliasChanged && !titleChanged) {
                dialog.dismiss()
                return
            }
            if (!inFlight.compareAndSet(false, true)) return
            val reqTag = HostTag(reqHostId, reqEpoch)
            val conflictBeforeTransfer = if (forceTransfer) pendingConflict else null
            setBusy(true, if (forceTransfer) "迁移中…" else "保存中…")

            activeJob = scope.launch {
                try {
                    var aliasTransferredFrom = ""
                    var savedAliasValue = initialAlias
                    var didUpdateAlias = false
                    var clearOwnerCid = ""
                    var clearOwnerPid = 0L

                    if (aliasChanged) {
                        val isClear = normalizedAlias.isEmpty()
                        val res = withContext(Dispatchers.IO) {
                            app.api.setSessionAlias(
                                conversationId = cleanConvId,
                                pid = wtPid,
                                alias = normalizedAlias,
                                clear = isClear,
                                forceTransfer = forceTransfer,
                                hostTag = reqTag
                            )
                        }
                        if (!isContextStillValid()) return@launch
                        if (!res.ok) {
                            val conflict = res.conflict
                            if (conflict != null) {
                                showConflictCard(normalizedAlias, conflict)
                                return@launch
                            }
                            Toast.makeText(
                                activity,
                                res.errorMessage.ifBlank { "保存别名失败" },
                                Toast.LENGTH_LONG
                            ).show()
                            return@launch
                        }
                        hideConflictCard()
                        savedAliasValue = res.alias
                        aliasTransferredFrom = res.transferredFrom
                        didUpdateAlias = true
                        initialAlias = savedAliasValue
                        if (conflictBeforeTransfer != null) {
                            clearOwnerCid = conflictBeforeTransfer.ownerConvId
                            clearOwnerPid = conflictBeforeTransfer.ownerPid
                        }
                        ChatSessionStore.syncSessionAliasAcrossCaches(
                            hostId = reqHostId,
                            conversationId = res.conversationId.ifBlank { cleanConvId },
                            wtPid = if (res.pid > 0L) res.pid else wtPid,
                            alias = savedAliasValue,
                            clearOwnerConvId = clearOwnerCid,
                            clearOwnerPid = clearOwnerPid
                        )
                        onAliasChanged(savedAliasValue, clearOwnerCid, clearOwnerPid)
                    }

                    var didUpdateTitle = false
                    if (titleChanged) {
                        val updatedTitle = withContext(Dispatchers.IO) {
                            if (newTitle.isEmpty()) {
                                app.api.updateConversationTitle(
                                    conversationId = cleanConvId,
                                    title = "",
                                    mode = "reset",
                                    hostTag = reqTag
                                )
                            } else {
                                app.api.updateConversationTitle(
                                    conversationId = cleanConvId,
                                    title = newTitle,
                                    mode = "",
                                    hostTag = reqTag
                                )
                            }
                        }
                        if (!isContextStillValid()) return@launch
                        val displayTitle = updatedTitle.trim().ifBlank { newTitle }
                        initialTitle = displayTitle
                        didUpdateTitle = true
                        ChatSessionStore.syncSessionTitleAcrossCaches(
                            hostId = reqHostId,
                            conversationId = cleanConvId,
                            wtPid = wtPid,
                            title = displayTitle
                        )
                        onTitleChanged(displayTitle)
                    }

                    val toastText = when {
                        didUpdateAlias && aliasTransferredFrom.isNotEmpty() ->
                            "已将 @$savedAliasValue 从 $aliasTransferredFrom 迁移到当前会话"
                        didUpdateAlias && didUpdateTitle ->
                            if (savedAliasValue.isNotEmpty()) "已更新别名 @$savedAliasValue 与标题" else "已清除别名并更新标题"
                        didUpdateAlias ->
                            if (savedAliasValue.isNotEmpty()) "已设置别名 @$savedAliasValue" else "已清除会话别名"
                        didUpdateTitle ->
                            if (newTitle.isEmpty()) "已恢复默认标题" else "会话标题已更新"
                        else -> "已保存"
                    }
                    Toast.makeText(activity, toastText, Toast.LENGTH_SHORT).show()
                    if (dialog.isShowing) {
                        runCatching { dialog.dismiss() }
                    }
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (t !is HostSwitchingException && isContextStillValid()) {
                        Toast.makeText(activity, "保存失败：${t.message ?: "网络异常"}", Toast.LENGTH_LONG).show()
                    }
                } finally {
                    inFlight.set(false)
                    if (isContextStillValid() && dialog.isShowing) {
                        setBusy(false)
                    }
                }
            }
        }

        btnSave.setOnClickListener { submitSave(forceTransfer = false) }
        btnTransfer.setOnClickListener { submitSave(forceTransfer = true) }

        val lifecycleOwner = activity as? LifecycleOwner
        var lifecycleObserver: DefaultLifecycleObserver? = null
        var hostListener: HostSwitchListener? = null

        fun cleanup() {
            if (!cleanedUp.compareAndSet(false, true)) return
            activeJob?.cancel()
            activeJob = null
            hostListener?.let { app.removeHostSwitchListener(it) }
            hostListener = null
            lifecycleObserver?.let { obs ->
                lifecycleOwner?.lifecycle?.removeObserver(obs)
            }
            lifecycleObserver = null
            onDismiss?.invoke()
        }

        hostListener = object : HostSwitchListener {
            override fun onHostSwitched(newHostId: String, newEpoch: Long) {
                activeJob?.cancel()
                mainHandler.post {
                    if (dialog.isShowing) {
                        runCatching { dialog.dismiss() }
                    } else {
                        cleanup()
                    }
                }
            }
        }
        app.addHostSwitchListener(hostListener!!)

        if (lifecycleOwner != null) {
            lifecycleObserver = object : DefaultLifecycleObserver {
                override fun onDestroy(owner: LifecycleOwner) {
                    activeJob?.cancel()
                    if (dialog.isShowing) {
                        runCatching { dialog.dismiss() }
                    } else {
                        cleanup()
                    }
                }
            }
            lifecycleOwner.lifecycle.addObserver(lifecycleObserver!!)
        }

        dialog.setOnDismissListener { cleanup() }
        dialog.setContentView(root)
        val shown = GlobalMoreSheetHelper.pushPageAndShow(
            activity = activity,
            routeKey = "session_alias",
            dialog = dialog,
            reopenSelf = {
                show(
                    activity = activity,
                    scope = scope,
                    conversationId = conversationId,
                    wtPid = wtPid,
                    currentTitle = initialTitle,
                    currentAlias = initialAlias,
                    focusAlias = false,
                    onAliasChanged = onAliasChanged,
                    onTitleChanged = onTitleChanged,
                    onDismiss = onDismiss
                )
            }
        )
        if (!shown) {
            cleanup()
            return null
        }

        if (focusAlias) {
            etAlias.post {
                if (dialog.isShowing && !activity.isFinishing && !activity.isDestroyed) {
                    etAlias.requestFocus()
                    etAlias.setSelection(etAlias.text?.length ?: 0)
                    val imm = activity.getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager
                    imm?.showSoftInput(etAlias, InputMethodManager.SHOW_IMPLICIT)
                }
            }
        }
        return dialog
    }
}
