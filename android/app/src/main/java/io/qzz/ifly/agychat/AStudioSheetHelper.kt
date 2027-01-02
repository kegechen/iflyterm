package io.qzz.ifly.agychat

import android.app.Activity
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Color
import android.graphics.Typeface
import android.net.Uri
import android.util.Base64
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import io.qzz.ifly.agychat.cache.HostMetadataRamCache
import io.qzz.ifly.agychat.data.AStudioModelOption
import io.qzz.ifly.agychat.data.AStudioModelsPayload
import io.qzz.ifly.agychat.data.AStudioStatusSummary
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * Pure-JVM RAM metadata cache helper for AStudio models (`/api/astudio/models`, 5 min TTL) and
 * online status (`/api/astudio/status`, 2 min TTL) under [HostMetadataRamCache.NS_CONFIG].
 * Every write (model/permission update, device switch, launch, login, logout) invalidates `astudio|`.
 */
internal object AStudioCacheLogic {
    const val ASTUDIO_CACHE_KEY_PREFIX = "astudio|"
    const val STATUS_CACHE_KEY = "${ASTUDIO_CACHE_KEY_PREFIX}status"

    fun modelsKey(conversationId: String): String {
        return "${ASTUDIO_CACHE_KEY_PREFIX}models|${conversationId.trim()}"
    }

    fun lookupModels(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag,
        conversationId: String
    ): AStudioModelsPayload? {
        return ramCache.getFreshOrNull(
            hostTag = hostTag,
            key = modelsKey(conversationId),
            namespace = HostMetadataRamCache.NS_CONFIG
        )
    }

    fun storeModels(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag,
        conversationId: String,
        payload: AStudioModelsPayload
    ): Boolean {
        val estBytes = (1024L + payload.models.size * 256L).coerceAtLeast(1024L)
        return ramCache.put(
            hostTag = hostTag,
            key = modelsKey(conversationId),
            value = payload,
            ttlMs = HostMetadataRamCache.TTL_CONFIG_DEFAULT_MS,
            namespace = HostMetadataRamCache.NS_CONFIG,
            estimatedBytes = estBytes
        )
    }

    fun lookupStatus(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag
    ): AStudioStatusSummary? {
        return ramCache.getFreshOrNull(
            hostTag = hostTag,
            key = STATUS_CACHE_KEY,
            namespace = HostMetadataRamCache.NS_CONFIG
        )
    }

    fun storeStatus(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag,
        status: AStudioStatusSummary
    ): Boolean {
        if (!(status.signedIn && status.connected && status.desktopOnline)) {
            ramCache.invalidate(hostTag.hostId, STATUS_CACHE_KEY, HostMetadataRamCache.NS_CONFIG)
            return false
        }
        return ramCache.put(
            hostTag = hostTag,
            key = STATUS_CACHE_KEY,
            value = status,
            ttlMs = HostMetadataRamCache.TTL_CONFIG_SHORT_MS,
            namespace = HostMetadataRamCache.NS_CONFIG,
            estimatedBytes = 1024L
        )
    }

    fun invalidateAll(ramCache: HostMetadataRamCache, hostId: String): Int {
        return ramCache.invalidatePrefix(hostId, ASTUDIO_CACHE_KEY_PREFIX, HostMetadataRamCache.NS_CONFIG)
    }
}

/**
 * Native BottomSheet UI for AStudio remote control login/device management
 * and per-session model / reasoning effort / permission mode switching.
 * Mirrors Web Chat's 2-step QR flow, local >=3.8.6 version gate, and one-click launch.
 */
object AStudioSheetHelper {

    private const val MAX_QR_BITMAP_DIM = 2048

    private fun attachLifecycleDismiss(activity: Activity, sheet: BottomSheetDialog, onDisposed: () -> Unit) {
        val owner = activity as? LifecycleOwner
        val observer = object : DefaultLifecycleObserver {
            override fun onDestroy(owner: LifecycleOwner) {
                onDisposed()
                if (sheet.isShowing) {
                    runCatching { sheet.dismiss() }
                }
            }
        }
        owner?.lifecycle?.addObserver(observer)
        sheet.setOnDismissListener {
            owner?.lifecycle?.removeObserver(observer)
            onDisposed()
        }
    }

    fun showConfigSheet(
        activity: Activity,
        scope: CoroutineScope,
        onStatusChanged: () -> Unit = {},
        onAuthenticated: (() -> Unit)? = null,
        onOpenNewAStudio: (() -> Unit)? = null
    ) {
        val app = AgyChatApp.instance
        val sheetTag = app.currentHostTag()
        val dp = activity.resources.displayMetrics.density
        val showBack = GlobalMoreSheetHelper.willHaveBackParent(activity, "astudio_config")
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)

        root.addView(
            ThemeHelper.createSheetHeader(
                context = activity,
                title = "AStudio 远程控制",
                subtitle = "扫码登录、设备切换与本机状态",
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(activity) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
            )
        )

