package io.qzz.ifly.agychat

import android.app.Activity
import android.content.Intent
import android.content.res.ColorStateList
import android.graphics.Color
import android.net.Uri
import android.view.ViewGroup
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleOwner
import com.google.android.material.button.MaterialButton
import io.qzz.ifly.agychat.data.HostProfile
import io.qzz.ifly.agychat.data.RelayAccountEntry
import io.qzz.ifly.agychat.data.RelayAccountStore
import io.qzz.ifly.agychat.tsnet.TsnetBridge
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Modular helper for official public Relay open-access UI flows:
 * - iflyterm://auth PKCE + mobile_nonce deep link completion
 * - Scanning https://auth.ifly.qzz.io/authorize?code=XXXX-YYYY to approve new PCs directly
 * - Active unbind-before-delete confirmation (strict official 404 handling)
 * - Official Relay Account & Host Quota management sheets
 *
 * UI Convention: strictly uses ThemeHelper bottom sheets (zero native AlertDialog / PopupMenu).
 */
object RelayAccountHelper {
    private val ioExec = Executors.newSingleThreadExecutor { r ->
        Thread(r, "relay-ui-auth").apply { isDaemon = true }
    }

    private val quotaOpInFlight = AtomicBoolean(false)

    private fun isAlive(activity: Activity): Boolean {
        if (activity.isFinishing || activity.isDestroyed) return false
        if (activity is LifecycleOwner && !activity.lifecycle.currentState.isAtLeast(Lifecycle.State.STARTED)) {
            return false
        }
        return true
    }

    private fun hotUpdateActiveRelayToken(account: RelayAccountEntry) {
        AgyChatApp.instance.hotUpdateActiveRelayTokenAsync(account.sub, account.passport)
    }

