package io.qzz.ifly.agychat

import kotlin.math.abs
import kotlin.math.ceil
import kotlin.math.floor
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt
import kotlin.math.sqrt

/**
 * Pure-JVM Mermaid sequenceDiagram parser, 38-token WCAG 2.1 AA theme palette,
 * and layout engine (1:1 aligned with Web `sequence_diagram.js` and @UI design spec).
 *
 * Zero Android framework dependencies so every rule can be unit-tested directly under JVM JUnit.
 */
object SequenceDiagramLimits {
    const val MAX_SOURCE_BYTES = 65536
    const val MAX_LINES = 2000
    const val MAX_PARTICIPANTS = 60
    const val MAX_STEPS = 400
    const val MAX_NESTING_DEPTH = 12
    const val MAX_ACTIVATION_DEPTH = 8
    const val MAX_BITMAP_EDGE_PX = 4096
    const val MAX_BITMAP_PIXELS = 16_000_000
    const val MIN_EXPORT_SCALE = 0.05f
}

enum class SeqParticipantKind { PARTICIPANT, ACTOR }

enum class SeqArrowHead { FILLED, OPEN, ASYNC, CROSS }

enum class SeqNotePosition { LEFT, RIGHT, OVER }

enum class SeqGroupKind(val keyword: String) {
    LOOP("loop"),
    OPT("opt"),
    ALT("alt"),
    BREAK("break"),
    PAR("par"),
    CRITICAL("critical"),
    RECT("rect");

    companion object {
        fun fromKeyword(raw: String): SeqGroupKind? = when (raw.lowercase()) {
            "loop" -> LOOP
            "opt" -> OPT
            "alt" -> ALT
            "break" -> BREAK
            "par" -> PAR
            "critical" -> CRITICAL
            "rect" -> RECT
            else -> null
        }
    }
}

enum class SeqErrorReason {
    OK,
    UNCLOSED,
    NOT_SEQUENCE,
    EMPTY,
    SYNTAX_ERROR,
    LIMIT_EXCEEDED
}

data class SeqParticipant(
    val id: String,
    var kind: SeqParticipantKind,
    var label: String,
    var labelLines: List<String>,
    val index: Int,
    val colorIndex: Int
)

sealed class SeqEvent {
    abstract val lineNo: Int

    data class Message(
        val from: String,
        val to: String,
        val isSelf: Boolean,
        val dashed: Boolean,
        val head: SeqArrowHead,
        val bidirectional: Boolean,
        val text: String,
        val lines: List<String>,
        val number: Int?,
        override val lineNo: Int
    ) : SeqEvent()

    data class Note(
        val position: SeqNotePosition,
        val from: String,
        val to: String,
        val text: String,
        val lines: List<String>,
        override val lineNo: Int
    ) : SeqEvent()

    data class GroupStart(
        val groupId: Int,
        val depth: Int,
        override val lineNo: Int
    ) : SeqEvent()

    data class GroupDivider(
        val groupId: Int,
        val dividerKind: String,
        val label: String,
        val depth: Int,
        override val lineNo: Int
    ) : SeqEvent()

    data class GroupEnd(
        val groupId: Int,
        val depth: Int,
        override val lineNo: Int
    ) : SeqEvent()
}

data class SeqGroupDivider(
    val kind: String,
    val label: String,
    val eventIndex: Int,
    val lineNo: Int
)

data class SeqGroup(
    val id: Int,
    val kind: SeqGroupKind,
    val label: String,
    val depth: Int,
    val startEventIndex: Int,
    var endEventIndex: Int,
    val dividers: MutableList<SeqGroupDivider>,
    val lineNo: Int
)

data class SeqActivation(
    val participantId: String,
    val startEventIndex: Int,
    val endEventIndex: Int,
    val depth: Int
)

data class SeqDiagram(
    val title: String,
    val autonumber: Boolean,
    val participants: List<SeqParticipant>,
    val events: List<SeqEvent>,
    val groups: List<SeqGroup>,
    val activations: List<SeqActivation>,
    val participantCount: Int,
    val stepCount: Int,
    val messageCount: Int
)

data class SeqParseResult(
    val ok: Boolean,
    val reason: SeqErrorReason,
    val errorLine: Int = 0,
    val errorMessage: String = "",
    val diagram: SeqDiagram? = null
)

data class SeqSafeBitmapDims(
    val scale: Float,
    val width: Int,
    val height: Int
)

// --- 38-Token Dual-Theme WCAG 2.1 AA Palette (UI Design Spec §3.1 & §3.2) ---

data class SeqParticipantSwatch(
    val key: String,
    val name: String,
    val dot: Int,
    val bg: Int,
    val border: Int,
    val fg: Int
)

data class SeqGroupStyle(
    val tagFg: Int,
    val tagBg: Int,
    val border: Int,
    val fill: Int
)

data class SeqThemeColors(
    val isDark: Boolean,
    val canvasBg: Int,
    val lifeline: Int,
    val activationFillAlpha: Float,
    val activationStrokeAlpha: Float,
    val syncArrow: Int,
    val dashedArrow: Int,
    val failArrow: Int,
    val msgTextSolid: Int,
    val msgTextDashed: Int,
    val msgLabelBg: Int,
    val msgLabelBorder: Int,
    val autonumberBg: Int,
    val autonumberFg: Int,
    val noteBg: Int,
    val noteBorder: Int,
    val noteFold: Int,
    val noteText: Int,
    val groupCondText: Int,
    val titleText: Int,
    val mutedText: Int,
    val shareCardBg: Int,
    val shareCardBorder: Int,
    val rectAlphaMax: Float,
    val groupLoopOpt: SeqGroupStyle,
    val groupAltBreak: SeqGroupStyle,
    val groupPar: SeqGroupStyle,
    val groupCritical: SeqGroupStyle,
    val palette: List<SeqParticipantSwatch>
) {
    fun groupStyleFor(kind: SeqGroupKind): SeqGroupStyle = when (kind) {
        SeqGroupKind.LOOP, SeqGroupKind.OPT -> groupLoopOpt
        SeqGroupKind.ALT, SeqGroupKind.BREAK -> groupAltBreak
        SeqGroupKind.PAR -> groupPar
        SeqGroupKind.CRITICAL -> groupCritical
        SeqGroupKind.RECT -> groupLoopOpt
    }
}

object SequenceDiagramThemes {
    private fun rgb(hex: Long): Int = (0xFF000000L or (hex and 0x00FFFFFFL)).toInt()
    private fun rgba(r: Int, g: Int, b: Int, alpha: Float): Int {
        val a = (alpha.coerceIn(0f, 1f) * 255f).roundToInt() and 0xFF
        return (a shl 24) or ((r and 0xFF) shl 16) or ((g and 0xFF) shl 8) or (b and 0xFF)
    }

    fun withAlpha(color: Int, alpha: Float): Int {
        val a = (alpha.coerceIn(0f, 1f) * 255f).roundToInt() and 0xFF
        return (a shl 24) or (color and 0x00FFFFFF)
    }

    // 12-color Morandi participant palette in high-contrast dispersed order (§3.1)
    val PALETTE_LIGHT: List<SeqParticipantSwatch> = listOf(
        SeqParticipantSwatch("sky",     "晴雾蓝",   rgb(0x3A84A6), rgb(0xE9F1F5), rgba(58, 132, 166, 0.30f),  rgb(0x1D6485)),
        SeqParticipantSwatch("emerald", "青玉绿",   rgb(0x348C72), rgb(0xE9F2EF), rgba(52, 140, 114, 0.30f),  rgb(0x1F6F58)),
        SeqParticipantSwatch("indigo",  "雾靛蓝",   rgb(0x6368B8), rgb(0xEEEEF7), rgba(99, 104, 184, 0.30f),  rgb(0x464B9E)),
        SeqParticipantSwatch("amber",   "暖琥珀",   rgb(0xC27D2E), rgb(0xF8F1E8), rgba(194, 125, 46, 0.30f),  rgb(0x9A5B13)),
        SeqParticipantSwatch("coral",   "陶土橙",   rgb(0xC46B52), rgb(0xF9EFEC), rgba(196, 107, 82, 0.30f),  rgb(0x9E4B35)),
        SeqParticipantSwatch("teal",    "松雾青",   rgb(0x378B93), rgb(0xE9F2F3), rgba(55, 139, 147, 0.30f),  rgb(0x1C6B72)),
        SeqParticipantSwatch("violet",  "薰衣草",   rgb(0x7E6BC0), rgb(0xF1EFF8), rgba(126, 107, 192, 0.30f), rgb(0x5E4B9A)),
        SeqParticipantSwatch("sage",    "鼠尾草",   rgb(0x6A8C5D), rgb(0xEFF2ED), rgba(106, 140, 93, 0.30f),  rgb(0x4A6B3E)),
        SeqParticipantSwatch("plum",    "烟紫梅",   rgb(0x9E649C), rgb(0xF4EEF4), rgba(158, 100, 156, 0.30f), rgb(0x7B4479)),
        SeqParticipantSwatch("rose",    "干枯玫瑰", rgb(0xBE657B), rgb(0xF8EEF0), rgba(190, 101, 123, 0.30f), rgb(0x9B445A)),
        SeqParticipantSwatch("stone",   "暖沙棕",   rgb(0x8F7C6C), rgb(0xF3F1EF), rgba(143, 124, 108, 0.30f), rgb(0x6E5D4F)),
        SeqParticipantSwatch("slate",   "冷岩灰",   rgb(0x64748B), rgb(0xEEF0F2), rgba(100, 116, 139, 0.30f), rgb(0x465569))
    )

