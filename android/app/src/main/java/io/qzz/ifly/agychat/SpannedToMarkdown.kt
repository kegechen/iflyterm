package io.qzz.ifly.agychat

import android.text.Spanned
import android.text.style.BackgroundColorSpan
import android.text.style.ForegroundColorSpan
import android.text.style.StrikethroughSpan
import android.text.style.URLSpan
import io.noties.markwon.AbstractMarkwonPlugin
import io.noties.markwon.MarkwonSpansFactory
import io.noties.markwon.MarkwonVisitor
import io.noties.markwon.Prop
import io.noties.markwon.core.CoreProps
import io.noties.markwon.core.spans.BlockQuoteSpan
import io.noties.markwon.core.spans.CodeBlockSpan
import io.noties.markwon.core.spans.CodeSpan
import io.noties.markwon.core.spans.EmphasisSpan
import io.noties.markwon.core.spans.HeadingSpan
import io.noties.markwon.core.spans.LinkSpan
import io.noties.markwon.core.spans.StrongEmphasisSpan
import io.noties.markwon.core.spans.ThematicBreakSpan
import org.commonmark.node.ListItem
import org.commonmark.node.Node
import org.commonmark.node.OrderedList
import kotlin.math.max
import kotlin.math.min

/**
 * Zero-reflection metadata span attached to Markwon [ListItem] nodes so [SpannedToMarkdown]
 * can accurately reconstruct nested ordered and unordered lists at arbitrary depth.
 */
data class MarkdownListMetaSpan(
    val ordered: Boolean,
    val level: Int,
    val number: Int
)

/**
 * Markwon 4.6.2 plugin that records exact list nesting depth (0-based) and ordered item numbers
 * via [MarkdownListMetaSpan] using only public [MarkwonVisitor] and [MarkwonSpansFactory] APIs
 * (zero reflection, R8/ProGuard safe).
 */
class ListMetaMarkwonPlugin : AbstractMarkwonPlugin() {

    companion object {
        private val LIST_ITEM_DEPTH: Prop<Int> = Prop.of("ifly_list_item_depth")

        internal fun computeListDepth(node: Node): Int {
            var depth = 0
            var parent = node.parent
            while (parent != null) {
                if (parent is ListItem) {
                    depth++
                }
                parent = parent.parent
            }
            return depth
        }
    }

    override fun configureVisitor(builder: MarkwonVisitor.Builder) {
        builder.on(ListItem::class.java) { visitor, listItem ->
            val length = visitor.length()
            visitor.visitChildren(listItem)

            val props = visitor.renderProps()
            val depth = computeListDepth(listItem)
            LIST_ITEM_DEPTH.set(props, depth)

            val parent = listItem.parent
            if (parent is OrderedList) {
                val start = parent.startNumber
                CoreProps.LIST_ITEM_TYPE.set(props, CoreProps.ListItemType.ORDERED)
                CoreProps.ORDERED_LIST_ITEM_NUMBER.set(props, start)
                parent.startNumber = start + 1
            } else {
                CoreProps.LIST_ITEM_TYPE.set(props, CoreProps.ListItemType.BULLET)
                CoreProps.BULLET_LIST_ITEM_LEVEL.set(props, depth)
            }

            visitor.setSpansForNodeOptional(listItem, length)
            if (visitor.hasNext(listItem)) {
                visitor.ensureNewLine()
            }
        }
    }

    override fun configureSpansFactory(builder: MarkwonSpansFactory.Builder) {
        builder.appendFactory(ListItem::class.java) { _, props ->
            val isOrdered = CoreProps.LIST_ITEM_TYPE.get(props) == CoreProps.ListItemType.ORDERED
            val level = LIST_ITEM_DEPTH.get(props)
                ?: CoreProps.BULLET_LIST_ITEM_LEVEL.get(props, 0)
            val number = if (isOrdered) CoreProps.ORDERED_LIST_ITEM_NUMBER.get(props, 1) else 0
            MarkdownListMetaSpan(
                ordered = isOrdered,
                level = level.coerceAtLeast(0),
                number = number
            )
        }
    }
}

