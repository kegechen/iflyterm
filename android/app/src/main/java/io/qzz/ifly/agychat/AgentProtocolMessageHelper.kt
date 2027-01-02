package io.qzz.ifly.agychat

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.ColorFilter
import android.graphics.Outline
import android.graphics.Paint
import android.graphics.Path
import android.graphics.PixelFormat
import android.graphics.RectF
import android.graphics.Typeface
import android.graphics.drawable.Drawable
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.InsetDrawable
import android.graphics.drawable.RippleDrawable
import io.qzz.ifly.agychat.data.RoundtableChatMeta
import android.text.TextUtils
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import java.util.Locale
import kotlin.math.ceil
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt

// ============================================================================
// Pure-JVM Agent Protocol Message Parser, v1.1 6-State Morandi Palette &
// User-Message Navigation Calculator (1:1 aligned with Web `agent_protocol.js`)
// ============================================================================

enum class AgentProtocolKind(val priority: Int) {
    ROUNDTABLE(7),
    DONE(6),
    PROGRESS(5),
    ACK(4),
    PING(3),
    REQ(2),
    NOTE(1);

    companion object {
        fun fromWire(raw: String?): AgentProtocolKind = when (raw?.trim()?.uppercase(Locale.US)) {
            "ROUNDTABLE" -> ROUNDTABLE
            "DONE" -> DONE
            "PROGRESS", "PROG" -> PROGRESS
            "ACK" -> ACK
            "PING" -> PING
            "NOTE" -> NOTE
            else -> REQ
        }
    }
}

enum class AgentProtocolThemeKey(val key: String, val paletteKey: String, val defaultBadgeLabel: String) {
    REQ("req", "sky", "请求"),
    ACK("ack", "slate", "已回执"),
    DONE_PASS("done_pass", "emerald", "已完成"),
    DONE_REWORK("done_rework", "coral", "REWORK"),
    PING("ping", "amber", "催办"),
    PROGRESS("progress", "indigo", "进展"),
    ROUNDTABLE("roundtable", "violet", "圆桌会议")
}

data class AgentProtocolPaletteColors(
    val washBg: Int,
    val border: Int,
    val accentBar: Int,
    val badgeFg: Int,
    val badgeBg: Int
)

/**
 * Exact v1.1 Morandi soft-wash 6-state semantic tokens (all WCAG 2.1 AA >= 5.02:1).
 * Pure ARGB Ints (zero android.graphics.Color dependency so unit tests run directly on JVM).
 */
object AgentProtocolThemes {
    private fun rgb(hex: Long): Int = (0xFF000000L or (hex and 0x00FFFFFFL)).toInt()
    private fun rgba(r: Int, g: Int, b: Int, alpha: Float): Int {
        val a = (alpha.coerceIn(0f, 1f) * 255f).roundToInt() and 0xFF
        return (a shl 24) or ((r and 0xFF) shl 16) or ((g and 0xFF) shl 8) or (b and 0xFF)
    }

    val LIGHT: Map<AgentProtocolThemeKey, AgentProtocolPaletteColors> = mapOf(
        AgentProtocolThemeKey.REQ to AgentProtocolPaletteColors(
            washBg = rgb(0xF4F8FB),
            border = rgba(58, 132, 166, 0.26f),
            accentBar = rgb(0x3A84A6),
            badgeFg = rgb(0x1D6485),
            badgeBg = rgba(58, 132, 166, 0.13f)
        ),
        AgentProtocolThemeKey.ACK to AgentProtocolPaletteColors(
            washBg = rgb(0xF6F7F9),
            border = rgba(100, 116, 139, 0.26f),
            accentBar = rgb(0x64748B),
            badgeFg = rgb(0x465569),
            badgeBg = rgba(100, 116, 139, 0.13f)
        ),
        AgentProtocolThemeKey.DONE_PASS to AgentProtocolPaletteColors(
            washBg = rgb(0xF3FAF7),
            border = rgba(52, 140, 114, 0.26f),
            accentBar = rgb(0x348C72),
            badgeFg = rgb(0x1F6F58),
            badgeBg = rgba(52, 140, 114, 0.13f)
        ),
        AgentProtocolThemeKey.DONE_REWORK to AgentProtocolPaletteColors(
            washBg = rgb(0xFCF6F4),
            border = rgba(196, 107, 82, 0.28f),
            accentBar = rgb(0xC46B52),
            badgeFg = rgb(0x9E4B35),
            badgeBg = rgba(196, 107, 82, 0.13f)
        ),
        // Calibrated Light PING badge text #92400E (6.12:1 / >=5.76:1), never low-contrast #9A5B13
        AgentProtocolThemeKey.PING to AgentProtocolPaletteColors(
            washBg = rgb(0xFDF9F2),
            border = rgba(194, 125, 46, 0.28f),
            accentBar = rgb(0xC27D2E),
            badgeFg = rgb(0x92400E),
            badgeBg = rgba(194, 125, 46, 0.12f)
        ),
        AgentProtocolThemeKey.PROGRESS to AgentProtocolPaletteColors(
            washBg = rgb(0xF5F6FC),
            border = rgba(99, 104, 184, 0.26f),
            accentBar = rgb(0x6368B8),
            badgeFg = rgb(0x464B9E),
            badgeBg = rgba(99, 104, 184, 0.13f)
        ),
        // Roundtable 3.0 Morandi indigo-violet soft wash (WCAG 2.1 AA 6.76:1)
        AgentProtocolThemeKey.ROUNDTABLE to AgentProtocolPaletteColors(
            washBg = rgb(0xF5F4FC),
            border = rgba(99, 102, 241, 0.26f),
            accentBar = rgb(0x6366F1),
            badgeFg = rgb(0x4338CA),
            badgeBg = rgba(99, 102, 241, 0.13f)
        )
    )

    val DARK: Map<AgentProtocolThemeKey, AgentProtocolPaletteColors> = mapOf(
        AgentProtocolThemeKey.REQ to AgentProtocolPaletteColors(
            washBg = rgb(0x162432),
            border = rgba(95, 168, 202, 0.32f),
            accentBar = rgb(0x5FA8CA),
            badgeFg = rgb(0x8CC8E3),
            badgeBg = rgba(95, 168, 202, 0.18f)
        ),
        AgentProtocolThemeKey.ACK to AgentProtocolPaletteColors(
            washBg = rgb(0x19202B),
            border = rgba(148, 163, 184, 0.30f),
            accentBar = rgb(0x94A3B8),
            badgeFg = rgb(0xC0CBD8),
            badgeBg = rgba(148, 163, 184, 0.18f)
        ),
        AgentProtocolThemeKey.DONE_PASS to AgentProtocolPaletteColors(
            washBg = rgb(0x15262B),
            border = rgba(91, 180, 154, 0.32f),
            accentBar = rgb(0x5BB49A),
            badgeFg = rgb(0x88CDB8),
            badgeBg = rgba(91, 180, 154, 0.18f)
        ),
        AgentProtocolThemeKey.DONE_REWORK to AgentProtocolPaletteColors(
            washBg = rgb(0x261D22),
            border = rgba(210, 133, 112, 0.34f),
            accentBar = rgb(0xD28570),
            badgeFg = rgb(0xE6A593),
            badgeBg = rgba(210, 133, 112, 0.18f)
        ),
        AgentProtocolThemeKey.PING to AgentProtocolPaletteColors(
            washBg = rgb(0x24211A),
            border = rgba(212, 155, 75, 0.34f),
            accentBar = rgb(0xD49B4B),
            badgeFg = rgb(0xE5B97A),
            badgeBg = rgba(212, 155, 75, 0.18f)
        ),
        AgentProtocolThemeKey.PROGRESS to AgentProtocolPaletteColors(
            washBg = rgb(0x1B1F33),
            border = rgba(138, 144, 220, 0.32f),
            accentBar = rgb(0x8A90DC),
            badgeFg = rgb(0xB2B7EE),
            badgeBg = rgba(138, 144, 220, 0.18f)
        ),
        // Roundtable 3.0 Morandi indigo-violet soft wash (WCAG 2.1 AA 7.64:1)
        AgentProtocolThemeKey.ROUNDTABLE to AgentProtocolPaletteColors(
            washBg = rgb(0x1A1B2E),
            border = rgba(129, 140, 248, 0.32f),
            accentBar = rgb(0x818CF8),
            badgeFg = rgb(0xC4B5FD),
            badgeBg = rgba(139, 92, 246, 0.22f)
        )
    )

    fun colorsFor(themeKey: AgentProtocolThemeKey, isDark: Boolean): AgentProtocolPaletteColors =
        (if (isDark) DARK else LIGHT)[themeKey] ?: (if (isDark) DARK else LIGHT).getValue(AgentProtocolThemeKey.REQ)
}

data class AgentProtocolTag(
    val kind: AgentProtocolKind,
    val reqId: String,
    val mention: String = ""
)

data class AgentAliasMappingEntry(
    val alias: String,
    val shortCode: String
)

sealed class AgentInlineToken {
    data class Text(val value: String) : AgentInlineToken()
    data class FilePath(val path: String, val display: String) : AgentInlineToken()
}

data class AgentStructuredListItem(
    val marker: String,
    val text: String,
    val tokens: List<AgentInlineToken>
)

sealed class AgentStructuredBlock {
    data class Heading(val text: String) : AgentStructuredBlock()
    data class ListBlock(val ordered: Boolean, val items: List<AgentStructuredListItem>) : AgentStructuredBlock()
    data class Paragraph(val text: String, val tokens: List<AgentInlineToken>) : AgentStructuredBlock()
}

data class AgentProtocolMessageInput(
    val role: String,
    val text: String,
    val isVoice: Boolean = false,
    val hasImages: Boolean = false,
    val hasAttachments: Boolean = false,
    val hasQuote: Boolean = false,
    val status: String = "",
    val isStreaming: Boolean = false,
    val roundtableMeta: RoundtableChatMeta? = null
)

data class AgentProtocolParseContext(
    val selfShortCode: String = "",
    val aliasMap: Map<String, String> = emptyMap()
)

data class AssistantProtocolRenderDecision(
    val parsed: ParsedAgentProtocolMessage?,
    val preserveThinkingAboveCard: Boolean
)

data class ParsedAgentProtocolMessage(
    val kind: AgentProtocolKind,
    val themeKey: AgentProtocolThemeKey,
    val reqId: String,
    val allTags: List<AgentProtocolTag>,
    val verdict: String,
    val badgeLabel: String,
    val senderAlias: String,
    val title: String,
    val summary: String,
    val bodyText: String,
    val blocks: List<AgentStructuredBlock>,
    val hasFootnotes: Boolean,
    val footnoteSummary: String,
    val footnoteRaw: String,
    val aliasMappings: List<AgentAliasMappingEntry>,
    val rawText: String,
    val isRoundtable: Boolean = false,
    val roundtableId: String = "",
    val roundtableTopic: String = "",
    val roundtableRound: Int = 0,
    val roundtableMaxRounds: Int = 0,
    val roundtablePhaseLabel: String = "",
    val roundtableDirectionLabel: String = "",
    val roundtableSeatId: String = "",
    val collapsedByDefault: Boolean = true,
    val isOutboundReceipt: Boolean = false,
    val direction: String = "",
    val peerAlias: String = ""
)

object AgentProtocolParser {
    const val MAX_INPUT_CHARS = 65536

    // Strictly linear single-tag regex (consumed in a bounded loop, zero nested-quantifier ReDoS)
    private val SINGLE_TAG_RE = Regex(
        """^\[\s*(?:(ACK|DONE|PING|PROGRESS|NOTE)\s+)?(REQ-[A-Za-z0-9][A-Za-z0-9_-]{1,59})(?:\s+(@[^\]\r\n]{1,64}))?\s*\]""",
        RegexOption.IGNORE_CASE
    )
    private val PLACEHOLDER_REQ_RE = Regex("""^REQ-(?:XXXX|0000)(?:-|$)""", RegexOption.IGNORE_CASE)
    private val REQ_SHORT_CODE_RE = Regex("""^REQ-([A-Za-z0-9]{4})(?:-|$)""", RegexOption.IGNORE_CASE)

