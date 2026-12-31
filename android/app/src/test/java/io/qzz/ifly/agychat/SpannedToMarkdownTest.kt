package io.qzz.ifly.agychat

import android.text.Spanned
import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * Pure-JVM unit tests for [SpannedToMarkdown] (no Robolectric or Android framework mocks required).
 */
class SpannedToMarkdownTest {

    /**
     * Minimal JVM implementation of [android.text.Spanned] so we can also exercise the public
     * [SpannedToMarkdown.convert] entry point with [MarkdownListMetaSpan] directly on the JVM.
     */
    private class FakeSpanned(
        private val raw: String,
        private val entries: List<Triple<Any, Int, Int>>
    ) : Spanned, CharSequence by raw {

        @Suppress("UNCHECKED_CAST")
        override fun <T : Any?> getSpans(start: Int, end: Int, type: Class<T>?): Array<T> {
            val matched = entries
                .filter { (span, s, e) ->
                    s <= end && e >= start && (type == null || type.isInstance(span))
                }
                .map { it.first }
            val array = java.lang.reflect.Array.newInstance(type ?: Any::class.java, matched.size) as Array<T>
            for (i in matched.indices) {
                array[i] = matched[i] as T
            }
            return array
        }

        override fun getSpanStart(tag: Any?): Int = entries.firstOrNull { it.first === tag }?.second ?: -1
        override fun getSpanEnd(tag: Any?): Int = entries.firstOrNull { it.first === tag }?.third ?: -1
        override fun getSpanFlags(tag: Any?): Int = 0
        override fun nextSpanTransition(start: Int, limit: Int, type: Class<*>?): Int = limit
        override fun toString(): String = raw
    }

    @Test
    fun inlineBoldItalicStrikethrough() {
        val text = "Hello bold italic strike end"
        val spans = listOf(
            MdSpanRun(MdSpanKind.Strong, 6, 10),
            MdSpanRun(MdSpanKind.Emphasis, 11, 17),
            MdSpanRun(MdSpanKind.Strikethrough, 18, 24)
        )
        assertEquals(
            "Hello **bold** *italic* ~~strike~~ end",
            SpannedToMarkdown.convertWithRuns(text, spans)
        )
    }

    @Test
    fun inlineCodeWithBacktickConflictProtection() {
        val text = "Run `echo hi` and ``a`` now"
        val spans = listOf(
            MdSpanRun(MdSpanKind.InlineCode, 4, 13),
            MdSpanRun(MdSpanKind.InlineCode, 18, 23)
        )
        assertEquals(
            "Run `` `echo hi` `` and ``` ``a`` ``` now",
            SpannedToMarkdown.convertWithRuns(text, spans)
        )
    }

    @Test
    fun inlineCodeStripsMarkwonSyntheticEdgeNbspWhilePreservingRealSpaces() {
        // Markwon 4.6.2 wraps CodeSpan text with synthetic leading/trailing \u00A0: "\u00A0foo\u00A0"
        val text = "Call \u00A0foo\u00A0 and \u00A0 bar \u00A0 plus \u00A0 baz\u00A0 end"
        val fooStart = 5
        val fooEnd = 10 // "\u00A0foo\u00A0"
        val barStart = 15
        val barEnd = 22 // "\u00A0 bar \u00A0" -> content " bar " (CommonMark §6.1 pads to "`  bar  `")
        val bazStart = 28
        val bazEnd = 34 // "\u00A0 baz\u00A0" -> content " baz" (no padding needed -> "` baz`")
        val spans = listOf(
            MdSpanRun(MdSpanKind.InlineCode, fooStart, fooEnd),
            MdSpanRun(MdSpanKind.InlineCode, barStart, barEnd),
            MdSpanRun(MdSpanKind.InlineCode, bazStart, bazEnd)
        )

        // Full selection strips only the synthetic edge NBSPs and preserves genuine ordinary spaces
        assertEquals(
            "Call `foo` and `  bar  ` plus ` baz` end",
            SpannedToMarkdown.convertWithRuns(text, spans)
        )

        // Partial selection from synthetic leading NBSP into middle of token: "\u00A0fo" -> `fo`
        assertEquals(
            "`fo`",
            SpannedToMarkdown.convertWithRuns(text, spans, fooStart, fooStart + 3)
        )

        // Partial selection from middle of token through trailing NBSP: "oo\u00A0" -> `oo`
        assertEquals(
            "`oo`",
            SpannedToMarkdown.convertWithRuns(text, spans, fooStart + 2, fooEnd)
        )
    }

