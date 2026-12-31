package io.qzz.ifly.agychat

import android.animation.ObjectAnimator
import android.animation.ValueAnimator
import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable
import android.os.SystemClock
import android.text.TextUtils
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.core.graphics.ColorUtils
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import io.qzz.ifly.agychat.data.HostProfile
import io.qzz.ifly.agychat.tsnet.TsnetBridge
import io.qzz.ifly.agychat.tsnet.TsnetStatus
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch

/**
 * Redesigned 4-state Connection Status + On-Demand Host CPU/Memory Metrics BottomSheet.
 * Strictly follows `connection_status_host_metrics_ui_design.md`:
 * - Layer 1: Hero connection state card (4-state light semantic wash + single signal pill)
 * - Layer 2: Dual-column host CPU/Memory metrics card (strict on-demand single fetch, 4s timeout, zero background polling)
 * - Layer 3: Compact 3-segment P2P strategy (RELAY only) + collapsible technical details
 * - Layer 4: Minimal 2-button footer + error quick links
 */
object ConnectionStatusSheetHelper {

    private enum class HeroConnVisualState {
        DIRECT_ONLINE,
        RELAY_ONLINE,
        CONNECTING,
        OFFLINE,
        ERROR
    }

    private data class HeroPalette(
        val bgHex: String,
        val borderHex: String,
        val accentHex: String,
        val iconRes: Int
    )

    private const val STUN_PRIVACY_DIALOG_MSG =
        "开启「自动直连」时，跨网穿透会向公共 STUN 服务器查询本机出口 IP，仅用于建立端到端加密的 P2P 通道，绝不传输任何对话内容或凭据。\n\n如处于企业严格内网或对出口探测敏感，可随时切换至「仅局域网」或「关闭直连」。"

