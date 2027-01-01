package io.qzz.ifly.agychat.voice

import java.io.File

/**
 * `standard` flavor no-op stub: zero Sherpa-ONNX dependency and 0-byte APK impact.
 */
class StandardSpeakerVerifyEngine : SpeakerVerifyEngine {
    override fun isRuntimeAvailable(): Boolean = false
    override fun initialize(modelFile: File, numThreads: Int) {
        error("Speaker verification is only available in voiceBeta builds")
    }
    override fun embeddingDim(): Int = VoiceprintMatcher.DEFAULT_EMBEDDING_DIM
    override fun extractEmbedding(samples: FloatArray, sampleRate: Int): FloatArray? = null
    override fun release() = Unit
}
