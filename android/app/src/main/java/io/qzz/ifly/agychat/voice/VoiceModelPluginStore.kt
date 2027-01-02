package io.qzz.ifly.agychat.voice

import android.content.Context
import android.util.Base64
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.OkHttpClient
import okhttp3.Request
import org.apache.commons.compress.archivers.tar.TarArchiveInputStream
import org.apache.commons.compress.compressors.bzip2.BZip2CompressorInputStream
import org.json.JSONArray
import org.json.JSONObject
import java.io.BufferedInputStream
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.io.IOException
import java.security.KeyFactory
import java.security.MessageDigest
import java.security.Signature
import java.security.spec.X509EncodedKeySpec
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import okhttp3.Call

/**
 * On-demand dynamic voice model plugin store.
 *
 * Security & lifecycle invariants:
 * - Default state is uninstalled (0 MB models, 0 loaded .so, 0 mic permissions requested).
 * - All downloads are HTTPS-only (no HTTPS -> HTTP downgrade), fail-closed SHA-256 verified
 *   (empty SHA-256 is NEVER accepted), and extracted via canonical path checks against TarSlip.
 * - Optional remote custom manifests are verified via Ed25519 signature (manifest.json.sig)
 *   against the same release public key family before trusting any URL/SHA-256 entry.
 */
object VoiceModelPluginStore {

    private const val PREFS_NAME = "iflyterm_voice_plugin_prefs"
    private const val KEY_PRIVACY_ACCEPTED = "privacy_accepted"
    private const val KEY_ACTIVE_PACK_ID = "active_pack_id"
    private const val KEY_MIRROR_PREFIX = "mirror_prefix"
    private const val KEY_CUSTOM_MIRRORS = "custom_mirror_prefixes"
    private const val KEY_EOU_SILENCE_MS = "eou_silence_ms"
    private const val KEY_EOU_SILENCE_MS_V2 = "eou_silence_ms_v2"
    private const val KEY_DEFAULT_MODE = "default_mode"
    private const val KEY_CUSTOM_MANIFEST_URL = "custom_manifest_url"
    private const val KEY_ASSISTANT_NAME = "assistant_name"
    private const val KEY_TTS_VOICE = "tts_voice"
    private const val KEY_ENGINE_MODE = "voice_engine_mode_v2"
    private const val KEY_AUTO_BARGE_IN_ENABLED = "auto_barge_in_enabled"
    private const val KEY_BARGE_IN_SENSITIVITY = "barge_in_sensitivity"
    private const val KEY_VOICEPRINT_ENABLED = "voiceprint_enabled"
    internal const val KEY_VOICEPRINT_SPEAKER_FILTER_ENABLED = "voiceprint_speaker_filter_enabled"
    internal const val KEY_VOICEPRINT_IGNORE_TONE_ENABLED = "voiceprint_ignore_tone_enabled"
    private const val KEY_MUTED_SPEECH_REMINDER_ENABLED = "muted_speech_reminder_enabled"
    private const val KEY_NAV_FILTER_MODE = "nav_filter_mode"
    private const val KEY_PERF_TRACE_ENABLED = "voice_perf_trace_enabled"
    private const val KEY_PERF_TRACE_DIRTY = "voice_perf_trace_dirty"
    private const val KEY_FREE_THINKING_MODE = "voice_free_thinking_mode"
    private const val KEY_FREE_THINKING_SILENCE_MS = "voice_free_thinking_silence_ms"
    private const val KEY_BT_A2DP_DECOUPLED = "voice_bt_a2dp_decoupled"
    private const val KEY_DRIVING_BLIND_MODE = "voice_driving_blind_mode"
    private const val KEY_HOTWORDS_HASH_PREFIX = "voice_hotwords_hash_v2_"

    const val DEFAULT_ASSISTANT_NAME = "9527"
    const val DEFAULT_TTS_VOICE = "zh-CN-XiaoxiaoNeural"
    const val DEFAULT_MIRROR_PREFIX = "https://gh-proxy.org/"
    const val ENGINE_DIRECT_MAIN = "direct_main"
    const val ENGINE_LIGHT_HTTP = "light_http"
    const val ENGINE_AGY_SUBAGENT = "agy_subagent"
    const val BARGE_IN_SENS_SENSITIVE = "sensitive"
    const val BARGE_IN_SENS_BALANCED = "balanced"
    const val BARGE_IN_SENS_CONSERVATIVE = "conservative"
    const val NAV_FILTER_SMART = "smart"
    const val NAV_FILTER_WAKE_WORD = "wake_word"
    const val NAV_FILTER_OFF = "off"
    private const val MAX_CUSTOM_MIRRORS = 10

    data class BargeInTuning(
        val levelScale: Float,
        val frameDelta: Int
    )

    data class MirrorSourceOption(
        val name: String,
        val shortName: String,
        val url: String,
        val subtitle: String,
        val isCustom: Boolean = false
    )

    data class MirrorRaceResult(
        val option: MirrorSourceOption,
        val latencyMs: Long,
        val ok: Boolean,
        val error: String = ""
    )

    private data class RaceCacheSnapshot(
        val results: List<MirrorRaceResult>,
        val atMs: Long
    )

    private const val RACE_SAMPLE_BYTES = 65_536
    private const val RACE_SAMPLE_RANGE = "bytes=0-65535"
    private const val RACE_TOTAL_TIMEOUT_MS = 4500L
    private const val RACE_EARLY_GRACE_MS = 1200L
    private const val RACE_CACHE_TTL_MS = 60_000L

    private val raceCache = AtomicReference(RaceCacheSnapshot(emptyList(), 0L))
    private val raceCacheEpoch = AtomicLong(0L)

    private val activeRaceCalls = CopyOnWriteArrayList<Call>()

    val BUILTIN_MIRRORS: List<MirrorSourceOption> = listOf(
        MirrorSourceOption(
            name = "gh-proxy 主站（推荐）",
            shortName = "gh-proxy 主站",
            url = "https://gh-proxy.org/",
            subtitle = "国内稳定高速 · https://gh-proxy.org/"
        ),
        MirrorSourceOption(
            name = "EdgeOne 加速",
            shortName = "EdgeOne 加速",
            url = "https://edgeone.gh-proxy.com/",
            subtitle = "国内 CDN 加速 · https://edgeone.gh-proxy.com/"
        ),
        MirrorSourceOption(
            name = "gh-proxy CDN",
            shortName = "gh-proxy CDN",
            url = "https://cdn.gh-proxy.com/",
            subtitle = "国内 CDN 备用 · https://cdn.gh-proxy.com/"
        ),
        MirrorSourceOption(
            name = "gh-proxy 备用",
            shortName = "gh-proxy 备用",
            url = "https://gh-proxy.com/",
            subtitle = "公共加速备用 · https://gh-proxy.com/"
        ),
        MirrorSourceOption(
            name = "ghfast 加速",
            shortName = "ghfast 加速",
            url = "https://ghfast.top/",
            subtitle = "国内公共加速 · https://ghfast.top/"
        ),
        MirrorSourceOption(
            name = "直连 GitHub",
            shortName = "直连 GitHub",
            url = "",
            subtitle = "不使用镜像源，直接从官方下载"
        )
    )

    data class TtsVoiceOption(
        val id: String,
        val label: String,
        val shortLabel: String,
        val gender: String // "female" | "male"
    )

    val TTS_VOICE_OPTIONS: List<TtsVoiceOption> = listOf(
        TtsVoiceOption("zh-CN-XiaoxiaoNeural", "晓晓 · 自然女声（默认）", "女声·晓晓", "female"),
        TtsVoiceOption("zh-CN-XiaoyiNeural", "晓伊 · 灵动女声", "女声·晓伊", "female"),
        TtsVoiceOption("zh-CN-YunxiNeural", "云希 · 自然男声", "男声·云希", "male"),
        TtsVoiceOption("zh-CN-YunjianNeural", "云健 · 沉稳男声", "男声·云健", "male"),
        TtsVoiceOption("zh-CN-YunyangNeural", "云扬 · 播音男声", "男声·云扬", "male")
    )

    private const val MAX_TAR_EXTRACT_BYTES = 512L * 1024L * 1024L
    private const val MAX_TAR_ENTRIES = 256
    private val HEX_SHA256_RE = Regex("""^[a-fA-F0-9]{64}$""")

    // Exact same Ed25519 release public key used by server/cmd/sign-release & self_update.go.
    private const val RELEASE_SIGN_PREFIX = "iflyterm-ed25519-v1:"
    private const val RELEASE_ED25519_RAW_PUB_B64 = "cKIE1abIjJqzQAgyp373t/kBeehxCXVhHfjS7y47ock="
    private val ED25519_SPKI_PREFIX = byteArrayOf(
        0x30, 0x2a, 0x30, 0x05, 0x06, 0x03, 0x2b, 0x65, 0x70, 0x03, 0x21, 0x00
    )

    data class ModelArtifact(
        val fileName: String,
        val officialUrl: String,
        val mirrorUrls: List<String>,
        val sha256: String,
        val sizeBytes: Long,
        val isTarBz2: Boolean
    )

    data class VoiceModelPack(
        val id: String,
        val displayName: String,
        val subtitle: String,
        val totalSizeMB: Int,
        val vadArtifact: ModelArtifact,
        val asrArtifact: ModelArtifact,
        val modelingUnit: String = ""
    )

    data class DownloadProgress(
        val stage: String,
        val bytesDone: Long,
        val bytesTotal: Long,
        val speedBps: Long = 0L,
        val verifying: Boolean = false
    )

    data class BackgroundInstallState(
        val active: Boolean = false,
        val paused: Boolean = false,
        val verifying: Boolean = false,
        val packId: String = "",
        val packName: String = "",
        val stage: String = "",
        val bytesDone: Long = 0L,
        val bytesTotal: Long = 0L,
        val speedBps: Long = 0L,
        val hasPartialCache: Boolean = false,
        val completedPackId: String = "",
        val errorMessage: String = ""
    )

    private val bgScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val installStateLock = Any()
    @Volatile
    private var bgInstallJob: Job? = null
    private val installRunSeq = AtomicLong(0L)
    private val _installState = MutableStateFlow(BackgroundInstallState())
    val installState: StateFlow<BackgroundInstallState> = _installState

    private fun packCacheDir(context: Context): File = File(pluginsRootDir(context), ".dl_cache")

    private fun packVadPartFile(context: Context, packId: String): File =
        File(packCacheDir(context), "${packId}_vad.onnx.part")

    private fun packAsrPartFile(context: Context, packId: String): File =
        File(packCacheDir(context), "${packId}_asr.tar.bz2.part")

    fun getPackExpectedTotalBytes(pack: VoiceModelPack): Long =
        (pack.vadArtifact.sizeBytes.coerceAtLeast(0L) + pack.asrArtifact.sizeBytes.coerceAtLeast(0L))

