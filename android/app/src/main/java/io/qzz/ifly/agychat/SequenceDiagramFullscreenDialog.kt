package io.qzz.ifly.agychat

import android.animation.ValueAnimator
import android.content.ClipData
import android.content.ClipboardManager
import android.content.ContentValues
import android.content.Context
import android.content.ContextWrapper
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Matrix
import android.graphics.RectF
import android.graphics.Typeface
import android.graphics.drawable.InsetDrawable
import android.media.MediaScannerConnection
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.os.Handler
import android.os.Looper
import android.provider.MediaStore
import android.text.TextUtils
import android.view.GestureDetector
import android.view.Gravity
import android.view.MotionEvent
import android.view.ScaleGestureDetector
import android.view.View
import android.view.ViewGroup
import android.view.Window
import android.view.WindowManager
import android.view.animation.DecelerateInterpolator
import android.widget.FrameLayout
import android.widget.HorizontalScrollView
import android.widget.ImageButton
import android.widget.LinearLayout
import android.widget.OverScroller
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import androidx.activity.ComponentDialog
import androidx.activity.OnBackPressedCallback
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import java.io.File
import java.io.FileOutputStream
import java.util.Locale
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt

/**
 * Fullscreen interactive sequenceDiagram viewer Dialog (zero WebView, zero Manifest changes).
 *
 * Strictly aligned with @UI design spec §4.2:
 * - Inherits [ComponentDialog] and registers [onBackPressedDispatcher] for Android 15 predictive back.
 * - Full Edge-to-Edge transparent bars + `SHORT_EDGES` cutout + landscape left/right safe-area insets.
 * - True vector Canvas zoom via [Matrix] state machine (pinch 0.85x elastic bounce to 1.0x..6.0x,
 *   simultaneous two-finger pan, double-tap 220ms fit <-> 2.5x, single-finger pan + inertial fling,
 *   48dp fit-to-width reset button) using real [android.graphics.Paint.measureText] layout.
 * - Background-thread PNG export with an isolated [SequenceDiagramCanvasPainter], re-entrancy lock,
 *   strict `compress()` verification, and MediaStore / file cleanup on failure.
 */