/**
 * Pure-Kotlin span model used internally by [SpannedToMarkdown] so the core Markdown
 * reconstruction algorithm can be unit tested directly on the JVM without Robolectric.
 */
internal sealed class MdSpanKind {
    data class Heading(val level: Int) : MdSpanKind()
    data object BlockQuote : MdSpanKind()
    data class ListItemMeta(val ordered: Boolean, val level: Int, val number: Int) : MdSpanKind()
    data object CodeBlock : MdSpanKind()
    data object ThematicBreak : MdSpanKind()

    /**
     * [priority] distinguishes Markwon [LinkSpan] (priority = 2) from plain [URLSpan] (priority = 1)
     * so overlapping spans always resolve in favor of [LinkSpan].
     */
    data class Link(val url: String, val priority: Int = 2) : MdSpanKind()
    data object Strikethrough : MdSpanKind()
    data object Strong : MdSpanKind()
    data object Emphasis : MdSpanKind()
    data object InlineCode : MdSpanKind()
}

internal data class MdSpanRun(
    val kind: MdSpanKind,
    val start: Int,
    val end: Int
)

/**
 * Reconstructs clean, valid Markdown from a Markwon-rendered Android [Spanned] selection range.
 *
 * - Cleans Markwon `\u00A0` (NBSP) placeholders to ordinary spaces and strips `\uFFFC`.
 * - Reconstructs paragraph-level spans: headings (only when selection covers heading/line start),
 *   blockquotes, nested ordered/unordered lists via [MarkdownListMetaSpan], fenced code blocks
 *   (upgrading fence length when content contains triple backticks), and thematic breaks.
 * - Reconstructs inline spans with a balanced interval event stack so partial / cross-tag
 *   selections always produce valid, properly closed Markdown.
 * - Prioritizes Markwon [LinkSpan] over Android [URLSpan], converts `file://` links to inline
 *   code to avoid leaking local paths, outputs bare URLs when link text equals URL, and ignores
 *   purely decorative color spans.
 */
object SpannedToMarkdown {

    private const val NBSP = '\u00A0'
    private const val OBJ_REPLACEMENT = '\uFFFC'

    fun convert(spanned: CharSequence, start: Int = 0, end: Int = spanned.length): String {
        val len = spanned.length
        val safeStart = min(start, end).coerceIn(0, len)
        val safeEnd = max(start, end).coerceIn(0, len)
        if (safeStart >= safeEnd) return ""

        val runs = if (spanned is Spanned) {
            extractSpanRuns(spanned, safeStart, safeEnd)
        } else {
            emptyList()
        }
        return convertWithRuns(spanned, runs, safeStart, safeEnd)
    }

    private fun extractSpanRuns(spanned: Spanned, rangeStart: Int, rangeEnd: Int): List<MdSpanRun> {
        val rawSpans = spanned.getSpans(rangeStart, rangeEnd, Any::class.java) ?: return emptyList()
        val runs = ArrayList<MdSpanRun>(rawSpans.size)
        for (span in rawSpans) {
            if (span == null) continue
            val s = spanned.getSpanStart(span)
            val e = spanned.getSpanEnd(span)
            if (s < 0 || e <= s || e <= rangeStart || s >= rangeEnd) continue

            val kind = classifyAndroidSpan(span) ?: continue
            runs.add(MdSpanRun(kind = kind, start = s, end = e))
        }
        return runs
    }

    private fun classifyAndroidSpan(span: Any): MdSpanKind? {
        // Explicitly ignore decorative color spans before anything else.
        if (span is ForegroundColorSpan || span is BackgroundColorSpan) return null

        return when (span) {
            is HeadingSpan -> MdSpanKind.Heading(span.level.coerceIn(1, 6))
            is BlockQuoteSpan -> MdSpanKind.BlockQuote
            is MarkdownListMetaSpan -> MdSpanKind.ListItemMeta(
                ordered = span.ordered,
                level = span.level.coerceAtLeast(0),
                number = span.number
            )
            is CodeBlockSpan -> MdSpanKind.CodeBlock
            is ThematicBreakSpan -> MdSpanKind.ThematicBreak
            // LinkSpan extends URLSpan in Markwon 4.6.2: ALWAYS check LinkSpan before URLSpan.
            is LinkSpan -> MdSpanKind.Link(url = span.link.orEmpty(), priority = 2)
            is URLSpan -> MdSpanKind.Link(url = span.url.orEmpty(), priority = 1)
            is StrikethroughSpan -> MdSpanKind.Strikethrough
            is StrongEmphasisSpan -> MdSpanKind.Strong
            is EmphasisSpan -> MdSpanKind.Emphasis
            is CodeSpan -> MdSpanKind.InlineCode
            else -> null
        }
    }