    // Assistant outbound procedural receipt matchers (REQ-3e11-635: strictly linear, bounded to head 120 chars, zero ReDoS)
    private val ASSISTANT_STRICT_HEAD_TAG_RE = Regex(
        """^\[\s*(ACK|PROGRESS|PROG|PING|NOTE)\s+(REQ-[A-Za-z0-9][A-Za-z0-9_-]{1,59})(?:\s+(@[^\]\r\n]{1,64}))?\s*\]""",
        RegexOption.IGNORE_CASE
    )
    private val ASSISTANT_INLINE_ACTION_TAG_RE = Regex(
        """\[\s*(ACK|PROGRESS|PROG|PING|NOTE)\s+(REQ-[A-Za-z0-9][A-Za-z0-9_-]{1,59})(?:\s+(@[^\]\r\n]{1,64}))?\s*\]""",
        RegexOption.IGNORE_CASE
    )
    private val ASSISTANT_DONE_TAG_GUARD_RE = Regex("""\[\s*DONE\s+REQ-[A-Za-z0-9]""", RegexOption.IGNORE_CASE)
    private val ASSISTANT_OUTBOUND_INTENT_A_RE = Regex(
        """^(?:已|刚已|现已|刚才已|已完成并|已经)?(?:向|给|对|回复|回传|发给|发送给|发出|同步给|通知|回执给|转发给)"""
    )
    private val ASSISTANT_OUTBOUND_INTENT_B_RE = Regex(
        """^(?:已收到|收到)[^。\n]{0,20}(?:并|，|,)?(?:已)?(?:向|给|回|发)"""
    )
    private val ASSISTANT_OUTBOUND_VERB_RE = Regex(
        """(?:发出|发送|回复|回传|回执|同步|追问|催办|告知|送达|投递)"""
    )
    private val ASSISTANT_TARGET_ALIAS_RE = Regex(
        """(?:向|给|对|回复|回传|发给|发送给|同步给|通知|回执给|转发给)\s*(@[^\s()\[\],，。；：!?！？`*_<>'"]{1,24})"""
    )
    private val ASSISTANT_TARGET_SHORT_RE = Regex("""\(\s*#([A-Za-z0-9]{4})\s*\)""")
    private val ASSISTANT_INLINE_SHELL_RE = Regex("""`|\*\*|__""")
    private val ASSISTANT_CLEAN_MENTION_RE = Regex("""[`*_<>'"]""")
    private val ASSISTANT_AFTER_TAG_TRIM_RE = Regex("""^[，,。：:\s\-—]+""")
    private val ALIAS_MAPPING_LINE_RE = Regex("""^\[iFlyTerm\s*别名映射:\s*([^\r\n\]]+)\]$""")
    private val ALIAS_PAIR_RE = Regex("""@([^\s=<>()\[\];,]+)\s*=>\s*#([A-Za-z0-9]{4})""")
    private val REPLY_GUIDE_HEADER_RE = Regex("""^\[iFlyTerm\s*协同回信指引\]""")
    private val REPLY_GUIDE_PEER_RE = Regex("""兄弟会话\s*#([A-Za-z0-9]{4})""")
    private val SELF_REPORT_PEER_RE = Regex("""(?:来自|我是[^@#\r\n]{0,12})?\s*(@[^\s()\[\],，。；：!?！？]{1,24})\s*\(\s*#([A-Za-z0-9]{4})\s*\)""")
    // Standalone explicit verdict token (rejects hyphen/underscore code identifiers like fail-closed)
    private val VERDICT_TOKEN_RE = Regex("""(?<![A-Za-z0-9_-])(PASS|AGREE|APPROVED|REWORK|REVISE|FAIL|REJECT|BLOCKED)(?![A-Za-z0-9_-])""", RegexOption.IGNORE_CASE)
    private val REWORK_VERDICTS = setOf("REWORK", "REVISE", "FAIL", "REJECT", "BLOCKED")
    private val BRACKET_HEADING_RE = Regex("""^【([^】]{1,80})】(.*)$""")
    private val MD_HEADING_RE = Regex("""^#{1,4}\s+(.+)$""")
    private val ORDERED_LIST_RE = Regex("""^(\d{1,3}[.)、])\s+(.+)$""")
    private val BULLET_LIST_RE = Regex("""^([-*•])\s+(.+)$""")
    private val SHORT_CODE_RE = Regex("""^[a-z0-9]{4}$""")

    // Roundtable 3.0 machine-tag fallback matchers & sanitizers (strictly linear, anchored where detecting)
    private val RT_LEADING_BRACKET_RE = Regex(
        """^\s*\[\s*(?:(?:REQ|DONE|ACK|PING|PROGRESS|NOTE)\s+)?(RTFF(?:-[A-Za-z0-9_-]{1,48}|[0-9A-Fa-f]{4,32})?|RT-[A-Za-z0-9_-]{2,48})\s*\]""",
        RegexOption.IGNORE_CASE
    )
    private val RT_LEADING_COMMENT_RE = Regex(
        """^\s*<!--\s*RT(?:FF)?(?:[:\s_-][^>]{0,120})?-->""",
        RegexOption.IGNORE_CASE
    )
    private val RT_LEADING_BARE_RE = Regex(
        """^\s*(?:RTFF(?:-[A-Za-z0-9_-]{1,48}|[0-9A-Fa-f]{4,32})?|RT-[A-Za-z0-9]{4,16}-R\d+-S\d+(?:-T\d+)?)(?:\s|$)""",
        RegexOption.IGNORE_CASE
    )
    private val RT_INLINE_COMMENT_RE = Regex(
        """<!--\s*RT(?:FF)?(?:[:\s_-][^>]{0,120})?-->""",
        RegexOption.IGNORE_CASE
    )
    private val RT_INLINE_BRACKET_RE = Regex(
        """\[\s*(?:(?:REQ|DONE|ACK|PING|PROGRESS|NOTE)\s+)?(?:RTFF(?:-[A-Za-z0-9_-]{1,48}|[0-9A-Fa-f]{4,32})?|RT-[A-Za-z0-9_-]{2,48})\s*\]""",
        RegexOption.IGNORE_CASE
    )
    private val RT_INLINE_BARE_RE = Regex(
        """(?<![A-Za-z0-9_/])(?:RTFF(?:-[A-Za-z0-9_-]{1,48}|[0-9A-Fa-f]{4,32})?|RT-[A-Za-z0-9]{4,16}-R\d+-S\d+(?:-T\d+)?|RT-[0-9A-Fa-f]{6,16}(?:-R\d+(?:-S\d+)?(?:-T\d+)?)?)(?![A-Za-z0-9_])"""
    )
    private val RT_REPLY_FOOTER_RE = Regex(
        """^\s*回复首行请携带\s*\[(?:DONE|ACK)\s+[^\]]+\]\s*以便圆桌自动归集[。.]?\s*$"""
    )
    private val RT_ID_FULL_RE = Regex(
        """(?i)\bRT-([A-Za-z0-9]{4,16})-R(\d+)-S(\d+)(?:-T\d+)?\b"""
    )
    private val RT_COMMENT_ID_RE = Regex(
        """(?i)<!--\s*RT\s*:\s*(rt_[A-Za-z0-9_-]{4,32})"""
    )
    private val RT_COMMENT_HEX_RE = Regex(
        """(?i)<!--\s*RT(?:FF)?-([0-9A-Fa-f]{6,16})\b"""
    )
    private val RT_SHORT_HEX_RE = Regex(
        """(?i)\bRT(?:FF)?-([0-9A-Fa-f]{6,16})(?:\b|-)"""
    )
    private val RT_HEADER_META_RE = Regex(
        """【iFlyTerm\s*多模型圆桌\s*·\s*第\s*(\d+)(?:\s*/\s*(\d+))?\s*轮(?:\s*·\s*([^】]+))?】"""
    )
    private val RT_ROUND_FALLBACK_RE = Regex("""第\s*(\d+)(?:\s*/\s*(\d+))?\s*轮""")
    private val RT_TOPIC_BRACKET_RE = Regex("""^【议题】\s*(.+)$""")
    private val RT_TOPIC_COLON_RE = Regex("""^议题\s*[:：]\s*(.+)$""")
    private val RT_BOILERPLATE_LINE_RE = Regex(
        """^(?:【iFlyTerm\s*多模型圆桌[^】]*】|【只读(?:评审)?约束】|【参会席位】|【议题】|议题\s*[:：])"""
    )

    private val FILE_PATH_RE = Regex(
        """(?:https?://\S+)|(?:[A-Za-z]:[/\\][^\s"'`<>()\[\]，。；：！？]+)|(?:(?<![A-Za-z0-9_:])/(?:[A-Za-z0-9._-]+/)+[A-Za-z0-9._-]+(?:\.[A-Za-z0-9]{1,10})?(?::\d+(?:-\d+)?)?)|(?:(?<![A-Za-z0-9_./:-])[A-Za-z0-9_-]+(?:/[A-Za-z0-9._-]+)+\.(?:md|kt|java|js|mjs|ts|tsx|go|css|html|xml|json|yml|yaml|sh|ps1|png|svg)(?::\d+(?:-\d+)?)?)"""
    )

    fun normalizeShortCode(raw: String?): String {
        if (raw.isNullOrBlank()) return ""
        var s = raw.trim().lowercase(Locale.US)
        if (s.startsWith("#")) s = s.substring(1)
        if (s.length > 4 && s.all { it in '0'..'9' || it in 'a'..'f' || it == '-' }) {
            s = s.filter { it != '-' }.take(4)
        }
        return if (SHORT_CODE_RE.matches(s)) s else ""
    }

    private fun normalizeAliasMap(raw: Map<String, String>): Map<String, String> {
        if (raw.isEmpty()) return emptyMap()
        val out = LinkedHashMap<String, String>(raw.size)
        for ((k, v) in raw) {
            val code = normalizeShortCode(k)
            val valClean = v.trim()
            if (code.isNotEmpty() && valClean.isNotEmpty()) {
                out[code] = if (valClean.startsWith("@")) valClean else "@$valClean"
            }
        }
        return out
    }

    private data class FootnoteExtraction(
        val cleanText: String,
        val aliasMappings: List<AgentAliasMappingEntry>,
        val rawAliasLines: List<String>,
        val replyGuide: String,
        val replyGuideShort: String
    )

    private fun extractTechnicalFootnotes(text: String): FootnoteExtraction {
        val lines = text.split('\n')
        val bodyLines = ArrayList<String>(lines.size)
        val aliasMappings = ArrayList<AgentAliasMappingEntry>()
        val rawAliasLines = ArrayList<String>()
        val replyGuideSb = StringBuilder()
        var replyGuideShort = ""

        for (line in lines) {
            val trimmed = line.trim()
            val aliasM = ALIAS_MAPPING_LINE_RE.matchEntire(trimmed)
            if (aliasM != null) {
                rawAliasLines.add(trimmed)
                for (pm in ALIAS_PAIR_RE.findAll(aliasM.groupValues[1])) {
                    aliasMappings.add(
                        AgentAliasMappingEntry(
                            alias = "@${pm.groupValues[1]}",
                            shortCode = pm.groupValues[2].lowercase(Locale.US)
                        )
                    )
                }
                continue
            }
            if (REPLY_GUIDE_HEADER_RE.containsMatchIn(trimmed)) {
                if (replyGuideSb.isNotEmpty()) replyGuideSb.append('\n')
                replyGuideSb.append(trimmed)
                if (replyGuideShort.isEmpty()) {
                    REPLY_GUIDE_PEER_RE.find(trimmed)?.let {
                        replyGuideShort = it.groupValues[1].lowercase(Locale.US)
                    }
                }
                continue
            }
            bodyLines.add(line)
        }

        return FootnoteExtraction(
            cleanText = bodyLines.joinToString("\n").trim(),
            aliasMappings = aliasMappings,
            rawAliasLines = rawAliasLines,
            replyGuide = replyGuideSb.toString(),
            replyGuideShort = replyGuideShort
        )
    }

