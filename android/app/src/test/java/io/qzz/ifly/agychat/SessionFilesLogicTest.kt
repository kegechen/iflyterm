package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyApiClient
import io.qzz.ifly.agychat.data.AgyJsonParser
import io.qzz.ifly.agychat.data.SessionFileItem
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.TimeZone

class SessionFilesLogicTest {

    private val utc8 = TimeZone.getTimeZone("GMT+08:00")

    private fun sampleItem(
        id: String = "sf_1",
        path: String = "/workspace/demo/README.md",
        name: String = "README.md",
        ext: String = ".md",
        category: String = "doc",
        exists: Boolean = true,
        downloadable: Boolean = true,
        sourceKind: String = "tool_write",
        latestSeq: Int = 10,
        latestAt: String = "2027-01-01T11:30:00+08:00",
        mtimeMs: Long = 0L
    ) = SessionFileItem(
        id = id,
        path = path,
        displayPath = path,
        name = name,
        ext = ext,
        category = category,
        sizeBytes = 2048L,
        mtimeMs = mtimeMs,
        exists = exists,
        downloadable = downloadable,
        previewable = true,
        sourceKind = sourceKind,
        latestSeq = latestSeq,
        latestAt = latestAt
    )

    @Test
    fun middleTruncateFilenamePreservesFullExtension() {
        assertEquals("short.md", SessionFilesLogic.middleTruncateFilename("short.md", 28))

        val longMd = "voice_barge_in_voiceprint_architecture_spec_v2.md"
        val outMd = SessionFilesLogic.middleTruncateFilename(longMd, 28)
        assertTrue("Expected <= 28 chars, got ${outMd.length}: $outMd", outMd.length <= 28)
        assertTrue("Must preserve .md extension: $outMd", outMd.endsWith(".md"))
        assertTrue("Must contain ellipsis: $outMd", outMd.contains("…"))
        assertTrue("Must preserve leading prefix: $outMd", outMd.startsWith("voice_"))

        val longKt = "VoiceprintEnrollmentControllerImpl.kt"
        val outKt = SessionFilesLogic.middleTruncateFilename(longKt, 24)
        assertTrue(outKt.length <= 24)
        assertTrue(outKt.endsWith(".kt"))
        assertTrue(outKt.contains("…"))

        val noExt = "super_long_extensionless_makefile_artifact_name"
        val outNoExt = SessionFilesLogic.middleTruncateFilename(noExt, 20)
        assertTrue(outNoExt.length <= 20)
        assertTrue(outNoExt.contains("…"))
    }

    @Test
    fun classifyTimeGroupTodayLast7DaysAndEarlier() {
        // Anchor: 2027-01-10 14:00:00 +08:00
        val nowMs = SessionFilesLogic.parseIsoTimestampMillis("2027-01-10T14:00:00+08:00")!!
        val today = sampleItem(latestAt = "2027-01-10T00:05:00+08:00")
        val threeDaysAgo = sampleItem(latestAt = "2027-01-07T18:20:00+08:00")
        val sixDaysAgo = sampleItem(latestAt = "2027-01-04T00:00:00+08:00")
        val eightDaysAgo = sampleItem(latestAt = "2027-01-02T23:59:59+08:00")
        val fallbackMtime = sampleItem(latestAt = "", mtimeMs = nowMs - 1000L)
        val noTimestamp = sampleItem(latestAt = "", mtimeMs = 0L)

        assertEquals(SessionFilesLogic.FileTimeGroup.TODAY, SessionFilesLogic.classifyTimeGroup(today, nowMs, utc8))
        assertEquals(SessionFilesLogic.FileTimeGroup.LAST_7_DAYS, SessionFilesLogic.classifyTimeGroup(threeDaysAgo, nowMs, utc8))
        assertEquals(SessionFilesLogic.FileTimeGroup.LAST_7_DAYS, SessionFilesLogic.classifyTimeGroup(sixDaysAgo, nowMs, utc8))
        assertEquals(SessionFilesLogic.FileTimeGroup.EARLIER, SessionFilesLogic.classifyTimeGroup(eightDaysAgo, nowMs, utc8))
        assertEquals(SessionFilesLogic.FileTimeGroup.TODAY, SessionFilesLogic.classifyTimeGroup(fallbackMtime, nowMs, utc8))
        assertEquals(SessionFilesLogic.FileTimeGroup.EARLIER, SessionFilesLogic.classifyTimeGroup(noTimestamp, nowMs, utc8))
    }

