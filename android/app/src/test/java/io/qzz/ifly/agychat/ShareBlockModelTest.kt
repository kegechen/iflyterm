package io.qzz.ifly.agychat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pure-JVM unit tests for [ShareBlockModel] (7-type parser, lossless serializer,
 * fenced segment splitter, tri-state list selection, and in-place block redaction/undo).
 */
class ShareBlockModelTest {

    @Test
    fun parsesAllSevenSemanticBlockTypes() {
        val md = """
            # Main Title

            A summary paragraph with **bold** text.

            - First item
            - [x] Done task
              1. Nested ordered

            > Quoted conclusion line 1
            > Quoted conclusion line 2

            ```kotlin
            fun greet() = "hi"
            ```

            | Key | Value |
            | :--- | ---: |
            | CPU | 42% |

            ---
        """.trimIndent()

        val blocks = parseMarkdownBlocks(md)
        assertEquals(
            listOf(
                ShareBlockType.HEADING,
                ShareBlockType.PARAGRAPH,
                ShareBlockType.LIST,
                ShareBlockType.QUOTE,
                ShareBlockType.CODE,
                ShareBlockType.TABLE,
                ShareBlockType.HR
            ),
            blocks.map { it.type }
        )

        assertEquals(1, blocks[0].level)
        assertEquals("Main Title", blocks[0].text)
        assertEquals(3, blocks[2].items.size)
        assertEquals(TaskItemState.CHECKED, blocks[2].items[1].taskState)
        assertEquals(1, blocks[2].items[2].indent)
        assertTrue(blocks[2].items[2].ordered)
        assertEquals("kotlin", blocks[4].lang)
        assertEquals("fun greet() = \"hi\"", blocks[4].code)
        assertEquals(listOf("Key", "Value"), blocks[5].headers)
        assertEquals(listOf(ShareTableAlign.LEFT, ShareTableAlign.RIGHT), blocks[5].alignments)
        assertEquals(listOf(listOf("CPU", "42%")), blocks[5].rows)

        // Round-trip serialization preserves semantics cleanly
        val serialized = serializeBlocksToMarkdown(blocks)
        assertTrue(serialized.contains("# Main Title"))
        assertTrue(serialized.contains("- [x] Done task"))
        assertTrue(serialized.contains("  1. Nested ordered"))
        assertTrue(serialized.contains("> Quoted conclusion line 1\n> Quoted conclusion line 2"))
        assertTrue(serialized.contains("```kotlin\nfun greet() = \"hi\"\n```"))
        assertTrue(serialized.contains("| CPU | 42% |"))
        assertTrue(serialized.endsWith("---"))
    }

    @Test
    fun supportsTildeAndFourBacktickNestedCodeFences() {
        val md = """
            ~~~bash
            echo "inner ``` not closing"
            ~~~

            ````markdown
            Outer example:
            ```kotlin
            val n = 1
            ```
            ````
        """.trimIndent()

        val blocks = parseMarkdownBlocks(md)
        assertEquals(2, blocks.size)
        assertEquals(ShareBlockType.CODE, blocks[0].type)
        assertEquals('~', blocks[0].fenceChar)
        assertEquals(3, blocks[0].fenceLen)
        assertEquals("bash", blocks[0].lang)
        assertEquals("echo \"inner ``` not closing\"", blocks[0].code)

        assertEquals(ShareBlockType.CODE, blocks[1].type)
        assertEquals('`', blocks[1].fenceChar)
        assertEquals(4, blocks[1].fenceLen)
        assertEquals("markdown", blocks[1].lang)
        assertTrue(blocks[1].code.contains("```kotlin\nval n = 1\n```"))

        // splitFencedSegments stays aligned with nested fences
        val segs = splitFencedSegments(md)
        val codeSegs = segs.filterIsInstance<FencedSegment.Code>()
        assertEquals(2, codeSegs.size)
        assertEquals(blocks[1].code, codeSegs[1].code)

        // Lossless serialization keeps 4-backtick outer fence
        val serialized = serializeBlocksToMarkdown(blocks)
        assertTrue(serialized.contains("~~~bash"))
        assertTrue(serialized.contains("````markdown"))
    }

