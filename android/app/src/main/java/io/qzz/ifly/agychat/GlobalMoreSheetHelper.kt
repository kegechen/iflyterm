package io.qzz.ifly.agychat

import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.res.ColorStateList
import android.content.res.Configuration
import android.graphics.Color
import android.graphics.Typeface
import android.net.Uri
import android.os.Build
import android.text.TextUtils
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import androidx.activity.OnBackPressedCallback
import java.util.WeakHashMap
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import com.google.android.material.bottomsheet.BottomSheetBehavior
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import com.google.android.material.materialswitch.MaterialSwitch
import io.qzz.ifly.agychat.data.AppUpdateManager
import io.qzz.ifly.agychat.data.AutoRetryConfig
import io.qzz.ifly.agychat.data.ServerUpgradeManager
import io.qzz.ifly.agychat.data.SoundEffectManager
import io.qzz.ifly.agychat.data.UpdateChannelLogic
import io.qzz.ifly.agychat.tsnet.TsnetStatus
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * Unified WeChat-Settings style categorized "更多" sheet + "关于 iFlyTerm" sheet.
 * Every Activity mounts the top-right "更多" entry and passes its page-specific groups,
 * while shared groups (外观与显示 / 文件与下载 / 系统与关于) stay consistent app-wide.
 */
object GlobalMoreSheetHelper {

    private const val OFFICIAL_WEBSITE_URL = "https://term.ifly.qzz.io/"
    private const val GITHUB_REPO_URL = "https://github.com/${AppUpdateManager.REPO_SLUG}"

    private val menuBackStack = MenuBackStack<Activity>()
    private val activePageDialogs = WeakHashMap<Activity, BottomSheetDialog>()
    private val activeOverlayDialogs = WeakHashMap<Activity, BottomSheetDialog>()
    private val suppressedClearDialogs = WeakHashMap<BottomSheetDialog, Boolean>()
    private val menuChainLifecycleBound = WeakHashMap<Activity, Boolean>()
    // Application-scoped coroutine for PC update-channel sync so dismissing the sheet
    // (e.g. tapping "立即检查" right after enabling Beta) never aborts the in-flight POST.
    private val channelSyncScope by lazy { CoroutineScope(SupervisorJob() + Dispatchers.IO) }

    private fun ensureLifecycleCleanupBound(activity: Activity) {
        if (menuChainLifecycleBound[activity] == true) return
        val owner = activity as? LifecycleOwner ?: return
        menuChainLifecycleBound[activity] = true
        runCatching {
            owner.lifecycle.addObserver(object : DefaultLifecycleObserver {
                override fun onResume(owner: LifecycleOwner) {
                    val frame = menuBackStack.consumePendingActivityRestore(activity) ?: return
                    if (activity.isFinishing || activity.isDestroyed) {
                        menuBackStack.clear(activity)
                        return
                    }
                    activity.window?.decorView?.post {
                        if (activity.isFinishing || activity.isDestroyed) {
                            menuBackStack.clear(activity)
                            return@post
                        }
                        if (activePageDialogs[activity] == null) {
                            frame.reopen()
                            menuBackStack.reconcileAfterReopen(activity, activePageDialogs[activity] != null)
                        }
                    }
                }

                override fun onDestroy(owner: LifecycleOwner) {
                    menuChainLifecycleBound.remove(activity)
                    dismissAllMenuSheets(activity)
                }
            })
        }
    }

    private fun dismissDialogSilently(dialog: BottomSheetDialog?) {
        if (dialog == null) return
        suppressedClearDialogs[dialog] = true
        if (dialog.isShowing) {
            runCatching { dialog.dismiss() }
        }
    }

    private fun dismissActiveOverlayOnly(activity: Activity) {
        val ov = activeOverlayDialogs.remove(activity)
        if (ov != null && ov.isShowing) {
            runCatching { ov.dismiss() }
        }
    }

    private fun attachPageDetachListener(activity: Activity, dialog: BottomSheetDialog) {
        val detachListener = object : View.OnAttachStateChangeListener {
            override fun onViewAttachedToWindow(v: View) = Unit
            override fun onViewDetachedFromWindow(v: View) {
                v.removeOnAttachStateChangeListener(this)
                val wasSuppressed = suppressedClearDialogs.remove(dialog) == true
                if (activePageDialogs[activity] === dialog) {
                    activePageDialogs.remove(activity)
                }
                if (!wasSuppressed &&
                    activePageDialogs[activity] == null &&
                    !menuBackStack.isPendingActivityRestore(activity)
                ) {
                    dismissActiveOverlayOnly(activity)
                    menuBackStack.clear(activity)
                }
            }
        }
        val decor = dialog.window?.decorView
        if (decor != null) {
            decor.addOnAttachStateChangeListener(detachListener)
            if (!dialog.isShowing) {
                decor.removeOnAttachStateChangeListener(detachListener)
                if (activePageDialogs[activity] === dialog) activePageDialogs.remove(activity)
                suppressedClearDialogs.remove(dialog)
            }
        } else {
            if (activePageDialogs[activity] === dialog) activePageDialogs.remove(activity)
            suppressedClearDialogs.remove(dialog)
        }
    }

    private fun attachOverlayDetachListener(activity: Activity, dialog: BottomSheetDialog) {
        val detachListener = object : View.OnAttachStateChangeListener {
            override fun onViewAttachedToWindow(v: View) = Unit
            override fun onViewDetachedFromWindow(v: View) {
                v.removeOnAttachStateChangeListener(this)
                if (activeOverlayDialogs[activity] === dialog) {
                    activeOverlayDialogs.remove(activity)
                }
            }
        }
        val decor = dialog.window?.decorView
        if (decor != null) {
            decor.addOnAttachStateChangeListener(detachListener)
            if (!dialog.isShowing) {
                decor.removeOnAttachStateChangeListener(detachListener)
                if (activeOverlayDialogs[activity] === dialog) activeOverlayDialogs.remove(activity)
            }
        } else {
            if (activeOverlayDialogs[activity] === dialog) activeOverlayDialogs.remove(activity)
        }
    }

    fun canGoBack(activity: Activity): Boolean = menuBackStack.canGoBack(activity)

    fun willHaveBackParent(activity: Activity, routeKey: String, isRoot: Boolean = false): Boolean =
        menuBackStack.willHaveBackParent(activity, routeKey, isRoot)

    /**
     * Pushes a page frame onto [activity]'s stateless [MenuBackStack], silently replaces any
     * currently displayed foreground page sheet (never stacking two page sheets), and shows [dialog].
     */
    fun pushPageAndShow(
        activity: Activity,
        routeKey: String,
        dialog: BottomSheetDialog,
        reopenSelf: () -> Unit,
        isRoot: Boolean = false,
        canDismissOnBack: () -> Boolean = { true }
    ): Boolean {
        if (activity.isFinishing || activity.isDestroyed) return false
        ensureLifecycleCleanupBound(activity)
        dismissActiveOverlayOnly(activity)
        val prevPage = activePageDialogs.remove(activity)
        if (prevPage != null && prevPage !== dialog) {
            dismissDialogSilently(prevPage)
        }
        val shown = if (dialog.isShowing) true else ThemeHelper.safeShowSheet(activity, dialog)
        if (!shown || !dialog.isShowing) {
            menuBackStack.clear(activity)
            return false
        }
        menuBackStack.pushPage(activity, MenuPageFrame(routeKey, reopenSelf), isRoot = isRoot)
        activePageDialogs[activity] = dialog
        dialog.onBackPressedDispatcher.addCallback(
            dialog,
            object : OnBackPressedCallback(true) {
                override fun handleOnBackPressed() {
                    if (!canDismissOnBack()) return
                    navigateBack(activity)
                }
            }
        )
        attachPageDetachListener(activity, dialog)
        return true
    }

    /**
     * Pops one level from [activity]'s [MenuBackStack] and reopens the parent frame (if any).
     */
    fun navigateBack(activity: Activity): Boolean {
        val current = activePageDialogs.remove(activity) ?: return false
        dismissActiveOverlayOnly(activity)
        val parent = menuBackStack.popForBack(activity)
        dismissDialogSilently(current)
        if (parent != null) {
            if (!activity.isFinishing && !activity.isDestroyed) {
                val anchor = activity.window?.decorView
                if (anchor != null) {
                    anchor.post {
                        if (activity.isFinishing || activity.isDestroyed) {
                            menuBackStack.clear(activity)
                            return@post
                        }
                        if (activePageDialogs[activity] == null) {
                            parent.reopen()
                            menuBackStack.reconcileAfterReopen(activity, activePageDialogs[activity] != null)
                        }
                    }
                } else {
                    parent.reopen()
                    menuBackStack.reconcileAfterReopen(activity, activePageDialogs[activity] != null)
                }
            } else {
                menuBackStack.clear(activity)
            }
            return true
        }
        menuBackStack.clear(activity)
        return false
    }

    /**
     * Shows or registers a 3rd-level confirmation / picker overlay ABOVE the active page sheet
     * WITHOUT touching [MenuBackStack]. Pressing Back, Cancel, or tapping scrim dismisses ONLY
     * this overlay, leaving the underlying 2nd-level page sheet intact.
     */
    fun showOverlaySheet(
        activity: Activity,
        dialog: BottomSheetDialog,
        canDismissOnBack: () -> Boolean = { true }
    ): Boolean {
        if (activity.isFinishing || activity.isDestroyed) return false
        ensureLifecycleCleanupBound(activity)
        val prevOverlay = activeOverlayDialogs.remove(activity)
        if (prevOverlay != null && prevOverlay !== dialog && prevOverlay.isShowing) {
            runCatching { prevOverlay.dismiss() }
        }
        val shown = if (dialog.isShowing) true else ThemeHelper.safeShowSheet(activity, dialog)
        if (!shown || !dialog.isShowing) return false
        activeOverlayDialogs[activity] = dialog
        dialog.onBackPressedDispatcher.addCallback(
            dialog,
            object : OnBackPressedCallback(true) {
                override fun handleOnBackPressed() {
                    if (!canDismissOnBack()) return
                    if (dialog.isShowing) runCatching { dialog.dismiss() }
                }
            }
        )
        attachOverlayDetachListener(activity, dialog)
        return true
    }

    /**
     * Launches a sub-Activity from an active menu sheet while keeping [MenuBackStack] alive for
     * one-shot restoration on host `onResume`.
     */
    fun launchActivityFromMore(activity: Activity, startBlock: () -> Unit) {
        if (activity.isFinishing || activity.isDestroyed) return
        ensureLifecycleCleanupBound(activity)
        val hasStack = menuBackStack.markPendingActivityRestore(activity)
        if (hasStack) {
            dismissActiveOverlayOnly(activity)
            val current = activePageDialogs.remove(activity)
            dismissDialogSilently(current)
        }
        runCatching { startBlock() }.onFailure {
            menuBackStack.clear(activity)
            throw it
        }
    }

    fun clearPendingActivityRestore(activity: Activity) {
        menuBackStack.clearPendingActivityRestore(
            owner = activity,
            clearStack = activePageDialogs[activity] == null
        )
    }

    fun dismissAllMenuSheets(activity: Activity) {
        menuBackStack.clear(activity)
        dismissActiveOverlayOnly(activity)
        val page = activePageDialogs.remove(activity)
        if (page != null) {
            dismissDialogSilently(page)
        }
    }

    data class MenuGroup(
        val title: String,
        val items: List<MenuItem>
    )

    sealed class MenuItem {
        data class Action(
            val title: String,
            val value: String = "",
            val subtitle: String = "",
            val isDangerous: Boolean = false,
            val isWarning: Boolean = false,
            val showChevron: Boolean = true,
            val dismissOnClick: Boolean = true,
            val onClick: (() -> Unit)? = null
        ) : MenuItem()

        /**
         * In-place boolean toggle row that updates its right-side label without dismissing the sheet.
         */
        data class Toggle(
            val title: String,
            val subtitle: String = "",
            val initialChecked: Boolean,
            val checkedLabel: String = "已开启",
            val uncheckedLabel: String = "已关闭",
            val onToggle: (Boolean) -> Unit
        ) : MenuItem()

        data object ThemeSelector : MenuItem()

        data class QuickKeyChips(
            val keys: List<Pair<String, () -> Unit>>,
            val title: String = "终端快捷键"
        ) : MenuItem()
    }

