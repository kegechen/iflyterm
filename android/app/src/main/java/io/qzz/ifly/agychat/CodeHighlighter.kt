package io.qzz.ifly.agychat

import android.graphics.Color
import android.text.Spannable
import android.text.SpannableStringBuilder
import android.text.style.ForegroundColorSpan
import java.util.Locale

/**
 * Lightweight GitHub-Dark syntax highlighter for common source code, config, markup, and logs.
 * Keeps highlighting fast on mobile devices with zero heavy third-party dependencies.
 */
object CodeHighlighter {
    private data class Palette(
        val comment: Int,
        val string: Int,
        val keyword: Int,
        val type: Int,
        val number: Int,
        val key: Int,
        val lineNum: Int,
        val logErr: Int,
        val logWarn: Int
    )

    private val DARK_PALETTE = Palette(
        comment = 0xFF8B949E.toInt(),
        string = 0xFFA5D6FF.toInt(),
        keyword = 0xFFFF7B72.toInt(),
        type = 0xFFFFA657.toInt(),
        number = 0xFF79C0FF.toInt(),
        key = 0xFF7EE787.toInt(),
        lineNum = 0xFF526074.toInt(),
        logErr = 0xFFF85149.toInt(),
        logWarn = 0xFFD29922.toInt()
    )

    private val LIGHT_PALETTE = Palette(
        comment = 0xFF6E7781.toInt(),
        string = 0xFF0A3069.toInt(),
        keyword = 0xFFCF222E.toInt(),
        type = 0xFF953800.toInt(),
        number = 0xFF0550AE.toInt(),
        key = 0xFF116329.toInt(),
        lineNum = 0xFF8C959F.toInt(),
        logErr = 0xFFCF222E.toInt(),
        logWarn = 0xFF9A6700.toInt()
    )

    private val textExts = setOf(
        "md", "markdown", "txt", "log", "csv", "tsv",
        "kt", "kts", "java", "go", "py", "js", "jsx", "ts", "tsx", "mjs", "cjs",
        "c", "h", "cc", "cpp", "cxx", "hpp", "cs", "rs", "dart", "swift", "rb", "php",
        "ps1", "psm1", "sh", "bash", "zsh", "bat", "cmd",
        "json", "jsonl", "xml", "html", "htm", "css", "scss", "less",
        "yaml", "yml", "toml", "ini", "conf", "cfg", "properties", "env", "gradle", "sql", "dockerfile"
    )

    private val imageExts = setOf("png", "jpg", "jpeg", "webp", "gif", "bmp", "heic", "heif", "avif")
    private val audioExts = setOf("mp3", "wav", "m4a", "aac", "ogg", "opus", "flac")
    private val videoExts = setOf("mp4", "mov", "webm", "mkv", "3gp", "m4v")
    private val pdfExts = setOf("pdf")

    fun isPreviewableText(fileName: String): Boolean {
        val ext = extOf(fileName)
        if (ext in textExts) return true
        val lower = fileName.lowercase(Locale.ROOT)
        return lower in setOf("makefile", "dockerfile", "caddyfile", "readme", "license", ".gitignore")
    }

    fun isMarkdown(fileName: String): Boolean {
        val ext = extOf(fileName)
        return ext == "md" || ext == "markdown"
    }

    fun isImage(fileName: String): Boolean = extOf(fileName) in imageExts

    fun isAudio(fileName: String): Boolean = extOf(fileName) in audioExts

    fun isVideo(fileName: String): Boolean = extOf(fileName) in videoExts

    fun isPdf(fileName: String): Boolean = extOf(fileName) in pdfExts

    fun isInAppPreviewable(fileName: String): Boolean =
        isPreviewableText(fileName) || isImage(fileName) || isAudio(fileName) || isVideo(fileName) || isPdf(fileName)

    fun extOf(fileName: String): String {
        val clean = fileName.substringBefore('#').trim()
        val dot = clean.lastIndexOf('.')
        if (dot < 0 || dot == clean.lastIndex) return ""
        return clean.substring(dot + 1).lowercase(Locale.ROOT)
    }