    fun launchGitHubPkceLogin(activity: Activity) {
        val url = RelayAccountStore.createMobilePkceLoginUrl()
        runCatching {
            activity.startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)))
        }.onFailure {
            Toast.makeText(activity, "无法打开浏览器完成登录", Toast.LENGTH_SHORT).show()
        }
    }

    /**
     * Handles iflyterm://auth?exchange=...&nonce=... deep link safely:
     * validates in-memory mobile_nonce + PKCE verifier before calling /v1/auth/mobile/exchange.
     */
    fun handleAuthDeepLink(activity: Activity, uri: Uri, onCompleted: (() -> Unit)? = null) {
        val exchange = uri.getQueryParameter("exchange")?.trim().orEmpty()
        val nonce = uri.getQueryParameter("nonce")?.trim()?.lowercase(Locale.US).orEmpty()
        if (exchange.isEmpty() || nonce.isEmpty()) return
        val verifier = RelayAccountStore.consumePendingPkceForNonce(nonce)
        if (verifier == null) {
            Toast.makeText(activity, "登录会话已失效或超时，请重新点击登录", Toast.LENGTH_LONG).show()
            return
        }

        Toast.makeText(activity, "正在验证官方中转通行证...", Toast.LENGTH_SHORT).show()
        val app = AgyChatApp.instance
        val stateDir = app.getRelayStateDir().absolutePath
        ioExec.execute {
            val res = RelayAccountStore.exchangeMobilePkce(stateDir, exchange, verifier, nonce)
            if (res.ok && res.account != null) {
                // Hot-update active relay tunnel unconditionally regardless of Activity lifecycle.
                hotUpdateActiveRelayToken(res.account)
            }
            activity.runOnUiThread {
                if (!isAlive(activity)) return@runOnUiThread
                if (res.ok && res.account != null) {
                    Toast.makeText(activity, "官方中转账号已更新（${res.account.sub}）", Toast.LENGTH_LONG).show()
                    onCompleted?.invoke()
                } else {
                    ThemeHelper.showConfirmSheet(
                        context = activity,
                        title = "中转登录失败",
                        message = res.error.ifBlank { "换取通行证失败，请重试" },
                        positiveText = "确定",
                        negativeText = null,
                        onPositive = {}
                    )
                }
            }
        }
    }

    /**
     * Handles scanning a new PC's https://auth.ifly.qzz.io/authorize?code=XXXX-YYYY QR code.
     */
    fun handleAuthorizeQrCode(activity: Activity, userCode: String) {
        if (!isAlive(activity)) return
        val validAccounts = RelayAccountStore.listAccounts().filter { !it.isExpired() }
        if (validAccounts.isEmpty()) {
            ThemeHelper.showConfirmSheet(
                context = activity,
                title = "尚未登录官方中转账号",
                message = "手机端还没有有效的官方中转通行证。是否先用 GitHub 登录领取，或直接在电脑浏览器打开该链接？",
                positiveText = "去登录",
                negativeText = "取消",
                onPositive = { launchGitHubPkceLogin(activity) }
            )
            return
        }

        if (validAccounts.size == 1) {
            confirmApproveDeviceForAccount(activity, validAccounts[0], userCode)
            return
        }

        val primarySub = RelayAccountStore.getPrimarySub()
        val ordered = validAccounts.sortedByDescending { it.sub == primarySub }
        ThemeHelper.showActionSheet(
            context = activity,
            title = "选择用于批准的官方账号",
            subtitle = "电脑授权码：$userCode",
            options = ordered.map { acc ->
                val tag = if (acc.sub == primarySub) "默认账号 · ${acc.tier}" else acc.tier
                ThemeHelper.SheetAction(
                    title = acc.sub,
                    subtitle = tag
                ) {
                    confirmApproveDeviceForAccount(activity, acc, userCode)
                }
            }
        )
    }

    private fun confirmApproveDeviceForAccount(activity: Activity, chosen: RelayAccountEntry, userCode: String) {
        if (!isAlive(activity)) return
        ThemeHelper.showConfirmSheet(
            context = activity,
            title = "批准新电脑接入中转",
            subtitle = "账号：${chosen.sub} (${chosen.tier})",
            message = "确认批准电脑授权码：\n\n$userCode\n\n批准后该电脑将立即自动完成登录，共享当前账号的主机绑定名额。",
            positiveText = "批准授权 ($userCode)",
            negativeText = "取消",
            onPositive = {
                Toast.makeText(activity, "正在批准电脑 $userCode...", Toast.LENGTH_SHORT).show()
                ioExec.execute {
                    val res = RelayAccountStore.approveDeviceByApp(chosen.sub, userCode)
                    activity.runOnUiThread {
                        if (!isAlive(activity)) return@runOnUiThread
                        if (res.ok) {
                            Toast.makeText(activity, "已批准电脑授权码 $userCode！", Toast.LENGTH_LONG).show()
                        } else {
                            ThemeHelper.showConfirmSheet(
                                context = activity,
                                title = "批准失败",
                                message = res.error.ifBlank { "批准新电脑失败，请核对授权码是否过期" },
                                positiveText = "确定",
                                negativeText = null,
                                onPositive = {}
                            )
                        }
                    }
                }
            }
        )
    }

    /**
     * Checks if an incoming official pt= pairing link belongs to a DIFFERENT sub than existing accounts,
     * showing a clear confirmation sheet before proceeding so users never get confused across accounts.
     */
    fun confirmCrossAccountPairIfNeeded(
        activity: Activity,
        parsed: AgyChatApp.ParsedPair,
        onProceed: () -> Unit
    ) {
        if (parsed.pairTicket.isBlank()) {
            onProceed()
            return
        }
        val existingSubs = RelayAccountStore.listAccounts().map { it.sub }.toSet()
        if (existingSubs.isEmpty()) {
            onProceed()
            return
        }
        val stateDir = AgyChatApp.instance.getRelayStateDir().absolutePath
        ioExec.execute {
            val meta = TsnetBridge.parsePassport(parsed.pairTicket, stateDir, parsed.relayUrl, parsed.nodeId)
            activity.runOnUiThread {
                if (!isAlive(activity)) return@runOnUiThread
                if (!meta.ok || meta.sub.isBlank() || existingSubs.contains(meta.sub)) {
                    onProceed()
                    return@runOnUiThread
                }
                ThemeHelper.showConfirmSheet(
                    context = activity,
                    title = "检测到其他官方账号的电脑",
                    message = "该电脑绑定在账号 ${meta.sub} 下，与手机现有账号不同。\n\n继续配对将把 ${meta.sub} 独立保存到多账号列表，不会覆盖您现有的其他账号和主机。",
                    positiveText = "继续配对",
                    negativeText = "取消",
                    onPositive = onProceed
                )
            }
        }
    }

    /**
     * Unbind-before-delete confirmation bottom sheet implementing strict official 404 refusal handling
     * with in-flight dismissal lock to prevent double-submit or orphaned callbacks.
     */
    fun confirmDeleteHostWithUnbind(
        activity: Activity,
        host: HostProfile,
        onDeleted: () -> Unit
    ): com.google.android.material.bottomsheet.BottomSheetDialog? {
        if (!isAlive(activity)) return null
        val isRelay = host.mode == ConnectionMode.RELAY && host.hasRelayConfigured()
        val msg = if (isRelay && host.relaySub.isNotBlank()) {
            "删除主机「${host.name}」将同时向官方中转解除该电脑的绑定名额并立即断开连接，是否继续？"
        } else if (isRelay) {
            "删除中转主机「${host.name}」将尝试通知中转服务器解绑并清除本地配置，是否继续？"
        } else {
            "确定删除主机「${host.name}」及其本地缓存吗？"
        }

        val dp = activity.resources.displayMetrics.density
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        root.addView(ThemeHelper.createSheetHeader(activity, "删除主机", host.shortSummary()))
        root.addView(TextView(activity).apply {
            text = msg
            textSize = 13.5f
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            setLineSpacing(0f, 1.32f)
            setPadding(0, (2 * dp).toInt(), 0, (14 * dp).toInt())
        })

        var inFlight = false
        lateinit var btnCancel: MaterialButton
        val btnConfirm = MaterialButton(activity).apply {
            text = "确认删除"
            textSize = 14f
            backgroundTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.status_red))
            setTextColor(Color.WHITE)
            setOnClickListener {
                if (inFlight) return@setOnClickListener
                inFlight = true
                isEnabled = false
                btnCancel.isEnabled = false
                text = "正在解绑..."
                sheet.setCancelable(false)
                sheet.setCanceledOnTouchOutside(false)

                AgyChatApp.instance.unbindAndDeleteRelayHostAsync(host) { outcome ->
                    // Always dismiss the non-cancelable progress sheet even if Activity went to background.
                    runCatching { sheet.dismiss() }
                    when (outcome) {
                        AgyChatApp.UnbindDeleteOutcome.Deleted -> {
                            if (!activity.isFinishing && !activity.isDestroyed) {
                                if (isAlive(activity)) {
                                    Toast.makeText(activity, "已删除主机「${host.name}」", Toast.LENGTH_SHORT).show()
                                }
                                onDeleted()
                            }
                        }
                        is AgyChatApp.UnbindDeleteOutcome.PassportExpired -> {
                            if (!isAlive(activity)) return@unbindAndDeleteRelayHostAsync
                            val confirmDlg = ThemeHelper.showConfirmSheet(
                                context = activity,
                                title = "通行证已过期，云端名额未释放",
                                message = "账号 ${outcome.sub} 的中转通行证已过期，无法向云端提交解绑。请先刷新通行证再重试，或选择仅删除本地记录。",
                                positiveText = "刷新通行证后重试",
                                neutralText = "仅删除本地",
                                negativeText = "取消",
                                onPositive = { refreshAndRetryUnbind(activity, host, outcome.sub, onDeleted) },
                                onNeutral = {
                                    AgyChatApp.instance.deleteHostAsync(host.id)
                                    onDeleted()
                                }
                            )
                            GlobalMoreSheetHelper.registerMenuChainSheet(activity, confirmDlg, replacePrevious = false)
                        }
                        is AgyChatApp.UnbindDeleteOutcome.Rejected404 -> {
                            if (!isAlive(activity)) return@unbindAndDeleteRelayHostAsync
                            val confirmDlg = ThemeHelper.showConfirmSheet(
                                context = activity,
                                title = "云端解绑被拒绝，名额未释放",
                                message = "官方中转拒绝了本次解绑请求（通行证可能已失效或暂时受限），云端绑定名额尚未释放。",
                                positiveText = "刷新通行证后重试",
                                neutralText = "仅删除本地",
                                negativeText = "取消",
                                onPositive = { refreshAndRetryUnbind(activity, host, outcome.sub, onDeleted) },
                                onNeutral = {
                                    AgyChatApp.instance.deleteHostAsync(host.id)
                                    onDeleted()
                                }
                            )
                            GlobalMoreSheetHelper.registerMenuChainSheet(activity, confirmDlg, replacePrevious = false)
                        }
                        is AgyChatApp.UnbindDeleteOutcome.NetworkError -> {
                            if (!isAlive(activity)) return@unbindAndDeleteRelayHostAsync
                            val confirmDlg = ThemeHelper.showConfirmSheet(
                                context = activity,
                                title = "云端解绑失败",
                                message = "连接中转服务器失败：${outcome.message}。",
                                positiveText = "重试",
                                neutralText = "仅删除本地",
                                negativeText = "取消",
                                onPositive = { confirmDeleteHostWithUnbind(activity, host, onDeleted) },
                                onNeutral = {
                                    AgyChatApp.instance.deleteHostAsync(host.id)
                                    onDeleted()
                                }
                            )
                            GlobalMoreSheetHelper.registerMenuChainSheet(activity, confirmDlg, replacePrevious = false)
                        }
                    }
                }
            }
        }
        btnCancel = MaterialButton(
            activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "取消"
            textSize = 13f
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            setOnClickListener {
                if (!inFlight) sheet.dismiss()
            }
        }
        root.addView(
            btnConfirm,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        root.addView(
            btnCancel,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (8 * dp).toInt()
            }
        )
        sheet.setContentView(root)
        val shown = GlobalMoreSheetHelper.safeShowMenuChainSheet(
            activity = activity,
            dialog = sheet,
            replacePrevious = false,
            canDismissOnBack = { !inFlight }
        )
        return if (shown) sheet else null
    }

    private fun refreshAndRetryUnbind(activity: Activity, host: HostProfile, sub: String, onDeleted: () -> Unit) {
        val stateDir = AgyChatApp.instance.getRelayStateDir().absolutePath
        Toast.makeText(activity, "正在刷新通行证...", Toast.LENGTH_SHORT).show()
        ioExec.execute {
            val res = RelayAccountStore.refreshAccount(stateDir, sub)
            if (res.ok && res.account != null) {
                hotUpdateActiveRelayToken(res.account)
            }
            activity.runOnUiThread {
                if (!isAlive(activity)) return@runOnUiThread
                if (res.ok) {
                    confirmDeleteHostWithUnbind(activity, host, onDeleted)
                } else {
                    ThemeHelper.showConfirmSheet(
                        context = activity,
                        title = "刷新失败",
                        message = "${res.error}\n\n可前往浏览器重新登录 GitHub 刷新通行证。",
                        positiveText = "GitHub 重新登录",
                        negativeText = "关闭",
                        onPositive = { launchGitHubPkceLogin(activity) }
                    )
                }
            }
        }
    }

    /**
     * Displays Official Relay Account & Cloud Bound Hosts Quota Management bottom sheet.
     */
    fun showRelayQuotaManagementDialog(activity: Activity) {
        if (!isAlive(activity)) return
        val accounts = RelayAccountStore.listAccounts()
        if (accounts.isEmpty()) {
            ThemeHelper.showConfirmSheet(
                context = activity,
                title = "官方中转账号与名额管理",
                message = "当前尚未登录官方中转账号。首次与电脑配对时会自动同步，也可以现在直接登录或兑换邀请码。",
                positiveText = "GitHub Star 登录",
                neutralText = "输入邀请码",
                negativeText = "关闭",
                onPositive = { launchGitHubPkceLogin(activity) },
                onNeutral = { showRedeemInviteDialog(activity, null) }
            )
            return
        }

        val primarySub = RelayAccountStore.getPrimarySub()
        val chosen = accounts.firstOrNull { it.sub == primarySub } ?: accounts.first()
        loadAndShowAccountQuota(activity, chosen, accounts)
    }

    private fun loadAndShowAccountQuota(
        activity: Activity,
        account: RelayAccountEntry,
        allAccounts: List<RelayAccountEntry>
    ) {
        if (!isAlive(activity)) return
        if (!quotaOpInFlight.compareAndSet(false, true)) {
            Toast.makeText(activity, "正在处理中，请稍候…", Toast.LENGTH_SHORT).show()
            return
        }
        val latestAccount = RelayAccountStore.getAccount(account.sub) ?: account
        val latestAllAccounts = RelayAccountStore.listAccounts().ifEmpty { allAccounts }
        val fmt = SimpleDateFormat("yyyy-MM-dd", Locale.US)
        val expDate = fmt.format(Date(latestAccount.exp * 1000L))
        val remDays = latestAccount.remainingSec() / 86400L
        val statusLine = if (latestAccount.isExpired()) "已过期（$expDate）" else "有效至 $expDate（剩余 ${remDays} 天）"

        Toast.makeText(activity, "正在查询云端绑定主机...", Toast.LENGTH_SHORT).show()
        val stateDir = AgyChatApp.instance.getRelayStateDir().absolutePath
        // Enforce strict official-domain isolation: NEVER send official passport to a non-official host URL.
        val relayUrl = AgyChatApp.instance.getActiveHost()
            ?.takeIf {
                it.mode == ConnectionMode.RELAY &&
                    it.relaySub == latestAccount.sub &&
                    RelayAccountStore.isOfficialRelayUrl(stateDir, it.relayUrl)
            }
            ?.relayUrl
            ?: RelayAccountStore.DEFAULT_OFFICIAL_RELAY_URL

        ioExec.execute {
            val bindingsRes = try {
                if (latestAccount.isExpired()) null else TsnetBridge.listRelayBindings(relayUrl, latestAccount.passport)
            } finally {
                quotaOpInFlight.set(false)
            }
            activity.runOnUiThread {
                if (!isAlive(activity)) return@runOnUiThread
                val sb = StringBuilder()
                sb.append("账号：${latestAccount.sub}（${latestAccount.tier}）\n")
                sb.append("状态：$statusLine\n")
                val entries = bindingsRes?.takeIf { it.ok }?.bindings.orEmpty()
                if (bindingsRes != null && bindingsRes.ok) {
                    val limitTxt = if (bindingsRes.maxHosts > 0) "${entries.size}/${bindingsRes.maxHosts} 台" else "${entries.size} 台（VIP 不限）"
                    sb.append("云端已绑主机：$limitTxt\n\n")
                    if (entries.isEmpty()) {
                        sb.append("（暂无已绑定主机）")
                    } else {
                        entries.forEachIndexed { idx, b ->
                            val onTxt = if (b.online) "在线" else "离线"
                            sb.append("${idx + 1}. ${b.hostLabel.ifBlank { b.nodeId.take(10) }} [$onTxt]\n   ID: ${b.nodeId.take(12)}...\n")
                        }
                    }
                } else {
                    sb.append("\n无法查询云端列表：${bindingsRes?.error ?: "通行证已过期"}")
                }

                val primaryText = if (entries.isNotEmpty()) "远程解绑主机" else "GitHub 登录 / 刷新"
                ThemeHelper.showConfirmSheet(
                    context = activity,
                    title = "官方中转名额管理",
                    subtitle = relayUrl,
                    message = sb.toString(),
                    positiveText = primaryText,
                    neutralText = "更多操作",
                    negativeText = "关闭",
                    onPositive = {
                        if (entries.isNotEmpty()) {
                            ThemeHelper.showActionSheet(
                                context = activity,
                                title = "选择要解绑的云端主机",
                                subtitle = "解绑后将立即断开该主机连接并释放名额",
                                options = entries.map { target ->
                                    val label = target.hostLabel.ifBlank { target.nodeId.take(10) }
                                    ThemeHelper.SheetAction(
                                        title = label,
                                        subtitle = "${if (target.online) "在线" else "离线"} · ID: ${target.nodeId.take(12)}...",
                                        isDangerous = true
                                    ) {
                                        ThemeHelper.showConfirmSheet(
                                            context = activity,
                                            title = "确认解绑「$label」？",
                                            subtitle = "节点 ID: ${target.nodeId.take(16)}...",
                                            message = "解绑后将立即断开该电脑的中转连接并释放免费名额；之后需在电脑端重新运行 iflyterm pair --relay 绑定。",
                                            positiveText = "确认解绑",
                                            negativeText = "取消",
                                            isDangerous = true,
                                            onPositive = {
                                                if (!quotaOpInFlight.compareAndSet(false, true)) {
                                                    Toast.makeText(activity, "正在处理中，请稍候…", Toast.LENGTH_SHORT).show()
                                                    return@showConfirmSheet
                                                }
                                                val freshAcc = RelayAccountStore.getAccount(latestAccount.sub) ?: latestAccount
                                                ioExec.execute {
                                                    val ur = try {
                                                        TsnetBridge.unbindRelayHost(relayUrl, freshAcc.passport, target.nodeId)
                                                    } finally {
                                                        quotaOpInFlight.set(false)
                                                    }
                                                    activity.runOnUiThread {
                                                        if (!isAlive(activity)) return@runOnUiThread
                                                        if (ur.ok) {
                                                            Toast.makeText(activity, "已远程解绑 $label", Toast.LENGTH_LONG).show()
                                                            val reloaded = RelayAccountStore.getAccount(freshAcc.sub) ?: freshAcc
                                                            loadAndShowAccountQuota(activity, reloaded, RelayAccountStore.listAccounts())
                                                        } else {
                                                            Toast.makeText(activity, "解绑失败：${ur.error}", Toast.LENGTH_LONG).show()
                                                        }
                                                    }
                                                }
                                            }
                                        )
                                    }
                                }
                            )
                        } else {
                            launchGitHubPkceLogin(activity)
                        }
                    },
                    onNeutral = {
                        val actions = mutableListOf(
                            ThemeHelper.SheetAction("刷新当前通行证", "向官方认证服务同步最新有效期") {
                                if (!quotaOpInFlight.compareAndSet(false, true)) {
                                    Toast.makeText(activity, "正在处理中，请稍候…", Toast.LENGTH_SHORT).show()
                                    return@SheetAction
                                }
                                Toast.makeText(activity, "正在刷新通行证...", Toast.LENGTH_SHORT).show()
                                ioExec.execute {
                                    val r = try {
                                        RelayAccountStore.refreshAccount(stateDir, latestAccount.sub)
                                    } finally {
                                        quotaOpInFlight.set(false)
                                    }
                                    if (r.ok && r.account != null) {
                                        hotUpdateActiveRelayToken(r.account)
                                    }
                                    activity.runOnUiThread {
                                        if (!isAlive(activity)) return@runOnUiThread
                                        if (r.ok && r.account != null) {
                                            Toast.makeText(activity, "通行证已刷新！", Toast.LENGTH_SHORT).show()
                                            loadAndShowAccountQuota(activity, r.account, RelayAccountStore.listAccounts())
                                        } else {
                                            Toast.makeText(activity, "刷新失败：${r.error}", Toast.LENGTH_LONG).show()
                                        }
                                    }
                                }
                            },
                            when {
                                latestAccount.sub.startsWith("inv:") -> {
                                    ThemeHelper.SheetAction("使用邀请码续期 / 升级", "输入 IFT-xxxx 邀请码延长有效期或升级 VIP") {
                                        showRedeemInviteDialog(activity, latestAccount.sub, prevTier = latestAccount.tier)
                                    }
                                }
                                latestAccount.sub.startsWith("gh:") && latestAccount.tier != "vip" -> {
                                    ThemeHelper.SheetAction("使用 VIP 邀请码原地升级", "保留当前账号，已配对电脑无需重新配对") {
                                        showRedeemInviteDialog(activity, latestAccount.sub, prevTier = latestAccount.tier)
                                    }
                                }
                                latestAccount.sub.startsWith("gh:") -> {
                                    ThemeHelper.SheetAction("使用 VIP 邀请码续期", "如通过 VIP 邀请码升级，可输入新 VIP 码延长有效期") {
                                        showRedeemInviteDialog(activity, latestAccount.sub, prevTier = latestAccount.tier)
                                    }
                                }
                                else -> {
                                    ThemeHelper.SheetAction("兑换新邀请码（添加独立账号）", "输入 IFT-xxxx 邀请码作为独立账号加入列表") {
                                        showRedeemInviteDialog(activity, null)
                                    }
                                }
                            },
                            ThemeHelper.SheetAction("输入电脑授权码批准登录", "手动输入新电脑终端显示的 XXXX-YYYY 授权码") {
                                showManualApproveCodeDialog(activity, latestAccount)
                            },
                            ThemeHelper.SheetAction("GitHub 重新登录", "在浏览器重新授权并签发新通行证") {
                                launchGitHubPkceLogin(activity)
                            },
                            ThemeHelper.SheetAction("移除当前官方账号", "从本机退出 ${latestAccount.sub}（不影响其他账号）", isDangerous = true) {
                                confirmRemoveOfficialAccount(activity, latestAccount.sub)
                            }
                        )
                        if (latestAccount.sub.startsWith("gh:")) {
                            actions.add(
                                2,
                                ThemeHelper.SheetAction("兑换新邀请码（添加独立账号）", "输入 IFT-xxxx 邀请码作为独立账号加入列表") {
                                    showRedeemInviteDialog(activity, null)
                                }
                            )
                        }
                        if (latestAllAccounts.size > 1) {
                            actions.add(
                                ThemeHelper.SheetAction("切换查看其他账号", "当前已保存 ${latestAllAccounts.size} 个官方账号") {
                                    ThemeHelper.showActionSheet(
                                        context = activity,
                                        title = "切换官方账号",
                                        options = latestAllAccounts.map { acc ->
                                            ThemeHelper.SheetAction(
                                                title = acc.sub,
                                                subtitle = acc.tier
                                            ) {
                                                RelayAccountStore.setPrimarySub(acc.sub)
                                                loadAndShowAccountQuota(activity, acc, RelayAccountStore.listAccounts())
                                            }
                                        }
                                    )
                                }
                            )
                        }
                        ThemeHelper.showActionSheet(
                            context = activity,
                            title = "账号操作",
                            subtitle = latestAccount.sub,
                            options = actions
                        )
                    }
                )
            }
        }
    }

    private fun showRedeemInviteDialog(activity: Activity, renewSub: String?, prevTier: String = "") {
        if (!isAlive(activity)) return
        val isGitHub = renewSub != null && renewSub.startsWith("gh:")
        val isGitHubUpgrade = isGitHub && prevTier != "vip"
        val isGitHubVipRenew = isGitHub && prevTier == "vip"
        val title = when {
            isGitHubUpgrade -> "使用 VIP 邀请码原地升级"
            isGitHubVipRenew -> "使用 VIP 邀请码续期"
            renewSub != null -> "输入新邀请码续期 / 升级"
            else -> "兑换官方中转邀请码"
        }
        val subtitle = when {
            isGitHub -> "原账号：$renewSub（已配对主机无需重新配对）"
            renewSub != null -> "原账号：$renewSub"
            else -> "输入作者发放的邀请码领取通行证"
        }
        val positiveText = when {
            isGitHubUpgrade -> "立即升级"
            isGitHubVipRenew -> "立即续期"
            renewSub != null -> "立即提交"
            else -> "立即兑换"
        }
        ThemeHelper.showInputSheet(
            context = activity,
            title = title,
            subtitle = subtitle,
            fields = listOf(
                ThemeHelper.SheetInputField(
                    label = if (isGitHub) "VIP 邀请码" else "邀请码",
                    hint = "IFT-XXXX-XXXX-XXXX-XXXX",
                    singleLine = true
                )
            ),
            positiveText = positiveText,
            negativeText = "取消"
        ) { values ->
            val code = values.firstOrNull()?.trim().orEmpty()
            if (code.isEmpty()) return@showInputSheet
            if (!quotaOpInFlight.compareAndSet(false, true)) {
                Toast.makeText(activity, "正在处理中，请稍候…", Toast.LENGTH_SHORT).show()
                return@showInputSheet
            }
            val stateDir = AgyChatApp.instance.getRelayStateDir().absolutePath
            Toast.makeText(activity, "正在提交邀请码...", Toast.LENGTH_SHORT).show()
            ioExec.execute {
                val res = try {
                    if (renewSub != null) {
                        RelayAccountStore.renewAccountWithInvite(stateDir, renewSub, code)
                    } else {
                        RelayAccountStore.redeemInviteCode(stateDir, code)
                    }
                } finally {
                    quotaOpInFlight.set(false)
                }
                if (res.ok && res.account != null) {
                    hotUpdateActiveRelayToken(res.account)
                }
                activity.runOnUiThread {
                    if (!isAlive(activity)) return@runOnUiThread
                    if (res.ok && res.account != null) {
                        val successMsg = when {
                            renewSub != null && prevTier != "vip" && res.account.tier == "vip" ->
                                "已原地升级为 VIP！账号 ${res.account.sub}（电脑端刷新即可同步）"
                            renewSub != null && res.account.tier == "vip" ->
                                "VIP 通行证已续期！账号 ${res.account.sub}（其他端刷新即可同步）"
                            else ->
                                "成功！账号 ${res.account.sub} (${res.account.tier})"
                        }
                        Toast.makeText(activity, successMsg, Toast.LENGTH_LONG).show()
                        if (renewSub != null) {
                            loadAndShowAccountQuota(activity, res.account, RelayAccountStore.listAccounts())
                        }
                    } else {
                        val failTitle = when {
                            isGitHubUpgrade -> "VIP 升级失败"
                            isGitHubVipRenew -> "VIP 续期失败"
                            renewSub != null -> "邀请码续期失败"
                            else -> "邀请码兑换失败"
                        }
                        ThemeHelper.showConfirmSheet(
                            context = activity,
                            title = failTitle,
                            message = res.error.ifBlank { "兑换失败" },
                            positiveText = "确定",
                            negativeText = null,
                            onPositive = {}
                        )
                    }
                }
            }
        }
    }

    private fun showManualApproveCodeDialog(activity: Activity, account: RelayAccountEntry) {
        if (!isAlive(activity)) return
        ThemeHelper.showInputSheet(
            context = activity,
            title = "批准新电脑接入中转",
            subtitle = "账号：${account.sub}",
            fields = listOf(
                ThemeHelper.SheetInputField(
                    label = "电脑授权码",
                    hint = "XXXX-YYYY",
                    singleLine = true
                )
            ),
            positiveText = "下一步",
            negativeText = "取消"
        ) { values ->
            val raw = values.firstOrNull()?.trim()?.uppercase(Locale.US).orEmpty()
            val normalized = raw.replace(" ", "")
            if (!Regex("^[A-Z2-9]{4}-[A-Z2-9]{4}$").matches(normalized)) {
                Toast.makeText(activity, "授权码格式应为 XXXX-YYYY", Toast.LENGTH_LONG).show()
                return@showInputSheet
            }
            confirmApproveDeviceForAccount(activity, account, normalized)
        }
    }

    private fun confirmRemoveOfficialAccount(activity: Activity, sub: String) {
        if (!isAlive(activity)) return
        ThemeHelper.showConfirmSheet(
            context = activity,
            title = "移除官方中转账号",
            message = "确定从本机移除账号 $sub 的通行证吗？\n\n若当前活跃主机依赖该账号，将立即断开其中转连接；之后可随时重新登录恢复。",
            positiveText = "确认移除",
            negativeText = "取消",
            isDangerous = true,
            onPositive = {
                RelayAccountStore.removeAccount(sub)
                AgyChatApp.instance.disconnectActiveRelayIfSubMatches(sub)
                Toast.makeText(activity, "已移除官方账号 $sub", Toast.LENGTH_SHORT).show()
            }
        )
    }
}