    fun show(
        context: Activity,
        scope: CoroutineScope,
        pageSubtitle: String,
        pageGroups: List<MenuGroup>,
        includeDownloadsShortcut: Boolean = true,
        includeDiagShortcut: Boolean = true,
        includeUpdateShortcut: Boolean = true,
        collapseSystemSettings: Boolean = false,
        onServerUpgradeStateChanged: (() -> Unit)? = null,
        routeKey: String = "",
        isRoot: Boolean = true,
        reopenProvider: (() -> Unit)? = null
    ) {
        val effRouteKey = routeKey.ifBlank {
            if (isRoot) "more_${context.javaClass.simpleName}" else "more_global_settings"
        }
        val showBack = willHaveBackParent(context, effRouteKey, isRoot = isRoot)
        val (sheet, root) = createSettingsSheet(context)
        val headerTitle = if (!isRoot && effRouteKey == "more_global_settings") "全局设置" else "更多"
        root.addView(
            ThemeHelper.createSheetHeader(
                context = context,
                title = headerTitle,
                subtitle = pageSubtitle,
                onBack = if (showBack) { { navigateBack(context) } } else null,
                onClose = { dismissAllMenuSheets(context) }
            )
        )

        val allGroups = mutableListOf<MenuGroup>()
        for (g in pageGroups) {
            if (g.items.isNotEmpty()) allGroups.add(g)
        }

        if (collapseSystemSettings) {
            allGroups.add(
                MenuGroup(
                    title = "全局设置",
                    items = listOf(
                        MenuItem.Action(
                            title = "全局设置",
                            value = "外观 / 音效 / 直连 / 关于",
                            subtitle = "下载管理、主题与语音音效、直连加速、诊断日志与更新"
                        ) {
                            show(
                                context = context,
                                scope = scope,
                                pageSubtitle = "全局设置与系统偏好",
                                pageGroups = emptyList(),
                                includeDownloadsShortcut = true,
                                includeDiagShortcut = includeDiagShortcut,
                                includeUpdateShortcut = includeUpdateShortcut,
                                collapseSystemSettings = false,
                                onServerUpgradeStateChanged = onServerUpgradeStateChanged,
                                routeKey = "more_global_settings",
                                isRoot = false
                            )
                        }
                    )
                )
            )
        } else {
        if (includeDownloadsShortcut) {
            allGroups.add(
                MenuGroup(
                    title = "文件与下载",
                    items = listOf(
                        MenuItem.Action(
                            title = "下载管理",
                            subtitle = "查看下载进度与 Download/iFlyTerm/ 本地文件"
                        ) {
                            launchActivityFromMore(context) {
                                context.startActivity(
                                    Intent(context, DownloadManagerActivity::class.java).apply {
                                        addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP)
                                    }
                                )
                            }
                        },
                        MenuItem.Action(
                            title = StoragePrivacyCacheSheetHelper.MENU_TITLE,
                            value = StoragePrivacyCacheSheetHelper.getMoreMenuSummary(context),
                            subtitle = "AES-256 本地加密缓存、容量配额与单机隐私策略"
                        ) {
                            StoragePrivacyCacheSheetHelper.show(context)
                        }
                    )
                )
            )
        }

        allGroups.add(
            MenuGroup(
                title = "界面与体验",
                items = listOf(
                    MenuItem.Toggle(
                        title = "显示顶部角色筛选栏",
                        subtitle = "在会话列表顶部按角色快速筛选会话",
                        initialChecked = AgyChatApp.instance.isShowRoleFilterBarEnabled(),
                        checkedLabel = "已开启",
                        uncheckedLabel = "已关闭"
                    ) { enabled ->
                        AgyChatApp.instance.setShowRoleFilterBarEnabled(enabled)
                    }
                )
            )
        )

        allGroups.add(
            MenuGroup(
                title = "外观与音效",
                items = listOf(
                    MenuItem.ThemeSelector,
                    MenuItem.Action(
                        title = "手机端语音音效",
                        value = SoundEffectManager.summaryBadgeText(),
                        subtitle = "独立于电脑播放，可复用电脑端语音包并支持试听"
                    ) {
                        SoundSettingsSheetHelper.show(context, scope)
                    }
                )
            )
        )

        if (BuildConfig.IS_VOICE_BETA) {
            val installed = io.qzz.ifly.agychat.voice.VoiceModelPluginStore.hasAnyInstalledPack(context)
            val voiceItems = listOf(
                MenuItem.Action(
                    title = "语音插件设置 (Beta)",
                    value = if (installed) "已安装" else "未安装",
                    subtitle = if (installed) {
                        "自定义助手名字、切换女声/男声与模型管理（进入任意会话点电话图标通话）"
                    } else {
                        "按需下载开源流式语音模型包（默认 0 MB 占用）"
                    }
                ) {
                    launchActivityFromMore(context) {
                        context.startActivity(
                            Intent(context, io.qzz.ifly.agychat.voice.VoicePluginSettingsActivity::class.java).apply {
                                addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP)
                            }
                        )
                    }
                }
            )
            allGroups.add(MenuGroup(title = "语音插件 (Beta)", items = voiceItems))
        }