    fun getPackPartialBytes(context: Context, pack: VoiceModelPack): Long {
        if (!isSafePackId(pack.id)) return 0L
        val vadLen = packVadPartFile(context, pack.id).takeIf { it.isFile }?.length() ?: 0L
        val asrLen = packAsrPartFile(context, pack.id).takeIf { it.isFile }?.length() ?: 0L
        val expected = getPackExpectedTotalBytes(pack)
        val sum = vadLen + asrLen
        return if (expected > 0L) sum.coerceAtMost(expected) else sum
    }

    fun deletePackPartialFiles(context: Context, packId: String) {
        if (!isSafePackId(packId)) return
        runCatching { packVadPartFile(context, packId).delete() }
        runCatching { packAsrPartFile(context, packId).delete() }
    }

    fun startBackgroundInstall(context: Context, pack: VoiceModelPack) {
        val appCtx = context.applicationContext
        val expectedTotal = getPackExpectedTotalBytes(pack)
        val existingPart = getPackPartialBytes(appCtx, pack)
        val prevJob: Job?
        val runId: Long
        synchronized(installStateLock) {
            runId = installRunSeq.incrementAndGet()
            prevJob = bgInstallJob
            prevJob?.cancel()
            cancelActiveDownload()
            _installState.value = BackgroundInstallState(
                active = true,
                paused = false,
                verifying = false,
                packId = pack.id,
                packName = pack.displayName,
                stage = "正在测速镜像源…",
                bytesDone = existingPart,
                bytesTotal = expectedTotal,
                speedBps = 0L,
                hasPartialCache = existingPart > 0L
            )
        }
        val newJob = bgScope.launch {
            runCatching { prevJob?.cancelAndJoin() }
            if (installRunSeq.get() != runId || !isActive) return@launch
            try {
                installPack(
                    context = appCtx,
                    pack = pack,
                    isCancelled = { installRunSeq.get() != runId || !isActive }
                ) { p ->
                    synchronized(installStateLock) {
                        if (installRunSeq.get() == runId) {
                            _installState.value = BackgroundInstallState(
                                active = true,
                                paused = false,
                                verifying = p.verifying,
                                packId = pack.id,
                                packName = pack.displayName,
                                stage = p.stage,
                                bytesDone = p.bytesDone,
                                bytesTotal = if (p.bytesTotal > 0L) p.bytesTotal else expectedTotal,
                                speedBps = p.speedBps,
                                hasPartialCache = p.bytesDone > 0L
                            )
                        }
                    }
                }
                synchronized(installStateLock) {
                    if (installRunSeq.get() == runId) {
                        _installState.value = BackgroundInstallState(
                            active = false,
                            packId = pack.id,
                            packName = pack.displayName,
                            completedPackId = pack.id
                        )
                    }
                }
            } catch (ce: CancellationException) {
                synchronized(installStateLock) {
                    if (installRunSeq.get() == runId) {
                        _installState.value = BackgroundInstallState(active = false)
                    }
                }
                throw ce
            } catch (t: Throwable) {
                val partBytes = getPackPartialBytes(appCtx, pack)
                synchronized(installStateLock) {
                    if (installRunSeq.get() == runId) {
                        _installState.value = BackgroundInstallState(
                            active = false,
                            paused = false,
                            verifying = false,
                            packId = pack.id,
                            packName = pack.displayName,
                            bytesDone = partBytes,
                            bytesTotal = expectedTotal,
                            speedBps = 0L,
                            hasPartialCache = partBytes > 0L,
                            errorMessage = t.message ?: "下载失败，请检查网络或切换镜像源"
                        )
                    }
                }
            }
        }
        synchronized(installStateLock) {
            if (installRunSeq.get() == runId) {
                bgInstallJob = newJob
            }
        }
    }

    fun pauseBackgroundInstall(context: Context) {
        val appCtx = context.applicationContext
        synchronized(installStateLock) {
            val cur = _installState.value
            if (!cur.active || cur.verifying) return
            installRunSeq.incrementAndGet()
            bgInstallJob?.cancel()
            cancelActiveDownload()
            val pack = BUILTIN_PACKS.firstOrNull { it.id == cur.packId }
            val diskBytes = if (pack != null) getPackPartialBytes(appCtx, pack) else cur.bytesDone
            val totalBytes = if (cur.bytesTotal > 0L) cur.bytesTotal else (pack?.let { getPackExpectedTotalBytes(it) } ?: 0L)
            val effectiveDone = maxOf(diskBytes, cur.bytesDone).let { d ->
                if (totalBytes > 0L) d.coerceAtMost(totalBytes) else d
            }
            _installState.value = cur.copy(
                active = false,
                paused = true,
                verifying = false,
                stage = "已暂停",
                bytesDone = effectiveDone,
                bytesTotal = totalBytes,
                speedBps = 0L,
                hasPartialCache = effectiveDone > 0L,
                errorMessage = ""
            )
        }
    }

    fun cancelBackgroundInstall(context: Context? = null, explicitPackId: String = "") {
        val appCtx = context?.applicationContext
        val prevPackId: String
        val prevJob: Job?
        val cancelSeq: Long
        synchronized(installStateLock) {
            prevPackId = explicitPackId.ifBlank { _installState.value.packId }
            cancelSeq = installRunSeq.incrementAndGet()
            prevJob = bgInstallJob
            bgInstallJob = null
            prevJob?.cancel()
            cancelActiveDownload()
            _installState.value = BackgroundInstallState(active = false)
        }
        if (appCtx != null && prevPackId.isNotBlank()) {
            deletePackPartialFiles(appCtx, prevPackId)
            if (prevJob != null) {
                bgScope.launch {
                    runCatching { prevJob.cancelAndJoin() }
                    if (installRunSeq.get() == cancelSeq) {
                        deletePackPartialFiles(appCtx, prevPackId)
                    }
                }
            }
        }
    }

    fun clearInstallFeedback() {
        synchronized(installStateLock) {
            val cur = _installState.value
            if (!cur.active && !cur.paused && (cur.completedPackId.isNotEmpty() || cur.errorMessage.isNotEmpty())) {
                _installState.value = BackgroundInstallState(active = false)
            }
        }
    }

    // -------------------------------------------------------------------------
    // On-Demand Speaker Verification Model (3D-Speaker CAM++ ~28MB, isolated dir)
    // -------------------------------------------------------------------------

    const val SPEAKER_MODEL_DIR_ID = "campplus_zh_v1"
    const val SPEAKER_MODEL_SIZE_MB = 28

    data class SpeakerModelInstallState(
        val active: Boolean = false,
        val paused: Boolean = false,
        val verifying: Boolean = false,
        val stage: String = "",
        val bytesDone: Long = 0L,
        val bytesTotal: Long = 0L,
        val speedBps: Long = 0L,
        val hasPartialCache: Boolean = false,
        val completed: Boolean = false,
        val errorMessage: String = ""
    )

    private val _speakerModelInstallState = MutableStateFlow(SpeakerModelInstallState())
    val speakerModelInstallState: StateFlow<SpeakerModelInstallState> = _speakerModelInstallState

    private val speakerStateLock = Any()
    private val speakerInstallRunSeq = AtomicLong(0L)
    private val activeSpeakerDownloadCall = AtomicReference<Call?>(null)
    private val activeSpeakerRaceCalls = CopyOnWriteArrayList<Call>()
    @Volatile
    private var speakerInstallJob: Job? = null

    val SPEAKER_MODEL_ARTIFACT = ModelArtifact(
        fileName = "3dspeaker_speech_campplus_sv_zh-cn_16k-common.onnx",
        officialUrl = "https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-recongition-models/3dspeaker_speech_campplus_sv_zh-cn_16k-common.onnx",
        mirrorUrls = listOf(
            "https://gh-proxy.org/https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-recongition-models/3dspeaker_speech_campplus_sv_zh-cn_16k-common.onnx",
            "https://edgeone.gh-proxy.com/https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-recongition-models/3dspeaker_speech_campplus_sv_zh-cn_16k-common.onnx",
            "https://cdn.gh-proxy.com/https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-recongition-models/3dspeaker_speech_campplus_sv_zh-cn_16k-common.onnx",
            "https://gh-proxy.com/https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-recongition-models/3dspeaker_speech_campplus_sv_zh-cn_16k-common.onnx"
        ),
        sha256 = "e6af4d4c444f3dab01d991bb9b7d5af98eb979e329f6c8880a19d5553561ed25",
        sizeBytes = 28_281_139L,
        isTarBz2 = false
    )

    fun speakerModelsRootDir(context: Context): File = File(context.filesDir, "voice_speaker_models")

    private fun speakerPartFile(context: Context): File =
        File(File(speakerModelsRootDir(context), ".dl_cache"), "${SPEAKER_MODEL_DIR_ID}.onnx.part")

    fun getSpeakerModelPartialBytes(context: Context): Long {
        val f = speakerPartFile(context)
        if (!f.isFile) return 0L
        return f.length().coerceIn(0L, SPEAKER_MODEL_ARTIFACT.sizeBytes)
    }

    private fun deleteSpeakerModelPartialFile(context: Context) {
        runCatching { speakerPartFile(context).delete() }
    }

    /**
     * Resolves the verified on-device speaker verification `.onnx` model, enforcing existence,
     * exact byte size, `.installed.json` SHA-256 match, and optional real disk SHA-256 verification
     * (pass `verifyDiskSha256 = true` on IO threads before loading into Sherpa-ONNX).
     */
    fun resolveSpeakerModelFile(context: Context, verifyDiskSha256: Boolean = false): File? {
        val dir = File(speakerModelsRootDir(context), SPEAKER_MODEL_DIR_ID)
        if (!dir.isDirectory) return null
        val modelFile = File(dir, "model.onnx")
        if (!modelFile.isFile || modelFile.length() != SPEAKER_MODEL_ARTIFACT.sizeBytes) return null
        val marker = File(dir, ".installed.json")
        if (!marker.isFile) return null
        val meta = runCatching { JSONObject(marker.readText()) }.getOrNull() ?: return null
        val expectedSha = SPEAKER_MODEL_ARTIFACT.sha256.lowercase(Locale.US)
        val installedSha = meta.optString("sha256", "").trim().lowercase(Locale.US)
        if (installedSha != expectedSha) return null
        if (verifyDiskSha256) {
            val diskSha = runCatching { computeFileSha256(modelFile).lowercase(Locale.US) }.getOrNull() ?: return null
            if (diskSha != expectedSha) return null
        }
        return modelFile
    }

    fun isSpeakerModelInstalled(context: Context): Boolean = resolveSpeakerModelFile(context) != null

    fun uninstallSpeakerModel(context: Context) {
        cancelSpeakerModelDownload(context)
        runCatching { File(speakerModelsRootDir(context), SPEAKER_MODEL_DIR_ID).deleteRecursively() }
    }

