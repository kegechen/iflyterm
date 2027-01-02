package io.qzz.ifly.agychat

import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.InsetDrawable
import android.graphics.drawable.RippleDrawable
import android.text.TextUtils
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.CheckBox
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.HorizontalScrollView
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import io.qzz.ifly.agychat.cache.EncryptedSnapshotCache
import io.qzz.ifly.agychat.cache.SnapshotNamespace
import io.qzz.ifly.agychat.cache.SnapshotWriteGuard
import io.qzz.ifly.agychat.data.AgyTabSummary
import io.qzz.ifly.agychat.data.ChatSessionStore
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.IOException

/**
 * Pure-JVM encrypted snapshot cache binary codec & lifecycle helper for finished roundtables
 * ([SnapshotNamespace.ROUNDTABLE_FINISHED]).
 *
 * HARD RED-LINES:
 * - ONLY terminal states (`DONE` / `STOPPED`, verified via [EncryptedSnapshotCache.isRoundtableFinishedState])
 *   may be written to disk; `RUNNING` / `CONVERGING` / `TIMED_OUT` are strictly rejected.
 * - Zero `org.json.*`, `AgyJsonParser`, or Android runtime dependencies: encodes/decodes via
 *   pure-JVM length-prefixed UTF-8 `DataOutputStream` / `DataInputStream` (no `writeUTF` 64KB cap).
 * - Every mutation (`/interject`, `/retry`, `/next`, `/converge`, `/stop`, delete) MUST call [invalidate].
 */
internal object RoundtableSnapshotCacheLogic {
    const val SNAPSHOT_SCHEMA_VERSION: Int = 1

    private const val CODEC_MAGIC = 0x49465254 // "IFRT"
    private const val CODEC_VERSION = 1
    private const val MAX_DECODE_LIST = 2048
    private const val MAX_DECODE_STRING_BYTES = 2 * 1024 * 1024

    fun buildSnapshotKey(roundtableId: String): String = roundtableId.trim()

    fun tryReadFinishedSnapshot(
        snapshotCache: EncryptedSnapshotCache,
        hostTag: HostTag,
        roundtableId: String
    ): Wave3AndroidLogic.RoundtableRecord? {
        val key = buildSnapshotKey(roundtableId)
        if (key.isEmpty()) return null
        val snap = snapshotCache.get(
            hostTag = hostTag,
            namespace = SnapshotNamespace.ROUNDTABLE_FINISHED,
            key = key,
            expectedSchemaVersion = SNAPSHOT_SCHEMA_VERSION
        ) ?: return null
        val record = decodeRecordBytes(snap.payloadBytes)
        if (record == null || !EncryptedSnapshotCache.isRoundtableFinishedState(record.status)) {
            snapshotCache.remove(hostTag, SnapshotNamespace.ROUNDTABLE_FINISHED, key)
            return null
        }
        return record
    }

    fun saveIfFinished(
        snapshotCache: EncryptedSnapshotCache,
        hostTag: HostTag,
        rt: Wave3AndroidLogic.RoundtableRecord,
        writeGuard: SnapshotWriteGuard? = null
    ): Boolean {
        val key = buildSnapshotKey(rt.roundtableId)
        if (key.isEmpty()) return false
        if (!EncryptedSnapshotCache.isRoundtableFinishedState(rt.status)) {
            return false
        }
        if (rt.messages.isEmpty() && rt.summaryCard == null && rt.seats.isEmpty()) {
            return false
        }
        val payloadBytes = encodeRecordBytes(rt)
        return snapshotCache.putBytes(
            hostTag = hostTag,
            namespace = SnapshotNamespace.ROUNDTABLE_FINISHED,
            key = key,
            payloadBytes = payloadBytes,
            schemaVersion = SNAPSHOT_SCHEMA_VERSION,
            writeGuard = writeGuard
        )
    }

    /**
     * Synchronizes disk snapshot after receiving an authoritative server [RoundtableRecord]:
     * - Persists when terminal (`DONE`/`STOPPED`);
     * - Actively invalidates any previous snapshot if the server record is non-terminal.
     */
    fun syncAfterServerFetch(
        snapshotCache: EncryptedSnapshotCache,
        hostTag: HostTag,
        rt: Wave3AndroidLogic.RoundtableRecord,
        writeGuard: SnapshotWriteGuard? = null
    ): Boolean {
        val key = buildSnapshotKey(rt.roundtableId)
        if (key.isEmpty()) return false
        return if (EncryptedSnapshotCache.isRoundtableFinishedState(rt.status)) {
            saveIfFinished(snapshotCache, hostTag, rt, writeGuard)
        } else {
            invalidate(snapshotCache, hostTag, key)
            false
        }
    }

    fun invalidate(
        snapshotCache: EncryptedSnapshotCache,
        hostTag: HostTag,
        roundtableId: String
    ): Boolean {
        val key = buildSnapshotKey(roundtableId)
        if (key.isEmpty()) return false
        return snapshotCache.remove(hostTag, SnapshotNamespace.ROUNDTABLE_FINISHED, key)
    }

    fun encodeRecordBytes(rt: Wave3AndroidLogic.RoundtableRecord): ByteArray {
        val baos = ByteArrayOutputStream(2048)
        val dos = DataOutputStream(baos)
        dos.writeInt(CODEC_MAGIC)
        dos.writeInt(CODEC_VERSION)
        writeStr(dos, rt.roundtableId)
        writeStr(dos, rt.topic)
        writeStr(dos, rt.mode)
        writeStr(dos, rt.status)
        writeStr(dos, rt.roundPhase)
        dos.writeInt(rt.currentRound)
        dos.writeInt(rt.maxRounds)
        dos.writeBoolean(rt.autoAdvance)
        dos.writeBoolean(rt.autoConverge)
        dos.writeInt(rt.interjectCount)
        dos.writeLong(rt.eventSeq)
        dos.writeInt(rt.roundTimeoutSec)
        dos.writeLong(rt.roundDeadlineMs)
        dos.writeLong(rt.createdAtMs)
        dos.writeLong(rt.updatedAtMs)
        dos.writeInt(rt.schemaVersion)
        writeStrList(dos, rt.speakQueue)
        writeStr(dos, rt.activeSpeakerSeatId)
        dos.writeLong(rt.speakPacingMs)
        dos.writeInt(rt.voteProposals.size)
        for (p in rt.voteProposals) {
            writeStr(dos, p.proposalId)
            writeStr(dos, p.title)
            writeStr(dos, p.summary)
        }
        dos.writeInt(rt.messageCount)
        writeStr(dos, rt.latestMessagePreview)
        dos.writeInt(rt.noteInterjectCount)
        dos.writeInt(rt.seats.size)
        for (s in rt.seats) {
            writeSeat(dos, s)
        }
        dos.writeInt(rt.messages.size)
        for (m in rt.messages) {
            writeMessage(dos, m)
        }
        val sc = rt.summaryCard
        if (sc != null) {
            dos.writeBoolean(true)
            writeSummaryCard(dos, sc)
        } else {
            dos.writeBoolean(false)
        }
        dos.flush()
        return baos.toByteArray()
    }

    fun decodeRecordBytes(bytes: ByteArray): Wave3AndroidLogic.RoundtableRecord? {
        if (bytes.size < 8) return null
        return try {
            val dis = DataInputStream(ByteArrayInputStream(bytes))
            if (dis.readInt() != CODEC_MAGIC) return null
            if (dis.readInt() != CODEC_VERSION) return null
            val roundtableId = readStr(dis)
            if (roundtableId.isBlank()) return null
            val topic = readStr(dis)
            val mode = readStr(dis)
            val status = readStr(dis)
            val roundPhase = readStr(dis)
            val currentRound = dis.readInt()
            val maxRounds = dis.readInt()
            val autoAdvance = dis.readBoolean()
            val autoConverge = dis.readBoolean()
            val interjectCount = dis.readInt()
            val eventSeq = dis.readLong()
            val roundTimeoutSec = dis.readInt()
            val roundDeadlineMs = dis.readLong()
            val createdAtMs = dis.readLong()
            val updatedAtMs = dis.readLong()
            val schemaVersion = dis.readInt()
            val speakQueue = readStrList(dis)
            val activeSpeakerSeatId = readStr(dis)
            val speakPacingMs = dis.readLong()
            val proposalCount = readListLen(dis)
            val voteProposals = ArrayList<Wave3AndroidLogic.RoundtableVoteProposal>(proposalCount)
            repeat(proposalCount) {
                voteProposals.add(
                    Wave3AndroidLogic.RoundtableVoteProposal(
                        proposalId = readStr(dis),
                        title = readStr(dis),
                        summary = readStr(dis)
                    )
                )
            }
            val messageCount = dis.readInt()
            val latestMessagePreview = readStr(dis)
            val noteInterjectCount = dis.readInt()
            val seatCount = readListLen(dis)
            val seats = ArrayList<Wave3AndroidLogic.RoundtableSeat>(seatCount)
            repeat(seatCount) {
                seats.add(readSeat(dis))
            }
            val msgCount = readListLen(dis)
            val messages = ArrayList<Wave3AndroidLogic.RoundtableMessage>(msgCount)
            repeat(msgCount) {
                messages.add(readMessage(dis))
            }
            val summaryCard = if (dis.readBoolean()) readSummaryCard(dis) else null
            Wave3AndroidLogic.RoundtableRecord(
                roundtableId = roundtableId,
                topic = topic,
                mode = mode,
                status = status,
                roundPhase = roundPhase,
                currentRound = currentRound,
                maxRounds = maxRounds,
                autoAdvance = autoAdvance,
                autoConverge = autoConverge,
                interjectCount = interjectCount,
                eventSeq = eventSeq,
                roundTimeoutSec = roundTimeoutSec,
                roundDeadlineMs = roundDeadlineMs,
                createdAtMs = createdAtMs,
                updatedAtMs = updatedAtMs,
                seats = seats,
                messages = messages,
                summaryCard = summaryCard,
                schemaVersion = schemaVersion,
                speakQueue = speakQueue,
                activeSpeakerSeatId = activeSpeakerSeatId,
                speakPacingMs = speakPacingMs,
                voteProposals = voteProposals,
                messageCount = messageCount,
                latestMessagePreview = latestMessagePreview,
                noteInterjectCount = noteInterjectCount
            )
        } catch (_: Throwable) {
            null
        }
    }

    private fun writeSeat(dos: DataOutputStream, s: Wave3AndroidLogic.RoundtableSeat) {
        writeStr(dos, s.seatId)
        dos.writeLong(s.wtPid)
        writeStr(dos, s.conversationId)
        writeStr(dos, s.shortCode)
        writeStr(dos, s.alias)
        writeStr(dos, s.roleBadge)
        writeStr(dos, s.colorSlot)
        writeStr(dos, s.provider)
        writeStr(dos, s.hostHandle)
        writeStr(dos, s.state)
        writeStr(dos, s.errorReason)
        writeStr(dos, s.lastReqId)
        dos.writeInt(s.replyCount)
        dos.writeInt(s.retryCount)
        dos.writeInt(s.queuePosition)
        dos.writeLong(s.thinkingStartedAtMs)
        dos.writeLong(s.thoughtCompletedAtMs)
        dos.writeLong(s.spokenAtMs)
        dos.writeLong(s.thinkingDurationMs)
        dos.writeInt(s.speakOrder)
    }

    private fun readSeat(dis: DataInputStream): Wave3AndroidLogic.RoundtableSeat {
        return Wave3AndroidLogic.RoundtableSeat(
            seatId = readStr(dis),
            wtPid = dis.readLong(),
            conversationId = readStr(dis),
            shortCode = readStr(dis),
            alias = readStr(dis),
            roleBadge = readStr(dis),
            colorSlot = readStr(dis),
            provider = readStr(dis),
            hostHandle = readStr(dis),
            state = readStr(dis),
            errorReason = readStr(dis),
            lastReqId = readStr(dis),
            replyCount = dis.readInt(),
            retryCount = dis.readInt(),
            queuePosition = dis.readInt(),
            thinkingStartedAtMs = dis.readLong(),
            thoughtCompletedAtMs = dis.readLong(),
            spokenAtMs = dis.readLong(),
            thinkingDurationMs = dis.readLong(),
            speakOrder = dis.readInt()
        )
    }

    private fun writeMessage(dos: DataOutputStream, m: Wave3AndroidLogic.RoundtableMessage) {
        writeStr(dos, m.msgId)
        dos.writeInt(m.round)
        writeStr(dos, m.seatId)
        writeStr(dos, m.alias)
        writeStr(dos, m.roleBadge)
        writeStr(dos, m.colorSlot)
        writeStr(dos, m.kind)
        writeStr(dos, m.content)
        writeStr(dos, m.reqId)
        dos.writeLong(m.createdAtMs)
        writeStr(dos, m.stance)
        dos.writeInt(m.speakOrder)
        dos.writeLong(m.thoughtCompletedAtMs)
        dos.writeLong(m.spokenAtMs)
        dos.writeLong(m.thinkingDurationMs)
        writeStr(dos, m.finalThought)
        val sec = m.structuredSections
        if (sec != null) {
            dos.writeBoolean(true)
            writeStrList(dos, sec.agrees)
            writeStrList(dos, sec.disagrees)
            writeStrList(dos, sec.additions)
        } else {
            dos.writeBoolean(false)
        }
        dos.writeInt(m.stances.size)
        for (st in m.stances) {
            writeStr(dos, st.targetSeat)
            writeStr(dos, st.position)
            writeStr(dos, st.reason)
        }
        dos.writeInt(m.votes.size)
        for (v in m.votes) {
            writeStr(dos, v.proposalId)
            writeStr(dos, v.title)
            writeStr(dos, v.choice)
            writeStr(dos, v.rawStance)
            writeStr(dos, v.reason)
        }
    }

    private fun readMessage(dis: DataInputStream): Wave3AndroidLogic.RoundtableMessage {
        val msgId = readStr(dis)
        val round = dis.readInt()
        val seatId = readStr(dis)
        val alias = readStr(dis)
        val roleBadge = readStr(dis)
        val colorSlot = readStr(dis)
        val kind = readStr(dis)
        val content = readStr(dis)
        val reqId = readStr(dis)
        val createdAtMs = dis.readLong()
        val stance = readStr(dis)
        val speakOrder = dis.readInt()
        val thoughtCompletedAtMs = dis.readLong()
        val spokenAtMs = dis.readLong()
        val thinkingDurationMs = dis.readLong()
        val finalThought = readStr(dis)
        val structuredSections = if (dis.readBoolean()) {
            Wave3AndroidLogic.RoundtableDebateSections(
                agrees = readStrList(dis),
                disagrees = readStrList(dis),
                additions = readStrList(dis)
            )
        } else {
            null
        }
        val stanceCount = readListLen(dis)
        val stances = ArrayList<Wave3AndroidLogic.RoundtableStance>(stanceCount)
        repeat(stanceCount) {
            stances.add(
                Wave3AndroidLogic.RoundtableStance(
                    targetSeat = readStr(dis),
                    position = readStr(dis),
                    reason = readStr(dis)
                )
            )
        }
        val voteCount = readListLen(dis)
        val votes = ArrayList<Wave3AndroidLogic.RoundtableVote>(voteCount)
        repeat(voteCount) {
            votes.add(
                Wave3AndroidLogic.RoundtableVote(
                    proposalId = readStr(dis),
                    title = readStr(dis),
                    choice = readStr(dis),
                    rawStance = readStr(dis),
                    reason = readStr(dis)
                )
            )
        }
        return Wave3AndroidLogic.RoundtableMessage(
            msgId = msgId,
            round = round,
            seatId = seatId,
            alias = alias,
            roleBadge = roleBadge,
            colorSlot = colorSlot,
            kind = kind,
            content = content,
            reqId = reqId,
            createdAtMs = createdAtMs,
            structuredSections = structuredSections,
            stance = stance,
            speakOrder = speakOrder,
            thoughtCompletedAtMs = thoughtCompletedAtMs,
            spokenAtMs = spokenAtMs,
            thinkingDurationMs = thinkingDurationMs,
            stances = stances,
            finalThought = finalThought,
            votes = votes
        )
    }

    private fun writeSummaryCard(dos: DataOutputStream, sc: Wave3AndroidLogic.RoundtableSummaryCard) {
        writeStrList(dos, sc.consensus)
        dos.writeInt(sc.divergences.size)
        for (d in sc.divergences) {
            writeStr(dos, d.point)
            writePositions(dos, d.positions)
        }
        dos.writeInt(sc.dissents.size)
        for (ds in sc.dissents) {
            writeStr(dos, ds.seat)
            writeStr(dos, ds.colorSlot)
            writeStr(dos, ds.point)
            writeStr(dos, ds.reason)
        }
        writeStrList(dos, sc.decisionsNeeded)
        writeStr(dos, sc.recommendedNextAction)
        writeStr(dos, sc.generatedBy)
        writeVoteTallies(dos, sc.voteTally)
        writeVoteTallies(dos, sc.agreedItems)
        writeVoteTallies(dos, sc.disputedItems)
        writeVoteTallies(dos, sc.rejectedItems)
    }

    private fun readSummaryCard(dis: DataInputStream): Wave3AndroidLogic.RoundtableSummaryCard {
        val consensus = readStrList(dis)
        val divCount = readListLen(dis)
        val divergences = ArrayList<Wave3AndroidLogic.RoundtableDivergence>(divCount)
        repeat(divCount) {
            divergences.add(
                Wave3AndroidLogic.RoundtableDivergence(
                    point = readStr(dis),
                    positions = readPositions(dis)
                )
            )
        }
        val disCount = readListLen(dis)
        val dissents = ArrayList<Wave3AndroidLogic.RoundtableDissent>(disCount)
        repeat(disCount) {
            dissents.add(
                Wave3AndroidLogic.RoundtableDissent(
                    seat = readStr(dis),
                    colorSlot = readStr(dis),
                    point = readStr(dis),
                    reason = readStr(dis)
                )
            )
        }
        val decisionsNeeded = readStrList(dis)
        val recommendedNextAction = readStr(dis)
        val generatedBy = readStr(dis)
        val voteTally = readVoteTallies(dis)
        val agreedItems = readVoteTallies(dis)
        val disputedItems = readVoteTallies(dis)
        val rejectedItems = readVoteTallies(dis)
        return Wave3AndroidLogic.RoundtableSummaryCard(
            consensus = consensus,
            divergences = divergences,
            dissents = dissents,
            decisionsNeeded = decisionsNeeded,
            recommendedNextAction = recommendedNextAction,
            generatedBy = generatedBy,
            voteTally = voteTally,
            agreedItems = agreedItems,
            disputedItems = disputedItems,
            rejectedItems = rejectedItems
        )
    }

    private fun writeVoteTallies(dos: DataOutputStream, list: List<Wave3AndroidLogic.RoundtableVoteTally>) {
        dos.writeInt(list.size)
        for (t in list) {
            writeStr(dos, t.proposalId)
            writeStr(dos, t.topic)
            dos.writeInt(t.approveCount)
            dos.writeInt(t.rejectCount)
            dos.writeInt(t.reserveCount)
            dos.writeInt(t.totalVoters)
            writeStrList(dos, t.unvotedSeats)
            writeStr(dos, t.outcome)
            writeStr(dos, t.outcomeReason)
            writeStr(dos, t.decisionPrompt)
            dos.writeInt(t.voters.size)
            for (v in t.voters) {
                writeStr(dos, v.seatId)
                writeStr(dos, v.alias)
                writeStr(dos, v.colorSlot)
                writeStr(dos, v.choice)
                writeStr(dos, v.reason)
            }
            writePositions(dos, t.positions)
        }
    }

    private fun readVoteTallies(dis: DataInputStream): List<Wave3AndroidLogic.RoundtableVoteTally> {
        val count = readListLen(dis)
        val out = ArrayList<Wave3AndroidLogic.RoundtableVoteTally>(count)
        repeat(count) {
            val proposalId = readStr(dis)
            val topic = readStr(dis)
            val approveCount = dis.readInt()
            val rejectCount = dis.readInt()
            val reserveCount = dis.readInt()
            val totalVoters = dis.readInt()
            val unvotedSeats = readStrList(dis)
            val outcome = readStr(dis)
            val outcomeReason = readStr(dis)
            val decisionPrompt = readStr(dis)
            val voterCount = readListLen(dis)
            val voters = ArrayList<Wave3AndroidLogic.RoundtableVoterBallot>(voterCount)
            repeat(voterCount) {
                voters.add(
                    Wave3AndroidLogic.RoundtableVoterBallot(
                        seatId = readStr(dis),
                        alias = readStr(dis),
                        colorSlot = readStr(dis),
                        choice = readStr(dis),
                        reason = readStr(dis)
                    )
                )
            }
            val positions = readPositions(dis)
            out.add(
                Wave3AndroidLogic.RoundtableVoteTally(
                    proposalId = proposalId,
                    topic = topic,
                    approveCount = approveCount,
                    rejectCount = rejectCount,
                    reserveCount = reserveCount,
                    totalVoters = totalVoters,
                    unvotedSeats = unvotedSeats,
                    outcome = outcome,
                    outcomeReason = outcomeReason,
                    decisionPrompt = decisionPrompt,
                    voters = voters,
                    positions = positions
                )
            )
        }
        return out
    }

