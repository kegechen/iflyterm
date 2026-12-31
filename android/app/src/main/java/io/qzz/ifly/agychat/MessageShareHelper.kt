package io.qzz.ifly.agychat

import android.app.Activity
import android.app.ActivityManager
import android.content.ClipData
import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.content.res.Configuration
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.DashPathEffect
import android.graphics.Paint
import android.graphics.Path
import android.graphics.RectF
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.media.MediaScannerConnection
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import android.text.InputType
import android.text.TextUtils
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.HorizontalScrollView
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.core.content.FileProvider
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import com.google.zxing.BarcodeFormat
import com.google.zxing.EncodeHintType
import com.google.zxing.qrcode.QRCodeWriter
import com.google.zxing.qrcode.decoder.ErrorCorrectionLevel
import io.noties.markwon.AbstractMarkwonPlugin
import io.noties.markwon.Markwon
import io.noties.markwon.core.MarkwonTheme
import io.noties.markwon.ext.strikethrough.StrikethroughPlugin
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.yield
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.text.SimpleDateFormat
import java.util.Date
import java.util.EnumMap
import java.util.Locale
import java.util.concurrent.atomic.AtomicInteger
import kotlin.math.min
import kotlin.math.roundToInt

/**
 * Generates high-resolution shareable cards (1080px wide PNG) and clean text exports
 * for AI replies in ChatActivity, with an optional iFlyTerm brand footer and scannable
 * official website QR code (https://term.ifly.qzz.io/).
 */
object MessageShareHelper {
    const val OFFICIAL_WEBSITE_URL = "https://term.ifly.qzz.io/"
    private const val OFFICIAL_WEBSITE_DISPLAY = "term.ifly.qzz.io"

    private const val PREF_KEY_CARD_THEME = "share_card_theme"
    private const val PREF_KEY_INCLUDE_QUESTION = "share_card_include_question"
    private const val PREF_KEY_SHOW_HEADER = "share_card_show_header"
    private const val PREF_KEY_SHOW_TITLE = "share_card_show_title"
    private const val PREF_KEY_SHOW_FOOTER = "share_card_show_footer"

    private const val CARD_WIDTH_PX = 1080
    private const val BASE_WIDTH_DP = 540f
    private const val UNIT_PX = CARD_WIDTH_PX / BASE_WIDTH_DP // 2.0 exact px per logical unit
    private const val MAX_SINGLE_HEIGHT_PX = 8000
    private const val PAGE_SLICE_HEIGHT_PX = 6400
    private const val MAX_PAGES = 6
    private const val MAX_PREVIEW_HEIGHT_PX = 3600
    private const val MAX_QUESTION_CHARS = 500
    private const val MAX_CODE_CHARS = 8000
    private const val LONG_REPLY_CHAR_THRESHOLD = 900
    private const val LONG_REPLY_LINE_THRESHOLD = 22
    private const val DIGEST_TARGET_CHARS = 1150
    private const val DIGEST_RESERVE_TAIL_CHARS = 280
    private const val DIGEST_MAX_CODE_LINES = 5
    private const val DIGEST_MAX_CODE_CHARS = 260
    private const val DIGEST_MAX_TABLE_ROWS = 4
    private const val DIGEST_MAX_BULLETS_PER_SECTION = 3

    private val HEADING_RE = Regex("""^(#{1,6})\s+(.+?)\s*$""")
    private val BULLET_RE = Regex("""^\s*(?:[-*+]|(?:\d{1,3}[.)]))\s+(.+)$""")
    private val CONCLUSION_HINT_RE = Regex(
        """结论|总结|核心|要点|根因|修复|方案|改动|结果|验证|建议|下一步|对比|影响|收益|tl;dr|summary|conclusion|root cause|result|fix|takeaway""",
        RegexOption.IGNORE_CASE
    )
    private val SENTENCE_SPLIT_RE = Regex("""(?<=[。！？!?；;])\s*|(?<=\.)\s+(?=[A-Z\u4E00-\u9FFF])""")
    private val SENSITIVE_SECRET_RE = Regex(
        """-----BEGIN [^\r\n]*PRIVATE KEY-----|(?i)\bBearer\s+(?!\[已脱敏\])[A-Za-z0-9._~+/=-]{6,}|\bsk-(?!\[已脱敏\])[A-Za-z0-9_-]{8,}|\bghp_(?!\[已脱敏\])[A-Za-z0-9]{8,}|\bgho_(?!\[已脱敏\])[A-Za-z0-9]{8,}|\bgithub_pat_(?!\[已脱敏\])[A-Za-z0-9_]{8,}|\bAIza(?!\[已脱敏\])[0-9A-Za-z_-]{20,}|\bxox[baprs]-(?!\[已脱敏\])[0-9A-Za-z-]{10,}|\bAKIA[0-9A-Z]{16}\b|(?i)\b(?:password|passwd|token|api_?key|secret)['"]?\s*[:=]\s*['"]?(?!\[已脱敏\])[^\s'",;}]{4,}['"]?"""
    )
    private val REDACT_PEM_BLOCK_RE = Regex("""-----BEGIN [^\r\n]*PRIVATE KEY-----[\s\S]*?-----END [^\r\n]*PRIVATE KEY-----""")
    private val REDACT_PEM_HEAD_RE = Regex("""-----BEGIN [^\r\n]*PRIVATE KEY-----""")
    private val REDACT_BEARER_RE = Regex("""(?i)(\bBearer\s+)(?!\[已脱敏\])[A-Za-z0-9._~+/=-]{6,}""")
    private val REDACT_SK_RE = Regex("""\bsk-(?!\[已脱敏\])[A-Za-z0-9_-]{8,}""")
    private val REDACT_GHP_RE = Regex("""\bghp_(?!\[已脱敏\])[A-Za-z0-9]{8,}""")
    private val REDACT_GHO_RE = Regex("""\bgho_(?!\[已脱敏\])[A-Za-z0-9]{8,}""")
    private val REDACT_GH_PAT_RE = Regex("""\bgithub_pat_(?!\[已脱敏\])[A-Za-z0-9_]{8,}""")
    private val REDACT_AIZA_RE = Regex("""\bAIza(?!\[已脱敏\])[0-9A-Za-z_-]{20,}""")
    private val REDACT_XOX_RE = Regex("""\b(xox[baprs]-)(?!\[已脱敏\])[0-9A-Za-z-]{10,}""")
    private val REDACT_AKIA_RE = Regex("""\bAKIA[0-9A-Z]{16}\b""")
    private val REDACT_KV_RE = Regex("""(?i)(\b(?:password|passwd|token|api_?key|secret)['"]?\s*[:=]\s*['"]?)(?!\[已脱敏\])[^\s'",;}]{4,}(['"]?)""")

    fun redactSensitiveText(text: String): String {
        if (text.isEmpty()) return text
        var out = text
        out = REDACT_PEM_BLOCK_RE.replace(out, "[PRIVATE KEY 已脱敏]")
        out = REDACT_PEM_HEAD_RE.replace(out, "[PRIVATE KEY 已脱敏]")
        out = REDACT_BEARER_RE.replace(out, "$1[已脱敏]")
        out = REDACT_SK_RE.replace(out, "sk-[已脱敏]")
        out = REDACT_GHP_RE.replace(out, "ghp_[已脱敏]")
        out = REDACT_GHO_RE.replace(out, "gho_[已脱敏]")
        out = REDACT_GH_PAT_RE.replace(out, "github_pat_[已脱敏]")
        out = REDACT_AIZA_RE.replace(out, "AIza[已脱敏]")
        out = REDACT_XOX_RE.replace(out, "$1[已脱敏]")
        out = REDACT_AKIA_RE.replace(out, "AKIA[已脱敏]")
        out = REDACT_KV_RE.replace(out, "$1[已脱敏]$2")
        return out
    }

    private val shareFileSeq = AtomicInteger(0)

    enum class CardTheme(val prefValue: String) {
        LIGHT("light"),
        DARK("dark")
    }

    private enum class ContentMode {
        FULL,
        DIGEST,
        CUSTOM
    }

    data class SharePayload(
        val answerMarkdown: String,
        val questionText: String = "",
        val sessionTitle: String = "",
        val provider: String = "",
        val timestampLabel: String = ""
    )

    private data class DigestResult(
        val markdown: String,
        val originalChars: Int,
        val digestChars: Int,
        val wasCompacted: Boolean
    )

    private data class SelectableBlock(
        val id: Int,
        val kindLabel: String,
        val preview: String,
        val markdown: String,
        val isKeyPoint: Boolean
    )

    private data class ShareOptions(
        var theme: CardTheme,
        var includeQuestion: Boolean,
        var showHeader: Boolean = true,
        var showTitle: Boolean,
        var showFooter: Boolean,
        var contentMode: ContentMode = ContentMode.FULL,
        var customMarkdown: String = "",
        var digestNote: String = ""
    )

    private data class CardPalette(
        val isDark: Boolean,
        val canvasBgTop: Int,
        val canvasBgBottom: Int,
        val cardBg: Int,
        val cardBorder: Int,
        val headerBg: Int,
        val headerDivider: Int,
        val titleText: Int,
        val bodyText: Int,
        val secondaryText: Int,
        val mutedText: Int,
        val accent: Int,
        val accentText: Int,
        val questionBg: Int,
        val questionBorder: Int,
        val codeBg: Int,
        val codeBorder: Int,
        val codeHeaderBg: Int,
        val codeText: Int,
        val inlineCodeBg: Int,
        val tableBorder: Int,
        val tableHeaderBg: Int,
        val tableStripeBg: Int,
        val footerBg: Int,
        val footerDivider: Int,
        val qrPadBg: Int,
        val qrPadBorder: Int
    )

    private val LIGHT_PALETTE = CardPalette(
        isDark = false,
        canvasBgTop = Color.parseColor("#EEF2F7"),
        canvasBgBottom = Color.parseColor("#E7EEF5"),
        cardBg = Color.parseColor("#FFFFFF"),
        cardBorder = Color.parseColor("#E2E8F0"),
        headerBg = Color.parseColor("#FFFFFF"),
        headerDivider = Color.parseColor("#F1F5F9"),
        titleText = Color.parseColor("#0F172A"),
        bodyText = Color.parseColor("#1E293B"),
        secondaryText = Color.parseColor("#475569"),
        mutedText = Color.parseColor("#64748B"),
        accent = Color.parseColor("#10B981"),
        accentText = Color.parseColor("#059669"),
        questionBg = Color.parseColor("#F8FAFC"),
        questionBorder = Color.parseColor("#E2E8F0"),
        codeBg = Color.parseColor("#F8FAFC"),
        codeBorder = Color.parseColor("#E2E8F0"),
        codeHeaderBg = Color.parseColor("#F1F5F9"),
        codeText = Color.parseColor("#1E293B"),
        inlineCodeBg = Color.parseColor("#F1F5F9"),
        tableBorder = Color.parseColor("#E2E8F0"),
        tableHeaderBg = Color.parseColor("#F8FAFC"),
        tableStripeBg = Color.parseColor("#FAFBFD"),
        footerBg = Color.parseColor("#FAFBFD"),
        footerDivider = Color.parseColor("#CBD5E1"),
        qrPadBg = Color.parseColor("#FFFFFF"),
        qrPadBorder = Color.parseColor("#E2E8F0")
    )

    private val DARK_PALETTE = CardPalette(
        isDark = true,
        canvasBgTop = Color.parseColor("#080D1A"),
        canvasBgBottom = Color.parseColor("#0F172A"),
        cardBg = Color.parseColor("#131B2E"),
        cardBorder = Color.parseColor("#24324D"),
        headerBg = Color.parseColor("#0E1525"),
        headerDivider = Color.parseColor("#1E293B"),
        titleText = Color.parseColor("#F8FAFC"),
        bodyText = Color.parseColor("#E2E8F0"),
        secondaryText = Color.parseColor("#CBD5E1"),
        mutedText = Color.parseColor("#94A3B8"),
        accent = Color.parseColor("#10B981"),
        accentText = Color.parseColor("#34D399"),
        questionBg = Color.parseColor("#0F192E"),
        questionBorder = Color.parseColor("#1E293B"),
        codeBg = Color.parseColor("#0A101D"),
        codeBorder = Color.parseColor("#1E293B"),
        codeHeaderBg = Color.parseColor("#111A2E"),
        codeText = Color.parseColor("#E2E8F0"),
        inlineCodeBg = Color.parseColor("#1E293B"),
        tableBorder = Color.parseColor("#24324D"),
        tableHeaderBg = Color.parseColor("#0E1525"),
        tableStripeBg = Color.parseColor("#10182B"),
        footerBg = Color.parseColor("#0B1220"),
        footerDivider = Color.parseColor("#1E293B"),
        qrPadBg = Color.parseColor("#FFFFFF"),
        qrPadBorder = Color.parseColor("#FFFFFF")
    )

    private val qrCacheLock = Any()
    @Volatile
    private var cachedOfficialQr: Bitmap? = null