    fun startSpeakerModelDownload(context: Context) {
        val appCtx = context.applicationContext
        val existingPart = getSpeakerModelPartialBytes(appCtx)
        val prevJob: Job?
        val runId: Long
        synchronized(speakerStateLock) {
            if (_speakerModelInstallState.value.active) return
            runId = speakerInstallRunSeq.incrementAndGet()
            prevJob = speakerInstallJob
            prevJob?.cancel()
            _speakerModelInstallState.value = SpeakerModelInstallState(
                active = true,
                paused = false,
                verifying = false,
                stage = "正在测速镜像源…",
                bytesDone = existingPart,
                bytesTotal = SPEAKER_MODEL_ARTIFACT.sizeBytes,
                speedBps = 0L,
                hasPartialCache = existingPart > 0L
            )
        }
        val newJob = bgScope.launch {
            runCatching { prevJob?.cancelAndJoin() }
            if (speakerInstallRunSeq.get() != runId || !isActive) return@launch
            try {
                installSpeakerModel(
                    context = appCtx,
                    isCancelled = { speakerInstallRunSeq.get() != runId || !isActive }
                ) { stage, done, total, speedBps, verifying ->
                    synchronized(speakerStateLock) {
                        if (speakerInstallRunSeq.get() == runId) {
                            _speakerModelInstallState.value = SpeakerModelInstallState(
                                active = true,
                                paused = false,
                                verifying = verifying,
                                stage = stage,
                                bytesDone = done,
                                bytesTotal = if (total > 0L) total else SPEAKER_MODEL_ARTIFACT.sizeBytes,
                                speedBps = speedBps,
                                hasPartialCache = done > 0L
                            )
                        }
                    }
                }
                synchronized(speakerStateLock) {
                    if (speakerInstallRunSeq.get() == runId) {
                        _speakerModelInstallState.value = SpeakerModelInstallState(
                            active = false,
                            completed = true
                        )
                    }
                }
            } catch (ce: CancellationException) {
                synchronized(speakerStateLock) {
                    if (speakerInstallRunSeq.get() == runId) {
                        _speakerModelInstallState.value = SpeakerModelInstallState(active = false)
                    }
                }
                throw ce
            } catch (t: Throwable) {
                val partBytes = getSpeakerModelPartialBytes(appCtx)
                synchronized(speakerStateLock) {
                    if (speakerInstallRunSeq.get() == runId) {
                        _speakerModelInstallState.value = SpeakerModelInstallState(
                            active = false,
                            paused = false,
                            verifying = false,
                            bytesDone = partBytes,
                            bytesTotal = SPEAKER_MODEL_ARTIFACT.sizeBytes,
                            speedBps = 0L,
                            hasPartialCache = partBytes > 0L,
                            errorMessage = t.message ?: "声纹模型下载失败，请检查网络或切换镜像源"
                        )
                    }
                }
            }
        }
        synchronized(speakerStateLock) {
            if (speakerInstallRunSeq.get() == runId) {
                speakerInstallJob = newJob
            }
        }
    }

    fun pauseSpeakerModelDownload(context: Context) {
        val appCtx = context.applicationContext
        synchronized(speakerStateLock) {
            val cur = _speakerModelInstallState.value
            if (!cur.active || cur.verifying) return
            speakerInstallRunSeq.incrementAndGet()
            speakerInstallJob?.cancel()
            runCatching { activeSpeakerDownloadCall.getAndSet(null)?.cancel() }
            for (c in activeSpeakerRaceCalls) {
                runCatching { c.cancel() }
            }
            activeSpeakerRaceCalls.clear()
            val diskBytes = getSpeakerModelPartialBytes(appCtx)
            val totalBytes = if (cur.bytesTotal > 0L) cur.bytesTotal else SPEAKER_MODEL_ARTIFACT.sizeBytes
            val effectiveDone = maxOf(diskBytes, cur.bytesDone).coerceAtMost(totalBytes)
            _speakerModelInstallState.value = cur.copy(
                active = false,
                paused = true,
                verifying = false,
                stage = "已暂停",
                bytesDone = effectiveDone,
                bytesTotal = totalBytes,
                speedBps = 0L,
                hasPartialCache = effectiveDone > 0L,
                errorMessage = ""
            )
        }
    }

    fun cancelSpeakerModelDownload(context: Context? = null) {
        val appCtx = context?.applicationContext
        val prevJob: Job?
        val cancelSeq: Long
        synchronized(speakerStateLock) {
            cancelSeq = speakerInstallRunSeq.incrementAndGet()
            prevJob = speakerInstallJob
            speakerInstallJob = null
            prevJob?.cancel()
            runCatching { activeSpeakerDownloadCall.getAndSet(null)?.cancel() }
            for (c in activeSpeakerRaceCalls) {
                runCatching { c.cancel() }
            }
            activeSpeakerRaceCalls.clear()
            _speakerModelInstallState.value = SpeakerModelInstallState(active = false)
        }
        if (appCtx != null) {
            deleteSpeakerModelPartialFile(appCtx)
            if (prevJob != null) {
                bgScope.launch {
                    runCatching { prevJob.cancelAndJoin() }
                    if (speakerInstallRunSeq.get() == cancelSeq) {
                        deleteSpeakerModelPartialFile(appCtx)
                    }
                }
            }
        }
    }

    fun clearSpeakerModelFeedback() {
        synchronized(speakerStateLock) {
            val cur = _speakerModelInstallState.value
            if (!cur.active && !cur.paused && (cur.completed || cur.errorMessage.isNotEmpty())) {
                _speakerModelInstallState.value = SpeakerModelInstallState(active = false)
            }
        }
    }

    fun installSpeakerModel(
        context: Context,
        isCancelled: () -> Boolean = { false },
        onProgress: (stage: String, bytesDone: Long, bytesTotal: Long, speedBps: Long, verifying: Boolean) -> Unit
    ): File {
        validateArtifactStrict(SPEAKER_MODEL_ARTIFACT)
        val root = speakerModelsRootDir(context).apply { mkdirs() }
        val tmpDir = File(root, ".tmp_${SPEAKER_MODEL_DIR_ID}_${System.currentTimeMillis()}")
        val finalDir = File(root, SPEAKER_MODEL_DIR_ID)
        val cacheDir = File(root, ".dl_cache").apply { mkdirs() }
        try {
            if (isCancelled()) throw CancellationException("下载已取消")
            tmpDir.mkdirs()

            val partFile = File(cacheDir, "${SPEAKER_MODEL_DIR_ID}.onnx.part")
            val existingPart = partFile.takeIf { it.isFile }?.length()?.coerceAtMost(SPEAKER_MODEL_ARTIFACT.sizeBytes) ?: 0L
            val allCount = allMirrorOptions(context).size
            onProgress("正在测速 $allCount 个镜像源…", existingPart, SPEAKER_MODEL_ARTIFACT.sizeBytes, 0L, false)
            val raced = raceMirrorsBlocking(
                context = context,
                sampleOfficialUrl = SPEAKER_MODEL_ARTIFACT.officialUrl,
                forceFresh = false,
                isCancelled = isCancelled,
                raceCallsRegistry = activeSpeakerRaceCalls
            )
            if (isCancelled()) throw CancellationException("下载已取消")
            val orderedMirrors = raced.map { it.option.url }

            downloadWithResumeAndVerify(
                artifact = SPEAKER_MODEL_ARTIFACT,
                destFile = partFile,
                orderedMirrorUrls = orderedMirrors,
                stageLabel = "下载声纹模型 (28 MB)",
                isCancelled = isCancelled,
                callRef = activeSpeakerDownloadCall,
                onVerifying = {
                    onProgress("正在校验文件完整性…", SPEAKER_MODEL_ARTIFACT.sizeBytes, SPEAKER_MODEL_ARTIFACT.sizeBytes, 0L, true)
                }
            ) { done, total, speedBps ->
                onProgress("", done, total, speedBps, false)
            }
            if (isCancelled()) throw CancellationException("下载已取消")

            onProgress("正在写入模型文件…", SPEAKER_MODEL_ARTIFACT.sizeBytes, SPEAKER_MODEL_ARTIFACT.sizeBytes, 0L, true)
            val targetModel = File(tmpDir, "model.onnx")
            partFile.copyTo(targetModel, overwrite = true)
            val marker = JSONObject().apply {
                put("model_id", VoiceprintMatcher.DEFAULT_MODEL_ID)
                put("dir_id", SPEAKER_MODEL_DIR_ID)
                put("sha256", SPEAKER_MODEL_ARTIFACT.sha256)
                put("size_bytes", targetModel.length())
                put("installed_at_ms", System.currentTimeMillis())
            }
            File(tmpDir, ".installed.json").writeText(marker.toString(2))

            val backupDir = File(root, ".bak_${SPEAKER_MODEL_DIR_ID}_${System.currentTimeMillis()}")
            var movedOldToBackup = false
            if (finalDir.exists()) {
                if (finalDir.renameTo(backupDir)) {
                    movedOldToBackup = true
                } else {
                    finalDir.deleteRecursively()
                }
            }
            if (!tmpDir.renameTo(finalDir)) {
                if (movedOldToBackup && backupDir.exists()) {
                    runCatching { backupDir.renameTo(finalDir) }
                }
                throw IOException("保存声纹模型目录失败，请重试")
            }
            runCatching { backupDir.deleteRecursively() }
            runCatching { partFile.delete() }
            return resolveSpeakerModelFile(context)
                ?: throw IOException("声纹模型校验落盘失败")
        } catch (t: Throwable) {
            runCatching { tmpDir.deleteRecursively() }
            throw t
        }
    }

    private val vadArtifact = ModelArtifact(
        fileName = "silero_vad.onnx",
        officialUrl = "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/silero_vad.onnx",
        mirrorUrls = listOf(
            "https://gh-proxy.org/https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/silero_vad.onnx",
            "https://edgeone.gh-proxy.com/https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/silero_vad.onnx",
            "https://cdn.gh-proxy.com/https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/silero_vad.onnx",
            "https://gh-proxy.com/https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/silero_vad.onnx"
        ),
        sha256 = "9e2449e1087496d8d4caba907f23e0bd3f78d91fa552479bb9c23ac09cbb1fd6",
        sizeBytes = 643_854L,
        isTarBz2 = false
    )

