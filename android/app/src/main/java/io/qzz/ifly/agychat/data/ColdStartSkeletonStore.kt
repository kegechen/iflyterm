package io.qzz.ifly.agychat.data

import android.content.Context
import org.json.JSONArray
import org.json.JSONObject
import kotlin.math.roundToInt

/**
 * Pure geometry-only blueprint for a single row on the home conversation list.
 * Stores NO titles, previews, paths, or any user content — only layout metrics
 * so cold-start skeleton cards align closely with real cards before data arrives.
 */
data class SkeletonRowSpec(
    val type: Int,
    val heightDp: Float,
    val isHistory: Boolean = false,
    val hasStateBar: Boolean = false,
    val previewLines: Int = 1,
    val hasChipRow: Boolean = false,
    val hasTeam: Boolean = false,
    val headerWidthDp: Float = 68f,
    val titleFrac: Float = 0.52f,
    val metaFrac: Float = 0.42f
) {
    companion object {
        const val TYPE_HEADER = 0
        const val TYPE_CARD = 1
        const val TYPE_LOAD_MORE = 2
    }
}

data class SkeletonBlueprint(
    val rows: List<SkeletonRowSpec>
)

/**
 * Per-host SharedPreferences store for home-screen cold-start skeleton blueprints.
 * Returns null for first-launch / newly-paired hosts so ColdStartSkeletonView keeps
 * its default placeholder until at least one live layout has been observed.
 */
object ColdStartSkeletonStore {
    private const val PREF_NAME = "iflyterm_skeleton_blueprints"
    private const val KEY_PREFIX = "bp_v1_"
    const val MAX_ROWS = 12
    private const val MAX_JSON_LEN = 8 * 1024

    private fun prefs(context: Context) =
        context.applicationContext.getSharedPreferences(PREF_NAME, Context.MODE_PRIVATE)

    private fun keyForHost(hostId: String): String = KEY_PREFIX + hostId.trim()

    fun load(context: Context, hostId: String): SkeletonBlueprint? {
        val cleanId = hostId.trim()
        if (cleanId.isEmpty()) return null
        val raw = runCatching { prefs(context).getString(keyForHost(cleanId), null) }.getOrNull()
            ?.takeIf { it.isNotBlank() && it.length <= MAX_JSON_LEN }
            ?: return null
        return parse(raw)
    }

    fun save(context: Context, hostId: String, blueprint: SkeletonBlueprint) {
        val cleanId = hostId.trim()
        if (cleanId.isEmpty()) return
        runCatching {
            val normalized = normalizeRows(blueprint.rows)
            if (normalized.none { it.type == SkeletonRowSpec.TYPE_CARD }) {
                clear(context, cleanId)
                return
            }
            val encoded = serialize(normalized)
            prefs(context).edit().putString(keyForHost(cleanId), encoded).apply()
        }
    }

    fun clear(context: Context, hostId: String) {
        val cleanId = hostId.trim()
        if (cleanId.isEmpty()) return
        runCatching {
            prefs(context).edit().remove(keyForHost(cleanId)).apply()
        }
    }

    private fun normalizeRows(rows: List<SkeletonRowSpec>): List<SkeletonRowSpec> {
        if (rows.isEmpty()) return emptyList()
        val out = ArrayList<SkeletonRowSpec>(rows.size.coerceAtMost(MAX_ROWS))
        for (row in rows) {
            if (out.size >= MAX_ROWS) break
            when (row.type) {
                SkeletonRowSpec.TYPE_HEADER -> out.add(
                    SkeletonRowSpec(
                        type = SkeletonRowSpec.TYPE_HEADER,
                        heightDp = sanitizeDp(row.heightDp, 22f, 56f, 34f),
                        headerWidthDp = sanitizeDp(row.headerWidthDp, 44f, 180f, 68f)
                    )
                )
                SkeletonRowSpec.TYPE_CARD -> out.add(
                    SkeletonRowSpec(
                        type = SkeletonRowSpec.TYPE_CARD,
                        heightDp = sanitizeDp(row.heightDp, 56f, 220f, 96f),
                        isHistory = row.isHistory,
                        hasStateBar = !row.isHistory && row.hasStateBar,
                        previewLines = row.previewLines.coerceIn(1, 2),
                        hasChipRow = !row.isHistory && row.hasChipRow,
                        hasTeam = !row.isHistory && row.hasTeam,
                        titleFrac = quantizeFrac(row.titleFrac, 0.25f, 0.85f),
                        metaFrac = quantizeFrac(row.metaFrac, 0.25f, 0.80f)
                    )
                )
                SkeletonRowSpec.TYPE_LOAD_MORE -> out.add(
                    SkeletonRowSpec(
                        type = SkeletonRowSpec.TYPE_LOAD_MORE,
                        heightDp = sanitizeDp(row.heightDp, 36f, 80f, 52f)
                    )
                )
            }
        }
        return out
    }

