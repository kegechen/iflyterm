package io.qzz.ifly.agychat.voice

import android.app.Activity
import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable
import android.media.AudioDeviceInfo
import android.media.AudioManager
import android.os.Build
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.LinearLayout
import android.widget.TextView
import androidx.core.view.WindowInsetsControllerCompat
import com.google.android.material.bottomsheet.BottomSheetBehavior
import com.google.android.material.bottomsheet.BottomSheetDialog
import io.qzz.ifly.agychat.MaxHeightScrollView
import io.qzz.ifly.agychat.R
import io.qzz.ifly.agychat.ThemeHelper
import java.lang.ref.WeakReference

/**
 * Custom dark Material BottomSheet for selecting voice call audio Output (扬声器/耳机/听筒)
 * and Input (耳机麦克风/手机麦克风). Never uses native AlertDialog or PopupMenu.
 */
object VoiceAudioRouteSheet {

    private var activeDialogRef: WeakReference<BottomSheetDialog>? = null

    fun dismissIfShowing() {
        val dlg = activeDialogRef?.get()
        activeDialogRef = null
        if (dlg != null && dlg.isShowing) {
            runCatching { dlg.dismiss() }
        }
    }

    fun hasAnyExternalHeadset(context: Context): Boolean {
        val st = VoiceSessionService.state.value
        if (st.bluetoothHeadsetAvailable || st.wiredHeadsetAvailable) return true
        val am = context.getSystemService(Context.AUDIO_SERVICE) as? AudioManager ?: return false
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            val comm = runCatching { am.availableCommunicationDevices }.getOrDefault(emptyList())
            if (comm.any {
                    it.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                        it.type == AudioDeviceInfo.TYPE_BLE_HEADSET ||
                        it.type == AudioDeviceInfo.TYPE_WIRED_HEADSET ||
                        it.type == AudioDeviceInfo.TYPE_WIRED_HEADPHONES ||
                        it.type == AudioDeviceInfo.TYPE_USB_HEADSET
                }
            ) {
                return true
            }
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
            val outs = runCatching { am.getDevices(AudioManager.GET_DEVICES_OUTPUTS) }.getOrNull().orEmpty()
            return outs.any {
                it.type == AudioDeviceInfo.TYPE_BLUETOOTH_A2DP ||
                    it.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                    (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S && it.type == AudioDeviceInfo.TYPE_BLE_HEADSET) ||
                    it.type == AudioDeviceInfo.TYPE_WIRED_HEADSET ||
                    it.type == AudioDeviceInfo.TYPE_WIRED_HEADPHONES ||
                    it.type == AudioDeviceInfo.TYPE_USB_HEADSET
            }
        }
        return false
    }

    fun show(context: Context, scrollToBargeIn: Boolean = false): BottomSheetDialog? {
        val act = context as? Activity
        if (act != null && (act.isFinishing || act.isDestroyed)) return null
        val st = VoiceSessionService.state.value
        if (!st.running) return null

        dismissIfShowing()

        val dialog = BottomSheetDialog(context, R.style.ThemeOverlay_TailTerm_BottomSheet)
        val density = context.resources.displayMetrics.density
        fun dp(v: Int): Int = (v * density).toInt()

        val root = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            background = GradientDrawable().apply {
                setColor(0xFF0F172A.toInt())
                cornerRadii = floatArrayOf(
                    dp(22).toFloat(), dp(22).toFloat(),
                    dp(22).toFloat(), dp(22).toFloat(),
                    0f, 0f, 0f, 0f
                )
            }
            setPadding(dp(20), dp(14), dp(20), dp(26))
        }

        // Top drag handle
        val handle = View(context).apply {
            background = GradientDrawable().apply {
                setColor(0xFF334155.toInt())
                cornerRadius = dp(3).toFloat()
            }
        }
        root.addView(
            handle,
            LinearLayout.LayoutParams(dp(40), dp(4)).apply {
                gravity = Gravity.CENTER_HORIZONTAL
                bottomMargin = dp(14)
            }
        )

        val titleView = TextView(context).apply {
            text = "通话音频输入 / 输出"
            setTextColor(Color.WHITE)
            textSize = 17f
            setTypeface(null, Typeface.BOLD)
        }
        root.addView(titleView)

        val subtitleView = TextView(context).apply {
            text = "可分别选择耳机或机身作为扬声器输出与麦克风输入"
            setTextColor(0xFF94A3B8.toInt())
            textSize = 12.5f
            setPadding(0, dp(4), 0, dp(14))
        }
        root.addView(subtitleView)

        val scrollContent = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
        }

        fun addSectionTitle(label: String, topMarginDp: Int = 0): TextView {
            val tv = TextView(context).apply {
                text = label
                setTextColor(0xFF38BDF8.toInt())
                textSize = 12.5f
                setTypeface(null, Typeface.BOLD)
                setPadding(dp(2), dp(topMarginDp), 0, dp(8))
            }
            scrollContent.addView(tv)
            return tv
        }

        fun addOptionRow(
            title: String,
            desc: String,
            selected: Boolean,
            accentColor: Int = 0xFF38BDF8.toInt(),
            onClick: () -> Unit
        ) {
            val row = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                isClickable = true
                isFocusable = true
                background = RippleDrawable(
                    ColorStateList.valueOf(0x33FFFFFF),
                    GradientDrawable().apply {
                        setColor(if (selected) 0xFF172554.toInt() else 0xFF1E293B.toInt())
                        cornerRadius = dp(14).toFloat()
                        setStroke(dp(1), if (selected) accentColor else 0xFF334155.toInt())
                    },
                    GradientDrawable().apply {
                        setColor(Color.WHITE)
                        cornerRadius = dp(14).toFloat()
                    }
                )
                setPadding(dp(14), dp(12), dp(14), dp(12))
                setOnClickListener {
                    onClick()
                    dialog.dismiss()
                }
            }

            val textCol = LinearLayout(context).apply {
                orientation = LinearLayout.VERTICAL
            }
            val tvTitle = TextView(context).apply {
                text = title
                setTextColor(if (selected) Color.WHITE else 0xFFE2E8F0.toInt())
                textSize = 14.5f
                setTypeface(null, if (selected) Typeface.BOLD else Typeface.NORMAL)
            }
            val tvDesc = TextView(context).apply {
                text = desc
                setTextColor(0xFF94A3B8.toInt())
                textSize = 12f
                setPadding(0, dp(2), 0, 0)
            }
            textCol.addView(tvTitle)
            textCol.addView(tvDesc)
            row.addView(textCol, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))

            val badge = TextView(context).apply {
                text = if (selected) "当前使用" else "切换"
                setTextColor(if (selected) 0xFF0F172A.toInt() else 0xFF94A3B8.toInt())
                textSize = 11.5f
                setTypeface(null, if (selected) Typeface.BOLD else Typeface.NORMAL)
                background = GradientDrawable().apply {
                    setColor(if (selected) accentColor else 0xFF0F172A.toInt())
                    cornerRadius = dp(10).toFloat()
                }
                setPadding(dp(10), dp(4), dp(10), dp(4))
            }
            row.addView(badge, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                marginStart = dp(10)
            })

            scrollContent.addView(
                row,
                LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = dp(8)
                }
            )
        }

        val am = context.getSystemService(Context.AUDIO_SERVICE) as? AudioManager
        var btAvail = st.bluetoothHeadsetAvailable
        var btName = st.bluetoothHeadsetName
        var wiredAvail = st.wiredHeadsetAvailable
        var wiredHasMic = st.wiredHeadsetHasMic
        if (am != null) {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                val comm = runCatching { am.availableCommunicationDevices }.getOrDefault(emptyList())
                comm.firstOrNull {
                    it.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO || it.type == AudioDeviceInfo.TYPE_BLE_HEADSET
                }?.let {
                    btAvail = true
                    if (btName.isBlank()) btName = it.productName?.toString()?.trim().orEmpty().take(24)
                }
                if (comm.any {
                        it.type == AudioDeviceInfo.TYPE_WIRED_HEADSET ||
                            it.type == AudioDeviceInfo.TYPE_WIRED_HEADPHONES ||
                            it.type == AudioDeviceInfo.TYPE_USB_HEADSET
                    }
                ) wiredAvail = true
            }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
                val outs = runCatching { am.getDevices(AudioManager.GET_DEVICES_OUTPUTS) }.getOrNull().orEmpty()
                outs.firstOrNull {
                    it.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                        (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S && it.type == AudioDeviceInfo.TYPE_BLE_HEADSET)
                }?.let {
                    btAvail = true
                    if (btName.isBlank()) btName = it.productName?.toString()?.trim().orEmpty().take(24)
                }
                if (outs.any {
                        it.type == AudioDeviceInfo.TYPE_WIRED_HEADSET ||
                            it.type == AudioDeviceInfo.TYPE_WIRED_HEADPHONES ||
                            it.type == AudioDeviceInfo.TYPE_USB_HEADSET
                    }
                ) wiredAvail = true
                val ins = runCatching { am.getDevices(AudioManager.GET_DEVICES_INPUTS) }.getOrNull().orEmpty()
                if (ins.any { it.type == AudioDeviceInfo.TYPE_WIRED_HEADSET || it.type == AudioDeviceInfo.TYPE_USB_HEADSET }) {
                    wiredHasMic = true
                }
            }
        }
        val btDisplay = btName.ifBlank { "蓝牙耳机" }

        // --- Section 1: Output (扬声器输出) ---
        addSectionTitle("扬声器输出（听声音）", topMarginDp = 0)
        if (btAvail) {
            addOptionRow(
                title = "蓝牙高音质听播 · 手机麦（推荐）",
                desc = "蓝牙高清立体声播报 + 手机麦克风收音，避免蓝牙通话模式音质发闷",
                selected = st.bluetoothA2dpMode && st.audioOutputRoute == VoiceSessionService.AudioOutputRoute.BLUETOOTH,
                accentColor = 0xFF34D399.toInt()
            ) {
                VoiceSessionService.sendCommand(context, VoiceSessionService.ACTION_SET_BT_A2DP_DECOUPLED) {
                    putExtra(VoiceSessionService.EXTRA_ENABLED, true)
                }
            }
            addOptionRow(
                title = "蓝牙耳机全通道 · $btDisplay",
                desc = "通过蓝牙耳机同步播放与收音（标准通话模式）",
                selected = !st.bluetoothA2dpMode && st.audioOutputRoute == VoiceSessionService.AudioOutputRoute.BLUETOOTH,
                accentColor = 0xFF38BDF8.toInt()
            ) {
                VoiceSessionService.sendCommand(context, VoiceSessionService.ACTION_SET_BT_A2DP_DECOUPLED) {
                    putExtra(VoiceSessionService.EXTRA_ENABLED, false)
                }
                VoiceSessionService.sendCommand(context, VoiceSessionService.ACTION_SET_AUDIO_OUTPUT) {
                    putExtra(VoiceSessionService.EXTRA_AUDIO_ROUTE, VoiceSessionService.ROUTE_BLUETOOTH)
                }
            }
        }
        if (wiredAvail) {
            addOptionRow(
                title = "有线 / USB 耳机",
                desc = "通过有线耳机播放助手语音",
                selected = st.audioOutputRoute == VoiceSessionService.AudioOutputRoute.WIRED,
                accentColor = 0xFF14B8A6.toInt()
            ) {
                VoiceSessionService.sendCommand(context, VoiceSessionService.ACTION_SET_AUDIO_OUTPUT) {
                    putExtra(VoiceSessionService.EXTRA_AUDIO_ROUTE, VoiceSessionService.ROUTE_WIRED)
                }
            }
        }
        addOptionRow(
            title = "扬声器免提",
            desc = "通过手机外放扬声器播报（支持硬件回声消除）",
            selected = st.audioOutputRoute == VoiceSessionService.AudioOutputRoute.SPEAKER,
            accentColor = 0xFF60A5FA.toInt()
        ) {
            VoiceSessionService.sendCommand(context, VoiceSessionService.ACTION_SET_AUDIO_OUTPUT) {
                putExtra(VoiceSessionService.EXTRA_AUDIO_ROUTE, VoiceSessionService.ROUTE_SPEAKER)
            }
        }
        addOptionRow(
            title = "手机听筒",
            desc = "贴耳私密接听模式",
            selected = st.audioOutputRoute == VoiceSessionService.AudioOutputRoute.EARPIECE,
            accentColor = 0xFFA78BFA.toInt()
        ) {
            VoiceSessionService.sendCommand(context, VoiceSessionService.ACTION_SET_AUDIO_OUTPUT) {
                putExtra(VoiceSessionService.EXTRA_AUDIO_ROUTE, VoiceSessionService.ROUTE_EARPIECE)
            }
        }

        // --- Section 2: Input (麦克风输入) ---
        addSectionTitle("麦克风输入（收音）", topMarginDp = 8)
        if (btAvail) {
            addOptionRow(
                title = "蓝牙耳机麦克风 · $btDisplay",
                desc = "使用蓝牙耳机收音（Android 通话链路同步启用蓝牙耳机输出）",
                selected = st.audioInputRoute == VoiceSessionService.AudioInputRoute.BLUETOOTH,
                accentColor = 0xFF38BDF8.toInt()
            ) {
                VoiceSessionService.sendCommand(context, VoiceSessionService.ACTION_SET_AUDIO_INPUT) {
                    putExtra(VoiceSessionService.EXTRA_AUDIO_ROUTE, VoiceSessionService.ROUTE_BLUETOOTH)
                }
            }
        }
        if (wiredHasMic) {
            addOptionRow(
                title = "有线 / USB 耳机麦克风",
                desc = "使用有线耳机自带麦克风收音",
                selected = st.audioInputRoute == VoiceSessionService.AudioInputRoute.WIRED,
                accentColor = 0xFF14B8A6.toInt()
            ) {
                VoiceSessionService.sendCommand(context, VoiceSessionService.ACTION_SET_AUDIO_INPUT) {
                    putExtra(VoiceSessionService.EXTRA_AUDIO_ROUTE, VoiceSessionService.ROUTE_WIRED)
                }
            }
        }
        addOptionRow(
            title = "手机麦克风",
            desc = "使用手机机身麦克风收音（耳机风噪大时可切回手机麦）",
            selected = st.audioInputRoute == VoiceSessionService.AudioInputRoute.PHONE_MIC,
            accentColor = 0xFF34D399.toInt()
        ) {
            VoiceSessionService.sendCommand(context, VoiceSessionService.ACTION_SET_AUDIO_INPUT) {
                putExtra(VoiceSessionService.EXTRA_AUDIO_ROUTE, VoiceSessionService.ROUTE_PHONE_MIC)
            }
        }

        // --- Section 3: Anchor B — Barge-in & Voiceprint Quick Controls ---
        val vpSupported = VoicePluginProvider.isSupportedInBuild()
        val anchorBHeaderView = addSectionTitle(
            if (vpSupported) "播报防打断与声纹" else "播报防打断",
            topMarginDp = 8
        )
        val isOpenRoute = st.bluetoothA2dpMode ||
            st.audioOutputRoute == VoiceSessionService.AudioOutputRoute.SPEAKER ||
            VoiceModelPluginStore.isDrivingBlindMode(context)
        val acousticHint = if (isOpenRoute) {
            if (vpSupported) {
                "外放或车机场景易受环境声干扰，推荐防误触档或开启本人声纹保护"
            } else {
                "外放或车机场景易受环境声干扰，推荐防误触档或禁止语音打断"
            }
        } else {
            "当前为贴耳私密通道，可放心使用均衡打断灵敏度"
        }
        scrollContent.addView(TextView(context).apply {
            text = acousticHint
            textSize = 12f
            setTextColor(0xFF94A3B8.toInt())
            setLineSpacing(0f, 1.3f)
            setPadding(dp(4), 0, dp(4), dp(8))
        })

        val darkSwitchStates = arrayOf(
            intArrayOf(android.R.attr.state_checked),
            intArrayOf()
        )
        val darkTrackColors = ColorStateList(darkSwitchStates, intArrayOf(0xFF2563EB.toInt(), 0xFF334155.toInt()))
        val darkThumbColors = ColorStateList(darkSwitchStates, intArrayOf(Color.WHITE, 0xFFCBD5E1.toInt()))
        val darkTrackDecorColors = ColorStateList(darkSwitchStates, intArrayOf(Color.TRANSPARENT, 0xFF64748B.toInt()))

        fun darkCardRippleBg(): RippleDrawable {
            val content = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = dp(12).toFloat()
                setColor(0xFF182438.toInt())
                setStroke(dp(1), 0xFF24344D.toInt())
            }
            val mask = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = dp(12).toFloat()
                setColor(Color.WHITE)
            }
            return RippleDrawable(ColorStateList.valueOf(0x3360A5FA), content, mask)
        }

        fun addToggleCardRow(
            title: String,
            desc: String,
            checked: Boolean,
            onToggled: (Boolean, TextView) -> Unit
        ): Pair<LinearLayout, TextView> {
            val row = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                minimumHeight = dp(52)
                background = darkCardRippleBg()
                isClickable = true
                isFocusable = true
                contentDescription = "$title，${if (checked) "已开启" else "已关闭"}"
                setPadding(dp(12), dp(8), dp(10), dp(8))
            }
            val textCol = LinearLayout(context).apply {
                orientation = LinearLayout.VERTICAL
                setPaddingRelative(0, 0, dp(10), 0)
            }
            textCol.addView(TextView(context).apply {
                text = title
                textSize = 13.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(0xFFE2E8F0.toInt())
            })
            val tvDesc = TextView(context).apply {
                text = desc
                textSize = 11.5f
                setTextColor(0xFF94A3B8.toInt())
                setPadding(0, dp(2), 0, 0)
            }
            textCol.addView(tvDesc)
            val sw = com.google.android.material.materialswitch.MaterialSwitch(context).apply {
                isChecked = checked
                isClickable = false
                isFocusable = false
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                trackTintList = darkTrackColors
                thumbTintList = darkThumbColors
                trackDecorationTintList = darkTrackDecorColors
                setOnCheckedChangeListener { _, isNow ->
                    row.contentDescription = "$title，${if (isNow) "已开启" else "已关闭"}"
                    onToggled(isNow, tvDesc)
                }
            }
            row.setOnClickListener { sw.toggle() }
            row.addView(textCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            row.addView(sw)
            scrollContent.addView(
                row,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = dp(8)
                }
            )
            return row to tvDesc
        }

        val bargeInOnNow = VoiceModelPluginStore.isAutoBargeInEnabled(context)
        var vpRowRef: LinearLayout? = null
        var vpDescRef: TextView? = null
        val vpNormalDesc = "仅本人声音可打断播报，自动过滤导航与旁人说话"
        val vpPausedDesc = "已随禁止打断暂停 · 恢复打断后自动生效"

        addToggleCardRow(
            title = "禁止语音打断播报",
            desc = if (bargeInOnNow) "开启后播报期不再响应语音打断，仅支持手动或按键打断" else "已关闭语音打断，播报期间 0 误触",
            checked = !bargeInOnNow
        ) { forbidNow, tvDesc ->
            VoiceModelPluginStore.setAutoBargeInEnabled(context, !forbidNow)
            VoiceSessionService.sendCommand(context, VoiceSessionService.ACTION_REFRESH_PREFS)
            tvDesc.text = if (forbidNow) {
                "已关闭语音打断，播报期间 0 误触"
            } else {
                "开启后播报期不再响应语音打断，仅支持手动或按键打断"
            }
            vpRowRef?.alpha = if (forbidNow) 0.72f else 1f
            vpDescRef?.text = if (forbidNow) vpPausedDesc else vpNormalDesc
        }

        if (vpSupported) {
            val enrolledCount = VoiceprintStore.enrolledSampleCount(context)
            val modelReady = VoiceModelPluginStore.isSpeakerModelInstalled(context)
            if (modelReady && enrolledCount >= VoiceprintMatcher.MIN_ENROLL_SAMPLES) {
                val (rowVp, descVp) = addToggleCardRow(
                    title = "仅本人可打断播报（$enrolledCount 句）",
                    desc = if (bargeInOnNow) vpNormalDesc else vpPausedDesc,
                    checked = VoiceModelPluginStore.isVoiceprintEnabled(context)
                ) { enabledNow, _ ->
                    VoiceModelPluginStore.setVoiceprintEnabled(context, enabledNow)
                    VoiceSessionService.sendCommand(context, VoiceSessionService.ACTION_REFRESH_PREFS)
                }
                rowVp.alpha = if (bargeInOnNow) 1f else 0.72f
                vpRowRef = rowVp
                vpDescRef = descVp

                val speakerFilterPrefOn = VoiceModelPluginStore.isVoiceprintSpeakerFilterEnabled(context)
                val speakerFilterBypassed = st.speakerFilterSessionBypassed
                val speakerFilterCheckedNow = speakerFilterPrefOn && !speakerFilterBypassed
                val speakerFilterInitialDesc = when {
                    speakerFilterBypassed -> "本次通话已临时暂停 · 开启可立即恢复"
                    speakerFilterPrefOn -> "聆听阶段仅响应本人声音，自动忽略旁人说话"
                    else -> "开启后仅响应本人声音，极短口令或强噪自动放行"
                }
                val (_, descSf) = addToggleCardRow(
                    title = "仅本人可语音对话",
                    desc = speakerFilterInitialDesc,
                    checked = speakerFilterCheckedNow
                ) { enabledNow, tvDesc ->
                    VoiceModelPluginStore.setVoiceprintSpeakerFilterEnabled(context, enabledNow)
                    VoiceSessionService.sendCommand(context, VoiceSessionService.ACTION_REFRESH_PREFS)
                    tvDesc.text = if (enabledNow) {
                        "聆听阶段仅响应本人声音，自动忽略旁人说话"
                    } else {
                        "开启后仅响应本人声音，极短口令或强噪自动放行"
                    }
                    tvDesc.setTextColor(0xFF94A3B8.toInt())
                }
                if (speakerFilterBypassed) {
                    descSf.setTextColor(0xFFFCD34D.toInt())
                }
            } else {
                val navRow = LinearLayout(context).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    minimumHeight = dp(52)
                    background = darkCardRippleBg()
                    setPadding(dp(12), dp(8), dp(12), dp(8))
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        dialog.dismiss()
                        context.startActivity(
                            android.content.Intent(context, VoicePluginSettingsActivity::class.java).apply {
                                putExtra(
                                    VoicePluginSettingsActivity.EXTRA_FOCUS_SECTION,
                                    VoiceUiActionLogic.SECTION_VOICEPRINT
                                )
                                addFlags(android.content.Intent.FLAG_ACTIVITY_SINGLE_TOP)
                            }
                        )
                    }
                }
                val infoCol = LinearLayout(context).apply {
                    orientation = LinearLayout.VERTICAL
                    setPaddingRelative(0, 0, dp(10), 0)
                }
                infoCol.addView(TextView(context).apply {
                    text = "本人声纹（防打断 / 仅本人对话）"
                    textSize = 13.5f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(0xFFE2E8F0.toInt())
                })
                val spState = VoiceModelPluginStore.speakerModelInstallState.value
                val spPartial = if (!modelReady) VoiceModelPluginStore.getSpeakerModelPartialBytes(context) else 0L
                val spFailed = !spState.active && !spState.paused && spState.errorMessage.isNotEmpty()
                val vpRightLabel = when {
                    modelReady -> "未录入 · 前往设置 ›"
                    spState.active -> "${VoiceModelDownloadLogic.formatBadgeText(true, false, spState.verifying, spState.bytesDone, spState.bytesTotal)} ›"
                    spFailed -> if (spPartial > 0L) "下载中断 · 继续 ›" else "下载失败 · 重试 ›"
                    spState.paused || spPartial > 0L -> "已暂停 · 继续 ›"
                    else -> "未录入 · 前往设置 ›"
                }
                val vpSubLabel = when {
                    modelReady -> "模型已就绪 · 挂断通话后录入声纹，即可开启仅本人可语音对话"
                    spState.active -> VoiceModelDownloadLogic.formatProgressMeta(
                        bytesDone = spState.bytesDone,
                        bytesTotal = spState.bytesTotal,
                        speedBps = spState.speedBps,
                        verifying = spState.verifying,
                        paused = false,
                        stageHint = spState.stage
                    )
                    spFailed -> if (spPartial > 0L) {
                        "已保存 ${VoiceModelDownloadLogic.formatSizeMB(spPartial)} / ${VoiceModelDownloadLogic.formatSizeMB(VoiceModelPluginStore.SPEAKER_MODEL_ARTIFACT.sizeBytes)} MB，点右侧继续续传"
                    } else {
                        "下载失败，前往设置重试或切换镜像源"
                    }
                    spState.paused || spPartial > 0L -> VoiceModelDownloadLogic.formatProgressMeta(
                        bytesDone = if (spState.paused) spState.bytesDone else spPartial,
                        bytesTotal = VoiceModelPluginStore.SPEAKER_MODEL_ARTIFACT.sizeBytes,
                        speedBps = 0L,
                        verifying = false,
                        paused = true
                    )
                    else -> "可先下载 28 MB 声纹模型（通话不断线），挂断后录入即可开启仅本人对话"
                }
                infoCol.addView(TextView(context).apply {
                    text = vpSubLabel
                    textSize = 11.5f
                    fontFeatureSettings = "tnum"
                    setTextColor(0xFF94A3B8.toInt())
                    setPadding(0, dp(2), 0, 0)
                })
                navRow.addView(infoCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                navRow.addView(TextView(context).apply {
                    text = vpRightLabel
                    textSize = 12f
                    fontFeatureSettings = "tnum"
                    maxLines = 1
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(0xFF60A5FA.toInt())
                })
                scrollContent.addView(
                    navRow,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = dp(8)
                    }
                )
            }
        }

        val maxScrollH = (context.resources.displayMetrics.heightPixels * 0.62f).toInt()
        val scrollView = MaxHeightScrollView(context, maxScrollH).apply {
            isVerticalScrollBarEnabled = false
            overScrollMode = View.OVER_SCROLL_IF_CONTENT_SCROLLS
            addView(scrollContent)
        }
        root.addView(
            scrollView,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT)
        )
        ThemeHelper.applyBottomSheetInsets(root, dp(26), scrollView = scrollView)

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
            dialog.window?.let { win ->
                WindowInsetsControllerCompat(win, win.decorView).isAppearanceLightNavigationBars = false
            }
            if (scrollToBargeIn) {
                scrollView.post {
                    scrollView.smoothScrollTo(0, anchorBHeaderView.top)
                }
            }
        }
        dialog.setOnDismissListener {
            if (activeDialogRef?.get() === dialog) {
                activeDialogRef = null
            }
        }
        dialog.setContentView(root)
        activeDialogRef = WeakReference(dialog)
        if (!ThemeHelper.safeShowSheet(context, dialog)) {
            activeDialogRef = null
            return null
        }
        return dialog
    }
}