    // Built-in pinned catalog with verified upstream SHA-256 digests (real streaming Zipformer models).
    val BUILTIN_PACKS: List<VoiceModelPack> = listOf(
        VoiceModelPack(
            id = "zipformer-zh-en-punct-480ms",
            displayName = "中英双语带标点流式（推荐）",
            subtitle = "低延迟实时流式识别，中英文与编程术语识别更准，支持自动加标点",
            totalSizeMB = 128,
            vadArtifact = vadArtifact,
            asrArtifact = ModelArtifact(
                fileName = "sherpa-onnx-x-asr-480ms-streaming-zipformer-transducer-zh-en-punct-int8-2026-06-05.tar.bz2",
                officialUrl = "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-x-asr-480ms-streaming-zipformer-transducer-zh-en-punct-int8-2026-06-05.tar.bz2",
                mirrorUrls = listOf(
                    "https://gh-proxy.org/https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-x-asr-480ms-streaming-zipformer-transducer-zh-en-punct-int8-2026-06-05.tar.bz2",
                    "https://edgeone.gh-proxy.com/https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-x-asr-480ms-streaming-zipformer-transducer-zh-en-punct-int8-2026-06-05.tar.bz2",
                    "https://cdn.gh-proxy.com/https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-x-asr-480ms-streaming-zipformer-transducer-zh-en-punct-int8-2026-06-05.tar.bz2",
                    "https://gh-proxy.com/https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-x-asr-480ms-streaming-zipformer-transducer-zh-en-punct-int8-2026-06-05.tar.bz2"
                ),
                sha256 = "fa5f63d618e5a01526e275a358bb7772e403f84808a4769fba52cffd8160bf74",
                sizeBytes = 133_895_136L,
                isTarBz2 = true
            ),
            modelingUnit = "cjkchar+bpe"
        ),
        VoiceModelPack(
            id = "zipformer-zh-multi-59m",
            displayName = "轻量中文流式（省流量）",
            subtitle = "轻量实时中文流式识别，仅约 60 MB，下载快占用低",
            totalSizeMB = 60,
            vadArtifact = vadArtifact,
            asrArtifact = ModelArtifact(
                fileName = "sherpa-onnx-streaming-zipformer-multi-zh-hans-int8-2023-12-13.tar.bz2",
                officialUrl = "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-streaming-zipformer-multi-zh-hans-int8-2023-12-13.tar.bz2",
                mirrorUrls = listOf(
                    "https://gh-proxy.org/https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-streaming-zipformer-multi-zh-hans-int8-2023-12-13.tar.bz2",
                    "https://edgeone.gh-proxy.com/https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-streaming-zipformer-multi-zh-hans-int8-2023-12-13.tar.bz2",
                    "https://cdn.gh-proxy.com/https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-streaming-zipformer-multi-zh-hans-int8-2023-12-13.tar.bz2",
                    "https://gh-proxy.com/https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-streaming-zipformer-multi-zh-hans-int8-2023-12-13.tar.bz2"
                ),
                sha256 = "1a6a02447bc3e7904ff285e40446ca8f368a951f0c64ae435d389a3592faaea1",
                sizeBytes = 62_041_550L,
                isTarBz2 = true
            ),
            modelingUnit = "cjkchar"
        )
    )

