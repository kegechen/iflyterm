package io.qzz.ifly.agychat.voice

import java.io.File
import java.util.Arrays
import java.util.concurrent.atomic.AtomicLong

/**
 * Pure interface separating on-device speaker embedding extraction from flavor-specific runtime.
 *
 * - `voiceBeta`: backed by Sherpa-ONNX `SpeakerEmbeddingExtractor` on an independent lock/thread.
 * - `standard`: no-op stub with zero native library dependency.
 */
interface SpeakerVerifyEngine {

    fun isRuntimeAvailable(): Boolean

    /** Loads the verified `.onnx` speaker embedding model lazily on demand. */
    fun initialize(modelFile: File, numThreads: Int = 2)

    fun embeddingDim(): Int

    /**
     * Extracts an L2-normalized speaker embedding from 16kHz mono float PCM (`[-1.0, 1.0]`).
     * Returns `null` if audio is insufficient or extraction fails.
     */
    fun extractEmbedding(samples: FloatArray, sampleRate: Int = 16000): FloatArray?

    fun release()
}

/**
 * Lock-free Single-Producer Single-Consumer (SPSC) float ring buffer using a dual-sequence
 * Seqlock (`writeStart` / `writeCommit` + `clearEpoch`) for transferring 40ms PCM frames from
 * the real-time `iflyterm-voice-audio` thread to the background `iflyterm-voice-sv` thread with
 * zero heap allocation, zero mutex contention, and guaranteed torn-read rejection.
 *
 * Producer invariant: ONLY the audio capture thread calls [write] and [clearAndZero] while running
 * (teardown may call [clearAndZero] only after the audio thread has joined).
 *
 * Default capacity: 32,000 samples (2.0 seconds @ 16kHz).
 */
class SpscFloatRingBuffer(val capacity: Int = 32_000) {
    private val buf = FloatArray(capacity)
    private val writeStart = AtomicLong(0L)  // incremented BEFORE overwriting ring slots
    private val writeCommit = AtomicLong(0L) // published AFTER ring slots are written
    private val clearEpoch = AtomicLong(0L)  // odd while clearing, even when quiescent
    private val readFence = AtomicLong(0L)   // full-barrier RMW preventing ARM64 LDR reordering

    /** Producer-only (audio capture thread): writes `length` samples without blocking. */
    fun write(src: FloatArray, length: Int = src.size) {
        val n = length.coerceIn(0, src.size)
        if (n == 0) return
        val baseSeq = writeCommit.get()
        val nextSeq = baseSeq + n.toLong()
        // Full-barrier RMW prevents ARM64 STR in arraycopy from reordering above writeStart.
        writeStart.getAndSet(nextSeq)
        var pos = (baseSeq % capacity.toLong()).toInt()
        var offset = 0
        var remaining = n
        while (remaining > 0) {
            val chunk = minOf(remaining, capacity - pos)
            System.arraycopy(src, offset, buf, pos, chunk)
            offset += chunk
            remaining -= chunk
            pos += chunk
            if (pos >= capacity) pos = 0
        }
        writeCommit.set(nextSeq)
    }

    /** Producer-only (or after producer thread has joined): clears buffered audio and scrubs PCM memory. */
    fun clearAndZero() {
        clearEpoch.incrementAndGet() // odd -> readers discard in-flight snapshot
        writeStart.set(0L)
        writeCommit.set(0L)
        Arrays.fill(buf, 0f)
        clearEpoch.incrementAndGet() // even -> quiescent
    }

    fun availableSamples(): Int {
        if ((clearEpoch.get() and 1L) != 0L) return 0
        return minOf(writeCommit.get(), capacity.toLong()).toInt()
    }

    /**
     * Consumer-only (background SV thread): snapshots the latest `requestedSamples` into `dest`.
     * Returns actual copied sample count, or 0 if insufficient samples, cleared, or overwritten mid-read.
     */
    fun copyLatestWindow(dest: FloatArray, requestedSamples: Int): Int {
        val want = requestedSamples.coerceIn(0, minOf(dest.size, capacity))
        if (want == 0) return 0
        val epoch1 = clearEpoch.get()
        if ((epoch1 and 1L) != 0L) return 0
        val endSeq1 = writeCommit.get()
        if (endSeq1 < want.toLong()) return 0
        val startSeq = endSeq1 - want.toLong()
        var pos = (startSeq % capacity.toLong()).toInt()
        var dstOff = 0
        var remaining = want
        while (remaining > 0) {
            val chunk = minOf(remaining, capacity - pos)
            System.arraycopy(buf, pos, dest, dstOff, chunk)
            dstOff += chunk
            remaining -= chunk
            pos += chunk
            if (pos >= capacity) pos = 0
        }
        // Full-barrier RMW prevents ARM64 LDR in arraycopy from sinking below writeStart/clearEpoch reads.
        readFence.getAndIncrement()
        val startedNow = writeStart.get()
        val epoch2 = clearEpoch.get()
        // Fail-closed: discard if cleared or if producer began overwriting any slot in [startSeq, endSeq1).
        if (epoch2 != epoch1 || startedNow < endSeq1 || (startedNow - startSeq) > capacity.toLong()) {
            Arrays.fill(dest, 0, want, 0f)
            return 0
        }
        return want
    }
}
