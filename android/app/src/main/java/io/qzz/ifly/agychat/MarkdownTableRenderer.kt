package io.qzz.ifly.agychat

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.graphics.Color
import android.graphics.Typeface
import android.text.SpannableStringBuilder
import android.text.Spanned
import android.text.style.ClickableSpan
import android.text.style.URLSpan
import android.view.Gravity
import android.view.MotionEvent
import android.view.View
import android.view.ViewConfiguration
import android.view.ViewGroup
import android.widget.HorizontalScrollView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import com.google.android.material.button.MaterialButton
import io.noties.markwon.Markwon
import kotlin.math.abs

/**
 * Splits Markdown into Prose, Fenced Code, and GFM Table segments so tables and code blocks
 * render as native scrollable / interactive cards instead of cramped single-TextView spans.
 */
object MarkdownRichSegmenter {
    enum class ColAlign { LEFT, CENTER, RIGHT }

    sealed class Segment {
        data class Prose(val markdown: String) : Segment()
        data class Code(val lang: String, val code: String, val closed: Boolean = true) : Segment()
        data class Table(
            val headers: List<String>,
            val alignments: List<ColAlign>,
            val rows: List<List<String>>,
            val rawMarkdown: String
        ) : Segment()
    }

    private val sepCellRe = Regex("""^:?-{1,}:?$""")
    private val mdStripLinkRe = Regex("""\[([^\]]+)]\([^)]+\)""")
    private val mdStripInlineRe = Regex("""[`*_~]""")

    fun splitSegments(markdown: String): List<Segment> {
        if (markdown.isEmpty()) return listOf(Segment.Prose(markdown))
        val out = mutableListOf<Segment>()
        for (seg in splitFencedSegments(markdown)) {
            when (seg) {
                is FencedSegment.Text -> appendProseAndTables(seg.markdown, out)
                is FencedSegment.Code -> {
                    val lang = seg.lang.trim()
                    val code = seg.code.trimEnd('\r', '\n')
                    if (code.isNotBlank()) {
                        out.add(Segment.Code(lang, code, seg.closed))
                    }
                }
            }
        }
        return if (out.isEmpty()) listOf(Segment.Prose(markdown)) else out
    }

    private fun appendProseAndTables(chunk: String, out: MutableList<Segment>) {
        if (!chunk.contains('|')) {
            val t = chunk.trim()
            if (t.isNotEmpty()) out.add(Segment.Prose(t))
            return
        }
        val lines = chunk.replace("\r\n", "\n").split('\n')
        val proseBuf = StringBuilder()
        fun flushProse() {
            val s = proseBuf.toString().trim()
            if (s.isNotEmpty()) out.add(Segment.Prose(s))
            proseBuf.setLength(0)
        }

        var i = 0
        while (i < lines.size) {
            if (i + 1 < lines.size) {
                val headerCells = parsePipeRow(lines[i])
                val sepCells = parsePipeRow(lines[i + 1])
                if (headerCells != null && sepCells != null &&
                    headerCells.isNotEmpty() &&
                    sepCells.size == headerCells.size &&
                    sepCells.all { sepCellRe.matches(it.trim()) }
                ) {
                    flushProse()
                    val alignments = sepCells.map { cell ->
                        val t = cell.trim()
                        val left = t.startsWith(':')
                        val right = t.endsWith(':')
                        when {
                            left && right -> ColAlign.CENTER
                            right -> ColAlign.RIGHT
                            else -> ColAlign.LEFT
                        }
                    }
                    val rawLines = mutableListOf(lines[i], lines[i + 1])
                    val rows = mutableListOf<List<String>>()
                    var j = i + 2
                    while (j < lines.size) {
                        val line = lines[j]
                        if (line.isBlank()) break
                        val trimmed = line.trimStart()
                        if (trimmed.startsWith('#') || trimmed.startsWith('>')) break
                        val rowCells = parsePipeRow(line) ?: break
                        rawLines.add(line)
                        val normalized = MutableList(headerCells.size) { idx ->
                            if (idx < rowCells.size) rowCells[idx] else ""
                        }
                        if (rowCells.size > headerCells.size) {
                            normalized[headerCells.size - 1] =
                                rowCells.subList(headerCells.size - 1, rowCells.size).joinToString(" | ")
                        }
                        rows.add(normalized)
                        j++
                    }
                    out.add(
                        Segment.Table(
                            headers = headerCells,
                            alignments = alignments,
                            rows = rows,
                            rawMarkdown = rawLines.joinToString("\n")
                        )
                    )
                    i = j
                    continue
                }
            }
            if (proseBuf.isNotEmpty()) proseBuf.append('\n')
            proseBuf.append(lines[i])
            i++
        }
        flushProse()
    }

