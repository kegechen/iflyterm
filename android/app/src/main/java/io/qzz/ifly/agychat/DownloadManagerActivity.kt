package io.qzz.ifly.agychat

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.graphics.Outline
import android.graphics.Paint
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.view.Gravity
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.view.ViewOutlineProvider
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.annotation.ColorRes
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.recyclerview.widget.DiffUtil
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.RecyclerView
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import io.qzz.ifly.agychat.data.ApkInspectResult
import io.qzz.ifly.agychat.data.ApkInspector
import io.qzz.ifly.agychat.data.ApkInstallComparison
import io.qzz.ifly.agychat.data.AppUpdateManager
import io.qzz.ifly.agychat.data.DownloadTask
import io.qzz.ifly.agychat.data.DownloadTaskStore
import io.qzz.ifly.agychat.data.HostStore
import io.qzz.ifly.agychat.data.ReleaseUpdateInfo
import io.qzz.ifly.agychat.databinding.ActivityDownloadsBinding
import io.qzz.ifly.agychat.databinding.ItemDownloadTaskBinding
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.File

class DownloadManagerActivity : AppCompatActivity() {
    companion object {
        const val EXTRA_HIGHLIGHT_TASK_ID = "highlight_task_id"
    }

    private lateinit var binding: ActivityDownloadsBinding
    private lateinit var adapter: DownloadTaskAdapter
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)
    private val inFlightInspectKeys = HashSet<String>()
    private val fileAvailabilityMap = HashMap<String, Boolean>()
    private val inFlightAvailabilityKeys = HashSet<String>()
    private var apkDetailSheet: BottomSheetDialog? = null
    private var apkDetailTaskId: String = ""
    private var pendingOpenDetailTaskId: String = ""
    private var apkDetailShaJob: Job? = null
    private var apkDetailRefreshFn: ((DownloadTask, ApkInspectResult) -> Unit)? = null

    private val storeListener: () -> Unit = {
        if (!isFinishing && !isDestroyed) {
            refreshList()
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        WindowCompat.setDecorFitsSystemWindows(window, false)
        ThemeHelper.applySystemBars(this)
        binding = ActivityDownloadsBinding.inflate(layoutInflater)
        setContentView(binding.root)

        val baseTop = binding.appBarDownloads.paddingTop
        val baseListBottom = binding.rvDownloads.paddingBottom
        ViewCompat.setOnApplyWindowInsetsListener(binding.rootDownloads) { _, insets ->
            val bars = insets.getInsets(
                WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout()
            )
            binding.appBarDownloads.setPadding(
                binding.appBarDownloads.paddingLeft,
                baseTop + bars.top,
                binding.appBarDownloads.paddingRight,
                binding.appBarDownloads.paddingBottom
            )
            binding.rvDownloads.setPadding(
                binding.rvDownloads.paddingLeft,
                binding.rvDownloads.paddingTop,
                binding.rvDownloads.paddingRight,
                baseListBottom + bars.bottom
            )
            WindowInsetsCompat.CONSUMED
        }
        ViewCompat.requestApplyInsets(binding.rootDownloads)

        DownloadTaskStore.init(this)

        adapter = DownloadTaskAdapter(
            onPause = { task -> DownloadTaskStore.pause(this, task.id) },
            onResume = { task -> handleResumeClick(task) },
            onPrimaryCompleted = { task -> openCompletedPrimary(task) },
            onOpenExternal = { task -> openExternal(task) },
            onOpenApkDetail = { task, info -> openApkDetail(task, info) },
            onOpenReleasePage = { task -> openReleasePage(task) },
            onRedownloadDeleted = { task -> handleRedownloadDeleted(task) },
            onDelete = { task, fileMissing -> confirmDelete(task, fileMissing) }
        )
        binding.rvDownloads.layoutManager = LinearLayoutManager(this)
        binding.rvDownloads.adapter = adapter
        binding.rvDownloads.itemAnimator = null

        binding.btnDownloadsBack.setOnClickListener { finish() }
        binding.btnClearCompleted.setOnClickListener {
            confirmClearCompleted()
        }
        binding.btnDownloadsMore.setOnClickListener {
            GlobalMoreSheetHelper.show(
                context = this,
                scope = scope,
                pageSubtitle = "下载管理 · 本地文件与设置",
                pageGroups = listOf(
                    GlobalMoreSheetHelper.MenuGroup(
                        title = "下载管理",
                        items = listOf(
                            GlobalMoreSheetHelper.MenuItem.Action(
                                title = "清理已完成记录",
                                subtitle = "仅清除列表记录，不删除本地文件"
                            ) { confirmClearCompleted() }
                        )
                    )
                ),
                includeDownloadsShortcut = false,
                routeKey = "more_downloads",
                isRoot = true
            )
        }

        refreshList()
    }

    private fun confirmClearCompleted() {
        ThemeHelper.showConfirmSheet(
            context = this,
            title = "清理已完成记录？",
            message = "仅清除列表中的已完成记录，不会删除手机上已保存的文件。",
            positiveText = "清理记录",
            onPositive = { DownloadTaskStore.clearCompleted(this) }
        )
    }

    override fun onStart() {
        super.onStart()
        DownloadTaskStore.addListener(storeListener)
        refreshList()
    }

    private fun availabilityKey(task: DownloadTask): String {
        val pub = if (task.sourceType != DownloadTask.SOURCE_APP_UPDATE) task.publicUri else ""
        return "${task.id}|${task.localPath}|$pub|${task.completedAt}"
    }

    private fun markFileMissingAndRefresh(task: DownloadTask) {
        val key = availabilityKey(task)
        fileAvailabilityMap[key] = false
        if (task.localPath.isNotBlank()) {
            ApkInspector.invalidateByPath(task.localPath)
        }
        if (task.sourceType != DownloadTask.SOURCE_APP_UPDATE && task.publicUri.isNotBlank()) {
            ApkInspector.invalidateByPublicUri(task.publicUri)
        }
        refreshList()
        refreshOpenApkDetailSheetIfNeeded()
    }

    override fun onResume() {
        super.onResume()
        scope.launch {
            val appCtx = applicationContext
            val apkChanged = runCatching { ApkInspector.refreshCachedStates(appCtx) }
                .getOrDefault(false)
            val completedTasks = DownloadTaskStore.listTasks()
                .filter { it.status == DownloadTask.STATUS_COMPLETED }
            val freshAvail = withContext(Dispatchers.IO) {
                completedTasks.associate { task ->
                    availabilityKey(task) to DownloadTaskStore.isLocalFileAvailable(appCtx, task)
                }
            }
            if (isFinishing || isDestroyed) return@launch
            var availChanged = false
            val validKeys = freshAvail.keys
            val staleKeys = fileAvailabilityMap.keys.filter { it !in validKeys }
            for (k in staleKeys) {
                fileAvailabilityMap.remove(k)
            }
            for ((k, v) in freshAvail) {
                if (fileAvailabilityMap[k] != v) {
                    fileAvailabilityMap[k] = v
                    availChanged = true
                }
            }
            if (apkChanged || availChanged) {
                refreshList()
                refreshOpenApkDetailSheetIfNeeded()
            }
        }
    }

    override fun onStop() {
        DownloadTaskStore.removeListener(storeListener)
        super.onStop()
    }

    override fun onDestroy() {
        apkDetailShaJob?.cancel()
        apkDetailShaJob = null
        apkDetailRefreshFn = null
        apkDetailTaskId = ""
        pendingOpenDetailTaskId = ""
        apkDetailSheet?.dismiss()
        apkDetailSheet = null
        scope.cancel()
        super.onDestroy()
    }

    private fun refreshList() {
        val list = DownloadTaskStore.listTasks()
        val rows = ArrayList<DownloadRow>(list.size)
        val toInspect = ArrayList<DownloadTask>()
        val toCheckAvailability = ArrayList<DownloadTask>()
        for (task in list) {
            val isCompleted = task.status == DownloadTask.STATUS_COMPLETED
            val availKey = if (isCompleted) availabilityKey(task) else ""
            val cachedAvail = if (isCompleted) fileAvailabilityMap[availKey] else null
            if (isCompleted && cachedAvail == null && inFlightAvailabilityKeys.add(availKey)) {
                toCheckAvailability.add(task)
            }

            if (ApkInspector.isInspectableApkTask(task)) {
                val key = ApkInspector.memoryCacheKey(task)
                val cached = ApkInspector.getCached(key)
                val missing = cachedAvail == false || cached?.fileMissing == true
                rows.add(DownloadRow(task, cached, fileMissing = missing))
                if (cached == null && cachedAvail != false && inFlightInspectKeys.add(key)) {
                    toInspect.add(task)
                }
            } else {
                val missing = isCompleted && cachedAvail == false
                rows.add(DownloadRow(task, null, fileMissing = missing))
            }
        }
        adapter.submit(rows)

        if (toCheckAvailability.isNotEmpty()) {
            val appCtx = applicationContext
            scope.launch {
                val results = try {
                    withContext(Dispatchers.IO) {
                        toCheckAvailability.associate { task ->
                            availabilityKey(task) to DownloadTaskStore.isLocalFileAvailable(appCtx, task)
                        }
                    }
                } finally {
                    for (task in toCheckAvailability) {
                        inFlightAvailabilityKeys.remove(availabilityKey(task))
                    }
                }
                if (isFinishing || isDestroyed) return@launch
                var changed = false
                for ((k, v) in results) {
                    if (fileAvailabilityMap[k] != v) {
                        fileAvailabilityMap[k] = v
                        changed = true
                    }
                }
                if (changed) {
                    refreshList()
                }
            }
        }

        for (task in toInspect) {
            val key = ApkInspector.memoryCacheKey(task)
            val availKey = availabilityKey(task)
            scope.launch {
                val inspected = try {
                    ApkInspector.inspect(this@DownloadManagerActivity, task)
                } finally {
                    inFlightInspectKeys.remove(key)
                }
                if (!isFinishing && !isDestroyed) {
                    fileAvailabilityMap[availKey] = !inspected.fileMissing
                    refreshList()
                    if (pendingOpenDetailTaskId == task.id) {
                        pendingOpenDetailTaskId = ""
                        val latestTask = DownloadTaskStore.listTasks().find { it.id == task.id }
                        if (latestTask != null && ApkInspector.isInspectableApkTask(latestTask)) {
                            showApkDetailSheet(latestTask, inspected)
                        }
                    } else if (apkDetailTaskId == task.id) {
                        refreshOpenApkDetailSheetIfNeeded()
                    }
                }
            }
        }

        val active = list.count { it.status == DownloadTask.STATUS_DOWNLOADING }
        val done = list.count { it.status == DownloadTask.STATUS_COMPLETED }
        binding.tvDownloadsSummary.text = when {
            active > 0 -> "正在下载 $active 个文件 · 已完成 $done 个"
            list.isNotEmpty() -> "共 ${list.size} 项（已完成 $done 个）· Download/iFlyTerm/"
            else -> "保存目录：Download/iFlyTerm/"
        }
        binding.tvDownloadsEmpty.visibility = if (list.isEmpty()) View.VISIBLE else View.GONE
        binding.btnClearCompleted.visibility = if (done > 0) View.VISIBLE else View.GONE
    }

    private fun refreshOpenApkDetailSheetIfNeeded() {
        val sheet = apkDetailSheet ?: return
        if (!sheet.isShowing || apkDetailTaskId.isBlank()) return
        val task = DownloadTaskStore.listTasks().find { it.id == apkDetailTaskId }
        if (task == null || !ApkInspector.isInspectableApkTask(task)) {
            sheet.dismiss()
            return
        }
        val key = ApkInspector.memoryCacheKey(task)
        val cached = ApkInspector.getCached(key)
        if (cached != null) {
            apkDetailRefreshFn?.invoke(task, cached)
        } else if (inFlightInspectKeys.add(key)) {
            scope.launch {
                val fresh = try {
                    ApkInspector.inspect(this@DownloadManagerActivity, task)
                } finally {
                    inFlightInspectKeys.remove(key)
                }
                if (!isFinishing && !isDestroyed) {
                    refreshList()
                    if (apkDetailSheet?.isShowing == true && apkDetailTaskId == task.id) {
                        apkDetailRefreshFn?.invoke(task, fresh)
                    }
                }
            }
        }
    }

    private fun openApkDetail(task: DownloadTask, cachedInfo: ApkInspectResult?) {
        if (isFinishing || isDestroyed) return
        val key = ApkInspector.memoryCacheKey(task)
        val resolved = cachedInfo ?: ApkInspector.getCached(key)
        if (resolved != null) {
            pendingOpenDetailTaskId = ""
            showApkDetailSheet(task, resolved)
            return
        }
        if (!ApkInspector.isInspectableApkTask(task)) {
            Toast.makeText(this, "本地安装包不存在，无法解析详情", Toast.LENGTH_SHORT).show()
            return
        }
        pendingOpenDetailTaskId = task.id
        Toast.makeText(this, "正在解析安装包信息...", Toast.LENGTH_SHORT).show()
        if (!inFlightInspectKeys.add(key)) {
            // An inspection for this exact key is already running; its completion handler will open the sheet.
            return
        }
        scope.launch {
            val info = try {
                ApkInspector.inspect(this@DownloadManagerActivity, task)
            } finally {
                inFlightInspectKeys.remove(key)
            }
            if (isFinishing || isDestroyed) return@launch
            fileAvailabilityMap[availabilityKey(task)] = !info.fileMissing
            refreshList()
            if (pendingOpenDetailTaskId == task.id) {
                pendingOpenDetailTaskId = ""
                val latestTask = DownloadTaskStore.listTasks().find { it.id == task.id }
                if (latestTask != null && ApkInspector.isInspectableApkTask(latestTask)) {
                    showApkDetailSheet(latestTask, info)
                }
            }
        }
    }

    private fun showApkDetailSheet(initialTask: DownloadTask, initialInfo: ApkInspectResult) {
        if (isFinishing || isDestroyed) return
        apkDetailShaJob?.cancel()
        apkDetailShaJob = null
        apkDetailSheet?.dismiss()

        val dp = resources.displayMetrics.density
        val (sheet, root) = ThemeHelper.createStyledSheet(this)
        apkDetailSheet = sheet
        apkDetailTaskId = initialTask.id

        val headerRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((2 * dp).toInt(), (4 * dp).toInt(), (2 * dp).toInt(), (12 * dp).toInt())
        }
        val iconFrame = android.widget.FrameLayout(this).apply {
            layoutParams = LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                marginEnd = (12 * dp).toInt()
            }
        }
        val ivIcon = ImageView(this).apply {
            scaleType = ImageView.ScaleType.CENTER_CROP
            clipToOutline = true
            outlineProvider = object : ViewOutlineProvider() {
                override fun getOutline(view: View, outline: Outline) {
                    outline.setRoundRect(0, 0, view.width, view.height, 11f * dp)
                }
            }
        }
        val tvFallbackIcon = TextView(this).apply {
            text = "APK"
            gravity = Gravity.CENTER
            textSize = 12f
            setTypeface(null, Typeface.BOLD)
            setTextColor(android.graphics.Color.WHITE)
            background = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 11f * dp
                setColor(UiFormatHelper.fileBadgeStyle(initialTask.fileName).bgColor)
            }
        }
        iconFrame.addView(tvFallbackIcon, ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
        iconFrame.addView(ivIcon, ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
        headerRow.addView(iconFrame)

        val headerTextCol = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        }
        val tvTitle = TextView(this).apply {
            textSize = 16.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(this@DownloadManagerActivity, R.color.text_primary))
            maxLines = 1
            ellipsize = android.text.TextUtils.TruncateAt.END
        }
        val tvSub = TextView(this).apply {
            textSize = 12.5f
            setTextColor(ContextCompat.getColor(this@DownloadManagerActivity, R.color.text_secondary))
            setPadding(0, (2 * dp).toInt(), 0, 0)
            maxLines = 1
            ellipsize = android.text.TextUtils.TruncateAt.END
        }
        headerTextCol.addView(tvTitle)
        headerTextCol.addView(tvSub)
        headerRow.addView(headerTextCol)
        root.addView(headerRow)

        val body = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
        }

        val tvWarningBox = TextView(this).apply {
            textSize = 12.5f
            setLineSpacing(0f, 1.3f)
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            visibility = View.GONE
        }
        body.addView(
            tvWarningBox,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )

        val metaCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_tool_card)
            setPadding((14 * dp).toInt(), (10 * dp).toInt(), (14 * dp).toInt(), (10 * dp).toInt())
        }
        body.addView(
            metaCard,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )

        val permContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_tool_card)
            setPadding((14 * dp).toInt(), (10 * dp).toInt(), (14 * dp).toInt(), (10 * dp).toInt())
            visibility = View.GONE
        }
        body.addView(
            permContainer,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (12 * dp).toInt()
            }
        )

        val actionsContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
        }
        body.addView(actionsContainer)

        fun addMetaRow(
            container: LinearLayout,
            label: String,
            value: String,
            copyValue: String? = null,
            @ColorRes valueColorRes: Int = R.color.text_primary
        ): TextView {
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(0, (4 * dp).toInt(), 0, (4 * dp).toInt())
                if (!copyValue.isNullOrBlank()) {
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        copyTextToClipboard(label, copyValue)
                    }
                }
            }
            val tvK = TextView(this).apply {
                text = label
                textSize = 12f
                setTextColor(ContextCompat.getColor(this@DownloadManagerActivity, R.color.text_muted))
                layoutParams = LinearLayout.LayoutParams((82 * dp).toInt(), ViewGroup.LayoutParams.WRAP_CONTENT)
            }
            val tvV = TextView(this).apply {
                text = if (!copyValue.isNullOrBlank()) "$value  📋" else value
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(this@DownloadManagerActivity, valueColorRes))
                layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            }
            row.addView(tvK)
            row.addView(tvV)
            container.addView(row)
            return tvV
        }

        var permsExpanded = false
        var localShaJob: Job? = null
        var shaSourceSig = ""
        var computedFileSha = ""
        var shaFailed = false
        var currentShaValueView: TextView? = null

        fun startShaComputationIfNeeded(task: DownloadTask, info: ApkInspectResult) {
            val isUpdate = task.sourceType == DownloadTask.SOURCE_APP_UPDATE
            if (isUpdate) {
                localShaJob?.cancel()
                localShaJob = null
                shaSourceSig = "update|${task.updateExpectedSha256}"
                computedFileSha = task.updateExpectedSha256.trim().uppercase()
                shaFailed = false
                return
            }
            val hasSource = info.filePath.isNotBlank() || info.publicUri.isNotBlank()
            val nextSig = if (!info.fileMissing && hasSource && info.fileSize > 0L) {
                "${info.filePath}|${info.publicUri}|${info.resolvedFromPublicUri}|${info.fileSize}|${info.lastModified}"
            } else {
                ""
            }
            if (info.fileMissing || (!info.valid && info.fileSize <= 0L)) {
                localShaJob?.cancel()
                localShaJob = null
                shaSourceSig = ""
                computedFileSha = ""
                shaFailed = false
                return
            }
            if (nextSig == shaSourceSig && (computedFileSha.isNotEmpty() || shaFailed || localShaJob?.isActive == true)) {
                return
            }
            localShaJob?.cancel()
            localShaJob = null
            shaSourceSig = nextSig
            computedFileSha = ""
            shaFailed = false
            if (nextSig.isEmpty()) return

            val job = scope.launch {
                val sha = try {
                    ApkInspector.computeFileSha256(
                        context = this@DownloadManagerActivity,
                        filePath = info.filePath,
                        publicUri = info.publicUri,
                        fileSize = info.fileSize,
                        lastModified = info.lastModified
                    )
                } catch (e: CancellationException) {
                    throw e
                } catch (_: Throwable) {
                    ""
                }
                if (isFinishing || isDestroyed || !sheet.isShowing || apkDetailSheet !== sheet || shaSourceSig != nextSig) {
                    return@launch
                }
                val tv = currentShaValueView
                if (sha.isNotEmpty()) {
                    computedFileSha = sha
                    shaFailed = false
                    if (tv != null) {
                        tv.text = "${ApkInspector.formatCertFingerprintShort(sha)}  📋"
                        tv.setTextColor(ContextCompat.getColor(this@DownloadManagerActivity, R.color.text_primary))
                        (tv.parent as? View)?.apply {
                            isClickable = true
                            isFocusable = true
                            setOnClickListener { copyTextToClipboard("文件 SHA-256", sha) }
                        }
                    }
                } else {
                    shaFailed = true
                    tv?.text = "无法计算"
                }
            }
            localShaJob = job
            apkDetailShaJob = job
        }

        fun renderDetail(task: DownloadTask, info: ApkInspectResult) {
            val isUpdate = task.sourceType == DownloadTask.SOURCE_APP_UPDATE
            val isSelfPackage = info.valid && info.packageName == packageName
            startShaComputationIfNeeded(task, info)

            if (info.valid && info.iconBitmap != null) {
                ivIcon.setImageBitmap(info.iconBitmap)
                ivIcon.visibility = View.VISIBLE
                tvFallbackIcon.visibility = View.GONE
            } else {
                ivIcon.setImageBitmap(null)
                ivIcon.visibility = View.GONE
                tvFallbackIcon.visibility = View.VISIBLE
            }

            tvTitle.text = if (info.valid && info.appLabel.isNotBlank()) info.appLabel else task.fileName
            tvSub.text = if (info.valid) {
                val buildTag = if (info.isDebuggable) "Debug" else "Release"
                "${info.versionDisplay()} · $buildTag"
            } else {
                info.errorReason.ifBlank { "安装包解析失败" }
            }

            // Risk warning banner
            val warnings = ArrayList<String>()
            var severeWarning = false
            if (!info.valid) {
                warnings.add(info.errorReason.ifBlank { "无法解析 APK 文件，可能已损坏或下载不完整。" })
                severeWarning = true
            } else {
                when (info.comparison) {
                    ApkInstallComparison.SIGNATURE_MISMATCH -> {
                        severeWarning = true
                        if (isSelfPackage) {
                            if (isUpdate) {
                                warnings.add("这是当前应用（iFlyTerm）自身更新包且与本机已装版本（${info.installedVersionDisplay()}）签名不一致。请勿直接卸载当前应用（会清除应用私有更新缓存），建议前往 Release 页下载安装包后手动卸载重装。")
                            } else {
                                warnings.add("这是当前应用（iFlyTerm）自身安装包且与本机已装版本（${info.installedVersionDisplay()}）签名不一致。卸载会清除应用私有目录；请先确认公共目录 Download/iFlyTerm/ 已保存或先分享备份，再手动卸载旧版后安装。")
                            }
                        } else {
                            warnings.add("签名证书与手机已装版本（${info.installedVersionDisplay()}）不一致，直接覆盖会安装失败，建议先卸载旧版。")
                        }
                    }
                    ApkInstallComparison.DOWNGRADE -> {
                        if (isSelfPackage) {
                            if (isUpdate) {
                                warnings.add("目标版本低于当前已装的 iFlyTerm（${info.installedVersionDisplay()}）。请勿直接卸载当前应用（会清除私有更新缓存），如需降级请前往 Release 页下载后手动安装。")
                            } else {
                                warnings.add("目标版本低于当前已装的 iFlyTerm（${info.installedVersionDisplay()}）。请先确认公共目录 Download/iFlyTerm/ 已保存副本，再手动卸载旧版后安装。")
                            }
                        } else {
                            warnings.add("目标版本低于手机已装版本（${info.installedVersionDisplay()}），Android 不支持直接降级覆盖，请先卸载旧版。")
                        }
                    }
                    else -> Unit
                }
                if (!info.abiCompatible) {
                    severeWarning = true
                    val devAbi = Build.SUPPORTED_ABIS.firstOrNull().orEmpty().ifBlank { "未知" }
                    warnings.add("原生库架构（${info.abis.joinToString(", ")}）不包含本机架构（$devAbi），可能无法安装或运行闪退。")
                }
                if (!info.sdkCompatible) {
                    severeWarning = true
                    warnings.add("最低要求 Android API ${info.minSdk}，高于当前系统 API ${Build.VERSION.SDK_INT}，无法安装。")
                }
            }
            if (warnings.isNotEmpty()) {
                tvWarningBox.visibility = View.VISIBLE
                tvWarningBox.text = warnings.joinToString("\n")
                tvWarningBox.setBackgroundResource(if (severeWarning) R.drawable.bg_state_bar_error else R.drawable.bg_state_bar_review)
                tvWarningBox.setTextColor(
                    ContextCompat.getColor(
                        this,
                        if (severeWarning) R.color.status_red else R.color.status_amber
                    )
                )
            } else {
                tvWarningBox.visibility = View.GONE
            }

            // Metadata rows
            metaCard.removeAllViews()
            if (info.valid) {
                addMetaRow(metaCard, "包名", info.packageName, copyValue = info.packageName)
                val cmpDesc = when (info.comparison) {
                    ApkInstallComparison.NOT_INSTALLED -> "未检测到已装版本（全新安装）"
                    ApkInstallComparison.UPGRADE -> "升级：${info.installedVersionDisplay()} → ${info.versionDisplay()}"
                    ApkInstallComparison.SAME_VERSION -> "同版本覆盖（已装 ${info.installedVersionDisplay()}）"
                    ApkInstallComparison.DOWNGRADE -> "降级：${info.installedVersionDisplay()} → ${info.versionDisplay()}"
                    ApkInstallComparison.SIGNATURE_MISMATCH -> "签名不一致（已装 ${info.installedVersionDisplay()}）"
                }
                val cmpColor = when (info.comparison) {
                    ApkInstallComparison.UPGRADE -> R.color.status_green
                    ApkInstallComparison.DOWNGRADE -> R.color.status_amber
                    ApkInstallComparison.SIGNATURE_MISMATCH -> R.color.status_red
                    else -> R.color.text_primary
                }
                addMetaRow(metaCard, "安装对比", cmpDesc, valueColorRes = cmpColor)

                val sdkText = when {
                    info.minSdk > 0 && info.targetSdk > 0 -> "API ${info.minSdk} → ${info.targetSdk}"
                    info.minSdk > 0 -> "minSdk API ${info.minSdk}"
                    info.targetSdk > 0 -> "targetSdk API ${info.targetSdk}"
                    else -> "SDK 未声明"
                }
                val abiText = if (info.abis.isEmpty()) "通用（无原生库）" else info.abis.joinToString(", ")
                addMetaRow(
                    metaCard,
                    "构建兼容",
                    "${if (info.isDebuggable) "Debug" else "Release"} · $sdkText · $abiText",
                    valueColorRes = if (!info.abiCompatible || !info.sdkCompatible) R.color.status_red else R.color.text_primary
                )

                val primaryCert = info.signingCertSha256List.firstOrNull().orEmpty()
                if (primaryCert.isNotEmpty()) {
                    val suffix = if (info.signingCertSha256List.size > 1) " (+${info.signingCertSha256List.size - 1})" else ""
                    addMetaRow(
                        metaCard,
                        "签名指纹",
                        ApkInspector.formatCertFingerprintShort(primaryCert) + suffix,
                        copyValue = info.signingCertSha256List.joinToString("\n")
                    )
                } else {
                    addMetaRow(metaCard, "签名指纹", "系统未返回", valueColorRes = R.color.text_muted)
                }
            }

            val sizeBytes = if (info.fileSize > 0L) info.fileSize else task.totalBytes
            val dirHint = if (isUpdate) "应用私有安全更新目录" else "Download/iFlyTerm/"
            addMetaRow(metaCard, "文件信息", "${task.fileName} · ${DownloadTaskStore.formatBytes(sizeBytes)} · $dirHint")

            val shaLabel = when {
                computedFileSha.isNotEmpty() -> ApkInspector.formatCertFingerprintShort(computedFileSha)
                isUpdate -> "安装时自动校验"
                info.fileMissing || (!info.valid && info.fileSize <= 0L) -> "文件已被删除"
                shaFailed -> "无法计算"
                else -> "计算中..."
            }
            currentShaValueView = addMetaRow(
                metaCard,
                "文件 SHA-256",
                shaLabel,
                copyValue = computedFileSha.takeIf { it.isNotEmpty() },
                valueColorRes = if (computedFileSha.isNotEmpty()) R.color.text_primary else R.color.text_muted
            )

            // Collapsible permissions summary
            permContainer.removeAllViews()
            if (info.valid && info.requestedPermissions.isNotEmpty()) {
                permContainer.visibility = View.VISIBLE
                val sensitive = info.requestedPermissions.filter { ApkInspector.isSensitivePermission(it) }
                val normal = info.requestedPermissions.filterNot { ApkInspector.isSensitivePermission(it) }
                val ordered = sensitive + normal
                val headerSummary = buildString {
                    append("应用权限（共 ${ordered.size} 项")
                    if (sensitive.isNotEmpty()) {
                        val preview = sensitive.take(3).joinToString("、") { ApkInspector.permissionLabel(it) }
                        val more = if (sensitive.size > 3) " 等 ${sensitive.size} 项敏感权限" else ""
                        append(" · 含 $preview$more")
                    }
                    append("）")
                }
                val tvPermHeader = TextView(this).apply {
                    text = if (permsExpanded) "$headerSummary ▴" else "$headerSummary ▾"
                    textSize = 12.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(this@DownloadManagerActivity, R.color.text_primary))
                    setPadding(0, (2 * dp).toInt(), 0, (2 * dp).toInt())
                }
                val tvPermBody = TextView(this).apply {
                    textSize = 11.5f
                    setLineSpacing(0f, 1.32f)
                    setTextColor(ContextCompat.getColor(this@DownloadManagerActivity, R.color.text_secondary))
                    setPadding(0, (6 * dp).toInt(), 0, 0)
                    text = ordered.joinToString("\n") { p ->
                        val tag = if (ApkInspector.isSensitivePermission(p)) "[敏感] " else "• "
                        "$tag${ApkInspector.permissionLabel(p)}（${p.substringAfterLast('.')}）"
                    }
                    visibility = if (permsExpanded) View.VISIBLE else View.GONE
                }
                permContainer.setOnClickListener {
                    permsExpanded = !permsExpanded
                    tvPermHeader.text = if (permsExpanded) "$headerSummary ▴" else "$headerSummary ▾"
                    tvPermBody.visibility = if (permsExpanded) View.VISIBLE else View.GONE
                }
                permContainer.addView(tvPermHeader)
                permContainer.addView(tvPermBody)
            } else {
                permContainer.visibility = View.GONE
            }

            // Bottom action buttons with hard self-package & app-update safety guards
            actionsContainer.removeAllViews()
            val canUninstallConflict = info.valid &&
                !isSelfPackage &&
                (info.comparison == ApkInstallComparison.SIGNATURE_MISMATCH ||
                    info.comparison == ApkInstallComparison.DOWNGRADE)

            val primaryRow = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
            }
            if (canUninstallConflict) {
                val btnUninstall = MaterialButton(
                    this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
                ).apply {
                    text = "先卸载旧版"
                    textSize = 13f
                    setTextColor(ContextCompat.getColor(this@DownloadManagerActivity, R.color.status_red))
                    setOnClickListener {
                        uninstallPackage(info.packageName)
                    }
                }
                val btnInstallAnyway = MaterialButton(this).apply {
                    text = "仍尝试安装"
                    textSize = 13f
                    setOnClickListener {
                        sheet.dismiss()
                        openExternal(task)
                    }
                }
                primaryRow.addView(btnUninstall, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
                primaryRow.addView(btnInstallAnyway, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                actionsContainer.addView(primaryRow)

                if (!isUpdate) {
                    val btnShareRow = MaterialButton(
                        this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
                    ).apply {
                        text = "分享 APK"
                        textSize = 12.5f
                        setOnClickListener {
                            shareApk(task)
                        }
                    }
                    actionsContainer.addView(
                        btnShareRow,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            topMargin = (6 * dp).toInt()
                        }
                    )
                }
            } else {
                val missingFile = info.fileMissing || (!info.valid && info.fileSize <= 0L)
                val canRedownload = missingFile && (
                    (!isUpdate && task.remotePath.isNotBlank()) ||
                        (isUpdate && task.updateRawUrl.isNotBlank() && task.updateExpectedSha256.trim().length == 64)
                    )
                val btnInstall = MaterialButton(this).apply {
                    text = when {
                        canRedownload -> "重新下载"
                        missingFile -> "文件已删除"
                        !info.valid -> "仍尝试安装"
                        isSelfPackage && (info.comparison == ApkInstallComparison.SIGNATURE_MISMATCH || info.comparison == ApkInstallComparison.DOWNGRADE) ->
                            "仍尝试安装"
                        else -> "立即安装"
                    }
                    textSize = 13f
                    isEnabled = !missingFile || canRedownload
                    setOnClickListener {
                        sheet.dismiss()
                        if (canRedownload) {
                            handleRedownloadDeleted(task)
                        } else {
                            openExternal(task)
                        }
                    }
                }
                primaryRow.addView(btnInstall, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.15f).apply { marginEnd = (8 * dp).toInt() })
                if (isUpdate) {
                    val btnRelease = MaterialButton(
                        this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
                    ).apply {
                        text = "Release 页"
                        textSize = 13f
                        setOnClickListener {
                            sheet.dismiss()
                            openReleasePage(task)
                        }
                    }
                    primaryRow.addView(btnRelease, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                } else {
                    val btnShare = MaterialButton(
                        this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
                    ).apply {
                        text = "分享 APK"
                        textSize = 13f
                        isEnabled = !missingFile
                        setOnClickListener {
                            shareApk(task)
                        }
                    }
                    primaryRow.addView(btnShare, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                }
                actionsContainer.addView(primaryRow)
            }
        }

        renderDetail(initialTask, initialInfo)
        apkDetailRefreshFn = { updatedTask, updatedInfo ->
            if (!isFinishing && !isDestroyed && sheet.isShowing) {
                renderDetail(updatedTask, updatedInfo)
            }
        }

        val maxH = (resources.displayMetrics.heightPixels * 0.80f).toInt()
        val scroll = MaxHeightScrollView(this, maxH).apply {
            isVerticalScrollBarEnabled = false
            addView(body)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        sheet.setOnDismissListener {
            localShaJob?.cancel()
            localShaJob = null
            if (apkDetailSheet === sheet) {
                apkDetailShaJob = null
                apkDetailSheet = null
                apkDetailTaskId = ""
                apkDetailRefreshFn = null
            }
        }
        sheet.setContentView(root)
        ThemeHelper.safeShowSheet(this, sheet)
    }

    private fun copyTextToClipboard(label: String, text: String) {
        val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        cm.setPrimaryClip(ClipData.newPlainText(label, text))
        Toast.makeText(this, "已复制 $label", Toast.LENGTH_SHORT).show()
    }

    private fun uninstallPackage(pkgName: String) {
        val clean = pkgName.trim()
        // Hard safety guard: never allow self-uninstallation from the in-app download sheet.
        if (clean.isEmpty() || clean == packageName) {
            Toast.makeText(this, "不支持在此卸载当前应用自身", Toast.LENGTH_SHORT).show()
            return
        }
        val intent = Intent(Intent.ACTION_DELETE, Uri.fromParts("package", clean, null)).apply {
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        runCatching {
            startActivity(intent)
        }.onFailure {
            Toast.makeText(this, "无法调起系统卸载界面: ${it.message}", Toast.LENGTH_LONG).show()
        }
    }

    private fun shareApk(task: DownloadTask) {
        // Hard safety guard: never expose app self-update private cache APKs via system share.
        if (task.sourceType == DownloadTask.SOURCE_APP_UPDATE) {
            Toast.makeText(this, "应用更新包不支持直接分享，请前往 Release 页获取", Toast.LENGTH_SHORT).show()
            return
        }
        val uri = DownloadTaskStore.resolveOpenUri(this, task)
        if (uri == null) {
            markFileMissingAndRefresh(task)
            Toast.makeText(this, "文件已被删除，无法分享", Toast.LENGTH_SHORT).show()
            return
        }
        val shareIntent = Intent(Intent.ACTION_SEND).apply {
            type = "application/vnd.android.package-archive"
            putExtra(Intent.EXTRA_STREAM, uri)
            clipData = ClipData.newRawUri(task.fileName, uri)
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }
        runCatching {
            startActivity(Intent.createChooser(shareIntent, "分享安装包"))
        }.onFailure {
            Toast.makeText(this, "无法分享此安装包: ${it.message}", Toast.LENGTH_LONG).show()
        }
    }

    private fun openCompletedPrimary(task: DownloadTask) {
        val uri = DownloadTaskStore.resolveOpenUri(this, task)
        if (uri == null) {
            markFileMissingAndRefresh(task)
            Toast.makeText(this, "文件已被删除，无法打开", Toast.LENGTH_LONG).show()
            return
        }
        val canPreview = CodeHighlighter.isInAppPreviewable(task.fileName)
        if (canPreview) {
            startActivity(Intent(this, FilePreviewActivity::class.java).apply {
                putExtra(FilePreviewActivity.EXTRA_LOCAL_URI, uri.toString())
                putExtra(FilePreviewActivity.EXTRA_FILE_NAME, task.fileName)
            })
            return
        }
        openExternal(task)
    }

    private fun openExternal(task: DownloadTask) {
        if (task.sourceType == DownloadTask.SOURCE_APP_UPDATE) {
            verifyAndInstallAppUpdate(task)
            return
        }
        launchOpenUri(task)
    }

    private fun verifyAndInstallAppUpdate(task: DownloadTask) {
        val localFile = if (task.localPath.isNotBlank()) File(task.localPath) else null
        if (localFile == null || !localFile.isFile || localFile.length() <= 0L) {
            markFileMissingAndRefresh(task)
            Toast.makeText(this, "更新安装包已被清理，请重新下载", Toast.LENGTH_LONG).show()
            return
        }
        val expectedSha = task.updateExpectedSha256.trim()
        if (expectedSha.length != 64) {
            Toast.makeText(this, "缺少权威 SHA-256 校验值，已拒绝不安全安装", Toast.LENGTH_LONG).show()
            return
        }
        Toast.makeText(this, "正在复核安装包完整性与签名...", Toast.LENGTH_SHORT).show()
        val appCtx = applicationContext
        scope.launch {
            val (shaMatched, sigCheck) = withContext(Dispatchers.IO) {
                val shaOk = runCatching { AppUpdateManager.sha256File(localFile) }.getOrDefault("")
                    .equals(expectedSha, ignoreCase = true)
                if (!shaOk) {
                    runCatching { localFile.delete() }
                    false to AppUpdateManager.ApkVerifyResult(false, "SHA-256 校验失败，安装包可能已被篡改，已阻止安装并清理")
                } else {
                    true to AppUpdateManager.verifyApkPackageAndSignature(appCtx, localFile, deleteOnMismatch = true)
                }
            }
            if (isFinishing || isDestroyed) return@launch
            if (!shaMatched || !sigCheck.ok) {
                markFileMissingAndRefresh(task)
                Toast.makeText(
                    this@DownloadManagerActivity,
                    sigCheck.error.ifBlank { "安装包安全校验失败，已阻止安装并清理" },
                    Toast.LENGTH_LONG
                ).show()
                return@launch
            }
            AppUpdateManager.launchApkInstaller(this@DownloadManagerActivity, localFile, preVerified = true)
        }
    }

    private fun launchOpenUri(task: DownloadTask) {
        val uri = DownloadTaskStore.resolveOpenUri(this, task)
        if (uri == null) {
            markFileMissingAndRefresh(task)
            Toast.makeText(this, "文件已被删除，无法打开", Toast.LENGTH_SHORT).show()
            return
        }
        val isApk = task.fileName.endsWith(".apk", ignoreCase = true)
        if (isApk && Build.VERSION.SDK_INT >= Build.VERSION_CODES.O &&
            !packageManager.canRequestPackageInstalls()
        ) {
            Toast.makeText(this, "请先授予「安装未知应用」权限后再次点击安装", Toast.LENGTH_LONG).show()
            runCatching {
                startActivity(
                    Intent(
                        android.provider.Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                        Uri.parse("package:$packageName")
                    )
                )
            }
            return
        }
        val resolvedMime = when {
            isApk -> "application/vnd.android.package-archive"
            CodeHighlighter.isPreviewableText(task.fileName) -> "text/plain"
            task.mimeType.isNotBlank() && task.mimeType != "application/octet-stream" -> task.mimeType
            else -> "*/*"
        }
        val intent = Intent(Intent.ACTION_VIEW).apply {
            setDataAndType(uri, resolvedMime)
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        try {
            startActivity(intent)
        } catch (_: Throwable) {
            runCatching {
                val fallback = Intent(Intent.ACTION_VIEW).apply {
                    setDataAndType(uri, "*/*")
                    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
                }
                startActivity(Intent.createChooser(fallback, "选择打开方式"))
            }.onFailure {
                Toast.makeText(this, "无法打开此文件: ${it.message}", Toast.LENGTH_LONG).show()
            }
        }
    }

    private fun openReleasePage(task: DownloadTask) {
        val url = task.updateReleasePageUrl.ifBlank {
            "https://github.com/${AppUpdateManager.REPO_SLUG}/releases"
        }
        runCatching {
            startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)))
        }.onFailure {
            Toast.makeText(this, "无法打开浏览器: ${it.message}", Toast.LENGTH_SHORT).show()
        }
    }

    private fun handleResumeClick(task: DownloadTask) {
        if (task.sourceType == DownloadTask.SOURCE_APP_UPDATE) {
            DownloadTaskStore.resume(this, task.id)
            return
        }
        val app = AgyChatApp.instance
        if (task.hostId.isNotBlank() && task.hostId != app.getActiveHostId()) {
            val targetHost = HostStore.getHost(task.hostId)
            if (targetHost == null) {
                Toast.makeText(
                    this,
                    "该下载所属的主机「${task.hostName.ifBlank { task.hostId.take(8) }}」已被移除，无法继续下载",
                    Toast.LENGTH_LONG
                ).show()
                return
            }
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "切换到对应主机继续下载？",
                message = "该文件属于主机「${targetHost.name}」，当前连接的是「${app.getActiveHostName()}」。切换过去后再点击继续即可断点续传。",
                positiveText = "切换过去",
                onPositive = {
                    app.switchActiveHost(targetHost.id)
                    Toast.makeText(this, "已切换到「${targetHost.name}」，待隧道就绪后点继续", Toast.LENGTH_LONG).show()
                }
            )
            return
        }
        DownloadTaskStore.resume(this, task.id)
    }

    private fun handleRedownloadDeleted(task: DownloadTask) {
        if (task.sourceType == DownloadTask.SOURCE_APP_UPDATE) {
            if (task.updateRawUrl.isBlank() || task.updateExpectedSha256.trim().length != 64) {
                openReleasePage(task)
                return
            }
            val info = ReleaseUpdateInfo(
                versionTag = task.updateVersionTag.ifBlank { task.fileName },
                releaseNotes = "",
                apkName = task.fileName,
                apkRawUrl = task.updateRawUrl,
                apkSizeBytes = task.totalBytes,
                sha256RawUrl = task.updateSha256Url,
                expectedSha256 = task.updateExpectedSha256.trim(),
                releasePageUrl = task.updateReleasePageUrl,
                checkedVia = "redownload",
                assetReleaseTag = task.updateAssetReleaseTag
            )
            Toast.makeText(this, "正在重新下载 ${task.fileName}...", Toast.LENGTH_SHORT).show()
            scope.launch(Dispatchers.IO) {
                DownloadTaskStore.enqueueAppUpdate(applicationContext, info)
            }
            return
        }
        if (task.remotePath.isBlank()) {
            Toast.makeText(this, "缺少远端路径，无法重新下载", Toast.LENGTH_SHORT).show()
            return
        }
        val app = AgyChatApp.instance
        if (task.hostId.isNotBlank() && task.hostId != app.getActiveHostId()) {
            val targetHost = HostStore.getHost(task.hostId)
            if (targetHost == null) {
                Toast.makeText(
                    this,
                    "该下载所属的主机「${task.hostName.ifBlank { task.hostId.take(8) }}」已被移除，无法重新下载",
                    Toast.LENGTH_LONG
                ).show()
                return
            }
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "切换到对应主机重新下载？",
                message = "该文件属于主机「${targetHost.name}」，当前连接的是「${app.getActiveHostName()}」。切换过去后再点击重新下载即可。",
                positiveText = "切换过去",
                onPositive = {
                    app.switchActiveHost(targetHost.id)
                    Toast.makeText(this, "已切换到「${targetHost.name}」，待隧道就绪后点重新下载", Toast.LENGTH_LONG).show()
                }
            )
            return
        }
        DownloadTaskStore.delete(this, task.id, deleteFile = false)
        DownloadTaskStore.enqueue(this, task.remotePath, task.fileName, task.totalBytes)
        Toast.makeText(this, "已重新开始下载 ${task.fileName}", Toast.LENGTH_SHORT).show()
    }

    private fun confirmDelete(task: DownloadTask, fileMissing: Boolean) {
        if (fileMissing) {
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "移除下载记录",
                message = "本地文件已不存在，确定从列表中移除「${task.fileName}」这条记录吗？",
                positiveText = "移除记录",
                isDangerous = true,
                onPositive = {
                    DownloadTaskStore.delete(this, task.id, deleteFile = false)
                    Toast.makeText(this, "已移除记录", Toast.LENGTH_SHORT).show()
                }
            )
            return
        }
        ThemeHelper.showConfirmSheet(
            context = this,
            title = "删除下载项",
            message = "确定删除「${task.fileName}」及其已下载的本地文件吗？",
            positiveText = "删除文件",
            neutralText = "仅删记录",
            isDangerous = true,
            onPositive = {
                DownloadTaskStore.delete(this, task.id, deleteFile = true)
                Toast.makeText(this, "已删除 ${task.fileName}", Toast.LENGTH_SHORT).show()
            },
            onNeutral = {
                DownloadTaskStore.delete(this, task.id, deleteFile = false)
            }
        )
    }
}