    internal fun convertWithRuns(
        text: CharSequence,
        spans: List<MdSpanRun>,
        start: Int = 0,
        end: Int = text.length
    ): String {
        val len = text.length
        val safeStart = min(start, end).coerceIn(0, len)
        val safeEnd = max(start, end).coerceIn(0, len)
        if (safeStart >= safeEnd) return ""

        val relevantSpans = spans.filter { it.end > it.start && it.end > safeStart && it.start < safeEnd }
        val inlineSpans = relevantSpans.filter { isInlineKind(it.kind) }

        val lineSlices = splitSelectedLineSlices(text, safeStart, safeEnd)
        val outLines = ArrayList<String>(lineSlices.size)

        var idx = 0
        while (idx < lineSlices.size) {
            val slice = lineSlices[idx]

            // 1. Contiguous CodeBlockSpan lines -> single fenced code block
            val codeSpan = findCoveringSpan(relevantSpans, slice.start, slice.end) { it.kind is MdSpanKind.CodeBlock }
            if (codeSpan != null) {
                val quoteDepth = countCoveringSpans(relevantSpans, slice.start, slice.end) {
                    it.kind is MdSpanKind.BlockQuote
                }
                val codeLines = ArrayList<Pair<String, Boolean>>() // (cleanedLine, wasNbspOnlyPadding)
                var j = idx
                while (j < lineSlices.size) {
                    val cur = lineSlices[j]
                    val curCode = findCoveringSpan(relevantSpans, cur.start, cur.end) {
                        it.kind is MdSpanKind.CodeBlock
                    }
                    if (curCode == null) break
                    val rawSub = text.subSequence(cur.start, cur.end).toString()
                    val nbspPadding = isPureNbspOrObjectLine(rawSub)
                    codeLines.add(cleanText(text, cur.start, cur.end) to nbspPadding)
                    j++
                }
                // Strip Markwon's synthetic NBSP-only padding lines at start/end of CodeBlockSpan
                // while preserving genuine code indentation.
                while (codeLines.isNotEmpty() && codeLines.first().second) {
                    codeLines.removeAt(0)
                }
                while (codeLines.isNotEmpty() && codeLines.last().second) {
                    codeLines.removeAt(codeLines.lastIndex)
                }
                val codeBody = codeLines.joinToString("\n") { it.first }
                val fenceLen = max(3, longestBacktickRun(codeBody) + 1)
                val fence = "`".repeat(fenceLen)
                val quotePrefix = "> ".repeat(quoteDepth)
                outLines.add("$quotePrefix$fence")
                if (codeBody.isNotEmpty()) {
                    for (cl in codeLines) {
                        outLines.add(if (quoteDepth > 0 && cl.first.isEmpty()) quotePrefix.trimEnd() else "$quotePrefix${cl.first}")
                    }
                }
                outLines.add("$quotePrefix$fence")
                idx = j
                continue
            }

            // 2. ThematicBreakSpan -> ---
            val hrSpan = findCoveringSpan(relevantSpans, slice.start, slice.end) {
                it.kind is MdSpanKind.ThematicBreak
            }
            if (hrSpan != null) {
                val quoteDepth = countCoveringSpans(relevantSpans, slice.start, slice.end) {
                    it.kind is MdSpanKind.BlockQuote
                }
                outLines.add("${"> ".repeat(quoteDepth)}---")
                idx++
                continue
            }

            // 3. Normal / Heading / Quote / List line
            val quoteDepth = countCoveringSpans(relevantSpans, slice.start, slice.end) {
                it.kind is MdSpanKind.BlockQuote
            }
            val headingSpan = findCoveringSpan(relevantSpans, slice.start, slice.end) {
                it.kind is MdSpanKind.Heading
            }
            val listSpan = findInnermostListSpan(relevantSpans, slice.start, slice.end)

            val renderedInline = renderInlineRange(text, slice.start, slice.end, inlineSpans)

            // Heading prefix ONLY when selection covers the heading/paragraph start (or full line start).
            val headingPrefix = if (headingSpan != null && slice.start <= headingSpan.start) {
                val lvl = (headingSpan.kind as MdSpanKind.Heading).level.coerceIn(1, 6)
                "#".repeat(lvl) + " "
            } else {
                ""
            }

            // List prefix: deepest MarkdownListMetaSpan covering this line.
            // First line of that list item emits indent + marker; continuation lines emit hanging indent.
            val listPrefix = if (listSpan != null) {
                val meta = listSpan.kind as MdSpanKind.ListItemMeta
                val indent = "  ".repeat(meta.level.coerceAtLeast(0))
                val isFirstLineOfItem = !hasNewlineBetween(text, listSpan.start, slice.origLineStart)
                if (isFirstLineOfItem) {
                    val marker = if (meta.ordered) "${meta.number}. " else "- "
                    "$indent$marker"
                } else if (renderedInline.isNotEmpty()) {
                    "$indent  "
                } else {
                    ""
                }
            } else {
                ""
            }

            val quotePrefix = if (quoteDepth > 0) "> ".repeat(quoteDepth) else ""
            val lineOut = if (renderedInline.isEmpty() && headingPrefix.isEmpty() && listPrefix.isEmpty()) {
                if (quoteDepth > 0) quotePrefix.trimEnd() else ""
            } else {
                "$quotePrefix$listPrefix$headingPrefix$renderedInline"
            }
            outLines.add(lineOut)
            idx++
        }

        return outLines.joinToString("\n")
    }

