package io.qzz.ifly.agychat

import android.app.Activity
import android.graphics.Typeface
import android.text.Editable
import android.text.TextUtils
import android.text.TextWatcher
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.LinearLayout
import android.widget.SeekBar
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import com.google.android.material.materialswitch.MaterialSwitch
import io.qzz.ifly.agychat.data.AgySoundPack
import io.qzz.ifly.agychat.data.AgySoundPacksPayload
import io.qzz.ifly.agychat.data.OpenPeonPackStore
import io.qzz.ifly.agychat.data.RegistrySoundPack
import io.qzz.ifly.agychat.data.SoundEffectManager
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.Locale
import java.util.concurrent.atomic.AtomicBoolean

/**
 * WeChat-Settings style BottomSheet for configuring mobile voice/sound effects
 * (independent from PC peon-ping playback, supporting PC OpenPeon packs + local cache + audition).
 */
object SoundSettingsSheetHelper {

    fun show(activity: Activity, scope: CoroutineScope) {
        if (activity.isFinishing || activity.isDestroyed) return
        val dp = activity.resources.displayMetrics.density
        val app = AgyChatApp.instance
        val hostId = app.getActiveHostId()
        val hostEpoch = app.currentHostEpoch()
        val reqTag = HostTag(hostId, hostEpoch)

        val showBack = GlobalMoreSheetHelper.willHaveBackParent(activity, "sound_settings")
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        root.addView(
            ThemeHelper.createSheetHeader(
                context = activity,
                title = "手机端语音音效",
                subtitle = "独立于电脑播放：有电脑语音包直接复用，无则可用本机社区语音包",
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(activity) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
            )
        )

        val body = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }

        // 1. Master switch card
        val masterCard = createGroupCard(activity)
        val masterSwitchRow = buildSwitchRow(
            activity = activity,
            title = "启用手机端语音音效",
            subtitle = "关闭后完全静音，不影响电脑端 Hook 音效",
            checked = SoundEffectManager.isEnabled()
        ) { checked ->
            SoundEffectManager.setEnabled(checked)
        }
        masterCard.addView(masterSwitchRow)
        body.addView(masterCard)

        // 2. Volume & playback rules card
        body.addView(ThemeHelper.createFieldLabel(activity, "音量与播放策略"))
        val rulesCard = createGroupCard(activity)

