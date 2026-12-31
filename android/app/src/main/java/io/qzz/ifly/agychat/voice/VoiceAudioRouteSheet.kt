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

    fun show(context: Context): BottomSheetDialog? {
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

        fun addSectionTitle(label: String, topMarginDp: Int = 0) {
            val tv = TextView(context).apply {
                text = label
                setTextColor(0xFF38BDF8.toInt())
                textSize = 12.5f
                setTypeface(null, Typeface.BOLD)
                setPadding(dp(2), dp(topMarginDp), 0, dp(8))
            }
            scrollContent.addView(tv)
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
                desc = "A2DP 清晰立体声播报 + 手机机身麦克风收音，彻底摆脱 HFP 电话糊音",
                selected = st.bluetoothA2dpMode && st.audioOutputRoute == VoiceSessionService.AudioOutputRoute.BLUETOOTH,
                accentColor = 0xFF34D399.toInt()
            ) {
                VoiceSessionService.sendCommand(context, VoiceSessionService.ACTION_SET_BT_A2DP_DECOUPLED) {
                    putExtra(VoiceSessionService.EXTRA_ENABLED, true)
                }
            }
            addOptionRow(
                title = "蓝牙耳机全通道 · $btDisplay",
                desc = "通过蓝牙耳机播放与收音（HFP 通话模式）",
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