    private fun resolveSenderAlias(
        primaryKind: AgentProtocolKind,
        reqId: String,
        bodyAfterTags: String,
        selfShortCode: String,
        aliasMap: Map<String, String>,
        aliasMappings: List<AgentAliasMappingEntry>,
        replyGuideShort: String
    ): String {
        val selfShort = normalizeShortCode(selfShortCode)
        val inlineMap = LinkedHashMap<String, String>()
        for (item in aliasMappings) {
            if (item.shortCode.isNotEmpty() && !inlineMap.containsKey(item.shortCode)) {
                inlineMap[item.shortCode] = item.alias
            }
        }

        fun lookup(code: String): String {
            val c = normalizeShortCode(code)
            if (c.isEmpty()) return ""
            return aliasMap[c] ?: inlineMap[c] ?: "#$c"
        }

        // Priority 1: explicit reply guide peer short code
        if (replyGuideShort.isNotEmpty() && replyGuideShort != selfShort) {
            return lookup(replyGuideShort)
        }

        val reqShort = REQ_SHORT_CODE_RE.find(reqId)?.groupValues?.getOrNull(1)?.lowercase(Locale.US).orEmpty()

        // Priority 2: REQ / PING
        if (primaryKind == AgentProtocolKind.REQ || primaryKind == AgentProtocolKind.PING) {
            return if (reqShort.isNotEmpty() && reqShort != selfShort) lookup(reqShort) else ""
        }

        // Priority 3: ACK / DONE / PROGRESS / NOTE
        if (reqShort.isNotEmpty() && reqShort != selfShort) {
            return lookup(reqShort)
        }

        // reqShort == selfShort (someone replying to our own request) -> NEVER label as "from self"!
        val firstLine = bodyAfterTags.take(200).substringBefore('\n')
        val selfReport = SELF_REPORT_PEER_RE.find(firstLine)
        if (selfReport != null) {
            val reportedShort = selfReport.groupValues[2].lowercase(Locale.US)
            if (reportedShort != selfShort) {
                return aliasMap[reportedShort] ?: selfReport.groupValues[1]
            }
        }

        val nonSelfInline = ArrayList<AgentAliasMappingEntry>()
        val seen = HashSet<String>()
        for (entry in aliasMappings) {
            if (entry.shortCode.isNotEmpty() && entry.shortCode != selfShort && seen.add(entry.shortCode)) {
                nonSelfInline.add(entry)
            }
        }
        if (nonSelfInline.size == 1) {
            val only = nonSelfInline[0]
            return aliasMap[only.shortCode] ?: only.alias
        }
        return ""
    }

    private fun buildProtocolTitle(themeKey: AgentProtocolThemeKey, senderAlias: String): String {
        val hasSender = senderAlias.isNotEmpty()
        return when (themeKey) {
            AgentProtocolThemeKey.REQ -> if (hasSender) "收到来自 $senderAlias 的请求" else "收到 Agent 协同请求"
            AgentProtocolThemeKey.ACK -> if (hasSender) "收到来自 $senderAlias 的回执" else "收到 Agent 协同回执"
            AgentProtocolThemeKey.DONE_REWORK -> if (hasSender) "收到来自 $senderAlias 的退回意见" else "收到 Agent 复核意见"
            AgentProtocolThemeKey.DONE_PASS -> if (hasSender) "收到来自 $senderAlias 的答复" else "收到 Agent 协同答复"
            AgentProtocolThemeKey.PING -> if (hasSender) "收到来自 $senderAlias 的催办" else "收到 Agent 进度催办"
            AgentProtocolThemeKey.PROGRESS -> if (hasSender) "收到来自 $senderAlias 的进展同步" else "收到 Agent 进展同步"
            AgentProtocolThemeKey.ROUNDTABLE -> "圆桌会议"
        }
    }

    private data class OutboundReceiptMeta(
        val themeKey: AgentProtocolThemeKey,
        val badgeLabel: String,
        val title: String
    )

    private fun buildOutboundReceiptMeta(kind: AgentProtocolKind, peerAlias: String): OutboundReceiptMeta {
        val hasPeer = peerAlias.isNotEmpty()
        return when (kind) {
            AgentProtocolKind.ACK -> OutboundReceiptMeta(
                themeKey = AgentProtocolThemeKey.ACK,
                badgeLabel = "已回执",
                title = if (hasPeer) "已向 $peerAlias 回复确认" else "已发出协同回执"
            )
            AgentProtocolKind.PING -> OutboundReceiptMeta(
                themeKey = AgentProtocolThemeKey.PING,
                badgeLabel = "催办",
                title = if (hasPeer) "已向 $peerAlias 发送催办" else "已发出进度催办"
            )
            AgentProtocolKind.NOTE -> OutboundReceiptMeta(
                themeKey = AgentProtocolThemeKey.PROGRESS,
                badgeLabel = "说明",
                title = if (hasPeer) "已向 $peerAlias 发送协同说明" else "已发出协同说明"
            )
            else -> OutboundReceiptMeta(
                themeKey = AgentProtocolThemeKey.PROGRESS,
                badgeLabel = "进展",
                title = if (hasPeer) "已向 $peerAlias 同步进展" else "已发出进展同步"
            )
        }
    }

    private fun resolveOutboundPeerAlias(
        probeSentence: String,
        tagMention: String,
        reqId: String,
        selfShortCode: String,
        aliasMap: Map<String, String>
    ): String {
        val selfShort = normalizeShortCode(selfShortCode)

        // Priority 1: Explicit `@alias` immediately following outbound preposition/verb in head sentence
        val aliasM = ASSISTANT_TARGET_ALIAS_RE.find(probeSentence)
        if (aliasM != null) {
            val found = aliasM.groupValues.getOrNull(1).orEmpty()
            if (found.isNotEmpty()) return found
        }
        if (tagMention.startsWith("@")) {
            val cleanTagMention = ASSISTANT_CLEAN_MENTION_RE.replace(tagMention, "").trim()
            if (cleanTagMention.length > 1) return cleanTagMention
        }

        // Priority 2: `(#xxxx)` short code in head sentence resolved via aliasMap (excluding selfShortCode)
        val shortM = ASSISTANT_TARGET_SHORT_RE.find(probeSentence)
        if (shortM != null) {
            val code = normalizeShortCode(shortM.groupValues.getOrNull(1))
            if (code.isNotEmpty() && code != selfShort) {
                aliasMap[code]?.let { return it }
            }
        }

        // Priority 3: `REQ-<4-char>` short code resolved via aliasMap (excluding selfShortCode)
        val reqShortM = REQ_SHORT_CODE_RE.find(reqId)
        if (reqShortM != null) {
            val reqShort = normalizeShortCode(reqShortM.groupValues.getOrNull(1))
            if (reqShort.isNotEmpty() && reqShort != selfShort) {
                aliasMap[reqShort]?.let { return it }
            }
        }

        // Priority 4: Unknown -> empty string (fallback generic title)
        return ""
    }

    private fun parseAssistantOutboundReceipt(
        rawText: String,
        selfShortCode: String,
        aliasMap: Map<String, String>
    ): ParsedAgentProtocolMessage? {
        if (rawText.isBlank()) return null
        val normalized = rawText.replace("\r\n", "\n").replace("\r", "\n")
        val trimmedHead = normalized.removePrefix("\uFEFF").trimStart()
        if (trimmedHead.isEmpty()) return null

        val nlIdx = trimmedHead.indexOf('\n')
        val rawFirstLine = (if (nlIdx >= 0) trimmedHead.substring(0, nlIdx) else trimmedHead).trim()
        if (
            rawFirstLine.isEmpty() ||
            rawFirstLine.startsWith("```") ||
            rawFirstLine.startsWith("~~~") ||
            rawFirstLine.startsWith(">") ||
            rawFirstLine.startsWith("[引用消息")
        ) {
            return null
        }

        // Inline Markdown shell-stripping probe (only for matching/extraction; rawText stays untouched for expansion)
        val head120 = rawFirstLine.take(120)
        val strippedHead = ASSISTANT_INLINE_SHELL_RE.replace(head120, "").trim()
        if (strippedHead.isEmpty()) return null

        // Hard redline: NEVER fold DONE verdicts even if another tag co-occurs in the same head sentence
        val firstSentence = strippedHead.substringBefore('。')
        if (ASSISTANT_DONE_TAG_GUARD_RE.containsMatchIn(firstSentence)) return null

        var match: MatchResult? = null
        var matchEnd = 0

        // Path A: Strict head tag (`[ACK|PROGRESS|PROG|PING|NOTE REQ-...]`)
        val strictM = ASSISTANT_STRICT_HEAD_TAG_RE.find(strippedHead)
        if (strictM != null) {
            match = strictM
            matchEnd = strictM.range.last + 1
        } else {
            // Path B: Natural-language outbound receipt sentence in first line (head 120 chars, first sentence)
            val head24 = firstSentence.take(24)
            val hasIntent = ASSISTANT_OUTBOUND_INTENT_A_RE.containsMatchIn(head24) ||
                ASSISTANT_OUTBOUND_INTENT_B_RE.containsMatchIn(firstSentence.take(40))
            if (hasIntent && ASSISTANT_OUTBOUND_VERB_RE.containsMatchIn(firstSentence)) {
                val inlineM = ASSISTANT_INLINE_ACTION_TAG_RE.find(firstSentence)
                if (inlineM != null) {
                    match = inlineM
                    matchEnd = inlineM.range.last + 1
                }
            }
        }

        val matched = match ?: return null
        val rawKind = matched.groupValues.getOrNull(1).orEmpty().uppercase(Locale.US)
        val kind = when (rawKind) {
            "ACK" -> AgentProtocolKind.ACK
            "PROGRESS", "PROG" -> AgentProtocolKind.PROGRESS
            "PING" -> AgentProtocolKind.PING
            "NOTE" -> AgentProtocolKind.NOTE
            else -> return null
        }
        val reqId = matched.groupValues.getOrNull(2).orEmpty().trim()
        val tagMention = matched.groupValues.getOrNull(3).orEmpty().trim()
        if (reqId.isEmpty() || PLACEHOLDER_REQ_RE.containsMatchIn(reqId)) return null

        val peerAlias = resolveOutboundPeerAlias(
            probeSentence = firstSentence,
            tagMention = tagMention,
            reqId = reqId,
            selfShortCode = selfShortCode,
            aliasMap = aliasMap
        )
        val meta = buildOutboundReceiptMeta(kind, peerAlias)

        // Build concise single-line summary from text after tag (or next non-empty line)
        val fullFirstStripped = ASSISTANT_INLINE_SHELL_RE.replace(rawFirstLine.take(240), "").trim()
        var afterTag = if (matchEnd <= fullFirstStripped.length) {
            ASSISTANT_AFTER_TAG_TRIM_RE.replace(fullFirstStripped.substring(matchEnd), "").trim()
        } else {
            ""
        }
        if (afterTag.isEmpty() && nlIdx >= 0) {
            val nextSliceEnd = min(trimmedHead.length, nlIdx + 300)
            val nextLine = trimmedHead.substring(nlIdx + 1, nextSliceEnd)
                .lineSequence()
                .map { it.trim() }
                .firstOrNull { it.isNotEmpty() }
                .orEmpty()
            afterTag = ASSISTANT_INLINE_SHELL_RE.replace(nextLine, "").trim()
        }
        val summary = if (afterTag.length > 96) "${afterTag.take(95).trimEnd()}…" else afterTag
        val blocks = parseStructuredBody(normalized.take(MAX_INPUT_CHARS))

        return ParsedAgentProtocolMessage(
            kind = kind,
            themeKey = meta.themeKey,
            reqId = reqId,
            allTags = listOf(AgentProtocolTag(kind = kind, reqId = reqId, mention = tagMention)),
            verdict = "",
            badgeLabel = meta.badgeLabel,
            senderAlias = "",
            title = meta.title,
            summary = summary,
            bodyText = rawText,
            blocks = blocks,
            hasFootnotes = false,
            footnoteSummary = "",
            footnoteRaw = "",
            aliasMappings = emptyList(),
            rawText = rawText,
            isOutboundReceipt = true,
            direction = "outbound",
            peerAlias = peerAlias
        )
    }

