package io.qzz.ifly.agychat

import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.graphics.Color
import android.graphics.Typeface
import android.text.Editable
import android.text.InputType
import android.text.TextUtils
import android.text.TextWatcher
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.CheckBox
import android.widget.EditText
import android.widget.HorizontalScrollView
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
import io.qzz.ifly.agychat.data.FedActiveTurnSummary
import io.qzz.ifly.agychat.data.FedApiException
import io.qzz.ifly.agychat.data.FedAuditEntry
import io.qzz.ifly.agychat.data.FedExposureSummary
import io.qzz.ifly.agychat.data.FedHostStatusView
import io.qzz.ifly.agychat.data.FedHostsPayload
import io.qzz.ifly.agychat.data.HostProfile
import io.qzz.ifly.agychat.data.HostStore
import io.qzz.ifly.agychat.tsnet.TsnetBridge
import org.json.JSONObject
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/**
 * Android BottomSheet UIs for Cross-Host Agent Federation (M3):
 * - Federation Hub Sheet (85% height, dual tabs: Paired Hosts | Audit Log, Kill Switch, CLI --stdin pairing guide)
 * - Session Exposure Policy Sheet (strictly read_only / controlled_task, soft-CLI red guard, strict lock bar)
 * - Force Takeover confirmation sheet
 *
 * Adheres strictly to @UI design spec & M3-FIX review gates:
 * - Zero bare Unicode Emoji (vector XML drawables only)
 * - WCAG 2.1 AA 13-token palette
 * - ThemeHelper.createStyledSheet + applyBottomSheetInsets + behavior.isDraggable = false (preserves onShowListener)
 * - 48dp / 44dp touch targets, insetTop=0/insetBottom=0, masked RippleDrawable
 * - Full inFlight re-entrancy guards and hostId/hostEpoch lifecycle checks across all mutations
 */
object FedSheetHelper {

    private fun attachPageLifecycleAndShow(
        activity: Activity,
        sheet: BottomSheetDialog,
        root: View,
        routeKey: String,
        reopenSelf: () -> Unit,
        onDismissCleanup: (() -> Unit)? = null
    ) {
        if (activity.isFinishing || activity.isDestroyed) return
        sheet.setContentView(root)
        // Configure behavior directly without overwriting ThemeHelper.createStyledSheet's OnShowListener.
        sheet.behavior.apply {
            isFitToContents = true
            skipCollapsed = true
            isDraggable = false
            state = BottomSheetBehavior.STATE_EXPANDED
        }
        val owner = activity as? LifecycleOwner
        val observer = object : DefaultLifecycleObserver {
            override fun onDestroy(owner: LifecycleOwner) {
                onDismissCleanup?.invoke()
                if (sheet.isShowing) runCatching { sheet.dismiss() }
            }
        }
        owner?.lifecycle?.addObserver(observer)
        sheet.setOnDismissListener {
            owner?.lifecycle?.removeObserver(observer)
            onDismissCleanup?.invoke()
        }
        if (!GlobalMoreSheetHelper.pushPageAndShow(
                activity = activity,
                routeKey = routeKey,
                dialog = sheet,
                reopenSelf = reopenSelf
            )
        ) {
            owner?.lifecycle?.removeObserver(observer)
            onDismissCleanup?.invoke()
        }
    }

    private fun attachOverlayLifecycleAndShow(
        activity: Activity,
        sheet: BottomSheetDialog,
        root: View,
        onDismissCleanup: (() -> Unit)? = null
    ) {
        if (activity.isFinishing || activity.isDestroyed) return
        sheet.setContentView(root)
        // Configure behavior directly without overwriting ThemeHelper.createStyledSheet's OnShowListener.
        sheet.behavior.apply {
            isFitToContents = true
            skipCollapsed = true
            isDraggable = false
            state = BottomSheetBehavior.STATE_EXPANDED
        }
        val owner = activity as? LifecycleOwner
        val observer = object : DefaultLifecycleObserver {
            override fun onDestroy(owner: LifecycleOwner) {
                onDismissCleanup?.invoke()
                if (sheet.isShowing) runCatching { sheet.dismiss() }
            }
        }
        owner?.lifecycle?.addObserver(observer)
        sheet.setOnDismissListener {
            owner?.lifecycle?.removeObserver(observer)
            onDismissCleanup?.invoke()
        }
        if (!GlobalMoreSheetHelper.showOverlaySheet(activity, sheet)) {
            owner?.lifecycle?.removeObserver(observer)
            onDismissCleanup?.invoke()
        }
    }

    private fun copyText(context: Context, label: String, text: String, toastMsg: String) {
        val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return
        cm.setPrimaryClip(ClipData.newPlainText(label, text))
        Toast.makeText(context, toastMsg, Toast.LENGTH_SHORT).show()
    }

    private fun makeActionButton(
        context: Context,
        label: String,
        outlined: Boolean = false,
        danger: Boolean = false
    ): MaterialButton {
        val dp = context.resources.displayMetrics.density
        val styleAttr = if (outlined) {
            com.google.android.material.R.attr.materialButtonOutlinedStyle
        } else {
            com.google.android.material.R.attr.materialButtonStyle
        }
        return MaterialButton(context, null, styleAttr).apply {
            text = label
            textSize = 13.5f
            insetTop = 0
            insetBottom = 0
            minHeight = (48 * dp).toInt()
            minimumHeight = (48 * dp).toInt()
            if (danger) {
                if (outlined) {
                    setTextColor(ContextCompat.getColor(context, R.color.fed_red_text))
                    strokeColor = android.content.res.ColorStateList.valueOf(
                        ContextCompat.getColor(context, R.color.fed_red_border)
                    )
                } else {
                    backgroundTintList = android.content.res.ColorStateList.valueOf(
                        ContextCompat.getColor(context, R.color.fed_lockdown_bg)
                    )
                    setTextColor(ContextCompat.getColor(context, R.color.fed_lockdown_text))
                }
            }
        }
    }