    private data class LineSlice(
        val start: Int,
        val end: Int,
        val origLineStart: Int
    )

    private fun splitSelectedLineSlices(text: CharSequence, selStart: Int, selEnd: Int): List<LineSlice> {
        val result = ArrayList<LineSlice>()
        var pos = selStart
        while (pos <= selEnd) {
            var lineEnd = pos
            while (lineEnd < selEnd && text[lineEnd] != '\n') {
                lineEnd++
            }
            val effectiveEnd = if (lineEnd > pos && text[lineEnd - 1] == '\r') lineEnd - 1 else lineEnd
            var origLineStart = pos
            while (origLineStart > 0 && text[origLineStart - 1] != '\n') {
                origLineStart--
            }
            result.add(LineSlice(start = pos, end = effectiveEnd, origLineStart = origLineStart))
            if (lineEnd >= selEnd) break
            pos = lineEnd + 1
            // Trailing newline right at selEnd does not create an extra empty line.
            if (pos == selEnd) break
        }
        return result
    }

    private fun findCoveringSpan(
        spans: List<MdSpanRun>,
        sliceStart: Int,
        sliceEnd: Int,
        predicate: (MdSpanRun) -> Boolean
    ): MdSpanRun? {
        for (span in spans) {
            if (!predicate(span)) continue
            if (overlapsLine(span, sliceStart, sliceEnd)) return span
        }
        return null
    }

    private fun countCoveringSpans(
        spans: List<MdSpanRun>,
        sliceStart: Int,
        sliceEnd: Int,
        predicate: (MdSpanRun) -> Boolean
    ): Int {
        var count = 0
        for (span in spans) {
            if (predicate(span) && overlapsLine(span, sliceStart, sliceEnd)) {
                count++
            }
        }
        return count
    }

    private fun findInnermostListSpan(
        spans: List<MdSpanRun>,
        sliceStart: Int,
        sliceEnd: Int
    ): MdSpanRun? {
        var best: MdSpanRun? = null
        var bestLevel = -1
        var bestLen = Int.MAX_VALUE
        for (span in spans) {
            val meta = span.kind as? MdSpanKind.ListItemMeta ?: continue
            if (!overlapsLine(span, sliceStart, sliceEnd)) continue
            val spanLen = span.end - span.start
            if (meta.level > bestLevel || (meta.level == bestLevel && spanLen < bestLen)) {
                best = span
                bestLevel = meta.level
                bestLen = spanLen
            }
        }
        return best
    }

