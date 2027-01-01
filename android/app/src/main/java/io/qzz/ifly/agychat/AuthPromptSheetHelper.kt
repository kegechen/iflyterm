package io.qzz.ifly.agychat

import android.app.Activity
import android.content.ClipData
import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Context
import android.graphics.Typeface
import android.net.Uri
import android.os.Build
import android.os.PersistableBundle
import android.text.Editable
import android.text.InputType
import android.text.TextWatcher
import android.text.method.PasswordTransformationMethod
import android.view.ActionMode
import android.view.Gravity
import android.view.HapticFeedbackConstants
import android.view.Menu
import android.view.MenuItem
import android.view.View
import android.view.ViewGroup
import android.view.WindowManager
import android.view.inputmethod.EditorInfo
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import io.qzz.ifly.agychat.data.PendingAuthField
import io.qzz.ifly.agychat.data.PendingAuthPrompt
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.Arrays
import java.util.Locale
import java.util.WeakHashMap

/**
 * Ephemeral, secure mobile authentication bottom sheet for SSH / DevOps / Wrangler OAuth prompts.
 * Never persists passwords/codes, binds Activity Lifecycle & HostSwitchListener, applies FLAG_SECURE
 * to both Activity & Dialog windows while shown, disables keyboard personalized learning & autofill,
 * strips copy/cut/share actions while preserving paste, and wipes buffers immediately after use.
 */
object AuthPromptSheetHelper {

    private data class SecureWindowState(
        val hadFlagBefore: Boolean,
        var refCount: Int
    )

    private val secureWindowRefs = WeakHashMap<Activity, SecureWindowState>()

