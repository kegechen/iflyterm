package io.qzz.ifly.agychat

import kotlin.math.max

/**
 * Unified 7-type semantic Markdown block model shared in design between Web and Android
 * share studios. Pure Kotlin (no Android framework imports) for deterministic JVM testing.
 */
enum class ShareBlockType {
    HEADING,
    PARAGRAPH,
    LIST,
    QUOTE,
    CODE,
    TABLE,
    HR
}

enum class SelectionTriState {
    UNCHECKED,
    INDETERMINATE,
    CHECKED
}

enum class ShareTableAlign {
    LEFT,
    CENTER,
    RIGHT
}

enum class TaskItemState {
    NONE,
    UNCHECKED,
    CHECKED
}

data class ListItemEntry(
    val id: String,
    val rawIndent: String,
    val indent: Int,
    val ordered: Boolean,
    val marker: String,
    val taskState: TaskItemState = TaskItemState.NONE,
    var text: String,
    var selected: Boolean = true,
    val blankLineBefore: Boolean = false
)

data class ShareBlock(
    val id: String,
    val type: ShareBlockType,
    var selected: Boolean = true,
    val isKeyPoint: Boolean = false,
    var edited: Boolean = false,
    var rawMarkdown: String,
    var beforeRedactRaw: String? = null,
    // Structured fields per semantic type
    var level: Int = 0,
    var text: String = "",
    var items: MutableList<ListItemEntry> = mutableListOf(),
    var lang: String = "",
    var code: String = "",
    var fenceChar: Char = '`',
    var fenceLen: Int = 3,
    var headers: List<String> = emptyList(),
    var alignments: List<ShareTableAlign> = emptyList(),
    var rows: List<List<String>> = emptyList()
) {
    val isRedacted: Boolean
        get() = beforeRedactRaw != null

    /**
     * Tri-state selection status for UI checkboxes:
     * - LIST blocks reflect CHECKED / INDETERMINATE / UNCHECKED across child [items].
     * - All other block types reflect CHECKED / UNCHECKED from [selected].
     */
    fun selectionState(): SelectionTriState {
        if (type != ShareBlockType.LIST || items.isEmpty()) {
            return if (selected) SelectionTriState.CHECKED else SelectionTriState.UNCHECKED
        }
        if (!selected) return SelectionTriState.UNCHECKED
        val checkedCount = items.count { it.selected }
        return when (checkedCount) {
            0 -> SelectionTriState.UNCHECKED
            items.size -> SelectionTriState.CHECKED
            else -> SelectionTriState.INDETERMINATE
        }
    }

    /**
     * Toggles the entire block; for LIST blocks, cascades to every [ListItemEntry].
     */
    fun setBlockSelected(checked: Boolean) {
        selected = checked
        if (type == ShareBlockType.LIST) {
            for (item in items) {
                item.selected = checked
            }
        }
    }

    /**
     * Updates a single list child item's selection and keeps parent [selected] synchronized
     * (`selected` remains true while at least one child item is selected).
     */
    fun setListItemSelected(itemId: String, checked: Boolean): Boolean {
        if (type != ShareBlockType.LIST) return false
        val target = items.firstOrNull { it.id == itemId } ?: return false
        target.selected = checked
        selected = items.any { it.selected }
        return true
    }
}

/**
 * Safe fenced-code segmentation helper (supports ```` ``` ````, `~~~`, and 4+ backtick/tilde
 * nested fences without regex backtracking or premature truncation) for reuse by
 * `MarkdownTableRenderer` / `MarkdownRichSegmenter`.
 */
sealed class FencedSegment {
    data class Text(val markdown: String) : FencedSegment()
    data class Code(
        val lang: String,
        val code: String,
        val fenceChar: Char,
        val fenceLen: Int,
        val rawMarkdown: String,
        val closed: Boolean = true
    ) : FencedSegment()
}

private val CONCLUSION_HINT_RE = Regex(
    """结论|总结|核心|要点|根因|修复|方案|改动|结果|验证|建议|下一步|对比|影响|收益|tl;dr|summary|conclusion|root cause|result|fix|takeaway""",
    RegexOption.IGNORE_CASE
)
private val ATX_HEADING_RE = Regex("""^[ ]{0,3}(#{1,6})(?:[ \t]+(.*))?$""")
private val TRAILING_ATX_HASHES_RE = Regex("""[ \t]+#+[ \t]*$""")
private val HR_LINE_RE = Regex("""^[ ]{0,3}(?:(-[ \t]*){3,}|(\*[ \t]*){3,}|(_[ \t]*){3,})$""")
private val SETEXT_UNDERLINE_RE = Regex("""^[ ]{0,3}(=+|-+)[ \t]*$""")
private val BLOCKQUOTE_LINE_RE = Regex("""^[ ]{0,3}> ?(.*)$""")
private val LIST_ITEM_RE = Regex("""^([ \t]*)([-*+]|\d{1,9}[.)])(?:[ \t]+(.*))?$""")
private val TASK_PREFIX_RE = Regex("""^\[([ xX])\][ \t]+(.*)$""")
private val TABLE_SEP_CELL_RE = Regex("""^:?-{1,}:?$""")