    @Test
    fun buildGroupedDisplayRowsInsertsHeadersWhenNoQueryAndOmitsWhenSearching() {
        val nowMs = SessionFilesLogic.parseIsoTimestampMillis("2027-01-10T14:00:00+08:00")!!
        val items = listOf(
            sampleItem(id = "1", latestAt = "2027-01-10T12:00:00+08:00"),
            sampleItem(id = "2", latestAt = "2027-01-10T09:00:00+08:00"),
            sampleItem(id = "3", latestAt = "2027-01-08T10:00:00+08:00"),
            sampleItem(id = "4", latestAt = "2026-12-20T10:00:00+08:00")
        )

        val browseRows = SessionFilesLogic.buildGroupedDisplayRows(items, hasQuery = false, nowMs = nowMs, timeZone = utc8)
        // 3 headers (今天, 近 7 天, 更早) + 4 file rows = 7
        assertEquals(7, browseRows.size)
        assertEquals(SessionFilesLogic.FileTimeGroup.TODAY, (browseRows[0] as SessionFilesLogic.SessionFileListRow.Header).group)
        assertEquals(SessionFilesLogic.FileTimeGroup.LAST_7_DAYS, (browseRows[3] as SessionFilesLogic.SessionFileListRow.Header).group)
        assertEquals(SessionFilesLogic.FileTimeGroup.EARLIER, (browseRows[5] as SessionFilesLogic.SessionFileListRow.Header).group)

        val searchRows = SessionFilesLogic.buildGroupedDisplayRows(items, hasQuery = true, nowMs = nowMs, timeZone = utc8)
        assertEquals(4, searchRows.size)
        assertTrue(searchRows.all { it is SessionFilesLogic.SessionFileListRow.FileRow })
    }

    @Test
    fun mergePaginatedFilesDeduplicatesAndSupportsReset() {
        val p1 = listOf(
            sampleItem(id = "sf_a", latestSeq = 100),
            sampleItem(id = "sf_b", latestSeq = 90)
        )
        val p2 = listOf(
            sampleItem(id = "sf_b", latestSeq = 95), // updated duplicate
            sampleItem(id = "sf_c", latestSeq = 80)
        )

        val merged = SessionFilesLogic.mergePaginatedFiles(p1, p2, reset = false)
        assertEquals(3, merged.size)
        assertEquals("sf_a", merged[0].id)
        assertEquals("sf_b", merged[1].id)
        assertEquals(95, merged[1].latestSeq)
        assertEquals("sf_c", merged[2].id)

        val resetResult = SessionFilesLogic.mergePaginatedFiles(merged, listOf(sampleItem(id = "sf_d")), reset = true)
        assertEquals(1, resetResult.size)
        assertEquals("sf_d", resetResult[0].id)
    }

    @Test
    fun findMatchRangesHighlightsSubstringExtensionAndCompactSubsequence() {
        // Direct multi-token substring + dot extension
        val r1 = SessionFilesLogic.findMatchRanges("session_files_hub_arch.md", "hub .md")
        assertEquals(2, r1.size)
        assertEquals("hub", "session_files_hub_arch.md".substring(r1[0]))
        assertEquals(".md", "session_files_hub_arch.md".substring(r1[1]))

        // Dotless extension match highlights "md" inside ".md"
        val r2 = SessionFilesLogic.findMatchRanges("release_notes.md", "md")
        assertEquals(1, r2.size)
        assertEquals("md", "release_notes.md".substring(r2[0]))

        // Compact fuzzy subsequence ("vbi" in "voice_barge_in.md")
        val r3 = SessionFilesLogic.findMatchRanges("voice_barge_in.md", "vbi")
        assertTrue("Expected fuzzy highlight ranges for 'vbi'", r3.isNotEmpty())

        // Blank query returns empty
        assertTrue(SessionFilesLogic.findMatchRanges("any.kt", "   ").isEmpty())
    }