        val volRow = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding((14 * dp).toInt(), (10 * dp).toInt(), (14 * dp).toInt(), (10 * dp).toInt())
        }
        val volTop = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val tvVolLabel = TextView(activity).apply {
            text = "播放音量"
            textSize = 14f
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
        }
        val tvVolPct = TextView(activity).apply {
            text = "${(SoundEffectManager.getVolume() * 100f).toInt()}%"
            textSize = 13f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.accent_blue))
        }
        volTop.addView(tvVolLabel, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        volTop.addView(tvVolPct)
        volRow.addView(volTop)

        val seekVol = SeekBar(activity).apply {
            max = 100
            progress = (SoundEffectManager.getVolume() * 100f).toInt()
            setOnSeekBarChangeListener(object : SeekBar.OnSeekBarChangeListener {
                override fun onProgressChanged(sb: SeekBar?, progress: Int, fromUser: Boolean) {
                    tvVolPct.text = "$progress%"
                    if (fromUser) {
                        SoundEffectManager.setVolume(progress / 100f)
                    }
                }
                override fun onStartTrackingTouch(sb: SeekBar?) = Unit
                override fun onStopTrackingTouch(sb: SeekBar?) = Unit
            })
        }
        volRow.addView(
            seekVol,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (4 * dp).toInt()
            }
        )
        rulesCard.addView(volRow)
        rulesCard.addView(createDivider(activity))
        rulesCard.addView(
            buildSwitchRow(
                activity = activity,
                title = "静音 / 震动时不播放",
                subtitle = "尊重系统响铃模式，避免公共场合意外外放",
                checked = SoundEffectManager.isRespectSilentMode()
            ) { checked ->
                SoundEffectManager.setRespectSilentMode(checked)
            }
        )
        rulesCard.addView(createDivider(activity))
        rulesCard.addView(
            buildSwitchRow(
                activity = activity,
                title = "后台运行时也播放",
                subtitle = "切到后台或锁屏收到事件提醒时同步播报语音",
                checked = SoundEffectManager.isPlayInBackground()
            ) { checked ->
                SoundEffectManager.setPlayInBackground(checked)
            }
        )
        body.addView(rulesCard)

        // 3. Event toggles card
        body.addView(ThemeHelper.createFieldLabel(activity, "触发事件"))
        val eventsCard = createGroupCard(activity)
        val eventDefs = listOf(
            Triple(SoundEffectManager.CAT_COMPLETE, "任务完成 (task.complete)", "AI 本轮思考与执行结束时提醒"),
            Triple(SoundEffectManager.CAT_INPUT_REQUIRED, "等待确认 / 提问 (input.required)", "弹出确认卡片或需要你审批时提醒"),
            Triple(SoundEffectManager.CAT_ERROR, "执行出错 (task.error)", "会话或工具执行异常出错时提醒"),
            Triple(SoundEffectManager.CAT_ACKNOWLEDGE, "开始执行 (task.acknowledge)", "发送指令或 Agent 开始处理时提示")
        )
        eventDefs.forEachIndexed { idx, (cat, title, sub) ->
            if (idx > 0) eventsCard.addView(createDivider(activity))
            eventsCard.addView(
                buildSwitchRow(
                    activity = activity,
                    title = title,
                    subtitle = sub,
                    checked = SoundEffectManager.isCategoryEnabled(cat)
                ) { checked ->
                    SoundEffectManager.setCategoryEnabled(cat, checked)
                }
            )
        }
        eventsCard.addView(createDivider(activity))
        eventsCard.addView(
            buildSwitchRow(
                activity = activity,
                title = "文件下载完成 / 失败",
                subtitle = "下载完成播报完成语音、中断失败播报错误语音（复用当前语音包）",
                checked = SoundEffectManager.isDownloadEventEnabled()
            ) { checked ->
                SoundEffectManager.setDownloadEventEnabled(checked)
            }
        )
        body.addView(eventsCard)

        // 4. Voice packs card (auto + built-in + local standalone packs + PC packs)
        body.addView(ThemeHelper.createFieldLabel(activity, "语音包选择（支持点击试听）"))
        val packsCard = createGroupCard(activity)
        val packsContainer = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        packsCard.addView(packsContainer)
        body.addView(packsCard)

        val btnCommunityStore = MaterialButton(
            activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "在线下载社区语音包（OpenPeon · 不依赖 PC）"
            textSize = 12.5f
        }
        body.addView(
            btnCommunityStore,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (10 * dp).toInt()
            }
        )

        val btnPrecache = MaterialButton(
            activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "预缓存当前语音包到本地（离线秒播）"
            textSize = 12.5f
            visibility = View.GONE
        }
        body.addView(
            btnPrecache,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (6 * dp).toInt()
            }
        )

        var loadedPayload: AgySoundPacksPayload? = SoundEffectManager.getCachedPacks(hostId)
        var pcPacksLoading = loadedPayload == null && hostId.isNotBlank()
        var localPacks: List<AgySoundPack> = emptyList()
        val sheetAlive = AtomicBoolean(true)
        var precachingPackName: String? = null
        var precachingBtnText = ""

        lateinit var renderPacks: (AgySoundPacksPayload?, Boolean) -> Unit

        fun reloadLocalPacksAsync() {
            scope.launch {
                val scanned = withContext(Dispatchers.IO) {
                    OpenPeonPackStore.listLocalPacks(activity)
                }
                if (sheetAlive.get() && sheet.isShowing && !activity.isFinishing && !activity.isDestroyed) {
                    localPacks = scanned
                    renderPacks(loadedPayload, pcPacksLoading)
                }
            }
        }

        btnCommunityStore.setOnClickListener {
            val installedSnapshot = localPacks.map { it.name.lowercase(Locale.US) }.toSet()
            // Keep sound_settings on MenuBackStack so Back from community store returns here and refreshes localPacks!
            showRegistryStoreSheet(
                activity = activity,
                scope = scope,
                initialInstalledNames = installedSnapshot
            ) {}
        }

        renderPacks = { payload, loading ->
            packsContainer.removeAllViews()
            val selected = SoundEffectManager.getSelectedPack()

            fun addSectionTag(label: String) {
                if (packsContainer.childCount > 0) {
                    packsContainer.addView(createDivider(activity))
                }
                packsContainer.addView(TextView(activity).apply {
                    text = label
                    textSize = 11f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                    setPadding((14 * dp).toInt(), (7 * dp).toInt(), (14 * dp).toInt(), (3 * dp).toInt())
                })
            }

            fun addPackOption(
                id: String,
                title: String,
                subtitle: String,
                showPreview: Boolean = true,
                onDelete: (() -> Unit)? = null
            ) {
                if (packsContainer.childCount > 0) {
                    packsContainer.addView(createDivider(activity))
                }
                val isSelected = selected.equals(id, ignoreCase = true)
                val row = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    setPadding((14 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        SoundEffectManager.setSelectedPack(id)
                        renderPacks(loadedPayload, false)
                    }
                }
                val radio = TextView(activity).apply {
                    text = if (isSelected) "●" else "○"
                    textSize = 15f
                    setTextColor(
                        ContextCompat.getColor(
                            activity,
                            if (isSelected) R.color.accent_blue else R.color.text_muted
                        )
                    )
                    setPadding(0, 0, (10 * dp).toInt(), 0)
                }
                row.addView(radio)

                val textCol = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
                textCol.addView(TextView(activity).apply {
                    text = title
                    textSize = 13.5f
                    setTypeface(typeface, if (isSelected) Typeface.BOLD else Typeface.NORMAL)
                    setTextColor(
                        ContextCompat.getColor(
                            activity,
                            if (isSelected) R.color.accent_blue else R.color.text_primary
                        )
                    )
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                })
                if (subtitle.isNotBlank()) {
                    textCol.addView(TextView(activity).apply {
                        text = subtitle
                        textSize = 11.5f
                        setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                        maxLines = 1
                        ellipsize = TextUtils.TruncateAt.END
                    })
                }
                row.addView(textCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

                if (showPreview) {
                    val btnTry = TextView(activity).apply {
                        text = "试听"
                        textSize = 12f
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(ContextCompat.getColor(activity, R.color.accent_blue))
                        setBackgroundResource(R.drawable.bg_badge_version)
                        setPadding((10 * dp).toInt(), (5 * dp).toInt(), (10 * dp).toInt(), (5 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                        setOnClickListener {
                            SoundEffectManager.previewSound(
                                hostId = hostId,
                                hostTag = reqTag,
                                packChoice = id,
                                category = SoundEffectManager.CAT_COMPLETE
                            ) { msg ->
                                if (sheetAlive.get() && sheet.isShowing && !activity.isFinishing && !activity.isDestroyed) {
                                    Toast.makeText(activity, msg, Toast.LENGTH_SHORT).show()
                                }
                            }
                        }
                    }
                    row.addView(btnTry)
                }
                if (onDelete != null) {
                    val btnDel = TextView(activity).apply {
                        text = "删除"
                        textSize = 11.5f
                        setTextColor(ContextCompat.getColor(activity, R.color.status_red))
                        setPadding((8 * dp).toInt(), (5 * dp).toInt(), (4 * dp).toInt(), (5 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                        setOnClickListener { onDelete() }
                    }
                    row.addView(btnDel)
                }
                packsContainer.addView(row)
            }

            val autoSub = when {
                payload != null && payload.available && payload.packs.isNotEmpty() -> {
                    val defName = payload.defaultPack.ifBlank { payload.packs.first().displayName }
                    "优先复用电脑语音包：$defName"
                }
                localPacks.isNotEmpty() ->
                    "电脑无语音包，自动使用本机：${localPacks.first().displayName}"
                loading -> "正在读取电脑已装语音包…"
                else -> "优先电脑语音包，无则回退本机包或内置提示音"
            }
            addPackOption(SoundEffectManager.PACK_AUTO, "自动选择（推荐）", autoSub)
            addPackOption(SoundEffectManager.PACK_BUILTIN, "轻量内置提示音", "无需下载，按事件播放不同短提示音")

            if (localPacks.isNotEmpty()) {
                addSectionTag("手机本地语音包（不依赖 PC · ${localPacks.size}）")
                for (lp in localPacks) {
                    val clipCount = lp.categories.values.sumOf { it.size }
                    val sub = buildString {
                        append("本机持久化 · ").append(lp.name)
                        if (lp.language.isNotBlank()) append(" · ").append(lp.language)
                        append(" · ").append(clipCount).append(" 条语音")
                    }
                    val packId = "${SoundEffectManager.PACK_LOCAL_PREFIX}${lp.name}"
                    addPackOption(packId, lp.displayName, sub, showPreview = true) {
                        val confirmDlg = ThemeHelper.showConfirmSheet(
                            context = activity,
                            title = "删除本机语音包？",
                            message = "将从手机删除「${lp.displayName}」(${lp.name}) 的本地音频文件。",
                            positiveText = "删除",
                            isDangerous = true,
                            onPositive = {
                                scope.launch {
                                    withContext(Dispatchers.IO) {
                                        OpenPeonPackStore.deleteLocalPack(activity, lp.name)
                                    }
                                    if (SoundEffectManager.getSelectedPack().equals(packId, ignoreCase = true)) {
                                        SoundEffectManager.setSelectedPack(SoundEffectManager.PACK_AUTO)
                                        SoundEffectManager.onHostSwitched()
                                    }
                                    reloadLocalPacksAsync()
                                }
                            }
                        )
                        GlobalMoreSheetHelper.showOverlaySheet(activity, confirmDlg)
                    }
                }
            }

            val pcPacks = payload?.packs.orEmpty()
            if (pcPacks.isNotEmpty()) {
                addSectionTag("电脑已装语音包（直接复用 · ${pcPacks.size}）")
                for (p in pcPacks) {
                    val clipCount = p.categories.values.sumOf { it.size }
                    val sub = buildString {
                        append(p.name)
                        if (p.language.isNotBlank()) append(" · ").append(p.language)
                        append(" · ").append(clipCount).append(" 条语音")
                    }
                    addPackOption(p.name, p.displayName, sub)
                }
            }

            val activePcPack: AgySoundPack? = if (payload != null && payload.available &&
                selected != SoundEffectManager.PACK_BUILTIN &&
                !selected.startsWith(SoundEffectManager.PACK_LOCAL_PREFIX)
            ) {
                if (selected == SoundEffectManager.PACK_AUTO) {
                    payload.packs.firstOrNull { it.name.equals(payload.defaultPack, ignoreCase = true) }
                        ?: payload.packs.firstOrNull()
                } else {
                    payload.packs.firstOrNull { it.name.equals(selected, ignoreCase = true) }
                }
            } else {
                null
            }
            if (activePcPack != null) {
                btnPrecache.visibility = View.VISIBLE
                val busy = precachingPackName != null
                btnPrecache.isEnabled = !busy
                btnPrecache.text = if (busy && precachingBtnText.isNotEmpty()) {
                    precachingBtnText
                } else {
                    "预缓存电脑包「${activePcPack.displayName}」到本地"
                }
                btnPrecache.setOnClickListener {
                    if (precachingPackName != null) return@setOnClickListener
                    precachingPackName = activePcPack.name
                    precachingBtnText = "正在缓存语音包…"
                    btnPrecache.isEnabled = false
                    btnPrecache.text = precachingBtnText
                    SoundEffectManager.precachePack(
                        hostId = hostId,
                        hostTag = reqTag,
                        pack = activePcPack,
                        isCancelled = { !sheetAlive.get() },
                        onProgress = { done, total ->
                            if (sheetAlive.get() && sheet.isShowing && precachingPackName == activePcPack.name) {
                                precachingBtnText = "正在缓存 ($done/$total)…"
                                btnPrecache.text = precachingBtnText
                            }
                        },
                        onFinished = { ok, failed ->
                            if (precachingPackName == activePcPack.name) {
                                precachingPackName = null
                                precachingBtnText = ""
                            }
                            if (sheetAlive.get() && sheet.isShowing && !activity.isFinishing && !activity.isDestroyed) {
                                renderPacks(loadedPayload, false)
                                val msg = if (failed == 0) "已缓存 $ok 条语音到本地" else "已缓存 $ok 条（$failed 条失败）"
                                Toast.makeText(activity, msg, Toast.LENGTH_SHORT).show()
                            }
                        }
                    )
                }
            } else {
                btnPrecache.visibility = View.GONE
            }
        }

        renderPacks(loadedPayload, pcPacksLoading)
        reloadLocalPacksAsync()

        val maxH = (activity.resources.displayMetrics.heightPixels * 0.74f).toInt()
        val scroll = MaxHeightScrollView(activity, maxH).apply {
            isVerticalScrollBarEnabled = false
            addView(body)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        var fetchJob: Job? = null
        if (hostId.isNotBlank()) {
            fetchJob = scope.launch {
                try {
                    val fresh = withContext(Dispatchers.IO) {
                        app.api.fetchSoundPacks(refresh = false, hostTag = reqTag)
                    }
                    if (!sheet.isShowing || activity.isFinishing || activity.isDestroyed ||
                        app.getActiveHostId() != reqTag.hostId || app.currentHostEpoch() != reqTag.epoch
                    ) {
                        return@launch
                    }
                    SoundEffectManager.putCachedPacks(hostId, fresh)
                    loadedPayload = fresh
                    pcPacksLoading = false
                    renderPacks(fresh, false)
                } catch (e: CancellationException) {
                    throw e
                } catch (_: Throwable) {
                    pcPacksLoading = false
                    if (sheet.isShowing && !activity.isFinishing && !activity.isDestroyed) {
                        renderPacks(loadedPayload, false)
                    }
                }
            }
        }

        sheet.setContentView(root)
        val switchListener = object : HostSwitchListener {
            override fun onHostSwitched(newHostId: String, newEpoch: Long) {
                if (sheet.isShowing) runCatching { sheet.dismiss() }
            }
        }
        val owner = activity as? LifecycleOwner
        val observer = owner?.let {
            object : DefaultLifecycleObserver {
                override fun onDestroy(owner: LifecycleOwner) {
                    if (sheet.isShowing) runCatching { sheet.dismiss() }
                }
            }
        }
        val cleanup = {
            sheetAlive.set(false)
            fetchJob?.cancel()
            app.removeHostSwitchListener(switchListener)
            if (owner != null && observer != null) {
                owner.lifecycle.removeObserver(observer)
            }
        }
        app.addHostSwitchListener(switchListener)
        if (owner != null && observer != null) {
            owner.lifecycle.addObserver(observer)
        }
        sheet.setOnDismissListener { cleanup() }
        if (!GlobalMoreSheetHelper.pushPageAndShow(
                activity = activity,
                routeKey = "sound_settings",
                dialog = sheet,
                reopenSelf = { show(activity, scope) }
            )
        ) {
            cleanup()
        }
    }

    /**
     * Searchable OpenPeon community pack browser allowing standalone installation directly on Android.
     */
    private fun showRegistryStoreSheet(
        activity: Activity,
        scope: CoroutineScope,
        initialInstalledNames: Set<String>,
        onInstalledChanged: () -> Unit
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        val dp = activity.resources.displayMetrics.density
        val showBack = GlobalMoreSheetHelper.willHaveBackParent(activity, "sound_registry_store")
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        root.addView(
            ThemeHelper.createSheetHeader(
                context = activity,
                title = "OpenPeon 社区语音包库",
                subtitle = "直接下载到手机本地持久化保存，无需在电脑安装任何 Hook",
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(activity) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
            )
        )

        val (searchBox, etSearch) = ThemeHelper.createClearableSearchBox(activity, "搜索语音包（如 peon / glados / sc / zh…）")
        root.addView(
            searchBox,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (8 * dp).toInt()
            }
        )

        val statusRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((2 * dp).toInt(), 0, (2 * dp).toInt(), (8 * dp).toInt())
        }
        val tvStatus = TextView(activity).apply {
            text = "正在加载 OpenPeon 社区语音包目录…"
            textSize = 12f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
        }
        val btnRetry = TextView(activity).apply {
            text = "重试"
            textSize = 12f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.accent_blue))
            setBackgroundResource(R.drawable.bg_badge_version)
            setPadding((10 * dp).toInt(), (4 * dp).toInt(), (10 * dp).toInt(), (4 * dp).toInt())
            isClickable = true
            isFocusable = true
            visibility = View.GONE
        }
        statusRow.addView(tvStatus, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        statusRow.addView(btnRetry)
        root.addView(statusRow)

        val listBox = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        val maxH = (activity.resources.displayMetrics.heightPixels * 0.56f).toInt()
        val scroll = MaxHeightScrollView(activity, maxH).apply {
            isVerticalScrollBarEnabled = true
            addView(listBox)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        val sheetAlive = AtomicBoolean(true)
        var allEntries: List<RegistrySoundPack> = emptyList()
        val installedNames = initialInstalledNames.toMutableSet()
        var installingName: String? = null
        var installingProgress = ""
        var activeDownloadJob: Job? = null
        var indexJob: Job? = null
        val actionViews = HashMap<String, TextView>()

        fun formatSize(bytes: Long): String {
            return when {
                bytes <= 0L -> ""
                bytes >= 1024L * 1024L -> String.format(Locale.US, "%.1f MB", bytes / (1024.0 * 1024.0))
                else -> "${(bytes / 1024L).coerceAtLeast(1L)} KB"
            }
        }

        lateinit var renderList: (String) -> Unit

        renderList = render@{ rawQuery ->
            listBox.removeAllViews()
            actionViews.clear()
            val q = rawQuery.trim().lowercase(Locale.ROOT)
            val allMatched = if (q.isEmpty()) {
                allEntries
            } else {
                allEntries.filter {
                    it.name.lowercase(Locale.ROOT).contains(q) ||
                        it.displayName.lowercase(Locale.ROOT).contains(q) ||
                        it.description.lowercase(Locale.ROOT).contains(q) ||
                        it.language.lowercase(Locale.ROOT).contains(q)
                }
            }
            val matched = allMatched.take(60)

            if (allEntries.isNotEmpty()) {
                tvStatus.text = when {
                    q.isEmpty() && allEntries.size > 60 ->
                        "共 ${allEntries.size} 套社区语音包（已置顶精选前 60 套，可输入关键字检索）"
                    q.isEmpty() ->
                        "共 ${allEntries.size} 套社区语音包"
                    allMatched.size > 60 ->
                        "搜索 \"$q\" 命中 ${allMatched.size} 套（显示前 60 套）"
                    else ->
                        "搜索 \"$q\" 匹配 ${matched.size} 套语音包"
                }
            }

            if (matched.isEmpty() && allEntries.isNotEmpty()) {
                listBox.addView(TextView(activity).apply {
                    text = "未找到匹配的语音包，试试输入 peon / glados / sc / dota2 / zh"
                    textSize = 12.5f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                    setPadding((4 * dp).toInt(), (12 * dp).toInt(), (4 * dp).toInt(), (12 * dp).toInt())
                })
                return@render
            }

            for (entry in matched) {
                val lowerName = entry.name.lowercase(Locale.US)
                val isInstalled = installedNames.contains(lowerName)
                val isThisInstalling = installingName.equals(entry.name, ignoreCase = true)
                val card = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    setBackgroundResource(R.drawable.bg_option_normal)
                    setPadding((12 * dp).toInt(), (9 * dp).toInt(), (10 * dp).toInt(), (9 * dp).toInt())
                }
                val infoCol = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
                infoCol.addView(TextView(activity).apply {
                    text = entry.displayName
                    textSize = 13.5f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                })
                val meta = buildString {
                    append(entry.name)
                    if (entry.language.isNotBlank()) append(" · ").append(entry.language)
                    if (entry.soundCount > 0) append(" · ").append(entry.soundCount).append(" 条")
                    val sz = formatSize(entry.totalSizeBytes)
                    if (sz.isNotEmpty()) append(" · ").append(sz)
                }
                infoCol.addView(TextView(activity).apply {
                    text = meta
                    textSize = 11.5f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                })
                if (entry.description.isNotBlank()) {
                    infoCol.addView(TextView(activity).apply {
                        text = entry.description
                        textSize = 11f
                        setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                        maxLines = 1
                        ellipsize = TextUtils.TruncateAt.END
                        setPadding(0, (2 * dp).toInt(), 0, 0)
                    })
                }
                card.addView(infoCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = (8 * dp).toInt()
                })

                val btnAction = TextView(activity).apply {
                    text = when {
                        isThisInstalling -> installingProgress.ifBlank { "下载中…" }
                        isInstalled -> "已安装 · 选用"
                        else -> "下载"
                    }
                    textSize = 12f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(
                        ContextCompat.getColor(
                            activity,
                            when {
                                isThisInstalling -> R.color.text_muted
                                isInstalled -> R.color.status_green
                                else -> R.color.accent_blue
                            }
                        )
                    )
                    setBackgroundResource(R.drawable.bg_badge_version)
                    setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt())
                    isClickable = installingName == null
                    isFocusable = true
                    alpha = if (installingName != null && !isThisInstalling) 0.45f else 1f
                    setOnClickListener {
                        if (installingName != null) return@setOnClickListener
                        if (isInstalled) {
                            SoundEffectManager.setSelectedPack("${SoundEffectManager.PACK_LOCAL_PREFIX}$lowerName")
                            onInstalledChanged()
                            val hint = if (!SoundEffectManager.isEnabled()) "（请开启顶部总开关生效）" else ""
                            Toast.makeText(activity, "已切换为本机语音包：${entry.displayName}$hint", Toast.LENGTH_SHORT).show()
                            if (GlobalMoreSheetHelper.canGoBack(activity)) {
                                GlobalMoreSheetHelper.navigateBack(activity)
                            } else {
                                GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
                            }
                            return@setOnClickListener
                        }
                        installingName = entry.name
                        installingProgress = "准备中…"
                        renderList(etSearch.text?.toString().orEmpty())
                        activeDownloadJob?.cancel()
                        activeDownloadJob = scope.launch {
                            try {
                                val res = withContext(Dispatchers.IO) {
                                    OpenPeonPackStore.installPackFromRegistry(
                                        context = activity,
                                        entry = entry,
                                        isCancelled = { !sheetAlive.get() },
                                        onProgress = { done, total ->
                                            activity.runOnUiThread {
                                                if (sheetAlive.get() && sheet.isShowing && installingName == entry.name) {
                                                    installingProgress = "$done/$total"
                                                    actionViews[lowerName]?.text = installingProgress
                                                }
                                            }
                                        }
                                    )
                                }
                                if (!sheetAlive.get() || activity.isFinishing || activity.isDestroyed) return@launch
                                installedNames.add(lowerName)
                                installingName = null
                                installingProgress = ""
                                SoundEffectManager.setSelectedPack("${SoundEffectManager.PACK_LOCAL_PREFIX}$lowerName")
                                onInstalledChanged()
                                renderList(etSearch.text?.toString().orEmpty())
                                val hint = if (!SoundEffectManager.isEnabled()) "，请开启顶部总开关生效" else ""
                                Toast.makeText(
                                    activity,
                                    "已安装并启用「${res.pack.displayName}」(${res.downloadedCount} 条语音$hint)",
                                    Toast.LENGTH_SHORT
                                ).show()
                            } catch (e: CancellationException) {
                                throw e
                            } catch (t: Throwable) {
                                if (!sheetAlive.get() || activity.isFinishing || activity.isDestroyed) return@launch
                                installingName = null
                                installingProgress = ""
                                renderList(etSearch.text?.toString().orEmpty())
                                Toast.makeText(activity, "下载失败：${t.message}", Toast.LENGTH_LONG).show()
                            }
                        }
                    }
                }
                actionViews[lowerName] = btnAction
                card.addView(btnAction)
                listBox.addView(
                    card,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (6 * dp).toInt()
                    }
                )
            }
        }

        fun loadRegistry(force: Boolean) {
            btnRetry.visibility = View.GONE
            tvStatus.text = "正在加载 OpenPeon 社区语音包目录…"
            indexJob?.cancel()
            indexJob = scope.launch {
                try {
                    val (list, localInstalled) = withContext(Dispatchers.IO) {
                        val locals = OpenPeonPackStore.listLocalPacks(activity).map { it.name.lowercase(Locale.US) }
                        val reg = OpenPeonPackStore.fetchRegistryIndex(
                            forceRefresh = force,
                            isCancelled = { !sheetAlive.get() }
                        )
                        reg to locals
                    }
                    if (!sheetAlive.get() || !sheet.isShowing || activity.isFinishing || activity.isDestroyed) return@launch
                    installedNames.clear()
                    installedNames.addAll(localInstalled)
                    allEntries = list
                    renderList(etSearch.text?.toString().orEmpty())
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (sheetAlive.get() && sheet.isShowing && !activity.isFinishing && !activity.isDestroyed) {
                        tvStatus.text = "拉取社区目录失败：${t.message}"
                        btnRetry.visibility = View.VISIBLE
                    }
                }
            }
        }

        btnRetry.setOnClickListener { loadRegistry(force = true) }

        etSearch.addTextChangedListener(object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                renderList(s?.toString().orEmpty())
            }
        })

        loadRegistry(force = false)

        sheet.setContentView(root)
        val owner = activity as? LifecycleOwner
        val observer = owner?.let {
            object : DefaultLifecycleObserver {
                override fun onDestroy(owner: LifecycleOwner) {
                    if (sheet.isShowing) runCatching { sheet.dismiss() }
                }
            }
        }
        val cleanup = {
            sheetAlive.set(false)
            indexJob?.cancel()
            activeDownloadJob?.cancel()
            if (owner != null && observer != null) {
                owner.lifecycle.removeObserver(observer)
            }
        }
        if (owner != null && observer != null) {
            owner.lifecycle.addObserver(observer)
        }
        sheet.setOnDismissListener { cleanup() }
        if (!GlobalMoreSheetHelper.pushPageAndShow(
                activity = activity,
                routeKey = "sound_registry_store",
                dialog = sheet,
                reopenSelf = { showRegistryStoreSheet(activity, scope, initialInstalledNames, onInstalledChanged) }
            )
        ) {
            cleanup()
            return null
        }
        return sheet
    }

    private fun createGroupCard(activity: Activity): LinearLayout {
        return LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_settings_group)
            clipToOutline = true
        }
    }

    private fun createDivider(activity: Activity): View {
        val dp = activity.resources.displayMetrics.density
        return View(activity).apply {
            setBackgroundColor(ContextCompat.getColor(activity, R.color.border_subtle))
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 1).apply {
                marginStart = (14 * dp).toInt()
            }
        }
    }

    private fun buildSwitchRow(
        activity: Activity,
        title: String,
        subtitle: String,
        checked: Boolean,
        onToggle: (Boolean) -> Unit
    ): LinearLayout {
        val dp = activity.resources.displayMetrics.density
        val row = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((14 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
        }
        val col = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        col.addView(TextView(activity).apply {
            text = title
            textSize = 14f
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
        })
        if (subtitle.isNotBlank()) {
            col.addView(TextView(activity).apply {
                text = subtitle
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            })
        }
        row.addView(col, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
            marginEnd = (10 * dp).toInt()
        })
        val sw = MaterialSwitch(activity).apply {
            isChecked = checked
            setOnCheckedChangeListener { _, isChecked -> onToggle(isChecked) }
        }
        row.addView(sw)
        row.setOnClickListener { sw.toggle() }
        return row
    }
}
