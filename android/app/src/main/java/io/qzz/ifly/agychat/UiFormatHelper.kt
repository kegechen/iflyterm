package io.qzz.ifly.agychat

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Typeface
import android.graphics.drawable.Drawable
import android.graphics.drawable.GradientDrawable
import android.text.Spannable
import android.text.SpannableStringBuilder
import android.text.style.ForegroundColorSpan
import android.text.style.ImageSpan
import android.text.style.RelativeSizeSpan
import android.text.style.StyleSpan
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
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
            sb.append("📌 ")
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

    fun formatTeamCompactLabel(team: SessionTeamInfo, verbose: Boolean = false): String {
        val displayPeers = if (team.directPeers.isNotEmpty()) team.directPeers else team.peers
        if (displayPeers.isEmpty()) {
            return if (verbose) "⚡ 协同中 (${team.memberCount}) ▾" else "⚡ 协同 ${team.memberCount}"
        }
        val first = displayPeers.first()
        val extraCount = maxOf(team.memberCount - 2, displayPeers.size - 1).coerceAtLeast(0)
        return if (verbose) {
            if (extraCount > 0) {
                "⚡ 协同 ${team.memberCount} · $first +$extraCount ▾"
            } else {
                "⚡ 与 $first 协同 ▾"
            }
        } else {
            if (extraCount > 0) {
                "⚡ $first +$extraCount"
            } else {
                "⚡ $first"
            }
        }
    }

    fun applyTeamBadge(tv: TextView, team: SessionTeamInfo, verbose: Boolean = false) {
        val ctx = tv.context
        val dp = ctx.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(ctx)
        val accent = teamAccentColor(ctx, team.colorIndex)
        val fillColor = Color.argb(if (night) 46 else 30, Color.red(accent), Color.green(accent), Color.blue(accent))
        val strokeColor = Color.argb(if (night) 120 else 95, Color.red(accent), Color.green(accent), Color.blue(accent))
        val bg = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(fillColor)
            setStroke((1f * dp).toInt().coerceAtLeast(1), strokeColor)
        }
        tv.background = bg
        tv.setTextColor(accent)
        tv.setTypeface(null, Typeface.BOLD)
        tv.text = formatTeamCompactLabel(team, verbose = verbose)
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
            "winbuild" -> "🔨" to cleanLabel.ifEmpty { "winbuild" }
            "rbuild" -> "🔨" to cleanLabel.ifEmpty { "rbuild" }
            "build_tea" -> "☁" to cleanLabel.ifEmpty { "build_tea" }
            "ibuild" -> "☁" to cleanLabel.ifEmpty { "ibuild" }
            "devops" -> "☁" to cleanLabel.ifEmpty { "devops" }
            "workflow" -> "⚡" to cleanLabel.ifEmpty { "workflow" }
            else -> "⚙" to cleanLabel.ifEmpty { "后台任务" }
        }
    }

    fun applyTaskBadge(tv: TextView, tasks: List<AgyTaskSummary>, verbose: Boolean = false) {
        val primary = tasks.firstOrNull() ?: return
        val ctx = tv.context
        val dp = ctx.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(ctx)
        val accent = Color.parseColor(if (night) "#60A5FA" else "#2563EB")
        val fillColor = Color.argb(if (night) 46 else 28, Color.red(accent), Color.green(accent), Color.blue(accent))
        val strokeColor = Color.argb(if (night) 128 else 102, Color.red(accent), Color.green(accent), Color.blue(accent))
        tv.background = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(fillColor)
            setStroke((1f * dp).toInt().coerceAtLeast(1), strokeColor)
        }
        tv.setTextColor(accent)
        tv.setTypeface(null, Typeface.BOLD)
        val (icon, label) = taskKindIconAndLabel(primary.kind, primary.label)
        val elapsed = formatTaskElapsed(primary.startedAt)
        val cntSuffix = if (tasks.size > 1) " ×${tasks.size}" else ""
        tv.text = if (verbose) {
            buildString {
                append("$icon $label")
                if (primary.stage.isNotBlank()) append(" · ${primary.stage}")
                if (elapsed.isNotBlank()) append(" · $elapsed")
                append(cntSuffix)
                append(" ▾")
            }
        } else {
            buildString {
                append("$icon $label")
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
        val accent = Color.parseColor(if (night) "#818CF8" else "#4F46E5")
        val fillColor = Color.argb(if (night) 46 else 28, Color.red(accent), Color.green(accent), Color.blue(accent))
        val strokeColor = Color.argb(if (night) 128 else 102, Color.red(accent), Color.green(accent), Color.blue(accent))
        tv.background = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(fillColor)
            setStroke((1f * dp).toInt().coerceAtLeast(1), strokeColor)
        }
        tv.setTextColor(accent)
        tv.setTypeface(null, Typeface.BOLD)
        val cd = formatTimerCountdown(primary)
        val cntSuffix = if (timers.size > 1) " ×${timers.size}" else ""
        tv.text = if (verbose) "⏰ $cd$cntSuffix ▾" else "⏰ $cd$cntSuffix"
    }

    fun roleAccentColor(context: Context, colorKey: String): Int {
        val night = ThemeHelper.isNightMode(context)
        return when (colorKey.trim().lowercase(Locale.US)) {
            "amber" -> Color.parseColor(if (night) "#FBBF24" else "#B45309")
            "indigo" -> Color.parseColor(if (night) "#818CF8" else "#4338CA")
            "emerald" -> Color.parseColor(if (night) "#34D399" else "#047857")
            "sky" -> Color.parseColor(if (night) "#38BDF8" else "#0369A1")
            else -> Color.parseColor(if (night) "#CBD5E1" else "#475569")
        }
    }

    fun roleSwatchColor(colorKey: String): Int {
        return when (colorKey.trim().lowercase(Locale.US)) {
            "amber" -> Color.parseColor("#F59E0B")
            "indigo" -> Color.parseColor("#6366F1")
            "emerald" -> Color.parseColor("#10B981")
            "sky" -> Color.parseColor("#0EA5E9")
            else -> Color.parseColor("#64748B")
        }
    }

    fun formatRoleBadgeLabel(role: SessionRoleSummary): String {
        val base = role.badge.trim()
            .ifBlank { role.name.trim() }
            .ifBlank { role.roleId.trim() }
        val isGuard = role.enforcement.equals("guard_write", ignoreCase = true)
        return buildString {
            if (isGuard) append("🔒 ")
            append(base)
            if (role.hasExtraConstraints) append(" •")
        }
    }

    fun applyRoleBadge(tv: TextView, role: SessionRoleSummary) {
        val ctx = tv.context
        val dp = ctx.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(ctx)
        val accent = roleAccentColor(ctx, role.color)
        val fillColor = Color.argb(if (night) 48 else 28, Color.red(accent), Color.green(accent), Color.blue(accent))
        val strokeColor = Color.argb(if (night) 132 else 102, Color.red(accent), Color.green(accent), Color.blue(accent))
        tv.background = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(fillColor)
            setStroke((1f * dp).toInt().coerceAtLeast(1), strokeColor)
        }
        tv.setTextColor(accent)
        tv.setTypeface(null, Typeface.BOLD)
        tv.text = formatRoleBadgeLabel(role)
    }
}