    private fun overlapsLine(span: MdSpanRun, sliceStart: Int, sliceEnd: Int): Boolean {
        return if (sliceStart == sliceEnd) {
            sliceStart in span.start until span.end
        } else {
            span.start < sliceEnd && span.end > sliceStart
        }
    }

    private fun hasNewlineBetween(text: CharSequence, from: Int, to: Int): Boolean {
        val start = from.coerceIn(0, text.length)
        val end = to.coerceIn(0, text.length)
        for (i in start until end) {
            if (text[i] == '\n') return true
        }
        return false
    }

    private fun isInlineKind(kind: MdSpanKind): Boolean = when (kind) {
        is MdSpanKind.Link,
        is MdSpanKind.Strikethrough,
        is MdSpanKind.Strong,
        is MdSpanKind.Emphasis,
        is MdSpanKind.InlineCode -> true
        else -> false
    }

    private enum class StyleKind(val marker: String, val weight: Int) {
        STRONG("**", 10),
        EMPHASIS("*", 20),
        STRIKETHROUGH("~~", 30)
    }

    private data class StyleInterval(
        val kind: StyleKind,
        val start: Int,
        val end: Int
    )

    private sealed class AtomicSegment {
        abstract val start: Int
        abstract val end: Int

        data class Code(override val start: Int, override val end: Int) : AtomicSegment()
        data class Link(
            override val start: Int,
            override val end: Int,
            val url: String,
            val priority: Int
        ) : AtomicSegment()
    }