private const val KEY_POINT_MAX_CODE_LINES = 5

private data class OpeningFence(
    val fenceChar: Char,
    val fenceLen: Int,
    val lang: String
)

private fun matchOpeningFence(line: String): OpeningFence? {
    var idx = 0
    var spaces = 0
    while (idx < line.length && line[idx] == ' ' && spaces < 3) {
        idx++
        spaces++
    }
    if (idx >= line.length) return null
    val ch = line[idx]
    if (ch != '`' && ch != '~') return null
    var run = 0
    while (idx + run < line.length && line[idx + run] == ch) {
        run++
    }
    if (run < 3) return null
    val info = line.substring(idx + run)
    // Per CommonMark §4.5, backtick fence info strings cannot contain backticks.
    if (ch == '`' && info.contains('`')) return null
    val lang = info.trim().split(Regex("""\s+""")).firstOrNull().orEmpty()
    return OpeningFence(fenceChar = ch, fenceLen = run, lang = lang)
}

private fun isClosingFence(line: String, fenceChar: Char, minFenceLen: Int): Boolean {
    var idx = 0
    var spaces = 0
    while (idx < line.length && line[idx] == ' ' && spaces < 3) {
        idx++
        spaces++
    }
    if (idx >= line.length || line[idx] != fenceChar) return false
    var run = 0
    while (idx + run < line.length && line[idx + run] == fenceChar) {
        run++
    }
    if (run < minFenceLen) return false
    for (k in (idx + run) until line.length) {
        if (line[k] != ' ' && line[k] != '\t') return false
    }
    return true
}

/**
 * Splits [markdown] into alternating [FencedSegment.Text] and [FencedSegment.Code] segments
 * using a line-by-line CommonMark fence state machine. Never truncates code content.
 */
fun splitFencedSegments(markdown: String): List<FencedSegment> {
    if (markdown.isEmpty()) return emptyList()
    val normalized = markdown.replace("\r\n", "\n").replace('\r', '\n')
    val lines = normalized.split('\n')
    val out = ArrayList<FencedSegment>()
    val textBuf = ArrayList<String>()

    fun flushText() {
        if (textBuf.isNotEmpty()) {
            out.add(FencedSegment.Text(textBuf.joinToString("\n")))
            textBuf.clear()
        }
    }

    var i = 0
    while (i < lines.size) {
        val open = matchOpeningFence(lines[i])
        if (open != null) {
            flushText()
            val openLine = lines[i]
            val codeLines = ArrayList<String>()
            val rawLines = ArrayList<String>()
            rawLines.add(openLine)
            i++
            var closed = false
            while (i < lines.size) {
                if (isClosingFence(lines[i], open.fenceChar, open.fenceLen)) {
                    rawLines.add(lines[i])
                    closed = true
                    i++
                    break
                }
                codeLines.add(lines[i])
                rawLines.add(lines[i])
                i++
            }
            if (!closed) {
                rawLines.add(open.fenceChar.toString().repeat(open.fenceLen))
            }
            out.add(
                FencedSegment.Code(
                    lang = open.lang,
                    code = codeLines.joinToString("\n"),
                    fenceChar = open.fenceChar,
                    fenceLen = open.fenceLen,
                    rawMarkdown = rawLines.joinToString("\n"),
                    closed = closed
                )
            )
            continue
        }
        textBuf.add(lines[i])
        i++
    }
    flushText()
    return out
}

/**
 * Parses a GFM table row while respecting escaped pipes (`\|`) and pipes inside inline code
 * spans (including multi-backtick spans such as `` ``a|b`` ``). Aligned with
 * `MarkdownRichSegmenter.parsePipeRow`.
 */