    @Test
    fun resolveHistoryWindowBannerOnlyVisibleForAroundSeqWithMoreNewer() {
        val visible = SessionFilesLogic.resolveHistoryWindowBanner(
            windowMode = "around_seq",
            anchorSeq = 128,
            hasMoreNewer = true
        )
        assertTrue(visible.visible)
        assertEquals(128, visible.anchorSeq)
        assertEquals("正在查看历史消息 · #128", visible.label)

        // At newest tail even in around_seq -> hidden
        val atTail = SessionFilesLogic.resolveHistoryWindowBanner(
            windowMode = "around_seq",
            anchorSeq = 500,
            hasMoreNewer = false
        )
        assertFalse(atTail.visible)

        // Normal tail window -> hidden
        val normal = SessionFilesLogic.resolveHistoryWindowBanner(
            windowMode = "tail",
            anchorSeq = 0,
            hasMoreNewer = true
        )
        assertFalse(normal.visible)
    }

    @Test
    fun requestGenerationGuardRejectsStaleResponses() {
        val guard = SessionFilesLogic.RequestGenerationGuard()
        val g1 = guard.next()
        assertTrue(guard.isCurrent(g1))

        val g2 = guard.next()
        assertFalse(guard.isCurrent(g1))
        assertTrue(guard.isCurrent(g2))

        guard.invalidate()
        assertFalse(guard.isCurrent(g2))
    }

    @Test
    fun sourceBadgeMetaCoversAllSourceKindsAndRemovedFiles() {
        assertEquals("发送", SessionFilesLogic.sourceBadgeMeta(sampleItem(sourceKind = "user_upload")).label)
        assertEquals("生成", SessionFilesLogic.sourceBadgeMeta(sampleItem(sourceKind = "tool_write")).label)
        assertEquals("生成", SessionFilesLogic.sourceBadgeMeta(sampleItem(sourceKind = "tool_generated")).label)
        assertEquals("提及", SessionFilesLogic.sourceBadgeMeta(sampleItem(sourceKind = "tool_read")).label)
        assertEquals("提及", SessionFilesLogic.sourceBadgeMeta(sampleItem(sourceKind = "message_ref")).label)
        assertEquals(
            "仅消息记录",
            SessionFilesLogic.sourceBadgeMeta(sampleItem(sourceKind = "astudio_attachment", downloadable = false)).label
        )
        assertEquals(
            "原文件已移除",
            SessionFilesLogic.sourceBadgeMeta(sampleItem(exists = false, downloadable = false)).label
        )
    }

    @Test
    fun markdownDetectionAndFileSizeFormatting() {
        assertTrue(SessionFilesLogic.isMarkdownFile(sampleItem(ext = ".md", name = "README.md")))
        assertTrue(SessionFilesLogic.isMarkdownFile(sampleItem(ext = ".mdx", name = "guide.mdx")))
        assertTrue(SessionFilesLogic.isMarkdownFile(sampleItem(ext = "", name = "NOTES.MARKDOWN")))
        assertFalse(SessionFilesLogic.isMarkdownFile(sampleItem(ext = ".kt", name = "Main.kt")))

        assertEquals("", SessionFilesLogic.formatFileSize(0L))
        assertEquals("512 B", SessionFilesLogic.formatFileSize(512L))
        assertEquals("18.0 KB", SessionFilesLogic.formatFileSize(18_432L))
        assertEquals("2.5 MB", SessionFilesLogic.formatFileSize(2_621_440L))
    }