    val PALETTE_DARK: List<SeqParticipantSwatch> = listOf(
        SeqParticipantSwatch("sky",     "晴雾蓝",   rgb(0x5FA8CA), rgb(0x1F3142), rgba(95, 168, 202, 0.36f),  rgb(0x8CC8E3)),
        SeqParticipantSwatch("emerald", "青玉绿",   rgb(0x5BB49A), rgb(0x1E333A), rgba(91, 180, 154, 0.36f),  rgb(0x88CDB8)),
        SeqParticipantSwatch("indigo",  "雾靛蓝",   rgb(0x8A90DC), rgb(0x262D45), rgba(138, 144, 220, 0.36f), rgb(0xB2B7EE)),
        SeqParticipantSwatch("amber",   "暖琥珀",   rgb(0xD49B4B), rgb(0x332F2C), rgba(212, 155, 75, 0.36f),  rgb(0xE5B97A)),
        SeqParticipantSwatch("coral",   "陶土橙",   rgb(0xD28570), rgb(0x332B33), rgba(210, 133, 112, 0.36f), rgb(0xE6A593)),
        SeqParticipantSwatch("teal",    "松雾青",   rgb(0x59B0B8), rgb(0x1E333F), rgba(89, 176, 184, 0.36f),  rgb(0x85CCD2)),
        SeqParticipantSwatch("violet",  "薰衣草",   rgb(0x9E8EDB), rgb(0x2A2D45), rgba(158, 142, 219, 0.36f), rgb(0xC3B5EC)),
        SeqParticipantSwatch("sage",    "鼠尾草",   rgb(0x85AD76), rgb(0x263234), rgba(133, 173, 118, 0.36f), rgb(0xA9C89D)),
        SeqParticipantSwatch("plum",    "烟紫梅",   rgb(0xB980B7), rgb(0x2E2B3F), rgba(185, 128, 183, 0.36f), rgb(0xD4A3D2)),
        SeqParticipantSwatch("rose",    "干枯玫瑰", rgb(0xCF8095), rgb(0x322B39), rgba(207, 128, 149, 0.36f), rgb(0xE4A3B4)),
        SeqParticipantSwatch("stone",   "暖沙棕",   rgb(0xACA093), rgb(0x2C3039), rgba(172, 160, 147, 0.36f), rgb(0xCFC2B6)),
        SeqParticipantSwatch("slate",   "冷岩灰",   rgb(0x94A3B8), rgb(0x28303F), rgba(148, 163, 184, 0.36f), rgb(0xC0CBD8))
    )

    val LIGHT = SeqThemeColors(
        isDark = false,
        canvasBg = rgb(0xFAFCFF),
        lifeline = rgb(0xCBD5E1),
        activationFillAlpha = 0.22f,
        activationStrokeAlpha = 0.80f,
        syncArrow = rgb(0x334155),
        dashedArrow = rgb(0x475569),
        failArrow = rgb(0xB91C1C),
        msgTextSolid = rgb(0x0F172A),
        msgTextDashed = rgb(0x334155),
        msgLabelBg = rgba(255, 255, 255, 0.92f),
        msgLabelBorder = rgb(0xE2E8F0),
        autonumberBg = rgb(0x2563EB),
        autonumberFg = rgb(0xFFFFFF),
        noteBg = rgb(0xFFFBEB),
        noteBorder = rgba(217, 119, 6, 0.42f),
        noteFold = rgb(0xFDE68A),
        noteText = rgb(0x78350F),
        groupCondText = rgb(0x334155),
        titleText = rgb(0x0F172A),
        mutedText = rgb(0x64748B),
        shareCardBg = rgb(0xFFFFFF),
        shareCardBorder = rgb(0xE2E8F0),
        rectAlphaMax = 0.10f,
        groupLoopOpt = SeqGroupStyle(
            tagFg = rgb(0x1D4ED8),
            tagBg = rgb(0xE0ECFF),
            border = rgba(37, 99, 235, 0.34f),
            fill = rgba(37, 99, 235, 0.04f)
        ),
        groupAltBreak = SeqGroupStyle(
            tagFg = rgb(0x5E4B9A),
            tagBg = rgb(0xEFEAFA),
            border = rgba(126, 107, 192, 0.38f),
            fill = rgba(126, 107, 192, 0.045f)
        ),
        groupPar = SeqGroupStyle(
            tagFg = rgb(0x1C6B72),
            tagBg = rgb(0xE2F3F5),
            border = rgba(55, 139, 147, 0.36f),
            fill = rgba(55, 139, 147, 0.04f)
        ),
        groupCritical = SeqGroupStyle(
            tagFg = rgb(0xB91C1C),
            tagBg = rgb(0xFEECEC),
            border = rgba(220, 38, 38, 0.36f),
            fill = rgba(220, 38, 38, 0.04f)
        ),
        palette = PALETTE_LIGHT
    )

    val DARK = SeqThemeColors(
        isDark = true,
        canvasBg = rgb(0x0E1525),
        lifeline = rgb(0x334155),
        activationFillAlpha = 0.28f,
        activationStrokeAlpha = 0.85f,
        syncArrow = rgb(0x94A3B8),
        dashedArrow = rgb(0x7F93AD),
        failArrow = rgb(0xF87171),
        msgTextSolid = rgb(0xE8EEF7),
        msgTextDashed = rgb(0xCBD5E1),
        msgLabelBg = rgba(22, 32, 51, 0.92f),
        msgLabelBorder = rgba(51, 65, 85, 0.55f),
        autonumberBg = rgb(0x60A5FA),
        autonumberFg = rgb(0x0B1120),
        noteBg = rgb(0x292214),
        noteBorder = rgba(245, 158, 11, 0.45f),
        noteFold = rgb(0x453618),
        noteText = rgb(0xFDE68A),
        groupCondText = rgb(0xCBD5E1),
        titleText = rgb(0xF8FAFC),
        mutedText = rgb(0x94A3B8),
        shareCardBg = rgb(0x131B2E),
        shareCardBorder = rgb(0x24324D),
        rectAlphaMax = 0.16f,
        groupLoopOpt = SeqGroupStyle(
            tagFg = rgb(0x93C5FD),
            tagBg = rgb(0x1B2D4F),
            border = rgba(96, 165, 250, 0.38f),
            fill = rgba(59, 130, 246, 0.07f)
        ),
        groupAltBreak = SeqGroupStyle(
            tagFg = rgb(0xC3B5EC),
            tagBg = rgb(0x262040),
            border = rgba(158, 142, 219, 0.40f),
            fill = rgba(158, 142, 219, 0.075f)
        ),
        groupPar = SeqGroupStyle(
            tagFg = rgb(0x85CCD2),
            tagBg = rgb(0x173038),
            border = rgba(89, 176, 184, 0.38f),
            fill = rgba(89, 176, 184, 0.07f)
        ),
        groupCritical = SeqGroupStyle(
            tagFg = rgb(0xFCA5A5),
            tagBg = rgb(0x3A1D24),
            border = rgba(248, 113, 113, 0.40f),
            fill = rgba(239, 68, 68, 0.075f)
        ),
        palette = PALETTE_DARK
    )

    fun forNightMode(isNight: Boolean): SeqThemeColors = if (isNight) DARK else LIGHT

    private val NAMED_RECT_COLORS = mapOf(
        "red" to Triple(220, 38, 38),
        "blue" to Triple(37, 99, 235),
        "green" to Triple(22, 163, 74),
        "yellow" to Triple(234, 179, 8),
        "amber" to Triple(217, 119, 6),
        "orange" to Triple(234, 88, 12),
        "purple" to Triple(126, 107, 192),
        "violet" to Triple(126, 107, 192),
        "pink" to Triple(190, 101, 123),
        "cyan" to Triple(55, 139, 147),
        "teal" to Triple(55, 139, 147),
        "gray" to Triple(100, 116, 139),
        "grey" to Triple(100, 116, 139),
        "lightblue" to Triple(58, 132, 166),
        "lightgreen" to Triple(52, 140, 114),
        "lightyellow" to Triple(217, 155, 75),
        "lavender" to Triple(126, 107, 192)
    )

    // Strictly linear-time regexes (zero ReDoS backtracking on 64KB adversarial inputs)
    private val RGBA_RE = Regex("""^rgba?\(\s*(\d{1,3})\s*,\s*(\d{1,3})\s*,\s*(\d{1,3})(?:\s*,\s*(\d+(?:\.\d+)?|\.\d+))?\s*\)$""", RegexOption.IGNORE_CASE)
    private val HEX_RE = Regex("""^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})$""")

    fun parseRectColorArgb(raw: String, isDark: Boolean): Int {
        val maxAlpha = if (isDark) DARK.rectAlphaMax else LIGHT.rectAlphaMax
        val fallback = if (isDark) rgba(96, 165, 250, maxAlpha) else rgba(37, 99, 235, maxAlpha)
        val s = raw.trim()
        if (s.isEmpty() || s.length > 64) return fallback

        RGBA_RE.matchEntire(s)?.let { m ->
            val r = m.groupValues[1].toIntOrNull()?.coerceIn(0, 255) ?: return fallback
            val g = m.groupValues[2].toIntOrNull()?.coerceIn(0, 255) ?: return fallback
            val b = m.groupValues[3].toIntOrNull()?.coerceIn(0, 255) ?: return fallback
            val aRaw = m.groupValues[4].toFloatOrNull() ?: maxAlpha
            val a = aRaw.coerceIn(0.02f, maxAlpha)
            return rgba(r, g, b, a)
        }

        HEX_RE.matchEntire(s)?.let { m ->
            var h = m.groupValues[1]
            if (h.length == 3) {
                h = "${h[0]}${h[0]}${h[1]}${h[1]}${h[2]}${h[2]}"
            }
            val r = h.substring(0, 2).toInt(16)
            val g = h.substring(2, 4).toInt(16)
            val b = h.substring(4, 6).toInt(16)
            val a = if (h.length == 8) {
                (h.substring(6, 8).toInt(16) / 255f).coerceIn(0.02f, maxAlpha)
            } else {
                maxAlpha
            }
            return rgba(r, g, b, a)
        }

        NAMED_RECT_COLORS[s.lowercase()]?.let { (r, g, b) ->
            return rgba(r, g, b, maxAlpha)
        }
        return fallback
    }
}

