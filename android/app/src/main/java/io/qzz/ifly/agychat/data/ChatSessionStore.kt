package io.qzz.ifly.agychat.data

import android.content.Context
import android.content.SharedPreferences
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.HostTag
import io.qzz.ifly.agychat.PendingQuote
import io.qzz.ifly.agychat.UiFormatHelper
import io.qzz.ifly.agychat.cache.EncryptedSnapshotCache
import io.qzz.ifly.agychat.cache.SnapshotNamespace
import io.qzz.ifly.agychat.cache.SnapshotWriteGuard
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import org.json.JSONArray
import org.json.JSONObject
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.IOException
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors

data class QueuedPrompt(
    val id: String = UUID.randomUUID().toString(),
    val text: String,
    val createdAt: Long = System.currentTimeMillis(),
    val syncedToServer: Boolean = false
)

data class OptimisticPrompt(
    val id: String = "opt-${System.currentTimeMillis()}-${(100..999).random()}",
    val text: String,
    val createdAt: Long = System.currentTimeMillis(),
    var status: String = "sending", // sending | sent | unconfirmed | failed
    var errorMsg: String = "",
    var isSteer: Boolean = false,
    var sentAt: Long = 0L,
    var baselineLastSeq: Int = -1,
    var baselineKnown: Boolean = false
)

internal object DraftImageUriCodec {
    const val DEFAULT_MAX_COUNT = 4

    fun normalize(uris: Collection<String>, maxCount: Int = DEFAULT_MAX_COUNT): List<String> {
        if (maxCount <= 0 || uris.isEmpty()) return emptyList()
        val seen = LinkedHashSet<String>()
        val out = ArrayList<String>(minOf(uris.size, maxCount))
        for (raw in uris) {
            if (out.size >= maxCount) break
            val u = raw.trim()
            if (u.isEmpty() || u.any { it.code < 0x20 || it.code == 0x7F }) continue
            if (seen.add(u)) out.add(u)
        }
        return out
    }

    fun encode(uris: Collection<String>, maxCount: Int = DEFAULT_MAX_COUNT): String {
        val list = normalize(uris, maxCount)
        if (list.isEmpty()) return ""
        val sb = StringBuilder()
        sb.append('[')
        for ((idx, item) in list.withIndex()) {
            if (idx > 0) sb.append(',')
            sb.append('"')
            for (ch in item) {
                when (ch) {
                    '\\' -> sb.append("\\\\")
                    '"' -> sb.append("\\\"")
                    '\t' -> sb.append("\\t")
                    else -> sb.append(ch)
                }
            }
            sb.append('"')
        }
        sb.append(']')
        return sb.toString()
    }

    fun decode(raw: String?, maxCount: Int = DEFAULT_MAX_COUNT): List<String> {
        if (raw.isNullOrBlank() || maxCount <= 0) return emptyList()
        val s = raw.trim()
        if (!s.startsWith('[') || !s.endsWith(']')) return emptyList()
        val parsed = ArrayList<String>()
        var i = 1
        val end = s.length - 1
        while (i < end && s[i].isWhitespace()) i++
        if (i == end) return emptyList()
        var expectValue = true
        while (i < end) {
            while (i < end && s[i].isWhitespace()) i++
            if (i >= end) break
            if (!expectValue) {
                if (s[i] != ',') return emptyList()
                i++
                while (i < end && s[i].isWhitespace()) i++
                if (i >= end) return emptyList() // trailing comma
                expectValue = true
            }
            if (s[i] != '"') return emptyList()
            i++
            val sb = StringBuilder()
            var closed = false
            while (i < end) {
                val ch = s[i++]
                if (ch == '"') {
                    closed = true
                    break
                }
                if (ch == '\\' && i < end) {
                    val esc = s[i++]
                    when (esc) {
                        '\\', '"', '/' -> sb.append(esc)
                        't' -> sb.append('\t')
                        'n' -> sb.append('\n')
                        'r' -> sb.append('\r')
                        'u' -> {
                            if (i + 4 > end) return emptyList()
                            val hex = s.substring(i, i + 4).toIntOrNull(16) ?: return emptyList()
                            sb.append(hex.toChar())
                            i += 4
                        }
                        else -> sb.append(esc)
                    }
                } else {
                    sb.append(ch)
                }
            }
            if (!closed) return emptyList()
            parsed.add(sb.toString())
            expectValue = false
        }
        return normalize(parsed, maxCount)
    }
}

internal object OptimisticPromptReconciler {
    const val CLOCK_SKEW_MS = 15_000L
    private const val TRUNCATION_MIN_PREFIX_CHARS = 64
    private const val SYMBOL_TOLERANT_MIN_CHARS = 8
    private const val MERGED_SEGMENT_MIN_CHARS = 6
    private const val UNINITIALIZED_TAIL_WINDOW = 40
    private val PEER_INJECTION_PREFIX_RE = Regex(
        "^\\[(?:REQ|ACK|DONE|PING|PROGRESS)\\b",
        RegexOption.IGNORE_CASE
    )

    fun normalizePromptForMatch(text: String): String {
        val unified = io.qzz.ifly.agychat.ChatQuoteHelper.stripTrailingAliasMappingFooter(text)
            .replace("\r\n", "\n")
            .replace("\r", "\n")
            .replace("\u001B[200~", "")
            .replace("\u001B[201~", "")
        val sb = StringBuilder(unified.length)
        for (ch in unified) {
            if (ch == '\u200B' || ch == '\u200C' || ch == '\u200D' || ch == '\uFEFF') continue
            val code = ch.code
            if (ch == '\n' || ch == '\t') {
                sb.append(ch)
            } else if (code < 0x20 || code == 0x7F || (code in 0x80..0x9F)) {
                continue
            } else {
                sb.append(ch)
            }
        }
        return sb.toString().trim()
    }

    private fun collapseWhitespaceForMatch(text: String): String {
        if (text.isEmpty()) return ""
        val sb = StringBuilder(text.length)
        var pendingSpace = false
        for (ch in text) {
            if (ch.isWhitespace()) {
                if (sb.isNotEmpty()) pendingSpace = true
            } else {
                if (pendingSpace) {
                    sb.append(' ')
                    pendingSpace = false
                }
                sb.append(ch)
            }
        }
        return sb.toString()
    }

    private fun stripTrailingEllipsis(text: String): String {
        var s = text.trimEnd()
        while (s.endsWith("...") || s.endsWith("…")) {
            s = if (s.endsWith("...")) s.dropLast(3).trimEnd() else s.dropLast(1).trimEnd()
        }
        return s
    }

    private fun stripSymbolsForMatch(text: String): String {
        val sb = StringBuilder(text.length)
        for (ch in text) {
            if (Character.isLetterOrDigit(ch)) {
                sb.append(ch)
            }
        }
        return sb.toString()
    }

    fun promptsMatch(optText: String, realContent: String): Boolean {
        val normOpt = normalizePromptForMatch(optText)
        val normReal = normalizePromptForMatch(realContent)
        if (normOpt.isEmpty() || normReal.isEmpty()) return false
        if (normOpt == normReal) return true
        val colOpt = collapseWhitespaceForMatch(normOpt)
        val colReal = collapseWhitespaceForMatch(normReal)
        if (colOpt.isNotEmpty() && colOpt == colReal) return true
        val trimOpt = stripTrailingEllipsis(colOpt)
        val trimReal = stripTrailingEllipsis(colReal)
        val minLen = minOf(trimOpt.length, trimReal.length)
        if (minLen >= TRUNCATION_MIN_PREFIX_CHARS &&
            (trimOpt.startsWith(trimReal) || trimReal.startsWith(trimOpt))
        ) {
            return true
        }
        val symOpt = stripSymbolsForMatch(normOpt)
        val symReal = stripSymbolsForMatch(normReal)
        val minSymLen = minOf(symOpt.length, symReal.length)
        if (minSymLen >= SYMBOL_TOLERANT_MIN_CHARS) {
            if (symOpt == symReal) return true
            if (minSymLen >= TRUNCATION_MIN_PREFIX_CHARS &&
                (symOpt.startsWith(symReal) || symReal.startsWith(symOpt))
            ) {
                return true
            }
        }
        // Multi-line CLI queue merge reconciliation: when the CLI merges a human prompt with another
        // queued prompt or peer protocol message via '\n' (e.g. "<human>\n[PING REQ-...]" or
        // "[PING REQ-...]\n<human>"), match exact newline-bounded segments while guarding against
        // short polite tokens (e.g. "好"/"1"/"ok") colliding with unrelated multi-line text.
        if (normReal.contains('\n')) {
            val realLines = normReal.split('\n')
                .map { collapseWhitespaceForMatch(it) }
                .filter { it.isNotEmpty() }
            val realHasPeerLine = realLines.any { PEER_INJECTION_PREFIX_RE.containsMatchIn(it) }
            if (normOpt.length >= MERGED_SEGMENT_MIN_CHARS || realHasPeerLine) {
                if (normReal.startsWith("$normOpt\n") ||
                    normReal.endsWith("\n$normOpt") ||
                    normReal.contains("\n$normOpt\n")
                ) {
                    return true
                }
                val optLines = normOpt.split('\n')
                    .map { collapseWhitespaceForMatch(it) }
                    .filter { it.isNotEmpty() }
                val segLen = optLines.size
                val canSymMatch = symOpt.length >= SYMBOL_TOLERANT_MIN_CHARS
                val realSymLines = if (canSymMatch) realLines.map { stripSymbolsForMatch(it) } else null
                val optSymLines = if (canSymMatch) optLines.map { stripSymbolsForMatch(it) } else null
                if (segLen > 0 && segLen <= realLines.size) {
                    for (i in 0..(realLines.size - segLen)) {
                        var allEq = true
                        for (j in 0 until segLen) {
                            if (realLines[i + j] != optLines[j]) {
                                allEq = false
                                break
                            }
                        }
                        if (allEq) return true
                        if (realSymLines != null && optSymLines != null) {
                            var allSymEq = true
                            for (j in 0 until segLen) {
                                if (realSymLines[i + j] != optSymLines[j]) {
                                    allSymEq = false
                                    break
                                }
                            }
                            if (allSymEq) return true
                        }
                    }
                }
                for (i in realLines.indices) {
                    val ln = realLines[i]
                    if (segLen != 1) {
                        if (colOpt.isNotEmpty() && ln == colOpt) return true
                        if (realSymLines != null && realSymLines[i] == symOpt) return true
                    }
                    val trimLn = stripTrailingEllipsis(ln)
                    val segMinLen = minOf(trimOpt.length, trimLn.length)
                    if (segMinLen >= TRUNCATION_MIN_PREFIX_CHARS &&
                        (trimOpt.startsWith(trimLn) || trimLn.startsWith(trimOpt))
                    ) {
                        return true
                    }
                }
            }
        }
        return false
    }

    /**
     * Computes the highest historical item seq that strictly predates [opt] so a prompt sent from
     * a blank or uninitialized tab neither falsely matches old history nor misses an already-landed
     * turn in [items].
     */
    fun calibrateBaselineSeq(
        opt: OptimisticPrompt,
        items: List<AgyChatItem>,
        parseIsoUtcMillis: (String) -> Long? = { UiFormatHelper.parseIsoUtcMillis(it) }
    ): Int {
        var baseline = -1
        for (item in items) {
            val ts = parseIsoUtcMillis(item.createdAt)
            if (ts != null) {
                if (ts >= opt.createdAt - CLOCK_SKEW_MS) {
                    break
                }
            } else if (item.role == "user" && promptsMatch(opt.text, item.content)) {
                break
            }
            if (item.seq > baseline) {
                baseline = item.seq
            }
        }
        return baseline
    }

    private fun isCrossSessionInjectionMismatch(optText: String, realContent: String): Boolean {
        val normReal = normalizePromptForMatch(realContent)
        if (!PEER_INJECTION_PREFIX_RE.containsMatchIn(normReal)) return false
        val normOpt = normalizePromptForMatch(optText)
        return !PEER_INJECTION_PREFIX_RE.containsMatchIn(normOpt)
    }

    private fun hasActivityAfterIndex(items: List<AgyChatItem>, userIdx: Int): Boolean {
        for (i in (userIdx + 1) until items.size) {
            val r = items[i].role
            if (r == "assistant" || r == "tool") return true
        }
        return false
    }

    /**
     * Reconciles pending optimistic bubbles against authoritative transcript items in two passes:
     * 1) Text-based 1-to-1 match (active sending/sent prompts prioritized over stale unconfirmed)
     *    across all user items newer than each prompt's baselineLastSeq.
     * 2) Sequence+activity fallback for sent prompts whose CLI-expanded text diverged, using
     *    session-scoped [consumedUserSeqs] so a seq matched by an earlier prompt can never be
     *    reused across snapshots to wrongly retire a later prompt.
     */
    fun reconcile(
        prompts: MutableList<OptimisticPrompt>,
        items: List<AgyChatItem>,
        runState: String,
        nowMs: Long,
        reconcileDelayMs: Long,
        runningGraceMs: Long,
        consumedUserSeqs: MutableSet<Int> = HashSet(),
        parseIsoUtcMillis: (String) -> Long? = { UiFormatHelper.parseIsoUtcMillis(it) }
    ) {
        if (prompts.isEmpty()) return
        val removedIds = HashSet<String>()

        // Pass 1a: prioritize active (sending/sent) prompts for text 1-to-1 match.
        for (opt in prompts) {
            if (opt.status != "sending" && opt.status != "sent") continue
            val matchedSeq = findTextMatchSeq(opt, items, consumedUserSeqs, parseIsoUtcMillis)
            if (matchedSeq != null) {
                consumedUserSeqs.add(matchedSeq)
                removedIds.add(opt.id)
            }
        }
        // Pass 1b: allow remaining unconsumed user items to self-heal stale unconfirmed prompts.
        for (opt in prompts) {
            if (opt.status != "unconfirmed" || removedIds.contains(opt.id)) continue
            val matchedSeq = findTextMatchSeq(opt, items, consumedUserSeqs, parseIsoUtcMillis)
            if (matchedSeq != null) {
                consumedUserSeqs.add(matchedSeq)
                removedIds.add(opt.id)
            }
        }

        // Pass 2: sequence + subsequent assistant/tool activity fallback for sent prompts
        // (e.g. slash commands or @file mentions expanded by the CLI).
        for (opt in prompts) {
            if (opt.status != "sent" || removedIds.contains(opt.id) || !opt.baselineKnown) continue
            var fallbackSeq: Int? = null
            for (idx in items.indices) {
                val item = items[idx]
                if (item.role != "user") continue
                if (item.seq <= opt.baselineLastSeq) continue
                if (consumedUserSeqs.contains(item.seq)) continue
                if (isCrossSessionInjectionMismatch(opt.text, item.content)) continue
                if (hasActivityAfterIndex(items, idx)) {
                    fallbackSeq = item.seq
                    break
                }
            }
            if (fallbackSeq != null) {
                consumedUserSeqs.add(fallbackSeq)
                removedIds.add(opt.id)
            }
        }

        // Pass 3: remove matched prompts and apply timeout / unconfirmed transitions to survivors.
        val it = prompts.iterator()
        while (it.hasNext()) {
            val opt = it.next()
            if (removedIds.contains(opt.id)) {
                it.remove()
                continue
            }
            if (opt.status == "failed") continue
            if (opt.status == "sent") {
                val sentBase = if (opt.sentAt > 0L) opt.sentAt else opt.createdAt
                val elapsed = nowMs - sentBase
                val normOpt = normalizePromptForMatch(opt.text)
                if (runState == "running") {
                    if (elapsed >= runningGraceMs) {
                        it.remove()
                    }
                } else if (elapsed >= reconcileDelayMs) {
                    if (normOpt.startsWith("/")) {
                        it.remove()
                    } else {
                        opt.status = "unconfirmed"
                        opt.errorMsg = "终端未确认收到该消息，请检查终端状态或点击重发"
                    }
                }
            }
        }
    }

    private fun findTextMatchSeq(
        opt: OptimisticPrompt,
        items: List<AgyChatItem>,
        consumedSeqs: Set<Int>,
        parseIsoUtcMillis: (String) -> Long?
    ): Int? {
        if (opt.baselineKnown) {
            for (item in items) {
                if (item.role != "user") continue
                if (item.seq <= opt.baselineLastSeq) continue
                if (consumedSeqs.contains(item.seq)) continue
                if (promptsMatch(opt.text, item.content)) return item.seq
            }
            return null
        }
        val startIdx = (items.size - UNINITIALIZED_TAIL_WINDOW).coerceAtLeast(0)
        for (i in startIdx until items.size) {
            val item = items[i]
            if (item.role != "user") continue
            if (consumedSeqs.contains(item.seq)) continue
            val ts = parseIsoUtcMillis(item.createdAt)
            if (ts != null && ts < opt.createdAt - CLOCK_SKEW_MS) continue
            if (promptsMatch(opt.text, item.content)) return item.seq
        }
        return null
    }
}

data class IncrementalSyncAnchor(
    val afterSeq: Long,
    val afterId: String
)

data class CachedChatTailPayload(
    val conversationId: String,
    val title: String,
    val hasMore: Boolean,
    val items: List<AgyChatItem>,
    val provider: String = ""
)

data class DiskHydrationGuard(
    val hostTag: HostTag,
    val keyEpoch: Int,
    val hostGen: Long
)

/**
 * Pure-JVM chat cold-start disk hydration isolation, incremental `/api/agy/chat?after_seq=&after_id=`
 * anchor/merge logic, and binary snapshot codec (zero `org.json.*` / Android runtime dependencies).
 */
object ChatIncrementalSyncLogic {
    const val MAX_PERSISTED_TAIL_ITEMS = 40
    const val MAX_PERSISTED_TAIL_BYTES = 2 * 1024 * 1024
    const val TAIL_SCHEMA_VERSION = 1
    const val HISTORY_PAGE_SCHEMA_VERSION = 1

    private const val CODEC_MAGIC = 0x49464354 // "IFCT"
    private const val CODEC_VERSION = 1
    private const val MAX_DECODE_ITEMS = 256
    private const val MAX_DECODE_TOOLS = 64
    private const val MAX_DECODE_STRING_BYTES = 2 * 1024 * 1024

    fun tailSnapshotKey(conversationId: String): String = "chat_tail:${conversationId.trim()}"

    fun historyPageSnapshotKey(conversationId: String, beforeSeq: Int, limit: Int): String =
        "chat_page:${conversationId.trim()}:$beforeSeq:$limit"

    fun isItemRunning(item: AgyChatItem): Boolean {
        if (item.status.equals("running", ignoreCase = true)) return true
        return item.tools.any { it.status.equals("running", ignoreCase = true) }
    }

    fun isViewingDeepHistory(session: ChatSessionStore.WarmSession): Boolean {
        return session.historyWindowMode.equals("around_seq", ignoreCase = true) && session.historyHasMoreNewer
    }

    fun createOptimisticPrompt(
        session: ChatSessionStore.WarmSession,
        text: String,
        steer: Boolean
    ): OptimisticPrompt {
        // Never calibrate optimistic baseline against a deep-history around_seq slice
        // or a disk-hydrated snapshot (`hydratedFromDiskCache == true` / `!initialized`);
        // defer calibration until the authoritative network tail snapshot lands.
        val canTrustItems = !isViewingDeepHistory(session) &&
            !session.baselineStaleAfterHistoryExit &&
            !session.hydratedFromDiskCache
        val baselineKnown = canTrustItems &&
            session.initialized &&
            (session.conversationId.isNotBlank() || session.items.isNotEmpty())
        val baselineSeq = if (baselineKnown) (session.items.maxOfOrNull { it.seq } ?: -1) else -1
        return OptimisticPrompt(
            text = text,
            status = "sending",
            isSteer = steer,
            baselineLastSeq = baselineSeq,
            baselineKnown = baselineKnown
        )
    }

    /**
     * Computes `(after_seq, after_id)` matching PC server `sliceChatItemsAfterAnchor`
     * (`server/agy_chat.go`):
     * - Returns `null` for empty lists or `astudio` (which always resets on the server).
     * - If any item is still `running`, anchors before `earliestRunningSeq`: prefers exact
     *   `seq == min(earliestRunningSeq - 1, lastSeq)` with its `id`, otherwise falls back to the
     *   nearest visible predecessor `seq < earliestRunningSeq` (so sparse seq transcripts do not
     *   falsely trigger `full_reset_required`), or `(targetSeq, "")` when the running card is the
     *   very first item in the local window (failing closed to `full_reset_required` on server).
     * - Otherwise anchors on the latest item's `(seq, id)`.
     */
    fun computeIncrementalSyncAnchor(
        items: List<AgyChatItem>,
        provider: String = ""
    ): IncrementalSyncAnchor? {
        if (items.isEmpty()) return null
        if (provider.trim().equals("astudio", ignoreCase = true)) return null

        val lastValid = items
            .filter { it.seq >= 0 && it.id.isNotBlank() }
            .maxByOrNull { it.seq }
            ?: return null

        val earliestRunningSeq = items
            .filter { isItemRunning(it) }
            .minOfOrNull { it.seq }

        if (earliestRunningSeq != null) {
            if (earliestRunningSeq <= 0) {
                return IncrementalSyncAnchor(afterSeq = 0L, afterId = "")
            }
            val targetSeq = minOf(earliestRunningSeq - 1, lastValid.seq).coerceAtLeast(0)
            val exact = items.lastOrNull { it.seq == targetSeq && it.id.isNotBlank() }
            if (exact != null) {
                return IncrementalSyncAnchor(afterSeq = targetSeq.toLong(), afterId = exact.id)
            }
            val predecessor = items
                .filter { it.seq in 0..targetSeq && it.id.isNotBlank() }
                .maxByOrNull { it.seq }
            if (predecessor != null) {
                return IncrementalSyncAnchor(afterSeq = predecessor.seq.toLong(), afterId = predecessor.id)
            }
            return IncrementalSyncAnchor(afterSeq = targetSeq.toLong(), afterId = "")
        }

        return IncrementalSyncAnchor(
            afterSeq = lastValid.seq.toLong(),
            afterId = lastValid.id
        )
    }

    /**
     * Hard invariant: when `incremental == true && !fullResetRequired`, the server's `has_more`
     * only reflects whether the delta slice itself was truncated (always `false` on success) and
     * MUST NEVER overwrite local `session.hasMore`.
     */
    fun resolveMergedHasMore(
        existingHasMore: Boolean,
        respHasMore: Boolean,
        incremental: Boolean,
        fullResetRequired: Boolean
    ): Boolean {
        return if (incremental && !fullResetRequired) {
            existingHasMore
        } else {
            respHasMore
        }
    }

