package io.qzz.ifly.agychat.voice

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Typeface
import android.os.Build
import android.os.Bundle
import android.view.Gravity
import android.view.KeyEvent
import android.view.View
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AlertDialog
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import com.google.android.material.button.MaterialButton
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.launch

/**
 * Hands-free, walking & direct-call voice screen (default codename: 9527, user-customizable).
 */
class VoiceCallActivity : AppCompatActivity() {

    companion object {
        const val EXTRA_FOCUS_WT_PID = "focus_wt_pid"
        const val EXTRA_FOCUS_TITLE = "focus_title"
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)

    private lateinit var headerTitleText: TextView
    private lateinit var focusSessionBadge: TextView
    private lateinit var voicePickerBtn: MaterialButton
    private lateinit var modeBrainstormBtn: MaterialButton
    private lateinit var modeHandsfreeBtn: MaterialButton
    private lateinit var statusBadgeText: TextView
    private lateinit var liveCaptionText: TextView
    private lateinit var commitBufferBar: ProgressBar
    private lateinit var transcriptScroll: ScrollView
    private lateinit var transcriptContainer: LinearLayout

    private lateinit var dispatchCard: LinearLayout
    private lateinit var dispatchTitle: TextView
    private lateinit var dispatchBody: TextView
    private lateinit var dispatchCountdownText: TextView
    private lateinit var dispatchConfirmBtn: MaterialButton
    private lateinit var dispatchQueueBtn: MaterialButton
    private lateinit var dispatchCancelBtn: MaterialButton

    private lateinit var retryFailedBtn: MaterialButton
    private lateinit var primaryActionBtn: MaterialButton
    private lateinit var pauseBtn: MaterialButton
    private lateinit var hangupBtn: MaterialButton

    private var lastMediaKeyDownAtMs: Long = 0L
    private var pendingSingleTapJob: Job? = null
    private var lastRenderedEntries: List<VoiceSessionService.TranscriptEntry> = emptyList()
    private var lastRenderedAssistantName: String = ""
    private var pendingFocusWtPid: Long = 0L
    private var pendingFocusTitle: String = ""