    /**
     * Parses a GFM table row while respecting escaped pipes `\|` and pipes inside inline code
     * spans (including multi-backtick runs such as `` ``a|b`` ``). Supports 1-column tables when
     * both outer pipes are present (`| col |`).
     */
    internal fun parsePipeRow(rawLine: String): List<String>? {
        val trimmed = rawLine.trim()
        if (!trimmed.contains('|')) return null
        val hasOuterStart = trimmed.startsWith('|')
        val hasOuterEnd = hasUnescapedTrailingPipe(trimmed)
        var inner = trimmed
        if (hasOuterStart) inner = inner.substring(1)
        if (hasOuterEnd && inner.isNotEmpty()) inner = inner.substring(0, inner.length - 1)

        val cells = mutableListOf<String>()
        val cur = StringBuilder()
        var idx = 0
        while (idx < inner.length) {
            val ch = inner[idx]
            if (ch == '\\' && idx + 1 < inner.length && inner[idx + 1] == '|') {
                cur.append('|')
                idx += 2
                continue
            }
            if (ch == '`') {
                // Count opening backtick run and only enter code span if a matching closing run exists.
                var run = 0
                while (idx + run < inner.length && inner[idx + run] == '`') run++
                val closeIdx = findClosingBacktickRun(inner, idx + run, run)
                if (closeIdx >= 0) {
                    cur.append(inner, idx, closeIdx + run)
                    idx = closeIdx + run
                    continue
                }
                cur.append(inner, idx, idx + run)
                idx += run
                continue
            }
            if (ch == '|') {
                cells.add(cur.toString().trim())
                cur.setLength(0)
                idx++
                continue
            }
            cur.append(ch)
            idx++
        }
        cells.add(cur.toString().trim())
        return if (cells.size >= 2 || (hasOuterStart && hasOuterEnd && cells.size == 1 && cells[0].isNotEmpty())) {
            cells
        } else {
            null
        }
    }

    private fun hasUnescapedTrailingPipe(s: String): Boolean {
        if (!s.endsWith('|')) return false
        var backslashes = 0
        var i = s.length - 2
        while (i >= 0 && s[i] == '\\') {
            backslashes++
            i--
        }
        return backslashes % 2 == 0
    }

    private fun findClosingBacktickRun(s: String, start: Int, runLen: Int): Int {
        var i = start
        while (i < s.length) {
            if (s[i] == '`') {
                var r = 0
                while (i + r < s.length && s[i + r] == '`') r++
                if (r == runLen) return i
                i += r
            } else {
                i++
            }
        }
        return -1
    }

    internal fun stripMarkdownForMeasure(cell: String): String {
        val noLinks = mdStripLinkRe.replace(cell, "$1")
        return mdStripInlineRe.replace(noLinks, "").trim()
    }

    internal fun displayUnits(text: String): Float {
        var units = 0f
        for (ch in text) {
            units += if (ch.code > 0x7F) 1.95f else 1.0f
        }
        return units
    }
}

/**
 * Renders GFM Markdown tables cleanly on narrow mobile screens:
 * - Horizontal-scrolling native grid with smart per-column width clamping (no vertical char squishing)
 * - One-tap switch to Key-Value Card mode for effortless vertical scanning of 6+ column tables
 * - Styled fullscreen bottom-sheet viewer + single-cell long-press copy & raw Markdown copy
 */