// --- Safe Bitmap Dimension Clamping (Prevents OOM on Huge Diagrams) ---

fun computeSafeBitmapDimensions(
    logicalW: Float,
    logicalH: Float,
    requestedScale: Float,
    maxEdgePx: Int = SequenceDiagramLimits.MAX_BITMAP_EDGE_PX,
    maxPixels: Int = SequenceDiagramLimits.MAX_BITMAP_PIXELS
): SeqSafeBitmapDims {
    val w = max(1f, if (logicalW.isFinite()) logicalW else 1f)
    val h = max(1f, if (logicalH.isFinite()) logicalH else 1f)
    val req = if (requestedScale.isFinite() && requestedScale > 0f) requestedScale else 2f
    val edgeCap = min(maxEdgePx / w, maxEdgePx / h)
    val areaCap = sqrt(maxPixels.toFloat() / (w * h))
    var scale = min(req, min(edgeCap, areaCap)).coerceAtLeast(SequenceDiagramLimits.MIN_EXPORT_SCALE)

    var outW = floor(w * scale).toInt().coerceIn(1, maxEdgePx)
    var outH = floor(h * scale).toInt().coerceIn(1, maxEdgePx)
    if (outW.toLong() * outH.toLong() > maxPixels.toLong()) {
        val shrink = sqrt(maxPixels.toDouble() / (outW.toDouble() * outH.toDouble())).toFloat()
        scale *= shrink
        outW = floor(w * scale).toInt().coerceIn(1, maxEdgePx)
        outH = floor(h * scale).toInt().coerceIn(1, maxEdgePx)
    }
    val effectiveScale = min(outW.toFloat() / w, outH.toFloat() / h)
    return SeqSafeBitmapDims(scale = effectiveScale, width = outW, height = outH)
}

// --- Parser ---

object SequenceDiagramParser {
    private val ALLOWED_LANGS = setOf("", "mermaid", "mmd", "sequence", "sequencediagram")

    private data class ArrowToken(
        val token: String,
        val dashed: Boolean,
        val head: SeqArrowHead,
        val bidirectional: Boolean
    )

    // Tiered arrow precedence: Tier 1 (3+ chars), Tier 2 (-> / -)), Tier 3 (-x last to avoid splitting linux-x64->>win-x64)
    private val ARROW_TIERS: List<List<ArrowToken>> = listOf(
        listOf(
            ArrowToken("<<-->>", true,  SeqArrowHead.FILLED, true),
            ArrowToken("<<->>",  false, SeqArrowHead.FILLED, true),
            ArrowToken("-->>",   true,  SeqArrowHead.FILLED, false),
            ArrowToken("->>",    false, SeqArrowHead.FILLED, false),
            ArrowToken("--x",    true,  SeqArrowHead.CROSS,  false),
            ArrowToken("--)",    true,  SeqArrowHead.ASYNC,  false),
            ArrowToken("-->",    true,  SeqArrowHead.OPEN,   false)
        ),
        listOf(
            ArrowToken("->",     false, SeqArrowHead.OPEN,   false),
            ArrowToken("-)",     false, SeqArrowHead.ASYNC,  false)
        ),
        listOf(
            ArrowToken("-x",     false, SeqArrowHead.CROSS,  false)
        )
    )

    private val HEADER_RE = Regex("""^sequenceDiagram(?:\s|$|%%)""")
    private val TITLE_RE = Regex("""^title(?:\s*:\s*|\s+)(.+)$""", RegexOption.IGNORE_CASE)
    private val ACC_RE = Regex("""^acc(?:Title|Descr)\s*:""", RegexOption.IGNORE_CASE)
    private val AUTONUMBER_RE = Regex("""^autonumber(?:\s+(\d+)(?:\s+(\d+))?)?$""", RegexOption.IGNORE_CASE)
    private val DESTROY_RE = Regex("""^destroy\s+.+$""", RegexOption.IGNORE_CASE)
    private val DECL_HEAD_RE = Regex("""^(?:create\s+)?(participant|actor)\s+(.+)$""", RegexOption.IGNORE_CASE)
    private val AS_SPLIT_RE = Regex("""\s+as\s+""", RegexOption.IGNORE_CASE)
    private val ACTIVATE_RE = Regex("""^(activate|deactivate)\s+(.+)$""", RegexOption.IGNORE_CASE)
    private val GROUP_START_RE = Regex("""^(loop|alt|opt|par|critical|break|rect)(?:\s+(.*))?$""", RegexOption.IGNORE_CASE)
    private val GROUP_DIVIDER_RE = Regex("""^(else|and|option)(?:\s+(.*))?$""", RegexOption.IGNORE_CASE)
    // Linear-time note regex (no lazy quantifier + trailing \s* backtracking)
    private val NOTE_RE = Regex("""^note\s+(left\s+of|right\s+of|over)\s+([^:]+):(.*)$""", RegexOption.IGNORE_CASE)
    private val BR_SPLIT_RE = Regex("""<br\s*/?>|\n""", RegexOption.IGNORE_CASE)
    private val MULTI_WS_OR_TAB_RE = Regex("""\s{2,}|\t""")
    private val ANY_WS_RE = Regex("""\s""")

    private fun splitLabelBreaks(raw: String): List<String> {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return listOf("")
        return trimmed.replace("\\n", "\n")
            .split(BR_SPLIT_RE)
            .map { it.trim() }
    }

    private fun isValidParticipantId(id: String, allowSingleSpaces: Boolean): Boolean {
        if (id.isEmpty() || id.length > 120) return false
        if (id.indexOf(':') >= 0 || id.indexOf('\n') >= 0 || id.indexOf('\r') >= 0) return false
        if (!allowSingleSpaces && ANY_WS_RE.containsMatchIn(id)) return false
        if (allowSingleSpaces && MULTI_WS_OR_TAB_RE.containsMatchIn(id)) return false
        return true
    }

    private fun isWsChar(ch: Char): Boolean = ch == ' ' || ch == '\t'

    private fun trimmedSlice(str: String, start: Int, end: Int): String {
        var s = start
        var e = end
        while (s < e && isWsChar(str[s])) s++
        while (e > s && isWsChar(str[e - 1])) e--
        return str.substring(s, e)
    }

    fun isSequenceDiagramBlock(lang: String?, code: String): Boolean {
        val normLang = lang?.trim()?.lowercase().orEmpty()
        if (normLang !in ALLOWED_LANGS) return false
        if (code.isEmpty() || code.length > SequenceDiagramLimits.MAX_SOURCE_BYTES * 2) return false
        if (normLang == "sequencediagram") {
            return code.isNotBlank()
        }
        return hasSequenceDiagramHeader(code)
    }

    /**
     * Normalizes bare ```` ```sequenceDiagram ```` fenced bodies (which omit the repeated
     * `sequenceDiagram` directive on line 1) so [parse] handles both ```mermaid``` and
     * ```sequenceDiagram``` blocks identically.
     */
    fun normalizeSource(lang: String?, code: String): String {
        val normLang = lang?.trim()?.lowercase().orEmpty()
        if (normLang == "sequencediagram" && !hasSequenceDiagramHeader(code)) {
            return "sequenceDiagram\n$code"
        }
        return code
    }

    private fun hasSequenceDiagramHeader(code: String): Boolean {
        val normalized = code.replace("\r\n", "\n").replace("\r", "\n")
        var checked = 0
        var start = 0
        while (start < normalized.length && checked < 60) {
            val nl = normalized.indexOf('\n', start)
            val line = (if (nl >= 0) normalized.substring(start, nl) else normalized.substring(start)).trim()
            start = if (nl >= 0) nl + 1 else normalized.length
            checked++
            if (line.isEmpty() || line.startsWith("%%")) continue
            return HEADER_RE.containsMatchIn(line)
        }
        return false
    }

    private data class ParsedMessageLine(
        val pos: Int,
        val score: Int,
        val from: String,
        val to: String,
        val dashed: Boolean,
        val head: SeqArrowHead,
        val bidirectional: Boolean,
        val activateDelta: Int,
        val text: String
    )

