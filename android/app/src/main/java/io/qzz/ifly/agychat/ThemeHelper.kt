package io.qzz.ifly.agychat

import android.app.Activity
import android.app.Dialog
import android.content.Context
import android.content.ContextWrapper
import android.content.SharedPreferences
import android.content.res.ColorStateList
import android.content.res.Configuration
import android.graphics.Color
import android.graphics.Typeface
import android.text.Editable
import android.text.InputType
import android.text.TextWatcher
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.view.WindowManager
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.ImageButton
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import androidx.appcompat.app.AppCompatDelegate
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import androidx.core.widget.NestedScrollView
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleOwner
import com.google.android.material.bottomsheet.BottomSheetBehavior
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import java.util.WeakHashMap
import java.util.concurrent.atomic.AtomicBoolean

enum class AppThemeMode(val prefValue: String, val label: String) {
    SYSTEM("system", "跟随系统"),
    LIGHT("light", "浅色"),
    DARK("dark", "深色");

    companion object {
        fun fromPref(v: String?): AppThemeMode = when (v?.lowercase()) {
            "light" -> LIGHT
            "dark" -> DARK
            else -> SYSTEM
        }
    }
}

class MaxHeightScrollView(context: Context, initialMaxHeightPx: Int) : NestedScrollView(context) {
    val baseMaxHeightPx: Int = initialMaxHeightPx
    private var maxHeightPx: Int = initialMaxHeightPx

    init {
        isNestedScrollingEnabled = true
    }

    fun setMaxHeightPx(px: Int) {
        val clamped = px.coerceAtLeast(0)
        if (maxHeightPx != clamped) {
            maxHeightPx = clamped
            requestLayout()
        }
    }

    override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
        val capped = if (maxHeightPx > 0) {
            val mode = MeasureSpec.getMode(heightMeasureSpec)
            val size = MeasureSpec.getSize(heightMeasureSpec)
            when (mode) {
                MeasureSpec.EXACTLY -> MeasureSpec.makeMeasureSpec(minOf(size, maxHeightPx), MeasureSpec.EXACTLY)
                MeasureSpec.AT_MOST -> MeasureSpec.makeMeasureSpec(minOf(size, maxHeightPx), MeasureSpec.AT_MOST)
                else -> MeasureSpec.makeMeasureSpec(maxHeightPx, MeasureSpec.AT_MOST)
            }
        } else {
            heightMeasureSpec
        }
        super.onMeasure(widthMeasureSpec, capped)
    }
}

object ThemeHelper {
    const val KEY_THEME_MODE = "app_theme_mode"
    const val KEY_PRIVACY_SCREEN_SECURE = "privacy_screen_secure"
    private val sheetBaseBottomPadding = WeakHashMap<View, Int>()

    fun isPrivacyScreenSecureEnabled(prefs: SharedPreferences): Boolean =
        prefs.getBoolean(KEY_PRIVACY_SCREEN_SECURE, false)

    fun setPrivacyScreenSecureEnabled(prefs: SharedPreferences, enabled: Boolean) {
        prefs.edit().putBoolean(KEY_PRIVACY_SCREEN_SECURE, enabled).apply()
    }

    fun applyScreenSecurity(activity: Activity, prefs: SharedPreferences = AgyChatApp.instance.prefs) {
        val enabled = isPrivacyScreenSecureEnabled(prefs)
        if (enabled) {
            activity.window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        } else {
            activity.window.clearFlags(WindowManager.LayoutParams.FLAG_SECURE)
        }
    }

    private fun unwrapActivity(context: Context): Activity? {
        var c: Context? = context
        while (c != null) {
            if (c is Activity) return c
            c = (c as? ContextWrapper)?.baseContext
        }
        return null
    }

    private fun unwrapLifecycleOwner(context: Context): LifecycleOwner? {
        var c: Context? = context
        while (c != null) {
            if (c is LifecycleOwner) return c
            c = (c as? ContextWrapper)?.baseContext
        }
        return null
    }