fun parsePipeRow(rawLine: String): List<String>? {
    val trimmed = rawLine.trim()
    if (!trimmed.contains('|')) return null
    val hasOuterStart = trimmed.startsWith('|')
    val hasOuterEnd = hasUnescapedTrailingPipe(trimmed)
    var inner = trimmed
    if (hasOuterStart) inner = inner.substring(1)
    if (hasOuterEnd && inner.isNotEmpty()) inner = inner.substring(0, inner.length - 1)

    val cells = ArrayList<String>()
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

private fun isTableStartAt(lines: List<String>, index: Int): Pair<List<String>, List<ShareTableAlign>>? {
    if (index + 1 >= lines.size) return null
    if (!lines[index].contains('|') || !lines[index + 1].contains('-')) return null
    val headerCells = parsePipeRow(lines[index]) ?: return null
    val sepCells = parsePipeRow(lines[index + 1]) ?: return null
    if (headerCells.isEmpty() || sepCells.size != headerCells.size) return null
    if (!sepCells.all { TABLE_SEP_CELL_RE.matches(it.trim()) }) return null
    val alignments = sepCells.map { cell ->
        val t = cell.trim()
        val left = t.startsWith(':')
        val right = t.endsWith(':')
        when {
            left && right -> ShareTableAlign.CENTER
            right -> ShareTableAlign.RIGHT
            else -> ShareTableAlign.LEFT
        }
    }
    return headerCells to alignments
}

private fun expandIndentColumns(rawIndent: String): Int {
    var cols = 0
    for (ch in rawIndent) {
        cols += if (ch == '\t') 2 else 1
    }
    return cols
}

private fun parseListItemLine(line: String): ParsedListLine? {
    val m = LIST_ITEM_RE.matchEntire(line) ?: return null
    val rawIndent = m.groupValues[1]
    val marker = m.groupValues[2]
    val rest = m.groupValues[3]
    val ordered = marker[0].isDigit()
    val cols = expandIndentColumns(rawIndent)

    val taskMatch = TASK_PREFIX_RE.matchEntire(rest)
    val taskState: TaskItemState
    val body: String
    if (taskMatch != null) {
        taskState = if (taskMatch.groupValues[1].equals("x", ignoreCase = true)) {
            TaskItemState.CHECKED
        } else {
            TaskItemState.UNCHECKED
        }
        body = taskMatch.groupValues[2]
    } else {
        taskState = TaskItemState.NONE
        body = rest
    }
    return ParsedListLine(
        rawIndent = rawIndent,
        indentCols = cols,
        indent = cols / 2,
        ordered = ordered,
        marker = marker,
        taskState = taskState,
        body = body
    )
}

private data class ParsedListLine(
    val rawIndent: String,
    val indentCols: Int,
    val indent: Int,
    val ordered: Boolean,
    val marker: String,
    val taskState: TaskItemState,
    val body: String
)

/**
 * Line-by-line state-machine Markdown parser producing the 7 unified semantic block types:
 * - Supports ```` ``` ````, `~~~`, and 4+ backtick/tilde nested fenced code blocks (never truncates).
 * - Parses GFM tables with escaped pipes (`\|`) and pipes inside inline code spans.
 * - Supports loose lists (blank lines between sibling or deeper nested items).
 * - Disambiguates Setext headings (`Title\n===` / `Title\n---`) from standalone HR (`---`).
 */
fun parseMarkdownBlocks(markdown: String): MutableList<ShareBlock> {
    if (markdown.isBlank()) return mutableListOf()
    val normalized = markdown.replace("\r\n", "\n").replace('\r', '\n')
    val lines = normalized.split('\n')
    val blocks = mutableListOf<ShareBlock>()
    var nextId = 1
    var i = 0

    while (i < lines.size) {
        val line = lines[i]
        if (line.isBlank()) {
            i++
            continue
        }

        // 1. Fenced code block (```, ~~~, 4+ nested fences; NEVER truncate during parsing)
        val openFence = matchOpeningFence(line)
        if (openFence != null) {
            val openLine = line
            val codeLines = ArrayList<String>()
            val rawLines = ArrayList<String>()
            rawLines.add(openLine)
            i++
            var closed = false
            while (i < lines.size) {
                if (isClosingFence(lines[i], openFence.fenceChar, openFence.fenceLen)) {
                    rawLines.add(lines[i])
                    closed = true
                    i++
                    break
                }
                codeLines.add(lines[i])
                rawLines.add(lines[i])
                i++
            }
            if (!closed) {
                rawLines.add(openFence.fenceChar.toString().repeat(openFence.fenceLen))
            }
            val code = codeLines.joinToString("\n")
            blocks.add(
                ShareBlock(
                    id = "blk-${nextId++}",
                    type = ShareBlockType.CODE,
                    selected = true,
                    isKeyPoint = codeLines.size <= KEY_POINT_MAX_CODE_LINES,
                    rawMarkdown = rawLines.joinToString("\n"),
                    lang = openFence.lang,
                    code = code,
                    fenceChar = openFence.fenceChar,
                    fenceLen = openFence.fenceLen
                )
            )
            continue
        }

        // 2. ATX Heading (# .. ######)
        val atxMatch = ATX_HEADING_RE.matchEntire(line)
        if (atxMatch != null) {
            val level = atxMatch.groupValues[1].length.coerceIn(1, 6)
            val headingText = TRAILING_ATX_HASHES_RE.replace(atxMatch.groupValues[2].trim(), "").trim()
            blocks.add(
                ShareBlock(
                    id = "blk-${nextId++}",
                    type = ShareBlockType.HEADING,
                    selected = true,
                    isKeyPoint = true,
                    rawMarkdown = line.trimEnd(),
                    level = level,
                    text = headingText
                )
            )
            i++
            continue
        }

        // 3. Standalone Horizontal Rule (--- / *** / ___)
        if (HR_LINE_RE.matches(line)) {
            blocks.add(
                ShareBlock(
                    id = "blk-${nextId++}",
                    type = ShareBlockType.HR,
                    selected = true,
                    isKeyPoint = false,
                    rawMarkdown = line.trim()
                )
            )
            i++
            continue
        }

        // 4. GFM Table
        val tableStart = isTableStartAt(lines, i)
        if (tableStart != null) {
            val (headerCells, alignments) = tableStart
            val rawLines = mutableListOf(lines[i], lines[i + 1])
            val rows = mutableListOf<List<String>>()
            var j = i + 2
            while (j < lines.size) {
                val cur = lines[j]
                if (cur.isBlank()) break
                if (matchOpeningFence(cur) != null ||
                    ATX_HEADING_RE.matches(cur) ||
                    BLOCKQUOTE_LINE_RE.matches(cur) ||
                    HR_LINE_RE.matches(cur)
                ) {
                    break
                }
                val rowCells = parsePipeRow(cur) ?: break
                rawLines.add(cur)
                val normalizedRow = MutableList(headerCells.size) { colIdx ->
                    if (colIdx < rowCells.size) rowCells[colIdx] else ""
                }
                if (rowCells.size > headerCells.size) {
                    normalizedRow[headerCells.size - 1] =
                        rowCells.subList(headerCells.size - 1, rowCells.size).joinToString(" | ")
                }
                rows.add(normalizedRow)
                j++
            }
            blocks.add(
                ShareBlock(
                    id = "blk-${nextId++}",
                    type = ShareBlockType.TABLE,
                    selected = true,
                    isKeyPoint = true,
                    rawMarkdown = rawLines.joinToString("\n"),
                    headers = headerCells,
                    alignments = alignments,
                    rows = rows
                )
            )
            i = j
            continue
        }

        // 5. Blockquote
        if (BLOCKQUOTE_LINE_RE.matches(line)) {
            val rawLines = ArrayList<String>()
            val contentLines = ArrayList<String>()
            while (i < lines.size) {
                val bm = BLOCKQUOTE_LINE_RE.matchEntire(lines[i]) ?: break
                rawLines.add(lines[i])
                contentLines.add(bm.groupValues[1])
                i++
            }
            val quoteText = contentLines.joinToString("\n").trimEnd()
            blocks.add(
                ShareBlock(
                    id = "blk-${nextId++}",
                    type = ShareBlockType.QUOTE,
                    selected = true,
                    isKeyPoint = CONCLUSION_HINT_RE.containsMatchIn(quoteText) || quoteText.length <= 240,
                    rawMarkdown = rawLines.joinToString("\n"),
                    text = quoteText
                )
            )
            continue
        }

        // 6. List (tight or loose, ordered or unordered, nested, task lists)
        val firstList = parseListItemLine(line)
        if (firstList != null) {
            val blockId = "blk-${nextId++}"
            val rootIndentCols = firstList.indentCols
            val rootOrdered = firstList.ordered
            val items = mutableListOf<ListItemEntry>()
            val rawStartIdx = i
            var rawEndIdx = i
            var itemSeq = 1
            var pendingBlankBefore = false

            while (i < lines.size) {
                val parsed = parseListItemLine(lines[i]) ?: break
                if (items.isNotEmpty()) {
                    val isDeeperChild = parsed.indentCols > rootIndentCols
                    val isSameRootKind = parsed.indentCols <= rootIndentCols && parsed.ordered == rootOrdered
                    if (!isDeeperChild && !isSameRootKind) {
                        break
                    }
                }
                val itemBodyLines = mutableListOf(parsed.body)
                rawEndIdx = i
                i++

                // Consume indented continuation lines belonging to this list item
                while (i < lines.size) {
                    val cont = lines[i]
                    if (cont.isBlank()) break
                    if (parseListItemLine(cont) != null) break
                    if (matchOpeningFence(cont) != null ||
                        ATX_HEADING_RE.matches(cont) ||
                        HR_LINE_RE.matches(cont) ||
                        BLOCKQUOTE_LINE_RE.matches(cont) ||
                        isTableStartAt(lines, i) != null
                    ) {
                        break
                    }
                    val contIndent = expandIndentColumns(cont.takeWhile { it == ' ' || it == '\t' })
                    if (contIndent <= parsed.indentCols) break
                    itemBodyLines.add(cont)
                    rawEndIdx = i
                    i++
                }

                items.add(
                    ListItemEntry(
                        id = "$blockId-item-${itemSeq++}",
                        rawIndent = parsed.rawIndent,
                        indent = parsed.indent,
                        ordered = parsed.ordered,
                        marker = parsed.marker,
                        taskState = parsed.taskState,
                        text = itemBodyLines.joinToString("\n"),
                        selected = true,
                        blankLineBefore = pendingBlankBefore
                    )
                )
                pendingBlankBefore = false

                // Loose list lookahead across blank lines
                if (i < lines.size && lines[i].isBlank()) {
                    var k = i
                    while (k < lines.size && lines[k].isBlank()) k++
                    if (k < lines.size) {
                        val nextItem = parseListItemLine(lines[k])
                        if (nextItem != null &&
                            (nextItem.indentCols > rootIndentCols ||
                                (nextItem.indentCols == rootIndentCols && nextItem.ordered == rootOrdered))
                        ) {
                            pendingBlankBefore = true
                            i = k
                            continue
                        }
                    }
                    break
                }
            }

            val rawList = lines.subList(rawStartIdx, rawEndIdx + 1).joinToString("\n")
            val keyPoint = items.size <= 4 || items.any {
                CONCLUSION_HINT_RE.containsMatchIn(it.text) || it.text.contains("**")
            }
            blocks.add(
                ShareBlock(
                    id = blockId,
                    type = ShareBlockType.LIST,
                    selected = true,
                    isKeyPoint = keyPoint,
                    rawMarkdown = rawList,
                    items = items
                )
            )
            continue
        }

        // 7. Paragraph & Setext Heading vs HR disambiguation
        val pLines = ArrayList<String>()
        var setextLevel = 0
        var setextUnderline: String? = null
        while (i < lines.size) {
            val cur = lines[i]
            if (cur.isBlank()) break
            if (pLines.isNotEmpty()) {
                val setextMatch = SETEXT_UNDERLINE_RE.matchEntire(cur)
                if (setextMatch != null) {
                    setextLevel = if (setextMatch.groupValues[1][0] == '=') 1 else 2
                    setextUnderline = cur
                    i++
                    break
                }
                if (matchOpeningFence(cur) != null ||
                    ATX_HEADING_RE.matches(cur) ||
                    HR_LINE_RE.matches(cur) ||
                    BLOCKQUOTE_LINE_RE.matches(cur) ||
                    parseListItemLine(cur) != null ||
                    isTableStartAt(lines, i) != null
                ) {
                    break
                }
            }
            pLines.add(cur)
            i++
        }

        if (setextLevel > 0 && setextUnderline != null) {
            val headingText = pLines.joinToString("\n").trim()
            val rawSetext = (pLines + setextUnderline).joinToString("\n")
            blocks.add(
                ShareBlock(
                    id = "blk-${nextId++}",
                    type = ShareBlockType.HEADING,
                    selected = true,
                    isKeyPoint = true,
                    rawMarkdown = rawSetext,
                    level = setextLevel,
                    text = headingText
                )
            )
        } else if (pLines.isNotEmpty()) {
            val paraText = pLines.joinToString("\n")
            blocks.add(
                ShareBlock(
                    id = "blk-${nextId++}",
                    type = ShareBlockType.PARAGRAPH,
                    selected = true,
                    isKeyPoint = blocks.isEmpty() ||
                        CONCLUSION_HINT_RE.containsMatchIn(paraText) ||
                        paraText.length <= 240,
                    rawMarkdown = paraText,
                    text = paraText
                )
            )
        } else {
            i++
        }
    }

    return blocks
}

/**
 * Losslessly serializes selected [ShareBlock]s (and selected child [ListItemEntry]s) back to
 * Markdown. Returns an empty string when 0 blocks (or 0 list items) are selected.
 */
fun serializeBlocksToMarkdown(blocks: List<ShareBlock>): String {
    if (blocks.isEmpty()) return ""
    val rendered = ArrayList<String>(blocks.size)
    for (block in blocks) {
        if (!block.selected) continue
        val piece = serializeSingleBlock(block)
        if (piece.isNotEmpty()) {
            rendered.add(piece)
        }
    }
    return rendered.joinToString("\n\n")
}

internal fun serializeSingleBlock(block: ShareBlock): String {
    return when (block.type) {
        ShareBlockType.HEADING -> {
            val lvl = block.level.coerceIn(1, 6)
            "${"#".repeat(lvl)} ${block.text}"
        }
        ShareBlockType.PARAGRAPH -> block.text
        ShareBlockType.LIST -> {
            val kept = block.items.filter { it.selected }
            if (kept.isEmpty()) return ""
            val sb = StringBuilder()
            kept.forEachIndexed { index, item ->
                if (index > 0) {
                    sb.append('\n')
                    if (item.blankLineBefore) {
                        sb.append('\n')
                    }
                }
                val taskPrefix = when (item.taskState) {
                    TaskItemState.CHECKED -> "[x] "
                    TaskItemState.UNCHECKED -> "[ ] "
                    TaskItemState.NONE -> ""
                }
                sb.append(item.rawIndent)
                sb.append(item.marker)
                sb.append(' ')
                sb.append(taskPrefix)
                sb.append(item.text)
            }
            sb.toString()
        }
        ShareBlockType.QUOTE -> {
            block.text.split('\n').joinToString("\n") { line ->
                if (line.isEmpty()) ">" else "> $line"
            }
        }
        ShareBlockType.CODE -> {
            val ch = if (block.fenceChar == '~') '~' else '`'
            val needed = longestCharRun(block.code, ch) + 1
            val len = max(3, max(block.fenceLen, needed))
            val fence = ch.toString().repeat(len)
            if (block.code.isEmpty()) {
                "$fence${block.lang}\n$fence"
            } else {
                "$fence${block.lang}\n${block.code}\n$fence"
            }
        }
        ShareBlockType.TABLE -> {
            if (!block.edited && !block.isRedacted && block.rawMarkdown.isNotBlank()) {
                block.rawMarkdown
            } else {
                rebuildTableMarkdown(block.headers, block.alignments, block.rows)
            }
        }
        ShareBlockType.HR -> "---"
    }
}

private fun rebuildTableMarkdown(
    headers: List<String>,
    alignments: List<ShareTableAlign>,
    rows: List<List<String>>
): String {
    if (headers.isEmpty()) return ""
    val colCount = headers.size
    val lines = ArrayList<String>(rows.size + 2)
    lines.add("| " + headers.joinToString(" | ") { escapePipeCell(it) } + " |")
    val sep = (0 until colCount).joinToString(" | ") { idx ->
        when (alignments.getOrElse(idx) { ShareTableAlign.LEFT }) {
            ShareTableAlign.CENTER -> ":---:"
            ShareTableAlign.RIGHT -> "---:"
            ShareTableAlign.LEFT -> "---"
        }
    }
    lines.add("| $sep |")
    for (row in rows) {
        val padded = (0 until colCount).map { idx -> escapePipeCell(row.getOrElse(idx) { "" }) }
        lines.add("| " + padded.joinToString(" | ") + " |")
    }
    return lines.joinToString("\n")
}

private fun escapePipeCell(cell: String): String {
    if (!cell.contains('|')) return cell
    val sb = StringBuilder(cell.length + 4)
    var i = 0
    while (i < cell.length) {
        val ch = cell[i]
        if (ch == '`') {
            var run = 0
            while (i + run < cell.length && cell[i + run] == '`') run++
            val closeIdx = findClosingBacktickRun(cell, i + run, run)
            if (closeIdx >= 0) {
                sb.append(cell, i, closeIdx + run)
                i = closeIdx + run
                continue
            }
            sb.append(cell, i, i + run)
            i += run
            continue
        }
        if (ch == '|') {
            // Avoid double-escaping an already escaped pipe
            val escaped = i > 0 && cell[i - 1] == '\\'
            if (!escaped) sb.append('\\')
            sb.append('|')
            i++
            continue
        }
        sb.append(ch)
        i++
    }
    return sb.toString()
}

private fun longestCharRun(s: String, target: Char): Int {
    var best = 0
    var cur = 0
    for (ch in s) {
        if (ch == target) {
            cur++
            if (cur > best) best = cur
        } else {
            cur = 0
        }
    }
    return best
}

/**
 * Redacts a single [ShareBlock] in-place using [redactor], caching its pre-redaction
 * [ShareBlock.rawMarkdown] in [ShareBlock.beforeRedactRaw] on first redaction while
 * preserving `id`, `selected`, `edited`, and every list child's `selected` state.
 *
 * @return `true` if any text in the block changed; `false` otherwise.
 */
fun redactBlock(block: ShareBlock, redactor: (String) -> String): Boolean {
    if (block.type == ShareBlockType.HR) return false

    val newRaw = redactor(block.rawMarkdown)
    var changed = newRaw != block.rawMarkdown

    val newText: String?
    val newCode: String?
    val newHeaders: List<String>?
    val newRows: List<List<String>>?
    val newItemTexts: List<String>?

    when (block.type) {
        ShareBlockType.HEADING,
        ShareBlockType.PARAGRAPH,
        ShareBlockType.QUOTE -> {
            val t = redactor(block.text)
            if (t != block.text) changed = true
            newText = t
            newCode = null
            newHeaders = null
            newRows = null
            newItemTexts = null
        }
        ShareBlockType.CODE -> {
            val c = redactor(block.code)
            if (c != block.code) changed = true
            newText = null
            newCode = c
            newHeaders = null
            newRows = null
            newItemTexts = null
        }
        ShareBlockType.TABLE -> {
            val hs = block.headers.map(redactor)
            val rs = block.rows.map { row -> row.map(redactor) }
            if (hs != block.headers || rs != block.rows) changed = true
            newText = null
            newCode = null
            newHeaders = hs
            newRows = rs
            newItemTexts = null
        }
        ShareBlockType.LIST -> {
            val ts = block.items.map { item -> redactor(item.text) }
            if (ts.indices.any { idx -> ts[idx] != block.items[idx].text }) changed = true
            newText = null
            newCode = null
            newHeaders = null
            newRows = null
            newItemTexts = ts
        }
        ShareBlockType.HR -> return false
    }

    if (!changed) return false

    if (block.beforeRedactRaw == null) {
        block.beforeRedactRaw = block.rawMarkdown
    }
    block.rawMarkdown = newRaw
    if (newText != null) block.text = newText
    if (newCode != null) block.code = newCode
    if (newHeaders != null) block.headers = newHeaders
    if (newRows != null) block.rows = newRows
    if (newItemTexts != null) {
        for (idx in block.items.indices) {
            block.items[idx].text = newItemTexts[idx]
        }
    }
    return true
}

/**
 * Restores a previously redacted [ShareBlock] back to its cached [ShareBlock.beforeRedactRaw]
 * content in-place while preserving `id`, `selected`, `edited`, and every list child's `selected` state.
 *
 * @return `true` if a cached pre-redaction snapshot existed and was restored.
 */
fun undoBlockRedact(block: ShareBlock): Boolean {
    val originalRaw = block.beforeRedactRaw ?: return false
    block.rawMarkdown = originalRaw
    block.beforeRedactRaw = null

    val reparsed = parseMarkdownBlocks(originalRaw).firstOrNull()
    if (reparsed != null && reparsed.type == block.type) {
        when (block.type) {
            ShareBlockType.HEADING -> {
                block.level = reparsed.level
                block.text = reparsed.text
            }
            ShareBlockType.PARAGRAPH,
            ShareBlockType.QUOTE -> {
                block.text = reparsed.text
            }
            ShareBlockType.CODE -> {
                block.lang = reparsed.lang
                block.code = reparsed.code
                block.fenceChar = reparsed.fenceChar
                block.fenceLen = reparsed.fenceLen
            }
            ShareBlockType.TABLE -> {
                block.headers = reparsed.headers
                block.alignments = reparsed.alignments
                block.rows = reparsed.rows
            }
            ShareBlockType.LIST -> {
                if (reparsed.items.size == block.items.size) {
                    for (idx in block.items.indices) {
                        block.items[idx].text = reparsed.items[idx].text
                    }
                } else {
                    val prevSelectedByIdx = block.items.map { it.selected }
                    val prevIds = block.items.map { it.id }
                    block.items = reparsed.items.mapIndexed { idx, entry ->
                        entry.copy(
                            id = prevIds.getOrElse(idx) { "${block.id}-item-${idx + 1}" },
                            selected = prevSelectedByIdx.getOrElse(idx) { block.selected }
                        )
                    }.toMutableList()
                }
            }
            ShareBlockType.HR -> Unit
        }
    } else {
        // Fallback when rawMarkdown was manually edited into a mixed shape before redacting
        when (block.type) {
            ShareBlockType.HEADING -> {
                val m = ATX_HEADING_RE.matchEntire(originalRaw.trim())
                if (m != null) {
                    block.level = m.groupValues[1].length.coerceIn(1, 6)
                    block.text = TRAILING_ATX_HASHES_RE.replace(m.groupValues[2].trim(), "").trim()
                } else {
                    block.text = originalRaw
                }
            }
            ShareBlockType.PARAGRAPH,
            ShareBlockType.QUOTE -> block.text = originalRaw
            else -> Unit
        }
    }
    return true
}

private var blockEditSplitSeq: Int = 0

/**
 * Applies a single-block inline edit and returns the resulting replacement block(s):
 * - Same-type single block (`reparsed.size == 1 && reparsed[0].type == block.type`): mutates
 *   [block] in-place (preserving stable [ShareBlock.id], selection, and list child selection)
 *   and returns `listOf(block)`.
 * - Cross-type single block (e.g. list -> paragraph, code with fences removed -> paragraph) or
 *   multi-block edit (`reparsed.size > 1`): returns replacement [ShareBlock]s where the first
 *   reuses `block.id` and `block.selected`, all marked `edited = true`, so callers can splice
 *   them into the block list without losing trailing content or producing double fences.
 */
fun applyBlockEdit(block: ShareBlock, newRawMarkdown: String): List<ShareBlock> {
    val trimmed = newRawMarkdown.replace("\r\n", "\n").replace('\r', '\n').trim()
    if (trimmed.isEmpty()) return emptyList()

    val reparsed = parseMarkdownBlocks(trimmed)
    if (reparsed.size == 1 && reparsed[0].type == block.type) {
        val only = reparsed[0]
        block.rawMarkdown = trimmed
        block.edited = true
        block.beforeRedactRaw = null
        when (block.type) {
            ShareBlockType.HEADING -> {
                block.level = only.level
                block.text = only.text
            }
            ShareBlockType.PARAGRAPH,
            ShareBlockType.QUOTE -> {
                block.text = only.text
            }
            ShareBlockType.CODE -> {
                block.lang = only.lang
                block.code = only.code
                block.fenceChar = only.fenceChar
                block.fenceLen = only.fenceLen
            }
            ShareBlockType.TABLE -> {
                block.headers = only.headers
                block.alignments = only.alignments
                block.rows = only.rows
            }
            ShareBlockType.LIST -> {
                val prevSelectedByIdx = block.items.map { it.selected }
                block.items = only.items.mapIndexed { idx, entry ->
                    entry.copy(
                        id = "${block.id}-item-${idx + 1}",
                        selected = prevSelectedByIdx.getOrElse(idx) { block.selected }
                    )
                }.toMutableList()
            }
            ShareBlockType.HR -> Unit
        }
        return listOf(block)
    }

    if (reparsed.isEmpty()) {
        return listOf(
            ShareBlock(
                id = block.id,
                type = ShareBlockType.PARAGRAPH,
                selected = block.selected,
                isKeyPoint = block.isKeyPoint,
                edited = true,
                rawMarkdown = trimmed,
                beforeRedactRaw = null,
                text = trimmed
            )
        )
    }

    val inheritedSelected = block.selectionState() != SelectionTriState.UNCHECKED
    val prevListSelections = if (block.type == ShareBlockType.LIST) block.items.map { it.selected } else emptyList()
    return reparsed.mapIndexed { idx, parsed ->
        val stableId = if (idx == 0) {
            block.id
        } else {
            "${block.id}-split-${++blockEditSplitSeq}"
        }
        val normalizedItems = if (parsed.type == ShareBlockType.LIST) {
            parsed.items.mapIndexed { itemIdx, entry ->
                val itemSel = if (idx == 0 && prevListSelections.isNotEmpty()) {
                    prevListSelections.getOrElse(itemIdx) { inheritedSelected }
                } else {
                    inheritedSelected
                }
                entry.copy(
                    id = "$stableId-item-${itemIdx + 1}",
                    selected = itemSel
                )
            }.toMutableList()
        } else {
            mutableListOf()
        }
        val effectiveSelected = if (parsed.type == ShareBlockType.LIST && normalizedItems.isNotEmpty()) {
            normalizedItems.any { it.selected }
        } else {
            inheritedSelected
        }
        parsed.copy(
            id = stableId,
            selected = effectiveSelected,
            edited = true,
            beforeRedactRaw = null,
            items = normalizedItems
        )
    }
}