    @Test
    fun neverTruncatesCodeOver8000CharsDuringParsingOrSerialization() {
        val longLine = "val line = \"0123456789abcdef0123456789abcdef0123456789abcdef\"\n"
        val bigCode = longLine.repeat(200).trimEnd('\n') // > 11,000 chars
        assertTrue(bigCode.length > 8000)

        val md = "```kotlin\n$bigCode\n```"
        val blocks = parseMarkdownBlocks(md)
        assertEquals(1, blocks.size)
        assertEquals(ShareBlockType.CODE, blocks[0].type)
        assertEquals(bigCode.length, blocks[0].code.length)
        assertEquals(bigCode, blocks[0].code)

        val serialized = serializeBlocksToMarkdown(blocks)
        assertEquals(md, serialized)
    }

    @Test
    fun tableParsesEscapedPipesAndInlineCodePipes() {
        val md = """
            | Expr | Meaning |
            | --- | :---: |
            | `a|b` | bit or \| fallback |
            | ``x|y`` | multi-tick \| safe |
        """.trimIndent()

        val blocks = parseMarkdownBlocks(md)
        assertEquals(1, blocks.size)
        val table = blocks[0]
        assertEquals(ShareBlockType.TABLE, table.type)
        assertEquals(listOf("Expr", "Meaning"), table.headers)
        assertEquals(listOf(ShareTableAlign.LEFT, ShareTableAlign.CENTER), table.alignments)
        assertEquals(2, table.rows.size)
        assertEquals(listOf("`a|b`", "bit or | fallback"), table.rows[0])
        assertEquals(listOf("``x|y``", "multi-tick | safe"), table.rows[1])

        // Unedited & unredacted table serializes rawMarkdown verbatim
        assertEquals(md, serializeBlocksToMarkdown(blocks))
    }

    @Test
    fun listItemSelectionTriStateAndLooseListContinuation() {
        val md = """
            - Alpha

            - Beta

              - Beta child

            - Gamma
        """.trimIndent()

        val blocks = parseMarkdownBlocks(md)
        assertEquals(1, blocks.size)
        val listBlock = blocks[0]
        assertEquals(ShareBlockType.LIST, listBlock.type)
        assertEquals(4, listBlock.items.size)
        assertEquals(SelectionTriState.CHECKED, listBlock.selectionState())

        // Uncheck one item -> INDETERMINATE
        assertTrue(listBlock.setListItemSelected(listBlock.items[1].id, false))
        assertEquals(SelectionTriState.INDETERMINATE, listBlock.selectionState())
        assertTrue(listBlock.selected)

        val partialMd = serializeBlocksToMarkdown(blocks)
        assertTrue(partialMd.contains("- Alpha"))
        assertFalse(partialMd.contains("- Beta\n"))
        assertTrue(partialMd.contains("  - Beta child"))
        assertTrue(partialMd.contains("- Gamma"))

        // Uncheck all items -> UNCHECKED and serialized output becomes empty
        listBlock.setBlockSelected(false)
        assertEquals(SelectionTriState.UNCHECKED, listBlock.selectionState())
        assertEquals("", serializeBlocksToMarkdown(blocks))
    }

    @Test
    fun disambiguatesSetextHeadingFromStandaloneHorizontalRule() {
        val md = """
            Setext H1
            ===

            Setext H2
            ---

            Normal paragraph

            ---
        """.trimIndent()

        val blocks = parseMarkdownBlocks(md)
        assertEquals(
            listOf(
                ShareBlockType.HEADING,
                ShareBlockType.HEADING,
                ShareBlockType.PARAGRAPH,
                ShareBlockType.HR
            ),
            blocks.map { it.type }
        )
        assertEquals(1, blocks[0].level)
        assertEquals("Setext H1", blocks[0].text)
        assertEquals(2, blocks[1].level)
        assertEquals("Setext H2", blocks[1].text)
        assertEquals("Normal paragraph", blocks[2].text)
    }