object MarkdownTableRenderer {
    private const val INITIAL_INLINE_ROW_LIMIT = 15

    fun createTableCard(
        context: Context,
        table: MarkdownRichSegmenter.Segment.Table,
        markwon: Markwon,
        onOpenUrl: (String) -> Unit,
        onCopyMarkdown: (String) -> Unit,
        allowFullscreen: Boolean = true,
        initialCardMode: Boolean = false,
        collapseLargeTable: Boolean = allowFullscreen
    ): LinearLayout {
        val dp = context.resources.displayMetrics.density
        val card = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_code_card)
        }

        val colCount = table.headers.size
        val rowCount = table.rows.size
        val isWide = colCount >= 4
        var cardMode = initialCardMode
        var rowsExpanded = !collapseLargeTable || rowCount <= INITIAL_INLINE_ROW_LIMIT
        var appendRemainingRows: (() -> Unit)? = null

        // Top toolbar
        val headerBar = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setBackgroundColor(ContextCompat.getColor(context, R.color.bg_code_header))
            setPadding((10 * dp).toInt(), (6 * dp).toInt(), (8 * dp).toInt(), (6 * dp).toInt())
        }
        val tvMeta = TextView(context).apply {
            text = if (isWide && !cardMode) {
                "表格 · ${colCount}列×${rowCount}行 · 可横滑"
            } else {
                "表格 · ${colCount}列×${rowCount}行"
            }
            textSize = 11f
            setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            maxLines = 1
        }
        headerBar.addView(tvMeta, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

        fun makeActionChip(label: String): TextView = TextView(context).apply {
            text = label
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(context, R.color.accent_blue))
            setPadding((8 * dp).toInt(), (3 * dp).toInt(), (8 * dp).toInt(), (3 * dp).toInt())
            isClickable = true
            isFocusable = true
        }

        val btnToggleMode = makeActionChip(if (cardMode) "表格视图" else "卡片视图")
        val btnFullscreen = if (allowFullscreen) makeActionChip("全屏") else null
        val btnCopy = makeActionChip("复制")

        headerBar.addView(btnToggleMode)
        if (btnFullscreen != null) headerBar.addView(btnFullscreen)
        headerBar.addView(btnCopy)
        card.addView(headerBar)

        card.addView(
            View(context).apply {
                setBackgroundColor(ContextCompat.getColor(context, R.color.border_subtle))
            },
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (1 * dp).toInt().coerceAtLeast(1))
        )

        // Content container swapped between Table and Card views
        val bodySlot = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
        }
        card.addView(
            bodySlot,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // Bottom lazy-expand bar for large tables (> 15 rows) to avoid synchronous main-thread jank
        val expandBar = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_HORIZONTAL
            setBackgroundColor(ContextCompat.getColor(context, R.color.bg_code_header))
            visibility = View.GONE
        }
        expandBar.addView(
            View(context).apply {
                setBackgroundColor(ContextCompat.getColor(context, R.color.border_subtle))
            },
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (1 * dp).toInt().coerceAtLeast(1))
        )
        val btnExpandRows = TextView(context).apply {
            textSize = 12f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.accent_blue_text))
            setBackgroundResource(R.drawable.bg_option_selected_ripple)
            gravity = Gravity.CENTER
            minHeight = (36 * dp).toInt()
            setPadding((16 * dp).toInt(), (6 * dp).toInt(), (16 * dp).toInt(), (6 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        expandBar.addView(
            btnExpandRows,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (7 * dp).toInt()
                bottomMargin = (7 * dp).toInt()
            }
        )
        card.addView(
            expandBar,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        fun renderBody() {
            bodySlot.removeAllViews()
            tvMeta.text = if (isWide && !cardMode) {
                "表格 · ${colCount}列×${rowCount}行 · 可横滑"
            } else {
                "表格 · ${colCount}列×${rowCount}行"
            }
            btnToggleMode.text = if (cardMode) "表格视图" else "卡片视图"
            val limit = if (rowsExpanded) rowCount else INITIAL_INLINE_ROW_LIMIT
            val (view, appender) = if (cardMode) {
                buildCardListView(context, table, markwon, onOpenUrl, limit)
            } else {
                buildHorizontalGridView(context, table, markwon, onOpenUrl, limit)
            }
            appendRemainingRows = appender
            bodySlot.addView(view)
            val remaining = rowCount - limit
            if (!rowsExpanded && remaining > 0 && appender != null) {
                btnExpandRows.text = "展开剩余 $remaining 行 ▾"
                expandBar.visibility = View.VISIBLE
            } else {
                expandBar.visibility = View.GONE
            }
        }

        btnExpandRows.setOnClickListener {
            if (!rowsExpanded) {
                rowsExpanded = true
                expandBar.visibility = View.GONE
                val appender = appendRemainingRows
                appendRemainingRows = null
                appender?.invoke()
            }
        }

        btnToggleMode.setOnClickListener {
            cardMode = !cardMode
            renderBody()
        }
        btnFullscreen?.setOnClickListener {
            showFullscreenTableSheet(context, table, markwon, onOpenUrl, onCopyMarkdown, cardMode)
        }
        btnCopy.setOnClickListener {
            onCopyMarkdown(table.rawMarkdown)
        }

        renderBody()
        return card
    }

    private fun computeColumnWidthsPx(
        context: Context,
        table: MarkdownRichSegmenter.Segment.Table
    ): IntArray {
        val dm = context.resources.displayMetrics
        val dp = dm.density
        val colCount = table.headers.size
        val rawPx = IntArray(colCount)
        var totalPx = 0

        for (c in 0 until colCount) {
            var maxUnits = MarkdownRichSegmenter.displayUnits(
                MarkdownRichSegmenter.stripMarkdownForMeasure(table.headers[c])
            )
            // Sample up to 60 rows to keep measurement O(1) even on large tables.
            val sampleLimit = minOf(table.rows.size, 60)
            for (r in 0 until sampleLimit) {
                val cell = table.rows[r].getOrNull(c).orEmpty()
                val units = MarkdownRichSegmenter.displayUnits(
                    MarkdownRichSegmenter.stripMarkdownForMeasure(cell)
                )
                if (units > maxUnits) maxUnits = units
            }
            val minDp = if (maxUnits <= 4.5f) 56f else 76f
            val widthDp = (maxUnits * 7.6f + 26f).coerceIn(minDp, 220f)
            val px = (widthDp * dp).toInt()
            rawPx[c] = px
            totalPx += px
        }

        // Expand cleanly to fill card width when table fits in viewport.
        val targetMinTotal = (dm.widthPixels - (52 * dp).toInt()).coerceAtLeast((260 * dp).toInt())
        if (totalPx in 1 until targetMinTotal) {
            val scale = targetMinTotal.toFloat() / totalPx.toFloat()
            for (c in 0 until colCount) {
                rawPx[c] = (rawPx[c] * scale).toInt()
            }
        }
        return rawPx
    }

    private fun buildHorizontalGridView(
        context: Context,
        table: MarkdownRichSegmenter.Segment.Table,
        markwon: Markwon,
        onOpenUrl: (String) -> Unit,
        initialRowLimit: Int
    ): Pair<View, (() -> Unit)?> {
        val dp = context.resources.displayMetrics.density
        val isNight = ThemeHelper.isNightMode(context)
        val colWidths = computeColumnWidthsPx(context, table)
        val borderColor = ContextCompat.getColor(context, R.color.border_subtle)
        val headerBg = ContextCompat.getColor(context, R.color.bg_code_header)
        val stripeBg = if (isNight) Color.argb(18, 255, 255, 255) else Color.argb(12, 15, 23, 42)
        val primaryText = ContextCompat.getColor(context, R.color.text_primary)
        val highlight = ContextCompat.getColor(context, R.color.text_highlight)
        val padH = (10 * dp).toInt()
        val padV = (8 * dp).toInt()
        val divPx = (1 * dp).toInt().coerceAtLeast(1)

        val grid = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
        }

        fun gravityFor(col: Int): Int = when (table.alignments.getOrNull(col)) {
            MarkdownRichSegmenter.ColAlign.CENTER -> Gravity.CENTER_HORIZONTAL
            MarkdownRichSegmenter.ColAlign.RIGHT -> Gravity.END
            else -> Gravity.START
        }

        fun makeCell(text: String, widthPx: Int, col: Int, isHeader: Boolean): TextView {
            return TextView(context).apply {
                textSize = if (isHeader) 12.5f else 13f
                setTextColor(primaryText)
                highlightColor = highlight
                setLineSpacing(0f, 1.24f)
                gravity = gravityFor(col) or Gravity.CENTER_VERTICAL
                setPadding(padH, padV, padH, padV)
                if (isHeader) {
                    setTypeface(typeface, Typeface.BOLD)
                }
                bindCellTextWithLinks(this, text.ifBlank { "—" }, markwon, onOpenUrl)
                setOnLongClickListener {
                    val plain = MarkdownRichSegmenter.stripMarkdownForMeasure(text)
                    val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                    cm.setPrimaryClip(ClipData.newPlainText("table_cell", plain))
                    Toast.makeText(context, "已复制单元格内容", Toast.LENGTH_SHORT).show()
                    true
                }
                layoutParams = LinearLayout.LayoutParams(widthPx, ViewGroup.LayoutParams.MATCH_PARENT)
            }
        }

        fun addRow(cells: List<String>, isHeader: Boolean, rowIndex: Int) {
            val row = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                if (isHeader) {
                    setBackgroundColor(headerBg)
                } else if (rowIndex % 2 == 1) {
                    setBackgroundColor(stripeBg)
                }
            }
            for (c in colWidths.indices) {
                if (c > 0) {
                    row.addView(
                        View(context).apply { setBackgroundColor(borderColor) },
                        LinearLayout.LayoutParams(divPx, ViewGroup.LayoutParams.MATCH_PARENT)
                    )
                }
                row.addView(makeCell(cells.getOrNull(c).orEmpty(), colWidths[c], c, isHeader))
            }
            grid.addView(
                row,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
            grid.addView(
                View(context).apply { setBackgroundColor(borderColor) },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, divPx)
            )
        }

        addRow(table.headers, isHeader = true, rowIndex = 0)
        val initialCount = minOf(table.rows.size, initialRowLimit)
        for (idx in 0 until initialCount) {
            addRow(table.rows[idx], isHeader = false, rowIndex = idx)
        }

        val appender: (() -> Unit)? = if (initialCount < table.rows.size) {
            {
                for (idx in initialCount until table.rows.size) {
                    addRow(table.rows[idx], isHeader = false, rowIndex = idx)
                }
            }
        } else {
            null
        }

        val scrollView = HorizontalScrollView(context).apply {
            isHorizontalScrollBarEnabled = true
            isScrollbarFadingEnabled = false
            overScrollMode = View.OVER_SCROLL_IF_CONTENT_SCROLLS
            addView(
                grid,
                ViewGroup.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
        }
        return scrollView to appender
    }

    private fun buildCardListView(
        context: Context,
        table: MarkdownRichSegmenter.Segment.Table,
        markwon: Markwon,
        onOpenUrl: (String) -> Unit,
        initialRowLimit: Int
    ): Pair<View, (() -> Unit)?> {
        val dp = context.resources.displayMetrics.density
        val list = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt())
        }
        val labelColor = ContextCompat.getColor(context, R.color.text_muted)
        val primaryColor = ContextCompat.getColor(context, R.color.text_primary)
        val highlight = ContextCompat.getColor(context, R.color.text_highlight)

        if (table.rows.isEmpty()) {
            list.addView(TextView(context).apply {
                text = "（空表格）"
                textSize = 12.5f
                setTextColor(labelColor)
            })
            return list to null
        }

        fun addCardRow(rowIdx: Int, row: List<String>) {
            val itemCard = LinearLayout(context).apply {
                orientation = LinearLayout.VERTICAL
                setBackgroundResource(R.drawable.bg_option_normal)
                setPadding((11 * dp).toInt(), (9 * dp).toInt(), (11 * dp).toInt(), (9 * dp).toInt())
            }
            val firstVal = MarkdownRichSegmenter.stripMarkdownForMeasure(row.firstOrNull().orEmpty())
            val titleText = if (firstVal.isNotBlank()) "#${rowIdx + 1} · $firstVal" else "第 ${rowIdx + 1} 行"
            itemCard.addView(TextView(context).apply {
                text = titleText
                textSize = 12.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(context, R.color.accent_blue))
                setPadding(0, 0, 0, (4 * dp).toInt())
            })

            for (c in table.headers.indices) {
                val colName = MarkdownRichSegmenter.stripMarkdownForMeasure(table.headers[c])
                val cellVal = row.getOrNull(c).orEmpty().ifBlank { "—" }

                val kvRow = LinearLayout(context).apply {
                    orientation = LinearLayout.HORIZONTAL
                    setPadding(0, (3 * dp).toInt(), 0, (3 * dp).toInt())
                }
                val tvKey = TextView(context).apply {
                    text = colName
                    textSize = 11.5f
                    setTextColor(labelColor)
                    setPadding(0, (1 * dp).toInt(), (8 * dp).toInt(), 0)
                }
                val tvVal = TextView(context).apply {
                    textSize = 13f
                    setTextColor(primaryColor)
                    highlightColor = highlight
                    setLineSpacing(0f, 1.24f)
                    bindCellTextWithLinks(this, cellVal, markwon, onOpenUrl)
                    setOnLongClickListener {
                        val plain = MarkdownRichSegmenter.stripMarkdownForMeasure(cellVal)
                        val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                        cm.setPrimaryClip(ClipData.newPlainText("table_cell", plain))
                        Toast.makeText(context, "已复制「$colName」内容", Toast.LENGTH_SHORT).show()
                        true
                    }
                }
                kvRow.addView(tvKey, LinearLayout.LayoutParams((86 * dp).toInt(), ViewGroup.LayoutParams.WRAP_CONTENT))
                kvRow.addView(tvVal, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                itemCard.addView(kvRow)
            }

            list.addView(
                itemCard,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    if (rowIdx > 0) topMargin = (8 * dp).toInt()
                }
            )
        }

        val initialCount = minOf(table.rows.size, initialRowLimit)
        for (rowIdx in 0 until initialCount) {
            addCardRow(rowIdx, table.rows[rowIdx])
        }

        val appender: (() -> Unit)? = if (initialCount < table.rows.size) {
            {
                for (rowIdx in initialCount until table.rows.size) {
                    addCardRow(rowIdx, table.rows[rowIdx])
                }
            }
        } else {
            null
        }
        return list to appender
    }

    private fun showFullscreenTableSheet(
        context: Context,
        table: MarkdownRichSegmenter.Segment.Table,
        markwon: Markwon,
        onOpenUrl: (String) -> Unit,
        onCopyMarkdown: (String) -> Unit,
        initialCardMode: Boolean
    ) {
        val dp = context.resources.displayMetrics.density
        val (sheet, root) = ThemeHelper.createStyledSheet(context)
        root.addView(
            ThemeHelper.createSheetHeader(
                context,
                "表格详情 (${table.headers.size}列 × ${table.rows.size}行)",
                "支持横向/纵向滚动、切换卡片视图，长按单元格可复制"
            )
        )

        val tableCard = createTableCard(
            context = context,
            table = table,
            markwon = markwon,
            onOpenUrl = onOpenUrl,
            onCopyMarkdown = onCopyMarkdown,
            allowFullscreen = false,
            initialCardMode = initialCardMode
        )
        val maxH = (context.resources.displayMetrics.heightPixels * 0.72f).toInt()
        val scroll = MaxHeightScrollView(context, maxH).apply {
            isVerticalScrollBarEnabled = true
            addView(tableCard)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        val btnClose = MaterialButton(
            context, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "关闭"
            textSize = 13f
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            setOnClickListener { sheet.dismiss() }
        }
        root.addView(
            btnClose,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (10 * dp).toInt()
            }
        )
        sheet.setContentView(root)
        sheet.show()
    }

    private val bareUrlRe = Regex("""https?://[^\s<>)\]"'，。；：、！？）】》]+""")

    /**
     * Renders inline Markdown and bare https:// links inside a table cell WITHOUT enabling
     * text selection focus, so horizontal scrolling and single-cell long-press copy work smoothly.
     */
    private fun bindCellTextWithLinks(
        tv: TextView,
        rawText: String,
        markwon: Markwon,
        onOpenUrl: (String) -> Unit
    ) {
        val hasMd = rawText.contains('`') || rawText.contains('*') ||
            rawText.contains('[') || rawText.contains('~')
        val hasBareUrl = rawText.contains("http://", ignoreCase = true) ||
            rawText.contains("https://", ignoreCase = true)

        if (hasMd) {
            markwon.setMarkdown(tv, rawText)
        } else {
            tv.text = rawText
        }

        if (hasBareUrl) {
            val current = tv.text
            val ssb = if (current is SpannableStringBuilder) current else SpannableStringBuilder(current)
            val str = ssb.toString()
            for (m in bareUrlRe.findAll(str)) {
                val start = m.range.first
                val end = m.range.last + 1
                if (ssb.getSpans(start, end, ClickableSpan::class.java).isEmpty()) {
                    val url = m.value.trimEnd('.', ',', ';', ':')
                    val actualEnd = start + url.length
                    if (actualEnd > start) {
                        ssb.setSpan(URLSpan(url), start, actualEnd, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    }
                }
            }
            tv.text = ssb
        }

        if (hasMd || hasBareUrl) {
            attachNonFocusableLinkTap(tv, onOpenUrl)
        } else {
            tv.setOnTouchListener(null)
        }
    }

    private fun attachNonFocusableLinkTap(tv: TextView, onOpenUrl: (String) -> Unit) {
        val touchSlop = ViewConfiguration.get(tv.context).scaledTouchSlop
        var downX = 0f
        var downY = 0f
        var downTime = 0L
        var moved = false

        tv.setOnTouchListener { v, event ->
            val widget = v as? TextView ?: return@setOnTouchListener false
            when (event.action) {
                MotionEvent.ACTION_DOWN -> {
                    downX = event.x
                    downY = event.y
                    downTime = event.eventTime
                    moved = false
                    false
                }
                MotionEvent.ACTION_MOVE -> {
                    if (abs(event.x - downX) > touchSlop || abs(event.y - downY) > touchSlop) {
                        moved = true
                    }
                    false
                }
                MotionEvent.ACTION_UP -> {
                    if (moved || (event.eventTime - downTime) >= ViewConfiguration.getLongPressTimeout()) {
                        return@setOnTouchListener false
                    }
                    val sp = widget.text as? Spanned ?: return@setOnTouchListener false
                    val layout = widget.layout ?: return@setOnTouchListener false
                    val x = (event.x - widget.totalPaddingLeft + widget.scrollX).toInt()
                    val y = (event.y - widget.totalPaddingTop + widget.scrollY).toInt()
                    if (y < 0 || y >= layout.height) return@setOnTouchListener false
                    val line = layout.getLineForVertical(y)
                    val off = layout.getOffsetForHorizontal(line, x.toFloat())
                    val spans = sp.getSpans(off, off, ClickableSpan::class.java)
                    if (spans.isNotEmpty()) {
                        val span = spans[0]
                        if (span is URLSpan) {
                            onOpenUrl(span.url)
                        } else {
                            span.onClick(widget)
                        }
                        return@setOnTouchListener true
                    }
                    false
                }
                else -> false
            }
        }
    }
}