    private fun createOpaqueRippleBox(
        dp: Float,
        fillColor: Int,
        strokeColor: Int = Color.TRANSPARENT,
        strokeWidthDp: Float = 0f,
        cornerRadiusDp: Float = 12f,
        rippleColor: Int
    ): RippleDrawable {
        val radiusPx = cornerRadiusDp * dp
        val content = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusPx
            setColor(fillColor)
            if (strokeWidthDp > 0f && strokeColor != Color.TRANSPARENT) {
                setStroke((strokeWidthDp * dp).toInt().coerceAtLeast(1), strokeColor)
            }
        }
        val mask = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusPx
            setColor(Color.WHITE)
        }
        return RippleDrawable(ColorStateList.valueOf(rippleColor), content, mask)
    }

    private fun createRoundedBox(
        dp: Float,
        fillColor: Int,
        strokeColor: Int = Color.TRANSPARENT,
        strokeWidthDp: Float = 1f,
        cornerRadiusDp: Float = 14f,
        dashed: Boolean = false
    ): GradientDrawable {
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = cornerRadiusDp * dp
            setColor(fillColor)
            if (strokeColor != Color.TRANSPARENT && strokeWidthDp > 0f) {
                val wPx = (strokeWidthDp * dp).toInt().coerceAtLeast(1)
                if (dashed) {
                    setStroke(wPx, strokeColor, 6f * dp, 4f * dp)
                } else {
                    setStroke(wPx, strokeColor)
                }
            }
        }
    }

    private fun metricValueColor(tier: MetricLoadTier, night: Boolean): Int = when (tier) {
        MetricLoadTier.NORMAL -> Color.parseColor(if (night) "#60A5FA" else "#1D4ED8")
        MetricLoadTier.WARN -> Color.parseColor(if (night) "#FBBF24" else "#B45309")
        MetricLoadTier.CRITICAL -> Color.parseColor(if (night) "#F87171" else "#B91C1C")
    }

    private fun metricBarColor(tier: MetricLoadTier, night: Boolean): Int = when (tier) {
        // WCAG 1.4.11 (>= 3.0:1 against #E2E8F0 light track and #334155 dark track)
        MetricLoadTier.NORMAL -> Color.parseColor(if (night) "#60A5FA" else "#2563EB")
        MetricLoadTier.WARN -> Color.parseColor(if (night) "#FBBF24" else "#B45309")
        MetricLoadTier.CRITICAL -> Color.parseColor(if (night) "#F87171" else "#DC2626")
    }

    fun show(
        activity: Activity,
        scope: CoroutineScope,
        active: HostProfile,
        fromError: Boolean,
        lastLoadedOk: Boolean,
        lastFetchError: String,
        lastFetchRttMs: Int,
        formatRelayTransportSubtitle: (TsnetStatus) -> String,
        onP2PModeChanged: () -> Unit,
        onOpenHostSettings: () -> Unit,
        onReconnect: () -> Unit,
        onScanRepair: () -> Unit,
        onOpenDiagLog: () -> Unit,
        onOpenHostManager: () -> Unit,
        onSheetDismissed: (BottomSheetDialog) -> Unit
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        val app = AgyChatApp.instance
        val reqTag = HostTag(active.id, app.currentHostEpoch())
        val dp = activity.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(activity)

        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        sheet.behavior.isDraggable = false

        var metricsJob: Job? = null
        var p2pRefreshJob: Job? = null
        var skeletonAnim: ObjectAnimator? = null
        var lastManualRefreshAtMs = 0L
        var isMetricsLoading = false
        var sheetClosed = false
        var detailsExpanded = false

        fun stopSkeletonAnim() {
            skeletonAnim?.cancel()
            skeletonAnim = null
        }

        sheet.setOnDismissListener {
            sheetClosed = true
            metricsJob?.cancel()
            metricsJob = null
            p2pRefreshJob?.cancel()
            p2pRefreshJob = null
            stopSkeletonAnim()
            onSheetDismissed(sheet)
        }

        // Top Sheet Header (compact single row: Host Name + Mode Tag + Host Switch shortcut)
        val topHeader = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, (10 * dp).toInt())
        }
        val tvSheetTitle = TextView(activity).apply {
            text = active.name.ifBlank { "当前主机" }
            textSize = 17f
            setTypeface(null, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val btnSwitchHost = TextView(activity).apply {
            text = "切换主机 ›"
            textSize = 12.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            setPadding((10 * dp).toInt(), 0, (4 * dp).toInt(), 0)
            background = createOpaqueRippleBox(
                dp = dp,
                fillColor = Color.TRANSPARENT,
                cornerRadiusDp = 8f,
                rippleColor = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
            )
            isClickable = true
            isFocusable = true
            setOnClickListener {
                sheet.dismiss()
                onOpenHostManager()
            }
        }
        topHeader.addView(tvSheetTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        topHeader.addView(btnSwitchHost)
        root.addView(topHeader)

        val body = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }

        // =========================================================================
        // Layer 1: Hero Connection Status Card (4-state semantic wash + single signal pill)
        // =========================================================================
        val heroCard = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((14 * dp).toInt(), (12 * dp).toInt(), (14 * dp).toInt(), (12 * dp).toInt())
        }
        val heroIconWrap = LinearLayout(activity).apply {
            gravity = Gravity.CENTER
        }
        val ivHeroIcon = ImageView(activity).apply {
            scaleType = ImageView.ScaleType.FIT_CENTER
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        heroIconWrap.addView(ivHeroIcon, LinearLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt()))

        val heroTextCol = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }
        val tvHeroTitle = TextView(activity).apply {
            textSize = 15f
            setTypeface(null, Typeface.BOLD)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val tvHeroSub = TextView(activity).apply {
            textSize = 12f
            maxLines = 2
            ellipsize = TextUtils.TruncateAt.END
            setLineSpacing(0f, 1.2f)
        }
        heroTextCol.addView(tvHeroTitle)
        heroTextCol.addView(
            tvHeroSub,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (2 * dp).toInt()
            }
        )

        val tvSignalPill = TextView(activity).apply {
            textSize = 11.5f
            setTypeface(null, Typeface.BOLD)
            fontFeatureSettings = "tnum"
            maxLines = 1
            gravity = Gravity.CENTER
            includeFontPadding = false
            setPadding((9 * dp).toInt(), (4 * dp).toInt(), (9 * dp).toInt(), (4 * dp).toInt())
        }

        heroCard.addView(
            heroIconWrap,
            LinearLayout.LayoutParams((36 * dp).toInt(), (36 * dp).toInt()).apply {
                marginEnd = (10 * dp).toInt()
            }
        )
        heroCard.addView(
            heroTextCol,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (8 * dp).toInt()
            }
        )
        heroCard.addView(tvSignalPill)
        body.addView(
            heroCard,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (12 * dp).toInt()
            }
        )

        // =========================================================================
        // Layer 2: Dual-Column On-Demand Host Resources Card (CPU / Memory)
        // =========================================================================
        val metricsCard = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            background = createRoundedBox(
                dp = dp,
                fillColor = ContextCompat.getColor(activity, R.color.bg_card),
                strokeColor = ContextCompat.getColor(activity, R.color.border_subtle),
                strokeWidthDp = 1f,
                cornerRadiusDp = 14f
            )
            setPadding((14 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt())
        }
        val metricsHeader = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val ivCpuIcon = ImageView(activity).apply {
            setImageResource(R.drawable.ic_cpu)
            imageTintList = ColorStateList.valueOf(ContextCompat.getColor(activity, R.color.text_secondary))
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        val tvMetricsTitle = TextView(activity).apply {
            text = "主机资源"
            textSize = 13.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            maxLines = 1
        }
        val tvMetricsMeta = TextView(activity).apply {
            textSize = 11.5f
            fontFeatureSettings = "tnum"
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            visibility = View.INVISIBLE
        }
        val btnMetricsRefresh = TextView(activity).apply {
            text = "刷新"
            textSize = 12f
            setTypeface(null, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            setPadding((10 * dp).toInt(), 0, (10 * dp).toInt(), 0)
            UiFormatHelper.applyTintedChipStartIcon(
                this,
                R.drawable.ic_refresh,
                ContextCompat.getColor(activity, R.color.accent_blue_text),
                sizeDp = 13f,
                gapDp = 4f
            )
            background = createOpaqueRippleBox(
                dp = dp,
                fillColor = Color.TRANSPARENT,
                cornerRadiusDp = 8f,
                rippleColor = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
            )
            isClickable = true
            isFocusable = true
            contentDescription = "手动刷新主机资源"
        }
        metricsHeader.addView(
            ivCpuIcon,
            LinearLayout.LayoutParams((16 * dp).toInt(), (16 * dp).toInt()).apply { marginEnd = (6 * dp).toInt() }
        )
        metricsHeader.addView(tvMetricsTitle, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = (8 * dp).toInt()
        })
        metricsHeader.addView(tvMetricsMeta, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
            marginEnd = (4 * dp).toInt()
        })
        metricsHeader.addView(btnMetricsRefresh)
        metricsCard.addView(metricsHeader)

        val metricsBodyContainer = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (4 * dp).toInt(), (2 * dp).toInt(), 0)
        }
        metricsCard.addView(metricsBodyContainer)
        body.addView(
            metricsCard,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (12 * dp).toInt()
            }
        )

        var renderStatusAndDetailsRef: (() -> Unit)? = null

        // =========================================================================
        // Layer 3: Compact 3-Segment P2P Strategy (RELAY only) + Collapsible Technical Details
        // =========================================================================
        if (active.mode == ConnectionMode.RELAY) {
            val p2pWrap = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = createRoundedBox(
                    dp = dp,
                    fillColor = ContextCompat.getColor(activity, R.color.bg_card),
                    strokeColor = ContextCompat.getColor(activity, R.color.border_subtle),
                    strokeWidthDp = 1f,
                    cornerRadiusDp = 14f
                )
                setPadding((14 * dp).toInt(), (6 * dp).toInt(), (14 * dp).toInt(), (12 * dp).toInt())
            }
            val p2pHeaderRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            val tvP2pTitle = TextView(activity).apply {
                text = "直连加速策略"
                textSize = 13f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            }
            val btnPrivacy = TextView(activity).apply {
                text = "隐私说明"
                textSize = 12f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                setPadding((8 * dp).toInt(), 0, (2 * dp).toInt(), 0)
                background = createOpaqueRippleBox(
                    dp = dp,
                    fillColor = Color.TRANSPARENT,
                    cornerRadiusDp = 8f,
                    rippleColor = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
                )
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    ThemeHelper.showConfirmSheet(
                        context = activity,
                        title = "直连加速隐私说明",
                        message = STUN_PRIVACY_DIALOG_MSG,
                        positiveText = "我知道了",
                        negativeText = null,
                        onPositive = {}
                    )
                }
            }
            p2pHeaderRow.addView(tvP2pTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            p2pHeaderRow.addView(btnPrivacy)
            p2pWrap.addView(p2pHeaderRow)

            val segOptions = listOf(
                Triple(TsnetStatus.P2P_MODE_AUTO, "自动直连", "同局域网优先直连，跨网借助公共 STUN 穿透降延迟"),
                Triple(TsnetStatus.P2P_MODE_LAN_ONLY, "仅局域网", "仅同局域网直连，绝不访问任何公共 STUN 服务器"),
                Triple(TsnetStatus.P2P_MODE_OFF, "关闭直连", "始终走端到端加密公网中转通道")
            )
            val segTrack = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                background = createRoundedBox(
                    dp = dp,
                    fillColor = ContextCompat.getColor(activity, R.color.bg_badge),
                    strokeColor = ContextCompat.getColor(activity, R.color.border_subtle),
                    strokeWidthDp = 1f,
                    cornerRadiusDp = 10f
                )
                setPadding((3 * dp).toInt(), (3 * dp).toInt(), (3 * dp).toInt(), (3 * dp).toInt())
            }
            val tvP2pDesc = TextView(activity).apply {
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                maxLines = 2
                setPadding((2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt(), 0)
            }

            val segViews = mutableListOf<Pair<String, TextView>>()
            fun syncP2pSegs(selectedVal: String) {
                val selBg = ContextCompat.getColor(activity, R.color.accent_blue)
                val normalText = ContextCompat.getColor(activity, R.color.text_secondary)
                val rippleColor = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
                for ((v, tv) in segViews) {
                    val activeSeg = v == selectedVal
                    tv.background = createOpaqueRippleBox(
                        dp = dp,
                        fillColor = if (activeSeg) selBg else Color.TRANSPARENT,
                        cornerRadiusDp = 8f,
                        rippleColor = rippleColor
                    )
                    tv.setTextColor(if (activeSeg) Color.WHITE else normalText)
                    tv.setTypeface(null, if (activeSeg) Typeface.BOLD else Typeface.NORMAL)
                }
                val match = segOptions.firstOrNull { it.first == selectedVal } ?: segOptions[0]
                tvP2pDesc.text = match.third
            }

            segOptions.forEachIndexed { idx, (modeVal, label, _) ->
                val tvSeg = TextView(activity).apply {
                    text = label
                    textSize = 12.5f
                    gravity = Gravity.CENTER
                    maxLines = 1
                    minHeight = (44 * dp).toInt()
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        val applied = app.setP2PMode(modeVal)
                        syncP2pSegs(applied)
                        Toast.makeText(
                            activity,
                            "直连策略：${GlobalMoreSheetHelper.p2pModeDisplayName(applied)}（立即生效）",
                            Toast.LENGTH_SHORT
                        ).show()
                        onP2PModeChanged()
                        p2pRefreshJob?.cancel()
                        p2pRefreshJob = scope.launch {
                            kotlinx.coroutines.delay(350L)
                            if (!sheetClosed &&
                                !activity.isFinishing &&
                                !activity.isDestroyed &&
                                app.currentHostEpoch() == reqTag.epoch &&
                                app.getActiveHostId() == reqTag.hostId
                            ) {
                                renderStatusAndDetailsRef?.invoke()
                            }
                        }
                    }
                }
                segViews.add(modeVal to tvSeg)
                segTrack.addView(
                    tvSeg,
                    LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                        if (idx > 0) marginStart = (3 * dp).toInt()
                    }
                )
            }
            syncP2pSegs(app.getP2PMode())
            p2pWrap.addView(segTrack, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            p2pWrap.addView(tvP2pDesc)
            body.addView(
                p2pWrap,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (10 * dp).toInt()
                }
            )
        }

        // Collapsible Technical Details Row (default collapsed)
        val detailsWrap = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            background = createRoundedBox(
                dp = dp,
                fillColor = ContextCompat.getColor(activity, R.color.bg_card),
                strokeColor = ContextCompat.getColor(activity, R.color.border_subtle),
                strokeWidthDp = 1f,
                cornerRadiusDp = 12f
            )
        }
        val detailsToggleRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (44 * dp).toInt()
            setPadding((14 * dp).toInt(), (8 * dp).toInt(), (14 * dp).toInt(), (8 * dp).toInt())
            background = createOpaqueRippleBox(
                dp = dp,
                fillColor = Color.TRANSPARENT,
                cornerRadiusDp = 12f,
                rippleColor = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
            )
            isClickable = true
            isFocusable = true
        }
        val tvDetailsSummary = TextView(activity).apply {
            text = "技术详情 · NAT / 设备 ID / 指纹 / 诊断日志"
            textSize = 12.5f
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val tvDetailsChevron = TextView(activity).apply {
            text = "▾"
            textSize = 13f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            setPadding((8 * dp).toInt(), 0, 0, 0)
        }
        detailsToggleRow.addView(tvDetailsSummary, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        detailsToggleRow.addView(tvDetailsChevron)
        detailsWrap.addView(detailsToggleRow)

        val detailsBody = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
            setPadding((14 * dp).toInt(), (2 * dp).toInt(), (14 * dp).toInt(), (10 * dp).toInt())
        }
        detailsWrap.addView(detailsBody)
        detailsToggleRow.setOnClickListener {
            detailsExpanded = !detailsExpanded
            detailsBody.visibility = if (detailsExpanded) View.VISIBLE else View.GONE
            tvDetailsChevron.text = if (detailsExpanded) "▴" else "▾"
        }
        body.addView(
            detailsWrap,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (14 * dp).toInt()
            }
        )

        // =========================================================================
        // Helper: Determine connection state & render Layer 1 + Layer 3 Details
        // =========================================================================
        fun isHostReachableNow(st: TsnetStatus): Boolean = when {
            app.isPairingInProgress && !app.hasServerConfigured() -> false
            active.mode == ConnectionMode.DIRECT -> lastFetchError.isBlank() && lastLoadedOk
            !TsnetBridge.loaded -> false
            else -> st.state == "running" && lastFetchError.isBlank()
        }

        fun resolveVisualState(st: TsnetStatus): HeroConnVisualState {
            val isRelayP2p = active.mode == ConnectionMode.RELAY &&
                st.state == "running" &&
                (st.transportPath == TsnetStatus.TRANSPORT_LAN_P2P || st.transportPath == TsnetStatus.TRANSPORT_WAN_P2P)
            return when {
                app.isPairingInProgress && !app.hasServerConfigured() -> HeroConnVisualState.CONNECTING
                active.mode == ConnectionMode.DIRECT -> when {
                    lastFetchError.isNotBlank() -> HeroConnVisualState.ERROR
                    lastLoadedOk -> HeroConnVisualState.DIRECT_ONLINE
                    else -> HeroConnVisualState.CONNECTING
                }
                !TsnetBridge.loaded -> HeroConnVisualState.ERROR
                st.state == "running" && lastFetchError.isNotBlank() -> HeroConnVisualState.ERROR
                st.state == "running" -> if (isRelayP2p || active.mode == ConnectionMode.TSNET) {
                    HeroConnVisualState.DIRECT_ONLINE
                } else {
                    HeroConnVisualState.RELAY_ONLINE
                }
                st.state == "pc_offline" || st.state == "stopped" -> HeroConnVisualState.OFFLINE
                st.state == "error" || st.state == "revoked" || st.state == "token_expired" ||
                    st.state == "needs_login" || st.state == "not_bound" || st.state == "unbound" -> HeroConnVisualState.ERROR
                else -> if (fromError) HeroConnVisualState.ERROR else HeroConnVisualState.CONNECTING
            }
        }

        fun addDetailKvRow(
            label: String,
            value: String,
            copyable: Boolean = false,
            copyValue: String = value
        ) {
            if (value.isBlank()) return
            val row = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                minimumHeight = if (copyable) (44 * dp).toInt() else (28 * dp).toInt()
                setPadding(0, (3 * dp).toInt(), 0, (3 * dp).toInt())
                if (copyable) {
                    background = createOpaqueRippleBox(
                        dp = dp,
                        fillColor = Color.TRANSPARENT,
                        cornerRadiusDp = 6f,
                        rippleColor = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
                    )
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                        cm.setPrimaryClip(ClipData.newPlainText(label, copyValue))
                        Toast.makeText(activity, "已复制$label", Toast.LENGTH_SHORT).show()
                    }
                }
            }
            val tvK = TextView(activity).apply {
                text = label
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            }
            val tvV = TextView(activity).apply {
                text = if (copyable) "$value  复制" else value
                textSize = 12f
                typeface = Typeface.MONOSPACE
                gravity = Gravity.END
                maxLines = 2
                ellipsize = TextUtils.TruncateAt.MIDDLE
                setTextColor(
                    ContextCompat.getColor(
                        activity,
                        if (copyable) R.color.accent_blue_text else R.color.text_secondary
                    )
                )
            }
            row.addView(tvK, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginEnd = (12 * dp).toInt()
            })
            row.addView(tvV, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            detailsBody.addView(row)
        }

        fun renderStatusAndDetails() {
            val st = app.getActiveTunnelStatus()
            val vState = resolveVisualState(st)
            val isRelayP2p = active.mode == ConnectionMode.RELAY &&
                st.state == "running" &&
                (st.transportPath == TsnetStatus.TRANSPORT_LAN_P2P || st.transportPath == TsnetStatus.TRANSPORT_WAN_P2P)
            val effectiveRtt = when {
                isRelayP2p && st.p2pRttMs > 0L -> st.p2pRttMs.coerceAtMost(Int.MAX_VALUE.toLong()).toInt()
                active.mode == ConnectionMode.RELAY && st.rttMs > 0 -> st.rttMs
                active.mode == ConnectionMode.TSNET && st.rttMs > 0 -> st.rttMs
                lastFetchRttMs > 0 -> lastFetchRttMs
                else -> 0
            }

            // Semantic palette matching connection_status_host_metrics_ui_design.md §3
            val palette = when (vState) {
                HeroConnVisualState.DIRECT_ONLINE -> HeroPalette(
                    if (night) "#0F241A" else "#F0FDF4",
                    if (night) "#1E4E34" else "#BBF7D0",
                    if (night) "#4ADE80" else "#15803D",
                    R.drawable.ic_signal_direct
                )
                HeroConnVisualState.RELAY_ONLINE, HeroConnVisualState.CONNECTING -> HeroPalette(
                    if (night) "#101D32" else "#EFF6FF",
                    if (night) "#1E3A5F" else "#BFDBFE",
                    if (night) "#60A5FA" else "#1D4ED8",
                    R.drawable.ic_fed_globe
                )
                HeroConnVisualState.OFFLINE -> HeroPalette(
                    if (night) "#1E293B" else "#F8FAFC",
                    if (night) "#334155" else "#E2E8F0",
                    if (night) "#94A3B8" else "#475569",
                    R.drawable.ic_host_pc
                )
                HeroConnVisualState.ERROR -> HeroPalette(
                    if (night) "#2B1418" else "#FEF2F2",
                    if (night) "#5C222B" else "#FECACA",
                    if (night) "#F87171" else "#B91C1C",
                    R.drawable.ic_fed_warn
                )
            }
            val bgColor = Color.parseColor(palette.bgHex)
            val borderColor = Color.parseColor(palette.borderHex)
            val accentColor = Color.parseColor(palette.accentHex)

            heroCard.background = createRoundedBox(dp, bgColor, borderColor, 1f, 14f)
            heroIconWrap.background = createRoundedBox(
                dp = dp,
                fillColor = ColorUtils.setAlphaComponent(accentColor, if (night) 40 else 28),
                cornerRadiusDp = 10f
            )
            ivHeroIcon.setImageResource(palette.iconRes)
            ivHeroIcon.imageTintList = ColorStateList.valueOf(accentColor)

            tvHeroTitle.setTextColor(accentColor)
            tvHeroSub.setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))

            tvHeroTitle.text = when (vState) {
                HeroConnVisualState.DIRECT_ONLINE -> if (active.mode == ConnectionMode.TSNET) "Tailscale 在线" else "直连在线"
                HeroConnVisualState.RELAY_ONLINE -> "中转在线"
                HeroConnVisualState.CONNECTING -> "正在建连"
                HeroConnVisualState.OFFLINE -> if (st.state == "pc_offline") "主机离线" else "未连接"
                HeroConnVisualState.ERROR -> "连接异常"
            }
            tvHeroSub.text = when (vState) {
                HeroConnVisualState.DIRECT_ONLINE -> when {
                    active.mode == ConnectionMode.RELAY && st.transportPath == TsnetStatus.TRANSPORT_LAN_P2P -> "局域网直连加速 · QUIC E2EE"
                    active.mode == ConnectionMode.RELAY -> "P2P 直连加速 · QUIC E2EE"
                    active.mode == ConnectionMode.TSNET -> "内置 Tailscale 加密网格"
                    else -> "局域网直连 (LAN)"
                }
                HeroConnVisualState.RELAY_ONLINE -> formatRelayTransportSubtitle(st)
                HeroConnVisualState.CONNECTING -> if (app.isPairingInProgress) "正在完成设备安全配对…" else "正在建立端到端加密通道…"
                HeroConnVisualState.OFFLINE -> if (st.state == "pc_offline") "电脑端当前未上线，等待主机恢复" else "加密通道尚未启动"
                HeroConnVisualState.ERROR -> when {
                    !TsnetBridge.loaded -> "内置隧道组件加载失败"
                    st.state == "revoked" -> "当前设备证书已被电脑吊销，请重新配对"
                    st.state == "token_expired" -> "中转通行证已过期，请续期或重新配对"
                    st.state == "needs_login" -> "需要完成 Tailscale 授权登录"
                    st.state == "not_bound" || st.state == "unbound" -> "主机未绑定到当前中转账号"
                    lastFetchError.isNotBlank() -> lastFetchError
                    st.lastError.isNotBlank() -> st.lastError
                    else -> "无法连接电脑端，请检查网络或重连"
                }
            }

            // Single right-side signal quality pill (eliminates 3x duplicate RTT/status)
            val (pillText, pillFg, pillBg) = when (vState) {
                HeroConnVisualState.DIRECT_ONLINE, HeroConnVisualState.RELAY_ONLINE -> {
                    when {
                        effectiveRtt <= 0 -> Triple("在线", accentColor, ColorUtils.setAlphaComponent(accentColor, if (night) 42 else 26))
                        effectiveRtt < 120 -> Triple(
                            "信号优 · ${effectiveRtt}ms",
                            Color.parseColor(if (night) "#4ADE80" else "#166534"),
                            ColorUtils.setAlphaComponent(Color.parseColor("#22C55E"), if (night) 42 else 26)
                        )
                        effectiveRtt < 350 -> Triple(
                            "信号中 · ${effectiveRtt}ms",
                            Color.parseColor(if (night) "#FBBF24" else "#92400E"),
                            ColorUtils.setAlphaComponent(Color.parseColor("#F59E0B"), if (night) 42 else 26)
                        )
                        else -> Triple(
                            "信号弱 · ${effectiveRtt}ms",
                            Color.parseColor(if (night) "#F87171" else "#B91C1C"),
                            ColorUtils.setAlphaComponent(Color.parseColor("#EF4444"), if (night) 42 else 26)
                        )
                    }
                }
                HeroConnVisualState.CONNECTING -> Triple("建连中", accentColor, ColorUtils.setAlphaComponent(accentColor, if (night) 42 else 26))
                HeroConnVisualState.OFFLINE -> Triple("离线", accentColor, ColorUtils.setAlphaComponent(accentColor, if (night) 36 else 22))
                HeroConnVisualState.ERROR -> Triple("异常", accentColor, ColorUtils.setAlphaComponent(accentColor, if (night) 42 else 26))
            }
            tvSignalPill.text = pillText
            tvSignalPill.setTextColor(pillFg)
            tvSignalPill.background = createRoundedBox(dp, pillBg, Color.TRANSPARENT, 0f, 999f)

            // Populate Layer 3 Technical Details
            detailsBody.removeAllViews()
            addDetailKvRow("连接模式", active.mode.displayName)
            when (active.mode) {
                ConnectionMode.RELAY -> {
                    val showNat = st.p2pNatType.isNotBlank() &&
                        !(st.p2pNatType == TsnetStatus.NAT_UNKNOWN && st.p2pStunServer.isBlank())
                    if (showNat) addDetailKvRow("NAT 类型", GlobalMoreSheetHelper.formatNatTypeLabel(st.p2pNatType))
                    if (st.p2pStunServer.isNotBlank()) addDetailKvRow("探测节点", st.p2pStunServer)
                    if (active.relayDeviceId.isNotBlank()) addDetailKvRow("设备 ID", active.relayDeviceId, copyable = true)
                    if (st.deviceFp.length >= 16) {
                        addDetailKvRow(
                            label = "手机指纹",
                            value = "${st.deviceFp.take(10)}...${st.deviceFp.takeLast(6)}",
                            copyable = true,
                            copyValue = st.deviceFp
                        )
                    }
                }
                ConnectionMode.TSNET -> {
                    if (st.tailscaleIp.isNotBlank()) addDetailKvRow("Tailscale IP", st.tailscaleIp, copyable = true)
                    if (active.tsTargetAddr.isNotBlank()) addDetailKvRow("目标地址", active.tsTargetAddr, copyable = true)
                }
                ConnectionMode.DIRECT -> {
                    if (active.directUrl.isNotBlank()) addDetailKvRow("目标地址", active.directUrl, copyable = true)
                }
            }
            val errDetail = lastFetchError.ifBlank { st.lastError }
            if (errDetail.isNotBlank()) {
                addDetailKvRow("最近错误", errDetail)
            }

            // Optional browser URL action inside technical details (zero bare emoji)
            val webTarget = AgyChatApp.resolveWebBrowserTarget(active)
            val webUrl = webTarget?.let { AgyChatApp.buildWebSessionUrl(it.baseUrl) }
            if (webTarget != null && webUrl != null) {
                val webRow = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    setPadding(0, (4 * dp).toInt(), 0, 0)
                }
                val btnCopyWeb = TextView(activity).apply {
                    text = if (webTarget.requiresSystemTailscale) "复制网页链接（需 Tailscale）" else "复制网页对话链接"
                    textSize = 12f
                    setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                    gravity = Gravity.CENTER_VERTICAL
                    minHeight = (44 * dp).toInt()
                    background = createOpaqueRippleBox(dp, Color.TRANSPARENT, cornerRadiusDp = 8f, rippleColor = ContextCompat.getColor(activity, R.color.fed_ripple_blue))
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        GlobalMoreSheetHelper.copyWebUrlWithHint(activity, webUrl, webTarget.requiresSystemTailscale)
                    }
                }
                webRow.addView(btnCopyWeb, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                if (!webTarget.requiresSystemTailscale) {
                    val btnOpenWeb = TextView(activity).apply {
                        text = "浏览器打开 ↗\uFE0E"
                        textSize = 12f
                        setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                        gravity = Gravity.CENTER
                        minHeight = (44 * dp).toInt()
                        setPadding((10 * dp).toInt(), 0, (2 * dp).toInt(), 0)
                        background = createOpaqueRippleBox(dp, Color.TRANSPARENT, cornerRadiusDp = 8f, rippleColor = ContextCompat.getColor(activity, R.color.fed_ripple_blue))
                        isClickable = true
                        isFocusable = true
                        setOnClickListener {
                            sheet.dismiss()
                            GlobalMoreSheetHelper.openExternalUrl(activity, webUrl)
                        }
                    }
                    webRow.addView(btnOpenWeb)
                }
                detailsBody.addView(webRow)
            }

            // Diagnostics link row inside technical details
            val btnDiagRow = TextView(activity).apply {
                text = "查看连接诊断日志 ›"
                textSize = 12.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                gravity = Gravity.CENTER_VERTICAL
                minHeight = (44 * dp).toInt()
                background = createOpaqueRippleBox(
                    dp = dp,
                    fillColor = Color.TRANSPARENT,
                    cornerRadiusDp = 8f,
                    rippleColor = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
                )
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    sheet.dismiss()
                    onOpenDiagLog()
                }
            }
            detailsBody.addView(btnDiagRow, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        }
        renderStatusAndDetailsRef = ::renderStatusAndDetails

        // =========================================================================
        // Helper: Render Layer 2 Host Metrics 4 States (disconnected / loading / loaded / error)
        // =========================================================================
        fun buildGaugeColumn(label: String, percent: Double, subtitle: String): LinearLayout {
            val tier = HostMetricsHelper.loadTier(percent)
            val valColor = metricValueColor(tier, night)
            val barColor = metricBarColor(tier, night)
            val trackColor = Color.parseColor(if (night) "#334155" else "#E2E8F0")

            return LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                setPadding((10 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt())
                background = createRoundedBox(
                    dp = dp,
                    fillColor = ContextCompat.getColor(activity, R.color.bg_card_tool),
                    cornerRadiusDp = 10f
                )

                addView(TextView(activity).apply {
                    text = label
                    textSize = 11.5f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                    maxLines = 1
                })
                addView(TextView(activity).apply {
                    text = HostMetricsHelper.formatPercent(percent)
                    textSize = 21f
                    setTypeface(null, Typeface.BOLD)
                    fontFeatureSettings = "tnum"
                    setTextColor(valColor)
                    setPadding(0, (2 * dp).toInt(), 0, (6 * dp).toInt())
                })

                // 6dp full-rounded progress track + fill bar
                val pctInt = HostMetricsHelper.progressInt(percent)
                val barFrame = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    background = createRoundedBox(dp, trackColor, Color.TRANSPARENT, 0f, 999f)
                }
                if (pctInt > 0) {
                    val fill = View(activity).apply {
                        background = createRoundedBox(dp, barColor, Color.TRANSPARENT, 0f, 999f)
                    }
                    barFrame.addView(fill, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.MATCH_PARENT, pctInt.toFloat()))
                }
                if (pctInt < 100) {
                    barFrame.addView(View(activity), LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.MATCH_PARENT, (100 - pctInt).toFloat()))
                }
                addView(
                    barFrame,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (6 * dp).toInt()).apply {
                        bottomMargin = (7 * dp).toInt()
                    }
                )

                addView(TextView(activity).apply {
                    text = subtitle
                    textSize = 11f
                    fontFeatureSettings = "tnum"
                    setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                })
            }
        }

        fun renderMetricsDisconnected() {
            stopSkeletonAnim()
            isMetricsLoading = false
            btnMetricsRefresh.visibility = View.GONE
            tvMetricsMeta.text = ""
            tvMetricsMeta.visibility = View.INVISIBLE
            metricsBodyContainer.removeAllViews()
            metricsBodyContainer.addView(TextView(activity).apply {
                text = "主机未连接 · 恢复连接后可查看实时资源"
                textSize = 12f
                gravity = Gravity.CENTER
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                background = createRoundedBox(
                    dp = dp,
                    fillColor = Color.TRANSPARENT,
                    strokeColor = ContextCompat.getColor(activity, R.color.border_subtle),
                    strokeWidthDp = 1f,
                    cornerRadiusDp = 10f,
                    dashed = true
                )
                setPadding((12 * dp).toInt(), (14 * dp).toInt(), (12 * dp).toInt(), (14 * dp).toInt())
            })
        }

        fun renderMetricsLoading() {
            stopSkeletonAnim()
            isMetricsLoading = true
            btnMetricsRefresh.visibility = View.VISIBLE
            btnMetricsRefresh.text = "获取中…"
            btnMetricsRefresh.isEnabled = false
            btnMetricsRefresh.alpha = 0.55f
            metricsBodyContainer.removeAllViews()

            val skelColor = Color.parseColor(if (night) "#334155" else "#E2E8F0")
            val row = LinearLayout(activity).apply { orientation = LinearLayout.HORIZONTAL }
            for (idx in 0 until 2) {
                val col = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    setPadding((10 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt())
                    background = createRoundedBox(
                        dp = dp,
                        fillColor = ContextCompat.getColor(activity, R.color.bg_card_tool),
                        cornerRadiusDp = 10f
                    )
                    addView(TextView(activity).apply {
                        text = if (idx == 0) "CPU 使用率" else "内存使用率"
                        textSize = 11.5f
                        setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                    })
                    addView(View(activity).apply {
                        background = createRoundedBox(dp, skelColor, Color.TRANSPARENT, 0f, 6f)
                    }, LinearLayout.LayoutParams((56 * dp).toInt(), (22 * dp).toInt()).apply {
                        topMargin = (6 * dp).toInt()
                        bottomMargin = (8 * dp).toInt()
                    })
                    addView(View(activity).apply {
                        background = createRoundedBox(dp, skelColor, Color.TRANSPARENT, 0f, 999f)
                    }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (6 * dp).toInt()).apply {
                        bottomMargin = (8 * dp).toInt()
                    })
                    addView(View(activity).apply {
                        background = createRoundedBox(dp, skelColor, Color.TRANSPARENT, 0f, 4f)
                    }, LinearLayout.LayoutParams((84 * dp).toInt(), (11 * dp).toInt()))
                }
                row.addView(col, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    if (idx == 0) marginEnd = (8 * dp).toInt()
                })
            }
            metricsBodyContainer.addView(row)
            metricsBodyContainer.addView(TextView(activity).apply {
                text = "正在按需采样主机资源…"
                textSize = 11f
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                setPadding((2 * dp).toInt(), (8 * dp).toInt(), 0, 0)
            })
            skeletonAnim = ObjectAnimator.ofFloat(row, View.ALPHA, 1f, 0.45f).apply {
                duration = 700L
                repeatCount = ValueAnimator.INFINITE
                repeatMode = ValueAnimator.REVERSE
                start()
            }
        }

        lateinit var triggerMetricsFetch: (Boolean) -> Unit

        fun renderMetricsLoaded(m: HostMetrics) {
            stopSkeletonAnim()
            isMetricsLoading = false
            btnMetricsRefresh.visibility = View.VISIBLE
            btnMetricsRefresh.text = "刷新"
            btnMetricsRefresh.isEnabled = true
            btnMetricsRefresh.alpha = 1f
            metricsBodyContainer.removeAllViews()

            val metaStr = HostMetricsHelper.formatVersionAndSessions(m.serverVersion, m.liveSessionsCount)
            if (metaStr.isNotEmpty()) {
                tvMetricsMeta.text = metaStr
                tvMetricsMeta.visibility = View.VISIBLE
            } else {
                tvMetricsMeta.text = ""
                tvMetricsMeta.visibility = View.INVISIBLE
            }

            val row = LinearLayout(activity).apply { orientation = LinearLayout.HORIZONTAL }
            val cpuCol = buildGaugeColumn(
                label = "CPU 使用率",
                percent = m.cpuPercent,
                subtitle = HostMetricsHelper.formatCpuSubtitle(m.cpuCores, m.uptimeSec)
            )
            val memCol = buildGaugeColumn(
                label = "内存使用率",
                percent = m.memPercent,
                subtitle = HostMetricsHelper.formatMemPair(m.memUsedBytes, m.memTotalBytes)
            )
            row.addView(cpuCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (8 * dp).toInt()
            })
            row.addView(memCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            metricsBodyContainer.addView(row)

            val osArch = HostMetricsHelper.formatOsArch(m.hostOs, m.arch)
            val footerText = if (osArch.isNotEmpty()) {
                "刚刚采集 · 仅打开面板时按需获取 · $osArch"
            } else {
                "刚刚采集 · 仅打开面板时按需获取"
            }
            metricsBodyContainer.addView(TextView(activity).apply {
                text = footerText
                textSize = 11f
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                setPadding((2 * dp).toInt(), (8 * dp).toInt(), 0, 0)
            })
        }

        fun renderMetricsError(message: String, isLegacyUnsupported: Boolean) {
            stopSkeletonAnim()
            isMetricsLoading = false
            btnMetricsRefresh.visibility = if (isLegacyUnsupported) View.GONE else View.VISIBLE
            btnMetricsRefresh.text = "刷新"
            btnMetricsRefresh.isEnabled = true
            btnMetricsRefresh.alpha = 1f
            metricsBodyContainer.removeAllViews()

            val errRow = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                background = createRoundedBox(
                    dp = dp,
                    fillColor = ContextCompat.getColor(activity, R.color.bg_card_tool),
                    cornerRadiusDp = 10f
                )
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt())
            }
            val tvMsg = TextView(activity).apply {
                text = if (isLegacyUnsupported) {
                    "电脑端版本暂不支持资源采集，升级服务端即可查看"
                } else {
                    "暂无法获取主机状态（$message）"
                }
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setLineSpacing(0f, 1.25f)
            }
            errRow.addView(tvMsg, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            if (!isLegacyUnsupported) {
                val btnRetry = TextView(activity).apply {
                    text = "重试"
                    textSize = 12.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    setPadding((12 * dp).toInt(), 0, (8 * dp).toInt(), 0)
                    background = createOpaqueRippleBox(
                        dp = dp,
                        fillColor = Color.TRANSPARENT,
                        cornerRadiusDp = 8f,
                        rippleColor = ContextCompat.getColor(activity, R.color.fed_ripple_blue)
                    )
                    isClickable = true
                    isFocusable = true
                    setOnClickListener { triggerMetricsFetch(true) }
                }
                errRow.addView(btnRetry)
            }
            metricsBodyContainer.addView(errRow)
        }

        triggerMetricsFetch = { manual ->
            val stNow = app.getActiveTunnelStatus()
            if (!isHostReachableNow(stNow)) {
                renderMetricsDisconnected()
            } else {
                val nowElapsed = SystemClock.elapsedRealtime()
                if (!manual || HostMetricsHelper.canTriggerManualRefresh(lastManualRefreshAtMs, nowElapsed, isMetricsLoading)) {
                    if (manual) lastManualRefreshAtMs = nowElapsed
                    metricsJob?.cancel()
                    renderMetricsLoading()
                    metricsJob = scope.launch {
                        try {
                            val result = app.api.fetchHostMetrics(reqTag)
                            if (sheetClosed || activity.isFinishing || activity.isDestroyed ||
                                app.currentHostEpoch() != reqTag.epoch || app.getActiveHostId() != reqTag.hostId
                            ) {
                                return@launch
                            }
                            when (result) {
                                is HostMetricsFetchResult.Ok -> renderMetricsLoaded(result.metrics)
                                is HostMetricsFetchResult.UnsupportedLegacy -> renderMetricsError("", isLegacyUnsupported = true)
                                is HostMetricsFetchResult.Error -> renderMetricsError(result.message, isLegacyUnsupported = false)
                            }
                        } catch (e: CancellationException) {
                            throw e
                        } catch (t: Throwable) {
                            if (t is HostSwitchingException) return@launch
                            if (!sheetClosed && !activity.isFinishing && !activity.isDestroyed) {
                                renderMetricsError(t.message?.take(60) ?: "请求异常", isLegacyUnsupported = false)
                            }
                        }
                    }
                }
            }
        }

        btnMetricsRefresh.setOnClickListener { triggerMetricsFetch(true) }

        // =========================================================================
        // Layer 4: Minimal Single-Row 2-Button Footer + Error Quick Links
        // =========================================================================
        val initialVisualState = resolveVisualState(app.getActiveTunnelStatus())
        val isErrorMode = fromError || initialVisualState == HeroConnVisualState.ERROR

        val footerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val btnSettings = MaterialButton(
            activity,
            null,
            com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "连接设置"
            textSize = 13.5f
            minHeight = (48 * dp).toInt()
            insetTop = 0
            insetBottom = 0
            setOnClickListener {
                sheet.dismiss()
                onOpenHostSettings()
            }
        }
        val btnReconnect = MaterialButton(activity).apply {
            text = if (isErrorMode) "立即重连" else "重新连接"
            textSize = 13.5f
            minHeight = (48 * dp).toInt()
            insetTop = 0
            insetBottom = 0
            setOnClickListener {
                sheet.dismiss()
                onReconnect()
            }
        }
        footerRow.addView(
            btnSettings,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (10 * dp).toInt() }
        )
        footerRow.addView(
            btnReconnect,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.15f)
        )
        body.addView(footerRow)

        // W3-B DoctorEngine 5-Item Health Self-Check & Auto-Fix entry
        val doctorAccentFg = ContextCompat.getColor(activity, R.color.accent_blue_text)
        val btnDoctorCheck = MaterialButton(
            activity,
            null,
            com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "运行全面自检与自愈"
            textSize = 13f
            minHeight = (44 * dp).toInt()
            insetTop = 0
            insetBottom = 0
            setTextColor(doctorAccentFg)
            setIconResource(R.drawable.ic_doctor_shield)
            iconTint = ColorStateList.valueOf(doctorAccentFg)
            iconSize = (16 * dp).toInt()
            iconPadding = (6 * dp).toInt()
            setOnClickListener {
                sheet.dismiss()
                Wave3DoctorSheetHelper.show(activity, scope, initialRefresh = true)
            }
        }
        body.addView(
            btnDoctorCheck,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (8 * dp).toInt()
            }
        )

        if (isErrorMode) {
            val quickLinks = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER
                setPadding(0, (4 * dp).toInt(), 0, 0)
            }
            val linkScan = TextView(activity).apply {
                text = "扫码重新配对"
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                setPadding((10 * dp).toInt(), 0, (10 * dp).toInt(), 0)
                background = createOpaqueRippleBox(dp, Color.TRANSPARENT, cornerRadiusDp = 8f, rippleColor = ContextCompat.getColor(activity, R.color.fed_ripple_blue))
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    sheet.dismiss()
                    onScanRepair()
                }
            }
            val sep = TextView(activity).apply {
                text = "·"
                textSize = 13f
                setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            }
            val linkDiag = TextView(activity).apply {
                text = "查看诊断日志"
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                setPadding((10 * dp).toInt(), 0, (10 * dp).toInt(), 0)
                background = createOpaqueRippleBox(dp, Color.TRANSPARENT, cornerRadiusDp = 8f, rippleColor = ContextCompat.getColor(activity, R.color.fed_ripple_blue))
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    sheet.dismiss()
                    onOpenDiagLog()
                }
            }
            quickLinks.addView(linkScan)
            quickLinks.addView(sep)
            quickLinks.addView(linkDiag)
            body.addView(quickLinks)
        }

        // Initial render + strict one-shot on-demand metrics fetch (ONLY if connected)
        renderStatusAndDetails()
        if (isHostReachableNow(app.getActiveTunnelStatus())) {
            triggerMetricsFetch(false)
        } else {
            renderMetricsDisconnected()
        }

        val maxH = (activity.resources.displayMetrics.heightPixels * 0.80f).toInt()
        val scroll = MaxHeightScrollView(activity, maxH).apply {
            isVerticalScrollBarEnabled = false
            addView(body)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        sheet.setContentView(root)
        if (!ThemeHelper.safeShowSheet(activity, sheet)) {
            metricsJob?.cancel()
            stopSkeletonAnim()
            return null
        }
        return sheet
    }
}
