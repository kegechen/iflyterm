package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.SessionFileItem
import java.text.SimpleDateFormat
import java.util.Calendar
import java.util.Date
import java.util.Locale
import java.util.TimeZone
import java.util.concurrent.atomic.AtomicLong

/**
 * Pure-JVM logic for Session Files Hub (time grouping, extension-preserving middle truncation,
 * paginated deduplication, match highlight ranges, source badges, around_seq banner resolution,
 * and monotonic request generation guarding). Zero Android framework dependencies.
 */
object SessionFilesLogic {

    const val PAGE_LIMIT = 30
    const val CATEGORY_ALL = "all"
    const val CATEGORY_IMAGE = "image"
    const val CATEGORY_DOC = "doc"
    const val CATEGORY_CODE = "code"
    const val CATEGORY_OTHER = "other"

    val ORDERED_CATEGORIES = listOf(
        CATEGORY_ALL to "全部",
        CATEGORY_IMAGE to "图片",
        CATEGORY_DOC to "文档",
        CATEGORY_CODE to "代码",
        CATEGORY_OTHER to "其他"
    )

    private val MARKDOWN_EXTS = setOf(".md", ".markdown", ".mdx")
    private const val DAY_MS = 24L * 60L * 60L * 1000L

    enum class FileTimeGroup(val label: String) {
        TODAY("今天"),
        LAST_7_DAYS("近 7 天"),
        EARLIER("更早")
    }

    sealed class SessionFileListRow {
        data class Header(val group: FileTimeGroup) : SessionFileListRow()
        data class FileRow(val item: SessionFileItem) : SessionFileListRow()
    }

    enum class SourceTone {
        UPLOAD_BLUE,
        GENERATED_TEAL,
        MENTION_SLATE,
        CLOUD_INDIGO,
        REMOVED_MUTED
    }

    data class SourceBadge(
        val label: String,
        val tone: SourceTone
    )

    data class HistoryWindowBannerState(
        val visible: Boolean,
        val anchorSeq: Int,
        val label: String
    )

    /**
     * Monotonic generation guard preventing stale debounced search or pagination responses from
     * overwriting newer tab/query/session results.
     */
    class RequestGenerationGuard {
        private val seq = AtomicLong(0L)

        fun next(): Long = seq.incrementAndGet()

        fun current(): Long = seq.get()

        fun isCurrent(gen: Long): Boolean = gen > 0L && seq.get() == gen

        fun invalidate() {
            seq.incrementAndGet()
        }
    }

    fun isMarkdownFile(item: SessionFileItem): Boolean {
        val ext = item.ext.trim().lowercase(Locale.ROOT)
        if (ext in MARKDOWN_EXTS) return true
        val lowerName = item.name.trim().lowercase(Locale.ROOT)
        return MARKDOWN_EXTS.any { lowerName.endsWith(it) }
    }

    /**
     * Preserves the full extension (e.g. `.md`, `.kt`, `.png`) by middle-truncating long stems
     * so users always see both the start of the filename and its exact type suffix.
     */
    fun middleTruncateFilename(rawName: String, maxChars: Int = 28): String {
        val name = rawName.trim()
        val limit = maxChars.coerceAtLeast(8)
        if (name.length <= limit) return name

        val lastDot = name.lastIndexOf('.')
        val hasExt = lastDot > 0 && lastDot < name.length - 1 && (name.length - lastDot) <= 12
        if (!hasExt) {
            val head = ((limit - 1) * 0.62f).toInt().coerceAtLeast(3)
            val tail = (limit - 1 - head).coerceAtLeast(2)
            return name.take(head) + "…" + name.takeLast(tail)
        }

        val ext = name.substring(lastDot) // includes leading '.'
        val stem = name.substring(0, lastDot)
        val availStem = limit - ext.length - 1 // 1 char for '…'
        if (availStem <= 2) {
            // Very long extension or tiny budget: keep start + ellipsis + ext
            val head = (limit - ext.length - 1).coerceAtLeast(1)
            return stem.take(head) + "…" + ext
        }
        val tailStem = (availStem / 3).coerceIn(2, 6)
        val headStem = (availStem - tailStem).coerceAtLeast(2)
        return stem.take(headStem) + "…" + stem.takeLast(tailStem) + ext
    }

    /**
     * Parses RFC3339/ISO-8601 timestamp (`2027-01-01T11:55:00+08:00` / `...Z`) to epoch millis on pure JVM.
     */
    fun parseIsoTimestampMillis(raw: String?): Long? {
        val s = raw?.trim().orEmpty()
        if (s.length < 19) return null
        val patterns = listOf(
            "yyyy-MM-dd'T'HH:mm:ss.SSSXXX",
            "yyyy-MM-dd'T'HH:mm:ssXXX",
            "yyyy-MM-dd'T'HH:mm:ss.SSS'Z'",
            "yyyy-MM-dd'T'HH:mm:ss'Z'"
        )
        // Normalize fractional seconds longer than 3 digits (Go RFC3339Nano) to 3 digits.
        val normalized = normalizeIsoFraction(s)
        for (p in patterns) {
            val parsed = runCatching {
                SimpleDateFormat(p, Locale.US).apply {
                    if (p.endsWith("'Z'")) timeZone = TimeZone.getTimeZone("UTC")
                }.parse(normalized)?.time
            }.getOrNull()
            if (parsed != null) return parsed
        }
        return null
    }

