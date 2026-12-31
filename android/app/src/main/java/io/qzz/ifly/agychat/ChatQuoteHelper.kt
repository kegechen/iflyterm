package io.qzz.ifly.agychat

/**
 * Pending message quote attached to a chat session composer.
 *
 * Cross-platform wire protocol (aligned 100% with Web `markdown.js`):
 * ```
 * [引用消息 #<seq> | <角色>]
 * > 摘要第一行
 * > 第二行…
 * [/引用消息]
 *
 * 用户新问题
 * ```
 */
data class PendingQuote(
    val seq: Long,
    val role: String, // "assistant" | "user" (or raw display label fallback)
    val excerpt: String,
    val isSelection: Boolean = false
)

/**
 * Read-only local path / directory reference emitted by PC Web (`[本地路径: ...]` / `[本地目录: ...]`).
 */
data class LocalPathRef(
    val path: String,
    val isDir: Boolean
)

/**
 * Result of parsing wire-protocol prefix headers from a user message.
 */
data class ParsedUserMessage(
    val quote: PendingQuote?,
    val localPaths: List<LocalPathRef>,
    val remainingText: String,
    val isVoice: Boolean = false
)

/**
 * Combined parse result including image paths extracted via [ChatImageHelper].
 */
data class ParsedUserMessageFull(
    val quote: PendingQuote?,
    val imagePaths: List<String>,
    val localPaths: List<LocalPathRef>,
    val bodyText: String,
    val remainingWithoutQuote: String,
    val isVoice: Boolean = false
)

/**
 * Pure Kotlin helper for cross-platform chat quote formatting, excerpt sanitization,
 * and user-message wire-protocol prefix parsing (`[引用消息]`, `[本地路径]`, `[本地目录]`).
 */
object ChatQuoteHelper {
    const val ROLE_ASSISTANT = "assistant"
    const val ROLE_USER = "user"
    const val LABEL_ASSISTANT = "AI 助手"
    const val LABEL_USER = "你"

    private const val MAX_EXCERPT_CHARS = 600
    private const val MAX_EXCERPT_LINES = 10
    private const val MAX_UNFOLDED_CODE_LINES = 6

    // Matches new ASCII separator "[引用消息 #12 | AI 助手]", legacy "[引用消息 #12 · AI 助手]",
    // ConPTY-mutated whitespace-only "[引用消息 #12  AI 助手]", "[引用消息  AI 助手]", and "[引用消息]".
    private val QUOTE_HEADER_RE = Regex(
        """^\[引用消息(?:[ \t]*#(\d+))?(?:(?:[ \t]*[·•|\-][ \t]*|[ \t]+)([^\s·•|\-\]][^\]]*?))?(?:[ \t]*[·•|\-])?[ \t]*\]$"""
    )
    private val QUOTE_FOOTER_RE = Regex("""^\[/引用消息\]\s*$""")
    private val QUOTE_LINE_PREFIX_RE = Regex("""^\s*>\s?""")

    private val ATTACHED_IMAGE_LINE_RE = Regex("""^\[附图路径:\s*(.+?)\]\s*$""")
    private val LOCAL_FILE_LINE_RE = Regex("""^\[本地路径:\s*(.+?)\]\s*$""")
    private val LOCAL_DIR_LINE_RE = Regex("""^\[本地目录:\s*(.+?)\]\s*$""")
    private val ALIAS_MAPPING_LINE_RE = Regex("""^[ \t]*\[iFlyTerm 别名映射:\s*[^\r\n\]]+\][ \t]*$""")
    private val TRAILING_ALIAS_MAPPING_FOOTER_RE = Regex("""(?:^|\n)[ \t]*\[iFlyTerm 别名映射:\s*[^\r\n\]]+\][ \t]*$""")

    /**
     * Strips trailing single-line `[iFlyTerm 别名映射: ...]` routing annotations appended at the end
     * of outgoing user messages (aligned 100% with Web `markdown.js`), preserving CRLF normalization
     * and leaving any middle-of-message prose untouched.
     */
    fun stripTrailingAliasMappingFooter(raw: String): String {
        if (raw.isEmpty() || !raw.contains("[iFlyTerm 别名映射:")) return raw
        var work = raw.replace("\r\n", "\n").replace("\r", "\n").trimEnd('\n')
        while (TRAILING_ALIAS_MAPPING_FOOTER_RE.containsMatchIn(work)) {
            work = TRAILING_ALIAS_MAPPING_FOOTER_RE.replace(work, "").trimEnd('\n')
        }
        return work
    }