    private fun matchMessageLine(line: String, declaredIds: Map<String, SeqParticipant>): ParsedMessageLine? {
        val colonIdx = line.indexOf(':')
        val hasColon = colonIdx >= 0
        val headEnd = if (hasColon) colonIdx else line.length
        if (headEnd < 4) return null

        val allowSpaces = hasColon

        fun evaluateCandidate(pos: Int, tok: ArrowToken): ParsedMessageLine? {
            if (pos <= 0) return null
            val fromId = trimmedSlice(line, 0, pos)
            if (!isValidParticipantId(fromId, allowSpaces)) return null

            var afterPos = pos + tok.token.length
            while (afterPos < headEnd && isWsChar(line[afterPos])) afterPos++
            var activateDelta = 0
            if (afterPos < headEnd) {
                when (line[afterPos]) {
                    '+' -> {
                        activateDelta = 1
                        afterPos++
                    }
                    '-' -> {
                        activateDelta = -1
                        afterPos++
                    }
                }
            }
            val toId = trimmedSlice(line, afterPos, headEnd)
            if (!isValidParticipantId(toId, allowSpaces)) return null

            val leftWs = pos > 0 && isWsChar(line[pos - 1])
            val rightWs = (pos + tok.token.length) < headEnd && isWsChar(line[pos + tok.token.length])
            val knownBoth = declaredIds.containsKey(fromId) && declaredIds.containsKey(toId)
            val knownEither = declaredIds.containsKey(fromId) || declaredIds.containsKey(toId)
            val score = (if (knownBoth) 8 else if (knownEither) 4 else 0) +
                (if (leftWs && rightWs) 3 else if (leftWs || rightWs) 1 else 0)

            val text = if (hasColon) line.substring(colonIdx + 1).trim() else ""
            return ParsedMessageLine(
                pos = pos,
                score = score,
                from = fromId,
                to = toId,
                dashed = tok.dashed,
                head = tok.head,
                bidirectional = tok.bidirectional,
                activateDelta = activateDelta,
                text = text
            )
        }

        for (tier in ARROW_TIERS) {
            var best: ParsedMessageLine? = null
            for (tok in tier) {
                var fromIdx = 1
                while (fromIdx < headEnd) {
                    val pos = line.indexOf(tok.token, fromIdx)
                    if (pos < 0 || pos + tok.token.length >= headEnd) break
                    fromIdx = pos + 1

                    if (tok.token == "->" && (line[pos - 1] == '-' || (pos + 2 < headEnd && line[pos + 2] == '>'))) continue
                    if (tok.token == "-)" && line[pos - 1] == '-') continue
                    if (tok.token == "-x" && line[pos - 1] == '-') continue
                    if (tok.token == "-->" && pos + 3 < headEnd && line[pos + 3] == '>') continue
                    if (tok.token == "->>" && line[pos - 1] == '-') continue

                    val cand = evaluateCandidate(pos, tok) ?: continue
                    if (best == null || cand.score > best.score || (cand.score == best.score && cand.pos < best.pos)) {
                        best = cand
                    }
                }
            }
            if (best != null) return best
        }
        return null
    }