    @Test
    fun parseIsoNanoAndFormatShortTime() {
        val tsNano = SessionFilesLogic.parseIsoTimestampMillis("2027-01-10T11:55:12.123456789+08:00")
        assertNotNull(tsNano)
        val nowMs = SessionFilesLogic.parseIsoTimestampMillis("2027-01-10T15:00:00+08:00")!!

        val todayItem = sampleItem(latestAt = "2027-01-10T11:55:12.123456789+08:00")
        assertEquals("11:55", SessionFilesLogic.formatShortTime(todayItem, nowMs, utc8))

        val sameYear = sampleItem(latestAt = "2027-01-03T09:10:00+08:00")
        assertEquals("01-03", SessionFilesLogic.formatShortTime(sameYear, nowMs, utc8))

        val prevYear = sampleItem(latestAt = "2026-11-28T09:10:00+08:00")
        assertEquals("2026-11-28", SessionFilesLogic.formatShortTime(prevYear, nowMs, utc8))
    }

    @Test
    fun mergePaginatedFilesFallsBackToPathKeyWhenIdBlank() {
        val a = sampleItem(id = "", path = "/workspace/demo/a.go", name = "a.go", latestSeq = 10)
        val b = sampleItem(id = "", path = "/WORKSPACE/DEMO/a.go", name = "a.go", latestSeq = 25)
        val merged = SessionFilesLogic.mergePaginatedFiles(listOf(a), listOf(b), reset = false)
        assertEquals(1, merged.size)
        assertEquals(25, merged[0].latestSeq)
    }

    @Test
    fun orderedCategoriesMatchesContract() {
        assertEquals(
            listOf("all", "image", "doc", "code", "other"),
            SessionFilesLogic.ORDERED_CATEGORIES.map { it.first }
        )
    }

    @Test
    fun middleTruncateTinyBudgetAndLongExtensionBoundary() {
        val tiny = SessionFilesLogic.middleTruncateFilename("architecture_design.markdown", maxChars = 12)
        assertTrue("Expected <= 12 chars, got ${tiny.length}: $tiny", tiny.length <= 12)
        assertTrue("Expected .markdown preserved: $tiny", tiny.endsWith(".markdown"))
        assertTrue(tiny.contains("…"))

        val minFloor = SessionFilesLogic.middleTruncateFilename("abcdefghijkl.kt", maxChars = 4) // clamped to 8
        assertTrue(minFloor.length <= 8)
        assertTrue(minFloor.endsWith(".kt"))
    }

    @Test
    fun findMatchRangesCapsFiveTokensAndHandlesMixedCase() {
        val r = SessionFilesLogic.findMatchRanges("SessionFilesHub_Arch.MD", "SESSION files HUB arch .md extra6")
        assertTrue("Expected mixed-case matches within first 5 tokens", r.isNotEmpty())
        val covered = r.sumOf { it.last - it.first + 1 }
        assertTrue("Expected substantial match coverage, got $covered", covered >= 16)
    }