    fun showShareSheet(
        activity: Activity,
        scope: CoroutineScope,
        payload: SharePayload
    ) {
        if (activity.isFinishing || activity.isDestroyed) return
        val cleanAnswer = payload.answerMarkdown.trim()
        if (cleanAnswer.isEmpty()) {
            Toast.makeText(activity, "当前消息暂无可分享正文", Toast.LENGTH_SHORT).show()
            return
        }
        val normalized = payload.copy(
            answerMarkdown = cleanAnswer,
            questionText = payload.questionText.trim(),
            sessionTitle = payload.sessionTitle.trim(),
            provider = payload.provider.trim(),
            timestampLabel = payload.timestampLabel.trim()
        )

        val prefs = AgyChatApp.instance.prefs
        val defaultTheme = when (prefs.getString(PREF_KEY_CARD_THEME, "")) {
            CardTheme.DARK.prefValue -> CardTheme.DARK
            CardTheme.LIGHT.prefValue -> CardTheme.LIGHT
            else -> {
                val nightFlags = activity.resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK
                if (nightFlags == Configuration.UI_MODE_NIGHT_YES) CardTheme.DARK else CardTheme.LIGHT
            }
        }
        val hasQuestion = normalized.questionText.isNotEmpty()
        val hasTitle = normalized.sessionTitle.isNotEmpty()
        var digest = DigestResult(
            markdown = normalized.answerMarkdown,
            originalChars = normalized.answerMarkdown.length,
            digestChars = normalized.answerMarkdown.length,
            wasCompacted = false
        )
        val options = ShareOptions(
            theme = defaultTheme,
            includeQuestion = hasQuestion && prefs.getBoolean(PREF_KEY_INCLUDE_QUESTION, false),
            showHeader = prefs.getBoolean(PREF_KEY_SHOW_HEADER, true),
            showTitle = hasTitle && prefs.getBoolean(PREF_KEY_SHOW_TITLE, true),
            showFooter = prefs.getBoolean(PREF_KEY_SHOW_FOOTER, true),
            contentMode = ContentMode.FULL,
            digestNote = ""
        )

        var redactedQuestionOverride: String? = null

        fun resolveActivePayload(): SharePayload {
            val md = when (options.contentMode) {
                ContentMode.DIGEST -> if (digest.wasCompacted) digest.markdown else normalized.answerMarkdown
                ContentMode.CUSTOM -> options.customMarkdown.ifBlank { normalized.answerMarkdown }
                ContentMode.FULL -> normalized.answerMarkdown
            }
            val qText = redactedQuestionOverride ?: normalized.questionText
            return normalized.copy(answerMarkdown = md, questionText = qText)
        }

        val dp = activity.resources.displayMetrics.density
        val isNightUi = ThemeHelper.isNightMode(activity)
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        root.addView(
            ThemeHelper.createSheetHeader(
                activity,
                "分享消息卡片",
                "生成高清长图（带官网二维码）或纯文本"
            )
        )

        // Amber sensitive-credential warning banner (shown only when background regex scan hits)
        val secretBanner = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            background = GradientDrawable().apply {
                setColor(if (isNightUi) Color.argb(46, 245, 158, 11) else Color.parseColor("#FEF3C7"))
                cornerRadius = 11f * dp
                setStroke(
                    (1 * dp).toInt().coerceAtLeast(1),
                    if (isNightUi) Color.argb(120, 251, 191, 36) else Color.parseColor("#F59E0B")
                )
            }
            setPadding((11 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
            visibility = View.GONE
        }
        val tvSecretWarn = TextView(activity).apply {
            text = "⚠ 检测到可能含密钥/Token，建议先脱敏再分享"
            textSize = 12f
            setTextColor(if (isNightUi) Color.parseColor("#FCD34D") else Color.parseColor("#B45309"))
        }
        val btnSecretRedact = TextView(activity).apply {
            text = "一键脱敏"
            textSize = 11.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(if (isNightUi) Color.parseColor("#FEF3C7") else Color.parseColor("#92400E"))
            background = GradientDrawable().apply {
                setColor(if (isNightUi) Color.argb(72, 245, 158, 11) else Color.argb(45, 217, 119, 6))
                cornerRadius = 8f * dp
            }
            setPadding((9 * dp).toInt(), (4 * dp).toInt(), (9 * dp).toInt(), (4 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        secretBanner.addView(
            tvSecretWarn,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (8 * dp).toInt()
            }
        )
        secretBanner.addView(btnSecretRedact)
        root.addView(
            secretBanner,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (8 * dp).toInt()
            }
        )

        // Preview frame sized snugly up to maxPreviewH
        val previewFrame = FrameLayout(activity).apply {
            background = GradientDrawable().apply {
                setColor(ContextCompat.getColor(activity, R.color.bg_card_tool))
                cornerRadius = 14f * dp
                setStroke((1 * dp).toInt().coerceAtLeast(1), ContextCompat.getColor(activity, R.color.border_subtle))
            }
            clipToOutline = true
            minimumHeight = (160 * dp).toInt()
        }
        val maxPreviewH = (activity.resources.displayMetrics.heightPixels * 0.44f).toInt()
            .coerceIn((220 * dp).toInt(), (420 * dp).toInt())

        val ivPreview = ImageView(activity).apply {
            adjustViewBounds = true
            scaleType = ImageView.ScaleType.FIT_CENTER
        }
        val previewScroll = MaxHeightScrollView(activity, maxPreviewH).apply {
            isVerticalScrollBarEnabled = true
            addView(
                ivPreview,
                FrameLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                )
            )
        }
        val normalMetaBgColor = Color.argb(175, 15, 23, 42)
        val warnMetaBgColor = Color.argb(220, 180, 83, 9)
        val tvPreviewMeta = TextView(activity).apply {
            textSize = 11f
            setTextColor(Color.WHITE)
            background = GradientDrawable().apply {
                setColor(normalMetaBgColor)
                cornerRadius = 10f * dp
            }
            setPadding((9 * dp).toInt(), (4 * dp).toInt(), (9 * dp).toInt(), (4 * dp).toInt())
            text = "正在生成预览..."
            visibility = View.VISIBLE
        }
        val pbWorking = ProgressBar(activity).apply {
            isIndeterminate = true
            visibility = View.VISIBLE
        }
        previewFrame.addView(
            previewScroll,
            FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        previewFrame.addView(
            tvPreviewMeta,
            FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT,
                ViewGroup.LayoutParams.WRAP_CONTENT,
                Gravity.TOP or Gravity.END
            ).apply {
                topMargin = (8 * dp).toInt()
                marginEnd = (8 * dp).toInt()
            }
        )
        previewFrame.addView(
            pbWorking,
            FrameLayout.LayoutParams((32 * dp).toInt(), (32 * dp).toInt(), Gravity.CENTER)
        )
        root.addView(
            previewFrame,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )

        // Option chips row
        val chipScroll = HorizontalScrollView(activity).apply {
            isHorizontalScrollBarEnabled = false
        }
        val chipRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (2 * dp).toInt(), 0, (10 * dp).toInt())
        }
        chipScroll.addView(chipRow)
        root.addView(chipScroll)

