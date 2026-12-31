package io.qzz.ifly.agychat

import android.content.Context
import android.content.ContextWrapper
import android.graphics.Color
import android.graphics.Typeface
import android.os.Bundle
import android.text.TextUtils
import android.view.Gravity
import android.view.MotionEvent
import android.view.ScaleGestureDetector
import android.view.View
import android.view.ViewGroup
import android.view.WindowManager
import android.widget.HorizontalScrollView
import android.widget.ImageButton
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import androidx.activity.ComponentDialog
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import io.noties.markwon.Markwon

/**
 * Wave 3 W3-D: Edge-to-Edge fullscreen Markdown Wide Table viewer (`ComponentDialog`).
 *
 * Reuses the `SequenceDiagramFullscreenDialog` lifecycle & window contract:
 * - Binds host `LifecycleOwner` (`DefaultLifecycleObserver.onDestroy` -> auto-dismiss, zero `WindowLeaked`).
 * - Explicit `FLAG_DRAWS_SYSTEM_BAR_BACKGROUNDS`, synchronized status/nav bar icon luminance.
 * - Sticky table header synced horizontally with bidirectional (H + V) scrollable body + font size zoom + Copy Markdown.
 */
class Wave3TableFullscreenDialog(
    private val hostContext: Context,
    private val table: MarkdownRichSegmenter.Segment.Table,
    private val markwon: Markwon,
    private val onOpenUrl: (String) -> Unit,
    private val onCopyMarkdown: (String) -> Unit
) : ComponentDialog(hostContext, R.style.Theme_AgyChat) {

    private var lifecycleObserver: DefaultLifecycleObserver? = null
    private var hostLifecycleOwner: LifecycleOwner? = null
    private var cellFontSp: Float = 13f
    private var scaleDetector: ScaleGestureDetector? = null
    private var scaleAccum: Float = 1f
    private var lastPinchRenderMs: Long = 0L
    private var renderGridRef: (() -> Unit)? = null
    private var pinchCancelledChildren: Boolean = false
    private var bodyHScrollRef: HorizontalScrollView? = null
    private var headerHScrollRef: HorizontalScrollView? = null
    private var bodyVScrollRef: ScrollView? = null

    override fun dispatchTouchEvent(ev: MotionEvent): Boolean {
        val sd = scaleDetector
        if (sd != null) {
            sd.onTouchEvent(ev)
            if (ev.actionMasked == MotionEvent.ACTION_UP || ev.actionMasked == MotionEvent.ACTION_CANCEL) {
                val wasPinching = pinchCancelledChildren
                pinchCancelledChildren = false
                if (wasPinching) return true
            } else if (sd.isInProgress || ev.pointerCount >= 2) {
                if (!pinchCancelledChildren) {
                    pinchCancelledChildren = true
                    val cancelEv = MotionEvent.obtain(ev)
                    cancelEv.action = MotionEvent.ACTION_CANCEL
                    super.dispatchTouchEvent(cancelEv)
                    cancelEv.recycle()
                }
                return true
            }
        }
        return super.dispatchTouchEvent(ev)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val night = ThemeHelper.isNightMode(hostContext)
        configureFullscreenWindow(night)

        val dp = hostContext.resources.displayMetrics.density
        val bgRoot = ContextCompat.getColor(hostContext, R.color.bg_root)
        val bgSurface = ContextCompat.getColor(hostContext, R.color.bg_surface)
        val bgHeader = ContextCompat.getColor(hostContext, R.color.bg_code_header)
        val borderColor = ContextCompat.getColor(hostContext, R.color.border_subtle)
        val textPrimary = ContextCompat.getColor(hostContext, R.color.text_primary)
        val textSecondary = ContextCompat.getColor(hostContext, R.color.text_secondary)
        val accentBlue = ContextCompat.getColor(hostContext, R.color.accent_blue_text)

        val root = LinearLayout(hostContext).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(bgRoot)
        }

        // --- Top Bar (44dp+ touch targets) ---
        val topBar = LinearLayout(hostContext).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setBackgroundColor(bgSurface)
            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
        }
        val btnClose = ImageButton(hostContext).apply {
            setImageResource(R.drawable.ic_clear_search)
            setColorFilter(textPrimary)
            setBackgroundResource(R.drawable.bg_option_normal_ripple)
            contentDescription = "退出全屏表格"
            setOnClickListener { dismiss() }
        }
        val tvTitle = TextView(hostContext).apply {
            text = "表格全屏 · ${table.headers.size}列×${table.rows.size}行"
            textSize = 14.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(textPrimary)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setPadding((10 * dp).toInt(), 0, (6 * dp).toInt(), 0)
        }

        fun makeTopChip(label: String, fg: Int, onClick: () -> Unit): TextView = TextView(hostContext).apply {
            text = label
            textSize = 12.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(fg)
            gravity = Gravity.CENTER
            minWidth = (44 * dp).toInt()
            minHeight = (44 * dp).toInt()
            setBackgroundResource(R.drawable.bg_option_normal_ripple)
            setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt())
            isClickable = true
            isFocusable = true
            setOnClickListener { onClick() }
        }

        val gridHost = LinearLayout(hostContext).apply {
            orientation = LinearLayout.VERTICAL
        }

        lateinit var renderGrid: () -> Unit
        val btnZoomOut = makeTopChip("A-", textSecondary) {
            cellFontSp = (cellFontSp - 1f).coerceAtLeast(11f)
            renderGrid()
        }
        val btnZoomIn = makeTopChip("A+", textSecondary) {
            cellFontSp = (cellFontSp + 1f).coerceAtMost(18f)
            renderGrid()
        }
        val btnCopy = makeTopChip("复制 MD", accentBlue) {
            onCopyMarkdown(table.rawMarkdown)
        }

        topBar.addView(btnClose, LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()))
        topBar.addView(tvTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        topBar.addView(btnZoomOut, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (4 * dp).toInt() })
        topBar.addView(btnZoomIn, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (4 * dp).toInt() })
        topBar.addView(btnCopy)
        root.addView(topBar)

        root.addView(
            View(hostContext).apply { setBackgroundColor(borderColor) },
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (1 * dp).toInt().coerceAtLeast(1))
        )
        root.addView(gridHost, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f))

        renderGrid = {
            val prevHScroll = bodyHScrollRef
            val prevVScroll = bodyVScrollRef
            val prevMaxX = prevHScroll?.let { hs -> (hs.getChildAt(0)?.width ?: 0) - hs.width }?.coerceAtLeast(0) ?: 0
            val prevMaxY = prevVScroll?.let { vs -> (vs.getChildAt(0)?.height ?: 0) - vs.height }?.coerceAtLeast(0) ?: 0
            val ratioX = if (prevMaxX > 0 && prevHScroll != null) (prevHScroll.scrollX.toFloat() / prevMaxX).coerceIn(0f, 1f) else 0f
            val ratioY = if (prevMaxY > 0 && prevVScroll != null) (prevVScroll.scrollY.toFloat() / prevMaxY).coerceIn(0f, 1f) else 0f

            gridHost.removeAllViews()
            val colCount = table.headers.size
            val colWidths = IntArray(colCount) { c ->
                var maxLen = table.headers[c].length
                for (r in 0 until minOf(table.rows.size, 60)) {
                    val cellLen = table.rows[r].getOrElse(c) { "" }.length
                    if (cellLen > maxLen) maxLen = cellLen
                }
                val px = ((maxLen.coerceIn(6, 36) * (cellFontSp * 0.72f) + 26f) * dp).toInt()
                px.coerceIn((88 * dp).toInt(), (280 * dp).toInt())
            }
            val totalWidth = colWidths.sum()
            val dividerPx = (1 * dp).toInt().coerceAtLeast(1)
            val zebraColor = ContextCompat.getColor(hostContext, R.color.bg_card_tool)

            fun buildRow(cells: List<String>, isHeader: Boolean, rowIndex: Int): LinearLayout {
                return LinearLayout(hostContext).apply {
                    orientation = LinearLayout.HORIZONTAL
                    setBackgroundColor(
                        when {
                            isHeader -> bgHeader
                            rowIndex % 2 == 1 -> zebraColor
                            else -> bgRoot
                        }
                    )
                    for (c in 0 until colCount) {
                        val align = table.alignments.getOrElse(c) { MarkdownRichSegmenter.ColAlign.LEFT }
                        val tv = TextView(hostContext).apply {
                            textSize = cellFontSp
                            setTypeface(null, if (isHeader) Typeface.BOLD else Typeface.NORMAL)
                            setTextColor(if (isHeader) textPrimary else textSecondary)
                            setPadding((10 * dp).toInt(), (9 * dp).toInt(), (10 * dp).toInt(), (9 * dp).toInt())
                            gravity = when (align) {
                                MarkdownRichSegmenter.ColAlign.CENTER -> Gravity.CENTER
                                MarkdownRichSegmenter.ColAlign.RIGHT -> Gravity.END or Gravity.CENTER_VERTICAL
                                MarkdownRichSegmenter.ColAlign.LEFT -> Gravity.START or Gravity.CENTER_VERTICAL
                            }
                            setLineSpacing(0f, 1.25f)
                            MarkdownTableRenderer.bindCellTextWithLinks(
                                this,
                                cells.getOrElse(c) { "" },
                                markwon,
                                onOpenUrl
                            )
                        }
                        addView(tv, LinearLayout.LayoutParams(colWidths[c], ViewGroup.LayoutParams.WRAP_CONTENT))
                        if (c < colCount - 1) {
                            addView(
                                View(hostContext).apply { setBackgroundColor(borderColor) },
                                LinearLayout.LayoutParams(dividerPx, ViewGroup.LayoutParams.MATCH_PARENT)
                            )
                        }
                    }
                }
            }

            // Sticky Header HorizontalScrollView synced with Body HorizontalScrollView
            var syncingScroll = false
            val headerHScroll = HorizontalScrollView(hostContext).apply {
                isHorizontalScrollBarEnabled = false
                addView(
                    buildRow(table.headers, isHeader = true, rowIndex = -1),
                    ViewGroup.LayoutParams(totalWidth + dividerPx * (colCount - 1).coerceAtLeast(0), ViewGroup.LayoutParams.WRAP_CONTENT)
                )
            }
            val bodyCol = LinearLayout(hostContext).apply { orientation = LinearLayout.VERTICAL }
            table.rows.forEachIndexed { idx, row ->
                bodyCol.addView(buildRow(row, isHeader = false, rowIndex = idx))
                bodyCol.addView(
                    View(hostContext).apply { setBackgroundColor(borderColor) },
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, dividerPx)
                )
            }
            val bodyHScroll = HorizontalScrollView(hostContext).apply {
                isHorizontalScrollBarEnabled = true
                addView(
                    bodyCol,
                    ViewGroup.LayoutParams(totalWidth + dividerPx * (colCount - 1).coerceAtLeast(0), ViewGroup.LayoutParams.WRAP_CONTENT)
                )
            }
            headerHScroll.setOnScrollChangeListener { _, scrollX, _, _, _ ->
                if (!syncingScroll) {
                    syncingScroll = true
                    bodyHScroll.scrollTo(scrollX, bodyHScroll.scrollY)
                    syncingScroll = false
                }
            }
            bodyHScroll.setOnScrollChangeListener { _, scrollX, _, _, _ ->
                if (!syncingScroll) {
                    syncingScroll = true
                    headerHScroll.scrollTo(scrollX, headerHScroll.scrollY)
                    syncingScroll = false
                }
            }
            val bodyVScroll = ScrollView(hostContext).apply {
                isVerticalScrollBarEnabled = true
                addView(bodyHScroll)
            }
            headerHScrollRef = headerHScroll
            bodyHScrollRef = bodyHScroll
            bodyVScrollRef = bodyVScroll
            gridHost.addView(headerHScroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            gridHost.addView(
                View(hostContext).apply { setBackgroundColor(borderColor) },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, dividerPx)
            )
            gridHost.addView(bodyVScroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f))
            if (ratioX > 0f || ratioY > 0f) {
                bodyHScroll.post {
                    val newMaxX = ((bodyHScroll.getChildAt(0)?.width ?: 0) - bodyHScroll.width).coerceAtLeast(0)
                    val newMaxY = ((bodyVScroll.getChildAt(0)?.height ?: 0) - bodyVScroll.height).coerceAtLeast(0)
                    val targetX = (ratioX * newMaxX).toInt()
                    val targetY = (ratioY * newMaxY).toInt()
                    headerHScroll.scrollTo(targetX, 0)
                    bodyHScroll.scrollTo(targetX, 0)
                    bodyVScroll.scrollTo(0, targetY)
                }
            }
        }

        renderGridRef = renderGrid
        scaleDetector = ScaleGestureDetector(
            hostContext,
            object : ScaleGestureDetector.SimpleOnScaleGestureListener() {
                override fun onScaleBegin(detector: ScaleGestureDetector): Boolean {
                    scaleAccum = 1f
                    return true
                }

                override fun onScale(detector: ScaleGestureDetector): Boolean {
                    scaleAccum *= detector.scaleFactor
                    val now = android.os.SystemClock.uptimeMillis()
                    var nextSp = cellFontSp
                    if (scaleAccum >= 1.12f) {
                        nextSp = (cellFontSp + 1f).coerceAtMost(18f)
                        scaleAccum = 1f
                    } else if (scaleAccum <= 0.89f) {
                        nextSp = (cellFontSp - 1f).coerceAtLeast(11f)
                        scaleAccum = 1f
                    }
                    if (nextSp != cellFontSp && (now - lastPinchRenderMs) >= 80L) {
                        cellFontSp = nextSp
                        lastPinchRenderMs = now
                        renderGridRef?.invoke()
                    }
                    return true
                }
            }
        )
        renderGrid()

        // Apply Edge-to-Edge insets
        val baseTopPad = topBar.paddingTop
        ViewCompat.setOnApplyWindowInsetsListener(root) { _, insets ->
            val bars = insets.getInsets(WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout())
            root.setPadding(bars.left, 0, bars.right, bars.bottom)
            topBar.setPadding(topBar.paddingLeft, baseTopPad + bars.top, topBar.paddingRight, topBar.paddingBottom)
            WindowInsetsCompat.CONSUMED
        }

        setContentView(root)
        ViewCompat.requestApplyInsets(root)

        // Bind host LifecycleOwner to prevent WindowLeaked on Activity destroy/rotation
        val owner = findLifecycleOwner(hostContext)
        hostLifecycleOwner = owner
        if (owner != null) {
            val obs = object : DefaultLifecycleObserver {
                override fun onDestroy(owner: LifecycleOwner) {
                    if (isShowing) runCatching { dismiss() }
                }
            }
            lifecycleObserver = obs
            owner.lifecycle.addObserver(obs)
        }
        setOnDismissListener {
            lifecycleObserver?.let { obs -> hostLifecycleOwner?.lifecycle?.removeObserver(obs) }
            lifecycleObserver = null
            hostLifecycleOwner = null
        }
    }

    @Suppress("DEPRECATION")
    private fun configureFullscreenWindow(night: Boolean) {
        val w = window ?: return
        w.setLayout(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT)
        w.clearFlags(
            WindowManager.LayoutParams.FLAG_TRANSLUCENT_STATUS or
                WindowManager.LayoutParams.FLAG_TRANSLUCENT_NAVIGATION
        )
        w.addFlags(WindowManager.LayoutParams.FLAG_DRAWS_SYSTEM_BAR_BACKGROUNDS)
        WindowCompat.setDecorFitsSystemWindows(w, false)
        w.statusBarColor = Color.TRANSPARENT
        w.navigationBarColor = Color.TRANSPARENT
        WindowInsetsControllerCompat(w, w.decorView).apply {
            isAppearanceLightStatusBars = !night
            isAppearanceLightNavigationBars = !night
        }
    }

    private fun findLifecycleOwner(ctx: Context): LifecycleOwner? {
        var cur: Context? = ctx
        while (cur != null) {
            if (cur is LifecycleOwner) return cur
            cur = if (cur is ContextWrapper) cur.baseContext else null
        }
        return null
    }
}