    /**
     * Pure-JVM helper to evaluate assistant message rendering:
     * enforces streaming/attachment gates and confirms `thinking` is preserved above outbound receipt cards.
     */
    fun evaluateAssistantRender(
        text: String,
        thinking: String = "",
        status: String = "",
        isStreaming: Boolean = false,
        hasImages: Boolean = false,
        hasAttachments: Boolean = false,
        hasQuote: Boolean = false,
        roundtableMeta: RoundtableChatMeta? = null,
        ctx: AgentProtocolParseContext = AgentProtocolParseContext()
    ): AssistantProtocolRenderDecision {
        val parsed = parse(
            AgentProtocolMessageInput(
                role = "assistant",
                text = text,
                hasImages = hasImages,
                hasAttachments = hasAttachments,
                hasQuote = hasQuote,
                status = status,
                isStreaming = isStreaming,
                roundtableMeta = roundtableMeta
            ),
            ctx
        )
        return AssistantProtocolRenderDecision(
            parsed = parsed,
            preserveThinkingAboveCard = parsed != null && parsed.isOutboundReceipt && thinking.isNotBlank()
        )
    }

    /**
     * Strips ALL Roundtable machine tracking noise (`RT-xxxx-Rx-Sx`, `RTFF`, `[REQ RT-...]`,
     * `[DONE RT-...]`, `<!-- RT:... -->`, reply-instruction footer, alias mapping, reply guide)
     * while preserving fenced Markdown code blocks verbatim.
     */
    fun sanitizeRoundtableText(raw: String): String {
        if (raw.isBlank()) return ""
        val normalized = raw.take(MAX_INPUT_CHARS).replace("\r\n", "\n").replace("\r", "\n")
        val lines = normalized.split('\n')
        val out = ArrayList<String>(lines.size)
        var inFence = false
        for (line in lines) {
            val trimmedStart = line.trimStart()
            if (trimmedStart.startsWith("```") || trimmedStart.startsWith("~~~")) {
                inFence = !inFence
                out.add(line)
                continue
            }
            if (inFence) {
                out.add(line)
                continue
            }
            val trimmed = line.trim()
            if (trimmed.isNotEmpty() && (
                    RT_REPLY_FOOTER_RE.matches(trimmed) ||
                    ALIAS_MAPPING_LINE_RE.matches(trimmed) ||
                    REPLY_GUIDE_HEADER_RE.containsMatchIn(trimmed)
                )
            ) {
                continue
            }
            var cleaned = RT_INLINE_COMMENT_RE.replace(line, "")
            cleaned = RT_INLINE_BRACKET_RE.replace(cleaned, "")
            cleaned = RT_INLINE_BARE_RE.replace(cleaned, "")
            if (cleaned.isBlank() && line.isNotBlank()) {
                continue
            }
            // Collapse leading whitespace only when a leading machine tag was stripped
            if (cleaned != line && cleaned.startsWith(" ")) {
                cleaned = cleaned.trimStart()
            }
            out.add(cleaned.trimEnd())
        }
        val firstPass = out.joinToString("\n").trim()
        return RoundtableV2Logic.stripMachineProtocolNoise(firstPass)
    }

    /**
     * Fast linear check for legacy servers (no `roundtable_meta`) to detect Roundtable messages
     * anchored at the head of the text (never matching mid-sentence mentions in normal human chat).
     */
    fun looksLikeLegacyRoundtableText(rawText: String): Boolean {
        if (rawText.isBlank()) return false
        val head = rawText.take(512).replace("\r\n", "\n").replace("\r", "\n").trimStart()
        if (head.isEmpty()) return false
        val firstLine = head.substringBefore('\n')
        if (RT_LEADING_BRACKET_RE.containsMatchIn(firstLine) ||
            RT_LEADING_COMMENT_RE.containsMatchIn(firstLine) ||
            RT_LEADING_BARE_RE.containsMatchIn(firstLine)
        ) {
            return true
        }
        return false
    }

    fun buildRoundtableCardTitle(topic: String, round: Int = 0): String {
        val cleanTopic = sanitizeRoundtableText(topic).trim()
        return buildString {
            append("圆桌会议")
            if (round > 0) append(" · 第 ").append(round).append(" 轮")
            if (cleanTopic.isNotEmpty()) append(" · ").append(cleanTopic)
        }
    }

    fun formatRoundtableMetaBadge(parsed: ParsedAgentProtocolMessage): String {
        val meta = RoundtableChatMeta(
            roundtableId = parsed.roundtableId,
            topic = parsed.roundtableTopic,
            round = parsed.roundtableRound,
            maxRounds = parsed.roundtableMaxRounds,
            phaseLabel = parsed.roundtablePhaseLabel,
            seatId = parsed.roundtableSeatId,
            kind = if (parsed.roundtableDirectionLabel == "我的发言") "reply" else "prompt",
            summary = parsed.summary,
            collapsedByDefault = parsed.collapsedByDefault
        )
        val formatted = RoundtableV2Logic.formatPersonalChatCardBadge(meta)
        return if (formatted == "圆桌会议") "" else formatted
    }

    private fun extractRoundtableIdFromText(raw: String): String {
        val head = raw.take(1024)
        RT_COMMENT_ID_RE.find(head)?.let { m ->
            val id = m.groupValues[1].trim()
            if (id.isNotEmpty()) return id
        }
        RT_ID_FULL_RE.find(head)?.let { m ->
            val hex = m.groupValues[1].trim().lowercase(Locale.US)
            if (hex.isNotEmpty()) return "rt_$hex"
        }
        RT_COMMENT_HEX_RE.find(head)?.let { m ->
            val hex = m.groupValues[1].trim().lowercase(Locale.US)
            if (hex.isNotEmpty()) return "rt_$hex"
        }
        RT_SHORT_HEX_RE.find(head)?.let { m ->
            val hex = m.groupValues[1].trim().lowercase(Locale.US)
            if (hex.isNotEmpty()) return "rt_$hex"
        }
        return ""
    }

    private fun extractRoundtableSeatFromText(raw: String): String {
        val m = RT_ID_FULL_RE.find(raw.take(512)) ?: return ""
        val seatNum = m.groupValues[3].toIntOrNull() ?: return ""
        return if (seatNum > 0) "s$seatNum" else ""
    }

    private fun extractRoundtableRoundMeta(raw: String): Triple<Int, Int, String> {
        val head = raw.take(1024)
        var round = 0
        var maxRounds = 0
        var phaseLabel = ""
        RT_HEADER_META_RE.find(head)?.let { m ->
            round = m.groupValues[1].toIntOrNull() ?: 0
            maxRounds = m.groupValues[2].toIntOrNull() ?: 0
            phaseLabel = m.groupValues[3].trim()
        }
        if (round <= 0) {
            RT_ID_FULL_RE.find(head)?.let { m ->
                round = m.groupValues[2].toIntOrNull() ?: 0
            }
        }
        if (round <= 0) {
            RT_ROUND_FALLBACK_RE.find(head)?.let { m ->
                round = m.groupValues[1].toIntOrNull() ?: 0
                if (maxRounds <= 0) maxRounds = m.groupValues[2].toIntOrNull() ?: 0
            }
        }
        return Triple(round, maxRounds, phaseLabel)
    }

    private fun extractRoundtableTopicFromText(cleanBody: String): String {
        for (rawLine in cleanBody.lineSequence().take(16)) {
            val trimmed = rawLine.trim()
            if (trimmed.isEmpty()) continue
            RT_TOPIC_BRACKET_RE.matchEntire(trimmed)?.let { m ->
                val t = sanitizeRoundtableText(m.groupValues[1]).trim()
                if (t.isNotEmpty()) return t
            }
            RT_TOPIC_COLON_RE.matchEntire(trimmed)?.let { m ->
                val t = sanitizeRoundtableText(m.groupValues[1]).trim()
                if (t.isNotEmpty()) return t
            }
        }
        return ""
    }

    private fun extractRoundtableSummary(cleanBody: String, cleanTopic: String): String {
        val picked = ArrayList<String>(2)
        var inFence = false
        for (rawLine in cleanBody.lineSequence()) {
            val trimmed = rawLine.trim()
            if (trimmed.startsWith("```") || trimmed.startsWith("~~~")) {
                inFence = !inFence
                continue
            }
            if (inFence || trimmed.isEmpty()) continue
            if (RT_BOILERPLATE_LINE_RE.containsMatchIn(trimmed)) continue
            val strippedMd = trimmed
                .removePrefix("### ")
                .removePrefix("## ")
                .removePrefix("# ")
                .removePrefix("- ")
                .removePrefix("* ")
                .removePrefix("> ")
                .trim()
            if (strippedMd.isEmpty()) continue
            if (cleanTopic.isNotEmpty() && strippedMd == cleanTopic) continue
            picked.add(strippedMd)
            if (picked.size >= 2) break
        }
        val joined = picked.joinToString(" ").trim()
        return if (joined.length > 120) "${joined.take(119).trimEnd()}…" else joined
    }

    private fun buildRoundtableParsedMessage(
        input: AgentProtocolMessageInput,
        meta: RoundtableChatMeta?
    ): ParsedAgentProtocolMessage {
        val cleanBody = sanitizeRoundtableText(input.text)
        val (inferredRound, inferredMaxRounds, inferredPhase) = extractRoundtableRoundMeta(input.text)
        val roundtableId = meta?.roundtableId?.trim().orEmpty().ifBlank { extractRoundtableIdFromText(input.text) }
        val round = (meta?.round ?: 0).let { if (it > 0) it else inferredRound }
        val maxRounds = (meta?.maxRounds ?: 0).let { if (it > 0) it else inferredMaxRounds }
        val phaseLabel = sanitizeRoundtableText(meta?.phaseLabel.orEmpty()).ifBlank { inferredPhase }
        val seatId = meta?.seatId?.trim().orEmpty().ifBlank { extractRoundtableSeatFromText(input.text) }
        val cleanTopic = sanitizeRoundtableText(meta?.topic.orEmpty()).ifBlank { extractRoundtableTopicFromText(cleanBody) }
        val isReply = when {
            meta != null && meta.kind.equals("reply", ignoreCase = true) -> true
            meta != null && meta.kind.equals("prompt", ignoreCase = true) -> false
            else -> input.role.trim().equals("assistant", ignoreCase = true)
        }
        val directionLabel = if (isReply) "我的发言" else "收到派发"
        val title = buildRoundtableCardTitle(cleanTopic, round)
        val rawSummary = sanitizeRoundtableText(meta?.summary.orEmpty()).trim()
        val summary = if (rawSummary.isNotEmpty()) {
            if (rawSummary.length > 120) "${rawSummary.take(119).trimEnd()}…" else rawSummary
        } else {
            extractRoundtableSummary(cleanBody, cleanTopic)
        }
        val blocks = parseStructuredBody(cleanBody)
        return ParsedAgentProtocolMessage(
            kind = AgentProtocolKind.ROUNDTABLE,
            themeKey = AgentProtocolThemeKey.ROUNDTABLE,
            reqId = "",
            allTags = emptyList(),
            verdict = "",
            badgeLabel = AgentProtocolThemeKey.ROUNDTABLE.defaultBadgeLabel,
            senderAlias = "",
            title = title,
            summary = summary,
            bodyText = cleanBody,
            blocks = blocks,
            hasFootnotes = false,
            footnoteSummary = "",
            footnoteRaw = "",
            aliasMappings = emptyList(),
            rawText = cleanBody,
            isRoundtable = true,
            roundtableId = roundtableId,
            roundtableTopic = cleanTopic,
            roundtableRound = round,
            roundtableMaxRounds = maxRounds,
            roundtablePhaseLabel = phaseLabel,
            roundtableDirectionLabel = directionLabel,
            roundtableSeatId = seatId,
            collapsedByDefault = meta?.collapsedByDefault ?: true
        )
    }