    /**
     * Merges incremental delta items into [existing]: updates running/changed cards in place by
     * `id` (or positive `seq` fallback) and appends new items in deterministic `seq` order with
     * zero duplicates.
     */
    fun mergeIncrementalChatItems(
        existing: List<AgyChatItem>,
        delta: List<AgyChatItem>
    ): List<AgyChatItem> {
        if (delta.isEmpty()) return existing.toList()
        if (existing.isEmpty()) return delta.sortedBy { it.seq }
        val merged = ArrayList<AgyChatItem>(existing.size + delta.size)
        merged.addAll(existing)
        val idxById = HashMap<String, Int>(merged.size * 2)
        val idxBySeq = HashMap<Int, Int>(merged.size * 2)
        for (i in merged.indices) {
            val item = merged[i]
            if (item.id.isNotBlank()) idxById[item.id] = i
            if (item.seq > 0) idxBySeq[item.seq] = i
        }
        for (incoming in delta) {
            val matchIdx = (if (incoming.id.isNotBlank()) idxById[incoming.id] else null)
                ?: (if (incoming.seq > 0) idxBySeq[incoming.seq] else null)
            if (matchIdx != null) {
                val prev = merged[matchIdx]
                if (prev.id.isNotBlank() && prev.id != incoming.id) {
                    idxById.remove(prev.id)
                }
                if (prev.seq > 0 && prev.seq != incoming.seq) {
                    idxBySeq.remove(prev.seq)
                }
                merged[matchIdx] = incoming
                if (incoming.id.isNotBlank()) idxById[incoming.id] = matchIdx
                if (incoming.seq > 0) idxBySeq[incoming.seq] = matchIdx
            } else {
                val newIdx = merged.size
                merged.add(incoming)
                if (incoming.id.isNotBlank()) idxById[incoming.id] = newIdx
                if (incoming.seq > 0) idxBySeq[incoming.seq] = newIdx
            }
        }
        merged.sortBy { it.seq }
        return merged
    }

    /**
     * 4-way hydration gate + session state isolation guard before applying an async decrypted
     * disk snapshot onto a cold `WarmSession`.
     */
    fun canApplyDiskHydration(
        session: ChatSessionStore.WarmSession,
        payload: CachedChatTailPayload,
        guard: DiskHydrationGuard,
        currentHostId: String,
        currentHostEpoch: Long,
        currentHostGen: Long,
        currentKeyEpoch: Int,
        isDiskAllowed: Boolean
    ): Boolean {
        if (payload.items.isEmpty()) return false
        if (guard.hostTag.hostId.isBlank()) return false
        if (currentHostEpoch != guard.hostTag.epoch) return false
        if (currentHostId != guard.hostTag.hostId || session.hostId != guard.hostTag.hostId) return false
        if (currentHostGen != guard.hostGen) return false
        if (currentKeyEpoch != guard.keyEpoch) return false
        if (!isDiskAllowed) return false
        if (session.initialized) return false
        if (isViewingDeepHistory(session) || session.baselineStaleAfterHistoryExit) return false
        if (session.items.isNotEmpty()) return false
        val sessConv = session.conversationId.trim()
        val payConv = payload.conversationId.trim()
        if (sessConv.isNotEmpty() && payConv.isNotEmpty() && sessConv != payConv) return false
        return true
    }

    /**
     * Applies cold-start disk snapshot strictly filling ONLY `items`, `hasMore`, `title`,
     * while enforcing `initialized = false`, `needsStateResync = true`, `hydratedFromDiskCache = true`.
     * NEVER mutates `runState`, `authoritativeSnapshotSeq`, notifications, or sounds.
     */
    fun applyDiskHydration(
        session: ChatSessionStore.WarmSession,
        payload: CachedChatTailPayload,
        guard: DiskHydrationGuard,
        currentHostId: String,
        currentHostEpoch: Long,
        currentHostGen: Long,
        currentKeyEpoch: Int,
        isDiskAllowed: Boolean
    ): Boolean {
        if (!canApplyDiskHydration(
                session = session,
                payload = payload,
                guard = guard,
                currentHostId = currentHostId,
                currentHostEpoch = currentHostEpoch,
                currentHostGen = currentHostGen,
                currentKeyEpoch = currentKeyEpoch,
                isDiskAllowed = isDiskAllowed
            )
        ) {
            return false
        }
        session.items.clear()
        session.items.addAll(payload.items)
        session.hasMore = payload.hasMore
        if (payload.title.isNotBlank() && (session.title.isBlank() || session.title == "终端对话")) {
            session.title = payload.title
        }
        if (session.provider.isBlank() && payload.provider.isNotBlank()) {
            session.provider = payload.provider
        }
        session.initialized = false
        session.needsStateResync = true
        session.hydratedFromDiskCache = true
        return true
    }

    /**
     * Applies authoritative network snapshot items (incremental delta, full reset, WS reconnect
     * overlap, or live tail push) onto [session] and returns `isIncremental` for listener rendering.
     */
    fun applyNetworkSnapshotItems(
        session: ChatSessionStore.WarmSession,
        snap: ChatSnapshot,
        fromReconcile: Boolean = false,
        authoritativeTailReset: Boolean = false,
        promotedFromBlank: Boolean = false,
        snapCleared: Boolean = false
    ): Boolean {
        val preserveDeepHistory = isViewingDeepHistory(session) && !snapCleared && !promotedFromBlank
        val awaitingAuthoritativeTail = session.baselineStaleAfterHistoryExit &&
            !authoritativeTailReset &&
            !snapCleared &&
            !promotedFromBlank
        if (preserveDeepHistory || awaitingAuthoritativeTail) {
            return true
        }

        val isVerifiedIncremental = snap.incremental &&
            !snap.fullResetRequired &&
            !authoritativeTailReset &&
            !promotedFromBlank &&
            !snapCleared

        if (isVerifiedIncremental) {
            val merged = mergeIncrementalChatItems(session.items, snap.items)
            session.items.clear()
            session.items.addAll(merged)
            session.hasMore = resolveMergedHasMore(
                existingHasMore = session.hasMore,
                respHasMore = snap.hasMore,
                incremental = true,
                fullResetRequired = false
            )
            session.initialized = true
            session.hydratedFromDiskCache = false
            session.needsStateResync = false
            return true
        }

        val canMergeReconnectSnapshot = !authoritativeTailReset &&
            session.initialized &&
            !session.hydratedFromDiskCache &&
            !snap.fullResetRequired &&
            snap.type == "snapshot" &&
            !fromReconcile &&
            !promotedFromBlank &&
            !snapCleared &&
            session.items.isNotEmpty() &&
            snap.items.isNotEmpty()

        if (canMergeReconnectSnapshot) {
            val firstSnapSeq = snap.items.first().seq
            val lastLocalSeq = session.items.last().seq
            val preservedOlder = if (firstSnapSeq <= lastLocalSeq) {
                session.items.filter { it.seq < firstSnapSeq }
            } else {
                emptyList()
            }
            return if (preservedOlder.isNotEmpty()) {
                val merged = ArrayList<AgyChatItem>(preservedOlder.size + snap.items.size)
                merged.addAll(preservedOlder)
                merged.addAll(snap.items)
                session.items.clear()
                session.items.addAll(merged)
                session.hydratedFromDiskCache = false
                true
            } else {
                session.items.clear()
                session.items.addAll(snap.items)
                session.hasMore = snap.hasMore
                session.hydratedFromDiskCache = false
                false
            }
        }

        val isFullReplacement = authoritativeTailReset ||
            !session.initialized ||
            snap.fullResetRequired ||
            (snap.type == "snapshot" && !fromReconcile) ||
            promotedFromBlank ||
            snapCleared

        if (isFullReplacement) {
            if (authoritativeTailReset || promotedFromBlank || snapCleared) {
                session.baselineStaleAfterHistoryExit = false
            }
            session.items.clear()
            session.items.addAll(snap.items)
            session.hasMore = resolveMergedHasMore(
                existingHasMore = session.hasMore,
                respHasMore = snap.hasMore,
                incremental = false,
                fullResetRequired = snap.fullResetRequired
            )
            session.initialized = true
            session.hydratedFromDiskCache = false
            session.needsStateResync = false
            return false
        }

        // Live WS `tail` update (or reconcile) when already initialized.
        val idxById = HashMap<String, Int>(session.items.size)
        for (i in session.items.indices) {
            idxById[session.items[i].id] = i
        }
        for (incoming in snap.items) {
            val idx = idxById[incoming.id]
            if (idx != null) {
                session.items[idx] = incoming
            } else {
                session.items.add(incoming)
            }
        }
        if (!snap.hasMore) {
            session.hasMore = false
        }
        session.hydratedFromDiskCache = false
        return true
    }

    fun encodeTailPayload(
        payload: CachedChatTailPayload,
        maxItems: Int = MAX_PERSISTED_TAIL_ITEMS
    ): ByteArray {
        val cap = maxItems.coerceAtLeast(1)
        val trimmed = payload.items.size > cap
        val persistedItems = if (trimmed) payload.items.takeLast(cap) else payload.items
        val persistedHasMore = payload.hasMore || trimmed

        val baos = ByteArrayOutputStream(2048)
        val dos = DataOutputStream(baos)
        dos.writeInt(CODEC_MAGIC)
        dos.writeInt(CODEC_VERSION)
        writeStr(dos, payload.conversationId)
        writeStr(dos, payload.title)
        writeStr(dos, payload.provider)
        dos.writeBoolean(persistedHasMore)
        dos.writeInt(persistedItems.size)
        for (item in persistedItems) {
            dos.writeInt(item.seq)
            writeStr(dos, item.id)
            writeStr(dos, item.role)
            writeStr(dos, item.content)
            writeStr(dos, item.thinking)
            writeStr(dos, item.status)
            writeStr(dos, item.createdAt)
            writeStr(dos, item.model)
            dos.writeInt(item.tools.size)
            for (tool in item.tools) {
                writeStr(dos, tool.name)
                writeStr(dos, tool.summary)
                writeStr(dos, tool.argsPreview)
                writeStr(dos, tool.outputPreview)
                if (tool.exitCode != null) {
                    dos.writeBoolean(true)
                    dos.writeInt(tool.exitCode)
                } else {
                    dos.writeBoolean(false)
                }
                writeStr(dos, tool.status)
            }
            val rt = item.roundtableMeta
            if (rt != null) {
                dos.writeBoolean(true)
                writeStr(dos, rt.roundtableId)
                writeStr(dos, rt.topic)
                dos.writeInt(rt.round)
                dos.writeInt(rt.maxRounds)
                writeStr(dos, rt.phaseLabel)
                writeStr(dos, rt.seatId)
                writeStr(dos, rt.kind)
                writeStr(dos, rt.summary)
                dos.writeBoolean(rt.collapsedByDefault)
            } else {
                dos.writeBoolean(false)
            }
        }
        dos.flush()
        return baos.toByteArray()
    }

    fun decodeTailPayload(bytes: ByteArray): CachedChatTailPayload? {
        return try {
            val dis = DataInputStream(ByteArrayInputStream(bytes))
            if (dis.readInt() != CODEC_MAGIC) return null
            if (dis.readInt() != CODEC_VERSION) return null
            val convId = readStr(dis)
            val title = readStr(dis)
            val provider = readStr(dis)
            val hasMore = dis.readBoolean()
            val itemCount = dis.readInt()
            if (itemCount < 0 || itemCount > MAX_DECODE_ITEMS) return null
            val items = ArrayList<AgyChatItem>(itemCount)
            for (i in 0 until itemCount) {
                val seq = dis.readInt()
                val id = readStr(dis)
                val role = readStr(dis)
                val content = readStr(dis)
                val thinking = readStr(dis)
                val status = readStr(dis)
                val createdAt = readStr(dis)
                val model = readStr(dis)
                val toolCount = dis.readInt()
                if (toolCount < 0 || toolCount > MAX_DECODE_TOOLS) return null
                val tools = ArrayList<AgyChatTool>(toolCount)
                for (j in 0 until toolCount) {
                    val tName = readStr(dis)
                    val tSummary = readStr(dis)
                    val tArgs = readStr(dis)
                    val tOutput = readStr(dis)
                    val hasExit = dis.readBoolean()
                    val exitCode = if (hasExit) dis.readInt() else null
                    val tStatus = readStr(dis)
                    tools.add(
                        AgyChatTool(
                            name = tName,
                            summary = tSummary,
                            argsPreview = tArgs,
                            outputPreview = tOutput,
                            exitCode = exitCode,
                            status = tStatus
                        )
                    )
                }
                val hasRt = dis.readBoolean()
                val rtMeta = if (hasRt) {
                    RoundtableChatMeta(
                        roundtableId = readStr(dis),
                        topic = readStr(dis),
                        round = dis.readInt(),
                        maxRounds = dis.readInt(),
                        phaseLabel = readStr(dis),
                        seatId = readStr(dis),
                        kind = readStr(dis),
                        summary = readStr(dis),
                        collapsedByDefault = dis.readBoolean()
                    )
                } else null
                items.add(
                    AgyChatItem(
                        seq = seq,
                        id = id,
                        role = role,
                        content = content,
                        thinking = thinking,
                        status = status,
                        createdAt = createdAt,
                        model = model,
                        tools = tools,
                        roundtableMeta = rtMeta
                    )
                )
            }
            CachedChatTailPayload(
                conversationId = convId,
                title = title,
                hasMore = hasMore,
                items = items,
                provider = provider
            )
        } catch (_: Throwable) {
            null
        }
    }

    fun persistTailSnapshot(
        cache: EncryptedSnapshotCache,
        hostTag: HostTag,
        payload: CachedChatTailPayload,
        writeGuard: SnapshotWriteGuard? = null
    ): Boolean {
        val cid = payload.conversationId.trim()
        if (cid.isEmpty() || payload.items.isEmpty()) return false
        var limit = minOf(payload.items.size, MAX_PERSISTED_TAIL_ITEMS)
        var encoded = encodeTailPayload(payload, maxItems = limit)
        while (encoded.size > MAX_PERSISTED_TAIL_BYTES && limit > 4) {
            limit = (limit / 2).coerceAtLeast(4)
            encoded = encodeTailPayload(payload, maxItems = limit)
        }
        if (encoded.size > MAX_PERSISTED_TAIL_BYTES) return false
        return cache.putBytes(
            hostTag = hostTag,
            namespace = SnapshotNamespace.CHAT_TAIL,
            key = tailSnapshotKey(cid),
            payloadBytes = encoded,
            schemaVersion = TAIL_SCHEMA_VERSION,
            writeGuard = writeGuard
        )
    }

    fun readTailSnapshot(
        cache: EncryptedSnapshotCache,
        hostTag: HostTag,
        conversationId: String
    ): CachedChatTailPayload? {
        val cid = conversationId.trim()
        if (cid.isEmpty()) return null
        val res = cache.get(
            hostTag = hostTag,
            namespace = SnapshotNamespace.CHAT_TAIL,
            key = tailSnapshotKey(cid),
            expectedSchemaVersion = TAIL_SCHEMA_VERSION
        ) ?: return null
        return decodeTailPayload(res.payloadBytes)
    }

    fun persistHistoryPage(
        cache: EncryptedSnapshotCache,
        hostTag: HostTag,
        conversationId: String,
        beforeSeq: Int,
        limit: Int,
        items: List<AgyChatItem>,
        hasMore: Boolean,
        writeGuard: SnapshotWriteGuard? = null
    ): Boolean {
        val cid = conversationId.trim()
        if (cid.isEmpty() || beforeSeq <= 0 || limit <= 0 || items.isEmpty()) return false
        if (cid.startsWith("astudio:")) return false
        if (items.any { isItemRunning(it) }) return false
        val encoded = encodeTailPayload(
            CachedChatTailPayload(
                conversationId = cid,
                title = "",
                hasMore = hasMore,
                items = items
            ),
            maxItems = items.size
        )
        if (encoded.size > MAX_PERSISTED_TAIL_BYTES) return false
        return cache.putBytes(
            hostTag = hostTag,
            namespace = SnapshotNamespace.CHAT_HISTORY_PAGE,
            key = historyPageSnapshotKey(cid, beforeSeq, limit),
            payloadBytes = encoded,
            schemaVersion = HISTORY_PAGE_SCHEMA_VERSION,
            writeGuard = writeGuard
        )
    }

    fun readHistoryPage(
        cache: EncryptedSnapshotCache,
        hostTag: HostTag,
        conversationId: String,
        beforeSeq: Int,
        limit: Int
    ): CachedChatTailPayload? {
        val cid = conversationId.trim()
        if (cid.isEmpty() || beforeSeq <= 0 || limit <= 0) return null
        if (cid.startsWith("astudio:")) return null
        val res = cache.get(
            hostTag = hostTag,
            namespace = SnapshotNamespace.CHAT_HISTORY_PAGE,
            key = historyPageSnapshotKey(cid, beforeSeq, limit),
            expectedSchemaVersion = HISTORY_PAGE_SCHEMA_VERSION
        ) ?: return null
        return decodeTailPayload(res.payloadBytes)
    }

    private fun writeStr(dos: DataOutputStream, s: String) {
        val bytes = s.toByteArray(Charsets.UTF_8)
        dos.writeInt(bytes.size)
        if (bytes.isNotEmpty()) dos.write(bytes)
    }

    private fun readStr(dis: DataInputStream): String {
        val len = dis.readInt()
        if (len < 0 || len > MAX_DECODE_STRING_BYTES) {
            throw IOException("Invalid string length: $len")
        }
        if (len == 0) return ""
        val buf = ByteArray(len)
        dis.readFully(buf)
        return String(buf, Charsets.UTF_8)
    }
}

/**
 * Application-scoped in-memory cache + warm WebSocket pool (60s idle TTL)
 * + persistent per-host/per-session drafts + editable/deletable/steerable send queue.
 * All session/conversation/draft namespaces are strictly partitioned by hostId.
 */
object ChatSessionStore {
    private const val MAX_CACHED_CHATS = 16
    private const val WARM_WS_TTL_MS = 60_000L
    private const val MAX_QUEUE_ITEMS = 30
    private const val MAX_QUEUE_TEXT_CHARS = 65536
    private const val MAX_DRAFT_TEXT_BYTES = 65536
    private const val OPTIMISTIC_RECONCILE_DELAY_MS = 12_000L
    private const val OPTIMISTIC_RUNNING_GRACE_MS = 22_000L
    private const val MAX_OPTIMISTIC_RECONCILE_RETRIES = 2
    private const val MAX_PENDING_WS_SENDS = 32
    private const val TAIL_PERSIST_THROTTLE_MS = 3_000L
    /** Wait budget (10s) after WS send before falling back to HTTP with the SAME client_msg_id. */
    const val WS_SEND_HTTP_FALLBACK_TIMEOUT_MS = 10_000L

