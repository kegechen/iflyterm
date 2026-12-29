package io.qzz.ifly.agychat.voice

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.graphics.Typeface
import android.media.AudioAttributes
import android.media.MediaPlayer
import android.os.Bundle
import android.view.Gravity
import android.view.View
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.app.AlertDialog
import androidx.appcompat.app.AppCompatActivity
import com.google.android.material.button.MaterialButton
import io.qzz.ifly.agychat.AgyChatApp
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.File

/**
 * Dynamic on-demand voice plugin manager.
 * Lets users inspect PC concierge API status, customize assistant codename (default 9527),
 * switch natural neural TTS voice (default female, switchable to male) & preview audio,
 * download/verify (SHA-256) or uninstall open-source streaming VAD+ASR models, and launch VoiceCallActivity.
 */
class VoicePluginSettingsActivity : AppCompatActivity() {

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)

    private lateinit var pcStatusText: TextView
    private lateinit var personaSummaryText: TextView
    private lateinit var renameBtn: MaterialButton
    private lateinit var voiceSelectBtn: MaterialButton
    private lateinit var previewVoiceBtn: MaterialButton
    private lateinit var pluginStateText: TextView
    private lateinit var progressContainer: LinearLayout
    private lateinit var progressLabel: TextView
    private lateinit var progressBar: ProgressBar
    private lateinit var packsContainer: LinearLayout
    private lateinit var launchCallBtn: MaterialButton
    private lateinit var uninstallAllBtn: MaterialButton

    private var previewPlayer: MediaPlayer? = null
    private var previewTempFile: File? = null

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        title = "语音插件设置 (Beta)"
        supportActionBar?.setDisplayHomeAsUpEnabled(true)

        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            fitsSystemWindows = true
            setPadding(dp(16), dp(14), dp(16), dp(28))
        }

        // Top bar (Theme.AgyChat is NoActionBar)
        val topBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(10))
        }
        topBar.addView(MaterialButton(this).apply {
            text = "← 返回"
            setOnClickListener { finish() }
        })
        topBar.addView(TextView(this).apply {
            text = "语音插件设置 (Beta)"
            textSize = 18f
            setTypeface(typeface, Typeface.BOLD)
            setPadding(dp(10), 0, 0, 0)
        })
        root.addView(topBar)

        // Header card
        root.addView(TextView(this).apply {
            text = "端侧开源听写 + 自然神经语音播报 + 单会话直连"
            textSize = 15f
            setTypeface(typeface, Typeface.BOLD)
        })
        root.addView(TextView(this).apply {
            text = "默认零模型占用、零界面干扰；安装端侧模型后，进入任意电脑会话页面，输入框右侧会自动出现电话按钮，直接针对该会话语音沟通并纯语音确认派发。覆盖更新不会删除已下载的模型包。"
            textSize = 12.5f
            alpha = 0.78f
            setPadding(0, dp(4), 0, dp(12))
        })

        // PC status box
        pcStatusText = TextView(this).apply {
            text = "正在检测 PC 端语音接口状态..."
            textSize = 13f
            setPadding(dp(12), dp(10), dp(12), dp(10))
            setBackgroundColor(0x142563EB)
        }
        root.addView(pcStatusText)

        val importPiRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        importPiRow.addView(MaterialButton(this).apply {
            text = "⚡ 一键导入电脑 Agent 配置 (pi / Claude / Codex)"
            setOnClickListener { showImportAgentPicker() }
        }, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        root.addView(importPiRow, lp(top = 8))

        root.addView(MaterialButton(this).apply {
            text = "复制 PC 端启动命令（自动读本机 Agent 配置）"
            setOnClickListener {
                val cmd = "iflyterm web --voice-from-agent auto"
                val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                cm.setPrimaryClip(ClipData.newPlainText("iflyterm-voice-cmd", cmd))
                Toast.makeText(this@VoicePluginSettingsActivity, "已复制命令（无明文 Key）", Toast.LENGTH_SHORT).show()
            }
        }, lp(top = 6))

        // Assistant Name & Natural Neural TTS Voice Card
        root.addView(TextView(this).apply {
            text = "助手代号与播报音色（Edge 神经语音）"
            textSize = 14f
            setTypeface(typeface, Typeface.BOLD)
            setPadding(0, dp(14), 0, dp(6))
        })
        val personaCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(12), dp(10), dp(12), dp(10))
            setBackgroundColor(0x1064748B)
        }
        personaSummaryText = TextView(this).apply {
            textSize = 13f
            setPadding(0, 0, 0, dp(8))
        }
        personaCard.addView(personaSummaryText)

        val personaBtnRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        renameBtn = MaterialButton(this).apply {
            text = "修改助手名字"
            setOnClickListener { showRenameDialog() }
        }
        voiceSelectBtn = MaterialButton(this).apply {
            text = "切换女声/男声"
            setOnClickListener { showVoiceSelectDialog() }
        }
        personaBtnRow.addView(renameBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(4) })
        personaBtnRow.addView(voiceSelectBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginStart = dp(4) })
        personaCard.addView(personaBtnRow)

        previewVoiceBtn = MaterialButton(this).apply {
            text = "🔊 试听当前自然人声"
            setOnClickListener { previewSelectedVoice() }
        }
        personaCard.addView(previewVoiceBtn, lp(top = 6))
        root.addView(personaCard)

        // Plugin state summary
        pluginStateText = TextView(this).apply {
            textSize = 13f
            setPadding(0, dp(14), 0, dp(6))
        }
        root.addView(pluginStateText)

        // Download progress bar
        progressContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
            setPadding(dp(10), dp(8), dp(10), dp(8))
            setBackgroundColor(0x1410B981)
        }
        progressLabel = TextView(this).apply { textSize = 12.5f }
        progressBar = ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal).apply {
            max = 100
        }
        progressContainer.addView(progressLabel)
        progressContainer.addView(progressBar, lp(top = 4))
        root.addView(progressContainer, lp(top = 4, bottom = 8))

        // Usage hint (calls are always launched inside a specific conversation)
        launchCallBtn = MaterialButton(this).apply {
            text = "返回会话列表，在具体会话内点电话图标通话"
            isEnabled = false
            setOnClickListener { finish() }
        }
        root.addView(launchCallBtn, lp(top = 6, bottom = 10))

        // Model packs list
        root.addView(TextView(this).apply {
            text = "可选开源流式语音模型包（官方 SHA-256 强校验）"
            textSize = 14f
            setTypeface(typeface, Typeface.BOLD)
            setPadding(0, dp(6), 0, dp(6))
        })
        packsContainer = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        root.addView(packsContainer)

        // Mirror + EOU tuning buttons
        val toolsRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        toolsRow.addView(MaterialButton(this).apply {
            text = "下载镜像源"
            setOnClickListener { showMirrorDialog() }
        }, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = dp(6) })
        toolsRow.addView(MaterialButton(this).apply {
            text = "停顿时长"
            setOnClickListener { showEouSilenceDialog() }
        }, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply { marginStart = dp(6) })
        root.addView(toolsRow, lp(top = 12))

        uninstallAllBtn = MaterialButton(this).apply {
            text = "卸载全部语音模型并释放空间"
            setOnClickListener {
                AlertDialog.Builder(this@VoicePluginSettingsActivity)
                    .setTitle("卸载语音插件模型")
                    .setMessage("将停止语音服务并删除手机端所有已下载的开源模型文件，同时隐藏输入框的通话按钮；随时可重新下载。")
                    .setPositiveButton("卸载") { _, _ ->
                        VoiceSessionService.sendCommand(this@VoicePluginSettingsActivity, VoiceSessionService.ACTION_STOP)
                        VoiceModelPluginStore.cancelBackgroundInstall()
                        VoiceModelPluginStore.uninstallAll(this@VoicePluginSettingsActivity)
                        refreshUi()
                        Toast.makeText(this@VoicePluginSettingsActivity, "已清理全部语音模型", Toast.LENGTH_SHORT).show()
                    }
                    .setNegativeButton("取消", null)
                    .show()
            }
        }
        root.addView(uninstallAllBtn, lp(top = 8))

        val scroll = ScrollView(this).apply { addView(root) }
        setContentView(scroll)

        refreshUi()
        refreshPcStatus()
        observeInstallState()
    }

    override fun onSupportNavigateUp(): Boolean {
        finish()
        return true
    }

    override fun onDestroy() {
        releasePreviewPlayer()
        scope.cancel()
        super.onDestroy()
    }

    private fun releasePreviewPlayer() {
        runCatching {
            previewPlayer?.let {
                if (it.isPlaying) it.stop()
                it.release()
            }
        }
        previewPlayer = null
        runCatching { previewTempFile?.delete() }
        previewTempFile = null
    }

    private fun isActivityAlive(): Boolean = !isFinishing && !isDestroyed

    private var lastObservedInstalling: Boolean? = null

    private fun observeInstallState() {
        scope.launch {
            VoiceModelPluginStore.installState.collectLatest { st ->
                if (!isActivityAlive()) return@collectLatest
                val stateTransition = lastObservedInstalling != st.active
                lastObservedInstalling = st.active
                if (st.active) {
                    progressContainer.visibility = View.VISIBLE
                    if (st.bytesTotal > 0L) {
                        progressBar.isIndeterminate = false
                        val pct = ((st.bytesDone * 100L) / st.bytesTotal).toInt().coerceIn(0, 100)
                        progressBar.progress = pct
                        val doneMB = st.bytesDone / (1024.0 * 1024.0)
                        val totMB = st.bytesTotal / (1024.0 * 1024.0)
                        progressLabel.text = String.format("%s · %d%% (%.1f / %.1f MB)", st.stage, pct, doneMB, totMB)
                    } else {
                        progressBar.isIndeterminate = true
                        progressLabel.text = st.stage
                    }
                    if (stateTransition) refreshUi()
                } else {
                    progressContainer.visibility = View.GONE
                    if (st.completedPackId.isNotEmpty()) {
                        VoiceModelPluginStore.clearInstallFeedback()
                        Toast.makeText(this@VoicePluginSettingsActivity, "✅ 模型校验并安装完成，输入框通话按钮已解锁", Toast.LENGTH_LONG).show()
                    } else if (st.errorMessage.isNotEmpty()) {
                        val errMsg = st.errorMessage
                        VoiceModelPluginStore.clearInstallFeedback()
                        if (isActivityAlive()) {
                            AlertDialog.Builder(this@VoicePluginSettingsActivity)
                                .setTitle("模型安装失败")
                                .setMessage(errMsg)
                                .setPositiveButton("知道了", null)
                                .show()
                        }
                    }
                    if (stateTransition || st.completedPackId.isNotEmpty() || st.errorMessage.isNotEmpty()) {
                        refreshUi()
                    }
                }
            }
        }
    }

    private fun showRenameDialog() {
        val current = VoiceModelPluginStore.getAssistantName(this)
        val input = EditText(this).apply {
            setText(current)
            hint = "默认 9527（最多 16 字，留空恢复默认）"
            setSelection(text.length)
        }
        if (!isActivityAlive()) return
        AlertDialog.Builder(this)
            .setTitle("自定义语音助手代号/名字")
            .setMessage("对话界面、通知栏与语音自我介绍都会使用这个名字。")
            .setView(input)
            .setPositiveButton("保存") { _, _ ->
                VoiceModelPluginStore.setAssistantName(this, input.text.toString())
                if (VoiceSessionService.isRunning()) {
                    VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
                }
                refreshUi()
                Toast.makeText(this, "已设为：${VoiceModelPluginStore.getAssistantName(this)}", Toast.LENGTH_SHORT).show()
            }
            .setNeutralButton("恢复 9527") { _, _ ->
                VoiceModelPluginStore.setAssistantName(this, VoiceModelPluginStore.DEFAULT_ASSISTANT_NAME)
                if (VoiceSessionService.isRunning()) {
                    VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
                }
                refreshUi()
            }
            .setNegativeButton("取消", null)
            .show()
    }

    private fun showVoiceSelectDialog() {
        val options = VoiceModelPluginStore.TTS_VOICE_OPTIONS
        val labels = options.map { it.label }.toTypedArray()
        val curId = VoiceModelPluginStore.getTtsVoice(this)
        val checked = options.indexOfFirst { it.id == curId }.coerceAtLeast(0)
        if (!isActivityAlive()) return
        AlertDialog.Builder(this)
            .setTitle("选择播报音色（默认女声）")
            .setSingleChoiceItems(labels, checked) { dlg, which ->
                val chosen = options[which]
                VoiceModelPluginStore.setTtsVoice(this, chosen.id)
                if (VoiceSessionService.isRunning()) {
                    VoiceSessionService.sendCommand(this, VoiceSessionService.ACTION_REFRESH_PREFS)
                }
                refreshUi()
                Toast.makeText(this, "已切换为 ${chosen.shortLabel}", Toast.LENGTH_SHORT).show()
                dlg.dismiss()
            }
            .setNegativeButton("取消", null)
            .show()
    }

    private fun previewSelectedVoice() {
        val name = VoiceModelPluginStore.getAssistantName(this)
        val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this)
        previewVoiceBtn.isEnabled = false
        previewVoiceBtn.text = "正在合成试听语音..."
        scope.launch {
            val bytes = withContext(Dispatchers.IO) {
                runCatching {
                    AgyChatApp.instance.api.synthesizeVoiceTts(
                        text = "你好，我是$name，现在可以直接自然对话了，有什么想法随时说。",
                        voice = voiceOpt.id,
                        rate = "+5%"
                    )
                }
            }
            if (!isActivityAlive()) return@launch
            previewVoiceBtn.isEnabled = true
            previewVoiceBtn.text = "🔊 试听当前自然人声"
            bytes.onFailure { e ->
                Toast.makeText(this@VoicePluginSettingsActivity, "试听失败：${e.message ?: "请检查电脑端连接"}", Toast.LENGTH_LONG).show()
            }.onSuccess { mp3 ->
                releasePreviewPlayer()
                val prepared = withContext(Dispatchers.IO) {
                    var localMp: MediaPlayer? = null
                    var tmpFile: File? = null
                    try {
                        val f = File(cacheDir, "voice_preview_${System.currentTimeMillis()}.mp3")
                        f.writeBytes(mp3)
                        tmpFile = f
                        val mp = MediaPlayer()
                        localMp = mp
                        mp.apply {
                            setAudioAttributes(
                                AudioAttributes.Builder()
                                    .setUsage(AudioAttributes.USAGE_MEDIA)
                                    .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                                    .build()
                            )
                            setDataSource(f.absolutePath)
                            prepare()
                        }
                        Result.success(Pair(mp, f))
                    } catch (e: Throwable) {
                        runCatching { localMp?.release() }
                        runCatching { tmpFile?.delete() }
                        Result.failure(e)
                    }
                }
                if (!isActivityAlive()) {
                    prepared.onSuccess { (mp, f) ->
                        runCatching { mp.release() }
                        runCatching { f.delete() }
                    }
                    return@launch
                }
                prepared.onFailure { e ->
                    Toast.makeText(this@VoicePluginSettingsActivity, "播放试听失败：${e.message}", Toast.LENGTH_SHORT).show()
                }.onSuccess { (mp, f) ->
                    previewTempFile = f
                    previewPlayer = mp
                    mp.setOnCompletionListener { releasePreviewPlayer() }
                    mp.setOnErrorListener { _, _, _ ->
                        releasePreviewPlayer()
                        true
                    }
                    mp.start()
                }
            }
        }
    }

    private fun showImportAgentPicker() {
        pcStatusText.text = "正在扫描电脑上可用的 Agent 配置源（pi / Claude / Codex）..."
        scope.launch {
            val res = withContext(Dispatchers.IO) {
                runCatching { AgyChatApp.instance.api.fetchVoiceAgentProfiles() }
            }
            res.onFailure { e ->
                pcStatusText.text = "⚠ 扫描配置源失败：${e.message ?: "请先连接 POC 服务端"}"
                Toast.makeText(this@VoicePluginSettingsActivity, "扫描失败：${e.message}", Toast.LENGTH_LONG).show()
            }.onSuccess { profiles ->
                if (!isActivityAlive()) return@onSuccess
                val available = profiles.filter { it.available }
                if (available.isEmpty()) {
                    val reasons = profiles.joinToString("\n") { "• ${it.label}：${it.reason}" }
                    AlertDialog.Builder(this@VoicePluginSettingsActivity)
                        .setTitle("未检测到可直接导入的 Agent 配置")
                        .setMessage(reasons.ifBlank { "未发现可用的 pi / Claude / Codex 配置文件。" })
                        .setPositiveButton("知道了", null)
                        .show()
                    refreshPcStatus()
                    return@onSuccess
                }
                val labels = available.map { p ->
                    "${p.label}\n模型：${p.model} · 目标：${p.hostLabel}"
                }.toTypedArray()
                AlertDialog.Builder(this@VoicePluginSettingsActivity)
                    .setTitle("选择要一键导入的电脑端 Agent 配置")
                    .setItems(labels) { _, which ->
                        triggerImportFromAgent(available[which].source)
                    }
                    .setNegativeButton("取消") { _, _ -> refreshPcStatus() }
                    .show()
            }
        }
    }

    private fun triggerImportFromAgent(source: String) {
        pcStatusText.text = "正在导入电脑端 $source 配置（全程脱敏，不回传 URL/Key）..."
        scope.launch {
            val result = withContext(Dispatchers.IO) {
                runCatching { AgyChatApp.instance.api.importVoiceConfigFromAgent(source = source) }
            }
            if (!isActivityAlive()) return@launch
            result.onSuccess { st ->
                val prov = if (st.provider.isNotBlank()) " (${st.provider})" else ""
                pcStatusText.text = "✅ 已一键导入电脑端配置并热加载生效\n模型：${st.model}$prov · 协议：${st.apiFormat} · 目标：${st.apiBaseHost}"
                Toast.makeText(this@VoicePluginSettingsActivity, "已一键导入 $source 配置", Toast.LENGTH_SHORT).show()
            }.onFailure { e ->
                pcStatusText.text = "⚠ 一键导入失败：${e.message ?: "请先连接 POC 服务端"}"
                Toast.makeText(this@VoicePluginSettingsActivity, "导入失败：${e.message}", Toast.LENGTH_LONG).show()
            }
        }
    }

    private fun refreshPcStatus() {
        scope.launch {
            val txt = withContext(Dispatchers.IO) {
                runCatching {
                    val st = AgyChatApp.instance.api.fetchVoiceStatus()
                    if (st.enabled) {
                        val prov = if (st.provider.isNotBlank()) " · 来源：${st.provider}" else ""
                        "✅ PC 端语音大脑已就绪\n模型：${st.model}$prov · 协议：${st.apiFormat} · 目标：${st.apiBaseHost}"
                    } else {
                        "⚠ PC 端尚未配置语音模型\n可点击上方「⚡ 一键导入电脑 Agent 配置」直接同步 pi / Claude / Codex 配置。"
                    }
                }.getOrElse { e ->
                    "⚠ 暂未连接到 PC 端（${e.message ?: "请先配对并连接主机"}）\n端侧开源模型仍可提前下载安装。"
                }
            }
            if (!isActivityAlive()) return@launch
            pcStatusText.text = txt
        }
    }

    private fun refreshUi() {
        val assistantName = VoiceModelPluginStore.getAssistantName(this)
        val voiceOpt = VoiceModelPluginStore.getTtsVoiceOption(this)
        personaSummaryText.text = "当前助手名字：$assistantName\n当前播报音色：${voiceOpt.label}"

        val activeId = VoiceModelPluginStore.getActivePackId(this)
        val installedIds = VoiceModelPluginStore.installedPackIds(this)
        val hasInstalled = VoiceModelPluginStore.hasAnyInstalledPack(this)
        val diskMB = VoiceModelPluginStore.totalDiskUsageBytes(this) / (1024.0 * 1024.0)
        val silenceSec = VoiceModelPluginStore.getEouSilenceMs(this) / 1000.0

        pluginStateText.text = if (hasInstalled) {
            String.format("插件状态：已安装（占用 %.1f MB · 思考停顿 %.1fs · 聊天输入框已显示通话按钮）", diskMB, silenceSec)
        } else {
            "插件状态：未安装（0 MB 占用 · 输入框隐藏通话按钮，下载后自动显示）"
        }
        val installing = VoiceModelPluginStore.installState.value.active
        launchCallBtn.text = if (hasInstalled) "✓ 已就绪：返回具体会话点电话图标呼叫 $assistantName" else "下载模型后，在具体会话输入框旁点电话图标通话"
        launchCallBtn.isEnabled = hasInstalled && !installing
        uninstallAllBtn.visibility = if (hasInstalled || diskMB > 0.1) View.VISIBLE else View.GONE

        packsContainer.removeAllViews()
        for (pack in VoiceModelPluginStore.BUILTIN_PACKS) {
            val isInst = pack.id in installedIds
            val isAct = pack.id == activeId && isInst

            val card = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                setPadding(dp(12), dp(10), dp(12), dp(10))
                setBackgroundColor(if (isAct) 0x1A10B981 else 0x1064748B)
            }
            card.addView(TextView(this).apply {
                text = pack.displayName + if (isAct) " [当前激活]" else if (isInst) " [已下载]" else ""
                textSize = 14f
                setTypeface(typeface, Typeface.BOLD)
            })
            card.addView(TextView(this).apply {
                text = "${pack.subtitle}\n下载体积：约 ${pack.totalSizeMB} MB · SHA-256: ${pack.asrArtifact.sha256.take(12)}…"
                textSize = 12f
                alpha = 0.82f
                setPadding(0, dp(3), 0, dp(8))
            })

            val btn = MaterialButton(this).apply {
                text = when {
                    isAct -> "已激活（点击校验重装）"
                    isInst -> "设为当前模型"
                    else -> "下载并安装 (~${pack.totalSizeMB} MB)"
                }
                isEnabled = !installing
                setOnClickListener {
                    if (isInst && !isAct) {
                        VoiceModelPluginStore.setActivePackId(this@VoicePluginSettingsActivity, pack.id)
                        refreshUi()
                        Toast.makeText(this@VoicePluginSettingsActivity, "已切换为 ${pack.displayName}", Toast.LENGTH_SHORT).show()
                    } else {
                        ensurePrivacyConsentThenInstall(pack)
                    }
                }
            }
            card.addView(btn)
            packsContainer.addView(card, lp(bottom = 10))
        }
    }

    private fun ensurePrivacyConsentThenInstall(pack: VoiceModelPluginStore.VoiceModelPack) {
        if (VoiceModelPluginStore.isPrivacyAccepted(this)) {
            startInstallPack(pack)
            return
        }
        if (!isActivityAlive()) return
        AlertDialog.Builder(this)
            .setTitle("语音插件隐私与数据说明")
            .setMessage(
                "您的语音录音全程在手机端侧离线识别，原始音频不会上传至任何服务器；\n\n" +
                    "仅转写后的文字与受控工作区摘要会经由您的 iFlyTerm 加密通道发往您在 PC 端自行配置的 LLM 服务商（如 DeepSeek 或本机 Ollama），自然播报语音经由电脑端合成后加密回传。\n\n" +
                    "模型包将通过 HTTPS 下载并强制通过 SHA-256 完整性校验。"
            )
            .setPositiveButton("已知晓，开始下载") { _, _ ->
                VoiceModelPluginStore.setPrivacyAccepted(this, true)
                startInstallPack(pack)
            }
            .setNegativeButton("取消", null)
            .show()
    }

    private fun startInstallPack(pack: VoiceModelPluginStore.VoiceModelPack) {
        VoiceModelPluginStore.startBackgroundInstall(this, pack)
    }

    private fun showMirrorDialog() {
        val input = EditText(this).apply {
            setText(VoiceModelPluginStore.getMirrorPrefix(this@VoicePluginSettingsActivity))
            hint = "https://gh-proxy.org/ （留空直连 GitHub）"
        }
        if (!isActivityAlive()) return
        AlertDialog.Builder(this)
            .setTitle("模型下载 HTTPS 镜像加速前缀")
            .setMessage("无论经由哪条镜像下载，所有模型文件均强制通过内置官方 SHA-256 校验，拒绝任何篡改。")
            .setView(input)
            .setPositiveButton("保存") { _, _ ->
                runCatching {
                    VoiceModelPluginStore.setMirrorPrefix(this, input.text.toString())
                    Toast.makeText(this, "已保存镜像源设置", Toast.LENGTH_SHORT).show()
                }.onFailure {
                    Toast.makeText(this, it.message ?: "地址无效", Toast.LENGTH_SHORT).show()
                }
            }
            .setNegativeButton("取消", null)
            .show()
    }

    private fun showEouSilenceDialog() {
        val options = arrayOf("0.9 秒（极速秒回）", "1.3 秒（流畅对话推荐）", "2.0 秒（边想边说）", "3.0 秒（深度思考不打断）")
        val values = longArrayOf(900L, 1300L, 2000L, 3000L)
        val cur = VoiceModelPluginStore.getEouSilenceMs(this)
        val checked = values.indices.minByOrNull { kotlin.math.abs(values[it] - cur) } ?: 1
        if (!isActivityAlive()) return
        AlertDialog.Builder(this)
            .setTitle("思考停顿容忍时长（防早发）")
            .setSingleChoiceItems(options, checked) { dlg, which ->
                VoiceModelPluginStore.setEouSilenceMs(this, values[which])
                refreshUi()
                dlg.dismiss()
            }
            .setNegativeButton("取消", null)
            .show()
    }

    private fun dp(v: Int): Int = (v * resources.displayMetrics.density).toInt()
    private fun lp(top: Int = 0, bottom: Int = 0) =
        LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            topMargin = dp(top)
            bottomMargin = dp(bottom)
        }
}