    fun shortenDisplayPath(rawPath: String, maxLen: Int = 42): String {
        if (rawPath.length <= maxLen) return rawPath
        val sep = if (rawPath.contains('\\') && !rawPath.contains('/')) '\\' else '/'
        val parts = rawPath.split('/', '\\')
        if (parts.size <= 2) {
            return rawPath.take(max(8, maxLen - 14)) + "…" + rawPath.takeLast(12)
        }
        val tail = parts.takeLast(2).joinToString(sep.toString())
        val head = parts.firstOrNull().orEmpty()
        val candidate = "$head${sep}…$sep$tail"
        if (candidate.length <= maxLen) return candidate
        val fileOnly = parts.last()
        if (fileOnly.length + 4 <= maxLen) return "…$sep$fileOnly"
        return "…" + fileOnly.takeLast(max(1, maxLen - 1))
    }

    fun extractInlineTokens(line: String): List<AgentInlineToken> {
        if (line.isEmpty()) return emptyList()
        val out = ArrayList<AgentInlineToken>()
        var lastIdx = 0
        var guard = 0
        for (m in FILE_PATH_RE.findAll(line)) {
            if (++guard > 120) break
            val matched = m.value
            if (matched.startsWith("http://", ignoreCase = true) ||
                matched.startsWith("https://", ignoreCase = true)
            ) continue
            var trimmedPath = matched
            while (trimmedPath.length > 3 && trimmedPath.last() in ".,;:!?)") {
                trimmedPath = trimmedPath.dropLast(1)
            }
            val start = m.range.first
            if (start < lastIdx) continue
            if (start > lastIdx) {
                out.add(AgentInlineToken.Text(line.substring(lastIdx, start)))
            }
            out.add(AgentInlineToken.FilePath(trimmedPath, shortenDisplayPath(trimmedPath)))
            lastIdx = start + trimmedPath.length
        }
        if (lastIdx < line.length) {
            out.add(AgentInlineToken.Text(line.substring(lastIdx)))
        }
        return out
    }

    fun parseStructuredBody(bodyText: String): List<AgentStructuredBlock> {
        val safe = bodyText.take(MAX_INPUT_CHARS).replace("\r\n", "\n").replace("\r", "\n")
        val lines = safe.split('\n')
        val blocks = ArrayList<AgentStructuredBlock>()
        var curListOrdered: Boolean? = null
        var curItems = ArrayList<AgentStructuredListItem>()

        fun flushList() {
            val ord = curListOrdered
            if (ord != null && curItems.isNotEmpty()) {
                blocks.add(AgentStructuredBlock.ListBlock(ord, curItems))
                curItems = ArrayList()
            }
            curListOrdered = null
        }

        for (rawLine in lines) {
            val trimmed = rawLine.trim()
            if (trimmed.isEmpty()) {
                flushList()
                continue
            }

            val brHead = BRACKET_HEADING_RE.matchEntire(trimmed)
            if (brHead != null) {
                flushList()
                blocks.add(AgentStructuredBlock.Heading(brHead.groupValues[1].trim()))
                val tail = brHead.groupValues[2].trim()
                if (tail.isNotEmpty()) {
                    blocks.add(AgentStructuredBlock.Paragraph(tail, extractInlineTokens(tail)))
                }
                continue
            }

            val mdHead = MD_HEADING_RE.matchEntire(trimmed)
            if (mdHead != null) {
                flushList()
                blocks.add(AgentStructuredBlock.Heading(mdHead.groupValues[1].trim()))
                continue
            }

            val ordM = ORDERED_LIST_RE.matchEntire(trimmed)
            if (ordM != null) {
                if (curListOrdered != true) {
                    flushList()
                    curListOrdered = true
                }
                val itemText = ordM.groupValues[2]
                curItems.add(AgentStructuredListItem(ordM.groupValues[1], itemText, extractInlineTokens(itemText)))
                continue
            }

            val bulM = BULLET_LIST_RE.matchEntire(trimmed)
            if (bulM != null) {
                if (curListOrdered != false) {
                    flushList()
                    curListOrdered = false
                }
                val itemText = bulM.groupValues[2]
                curItems.add(AgentStructuredListItem("•", itemText, extractInlineTokens(itemText)))
                continue
            }

            flushList()
            blocks.add(AgentStructuredBlock.Paragraph(trimmed, extractInlineTokens(trimmed)))
        }
        flushList()
        return blocks
    }

    /**
     * Conservative parser for Agent cross-session protocol messages (§1.1 - §1.4)
     * and Roundtable 3.0 personal-chat messages (explicit `roundtableMeta` + legacy `RT-`/`RTFF` fallback).
     * Returns null for any regular human user message.
     */
    fun parse(input: AgentProtocolMessageInput, ctx: AgentProtocolParseContext = AgentProtocolParseContext()): ParsedAgentProtocolMessage? {
        // 1. Explicit Roundtable 3.0 server projection (`roundtable_meta`) always wins for both user & assistant.
        if (input.roundtableMeta != null) {
            return buildRoundtableParsedMessage(input, input.roundtableMeta)
        }

        val roleLow = input.role.trim().lowercase(Locale.US)
        if (input.text.isBlank()) return null

        val hasAttachmentsOrQuote = input.isVoice || input.hasImages || input.hasAttachments || input.hasQuote

        // 2. Legacy server fallback (no `roundtable_meta`): anchored RT-/RTFF/<!-- RT:... --> detection
        //    for both user prompts and assistant replies, without mis-folding mid-sentence mentions.
        if (roleLow == "assistant") {
            if (looksLikeLegacyRoundtableText(input.text)) {
                return buildRoundtableParsedMessage(input, null)
            }
            // 3. Path 3 (REQ-3e11-635): Assistant outbound procedural receipts (ACK | PROGRESS | PROG | PING | NOTE)
            val statusLow = input.status.trim().lowercase(Locale.US)
            if (input.isStreaming || statusLow == "streaming" || statusLow == "running" || hasAttachmentsOrQuote) {
                return null
            }
            val aliasMap = normalizeAliasMap(ctx.aliasMap)
            return parseAssistantOutboundReceipt(
                rawText = input.text,
                selfShortCode = ctx.selfShortCode,
                aliasMap = aliasMap
            )
        }
        if (roleLow != "user") return null
        if (hasAttachmentsOrQuote) return null

        val normalized = input.text.replace("\r\n", "\n").replace("\r", "\n")
        val trimmedHead = normalized.trimStart()
        if (trimmedHead.isEmpty() || trimmedHead.startsWith("[引用消息")) return null

        if (looksLikeLegacyRoundtableText(trimmedHead)) {
            return buildRoundtableParsedMessage(input, null)
        }

        val bounded = normalized.take(MAX_INPUT_CHARS)
        val footnotes = extractTechnicalFootnotes(bounded)
        val cleanText = footnotes.cleanText
        if (cleanText.isEmpty()) return null

        val nlIdx = cleanText.indexOf('\n')
        val firstLine = (if (nlIdx >= 0) cleanText.substring(0, nlIdx) else cleanText).trim()
        if (!firstLine.startsWith("[")) return null

        val matchedTags = ArrayList<AgentProtocolTag>()
        var cursor = 0
        var count = 0
        while (count < 8 && cursor < firstLine.length) {
            while (cursor < firstLine.length && (firstLine[cursor] == ' ' || firstLine[cursor] == '\t')) {
                cursor++
            }
            if (cursor >= firstLine.length || firstLine[cursor] != '[') break
            val sliceEnd = min(firstLine.length, cursor + 160)
            val m = SINGLE_TAG_RE.find(firstLine.substring(cursor, sliceEnd)) ?: break
            val kind = AgentProtocolKind.fromWire(m.groupValues[1])
            val reqId = m.groupValues[2]
            val mention = m.groupValues[3]
            cursor += m.value.length
            count++
            if (!PLACEHOLDER_REQ_RE.containsMatchIn(reqId)) {
                matchedTags.add(AgentProtocolTag(kind, reqId, mention))
            }
        }
        if (matchedTags.isEmpty()) return null

        var primary = matchedTags[0]
        for (i in 1 until matchedTags.size) {
            if (matchedTags[i].kind.priority > primary.kind.priority) {
                primary = matchedTags[i]
            }
        }

        val firstLineRest = firstLine.substring(cursor).trim()
        val restLines = if (nlIdx >= 0) cleanText.substring(nlIdx + 1) else ""
        val bodyAfterTags = listOf(firstLineRest, restLines).filter { it.isNotBlank() }.joinToString("\n").trim()

        // Extract explicit verdict ONLY for DONE cards, preferring earliest standalone token in first line / head
        val verdict = if (primary.kind == AgentProtocolKind.DONE) {
            val firstNonEmptyLine = bodyAfterTags.lineSequence().firstOrNull { it.isNotBlank() }?.trim()?.take(120).orEmpty()
            val headProbe = bodyAfterTags.take(120)
            val m = VERDICT_TOKEN_RE.find(firstNonEmptyLine) ?: VERDICT_TOKEN_RE.find(headProbe)
            m?.groupValues?.getOrNull(1)?.uppercase(Locale.US).orEmpty()
        } else {
            ""
        }

        val themeKey = when (primary.kind) {
            AgentProtocolKind.ROUNDTABLE -> AgentProtocolThemeKey.ROUNDTABLE
            AgentProtocolKind.DONE -> if (verdict in REWORK_VERDICTS) {
                AgentProtocolThemeKey.DONE_REWORK
            } else {
                AgentProtocolThemeKey.DONE_PASS
            }
            AgentProtocolKind.ACK -> AgentProtocolThemeKey.ACK
            AgentProtocolKind.PING -> AgentProtocolThemeKey.PING
            AgentProtocolKind.PROGRESS, AgentProtocolKind.NOTE -> AgentProtocolThemeKey.PROGRESS
            AgentProtocolKind.REQ -> AgentProtocolThemeKey.REQ
        }

        val badgeLabel = if (primary.kind == AgentProtocolKind.DONE && verdict.isNotEmpty()) verdict else themeKey.defaultBadgeLabel
        val aliasMap = normalizeAliasMap(ctx.aliasMap)
        val senderAlias = resolveSenderAlias(
            primaryKind = primary.kind,
            reqId = primary.reqId,
            bodyAfterTags = bodyAfterTags,
            selfShortCode = ctx.selfShortCode,
            aliasMap = aliasMap,
            aliasMappings = footnotes.aliasMappings,
            replyGuideShort = footnotes.replyGuideShort
        )
        val title = buildProtocolTitle(themeKey, senderAlias)
        val summaryRaw = firstLineRest.ifBlank {
            bodyAfterTags.lineSequence().firstOrNull { it.isNotBlank() }?.trim().orEmpty()
        }
        val summary = if (summaryRaw.length > 96) "${summaryRaw.take(95).trimEnd()}…" else summaryRaw
        val blocks = parseStructuredBody(bodyAfterTags)

        val fnParts = ArrayList<String>()
        if (footnotes.aliasMappings.isNotEmpty()) {
            fnParts.add("别名映射 (${footnotes.aliasMappings.size})")
        } else if (footnotes.rawAliasLines.isNotEmpty()) {
            fnParts.add("别名映射")
        }
        if (footnotes.replyGuide.isNotEmpty()) {
            fnParts.add("协同指引")
        }
        val fnSummary = if (fnParts.isNotEmpty()) "技术附注：${fnParts.joinToString(" · ")}" else ""
        val fnRaw = buildList {
            addAll(footnotes.rawAliasLines)
            if (footnotes.replyGuide.isNotEmpty()) add(footnotes.replyGuide)
        }.joinToString("\n")

        return ParsedAgentProtocolMessage(
            kind = primary.kind,
            themeKey = themeKey,
            reqId = primary.reqId,
            allTags = matchedTags,
            verdict = verdict,
            badgeLabel = badgeLabel,
            senderAlias = senderAlias,
            title = title,
            summary = summary,
            bodyText = bodyAfterTags,
            blocks = blocks,
            hasFootnotes = fnParts.isNotEmpty(),
            footnoteSummary = fnSummary,
            footnoteRaw = fnRaw,
            aliasMappings = footnotes.aliasMappings,
            rawText = input.text
        )
    }

