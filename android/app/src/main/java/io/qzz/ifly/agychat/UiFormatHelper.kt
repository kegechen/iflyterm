package io.qzz.ifly.agychat

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Typeface
import android.graphics.drawable.Drawable
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable
import android.text.Spannable
import android.text.SpannableString
import android.text.SpannableStringBuilder
import android.text.style.BackgroundColorSpan
import android.text.style.ForegroundColorSpan
import android.text.style.ImageSpan
import android.text.style.RelativeSizeSpan
import android.text.style.StyleSpan
import android.text.style.TypefaceSpan
import android.text.style.URLSpan
import android.view.View
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.core.graphics.ColorUtils
import io.qzz.ifly.agychat.data.AgyTabSummary
import io.qzz.ifly.agychat.data.AgyTaskSummary
import io.qzz.ifly.agychat.data.AgyTimerSummary
import io.qzz.ifly.agychat.data.SessionRoleSummary
import io.qzz.ifly.agychat.data.SessionTeamInfo
import java.text.SimpleDateFormat
import java.util.Calendar
import java.util.Date
import java.util.Locale
import java.util.TimeZone

/**
 * Shared WeChat/Feishu/Apple-style time formatters and file type badge styling
 * used across ChatActivity and DownloadManagerActivity.
 */
object UiFormatHelper {

    private const val ASTUDIO_VIRTUAL_PID_MIN = 0x7F000000L
    private const val ASTUDIO_VIRTUAL_PID_MAX = 0x7FFFFFFFL

    private val LEADING_CLI_SPINNER_RE = Regex("^[⟳↻⏳🔄⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⠁⠂⠐⠈⠠⠄◐◓◑◒✶✻✽✢]+\\s*")

    /**
     * Strips static CLI terminal-title spinner prefixes (aligned 1:1 with Web cleanDisplayTitle)
     * so cards and headers don't display a frozen loading glyph next to real status indicators.
     */
    fun cleanDisplayTitle(raw: String?): String {
        val s = raw.orEmpty().trim()
        if (s.isEmpty()) return ""
        val cleaned = s.replaceFirst(LEADING_CLI_SPINNER_RE, "").trim()
        return cleaned.ifEmpty { s }
    }

    /**
     * Truncates a single file/directory path in the middle while preserving drive/root prefix
     * and trailing directory/file segment. Never apply this to composite strings containing relative time.
     */
    fun middleTruncatePath(raw: String?, maxLen: Int = 34): String {
        val s = raw.orEmpty().trim()
        if (s.isEmpty() || maxLen <= 5 || s.length <= maxLen) return s
        val sep = if (s.contains('\\') && !s.contains('/')) '\\' else '/'
        val normalized = s.trimEnd('/', '\\')
        val parts = normalized.split('/', '\\').filter { it.isNotEmpty() }
        if (parts.size >= 3) {
            val hasDrive = normalized.length >= 2 && normalized[1] == ':' && normalized[0].isLetter()
            val head = when {
                hasDrive -> normalized.substring(0, 2) + sep
                normalized.startsWith("/") -> "/" + parts[0]
                else -> parts[0]
            }
            val tail = parts.last()
            val tail2 = parts[parts.size - 2] + sep + tail
            val prefix = if (head.endsWith(sep)) head else head + sep
            val cand2 = "$prefix…$sep$tail2"
            if (cand2.length <= maxLen) return cand2
            val cand1 = "$prefix…$sep$tail"
            if (cand1.length <= maxLen) return cand1
        }
        val keepRight = ((maxLen - 1) * 3 / 5).coerceAtLeast(8)
        val keepLeft = (maxLen - 1 - keepRight).coerceAtLeast(3)
        return s.substring(0, keepLeft) + "…" + s.substring(s.length - keepRight)
    }

    fun isAStudioSession(
        provider: String = "",
        conversationId: String = "",
        wtPid: Long = 0L
    ): Boolean {
        return provider.trim().equals("astudio", ignoreCase = true) ||
            conversationId.trim().startsWith("astudio:", ignoreCase = true) ||
            wtPid in ASTUDIO_VIRTUAL_PID_MIN..ASTUDIO_VIRTUAL_PID_MAX
    }

    fun normalizeProviderKey(
        provider: String = "",
        conversationId: String = "",
        wtPid: Long = 0L
    ): String {
        val p = provider.trim().lowercase(Locale.US)
        if (p == "claude" || p == "codex" || p == "pi" || p == "astudio" || p == "agy-desktop" || p == "agy") {
            return p
        }
        val cid = conversationId.trim().lowercase(Locale.US)
        return when {
            cid.startsWith("astudio:") || wtPid in ASTUDIO_VIRTUAL_PID_MIN..ASTUDIO_VIRTUAL_PID_MAX -> "astudio"
            cid.startsWith("claude:") -> "claude"
            cid.startsWith("codex:") -> "codex"
            cid.startsWith("pi:") -> "pi"
            cid.startsWith("agy-desktop:") -> "agy-desktop"
            cid.startsWith("agy:") -> "agy"
            else -> ""
        }
    }

    fun providerIconRes(
        provider: String = "",
        conversationId: String = "",
        wtPid: Long = 0L
    ): Int {
        return when (normalizeProviderKey(provider, conversationId, wtPid)) {
            "agy", "agy-desktop" -> R.drawable.ic_provider_agy
            "claude" -> R.drawable.ic_provider_claude
            "codex" -> R.drawable.ic_provider_codex
            "pi" -> R.drawable.ic_provider_pi
            "astudio" -> R.drawable.ic_provider_astudio
            else -> 0
        }
    }

    fun providerDisplayName(key: String): String = when (key.trim().lowercase(Locale.US)) {
        "agy" -> "Antigravity"
        "agy-desktop" -> "Antigravity Desktop"
        "claude" -> "Claude"
        "codex" -> "Codex"
        "pi" -> "pi"
        "astudio" -> "AStudio"
        else -> key
    }

