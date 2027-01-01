package io.qzz.ifly.agychat.voice

import java.io.File

/**
 * Pure interface separating voice business logic from the underlying on-device ASR/VAD runtime.
 *
 * - In voiceBeta POC: backed by lazy-loaded Sherpa-ONNX (16KB-aligned arm64-v8a JNI).
 * - In standard release: no-op stub with zero native library or model footprint.
 * - Future evolution: can swap in an AIDL cross-process Plugin APK behind this exact interface.
 */
interface VoicePluginEngine {

    data class InstalledModelFiles(
        val vadModelFile: File,
        val encoderFile: File,
        val decoderFile: File,
        val joinerFile: File,
        val tokensFile: File,
        val bpeVocabFile: File? = null,
        val modelingUnit: String = "",
        val hotwordsFile: File? = null,
        val hotwordsScore: Float = 1.5f
    )

    data class FeedResult(
        val speechDetected: Boolean,
        val partialText: String,
        val endpointTriggered: Boolean
    )

    fun isRuntimeAvailable(): Boolean

    /**
     * Initializes OnlineRecognizer (and optionally Silero VAD when [enableVad] is true) strictly
     * on demand. Dictation mode passes `enableVad = false` to eliminate unused VAD load & per-frame inference.
     */
    fun initialize(files: InstalledModelFiles, sampleRate: Int = 16000, enableVad: Boolean = true)

    /** Feeds 16kHz mono float PCM samples in [-1.0, 1.0]. */
    fun feedAudio(samples: FloatArray, sampleRate: Int = 16000): FeedResult

    /** Lightweight VAD check while TTS is speaking to support instant Barge-in. */
    fun detectSpeechOnly(samples: FloatArray): Boolean

    /** Reads final decoded text and resets the streaming utterance buffer. */
    fun finishAndResetUtterance(): String

    fun resetUtterance()

    /**
     * Incrementally reloads hotwords into an initialized recognizer (switching to modified_beam_search)
     * without tearing down VAD. Returns true if updated successfully.
     */
    fun updateHotwords(hotwordsFile: File?, hotwordsScore: Float = 1.5f): Boolean = false

    fun release()
}