class SequenceDiagramFullscreenDialog(
    context: Context,
    private val source: String,
    initialDiagram: SeqDiagram? = null,
    initialDark: Boolean = ThemeHelper.isNightMode(context)
) : ComponentDialog(context, android.R.style.Theme_NoTitleBar) {

    private val diagram: SeqDiagram? = initialDiagram ?: SequenceDiagramParser.parse(source, closed = true).diagram
    private var canvasDark: Boolean = initialDark
    private var showingSource: Boolean = diagram == null
    private var isSavingPng: Boolean = false

    private lateinit var rootLayout: LinearLayout
    private lateinit var topBar: LinearLayout
    private lateinit var titleText: TextView
    private lateinit var subtitleText: TextView
    private lateinit var subtitleScaleText: TextView
    private lateinit var themeToggleBtn: TextView
    private lateinit var sourceToggleBtn: TextView
    private lateinit var saveBtn: TextView
    private lateinit var fitBtn: TextView
    private lateinit var stageFrame: FrameLayout
    private lateinit var vectorView: ZoomableSequenceVectorView
    private lateinit var sourceScroll: ScrollView
    private lateinit var sourceCodeText: TextView

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        requestWindowFeature(Window.FEATURE_NO_TITLE)

        val dp = context.resources.displayMetrics.density
        val toolbarRipple = ContextCompat.getColor(context, R.color.fed_ripple_blue)

        rootLayout = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(ContextCompat.getColor(context, R.color.bg_root))
        }

        // Top toolbar (all interactive targets >= 48dp touch height + opaque-mask RippleDrawable + Chinese contentDescription)
        topBar = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setBackgroundColor(ContextCompat.getColor(context, R.color.bg_surface))
            setPadding((4 * dp).toInt(), (6 * dp).toInt(), (6 * dp).toInt(), (6 * dp).toInt())
        }

        val backBtn = ImageButton(context).apply {
            setImageResource(R.drawable.ic_arrow_back)
            imageTintList = ContextCompat.getColorStateList(context, R.color.icon_primary)
            background = FedUiHelper.buildPillRippleDrawable(
                context = context,
                fillColor = Color.TRANSPARENT,
                strokeColor = Color.TRANSPARENT,
                rippleColor = toolbarRipple,
                cornerRadiusDp = 24f,
                strokeWidthDp = 0f
            )
            contentDescription = "返回"
            minimumWidth = (48 * dp).toInt()
            minimumHeight = (48 * dp).toInt()
            setOnClickListener { dismiss() }
        }
        topBar.addView(backBtn, LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()))

        val titleCol = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPadding((2 * dp).toInt(), 0, (4 * dp).toInt(), 0)
        }
        titleText = TextView(context).apply {
            text = "时序图"
            textSize = 15.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val subtitleRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        subtitleText = TextView(context).apply {
            textSize = 11.5f
            fontFeatureSettings = "tnum"
            setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        subtitleScaleText = TextView(context).apply {
            textSize = 11.5f
            fontFeatureSettings = "tnum"
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            maxLines = 1
        }
        subtitleRow.addView(
            subtitleText,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        subtitleRow.addView(
            subtitleScaleText,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginStart = (4 * dp).toInt()
            }
        )
        titleCol.addView(titleText)
        titleCol.addView(subtitleRow)
        topBar.addView(
            titleCol,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )

        themeToggleBtn = createToolbarActionBtn(dp, if (canvasDark) "浅底" else "深底", "切换浅色或深色画布背景") {
            canvasDark = !canvasDark
            vectorView.setDarkTheme(canvasDark)
            themeToggleBtn.text = if (canvasDark) "浅底" else "深底"
            updateStageBackdrop()
        }
        sourceToggleBtn = createToolbarActionBtn(dp, "源码", "切换查看时序图或 Mermaid 源码") {
            if (diagram != null) {
                toggleSourceView(!showingSource)
            }
        }
        val copyBtn = createToolbarActionBtn(dp, "复制", "复制 Mermaid 源码") {
            copySourceToClipboard()
        }
        saveBtn = createToolbarActionBtn(dp, "保存", "保存高清 PNG 时序图到系统相册", accent = true) {
            savePngToGalleryAsync()
        }

        topBar.addView(themeToggleBtn)
        topBar.addView(sourceToggleBtn)
        topBar.addView(copyBtn)
        topBar.addView(saveBtn)

        val divider = View(context).apply {
            setBackgroundColor(ContextCompat.getColor(context, R.color.border_subtle))
        }

        stageFrame = FrameLayout(context)

        vectorView = ZoomableSequenceVectorView(context).apply {
            setDiagram(diagram)
            setDarkTheme(canvasDark)
            onScaleChanged = { scale ->
                updateSubtitle(scale)
                fitBtn.visibility = if (!showingSource && diagram != null && scale > 1.05f) View.VISIBLE else View.GONE
            }
        }
        stageFrame.addView(
            vectorView,
            FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT)
        )

        // Floating fit-to-width reset chip (48dp touch height + opaque-mask RippleDrawable)
        fitBtn = TextView(context).apply {
            text = "适应屏宽"
            textSize = 12.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
            gravity = Gravity.CENTER
            minHeight = (48 * dp).toInt()
            minWidth = (48 * dp).toInt()
            background = FedUiHelper.buildPillRippleDrawable(
                context = context,
                fillColor = ContextCompat.getColor(context, R.color.bg_surface),
                strokeColor = ContextCompat.getColor(context, R.color.border_subtle),
                rippleColor = toolbarRipple,
                cornerRadiusDp = 24f,
                strokeWidthDp = 1f
            )
            setPadding((16 * dp).toInt(), (10 * dp).toInt(), (16 * dp).toInt(), (10 * dp).toInt())
            elevation = 4f * dp
            visibility = View.GONE
            contentDescription = "重置缩放适应屏宽"
            setOnClickListener { vectorView.animateToReset() }
        }
        stageFrame.addView(
            fitBtn,
            FrameLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                gravity = Gravity.BOTTOM or Gravity.END
                rightMargin = (16 * dp).toInt()
                bottomMargin = (20 * dp).toInt()
            }
        )

        sourceCodeText = TextView(context).apply {
            text = source
            typeface = Typeface.MONOSPACE
            textSize = 12.5f
            setTextColor(ContextCompat.getColor(context, R.color.text_code_block))
            setTextIsSelectable(true)
            setLineSpacing(4f * dp, 1f)
            setPadding((16 * dp).toInt(), (14 * dp).toInt(), (16 * dp).toInt(), (24 * dp).toInt())
        }
        val hScroll = HorizontalScrollView(context).apply {
            isFillViewport = true
            addView(sourceCodeText)
        }
        sourceScroll = ScrollView(context).apply {
            setBackgroundColor(ContextCompat.getColor(context, R.color.bg_code_block))
            isFillViewport = true
            visibility = View.GONE
            addView(hScroll)
        }
        stageFrame.addView(
            sourceScroll,
            FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT)
        )

        rootLayout.addView(topBar, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        rootLayout.addView(divider, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, max(1, dp.roundToInt())))
        rootLayout.addView(stageFrame, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f))

        setContentView(rootLayout)
        configureFullscreenWindow(dp)
        registerPredictiveBackHandler()
        attachHostLifecycleAutoDismiss()

        if (diagram == null) {
            sourceToggleBtn.isEnabled = false
            sourceToggleBtn.alpha = 0.4f
            saveBtn.isEnabled = false
            saveBtn.alpha = 0.4f
            toggleSourceView(true)
        } else {
            toggleSourceView(false)
        }
        updateStageBackdrop()
        updateSubtitle(1f)
    }

    private fun resolveHostLifecycleOwner(ctx: Context): LifecycleOwner? {
        var c: Context? = ctx
        while (c != null) {
            if (c is LifecycleOwner) return c
            c = (c as? ContextWrapper)?.baseContext
        }
        return null
    }

    private fun attachHostLifecycleAutoDismiss() {
        val hostOwner = resolveHostLifecycleOwner(context) ?: return
        val observer = object : DefaultLifecycleObserver {
            override fun onDestroy(owner: LifecycleOwner) {
                if (isShowing) {
                    runCatching { dismiss() }
                }
            }
        }
        hostOwner.lifecycle.addObserver(observer)
        setOnDismissListener {
            hostOwner.lifecycle.removeObserver(observer)
        }
    }

    private fun registerPredictiveBackHandler() {
        onBackPressedDispatcher.addCallback(this, object : OnBackPressedCallback(true) {
            override fun handleOnBackPressed() {
                if (showingSource && diagram != null) {
                    toggleSourceView(false)
                } else {
                    dismiss()
                }
            }
        })
    }

    private fun configureFullscreenWindow(dp: Float) {
        val win = window ?: return
        win.setLayout(WindowManager.LayoutParams.MATCH_PARENT, WindowManager.LayoutParams.MATCH_PARENT)
        win.setBackgroundDrawableResource(android.R.color.transparent)
        @Suppress("DEPRECATION")
        run {
            win.clearFlags(
                WindowManager.LayoutParams.FLAG_TRANSLUCENT_STATUS or
                    WindowManager.LayoutParams.FLAG_TRANSLUCENT_NAVIGATION
            )
            win.addFlags(WindowManager.LayoutParams.FLAG_DRAWS_SYSTEM_BAR_BACKGROUNDS)
            win.statusBarColor = Color.TRANSPARENT
            win.navigationBarColor = Color.TRANSPARENT
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            win.attributes = win.attributes.apply {
                layoutInDisplayCutoutMode = WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_SHORT_EDGES
            }
        }
        WindowCompat.setDecorFitsSystemWindows(win, false)
        val lightAppIcons = !ThemeHelper.isNightMode(context)
        WindowInsetsControllerCompat(win, win.decorView).apply {
            isAppearanceLightStatusBars = lightAppIcons
            isAppearanceLightNavigationBars = if (showingSource) lightAppIcons else !canvasDark
        }

        val baseTopPad = (6 * dp).toInt()
        val baseSideL = (4 * dp).toInt()
        val baseSideR = (6 * dp).toInt()
        val baseBottomPad = (6 * dp).toInt()
        ViewCompat.setOnApplyWindowInsetsListener(rootLayout) { _, insets ->
            val safeInsets = insets.getInsets(
                WindowInsetsCompat.Type.statusBars() or
                    WindowInsetsCompat.Type.navigationBars() or
                    WindowInsetsCompat.Type.displayCutout()
            )
            topBar.setPadding(
                baseSideL + safeInsets.left,
                baseTopPad + safeInsets.top,
                baseSideR + safeInsets.right,
                baseBottomPad
            )
            stageFrame.setPadding(safeInsets.left, 0, safeInsets.right, safeInsets.bottom)
            insets
        }
        ViewCompat.requestApplyInsets(rootLayout)
    }

    private fun createToolbarActionBtn(
        dp: Float,
        label: String,
        desc: String,
        accent: Boolean = false,
        onClick: () -> Unit
    ): TextView {
        val rippleColor = ContextCompat.getColor(context, R.color.fed_ripple_blue)
        val insetV = (6 * dp).toInt()
        val visualBg = FedUiHelper.buildPillRippleDrawable(
            context = context,
            fillColor = Color.TRANSPARENT,
            strokeColor = Color.TRANSPARENT,
            rippleColor = rippleColor,
            cornerRadiusDp = 8f,
            strokeWidthDp = 0f
        )
        return TextView(context).apply {
            text = label
            textSize = 12.5f
            setTypeface(typeface, if (accent) Typeface.BOLD else Typeface.NORMAL)
            setTextColor(
                ContextCompat.getColor(
                    context,
                    if (accent) R.color.accent_blue_text else R.color.text_primary
                )
            )
            gravity = Gravity.CENTER
            minHeight = (48 * dp).toInt()
            minWidth = (44 * dp).toInt()
            isClickable = true
            isFocusable = true
            background = InsetDrawable(visualBg, 0, insetV, 0, insetV)
            setPadding((6 * dp).toInt(), insetV, (6 * dp).toInt(), insetV)
            contentDescription = desc
            setOnClickListener { onClick() }
        }
    }

    private fun updateStageBackdrop() {
        val isAppNight = ThemeHelper.isNightMode(context)
        if (showingSource) {
            stageFrame.setBackgroundColor(ContextCompat.getColor(context, R.color.bg_code_block))
        } else {
            val theme = SequenceDiagramThemes.forNightMode(canvasDark)
            stageFrame.setBackgroundColor(theme.canvasBg)
        }
        val win = window
        if (win != null) {
            WindowInsetsControllerCompat(win, win.decorView).apply {
                isAppearanceLightStatusBars = !isAppNight
                isAppearanceLightNavigationBars = if (showingSource) !isAppNight else !canvasDark
            }
        }
    }

    private fun updateSubtitle(scale: Float) {
        val d = diagram
        if (d == null || showingSource) {
            subtitleText.text = if (d == null) "源码模式" else "${d.participantCount} 参与者 · ${d.stepCount} 步"
            subtitleScaleText.visibility = View.GONE
            return
        }
        subtitleText.text = "${d.participantCount}×${d.stepCount}"
        subtitleScaleText.text = String.format(Locale.US, "· %.1f×", scale)
        subtitleScaleText.visibility = View.VISIBLE
        subtitleText.contentDescription = "${d.participantCount} 位参与者，${d.stepCount} 步"
        subtitleScaleText.contentDescription = String.format(Locale.US, "缩放 %.1f 倍", scale)
    }

    private fun toggleSourceView(show: Boolean) {
        showingSource = show
        sourceToggleBtn.text = if (show) "图表" else "源码"
        sourceScroll.visibility = if (show) View.VISIBLE else View.GONE
        vectorView.visibility = if (show) View.GONE else View.VISIBLE
        themeToggleBtn.visibility = if (show) View.GONE else View.VISIBLE
        fitBtn.visibility = if (!show && diagram != null && vectorView.currentScale() > 1.05f) View.VISIBLE else View.GONE
        updateStageBackdrop()
        updateSubtitle(vectorView.currentScale())
    }

    private fun copySourceToClipboard() {
        val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
        cm?.setPrimaryClip(ClipData.newPlainText("Mermaid sequenceDiagram", source))
        Toast.makeText(context, "已复制时序图源码", Toast.LENGTH_SHORT).show()
    }

    private fun savePngToGalleryAsync() {
        val targetDiagram = diagram
        if (targetDiagram == null) {
            Toast.makeText(context, "当前无可用时序图可保存", Toast.LENGTH_SHORT).show()
            return
        }
        if (isSavingPng) return
        isSavingPng = true
        saveBtn.isEnabled = false
        saveBtn.alpha = 0.45f

        val exportDark = canvasDark
        val appContext = context.applicationContext
        val mainHandler = Handler(Looper.getMainLooper())

        Thread({
            val saved = exportDiagramPngInBackground(appContext, targetDiagram, exportDark)
            mainHandler.post {
                isSavingPng = false
                if (isShowing) {
                    saveBtn.isEnabled = true
                    saveBtn.alpha = 1.0f
                }
                Toast.makeText(
                    appContext,
                    if (saved) "已保存高清时序图到相册" else "保存失败，请重试",
                    Toast.LENGTH_SHORT
                ).show()
            }
        }, "seq-diagram-png-save").start()
    }

    /**
     * Runs entirely on a background thread with a freshly allocated, thread-isolated
     * [SequenceDiagramCanvasPainter] (zero shared mutable Paint/Path/RectF with UI thread).
     */
    private fun exportDiagramPngInBackground(
        appContext: Context,
        targetDiagram: SeqDiagram,
        exportDark: Boolean
    ): Boolean {
        val bmp = SequenceDiagramCanvasPainter().renderToBitmap(
            diagram = targetDiagram,
            scale = 2.5f,
            isDark = exportDark,
            forShareCard = false
        ) ?: return false

        val filename = "iFlyTerm_seq_${System.currentTimeMillis()}.png"
        return try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                val values = ContentValues().apply {
                    put(MediaStore.Images.Media.DISPLAY_NAME, filename)
                    put(MediaStore.Images.Media.MIME_TYPE, "image/png")
                    put(MediaStore.Images.Media.RELATIVE_PATH, "${Environment.DIRECTORY_PICTURES}/iFlyTerm")
                    put(MediaStore.Images.Media.IS_PENDING, 1)
                }
                val resolver = appContext.contentResolver
                val uri = resolver.insert(MediaStore.Images.Media.EXTERNAL_CONTENT_URI, values)
                    ?: return false
                val compressed = try {
                    resolver.openOutputStream(uri)?.use { out ->
                        bmp.compress(Bitmap.CompressFormat.PNG, 100, out)
                    } == true
                } catch (_: Throwable) {
                    false
                }
                if (!compressed) {
                    runCatching { resolver.delete(uri, null, null) }
                    return false
                }
                val doneValues = ContentValues().apply {
                    put(MediaStore.Images.Media.IS_PENDING, 0)
                }
                val updated = runCatching { resolver.update(uri, doneValues, null, null) }.getOrDefault(0)
                if (updated <= 0) {
                    runCatching { resolver.delete(uri, null, null) }
                    return false
                }
                true
            } else {
                val picturesDir = appContext.getExternalFilesDir(Environment.DIRECTORY_PICTURES)
                    ?: return false
                val dir = File(picturesDir, "iFlyTerm")
                if (!dir.exists() && !dir.mkdirs()) return false
                val file = File(dir, filename)
                val compressed = try {
                    FileOutputStream(file).use { out ->
                        bmp.compress(Bitmap.CompressFormat.PNG, 100, out)
                    }
                } catch (_: Throwable) {
                    false
                }
                if (!compressed) {
                    runCatching { file.delete() }
                    return false
                }
                MediaScannerConnection.scanFile(appContext, arrayOf(file.absolutePath), arrayOf("image/png"), null)
                true
            }
        } catch (_: Throwable) {
            false
        } finally {
            bmp.recycle()
        }
    }

    /**
     * Native crisp vector Matrix zoom/pan canvas owning its own UI-thread [SequenceDiagramCanvasPainter].
     */
    private class ZoomableSequenceVectorView(
        context: Context
    ) : View(context) {

        companion object {
            private const val MIN_SCALE = 1.0f
            private const val MIN_ELASTIC_SCALE = 0.85f
            private const val MAX_SCALE = 6.0f
            private const val DOUBLE_TAP_RESET_THRESHOLD = 1.5f
            private const val DOUBLE_TAP_SCALE = 2.5f
            private const val ZOOM_ANIM_MS = 220L
        }

        var onScaleChanged: ((Float) -> Unit)? = null

        private val uiPainter = SequenceDiagramCanvasPainter()
        private var layoutData: SeqDiagramLayout? = null
        private var isDark: Boolean = ThemeHelper.isNightMode(context)

        private val baseMatrix = Matrix()
        private val suppMatrix = Matrix()
        private val drawMatrix = Matrix()
        private val matrixValues = FloatArray(9)
        private val displayRect = RectF()

        private var activeScaleGesture = false
        private var suppressScrollUntilUp = false
        private var lastFocusX = 0f
        private var lastFocusY = 0f
        private var lastReportedScale = -1f
        private var zoomAnimator: ValueAnimator? = null
        private val scroller = OverScroller(context)
        private var lastFlingX = 0
        private var lastFlingY = 0
        private var flingRunning = false

        private val flingRunnable = object : Runnable {
            override fun run() {
                if (!flingRunning) return
                if (scroller.computeScrollOffset()) {
                    val curX = scroller.currX
                    val curY = scroller.currY
                    val dx = (lastFlingX - curX).toFloat()
                    val dy = (lastFlingY - curY).toFloat()
                    lastFlingX = curX
                    lastFlingY = curY
                    if (dx != 0f || dy != 0f) {
                        suppMatrix.postTranslate(dx, dy)
                        clampSuppMatrix(centerOnly = false)
                        applyMatrix()
                    }
                    postOnAnimation(this)
                } else {
                    flingRunning = false
                }
            }
        }

        private val scaleDetector = ScaleGestureDetector(
            context,
            object : ScaleGestureDetector.SimpleOnScaleGestureListener() {
                override fun onScaleBegin(detector: ScaleGestureDetector): Boolean {
                    cancelAnimations()
                    activeScaleGesture = true
                    suppressScrollUntilUp = true
                    lastFocusX = detector.focusX
                    lastFocusY = detector.focusY
                    return true
                }

                override fun onScale(detector: ScaleGestureDetector): Boolean {
                    val raw = detector.scaleFactor
                    if (!raw.isFinite() || raw <= 0f) return false
                    val cur = currentScale()
                    val target = (cur * raw).coerceIn(MIN_ELASTIC_SCALE, MAX_SCALE)
                    val factor = target / cur
                    val panDx = detector.focusX - lastFocusX
                    val panDy = detector.focusY - lastFocusY
                    if (panDx.isFinite() && panDy.isFinite()) {
                        suppMatrix.postTranslate(panDx, panDy)
                    }
                    suppMatrix.postScale(factor, factor, detector.focusX, detector.focusY)
                    lastFocusX = detector.focusX
                    lastFocusY = detector.focusY
                    clampSuppMatrix(centerOnly = target < MIN_SCALE)
                    applyMatrix()
                    return true
                }

                override fun onScaleEnd(detector: ScaleGestureDetector) {
                    activeScaleGesture = false
                }
            }
        )

        private val gestureDetector = GestureDetector(
            context,
            object : GestureDetector.SimpleOnGestureListener() {
                override fun onDown(e: MotionEvent): Boolean {
                    stopFling()
                    return true
                }

                override fun onDoubleTap(e: MotionEvent): Boolean {
                    if (layoutData == null || width <= 0 || height <= 0) return false
                    cancelAnimations()
                    suppressScrollUntilUp = true
                    if (currentScale() >= DOUBLE_TAP_RESET_THRESHOLD) {
                        animateToReset()
                    } else {
                        animateScaleTo(DOUBLE_TAP_SCALE, e.x, e.y)
                    }
                    return true
                }

                override fun onScroll(
                    e1: MotionEvent?,
                    e2: MotionEvent,
                    distanceX: Float,
                    distanceY: Float
                ): Boolean {
                    if (activeScaleGesture || suppressScrollUntilUp || scaleDetector.isInProgress || e2.pointerCount > 1) {
                        return false
                    }
                    suppMatrix.postTranslate(-distanceX, -distanceY)
                    clampSuppMatrix(centerOnly = false)
                    applyMatrix()
                    return true
                }

                override fun onFling(
                    e1: MotionEvent?,
                    e2: MotionEvent,
                    velocityX: Float,
                    velocityY: Float
                ): Boolean {
                    if (activeScaleGesture || suppressScrollUntilUp || scaleDetector.isInProgress) return false
                    startFling(velocityX, velocityY)
                    return true
                }
            }
        )

        init {
            scaleDetector.isQuickScaleEnabled = false
            isClickable = true
            isFocusable = true
        }

        fun setDiagram(d: SeqDiagram?) {
            layoutData = d?.let {
                SequenceDiagramLayouter.layout(it, compact = false, measurer = uiPainter.textMeasurer)
            }
            configureBaseMatrix()
        }

        fun setDarkTheme(dark: Boolean) {
            isDark = dark
            invalidate()
        }

        fun currentScale(): Float {
            suppMatrix.getValues(matrixValues)
            val s = matrixValues[Matrix.MSCALE_X]
            return if (s.isFinite() && s > 0f) s else 1f
        }

        fun animateToReset() {
            cancelAnimations()
            val startVals = FloatArray(9)
            suppMatrix.getValues(startVals)
            val targetVals = FloatArray(9)
            Matrix().getValues(targetVals)
            zoomAnimator = ValueAnimator.ofFloat(0f, 1f).apply {
                duration = ZOOM_ANIM_MS
                interpolator = DecelerateInterpolator()
                addUpdateListener { anim ->
                    val t = anim.animatedValue as Float
                    val interp = FloatArray(9) { i -> startVals[i] + (targetVals[i] - startVals[i]) * t }
                    suppMatrix.setValues(interp)
                    clampSuppMatrix(centerOnly = false)
                    applyMatrix()
                }
                start()
            }
        }

        private fun animateScaleTo(targetScale: Float, fx: Float, fy: Float) {
            cancelAnimations()
            val startScale = currentScale()
            var prevScale = startScale
            zoomAnimator = ValueAnimator.ofFloat(startScale, targetScale.coerceIn(MIN_SCALE, MAX_SCALE)).apply {
                duration = ZOOM_ANIM_MS
                interpolator = DecelerateInterpolator()
                addUpdateListener { anim ->
                    val nextScale = anim.animatedValue as Float
                    val factor = if (prevScale > 0f) nextScale / prevScale else 1f
                    prevScale = nextScale
                    suppMatrix.postScale(factor, factor, fx, fy)
                    clampSuppMatrix(centerOnly = false)
                    applyMatrix()
                }
                start()
            }
        }

        private fun configureBaseMatrix() {
            val l = layoutData ?: return
            if (width <= 0 || height <= 0 || l.width <= 0f || l.height <= 0f) return
            val pad = 12f * resources.displayMetrics.density
            val availW = max(1f, width - pad * 2f)
            val availH = max(1f, height - pad * 2f)
            val fitWScale = availW / l.width
            val fitBothScale = min(fitWScale, availH / l.height)
            val initScale = if (l.height / l.width > 1.35f) fitWScale else fitBothScale

            baseMatrix.reset()
            baseMatrix.postScale(initScale, initScale)
            val scaledW = l.width * initScale
            val scaledH = l.height * initScale
            val dx = (width - scaledW) / 2f
            val dy = if (scaledH < height) (height - scaledH) / 2f else pad
            baseMatrix.postTranslate(dx, dy)
            suppMatrix.reset()
            applyMatrix()
        }

        private fun computeDisplayRect(): Boolean {
            val l = layoutData ?: return false
            drawMatrix.set(baseMatrix)
            drawMatrix.postConcat(suppMatrix)
            displayRect.set(0f, 0f, l.width, l.height)
            drawMatrix.mapRect(displayRect)
            return true
        }

        private fun clampSuppMatrix(centerOnly: Boolean) {
            if (!computeDisplayRect()) return
            val vw = width.toFloat()
            val vh = height.toFloat()
            var dx = 0f
            var dy = 0f
            if (centerOnly || displayRect.width() <= vw) {
                dx = (vw - displayRect.width()) / 2f - displayRect.left
            } else {
                if (displayRect.left > 0f) dx = -displayRect.left
                else if (displayRect.right < vw) dx = vw - displayRect.right
            }
            if (centerOnly || displayRect.height() <= vh) {
                dy = (vh - displayRect.height()) / 2f - displayRect.top
            } else {
                if (displayRect.top > 0f) dy = -displayRect.top
                else if (displayRect.bottom < vh) dy = vh - displayRect.bottom
            }
            if (dx != 0f || dy != 0f) {
                suppMatrix.postTranslate(dx, dy)
            }
        }

        private fun applyMatrix() {
            drawMatrix.set(baseMatrix)
            drawMatrix.postConcat(suppMatrix)
            invalidate()
            val s = currentScale()
            if (kotlin.math.abs(s - lastReportedScale) > 0.01f) {
                lastReportedScale = s
                onScaleChanged?.invoke(s)
            }
        }

        private fun startFling(vx: Float, vy: Float) {
            if (!computeDisplayRect()) return
            val vw = width
            val vh = height
            val minX = 0
            val maxX = max(0, (displayRect.width() - vw).roundToInt())
            val minY = 0
            val maxY = max(0, (displayRect.height() - vh).roundToInt())
            if (maxX == 0 && maxY == 0) return
            val startX = (-displayRect.left).roundToInt().coerceIn(minX, maxX)
            val startY = (-displayRect.top).roundToInt().coerceIn(minY, maxY)
            lastFlingX = startX
            lastFlingY = startY
            scroller.forceFinished(true)
            scroller.fling(startX, startY, (-vx).roundToInt(), (-vy).roundToInt(), minX, maxX, minY, maxY)
            flingRunning = true
            postOnAnimation(flingRunnable)
        }

        private fun stopFling() {
            flingRunning = false
            scroller.forceFinished(true)
            removeCallbacks(flingRunnable)
        }

        private fun cancelAnimations() {
            zoomAnimator?.cancel()
            zoomAnimator = null
            stopFling()
        }

        override fun onSizeChanged(w: Int, h: Int, oldw: Int, oldh: Int) {
            super.onSizeChanged(w, h, oldw, oldh)
            configureBaseMatrix()
        }

        override fun onDetachedFromWindow() {
            cancelAnimations()
            super.onDetachedFromWindow()
        }

        override fun performClick(): Boolean = super.performClick()

        override fun onTouchEvent(event: MotionEvent): Boolean {
            if (layoutData == null) return super.onTouchEvent(event)
            scaleDetector.onTouchEvent(event)
            gestureDetector.onTouchEvent(event)
            when (event.actionMasked) {
                MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                    activeScaleGesture = false
                    suppressScrollUntilUp = false
                    if (currentScale() < MIN_SCALE) {
                        animateToReset()
                    }
                    if (event.actionMasked == MotionEvent.ACTION_UP) performClick()
                }
            }
            return true
        }

        override fun onDraw(canvas: Canvas) {
            super.onDraw(canvas)
            val l = layoutData ?: return
            val theme = SequenceDiagramThemes.forNightMode(isDark)
            canvas.save()
            canvas.concat(drawMatrix)
            uiPainter.drawDiagramUnits(canvas, l, theme, shareCardBg = false)
            canvas.restore()
        }
    }
}