    @Test
    fun agyJsonParserParsesSessionFilesResponseAndNormalizesFields() {
        val raw = """
            {
              "ok": true,
              "conversation_id": "conv-demo-01",
              "bound_pid": 43210,
              "category": "DOC",
              "query": ".md",
              "counts": { "all": 5, "image": 1, "doc": 2, "code": 1, "other": 1 },
              "total": 2,
              "offset": 0,
              "limit": 30,
              "has_more": true,
              "items": [
                {
                  "id": "sf_doc_1",
                  "path": "/workspace/demo/docs/design_spec.md",
                  "display_path": "docs/design_spec.md",
                  "name": "",
                  "ext": ".MD",
                  "category": "DOC",
                  "mime_type": "text/markdown",
                  "size_bytes": 4096,
                  "mtime_ms": 1798800000000,
                  "exists": true,
                  "downloadable": true,
                  "previewable": true,
                  "source_kind": "tool_write",
                  "tool_name": "write_file",
                  "latest_seq": 88,
                  "latest_msg_id": "msg-88",
                  "latest_role": "assistant",
                  "latest_at": "2027-01-01T12:00:00+08:00",
                  "occurrence_count": 3,
                  "recent_seqs": [88, 52, 0, -1, 14]
                },
                {
                  "id": "sf_weird_cat",
                  "path": "/workspace/demo/assets/icon.svg",
                  "ext": ".svg",
                  "category": "unknown_bucket",
                  "exists": false,
                  "downloadable": false,
                  "previewable": false,
                  "latest_seq": 0
                }
              ]
            }
        """.trimIndent()

        val parsed = AgyJsonParser.parseSessionFilesResponse(raw)
        assertTrue(parsed.ok)
        assertEquals("conv-demo-01", parsed.conversationId)
        assertEquals(43210L, parsed.boundPid)
        assertEquals("doc", parsed.category)
        assertEquals(".md", parsed.query)
        assertEquals(5, parsed.counts.all)
        assertEquals(1, parsed.counts.image)
        assertEquals(2, parsed.counts.doc)
        assertEquals(1, parsed.counts.code)
        assertEquals(1, parsed.counts.other)
        assertEquals(2, parsed.total)
        assertTrue(parsed.hasMore)
        assertEquals(2, parsed.items.size)

        val first = parsed.items[0]
        assertEquals("sf_doc_1", first.id)
        assertEquals("design_spec.md", first.name)
        assertEquals(".md", first.ext)
        assertEquals("doc", first.category)
        assertEquals(4096L, first.sizeBytes)
        assertEquals(88, first.latestSeq)
        assertEquals(3, first.occurrenceCount)
        assertEquals(listOf(88, 52, 14), first.recentSeqs)

        val second = parsed.items[1]
        assertEquals("icon.svg", second.name)
        assertEquals("other", second.category)
        assertFalse(second.exists)
        assertFalse(second.downloadable)
        assertEquals(0, second.latestSeq)
    }

    @Test
    fun agyJsonParserParsesAroundSeqAndLegacyWindowMetadata() {
        val aroundRaw = """
            {
              "type": "snapshot",
              "window_mode": "around_seq",
              "anchor_seq": 245,
              "has_more": true,
              "has_more_older": true,
              "has_more_newer": true
            }
        """.trimIndent()
        val around = AgyJsonParser.parseChatWindowMetaFromJson(aroundRaw)
        assertEquals("around_seq", around.windowMode)
        assertEquals(245, around.anchorSeq)
        assertTrue(around.hasMoreOlder)
        assertTrue(around.hasMoreNewer)

        // Legacy payload omits has_more_older/window_mode/anchor_seq -> falls back to has_more
        val legacyRaw = """{"type":"snapshot","has_more":true}"""
        val legacy = AgyJsonParser.parseChatWindowMetaFromJson(legacyRaw)
        assertEquals("", legacy.windowMode)
        assertEquals(0, legacy.anchorSeq)
        assertTrue(legacy.hasMoreOlder)
        assertFalse(legacy.hasMoreNewer)
    }

    @Test
    fun isLegacySessionFilesNotFoundDistinguishesLegacyFromBusiness404() {
        assertTrue(AgyApiClient.isLegacySessionFilesNotFound(501, "application/json", """{"ok":false}"""))
        assertTrue(AgyApiClient.isLegacySessionFilesNotFound(404, "text/plain; charset=utf-8", "404 page not found\n"))
        assertTrue(AgyApiClient.isLegacySessionFilesNotFound(404, "text/html", "<html>404</html>"))
        assertTrue(AgyApiClient.isLegacySessionFilesNotFound(404, null, ""))
        assertFalse(
            AgyApiClient.isLegacySessionFilesNotFound(
                404,
                "application/json; charset=utf-8",
                """{"ok":false,"error":"transcript not found"}"""
            )
        )
        assertFalse(AgyApiClient.isLegacySessionFilesNotFound(500, "text/plain", "internal error"))
        assertFalse(AgyApiClient.isLegacySessionFilesNotFound(200, "application/json", """{"ok":true}"""))
    }
}