    @Test
    fun nestedOrderedAndUnorderedLists() {
        val line0 = "First step"
        val line1 = "Sub bullet A"
        val line2 = "Deep numbered 1"
        val line3 = "Second step"
        val text = listOf(line0, line1, line2, line3).joinToString("\n")

        val l0Start = 0
        val l1Start = line0.length + 1
        val l2Start = l1Start + line1.length + 1
        val l3Start = l2Start + line2.length + 1

        // Mimic Markwon's nested span coverage: outer ListItem span encompasses child ListItems
        val fakeSpanned = FakeSpanned(
            text,
            listOf(
                Triple(MarkdownListMetaSpan(ordered = true, level = 0, number = 1), l0Start, l2Start + line2.length),
                Triple(MarkdownListMetaSpan(ordered = false, level = 1, number = 0), l1Start, l2Start + line2.length),
                Triple(MarkdownListMetaSpan(ordered = true, level = 2, number = 1), l2Start, l2Start + line2.length),
                Triple(MarkdownListMetaSpan(ordered = true, level = 0, number = 2), l3Start, text.length)
            )
        )

        val expected = """
            1. First step
              - Sub bullet A
                1. Deep numbered 1
            2. Second step
        """.trimIndent()
        assertEquals(expected, SpannedToMarkdown.convert(fakeSpanned, 0, text.length))
    }

    @Test
    fun blockQuoteMultiLineAndNested() {
        val text = "Quoted line 1\nNested quote"
        val spans = listOf(
            MdSpanRun(MdSpanKind.BlockQuote, 0, text.length),
            MdSpanRun(MdSpanKind.BlockQuote, 14, text.length)
        )
        assertEquals(
            "> Quoted line 1\n> > Nested quote",
            SpannedToMarkdown.convertWithRuns(text, spans)
        )
    }

    @Test
    fun headingPrefixOnlyWhenSelectionCoversStart() {
        val text = "Section Title\nBody text"
        val spans = listOf(
            MdSpanRun(MdSpanKind.Heading(2), 0, 13)
        )
        // Full heading selected -> includes ##
        assertEquals("## Section Title", SpannedToMarkdown.convertWithRuns(text, spans, 0, 13))
        // Start of heading selected -> includes ##
        assertEquals("## Section", SpannedToMarkdown.convertWithRuns(text, spans, 0, 7))
        // Mid-heading word selected -> plain text without ##
        assertEquals("Title", SpannedToMarkdown.convertWithRuns(text, spans, 8, 13))
    }

    @Test
    fun linkSpanTakesPrecedenceOverUrlSpanAndBareUrl() {
        val text = "See Docs and https://term.ifly.qzz.io/"
        val spans = listOf(
            // Lower-priority URLSpan vs higher-priority LinkSpan on the exact same range [4, 8)
            MdSpanRun(MdSpanKind.Link("https://fallback.example/old", priority = 1), 4, 8),
            MdSpanRun(MdSpanKind.Link("https://term.ifly.qzz.io/docs", priority = 2), 4, 8),
            // Bare URL where link text == url -> output bare URL without [url](url)
            MdSpanRun(MdSpanKind.Link("https://term.ifly.qzz.io/", priority = 2), 13, text.length)
        )
        assertEquals(
            "See [Docs](https://term.ifly.qzz.io/docs) and https://term.ifly.qzz.io/",
            SpannedToMarkdown.convertWithRuns(text, spans)
        )
    }

    @Test
    fun fileUrlProtectedAsInlineCode() {
        val text = "Edited ChatActivity.kt successfully"
        val spans = listOf(
            MdSpanRun(MdSpanKind.Link("file:///D:/src/iflyterm/ChatActivity.kt", priority = 2), 7, 22)
        )
        assertEquals(
            "Edited `ChatActivity.kt` successfully",
            SpannedToMarkdown.convertWithRuns(text, spans)
        )
    }

    @Test
    fun nbspCleanedAndObjectReplacementRemovedAndCodeBlockFenceUpgraded() {
        val codeText = "\u00A0\nval\u00A0x = \"```\"\uFFFC\n\u00A0"
        val spans = listOf(
            MdSpanRun(MdSpanKind.CodeBlock, 0, codeText.length)
        )
        val expected = "````\nval x = \"```\"\n````"
        assertEquals(expected, SpannedToMarkdown.convertWithRuns(codeText, spans))

        // ThematicBreak with NBSP placeholder -> ---
        val hrText = "\u00A0"
        assertEquals(
            "---",
            SpannedToMarkdown.convertWithRuns(hrText, listOf(MdSpanRun(MdSpanKind.ThematicBreak, 0, 1)))
        )
    }

    @Test
    fun partialCrossTagTruncationProducesBalancedClosedMarkdown() {
        // Original: "prefix **bold *italic** tail*"
        // Plain text in Spanned: "prefix bold italic tail"
        // Strong covers "bold italic" [7, 18), Emphasis covers "italic tail" [12, 23)
        val text = "prefix bold italic tail"
        val spans = listOf(
            MdSpanRun(MdSpanKind.Strong, 7, 18),
            MdSpanRun(MdSpanKind.Emphasis, 12, 23)
        )

        // Selection slices mid-Strong and mid-Emphasis: "old itali" [8, 17)
        val midSlice = SpannedToMarkdown.convertWithRuns(text, spans, 8, 17)
        assertEquals("**old *itali***", midSlice)

        // Selection spans across overlapping boundary: "bold italic tail" [7, 23)
        val fullOverlap = SpannedToMarkdown.convertWithRuns(text, spans, 7, 23)
        assertEquals("**bold *italic*** *tail*", fullOverlap)
    }
}
