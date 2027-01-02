package io.qzz.ifly.agychat

import android.annotation.SuppressLint
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.graphics.Color
import android.graphics.Rect
import android.graphics.Typeface
import android.graphics.drawable.InsetDrawable
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.util.Base64
import android.view.Gravity
import android.view.HapticFeedbackConstants
import android.view.View
import android.view.ViewGroup
import android.view.ViewTreeObserver
import android.webkit.CookieManager
import android.webkit.JavascriptInterface
import android.webkit.JsResult
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebSettings
import android.webkit.WebStorage
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsAnimationCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import com.google.android.material.bottomsheet.BottomSheetDialog
import io.qzz.ifly.agychat.data.PendingAuthPrompt
import io.qzz.ifly.agychat.databinding.ActivityTerminalBinding
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * Pure-JVM sticky modifier state machine (`Ctrl` / `Alt`) for touch terminal auxiliary keyboards.
 * - Single tap: OFF -> ARMED (applies to next input then auto-releases)
 * - Double tap within [DOUBLE_TAP_LOCK_WINDOW_MS]: ARMED -> LOCKED (stays latched until tapped again)
 * - Tap while LOCKED (or slow tap while ARMED): -> OFF
 */
class TerminalStickyModifierState(
    private val doubleTapWindowMs: Long = DOUBLE_TAP_LOCK_WINDOW_MS
) {
    companion object {
        const val DOUBLE_TAP_LOCK_WINDOW_MS = 400L
    }

    enum class Mode(val wireName: String, val wireLevel: Int) {
        OFF("off", 0),
        ARMED("armed", 1),
        LOCKED("locked", 2)
    }

    data class ApplyResult(
        val output: String,
        val releasedArmed: Boolean
    )

    var ctrl: Mode = Mode.OFF
        private set
    var alt: Mode = Mode.OFF
        private set

    private var lastCtrlTapMs: Long = 0L
    private var lastAltTapMs: Long = 0L

    fun tapCtrl(nowMs: Long = System.currentTimeMillis()): Mode {
        ctrl = nextModeOnTap(ctrl, lastCtrlTapMs, nowMs)
        lastCtrlTapMs = nowMs
        return ctrl
    }

    fun tapAlt(nowMs: Long = System.currentTimeMillis()): Mode {
        alt = nextModeOnTap(alt, lastAltTapMs, nowMs)
        lastAltTapMs = nowMs
        return alt
    }

    fun hasAnyActive(): Boolean = ctrl != Mode.OFF || alt != Mode.OFF

    fun consumeArmedAfterExternalInput(): Boolean {
        var changed = false
        if (ctrl == Mode.ARMED) {
            ctrl = Mode.OFF
            changed = true
        }
        if (alt == Mode.ARMED) {
            alt = Mode.OFF
            changed = true
        }
        return changed
    }

    fun reset() {
        ctrl = Mode.OFF
        alt = Mode.OFF
        lastCtrlTapMs = 0L
        lastAltTapMs = 0L
    }

    fun applyToInput(rawSeq: String): ApplyResult {
        if (rawSeq.isEmpty() || !hasAnyActive()) {
            return ApplyResult(rawSeq, releasedArmed = false)
        }
        val csiModified = applyModifiersToCsiSequence(rawSeq)
        val out = if (csiModified != null) {
            csiModified
        } else {
            var transformed = rawSeq
            if (ctrl != Mode.OFF && transformed.length == 1) {
                val mapped = applyCtrlToChar(transformed[0])
                if (mapped != null) {
                    transformed = mapped
                }
            }
            if (alt != Mode.OFF && transformed.isNotEmpty() && !transformed.startsWith("\u001b")) {
                transformed = "\u001b$transformed"
            }
            transformed
        }
        val released = consumeArmedAfterExternalInput()
        return ApplyResult(out, releasedArmed = released)
    }

    /**
     * Synthesizes standard xterm CSI modifier sequences when Ctrl/Alt are active on navigation keys:
     * - Arrow / Home / End (`\u001b[A/B/C/D/H/F`) -> `\u001b[1;<mod><final>`
     * - PageUp / PageDown (`\u001b[5~`, `\u001b[6~`, or `\u001b[<n>~`) -> `\u001b[<n>;<mod>~`
     * where `<mod> = 1 + (Alt ? 2 : 0) + (Ctrl ? 4 : 0)` (Alt=3, Ctrl=5, Ctrl+Alt=7).
     */
    private fun applyModifiersToCsiSequence(rawSeq: String): String? {
        if (!rawSeq.startsWith("\u001b[") || rawSeq.length < 3) return null
        val mod = 1 + (if (alt != Mode.OFF) 2 else 0) + (if (ctrl != Mode.OFF) 4 else 0)
        if (mod <= 1) return null
        if (rawSeq.length == 3) {
            val ch = rawSeq[2]
            if (ch == 'A' || ch == 'B' || ch == 'C' || ch == 'D' || ch == 'H' || ch == 'F') {
                return "\u001b[1;${mod}$ch"
            }
        }
        if (rawSeq.endsWith("~")) {
            val body = rawSeq.substring(2, rawSeq.length - 1)
            if (body.isNotEmpty() && body.all { it in '0'..'9' }) {
                return "\u001b[${body};${mod}~"
            }
        }
        return null
    }

    private fun nextModeOnTap(current: Mode, lastTapMs: Long, nowMs: Long): Mode {
        return when (current) {
            Mode.OFF -> Mode.ARMED
            Mode.ARMED -> if (lastTapMs > 0L && (nowMs - lastTapMs) in 0L..doubleTapWindowMs) {
                Mode.LOCKED
            } else {
                Mode.OFF
            }
            Mode.LOCKED -> Mode.OFF
        }
    }

    private fun applyCtrlToChar(ch: Char): String? = when (ch) {
        in 'a'..'z' -> (ch.code - 'a'.code + 1).toChar().toString()
        in 'A'..'Z' -> (ch.code - 'A'.code + 1).toChar().toString()
        '@', ' ' -> "\u0000"
        '[' -> "\u001b"
        '\\' -> "\u001c"
        ']' -> "\u001d"
        '^' -> "\u001e"
        '_' -> "\u001f"
        '?' -> "\u007f"
        else -> null
    }
}

/**
 * In-app raw Windows Terminal WebView powered by the embedded tsnet local proxy
 * (no external system Tailscale VPN required).
 */
class TerminalActivity : AppCompatActivity() {
    companion object {
        const val EXTRA_HOST_ID = "host_id"
        const val EXTRA_WT_PID = "wt_pid"
        const val EXTRA_TITLE = "title"
        private const val PREF_SHORTCUT_BAR_VISIBLE = "term_shortcut_bar_visible"
        private const val PREF_TERM_FONT_SIZE = "term_font_size"
        private const val DEFAULT_TERM_FONT_SIZE = 13
        private const val MIN_TERM_FONT_SIZE = 9
        private const val MAX_TERM_FONT_SIZE = 24
        private const val MAX_PASTE_CHARS = 65536
        @Volatile
        private var lastLoadedOriginKey: String = ""
    }