data class DownloadRow(
    val task: DownloadTask,
    val apkInfo: ApkInspectResult?,
    val fileMissing: Boolean = false
)

class DownloadTaskAdapter(
    private val onPause: (DownloadTask) -> Unit,
    private val onResume: (DownloadTask) -> Unit,
    private val onPrimaryCompleted: (DownloadTask) -> Unit,
    private val onOpenExternal: (DownloadTask) -> Unit,
    private val onOpenApkDetail: (DownloadTask, ApkInspectResult?) -> Unit,
    private val onOpenReleasePage: (DownloadTask) -> Unit,
    private val onRedownloadDeleted: (DownloadTask) -> Unit,
    private val onDelete: (DownloadTask, Boolean) -> Unit
) : RecyclerView.Adapter<DownloadTaskAdapter.VH>() {

    companion object {
        private const val PAYLOAD_PROGRESS = "progress"
    }

    private var items: List<DownloadRow> = emptyList()

    fun submit(newItems: List<DownloadRow>) {
        val oldItems = items
        val diff = DiffUtil.calculateDiff(object : DiffUtil.Callback() {
            override fun getOldListSize(): Int = oldItems.size
            override fun getNewListSize(): Int = newItems.size

            override fun areItemsTheSame(oldItemPosition: Int, newItemPosition: Int): Boolean {
                return oldItems[oldItemPosition].task.id == newItems[newItemPosition].task.id
            }

            override fun areContentsTheSame(oldItemPosition: Int, newItemPosition: Int): Boolean {
                val o = oldItems[oldItemPosition]
                val n = newItems[newItemPosition]
                val ot = o.task
                val nt = n.task
                return ot.status == nt.status &&
                    ot.fileName == nt.fileName &&
                    ot.hostName == nt.hostName &&
                    ot.sourceType == nt.sourceType &&
                    ot.downloadedBytes == nt.downloadedBytes &&
                    ot.totalBytes == nt.totalBytes &&
                    ot.speedBps == nt.speedBps &&
                    ot.errorMsg == nt.errorMsg &&
                    ot.completedAt == nt.completedAt &&
                    ot.createdAt == nt.createdAt &&
                    ot.activeTierLabel == nt.activeTierLabel &&
                    o.fileMissing == n.fileMissing &&
                    o.apkInfo?.cacheKey == n.apkInfo?.cacheKey &&
                    o.apkInfo?.inspectVersion == n.apkInfo?.inspectVersion
            }

            override fun getChangePayload(oldItemPosition: Int, newItemPosition: Int): Any? {
                val o = oldItems[oldItemPosition]
                val n = newItems[newItemPosition]
                val ot = o.task
                val nt = n.task
                if (ot.status == DownloadTask.STATUS_DOWNLOADING &&
                    nt.status == DownloadTask.STATUS_DOWNLOADING &&
                    ot.fileName == nt.fileName &&
                    ot.hostName == nt.hostName &&
                    ot.sourceType == nt.sourceType
                ) {
                    return PAYLOAD_PROGRESS
                }
                return null
            }
        }, false)
        items = newItems
        diff.dispatchUpdatesTo(this)
    }

    override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): VH {
        val b = ItemDownloadTaskBinding.inflate(LayoutInflater.from(parent.context), parent, false)
        return VH(b)
    }

    override fun getItemCount(): Int = items.size

    override fun onBindViewHolder(holder: VH, position: Int) {
        holder.bind(
            row = items[position],
            onPause = onPause,
            onResume = onResume,
            onPrimaryCompleted = onPrimaryCompleted,
            onOpenExternal = onOpenExternal,
            onOpenApkDetail = onOpenApkDetail,
            onOpenReleasePage = onOpenReleasePage,
            onRedownloadDeleted = onRedownloadDeleted,
            onDelete = onDelete
        )
    }

    override fun onBindViewHolder(holder: VH, position: Int, payloads: MutableList<Any>) {
        if (payloads.isNotEmpty() && payloads.all { it == PAYLOAD_PROGRESS }) {
            holder.bindDownloadingProgressOnly(items[position].task)
            return
        }
        onBindViewHolder(holder, position)
    }

    class VH(private val b: ItemDownloadTaskBinding) : RecyclerView.ViewHolder(b.root) {
        private val dp = b.root.resources.displayMetrics.density

        init {
            b.ivDlAppIcon.clipToOutline = true
            b.ivDlAppIcon.outlineProvider = object : ViewOutlineProvider() {
                override fun getOutline(view: View, outline: Outline) {
                    outline.setRoundRect(0, 0, view.width, view.height, 9f * dp)
                }
            }
        }

        fun bindDownloadingProgressOnly(task: DownloadTask) {
            val pct = if (task.totalBytes > 0) {
                ((task.downloadedBytes * 100L) / task.totalBytes).toInt().coerceIn(0, 100)
            } else -1
            b.tvDlBadge.text = if (pct >= 0) "$pct%" else "下载中"
            b.pbDlProgress.isIndeterminate = pct < 0
            if (pct >= 0) b.pbDlProgress.progress = pct
            b.tvDlMeta.text = formatDownloadingMeta(task)
        }

        fun bind(
            row: DownloadRow,
            onPause: (DownloadTask) -> Unit,
            onResume: (DownloadTask) -> Unit,
            onPrimaryCompleted: (DownloadTask) -> Unit,
            onOpenExternal: (DownloadTask) -> Unit,
            onOpenApkDetail: (DownloadTask, ApkInspectResult?) -> Unit,
            onOpenReleasePage: (DownloadTask) -> Unit,
            onRedownloadDeleted: (DownloadTask) -> Unit,
            onDelete: (DownloadTask, Boolean) -> Unit
        ) {
            val task = row.task
            val apkInfo = row.apkInfo
            val isFileMissing = task.status == DownloadTask.STATUS_COMPLETED && row.fileMissing
            val ctx = b.root.context
            val isUpdate = task.sourceType == DownloadTask.SOURCE_APP_UPDATE
            val isApk = task.fileName.endsWith(".apk", ignoreCase = true)
            val validApk = !isFileMissing && task.status == DownloadTask.STATUS_COMPLETED && isApk && apkInfo?.valid == true

            // Reset APK-specific & deleted-record visuals unconditionally to avoid recycled ViewHolder leakage.
            b.ivDlAppIcon.setImageBitmap(null)
            b.ivDlAppIcon.visibility = View.GONE
            b.ivDlAppIcon.alpha = 1f
            b.tvDlExtBadge.visibility = View.VISIBLE
            b.tvDlExtBadge.alpha = 1f
            b.tvDlFileName.paintFlags = b.tvDlFileName.paintFlags and Paint.STRIKE_THRU_TEXT_FLAG.inv()
            b.tvDlFileName.setTextColor(ContextCompat.getColor(ctx, R.color.text_primary))
            b.tvDlMeta.setTextColor(ContextCompat.getColor(ctx, R.color.text_secondary))
            b.btnDlPrimary.visibility = View.VISIBLE
            b.btnDlDelete.text = "删除"
            b.tvDlApkSummary.visibility = View.GONE
            b.hsvDlApkChips.visibility = View.GONE
            b.hsvDlApkChips.scrollTo(0, 0)
            b.llDlApkChips.removeAllViews()
            b.root.setOnClickListener(null)
            b.root.isClickable = false
            b.root.isFocusable = false

            if (validApk && apkInfo?.iconBitmap != null) {
                b.ivDlAppIcon.setImageBitmap(apkInfo.iconBitmap)
                b.ivDlAppIcon.visibility = View.VISIBLE
                b.tvDlExtBadge.visibility = View.GONE
            } else {
                val badgeStyle = UiFormatHelper.fileBadgeStyle(task.fileName)
                b.tvDlExtBadge.text = badgeStyle.label
                val badgeBg = (b.tvDlExtBadge.background as? GradientDrawable)
                    ?: GradientDrawable().also {
                        it.shape = GradientDrawable.RECTANGLE
                        it.cornerRadius = 9f * dp
                        b.tvDlExtBadge.background = it
                    }
                if (isFileMissing) {
                    badgeBg.setColor(ContextCompat.getColor(ctx, R.color.text_muted))
                    b.tvDlExtBadge.alpha = 0.45f
                } else {
                    badgeBg.setColor(badgeStyle.bgColor)
                }
            }

            val displayLabel = if (validApk && !apkInfo?.appLabel.isNullOrBlank()) {
                apkInfo!!.appLabel
            } else {
                task.fileName
            }
            b.tvDlFileName.text = when {
                isUpdate -> "[应用更新] $displayLabel"
                task.hostName.isNotBlank() -> "[${task.hostName}] $displayLabel"
                else -> displayLabel
            }

            val displayTs = if (task.status == DownloadTask.STATUS_COMPLETED && task.completedAt > 0L) {
                task.completedAt
            } else {
                task.createdAt
            }
            b.tvDlTime.text = UiFormatHelper.formatDownloadTime(displayTs)

            val pct = if (task.totalBytes > 0) {
                ((task.downloadedBytes * 100L) / task.totalBytes).toInt().coerceIn(0, 100)
            } else -1

            when (task.status) {
                DownloadTask.STATUS_DOWNLOADING -> {
                    b.tvDlBadge.text = if (pct >= 0) "$pct%" else "下载中"
                    b.tvDlBadge.setTextColor(ContextCompat.getColor(ctx, R.color.accent_blue_text))
                    b.pbDlProgress.visibility = View.VISIBLE
                    b.pbDlProgress.isIndeterminate = pct < 0
                    if (pct >= 0) b.pbDlProgress.progress = pct
                    b.tvDlMeta.text = formatDownloadingMeta(task)
                    b.btnDlPrimary.text = "暂停"
                    b.btnDlPrimary.setOnClickListener { onPause(task) }
                    b.btnDlSecondary.visibility = View.GONE
                }

                DownloadTask.STATUS_PAUSED -> {
                    b.tvDlBadge.text = if (pct >= 0) "已暂停 $pct%" else "已暂停"
                    b.tvDlBadge.setTextColor(ContextCompat.getColor(ctx, R.color.status_amber_text))
                    b.pbDlProgress.visibility = View.VISIBLE
                    b.pbDlProgress.isIndeterminate = false
                    b.pbDlProgress.progress = pct.coerceAtLeast(0)
                    b.tvDlMeta.text = buildString {
                        append(DownloadTaskStore.formatBytes(task.downloadedBytes))
                        if (task.totalBytes > 0) {
                            append(" / ${DownloadTaskStore.formatBytes(task.totalBytes)}")
                        }
                        append(" · 支持断点续传")
                    }
                    b.btnDlPrimary.text = "继续"
                    b.btnDlPrimary.setOnClickListener { onResume(task) }
                    b.btnDlSecondary.visibility = View.GONE
                }

                DownloadTask.STATUS_COMPLETED -> {
                    b.pbDlProgress.visibility = View.GONE
                    val canPreview = CodeHighlighter.isInAppPreviewable(task.fileName)
                    if (isFileMissing) {
                        // Chrome-downloads style removed-file visual state.
                        b.tvDlFileName.paintFlags = b.tvDlFileName.paintFlags or Paint.STRIKE_THRU_TEXT_FLAG
                        b.tvDlFileName.setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                        b.tvDlBadge.text = "已删除"
                        b.tvDlBadge.setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                        b.tvDlMeta.text = "${DownloadTaskStore.formatBytes(task.totalBytes)} · 文件已从设备移除"
                        b.tvDlMeta.setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                        b.btnDlDelete.text = "移除记录"

                        when {
                            !isUpdate && task.remotePath.isNotBlank() -> {
                                b.btnDlPrimary.visibility = View.VISIBLE
                                b.btnDlPrimary.text = "重新下载"
                                b.btnDlPrimary.setOnClickListener { onRedownloadDeleted(task) }
                                b.btnDlSecondary.visibility = View.GONE
                            }
                            isUpdate && task.updateRawUrl.isNotBlank() && task.updateExpectedSha256.trim().length == 64 -> {
                                b.btnDlPrimary.visibility = View.VISIBLE
                                b.btnDlPrimary.text = "重新下载"
                                b.btnDlPrimary.setOnClickListener { onRedownloadDeleted(task) }
                                b.btnDlSecondary.visibility = View.VISIBLE
                                b.btnDlSecondary.text = "Release 页"
                                b.btnDlSecondary.setOnClickListener { onOpenReleasePage(task) }
                            }
                            isUpdate -> {
                                b.btnDlPrimary.visibility = View.VISIBLE
                                b.btnDlPrimary.text = "Release 页"
                                b.btnDlPrimary.setOnClickListener { onOpenReleasePage(task) }
                                b.btnDlSecondary.visibility = View.GONE
                            }
                            else -> {
                                b.btnDlPrimary.visibility = View.GONE
                                b.btnDlSecondary.visibility = View.GONE
                            }
                        }
                    } else {
                        if (validApk) {
                            val validInfo = apkInfo!!
                            when (validInfo.comparison) {
                                ApkInstallComparison.SIGNATURE_MISMATCH -> {
                                    b.tvDlBadge.text = "签名冲突"
                                    b.tvDlBadge.setTextColor(ContextCompat.getColor(ctx, R.color.status_red_text))
                                }
                                ApkInstallComparison.DOWNGRADE -> {
                                    b.tvDlBadge.text = "版本降级"
                                    b.tvDlBadge.setTextColor(ContextCompat.getColor(ctx, R.color.status_amber_text))
                                }
                                else -> {
                                    b.tvDlBadge.text = validInfo.shortVersionLabel()
                                    b.tvDlBadge.setTextColor(ContextCompat.getColor(ctx, R.color.status_green_text))
                                }
                            }

                            b.tvDlApkSummary.visibility = View.VISIBLE
                            b.tvDlApkSummary.text = "${validInfo.versionDisplay()} · ${validInfo.packageName}"

                            bindApkChips(ctx, validInfo)

                            val sizeText = DownloadTaskStore.formatBytes(
                                if (validInfo.fileSize > 0L) validInfo.fileSize else task.totalBytes
                            )
                            b.tvDlMeta.text = if (isUpdate) {
                                "$sizeText · 已通过 SHA-256 校验 · ${task.fileName}"
                            } else {
                                "$sizeText · ${task.fileName}"
                            }

                            b.root.isClickable = true
                            b.root.isFocusable = true
                            b.root.setOnClickListener { onOpenApkDetail(task, validInfo) }
                        } else {
                            b.tvDlBadge.text = "已完成"
                            b.tvDlBadge.setTextColor(ContextCompat.getColor(ctx, R.color.status_green_text))
                            b.tvDlMeta.text = when {
                                isUpdate -> "${DownloadTaskStore.formatBytes(task.totalBytes)} · 已通过 SHA-256 安全校验"
                                isApk && apkInfo != null && !apkInfo.valid ->
                                    "${DownloadTaskStore.formatBytes(task.totalBytes)} · ${apkInfo.errorReason.ifBlank { "安装包解析失败" }}"
                                else -> "${DownloadTaskStore.formatBytes(task.totalBytes)} · 已保存到 Download/iFlyTerm/"
                            }
                        }

                        b.btnDlPrimary.text = when {
                            isApk -> "安装"
                            canPreview -> "预览"
                            else -> "打开"
                        }
                        b.btnDlPrimary.setOnClickListener { onPrimaryCompleted(task) }
                        when {
                            isApk -> {
                                b.btnDlSecondary.visibility = View.VISIBLE
                                b.btnDlSecondary.text = "详情"
                                b.btnDlSecondary.setOnClickListener { onOpenApkDetail(task, apkInfo) }
                            }
                            canPreview -> {
                                b.btnDlSecondary.visibility = View.VISIBLE
                                b.btnDlSecondary.text = "其他应用"
                                b.btnDlSecondary.setOnClickListener { onOpenExternal(task) }
                            }
                            else -> {
                                b.btnDlSecondary.visibility = View.GONE
                            }
                        }
                    }
                }

                else -> {
                    val hasPart = task.downloadedBytes > 0L
                    b.tvDlBadge.text = if (hasPart && pct >= 0) "失败 $pct%" else "失败"
                    b.tvDlBadge.setTextColor(ContextCompat.getColor(ctx, R.color.status_red_text))
                    if (hasPart) {
                        b.pbDlProgress.visibility = View.VISIBLE
                        b.pbDlProgress.isIndeterminate = pct < 0
                        if (pct >= 0) b.pbDlProgress.progress = pct
                    } else {
                        b.pbDlProgress.visibility = View.GONE
                    }
                    b.tvDlMeta.text = buildString {
                        if (hasPart) {
                            append("已保留 ")
                            append(DownloadTaskStore.formatBytes(task.downloadedBytes))
                            if (task.totalBytes > 0) {
                                append(" / ")
                                append(DownloadTaskStore.formatBytes(task.totalBytes))
                            }
                            append(" · ")
                        }
                        append(task.errorMsg.ifBlank { if (hasPart) "下载中断，点击继续断点续传" else "下载中断，点击重试" })
                    }
                    b.btnDlPrimary.text = if (hasPart) "继续续传" else "重试"
                    b.btnDlPrimary.setOnClickListener { onResume(task) }
                    if (isUpdate) {
                        b.btnDlSecondary.visibility = View.VISIBLE
                        b.btnDlSecondary.text = "Release 页"
                        b.btnDlSecondary.setOnClickListener { onOpenReleasePage(task) }
                    } else {
                        b.btnDlSecondary.visibility = View.GONE
                    }
                }
            }

            b.btnDlDelete.setOnClickListener { onDelete(task, isFileMissing) }
        }

        private fun bindApkChips(ctx: Context, info: ApkInspectResult) {
            b.llDlApkChips.removeAllViews()
            // 1. Build type chip
            if (info.isDebuggable) {
                addChip(ctx, "Debug", R.color.status_amber_text, R.color.bg_state_bar_review, R.color.border_state_bar_review)
            } else {
                addChip(ctx, "Release", R.color.text_secondary, R.color.bg_badge, R.color.border_subtle)
            }

            // 2. Installed comparison chip
            when (info.comparison) {
                ApkInstallComparison.NOT_INSTALLED ->
                    addChip(ctx, "全新安装", R.color.accent_blue_text, R.color.bg_badge, R.color.border_subtle)
                ApkInstallComparison.UPGRADE -> {
                    val fromLabel = info.installedShortVersionLabel()
                    val toLabel = info.shortVersionLabel()
                    val label = if (fromLabel.isNotBlank() && toLabel.isNotBlank() && toLabel != "APK") {
                        "升级 $fromLabel→$toLabel"
                    } else {
                        "升级安装"
                    }
                    addChip(ctx, label, R.color.status_green_text, R.color.bg_transport_boost, R.color.border_transport_boost)
                }
                ApkInstallComparison.SAME_VERSION ->
                    addChip(ctx, "同版本", R.color.text_secondary, R.color.bg_badge, R.color.border_subtle)
                ApkInstallComparison.DOWNGRADE ->
                    addChip(ctx, "⚠ 降级", R.color.status_amber_text, R.color.bg_state_bar_review, R.color.border_state_bar_review)
                ApkInstallComparison.SIGNATURE_MISMATCH ->
                    addChip(ctx, "⚠ 签名冲突", R.color.status_red_text, R.color.bg_state_bar_error, R.color.border_state_bar_error)
            }

            // 3. Compatibility warning chip (only when incompatible)
            if (!info.abiCompatible) {
                addChip(ctx, "⚠ 架构不兼容", R.color.status_red_text, R.color.bg_state_bar_error, R.color.border_state_bar_error)
            } else if (!info.sdkCompatible) {
                addChip(ctx, "⚠ 需 API ${info.minSdk}+", R.color.status_red_text, R.color.bg_state_bar_error, R.color.border_state_bar_error)
            }

            b.hsvDlApkChips.visibility = if (b.llDlApkChips.childCount > 0) View.VISIBLE else View.GONE
        }

        private fun addChip(
            ctx: Context,
            label: String,
            @ColorRes textColorRes: Int,
            @ColorRes bgColorRes: Int,
            @ColorRes borderColorRes: Int
        ) {
            val tv = TextView(ctx).apply {
                text = label
                textSize = 10.5f
                includeFontPadding = false
                maxLines = 1
                setTextColor(ContextCompat.getColor(ctx, textColorRes))
                setPadding((7 * dp).toInt(), (2.5f * dp).toInt(), (7 * dp).toInt(), (2.5f * dp).toInt())
                background = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = 6f * dp
                    setColor(ContextCompat.getColor(ctx, bgColorRes))
                    setStroke((0.8f * dp).toInt().coerceAtLeast(1), ContextCompat.getColor(ctx, borderColorRes))
                }
            }
            val lp = LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            ).apply {
                if (b.llDlApkChips.childCount > 0) marginStart = (6 * dp).toInt()
            }
            b.llDlApkChips.addView(tv, lp)
        }

        private fun formatDownloadingMeta(task: DownloadTask): String = buildString {
            if (task.activeTierLabel.isNotBlank()) {
                append("${task.activeTierLabel} · ")
            }
            append(DownloadTaskStore.formatBytes(task.downloadedBytes))
            if (task.totalBytes > 0) {
                append(" / ${DownloadTaskStore.formatBytes(task.totalBytes)}")
            }
            if (task.speedBps > 0) {
                append(" · ${DownloadTaskStore.formatBytes(task.speedBps)}/s")
            }
        }
    }
}