    private val FENCE_OPEN_RE = Regex("""^[ \t]*(```+|~~~+)[ \t]*([^\s`~]*)[ \t]*$""")
    private val MD_DATA_IMAGE_RE = Regex(
        """!\[[^\]]*\]\(data:image/[A-Za-z0-9.+-]+;base64,[A-Za-z0-9+/=_-]+\)""",
        RegexOption.IGNORE_CASE
    )
    private val DATA_IMAGE_URI_RE = Regex(
        """data:image/[A-Za-z0-9.+-]+;base64,[A-Za-z0-9+/=_-]+""",
        RegexOption.IGNORE_CASE
    )
    private val MULTI_BLANK_LINES_RE = Regex("""\n{3,}""")

    fun normalizeRole(rawRole: String?): String {
        val trimmed = rawRole?.trim().orEmpty()
        return when {
            trimmed.equals(ROLE_USER, ignoreCase = true) || trimmed == LABEL_USER -> ROLE_USER
            trimmed.equals(ROLE_ASSISTANT, ignoreCase = true) ||
                trimmed == LABEL_ASSISTANT ||
                trimmed.equals("ai", ignoreCase = true) ||
                trimmed.isEmpty() -> ROLE_ASSISTANT
            else -> trimmed
        }
    }

    fun roleLabel(role: String?): String {
        return when (val norm = normalizeRole(role)) {
            ROLE_USER -> LABEL_USER
            ROLE_ASSISTANT -> LABEL_ASSISTANT
            else -> norm
        }
    }

    fun displayPathBaseName(rawPath: String): String {
        val cleaned = rawPath.trim().trimEnd('/', '\\')
        if (cleaned.isEmpty()) return rawPath.trim()
        val base = cleaned.substringAfterLast('\\').substringAfterLast('/')
        return base.ifBlank { cleaned }
    }

    /**
     * Produces a safe, concise excerpt for quoting:
     * - Strips nested `[引用消息]...[/引用消息]`, `[附图路径: ...]`, `[本地路径: ...]`, `[本地目录: ...]` headers
     * - Replaces embedded `data:image/...;base64,...` URIs with `[图片]`
     * - For whole-message quotes (`!isSelection`), folds fenced code blocks exceeding 6 lines
     * - Hard-caps at 10 lines / 600 chars with trailing `…`
     */
    fun sanitizeQuoteExcerpt(raw: String, isSelection: Boolean): String {
        val unified = raw.replace("\r\n", "\n").replace("\r", "\n")
        val stripped = stripNestedProtocolHeaders(unified)
        var text = stripped.text
        if (text.isBlank()) {
            text = stripped.fallbackSummary
        }
        if (text.isBlank()) return ""

        text = MD_DATA_IMAGE_RE.replace(text, "[图片]")
        text = DATA_IMAGE_URI_RE.replace(text, "[图片]")

        if (!isSelection) {
            text = foldLongCodeBlocks(text)
        }

        text = MULTI_BLANK_LINES_RE.replace(text.trim(), "\n\n")
        if (text.isEmpty()) return ""

        val lines = text.split('\n')
        var truncated = false
        var bounded = if (lines.size > MAX_EXCERPT_LINES) {
            truncated = true
            lines.take(MAX_EXCERPT_LINES).joinToString("\n")
        } else {
            text
        }

        if (bounded.length > MAX_EXCERPT_CHARS) {
            truncated = true
            var cut = MAX_EXCERPT_CHARS - 1
            if (cut > 0 && Character.isHighSurrogate(bounded[cut - 1])) {
                cut--
            }
            bounded = bounded.substring(0, cut.coerceAtLeast(0))
        }

        bounded = bounded.trimEnd()
        if (truncated && bounded.isNotEmpty() && !bounded.endsWith("…")) {
            bounded = "$bounded…"
        }
        return bounded
    }

