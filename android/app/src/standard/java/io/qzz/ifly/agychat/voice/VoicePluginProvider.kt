package io.qzz.ifly.agychat.voice

/**
 * standard flavor provider: keeps production builds strictly 0-byte overhead with no Sherpa-ONNX dependency.
 */
object VoicePluginProvider {
    fun isSupportedInBuild(): Boolean = false

    fun createSpeakerVerifyEngine(): SpeakerVerifyEngine = StandardSpeakerVerifyEngine()

    fun createEngine(): VoicePluginEngine = object : VoicePluginEngine {
        override fun isRuntimeAvailable(): Boolean = false
        override fun initialize(files: VoicePluginEngine.InstalledModelFiles, sampleRate: Int, enableVad: Boolean) {
            error("Voice plugin is only enabled in voiceBeta builds")
        }
        override fun feedAudio(samples: FloatArray, sampleRate: Int) =
            VoicePluginEngine.FeedResult(false, "", false)
        override fun detectSpeechOnly(samples: FloatArray) = false
        override fun finishAndResetUtterance() = ""
        override fun resetUtterance() = Unit
        override fun release() = Unit
    }
}