    fun parse(source: String, closed: Boolean = true): SeqParseResult {
        return try {
            if (!closed) {
                return SeqParseResult(
                    ok = false,
                    reason = SeqErrorReason.UNCLOSED,
                    errorLine = 0,
                    errorMessage = "时序图代码块尚未闭合"
                )
            }

            val byteLen = source.toByteArray(Charsets.UTF_8).size
            if (byteLen > SequenceDiagramLimits.MAX_SOURCE_BYTES) {
                return SeqParseResult(
                    ok = false,
                    reason = SeqErrorReason.LIMIT_EXCEEDED,
                    errorLine = 1,
                    errorMessage = "源码超出 ${SequenceDiagramLimits.MAX_SOURCE_BYTES / 1024}KB 安全上限"
                )
            }

            val rawLines = source.replace("\r\n", "\n").replace("\r", "\n").split('\n')
            if (rawLines.size > SequenceDiagramLimits.MAX_LINES) {
                return SeqParseResult(
                    ok = false,
                    reason = SeqErrorReason.LIMIT_EXCEEDED,
                    errorLine = SequenceDiagramLimits.MAX_LINES,
                    errorMessage = "行数超出 ${SequenceDiagramLimits.MAX_LINES} 行安全上限"
                )
            }

            val participants = ArrayList<SeqParticipant>()
            val participantMap = LinkedHashMap<String, SeqParticipant>()
            val events = ArrayList<SeqEvent>()
            val groups = ArrayList<SeqGroup>()
            val groupStack = ArrayDeque<SeqGroup>()
            val activationStacks = HashMap<String, ArrayDeque<Pair<Int, Int>>>()
            val activations = ArrayList<SeqActivation>()

            var headerSeen = false
            var autonumber = false
            var autonumberStep = 1
            var currentAutoNum = 1
            var title = ""
            var stepCount = 0
            var messageCount = 0

            fun ensureParticipant(
                id: String,
                kind: SeqParticipantKind = SeqParticipantKind.PARTICIPANT,
                explicitLabel: String? = null
            ): SeqParticipant? {
                if (id.isEmpty()) return null
                val existing = participantMap[id]
                if (existing != null) {
                    if (explicitLabel != null) {
                        existing.label = explicitLabel
                        existing.labelLines = splitLabelBreaks(explicitLabel)
                    }
                    if (kind == SeqParticipantKind.ACTOR) {
                        existing.kind = SeqParticipantKind.ACTOR
                    }
                    return existing
                }
                if (participants.size >= SequenceDiagramLimits.MAX_PARTICIPANTS) return null
                val label = explicitLabel ?: id
                val entry = SeqParticipant(
                    id = id,
                    kind = kind,
                    label = label,
                    labelLines = splitLabelBreaks(label),
                    index = participants.size,
                    colorIndex = participants.size % 12
                )
                participants.add(entry)
                participantMap[id] = entry
                return entry
            }

            fun pushActivation(id: String, eventIndex: Int): Boolean {
                val stack = activationStacks.getOrPut(id) { ArrayDeque() }
                if (stack.size >= SequenceDiagramLimits.MAX_ACTIVATION_DEPTH) return false
                stack.addLast(eventIndex to stack.size)
                return true
            }

            fun popActivation(id: String, eventIndex: Int) {
                val stack = activationStacks[id] ?: return
                if (stack.isEmpty()) return
                val (startIdx, depth) = stack.removeLast()
                activations.add(
                    SeqActivation(
                        participantId = id,
                        startEventIndex = startIdx,
                        endEventIndex = max(startIdx, eventIndex),
                        depth = depth
                    )
                )
            }

            for (i in rawLines.indices) {
                val lineNo = i + 1
                val trimmed = rawLines[i].trim()
                // Only full-line %% comments are skipped; inline %% inside payloads (e.g. "100%%20ok") stays intact
                if (trimmed.isEmpty() || trimmed.startsWith("%%")) continue

                if (!headerSeen) {
                    if (HEADER_RE.containsMatchIn(trimmed)) {
                        headerSeen = true
                        continue
                    }
                    return SeqParseResult(
                        ok = false,
                        reason = SeqErrorReason.NOT_SEQUENCE,
                        errorLine = lineNo,
                        errorMessage = "第 $lineNo 行未以 sequenceDiagram 开头"
                    )
                }

                val titleMatch = TITLE_RE.matchEntire(trimmed)
                if (titleMatch != null) {
                    title = titleMatch.groupValues[1].trim()
                    continue
                }
                if (ACC_RE.containsMatchIn(trimmed)) continue

                val autoMatch = AUTONUMBER_RE.matchEntire(trimmed)
                if (autoMatch != null) {
                    autonumber = true
                    val start = autoMatch.groupValues[1].toIntOrNull() ?: 1
                    autonumberStep = autoMatch.groupValues[2].toIntOrNull() ?: 1
                    currentAutoNum = start
                    continue
                }

                if (DESTROY_RE.matches(trimmed)) continue

                val declHead = DECL_HEAD_RE.matchEntire(trimmed)
                if (declHead != null) {
                    val kind = if (declHead.groupValues[1].equals("actor", ignoreCase = true)) {
                        SeqParticipantKind.ACTOR
                    } else {
                        SeqParticipantKind.PARTICIPANT
                    }
                    val rest = declHead.groupValues[2].trim()
                    val asMatch = AS_SPLIT_RE.find(rest)
                    val id = (if (asMatch != null) rest.substring(0, asMatch.range.first) else rest).trim()
                    val alias = asMatch?.let { rest.substring(it.range.last + 1).trim() }
                    if (!isValidParticipantId(id, true)) {
                        return SeqParseResult(
                            ok = false,
                            reason = SeqErrorReason.SYNTAX_ERROR,
                            errorLine = lineNo,
                            errorMessage = "第 $lineNo 行参与者名称非法"
                        )
                    }
                    if (ensureParticipant(id, kind, alias) == null) {
                        return SeqParseResult(
                            ok = false,
                            reason = SeqErrorReason.LIMIT_EXCEEDED,
                            errorLine = lineNo,
                            errorMessage = "参与者数量超出 ${SequenceDiagramLimits.MAX_PARTICIPANTS} 个上限"
                        )
                    }
                    continue
                }

                val actMatch = ACTIVATE_RE.matchEntire(trimmed)
                if (actMatch != null) {
                    val isActivate = actMatch.groupValues[1].equals("activate", ignoreCase = true)
                    val id = actMatch.groupValues[2].trim()
                    if (!isValidParticipantId(id, true)) {
                        return SeqParseResult(
                            ok = false,
                            reason = SeqErrorReason.SYNTAX_ERROR,
                            errorLine = lineNo,
                            errorMessage = "第 $lineNo 行激活目标参与者非法"
                        )
                    }
                    if (ensureParticipant(id) == null) {
                        return SeqParseResult(
                            ok = false,
                            reason = SeqErrorReason.LIMIT_EXCEEDED,
                            errorLine = lineNo,
                            errorMessage = "参与者数量超出 ${SequenceDiagramLimits.MAX_PARTICIPANTS} 个上限"
                        )
                    }
                    val anchorIdx = max(0, events.size - 1)
                    if (isActivate) {
                        if (!pushActivation(id, anchorIdx)) {
                            return SeqParseResult(
                                ok = false,
                                reason = SeqErrorReason.LIMIT_EXCEEDED,
                                errorLine = lineNo,
                                errorMessage = "第 $lineNo 行激活嵌套超过 ${SequenceDiagramLimits.MAX_ACTIVATION_DEPTH} 层上限"
                            )
                        }
                    } else {
                        popActivation(id, anchorIdx)
                    }
                    continue
                }

                val groupStartMatch = GROUP_START_RE.matchEntire(trimmed)
                if (groupStartMatch != null) {
                    if (groupStack.size >= SequenceDiagramLimits.MAX_NESTING_DEPTH) {
                        return SeqParseResult(
                            ok = false,
                            reason = SeqErrorReason.LIMIT_EXCEEDED,
                            errorLine = lineNo,
                            errorMessage = "第 $lineNo 行分组嵌套超过 ${SequenceDiagramLimits.MAX_NESTING_DEPTH} 层上限"
                        )
                    }
                    val kind = SeqGroupKind.fromKeyword(groupStartMatch.groupValues[1]) ?: return SeqParseResult(
                        ok = false,
                        reason = SeqErrorReason.SYNTAX_ERROR,
                        errorLine = lineNo,
                        errorMessage = "第 $lineNo 行未知分组类型"
                    )
                    val label = groupStartMatch.groupValues[2].trim()
                    val group = SeqGroup(
                        id = groups.size,
                        kind = kind,
                        label = label,
                        depth = groupStack.size,
                        startEventIndex = events.size,
                        endEventIndex = -1,
                        dividers = ArrayList(),
                        lineNo = lineNo
                    )
                    groups.add(group)
                    groupStack.addLast(group)
                    events.add(SeqEvent.GroupStart(group.id, group.depth, lineNo))
                    continue
                }

                val divMatch = GROUP_DIVIDER_RE.matchEntire(trimmed)
                if (divMatch != null) {
                    val divKind = divMatch.groupValues[1].lowercase()
                    val divLabel = divMatch.groupValues[2].trim()
                    val top = groupStack.lastOrNull()
                    if (top == null || !(
                        (divKind == "else" && top.kind == SeqGroupKind.ALT) ||
                        (divKind == "and" && top.kind == SeqGroupKind.PAR) ||
                        (divKind == "option" && top.kind == SeqGroupKind.CRITICAL)
                    )) {
                        return SeqParseResult(
                            ok = false,
                            reason = SeqErrorReason.SYNTAX_ERROR,
                            errorLine = lineNo,
                            errorMessage = "第 $lineNo 行 $divKind 缺少匹配的父分组"
                        )
                    }
                    top.dividers.add(SeqGroupDivider(divKind, divLabel, events.size, lineNo))
                    events.add(SeqEvent.GroupDivider(top.id, divKind, divLabel, top.depth, lineNo))
                    continue
                }

                if (trimmed.equals("end", ignoreCase = true)) {
                    if (groupStack.isEmpty()) {
                        return SeqParseResult(
                            ok = false,
                            reason = SeqErrorReason.SYNTAX_ERROR,
                            errorLine = lineNo,
                            errorMessage = "第 $lineNo 行存在多余的 end"
                        )
                    }
                    val closedGroup = groupStack.removeLast()
                    closedGroup.endEventIndex = events.size
                    events.add(SeqEvent.GroupEnd(closedGroup.id, closedGroup.depth, lineNo))
                    continue
                }

                val noteMatch = NOTE_RE.matchEntire(trimmed)
                if (noteMatch != null) {
                    if (stepCount >= SequenceDiagramLimits.MAX_STEPS) {
                        return SeqParseResult(
                            ok = false,
                            reason = SeqErrorReason.LIMIT_EXCEEDED,
                            errorLine = lineNo,
                            errorMessage = "步骤数量超出 ${SequenceDiagramLimits.MAX_STEPS} 步上限"
                        )
                    }
                    val posRaw = noteMatch.groupValues[1].lowercase().replace(Regex("""\s+"""), " ")
                    val pos = when (posRaw) {
                        "left of" -> SeqNotePosition.LEFT
                        "right of" -> SeqNotePosition.RIGHT
                        else -> SeqNotePosition.OVER
                    }
                    val targets = noteMatch.groupValues[2].split(',').map { it.trim() }.filter { it.isNotEmpty() }
                    if (
                        targets.isEmpty() ||
                        (pos != SeqNotePosition.OVER && targets.size > 1) ||
                        targets.size > 2 ||
                        targets.any { !isValidParticipantId(it, true) }
                    ) {
                        return SeqParseResult(
                            ok = false,
                            reason = SeqErrorReason.SYNTAX_ERROR,
                            errorLine = lineNo,
                            errorMessage = "第 $lineNo 行 Note 目标参与者语法错误"
                        )
                    }
                    for (tid in targets) {
                        if (ensureParticipant(tid) == null) {
                            return SeqParseResult(
                                ok = false,
                                reason = SeqErrorReason.LIMIT_EXCEEDED,
                                errorLine = lineNo,
                                errorMessage = "参与者数量超出 ${SequenceDiagramLimits.MAX_PARTICIPANTS} 个上限"
                            )
                        }
                    }
                    val text = noteMatch.groupValues[3].trim()
                    stepCount++
                    events.add(
                        SeqEvent.Note(
                            position = pos,
                            from = targets.first(),
                            to = targets.last(),
                            text = text,
                            lines = splitLabelBreaks(text),
                            lineNo = lineNo
                        )
                    )
                    continue
                }

                val msg = matchMessageLine(trimmed, participantMap)
                if (msg != null) {
                    if (stepCount >= SequenceDiagramLimits.MAX_STEPS) {
                        return SeqParseResult(
                            ok = false,
                            reason = SeqErrorReason.LIMIT_EXCEEDED,
                            errorLine = lineNo,
                            errorMessage = "步骤数量超出 ${SequenceDiagramLimits.MAX_STEPS} 步上限"
                        )
                    }
                    if (ensureParticipant(msg.from) == null || ensureParticipant(msg.to) == null) {
                        return SeqParseResult(
                            ok = false,
                            reason = SeqErrorReason.LIMIT_EXCEEDED,
                            errorLine = lineNo,
                            errorMessage = "参与者数量超出 ${SequenceDiagramLimits.MAX_PARTICIPANTS} 个上限"
                        )
                    }
                    val evIdx = events.size
                    val num = if (autonumber) currentAutoNum else null
                    if (autonumber) currentAutoNum += autonumberStep
                    stepCount++
                    messageCount++
                    events.add(
                        SeqEvent.Message(
                            from = msg.from,
                            to = msg.to,
                            isSelf = msg.from == msg.to,
                            dashed = msg.dashed,
                            head = msg.head,
                            bidirectional = msg.bidirectional,
                            text = msg.text,
                            lines = if (msg.text.isNotEmpty()) splitLabelBreaks(msg.text) else emptyList(),
                            number = num,
                            lineNo = lineNo
                        )
                    )
                    if (msg.activateDelta == 1) {
                        if (!pushActivation(msg.to, evIdx)) {
                            return SeqParseResult(
                                ok = false,
                                reason = SeqErrorReason.LIMIT_EXCEEDED,
                                errorLine = lineNo,
                                errorMessage = "第 $lineNo 行激活嵌套超过 ${SequenceDiagramLimits.MAX_ACTIVATION_DEPTH} 层上限"
                            )
                        }
                    } else if (msg.activateDelta == -1) {
                        popActivation(msg.from, evIdx)
                    }
                    continue
                }

                return SeqParseResult(
                    ok = false,
                    reason = SeqErrorReason.SYNTAX_ERROR,
                    errorLine = lineNo,
                    errorMessage = "第 $lineNo 行无法解析的语法: ${trimmed.take(48)}"
                )
            }

            if (!headerSeen) {
                return SeqParseResult(
                    ok = false,
                    reason = SeqErrorReason.NOT_SEQUENCE,
                    errorLine = 1,
                    errorMessage = "未找到 sequenceDiagram 声明"
                )
            }

            if (groupStack.isNotEmpty()) {
                val unclosed = groupStack.last()
                return SeqParseResult(
                    ok = false,
                    reason = SeqErrorReason.SYNTAX_ERROR,
                    errorLine = unclosed.lineNo,
                    errorMessage = "第 ${unclosed.lineNo} 行的 ${unclosed.kind.keyword} 分组缺少闭合 end"
                )
            }

            if (participants.isEmpty() || stepCount == 0) {
                return SeqParseResult(
                    ok = false,
                    reason = SeqErrorReason.EMPTY,
                    errorLine = 1,
                    errorMessage = "时序图缺少有效的交互步骤"
                )
            }

            val lastIdx = max(0, events.size - 1)
            for ((id, stack) in activationStacks) {
                while (stack.isNotEmpty()) {
                    val (startIdx, depth) = stack.removeLast()
                    activations.add(
                        SeqActivation(
                            participantId = id,
                            startEventIndex = startIdx,
                            endEventIndex = max(startIdx, lastIdx),
                            depth = depth
                        )
                    )
                }
            }

            SeqParseResult(
                ok = true,
                reason = SeqErrorReason.OK,
                diagram = SeqDiagram(
                    title = title,
                    autonumber = autonumber,
                    participants = participants,
                    events = events,
                    groups = groups,
                    activations = activations,
                    participantCount = participants.size,
                    stepCount = stepCount,
                    messageCount = messageCount
                )
            )
        } catch (t: Throwable) {
            SeqParseResult(
                ok = false,
                reason = SeqErrorReason.SYNTAX_ERROR,
                errorLine = 0,
                errorMessage = t.message ?: "解析异常"
            )
        }
    }
}

// --- Text Measurement & Isomorphic Layout Engine (in logical dp/u coordinates) ---

fun interface SeqTextMeasurer {
    fun measure(text: String, fontSize: Float, bold: Boolean): Float
}