    /**
     * Renders inline spans inside `[rangeStart, rangeEnd)` using a balanced interval event stack.
     * Any span that extends beyond `[rangeStart, rangeEnd)` is clipped to the selection boundary
     * and cleanly closed, so partial / cross-tag selections always produce valid Markdown.
     */
    private fun renderInlineRange(
        text: CharSequence,
        rangeStart: Int,
        rangeEnd: Int,
        allInlineSpans: List<MdSpanRun>,
        allowLinks: Boolean = true
    ): String {
        if (rangeStart >= rangeEnd) return ""

        // 1. Resolve non-overlapping Link spans (LinkSpan priority 2 > URLSpan priority 1)
        val resolvedLinks = if (allowLinks) {
            resolveNonOverlappingLinks(text, rangeStart, rangeEnd, allInlineSpans)
        } else {
            emptyList()
        }

        // 2. Resolve non-overlapping InlineCode spans outside of Link spans
        val resolvedCodes = resolveNonOverlappingCodes(text, rangeStart, rangeEnd, allInlineSpans, resolvedLinks)

        val atomics: List<AtomicSegment> = (resolvedLinks + resolvedCodes).sortedBy { it.start }

        // 3. Collect and normalize style spans (Strong / Emphasis / Strikethrough)
        val rawStyles = ArrayList<StyleInterval>()
        for (span in allInlineSpans) {
            val styleKind = when (span.kind) {
                is MdSpanKind.Strong -> StyleKind.STRONG
                is MdSpanKind.Emphasis -> StyleKind.EMPHASIS
                is MdSpanKind.Strikethrough -> StyleKind.STRIKETHROUGH
                else -> null
            } ?: continue
            val clippedStart = max(span.start, rangeStart)
            val clippedEnd = min(span.end, rangeEnd)
            val trimmed = trimWhitespaceRange(text, clippedStart, clippedEnd) ?: continue
            rawStyles.add(StyleInterval(styleKind, trimmed.first, trimmed.second))
        }

        // 4. Split style intervals around atomic segments so outer styles either fully enclose
        //    an atomic segment or lie strictly outside it (never straddling an atomic boundary).
        val outerStyles = ArrayList<StyleInterval>()
        for (st in mergeSameKindStyles(rawStyles)) {
            splitStyleAroundAtomics(text, st, atomics, outerStyles)
        }
        val mergedOuterStyles = mergeSameKindStyles(outerStyles)

        // 5. Sweep event points dynamically with a LIFO balanced marker stack.
        // Using a dynamic nextPos scan ensures reopened intervals shifted past whitespace
        // (e.g. "* tail" -> " *tail*") are visited at their new start offset.
        val atomicByStart = atomics.associateBy { it.start }
        val pendingOpens = ArrayList<StyleInterval>(mergedOuterStyles)
        val stack = ArrayList<StyleInterval>()
        val sb = StringBuilder(rangeEnd - rangeStart + 16)

        var pos = rangeStart
        while (pos <= rangeEnd) {
            // 5a. Close any open style intervals ending at or before pos
            var lowestClosing = -1
            for (sIdx in stack.indices) {
                if (stack[sIdx].end <= pos) {
                    lowestClosing = sIdx
                    break
                }
            }
            if (lowestClosing >= 0) {
                val toReopen = ArrayList<StyleInterval>()
                for (sIdx in stack.lastIndex downTo lowestClosing) {
                    val popped = stack.removeAt(sIdx)
                    sb.append(popped.kind.marker)
                    if (popped.end > pos) {
                        toReopen.add(popped)
                    }
                }
                // Reopen still-active styles; if the remaining slice starts with whitespace,
                // defer reopening until after the leading whitespace for valid CommonMark flanking.
                for (rIdx in toReopen.lastIndex downTo 0) {
                    val rem = toReopen[rIdx]
                    val trimmedRem = trimWhitespaceRange(text, pos, rem.end) ?: continue
                    if (trimmedRem.first == pos) {
                        sb.append(rem.kind.marker)
                        stack.add(StyleInterval(rem.kind, pos, trimmedRem.second))
                    } else if (!isStrictlyInsideAny(trimmedRem.first, atomics)) {
                        pendingOpens.add(StyleInterval(rem.kind, trimmedRem.first, trimmedRem.second))
                    }
                }
            }

            if (pos >= rangeEnd) break

            // 5b. Open style intervals starting at pos (wider spans first, then outer weight)
            val startingHere = pendingOpens.filter { it.start == pos }
            if (startingHere.isNotEmpty()) {
                pendingOpens.removeAll(startingHere.toSet())
                val ordered = startingHere.sortedWith(
                    compareByDescending<StyleInterval> { it.end }
                        .thenBy { it.kind.weight }
                )
                for (st in ordered) {
                    if (stack.any { it.kind == st.kind }) continue
                    sb.append(st.kind.marker)
                    stack.add(st)
                }
            }

            // 5c. Emit segment content for [pos, nextPos)
            val atom = atomicByStart[pos]
            if (atom != null) {
                when (atom) {
                    is AtomicSegment.Code -> {
                        val codeText = stripInlineCodeEdgeNbsp(text, atom.start, atom.end)
                        if (codeText.isNotEmpty()) {
                            sb.append(wrapInlineCode(codeText))
                        }
                    }
                    is AtomicSegment.Link -> {
                        sb.append(renderLinkSegment(text, atom, allInlineSpans, stack))
                    }
                }
                pos = atom.end
                continue
            }

            var nextPos = rangeEnd
            for (a in atomics) {
                if (a.start in (pos + 1) until nextPos) {
                    nextPos = a.start
                }
            }
            for (st in pendingOpens) {
                if (st.start in (pos + 1) until nextPos && !isStrictlyInsideAny(st.start, atomics)) {
                    nextPos = st.start
                }
            }
            for (st in stack) {
                if (st.end in (pos + 1) until nextPos) {
                    nextPos = st.end
                }
            }

            sb.append(cleanText(text, pos, nextPos))
            pos = nextPos
        }

        // Guarantee every open marker is closed
        for (sIdx in stack.lastIndex downTo 0) {
            sb.append(stack[sIdx].kind.marker)
        }
        return sb.toString()
    }