    /**
     * Wraps [body] with the cross-platform `[引用消息 #seq | 角色]` prefix block when [quote] is non-null.
     * Uses pure ASCII `|` separator so Windows ConPTY / CLI paste layers preserve it verbatim.
     * Every line inside the quote block is prefixed with `> ` (or bare `>` for blank lines) to prevent marker escape.
     * Ordering: `[引用消息]...[/引用消息]` -> `[附图路径: ...]` -> `[本地路径/目录: ...]` -> blank line -> user body.
     */
    fun buildQuotedPrompt(quote: PendingQuote?, body: String): String {
        if (quote == null) return body
        val cleanExcerpt = sanitizeQuoteExcerpt(quote.excerpt, isSelection = quote.isSelection)
            .ifBlank { quote.excerpt.trim() }
        if (cleanExcerpt.isEmpty()) return body

        val label = roleLabel(quote.role)
        val header = if (quote.seq > 0L) {
            "[引用消息 #${quote.seq} | $label]"
        } else {
            "[引用消息 | $label]"
        }
        val quotedBody = cleanExcerpt.replace("\r\n", "\n").replace("\r", "\n")
            .split('\n')
            .joinToString("\n") { line ->
                if (line.isEmpty()) ">" else "> $line"
            }
        val quoteBlock = "$header\n$quotedBody\n[/引用消息]"

        val trimmedBody = body.trimStart('\r', '\n')
        if (trimmedBody.isBlank()) return quoteBlock

        val startsWithMetaHeader = trimmedBody.startsWith("[附图路径:") ||
            trimmedBody.startsWith("[本地路径:") ||
            trimmedBody.startsWith("[本地目录:")
        val sep = if (startsWithMetaHeader) "\n" else "\n\n"
        return "$quoteBlock$sep$trimmedBody"
    }

    private const val VOICE_DIRECTIVE_OPEN = "[语音模式指令]"
    private const val VOICE_DIRECTIVE_CLOSE = "[/语音模式指令]"

    /**
     * Strips a leading hidden `[语音模式指令]...[/语音模式指令]` protocol block (and legacy
     * unbracketed direct-main voice headers) so Android bubbles, quotes, queue rows, and edit
     * refills only expose the user's actual spoken words.
     */
    fun stripLeadingVoiceDirective(content: String): Pair<Boolean, String> {
        if (content.isEmpty()) return false to ""
        val normalized = content.replace("\r\n", "\n").replace("\r", "\n")
        val trimmed = normalized.trimStart(' ', '\t', '\n')
        if (trimmed.startsWith(VOICE_DIRECTIVE_OPEN)) {
            val rest = trimmed.substring(VOICE_DIRECTIVE_OPEN.length)
            val endIdx = rest.indexOf(VOICE_DIRECTIVE_CLOSE)
            if (endIdx >= 0) {
                val after = rest.substring(endIdx + VOICE_DIRECTIVE_CLOSE.length).trimStart(' ', '\t', '\n')
                return true to after
            }
        }
        if (trimmed.startsWith("[语音通话・需求整理模式续接：") || trimmed.startsWith("[语音通话需求整理模式续接：")) {
            val closeIdx = trimmed.indexOf(']')
            if (closeIdx >= 0) {
                return true to trimmed.substring(closeIdx + 1).trimStart(' ', '\t', '\n')
            }
        }
        if (trimmed.startsWith("[语音通话・需求整理模式 |") || trimmed.startsWith("[语音通话需求整理模式 |")) {
            val marker = "\n用户语音："
            val markerIdx = trimmed.indexOf(marker)
            if (markerIdx >= 0) {
                return true to trimmed.substring(markerIdx + marker.length).trimStart(' ', '\t', '\n')
            }
        }
        if (trimmed.startsWith("[语音通话模式进行中：")) {
            val closeIdx = trimmed.indexOf(']')
            if (closeIdx >= 0) {
                return true to trimmed.substring(closeIdx + 1).trimStart(' ', '\t', '\n')
            }
        }
        return false to normalized
    }

    /**
     * Strips ONLY the leading `[引用消息]...[/引用消息]` block (and hidden voice directive block)
     * while preserving all `[附图路径: ...]`, `[本地路径: ...]`, `[本地目录: ...]` headers and user body text verbatim for re-editing.
     */
    fun extractLeadingQuoteForEdit(content: String): Pair<PendingQuote?, String> {
        if (content.isEmpty()) {
            return null to content
        }
        val (hadVoice, strippedVoice) = stripLeadingVoiceDirective(content)
        val base = if (hadVoice) strippedVoice else content
        if (!base.contains("[引用消息")) {
            return null to base
        }
        val normalized = base.replace("\r\n", "\n").replace("\r", "\n")
        val lines = normalized.split('\n')
        var idx = 0
        while (idx < lines.size && lines[idx].isBlank()) {
            idx++
        }
        val extracted = extractLeadingQuoteBlock(lines, idx) ?: return null to base
        var tailIdx = extracted.nextIndex
        while (tailIdx < lines.size && lines[tailIdx].isBlank()) {
            tailIdx++
        }
        val editable = if (tailIdx < lines.size) {
            lines.subList(tailIdx, lines.size).joinToString("\n").trimEnd()
        } else {
            ""
        }
        return extracted.quote to editable
    }

    private data class ExtractedQuoteBlock(
        val quote: PendingQuote?,
        val nextIndex: Int
    )