object DefaultSeqTextMeasurer : SeqTextMeasurer {
    private fun isWideChar(code: Int): Boolean =
        (code in 0x1100..0x115F) ||
        (code in 0x2E80..0xA4CF) ||
        (code in 0xAC00..0xD7A3) ||
        (code in 0xF900..0xFAFF) ||
        (code in 0xFE10..0xFE6F) ||
        (code in 0xFF00..0xFF60) ||
        (code in 0xFFE0..0xFFE6)

    override fun measure(text: String, fontSize: Float, bold: Boolean): Float {
        if (text.isEmpty()) return 0f
        var units = 0f
        var i = 0
        while (i < text.length) {
            val ch = text[i]
            val code = ch.code
            when {
                isWideChar(code) -> units += 1.02f
                code in 0xD800..0xDBFF -> {
                    units += 1.15f
                    i++
                }
                code == 32 -> units += 0.30f
                ch in "ijlI1.,!|:;'`" -> units += 0.32f
                ch in "mwMW@#%&" -> units += 0.82f
                code in 65..90 -> units += 0.68f
                else -> units += 0.56f
            }
            i++
        }
        return units * fontSize * if (bold) 1.05f else 1.0f
    }
}

data class SeqParticipantLayout(
    val participant: SeqParticipant,
    val wrappedLines: List<String>,
    val boxW: Float,
    var boxH: Float,
    var cx: Float,
    var topY: Float,
    var bottomY: Float
)

sealed class SeqEventLayout {
    abstract val eventIndex: Int

    data class Message(
        override val eventIndex: Int,
        val fromIndex: Int,
        val toIndex: Int,
        val isSelf: Boolean,
        val dashed: Boolean,
        val head: SeqArrowHead,
        val bidirectional: Boolean,
        val number: Int?,
        val numberText: String,
        val fromX: Float,
        val toX: Float,
        val y: Float,
        val endY: Float,
        val selfLoopW: Float,
        val lines: List<String>,
        val fontSize: Float,
        val labelX: Float,
        val labelY: Float,
        val labelW: Float,
        val labelH: Float
    ) : SeqEventLayout()

    data class Note(
        override val eventIndex: Int,
        val position: SeqNotePosition,
        val x: Float,
        val y: Float,
        val w: Float,
        val h: Float,
        val lines: List<String>,
        val fontSize: Float
    ) : SeqEventLayout()
}

data class SeqDividerLayout(
    val kind: String,
    val label: String,
    val displayText: String,
    val y: Float
)

data class SeqGroupLayout(
    val id: Int,
    val kind: SeqGroupKind,
    val label: String,
    val tagW: Float,
    val condDisplayText: String,
    val rectColorLightArgb: Int,
    val rectColorDarkArgb: Int,
    val depth: Int,
    val x: Float,
    val y: Float,
    val w: Float,
    val h: Float,
    val dividers: List<SeqDividerLayout>
)

data class SeqActivationLayout(
    val participantIndex: Int,
    val colorIndex: Int,
    val depth: Int,
    val x: Float,
    val y: Float,
    val w: Float,
    val h: Float
)

data class SeqDiagramLayout(
    val diagram: SeqDiagram,
    val width: Float,
    val height: Float,
    val padding: Float,
    val compact: Boolean,
    val titleText: String,
    val titleX: Float,
    val titleY: Float,
    val participants: List<SeqParticipantLayout>,
    val events: List<SeqEventLayout>,
    val groups: List<SeqGroupLayout>,
    val activations: List<SeqActivationLayout>,
    val lifelineTopY: Float,
    val lifelineBottomY: Float,
    val showBottomBoxes: Boolean,
    val safeCuts: List<Float>
)

data class SeqShareLayout(
    val layout: SeqDiagramLayout,
    val targetWidth: Float,
    val scale: Float,
    val compact: Boolean,
    val showScaleHint: Boolean,
    val scaleHintText: String,
    val captionText: String,
    val captionH: Float,
    val hintH: Float,
    val totalHeight: Float,
    val safeCuts: List<Float>
)

object SequenceDiagramLayouter {

    private fun truncateTextToWidth(
        text: String,
        maxWidth: Float,
        fontSize: Float,
        bold: Boolean,
        measurer: SeqTextMeasurer
    ): String {
        if (text.isEmpty() || maxWidth <= 0f) return ""
        if (measurer.measure(text, fontSize, bold) <= maxWidth) return text
        var lo = 0
        var hi = text.length
        while (lo < hi) {
            val mid = (lo + hi + 1) ushr 1
            if (measurer.measure(text.substring(0, mid) + "…", fontSize, bold) <= maxWidth) lo = mid
            else hi = mid - 1
        }
        return if (lo > 0) text.substring(0, lo).trimEnd() + "…" else "…"
    }

    private fun wrapSingleLine(
        line: String,
        maxWidth: Float,
        fontSize: Float,
        bold: Boolean,
        measurer: SeqTextMeasurer
    ): List<String> {
        if (line.isEmpty()) return listOf("")
        if (measurer.measure(line, fontSize, bold) <= maxWidth) return listOf(line)

        val out = ArrayList<String>()
        var cur = ""
        var lastBreakIdx = -1
        for (ch in line) {
            val next = cur + ch
            if (measurer.measure(next, fontSize, bold) <= maxWidth || cur.isEmpty()) {
                cur = next
                if (ch == ' ' || ch == '/' || ch == '-' || ch == '_' || ch == ',' || ch == '.') {
                    lastBreakIdx = cur.length
                }
            } else {
                if (lastBreakIdx > 0 && lastBreakIdx < cur.length && cur.length - lastBreakIdx <= 14) {
                    out.add(cur.substring(0, lastBreakIdx).trimEnd())
                    cur = cur.substring(lastBreakIdx).trimStart() + ch
                } else {
                    out.add(cur.trimEnd())
                    cur = if (ch == ' ') "" else ch.toString()
                }
                lastBreakIdx = -1
            }
        }
        if (cur.isNotEmpty()) out.add(cur.trimEnd())
        return if (out.isEmpty()) listOf("") else out
    }

    private fun wrapTextLines(
        rawLines: List<String>,
        maxWidth: Float,
        fontSize: Float,
        bold: Boolean,
        maxLines: Int,
        measurer: SeqTextMeasurer
    ): List<String> {
        val result = ArrayList<String>()
        for (raw in rawLines) {
            result.addAll(wrapSingleLine(raw, maxWidth, fontSize, bold, measurer))
        }
        if (maxLines > 0 && result.size > maxLines) {
            val kept = result.subList(0, maxLines).toMutableList()
            kept[maxLines - 1] = truncateTextToWidth(kept[maxLines - 1], maxWidth, fontSize, bold, measurer)
            return kept
        }
        return result
    }