    private fun writePositions(dos: DataOutputStream, list: List<Wave3AndroidLogic.RoundtablePosition>) {
        dos.writeInt(list.size)
        for (p in list) {
            writeStr(dos, p.seat)
            writeStr(dos, p.colorSlot)
            writeStr(dos, p.stance)
        }
    }

    private fun readPositions(dis: DataInputStream): List<Wave3AndroidLogic.RoundtablePosition> {
        val count = readListLen(dis)
        val out = ArrayList<Wave3AndroidLogic.RoundtablePosition>(count)
        repeat(count) {
            out.add(
                Wave3AndroidLogic.RoundtablePosition(
                    seat = readStr(dis),
                    colorSlot = readStr(dis),
                    stance = readStr(dis)
                )
            )
        }
        return out
    }

    private fun writeStrList(dos: DataOutputStream, list: List<String>) {
        dos.writeInt(list.size)
        for (s in list) {
            writeStr(dos, s)
        }
    }

    private fun readStrList(dis: DataInputStream): List<String> {
        val count = readListLen(dis)
        val out = ArrayList<String>(count)
        repeat(count) {
            out.add(readStr(dis))
        }
        return out
    }

    private fun readListLen(dis: DataInputStream): Int {
        val len = dis.readInt()
        if (len < 0 || len > MAX_DECODE_LIST) {
            throw IOException("Invalid list length: $len")
        }
        return len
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
 * Roundtable 3.0 (Background Ordered Multi-Model Meeting Room) Android UI.
 *
 * Aligns 1:1 with `roundtable_v3_ui_design.md` & `RoundtableV2Logic`:
 * - Hub (Active + History sections with pagination) & Create sheets (default 3 rounds, 1..4 configurable).
 * - Room sheet:
 *   - Row 1: Readable topic header (0 machine IDs) + meeting span/background hint + phase pill.
 *   - Row 1.5: 32dp 3-step agenda progress bar (独立观点 -> 互评表态 -> 投票表决; legacy 2-round adaptive).
 *   - Row 2: 4-stage ordered seat avatar strip (thinking / queued #k / speaking [single highlight] / spoken),
 *     tap to filter messages by seat (long-press to insert `@member` mention).
 *   - Timeline: `#k` speak order + `HH:mm:ss` exact time + `思考 Xs` + R2 stance chips & final-thought blue bar
 *     + R3 vote badges + single active speaker highlight + compact single-line speak-queue status bar.
 *   - Live & finalized 3-color Vote Tally Card (2dp segment gaps for colorblind accessibility + voter names).
 *   - Partitioned Conclusion Card: 达成一致 / 争议保留 · 待你拍板 (with 采纳多数意见 / 点名追问分歧 / 驳回此案)
 *     / 未通过议案 + one-click Copy Full Markdown Minutes.
 * - Strict hygiene: MenuBackStack (`pushPageAndShow` / `showOverlaySheet`), `isDraggable = false`,
 *   `applyBottomSheetInsets`, HostTag isolation, 0 bare `.show()`, 0 bare emojis, WCAG 2.1 AA, 360dp@1.3x zero clip.
 */
object Wave3RoundtableSheetHelper {

    private const val LONG_BUBBLE_COLLAPSE_THRESHOLD = 520

    private fun boxBg(dp: Float, fill: Int, stroke: Int = Color.TRANSPARENT, radiusDp: Float = 10f): GradientDrawable =
        GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusDp * dp
            setColor(fill)
            if (stroke != Color.TRANSPARENT) {
                setStroke((1 * dp).toInt().coerceAtLeast(1), stroke)
            }
        }

    private fun boxBgThick(dp: Float, fill: Int, stroke: Int, strokeDp: Float, radiusDp: Float = 10f): GradientDrawable =
        GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusDp * dp
            setColor(fill)
            if (stroke != Color.TRANSPARENT) {
                setStroke((strokeDp * dp).toInt().coerceAtLeast(2), stroke)
            }
        }

    private fun asymBoxBg(
        dp: Float,
        fill: Int,
        stroke: Int,
        tlDp: Float,
        trDp: Float,
        brDp: Float,
        blDp: Float,
        strokeDp: Float = 1f
    ): GradientDrawable = GradientDrawable().apply {
        shape = GradientDrawable.RECTANGLE
        cornerRadii = floatArrayOf(
            tlDp * dp, tlDp * dp,
            trDp * dp, trDp * dp,
            brDp * dp, brDp * dp,
            blDp * dp, blDp * dp
        )
        setColor(fill)
        if (stroke != Color.TRANSPARENT) {
            setStroke((strokeDp * dp).toInt().coerceAtLeast(1), stroke)
        }
    }

    private fun asymRippleBg(
        ctx: Context,
        dp: Float,
        fill: Int,
        stroke: Int,
        tlDp: Float,
        trDp: Float,
        brDp: Float,
        blDp: Float,
        rippleColorRes: Int = R.color.fed_ripple_blue,
        strokeDp: Float = 1f
    ): RippleDrawable {
        val content = asymBoxBg(dp, fill, stroke, tlDp, trDp, brDp, blDp, strokeDp)
        val mask = asymBoxBg(dp, Color.WHITE, Color.TRANSPARENT, tlDp, trDp, brDp, blDp, strokeDp)
        val rc = ContextCompat.getColor(ctx, rippleColorRes)
        return RippleDrawable(ColorStateList.valueOf(rc), content, mask)
    }

    private fun circleBg(dp: Float, fill: Int, stroke: Int = Color.TRANSPARENT, strokeDp: Float = 1f): GradientDrawable =
        GradientDrawable().apply {
            shape = GradientDrawable.OVAL
            setColor(fill)
            if (stroke != Color.TRANSPARENT) {
                setStroke((strokeDp * dp).toInt().coerceAtLeast(1), stroke)
            }
        }

    private fun rippleBg(
        ctx: Context,
        dp: Float,
        fill: Int,
        stroke: Int = Color.TRANSPARENT,
        radiusDp: Float = 10f,
        rippleColorRes: Int = R.color.fed_ripple_blue,
        strokeDp: Float = 1f
    ): RippleDrawable {
        val content = if (strokeDp > 1.2f && stroke != Color.TRANSPARENT) {
            boxBgThick(dp, fill, stroke, strokeDp, radiusDp)
        } else {
            boxBg(dp, fill, stroke, radiusDp)
        }
        val mask = boxBg(dp, Color.WHITE, Color.TRANSPARENT, radiusDp)
        val rc = ContextCompat.getColor(ctx, rippleColorRes)
        return RippleDrawable(ColorStateList.valueOf(rc), content, mask)
    }

    /**
     * Opens a specific roundtable meeting room directly by [roundtableId] (used by Home single-slot
     * banner, member inline "会议中" chip, and personal chat fold-card jump CTA).
     * Pre-seeds room header from cached [Wave3AndroidLogic.RoundtableOverview] when available so
     * transition is instant and immediately synced via `getRoundtable`.
     */
    fun openRoundtableById(
        activity: Activity,
        scope: CoroutineScope,
        roundtableId: String,
        onAdoptConsensus: ((String) -> Unit)? = null
    ): BottomSheetDialog? {
        val cleanId = roundtableId.trim()
        if (cleanId.isEmpty() || activity.isFinishing || activity.isDestroyed) return null
        val activeHost = AgyChatApp.instance.getActiveHost() ?: return null
        val cached = ChatSessionStore.getCachedActiveRoundtables(activeHost.id)
            .firstOrNull { it.roundtableId == cleanId }
        val initial = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = cleanId,
            topic = cached?.topic.orEmpty(),
            status = cached?.status.orEmpty().ifBlank { "RUNNING" },
            roundPhase = cached?.roundPhase.orEmpty(),
            currentRound = (cached?.currentRound ?: 1).coerceAtLeast(1),
            maxRounds = (cached?.maxRounds ?: RoundtableV2Logic.DEFAULT_MAX_ROUNDS).coerceAtLeast(1),
            updatedAtMs = cached?.updatedAtMs ?: 0L,
            schemaVersion = Wave3AndroidLogic.ROUNDTABLE_SCHEMA_VERSION_V3
        )
        if (initial.status.equals("DONE", ignoreCase = true)) {
            ChatSessionStore.markRoundtableSummarySeen(
                hostId = activeHost.id,
                roundtableId = cleanId,
                updatedAtMs = if (initial.updatedAtMs > 0L) initial.updatedAtMs else System.currentTimeMillis()
            )
        }
        return showRoundtableRoomSheet(activity, scope, initial, onAdoptConsensus)
    }