    @Test
    fun inPlaceBlockRedactionAndUndoPreserveSelectionState() {
        val md = """
            - Public note
            - Secret token=sk-1234567890abcdef
            - Another item
        """.trimIndent()

        val blocks = parseMarkdownBlocks(md)
        val listBlock = blocks[0]
        // Deselect the third item before redacting
        listBlock.setListItemSelected(listBlock.items[2].id, false)
        assertEquals(SelectionTriState.INDETERMINATE, listBlock.selectionState())

        val fakeRedactor: (String) -> String = { s ->
            s.replace("sk-1234567890abcdef", "sk-[已脱敏]")
        }

        assertTrue(redactBlock(listBlock, fakeRedactor))
        assertTrue(listBlock.isRedacted)
        assertEquals("Secret token=sk-[已脱敏]", listBlock.items[1].text)
        // Selection state is 100% preserved
        assertTrue(listBlock.items[0].selected)
        assertTrue(listBlock.items[1].selected)
        assertFalse(listBlock.items[2].selected)
        assertEquals(SelectionTriState.INDETERMINATE, listBlock.selectionState())

        // Re-running redactor when already redacted returns false and keeps original snapshot
        assertFalse(redactBlock(listBlock, fakeRedactor))

        // Undo restores original text while still preserving selection state
        assertTrue(undoBlockRedact(listBlock))
        assertFalse(listBlock.isRedacted)
        assertNull(listBlock.beforeRedactRaw)
        assertEquals("Secret token=sk-1234567890abcdef", listBlock.items[1].text)
        assertTrue(listBlock.items[0].selected)
        assertTrue(listBlock.items[1].selected)
        assertFalse(listBlock.items[2].selected)

        // Table redaction rebuilds with alignments + escaped pipes, and undo restores verbatim rawMarkdown
        val tableMd = "| Field | Value |\n| :--- | ---: |\n| Key | `a|b` sk-1234567890abcdef |"
        val tableBlocks = parseMarkdownBlocks(tableMd)
        val tableBlock = tableBlocks[0]
        assertTrue(redactBlock(tableBlock, fakeRedactor))
        val redactedTableOut = serializeBlocksToMarkdown(tableBlocks)
        assertTrue(redactedTableOut.contains("| :--- | ---: |") || redactedTableOut.contains("| --- | ---: |"))
        assertTrue(redactedTableOut.contains("`a|b` sk-[已脱敏]"))
        assertTrue(undoBlockRedact(tableBlock))
        assertEquals(tableMd, serializeBlocksToMarkdown(tableBlocks))
    }

    @Test
    fun zeroSelectedBlocksSerializesToEmptyString() {
        val blocks = parseMarkdownBlocks("# Title\n\nBody text\n\n---")
        blocks.forEach { it.setBlockSelected(false) }
        assertEquals("", serializeBlocksToMarkdown(blocks))
    }

    @Test
    fun applyBlockEditSupportsInPlaceCrossTypeAndMultiBlockExpansion() {
        // 1. Same-type in-place edit preserves object identity, stable ID, and list child selection
        val listBlocks = parseMarkdownBlocks("- Keep\n- Drop")
        val origList = listBlocks[0]
        origList.setListItemSelected(origList.items[1].id, false)
        val sameTypeRes = applyBlockEdit(origList, "- Keep updated\n- Drop updated")
        assertEquals(1, sameTypeRes.size)
        assertTrue(sameTypeRes[0] === origList)
        assertEquals("Keep updated", origList.items[0].text)
        assertTrue(origList.items[0].selected)
        assertFalse(origList.items[1].selected)
        assertTrue(origList.edited)

        // 2. Cross-type edit: list converted to plain paragraph (no stale LIST retained)
        val listToPara = applyBlockEdit(origList, "Now a plain summary paragraph.")
        assertEquals(1, listToPara.size)
        assertEquals(origList.id, listToPara[0].id)
        assertEquals(ShareBlockType.PARAGRAPH, listToPara[0].type)
        assertTrue(listToPara[0].edited)
        assertEquals("Now a plain summary paragraph.", serializeBlocksToMarkdown(listToPara))

        // 3. Cross-type edit: code block with fences removed converts cleanly to paragraph (no double fences)
        val codeBlock = parseMarkdownBlocks("```kotlin\nval x = 1\n```")[0]
        val unfenced = applyBlockEdit(codeBlock, "Plain note without fences")
        assertEquals(1, unfenced.size)
        assertEquals(codeBlock.id, unfenced[0].id)
        assertEquals(ShareBlockType.PARAGRAPH, unfenced[0].type)
        assertEquals("Plain note without fences", serializeBlocksToMarkdown(unfenced))

        // 4. Multi-block edit: single paragraph expanded into heading + paragraph + code block
        val para = parseMarkdownBlocks("Initial text")[0]
        val multi = applyBlockEdit(
            para,
            """
            ## New Section

            Updated explanation.

            ```bash
            echo ok
            ```
            """.trimIndent()
        )
        assertEquals(3, multi.size)
        assertEquals(para.id, multi[0].id)
        assertEquals(
            listOf(ShareBlockType.HEADING, ShareBlockType.PARAGRAPH, ShareBlockType.CODE),
            multi.map { it.type }
        )
        assertTrue(multi.all { it.edited && it.selected })
        val outMd = serializeBlocksToMarkdown(multi)
        assertTrue(outMd.contains("## New Section"))
        assertTrue(outMd.contains("Updated explanation."))
        assertTrue(outMd.contains("```bash\necho ok\n```"))
    }
}
