package io.qzz.ifly.agychat.voice

import java.util.Locale

/**
 * Pure-JVM configuration models and numeric mapping tables for the 4-tier anti-noise barge-in
 * & on-device speaker verification pipeline.
 *
 * Strictly aligns 1:1 with `voice_barge_in_voiceprint_arch.md` §3.2–§3.3 and
 * `voice_bargein_voiceprint_ui_design.md` §1–§2.
 */
object VoiceBargeInConfig {

    const val FRAME_DURATION_MS = 40
    const val SAMPLE_RATE_HZ = 16_000
    const val FRAME_SAMPLES = 640 // 40ms @ 16kHz
    const val FALSE_TRIGGER_BACKOFF_MS = 1500L
    const val FALSE_TRIGGER_WINDOW_MS = 1500L
    const val MAX_CREST_FACTOR = 8.5f
    const val MAX_CONSECUTIVE_NON_SPEECH_FRAMES = 2

    enum class BargeInSensitivity(
        val prefValue: String,
        val displayLabel: String,
        val descriptionText: String
    ) {
        CONSERVATIVE(
            prefValue = "conservative",
            displayLabel = "防误触",
            descriptionText = "车载 / 高噪推荐 · 强过滤车噪、电视与旁人交谈，需靠近麦克风清晰开口才打断"
        ),
        DEFAULT(
            prefValue = "balanced",
            displayLabel = "均衡",
            descriptionText = "均衡推荐 · 兼顾响应速度与抗误触，适合日常办公与居家环境"
        ),
        FLEXIBLE(
            prefValue = "sensitive",
            displayLabel = "灵敏",
            descriptionText = "安静室内推荐 · 轻声开口即可快速打断播报，外放或嘈杂环境易误触"
        );

        companion object {
            fun fromPref(raw: String?): BargeInSensitivity {
                return when (raw?.trim()?.lowercase(Locale.ROOT)) {
                    "conservative" -> CONSERVATIVE
                    "sensitive", "flexible" -> FLEXIBLE
                    else -> DEFAULT
                }
            }
        }
    }

    /**
     * Physical acoustic routing classification.
     * Critically separates car-Bluetooth / A2DP-decoupled / non-AEC speaker paths into
     * [ROUTE_OPEN_NO_AEC] so they never fall into low-threshold private earphone tiers.
     */
    enum class BargeInAudioRoute {
        ROUTE_PRIVATE_EARPHONE,
        ROUTE_SPEAKER_AEC,
        ROUTE_OPEN_NO_AEC
    }

    data class BargeInProfile(
        val sensitivity: BargeInSensitivity,
        val route: BargeInAudioRoute,
        val voiceprintActive: Boolean,
        val minRmsDbfs: Float,
        val minSnrDb: Float,
        val playbackEchoRatio: Float,
        val convergenceGraceMs: Long,
        val minSpeechDurationMs: Int,
        val minSpeechFrames: Int,
        val minSpeechFrameRatio: Float,
        val minSpeechBandRatio: Float,
        val zcrMin: Float,
        val zcrMax: Float,
        val maxCrestFactor: Float,
        val voiceprintBaseThreshold: Float,
        val voiceprintFloorThreshold: Float,
        val voiceprintWindowMs: Int,
        val cooldownMs: Long,
        val echoGuardAfterBargeInMs: Long,
        val allowPreRoll: Boolean
    )

    /**
     * Resolves the physical acoustic route from effective runtime audio routing flags.
     *
     * Rules (§3.2):
     * - Effective A2DP decoupled (`btA2dpDecoupled == true`) or `drivingMode == true` -> ALWAYS `ROUTE_OPEN_NO_AEC`
     * - Wired headset or earpiece -> `ROUTE_PRIVATE_EARPHONE`
     * - Bluetooth output: ONLY `ROUTE_PRIVATE_EARPHONE` when `bluetoothScoActive == true` (HFP/BLE);
     *   non-SCO Bluetooth (car head-unit / A2DP media) -> ALWAYS `ROUTE_OPEN_NO_AEC`
     * - Loudspeaker with active hardware AEC -> `ROUTE_SPEAKER_AEC`, else `ROUTE_OPEN_NO_AEC`
     */
    fun resolveAudioRoute(
        outputRouteName: String,
        btA2dpDecoupled: Boolean,
        drivingMode: Boolean,
        hardwareAecActive: Boolean,
        speakerOn: Boolean,
        bluetoothScoActive: Boolean = true
    ): BargeInAudioRoute {
        val route = outputRouteName.trim().uppercase(Locale.ROOT)
        if (drivingMode) {
            return BargeInAudioRoute.ROUTE_OPEN_NO_AEC
        }
        return when (route) {
            "WIRED", "EARPIECE" -> BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE
            "BLUETOOTH" -> {
                if (btA2dpDecoupled || !bluetoothScoActive) {
                    BargeInAudioRoute.ROUTE_OPEN_NO_AEC
                } else {
                    BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE
                }
            }
            else -> {
                if (btA2dpDecoupled) {
                    BargeInAudioRoute.ROUTE_OPEN_NO_AEC
                } else if (!speakerOn) {
                    BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE
                } else if (hardwareAecActive) {
                    BargeInAudioRoute.ROUTE_SPEAKER_AEC
                } else {
                    BargeInAudioRoute.ROUTE_OPEN_NO_AEC
                }
            }
        }
    }