    fun layout(
        diagram: SeqDiagram,
        compact: Boolean = false,
        measurer: SeqTextMeasurer = DefaultSeqTextMeasurer
    ): SeqDiagramLayout {
        // Compact dimensions strictly aligned with §4.3 (maxBoxW=78, colGap=12)
        val pad = if (compact) 12f else 16f
        val pFontSize = if (compact) 11f else 12.5f
        val msgFontSize = if (compact) 10.5f else 12f
        val noteFontSize = if (compact) 10.5f else 11.5f
        val minBoxW = if (compact) 58f else 88f
        val maxBoxW = if (compact) 78f else 148f
        val minBoxH = if (compact) 34f else 38f
        val boxPadX = if (compact) 8f else 14f
        val boxPadY = 8f
        val pLineH = if (compact) 14.5f else 16f
        val actorIconH = 26f
        val baseColGap = if (compact) 12f else 28f
        val baseColPitchMin = if (compact) 84f else 148f
        val maxPairPitch = if (compact) 156f else 260f

        val pIndexById = HashMap<String, Int>(diagram.participants.size)
        diagram.participants.forEachIndexed { idx, p -> pIndexById[p.id] = idx }

        var maxBoxWMeasured = minBoxW
        var maxBoxHMeasured = minBoxH
        val pLayouts = diagram.participants.map { p ->
            val wrapped = wrapTextLines(p.labelLines, maxBoxW - boxPadX * 2f, pFontSize, true, 3, measurer)
            var textW = 0f
            for (l in wrapped) textW = max(textW, measurer.measure(l, pFontSize, true))
            val boxW = max(minBoxW, min(maxBoxW, ceil(textW + boxPadX * 2f)))
            val contentH = wrapped.size * pLineH + boxPadY * 2f +
                if (p.kind == SeqParticipantKind.ACTOR) actorIconH else 3f
            val boxH = max(minBoxH, ceil(contentH))
            maxBoxWMeasured = max(maxBoxWMeasured, boxW)
            maxBoxHMeasured = max(maxBoxHMeasured, boxH)
            SeqParticipantLayout(p, wrapped, boxW, 0f, 0f, 0f, 0f)
        }
        pLayouts.forEach { it.boxH = maxBoxHMeasured }

        val n = pLayouts.size
        val defaultPitch = max(maxBoxWMeasured + baseColGap, baseColPitchMin)
        val pairPitches = FloatArray(max(0, n - 1)) { defaultPitch }

        for (ev in diagram.events) {
            if (ev is SeqEvent.Message && !ev.isSelf && ev.lines.isNotEmpty()) {
                val i1 = pIndexById[ev.from] ?: continue
                val i2 = pIndexById[ev.to] ?: continue
                if (abs(i2 - i1) == 1) {
                    val pairIdx = min(i1, i2)
                    val badgeExtra = if (ev.number != null) 24f else 0f
                    var longestTokenW = 0f
                    var naturalLineW = 0f
                    for (rawLine in ev.lines) {
                        naturalLineW = max(naturalLineW, measurer.measure(rawLine, msgFontSize, false))
                        for (tok in rawLine.split(Regex("""\s+"""))) {
                            longestTokenW = max(longestTokenW, measurer.measure(tok, msgFontSize, false))
                        }
                    }
                    val naturalW = naturalLineW + badgeExtra + 28f
                    val desired = min(
                        maxPairPitch,
                        max(pairPitches[pairIdx], min(naturalW, max(defaultPitch, longestTokenW + badgeExtra + 34f)))
                    )
                    pairPitches[pairIdx] = ceil(desired)
                }
            }
        }

        val maxGroupDepth = diagram.groups.fold(0) { acc, g -> max(acc, g.depth + 1) }
        val groupMarginX = maxGroupDepth * 8f + if (maxGroupDepth > 0) 10f else 0f
        var extraLeft = groupMarginX
        var extraRight = groupMarginX
        val noteMaxW = if (compact) 150f else 210f

        for (ev in diagram.events) {
            when (ev) {
                is SeqEvent.Note -> {
                    val fi = pIndexById[ev.from] ?: 0
                    val ti = pIndexById[ev.to] ?: 0
                    if ((ev.position == SeqNotePosition.LEFT && fi == 0) ||
                        (ev.position == SeqNotePosition.RIGHT && ti == n - 1)
                    ) {
                        val wrapped = wrapTextLines(ev.lines, noteMaxW - 22f, noteFontSize, false, 0, measurer)
                        var maxLineW = 0f
                        for (l in wrapped) maxLineW = max(maxLineW, measurer.measure(l, noteFontSize, false))
                        val actualBoxW = max(84f, min(noteMaxW, ceil(maxLineW + 24f)))
                        if (ev.position == SeqNotePosition.LEFT && fi == 0) {
                            extraLeft = max(extraLeft, ceil(max(0f, actualBoxW + 14f - pLayouts[0].boxW / 2f)))
                        }
                        if (ev.position == SeqNotePosition.RIGHT && ti == n - 1) {
                            extraRight = max(extraRight, ceil(max(0f, actualBoxW + 14f - pLayouts[n - 1].boxW / 2f)))
                        }
                    }
                }
                is SeqEvent.Message -> {
                    if (ev.isSelf && pIndexById[ev.from] == n - 1) {
                        val badgeExtra = if (ev.number != null) 24f else 0f
                        var maxL = 0f
                        for (l in ev.lines) maxL = max(maxL, measurer.measure(l, msgFontSize, false))
                        val selfLabelW = if (ev.lines.isNotEmpty()) min(180f, maxL + badgeExtra + 16f) else 0f
                        extraRight = max(extraRight, ceil(46f + selfLabelW))
                    }
                }
                else -> Unit
            }
        }

        var curX = pad + extraLeft + pLayouts[0].boxW / 2f
        pLayouts[0].cx = curX.roundToInt().toFloat()
        for (i in 1 until n) {
            curX += pairPitches[i - 1]
            pLayouts[i].cx = curX.roundToInt().toFloat()
        }
        val contentRight = pLayouts[n - 1].cx + pLayouts[n - 1].boxW / 2f + extraRight
        val totalWidth = ceil(contentRight + pad)

        var curY = pad
        var titleText = ""
        var titleX = 0f
        var titleY = 0f
        if (diagram.title.isNotEmpty()) {
            titleText = truncateTextToWidth(diagram.title, max(120f, totalWidth - pad * 2f), 13.5f, true, measurer)
            titleX = totalWidth / 2f
            titleY = curY + 14f
            curY += 28f
        }

        val topBoxY = curY
        pLayouts.forEach { it.topY = topBoxY }
        curY = topBoxY + maxBoxHMeasured + 18f

        class MutableGroupBounds(
            val group: SeqGroup,
            var topY: Float,
            var bottomY: Float = topY,
            var leftX: Float = Float.POSITIVE_INFINITY,
            var rightX: Float = Float.NEGATIVE_INFINITY,
            val dividers: MutableList<SeqDividerLayout> = ArrayList()
        )

        val eventLayouts = ArrayList<SeqEventLayout>()
        val activeGroups = ArrayList<MutableGroupBounds>()
        val groupBounds = HashMap<Int, MutableGroupBounds>()
        val safeCuts = ArrayList<Float>()
        val stepAnchorMidY = HashMap<Int, Float>()

        fun recordSafeCut(y: Float) {
            val ry = y.roundToInt().toFloat()
            if (safeCuts.isEmpty() || ry - safeCuts.last() >= 8f) {
                safeCuts.add(ry)
            }
        }

        recordSafeCut(curY - 8f)
        val msgLineH = 16f
        val noteLineH = 16f

        for (idx in diagram.events.indices) {
            when (val ev = diagram.events[idx]) {
                is SeqEvent.GroupStart -> {
                    val grp = diagram.groups[ev.groupId]
                    if (activeGroups.isEmpty()) recordSafeCut(curY - 4f)
                    val topY = curY
                    val gb = MutableGroupBounds(grp, topY)
                    groupBounds[grp.id] = gb
                    activeGroups.add(gb)
                    curY += if (grp.kind == SeqGroupKind.RECT) 12f else 30f
                    stepAnchorMidY[idx] = curY
                }
                is SeqEvent.GroupDivider -> {
                    val gb = groupBounds[ev.groupId]
                    curY += 6f
                    val divY = curY
                    val rawDiv = if (ev.label.isNotEmpty()) "[${ev.dividerKind}: ${ev.label}]" else "[${ev.dividerKind}]"
                    gb?.dividers?.add(SeqDividerLayout(ev.dividerKind, ev.label, rawDiv, divY))
                    curY += 24f
                    stepAnchorMidY[idx] = divY + 12f
                }
                is SeqEvent.GroupEnd -> {
                    val gb = groupBounds[ev.groupId]
                    curY += 10f
                    gb?.bottomY = curY
                    if (activeGroups.isNotEmpty() && activeGroups.last().group.id == ev.groupId) {
                        activeGroups.removeAt(activeGroups.lastIndex)
                    }
                    curY += 10f
                    stepAnchorMidY[idx] = curY - 5f
                    if (activeGroups.isEmpty()) recordSafeCut(curY - 4f)
                }
                is SeqEvent.Note -> {
                    val fi = pIndexById[ev.from] ?: 0
                    val ti = pIndexById[ev.to] ?: 0
                    val leftIdx = min(fi, ti)
                    val rightIdx = max(fi, ti)
                    val leftCx = pLayouts[leftIdx].cx
                    val rightCx = pLayouts[rightIdx].cx

                    val noteMaxInnerW = if (ev.position == SeqNotePosition.OVER && leftIdx != rightIdx) {
                        max(120f, (rightCx - leftCx) + pLayouts[leftIdx].boxW * 0.6f - 24f)
                    } else {
                        noteMaxW - 22f
                    }
                    val wrapped = wrapTextLines(ev.lines, noteMaxInnerW, noteFontSize, false, 0, measurer)
                    var maxLineW = 0f
                    for (l in wrapped) maxLineW = max(maxLineW, measurer.measure(l, noteFontSize, false))
                    val minNoteW = if (ev.position == SeqNotePosition.OVER && leftIdx != rightIdx) {
                        (rightCx - leftCx) + 48f
                    } else {
                        84f
                    }
                    val boxW = max(minNoteW, min(noteMaxInnerW + 24f, ceil(maxLineW + 24f)))
                    val boxH = ceil(wrapped.size * noteLineH + 14f)

                    var boxX = when (ev.position) {
                        SeqNotePosition.LEFT -> leftCx - 14f - boxW
                        SeqNotePosition.RIGHT -> rightCx + 14f
                        SeqNotePosition.OVER -> (leftCx + rightCx) / 2f - boxW / 2f
                    }
                    boxX = boxX.roundToInt().toFloat().coerceIn(pad, max(pad, totalWidth - pad - boxW))

                    curY += 8f
                    val boxY = curY
                    curY += boxH + 10f

                    eventLayouts.add(
                        SeqEventLayout.Note(
                            eventIndex = idx,
                            position = ev.position,
                            x = boxX,
                            y = boxY,
                            w = boxW,
                            h = boxH,
                            lines = wrapped,
                            fontSize = noteFontSize
                        )
                    )
                    stepAnchorMidY[idx] = boxY + boxH / 2f
                    for (ag in activeGroups) {
                        ag.leftX = min(ag.leftX, boxX)
                        ag.rightX = max(ag.rightX, boxX + boxW)
                    }
                    recordSafeCut(curY - 4f)
                }
                is SeqEvent.Message -> {
                    val fi = pIndexById[ev.from] ?: 0
                    val ti = pIndexById[ev.to] ?: 0
                    val fromX = pLayouts[fi].cx
                    val toX = pLayouts[ti].cx
                    val badgeW = if (ev.number != null) 23f else 0f
                    val numStr = ev.number?.toString().orEmpty()

                    if (ev.isSelf) {
                        val selfLoopW = 38f
                        val selfLoopH = 26f
                        val maxSelfLabelW = max(96f, min(200f, totalWidth - pad - (fromX + selfLoopW + 14f) - badgeW))
                        val wrapped = if (ev.lines.isNotEmpty()) {
                            wrapTextLines(ev.lines, maxSelfLabelW, msgFontSize, false, 3, measurer)
                        } else emptyList()
                        var maxTextW = 0f
                        for (l in wrapped) maxTextW = max(maxTextW, measurer.measure(l, msgFontSize, false))
                        val extraLines = max(0, wrapped.size - 1)
                        val stepH = 50f + extraLines * msgLineH
                        val startY = curY + 10f
                        val endY = startY + selfLoopH + extraLines * 6f
                        val labelW = if (wrapped.isNotEmpty() || ev.number != null) ceil(maxTextW + badgeW + 12f) else 0f
                        val labelH = if (wrapped.isNotEmpty()) wrapped.size * msgLineH + 6f else if (ev.number != null) 22f else 0f
                        val labelX = fromX + selfLoopW + 8f
                        val labelY = ((startY + endY) / 2f - labelH / 2f).roundToInt().toFloat()

                        eventLayouts.add(
                            SeqEventLayout.Message(
                                eventIndex = idx,
                                fromIndex = fi,
                                toIndex = ti,
                                isSelf = true,
                                dashed = ev.dashed,
                                head = ev.head,
                                bidirectional = ev.bidirectional,
                                number = ev.number,
                                numberText = numStr,
                                fromX = fromX,
                                toX = toX,
                                y = startY,
                                endY = endY,
                                selfLoopW = selfLoopW,
                                lines = wrapped,
                                fontSize = msgFontSize,
                                labelX = labelX,
                                labelY = labelY,
                                labelW = labelW,
                                labelH = labelH
                            )
                        )
                        stepAnchorMidY[idx] = (startY + endY) / 2f
                        curY += max(stepH, (endY - curY) + 14f)
                        for (ag in activeGroups) {
                            ag.leftX = min(ag.leftX, fromX - 24f)
                            ag.rightX = max(ag.rightX, max(labelX + labelW + 8f, fromX + selfLoopW + 14f))
                        }
                        recordSafeCut(curY - 4f)
                    } else {
                        val spanW = abs(toX - fromX)
                        val maxLabelW = max(72f, min(spanW - 22f - badgeW, if (compact) 180f else 240f))
                        val wrapped = if (ev.lines.isNotEmpty()) {
                            wrapTextLines(ev.lines, maxLabelW, msgFontSize, false, 3, measurer)
                        } else emptyList()
                        var maxTextW = 0f
                        for (l in wrapped) maxTextW = max(maxTextW, measurer.measure(l, msgFontSize, false))
                        val extraLines = max(0, wrapped.size - 1)
                        val labelW = if (wrapped.isNotEmpty() || ev.number != null) ceil(maxTextW + badgeW + 12f) else 0f
                        val labelH = if (wrapped.isNotEmpty()) wrapped.size * msgLineH + 4f else if (ev.number != null) 20f else 0f
                        val stepH = 42f + extraLines * msgLineH
                        val arrowY = curY + max(24f, labelH + 8f)
                        val midX = (fromX + toX) / 2f
                        val labelX = (midX - labelW / 2f).roundToInt().toFloat()
                        val labelY = (arrowY - labelH - 5f).roundToInt().toFloat()

                        eventLayouts.add(
                            SeqEventLayout.Message(
                                eventIndex = idx,
                                fromIndex = fi,
                                toIndex = ti,
                                isSelf = false,
                                dashed = ev.dashed,
                                head = ev.head,
                                bidirectional = ev.bidirectional,
                                number = ev.number,
                                numberText = numStr,
                                fromX = fromX,
                                toX = toX,
                                y = arrowY,
                                endY = arrowY,
                                selfLoopW = 0f,
                                lines = wrapped,
                                fontSize = msgFontSize,
                                labelX = labelX,
                                labelY = labelY,
                                labelW = labelW,
                                labelH = labelH
                            )
                        )
                        stepAnchorMidY[idx] = arrowY
                        curY += max(stepH, (arrowY - curY) + 14f)

                        val minX = min(min(fromX, toX), labelX)
                        val maxX = max(max(fromX, toX), labelX + labelW)
                        for (ag in activeGroups) {
                            ag.leftX = min(ag.leftX, minX - 18f)
                            ag.rightX = max(ag.rightX, maxX + 18f)
                        }
                        recordSafeCut(curY - 4f)
                    }
                }
            }
        }

        val groupLayouts = diagram.groups.map { g ->
            val gb = groupBounds[g.id]!!
            val padX = 16f + (maxGroupDepth - 1 - g.depth) * 8f
            val defaultLeft = pLayouts.first().cx - pLayouts.first().boxW / 2f
            val defaultRight = pLayouts.last().cx + pLayouts.last().boxW / 2f
            var leftX = if (gb.leftX.isFinite()) gb.leftX - padX else defaultLeft - padX
            var rightX = if (gb.rightX.isFinite()) gb.rightX + padX else defaultRight + padX
            val minLeftBound = pad / 2f + g.depth * 4f
            val maxRightBound = totalWidth - pad / 2f - g.depth * 4f

            val tagW = if (g.kind == SeqGroupKind.RECT) 0f else max(44f, ceil(measurer.measure(g.kind.keyword, 11f, true) + 22f))
            val rawCond = if (g.kind != SeqGroupKind.RECT && g.label.isNotEmpty()) "[${g.label}]" else ""
            val desiredMinW = max(120f, if (rawCond.isNotEmpty()) tagW + 18f + ceil(measurer.measure(rawCond, 11f, false)) else 120f)

            leftX = max(minLeftBound, leftX.roundToInt().toFloat())
            rightX = min(maxRightBound, max(rightX, leftX + desiredMinW).roundToInt().toFloat())
            val boxW = max(120f, (rightX - leftX).roundToInt().toFloat())

            val condDisplay = if (rawCond.isNotEmpty()) {
                truncateTextToWidth(rawCond, max(24f, boxW - tagW - 18f), 11f, false, measurer)
            } else ""
            val formattedDividers = gb.dividers.map { d ->
                d.copy(displayText = truncateTextToWidth(d.displayText, max(24f, boxW - 20f), 11f, false, measurer))
            }

            val rectLight = if (g.kind == SeqGroupKind.RECT) SequenceDiagramThemes.parseRectColorArgb(g.label, false) else 0
            val rectDark = if (g.kind == SeqGroupKind.RECT) SequenceDiagramThemes.parseRectColorArgb(g.label, true) else 0

            SeqGroupLayout(
                id = g.id,
                kind = g.kind,
                label = g.label,
                tagW = tagW,
                condDisplayText = condDisplay,
                rectColorLightArgb = rectLight,
                rectColorDarkArgb = rectDark,
                depth = g.depth,
                x = leftX,
                y = gb.topY.roundToInt().toFloat(),
                w = boxW,
                h = max(36f, (gb.bottomY - gb.topY).roundToInt().toFloat()),
                dividers = formattedDividers
            )
        }

        val activationLayouts = diagram.activations.mapNotNull { act ->
            val pIdx = pIndexById[act.participantId] ?: return@mapNotNull null
            val p = pLayouts[pIdx]
            val startY = stepAnchorMidY[act.startEventIndex] ?: (topBoxY + maxBoxHMeasured + 16f)
            val endY = stepAnchorMidY[act.endEventIndex] ?: (curY - 10f)
            val visualDepth = min(2, act.depth)
            val barW = 10f
            val x = (p.cx - barW / 2f + visualDepth * 5f).roundToInt().toFloat()
            val y = startY.roundToInt().toFloat()
            val h = max(18f, (endY - startY + 6f).roundToInt().toFloat())
            SeqActivationLayout(pIdx, p.participant.colorIndex, visualDepth, x, y, barW, h)
        }

        val lifelineTopY = topBoxY + maxBoxHMeasured
        val lifelineBottomY = curY + 8f
        val provisionalHeight = lifelineBottomY + pad
        val showBottomBoxes = diagram.stepCount > 6 || provisionalHeight > 360f
        var totalHeight = provisionalHeight
        if (showBottomBoxes) {
            pLayouts.forEach { it.bottomY = lifelineBottomY }
            totalHeight = lifelineBottomY + maxBoxHMeasured + pad
        }

        return SeqDiagramLayout(
            diagram = diagram,
            width = totalWidth,
            height = ceil(totalHeight),
            padding = pad,
            compact = compact,
            titleText = titleText,
            titleX = titleX,
            titleY = titleY,
            participants = pLayouts,
            events = eventLayouts,
            groups = groupLayouts,
            activations = activationLayouts,
            lifelineTopY = lifelineTopY,
            lifelineBottomY = lifelineBottomY,
            showBottomBoxes = showBottomBoxes,
            safeCuts = safeCuts
        )
    }