    /**
     * Safely shows a [Dialog] / [BottomSheetDialog] without crashing with `BadTokenException`
     * or leaking windows (`WindowLeaked`) across Activity destruction / rotation.
     *
     * Key guarantee: attaches lifecycle cleanup via `decorView.OnAttachStateChangeListener` so
     * caller-registered `dialog.setOnDismissListener(...)` is NEVER overwritten.
     */
    fun safeShowSheet(context: Context, dialog: Dialog): Boolean {
        val hostActivity = unwrapActivity(context) ?: unwrapActivity(dialog.context)
        if (hostActivity != null && (hostActivity.isFinishing || hostActivity.isDestroyed)) {
            return false
        }
        val owner = unwrapLifecycleOwner(context) ?: unwrapLifecycleOwner(dialog.context)
        if (owner != null && owner.lifecycle.currentState == Lifecycle.State.DESTROYED) {
            return false
        }
        if (hostActivity != null &&
            (hostActivity.window.attributes.flags and WindowManager.LayoutParams.FLAG_SECURE) != 0
        ) {
            dialog.window?.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        }
        val cleaned = AtomicBoolean(false)
        var observerRef: DefaultLifecycleObserver? = null
        var detachRef: View.OnAttachStateChangeListener? = null

        fun cleanupObserver() {
            if (!cleaned.compareAndSet(false, true)) return
            observerRef?.let { obs ->
                runCatching { owner?.lifecycle?.removeObserver(obs) }
            }
            detachRef?.let { det ->
                runCatching { dialog.window?.decorView?.removeOnAttachStateChangeListener(det) }
            }
        }

        if (owner != null) {
            val obs = object : DefaultLifecycleObserver {
                override fun onDestroy(owner: LifecycleOwner) {
                    if (dialog.isShowing) {
                        runCatching { dialog.dismiss() }
                    }
                    cleanupObserver()
                }
            }
            observerRef = obs
            runCatching { owner.lifecycle.addObserver(obs) }
        }

        val shown = runCatching {
            dialog.show()
            true
        }.getOrElse { err ->
            cleanupObserver()
            io.qzz.ifly.agychat.data.DiagLogStore.log(
                "UI",
                "safeShowSheet suppressed ${err.javaClass.simpleName}: ${err.message}"
            )
            false
        }

        if (shown && owner != null) {
            val decor = dialog.window?.decorView
            if (decor != null) {
                val det = object : View.OnAttachStateChangeListener {
                    override fun onViewAttachedToWindow(v: View) = Unit
                    override fun onViewDetachedFromWindow(v: View) {
                        cleanupObserver()
                    }
                }
                detachRef = det
                decor.addOnAttachStateChangeListener(det)
                if (!dialog.isShowing) {
                    cleanupObserver()
                }
            }
        }
        return shown
    }

    private fun findFirstMaxHeightScrollView(view: View): MaxHeightScrollView? {
        if (view is MaxHeightScrollView) return view
        if (view is ViewGroup) {
            for (i in 0 until view.childCount) {
                val found = findFirstMaxHeightScrollView(view.getChildAt(i))
                if (found != null) return found
            }
        }
        return null
    }

    private fun containsEditableInput(view: View): Boolean {
        if (view is EditText) return true
        if (view is ViewGroup) {
            for (i in 0 until view.childCount) {
                if (containsEditableInput(view.getChildAt(i))) return true
            }
        }
        return false
    }