    private fun extractLeadingQuoteBlock(lines: List<String>, startIdx: Int): ExtractedQuoteBlock? {
        if (startIdx >= lines.size) return null
        val headerMatch = QUOTE_HEADER_RE.matchEntire(lines[startIdx].trim()) ?: return null
        var closeIdx = -1
        for (j in (startIdx + 1) until lines.size) {
            if (QUOTE_FOOTER_RE.matches(lines[j].trim())) {
                closeIdx = j
                break
            }
        }
        if (closeIdx <= startIdx) return null
        val seqVal = headerMatch.groupValues.getOrNull(1)
            ?.toLongOrNull()
            ?.takeIf { it in 1L..Int.MAX_VALUE.toLong() }
            ?: 0L
        val roleVal = normalizeRole(headerMatch.groupValues.getOrNull(2))
        val rawExcerptLines = lines.subList(startIdx + 1, closeIdx)
        val excerpt = rawExcerptLines.joinToString("\n") { line ->
            QUOTE_LINE_PREFIX_RE.replaceFirst(line, "")
        }.trim()
        val quote = if (excerpt.isNotEmpty()) {
            PendingQuote(
                seq = seqVal,
                role = roleVal,
                excerpt = excerpt,
                isSelection = false
            )
        } else {
            null
        }
        return ExtractedQuoteBlock(quote = quote, nextIndex = closeIdx + 1)
    }

    /**
     * Parses `[引用消息]...[/引用消息]` and `[本地路径/目录: ...]` prefix headers from a user message.
     * Preserves `[附图路径: ...]` lines in [ParsedUserMessage.remainingText] so [ChatImageHelper.extractUserImageRefs]
     * continues to work without conflict.
     */
    fun parseUserMessagePrefix(content: String): ParsedUserMessage {
        if (content.isEmpty()) {
            return ParsedUserMessage(null, emptyList(), "", isVoice = false)
        }
        val (isVoice, afterVoice) = stripLeadingVoiceDirective(content)
        if (!isVoice && !afterVoice.contains("[引用消息") && !afterVoice.contains("[本地路径:") && !afterVoice.contains("[本地目录:")) {
            return ParsedUserMessage(null, emptyList(), content, isVoice = false)
        }

        val lines = afterVoice.split('\n')
        var idx = 0

        // Skip leading blank lines.
        while (idx < lines.size && lines[idx].isBlank()) {
            idx++
        }

        var parsedQuote: PendingQuote? = null
        val extracted = extractLeadingQuoteBlock(lines, idx)
        if (extracted != null) {
            parsedQuote = extracted.quote
            idx = extracted.nextIndex
        }

        // Scan meta header block: `[本地路径: ...]`, `[本地目录: ...]`, and interleaved `[附图路径: ...]`.
        val localPaths = mutableListOf<LocalPathRef>()
        val preservedImageLines = mutableListOf<String>()
        while (idx < lines.size) {
            val trimmed = lines[idx].trim()
            if (trimmed.isEmpty()) {
                idx++
                continue
            }
            val fileMatch = LOCAL_FILE_LINE_RE.matchEntire(trimmed)
            if (fileMatch != null) {
                val p = fileMatch.groupValues[1].trim()
                if (p.isNotEmpty()) localPaths.add(LocalPathRef(path = p, isDir = false))
                idx++
                continue
            }
            val dirMatch = LOCAL_DIR_LINE_RE.matchEntire(trimmed)
            if (dirMatch != null) {
                val p = dirMatch.groupValues[1].trim()
                if (p.isNotEmpty()) localPaths.add(LocalPathRef(path = p, isDir = true))
                idx++
                continue
            }
            if (ATTACHED_IMAGE_LINE_RE.matches(trimmed)) {
                preservedImageLines.add(lines[idx])
                idx++
                continue
            }
            break
        }

        if (!isVoice && parsedQuote == null && localPaths.isEmpty()) {
            return ParsedUserMessage(null, emptyList(), content, isVoice = false)
        }

        val tailText = if (idx < lines.size) {
            lines.subList(idx, lines.size).joinToString("\n").trim()
        } else {
            ""
        }

        val remaining = buildString {
            if (preservedImageLines.isNotEmpty()) {
                append(preservedImageLines.joinToString("\n"))
                if (tailText.isNotEmpty()) append('\n')
            }
            append(tailText)
        }

        return ParsedUserMessage(
            quote = parsedQuote,
            localPaths = localPaths,
            remainingText = remaining,
            isVoice = isVoice
        )
    }

