package io.qzz.ifly.agychat.voice

import android.content.Context
import android.os.SystemClock
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.HostTag
import io.qzz.ifly.agychat.data.DiagLogStore
import io.qzz.ifly.agychat.data.DiagSyncAgent
import org.json.JSONObject
import java.util.UUID
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit
import kotlin.math.round

/**
 * Privacy-safe per-turn Android voice E2E performance tracker.
 *
 * Security & privacy invariants:
 * - Never captures raw audio bytes, ASR text, assistant replies, or tokens.
 * - Only captures monotonic elapsed timings, char counts, byte counts, stage ratios, and short error tags.
 * - Zero overhead when disabled: callers do not instantiate this class at all when toggle is off.
 */
class VoiceTurnPerfTracker(
    val traceId: String,
    val turnId: String,
    val voiceSessionId: String,
    val engineMode: String,
    val audioRoute: String,
    val hostTag: HostTag,
    val appVersion: String,
    val deviceLabel: String,
    val bargeInTriggerMs: Long = 0L
) {
    private val lock = Any()
    private val createdAtWallMs: Long = System.currentTimeMillis()
    private val createdAtMonoMs: Long = SystemClock.elapsedRealtime()

    val createdAtMono: Long
        get() = createdAtMonoMs

    fun isDeferredWaitingPush(): Boolean = synchronized(lock) {
        deferredToPush && pushReceivedMono == 0L
    }

    fun discardWithoutReporting() {
        synchronized(lock) {
            flushed = true
        }
    }

    private var model: String = ""
    private var routeSource: String = ""
    private var effectiveEngineMode: String = engineMode

    // Capture & ASR monotonic timings
    private var captureStartMono: Long = 0L
    private var captureEndMono: Long = 0L
    private var asrStartMono: Long = 0L
    private var asrEndMono: Long = 0L
    private var asrCpuAccumMs: Long = 0L
    private var asrFinalizeMs: Long = 0L
    private var asrChars: Int = 0
    private var commitAtMono: Long = 0L

    // Network & push timings
    private var netReqStartMono: Long = 0L
    private var netFirstByteMono: Long = 0L
    private var netFirstDeltaMono: Long = 0L
    private var netDoneMono: Long = 0L
    private var deferredToPush: Boolean = false
    private var pushReceivedMono: Long = 0L

    // TTS synthesis timings
    private var ttsSynthStartMono: Long = 0L
    private var ttsFirstSynthEndMono: Long = 0L
    private var ttsSynthEndMono: Long = 0L
    private var ttsFirstFallback: Boolean = false
    private var ttsProviderEdge: Boolean = false
    private var ttsProviderSystem: Boolean = false
    private var ttsSentenceCount: Int = 0
    private var ttsAudioBytes: Int = 0

    // Audio playback timings
    private var playStartMono: Long = 0L
    private var playEndMono: Long = 0L
    private var replyChars: Int = 0

    // Outcome
    private var status: String = "ok"
    private var errorStage: String = ""
    private var errorKind: String = ""
    private var flushed: Boolean = false

    fun setCaptureAndAsrMetrics(
        captureStartMonoMs: Long,
        captureEndMonoMs: Long,
        asrStartMonoMs: Long,
        asrEndMonoMs: Long,
        asrCpuMs: Long,
        asrFinalizeDurationMs: Long,
        asrCharCount: Int,
        commitMonoMs: Long
    ) {
        synchronized(lock) {
            captureStartMono = captureStartMonoMs
            captureEndMono = captureEndMonoMs
            asrStartMono = asrStartMonoMs
            asrEndMono = asrEndMonoMs
            asrCpuAccumMs = asrCpuMs.coerceAtLeast(0L)
            asrFinalizeMs = asrFinalizeDurationMs.coerceAtLeast(0L)
            asrChars = asrCharCount.coerceAtLeast(0)
            commitAtMono = commitMonoMs
        }
    }

    fun markNetRequestStart() {
        val now = SystemClock.elapsedRealtime()
        synchronized(lock) {
            if (netReqStartMono == 0L) netReqStartMono = now
        }
    }

    fun markNetFirstByte() {
        val now = SystemClock.elapsedRealtime()
        synchronized(lock) {
            if (netFirstByteMono == 0L) netFirstByteMono = now
        }
    }

    fun markEngineInfo(engine: String, mod: String, src: String) {
        synchronized(lock) {
            if (engine.isNotBlank()) effectiveEngineMode = engine.take(32)
            if (mod.isNotBlank()) model = mod.take(64)
            if (src.isNotBlank()) routeSource = src.take(32)
        }
    }

    fun markNetFirstDelta() {
        val now = SystemClock.elapsedRealtime()
        synchronized(lock) {
            if (netFirstByteMono == 0L) netFirstByteMono = now
            if (netFirstDeltaMono == 0L) netFirstDeltaMono = now
        }
    }

    fun markNetDone(deferred: Boolean, fullReplyChars: Int) {
        val now = SystemClock.elapsedRealtime()
        synchronized(lock) {
            if (netDoneMono == 0L) netDoneMono = now
            if (deferred) deferredToPush = true
            if (fullReplyChars > 0) replyChars = fullReplyChars
        }
    }

    fun markPushReceived(summaryChars: Int) {
        val now = SystemClock.elapsedRealtime()
        synchronized(lock) {
            deferredToPush = true
            if (pushReceivedMono == 0L) pushReceivedMono = now
            if (netFirstDeltaMono == 0L) netFirstDeltaMono = now
            if (summaryChars > 0) replyChars = summaryChars
        }
    }

    fun markTtsSynthStart() {
        val now = SystemClock.elapsedRealtime()
        synchronized(lock) {
            if (ttsSynthStartMono == 0L) ttsSynthStartMono = now
            ttsSentenceCount++
        }
    }

    fun markTtsSynthEnd(
        provider: String,
        audioBytes: Int,
        isFirstSentence: Boolean = true,
        fallbackToSystem: Boolean = false
    ) {
        val now = SystemClock.elapsedRealtime()
        synchronized(lock) {
            if (isFirstSentence && ttsFirstSynthEndMono == 0L) {
                ttsFirstSynthEndMono = now
            }
            if (isFirstSentence && (fallbackToSystem || provider == "system")) {
                ttsFirstFallback = true
            }
            ttsSynthEndMono = now
            if (provider == "edge") ttsProviderEdge = true
            if (provider == "system") ttsProviderSystem = true
            if (audioBytes > 0) ttsAudioBytes += audioBytes
        }
    }

    fun markPlayStart(provider: String) {
        val now = SystemClock.elapsedRealtime()
        synchronized(lock) {
            if (playStartMono == 0L) playStartMono = now
            if (provider == "edge") ttsProviderEdge = true
            if (provider == "system") ttsProviderSystem = true
        }
    }

    fun markPlayEnd() {
        val now = SystemClock.elapsedRealtime()
        synchronized(lock) {
            playEndMono = now
        }
    }

    fun markError(stage: String, kind: String) {
        synchronized(lock) {
            if (errorStage.isEmpty()) errorStage = stage.take(32)
            if (errorKind.isEmpty()) errorKind = kind.take(64)
            if (status == "ok") {
                status = if (kind.contains("timeout", ignoreCase = true)) "timeout" else "error"
            }
        }
    }

    fun finishAndReport(finalStatus: String = "") {
        val payload: JSONObject
        val tag: HostTag
        synchronized(lock) {
            if (flushed) return
            flushed = true
            if (finalStatus.isNotBlank()) {
                status = finalStatus
            }
            val nowMono = SystemClock.elapsedRealtime()
            if (playStartMono > 0L && playEndMono == 0L) {
                playEndMono = nowMono
            }
            tag = hostTag
            payload = buildPayloadLocked(nowMono)
        }
        reportAsync(payload, tag)
    }

    private fun toWallMs(mono: Long): Long {
        if (mono <= 0L) return 0L
        return (createdAtWallMs + (mono - createdAtMonoMs)).coerceAtLeast(0L)
    }

    private fun diffMs(start: Long, end: Long): Long {
        if (start <= 0L || end <= 0L || end < start) return 0L
        return end - start
    }

    private fun buildPayloadLocked(nowMono: Long): JSONObject {
        val capStart = if (captureStartMono > 0L) captureStartMono else createdAtMonoMs
        val capEnd = when {
            captureEndMono >= capStart -> captureEndMono
            commitAtMono >= capStart -> commitAtMono
            else -> capStart
        }
        val commitMono = if (commitAtMono >= capEnd) commitAtMono else capEnd
        val endMono = when {
            playEndMono > 0L -> playEndMono
            netDoneMono > 0L -> netDoneMono
            else -> nowMono
        }

        val captureDur = diffMs(capStart, capEnd)
        val eouWait = diffMs(capEnd, commitMono)
        val asrDur = if (asrCpuAccumMs > 0L) asrCpuAccumMs else diffMs(asrStartMono, asrEndMono)
        val netTtfb = diffMs(netReqStartMono, netFirstByteMono)
        val netTotal = diffMs(netReqStartMono, netDoneMono)
        val mainWait = if (deferredToPush && pushReceivedMono > 0L && netReqStartMono > 0L) {
            diffMs(netReqStartMono, pushReceivedMono)
        } else 0L
        val ttsFirstSynth = diffMs(ttsSynthStartMono, ttsFirstSynthEndMono)
        val ttsTotalSynth = diffMs(ttsSynthStartMono, ttsSynthEndMono)
        val playPrepMs = diffMs(ttsFirstSynthEndMono, playStartMono)
        val playDur = diffMs(playStartMono, playEndMono)
        val ttfaFromCommit = diffMs(commitMono, playStartMono)
        val ttfaFromSpeechEnd = diffMs(capEnd, playStartMono)
        val clientTotal = diffMs(capStart, endMono)
        val responseTotal = diffMs(capEnd, endMono)

        val ttsProv = when {
            ttsProviderEdge && ttsProviderSystem -> "mixed"
            ttsProviderEdge -> "edge"
            ttsProviderSystem -> "system"
            else -> ""
        }

        // Compute normalized stage ratios against responseTotal (post-speech-end latency + playback).
        val ratiosObj = JSONObject()
        val denom = responseTotal.coerceAtLeast(1L).toDouble()
        fun putRatio(key: String, ms: Long) {
            if (ms > 0L) {
                val pct = (round((ms.toDouble() / denom) * 1000.0) / 10.0).coerceIn(0.0, 100.0)
                ratiosObj.put(key, pct)
            }
        }
        val modelAndNetWait = if (deferredToPush && mainWait > 0L) mainWait else diffMs(netReqStartMono, netFirstDeltaMono).coerceAtLeast(netTtfb)
        putRatio("eou_wait", eouWait)
        putRatio("asr_finalize", asrFinalizeMs)
        putRatio("net_and_model", modelAndNetWait)
        putRatio("tts_first", ttsFirstSynth)
        putRatio("playback", playDur)

        val clientObj = JSONObject().apply {
            if (audioRoute.isNotBlank()) put("audio_route", audioRoute)
            put("capture_start_ms", toWallMs(capStart))
            put("capture_end_ms", toWallMs(capEnd))
            put("capture_duration_ms", captureDur)
            put("eou_wait_ms", eouWait)
            if (asrStartMono > 0L) put("asr_start_ms", toWallMs(asrStartMono))
            if (asrEndMono > 0L) put("asr_end_ms", toWallMs(asrEndMono))
            put("asr_duration_ms", asrDur)
            put("asr_finalize_ms", asrFinalizeMs)
            put("asr_chars", asrChars)
            if (netReqStartMono > 0L) put("net_req_start_ms", toWallMs(netReqStartMono))
            if (netFirstByteMono > 0L) put("net_first_byte_ms", toWallMs(netFirstByteMono))
            if (netFirstDeltaMono > 0L) put("net_first_delta_ms", toWallMs(netFirstDeltaMono))
            if (netDoneMono > 0L) put("net_done_ms", toWallMs(netDoneMono))
            put("net_ttfb_ms", netTtfb)
            put("net_total_ms", netTotal)
            if (deferredToPush) put("deferred_to_push", true)
            if (pushReceivedMono > 0L) put("push_received_ms", toWallMs(pushReceivedMono))
            if (mainWait > 0L) put("main_reply_wait_ms", mainWait)
            if (ttsSynthStartMono > 0L) put("tts_synth_start_ms", toWallMs(ttsSynthStartMono))
            if (ttsFirstSynthEndMono > 0L) put("tts_first_synth_end_ms", toWallMs(ttsFirstSynthEndMono))
            if (ttsSynthEndMono > 0L) put("tts_synth_end_ms", toWallMs(ttsSynthEndMono))
            put("tts_first_synth_ms", ttsFirstSynth)
            put("tts_total_synth_ms", ttsTotalSynth)
            if (ttsFirstSynthEndMono > 0L && playStartMono > 0L) {
                put("play_prep_ms", playPrepMs)
            }
            if (ttsFirstFallback) put("tts_first_fallback", true)
            if (ttsProv.isNotBlank()) put("tts_provider", ttsProv)
            put("tts_sentence_count", ttsSentenceCount)
            put("tts_audio_bytes", ttsAudioBytes)
            if (playStartMono > 0L) put("play_start_ms", toWallMs(playStartMono))
            if (playEndMono > 0L) put("play_end_ms", toWallMs(playEndMono))
            put("play_duration_ms", playDur)
            put("ttfa_from_commit_ms", ttfaFromCommit)
            put("ttfa_from_speech_end_ms", ttfaFromSpeechEnd)
            put("client_total_ms", clientTotal)
            put("response_total_ms", responseTotal)
            put("reply_chars", replyChars)
            if (bargeInTriggerMs > 0L) put("barge_in_trigger_ms", bargeInTriggerMs)
            if (ratiosObj.length() > 0) put("stage_ratios", ratiosObj)
            put("status", status)
            if (errorStage.isNotBlank()) put("error_stage", errorStage)
            if (errorKind.isNotBlank()) put("error_kind", errorKind)
        }

        return JSONObject().apply {
            put("trace_id", traceId)
            put("turn_id", turnId)
            put("voice_session_id", voiceSessionId)
            put("created_at_ms", createdAtWallMs)
            put("engine_mode", effectiveEngineMode)
            if (model.isNotBlank()) put("model", model)
            if (routeSource.isNotBlank()) put("route_source", routeSource)
            put("status", status)
            if (errorStage.isNotBlank()) put("error_stage", errorStage)
            if (errorKind.isNotBlank()) put("error_kind", errorKind)
            put("device", deviceLabel)
            put("app_version", appVersion)
            put("client", clientObj)
        }
    }

    companion object {
        private const val MAX_REPORT_BYTES = 32 * 1024

        private val reporter = ThreadPoolExecutor(
            1,
            1,
            30L,
            TimeUnit.SECONDS,
            ArrayBlockingQueue(32),
            { r -> Thread(r, "voice-perf-reporter").apply { isDaemon = true } },
            ThreadPoolExecutor.DiscardOldestPolicy()
        ).apply { allowCoreThreadTimeOut(true) }

        fun newTraceId(): String {
            val hex = UUID.randomUUID().toString().replace("-", "").take(8)
            return "vt_${System.currentTimeMillis()}_$hex"
        }

        /**
         * Syncs perf toggle to PC server on application-lifetime daemon executor so Activity
         * finish/onDestroy cannot cancel the request.
         */
        fun syncConfigAsync(context: Context, enabled: Boolean, hostTag: HostTag? = null) {
            val appCtx = context.applicationContext
            reporter.execute {
                val ok = runCatching {
                    if (hostTag != null) {
                        AgyChatApp.instance.api.setVoicePerfConfig(enabled, hostTag)
                    } else {
                        AgyChatApp.instance.api.setVoicePerfConfig(enabled)
                    }
                }.isSuccess
                if (ok) {
                    VoiceModelPluginStore.clearPerfTraceDirty(appCtx, expectedEnabled = enabled)
                }
            }
        }

        private fun reportAsync(payload: JSONObject, hostTag: HostTag) {
            reporter.execute {
                val traceId = payload.optString("trace_id", "")
                val client = payload.optJSONObject("client")
                var bytes = payload.toString().toByteArray(Charsets.UTF_8).size
                if (bytes > MAX_REPORT_BYTES && client != null) {
                    client.remove("stage_ratios")
                    bytes = payload.toString().toByteArray(Charsets.UTF_8).size
                }
                if (bytes > MAX_REPORT_BYTES) {
                    DiagLogStore.log("VoicePerf", "dropped oversized perf payload trace=$traceId bytes=$bytes")
                    return@execute
                }
                if (client != null) {
                    DiagLogStore.log(
                        "VoicePerf",
                        "trace=$traceId mode=${payload.optString("engine_mode")} status=${payload.optString("status")} " +
                            "cap=${client.optLong("capture_duration_ms")}ms eou=${client.optLong("eou_wait_ms")}ms " +
                            "asr=${client.optLong("asr_duration_ms")}ms(${client.optInt("asr_chars")}c) " +
                            "ttfb=${client.optLong("net_ttfb_ms")}ms tts1=${client.optLong("tts_first_synth_ms")}ms " +
                            "ttfa=${client.optLong("ttfa_from_speech_end_ms")}ms play=${client.optLong("play_duration_ms")}ms " +
                            "total=${client.optLong("client_total_ms")}ms"
                    )
                }
                // Prefer existing live /ws/diag/agent channel; fall back to HTTP POST /api/diag/voice-perf/report.
                val sentViaWs = runCatching { DiagSyncAgent.sendVoicePerfReport(payload, hostTag) }.getOrDefault(false)
                if (!sentViaWs) {
                    runCatching {
                        AgyChatApp.instance.api.postVoicePerfReport(payload, hostTag)
                    }
                }
            }
        }
    }
}