        val sysItems = mutableListOf<MenuItem>()
        val app = AgyChatApp.instance
        val activeHostId = app.getActiveHostId()
        val hasWebSessionsInPageGroups = pageGroups.any { g ->
            g.items.any { it is MenuItem.Action && it.title == "已授权网页会话" }
        }
        val activeHost = app.getActiveHost()
        val isRelayReady = activeHost != null &&
            activeHost.mode == ConnectionMode.RELAY &&
            activeHost.hasRelayConfigured()
        if (!hasWebSessionsInPageGroups && activeHost != null && isRelayReady) {
            sysItems.add(
                MenuItem.Action(
                    title = "已授权网页会话",
                    value = activeHost.name,
                    subtitle = "查看并管理当前电脑的公网网页登录会话与一键下线"
                ) {
                    WebLoginSheetHelper.showWebSessionsSheet(context, activeHost)
                }
            )
        }
        sysItems.add(
            MenuItem.Action(
                title = "直连加速策略",
                value = p2pModeShortLabel(app.getP2PMode()),
                subtitle = "控制局域网与跨网点对点直连探测"
            ) {
                showP2PModeSheet(context)
            }
        )
        if (activeHostId.isNotBlank()) {
            sysItems.add(
                MenuItem.Action(
                    title = "失败自动续跑（发“继续”）",
                    subtitle = "控制电脑端遇到 agy POST 报错时是否自动重试及退避间隔"
                ) {
                    showAutoRetrySettingsSheet(context, scope)
                }
            )
        }
        if (includeDiagShortcut) {
            sysItems.add(
                MenuItem.Action(
                    title = "系统健康自检与自愈",
                    subtitle = "一键巡检 5 项核心链路、自动修复安全问题并导出脱敏诊断包"
                ) {
                    Wave3DoctorSheetHelper.show(context, scope, initialRefresh = true)
                }
            )
            sysItems.add(
                MenuItem.Action(
                    title = "连接诊断日志",
                    subtitle = "查看、复制或上传实时隧道诊断信息"
                ) {
                    launchActivityFromMore(context) {
                        context.startActivity(
                            Intent(context, DiagLogActivity::class.java).apply {
                                addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP)
                            }
                        )
                    }
                }
            )
        }
        val betaChannelOn = AppUpdateManager.isBetaChannelEnabled(context)
        sysItems.add(
            MenuItem.Action(
                title = "实验功能",
                value = if (betaChannelOn) "体验版" else "正式版",
                subtitle = "开启 Beta 体验版更新通道，协同手机与电脑端接收预发布更新"
            ) {
                showExperimentalFeaturesSheet(context, scope, onServerUpgradeStateChanged)
            }
        )
        if (includeUpdateShortcut) {
            sysItems.add(
                MenuItem.Action(
                    title = "检查应用更新",
                    value = "v${BuildConfig.VERSION_NAME}"
                ) {
                    AppUpdateManager.checkAndPromptIfNeeded(context, scope, manual = true)
                }
            )
        }
        val serverHealth = app.getServerHealth(activeHostId)
        val upgradeStatus = ServerUpgradeManager.getHostStatus(activeHostId, serverHealth)
        if (serverHealth != null && (serverHealth.serverVersion.isNotBlank() ||
                serverHealth.versionMissing ||
                serverHealth.frozenVersions.isNotEmpty() || serverHealth.lastRollback != null)
        ) {
            val statusSummary = when {
                upgradeStatus.kind == ServerUpgradeManager.StatusKind.UPGRADING -> "↻ ${upgradeStatus.shortLabel}"
                serverHealth.frozenVersions.isNotEmpty() -> "⚠ 已冻结 ${serverHealth.frozenVersions.joinToString(", ")}"
                upgradeStatus.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED -> "⚠ ${upgradeStatus.shortLabel}"
                serverHealth.lastRollback != null -> "⚠ 已回退至 ${serverHealth.lastRollback.toVersion}"
                serverHealth.stagedUpdateVersion.isNotBlank() -> "待升级 ${serverHealth.stagedUpdateVersion}"
                else -> "运行正常"
            }
            val displayVer = when {
                serverHealth.versionMissing -> "⚠ 旧版本"
                upgradeStatus.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED -> "⚠ ${serverHealth.serverVersion}"
                else -> serverHealth.serverVersion.ifBlank { "已连接" }
            }
            sysItems.add(
                MenuItem.Action(
                    title = "当前主机服务端状态",
                    value = displayVer,
                    subtitle = buildString {
                        append(app.getActiveHostName())
                        append(" · ")
                        append(statusSummary)
                        if (serverHealth.lkgVersion.isNotBlank()) {
                            append(" · 稳定备份 ${serverHealth.lkgVersion}")
                        }
                    },
                    isDangerous = serverHealth.frozenVersions.isNotEmpty(),
                    isWarning = serverHealth.frozenVersions.isEmpty() &&
                        upgradeStatus.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED
                ) {
                    showAboutSheet(context, scope, onServerUpgradeStateChanged)
                }
            )
        }
        sysItems.add(
            MenuItem.Action(
                title = "关于 iFlyTerm",
                value = "v${BuildConfig.VERSION_NAME}"
            ) {
                showAboutSheet(context, scope, onServerUpgradeStateChanged)
            }
        )
        allGroups.add(MenuGroup(title = "系统与关于", items = sysItems))
        }

        val body = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
        }
        allGroups.forEachIndexed { idx, group ->
            body.addView(buildGroupSection(context, sheet, group, isFirst = idx == 0))
        }

        val maxH = (context.resources.displayMetrics.heightPixels * 0.76f).toInt()
        val scroll = MaxHeightScrollView(context, maxH).apply {
            isVerticalScrollBarEnabled = false
            addView(body)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        val reopenFn: () -> Unit = reopenProvider ?: {
            show(
                context = context,
                scope = scope,
                pageSubtitle = pageSubtitle,
                pageGroups = pageGroups,
                includeDownloadsShortcut = includeDownloadsShortcut,
                includeDiagShortcut = includeDiagShortcut,
                includeUpdateShortcut = includeUpdateShortcut,
                collapseSystemSettings = collapseSystemSettings,
                onServerUpgradeStateChanged = onServerUpgradeStateChanged,
                routeKey = effRouteKey,
                isRoot = isRoot
            )
        }
        attachLifecycleAndShow(
            activity = context,
            dialog = sheet,
            root = root,
            routeKey = effRouteKey,
            reopenSelf = reopenFn,
            isRoot = isRoot
        )
    }

    fun p2pModeDisplayName(mode: String): String = when (TsnetStatus.normalizeP2PMode(mode)) {
        TsnetStatus.P2P_MODE_LAN_ONLY -> "仅局域网直连"
        TsnetStatus.P2P_MODE_OFF -> "关闭直连"
        else -> "自动直连（推荐）"
    }

    fun p2pModeShortLabel(mode: String): String = when (TsnetStatus.normalizeP2PMode(mode)) {
        TsnetStatus.P2P_MODE_LAN_ONLY -> "仅局域网"
        TsnetStatus.P2P_MODE_OFF -> "已关闭"
        else -> "自动直连"
    }

    fun formatNatTypeLabel(natType: String): String = when (natType.trim().lowercase(java.util.Locale.US)) {
        TsnetStatus.NAT_CONE -> "圆锥 NAT"
        TsnetStatus.NAT_SYMMETRIC -> "对称 NAT"
        TsnetStatus.NAT_UNKNOWN -> "未知"
        else -> natType.trim()
    }

    private data class P2PModeOption(
        val value: String,
        val title: String,
        val description: String
    )

    private val P2P_MODE_OPTIONS = listOf(
        P2PModeOption(
            value = TsnetStatus.P2P_MODE_AUTO,
            title = "自动直连（推荐）",
            description = "同局域网优先直连，跨网借助公网地址探测穿透，显著降低中转延迟与流量"
        ),
        P2PModeOption(
            value = TsnetStatus.P2P_MODE_LAN_ONLY,
            title = "仅局域网直连",
            description = "仅同局域网直连，绝不访问任何外部探测服务器（适合企业内网或强隐私需求）"
        ),
        P2PModeOption(
            value = TsnetStatus.P2P_MODE_OFF,
            title = "关闭直连",
            description = "始终走端到端加密公网中转"
        )
    )

    private const val STUN_PRIVACY_NOTE =
        "隐私说明：开启自动直连时，跨网穿透会向外部探测服务器查询本机出口 IP（仅用于建立点对点通道，不传输任何对话内容）；如介意可切至「仅局域网直连」。"

    /**
     * Reusable 3-option P2P direct acceleration policy selector + STUN privacy notice.
     * Mounted inline in MainActivity's network status sheet and standalone in showP2PModeSheet().
     */
    fun buildP2PModeSelectorView(
        context: Context,
        showSectionTitle: Boolean = true,
        onModeSelected: ((String) -> Unit)? = null
    ): LinearLayout {
        val app = AgyChatApp.instance
        val dp = context.resources.displayMetrics.density
        val container = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
        }
        if (showSectionTitle) {
            container.addView(TextView(context).apply {
                text = "直连加速策略"
                textSize = 12f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                setPadding((2 * dp).toInt(), (2 * dp).toInt(), (2 * dp).toInt(), (6 * dp).toInt())
            })
        }

        data class OptionViews(
            val value: String,
            val card: LinearLayout,
            val tvTitle: TextView,
            val tvCheck: TextView,
            val tvDesc: TextView
        )

        val rows = mutableListOf<OptionViews>()

        fun applySelection(activeMode: String) {
            val accentColor = ContextCompat.getColor(context, R.color.accent_blue)
            val primaryColor = ContextCompat.getColor(context, R.color.text_primary)
            val secondaryColor = ContextCompat.getColor(context, R.color.text_secondary)
            val mutedColor = ContextCompat.getColor(context, R.color.text_muted)
            for (r in rows) {
                val selected = r.value == activeMode
                r.card.setBackgroundResource(if (selected) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
                r.tvTitle.setTextColor(if (selected) accentColor else primaryColor)
                r.tvTitle.setTypeface(null, if (selected) Typeface.BOLD else Typeface.NORMAL)
                r.tvCheck.visibility = if (selected) View.VISIBLE else View.GONE
                r.tvDesc.setTextColor(if (selected) secondaryColor else mutedColor)
            }
        }

        P2P_MODE_OPTIONS.forEachIndexed { idx, opt ->
            val card = LinearLayout(context).apply {
                orientation = LinearLayout.VERTICAL
                setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
                isClickable = true
                isFocusable = true
            }
            val titleRow = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            val tvTitle = TextView(context).apply {
                text = opt.title
                textSize = 13f
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
            }
            val tvCheck = TextView(context).apply {
                text = "✓"
                textSize = 13.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(context, R.color.accent_blue))
                setPadding((8 * dp).toInt(), 0, 0, 0)
            }
            titleRow.addView(tvTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            titleRow.addView(tvCheck)
            card.addView(titleRow)

            val tvDesc = TextView(context).apply {
                text = opt.description
                textSize = 11.5f
                setLineSpacing(0f, 1.22f)
                setPadding(0, (3 * dp).toInt(), 0, 0)
            }
            card.addView(tvDesc)

            rows.add(OptionViews(opt.value, card, tvTitle, tvCheck, tvDesc))
            card.setOnClickListener {
                val applied = app.setP2PMode(opt.value)
                applySelection(applied)
                Toast.makeText(
                    context,
                    "直连加速策略：${p2pModeDisplayName(applied)}（立即生效）",
                    Toast.LENGTH_SHORT
                ).show()
                onModeSelected?.invoke(applied)
            }

            container.addView(
                card,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    if (idx > 0) topMargin = (6 * dp).toInt()
                }
            )
        }

        applySelection(app.getP2PMode())

        container.addView(TextView(context).apply {
            text = STUN_PRIVACY_NOTE
            textSize = 11f
            setLineSpacing(0f, 1.28f)
            setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            setPadding((2 * dp).toInt(), (8 * dp).toInt(), (2 * dp).toInt(), (2 * dp).toInt())
        })

        return container
    }

    fun showP2PModeSheet(
        context: Activity,
        onModeChanged: ((String) -> Unit)? = null
    ) {
        if (context.isFinishing || context.isDestroyed) return
        val dp = context.resources.displayMetrics.density
        val showBack = willHaveBackParent(context, "p2p_mode")
        val (sheet, root) = createSettingsSheet(context)
        root.addView(
            ThemeHelper.createSheetHeader(
                context = context,
                title = "直连加速策略",
                subtitle = "对公网加密中转主机生效，修改后立即生效",
                onBack = if (showBack) { { navigateBack(context) } } else null,
                onClose = { dismissAllMenuSheets(context) }
            )
        )

        val body = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (4 * dp).toInt(), 0, (4 * dp).toInt())
        }
        body.addView(
            buildP2PModeSelectorView(
                context = context,
                showSectionTitle = false,
                onModeSelected = { mode ->
                    onModeChanged?.invoke(mode)
                }
            )
        )
        val btnClose = MaterialButton(
            context, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "完成"
            textSize = 13.5f
            setOnClickListener {
                if (canGoBack(context)) navigateBack(context) else dismissAllMenuSheets(context)
            }
        }
        body.addView(
            btnClose,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (10 * dp).toInt()
            }
        )

        val maxH = (context.resources.displayMetrics.heightPixels * 0.74f).toInt()
        val scroll = MaxHeightScrollView(context, maxH).apply {
            isVerticalScrollBarEnabled = false
            addView(body)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        attachLifecycleAndShow(
            activity = context,
            dialog = sheet,
            root = root,
            routeKey = "p2p_mode",
            reopenSelf = { showP2PModeSheet(context, onModeChanged) }
        )
    }

    fun showAutoRetrySettingsSheet(
        context: Activity,
        scope: CoroutineScope
    ) {
        if (context.isFinishing || context.isDestroyed) return
        val app = AgyChatApp.instance
        val hostId = app.getActiveHostId()
        val hostEpoch = app.currentHostEpoch()
        if (hostId.isBlank()) {
            Toast.makeText(context, "请先选择目标电脑主机", Toast.LENGTH_SHORT).show()
            return
        }
        val dp = context.resources.displayMetrics.density
        val showBack = willHaveBackParent(context, "auto_retry")
        val (sheet, root) = createSettingsSheet(context)
        root.addView(
            ThemeHelper.createSheetHeader(
                context = context,
                title = "失败自动续跑设置",
                subtitle = "仅在 agy 空闲且遇到 POST 请求失败时触发，实时同步到「${app.getActiveHostName()}」全部终端",
                onBack = if (showBack) { { navigateBack(context) } } else null,
                onClose = { dismissAllMenuSheets(context) }
            )
        )

        val content = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (4 * dp).toInt(), 0, (4 * dp).toInt())
        }
        val tvStatus = TextView(context).apply {
            text = "正在读取电脑端配置..."
            textSize = 13f
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            setPadding(0, (4 * dp).toInt(), 0, (10 * dp).toInt())
        }
        content.addView(tvStatus)

        val btnToggle = MaterialButton(context).apply {
            text = "加载中..."
            textSize = 13.5f
            isEnabled = false
        }
        content.addView(
            btnToggle,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )

        val paramsBox = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
        }

        fun buildChipRow(
            label: String,
            options: List<Pair<String, Int>>,
            onPick: (Int) -> Unit
        ): List<Pair<TextView, Int>> {
            paramsBox.addView(ThemeHelper.createFieldLabel(context, label))
            val scroll = android.widget.HorizontalScrollView(context).apply {
                isHorizontalScrollBarEnabled = false
            }
            val row = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                setPadding(0, (2 * dp).toInt(), 0, (8 * dp).toInt())
            }
            val chips = mutableListOf<Pair<TextView, Int>>()
            for ((txt, value) in options) {
                val tv = TextView(context).apply {
                    text = txt
                    textSize = 12.5f
                    setPadding((12 * dp).toInt(), (6 * dp).toInt(), (12 * dp).toInt(), (6 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener { onPick(value) }
                }
                chips.add(tv to value)
                row.addView(
                    tv,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        marginEnd = (8 * dp).toInt()
                    }
                )
            }
            scroll.addView(row)
            paramsBox.addView(scroll)
            return chips
        }

        var currentCfg: AutoRetryConfig? = null
        var saving = false
        var fetchJob: Job? = null
        var saveJob: Job? = null
        lateinit var maxChips: List<Pair<TextView, Int>>
        lateinit var delayChips: List<Pair<TextView, Int>>
        lateinit var coolChips: List<Pair<TextView, Int>>

        fun isHostAndSheetValid(): Boolean =
            !context.isFinishing &&
                !context.isDestroyed &&
                sheet.isShowing &&
                app.getActiveHostId() == hostId &&
                app.currentHostEpoch() == hostEpoch

        fun applyChipSelection(chips: List<Pair<TextView, Int>>, selectedVal: Int, interactive: Boolean) {
            for ((tv, v) in chips) {
                val sel = v == selectedVal
                tv.setBackgroundResource(if (sel) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
                tv.setTextColor(
                    ContextCompat.getColor(
                        context,
                        if (sel) R.color.accent_blue else R.color.text_secondary
                    )
                )
                tv.isEnabled = interactive
                tv.alpha = if (interactive) 1f else 0.55f
            }
        }

        fun updateControlsInteractivity(cfg: AutoRetryConfig) {
            val effectiveOn = cfg.enabled && !cfg.envForcedOff
            val interactive = !saving && !cfg.envForcedOff
            btnToggle.isEnabled = interactive
            applyChipSelection(maxChips, cfg.maxAttempts, interactive && effectiveOn)
            applyChipSelection(delayChips, cfg.baseDelaySec, interactive && effectiveOn)
            applyChipSelection(coolChips, cfg.cooldownSec, interactive && effectiveOn)
        }

        fun renderConfig(cfg: AutoRetryConfig) {
            currentCfg = cfg
            val effectiveOn = cfg.enabled && !cfg.envForcedOff
            btnToggle.text = when {
                cfg.envForcedOff -> "已被环境变量强制关闭"
                effectiveOn -> "自动续跑：已开启（点击关闭）"
                else -> "自动续跑：已关闭（点击开启）"
            }
            tvStatus.text = when {
                cfg.envForcedOff -> "已被本机环境变量关闭自动重试，所有终端均已禁用自动重试。"
                effectiveOn -> "当前策略：最多 ${cfg.maxAttempts} 次，首轮等待 ${cfg.baseDelaySec}s（线性退避），发后冷却 ${cfg.cooldownSec}s，文案「${cfg.prompt}」。"
                else -> "当前已关闭，遇到请求失败时不再自动向终端发送「${cfg.prompt}」。"
            }
            paramsBox.visibility = if (effectiveOn) View.VISIBLE else View.GONE
            updateControlsInteractivity(cfg)
        }

        fun submitPatch(
            enabled: Boolean? = null,
            maxAttempts: Int? = null,
            baseDelaySec: Int? = null,
            cooldownSec: Int? = null
        ) {
            val cfg = currentCfg ?: return
            if (saving || cfg.envForcedOff) return
            if (!isHostAndSheetValid()) {
                if (!context.isFinishing && !context.isDestroyed) {
                    Toast.makeText(context, "主机已切换，已取消保存", Toast.LENGTH_SHORT).show()
                }
                return
            }
            saving = true
            updateControlsInteractivity(cfg)
            val tag = HostTag(hostId, hostEpoch)
            saveJob = scope.launch {
                try {
                    val saved = withContext(Dispatchers.IO) {
                        app.api.updateAutoRetryConfig(
                            enabled = enabled,
                            maxAttempts = maxAttempts,
                            baseDelaySec = baseDelaySec,
                            cooldownSec = cooldownSec,
                            hostTag = tag
                        )
                    }
                    if (!isHostAndSheetValid()) return@launch
                    saving = false
                    renderConfig(saved)
                    val toastText = when {
                        saved.envForcedOff -> "电脑端已被环境变量强制禁用自动续跑"
                        saved.enabled -> "自动续跑配置已生效"
                        else -> "已关闭自动续跑"
                    }
                    Toast.makeText(context, toastText, Toast.LENGTH_SHORT).show()
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (t is HostSwitchingException || !isHostAndSheetValid()) {
                        return@launch
                    }
                    Toast.makeText(context, "保存失败: ${t.message}", Toast.LENGTH_LONG).show()
                } finally {
                    saving = false
                    if (isHostAndSheetValid()) {
                        currentCfg?.let { renderConfig(it) }
                    }
                }
            }
        }

        maxChips = buildChipRow(
            "最大连续重试次数",
            listOf("1 次" to 1, "2 次" to 2, "3 次" to 3, "5 次" to 5)
        ) { v ->
            if (currentCfg?.maxAttempts == v) return@buildChipRow
            submitPatch(maxAttempts = v)
        }

        delayChips = buildChipRow(
            "首轮等待延迟（后续线性退避）",
            listOf("5s" to 5, "10s" to 10, "15s" to 15, "30s" to 30)
        ) { v ->
            if (currentCfg?.baseDelaySec == v) return@buildChipRow
            submitPatch(baseDelaySec = v)
        }

        coolChips = buildChipRow(
            "发送后冷却时间（防连发）",
            listOf("10s" to 10, "15s" to 15, "30s" to 30, "60s" to 60)
        ) { v ->
            if (currentCfg?.cooldownSec == v) return@buildChipRow
            submitPatch(cooldownSec = v)
        }

        btnToggle.setOnClickListener {
            val cfg = currentCfg ?: return@setOnClickListener
            if (cfg.envForcedOff) return@setOnClickListener
            submitPatch(enabled = !cfg.enabled)
        }

        content.addView(paramsBox)
        val btnClose = MaterialButton(
            context, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "关闭"
            textSize = 13.5f
            setOnClickListener { sheet.dismiss() }
        }
        content.addView(
            btnClose,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (8 * dp).toInt()
            }
        )

        val maxH = (context.resources.displayMetrics.heightPixels * 0.72f).toInt()
        val scroll = MaxHeightScrollView(context, maxH).apply {
            isVerticalScrollBarEnabled = false
            addView(content)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        attachLifecycleAndShow(
            activity = context,
            dialog = sheet,
            root = root,
            routeKey = "auto_retry",
            reopenSelf = { showAutoRetrySettingsSheet(context, scope) }
        ) {
            fetchJob?.cancel()
            saveJob?.cancel()
        }

        val tag = HostTag(hostId, hostEpoch)
        fetchJob = scope.launch {
            try {
                val cfg = withContext(Dispatchers.IO) {
                    app.api.getAutoRetryConfig(hostTag = tag)
                }
                if (!isHostAndSheetValid()) return@launch
                renderConfig(cfg)
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (t is HostSwitchingException || !isHostAndSheetValid()) {
                    return@launch
                }
                tvStatus.text = t.message ?: "读取失败，请确认电脑端已在线"
                btnToggle.text = "暂不可用"
                btnToggle.isEnabled = false
            }
        }
    }

    fun showExperimentalFeaturesSheet(
        context: Activity,
        scope: CoroutineScope,
        onServerUpgradeStateChanged: (() -> Unit)? = null
    ) {
        if (context.isFinishing || context.isDestroyed) return
        val dp = context.resources.displayMetrics.density
        val isDark = (context.resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK) ==
            Configuration.UI_MODE_NIGHT_YES
        val app = AgyChatApp.instance
        val activeHostId = app.getActiveHostId()
        val activeEpoch = app.currentHostEpoch()
        val activeHostName = app.getActiveHostName().ifBlank { "当前电脑" }

        val showBack = willHaveBackParent(context, "experimental_beta")
        val (sheet, root) = createSettingsSheet(context)
        sheet.behavior.isDraggable = false
        val currentEdition = if (BuildConfig.IS_VOICE_BETA) {
            "当前手机：体验版 v${BuildConfig.VERSION_NAME}"
        } else {
            "当前手机：标准正式版 v${BuildConfig.VERSION_NAME}"
        }
        root.addView(
            ThemeHelper.createSheetHeader(
                context = context,
                title = "实验功能",
                subtitle = currentEdition,
                onBack = if (showBack) { { navigateBack(context) } } else null,
                onClose = { dismissAllMenuSheets(context) }
            )
        )

        val content = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (4 * dp).toInt(), 0, (4 * dp).toInt())
        }

        // 1. Info card explaining dual-end Beta channel
        val infoCard = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPadding((14 * dp).toInt(), (12 * dp).toInt(), (14 * dp).toInt(), (12 * dp).toInt())
            background = android.graphics.drawable.GradientDrawable().apply {
                setColor(ContextCompat.getColor(context, R.color.bg_card))
                cornerRadius = 12 * dp
                setStroke((1 * dp).toInt().coerceAtLeast(1), ContextCompat.getColor(context, R.color.border_subtle))
            }
        }
        infoCard.addView(TextView(context).apply {
            text = "什么是体验版（Beta）？"
            textSize = 13.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
        })
        infoCard.addView(TextView(context).apply {
            text = "• 开启后，手机与当前连接的电脑端将协同接收最新预发布更新（如 vX.Y.Z-beta）\n" +
                "• 手机端原地升级保留全部主机与配置；电脑端自动验签升级并在异常时自动回退\n" +
                "• 随时可切回正式版，不会降级当前版本，下个更高正式版发布时自动平滑回归"
            textSize = 12.5f
            setLineSpacing(3 * dp, 1f)
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            setPadding(0, (6 * dp).toInt(), 0, 0)
        })
        content.addView(
            infoCard,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (12 * dp).toInt()
            }
        )

        // 2. Main switch card + compact sub-row for PC auto-sync
        val switchCard = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            background = android.graphics.drawable.GradientDrawable().apply {
                setColor(ContextCompat.getColor(context, R.color.bg_card))
                cornerRadius = 12 * dp
                setStroke((1 * dp).toInt().coerceAtLeast(1), ContextCompat.getColor(context, R.color.border_subtle))
            }
        }

        val toggleRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (56 * dp).toInt()
            setPadding((14 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt())
        }
        val toggleTextCol = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
        }
        val tvToggleTitle = TextView(context).apply {
            text = "体验版（Beta）更新通道"
            textSize = 14.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
        }
        val tvToggleSub = TextView(context).apply {
            textSize = 12f
            setLineSpacing(2 * dp, 1f)
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            setPadding(0, (3 * dp).toInt(), 0, 0)
        }
        toggleTextCol.addView(tvToggleTitle)
        toggleTextCol.addView(tvToggleSub)
        toggleRow.addView(
            toggleTextCol,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (10 * dp).toInt()
            }
        )

        val swBeta = MaterialSwitch(context).apply {
            isChecked = AppUpdateManager.isBetaChannelEnabled(context)
            contentDescription = "体验版更新通道开关"
        }
        toggleRow.addView(swBeta)
        switchCard.addView(toggleRow, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        val switchDivider = View(context).apply {
            setBackgroundColor(ContextCompat.getColor(context, R.color.border_subtle))
        }
        switchCard.addView(
            switchDivider,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 1).apply {
                marginStart = (14 * dp).toInt()
                marginEnd = (14 * dp).toInt()
            }
        )

        val subSyncRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (48 * dp).toInt()
            setPadding((14 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
        }
        val subSyncCol = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
        }
        val tvSubSyncTitle = TextView(context).apply {
            text = "自动同步至当前电脑端"
            textSize = 13.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
        }
        val tvSubSyncSub = TextView(context).apply {
            textSize = 11.5f
            setLineSpacing(2 * dp, 1f)
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            setPadding(0, (2 * dp).toInt(), 0, 0)
        }
        subSyncCol.addView(tvSubSyncTitle)
        subSyncCol.addView(tvSubSyncSub)
        subSyncRow.addView(
            subSyncCol,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (10 * dp).toInt()
            }
        )
        val swSyncPc = MaterialSwitch(context).apply {
            isChecked = AppUpdateManager.isSyncBetaToPcEnabled(context)
            contentDescription = "自动同步至当前电脑端开关"
        }
        subSyncRow.addView(swSyncPc)
        switchCard.addView(subSyncRow, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        content.addView(
            switchCard,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (12 * dp).toInt()
            }
        )

        // 3. 6-state current PC channel status card
        val pcCard = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPadding((14 * dp).toInt(), (12 * dp).toInt(), (14 * dp).toInt(), (12 * dp).toInt())
            background = android.graphics.drawable.GradientDrawable().apply {
                setColor(ContextCompat.getColor(context, R.color.bg_card))
                cornerRadius = 12 * dp
                setStroke((1 * dp).toInt().coerceAtLeast(1), ContextCompat.getColor(context, R.color.border_subtle))
            }
        }
        val pcHeaderRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val ivPcIcon = ImageView(context).apply {
            setImageResource(R.drawable.ic_host_pc)
            imageTintList = ColorStateList.valueOf(ContextCompat.getColor(context, R.color.text_secondary))
            contentDescription = null
        }
        pcHeaderRow.addView(
            ivPcIcon,
            LinearLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt()).apply {
                marginEnd = (8 * dp).toInt()
            }
        )
        val tvPcName = TextView(context).apply {
            text = if (activeHostId.isNotBlank()) activeHostName else "未连接电脑端"
            textSize = 13.5f
            setTypeface(typeface, Typeface.BOLD)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
        }
        pcHeaderRow.addView(
            tvPcName,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (8 * dp).toInt()
            }
        )

        val badgeContainer = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((8 * dp).toInt(), (3 * dp).toInt(), (8 * dp).toInt(), (3 * dp).toInt())
        }
        val ivBadgeLock = ImageView(context).apply {
            setImageResource(R.drawable.ic_fed_lock)
            visibility = View.GONE
            contentDescription = null
        }
        badgeContainer.addView(
            ivBadgeLock,
            LinearLayout.LayoutParams((12 * dp).toInt(), (12 * dp).toInt()).apply {
                marginEnd = (4 * dp).toInt()
            }
        )
        val tvPcBadge = TextView(context).apply {
            textSize = 11.5f
            setTypeface(typeface, Typeface.BOLD)
            maxLines = 1
        }
        badgeContainer.addView(tvPcBadge)
        pcHeaderRow.addView(badgeContainer)
        pcCard.addView(pcHeaderRow, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        val tvPcDetail = TextView(context).apply {
            textSize = 12f
            setLineSpacing(2 * dp, 1f)
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            setPadding(0, (6 * dp).toInt(), 0, 0)
        }
        pcCard.addView(tvPcDetail, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        val btnPcAction = MaterialButton(
            context, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            textSize = 12.5f
            minimumHeight = (44 * dp).toInt()
            minHeight = (44 * dp).toInt()
            insetTop = 0
            insetBottom = 0
            setTextColor(ContextCompat.getColor(context, R.color.accent_blue_text))
            strokeColor = ColorStateList.valueOf(ContextCompat.getColor(context, R.color.border_subtle))
            visibility = View.GONE
        }
        pcCard.addView(
            btnPcAction,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (10 * dp).toInt()
            }
        )
        content.addView(
            pcCard,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (12 * dp).toInt()
            }
        )

        // 4. Bottom dual buttons (48dp touch targets, WCAG AA primary blue)
        val btnCheckNow = MaterialButton(context).apply {
            textSize = 14f
            minimumHeight = (48 * dp).toInt()
            minHeight = (48 * dp).toInt()
            insetTop = 0
            insetBottom = 0
            backgroundTintList = ColorStateList.valueOf(Color.parseColor("#2563EB"))
            setTextColor(Color.WHITE)
        }
        val btnClose = MaterialButton(
            context, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "关闭"
            textSize = 13.5f
            minimumHeight = (48 * dp).toInt()
            minHeight = (48 * dp).toInt()
            insetTop = 0
            insetBottom = 0
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            strokeColor = ColorStateList.valueOf(ContextCompat.getColor(context, R.color.border_subtle))
            setOnClickListener { sheet.dismiss() }
        }

        // Badge WCAG 2.1 AA palette (§4)
        val blueFg = Color.parseColor(if (isDark) "#93C5FD" else "#1D4ED8")
        val blueBg = Color.parseColor(if (isDark) "#172554" else "#EFF6FF")
        val neutralFg = Color.parseColor(if (isDark) "#CBD5E1" else "#475569")
        val neutralBg = Color.parseColor(if (isDark) "#1E293B" else "#F1F5F9")
        val amberFg = Color.parseColor(if (isDark) "#FCD34D" else "#92400E")
        val amberBg = Color.parseColor(if (isDark) "#2E2009" else "#FFFBEB")

        fun applyBadgeStyle(label: String, fg: Int, bg: Int, showLock: Boolean) {
            tvPcBadge.text = label
            tvPcBadge.setTextColor(fg)
            ivBadgeLock.visibility = if (showLock) View.VISIBLE else View.GONE
            if (showLock) {
                ivBadgeLock.imageTintList = ColorStateList.valueOf(fg)
            }
            badgeContainer.background = android.graphics.drawable.GradientDrawable().apply {
                setColor(bg)
                cornerRadius = 8 * dp
            }
        }

        var syncInFlight = false
        var syncingTargetChannel = ""
        var syncJob: Job? = null
        var suppressSwitchCallbacks = false

        fun isHostOnline(h: io.qzz.ifly.agychat.data.ServerHealthInfo?): Boolean {
            return activeHostId.isNotBlank() && h != null && !h.versionMissing && h.serverVersion.isNotBlank()
        }

        lateinit var renderAll: () -> Unit

        fun executePcChannelSwitch(
            targetChannel: String,
            fromMainSwitch: Boolean,
            singleHostOptOut: Boolean = false
        ) {
            if (activeHostId.isBlank()) return
            val tag = HostTag(activeHostId, activeEpoch)
            val appCtx = app.applicationContext
            syncJob?.cancel()
            syncInFlight = true
            syncingTargetChannel = targetChannel
            renderAll()

            syncJob = channelSyncScope.launch {
                val res = try {
                    app.api.setServerUpdateChannel(
                        channel = targetChannel,
                        triggerCheck = (targetChannel == UpdateChannelLogic.CHANNEL_BETA),
                        source = "mobile_sync",
                        deviceLabel = Build.MODEL?.take(32)?.ifBlank { "Android" } ?: "Android",
                        hostTag = tag
                    )
                } catch (t: Throwable) {
                    if (t is CancellationException) return@launch
                    if (t is HostSwitchingException &&
                        (app.currentHostEpoch() != activeEpoch || app.getActiveHostId() != activeHostId)
                    ) {
                        return@launch
                    }
                    io.qzz.ifly.agychat.data.ServerUpdateChannelResult(
                        ok = false,
                        error = "当前电脑暂未连通，请确认在线后重试"
                    )
                }

                withContext(Dispatchers.Main) {
                    if (app.currentHostEpoch() != activeEpoch || app.getActiveHostId() != activeHostId) {
                        return@withContext
                    }

                    syncInFlight = false
                    syncingTargetChannel = ""
                    val uiAlive = !context.isFinishing && !context.isDestroyed

                    when {
                        res.ok -> {
                            ServerUpgradeManager.clearChannelSyncUnsupported(activeHostId)
                            if (targetChannel == UpdateChannelLogic.CHANNEL_BETA) {
                                AppUpdateManager.markHostBetaSynced(appCtx, activeHostId)
                            } else {
                                AppUpdateManager.markHostBetaOptOut(appCtx, activeHostId)
                            }
                            app.updateServerHealthChannel(
                                hostId = activeHostId,
                                channel = res.channel,
                                locked = res.lockedByEnv,
                                updatedBy = res.updatedBy.ifBlank { "mobile_sync" }
                            )
                            ServerUpgradeManager.onHostChannelChanged(activeHostId, res.channel)
                            if (uiAlive) {
                                onServerUpgradeStateChanged?.invoke()
                                val msg = when {
                                    targetChannel == UpdateChannelLogic.CHANNEL_BETA && fromMainSwitch ->
                                        "已开启手机与电脑「$activeHostName」体验版通道，正在后台检查更新"
                                    targetChannel == UpdateChannelLogic.CHANNEL_BETA ->
                                        "已将「$activeHostName」同步至体验版通道，正在后台检查更新"
                                    singleHostOptOut ->
                                        "已将「$activeHostName」切回正式版通道，当前体验版不会降级"
                                    else ->
                                        "已切回正式版通道，当前体验版不会降级，下个正式版发布时将自动回归"
                                }
                                Toast.makeText(context, msg, Toast.LENGTH_LONG).show()
                            }
                        }
                        res.unsupported -> {
                            ServerUpgradeManager.markChannelSyncUnsupported(activeHostId)
                            if (uiAlive) {
                                Toast.makeText(
                                    context,
                                    "该电脑服务端版本较旧暂不支持通道同步，请先升级电脑端",
                                    Toast.LENGTH_LONG
                                ).show()
                            }
                        }
                        res.lockedByEnv -> {
                            app.updateServerHealthChannel(
                                hostId = activeHostId,
                                channel = res.channel,
                                locked = true,
                                updatedBy = res.updatedBy
                            )
                            if (uiAlive) {
                                onServerUpgradeStateChanged?.invoke()
                                Toast.makeText(
                                    context,
                                    "该电脑已由环境变量锁定更新通道，无法远程修改",
                                    Toast.LENGTH_LONG
                                ).show()
                            }
                        }
                        else -> {
                            if (targetChannel == UpdateChannelLogic.CHANNEL_BETA && AppUpdateManager.isBetaChannelEnabled(appCtx)) {
                                AppUpdateManager.setPendingFollowBeta(appCtx, true)
                                if (uiAlive) {
                                    Toast.makeText(
                                        context,
                                        "手机已开启体验版通道，当前电脑暂未连通，连上后将自动同步",
                                        Toast.LENGTH_LONG
                                    ).show()
                                }
                            } else if (uiAlive) {
                                Toast.makeText(
                                    context,
                                    res.error.ifBlank { "同步电脑端更新通道失败，请稍后重试" },
                                    Toast.LENGTH_LONG
                                ).show()
                            }
                        }
                    }
                    if (uiAlive && sheet.isShowing) {
                        renderAll()
                    }
                }
            }
        }

        renderAll = {
            val betaEnabled = AppUpdateManager.isBetaChannelEnabled(context)
            val syncToPcEnabled = AppUpdateManager.isSyncBetaToPcEnabled(context)
            val pendingFollow = AppUpdateManager.isPendingFollowBeta(context)
            val health = if (activeHostId.isNotBlank()) app.getServerHealth(activeHostId) else null
            val online = isHostOnline(health)
            val unsupported = activeHostId.isNotBlank() && ServerUpgradeManager.isChannelSyncUnsupported(activeHostId)

            suppressSwitchCallbacks = true
            if (swBeta.isChecked != betaEnabled) swBeta.isChecked = betaEnabled
            if (swSyncPc.isChecked != syncToPcEnabled) swSyncPc.isChecked = syncToPcEnabled
            suppressSwitchCallbacks = false

            swBeta.isEnabled = !syncInFlight
            toggleRow.isEnabled = !syncInFlight
            swSyncPc.isEnabled = betaEnabled && !syncInFlight
            subSyncRow.isEnabled = betaEnabled && !syncInFlight
            subSyncRow.alpha = if (betaEnabled) 1f else 0.55f

            tvToggleSub.text = when {
                betaEnabled && !BuildConfig.IS_VOICE_BETA ->
                    "已开启：点击下方检查即可原地升级体验版，并同步当前电脑端"
                betaEnabled && BuildConfig.IS_VOICE_BETA ->
                    "已开启：手机与同步的电脑端将自动接收最新体验版更新"
                !betaEnabled && BuildConfig.IS_VOICE_BETA ->
                    "已关闭：当前体验版不会降级，下个更高正式版发布时自动回归"
                else ->
                    "未开启：仅接收标准正式版更新（不含离线语音组件，安装包更小）"
            }
            tvSubSyncSub.text = if (betaEnabled) {
                "开启体验版时自动联动当前活跃电脑，不会静默改动其他主机"
            } else {
                "开启体验版后生效"
            }
            btnCheckNow.text = when {
                betaEnabled && !BuildConfig.IS_VOICE_BETA -> "立即检查并升级体验版"
                betaEnabled -> "检查最新体验版更新"
                else -> "检查正式版更新"
            }

            // 6-state PC status card
            val pcChannel = UpdateChannelLogic.normalizeChannel(health?.updateChannel)
            val pcIsBeta = pcChannel == UpdateChannelLogic.CHANNEL_BETA
            val verLabel = health?.serverVersion?.trim()?.let { ServerUpgradeManager.normalizeDisplayVersion(it) }.orEmpty()
            val sourceLabel = UpdateChannelLogic.formatChannelSourceLabel(health?.updateChannelUpdatedBy)

            when {
                // State ③: Syncing in flight
                syncInFlight -> {
                    applyBadgeStyle("同步中…", blueFg, blueBg, showLock = false)
                    val targetLabel = if (syncingTargetChannel == UpdateChannelLogic.CHANNEL_BETA) "体验版" else "正式版"
                    tvPcDetail.text = "正在将「$activeHostName」切换为${targetLabel}通道…"
                    btnPcAction.visibility = View.VISIBLE
                    btnPcAction.text = "同步中…"
                    btnPcAction.isEnabled = false
                    btnPcAction.setOnClickListener(null)
                }
                // State ⑥: Legacy server unsupported (404/405 or missing server_version)
                (online && unsupported) || (activeHostId.isNotBlank() && health?.versionMissing == true) -> {
                    applyBadgeStyle("版本较旧", neutralFg, neutralBg, showLock = false)
                    tvPcDetail.text = "该电脑服务端版本较旧暂不支持通道同步，请先升级电脑端"
                    btnPcAction.visibility = View.GONE
                    btnPcAction.setOnClickListener(null)
                }
                // State ⑤: Env locked
                online && health?.updateChannelLocked == true -> {
                    applyBadgeStyle(if (pcIsBeta) "体验版" else "正式版", amberFg, amberBg, showLock = true)
                    tvPcDetail.text = "该电脑已由环境变量锁定更新通道，无法远程修改"
                    btnPcAction.visibility = View.GONE
                    btnPcAction.setOnClickListener(null)
                }
                // State ④: Offline or unconnected
                !online -> {
                    if (betaEnabled && (pendingFollow || syncToPcEnabled)) {
                        applyBadgeStyle("待同步", amberFg, amberBg, showLock = false)
                        tvPcDetail.text = "当前电脑未连接，连上后将自动同步至体验版通道"
                    } else {
                        applyBadgeStyle("未连接", neutralFg, neutralBg, showLock = false)
                        tvPcDetail.text = "当前未连接电脑端，连上后可查看或联动电脑端更新通道"
                    }
                    btnPcAction.visibility = View.GONE
                    btnPcAction.setOnClickListener(null)
                }
                // State ①: Online & Beta
                pcIsBeta -> {
                    applyBadgeStyle("体验版", blueFg, blueBg, showLock = false)
                    val staged = health?.stagedUpdateVersion?.trim().orEmpty()
                    tvPcDetail.text = buildString {
                        append("当前 ").append(verLabel.ifBlank { "已连接" })
                        append(" · ").append(sourceLabel)
                        if (staged.isNotBlank()) {
                            append(" · 已预下载 ").append(ServerUpgradeManager.normalizeDisplayVersion(staged))
                        }
                    }
                    btnPcAction.visibility = View.VISIBLE
                    btnPcAction.isEnabled = true
                    btnPcAction.text = "仅将此电脑切回正式版"
                    btnPcAction.setOnClickListener {
                        executePcChannelSwitch(
                            targetChannel = UpdateChannelLogic.CHANNEL_STABLE,
                            fromMainSwitch = false,
                            singleHostOptOut = true
                        )
                    }
                }
                // State ②: Online & Stable (beta enabled -> show sync action; beta disabled -> read-only stable)
                else -> {
                    applyBadgeStyle("正式版", neutralFg, neutralBg, showLock = false)
                    if (betaEnabled) {
                        tvPcDetail.text = "当前 ${verLabel.ifBlank { "已连接" }} · 尚未切换至体验版"
                        btnPcAction.visibility = View.VISIBLE
                        btnPcAction.isEnabled = true
                        btnPcAction.text = "同步此电脑至体验版"
                        btnPcAction.setOnClickListener {
                            executePcChannelSwitch(
                                targetChannel = UpdateChannelLogic.CHANNEL_BETA,
                                fromMainSwitch = false
                            )
                        }
                    } else {
                        tvPcDetail.text = "当前 ${verLabel.ifBlank { "已连接" }} · $sourceLabel"
                        btnPcAction.visibility = View.GONE
                        btnPcAction.setOnClickListener(null)
                    }
                }
            }
        }

        renderAll()

        toggleRow.setOnClickListener {
            if (swBeta.isEnabled) swBeta.toggle()
        }
        swBeta.setOnCheckedChangeListener { _, isChecked ->
            if (suppressSwitchCallbacks) return@setOnCheckedChangeListener
            AppUpdateManager.setBetaChannelEnabled(context, isChecked)
            val health = if (activeHostId.isNotBlank()) app.getServerHealth(activeHostId) else null
            val online = isHostOnline(health)
            val unsupported = activeHostId.isNotBlank() && ServerUpgradeManager.isChannelSyncUnsupported(activeHostId)
            val pcChannel = UpdateChannelLogic.normalizeChannel(health?.updateChannel)

            if (isChecked) {
                if (AppUpdateManager.isSyncBetaToPcEnabled(context)) {
                    if (activeHostId.isNotBlank()) {
                        AppUpdateManager.clearHostBetaOptOut(context, activeHostId)
                    }
                    when {
                        online && health?.updateChannelLocked == true -> {
                            Toast.makeText(
                                context,
                                "手机已开启体验版通道；该电脑已由环境变量锁定更新通道，无法远程修改",
                                Toast.LENGTH_LONG
                            ).show()
                        }
                        online && !unsupported && pcChannel != UpdateChannelLogic.CHANNEL_BETA -> {
                            executePcChannelSwitch(
                                targetChannel = UpdateChannelLogic.CHANNEL_BETA,
                                fromMainSwitch = true
                            )
                            return@setOnCheckedChangeListener
                        }
                        !online -> {
                            AppUpdateManager.setPendingFollowBeta(context, true)
                        }
                    }
                }
            } else {
                AppUpdateManager.setPendingFollowBeta(context, false)
                if (AppUpdateManager.isSyncBetaToPcEnabled(context) &&
                    online && !unsupported && health?.updateChannelLocked != true &&
                    pcChannel == UpdateChannelLogic.CHANNEL_BETA
                ) {
                    executePcChannelSwitch(
                        targetChannel = UpdateChannelLogic.CHANNEL_STABLE,
                        fromMainSwitch = true
                    )
                    return@setOnCheckedChangeListener
                } else if (BuildConfig.IS_VOICE_BETA) {
                    Toast.makeText(
                        context,
                        "已切回正式版通道，当前体验版不会降级，下个正式版发布时将自动回归",
                        Toast.LENGTH_LONG
                    ).show()
                }
            }
            renderAll()
        }

        subSyncRow.setOnClickListener {
            if (swSyncPc.isEnabled) swSyncPc.toggle()
        }
        swSyncPc.setOnCheckedChangeListener { _, isChecked ->
            if (suppressSwitchCallbacks) return@setOnCheckedChangeListener
            AppUpdateManager.setSyncBetaToPcEnabled(context, isChecked)
            if (!isChecked) {
                AppUpdateManager.setPendingFollowBeta(context, false)
            } else if (AppUpdateManager.isBetaChannelEnabled(context)) {
                if (activeHostId.isNotBlank()) {
                    AppUpdateManager.clearHostBetaOptOut(context, activeHostId)
                }
                val health = if (activeHostId.isNotBlank()) app.getServerHealth(activeHostId) else null
                if (!isHostOnline(health)) {
                    AppUpdateManager.setPendingFollowBeta(context, true)
                }
            }
            renderAll()
        }

        btnCheckNow.setOnClickListener {
            // Keep Experimental sheet open behind the update confirm overlay so tapping "稍后再说" returns here!
            AppUpdateManager.checkAndPromptIfNeeded(context, scope, manual = true)
        }

        content.addView(
            btnCheckNow,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (8 * dp).toInt()
            }
        )
        content.addView(
            btnClose,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        val maxH = (context.resources.displayMetrics.heightPixels * 0.76f).toInt()
        val scroll = MaxHeightScrollView(context, maxH).apply {
            isVerticalScrollBarEnabled = false
            addView(content)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        attachLifecycleAndShow(
            activity = context,
            dialog = sheet,
            root = root,
            routeKey = "experimental_beta",
            reopenSelf = { showExperimentalFeaturesSheet(context, scope, onServerUpgradeStateChanged) }
        )
    }

    fun showAboutSheet(
        context: Activity,
        scope: CoroutineScope,
        onServerUpgradeStateChanged: (() -> Unit)? = null
    ) {
        val dp = context.resources.displayMetrics.density
        val showBack = willHaveBackParent(context, "about")
        val (sheet, root) = createSettingsSheet(context)

        // Compact top bar with optional left ← (when navigated from More) and right ✕
        val topNavRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val navBtnSize = (48 * dp).toInt()
        if (showBack) {
            topNavRow.addView(
                ThemeHelper.createHeaderBackButton(context) { navigateBack(context) },
                LinearLayout.LayoutParams(navBtnSize, navBtnSize).apply {
                    marginStart = (-10 * dp).toInt()
                }
            )
        }
        topNavRow.addView(View(context), LinearLayout.LayoutParams(0, 1, 1f))
        topNavRow.addView(
            ThemeHelper.createHeaderCloseButton(context) { dismissAllMenuSheets(context) },
            LinearLayout.LayoutParams(navBtnSize, navBtnSize).apply {
                marginEnd = (-10 * dp).toInt()
            }
        )
        root.addView(topNavRow, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        // Centered app hero section (WeChat About style)
        val hero = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_HORIZONTAL
            setPadding(0, (6 * dp).toInt(), 0, (14 * dp).toInt())
        }
        val icon = ImageView(context).apply {
            setImageResource(R.mipmap.ic_launcher)
            scaleType = ImageView.ScaleType.FIT_CENTER
        }
        hero.addView(icon, LinearLayout.LayoutParams((56 * dp).toInt(), (56 * dp).toInt()))
        hero.addView(TextView(context).apply {
            text = if (BuildConfig.IS_VOICE_BETA) "iFlyTerm Beta" else "iFlyTerm"
            textSize = 18.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
            setPadding(0, (8 * dp).toInt(), 0, 0)
        })
        hero.addView(TextView(context).apply {
            text = "Version ${BuildConfig.VERSION_NAME} (Build ${BuildConfig.VERSION_CODE})"
            textSize = 12.5f
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            setPadding(0, (3 * dp).toInt(), 0, 0)
        })
        hero.addView(TextView(context).apply {
            text = "安全、低延迟的跨端 AI 终端远程协作工具"
            textSize = 12f
            gravity = Gravity.CENTER
            setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            setPadding(0, (4 * dp).toInt(), 0, 0)
        })
        root.addView(hero)

        val app = AgyChatApp.instance
        val activeHostId = app.getActiveHostId()
        val serverHealth = app.getServerHealth(activeHostId)
        val upgradeStatus = ServerUpgradeManager.getHostStatus(activeHostId, serverHealth)
        val versionCopyText = buildString {
            append("iFlyTerm v${BuildConfig.VERSION_NAME} (Build ${BuildConfig.VERSION_CODE}) / Android ${Build.VERSION.RELEASE} (API ${Build.VERSION.SDK_INT})")
            if (serverHealth != null && (serverHealth.serverVersion.isNotBlank() || serverHealth.versionMissing)) {
                append("\nHost: ${app.getActiveHostName()} (${serverHealth.hostOs.ifBlank { "unknown" }})")
                append("\nServer: ${if (serverHealth.versionMissing) "legacy/unknown" else serverHealth.serverVersion}")
                if (serverHealth.lkgVersion.isNotBlank()) append(" | 可用备份: ${serverHealth.lkgVersion}")
                if (serverHealth.stagedUpdateVersion.isNotBlank()) append(" | Staged: ${serverHealth.stagedUpdateVersion}")
                if (serverHealth.frozenVersions.isNotEmpty()) append(" | Frozen: ${serverHealth.frozenVersions.joinToString(",")}")
                serverHealth.lastRollback?.let { rb ->
                    append("\nLast Rollback: ${rb.fromVersion} -> ${rb.toVersion} (${rb.reason})")
                }
            }
        }

        val body = LinearLayout(context).apply { orientation = LinearLayout.VERTICAL }
        if (serverHealth != null && (serverHealth.serverVersion.isNotBlank() ||
                serverHealth.versionMissing ||
                serverHealth.lkgVersion.isNotBlank() || serverHealth.frozenVersions.isNotEmpty() ||
                serverHealth.lastRollback != null)
        ) {
            val hostStatusItems = mutableListOf<MenuItem>()
            val serverChannelIsBeta = UpdateChannelLogic.normalizeChannel(serverHealth.updateChannel) ==
                UpdateChannelLogic.CHANNEL_BETA
            hostStatusItems.add(
                MenuItem.Action(
                    title = "当前主机服务端版本",
                    value = if (serverHealth.versionMissing) "⚠\uFE0E 旧版本" else serverHealth.serverVersion.ifBlank { "未知" },
                    subtitle = buildString {
                        append(app.getActiveHostName())
                        if (serverHealth.hostOs.isNotBlank()) append(" (${serverHealth.hostOs})")
                        when {
                            upgradeStatus.kind == ServerUpgradeManager.StatusKind.UPGRADING ->
                                append(" · ${upgradeStatus.shortLabel}")
                            upgradeStatus.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED ->
                                append(" · ⚠\uFE0E ${upgradeStatus.shortLabel}")
                            serverHealth.stagedUpdateVersion.isNotBlank() ->
                                append(" · 已预下载 ${serverHealth.stagedUpdateVersion}")
                        }
                    },
                    isWarning = upgradeStatus.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED,
                    showChevron = false,
                    dismissOnClick = false,
                    onClick = null
                )
            )
            val channelValue = when {
                serverHealth.updateChannelLocked && serverChannelIsBeta -> "体验版 · 已锁定"
                serverHealth.updateChannelLocked -> "正式版 · 已锁定"
                serverChannelIsBeta -> "体验版"
                else -> "正式版"
            }
            val channelSourceLabel = UpdateChannelLogic.formatChannelSourceLabel(serverHealth.updateChannelUpdatedBy)
            val channelSubtitle = when {
                serverHealth.updateChannelLocked -> "已由电脑端环境变量锁定，无法远程修改"
                serverChannelIsBeta -> "$channelSourceLabel · 发现预发布新版本后自动升级"
                else -> "$channelSourceLabel · 接收稳定正式版更新"
            }
            hostStatusItems.add(
                MenuItem.Action(
                    title = "电脑端更新通道",
                    value = channelValue,
                    subtitle = channelSubtitle,
                    showChevron = !serverHealth.updateChannelLocked,
                    dismissOnClick = !serverHealth.updateChannelLocked,
                    onClick = if (serverHealth.updateChannelLocked) {
                        null
                    } else {
                        { showExperimentalFeaturesSheet(context, scope, onServerUpgradeStateChanged) }
                    }
                )
            )
            val canTriggerRemote = upgradeStatus.kind != ServerUpgradeManager.StatusKind.UPGRADING &&
                !ServerUpgradeManager.isUnsupported(activeHostId) &&
                (upgradeStatus.canRemoteRetry ||
                    (serverHealth.stagedUpdateVersion.isNotBlank() && serverHealth.frozenVersions.isEmpty()))
            if (canTriggerRemote) {
                hostStatusItems.add(
                    MenuItem.Action(
                        title = if (upgradeStatus.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED) {
                            "重试远程升级服务端"
                        } else {
                            "立即远程升级服务端"
                        },
                        value = if (upgradeStatus.kind != ServerUpgradeManager.StatusKind.WARNING_OUTDATED &&
                            serverHealth.stagedUpdateVersion.isNotBlank()
                        ) {
                            serverHealth.stagedUpdateVersion
                        } else {
                            upgradeStatus.expectedVersion
                        },
                        subtitle = if (upgradeStatus.detailMessage.isNotBlank()) {
                            upgradeStatus.detailMessage
                        } else if (serverChannelIsBeta) {
                            "通知电脑端立即拉取并切换到最新体验版（不影响已打开终端）"
                        } else {
                            "通知电脑端立即拉取并切换到最新正式版本（不影响已打开终端）"
                        }
                    ) {
                        ServerUpgradeManager.triggerManualUpgrade(
                            app = app,
                            scope = scope,
                            hostId = activeHostId,
                            onStateChanged = { onServerUpgradeStateChanged?.invoke() },
                            onFeedback = { msg ->
                                if (!context.isFinishing && !context.isDestroyed) {
                                    Toast.makeText(context, msg, Toast.LENGTH_LONG).show()
                                }
                            }
                        )
                    }
                )
            }
            if (upgradeStatus.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED) {
                val isWinHost = serverHealth.hostOs.equals("windows", ignoreCase = true)
                val cliCmd = if (serverHealth.frozenVersions.isNotEmpty()) {
                    if (isWinHost) {
                        "iflyterm upgrade --unfreeze all; iflyterm upgrade"
                    } else {
                        "iflyterm upgrade --unfreeze all && iflyterm upgrade"
                    }
                } else {
                    "iflyterm upgrade"
                }
                hostStatusItems.add(
                    MenuItem.Action(
                        title = "复制电脑端手动升级命令",
                        value = "复制",
                        subtitle = upgradeStatus.detailMessage.ifBlank { "在电脑终端运行 $cliCmd 即可升级" },
                        dismissOnClick = false
                    ) {
                        val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                        cm.setPrimaryClip(ClipData.newPlainText("iflyterm_upgrade", cliCmd))
                        Toast.makeText(context, "已复制命令：$cliCmd", Toast.LENGTH_SHORT).show()
                    }
                )
                hostStatusItems.add(
                    MenuItem.Action(
                        title = "打开电脑端最新安装包页面",
                        value = "Releases",
                        subtitle = "如旧版不支持自动升级可下载最新安装包覆盖"
                    ) {
                        openExternalUrl(context, "$GITHUB_REPO_URL/releases/latest")
                    }
                )
            }
            hostStatusItems.add(
                MenuItem.Action(
                    title = "可用版本备份",
                    value = serverHealth.lkgVersion.ifBlank { "尚未生成" },
                    subtitle = "升级异常时自动回退至该版本",
                    showChevron = false,
                    dismissOnClick = false,
                    onClick = null
                )
            )
            if (serverHealth.frozenVersions.isNotEmpty()) {
                hostStatusItems.add(
                    MenuItem.Action(
                        title = "已冻结异常版本",
                        value = serverHealth.frozenVersions.joinToString(", "),
                        subtitle = "已阻止自动升级该版本；可在电脑执行 iflyterm upgrade --unfreeze all 解除",
                        isDangerous = true,
                        showChevron = false,
                        dismissOnClick = false,
                        onClick = null
                    )
                )
            }
            serverHealth.lastRollback?.let { rb ->
                hostStatusItems.add(
                    MenuItem.Action(
                        title = "最近一次自动回退",
                        value = "${rb.fromVersion} → ${rb.toVersion}",
                        subtitle = buildString {
                            if (rb.reason.isNotBlank()) append(rb.reason)
                            if (rb.at.isNotBlank()) {
                                if (isNotEmpty()) append(" · ")
                                append(rb.at.take(19).replace('T', ' '))
                            }
                        },
                        isDangerous = true,
                        showChevron = false,
                        dismissOnClick = false,
                        onClick = null
                    )
                )
            }
            body.addView(
                buildGroupSection(
                    context = context,
                    sheet = sheet,
                    group = MenuGroup(title = "当前主机健康与升级保护", items = hostStatusItems),
                    isFirst = true
                )
            )
        }
        body.addView(
            buildGroupSection(
                context = context,
                sheet = sheet,
                group = MenuGroup(
                    title = "项目与版本",
                    items = buildList {
                        add(
                            MenuItem.Action(
                                title = "检查新版本",
                                value = "v${BuildConfig.VERSION_NAME}",
                                dismissOnClick = false
                            ) {
                                AppUpdateManager.checkAndPromptIfNeeded(context, scope, manual = true)
                            }
                        )
                        add(
                            MenuItem.Action(
                                title = "实验功能",
                                value = if (AppUpdateManager.isBetaChannelEnabled(context)) "体验版" else "正式版"
                            ) {
                                showExperimentalFeaturesSheet(context, scope, onServerUpgradeStateChanged)
                            }
                        )
                        add(
                            MenuItem.Action(
                                title = "官方网站",
                                value = "term.ifly.qzz.io"
                            ) {
                                openExternalUrl(context, OFFICIAL_WEBSITE_URL)
                            }
                        )
                        add(
                            MenuItem.Action(
                                title = "GitHub 源码仓库",
                                value = AppUpdateManager.REPO_SLUG
                            ) {
                                openExternalUrl(context, GITHUB_REPO_URL)
                            }
                        )
                        add(
                            MenuItem.Action(
                                title = "许可协议",
                                value = "MITNC-1.1",
                                showChevron = false,
                                dismissOnClick = false,
                                onClick = null
                            )
                        )
                    }
                ),
                isFirst = serverHealth == null || (serverHealth.serverVersion.isBlank() &&
                    !serverHealth.versionMissing &&
                    serverHealth.lkgVersion.isBlank() && serverHealth.frozenVersions.isEmpty() &&
                    serverHealth.lastRollback == null)
            )
        )
        val supportItems = mutableListOf<MenuItem>(
            MenuItem.Action(
                title = "复制版本与设备信息",
                value = "Android ${Build.VERSION.RELEASE}",
                dismissOnClick = false
            ) {
                val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                cm.setPrimaryClip(ClipData.newPlainText("iflyterm_version", versionCopyText))
                Toast.makeText(context, "已复制版本信息", Toast.LENGTH_SHORT).show()
            }
        )
        if (context !is DiagLogActivity) {
            supportItems.add(
                MenuItem.Action(
                    title = "连接诊断日志",
                    subtitle = "排查隧道连接与网络异常"
                ) {
                    launchActivityFromMore(context) {
                        context.startActivity(
                            Intent(context, DiagLogActivity::class.java).apply {
                                addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP)
                            }
                        )
                    }
                }
            )
        }
        body.addView(
            buildGroupSection(
                context = context,
                sheet = sheet,
                group = MenuGroup(
                    title = "设备与支持",
                    items = supportItems
                ),
                isFirst = false
            )
        )

        val footer = TextView(context).apply {
            text = "端到端加密中转 · 多主机快速切换 · 源码透明"
            textSize = 11f
            gravity = Gravity.CENTER
            setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            setPadding(0, (12 * dp).toInt(), 0, (4 * dp).toInt())
        }
        body.addView(footer)

        val maxH = (context.resources.displayMetrics.heightPixels * 0.62f).toInt()
        val scroll = MaxHeightScrollView(context, maxH).apply {
            isVerticalScrollBarEnabled = false
            addView(body)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        attachLifecycleAndShow(
            activity = context,
            dialog = sheet,
            root = root,
            routeKey = "about",
            reopenSelf = { showAboutSheet(context, scope, onServerUpgradeStateChanged) }
        )
    }

    fun copyWebUrlWithHint(context: Context, url: String, requiresSystemTailscale: Boolean, label: String = "网页对话链接") {
        val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
        cm?.setPrimaryClip(ClipData.newPlainText("iflyterm_web_url", url))
        val tip = if (requiresSystemTailscale) {
            "已复制$label（需目标设备已连同一 Tailscale 网络）"
        } else {
            "已复制$label"
        }
        Toast.makeText(context, tip, Toast.LENGTH_LONG).show()
    }

    fun showWebBrowserContinueSheet(
        context: Activity,
        target: AgyChatApp.WebBrowserTarget,
        conversationId: String = "",
        wtPid: Long = 0L,
        preferTerminal: Boolean = false
    ) {
        val isAStudio = UiFormatHelper.isAStudioSession(conversationId = conversationId, wtPid = wtPid)
        val effectivePreferTerminal = preferTerminal && !isAStudio
        val chatUrl = AgyChatApp.buildWebSessionUrl(
            baseUrl = target.baseUrl,
            conversationId = conversationId,
            wtPid = if (isAStudio) 0L else wtPid,
            terminalMode = false
        ) ?: return
        val termUrl = if (isAStudio) {
            null
        } else {
            AgyChatApp.buildWebSessionUrl(
                baseUrl = target.baseUrl,
                conversationId = "",
                wtPid = wtPid,
                terminalMode = true
            )
        }

        val showBack = willHaveBackParent(context, "web_continue")
        val (sheet, root) = createSettingsSheet(context)
        val sheetTitle = if (effectivePreferTerminal) "在浏览器中使用终端" else "在浏览器中继续对话"
        val sheetSub = if (target.requiresSystemTailscale) {
            "Tailscale 组网 · 建议复制到电脑或平板浏览器继续"
        } else {
            "直连模式 · 支持在大屏浏览器无缝接力当前会话"
        }
        root.addView(
            ThemeHelper.createSheetHeader(
                context = context,
                title = sheetTitle,
                subtitle = sheetSub,
                onBack = if (showBack) { { navigateBack(context) } } else null,
                onClose = { dismissAllMenuSheets(context) }
            )
        )

        val primaryUrl = if (effectivePreferTerminal && termUrl != null) termUrl else chatUrl
        val primaryCopyLabel = if (effectivePreferTerminal && termUrl != null) "终端网页链接" else "当前对话网页链接"
        val items = mutableListOf<MenuItem>()

        if (target.requiresSystemTailscale) {
            // TSNET: prioritize copying for desktop/tablet browser because phone system browser usually lacks system Tailscale VPN.
            items.add(
                MenuItem.Action(
                    title = "复制$primaryCopyLabel（推荐）",
                    subtitle = "发给已登录同一 Tailscale 的电脑或平板浏览器打开\n$primaryUrl"
                ) { copyWebUrlWithHint(context, primaryUrl, true, primaryCopyLabel) }
            )
            items.add(
                MenuItem.Action(
                    title = if (effectivePreferTerminal && termUrl != null) "在手机浏览器打开终端" else "在手机浏览器打开对话",
                    subtitle = "仅当手机已开启系统 Tailscale VPN 时可用"
                ) { openExternalUrl(context, primaryUrl) }
            )
        } else {
            items.add(
                MenuItem.Action(
                    title = if (effectivePreferTerminal && termUrl != null) "在浏览器打开原始终端" else "在浏览器打开当前对话",
                    subtitle = primaryUrl
                ) { openExternalUrl(context, primaryUrl) }
            )
            items.add(
                MenuItem.Action(
                    title = "复制$primaryCopyLabel",
                    subtitle = "粘贴到电脑或平板浏览器即可直接定位到本会话"
                ) { copyWebUrlWithHint(context, primaryUrl, false, primaryCopyLabel) }
            )
        }

        if (effectivePreferTerminal) {
            items.add(
                MenuItem.Action(
                    title = "复制网页对话模式链接",
                    subtitle = chatUrl
                ) { copyWebUrlWithHint(context, chatUrl, target.requiresSystemTailscale, "网页对话链接") }
            )
        } else if (!isAStudio && termUrl != null) {
            items.add(
                MenuItem.Action(
                    title = if (target.requiresSystemTailscale) "复制原始终端链接 (/terminal)" else "在浏览器打开原始终端 (/terminal)",
                    subtitle = termUrl
                ) {
                    if (target.requiresSystemTailscale) {
                        copyWebUrlWithHint(context, termUrl, true, "终端网页链接")
                    } else {
                        openExternalUrl(context, termUrl)
                    }
                }
            )
        }

        root.addView(buildGroupSection(context, sheet, MenuGroup(title = "浏览器入口", items = items), isFirst = true))
        attachLifecycleAndShow(
            activity = context,
            dialog = sheet,
            root = root,
            routeKey = "web_continue",
            reopenSelf = { showWebBrowserContinueSheet(context, target, conversationId, wtPid, preferTerminal) }
        )
    }

    fun openExternalUrl(context: Activity, url: String) {
        val trimmed = url.trim()
        if (!AgyChatApp.isValidHttpOrHttpsUrl(trimmed) ||
            trimmed.contains('\\') ||
            trimmed.any { it.code <= 0x20 || it.code == 0x7F }
        ) {
            Toast.makeText(context, "已拦截不支持或不安全的链接", Toast.LENGTH_SHORT).show()
            return
        }
        val uri = runCatching { Uri.parse(trimmed) }.getOrNull()
        if (uri == null || !uri.userInfo.isNullOrEmpty() || uri.encodedAuthority?.contains('@') == true) {
            Toast.makeText(context, "已拦截包含认证信息的链接", Toast.LENGTH_SHORT).show()
            return
        }
        runCatching {
            val intent = Intent(Intent.ACTION_VIEW, uri).apply {
                addCategory(Intent.CATEGORY_BROWSABLE)
            }
            context.startActivity(intent)
        }.onFailure {
            Toast.makeText(context, "无法打开链接: ${it.message}", Toast.LENGTH_SHORT).show()
        }
    }

    private fun createSettingsSheet(context: Context): Pair<BottomSheetDialog, LinearLayout> {
        val dp = context.resources.displayMetrics.density
        val dialog = BottomSheetDialog(context, R.style.ThemeOverlay_TailTerm_BottomSheet)
        val baseBottom = (16 * dp).toInt()
        val root = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_settings_sheet)
            setPadding((14 * dp).toInt(), (10 * dp).toInt(), (14 * dp).toInt(), baseBottom)
        }
        ThemeHelper.applyBottomSheetInsets(root, baseBottom)
        val handle = View(context).apply {
            setBackgroundResource(R.drawable.bg_sheet_handle)
        }
        root.addView(
            handle,
            LinearLayout.LayoutParams((38 * dp).toInt(), (4 * dp).toInt()).apply {
                gravity = Gravity.CENTER_HORIZONTAL
                bottomMargin = (10 * dp).toInt()
            }
        )
        dialog.setOnShowListener {
            val bs = dialog.findViewById<View>(com.google.android.material.R.id.design_bottom_sheet)
            if (bs != null) {
                bs.setBackgroundColor(Color.TRANSPARENT)
                BottomSheetBehavior.from(bs).apply {
                    peekHeight = context.resources.displayMetrics.heightPixels
                    isFitToContents = true
                    skipCollapsed = true
                    state = BottomSheetBehavior.STATE_EXPANDED
                }
            }
        }
        return dialog to root
    }

    private fun buildGroupSection(
        context: Context,
        sheet: BottomSheetDialog,
        group: MenuGroup,
        isFirst: Boolean
    ): LinearLayout {
        val dp = context.resources.displayMetrics.density
        val section = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, if (isFirst) (2 * dp).toInt() else (12 * dp).toInt(), 0, 0)
        }

        if (group.title.isNotBlank()) {
            section.addView(TextView(context).apply {
                text = group.title
                textSize = 12f
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                setPadding((8 * dp).toInt(), 0, (8 * dp).toInt(), (5 * dp).toInt())
            })
        }

        val card = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_settings_group)
            clipToOutline = true
        }

        group.items.forEachIndexed { idx, item ->
            if (idx > 0) {
                val divider = View(context).apply {
                    setBackgroundColor(ContextCompat.getColor(context, R.color.border_subtle))
                }
                card.addView(
                    divider,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, maxOf(1, (0.6f * dp).toInt())).apply {
                        marginStart = (14 * dp).toInt()
                    }
                )
            }
            when (item) {
                is MenuItem.Action -> card.addView(buildActionRow(context, sheet, item))
                is MenuItem.Toggle -> card.addView(buildToggleRow(context, item))
                is MenuItem.ThemeSelector -> {
                    val wrap = LinearLayout(context).apply {
                        orientation = LinearLayout.VERTICAL
                        setPadding((14 * dp).toInt(), (10 * dp).toInt(), (14 * dp).toInt(), (10 * dp).toInt())
                    }
                    wrap.addView(TextView(context).apply {
                        text = "界面主题"
                        textSize = 13.5f
                        setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                        setPadding(0, 0, 0, (4 * dp).toInt())
                    })
                    wrap.addView(ThemeHelper.createThemeSelectorRow(context, AgyChatApp.instance.prefs) {
                        sheet.dismiss()
                    })
                    card.addView(wrap)
                }
                is MenuItem.QuickKeyChips -> {
                    val wrap = LinearLayout(context).apply {
                        orientation = LinearLayout.VERTICAL
                        setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                    }
                    wrap.addView(TextView(context).apply {
                        text = item.title
                        textSize = 12.5f
                        setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                        setPadding((2 * dp).toInt(), 0, 0, (6 * dp).toInt())
                    })
                    val chipRow = LinearLayout(context).apply {
                        orientation = LinearLayout.HORIZONTAL
                    }
                    item.keys.forEachIndexed { kIdx, (label, action) ->
                        val chip = TextView(context).apply {
                            text = label
                            textSize = 12f
                            maxLines = 1
                            isSingleLine = true
                            ellipsize = TextUtils.TruncateAt.END
                            gravity = Gravity.CENTER
                            minHeight = (44 * dp).toInt()
                            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                            setBackgroundResource(R.drawable.bg_pill)
                            setPadding((6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt())
                            isClickable = true
                            isFocusable = true
                            setOnClickListener {
                                sheet.dismiss()
                                action()
                            }
                        }
                        chipRow.addView(
                            chip,
                            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                                if (kIdx > 0) marginStart = (6 * dp).toInt()
                            }
                        )
                    }
                    wrap.addView(chipRow)
                    card.addView(wrap)
                }
            }
        }

        section.addView(card)
        return section
    }

    private fun buildActionRow(
        context: Context,
        sheet: BottomSheetDialog,
        item: MenuItem.Action
    ): LinearLayout {
        val dp = context.resources.displayMetrics.density
        val outVal = TypedValue()
        context.theme.resolveAttribute(android.R.attr.selectableItemBackground, outVal, true)

        val clickable = item.onClick != null
        val row = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (48 * dp).toInt()
            if (clickable) {
                setBackgroundResource(outVal.resourceId)
            }
            setPadding((14 * dp).toInt(), (11 * dp).toInt(), (12 * dp).toInt(), (11 * dp).toInt())
            isClickable = clickable
            isFocusable = clickable
            if (clickable) {
                setOnClickListener {
                    if (item.dismissOnClick) {
                        val hostActivity = context as? Activity
                        val prevOverlay = hostActivity?.let { activeOverlayDialogs[it] }
                        item.onClick?.invoke()
                        if (hostActivity != null) {
                            if (sheet.isShowing &&
                                !menuBackStack.isPendingActivityRestore(hostActivity) &&
                                activePageDialogs[hostActivity] === sheet &&
                                activeOverlayDialogs[hostActivity] === prevOverlay
                            ) {
                                dismissAllMenuSheets(hostActivity)
                            }
                        } else if (sheet.isShowing) {
                            sheet.dismiss()
                        }
                    } else {
                        item.onClick?.invoke()
                    }
                }
            }
        }

        val leftCol = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPaddingRelative(0, 0, (14 * dp).toInt(), 0)
        }
        leftCol.addView(TextView(context).apply {
            text = item.title
            textSize = 14.5f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setTextColor(
                ContextCompat.getColor(
                    context,
                    when {
                        item.isDangerous -> R.color.danger_text
                        item.isWarning -> R.color.status_amber_text
                        else -> R.color.text_primary
                    }
                )
            )
        })
        if (item.subtitle.isNotBlank()) {
            leftCol.addView(TextView(context).apply {
                text = item.subtitle
                textSize = 11.5f
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                setPadding(0, (2 * dp).toInt(), 0, 0)
            })
        }
        row.addView(leftCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

        if (item.value.isNotBlank()) {
            val tvVal = TextView(context).apply {
                text = item.value
                textSize = 12.5f
                fontFeatureSettings = "tnum"
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                maxWidth = (140 * dp).toInt()
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                setPadding((8 * dp).toInt(), 0, (4 * dp).toInt(), 0)
            }
            row.addView(tvVal)
            if (item.title == StoragePrivacyCacheSheetHelper.MENU_TITLE && context is Activity) {
                StoragePrivacyCacheSheetHelper.refreshMoreMenuSummaryAsync(context, tvVal)
            }
        }

        if (item.showChevron) {
            row.addView(TextView(context).apply {
                text = "›"
                textSize = 19f
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                setPadding((4 * dp).toInt(), 0, (2 * dp).toInt(), (1 * dp).toInt())
            })
        }

        return row
    }

    private fun buildToggleRow(
        context: Context,
        item: MenuItem.Toggle
    ): LinearLayout {
        val dp = context.resources.displayMetrics.density
        val outVal = TypedValue()
        context.theme.resolveAttribute(android.R.attr.selectableItemBackground, outVal, true)
        var checked = item.initialChecked

        val tvValue = TextView(context).apply {
            text = if (checked) item.checkedLabel else item.uncheckedLabel
            textSize = 12.5f
            setTypeface(typeface, if (checked) Typeface.BOLD else Typeface.NORMAL)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setTextColor(
                ContextCompat.getColor(
                    context,
                    if (checked) R.color.accent_blue_text else R.color.text_muted
                )
            )
            setPadding((8 * dp).toInt(), 0, (4 * dp).toInt(), 0)
        }

        val row = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (48 * dp).toInt()
            setBackgroundResource(outVal.resourceId)
            setPadding((14 * dp).toInt(), (11 * dp).toInt(), (12 * dp).toInt(), (11 * dp).toInt())
            isClickable = true
            isFocusable = true
            contentDescription = "${item.title}，当前${if (checked) item.checkedLabel else item.uncheckedLabel}"
            setOnClickListener {
                checked = !checked
                val label = if (checked) item.checkedLabel else item.uncheckedLabel
                tvValue.text = label
                tvValue.setTypeface(Typeface.DEFAULT, if (checked) Typeface.BOLD else Typeface.NORMAL)
                tvValue.setTextColor(
                    ContextCompat.getColor(
                        context,
                        if (checked) R.color.accent_blue_text else R.color.text_muted
                    )
                )
                contentDescription = "${item.title}，当前$label"
                item.onToggle(checked)
            }
        }

        val leftCol = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPaddingRelative(0, 0, (14 * dp).toInt(), 0)
        }
        leftCol.addView(TextView(context).apply {
            text = item.title
            textSize = 14.5f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
        })
        if (item.subtitle.isNotBlank()) {
            leftCol.addView(TextView(context).apply {
                text = item.subtitle
                textSize = 11.5f
                maxLines = 2
                ellipsize = TextUtils.TruncateAt.END
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                setPadding(0, (2 * dp).toInt(), 0, 0)
            })
        }
        row.addView(leftCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        row.addView(tvValue)
        return row
    }

    private fun attachLifecycleAndShow(
        activity: Activity,
        dialog: BottomSheetDialog,
        root: LinearLayout,
        routeKey: String,
        reopenSelf: () -> Unit,
        isRoot: Boolean = false,
        onDismiss: (() -> Unit)? = null
    ) {
        if (activity.isFinishing || activity.isDestroyed) return
        dialog.setContentView(root)
        val app = AgyChatApp.instance
        val switchListener = object : HostSwitchListener {
            override fun onHostSwitched(newHostId: String, newEpoch: Long) {
                if (dialog.isShowing) dismissAllMenuSheets(activity)
            }
        }
        val owner = activity as? LifecycleOwner
        val observer = owner?.let {
            object : DefaultLifecycleObserver {
                override fun onDestroy(owner: LifecycleOwner) {
                    if (dialog.isShowing) runCatching { dialog.dismiss() }
                }
            }
        }
        val cleanup = {
            app.removeHostSwitchListener(switchListener)
            if (owner != null && observer != null) {
                owner.lifecycle.removeObserver(observer)
            }
            onDismiss?.invoke()
        }
        app.addHostSwitchListener(switchListener)
        if (owner != null && observer != null) {
            owner.lifecycle.addObserver(observer)
        }
        dialog.setOnDismissListener { cleanup() }
        if (!pushPageAndShow(
                activity = activity,
                routeKey = routeKey,
                dialog = dialog,
                reopenSelf = reopenSelf,
                isRoot = isRoot
            )
        ) {
            cleanup()
        }
    }
}