    /**
     * Convenience extractor combining [parseUserMessagePrefix] and [ChatImageHelper.extractUserImageRefs].
     */
    fun extractAll(content: String): ParsedUserMessageFull {
        val prefix = parseUserMessagePrefix(content)
        val (imagePaths, rawBodyText) = ChatImageHelper.extractUserImageRefs(prefix.remainingText)
        val cleanBodyText = stripTrailingAliasMappingFooter(rawBodyText)
        return ParsedUserMessageFull(
            quote = prefix.quote,
            imagePaths = imagePaths,
            localPaths = prefix.localPaths,
            bodyText = cleanBodyText,
            remainingWithoutQuote = stripTrailingAliasMappingFooter(prefix.remainingText),
            isVoice = prefix.isVoice
        )
    }

    /**
     * Compact 1~2 line display preview for quote bars and queue rows.
     */
    fun formatPreviewSnippet(excerpt: String): String {
        return excerpt.replace("\r\n", "\n")
            .replace("\r", "\n")
            .split('\n')
            .map { it.trim() }
            .filter { it.isNotEmpty() }
            .joinToString(" · ")
    }

    private data class StrippedHeaders(
        val text: String,
        val fallbackSummary: String
    )

    private fun stripNestedProtocolHeaders(unified: String): StrippedHeaders {
        val (_, withoutVoice) = stripLeadingVoiceDirective(unified)
        val lines = withoutVoice.split('\n')
        val kept = mutableListOf<String>()
        val fallbackHints = mutableListOf<String>()
        var i = 0
        while (i < lines.size) {
            val trimmed = lines[i].trim()
            if (QUOTE_HEADER_RE.matches(trimmed)) {
                var closeIdx = -1
                for (j in (i + 1) until lines.size) {
                    if (QUOTE_FOOTER_RE.matches(lines[j].trim())) {
                        closeIdx = j
                        break
                    }
                }
                if (closeIdx > i) {
                    i = closeIdx + 1
                    continue
                }
            }
            val imgMatch = ATTACHED_IMAGE_LINE_RE.matchEntire(trimmed)
            if (imgMatch != null) {
                val p = imgMatch.groupValues[1].trim()
                if (p.isNotEmpty()) fallbackHints.add("[图片] ${displayPathBaseName(p)}")
                i++
                continue
            }
            val fileMatch = LOCAL_FILE_LINE_RE.matchEntire(trimmed)
            if (fileMatch != null) {
                val p = fileMatch.groupValues[1].trim()
                if (p.isNotEmpty()) fallbackHints.add("[文件] ${displayPathBaseName(p)}")
                i++
                continue
            }
            val dirMatch = LOCAL_DIR_LINE_RE.matchEntire(trimmed)
            if (dirMatch != null) {
                val p = dirMatch.groupValues[1].trim()
                if (p.isNotEmpty()) fallbackHints.add("[目录] ${displayPathBaseName(p)}")
                i++
                continue
            }
            if (ALIAS_MAPPING_LINE_RE.matches(lines[i])) {
                i++
                continue
            }
            kept.add(lines[i])
            i++
        }
        return StrippedHeaders(
            text = kept.joinToString("\n").trim(),
            fallbackSummary = fallbackHints.joinToString(" ")
        )
    }

    private fun foldLongCodeBlocks(text: String): String {
        val lines = text.split('\n')
        val out = mutableListOf<String>()
        var i = 0
        while (i < lines.size) {
            val openMatch = FENCE_OPEN_RE.matchEntire(lines[i])
            if (openMatch != null) {
                val fenceToken = openMatch.groupValues[1]
                val fenceChar = fenceToken[0]
                val fenceLen = fenceToken.length
                val lang = openMatch.groupValues[2].trim()
                val closeRe = Regex("""^[ \t]*${Regex.escape(fenceChar.toString())}{$fenceLen,}[ \t]*$""")

                val blockLines = mutableListOf<String>()
                var j = i + 1
                var closed = false
                while (j < lines.size) {
                    if (closeRe.matches(lines[j])) {
                        closed = true
                        j++
                        break
                    }
                    blockLines.add(lines[j])
                    j++
                }
                if (blockLines.size > MAX_UNFOLDED_CODE_LINES) {
                    val langPart = if (lang.isNotEmpty()) "$lang " else ""
                    out.add("```${langPart}...（代码已省略）```")
                } else {
                    out.add(lines[i])
                    out.addAll(blockLines)
                    if (closed) {
                        out.add(lines[j - 1])
                    }
                }
                i = j
                continue
            }
            out.add(lines[i])
            i++
        }
        return out.joinToString("\n")
    }
}