    /**
     * Computes the exact effective [BargeInProfile] for the given sensitivity tier, physical route,
     * and whether on-device speaker verification is actively guarding this session.
     */
    fun profileFor(
        sensitivity: BargeInSensitivity,
        route: BargeInAudioRoute,
        voiceprintActive: Boolean
    ): BargeInProfile {
        val baseRmsDbfs: Float
        val baseSnrDb: Float
        val baseEchoRatio: Float
        val baseDurationMs: Int
        val minFrameRatio: Float
        val minBandRatio: Float
        val zcrMin: Float
        val zcrMax: Float
        val vpBase: Float
        val vpFloor: Float
        val vpWindowMs: Int
        val cooldownMs: Long
        val echoGuardMs: Long

        when (sensitivity) {
            BargeInSensitivity.CONSERVATIVE -> {
                baseRmsDbfs = -28f
                baseSnrDb = 13f
                baseEchoRatio = 0.85f
                baseDurationMs = 480
                minFrameRatio = 0.80f
                minBandRatio = 0.60f
                zcrMin = 0.02f
                zcrMax = 0.22f
                vpBase = 0.62f
                vpFloor = 0.55f
                vpWindowMs = 1100
                cooldownMs = 3000L
                echoGuardMs = 260L
            }
            BargeInSensitivity.DEFAULT -> {
                baseRmsDbfs = -33f
                baseSnrDb = 10f
                baseEchoRatio = 0.65f
                baseDurationMs = 360
                minFrameRatio = 0.72f
                minBandRatio = 0.55f
                zcrMin = 0.02f
                zcrMax = 0.25f
                vpBase = 0.56f
                vpFloor = 0.50f
                vpWindowMs = 960
                cooldownMs = 1800L
                echoGuardMs = 200L
            }
            BargeInSensitivity.FLEXIBLE -> {
                baseRmsDbfs = -38f
                baseSnrDb = 7f
                baseEchoRatio = 0.45f
                baseDurationMs = 240
                minFrameRatio = 0.65f
                minBandRatio = 0.50f
                zcrMin = 0.015f
                zcrMax = 0.28f
                vpBase = 0.50f
                vpFloor = 0.46f
                vpWindowMs = 800
                cooldownMs = 1000L
                echoGuardMs = 140L
            }
        }

        val isOpenNoAec = route == BargeInAudioRoute.ROUTE_OPEN_NO_AEC
        val effRmsDbfs = baseRmsDbfs + (if (isOpenNoAec) 4f else 0f)
        val effSnrDb = baseSnrDb +
            (if (isOpenNoAec) 3f else 0f) +
            (if (!voiceprintActive) 2f else 0f)
        val effEchoRatio = if (isOpenNoAec) maxOf(baseEchoRatio, 0.90f) else baseEchoRatio
        val convergenceGraceMs = when (route) {
            BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE -> 0L
            BargeInAudioRoute.ROUTE_SPEAKER_AEC -> 400L
            BargeInAudioRoute.ROUTE_OPEN_NO_AEC -> 500L
        }
        val effDurationMs = baseDurationMs +
            (if (isOpenNoAec) 120 else 0) +
            (if (!voiceprintActive) 160 else 0)
        val effFrames = (effDurationMs / FRAME_DURATION_MS).coerceAtLeast(3)

        return BargeInProfile(
            sensitivity = sensitivity,
            route = route,
            voiceprintActive = voiceprintActive,
            minRmsDbfs = effRmsDbfs,
            minSnrDb = effSnrDb,
            playbackEchoRatio = effEchoRatio,
            convergenceGraceMs = convergenceGraceMs,
            minSpeechDurationMs = effDurationMs,
            minSpeechFrames = effFrames,
            minSpeechFrameRatio = minFrameRatio,
            minSpeechBandRatio = minBandRatio,
            zcrMin = zcrMin,
            zcrMax = zcrMax,
            maxCrestFactor = MAX_CREST_FACTOR,
            voiceprintBaseThreshold = vpBase,
            voiceprintFloorThreshold = vpFloor,
            voiceprintWindowMs = vpWindowMs,
            cooldownMs = cooldownMs,
            echoGuardAfterBargeInMs = echoGuardMs,
            allowPreRoll = !isOpenNoAec
        )
    }

    /**
     * Migrates legacy 4-way barge-in preferences into the unified `(enabled, sensitivity)` model.
     */
    fun migrateLegacySetting(legacyEnabled: Boolean, legacySensitivity: String?): Pair<Boolean, BargeInSensitivity> {
        return legacyEnabled to BargeInSensitivity.fromPref(legacySensitivity)
    }
}