    private class CenteredImageSpan(drawable: Drawable) : ImageSpan(drawable) {
        override fun getSize(
            paint: Paint,
            text: CharSequence?,
            start: Int,
            end: Int,
            fm: Paint.FontMetricsInt?
        ): Int {
            val d = drawable
            val rect = d.bounds
            if (fm != null) {
                val pfm = paint.fontMetricsInt
                fm.ascent = pfm.ascent
                fm.top = pfm.top
                fm.descent = pfm.descent
                fm.bottom = pfm.bottom
                val fontHeight = pfm.descent - pfm.ascent
                val drHeight = rect.bottom - rect.top
                if (drHeight > fontHeight) {
                    val half = (drHeight - fontHeight) / 2
                    fm.ascent = pfm.ascent - half
                    fm.top = fm.ascent
                    fm.descent = pfm.descent + half
                    fm.bottom = fm.descent
                }
            }
            return rect.right
        }

        override fun draw(
            canvas: Canvas,
            text: CharSequence?,
            start: Int,
            end: Int,
            x: Float,
            top: Int,
            y: Int,
            bottom: Int,
            paint: Paint
        ) {
            val d = drawable
            val fm = paint.fontMetricsInt
            val lineCenter = y + (fm.ascent + fm.descent) / 2f
            val transY = lineCenter - d.bounds.height() / 2f
            canvas.save()
            canvas.translate(x, transY)
            d.draw(canvas)
            canvas.restore()
        }
    }