    fun computeShareLayout(
        diagram: SeqDiagram,
        targetWidth: Float = 456f,
        showCaption: Boolean = true,
        measurer: SeqTextMeasurer = DefaultSeqTextMeasurer
    ): SeqShareLayout {
        val pCount = diagram.participantCount
        val compact = pCount >= 5
        val base = layout(diagram, compact = compact, measurer = measurer)
        val scale = if (base.width > targetWidth) targetWidth / base.width else 1f
        val showScaleHint = pCount >= 7 && scale < 0.68f
        val captionH = if (showCaption) 18f else 0f
        val hintH = if (showScaleHint) 18f else 0f
        val totalHeight = captionH + ceil(base.height * scale) + hintH

        // Strictly monotonic deduplicated safeCuts after scaling
        val cuts = ArrayList<Float>(base.safeCuts.size)
        for (y in base.safeCuts) {
            val sy = (captionH + y * scale).roundToInt().toFloat()
            if (cuts.isEmpty() || sy - cuts.last() >= 4f) {
                cuts.add(sy)
            }
        }

        return SeqShareLayout(
            layout = base,
            targetWidth = targetWidth,
            scale = scale,
            compact = compact,
            showScaleHint = showScaleHint,
            scaleHintText = if (showScaleHint) "宽幅时序图已等比缩放，建议在全屏查看高清原图" else "",
            captionText = "SEQUENCE DIAGRAM · $pCount 参与者",
            captionH = captionH,
            hintH = hintH,
            totalHeight = totalHeight,
            safeCuts = cuts
        )
    }
}