    fun showRoundtableHubSheet(
        activity: Activity,
        scope: CoroutineScope,
        activeTabs: List<AgyTabSummary>,
        onAdoptConsensus: ((String) -> Unit)? = null
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        val app = AgyChatApp.instance
        val activeHost = app.getActiveHost() ?: return null
        val reqTag = HostTag(activeHost.id, app.currentHostEpoch())
        val dp = activity.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(activity)
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        sheet.behavior.isDraggable = false

        var closed = false
        var loadJob: Job? = null
        sheet.setOnDismissListener {
            closed = true
            loadJob?.cancel()
        }

        val headerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, (10 * dp).toInt())
        }
        val titleCol = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        titleCol.addView(TextView(activity).apply {
            text = "多模型圆桌会议"
            textSize = 17f
            setTypeface(null, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
        })
        titleCol.addView(TextView(activity).apply {
            text = "后台常驻 · 顺序发言 · 三轮议程投票表决与会后完整回看"
            textSize = 12f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
        })
        val btnClose = TextView(activity).apply {
            text = "✕\uFE0E"
            textSize = 15f
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            gravity = Gravity.CENTER
            minWidth = (48 * dp).toInt()
            minHeight = (48 * dp).toInt()
            contentDescription = "关闭"
            background = rippleBg(activity, dp, Color.TRANSPARENT, Color.TRANSPARENT, 10f)
            setPadding(0, 0, 0, 0)
            isClickable = true
            isFocusable = true
            setOnClickListener { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
        }
        if (GlobalMoreSheetHelper.willHaveBackParent(activity, "rt_hub")) {
            headerRow.addView(
                ThemeHelper.createHeaderBackButton(activity) { GlobalMoreSheetHelper.navigateBack(activity) },
                LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                    marginStart = (-10 * dp).toInt()
                    marginEnd = (4 * dp).toInt()
                }
            )
        }
        headerRow.addView(titleCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        headerRow.addView(btnClose)
        root.addView(headerRow)

        val btnNew = MaterialButton(activity).apply {
            text = "发起新圆桌会议"
            textSize = 13.5f
            minHeight = (48 * dp).toInt()
            insetTop = 0
            insetBottom = 0
            setIconResource(R.drawable.ic_roundtable)
            iconSize = (18 * dp).toInt()
            iconPadding = (8 * dp).toInt()
            setOnClickListener {
                showCreateRoundtableSheet(activity, scope, activeTabs, onAdoptConsensus)
            }
        }
        root.addView(
            btnNew,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )

        val listBox = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        listBox.addView(TextView(activity).apply {
            text = "正在加载圆桌列表…"
            textSize = 13f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            setPadding((4 * dp).toInt(), (10 * dp).toInt(), (4 * dp).toInt(), (10 * dp).toInt())
        })
        val scroll = MaxHeightScrollView(activity, (activity.resources.displayMetrics.heightPixels * 0.56f).toInt()).apply {
            isVerticalScrollBarEnabled = true
            addView(listBox)
        }
        ThemeHelper.applyBottomSheetInsets(root, scrollView = scroll)
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        sheet.setContentView(root)
        if (!GlobalMoreSheetHelper.pushPageAndShow(
                activity = activity,
                routeKey = "rt_hub",
                dialog = sheet,
                reopenSelf = { showRoundtableHubSheet(activity, scope, activeTabs, onAdoptConsensus) }
            )
        ) return null

        val loadedItems = mutableListOf<Wave3AndroidLogic.RoundtableRecord>()
        var hasMorePages = false
        var activeTotal = 0
        var historyTotal = 0
        var loadingMore = false

        val cardBg = ContextCompat.getColor(activity, R.color.bg_card)
        val border = ContextCompat.getColor(activity, R.color.border_subtle)
        val primaryFg = ContextCompat.getColor(activity, R.color.text_primary)
        val secFg = ContextCompat.getColor(activity, R.color.text_secondary)
        val mutedFg = ContextCompat.getColor(activity, R.color.text_muted)
        val accentBlueText = ContextCompat.getColor(activity, R.color.accent_blue_text)

        lateinit var loadHubPage: (Int) -> Unit

        fun renderHubList() {
            listBox.removeAllViews()
            if (loadedItems.isEmpty()) {
                listBox.addView(TextView(activity).apply {
                    text = "暂无圆桌记录。点击上方按钮挑选 2~5 个活跃会话发起多模型圆桌会议。"
                    textSize = 13f
                    setTextColor(secFg)
                    setLineSpacing(0f, 1.32f)
                    setPadding((6 * dp).toInt(), (12 * dp).toInt(), (6 * dp).toInt(), (12 * dp).toInt())
                })
                return
            }

            val activeItems = loadedItems.filter {
                val st = it.status.trim().uppercase()
                st == "RUNNING" || st == "CONVERGING"
            }
            val historyItems = loadedItems.filterNot {
                val st = it.status.trim().uppercase()
                st == "RUNNING" || st == "CONVERGING"
            }

            fun addSectionHeader(label: String) {
                listBox.addView(TextView(activity).apply {
                    text = label
                    textSize = 11.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(mutedFg)
                    setPadding((2 * dp).toInt(), (4 * dp).toInt(), (2 * dp).toInt(), (6 * dp).toInt())
                })
            }

            fun addRoundtableCard(rt: Wave3AndroidLogic.RoundtableRecord) {
                val isActive = rt.status.equals("RUNNING", ignoreCase = true) ||
                    rt.status.equals("CONVERGING", ignoreCase = true)
                val fill = if (isActive) {
                    Color.parseColor(if (night) "#1A1B2E" else "#F5F4FC")
                } else {
                    cardBg
                }
                val stroke = if (isActive) {
                    Color.parseColor(if (night) "#4338CA" else "#C7D2FE")
                } else {
                    border
                }
                val card = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    background = rippleBg(activity, dp, fill, stroke, 12f)
                    setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        if (rt.status.equals("DONE", ignoreCase = true)) {
                            ChatSessionStore.markRoundtableSummarySeen(
                                hostId = reqTag.hostId,
                                roundtableId = rt.roundtableId,
                                updatedAtMs = if (rt.updatedAtMs > 0L) rt.updatedAtMs else System.currentTimeMillis()
                            )
                        }
                        showRoundtableRoomSheet(activity, scope, rt, onAdoptConsensus)
                    }
                }
                val top = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                val (stLabel, stFg, stBg) = hubStatusVisual(rt, night)
                val cleanTopic = RoundtableV2Logic.stripMachineProtocolNoise(rt.topic).ifBlank { "多模型圆桌讨论" }
                top.addView(
                    TextView(activity).apply {
                        text = "$cleanTopic (${rt.seats.size})"
                        textSize = 14f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(primaryFg)
                        maxLines = 1
                        ellipsize = TextUtils.TruncateAt.END
                    },
                    LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() }
                )
                top.addView(TextView(activity).apply {
                    text = stLabel
                    textSize = 11f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(stFg)
                    background = boxBg(dp, stBg, Color.TRANSPARENT, 999f)
                    setPadding((8 * dp).toInt(), (3 * dp).toInt(), (8 * dp).toInt(), (3 * dp).toInt())
                })
                card.addView(top)

                val seatNames = rt.seats.joinToString(" · ") { RoundtableV2Logic.seatDisplayName(it) }
                val timeSpan = RoundtableV2Logic.formatMeetingDurationSummary(rt.createdAtMs, rt.updatedAtMs)
                val metaText = buildString {
                    append("共 ${rt.currentRound.coerceAtLeast(1)}/${rt.maxRounds.coerceAtLeast(rt.currentRound).coerceAtLeast(1)} 轮 · ${rt.seats.size} 位成员")
                    if (timeSpan.isNotEmpty() && !isActive) append(" · $timeSpan")
                    else if (seatNames.isNotEmpty()) append(" · $seatNames")
                }
                card.addView(TextView(activity).apply {
                    text = metaText
                    textSize = 12f
                    fontFeatureSettings = "tnum"
                    setTextColor(secFg)
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                    setPadding(0, (4 * dp).toInt(), 0, 0)
                })

                val previewRaw = rt.summaryCard?.agreedItems?.firstOrNull()?.topic
                    ?: rt.summaryCard?.consensus?.firstOrNull()
                    ?: rt.latestMessagePreview
                val cleanPreview = RoundtableV2Logic.stripMachineProtocolNoise(previewRaw)
                if (cleanPreview.isNotEmpty()) {
                    card.addView(TextView(activity).apply {
                        text = cleanPreview
                        textSize = 12f
                        setTextColor(mutedFg)
                        maxLines = 1
                        ellipsize = TextUtils.TruncateAt.END
                        setPadding(0, (3 * dp).toInt(), 0, 0)
                    })
                }
                listBox.addView(
                    card,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (8 * dp).toInt()
                    }
                )
            }

            if (activeItems.isNotEmpty()) {
                addSectionHeader("进行中（${maxOf(activeTotal, activeItems.size)}）")
                for (rt in activeItems) addRoundtableCard(rt)
            }
            if (historyItems.isNotEmpty()) {
                addSectionHeader("历史回看（${maxOf(historyTotal, historyItems.size)}）")
                for (rt in historyItems) addRoundtableCard(rt)
            }
            if (hasMorePages) {
                val btnMore = TextView(activity).apply {
                    text = if (loadingMore) "正在加载更多…" else "加载更多历史圆桌"
                    textSize = 12.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(accentBlueText)
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    background = InsetDrawable(rippleBg(activity, dp, cardBg, border, 999f), 0, (4 * dp).toInt(), 0, (4 * dp).toInt())
                    setPadding((14 * dp).toInt(), (10 * dp).toInt(), (14 * dp).toInt(), (10 * dp).toInt())
                    isClickable = !loadingMore
                    isFocusable = true
                    setOnClickListener {
                        if (!loadingMore) loadHubPage(loadedItems.size)
                    }
                }
                listBox.addView(
                    btnMore,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        topMargin = (2 * dp).toInt()
                    }
                )
            }
        }

        loadHubPage = { offset ->
            loadingMore = true
            if (offset > 0) renderHubList()
            loadJob?.cancel()
            loadJob = scope.launch {
                try {
                    val page = withContext(Dispatchers.IO) {
                        app.api.listRoundtablesPage(
                            status = "all",
                            offset = offset,
                            limit = 30,
                            includeMessages = false,
                            hostTag = reqTag
                        )
                    }
                    if (closed || activity.isFinishing || activity.isDestroyed ||
                        app.currentHostEpoch() != reqTag.epoch || app.getActiveHostId() != reqTag.hostId
                    ) return@launch
                    loadingMore = false
                    if (offset == 0) {
                        loadedItems.clear()
                    }
                    val existingIds = loadedItems.mapTo(HashSet()) { it.roundtableId }
                    for (item in page.roundtables) {
                        if (existingIds.add(item.roundtableId)) {
                            loadedItems.add(item)
                        }
                    }
                    activeTotal = page.activeCount
                    historyTotal = page.historyCount
                    hasMorePages = page.hasMore
                    if (offset == 0) {
                        val overviews = loadedItems.map { it.toOverview() }
                        ChatSessionStore.putCachedActiveRoundtables(reqTag.hostId, overviews, expectedEpoch = reqTag.epoch)
                    }
                    renderHubList()
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    loadingMore = false
                    if (!closed && !activity.isFinishing && !activity.isDestroyed && t !is HostSwitchingException) {
                        if (loadedItems.isEmpty()) {
                            listBox.removeAllViews()
                            listBox.addView(TextView(activity).apply {
                                text = "加载圆桌列表失败：${t.message}"
                                textSize = 12.5f
                                setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                                setPadding((6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt())
                            })
                        } else {
                            renderHubList()
                            Toast.makeText(activity, "加载更多失败：${t.message}", Toast.LENGTH_SHORT).show()
                        }
                    }
                }
            }
        }
        loadHubPage(0)
        return sheet
    }

    fun showCreateRoundtableSheet(
        activity: Activity,
        scope: CoroutineScope,
        activeTabs: List<AgyTabSummary>,
        onAdoptConsensus: ((String) -> Unit)? = null
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        val app = AgyChatApp.instance
        val activeHost = app.getActiveHost() ?: return null
        val reqTag = HostTag(activeHost.id, app.currentHostEpoch())
        val dp = activity.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(activity)
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        sheet.behavior.isDraggable = false

        var closed = false
        var createJob: Job? = null
        sheet.setOnDismissListener {
            closed = true
            createJob?.cancel()
        }

        val showBack = GlobalMoreSheetHelper.willHaveBackParent(activity, "rt_create")
        root.addView(
            ThemeHelper.createSheetHeader(
                context = activity,
                title = "发起多模型圆桌会议",
                subtitle = "2~5 席后台推进 · 默认 3 轮议程（独立观点 → 互评表态 → 投票表决）",
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(activity) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
            )
        )

        val body = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        body.addView(ThemeHelper.createFieldLabel(activity, "讨论议题"))
        val etTopic = ThemeHelper.createStyledEditText(activity, "例如：支付回调幂等与并发锁方案评估", "").apply {
            minLines = 2
            maxLines = 4
            gravity = Gravity.TOP or Gravity.START
            isSingleLine = false
        }
        body.addView(etTopic, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = (10 * dp).toInt()
        })

        var selectedMode = "review"
        var selectedMaxRounds = RoundtableV2Logic.DEFAULT_MAX_ROUNDS
        val configRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val modeViews = mutableListOf<Pair<String, TextView>>()
        val roundViews = mutableListOf<Pair<Int, TextView>>()
        val insetV = (5 * dp).toInt()
        val accentBlue = ContextCompat.getColor(activity, R.color.accent_blue)
        val accentBlueText = ContextCompat.getColor(activity, R.color.accent_blue_text)
        val pillBg = ContextCompat.getColor(activity, R.color.bg_badge)
        val borderSubtle = ContextCompat.getColor(activity, R.color.border_subtle)
        val textSec = ContextCompat.getColor(activity, R.color.text_secondary)

        fun refreshConfigPills() {
            for ((m, tv) in modeViews) {
                val act = m == selectedMode
                tv.setTextColor(if (act) Color.WHITE else textSec)
                tv.background = InsetDrawable(
                    rippleBg(activity, dp, if (act) accentBlue else pillBg, if (act) Color.TRANSPARENT else borderSubtle, 999f),
                    0, insetV, 0, insetV
                )
                tv.setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
            }
            for ((r, tv) in roundViews) {
                val act = r == selectedMaxRounds
                tv.setTextColor(if (act) Color.WHITE else textSec)
                tv.background = InsetDrawable(
                    rippleBg(activity, dp, if (act) accentBlue else pillBg, if (act) Color.TRANSPARENT else borderSubtle, 999f),
                    0, insetV, 0, insetV
                )
                tv.setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
            }
        }
        for ((mKey, mLabel) in listOf("review" to "只读评审", "brainstorm" to "头脑风暴")) {
            val tv = TextView(activity).apply {
                text = mLabel
                textSize = 12f
                maxLines = 1
                setTypeface(null, Typeface.BOLD)
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    selectedMode = mKey
                    refreshConfigPills()
                }
            }
            modeViews.add(mKey to tv)
            configRow.addView(tv, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginEnd = (6 * dp).toInt()
            })
        }
        for (r in Wave3AndroidLogic.ROUNDTABLE_MIN_ROUNDS..RoundtableV2Logic.V3_CREATE_MAX_ROUNDS) {
            val tv = TextView(activity).apply {
                text = "${r} 轮"
                textSize = 12f
                maxLines = 1
                setTypeface(null, Typeface.BOLD)
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    selectedMaxRounds = r
                    refreshConfigPills()
                }
            }
            roundViews.add(r to tv)
            configRow.addView(tv, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginStart = (4 * dp).toInt()
            })
        }
        refreshConfigPills()
        val configScroll = HorizontalScrollView(activity).apply {
            isHorizontalScrollBarEnabled = false
            isHorizontalFadingEdgeEnabled = true
            setFadingEdgeLength((14 * dp).toInt())
            addView(configRow)
        }
        body.addView(ThemeHelper.createFieldLabel(activity, "讨论模式与自动轮次（默认 3 轮：观点 → 互评 → 投票）"))
        body.addView(configScroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = (8 * dp).toInt()
        })

        val liveAgyTabs = activeTabs.filter { it.hasAgy && it.wtPid > 0L }
        val selectedSelectors = LinkedHashSet<String>()
        body.addView(ThemeHelper.createFieldLabel(activity, "参与席位（勾选 2~5 个活跃会话）"))
        val seatsBox = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        val darkInk = Color.parseColor("#0F172A")

        if (liveAgyTabs.size < 2) {
            seatsBox.addView(TextView(activity).apply {
                text = "当前活跃 AI 会话不足 2 个（现有 ${liveAgyTabs.size} 个）。请先在电脑或手机启动至少 2 个 AI 会话。"
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(activity, R.color.status_amber_text))
                setLineSpacing(0f, 1.3f)
                setPadding((4 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt())
            })
        } else {
            val seatRows = mutableListOf<Triple<String, LinearLayout, TextView>>()
            fun refreshSeatSelection() {
                for ((sel, row, checkTv) in seatRows) {
                    val chosen = selectedSelectors.contains(sel)
                    row.background = rippleBg(
                        activity,
                        dp,
                        if (chosen) ContextCompat.getColor(activity, R.color.bg_option_selected) else ContextCompat.getColor(activity, R.color.bg_card),
                        if (chosen) accentBlueText else borderSubtle,
                        10f
                    )
                    row.setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                    checkTv.text = if (chosen) "✓\uFE0E 已选" else "选择"
                    checkTv.setTextColor(if (chosen) accentBlueText else textSec)
                }
            }
            for (tab in liveAgyTabs) {
                val shortCode = UiFormatHelper.shortSessionCode(tab.conversationId)
                val selector = when {
                    tab.alias.isNotBlank() -> "@${tab.alias.trim()}"
                    shortCode.isNotBlank() -> shortCode
                    else -> "pid:${tab.wtPid}"
                }
                val row = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    minimumHeight = (48 * dp).toInt()
                    setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                }
                val roleObj = tab.role
                if (roleObj != null && roleObj.badge.isNotBlank()) {
                    val rc = UiFormatHelper.resolveRoleColor(activity, roleObj.color)
                    row.addView(TextView(activity).apply {
                        text = roleObj.badge
                        textSize = 11f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(if (night) darkInk else Color.WHITE)
                        background = boxBg(dp, if (night) rc.dot else rc.fg, Color.TRANSPARENT, 999f)
                        setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
                    }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        marginEnd = (8 * dp).toInt()
                    })
                }
                val labelText = buildString {
                    append(selector)
                    val titleClean = tab.title.trim()
                    if (titleClean.isNotEmpty()) append(" · ").append(titleClean.take(26))
                }
                row.addView(TextView(activity).apply {
                    text = labelText
                    textSize = 13f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
                val checkTv = TextView(activity).apply {
                    text = "选择"
                    textSize = 12f
                    setTypeface(null, Typeface.BOLD)
                }
                row.addView(checkTv)
                row.setOnClickListener {
                    if (selectedSelectors.contains(selector)) {
                        selectedSelectors.remove(selector)
                    } else if (selectedSelectors.size >= Wave3AndroidLogic.ROUNDTABLE_MAX_SEATS) {
                        Toast.makeText(activity, "最多选择 ${Wave3AndroidLogic.ROUNDTABLE_MAX_SEATS} 位席位", Toast.LENGTH_SHORT).show()
                    } else {
                        selectedSelectors.add(selector)
                    }
                    refreshSeatSelection()
                }
                seatRows.add(Triple(selector, row, checkTv))
                seatsBox.addView(row, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (6 * dp).toInt()
                })
            }
            refreshSeatSelection()
        }
        body.addView(seatsBox)

        val scroll = MaxHeightScrollView(activity, (activity.resources.displayMetrics.heightPixels * 0.52f).toInt()).apply {
            isVerticalScrollBarEnabled = true
            addView(body)
        }
        ThemeHelper.applyBottomSheetInsets(root, scrollView = scroll, imeScrollReserveDp = 240f)
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        val footer = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (12 * dp).toInt(), 0, 0)
        }
        val btnCancel = MaterialButton(activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
            text = "取消"
            textSize = 13.5f
            minHeight = (48 * dp).toInt()
            insetTop = 0
            insetBottom = 0
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            setOnClickListener {
                if (GlobalMoreSheetHelper.canGoBack(activity)) {
                    GlobalMoreSheetHelper.navigateBack(activity)
                } else {
                    GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
                }
            }
        }
        val btnStart = MaterialButton(activity).apply {
            text = "启动圆桌会议"
            textSize = 13.5f
            minHeight = (48 * dp).toInt()
            insetTop = 0
            insetBottom = 0
        }
        btnStart.setOnClickListener {
            val topic = etTopic.text?.toString().orEmpty().trim()
            val selList = selectedSelectors.toList()
            val validationErr = RoundtableV2Logic.validateRoundtableV3Create(topic, selList, selectedMaxRounds)
            if (validationErr != null) {
                Toast.makeText(activity, validationErr, Toast.LENGTH_SHORT).show()
                return@setOnClickListener
            }
            btnStart.isEnabled = false
            btnStart.text = "发起中…"
            createJob?.cancel()
            createJob = scope.launch {
                try {
                    val created = withContext(Dispatchers.IO) {
                        app.api.createRoundtable(
                            topic = topic,
                            selectors = selList,
                            mode = selectedMode,
                            maxRounds = selectedMaxRounds,
                            autoAdvance = true,
                            autoConverge = true,
                            roundTimeoutSec = 180,
                            hostTag = reqTag
                        )
                    }
                    if (closed || activity.isFinishing || activity.isDestroyed ||
                        app.currentHostEpoch() != reqTag.epoch || app.getActiveHostId() != reqTag.hostId
                    ) {
                        return@launch
                    }
                    val existing = ChatSessionStore.getCachedActiveRoundtables(reqTag.hostId)
                        .filterNot { it.roundtableId == created.roundtableId }
                    ChatSessionStore.putCachedActiveRoundtables(
                        reqTag.hostId,
                        listOf(created.toOverview()) + existing,
                        expectedEpoch = reqTag.epoch
                    )
                    showRoundtableRoomSheet(activity, scope, created, onAdoptConsensus)
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (!closed && !activity.isFinishing && !activity.isDestroyed && t !is HostSwitchingException) {
                        btnStart.isEnabled = true
                        btnStart.text = "启动圆桌会议"
                        Toast.makeText(activity, "启动圆桌失败：${t.message}", Toast.LENGTH_LONG).show()
                    }
                }
            }
        }
        footer.addView(btnCancel, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (10 * dp).toInt() })
        footer.addView(btnStart, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.3f))
        root.addView(footer)

        sheet.setContentView(root)
        if (!GlobalMoreSheetHelper.pushPageAndShow(
                activity = activity,
                routeKey = "rt_create",
                dialog = sheet,
                reopenSelf = { showCreateRoundtableSheet(activity, scope, activeTabs, onAdoptConsensus) }
            )
        ) return null
        return sheet
    }

    fun showRoundtableRoomSheet(
        activity: Activity,
        scope: CoroutineScope,
        initial: Wave3AndroidLogic.RoundtableRecord,
        onAdoptConsensus: ((String) -> Unit)? = null
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        val app = AgyChatApp.instance
        val activeHost = app.getActiveHost() ?: return null
        val reqTag = HostTag(activeHost.id, app.currentHostEpoch())
        val dp = activity.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(activity)
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        sheet.behavior.isDraggable = false
        // Tighter horizontal padding for spacious 360dp group chat stream (keep 18dp bottom consistent with createStyledSheet)
        val hPad = (12 * dp).toInt()
        root.setPadding(hPad, (8 * dp).toInt(), hPad, (18 * dp).toInt())

        var closed = false
        var currentRt = initial
        var pollJob: Job? = null
        var tickerJob: Job? = null
        var actionJob: Job? = null
        var refreshJob: Job? = null
        var snapshotHydrateJob: Job? = null
        var snapshotWriteJob: Job? = null
        val gapBackfill = RoundtableV2Logic.GapBackfillController()
        var roomActionInFlight = false
        var roomRenderSeq = 0L
        var roundStartClientMs = if (initial.updatedAtMs > 0L) initial.updatedAtMs else System.currentTimeMillis()
        var lastKnownRound = initial.currentRound
        var userScrolledUp = false
        var filterSeatId: String? = null
        val expandedMsgIds = HashSet<String>()
        val liveSpeakerTimers = mutableListOf<Pair<TextView, String>>()

        fun isAlive(): Boolean =
            !closed && !activity.isFinishing && !activity.isDestroyed &&
                app.currentHostEpoch() == reqTag.epoch && app.getActiveHostId() == reqTag.hostId

        val primaryFg = ContextCompat.getColor(activity, R.color.text_primary)
        val secFg = ContextCompat.getColor(activity, R.color.text_secondary)
        val mutedFg = ContextCompat.getColor(activity, R.color.text_muted)
        val surfaceBg = ContextCompat.getColor(activity, R.color.bg_surface)
        val cardBg = ContextCompat.getColor(activity, R.color.bg_card)
        val subtleBg = ContextCompat.getColor(activity, R.color.bg_card_tool)
        val borderSubtle = ContextCompat.getColor(activity, R.color.border_subtle)
        val accentBlue = ContextCompat.getColor(activity, R.color.accent_blue)
        val accentBlueText = ContextCompat.getColor(activity, R.color.accent_blue_text)

        // --- Row 1: Readable Topic Header (0 machine IDs) + Background/Duration Hint + Phase Pill ---
        val headerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (48 * dp).toInt()
        }
        val btnBack = FrameLayout(activity).apply {
            minimumWidth = (48 * dp).toInt()
            minimumHeight = (48 * dp).toInt()
            contentDescription = "返回上一级（不中断后台会议）"
            background = rippleBg(activity, dp, Color.TRANSPARENT, Color.TRANSPARENT, 10f)
            setPadding(0, 0, 0, 0)
            isClickable = true
            isFocusable = true
            setOnClickListener {
                if (GlobalMoreSheetHelper.canGoBack(activity)) {
                    GlobalMoreSheetHelper.navigateBack(activity)
                } else {
                    GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
                }
            }
            addView(
                ImageView(activity).apply {
                    setImageDrawable(FedUiHelper.buildTintedIcon(activity, R.drawable.ic_arrow_back, primaryFg, 20f))
                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                },
                FrameLayout.LayoutParams((20 * dp).toInt(), (20 * dp).toInt(), Gravity.CENTER)
            )
        }
        val titleCol = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
        }
        val tvTitle = TextView(activity).apply {
            textSize = 14.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(primaryFg)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val tvHeaderSub = TextView(activity).apply {
            textSize = 11f
            fontFeatureSettings = "tnum"
            setTextColor(mutedFg)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        titleCol.addView(tvTitle)
        titleCol.addView(tvHeaderSub)
        val tvPhasePill = TextView(activity).apply {
            textSize = 11f
            setTypeface(null, Typeface.BOLD)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setPadding((9 * dp).toInt(), (4 * dp).toInt(), (9 * dp).toInt(), (4 * dp).toInt())
        }
        headerRow.addView(btnBack, LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()))
        headerRow.addView(
            titleCol,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginStart = (2 * dp).toInt()
                marginEnd = (6 * dp).toInt()
            }
        )
        headerRow.addView(tvPhasePill, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        root.addView(headerRow)

        // --- Row 1.5: 32dp 3-Step Agenda Progress Bar (独立观点 -> 互评表态 -> 投票表决) ---
        val agendaBarContainer = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding((2 * dp).toInt(), (2 * dp).toInt(), (2 * dp).toInt(), (2 * dp).toInt())
        }
        val agendaStepRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (32 * dp).toInt()
        }
        val tvPreparingVoteBanner = TextView(activity).apply {
            textSize = 11.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(Color.parseColor(if (night) "#A5B4FC" else "#4338CA"))
            background = boxBg(
                dp,
                Color.parseColor(if (night) "#1E1B4B" else "#EEF2FF"),
                Color.parseColor(if (night) "#4338CA" else "#C7D2FE"),
                8f
            )
            setPadding((9 * dp).toInt(), (4 * dp).toInt(), (9 * dp).toInt(), (4 * dp).toInt())
            visibility = View.GONE
        }
        agendaBarContainer.addView(
            agendaStepRow,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        agendaBarContainer.addView(
            tvPreparingVoteBanner,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (4 * dp).toInt()
            }
        )
        root.addView(
            agendaBarContainer,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // --- Row 2: 4-Stage Ordered Seat Avatar Strip (tap to filter replay; long-press to @mention) ---
        val seatScroll = HorizontalScrollView(activity).apply {
            isHorizontalScrollBarEnabled = false
            isHorizontalFadingEdgeEnabled = true
            setFadingEdgeLength((16 * dp).toInt())
            overScrollMode = View.OVER_SCROLL_NEVER
        }
        val seatRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        seatScroll.addView(seatRow)
        root.addView(
            seatScroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        root.addView(
            View(activity).apply { setBackgroundColor(borderSubtle) },
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (1 * dp).toInt().coerceAtLeast(1)).apply {
                topMargin = (2 * dp).toInt()
                bottomMargin = (4 * dp).toInt()
            }
        )

        // --- Group Chat Message Stream ---
        val streamBox = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding((2 * dp).toInt(), (4 * dp).toInt(), (2 * dp).toInt(), (8 * dp).toInt())
        }
        val scroll = MaxHeightScrollView(activity, (activity.resources.displayMetrics.heightPixels * 0.50f).toInt()).apply {
            isVerticalScrollBarEnabled = true
            addView(streamBox)
        }
        scroll.setOnScrollChangeListener { v, _, scrollY, _, _ ->
            val childH = streamBox.height
            val nearBottom = (scrollY + v.height) >= (childH - (72 * dp).toInt())
            userScrolledUp = !nearBottom && childH > v.height
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // --- Single-Line Ordered Speak Queue Status Bar (36dp compact; 0 multi-bubble spam) ---
        val queueStatusBarRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (36 * dp).toInt()
            background = boxBg(
                dp,
                Color.parseColor(if (night) "#1A1B2E" else "#F5F4FC"),
                Color.parseColor(if (night) "#4338CA" else "#C7D2FE"),
                10f
            )
            setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt())
            visibility = View.GONE
        }
        val queueStatusDot = View(activity).apply {
            background = circleBg(dp, Color.parseColor(if (night) "#A5B4FC" else "#4338CA"))
        }
        val tvQueueStatusText = TextView(activity).apply {
            textSize = 11.5f
            fontFeatureSettings = "tnum"
            setTypeface(null, Typeface.BOLD)
            setTextColor(Color.parseColor(if (night) "#A5B4FC" else "#4338CA"))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        queueStatusBarRow.addView(
            queueStatusDot,
            LinearLayout.LayoutParams((7 * dp).toInt(), (7 * dp).toInt()).apply { marginEnd = (7 * dp).toInt() }
        )
        queueStatusBarRow.addView(
            tvQueueStatusText,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        root.addView(
            queueStatusBarRow,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (4 * dp).toInt()
            }
        )

        // --- Bottom Agenda Control Strip (34dp visual, 44dp touch targets) ---
        root.addView(
            View(activity).apply { setBackgroundColor(borderSubtle) },
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (1 * dp).toInt().coerceAtLeast(1)).apply {
                topMargin = (4 * dp).toInt()
            }
        )
        val controlBar = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((2 * dp).toInt(), (2 * dp).toInt(), (2 * dp).toInt(), 0)
        }
        val statusDot = View(activity)
        val tvControlStatus = TextView(activity).apply {
            textSize = 11.5f
            fontFeatureSettings = "tnum"
            setTextColor(secFg)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val insetV = (6 * dp).toInt()
        fun makeControlChip(label: String, fg: Int, bg: Int, stroke: Int = Color.TRANSPARENT, rippleRes: Int = R.color.fed_ripple_blue): TextView =
            TextView(activity).apply {
                text = label
                textSize = 11.5f
                maxLines = 1
                setTypeface(null, Typeface.BOLD)
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                setTextColor(fg)
                background = InsetDrawable(rippleBg(activity, dp, bg, stroke, 999f, rippleRes), 0, insetV, 0, insetV)
                setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                isClickable = true
                isFocusable = true
            }
        val btnConverge = makeControlChip(
            "提前总结",
            Color.parseColor(if (night) "#93C5FD" else "#1D4ED8"),
            Color.parseColor(if (night) "#172554" else "#EFF6FF"),
            Color.parseColor(if (night) "#3B82F6" else "#BFDBFE")
        )
        val btnNextRound = makeControlChip(
            "再聊一轮",
            Color.parseColor(if (night) "#A5B4FC" else "#4338CA"),
            Color.parseColor(if (night) "#1E1B4B" else "#EEF2FF"),
            Color.parseColor(if (night) "#6366F1" else "#C7D2FE")
        )
        val btnStopAll = makeControlChip(
            "停止",
            Color.WHITE,
            Color.parseColor("#DC2626"),
            Color.TRANSPARENT,
            R.color.fed_ripple_red
        ).apply {
            val stopIcon = FedUiHelper.buildTintedIcon(activity, R.drawable.ic_roundtable_stop, Color.WHITE, 12f)
            setCompoundDrawablesRelative(stopIcon, null, null, null)
            compoundDrawablePadding = (4 * dp).toInt()
            contentDescription = "停止圆桌讨论"
        }
        controlBar.addView(statusDot, LinearLayout.LayoutParams((7 * dp).toInt(), (7 * dp).toInt()).apply { marginEnd = (6 * dp).toInt() })
        controlBar.addView(tvControlStatus, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() })
        controlBar.addView(btnConverge, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (4 * dp).toInt() })
        controlBar.addView(btnNextRound, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (4 * dp).toInt() })
        controlBar.addView(btnStopAll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        root.addView(controlBar)

        // --- Cap Warning Banner (when 6 rounds / 4 interjects reached) ---
        val tvCapBanner = TextView(activity).apply {
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(activity, R.color.fed_amber_text))
            background = boxBg(
                dp,
                ContextCompat.getColor(activity, R.color.fed_amber_bg),
                ContextCompat.getColor(activity, R.color.fed_amber_border),
                8f
            )
            setPadding((10 * dp).toInt(), (5 * dp).toInt(), (10 * dp).toInt(), (5 * dp).toInt())
            visibility = View.GONE
        }
        root.addView(
            tvCapBanner,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (4 * dp).toInt()
            }
        )

        // --- Bottom Group Chat Interject Composer ---
        val composerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (2 * dp).toInt(), 0, 0)
        }
        val btnMention = FrameLayout(activity).apply {
            minimumWidth = (44 * dp).toInt()
            minimumHeight = (44 * dp).toInt()
            contentDescription = "点名成员"
            background = rippleBg(activity, dp, subtleBg, borderSubtle, 999f)
            setPadding(0, 0, 0, 0)
            isClickable = true
            isFocusable = true
            addView(
                ImageView(activity).apply {
                    setImageDrawable(FedUiHelper.buildTintedIcon(activity, R.drawable.ic_mention_at, secFg, 18f))
                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                },
                FrameLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt(), Gravity.CENTER)
            )
        }
        val etInterject = EditText(activity).apply {
            hint = "在群里插话引导、@成员追问或给出决定…"
            textSize = 13.5f
            setTextColor(primaryFg)
            setHintTextColor(ContextCompat.getColor(activity, R.color.composer_voice_hint))
            background = boxBg(dp, ContextCompat.getColor(activity, R.color.bg_input), borderSubtle, 18f)
            setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
            minHeight = (44 * dp).toInt()
            maxLines = 3
            isSingleLine = false
        }
        val btnSendInterject = TextView(activity).apply {
            text = "发送"
            textSize = 12.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(Color.WHITE)
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            minWidth = (56 * dp).toInt()
            maxLines = 1
            background = rippleBg(activity, dp, accentBlue, Color.TRANSPARENT, 999f)
            setPadding((12 * dp).toInt(), (8 * dp).toInt(), (12 * dp).toInt(), (8 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        composerRow.addView(btnMention, LinearLayout.LayoutParams((44 * dp).toInt(), (44 * dp).toInt()).apply { marginEnd = (6 * dp).toInt() })
        composerRow.addView(etInterject, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() })
        composerRow.addView(btnSendInterject, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, (44 * dp).toInt()))
        root.addView(composerRow)

        ThemeHelper.applyBottomSheetInsets(root, scrollView = scroll, imeScrollReserveDp = 270f)

        lateinit var renderRoom: (Wave3AndroidLogic.RoundtableRecord, Boolean) -> Unit
        lateinit var ensurePollingActive: () -> Unit
        lateinit var scheduleGapBackfill: () -> Unit

        fun insertMemberMention(aliasRaw: String) {
            val clean = aliasRaw.trim().trimStart('@')
            if (clean.isEmpty()) return
            val next = RoundtableV2Logic.insertMentionToken(etInterject.text?.toString().orEmpty(), clean)
            etInterject.setText(next)
            etInterject.setSelection(next.length)
            etInterject.requestFocus()
            Toast.makeText(activity, "已插入 @$clean", Toast.LENGTH_SHORT).show()
        }

        fun prefillInterjectText(textToFill: String, toastText: String) {
            etInterject.setText(textToFill)
            etInterject.setSelection(textToFill.length)
            etInterject.requestFocus()
            Toast.makeText(activity, toastText, Toast.LENGTH_SHORT).show()
        }

        fun updateControlTickerText(rt: Wave3AndroidLogic.RoundtableRecord) {
            val statusUp = rt.status.uppercase()
            val repliedCount = rt.seats.count { RoundtableV2Logic.normalizeSeatState(it.state) == RoundtableV2Logic.SEAT_REPLIED }
            val totalSeats = rt.seats.size
            val nowMs = System.currentTimeMillis()
            val elapsed = RoundtableV2Logic.formatElapsedSeconds(nowMs - roundStartClientMs)
            val countdown = Wave3AndroidLogic.formatRoundtableDeadlineCountdown(rt.roundDeadlineMs, nowMs)
            val phase = RoundtableV2Logic.resolveEffectivePhase(rt)
            tvControlStatus.text = when (statusUp) {
                "CONVERGING" -> "正在汇总投票与结论…"
                "DONE" -> "已完成 · 可按成员回看或复制纪要"
                "STOPPED" -> "已暂停 · 第 ${rt.currentRound} 轮"
                "TIMED_OUT" -> "部分超时 · $repliedCount/$totalSeats 已发言"
                else -> buildString {
                    if (phase == RoundtableV2Logic.PHASE_PREPARING_VOTE) {
                        append("正在提炼第 3 轮投票议案…")
                    } else if (phase == RoundtableV2Logic.PHASE_FORMAL_VOTE) {
                        val votedCount = rt.messages.filter { it.round == rt.currentRound && it.votes.isNotEmpty() }
                            .map { it.seatId.ifBlank { it.alias } }.distinct().size
                        append("第 ${rt.currentRound} 轮 · $votedCount/$totalSeats 已亮票")
                    } else {
                        append("第 ${rt.currentRound} 轮 · $repliedCount/$totalSeats 已发言")
                    }
                    if (phase != RoundtableV2Logic.PHASE_PREPARING_VOTE) {
                        if (countdown.isNotEmpty()) append(" · 剩 $countdown") else append(" · $elapsed")
                    }
                }
            }
            for ((tv, prefix) in liveSpeakerTimers) {
                tv.text = "$prefix $elapsed"
            }
        }

        fun setControlsEnabled(enabled: Boolean) {
            val policy = RoundtableV2Logic.resolveInterjectPolicy(currentRt)
            val preparingVote = Wave3AndroidLogic.isRoundtablePreparingVote(currentRt)
            btnConverge.isEnabled = enabled
            btnNextRound.isEnabled = enabled && !preparingVote
            btnStopAll.isEnabled = enabled
            val alpha = if (enabled) 1f else 0.48f
            btnConverge.alpha = alpha
            btnNextRound.alpha = if (btnNextRound.isEnabled) 1f else 0.48f
            btnStopAll.alpha = alpha
            etInterject.isEnabled = enabled && policy.inputEnabled
            btnSendInterject.isEnabled = enabled && policy.sendEnabled
            btnSendInterject.alpha = if (btnSendInterject.isEnabled) 1f else 0.48f
            btnMention.isEnabled = enabled && policy.inputEnabled
            btnMention.alpha = if (btnMention.isEnabled) 1f else 0.48f
        }

        fun runRoomAction(
            toastLabel: String,
            forceScrollBottom: Boolean = false,
            onSuccess: ((Wave3AndroidLogic.RoundtableRecord) -> Unit)? = null,
            block: suspend () -> Wave3AndroidLogic.RoundtableRecord
        ) {
            if (roomActionInFlight) return
            actionJob?.cancel()
            roomActionInFlight = true
            setControlsEnabled(false)
            val actionRtId = currentRt.roundtableId
            if (toastLabel.isNotBlank()) {
                Toast.makeText(activity, toastLabel, Toast.LENGTH_SHORT).show()
            }
            actionJob = scope.launch {
                try {
                    val updated = withContext(Dispatchers.IO) {
                        // Immediately invalidate finished roundtable snapshot on any mutation
                        // (/interject, /retry, /next, /converge, /stop, delete).
                        RoundtableSnapshotCacheLogic.invalidate(app.encryptedSnapshotCache, reqTag, actionRtId)
                        val res = block()
                        RoundtableSnapshotCacheLogic.invalidate(app.encryptedSnapshotCache, reqTag, actionRtId)
                        res
                    }
                    if (!isAlive()) return@launch
                    val (selected, shouldRender) = RoundtableV2Logic.selectMonotonicRoundtable(currentRt, updated)
                    roomRenderSeq++
                    if (forceScrollBottom) userScrolledUp = false
                    if (shouldRender) {
                        renderRoom(selected, forceScrollBottom)
                    } else {
                        currentRt = selected
                        setControlsEnabled(false)
                    }
                    onSuccess?.invoke(selected)
                    ensurePollingActive()
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (isAlive() && t !is HostSwitchingException) {
                        Toast.makeText(activity, "操作失败：${t.message}", Toast.LENGTH_LONG).show()
                    }
                } finally {
                    roomActionInFlight = false
                    if (isAlive()) {
                        setControlsEnabled(true)
                        if (gapBackfill.pendingGapBackfill && !gapBackfill.inFlight) {
                            scheduleGapBackfill()
                        }
                    }
                }
            }
        }

        fun triggerInterject(content: String, explicitTargets: List<String>? = null, clearInputOnSuccess: Boolean = false) {
            val clean = content.trim()
            if (clean.isEmpty()) {
                Toast.makeText(activity, "请输入群聊发言内容", Toast.LENGTH_SHORT).show()
                return
            }
            val policy = RoundtableV2Logic.resolveInterjectPolicy(currentRt)
            if (!policy.sendEnabled) {
                Toast.makeText(activity, policy.hintText, Toast.LENGTH_SHORT).show()
                return
            }
            val targets = explicitTargets ?: RoundtableV2Logic.extractTargetSeatsFromInput(clean, currentRt.seats)
            val toastMsg = when {
                !policy.triggerRound -> "正在发送补充…"
                targets.isNotEmpty() -> "正在向 ${targets.joinToString("、") { "@$it" }} 发起追问…"
                else -> "正在发送并开启下一轮…"
            }
            runRoomAction(
                toastLabel = toastMsg,
                forceScrollBottom = true,
                onSuccess = {
                    if (clearInputOnSuccess) etInterject.setText("")
                }
            ) {
                app.api.interjectRoundtable(
                    roundtableId = currentRt.roundtableId,
                    content = clean,
                    targetSeats = targets,
                    triggerRound = policy.triggerRound,
                    autoConverge = policy.autoConverge,
                    hostTag = reqTag
                ).roundtable
            }
        }

        fun buildAvatarBadge(
            alias: String,
            roleBadge: String,
            shortCode: String,
            colorSlot: String,
            sizeDp: Int,
            statusDotColor: Int? = null
        ): View {
            val rc = UiFormatHelper.resolveRoleColor(activity, colorSlot)
            val ch = RoundtableV2Logic.seatAvatarChar(alias, roleBadge, shortCode)
            val box = FrameLayout(activity).apply {
                layoutParams = ViewGroup.LayoutParams((sizeDp * dp).toInt(), (sizeDp * dp).toInt())
            }
            val circle = TextView(activity).apply {
                text = ch
                textSize = if (sizeDp >= 30) 13f else if (sizeDp >= 24) 11f else 9.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(if (night) Color.parseColor("#0F172A") else Color.WHITE)
                gravity = Gravity.CENTER
                background = circleBg(dp, if (night) rc.dot else rc.fg)
            }
            box.addView(circle, FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
            if (statusDotColor != null) {
                val dotSize = (8 * dp).toInt()
                val dot = View(activity).apply {
                    background = circleBg(dp, statusDotColor, surfaceBg, strokeDp = 1.5f)
                }
                box.addView(dot, FrameLayout.LayoutParams(dotSize, dotSize, Gravity.BOTTOM or Gravity.END))
            }
            return box
        }

        fun buildVoteTallyCardView(
            bars: List<RoundtableV2Logic.VoteTallyBarModel>,
            isFinalized: Boolean,
            finalizedAtMs: Long,
            refDayMs: Long
        ): View {
            val approveBarCol = Color.parseColor(if (night) "#34D399" else "#059669")
            val reserveBarCol = Color.parseColor(if (night) "#FBBF24" else "#D97706")
            val rejectBarCol = Color.parseColor(if (night) "#F87171" else "#DC2626")
            val approveFg = Color.parseColor(if (night) "#6EE7B7" else "#047857")
            val reserveFg = Color.parseColor(if (night) "#FCD34D" else "#92400E")
            val rejectFg = Color.parseColor(if (night) "#FCA5A5" else "#B91C1C")
            val emptyTrack = Color.parseColor(if (night) "#2A3446" else "#E2E8F0")

            val box = LinearLayout(activity).apply {
                orientation = LinearLayout.VERTICAL
                background = boxBg(dp, cardBg, borderSubtle, 12f)
                setPadding((11 * dp).toInt(), (9 * dp).toInt(), (11 * dp).toInt(), (10 * dp).toInt())
            }
            val top = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            top.addView(TextView(activity).apply {
                text = if (isFinalized) "投票表决明细" else "实时投票表决统计"
                textSize = 13f
                setTypeface(null, Typeface.BOLD)
                setTextColor(primaryFg)
            }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            val timeTag = if (isFinalized && finalizedAtMs > 0L) {
                "${RoundtableV2Logic.formatAbsoluteSpeakTime(finalizedAtMs, refDayMs)} 定稿"
            } else {
                "实时更新"
            }
            top.addView(TextView(activity).apply {
                text = timeTag
                textSize = 11f
                fontFeatureSettings = "tnum"
                setTextColor(mutedFg)
            })
            box.addView(top)

            bars.forEachIndexed { idx, bar ->
                val itemBox = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    setPadding(0, if (idx == 0) (8 * dp).toInt() else (10 * dp).toInt(), 0, 0)
                }
                val titleRow = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                val topicLabel = bar.topic.ifBlank { "议题 ${idx + 1}" }
                titleRow.addView(TextView(activity).apply {
                    text = topicLabel
                    textSize = 12.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(primaryFg)
                    maxLines = 2
                    ellipsize = TextUtils.TruncateAt.END
                }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() })
                titleRow.addView(TextView(activity).apply {
                    text = "${bar.approveCount}赞 · ${bar.reserveCount}留 · ${bar.rejectCount}反"
                    textSize = 11f
                    fontFeatureSettings = "tnum"
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(secFg)
                    maxLines = 1
                })
                itemBox.addView(titleRow)

                // 3-color segmented bar (10dp height, mandatory 2dp background gap between non-zero segments)
                val barWrap = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    background = boxBg(dp, emptyTrack, Color.TRANSPARENT, 999f)
                    clipToOutline = true
                }
                val segments = buildList {
                    if (bar.approveCount > 0) add(bar.approveCount to approveBarCol)
                    if (bar.reserveCount > 0) add(bar.reserveCount to reserveBarCol)
                    if (bar.rejectCount > 0) add(bar.rejectCount to rejectBarCol)
                }
                if (segments.isEmpty()) {
                    barWrap.addView(
                        View(activity).apply { setBackgroundColor(emptyTrack) },
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (10 * dp).toInt())
                    )
                } else {
                    val gapPx = (2 * dp).toInt().coerceAtLeast(2)
                    segments.forEachIndexed { segIdx, (count, segColor) ->
                        if (segIdx > 0) {
                            barWrap.addView(
                                View(activity).apply { setBackgroundColor(cardBg) },
                                LinearLayout.LayoutParams(gapPx, (10 * dp).toInt())
                            )
                        }
                        barWrap.addView(
                            View(activity).apply { setBackgroundColor(segColor) },
                            LinearLayout.LayoutParams(0, (10 * dp).toInt(), count.toFloat())
                        )
                    }
                }
                itemBox.addView(
                    barWrap,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (10 * dp).toInt()).apply {
                        topMargin = (5 * dp).toInt()
                    }
                )

                // Text + color + voter double-encoded legend
                val legendFlow = FlowChipLayout(activity).apply {
                    horizontalSpacingPx = (8 * dp).toInt()
                    verticalSpacingPx = (4 * dp).toInt()
                }
                fun addVoterGroup(dotColor: Int, fgColor: Int, prefix: String, count: Int, voters: List<Wave3AndroidLogic.RoundtableVoterBallot>) {
                    val names = voters.mapNotNull { v ->
                        val raw = v.alias.trim().ifEmpty { v.seatId.trim() }
                        if (raw.isEmpty()) null else if (raw.startsWith("@")) raw else "@$raw"
                    }
                    val detail = if (names.isNotEmpty()) "$prefix $count（${names.joinToString("、")}）" else "$prefix $count"
                    val pill = LinearLayout(activity).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_VERTICAL
                    }
                    pill.addView(
                        View(activity).apply { background = circleBg(dp, dotColor) },
                        LinearLayout.LayoutParams((7 * dp).toInt(), (7 * dp).toInt()).apply { marginEnd = (4 * dp).toInt() }
                    )
                    pill.addView(TextView(activity).apply {
                        text = detail
                        textSize = 11.5f
                        fontFeatureSettings = "tnum"
                        setTextColor(fgColor)
                        maxLines = 2
                        ellipsize = TextUtils.TruncateAt.END
                    })
                    legendFlow.addView(pill)
                }
                addVoterGroup(approveBarCol, approveFg, "✓\uFE0E 赞成", bar.approveCount, bar.approveVoters)
                if (bar.reserveCount > 0 || bar.reserveVoters.isNotEmpty()) {
                    addVoterGroup(reserveBarCol, reserveFg, "− 保留", bar.reserveCount, bar.reserveVoters)
                }
                if (bar.rejectCount > 0 || bar.rejectVoters.isNotEmpty()) {
                    addVoterGroup(rejectBarCol, rejectFg, "✕\uFE0E 反对", bar.rejectCount, bar.rejectVoters)
                }
                if (bar.unvotedSeats.isNotEmpty()) {
                    legendFlow.addView(TextView(activity).apply {
                        text = "待亮票：${bar.unvotedSeats.joinToString("、")}"
                        textSize = 11f
                        setTextColor(mutedFg)
                    })
                }
                itemBox.addView(
                    legendFlow,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        topMargin = (5 * dp).toInt()
                    }
                )
                box.addView(itemBox)
            }
            return box
        }

        renderRoom = { rt, forceScrollBottom ->
            val prevMsgCount = currentRt.messages.size
            val prevHasSummary = currentRt.summaryCard != null
            if (rt.currentRound != lastKnownRound) {
                lastKnownRound = rt.currentRound
                roundStartClientMs = System.currentTimeMillis()
            }
            currentRt = rt
            if (rt.status.equals("DONE", ignoreCase = true)) {
                ChatSessionStore.markRoundtableSummarySeen(
                    hostId = reqTag.hostId,
                    roundtableId = rt.roundtableId,
                    updatedAtMs = if (rt.updatedAtMs > 0L) rt.updatedAtMs else System.currentTimeMillis()
                )
            }

            val cleanTopic = RoundtableV2Logic.stripMachineProtocolNoise(rt.topic).ifBlank { "多模型圆桌讨论" }
            val seatCountTag = if (rt.seats.isNotEmpty()) " (${rt.seats.size})" else ""
            tvTitle.text = "圆桌会议 · $cleanTopic$seatCountTag"

            val isRunning = rt.status.equals("RUNNING", ignoreCase = true)
            val isConverging = rt.status.equals("CONVERGING", ignoreCase = true)
            val isDone = rt.status.equals("DONE", ignoreCase = true)
            val spanText = RoundtableV2Logic.formatMeetingDurationSummary(rt.createdAtMs, rt.updatedAtMs)
            tvHeaderSub.text = when {
                isRunning || isConverging -> "退出后仍在后台推进 · 点成员头像可按人筛选"
                spanText.isNotEmpty() -> "共 ${rt.currentRound.coerceAtLeast(1)} 轮 · $spanText · 点头像按人筛选"
                else -> "共 ${rt.currentRound.coerceAtLeast(1)} 轮 · 点成员头像可按人筛选回看"
            }

            // Row 1 phase badge
            val (phaseText, phaseFg, phaseBg) = phaseVisual(rt, night)
            tvPhasePill.text = phaseText
            tvPhasePill.setTextColor(phaseFg)
            tvPhasePill.background = boxBg(dp, phaseBg, Color.TRANSPARENT, 999f)

            // Row 1.5: 3-Step Agenda Progress Bar (32dp)
            val agenda = RoundtableV2Logic.computeAgendaProgress(rt)
            agendaStepRow.removeAllViews()
            val stepCompletedFg = Color.parseColor(if (night) "#6EE7B7" else "#047857")
            val stepCompletedBg = Color.parseColor(if (night) "#0D2B22" else "#ECFDF5")
            val stepCurrentFg = Color.parseColor(if (night) "#93C5FD" else "#1D4ED8")
            val stepCurrentBg = Color.parseColor(if (night) "#172554" else "#EFF6FF")
            val stepCurrentStroke = Color.parseColor(if (night) "#3B82F6" else "#93C5FD")
            val stepPendingFg = Color.parseColor(if (night) "#CBD5E1" else "#475569")
            val stepPendingBg = Color.parseColor(if (night) "#1E293B" else "#F1F5F9")
            val lineDoneCol = Color.parseColor(if (night) "#34D399" else "#059669")
            agenda.steps.forEachIndexed { idx, step ->
                if (idx > 0) {
                    val prevCompleted = agenda.steps[idx - 1].state == RoundtableV2Logic.StepState.COMPLETED
                    agendaStepRow.addView(
                        View(activity).apply {
                            setBackgroundColor(if (prevCompleted) lineDoneCol else borderSubtle)
                        },
                        LinearLayout.LayoutParams(0, (2 * dp).toInt().coerceAtLeast(2), 1f).apply {
                            marginStart = (4 * dp).toInt()
                            marginEnd = (4 * dp).toInt()
                        }
                    )
                }
                val (sText, sFg, sBg, sStroke) = when (step.state) {
                    RoundtableV2Logic.StepState.COMPLETED -> QuadStyle(
                        "✓\uFE0E ${step.label}", stepCompletedFg, stepCompletedBg, Color.TRANSPARENT
                    )
                    RoundtableV2Logic.StepState.CURRENT -> QuadStyle(
                        "${step.stepNumber} ${step.label}", stepCurrentFg, stepCurrentBg, stepCurrentStroke
                    )
                    RoundtableV2Logic.StepState.PENDING -> QuadStyle(
                        "${step.stepNumber} ${step.label}", stepPendingFg, stepPendingBg, Color.TRANSPARENT
                    )
                }
                agendaStepRow.addView(TextView(activity).apply {
                    text = sText
                    textSize = 11f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(sFg)
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                    background = boxBg(dp, sBg, sStroke, 999f)
                    setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
                })
            }
            if (agenda.preparingVoteBanner.isNotEmpty()) {
                tvPreparingVoteBanner.text = agenda.preparingVoteBanner
                tvPreparingVoteBanner.visibility = View.VISIBLE
            } else {
                tvPreparingVoteBanner.visibility = View.GONE
            }

            // Row 2: 4-Stage Ordered Seat Avatar Strip + Seat Filter Toggle
            val queueSnap = RoundtableV2Logic.computeSpeakQueueSnapshot(rt)
            if (filterSeatId != null && rt.seats.none { it.seatId.equals(filterSeatId, ignoreCase = true) }) {
                filterSeatId = null
            }
            seatRow.removeAllViews()
            val chipInsetV = (4 * dp).toInt()
            val emeraldStroke = Color.parseColor(if (night) "#34D399" else "#059669")
            for (entry in queueSnap.seatEntries) {
                val seatObj = rt.seats.firstOrNull { it.seatId == entry.seatId }
                val rc = UiFormatHelper.resolveRoleColor(activity, entry.colorSlot)
                val dotColor = seatStageDotColor(entry.stage, night)
                val isSelectedFilter = filterSeatId != null && filterSeatId.equals(entry.seatId, ignoreCase = true)
                val chipFill = when {
                    entry.isActiveSpeaker -> Color.parseColor(if (night) "#0D2B22" else "#ECFDF5")
                    entry.stage == RoundtableV2Logic.SeatStage4.QUEUED_TO_SPEAK -> Color.parseColor(if (night) "#1E1B4B" else "#EEF2FF")
                    entry.stage == RoundtableV2Logic.SeatStage4.THINKING -> Color.parseColor(if (night) "#172554" else "#EFF6FF")
                    entry.stage == RoundtableV2Logic.SeatStage4.ERROR -> Color.parseColor(if (night) "#3B1519" else "#FEF2F2")
                    else -> rc.bg
                }
                val chipStroke = when {
                    isSelectedFilter -> accentBlue
                    entry.isActiveSpeaker -> emeraldStroke
                    entry.stage == RoundtableV2Logic.SeatStage4.QUEUED_TO_SPEAK -> Color.parseColor(if (night) "#6366F1" else "#A5B4FC")
                    entry.stage == RoundtableV2Logic.SeatStage4.THINKING -> accentBlueText
                    entry.stage == RoundtableV2Logic.SeatStage4.ERROR -> Color.parseColor(if (night) "#F87171" else "#DC2626")
                    else -> rc.border
                }
                val strokeW = if (isSelectedFilter || entry.isActiveSpeaker) 2f else 1f
                val chip = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    minimumHeight = (44 * dp).toInt()
                    alpha = if (entry.stage == RoundtableV2Logic.SeatStage4.INACTIVE) 0.55f else 1f
                    background = InsetDrawable(rippleBg(activity, dp, chipFill, chipStroke, 999f, strokeDp = strokeW), 0, chipInsetV, 0, chipInsetV)
                    setPadding((6 * dp).toInt(), (6 * dp).toInt(), (9 * dp).toInt(), (6 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    contentDescription = "${entry.displayName} ${entry.stateLabel}，点击按此成员筛选发言，长按插入提及"
                    setOnClickListener {
                        filterSeatId = if (isSelectedFilter) null else entry.seatId
                        renderRoom(currentRt, false)
                    }
                    setOnLongClickListener {
                        insertMemberMention(seatObj?.alias?.ifBlank { seatObj.roleBadge.ifBlank { seatObj.seatId } } ?: entry.seatId)
                        true
                    }
                }
                chip.addView(
                    buildAvatarBadge(
                        alias = seatObj?.alias ?: entry.displayName,
                        roleBadge = seatObj?.roleBadge.orEmpty(),
                        shortCode = seatObj?.shortCode.orEmpty(),
                        colorSlot = entry.colorSlot,
                        sizeDp = 24,
                        statusDotColor = dotColor
                    ),
                    LinearLayout.LayoutParams((24 * dp).toInt(), (24 * dp).toInt()).apply { marginEnd = (6 * dp).toInt() }
                )
                val labelColor = when {
                    entry.isActiveSpeaker -> Color.parseColor(if (night) "#6EE7B7" else "#047857")
                    entry.stage == RoundtableV2Logic.SeatStage4.QUEUED_TO_SPEAK -> Color.parseColor(if (night) "#A5B4FC" else "#4338CA")
                    entry.stage == RoundtableV2Logic.SeatStage4.ERROR -> Color.parseColor(if (night) "#FCA5A5" else "#B91C1C")
                    else -> primaryFg
                }
                chip.addView(TextView(activity).apply {
                    text = "${entry.displayName} · ${entry.stateLabel}"
                    textSize = 11.5f
                    fontFeatureSettings = "tnum"
                    setTypeface(null, Typeface.BOLD)
                    maxLines = 1
                    setTextColor(labelColor)
                })
                seatRow.addView(
                    chip,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        marginEnd = (6 * dp).toInt()
                    }
                )
            }

            // Bottom Single-Line Speak Queue Status Bar
            if (queueSnap.statusBar.visible) {
                tvQueueStatusText.text = queueSnap.statusBar.singleLineText
                queueStatusBarRow.visibility = View.VISIBLE
            } else {
                queueStatusBarRow.visibility = View.GONE
            }

            // Bottom control bar & interject composer policy
            val inFlight = RoundtableV2Logic.hasInFlightSeats(rt)
            val policy = RoundtableV2Logic.resolveInterjectPolicy(rt)

            statusDot.background = circleBg(
                dp,
                when {
                    isRunning -> accentBlue
                    isConverging -> Color.parseColor("#6366F1")
                    isDone -> Color.parseColor(if (night) "#4ADE80" else "#047857")
                    else -> mutedFg
                }
            )
            btnConverge.visibility = if (RoundtableV2Logic.canConvergeRoundtable(rt)) View.VISIBLE else View.GONE
            val canTriggerAnotherRound = Wave3AndroidLogic.canTriggerAnotherRound(rt)
            btnNextRound.visibility = if (canTriggerAnotherRound) View.VISIBLE else View.GONE
            btnStopAll.visibility = if (isRunning) View.VISIBLE else View.GONE

            etInterject.hint = policy.hintText
            btnSendInterject.text = policy.buttonLabel
            if (policy.limitBanner.isNotEmpty()) {
                tvCapBanner.text = policy.limitBanner
                tvCapBanner.visibility = View.VISIBLE
            } else {
                tvCapBanner.visibility = View.GONE
            }
            setControlsEnabled(!roomActionInFlight)

            // --- Build Group Chat Timeline ---
            streamBox.removeAllViews()
            liveSpeakerTimers.clear()
            val allTimelineMsgs = RoundtableV2Logic.filterGroupTimelineMessages(rt.messages, hasSummaryCard = rt.summaryCard != null)
            val displayMsgs = RoundtableV2Logic.filterMessagesBySeat(allTimelineMsgs, filterSeatId)
            val refDayMs = rt.createdAtMs.takeIf { it > 0L } ?: rt.updatedAtMs

            // Seat filter active banner
            if (filterSeatId != null) {
                val filteredSeat = rt.seats.firstOrNull { it.seatId.equals(filterSeatId, ignoreCase = true) }
                val filteredName = filteredSeat?.let { RoundtableV2Logic.seatDisplayName(it) } ?: filterSeatId.orEmpty()
                val filterBar = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    background = boxBg(
                        dp,
                        Color.parseColor(if (night) "#172554" else "#EFF6FF"),
                        Color.parseColor(if (night) "#3B82F6" else "#BFDBFE"),
                        10f
                    )
                    setPadding((10 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt())
                }
                filterBar.addView(TextView(activity).apply {
                    text = "正在仅查看 $filteredName 的发言（共 ${displayMsgs.size} 条）"
                    textSize = 12f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(accentBlueText)
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() })
                val btnClearFilter = TextView(activity).apply {
                    text = "查看全部"
                    textSize = 11.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(accentBlueText)
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    background = InsetDrawable(rippleBg(activity, dp, surfaceBg, Color.parseColor(if (night) "#3B82F6" else "#BFDBFE"), 999f), 0, (6 * dp).toInt(), 0, (6 * dp).toInt())
                    setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        filterSeatId = null
                        renderRoom(currentRt, false)
                    }
                }
                filterBar.addView(btnClearFilter)
                streamBox.addView(
                    filterBar,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (8 * dp).toInt()
                    }
                )
            }

            if (displayMsgs.isEmpty() && rt.summaryCard == null && !inFlight) {
                streamBox.addView(TextView(activity).apply {
                    text = if (filterSeatId != null) {
                        "该成员暂未公开发言。"
                    } else if (rt.seats.isEmpty() && rt.messages.isEmpty()) {
                        "正在同步圆桌会议记录…"
                    } else {
                        "已向 ${rt.seats.size} 位成员派发议题，等待群成员按序发表观点…"
                    }
                    textSize = 13f
                    gravity = Gravity.CENTER
                    setTextColor(mutedFg)
                    setPadding((8 * dp).toInt(), (16 * dp).toInt(), (8 * dp).toInt(), (16 * dp).toInt())
                })
            }

            var renderedRoundDivider = 0
            val priorHistory = mutableListOf<Wave3AndroidLogic.RoundtableMessage>()
            val activeSpeakerId = queueSnap.activeSpeakerSeatId
            val lastMsgIdForActiveSpeaker = if (isRunning && activeSpeakerId.isNotEmpty()) {
                displayMsgs.lastOrNull { it.seatId == activeSpeakerId && it.round == rt.currentRound }?.msgId
            } else null

            for (msg in displayMsgs) {
                val kindLow = msg.kind.lowercase()
                if ((kindLow == "opinion" || kindLow == "rebuttal" || kindLow == "vote") && msg.round > renderedRoundDivider) {
                    renderedRoundDivider = msg.round
                    val phaseForRound = when {
                        kindLow == "vote" || msg.votes.isNotEmpty() -> RoundtableV2Logic.PHASE_FORMAL_VOTE
                        msg.round == 1 -> RoundtableV2Logic.PHASE_INITIAL_OPINIONS
                        msg.round == 2 -> RoundtableV2Logic.PHASE_CROSS_DEBATE
                        msg.round == 3 && RoundtableV2Logic.isV3Roundtable(rt) -> RoundtableV2Logic.PHASE_FORMAL_VOTE
                        else -> RoundtableV2Logic.PHASE_FOLLOWUP
                    }
                    val dividerText = if (RoundtableV2Logic.isV3Roundtable(rt)) {
                        RoundtableV2Logic.v3RoundDividerText(
                            round = msg.round,
                            seatCount = rt.seats.size,
                            roundPhase = phaseForRound,
                            isFollowup = msg.round > 3
                        )
                    } else {
                        RoundtableV2Logic.roundDividerText(
                            round = msg.round,
                            seatCount = rt.seats.size,
                            isFollowup = msg.round >= 3
                        )
                    }
                    streamBox.addView(TextView(activity).apply {
                        text = dividerText
                        textSize = 11.5f
                        gravity = Gravity.CENTER
                        setTextColor(mutedFg)
                        setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                    })
                }

                when (kindLow) {
                    "system", "topic" -> {
                        val cleanSys = RoundtableV2Logic.stripMachineProtocolNoise(msg.content)
                        if (cleanSys.isNotEmpty()) {
                            streamBox.addView(TextView(activity).apply {
                                text = if (kindLow == "topic") "议题：$cleanSys" else cleanSys
                                textSize = 11.5f
                                gravity = Gravity.CENTER
                                setTextColor(mutedFg)
                                background = boxBg(dp, subtleBg, Color.TRANSPARENT, 999f)
                                setPadding((10 * dp).toInt(), (4 * dp).toInt(), (10 * dp).toInt(), (4 * dp).toInt())
                            }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                gravity = Gravity.CENTER_HORIZONTAL
                                topMargin = (2 * dp).toInt()
                                bottomMargin = (8 * dp).toInt()
                            })
                        }
                    }
                    "user_interject" -> {
                        val row = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.END
                        }
                        val bubble = TextView(activity).apply {
                            text = RoundtableV2Logic.stripMachineProtocolNoise(msg.content)
                            textSize = 13.5f
                            setTextColor(Color.WHITE)
                            setLineSpacing(0f, 1.32f)
                            setTextIsSelectable(true)
                            background = asymBoxBg(dp, accentBlue, Color.TRANSPARENT, 14f, 4f, 14f, 14f)
                            setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
                            maxWidth = (activity.resources.displayMetrics.widthPixels * 0.80f).toInt()
                        }
                        row.addView(bubble)
                        streamBox.addView(
                            row,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                bottomMargin = (10 * dp).toInt()
                            }
                        )
                    }
                    else -> {
                        val isHighlightedSpeakingBubble = lastMsgIdForActiveSpeaker != null && msg.msgId == lastMsgIdForActiveSpeaker
                        val row = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.TOP
                        }
                        row.addView(
                            buildAvatarBadge(msg.alias, msg.roleBadge, msg.seatId, msg.colorSlot, 32),
                            LinearLayout.LayoutParams((32 * dp).toInt(), (32 * dp).toInt()).apply {
                                marginEnd = (8 * dp).toInt()
                                topMargin = (2 * dp).toInt()
                            }
                        )
                        val rightCol = LinearLayout(activity).apply {
                            orientation = LinearLayout.VERTICAL
                        }

                        // Header Row: [#k] [@alias] [role] [发言中?] ... [HH:mm:ss · 思考 Xs]
                        val nameRow = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.CENTER_VERTICAL
                        }
                        val orderTag = RoundtableV2Logic.formatSpeakOrderTag(msg.speakOrder)
                        if (orderTag.isNotEmpty()) {
                            nameRow.addView(TextView(activity).apply {
                                text = orderTag
                                textSize = 11f
                                fontFeatureSettings = "tnum"
                                setTypeface(null, Typeface.BOLD)
                                setTextColor(Color.parseColor(if (night) "#A5B4FC" else "#4338CA"))
                                background = boxBg(
                                    dp,
                                    Color.parseColor(if (night) "#1E1B4B" else "#EEF2FF"),
                                    Color.TRANSPARENT,
                                    6f
                                )
                                setPadding((5 * dp).toInt(), (1 * dp).toInt(), (5 * dp).toInt(), (1 * dp).toInt())
                            }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                marginEnd = (5 * dp).toInt()
                            })
                        }
                        val displayWho = RoundtableV2Logic.messageAuthorDisplayName(msg)
                        nameRow.addView(TextView(activity).apply {
                            text = displayWho
                            textSize = 12.5f
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(primaryFg)
                            maxLines = 1
                            ellipsize = TextUtils.TruncateAt.END
                        }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                        if (isHighlightedSpeakingBubble) {
                            nameRow.addView(TextView(activity).apply {
                                text = "发言中"
                                textSize = 10.5f
                                setTypeface(null, Typeface.BOLD)
                                setTextColor(Color.parseColor(if (night) "#6EE7B7" else "#047857"))
                                background = boxBg(dp, Color.parseColor(if (night) "#0D2B22" else "#ECFDF5"), Color.TRANSPARENT, 999f)
                                setPadding((6 * dp).toInt(), (1.5f * dp).toInt(), (6 * dp).toInt(), (1.5f * dp).toInt())
                            }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                marginStart = (4 * dp).toInt()
                            })
                        }
                        val tsMs = if (msg.spokenAtMs > 0L) msg.spokenAtMs else msg.createdAtMs
                        val absTime = RoundtableV2Logic.formatAbsoluteSpeakTime(tsMs, refDayMs)
                        val thinkStr = RoundtableV2Logic.formatThinkingDurationShort(msg.thinkingDurationMs)
                        val metaRight = listOf(absTime, thinkStr).filter { it.isNotEmpty() }.joinToString(" · ")
                        if (metaRight.isNotEmpty()) {
                            nameRow.addView(TextView(activity).apply {
                                text = metaRight
                                textSize = 10.5f
                                fontFeatureSettings = "tnum"
                                setTextColor(mutedFg)
                                maxLines = 1
                            }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                marginStart = (6 * dp).toInt()
                            })
                        }
                        rightCol.addView(nameRow)

                        // R3 Vote Badges or R2 Stance Chips (0 bare emojis)
                        val voteBadges = RoundtableV2Logic.resolveMessageVoteBadges(msg)
                        val r2Model = if (voteBadges.isEmpty() && (msg.round == 2 || msg.kind.equals("rebuttal", ignoreCase = true) || msg.stances.isNotEmpty() || msg.finalThought.isNotBlank())) {
                            RoundtableV2Logic.resolveR2MessageModel(msg)
                        } else null

                        if (voteBadges.isNotEmpty()) {
                            val voteChipFlow = FlowChipLayout(activity).apply {
                                horizontalSpacingPx = (5 * dp).toInt()
                                verticalSpacingPx = (4 * dp).toInt()
                            }
                            for (vb in voteBadges) {
                                voteChipFlow.addView(buildVoteBadgePillView(activity, dp, night, vb, showTitle = voteBadges.size > 1))
                            }
                            rightCol.addView(
                                voteChipFlow,
                                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                    topMargin = (3 * dp).toInt()
                                }
                            )
                        } else if (r2Model != null && r2Model.stanceChips.isNotEmpty()) {
                            val stanceFlow = FlowChipLayout(activity).apply {
                                horizontalSpacingPx = (5 * dp).toInt()
                                verticalSpacingPx = (4 * dp).toInt()
                            }
                            for (scChip in r2Model.stanceChips) {
                                stanceFlow.addView(buildR2StanceChipView(activity, dp, night, scChip))
                            }
                            rightCol.addView(
                                stanceFlow,
                                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                    topMargin = (3 * dp).toInt()
                                }
                            )
                        } else {
                            val legacyStances = RoundtableV2Logic.resolveMessageStances(msg)
                            if (legacyStances.isNotEmpty()) {
                                val stanceFlow = FlowChipLayout(activity).apply {
                                    horizontalSpacingPx = (5 * dp).toInt()
                                    verticalSpacingPx = (4 * dp).toInt()
                                }
                                for (sb in legacyStances) {
                                    stanceFlow.addView(buildStancePillView(activity, dp, night, sb))
                                }
                                rightCol.addView(
                                    stanceFlow,
                                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                        topMargin = (3 * dp).toInt()
                                    }
                                )
                            }
                        }

                        // Bubble Card (single speaking bubble gets 2dp emerald highlight border)
                        val bubbleStrokeColor = if (isHighlightedSpeakingBubble) emeraldStroke else borderSubtle
                        val bubbleStrokeDp = if (isHighlightedSpeakingBubble) 2f else 1f
                        val bubbleCard = LinearLayout(activity).apply {
                            orientation = LinearLayout.VERTICAL
                            background = asymBoxBg(dp, cardBg, bubbleStrokeColor, 4f, 14f, 14f, 14f, bubbleStrokeDp)
                            setPadding((11 * dp).toInt(), (9 * dp).toInt(), (11 * dp).toInt(), (9 * dp).toInt())
                        }

                        // Light reply quote bar (for rebuttals referencing an earlier member)
                        val quote = RoundtableV2Logic.extractReplyQuote(msg, priorHistory)
                        if (quote != null) {
                            val quoteRow = LinearLayout(activity).apply {
                                orientation = LinearLayout.HORIZONTAL
                                background = boxBg(dp, subtleBg, Color.TRANSPARENT, 6f)
                                setPadding((6 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
                            }
                            quoteRow.addView(
                                View(activity).apply { setBackgroundColor(mutedFg) },
                                LinearLayout.LayoutParams((2.5f * dp).toInt().coerceAtLeast(2), ViewGroup.LayoutParams.MATCH_PARENT).apply {
                                    marginEnd = (6 * dp).toInt()
                                }
                            )
                            quoteRow.addView(TextView(activity).apply {
                                text = "${quote.targetLabel}：${RoundtableV2Logic.stripMachineProtocolNoise(quote.excerpt)}"
                                textSize = 11.5f
                                setTextColor(secFg)
                                maxLines = 1
                                ellipsize = TextUtils.TruncateAt.END
                            }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                            bubbleCard.addView(
                                quoteRow,
                                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                    bottomMargin = (6 * dp).toInt()
                                }
                            )
                        }

                        val sec = msg.structuredSections
                        val useV2Sections = sec != null && !sec.isEmpty && (r2Model == null || !r2Model.fromStructured) && voteBadges.isEmpty()
                        if (useV2Sections) {
                            if (sec!!.agrees.isNotEmpty()) {
                                appendDebateSectionBlock(
                                    activity, dp, bubbleCard, "认同",
                                    Color.parseColor(if (night) "#6EE7B7" else "#047857"),
                                    Color.parseColor(if (night) "#0D2B22" else "#ECFDF5"),
                                    primaryFg, sec.agrees.map { RoundtableV2Logic.stripMachineProtocolNoise(it) }
                                )
                            }
                            if (sec.disagrees.isNotEmpty()) {
                                appendDebateSectionBlock(
                                    activity, dp, bubbleCard, "反驳 / 保留意见",
                                    Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"),
                                    Color.parseColor(if (night) "#3B1519" else "#FEF2F2"),
                                    primaryFg, sec.disagrees.map { RoundtableV2Logic.stripMachineProtocolNoise(it) }
                                )
                            }
                            if (sec.additions.isNotEmpty()) {
                                appendDebateSectionBlock(
                                    activity, dp, bubbleCard, "补充建议",
                                    Color.parseColor(if (night) "#93C5FD" else "#1D4ED8"),
                                    Color.parseColor(if (night) "#172554" else "#EFF6FF"),
                                    primaryFg, sec.additions.map { RoundtableV2Logic.stripMachineProtocolNoise(it) }
                                )
                            }
                        } else {
                            val fullText = RoundtableV2Logic.stripMachineProtocolNoise(msg.content)
                            val isLong = fullText.length > LONG_BUBBLE_COLLAPSE_THRESHOLD
                            val isExpanded = msg.msgId in expandedMsgIds
                            if (fullText.isNotEmpty()) {
                                val tvBody = TextView(activity).apply {
                                    text = if (isLong && !isExpanded) fullText.take(LONG_BUBBLE_COLLAPSE_THRESHOLD) + "…" else fullText
                                    textSize = 13.5f
                                    setTextColor(primaryFg)
                                    setLineSpacing(0f, 1.34f)
                                    setTextIsSelectable(!isLong)
                                    if (isLong) {
                                        isClickable = false
                                        isFocusable = false
                                    }
                                }
                                bubbleCard.addView(tvBody)
                            }
                            if (isLong) {
                                val tvToggle = TextView(activity).apply {
                                    text = if (isExpanded) "收起全文 ▴\uFE0E" else "展开全文（${fullText.length} 字） ▾\uFE0E"
                                    textSize = 12f
                                    setTypeface(null, Typeface.BOLD)
                                    setTextColor(accentBlueText)
                                    gravity = Gravity.CENTER_VERTICAL
                                    minHeight = (36 * dp).toInt()
                                    setPadding(0, (6 * dp).toInt(), (8 * dp).toInt(), (2 * dp).toInt())
                                    isClickable = false
                                    isFocusable = false
                                }
                                bubbleCard.addView(tvToggle)
                                val toggleClick = View.OnClickListener {
                                    if (msg.msgId in expandedMsgIds) {
                                        expandedMsgIds.remove(msg.msgId)
                                    } else {
                                        expandedMsgIds.add(msg.msgId)
                                    }
                                    renderRoom(currentRt, false)
                                }
                                val copyFullLong = View.OnLongClickListener {
                                    val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                                    cm?.setPrimaryClip(ClipData.newPlainText("roundtable_msg", fullText))
                                    Toast.makeText(activity, "已复制该条发言", Toast.LENGTH_SHORT).show()
                                    true
                                }
                                val bubbleStateDesc = if (isExpanded) {
                                    "已展开，点按收起全文，长按复制"
                                } else {
                                    "已折叠，点按展开全文，长按复制"
                                }
                                bubbleCard.background = asymRippleBg(
                                    activity, dp, cardBg, bubbleStrokeColor, 4f, 14f, 14f, 14f, strokeDp = bubbleStrokeDp
                                )
                                bubbleCard.setPadding((11 * dp).toInt(), (9 * dp).toInt(), (11 * dp).toInt(), (9 * dp).toInt())
                                bubbleCard.isClickable = true
                                bubbleCard.isFocusable = true
                                bubbleCard.contentDescription = null
                                ViewCompat.setStateDescription(bubbleCard, bubbleStateDesc)
                                bubbleCard.setOnClickListener(toggleClick)
                                bubbleCard.setOnLongClickListener(copyFullLong)

                                val headerStateDesc = if (isExpanded) "已展开，点按收起全文" else "已折叠，点按展开全文"
                                nameRow.background = rippleBg(activity, dp, Color.TRANSPARENT, Color.TRANSPARENT, 6f)
                                nameRow.setPadding(0, 0, 0, 0)
                                nameRow.isClickable = true
                                nameRow.isFocusable = true
                                nameRow.contentDescription = null
                                ViewCompat.setStateDescription(nameRow, headerStateDesc)
                                nameRow.setOnClickListener(toggleClick)
                            }
                        }

                        // R2 Final Thought Soft-Blue Highlight Bar
                        val finalThought = r2Model?.finalThought.orEmpty()
                        if (finalThought.isNotEmpty()) {
                            val finalBox = LinearLayout(activity).apply {
                                orientation = LinearLayout.HORIZONTAL
                                background = boxBg(
                                    dp,
                                    Color.parseColor(if (night) "#172554" else "#EFF6FF"),
                                    Color.parseColor(if (night) "#264675" else "#BFDBFE"),
                                    8f
                                )
                                setPadding((8 * dp).toInt(), (6 * dp).toInt(), (9 * dp).toInt(), (6 * dp).toInt())
                            }
                            finalBox.addView(
                                View(activity).apply { setBackgroundColor(accentBlue) },
                                LinearLayout.LayoutParams((2.5f * dp).toInt().coerceAtLeast(2), ViewGroup.LayoutParams.MATCH_PARENT).apply {
                                    marginEnd = (7 * dp).toInt()
                                }
                            )
                            val fssb = android.text.SpannableStringBuilder().apply {
                                val head = "最终想法："
                                append(head)
                                setSpan(
                                    android.text.style.ForegroundColorSpan(accentBlueText),
                                    0,
                                    head.length,
                                    android.text.Spanned.SPAN_EXCLUSIVE_EXCLUSIVE
                                )
                                setSpan(
                                    android.text.style.StyleSpan(Typeface.BOLD),
                                    0,
                                    head.length,
                                    android.text.Spanned.SPAN_EXCLUSIVE_EXCLUSIVE
                                )
                                append(finalThought)
                            }
                            finalBox.addView(TextView(activity).apply {
                                text = fssb
                                textSize = 12.5f
                                setTextColor(primaryFg)
                                setLineSpacing(0f, 1.3f)
                                setTextIsSelectable(true)
                            }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                            bubbleCard.addView(
                                finalBox,
                                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                    topMargin = (7 * dp).toInt()
                                }
                            )
                        }

                        rightCol.addView(
                            bubbleCard,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                topMargin = (4 * dp).toInt()
                            }
                        )
                        row.addView(
                            rightCol,
                            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                                marginEnd = (16 * dp).toInt()
                            }
                        )
                        streamBox.addView(
                            row,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                bottomMargin = (10 * dp).toInt()
                            }
                        )
                    }
                }
                priorHistory.add(msg)
            }

            // --- Single Active Speaker Highlight Bubble (ONLY 1 speaking seat at a time; zero multi-bubble spam) ---
            if (isRunning && activeSpeakerId.isNotEmpty() && lastMsgIdForActiveSpeaker == null &&
                (filterSeatId == null || filterSeatId.equals(activeSpeakerId, ignoreCase = true))
            ) {
                val activeSeat = rt.seats.firstOrNull { it.seatId == activeSpeakerId }
                if (activeSeat != null) {
                    val nowElapsed = RoundtableV2Logic.formatElapsedSeconds(System.currentTimeMillis() - roundStartClientMs)
                    val row = LinearLayout(activity).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.TOP
                    }
                    row.addView(
                        buildAvatarBadge(
                            activeSeat.alias, activeSeat.roleBadge, activeSeat.shortCode, activeSeat.colorSlot,
                            32, seatStageDotColor(RoundtableV2Logic.SeatStage4.SPEAKING, night)
                        ),
                        LinearLayout.LayoutParams((32 * dp).toInt(), (32 * dp).toInt()).apply {
                            marginEnd = (8 * dp).toInt()
                            topMargin = (2 * dp).toInt()
                        }
                    )
                    val col = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
                    val spHead = LinearLayout(activity).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_VERTICAL
                    }
                    val orderNo = activeSeat.speakOrder.takeIf { it > 0 }
                        ?: (queueSnap.statusBar.spokenCount + 1)
                    spHead.addView(TextView(activity).apply {
                        text = "#$orderNo 发言中"
                        textSize = 10.5f
                        fontFeatureSettings = "tnum"
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(Color.parseColor(if (night) "#6EE7B7" else "#047857"))
                        background = boxBg(dp, Color.parseColor(if (night) "#0D2B22" else "#ECFDF5"), Color.TRANSPARENT, 999f)
                        setPadding((6 * dp).toInt(), (1.5f * dp).toInt(), (6 * dp).toInt(), (1.5f * dp).toInt())
                    }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        marginEnd = (5 * dp).toInt()
                    })
                    spHead.addView(TextView(activity).apply {
                        text = RoundtableV2Logic.seatDisplayName(activeSeat)
                        textSize = 12f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(primaryFg)
                    })
                    col.addView(spHead)
                    val prefix = "正在公开发言…"
                    val tvLive = TextView(activity).apply {
                        text = "$prefix $nowElapsed"
                        textSize = 12.5f
                        fontFeatureSettings = "tnum"
                        setTextColor(Color.parseColor(if (night) "#6EE7B7" else "#047857"))
                        background = asymBoxBg(
                            dp,
                            Color.parseColor(if (night) "#0D2B22" else "#ECFDF5"),
                            emeraldStroke,
                            4f, 14f, 14f, 14f,
                            strokeDp = 2f
                        )
                        setPadding((11 * dp).toInt(), (8 * dp).toInt(), (11 * dp).toInt(), (8 * dp).toInt())
                    }
                    liveSpeakerTimers.add(tvLive to prefix)
                    col.addView(
                        tvLive,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            topMargin = (3 * dp).toInt()
                        }
                    )
                    row.addView(col, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                    streamBox.addView(
                        row,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            bottomMargin = (8 * dp).toInt()
                        }
                    )
                }
            }

            // --- Failed / Timed-Out Seat Cards with "重试此席" / "单独追问此席" ---
            val failedSeats = rt.seats.filter {
                val st = RoundtableV2Logic.normalizeSeatState(it.state)
                st == RoundtableV2Logic.SEAT_FAILED || st == RoundtableV2Logic.SEAT_TIMED_OUT
            }
            for (seat in failedSeats) {
                val st = RoundtableV2Logic.normalizeSeatState(seat.state)
                val failBg = Color.parseColor(if (night) "#2B1416" else "#FEF2F2")
                val failBorder = Color.parseColor(if (night) "#7F1D1D" else "#FECACA")
                val failFg = Color.parseColor(if (night) "#FCA5A5" else "#B91C1C")
                val row = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    background = boxBg(dp, failBg, failBorder, 12f)
                    setPadding((10 * dp).toInt(), (8 * dp).toInt(), (8 * dp).toInt(), (8 * dp).toInt())
                }
                row.addView(
                    buildAvatarBadge(seat.alias, seat.roleBadge, seat.shortCode, seat.colorSlot, 28, seatStatusDotColor(st, night)),
                    LinearLayout.LayoutParams((28 * dp).toInt(), (28 * dp).toInt()).apply { marginEnd = (8 * dp).toInt() }
                )
                val reason = seat.errorReason.trim().ifEmpty {
                    if (st == RoundtableV2Logic.SEAT_TIMED_OUT) "响应超时" else "连接异常或目标忙碌"
                }
                row.addView(
                    TextView(activity).apply {
                        text = "${RoundtableV2Logic.seatDisplayName(seat)} 暂未收到回复 · $reason"
                        textSize = 12f
                        setTextColor(failFg)
                        setLineSpacing(0f, 1.25f)
                    },
                    LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() }
                )
                val showRetryBtn = Wave3AndroidLogic.canRetryRoundtableSeat(rt)
                val btnRetry = TextView(activity).apply {
                    text = if (isDone) "单独追问此席" else "重试此席"
                    textSize = 11.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(failFg)
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    maxLines = 1
                    background = InsetDrawable(
                        rippleBg(activity, dp, surfaceBg, failBorder, 999f, R.color.fed_ripple_red),
                        0, (6 * dp).toInt(), 0, (6 * dp).toInt()
                    )
                    setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    visibility = if (showRetryBtn) View.VISIBLE else View.GONE
                    setOnClickListener {
                        val blocked = Wave3AndroidLogic.retrySeatBlockedReason(currentRt)
                        if (blocked != null) {
                            Toast.makeText(activity, blocked, Toast.LENGTH_SHORT).show()
                            return@setOnClickListener
                        }
                        val curStatusUp = currentRt.status.uppercase()
                        if (curStatusUp != "DONE") {
                            runRoomAction("正在原地重试 ${RoundtableV2Logic.seatDisplayName(seat)}…", forceScrollBottom = true) {
                                app.api.retryRoundtableSeat(
                                    roundtableId = currentRt.roundtableId,
                                    seat = seat,
                                    topic = currentRt.topic,
                                    allowDirectRetry = true,
                                    hostTag = reqTag
                                ).roundtable
                            }
                        } else {
                            val curPolicy = RoundtableV2Logic.resolveInterjectPolicy(currentRt)
                            if (curPolicy.triggerRound) {
                                runRoomAction("正在向 ${RoundtableV2Logic.seatDisplayName(seat)} 单独追问…", forceScrollBottom = true) {
                                    app.api.retryRoundtableSeat(
                                        roundtableId = currentRt.roundtableId,
                                        seat = seat,
                                        topic = currentRt.topic,
                                        allowDirectRetry = false,
                                        hostTag = reqTag
                                    ).roundtable
                                }
                            } else {
                                insertMemberMention(seat.alias.ifBlank { seat.seatId })
                                val reasonMsg = curPolicy.limitBanner.ifBlank { "已预填 ${RoundtableV2Logic.seatDisplayName(seat)}" }
                                Toast.makeText(activity, reasonMsg, Toast.LENGTH_SHORT).show()
                            }
                        }
                    }
                }
                row.addView(btnRetry)
                streamBox.addView(
                    row,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (8 * dp).toInt()
                    }
                )
            }

            // --- Live Vote Tally Card during Round 3 (before Conclusion Card is finalized) ---
            val liveTallies = RoundtableV2Logic.computeLiveVoteTallies(rt)
            if (rt.summaryCard == null && liveTallies.isNotEmpty() && filterSeatId == null) {
                streamBox.addView(
                    buildVoteTallyCardView(liveTallies, isFinalized = false, finalizedAtMs = 0L, refDayMs = refDayMs),
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (8 * dp).toInt()
                    }
                )
            }

            // --- Converging Status Bubble ---
            if (isConverging) {
                streamBox.addView(TextView(activity).apply {
                    text = "正在整理各轮投票与分歧立场，生成圆桌结论…"
                    textSize = 12.5f
                    gravity = Gravity.CENTER
                    setTextColor(accentBlueText)
                    background = boxBg(dp, Color.parseColor(if (night) "#132138" else "#EFF6FF"), Color.parseColor(if (night) "#264675" else "#BFDBFE"), 10f)
                    setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (8 * dp).toInt()
                })
            }

            // --- Partitioned Conclusion Card (达成一致 / 争议保留 · 待你拍板 / 未通过议案 + 投票明细 + 一键复制纪要) ---
            val sc = rt.summaryCard
            if (sc != null && filterSeatId == null) {
                val partition = RoundtableV2Logic.buildConclusionPartition(rt)
                if (partition.voteBars.isNotEmpty()) {
                    streamBox.addView(
                        buildVoteTallyCardView(partition.voteBars, isFinalized = true, finalizedAtMs = rt.updatedAtMs, refDayMs = refDayMs),
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            bottomMargin = (8 * dp).toInt()
                        }
                    )
                }

                val emeraldFg = Color.parseColor(if (night) "#6EE7B7" else "#047857")
                val emeraldBg = Color.parseColor(if (night) "#0D2B22" else "#ECFDF5")
                val amberFg = Color.parseColor(if (night) "#FCD34D" else "#92400E")
                val amberBg = Color.parseColor(if (night) "#2E2009" else "#FFFBEB")
                val amberBorder = Color.parseColor(if (night) "#92400E" else "#FCD34D")
                val redFg = Color.parseColor(if (night) "#FCA5A5" else "#B91C1C")
                val redBg = Color.parseColor(if (night) "#3B1519" else "#FEF2F2")
                val blueCardBg = Color.parseColor(if (night) "#132138" else "#EFF6FF")
                val blueCardBorder = Color.parseColor(if (night) "#264675" else "#BFDBFE")

                val cardShell = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    background = boxBg(dp, cardBg, borderSubtle, 14f)
                    clipToOutline = true
                }
                cardShell.addView(
                    View(activity).apply { setBackgroundColor(emeraldFg) },
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (3 * dp).toInt().coerceAtLeast(3))
                )
                val sumCard = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt())
                }
                val headRow = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                headRow.addView(
                    ImageView(activity).apply {
                        setImageDrawable(FedUiHelper.buildTintedIcon(activity, R.drawable.ic_roundtable, emeraldFg, 17f))
                        importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                    },
                    LinearLayout.LayoutParams((17 * dp).toInt(), (17 * dp).toInt()).apply { marginEnd = (6 * dp).toInt() }
                )
                headRow.addView(TextView(activity).apply {
                    text = "圆桌会议结论"
                    textSize = 14.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(primaryFg)
                }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                val endClock = RoundtableV2Logic.formatAbsoluteSpeakTime(rt.updatedAtMs, refDayMs)
                headRow.addView(TextView(activity).apply {
                    text = buildString {
                        append("${rt.currentRound.coerceAtLeast(1)} 轮完毕 · ${rt.seats.size} 位成员")
                        if (endClock.isNotEmpty()) append(" · $endClock")
                    }
                    textSize = 11f
                    fontFeatureSettings = "tnum"
                    setTextColor(mutedFg)
                })
                sumCard.addView(headRow)

                // Section 1: 达成一致项 (v3 vote-backed agreedItems -> v2 fallbackConsensus)
                if (partition.agreedItems.isNotEmpty()) {
                    sumCard.addView(buildSectionCapsule(activity, dp, "✓\uFE0E 达成一致（可直接执行）", emeraldFg, emeraldBg))
                    partition.agreedItems.forEachIndexed { idx, item ->
                        val agRow = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.CENTER_VERTICAL
                            setPadding((2 * dp).toInt(), (3 * dp).toInt(), 0, (3 * dp).toInt())
                        }
                        agRow.addView(TextView(activity).apply {
                            text = "${idx + 1}. ${item.topic}"
                            textSize = 13f
                            setTextColor(primaryFg)
                            setLineSpacing(0f, 1.3f)
                            setTextIsSelectable(true)
                        }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() })
                        agRow.addView(TextView(activity).apply {
                            text = item.outcomeBadgeLabel
                            textSize = 10.5f
                            fontFeatureSettings = "tnum"
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(emeraldFg)
                            background = boxBg(dp, emeraldBg, Color.TRANSPARENT, 999f)
                            setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
                        })
                        sumCard.addView(agRow)
                    }
                } else if (partition.fallbackConsensus.isNotEmpty()) {
                    sumCard.addView(buildSectionCapsule(activity, dp, "✓\uFE0E 达成一致", emeraldFg, emeraldBg))
                    partition.fallbackConsensus.forEachIndexed { idx, line ->
                        sumCard.addView(TextView(activity).apply {
                            text = "${idx + 1}. $line"
                            textSize = 13f
                            setTextColor(primaryFg)
                            setLineSpacing(0f, 1.32f)
                            setTextIsSelectable(true)
                            setPadding((2 * dp).toInt(), (2 * dp).toInt(), 0, (2 * dp).toInt())
                        })
                    }
                }

                // Section 2: 争议保留 · 待你拍板 (hidden when unanimous)
                if (partition.disputedItems.isNotEmpty()) {
                    sumCard.addView(buildSectionCapsule(activity, dp, "争议保留 · 待你拍板", amberFg, amberBg))
                    for (disp in partition.disputedItems) {
                        val dispCard = LinearLayout(activity).apply {
                            orientation = LinearLayout.VERTICAL
                            background = boxBg(dp, amberBg, amberBorder, 10f)
                            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt())
                        }
                        val dispHead = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.CENTER_VERTICAL
                        }
                        dispHead.addView(TextView(activity).apply {
                            text = disp.topic.ifBlank { "争议议题" }
                            textSize = 13f
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(primaryFg)
                        }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() })
                        dispHead.addView(TextView(activity).apply {
                            text = "赞成 ${disp.approveCount} · 保留 ${disp.reserveCount} · 反对 ${disp.rejectCount}"
                            textSize = 10.5f
                            fontFeatureSettings = "tnum"
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(amberFg)
                        })
                        dispCard.addView(dispHead)

                        // Positions or voter breakdown
                        if (disp.positions.isNotEmpty()) {
                            for (pos in disp.positions) {
                                val posLine = LinearLayout(activity).apply {
                                    orientation = LinearLayout.HORIZONTAL
                                    gravity = Gravity.TOP
                                    setPadding(0, (4 * dp).toInt(), 0, (2 * dp).toInt())
                                }
                                posLine.addView(
                                    buildAvatarBadge(pos.seat, "", "", pos.colorSlot, 18),
                                    LinearLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt()).apply {
                                        marginEnd = (6 * dp).toInt()
                                        topMargin = (2 * dp).toInt()
                                    }
                                )
                                val prc = UiFormatHelper.resolveRoleColor(activity, pos.colorSlot)
                                val who = pos.seat.trim().let { if (it.isEmpty()) "成员" else if (it.startsWith("@")) it else "@$it" }
                                val ssb = android.text.SpannableStringBuilder().apply {
                                    append(who)
                                    setSpan(android.text.style.ForegroundColorSpan(prc.fg), 0, who.length, android.text.Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                                    setSpan(android.text.style.StyleSpan(Typeface.BOLD), 0, who.length, android.text.Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                                    append("：${RoundtableV2Logic.stripMachineProtocolNoise(pos.stance)}")
                                }
                                posLine.addView(TextView(activity).apply {
                                    text = ssb
                                    textSize = 12.5f
                                    setTextColor(secFg)
                                    setLineSpacing(0f, 1.28f)
                                    setTextIsSelectable(true)
                                }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                                dispCard.addView(posLine)
                            }
                        } else {
                            val allVoters = disp.approveVoters + disp.reserveVoters + disp.rejectVoters
                            for (v in allVoters) {
                                val posLine = LinearLayout(activity).apply {
                                    orientation = LinearLayout.HORIZONTAL
                                    gravity = Gravity.TOP
                                    setPadding(0, (3 * dp).toInt(), 0, (2 * dp).toInt())
                                }
                                posLine.addView(
                                    buildAvatarBadge(v.alias, "", v.seatId, v.colorSlot, 18),
                                    LinearLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt()).apply {
                                        marginEnd = (6 * dp).toInt()
                                        topMargin = (2 * dp).toInt()
                                    }
                                )
                                val vChoice = RoundtableV2Logic.normalizeVoteChoice(v.choice)
                                val who = v.alias.trim().ifEmpty { v.seatId }.let { if (it.startsWith("@")) it else "@$it" }
                                val reasonPart = RoundtableV2Logic.stripMachineProtocolNoise(v.reason)
                                posLine.addView(TextView(activity).apply {
                                    text = if (reasonPart.isNotEmpty()) "$who（${RoundtableV2Logic.voteChoiceLabel(vChoice)}）：$reasonPart" else "$who：${RoundtableV2Logic.voteChoiceLabel(vChoice)}"
                                    textSize = 12f
                                    setTextColor(secFg)
                                    setLineSpacing(0f, 1.26f)
                                }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                                dispCard.addView(posLine)
                            }
                        }

                        if (disp.decisionPrompt.isNotEmpty()) {
                            dispCard.addView(TextView(activity).apply {
                                text = "待拍板：${disp.decisionPrompt}"
                                textSize = 12f
                                setTypeface(null, Typeface.BOLD)
                                setTextColor(amberFg)
                                setPadding(0, (4 * dp).toInt(), 0, (2 * dp).toInt())
                            })
                        }

                        // Dispute Decision Action Chips (44dp InsetDrawable touch targets, wrap-safe on 360dp@1.3x)
                        val actionFlow = FlowChipLayout(activity).apply {
                            horizontalSpacingPx = (6 * dp).toInt()
                            verticalSpacingPx = (2 * dp).toInt()
                        }
                        val actInsetV = (6 * dp).toInt()
                        fun makeDisputeChip(label: String, fg: Int, bg: Int, stroke: Int, rippleRes: Int, onTap: () -> Unit): TextView =
                            TextView(activity).apply {
                                text = label
                                textSize = 11.5f
                                setTypeface(null, Typeface.BOLD)
                                setTextColor(fg)
                                gravity = Gravity.CENTER
                                minHeight = (44 * dp).toInt()
                                maxLines = 1
                                background = InsetDrawable(rippleBg(activity, dp, bg, stroke, 999f, rippleRes), 0, actInsetV, 0, actInsetV)
                                setPadding((10 * dp).toInt(), (9 * dp).toInt(), (10 * dp).toInt(), (9 * dp).toInt())
                                isClickable = true
                                isFocusable = true
                                setOnClickListener { onTap() }
                            }

                        actionFlow.addView(
                            makeDisputeChip(
                                label = "采纳多数意见",
                                fg = emeraldFg,
                                bg = emeraldBg,
                                stroke = Color.parseColor(if (night) "#059669" else "#6EE7B7"),
                                rippleRes = R.color.fed_ripple_blue
                            ) {
                                val prompt = RoundtableV2Logic.buildAdoptMajorityPrompt(disp)
                                prefillInterjectText(prompt, "已预填拍板决定，请确认后发送")
                            }
                        )
                        actionFlow.addView(
                            makeDisputeChip(
                                label = "点名追问分歧",
                                fg = accentBlueText,
                                bg = blueCardBg,
                                stroke = blueCardBorder,
                                rippleRes = R.color.fed_ripple_blue
                            ) {
                                val prompt = RoundtableV2Logic.buildFollowupDisputePrompt(disp)
                                prefillInterjectText(prompt, "已预填分歧追问，可微调后发送")
                            }
                        )
                        actionFlow.addView(
                            makeDisputeChip(
                                label = "驳回此案",
                                fg = redFg,
                                bg = redBg,
                                stroke = Color.parseColor(if (night) "#7F1D1D" else "#FECACA"),
                                rippleRes = R.color.fed_ripple_red
                            ) {
                                val topicSafe = disp.topic.ifBlank { "该争议议题" }
                                val prompt = "我拍板驳回「$topicSafe」，暂不采纳该方案，请按此决定调整后续执行。"
                                prefillInterjectText(prompt, "已预填驳回决定，请确认后发送")
                            }
                        )
                        dispCard.addView(
                            actionFlow,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                topMargin = (4 * dp).toInt()
                            }
                        )
                        sumCard.addView(
                            dispCard,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                bottomMargin = (6 * dp).toInt()
                            }
                        )
                    }
                } else if (partition.fallbackDivergences.isNotEmpty()) {
                    sumCard.addView(buildSectionCapsule(activity, dp, "争议保留 · 待你拍板", amberFg, amberBg))
                    for (divRow in partition.fallbackDivergences) {
                        val divCard = LinearLayout(activity).apply {
                            orientation = LinearLayout.VERTICAL
                            background = boxBg(dp, subtleBg, borderSubtle, 10f)
                            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                        }
                        divCard.addView(TextView(activity).apply {
                            text = RoundtableV2Logic.stripMachineProtocolNoise(divRow.point)
                            textSize = 13f
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(primaryFg)
                            setPadding(0, 0, 0, (4 * dp).toInt())
                        })
                        for (pos in divRow.items) {
                            val posLine = LinearLayout(activity).apply {
                                orientation = LinearLayout.HORIZONTAL
                                gravity = Gravity.TOP
                                setPadding(0, (3 * dp).toInt(), 0, (2 * dp).toInt())
                            }
                            posLine.addView(
                                buildAvatarBadge(pos.seat, "", "", pos.colorSlot, 18),
                                LinearLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt()).apply {
                                    marginEnd = (6 * dp).toInt()
                                    topMargin = (2 * dp).toInt()
                                }
                            )
                            val prc = UiFormatHelper.resolveRoleColor(activity, pos.colorSlot)
                            val ssb = android.text.SpannableStringBuilder().apply {
                                val head = "${pos.seat.ifBlank { "席位" }} · ${pos.stanceTag}"
                                append(head)
                                setSpan(android.text.style.ForegroundColorSpan(prc.fg), 0, head.length, android.text.Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                                setSpan(android.text.style.StyleSpan(Typeface.BOLD), 0, head.length, android.text.Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                                append("：${RoundtableV2Logic.stripMachineProtocolNoise(pos.reason)}")
                            }
                            posLine.addView(TextView(activity).apply {
                                text = ssb
                                textSize = 12.5f
                                setTextColor(secFg)
                                setLineSpacing(0f, 1.28f)
                                setTextIsSelectable(true)
                            }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                            divCard.addView(posLine)
                        }
                        sumCard.addView(
                            divCard,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                bottomMargin = (6 * dp).toInt()
                            }
                        )
                    }
                }

                // Section 3: 未通过议案 (rejectedItems, shown only if non-empty)
                if (partition.rejectedItems.isNotEmpty()) {
                    sumCard.addView(buildSectionCapsule(activity, dp, "✕\uFE0E 未通过议案", redFg, redBg))
                    partition.rejectedItems.forEachIndexed { idx, item ->
                        val rejRow = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.CENTER_VERTICAL
                            setPadding((2 * dp).toInt(), (2 * dp).toInt(), 0, (2 * dp).toInt())
                        }
                        rejRow.addView(TextView(activity).apply {
                            text = "${idx + 1}. ${item.topic}"
                            textSize = 12.5f
                            setTextColor(secFg)
                            setTextIsSelectable(true)
                        }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() })
                        rejRow.addView(TextView(activity).apply {
                            text = item.outcomeBadgeLabel
                            textSize = 10.5f
                            fontFeatureSettings = "tnum"
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(redFg)
                            background = boxBg(dp, redBg, Color.TRANSPARENT, 999f)
                            setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
                        })
                        sumCard.addView(rejRow)
                    }
                }

                // Section 4: 待决策事项 & 建议下一步
                if (partition.fallbackDecisionsNeeded.isNotEmpty() || partition.recommendedNextAction.isNotBlank()) {
                    val decBox = LinearLayout(activity).apply {
                        orientation = LinearLayout.VERTICAL
                        background = boxBg(dp, blueCardBg, blueCardBorder, 10f)
                        setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                    }
                    decBox.addView(TextView(activity).apply {
                        text = "后续行动建议"
                        textSize = 12f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(accentBlueText)
                        setPadding(0, 0, 0, (4 * dp).toInt())
                    })
                    partition.fallbackDecisionsNeeded.forEachIndexed { idx, line ->
                        decBox.addView(TextView(activity).apply {
                            text = "${idx + 1}. $line"
                            textSize = 13f
                            setTextColor(primaryFg)
                            setLineSpacing(0f, 1.3f)
                            setTextIsSelectable(true)
                            setPadding(0, (1 * dp).toInt(), 0, (2 * dp).toInt())
                        })
                    }
                    if (partition.recommendedNextAction.isNotBlank()) {
                        decBox.addView(TextView(activity).apply {
                            text = "建议下一步：${partition.recommendedNextAction}"
                            textSize = 12.5f
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(accentBlueText)
                            setPadding(0, (4 * dp).toInt(), 0, 0)
                        })
                    }
                    sumCard.addView(
                        decBox,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            topMargin = (8 * dp).toInt()
                        }
                    )
                }

                // Bottom Decision CTA Row (360dp@1.3x zero clip, 44dp minHeight)
                val stackCtas = activity.resources.configuration.fontScale >= 1.25f
                val ctaRow = LinearLayout(activity).apply {
                    orientation = if (stackCtas) LinearLayout.VERTICAL else LinearLayout.HORIZONTAL
                    setPadding(0, (10 * dp).toInt(), 0, 0)
                }
                val btnDebateMore = MaterialButton(activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
                    text = "就分歧再聊一轮"
                    textSize = 12.5f
                    minHeight = (44 * dp).toInt()
                    minWidth = 0
                    minimumWidth = 0
                    insetTop = 0
                    insetBottom = 0
                    maxLines = 2
                    setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
                    setTextColor(primaryFg)
                    setOnClickListener {
                        val curPolicy = RoundtableV2Logic.resolveInterjectPolicy(currentRt)
                        if (!curPolicy.triggerRound) {
                            val reason = curPolicy.limitBanner.ifBlank { curPolicy.hintText }
                            Toast.makeText(activity, reason, Toast.LENGTH_SHORT).show()
                            return@setOnClickListener
                        }
                        triggerInterject(RoundtableV2Logic.buildDebateDivergencePrompt(currentRt), explicitTargets = emptyList())
                    }
                }
                val btnAdopt = MaterialButton(activity).apply {
                    text = if (onAdoptConsensus != null) "采纳共识并执行" else "采纳并复制结论"
                    textSize = 12.5f
                    minHeight = (44 * dp).toInt()
                    minWidth = 0
                    minimumWidth = 0
                    insetTop = 0
                    insetBottom = 0
                    maxLines = 2
                    setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
                    backgroundTintList = ColorStateList.valueOf(accentBlue)
                    setTextColor(Color.WHITE)
                    setOnClickListener {
                        val adopted = RoundtableV2Logic.stripMachineProtocolNoise(
                            RoundtableV2Logic.buildFullConclusionMarkdown(currentRt)
                        )
                        val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                        cm?.setPrimaryClip(ClipData.newPlainText("roundtable_consensus", adopted))
                        if (onAdoptConsensus != null) {
                            onAdoptConsensus.invoke(adopted)
                            GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
                            Toast.makeText(activity, "已将圆桌结论填入输入框", Toast.LENGTH_SHORT).show()
                        } else {
                            Toast.makeText(activity, "已复制圆桌结论", Toast.LENGTH_SHORT).show()
                        }
                    }
                }
                if (stackCtas) {
                    ctaRow.addView(btnAdopt, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (6 * dp).toInt()
                    })
                    ctaRow.addView(btnDebateMore, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
                } else {
                    ctaRow.addView(btnDebateMore, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
                    ctaRow.addView(btnAdopt, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.15f))
                }
                sumCard.addView(ctaRow)

                val btnCopyMinutes = TextView(activity).apply {
                    text = "一键复制完整 Markdown 纪要"
                    textSize = 12f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(accentBlueText)
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    background = InsetDrawable(rippleBg(activity, dp, Color.TRANSPARENT, Color.TRANSPARENT, 8f), 0, (4 * dp).toInt(), 0, (4 * dp).toInt())
                    setPadding((8 * dp).toInt(), (8 * dp).toInt(), (8 * dp).toInt(), (8 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        val md = RoundtableV2Logic.buildFullMinutesMarkdown(currentRt)
                        val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                        cm?.setPrimaryClip(ClipData.newPlainText("roundtable_minutes_md", md))
                        Toast.makeText(activity, "已复制完整 Markdown 纪要", Toast.LENGTH_SHORT).show()
                    }
                }
                sumCard.addView(btnCopyMinutes, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (2 * dp).toInt()
                })

                cardShell.addView(sumCard)
                streamBox.addView(
                    cardShell,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (6 * dp).toInt()
                    }
                )
            } else if ((isDone || rt.status.equals("STOPPED", ignoreCase = true) || rt.status.equals("TIMED_OUT", ignoreCase = true)) &&
                allTimelineMsgs.isNotEmpty()
            ) {
                // Replay copy minutes button even when summaryCard is absent or user filtered by seat
                val btnCopyReplay = TextView(activity).apply {
                    text = "一键复制完整 Markdown 纪要"
                    textSize = 12f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(accentBlueText)
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    background = InsetDrawable(rippleBg(activity, dp, cardBg, borderSubtle, 10f), 0, (4 * dp).toInt(), 0, (4 * dp).toInt())
                    setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        val md = RoundtableV2Logic.buildFullMinutesMarkdown(currentRt)
                        val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                        cm?.setPrimaryClip(ClipData.newPlainText("roundtable_minutes_md", md))
                        Toast.makeText(activity, "已复制完整 Markdown 纪要", Toast.LENGTH_SHORT).show()
                    }
                }
                streamBox.addView(
                    btnCopyReplay,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        topMargin = (4 * dp).toInt()
                        bottomMargin = (4 * dp).toInt()
                    }
                )
            }

            updateControlTickerText(rt)

            val hasNewContent = rt.messages.size > prevMsgCount || (!prevHasSummary && rt.summaryCard != null)
            if (forceScrollBottom || (hasNewContent && !userScrolledUp)) {
                scroll.post {
                    if (isAlive()) scroll.fullScroll(View.FOCUS_DOWN)
                }
            }
        }

        // --- Button Listeners ---
        btnMention.setOnClickListener {
            val options = currentRt.seats.map { seat ->
                val name = RoundtableV2Logic.seatDisplayName(seat)
                val st = RoundtableV2Logic.seatStateLabel(seat.state)
                val sub = buildString {
                    if (seat.roleBadge.isNotBlank()) append(seat.roleBadge).append(" · ")
                    append(st)
                    append(" · 点击插入提及")
                }
                ThemeHelper.SheetAction(title = name, subtitle = sub) {
                    insertMemberMention(seat.alias.ifBlank { seat.roleBadge.ifBlank { seat.seatId } })
                }
            }
            if (options.isEmpty()) return@setOnClickListener
            val dlg = ThemeHelper.showActionSheet(
                context = activity,
                title = "选择要 @ 追问的群成员",
                subtitle = "留空不 @ 则向全员广播补充或开启下一轮",
                options = options
            )
            dlg.behavior.isDraggable = false
            GlobalMoreSheetHelper.showOverlaySheet(activity, dlg)
        }

        btnSendInterject.setOnClickListener {
            triggerInterject(etInterject.text?.toString().orEmpty(), explicitTargets = null, clearInputOnSuccess = true)
        }

        btnConverge.setOnClickListener {
            runRoomAction("正在收敛圆桌结论…", forceScrollBottom = true) {
                app.api.convergeRoundtable(currentRt.roundtableId, reqTag)
            }
        }

        btnNextRound.setOnClickListener {
            val blocked = Wave3AndroidLogic.nextRoundBlockedReason(currentRt)
            if (blocked != null) {
                Toast.makeText(activity, blocked, Toast.LENGTH_SHORT).show()
                return@setOnClickListener
            }
            if (currentRt.status.equals("RUNNING", ignoreCase = true) && currentRt.currentRound < currentRt.maxRounds) {
                runRoomAction("正在推进至第 ${currentRt.currentRound + 1} 轮…", forceScrollBottom = true) {
                    app.api.advanceRoundtableNext(currentRt.roundtableId, reqTag)
                }
            } else {
                triggerInterject(RoundtableV2Logic.buildDebateDivergencePrompt(currentRt), explicitTargets = emptyList())
            }
        }

        btnStopAll.setOnClickListener {
            val cbCtrlC = CheckBox(activity).apply {
                text = "同时向仍在思考的本机席位发送 Ctrl+C"
                textSize = 13f
                setTextColor(primaryFg)
                isChecked = false
            }
            val (confirmSheet, confirmRoot) = ThemeHelper.createStyledSheet(activity)
            confirmSheet.behavior.isDraggable = false
            confirmRoot.addView(
                ThemeHelper.createSheetHeader(
                    activity,
                    "停止本场圆桌讨论？",
                    "立即停止后续并发派发并清理尚未发出的圆桌排队消息"
                )
            )
            confirmRoot.addView(cbCtrlC, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (12 * dp).toInt()
            })
            val row = LinearLayout(activity).apply { orientation = LinearLayout.HORIZONTAL }
            val bCancel = MaterialButton(activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
                text = "取消"
                minHeight = (48 * dp).toInt()
                insetTop = 0
                insetBottom = 0
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setOnClickListener { confirmSheet.dismiss() }
            }
            val bStop = MaterialButton(activity).apply {
                text = "确认停止"
                minHeight = (48 * dp).toInt()
                insetTop = 0
                insetBottom = 0
                backgroundTintList = ColorStateList.valueOf(Color.parseColor("#DC2626"))
                setTextColor(Color.WHITE)
                setOnClickListener {
                    val sendCtrlC = cbCtrlC.isChecked
                    confirmSheet.dismiss()
                    runRoomAction("正在停止圆桌讨论…") {
                        app.api.stopRoundtable(currentRt.roundtableId, sendCtrlC, reqTag)
                    }
                }
            }
            row.addView(bCancel, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (10 * dp).toInt() })
            row.addView(bStop, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.2f))
            confirmRoot.addView(row)
            ThemeHelper.applyBottomSheetInsets(confirmRoot)
            confirmSheet.setContentView(confirmRoot)
            GlobalMoreSheetHelper.showOverlaySheet(activity, confirmSheet)
        }

        fun launchBackfillFetch() {
            refreshJob = scope.launch {
                val writeGuard = app.encryptedSnapshotCache.captureWriteGuard(reqTag)
                val fresh = try {
                    withContext(Dispatchers.IO) {
                        val rec = app.api.getRoundtable(currentRt.roundtableId, reqTag)
                        RoundtableSnapshotCacheLogic.syncAfterServerFetch(
                            snapshotCache = app.encryptedSnapshotCache,
                            hostTag = reqTag,
                            rt = rec,
                            writeGuard = writeGuard
                        )
                        rec
                    }
                } catch (e: CancellationException) {
                    throw e
                } catch (_: Throwable) {
                    null
                }
                if (!isAlive()) {
                    gapBackfill.reset()
                    return@launch
                }
                val res = gapBackfill.onFetchCompleted(
                    current = currentRt,
                    fresh = fresh,
                    actionInFlight = roomActionInFlight
                )
                if (res.applySnapshot) {
                    roomRenderSeq++
                    renderRoom(res.updatedRecord, false)
                    ensurePollingActive()
                } else if (res.updatedRecord !== currentRt) {
                    currentRt = res.updatedRecord
                }
                if (res.shouldFollowupBackfill) {
                    if (fresh == null) delay(500L)
                    if (isAlive()) launchBackfillFetch() else gapBackfill.reset()
                }
            }
        }

        scheduleGapBackfill = {
            if (isAlive() && gapBackfill.requestBackfill()) {
                launchBackfillFetch()
            }
        }

        // --- Real-time WS `roundtable_updated` Subscriber (event_seq monotonic dedup + gap backfill) ---
        val wsListener = RoundtableV2Logic.RoundtableEventListener { evHostId, event ->
            if (!isAlive() || evHostId != reqTag.hostId || event.roundtableId != currentRt.roundtableId) return@RoundtableEventListener
            val merged = RoundtableV2Logic.mergeRoundtableUpdateEvent(currentRt, event)
            if (merged.applied) {
                roomRenderSeq++
                renderRoom(merged.roundtable, false)
                ensurePollingActive()
                if (EncryptedSnapshotCache.isRoundtableFinishedState(merged.roundtable.status) &&
                    (merged.roundtable.messages.isNotEmpty() || merged.roundtable.summaryCard != null)
                ) {
                    val finishedSnap = merged.roundtable
                    val wsGuard = app.encryptedSnapshotCache.captureWriteGuard(reqTag)
                    snapshotWriteJob?.cancel()
                    snapshotWriteJob = scope.launch(Dispatchers.IO) {
                        RoundtableSnapshotCacheLogic.saveIfFinished(
                            snapshotCache = app.encryptedSnapshotCache,
                            hostTag = reqTag,
                            rt = finishedSnap,
                            writeGuard = wsGuard
                        )
                    }
                }
            }
            if (merged.needsFullRefresh) {
                scheduleGapBackfill()
            }
        }

        ensurePollingActive = {
            val active = currentRt.status.equals("RUNNING", ignoreCase = true) ||
                currentRt.status.equals("CONVERGING", ignoreCase = true)
            if (active && pollJob?.isActive != true && isAlive()) {
                pollJob = scope.launch {
                    while (isActive && isAlive()) {
                        delay(4_000L)
                        if (!isAlive()) break
                        if (!roomActionInFlight && actionJob?.isActive != true && !gapBackfill.inFlight) {
                            val seqBefore = roomRenderSeq
                            val pollGuard = app.encryptedSnapshotCache.captureWriteGuard(reqTag)
                            runCatching {
                                val fresh = withContext(Dispatchers.IO) {
                                    val rec = app.api.getRoundtable(currentRt.roundtableId, reqTag)
                                    RoundtableSnapshotCacheLogic.syncAfterServerFetch(
                                        snapshotCache = app.encryptedSnapshotCache,
                                        hostTag = reqTag,
                                        rt = rec,
                                        writeGuard = pollGuard
                                    )
                                    rec
                                }
                                if (isAlive() && !roomActionInFlight && !gapBackfill.inFlight &&
                                    ((fresh.eventSeq > 0L && fresh.eventSeq >= currentRt.eventSeq) ||
                                        (fresh.eventSeq == 0L && roomRenderSeq == seqBefore))
                                ) {
                                    roomRenderSeq++
                                    renderRoom(fresh, false)
                                }
                            }
                        }
                        if (!currentRt.status.equals("RUNNING", ignoreCase = true) &&
                            !currentRt.status.equals("CONVERGING", ignoreCase = true)
                        ) {
                            break
                        }
                    }
                }
            }
        }

        sheet.setOnDismissListener {
            closed = true
            gapBackfill.reset()
            RoundtableV2Logic.unregisterEventListener(wsListener)
            pollJob?.cancel()
            tickerJob?.cancel()
            actionJob?.cancel()
            refreshJob?.cancel()
            snapshotHydrateJob?.cancel()
            snapshotWriteJob?.cancel()
        }

        renderRoom(currentRt, true)
        sheet.setContentView(root)
        if (!GlobalMoreSheetHelper.pushPageAndShow(
                activity = activity,
                routeKey = "rt_room",
                dialog = sheet,
                reopenSelf = { showRoundtableRoomSheet(activity, scope, currentRt, onAdoptConsensus) }
            )
        ) {
            return null
        }

        // Instant replay hydration from EncryptedSnapshotCache for finished roundtables (DONE/STOPPED),
        // followed immediately by authoritative server sync via scheduleGapBackfill().
        if (currentRt.messages.isEmpty()) {
            val targetId = currentRt.roundtableId
            snapshotHydrateJob = scope.launch {
                val cached = withContext(Dispatchers.IO) {
                    RoundtableSnapshotCacheLogic.tryReadFinishedSnapshot(
                        snapshotCache = app.encryptedSnapshotCache,
                        hostTag = reqTag,
                        roundtableId = targetId
                    )
                }
                if (cached != null && isAlive() && !roomActionInFlight && currentRt.messages.isEmpty()) {
                    val (selected, shouldRender) = RoundtableV2Logic.selectMonotonicRoundtable(currentRt, cached)
                    if (shouldRender && (selected.messages.isNotEmpty() || selected.summaryCard != null)) {
                        roomRenderSeq++
                        renderRoom(selected, true)
                    }
                }
            }
        }

        RoundtableV2Logic.registerEventListener(wsListener)
        ensurePollingActive()

        // 1s lightweight timer tick for live thinking elapsed seconds & deadline countdown (no DOM rebuild)
        tickerJob = scope.launch {
            while (isActive && isAlive()) {
                delay(1_000L)
                if (!isAlive()) break
                if (currentRt.status.equals("RUNNING", ignoreCase = true) ||
                    currentRt.status.equals("CONVERGING", ignoreCase = true)
                ) {
                    updateControlTickerText(currentRt)
                }
            }
        }

        // Immediate sync once opened via unified gapBackfill controller so concurrent WS gaps never get dropped
        scheduleGapBackfill()
        return sheet
    }

    private data class QuadStyle(
        val text: String,
        val fg: Int,
        val bg: Int,
        val stroke: Int
    )

    private fun buildSectionCapsule(ctx: Context, dp: Float, title: String, fg: Int, bg: Int): TextView =
        TextView(ctx).apply {
            text = title
            textSize = 11.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(fg)
            background = boxBg(dp, bg, Color.TRANSPARENT, 999f)
            setPadding((9 * dp).toInt(), (3 * dp).toInt(), (9 * dp).toInt(), (3 * dp).toInt())
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (9 * dp).toInt()
                bottomMargin = (5 * dp).toInt()
            }
        }

    private fun buildR2StanceChipView(
        ctx: Context,
        dp: Float,
        night: Boolean,
        chip: RoundtableV2Logic.R2StanceChip
    ): TextView {
        val (fg, bg) = when (chip.position) {
            RoundtableV2Logic.R2StancePosition.SUPPORT ->
                Color.parseColor(if (night) "#6EE7B7" else "#047857") to Color.parseColor(if (night) "#0D2B22" else "#ECFDF5")
            RoundtableV2Logic.R2StancePosition.OPPOSE ->
                Color.parseColor(if (night) "#FCA5A5" else "#B91C1C") to Color.parseColor(if (night) "#3B1519" else "#FEF2F2")
            RoundtableV2Logic.R2StancePosition.RESERVE ->
                Color.parseColor(if (night) "#FCD34D" else "#92400E") to Color.parseColor(if (night) "#2E2009" else "#FFFBEB")
        }
        return TextView(ctx).apply {
            text = chip.label
            textSize = 10.5f
            setTypeface(null, Typeface.BOLD)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setTextColor(fg)
            background = boxBg(dp, bg, Color.TRANSPARENT, 999f)
            setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
        }
    }

    private fun buildVoteBadgePillView(
        ctx: Context,
        dp: Float,
        night: Boolean,
        badge: RoundtableV2Logic.MessageVoteBadge,
        showTitle: Boolean
    ): TextView {
        val (fg, bg) = when (badge.choice) {
            RoundtableV2Logic.VoteChoice.APPROVE ->
                Color.parseColor(if (night) "#6EE7B7" else "#047857") to Color.parseColor(if (night) "#0D2B22" else "#ECFDF5")
            RoundtableV2Logic.VoteChoice.REJECT ->
                Color.parseColor(if (night) "#FCA5A5" else "#B91C1C") to Color.parseColor(if (night) "#3B1519" else "#FEF2F2")
            RoundtableV2Logic.VoteChoice.RESERVE ->
                Color.parseColor(if (night) "#FCD34D" else "#92400E") to Color.parseColor(if (night) "#2E2009" else "#FFFBEB")
        }
        val labelText = if (showTitle && badge.title.isNotBlank()) {
            val shortTitle = if (badge.title.length > 14) badge.title.take(13) + "…" else badge.title
            "$shortTitle · ${badge.label}"
        } else {
            badge.label
        }
        return TextView(ctx).apply {
            text = labelText
            textSize = 10.5f
            setTypeface(null, Typeface.BOLD)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setTextColor(fg)
            background = boxBg(dp, bg, Color.TRANSPARENT, 999f)
            setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
        }
    }

    private fun buildStancePillView(
        ctx: Context,
        dp: Float,
        night: Boolean,
        badge: RoundtableV2Logic.StanceBadge
    ): TextView {
        val (fg, bg) = when (badge.kind) {
            RoundtableV2Logic.StanceKind.OPENING ->
                Color.parseColor(if (night) "#CBD5E1" else "#475569") to Color.parseColor(if (night) "#1E293B" else "#F1F5F9")
            RoundtableV2Logic.StanceKind.AGREE ->
                Color.parseColor(if (night) "#6EE7B7" else "#047857") to Color.parseColor(if (night) "#0D2B22" else "#ECFDF5")
            RoundtableV2Logic.StanceKind.DISAGREE ->
                Color.parseColor(if (night) "#FCA5A5" else "#B91C1C") to Color.parseColor(if (night) "#3B1519" else "#FEF2F2")
            RoundtableV2Logic.StanceKind.RESERVE ->
                Color.parseColor(if (night) "#FCD34D" else "#92400E") to Color.parseColor(if (night) "#2E2009" else "#FFFBEB")
            RoundtableV2Logic.StanceKind.SUPPLEMENT ->
                Color.parseColor(if (night) "#93C5FD" else "#1D4ED8") to Color.parseColor(if (night) "#172554" else "#EFF6FF")
        }
        return TextView(ctx).apply {
            text = badge.label
            textSize = 10.5f
            setTypeface(null, Typeface.BOLD)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setTextColor(fg)
            background = boxBg(dp, bg, Color.TRANSPARENT, 999f)
            setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
        }
    }

    private fun appendDebateSectionBlock(
        ctx: Context,
        dp: Float,
        parent: LinearLayout,
        label: String,
        fg: Int,
        bg: Int,
        bodyFg: Int,
        lines: List<String>
    ) {
        parent.addView(TextView(ctx).apply {
            text = label
            textSize = 11f
            setTypeface(null, Typeface.BOLD)
            setTextColor(fg)
            background = boxBg(dp, bg, Color.TRANSPARENT, 6f)
            setPadding((6 * dp).toInt(), (2 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt())
        }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            topMargin = if (parent.childCount > 0) (6 * dp).toInt() else 0
            bottomMargin = (3 * dp).toInt()
        })
        for (line in lines) {
            parent.addView(TextView(ctx).apply {
                text = "• $line"
                textSize = 13f
                setTextColor(bodyFg)
                setLineSpacing(0f, 1.32f)
                setTextIsSelectable(true)
                setPadding((2 * dp).toInt(), (1 * dp).toInt(), 0, (2 * dp).toInt())
            })
        }
    }

    private fun seatStageDotColor(stage: RoundtableV2Logic.SeatStage4, night: Boolean): Int = when (stage) {
        RoundtableV2Logic.SeatStage4.THINKING -> Color.parseColor(if (night) "#60A5FA" else "#2563EB")
        RoundtableV2Logic.SeatStage4.QUEUED_TO_SPEAK -> Color.parseColor(if (night) "#A5B4FC" else "#4338CA")
        RoundtableV2Logic.SeatStage4.SPEAKING -> Color.parseColor(if (night) "#34D399" else "#059669")
        RoundtableV2Logic.SeatStage4.SPOKEN -> Color.parseColor(if (night) "#34D399" else "#047857")
        RoundtableV2Logic.SeatStage4.ERROR -> Color.parseColor(if (night) "#F87171" else "#DC2626")
        RoundtableV2Logic.SeatStage4.INACTIVE -> Color.parseColor("#64748B")
    }

    private fun seatStatusDotColor(state: String, night: Boolean): Int = when (RoundtableV2Logic.normalizeSeatState(state)) {
        RoundtableV2Logic.SEAT_QUEUED -> Color.parseColor(if (night) "#FBBF24" else "#D97706")
        RoundtableV2Logic.SEAT_THINKING -> Color.parseColor(if (night) "#60A5FA" else "#2563EB")
        RoundtableV2Logic.SEAT_QUEUED_TO_SPEAK -> Color.parseColor(if (night) "#A5B4FC" else "#4338CA")
        RoundtableV2Logic.SEAT_SPEAKING -> Color.parseColor(if (night) "#34D399" else "#059669")
        RoundtableV2Logic.SEAT_REPLIED -> Color.parseColor(if (night) "#34D399" else "#047857")
        RoundtableV2Logic.SEAT_FAILED -> Color.parseColor(if (night) "#F87171" else "#DC2626")
        RoundtableV2Logic.SEAT_TIMED_OUT -> Color.parseColor(if (night) "#FBBF24" else "#D97706")
        else -> Color.parseColor("#64748B")
    }

    private fun hubStatusVisual(rt: Wave3AndroidLogic.RoundtableRecord, night: Boolean): Triple<String, Int, Int> {
        return when (rt.status.trim().uppercase()) {
            "RUNNING" -> Triple(
                "进行中 · 第 ${rt.currentRound.coerceAtLeast(1)}/${rt.maxRounds.coerceAtLeast(rt.currentRound).coerceAtLeast(1)} 轮",
                Color.parseColor(if (night) "#A5B4FC" else "#4338CA"),
                Color.parseColor(if (night) "#1E1B4B" else "#EEF2FF")
            )
            "CONVERGING" -> Triple(
                "收敛结论中",
                Color.parseColor(if (night) "#93C5FD" else "#1D4ED8"),
                Color.parseColor(if (night) "#172554" else "#EFF6FF")
            )
            "DONE" -> Triple(
                "已达成结论",
                Color.parseColor(if (night) "#6EE7B7" else "#047857"),
                Color.parseColor(if (night) "#0D2B22" else "#ECFDF5")
            )
            "TIMED_OUT" -> Triple(
                "部分超时",
                Color.parseColor(if (night) "#FCD34D" else "#92400E"),
                Color.parseColor(if (night) "#2E2009" else "#FFFBEB")
            )
            else -> Triple(
                "已停止",
                Color.parseColor(if (night) "#CBD5E1" else "#475569"),
                Color.parseColor(if (night) "#1E293B" else "#F1F5F9")
            )
        }
    }

    private fun phaseVisual(rt: Wave3AndroidLogic.RoundtableRecord, night: Boolean): Triple<String, Int, Int> {
        val label = RoundtableV2Logic.phaseBadgeLabel(rt)
        val statusUp = rt.status.trim().uppercase()
        if (statusUp == "STOPPED") {
            return Triple(
                label,
                Color.parseColor(if (night) "#CBD5E1" else "#475569"),
                Color.parseColor(if (night) "#1E293B" else "#F1F5F9")
            )
        }
        if (statusUp == "TIMED_OUT") {
            return Triple(
                label,
                Color.parseColor(if (night) "#FCD34D" else "#92400E"),
                Color.parseColor(if (night) "#2E2009" else "#FFFBEB")
            )
        }
        return when (RoundtableV2Logic.resolveEffectivePhase(rt)) {
            RoundtableV2Logic.PHASE_COMPLETED -> Triple(
                label,
                Color.parseColor(if (night) "#6EE7B7" else "#047857"),
                Color.parseColor(if (night) "#0D2B22" else "#ECFDF5")
            )
            RoundtableV2Logic.PHASE_CROSS_DEBATE,
            RoundtableV2Logic.PHASE_PREPARING_VOTE,
            RoundtableV2Logic.PHASE_FOLLOWUP -> Triple(
                label,
                Color.parseColor(if (night) "#A5B4FC" else "#4338CA"),
                Color.parseColor(if (night) "#1E1B4B" else "#EEF2FF")
            )
            RoundtableV2Logic.PHASE_FORMAL_VOTE -> Triple(
                label,
                Color.parseColor(if (night) "#93C5FD" else "#1D4ED8"),
                Color.parseColor(if (night) "#172554" else "#EFF6FF")
            )
            else -> Triple(
                label,
                Color.parseColor(if (night) "#93C5FD" else "#1D4ED8"),
                Color.parseColor(if (night) "#172554" else "#EFF6FF")
            )
        }
    }
}
