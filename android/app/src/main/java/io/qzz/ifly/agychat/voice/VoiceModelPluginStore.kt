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
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.launch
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
    private const val KEY_DEFAULT_MODE = "default_mode"
    private const val KEY_CUSTOM_MANIFEST_URL = "custom_manifest_url"
    private const val KEY_ASSISTANT_NAME = "assistant_name"
    private const val KEY_TTS_VOICE = "tts_voice"

    const val DEFAULT_ASSISTANT_NAME = "9527"
    const val DEFAULT_TTS_VOICE = "zh-CN-XiaoxiaoNeural"
    const val DEFAULT_MIRROR_PREFIX = "https://gh-proxy.org/"
    private const val MAX_CUSTOM_MIRRORS = 10

    data class MirrorSourceOption(
        val name: String,
        val shortName: String,
        val url: String,
        val subtitle: String,
        val isCustom: Boolean = false
    )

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
        val bytesTotal: Long
    )

    data class BackgroundInstallState(
        val active: Boolean = false,
        val packId: String = "",
        val packName: String = "",
        val stage: String = "",
        val bytesDone: Long = 0L,
        val bytesTotal: Long = 0L,
        val completedPackId: String = "",
        val errorMessage: String = ""
    )

    private val bgScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var bgInstallJob: Job? = null
    private val installRunSeq = AtomicLong(0L)
    private val _installState = MutableStateFlow(BackgroundInstallState())
    val installState: StateFlow<BackgroundInstallState> = _installState

    fun startBackgroundInstall(context: Context, pack: VoiceModelPack) {
        val appCtx = context.applicationContext
        val runId = installRunSeq.incrementAndGet()
        bgInstallJob?.cancel()
        cancelActiveDownload()
        _installState.value = BackgroundInstallState(
            active = true,
            packId = pack.id,
            packName = pack.displayName,
            stage = "准备下载 ${pack.displayName}..."
        )
        bgInstallJob = bgScope.launch {
            try {
                installPack(appCtx, pack) { p ->
                    if (installRunSeq.get() == runId) {
                        _installState.value = BackgroundInstallState(
                            active = true,
                            packId = pack.id,
                            packName = pack.displayName,
                            stage = p.stage,
                            bytesDone = p.bytesDone,
                            bytesTotal = p.bytesTotal
                        )
                    }
                }
                if (installRunSeq.get() == runId) {
                    _installState.value = BackgroundInstallState(
                        active = false,
                        packId = pack.id,
                        packName = pack.displayName,
                        completedPackId = pack.id
                    )
                }
            } catch (ce: kotlinx.coroutines.CancellationException) {
                if (installRunSeq.get() == runId) {
                    _installState.value = BackgroundInstallState(active = false)
                }
                throw ce
            } catch (t: Throwable) {
                if (installRunSeq.get() == runId) {
                    _installState.value = BackgroundInstallState(
                        active = false,
                        packId = pack.id,
                        packName = pack.displayName,
                        errorMessage = t.message ?: "下载失败，请检查网络或切换镜像源"
                    )
                }
            }
        }
    }

    fun cancelBackgroundInstall() {
        installRunSeq.incrementAndGet()
        bgInstallJob?.cancel()
        bgInstallJob = null
        cancelActiveDownload()
        _installState.value = BackgroundInstallState(active = false)
    }

    fun clearInstallFeedback() {
        val cur = _installState.value
        if (!cur.active && (cur.completedPackId.isNotEmpty() || cur.errorMessage.isNotEmpty())) {
            _installState.value = BackgroundInstallState(active = false)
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
            subtitle = "480ms 真流式 Zipformer int8 + Silero VAD，中英混排编程术语更准，自动加标点",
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
            subtitle = "真流式多域中文 Zipformer int8 + Silero VAD，仅 ~60 MB，下载快占用低",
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

    private fun prefs(context: Context) =
        context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    fun pluginsRootDir(context: Context): File =
        File(context.applicationContext.filesDir, "voice_plugins")

    fun isPrivacyAccepted(context: Context): Boolean =
        prefs(context).getBoolean(KEY_PRIVACY_ACCEPTED, false)

    fun setPrivacyAccepted(context: Context, accepted: Boolean) {
        prefs(context).edit().putBoolean(KEY_PRIVACY_ACCEPTED, accepted).apply()
    }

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
        }
        if (norm !in builtinUrls) {
            list.remove(norm)
            list.add(0, norm)
        }
        saveCustomMirrors(context, list)
        prefs(context).edit().putString(KEY_MIRROR_PREFIX, norm).apply()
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

    fun getMirrorDisplayLabel(context: Context): String {
        val cur = getMirrorPrefix(context)
        val matched = allMirrorOptions(context).firstOrNull { it.url == cur }
        if (matched != null) return matched.shortName
        if (cur.isEmpty()) return "直连 GitHub"
        return cur.toHttpUrlOrNull()?.host?.take(24)
            ?: cur.removePrefix("https://").removePrefix("http://").trimEnd('/').take(24)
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

    fun getEouSilenceMs(context: Context): Long =
        prefs(context).getLong(KEY_EOU_SILENCE_MS, 1300L).coerceIn(800L, 4500L)

    fun setEouSilenceMs(context: Context, ms: Long) {
        prefs(context).edit().putLong(KEY_EOU_SILENCE_MS, ms.coerceIn(800L, 4500L)).apply()
    }

    fun getDefaultMode(context: Context): String =
        prefs(context).getString(KEY_DEFAULT_MODE, "brainstorm") ?: "brainstorm"

    fun setDefaultMode(context: Context, mode: String) {
        val norm = if (mode == "handsfree") "handsfree" else "brainstorm"
        prefs(context).edit().putString(KEY_DEFAULT_MODE, norm).apply()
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
        val active = getActivePackId(context)
        if (active.isNotBlank() && resolveInstalledFiles(context, active) != null) return true
        return BUILTIN_PACKS.any { resolveInstalledFiles(context, it.id) != null }
    }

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
        val bpeVocab = allFiles.firstOrNull { it.name.equals("bpe.model", ignoreCase = true) }
        val meta = runCatching { JSONObject(marker.readText()) }.getOrNull()
        val modelingUnit = meta?.optString("modeling_unit", "").orEmpty()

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
            tmpDir.mkdirs()
            val mirrorPrefix = getMirrorPrefix(context)

            // 1. Download + SHA-256 verify Silero VAD
            val vadCacheFile = File(cacheDir, "${pack.id}_vad.onnx.part")
            downloadWithResumeAndVerify(
                artifact = pack.vadArtifact,
                destFile = vadCacheFile,
                mirrorPrefix = mirrorPrefix,
                stageLabel = "下载 Silero VAD (0.6 MB)"
            ) { done, total -> onProgress(DownloadProgress("下载 Silero VAD", done, total)) }
            vadCacheFile.copyTo(File(tmpDir, "silero_vad.onnx"), overwrite = true)

            // 2. Download + SHA-256 verify streaming ASR tar.bz2
            val asrCacheFile = File(cacheDir, "${pack.id}_asr.tar.bz2.part")
            downloadWithResumeAndVerify(
                artifact = pack.asrArtifact,
                destFile = asrCacheFile,
                mirrorPrefix = mirrorPrefix,
                stageLabel = "下载语音模型 (${pack.totalSizeMB} MB)"
            ) { done, total -> onProgress(DownloadProgress("下载语音模型 (${pack.totalSizeMB} MB)", done, total)) }

            // 3. Extract safely with TarSlip canonical containment check
            onProgress(DownloadProgress("校验并解压模型文件...", 0L, 0L))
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
                throw IOException("原子切换模型目录失败")
            }
            runCatching { backupDir.deleteRecursively() }
            runCatching { vadCacheFile.delete() }
            runCatching { asrCacheFile.delete() }

            setActivePackId(context, pack.id)
            return resolveInstalledFiles(context, pack.id)
                ?: throw IOException("模型解压后缺少必要文件（encoder/decoder/joiner/tokens）")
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
        mirrorPrefix: String,
        stageLabel: String,
        onProgress: (Long, Long) -> Unit
    ) {
        // Fast path: already cached and SHA-256 matches
        if (destFile.isFile && destFile.length() > 0L) {
            if (computeFileSha256(destFile).equals(artifact.sha256, ignoreCase = true)) {
                onProgress(destFile.length(), destFile.length())
                return
            }
        }

        val candidates = ArrayList<String>()
        if (mirrorPrefix.startsWith("https://", ignoreCase = true)) {
            val normPrefix = if (mirrorPrefix.endsWith("/")) mirrorPrefix else "$mirrorPrefix/"
            candidates.add(normPrefix + artifact.officialUrl)
            for (m in artifact.mirrorUrls) {
                if (m !in candidates) candidates.add(m)
            }
            if (artifact.officialUrl !in candidates) candidates.add(artifact.officialUrl)
        } else {
            // User explicitly selected direct GitHub download: try official URL first, then mirrors as fallback.
            candidates.add(artifact.officialUrl)
            for (m in artifact.mirrorUrls) {
                if (m !in candidates) candidates.add(m)
            }
        }

        var lastErr: Exception? = null
        for (url in candidates) {
            if (!url.startsWith("https://", ignoreCase = true)) continue
            try {
                downloadSingleUrlWithResume(url, destFile, artifact.sizeBytes, onProgress)
                val actualSha = computeFileSha256(destFile)
                if (!actualSha.equals(artifact.sha256, ignoreCase = true)) {
                    destFile.delete()
                    throw IOException("$stageLabel SHA-256 校验失败（已自动删除损坏文件）")
                }
                return
            } catch (e: Exception) {
                lastErr = e
            }
        }
        throw IOException("下载失败（$stageLabel）: ${lastErr?.message ?: "请检查网络或切换镜像源"}", lastErr)
    }

    private val activeDownloadCall = AtomicReference<Call?>(null)

    fun cancelActiveDownload() {
        runCatching { activeDownloadCall.getAndSet(null)?.cancel() }
    }

    private fun downloadSingleUrlWithResume(
        url: String,
        destFile: File,
        expectedBytes: Long,
        onProgress: (Long, Long) -> Unit
    ) {
        val existingLen = if (destFile.isFile) destFile.length() else 0L
        val reqBuilder = Request.Builder().url(url).get()
        if (existingLen > 0L && (expectedBytes <= 0L || existingLen < expectedBytes)) {
            reqBuilder.header("Range", "bytes=$existingLen-")
        }
        val call = httpClient.newCall(reqBuilder.build())
        activeDownloadCall.set(call)
        try {
            call.execute().use { resp ->
                if (!resp.isSuccessful) {
                    if (resp.code == 416) {
                        destFile.delete()
                    }
                    throw IOException("HTTP ${resp.code}")
                }
                val body = resp.body ?: throw IOException("空响应体")
                val append = resp.code == 206 && existingLen > 0L
                var downloaded = if (append) existingLen else 0L
                val contentLen = body.contentLength()
                val total = when {
                    append && contentLen > 0L -> existingLen + contentLen
                    contentLen > 0L -> contentLen
                    expectedBytes > 0L -> expectedBytes
                    else -> 0L
                }
                FileOutputStream(destFile, append).use { fos ->
                    body.byteStream().use { input ->
                        val buf = ByteArray(64 * 1024)
                        var lastEmit = 0L
                        while (true) {
                            if (Thread.currentThread().isInterrupted || call.isCanceled()) {
                                throw IOException("下载已取消")
                            }
                            val n = input.read(buf)
                            if (n <= 0) break
                            fos.write(buf, 0, n)
                            downloaded += n
                            val now = System.currentTimeMillis()
                            if (now - lastEmit >= 120L) {
                                lastEmit = now
                                onProgress(downloaded, total)
                            }
                        }
                        onProgress(downloaded, total)
                    }
                }
            }
        } finally {
            activeDownloadCall.compareAndSet(call, null)
        }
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
}