        fun styleChip(tv: TextView, selected: Boolean) {
            tv.setBackgroundResource(if (selected) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
            tv.setTextColor(
                ContextCompat.getColor(
                    activity,
                    if (selected) R.color.accent_blue_text else R.color.text_secondary
                )
            )
        }

        fun makeChip(label: String): TextView = TextView(activity).apply {
            text = label
            textSize = 12f
            maxLines = 1
            setPadding((11 * dp).toInt(), (6 * dp).toInt(), (11 * dp).toInt(), (6 * dp).toInt())
            isClickable = true
            isFocusable = true
        }

        fun addChipView(tv: TextView) {
            chipRow.addView(
                tv,
                LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.WRAP_CONTENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply { marginEnd = (7 * dp).toInt() }
            )
        }

        val chipDigest = makeChip("精简要点").apply { visibility = View.GONE }
        val chipExcerpt = makeChip("节选/编辑")
        val chipLight = makeChip("浅色")
        val chipDark = makeChip("深色")
        val chipQuestion = if (hasQuestion) makeChip("附带提问") else null
        val chipHeader = makeChip("显示顶栏")
        val chipTitle = if (hasTitle) makeChip("显示标题") else null
        val chipFooter = makeChip("官网二维码")

        addChipView(chipDigest)
        addChipView(chipExcerpt)
        addChipView(chipLight)
        addChipView(chipDark)
        chipQuestion?.let { addChipView(it) }
        addChipView(chipHeader)
        chipTitle?.let { addChipView(it) }
        addChipView(chipFooter)

        var isReady = false
        var isExporting = false
        var sheetDismissed = false
        var openingExcerptSheet = false
        var initJob: Job? = null
        var previewJob: Job? = null
        var exportJob: Job? = null
        var excerptSelectedIds: MutableSet<Int>? = null
        var activeExcerptSheet: BottomSheetDialog? = null

        fun updateChipStyles() {
            styleChip(chipDigest, options.contentMode == ContentMode.DIGEST)
            styleChip(chipExcerpt, options.contentMode == ContentMode.CUSTOM)
            styleChip(chipLight, options.theme == CardTheme.LIGHT)
            styleChip(chipDark, options.theme == CardTheme.DARK)
            chipQuestion?.let { styleChip(it, options.includeQuestion) }
            styleChip(chipHeader, options.showHeader)
            chipTitle?.let {
                it.visibility = if (options.showHeader) View.VISIBLE else View.GONE
                styleChip(it, options.showTitle)
            }
            styleChip(chipFooter, options.showFooter)
        }

        fun schedulePreviewRender(debounceMs: Long = 0L) {
            if (sheetDismissed || activity.isFinishing || activity.isDestroyed) return
            updateChipStyles()
            previewJob?.cancel()
            previewJob = scope.launch {
                try {
                    if (debounceMs > 0L) {
                        delay(debounceMs)
                    }
                    if (sheetDismissed || activity.isFinishing || activity.isDestroyed || isExporting) return@launch
                    pbWorking.visibility = View.VISIBLE
                    val activePayload = resolveActivePayload()
                    val snapOptions = options.copy()
                    val (segments, qrBmp, hasSecret) = withContext(Dispatchers.Default) {
                        val segs = MarkdownRichSegmenter.splitSegments(activePayload.answerMarkdown)
                        val qr = if (snapOptions.showFooter) getOrCreateOfficialQrBitmap() else null
                        val secret = containsSensitiveSecret(activePayload, snapOptions.includeQuestion)
                        Triple(segs, qr, secret)
                    }
                    if (sheetDismissed || activity.isFinishing || activity.isDestroyed || isExporting) return@launch
                    secretBanner.visibility = if (hasSecret) View.VISIBLE else View.GONE
                    val rendered = runCatching {
                        renderPreviewBitmap(activity, activePayload, snapOptions, segments, qrBmp)
                    }.onFailure { err ->
                        Toast.makeText(activity, "生成预览失败：${err.message ?: "渲染异常"}", Toast.LENGTH_SHORT).show()
                    }.getOrNull()
                    if (rendered != null && !sheetDismissed && !activity.isFinishing && !activity.isDestroyed && !isExporting) {
                        // Disconnect previous reference cleanly and let GC/NativeAllocationRegistry reclaim it
                        // instead of synchronous recycle(), avoiding hardware RenderThread draw races.
                        ivPreview.setImageBitmap(rendered.bitmap)
                        previewScroll.scrollTo(0, 0)
                        val metaLabel = when {
                            rendered.truncatedForExport ->
                                "超长将截断至前 ${rendered.maxPages} 页，建议改用精简要点或分享文本"
                            rendered.pageCount > 1 && snapOptions.contentMode == ContentMode.DIGEST ->
                                "已摘取要点 · 导出 ${rendered.pageCount} 张"
                            rendered.pageCount > 1 && digest.wasCompacted ->
                                "较长内容 · 导出分页 ${rendered.pageCount} 张（可切精简要点）"
                            rendered.pageCount > 1 ->
                                "较长内容 · 导出自动分页 ${rendered.pageCount} 张"
                            snapOptions.contentMode == ContentMode.DIGEST && digest.wasCompacted ->
                                "已摘取要点 · 原文 ${digest.originalChars} 字"
                            snapOptions.contentMode == ContentMode.CUSTOM ->
                                "已自选节选内容"
                            rendered.truncatedForPreview ->
                                "预览已截取前段 · 导出为完整长图"
                            else -> ""
                        }
                        if (metaLabel.isNotEmpty()) {
                            (tvPreviewMeta.background as? GradientDrawable)?.setColor(
                                if (rendered.truncatedForExport) warnMetaBgColor else normalMetaBgColor
                            )
                            tvPreviewMeta.text = metaLabel
                            tvPreviewMeta.visibility = View.VISIBLE
                        } else {
                            tvPreviewMeta.visibility = View.GONE
                        }
                    }
                } catch (ce: CancellationException) {
                    throw ce
                } finally {
                    if (!isExporting && !sheetDismissed && !activity.isFinishing && !activity.isDestroyed) {
                        pbWorking.visibility = View.GONE
                    }
                }
            }
        }

        fun openExcerptEditor(openInFreeEditTab: Boolean) {
            if (!isReady || isExporting || sheetDismissed || openingExcerptSheet || activeExcerptSheet?.isShowing == true) {
                return
            }
            openingExcerptSheet = true
            val fromDigest = options.contentMode == ContentMode.DIGEST
            val isCustomFreeText = options.contentMode == ContentMode.CUSTOM && excerptSelectedIds == null
            val currentMd = resolveActivePayload().answerMarkdown
            scope.launch {
                try {
                    val blocks = withContext(Dispatchers.Default) {
                        parseSelectableBlocks(normalized.answerMarkdown)
                    }
                    if (sheetDismissed || activity.isFinishing || activity.isDestroyed) return@launch
                    activeExcerptSheet = showExcerptEditorSheet(
                        activity = activity,
                        blocks = blocks,
                        currentMarkdown = currentMd,
                        initialSelectedIds = excerptSelectedIds,
                        isCustomFreeText = isCustomFreeText,
                        fromDigestMode = fromDigest,
                        openInFreeEditTab = openInFreeEditTab,
                        onApply = { selectedText, selectedIds ->
                            excerptSelectedIds = selectedIds
                            options.customMarkdown = selectedText
                            options.contentMode = ContentMode.CUSTOM
                            schedulePreviewRender(debounceMs = 0L)
                        },
                        onResetFull = {
                            excerptSelectedIds = null
                            options.customMarkdown = ""
                            options.contentMode = ContentMode.FULL
                            schedulePreviewRender(debounceMs = 0L)
                        },
                        onDismissed = {
                            activeExcerptSheet = null
                        }
                    )
                } finally {
                    openingExcerptSheet = false
                }
            }
        }

        btnSecretRedact.setOnClickListener {
            if (!isReady || isExporting || sheetDismissed) return@setOnClickListener
            val active = resolveActivePayload()
            val redactedAnswer = redactSensitiveText(active.answerMarkdown)
            val answerChanged = redactedAnswer != active.answerMarkdown
            var questionChanged = false
            if (options.includeQuestion && active.questionText.isNotBlank()) {
                val redactedQ = redactSensitiveText(active.questionText)
                if (redactedQ != active.questionText) {
                    redactedQuestionOverride = redactedQ
                    questionChanged = true
                }
            }
            if (answerChanged) {
                excerptSelectedIds = null
                options.customMarkdown = redactedAnswer
                options.contentMode = ContentMode.CUSTOM
            }
            if (answerChanged || questionChanged) {
                schedulePreviewRender(debounceMs = 0L)
                Toast.makeText(activity, "已自动脱敏敏感凭据，可点「节选/编辑」微调", Toast.LENGTH_SHORT).show()
            } else {
                openExcerptEditor(openInFreeEditTab = true)
            }
        }

        chipDigest.setOnClickListener {
            if (isReady && !isExporting && digest.wasCompacted) {
                options.contentMode = if (options.contentMode == ContentMode.DIGEST) {
                    ContentMode.FULL
                } else {
                    ContentMode.DIGEST
                }
                schedulePreviewRender(debounceMs = 80L)
            }
        }
        chipExcerpt.setOnClickListener {
            openExcerptEditor(openInFreeEditTab = false)
        }

        chipLight.setOnClickListener {
            if (isReady && options.theme != CardTheme.LIGHT && !isExporting) {
                options.theme = CardTheme.LIGHT
                prefs.edit().putString(PREF_KEY_CARD_THEME, CardTheme.LIGHT.prefValue).apply()
                schedulePreviewRender(debounceMs = 80L)
            }
        }
        chipDark.setOnClickListener {
            if (isReady && options.theme != CardTheme.DARK && !isExporting) {
                options.theme = CardTheme.DARK
                prefs.edit().putString(PREF_KEY_CARD_THEME, CardTheme.DARK.prefValue).apply()
                schedulePreviewRender(debounceMs = 80L)
            }
        }
        chipQuestion?.setOnClickListener {
            if (isReady && !isExporting) {
                options.includeQuestion = !options.includeQuestion
                prefs.edit().putBoolean(PREF_KEY_INCLUDE_QUESTION, options.includeQuestion).apply()
                schedulePreviewRender(debounceMs = 80L)
            }
        }
        chipHeader.setOnClickListener {
            if (isReady && !isExporting) {
                options.showHeader = !options.showHeader
                prefs.edit().putBoolean(PREF_KEY_SHOW_HEADER, options.showHeader).apply()
                schedulePreviewRender(debounceMs = 80L)
            }
        }
        chipTitle?.setOnClickListener {
            if (isReady && !isExporting) {
                options.showTitle = !options.showTitle
                prefs.edit().putBoolean(PREF_KEY_SHOW_TITLE, options.showTitle).apply()
                schedulePreviewRender(debounceMs = 80L)
            }
        }
        chipFooter.setOnClickListener {
            if (isReady && !isExporting) {
                options.showFooter = !options.showFooter
                prefs.edit().putBoolean(PREF_KEY_SHOW_FOOTER, options.showFooter).apply()
                schedulePreviewRender(debounceMs = 80L)
            }
        }

        // Bottom actions row
        val actionRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (2 * dp).toInt(), 0, 0)
        }
        lateinit var btnShareImg: MaterialButton
        lateinit var btnSaveAlbum: MaterialButton
        lateinit var btnShareText: MaterialButton

        fun setButtonsEnabled(enabled: Boolean) {
            btnShareImg.isEnabled = enabled
            btnSaveAlbum.isEnabled = enabled
            btnShareText.isEnabled = enabled
            pbWorking.visibility = if (enabled) View.GONE else View.VISIBLE
        }

        btnShareImg = MaterialButton(activity).apply {
            text = "分享图片"
            textSize = 13f
            isEnabled = false
            setOnClickListener {
                if (!isReady || isExporting) return@setOnClickListener
                isExporting = true
                previewJob?.cancel()
                previewJob = null
                ivPreview.setImageDrawable(null)
                setButtonsEnabled(false)
                exportJob = scope.launch {
                    var succeeded = false
                    try {
                        // Allow the loading indicator to render and GC to reclaim preview bitmap before full export.
                        yield()
                        if (sheetDismissed || activity.isFinishing || activity.isDestroyed) return@launch
                        val activePayload = resolveActivePayload()
                        val snapOptions = options.copy()
                        val uris = renderAndWriteShareCacheStreaming(activity, activePayload, snapOptions)
                        if (sheetDismissed || activity.isFinishing || activity.isDestroyed) return@launch
                        succeeded = true
                        launchImageShareIntent(activity, uris)
                        sheet.dismiss()
                    } catch (ce: CancellationException) {
                        throw ce
                    } catch (t: Throwable) {
                        if (!sheetDismissed && !activity.isFinishing && !activity.isDestroyed) {
                            Toast.makeText(activity, "分享图片失败：${t.message}", Toast.LENGTH_LONG).show()
                        }
                    } finally {
                        isExporting = false
                        exportJob = null
                        if (!succeeded && !sheetDismissed && !activity.isFinishing && !activity.isDestroyed) {
                            setButtonsEnabled(true)
                            schedulePreviewRender(debounceMs = 0L)
                        }
                    }
                }
            }
        }

        btnSaveAlbum = MaterialButton(
            activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "存相册"
            textSize = 12.5f
            isEnabled = false
            setOnClickListener {
                if (!isReady || isExporting) return@setOnClickListener
                isExporting = true
                previewJob?.cancel()
                previewJob = null
                ivPreview.setImageDrawable(null)
                setButtonsEnabled(false)
                exportJob = scope.launch {
                    var succeeded = false
                    try {
                        yield()
                        if (sheetDismissed || activity.isFinishing || activity.isDestroyed) return@launch
                        val activePayload = resolveActivePayload()
                        val snapOptions = options.copy()
                        val savedDesc = renderAndSaveToGalleryStreaming(activity, activePayload, snapOptions)
                        if (!sheetDismissed && !activity.isFinishing && !activity.isDestroyed) {
                            succeeded = true
                            Toast.makeText(activity, savedDesc, Toast.LENGTH_LONG).show()
                            sheet.dismiss()
                        }
                    } catch (ce: CancellationException) {
                        throw ce
                    } catch (t: Throwable) {
                        if (!sheetDismissed && !activity.isFinishing && !activity.isDestroyed) {
                            Toast.makeText(activity, "保存相册失败：${t.message}", Toast.LENGTH_LONG).show()
                        }
                    } finally {
                        isExporting = false
                        exportJob = null
                        if (!succeeded && !sheetDismissed && !activity.isFinishing && !activity.isDestroyed) {
                            setButtonsEnabled(true)
                            schedulePreviewRender(debounceMs = 0L)
                        }
                    }
                }
            }
        }

        btnShareText = MaterialButton(
            activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "分享文本"
            textSize = 12.5f
            isEnabled = false
            setOnClickListener {
                if (!isReady || isExporting) return@setOnClickListener
                val textBody = buildSharePlainText(resolveActivePayload(), options)
                val intent = Intent(Intent.ACTION_SEND).apply {
                    type = "text/plain"
                    putExtra(Intent.EXTRA_TEXT, textBody)
                    if (options.showHeader && options.showTitle && normalized.sessionTitle.isNotBlank()) {
                        putExtra(Intent.EXTRA_SUBJECT, normalized.sessionTitle)
                    }
                }
                try {
                    activity.startActivity(Intent.createChooser(intent, "分享对话内容"))
                    sheet.dismiss()
                } catch (t: Throwable) {
                    Toast.makeText(activity, "无法打开系统分享：${t.message}", Toast.LENGTH_LONG).show()
                }
            }
        }

        actionRow.addView(
            btnShareImg,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.35f).apply {
                marginEnd = (7 * dp).toInt()
            }
        )
        actionRow.addView(
            btnSaveAlbum,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (7 * dp).toInt()
            }
        )
        actionRow.addView(
            btnShareText,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        root.addView(actionRow)

        val lifecycleOwner = activity as? LifecycleOwner
        val destroyObserver = object : DefaultLifecycleObserver {
            override fun onDestroy(owner: LifecycleOwner) {
                sheetDismissed = true
                initJob?.cancel()
                previewJob?.cancel()
                exportJob?.cancel()
                activeExcerptSheet?.let { sub ->
                    if (sub.isShowing) runCatching { sub.dismiss() }
                }
                activeExcerptSheet = null
                if (sheet.isShowing) {
                    runCatching { sheet.dismiss() }
                }
            }
        }
        lifecycleOwner?.lifecycle?.addObserver(destroyObserver)

        sheet.setOnDismissListener {
            sheetDismissed = true
            initJob?.cancel()
            initJob = null
            previewJob?.cancel()
            previewJob = null
            exportJob?.cancel()
            exportJob = null
            activeExcerptSheet?.let { sub ->
                if (sub.isShowing) runCatching { sub.dismiss() }
            }
            activeExcerptSheet = null
            lifecycleOwner?.lifecycle?.removeObserver(destroyObserver)
            ivPreview.setImageDrawable(null)
        }
        updateChipStyles()
        sheet.setContentView(root)
        sheet.show()

        // Compute digest, long-reply check, QR pre-warm, and sensitive-secret scan off the Main thread.
        initJob = scope.launch {
            val (computedDigest, autoDigest) = withContext(Dispatchers.Default) {
                val d = buildDigestMarkdown(normalized.answerMarkdown)
                val auto = d.wasCompacted && isLongReply(normalized.answerMarkdown)
                if (options.showFooter) {
                    getOrCreateOfficialQrBitmap()
                }
                d to auto
            }
            if (sheetDismissed || activity.isFinishing || activity.isDestroyed) return@launch
            digest = computedDigest
            options.contentMode = if (autoDigest) ContentMode.DIGEST else ContentMode.FULL
            options.digestNote = if (computedDigest.wasCompacted) {
                "已智能摘取核心要点 · 原文 ${computedDigest.originalChars} 字"
            } else {
                ""
            }
            chipDigest.visibility = if (computedDigest.wasCompacted) View.VISIBLE else View.GONE
            isReady = true
            setButtonsEnabled(true)
            schedulePreviewRender(debounceMs = 0L)
        }
    }

    private fun containsSensitiveSecret(payload: SharePayload, includeQuestion: Boolean): Boolean {
        if (SENSITIVE_SECRET_RE.containsMatchIn(payload.answerMarkdown)) return true
        if (includeQuestion && payload.questionText.isNotBlank() &&
            SENSITIVE_SECRET_RE.containsMatchIn(payload.questionText)
        ) return true
        return false
    }

    private fun buildSharePlainText(payload: SharePayload, options: ShareOptions): String = buildString {
        if (options.showHeader && options.showTitle && payload.sessionTitle.isNotBlank()) {
            append(payload.sessionTitle).append("\n\n")
        }
        if (options.includeQuestion && payload.questionText.isNotBlank()) {
            append("【提问】\n").append(payload.questionText).append("\n\n【结论】\n")
        }
        append(payload.answerMarkdown)
        if (options.showFooter) {
            append("\n\n— 来自 iFlyTerm（手机直连电脑 AI 终端）· $OFFICIAL_WEBSITE_URL")
        }
    }

    // =========================================================================
    // Off-screen Card Rendering (1080px fixed-width publication layout)
    // =========================================================================

    private data class PreviewRenderResult(
        val bitmap: Bitmap,
        val pageCount: Int,
        val truncatedForPreview: Boolean,
        val truncatedForExport: Boolean,
        val maxPages: Int
    )

    private data class MeasuredCard(
        val view: View,
        val palette: CardPalette,
        val totalHeight: Int,
        val pageSlices: List<Pair<Int, Int>>,
        val maxPages: Int,
        val truncated: Boolean
    ) {
        val pageCount: Int get() = pageSlices.size
    }

    private fun u(logicalDp: Float): Int = (logicalDp * UNIT_PX).roundToInt()

    private fun effectiveMaxPages(context: Context): Int {
        val am = context.getSystemService(Context.ACTIVITY_SERVICE) as? ActivityManager
        val memClassMb = am?.memoryClass ?: 256
        return when {
            memClassMb <= 128 -> 3
            memClassMb <= 192 -> 4
            else -> MAX_PAGES
        }
    }

    private fun collectSafeCutYPositions(root: View, totalHeight: Int): IntArray {
        val cuts = ArrayList<Int>(64)
        fun walk(v: View, offsetY: Int, depth: Int) {
            val topY = offsetY + v.top
            val bottomY = offsetY + v.bottom
            if (depth in 1..4) {
                if (topY in 1 until totalHeight) cuts.add(topY)
                if (bottomY in 1 until totalHeight) cuts.add(bottomY)
            }
            if (v is TextView) {
                val layout = v.layout
                if (layout != null && layout.lineCount > 1) {
                    val contentTop = topY + v.totalPaddingTop
                    for (line in 0 until layout.lineCount) {
                        val lt = contentTop + layout.getLineTop(line)
                        val lb = contentTop + layout.getLineBottom(line)
                        if (lt in 1 until totalHeight) cuts.add(lt)
                        if (lb in 1 until totalHeight) cuts.add(lb)
                    }
                }
            } else if (v is ViewGroup) {
                for (i in 0 until v.childCount) {
                    walk(v.getChildAt(i), topY, depth + 1)
                }
            }
        }
        walk(root, 0, 0)
        cuts.sort()
        val dedup = ArrayList<Int>(cuts.size)
        var prev = -1
        for (y in cuts) {
            if (y != prev) {
                dedup.add(y)
                prev = y
            }
        }
        return dedup.toIntArray()
    }

    private fun computeSmartPageSlices(
        root: View,
        totalHeight: Int,
        maxPages: Int
    ): Pair<List<Pair<Int, Int>>, Boolean> {
        if (totalHeight <= MAX_SINGLE_HEIGHT_PX) {
            return listOf(0 to totalHeight) to false
        }
        val candidates = collectSafeCutYPositions(root, totalHeight)
        val minStep = (PAGE_SLICE_HEIGHT_PX * 0.45f).roundToInt()
        val slices = ArrayList<Pair<Int, Int>>(maxPages)
        var cursor = 0
        while (cursor < totalHeight && slices.size < maxPages) {
            val remaining = totalHeight - cursor
            if (remaining <= PAGE_SLICE_HEIGHT_PX) {
                slices.add(cursor to totalHeight)
                cursor = totalHeight
                break
            }
            val idealCut = cursor + PAGE_SLICE_HEIGHT_PX
            val minAcceptable = cursor + minStep
            var bestCut = -1
            // Binary search for largest candidate <= idealCut
            var lo = 0
            var hi = candidates.size - 1
            while (lo <= hi) {
                val mid = (lo + hi) ushr 1
                val v = candidates[mid]
                if (v <= idealCut) {
                    bestCut = v
                    lo = mid + 1
                } else {
                    hi = mid - 1
                }
            }
            val nextCut = if (bestCut >= minAcceptable) bestCut else idealCut
            slices.add(cursor to nextCut)
            cursor = nextCut
        }
        return slices to (cursor < totalHeight)
    }

    private fun buildMeasuredCard(
        context: Context,
        payload: SharePayload,
        options: ShareOptions,
        preSplitSegments: List<MarkdownRichSegmenter.Segment>,
        prebuiltQr: Bitmap?
    ): MeasuredCard {
        val palette = if (options.theme == CardTheme.DARK) DARK_PALETTE else LIGHT_PALETTE
        val root = buildCardView(context, payload, options, palette, preSplitSegments, prebuiltQr)
        val widthSpec = View.MeasureSpec.makeMeasureSpec(CARD_WIDTH_PX, View.MeasureSpec.EXACTLY)
        val heightSpec = View.MeasureSpec.makeMeasureSpec(0, View.MeasureSpec.UNSPECIFIED)
        root.measure(widthSpec, heightSpec)
        val totalH = root.measuredHeight.coerceAtLeast(u(88f))
        root.layout(0, 0, CARD_WIDTH_PX, totalH)

        val maxPages = effectiveMaxPages(context)
        val (slices, truncated) = computeSmartPageSlices(root, totalH, maxPages)
        return MeasuredCard(
            view = root,
            palette = palette,
            totalHeight = totalH,
            pageSlices = slices,
            maxPages = maxPages,
            truncated = truncated
        )
    }

    private fun renderPreviewBitmap(
        context: Context,
        payload: SharePayload,
        options: ShareOptions,
        preSplitSegments: List<MarkdownRichSegmenter.Segment>,
        prebuiltQr: Bitmap?
    ): PreviewRenderResult {
        val measured = buildMeasuredCard(context, payload, options, preSplitSegments, prebuiltQr)
        val previewH = min(measured.totalHeight, MAX_PREVIEW_HEIGHT_PX)
        val scale = 0.65f // ~702px wide preview: crisp on phone yet lightweight in memory
        val outW = (CARD_WIDTH_PX * scale).roundToInt().coerceAtLeast(1)
        val outH = (previewH * scale).roundToInt().coerceAtLeast(1)
        val bmp = Bitmap.createBitmap(outW, outH, Bitmap.Config.RGB_565)
        try {
            val canvas = Canvas(bmp)
            canvas.drawColor(measured.palette.canvasBgTop)
            canvas.scale(scale, scale)
            measured.view.draw(canvas)
        } catch (t: Throwable) {
            if (!bmp.isRecycled) bmp.recycle()
            throw t
        }
        return PreviewRenderResult(
            bitmap = bmp,
            pageCount = measured.pageCount,
            truncatedForPreview = measured.totalHeight > MAX_PREVIEW_HEIGHT_PX,
            truncatedForExport = measured.truncated,
            maxPages = measured.maxPages
        )
    }

    /**
     * Renders a single page slice on the Main thread using RGB_565 (half memory, opaque card canvas)
     * so callers can compress & write one page at a time and immediately recycle it (~14 MB peak).
     */
    private fun drawPageBitmap(measured: MeasuredCard, pageIdx: Int): Bitmap {
        if (measured.pageCount <= 1) {
            val bmp = Bitmap.createBitmap(CARD_WIDTH_PX, measured.totalHeight, Bitmap.Config.RGB_565)
            try {
                val canvas = Canvas(bmp)
                canvas.drawColor(measured.palette.canvasBgTop)
                measured.view.draw(canvas)
                return bmp
            } catch (t: Throwable) {
                if (!bmp.isRecycled) bmp.recycle()
                throw t
            }
        }

        val (sliceTop, sliceBottom) = measured.pageSlices[pageIdx]
        val sliceH = (sliceBottom - sliceTop).coerceAtLeast(1)
        val topPad = if (pageIdx > 0) u(18f) else 0
        val bottomPad = u(16f)
        val footerBarH = u(28f)
        val outH = topPad + sliceH + bottomPad + footerBarH
        val bmp = Bitmap.createBitmap(CARD_WIDTH_PX, outH, Bitmap.Config.RGB_565)
        try {
            val canvas = Canvas(bmp)
            canvas.drawColor(measured.palette.canvasBgBottom)
            canvas.save()
            canvas.clipRect(0, topPad, CARD_WIDTH_PX, topPad + sliceH)
            canvas.translate(0f, (topPad - sliceTop).toFloat())
            measured.view.draw(canvas)
            canvas.restore()

            val badgePaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
                color = measured.palette.mutedText
                textSize = 11f * UNIT_PX
                textAlign = Paint.Align.CENTER
            }
            val label = if (measured.truncated && pageIdx == measured.pageCount - 1) {
                "第 ${pageIdx + 1} / ${measured.pageCount} 页 · 内容过长已截断，完整内容请用「分享文本」"
            } else {
                "iFlyTerm · 第 ${pageIdx + 1} / ${measured.pageCount} 页"
            }
            canvas.drawText(
                label,
                CARD_WIDTH_PX / 2f,
                topPad + sliceH + bottomPad + (footerBarH * 0.45f),
                badgePaint
            )
            return bmp
        } catch (t: Throwable) {
            if (!bmp.isRecycled) bmp.recycle()
            throw t
        }
    }

    private fun buildCardMarkwon(context: Context, palette: CardPalette): Markwon {
        return Markwon.builder(context)
            .usePlugin(StrikethroughPlugin.create())
            .usePlugin(object : AbstractMarkwonPlugin() {
                override fun configureTheme(builder: MarkwonTheme.Builder) {
                    builder
                        .linkColor(palette.accentText)
                        .codeBackgroundColor(palette.inlineCodeBg)
                        .codeBlockBackgroundColor(palette.codeBg)
                        .codeTextColor(palette.codeText)
                        .codeBlockTextColor(palette.codeText)
                        .codeBlockMargin(u(10f))
                        .blockMargin(u(16f))
                        .bulletWidth(u(5f))
                        .blockQuoteColor(palette.accent)
                        .blockQuoteWidth(u(3f))
                        .thematicBreakColor(palette.tableBorder)
                        .headingBreakColor(palette.headerDivider)
                        .bulletListItemStrokeWidth(u(1.5f))
                        .listItemColor(palette.accent)
                }
            })
            .build()
    }

    private fun buildCardView(
        context: Context,
        payload: SharePayload,
        options: ShareOptions,
        palette: CardPalette,
        segments: List<MarkdownRichSegmenter.Segment>,
        prebuiltQr: Bitmap?
    ): View {
        val outer = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            background = GradientDrawable(
                GradientDrawable.Orientation.TL_BR,
                intArrayOf(palette.canvasBgTop, palette.canvasBgBottom)
            )
            setPadding(u(20f), u(24f), u(20f), u(24f))
        }

        val cardRadius = 20f * UNIT_PX
        val card = RoundedClipLinearLayout(context, cardRadius, palette.cardBg, palette.cardBorder, u(1f).coerceAtLeast(1)).apply {
            orientation = LinearLayout.VERTICAL
        }

        // 1. Header bar
        val hasHeaderContent = options.showHeader && (
            (options.showTitle && payload.sessionTitle.isNotBlank()) ||
                payload.provider.isNotBlank() ||
                payload.timestampLabel.isNotBlank() ||
                palette.isDark
            )
        if (hasHeaderContent) {
            val header = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setBackgroundColor(palette.headerBg)
                setPadding(u(22f), u(16f), u(22f), u(14f))
            }

            if (palette.isDark) {
                val dotsBox = LinearLayout(context).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                val dotColors = intArrayOf(
                    Color.argb(200, 239, 68, 68),
                    Color.argb(200, 245, 158, 11),
                    Color.argb(220, 16, 185, 129)
                )
                dotColors.forEachIndexed { idx, col ->
                    val dot = View(context).apply {
                        background = GradientDrawable().apply {
                            shape = GradientDrawable.OVAL
                            setColor(col)
                        }
                    }
                    dotsBox.addView(
                        dot,
                        LinearLayout.LayoutParams(u(8f), u(8f)).apply {
                            if (idx < dotColors.lastIndex) marginEnd = u(5f)
                        }
                    )
                }
                header.addView(
                    dotsBox,
                    LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.WRAP_CONTENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    ).apply { marginEnd = u(10f) }
                )
            }

            val provMeta = resolveProviderBadge(payload.provider, palette.isDark)
            if (provMeta != null) {
                val pill = TextView(context).apply {
                    text = provMeta.label
                    setTextSize(TypedValue.COMPLEX_UNIT_PX, 11f * UNIT_PX)
                    setTypeface(Typeface.DEFAULT_BOLD)
                    setTextColor(provMeta.textColor)
                    background = GradientDrawable().apply {
                        setColor(provMeta.bgColor)
                        cornerRadius = 6f * UNIT_PX
                        if (provMeta.borderColor != 0) {
                            setStroke(u(1f).coerceAtLeast(1), provMeta.borderColor)
                        }
                    }
                    setPadding(u(8f), u(3f), u(8f), u(3f))
                    includeFontPadding = false
                }
                header.addView(
                    pill,
                    LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.WRAP_CONTENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    ).apply { marginEnd = u(8f) }
                )
            }

            val tvTitle = TextView(context).apply {
                text = if (options.showTitle && payload.sessionTitle.isNotBlank()) {
                    payload.sessionTitle
                } else {
                    "AI 对话结论"
                }
                setTextSize(TypedValue.COMPLEX_UNIT_PX, 14.5f * UNIT_PX)
                setTypeface(Typeface.DEFAULT_BOLD)
                setTextColor(palette.titleText)
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
            }
            header.addView(
                tvTitle,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = u(8f)
                }
            )

            if (payload.timestampLabel.isNotBlank()) {
                val tvTime = TextView(context).apply {
                    text = payload.timestampLabel
                    setTextSize(TypedValue.COMPLEX_UNIT_PX, 11f * UNIT_PX)
                    setTextColor(palette.mutedText)
                    maxLines = 1
                }
                header.addView(tvTime)
            }

            card.addView(
                header,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
            card.addView(
                View(context).apply { setBackgroundColor(palette.headerDivider) },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, u(1f).coerceAtLeast(1))
            )
        }

        // 2. Body container
        val body = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            val topPad = if (hasHeaderContent) u(18f) else u(22f)
            setPadding(u(22f), topPad, u(22f), u(20f))
        }

        // Optional User Question block
        if (options.includeQuestion && payload.questionText.isNotBlank()) {
            val qTextClean = if (payload.questionText.length > MAX_QUESTION_CHARS) {
                payload.questionText.take(MAX_QUESTION_CHARS).trimEnd() + "…"
            } else {
                payload.questionText
            }
            val qOuter = RoundedClipLinearLayout(context, 10f * UNIT_PX, palette.questionBg, palette.questionBorder, u(1f).coerceAtLeast(1)).apply {
                orientation = LinearLayout.HORIZONTAL
            }
            val accentBar = View(context).apply {
                setBackgroundColor(palette.accent)
            }
            val qContent = LinearLayout(context).apply {
                orientation = LinearLayout.VERTICAL
                setPadding(u(12f), u(10f), u(14f), u(10f))
            }
            val tvQLabel = TextView(context).apply {
                text = "我的提问"
                setTextSize(TypedValue.COMPLEX_UNIT_PX, 11f * UNIT_PX)
                setTypeface(Typeface.DEFAULT_BOLD)
                setTextColor(palette.accentText)
            }
            val tvQBody = TextView(context).apply {
                text = qTextClean
                setTextSize(TypedValue.COMPLEX_UNIT_PX, 13.5f * UNIT_PX)
                setTextColor(palette.secondaryText)
                setLineSpacing(0f, 1.45f)
            }
            qContent.addView(tvQLabel)
            qContent.addView(
                tvQBody,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = u(4f)
                }
            )
            qOuter.addView(accentBar, LinearLayout.LayoutParams(u(3.5f), ViewGroup.LayoutParams.MATCH_PARENT))
            qOuter.addView(qContent, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            body.addView(
                qOuter,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = u(16f)
                }
            )
        }

        // Answer Markdown segments (pre-split on Dispatchers.Default)
        val cardMarkwon = buildCardMarkwon(context, palette)
        segments.forEachIndexed { idx, seg ->
            val topGap = if (idx == 0) 0 else u(10f)
            when (seg) {
                is MarkdownRichSegmenter.Segment.Prose -> {
                    val tv = TextView(context).apply {
                        setTextColor(palette.bodyText)
                        setTextSize(TypedValue.COMPLEX_UNIT_PX, 14f * UNIT_PX)
                        setLineSpacing(0f, 1.48f)
                    }
                    cardMarkwon.setMarkdown(tv, seg.markdown)
                    body.addView(
                        tv,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            topMargin = topGap
                        }
                    )
                }
                is MarkdownRichSegmenter.Segment.Code -> {
                    val codeView = buildCodeSegmentView(context, seg, palette)
                    body.addView(
                        codeView,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            topMargin = topGap
                        }
                    )
                }
                is MarkdownRichSegmenter.Segment.Table -> {
                    val tableView = buildTableSegmentView(context, seg, cardMarkwon, palette)
                    body.addView(
                        tableView,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            topMargin = topGap
                        }
                    )
                }
            }
        }

        if (options.contentMode == ContentMode.DIGEST && options.digestNote.isNotBlank()) {
            val tvDigestNote = TextView(context).apply {
                text = "✦ ${options.digestNote}"
                setTextSize(TypedValue.COMPLEX_UNIT_PX, 11f * UNIT_PX)
                setTextColor(palette.mutedText)
                background = GradientDrawable().apply {
                    setColor(palette.questionBg)
                    cornerRadius = 8f * UNIT_PX
                    setStroke(u(1f).coerceAtLeast(1), palette.questionBorder)
                }
                setPadding(u(10f), u(6f), u(10f), u(6f))
            }
            body.addView(
                tvDigestNote,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = u(14f)
                }
            )
        }

        card.addView(
            body,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // 3. Brand signature footer with QR code
        if (options.showFooter) {
            card.addView(
                DashedDividerView(context, palette.footerDivider, dashed = !palette.isDark),
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, u(1.5f).coerceAtLeast(1))
            )
            card.addView(
                buildFooterView(context, palette, prebuiltQr),
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
        }

        outer.addView(
            card,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        return outer
    }

    private fun buildCodeSegmentView(
        context: Context,
        seg: MarkdownRichSegmenter.Segment.Code,
        palette: CardPalette
    ): View {
        val box = RoundedClipLinearLayout(context, 10f * UNIT_PX, palette.codeBg, palette.codeBorder, u(1f).coerceAtLeast(1)).apply {
            orientation = LinearLayout.VERTICAL
        }
        val lang = seg.lang.trim()
        if (lang.isNotEmpty()) {
            val header = TextView(context).apply {
                text = lang.uppercase(Locale.US)
                setTextSize(TypedValue.COMPLEX_UNIT_PX, 10f * UNIT_PX)
                setTypeface(Typeface.MONOSPACE, Typeface.BOLD)
                setTextColor(palette.mutedText)
                setBackgroundColor(palette.codeHeaderBg)
                setPadding(u(12f), u(5f), u(12f), u(5f))
            }
            box.addView(header, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            box.addView(
                View(context).apply { setBackgroundColor(palette.codeBorder) },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, u(1f).coerceAtLeast(1))
            )
        }
        val safeCode = if (seg.code.length > MAX_CODE_CHARS) {
            seg.code.take(MAX_CODE_CHARS) + "\n…（代码较长已省略）"
        } else {
            seg.code
        }
        val tvCode = TextView(context).apply {
            text = safeCode
            typeface = Typeface.MONOSPACE
            setTextSize(TypedValue.COMPLEX_UNIT_PX, 11.5f * UNIT_PX)
            setTextColor(palette.codeText)
            setLineSpacing(0f, 1.42f)
            setPadding(u(12f), u(10f), u(12f), u(10f))
        }
        box.addView(tvCode, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        return box
    }

    private fun buildTableSegmentView(
        context: Context,
        table: MarkdownRichSegmenter.Segment.Table,
        markwon: Markwon,
        palette: CardPalette
    ): View {
        val colCount = table.headers.size
        val box = RoundedClipLinearLayout(context, 10f * UNIT_PX, palette.cardBg, palette.tableBorder, u(1f).coerceAtLeast(1)).apply {
            orientation = LinearLayout.VERTICAL
        }
        if (colCount <= 0) return box

        // For 5+ columns, render as stacked key-value cards so text never crushes into 1-char columns.
        if (colCount >= 5) {
            if (table.rows.isEmpty()) {
                val hdrSummary = table.headers.joinToString(" · ") {
                    MarkdownRichSegmenter.stripMarkdownForMeasure(it).ifBlank { "—" }
                }
                val tvEmpty = TextView(context).apply {
                    text = hdrSummary
                    setTextSize(TypedValue.COMPLEX_UNIT_PX, 12f * UNIT_PX)
                    setTypeface(Typeface.DEFAULT_BOLD)
                    setTextColor(palette.secondaryText)
                    setBackgroundColor(palette.tableHeaderBg)
                    setPadding(u(12f), u(9f), u(12f), u(9f))
                }
                box.addView(tvEmpty, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
                return box
            }
            table.rows.forEachIndexed { rIdx, row ->
                if (rIdx > 0) {
                    box.addView(
                        View(context).apply { setBackgroundColor(palette.tableBorder) },
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, u(1f).coerceAtLeast(1))
                    )
                }
                val itemBox = LinearLayout(context).apply {
                    orientation = LinearLayout.VERTICAL
                    setBackgroundColor(if (rIdx % 2 == 1) palette.tableStripeBg else palette.cardBg)
                    setPadding(u(12f), u(8f), u(12f), u(8f))
                }
                for (c in 0 until colCount) {
                    val colTitle = MarkdownRichSegmenter.stripMarkdownForMeasure(table.headers[c]).ifBlank { "列 ${c + 1}" }
                    val cellVal = row.getOrNull(c).orEmpty().trim()
                    val line = LinearLayout(context).apply {
                        orientation = LinearLayout.HORIZONTAL
                        setPadding(0, u(2f), 0, u(2f))
                    }
                    val tvK = TextView(context).apply {
                        text = colTitle
                        setTextSize(TypedValue.COMPLEX_UNIT_PX, 11.5f * UNIT_PX)
                        setTypeface(Typeface.DEFAULT_BOLD)
                        setTextColor(palette.mutedText)
                    }
                    val tvV = TextView(context).apply {
                        setTextSize(TypedValue.COMPLEX_UNIT_PX, 12f * UNIT_PX)
                        setTextColor(if (cellVal.isEmpty()) palette.mutedText else palette.bodyText)
                        setLineSpacing(0f, 1.35f)
                    }
                    if (cellVal.isNotEmpty()) {
                        markwon.setMarkdown(tvV, cellVal)
                    } else {
                        tvV.text = "—"
                    }
                    line.addView(tvK, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 0.36f).apply { marginEnd = u(8f) })
                    line.addView(tvV, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 0.64f))
                    itemBox.addView(line)
                }
                box.addView(itemBox, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            }
            return box
        }

        // 1..4 columns: clean proportional grid fitting 100% width with word wrap.
        val weights = FloatArray(colCount) { c ->
            var maxU = MarkdownRichSegmenter.displayUnits(MarkdownRichSegmenter.stripMarkdownForMeasure(table.headers[c]))
            for (r in table.rows) {
                val uLen = MarkdownRichSegmenter.displayUnits(MarkdownRichSegmenter.stripMarkdownForMeasure(r.getOrNull(c).orEmpty()))
                if (uLen > maxU) maxU = uLen
            }
            maxU.coerceIn(6f, 26f)
        }

        fun makeRow(cells: List<String>, isHeader: Boolean, striped: Boolean): LinearLayout {
            val rowView = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                setBackgroundColor(
                    when {
                        isHeader -> palette.tableHeaderBg
                        striped -> palette.tableStripeBg
                        else -> palette.cardBg
                    }
                )
            }
            for (c in 0 until colCount) {
                val cellTv = TextView(context).apply {
                    setTextSize(TypedValue.COMPLEX_UNIT_PX, (if (isHeader) 12f else 12.5f) * UNIT_PX)
                    if (isHeader) setTypeface(Typeface.DEFAULT_BOLD)
                    setTextColor(if (isHeader) palette.secondaryText else palette.bodyText)
                    setLineSpacing(0f, 1.35f)
                    setPadding(u(10f), u(8f), u(10f), u(8f))
                    gravity = when (table.alignments.getOrNull(c)) {
                        MarkdownRichSegmenter.ColAlign.CENTER -> Gravity.CENTER_HORIZONTAL
                        MarkdownRichSegmenter.ColAlign.RIGHT -> Gravity.END
                        else -> Gravity.START
                    }
                }
                val raw = cells.getOrNull(c).orEmpty().trim()
                if (raw.isNotEmpty()) {
                    markwon.setMarkdown(cellTv, raw)
                } else {
                    cellTv.text = if (isHeader) "" else "—"
                }
                rowView.addView(cellTv, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, weights[c]))
            }
            return rowView
        }

        box.addView(makeRow(table.headers, isHeader = true, striped = false))
        table.rows.forEachIndexed { rIdx, row ->
            box.addView(
                View(context).apply { setBackgroundColor(palette.tableBorder) },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, u(1f).coerceAtLeast(1))
            )
            box.addView(makeRow(row, isHeader = false, striped = rIdx % 2 == 1))
        }
        return box
    }

    private fun buildFooterView(context: Context, palette: CardPalette, prebuiltQr: Bitmap?): View {
        val footer = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setBackgroundColor(palette.footerBg)
            setPadding(u(22f), u(15f), u(22f), u(15f))
        }

        // Left: App Icon + Name + Tagline + Website
        val brandRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }

        val iconBox = RoundedClipLinearLayout(context, 11f * UNIT_PX, palette.accent, 0, 0).apply {
            orientation = LinearLayout.VERTICAL
        }
        val ivIcon = ImageView(context).apply {
            scaleType = ImageView.ScaleType.FIT_CENTER
            setImageDrawable(ContextCompat.getDrawable(context, R.drawable.ic_launcher_legacy))
        }
        iconBox.addView(ivIcon, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
        brandRow.addView(
            iconBox,
            LinearLayout.LayoutParams(u(44f), u(44f)).apply { marginEnd = u(12f) }
        )

        val textCol = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
        }
        val tvName = TextView(context).apply {
            text = "iFlyTerm"
            setTextSize(TypedValue.COMPLEX_UNIT_PX, 15f * UNIT_PX)
            setTypeface(Typeface.DEFAULT_BOLD)
            setTextColor(palette.titleText)
        }
        val tvSub = TextView(context).apply {
            text = if (palette.isDark) "随时随地掌控你的 AI 编码终端 · 扫码即用" else "手机直连电脑 AI 终端 · 扫码免费用"
            setTextSize(TypedValue.COMPLEX_UNIT_PX, 11.5f * UNIT_PX)
            setTextColor(palette.mutedText)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val tvUrl = TextView(context).apply {
            text = OFFICIAL_WEBSITE_DISPLAY
            setTextSize(TypedValue.COMPLEX_UNIT_PX, 11.5f * UNIT_PX)
            setTypeface(Typeface.DEFAULT_BOLD)
            setTextColor(palette.accentText)
        }
        textCol.addView(tvName)
        textCol.addView(
            tvSub,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = u(2f)
            }
        )
        textCol.addView(
            tvUrl,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = u(2f)
            }
        )
        brandRow.addView(textCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        footer.addView(
            brandRow,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = u(12f) }
        )

        // Right: crisp scannable QR code on white rounded pad with generous quiet zone
        val qrBitmap = prebuiltQr ?: cachedOfficialQr?.takeIf { !it.isRecycled }
        if (qrBitmap != null) {
            val qrPad = FrameLayout(context).apply {
                background = GradientDrawable().apply {
                    setColor(palette.qrPadBg)
                    cornerRadius = 10f * UNIT_PX
                    setStroke(u(1f).coerceAtLeast(1), palette.qrPadBorder)
                }
                setPadding(u(7f), u(7f), u(7f), u(7f))
            }
            val ivQr = ImageView(context).apply {
                scaleType = ImageView.ScaleType.FIT_CENTER
                setImageBitmap(qrBitmap)
            }
            qrPad.addView(ivQr, FrameLayout.LayoutParams(u(60f), u(60f)))
            footer.addView(qrPad, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        }

        return footer
    }

    private data class ProviderBadgeMeta(
        val label: String,
        val bgColor: Int,
        val textColor: Int,
        val borderColor: Int = 0
    )

    private fun resolveProviderBadge(provider: String, isDark: Boolean): ProviderBadgeMeta? {
        return when (provider.lowercase(Locale.US)) {
            "claude" -> if (isDark) {
                ProviderBadgeMeta("Claude", Color.argb(40, 245, 158, 11), Color.parseColor("#FBBF24"), Color.argb(72, 251, 191, 36))
            } else {
                ProviderBadgeMeta("Claude", Color.parseColor("#FEF3C7"), Color.parseColor("#B45309"))
            }
            "codex" -> if (isDark) {
                ProviderBadgeMeta("Codex", Color.argb(40, 34, 197, 94), Color.parseColor("#4ADE80"), Color.argb(72, 74, 222, 128))
            } else {
                ProviderBadgeMeta("Codex", Color.parseColor("#DCFCE7"), Color.parseColor("#15803D"))
            }
            "pi" -> if (isDark) {
                ProviderBadgeMeta("pi", Color.argb(44, 168, 85, 247), Color.parseColor("#C084FC"), Color.argb(72, 192, 132, 252))
            } else {
                ProviderBadgeMeta("pi", Color.parseColor("#F3E8FF"), Color.parseColor("#7E22CE"))
            }
            "agy-desktop" -> if (isDark) {
                ProviderBadgeMeta("Agy Desktop", Color.argb(42, 14, 165, 233), Color.parseColor("#38BDF8"), Color.argb(72, 56, 189, 248))
            } else {
                ProviderBadgeMeta("Agy Desktop", Color.parseColor("#E0F2FE"), Color.parseColor("#0369A1"))
            }
            "agy" -> if (isDark) {
                ProviderBadgeMeta("Agy", Color.argb(42, 14, 165, 233), Color.parseColor("#38BDF8"), Color.argb(72, 56, 189, 248))
            } else {
                ProviderBadgeMeta("Agy", Color.parseColor("#E0F2FE"), Color.parseColor("#0369A1"))
            }
            else -> null
        }
    }

    /**
     * Software-Canvas-safe rounded container that clips children with Canvas.clipPath
     * and draws its crisp 1px border on top so headers/footers never bleed over rounded corners.
     */
    private class RoundedClipLinearLayout(
        context: Context,
        private val cornerRadiusPx: Float,
        fillColor: Int,
        borderColor: Int,
        borderWidthPx: Int
    ) : LinearLayout(context) {
        private val clipPath = Path()
        private val rectF = RectF()
        private val fillPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            style = Paint.Style.FILL
            color = fillColor
        }
        private val borderPaint = if (borderColor != 0 && borderWidthPx > 0) {
            Paint(Paint.ANTI_ALIAS_FLAG).apply {
                style = Paint.Style.STROKE
                color = borderColor
                strokeWidth = borderWidthPx.toFloat()
            }
        } else null

        init {
            setWillNotDraw(false)
        }

        override fun dispatchDraw(canvas: Canvas) {
            val w = width.toFloat()
            val h = height.toFloat()
            if (w <= 0f || h <= 0f) {
                super.dispatchDraw(canvas)
                return
            }
            rectF.set(0f, 0f, w, h)
            clipPath.reset()
            clipPath.addRoundRect(rectF, cornerRadiusPx, cornerRadiusPx, Path.Direction.CW)
            val save = canvas.save()
            canvas.clipPath(clipPath)
            canvas.drawRect(rectF, fillPaint)
            super.dispatchDraw(canvas)
            canvas.restoreToCount(save)
            borderPaint?.let { bp ->
                if (w > bp.strokeWidth && h > bp.strokeWidth) {
                    val inset = bp.strokeWidth / 2f
                    val innerRadius = (cornerRadiusPx - inset).coerceAtLeast(0f)
                    rectF.set(inset, inset, w - inset, h - inset)
                    canvas.drawRoundRect(rectF, innerRadius, innerRadius, bp)
                }
            }
        }
    }

    private class DashedDividerView(
        context: Context,
        color: Int,
        private val dashed: Boolean
    ) : View(context) {
        private val paint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            this.color = color
            style = Paint.Style.STROKE
            strokeWidth = 1.2f * UNIT_PX
            if (dashed) {
                pathEffect = DashPathEffect(floatArrayOf(5f * UNIT_PX, 4f * UNIT_PX), 0f)
            }
        }
        private val path = Path()

        override fun onDraw(canvas: Canvas) {
            super.onDraw(canvas)
            val cy = height / 2f
            path.reset()
            path.moveTo(0f, cy)
            path.lineTo(width.toFloat(), cy)
            canvas.drawPath(path, paint)
        }
    }

    private fun getOrCreateOfficialQrBitmap(): Bitmap? {
        cachedOfficialQr?.takeIf { !it.isRecycled }?.let { return it }
        synchronized(qrCacheLock) {
            cachedOfficialQr?.takeIf { !it.isRecycled }?.let { return it }
            return runCatching {
                val size = 256
                val hints = EnumMap<EncodeHintType, Any>(EncodeHintType::class.java).apply {
                    put(EncodeHintType.CHARACTER_SET, "UTF-8")
                    put(EncodeHintType.ERROR_CORRECTION, ErrorCorrectionLevel.M)
                    put(EncodeHintType.MARGIN, 1)
                }
                val matrix = QRCodeWriter().encode(OFFICIAL_WEBSITE_URL, BarcodeFormat.QR_CODE, size, size, hints)
                val pixels = IntArray(size * size)
                val dark = Color.parseColor("#0F172A")
                val light = Color.WHITE
                for (y in 0 until size) {
                    val rowOffset = y * size
                    for (x in 0 until size) {
                        pixels[rowOffset + x] = if (matrix.get(x, y)) dark else light
                    }
                }
                Bitmap.createBitmap(size, size, Bitmap.Config.ARGB_8888).apply {
                    setPixels(pixels, 0, size, 0, 0, size, size)
                }
            }.getOrNull()?.also { cachedOfficialQr = it }
        }
    }

    // =========================================================================
    // Streaming Page Export to Share Cache (FileProvider) & Gallery (MediaStore)
    // =========================================================================

    private fun nextUniqueStamp(): String {
        val ts = SimpleDateFormat("yyyyMMdd_HHmmss_SSS", Locale.US).format(Date())
        val seq = shareFileSeq.incrementAndGet() and 0xFFFF
        return "${ts}_${seq}"
    }

    private suspend fun renderAndWriteShareCacheStreaming(
        context: Context,
        payload: SharePayload,
        options: ShareOptions
    ): List<Uri> {
        val (segments, qrBmp) = withContext(Dispatchers.Default) {
            val segs = MarkdownRichSegmenter.splitSegments(payload.answerMarkdown)
            val qr = if (options.showFooter) getOrCreateOfficialQrBitmap() else null
            segs to qr
        }
        val measured = buildMeasuredCard(context, payload, options, segments, qrBmp)
        val stamp = nextUniqueStamp()
        val authority = "${context.packageName}.fileprovider"
        val sharedDir = withContext(Dispatchers.IO) {
            File(context.cacheDir, "shared").apply {
                mkdirs()
                val cutoff = System.currentTimeMillis() - 60L * 60L * 1000L
                listFiles()?.forEach { f ->
                    if (f.isFile && f.name.startsWith("iflyterm_share_") && f.lastModified() < cutoff) {
                        runCatching { f.delete() }
                    }
                }
            }
        }
        val writtenFiles = ArrayList<File>(measured.pageCount)
        val uris = ArrayList<Uri>(measured.pageCount)
        try {
            for (idx in 0 until measured.pageCount) {
                if (idx > 0) yield()
                val bmp = drawPageBitmap(measured, idx)
                try {
                    val suffix = if (measured.pageCount > 1) "_p${idx + 1}" else ""
                    val file = File(sharedDir, "iflyterm_share_${stamp}${suffix}.png")
                    writtenFiles.add(file)
                    withContext(Dispatchers.IO) {
                        FileOutputStream(file).use { out ->
                            if (!bmp.compress(Bitmap.CompressFormat.PNG, 100, out)) {
                                throw IOException("PNG 编码失败")
                            }
                        }
                    }
                    uris.add(FileProvider.getUriForFile(context, authority, file))
                } finally {
                    if (!bmp.isRecycled) bmp.recycle()
                }
            }
            return uris
        } catch (t: Throwable) {
            withContext(Dispatchers.IO + NonCancellable) {
                writtenFiles.forEach { f -> runCatching { f.delete() } }
            }
            throw t
        }
    }

    private fun launchImageShareIntent(activity: Activity, uris: List<Uri>) {
        if (uris.isEmpty()) return
        val shareIntent = if (uris.size == 1) {
            Intent(Intent.ACTION_SEND).apply {
                type = "image/png"
                putExtra(Intent.EXTRA_STREAM, uris[0])
                clipData = ClipData.newUri(activity.contentResolver, "iFlyTerm Share", uris[0])
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
            }
        } else {
            val arrayList = ArrayList(uris)
            val clip = ClipData.newUri(activity.contentResolver, "iFlyTerm Share", arrayList[0]).apply {
                for (i in 1 until arrayList.size) {
                    addItem(ClipData.Item(arrayList[i]))
                }
            }
            Intent(Intent.ACTION_SEND_MULTIPLE).apply {
                type = "image/png"
                putParcelableArrayListExtra(Intent.EXTRA_STREAM, arrayList)
                clipData = clip
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
            }
        }
        val chooser = Intent.createChooser(shareIntent, "分享消息卡片").apply {
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }
        activity.startActivity(chooser)
    }

    private suspend fun renderAndSaveToGalleryStreaming(
        context: Context,
        payload: SharePayload,
        options: ShareOptions
    ): String {
        val (segments, qrBmp) = withContext(Dispatchers.Default) {
            val segs = MarkdownRichSegmenter.splitSegments(payload.answerMarkdown)
            val qr = if (options.showFooter) getOrCreateOfficialQrBitmap() else null
            segs to qr
        }
        val measured = buildMeasuredCard(context, payload, options, segments, qrBmp)
        val stamp = nextUniqueStamp()

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            val resolver = context.contentResolver
            val insertedUris = ArrayList<Uri>(measured.pageCount)
            try {
                for (idx in 0 until measured.pageCount) {
                    if (idx > 0) yield()
                    val bmp = drawPageBitmap(measured, idx)
                    try {
                        val suffix = if (measured.pageCount > 1) "_p${idx + 1}" else ""
                        val displayName = "iFlyTerm_${stamp}${suffix}.png"
                        val uri = withContext(Dispatchers.IO) {
                            val values = ContentValues().apply {
                                put(MediaStore.Images.Media.DISPLAY_NAME, displayName)
                                put(MediaStore.Images.Media.MIME_TYPE, "image/png")
                                put(MediaStore.Images.Media.RELATIVE_PATH, "${Environment.DIRECTORY_PICTURES}/iFlyTerm")
                                put(MediaStore.Images.Media.IS_PENDING, 1)
                            }
                            val targetUri = resolver.insert(MediaStore.Images.Media.EXTERNAL_CONTENT_URI, values)
                                ?: throw IOException("无法创建相册文件")
                            try {
                                resolver.openOutputStream(targetUri)?.use { out ->
                                    if (!bmp.compress(Bitmap.CompressFormat.PNG, 100, out)) {
                                        throw IOException("PNG 编码失败")
                                    }
                                } ?: throw IOException("无法写入相册文件")
                                val done = ContentValues().apply {
                                    put(MediaStore.Images.Media.IS_PENDING, 0)
                                }
                                resolver.update(targetUri, done, null, null)
                                targetUri
                            } catch (e: Throwable) {
                                runCatching { resolver.delete(targetUri, null, null) }
                                throw e
                            }
                        }
                        insertedUris.add(uri)
                    } finally {
                        if (!bmp.isRecycled) bmp.recycle()
                    }
                }
                return if (measured.pageCount > 1) {
                    "已保存 ${measured.pageCount} 张图片到相册 Pictures/iFlyTerm"
                } else {
                    "已保存到相册 Pictures/iFlyTerm"
                }
            } catch (t: Throwable) {
                withContext(Dispatchers.IO + NonCancellable) {
                    insertedUris.forEach { u -> runCatching { resolver.delete(u, null, null) } }
                }
                throw t
            }
        }

        val dir = withContext(Dispatchers.IO) {
            File(
                context.getExternalFilesDir(Environment.DIRECTORY_PICTURES) ?: context.filesDir,
                "iFlyTerm"
            ).apply { mkdirs() }
        }
        val writtenFiles = ArrayList<File>(measured.pageCount)
        try {
            for (idx in 0 until measured.pageCount) {
                if (idx > 0) yield()
                val bmp = drawPageBitmap(measured, idx)
                try {
                    val suffix = if (measured.pageCount > 1) "_p${idx + 1}" else ""
                    val file = File(dir, "iFlyTerm_${stamp}${suffix}.png")
                    writtenFiles.add(file)
                    withContext(Dispatchers.IO) {
                        FileOutputStream(file).use { out ->
                            if (!bmp.compress(Bitmap.CompressFormat.PNG, 100, out)) {
                                throw IOException("PNG 编码失败")
                            }
                        }
                    }
                } finally {
                    if (!bmp.isRecycled) bmp.recycle()
                }
            }
            val paths = writtenFiles.map { it.absolutePath }.toTypedArray()
            MediaScannerConnection.scanFile(context, paths, arrayOf("image/png"), null)
            return if (measured.pageCount > 1) {
                "已保存 ${measured.pageCount} 张图片到应用目录 ${dir.absolutePath}"
            } else {
                "已保存图片到应用目录 ${writtenFiles[0].absolutePath}"
            }
        } catch (t: Throwable) {
            withContext(Dispatchers.IO + NonCancellable) {
                writtenFiles.forEach { f -> runCatching { f.delete() } }
            }
            throw t
        }
    }

    // =========================================================================
    // Local Smart Key-Point Digest & Excerpt Picker (Zero-Latency, Offline)
    // =========================================================================

    private fun isLongReply(markdown: String): Boolean {
        val text = markdown.trim()
        if (text.length >= LONG_REPLY_CHAR_THRESHOLD) return true
        if (text.count { it == '\n' } + 1 >= LONG_REPLY_LINE_THRESHOLD) return true
        val segments = MarkdownRichSegmenter.splitSegments(text)
        return segments.any { seg ->
            when (seg) {
                is MarkdownRichSegmenter.Segment.Code -> seg.code.count { it == '\n' } + 1 >= 14
                is MarkdownRichSegmenter.Segment.Table -> seg.rows.size >= 7
                else -> false
            }
        }
    }

    private fun balanceTruncatedInlineMarkdown(text: String): String {
        var s = text.trimEnd()
        // Close or strip dangling inline code backtick if truncated mid-span.
        if (s.count { it == '`' } % 2 != 0) {
            s = if (s.endsWith("`")) s.dropLast(1).trimEnd() else "$s`"
        }
        // Close or strip dangling bold ** marker if truncated mid-span.
        var boldCount = 0
        var idx = 0
        while (idx < s.length - 1) {
            if (s[idx] == '*' && s[idx + 1] == '*') {
                boldCount++
                idx += 2
            } else {
                idx++
            }
        }
        if (boldCount % 2 != 0) {
            s = if (s.endsWith("**")) s.dropLast(2).trimEnd() else "$s**"
        }
        return s
    }

    private fun truncateSentence(raw: String, maxChars: Int): String {
        val s = raw.trim()
        if (s.length <= maxChars) return s
        val sub = s.substring(0, maxChars)
        val cutAt = listOf('。', '！', '？', '；', ';', '.', '!', '?')
            .map { sub.lastIndexOf(it) }
            .maxOrNull() ?: -1
        return if (cutAt >= maxChars / 2) {
            balanceTruncatedInlineMarkdown(sub.substring(0, cutAt + 1).trimEnd())
        } else {
            balanceTruncatedInlineMarkdown(sub.trimEnd()) + "…"
        }
    }

    private fun compactCodeSegmentForDigest(seg: MarkdownRichSegmenter.Segment.Code): Pair<String, Boolean> {
        val lines = seg.code.split('\n')
        val lineCount = lines.size
        val lang = seg.lang.trim()
        if (lineCount <= DIGEST_MAX_CODE_LINES && seg.code.length <= DIGEST_MAX_CODE_CHARS) {
            return "```$lang\n${seg.code}\n```" to false
        }
        val langLabel = if (lang.isNotEmpty()) "${lang.uppercase(Locale.US)} · " else ""
        return "> `</>` 代码片段（${langLabel}共 ${lineCount} 行，精简要点已略）" to true
    }

    private fun compactTableSegmentForDigest(seg: MarkdownRichSegmenter.Segment.Table): Pair<String, Boolean> {
        if (seg.rows.size <= DIGEST_MAX_TABLE_ROWS) return seg.rawMarkdown.trim() to false
        // Slice rawMarkdown lines directly so escaped pipes (\|) and original column alignments remain intact.
        val rawLines = seg.rawMarkdown.replace("\r\n", "\n").trim().lines()
        val kept = rawLines.take(2 + DIGEST_MAX_TABLE_ROWS).joinToString("\n")
        return "$kept\n\n*…表格共 ${seg.rows.size} 行，精简模式仅展示前 ${DIGEST_MAX_TABLE_ROWS} 行*" to true
    }

    private fun splitProseIntoSections(proseMarkdown: String): List<Pair<String?, List<String>>> {
        val sections = mutableListOf<Pair<String?, MutableList<String>>>()
        var currentHeading: String? = null
        var currentLines = mutableListOf<String>()

        fun flush() {
            if (currentHeading != null || currentLines.any { it.isNotBlank() }) {
                sections.add(currentHeading to currentLines)
            }
            currentLines = mutableListOf()
        }

        for (line in proseMarkdown.split('\n')) {
            val trimmed = line.trimEnd()
            if (HEADING_RE.matches(trimmed.trim())) {
                flush()
                currentHeading = trimmed.trim()
            } else {
                currentLines.add(trimmed)
            }
        }
        flush()
        return sections
    }

    private fun distillProseSection(
        heading: String?,
        lines: List<String>,
        isOpening: Boolean,
        isConclusion: Boolean
    ): Pair<String, Boolean> {
        val bullets = mutableListOf<String>()
        val paragraphs = mutableListOf<String>()
        val paraBuf = StringBuilder()
        val quoteBuf = StringBuilder()
        var compacted = false

        fun flushPara() {
            val p = paraBuf.toString().trim()
            if (p.isNotEmpty()) paragraphs.add(p)
            paraBuf.setLength(0)
        }

        fun flushQuote() {
            val q = quoteBuf.toString().trim()
            if (q.isNotEmpty()) paragraphs.add(q)
            quoteBuf.setLength(0)
        }

        for (raw in lines) {
            val t = raw.trim()
            if (t.isEmpty() || t == "---" || t == "***") {
                flushPara()
                flushQuote()
                continue
            }
            val bm = BULLET_RE.matchEntire(t)
            if (bm != null) {
                flushPara()
                flushQuote()
                bullets.add(t)
            } else if (t.startsWith(">")) {
                flushPara()
                if (quoteBuf.isNotEmpty()) quoteBuf.append('\n')
                quoteBuf.append(t)
            } else {
                flushQuote()
                if (paraBuf.isNotEmpty()) paraBuf.append(' ')
                paraBuf.append(t)
            }
        }
        flushPara()
        flushQuote()

        val blocksOut = mutableListOf<String>()
        if (heading != null) {
            blocksOut.add(heading)
        }

        // Keep concise lead paragraph if present
        if (paragraphs.isNotEmpty()) {
            val leadBudget = when {
                isOpening -> 220
                isConclusion -> 200
                bullets.isNotEmpty() -> 110
                else -> 180
            }
            val lead = paragraphs.first()
            val trimmedLead = truncateSentence(lead, leadBudget)
            if (trimmedLead.length < lead.length) compacted = true
            blocksOut.add(trimmedLead)

            // For unstructured prose without heading/bullets (either multi-paragraph or one very long paragraph),
            // extract key cue sentences + closing sentence so the ending conclusion is never lost.
            if (heading == null && bullets.isEmpty() && (paragraphs.size > 1 || lead.length > 360)) {
                compacted = true
                val extraSentences = mutableListOf<String>()
                val candidateParagraphs = if (paragraphs.size > 1) {
                    paragraphs.drop(1)
                } else {
                    listOf(lead)
                }
                val leadSentences = if (paragraphs.size == 1) {
                    SENTENCE_SPLIT_RE.split(lead).map { it.trim() }.filter { it.length >= 8 }
                } else {
                    emptyList()
                }
                val scanSentences = if (paragraphs.size == 1) {
                    if (leadSentences.size > 2) leadSentences.drop(1) else emptyList()
                } else {
                    candidateParagraphs.flatMap { p ->
                        SENTENCE_SPLIT_RE.split(p).map { it.trim() }.filter { it.length >= 8 }
                    }
                }
                for (sent in scanSentences) {
                    if (CONCLUSION_HINT_RE.containsMatchIn(sent) || sent.contains("**")) {
                        extraSentences.add("- " + truncateSentence(sent, 130))
                        if (extraSentences.size >= 4) break
                    }
                }
                if (extraSentences.isEmpty()) {
                    val tailCandidate = if (paragraphs.size > 1) paragraphs.last() else leadSentences.lastOrNull().orEmpty()
                    if (tailCandidate.isNotBlank() && !trimmedLead.contains(tailCandidate.take(24))) {
                        blocksOut.add(truncateSentence(tailCandidate, 160))
                    }
                } else {
                    blocksOut.add(extraSentences.joinToString("\n"))
                }
            } else if (paragraphs.size > 1) {
                compacted = true
            }
        }

        // Prioritize high-signal bullets (bold lead-ins / metrics / conclusion cues), preserving original order
        if (bullets.isNotEmpty()) {
            val maxKeep = if (isConclusion) 4 else DIGEST_MAX_BULLETS_PER_SECTION
            val chosenIndices = if (bullets.size <= maxKeep) {
                bullets.indices.toList()
            } else {
                compacted = true
                bullets.mapIndexed { idx, line ->
                    var score = 0
                    if (idx == 0) score += 3
                    if (line.contains("**")) score += 4
                    if (CONCLUSION_HINT_RE.containsMatchIn(line)) score += 3
                    if (line.contains("✓") || line.contains("✅") || line.contains("⚠")) score += 2
                    idx to score
                }
                    .sortedWith(compareByDescending<Pair<Int, Int>> { it.second }.thenBy { it.first })
                    .take(maxKeep)
                    .map { it.first }
                    .sorted()
            }
            val renderedBullets = chosenIndices.map { idx ->
                val rawB = bullets[idx]
                val trimmedB = truncateSentence(rawB, 150)
                if (trimmedB.length < rawB.length) compacted = true
                trimmedB
            }
            // Keep consecutive bullets tight with single newlines.
            blocksOut.add(renderedBullets.joinToString("\n"))
        }

        return blocksOut.joinToString("\n\n").trim() to compacted
    }

    private fun buildDigestMarkdown(rawMarkdown: String): DigestResult {
        val clean = rawMarkdown.trim()
        val origLen = clean.length
        if (origLen < 260) {
            return DigestResult(clean, origLen, origLen, wasCompacted = false)
        }

        val segments = MarkdownRichSegmenter.splitSegments(clean)
        data class Chunk(val text: String, val isConclusion: Boolean, val priority: Int)
        val chunks = mutableListOf<Chunk>()
        var structuralCompacted = false

        segments.forEachIndexed { segIdx, seg ->
            when (seg) {
                is MarkdownRichSegmenter.Segment.Code -> {
                    val (compacted, didCompact) = compactCodeSegmentForDigest(seg)
                    if (didCompact) structuralCompacted = true
                    chunks.add(Chunk(compacted, isConclusion = false, priority = 1))
                }
                is MarkdownRichSegmenter.Segment.Table -> {
                    val (compacted, didCompact) = compactTableSegmentForDigest(seg)
                    if (didCompact) structuralCompacted = true
                    chunks.add(Chunk(compacted, isConclusion = false, priority = 3))
                }
                is MarkdownRichSegmenter.Segment.Prose -> {
                    val sections = splitProseIntoSections(seg.markdown)
                    sections.forEachIndexed { sIdx, (heading, lines) ->
                        val isOpening = segIdx == 0 && sIdx == 0
                        val isConcl = heading != null && CONCLUSION_HINT_RE.containsMatchIn(heading)
                        val (distilled, didCompact) = distillProseSection(heading, lines, isOpening, isConcl)
                        if (didCompact) structuralCompacted = true
                        if (distilled.isNotBlank()) {
                            val prio = when {
                                isOpening -> 5
                                isConcl -> 4
                                heading != null -> 3
                                else -> 2
                            }
                            chunks.add(Chunk(distilled, isConclusion = isConcl, priority = prio))
                        }
                    }
                }
            }
        }

        if (chunks.isEmpty()) {
            return DigestResult(clean, origLen, origLen, wasCompacted = false)
        }

        // Reserve space for the last conclusion/summary chunk so the punchline is never truncated.
        val tailConclusionIdx = chunks.indexOfLast { it.isConclusion }.takeIf { it > 0 }
        val mainBudget = if (tailConclusionIdx != null) {
            (DIGEST_TARGET_CHARS - DIGEST_RESERVE_TAIL_CHARS).coerceAtLeast(600)
        } else {
            DIGEST_TARGET_CHARS
        }

        val picked = LinkedHashSet<Int>()
        var usedChars = 0
        for (i in chunks.indices) {
            if (i == tailConclusionIdx) continue
            val chunk = chunks[i]
            val nextLen = usedChars + chunk.text.length + 2
            if (picked.isEmpty() || nextLen <= mainBudget || (chunk.priority >= 4 && usedChars < DIGEST_TARGET_CHARS - 120)) {
                picked.add(i)
                usedChars = nextLen
            } else {
                structuralCompacted = true
            }
        }
        if (tailConclusionIdx != null) {
            picked.add(tailConclusionIdx)
        }

        val resultMd = picked.sorted().joinToString("\n\n") { chunks[it].text }.trim()
        val shrunkMeaningfully = resultMd.length < origLen && (
            resultMd.length <= (origLen * 0.85f).roundToInt() ||
                origLen - resultMd.length >= 160
            )
        val compacted = resultMd.isNotBlank() && (structuralCompacted || shrunkMeaningfully)
        return if (compacted) {
            DigestResult(resultMd, origLen, resultMd.length, wasCompacted = true)
        } else {
            DigestResult(clean, origLen, origLen, wasCompacted = false)
        }
    }

    private fun parseSelectableBlocks(rawMarkdown: String): List<SelectableBlock> {
        val segments = MarkdownRichSegmenter.splitSegments(rawMarkdown.trim())
        val blocks = mutableListOf<SelectableBlock>()
        var nextId = 1

        segments.forEach { seg ->
            when (seg) {
                is MarkdownRichSegmenter.Segment.Code -> {
                    val lineCount = seg.code.count { it == '\n' } + 1
                    val lang = seg.lang.trim()
                    val label = if (lang.isNotEmpty()) "代码块 · ${lang.uppercase(Locale.US)} · ${lineCount}行" else "代码块 · ${lineCount}行"
                    val preview = seg.code.lineSequence().firstOrNull { it.isNotBlank() }.orEmpty().trim().take(80)
                    blocks.add(
                        SelectableBlock(
                            id = nextId++,
                            kindLabel = label,
                            preview = preview.ifBlank { "(代码片段)" },
                            markdown = "```$lang\n${seg.code}\n```",
                            isKeyPoint = lineCount <= DIGEST_MAX_CODE_LINES
                        )
                    )
                }
                is MarkdownRichSegmenter.Segment.Table -> {
                    val cols = seg.headers.size
                    val rows = seg.rows.size
                    val hdrPreview = seg.headers.joinToString(" | ") { MarkdownRichSegmenter.stripMarkdownForMeasure(it) }.take(80)
                    blocks.add(
                        SelectableBlock(
                            id = nextId++,
                            kindLabel = "表格 · ${cols}列×${rows}行",
                            preview = hdrPreview.ifBlank { "(Markdown 表格)" },
                            markdown = seg.rawMarkdown.trim(),
                            isKeyPoint = true
                        )
                    )
                }
                is MarkdownRichSegmenter.Segment.Prose -> {
                    val sections = splitProseIntoSections(seg.markdown)
                    sections.forEach { (heading, lines) ->
                        val bodyText = lines.joinToString("\n").trim()
                        val full = listOfNotNull(heading, bodyText.takeIf { it.isNotEmpty() }).joinToString("\n\n").trim()
                        if (full.isNotEmpty()) {
                            val cleanHeading = heading?.replace(Regex("""^#{1,6}\s+"""), "")?.trim().orEmpty()
                            val kind = if (cleanHeading.isNotEmpty()) "章节 · ${cleanHeading.take(18)}" else "正文段落"
                            val previewSource = bodyText.ifBlank { cleanHeading }
                            val preview = MarkdownRichSegmenter.stripMarkdownForMeasure(previewSource)
                                .replace('\n', ' ')
                                .replace(Regex("""\s+"""), " ")
                                .trim()
                                .take(90)
                            val keyPoint = cleanHeading.isEmpty() ||
                                CONCLUSION_HINT_RE.containsMatchIn(cleanHeading) ||
                                full.length <= 360 ||
                                blocks.isEmpty()
                            blocks.add(
                                SelectableBlock(
                                    id = nextId++,
                                    kindLabel = kind,
                                    preview = preview.ifBlank { full.take(80) },
                                    markdown = full,
                                    isKeyPoint = keyPoint
                                )
                            )
                        }
                    }
                }
            }
        }
        return blocks
    }

    private fun showExcerptEditorSheet(
        activity: Activity,
        blocks: List<SelectableBlock>,
        currentMarkdown: String,
        initialSelectedIds: Set<Int>?,
        isCustomFreeText: Boolean,
        fromDigestMode: Boolean = false,
        openInFreeEditTab: Boolean = false,
        onApply: (selectedMarkdown: String, selectedIds: MutableSet<Int>?) -> Unit,
        onResetFull: () -> Unit,
        onDismissed: () -> Unit
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        val dp = activity.resources.displayMetrics.density
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)

        root.addView(
            ThemeHelper.createSheetHeader(
                activity,
                "节选与微调分享内容",
                "勾选要保留的段落或直接修改文字，仅影响本次分享卡片"
            )
        )

        // Two-mode switcher: 按段落勾选 | 自由编辑文字
        var isEditTextMode = openInFreeEditTab || isCustomFreeText || blocks.size <= 1
        var userEditedText = isCustomFreeText
        var userTouchedBlockSelection = false
        var syncingEditorText = false
        val selectedIds = LinkedHashSet<Int>().apply {
            when {
                initialSelectedIds != null -> {
                    addAll(initialSelectedIds.filter { id -> blocks.any { it.id == id } })
                }
                fromDigestMode -> {
                    blocks.filter { it.isKeyPoint }.forEach { add(it.id) }
                    if (isEmpty() && blocks.isNotEmpty()) {
                        add(blocks.first().id)
                    }
                }
                else -> {
                    blocks.forEach { add(it.id) }
                }
            }
        }

        val tabRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, 0, 0, (8 * dp).toInt())
        }
        fun makeTabBtn(label: String): TextView = TextView(activity).apply {
            text = label
            textSize = 12.5f
            setTypeface(typeface, Typeface.BOLD)
            gravity = Gravity.CENTER
            setPadding((12 * dp).toInt(), (8 * dp).toInt(), (12 * dp).toInt(), (8 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        val tabBlocks = makeTabBtn("按段落勾选 (${blocks.size})")
        val tabEditor = makeTabBtn("自由编辑文字")
        tabRow.addView(tabBlocks, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
        tabRow.addView(tabEditor, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        root.addView(tabRow)

        // Panel 1: Checkbox block picker
        val blocksPanel = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        val quickBar = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, (6 * dp).toInt())
        }
        val tvSelectedStat = TextView(activity).apply {
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
        }
        fun makeQuickLink(label: String): TextView = TextView(activity).apply {
            text = label
            textSize = 12f
            setTextColor(ContextCompat.getColor(activity, R.color.accent_blue_text))
            setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        val btnAll = makeQuickLink("全选")
        val btnKeyOnly = makeQuickLink("仅选要点")
        val btnNone = makeQuickLink("清空")
        quickBar.addView(tvSelectedStat, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        quickBar.addView(btnAll)
        quickBar.addView(btnKeyOnly)
        quickBar.addView(btnNone)
        blocksPanel.addView(quickBar)

        val blockListBox = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }
        val maxListH = (activity.resources.displayMetrics.heightPixels * 0.42f).toInt()
            .coerceIn((200 * dp).toInt(), (380 * dp).toInt())
        val blocksScroll = MaxHeightScrollView(activity, maxListH).apply {
            isVerticalScrollBarEnabled = true
            addView(blockListBox)
        }
        blocksPanel.addView(blocksScroll)

        // Panel 2: Free text editor
        val editorPanel = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
        }
        val etCustom = EditText(activity).apply {
            setText(currentMarkdown)
            hint = "可自由删改文字、隐藏敏感路径或精简结论..."
            textSize = 13f
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            setHintTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            background = GradientDrawable().apply {
                setColor(ContextCompat.getColor(activity, R.color.bg_card_tool))
                cornerRadius = 12f * dp
                setStroke((1 * dp).toInt().coerceAtLeast(1), ContextCompat.getColor(activity, R.color.border_subtle))
            }
            gravity = Gravity.TOP or Gravity.START
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_MULTI_LINE or InputType.TYPE_TEXT_FLAG_CAP_SENTENCES
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            setLineSpacing(0f, 1.35f)
            minHeight = (180 * dp).toInt()
            maxHeight = maxListH
            isVerticalScrollBarEnabled = true
        }
        etCustom.addTextChangedListener(object : android.text.TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: android.text.Editable?) {
                if (!syncingEditorText && isEditTextMode) {
                    userEditedText = true
                }
            }
        })
        editorPanel.addView(etCustom, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        root.addView(blocksPanel)
        root.addView(editorPanel)

        fun buildSelectedBlocksMarkdown(): String {
            return blocks.filter { it.id in selectedIds }.joinToString("\n\n") { it.markdown }.trim()
        }

        val rowViews = mutableListOf<Triple<SelectableBlock, LinearLayout, TextView>>()
        fun updateBlocksUi() {
            val totalChars = blocks.filter { it.id in selectedIds }.sumOf { it.markdown.length }
            tvSelectedStat.text = "已选 ${selectedIds.size}/${blocks.size} 段 · 约 $totalChars 字"
            val accentColor = ContextCompat.getColor(activity, R.color.accent_blue_text)
            val mutedColor = ContextCompat.getColor(activity, R.color.text_muted)
            for ((blk, card, tvCheck) in rowViews) {
                val checked = blk.id in selectedIds
                card.setBackgroundResource(if (checked) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
                tvCheck.text = if (checked) "✓" else "○"
                tvCheck.setTextColor(if (checked) accentColor else mutedColor)
            }
        }

        for (blk in blocks) {
            val card = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
                isClickable = true
                isFocusable = true
            }
            val tvCheck = TextView(activity).apply {
                textSize = 15f
                setTypeface(typeface, Typeface.BOLD)
                gravity = Gravity.CENTER
            }
            val infoCol = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
            }
            val tvMeta = TextView(activity).apply {
                text = "${blk.kindLabel}  ·  ${blk.markdown.length} 字"
                textSize = 11.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
            }
            val tvPrev = TextView(activity).apply {
                text = blk.preview
                textSize = 12f
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                maxLines = 2
                ellipsize = TextUtils.TruncateAt.END
            }
            infoCol.addView(tvMeta)
            infoCol.addView(
                tvPrev,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (2 * dp).toInt()
                }
            )
            card.addView(tvCheck, LinearLayout.LayoutParams((24 * dp).toInt(), ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (8 * dp).toInt() })
            card.addView(infoCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            card.setOnClickListener {
                if (blk.id in selectedIds) selectedIds.remove(blk.id) else selectedIds.add(blk.id)
                userTouchedBlockSelection = true
                userEditedText = false
                updateBlocksUi()
            }
            rowViews.add(Triple(blk, card, tvCheck))
            blockListBox.addView(
                card,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (6 * dp).toInt()
                }
            )
        }

        btnAll.setOnClickListener {
            selectedIds.clear()
            blocks.forEach { selectedIds.add(it.id) }
            userTouchedBlockSelection = true
            userEditedText = false
            updateBlocksUi()
        }
        btnKeyOnly.setOnClickListener {
            selectedIds.clear()
            blocks.filter { it.isKeyPoint }.forEach { selectedIds.add(it.id) }
            if (selectedIds.isEmpty() && blocks.isNotEmpty()) {
                selectedIds.add(blocks.first().id)
            }
            userTouchedBlockSelection = true
            userEditedText = false
            updateBlocksUi()
        }
        btnNone.setOnClickListener {
            selectedIds.clear()
            userTouchedBlockSelection = true
            userEditedText = false
            updateBlocksUi()
        }

        fun hideIme() {
            val imm = activity.getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager ?: return
            val token = etCustom.windowToken ?: sheet.currentFocus?.windowToken ?: root.windowToken
            imm.hideSoftInputFromWindow(token, 0)
        }

        fun setEditorTextSilently(text: String) {
            syncingEditorText = true
            try {
                etCustom.setText(text)
                etCustom.setSelection(text.length)
            } finally {
                syncingEditorText = false
            }
        }

        fun updateModeUi() {
            val accent = ContextCompat.getColor(activity, R.color.accent_blue_text)
            val secondary = ContextCompat.getColor(activity, R.color.text_secondary)
            tabBlocks.setBackgroundResource(if (!isEditTextMode) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
            tabBlocks.setTextColor(if (!isEditTextMode) accent else secondary)
            tabEditor.setBackgroundResource(if (isEditTextMode) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
            tabEditor.setTextColor(if (isEditTextMode) accent else secondary)
            blocksPanel.visibility = if (!isEditTextMode) View.VISIBLE else View.GONE
            editorPanel.visibility = if (isEditTextMode) View.VISIBLE else View.GONE
            if (!isEditTextMode) {
                hideIme()
                updateBlocksUi()
            } else if (!userEditedText) {
                val synced = if (!userTouchedBlockSelection && (fromDigestMode || openInFreeEditTab)) {
                    currentMarkdown.ifBlank { buildSelectedBlocksMarkdown() }
                } else {
                    buildSelectedBlocksMarkdown().ifBlank { currentMarkdown }
                }
                setEditorTextSilently(synced)
            }
        }

        tabBlocks.setOnClickListener {
            if (isEditTextMode) {
                isEditTextMode = false
                updateModeUi()
            }
        }
        tabEditor.setOnClickListener {
            if (!isEditTextMode) {
                isEditTextMode = true
                updateModeUi()
            }
        }

        // Bottom buttons
        val footerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (12 * dp).toInt(), 0, 0)
        }
        val btnReset = MaterialButton(
            activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "恢复全文"
            textSize = 13f
            setOnClickListener {
                hideIme()
                sheet.dismiss()
                onResetFull()
            }
        }
        val btnApply = MaterialButton(activity).apply {
            text = "应用到卡片"
            textSize = 13f
            setOnClickListener {
                val finalMd = if (isEditTextMode) {
                    etCustom.text?.toString().orEmpty().trim()
                } else {
                    buildSelectedBlocksMarkdown()
                }
                if (finalMd.isEmpty()) {
                    Toast.makeText(activity, "请至少保留一段内容", Toast.LENGTH_SHORT).show()
                    return@setOnClickListener
                }
                hideIme()
                sheet.dismiss()
                val keepIds = if (isEditTextMode) null else LinkedHashSet(selectedIds)
                onApply(finalMd, keepIds)
            }
        }
        footerRow.addView(btnReset, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
        footerRow.addView(btnApply, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.4f))
        root.addView(footerRow)

        val lifecycleOwner = activity as? LifecycleOwner
        val destroyObserver = object : DefaultLifecycleObserver {
            override fun onDestroy(owner: LifecycleOwner) {
                if (sheet.isShowing) runCatching { sheet.dismiss() }
            }
        }
        lifecycleOwner?.lifecycle?.addObserver(destroyObserver)
        sheet.setOnDismissListener {
            hideIme()
            lifecycleOwner?.lifecycle?.removeObserver(destroyObserver)
            onDismissed()
        }

        updateBlocksUi()
        updateModeUi()
        sheet.setContentView(root)
        sheet.show()
        return sheet
    }
}