    fun highlightWithLineNumbers(raw: String, fileName: String, isNight: Boolean = true): CharSequence {
        val pal = if (isNight) DARK_PALETTE else LIGHT_PALETTE
        val normalized = raw.replace("\r\n", "\n")
        val lines = normalized.split('\n')
        val digits = lines.size.toString().length.coerceAtLeast(2)
        val ext = extOf(fileName)

        val sb = SpannableStringBuilder()
        // For very large files (>180KB), keep line numbers & fast basic highlight to avoid UI lag.
        val enableFullRegex = normalized.length <= 180_000

        for (i in lines.indices) {
            val numStr = String.format(Locale.US, "%${digits}d  ", i + 1)
            val numStart = sb.length
            sb.append(numStr)
            sb.setSpan(
                ForegroundColorSpan(pal.lineNum),
                numStart,
                sb.length,
                Spannable.SPAN_EXCLUSIVE_EXCLUSIVE
            )

            val lineStart = sb.length
            val line = lines[i]
            sb.append(line)
            if (enableFullRegex && line.isNotEmpty()) {
                applyLineHighlight(sb, lineStart, line, ext, pal)
            }
            if (i < lines.lastIndex) {
                sb.append('\n')
            }
        }
        return sb
    }

    /**
     * Lightweight syntax highlighter for short inline code previews (no line numbers).
     */
    fun highlightSnippet(raw: String, langHint: String, isNight: Boolean = true): CharSequence {
        if (raw.isEmpty()) return raw
        val pal = if (isNight) DARK_PALETTE else LIGHT_PALETTE
        val ext = when (langHint.trim().lowercase(Locale.ROOT)) {
            "kotlin", "kt" -> "kt"
            "javascript", "js" -> "js"
            "typescript", "ts" -> "ts"
            "python", "py" -> "py"
            "golang", "go" -> "go"
            "rust", "rs" -> "rs"
            "bash", "sh", "zsh", "shell" -> "sh"
            "powershell", "pwsh", "ps1" -> "ps1"
            "yaml", "yml" -> "yml"
            "json", "jsonc" -> "json"
            "xml", "html" -> "xml"
            "c++", "cpp" -> "cpp"
            "c#", "cs", "csharp" -> "cs"
            else -> langHint.trim().lowercase(Locale.ROOT)
        }
        val normalized = raw.replace("\r\n", "\n")
        val lines = normalized.split('\n')
        val sb = SpannableStringBuilder()
        for (i in lines.indices) {
            val lineStart = sb.length
            val line = lines[i]
            sb.append(line)
            if (line.isNotEmpty()) {
                applyLineHighlight(sb, lineStart, line, ext, pal)
            }
            if (i < lines.lastIndex) {
                sb.append('\n')
            }
        }
        return sb
    }

    private fun applyLineHighlight(sb: SpannableStringBuilder, offset: Int, line: String, ext: String, pal: Palette) {
        when (ext) {
            "json", "jsonl" -> highlightJsonLine(sb, offset, line, pal)
            "xml", "html", "htm" -> highlightXmlLine(sb, offset, line, pal)
            "yaml", "yml", "toml", "ini", "conf", "properties" -> highlightConfigLine(sb, offset, line, pal)
            "log" -> highlightLogLine(sb, offset, line, pal)
            else -> highlightCodeLine(sb, offset, line, ext, pal)
        }
    }

    private val jsonKeyRe = Regex(""""([^"\\]|\\.)*"(?=\s*:)""")
    private val strRe = Regex(""""([^"\\]|\\.)*"|'([^'\\]|\\.)*'""")
    private val numRe = Regex("""\b\d+(\.\d+)?([eE][+-]?\d+)?\b""")
    private val boolNullRe = Regex("""\b(true|false|null|nil|None|True|False)\b""")

    private fun highlightJsonLine(sb: SpannableStringBuilder, offset: Int, line: String, pal: Palette) {
        colorMatches(sb, offset, line, strRe, pal.string)
        colorMatches(sb, offset, line, jsonKeyRe, pal.key)
        colorMatches(sb, offset, line, numRe, pal.number)
        colorMatches(sb, offset, line, boolNullRe, pal.keyword)
    }