    private fun normalizeIsoFraction(s: String): String {
        val dot = s.indexOf('.')
        if (dot < 0) return s
        var end = dot + 1
        while (end < s.length && s[end].isDigit()) end++
        val fracLen = end - (dot + 1)
        if (fracLen <= 0) return s
        val frac3 = when {
            fracLen >= 3 -> s.substring(dot + 1, dot + 4)
            fracLen == 2 -> s.substring(dot + 1, end) + "0"
            else -> s.substring(dot + 1, end) + "00"
        }
        return s.substring(0, dot + 1) + frac3 + s.substring(end)
    }

    fun effectiveItemTimestampMs(item: SessionFileItem): Long {
        return parseIsoTimestampMillis(item.latestAt)
            ?: item.mtimeMs.takeIf { it > 0L }
            ?: 0L
    }

    fun classifyTimeGroup(
        item: SessionFileItem,
        nowMs: Long,
        timeZone: TimeZone = TimeZone.getDefault()
    ): FileTimeGroup {
        val ts = effectiveItemTimestampMs(item)
        if (ts <= 0L) return FileTimeGroup.EARLIER
        val cal = Calendar.getInstance(timeZone).apply {
            timeInMillis = nowMs
            set(Calendar.HOUR_OF_DAY, 0)
            set(Calendar.MINUTE, 0)
            set(Calendar.SECOND, 0)
            set(Calendar.MILLISECOND, 0)
        }
        val startOfToday = cal.timeInMillis
        val startOf7Days = startOfToday - 6L * DAY_MS
        return when {
            ts >= startOfToday -> FileTimeGroup.TODAY
            ts >= startOf7Days -> FileTimeGroup.LAST_7_DAYS
            else -> FileTimeGroup.EARLIER
        }
    }

    /**
     * Builds display rows for the list tab.
     * When `hasQuery == true`, time group headers are omitted so server relevance ordering stays intact.
     */
    fun buildGroupedDisplayRows(
        items: List<SessionFileItem>,
        hasQuery: Boolean,
        nowMs: Long,
        timeZone: TimeZone = TimeZone.getDefault()
    ): List<SessionFileListRow> {
        if (items.isEmpty()) return emptyList()
        if (hasQuery) {
            return items.map { SessionFileListRow.FileRow(it) }
        }
        val out = ArrayList<SessionFileListRow>(items.size + 3)
        var lastGroup: FileTimeGroup? = null
        for (item in items) {
            val g = classifyTimeGroup(item, nowMs, timeZone)
            if (g != lastGroup) {
                out.add(SessionFileListRow.Header(g))
                lastGroup = g
            }
            out.add(SessionFileListRow.FileRow(item))
        }
        return out
    }

    /**
     * Merges paginated results deduplicating by stable file key (`id` -> `path` -> `latestSeq:name`).
     */
    fun mergePaginatedFiles(
        existing: List<SessionFileItem>,
        incoming: List<SessionFileItem>,
        reset: Boolean
    ): List<SessionFileItem> {
        val base = if (reset) emptyList() else existing
        val out = ArrayList<SessionFileItem>(base.size + incoming.size)
        val indexByKey = HashMap<String, Int>(base.size + incoming.size)
        fun keyOf(item: SessionFileItem): String {
            return item.id.trim().ifEmpty {
                item.path.trim().lowercase(Locale.ROOT).ifEmpty {
                    "${item.latestSeq}:${item.name.trim().lowercase(Locale.ROOT)}"
                }
            }
        }
        for (item in base) {
            val k = keyOf(item)
            indexByKey[k] = out.size
            out.add(item)
        }
        for (item in incoming) {
            val k = keyOf(item)
            val prevIdx = indexByKey[k]
            if (prevIdx != null) {
                out[prevIdx] = item
            } else {
                indexByKey[k] = out.size
                out.add(item)
            }
        }
        return out
    }