    private val httpClient: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(12, TimeUnit.SECONDS)
            .readTimeout(25, TimeUnit.SECONDS)
            .callTimeout(15, TimeUnit.MINUTES)
            .followRedirects(true)
            .followSslRedirects(false) // Never allow HTTPS -> HTTP downgrade
            .build()
    }

    private val probeHttpClient: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(3, TimeUnit.SECONDS)
            .readTimeout(4, TimeUnit.SECONDS)
            .callTimeout(5, TimeUnit.SECONDS)
            .followRedirects(true)
            .followSslRedirects(false) // Never allow HTTPS -> HTTP downgrade
            .build()
    }

    private fun prefs(context: Context) =
        context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    fun pluginsRootDir(context: Context): File =
        File(context.applicationContext.filesDir, "voice_plugins")

    fun isPrivacyAccepted(context: Context): Boolean =
        prefs(context).getBoolean(KEY_PRIVACY_ACCEPTED, false)

    fun setPrivacyAccepted(context: Context, accepted: Boolean) {
        prefs(context).edit().putBoolean(KEY_PRIVACY_ACCEPTED, accepted).apply()
    }

    fun isPerfTraceEnabled(context: Context): Boolean =
        prefs(context).getBoolean(KEY_PERF_TRACE_ENABLED, false)

    fun setPerfTraceEnabled(context: Context, enabled: Boolean, markDirty: Boolean = false) {
        prefs(context).edit()
            .putBoolean(KEY_PERF_TRACE_ENABLED, enabled)
            .putBoolean(KEY_PERF_TRACE_DIRTY, markDirty)
            .apply()
    }

    fun isPerfTraceDirty(context: Context): Boolean =
        prefs(context).getBoolean(KEY_PERF_TRACE_DIRTY, false)

    fun clearPerfTraceDirty(context: Context, expectedEnabled: Boolean? = null) {
        if (expectedEnabled != null && isPerfTraceEnabled(context) != expectedEnabled) {
            return
        }
        prefs(context).edit().putBoolean(KEY_PERF_TRACE_DIRTY, false).apply()
    }

    fun getPerfTraceSummary(context: Context): String =
        if (isPerfTraceEnabled(context)) "已开启（仅记录耗时）" else "已关闭（零开销）"

    fun normalizeMirrorUrl(raw: String): String {
        val clean = raw.trim()
        if (clean.isEmpty()) return ""
        if (!clean.startsWith("https://", ignoreCase = true)) {
            throw IllegalArgumentException("镜像源地址必须使用 https://")
        }
        val parsed = clean.toHttpUrlOrNull()
            ?: throw IllegalArgumentException("镜像源地址格式无效，请检查后重试")
        if (parsed.scheme != "https" || parsed.host.isBlank() ||
            parsed.username.isNotEmpty() || parsed.password.isNotEmpty() ||
            parsed.query != null || parsed.fragment != null
        ) {
            throw IllegalArgumentException("镜像源仅支持标准 https:// 地址（不含查询参数）")
        }
        val base = parsed.toString()
        return if (base.endsWith("/")) base else "$base/"
    }

    fun getMirrorPrefix(context: Context): String {
        val raw = prefs(context).getString(KEY_MIRROR_PREFIX, DEFAULT_MIRROR_PREFIX)?.trim().orEmpty()
        if (raw.isEmpty()) return ""
        return runCatching { normalizeMirrorUrl(raw) }.getOrDefault(DEFAULT_MIRROR_PREFIX)
    }

    fun setMirrorPrefix(context: Context, prefix: String) {
        val norm = normalizeMirrorUrl(prefix)
        prefs(context).edit().putString(KEY_MIRROR_PREFIX, norm).apply()
    }

    fun getCustomMirrors(context: Context): List<String> {
        val raw = prefs(context).getString(KEY_CUSTOM_MIRRORS, null)?.trim().orEmpty()
        if (raw.isEmpty()) return emptyList()
        val builtinUrls = BUILTIN_MIRRORS.mapTo(HashSet()) { it.url }
        val out = ArrayList<String>()
        runCatching {
            val arr = JSONArray(raw)
            for (i in 0 until arr.length()) {
                val item = runCatching { normalizeMirrorUrl(arr.optString(i, "")) }.getOrDefault("")
                if (item.isNotEmpty() && item !in builtinUrls && item !in out) {
                    out.add(item)
                    if (out.size >= MAX_CUSTOM_MIRRORS) break
                }
            }
        }
        return out
    }

    private fun saveCustomMirrors(context: Context, list: List<String>) {
        val arr = JSONArray()
        for (u in list.take(MAX_CUSTOM_MIRRORS)) {
            arr.put(u)
        }
        prefs(context).edit().putString(KEY_CUSTOM_MIRRORS, arr.toString()).apply()
    }

    fun addOrUpdateCustomMirror(context: Context, newRaw: String, replaceOldUrl: String? = null): String {
        val norm = normalizeMirrorUrl(newRaw)
        if (norm.isEmpty()) {
            throw IllegalArgumentException("请输入 https:// 开头的镜像源地址")
        }
        val builtinUrls = BUILTIN_MIRRORS.mapTo(HashSet()) { it.url }
        val list = getCustomMirrors(context).toMutableList()
        val oldNorm = replaceOldUrl?.let { runCatching { normalizeMirrorUrl(it) }.getOrDefault("") }.orEmpty()
        if (oldNorm.isNotEmpty()) {
            list.remove(oldNorm)
            if (getMirrorPrefix(context) == oldNorm) {
                prefs(context).edit().putString(KEY_MIRROR_PREFIX, DEFAULT_MIRROR_PREFIX).apply()
            }
        }
        if (norm !in builtinUrls) {
            list.remove(norm)
            list.add(0, norm)
        }
        saveCustomMirrors(context, list)
        invalidateRaceCache()
        return norm
    }

    fun removeCustomMirror(context: Context, url: String) {
        val norm = runCatching { normalizeMirrorUrl(url) }.getOrDefault(url.trim())
        val list = getCustomMirrors(context).toMutableList()
        if (list.remove(norm)) {
            saveCustomMirrors(context, list)
        }
        if (getMirrorPrefix(context) == norm) {
            prefs(context).edit().putString(KEY_MIRROR_PREFIX, DEFAULT_MIRROR_PREFIX).apply()
        }
        invalidateRaceCache()
    }

    fun invalidateRaceCache() {
        raceCacheEpoch.incrementAndGet()
        raceCache.set(RaceCacheSnapshot(emptyList(), 0L))
    }

    fun getLastRaceResultMap(): Map<String, MirrorRaceResult> {
        val snap = raceCache.get().results
        if (snap.isEmpty()) return emptyMap()
        return snap.associateBy { it.option.url }
    }

    fun getMirrorListSummary(context: Context): String {
        val all = allMirrorOptions(context)
        val validUrls = all.mapTo(HashSet()) { it.url }
        val customCount = all.count { it.isCustom }
        val winner = raceCache.get().results.firstOrNull { it.ok && it.option.url in validUrls }
        return when {
            winner != null -> "最快 ${winner.option.shortName} (${winner.latencyMs}ms)"
            customCount > 0 -> "共 ${all.size} 个（含 $customCount 自定义）· 自动竞速"
            else -> "共 ${all.size} 个 · 下载前自动竞速"
        }
    }

    suspend fun raceMirrors(
        context: Context,
        sampleOfficialUrl: String = vadArtifact.officialUrl,
        forceFresh: Boolean = true
    ): List<MirrorRaceResult> = withContext(Dispatchers.IO) {
        val localCancelled = AtomicBoolean(false)
        val jobHandle = coroutineContext[Job]?.invokeOnCompletion { cause ->
            if (cause != null) localCancelled.set(true)
        }
        try {
            raceMirrorsBlocking(
                context = context.applicationContext,
                sampleOfficialUrl = sampleOfficialUrl,
                forceFresh = forceFresh,
                isCancelled = { localCancelled.get() }
            )
        } finally {
            jobHandle?.dispose()
        }
    }

    /**
     * Concurrently probes every mirror in [allMirrorOptions] (including user-added custom mirrors
     * and direct GitHub) with a 64 KB HTTPS Range GET and ranks reachable mirrors fastest-first.
     */
    fun raceMirrorsBlocking(
        context: Context,
        sampleOfficialUrl: String = vadArtifact.officialUrl,
        forceFresh: Boolean = false,
        isCancelled: () -> Boolean = { false },
        raceCallsRegistry: CopyOnWriteArrayList<Call> = activeRaceCalls
    ): List<MirrorRaceResult> {
        if (isCancelled()) throw CancellationException("测速已取消")
        val options = allMirrorOptions(context)
        if (options.isEmpty()) return emptyList()

        val startEpoch = raceCacheEpoch.get()
        val now = System.currentTimeMillis()
        val cachedSnap = raceCache.get()
        if (!forceFresh && cachedSnap.results.isNotEmpty() && (now - cachedSnap.atMs) < RACE_CACHE_TTL_MS) {
            val cachedUrls = cachedSnap.results.map { it.option.url }.toSet()
            val curUrls = options.map { it.url }.toSet()
            if (cachedUrls == curUrls) {
                return cachedSnap.results
            }
        }

        val resultsByUrl = ConcurrentHashMap<String, MirrorRaceResult>()
        val allDone = CountDownLatch(options.size)
        val okCount = AtomicInteger(0)
        val firstOkAt = AtomicLong(0L)
        val raceEnded = AtomicBoolean(false)
        val probeCalls = CopyOnWriteArrayList<Call>()

        for (opt in options) {
            val targetUrl = buildArtifactUrlForMirror(opt.url, sampleOfficialUrl)
            if (!targetUrl.startsWith("https://", ignoreCase = true)) {
                resultsByUrl[opt.url] = MirrorRaceResult(opt, Long.MAX_VALUE, false, "非 HTTPS")
                allDone.countDown()
                continue
            }
            val t = Thread({
                val startNs = System.nanoTime()
                var call: Call? = null
                try {
                    if (raceEnded.get() || isCancelled()) {
                        return@Thread
                    }
                    val req = Request.Builder()
                        .url(targetUrl)
                        .header("Range", RACE_SAMPLE_RANGE)
                        .get()
                        .build()
                    call = probeHttpClient.newCall(req)
                    probeCalls.add(call)
                    raceCallsRegistry.add(call)
                    if (raceEnded.get() || isCancelled()) {
                        call.cancel()
                        return@Thread
                    }
                    call.execute().use { resp ->
                        val code = resp.code
                        if (code != 200 && code != 206) {
                            resultsByUrl[opt.url] = MirrorRaceResult(opt, Long.MAX_VALUE, false, "HTTP $code")
                            return@use
                        }
                        val ct = resp.header("Content-Type")?.lowercase(Locale.US).orEmpty()
                        if (ct.startsWith("text/html") ||
                            ct.startsWith("text/plain") ||
                            ct.startsWith("application/json") ||
                            ct.startsWith("application/xml")
                        ) {
                            resultsByUrl[opt.url] = MirrorRaceResult(opt, Long.MAX_VALUE, false, "错误页")
                            return@use
                        }
                        val body = resp.body
                        if (body == null) {
                            resultsByUrl[opt.url] = MirrorRaceResult(opt, Long.MAX_VALUE, false, "空响应")
                            return@use
                        }
                        // Read full 64 KB sample to measure real throughput and filter truncated error pages.
                        val buf = ByteArray(16 * 1024)
                        var readTotal = 0
                        body.byteStream().use { input ->
                            while (readTotal < RACE_SAMPLE_BYTES) {
                                if (raceEnded.get() || isCancelled() || Thread.currentThread().isInterrupted || call.isCanceled()) {
                                    throw IOException("已取消")
                                }
                                val n = input.read(buf)
                                if (n <= 0) break
                                readTotal += n
                            }
                        }
                        if (readTotal < RACE_SAMPLE_BYTES) {
                            resultsByUrl[opt.url] = MirrorRaceResult(opt, Long.MAX_VALUE, false, "数据不完整")
                            return@use
                        }
                        val elapsedMs = ((System.nanoTime() - startNs) / 1_000_000L).coerceAtLeast(1L)
                        resultsByUrl[opt.url] = MirrorRaceResult(opt, elapsedMs, true)
                        firstOkAt.compareAndSet(0L, System.currentTimeMillis())
                        okCount.incrementAndGet()
                    }
                } catch (e: Throwable) {
                    val msg = if (call?.isCanceled() == true || raceEnded.get() || isCancelled()) "超时" else e.javaClass.simpleName
                    resultsByUrl.putIfAbsent(opt.url, MirrorRaceResult(opt, Long.MAX_VALUE, false, msg))
                } finally {
                    call?.let {
                        probeCalls.remove(it)
                        raceCallsRegistry.remove(it)
                    }
                    allDone.countDown()
                }
            }, "voice-mirror-race-${opt.shortName.take(12)}")
            t.isDaemon = true
            t.start()
        }

        val deadline = System.currentTimeMillis() + RACE_TOTAL_TIMEOUT_MS
        while (System.currentTimeMillis() < deadline) {
            if (isCancelled()) {
                raceEnded.set(true)
                for (c in probeCalls) {
                    runCatching { c.cancel() }
                    raceCallsRegistry.remove(c)
                }
                throw CancellationException("测速已取消")
            }
            if (allDone.await(80L, TimeUnit.MILLISECONDS)) break
            val firstTs = firstOkAt.get()
            if (okCount.get() >= 2 && firstTs > 0L && (System.currentTimeMillis() - firstTs) >= RACE_EARLY_GRACE_MS) {
                break
            }
        }

        // Flip raceEnded BEFORE cancelling probes so late-starting worker threads cannot escape.
        raceEnded.set(true)
        for (c in probeCalls) {
            runCatching { c.cancel() }
            raceCallsRegistry.remove(c)
        }
        if (isCancelled()) {
            throw CancellationException("测速已取消")
        }

        val sorted = options.map { opt ->
            resultsByUrl[opt.url] ?: MirrorRaceResult(opt, Long.MAX_VALUE, false, "超时")
        }.sortedWith(
            compareBy<MirrorRaceResult>({ !it.ok }, { it.latencyMs })
        )

        if (!isCancelled() && raceCacheEpoch.get() == startEpoch) {
            raceCache.set(RaceCacheSnapshot(sorted, System.currentTimeMillis()))
        }
        return sorted
    }

    private fun buildArtifactUrlForMirror(mirrorUrl: String, officialUrl: String): String {
        val clean = mirrorUrl.trim()
        if (clean.isEmpty()) return officialUrl
        val normPrefix = if (clean.endsWith("/")) clean else "$clean/"
        return normPrefix + officialUrl
    }

    fun allMirrorOptions(context: Context): List<MirrorSourceOption> {
        val list = ArrayList<MirrorSourceOption>(BUILTIN_MIRRORS.size + 4)
        list.addAll(BUILTIN_MIRRORS)
        for (u in getCustomMirrors(context)) {
            val host = u.toHttpUrlOrNull()?.host ?: u.removePrefix("https://").trimEnd('/')
            list.add(
                MirrorSourceOption(
                    name = "$host（自定义）",
                    shortName = host.take(24),
                    url = u,
                    subtitle = "自定义镜像源 · $u",
                    isCustom = true
                )
            )
        }
        // Also surface an ad-hoc saved prefix (from earlier builds) if not yet in builtin/custom.
        val cur = getMirrorPrefix(context)
        if (cur.isNotEmpty() && list.none { it.url == cur }) {
            val host = cur.toHttpUrlOrNull()?.host ?: cur.removePrefix("https://").trimEnd('/')
            list.add(
                MirrorSourceOption(
                    name = "$host（自定义）",
                    shortName = host.take(24),
                    url = cur,
                    subtitle = "当前自定义镜像源 · $cur",
                    isCustom = true
                )
            )
        }
        return list
    }

    fun getAssistantName(context: Context): String {
        val raw = prefs(context).getString(KEY_ASSISTANT_NAME, DEFAULT_ASSISTANT_NAME)?.trim().orEmpty()
        return raw.ifEmpty { DEFAULT_ASSISTANT_NAME }
    }

    fun setAssistantName(context: Context, name: String) {
        val clean = name.trim()
            .filter { it >= ' ' && it != '<' && it != '>' && it != '\u007f' }
            .take(16)
            .trim()
        prefs(context).edit().putString(KEY_ASSISTANT_NAME, clean.ifEmpty { DEFAULT_ASSISTANT_NAME }).apply()
    }

    fun getTtsVoice(context: Context): String {
        val saved = prefs(context).getString(KEY_TTS_VOICE, DEFAULT_TTS_VOICE)?.trim().orEmpty()
        return if (TTS_VOICE_OPTIONS.any { it.id == saved }) saved else DEFAULT_TTS_VOICE
    }

    fun setTtsVoice(context: Context, voiceId: String) {
        val valid = if (TTS_VOICE_OPTIONS.any { it.id == voiceId }) voiceId else DEFAULT_TTS_VOICE
        prefs(context).edit().putString(KEY_TTS_VOICE, valid).apply()
    }

    fun getTtsVoiceOption(context: Context): TtsVoiceOption {
        val id = getTtsVoice(context)
        return TTS_VOICE_OPTIONS.firstOrNull { it.id == id } ?: TTS_VOICE_OPTIONS.first()
    }

    fun getEouSilenceMs(context: Context): Long {
        val p = prefs(context)
        if (p.contains(KEY_EOU_SILENCE_MS_V2)) {
            return p.getLong(KEY_EOU_SILENCE_MS_V2, 850L).coerceIn(550L, 4500L)
        }
        // Preserve explicit slow-thinking preference (>= 1800ms) from v1; otherwise adopt faster 850ms default.
        val legacy = p.getLong(KEY_EOU_SILENCE_MS, -1L)
        return if (legacy >= 1800L) legacy.coerceIn(550L, 4500L) else 850L
    }

    fun setEouSilenceMs(context: Context, ms: Long) {
        val clamped = ms.coerceIn(550L, 4500L)
        prefs(context).edit()
            .putLong(KEY_EOU_SILENCE_MS_V2, clamped)
            .putLong(KEY_EOU_SILENCE_MS, clamped)
            .apply()
    }

    fun isAutoBargeInEnabled(context: Context): Boolean =
        prefs(context).getBoolean(KEY_AUTO_BARGE_IN_ENABLED, true)

    fun setAutoBargeInEnabled(context: Context, enabled: Boolean) {
        prefs(context).edit().putBoolean(KEY_AUTO_BARGE_IN_ENABLED, enabled).apply()
    }

    fun getBargeInSensitivity(context: Context): String {
        val raw = prefs(context).getString(KEY_BARGE_IN_SENSITIVITY, BARGE_IN_SENS_BALANCED)?.trim().orEmpty()
        return when (raw) {
            BARGE_IN_SENS_SENSITIVE, BARGE_IN_SENS_CONSERVATIVE -> raw
            else -> BARGE_IN_SENS_BALANCED
        }
    }

    fun setBargeInSensitivity(context: Context, sensitivity: String) {
        val norm = when (sensitivity.trim()) {
            BARGE_IN_SENS_SENSITIVE, BARGE_IN_SENS_CONSERVATIVE -> sensitivity.trim()
            else -> BARGE_IN_SENS_BALANCED
        }
        prefs(context).edit().putString(KEY_BARGE_IN_SENSITIVITY, norm).apply()
    }

    fun getBargeInSensitivityEnum(context: Context): VoiceBargeInConfig.BargeInSensitivity =
        VoiceBargeInConfig.BargeInSensitivity.fromPref(getBargeInSensitivity(context))

    fun setBargeInSensitivityEnum(context: Context, sensitivity: VoiceBargeInConfig.BargeInSensitivity) {
        setBargeInSensitivity(context, sensitivity.prefValue)
    }

    fun isVoiceprintEnabled(context: Context): Boolean =
        prefs(context).getBoolean(KEY_VOICEPRINT_ENABLED, true)

    fun setVoiceprintEnabled(context: Context, enabled: Boolean) {
        prefs(context).edit().putBoolean(KEY_VOICEPRINT_ENABLED, enabled).apply()
    }

    fun isVoiceprintSpeakerFilterEnabled(context: Context): Boolean =
        prefs(context).getBoolean(KEY_VOICEPRINT_SPEAKER_FILTER_ENABLED, false)

    fun setVoiceprintSpeakerFilterEnabled(context: Context, enabled: Boolean) {
        prefs(context).edit().putBoolean(KEY_VOICEPRINT_SPEAKER_FILTER_ENABLED, enabled).apply()
    }

    fun isVoiceprintIgnoreToneEnabled(context: Context): Boolean =
        prefs(context).getBoolean(KEY_VOICEPRINT_IGNORE_TONE_ENABLED, false)

    fun setVoiceprintIgnoreToneEnabled(context: Context, enabled: Boolean) {
        prefs(context).edit().putBoolean(KEY_VOICEPRINT_IGNORE_TONE_ENABLED, enabled).apply()
    }

    /**
     * Returns whether on-device voiceprint barge-in guard is effectively active
     * (requires `auto_barge_in_enabled == true`).
     */
    fun isVoiceprintBargeInEffectivelyActive(context: Context): Boolean {
        if (!VoicePluginProvider.isSupportedInBuild()) return false
        if (!isAutoBargeInEnabled(context)) return false
        if (!isVoiceprintEnabled(context)) return false
        if (!isSpeakerModelInstalled(context)) return false
        return VoiceprintStore.isEnrolled(context)
    }

    /**
     * Returns whether on-device listening speaker filter ("仅本人可语音对话") is effectively active.
     * Strictly orthogonal to [isAutoBargeInEnabled]: remains active even when barge-in is disabled.
     */
    fun isVoiceprintSpeakerFilterEffectivelyActive(context: Context): Boolean {
        if (!VoicePluginProvider.isSupportedInBuild()) return false
        if (!isVoiceprintSpeakerFilterEnabled(context)) return false
        if (!isSpeakerModelInstalled(context)) return false
        return VoiceprintStore.isEnrolled(context)
    }

    /**
     * Returns whether EITHER voiceprint barge-in guard OR listening speaker filter needs the
     * on-device speaker verification engine to be loaded and kept alive.
     */
    fun isAnyVoiceprintFeatureEffectivelyActive(context: Context): Boolean =
        isVoiceprintBargeInEffectivelyActive(context) || isVoiceprintSpeakerFilterEffectivelyActive(context)

    /** Backward-compatible alias for [isVoiceprintBargeInEffectivelyActive]. */
    fun isVoiceprintEffectivelyActive(context: Context): Boolean =
        isVoiceprintBargeInEffectivelyActive(context)

    fun getBargeInSummary(context: Context): String {
        if (!isAutoBargeInEnabled(context)) return "已关闭（仅手动打断）"
        return when (getBargeInSensitivity(context)) {
            BARGE_IN_SENS_SENSITIVE -> "开启 · 灵敏"
            BARGE_IN_SENS_CONSERVATIVE -> "开启 · 防误触"
            else -> "开启 · 均衡"
        }
    }

    fun getBargeInThresholdTuning(sensitivity: String): BargeInTuning = when (sensitivity) {
        BARGE_IN_SENS_SENSITIVE -> BargeInTuning(levelScale = 0.80f, frameDelta = -1)
        BARGE_IN_SENS_CONSERVATIVE -> BargeInTuning(levelScale = 1.25f, frameDelta = 2)
        else -> BargeInTuning(levelScale = 1.00f, frameDelta = 0)
    }

    fun isMutedSpeechReminderEnabled(context: Context): Boolean =
        prefs(context).getBoolean(KEY_MUTED_SPEECH_REMINDER_ENABLED, true)

    fun setMutedSpeechReminderEnabled(context: Context, enabled: Boolean) {
        prefs(context).edit().putBoolean(KEY_MUTED_SPEECH_REMINDER_ENABLED, enabled).apply()
    }

    fun getMutedSpeechReminderSummary(context: Context): String =
        if (isMutedSpeechReminderEnabled(context)) "已开启（软静音开口提醒）" else "已关闭"

    fun getNavFilterMode(context: Context): String {
        val raw = prefs(context).getString(KEY_NAV_FILTER_MODE, NAV_FILTER_SMART)?.trim().orEmpty()
        return when (raw) {
            NAV_FILTER_WAKE_WORD, NAV_FILTER_OFF -> raw
            else -> NAV_FILTER_SMART
        }
    }

    fun setNavFilterMode(context: Context, mode: String) {
        val norm = when (mode.trim()) {
            NAV_FILTER_WAKE_WORD, NAV_FILTER_OFF -> mode.trim()
            else -> NAV_FILTER_SMART
        }
        prefs(context).edit().putString(KEY_NAV_FILTER_MODE, norm).apply()
    }

    fun getNavFilterSummary(context: Context): String = when (getNavFilterMode(context)) {
        NAV_FILTER_WAKE_WORD -> "驾驶严控 · 需带称呼"
        NAV_FILTER_OFF -> "已关闭"
        else -> "智能过滤导航（推荐）"
    }

    fun getDefaultMode(context: Context): String =
        prefs(context).getString(KEY_DEFAULT_MODE, "brainstorm") ?: "brainstorm"

    fun setDefaultMode(context: Context, mode: String) {
        val norm = if (mode == "handsfree") "handsfree" else "brainstorm"
        prefs(context).edit().putString(KEY_DEFAULT_MODE, norm).apply()
    }

    internal fun normalizeEngineMode(raw: String?): String {
        val norm = raw?.trim().orEmpty()
        return when {
            norm.equals(ENGINE_DIRECT_MAIN, ignoreCase = true) -> ENGINE_DIRECT_MAIN
            norm.equals(ENGINE_AGY_SUBAGENT, ignoreCase = true) -> ENGINE_AGY_SUBAGENT
            else -> ENGINE_LIGHT_HTTP
        }
    }

    internal fun engineModeShortLabel(mode: String): String {
        return when (normalizeEngineMode(mode)) {
            ENGINE_DIRECT_MAIN -> "主会话直通"
            ENGINE_AGY_SUBAGENT -> "agy 子代理"
            else -> "轻量助手（默认）"
        }
    }

    fun getEngineMode(context: Context): String {
        return normalizeEngineMode(prefs(context).getString(KEY_ENGINE_MODE, ENGINE_LIGHT_HTTP))
    }

    fun setEngineMode(context: Context, mode: String) {
        prefs(context).edit().putString(KEY_ENGINE_MODE, normalizeEngineMode(mode)).apply()
    }

    fun getEngineModeShortLabel(context: Context): String {
        return engineModeShortLabel(getEngineMode(context))
    }

    fun getActivePackId(context: Context): String =
        prefs(context).getString(KEY_ACTIVE_PACK_ID, "")?.trim().orEmpty()

    fun setActivePackId(context: Context, packId: String) {
        prefs(context).edit().putString(KEY_ACTIVE_PACK_ID, packId.trim()).apply()
    }

    fun isInstalled(context: Context, packId: String = getActivePackId(context)): Boolean {
        if (packId.isBlank()) return false
        return resolveInstalledFiles(context, packId) != null
    }

    fun hasAnyInstalledPack(context: Context): Boolean {
        return resolveActiveOrFallbackInstalledFiles(context) != null
    }

    /**
     * Resolves both the active/fallback packId and its verified model files so dictation engine
     * caching can key deterministically on `(packId, hotwords)`.
     */
    fun resolveActiveOrFallbackInstalledPack(context: Context): Pair<String, VoicePluginEngine.InstalledModelFiles>? {
        val active = getActivePackId(context)
        if (active.isNotBlank()) {
            resolveInstalledFiles(context, active)?.let { return active to it }
        }
        for (pack in BUILTIN_PACKS) {
            resolveInstalledFiles(context, pack.id)?.let { return pack.id to it }
        }
        return null
    }

    /**
     * Resolves the active installed offline ASR pack, falling back to any installed built-in pack
     * so dictation engine startup stays 100% consistent with [hasAnyInstalledPack].
     */
    fun resolveActiveOrFallbackInstalledFiles(context: Context): VoicePluginEngine.InstalledModelFiles? =
        resolveActiveOrFallbackInstalledPack(context)?.second

    fun installedPackIds(context: Context): Set<String> {
        val out = LinkedHashSet<String>()
        for (p in BUILTIN_PACKS) {
            if (resolveInstalledFiles(context, p.id) != null) out.add(p.id)
        }
        val root = pluginsRootDir(context)
        root.listFiles()?.forEach { dir ->
            if (dir.isDirectory && !dir.name.startsWith(".") && resolveInstalledFiles(context, dir.name) != null) {
                out.add(dir.name)
            }
        }
        return out
    }

    fun totalDiskUsageBytes(context: Context): Long {
        val root = pluginsRootDir(context)
        if (!root.exists()) return 0L
        return root.walkTopDown().filter { it.isFile }.sumOf { it.length() }
    }

    /**
     * Resolves verified installed model files for [packId] under filesDir/voice_plugins/<packId>.
     */
    fun resolveInstalledFiles(context: Context, packId: String): VoicePluginEngine.InstalledModelFiles? {
        if (!isSafePackId(packId)) return null
        val packDir = File(pluginsRootDir(context), packId)
        if (!packDir.isDirectory) return null
        val marker = File(packDir, ".installed.json")
        if (!marker.isFile) return null
        val vadFile = File(packDir, "silero_vad.onnx")
        if (!vadFile.isFile || vadFile.length() <= 0L) return null

        val allFiles = packDir.walkTopDown().filter { it.isFile }.toList()
        val encoder = pickBestOnnx(allFiles, "encoder") ?: return null
        val decoder = pickBestOnnx(allFiles, "decoder") ?: return null
        val joiner = pickBestOnnx(allFiles, "joiner") ?: return null
        val tokens = allFiles.firstOrNull { it.name.equals("tokens.txt", ignoreCase = true) } ?: return null
        // Sherpa-ONNX OnlineModelConfig.bpeVocab strictly expects plain-text bpe.vocab (NEVER binary bpe.model).
        val bpeVocab = allFiles.firstOrNull { it.name.equals("bpe.vocab", ignoreCase = true) }
        val meta = runCatching { JSONObject(marker.readText()) }.getOrNull()
        val rawUnit = if (meta != null && !meta.isNull("modeling_unit")) {
            meta.optString("modeling_unit", "").trim()
        } else {
            ""
        }
        val modelingUnit = rawUnit.ifEmpty {
            BUILTIN_PACKS.firstOrNull { it.id == packId }?.modelingUnit.orEmpty()
        }

        return VoicePluginEngine.InstalledModelFiles(
            vadModelFile = vadFile,
            encoderFile = encoder,
            decoderFile = decoder,
            joinerFile = joiner,
            tokensFile = tokens,
            bpeVocabFile = bpeVocab,
            modelingUnit = modelingUnit
        )
    }

    private fun pickBestOnnx(files: List<File>, keyword: String): File? {
        val candidates = files.filter {
            it.name.endsWith(".onnx", ignoreCase = true) &&
                it.name.contains(keyword, ignoreCase = true)
        }
        return candidates.firstOrNull { it.name.contains("int8", ignoreCase = true) }
            ?: candidates.firstOrNull()
    }

    /**
     * Downloads, verifies (fail-closed SHA-256), extracts (TarSlip-safe), and atomically activates
     * a voice model pack. Supports resumable download via HTTP Range on the temp artifact file.
     */
    fun installPack(
        context: Context,
        pack: VoiceModelPack,
        isCancelled: () -> Boolean = { false },
        onProgress: (DownloadProgress) -> Unit
    ): VoicePluginEngine.InstalledModelFiles {
        if (!isSafePackId(pack.id)) throw IllegalArgumentException("非法模型包 ID")
        validateArtifactStrict(pack.vadArtifact)
        validateArtifactStrict(pack.asrArtifact)

        val root = pluginsRootDir(context).apply { mkdirs() }
        val tmpDir = File(root, ".tmp_${pack.id}_${System.currentTimeMillis()}")
        val finalDir = File(root, pack.id)
        val cacheDir = File(root, ".dl_cache").apply { mkdirs() }

        try {
            if (isCancelled()) throw CancellationException("下载已取消")
            tmpDir.mkdirs()

            val vadSize = pack.vadArtifact.sizeBytes.coerceAtLeast(0L)
            val asrSize = pack.asrArtifact.sizeBytes.coerceAtLeast(0L)
            val combinedTotal = vadSize + asrSize
            val existingPart = getPackPartialBytes(context, pack)

            // 0. Race all configured mirrors (reusing a fresh <60s manual speed test if available).
            val allCount = allMirrorOptions(context).size
            onProgress(DownloadProgress("正在测速 $allCount 个镜像源…", existingPart, combinedTotal, 0L, false))
            val raced = raceMirrorsBlocking(
                context = context,
                sampleOfficialUrl = pack.asrArtifact.officialUrl,
                forceFresh = false,
                isCancelled = isCancelled
            )
            if (isCancelled()) throw CancellationException("下载已取消")
            val orderedMirrors = raced.map { it.option.url }

            // 1. Download + SHA-256 verify Silero VAD
            val vadCacheFile = File(cacheDir, "${pack.id}_vad.onnx.part")
            val existingAsrLen = File(cacheDir, "${pack.id}_asr.tar.bz2.part").takeIf { it.isFile }?.length() ?: 0L
            downloadWithResumeAndVerify(
                artifact = pack.vadArtifact,
                destFile = vadCacheFile,
                orderedMirrorUrls = orderedMirrors,
                stageLabel = "下载语音检测组件 (0.6 MB)",
                isCancelled = isCancelled,
                onVerifying = {
                    onProgress(DownloadProgress("正在校验语音检测组件…", vadSize + existingAsrLen, combinedTotal, 0L, true))
                }
            ) { done, _, speedBps ->
                onProgress(DownloadProgress("", done + existingAsrLen, combinedTotal, speedBps, false))
            }
            if (isCancelled()) throw CancellationException("下载已取消")
            vadCacheFile.copyTo(File(tmpDir, "silero_vad.onnx"), overwrite = true)

            // 2. Download + SHA-256 verify streaming ASR tar.bz2
            val asrCacheFile = File(cacheDir, "${pack.id}_asr.tar.bz2.part")
            val actualVadLen = vadCacheFile.length().coerceAtLeast(vadSize)
            downloadWithResumeAndVerify(
                artifact = pack.asrArtifact,
                destFile = asrCacheFile,
                orderedMirrorUrls = orderedMirrors,
                stageLabel = "下载语音模型 (${pack.totalSizeMB} MB)",
                isCancelled = isCancelled,
                onVerifying = {
                    onProgress(DownloadProgress("正在校验文件完整性…", combinedTotal, combinedTotal, 0L, true))
                }
            ) { done, total, speedBps ->
                val effectiveTotal = if (total > 0L) actualVadLen + total else combinedTotal
                onProgress(DownloadProgress("", actualVadLen + done, effectiveTotal, speedBps, false))
            }
            if (isCancelled()) throw CancellationException("下载已取消")

            // 3. Extract safely with TarSlip canonical containment check
            onProgress(DownloadProgress("正在校验并解压模型文件…", combinedTotal, combinedTotal, 0L, true))
            val asrDir = File(tmpDir, "asr").apply { mkdirs() }
            extractTarBz2Safely(asrCacheFile, asrDir)

            // Write verified install metadata
            val marker = JSONObject().apply {
                put("pack_id", pack.id)
                put("installed_at_ms", System.currentTimeMillis())
                put("vad_sha256", pack.vadArtifact.sha256)
                put("asr_sha256", pack.asrArtifact.sha256)
                put("modeling_unit", pack.modelingUnit)
            }
            File(tmpDir, ".installed.json").writeText(marker.toString(2))

            // 4. Atomic directory swap
            val backupDir = File(root, ".bak_${pack.id}_${System.currentTimeMillis()}")
            if (finalDir.exists()) {
                if (!finalDir.renameTo(backupDir)) {
                    finalDir.deleteRecursively()
                }
            }
            if (!tmpDir.renameTo(finalDir)) {
                throw IOException("保存模型目录失败，请重试")
            }
            runCatching { backupDir.deleteRecursively() }
            runCatching { vadCacheFile.delete() }
            runCatching { asrCacheFile.delete() }

            setActivePackId(context, pack.id)
            return resolveInstalledFiles(context, pack.id)
                ?: throw IOException("模型文件不完整，请重新下载")
        } catch (t: Throwable) {
            runCatching { tmpDir.deleteRecursively() }
            throw t
        }
    }

    /**
     * Fetches and verifies an external signed manifest (`manifest.json` + `manifest.json.sig`)
     * using Ed25519 signature verification and strict non-empty SHA-256 validation (fail-closed).
     */
    fun fetchSignedManifestPacks(manifestHttpsUrl: String, rawPubKeyB64: String = RELEASE_ED25519_RAW_PUB_B64): List<VoiceModelPack> {
        val cleanUrl = manifestHttpsUrl.trim()
        if (!cleanUrl.startsWith("https://", ignoreCase = true)) {
            throw IOException("清单地址必须为 https://")
        }
        val sigUrl = "$cleanUrl.sig"
        val manifestBytes = downloadSmallBytesHttps(cleanUrl, 512 * 1024)
        val sigBytes = downloadSmallBytesHttps(sigUrl, 4 * 1024)
        verifyEd25519Signature(manifestBytes, sigBytes, rawPubKeyB64)

        val root = JSONObject(String(manifestBytes, Charsets.UTF_8))
        val arr = root.optJSONArray("packs") ?: JSONArray()
        val out = ArrayList<VoiceModelPack>()
        for (i in 0 until arr.length()) {
            val o = arr.optJSONObject(i) ?: continue
            val id = o.optString("id", "").trim()
            if (!isSafePackId(id)) continue
            val vadObj = o.optJSONObject("vad") ?: continue
            val asrObj = o.optJSONObject("asr") ?: continue
            val vadArt = parseArtifact(vadObj, isTar = false)
            val asrArt = parseArtifact(asrObj, isTar = true)
            validateArtifactStrict(vadArt)
            validateArtifactStrict(asrArt)
            out.add(
                VoiceModelPack(
                    id = id,
                    displayName = o.optString("display_name", id),
                    subtitle = o.optString("subtitle", ""),
                    totalSizeMB = o.optInt("total_size_mb", 0),
                    vadArtifact = vadArt,
                    asrArtifact = asrArt,
                    modelingUnit = o.optString("modeling_unit", "")
                )
            )
        }
        return out
    }

    fun uninstallPack(context: Context, packId: String) {
        if (!isSafePackId(packId)) return
        val dir = File(pluginsRootDir(context), packId)
        runCatching { dir.deleteRecursively() }
        if (getActivePackId(context) == packId) {
            val remaining = installedPackIds(context).firstOrNull().orEmpty()
            setActivePackId(context, remaining)
        }
    }

    fun uninstallAll(context: Context) {
        runCatching { pluginsRootDir(context).deleteRecursively() }
        setActivePackId(context, "")
    }

    private fun parseArtifact(o: JSONObject, isTar: Boolean): ModelArtifact {
        val mirrors = ArrayList<String>()
        val mArr = o.optJSONArray("mirror_urls")
        if (mArr != null) {
            for (i in 0 until mArr.length()) {
                val u = mArr.optString(i, "").trim()
                if (u.startsWith("https://", ignoreCase = true)) mirrors.add(u)
            }
        }
        return ModelArtifact(
            fileName = o.optString("file_name", "").trim(),
            officialUrl = o.optString("url", "").trim(),
            mirrorUrls = mirrors,
            sha256 = o.optString("sha256", "").trim().lowercase(Locale.US),
            sizeBytes = o.optLong("size_bytes", 0L),
            isTarBz2 = isTar
        )
    }

    private fun validateArtifactStrict(a: ModelArtifact) {
        if (!a.officialUrl.startsWith("https://", ignoreCase = true)) {
            throw IOException("模型下载地址必须使用 HTTPS: ${a.fileName}")
        }
        if (!HEX_SHA256_RE.matches(a.sha256)) {
            throw IOException("安全拒绝：模型 ${a.fileName} 缺少合法 64 位 SHA-256 校验值")
        }
    }

    private fun downloadWithResumeAndVerify(
        artifact: ModelArtifact,
        destFile: File,
        orderedMirrorUrls: List<String>,
        stageLabel: String,
        isCancelled: () -> Boolean = { false },
        callRef: AtomicReference<Call?> = activeDownloadCall,
        onVerifying: () -> Unit = {},
        onProgress: (bytesDone: Long, bytesTotal: Long, speedBps: Long) -> Unit
    ) {
        val candidates = ArrayList<String>()
        for (mirrorUrl in orderedMirrorUrls) {
            val target = buildArtifactUrlForMirror(mirrorUrl, artifact.officialUrl)
            if (target.startsWith("https://", ignoreCase = true) && target !in candidates) {
                candidates.add(target)
            }
        }
        for (m in artifact.mirrorUrls) {
            if (m.startsWith("https://", ignoreCase = true) && m !in candidates) candidates.add(m)
        }
        if (artifact.officialUrl.startsWith("https://", ignoreCase = true) && artifact.officialUrl !in candidates) {
            candidates.add(artifact.officialUrl)
        }

        VoiceModelDownloadLogic.downloadFromMirrorsWithResumeAndSha256(
            client = httpClient,
            urls = candidates,
            destPartFile = destFile,
            expectedBytes = artifact.sizeBytes,
            expectedSha256 = artifact.sha256,
            stageLabel = stageLabel,
            isCancelled = isCancelled,
            callRef = callRef,
            onVerifying = onVerifying,
            onProgress = onProgress
        )
    }

    private val activeDownloadCall = AtomicReference<Call?>(null)

    fun cancelActiveDownload() {
        runCatching { activeDownloadCall.getAndSet(null)?.cancel() }
        for (c in activeRaceCalls) {
            runCatching { c.cancel() }
        }
        activeRaceCalls.clear()
    }

    private fun extractTarBz2Safely(archive: File, destRoot: File) {
        val rootCanon = destRoot.canonicalFile
        val rootPrefix = rootCanon.path + File.separator
        var totalWritten = 0L
        var entryCount = 0

        FileInputStream(archive).use { fis ->
            BufferedInputStream(fis, 64 * 1024).use { bis ->
                BZip2CompressorInputStream(bis).use { bzIn ->
                    TarArchiveInputStream(bzIn).use { tarIn ->
                        while (true) {
                            val entry = tarIn.nextEntry ?: break
                            entryCount++
                            if (entryCount > MAX_TAR_ENTRIES) {
                                throw IOException("压缩包文件数量超限")
                            }
                            if (entry.isSymbolicLink || entry.isLink) {
                                continue // Ignore symlinks/hardlinks defensively
                            }
                            val name = entry.name.replace('\\', '/').trimStart('/').removePrefix("./")
                            if (name.isEmpty() || name == ".") {
                                continue
                            }
                            if (name.contains("..")) {
                                throw IOException("非法压缩包路径: $name")
                            }
                            val outFile = File(rootCanon, name).canonicalFile
                            if (!outFile.path.startsWith(rootPrefix)) {
                                throw IOException("检测到路径穿越并已拦截: $name")
                            }
                            if (entry.isDirectory) {
                                outFile.mkdirs()
                                continue
                            }
                            outFile.parentFile?.mkdirs()
                            FileOutputStream(outFile).use { fos ->
                                val buf = ByteArray(64 * 1024)
                                while (true) {
                                    val n = tarIn.read(buf)
                                    if (n <= 0) break
                                    totalWritten += n
                                    if (totalWritten > MAX_TAR_EXTRACT_BYTES) {
                                        throw IOException("解压体积超过安全上限")
                                    }
                                    fos.write(buf, 0, n)
                                }
                            }
                        }
                    }
                }
            }
        }
    }

    private fun downloadSmallBytesHttps(url: String, maxBytes: Int): ByteArray {
        val req = Request.Builder().url(url).get().build()
        httpClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) throw IOException("HTTP ${resp.code}")
            val body = resp.body ?: throw IOException("空响应")
            val contentLen = body.contentLength()
            if (contentLen > maxBytes) throw IOException("清单响应体过大")
            val out = ByteArrayOutputStream()
            body.byteStream().use { input ->
                val buf = ByteArray(8 * 1024)
                var total = 0
                while (true) {
                    val n = input.read(buf)
                    if (n <= 0) break
                    total += n
                    if (total > maxBytes) throw IOException("清单响应体过大")
                    out.write(buf, 0, n)
                }
            }
            return out.toByteArray()
        }
    }

    private fun verifyEd25519Signature(payload: ByteArray, rawSig: ByteArray, rawPubB64: String) {
        val sigBytes = if (rawSig.size == 64) {
            rawSig
        } else {
            val txt = String(rawSig, Charsets.UTF_8).trim()
            val b64Part = if (txt.startsWith(RELEASE_SIGN_PREFIX)) {
                txt.removePrefix(RELEASE_SIGN_PREFIX).trim()
            } else {
                txt
            }
            runCatching { Base64.decode(b64Part, Base64.DEFAULT) }.getOrElse {
                throw IOException("签名格式无效")
            }
        }
        if (sigBytes.size != 64) {
            throw IOException("Ed25519 签名长度非法")
        }
        val rawPub = Base64.decode(rawPubB64, Base64.DEFAULT)
        if (rawPub.size != 32) {
            throw IOException("内置 Ed25519 公钥长度非法")
        }
        val spkiDer = ByteArray(ED25519_SPKI_PREFIX.size + rawPub.size)
        System.arraycopy(ED25519_SPKI_PREFIX, 0, spkiDer, 0, ED25519_SPKI_PREFIX.size)
        System.arraycopy(rawPub, 0, spkiDer, ED25519_SPKI_PREFIX.size, rawPub.size)
        val verified = try {
            val kf = KeyFactory.getInstance("Ed25519")
            val pubKey = kf.generatePublic(X509EncodedKeySpec(spkiDer))
            val verifier = Signature.getInstance("Ed25519")
            verifier.initVerify(pubKey)
            verifier.update(payload)
            verifier.verify(sigBytes)
        } catch (e: Exception) {
            throw IOException("当前 Android 系统不支持 Ed25519 原生验签，请使用内置已锁定 SHA-256 的官方模型目录", e)
        }
        if (!verified) {
            throw IOException("Ed25519 清单签名校验失败（拒绝加载不可信清单）")
        }
    }

    private fun computeFileSha256(file: File): String {
        val md = MessageDigest.getInstance("SHA-256")
        FileInputStream(file).use { fis ->
            val buf = ByteArray(64 * 1024)
            while (true) {
                val n = fis.read(buf)
                if (n <= 0) break
                md.update(buf, 0, n)
            }
        }
        return md.digest().joinToString("") { "%02x".format(it) }
    }

    private fun isSafePackId(id: String): Boolean {
        val s = id.trim()
        return s.isNotEmpty() && s.length <= 64 && s.all { it.isLetterOrDigit() || it == '-' || it == '_' }
    }

    // =========================================================================
    // Wave 2 Preferences: Free-Thinking EOU, Bluetooth A2DP Decoupling, Driving Mode, Hotwords Cache
    // =========================================================================

    fun isFreeThinkingMode(context: Context): Boolean =
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getBoolean(KEY_FREE_THINKING_MODE, true)

    fun setFreeThinkingMode(context: Context, enabled: Boolean) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit().putBoolean(KEY_FREE_THINKING_MODE, enabled).apply()
    }

    fun getFreeThinkingSilenceMs(context: Context): Long {
        val raw = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getLong(KEY_FREE_THINKING_SILENCE_MS, VoiceWave2Logic.FREE_THINKING_DEFAULT_MS)
        return VoiceWave2Logic.clampFreeThinkingSilenceMs(raw)
    }

    fun setFreeThinkingSilenceMs(context: Context, ms: Long) {
        val clamped = VoiceWave2Logic.clampFreeThinkingSilenceMs(ms)
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit().putLong(KEY_FREE_THINKING_SILENCE_MS, clamped).apply()
    }

    fun isBluetoothA2dpDecoupled(context: Context): Boolean =
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getBoolean(KEY_BT_A2DP_DECOUPLED, false)

    fun setBluetoothA2dpDecoupled(context: Context, enabled: Boolean) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit().putBoolean(KEY_BT_A2DP_DECOUPLED, enabled).apply()
    }

    fun isDrivingBlindMode(context: Context): Boolean =
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getBoolean(KEY_DRIVING_BLIND_MODE, false)

    fun setDrivingBlindMode(context: Context, enabled: Boolean) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit().putBoolean(KEY_DRIVING_BLIND_MODE, enabled).apply()
    }

    private fun safeHostKey(hostId: String): String {
        val clean = hostId.trim().replace(Regex("[^a-zA-Z0-9_-]"), "_").take(48)
        return clean.ifEmpty { "default" }
    }

    fun getCachedHotwordsHash(context: Context, hostId: String): String =
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_HOTWORDS_HASH_PREFIX + safeHostKey(hostId), "").orEmpty()

    fun getCachedHotwordsFile(context: Context, hostId: String): File? {
        val dir = File(context.filesDir, "voice_hotwords")
        val key = safeHostKey(hostId)
        // Purge legacy unvalidated v1 hotwords file from earlier builds to prevent native C++ aborts.
        runCatching { File(dir, "hw_${key}.txt").takeIf { it.exists() }?.delete() }
        val f = File(dir, "hw_v2_${key}.txt")
        return f.takeIf { it.isFile && it.length() > 0L }
    }

    /**
     * Atomically saves updated hotwords file when [versionHash] differs from cached hash.
     * Returns the updated [File] if changed, or null if unchanged / empty.
     */
    fun saveHotwordsIfChanged(
        context: Context,
        hostId: String,
        versionHash: String,
        items: List<VoiceWave2Logic.HotwordItem>
    ): File? {
        val prevHash = getCachedHotwordsHash(context, hostId)
        if (!VoiceWave2Logic.shouldReloadHotwords(prevHash, versionHash, items)) return null
        val content = VoiceWave2Logic.formatSherpaHotwordsFile(items)
        if (content.isBlank()) return null
        val dir = File(context.filesDir, "voice_hotwords")
        if (!dir.exists()) dir.mkdirs()
        val key = safeHostKey(hostId)
        runCatching { File(dir, "hw_${key}.txt").takeIf { it.exists() }?.delete() }
        val tmp = File(dir, "hw_v2_${key}.tmp")
        val dst = File(dir, "hw_v2_${key}.txt")
        return runCatching {
            tmp.writeText(content, Charsets.UTF_8)
            if (!tmp.renameTo(dst)) {
                dst.writeText(content, Charsets.UTF_8)
                tmp.delete()
            }
            context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .edit().putString(KEY_HOTWORDS_HASH_PREFIX + key, versionHash.trim()).apply()
            dst
        }.getOrNull()
    }

    /**
     * Deletes cached per-host hotwords files (`hw_v2_<key>.txt`, `.tmp`, legacy `hw_<key>.txt`)
     * and clears the stored hotwords hash preference for [hostId].
     */
    fun clearHostHotwords(context: Context, hostId: String) {
        if (hostId.isBlank()) return
        val appCtx = context.applicationContext
        val key = safeHostKey(hostId)
        val dir = File(appCtx.filesDir, "voice_hotwords")
        runCatching { File(dir, "hw_v2_${key}.txt").takeIf { it.exists() }?.delete() }
        runCatching { File(dir, "hw_v2_${key}.tmp").takeIf { it.exists() }?.delete() }
        runCatching { File(dir, "hw_${key}.txt").takeIf { it.exists() }?.delete() }
        runCatching {
            appCtx.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .edit()
                .remove(KEY_HOTWORDS_HASH_PREFIX + key)
                .apply()
        }
    }
}