        val contentBox = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (6 * dp).toInt(), 0, (4 * dp).toInt())
        }
        val maxScrollH = (activity.resources.displayMetrics.heightPixels * 0.62f).toInt()
        val scroll = MaxHeightScrollView(activity, maxScrollH).apply {
            isVerticalScrollBarEnabled = false
            isNestedScrollingEnabled = true
            addView(contentBox)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        val footer = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (12 * dp).toInt(), 0, 0)
        }
        val btnClose = MaterialButton(
            activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "关闭"
            textSize = 13.5f
            setOnClickListener { sheet.dismiss() }
        }
        footer.addView(btnClose, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        root.addView(footer)

        var disposed = false
        var activeJob: Job? = null
        var pollJob: Job? = null
        var actionJob: Job? = null
        var renderSeq = 0

        fun cancelPolling() {
            pollJob?.cancel()
            pollJob = null
        }

        fun cancelAction() {
            actionJob?.cancel()
            actionJob = null
        }

        fun isAlive(seq: Int): Boolean =
            !disposed && !activity.isFinishing && !activity.isDestroyed &&
                seq == renderSeq && app.currentHostEpoch() == sheetTag.epoch

        lateinit var loadAndRender: (Boolean) -> Unit

        fun renderSignedOut(st: AStudioStatusSummary, seq: Int) {
            contentBox.removeAllViews()
            val localOutdated = st.localInstalled && st.localVersion.isNotBlank() && !st.localVersionSupported
            val localStopped = st.localInstalled && !localOutdated && !st.localRunning

            contentBox.addView(
                TextView(activity).apply {
                    text = "未登录 · 两步完成接入：填链接（可选）→ 微信扫码"
                    textSize = 12.5f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                    setPadding(0, 0, 0, (10 * dp).toInt())
                }
            )

            if (localOutdated) {
                contentBox.addView(
                    TextView(activity).apply {
                        text = "检测到电脑端 AStudio 版本为 ${st.localVersion}，远程控制需要 3.8.6 及以上版本，请先升级电脑端 AStudio。"
                        textSize = 12f
                        setTextColor(ContextCompat.getColor(activity, R.color.status_amber_text))
                        setBackgroundResource(R.drawable.bg_tool_card)
                        setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
                    },
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (10 * dp).toInt()
                    }
                )
            } else if (localStopped) {
                val warnBox = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    setBackgroundResource(R.drawable.bg_tool_card)
                    setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                }
                warnBox.addView(
                    TextView(activity).apply {
                        text = "检测到电脑端 AStudio 尚未启动，请先启动并在桌面端开启远程控制。"
                        textSize = 12f
                        setTextColor(ContextCompat.getColor(activity, R.color.status_amber_text))
                    }
                )
                if (st.canLaunch) {
                    val btnLaunch = MaterialButton(
                        activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
                    ).apply {
                        text = "启动电脑端 AStudio"
                        textSize = 12.5f
                        setOnClickListener {
                            isEnabled = false
                            text = "正在启动..."
                            cancelAction()
                            actionJob = scope.launch {
                                try {
                                    withContext(Dispatchers.IO) { app.api.launchAStudioApp(sheetTag) }
                                    AStudioCacheLogic.invalidateAll(app.hostMetadataRamCache, sheetTag.hostId)
                                    if (!isAlive(seq)) return@launch
                                    Toast.makeText(activity, "已启动电脑端 AStudio", Toast.LENGTH_SHORT).show()
                                    delay(2000L)
                                    if (isAlive(seq) && pollJob == null) loadAndRender(true)
                                } catch (t: Throwable) {
                                    if (t is CancellationException) throw t
                                    if (t is HostSwitchingException) return@launch
                                    if (!isAlive(seq)) return@launch
                                    Toast.makeText(activity, "启动失败：${t.message}", Toast.LENGTH_SHORT).show()
                                    isEnabled = true
                                    text = "启动电脑端 AStudio"
                                }
                            }
                        }
                    }
                    warnBox.addView(
                        btnLaunch,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            topMargin = (8 * dp).toInt()
                        }
                    )
                }
                contentBox.addView(
                    warnBox,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (10 * dp).toInt()
                    }
                )
            }

            if (st.lastError.isNotBlank()) {
                contentBox.addView(
                    TextView(activity).apply {
                        text = st.lastError
                        textSize = 12f
                        setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                        setPadding(0, 0, 0, (8 * dp).toInt())
                    }
                )
            }

            contentBox.addView(ThemeHelper.createFieldLabel(activity, "1. 输入 AStudio 远控链接（可选，留空自动匹配在线桌面端）"))
            val etTarget = ThemeHelper.createStyledEditText(
                activity,
                "https://astudio.xf-yun.com/r/device-.../",
                st.targetDeviceId
            )
            contentBox.addView(
                etTarget,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (10 * dp).toInt()
                }
            )

            contentBox.addView(ThemeHelper.createFieldLabel(activity, "2. 微信扫码登录"))
            val qrContainer = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                gravity = Gravity.CENTER_HORIZONTAL
                setPadding(0, (4 * dp).toInt(), 0, (8 * dp).toInt())
            }
            contentBox.addView(qrContainer)

            var savedTargetId = st.targetDeviceId.trim()
            val btnQr = MaterialButton(activity).apply {
                text = "微信扫码登录"
                textSize = 13.5f
            }
            btnQr.setOnClickListener {
                cancelPolling()
                btnQr.isEnabled = false
                qrContainer.removeAllViews()
                val tvQrHint = TextView(activity).apply {
                    text = "正在生成微信登录二维码..."
                    textSize = 12.5f
                    gravity = Gravity.CENTER
                    setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                }
                qrContainer.addView(tvQrHint)

                pollJob = scope.launch {
                    try {
                        val pendingRaw = etTarget.text?.toString()?.trim().orEmpty()
                        if (pendingRaw.isNotEmpty() && pendingRaw != savedTargetId) {
                            try {
                                val selId = withContext(Dispatchers.IO) {
                                    app.api.selectAStudioDevice(remoteUrl = pendingRaw, hostTag = sheetTag)
                                }
                                AStudioCacheLogic.invalidateAll(app.hostMetadataRamCache, sheetTag.hostId)
                                if (selId.isNotBlank()) savedTargetId = selId
                            } catch (bindErr: Throwable) {
                                if (bindErr is CancellationException) throw bindErr
                                if (bindErr is HostSwitchingException) return@launch
                                if (!isAlive(seq)) return@launch
                                tvQrHint.text = "远控链接格式无效：${bindErr.message}"
                                tvQrHint.setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                                return@launch
                            }
                        }
                        val qr = withContext(Dispatchers.IO) { app.api.createAStudioWechatQR(sheetTag) }
                        if (!isAlive(seq)) return@launch

                        val bmp = withContext(Dispatchers.Default) { decodeBase64DataUrl(qr.imageDataUrl) }
                        if (!isAlive(seq)) return@launch

                        qrContainer.removeAllViews()
                        if (bmp != null) {
                            val iv = ImageView(activity).apply {
                                setImageBitmap(bmp)
                                setBackgroundColor(Color.WHITE)
                                val p = (8 * dp).toInt()
                                setPadding(p, p, p, p)
                                scaleType = ImageView.ScaleType.FIT_CENTER
                            }
                            val sz = (200 * dp).toInt()
                            qrContainer.addView(
                                iv,
                                LinearLayout.LayoutParams(sz, sz).apply { bottomMargin = (8 * dp).toInt() }
                            )
                        }
                        if (qr.imageUrl.startsWith("https://", ignoreCase = true)) {
                            qrContainer.addView(
                                TextView(activity).apply {
                                    text = if (bmp != null) "若二维码无法长按，点此在浏览器打开" else "点击打开微信扫码二维码"
                                    textSize = 12f
                                    setTextColor(ContextCompat.getColor(activity, R.color.accent_blue))
                                    setPadding(0, (2 * dp).toInt(), 0, (6 * dp).toInt())
                                    setOnClickListener {
                                        runCatching {
                                            activity.startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(qr.imageUrl)))
                                        }
                                    }
                                }
                            )
                        }
                        val tvStatus = TextView(activity).apply {
                            text = "请使用微信扫码确认登录（60秒内有效）"
                            textSize = 12f
                            gravity = Gravity.CENTER
                            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                        }
                        val accBox = LinearLayout(activity).apply {
                            orientation = LinearLayout.VERTICAL
                            gravity = Gravity.CENTER_HORIZONTAL
                        }
                        qrContainer.addView(tvStatus)
                        qrContainer.addView(accBox)
                        btnQr.text = "重新获取二维码"
                        btnQr.isEnabled = true

                        val deadline = System.currentTimeMillis() + qr.expiresInMs

                        suspend fun pollLoop(selectedAccountId: String) {
                            var accId = selectedAccountId
                            while (isAlive(seq)) {
                                if (accId.isEmpty() && System.currentTimeMillis() > deadline) {
                                    tvStatus.text = "二维码已过期，请重新获取"
                                    return
                                }
                                if (accId.isEmpty()) delay(2000L)
                                if (!isAlive(seq)) return
                                val pr = try {
                                    withContext(Dispatchers.IO) {
                                        app.api.pollAStudioWechatQR(qr.fd, accId, hostTag = sheetTag)
                                    }
                                } catch (perr: Throwable) {
                                    if (perr is CancellationException) throw perr
                                    if (perr is HostSwitchingException) return
                                    if (!isAlive(seq)) return
                                    tvStatus.text = "登录轮询失败：${perr.message}"
                                    for (i in 0 until accBox.childCount) {
                                        accBox.getChildAt(i)?.isEnabled = true
                                    }
                                    return
                                }
                                if (!isAlive(seq)) return
                                when (pr.status) {
                                    "pending" -> {
                                        accId = ""
                                    }
                                    "unbound" -> {
                                        tvStatus.text = "该微信尚未绑定 Astron 账号，请先在 AStudio 中绑定。"
                                        return
                                    }
                                    "select_account" -> {
                                        tvStatus.text = "扫码成功，请选择要登录的 Astron 账号："
                                        accBox.removeAllViews()
                                        for (acc in pr.accounts) {
                                            val b = MaterialButton(
                                                activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
                                            ).apply {
                                                text = acc.username.ifBlank { acc.accountId }
                                                textSize = 12.5f
                                                setOnClickListener {
                                                    for (i in 0 until accBox.childCount) {
                                                        accBox.getChildAt(i)?.isEnabled = false
                                                    }
                                                    cancelPolling()
                                                    pollJob = scope.launch { pollLoop(acc.accountId) }
                                                }
                                            }
                                            accBox.addView(
                                                b,
                                                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                                    topMargin = (6 * dp).toInt()
                                                }
                                            )
                                        }
                                        return
                                    }
                                    "authenticated" -> {
                                        AStudioCacheLogic.invalidateAll(app.hostMetadataRamCache, sheetTag.hostId)
                                        val latestRaw = etTarget.text?.toString()?.trim().orEmpty()
                                        if (latestRaw.isNotEmpty() && latestRaw != savedTargetId) {
                                            try {
                                                withContext(Dispatchers.IO) {
                                                    app.api.selectAStudioDevice(remoteUrl = latestRaw, hostTag = sheetTag)
                                                }
                                            } catch (e: Throwable) {
                                                if (e is CancellationException) throw e
                                            }
                                        }
                                        if (!isAlive(seq)) return
                                        Toast.makeText(activity, "AStudio 登录成功", Toast.LENGTH_SHORT).show()
                                        tvStatus.text = "登录成功，正在连接桌面端..."
                                        for (i in 0 until 6) {
                                            if (!isAlive(seq)) return
                                            val cur = try {
                                                withContext(Dispatchers.IO) { app.api.fetchAStudioStatus(false, sheetTag) }
                                            } catch (e: Throwable) {
                                                if (e is CancellationException) throw e
                                                null
                                            }
                                            if (!isAlive(seq)) return
                                            if (cur != null && cur.connected && cur.desktopOnline) break
                                            delay(400L)
                                        }
                                        if (!isAlive(seq)) return
                                        onStatusChanged()
                                        if (onAuthenticated != null) {
                                            sheet.dismiss()
                                            onAuthenticated()
                                        } else {
                                            loadAndRender(true)
                                        }
                                        return
                                    }
                                    else -> {
                                        tvStatus.text = "登录状态异常：${pr.status}"
                                        return
                                    }
                                }
                            }
                        }

                        pollLoop("")
                    } catch (err: Throwable) {
                        if (err is CancellationException) throw err
                        if (err is HostSwitchingException) return@launch
                        if (!isAlive(seq)) return@launch
                        tvQrHint.text = "获取二维码失败：${err.message}"
                        tvQrHint.setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                    } finally {
                        if (isAlive(seq)) {
                            btnQr.isEnabled = true
                        }
                    }
                }
            }
            contentBox.addView(
                btnQr,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (6 * dp).toInt()
                }
            )
        }

        fun renderSignedIn(st: AStudioStatusSummary, seq: Int) {
            contentBox.removeAllViews()
            val localOutdated = st.localInstalled && st.localVersion.isNotBlank() && !st.localVersionSupported
            val localStopped = st.localInstalled && !localOutdated && !st.localRunning

            val statusLabel = when {
                st.connected && st.desktopOnline -> "● 已连接 · 桌面在线"
                localOutdated -> "● 已登录 · 电脑端 AStudio 低于 3.8.6"
                localStopped -> "● 已登录 · 电脑端 AStudio 未启动"
                else -> "● 已登录 · 等待桌面在线"
            }
            val statusColor = if (st.connected && st.desktopOnline) {
                ContextCompat.getColor(activity, R.color.status_green_text)
            } else {
                ContextCompat.getColor(activity, R.color.status_amber_text)
            }
            contentBox.addView(
                TextView(activity).apply {
                    text = statusLabel
                    textSize = 13.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(statusColor)
                }
            )

            val devName = st.targetDeviceName.ifBlank { st.targetDeviceId }
            val metaText = listOfNotNull(
                st.displayName.ifBlank { st.uid }.takeIf { it.isNotBlank() },
                devName.takeIf { it.isNotBlank() },
                st.localVersion.takeIf { it.isNotBlank() }?.let { "v$it" },
                "会话 ${st.sessionCount}"
            ).joinToString(" · ")
            if (metaText.isNotBlank()) {
                contentBox.addView(
                    TextView(activity).apply {
                        text = metaText
                        textSize = 12f
                        setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                        setPadding(0, (4 * dp).toInt(), 0, (10 * dp).toInt())
                    }
                )
            }

            if (localOutdated) {
                contentBox.addView(
                    TextView(activity).apply {
                        text = "本机 AStudio 版本为 ${st.localVersion}，远程控制需要 3.8.6 及以上版本，请先升级电脑端 AStudio。"
                        textSize = 12f
                        setTextColor(ContextCompat.getColor(activity, R.color.status_amber_text))
                        setBackgroundResource(R.drawable.bg_tool_card)
                        setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
                    },
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (10 * dp).toInt()
                    }
                )
            }

            if (st.lastError.isNotBlank()) {
                contentBox.addView(
                    TextView(activity).apply {
                        text = st.lastError
                        textSize = 12f
                        setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                        setPadding(0, 0, 0, (8 * dp).toInt())
                    }
                )
            }

            if (st.devices.size > 1) {
                contentBox.addView(ThemeHelper.createFieldLabel(activity, "切换 AStudio 桌面设备"))
                val deviceRows = mutableListOf<TextView>()
                for (dev in st.devices) {
                    val active = dev.deviceId == st.targetDeviceId
                    val tag = (if (dev.online) "在线" else "离线") + (if (dev.remoteEnabled) " · 远控已开" else " · 远控未开")
                    val row = TextView(activity).apply {
                        text = "${if (active) "✓ " else ""}${dev.name.ifBlank { dev.deviceId }}  ($tag)"
                        textSize = 13f
                        setTextColor(
                            ContextCompat.getColor(
                                activity,
                                if (active) R.color.accent_blue_text else R.color.text_primary
                            )
                        )
                        setBackgroundResource(if (active) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
                        setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                        setOnClickListener {
                            cancelPolling()
                            cancelAction()
                            val devSeq = ++renderSeq
                            deviceRows.forEach { it.isEnabled = false }
                            actionJob = scope.launch {
                                try {
                                    withContext(Dispatchers.IO) {
                                        app.api.selectAStudioDevice(deviceId = dev.deviceId, name = dev.name, hostTag = sheetTag)
                                    }
                                    AStudioCacheLogic.invalidateAll(app.hostMetadataRamCache, sheetTag.hostId)
                                    if (!isAlive(devSeq)) return@launch
                                    Toast.makeText(activity, "已切换 AStudio 设备", Toast.LENGTH_SHORT).show()
                                    onStatusChanged()
                                    loadAndRender(false)
                                } catch (e: Throwable) {
                                    if (e is CancellationException) throw e
                                    if (e is HostSwitchingException) return@launch
                                    if (isAlive(devSeq)) {
                                        deviceRows.forEach { it.isEnabled = true }
                                        Toast.makeText(activity, "切换失败：${e.message}", Toast.LENGTH_SHORT).show()
                                    }
                                }
                            }
                        }
                    }
                    deviceRows.add(row)
                    contentBox.addView(
                        row,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            bottomMargin = (6 * dp).toInt()
                        }
                    )
                }
            }

            if (st.connected && st.desktopOnline && onOpenNewAStudio != null) {
                contentBox.addView(
                    MaterialButton(activity).apply {
                        text = "新建 AStudio 对话"
                        textSize = 13.5f
                        setOnClickListener {
                            sheet.dismiss()
                            onOpenNewAStudio()
                        }
                    },
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        topMargin = (6 * dp).toInt()
                    }
                )
            } else if (!st.connected || !st.desktopOnline) {
                if (st.canLaunch) {
                    val btnStart = MaterialButton(activity).apply {
                        text = "启动电脑端 AStudio"
                        textSize = 13.5f
                    }
                    btnStart.setOnClickListener {
                        cancelPolling()
                        btnStart.isEnabled = false
                        btnStart.text = "正在启动并等待上线..."
                        pollJob = scope.launch {
                            try {
                                withContext(Dispatchers.IO) { app.api.launchAStudioApp(sheetTag) }
                                AStudioCacheLogic.invalidateAll(app.hostMetadataRamCache, sheetTag.hostId)
                                if (!isAlive(seq)) return@launch
                                Toast.makeText(activity, "已启动电脑端 AStudio，等待桌面端上线", Toast.LENGTH_SHORT).show()
                                for (i in 0 until 8) {
                                    if (!isAlive(seq)) return@launch
                                    delay(1500L)
                                    if (!isAlive(seq)) return@launch
                                    val cur = try {
                                        withContext(Dispatchers.IO) { app.api.fetchAStudioStatus(true, sheetTag) }
                                    } catch (e: Throwable) {
                                        if (e is CancellationException) throw e
                                        null
                                    }
                                    if (!isAlive(seq)) return@launch
                                    if (cur != null && cur.connected && cur.desktopOnline) {
                                        onStatusChanged()
                                        if (onAuthenticated != null) {
                                            sheet.dismiss()
                                            onAuthenticated()
                                        } else {
                                            loadAndRender(false)
                                        }
                                        return@launch
                                    }
                                }
                                if (isAlive(seq)) loadAndRender(true)
                            } catch (e: Throwable) {
                                if (e is CancellationException) throw e
                                if (e is HostSwitchingException) return@launch
                                if (!isAlive(seq)) return@launch
                                Toast.makeText(activity, "启动失败：${e.message}", Toast.LENGTH_SHORT).show()
                                btnStart.isEnabled = true
                                btnStart.text = "启动电脑端 AStudio"
                            }
                        }
                    }
                    contentBox.addView(
                        btnStart,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            topMargin = (6 * dp).toInt()
                        }
                    )
                }
                contentBox.addView(
                    MaterialButton(
                        activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
                    ).apply {
                        text = "刷新连接状态"
                        textSize = 13f
                        setOnClickListener { loadAndRender(true) }
                    },
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        topMargin = (6 * dp).toInt()
                    }
                )
            }

            val btnLogout = MaterialButton(
                activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
            ).apply {
                text = "解除绑定并退出"
                textSize = 13f
                setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
            }
            btnLogout.setOnClickListener {
                val confirmDlg = ThemeHelper.showConfirmSheet(
                    context = activity,
                    title = "解除 AStudio 绑定",
                    message = "确认解除 AStudio 绑定并退出当前账号吗？",
                    positiveText = "确认解除",
                    isDangerous = true,
                    onPositive = {
                        if (!isAlive(seq)) return@showConfirmSheet
                        cancelPolling()
                        cancelAction()
                        val outSeq = ++renderSeq
                        btnLogout.isEnabled = false
                        actionJob = scope.launch {
                            try {
                                withContext(Dispatchers.IO) { app.api.logoutAStudio(sheetTag) }
                                AStudioCacheLogic.invalidateAll(app.hostMetadataRamCache, sheetTag.hostId)
                                if (!isAlive(outSeq)) return@launch
                                Toast.makeText(activity, "已解除 AStudio 绑定", Toast.LENGTH_SHORT).show()
                                onStatusChanged()
                                loadAndRender(false)
                            } catch (e: Throwable) {
                                if (e is CancellationException) throw e
                                if (e is HostSwitchingException) return@launch
                                if (isAlive(outSeq)) {
                                    btnLogout.isEnabled = true
                                    Toast.makeText(activity, "解除绑定失败：${e.message}", Toast.LENGTH_SHORT).show()
                                }
                            }
                        }
                    }
                )
                GlobalMoreSheetHelper.showOverlaySheet(activity, confirmDlg)
            }
            contentBox.addView(
                btnLogout,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (8 * dp).toInt()
                }
            )
        }

        loadAndRender = loadAndRender@{ refresh ->
            cancelPolling()
            cancelAction()
            activeJob?.cancel()
            val seq = ++renderSeq
            if (!refresh) {
                val cachedStatus = AStudioCacheLogic.lookupStatus(app.hostMetadataRamCache, sheetTag)
                if (cachedStatus != null) {
                    renderSignedIn(cachedStatus, seq)
                    return@loadAndRender
                }
            } else {
                AStudioCacheLogic.invalidateAll(app.hostMetadataRamCache, sheetTag.hostId)
            }
            contentBox.removeAllViews()
            contentBox.addView(
                TextView(activity).apply {
                    text = "正在读取 AStudio 远控状态..."
                    textSize = 13f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                    setPadding(0, (12 * dp).toInt(), 0, (12 * dp).toInt())
                }
            )
            activeJob = scope.launch {
                try {
                    val st = withContext(Dispatchers.IO) { app.api.fetchAStudioStatus(refresh, sheetTag) }
                    if (!isAlive(seq)) return@launch
                    AStudioCacheLogic.storeStatus(app.hostMetadataRamCache, sheetTag, st)
                    if (!st.signedIn) {
                        renderSignedOut(st, seq)
                    } else {
                        renderSignedIn(st, seq)
                    }
                } catch (e: Throwable) {
                    if (e is CancellationException) throw e
                    if (e is HostSwitchingException) return@launch
                    if (!isAlive(seq)) return@launch
                    contentBox.removeAllViews()
                    contentBox.addView(
                        TextView(activity).apply {
                            text = "读取 AStudio 状态失败：${e.message}"
                            textSize = 12.5f
                            setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                            setPadding(0, (8 * dp).toInt(), 0, (10 * dp).toInt())
                        }
                    )
                    contentBox.addView(
                        MaterialButton(
                            activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
                        ).apply {
                            text = "重试"
                            setOnClickListener { loadAndRender(true) }
                        }
                    )
                }
            }
        }

        sheet.setContentView(root)
        attachLifecycleDismiss(activity, sheet) {
            disposed = true
            cancelPolling()
            cancelAction()
            activeJob?.cancel()
        }
        if (GlobalMoreSheetHelper.pushPageAndShow(
                activity = activity,
                routeKey = "astudio_config",
                dialog = sheet,
                reopenSelf = { showConfigSheet(activity, scope, onStatusChanged, onAuthenticated, onOpenNewAStudio) }
            )
        ) {
            loadAndRender(false)
        }
    }

    fun showModelSheet(
        activity: Activity,
        scope: CoroutineScope,
        conversationId: String,
        sessionTitle: String = "",
        onUpdated: () -> Unit = {}
    ) {
        val app = AgyChatApp.instance
        val sheetTag = app.currentHostTag()
        val dp = activity.resources.displayMetrics.density
        val showBack = GlobalMoreSheetHelper.willHaveBackParent(activity, "astudio_model")
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)

        root.addView(
            ThemeHelper.createSheetHeader(
                context = activity,
                title = "切换 AStudio 模型与权限",
                subtitle = sessionTitle.ifBlank { "按需为当前会话指定模型、推理强度与权限" },
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(activity) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
            )
        )

        val contentBox = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (6 * dp).toInt(), 0, (4 * dp).toInt())
        }
        val maxScrollH = (activity.resources.displayMetrics.heightPixels * 0.62f).toInt()
        val scroll = MaxHeightScrollView(activity, maxScrollH).apply {
            isVerticalScrollBarEnabled = false
            isNestedScrollingEnabled = true
            addView(contentBox)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        val actions = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (12 * dp).toInt(), 0, 0)
        }
        val btnCancel = MaterialButton(
            activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "取消"
            textSize = 13.5f
            setOnClickListener { sheet.dismiss() }
        }
        val btnApply = MaterialButton(activity).apply {
            text = "应用设置"
            textSize = 13.5f
            isEnabled = false
        }
        actions.addView(btnCancel, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (10 * dp).toInt() })
        actions.addView(btnApply, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.4f))
        root.addView(actions)

        var disposed = false
        var loadJob: Job? = null
        var applyJob: Job? = null

        fun isSheetAlive(): Boolean =
            !disposed && !activity.isFinishing && !activity.isDestroyed &&
                app.currentHostEpoch() == sheetTag.epoch

        fun renderModelsMeta(meta: AStudioModelsPayload) {
            contentBox.removeAllViews()
            val enabledModels = meta.models.filter { !it.disabled }
            var selectedModelId = meta.settings.modelId
            var selectedEffort = meta.settings.reasoningEffort
            var selectedPerm = meta.settings.permissionMode

            contentBox.addView(ThemeHelper.createFieldLabel(activity, "模型"))
            val modelListBox = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
            contentBox.addView(modelListBox)

            val effortLabel = ThemeHelper.createFieldLabel(activity, "推理强度")
            val effortRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                setPadding(0, (4 * dp).toInt(), 0, (10 * dp).toInt())
            }
            val effortScroll = android.widget.HorizontalScrollView(activity).apply {
                isHorizontalScrollBarEnabled = false
                addView(effortRow)
            }
            contentBox.addView(effortLabel)
            contentBox.addView(effortScroll)

            fun refreshEfforts() {
                val mod: AStudioModelOption? = enabledModels.firstOrNull { it.modelId == selectedModelId }
                val efforts = mod?.reasoningEfforts.orEmpty()
                if (efforts.isEmpty()) {
                    effortLabel.visibility = View.GONE
                    effortScroll.visibility = View.GONE
                    selectedEffort = ""
                    return
                }
                effortLabel.visibility = View.VISIBLE
                effortScroll.visibility = View.VISIBLE
                if (selectedEffort.isNotBlank() && selectedEffort !in efforts) {
                    selectedEffort = efforts.first()
                }
                effortRow.removeAllViews()
                for (ef in efforts) {
                    val active = ef == selectedEffort
                    val chip = TextView(activity).apply {
                        text = ef
                        textSize = 12.5f
                        setPadding((12 * dp).toInt(), (7 * dp).toInt(), (12 * dp).toInt(), (7 * dp).toInt())
                        setBackgroundResource(if (active) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
                        setTextColor(
                            ContextCompat.getColor(
                                activity,
                                if (active) R.color.accent_blue_text else R.color.text_secondary
                            )
                        )
                        setOnClickListener {
                            selectedEffort = ef
                            refreshEfforts()
                        }
                    }
                    effortRow.addView(
                        chip,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            marginEnd = (8 * dp).toInt()
                        }
                    )
                }
            }

            fun refreshModelList() {
                modelListBox.removeAllViews()
                for (m in enabledModels) {
                    val active = m.modelId == selectedModelId
                    val grp = if (m.group.isNotBlank() && m.group != "builtin") " [${m.group}]" else ""
                    val row = TextView(activity).apply {
                        text = "${if (active) "✓ " else ""}${m.name.ifBlank { m.modelId }}$grp"
                        textSize = 13f
                        setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
                        setBackgroundResource(if (active) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
                        setTextColor(
                            ContextCompat.getColor(
                                activity,
                                if (active) R.color.accent_blue_text else R.color.text_primary
                            )
                        )
                        setOnClickListener {
                            selectedModelId = m.modelId
                            refreshModelList()
                            refreshEfforts()
                        }
                    }
                    modelListBox.addView(
                        row,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            bottomMargin = (6 * dp).toInt()
                        }
                    )
                }
            }

            refreshModelList()
            refreshEfforts()

            val perms = if (meta.permissionModes.isNotEmpty()) {
                meta.permissionModes.map { it.value to it.label }
            } else {
                listOf("approval-required" to "操作前确认", "auto" to "自动", "full-access" to "完全访问")
            }
            contentBox.addView(ThemeHelper.createFieldLabel(activity, "权限模式"))
            val permRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                setPadding(0, (4 * dp).toInt(), 0, (6 * dp).toInt())
            }
            val permScroll = android.widget.HorizontalScrollView(activity).apply {
                isHorizontalScrollBarEnabled = false
                addView(permRow)
            }
            contentBox.addView(permScroll)

            fun refreshPerms() {
                permRow.removeAllViews()
                for ((value, label) in perms) {
                    val active = value == selectedPerm
                    val chip = TextView(activity).apply {
                        text = label
                        textSize = 12.5f
                        setPadding((12 * dp).toInt(), (7 * dp).toInt(), (12 * dp).toInt(), (7 * dp).toInt())
                        setBackgroundResource(if (active) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
                        setTextColor(
                            ContextCompat.getColor(
                                activity,
                                if (active) R.color.accent_blue_text else R.color.text_secondary
                            )
                        )
                        setOnClickListener {
                            selectedPerm = value
                            refreshPerms()
                        }
                    }
                    permRow.addView(
                        chip,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            marginEnd = (8 * dp).toInt()
                        }
                    )
                }
            }
            refreshPerms()

            btnApply.isEnabled = true
            btnApply.setOnClickListener {
                if (!isSheetAlive()) return@setOnClickListener
                applyJob?.cancel()
                btnApply.isEnabled = false
                btnApply.text = "应用中..."
                applyJob = scope.launch {
                    try {
                        withContext(Dispatchers.IO) {
                            app.api.updateAStudioSettings(
                                conversationId = conversationId,
                                modelId = selectedModelId,
                                reasoningEffort = selectedEffort,
                                permissionMode = selectedPerm,
                                hostTag = sheetTag
                            )
                        }
                        AStudioCacheLogic.invalidateAll(app.hostMetadataRamCache, sheetTag.hostId)
                        if (!isSheetAlive()) return@launch
                        Toast.makeText(activity, "已更新 AStudio 会话模型与权限", Toast.LENGTH_SHORT).show()
                        sheet.dismiss()
                        onUpdated()
                    } catch (e: Throwable) {
                        if (e is CancellationException) throw e
                        if (e is HostSwitchingException) return@launch
                        if (isSheetAlive()) {
                            btnApply.isEnabled = true
                            btnApply.text = "应用设置"
                            Toast.makeText(activity, "更新失败：${e.message}", Toast.LENGTH_LONG).show()
                        }
                    }
                }
            }
        }

        val cachedModels = AStudioCacheLogic.lookupModels(app.hostMetadataRamCache, sheetTag, conversationId)
        if (cachedModels != null) {
            renderModelsMeta(cachedModels)
        } else {
            contentBox.addView(
                TextView(activity).apply {
                    text = "正在拉取桌面端可用模型..."
                    textSize = 13f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                    setPadding(0, (12 * dp).toInt(), 0, (12 * dp).toInt())
                }
            )

            loadJob = scope.launch {
                try {
                    val meta = withContext(Dispatchers.IO) {
                        app.api.fetchAStudioModels(conversationId, hostTag = sheetTag)
                    }
                    if (!isSheetAlive()) return@launch
                    AStudioCacheLogic.storeModels(app.hostMetadataRamCache, sheetTag, conversationId, meta)
                    renderModelsMeta(meta)
                } catch (e: Throwable) {
                    if (e is CancellationException) throw e
                    if (e is HostSwitchingException) return@launch
                    if (!isSheetAlive()) return@launch
                    contentBox.removeAllViews()
                    contentBox.addView(
                        TextView(activity).apply {
                            text = "拉取模型失败：${e.message}"
                            textSize = 12.5f
                            setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                        }
                    )
                }
            }
        }

        sheet.setContentView(root)
        attachLifecycleDismiss(activity, sheet) {
            disposed = true
            loadJob?.cancel()
            applyJob?.cancel()
        }
        GlobalMoreSheetHelper.pushPageAndShow(
            activity = activity,
            routeKey = "astudio_model",
            dialog = sheet,
            reopenSelf = { showModelSheet(activity, scope, conversationId, sessionTitle, onUpdated) }
        )
    }

    private fun decodeBase64DataUrl(dataUrl: String): Bitmap? {
        val raw = dataUrl.trim()
        if (!raw.startsWith("data:image/", ignoreCase = true)) return null
        val commaIdx = raw.indexOf(',')
        if (commaIdx <= 0) return null
        val header = raw.substring(0, commaIdx)
        if (!header.contains(";base64", ignoreCase = true)) return null
        val b64 = raw.substring(commaIdx + 1)
        if (b64.length > 1_500_000) return null
        return runCatching {
            val bytes = Base64.decode(b64, Base64.DEFAULT)
            val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
            BitmapFactory.decodeByteArray(bytes, 0, bytes.size, bounds)
            if (bounds.outWidth !in 1..MAX_QR_BITMAP_DIM || bounds.outHeight !in 1..MAX_QR_BITMAP_DIM) {
                return null
            }
            BitmapFactory.decodeByteArray(bytes, 0, bytes.size)
        }.getOrNull()
    }
}