    private val mainHandler = Handler(Looper.getMainLooper())
    private val sendExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "agy-send-queue").apply { isDaemon = true }
    }
    private val draftSyncExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "agy-draft-sync").apply { isDaemon = true }
    }
    private val reconcileExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "agy-opt-reconcile").apply { isDaemon = true }
    }
    private val diskCacheExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "agy-chat-disk-cache").apply { isDaemon = true }
    }

    private val draftUnsupportedHostEpochs = ConcurrentHashMap<String, Long>()
    private val cachedConversationsByHost = ConcurrentHashMap<String, ConversationsPayload>()
    private val cachedConversationsUpdatedAtByHost = ConcurrentHashMap<String, Long>()
    private val cachedActiveRoundtablesByHost = ConcurrentHashMap<String, List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview>>()
    private val roundtableUiStateLock = Any()
    private val seenRoundtableSummaryByHost = HashMap<String, LinkedHashMap<String, Long>>()
    private val dismissedDoneRoundtableByHost = HashMap<String, LinkedHashMap<String, Long>>()
    private val hiddenHistoryLock = Any()
    private val hiddenHistoryByHost = HashMap<String, LinkedHashSet<String>>()

    fun getHiddenHistoryIds(hostId: String = AgyChatApp.instance.getActiveHostId()): Set<String> {
        if (hostId.isBlank()) return emptySet()
        synchronized(hiddenHistoryLock) {
            return loadHiddenHistoryLocked(hostId).toSet()
        }
    }

    fun hideHistoryConversation(hostId: String, conversationId: String) {
        if (hostId.isBlank() || conversationId.isBlank()) return
        synchronized(hiddenHistoryLock) {
            val set = loadHiddenHistoryLocked(hostId)
            set.remove(conversationId)
            set.add(conversationId)
            while (set.size > 1000) {
                val first = set.firstOrNull() ?: break
                set.remove(first)
            }
            saveHiddenHistoryLocked(hostId, set)
        }
    }

    fun unhideHistoryConversation(hostId: String, conversationId: String) {
        if (hostId.isBlank() || conversationId.isBlank()) return
        synchronized(hiddenHistoryLock) {
            val set = loadHiddenHistoryLocked(hostId)
            if (set.remove(conversationId)) {
                saveHiddenHistoryLocked(hostId, set)
            }
        }
    }

    fun clearHiddenHistory(hostId: String) {
        if (hostId.isBlank()) return
        synchronized(hiddenHistoryLock) {
            hiddenHistoryByHost[hostId] = LinkedHashSet()
            draftPrefs.edit().remove("hidden_history::$hostId").apply()
        }
    }

    private fun loadHiddenHistoryLocked(hostId: String): LinkedHashSet<String> {
        hiddenHistoryByHost[hostId]?.let { return it }
        val loaded = LinkedHashSet<String>()
        val raw = draftPrefs.getString("hidden_history::$hostId", "").orEmpty()
        if (raw.isNotBlank()) {
            runCatching {
                val arr = JSONArray(raw)
                for (i in 0 until arr.length()) {
                    val id = arr.optString(i, "").trim()
                    if (id.isNotEmpty()) loaded.add(id)
                }
            }
        }
        hiddenHistoryByHost[hostId] = loaded
        return loaded
    }

    private fun saveHiddenHistoryLocked(hostId: String, set: LinkedHashSet<String>) {
        if (set.isEmpty()) {
            draftPrefs.edit().remove("hidden_history::$hostId").apply()
            return
        }
        val arr = JSONArray()
        for (id in set) arr.put(id)
        draftPrefs.edit().putString("hidden_history::$hostId", arr.toString()).apply()
    }

    private val astudioUiLock = Any()
    private val astudioPromotedByHost = HashMap<String, LinkedHashSet<String>>()

    fun getAStudioPromotedIds(hostId: String = AgyChatApp.instance.getActiveHostId()): Set<String> {
        if (hostId.isBlank()) return emptySet()
        synchronized(astudioUiLock) {
            return loadAStudioPromotedLocked(hostId).toSet()
        }
    }

    fun promoteAStudioConversation(hostId: String, conversationId: String) {
        val cid = conversationId.trim()
        if (hostId.isBlank() || cid.isEmpty()) return
        synchronized(astudioUiLock) {
            val set = loadAStudioPromotedLocked(hostId)
            set.remove(cid)
            set.add(cid)
            while (set.size > 200) {
                val first = set.firstOrNull() ?: break
                set.remove(first)
            }
            saveAStudioPromotedLocked(hostId, set)
        }
    }

    fun demoteAStudioConversation(hostId: String, conversationId: String) {
        val cid = conversationId.trim()
        if (hostId.isBlank() || cid.isEmpty()) return
        synchronized(astudioUiLock) {
            val set = loadAStudioPromotedLocked(hostId)
            if (set.remove(cid)) {
                saveAStudioPromotedLocked(hostId, set)
            }
        }
    }

    fun isAStudioFolderOpen(hostId: String = AgyChatApp.instance.getActiveHostId()): Boolean {
        if (hostId.isBlank()) return false
        return draftPrefs.getBoolean("astudio_folder_open::$hostId", false)
    }

    fun setAStudioFolderOpen(hostId: String, open: Boolean) {
        if (hostId.isBlank()) return
        draftPrefs.edit().putBoolean("astudio_folder_open::$hostId", open).apply()
    }

    private fun loadAStudioPromotedLocked(hostId: String): LinkedHashSet<String> {
        astudioPromotedByHost[hostId]?.let { return it }
        val loaded = LinkedHashSet<String>()
        val raw = draftPrefs.getString("astudio_promoted::$hostId", "").orEmpty()
        if (raw.isNotBlank()) {
            runCatching {
                val arr = JSONArray(raw)
                for (i in 0 until arr.length()) {
                    val id = arr.optString(i, "").trim()
                    if (id.isNotEmpty()) loaded.add(id)
                }
            }
        }
        astudioPromotedByHost[hostId] = loaded
        return loaded
    }

    private fun saveAStudioPromotedLocked(hostId: String, set: LinkedHashSet<String>) {
        if (set.isEmpty()) {
            draftPrefs.edit().remove("astudio_promoted::$hostId").apply()
            return
        }
        val arr = JSONArray()
        for (id in set) arr.put(id)
        draftPrefs.edit().putString("astudio_promoted::$hostId", arr.toString()).apply()
    }

    fun getCachedConversations(hostId: String = AgyChatApp.instance.getActiveHostId()): ConversationsPayload? {
        if (hostId.isBlank()) return null
        return cachedConversationsByHost[hostId]
    }

    fun getCachedConversationsUpdatedAtElapsedMs(
        hostId: String = AgyChatApp.instance.getActiveHostId()
    ): Long {
        if (hostId.isBlank()) return 0L
        return cachedConversationsUpdatedAtByHost[hostId] ?: 0L
    }

    fun hasFreshCachedConversations(
        hostId: String = AgyChatApp.instance.getActiveHostId(),
        maxAgeMs: Long = 15_000L
    ): Boolean {
        if (hostId.isBlank()) return false
        val payload = cachedConversationsByHost[hostId] ?: return false
        if (payload.tabs.isEmpty() && payload.conversations.isEmpty()) return false
        val updatedAt = cachedConversationsUpdatedAtByHost[hostId] ?: return false
        if (updatedAt <= 0L) return false
        val ageMs = SystemClock.elapsedRealtime() - updatedAt
        return ageMs in 0L until maxAgeMs
    }

    fun getCachedActiveRoundtables(
        hostId: String = AgyChatApp.instance.getActiveHostId()
    ): List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview> {
        if (hostId.isBlank()) return emptyList()
        return cachedActiveRoundtablesByHost[hostId]
            ?: cachedConversationsByHost[hostId]?.activeRoundtables
            ?: emptyList()
    }

    /**
     * Stores the host's active/recent roundtable overviews with strict HostTag/epoch isolation
     * so stale callbacks from a previous host can never overwrite the active host's banner.
     */
    fun putCachedActiveRoundtables(
        hostId: String,
        overviews: List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview>,
        expectedEpoch: Long? = null
    ): Boolean {
        if (hostId.isBlank()) return false
        if (expectedEpoch != null) {
            val app = AgyChatApp.instance
            if (app.getActiveHostId() != hostId || app.currentHostEpoch() != expectedEpoch) {
                return false
            }
        }
        cachedActiveRoundtablesByHost[hostId] = overviews
        val cached = cachedConversationsByHost[hostId]
        if (cached != null) {
            cachedConversationsByHost[hostId] = cached.copy(activeRoundtables = overviews)
        }
        return true
    }

    fun clearActiveRoundtablesCache(hostId: String) {
        if (hostId.isBlank()) return
        cachedActiveRoundtablesByHost.remove(hostId)
    }

    fun getSeenRoundtableSummaryMap(
        hostId: String = AgyChatApp.instance.getActiveHostId()
    ): Map<String, Long> {
        if (hostId.isBlank()) return emptyMap()
        synchronized(roundtableUiStateLock) {
            return loadRoundtableLongMapLocked(seenRoundtableSummaryByHost, "rt_seen_summary::$hostId", hostId).toMap()
        }
    }

    fun markRoundtableSummarySeen(
        hostId: String,
        roundtableId: String,
        updatedAtMs: Long = System.currentTimeMillis()
    ) {
        val rtId = roundtableId.trim()
        if (hostId.isBlank() || rtId.isEmpty()) return
        synchronized(roundtableUiStateLock) {
            val map = loadRoundtableLongMapLocked(seenRoundtableSummaryByHost, "rt_seen_summary::$hostId", hostId)
            val effective = maxOf(updatedAtMs.coerceAtLeast(1L), map[rtId] ?: 0L)
            map.remove(rtId)
            map[rtId] = effective
            trimRoundtableLongMap(map)
            saveRoundtableLongMapLocked("rt_seen_summary::$hostId", map)
        }
    }

    fun getDismissedDoneRoundtableMap(
        hostId: String = AgyChatApp.instance.getActiveHostId()
    ): Map<String, Long> {
        if (hostId.isBlank()) return emptyMap()
        synchronized(roundtableUiStateLock) {
            return loadRoundtableLongMapLocked(dismissedDoneRoundtableByHost, "rt_dismissed_done::$hostId", hostId).toMap()
        }
    }

    fun dismissDoneRoundtableBanner(
        hostId: String,
        roundtableId: String,
        updatedAtMs: Long = System.currentTimeMillis()
    ) {
        val rtId = roundtableId.trim()
        if (hostId.isBlank() || rtId.isEmpty()) return
        synchronized(roundtableUiStateLock) {
            val map = loadRoundtableLongMapLocked(dismissedDoneRoundtableByHost, "rt_dismissed_done::$hostId", hostId)
            val effective = maxOf(updatedAtMs.coerceAtLeast(1L), map[rtId] ?: 0L)
            map.remove(rtId)
            map[rtId] = effective
            trimRoundtableLongMap(map)
            saveRoundtableLongMapLocked("rt_dismissed_done::$hostId", map)
        }
    }

    private fun loadRoundtableLongMapLocked(
        cache: HashMap<String, LinkedHashMap<String, Long>>,
        prefKey: String,
        hostId: String
    ): LinkedHashMap<String, Long> {
        cache[hostId]?.let { return it }
        val loaded = LinkedHashMap<String, Long>()
        val raw = draftPrefs.getString(prefKey, "").orEmpty()
        if (raw.isNotBlank()) {
            runCatching {
                val obj = JSONObject(raw)
                val keys = obj.keys()
                while (keys.hasNext()) {
                    val k = keys.next().trim()
                    val v = obj.optLong(k, 0L)
                    if (k.isNotEmpty() && v > 0L) loaded[k] = v
                }
            }
        }
        cache[hostId] = loaded
        return loaded
    }

    private fun trimRoundtableLongMap(map: LinkedHashMap<String, Long>, maxEntries: Int = 200) {
        while (map.size > maxEntries) {
            val first = map.keys.firstOrNull() ?: break
            map.remove(first)
        }
    }

    private fun saveRoundtableLongMapLocked(prefKey: String, map: LinkedHashMap<String, Long>) {
        if (map.isEmpty()) {
            draftPrefs.edit().remove(prefKey).apply()
            return
        }
        val obj = JSONObject()
        for ((k, v) in map) {
            obj.put(k, v)
        }
        draftPrefs.edit().putString(prefKey, obj.toString()).apply()
    }

    fun putCachedConversations(hostId: String, payload: ConversationsPayload) {
        if (hostId.isBlank()) return
        cachedConversationsByHost[hostId] = payload
        cachedConversationsUpdatedAtByHost[hostId] = SystemClock.elapsedRealtime()
        cachedActiveRoundtablesByHost[hostId] = payload.activeRoundtables
        val tabByConvId = HashMap<String, AgyTabSummary>(payload.tabs.size)
        val tabByPid = HashMap<Long, AgyTabSummary>(payload.tabs.size)
        for (t in payload.tabs) {
            if (t.conversationId.isNotBlank()) tabByConvId[t.conversationId] = t
            if (t.wtPid > 0L) tabByPid[t.wtPid] = t
        }
        val convById = HashMap<String, AgyConversationSummary>(payload.conversations.size)
        for (c in payload.conversations) {
            if (c.conversationId.isNotBlank()) convById[c.conversationId] = c
        }
        val toNotify = mutableListOf<WarmSession>()
        synchronized(sessionsLock) {
            for (s in sessions.values) {
                if (s.hostId != hostId) continue
                val cid = s.conversationId.trim()
                val pid = s.boundPid
                var matched = false
                var latestRole: SessionRoleSummary? = null
                var latestAlias = ""
                var hasLatestTeam = false
                var latestTeam: SessionTeamInfo? = null
                var hasLatestRtState = false
                var latestRtState = TabRoundtableState()
                val matchedTab = (if (cid.isNotEmpty()) tabByConvId[cid] else null)
                    ?: (if (pid > 0L) tabByPid[pid] else null)
                if (matchedTab != null) {
                    matched = true
                    latestRole = matchedTab.role
                    latestAlias = matchedTab.alias
                    hasLatestTeam = true
                    latestTeam = matchedTab.team
                    hasLatestRtState = true
                    latestRtState = matchedTab.roundtableState()
                } else if (cid.isNotEmpty()) {
                    val matchedConv = convById[cid]
                    if (matchedConv != null) {
                        matched = true
                        latestRole = matchedConv.role
                        latestAlias = matchedConv.alias
                    }
                }
                if (matched) {
                    val roleChanged = s.role != latestRole || !s.roleSynced
                    val aliasChanged = s.alias != latestAlias || !s.aliasSynced
                    val teamChanged = hasLatestTeam && (s.team != latestTeam || !s.teamSynced)
                    val rtChanged = hasLatestRtState && (applyRoundtableStateToSession(s, latestRtState) || !s.roundtableStateSynced)
                    s.role = latestRole
                    s.roleSynced = true
                    s.alias = latestAlias
                    s.aliasSynced = true
                    if (hasLatestTeam) {
                        s.team = latestTeam
                        s.teamSynced = true
                    }
                    if (hasLatestRtState) {
                        s.roundtableStateSynced = true
                    }
                    if ((roleChanged || aliasChanged || teamChanged || rtChanged) && s.listener != null) {
                        toNotify.add(s)
                    }
                }
            }
        }
        if (toNotify.isNotEmpty()) {
            mainHandler.post {
                for (s in toNotify) {
                    s.listener?.onSessionUpdated(s, isIncremental = true)
                }
            }
        }
    }

    private fun applyRoundtableStateToSession(session: WarmSession, state: TabRoundtableState): Boolean {
        val effIn = state.inRoundtable && state.activeRoundtableId.isNotBlank()
        val effId = if (effIn) state.activeRoundtableId else ""
        val effCount = if (effIn) state.activeRoundtableCount else 0
        val effTopic = if (effIn) state.roundtableTopic else ""
        val effRound = if (effIn) state.roundtableRound else 0
        val effMax = if (effIn) state.roundtableMaxRounds else 0
        val effPhase = if (effIn) state.roundtablePhase else ""
        val effSeatState = if (effIn) state.roundtableSeatState else ""
        val changed = session.inRoundtable != effIn ||
            session.activeRoundtableId != effId ||
            session.activeRoundtableCount != effCount ||
            session.roundtableTopic != effTopic ||
            session.roundtableRound != effRound ||
            session.roundtableMaxRounds != effMax ||
            session.roundtablePhase != effPhase ||
            session.roundtableSeatState != effSeatState
        session.inRoundtable = effIn
        session.activeRoundtableId = effId
        session.activeRoundtableCount = effCount
        session.roundtableTopic = effTopic
        session.roundtableRound = effRound
        session.roundtableMaxRounds = effMax
        session.roundtablePhase = effPhase
        session.roundtableSeatState = effSeatState
        return changed
    }

    /**
     * Synchronizes a live WS `roundtable_updated` event into the host's cached active_roundtables,
     * cachedConversations tabs, and active WarmSessions (including clearing `inRoundtable` immediately
     * when the roundtable reaches DONE / STOPPED / TIMED_OUT so no stale pill remains).
     */
    fun syncRoundtableUpdateAcrossCaches(
        hostId: String,
        event: io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableUpdateEvent
    ) {
        if (hostId.isBlank() || event.roundtableId.isBlank()) return
        val statusUp = event.status.trim().uppercase(java.util.Locale.ROOT)
        val isTerminal = statusUp == "DONE" || statusUp == "STOPPED" || statusUp == "TIMED_OUT"

        // 1. Update host-scoped activeRoundtables list
        val currentList = getCachedActiveRoundtables(hostId).toMutableList()
        val existIdx = currentList.indexOfFirst { it.roundtableId == event.roundtableId }
        val existing = if (existIdx >= 0) currentList[existIdx] else null
        val seats = event.seats
        val speakingAlias = when {
            isTerminal -> ""
            event.hasActiveSpeakerSeatId && event.activeSpeakerSeatId.isBlank() -> ""
            seats != null -> {
                val sp = seats.firstOrNull {
                    (event.activeSpeakerSeatId.isNotBlank() && it.seatId == event.activeSpeakerSeatId) ||
                        it.state.equals("speaking", ignoreCase = true)
                }
                sp?.alias?.trim()?.ifEmpty { sp.roleBadge.trim().ifEmpty { sp.shortCode.trim() } }.orEmpty()
            }
            else -> existing?.speakingAlias.orEmpty()
        }
        val queuedCount = when {
            isTerminal -> 0
            event.hasSpeakQueue -> event.speakQueue.size
            seats != null -> seats.count { it.state.equals("queued_to_speak", ignoreCase = true) }
            else -> existing?.queuedCount ?: 0
        }
        val thinkingCount = when {
            isTerminal -> 0
            seats != null -> seats.count {
                val st = io.qzz.ifly.agychat.RoundtableV2Logic.normalizeSeatState(it.state)
                st == io.qzz.ifly.agychat.RoundtableV2Logic.SEAT_THINKING ||
                    st == io.qzz.ifly.agychat.RoundtableV2Logic.SEAT_PENDING ||
                    st == io.qzz.ifly.agychat.RoundtableV2Logic.SEAT_QUEUED
            }
            else -> existing?.thinkingCount ?: 0
        }
        val (agreedCount, disputedCount) = io.qzz.ifly.agychat.Wave3AndroidLogic.resolveOverviewConclusionCounts(
            summaryCard = event.summaryCard,
            existingAgreedCount = existing?.agreedCount ?: 0,
            existingDisputedCount = existing?.disputedCount ?: 0
        )

        val updatedOverview = io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableOverview(
            roundtableId = event.roundtableId,
            topic = event.topic.ifBlank { existing?.topic.orEmpty() },
            status = statusUp.ifBlank { existing?.status ?: "RUNNING" },
            currentRound = if (event.currentRound > 0) event.currentRound else (existing?.currentRound ?: 1),
            maxRounds = if (event.maxRounds > 0) event.maxRounds else (existing?.maxRounds ?: io.qzz.ifly.agychat.Wave3AndroidLogic.ROUNDTABLE_DEFAULT_ROUNDS),
            roundPhase = event.roundPhase.ifBlank { existing?.roundPhase.orEmpty() },
            speakingAlias = speakingAlias,
            queuedCount = queuedCount,
            thinkingCount = thinkingCount,
            seatCount = seats?.size ?: (existing?.seatCount ?: 0),
            agreedCount = agreedCount,
            disputedCount = disputedCount,
            updatedAtMs = if (event.updatedAtMs > 0L) event.updatedAtMs else maxOf(existing?.updatedAtMs ?: 0L, System.currentTimeMillis())
        )
        if (existIdx >= 0) {
            if (statusUp == "STOPPED" || statusUp == "TIMED_OUT") {
                currentList.removeAt(existIdx)
            } else {
                currentList[existIdx] = updatedOverview
            }
        } else if (statusUp == "RUNNING" || statusUp == "CONVERGING" || statusUp == "DONE") {
            currentList.add(0, updatedOverview)
        }
        cachedActiveRoundtablesByHost[hostId] = currentList

        // 2. Sync cachedConversations tabs & active WarmSessions
        val seatByConvId = HashMap<String, io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableSeat>()
        val seatByPid = HashMap<Long, io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableSeat>()
        if (seats != null) {
            for (seat in seats) {
                if (seat.conversationId.isNotBlank()) seatByConvId[seat.conversationId] = seat
                if (seat.wtPid > 0L) seatByPid[seat.wtPid] = seat
            }
        }
        val cached = cachedConversationsByHost[hostId]
        if (cached != null) {
            var tabsChanged = false
            val updatedTabs = cached.tabs.map { t ->
                val matchedSeat = (if (t.conversationId.isNotBlank()) seatByConvId[t.conversationId] else null)
                    ?: (if (t.wtPid > 0L) seatByPid[t.wtPid] else null)
                val sameRt = t.activeRoundtableId == event.roundtableId
                when {
                    isTerminal && sameRt && t.inRoundtable -> {
                        tabsChanged = true
                        t.copy(
                            inRoundtable = false,
                            activeRoundtableId = "",
                            activeRoundtableCount = 0,
                            roundtableTopic = "",
                            roundtableRound = 0,
                            roundtableMaxRounds = 0,
                            roundtablePhase = "",
                            roundtableSeatState = ""
                        )
                    }
                    !isTerminal && matchedSeat != null -> {
                        val nextState = TabRoundtableState(
                            inRoundtable = true,
                            activeRoundtableId = event.roundtableId,
                            activeRoundtableCount = maxOf(t.activeRoundtableCount, 1),
                            roundtableTopic = updatedOverview.topic.ifBlank { t.roundtableTopic },
                            roundtableRound = updatedOverview.currentRound,
                            roundtableMaxRounds = updatedOverview.maxRounds,
                            roundtablePhase = updatedOverview.roundPhase,
                            roundtableSeatState = matchedSeat.state
                        )
                        if (t.roundtableState() != nextState) {
                            tabsChanged = true
                            t.copy(
                                inRoundtable = nextState.inRoundtable,
                                activeRoundtableId = nextState.activeRoundtableId,
                                activeRoundtableCount = nextState.activeRoundtableCount,
                                roundtableTopic = nextState.roundtableTopic,
                                roundtableRound = nextState.roundtableRound,
                                roundtableMaxRounds = nextState.roundtableMaxRounds,
                                roundtablePhase = nextState.roundtablePhase,
                                roundtableSeatState = nextState.roundtableSeatState
                            )
                        } else t
                    }
                    else -> t
                }
            }
            cachedConversationsByHost[hostId] = cached.copy(
                tabs = if (tabsChanged) updatedTabs else cached.tabs,
                activeRoundtables = currentList
            )
        }

        val toNotify = mutableListOf<WarmSession>()
        synchronized(sessionsLock) {
            for (s in sessions.values) {
                if (s.hostId != hostId) continue
                val matchedSeat = (if (s.conversationId.isNotBlank()) seatByConvId[s.conversationId] else null)
                    ?: (if (s.boundPid > 0L) seatByPid[s.boundPid] else null)
                val sameRt = s.activeRoundtableId == event.roundtableId
                val changed = when {
                    isTerminal && sameRt && s.inRoundtable -> {
                        s.roundtableStateSynced = true
                        applyRoundtableStateToSession(s, TabRoundtableState(inRoundtable = false))
                    }
                    !isTerminal && matchedSeat != null -> {
                        s.roundtableStateSynced = true
                        applyRoundtableStateToSession(
                            s,
                            TabRoundtableState(
                                inRoundtable = true,
                                activeRoundtableId = event.roundtableId,
                                activeRoundtableCount = maxOf(s.activeRoundtableCount, 1),
                                roundtableTopic = updatedOverview.topic.ifBlank { s.roundtableTopic },
                                roundtableRound = updatedOverview.currentRound,
                                roundtableMaxRounds = updatedOverview.maxRounds,
                                roundtablePhase = updatedOverview.roundPhase,
                                roundtableSeatState = matchedSeat.state
                            )
                        )
                    }
                    else -> false
                }
                if (changed && s.listener != null) {
                    toNotify.add(s)
                }
            }
        }
        if (toNotify.isNotEmpty()) {
            mainHandler.post {
                for (s in toNotify) {
                    s.listener?.onSessionUpdated(s, isIncremental = true)
                }
            }
        }
    }

    /**
     * Synchronizes a live 5-state update (from Chat WS or dismiss) into the host's cached
     * ConversationsPayload and any matching WarmSession so returning to Home shows instant state.
     */
    fun syncSessionStateAcrossCaches(
        hostId: String,
        conversationId: String,
        wtPid: Long,
        runState: String,
        stateReason: String,
        stateSeq: Long,
        reviewKind: String = "",
        reviewTargetSeq: Int = 0
    ) {
        if (hostId.isBlank()) return
        val cid = conversationId.trim()
        val normReview = AgyJsonParser.normalizeReviewMeta(runState, reviewKind, reviewTargetSeq)
        val effReviewKind = normReview.reviewKind
        val effReviewTargetSeq = normReview.reviewTargetSeq
        val cached = cachedConversationsByHost[hostId]
        if (cached != null) {
            var changed = false
            val updatedTabs = cached.tabs.map { t ->
                val match = (cid.isNotEmpty() && t.conversationId == cid) || (wtPid > 0L && t.wtPid == wtPid)
                if (match && (
                        t.runState != runState ||
                            t.stateReason != stateReason ||
                            (stateSeq > 0L && t.stateSeq != stateSeq) ||
                            t.reviewKind != effReviewKind ||
                            t.reviewTargetSeq != effReviewTargetSeq
                        )
                ) {
                    changed = true
                    t.copy(
                        runState = runState,
                        stateReason = stateReason,
                        stateSeq = if (stateSeq > 0L) stateSeq else t.stateSeq,
                        reviewKind = effReviewKind,
                        reviewTargetSeq = effReviewTargetSeq
                    )
                } else {
                    t
                }
            }
            val updatedConvs = cached.conversations.map { c ->
                val match = (cid.isNotEmpty() && c.conversationId == cid) || (wtPid > 0L && c.boundPid == wtPid)
                if (match && (
                        c.runState != runState ||
                            c.stateReason != stateReason ||
                            (stateSeq > 0L && c.stateSeq != stateSeq) ||
                            c.reviewKind != effReviewKind ||
                            c.reviewTargetSeq != effReviewTargetSeq
                        )
                ) {
                    changed = true
                    c.copy(
                        runState = runState,
                        stateReason = stateReason,
                        stateSeq = if (stateSeq > 0L) stateSeq else c.stateSeq,
                        reviewKind = effReviewKind,
                        reviewTargetSeq = effReviewTargetSeq
                    )
                } else {
                    c
                }
            }
            if (changed) {
                cachedConversationsByHost[hostId] = cached.copy(tabs = updatedTabs, conversations = updatedConvs)
            }
        }
        synchronized(sessionsLock) {
            val target = (if (cid.isNotEmpty()) sessions["$hostId::conv:$cid"] else null)
                ?: (if (wtPid > 0L) sessions["$hostId::pid:$wtPid"] else null)
            if (target != null) {
                target.runState = runState
                if (runState == SessionStateHelper.STATE_IDLE || runState == SessionStateHelper.STATE_NEEDS_REVIEW || runState == SessionStateHelper.STATE_ERROR) {
                    target.mainRunState = runState
                }
                target.stateReason = stateReason
                if (stateSeq > 0L) target.stateSeq = stateSeq
                target.reviewKind = effReviewKind
                target.reviewTargetSeq = effReviewTargetSeq
            }
        }
    }

    /**
     * Synchronizes a live Session Role update (from WS frame or Role Sheet save/clear) into the
     * host's cached ConversationsPayload and any matching WarmSession, strictly isolated by hostId.
     */
    fun syncSessionRoleAcrossCaches(
        hostId: String,
        conversationId: String,
        wtPid: Long,
        role: SessionRoleSummary?,
        notifyListener: Boolean = true
    ) {
        if (hostId.isBlank()) return
        val cid = conversationId.trim()
        if (cid.isEmpty() && wtPid <= 0L) return
        val cached = cachedConversationsByHost[hostId]
        if (cached != null) {
            var tabsChanged = false
            val updatedTabs = cached.tabs.map { t ->
                val match = (cid.isNotEmpty() && t.conversationId == cid) || (wtPid > 0L && t.wtPid == wtPid)
                if (match && t.role != role) {
                    tabsChanged = true
                    t.copy(role = role)
                } else {
                    t
                }
            }
            var convsChanged = false
            val updatedConvs = cached.conversations.map { c ->
                val match = cid.isNotEmpty() && c.conversationId == cid
                if (match && c.role != role) {
                    convsChanged = true
                    c.copy(role = role)
                } else {
                    c
                }
            }
            if (tabsChanged || convsChanged) {
                cachedConversationsByHost[hostId] = cached.copy(
                    tabs = if (tabsChanged) updatedTabs else cached.tabs,
                    conversations = if (convsChanged) updatedConvs else cached.conversations
                )
            }
        }
        val toNotify = mutableListOf<WarmSession>()
        synchronized(sessionsLock) {
            for (s in sessions.values) {
                if (s.hostId != hostId) continue
                val match = (cid.isNotEmpty() && s.conversationId == cid) || (wtPid > 0L && s.boundPid == wtPid)
                if (!match) continue
                val changed = s.role != role || !s.roleSynced
                s.role = role
                s.roleSynced = true
                if (notifyListener && changed) {
                    toNotify.add(s)
                }
            }
        }
        if (toNotify.isNotEmpty()) {
            mainHandler.post {
                for (s in toNotify) {
                    s.listener?.onSessionUpdated(s, isIncremental = true)
                }
            }
        }
    }

    /**
     * Synchronizes a live Session Alias update (from WS frame or Alias Sheet save/clear/transfer)
     * into the host's cached ConversationsPayload and matching WarmSessions, strictly isolated by hostId.
     * When [clearOwnerConvId] or [clearOwnerPid] is provided (after a 409 force-transfer), the previous
     * owner's cached alias is cleared in the same pass to prevent stale duplicates.
     */
    fun syncSessionAliasAcrossCaches(
        hostId: String,
        conversationId: String,
        wtPid: Long,
        alias: String,
        clearOwnerConvId: String = "",
        clearOwnerPid: Long = 0L,
        notifyListener: Boolean = true
    ) {
        if (hostId.isBlank()) return
        val cid = conversationId.trim()
        val cleanAlias = alias.trim()
        val ownerCid = clearOwnerConvId.trim()
        if (cid.isEmpty() && wtPid <= 0L && ownerCid.isEmpty() && clearOwnerPid <= 0L) return

        fun isTarget(itemCid: String, itemPid: Long): Boolean {
            return (cid.isNotEmpty() && itemCid == cid) || (wtPid > 0L && itemPid == wtPid)
        }
        fun isClearedOwner(itemCid: String, itemPid: Long, existingAlias: String): Boolean {
            if (isTarget(itemCid, itemPid)) return false
            val matchesExplicit = (ownerCid.isNotEmpty() && itemCid == ownerCid) ||
                (clearOwnerPid > 0L && itemPid == clearOwnerPid)
            val matchesSameAlias = cleanAlias.isNotEmpty() &&
                existingAlias.trim().equals(cleanAlias, ignoreCase = true)
            return matchesExplicit || matchesSameAlias
        }

        val cached = cachedConversationsByHost[hostId]
        if (cached != null) {
            var tabsChanged = false
            val updatedTabs = cached.tabs.map { t ->
                when {
                    isTarget(t.conversationId, t.wtPid) && t.alias != cleanAlias -> {
                        tabsChanged = true
                        t.copy(alias = cleanAlias)
                    }
                    isClearedOwner(t.conversationId, t.wtPid, t.alias) && t.alias.isNotEmpty() -> {
                        tabsChanged = true
                        t.copy(alias = "")
                    }
                    else -> t
                }
            }
            var convsChanged = false
            val updatedConvs = cached.conversations.map { c ->
                val isSelfConv = cid.isNotEmpty() && c.conversationId == cid
                val isOldOwnerConv = !isSelfConv && (
                    (ownerCid.isNotEmpty() && c.conversationId == ownerCid) ||
                        (cleanAlias.isNotEmpty() && c.alias.trim().equals(cleanAlias, ignoreCase = true))
                    )
                when {
                    isSelfConv && c.alias != cleanAlias -> {
                        convsChanged = true
                        c.copy(alias = cleanAlias)
                    }
                    isOldOwnerConv && c.alias.isNotEmpty() -> {
                        convsChanged = true
                        c.copy(alias = "")
                    }
                    else -> c
                }
            }
            if (tabsChanged || convsChanged) {
                cachedConversationsByHost[hostId] = cached.copy(
                    tabs = if (tabsChanged) updatedTabs else cached.tabs,
                    conversations = if (convsChanged) updatedConvs else cached.conversations
                )
            }
        }
        val toNotify = mutableListOf<WarmSession>()
        synchronized(sessionsLock) {
            for (s in sessions.values) {
                if (s.hostId != hostId) continue
                when {
                    isTarget(s.conversationId, s.boundPid) -> {
                        val changed = s.alias != cleanAlias || !s.aliasSynced
                        s.alias = cleanAlias
                        s.aliasSynced = true
                        if (notifyListener && changed) {
                            toNotify.add(s)
                        }
                    }
                    isClearedOwner(s.conversationId, s.boundPid, s.alias) -> {
                        val changed = s.alias.isNotEmpty() || !s.aliasSynced
                        s.alias = ""
                        s.aliasSynced = true
                        if (notifyListener && changed) {
                            toNotify.add(s)
                        }
                    }
                }
            }
        }
        if (toNotify.isNotEmpty()) {
            mainHandler.post {
                for (s in toNotify) {
                    s.listener?.onSessionUpdated(s, isIncremental = true)
                }
            }
        }
    }

    /**
     * Synchronizes a custom/auto/reset conversation title into the host's cached ConversationsPayload
     * and matching WarmSessions so Home and Chat reflect title changes immediately.
     */
    fun syncSessionTitleAcrossCaches(
        hostId: String,
        conversationId: String,
        wtPid: Long,
        title: String,
        notifyListener: Boolean = true
    ) {
        if (hostId.isBlank()) return
        val cid = conversationId.trim()
        val cleanTitle = title.trim()
        if (cid.isEmpty() && wtPid <= 0L) return
        val cached = cachedConversationsByHost[hostId]
        if (cached != null) {
            var tabsChanged = false
            val updatedTabs = cached.tabs.map { t ->
                val match = (cid.isNotEmpty() && t.conversationId == cid) || (wtPid > 0L && t.wtPid == wtPid)
                if (match && t.title != cleanTitle) {
                    tabsChanged = true
                    t.copy(title = cleanTitle)
                } else {
                    t
                }
            }
            var convsChanged = false
            val updatedConvs = cached.conversations.map { c ->
                if (cid.isNotEmpty() && c.conversationId == cid && c.title != cleanTitle) {
                    convsChanged = true
                    c.copy(title = cleanTitle)
                } else {
                    c
                }
            }
            if (tabsChanged || convsChanged) {
                cachedConversationsByHost[hostId] = cached.copy(
                    tabs = if (tabsChanged) updatedTabs else cached.tabs,
                    conversations = if (convsChanged) updatedConvs else cached.conversations
                )
            }
        }
        val toNotify = mutableListOf<WarmSession>()
        synchronized(sessionsLock) {
            for (s in sessions.values) {
                if (s.hostId != hostId) continue
                val match = (cid.isNotEmpty() && s.conversationId == cid) || (wtPid > 0L && s.boundPid == wtPid)
                if (!match) continue
                val changed = s.title != cleanTitle
                s.title = cleanTitle
                if (notifyListener && changed) {
                    toNotify.add(s)
                }
            }
        }
        if (toNotify.isNotEmpty()) {
            mainHandler.post {
                for (s in toNotify) {
                    s.listener?.onSessionUpdated(s, isIncremental = true)
                }
            }
        }
    }

    fun clearHostCache(hostId: String) {
        if (hostId.isBlank()) return
        cachedConversationsByHost.remove(hostId)
        cachedConversationsUpdatedAtByHost.remove(hostId)
        cachedActiveRoundtablesByHost.remove(hostId)
        synchronized(roundtableUiStateLock) {
            seenRoundtableSummaryByHost.remove(hostId)
            dismissedDoneRoundtableByHost.remove(hostId)
            draftPrefs.edit()
                .remove("rt_seen_summary::$hostId")
                .remove("rt_dismissed_done::$hostId")
                .apply()
        }
        val toClose = mutableListOf<WarmSession>()
        synchronized(sessionsLock) {
            val it = sessions.entries.iterator()
            while (it.hasNext()) {
                val e = it.next()
                if (e.value.hostId == hostId) {
                    toClose.add(e.value)
                    it.remove()
                }
            }
        }
        toClose.forEach {
            cancelPendingDraftSync(it)
            closeWsInternal(it)
        }
        synchronized(hiddenHistoryLock) {
            hiddenHistoryByHost.remove(hostId)
            draftPrefs.edit().remove("hidden_history::$hostId").apply()
        }
        synchronized(astudioUiLock) {
            astudioPromotedByHost.remove(hostId)
            draftPrefs.edit()
                .remove("astudio_promoted::$hostId")
                .remove("astudio_folder_open::$hostId")
                .apply()
        }
        val ed = draftPrefs.edit()
        val p1 = "$hostId::"
        val p2 = "queue::$hostId::"
        val p3 = "qdel::$hostId::"
        val p4 = "draft_dirty::$hostId::"
        val p5 = "draft_ts::$hostId::"
        val p6 = "draft_imgs::$hostId::"
        draftUnsupportedHostEpochs.remove(hostId)
        for (k in draftPrefs.all.keys) {
            if (k.startsWith(p1) || k.startsWith(p2) || k.startsWith(p3) ||
                k.startsWith(p4) || k.startsWith(p5) || k.startsWith(p6)
            ) {
                ed.remove(k)
            }
        }
        ed.apply()
    }

    private val draftPrefs: SharedPreferences
        get() = AgyChatApp.instance.getSharedPreferences("agy_chat_drafts", Context.MODE_PRIVATE)

    data class PendingReplacement(
        val newConversationId: String,
        val newTitle: String,
        val snapshot: ChatSnapshot
    )

    data class PendingWsSend(
        val clientMsgId: String,
        val optId: String,
        val text: String,
        val steer: Boolean,
        val pid: Long,
        val convId: String,
        val tag: HostTag,
        val onError: ((String) -> Unit)? = null,
        var timeoutRunnable: Runnable? = null,
        var httpFallbackDispatched: Boolean = false,
        var httpFailed: Boolean = false
    )

    class WarmSession(val hostId: String, @Volatile var key: String) {
        var conversationId: String = ""
        var provider: String = ""
        var title: String = ""
        var boundPid: Long = 0L
        var runState: String = "idle"
        var mainRunState: String = "idle"
        var stateReason: String = ""
        var stateSeq: Long = 0L
        var reviewKind: String = ""
        var reviewTargetSeq: Int = 0
        var authoritativeSnapshotSeq: Long = 0L
        var waitingTimers: Int = 0
        var hasPendingAuth: Boolean = false
        val pendingWsSends = ConcurrentHashMap<String, PendingWsSend>()
        var alias: String = ""
        var aliasSynced: Boolean = false
        var role: SessionRoleSummary? = null
        var roleSynced: Boolean = false
        var team: SessionTeamInfo? = null
        var teamSynced: Boolean = false
        var fedExposure: FedExposureSummary? = null
        var fedExposureSynced: Boolean = false
        var activeFedTurn: FedActiveTurnSummary? = null
        var activeFedTurnSynced: Boolean = false
        var inRoundtable: Boolean = false
        var activeRoundtableId: String = ""
        var activeRoundtableCount: Int = 0
        var roundtableTopic: String = ""
        var roundtableRound: Int = 0
        var roundtableMaxRounds: Int = 0
        var roundtablePhase: String = ""
        var roundtableSeatState: String = ""
        var roundtableStateSynced: Boolean = false
        var hasMore: Boolean = false
        var historyWindowMode: String = "" // "" | "tail" | "around_seq"
        var historyAnchorSeq: Int = 0
        var historyHasMoreNewer: Boolean = false
        var baselineStaleAfterHistoryExit: Boolean = false
        var initialized: Boolean = false
        var hydratedFromDiskCache: Boolean = false
        @Volatile
        var diskHydrationInFlight: Boolean = false
        var lastTailPersistAtMs: Long = 0L
        var pendingQuestion: AgyPendingQuestion? = null
        var pendingAuthPrompt: PendingAuthPrompt? = null
        var contextStats: AgyContextStats? = null
        var runningTasksCount: Int = 0
        var runningSubagentsCount: Int = 0
        var activeTimers: List<AgyTimerSummary> = emptyList()
        var activeTimersLoaded: Boolean = false
        var activeTasks: List<AgyTaskSummary> = emptyList()
        var activeTasksLoaded: Boolean = false
        var planSteps: List<AgyPlanStep> = emptyList()
        var planStepsCollapsed: Boolean = false
        var needsStateResync: Boolean = false
        val items = mutableListOf<AgyChatItem>()
        val expandedToolIds = mutableSetOf<String>()
        val expandedThinkingIds = mutableSetOf<String>()
        val expandedRoundtableMsgIds = mutableSetOf<String>()

        var draftText: String = ""
        val draftImageUris = mutableListOf<String>()
        var draftSeq: Long = 0L
        var draftDirty: Boolean = false
        var serverDraftSupported: Boolean = false
        var serverDraftUpdatedAt: Long = 0L
        var pendingRemoteDraftSync: Boolean = false
        var pendingDraftSyncRunnable: Runnable? = null
        @Volatile
        var flushingDraft: Boolean = false
        var pendingQuote: PendingQuote? = null
        val queuedPrompts = mutableListOf<QueuedPrompt>()
        var inProgressPrompt: QueueStatusItem? = null
        var queueExpanded: Boolean = true
        var serverQueueSupported: Boolean = false
        val pendingDeleteQueueIds: MutableSet<String> = ConcurrentHashMap.newKeySet()
        @Volatile
        var flushingUnsyncedQueue: Boolean = false
        @Volatile
        var flushingDeletes: Boolean = false
        val optimisticPrompts = mutableListOf<OptimisticPrompt>()
        val reconciledUserSeqs = HashSet<Int>()
        var optimisticRunning: Boolean = false
        var optimisticReconcileRunnable: Runnable? = null
        var optimisticReconcileRetries: Int = 0
        @Volatile
        var reconcilingOptimistic: Boolean = false
        var dispatchingQueue: Boolean = false

        var savedFirstPos: Int = -1
        var savedTopOffset: Int = 0
        var savedAtBottom: Boolean = true

        var wsPageSize: Int = 25
        var lastConnStatusText: String = ""
        @Volatile
        var handedOffTo: WarmSession? = null
        @Volatile
        var ws: WebSocket? = null
        @Volatile
        var wsConnected: Boolean = false
        @Volatile
        var wsGeneration: Long = 0L
        var retryDelayMs: Long = 2_000L
        var listener: Listener? = null
        var pendingReplacement: PendingReplacement? = null
        var idleCloseRunnable: Runnable? = null
        var reconnectRunnable: Runnable? = null

        interface Listener {
            fun onSessionUpdated(session: WarmSession, isIncremental: Boolean)
            fun onConnectionStatus(text: String)
            fun onConversationReplaced(newConversationId: String, newTitle: String, snap: ChatSnapshot) {}
        }
    }

    private val sessionsLock = Any()
    private val sessions = object : LinkedHashMap<String, WarmSession>(16, 0.75f, true) {
        override fun removeEldestEntry(eldest: MutableMap.MutableEntry<String, WarmSession>?): Boolean {
            if (size > MAX_CACHED_CHATS) {
                eldest?.value?.let { closeWsInternal(it) }
                return true
            }
            return false
        }
    }

    private fun baseSessionKey(conversationId: String, wtPid: Long): String {
        return if (conversationId.isNotBlank()) "conv:$conversationId" else "pid:$wtPid"
    }

    fun sessionKey(hostId: String, conversationId: String, wtPid: Long): String {
        return "$hostId::${baseSessionKey(conversationId, wtPid)}"
    }

    fun getDraftFor(
        conversationId: String,
        wtPid: Long,
        hostId: String = AgyChatApp.instance.getActiveHostId()
    ): String {
        if (hostId.isBlank()) return ""
        val convBase = if (conversationId.isNotBlank()) "conv:$conversationId" else ""
        val pidBase = if (wtPid > 0) "pid:$wtPid" else ""

        if (convBase.isNotEmpty()) {
            val v = draftPrefs.getString("$hostId::$convBase", "").orEmpty()
            if (v.isNotBlank()) return v
        }
        if (pidBase.isNotEmpty()) {
            val v = draftPrefs.getString("$hostId::$pidBase", "").orEmpty()
            if (v.isNotBlank()) return v
        }

        // Legacy fallback ONLY for the single migrated host, promoting to namespaced key & removing old key.
        if (hostId == HostStore.migratedLegacyHostId) {
            if (convBase.isNotEmpty()) {
                val legacy = draftPrefs.getString(convBase, "").orEmpty()
                if (legacy.isNotBlank()) {
                    draftPrefs.edit().putString("$hostId::$convBase", legacy).remove(convBase).apply()
                    return legacy
                }
            }
            if (pidBase.isNotEmpty()) {
                val legacy = draftPrefs.getString(pidBase, "").orEmpty()
                if (legacy.isNotBlank()) {
                    draftPrefs.edit().putString("$hostId::$pidBase", legacy).remove(pidBase).apply()
                    return legacy
                }
            }
        }
        return ""
    }

    private fun draftDirtyKey(primaryKey: String): String = "draft_dirty::$primaryKey"
    private fun draftSyncedAtKey(primaryKey: String): String = "draft_ts::$primaryKey"
    private fun draftImagesKey(primaryKey: String): String = "draft_imgs::$primaryKey"

    internal fun encodeDraftImageUris(uris: Collection<String>, maxCount: Int = DraftImageUriCodec.DEFAULT_MAX_COUNT): String =
        DraftImageUriCodec.encode(uris, maxCount)

    internal fun decodeDraftImageUris(raw: String?, maxCount: Int = DraftImageUriCodec.DEFAULT_MAX_COUNT): List<String> =
        DraftImageUriCodec.decode(raw, maxCount)

    fun getDraftImageUrisFor(
        conversationId: String,
        wtPid: Long,
        hostId: String = AgyChatApp.instance.getActiveHostId()
    ): List<String> {
        if (hostId.isBlank()) return emptyList()
        val convKey = if (conversationId.isNotBlank()) "$hostId::conv:$conversationId" else ""
        val pidKey = if (wtPid > 0L) "$hostId::pid:$wtPid" else ""
        if (convKey.isNotEmpty()) {
            val list = decodeDraftImageUris(draftPrefs.getString(draftImagesKey(convKey), ""))
            if (list.isNotEmpty()) return list
        }
        if (pidKey.isNotEmpty()) {
            val list = decodeDraftImageUris(draftPrefs.getString(draftImagesKey(pidKey), ""))
            if (list.isNotEmpty()) return list
        }
        return emptyList()
    }

    fun saveDraftImages(session: WarmSession, uris: Collection<String>) {
        val normalized = DraftImageUriCodec.normalize(uris)
        synchronized(sessionsLock) {
            session.draftImageUris.clear()
            session.draftImageUris.addAll(normalized)
        }
        val hostId = session.hostId
        val primaryKey = sessionKey(hostId, session.conversationId, session.boundPid)
        val pidPrimaryKey = if (session.boundPid > 0L) "$hostId::pid:${session.boundPid}" else ""
        val encoded = encodeDraftImageUris(normalized)
        val ed = draftPrefs.edit()
        if (encoded.isEmpty()) {
            ed.remove(draftImagesKey(primaryKey))
            if (pidPrimaryKey.isNotEmpty()) {
                ed.remove(draftImagesKey(pidPrimaryKey))
            }
        } else {
            ed.putString(draftImagesKey(primaryKey), encoded)
            if (session.conversationId.isNotBlank() && pidPrimaryKey.isNotEmpty()) {
                ed.remove(draftImagesKey(pidPrimaryKey))
            }
        }
        ed.apply()
    }

    fun allReferencedDraftImageUris(): Set<String> {
        val out = HashSet<String>()
        synchronized(sessionsLock) {
            for (s in sessions.values) {
                out.addAll(s.draftImageUris)
            }
        }
        runCatching {
            for ((k, v) in draftPrefs.all) {
                if (k.startsWith("draft_imgs::") && v is String && v.isNotBlank()) {
                    out.addAll(decodeDraftImageUris(v))
                }
            }
        }
        return out
    }

    private fun loadDraftMetaFor(
        conversationId: String,
        wtPid: Long,
        hostId: String
    ): Pair<Boolean, Long> {
        if (hostId.isBlank()) return false to 0L
        val convKey = if (conversationId.isNotBlank()) "$hostId::conv:$conversationId" else ""
        val pidKey = if (wtPid > 0L) "$hostId::pid:$wtPid" else ""
        if (convKey.isNotEmpty() && (draftPrefs.contains(draftDirtyKey(convKey)) || draftPrefs.contains(draftSyncedAtKey(convKey)))) {
            return draftPrefs.getBoolean(draftDirtyKey(convKey), false) to
                draftPrefs.getLong(draftSyncedAtKey(convKey), 0L)
        }
        if (pidKey.isNotEmpty() && (draftPrefs.contains(draftDirtyKey(pidKey)) || draftPrefs.contains(draftSyncedAtKey(pidKey)))) {
            return draftPrefs.getBoolean(draftDirtyKey(pidKey), false) to
                draftPrefs.getLong(draftSyncedAtKey(pidKey), 0L)
        }
        return false to 0L
    }

    private fun persistDraftLocalOnly(
        session: WarmSession,
        text: String,
        dirty: Boolean = session.draftDirty,
        syncedAt: Long = session.serverDraftUpdatedAt
    ) {
        val hostId = session.hostId
        val convBase = if (session.conversationId.isNotBlank()) "conv:${session.conversationId}" else ""
        val pidBase = if (session.boundPid > 0) "pid:${session.boundPid}" else ""
        val primaryKey = sessionKey(hostId, session.conversationId, session.boundPid)
        val pidPrimaryKey = if (pidBase.isNotEmpty()) "$hostId::$pidBase" else ""
        val ed = draftPrefs.edit()
        if (text.isEmpty()) {
            ed.remove(primaryKey)
            if (pidPrimaryKey.isNotEmpty()) {
                ed.remove(pidPrimaryKey)
                ed.remove(draftDirtyKey(pidPrimaryKey))
                ed.remove(draftSyncedAtKey(pidPrimaryKey))
            }
            if (hostId == HostStore.migratedLegacyHostId) {
                if (convBase.isNotEmpty()) ed.remove(convBase)
                if (pidBase.isNotEmpty()) ed.remove(pidBase)
            }
        } else {
            ed.putString(primaryKey, text)
            if (session.conversationId.isNotBlank() && pidPrimaryKey.isNotEmpty()) {
                ed.remove(pidPrimaryKey)
                ed.remove(draftDirtyKey(pidPrimaryKey))
                ed.remove(draftSyncedAtKey(pidPrimaryKey))
            }
        }
        if (dirty) {
            ed.putBoolean(draftDirtyKey(primaryKey), true)
        } else {
            ed.remove(draftDirtyKey(primaryKey))
        }
        if (syncedAt > 0L) {
            ed.putLong(draftSyncedAtKey(primaryKey), syncedAt)
        } else {
            ed.remove(draftSyncedAtKey(primaryKey))
        }
        ed.apply()
    }

    /**
     * Resolves the draft preview text for the Home list without mutating SharedPreferences
     * or resurrecting a draft the user just cleared locally, while reflecting newer cross-device
     * server edits/clears when serverDraftUpdatedAt > local synced timestamp.
     */
    fun resolveDraftPreviewForHome(
        conversationId: String,
        wtPid: Long,
        serverDraftPreview: String,
        serverDraftUpdatedAt: Long = 0L,
        hostId: String = AgyChatApp.instance.getActiveHostId()
    ): String {
        if (hostId.isBlank()) return serverDraftPreview.trim()
        val cached = synchronized(sessionsLock) {
            val byConv = if (conversationId.isNotBlank()) sessions["$hostId::conv:$conversationId"] else null
            val byPid = if (wtPid > 0L) sessions["$hostId::pid:$wtPid"] else null
            byConv ?: byPid
        }
        if (cached != null) {
            if (cached.draftDirty) return cached.draftText.trim()
            if (serverDraftUpdatedAt > cached.serverDraftUpdatedAt) {
                return serverDraftPreview.trim()
            }
            if (cached.serverDraftUpdatedAt > 0L) return cached.draftText.trim()
        }
        val (persistedDirty, persistedSyncedAt) = loadDraftMetaFor(conversationId, wtPid, hostId)
        val local = getDraftFor(conversationId, wtPid, hostId).trim()
        if (persistedDirty) return local
        if (serverDraftUpdatedAt > persistedSyncedAt) {
            return serverDraftPreview.trim()
        }
        if (persistedSyncedAt > 0L) return local
        return local.ifEmpty { serverDraftPreview.trim() }
    }

    private fun cancelPendingDraftSync(session: WarmSession) {
        session.pendingDraftSyncRunnable?.let { mainHandler.removeCallbacks(it) }
        session.pendingDraftSyncRunnable = null
    }

    private fun isDraftEndpointUnsupported(hostId: String, epoch: Long): Boolean {
        return draftUnsupportedHostEpochs[hostId] == epoch
    }

    private fun scheduleDraftServerSync(session: WarmSession, immediate: Boolean) {
        if (session.conversationId.isBlank() && session.boundPid <= 0L) return
        val app = AgyChatApp.instance
        if (app.getActiveHostId() == session.hostId && isDraftEndpointUnsupported(session.hostId, app.currentHostEpoch())) {
            return
        }
        cancelPendingDraftSync(session)
        if (immediate) {
            // Capture pid/convId/text synchronously on the main thread before any subsequent releaseTabBinding().
            flushDraftToServer(session)
            return
        }
        val r = Runnable {
            session.pendingDraftSyncRunnable = null
            flushDraftToServer(session)
        }
        session.pendingDraftSyncRunnable = r
        mainHandler.postDelayed(r, 450L)
    }

    private fun flushDraftToServer(session: WarmSession) {
        val active = resolveActiveSession(session)
        if (!active.draftDirty) return
        if (active.flushingDraft) return
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != active.hostId) return
        val expectedHostId = active.hostId
        val expectedEpoch = app.currentHostEpoch()
        if (isDraftEndpointUnsupported(expectedHostId, expectedEpoch)) return
        val tag = HostTag(expectedHostId, expectedEpoch)
        val pid = active.boundPid
        val convId = active.conversationId
        if (convId.isBlank() && pid <= 0L) return
        val textToSync = active.draftText
        if (textToSync.toByteArray(Charsets.UTF_8).size > MAX_DRAFT_TEXT_BYTES) {
            // Exceeds server 64 KiB cap: keep locally in SharedPreferences without spin-looping HTTP 400.
            active.draftDirty = false
            persistDraftLocalOnly(active, active.draftText, dirty = false)
            return
        }
        val expectedSeq = active.draftSeq
        active.flushingDraft = true

        draftSyncExecutor.execute {
            var unsupportedServer = false
            var rejectedBadRequest = false
            var syncedUpdatedAt = -1L
            try {
                if (app.getActiveHostId() == expectedHostId && app.currentHostEpoch() == expectedEpoch) {
                    val (_, updatedAt) = app.api.saveServerDraft(
                        wtPid = pid,
                        conversationId = convId,
                        text = textToSync,
                        hostTag = tag
                    )
                    syncedUpdatedAt = updatedAt
                }
            } catch (t: Throwable) {
                val m = t.message.orEmpty()
                if (m.contains("HTTP 404") || m.contains("HTTP 405")) {
                    unsupportedServer = true
                } else if (m.contains("HTTP 400")) {
                    rejectedBadRequest = true
                }
            } finally {
                mainHandler.post {
                    active.flushingDraft = false
                    val target = resolveActiveSession(active)
                    if (unsupportedServer) {
                        draftUnsupportedHostEpochs[expectedHostId] = expectedEpoch
                        target.serverDraftSupported = false
                        if (target === active && target.draftSeq == expectedSeq) {
                            target.draftDirty = false
                            persistDraftLocalOnly(target, target.draftText, dirty = false)
                        }
                        return@post
                    }
                    if (rejectedBadRequest) {
                        if (target === active && target.draftSeq == expectedSeq) {
                            target.draftDirty = false
                            persistDraftLocalOnly(target, target.draftText, dirty = false)
                        }
                        return@post
                    }
                    if (syncedUpdatedAt >= 0L && app.getActiveHostId() == expectedHostId && app.currentHostEpoch() == expectedEpoch) {
                        target.serverDraftSupported = true
                        if (target === active) {
                            if (syncedUpdatedAt > target.serverDraftUpdatedAt) {
                                target.serverDraftUpdatedAt = syncedUpdatedAt
                            }
                            if (target.draftSeq == expectedSeq) {
                                target.draftDirty = false
                                persistDraftLocalOnly(target, target.draftText, dirty = false, syncedAt = target.serverDraftUpdatedAt)
                            } else if (target.draftDirty && target.pendingDraftSyncRunnable == null) {
                                scheduleDraftServerSync(target, immediate = false)
                            }
                        } else if (target.draftDirty && target.pendingDraftSyncRunnable == null) {
                            // Session handed off to a canonical WarmSession mid-flight: flush target with its own seq.
                            scheduleDraftServerSync(target, immediate = true)
                        }
                    }
                }
            }
        }
    }

    fun saveDraft(session: WarmSession, text: String, immediateSync: Boolean = false) {
        val target = resolveActiveSession(session)
        val changed = target.draftText != text
        target.draftText = text
        if (changed) {
            target.draftSeq++
            target.draftDirty = true
            target.pendingRemoteDraftSync = false
            persistDraftLocalOnly(target, text, dirty = true)
            scheduleDraftServerSync(target, immediate = immediateSync)
        } else if (immediateSync && target.draftDirty) {
            persistDraftLocalOnly(target, text, dirty = true)
            scheduleDraftServerSync(target, immediate = true)
        }
    }

    /**
     * Persists unsent voice call draft directly into the target session's local & server draft
     * (appending with newline if existing draft is non-empty, never overwriting user text).
     * Safe to invoke from VoiceSessionService even when screen is locked or ChatActivity is stopped (P0-5).
     */
    fun appendAndSaveVoiceDraft(
        hostId: String,
        hostEpoch: Long,
        conversationId: String,
        wtPid: Long,
        voiceText: String
    ): String? {
        val trimmedVoice = voiceText.trim()
        if (trimmedVoice.isEmpty() || hostId.isBlank()) return null
        if (conversationId.isBlank() && wtPid <= 0L) return null
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != hostId || app.currentHostEpoch() != hostEpoch) {
            return null
        }

        val cached = synchronized(sessionsLock) {
            val byConv = if (conversationId.isNotBlank()) sessions["$hostId::conv:$conversationId"] else null
            val byPid = if (wtPid > 0L) sessions["$hostId::pid:$wtPid"] else null
            val byBoundPid = if (wtPid > 0L) {
                sessions.values.firstOrNull { it.hostId == hostId && it.boundPid == wtPid }
            } else null
            val raw = byConv ?: byPid ?: byBoundPid
            raw?.let { resolveActiveSession(it) }
        }

        fun mergeDraft(existing: String, incoming: String): String {
            val cur = existing.trimEnd()
            if (cur.isEmpty()) return incoming
            if (cur == incoming || cur.endsWith(incoming)) return cur
            return "$cur\n$incoming"
        }

        if (cached != null) {
            val merged = mergeDraft(cached.draftText, trimmedVoice)
            if (Looper.myLooper() == Looper.getMainLooper()) {
                saveDraft(cached, merged, immediateSync = true)
            } else {
                // Persist locally immediately so sudden process death never drops the draft,
                // then sync in-memory WarmSession + server draft on main thread.
                persistDraftLocalOnly(cached, merged, dirty = true)
                mainHandler.post {
                    if (app.getActiveHostId() == hostId && app.currentHostEpoch() == hostEpoch) {
                        saveDraft(cached, merged, immediateSync = true)
                    }
                }
            }
            return merged
        }

        // Session not yet cached in memory (e.g. cold lock-screen hangup): merge directly into SharedPreferences & push to PC.
        val existingLocal = getDraftFor(conversationId, wtPid, hostId)
        val merged = mergeDraft(existingLocal, trimmedVoice)
        val primaryKey = sessionKey(hostId, conversationId, wtPid)
        draftPrefs.edit()
            .putString(primaryKey, merged)
            .putBoolean(draftDirtyKey(primaryKey), true)
            .apply()
        val tag = HostTag(hostId, hostEpoch)
        draftSyncExecutor.execute {
            runCatching {
                if (app.getActiveHostId() == hostId && app.currentHostEpoch() == hostEpoch) {
                    app.api.saveServerDraft(
                        wtPid = wtPid,
                        conversationId = conversationId,
                        text = merged,
                        hostTag = tag
                    )
                }
            }
        }
        return merged
    }

    private fun queueKey(hostId: String, conversationId: String, wtPid: Long): String {
        return "queue::${sessionKey(hostId, conversationId, wtPid)}"
    }

    private fun pendingDeleteKey(hostId: String, conversationId: String, wtPid: Long): String {
        return "qdel::${sessionKey(hostId, conversationId, wtPid)}"
    }

    private fun loadPendingDeletesFor(
        conversationId: String,
        wtPid: Long,
        hostId: String
    ): Set<String> {
        if (hostId.isBlank()) return emptySet()
        val out = LinkedHashSet<String>()
        val keys = buildList {
            if (conversationId.isNotBlank()) add("qdel::$hostId::conv:$conversationId")
            if (wtPid > 0L) add("qdel::$hostId::pid:$wtPid")
        }
        for (k in keys) {
            val raw = draftPrefs.getString(k, null)?.takeIf { it.isNotBlank() } ?: continue
            runCatching {
                val arr = JSONArray(raw)
                for (i in 0 until arr.length()) {
                    val id = arr.optString(i, "").trim()
                    if (id.isNotEmpty()) out.add(id)
                }
            }
        }
        return out
    }

    private fun persistPendingDeletes(session: WarmSession) {
        if (session.hostId.isBlank()) return
        val primaryKey = pendingDeleteKey(session.hostId, session.conversationId, session.boundPid)
        val pidKey = if (session.boundPid > 0L) "qdel::${session.hostId}::pid:${session.boundPid}" else ""
        val ed = draftPrefs.edit()
        val ids = session.pendingDeleteQueueIds.toList()
        if (ids.isEmpty()) {
            ed.remove(primaryKey)
            if (pidKey.isNotEmpty()) ed.remove(pidKey)
        } else {
            val arr = JSONArray()
            ids.take(100).forEach { arr.put(it) }
            ed.putString(primaryKey, arr.toString())
            if (session.conversationId.isNotBlank() && pidKey.isNotEmpty() && pidKey != primaryKey) {
                ed.remove(pidKey)
            }
        }
        ed.apply()
    }

    private fun loadQueuedFor(
        conversationId: String,
        wtPid: Long,
        hostId: String
    ): MutableList<QueuedPrompt> {
        if (hostId.isBlank()) return mutableListOf()
        val raw = buildList {
            if (conversationId.isNotBlank()) add("queue::$hostId::conv:$conversationId")
            if (wtPid > 0L) add("queue::$hostId::pid:$wtPid")
        }.firstNotNullOfOrNull { k ->
            draftPrefs.getString(k, null)?.takeIf { it.isNotBlank() }
        } ?: return mutableListOf()

        val out = mutableListOf<QueuedPrompt>()
        runCatching {
            val arr = JSONArray(raw)
            for (i in 0 until arr.length()) {
                val o = arr.optJSONObject(i) ?: continue
                val txt = o.optString("text", "")
                if (txt.isNotBlank()) {
                    out.add(
                        QueuedPrompt(
                            id = o.optString("id", UUID.randomUUID().toString()),
                            text = txt,
                            createdAt = o.optLong("created_at", System.currentTimeMillis()),
                            syncedToServer = o.optBoolean("synced_to_server", false)
                        )
                    )
                }
            }
        }
        return out
    }

    private fun persistQueue(session: WarmSession) {
        if (session.hostId.isBlank()) return
        val primaryKey = queueKey(session.hostId, session.conversationId, session.boundPid)
        val pidKey = if (session.boundPid > 0L) "queue::${session.hostId}::pid:${session.boundPid}" else ""
        val ed = draftPrefs.edit()
        if (session.queuedPrompts.isEmpty()) {
            ed.remove(primaryKey)
            if (pidKey.isNotEmpty()) ed.remove(pidKey)
        } else {
            val arr = JSONArray()
            for (q in session.queuedPrompts) {
                arr.put(
                    JSONObject().apply {
                        put("id", q.id)
                        put("text", q.text)
                        put("created_at", q.createdAt)
                        put("synced_to_server", q.syncedToServer)
                    }
                )
            }
            ed.putString(primaryKey, arr.toString())
            if (session.conversationId.isNotBlank() && pidKey.isNotEmpty() && pidKey != primaryKey) {
                ed.remove(pidKey)
            }
        }
        ed.apply()
    }

    fun findExisting(
        conversationId: String,
        hostId: String = AgyChatApp.instance.getActiveHostId()
    ): WarmSession? {
        if (conversationId.isBlank() || hostId.isBlank()) return null
        return synchronized(sessionsLock) {
            sessions[sessionKey(hostId, conversationId, 0L)]
        }
    }

    fun getOrCreate(
        conversationId: String,
        wtPid: Long,
        fallbackTitle: String,
        hostId: String = AgyChatApp.instance.getActiveHostId()
    ): WarmSession {
        var wsToClose: WarmSession? = null
        val result = synchronized(sessionsLock) {
            val key = sessionKey(hostId, conversationId, wtPid)
            var s = sessions[key]
            var migratedPidSession: WarmSession? = null
            if (s == null && conversationId.isNotBlank() && wtPid > 0) {
                val byPid = sessions.remove("$hostId::pid:$wtPid")
                if (byPid != null) {
                    byPid.key = key
                    byPid.conversationId = conversationId
                    sessions[key] = byPid
                    s = byPid
                    if (byPid.draftImageUris.isNotEmpty()) {
                        migratedPidSession = byPid
                    }
                }
            }
            if (s == null) {
                val (savedDirty, savedSyncedAt) = loadDraftMetaFor(conversationId, wtPid, hostId)
                s = WarmSession(hostId, key).apply {
                    this.conversationId = conversationId
                    this.boundPid = wtPid
                    this.title = fallbackTitle
                    this.draftText = getDraftFor(conversationId, wtPid, hostId)
                    this.draftImageUris.addAll(getDraftImageUrisFor(conversationId, wtPid, hostId))
                    this.draftDirty = savedDirty
                    this.serverDraftUpdatedAt = savedSyncedAt
                    this.pendingDeleteQueueIds.addAll(loadPendingDeletesFor(conversationId, wtPid, hostId))
                    this.queuedPrompts.addAll(
                        loadQueuedFor(conversationId, wtPid, hostId)
                            .filter { !this.pendingDeleteQueueIds.contains(it.id) }
                    )
                }
                sessions[key] = s
            } else {
                if (wtPid > 0) {
                    s.boundPid = wtPid
                } else if (conversationId.isNotBlank() && s.boundPid > 0L) {
                    // Opening a historical conversation (wtPid == 0) must not inherit a stale tab PID.
                    s.boundPid = 0L
                    s.pendingReplacement = null
                    wsToClose = s
                }
                if (s.title.isBlank() && fallbackTitle.isNotBlank()) s.title = fallbackTitle
                if (s.draftText.isEmpty() && !s.draftDirty && s.serverDraftUpdatedAt == 0L) {
                    val persisted = getDraftFor(s.conversationId, s.boundPid, hostId)
                    if (persisted.isNotEmpty()) {
                        val (savedDirty, savedSyncedAt) = loadDraftMetaFor(s.conversationId, s.boundPid, hostId)
                        s.draftText = persisted
                        s.draftDirty = savedDirty
                        s.serverDraftUpdatedAt = savedSyncedAt
                    }
                }
                val persistedDels = loadPendingDeletesFor(s.conversationId, s.boundPid, hostId)
                if (persistedDels.isNotEmpty()) s.pendingDeleteQueueIds.addAll(persistedDels)
                if (s.queuedPrompts.isEmpty()) {
                    val persistedQueue = loadQueuedFor(s.conversationId, s.boundPid, hostId)
                        .filter { !s.pendingDeleteQueueIds.contains(it.id) }
                    if (persistedQueue.isNotEmpty()) s.queuedPrompts.addAll(persistedQueue)
                }
            }
            s to migratedPidSession
        }
        wsToClose?.let { closeWsInternal(it) }
        result.second?.let { migrated ->
            val imgs = synchronized(sessionsLock) { migrated.draftImageUris.toList() }
            if (imgs.isNotEmpty()) {
                saveDraftImages(migrated, imgs)
            }
        }
        return result.first
    }

    /** Detaches an old session from its previous live terminal tab without mutating its chat history. */
    fun releaseTabBinding(session: WarmSession, listener: WarmSession.Listener) {
        if (session.listener === listener) {
            session.listener = null
        }
        session.boundPid = 0L
        session.pendingReplacement = null
        session.optimisticPrompts.clear()
        session.reconciledUserSeqs.clear()
        session.optimisticRunning = false
        session.activeTimers = emptyList()
        session.activeTimersLoaded = false
        session.activeTasks = emptyList()
        session.activeTasksLoaded = false
        session.planSteps = emptyList()
        session.planStepsCollapsed = false
        cancelOptimisticReconcile(session)
        if (session.runState == "running") {
            session.runState = "idle"
            session.stateReason = ""
            session.reviewKind = ""
            session.reviewTargetSeq = 0
        }
        closeWsInternal(session)
    }

    /** Creates a brand-new blank WarmSession for a live terminal tab after /clear or /new. */
    fun resetFreshPidSession(
        wtPid: Long,
        fallbackTitle: String = "新对话",
        hostId: String = AgyChatApp.instance.getActiveHostId()
    ): WarmSession {
        var oldToClose: WarmSession? = null
        val fresh = synchronized(sessionsLock) {
            val key = sessionKey(hostId, "", wtPid)
            oldToClose = sessions.remove(key)
            WarmSession(hostId, key).apply {
                this.conversationId = ""
                this.boundPid = wtPid
                this.title = fallbackTitle.ifBlank { "新对话" }
                this.draftText = getDraftFor("", wtPid, hostId)
                this.draftImageUris.addAll(getDraftImageUrisFor("", wtPid, hostId))
            }.also { sessions[key] = it }
        }
        oldToClose?.let { closeWsInternal(it) }
        return fresh
    }

    fun onHostSwitched(newHostId: String) {
        // Unconditionally close ALL warm WebSockets even on same-host forceRestart (e.g. URL/mode edit).
        val list = synchronized(sessionsLock) { sessions.values.toList() }
        for (s in list) {
            cancelPendingDraftSync(s)
            closeWsInternal(s)
            s.dispatchingQueue = false
        }
        if (newHostId.isBlank()) {
            cachedActiveRoundtablesByHost.clear()
        } else {
            val keys = cachedActiveRoundtablesByHost.keys.toList()
            for (k in keys) {
                if (k != newHostId) cachedActiveRoundtablesByHost.remove(k)
            }
        }
    }

    fun enqueuePrompt(session: WarmSession, text: String): String? {
        if (text.length > MAX_QUEUE_TEXT_CHARS) {
            return "单条排队消息超过 64 KB 上限，请精简后再试"
        }
        if (session.queuedPrompts.size >= MAX_QUEUE_ITEMS) {
            return "待发送队列已满（最多 $MAX_QUEUE_ITEMS 条）"
        }
        val item = QueuedPrompt(text = text, syncedToServer = false)
        session.queuedPrompts.add(item)
        persistQueue(session)
        session.listener?.onSessionUpdated(session, isIncremental = true)
        flushUnsyncedQueue(session)
        return null
    }

    fun removeQueuedPrompt(session: WarmSession, id: String): QueuedPrompt? {
        val idx = session.queuedPrompts.indexOfFirst { it.id == id }
        if (idx < 0) return null
        val removed = session.queuedPrompts.removeAt(idx)
        val shouldSyncDelete = removed.syncedToServer || session.serverQueueSupported || session.flushingUnsyncedQueue
        if (shouldSyncDelete) {
            session.pendingDeleteQueueIds.add(id)
            persistPendingDeletes(session)
        }
        persistQueue(session)
        session.listener?.onSessionUpdated(session, isIncremental = true)

        if (shouldSyncDelete) {
            flushPendingDeletes(session)
        }
        return removed
    }

    fun clearQueuedPrompts(session: WarmSession) {
        if (session.queuedPrompts.isEmpty()) return
        val shouldSyncClear = session.serverQueueSupported ||
            session.flushingUnsyncedQueue ||
            session.queuedPrompts.any { it.syncedToServer }
        if (shouldSyncClear) {
            session.pendingDeleteQueueIds.addAll(session.queuedPrompts.map { it.id })
            persistPendingDeletes(session)
        }
        session.queuedPrompts.clear()
        persistQueue(session)
        session.listener?.onSessionUpdated(session, isIncremental = true)

        if (shouldSyncClear) {
            flushPendingDeletes(session)
        }
    }

    fun flushPendingDeletes(session: WarmSession) {
        val app = AgyChatApp.instance
        val expectedHostId = session.hostId
        if (expectedHostId != app.getActiveHostId()) return
        if (session.flushingDeletes) return
        val ids = session.pendingDeleteQueueIds.toList()
        if (ids.isEmpty()) return
        if (session.conversationId.isBlank() && session.boundPid <= 0L) return

        val expectedEpoch = app.currentHostEpoch()
        val pid = session.boundPid
        val convId = session.conversationId
        val tag = HostTag(expectedHostId, expectedEpoch)
        session.flushingDeletes = true

        sendExecutor.execute {
            var hadTransientError = false
            val confirmed = mutableListOf<String>()
            var latestServerList: List<QueuedPrompt>? = null
            try {
                for (id in ids) {
                    if (app.getActiveHostId() != expectedHostId || app.currentHostEpoch() != expectedEpoch) {
                        hadTransientError = true
                        break
                    }
                    try {
                        latestServerList = app.api.removeServerQueueItem(pid, convId, id, hostTag = tag)
                        confirmed.add(id)
                    } catch (t: Throwable) {
                        val m = t.message.orEmpty()
                        if (m.contains("HTTP 404") || m.contains("HTTP 405")) {
                            confirmed.add(id)
                        } else {
                            hadTransientError = true
                            break
                        }
                    }
                }
            } finally {
                val finalList = latestServerList
                mainHandler.post {
                    val target = resolveActiveSession(session)
                    if (confirmed.isNotEmpty()) {
                        val confirmedSet = confirmed.toSet()
                        session.pendingDeleteQueueIds.removeAll(confirmedSet)
                        if (target !== session) {
                            target.pendingDeleteQueueIds.removeAll(confirmedSet)
                        }
                        persistPendingDeletes(target)
                    }
                    if (finalList != null && app.getActiveHostId() == expectedHostId && app.currentHostEpoch() == expectedEpoch) {
                        target.serverQueueSupported = true
                        reconcileServerQueueLocked(target, finalList)
                        target.listener?.onSessionUpdated(target, isIncremental = true)
                    }
                    session.flushingDeletes = false
                    if (!hadTransientError && target.pendingDeleteQueueIds.isNotEmpty() &&
                        app.getActiveHostId() == expectedHostId && app.currentHostEpoch() == expectedEpoch
                    ) {
                        flushPendingDeletes(target)
                    }
                }
            }
        }
    }

    fun steerQueuedPrompt(
        session: WarmSession,
        id: String,
        onSuccess: (() -> Unit)? = null,
        onError: ((String) -> Unit)? = null
    ) {
        val idx = session.queuedPrompts.indexOfFirst { it.id == id }
        if (idx < 0) return
        val item = session.queuedPrompts[idx]

        if (!session.serverQueueSupported || !item.syncedToServer) {
            val removed = removeQueuedPrompt(session, id) ?: return
            dispatchNow(session, removed.text, steer = true, onError = onError)
            onSuccess?.invoke()
            return
        }

        val app = AgyChatApp.instance
        val expectedHostId = session.hostId
        val expectedEpoch = app.currentHostEpoch()
        if (expectedHostId != app.getActiveHostId()) {
            onError?.invoke("已切换主机，无法向旧主机发送消息")
            return
        }

        session.queuedPrompts.removeAt(idx)
        session.pendingDeleteQueueIds.add(id)
        persistPendingDeletes(session)
        persistQueue(session)
        val wasIdle = session.runState != "running"
        val opt = createOptimisticPrompt(session, item.text, steer = true)
        session.optimisticPrompts.add(opt)
        if (wasIdle) {
            session.optimisticRunning = true
        }
        session.runState = "running"
        session.stateReason = ""
        session.reviewKind = ""
        session.reviewTargetSeq = 0
        session.listener?.onSessionUpdated(session, isIncremental = true)

        val pid = session.boundPid
        val convId = session.conversationId
        val tag = HostTag(expectedHostId, expectedEpoch)
        sendExecutor.execute {
            try {
                if (app.getActiveHostId() != expectedHostId || app.currentHostEpoch() != expectedEpoch) {
                    throw IllegalStateException("已切换主机")
                }
                val serverList = app.api.steerServerQueueItem(pid, convId, id, item.text, hostTag = tag)
                mainHandler.post {
                    val active = resolveActiveSession(session)
                    active.pendingDeleteQueueIds.remove(id)
                    persistPendingDeletes(active)
                    if (active.optimisticPrompts.any { it.id == opt.id }) {
                        val now = System.currentTimeMillis()
                        opt.status = "sent"
                        opt.sentAt = now
                        active.optimisticReconcileRetries = 0
                        val effectiveRunState = if (active.optimisticRunning) "idle" else active.runState
                        reconcileOptimisticLocked(active, effectiveRunState, now)
                    }
                    if (app.getActiveHostId() == expectedHostId && app.currentHostEpoch() == expectedEpoch) {
                        reconcileServerQueueLocked(active, serverList)
                    }
                    active.listener?.onSessionUpdated(active, isIncremental = true)
                    onSuccess?.invoke()
                }
            } catch (t: Throwable) {
                val msg = t.message ?: "引导发送失败"
                val alreadyGone = msg.contains("HTTP 404")
                mainHandler.post {
                    val active = resolveActiveSession(session)
                    active.pendingDeleteQueueIds.remove(id)
                    persistPendingDeletes(active)
                    // Always remove the temporary optimistic bubble; on non-404 failure restore item back
                    // into the queue so there is a single source of truth with zero double-send risk.
                    active.optimisticPrompts.removeAll { it.id == opt.id }
                    if (active.optimisticPrompts.isEmpty()) {
                        active.reconciledUserSeqs.clear()
                    }
                    if (active.optimisticRunning && active.runState == "running" &&
                        active.optimisticPrompts.none { it.status == "sending" || it.status == "sent" }
                    ) {
                        active.runState = "idle"
                        active.optimisticRunning = false
                    }
                    if (!alreadyGone && active.queuedPrompts.none { it.id == item.id }) {
                        active.queuedPrompts.add(0, item)
                        persistQueue(active)
                    }
                    active.listener?.onSessionUpdated(active, isIncremental = true)
                    if (!alreadyGone) {
                        onError?.invoke(msg)
                    }
                }
            }
        }
    }

    fun flushUnsyncedQueue(session: WarmSession) {
        val app = AgyChatApp.instance
        val expectedHostId = session.hostId
        if (expectedHostId != app.getActiveHostId()) return
        if (session.flushingUnsyncedQueue) return
        val pending = session.queuedPrompts.filter { !it.syncedToServer && !session.pendingDeleteQueueIds.contains(it.id) }
        if (pending.isEmpty()) return
        if (session.conversationId.isBlank() && session.boundPid <= 0L) return

        val expectedEpoch = app.currentHostEpoch()
        val pid = session.boundPid
        val convId = session.conversationId
        val tag = HostTag(expectedHostId, expectedEpoch)
        session.flushingUnsyncedQueue = true

        sendExecutor.execute {
            var latestServerList: List<QueuedPrompt>? = null
            var hadTransientError = false
            var unsupportedServer = false
            try {
                for (item in pending) {
                    if (app.getActiveHostId() != expectedHostId || app.currentHostEpoch() != expectedEpoch) {
                        hadTransientError = true
                        break
                    }
                    if (session.pendingDeleteQueueIds.contains(item.id)) {
                        continue
                    }
                    try {
                        latestServerList = app.api.enqueueServerPrompt(
                            wtPid = pid,
                            conversationId = convId,
                            text = item.text,
                            id = item.id,
                            hostTag = tag
                        )
                    } catch (t: Throwable) {
                        val m = t.message.orEmpty()
                        if (m.contains("HTTP 404") || m.contains("HTTP 405")) {
                            unsupportedServer = true
                        } else {
                            hadTransientError = true
                        }
                        break
                    }
                }
            } finally {
                val finalList = latestServerList
                mainHandler.post {
                    val target = resolveActiveSession(session)
                    if (unsupportedServer) {
                        target.serverQueueSupported = false
                        maybeAutoDispatchQueue(target)
                    } else if (finalList != null && app.getActiveHostId() == expectedHostId && app.currentHostEpoch() == expectedEpoch) {
                        target.serverQueueSupported = true
                        reconcileServerQueueLocked(target, finalList)
                        target.listener?.onSessionUpdated(target, isIncremental = true)
                    }
                    session.flushingUnsyncedQueue = false
                    if (!unsupportedServer && !hadTransientError &&
                        app.getActiveHostId() == expectedHostId && app.currentHostEpoch() == expectedEpoch &&
                        target.queuedPrompts.any { !it.syncedToServer && !target.pendingDeleteQueueIds.contains(it.id) }
                    ) {
                        flushUnsyncedQueue(target)
                    }
                    if (target.pendingDeleteQueueIds.isNotEmpty() &&
                        app.getActiveHostId() == expectedHostId && app.currentHostEpoch() == expectedEpoch
                    ) {
                        flushPendingDeletes(target)
                    }
                }
            }
        }
    }

    private fun reconcileServerQueueLocked(session: WarmSession, serverList: List<QueuedPrompt>) {
        val merged = mutableListOf<QueuedPrompt>()
        val seen = HashSet<String>()
        for (srv in serverList) {
            if (session.pendingDeleteQueueIds.contains(srv.id)) continue
            if (seen.add(srv.id)) {
                merged.add(srv.copy(syncedToServer = true))
            }
        }
        // Preserve any unsynced local outbox items that haven't reached the server yet.
        for (loc in session.queuedPrompts) {
            if (!loc.syncedToServer && !session.pendingDeleteQueueIds.contains(loc.id) && seen.add(loc.id)) {
                merged.add(loc)
            }
        }
        session.queuedPrompts.clear()
        session.queuedPrompts.addAll(merged)
        persistQueue(session)
    }

    private fun createOptimisticPrompt(
        session: WarmSession,
        text: String,
        steer: Boolean
    ): OptimisticPrompt {
        return ChatIncrementalSyncLogic.createOptimisticPrompt(session, text, steer)
    }

    /** Immediately sends text (normal Enter or Alt+M steer) with strict HostTag isolation. */
    fun dispatchNow(
        session: WarmSession,
        text: String,
        steer: Boolean = false,
        onError: ((String) -> Unit)? = null
    ) {
        val app = AgyChatApp.instance
        val expectedHostId = session.hostId
        val expectedEpoch = app.currentHostEpoch()
        if (expectedHostId != app.getActiveHostId()) {
            onError?.invoke("已切换主机，无法向旧主机发送消息")
            return
        }

        val prevMainState = session.mainRunState.ifBlank { session.runState }
        val wasIdle = prevMainState != "running"
        val opt = createOptimisticPrompt(session, text, steer = steer)
        session.optimisticPrompts.add(opt)
        if (wasIdle) {
            session.optimisticRunning = true
        }
        session.runState = "running"
        session.mainRunState = "running"
        session.stateReason = ""
        session.reviewKind = ""
        session.reviewTargetSeq = 0
        if (wasIdle && !text.trim().startsWith("/")) {
            val sKey = baseSessionKey(session.conversationId, session.boundPid)
            SoundEffectManager.onSessionEvent(app, session.hostId, sKey, SoundEffectManager.CAT_ACKNOWLEDGE)
        }
        session.listener?.onSessionUpdated(session, isIncremental = true)

        val pid = session.boundPid
        val convId = session.conversationId
        val tag = HostTag(expectedHostId, expectedEpoch)
        val clientMsgId = "cm-${System.currentTimeMillis()}-${java.util.UUID.randomUUID().toString().take(8)}"

        val ws = if (session.wsConnected) session.ws else null
        if (ws != null) {
            pruneReconciledPendingWsSends(session)
        }
        if (ws != null && session.pendingWsSends.size < MAX_PENDING_WS_SENDS) {
            val pending = PendingWsSend(
                clientMsgId = clientMsgId,
                optId = opt.id,
                text = text,
                steer = steer,
                pid = pid,
                convId = convId,
                tag = tag,
                onError = onError
            )
            val fallbackRunnable = Runnable {
                val active = resolveActiveSession(session)
                val pendingRef = active.pendingWsSends[clientMsgId] ?: session.pendingWsSends[clientMsgId]
                if (pendingRef != null) {
                    pendingRef.timeoutRunnable = null
                    // Keep pendingRef in pendingWsSends while HTTP fallback is in-flight so a late
                    // WS send_ack can still promote the prompt to "sent" even if HTTP later fails (AND-P1-3).
                    if (!pendingRef.httpFallbackDispatched &&
                        active.optimisticPrompts.any { it.id == pendingRef.optId && it.status == "sending" }
                    ) {
                        pendingRef.httpFallbackDispatched = true
                        dispatchViaHttpFallback(active, pendingRef)
                    } else if (active.optimisticPrompts.none { it.id == pendingRef.optId && it.status == "sending" }) {
                        active.pendingWsSends.remove(clientMsgId)
                        session.pendingWsSends.remove(clientMsgId)
                    }
                }
            }
            pending.timeoutRunnable = fallbackRunnable
            session.pendingWsSends[clientMsgId] = pending
            val wsFrame = JSONObject().apply {
                put("type", "send")
                put("text", text)
                if (steer) put("mode", "steer")
                put("client_msg_id", clientMsgId)
            }
            val queued = runCatching { ws.send(wsFrame.toString()) }.getOrDefault(false)
            if (queued) {
                mainHandler.postDelayed(fallbackRunnable, WS_SEND_HTTP_FALLBACK_TIMEOUT_MS)
                return
            }
            session.pendingWsSends.remove(clientMsgId)
        }

        dispatchViaHttpFallback(
            session,
            PendingWsSend(
                clientMsgId = clientMsgId,
                optId = opt.id,
                text = text,
                steer = steer,
                pid = pid,
                convId = convId,
                tag = tag,
                onError = onError
            )
        )
    }

    private fun dispatchViaHttpFallback(session: WarmSession, pending: PendingWsSend) {
        val app = AgyChatApp.instance
        pending.timeoutRunnable?.let { mainHandler.removeCallbacks(it) }
        pending.timeoutRunnable = null
        sendExecutor.execute {
            try {
                if (app.getActiveHostId() != pending.tag.hostId || app.currentHostEpoch() != pending.tag.epoch) {
                    throw IllegalStateException("已切换主机")
                }
                app.api.sendPrompt(
                    wtPid = pending.pid,
                    conversationId = pending.convId,
                    text = pending.text,
                    mode = if (pending.steer) "steer" else "",
                    clientMsgId = pending.clientMsgId,
                    hostTag = pending.tag
                )
                mainHandler.post {
                    val active = resolveActiveSession(session)
                    active.pendingWsSends.remove(pending.clientMsgId)
                    session.pendingWsSends.remove(pending.clientMsgId)
                    markOptimisticSent(active, pending.optId)
                }
            } catch (t: Throwable) {
                val msg = t.message ?: "发送失败"
                mainHandler.post {
                    pending.httpFailed = true
                    val active = resolveActiveSession(session)
                    active.pendingWsSends.remove(pending.clientMsgId)
                    session.pendingWsSends.remove(pending.clientMsgId)
                    // Terminal guard: if a late WS send_ack or reconciliation already promoted the prompt
                    // out of "sending", silently drop this HTTP error so we never show failure or restore draft.
                    markOptimisticFailed(active, pending.optId, msg, pending.onError)
                }
            }
        }
    }

    private fun markOptimisticSent(session: WarmSession, optId: String) {
        val active = resolveActiveSession(session)
        val opt = active.optimisticPrompts.firstOrNull { it.id == optId } ?: return
        if (!io.qzz.ifly.agychat.WsHttpFallbackGuard.canMarkSent(opt.status)) return
        val now = System.currentTimeMillis()
        opt.status = "sent"
        opt.sentAt = now
        active.optimisticReconcileRetries = 0
        val effectiveRunState = if (active.optimisticRunning) "idle" else active.mainRunState.ifBlank { active.runState }
        reconcileOptimisticLocked(active, effectiveRunState, now)
        active.listener?.onSessionUpdated(active, isIncremental = true)
    }

    private fun markOptimisticFailed(
        session: WarmSession,
        optId: String,
        msg: String,
        onError: ((String) -> Unit)?
    ) {
        val active = resolveActiveSession(session)
        val opt = active.optimisticPrompts.firstOrNull { it.id == optId } ?: return
        if (!io.qzz.ifly.agychat.WsHttpFallbackGuard.canMarkFailed(opt.status)) return
        opt.status = "failed"
        opt.errorMsg = msg
        if (active.optimisticRunning &&
            active.optimisticPrompts.none { it.status == "sending" || it.status == "sent" }
        ) {
            if (active.mainRunState == "running") active.mainRunState = "idle"
            if (active.runState == "running") active.runState = "idle"
            active.optimisticRunning = false
        }
        active.listener?.onSessionUpdated(active, isIncremental = true)
        onError?.invoke(msg)
    }

    private fun handleWsSendControlFrame(session: WarmSession, rawText: String, myEpoch: Long): Boolean {
        if (rawText.contains("\"roundtable_updated\"")) {
            val rootObj = runCatching { JSONObject(rawText) }.getOrNull()
            if (rootObj != null && rootObj.optString("type", "") == "roundtable_updated") {
                val ev = AgyJsonParser.parseRoundtableUpdateEventFromJson(rawText)
                if (ev != null) {
                    val targetHostId = session.hostId
                    mainHandler.post {
                        val app = AgyChatApp.instance
                        if (app.getActiveHostId() == targetHostId && app.currentHostEpoch() == myEpoch) {
                            syncRoundtableUpdateAcrossCaches(targetHostId, ev)
                            io.qzz.ifly.agychat.RoundtableV2Logic.dispatchEvent(targetHostId, ev)
                        }
                    }
                }
                return true
            }
        }
        if (!rawText.contains("\"send_ack\"") && !rawText.contains("\"send_error\"")) return false
        val obj = runCatching { JSONObject(rawText) }.getOrNull() ?: return false
        val type = obj.optString("type", "")
        if (type != "send_ack" && type != "send_error") return false
        val clientMsgId = obj.optString("client_msg_id", "").trim()
        val errCode = obj.optString("code", "").trim()
        val errMsg = obj.optString("error", "").trim()
        mainHandler.post {
            val active = resolveActiveSession(session)
            if (type == "send_ack") {
                val pending = if (clientMsgId.isNotEmpty()) {
                    active.pendingWsSends.remove(clientMsgId) ?: session.pendingWsSends.remove(clientMsgId)
                } else null
                pending?.timeoutRunnable?.let { mainHandler.removeCallbacks(it) }
                if (pending != null) {
                    markOptimisticSent(active, pending.optId)
                }
            } else {
                val pending = if (clientMsgId.isNotEmpty()) {
                    active.pendingWsSends[clientMsgId] ?: session.pendingWsSends[clientMsgId]
                } else null
                if (pending != null) {
                    pending.timeoutRunnable?.let { mainHandler.removeCallbacks(it) }
                    pending.timeoutRunnable = null
                    // If HTTP fallback is already in-flight and has not failed yet, wait for HTTP outcome.
                    if (pending.httpFallbackDispatched && !pending.httpFailed) {
                        return@post
                    }
                    active.pendingWsSends.remove(clientMsgId)
                    session.pendingWsSends.remove(clientMsgId)
                    val formatted = io.qzz.ifly.agychat.ChatStateDecoupler.formatSendErrorMessage(errCode, errMsg)
                    markOptimisticFailed(active, pending.optId, formatted, pending.onError)
                }
            }
        }
        return true
    }

    private fun flushPendingWsSendsToHttp(session: WarmSession) {
        if (session.pendingWsSends.isEmpty()) return
        val active = resolveActiveSession(session)
        val keys = session.pendingWsSends.keys.toList()
        for (k in keys) {
            val pending = session.pendingWsSends.remove(k) ?: continue
            pending.timeoutRunnable?.let { mainHandler.removeCallbacks(it) }
            pending.timeoutRunnable = null
            if (!pending.httpFallbackDispatched &&
                active.optimisticPrompts.any { it.id == pending.optId && it.status == "sending" }
            ) {
                pending.httpFallbackDispatched = true
                dispatchViaHttpFallback(active, pending)
            }
        }
    }

    private fun clearPendingWsSends(session: WarmSession) {
        if (session.pendingWsSends.isEmpty()) return
        val keys = session.pendingWsSends.keys.toList()
        for (k in keys) {
            val pending = session.pendingWsSends.remove(k) ?: continue
            pending.timeoutRunnable?.let { mainHandler.removeCallbacks(it) }
            pending.timeoutRunnable = null
        }
    }

    private fun pruneReconciledPendingWsSends(session: WarmSession) {
        if (session.pendingWsSends.isEmpty()) return
        val sendingOptIds = session.optimisticPrompts
            .asSequence()
            .filter { it.status == "sending" }
            .mapTo(HashSet()) { it.id }
        val keys = session.pendingWsSends.keys.toList()
        for (k in keys) {
            val pending = session.pendingWsSends[k] ?: continue
            if (pending.optId !in sendingOptIds) {
                session.pendingWsSends.remove(k)?.timeoutRunnable?.let { mainHandler.removeCallbacks(it) }
            }
        }
    }

    fun retryOptimistic(session: WarmSession, optId: String) {
        val idx = session.optimisticPrompts.indexOfFirst { it.id == optId }
        if (idx < 0) return
        val old = session.optimisticPrompts.removeAt(idx)
        dispatchNow(session, old.text, steer = old.isSteer)
    }

    fun removeOptimistic(session: WarmSession, optId: String) {
        val idx = session.optimisticPrompts.indexOfFirst { it.id == optId }
        if (idx >= 0) {
            session.optimisticPrompts.removeAt(idx)
            if (session.optimisticPrompts.isEmpty()) {
                session.reconciledUserSeqs.clear()
            }
            if (session.optimisticPrompts.none { it.status == "sending" || it.status == "sent" }) {
                cancelOptimisticReconcile(session)
                if (session.optimisticRunning && session.runState == "running") {
                    session.runState = "idle"
                    session.optimisticRunning = false
                }
            }
            session.listener?.onSessionUpdated(session, isIncremental = true)
        }
    }

    private fun reconcileOptimisticLocked(session: WarmSession, runState: String, now: Long) {
        if (session.optimisticPrompts.isNotEmpty()) {
            OptimisticPromptReconciler.reconcile(
                prompts = session.optimisticPrompts,
                items = session.items,
                runState = runState,
                nowMs = now,
                reconcileDelayMs = OPTIMISTIC_RECONCILE_DELAY_MS,
                runningGraceMs = OPTIMISTIC_RUNNING_GRACE_MS,
                consumedUserSeqs = session.reconciledUserSeqs
            )
        }
        if (session.optimisticPrompts.isEmpty()) {
            session.reconciledUserSeqs.clear()
        }
        pruneReconciledPendingWsSends(session)
        if (session.optimisticPrompts.any { it.status == "sent" }) {
            scheduleOptimisticReconcile(session)
        } else {
            cancelOptimisticReconcile(session)
            if (session.optimisticRunning && session.runState == "running" &&
                session.optimisticPrompts.none { it.status == "sending" }
            ) {
                session.runState = "idle"
                session.optimisticRunning = false
            }
        }
    }

    private fun cancelOptimisticReconcile(session: WarmSession) {
        session.optimisticReconcileRunnable?.let { mainHandler.removeCallbacks(it) }
        session.optimisticReconcileRunnable = null
    }

    private fun scheduleOptimisticReconcile(session: WarmSession) {
        cancelOptimisticReconcile(session)
        val sentOpts = session.optimisticPrompts.filter { it.status == "sent" }
        if (sentOpts.isEmpty()) return
        val confirmedRunning = session.runState == "running" && !session.optimisticRunning
        val timeoutMs = if (confirmedRunning) OPTIMISTIC_RUNNING_GRACE_MS else OPTIMISTIC_RECONCILE_DELAY_MS
        val now = System.currentTimeMillis()
        val earliestTarget = sentOpts.minOf { opt ->
            val base = if (opt.sentAt > 0L) opt.sentAt else opt.createdAt
            base + timeoutMs
        }
        val delayMs = (earliestTarget - now).coerceAtLeast(500L)
        val runnable = Runnable {
            session.optimisticReconcileRunnable = null
            reconcileOptimisticNow(session)
        }
        session.optimisticReconcileRunnable = runnable
        mainHandler.postDelayed(runnable, delayMs)
    }

    private fun reconcileOptimisticNow(session: WarmSession) {
        val app = AgyChatApp.instance
        if (session.hostId != app.getActiveHostId()) return
        if (session.optimisticPrompts.none { it.status == "sent" }) return
        if (session.reconcilingOptimistic) return
        val expectedHostId = session.hostId
        val expectedEpoch = app.currentHostEpoch()
        val expectedWsGen = session.wsGeneration
        val expectedConvId = session.conversationId
        val expectedPid = session.boundPid
        if (expectedConvId.isBlank() && expectedPid <= 0L) return

        session.reconcilingOptimistic = true
        reconcileExecutor.execute {
            var posted = false
            try {
                if (app.getActiveHostId() != expectedHostId || app.currentHostEpoch() != expectedEpoch) {
                    return@execute
                }
                val fresh = app.api.fetchChat(
                    conversationId = expectedConvId,
                    wtPid = expectedPid,
                    limit = 25,
                    beforeSeq = 0,
                    hostTag = HostTag(expectedHostId, expectedEpoch)
                )
                posted = true
                mainHandler.post {
                    session.reconcilingOptimistic = false
                    if (app.getActiveHostId() != expectedHostId || app.currentHostEpoch() != expectedEpoch) return@post
                    val stillTracked = synchronized(sessionsLock) { sessions[session.key] === session }
                    if (!stillTracked) return@post
                    if (session.wsGeneration != expectedWsGen ||
                        session.conversationId != expectedConvId ||
                        session.boundPid != expectedPid
                    ) {
                        return@post
                    }
                    if (session.optimisticPrompts.none { it.status == "sent" }) return@post
                    session.optimisticReconcileRetries = 0
                    applySnapshot(session, fresh, fromReconcile = true)
                }
            } catch (_: Throwable) {
                posted = true
                mainHandler.post {
                    session.reconcilingOptimistic = false
                    if (app.getActiveHostId() != expectedHostId || app.currentHostEpoch() != expectedEpoch) return@post
                    val stillTracked = synchronized(sessionsLock) { sessions[session.key] === session }
                    if (!stillTracked) return@post
                    if (session.wsGeneration != expectedWsGen ||
                        session.conversationId != expectedConvId ||
                        session.boundPid != expectedPid
                    ) {
                        return@post
                    }
                    // If WS is still alive and an optimistic prompt remains unconfirmed, retry up to a fixed cap.
                    if (session.wsConnected &&
                        session.optimisticPrompts.any { it.status == "sent" } &&
                        session.optimisticReconcileRetries < MAX_OPTIMISTIC_RECONCILE_RETRIES
                    ) {
                        session.optimisticReconcileRetries++
                        cancelOptimisticReconcile(session)
                        val retry = Runnable {
                            session.optimisticReconcileRunnable = null
                            reconcileOptimisticNow(session)
                        }
                        session.optimisticReconcileRunnable = retry
                        mainHandler.postDelayed(retry, 5_000L)
                    }
                }
            } finally {
                if (!posted) {
                    mainHandler.post { session.reconcilingOptimistic = false }
                }
            }
        }
    }

    private fun maybeAutoDispatchQueue(session: WarmSession) {
        val app = AgyChatApp.instance
        if (session.hostId != app.getActiveHostId()) return
        // When connected to a server with /api/agy/queue support, the PC daemon's auto-drain loop is
        // authoritative so we never double-send from the mobile client.
        if (session.serverQueueSupported) return
        if (session.runState != "idle") return
        if (session.pendingQuestion != null) return
        if (session.boundPid <= 0L) return
        if (session.queuedPrompts.isEmpty()) return
        if (session.queuedPrompts.first().syncedToServer) return
        if (session.dispatchingQueue) return
        if (session.optimisticPrompts.any { it.status == "sending" }) return

        session.dispatchingQueue = true
        val next = session.queuedPrompts.removeAt(0)
        persistQueue(session)
        dispatchNow(session, next.text, steer = false)
        mainHandler.postDelayed({ session.dispatchingQueue = false }, 1200L)
    }

    fun attach(
        session: WarmSession,
        pageSize: Int,
        listener: WarmSession.Listener
    ) {
        session.idleCloseRunnable?.let { mainHandler.removeCallbacks(it) }
        session.idleCloseRunnable = null
        session.listener = listener

        val pending = session.pendingReplacement
        if (pending != null) {
            session.pendingReplacement = null
            listener.onConversationReplaced(pending.newConversationId, pending.newTitle, pending.snapshot)
            return
        }

        if (session.ws != null && session.wsConnected) {
            if (session.optimisticPrompts.any { it.status == "sent" }) {
                scheduleOptimisticReconcile(session)
            }
            return
        }
        ensureConnected(session, pageSize)
    }

    fun detach(session: WarmSession, listener: WarmSession.Listener) {
        if (session.listener !== listener) return
        session.listener = null
        session.idleCloseRunnable?.let { mainHandler.removeCallbacks(it) }
        val r = Runnable {
            if (session.listener == null) {
                closeWsInternal(session)
            }
        }
        session.idleCloseRunnable = r
        mainHandler.postDelayed(r, WARM_WS_TTL_MS)
    }

    fun forceReconnect(session: WarmSession, pageSize: Int) {
        closeWsInternal(session)
        ensureConnected(session, pageSize)
    }

    fun prependOlder(
        session: WarmSession,
        older: List<AgyChatItem>,
        hasMore: Boolean,
        expectedOldestSeq: Int? = null
    ): Int {
        // Window anchor & monotonicity guard (AND-P1-4): compatible with sparse backend StepIndex
        // while rejecting stale pages fetched before an around_seq / tail window shift.
        val prevOldestSeq = session.items.firstOrNull()?.seq
        if (!io.qzz.ifly.agychat.HistoryPrependGuard.canPrependOlder(
                currentOldestSeq = prevOldestSeq,
                expectedBeforeSeq = expectedOldestSeq,
                olderSeqs = older.map { it.seq }
            )
        ) {
            return 0
        }
        val existingIds = session.items.map { it.id }.toHashSet()
        val toInsert = older.filter { existingIds.add(it.id) }
        session.hasMore = hasMore
        if (toInsert.isNotEmpty()) {
            session.items.addAll(0, toInsert)
        }
        return toInsert.size
    }

    /**
     * Merges a contiguous historical suffix (e.g. from /api/agy/chat?include_seq=...) into
     * [session.items] in strict seq order without ever creating a mid-history gap, overwriting
     * fresher live WS items, or flipping hasMore backward on a narrower window.
     */
    fun mergeHistoricalItems(session: WarmSession, incoming: List<AgyChatItem>, hasMore: Boolean): Int {
        if (incoming.isEmpty()) {
            if (session.items.isEmpty()) session.hasMore = hasMore
            return 0
        }
        val prevOldestSeq = session.items.firstOrNull()?.seq
        val incomingOldestSeq = incoming.minOf { it.seq }
        val incomingMaxSeq = incoming.maxOf { it.seq }
        // Continuity guard: reject disconnected historical islands that leave a gap before prevOldestSeq.
        if (prevOldestSeq != null && incomingMaxSeq < prevOldestSeq - 1) {
            return 0
        }
        val existingIds = session.items.mapTo(HashSet(session.items.size)) { it.id }
        val toAdd = incoming.filter { existingIds.add(it.id) }
        if (toAdd.isNotEmpty()) {
            session.items.addAll(toAdd)
            session.items.sortBy { it.seq }
        }
        when {
            prevOldestSeq == null -> session.hasMore = hasMore
            incomingOldestSeq < prevOldestSeq -> session.hasMore = hasMore
            !hasMore -> session.hasMore = false
        }
        if (!session.initialized && session.items.isNotEmpty()) {
            session.initialized = true
            session.hydratedFromDiskCache = false
        }
        return toAdd.size
    }

    fun isViewingDeepHistory(session: WarmSession): Boolean {
        return ChatIncrementalSyncLogic.isViewingDeepHistory(session)
    }

    fun enterAroundSeqWindow(session: WarmSession, snap: ChatSnapshot) {
        session.items.clear()
        session.items.addAll(snap.items)
        session.hasMore = snap.hasMoreOlder
        session.historyWindowMode = snap.windowMode.ifBlank { "around_seq" }
        session.historyAnchorSeq = snap.anchorSeq
        session.historyHasMoreNewer = snap.hasMoreNewer
        session.baselineStaleAfterHistoryExit = false
        session.initialized = true
        session.hydratedFromDiskCache = false
    }

    fun exitAroundSeqWindow(session: WarmSession, tailSnap: ChatSnapshot? = null) {
        val hadHistoryItems = isViewingDeepHistory(session)
        session.historyWindowMode = ""
        session.historyAnchorSeq = 0
        session.historyHasMoreNewer = false
        session.hydratedFromDiskCache = false
        if (tailSnap != null) {
            session.baselineStaleAfterHistoryExit = false
            // Force full tail replacement rather than merging deep-history items with tail items.
            session.items.clear()
            applySnapshot(session, tailSnap, authoritativeTailReset = true)
        } else if (hadHistoryItems) {
            // Leaving deep history without an immediate tail snapshot (e.g. sending a prompt):
            // mark baseline stale so OptimisticPromptReconciler calibrates on the incoming authoritative
            // tail snapshot, and clear deep-history items so stale WS tail frames cannot corrupt items.
            session.baselineStaleAfterHistoryExit = true
            session.items.clear()
            session.hasMore = false
        }
    }

    /**
     * Asynchronously pre-hydrates a cold `WarmSession` from encrypted `CHAT_TAIL` disk cache.
     * Captures `(hostTag, keyEpoch, hostGen)` before reading and re-verifies the full 4-way gate
     * + `!initialized` on the main thread before mutating `session`. NEVER calls `applySnapshot()`
     * and strictly preserves `initialized = false`, `needsStateResync = true`, `hydratedFromDiskCache = true`.
     */
    fun hydrateFromDiskCacheAsync(session: WarmSession, hostTag: HostTag) {
        val convId = session.conversationId.trim()
        if (convId.isEmpty()) return
        if (session.initialized || session.hydratedFromDiskCache || session.items.isNotEmpty()) return
        if (isViewingDeepHistory(session) || session.baselineStaleAfterHistoryExit) return
        if (session.diskHydrationInFlight) return

        val app = AgyChatApp.instance
        if (hostTag.hostId != session.hostId ||
            app.getActiveHostId() != hostTag.hostId ||
            app.currentHostEpoch() != hostTag.epoch
        ) {
            return
        }
        if (!app.cachePrivacyConfig.isDiskAllowed(hostTag.hostId)) return

        val guard = DiskHydrationGuard(
            hostTag = hostTag,
            keyEpoch = app.cacheCrypto.currentKeyEpoch,
            hostGen = app.encryptedSnapshotCache.currentHostGen(hostTag.hostId)
        )
        session.diskHydrationInFlight = true
        diskCacheExecutor.execute {
            val payload = runCatching {
                ChatIncrementalSyncLogic.readTailSnapshot(
                    cache = app.encryptedSnapshotCache,
                    hostTag = hostTag,
                    conversationId = convId
                )
            }.getOrNull()
            mainHandler.post {
                session.diskHydrationInFlight = false
                if (payload == null) return@post
                val active = resolveActiveSession(session)
                val stillTracked = synchronized(sessionsLock) { sessions[active.key] === active }
                if (!stillTracked) return@post
                val applied = ChatIncrementalSyncLogic.applyDiskHydration(
                    session = active,
                    payload = payload,
                    guard = guard,
                    currentHostId = app.getActiveHostId(),
                    currentHostEpoch = app.currentHostEpoch(),
                    currentHostGen = app.encryptedSnapshotCache.currentHostGen(guard.hostTag.hostId),
                    currentKeyEpoch = app.cacheCrypto.currentKeyEpoch,
                    isDiskAllowed = app.cachePrivacyConfig.isDiskAllowed(guard.hostTag.hostId)
                )
                if (applied) {
                    active.listener?.onSessionUpdated(active, isIncremental = false)
                }
            }
        }
    }

    /**
     * Asynchronously persists the authoritative tail window (`<= 40` items) into encrypted
     * `CHAT_TAIL` storage guarded by `EncryptedSnapshotCache.captureWriteGuard(hostTag)`.
     */
    fun persistTailSnapshotAsync(session: WarmSession, force: Boolean = false) {
        if (!session.initialized || session.hydratedFromDiskCache) return
        if (isViewingDeepHistory(session) || session.baselineStaleAfterHistoryExit) return
        val convId = session.conversationId.trim()
        if (convId.isEmpty() || session.items.isEmpty()) return

        val now = System.currentTimeMillis()
        if (!force && now - session.lastTailPersistAtMs < TAIL_PERSIST_THROTTLE_MS) return

        val app = AgyChatApp.instance
        if (app.getActiveHostId() != session.hostId) return
        if (!app.cachePrivacyConfig.isDiskAllowed(session.hostId)) return

        val hostTag = HostTag(session.hostId, app.currentHostEpoch())
        val writeGuard = app.encryptedSnapshotCache.captureWriteGuard(hostTag)
        val totalItems = session.items.size
        val trimmed = totalItems > ChatIncrementalSyncLogic.MAX_PERSISTED_TAIL_ITEMS
        val tailCopy = if (trimmed) {
            session.items.takeLast(ChatIncrementalSyncLogic.MAX_PERSISTED_TAIL_ITEMS)
        } else {
            session.items.toList()
        }
        val payload = CachedChatTailPayload(
            conversationId = convId,
            title = session.title,
            hasMore = session.hasMore || trimmed,
            items = tailCopy,
            provider = session.provider
        )
        session.lastTailPersistAtMs = now
        diskCacheExecutor.execute {
            runCatching {
                ChatIncrementalSyncLogic.persistTailSnapshot(
                    cache = app.encryptedSnapshotCache,
                    hostTag = hostTag,
                    payload = payload,
                    writeGuard = writeGuard
                )
            }
        }
    }

    private fun resolveActiveSession(session: WarmSession): WarmSession {
        var cur = session
        var hops = 0
        while (hops < 4) {
            val next = cur.handedOffTo ?: break
            cur = next
            hops++
        }
        return cur
    }

    private fun scheduleChatReconnect(session: WarmSession, pageSize: Int, statusText: String) {
        session.lastConnStatusText = statusText
        val app = AgyChatApp.instance
        if (session.listener == null || session.hostId != app.getActiveHostId()) return
        session.reconnectRunnable?.let { mainHandler.removeCallbacks(it) }
        session.listener?.onConnectionStatus(statusText)
        val delay = session.retryDelayMs
        session.retryDelayMs = (session.retryDelayMs * 2).coerceAtMost(15_000L)
        val retry = Runnable {
            session.reconnectRunnable = null
            if (session.listener != null && session.hostId == app.getActiveHostId()) {
                ensureConnected(session, pageSize)
            }
        }
        session.reconnectRunnable = retry
        mainHandler.postDelayed(retry, delay)
    }

    private fun ensureConnected(session: WarmSession, pageSize: Int) {
        val app = AgyChatApp.instance
        if (session.ws != null || session.hostId != app.getActiveHostId()) return
        session.wsPageSize = pageSize
        session.reconnectRunnable?.let { mainHandler.removeCallbacks(it) }
        session.reconnectRunnable = null

        if (!session.initialized) {
            session.lastConnStatusText = "正在连接实时流..."
            session.listener?.onConnectionStatus(session.lastConnStatusText)
        }

        val myGen = ++session.wsGeneration
        val myEpoch = app.currentHostEpoch()
        val myHostId = session.hostId
        try {
            session.ws = app.api.openChatWebSocket(
                conversationId = session.conversationId,
                wtPid = session.boundPid,
                limit = pageSize,
                hostTag = HostTag(myHostId, myEpoch),
                listener = object : WebSocketListener() {
                    override fun onOpen(webSocket: WebSocket, response: Response) {
                        if (session.wsGeneration != myGen || app.currentHostEpoch() != myEpoch || app.getActiveHostId() != myHostId) {
                            webSocket.close(1000, "host_switched")
                            return
                        }
                        DiagLogStore.log("WS", "chat WS opened key=${session.key} pid=${session.boundPid}")
                        DiagSyncAgent.ensureConnected(app, "chat_ws_open")
                        mainHandler.post {
                            if (session.wsGeneration != myGen || session.ws !== webSocket) return@post
                            session.wsConnected = true
                            session.lastConnStatusText = ""
                            session.retryDelayMs = 2_000L
                            flushPendingDeletes(session)
                            flushUnsyncedQueue(session)
                            if (session.initialized) {
                                session.listener?.onSessionUpdated(session, isIncremental = true)
                            } else {
                                session.listener?.onConnectionStatus("连接已建立，正在加载消息...")
                            }
                        }
                    }

                    override fun onMessage(webSocket: WebSocket, text: String) {
                        if (session.wsGeneration != myGen || app.currentHostEpoch() != myEpoch) return
                        if (handleWsSendControlFrame(session, text, myEpoch)) return
                        val snap = runCatching { AgyJsonParser.parseChatSnapshot(text) }.getOrNull() ?: return
                        mainHandler.post {
                            if (session.wsGeneration != myGen || session.ws !== webSocket) return@post
                            applySnapshot(session, snap)
                        }
                    }

                    override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                        // Guard BEFORE calling pokeNetwork/recordFailureSnapshot so host-switch teardown is silent.
                        if (session.wsGeneration != myGen || app.currentHostEpoch() != myEpoch || app.getActiveHostId() != myHostId) {
                            return
                        }
                        val code = response?.code ?: 0
                        DiagLogStore.log("WS", "chat WS failure key=${session.key} http=$code err=${t.javaClass.simpleName}: ${t.message}")
                        DiagLogStore.recordFailureSnapshot(app, "chat_ws_failure:$code:${t.message}")
                        app.pokeNetworkAsync()
                        mainHandler.post {
                            if (session.wsGeneration != myGen || session.ws !== webSocket) return@post
                            session.ws = null
                            session.wsConnected = false
                            flushPendingWsSendsToHttp(session)
                            session.lastConnStatusText = "连接断开，重连中..."
                            scheduleChatReconnect(session, pageSize, session.lastConnStatusText)
                        }
                    }

                    override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                        if (session.wsGeneration != myGen || app.currentHostEpoch() != myEpoch) return
                        DiagLogStore.log("WS", "chat WS closed key=${session.key} code=$code reason=$reason")
                        mainHandler.post {
                            if (session.wsGeneration != myGen || session.ws !== webSocket) return@post
                            session.ws = null
                            session.wsConnected = false
                            if (reason == "host_switched" || reason == "idle") {
                                clearPendingWsSends(session)
                            } else {
                                flushPendingWsSendsToHttp(session)
                            }
                            if (reason != "idle" && reason != "host_switched" && reason != "relock_conv") {
                                session.lastConnStatusText = "服务连接已重置，正在重连..."
                                scheduleChatReconnect(session, pageSize, session.lastConnStatusText)
                            }
                        }
                    }
                }
            )
        } catch (t: Throwable) {
            if (session.wsGeneration == myGen && app.currentHostEpoch() == myEpoch) {
                DiagLogStore.log("WS", "chat WS open threw: ${t.message}")
                scheduleChatReconnect(session, pageSize, "连接等待中，正在重试...")
            }
        }
    }

    fun applySnapshot(
        session: WarmSession,
        snap: ChatSnapshot,
        fromReconcile: Boolean = false,
        authoritativeTailReset: Boolean = false
    ) {
        // Terminal closed/exited (boundPid == 0) is NEVER a /clear reset!
        // If this session already has a real conversationId and the server sends an unbound empty frame,
        // transition cleanly to read-only history (boundPid = 0) instead of wiping the chat white.
        if (session.conversationId.isNotBlank() &&
            snap.conversationId.isBlank() &&
            snap.boundPid == 0L
        ) {
            session.boundPid = 0L
            session.runState = "idle"
            session.stateReason = ""
            session.stateSeq = 0L
            session.reviewKind = ""
            session.reviewTargetSeq = 0
            session.pendingQuestion = null
            session.pendingAuthPrompt = null
            session.optimisticRunning = false
            session.runningTasksCount = 0
            session.activeTimers = emptyList()
            session.activeTimersLoaded = false
            session.activeTasks = emptyList()
            session.activeTasksLoaded = false
            session.planSteps = emptyList()
            applyRoundtableStateToSession(session, TabRoundtableState(inRoundtable = false))
            session.roundtableStateSynced = false
            cancelOptimisticReconcile(session)
            for (opt in session.optimisticPrompts) {
                if (opt.status == "sent") {
                    opt.status = "unconfirmed"
                    opt.errorMsg = "终端已退出，未确认收到"
                }
            }
            SessionNotifier.syncStateFromWs(session.hostId, 0L, session.conversationId, "idle")
            session.authoritativeSnapshotSeq++
            session.listener?.onSessionUpdated(session, isIncremental = true)
            return
        }

        // Only a live terminal tab (boundPid > 0) reporting empty convID+items represents a /clear reset.
        val snapCleared = snap.type == "snapshot" &&
            snap.boundPid > 0L &&
            snap.conversationId.isBlank() &&
            snap.items.isEmpty() &&
            snap.totalCount == 0
        val switchedToDifferentConv = session.conversationId.isNotBlank() &&
            ((snap.conversationId.isNotBlank() && snap.conversationId != session.conversationId) || snapCleared)
        if (switchedToDifferentConv) {
            // Preserve the old historical WarmSession intact; hand off to the active UI to switch cleanly.
            val listener = session.listener
            val nextTitle = snap.title.ifBlank { if (snap.conversationId.isBlank()) "新对话" else "" }
            session.boundPid = 0L
            session.optimisticPrompts.clear()
            session.reconciledUserSeqs.clear()
            session.optimisticRunning = false
            cancelOptimisticReconcile(session)
            session.runState = "idle"
            session.stateReason = ""
            session.stateSeq = 0L
            session.reviewKind = ""
            session.reviewTargetSeq = 0
            session.pendingQuestion = null
            session.pendingAuthPrompt = null
            session.pendingQuote = null
            session.runningTasksCount = 0
            session.activeTimers = emptyList()
            session.activeTimersLoaded = false
            session.activeTasks = emptyList()
            session.activeTasksLoaded = false
            session.planSteps = emptyList()
            session.planStepsCollapsed = false
            applyRoundtableStateToSession(session, TabRoundtableState(inRoundtable = false))
            session.roundtableStateSynced = false
            session.historyWindowMode = ""
            session.historyAnchorSeq = 0
            session.historyHasMoreNewer = false
            session.baselineStaleAfterHistoryExit = false
            closeWsInternal(session)
            if (listener != null) {
                session.pendingReplacement = null
                listener.onConversationReplaced(snap.conversationId, nextTitle, snap)
            } else {
                // Deliver immediately on next attach if the swap arrived while ChatActivity was backgrounded.
                session.pendingReplacement = PendingReplacement(snap.conversationId, nextTitle, snap)
            }
            return
        }

        val promotedFromBlank = session.conversationId.isBlank() && snap.conversationId.isNotBlank()
        if (promotedFromBlank) {
            var existingCanonical: WarmSession? = null
            synchronized(sessionsLock) {
                val oldKey = session.key
                val newKey = sessionKey(session.hostId, snap.conversationId, session.boundPid)
                if (oldKey != newKey) {
                    val existing = sessions[newKey]
                    if (existing != null && existing !== session) {
                        // Do NOT clobber an already-cached canonical WarmSession; hand off cleanly instead.
                        if (sessions[oldKey] === session) {
                            sessions.remove(oldKey)
                        }
                        existingCanonical = existing
                    } else {
                        if (sessions[oldKey] === session) {
                            sessions.remove(oldKey)
                        }
                        session.key = newKey
                        sessions[newKey] = session
                    }
                }
            }
            if (existingCanonical != null) {
                val target = existingCanonical!!
                session.handedOffTo = target
                if (snap.boundPid > 0L) {
                    target.boundPid = snap.boundPid
                }
                if (session.pendingDeleteQueueIds.isNotEmpty()) {
                    target.pendingDeleteQueueIds.addAll(session.pendingDeleteQueueIds)
                    session.pendingDeleteQueueIds.clear()
                    persistPendingDeletes(target)
                    persistPendingDeletes(session)
                }
                if (session.queuedPrompts.isNotEmpty()) {
                    val existingIds = target.queuedPrompts.map { it.id }.toHashSet()
                    val toMerge = session.queuedPrompts.filter { existingIds.add(it.id) }
                    if (toMerge.isNotEmpty()) {
                        target.queuedPrompts.addAll(toMerge)
                        persistQueue(target)
                    }
                    session.queuedPrompts.clear()
                    persistQueue(session)
                }
                cancelPendingDraftSync(session)
                if (target.pendingQuote == null && session.pendingQuote != null) {
                    target.pendingQuote = session.pendingQuote
                    session.pendingQuote = null
                }
                if (target.draftText.isEmpty() && session.draftText.isNotEmpty()) {
                    val carried = session.draftText
                    session.draftText = ""
                    session.draftDirty = false
                    persistDraftLocalOnly(session, "", dirty = false, syncedAt = 0L)
                    saveDraft(target, carried, immediateSync = true)
                }
                if (session.draftImageUris.isNotEmpty()) {
                    if (target.draftImageUris.isEmpty()) {
                        saveDraftImages(target, session.draftImageUris.toList())
                    }
                    saveDraftImages(session, emptyList())
                }
                if (session.reconciledUserSeqs.isNotEmpty()) {
                    target.reconciledUserSeqs.addAll(session.reconciledUserSeqs)
                    session.reconciledUserSeqs.clear()
                }
                if (session.optimisticPrompts.isNotEmpty()) {
                    val existingOptIds = target.optimisticPrompts.map { it.id }.toHashSet()
                    session.optimisticPrompts.filter { existingOptIds.add(it.id) }
                        .forEach { opt ->
                            if (target.initialized) {
                                val calibrated = OptimisticPromptReconciler.calibrateBaselineSeq(opt, target.items)
                                if (!opt.baselineKnown || opt.baselineLastSeq < calibrated) {
                                    opt.baselineLastSeq = calibrated
                                    opt.baselineKnown = true
                                }
                            } else {
                                opt.baselineKnown = false
                                opt.baselineLastSeq = -1
                            }
                            target.optimisticPrompts.add(opt)
                        }
                    session.optimisticPrompts.clear()
                }
                val listener = session.listener
                val nextTitle = snap.title.ifBlank { target.title }
                closeWsInternal(session)
                if (listener != null) {
                    session.pendingReplacement = null
                    listener.onConversationReplaced(snap.conversationId, nextTitle, snap)
                } else {
                    session.pendingReplacement = PendingReplacement(snap.conversationId, nextTitle, snap)
                }
                return
            }

            session.conversationId = snap.conversationId
            if (session.draftText.isNotEmpty()) {
                session.draftSeq++
                session.draftDirty = true
                persistDraftLocalOnly(session, session.draftText, dirty = true)
                scheduleDraftServerSync(session, immediate = true)
            }
            if (session.draftImageUris.isNotEmpty()) {
                saveDraftImages(session, session.draftImageUris.toList())
            }
            if (session.queuedPrompts.isEmpty()) {
                val persisted = loadQueuedFor(snap.conversationId, session.boundPid, session.hostId)
                if (persisted.isNotEmpty()) session.queuedPrompts.addAll(persisted)
            } else {
                persistQueue(session)
            }
        } else if (snap.conversationId.isNotBlank()) {
            session.conversationId = snap.conversationId
        }
        val needsRelockWs = promotedFromBlank && session.ws != null
        // Always accept authoritative boundPid including 0 (terminal closed -> read-only history).
        if (snap.boundPid >= 0L) {
            session.boundPid = snap.boundPid
        }
        if (snap.provider.isNotBlank()) {
            session.provider = snap.provider
        }
        if (snap.title.isNotBlank()) {
            session.title = snap.title
        }
        if (!snapCleared && (snap.type == "snapshot" || snap.type == "tail")) {
            val rmCid = session.conversationId.trim()
            if (rmCid.isNotEmpty() && !rmCid.startsWith("astudio:") && session.hostId == AgyChatApp.instance.getActiveHostId()) {
                AgyChatApp.instance.api.putCachedResumeMeta(session.hostId, rmCid, snap.resumeMeta())
            }
        }
        if (snap.hasAliasField) {
            val aliasChanged = session.alias != snap.alias || !session.aliasSynced
            session.alias = snap.alias
            session.aliasSynced = true
            if (aliasChanged && !snapCleared && (session.conversationId.isNotBlank() || session.boundPid > 0L)) {
                syncSessionAliasAcrossCaches(
                    hostId = session.hostId,
                    conversationId = session.conversationId,
                    wtPid = session.boundPid,
                    alias = snap.alias,
                    notifyListener = false
                )
            }
        }
        if (snap.hasRoleField) {
            val roleChanged = session.role != snap.role || !session.roleSynced
            session.role = snap.role
            session.roleSynced = true
            if (roleChanged && !snapCleared && (session.conversationId.isNotBlank() || session.boundPid > 0L)) {
                syncSessionRoleAcrossCaches(
                    hostId = session.hostId,
                    conversationId = session.conversationId,
                    wtPid = session.boundPid,
                    role = snap.role,
                    notifyListener = false
                )
            }
        }
        if (snap.hasTeamField) {
            val teamChanged = session.team != snap.team || !session.teamSynced
            session.team = snap.team
            session.teamSynced = true
            if (teamChanged && !snapCleared && (session.conversationId.isNotBlank() || session.boundPid > 0L)) {
                val cached = cachedConversationsByHost[session.hostId]
                if (cached != null) {
                    val cid = session.conversationId.trim()
                    val pid = session.boundPid
                    var changed = false
                    val updatedTabs = cached.tabs.map { t ->
                        val match = (cid.isNotEmpty() && t.conversationId == cid) || (pid > 0L && t.wtPid == pid)
                        if (match && t.team != snap.team) {
                            changed = true
                            t.copy(team = snap.team)
                        } else {
                            t
                        }
                    }
                    if (changed) {
                        cachedConversationsByHost[session.hostId] = cached.copy(tabs = updatedTabs)
                    }
                }
            }
        }
        if (snap.hasFedExposureField) {
            val expChanged = session.fedExposure != snap.fedExposure || !session.fedExposureSynced
            session.fedExposure = snap.fedExposure
            session.fedExposureSynced = true
            if (expChanged && !snapCleared && (session.conversationId.isNotBlank() || session.boundPid > 0L)) {
                val cached = cachedConversationsByHost[session.hostId]
                if (cached != null) {
                    val cid = session.conversationId.trim()
                    val pid = session.boundPid
                    var changed = false
                    val updatedTabs = cached.tabs.map { t ->
                        val match = (cid.isNotEmpty() && t.conversationId == cid) || (pid > 0L && t.wtPid == pid)
                        if (match && t.fedExposure != snap.fedExposure) {
                            changed = true
                            t.copy(fedExposure = snap.fedExposure)
                        } else t
                    }
                    if (changed) {
                        cachedConversationsByHost[session.hostId] = cached.copy(tabs = updatedTabs)
                    }
                }
            }
        }
        if (snap.hasActiveFedTurnField) {
            val turnChanged = session.activeFedTurn != snap.activeFedTurn || !session.activeFedTurnSynced
            session.activeFedTurn = snap.activeFedTurn
            session.activeFedTurnSynced = true
            if (turnChanged && !snapCleared && (session.conversationId.isNotBlank() || session.boundPid > 0L)) {
                val cached = cachedConversationsByHost[session.hostId]
                if (cached != null) {
                    val cid = session.conversationId.trim()
                    val pid = session.boundPid
                    var changed = false
                    val updatedTabs = cached.tabs.map { t ->
                        val match = (cid.isNotEmpty() && t.conversationId == cid) || (pid > 0L && t.wtPid == pid)
                        if (match && t.activeFedTurn != snap.activeFedTurn) {
                            changed = true
                            t.copy(activeFedTurn = snap.activeFedTurn)
                        } else t
                    }
                    if (changed) {
                        cachedConversationsByHost[session.hostId] = cached.copy(tabs = updatedTabs)
                    }
                }
            }
        }
        if (snap.hasRoundtableStateField) {
            val nextRtState = if (snapCleared) TabRoundtableState(inRoundtable = false) else snap.roundtableState()
            val rtChanged = applyRoundtableStateToSession(session, nextRtState) || !session.roundtableStateSynced
            session.roundtableStateSynced = true
            if (rtChanged && !snapCleared && (session.conversationId.isNotBlank() || session.boundPid > 0L)) {
                val cached = cachedConversationsByHost[session.hostId]
                if (cached != null) {
                    val cid = session.conversationId.trim()
                    val pid = session.boundPid
                    var changed = false
                    val updatedTabs = cached.tabs.map { t ->
                        val match = (cid.isNotEmpty() && t.conversationId == cid) || (pid > 0L && t.wtPid == pid)
                        if (match && t.roundtableState() != nextRtState) {
                            changed = true
                            val effIn = nextRtState.inRoundtable && nextRtState.activeRoundtableId.isNotBlank()
                            t.copy(
                                inRoundtable = effIn,
                                activeRoundtableId = if (effIn) nextRtState.activeRoundtableId else "",
                                activeRoundtableCount = if (effIn) nextRtState.activeRoundtableCount else 0,
                                roundtableTopic = if (effIn) nextRtState.roundtableTopic else "",
                                roundtableRound = if (effIn) nextRtState.roundtableRound else 0,
                                roundtableMaxRounds = if (effIn) nextRtState.roundtableMaxRounds else 0,
                                roundtablePhase = if (effIn) nextRtState.roundtablePhase else "",
                                roundtableSeatState = if (effIn) nextRtState.roundtableSeatState else ""
                            )
                        } else t
                    }
                    if (changed) {
                        cachedConversationsByHost[session.hostId] = cached.copy(tabs = updatedTabs)
                    }
                }
            }
        } else if (snapCleared) {
            applyRoundtableStateToSession(session, TabRoundtableState(inRoundtable = false))
            session.roundtableStateSynced = false
        }
        val wasInitialized = session.initialized
        val wasResyncing = session.needsStateResync
        val prevRunState = session.runState
        val wasOptimisticOnlyRunning = session.optimisticRunning
        val prevPendingQuestion = session.pendingQuestion
        val prevPendingAuth = session.pendingAuthPrompt
        session.runState = snap.runState
        session.mainRunState = snap.effectiveMainRunState()
        session.waitingTimers = snap.waitingTimers
        session.hasPendingAuth = snap.hasPendingAuth
        session.stateReason = if (snapCleared) "" else snap.stateReason
        if (snapCleared) {
            session.stateSeq = 0L
            session.reviewKind = ""
            session.reviewTargetSeq = 0
        } else {
            if (snap.stateSeq > 0L) {
                session.stateSeq = snap.stateSeq
            }
            if (snap.runState == SessionStateHelper.STATE_NEEDS_REVIEW) {
                val normReview = AgyJsonParser.normalizeReviewMeta(snap.runState, snap.reviewKind, snap.reviewTargetSeq)
                session.reviewKind = normReview.reviewKind
                session.reviewTargetSeq = normReview.reviewTargetSeq
            } else {
                session.reviewKind = ""
                session.reviewTargetSeq = 0
            }
        }
        session.optimisticRunning = false
        session.pendingQuestion = snap.pendingQuestion
        session.pendingAuthPrompt = snap.pendingAuthPrompt
        session.runningSubagentsCount = snap.runningSubagentsCount
        if (snap.type == "snapshot") {
            session.needsStateResync = false
        }
        SessionNotifier.syncStateFromWs(session.hostId, session.boundPid, session.conversationId, snap.runState)
        if (session.conversationId.isNotBlank() || session.boundPid > 0L) {
            syncSessionStateAcrossCaches(
                hostId = session.hostId,
                conversationId = session.conversationId,
                wtPid = session.boundPid,
                runState = session.runState,
                stateReason = session.stateReason,
                stateSeq = session.stateSeq,
                reviewKind = session.reviewKind,
                reviewTargetSeq = session.reviewTargetSeq
            )
        }
        if (wasInitialized && !wasResyncing && !snapCleared && !promotedFromBlank) {
            val sKey = baseSessionKey(session.conversationId, session.boundPid)
            val app = AgyChatApp.instance
            val enteringOrExitingWaiting = snap.runState == SessionStateHelper.STATE_WAITING ||
                (prevRunState == SessionStateHelper.STATE_WAITING &&
                    (snap.runState == SessionStateHelper.STATE_IDLE || snap.runState == SessionStateHelper.STATE_RUNNING))
            if (!enteringOrExitingWaiting) {
                when {
                    (prevRunState != "needs_review" && snap.runState == "needs_review") ||
                        (prevPendingQuestion == null && snap.pendingQuestion != null) ||
                        (prevPendingAuth == null && snap.pendingAuthPrompt != null) -> {
                        SoundEffectManager.onSessionEvent(app, session.hostId, sKey, SoundEffectManager.CAT_INPUT_REQUIRED)
                    }
                    prevRunState != "error" && snap.runState == "error" -> {
                        SoundEffectManager.onSessionEvent(app, session.hostId, sKey, SoundEffectManager.CAT_ERROR)
                    }
                    prevRunState == "running" && !wasOptimisticOnlyRunning && snap.runState == "idle" -> {
                        SoundEffectManager.onSessionEvent(app, session.hostId, sKey, SoundEffectManager.CAT_COMPLETE)
                    }
                    prevRunState != "running" && snap.runState == "running" -> {
                        SoundEffectManager.onSessionEvent(app, session.hostId, sKey, SoundEffectManager.CAT_ACKNOWLEDGE)
                    }
                }
            }
        }
        if (snapCleared) {
            session.contextStats = null
            session.expandedToolIds.clear()
            session.expandedThinkingIds.clear()
            session.expandedRoundtableMsgIds.clear()
            session.reconciledUserSeqs.clear()
            // Intentionally preserve optimisticPrompts here: snapCleared on a non-blank conversation
            // already took the switchedToDifferentConv branch above, so reaching here means a brand-new
            // blank tab received an initial/late empty snapshot before the transcript appeared on disk.
        } else if (snap.context != null && (snap.context.contextUsed > 0 || snap.context.totalSteps > 0)) {
            session.contextStats = snap.context
        }
        session.runningTasksCount = snap.runningTasksCount
        if (snap.hasActiveTimers) {
            session.activeTimers = snap.activeTimers
            session.activeTimersLoaded = true
        } else if (snapCleared) {
            session.activeTimers = emptyList()
            session.activeTimersLoaded = false
        }
        if (snap.hasActiveTasks) {
            session.activeTasks = snap.activeTasks
            session.activeTasksLoaded = true
        } else if (snapCleared) {
            session.activeTasks = emptyList()
            session.activeTasksLoaded = false
        }
        if (snap.hasPlanSteps) {
            session.planSteps = snap.planSteps
        } else if (snapCleared) {
            session.planSteps = emptyList()
        }

        if (snapCleared || promotedFromBlank) {
            session.historyWindowMode = ""
            session.historyAnchorSeq = 0
            session.historyHasMoreNewer = false
            session.baselineStaleAfterHistoryExit = false
        }
        val preserveDeepHistory = isViewingDeepHistory(session) && !snapCleared && !promotedFromBlank
        val awaitingAuthoritativeTail = session.baselineStaleAfterHistoryExit &&
            !authoritativeTailReset &&
            !snapCleared &&
            !promotedFromBlank
        val incremental = ChatIncrementalSyncLogic.applyNetworkSnapshotItems(
            session = session,
            snap = snap,
            fromReconcile = fromReconcile,
            authoritativeTailReset = authoritativeTailReset,
            promotedFromBlank = promotedFromBlank,
            snapCleared = snapCleared
        )
        if (!preserveDeepHistory && !awaitingAuthoritativeTail && !snapCleared &&
            session.initialized && session.items.isNotEmpty()
        ) {
            val forcePersist = !wasInitialized ||
                snap.type == "snapshot" ||
                snap.incremental ||
                snap.fullResetRequired ||
                snap.runState != "running"
            persistTailSnapshotAsync(session, force = forcePersist)
        }

        if (snap.hasServerDraft) {
            session.serverDraftSupported = true
            if (session.draftDirty) {
                if (session.pendingDraftSyncRunnable == null && !session.flushingDraft) {
                    scheduleDraftServerSync(session, immediate = true)
                }
            } else {
                val remoteText = snap.draftText
                val remoteAt = snap.draftUpdatedAt
                when {
                    // Strictly monotonic server timestamp: prevents in-flight stale WS/HTTP frames
                    // from resurrecting a draft the user just cleared or sent, while supporting
                    // cross-device clear tombstones (remoteText == "" with remoteAt > serverDraftUpdatedAt).
                    remoteAt > session.serverDraftUpdatedAt -> {
                        session.serverDraftUpdatedAt = remoteAt
                        if (session.draftText != remoteText) {
                            session.draftText = remoteText
                            session.pendingRemoteDraftSync = true
                        }
                        persistDraftLocalOnly(session, session.draftText, dirty = false, syncedAt = remoteAt)
                    }
                    remoteAt == 0L && remoteText.isEmpty() && session.draftText.isNotEmpty() && session.serverDraftUpdatedAt == 0L -> {
                        // Legacy local draft from before PC server persisted drafts: push up once.
                        session.draftDirty = true
                        persistDraftLocalOnly(session, session.draftText, dirty = true, syncedAt = 0L)
                        scheduleDraftServerSync(session, immediate = true)
                    }
                }
            }
        }

        // Re-lock WebSocket onto the newly assigned conversation_id AFTER boundPid & initialized
        // are updated, so reconnect uses authoritative state and never flashes a loading warning.
        if (needsRelockWs && session.ws != null) {
            val oldWs = session.ws
            session.wsGeneration++
            session.ws = null
            session.wsConnected = false
            runCatching { oldWs?.close(1000, "relock_conv") }
            if (session.listener != null) {
                ensureConnected(session, session.wsPageSize)
            }
        }

        if (session.initialized &&
            !session.baselineStaleAfterHistoryExit &&
            (session.conversationId.isNotBlank() || session.items.isNotEmpty()) &&
            session.optimisticPrompts.isNotEmpty()
        ) {
            for (opt in session.optimisticPrompts) {
                if (!opt.baselineKnown) {
                    opt.baselineLastSeq = OptimisticPromptReconciler.calibrateBaselineSeq(opt, session.items)
                    opt.baselineKnown = true
                }
            }
        }

        reconcileOptimisticLocked(session, snap.runState, System.currentTimeMillis())

        if (snap.queueStatus != null) {
            val activeRun = snap.runState == "running" ||
                snap.runState == "needs_review" ||
                snap.runState == "waiting"
            session.inProgressPrompt = if (activeRun) snap.queueStatus.inProgress else null
        } else if (snap.runState == "idle" || snap.runState == "error") {
            session.inProgressPrompt = null
        }

        if (snap.queuedPrompts != null) {
            session.serverQueueSupported = true
            // Prune tombstones that are already absent from the server's authoritative queue
            // (when no in-flight enqueue could re-add them).
            if (session.pendingDeleteQueueIds.isNotEmpty() && !session.flushingUnsyncedQueue) {
                val serverIds = snap.queuedPrompts.map { it.id }.toHashSet()
                val stillOnServer = session.pendingDeleteQueueIds.filter { serverIds.contains(it) }
                if (stillOnServer.size != session.pendingDeleteQueueIds.size) {
                    session.pendingDeleteQueueIds.clear()
                    session.pendingDeleteQueueIds.addAll(stillOnServer)
                    persistPendingDeletes(session)
                }
                if (session.pendingDeleteQueueIds.isNotEmpty()) {
                    flushPendingDeletes(session)
                }
            }
            reconcileServerQueueLocked(session, snap.queuedPrompts)
            if (session.queuedPrompts.any { !it.syncedToServer }) {
                flushUnsyncedQueue(session)
            }
        }

        maybeAutoDispatchQueue(session)
        session.authoritativeSnapshotSeq++
        session.listener?.onSessionUpdated(session, isIncremental = incremental)
    }

    private fun closeWsInternal(session: WarmSession) {
        session.wsGeneration++
        session.needsStateResync = true
        session.idleCloseRunnable?.let { mainHandler.removeCallbacks(it) }
        session.idleCloseRunnable = null
        session.reconnectRunnable?.let { mainHandler.removeCallbacks(it) }
        session.reconnectRunnable = null
        cancelOptimisticReconcile(session)
        clearPendingWsSends(session)
        session.optimisticReconcileRetries = 0
        val old = session.ws
        session.ws = null
        session.wsConnected = false
        old?.close(1000, "host_switched")
    }
}