    private val PATH_LINE_SUFFIX_RE = Regex(":\\d+(?:-\\d+)?$")
    private val WIN_ABS_PATH_RE = Regex("^[A-Za-z]:[/\\\\].+")

    /**
     * Distinguishes absolute filesystem paths (file preview/download) from repo-relative paths (copy).
     */
    fun isAbsoluteClickablePath(rawPath: String): Boolean {
        val clean = PATH_LINE_SUFFIX_RE.replace(rawPath.trim(), "")
        if (clean.isEmpty()) return false
        return clean.startsWith("file://", ignoreCase = true) ||
            WIN_ABS_PATH_RE.matches(clean) ||
            (clean.startsWith("/") && !clean.startsWith("//"))
    }
}

// --- Pure-JVM User Message Navigation Calculator (shared by RecyclerView dock) ---

enum class ChatNavDockSide(val prefValue: String) {
    RIGHT("right"),
    LEFT("left");

    fun flipped(): ChatNavDockSide = if (this == RIGHT) LEFT else RIGHT

    companion object {
        const val PREF_KEY = "chat_nav_dock_side"

        fun fromPref(raw: String?): ChatNavDockSide =
            if (raw?.trim().equals("left", ignoreCase = true)) LEFT else RIGHT
    }
}

data class UserJumpResult(
    val found: Boolean,
    val targetAdapterPos: Int,
    val ordinal: Int,
    val total: Int,
    val canJumpPrev: Boolean,
    val canJumpNext: Boolean
)

data class VisibleItemBottom(
    val adapterPos: Int,
    val bottomPx: Int
)

object ChatUserNavLogic {
    const val JUMP_TOP_OFFSET_DP = 16f
    // Matches JUMP_TOP_OFFSET_DP + 4dp (20dp) so any single-line bubble placed at top=16dp is recognized as current anchor
    const val ANCHOR_REF_BOTTOM_DP = JUMP_TOP_OFFSET_DP + 4f

    fun resolveAnchorAdapterPosition(
        visibleItems: List<VisibleItemBottom>,
        fallbackFirstVisible: Int,
        refBottomPx: Int
    ): Int {
        for (item in visibleItems) {
            if (item.bottomPx > refBottomPx) {
                return item.adapterPos
            }
        }
        return fallbackFirstVisible
    }

    fun collectRealUserMessageIndices(
        messages: List<AgentProtocolMessageInput>,
        ctx: AgentProtocolParseContext = AgentProtocolParseContext()
    ): List<Int> {
        val out = ArrayList<Int>()
        for (i in messages.indices) {
            val m = messages[i]
            if (!m.role.trim().equals("user", ignoreCase = true)) continue
            if (m.roundtableMeta != null) continue
            if (AgentProtocolParser.parse(m, ctx) != null) continue
            out.add(i)
        }
        return out
    }

    fun resolveJumpTarget(
        userIndices: List<Int>,
        anchorPos: Int,
        direction: Int // -1 = prev (earlier), +1 = next (later)
    ): UserJumpResult {
        val total = userIndices.size
        if (total == 0) {
            return UserJumpResult(false, -1, 0, 0, false, false)
        }
        val pickedIdx = if (direction < 0) {
            userIndices.indexOfLast { it < anchorPos }
        } else {
            userIndices.indexOfFirst { it > anchorPos }
        }
        if (pickedIdx < 0) {
            return UserJumpResult(
                found = false,
                targetAdapterPos = -1,
                ordinal = 0,
                total = total,
                canJumpPrev = userIndices.first() < anchorPos,
                canJumpNext = userIndices.last() > anchorPos
            )
        }
        return UserJumpResult(
            found = true,
            targetAdapterPos = userIndices[pickedIdx],
            ordinal = pickedIdx + 1,
            total = total,
            canJumpPrev = pickedIdx > 0,
            canJumpNext = pickedIdx < total - 1
        )
    }

    fun computeBoundaryState(userIndices: List<Int>, anchorPos: Int): Pair<Boolean, Boolean> {
        if (userIndices.size < 2) return false to false
        val canPrev = userIndices.first() < anchorPos
        val canNext = userIndices.last() > anchorPos
        return canPrev to canNext
    }

    fun computeEffectiveBoundaryState(
        userIndices: List<Int>,
        anchorPos: Int,
        canScrollUp: Boolean,
        canScrollDown: Boolean
    ): Pair<Boolean, Boolean> {
        val (canPrev, canNext) = computeBoundaryState(userIndices, anchorPos)
        return (canPrev && canScrollUp) to (canNext && canScrollDown)
    }

    fun formatJumpBadge(ordinal: Int, total: Int): String {
        if (total <= 0) return ""
        val clamped = ordinal.coerceIn(1, total)
        return "我 $clamped / $total"
    }
}

// ============================================================================
// Android Native Collapsed/Expanded Agent Protocol Card Builder (§1.3 & §1.4)
// ============================================================================

object AgentProtocolCardViewHelper {

    /**
     * Builds a native Android Agent Protocol Card with v1.1 Morandi wash background,
     * 3.5dp left semantic accent bar, single-line 44dp collapsible header, structured
     * sections, clickable file path pills, collapsible technical footnotes, and copy/collapse bar.
     */
    fun createProtocolCardView(
        context: Context,
        parsed: ParsedAgentProtocolMessage,
        initiallyExpanded: Boolean = false,
        onToggleExpanded: ((Boolean) -> Unit)? = null,
        onPathClick: ((String) -> Unit)? = null,
        onCopyRaw: ((String) -> Unit)? = null,
        onEnterRoundtable: ((String) -> Unit)? = null,
        expandedContentViewProvider: (() -> View)? = null
    ): View {
        if (parsed.isRoundtable || parsed.themeKey == AgentProtocolThemeKey.ROUNDTABLE) {
            return createRoundtableCardView(
                context = context,
                parsed = parsed,
                initiallyExpanded = initiallyExpanded,
                onToggleExpanded = onToggleExpanded,
                onPathClick = onPathClick,
                onEnterRoundtable = onEnterRoundtable,
                expandedContentViewProvider = expandedContentViewProvider
            )
        }
        val dp = context.resources.displayMetrics.density
        val isDark = ThemeHelper.isNightMode(context)
        val palette = AgentProtocolThemes.colorsFor(parsed.themeKey, isDark)
        var expanded = initiallyExpanded

        val cardRoot = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            background = LeftAccentCardDrawable(
                fillColor = palette.washBg,
                strokeColor = palette.border,
                accentColor = palette.accentBar,
                cornerRadiusPx = 12f * dp,
                strokeWidthPx = max(1f, dp),
                accentWidthPx = 3.5f * dp
            )
            clipToOutline = true
        }

        // --- Collapsible 44dp header (adaptive two-row layout on <420dp screens so title never crushes) ---
        val isCompactWidth = context.resources.configuration.screenWidthDp < 420
        val headerPadV = ((if (isCompactWidth) 8 else 7) * dp).toInt()
        val headerRow = LinearLayout(context).apply {
            orientation = if (isCompactWidth) LinearLayout.VERTICAL else LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (44 * dp).toInt()
            background = createCardHeaderRipple(isDark, 12f * dp)
            setPadding((12 * dp).toInt(), headerPadV, (10 * dp).toInt(), headerPadV)
            isClickable = true
            isFocusable = true
        }

        val iconView = ImageView(context).apply {
            setImageResource(R.drawable.ic_peer_proto_exchange)
            imageTintList = ColorStateList.valueOf(palette.accentBar)
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }

        val titleTv = TextView(context).apply {
            text = parsed.title
            textSize = 12.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(context, R.color.text_primary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }

        // Compact metadata cluster: REQ-ID pill + single verdict/status pill + chevron (all strictly single-line)
        val reqPill = TextView(context).apply {
            text = parsed.reqId
            textSize = 10.5f
            typeface = Typeface.MONOSPACE
            fontFeatureSettings = "tnum"
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            maxWidth = ((if (isCompactWidth) 180 else 136) * dp).toInt()
            background = GradientDrawable().apply {
                cornerRadius = 6f * dp
                setColor(ContextCompat.getColor(context, R.color.bg_badge))
            }
            setPadding((6 * dp).toInt(), (2 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt())
        }

        val badgePill = TextView(context).apply {
            text = parsed.badgeLabel
            textSize = 10.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(palette.badgeFg)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            background = GradientDrawable().apply {
                cornerRadius = 999f * dp
                setColor(palette.badgeBg)
            }
            setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
        }

        val chevronTv = TextView(context).apply {
            text = if (expanded) "收起 ▴\uFE0E" else "展开 ▾\uFE0E"
            textSize = 11f
            setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            maxLines = 1
        }

        if (isCompactWidth) {
            val topLine = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            topLine.addView(
                iconView,
                LinearLayout.LayoutParams((15 * dp).toInt(), (15 * dp).toInt()).apply {
                    marginEnd = (7 * dp).toInt()
                }
            )
            topLine.addView(
                titleTv,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = (6 * dp).toInt()
                }
            )
            topLine.addView(
                chevronTv,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )

            val metaLine = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding((22 * dp).toInt(), 0, 0, 0)
            }
            metaLine.addView(
                reqPill,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginEnd = (6 * dp).toInt()
                }
            )
            metaLine.addView(
                badgePill,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )

            headerRow.addView(topLine, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            headerRow.addView(
                metaLine,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (4 * dp).toInt()
                }
            )
        } else {
            headerRow.addView(
                iconView,
                LinearLayout.LayoutParams((15 * dp).toInt(), (15 * dp).toInt()).apply {
                    marginEnd = (7 * dp).toInt()
                }
            )
            headerRow.addView(
                titleTv,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = (6 * dp).toInt()
                }
            )
            headerRow.addView(
                reqPill,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginEnd = (5 * dp).toInt()
                }
            )
            headerRow.addView(
                badgePill,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginEnd = (5 * dp).toInt()
                }
            )
            headerRow.addView(chevronTv)
        }
        cardRoot.addView(headerRow, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        // --- Expandable structured body ---
        val bodyContainer = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(ContextCompat.getColor(context, R.color.bg_surface))
            visibility = if (expanded) View.VISIBLE else View.GONE
        }
        bodyContainer.addView(
            View(context).apply { setBackgroundColor(ContextCompat.getColor(context, R.color.border_subtle)) },
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, max(1, dp.roundToInt()))
        )

        val innerContent = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPadding((14 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (6 * dp).toInt())
        }

        var bodyPopulated = false
        fun ensureBodyPopulated() {
            if (bodyPopulated) return
            bodyPopulated = true
            val customView = expandedContentViewProvider?.invoke()
            if (customView != null) {
                innerContent.addView(
                    customView,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
                )
            } else {
                for (block in parsed.blocks) {
                    when (block) {
                        is AgentStructuredBlock.Heading -> {
                            val hRow = LinearLayout(context).apply {
                                orientation = LinearLayout.HORIZONTAL
                                gravity = Gravity.CENTER_VERTICAL
                                setPadding(0, (8 * dp).toInt(), 0, (4 * dp).toInt())
                            }
                            hRow.addView(
                                View(context).apply {
                                    background = GradientDrawable().apply {
                                        cornerRadius = 2f * dp
                                        setColor(palette.accentBar)
                                    }
                                },
                                LinearLayout.LayoutParams((3 * dp).toInt(), (14 * dp).toInt()).apply {
                                    marginEnd = (7 * dp).toInt()
                                }
                            )
                            hRow.addView(TextView(context).apply {
                                text = block.text
                                textSize = 13f
                                setTypeface(typeface, Typeface.BOLD)
                                setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                            })
                            innerContent.addView(hRow)
                        }
                        is AgentStructuredBlock.ListBlock -> {
                            for (item in block.items) {
                                val row = LinearLayout(context).apply {
                                    orientation = LinearLayout.HORIZONTAL
                                    gravity = Gravity.TOP
                                    setPadding(0, (2 * dp).toInt(), 0, (3 * dp).toInt())
                                }
                                row.addView(
                                    TextView(context).apply {
                                        text = item.marker
                                        textSize = 12.5f
                                        setTypeface(typeface, Typeface.BOLD)
                                        setTextColor(palette.badgeFg)
                                        setPadding(0, 0, (6 * dp).toInt(), 0)
                                    },
                                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
                                )
                                val itemCol = LinearLayout(context).apply { orientation = LinearLayout.VERTICAL }
                                appendTokensColumn(context, dp, isDark, itemCol, item.tokens, onPathClick)
                                row.addView(itemCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                                innerContent.addView(row)
                            }
                        }
                        is AgentStructuredBlock.Paragraph -> {
                            val pCol = LinearLayout(context).apply {
                                orientation = LinearLayout.VERTICAL
                                setPadding(0, (2 * dp).toInt(), 0, (4 * dp).toInt())
                            }
                            appendTokensColumn(context, dp, isDark, pCol, block.tokens, onPathClick)
                            innerContent.addView(pCol)
                        }
                    }
                }
            }

            // Collapsible technical footnotes (44dp touch height + opaque-mask rounded RippleDrawable)
            if (parsed.hasFootnotes) {
                var fnExpanded = false
                val fnToggle = TextView(context).apply {
                    text = "${parsed.footnoteSummary} ▸\uFE0E"
                    textSize = 11f
                    setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                    minimumHeight = (44 * dp).toInt()
                    gravity = Gravity.CENTER_VERTICAL
                    background = createCardHeaderRipple(isDark, 8f * dp)
                    setPadding((4 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                }
                val fnBody = TextView(context).apply {
                    text = parsed.footnoteRaw
                    textSize = 11f
                    typeface = Typeface.MONOSPACE
                    setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                    setBackgroundColor(ContextCompat.getColor(context, R.color.bg_code_block))
                    setPadding((8 * dp).toInt(), (6 * dp).toInt(), (8 * dp).toInt(), (6 * dp).toInt())
                    setTextIsSelectable(true)
                    visibility = View.GONE
                }
                fnToggle.setOnClickListener {
                    fnExpanded = !fnExpanded
                    fnBody.visibility = if (fnExpanded) View.VISIBLE else View.GONE
                    fnToggle.text = if (fnExpanded) "${parsed.footnoteSummary} ▾\uFE0E" else "${parsed.footnoteSummary} ▸\uFE0E"
                }
                innerContent.addView(fnToggle, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (6 * dp).toInt()
                })
                innerContent.addView(fnBody, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            }
        }
        if (expanded) {
            ensureBodyPopulated()
        }
        bodyContainer.addView(innerContent)

        // Footer toolbar: blank area collapses card (with subtle hint + opaque-mask rounded RippleDrawable);
        // right-side action buttons intercept clicks independently with 44dp touch targets.
        val footerRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (44 * dp).toInt()
            background = createCardHeaderRipple(isDark, 8f * dp)
            setPadding((12 * dp).toInt(), (2 * dp).toInt(), (10 * dp).toInt(), (4 * dp).toInt())
            isClickable = true
            isFocusable = true
            contentDescription = "点击空白处收起协议卡片"
        }
        val footerHintTv = TextView(context).apply {
            text = "点击空白处可收起"
            textSize = 11f
            setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        val footerBtnInsetV = (4 * dp).toInt()
        val copyRawBtn = TextView(context).apply {
            text = "复制原文"
            textSize = 12f
            setTextColor(ContextCompat.getColor(context, R.color.accent_blue_text))
            gravity = Gravity.CENTER
            minimumHeight = (44 * dp).toInt()
            // InsetDrawable MUST be set before setPadding so 44dp touch area is preserved
            background = InsetDrawable(createCardHeaderRipple(isDark, 8f * dp), 0, footerBtnInsetV, 0, footerBtnInsetV)
            setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt())
            isClickable = true
            isFocusable = true
            setOnClickListener {
                if (onCopyRaw != null) {
                    onCopyRaw(parsed.rawText)
                } else {
                    val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                    cm?.setPrimaryClip(ClipData.newPlainText("Agent Protocol", parsed.rawText))
                    Toast.makeText(context, "已复制原始协议文本", Toast.LENGTH_SHORT).show()
                }
            }
        }
        val collapseBtn = TextView(context).apply {
            text = "收起 ▴\uFE0E"
            textSize = 12f
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            gravity = Gravity.CENTER
            minimumHeight = (44 * dp).toInt()
            // InsetDrawable MUST be set before setPadding so 44dp touch area is preserved
            background = InsetDrawable(createCardHeaderRipple(isDark, 8f * dp), 0, footerBtnInsetV, 0, footerBtnInsetV)
            setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        footerRow.addView(
            footerHintTv,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (6 * dp).toInt()
            }
        )
        footerRow.addView(copyRawBtn)
        footerRow.addView(collapseBtn)
        bodyContainer.addView(footerRow)
        val strokeW = max(1, dp.roundToInt())
        val accentStartMargin = ceil(3.5f * dp).toInt()
        cardRoot.addView(
            bodyContainer,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginStart = accentStartMargin
                marginEnd = strokeW
                bottomMargin = strokeW
            }
        )

        fun applyExpanded(next: Boolean) {
            if (expanded == next) return
            expanded = next
            if (expanded) {
                ensureBodyPopulated()
            }
            bodyContainer.visibility = if (expanded) View.VISIBLE else View.GONE
            chevronTv.text = if (expanded) "收起 ▴\uFE0E" else "展开 ▾\uFE0E"
            headerRow.contentDescription = "${parsed.title}，单号 ${parsed.reqId}，${if (expanded) "已展开，点击收起" else "已折叠，点击展开"}"
            onToggleExpanded?.invoke(expanded)
        }

        headerRow.contentDescription = "${parsed.title}，单号 ${parsed.reqId}，${if (expanded) "已展开，点击收起" else "已折叠，点击展开"}"
        headerRow.setOnClickListener { applyExpanded(!expanded) }
        footerRow.setOnClickListener { applyExpanded(false) }
        collapseBtn.setOnClickListener { applyExpanded(false) }
        return cardRoot
    }

    /**
     * Builds the Roundtable 3.0 Morandi Indigo-Violet personal-chat card (~70dp compact when collapsed).
     * - Zero machine strings (`RT-`/`RTFF`/`<!-- RT:... -->`) ever displayed.
     * - Blank header tap toggles expand/collapse; collapsed peek tap expands; blank footer tap collapses.
     * - Independent `进入圆桌 →` CTA button with 44dp touch height (InsetDrawable before setPadding).
     */
    private fun createRoundtableCardView(
        context: Context,
        parsed: ParsedAgentProtocolMessage,
        initiallyExpanded: Boolean = false,
        onToggleExpanded: ((Boolean) -> Unit)? = null,
        onPathClick: ((String) -> Unit)? = null,
        onEnterRoundtable: ((String) -> Unit)? = null,
        expandedContentViewProvider: (() -> View)? = null
    ): View {
        val dp = context.resources.displayMetrics.density
        val isDark = ThemeHelper.isNightMode(context)
        val palette = AgentProtocolThemes.colorsFor(AgentProtocolThemeKey.ROUNDTABLE, isDark)
        var expanded = initiallyExpanded
        var customBodyInflated = false

        val cardRoot = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            background = LeftAccentCardDrawable(
                fillColor = palette.washBg,
                strokeColor = palette.border,
                accentColor = palette.accentBar,
                cornerRadiusPx = 12f * dp,
                strokeWidthPx = max(1f, dp),
                accentWidthPx = 3.5f * dp
            )
            clipToOutline = true
        }

        // --- Compact collapsible header (bidirectional tap on blank area, zero raw emoji, 360dp@1.3x safe) ---
        val headerRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (38 * dp).toInt()
            background = createCardHeaderRipple(isDark, 12f * dp)
            setPadding((12 * dp).toInt(), (7 * dp).toInt(), (10 * dp).toInt(), (5 * dp).toInt())
            isClickable = true
            isFocusable = true
        }

        val iconView = ImageView(context).apply {
            setImageResource(R.drawable.ic_roundtable)
            imageTintList = ColorStateList.valueOf(palette.accentBar)
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }

        val badgePill = TextView(context).apply {
            text = "圆桌会议"
            textSize = 10.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(palette.badgeFg)
            includeFontPadding = false
            maxLines = 1
            background = GradientDrawable().apply {
                cornerRadius = 999f * dp
                setColor(palette.badgeBg)
            }
            setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
        }

        val roundPhaseLabel = AgentProtocolParser.formatRoundtableMetaBadge(parsed)
        val metaTv = TextView(context).apply {
            text = roundPhaseLabel
            textSize = 11f
            setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
            includeFontPadding = false
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }

        val dirTv = TextView(context).apply {
            text = parsed.roundtableDirectionLabel
            textSize = 10.5f
            setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            includeFontPadding = false
            maxLines = 1
            visibility = if (parsed.roundtableDirectionLabel.isNotBlank()) View.VISIBLE else View.GONE
        }

        val chevronTv = TextView(context).apply {
            text = if (expanded) "▴\uFE0E" else "▾\uFE0E"
            textSize = 12f
            setTextColor(ContextCompat.getColor(context, R.color.text_muted))
            includeFontPadding = false
            maxLines = 1
        }

        headerRow.addView(
            iconView,
            LinearLayout.LayoutParams((15 * dp).toInt(), (15 * dp).toInt()).apply {
                marginEnd = (6 * dp).toInt()
            }
        )
        headerRow.addView(
            badgePill,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginEnd = (6 * dp).toInt()
            }
        )
        headerRow.addView(
            metaTv,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (6 * dp).toInt()
            }
        )
        headerRow.addView(
            dirTv,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginEnd = (6 * dp).toInt()
            }
        )
        headerRow.addView(
            chevronTv,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        cardRoot.addView(
            headerRow,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // --- Collapsed peek summary (~70dp total compact card, tap anywhere to expand) ---
        val peekBox = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            background = createCardHeaderRipple(isDark, 8f * dp)
            setPadding((12 * dp).toInt(), (1 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
            isClickable = true
            isFocusable = true
            visibility = if (expanded) View.GONE else View.VISIBLE
        }
        val cleanTopic = parsed.roundtableTopic.trim()
        val cleanSummary = parsed.summary.trim()
        if (cleanTopic.isNotEmpty()) {
            peekBox.addView(
                TextView(context).apply {
                    text = "议题：$cleanTopic"
                    textSize = 12.5f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
        }
        if (cleanSummary.isNotEmpty()) {
            peekBox.addView(
                TextView(context).apply {
                    text = cleanSummary
                    textSize = 12f
                    setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                    maxLines = 2
                    ellipsize = TextUtils.TruncateAt.END
                    setLineSpacing(2f * dp, 1f)
                },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    if (cleanTopic.isNotEmpty()) topMargin = (2 * dp).toInt()
                }
            )
        } else if (cleanTopic.isEmpty()) {
            peekBox.addView(
                TextView(context).apply {
                    text = "点击展开查看圆桌消息内容"
                    textSize = 12f
                    setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
        }
        cardRoot.addView(
            peekBox,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // --- Expandable body container ---
        val bodyContainer = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(ContextCompat.getColor(context, R.color.bg_surface))
            visibility = if (expanded) View.VISIBLE else View.GONE
        }
        bodyContainer.addView(
            View(context).apply { setBackgroundColor(ContextCompat.getColor(context, R.color.border_subtle)) },
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, max(1, dp.roundToInt()))
        )

        val innerContent = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setPadding((14 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (6 * dp).toInt())
        }

        fun ensureExpandedBodyPopulated() {
            if (customBodyInflated) return
            customBodyInflated = true
            val customView = expandedContentViewProvider?.invoke()
            val bodyAlreadyHasTopic = parsed.bodyText.contains("【议题】") ||
                parsed.bodyText.trimStart().startsWith("议题：") ||
                parsed.bodyText.trimStart().startsWith("议题:")
            if (cleanTopic.isNotEmpty() && (customView != null || !bodyAlreadyHasTopic)) {
                innerContent.addView(
                    TextView(context).apply {
                        text = "议题：$cleanTopic"
                        textSize = 13f
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                    },
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (6 * dp).toInt()
                    }
                )
            }
            if (customView != null) {
                innerContent.addView(
                    customView,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
                )
            } else {
                for (block in parsed.blocks) {
                    when (block) {
                        is AgentStructuredBlock.Heading -> {
                            val hRow = LinearLayout(context).apply {
                                orientation = LinearLayout.HORIZONTAL
                                gravity = Gravity.CENTER_VERTICAL
                                setPadding(0, (6 * dp).toInt(), 0, (3 * dp).toInt())
                            }
                            hRow.addView(
                                View(context).apply {
                                    background = GradientDrawable().apply {
                                        cornerRadius = 2f * dp
                                        setColor(palette.accentBar)
                                    }
                                },
                                LinearLayout.LayoutParams((3 * dp).toInt(), (14 * dp).toInt()).apply {
                                    marginEnd = (7 * dp).toInt()
                                }
                            )
                            hRow.addView(TextView(context).apply {
                                text = block.text
                                textSize = 13f
                                setTypeface(typeface, Typeface.BOLD)
                                setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                            })
                            innerContent.addView(hRow)
                        }
                        is AgentStructuredBlock.ListBlock -> {
                            for (item in block.items) {
                                val row = LinearLayout(context).apply {
                                    orientation = LinearLayout.HORIZONTAL
                                    gravity = Gravity.TOP
                                    setPadding(0, (2 * dp).toInt(), 0, (3 * dp).toInt())
                                }
                                row.addView(
                                    TextView(context).apply {
                                        text = item.marker
                                        textSize = 12.5f
                                        setTypeface(typeface, Typeface.BOLD)
                                        setTextColor(palette.badgeFg)
                                        setPadding(0, 0, (6 * dp).toInt(), 0)
                                    },
                                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
                                )
                                val itemCol = LinearLayout(context).apply { orientation = LinearLayout.VERTICAL }
                                appendTokensColumn(context, dp, isDark, itemCol, item.tokens, onPathClick)
                                row.addView(itemCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                                innerContent.addView(row)
                            }
                        }
                        is AgentStructuredBlock.Paragraph -> {
                            val pCol = LinearLayout(context).apply {
                                orientation = LinearLayout.VERTICAL
                                setPadding(0, (2 * dp).toInt(), 0, (4 * dp).toInt())
                            }
                            appendTokensColumn(context, dp, isDark, pCol, block.tokens, onPathClick)
                            innerContent.addView(pCol)
                        }
                    }
                }
            }
        }
        if (expanded) {
            ensureExpandedBodyPopulated()
        }
        bodyContainer.addView(innerContent)

        // --- Footer toolbar: blank area collapses card + independent "进入圆桌 →" CTA (44dp InsetDrawable) ---
        val footerRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (44 * dp).toInt()
            background = createCardHeaderRipple(isDark, 8f * dp)
            setPadding((12 * dp).toInt(), (2 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
            isClickable = true
            isFocusable = true
            contentDescription = "点击空白处收起圆桌消息"
        }
        val collapseLabelTv = TextView(context).apply {
            text = "收起圆桌消息 ▴\uFE0E"
            textSize = 12f
            setTextColor(palette.badgeFg)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        footerRow.addView(
            collapseLabelTv,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (8 * dp).toInt()
            }
        )

        if (parsed.roundtableId.isNotBlank() && onEnterRoundtable != null) {
            val insetV = (5 * dp).toInt()
            val pillRipple = createTintedPillRipple(
                isDark = isDark,
                fillColor = palette.badgeBg,
                strokeColor = palette.border,
                strokeWidthPx = max(1, dp.roundToInt()),
                radiusPx = 999f * dp
            )
            val enterBtn = TextView(context).apply {
                text = "进入圆桌 →"
                textSize = 12f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(palette.badgeFg)
                gravity = Gravity.CENTER
                includeFontPadding = false
                maxLines = 1
                minimumHeight = (44 * dp).toInt()
                // InsetDrawable MUST be set before setPadding so 44dp touch area is preserved
                background = InsetDrawable(pillRipple, 0, insetV, 0, insetV)
                setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
                isClickable = true
                isFocusable = true
                contentDescription = "进入圆桌会议室"
                setOnClickListener {
                    onEnterRoundtable(parsed.roundtableId)
                }
            }
            footerRow.addView(
                enterBtn,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
        }

        bodyContainer.addView(footerRow)
        val strokeW = max(1, dp.roundToInt())
        val accentStartMargin = ceil(3.5f * dp).toInt()
        cardRoot.addView(
            bodyContainer,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginStart = accentStartMargin
                marginEnd = strokeW
                bottomMargin = strokeW
            }
        )

        fun updateHeaderAccessibility() {
            headerRow.contentDescription = "${parsed.title}，${if (expanded) "已展开，点击收起" else "已折叠，点击展开"}"
        }

        fun applyExpanded(next: Boolean) {
            if (expanded == next) return
            expanded = next
            if (expanded) {
                ensureExpandedBodyPopulated()
            }
            peekBox.visibility = if (expanded) View.GONE else View.VISIBLE
            bodyContainer.visibility = if (expanded) View.VISIBLE else View.GONE
            chevronTv.text = if (expanded) "▴\uFE0E" else "▾\uFE0E"
            updateHeaderAccessibility()
            onToggleExpanded?.invoke(expanded)
        }

        updateHeaderAccessibility()
        headerRow.setOnClickListener { applyExpanded(!expanded) }
        peekBox.setOnClickListener { applyExpanded(true) }
        footerRow.setOnClickListener { applyExpanded(false) }
        return cardRoot
    }

    private fun appendTokensColumn(
        context: Context,
        dp: Float,
        isDark: Boolean,
        parent: LinearLayout,
        tokens: List<AgentInlineToken>,
        onPathClick: ((String) -> Unit)?
    ) {
        val textBuf = StringBuilder()
        val pathTokens = ArrayList<AgentInlineToken.FilePath>()
        for (tok in tokens) {
            when (tok) {
                is AgentInlineToken.Text -> textBuf.append(tok.value)
                is AgentInlineToken.FilePath -> {
                    pathTokens.add(tok)
                    if (textBuf.isNotEmpty() && !textBuf.last().isWhitespace()) textBuf.append(' ')
                    textBuf.append(tok.display)
                }
            }
        }
        val mainText = textBuf.toString().trim()
        if (mainText.isNotEmpty()) {
            parent.addView(TextView(context).apply {
                text = mainText
                textSize = 13f
                setTextColor(ContextCompat.getColor(context, R.color.text_primary))
                setLineSpacing(3f * dp, 1f)
                setTextIsSelectable(true)
            })
        }
        for (pt in pathTokens) {
            val isAbsPath = AgentProtocolParser.isAbsoluteClickablePath(pt.path)
            val pill = TextView(context).apply {
                text = pt.display
                textSize = 11.5f
                typeface = Typeface.MONOSPACE
                setTextColor(ContextCompat.getColor(context, R.color.accent_blue_text))
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.MIDDLE
                background = createTintedPillRipple(
                    isDark = isDark,
                    fillColor = ContextCompat.getColor(context, R.color.bg_alias_chip),
                    strokeColor = ContextCompat.getColor(context, R.color.border_alias_chip),
                    strokeWidthPx = max(1, dp.roundToInt()),
                    radiusPx = 6f * dp
                )
                setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
                isClickable = true
                isFocusable = true
                contentDescription = if (isAbsPath) "打开文件 ${pt.path}" else "复制路径 ${pt.path}"
                setOnClickListener {
                    if (onPathClick != null) {
                        onPathClick(pt.path)
                    } else {
                        val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                        cm?.setPrimaryClip(ClipData.newPlainText("File Path", pt.path))
                        Toast.makeText(context, "已复制路径", Toast.LENGTH_SHORT).show()
                    }
                }
            }
            parent.addView(
                pill,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (4 * dp).toInt()
                }
            )
        }
    }

    private fun createTintedPillRipple(
        isDark: Boolean,
        fillColor: Int,
        strokeColor: Int,
        strokeWidthPx: Int,
        radiusPx: Float
    ): RippleDrawable {
        val content = GradientDrawable().apply {
            cornerRadius = radiusPx
            setColor(fillColor)
            setStroke(strokeWidthPx, strokeColor)
        }
        val mask = GradientDrawable().apply {
            cornerRadius = radiusPx
            setColor(Color.WHITE)
        }
        val rippleColor = ColorStateList.valueOf(
            if (isDark) Color.argb(42, 255, 255, 255) else Color.argb(26, 37, 99, 235)
        )
        return RippleDrawable(rippleColor, content, mask)
    }

    private fun createCardHeaderRipple(isDark: Boolean, radiusPx: Float): RippleDrawable {
        val mask = GradientDrawable().apply {
            cornerRadius = radiusPx
            setColor(Color.WHITE)
        }
        val rippleColor = ColorStateList.valueOf(
            if (isDark) Color.argb(38, 255, 255, 255) else Color.argb(24, 15, 23, 42)
        )
        return RippleDrawable(rippleColor, null, mask)
    }

    /**
     * Rounded card drawable with clipped 3.5dp left semantic accent bar (zero allocation in draw).
     */
    private class LeftAccentCardDrawable(
        fillColor: Int,
        strokeColor: Int,
        accentColor: Int,
        private val cornerRadiusPx: Float,
        private val strokeWidthPx: Float,
        private val accentWidthPx: Float
    ) : Drawable() {
        private val fillPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            style = Paint.Style.FILL
            color = fillColor
        }
        private val accentPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            style = Paint.Style.FILL
            color = accentColor
        }
        private val strokePaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            style = Paint.Style.STROKE
            color = strokeColor
            strokeWidth = strokeWidthPx
        }
        private val rect = RectF()
        private val clipPath = Path()

        override fun draw(canvas: Canvas) {
            val b = bounds
            if (b.isEmpty) return
            val inset = strokeWidthPx / 2f
            rect.set(b.left + inset, b.top + inset, b.right - inset, b.bottom - inset)
            canvas.drawRoundRect(rect, cornerRadiusPx, cornerRadiusPx, fillPaint)

            canvas.save()
            clipPath.reset()
            clipPath.addRoundRect(rect, cornerRadiusPx, cornerRadiusPx, Path.Direction.CW)
            canvas.clipPath(clipPath)
            canvas.drawRect(b.left.toFloat(), b.top.toFloat(), b.left + accentWidthPx, b.bottom.toFloat(), accentPaint)
            canvas.restore()

            canvas.drawRoundRect(rect, cornerRadiusPx, cornerRadiusPx, strokePaint)
        }

        override fun setAlpha(alpha: Int) {
            fillPaint.alpha = alpha
            accentPaint.alpha = alpha
            strokePaint.alpha = alpha
        }

        override fun setColorFilter(colorFilter: ColorFilter?) {
            fillPaint.colorFilter = colorFilter
            accentPaint.colorFilter = colorFilter
            strokePaint.colorFilter = colorFilter
        }

        override fun getOutline(outline: Outline) {
            if (!bounds.isEmpty) {
                outline.setRoundRect(bounds, cornerRadiusPx)
            }
        }

        @Deprecated("Deprecated in Java")
        override fun getOpacity(): Int = PixelFormat.TRANSLUCENT
    }
}