    /**
     * Applies targetSdk 35 edge-to-edge navigation bar and IME bottom insets to a BottomSheet
     * root without double padding (paired with `paddingBottomSystemWindowInsets=false`).
     * Idempotent on the same [root]: preserves the initial [baseBottomPaddingPx] across calls.
     * Dynamically tightens [scrollView] (or the primary MaxHeightScrollView when the sheet has
     * editable inputs) while IME is shown so action buttons stay visible above the keyboard.
     */
    fun applyBottomSheetInsets(
        root: View,
        baseBottomPaddingPx: Int = root.paddingBottom,
        scrollView: MaxHeightScrollView? = null,
        imeScrollReserveDp: Float = 220f
    ) {
        val baseBottom = sheetBaseBottomPadding.getOrPut(root) { baseBottomPaddingPx }
        val baseLeft = root.paddingLeft
        val baseTop = root.paddingTop
        val baseRight = root.paddingRight
        val dp = root.resources.displayMetrics.density

        ViewCompat.setOnApplyWindowInsetsListener(root) { v, insets ->
            val navBars = insets.getInsets(
                WindowInsetsCompat.Type.navigationBars() or WindowInsetsCompat.Type.displayCutout()
            )
            val topBars = insets.getInsets(
                WindowInsetsCompat.Type.statusBars() or WindowInsetsCompat.Type.displayCutout()
            )
            val ime = insets.getInsets(WindowInsetsCompat.Type.ime())
            val extraBottom = maxOf(navBars.bottom, ime.bottom)
            if (v.paddingBottom != baseBottom + extraBottom ||
                v.paddingLeft != baseLeft ||
                v.paddingTop != baseTop ||
                v.paddingRight != baseRight
            ) {
                v.setPadding(baseLeft, baseTop, baseRight, baseBottom + extraBottom)
            }

            val targetScroll = scrollView ?: if (ime.bottom > 0) {
                if (containsEditableInput(v)) findFirstMaxHeightScrollView(v) else null
            } else {
                findFirstMaxHeightScrollView(v)
            }
            if (targetScroll != null && targetScroll.baseMaxHeightPx > 0) {
                if (ime.bottom > 0) {
                    val screenH = v.resources.displayMetrics.heightPixels
                    val reservePx = (imeScrollReserveDp * dp).toInt()
                    val avail = (screenH - ime.bottom - topBars.top - reservePx).coerceAtLeast((110 * dp).toInt())
                    targetScroll.setMaxHeightPx(minOf(targetScroll.baseMaxHeightPx, avail))
                } else {
                    targetScroll.setMaxHeightPx(targetScroll.baseMaxHeightPx)
                }
            }
            insets
        }
        if (root.isAttachedToWindow) {
            ViewCompat.requestApplyInsets(root)
        } else {
            root.addOnAttachStateChangeListener(object : View.OnAttachStateChangeListener {
                override fun onViewAttachedToWindow(v: View) {
                    v.removeOnAttachStateChangeListener(this)
                    ViewCompat.requestApplyInsets(v)
                }
                override fun onViewDetachedFromWindow(v: View) = Unit
            })
        }
    }

    fun getThemeMode(prefs: SharedPreferences): AppThemeMode =
        AppThemeMode.fromPref(prefs.getString(KEY_THEME_MODE, AppThemeMode.SYSTEM.prefValue))

    fun applySavedTheme(prefs: SharedPreferences) {
        applyMode(getThemeMode(prefs))
    }

    fun saveAndApplyTheme(prefs: SharedPreferences, mode: AppThemeMode) {
        prefs.edit().putString(KEY_THEME_MODE, mode.prefValue).apply()
        applyMode(mode)
    }

    private fun applyMode(mode: AppThemeMode) {
        val delegateMode = when (mode) {
            AppThemeMode.LIGHT -> AppCompatDelegate.MODE_NIGHT_NO
            AppThemeMode.DARK -> AppCompatDelegate.MODE_NIGHT_YES
            AppThemeMode.SYSTEM -> AppCompatDelegate.MODE_NIGHT_FOLLOW_SYSTEM
        }
        AppCompatDelegate.setDefaultNightMode(delegateMode)
    }

    fun isNightMode(context: Context): Boolean {
        val mask = context.resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK
        return mask == Configuration.UI_MODE_NIGHT_YES
    }

    fun applySystemBars(activity: Activity, forceDark: Boolean = false) {
        val lightIcons = !forceDark && !isNightMode(activity)
        WindowInsetsControllerCompat(activity.window, activity.window.decorView).apply {
            isAppearanceLightStatusBars = lightIcons
            isAppearanceLightNavigationBars = lightIcons
        }
    }