    fun showPromptSheet(
        activity: Activity,
        scope: CoroutineScope,
        prompt: PendingAuthPrompt,
        fallbackWtPid: Long,
        hostTag: HostTag,
        prefillCallbackUrl: String = "",
        onBrowserLaunched: (() -> Unit)? = null,
        onCompleted: (String) -> Unit,
        onCanceled: (() -> Unit)? = null,
        onExpired: (() -> Unit)? = null,
        onDismissed: (() -> Unit)? = null
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) {
            onDismissed?.invoke()
            return null
        }
        val effectiveWtPid = if (prompt.wtPid > 0L) prompt.wtPid else fallbackWtPid
        val allowZeroPidAskpass = prompt.kind == "askpass" && prompt.promptId.isNotBlank()
        if (effectiveWtPid <= 0L && !allowZeroPidAskpass) {
            onDismissed?.invoke()
            return null
        }
        if (prompt.kind == "oauth_handoff") {
            return showOAuthHandoffSheet(
                activity = activity,
                scope = scope,
                prompt = prompt,
                wtPid = effectiveWtPid,
                hostTag = hostTag,
                prefillCallbackUrl = prefillCallbackUrl,
                onBrowserLaunched = onBrowserLaunched,
                onCompleted = onCompleted,
                onExpired = onExpired,
                onDismissed = onDismissed
            )
        }
        return showCredentialFormSheet(
            activity = activity,
            scope = scope,
            prompt = prompt,
            wtPid = effectiveWtPid,
            manualMode = false,
            hostTag = hostTag,
            onCompleted = onCompleted,
            onCanceled = onCanceled,
            onExpired = onExpired,
            onDismissed = onDismissed
        )
    }

    fun showManualSecretSheet(
        activity: Activity,
        scope: CoroutineScope,
        wtPid: Long,
        hostTag: HostTag,
        onCompleted: (String) -> Unit,
        onDismissed: (() -> Unit)? = null
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed || wtPid <= 0L) {
            onDismissed?.invoke()
            return null
        }
        // Single-field manual secret input eliminates any blind multi-field timing risk.
        val fakePrompt = PendingAuthPrompt(
            promptId = "",
            wtPid = wtPid,
            kind = "pty_secret",
            title = "安全凭据输入",
            sourceHint = "单步安全直写当前终端（不进聊天记录、不保存密码）",
            fields = listOf(
                PendingAuthField(
                    key = "password",
                    label = "密码 / Token / 单行凭据",
                    kind = "password",
                    placeholder = "输入密码、口令或单行凭据",
                    required = true
                )
            ),
            echoState = "unknown"
        )
        return showCredentialFormSheet(
            activity = activity,
            scope = scope,
            prompt = fakePrompt,
            wtPid = wtPid,
            manualMode = true,
            hostTag = hostTag,
            onCompleted = onCompleted,
            onCanceled = null,
            onExpired = null,
            onDismissed = onDismissed
        )
    }

    /**
     * Validates an OAuth localhost callback URL against the exact (callbackPort, callbackPath)
     * extracted from the terminal's original OAuth prompt. Returns an error message or null if valid.
     */
    fun validateOAuthCallbackUrl(raw: String, prompt: PendingAuthPrompt): String? {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return "请先粘贴浏览器跳转后的 localhost 回调链接"
        if (trimmed.length > 8192) return "回调链接长度超出安全限制"
        if (trimmed.contains('\\') || trimmed.any { it.code <= 0x20 || it.code == 0x7F }) {
            return "回调链接包含非法字符"
        }
        val uri = runCatching { Uri.parse(trimmed) }.getOrNull() ?: return "回调链接格式无效"
        if (!"http".equals(uri.scheme, ignoreCase = true)) {
            return "回调链接必须为 http://localhost 协议"
        }
        if (!uri.userInfo.isNullOrEmpty() || uri.encodedAuthority?.contains('@') == true || !uri.fragment.isNullOrEmpty()) {
            return "回调链接不得包含认证信息或片段 (#)"
        }
        val host = uri.host?.lowercase(Locale.ROOT)?.trim('[', ']').orEmpty()
        if (host != "localhost" && host != "127.0.0.1" && host != "::1") {
            return "回调链接主机必须为 localhost / 127.0.0.1 / ::1"
        }
        if (prompt.callbackPort < 1024 || uri.port != prompt.callbackPort) {
            return "回调端口不匹配，应为 localhost:${prompt.callbackPort}"
        }
        val expectedPath = prompt.callbackPath.ifBlank { "/" }
        val encodedPath = uri.encodedPath.orEmpty().ifBlank { "/" }
        val decodedPath = uri.path.orEmpty().ifBlank { "/" }
        for (p in listOf(encodedPath, decodedPath)) {
            if (p.contains("..") || p.contains("//") || p.contains('\\') ||
                p.any { it.code < 0x20 || it.code == 0x7F }
            ) {
                return "回调路径包含非法字符"
            }
        }
        if (encodedPath != expectedPath) {
            return "回调路径不匹配，应为 $expectedPath"
        }
        return null
    }

    /**
     * Checks system clipboard once after returning from external browser for a matching
     * http://localhost:<callbackPort><callbackPath>?... OAuth callback URL.
     */
    fun extractMatchingOAuthCallbackFromClipboard(context: Context, prompt: PendingAuthPrompt): String? {
        if (prompt.kind != "oauth_handoff" || prompt.callbackPort < 1024) return null
        val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return null
        val clip = runCatching { cm.primaryClip }.getOrNull() ?: return null
        if (clip.itemCount <= 0) return null
        val raw = clip.getItemAt(0)?.coerceToText(context)?.toString()?.trim().orEmpty()
        if (raw.isEmpty()) return null
        return if (validateOAuthCallbackUrl(raw, prompt) == null) raw else null
    }

    private fun clearClipboardIfMatches(context: Context, expected: String) {
        val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return
        val clip = runCatching { cm.primaryClip }.getOrNull() ?: return
        if (clip.itemCount <= 0) return
        val cur = clip.getItemAt(0)?.coerceToText(context)?.toString()?.trim().orEmpty()
        if (cur == expected) {
            runCatching {
                if (Build.VERSION.SDK_INT >= 28) {
                    cm.clearPrimaryClip()
                } else {
                    cm.setPrimaryClip(ClipData.newPlainText("", ""))
                }
            }
        }
    }

    private fun parseSafeAuthorizeUri(rawUrl: String): Uri? {
        val trimmed = rawUrl.trim()
        if (trimmed.isEmpty() || trimmed.length > 8192) return null
        if (trimmed.contains('\\') || trimmed.any { it.code <= 0x20 || it.code == 0x7F }) return null
        val uri = runCatching { Uri.parse(trimmed) }.getOrNull() ?: return null
        if (!"https".equals(uri.scheme, ignoreCase = true)) return null
        if (!uri.userInfo.isNullOrEmpty() || uri.encodedAuthority?.contains('@') == true) return null
        val host = uri.host?.trim('[', ']').orEmpty()
        if (host.isBlank() || host.contains('\\') || host.contains('@')) return null
        return uri
    }

    private fun acquireSecureWindow(activity: Activity, sheet: BottomSheetDialog): () -> Unit {
        synchronized(secureWindowRefs) {
            val state = secureWindowRefs[activity]
            if (state == null) {
                val hadFlag = (activity.window.attributes.flags and WindowManager.LayoutParams.FLAG_SECURE) != 0
                secureWindowRefs[activity] = SecureWindowState(hadFlagBefore = hadFlag, refCount = 1)
                if (!hadFlag) {
                    activity.window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
                }
            } else {
                state.refCount += 1
                activity.window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
            }
        }
        sheet.window?.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        @Suppress("DEPRECATION")
        sheet.window?.setSoftInputMode(WindowManager.LayoutParams.SOFT_INPUT_ADJUST_RESIZE)
        var released = false
        return {
            if (!released) {
                released = true
                val shouldClear = synchronized(secureWindowRefs) {
                    val state = secureWindowRefs[activity]
                    if (state == null) {
                        false
                    } else {
                        state.refCount -= 1
                        if (state.refCount <= 0) {
                            secureWindowRefs.remove(activity)
                            !state.hadFlagBefore
                        } else {
                            false
                        }
                    }
                }
                if (shouldClear && !activity.isDestroyed) {
                    runCatching { activity.window.clearFlags(WindowManager.LayoutParams.FLAG_SECURE) }
                }
            }
        }
    }

    private fun bindAndShowSheet(
        activity: Activity,
        sheet: BottomSheetDialog,
        root: LinearLayout,
        onCleanup: () -> Unit
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) {
            onCleanup()
            return null
        }
        sheet.setContentView(root)
        val app = AgyChatApp.instance
        var cleaned = false
        lateinit var switchListener: HostSwitchListener
        val owner = activity as? LifecycleOwner
        var observer: DefaultLifecycleObserver? = null

        fun runCleanupOnce() {
            if (cleaned) return
            cleaned = true
            app.removeHostSwitchListener(switchListener)
            if (owner != null && observer != null) {
                owner.lifecycle.removeObserver(observer!!)
            }
            onCleanup()
        }

        switchListener = object : HostSwitchListener {
            override fun onHostSwitched(newHostId: String, newEpoch: Long) {
                if (sheet.isShowing) runCatching { sheet.dismiss() }
                runCleanupOnce()
            }
        }
        observer = owner?.let {
            object : DefaultLifecycleObserver {
                override fun onDestroy(owner: LifecycleOwner) {
                    if (sheet.isShowing) runCatching { sheet.dismiss() }
                    runCleanupOnce()
                }
            }
        }
        app.addHostSwitchListener(switchListener)
        if (owner != null && observer != null) {
            owner.lifecycle.addObserver(observer)
        }
        sheet.setOnDismissListener { runCleanupOnce() }
        val shown = runCatching {
            sheet.show()
            true
        }.getOrElse {
            runCleanupOnce()
            false
        }
        return if (shown) sheet else null
    }

    private fun wipeEditText(et: EditText?) {
        val ed = et?.text ?: return
        if (ed.isNotEmpty()) {
            val zeros = CharArray(ed.length) { ' ' }
            ed.replace(0, ed.length, String(zeros))
            ed.clear()
            Arrays.fill(zeros, '\u0000')
        }
    }

    private fun showCredentialFormSheet(
        activity: Activity,
        scope: CoroutineScope,
        prompt: PendingAuthPrompt,
        wtPid: Long,
        manualMode: Boolean,
        hostTag: HostTag,
        onCompleted: (String) -> Unit,
        onCanceled: (() -> Unit)?,
        onExpired: (() -> Unit)?,
        onDismissed: (() -> Unit)?
    ): BottomSheetDialog? {
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        val releaseSecure = acquireSecureWindow(activity, sheet)
        val dp = activity.resources.displayMetrics.density

        root.addView(TextView(activity).apply {
            text = "🔒 ${prompt.title}"
            textSize = 17f
            setTypeface(null, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
        })
        root.addView(TextView(activity).apply {
            text = "旁路直传 · 不进聊天记录、不进大模型、不保存明文"
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(activity, R.color.status_green))
            setPadding(0, (3 * dp).toInt(), 0, (8 * dp).toInt())
        })

        val effectiveFields = prompt.fields.ifEmpty {
            listOf(
                PendingAuthField(
                    key = "password",
                    label = "密码 / 口令",
                    kind = "password",
                    placeholder = "输入密码",
                    required = true
                )
            )
        }
        val hasSecretField = effectiveFields.any { it.kind == "password" || it.kind == "otp" }
        val needsUpfrontEchoConfirm = hasSecretField &&
            prompt.kind == "pty_secret" &&
            (manualMode || prompt.echoState != "disabled")

        if (needsUpfrontEchoConfirm) {
            val warnMsg = if (prompt.echoState == "enabled") {
                "⚠\uFE0E 检测到终端当前处于回显状态，提交密码可能明文显示在终端中，请务必确认终端正处于密码输入状态。"
            } else {
                "⚠\uFE0E 当前无法确认终端是否已关闭密码回显（如 Windows 终端环境或手动输入），提交前需二次确认。"
            }
            root.addView(TextView(activity).apply {
                text = warnMsg
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.status_amber))
                setBackgroundResource(R.drawable.bg_code_card)
                setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                layoutParams = LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = (8 * dp).toInt() }
            })
        }

        if (prompt.sourceHint.isNotBlank()) {
            root.addView(TextView(activity).apply {
                text = prompt.sourceHint
                textSize = 12f
                typeface = Typeface.MONOSPACE
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setBackgroundResource(R.drawable.bg_code_card)
                setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                layoutParams = LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = (10 * dp).toInt() }
            })
        }

        val maxBodyH = (activity.resources.displayMetrics.heightPixels * 0.48f).toInt()
        val scroll = MaxHeightScrollView(activity, maxBodyH).apply {
            isVerticalScrollBarEnabled = true
            layoutParams = LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            )
        }
        val tableContainer = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }
        val fieldInputs = LinkedHashMap<PendingAuthField, EditText>()

        for (field in effectiveFields) {
            val rowCard = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                setBackgroundResource(R.drawable.bg_code_card)
                setPadding((12 * dp).toInt(), (8 * dp).toInt(), (12 * dp).toInt(), (8 * dp).toInt())
                layoutParams = LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = (8 * dp).toInt() }
            }
            val headerRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            headerRow.addView(TextView(activity).apply {
                text = field.label + if (field.required) " *" else ""
                textSize = 12.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            })

            val isSecret = field.kind == "password"
            val input = createSecureInput(activity, field, isSecret, dp)
            if (isSecret) {
                var showing = false
                val toggle = TextView(activity).apply {
                    text = "显示"
                    textSize = 12f
                    setTextColor(ContextCompat.getColor(activity, R.color.accent_blue))
                    setPadding((8 * dp).toInt(), (2 * dp).toInt(), 0, (2 * dp).toInt())
                    setOnClickListener {
                        showing = !showing
                        val sel = input.selectionEnd.coerceAtLeast(0)
                        input.transformationMethod = if (showing) null else PasswordTransformationMethod.getInstance()
                        input.setSelection(sel.coerceAtMost(input.text?.length ?: 0))
                        text = if (showing) "隐藏" else "显示"
                    }
                }
                headerRow.addView(toggle)
            }
            rowCard.addView(headerRow)
            rowCard.addView(input)
            tableContainer.addView(rowCard)
            fieldInputs[field] = input
        }
        scroll.addView(tableContainer)
        root.addView(scroll)

        val tvInlineError = TextView(activity).apply {
            textSize = 12f
            setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
            setPadding((2 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt(), 0)
            visibility = View.GONE
        }
        fun showInlineError(msg: String) {
            tvInlineError.text = msg
            tvInlineError.visibility = View.VISIBLE
        }
        fun clearInlineError() {
            if (tvInlineError.visibility != View.GONE) {
                tvInlineError.text = ""
                tvInlineError.visibility = View.GONE
            }
        }
        for (et in fieldInputs.values) {
            et.addTextChangedListener(object : TextWatcher {
                override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
                override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
                override fun afterTextChanged(s: Editable?) {
                    clearInlineError()
                }
            })
        }
        root.addView(
            tvInlineError,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        val btnRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.END
            layoutParams = LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = (8 * dp).toInt() }
        }

        val btnCancel = MaterialButton(activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
            text = "取消"
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (8 * dp).toInt()
            }
        }
        val btnSubmit = MaterialButton(activity).apply {
            text = "安全提交"
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.4f)
        }
        btnRow.addView(btnCancel)
        btnRow.addView(btnSubmit)
        root.addView(btnRow)

        var submitting = false
        var cancelClicked = false
        var activeConfirmDialog: BottomSheetDialog? = null
        fun dismissConfirmDialog() {
            val dlg = activeConfirmDialog
            activeConfirmDialog = null
            if (dlg != null && dlg.isShowing) {
                runCatching { dlg.dismiss() }
            }
        }
        fun wipeInputs() {
            for (et in fieldInputs.values) {
                wipeEditText(et)
            }
        }

        fun showEchoConfirmDialog(onConfirmed: () -> Unit) {
            if (!sheet.isShowing || activity.isFinishing || activity.isDestroyed) return
            dismissConfirmDialog()
            val confirmDialog = ThemeHelper.showConfirmSheet(
                context = activity,
                title = "确认发送安全凭据？",
                message = "无法确认终端已关闭密码回显（例如 Windows 终端环境、尚未弹出密码提示或已退回普通 Shell）。继续提交可能导致内容在终端可见或进入命令历史，是否仍要发送？",
                positiveText = "确认发送",
                negativeText = "取消",
                isDangerous = true,
                secure = true,
                onPositive = {
                    activeConfirmDialog = null
                    onConfirmed()
                },
                onNegative = { activeConfirmDialog = null },
                onCancel = { activeConfirmDialog = null }
            )
            activeConfirmDialog = confirmDialog
        }

        fun doSubmit(confirmEchoOn: Boolean) {
            if (submitting || !sheet.isShowing) return
            val collectedChars = LinkedHashMap<String, CharArray>()
            for ((f, et) in fieldInputs) {
                val ed = et.text
                val len = ed?.length ?: 0
                val chars = CharArray(len)
                if (ed != null && len > 0) {
                    ed.getChars(0, len, chars, 0)
                }
                val hasValue = chars.any { !it.isWhitespace() }
                if (f.required && !hasValue) {
                    Arrays.fill(chars, '\u0000')
                    for (c in collectedChars.values) Arrays.fill(c, '\u0000')
                    showInlineError("请填写「${f.label}」")
                    et.requestFocus()
                    return
                }
                if (hasValue) {
                    collectedChars[f.key] = chars
                } else {
                    Arrays.fill(chars, '\u0000')
                }
            }
            if (collectedChars.isEmpty()) {
                showInlineError("请输入凭据内容")
                fieldInputs.values.firstOrNull()?.requestFocus()
                return
            }
            clearInlineError()

            if (!confirmEchoOn && needsUpfrontEchoConfirm) {
                for (c in collectedChars.values) Arrays.fill(c, '\u0000')
                showEchoConfirmDialog { doSubmit(confirmEchoOn = true) }
                return
            }

            submitting = true
            sheet.setCancelable(false)
            sheet.setCanceledOnTouchOutside(false)
            btnSubmit.isEnabled = false
            btnCancel.isEnabled = false
            btnSubmit.text = "提交中…"

            val values = LinkedHashMap<String, String>(collectedChars.size)
            for ((k, chars) in collectedChars) {
                values[k] = String(chars)
                Arrays.fill(chars, '\u0000')
            }

            scope.launch {
                try {
                    val res = withContext(Dispatchers.IO) {
                        AgyChatApp.instance.api.submitAuthPrompt(
                            promptId = prompt.promptId,
                            wtPid = wtPid,
                            manualMode = manualMode,
                            confirmEchoOn = confirmEchoOn,
                            values = values,
                            hostTag = hostTag
                        )
                    }
                    values.clear()
                    if (activity.isFinishing || activity.isDestroyed || !sheet.isShowing) return@launch
                    sheet.setCancelable(true)
                    sheet.setCanceledOnTouchOutside(true)
                    if (res.ok) {
                        wipeInputs()
                        root.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
                        sheet.dismiss()
                        onCompleted("🔒 已安全提交认证凭据（未保存明文）")
                    } else if (res.httpCode == 409 && res.code == "echo_confirm_required") {
                        submitting = false
                        btnSubmit.isEnabled = true
                        btnCancel.isEnabled = true
                        btnSubmit.text = "安全提交"
                        showEchoConfirmDialog { doSubmit(confirmEchoOn = true) }
                    } else if (res.code == "expired" || res.httpCode == 410) {
                        wipeInputs()
                        sheet.dismiss()
                        onExpired?.invoke()
                        Toast.makeText(activity, "认证提示已过期或已完成", Toast.LENGTH_LONG).show()
                    } else {
                        submitting = false
                        btnSubmit.isEnabled = true
                        btnCancel.isEnabled = true
                        btnSubmit.text = "安全提交"
                        Toast.makeText(activity, "提交失败：${res.error}", Toast.LENGTH_LONG).show()
                    }
                } catch (ce: CancellationException) {
                    values.clear()
                    throw ce
                } catch (_: Throwable) {
                    values.clear()
                    if (!activity.isFinishing && !activity.isDestroyed && sheet.isShowing) {
                        submitting = false
                        sheet.setCancelable(true)
                        sheet.setCanceledOnTouchOutside(true)
                        btnSubmit.isEnabled = true
                        btnCancel.isEnabled = true
                        btnSubmit.text = "安全提交"
                        Toast.makeText(activity, "网络异常，安全凭据未发送", Toast.LENGTH_SHORT).show()
                    }
                }
            }
        }

        btnSubmit.setOnClickListener { doSubmit(confirmEchoOn = false) }
        btnCancel.setOnClickListener {
            if (submitting || cancelClicked) return@setOnClickListener
            cancelClicked = true
            btnCancel.isEnabled = false
            wipeInputs()
            if (!manualMode && prompt.promptId.isNotBlank()) {
                onCanceled?.invoke()
                scope.launch(Dispatchers.IO) {
                    runCatching {
                        AgyChatApp.instance.api.cancelAuthPrompt(
                            promptId = prompt.promptId,
                            wtPid = wtPid,
                            sendCtrlC = false,
                            hostTag = hostTag
                        )
                    }
                }
            }
            sheet.dismiss()
        }

        val shown = bindAndShowSheet(activity, sheet, root) {
            dismissConfirmDialog()
            wipeInputs()
            releaseSecure()
            onDismissed?.invoke()
        }
        if (shown != null) {
            fieldInputs.values.firstOrNull()?.requestFocus()
        }
        return shown
    }

    private fun showOAuthHandoffSheet(
        activity: Activity,
        scope: CoroutineScope,
        prompt: PendingAuthPrompt,
        wtPid: Long,
        hostTag: HostTag,
        prefillCallbackUrl: String,
        onBrowserLaunched: (() -> Unit)?,
        onCompleted: (String) -> Unit,
        onExpired: (() -> Unit)?,
        onDismissed: (() -> Unit)?
    ): BottomSheetDialog? {
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        val releaseSecure = acquireSecureWindow(activity, sheet)
        val dp = activity.resources.displayMetrics.density

        root.addView(TextView(activity).apply {
            text = "🌐 ${prompt.title}"
            textSize = 17f
            setTypeface(null, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
        })

        val safeAuthUri = parseSafeAuthorizeUri(prompt.authorizeUrl)
        if (safeAuthUri != null && !safeAuthUri.host.isNullOrBlank()) {
            root.addView(TextView(activity).apply {
                text = "目标授权域名：${safeAuthUri.host}"
                textSize = 12f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.accent_blue))
                setPadding(0, (4 * dp).toInt(), 0, (2 * dp).toInt())
            })
        }
        if (prompt.sourceHint.isNotBlank()) {
            root.addView(TextView(activity).apply {
                text = prompt.sourceHint
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setPadding(0, (2 * dp).toInt(), 0, (10 * dp).toInt())
            })
        }

        val maxBodyH = (activity.resources.displayMetrics.heightPixels * 0.50f).toInt()
        val scroll = MaxHeightScrollView(activity, maxBodyH).apply {
            isVerticalScrollBarEnabled = true
            layoutParams = LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            )
        }
        val bodyContainer = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }

        if (prompt.deviceCode.isNotBlank()) {
            val codeBox = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setBackgroundResource(R.drawable.bg_code_card)
                setPadding((14 * dp).toInt(), (12 * dp).toInt(), (14 * dp).toInt(), (12 * dp).toInt())
                layoutParams = LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = (10 * dp).toInt() }
            }
            codeBox.addView(TextView(activity).apply {
                text = prompt.deviceCode
                textSize = 20f
                typeface = Typeface.MONOSPACE
                setTypeface(Typeface.MONOSPACE, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.accent_blue))
                layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            })
            codeBox.addView(MaterialButton(activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
                text = "复制设备码"
                setOnClickListener {
                    val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                    val clip = ClipData.newPlainText("device_code", prompt.deviceCode)
                    if (Build.VERSION.SDK_INT >= 33) {
                        clip.description.extras = PersistableBundle().apply {
                            putBoolean(ClipDescription.EXTRA_IS_SENSITIVE, true)
                        }
                    }
                    cm.setPrimaryClip(clip)
                    Toast.makeText(activity, "已复制设备码到剪贴板", Toast.LENGTH_SHORT).show()
                }
            })
            bodyContainer.addView(codeBox)
        }

        var browserClicked = false
        if (safeAuthUri != null) {
            bodyContainer.addView(MaterialButton(activity).apply {
                text = if (prompt.callbackPort >= 1024) "1. 在手机浏览器打开授权页" else "在手机浏览器打开授权页"
                layoutParams = LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = (10 * dp).toInt() }
                setOnClickListener {
                    if (browserClicked) return@setOnClickListener
                    browserClicked = true
                    isEnabled = false
                    onBrowserLaunched?.invoke()
                    // Dismiss first so authSheetOpen resets before leaving the app and onResume()
                    // can immediately auto-detect & prefill the localhost callback URL from clipboard.
                    runCatching { sheet.dismiss() }
                    GlobalMoreSheetHelper.openExternalUrl(activity, safeAuthUri.toString())
                }
            })
        }

        var callbackInput: EditText? = null
        var submitting = false
        if (prompt.callbackPort >= 1024) {
            bodyContainer.addView(TextView(activity).apply {
                text = "2. 授权后浏览器会跳到 localhost:${prompt.callbackPort}（手机显示无法访问属正常），复制地址栏完整链接粘贴到下方，由电脑本机完成回调："
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setPadding(0, 0, 0, (6 * dp).toInt())
            })
            val cbField = PendingAuthField(
                key = "callback_url",
                label = "回调地址",
                kind = "password",
                placeholder = "http://localhost:${prompt.callbackPort}${prompt.callbackPath.ifBlank { "/" }}?code=..."
            )
            val inputRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setBackgroundResource(R.drawable.bg_code_card)
                setPadding((10 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt())
                layoutParams = LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = (10 * dp).toInt() }
            }
            val input = createSecureInput(activity, cbField, isSecret = true, dp = dp).apply {
                layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
                if (prefillCallbackUrl.isNotBlank()) {
                    setText(prefillCallbackUrl)
                    setSelection(prefillCallbackUrl.length)
                }
            }
            val btnPaste = MaterialButton(activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
                text = "粘贴"
                textSize = 12f
                insetTop = 0
                insetBottom = 0
                minHeight = (34 * dp).toInt()
                minWidth = 0
                setPadding((10 * dp).toInt(), 0, (10 * dp).toInt(), 0)
                setOnClickListener {
                    val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                    val raw = runCatching { cm?.primaryClip?.getItemAt(0)?.coerceToText(activity)?.toString()?.trim() }
                        .getOrNull().orEmpty()
                    if (raw.isEmpty()) {
                        Toast.makeText(activity, "剪贴板为空", Toast.LENGTH_SHORT).show()
                        return@setOnClickListener
                    }
                    input.setText(raw)
                    input.setSelection(raw.length)
                }
            }
            inputRow.addView(input)
            inputRow.addView(btnPaste)
            callbackInput = input
            bodyContainer.addView(inputRow)

            val btnForward = MaterialButton(activity).apply {
                text = "转发回调完成电脑登录"
                layoutParams = LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = (6 * dp).toInt() }
            }
            btnForward.setOnClickListener {
                if (submitting || !sheet.isShowing) return@setOnClickListener
                val rawUrl = input.text?.toString()?.trim().orEmpty()
                val validationErr = validateOAuthCallbackUrl(rawUrl, prompt)
                if (validationErr != null) {
                    Toast.makeText(activity, validationErr, Toast.LENGTH_LONG).show()
                    return@setOnClickListener
                }
                submitting = true
                sheet.setCancelable(false)
                sheet.setCanceledOnTouchOutside(false)
                btnForward.isEnabled = false
                btnForward.text = "正在转发到电脑本机…"
                scope.launch {
                    try {
                        val res = withContext(Dispatchers.IO) {
                            AgyChatApp.instance.api.forwardOAuthCallback(
                                promptId = prompt.promptId,
                                wtPid = wtPid,
                                callbackUrl = rawUrl,
                                hostTag = hostTag
                            )
                        }
                        if (activity.isFinishing || activity.isDestroyed || !sheet.isShowing) return@launch
                        sheet.setCancelable(true)
                        sheet.setCanceledOnTouchOutside(true)
                        if (res.ok) {
                            wipeEditText(input)
                            clearClipboardIfMatches(activity, rawUrl)
                            sheet.dismiss()
                            onCompleted("🔒 ${res.message.ifBlank { "已完成远程 OAuth 登录" }}")
                        } else if (res.code == "expired" || res.httpStatus == 410) {
                            wipeEditText(input)
                            sheet.dismiss()
                            onExpired?.invoke()
                            Toast.makeText(activity, res.error.ifBlank { "授权提示已过期或已完成" }, Toast.LENGTH_LONG).show()
                        } else {
                            submitting = false
                            btnForward.isEnabled = true
                            btnForward.text = "转发回调完成电脑登录"
                            Toast.makeText(activity, "转发失败：${res.error}", Toast.LENGTH_LONG).show()
                        }
                    } catch (ce: CancellationException) {
                        throw ce
                    } catch (_: Throwable) {
                        if (!activity.isFinishing && !activity.isDestroyed && sheet.isShowing) {
                            submitting = false
                            sheet.setCancelable(true)
                            sheet.setCanceledOnTouchOutside(true)
                            btnForward.isEnabled = true
                            btnForward.text = "转发回调完成电脑登录"
                            Toast.makeText(activity, "网络异常，未能转发 OAuth 回调", Toast.LENGTH_SHORT).show()
                        }
                    }
                }
            }
            bodyContainer.addView(btnForward)
        }

        scroll.addView(bodyContainer)
        root.addView(scroll)

        root.addView(MaterialButton(activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
            text = "关闭"
            layoutParams = LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = (4 * dp).toInt() }
            setOnClickListener {
                if (!submitting) sheet.dismiss()
            }
        })

        return bindAndShowSheet(activity, sheet, root) {
            wipeEditText(callbackInput)
            releaseSecure()
            onDismissed?.invoke()
        }
    }

    /**
     * Strips copy/cut/share actions even when password visibility is toggled on, while preserving
     * paste so password managers and OAuth callback links remain usable.
     */
    private fun createPasteOnlyActionModeCallback(): ActionMode.Callback {
        return object : ActionMode.Callback {
            private fun filterMenu(menu: Menu?) {
                menu ?: return
                menu.removeItem(android.R.id.copy)
                menu.removeItem(android.R.id.cut)
                menu.removeItem(android.R.id.shareText)
                menu.removeItem(android.R.id.copyUrl)
            }

            override fun onCreateActionMode(mode: ActionMode?, menu: Menu?): Boolean {
                filterMenu(menu)
                return true
            }

            override fun onPrepareActionMode(mode: ActionMode?, menu: Menu?): Boolean {
                filterMenu(menu)
                return false
            }

            override fun onActionItemClicked(mode: ActionMode?, item: MenuItem?): Boolean {
                return when (item?.itemId) {
                    android.R.id.copy, android.R.id.cut, android.R.id.shareText, android.R.id.copyUrl -> true
                    else -> false
                }
            }

            override fun onDestroyActionMode(mode: ActionMode?) = Unit
        }
    }

    private fun createSecureInput(
        context: Context,
        field: PendingAuthField,
        isSecret: Boolean,
        dp: Float
    ): EditText {
        return EditText(context).apply {
            background = null
            hint = field.placeholder
            textSize = 14.5f
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
            setHintTextColor(ContextCompat.getColor(context, R.color.text_muted))
            isSingleLine = true
            setPadding(0, (6 * dp).toInt(), 0, (4 * dp).toInt())
            imeOptions = EditorInfo.IME_FLAG_NO_PERSONALIZED_LEARNING or EditorInfo.IME_ACTION_DONE
            if (Build.VERSION.SDK_INT >= 26) {
                importantForAutofill = View.IMPORTANT_FOR_AUTOFILL_NO
            }
            inputType = when {
                isSecret -> InputType.TYPE_CLASS_TEXT or
                    InputType.TYPE_TEXT_VARIATION_PASSWORD or
                    InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
                field.kind == "otp" -> InputType.TYPE_CLASS_TEXT or
                    InputType.TYPE_TEXT_VARIATION_VISIBLE_PASSWORD or
                    InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
                else -> InputType.TYPE_CLASS_TEXT or
                    InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
            }
            if (isSecret) {
                transformationMethod = PasswordTransformationMethod.getInstance()
                val cb = createPasteOnlyActionModeCallback()
                customSelectionActionModeCallback = cb
                if (Build.VERSION.SDK_INT >= 23) {
                    customInsertionActionModeCallback = cb
                }
            } else if (field.value.isNotBlank()) {
                setText(field.value)
                setSelection(field.value.length)
            }
        }
    }
}