    private lateinit var binding: ActivityTerminalBinding
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)
    private var boundHostId: String = ""
    private var boundEpoch: Long = 0L
    private var wtPid: Long = 0L
    private var targetBaseUrl: String = ""
    private var lastNavBottom = 0
    private var lastImeBottom = 0
    private var lastAppliedBottom = 0
    private var imeAnimationRunning = false
    private var webViewDestroyed = false
    private var hasPausedOnce = false
    private var globalLayoutListener: ViewTreeObserver.OnGlobalLayoutListener? = null
    private val imeSettledRunnable = Runnable { notifyWebImeSettled() }
    private val stickyMods = TerminalStickyModifierState()
    private var ctrlKeyChip: TextView? = null
    private var altKeyChip: TextView? = null
    private var currentTermFontSize: Int = DEFAULT_TERM_FONT_SIZE
    private var authPollJob: Job? = null
    private var currentAuthPrompt: PendingAuthPrompt? = null
    private var tuiConfirmSubmittingPromptId: String = ""
    private var activeAuthSheet: BottomSheetDialog? = null
    private var dismissedAuthPromptId: String = ""
    private var authSheetOpen: Boolean = false
    private var authSheetGen: Long = 0L
    private var awaitingOAuthReturn: Boolean = false
    private var awaitingOAuthPaused: Boolean = false
    private var awaitingOAuthPromptId: String = ""

    private val hostSwitchListener = object : HostSwitchListener {
        override fun onHostSwitched(newHostId: String, newEpoch: Long) {
            if (!isFinishing && !isDestroyed) {
                finish()
            }
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val app = AgyChatApp.instance
        boundHostId = intent.getStringExtra(EXTRA_HOST_ID).orEmpty().ifBlank { app.getActiveHostId() }
        boundEpoch = app.currentHostEpoch()
        if (boundHostId.isNotBlank() && boundHostId != app.getActiveHostId()) {
            finish()
            return
        }

        WindowCompat.setDecorFitsSystemWindows(window, false)
        ThemeHelper.applySystemBars(this)
        ThemeHelper.applyScreenSecurity(this)
        binding = ActivityTerminalBinding.inflate(layoutInflater)
        setContentView(binding.root)

        setupInsetsAndImeLifting()

        currentTermFontSize = app.prefs.getInt(PREF_TERM_FONT_SIZE, DEFAULT_TERM_FONT_SIZE)
            .coerceIn(MIN_TERM_FONT_SIZE, MAX_TERM_FONT_SIZE)
        wtPid = intent.getLongExtra(EXTRA_WT_PID, 0L)
        val title = intent.getStringExtra(EXTRA_TITLE).orEmpty().ifBlank { "原始终端视图" }
        binding.tvTermTitle.text = title
        binding.btnTermBack.setOnClickListener { finish() }
        setupTopBarControls()
        binding.btnTermReload.setOnClickListener {
            AgyChatApp.instance.pokeNetworkAsync()
            loadTerminalPage()
        }
        binding.btnTermMore.setOnClickListener { showTerminalMoreMenu() }
        binding.btnTermAuthAction.setOnClickListener {
            currentAuthPrompt?.let { prompt ->
                if (prompt.kind == "tui_confirm") {
                    if (prompt.options.any { it.key == "trust" }) {
                        submitTermTuiConfirmOption(prompt, "trust")
                    }
                } else {
                    openTermAuthPromptSheet(prompt)
                }
            }
        }
        binding.btnTermAuthCancel.setOnClickListener {
            val prompt = currentAuthPrompt
            if (prompt != null && prompt.kind == "tui_confirm" && prompt.options.any { it.key == "exit" }) {
                confirmTermTuiExitOption(prompt)
            } else {
                cancelTermAuthPrompt()
            }
        }
        val showTermAuthDetail = View.OnClickListener {
            currentAuthPrompt?.let { showTermAuthPromptDetailDialog(it) }
        }
        binding.cardTermAuthPrompt.setOnClickListener(showTermAuthDetail)
        binding.tvTermAuthHint.setOnClickListener(showTermAuthDetail)
        setupShortcutKeyBar()

        app.addHostSwitchListener(hostSwitchListener)
        configureWebView()
        loadTerminalPage()
    }

    override fun onStart() {
        super.onStart()
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) {
            finish()
            return
        }
        startAuthPromptPolling()
    }

    override fun onStop() {
        authPollJob?.cancel()
        authPollJob = null
        super.onStop()
    }

    override fun onResume() {
        super.onResume()
        ThemeHelper.applyScreenSecurity(this)
        if (hasPausedOnce) {
            AgyChatApp.instance.pokeNetworkAsync()
        }
        binding.webViewTerminal.onResume()
        if (hasWindowFocus()) {
            consumePendingTermOAuthReturnIfFocused()
        }
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (hasFocus) {
            consumePendingTermOAuthReturnIfFocused()
        }
    }

    private fun consumePendingTermOAuthReturnIfFocused() {
        if (!awaitingOAuthReturn || !awaitingOAuthPaused) return
        awaitingOAuthReturn = false
        awaitingOAuthPaused = false
        val targetPromptId = awaitingOAuthPromptId
        awaitingOAuthPromptId = ""
        val prompt = currentAuthPrompt
        if (prompt != null &&
            prompt.kind == "oauth_handoff" &&
            prompt.promptId == targetPromptId &&
            !authSheetOpen
        ) {
            binding.rootTerminal.post {
                if (isFinishing || isDestroyed || authSheetOpen) return@post
                val latest = currentAuthPrompt ?: return@post
                if (latest.promptId != targetPromptId) return@post
                val matched = AuthPromptSheetHelper.extractMatchingOAuthCallbackFromClipboard(this, latest)
                if (!matched.isNullOrBlank()) {
                    Toast.makeText(this, "已识别到 OAuth 回调链接，请确认转发", Toast.LENGTH_SHORT).show()
                    openTermAuthPromptSheet(latest, prefillCallbackUrl = matched)
                }
            }
        }
    }

    override fun onPause() {
        hasPausedOnce = true
        if (awaitingOAuthReturn) {
            awaitingOAuthPaused = true
        }
        binding.webViewTerminal.onPause()
        super.onPause()
    }

    override fun onDestroy() {
        dismissActiveTermAuthSheet()
        AgyChatApp.instance.removeHostSwitchListener(hostSwitchListener)
        scope.cancel()
        if (!::binding.isInitialized) {
            super.onDestroy()
            return
        }
        globalLayoutListener?.let {
            binding.rootTerminal.viewTreeObserver.removeOnGlobalLayoutListener(it)
        }
        ViewCompat.setOnApplyWindowInsetsListener(binding.rootTerminal, null)
        ViewCompat.setWindowInsetsAnimationCallback(binding.rootTerminal, null)
        binding.webViewTerminal.removeCallbacks(imeSettledRunnable)
        try {
            binding.webViewTerminal.evaluateJavascript(
                "window.wtMirrorRelease && window.wtMirrorRelease();",
                null
            )
        } catch (_: Throwable) {
        }
        webViewDestroyed = true
        runCatching { binding.webViewTerminal.removeJavascriptInterface("AndroidTermBridge") }
        binding.webViewTerminal.stopLoading()
        binding.webViewTerminal.removeAllViews()
        binding.webViewTerminal.destroy()
        super.onDestroy()
    }

    private fun showTerminalMoreMenu() {
        val barVisible = binding.barTermKeys.visibility == View.VISIBLE
        val screenSecure = ThemeHelper.isPrivacyScreenSecureEnabled(AgyChatApp.instance.prefs)
        val termItems = mutableListOf<GlobalMoreSheetHelper.MenuItem>(
            GlobalMoreSheetHelper.MenuItem.QuickKeyChips(
                title = "字号调节",
                keys = listOf(
                    "A- 减小" to { updateTermFontSize(currentTermFontSize - 1, showToast = true) },
                    "${currentTermFontSize}px 重置" to { updateTermFontSize(DEFAULT_TERM_FONT_SIZE, showToast = true) },
                    "A+ 增大" to { updateTermFontSize(currentTermFontSize + 1, showToast = true) }
                )
            ),
            GlobalMoreSheetHelper.MenuItem.Action(
                title = if (barVisible) "隐藏虚拟辅助键盘" else "显示虚拟辅助键盘",
                subtitle = "底部粘滞 Ctrl / Alt / Esc / Tab / 方向键 / 符号 / 字号 / 粘贴"
            ) { setShortcutBarVisible(!barVisible) },
            GlobalMoreSheetHelper.MenuItem.Action(
                title = if (screenSecure) "关闭隐私防截屏" else "开启隐私防截屏",
                subtitle = if (screenSecure) {
                    "已开启：对话与终端页禁止截屏、录屏及最近任务预览"
                } else {
                    "开启后禁止系统截屏、录屏及最近任务缩略图预览"
                }
            ) {
                val next = !screenSecure
                ThemeHelper.setPrivacyScreenSecureEnabled(AgyChatApp.instance.prefs, next)
                ThemeHelper.applyScreenSecurity(this)
                Toast.makeText(
                    this,
                    if (next) "已开启隐私防截屏（对话与终端页生效）" else "已关闭隐私防截屏",
                    Toast.LENGTH_SHORT
                ).show()
            },
            GlobalMoreSheetHelper.MenuItem.Action(
                title = "安全凭据输入",
                subtitle = "密码掩码直写终端，不留痕、不保存密码"
            ) { openManualTermSecretSheet() },
            GlobalMoreSheetHelper.MenuItem.Action(
                title = "刷新终端连接",
                subtitle = "检测连接并重新加载终端画面"
            ) {
                AgyChatApp.instance.pokeNetworkAsync()
                loadTerminalPage()
            },
            GlobalMoreSheetHelper.MenuItem.Action(
                title = "构建与任务监控",
                subtitle = "查看后台 Task、本机与远端构建状态"
            ) {
                MonitorSheetHelper.show(
                    context = this,
                    scope = scope,
                    wtPid = wtPid,
                    initialTab = MonitorSheetHelper.TAB_TASKS
                )
            },
            GlobalMoreSheetHelper.MenuItem.Action(
                title = "返回对话视图"
            ) { finish() }
        )
        val webTarget = AgyChatApp.resolveWebBrowserTarget(AgyChatApp.instance.getActiveHost())
        if (webTarget != null) {
            termItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "在浏览器中打开 / 复制链接",
                    subtitle = if (webTarget.requiresSystemTailscale) {
                        "复制 /terminal 链接到已连 Tailscale 的电脑或平板"
                    } else {
                        webTarget.baseUrl
                    }
                ) {
                    GlobalMoreSheetHelper.showWebBrowserContinueSheet(
                        context = this,
                        target = webTarget,
                        conversationId = "",
                        wtPid = wtPid,
                        preferTerminal = true
                    )
                }
            )
        }
        GlobalMoreSheetHelper.show(
            context = this,
            scope = scope,
            pageSubtitle = "原始终端 · 视图与连接",
            pageGroups = listOf(
                GlobalMoreSheetHelper.MenuGroup(title = "终端操作", items = termItems)
            ),
            routeKey = "more_terminal",
            isRoot = true,
            reopenProvider = { showTerminalMoreMenu() }
        )
    }

    @SuppressLint("SetJavaScriptEnabled")
    private fun configureWebView() {
        val wv = binding.webViewTerminal
        wv.setBackgroundColor(Color.parseColor("#0C0C0C"))
        wv.overScrollMode = View.OVER_SCROLL_NEVER
        wv.settings.apply {
            javaScriptEnabled = true
            domStorageEnabled = true
            allowFileAccess = false
            allowContentAccess = false
            @Suppress("DEPRECATION")
            allowFileAccessFromFileURLs = false
            @Suppress("DEPRECATION")
            allowUniversalAccessFromFileURLs = false
            cacheMode = WebSettings.LOAD_DEFAULT
            mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
            setSupportZoom(false)
            builtInZoomControls = false
            displayZoomControls = false
            useWideViewPort = true
            loadWithOverviewMode = true
        }

        wv.addJavascriptInterface(
            object {
                @JavascriptInterface
                fun onStickyConsumed() {
                    runOnUiThread {
                        if (!isFinishing && !isDestroyed && stickyMods.consumeArmedAfterExternalInput()) {
                            updateStickyKeyChipsUi()
                            syncStickyModifiersToWebView()
                        }
                    }
                }
            },
            "AndroidTermBridge"
        )

        wv.webChromeClient = object : WebChromeClient() {
            override fun onProgressChanged(view: WebView?, newProgress: Int) {
                binding.pbTermLoading.progress = newProgress
                binding.pbTermLoading.visibility = if (newProgress in 1..99) View.VISIBLE else View.GONE
            }

            override fun onJsConfirm(
                view: WebView?,
                url: String?,
                message: String?,
                result: JsResult?
            ): Boolean {
                if (isFinishing || isDestroyed) {
                    result?.cancel()
                    return true
                }
                ThemeHelper.showConfirmSheet(
                    context = this@TerminalActivity,
                    title = "确认操作",
                    message = message.orEmpty(),
                    positiveText = "确定",
                    negativeText = "取消",
                    onPositive = { result?.confirm() },
                    onNegative = { result?.cancel() },
                    onCancel = { result?.cancel() }
                )
                return true
            }
        }

        wv.webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(view: WebView?, request: WebResourceRequest?): Boolean {
                val url = request?.url?.toString().orEmpty()
                if (url.isBlank()) return false
                val reqU = request?.url ?: return true
                val scheme = reqU.scheme?.lowercase().orEmpty()
                if (scheme != "http" && scheme != "https") {
                    return true
                }
                if (targetBaseUrl.isNotBlank()) {
                    val baseU = runCatching { Uri.parse(targetBaseUrl) }.getOrNull()
                    if (baseU != null &&
                        baseU.scheme.equals(reqU.scheme, ignoreCase = true) &&
                        baseU.host.equals(reqU.host, ignoreCase = true) &&
                        baseU.port == reqU.port
                    ) {
                        return false
                    }
                }
                runCatching {
                    startActivity(Intent(Intent.ACTION_VIEW, reqU))
                }
                return true
            }

            override fun onPageFinished(view: WebView?, url: String?) {
                val app = AgyChatApp.instance
                val modeLabel = when (app.getConnectionMode()) {
                    ConnectionMode.RELAY -> "公网 E2EE 中转"
                    ConnectionMode.TSNET -> "内置 Tailscale"
                    ConnectionMode.DIRECT -> "直连"
                }
                binding.tvTermSubtitle.text = if (wtPid > 0L) {
                    "PID $wtPid · $modeLabel · ${currentTermFontSize}px"
                } else {
                    "实时终端 · $modeLabel · ${currentTermFontSize}px"
                }
                applyTermFontSizeToWebView(currentTermFontSize)
                syncStickyModifiersToWebView()
            }

            override fun onReceivedError(
                view: WebView?,
                request: WebResourceRequest?,
                error: WebResourceError?
            ) {
                if (request?.isForMainFrame == true) {
                    AgyChatApp.instance.pokeNetworkAsync()
                    val desc = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
                        error?.description?.toString().orEmpty()
                    } else ""
                    binding.tvTermSubtitle.text = "连接异常${if (desc.isNotBlank()) "：$desc" else ""}（点右上角刷新重试）"
                }
            }
        }
    }

    private fun loadTerminalPage() {
        val app = AgyChatApp.instance
        val base = app.resolveBaseUrl().trim().trimEnd('/')
        if (base.isBlank() || !AgyChatApp.isValidHttpOrHttpsUrl(base)) {
            binding.tvTermSubtitle.text = "隧道尚未就绪或地址无效，请先在首页检查连接设置"
            Toast.makeText(this, "加密隧道尚未就绪，请稍候或检查连接设置", Toast.LENGTH_SHORT).show()
            return
        }
        val parsed = runCatching { Uri.parse(base) }.getOrNull()
        if (parsed?.scheme.equals("http", ignoreCase = true) &&
            !AgyChatApp.isPrivateCleartextHost(parsed?.host.orEmpty())
        ) {
            binding.tvTermSubtitle.text = "安全策略禁止通过明文 HTTP 加载公网终端"
            Toast.makeText(this, "请改用 HTTPS 或公网加密中转连接", Toast.LENGTH_LONG).show()
            return
        }
        targetBaseUrl = base
        val activePort = app.currentActiveProxyPort()
        val tok = app.getLocalProxyToken()
        val isLocalProxy = app.usesLocalTunnel() &&
            activePort > 0 &&
            tok.isNotEmpty() &&
            parsed?.host == "127.0.0.1" &&
            parsed.port == activePort
        val url = buildString {
            append(base)
            append("/?embed=1&native_chrome=1")
            if (wtPid > 0L) {
                append("&pid=")
                append(wtPid)
            }
        }
        binding.tvTermSubtitle.text = "正在加载实时终端..."

        val tokenTag = if (isLocalProxy) tok.hashCode() else 0
        val originKey = "$boundHostId::$boundEpoch::$base::$tokenTag"
        val needResetStorage = lastLoadedOriginKey != originKey
        if (needResetStorage) {
            // Strictly clear previous host/tunnel's WebView cache, storage, and cookies BEFORE setting new cookie & loading.
            binding.webViewTerminal.clearCache(true)
            binding.webViewTerminal.clearHistory()
            runCatching { WebStorage.getInstance().deleteAllData() }
        }

        val loadAction = {
            if (!isFinishing && !isDestroyed && app.getActiveHostId() == boundHostId && app.currentHostEpoch() == boundEpoch) {
                if (isLocalProxy) {
                    runCatching {
                        val cm = CookieManager.getInstance()
                        cm.setAcceptCookie(true)
                        cm.setCookie(base, "tt_local_token=$tok; Path=/; HttpOnly; SameSite=Strict")
                        if (needResetStorage) {
                            cm.flush()
                        }
                    }
                }
                lastLoadedOriginKey = originKey
                binding.webViewTerminal.loadUrl(url)
            }
        }

        if (needResetStorage) {
            val cm = runCatching { CookieManager.getInstance() }.getOrNull()
            if (cm != null) {
                cm.removeAllCookies {
                    runOnUiThread { loadAction() }
                }
            } else {
                loadAction()
            }
        } else {
            loadAction()
        }
    }

    private fun setupInsetsAndImeLifting() {
        val baseTop = binding.appBarTerminal.paddingTop
        ViewCompat.setOnApplyWindowInsetsListener(binding.rootTerminal) { _, insets ->
            val topBars = insets.getInsets(
                WindowInsetsCompat.Type.statusBars() or WindowInsetsCompat.Type.displayCutout()
            )
            val navBars = insets.getInsets(WindowInsetsCompat.Type.navigationBars())
            val imeBars = insets.getInsets(WindowInsetsCompat.Type.ime())
            val imeChanged = imeBars.bottom != lastImeBottom
            lastNavBottom = navBars.bottom
            lastImeBottom = imeBars.bottom

            binding.appBarTerminal.setPadding(
                binding.appBarTerminal.paddingLeft,
                baseTop + topBars.top,
                binding.appBarTerminal.paddingRight,
                binding.appBarTerminal.paddingBottom
            )
            val targetBottom = maxOf(navBars.bottom, imeBars.bottom)
            // When an IME animation is in flight, defer resizing the WebView until onEnd so
            // xterm.js and ConPTY receive a single clean resize instead of duplicate redraws.
            if (!imeAnimationRunning) {
                if (imeChanged && targetBottom != lastAppliedBottom) {
                    notifyWebImePrepare()
                }
                applyBottomPadding(targetBottom)
                if (imeChanged) {
                    scheduleWebImeSettled()
                }
            }
            WindowInsetsCompat.CONSUMED
        }

        // Do NOT resize the WebView on every IME animation frame (onProgress); doing so floods
        // xterm.js and Windows ConPTY with rapid resize/redraw cycles that jump scrollback to top.
        // Instead lock followBottom in onPrepare and apply the final inset once in onEnd.
        ViewCompat.setWindowInsetsAnimationCallback(
            binding.rootTerminal,
            object : WindowInsetsAnimationCompat.Callback(DISPATCH_MODE_CONTINUE_ON_SUBTREE) {
                override fun onPrepare(animation: WindowInsetsAnimationCompat) {
                    if ((animation.typeMask and WindowInsetsCompat.Type.ime()) != 0) {
                        imeAnimationRunning = true
                        notifyWebImePrepare()
                    }
                }

                override fun onProgress(
                    insets: WindowInsetsCompat,
                    runningAnimations: MutableList<WindowInsetsAnimationCompat>
                ): WindowInsetsCompat {
                    return insets
                }

                override fun onEnd(animation: WindowInsetsAnimationCompat) {
                    if ((animation.typeMask and WindowInsetsCompat.Type.ime()) != 0) {
                        imeAnimationRunning = false
                        val rootInsets = ViewCompat.getRootWindowInsets(binding.rootTerminal)
                        if (rootInsets != null) {
                            lastNavBottom = rootInsets.getInsets(WindowInsetsCompat.Type.navigationBars()).bottom
                            lastImeBottom = rootInsets.getInsets(WindowInsetsCompat.Type.ime()).bottom
                        }
                        applyBottomPadding(maxOf(lastNavBottom, lastImeBottom))
                        scheduleWebImeSettled()
                    }
                }
            }
        )

        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.R) {
            globalLayoutListener = ViewTreeObserver.OnGlobalLayoutListener {
                val r = Rect()
                binding.rootTerminal.getWindowVisibleDisplayFrame(r)
                val screenH = binding.rootTerminal.rootView.height
                val kbH = screenH - r.bottom
                val effective = if (kbH > screenH * 0.15f) maxOf(kbH, lastNavBottom) else maxOf(lastNavBottom, lastImeBottom)
                if (effective != lastAppliedBottom) {
                    notifyWebImePrepare()
                    applyBottomPadding(effective)
                    scheduleWebImeSettled()
                }
            }
            binding.rootTerminal.viewTreeObserver.addOnGlobalLayoutListener(globalLayoutListener)
        }
        ViewCompat.requestApplyInsets(binding.rootTerminal)
    }

    private fun scheduleWebImeSettled() {
        if (!::binding.isInitialized || webViewDestroyed || isFinishing || isDestroyed) return
        binding.webViewTerminal.removeCallbacks(imeSettledRunnable)
        // Wait one animation frame after rootTerminal padding change so WebView has its new layout height.
        binding.webViewTerminal.postOnAnimation(imeSettledRunnable)
    }

    private fun notifyWebImePrepare() {
        if (!::binding.isInitialized || webViewDestroyed || isFinishing || isDestroyed) return
        runCatching {
            binding.webViewTerminal.evaluateJavascript(
                "window.wtMirrorPrepareIme && window.wtMirrorPrepareIme();",
                null
            )
        }
    }

    private fun notifyWebImeSettled() {
        if (!::binding.isInitialized || webViewDestroyed || isFinishing || isDestroyed) return
        runCatching {
            binding.webViewTerminal.evaluateJavascript(
                "window.wtMirrorOnImeSettled && window.wtMirrorOnImeSettled();",
                null
            )
        }
    }

    private fun setupTopBarControls() {
        val dp = resources.displayMetrics.density
        val rippleColor = ContextCompat.getColor(this, R.color.fed_ripple_blue)
        val insetV = (6 * dp).toInt()
        val visualBg = FedUiHelper.buildPillRippleDrawable(
            context = this,
            fillColor = Color.TRANSPARENT,
            strokeColor = Color.TRANSPARENT,
            rippleColor = rippleColor,
            cornerRadiusDp = 6f,
            strokeWidthDp = 0f
        )
        binding.btnTermRefit.background = InsetDrawable(visualBg, 0, insetV, 0, insetV)
        val padH = (8 * dp).toInt()
        binding.btnTermRefit.setPadding(padH, insetV, padH, insetV)

        binding.btnTermRefit.setOnClickListener {
            it.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
            triggerTerminalRefit(showToast = true)
        }
    }

    private fun updateTermFontSize(targetPx: Int, showToast: Boolean) {
        val clamped = targetPx.coerceIn(MIN_TERM_FONT_SIZE, MAX_TERM_FONT_SIZE)
        if (clamped == currentTermFontSize && targetPx != currentTermFontSize) {
            Toast.makeText(
                this,
                if (targetPx < MIN_TERM_FONT_SIZE) "已达最小字号 ${MIN_TERM_FONT_SIZE}px" else "已达最大字号 ${MAX_TERM_FONT_SIZE}px",
                Toast.LENGTH_SHORT
            ).show()
            return
        }
        if (clamped == currentTermFontSize) {
            if (showToast) {
                Toast.makeText(this, "当前已是 ${clamped}px", Toast.LENGTH_SHORT).show()
            }
            return
        }
        currentTermFontSize = clamped
        AgyChatApp.instance.prefs.edit().putInt(PREF_TERM_FONT_SIZE, clamped).apply()
        applyTermFontSizeToWebView(clamped)
        val app = AgyChatApp.instance
        val modeLabel = when (app.getConnectionMode()) {
            ConnectionMode.RELAY -> "公网 E2EE 中转"
            ConnectionMode.TSNET -> "内置 Tailscale"
            ConnectionMode.DIRECT -> "直连"
        }
        binding.tvTermSubtitle.text = if (wtPid > 0L) {
            "PID $wtPid · $modeLabel · ${clamped}px"
        } else {
            "实时终端 · $modeLabel · ${clamped}px"
        }
        if (showToast) {
            Toast.makeText(this, "终端字号已调整为 ${clamped}px", Toast.LENGTH_SHORT).show()
        }
    }

    private fun applyTermFontSizeToWebView(sizePx: Int) {
        if (!::binding.isInitialized || webViewDestroyed || isFinishing || isDestroyed) return
        val js = "(function(){var sz=$sizePx;try{localStorage.setItem('ifly_term_font_size_v1',String(sz));}catch(e){}if(typeof window.__iflyTermSetFontSize==='function'){window.__iflyTermSetFontSize(sz);}else if(typeof window.wtMirrorSetFontSize==='function'){window.wtMirrorSetFontSize(sz);}else if(window.term&&window.term.options){window.term.options.fontSize=sz;}if(typeof window.__iflyTermRefit==='function'){window.__iflyTermRefit();}else if(typeof window.wtMirrorRefit==='function'){window.wtMirrorRefit();}else if(typeof window.wtMirrorOnImeSettled==='function'){window.wtMirrorOnImeSettled();}window.dispatchEvent(new Event('resize'));})();"
        runCatching {
            binding.webViewTerminal.evaluateJavascript(js, null)
        }
    }

    private fun triggerTerminalRefit(showToast: Boolean) {
        if (!::binding.isInitialized || webViewDestroyed || isFinishing || isDestroyed) return
        val js = "(function(){if(typeof window.__iflyTermRefit==='function'){window.__iflyTermRefit();}else if(typeof window.wtMirrorRefit==='function'){window.wtMirrorRefit();}else if(typeof window.wtMirrorOnImeSettled==='function'){window.wtMirrorOnImeSettled();}window.dispatchEvent(new Event('resize'));})();"
        runCatching {
            binding.webViewTerminal.evaluateJavascript(js, null)
        }
        if (showToast) {
            Toast.makeText(this, "已重绘终端尺寸", Toast.LENGTH_SHORT).show()
        }
    }

    private fun syncStickyModifiersToWebView() {
        if (!::binding.isInitialized || webViewDestroyed || isFinishing || isDestroyed) return
        val ctrlLevel = stickyMods.ctrl.wireLevel
        val altLevel = stickyMods.alt.wireLevel
        // SECURITY/PROTOCOL (P0-7 / P0-A1): Pass numeric 0/1/2 matching web.go normalizeStickyLevel.
        val js = "(function(){window.__iflyStickyMods={ctrl:$ctrlLevel,alt:$altLevel};if(typeof window.__iflyTermSetStickyMods==='function'){window.__iflyTermSetStickyMods($ctrlLevel,$altLevel);}else if(typeof window.wtMirrorSetStickyMods==='function'){window.wtMirrorSetStickyMods($ctrlLevel,$altLevel);}})();"
        runCatching {
            binding.webViewTerminal.evaluateJavascript(js, null)
        }
    }

    private fun setupShortcutKeyBar() {
        val visible = AgyChatApp.instance.prefs.getBoolean(PREF_SHORTCUT_BAR_VISIBLE, true)
        binding.barTermKeys.visibility = if (visible) View.VISIBLE else View.GONE
        binding.btnHideTermKeys.setOnClickListener { setShortcutBarVisible(false) }

        val dp = resources.displayMetrics.density
        val container = binding.llTermKeyChips
        container.removeAllViews()

        val ctrlBtn = buildShortcutKeyChip("Ctrl", dp, contentDesc = "粘滞 Ctrl 键：单击组合一次，双击常锁") {
            stickyMods.tapCtrl()
            updateStickyKeyChipsUi()
            syncStickyModifiersToWebView()
        }
        val altBtn = buildShortcutKeyChip("Alt", dp, contentDesc = "粘滞 Alt 键：单击组合一次，双击常锁") {
            stickyMods.tapAlt()
            updateStickyKeyChipsUi()
            syncStickyModifiersToWebView()
        }
        ctrlKeyChip = ctrlBtn
        altKeyChip = altBtn
        container.addView(ctrlBtn)
        container.addView(altBtn)

        val keys = listOf(
            Triple("Esc", "\u001b", "esc"),
            Triple("Tab", "\t", ""),
            Triple("↑", "\u001b[A", ""),
            Triple("↓", "\u001b[B", ""),
            Triple("←", "\u001b[D", ""),
            Triple("→", "\u001b[C", ""),
            Triple("Ctrl+C", "\u0003", "ctrl_c"),
            Triple("粘贴", "__PASTE__", ""),
            Triple("Home", "\u001b[H", ""),
            Triple("End", "\u001b[F", ""),
            Triple("PgUp", "\u001b[5~", ""),
            Triple("PgDn", "\u001b[6~", ""),
            Triple("/", "/", ""),
            Triple("-", "-", ""),
            Triple("|", "|", ""),
            Triple("`", "`", ""),
            Triple("Enter", "\r", "enter"),
            Triple("A-", "__FONT_DOWN__", ""),
            Triple("A+", "__FONT_UP__", "")
        )
        for ((label, seq, fallbackCtrl) in keys) {
            when (seq) {
                "__PASTE__" -> container.addView(buildShortcutKeyChip(label, dp, contentDesc = "粘贴剪贴板文本") {
                    pasteClipboardToTerminal()
                })
                "__FONT_DOWN__" -> container.addView(buildShortcutKeyChip(label, dp, contentDesc = "减小终端字号") {
                    updateTermFontSize(currentTermFontSize - 1, showToast = false)
                })
                "__FONT_UP__" -> container.addView(buildShortcutKeyChip(label, dp, contentDesc = "增大终端字号") {
                    updateTermFontSize(currentTermFontSize + 1, showToast = false)
                })
                else -> container.addView(buildShortcutKeyChip(label, dp, contentDesc = "发送 $label") {
                    val applied = stickyMods.applyToInput(seq)
                    if (applied.releasedArmed) {
                        updateStickyKeyChipsUi()
                        syncStickyModifiersToWebView()
                    }
                    sendRawTerminalInput(applied.output, fallbackCtrl)
                })
            }
        }
        updateStickyKeyChipsUi()
    }

    private fun updateStickyKeyChipsUi() {
        applyModifierChipStyle(ctrlKeyChip, "Ctrl", stickyMods.ctrl)
        applyModifierChipStyle(altKeyChip, "Alt", stickyMods.alt)
    }

    private fun applyModifierChipStyle(chip: TextView?, baseLabel: String, mode: TerminalStickyModifierState.Mode) {
        if (chip == null) return
        val dp = resources.displayMetrics.density
        val insetV = (6 * dp).toInt()
        val fillColor: Int
        val strokeColor: Int
        val textColor: Int
        val rippleColor: Int
        val label: String
        when (mode) {
            TerminalStickyModifierState.Mode.OFF -> {
                fillColor = ContextCompat.getColor(this, R.color.bg_input)
                strokeColor = ContextCompat.getColor(this, R.color.border_subtle)
                textColor = ContextCompat.getColor(this, R.color.text_primary)
                rippleColor = ContextCompat.getColor(this, R.color.fed_ripple_blue)
                label = baseLabel
            }
            TerminalStickyModifierState.Mode.ARMED -> {
                fillColor = ContextCompat.getColor(this, R.color.fed_blue_bg)
                strokeColor = ContextCompat.getColor(this, R.color.fed_blue_border)
                textColor = ContextCompat.getColor(this, R.color.fed_blue_text)
                rippleColor = ContextCompat.getColor(this, R.color.fed_ripple_blue)
                label = "$baseLabel·单"
            }
            TerminalStickyModifierState.Mode.LOCKED -> {
                fillColor = ContextCompat.getColor(this, R.color.fed_amber_bg)
                strokeColor = ContextCompat.getColor(this, R.color.fed_amber_border)
                textColor = ContextCompat.getColor(this, R.color.fed_amber_text)
                rippleColor = ContextCompat.getColor(this, R.color.fed_ripple_amber)
                label = "$baseLabel·锁"
            }
        }
        chip.text = label
        chip.setTextColor(textColor)
        chip.setTypeface(Typeface.DEFAULT, if (mode == TerminalStickyModifierState.Mode.OFF) Typeface.NORMAL else Typeface.BOLD)
        val visualBg = FedUiHelper.buildPillRippleDrawable(
            context = this,
            fillColor = fillColor,
            strokeColor = strokeColor,
            rippleColor = rippleColor,
            cornerRadiusDp = 8f,
            strokeWidthDp = 1f
        )
        chip.background = InsetDrawable(visualBg, 0, insetV, 0, insetV)
        val padH = (11 * dp).toInt()
        chip.setPadding(padH, insetV, padH, insetV)
        chip.contentDescription = when (mode) {
            TerminalStickyModifierState.Mode.OFF -> "$baseLabel 未激活，单击组合一次，双击锁定"
            TerminalStickyModifierState.Mode.ARMED -> "$baseLabel 已单次激活，再次点击可锁定或取消"
            TerminalStickyModifierState.Mode.LOCKED -> "$baseLabel 已常锁，点击取消"
        }
    }

    private fun buildShortcutKeyChip(
        label: String,
        dp: Float,
        contentDesc: String = label,
        onClick: () -> Unit
    ): TextView {
        val insetV = (6 * dp).toInt()
        val padH = (11 * dp).toInt()
        val visualBg = FedUiHelper.buildPillRippleDrawable(
            context = this,
            fillColor = ContextCompat.getColor(this, R.color.bg_input),
            strokeColor = ContextCompat.getColor(this, R.color.border_subtle),
            rippleColor = ContextCompat.getColor(this, R.color.fed_ripple_blue),
            cornerRadiusDp = 8f,
            strokeWidthDp = 1f
        )
        return TextView(this).apply {
            text = label
            textSize = 12f
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            minWidth = (44 * dp).toInt()
            setTextColor(ContextCompat.getColor(this@TerminalActivity, R.color.text_primary))
            background = InsetDrawable(visualBg, 0, insetV, 0, insetV)
            setPadding(padH, insetV, padH, insetV)
            isClickable = true
            isFocusable = true
            contentDescription = contentDesc
            layoutParams = LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            ).apply {
                marginEnd = (5 * dp).toInt()
            }
            setOnClickListener {
                it.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
                onClick()
            }
        }
    }

    private fun setShortcutBarVisible(visible: Boolean) {
        AgyChatApp.instance.prefs.edit().putBoolean(PREF_SHORTCUT_BAR_VISIBLE, visible).apply()
        binding.barTermKeys.visibility = if (visible) View.VISIBLE else View.GONE
        scheduleWebImeSettled()
    }

    private fun pasteClipboardToTerminal() {
        val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return
        val clip = cm.primaryClip
        if (clip == null || clip.itemCount <= 0) {
            Toast.makeText(this, "剪贴板为空", Toast.LENGTH_SHORT).show()
            return
        }
        val raw = clip.getItemAt(0)?.coerceToText(this)?.toString().orEmpty()
        if (raw.isEmpty()) {
            Toast.makeText(this, "剪贴板为空", Toast.LENGTH_SHORT).show()
            return
        }
        if (raw.length > MAX_PASTE_CHARS) {
            Toast.makeText(this, "剪贴板文本超过 64 KB，已拒绝粘贴以避免终端无响应", Toast.LENGTH_LONG).show()
            return
        }
        // Strip unexpected ASCII control chars (ESC, Ctrl+C, etc.) while keeping tab/CR/LF.
        val cleaned = buildString(raw.length) {
            for (ch in raw) {
                val code = ch.code
                if (code == 0x09 || code == 0x0A || code == 0x0D || (code >= 0x20 && code != 0x7F)) {
                    append(ch)
                }
            }
        }
        if (cleaned.isEmpty()) {
            Toast.makeText(this, "剪贴板仅包含控制字符，已拦截粘贴", Toast.LENGTH_SHORT).show()
            return
        }
        val hasNewline = cleaned.contains('\n') || cleaned.contains('\r')
        if (hasNewline) {
            val previewLines = cleaned.replace("\r\n", "\n").replace('\r', '\n').lines()
            val preview = previewLines.take(4).joinToString("\n") { it.take(120) } +
                if (previewLines.size > 4) "\n…（共 ${previewLines.size} 行）" else ""
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "确认粘贴多行文本到终端？",
                subtitle = "包含换行符，粘贴后可能立即回车执行命令",
                message = preview,
                positiveText = "确认粘贴",
                onPositive = {
                    sendRawTerminalInput(cleaned, fallbackControl = "")
                }
            )
            return
        }
        sendRawTerminalInput(cleaned, fallbackControl = "")
    }

    private fun sendRawTerminalInput(seq: String, fallbackControl: String) {
        if (!::binding.isInitialized || webViewDestroyed || isFinishing || isDestroyed) return
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) return
        if (seq.length > MAX_PASTE_CHARS) return
        // Base64 transport avoids all JS string-literal escaping edge cases (including U+2028/U+2029).
        val b64 = Base64.encodeToString(seq.toByteArray(Charsets.UTF_8), Base64.NO_WRAP)
        val js = "(function(){if(typeof window.wtMirrorSendInput==='function'){var bin=atob('$b64');var bytes=new Uint8Array(bin.length);for(var i=0;i<bin.length;i++){bytes[i]=bin.charCodeAt(i);}var txt=new TextDecoder('utf-8').decode(bytes);return window.wtMirrorSendInput(txt)?'ok':'fail';}return 'missing';})();"
        runCatching {
            binding.webViewTerminal.evaluateJavascript(js) { rawRes ->
                val res = rawRes?.trim('"').orEmpty()
                if (res == "missing" && fallbackControl.isNotBlank() && wtPid > 0L) {
                    val tag = HostTag(boundHostId, boundEpoch)
                    scope.launch {
                        runCatching {
                            withContext(Dispatchers.IO) {
                                AgyChatApp.instance.api.sendControl(wtPid, "", fallbackControl, hostTag = tag)
                            }
                        }
                    }
                }
            }
        }
    }

    private fun startAuthPromptPolling() {
        authPollJob?.cancel()
        if (wtPid <= 0L) return
        val reqTag = HostTag(boundHostId, boundEpoch)
        val pid = wtPid
        authPollJob = scope.launch {
            while (isActive && !isFinishing && !isDestroyed) {
                try {
                    val prompt = withContext(Dispatchers.IO) {
                        AgyChatApp.instance.api.fetchPendingAuthPrompt(pid, hostTag = reqTag)
                    }
                    if (!isFinishing && !isDestroyed &&
                        AgyChatApp.instance.getActiveHostId() == boundHostId &&
                        AgyChatApp.instance.currentHostEpoch() == boundEpoch
                    ) {
                        updateTermAuthPromptUi(prompt)
                    }
                } catch (ce: CancellationException) {
                    throw ce
                } catch (_: Throwable) {
                    // Best-effort polling; keep terminal usable on transient network errors.
                }
                delay(1500L)
            }
        }
    }

    private fun dismissActiveTermAuthSheet() {
        authSheetGen++
        val dlg = activeAuthSheet
        activeAuthSheet = null
        authSheetOpen = false
        if (dlg != null && dlg.isShowing) {
            runCatching { dlg.dismiss() }
        }
    }

    private fun updateTermAuthPromptUi(prompt: PendingAuthPrompt?, clearDismissed: Boolean = true) {
        if (!::binding.isInitialized) return
        val wasVisible = binding.cardTermAuthPrompt.visibility == View.VISIBLE
        val expired = prompt != null && prompt.expiresAtMs > 0L && System.currentTimeMillis() >= prompt.expiresAtMs
        val dismissed = prompt != null && prompt.promptId.isNotBlank() && prompt.promptId == dismissedAuthPromptId
        if (prompt == null || prompt.promptId.isBlank() || expired || dismissed) {
            if (clearDismissed && (prompt == null || prompt.promptId.isBlank() || expired)) {
                dismissedAuthPromptId = ""
            }
            tuiConfirmSubmittingPromptId = ""
            currentAuthPrompt = null
            binding.cardTermAuthPrompt.visibility = View.GONE
            if (wasVisible) scheduleWebImeSettled()
            return
        }
        if (dismissedAuthPromptId.isNotEmpty() && prompt.promptId != dismissedAuthPromptId) {
            dismissedAuthPromptId = ""
        }
        if (tuiConfirmSubmittingPromptId.isNotEmpty() && tuiConfirmSubmittingPromptId != prompt.promptId) {
            tuiConfirmSubmittingPromptId = ""
        }
        currentAuthPrompt = prompt
        binding.cardTermAuthPrompt.visibility = View.VISIBLE
        if (!wasVisible) scheduleWebImeSettled()
        if (prompt.kind == "tui_confirm") {
            val trustOpt = prompt.options.firstOrNull { it.key == "trust" }
            val exitOpt = prompt.options.firstOrNull { it.key == "exit" }
            val busy = tuiConfirmSubmittingPromptId == prompt.promptId
            binding.tvTermAuthTitle.text = prompt.title.ifBlank { "目录信任确认" }
            binding.tvTermAuthHint.text = prompt.sourceHint.ifBlank { "终端正在等待目录信任确认" }
            binding.btnTermAuthAction.text = if (busy) "处理中..." else (trustOpt?.label?.ifBlank { "信任并继续" } ?: "信任并继续")
            binding.btnTermAuthAction.isEnabled = !busy && trustOpt != null
            binding.btnTermAuthCancel.visibility = View.VISIBLE
            binding.btnTermAuthCancel.text = exitOpt?.label?.ifBlank { "拒绝并退出" } ?: "忽略"
            binding.btnTermAuthCancel.setTextColor(
                ContextCompat.getColor(this, if (exitOpt != null) R.color.status_red else R.color.text_muted)
            )
            binding.btnTermAuthCancel.isEnabled = !busy
            return
        }
        tuiConfirmSubmittingPromptId = ""
        binding.tvTermAuthTitle.text = prompt.title.ifBlank {
            if (prompt.kind == "oauth_handoff") "需要完成网页授权登录" else "终端等待安全凭据"
        }
        binding.tvTermAuthHint.text = when {
            prompt.kind == "oauth_handoff" && prompt.deviceCode.isNotBlank() ->
                "验证码 ${prompt.deviceCode} · 手机浏览器授权"
            prompt.kind == "oauth_handoff" && prompt.callbackPort > 0 ->
                "手机浏览器授权后回传至本机 localhost:${prompt.callbackPort}"
            prompt.sourceHint.isNotBlank() ->
                "${prompt.sourceHint} · 不留痕"
            else ->
                "直写终端，不留痕、不保存密码"
        }
        binding.btnTermAuthCancel.visibility = View.VISIBLE
        binding.btnTermAuthCancel.text = "忽略"
        binding.btnTermAuthCancel.setTextColor(ContextCompat.getColor(this, R.color.text_muted))
        binding.btnTermAuthCancel.isEnabled = true
        binding.btnTermAuthAction.text = if (prompt.kind == "oauth_handoff") "去授权" else "去输入"
        binding.btnTermAuthAction.isEnabled = true
    }

    private fun showTermAuthPromptDetailDialog(prompt: PendingAuthPrompt) {
        if (isFinishing || isDestroyed) return
        val detail = buildString {
            val hint = prompt.sourceHint.trim()
            if (hint.isNotEmpty()) {
                append(hint)
            } else {
                append(binding.tvTermAuthHint.text?.toString().orEmpty())
            }
            if (prompt.processName.isNotBlank()) {
                if (isNotEmpty()) append("\n\n")
                append("进程：").append(prompt.processName)
            }
            if (prompt.wtPid > 0L) {
                if (isNotEmpty()) append("\n")
                append("终端 PID：").append(prompt.wtPid)
            }
        }.ifBlank { "暂无更多详情" }
        ThemeHelper.showTextViewerSheet(
            context = this,
            title = prompt.title.ifBlank {
                if (prompt.kind == "tui_confirm") "目录信任确认详情" else "认证提示详情"
            },
            text = detail,
            monospace = false,
            primaryActionText = "复制详情",
            onPrimaryAction = {
                val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                cm?.setPrimaryClip(android.content.ClipData.newPlainText("auth_prompt_detail", detail))
                Toast.makeText(this, "已复制详情", Toast.LENGTH_SHORT).show()
            }
        )
    }

    private fun confirmTermTuiExitOption(prompt: PendingAuthPrompt) {
        if (isFinishing || isDestroyed) return
        if (tuiConfirmSubmittingPromptId == prompt.promptId) return
        ThemeHelper.showConfirmSheet(
            context = this,
            title = "确认拒绝并退出？",
            subtitle = "拒绝目录信任将直接终止当前终端 CLI 进程",
            message = prompt.sourceHint.ifBlank { "终端正在等待目录信任确认" },
            positiveText = "确认拒绝并退出",
            negativeText = "取消",
            isDangerous = true,
            onPositive = {
                val latest = currentAuthPrompt
                if (latest != null && latest.promptId == prompt.promptId) {
                    submitTermTuiConfirmOption(latest, "exit")
                }
            }
        )
    }

    private fun submitTermTuiConfirmOption(prompt: PendingAuthPrompt, optionKey: String) {
        if (isFinishing || isDestroyed) return
        if (tuiConfirmSubmittingPromptId == prompt.promptId) return
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) return
        if (prompt.expiresAtMs > 0L && System.currentTimeMillis() >= prompt.expiresAtMs) {
            if (currentAuthPrompt?.promptId == prompt.promptId) {
                updateTermAuthPromptUi(null, clearDismissed = true)
            }
            Toast.makeText(this, "目录信任提示已过期", Toast.LENGTH_SHORT).show()
            return
        }
        val targetWtPid = if (prompt.wtPid > 0L) prompt.wtPid else wtPid
        if (targetWtPid <= 0L) {
            Toast.makeText(this, "未找到对应的终端进程", Toast.LENGTH_SHORT).show()
            return
        }
        val reqTag = HostTag(boundHostId, boundEpoch)
        tuiConfirmSubmittingPromptId = prompt.promptId
        updateTermAuthPromptUi(prompt, clearDismissed = false)
        scope.launch {
            try {
                val res = withContext(Dispatchers.IO) {
                    app.api.submitAuthPrompt(
                        promptId = prompt.promptId,
                        wtPid = targetWtPid,
                        manualMode = false,
                        confirmEchoOn = true,
                        values = mapOf("option_key" to optionKey),
                        hostTag = reqTag
                    )
                }
                if (isFinishing || isDestroyed || app.currentHostEpoch() != boundEpoch || app.getActiveHostId() != boundHostId) {
                    return@launch
                }
                if (tuiConfirmSubmittingPromptId == prompt.promptId) {
                    tuiConfirmSubmittingPromptId = ""
                }
                val stillSamePrompt = currentAuthPrompt?.promptId == prompt.promptId
                when {
                    res.ok -> {
                        if (stillSamePrompt) {
                            dismissedAuthPromptId = prompt.promptId
                            updateTermAuthPromptUi(null, clearDismissed = false)
                        }
                        val msg = if (optionKey == "trust") "已确认信任目录" else "已拒绝并退出"
                        Toast.makeText(this@TerminalActivity, msg, Toast.LENGTH_SHORT).show()
                    }
                    res.httpCode == 409 || res.httpCode == 410 || res.code == "expired" -> {
                        if (stillSamePrompt) {
                            dismissedAuthPromptId = prompt.promptId
                            updateTermAuthPromptUi(null, clearDismissed = false)
                        }
                        Toast.makeText(this@TerminalActivity, "确认提示已过期或终端状态已变化", Toast.LENGTH_SHORT).show()
                    }
                    else -> {
                        if (stillSamePrompt) {
                            updateTermAuthPromptUi(currentAuthPrompt, clearDismissed = false)
                        }
                        Toast.makeText(this@TerminalActivity, "操作失败：${res.error.ifBlank { "HTTP ${res.httpCode}" }}", Toast.LENGTH_LONG).show()
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (t: Throwable) {
                if (isFinishing || isDestroyed || t is HostSwitchingException) return@launch
                if (tuiConfirmSubmittingPromptId == prompt.promptId) {
                    tuiConfirmSubmittingPromptId = ""
                }
                if (currentAuthPrompt?.promptId == prompt.promptId) {
                    updateTermAuthPromptUi(currentAuthPrompt, clearDismissed = false)
                }
                Toast.makeText(this@TerminalActivity, "发送确认失败：${t.message}", Toast.LENGTH_LONG).show()
            }
        }
    }

    private fun openTermAuthPromptSheet(prompt: PendingAuthPrompt, prefillCallbackUrl: String = "") {
        if (isFinishing || isDestroyed || authSheetOpen) return
        if (prompt.expiresAtMs > 0L && System.currentTimeMillis() >= prompt.expiresAtMs) {
            updateTermAuthPromptUi(null, clearDismissed = true)
            Toast.makeText(this, "认证提示已过期", Toast.LENGTH_SHORT).show()
            return
        }
        val myGen = ++authSheetGen
        authSheetOpen = true
        val shown = AuthPromptSheetHelper.showPromptSheet(
            activity = this,
            scope = scope,
            prompt = prompt,
            fallbackWtPid = wtPid,
            hostTag = HostTag(boundHostId, boundEpoch),
            prefillCallbackUrl = prefillCallbackUrl,
            onBrowserLaunched = {
                if (prompt.callbackPort >= 1024) {
                    awaitingOAuthReturn = true
                    awaitingOAuthPaused = false
                    awaitingOAuthPromptId = prompt.promptId
                }
            },
            onCompleted = { msg ->
                if (!isFinishing && !isDestroyed) {
                    if (currentAuthPrompt?.promptId == prompt.promptId) {
                        dismissedAuthPromptId = prompt.promptId
                        updateTermAuthPromptUi(null, clearDismissed = false)
                    }
                    Toast.makeText(this, msg, Toast.LENGTH_SHORT).show()
                }
            },
            onCanceled = {
                if (!isFinishing && !isDestroyed && currentAuthPrompt?.promptId == prompt.promptId) {
                    dismissedAuthPromptId = prompt.promptId
                    updateTermAuthPromptUi(null, clearDismissed = false)
                }
            },
            onExpired = {
                if (!isFinishing && !isDestroyed && currentAuthPrompt?.promptId == prompt.promptId) {
                    dismissedAuthPromptId = prompt.promptId
                    updateTermAuthPromptUi(null, clearDismissed = false)
                }
            },
            onDismissed = {
                if (authSheetGen == myGen) {
                    activeAuthSheet = null
                    authSheetOpen = false
                }
            }
        )
        if (authSheetGen == myGen) {
            activeAuthSheet = shown
            if (shown == null) authSheetOpen = false
        }
    }

    private fun openManualTermSecretSheet() {
        if (isFinishing || isDestroyed || authSheetOpen) return
        val existing = currentAuthPrompt
        if (existing != null) {
            openTermAuthPromptSheet(existing)
            return
        }
        if (wtPid <= 0L) {
            Toast.makeText(this, "请先进入具体终端标签后再输入安全凭据", Toast.LENGTH_SHORT).show()
            return
        }
        val myGen = ++authSheetGen
        authSheetOpen = true
        val shown = AuthPromptSheetHelper.showManualSecretSheet(
            activity = this,
            scope = scope,
            wtPid = wtPid,
            hostTag = HostTag(boundHostId, boundEpoch),
            onCompleted = { msg ->
                if (!isFinishing && !isDestroyed) {
                    Toast.makeText(this, msg, Toast.LENGTH_SHORT).show()
                }
            },
            onDismissed = {
                if (authSheetGen == myGen) {
                    activeAuthSheet = null
                    authSheetOpen = false
                }
            }
        )
        if (authSheetGen == myGen) {
            activeAuthSheet = shown
            if (shown == null) authSheetOpen = false
        }
    }

    private fun cancelTermAuthPrompt() {
        val prompt = currentAuthPrompt ?: return
        val reqTag = HostTag(boundHostId, boundEpoch)
        val pid = prompt.promptId
        val targetWtPid = if (prompt.wtPid > 0L) prompt.wtPid else wtPid
        dismissedAuthPromptId = pid
        updateTermAuthPromptUi(null, clearDismissed = false)
        scope.launch {
            runCatching {
                withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.cancelAuthPrompt(
                        promptId = pid,
                        wtPid = targetWtPid,
                        sendCtrlC = false,
                        hostTag = reqTag
                    )
                }
            }
        }
        Toast.makeText(this, "已忽略本次认证提示", Toast.LENGTH_SHORT).show()
    }

    private fun applyBottomPadding(bottomPx: Int) {
        if (bottomPx == lastAppliedBottom) return
        lastAppliedBottom = bottomPx
        binding.rootTerminal.setPadding(
            binding.rootTerminal.paddingLeft,
            binding.rootTerminal.paddingTop,
            binding.rootTerminal.paddingRight,
            bottomPx
        )
    }
}