    private fun makeIconView(context: Context, resId: Int, tintColor: Int, sizeDp: Float = 16f): ImageView {
        val dp = context.resources.displayMetrics.density
        val px = (sizeDp * dp).toInt()
        return ImageView(context).apply {
            layoutParams = LinearLayout.LayoutParams(px, px)
            setImageDrawable(FedUiHelper.buildTintedIcon(context, resId, tintColor, sizeDp))
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
    }

    private fun makeHorizontalButtonBar(
        context: Context,
        leftBtn: View,
        rightBtn: View,
        rightWeight: Float = 1.35f,
        topMarginDp: Float = 12f
    ): LinearLayout {
        val dp = context.resources.displayMetrics.density
        return LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (topMarginDp * dp).toInt(), 0, 0)
            addView(
                leftBtn,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = (10 * dp).toInt()
                }
            )
            addView(
                rightBtn,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, rightWeight)
            )
        }
    }

    private fun makeHeaderWithClose(
        activity: Activity,
        title: String,
        subtitle: String,
        onBack: (() -> Unit)? = null,
        onClose: () -> Unit
    ): LinearLayout {
        val dp = activity.resources.displayMetrics.density
        val row = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.TOP
        }
        if (onBack != null) {
            row.addView(
                ThemeHelper.createHeaderBackButton(activity, onBack),
                LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                    marginStart = (-10 * dp).toInt()
                    marginEnd = (4 * dp).toInt()
                }
            )
        }
        row.addView(
            ThemeHelper.createSheetHeader(activity, title, subtitle),
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        val btnClose = TextView(activity).apply {
            text = "✕\uFE0E"
            textSize = 16f
            gravity = Gravity.CENTER
            minWidth = (48 * dp).toInt()
            minHeight = (48 * dp).toInt()
            contentDescription = "关闭"
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            background = FedUiHelper.buildPillRippleDrawable(
                activity,
                Color.TRANSPARENT,
                Color.TRANSPARENT,
                ContextCompat.getColor(activity, R.color.fed_ripple_blue),
                cornerRadiusDp = 999f,
                strokeWidthDp = 0f
            )
            isClickable = true
            isFocusable = true
            setOnClickListener { onClose() }
        }
        row.addView(btnClose, LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()))
        return row
    }

    private fun formatAuditTime(tsMs: Long): String {
        if (tsMs <= 0L) return ""
        return SimpleDateFormat("MM-dd HH:mm:ss", Locale.US).format(Date(tsMs))
    }

    // =========================================================================
    // 1. Federation Hub Sheet (85% height: Paired Hosts | Audit Log)
    // =========================================================================

    fun showFedHubSheet(
        activity: Activity,
        scope: CoroutineScope,
        initialTab: Int = 0,
        onHostsChanged: ((FedHostsPayload) -> Unit)? = null
    ) {
        if (activity.isFinishing || activity.isDestroyed) return
        val app = AgyChatApp.instance
        val hostId = app.getActiveHostId()
        val hostEpoch = app.currentHostEpoch()
        if (hostId.isBlank()) {
            Toast.makeText(activity, "请先选择目标电脑主机", Toast.LENGTH_SHORT).show()
            return
        }
        val tag = HostTag(hostId, hostEpoch)
        val dp = activity.resources.displayMetrics.density
        val showBack = GlobalMoreSheetHelper.willHaveBackParent(activity, "fed_hub")
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)

        root.addView(
            makeHeaderWithClose(
                activity = activity,
                title = "跨主机协同与互信",
                subtitle = "管理当前主机「${app.getActiveHostName()}」的已配对主机、急停开关与审计日志",
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(activity) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
            )
        )

        var activeTab = if (initialTab == 1) 1 else 0
        var latestPayload: FedHostsPayload = FedUiHelper.getCachedHosts(hostId) ?: FedHostsPayload()
        var hostsJob: Job? = null
        var auditJob: Job? = null
        var mutationJob: Job? = null
        var mutationInFlight = false

        fun isValid(): Boolean =
            !activity.isFinishing && !activity.isDestroyed && sheet.isShowing &&
                app.getActiveHostId() == hostId && app.currentHostEpoch() == hostEpoch

        fun isHostAlive(): Boolean =
            !activity.isFinishing && !activity.isDestroyed &&
                app.getActiveHostId() == hostId && app.currentHostEpoch() == hostEpoch

        // Top dual-tab switcher (44dp touch targets)
        val tabBar = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            background = FedUiHelper.buildColorBox(activity, R.color.bg_input, R.color.border_subtle, 10f)
            setPadding((3 * dp).toInt(), (3 * dp).toInt(), (3 * dp).toInt(), (3 * dp).toInt())
        }
        val tabHosts = TextView(activity).apply {
            text = "已配对主机"
            textSize = 13f
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            isClickable = true
            isFocusable = true
        }
        val tabAudit = TextView(activity).apply {
            text = "审计日志"
            textSize = 13f
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            isClickable = true
            isFocusable = true
        }
        tabBar.addView(tabHosts, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        tabBar.addView(tabAudit, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        root.addView(
            tabBar,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )

        val hostsPane = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        val auditPane = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
        }

        val contentHolder = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            addView(hostsPane)
            addView(auditPane)
        }

        val maxH = (activity.resources.displayMetrics.heightPixels * 0.72f).toInt()
        val scroll = MaxHeightScrollView(activity, maxH).apply {
            isVerticalScrollBarEnabled = false
            addView(contentHolder)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        ThemeHelper.applyBottomSheetInsets(root, (18 * dp).toInt(), scroll, 220f)

        // Audit state (uses backend `tail` parameter + `MASK` decision)
        var auditHostFilter = ""
        var auditDecisionFilter = ""
        var auditDirectionFilter = ""
        var auditReqIdFilter = ""
        var auditTail = 50
        var auditEntries = mutableListOf<FedAuditEntry>()
        var auditLoadedOnce = false

        lateinit var renderHostsPane: () -> Unit
        lateinit var loadAudit: (Boolean) -> Unit
        lateinit var renderAuditPane: () -> Unit

        fun updateTabStyles() {
            val count = latestPayload.hosts.size
            tabHosts.text = if (count > 0) "已配对主机 ($count)" else "已配对主机"
            val selBg = FedUiHelper.buildColorBox(activity, R.color.bg_surface, R.color.border_subtle, 8f)
            tabHosts.isSelected = (activeTab == 0)
            tabAudit.isSelected = (activeTab == 1)
            if (activeTab == 0) {
                tabHosts.background = selBg
                tabHosts.setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                tabHosts.setTypeface(null, Typeface.BOLD)
                tabAudit.background = null
                tabAudit.setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                tabAudit.setTypeface(null, Typeface.NORMAL)
                hostsPane.visibility = View.VISIBLE
                auditPane.visibility = View.GONE
            } else {
                tabAudit.background = selBg
                tabAudit.setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                tabAudit.setTypeface(null, Typeface.BOLD)
                tabHosts.background = null
                tabHosts.setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                tabHosts.setTypeface(null, Typeface.NORMAL)
                hostsPane.visibility = View.GONE
                auditPane.visibility = View.VISIBLE
                if (!auditLoadedOnce) {
                    loadAudit(true)
                }
            }
        }

        fun refreshHosts() {
            hostsJob?.cancel()
            hostsJob = scope.launch {
                try {
                    val fetched = withContext(Dispatchers.IO) { app.api.getFedHosts(tag) }
                    if (!isValid()) return@launch
                    latestPayload = fetched
                    FedUiHelper.putCachedHosts(hostId, fetched)
                    onHostsChanged?.invoke(fetched)
                    updateTabStyles()
                    renderHostsPane()
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (!isValid() || t is HostSwitchingException) return@launch
                    hostsPane.removeAllViews()
                    hostsPane.addView(TextView(activity).apply {
                        text = "读取跨主机状态失败：${t.message ?: "请检查电脑端连接"}"
                        textSize = 13f
                        setTextColor(ContextCompat.getColor(activity, R.color.fed_red_text))
                        setPadding(0, (8 * dp).toInt(), 0, (12 * dp).toInt())
                    })
                    hostsPane.addView(makeActionButton(activity, "重试加载", outlined = true).apply {
                        setOnClickListener { refreshHosts() }
                    })
                }
            }
        }

        fun confirmToggleLockdown(targetEnable: Boolean) {
            if (mutationInFlight) return
            val (cSheet, cRoot) = ThemeHelper.createStyledSheet(activity)
            val title = if (targetEnable) "确认开启跨机全局急停？" else "确认解除跨机全局急停？"
            val subtitle = if (targetEnable) {
                "开启后将立刻熔断所有跨主机入站与出站消息、中断在途跨机受控回合，并拒绝新配对请求，直到你手动解除。"
            } else {
                "解除后将恢复已配对主机的正常通信；已有会话暴露仍按各自权限与过期时间受控生效。"
            }
            cRoot.addView(ThemeHelper.createSheetHeader(activity, title, subtitle))
            val btnConfirm = makeActionButton(
                activity,
                if (targetEnable) "立即急停（熔断全部跨机）" else "确认解除急停",
                outlined = false,
                danger = targetEnable
            ).apply {
                setOnClickListener {
                    if (mutationInFlight || !isHostAlive()) return@setOnClickListener
                    mutationInFlight = true
                    isEnabled = false
                    mutationJob = scope.launch {
                        try {
                            val nowLock = withContext(Dispatchers.IO) {
                                app.api.setFedLockdown(
                                    enabled = targetEnable,
                                    reason = if (targetEnable) "manual_android_killswitch" else "",
                                    hostTag = tag
                                )
                            }
                            if (!isHostAlive()) return@launch
                            if (cSheet.isShowing) cSheet.dismiss()
                            latestPayload = latestPayload.copy(lockdown = nowLock)
                            FedUiHelper.putCachedHosts(hostId, latestPayload)
                            onHostsChanged?.invoke(latestPayload)
                            if (isValid()) renderHostsPane()
                            Toast.makeText(
                                activity,
                                if (nowLock) "已开启跨机全局急停" else "已解除跨机全局急停",
                                Toast.LENGTH_SHORT
                            ).show()
                        } catch (e: CancellationException) {
                            throw e
                        } catch (t: Throwable) {
                            if (!isHostAlive() || t is HostSwitchingException) return@launch
                            isEnabled = true
                            val msg = if (t is FedApiException) {
                                FedUiHelper.buildFedRecoveryInfo(t.httpCode, t.errorCode, t.ruleId, t.runState, rawMessage = t.message).summary
                            } else t.message ?: "操作失败"
                            Toast.makeText(activity, msg, Toast.LENGTH_LONG).show()
                        } finally {
                            mutationInFlight = false
                        }
                    }
                }
            }
            val btnCancel = makeActionButton(activity, "取消", outlined = true).apply {
                setOnClickListener { cSheet.dismiss() }
            }
            cRoot.addView(makeHorizontalButtonBar(activity, btnCancel, btnConfirm))
            attachOverlayLifecycleAndShow(activity, cSheet, cRoot)
        }

        fun showRenameHostSheet(host: FedHostStatusView) {
            if (mutationInFlight) return
            val (rSheet, rRoot) = ThemeHelper.createStyledSheet(activity)
            rRoot.addView(
                ThemeHelper.createSheetHeader(
                    activity,
                    "重命名主机别名",
                    "当前：@${host.handle} · 指纹 ${host.hostFpShort}"
                )
            )
            val et = EditText(activity).apply {
                setText(host.handle)
                setSelection(text.length)
                hint = "1~16 位中英文、数字、_ 或 -（不以 - 开头）"
                inputType = InputType.TYPE_CLASS_TEXT
                maxLines = 1
                textSize = 15f
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                setHintTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                background = FedUiHelper.buildColorBox(activity, R.color.bg_input, R.color.border_subtle, 10f)
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            }
            rRoot.addView(
                et,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
            val tvErr = TextView(activity).apply {
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.fed_red_text))
                setPadding((2 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt(), (8 * dp).toInt())
                visibility = View.GONE
            }
            rRoot.addView(tvErr)

            val btnSave = makeActionButton(activity, "保存别名")
            val existingHandles = latestPayload.hosts.map { it.handle }

            fun validateNow(): Boolean {
                val res = FedUiHelper.validateFedHostHandle(et.text.toString(), existingHandles, host.handle)
                if (!res.valid) {
                    tvErr.text = res.error
                    tvErr.visibility = View.VISIBLE
                    btnSave.isEnabled = false
                    return false
                }
                tvErr.visibility = View.GONE
                btnSave.isEnabled = !mutationInFlight && res.normalized != host.handle
                return true
            }

            et.addTextChangedListener(object : TextWatcher {
                override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
                override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
                override fun afterTextChanged(s: Editable?) { validateNow() }
            })
            validateNow()

            btnSave.setOnClickListener {
                if (mutationInFlight || !isHostAlive()) return@setOnClickListener
                val res = FedUiHelper.validateFedHostHandle(et.text.toString(), existingHandles, host.handle)
                if (!res.valid) return@setOnClickListener
                mutationInFlight = true
                btnSave.isEnabled = false
                mutationJob = scope.launch {
                    try {
                        withContext(Dispatchers.IO) {
                            app.api.renameFedHost(host.handle.ifBlank { host.hostFpShort }, res.normalized, tag)
                        }
                        if (!isHostAlive()) return@launch
                        if (rSheet.isShowing) rSheet.dismiss()
                        Toast.makeText(activity, "已重命名为 @${res.normalized}", Toast.LENGTH_SHORT).show()
                        if (isValid()) refreshHosts()
                    } catch (e: CancellationException) {
                        throw e
                    } catch (t: Throwable) {
                        if (!isHostAlive() || t is HostSwitchingException) return@launch
                        btnSave.isEnabled = true
                        if (rSheet.isShowing) {
                            tvErr.text = t.message ?: "重命名失败"
                            tvErr.visibility = View.VISIBLE
                        }
                    } finally {
                        mutationInFlight = false
                    }
                }
            }
            val btnCancel = makeActionButton(activity, "取消", outlined = true).apply {
                setOnClickListener { rSheet.dismiss() }
            }
            rRoot.addView(makeHorizontalButtonBar(activity, btnCancel, btnSave))
            attachOverlayLifecycleAndShow(activity, rSheet, rRoot)
        }

        fun showRevokeHostConfirm(host: FedHostStatusView) {
            if (mutationInFlight) return
            val (dSheet, dRoot) = ThemeHelper.createStyledSheet(activity)
            dRoot.addView(
                ThemeHelper.createSheetHeader(
                    activity,
                    "吊销主机互信：@${host.handle}",
                    "吊销后将立即断开与该主机的跨机连接并撤销全部入站权限（指纹 ${host.hostFpShort}），需重新在本机 CLI 完成配对才能恢复。"
                )
            )
            val btnRevoke = makeActionButton(activity, "确认吊销 @${host.handle}", danger = true).apply {
                setOnClickListener {
                    if (mutationInFlight || !isHostAlive()) return@setOnClickListener
                    mutationInFlight = true
                    isEnabled = false
                    mutationJob = scope.launch {
                        try {
                            withContext(Dispatchers.IO) {
                                app.api.revokeFedHost(host.handle.ifBlank { host.hostFpShort }, tag)
                            }
                            if (!isHostAlive()) return@launch
                            if (dSheet.isShowing) dSheet.dismiss()
                            Toast.makeText(activity, "已吊销 @${host.handle} 互信", Toast.LENGTH_SHORT).show()
                            if (isValid()) refreshHosts()
                        } catch (e: CancellationException) {
                            throw e
                        } catch (t: Throwable) {
                            if (!isHostAlive() || t is HostSwitchingException) return@launch
                            isEnabled = true
                            Toast.makeText(activity, "吊销失败：${t.message}", Toast.LENGTH_LONG).show()
                        } finally {
                            mutationInFlight = false
                        }
                    }
                }
            }
            val btnCancel = makeActionButton(activity, "取消", outlined = true).apply {
                setOnClickListener { dSheet.dismiss() }
            }
            dRoot.addView(makeHorizontalButtonBar(activity, btnCancel, btnRevoke))
            attachOverlayLifecycleAndShow(activity, dSheet, dRoot)
        }

        fun buildCodeCopyRow(stepTitle: String, command: String): LinearLayout {
            val box = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                setPadding(0, (6 * dp).toInt(), 0, (4 * dp).toInt())
            }
            box.addView(TextView(activity).apply {
                text = stepTitle
                textSize = 12f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setPadding(0, 0, 0, (4 * dp).toInt())
            })
            val row = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                background = FedUiHelper.buildColorBox(activity, R.color.bg_code_block, R.color.border_subtle, 8f)
                setPadding((10 * dp).toInt(), (4 * dp).toInt(), (4 * dp).toInt(), (4 * dp).toInt())
            }
            val hsv = HorizontalScrollView(activity).apply {
                isHorizontalScrollBarEnabled = false
                addView(TextView(activity).apply {
                    text = command
                    textSize = 12f
                    typeface = Typeface.MONOSPACE
                    setTextColor(ContextCompat.getColor(activity, R.color.text_code_block))
                    maxLines = 1
                })
            }
            row.addView(hsv, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            val btnCopy = TextView(activity).apply {
                text = "复制"
                textSize = 12f
                setTypeface(typeface, Typeface.BOLD)
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                minWidth = (54 * dp).toInt()
                setTextColor(ContextCompat.getColor(activity, R.color.fed_blue_text))
                background = FedUiHelper.buildPillRippleDrawable(
                    activity,
                    ContextCompat.getColor(activity, R.color.fed_blue_bg),
                    ContextCompat.getColor(activity, R.color.fed_blue_border),
                    ContextCompat.getColor(activity, R.color.fed_ripple_blue),
                    cornerRadiusDp = 8f
                )
                setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt())
                isClickable = true
                isFocusable = true
                setOnClickListener { copyText(activity, "fed_cli_cmd", command, "已复制命令") }
            }
            row.addView(
                btnCopy,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginStart = (8 * dp).toInt()
                }
            )
            box.addView(row)
            return box
        }

        renderHostsPane = {
            hostsPane.removeAllViews()
            val locked = latestPayload.lockdown

            // 1. Kill Switch Card
            val killCard = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = if (locked) {
                    FedUiHelper.buildColorBox(activity, R.color.fed_red_bg, R.color.fed_red_border, 12f)
                } else {
                    FedUiHelper.buildColorBox(activity, R.color.bg_card, R.color.border_subtle, 12f)
                }
                setPadding((12 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt())
            }
            val killTop = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            val killIconColor = ContextCompat.getColor(activity, if (locked) R.color.fed_red_text else R.color.fed_blue_text)
            killTop.addView(makeIconView(activity, if (locked) R.drawable.ic_fed_warn else R.drawable.ic_fed_shield, killIconColor, 18f))
            killTop.addView(TextView(activity).apply {
                text = if (locked) "跨机全局急停已激活" else "跨机协作安全运行中"
                textSize = 14f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, if (locked) R.color.fed_red_text else R.color.text_primary))
                setPadding((8 * dp).toInt(), 0, 0, 0)
            }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            killCard.addView(killTop)

            killCard.addView(TextView(activity).apply {
                text = if (locked) {
                    "已熔断所有入站与出站跨主机消息及配对请求；仅本机与手机端控制正常可用。"
                } else {
                    val localInfo = buildString {
                        if (latestPayload.selfHostLabel.isNotBlank()) append("本机 ${latestPayload.selfHostLabel}")
                        if (latestPayload.selfNodeId.isNotBlank()) {
                            if (isNotEmpty()) append(" · ")
                            append("节点 ${latestPayload.selfNodeId.take(8)}")
                        }
                    }.ifEmpty { "默认零暴露 · 严格出站脱敏已启用" }
                    "$localInfo；异常时可一键紧急熔断全部跨主机通信。"
                }
                textSize = 12f
                setLineSpacing(0f, 1.25f)
                setTextColor(ContextCompat.getColor(activity, if (locked) R.color.fed_red_text else R.color.text_secondary))
                setPadding(0, (6 * dp).toInt(), 0, (10 * dp).toInt())
            })
            killCard.addView(
                makeActionButton(
                    activity,
                    if (locked) "解除全局急停" else "一键全局急停（熔断全部跨机）",
                    outlined = !locked,
                    danger = true
                ).apply {
                    setOnClickListener { confirmToggleLockdown(!locked) }
                },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
            hostsPane.addView(
                killCard,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (12 * dp).toInt()
                }
            )

            // 2. Paired Hosts List
            val listHeader = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding((2 * dp).toInt(), 0, (2 * dp).toInt(), (6 * dp).toInt())
            }
            listHeader.addView(TextView(activity).apply {
                text = "已配对主机 (${latestPayload.hosts.size})"
                textSize = 12.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            listHeader.addView(TextView(activity).apply {
                text = "刷新"
                textSize = 12.5f
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.fed_blue_text))
                setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt())
                isClickable = true
                isFocusable = true
                setOnClickListener { refreshHosts() }
            })
            hostsPane.addView(listHeader)

            if (latestPayload.hosts.isEmpty()) {
                val emptyBox = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    background = FedUiHelper.buildColorBox(activity, R.color.bg_card, R.color.border_subtle, 12f)
                    setPadding((14 * dp).toInt(), (14 * dp).toInt(), (14 * dp).toInt(), (14 * dp).toInt())
                }
                emptyBox.addView(TextView(activity).apply {
                    text = "暂未配对其他主机"
                    textSize = 14f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                })
                emptyBox.addView(TextView(activity).apply {
                    text = "完成两台电脑本机配对后，即可在对话中通过 @主机名/会话别名 跨主机协作。"
                    textSize = 12f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                    setPadding(0, (4 * dp).toInt(), 0, 0)
                })
                hostsPane.addView(
                    emptyBox,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (12 * dp).toInt()
                    }
                )
            } else {
                for (h in latestPayload.hosts) {
                    val status = FedUiHelper.describeFedHostStatus(h)
                    val (tColor, bColor, brColor) = FedUiHelper.resolveToneColors(activity, status.tone)
                    val card = LinearLayout(activity).apply {
                        orientation = LinearLayout.VERTICAL
                        background = FedUiHelper.buildColorBox(activity, R.color.bg_card, R.color.border_subtle, 12f)
                        setPadding((12 * dp).toInt(), (11 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                    }
                    val top = LinearLayout(activity).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_VERTICAL
                    }
                    top.addView(makeIconView(activity, R.drawable.ic_fed_globe, tColor, 16f))
                    val titleStr = buildString {
                        append("@").append(h.handle)
                        if (h.hostLabel.isNotBlank()) append(" · ").append(h.hostLabel)
                    }
                    top.addView(TextView(activity).apply {
                        text = titleStr
                        textSize = 14f
                        typeface = Typeface.MONOSPACE
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                        setPadding((6 * dp).toInt(), 0, (6 * dp).toInt(), 0)
                        maxLines = 1
                        ellipsize = TextUtils.TruncateAt.END
                    }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                    top.addView(TextView(activity).apply {
                        text = status.label
                        textSize = 11f
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(tColor)
                        background = FedUiHelper.buildPillRippleDrawable(
                            activity, bColor, brColor, Color.TRANSPARENT, cornerRadiusDp = 999f
                        )
                        setPadding((8 * dp).toInt(), (3 * dp).toInt(), (8 * dp).toInt(), (3 * dp).toInt())
                    })
                    card.addView(top)

                    card.addView(TextView(activity).apply {
                        text = buildString {
                            append("指纹 ").append(h.hostFpShort.ifBlank { "-" })
                            if (h.os.isNotBlank()) append(" · ").append(h.os.uppercase(Locale.ROOT))
                            if (h.exposedSessionsCount > 0) append(" · 已暴露 ${h.exposedSessionsCount} 会话")
                            append(" · ").append(status.detail)
                        }
                        textSize = 11.5f
                        setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                        setPadding(0, (5 * dp).toInt(), 0, (8 * dp).toInt())
                    })

                    val actions = LinearLayout(activity).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.END
                    }
                    val btnRename = TextView(activity).apply {
                        text = "重命名"
                        textSize = 12.5f
                        setTypeface(typeface, Typeface.BOLD)
                        gravity = Gravity.CENTER
                        minHeight = (44 * dp).toInt()
                        setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                        background = FedUiHelper.buildPillRippleDrawable(
                            activity,
                            ContextCompat.getColor(activity, R.color.bg_input),
                            ContextCompat.getColor(activity, R.color.border_subtle),
                            ContextCompat.getColor(activity, R.color.fed_ripple_blue),
                            cornerRadiusDp = 9f
                        )
                        setPadding((14 * dp).toInt(), (6 * dp).toInt(), (14 * dp).toInt(), (6 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                        setOnClickListener { showRenameHostSheet(h) }
                    }
                    val btnRevoke = TextView(activity).apply {
                        text = "吊销"
                        textSize = 12.5f
                        setTypeface(typeface, Typeface.BOLD)
                        gravity = Gravity.CENTER
                        minHeight = (44 * dp).toInt()
                        setTextColor(ContextCompat.getColor(activity, R.color.fed_red_text))
                        background = FedUiHelper.buildPillRippleDrawable(
                            activity,
                            ContextCompat.getColor(activity, R.color.fed_red_bg),
                            ContextCompat.getColor(activity, R.color.fed_red_border),
                            ContextCompat.getColor(activity, R.color.fed_ripple_red),
                            cornerRadiusDp = 9f
                        )
                        setPadding((14 * dp).toInt(), (6 * dp).toInt(), (14 * dp).toInt(), (6 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                        setOnClickListener { showRevokeHostConfirm(h) }
                    }
                    actions.addView(btnRename)
                    actions.addView(
                        btnRevoke,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            marginStart = (8 * dp).toInt()
                        }
                    )
                    card.addView(actions)
                    hostsPane.addView(
                        card,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            bottomMargin = (8 * dp).toInt()
                        }
                    )
                }
            }

            // 2b. Wave 3 M3.5: One-Shot Approval Tickets shortcut + Phone mTLS Dual-Fingerprint Bridge Pairing
            val m35Card = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = FedUiHelper.buildColorBox(activity, R.color.bg_card, R.color.border_subtle, 12f)
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            }
            val approvalsBtn = makeActionButton(activity, "查看跨机待审批票据", outlined = true).apply {
                setOnClickListener {
                    showFedApprovalsSheet(activity, scope)
                }
            }
            m35Card.addView(approvalsBtn, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

            val allHosts = app.listHosts()
            if (Wave3AndroidLogic.canShowMobileBridgePairing(allHosts)) {
                val bridgeBtn = makeActionButton(activity, "用本机一键互配两台电脑（免抄配对码）", outlined = false).apply {
                    backgroundTintList = android.content.res.ColorStateList.valueOf(Color.parseColor("#2563EB"))
                    setTextColor(Color.WHITE)
                    setIconResource(R.drawable.ic_fed_bridge)
                    iconSize = (18 * dp).toInt()
                    iconPadding = (8 * dp).toInt()
                    setOnClickListener {
                        showMobileBridgePairSheet(activity, scope) {
                            refreshHosts()
                        }
                    }
                }
                m35Card.addView(
                    bridgeBtn,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        topMargin = (8 * dp).toInt()
                    }
                )
                m35Card.addView(TextView(activity).apply {
                    text = "手机通过双向加密通道交叉校验双方指纹，安全完成两台已绑电脑一键互信"
                    textSize = 11.5f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                    setPadding((2 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt(), 0)
                })
            }
            hostsPane.addView(
                m35Card,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (4 * dp).toInt()
                    bottomMargin = (8 * dp).toInt()
                }
            )

            // 3. Pure CLI 2-step Pairing Guide (fallback for non-Relay / LAN hosts)
            val pairCard = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = FedUiHelper.buildColorBox(activity, R.color.bg_card, R.color.border_subtle, 12f)
                setPadding((12 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt())
            }
            pairCard.addView(TextView(activity).apply {
                text = "新增跨主机互信（本机终端两步配对）"
                textSize = 13.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            })
            pairCard.addView(TextView(activity).apply {
                text = "出于私钥安全边界，主机间互信配对须在两台电脑的本地终端直接完成："
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setPadding(0, (4 * dp).toInt(), 0, (4 * dp).toInt())
            })
            pairCard.addView(buildCodeCopyRow("第 1 步 · 在发起配对的电脑终端执行：", "iflyterm host pair --wait"))
            pairCard.addView(
                buildCodeCopyRow(
                    "第 2 步 · 在另一台电脑粘贴 iflyterm://fed-pair?... 到 stdin：",
                    "iflyterm host accept --stdin"
                )
            )
            pairCard.addView(TextView(activity).apply {
                text = "安全提示：请务必通过 --stdin 交互粘贴配对口令，切勿直接将配对链接作为命令行参数传入，防止被进程列表或命令历史记录。"
                textSize = 11f
                setLineSpacing(0f, 1.25f)
                setTextColor(ContextCompat.getColor(activity, R.color.fed_amber_text))
                setPadding(0, (6 * dp).toInt(), 0, 0)
            })
            hostsPane.addView(
                pairCard,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (4 * dp).toInt()
                    bottomMargin = (8 * dp).toInt()
                }
            )
        }

        // Audit Log Pane
        val auditFilterBox = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, 0, 0, (8 * dp).toInt())
        }
        val auditListBox = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }
        auditPane.addView(auditFilterBox)
        auditPane.addView(auditListBox)

        fun buildFilterChips(
            label: String,
            options: List<Pair<String, String>>,
            selected: String,
            onPick: (String) -> Unit
        ): View {
            val row = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(0, (3 * dp).toInt(), 0, (3 * dp).toInt())
            }
            row.addView(TextView(activity).apply {
                text = label
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                setPadding(0, 0, (6 * dp).toInt(), 0)
            })
            val hsv = HorizontalScrollView(activity).apply { isHorizontalScrollBarEnabled = false }
            val inner = LinearLayout(activity).apply { orientation = LinearLayout.HORIZONTAL }
            for ((txt, v) in options) {
                val isSel = v == selected
                val chip = TextView(activity).apply {
                    text = txt
                    textSize = 12f
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    setTypeface(null, if (isSel) Typeface.BOLD else Typeface.NORMAL)
                    setTextColor(
                        ContextCompat.getColor(
                            activity,
                            if (isSel) R.color.fed_blue_text else R.color.text_secondary
                        )
                    )
                    background = FedUiHelper.buildPillRippleDrawable(
                        activity,
                        ContextCompat.getColor(activity, if (isSel) R.color.fed_blue_bg else R.color.bg_input),
                        ContextCompat.getColor(activity, if (isSel) R.color.fed_blue_border else R.color.border_subtle),
                        ContextCompat.getColor(activity, R.color.fed_ripple_blue),
                        cornerRadiusDp = 999f
                    )
                    setPadding((12 * dp).toInt(), (6 * dp).toInt(), (12 * dp).toInt(), (6 * dp).toInt())
                    isSelected = isSel
                    isClickable = true
                    isFocusable = true
                    setOnClickListener { onPick(v) }
                }
                inner.addView(
                    chip,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        marginEnd = (6 * dp).toInt()
                    }
                )
            }
            hsv.addView(inner)
            row.addView(hsv, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            return row
        }

        renderAuditPane = {
            auditFilterBox.removeAllViews()
            val hostOptions = mutableListOf("全部" to "")
            latestPayload.hosts.forEach { h -> hostOptions.add("@${h.handle}" to h.handle) }
            if (hostOptions.size > 1) {
                auditFilterBox.addView(buildFilterChips("主机", hostOptions, auditHostFilter) {
                    auditHostFilter = it
                    loadAudit(true)
                })
            }
            auditFilterBox.addView(
                buildFilterChips(
                    "决策",
                    listOf("全部" to "", "放行" to "ALLOW", "脱敏" to "MASK", "阻断" to "BLOCK", "拒绝" to "REJECT"),
                    auditDecisionFilter
                ) {
                    auditDecisionFilter = it
                    loadAudit(true)
                }
            )
            auditFilterBox.addView(
                buildFilterChips(
                    "方向",
                    listOf("全部" to "", "入站" to "inbound", "出站" to "outbound"),
                    auditDirectionFilter
                ) {
                    auditDirectionFilter = it
                    loadAudit(true)
                }
            )
            val reqRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(0, (4 * dp).toInt(), 0, 0)
            }
            val etReq = EditText(activity).apply {
                setText(auditReqIdFilter)
                hint = "按请求单号精确筛选..."
                textSize = 13f
                maxLines = 1
                minHeight = (44 * dp).toInt()
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                setHintTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                background = FedUiHelper.buildColorBox(activity, R.color.bg_input, R.color.border_subtle, 8f)
                setPadding((10 * dp).toInt(), (7 * dp).toInt(), (10 * dp).toInt(), (7 * dp).toInt())
            }
            reqRow.addView(etReq, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            val btnQuery = TextView(activity).apply {
                text = "查询"
                textSize = 12.5f
                setTypeface(typeface, Typeface.BOLD)
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                setTextColor(ContextCompat.getColor(activity, R.color.fed_blue_text))
                background = FedUiHelper.buildPillRippleDrawable(
                    activity,
                    ContextCompat.getColor(activity, R.color.fed_blue_bg),
                    ContextCompat.getColor(activity, R.color.fed_blue_border),
                    ContextCompat.getColor(activity, R.color.fed_ripple_blue),
                    cornerRadiusDp = 8f
                )
                setPadding((14 * dp).toInt(), (6 * dp).toInt(), (14 * dp).toInt(), (6 * dp).toInt())
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    auditReqIdFilter = etReq.text.toString().trim()
                    loadAudit(true)
                }
            }
            reqRow.addView(
                btnQuery,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginStart = (6 * dp).toInt()
                }
            )
            auditFilterBox.addView(reqRow)
            auditFilterBox.addView(TextView(activity).apply {
                text = "本机留痕：0600 权限 · 14 天滚动清理 · 仅保存脱敏摘要与类别计数"
                textSize = 11f
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                setPadding((2 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt(), (2 * dp).toInt())
            })

            auditListBox.removeAllViews()
            if (auditEntries.isEmpty()) {
                val hasFilter = auditHostFilter.isNotEmpty() || auditDecisionFilter.isNotEmpty() ||
                    auditDirectionFilter.isNotEmpty() || auditReqIdFilter.isNotEmpty()
                auditListBox.addView(TextView(activity).apply {
                    text = if (auditLoadedOnce) "暂无符合条件的跨主机审计记录（仅保存脱敏摘要与类别计数）" else "正在加载审计日志..."
                    textSize = 12.5f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                    setPadding((4 * dp).toInt(), (14 * dp).toInt(), (4 * dp).toInt(), (10 * dp).toInt())
                })
                if (auditLoadedOnce && hasFilter) {
                    auditListBox.addView(makeActionButton(activity, "重置筛选条件", outlined = true).apply {
                        setOnClickListener {
                            auditHostFilter = ""
                            auditDecisionFilter = ""
                            auditDirectionFilter = ""
                            auditReqIdFilter = ""
                            loadAudit(true)
                        }
                    })
                }
            } else {
                for (entry in auditEntries) {
                    val dec = entry.decision.uppercase(Locale.ROOT)
                    val tone = when (dec) {
                        "ALLOW" -> FedUiHelper.HostStatusTone.GREEN
                        "MASK" -> FedUiHelper.HostStatusTone.BLUE
                        "BLOCK" -> FedUiHelper.HostStatusTone.RED
                        "REJECT" -> FedUiHelper.HostStatusTone.AMBER
                        else -> FedUiHelper.HostStatusTone.MUTED
                    }
                    val (tColor, bColor, brColor) = FedUiHelper.resolveToneColors(activity, tone)
                    val card = LinearLayout(activity).apply {
                        orientation = LinearLayout.VERTICAL
                        background = FedUiHelper.buildColorBox(activity, R.color.bg_card, R.color.border_subtle, 10f)
                        setPadding((10 * dp).toInt(), (9 * dp).toInt(), (10 * dp).toInt(), (9 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                    }
                    val topRow = LinearLayout(activity).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_VERTICAL
                    }
                    topRow.addView(TextView(activity).apply {
                        text = dec.ifEmpty { "LOG" }
                        textSize = 10.5f
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(tColor)
                        background = FedUiHelper.buildPillRippleDrawable(
                            activity, bColor, brColor, Color.TRANSPARENT, cornerRadiusDp = 6f
                        )
                        setPadding((6 * dp).toInt(), (2 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt())
                    })
                    val dirLabel = if (entry.direction.equals("inbound", ignoreCase = true)) "入站" else "出站"
                    val peerLabel = entry.peerHandle.ifBlank { entry.peerHostFpShort.ifBlank { "unknown" } }
                    topRow.addView(TextView(activity).apply {
                        text = "$dirLabel · @$peerLabel"
                        textSize = 12.5f
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                        setPadding((6 * dp).toInt(), 0, (6 * dp).toInt(), 0)
                        maxLines = 1
                        ellipsize = TextUtils.TruncateAt.END
                    }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                    topRow.addView(TextView(activity).apply {
                        text = formatAuditTime(entry.tsMs)
                        textSize = 10.5f
                        fontFeatureSettings = "tnum"
                        setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                    })
                    card.addView(topRow)

                    val metaParts = mutableListOf<String>()
                    if (entry.reqId.isNotBlank()) metaParts.add(entry.reqId)
                    if (entry.hop > 0 || entry.maxHops > 0) {
                        metaParts.add("hop ${entry.hop}/${entry.maxHops.coerceAtLeast(1)}")
                    }
                    if (entry.transport.isNotBlank()) {
                        val tr = if (entry.latencyMs > 0L) "${entry.transport} ${entry.latencyMs}ms" else entry.transport
                        metaParts.add(tr)
                    }
                    if (entry.errorCode.isNotBlank()) metaParts.add(entry.errorCode)
                    if (entry.ruleIds.isNotEmpty()) metaParts.add(entry.ruleIds.joinToString(","))
                    val totalRed = entry.redactions.values.sum()
                    if (totalRed > 0) {
                        val cats = FedUiHelper.formatRedactedCategories(entry.redactions)
                        metaParts.add(if (cats.isNotEmpty()) "脱敏 $totalRed 处（$cats）" else "脱敏 $totalRed 处")
                    }
                    card.addView(TextView(activity).apply {
                        text = metaParts.joinToString(" · ").ifEmpty { "跨主机审计记录" }
                        textSize = 11.5f
                        setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                        setPadding(0, (4 * dp).toInt(), 0, 0)
                    })

                    var tvPreview: TextView? = null
                    if (entry.sanitizedPreview.isNotBlank()) {
                        tvPreview = TextView(activity).apply {
                            text = "脱敏摘要：${entry.sanitizedPreview}"
                            textSize = 11.5f
                            maxLines = 2
                            ellipsize = TextUtils.TruncateAt.END
                            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                            setPadding(0, (5 * dp).toInt(), 0, 0)
                        }
                        card.addView(tvPreview)
                    }
                    var tvHash: TextView? = null
                    if (entry.payloadSha256Prefix.isNotBlank()) {
                        tvHash = TextView(activity).apply {
                            text = "SHA-256: ${entry.payloadSha256Prefix}"
                            textSize = 10.5f
                            typeface = Typeface.MONOSPACE
                            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                            setPadding(0, (4 * dp).toInt(), 0, 0)
                            visibility = View.GONE
                        }
                        card.addView(tvHash)
                    }
                    var expanded = false
                    androidx.core.view.ViewCompat.setStateDescription(card, "已折叠，点击展开全文与摘要哈希")
                    card.setOnClickListener {
                        expanded = !expanded
                        tvPreview?.let { tv ->
                            tv.maxLines = if (expanded) Int.MAX_VALUE else 2
                            tv.ellipsize = if (expanded) null else TextUtils.TruncateAt.END
                        }
                        tvHash?.visibility = if (expanded) View.VISIBLE else View.GONE
                        androidx.core.view.ViewCompat.setStateDescription(
                            card,
                            if (expanded) "已展开全文" else "已折叠，点击展开全文与摘要哈希"
                        )
                    }
                    auditListBox.addView(
                        card,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            bottomMargin = (6 * dp).toInt()
                        }
                    )
                }
                if (auditEntries.size >= auditTail && auditTail < 500) {
                    auditListBox.addView(makeActionButton(activity, "加载更多审计记录", outlined = true).apply {
                        setOnClickListener { loadAudit(false) }
                    })
                }
            }
        }

        loadAudit = { reset ->
            auditJob?.cancel()
            if (reset) {
                auditTail = 50
            } else {
                auditTail = minOf(500, auditTail + 50)
            }
            auditJob = scope.launch {
                try {
                    val payload = withContext(Dispatchers.IO) {
                        app.api.getFedAudit(
                            host = auditHostFilter,
                            decision = auditDecisionFilter,
                            direction = auditDirectionFilter,
                            reqId = auditReqIdFilter,
                            tail = auditTail,
                            hostTag = tag
                        )
                    }
                    if (!isValid()) return@launch
                    auditLoadedOnce = true
                    auditEntries = payload.entries.toMutableList()
                    renderAuditPane()
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (!isValid() || t is HostSwitchingException) return@launch
                    auditLoadedOnce = true
                    auditListBox.removeAllViews()
                    auditListBox.addView(TextView(activity).apply {
                        text = "读取审计日志失败：${t.message}"
                        textSize = 12.5f
                        setTextColor(ContextCompat.getColor(activity, R.color.fed_red_text))
                        setPadding((4 * dp).toInt(), (10 * dp).toInt(), (4 * dp).toInt(), (10 * dp).toInt())
                    })
                }
            }
        }

        tabHosts.setOnClickListener {
            if (activeTab != 0) {
                activeTab = 0
                updateTabStyles()
            }
        }
        tabAudit.setOnClickListener {
            if (activeTab != 1) {
                activeTab = 1
                updateTabStyles()
            }
        }

        updateTabStyles()
        renderHostsPane()
        renderAuditPane()

        attachPageLifecycleAndShow(
            activity = activity,
            sheet = sheet,
            root = root,
            routeKey = "fed_hub",
            reopenSelf = { showFedHubSheet(activity, scope, activeTab, onHostsChanged) }
        ) {
            hostsJob?.cancel()
            auditJob?.cancel()
            mutationJob?.cancel()
        }
        refreshHosts()
    }

    // =========================================================================
    // 2. Session Exposure Policy Sheet (strictly read_only | controlled_task)
    // =========================================================================

    fun showFedExposureSheet(
        activity: Activity,
        scope: CoroutineScope,
        sessionKey: String,
        displayTitle: String,
        provider: String,
        cwd: String,
        existing: FedExposureSummary?,
        pairedHosts: List<FedHostStatusView>,
        onChanged: (FedExposureSummary?) -> Unit,
        onOpenAudit: (() -> Unit)? = null
    ) {
        if (activity.isFinishing || activity.isDestroyed) return
        val app = AgyChatApp.instance
        val hostId = app.getActiveHostId()
        val hostEpoch = app.currentHostEpoch()
        if (hostId.isBlank() || sessionKey.isBlank()) {
            Toast.makeText(activity, "当前会话暂不支持跨机暴露", Toast.LENGTH_SHORT).show()
            return
        }
        val tag = HostTag(hostId, hostEpoch)
        val dp = activity.resources.displayMetrics.density
        val isSoftCli = FedUiHelper.isSoftCliProvider(provider)
        val showBack = GlobalMoreSheetHelper.willHaveBackParent(activity, "fed_exposure")
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)

        root.addView(
            makeHeaderWithClose(
                activity = activity,
                title = "跨机接入设置",
                subtitle = "${displayTitle.ifBlank { sessionKey }} · 默认零暴露，到期自动收回",
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(activity) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
            )
        )

        var currentHosts = pairedHosts
        var selectedTier = existing?.tier?.takeIf { it == "read_only" || it == "controlled_task" } ?: "read_only"
        if (isSoftCli) selectedTier = "read_only"
        var selectedTtlSec = 7200L // default 2h
        var ttlTouched = existing == null
        var sessionLifetime = existing?.sessionLifetime ?: true
        var allHostsMode = existing == null || existing.allowedPrincipals.isEmpty()
        val selectedPrincipals = LinkedHashSet<String>().apply {
            existing?.allowedPrincipals?.forEach { p ->
                val low = p.trim().lowercase(Locale.ROOT)
                if (low.startsWith("host:") && low.length == 69) add(low)
                else if (low.length == 64 && low.all { it in '0'..'9' || it in 'a'..'f' }) add("host:$low")
            }
        }
        val allowedRoots = existing?.allowedRoots?.takeIf { it.isNotEmpty() } ?: listOfNotNull(cwd.trim().takeIf { it.isNotEmpty() })
        var softCliAcked = existing?.unsafeSoftCli == true
        val initialTier = selectedTier
        val initialSessionLifetime = sessionLifetime
        val initialAllHostsMode = allHostsMode
        val initialPrincipals = selectedPrincipals.toSet()
        val initialAllowedRoots = allowedRoots.toList()
        val initialSoftCliAcked = softCliAcked
        var saveJob: Job? = null
        var hostsLoadJob: Job? = null
        var opInFlight = false

        fun isValid(): Boolean =
            !activity.isFinishing && !activity.isDestroyed && sheet.isShowing &&
                app.getActiveHostId() == hostId && app.currentHostEpoch() == hostEpoch

        val body = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }

        // Inline error box (especially for hook_not_installed)
        val errorBox = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            background = FedUiHelper.buildColorBox(activity, R.color.fed_amber_bg, R.color.fed_amber_border, 10f)
            setPadding((11 * dp).toInt(), (9 * dp).toInt(), (11 * dp).toInt(), (9 * dp).toInt())
            visibility = View.GONE
        }
        body.addView(
            errorBox,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )

        fun showInlineError(rec: FedUiHelper.RecoveryInfo) {
            errorBox.removeAllViews()
            val isRed = rec.tone == FedUiHelper.HostStatusTone.RED
            errorBox.background = FedUiHelper.buildColorBox(
                activity,
                if (isRed) R.color.fed_red_bg else R.color.fed_amber_bg,
                if (isRed) R.color.fed_red_border else R.color.fed_amber_border,
                10f
            )
            val titleColor = ContextCompat.getColor(activity, if (isRed) R.color.fed_red_text else R.color.fed_amber_text)
            errorBox.addView(TextView(activity).apply {
                text = rec.title
                textSize = 13f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(titleColor)
            })
            errorBox.addView(TextView(activity).apply {
                text = buildString {
                    append(rec.summary)
                    if (rec.guidance.isNotBlank()) {
                        append("\n")
                        append(rec.guidance)
                    }
                }
                textSize = 12f
                setLineSpacing(0f, 1.22f)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                setPadding(0, (4 * dp).toInt(), 0, 0)
            })
            if (rec.copyCommand.isNotBlank()) {
                val btnCopy = TextView(activity).apply {
                    text = "复制命令：${rec.copyCommand}"
                    textSize = 12f
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    typeface = Typeface.MONOSPACE
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(activity, R.color.fed_blue_text))
                    background = FedUiHelper.buildPillRippleDrawable(
                        activity,
                        ContextCompat.getColor(activity, R.color.fed_blue_bg),
                        ContextCompat.getColor(activity, R.color.fed_blue_border),
                        ContextCompat.getColor(activity, R.color.fed_ripple_blue),
                        cornerRadiusDp = 8f
                    )
                    setPadding((12 * dp).toInt(), (8 * dp).toInt(), (12 * dp).toInt(), (8 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener { copyText(activity, "hook_install", rec.copyCommand, "已复制安装命令") }
                }
                errorBox.addView(
                    btnCopy,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        topMargin = (8 * dp).toInt()
                    }
                )
            }
            errorBox.visibility = View.VISIBLE
        }

        var saveBtnRef: MaterialButton? = null
        var renewBtnRef: MaterialButton? = null
        var revokeBtnRef: MaterialButton? = null
        var renewMax24Reached = false

        fun updateSaveButtonState() {
            val isDirty = if (existing == null) {
                true
            } else {
                isExposurePolicyDirty(
                    initialTier = initialTier,
                    currentTier = selectedTier,
                    ttlTouched = ttlTouched,
                    existingExpired = existing.expiresAtMs <= System.currentTimeMillis(),
                    initialSessionLifetime = initialSessionLifetime,
                    currentSessionLifetime = sessionLifetime,
                    initialAllowedRoots = initialAllowedRoots,
                    currentAllowedRoots = allowedRoots,
                    initialAllHostsMode = initialAllHostsMode,
                    currentAllHostsMode = allHostsMode,
                    initialPrincipals = initialPrincipals,
                    currentPrincipals = selectedPrincipals,
                    isSoftCli = isSoftCli,
                    initialSoftCliAcked = initialSoftCliAcked,
                    currentSoftCliAcked = softCliAcked
                )
            }
            val canSave = !opInFlight &&
                isDirty &&
                allowedRoots.isNotEmpty() &&
                (!isSoftCli || softCliAcked) &&
                (allHostsMode || selectedPrincipals.any { it.startsWith("host:") && it.length == 69 })
            saveBtnRef?.let { btn ->
                btn.isEnabled = canSave
                btn.alpha = if (canSave) 1f else 0.45f
            }
            renewBtnRef?.let { btn ->
                val canRenew = !opInFlight && !renewMax24Reached
                btn.isEnabled = canRenew
                btn.alpha = if (canRenew) 1f else 0.5f
            }
            revokeBtnRef?.let { btn ->
                btn.isEnabled = !opInFlight
                btn.alpha = if (!opInFlight) 1f else 0.5f
            }
        }

        // Active status banner + renew +2h (24h cap disabled) + revoke if already exposed
        if (existing != null) {
            val statusBgRes = when {
                existing.unsafeSoftCli -> R.color.fed_red_bg
                existing.tier.equals("controlled_task", ignoreCase = true) -> R.color.fed_amber_bg
                else -> R.color.fed_blue_bg
            }
            val statusBorderRes = when {
                existing.unsafeSoftCli -> R.color.fed_red_border
                existing.tier.equals("controlled_task", ignoreCase = true) -> R.color.fed_amber_border
                else -> R.color.fed_blue_border
            }
            val statusTextRes = when {
                existing.unsafeSoftCli -> R.color.fed_red_text
                existing.tier.equals("controlled_task", ignoreCase = true) -> R.color.fed_amber_text
                else -> R.color.fed_blue_text
            }
            val statusBox = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = FedUiHelper.buildColorBox(activity, statusBgRes, statusBorderRes, 12f)
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            }
            val nowMs = System.currentTimeMillis()
            val remain = FedUiHelper.formatFedExposureRemaining(existing.expiresAtMs, existing.sessionLifetime, nowMs)
            val max24Reached = existing.expiresAtMs - nowMs >= 23.5 * 3600 * 1000L
            renewMax24Reached = max24Reached
            statusBox.addView(TextView(activity).apply {
                text = "已开启跨机接入 · ${FedUiHelper.tierShortLabel(existing.tier)} · $remain"
                textSize = 13.5f
                setTypeface(typeface, Typeface.BOLD)
                fontFeatureSettings = "tnum"
                setTextColor(ContextCompat.getColor(activity, statusTextRes))
            })
            val row = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                setPadding(0, (8 * dp).toInt(), 0, 0)
            }
            val btnRenew = makeActionButton(
                activity,
                if (max24Reached) "已达 24h 上限" else "+2 小时续期",
                outlined = true
            ).apply {
                isEnabled = !max24Reached
                if (max24Reached) alpha = 0.5f
                setOnClickListener {
                    if (opInFlight || max24Reached || !isValid()) return@setOnClickListener
                    opInFlight = true
                    updateSaveButtonState()
                    saveJob = scope.launch {
                        try {
                            val now = System.currentTimeMillis()
                            val nextExpMs = minOf(now + 86_400_000L, maxOf(now, existing.expiresAtMs) + 7_200_000L)
                            val updated = withContext(Dispatchers.IO) {
                                app.api.saveFedExposure(
                                    sessionKey = sessionKey,
                                    tier = existing.tier,
                                    expiresAtMs = nextExpMs,
                                    sessionLifetime = existing.sessionLifetime,
                                    allowedRoots = allowedRoots,
                                    allowedPrincipals = existing.allowedPrincipals,
                                    unsafeSoftCli = existing.unsafeSoftCli,
                                    hostTag = tag
                                )
                            }
                            if (!isValid()) return@launch
                            onChanged(updated)
                            Toast.makeText(activity, "已续期 2 小时（最长 24 小时封顶）", Toast.LENGTH_SHORT).show()
                            sheet.dismiss()
                        } catch (e: CancellationException) {
                            throw e
                        } catch (t: Throwable) {
                            if (!isValid() || t is HostSwitchingException) return@launch
                            val rec = if (t is FedApiException) {
                                FedUiHelper.buildFedRecoveryInfo(t.httpCode, t.errorCode, t.ruleId, t.runState, rawMessage = t.message)
                            } else {
                                FedUiHelper.RecoveryInfo("续期失败", t.message ?: "请稍后重试", "", FedUiHelper.HostStatusTone.AMBER)
                            }
                            showInlineError(rec)
                        } finally {
                            opInFlight = false
                            if (isValid()) updateSaveButtonState()
                        }
                    }
                }
            }
            val btnRevoke = makeActionButton(activity, "立即收回", outlined = true, danger = true).apply {
                setOnClickListener {
                    if (opInFlight || !isValid()) return@setOnClickListener
                    opInFlight = true
                    updateSaveButtonState()
                    saveJob = scope.launch {
                        try {
                            val revokeKey = existing.grantId.ifBlank { sessionKey }
                            withContext(Dispatchers.IO) { app.api.revokeFedExposure(revokeKey, tag) }
                            if (!isValid()) return@launch
                            onChanged(null)
                            Toast.makeText(activity, "已立即收回本会话跨机暴露", Toast.LENGTH_SHORT).show()
                            sheet.dismiss()
                        } catch (e: CancellationException) {
                            throw e
                        } catch (t: Throwable) {
                            if (!isValid() || t is HostSwitchingException) return@launch
                            Toast.makeText(activity, "收回失败：${t.message}", Toast.LENGTH_LONG).show()
                        } finally {
                            opInFlight = false
                            if (isValid()) updateSaveButtonState()
                        }
                    }
                }
            }
            renewBtnRef = btnRenew
            revokeBtnRef = btnRevoke
            row.addView(btnRenew, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            row.addView(
                btnRevoke,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginStart = (8 * dp).toInt()
                }
            )
            statusBox.addView(row)
            body.addView(
                statusBox,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (12 * dp).toInt()
                }
            )
        }

        // Soft CLI warning (codex / pi / astudio)
        if (isSoftCli) {
            val warnCard = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = FedUiHelper.buildColorBox(activity, R.color.fed_red_bg, R.color.fed_red_border, 12f)
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            }
            val wt = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            wt.addView(makeIconView(activity, R.drawable.ic_fed_warn, ContextCompat.getColor(activity, R.color.fed_red_text), 17f))
            wt.addView(TextView(activity).apply {
                text = "无操作前安全拦截 CLI 风险提示（$provider）"
                textSize = 13f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.fed_red_text))
                setPadding((6 * dp).toInt(), 0, 0, 0)
            })
            warnCard.addView(wt)
            warnCard.addView(TextView(activity).apply {
                text = "该 CLI 暂不支持操作前安全拦截：已禁止开启「受控任务执行」，仅可开启「只读查询（软约束）」，请务必确认风险后再开启。"
                textSize = 12f
                setLineSpacing(0f, 1.25f)
                setTextColor(ContextCompat.getColor(activity, R.color.fed_red_text))
                setPadding(0, (5 * dp).toInt(), 0, (6 * dp).toInt())
            })
            warnCard.addView(CheckBox(activity).apply {
                text = "我已了解软护栏风险，同意仅以只读模式暴露本会话"
                textSize = 12.5f
                minHeight = (44 * dp).toInt()
                isChecked = softCliAcked
                setTextColor(ContextCompat.getColor(activity, R.color.fed_red_text))
                setOnCheckedChangeListener { _, checked ->
                    softCliAcked = checked
                    updateSaveButtonState()
                }
            })
            body.addView(
                warnCard,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (12 * dp).toInt()
                }
            )
        }

        // Tier selection (STRICT Phase 1: ONLY read_only & controlled_task)
        body.addView(ThemeHelper.createFieldLabel(activity, "权限档位（严格二档）"))
        val tierCards = mutableListOf<Triple<String, LinearLayout, TextView>>()

        fun updateTierCards() {
            for ((key, card, tvTitle) in tierCards) {
                val sel = key == selectedTier
                val disabled = key == "controlled_task" && isSoftCli
                card.isSelected = sel
                card.alpha = if (disabled) 0.45f else 1f
                card.background = when {
                    sel && key == "controlled_task" -> FedUiHelper.buildColorBox(activity, R.color.fed_amber_bg, R.color.fed_amber_border, 10f)
                    sel -> FedUiHelper.buildColorBox(activity, R.color.fed_blue_bg, R.color.fed_blue_border, 10f)
                    else -> FedUiHelper.buildColorBox(activity, R.color.bg_card, R.color.border_subtle, 10f)
                }
                tvTitle.setTextColor(
                    ContextCompat.getColor(
                        activity,
                        when {
                            sel && key == "controlled_task" -> R.color.fed_amber_text
                            sel -> R.color.fed_blue_text
                            else -> R.color.text_primary
                        }
                    )
                )
            }
        }

        val tierSpecs = listOf(
            Triple("read_only", "只读查询（推荐）", "仅允许读工作区文件与搜索分析；严禁 Shell、写文件与本地 peer 转发。"),
            Triple(
                "controlled_task",
                "受控任务执行",
                if (isSoftCli) "当前 CLI 暂不支持操作前安全拦截，暂不可开启此档位。" else "允许在授权工作区内执行命令与代码修改，仍受操作前安全拦截、防篡改与严格脱敏保护。"
            )
        )
        for ((key, title, desc) in tierSpecs) {
            val disabled = key == "controlled_task" && isSoftCli
            val card = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                isClickable = !disabled
                isFocusable = !disabled
                if (!disabled) {
                    setOnClickListener {
                        selectedTier = key
                        updateTierCards()
                        updateSaveButtonState()
                    }
                }
            }
            val tvTitle = TextView(activity).apply {
                text = title
                textSize = 13.5f
                setTypeface(typeface, Typeface.BOLD)
            }
            card.addView(tvTitle)
            card.addView(TextView(activity).apply {
                text = desc
                textSize = 11.5f
                setLineSpacing(0f, 1.22f)
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setPadding(0, (3 * dp).toInt(), 0, 0)
            })
            tierCards.add(Triple(key, card, tvTitle))
            body.addView(
                card,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (8 * dp).toInt()
                }
            )
        }
        updateTierCards()

        // TTL selector (44dp chips) + session_lifetime switch
        body.addView(ThemeHelper.createFieldLabel(activity, "有效期（到期自动收回）"))
        val ttlRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (2 * dp).toInt(), 0, (6 * dp).toInt())
        }
        val ttlChips = mutableListOf<Pair<TextView, Long>>()
        fun updateTtlChips() {
            for ((tv, sec) in ttlChips) {
                val sel = ttlTouched && sec == selectedTtlSec
                tv.isSelected = sel
                tv.setTextColor(ContextCompat.getColor(activity, if (sel) R.color.fed_blue_text else R.color.text_secondary))
                tv.setTypeface(null, if (sel) Typeface.BOLD else Typeface.NORMAL)
                tv.background = FedUiHelper.buildPillRippleDrawable(
                    activity,
                    ContextCompat.getColor(activity, if (sel) R.color.fed_blue_bg else R.color.bg_input),
                    ContextCompat.getColor(activity, if (sel) R.color.fed_blue_border else R.color.border_subtle),
                    ContextCompat.getColor(activity, R.color.fed_ripple_blue),
                    cornerRadiusDp = 999f
                )
                tv.setPadding((14 * dp).toInt(), (8 * dp).toInt(), (14 * dp).toInt(), (8 * dp).toInt())
            }
        }
        for ((lbl, sec) in listOf("30 分钟" to 1800L, "2 小时" to 7200L, "8 小时" to 28800L, "24 小时" to 86400L)) {
            val tv = TextView(activity).apply {
                text = lbl
                textSize = 12f
                minHeight = (44 * dp).toInt()
                gravity = Gravity.CENTER
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    selectedTtlSec = sec
                    ttlTouched = true
                    updateTtlChips()
                    updateSaveButtonState()
                }
            }
            ttlChips.add(tv to sec)
            ttlRow.addView(
                tv,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginEnd = (6 * dp).toInt()
                }
            )
        }
        updateTtlChips()
        body.addView(HorizontalScrollView(activity).apply {
            isHorizontalScrollBarEnabled = false
            addView(ttlRow)
        })
        if (existing != null) {
            body.addView(TextView(activity).apply {
                text = "不重选时长时，保存将保留原有到期时间。"
                textSize = 11f
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                setPadding((2 * dp).toInt(), 0, (2 * dp).toInt(), (4 * dp).toInt())
            })
        }

        val lifeRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((2 * dp).toInt(), (2 * dp).toInt(), (2 * dp).toInt(), (10 * dp).toInt())
        }
        lifeRow.addView(TextView(activity).apply {
            text = "随终端生命周期自动结束（终端退出或 /clear 时立即撤销）"
            textSize = 12.5f
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
        }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        lifeRow.addView(MaterialSwitch(activity).apply {
            isChecked = sessionLifetime
            setOnCheckedChangeListener { _, checked ->
                sessionLifetime = checked
                updateSaveButtonState()
            }
        })
        body.addView(lifeRow)

        // AllowedRoots display (ellipsize=middle, tap for full path)
        body.addView(ThemeHelper.createFieldLabel(activity, "允许访问的工作区目录"))
        if (allowedRoots.isEmpty()) {
            body.addView(TextView(activity).apply {
                text = "未检测到有效工作目录，服务端将按隐私安全保护策略拒绝开启暴露。"
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.fed_red_text))
                setPadding(0, (2 * dp).toInt(), 0, (10 * dp).toInt())
            })
        } else {
            for (r in allowedRoots) {
                val rootChip = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    minimumHeight = (44 * dp).toInt()
                    background = FedUiHelper.buildColorBox(activity, R.color.bg_input, R.color.border_subtle, 9f)
                    setPadding((10 * dp).toInt(), (7 * dp).toInt(), (10 * dp).toInt(), (7 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        Toast.makeText(activity, r, Toast.LENGTH_LONG).show()
                    }
                }
                rootChip.addView(makeIconView(activity, R.drawable.ic_fed_folder, ContextCompat.getColor(activity, R.color.text_secondary), 15f))
                rootChip.addView(TextView(activity).apply {
                    text = r
                    textSize = 12f
                    typeface = Typeface.MONOSPACE
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.MIDDLE
                    setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                    setPadding((6 * dp).toInt(), 0, 0, 0)
                }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                body.addView(
                    rootChip,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (6 * dp).toInt()
                    }
                )
            }
        }

        // AllowedPrincipals selector (strict canonical host:<64-hex> only, 44dp chips)
        body.addView(ThemeHelper.createFieldLabel(activity, "允许接入的主机范围"))
        val scopeBox = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        val hostPickBox = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            visibility = if (allHostsMode) View.GONE else View.VISIBLE
        }
        val btnAllScope = TextView(activity)
        val btnSelectScope = TextView(activity)

        fun rebuildHostPickList() {
            hostPickBox.removeAllViews()
            if (currentHosts.isEmpty()) {
                hostPickBox.addView(TextView(activity).apply {
                    text = "当前暂无已配对主机，请先在「跨主机协同与互信」完成配对。"
                    textSize = 11.5f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                    setPadding(0, (6 * dp).toInt(), 0, 0)
                })
                return
            }
            for (h in currentHosts) {
                val principalId = FedUiHelper.resolveHostPrincipalId(h)
                val hasCanonical = principalId.isNotEmpty()
                val cb = CheckBox(activity).apply {
                    text = if (hasCanonical) {
                        "@${h.handle}（${h.hostFpShort}）"
                    } else {
                        "@${h.handle}（缺少完整指纹，请刷新主机列表）"
                    }
                    textSize = 12.5f
                    minHeight = (44 * dp).toInt()
                    isEnabled = hasCanonical
                    alpha = if (hasCanonical) 1f else 0.5f
                    isChecked = hasCanonical && selectedPrincipals.contains(principalId)
                    setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                    setOnCheckedChangeListener { _, checked ->
                        if (!hasCanonical) return@setOnCheckedChangeListener
                        if (checked) selectedPrincipals.add(principalId)
                        else selectedPrincipals.remove(principalId)
                        updateSaveButtonState()
                    }
                }
                hostPickBox.addView(cb)
            }
        }

        fun updateScopeTabs() {
            listOf(btnAllScope to true, btnSelectScope to false).forEach { (tv, isAll) ->
                val sel = allHostsMode == isAll
                tv.isSelected = sel
                tv.text = if (isAll) "全部已配对自有主机" else "仅指定主机"
                tv.textSize = 12f
                tv.gravity = Gravity.CENTER
                tv.minHeight = (44 * dp).toInt()
                tv.setTypeface(null, if (sel) Typeface.BOLD else Typeface.NORMAL)
                tv.setTextColor(ContextCompat.getColor(activity, if (sel) R.color.fed_blue_text else R.color.text_secondary))
                tv.background = FedUiHelper.buildPillRippleDrawable(
                    activity,
                    ContextCompat.getColor(activity, if (sel) R.color.fed_blue_bg else R.color.bg_input),
                    ContextCompat.getColor(activity, if (sel) R.color.fed_blue_border else R.color.border_subtle),
                    ContextCompat.getColor(activity, R.color.fed_ripple_blue),
                    cornerRadiusDp = 9f
                )
                tv.setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                tv.isClickable = true
                tv.isFocusable = true
            }
            hostPickBox.visibility = if (allHostsMode) View.GONE else View.VISIBLE
        }

        btnAllScope.setOnClickListener { allHostsMode = true; updateScopeTabs(); updateSaveButtonState() }
        btnSelectScope.setOnClickListener { allHostsMode = false; updateScopeTabs(); updateSaveButtonState() }
        val scopeRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            addView(btnAllScope, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            addView(
                btnSelectScope,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginStart = (8 * dp).toInt()
                }
            )
        }
        scopeBox.addView(scopeRow)
        rebuildHostPickList()
        scopeBox.addView(hostPickBox)
        updateScopeTabs()
        body.addView(
            scopeBox,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (12 * dp).toInt()
            }
        )

        // Strict non-downgradeable privacy lock bar (R5)
        val lockBar = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (44 * dp).toInt()
            background = FedUiHelper.buildColorBox(activity, R.color.fed_green_bg, R.color.fed_green_border, 10f)
            setPadding((10 * dp).toInt(), (9 * dp).toInt(), (10 * dp).toInt(), (9 * dp).toInt())
            isClickable = true
            isFocusable = true
            setOnClickListener {
                Toast.makeText(
                    activity,
                    "出站脱敏网关固定为严格模式（不可降级），四层隐私安全保护自动阻断私钥/凭据并脱敏本机路径与内网地址。",
                    Toast.LENGTH_LONG
                ).show()
            }
        }
        lockBar.addView(makeIconView(activity, R.drawable.ic_fed_lock, ContextCompat.getColor(activity, R.color.fed_green_text), 16f))
        lockBar.addView(TextView(activity).apply {
            text = "出站脱敏策略：严格模式（固定启用 · 不可降级）"
            textSize = 12f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.fed_green_text))
            setPadding((7 * dp).toInt(), 0, 0, 0)
        })
        body.addView(
            lockBar,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (12 * dp).toInt()
            }
        )

        lateinit var btnSave: MaterialButton

        fun executeSave() {
            if (opInFlight || !isValid()) return
            opInFlight = true
            updateSaveButtonState()
            errorBox.visibility = View.GONE
            val principals = if (allHostsMode) {
                emptyList()
            } else {
                selectedPrincipals.filter { it.startsWith("host:") && it.length == 69 }
            }
            val nowMs = System.currentTimeMillis()
            val expiresAtMs = if (existing != null && !ttlTouched && existing.expiresAtMs > nowMs) {
                existing.expiresAtMs
            } else {
                nowMs + selectedTtlSec * 1000L
            }
            saveJob = scope.launch {
                try {
                    val saved = withContext(Dispatchers.IO) {
                        app.api.saveFedExposure(
                            sessionKey = sessionKey,
                            tier = selectedTier,
                            expiresAtMs = expiresAtMs,
                            sessionLifetime = sessionLifetime,
                            allowedRoots = allowedRoots,
                            allowedPrincipals = principals,
                            unsafeSoftCli = isSoftCli && softCliAcked,
                            hostTag = tag
                        )
                    }
                    if (!isValid()) return@launch
                    onChanged(saved)
                    Toast.makeText(activity, "跨机接入策略已生效", Toast.LENGTH_SHORT).show()
                    sheet.dismiss()
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (!isValid() || t is HostSwitchingException) return@launch
                    val rec = if (t is FedApiException) {
                        FedUiHelper.buildFedRecoveryInfo(t.httpCode, t.errorCode, t.ruleId, t.runState, rawMessage = t.message)
                    } else {
                        FedUiHelper.RecoveryInfo("保存失败", t.message ?: "请稍后重试", "", FedUiHelper.HostStatusTone.AMBER)
                    }
                    showInlineError(rec)
                } finally {
                    opInFlight = false
                    if (isValid()) updateSaveButtonState()
                }
            }
        }

        btnSave = makeActionButton(
            activity,
            if (existing != null) "更新暴露策略" else "开启跨机接入",
            danger = isSoftCli
        ).apply {
            setOnClickListener {
                if (opInFlight) return@setOnClickListener
                if (allowedRoots.isEmpty()) {
                    Toast.makeText(activity, "工作目录为空，无法开启暴露", Toast.LENGTH_SHORT).show()
                    return@setOnClickListener
                }
                if (!allHostsMode && selectedPrincipals.none { it.startsWith("host:") && it.length == 69 }) {
                    Toast.makeText(activity, "请至少勾选一台含完整指纹的已配对主机", Toast.LENGTH_SHORT).show()
                    return@setOnClickListener
                }
                if (isSoftCli) {
                    if (!softCliAcked) {
                        Toast.makeText(activity, "请先勾选确认无操作前安全拦截风险提示", Toast.LENGTH_SHORT).show()
                        return@setOnClickListener
                    }
                    val (sSheet, sRoot) = ThemeHelper.createStyledSheet(activity)
                    sRoot.addView(
                        ThemeHelper.createSheetHeader(
                            activity,
                            "二次确认：以软护栏暴露 $provider 会话？",
                            "该 CLI 缺乏操作前安全拦截，仅靠系统提示词约束与出站脱敏保护。建议仅在可信自有主机与短期只读排障时开启。"
                        )
                    )
                    val btnSoftConfirm = makeActionButton(activity, "确认开启（软护栏）", danger = true).apply {
                        setOnClickListener {
                            sSheet.dismiss()
                            executeSave()
                        }
                    }
                    val btnSoftCancel = makeActionButton(activity, "取消", outlined = true).apply {
                        setOnClickListener { sSheet.dismiss() }
                    }
                    sRoot.addView(makeHorizontalButtonBar(activity, btnSoftCancel, btnSoftConfirm))
                    attachOverlayLifecycleAndShow(activity, sSheet, sRoot)
                } else {
                    executeSave()
                }
            }
        }
        saveBtnRef = btnSave

        if (onOpenAudit != null) {
            body.addView(
                makeActionButton(activity, "查看跨机审计日志", outlined = true).apply {
                    setOnClickListener {
                        onOpenAudit()
                    }
                },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (4 * dp).toInt()
                }
            )
        }

        val maxH = (activity.resources.displayMetrics.heightPixels * 0.64f).toInt()
        val scroll = MaxHeightScrollView(activity, maxH).apply {
            isVerticalScrollBarEnabled = false
            addView(body)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // Pinned bottom action bar outside ScrollView (315 P1-N6)
        root.addView(
            View(activity).apply {
                setBackgroundColor(ContextCompat.getColor(activity, R.color.border_subtle))
            },
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (1 * dp).toInt().coerceAtLeast(1)).apply {
                topMargin = (8 * dp).toInt()
            }
        )
        val btnFooterCancel = makeActionButton(activity, "取消", outlined = true).apply {
            setOnClickListener {
                if (GlobalMoreSheetHelper.canGoBack(activity)) {
                    GlobalMoreSheetHelper.navigateBack(activity)
                } else {
                    GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
                }
            }
        }
        root.addView(makeHorizontalButtonBar(activity, btnFooterCancel, btnSave, rightWeight = 1.5f, topMarginDp = 10f))
        updateSaveButtonState()

        ThemeHelper.applyBottomSheetInsets(root, (18 * dp).toInt(), scroll, 220f)
        attachPageLifecycleAndShow(
            activity = activity,
            sheet = sheet,
            root = root,
            routeKey = "fed_exposure",
            reopenSelf = {
                showFedExposureSheet(
                    activity = activity,
                    scope = scope,
                    sessionKey = sessionKey,
                    displayTitle = displayTitle,
                    provider = provider,
                    cwd = cwd,
                    existing = existing,
                    pairedHosts = currentHosts,
                    onChanged = onChanged,
                    onOpenAudit = onOpenAudit
                )
            }
        ) {
            saveJob?.cancel()
            hostsLoadJob?.cancel()
        }

        // P2: If pairedHosts cache was empty or lacked canonical principal_id, refresh once silently.
        if (currentHosts.isEmpty() || currentHosts.any { FedUiHelper.resolveHostPrincipalId(it).isEmpty() }) {
            hostsLoadJob = scope.launch {
                try {
                    val fetched = withContext(Dispatchers.IO) { app.api.getFedHosts(tag) }
                    if (!isValid()) return@launch
                    FedUiHelper.putCachedHosts(hostId, fetched)
                    currentHosts = fetched.hosts
                    rebuildHostPickList()
                    updateSaveButtonState()
                } catch (_: Throwable) {
                    // Best-effort refresh
                }
            }
        }
    }

    // =========================================================================
    // 3. Force Takeover Confirmation Sheet (R2 active_fed_turn)
    // =========================================================================

    fun showFedForceTakeoverConfirm(
        activity: Activity,
        scope: CoroutineScope,
        wtPid: Long,
        turn: FedActiveTurnSummary,
        onDone: () -> Unit
    ) {
        if (activity.isFinishing || activity.isDestroyed || wtPid <= 0L) return
        val app = AgyChatApp.instance
        val hostId = app.getActiveHostId()
        val hostEpoch = app.currentHostEpoch()
        val tag = HostTag(hostId, hostEpoch)
        val dp = activity.resources.displayMetrics.density
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)

        fun isValid(): Boolean =
            !activity.isFinishing && !activity.isDestroyed && sheet.isShowing &&
                app.getActiveHostId() == hostId && app.currentHostEpoch() == hostEpoch

        root.addView(
            ThemeHelper.createSheetHeader(
                activity,
                "强制终止并接管当前会话？",
                "将向终端发送 Ctrl-C 中断来自 @${turn.fromHostHandle.ifBlank { "peer" }} 的受控回合（${turn.reqId}），并立即清除跨机护栏归还本地完全控制权。"
            )
        )
        var job: Job? = null
        var inFlight = false
        val btnConfirm = makeActionButton(activity, "强制终止并接管", danger = true).apply {
            setOnClickListener {
                if (inFlight || !isValid()) return@setOnClickListener
                inFlight = true
                isEnabled = false
                job = scope.launch {
                    try {
                        withContext(Dispatchers.IO) { app.api.forceTakeoverFedTurn(wtPid, tag) }
                        if (!isValid()) return@launch
                        sheet.dismiss()
                        Toast.makeText(activity, "已强制终止跨机回合并接管控制权", Toast.LENGTH_SHORT).show()
                        onDone()
                    } catch (e: CancellationException) {
                        throw e
                    } catch (t: Throwable) {
                        if (!isValid() || t is HostSwitchingException) return@launch
                        isEnabled = true
                        Toast.makeText(activity, "接管失败：${t.message}", Toast.LENGTH_LONG).show()
                    } finally {
                        inFlight = false
                    }
                }
            }
        }
        val btnCancelTakeover = makeActionButton(activity, "取消", outlined = true).apply {
            setOnClickListener { sheet.dismiss() }
        }
        root.addView(makeHorizontalButtonBar(activity, btnCancelTakeover, btnConfirm))
        attachOverlayLifecycleAndShow(activity, sheet, root) { job?.cancel() }
    }

    internal fun isExposurePolicyDirty(
        initialTier: String,
        currentTier: String,
        ttlTouched: Boolean,
        existingExpired: Boolean,
        initialSessionLifetime: Boolean,
        currentSessionLifetime: Boolean,
        initialAllowedRoots: List<String>,
        currentAllowedRoots: List<String>,
        initialAllHostsMode: Boolean,
        currentAllHostsMode: Boolean,
        initialPrincipals: Set<String>,
        currentPrincipals: Set<String>,
        isSoftCli: Boolean,
        initialSoftCliAcked: Boolean,
        currentSoftCliAcked: Boolean
    ): Boolean {
        if (currentTier != initialTier) return true
        if (ttlTouched || existingExpired) return true
        if (currentSessionLifetime != initialSessionLifetime) return true
        if (currentAllowedRoots != initialAllowedRoots) return true
        if (currentAllHostsMode != initialAllHostsMode) return true
        if (!currentAllHostsMode) {
            val canonicalCurrent = currentPrincipals
                .asSequence()
                .map { it.trim().lowercase(Locale.ROOT) }
                .filter { it.startsWith("host:") && it.length == 69 }
                .toSet()
            val canonicalInitial = initialPrincipals
                .asSequence()
                .map { it.trim().lowercase(Locale.ROOT) }
                .filter { it.startsWith("host:") && it.length == 69 }
                .toSet()
            if (canonicalCurrent != canonicalInitial) return true
        }
        if (isSoftCli && currentSoftCliAcked != initialSoftCliAcked) return true
        return false
    }

    // =========================================================================
    // Wave 3 W3-D: Federation M3.5 One-Shot Approval Ticket Sheet
    // =========================================================================

    fun showFedApprovalsSheet(
        activity: Activity,
        scope: CoroutineScope,
        filterWtPid: Long = 0L,
        onDecided: (() -> Unit)? = null
    ) {
        if (activity.isFinishing || activity.isDestroyed) return
        val app = AgyChatApp.instance
        val activeHost = app.getActiveHost() ?: return
        val reqTag = HostTag(activeHost.id, app.currentHostEpoch())
        val dp = activity.resources.displayMetrics.density
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)

        var closed = false
        var loadJob: Job? = null
        var countdownJob: Job? = null
        val inFlightIds = HashSet<String>()
        val activeDecideJobs = HashMap<String, Job>()
        data class ApprovalCountdownRow(
            val approvalId: String,
            val expiresAtMs: Long,
            val tvCountdown: TextView,
            val btnDeny: View,
            val btnApprove: View
        )
        val countdownRows = ArrayList<ApprovalCountdownRow>()

        val showBack = GlobalMoreSheetHelper.willHaveBackParent(activity, "fed_approvals")
        root.addView(
            ThemeHelper.createSheetHeader(
                context = activity,
                title = "跨机命令审批票据",
                subtitle = "受控任务非白名单命令须经确认后签发 120 秒一次性安全凭证",
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(activity) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
            )
        )

        val listBox = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        listBox.addView(TextView(activity).apply {
            text = "正在加载待审批票据…"
            textSize = 13f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            setPadding((4 * dp).toInt(), (10 * dp).toInt(), (4 * dp).toInt(), (10 * dp).toInt())
        })
        val scroll = MaxHeightScrollView(activity, (activity.resources.displayMetrics.heightPixels * 0.62f).toInt()).apply {
            isVerticalScrollBarEnabled = true
            addView(listBox)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        fun isAlive(): Boolean =
            !closed && !activity.isFinishing && !activity.isDestroyed &&
                app.currentHostEpoch() == reqTag.epoch && app.getActiveHostId() == reqTag.hostId

        lateinit var loadApprovals: () -> Unit

        fun submitDecision(item: Wave3AndroidLogic.FedPendingApprovalItem, decision: String, statusTv: TextView, btnDeny: View, btnApprove: View) {
            if (!inFlightIds.add(item.approvalId)) return
            btnDeny.isEnabled = false
            btnApprove.isEnabled = false
            btnDeny.alpha = 0.55f
            btnApprove.alpha = 0.55f
            statusTv.visibility = View.VISIBLE
            statusTv.text = if (decision == "approve") "正在签发一次性票据…" else "正在拒绝该请求…"
            val job = scope.launch {
                try {
                    val res = withContext(Dispatchers.IO) {
                        app.api.decideFedApproval(item.approvalId, decision, item.actionHash, reqTag)
                    }
                    if (!isAlive()) return@launch
                    if (res.ok) {
                        statusTv.setTextColor(ContextCompat.getColor(activity, R.color.status_green_text))
                        statusTv.text = if (decision == "approve") {
                            "已签发一次性票据（${res.ticketTtlSec}s 有效），等待远端重试完全一致命令"
                        } else {
                            "已拒绝该跨机命令执行"
                        }
                        onDecided?.invoke()
                        loadApprovals()
                    } else {
                        btnDeny.isEnabled = true
                        btnApprove.isEnabled = true
                        btnDeny.alpha = 1f
                        btnApprove.alpha = 1f
                        val friendly = if (res.httpCode == 403 && res.code == "forbidden_loopback_token") {
                            "安全策略禁止普通本地令牌自审批，请通过手机双向加密通道批复"
                        } else {
                            "操作失败：${res.message.ifBlank { res.code }}"
                        }
                        statusTv.setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                        statusTv.text = friendly
                    }
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (isAlive() && t !is HostSwitchingException) {
                        btnDeny.isEnabled = true
                        btnApprove.isEnabled = true
                        btnDeny.alpha = 1f
                        btnApprove.alpha = 1f
                        statusTv.setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                        statusTv.text = "请求异常：${t.message}"
                    }
                } finally {
                    inFlightIds.remove(item.approvalId)
                    activeDecideJobs.remove(item.approvalId)
                }
            }
            activeDecideJobs[item.approvalId] = job
        }

        loadApprovals = {
            loadJob?.cancel()
            countdownJob?.cancel()
            countdownJob = null
            loadJob = scope.launch {
                try {
                    val raw = withContext(Dispatchers.IO) { app.api.fetchFedApprovals(reqTag) }
                    if (!isAlive()) return@launch
                    val filtered = if (filterWtPid > 0L) raw.filter { it.wtPid == filterWtPid } else raw
                    val items = if (filtered.isNotEmpty()) filtered else raw
                    listBox.removeAllViews()
                    countdownRows.clear()
                    if (items.isEmpty()) {
                        listBox.addView(TextView(activity).apply {
                            text = "当前没有待审批的跨机命令票据。"
                            textSize = 13f
                            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                            setPadding((6 * dp).toInt(), (14 * dp).toInt(), (6 * dp).toInt(), (14 * dp).toInt())
                        })
                        return@launch
                    }
                    val nowMs = System.currentTimeMillis()
                    for (item in items) {
                        val card = LinearLayout(activity).apply {
                            orientation = LinearLayout.VERTICAL
                            background = FedUiHelper.buildColorBox(activity, R.color.bg_card, R.color.fed_amber_border, 12f)
                            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt())
                        }
                        val metaRow = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.CENTER_VERTICAL
                        }
                        val fromLabel = item.fromHostHandle.ifBlank { "远端主机" }
                        metaRow.addView(TextView(activity).apply {
                            text = "@$fromLabel · ${item.reqId.ifBlank { item.approvalId }}"
                            textSize = 12.5f
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(ContextCompat.getColor(activity, R.color.fed_amber_text))
                            maxLines = 1
                            ellipsize = TextUtils.TruncateAt.END
                        }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                        val cd = Wave3AndroidLogic.formatApprovalCountdown(item.expiresAtMs, nowMs)
                        val tvCd = TextView(activity).apply {
                            text = cd
                            textSize = 11.5f
                            fontFeatureSettings = "tnum"
                            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                            visibility = if (cd.isNotEmpty()) View.VISIBLE else View.GONE
                        }
                        metaRow.addView(tvCd)
                        card.addView(metaRow)

                        var cmdExpanded = false
                        val cmdTv = TextView(activity).apply {
                            text = item.commandPreview.ifBlank { "(无命令预览)" }
                            textSize = 12.5f
                            typeface = Typeface.MONOSPACE
                            maxLines = 4
                            ellipsize = TextUtils.TruncateAt.END
                            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                            background = FedUiHelper.buildColorBox(activity, R.color.bg_input, R.color.border_subtle, 8f)
                            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                            setOnClickListener {
                                cmdExpanded = !cmdExpanded
                                maxLines = if (cmdExpanded) 30 else 4
                            }
                        }
                        card.addView(cmdTv, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            topMargin = (6 * dp).toInt()
                            bottomMargin = (6 * dp).toInt()
                        })
                        card.addView(TextView(activity).apply {
                            text = "操作指纹：${Wave3AndroidLogic.formatShortFingerprint(item.actionHash)} · PID ${item.wtPid}"
                            textSize = 11f
                            typeface = Typeface.MONOSPACE
                            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                        })

                        val statusTv = TextView(activity).apply {
                            textSize = 12f
                            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                            setPadding(0, (6 * dp).toInt(), 0, 0)
                            visibility = View.GONE
                        }
                        card.addView(statusTv)

                        val btnDeny = makeActionButton(activity, "拒绝", outlined = false, danger = true).apply {
                            backgroundTintList = android.content.res.ColorStateList.valueOf(Color.parseColor("#B91C1C"))
                            setTextColor(Color.WHITE)
                        }
                        val btnApprove = makeActionButton(activity, "批准此单次执行", outlined = false).apply {
                            backgroundTintList = android.content.res.ColorStateList.valueOf(Color.parseColor("#047857"))
                            setTextColor(Color.WHITE)
                        }
                        btnDeny.setOnClickListener { submitDecision(item, "deny", statusTv, btnDeny, btnApprove) }
                        btnApprove.setOnClickListener { submitDecision(item, "approve", statusTv, btnDeny, btnApprove) }

                        val expiredNow = item.expiresAtMs > 0L && item.expiresAtMs <= nowMs
                        val busyNow = item.approvalId in inFlightIds
                        if (expiredNow || busyNow) {
                            btnDeny.isEnabled = false
                            btnApprove.isEnabled = false
                            btnDeny.alpha = 0.5f
                            btnApprove.alpha = 0.5f
                        }
                        if (item.expiresAtMs > 0L) {
                            countdownRows.add(ApprovalCountdownRow(item.approvalId, item.expiresAtMs, tvCd, btnDeny, btnApprove))
                        }

                        card.addView(makeHorizontalButtonBar(activity, btnDeny, btnApprove, rightWeight = 1.4f, topMarginDp = 10f))
                        listBox.addView(card, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            bottomMargin = (10 * dp).toInt()
                        })
                    }
                    if (countdownRows.isNotEmpty()) {
                        countdownJob = scope.launch {
                            while (isAlive()) {
                                val tNow = System.currentTimeMillis()
                                var anyPending = false
                                for (row in countdownRows) {
                                    val txt = Wave3AndroidLogic.formatApprovalCountdown(row.expiresAtMs, tNow)
                                    row.tvCountdown.text = txt
                                    row.tvCountdown.visibility = if (txt.isNotEmpty()) View.VISIBLE else View.GONE
                                    if (row.expiresAtMs <= tNow) {
                                        row.btnDeny.isEnabled = false
                                        row.btnApprove.isEnabled = false
                                        row.btnDeny.alpha = 0.5f
                                        row.btnApprove.alpha = 0.5f
                                    } else {
                                        anyPending = true
                                    }
                                }
                                if (!anyPending) break
                                kotlinx.coroutines.delay(1_000L)
                            }
                        }
                    }
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (isAlive() && t !is HostSwitchingException) {
                        listBox.removeAllViews()
                        listBox.addView(TextView(activity).apply {
                            text = "加载待审批票据失败：${t.message}"
                            textSize = 12.5f
                            setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                        })
                    }
                }
            }
        }

        attachPageLifecycleAndShow(
            activity = activity,
            sheet = sheet,
            root = root,
            routeKey = "fed_approvals",
            reopenSelf = { showFedApprovalsSheet(activity, scope, filterWtPid, onDecided) }
        ) {
            closed = true
            loadJob?.cancel()
            countdownJob?.cancel()
            activeDecideJobs.values.forEach { it.cancel() }
            activeDecideJobs.clear()
            inFlightIds.clear()
        }
        loadApprovals()
    }

    // =========================================================================
    // Wave 3 W3-D: Phone mTLS Dual-Fingerprint One-Tap Bridge Pairing
    // =========================================================================

    fun showMobileBridgePairSheet(
        activity: Activity,
        scope: CoroutineScope,
        onPaired: () -> Unit
    ) {
        if (activity.isFinishing || activity.isDestroyed) return
        val app = AgyChatApp.instance
        val eligible = Wave3AndroidLogic.eligibleMobileBridgeHosts(app.listHosts())
        if (eligible.size < 2) {
            Toast.makeText(activity, "需要至少 2 台已绑定的公网中转电脑才可使用一键互配", Toast.LENGTH_LONG).show()
            return
        }
        val activeHostId = app.getActiveHostId()
        var hostA: HostProfile = eligible.firstOrNull { it.id == activeHostId } ?: eligible[0]
        var hostB: HostProfile = eligible.firstOrNull { it.id != hostA.id } ?: eligible[1]

        val dp = activity.resources.displayMetrics.density
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)

        var closed = false
        var opJob: Job? = null

        val showBack = GlobalMoreSheetHelper.willHaveBackParent(activity, "fed_bridge_pair")
        root.addView(
            ThemeHelper.createSheetHeader(
                context = activity,
                title = "手机一键互配两台电脑",
                subtitle = "手机作为双向加密离线见证人，交叉核验双方真实指纹并完成互信",
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(activity) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
            )
        )

        val stageHost = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        val scroll = MaxHeightScrollView(activity, (activity.resources.displayMetrics.heightPixels * 0.65f).toInt()).apply {
            isVerticalScrollBarEnabled = true
            addView(stageHost)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        lateinit var renderStep1: () -> Unit
        lateinit var renderStep2Confirm: (Wave3AndroidLogic.MobileBridgeInviteResult, String) -> Unit

        fun renderStep1Impl() {
            stageHost.removeAllViews()
            stageHost.addView(ThemeHelper.createFieldLabel(activity, "主机 A（接受方 · 发起连接）"))
            val tvHostA = TextView(activity).apply {
                text = "${hostA.name}  (指纹 ${Wave3AndroidLogic.formatShortFingerprint(hostA.relayPcFp)}) ▾"
                textSize = 13.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                background = FedUiHelper.buildColorBox(activity, R.color.bg_card, R.color.border_subtle, 10f)
                minHeight = (48 * dp).toInt()
                gravity = Gravity.CENTER_VERTICAL
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    val pickerSheet = ThemeHelper.showActionSheet(
                        context = activity,
                        title = "选择主机 A",
                        options = eligible.map { candidate ->
                            ThemeHelper.SheetAction(
                                title = candidate.name,
                                subtitle = "指纹 ${Wave3AndroidLogic.formatShortFingerprint(candidate.relayPcFp)}"
                            ) {
                                hostA = candidate
                                if (hostB.id == hostA.id) {
                                    hostB = eligible.first { it.id != hostA.id }
                                }
                                renderStep1()
                            }
                        }
                    )
                    GlobalMoreSheetHelper.showOverlaySheet(activity, pickerSheet)
                }
            }
            stageHost.addView(tvHostA, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            })

            stageHost.addView(ThemeHelper.createFieldLabel(activity, "主机 B（被配对目标 · 生成定向邀请）"))
            val otherCandidates = eligible.filter { it.id != hostA.id }
            val tvHostB = TextView(activity).apply {
                text = "${hostB.name}  (指纹 ${Wave3AndroidLogic.formatShortFingerprint(hostB.relayPcFp)}) ▾"
                textSize = 13.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                background = FedUiHelper.buildColorBox(activity, R.color.bg_card, R.color.border_subtle, 10f)
                minHeight = (48 * dp).toInt()
                gravity = Gravity.CENTER_VERTICAL
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    val pickerSheet = ThemeHelper.showActionSheet(
                        context = activity,
                        title = "选择目标主机 B",
                        options = otherCandidates.map { candidate ->
                            ThemeHelper.SheetAction(
                                title = candidate.name,
                                subtitle = "指纹 ${Wave3AndroidLogic.formatShortFingerprint(candidate.relayPcFp)}"
                            ) {
                                hostB = candidate
                                renderStep1()
                            }
                        }
                    )
                    GlobalMoreSheetHelper.showOverlaySheet(activity, pickerSheet)
                }
            }
            stageHost.addView(tvHostB, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            })

            stageHost.addView(ThemeHelper.createFieldLabel(activity, "主机 B 的跨机短名（handle，用于 @handle/alias）"))
            val etHandle = ThemeHelper.createStyledEditText(
                activity,
                "例如 dev-pc 或 mac-mini",
                Wave3AndroidLogic.sanitizeHostHandleSuggestion(hostB.name, hostB.relayNodeId)
            )
            stageHost.addView(etHandle, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (8 * dp).toInt()
            })

            val tvErr = TextView(activity).apply {
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                visibility = View.GONE
            }
            stageHost.addView(tvErr)

            val btnCancel = makeActionButton(activity, "取消", outlined = true).apply {
                setOnClickListener {
                    if (GlobalMoreSheetHelper.canGoBack(activity)) {
                        GlobalMoreSheetHelper.navigateBack(activity)
                    } else {
                        GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
                    }
                }
            }
            val btnStep1 = makeActionButton(activity, "下一步：核对双指纹").apply {
                backgroundTintList = android.content.res.ColorStateList.valueOf(Color.parseColor("#2563EB"))
                setTextColor(Color.WHITE)
            }
            btnStep1.setOnClickListener {
                val handle = etHandle.text?.toString().orEmpty().trim().lowercase(Locale.ROOT)
                if (handle.length < 2 || !Regex("^[a-z0-9][a-z0-9_-]{1,23}$").matches(handle)) {
                    tvErr.text = "短名须为 2~24 位小写字母、数字、- 或 _"
                    tvErr.visibility = View.VISIBLE
                    return@setOnClickListener
                }
                if (hostA.relayUrl.trim() != hostB.relayUrl.trim()) {
                    tvErr.text = "两台电脑的中转网关不一致，无法通过手机桥接互配"
                    tvErr.visibility = View.VISIBLE
                    return@setOnClickListener
                }
                tvErr.visibility = View.GONE
                btnStep1.isEnabled = false
                btnStep1.text = "正在请求主机 B 定向邀请…"
                val stateDir = app.getRelayStateDir().absolutePath
                val tokenB = HostStore.resolveEffectiveRelayToken(hostB, stateDir)
                if (tokenB.isBlank()) {
                    btnStep1.isEnabled = true
                    btnStep1.text = "下一步：核对双指纹"
                    tvErr.text = "未找到主机 B（${hostB.name}）的有效中转凭据"
                    tvErr.visibility = View.VISIBLE
                    return@setOnClickListener
                }
                val inviteBody = JSONObject().apply {
                    put("expected_peer_node_id", hostA.relayNodeId)
                    put("expected_peer_fp", hostA.relayPcFp)
                    put("peer_label", hostA.name)
                }.toString()
                val activeEpoch = app.currentHostEpoch()
                opJob?.cancel()
                opJob = scope.launch {
                    val res = withContext(Dispatchers.IO) {
                        TsnetBridge.webPCRequest(
                            stateDir = stateDir,
                            relayUrl = hostB.relayUrl,
                            nodeId = hostB.relayNodeId,
                            pcFp = hostB.relayPcFp,
                            relayToken = tokenB,
                            method = "POST",
                            path = "/api/fed/pair/mobile-invite",
                            bodyJson = inviteBody,
                            activeEpoch = activeEpoch
                        )
                    }
                    if (closed || activity.isFinishing || activity.isDestroyed) return@launch
                    val bodyObj = runCatching { JSONObject(res.body) }.getOrNull()
                    val pairUri = bodyObj?.optString("pair_uri", "").orEmpty().trim()
                    val returnedHostFp = bodyObj?.optString("host_fp", "").orEmpty().trim()
                    val pinnedB = hostB.relayPcFp.trim()
                    val hostNodeId = bodyObj?.optString("host_node_id", "").orEmpty().trim().ifBlank { hostB.relayNodeId }
                    val expMs = bodyObj?.optLong("expires_at_ms", 0L) ?: 0L
                    // SECURITY (Fail-Closed): Host B MUST return a non-empty host_fp matching the locally pinned
                    // fingerprint using constant-time comparison; never silently fall back to local hostB.relayPcFp.
                    val fpValid = returnedHostFp.isNotBlank() &&
                        pinnedB.isNotBlank() &&
                        java.security.MessageDigest.isEqual(
                            returnedHostFp.lowercase(java.util.Locale.US).toByteArray(Charsets.UTF_8),
                            pinnedB.lowercase(java.util.Locale.US).toByteArray(Charsets.UTF_8)
                        )
                    if (!res.ok || pairUri.isBlank()) {
                        val errDetail = bodyObj?.optString("message", "").orEmpty()
                            .ifBlank { bodyObj?.optString("error", "").orEmpty() }
                            .ifBlank { res.error }
                            .ifBlank { res.code }
                            .ifBlank { "HTTP ${res.status}" }
                        btnStep1.isEnabled = true
                        btnStep1.text = "下一步：核对双指纹"
                        tvErr.text = "主机 B 邀请失败：$errDetail"
                        tvErr.visibility = View.VISIBLE
                    } else if (!fpValid) {
                        btnStep1.isEnabled = true
                        btnStep1.text = "下一步：核对双指纹"
                        tvErr.text = if (returnedHostFp.isBlank()) {
                            "安全拒绝：主机 B 未返回有效公钥指纹，已中止互配。"
                        } else {
                            "安全拒绝：主机 B 返回的公钥指纹与本机已钉扎指纹不一致，已中止互配。"
                        }
                        tvErr.visibility = View.VISIBLE
                    } else {
                        renderStep2Confirm(
                            Wave3AndroidLogic.MobileBridgeInviteResult(
                                ok = true,
                                pairUri = pairUri,
                                hostNodeId = hostNodeId,
                                hostFp = returnedHostFp,
                                expiresAtMs = expMs
                            ),
                            handle
                        )
                    }
                }
            }
            stageHost.addView(makeHorizontalButtonBar(activity, btnCancel, btnStep1, rightWeight = 1.4f, topMarginDp = 12f))
        }

        renderStep2Confirm = { invite, targetHandle ->
            stageHost.removeAllViews()
            val fpBox = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                background = FedUiHelper.buildColorBox(activity, R.color.bg_card, R.color.fed_blue_border, 12f)
                setPadding((12 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt())
            }
            fun makeHostFpCol(roleTitle: String, name: String, fp: String): LinearLayout = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                gravity = Gravity.CENTER_HORIZONTAL
                addView(TextView(activity).apply {
                    text = roleTitle
                    textSize = 11f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                })
                addView(TextView(activity).apply {
                    text = name
                    textSize = 13.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                    setPadding(0, (3 * dp).toInt(), 0, (4 * dp).toInt())
                })
                addView(TextView(activity).apply {
                    text = Wave3AndroidLogic.formatShortFingerprint(fp)
                    textSize = 14f
                    typeface = Typeface.MONOSPACE
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(activity, R.color.fed_blue_text))
                    background = FedUiHelper.buildColorBox(activity, R.color.fed_blue_bg, Color.TRANSPARENT, 6f)
                    setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
                })
            }
            fpBox.addView(makeHostFpCol("主机 A", hostA.name, hostA.relayPcFp), LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            fpBox.addView(
                makeIconView(activity, R.drawable.ic_fed_bridge, ContextCompat.getColor(activity, R.color.fed_blue_text), 20f),
                LinearLayout.LayoutParams((20 * dp).toInt(), (20 * dp).toInt()).apply {
                    marginStart = (6 * dp).toInt()
                    marginEnd = (6 * dp).toInt()
                }
            )
            fpBox.addView(makeHostFpCol("主机 B (@$targetHandle)", hostB.name, invite.hostFp), LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            stageHost.addView(fpBox, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            })

            stageHost.addView(TextView(activity).apply {
                text = "请核对以上两台电脑的名称与 8 位公钥指纹。点击确认后，主机 A 将通过加密通道直连主机 B 完成互信配置（邀请 180 秒有效）。"
                textSize = 12f
                setLineSpacing(0f, 1.3f)
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            })

            val tvErr2 = TextView(activity).apply {
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                setPadding(0, (6 * dp).toInt(), 0, 0)
                visibility = View.GONE
            }
            stageHost.addView(tvErr2)

            val btnBack = makeActionButton(activity, "返回重选", outlined = true).apply {
                setOnClickListener { renderStep1() }
            }
            val btnConfirm = makeActionButton(activity, "核对指纹并建立互信").apply {
                backgroundTintList = android.content.res.ColorStateList.valueOf(Color.parseColor("#2563EB"))
                setTextColor(Color.WHITE)
            }
            btnConfirm.setOnClickListener {
                val stateDir = app.getRelayStateDir().absolutePath
                val tokenA = HostStore.resolveEffectiveRelayToken(hostA, stateDir)
                if (tokenA.isBlank()) {
                    tvErr2.text = "未找到主机 A（${hostA.name}）的有效中转凭据"
                    tvErr2.visibility = View.VISIBLE
                    return@setOnClickListener
                }
                tvErr2.visibility = View.GONE
                btnBack.isEnabled = false
                btnConfirm.isEnabled = false
                btnConfirm.text = "正在建立双向互信…"
                val acceptBody = JSONObject().apply {
                    put("pair_uri", invite.pairUri)
                    put("expected_target_fp", invite.hostFp)
                    put("target_handle", targetHandle)
                }.toString()
                val activeEpoch = app.currentHostEpoch()
                opJob?.cancel()
                opJob = scope.launch {
                    val res = withContext(Dispatchers.IO) {
                        TsnetBridge.webPCRequest(
                            stateDir = stateDir,
                            relayUrl = hostA.relayUrl,
                            nodeId = hostA.relayNodeId,
                            pcFp = hostA.relayPcFp,
                            relayToken = tokenA,
                            method = "POST",
                            path = "/api/fed/pair/mobile-accept",
                            bodyJson = acceptBody,
                            activeEpoch = activeEpoch
                        )
                    }
                    if (closed || activity.isFinishing || activity.isDestroyed) return@launch
                    if (!res.ok) {
                        val acceptObj = runCatching { JSONObject(res.body) }.getOrNull()
                        val errDetail = acceptObj?.optString("message", "").orEmpty()
                            .ifBlank { acceptObj?.optString("error", "").orEmpty() }
                            .ifBlank { res.error }
                            .ifBlank { res.code }
                            .ifBlank { "HTTP ${res.status}" }
                        btnBack.isEnabled = true
                        btnConfirm.isEnabled = true
                        btnConfirm.text = "核对指纹并建立互信"
                        tvErr2.text = "建立互信失败：$errDetail"
                        tvErr2.visibility = View.VISIBLE
                    } else {
                        Toast.makeText(activity, "互配成功：${hostA.name} ↔ ${hostB.name} (@$targetHandle)", Toast.LENGTH_LONG).show()
                        onPaired()
                        if (GlobalMoreSheetHelper.canGoBack(activity)) {
                            GlobalMoreSheetHelper.navigateBack(activity)
                        } else {
                            GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
                        }
                    }
                }
            }
            stageHost.addView(makeHorizontalButtonBar(activity, btnBack, btnConfirm, rightWeight = 1.5f, topMarginDp = 12f))
        }

        renderStep1 = ::renderStep1Impl
        renderStep1()

        attachPageLifecycleAndShow(
            activity = activity,
            sheet = sheet,
            root = root,
            routeKey = "fed_bridge_pair",
            reopenSelf = { showMobileBridgePairSheet(activity, scope, onPaired) }
        ) {
            closed = true
            opJob?.cancel()
        }
    }
}