    /**
     * Computes sorted, merged highlight intervals inside [text] for multi-token search [query]
     * (supports direct substring, dot-extension, bare extension token, and compact subsequence).
     */
    fun findMatchRanges(text: String, query: String): List<IntRange> {
        if (text.isEmpty() || query.isBlank()) return emptyList()
        val lowerText = text.lowercase(Locale.ROOT)
        val tokens = query.trim().lowercase(Locale.ROOT)
            .split(Regex("\\s+"))
            .filter { it.isNotEmpty() }
            .take(5)
        if (tokens.isEmpty()) return emptyList()

        val rawRanges = ArrayList<IntRange>()
        for (tok in tokens) {
            var idx = lowerText.indexOf(tok)
            if (idx >= 0) {
                while (idx >= 0) {
                    rawRanges.add(idx until (idx + tok.length))
                    idx = lowerText.indexOf(tok, idx + tok.length)
                }
                continue
            }
            // Dotless extension match (e.g. "md" matching ".md" at end of filename)
            if (!tok.startsWith(".")) {
                val dotTok = ".$tok"
                val dIdx = lowerText.lastIndexOf(dotTok)
                if (dIdx >= 0 && dIdx + dotTok.length == lowerText.length) {
                    rawRanges.add(dIdx until lowerText.length)
                    continue
                }
            }
            // Compact fuzzy subsequence match (mirrors backend span <= tok.length * 4)
            if (tok.length >= 2) {
                val sub = findCompactSubsequenceIndices(lowerText, tok)
                for (pos in sub) {
                    rawRanges.add(pos..pos)
                }
            }
        }
        if (rawRanges.isEmpty()) return emptyList()
        rawRanges.sortBy { it.first }
        val merged = ArrayList<IntRange>(rawRanges.size)
        var cur = rawRanges[0]
        for (i in 1 until rawRanges.size) {
            val next = rawRanges[i]
            if (next.first <= cur.last + 1) {
                cur = cur.first..maxOf(cur.last, next.last)
            } else {
                merged.add(cur)
                cur = next
            }
        }
        merged.add(cur)
        return merged
    }

    private fun findCompactSubsequenceIndices(lowerText: String, tok: String): List<Int> {
        val maxSpan = tok.length * 4
        var best: List<Int>? = null
        var bestSpan = Int.MAX_VALUE
        for (start in lowerText.indices) {
            if (lowerText[start] != tok[0]) continue
            val positions = ArrayList<Int>(tok.length)
            positions.add(start)
            var tIdx = 1
            var i = start + 1
            while (i < lowerText.length && tIdx < tok.length) {
                if (i - start > maxSpan) break
                if (lowerText[i] == tok[tIdx]) {
                    positions.add(i)
                    tIdx++
                }
                i++
            }
            if (tIdx == tok.length) {
                val span = positions.last() - positions.first()
                if (span <= maxSpan && span < bestSpan) {
                    bestSpan = span
                    best = positions
                }
            }
        }
        return best ?: emptyList()
    }

    fun sourceBadgeMeta(item: SessionFileItem): SourceBadge {
        if (!item.exists) {
            return SourceBadge("原文件已移除", SourceTone.REMOVED_MUTED)
        }
        if (item.sourceKind == "astudio_attachment" || !item.downloadable) {
            return SourceBadge("仅消息记录", SourceTone.CLOUD_INDIGO)
        }
        return when (item.sourceKind) {
            "user_upload" -> SourceBadge("发送", SourceTone.UPLOAD_BLUE)
            "tool_write", "tool_generated" -> SourceBadge("生成", SourceTone.GENERATED_TEAL)
            "tool_read", "message_ref" -> SourceBadge("提及", SourceTone.MENTION_SLATE)
            else -> SourceBadge("提及", SourceTone.MENTION_SLATE)
        }
    }

    fun formatFileSize(bytes: Long): String {
        if (bytes <= 0L) return ""
        val kb = 1024.0
        val mb = kb * 1024.0
        val gb = mb * 1024.0
        return when {
            bytes < 1024L -> "${bytes} B"
            bytes < 1024L * 1024L -> String.format(Locale.US, "%.1f KB", bytes / kb)
            bytes < 1024L * 1024L * 1024L -> String.format(Locale.US, "%.1f MB", bytes / mb)
            else -> String.format(Locale.US, "%.2f GB", bytes / gb)
        }
    }

    fun formatShortTime(
        item: SessionFileItem,
        nowMs: Long,
        timeZone: TimeZone = TimeZone.getDefault()
    ): String {
        val ts = effectiveItemTimestampMs(item)
        if (ts <= 0L) return ""
        val group = classifyTimeGroup(item, nowMs, timeZone)
        val pattern = when (group) {
            FileTimeGroup.TODAY -> "HH:mm"
            else -> {
                val nowCal = Calendar.getInstance(timeZone).apply { timeInMillis = nowMs }
                val itemCal = Calendar.getInstance(timeZone).apply { timeInMillis = ts }
                if (nowCal.get(Calendar.YEAR) == itemCal.get(Calendar.YEAR)) "MM-dd" else "yyyy-MM-dd"
            }
        }
        return SimpleDateFormat(pattern, Locale.US).apply { this.timeZone = timeZone }.format(Date(ts))
    }

    fun resolveHistoryWindowBanner(
        windowMode: String,
        anchorSeq: Int,
        hasMoreNewer: Boolean
    ): HistoryWindowBannerState {
        val visible = windowMode.trim().equals("around_seq", ignoreCase = true) && hasMoreNewer
        val label = if (anchorSeq > 0) "正在查看历史消息 · #$anchorSeq" else "正在查看历史消息"
        return HistoryWindowBannerState(visible = visible, anchorSeq = anchorSeq, label = label)
    }
}