    fun createStyledSheet(context: Context): Pair<BottomSheetDialog, LinearLayout> {
        val dp = context.resources.displayMetrics.density
        val dialog = BottomSheetDialog(context, R.style.ThemeOverlay_TailTerm_BottomSheet)
        val baseBottom = (18 * dp).toInt()
        val root = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_bottom_sheet)
            setPadding((18 * dp).toInt(), (10 * dp).toInt(), (18 * dp).toInt(), baseBottom)
        }
        applyBottomSheetInsets(root, baseBottom)
        // Drag handle pill
        val handle = View(context).apply {
            setBackgroundResource(R.drawable.bg_sheet_handle)
        }
        root.addView(
            handle,
            LinearLayout.LayoutParams((38 * dp).toInt(), (4 * dp).toInt()).apply {
                gravity = Gravity.CENTER_HORIZONTAL
                bottomMargin = (12 * dp).toInt()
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

    /**
     * Reusable 48x48dp accessible back button (`ic_arrow_back`, WCAG >= 7:1) for sheet headers.
     */
    fun createHeaderBackButton(
        context: Context,
        onClick: () -> Unit
    ): android.widget.FrameLayout {
        val dp = context.resources.displayMetrics.density
        val outVal = android.util.TypedValue()
        val hasRipple = context.theme.resolveAttribute(android.R.attr.selectableItemBackgroundBorderless, outVal, true) && outVal.resourceId != 0
        val btnSize = (48 * dp).toInt()
        val iconSize = (20 * dp).toInt()
        return android.widget.FrameLayout(context).apply {
            minimumWidth = btnSize
            minimumHeight = btnSize
            if (hasRipple) setBackgroundResource(outVal.resourceId)
            isClickable = true
            isFocusable = true
            contentDescription = "返回上一级"
            addView(
                ImageView(context).apply {
                    setImageResource(R.drawable.ic_arrow_back)
                    imageTintList = ColorStateList.valueOf(ContextCompat.getColor(context, R.color.icon_primary))
                    scaleType = ImageView.ScaleType.FIT_CENTER
                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                },
                android.widget.FrameLayout.LayoutParams(iconSize, iconSize).apply {
                    gravity = Gravity.CENTER
                }
            )
            setOnClickListener { onClick() }
        }
    }

    /**
     * Reusable 48x48dp accessible close button (`✕\uFE0E`) for sheet headers.
     */
    fun createHeaderCloseButton(
        context: Context,
        onClick: () -> Unit
    ): TextView {
        val dp = context.resources.displayMetrics.density
        val outVal = android.util.TypedValue()
        val hasRipple = context.theme.resolveAttribute(android.R.attr.selectableItemBackgroundBorderless, outVal, true) && outVal.resourceId != 0
        val btnSize = (48 * dp).toInt()
        return TextView(context).apply {
            text = "✕\uFE0E"
            textSize = 17f
            gravity = Gravity.CENTER
            minimumWidth = btnSize
            minimumHeight = btnSize
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            if (hasRipple) setBackgroundResource(outVal.resourceId)
            isClickable = true
            isFocusable = true
            contentDescription = "关闭"
            setOnClickListener { onClick() }
        }
    }

    fun createSheetHeader(
        context: Context,
        title: String,
        subtitle: String = "",
        badgeText: String = "",
        onBack: (() -> Unit)? = null,
        onClose: (() -> Unit)? = null
    ): LinearLayout {
        val dp = context.resources.displayMetrics.density
        val night = isNightMode(context)

        val centerCol = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            if (badgeText.isNotBlank()) {
                val titleRow = LinearLayout(context).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                titleRow.addView(TextView(context).apply {
                    text = title
                    textSize = 17.5f
                    maxLines = 2
                    ellipsize = android.text.TextUtils.TruncateAt.END
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = (8 * dp).toInt()
                })
                val badgeFg = Color.parseColor(if (night) "#93C5FD" else "#1D4ED8")
                val badgeBg = Color.parseColor(if (night) "#172554" else "#EFF6FF")
                titleRow.addView(TextView(context).apply {
                    text = badgeText
                    textSize = 11.5f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(badgeFg)
                    maxLines = 1
                    background = android.graphics.drawable.GradientDrawable().apply {
                        shape = android.graphics.drawable.GradientDrawable.RECTANGLE
                        cornerRadius = 8f * dp
                        setColor(badgeBg)
                    }
                    setPadding((8 * dp).toInt(), (3 * dp).toInt(), (8 * dp).toInt(), (3 * dp).toInt())
                })
                addView(titleRow)
            } else {
                addView(TextView(context).apply {
                    text = title
                    textSize = 17.5f
                    maxLines = 2
                    ellipsize = android.text.TextUtils.TruncateAt.END
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                })
            }
            if (subtitle.isNotBlank()) {
                addView(TextView(context).apply {
                    text = subtitle
                    textSize = 12f
                    setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                    setPadding(0, (3 * dp).toInt(), 0, 0)
                })
            }
        }

        if (onBack == null && onClose == null) {
            centerCol.setPadding(0, 0, 0, (10 * dp).toInt())
            return centerCol
        }

        val btnSize = (48 * dp).toInt()
        return LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, (10 * dp).toInt())
            if (onBack != null) {
                addView(
                    createHeaderBackButton(context, onBack),
                    LinearLayout.LayoutParams(btnSize, btnSize).apply {
                        marginStart = (-10 * dp).toInt()
                        marginEnd = (4 * dp).toInt()
                    }
                )
            }
            addView(
                centerCol,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            )
            if (onClose != null) {
                addView(
                    createHeaderCloseButton(context, onClose),
                    LinearLayout.LayoutParams(btnSize, btnSize).apply {
                        marginStart = (4 * dp).toInt()
                        marginEnd = (-10 * dp).toInt()
                    }
                )
            }
        }
    }

    fun createStyledEditText(context: Context, hintText: String, initialValue: String = ""): EditText {
        val dp = context.resources.displayMetrics.density
        return EditText(context).apply {
            hint = hintText
            setText(initialValue)
            isSingleLine = true
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
            textSize = 13.5f
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
            setHintTextColor(ContextCompat.getColor(context, R.color.text_muted))
            setBackgroundResource(R.drawable.bg_input_field)
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
        }
    }

    /**
     * Styled single-line search input box with an automatic right-side 1-tap clear button.
     */
    fun createClearableSearchBox(
        context: Context,
        hintText: String,
        initialValue: String = ""
    ): Pair<LinearLayout, EditText> {
        val dp = context.resources.displayMetrics.density
        val container = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setBackgroundResource(R.drawable.bg_input_field)
            setPadding((10 * dp).toInt(), 0, (4 * dp).toInt(), 0)
        }
        val et = EditText(context).apply {
            hint = hintText
            setText(initialValue)
            isSingleLine = true
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
            textSize = 13.5f
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
            setHintTextColor(ContextCompat.getColor(context, R.color.text_muted))
            background = null
            setCompoundDrawablesRelativeWithIntrinsicBounds(R.drawable.ic_search, 0, 0, 0)
            compoundDrawablePadding = (7 * dp).toInt()
            setPadding((2 * dp).toInt(), (9 * dp).toInt(), (4 * dp).toInt(), (9 * dp).toInt())
        }
        val outVal = android.util.TypedValue()
        val hasRipple = context.theme.resolveAttribute(android.R.attr.selectableItemBackgroundBorderless, outVal, true) && outVal.resourceId != 0
        val btnClear = ImageButton(context).apply {
            setImageResource(R.drawable.ic_clear_search)
            if (hasRipple) {
                setBackgroundResource(outVal.resourceId)
            } else {
                background = null
            }
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            contentDescription = "清空搜索"
            val pad = (7 * dp).toInt()
            setPadding(pad, pad, pad, pad)
            visibility = if (initialValue.isEmpty()) View.GONE else View.VISIBLE
            setOnClickListener {
                et.setText("")
                et.requestFocus()
            }
        }
        et.addTextChangedListener(object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                btnClear.visibility = if (s.isNullOrEmpty()) View.GONE else View.VISIBLE
            }
        })
        container.addView(et, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        val btnSize = (36 * dp).toInt()
        container.addView(btnClear, LinearLayout.LayoutParams(btnSize, btnSize))
        return container to et
    }

    fun createFieldLabel(context: Context, text: String): TextView {
        val dp = context.resources.displayMetrics.density
        return TextView(context).apply {
            this.text = text
            textSize = 12f
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            setPadding((2 * dp).toInt(), (10 * dp).toInt(), 0, (4 * dp).toInt())
        }
    }

    fun createThemeSelectorRow(
        context: Context,
        prefs: SharedPreferences,
        onChanged: () -> Unit = {}
    ): LinearLayout {
        val dp = context.resources.displayMetrics.density
        val row = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (4 * dp).toInt(), 0, (4 * dp).toInt())
        }
        val modes = AppThemeMode.values()
        val currentIdx = modes.indexOf(getThemeMode(prefs)).coerceAtLeast(0)
        val tabBar = SlidingSegmentedTabBar(
            context = context,
            items = modes.map { SlidingSegmentedTabBar.TabItem(it.label) },
            initialIndex = currentIdx
        )
        val mainHandler = android.os.Handler(android.os.Looper.getMainLooper())
        var pendingApply: Runnable? = null
        tabBar.addOnAttachStateChangeListener(object : View.OnAttachStateChangeListener {
            override fun onViewAttachedToWindow(v: View) = Unit
            override fun onViewDetachedFromWindow(v: View) {
                pendingApply?.let { mainHandler.removeCallbacks(it) }
                pendingApply = null
            }
        })
        tabBar.onTabSelected = { idx, fromUser ->
            if (fromUser) {
                pendingApply?.let { mainHandler.removeCallbacks(it) }
                pendingApply = null
                val mode = modes[idx.coerceIn(0, modes.lastIndex)]
                if (getThemeMode(prefs) != mode) {
                    val task = Runnable {
                        pendingApply = null
                        if (!tabBar.isAttachedToWindow) return@Runnable
                        onChanged()
                        saveAndApplyTheme(prefs, mode)
                    }
                    pendingApply = task
                    // Let the sliding pill finish gliding smoothly before dismissing sheet & applying DayNight.
                    mainHandler.postDelayed(task, 190L)
                }
            }
        }
        row.addView(
            tabBar,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        return row
    }

    data class SheetAction(
        val title: String,
        val subtitle: String = "",
        val isDangerous: Boolean = false,
        val onClick: () -> Unit
    )

    data class SheetInputField(
        val label: String,
        val hint: String,
        val initialValue: String = "",
        val singleLine: Boolean = true
    )

    /**
     * Unified styled confirmation / notice bottom sheet (replaces native AlertDialog everywhere).
     */
    fun showConfirmSheet(
        context: Context,
        title: String,
        message: String,
        positiveText: String,
        negativeText: String? = "取消",
        neutralText: String? = null,
        subtitle: String = "",
        badgeText: String = "",
        isDangerous: Boolean = false,
        cancelable: Boolean = true,
        secure: Boolean = false,
        onPositive: () -> Unit,
        onNeutral: (() -> Unit)? = null,
        onNegative: (() -> Unit)? = null,
        onCancel: (() -> Unit)? = null
    ): BottomSheetDialog {
        val dp = context.resources.displayMetrics.density
        val (sheet, root) = createStyledSheet(context)
        sheet.setCancelable(cancelable)
        sheet.setCanceledOnTouchOutside(cancelable)
        root.addView(createSheetHeader(context, title, subtitle, badgeText))

        if (message.isNotBlank()) {
            val tvMsg = TextView(context).apply {
                text = message
                textSize = 13.5f
                setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                setLineSpacing(0f, 1.32f)
                setTextIsSelectable(true)
                highlightColor = ContextCompat.getColor(context, R.color.text_highlight)
                setPadding(0, (2 * dp).toInt(), 0, (12 * dp).toInt())
            }
            val maxH = (context.resources.displayMetrics.heightPixels * 0.46f).toInt()
            val scroll = MaxHeightScrollView(context, maxH).apply {
                isVerticalScrollBarEnabled = true
                addView(tvMsg)
            }
            root.addView(
                scroll,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
        }

        val resolved = AtomicBoolean(false)

        val btnPrimary = MaterialButton(context).apply {
            text = positiveText
            textSize = 14f
            if (isDangerous) {
                backgroundTintList = ColorStateList.valueOf(ContextCompat.getColor(context, R.color.danger_fill))
                setTextColor(Color.WHITE)
            }
            setOnClickListener {
                if (resolved.compareAndSet(false, true)) {
                    sheet.dismiss()
                    onPositive()
                }
            }
        }
        root.addView(
            btnPrimary,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (4 * dp).toInt()
            }
        )

        val secondaryRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (6 * dp).toInt(), 0, 0)
        }
        var hasSecondary = false
        if (!neutralText.isNullOrBlank()) {
            hasSecondary = true
            val btnNeutral = MaterialButton(
                context, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
            ).apply {
                text = neutralText
                textSize = 13f
                setTextColor(ContextCompat.getColor(context, R.color.accent_blue_text))
                setOnClickListener {
                    if (resolved.compareAndSet(false, true)) {
                        sheet.dismiss()
                        onNeutral?.invoke()
                    }
                }
            }
            secondaryRow.addView(
                btnNeutral,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    if (!negativeText.isNullOrBlank()) marginEnd = (8 * dp).toInt()
                }
            )
        }
        if (!negativeText.isNullOrBlank()) {
            hasSecondary = true
            val btnNeg = MaterialButton(
                context, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
            ).apply {
                text = negativeText
                textSize = 13f
                setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                setOnClickListener {
                    if (resolved.compareAndSet(false, true)) {
                        sheet.dismiss()
                        onNegative?.invoke()
                    }
                }
            }
            secondaryRow.addView(
                btnNeg,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            )
        }
        if (hasSecondary) {
            root.addView(secondaryRow)
        }

        // Dismissing via back press / outside tap / programmatic dismiss fires ONLY onCancel
        // (never silently invoking a destructive onNegative button).
        sheet.setOnCancelListener {
            if (resolved.compareAndSet(false, true)) {
                onCancel?.invoke()
            }
        }
        sheet.setOnDismissListener {
            if (resolved.compareAndSet(false, true)) {
                onCancel?.invoke()
            }
        }
        sheet.setContentView(root)
        if (secure) {
            sheet.window?.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        }
        safeShowSheet(context, sheet)
        return sheet
    }

    /**
     * Unified styled action picker sheet (replaces AlertDialog.setItems).
     */
    fun showActionSheet(
        context: Context,
        title: String,
        subtitle: String = "",
        options: List<SheetAction>,
        onBack: (() -> Unit)? = null,
        onClose: (() -> Unit)? = null
    ): BottomSheetDialog {
        val dp = context.resources.displayMetrics.density
        val (sheet, root) = createStyledSheet(context)
        if (title.isNotBlank() || subtitle.isNotBlank() || onBack != null || onClose != null) {
            root.addView(createSheetHeader(context, title, subtitle, onBack = onBack, onClose = onClose))
        }
        val listBox = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
        }
        options.forEachIndexed { idx, opt ->
            val card = LinearLayout(context).apply {
                orientation = LinearLayout.VERTICAL
                setBackgroundResource(R.drawable.bg_option_normal_ripple)
                setPadding((14 * dp).toInt(), (11 * dp).toInt(), (14 * dp).toInt(), (11 * dp).toInt())
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    sheet.dismiss()
                    opt.onClick()
                }
            }
            card.addView(TextView(context).apply {
                text = opt.title
                textSize = 14f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(
                    ContextCompat.getColor(
                        context,
                        if (opt.isDangerous) R.color.danger_text else R.color.text_primary
                    )
                )
            })
            if (opt.subtitle.isNotBlank()) {
                card.addView(TextView(context).apply {
                    text = opt.subtitle
                    textSize = 12f
                    setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                    setPadding(0, (3 * dp).toInt(), 0, 0)
                })
            }
            listBox.addView(
                card,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    if (idx > 0) topMargin = (8 * dp).toInt()
                }
            )
        }
        val maxH = (context.resources.displayMetrics.heightPixels * 0.56f).toInt()
        root.addView(
            MaxHeightScrollView(context, maxH).apply {
                isVerticalScrollBarEnabled = true
                addView(listBox)
            },
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        val btnCancel = MaterialButton(
            context, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "取消"
            textSize = 13f
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            setOnClickListener { sheet.dismiss() }
        }
        root.addView(
            btnCancel,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (10 * dp).toInt()
            }
        )
        sheet.setContentView(root)
        safeShowSheet(context, sheet)
        return sheet
    }

    /**
     * Unified styled input sheet supporting 1..N fields.
     */
    fun showInputSheet(
        context: Context,
        title: String,
        subtitle: String = "",
        fields: List<SheetInputField>,
        positiveText: String = "确定",
        negativeText: String = "取消",
        onSubmit: (List<String>) -> Unit
    ): BottomSheetDialog {
        val dp = context.resources.displayMetrics.density
        val (sheet, root) = createStyledSheet(context)
        root.addView(createSheetHeader(context, title, subtitle))

        val form = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, 0, 0, (8 * dp).toInt())
        }
        val edits = mutableListOf<EditText>()
        for (f in fields) {
            if (f.label.isNotBlank()) {
                form.addView(createFieldLabel(context, f.label))
            }
            val et = createStyledEditText(context, f.hint, f.initialValue).apply {
                isSingleLine = f.singleLine
                if (!f.singleLine) {
                    maxLines = 4
                    inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_MULTI_LINE
                }
            }
            edits.add(et)
            form.addView(
                et,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
        }
        val maxH = (context.resources.displayMetrics.heightPixels * 0.50f).toInt()
        val scroll = MaxHeightScrollView(context, maxH).apply {
            isVerticalScrollBarEnabled = true
            addView(form)
        }
        root.addView(scroll)
        applyBottomSheetInsets(root, root.paddingBottom, scrollView = scroll, imeScrollReserveDp = 210f)

        fun hideIme() {
            val imm = context.getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager
            val token = sheet.currentFocus?.windowToken ?: root.windowToken
            imm?.hideSoftInputFromWindow(token, 0)
        }

        val btnRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (8 * dp).toInt(), 0, 0)
        }
        val btnCancel = MaterialButton(
            context, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = negativeText
            textSize = 13f
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            setOnClickListener {
                hideIme()
                sheet.dismiss()
            }
        }
        val btnOk = MaterialButton(context).apply {
            text = positiveText
            textSize = 13.5f
            setOnClickListener {
                hideIme()
                val values = edits.map { it.text.toString() }
                sheet.dismiss()
                onSubmit(values)
            }
        }
        btnRow.addView(btnCancel, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
        btnRow.addView(btnOk, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.3f))
        root.addView(btnRow)

        sheet.setOnDismissListener { hideIme() }
        sheet.setContentView(root)
        safeShowSheet(context, sheet)
        return sheet
    }

    /**
     * Unified styled free-select text viewer sheet (replaces native AlertDialog for text copy).
     */
    fun showTextViewerSheet(
        context: Context,
        title: String,
        text: String,
        monospace: Boolean = true,
        primaryActionText: String = "复制全部",
        onPrimaryAction: (() -> Unit)? = null
    ): BottomSheetDialog {
        val dp = context.resources.displayMetrics.density
        val (sheet, root) = createStyledSheet(context)
        root.addView(createSheetHeader(context, title, "长按任意位置自由划选复制"))

        val tv = TextView(context).apply {
            this.text = text
            textSize = 13f
            if (monospace) typeface = Typeface.MONOSPACE
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
            highlightColor = ContextCompat.getColor(context, R.color.text_highlight)
            setLineSpacing(0f, 1.32f)
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            setTextIsSelectable(true)
        }
        val maxH = (context.resources.displayMetrics.heightPixels * 0.56f).toInt()
        val scroll = MaxHeightScrollView(context, maxH).apply {
            setBackgroundResource(R.drawable.bg_code_card)
            isVerticalScrollBarEnabled = true
            addView(tv)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        val btnRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (10 * dp).toInt(), 0, 0)
        }
        val btnClose = MaterialButton(
            context, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            this.text = "关闭"
            textSize = 13f
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            setOnClickListener { sheet.dismiss() }
        }
        btnRow.addView(btnClose, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        if (onPrimaryAction != null) {
            val btnPrimary = MaterialButton(context).apply {
                this.text = primaryActionText
                textSize = 13.5f
                setOnClickListener {
                    sheet.dismiss()
                    onPrimaryAction()
                }
            }
            btnRow.addView(
                btnPrimary,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.3f).apply {
                    marginStart = (8 * dp).toInt()
                }
            )
        }
        root.addView(btnRow)

        sheet.setContentView(root)
        safeShowSheet(context, sheet)
        return sheet
    }
}