    private fun sanitizeDp(value: Float, minVal: Float, maxVal: Float, fallback: Float): Float {
        val safe = if (value.isFinite()) value else fallback
        return safe.coerceIn(minVal, maxVal).roundToInt().toFloat()
    }

    private fun quantizeFrac(value: Float, minVal: Float, maxVal: Float): Float {
        val clamped = if (value.isFinite()) value.coerceIn(minVal, maxVal) else (minVal + maxVal) / 2f
        return ((clamped * 20f).roundToInt() / 20f).coerceIn(minVal, maxVal)
    }

    private fun serialize(rows: List<SkeletonRowSpec>): String {
        val arr = JSONArray()
        for (r in rows) {
            val o = JSONObject()
            o.put("t", r.type)
            o.put("h", r.heightDp.roundToInt())
            when (r.type) {
                SkeletonRowSpec.TYPE_HEADER -> {
                    o.put("hw", r.headerWidthDp.roundToInt())
                }
                SkeletonRowSpec.TYPE_CARD -> {
                    if (r.isHistory) o.put("his", 1)
                    if (r.hasStateBar) o.put("sb", 1)
                    o.put("pl", r.previewLines)
                    if (r.hasChipRow) o.put("cr", 1)
                    if (r.hasTeam) o.put("tm", 1)
                    o.put("tf", (r.titleFrac * 100f).roundToInt())
                    o.put("mf", (r.metaFrac * 100f).roundToInt())
                }
            }
            arr.put(o)
        }
        return JSONObject().put("v", 1).put("r", arr).toString()
    }

    private fun parse(raw: String): SkeletonBlueprint? {
        return runCatching {
            val root = JSONObject(raw)
            if (root.optInt("v", 0) != 1) return null
            val arr = root.optJSONArray("r") ?: return null
            val parsed = ArrayList<SkeletonRowSpec>(arr.length().coerceAtMost(MAX_ROWS))
            for (i in 0 until arr.length().coerceAtMost(MAX_ROWS)) {
                val o = arr.optJSONObject(i) ?: continue
                val type = o.optInt("t", -1)
                val h = o.optInt("h", 0).toFloat()
                when (type) {
                    SkeletonRowSpec.TYPE_HEADER -> parsed.add(
                        SkeletonRowSpec(
                            type = SkeletonRowSpec.TYPE_HEADER,
                            heightDp = h,
                            headerWidthDp = o.optInt("hw", 68).toFloat()
                        )
                    )
                    SkeletonRowSpec.TYPE_CARD -> parsed.add(
                        SkeletonRowSpec(
                            type = SkeletonRowSpec.TYPE_CARD,
                            heightDp = h,
                            isHistory = o.optInt("his", 0) == 1,
                            hasStateBar = o.optInt("sb", 0) == 1,
                            previewLines = o.optInt("pl", 1),
                            hasChipRow = o.optInt("cr", 0) == 1,
                            hasTeam = o.optInt("tm", 0) == 1,
                            titleFrac = o.optInt("tf", 50) / 100f,
                            metaFrac = o.optInt("mf", 40) / 100f
                        )
                    )
                    SkeletonRowSpec.TYPE_LOAD_MORE -> parsed.add(
                        SkeletonRowSpec(
                            type = SkeletonRowSpec.TYPE_LOAD_MORE,
                            heightDp = h
                        )
                    )
                }
            }
            val normalized = normalizeRows(parsed)
            if (normalized.none { it.type == SkeletonRowSpec.TYPE_CARD }) null else SkeletonBlueprint(normalized)
        }.getOrNull()
    }
}