    private val permissionLauncher = registerForActivityResult(
        ActivityResultContracts.RequestMultiplePermissions()
    ) { grants ->
        val micOk = grants[Manifest.permission.RECORD_AUDIO] == true ||
            ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED
        if (micOk) {
            startVoiceServiceIfReady()
        } else {
            Toast.makeText(this, "需要麦克风权限才能发起语音通话", Toast.LENGTH_LONG).show()
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        pendingFocusWtPid = intent.getLongExtra(EXTRA_FOCUS_WT_PID, 0L)
        pendingFocusTitle = intent.getStringExtra(EXTRA_FOCUS_TITLE).orEmpty().trim()
        val assistantName = VoiceModelPluginStore.getAssistantName(this)
        title = "$assistantName 语音通话"
        supportActionBar?.setDisplayHomeAsUpEnabled(true)

        buildUi()
        observeServiceState()

        if (!VoiceModelPluginStore.hasAnyInstalledPack(this)) {
            Toast.makeText(this, "请先下载端侧开源语音模型包", Toast.LENGTH_SHORT).show()
            startActivity(Intent(this, VoicePluginSettingsActivity::class.java))
            finish()
            return
        }

        if (!VoiceSessionService.isRunning()) {
            requestPermissionsAndStart()
        } else if (pendingFocusWtPid > 0L) {
            // Already running: smoothly update bound focus conversation
            startVoiceServiceIfReady()
        }
    }

    override fun onResume() {
        super.onResume()
        val name = VoiceModelPluginStore.getAssistantName(this)
        val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this)
        headerTitleText.text = "$name 语音通话"
        voicePickerBtn.text = voiceOpt.shortLabel
        if (VoiceSessionService.isRunning()) {
            VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        val pid = intent.getLongExtra(EXTRA_FOCUS_WT_PID, 0L)
        val ttl = intent.getStringExtra(EXTRA_FOCUS_TITLE).orEmpty().trim()
        if (pid > 0L) {
            pendingFocusWtPid = pid
            pendingFocusTitle = ttl
            if (VoiceSessionService.isRunning()) {
                startVoiceServiceIfReady()
            }
        }
    }

    override fun onSupportNavigateUp(): Boolean {
        finish()
        return true
    }

    override fun onDestroy() {
        scope.cancel()
        super.onDestroy()
    }

    override fun onKeyDown(keyCode: Int, event: KeyEvent?): Boolean {
        if (keyCode == KeyEvent.KEYCODE_HEADSETHOOK || keyCode == KeyEvent.KEYCODE_MEDIA_PLAY_PAUSE) {
            val now = System.currentTimeMillis()
            if (now - lastMediaKeyDownAtMs <= 360L) {
                lastMediaKeyDownAtMs = 0L
                pendingSingleTapJob?.cancel()
                pendingSingleTapJob = null
                VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_HARDWARE_DOUBLE_TAP)
            } else {
                lastMediaKeyDownAtMs = now
                pendingSingleTapJob?.cancel()
                pendingSingleTapJob = scope.launch {
                    delay(370L)
                    lastMediaKeyDownAtMs = 0L
                    VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_SEND_NOW)
                }
            }
            return true
        }
        return super.onKeyDown(keyCode, event)
    }

    private fun requestPermissionsAndStart() {
        val needed = ArrayList<String>()
        if (ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) != PackageManager.PERMISSION_GRANTED) {
            needed.add(Manifest.permission.RECORD_AUDIO)
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.BLUETOOTH_CONNECT) != PackageManager.PERMISSION_GRANTED
        ) {
            needed.add(Manifest.permission.BLUETOOTH_CONNECT)
        }
        if (needed.isEmpty()) {
            startVoiceServiceIfReady()
        } else {
            permissionLauncher.launch(needed.toTypedArray())
        }
    }

    private fun startVoiceServiceIfReady() {
        val mode = VoiceModelPluginStore.getDefaultMode(this)
        VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_START) {
            putExtra(VoiceSessionService.EXTRA_MODE, mode)
            if (pendingFocusWtPid > 0L) {
                putExtra(VoiceSessionService.EXTRA_FOCUS_WT_PID, pendingFocusWtPid)
                putExtra(VoiceSessionService.EXTRA_FOCUS_TITLE, pendingFocusTitle)
            }
        }
    }

    private fun showQuickVoicePicker() {
        val options = VoiceModelPluginStore.TTS_VOICE_OPTIONS
        val labels = options.map { it.label }.toTypedArray()
        val curId = VoiceModelPluginStore.getTtsVoice(this)
        val checked = options.indexOfFirst { it.id == curId }.coerceAtLeast(0)
        AlertDialog.Builder(this)
            .setTitle("切换语音播报音色")
            .setSingleChoiceItems(labels, checked) { dlg, which ->
                val chosen = options[which]
                VoiceModelPluginStore.setTtsVoice(this, chosen.id)
                voicePickerBtn.text = chosen.shortLabel
                if (VoiceSessionService.isRunning()) {
                    VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
                }
                Toast.makeText(this, "已切换音色：${chosen.shortLabel}", Toast.LENGTH_SHORT).show()
                dlg.dismiss()
            }
            .setNegativeButton("取消", null)
            .show()
    }

    private fun buildUi() {
        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            fitsSystemWindows = true
            setPadding(dp(14), dp(10), dp(14), dp(16))
        }

        val assistantName = VoiceModelPluginStore.getAssistantName(this)
        val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this)

        // Top bar (Theme.AgyChat is NoActionBar)
        val topBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(6))
        }
        topBar.addView(MaterialButton(this).apply {
            text = "←"
            setOnClickListener { finish() }
        })
        headerTitleText = TextView(this).apply {
            text = "$assistantName 语音通话"
            textSize = 17f
            setTypeface(typeface, Typeface.BOLD)
            setPadding(dp(8), 0, dp(4), 0)
        }
        topBar.addView(headerTitleText, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        voicePickerBtn = MaterialButton(this).apply {
            text = voiceOpt.shortLabel
            setOnClickListener { showQuickVoicePicker() }
        }
        topBar.addView(voicePickerBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = dp(4)
        })
        topBar.addView(MaterialButton(this).apply {
            text = "设置"
            setOnClickListener {
                startActivity(Intent(this@VoiceCallActivity, VoicePluginSettingsActivity::class.java))
            }
        })
        root.addView(topBar)

        // Optional focused session badge
        focusSessionBadge = TextView(this).apply {
            textSize = 12f
            visibility = View.GONE
            setPadding(dp(10), dp(4), dp(10), dp(4))
            setBackgroundColor(0x1410B981)
        }
        root.addView(focusSessionBadge, lp(bottom = 6))

        // Top mode toggle + utilities row
        val modeRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        modeBrainstormBtn = MaterialButton(this).apply {
            text = "散步聊架构"
            setOnClickListener {
                VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_SET_MODE) {
                    putExtra(VoiceSessionService.EXTRA_MODE, "brainstorm")
                }
            }
        }
        modeHandsfreeBtn = MaterialButton(this).apply {
            text = "开车免手"
            setOnClickListener {
                VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_SET_MODE) {
                    putExtra(VoiceSessionService.EXTRA_MODE, "handsfree")
                }
            }
        }
        val resetBtn = MaterialButton(this).apply {
            text = "新话题"
            setOnClickListener {
                VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_RESET_SESSION)
            }
        }
        modeRow.addView(modeBrainstormBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(4) })
        modeRow.addView(modeHandsfreeBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(4) })
        modeRow.addView(resetBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT))
        root.addView(modeRow)

        // Status banner
        statusBadgeText = TextView(this).apply {
            textSize = 13.5f
            setTypeface(typeface, Typeface.BOLD)
            setPadding(dp(12), dp(8), dp(12), dp(8))
            setBackgroundColor(0x142563EB)
        }
        root.addView(statusBadgeText, lp(top = 6))

        // Pending dispatch confirmation card (hidden unless a draft exists)
        dispatchCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
            setPadding(dp(12), dp(10), dp(12), dp(10))
            setBackgroundColor(0x22F59E0B)
        }
        dispatchTitle = TextView(this).apply {
            textSize = 14f
            setTypeface(typeface, Typeface.BOLD)
        }
        dispatchBody = TextView(this).apply {
            textSize = 12.5f
            setPadding(0, dp(4), 0, dp(6))
        }
        dispatchCountdownText = TextView(this).apply {
            textSize = 13f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(0xFFB45309.toInt())
            visibility = View.GONE
        }
        val dispatchBtnRow = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
        dispatchConfirmBtn = MaterialButton(this).apply {
            text = "确认派发"
            setOnClickListener {
                VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_CONFIRM_DISPATCH) {
                    putExtra(VoiceSessionService.EXTRA_ENQUEUE_IF_BUSY, false)
                }
            }
        }
        dispatchQueueBtn = MaterialButton(this).apply {
            text = "忙碌时排队"
            setOnClickListener {
                VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_CONFIRM_DISPATCH) {
                    putExtra(VoiceSessionService.EXTRA_ENQUEUE_IF_BUSY, true)
                }
            }
        }
        dispatchCancelBtn = MaterialButton(this).apply {
            text = "取消"
            setOnClickListener {
                VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_CANCEL_DISPATCH)
            }
        }
        dispatchBtnRow.addView(dispatchConfirmBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(4) })
        dispatchBtnRow.addView(dispatchQueueBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(4) })
        dispatchBtnRow.addView(dispatchCancelBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT))
        dispatchCard.addView(dispatchTitle)
        dispatchCard.addView(dispatchBody)
        dispatchCard.addView(dispatchCountdownText)
        dispatchCard.addView(dispatchBtnRow, lp(top = 4))
        root.addView(dispatchCard, lp(top = 8))

        // Transcript area
        transcriptContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, dp(6), 0, dp(6))
        }
        transcriptScroll = ScrollView(this).apply {
            addView(transcriptContainer)
        }
        root.addView(transcriptScroll, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 0, 1f).apply {
            topMargin = dp(8)
            bottomMargin = dp(8)
        })

        // Live streaming ASR caption + anti-early-send commit buffer bar
        liveCaptionText = TextView(this).apply {
            textSize = 15f
            hint = "请直接开口说话，停顿思考不会误发..."
            setPadding(dp(12), dp(10), dp(12), dp(8))
            setBackgroundColor(0x1210B981)
        }
        commitBufferBar = ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal).apply {
            max = 100
            progress = 0
        }
        root.addView(liveCaptionText)
        root.addView(commitBufferBar, lp(top = 3, bottom = 6))

        retryFailedBtn = MaterialButton(this).apply {
            text = "重试刚才因网络波动中断的那一轮"
            visibility = View.GONE
            setOnClickListener {
                VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_RETRY_FAILED_TURN)
            }
        }
        root.addView(retryFailedBtn, lp(bottom = 6))

        // Bottom blind-friendly giant controls
        val bottomRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        pauseBtn = MaterialButton(this).apply {
            text = "暂停"
            setOnClickListener {
                VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_TOGGLE_PAUSE)
            }
        }
        primaryActionBtn = MaterialButton(this).apply {
            text = "立即发送 / 打断"
            minimumHeight = dp(56)
            setOnClickListener {
                if (!VoiceSessionService.isRunning()) {
                    requestPermissionsAndStart()
                } else {
                    VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_SEND_NOW)
                }
            }
        }
        hangupBtn = MaterialButton(this).apply {
            text = "挂断"
            setOnClickListener {
                VoiceSessionService.sendCommand(this@VoiceCallActivity, VoiceSessionService.ACTION_STOP)
                finish()
            }
        }
        bottomRow.addView(pauseBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, dp(52)).apply { marginEnd = dp(6) })
        bottomRow.addView(primaryActionBtn, LinearLayout.LayoutParams(0, dp(56), 1f).apply { marginEnd = dp(6) })
        bottomRow.addView(hangupBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, dp(52)))
        root.addView(bottomRow)

        setContentView(root)
    }

    private fun observeServiceState() {
        scope.launch {
            VoiceSessionService.state.collectLatest { st ->
                val activeName = st.assistantName.ifBlank { VoiceModelPluginStore.getAssistantName(this@VoiceCallActivity) }
                headerTitleText.text = "$activeName 语音通话"
                if (st.ttsVoiceLabel.isNotBlank()) {
                    voicePickerBtn.text = st.ttsVoiceLabel
                }

                if (st.focusWtPid > 0L) {
                    focusSessionBadge.visibility = View.VISIBLE
                    val label = st.focusTitle.ifBlank { "会话 #${st.focusWtPid}" }
                    focusSessionBadge.text = "当前关联会话：$label (PID ${st.focusWtPid})"
                } else {
                    focusSessionBadge.visibility = View.GONE
                }

                val btBadge = if (st.bluetoothScoActive) " · 🎧 蓝牙麦" else ""
                statusBadgeText.text = "[${st.phase.name}]$btBadge  ${st.statusHint}"

                modeBrainstormBtn.alpha = if (st.mode == "brainstorm") 1.0f else 0.55f
                modeHandsfreeBtn.alpha = if (st.mode == "handsfree") 1.0f else 0.55f

                liveCaptionText.text = st.livePartialText
                commitBufferBar.progress = (st.commitBufferProgress * 100f).toInt().coerceIn(0, 100)
                retryFailedBtn.visibility = if (st.lastFailedTurnText.isNotBlank()) View.VISIBLE else View.GONE

                pauseBtn.text = if (st.phase == VoiceSessionService.Phase.PAUSED) "继续" else "暂停"
                primaryActionBtn.text = when (st.phase) {
                    VoiceSessionService.Phase.SPEAKING, VoiceSessionService.Phase.THINKING -> "打断并插话"
                    VoiceSessionService.Phase.PAUSED -> "恢复收音"
                    VoiceSessionService.Phase.IDLE -> "重新开始通话"
                    else -> if (st.livePartialText.isNotBlank()) "立即发送" else "聆听中…"
                }

                // Render pending dispatch confirmation card
                val d = st.pendingDispatch
                if (d != null) {
                    dispatchCard.visibility = View.VISIBLE
                    val busyNote = if (d.targetState == "running" || d.targetState == "needs_review") {
                        "（⚠ 当前状态：${d.targetState} ${d.targetStateReason}）"
                    } else {
                        "（状态：${d.targetState}）"
                    }
                    dispatchTitle.text = "待确认派发 → #${d.targetShortCode} ${d.targetTitle} $busyNote"
                    val hfTip = if (st.mode == "handsfree") {
                        "\n免手口令：请说「确认派发给 ${d.targetShortCode}」或双击耳机键（3 秒可撤销）"
                    } else ""
                    dispatchBody.text = "${d.summary.ifBlank { d.prompt.take(120) }}\n\n完整需求：${d.prompt.take(260)}$hfTip"
                    if (st.revokeCountdownMs > 0L) {
                        dispatchCountdownText.visibility = View.VISIBLE
                        dispatchCountdownText.text = "⏳ ${(st.revokeCountdownMs + 999) / 1000} 秒后执行派发，点击取消或说「取消」中止！"
                    } else {
                        dispatchCountdownText.visibility = View.GONE
                    }
                } else {
                    dispatchCard.visibility = View.GONE
                }

                // Render transcript entries ONLY when entries or assistant name changed
                if (st.entries != lastRenderedEntries || activeName != lastRenderedAssistantName) {
                    lastRenderedEntries = st.entries
                    lastRenderedAssistantName = activeName
                    transcriptContainer.removeAllViews()
                    for (entry in st.entries) {
                        val tv = TextView(this@VoiceCallActivity).apply {
                            val prefix = when (entry.role) {
                                "user" -> "你："
                                "assistant" -> "$activeName："
                                else -> "· "
                            }
                            text = "$prefix${entry.text}"
                            textSize = if (entry.role == "system") 12.5f else 14.5f
                            setPadding(dp(10), dp(7), dp(10), dp(7))
                            setBackgroundColor(
                                when (entry.role) {
                                    "user" -> 0x162563EB
                                    "assistant" -> 0x1410B981
                                    else -> 0x1064748B
                                }
                            )
                        }
                        transcriptContainer.addView(tv, lp(bottom = 6))
                    }
                    transcriptScroll.post { transcriptScroll.fullScroll(View.FOCUS_DOWN) }
                }
            }
        }
    }

    private fun dp(v: Int): Int = (v * resources.displayMetrics.density).toInt()
    private fun lp(top: Int = 0, bottom: Int = 0) =
        LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            topMargin = dp(top)
            bottomMargin = dp(bottom)
        }
}