    private fun renderLinkSegment(
        text: CharSequence,
        link: AtomicSegment.Link,
        allInlineSpans: List<MdSpanRun>,
        activeOuterStack: List<StyleInterval>
    ): String {
        val plain = cleanText(text, link.start, link.end)
        val url = link.url.trim()
        if (url.startsWith("file://", ignoreCase = true)) {
            return wrapInlineCode(plain)
        }
        if (url.isEmpty()) {
            return plain
        }
        if (plain.trim() == url) {
            return url
        }

        // Exclude style kinds that are already open outside the link to avoid double-wrapping.
        val activeOuterKinds = activeOuterStack.map { it.kind }.toSet()
        val innerSpans = allInlineSpans.filter { span ->
            when (span.kind) {
                is MdSpanKind.Link -> false
                is MdSpanKind.Strong -> StyleKind.STRONG !in activeOuterKinds
                is MdSpanKind.Emphasis -> StyleKind.EMPHASIS !in activeOuterKinds
                is MdSpanKind.Strikethrough -> StyleKind.STRIKETHROUGH !in activeOuterKinds
                is MdSpanKind.InlineCode -> true
                else -> false
            }
        }
        val innerRendered = renderInlineRange(
            text = text,
            rangeStart = link.start,
            rangeEnd = link.end,
            allInlineSpans = innerSpans,
            allowLinks = false
        )
        return "[$innerRendered]($url)"
    }

    private fun resolveNonOverlappingLinks(
        text: CharSequence,
        rangeStart: Int,
        rangeEnd: Int,
        spans: List<MdSpanRun>
    ): List<AtomicSegment.Link> {
        val candidates = ArrayList<AtomicSegment.Link>()
        for (span in spans) {
            val linkKind = span.kind as? MdSpanKind.Link ?: continue
            val s = max(span.start, rangeStart)
            val e = min(span.end, rangeEnd)
            val trimmed = trimWhitespaceRange(text, s, e) ?: continue
            candidates.add(AtomicSegment.Link(trimmed.first, trimmed.second, linkKind.url, linkKind.priority))
        }
        if (candidates.isEmpty()) return emptyList()

        // LinkSpan (priority 2) beats URLSpan (priority 1); tie-break by wider span then earlier start.
        val sorted = candidates.sortedWith(
            compareByDescending<AtomicSegment.Link> { it.priority }
                .thenByDescending { it.end - it.start }
                .thenBy { it.start }
        )
        val accepted = ArrayList<AtomicSegment.Link>()
        for (cand in sorted) {
            if (accepted.none { it.start < cand.end && it.end > cand.start }) {
                accepted.add(cand)
            }
        }
        return accepted.sortedBy { it.start }
    }

    private fun resolveNonOverlappingCodes(
        text: CharSequence,
        rangeStart: Int,
        rangeEnd: Int,
        spans: List<MdSpanRun>,
        links: List<AtomicSegment.Link>
    ): List<AtomicSegment.Code> {
        val candidates = ArrayList<AtomicSegment.Code>()
        for (span in spans) {
            if (span.kind !is MdSpanKind.InlineCode) continue
            val s = max(span.start, rangeStart)
            val e = min(span.end, rangeEnd)
            if (s >= e) continue
            if (stripInlineCodeEdgeNbsp(text, s, e).isEmpty()) continue
            // Skip code spans that overlap any link (codes inside links are handled by renderLinkSegment).
            if (links.any { it.start < e && it.end > s }) continue
            candidates.add(AtomicSegment.Code(s, e))
        }
        if (candidates.isEmpty()) return emptyList()

        val sorted = candidates.sortedWith(
            compareBy<AtomicSegment.Code> { it.start }.thenByDescending { it.end }
        )
        val accepted = ArrayList<AtomicSegment.Code>()
        for (cand in sorted) {
            if (accepted.none { it.start < cand.end && it.end > cand.start }) {
                accepted.add(cand)
            }
        }
        return accepted
    }

    private fun splitStyleAroundAtomics(
        text: CharSequence,
        style: StyleInterval,
        atomics: List<AtomicSegment>,
        out: MutableList<StyleInterval>
    ) {
        var curStart = style.start
        val curEnd = style.end
        for (atom in atomics) {
            if (atom.end <= curStart) continue
            if (atom.start >= curEnd) break

            // Completely enclosed by style -> keep style unbroken across atom
            if (curStart <= atom.start && curEnd >= atom.end) {
                continue
            }
            // Completely inside atom -> drop from outer styles (Link renders its own inner styles)
            if (curStart >= atom.start && curEnd <= atom.end) {
                return
            }
            // Style starts before atom and ends inside atom -> emit prefix before atom, drop overlap
            if (curStart < atom.start && curEnd < atom.end) {
                trimWhitespaceRange(text, curStart, atom.start)?.let {
                    out.add(StyleInterval(style.kind, it.first, it.second))
                }
                return
            }
            // Style starts inside atom and ends after atom -> advance curStart to atom.end
            if (curStart > atom.start && curEnd > atom.end) {
                curStart = atom.end
            }
        }
        trimWhitespaceRange(text, curStart, curEnd)?.let {
            out.add(StyleInterval(style.kind, it.first, it.second))
        }
    }