    private val xmlTagRe = Regex("""</?[\w:.-]+|/?\s*>""")
    private val xmlAttrRe = Regex("""\b[\w:.-]+(?=\s*=)""")
    private val xmlCommentRe = Regex("""<!--.*?-->""")

    private fun highlightXmlLine(sb: SpannableStringBuilder, offset: Int, line: String, pal: Palette) {
        colorMatches(sb, offset, line, xmlAttrRe, pal.type)
        colorMatches(sb, offset, line, strRe, pal.string)
        colorMatches(sb, offset, line, xmlTagRe, pal.key)
        colorMatches(sb, offset, line, xmlCommentRe, pal.comment)
    }

    private val cfgKeyRe = Regex("""^\s*([A-Za-z0-9_.-]+)\s*[:=]""")
    private val hashCommentRe = Regex("""#.*$""")

    private fun highlightConfigLine(sb: SpannableStringBuilder, offset: Int, line: String, pal: Palette) {
        colorMatches(sb, offset, line, strRe, pal.string)
        colorMatches(sb, offset, line, numRe, pal.number)
        colorMatches(sb, offset, line, boolNullRe, pal.keyword)
        cfgKeyRe.find(line)?.groups?.get(1)?.let { g ->
            sb.setSpan(
                ForegroundColorSpan(pal.key),
                offset + g.range.first,
                offset + g.range.last + 1,
                Spannable.SPAN_EXCLUSIVE_EXCLUSIVE
            )
        }
        colorMatches(sb, offset, line, hashCommentRe, pal.comment)
    }

    private fun highlightLogLine(sb: SpannableStringBuilder, offset: Int, line: String, pal: Palette) {
        val upper = line.uppercase(Locale.ROOT)
        when {
            upper.contains("ERROR") || upper.contains("FATAL") || upper.contains("EXCEPTION") -> {
                sb.setSpan(
                    ForegroundColorSpan(pal.logErr),
                    offset,
                    offset + line.length,
                    Spannable.SPAN_EXCLUSIVE_EXCLUSIVE
                )
            }
            upper.contains("WARN") -> {
                sb.setSpan(
                    ForegroundColorSpan(pal.logWarn),
                    offset,
                    offset + line.length,
                    Spannable.SPAN_EXCLUSIVE_EXCLUSIVE
                )
            }
            else -> {
                colorMatches(sb, offset, line, numRe, pal.number)
            }
        }
    }

    private val commonKeywordRe = Regex(
        """\b(package|import|func|return|if|else|for|range|switch|case|default|break|continue|defer|go|select|struct|interface|type|var|const|map|chan|fun|val|class|object|data|sealed|override|private|public|protected|internal|companion|suspend|when|try|catch|finally|throw|new|void|static|final|enum|async|await|export|from|function|let|def|elif|with|as|pass|yield|lambda|param|foreach|while|do|in|is|not|and|or|true|false|null|nil|this|super)\b"""
    )
    private val typeNameRe = Regex("""\b[A-Z][A-Za-z0-9_]{2,}\b""")
    private val slashCommentRe = Regex("""//.*$""")
    private val hashLangs = setOf("py", "sh", "bash", "zsh", "ps1", "psm1", "rb", "makefile", "dockerfile")

    private fun highlightCodeLine(sb: SpannableStringBuilder, offset: Int, line: String, ext: String, pal: Palette) {
        colorMatches(sb, offset, line, typeNameRe, pal.type)
        colorMatches(sb, offset, line, numRe, pal.number)
        colorMatches(sb, offset, line, commonKeywordRe, pal.keyword)
        colorMatches(sb, offset, line, strRe, pal.string)
        if (ext in hashLangs) {
            colorMatches(sb, offset, line, hashCommentRe, pal.comment)
        } else {
            colorMatches(sb, offset, line, slashCommentRe, pal.comment)
        }
    }

    private fun colorMatches(
        sb: SpannableStringBuilder,
        offset: Int,
        line: String,
        re: Regex,
        color: Int
    ) {
        for (m in re.findAll(line)) {
            sb.setSpan(
                ForegroundColorSpan(color),
                offset + m.range.first,
                offset + m.range.last + 1,
                Spannable.SPAN_EXCLUSIVE_EXCLUSIVE
            )
        }
    }
}