    fun formatTitleWithProviderIcon(
        context: Context,
        provider: String,
        rawTitle: String,
        conversationId: String = "",
        wtPid: Long = 0L,
        pinned: Boolean = false,
        iconDp: Float = 15f
    ): CharSequence {
        val sb = SpannableStringBuilder()
        if (pinned) {
            val pinDrawable = ContextCompat.getDrawable(context, R.drawable.ic_pin)?.mutate()
            if (pinDrawable != null) {
                pinDrawable.setTint(ContextCompat.getColor(context, R.color.fed_amber_text))
                val sizePx = ((iconDp - 1f).coerceAtLeast(12f) * context.resources.displayMetrics.density).toInt()
                pinDrawable.setBounds(0, 0, sizePx, sizePx)
                val start = sb.length
                sb.append(" ")
                sb.setSpan(CenteredImageSpan(pinDrawable), start, sb.length, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
                sb.append(" ")
            }
        }
        val key = normalizeProviderKey(provider, conversationId, wtPid)
        val iconRes = providerIconRes(key, conversationId, wtPid)
        if (iconRes != 0) {
            val d = ContextCompat.getDrawable(context, iconRes)?.mutate()
            if (d != null) {
                val sizePx = (iconDp * context.resources.displayMetrics.density).toInt().coerceAtLeast(12)
                d.setBounds(0, 0, sizePx, sizePx)
                val start = sb.length
                sb.append(" ")
                sb.setSpan(CenteredImageSpan(d), start, sb.length, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
                sb.append(" ")
            }
            if (key == "agy-desktop") {
                val tagStart = sb.length
                sb.append("Desktop ")
                val tagColor = Color.parseColor(if (ThemeHelper.isNightMode(context)) "#38BDF8" else "#0369A1")
                sb.setSpan(ForegroundColorSpan(tagColor), tagStart, sb.length, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
                sb.setSpan(RelativeSizeSpan(0.78f), tagStart, sb.length, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
                sb.setSpan(StyleSpan(Typeface.BOLD), tagStart, sb.length, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
            }
        }
        sb.append(rawTitle)
        return sb
    }

    fun applyChipStartIcon(tv: TextView, iconRes: Int, sizeDp: Float = 14f, gapDp: Float = 5f) {
        val ctx = tv.context
        val dp = ctx.resources.displayMetrics.density
        if (iconRes == 0) {
            tv.setCompoundDrawables(null, null, null, null)
            tv.compoundDrawablePadding = 0
            return
        }
        val d = ContextCompat.getDrawable(ctx, iconRes)?.mutate()
        if (d != null) {
            val px = (sizeDp * dp).toInt().coerceAtLeast(12)
            d.setBounds(0, 0, px, px)
            tv.setCompoundDrawables(d, null, null, null)
            tv.compoundDrawablePadding = (gapDp * dp).toInt()
        }
    }

    private val ISO_TIMESTAMP_RE = Regex(
        """^(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:?\d{2})?$""",
        RegexOption.IGNORE_CASE
    )

    /**
     * Parses RFC3339 / ISO-8601 timestamps with optional fractional seconds and timezone offsets
     * (Z, +HH:mm, -HH:mm, +HHmm, -HHmm). Defaults to UTC when no timezone suffix is present.
     */
    fun parseIsoUtcMillis(isoStr: String): Long? {
        val raw = isoStr.trim()
        if (raw.length < 19) return null
        val m = ISO_TIMESTAMP_RE.matchEntire(raw) ?: return null
        val year = m.groupValues[1].toIntOrNull() ?: return null
        val month = m.groupValues[2].toIntOrNull() ?: return null
        val day = m.groupValues[3].toIntOrNull() ?: return null
        val hour = m.groupValues[4].toIntOrNull() ?: return null
        val minute = m.groupValues[5].toIntOrNull() ?: return null
        val second = m.groupValues[6].toIntOrNull() ?: return null
        if (month !in 1..12 || day !in 1..31 || hour !in 0..23 || minute !in 0..59 || second !in 0..59) {
            return null
        }
        val frac = m.groupValues[7]
        val millis = if (frac.isNotEmpty()) {
            frac.take(3).padEnd(3, '0').toIntOrNull() ?: 0
        } else {
            0
        }
        val tzRaw = m.groupValues[8]
        val offsetMs = when {
            tzRaw.isEmpty() || tzRaw.equals("Z", ignoreCase = true) -> 0L
            else -> {
                val sign = if (tzRaw[0] == '-') -1L else 1L
                val digits = tzRaw.substring(1).replace(":", "")
                if (digits.length != 4) return null
                val tzH = digits.substring(0, 2).toIntOrNull() ?: return null
                val tzM = digits.substring(2, 4).toIntOrNull() ?: return null
                if (tzH > 23 || tzM > 59) return null
                sign * ((tzH * 60L) + tzM) * 60_000L
            }
        }
        return try {
            val cal = Calendar.getInstance(TimeZone.getTimeZone("UTC"), Locale.US).apply {
                isLenient = false
                clear()
                set(Calendar.YEAR, year)
                set(Calendar.MONTH, month - 1)
                set(Calendar.DAY_OF_MONTH, day)
                set(Calendar.HOUR_OF_DAY, hour)
                set(Calendar.MINUTE, minute)
                set(Calendar.SECOND, second)
                set(Calendar.MILLISECOND, millis)
            }
            cal.timeInMillis - offsetMs
        } catch (_: Throwable) {
            null
        }
    }

    /**
     * Calendar-based day bucket comparison immune to DST transitions, leap years, and year boundaries:
     * 0 = today, 1 = yesterday, 2 = same year, 3 = other year.
     */
    private fun dayBucket(tsMs: Long, nowMs: Long): Int {
        val target = Calendar.getInstance().apply { timeInMillis = tsMs }
        val today = Calendar.getInstance().apply { timeInMillis = nowMs }
        val tYear = target.get(Calendar.YEAR)
        val tDay = target.get(Calendar.DAY_OF_YEAR)
        val nYear = today.get(Calendar.YEAR)
        val nDay = today.get(Calendar.DAY_OF_YEAR)
        if (tYear == nYear && tDay == nDay) return 0

        val yesterday = (today.clone() as Calendar).apply { add(Calendar.DAY_OF_YEAR, -1) }
        if (tYear == yesterday.get(Calendar.YEAR) && tDay == yesterday.get(Calendar.DAY_OF_YEAR)) {
            return 1
        }
        return if (tYear == nYear) 2 else 3
    }

    /** Compact per-bubble timestamp: HH:mm today, 昨天 HH:mm, MM-dd HH:mm, or yyyy-MM-dd HH:mm. */
    fun formatBubbleTime(tsMs: Long, nowMs: Long = System.currentTimeMillis()): String {
        if (tsMs <= 0L) return ""
        val d = Date(tsMs)
        return when (dayBucket(tsMs, nowMs)) {
            0 -> SimpleDateFormat("HH:mm", Locale.getDefault()).format(d)
            1 -> "昨天 " + SimpleDateFormat("HH:mm", Locale.getDefault()).format(d)
            2 -> SimpleDateFormat("MM-dd HH:mm", Locale.getDefault()).format(d)
            else -> SimpleDateFormat("yyyy-MM-dd HH:mm", Locale.getDefault()).format(d)
        }
    }

    /** WeChat/Feishu centered time divider label: 今天 HH:mm, 昨天 HH:mm, M月d日 HH:mm, yyyy年M月d日 HH:mm. */
    fun formatDividerTime(tsMs: Long, nowMs: Long = System.currentTimeMillis()): String {
        if (tsMs <= 0L) return ""
        val d = Date(tsMs)
        return when (dayBucket(tsMs, nowMs)) {
            0 -> "今天 " + SimpleDateFormat("HH:mm", Locale.getDefault()).format(d)
            1 -> "昨天 " + SimpleDateFormat("HH:mm", Locale.getDefault()).format(d)
            2 -> SimpleDateFormat("M月d日 HH:mm", Locale.getDefault()).format(d)
            else -> SimpleDateFormat("yyyy年M月d日 HH:mm", Locale.getDefault()).format(d)
        }
    }

    /** Download card timestamp: 今天 HH:mm, 昨天 HH:mm, MM-dd HH:mm, yyyy-MM-dd HH:mm. */
    fun formatDownloadTime(tsMs: Long, nowMs: Long = System.currentTimeMillis()): String {
        if (tsMs <= 0L) return ""
        val d = Date(tsMs)
        return when (dayBucket(tsMs, nowMs)) {
            0 -> "今天 " + SimpleDateFormat("HH:mm", Locale.getDefault()).format(d)
            1 -> "昨天 " + SimpleDateFormat("HH:mm", Locale.getDefault()).format(d)
            2 -> SimpleDateFormat("MM-dd HH:mm", Locale.getDefault()).format(d)
            else -> SimpleDateFormat("yyyy-MM-dd HH:mm", Locale.getDefault()).format(d)
        }
    }

    data class FileBadgeStyle(val label: String, val bgColor: Int)

    fun fileBadgeStyle(fileName: String): FileBadgeStyle {
        val ext = fileName.substringAfterLast('.', "").lowercase(Locale.US)
        return when (ext) {
            "apk", "aab" -> FileBadgeStyle("APK", Color.parseColor("#2563EB"))
            "pdf" -> FileBadgeStyle("PDF", Color.parseColor("#DC2626"))
            "zip", "tar", "gz", "tgz", "7z", "rar" -> FileBadgeStyle("ZIP", Color.parseColor("#7C3AED"))
            "png", "jpg", "jpeg", "webp", "gif", "bmp", "svg" -> FileBadgeStyle("IMG", Color.parseColor("#16A34A"))
            "mp4", "mov", "mkv", "webm" -> FileBadgeStyle("VID", Color.parseColor("#EA580C"))
            "mp3", "wav", "ogg", "m4a", "flac" -> FileBadgeStyle("AUD", Color.parseColor("#0D9488"))
            "doc", "docx" -> FileBadgeStyle("DOC", Color.parseColor("#2563EB"))
            "xls", "xlsx", "csv" -> FileBadgeStyle("XLS", Color.parseColor("#15803D"))
            "ppt", "pptx" -> FileBadgeStyle("PPT", Color.parseColor("#D97706"))
            "exe", "msi", "deb", "dmg", "pkg" -> FileBadgeStyle("APP", Color.parseColor("#4F46E5"))
            "md", "txt", "log" -> FileBadgeStyle(ext.uppercase(Locale.US), Color.parseColor("#475569"))
            else -> FileBadgeStyle(
                if (ext.length in 1..4) ext.uppercase(Locale.US) else "FILE",
                Color.parseColor("#475569")
            )
        }
    }

    /**
     * Derives a stable, immutable 4-char human-friendly short ID (e.g. "#c6ac")
     * from a conversation UUID ("agy:c6acaa3f-..." -> "#c6ac").
     */
    fun shortSessionCode(conversationId: String): String {
        val raw = conversationId.substringAfter(':').trim()
        if (raw.isEmpty()) return ""
        val clean = raw.filter { it.isLetterOrDigit() }.lowercase(Locale.US)
        if (clean.isEmpty()) return ""
        return "#${clean.take(4)}"
    }

    /** Copies the conversation's short code (e.g. "#c6ac") to clipboard with Toast feedback. */
    fun copySessionCode(context: Context, conversationId: String): Boolean {
        val code = shortSessionCode(conversationId)
        if (code.isEmpty()) return false
        val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return false
        cm.setPrimaryClip(ClipData.newPlainText("session_code", code))
        Toast.makeText(context, "已复制会话编号 $code", Toast.LENGTH_SHORT).show()
        return true
    }

    /** Copies the conversation's alias (e.g. "@安卓端") to clipboard with Toast feedback. */
    fun copySessionAlias(context: Context, alias: String): Boolean {
        val clean = alias.trim().trimStart('@', '#')
        if (clean.isEmpty()) return false
        val formatted = "@$clean"
        val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return false
        cm.setPrimaryClip(ClipData.newPlainText("session_alias", formatted))
        Toast.makeText(context, "已复制会话别名 $formatted", Toast.LENGTH_SHORT).show()
        return true
    }

    private val ALIAS_RESERVED_WORDS = setOf(
        "all", "self", "here", "everyone", "list", "set", "show", "get", "clear"
    )

    /**
     * Local alias normalization and validation mirroring backend `normalizeAndValidateSessionAlias`.
     * Returns `(normalizedAlias, null)` when valid (or `"" to null` for empty clear input),
     * or `(cleaned, errorMessage)` when invalid.
     */
    fun validateSessionAliasLocal(raw: String): Pair<String, String?> {
        val s = raw.trim().trimStart('@', '#')
        if (s.isEmpty()) return "" to null
        val codePoints = s.codePointCount(0, s.length)
        if (codePoints > 16) {
            return s to "别名长度不能超过 16 个字符"
        }
        if (s.startsWith('-')) {
            return s to "别名不能以连字符(-)开头（避免与命令行参数冲突）"
        }
        var allDigits = true
        var allAsciiHex = true
        var hasAlphaNum = false
        var i = 0
        while (i < s.length) {
            val cp = s.codePointAt(i)
            val isAlphaNum = Character.isLetter(cp) || Character.isDigit(cp)
            val ok = isAlphaNum || cp == '_'.code || cp == '-'.code
            if (!ok) {
                return s to "仅支持中英文、数字、下划线(_)和连字符(-)，不能含空格或特殊符号"
            }
            if (isAlphaNum) hasAlphaNum = true
            if (!Character.isDigit(cp)) allDigits = false
            val isHex = (cp in '0'.code..'9'.code) || (cp in 'a'.code..'f'.code) || (cp in 'A'.code..'F'.code)
            if (!isHex) allAsciiHex = false
            i += Character.charCount(cp)
        }
        if (!hasAlphaNum) {
            return s to "别名至少需要包含 1 个字母或数字"
        }
        if (allDigits) {
            return s to "别名不能为纯数字（避免与终端 PID 冲突）"
        }
        if (codePoints == 4 && allAsciiHex) {
            return s to "别名不能为 4 位纯十六进制字符（避免与会话短码冲突）"
        }
        if (s.lowercase(Locale.ROOT) in ALIAS_RESERVED_WORDS) {
            return s to "「$s」为系统保留词，请换一个别名"
        }
        return s to null
    }

    private fun createPillDrawable(
        dp: Float,
        fillColor: Int,
        strokeColor: Int,
        rippleColor: Int? = null
    ): Drawable {
        val content = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(fillColor)
            setStroke((1f * dp).toInt().coerceAtLeast(1), strokeColor)
        }
        if (rippleColor == null) return content
        val mask = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(Color.WHITE)
        }
        return RippleDrawable(ColorStateList.valueOf(rippleColor), content, mask)
    }

    /** Styles a compact clickable blue `@alias` pill matching the light/dark WCAG AA spec. */
    fun applyAliasBadge(tv: TextView, alias: String) {
        val clean = alias.trim().trimStart('@', '#')
        if (clean.isEmpty()) return
        val ctx = tv.context
        val dp = ctx.resources.displayMetrics.density
        val fg = ContextCompat.getColor(ctx, R.color.accent_blue_text)
        val fill = ContextCompat.getColor(ctx, R.color.bg_alias_chip)
        val stroke = ContextCompat.getColor(ctx, R.color.border_alias_chip)
        val ripple = ContextCompat.getColor(ctx, R.color.ripple_alias_chip)
        tv.background = createPillDrawable(dp, fill, stroke, ripple)
        tv.setTextColor(fg)
        tv.setTypeface(null, Typeface.BOLD)
        tv.fontFeatureSettings = "tnum"
        tv.text = "@$clean"
    }

    /**
     * Styles the Plan A+ compound `@alias | #code` chip inside a conversation card's FlowChipLayout.
     * Shows bold `accent_blue_text` `@alias`, an optional 1dp vertical divider, and monospaced
     * `text_muted` `#code` (hidden cleanly when [shortCode] is empty).
     */
    fun applyAliasCompoundChip(
        container: View,
        tvAlias: TextView,
        divider: View,
        tvShortCode: TextView,
        alias: String,
        shortCode: String
    ) {
        val cleanAlias = alias.trim().trimStart('@', '#')
        val cleanCode = shortCode.trim()
        val ctx = container.context
        if (cleanAlias.isEmpty()) {
            if (cleanCode.isEmpty()) {
                container.visibility = View.GONE
                return
            }
            val dp = ctx.resources.displayMetrics.density
            val fill = ContextCompat.getColor(ctx, R.color.bg_badge)
            val stroke = ContextCompat.getColor(ctx, R.color.border_subtle)
            val ripple = ContextCompat.getColor(ctx, R.color.ripple_alias_chip)
            container.background = createPillDrawable(dp, fill, stroke, ripple)
            tvAlias.visibility = View.GONE
            tvAlias.text = ""
            divider.visibility = View.GONE
            tvShortCode.visibility = View.VISIBLE
            tvShortCode.setTextColor(ContextCompat.getColor(ctx, R.color.text_secondary))
            tvShortCode.typeface = Typeface.MONOSPACE
            tvShortCode.fontFeatureSettings = "tnum"
            tvShortCode.text = cleanCode
            container.contentDescription = "会话短码 $cleanCode，点击复制"
            container.visibility = View.VISIBLE
            return
        }
        container.setBackgroundResource(R.drawable.bg_alias_chip)
        tvAlias.visibility = View.VISIBLE
        tvAlias.setTextColor(ContextCompat.getColor(ctx, R.color.accent_blue_text))
        tvAlias.setTypeface(null, Typeface.BOLD)
        tvAlias.fontFeatureSettings = "tnum"
        tvAlias.text = "@$cleanAlias"
        if (cleanCode.isNotEmpty()) {
            divider.visibility = View.VISIBLE
            tvShortCode.visibility = View.VISIBLE
            tvShortCode.setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
            tvShortCode.typeface = Typeface.MONOSPACE
            tvShortCode.fontFeatureSettings = "tnum"
            tvShortCode.text = cleanCode
            container.contentDescription = "会话别名 @$cleanAlias，短码 $cleanCode，点击编辑别名"
        } else {
            divider.visibility = View.GONE
            tvShortCode.visibility = View.GONE
            tvShortCode.text = ""
            container.contentDescription = "会话别名 @$cleanAlias，点击编辑别名"
        }
        container.visibility = View.VISIBLE
    }

    // Mirrors Web `markdown.js` ALIAS_MENTION_RE: highlights `@alias` while skipping emails and file/package paths.
    private val ALIAS_MENTION_RE = Regex(
        """(^|[\s>(（\[【「『《"'：:，,。；;！!？?、])(@[\p{L}\p{N}_-]{1,16})(?=$|[\s<)）\]】」』》"'，,。；;！!？?、：:·])"""
    )

    private fun isAllDigitsAlias(tokenWithoutAt: String): Boolean {
        if (tokenWithoutAt.isEmpty()) return true
        for (ch in tokenWithoutAt) {
            if (!ch.isDigit()) return false
        }
        return true
    }

    private fun overlapsProtectedSpan(spannable: Spannable, start: Int, end: Int): Boolean {
        val spans = spannable.getSpans(start, end, Any::class.java)
        for (sp in spans) {
            if (sp is URLSpan) return true
            if (sp is TypefaceSpan && sp.family.equals("monospace", ignoreCase = true)) return true
            val clsName = sp.javaClass.name
            if (clsName.contains("CodeSpan") || clsName.contains("CodeBlockSpan") || clsName.contains("LinkSpan")) {
                return true
            }
        }
        return false
    }

    /**
     * Highlights `@alias` mentions inside a plain or styled text message using soft blue spans,
     * preserving native TextView selection/copy and skipping emails, paths, links, and code blocks.
     */
    fun highlightAliasMentions(
        context: Context,
        text: CharSequence,
        onUserBubble: Boolean = false
    ): CharSequence {
        if (text.isEmpty() || !text.contains('@')) return text
        val sp = if (text is Spannable) text else SpannableString(text)
        applyAliasMentionSpans(context, sp, onUserBubble = onUserBubble)
        return sp
    }

    fun applyAliasMentionSpans(
        context: Context,
        spannable: Spannable,
        onUserBubble: Boolean = false
    ) {
        val str = spannable.toString()
        if (str.isEmpty() || !str.contains('@')) return
        val night = ThemeHelper.isNightMode(context)
        val fgColor = when {
            night -> Color.parseColor("#93C5FD")
            onUserBubble -> Color.parseColor("#1D4ED8")
            else -> Color.parseColor("#2563EB")
        }
        val bgColor = when {
            night -> Color.argb(72, 59, 130, 246)
            onUserBubble -> Color.argb(46, 37, 99, 235)
            else -> Color.argb(30, 37, 99, 235)
        }
        for (m in ALIAS_MENTION_RE.findAll(str)) {
            val g2 = m.groups[2] ?: continue
            val start = g2.range.first
            val end = g2.range.last + 1
            if (start < 0 || end > spannable.length || end <= start + 1) continue
            val bare = g2.value.substring(1)
            if (isAllDigitsAlias(bare) ||
                bare.startsWith('-') ||
                bare.none { it.isLetterOrDigit() } ||
                bare.lowercase(Locale.ROOT) in ALIAS_RESERVED_WORDS
            ) continue
            if (overlapsProtectedSpan(spannable, start, end)) continue
            spannable.setSpan(BackgroundColorSpan(bgColor), start, end, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
            spannable.setSpan(ForegroundColorSpan(fgColor), start, end, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
            spannable.setSpan(StyleSpan(Typeface.BOLD), start, end, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
        }
    }

    fun applyAliasMentionSpans(tv: TextView, onUserBubble: Boolean = false) {
        val cur = tv.text ?: return
        if (cur.isEmpty() || !cur.contains('@')) return
        if (cur is Spannable) {
            applyAliasMentionSpans(tv.context, cur, onUserBubble = onUserBubble)
        } else {
            val sp = SpannableString(cur)
            applyAliasMentionSpans(tv.context, sp, onUserBubble = onUserBubble)
            tv.text = sp
        }
    }

    // 8 distinct Light/Dark-readable accent hues for isolated multi-session collaboration groups.
    private val TEAM_COLORS_LIGHT = intArrayOf(
        Color.parseColor("#047857"), // Emerald
        Color.parseColor("#4338CA"), // Indigo
        Color.parseColor("#B45309"), // Amber
        Color.parseColor("#BE123C"), // Rose
        Color.parseColor("#0E7490"), // Cyan
        Color.parseColor("#6D28D9"), // Violet
        Color.parseColor("#4D7C0F"), // Lime
        Color.parseColor("#0369A1")  // Sky
    )

    private val TEAM_COLORS_DARK = intArrayOf(
        Color.parseColor("#34D399"), // Emerald
        Color.parseColor("#818CF8"), // Indigo
        Color.parseColor("#FBBF24"), // Amber
        Color.parseColor("#FB7185"), // Rose
        Color.parseColor("#22D3EE"), // Cyan
        Color.parseColor("#A78BFA"), // Violet
        Color.parseColor("#A3E635"), // Lime
        Color.parseColor("#38BDF8")  // Sky
    )

    fun teamAccentColor(context: Context, colorIndex: Int): Int {
        val palette = if (ThemeHelper.isNightMode(context)) TEAM_COLORS_DARK else TEAM_COLORS_LIGHT
        val idx = ((colorIndex % palette.size) + palette.size) % palette.size
        return palette[idx]
    }

    /**
     * Resolves display labels (`@alias` preferred, fallback `#xxxx`) for teammates in [team],
     * consulting live [activeTabs] first so alias edits/clears on peers reflect immediately.
     */
    fun resolveTeamPeerLabels(
        team: SessionTeamInfo,
        activeTabs: List<AgyTabSummary> = emptyList()
    ): List<String> {
        val liveByConv = HashMap<String, AgyTabSummary>(activeTabs.size)
        val liveByCode = HashMap<String, AgyTabSummary>(activeTabs.size)
        for (t in activeTabs) {
            if (t.conversationId.isNotBlank()) {
                liveByConv[t.conversationId] = t
                val code = shortSessionCode(t.conversationId).lowercase(Locale.ROOT)
                if (code.isNotEmpty() && (!liveByCode.containsKey(code) || t.alias.isNotBlank())) {
                    liveByCode[code] = t
                }
            }
        }
        val memberByCode = HashMap<String, String>(team.members.size)
        for (m in team.members) {
            val codeKey = m.shortId.trim().lowercase(Locale.ROOT)
            val liveTab = (if (m.conversationId.isNotBlank()) liveByConv[m.conversationId] else null)
                ?: (if (codeKey.isNotEmpty()) liveByCode[codeKey] else null)
            val resolvedAlias = if (liveTab != null) liveTab.alias.trim() else m.alias.trim()
            val label = if (resolvedAlias.isNotEmpty()) "@$resolvedAlias" else m.shortId.trim()
            if (codeKey.isNotEmpty() && label.isNotEmpty()) {
                memberByCode[codeKey] = label
            }
        }

        if (team.members.isNotEmpty()) {
            val directMembers = team.members.filter { it.direct }
            val chosen = if (directMembers.isNotEmpty()) directMembers else team.members
            val labels = chosen.mapNotNull { m ->
                val codeKey = m.shortId.trim().lowercase(Locale.ROOT)
                val liveTab = (if (m.conversationId.isNotBlank()) liveByConv[m.conversationId] else null)
                    ?: (if (codeKey.isNotEmpty()) liveByCode[codeKey] else null)
                val al = if (liveTab != null) liveTab.alias.trim() else m.alias.trim()
                val label = if (al.isNotEmpty()) "@$al" else m.shortId.trim()
                label.ifEmpty { null }
            }
            if (labels.isNotEmpty()) return labels
        }

        val displayPeers = if (team.directPeers.isNotEmpty()) team.directPeers else team.peers
        if (displayPeers.isNotEmpty()) {
            return displayPeers.map { code ->
                val codeKey = code.trim().lowercase(Locale.ROOT)
                val liveTab = liveByCode[codeKey]
                if (liveTab != null) {
                    val al = liveTab.alias.trim()
                    if (al.isNotEmpty()) "@$al" else code
                } else {
                    memberByCode[codeKey]
                        ?: team.peerAliases.entries.firstOrNull { it.key.equals(code, ignoreCase = true) }
                            ?.value?.trim()?.takeIf { it.isNotEmpty() }?.let { "@$it" }
                        ?: code
                }
            }
        }

        return if (team.directPeerLabels.isNotEmpty()) team.directPeerLabels else team.peerLabels
    }

    fun formatTeamCompactLabel(
        team: SessionTeamInfo,
        verbose: Boolean = false,
        activeTabs: List<AgyTabSummary> = emptyList()
    ): String {
        val displayLabels = resolveTeamPeerLabels(team, activeTabs)
        if (displayLabels.isEmpty()) {
            if (verbose && team.summaryText.isNotBlank()) {
                return "${team.summaryText} ▾"
            }
            return if (verbose) "协同中 (${team.memberCount}) ▾" else "协同 ${team.memberCount}"
        }
        val first = displayLabels.first()
        val peerTotal = maxOf(team.memberCount - 1, displayLabels.size).coerceAtLeast(1)
        val extraCount = (peerTotal - 1).coerceAtLeast(0)
        return if (verbose) {
            if (extraCount > 0) {
                "与 $first 等 $peerTotal 个协同 ▾"
            } else {
                "与 $first 协同 ▾"
            }
        } else {
            if (extraCount > 0) {
                "$first +$extraCount"
            } else {
                first
            }
        }
    }

    fun applyTeamBadge(
        tv: TextView,
        team: SessionTeamInfo,
        verbose: Boolean = false,
        activeTabs: List<AgyTabSummary> = emptyList(),
        labelOverride: String? = null
    ) {
        val ctx = tv.context
        val dp = ctx.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(ctx)
        val accent = teamAccentColor(ctx, team.colorIndex)
        val fillColor = Color.argb(if (night) 46 else 30, Color.red(accent), Color.green(accent), Color.blue(accent))
        val strokeColor = Color.argb(if (night) 120 else 95, Color.red(accent), Color.green(accent), Color.blue(accent))
        tv.background = createPillDrawable(dp, fillColor, strokeColor)
        tv.setTextColor(accent)
        tv.setTypeface(null, Typeface.BOLD)
        tv.fontFeatureSettings = "tnum"
        applyTintedChipStartIcon(tv, R.drawable.ic_bolt, accent, sizeDp = 12f, gapDp = 3f)
        tv.text = labelOverride?.takeIf { it.isNotBlank() }
            ?: formatTeamCompactLabel(team, verbose = verbose, activeTabs = activeTabs)
    }

    fun applyTintedChipStartIcon(
        tv: TextView,
        iconRes: Int,
        tintColor: Int,
        sizeDp: Float = 12f,
        gapDp: Float = 3f
    ) {
        if (iconRes == 0) {
            tv.setCompoundDrawablesRelative(null, null, null, null)
            tv.compoundDrawablePadding = 0
            return
        }
        val d = ContextCompat.getDrawable(tv.context, iconRes)?.mutate()
        if (d == null) {
            tv.setCompoundDrawablesRelative(null, null, null, null)
            tv.compoundDrawablePadding = 0
            return
        }
        val dp = tv.context.resources.displayMetrics.density
        val sizePx = (sizeDp * dp).toInt().coerceAtLeast(10)
        d.setTint(tintColor)
        d.setBounds(0, 0, sizePx, sizePx)
        tv.setCompoundDrawablesRelative(d, null, null, null)
        tv.compoundDrawablePadding = (gapDp * dp).toInt()
    }

    fun formatTimerCountdown(timer: AgyTimerSummary, nowMs: Long = System.currentTimeMillis()): String {
        if (timer.cronExpression.isBlank() && timer.fireAt.isNotBlank()) {
            val targetMs = parseIsoUtcMillis(timer.fireAt)
            if (targetMs != null) {
                val remSec = ((targetMs - nowMs + 999L) / 1000L)
                if (remSec <= 0L) return "即将触发"
                val hrs = remSec / 3600L
                val mins = (remSec % 3600L) / 60L
                val secs = remSec % 60L
                return if (hrs > 0L) {
                    String.format(Locale.US, "%d:%02d:%02d", hrs, mins, secs)
                } else {
                    String.format(Locale.US, "%02d:%02d", mins, secs)
                }
            }
        }
        if (timer.cronExpression.isNotBlank()) return timer.cronExpression
        if (timer.durationSeconds > 0) {
            return if (timer.durationSeconds >= 60) "${(timer.durationSeconds + 30) / 60}m" else "${timer.durationSeconds}s"
        }
        return "定时"
    }

    fun formatTimerConditionLabel(cond: String): String {
        val c = cond.trim()
        if (c.isEmpty() || c.equals("never", ignoreCase = true)) return ""
        if (c.equals("any", ignoreCase = true)) return "收到新消息自动取消"
        val code = shortSessionCode(c).ifEmpty { c.take(8) }
        return "收到 $code 回复自动取消"
    }

    fun formatTaskElapsed(startedAt: String, nowMs: Long = System.currentTimeMillis()): String {
        if (startedAt.isBlank()) return ""
        val startMs = parseIsoUtcMillis(startedAt) ?: return ""
        val sec = ((nowMs - startMs) / 1000L).coerceAtLeast(0L)
        val hrs = sec / 3600L
        val mins = (sec % 3600L) / 60L
        val rem = sec % 60L
        return if (hrs > 0L) {
            String.format(Locale.US, "%d:%02d:%02d", hrs, mins, rem)
        } else {
            String.format(Locale.US, "%02d:%02d", mins, rem)
        }
    }

    fun taskKindIconAndLabel(kind: String, label: String): Pair<String, String> {
        val cleanLabel = label.trim()
        return when (kind.trim().lowercase(Locale.ROOT)) {
            "winbuild" -> "" to cleanLabel.ifEmpty { "winbuild" }
            "rbuild" -> "" to cleanLabel.ifEmpty { "rbuild" }
            "build_tea" -> "" to cleanLabel.ifEmpty { "build_tea" }
            "ibuild" -> "" to cleanLabel.ifEmpty { "ibuild" }
            "devops" -> "" to cleanLabel.ifEmpty { "devops" }
            "workflow" -> "" to cleanLabel.ifEmpty { "workflow" }
            else -> "" to cleanLabel.ifEmpty { "后台任务" }
        }
    }

    fun applyTaskBadge(tv: TextView, tasks: List<AgyTaskSummary>, verbose: Boolean = false) {
        val primary = tasks.firstOrNull() ?: return
        val ctx = tv.context
        val dp = ctx.resources.displayMetrics.density
        val accent = ContextCompat.getColor(ctx, R.color.task_cyan_text)
        val fillColor = ContextCompat.getColor(ctx, R.color.task_cyan_bg)
        val strokeColor = ContextCompat.getColor(ctx, R.color.task_cyan_border)
        val rippleColor = ContextCompat.getColor(ctx, R.color.task_cyan_ripple)
        tv.background = createPillDrawable(dp, fillColor, strokeColor, rippleColor)
        tv.setTextColor(accent)
        tv.setTypeface(null, Typeface.BOLD)
        tv.fontFeatureSettings = "tnum"
        applyTintedChipStartIcon(tv, R.drawable.ic_cpu, accent, sizeDp = 12f, gapDp = 3f)
        val (icon, label) = taskKindIconAndLabel(primary.kind, primary.label)
        val elapsed = formatTaskElapsed(primary.startedAt)
        val cntSuffix = if (tasks.size > 1) " ×${tasks.size}" else ""
        val detailHint = primary.stage.trim().ifEmpty {
            val desc = primary.description.replace('\n', ' ').replace('\r', ' ').trim()
            if (desc.length > 18) desc.take(18) + "…" else desc
        }
        tv.text = if (verbose) {
            buildString {
                if (icon.isNotEmpty()) append("$icon ")
                append(label)
                if (detailHint.isNotBlank()) append(" · $detailHint")
                if (elapsed.isNotBlank()) append(" · $elapsed")
                append(cntSuffix)
                append(" ▾")
            }
        } else {
            buildString {
                if (icon.isNotEmpty()) append("$icon ")
                append(label)
                if (elapsed.isNotBlank()) append(" $elapsed")
                append(cntSuffix)
            }
        }
    }

    fun applyTimerBadge(tv: TextView, timers: List<AgyTimerSummary>, verbose: Boolean = false) {
        val primary = timers.firstOrNull() ?: return
        val ctx = tv.context
        val dp = ctx.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(ctx)
        val accent = Color.parseColor(if (night) "#A5B4FC" else "#4338CA")
        val tintBase = ContextCompat.getColor(ctx, R.color.status_indigo)
        val fillColor = Color.argb(if (night) 46 else 28, Color.red(tintBase), Color.green(tintBase), Color.blue(tintBase))
        val strokeColor = Color.argb(if (night) 128 else 102, Color.red(tintBase), Color.green(tintBase), Color.blue(tintBase))
        val rippleColor = ColorUtils.setAlphaComponent(accent, if (night) 52 else 36)
        tv.background = createPillDrawable(dp, fillColor, strokeColor, rippleColor)
        tv.setTextColor(accent)
        tv.setTypeface(null, Typeface.BOLD)
        tv.fontFeatureSettings = "tnum"
        applyTintedChipStartIcon(tv, R.drawable.ic_timer, accent, sizeDp = 12f, gapDp = 3f)
        val cd = formatTimerCountdown(primary)
        val cntSuffix = if (timers.size > 1) " ×${timers.size}" else ""
        tv.text = if (verbose) "$cd$cntSuffix ▾" else "$cd$cntSuffix"
    }

    data class RoleColorSpec(
        val key: String,
        val labelZh: String,
        val lightFg: Int,
        val lightDot: Int,
        val darkFg: Int,
        val darkDot: Int
    )

    data class ResolvedRoleColor(
        val key: String,
        val labelZh: String,
        val fg: Int,
        val dot: Int,
        val bg: Int,
        val border: Int
    )

    private const val ROLE_BG_ALPHA_LIGHT = 0x1C     // 11% frosted tint
    private const val ROLE_BORDER_ALPHA_LIGHT = 0x4D // 30% border
    private const val ROLE_BG_ALPHA_DARK = 0x2B      // 17% frosted tint
    private const val ROLE_BORDER_ALPHA_DARK = 0x5C  // 36% border

    // 12-color low-saturation Morandi role palette ordered clockwise by hue (100% backward-compatible with legacy 5 keys).
    val ROLE_COLOR_PALETTE: List<RoleColorSpec> = listOf(
        RoleColorSpec("coral", "陶土橙", Color.parseColor("#9E4B35"), Color.parseColor("#C46B52"), Color.parseColor("#E6A593"), Color.parseColor("#D28570")),
        RoleColorSpec("amber", "暖琥珀", Color.parseColor("#9A5B13"), Color.parseColor("#C27D2E"), Color.parseColor("#E5B97A"), Color.parseColor("#D49B4B")),
        RoleColorSpec("sage", "鼠尾草", Color.parseColor("#4A6B3E"), Color.parseColor("#6A8C5D"), Color.parseColor("#A9C89D"), Color.parseColor("#85AD76")),
        RoleColorSpec("emerald", "青玉绿", Color.parseColor("#1F6F58"), Color.parseColor("#348C72"), Color.parseColor("#88CDB8"), Color.parseColor("#5BB49A")),
        RoleColorSpec("teal", "松雾青", Color.parseColor("#1C6B72"), Color.parseColor("#378B93"), Color.parseColor("#85CCD2"), Color.parseColor("#59B0B8")),
        RoleColorSpec("sky", "晴雾蓝", Color.parseColor("#1D6485"), Color.parseColor("#3A84A6"), Color.parseColor("#8CC8E3"), Color.parseColor("#5FA8CA")),
        RoleColorSpec("indigo", "雾靛蓝", Color.parseColor("#464B9E"), Color.parseColor("#6368B8"), Color.parseColor("#B2B7EE"), Color.parseColor("#8A90DC")),
        RoleColorSpec("violet", "薰衣草", Color.parseColor("#5E4B9A"), Color.parseColor("#7E6BC0"), Color.parseColor("#C3B5EC"), Color.parseColor("#9E8EDB")),
        RoleColorSpec("plum", "烟紫梅", Color.parseColor("#7B4479"), Color.parseColor("#9E649C"), Color.parseColor("#D4A3D2"), Color.parseColor("#B980B7")),
        RoleColorSpec("rose", "干枯玫瑰", Color.parseColor("#9B445A"), Color.parseColor("#BE657B"), Color.parseColor("#E4A3B4"), Color.parseColor("#CF8095")),
        RoleColorSpec("stone", "暖沙棕", Color.parseColor("#6E5D4F"), Color.parseColor("#8F7C6C"), Color.parseColor("#CFC2B6"), Color.parseColor("#ACA093")),
        RoleColorSpec("slate", "冷岩灰", Color.parseColor("#465569"), Color.parseColor("#64748B"), Color.parseColor("#C0CBD8"), Color.parseColor("#94A3B8"))
    )

    val ROLE_COLOR_KEYS: List<String> = ROLE_COLOR_PALETTE.map { it.key }

    private val ROLE_COLOR_MAP: Map<String, RoleColorSpec> = ROLE_COLOR_PALETTE.associateBy { it.key }
    private val FALLBACK_ROLE_COLOR: RoleColorSpec = ROLE_COLOR_MAP.getValue("slate")

    fun isKnownRoleColor(colorKey: String): Boolean {
        val norm = colorKey.trim().lowercase(Locale.US)
        return ROLE_COLOR_MAP.containsKey(norm)
    }

    fun roleColorSpec(colorKey: String): RoleColorSpec {
        val norm = colorKey.trim().lowercase(Locale.US)
        return ROLE_COLOR_MAP[norm] ?: FALLBACK_ROLE_COLOR
    }

    fun roleColorDisplayName(colorKey: String): String = roleColorSpec(colorKey).labelZh

    fun resolveRoleColor(night: Boolean, colorKey: String): ResolvedRoleColor {
        val spec = roleColorSpec(colorKey)
        val fg = if (night) spec.darkFg else spec.lightFg
        val dot = if (night) spec.darkDot else spec.lightDot
        val bgAlpha = if (night) ROLE_BG_ALPHA_DARK else ROLE_BG_ALPHA_LIGHT
        val borderAlpha = if (night) ROLE_BORDER_ALPHA_DARK else ROLE_BORDER_ALPHA_LIGHT
        val r = Color.red(dot)
        val g = Color.green(dot)
        val b = Color.blue(dot)
        return ResolvedRoleColor(
            key = spec.key,
            labelZh = spec.labelZh,
            fg = fg,
            dot = dot,
            bg = Color.argb(bgAlpha, r, g, b),
            border = Color.argb(borderAlpha, r, g, b)
        )
    }

    fun resolveRoleColor(context: Context, colorKey: String): ResolvedRoleColor {
        return resolveRoleColor(ThemeHelper.isNightMode(context), colorKey)
    }

    fun roleAccentColor(context: Context, colorKey: String): Int {
        return resolveRoleColor(context, colorKey).fg
    }

    fun roleSwatchColor(context: Context, colorKey: String): Int {
        return resolveRoleColor(context, colorKey).dot
    }

    fun roleSwatchColor(colorKey: String): Int {
        return roleColorSpec(colorKey).lightDot
    }

    fun formatRoleBadgeLabel(role: SessionRoleSummary): String {
        return role.badge.trim()
            .ifBlank { role.name.trim() }
            .ifBlank { role.roleId.trim() }
    }

    fun applyRoleBadge(tv: TextView, role: SessionRoleSummary) {
        val ctx = tv.context
        val dp = ctx.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(ctx)
        val resolved = resolveRoleColor(ctx, role.color)
        val ripple = ColorUtils.setAlphaComponent(resolved.fg, if (night) 52 else 36)
        tv.background = createPillDrawable(dp, resolved.bg, resolved.border, ripple)
        tv.setTextColor(resolved.fg)
        tv.setTypeface(null, Typeface.BOLD)
        tv.fontFeatureSettings = "tnum"
        val isGuard = role.enforcement.equals("guard_write", ignoreCase = true)
        applyTintedChipStartIcon(tv, if (isGuard) R.drawable.ic_lock_secret else 0, resolved.fg, sizeDp = 11.5f, gapDp = 3f)
        tv.text = formatRoleBadgeLabel(role)
    }
}