    private fun mergeSameKindStyles(styles: List<StyleInterval>): List<StyleInterval> {
        if (styles.size <= 1) return styles
        val out = ArrayList<StyleInterval>(styles.size)
        for (kind in StyleKind.entries) {
            val group = styles.filter { it.kind == kind }.sortedWith(
                compareBy<StyleInterval> { it.start }.thenBy { it.end }
            )
            var cur: StyleInterval? = null
            for (st in group) {
                if (cur == null) {
                    cur = st
                } else if (st.start <= cur.end) {
                    cur = cur.copy(end = max(cur.end, st.end))
                } else {
                    out.add(cur)
                    cur = st
                }
            }
            if (cur != null) out.add(cur)
        }
        return out
    }

    private fun isStrictlyInsideAny(pos: Int, atomics: List<AtomicSegment>): Boolean {
        for (a in atomics) {
            if (pos > a.start && pos < a.end) return true
        }
        return false
    }

    private fun trimWhitespaceRange(text: CharSequence, start: Int, end: Int): Pair<Int, Int>? {
        var s = start
        var e = end
        while (s < e && isIgnorableBoundaryChar(text[s])) s++
        while (e > s && isIgnorableBoundaryChar(text[e - 1])) e--
        if (s >= e) return null
        if (cleanText(text, s, e).isEmpty()) return null
        return s to e
    }

    private fun isIgnorableBoundaryChar(ch: Char): Boolean {
        return ch == ' ' || ch == '\t' || ch == NBSP || ch == OBJ_REPLACEMENT
    }

    private fun isPureNbspOrObjectLine(raw: String): Boolean {
        if (raw.isEmpty()) return false
        var sawSpecial = false
        for (ch in raw) {
            if (ch == NBSP || ch == OBJ_REPLACEMENT) {
                sawSpecial = true
            } else if (ch != '\r') {
                return false
            }
        }
        return sawSpecial
    }

    internal fun stripInlineCodeEdgeNbsp(text: CharSequence, start: Int, end: Int): String {
        var s = start
        var e = end
        // Markwon 4.6.2 synthesizes at most one leading and one trailing NBSP around CodeSpan;
        // strip only those synthetic NBSPs while preserving genuine ordinary spaces inside code.
        if (s < e && text[s] == NBSP) s++
        if (e > s && text[e - 1] == NBSP) e--
        return cleanText(text, s, e)
    }

    internal fun cleanText(text: CharSequence, start: Int = 0, end: Int = text.length): String {
        val sb = StringBuilder(end - start)
        for (i in start until end) {
            when (val ch = text[i]) {
                NBSP -> sb.append(' ')
                OBJ_REPLACEMENT -> Unit
                else -> sb.append(ch)
            }
        }
        return sb.toString()
    }

    internal fun wrapInlineCode(code: String): String {
        if (code.isEmpty()) return ""
        val maxRun = longestBacktickRun(code)
        val delim = "`".repeat(maxRun + 1)
        val needsSpacePad = code.startsWith('`') ||
            code.endsWith('`') ||
            (code.length >= 2 && code.startsWith(' ') && code.endsWith(' ') && code.any { it != ' ' })
        return if (needsSpacePad) {
            "$delim $code $delim"
        } else {
            "$delim$code$delim"
        }
    }

    internal fun longestBacktickRun(s: String): Int {
        var maxRun = 0
        var cur = 0
        for (ch in s) {
            if (ch == '`') {
                cur++
                if (cur > maxRun) maxRun = cur
            } else {
                cur = 0
            }
        }
        return maxRun
    }
}
