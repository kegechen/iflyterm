package io.qzz.ifly.agychat.data

import io.qzz.ifly.agychat.BuildConfig
import io.qzz.ifly.agychat.HostSwitchingException
import io.qzz.ifly.agychat.HostTag
import io.qzz.ifly.agychat.cache.CacheSensitivityGuard
import kotlinx.coroutines.suspendCancellableCoroutine
import okhttp3.Call
import okhttp3.Callback
import okhttp3.Interceptor
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.MultipartBody
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import org.json.JSONArray
import org.json.JSONObject
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.net.URLDecoder
import java.net.URLEncoder
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException

data class DownloadedFileInfo(
    val fileName: String,
    val mimeType: String,
    val totalBytes: Long
)

data class ConditionalFileResponseMeta(
    val etag: String,
    val mtimeMs: Long,
    val noCache: Boolean,
    val thumbPx: Int,
    val contentType: String,
    val contentLength: Long,
)

sealed class ConditionalFileResult {
    data class NotModified(
        val etag: String = "",
        val mtimeMs: Long = -1L
    ) : ConditionalFileResult()

    data class Ok(
        val etag: String,
        val mtimeMs: Long,
        val noCache: Boolean,
        val thumbPx: Int,
        val contentType: String,
        val contentLength: Long,
        val writtenBytes: Long,
        val truncated: Boolean
    ) : ConditionalFileResult()

    data class GoneOrForbidden(
        val httpCode: Int,
        val message: String = ""
    ) : ConditionalFileResult()

    data class Error(
        val httpCode: Int,
        val message: String
    ) : ConditionalFileResult()
}

data class UploadedImageResult(
    val path: String,
    val name: String,
    val size: Long,
    val mime: String
)

data class VoiceConciergeStatus(
    val enabled: Boolean,
    val apiBaseHost: String,
    val model: String,
    val apiFormat: String = "openai",
    val provider: String = "",
    val noKey: Boolean,
    val activeSessions: Int,
    val routeMode: String = "",
    val routeSource: String = "",
    val perfTraceEnabled: Boolean? = null,
    val hasKey: Boolean = false,
    val apiBaseDisplay: String = "",
    val gatewayReachable: Boolean = true,
    val hint: String = "",
    val sttEnabled: Boolean = false,
    val sttProvider: String = "",
    val polishEnabled: Boolean = false,
    val personalRulesCount: Int? = null,
    val personalRulesEnabledCount: Int? = null,
    val behaviorOverrides: VoiceBehaviorOverrides? = null
)

data class VoiceSystemRule(
    val id: String,
    val title: String,
    val description: String,
    val locked: Boolean = true
)

data class VoicePersonalRule(
    val id: String,
    val content: String,
    val enabled: Boolean = true,
    val source: String = "manual", // "manual" | "voice_confirmed"
    val category: String = "",
    val createdAt: String = "",
    val updatedAt: String = "",
    val createdAtMs: Long = 0L,
    val updatedAtMs: Long = 0L
)

data class VoiceBehaviorOverrides(
    val proactivePushIdleSec: Int = 30,
    val proactivePushIdleSecDefault: Int = 30,
    val proactivePushIdleSecMin: Int = 0,
    val proactivePushIdleSecMax: Int = 300,
    val proactivePushEnabled: Boolean = true,
    val proactivePushEnabledDefault: Boolean = true
)

data class VoiceRulesListResponse(
    val revision: Long = 0L,
    val maxRules: Int = 20,
    val maxRuleChars: Int = 120,
    val systemRules: List<VoiceSystemRule> = emptyList(),
    val personalRules: List<VoicePersonalRule> = emptyList(),
    val behaviorOverrides: VoiceBehaviorOverrides = VoiceBehaviorOverrides()
)

data class VoicePendingRuleChange(
    val proposalId: String,
    val voiceSessionId: String = "",
    val op: String, // "add" | "update" | "delete" | "toggle" | "set_behavior"
    val ruleId: String = "",
    val beforeContent: String = "",
    val afterContent: String = "",
    val beforeEnabled: Boolean? = null,
    val afterEnabled: Boolean? = null,
    val category: String = "",
    val behaviorKey: String = "",
    val beforeValue: String = "",
    val afterValue: String = "",
    val summary: String = "",
    val actionHash: String = "",
    val expiresAtMs: Long = 0L
)

data class VoiceRuleChangeResolvedEvent(
    val proposalId: String,
    val status: String, // "committed" | "cancelled" | "expired" | "rejected"
    val code: String = "",
    val rule: VoicePersonalRule? = null,
    val deletedId: String = "",
    val behaviorOverrides: VoiceBehaviorOverrides? = null
)

data class VoiceRulesUpdatedEvent(
    val revision: Long = 0L,
    val personalRulesCount: Int = 0,
    val personalRulesEnabledCount: Int = 0,
    val behaviorOverrides: VoiceBehaviorOverrides? = null
)

data class VoiceRuleConfirmResult(
    val revision: Long = 0L,
    val rule: VoicePersonalRule? = null,
    val deletedId: String = "",
    val behaviorOverrides: VoiceBehaviorOverrides? = null,
    val personalRulesCount: Int = 0,
    val personalRulesEnabledCount: Int = 0
)

sealed class VoiceRuleApiResult<out T> {
    data class Success<T>(val data: T) : VoiceRuleApiResult<T>()
    data class ConflictSystemRule(
        val error: String,
        val conflictingSystemRuleId: String
    ) : VoiceRuleApiResult<Nothing>()

    data class NotSupported404(
        val message: String
    ) : VoiceRuleApiResult<Nothing>()

    data class Error(
        val httpCode: Int,
        val errorCode: String,
        val message: String
    ) : VoiceRuleApiResult<Nothing>()
}

/**
 * Pure-JVM JSON parsers for `/api/voice/rules*`, `/api/voice/status`, `/api/voice/session/start`,
 * and voice rule SSE payloads. Uses [AgyJsonParser.parseJsonObjectMapOrNull] with zero `org.json`
 * runtime dependency so JVM unit tests verify the exact production parser.
 */
object VoiceRuleJsonParser {

    fun parseVoiceStatusJson(raw: String): VoiceConciergeStatus {
        val map = AgyJsonParser.parseJsonObjectMapOrNull(raw)
            ?: throw IOException("invalid voice status json")
        return VoiceConciergeStatus(
            enabled = map.boolField("enabled", false),
            apiBaseHost = map.strField("api_base_host"),
            model = map.strField("model"),
            apiFormat = map.strField("api_format").ifEmpty { "openai" },
            provider = map.strField("provider"),
            noKey = map.boolField("no_key", false),
            activeSessions = map.intField("active_voice_sessions", 0),
            routeMode = map.strField("route_mode"),
            routeSource = map.strField("route_source"),
            perfTraceEnabled = map.nullableBoolField("perf_trace_enabled"),
            hasKey = map.boolField("has_key", false),
            apiBaseDisplay = map.strField("api_base_display"),
            gatewayReachable = map.boolField("gateway_reachable", true),
            hint = map.strField("hint"),
            sttEnabled = map.boolField("stt_enabled", false),
            sttProvider = map.strField("stt_provider"),
            polishEnabled = map.boolField("polish_enabled", false),
            personalRulesCount = map.nullableIntField("personal_rules_count"),
            personalRulesEnabledCount = map.nullableIntField("personal_rules_enabled_count"),
            behaviorOverrides = parseBehaviorOverridesMap(map.objField("behavior_overrides"))
        )
    }

    fun parseBehaviorOverridesJson(raw: String): VoiceBehaviorOverrides? {
        val map = AgyJsonParser.parseJsonObjectMapOrNull(raw) ?: return null
        val target = map.objField("behavior_overrides") ?: map
        return parseBehaviorOverridesMap(target)
    }

    fun parseNestedBehaviorOverridesJson(raw: String): VoiceBehaviorOverrides? {
        val map = AgyJsonParser.parseJsonObjectMapOrNull(raw) ?: return null
        return parseBehaviorOverridesMap(map.objField("behavior_overrides"))
    }

    fun parseBehaviorOverridesFromOrgJson(root: JSONObject?): VoiceBehaviorOverrides? {
        val bo = root?.optJSONObject("behavior_overrides") ?: return null
        return parseBehaviorOverridesJson(bo.toString())
    }

    fun parseRulesListResponseJson(raw: String): VoiceRulesListResponse? {
        val map = AgyJsonParser.parseJsonObjectMapOrNull(raw) ?: return null
        val systemRules = map.listField("system_rules").mapNotNull { entry ->
            @Suppress("UNCHECKED_CAST")
            parseSystemRuleMap(entry as? Map<String, Any?>)
        }
        val personalRules = map.listField("personal_rules").mapNotNull { entry ->
            @Suppress("UNCHECKED_CAST")
            parsePersonalRuleMap(entry as? Map<String, Any?>)
        }
        return VoiceRulesListResponse(
            revision = map.longField("revision", 0L).coerceAtLeast(0L),
            maxRules = map.intField("max_rules", 20).coerceAtLeast(1),
            maxRuleChars = map.intField("max_rule_chars", 120).coerceAtLeast(1),
            systemRules = systemRules,
            personalRules = personalRules,
            behaviorOverrides = parseBehaviorOverridesMap(map.objField("behavior_overrides"))
                ?: VoiceBehaviorOverrides()
        )
    }

    fun parseRuleMutationRuleJson(raw: String): VoicePersonalRule? {
        val map = AgyJsonParser.parseJsonObjectMapOrNull(raw) ?: return null
        val ruleMap = map.objField("rule") ?: map
        return parsePersonalRuleMap(ruleMap)
    }

    fun parseRuleConfirmResultJson(raw: String): VoiceRuleConfirmResult? {
        val map = AgyJsonParser.parseJsonObjectMapOrNull(raw) ?: return null
        return VoiceRuleConfirmResult(
            revision = map.longField("revision", 0L).coerceAtLeast(0L),
            rule = parsePersonalRuleMap(map.objField("rule")),
            deletedId = map.strField("deleted_id").trim(),
            behaviorOverrides = parseBehaviorOverridesMap(map.objField("behavior_overrides")),
            personalRulesCount = map.intField("personal_rules_count", 0).coerceAtLeast(0),
            personalRulesEnabledCount = map.intField("personal_rules_enabled_count", 0).coerceAtLeast(0)
        )
    }

    fun parsePendingRuleChangeJson(
        raw: String,
        fallbackSessionId: String = ""
    ): VoicePendingRuleChange? {
        val map = AgyJsonParser.parseJsonObjectMapOrNull(raw) ?: return null
        val target = map.objField("pending_rule_change") ?: map
        return parsePendingRuleChangeMap(target, fallbackSessionId)
    }

    fun parseNestedPendingRuleChangeJson(
        raw: String,
        fallbackSessionId: String = ""
    ): VoicePendingRuleChange? {
        val map = AgyJsonParser.parseJsonObjectMapOrNull(raw) ?: return null
        val nested = map.objField("pending_rule_change") ?: return null
        return parsePendingRuleChangeMap(nested, fallbackSessionId)
    }

    fun parseRuleChangeResolvedJson(raw: String): VoiceRuleChangeResolvedEvent? {
        val map = AgyJsonParser.parseJsonObjectMapOrNull(raw) ?: return null
        val proposalId = map.strField("proposal_id").trim()
        val status = map.strField("status").trim().lowercase(java.util.Locale.US)
        if (proposalId.isEmpty() && status.isEmpty()) return null
        return VoiceRuleChangeResolvedEvent(
            proposalId = proposalId,
            status = status,
            code = map.strField("code").trim(),
            rule = parsePersonalRuleMap(map.objField("rule")),
            deletedId = map.strField("deleted_id").trim(),
            behaviorOverrides = parseBehaviorOverridesMap(map.objField("behavior_overrides"))
        )
    }

    fun parseRulesUpdatedJson(raw: String): VoiceRulesUpdatedEvent? {
        val map = AgyJsonParser.parseJsonObjectMapOrNull(raw) ?: return null
        return VoiceRulesUpdatedEvent(
            revision = map.longField("revision", 0L).coerceAtLeast(0L),
            personalRulesCount = map.intField("personal_rules_count", 0).coerceAtLeast(0),
            personalRulesEnabledCount = map.intField("personal_rules_enabled_count", 0).coerceAtLeast(0),
            behaviorOverrides = parseBehaviorOverridesMap(map.objField("behavior_overrides"))
        )
    }

    fun parseRuleApiError(httpCode: Int, rawBody: String): VoiceRuleApiResult<Nothing> {
        val map = AgyJsonParser.parseJsonObjectMapOrNull(rawBody)
        val code = map?.strField("code")?.trim().orEmpty()
        val message = map?.strField("error")?.trim()
            ?.ifEmpty { map.strField("message").trim() }
            .orEmpty()
        val conflictingId = map?.strField("conflicting_system_rule_id")?.trim().orEmpty()

        if (httpCode == 422 && code == "conflicts_system_rule") {
            return VoiceRuleApiResult.ConflictSystemRule(
                error = message.ifEmpty { "该规则与系统安全底线冲突，无法保存" },
                conflictingSystemRuleId = conflictingId
            )
        }
        if ((httpCode == 404 || httpCode == 501) && code.isEmpty()) {
            return VoiceRuleApiResult.NotSupported404(
                message = message.ifEmpty { "当前电脑端版本暂不支持个性化规则，请升级电脑端 iFlyTerm" }
            )
        }
        return VoiceRuleApiResult.Error(
            httpCode = httpCode,
            errorCode = code,
            message = message.ifEmpty {
                rawBody.trim().take(160).ifEmpty { "HTTP $httpCode" }
            }
        )
    }

    private fun parseSystemRuleMap(map: Map<String, Any?>?): VoiceSystemRule? {
        if (map == null) return null
        val id = map.strField("id").trim()
        val title = map.strField("title").trim()
        if (id.isEmpty() || title.isEmpty()) return null
        return VoiceSystemRule(
            id = id,
            title = title,
            description = map.strField("description").trim(),
            locked = map.boolField("locked", true)
        )
    }

    private fun parsePersonalRuleMap(map: Map<String, Any?>?): VoicePersonalRule? {
        if (map == null) return null
        val id = map.strField("id").trim()
        val content = map.strField("content").trim()
        if (id.isEmpty() || content.isEmpty()) return null
        val src = map.strField("source").trim().ifEmpty { "manual" }
        return VoicePersonalRule(
            id = id,
            content = content,
            enabled = map.boolField("enabled", true),
            source = src,
            category = map.strField("category").trim(),
            createdAt = map.strField("created_at").trim(),
            updatedAt = map.strField("updated_at").trim(),
            createdAtMs = map.longField("created_at_ms", 0L).coerceAtLeast(0L),
            updatedAtMs = map.longField("updated_at_ms", 0L).coerceAtLeast(0L)
        )
    }

    private fun parseBehaviorOverridesMap(map: Map<String, Any?>?): VoiceBehaviorOverrides? {
        if (map == null) return null
        val hasKnownKey = map.containsKey("proactive_push_idle_sec") ||
            map.containsKey("proactive_push_enabled") ||
            map.containsKey("proactive_push_idle_sec_default")
        if (!hasKnownKey) return null
        val minSec = map.intField("proactive_push_idle_sec_min", 0).coerceAtLeast(0)
        val maxSec = map.intField("proactive_push_idle_sec_max", 300).coerceAtLeast(minSec)
        val defaultSec = map.intField("proactive_push_idle_sec_default", 30).coerceIn(minSec, maxSec)
        val idleSec = map.intField("proactive_push_idle_sec", defaultSec).coerceIn(minSec, maxSec)
        val defaultEnabled = map.boolField("proactive_push_enabled_default", true)
        val enabled = map.boolField("proactive_push_enabled", defaultEnabled)
        return VoiceBehaviorOverrides(
            proactivePushIdleSec = idleSec,
            proactivePushIdleSecDefault = defaultSec,
            proactivePushIdleSecMin = minSec,
            proactivePushIdleSecMax = maxSec,
            proactivePushEnabled = enabled,
            proactivePushEnabledDefault = defaultEnabled
        )
    }

    private fun parsePendingRuleChangeMap(
        map: Map<String, Any?>,
        fallbackSessionId: String
    ): VoicePendingRuleChange? {
        val proposalId = map.strField("proposal_id").trim()
        val op = map.strField("op").trim().lowercase(java.util.Locale.US)
        if (proposalId.isEmpty() || op.isEmpty()) return null
        return VoicePendingRuleChange(
            proposalId = proposalId,
            voiceSessionId = map.strField("voice_session_id").trim().ifEmpty { fallbackSessionId },
            op = op,
            ruleId = map.strField("rule_id").trim(),
            beforeContent = map.strField("before_content").trim(),
            afterContent = map.strField("after_content").trim(),
            beforeEnabled = map.nullableBoolField("before_enabled"),
            afterEnabled = map.nullableBoolField("after_enabled"),
            category = map.strField("category").trim(),
            behaviorKey = map.strField("behavior_key").trim(),
            beforeValue = map.strField("before_value").trim(),
            afterValue = map.strField("after_value").trim(),
            summary = map.strField("summary").trim(),
            actionHash = map.strField("action_hash").trim(),
            expiresAtMs = map.longField("expires_at_ms", 0L).coerceAtLeast(0L)
        )
    }

    @Suppress("UNCHECKED_CAST")
    private fun Map<String, Any?>.objField(key: String): Map<String, Any?>? {
        return this[key] as? Map<String, Any?>
    }

    private fun Map<String, Any?>.listField(key: String): List<*> {
        return this[key] as? List<*> ?: emptyList<Any?>()
    }

    private fun Map<String, Any?>.strField(key: String): String {
        return this[key] as? String ?: ""
    }

    private fun Map<String, Any?>.boolField(key: String, default: Boolean): Boolean {
        return nullableBoolField(key) ?: default
    }

    private fun Map<String, Any?>.nullableBoolField(key: String): Boolean? {
        if (!containsKey(key)) return null
        return when (val v = this[key]) {
            is Boolean -> v
            is String -> when (v.trim().lowercase(java.util.Locale.US)) {
                "true" -> true
                "false" -> false
                else -> null
            }
            else -> null
        }
    }

    private fun Map<String, Any?>.intField(key: String, default: Int): Int {
        return nullableIntField(key) ?: default
    }

    private fun Map<String, Any?>.nullableIntField(key: String): Int? {
        if (!containsKey(key)) return null
        return when (val v = this[key]) {
            is Int -> v
            is Long -> v.toInt()
            is Number -> v.toInt()
            is String -> v.trim().toIntOrNull()
            else -> null
        }
    }

    private fun Map<String, Any?>.longField(key: String, default: Long): Long {
        if (!containsKey(key)) return default
        return when (val v = this[key]) {
            is Long -> v
            is Int -> v.toLong()
            is Number -> v.toLong()
            is String -> v.trim().toLongOrNull() ?: default
            else -> default
        }
    }
}

data class VoiceAgentProfileInfo(
    val source: String,
    val label: String,
    val apiFormat: String,
    val model: String,
    val provider: String,
    val hostLabel: String,
    val available: Boolean,
    val reason: String
)

data class VoicePendingDispatch(
    val dispatchId: String,
    val voiceSessionId: String,
    val targetWtPid: Long,
    val targetShortCode: String,
    val targetConvId: String,
    val targetTitle: String,
    val targetCwd: String,
    val targetState: String,
    val targetStateReason: String,
    val prompt: String,
    val summary: String,
    val expectedHash: String,
    val expiresAtMs: Long
)

data class VoiceConfirmResult(
    val ok: Boolean,
    val deliveryMode: String,
    val targetWtPid: Long,
    val targetState: String
)

data class VoiceMainReplyEvent(
    val messageKey: String,
    val traceId: String = "",
    val wtPid: Long,
    val conversationId: String,
    val runState: String,
    val stateReason: String,
    val fromVoiceDispatch: Boolean,
    val hasDecision: Boolean,
    val hasMoreDetails: Boolean,
    val spokenSummary: String,
    val source: String = ""
)

data class VoiceAuthOption(
    val key: String,
    val label: String,
    val style: String = ""
)

data class VoicePendingAuthSummary(
    val promptId: String,
    val kind: String,
    val title: String,
    val voiceApprovable: Boolean,
    val options: List<VoiceAuthOption> = emptyList()
)

data class VoicePendingQuestionSummary(
    val questionHash: String,
    val count: Int = 1,
    val firstQuestion: String = "",
    val isMultiSelect: Boolean = false,
    val options: List<String> = emptyList()
)

data class VoiceFocusStateEvent(
    val wtPid: Long,
    val conversationId: String = "",
    val effectiveRunState: String = "idle",
    val mainRunState: String = "idle",
    val busyKind: String = "idle",
    val stateReason: String = "",
    val runningSubagents: Int = 0,
    val runningBgTasks: Int = 0,
    val waitingTimers: Int = 0,
    val hasPendingAuthPrompt: Boolean = false,
    val pendingQueueCount: Int = 0,
    val hasDraft: Boolean = false,
    val summaryCn: String = "",
    val pendingAuthSummary: VoicePendingAuthSummary? = null,
    val pendingQuestionSummary: VoicePendingQuestionSummary? = null
)

data class VoiceDraftUpdatedEvent(
    val wtPid: Long,
    val conversationId: String = "",
    val hasDraft: Boolean = true,
    val draftChars: Int = 0,
    val mode: String = "",
    val undoAvailable: Boolean = false
)

sealed class VoicePolishFetchResult {
    data class Ok(
        val polishedText: String,
        val style: String,
        val correctedTerms: List<String>,
        val latencyMs: Long,
        val model: String
    ) : VoicePolishFetchResult()

    data class Err(
        val httpCode: Int,
        val code: String,
        val message: String,
        val retryAfterSec: Int = 0
    ) : VoicePolishFetchResult()
}

sealed class VoiceSttFetchResult {
    data class Ok(
        val text: String,
        val language: String,
        val latencyMs: Long
    ) : VoiceSttFetchResult()

    data class Err(
        val httpCode: Int,
        val code: String,
        val message: String
    ) : VoiceSttFetchResult()
}

data class VoiceHotwordsPayload(
    val versionHash: String,
    val ttlSec: Int,
    val items: List<io.qzz.ifly.agychat.voice.VoiceWave2Logic.HotwordItem>
)

sealed class DraftUndoFetchResult {
    data class Ok(
        val conversationId: String,
        val boundPid: Long,
        val draftText: String,
        val draftChars: Int,
        val draftUpdatedAt: Long
    ) : DraftUndoFetchResult()

    data object NoUndoSnapshot : DraftUndoFetchResult()
    data class Err(val message: String) : DraftUndoFetchResult()
}

interface VoicePushEventListener {
    fun onReady() {}
    fun onReadyBehaviorOverrides(overrides: VoiceBehaviorOverrides) {}
    fun onMainReply(event: VoiceMainReplyEvent) {}
    fun onFocusState(event: VoiceFocusStateEvent) {}
    fun onDraftUpdated(event: VoiceDraftUpdatedEvent) {}
    fun onPendingRuleChange(change: VoicePendingRuleChange) {}
    fun onRuleChangeResolved(event: VoiceRuleChangeResolvedEvent) {}
    fun onVoiceRulesUpdated(event: VoiceRulesUpdatedEvent) {}
    fun onError(message: String, httpCode: Int = 0, errorCode: String = "") {}
}

interface VoiceChatStreamListener {
    fun onFirstResponseByte() {}
    fun onMeta(voiceSessionId: String, turnId: String, replayed: Boolean) {}
    fun onEngineInfo(engineMode: String, model: String, routeSource: String) {}
    fun onToolStatus(tool: String, message: String) {}
    fun onDelta(text: String) {}
    fun onPendingDispatch(draft: VoicePendingDispatch) {}
    fun onAutoDispatched(deliveryMode: String, summary: String, reason: String = "") {}
    fun onPendingRuleChange(change: VoicePendingRuleChange) {}
    fun onRuleChangeResolved(event: VoiceRuleChangeResolvedEvent) {}
    fun onUiAction(action: io.qzz.ifly.agychat.voice.VoiceUiAction) {}
    fun onHangup(reason: String, farewell: String) {}
    fun onDone(fullText: String, deferredToPush: Boolean = false) {}
    fun onError(message: String, errorCode: String = "") {}
}

data class BtwTurnMessage(
    val role: String, // "user" | "assistant"
    val content: String
)

data class BtwMetaEvent(
    val mode: String = "", // "native" | "sidecar"
    val engine: String = "",
    val btwConvId: String = "",
    val fallbackReason: String = ""
)

data class BtwDoneEvent(
    val mode: String = "",
    val engine: String = "",
    val btwConvId: String = "",
    val answer: String = "",
    val fallbackReason: String = "",
    val elapsedMs: Long = 0L
)

interface BtwStreamListener {
    fun onMeta(meta: BtwMetaEvent) {}
    fun onDelta(text: String) {}
    fun onDone(done: BtwDoneEvent) {}
    fun onError(message: String, code: String = "", httpStatus: Int = 0) {}
}

class AgyApiClient(
    private val baseUrlProvider: () -> String,
    private val hostTagProvider: () -> HostTag,
    localAuthInterceptor: Interceptor? = null
) {
    private val jsonMedia = "application/json; charset=utf-8".toMediaType()

    private val client: OkHttpClient = OkHttpClient.Builder()
        .apply { if (localAuthInterceptor != null) addInterceptor(localAuthInterceptor) }
        .dispatcher(okhttp3.Dispatcher().apply { maxRequestsPerHost = 12 })
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(30, TimeUnit.SECONDS)
        .writeTimeout(20, TimeUnit.SECONDS)
        .pingInterval(20, TimeUnit.SECONDS)
        .build()

    private val downloadClient: OkHttpClient = OkHttpClient.Builder()
        .apply { if (localAuthInterceptor != null) addInterceptor(localAuthInterceptor) }
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(5, TimeUnit.MINUTES)
        .writeTimeout(30, TimeUnit.SECONDS)
        .build()

    private val headClient: OkHttpClient = OkHttpClient.Builder()
        .apply { if (localAuthInterceptor != null) addInterceptor(localAuthInterceptor) }
        .dispatcher(okhttp3.Dispatcher().apply { maxRequestsPerHost = 3 })
        .connectTimeout(5, TimeUnit.SECONDS)
        .readTimeout(5, TimeUnit.SECONDS)
        .callTimeout(6, TimeUnit.SECONDS)
        .build()

    // Shares client's dispatcher/pool so onHostSwitched() cancels in-flight searches automatically.
    private val searchClient: OkHttpClient by lazy {
        client.newBuilder()
            .callTimeout(8, TimeUnit.SECONDS)
            .build()
    }

    // Short-timeout client for best-effort voice perf config sync & report fallback (never stalls reporter queue).
    private val perfClient: OkHttpClient by lazy {
        client.newBuilder()
            .connectTimeout(4, TimeUnit.SECONDS)
            .readTimeout(4, TimeUnit.SECONDS)
            .writeTimeout(4, TimeUnit.SECONDS)
            .callTimeout(5, TimeUnit.SECONDS)
            .build()
    }

    // Dedicated long-read SSE client for /api/voice/chat so 45s turns never hit default 30s readTimeout,
    // while still sharing localAuthInterceptor & dispatcher for HostTag/epoch isolation.
    private val voiceSseClient: OkHttpClient by lazy {
        client.newBuilder()
            .readTimeout(60, TimeUnit.SECONDS)
            .writeTimeout(20, TimeUnit.SECONDS)
            .callTimeout(0, TimeUnit.MILLISECONDS)
            .build()
    }

    // Dedicated long-read SSE client sharing dispatcher/auth with `client` (matches server 4s `: ping`).
    private val btwSseClient: OkHttpClient by lazy {
        client.newBuilder()
            .callTimeout(0, TimeUnit.MILLISECONDS)
            .readTimeout(120, TimeUnit.SECONDS)
            .writeTimeout(15, TimeUnit.SECONDS)
            .build()
    }

    data class RemoteFileMeta(
        val bytes: Long = -1L,
        val etag: String = "",
        val lastModified: String = ""
    ) {
        fun hasContentIdentity(): Boolean = bytes >= 0L || etag.isNotBlank() || lastModified.isNotBlank()
    }

    private data class CachedMetaEntry(
        val meta: RemoteFileMeta,
        val fetchedAtMs: Long,
        val validatedFreshAtMs: Long,
        val expiresAtMs: Long
    )

    private data class InFlightMeta(
        val startedAtMs: Long,
        val validatedFreshAtMs: Long,
        val future: java.util.concurrent.CompletableFuture<RemoteFileMeta>
    )

    private val fileSizeCache = java.util.concurrent.ConcurrentHashMap<String, CachedMetaEntry>()
    private val inFlightFileSizes = java.util.concurrent.ConcurrentHashMap<String, InFlightMeta>()
    private val resumeMetaCache = java.util.concurrent.ConcurrentHashMap<String, ResumeMetaView>()

    private fun canonicalResumeMetaConvId(conversationId: String): String {
        val clean = conversationId.trim()
        return if (clean.startsWith("agy-desktop:")) clean.removePrefix("agy-desktop:") else clean
    }

    fun getCachedResumeMeta(hostId: String, conversationId: String): ResumeMetaView? {
        val cleanHost = hostId.trim()
        val canon = canonicalResumeMetaConvId(conversationId)
        if (cleanHost.isEmpty() || canon.isEmpty()) return null
        return resumeMetaCache["$cleanHost::$canon"]
    }

    fun putCachedResumeMeta(hostId: String, conversationId: String, meta: ResumeMetaView) {
        val cleanHost = hostId.trim()
        val canon = canonicalResumeMetaConvId(conversationId)
        if (cleanHost.isEmpty() || canon.isEmpty()) return
        if (resumeMetaCache.size > 512) {
            resumeMetaCache.clear()
        }
        resumeMetaCache["$cleanHost::$canon"] = meta
    }

    private fun isHostTagCurrent(hostTag: HostTag): Boolean {
        val cur = hostTagProvider()
        return cur.hostId == hostTag.hostId && cur.epoch == hostTag.epoch
    }

    fun getCachedFileMeta(hostId: String, remotePath: String, minFreshAtMs: Long = 0L): RemoteFileMeta? {
        if (hostId.isBlank() || remotePath.isBlank()) return null
        val entry = fileSizeCache["$hostId|$remotePath"] ?: return null
        if (System.currentTimeMillis() > entry.expiresAtMs) {
            return null
        }
        if (minFreshAtMs > 0L && entry.validatedFreshAtMs < minFreshAtMs) {
            return null
        }
        return entry.meta
    }

    fun updateCachedFileMeta(hostId: String, remotePath: String, meta: RemoteFileMeta) {
        if (hostId.isBlank() || remotePath.isBlank() || !meta.hasContentIdentity()) return
        val now = System.currentTimeMillis()
        val key = "$hostId|$remotePath"
        fileSizeCache.compute(key) { _, prev ->
            CachedMetaEntry(
                meta = meta,
                fetchedAtMs = maxOf(now, prev?.fetchedAtMs ?: 0L),
                validatedFreshAtMs = maxOf(now, prev?.validatedFreshAtMs ?: 0L),
                expiresAtMs = now + 60_000L
            )
        }
    }

    fun invalidateCachedFileMeta(hostId: String, remotePath: String) {
        if (hostId.isBlank() || remotePath.isBlank()) return
        fileSizeCache.remove("$hostId|$remotePath")
    }

    fun getCachedFileSize(hostId: String, remotePath: String): Long? {
        return getCachedFileMeta(hostId, remotePath)?.bytes
    }

    fun fetchFileMeta(remotePath: String, hostTag: HostTag, minFreshAtMs: Long = 0L): RemoteFileMeta? {
        if (remotePath.isBlank() || hostTag.hostId.isBlank()) return null
        getCachedFileMeta(hostTag.hostId, remotePath, minFreshAtMs)?.let { return it }

        val startedAtMs = System.currentTimeMillis()
        val reqValidatedFreshAtMs = maxOf(startedAtMs, minFreshAtMs)
        val inFlightKey = "${hostTag.hostId}|${hostTag.epoch}|$remotePath"
        val myEntry = InFlightMeta(
            startedAtMs = startedAtMs,
            validatedFreshAtMs = reqValidatedFreshAtMs,
            future = java.util.concurrent.CompletableFuture()
        )
        while (true) {
            val existing = inFlightFileSizes.putIfAbsent(inFlightKey, myEntry)
            if (existing == null) break
            if (minFreshAtMs <= 0L || existing.validatedFreshAtMs >= minFreshAtMs) {
                return runCatching { existing.future.get(7, TimeUnit.SECONDS) }.getOrNull()
            }
            // Existing in-flight HEAD started before minFreshAtMs; supersede it for newer callers.
            if (inFlightFileSizes.replace(inFlightKey, existing, myEntry)) {
                break
            }
        }

        var resultMeta = RemoteFileMeta()
        try {
            val base = runCatching { requireBaseUrl() }.getOrNull() ?: return null
            val encoded = URLEncoder.encode(remotePath, "UTF-8")
            val req = newReq("$base/api/agy/file?path=$encoded", hostTag)
                .head()
                .header("Accept-Encoding", "identity")
                .build()
            val call = headClient.newCall(req)
            var cacheTtlMs = 0L
            try {
                call.execute().use { resp ->
                    when {
                        resp.isSuccessful -> {
                            val parsed = resp.header("Content-Length")?.trim()?.toLongOrNull() ?: -1L
                            val etag = resp.header("ETag").orEmpty().trim()
                            val lastMod = resp.header("Last-Modified").orEmpty().trim()
                            if (parsed >= 0L || etag.isNotBlank() || lastMod.isNotBlank()) {
                                resultMeta = RemoteFileMeta(bytes = parsed, etag = etag, lastModified = lastMod)
                                cacheTtlMs = 60_000L
                            }
                        }
                        resp.code == 403 || resp.code == 404 || resp.code == 400 -> {
                            resultMeta = RemoteFileMeta(bytes = -1L)
                            cacheTtlMs = 15_000L
                        }
                        else -> {
                            // Transient 5xx or proxy error: do not poison cache
                            resultMeta = RemoteFileMeta(bytes = -1L)
                        }
                    }
                }
            } catch (_: Throwable) {
                // Transient network/cancel error: never poison cache
                resultMeta = RemoteFileMeta(bytes = -1L)
                cacheTtlMs = 0L
            }

            val curTag = hostTagProvider()
            if (cacheTtlMs > 0L &&
                !call.isCanceled() &&
                curTag.epoch == hostTag.epoch &&
                curTag.hostId == hostTag.hostId
            ) {
                val now = System.currentTimeMillis()
                if (fileSizeCache.size > 256) {
                    fileSizeCache.entries.removeIf { now > it.value.expiresAtMs }
                    if (fileSizeCache.size > 256) {
                        fileSizeCache.clear()
                    }
                }
                val cacheKey = "${hostTag.hostId}|$remotePath"
                fileSizeCache.compute(cacheKey) { _, prev ->
                    if (prev != null && startedAtMs < prev.fetchedAtMs) {
                        // A newer HEAD or completed download already updated this entry; keep it.
                        prev
                    } else {
                        CachedMetaEntry(
                            meta = resultMeta,
                            fetchedAtMs = startedAtMs,
                            validatedFreshAtMs = maxOf(reqValidatedFreshAtMs, prev?.validatedFreshAtMs ?: 0L),
                            expiresAtMs = now + cacheTtlMs
                        )
                    }
                }
            }
            return resultMeta
        } finally {
            inFlightFileSizes.remove(inFlightKey, myEntry)
            myEntry.future.complete(resultMeta)
        }
    }

    fun fetchFileSize(remotePath: String, hostTag: HostTag): Long {
        return fetchFileMeta(remotePath, hostTag)?.bytes ?: -1L
    }

    fun onHostSwitched() {
        fileSizeCache.clear()
        inFlightFileSizes.clear()
        resumeMetaCache.clear()
        headClient.dispatcher.cancelAll()
        client.dispatcher.cancelAll()
        downloadClient.dispatcher.cancelAll()
        Thread {
            runCatching { headClient.connectionPool.evictAll() }
            runCatching { client.connectionPool.evictAll() }
            runCatching { downloadClient.connectionPool.evictAll() }
        }.apply { isDaemon = true }.start()
    }

    /**
     * Clears host-scoped in-memory metadata caches (`fileSizeCache`, `inFlightFileSizes`,
     * `resumeMetaCache`) for [hostId] without interrupting the active host's HTTP pools.
     */
    fun clearHostCaches(hostId: String) {
        val clean = hostId.trim()
        if (clean.isEmpty()) return
        val pipePrefix = "$clean|"
        val colonPrefix = "$clean::"
        fileSizeCache.keys.removeIf { it.startsWith(pipePrefix) }
        inFlightFileSizes.keys.removeIf { it.startsWith(pipePrefix) }
        resumeMetaCache.keys.removeIf { it.startsWith(colonPrefix) }
    }

    /**
     * Evicts all host-scoped in-memory metadata caches belonging to hosts other than
     * [activeHostId] (or clears everything when [activeHostId] is null/blank).
     */
    fun clearInactiveHostCaches(activeHostId: String?) {
        val keep = activeHostId?.trim().orEmpty()
        if (keep.isEmpty()) {
            fileSizeCache.clear()
            inFlightFileSizes.clear()
            resumeMetaCache.clear()
            return
        }
        val keepPipe = "$keep|"
        val keepColon = "$keep::"
        fileSizeCache.keys.removeIf { !it.startsWith(keepPipe) }
        inFlightFileSizes.keys.removeIf { !it.startsWith(keepPipe) }
        resumeMetaCache.keys.removeIf { !it.startsWith(keepColon) }
    }

    private fun newReq(url: String, tag: HostTag): Request.Builder {
        return Request.Builder()
            .url(url)
            .tag(HostTag::class.java, tag)
    }

    fun downloadFile(
        remotePath: String,
        outputFactory: (fileName: String, mimeType: String) -> OutputStream,
        onProgress: (downloaded: Long, total: Long) -> Unit,
        onCallCreated: ((Call) -> Unit)? = null,
        hostTag: HostTag
    ): DownloadedFileInfo {
        val base = requireBaseUrl()
        val encoded = URLEncoder.encode(remotePath, "UTF-8")
        val req = newReq("$base/api/agy/file?path=$encoded", hostTag).get().build()
        val call = downloadClient.newCall(req)
        onCallCreated?.invoke(call)
        call.execute().use { resp ->
            if (!resp.isSuccessful) {
                val errBody = resp.body?.string().orEmpty().take(160)
                throw IOException("下载失败 HTTP ${resp.code}: $errBody")
            }
            val body = resp.body ?: throw IOException("空响应体")
            val total = body.contentLength()
            val mimeType = resp.header("Content-Type")?.substringBefore(';')?.trim()
                ?.ifBlank { "application/octet-stream" } ?: "application/octet-stream"
            val fileName = parseFileName(resp.header("Content-Disposition"), remotePath)

            var written = 0L
            outputFactory(fileName, mimeType).use { out ->
                body.byteStream().use { input ->
                    val buf = ByteArray(32 * 1024)
                    var lastNotify = 0L
                    while (true) {
                        val n = input.read(buf)
                        if (n <= 0) break
                        out.write(buf, 0, n)
                        written += n
                        val now = System.currentTimeMillis()
                        if (now - lastNotify >= 120L || written == total) {
                            lastNotify = now
                            onProgress(written, total)
                        }
                    }
                    out.flush()
                }
            }
            onProgress(written, if (total > 0) total else written)
            return DownloadedFileInfo(fileName, mimeType, written)
        }
    }

    private class BoundedCountingInputStream(
        private val delegate: InputStream,
        private val maxBytes: Long,
        private val declaredContentLength: Long
    ) : InputStream() {
        var bytesRead: Long = 0L
            private set
        var hitMaxCap: Boolean = false
            private set
        var sawEof: Boolean = false
            private set
        var ioInterrupted: Boolean = false
            private set

        private var probedAfterCap: Boolean = false

        override fun read(): Int {
            val one = ByteArray(1)
            val n = read(one, 0, 1)
            return if (n <= 0) -1 else (one[0].toInt() and 0xFF)
        }

        override fun read(b: ByteArray, off: Int, len: Int): Int {
            if (len == 0) return 0
            val remaining = maxBytes - bytesRead
            if (remaining <= 0L) {
                if (!probedAfterCap) {
                    probedAfterCap = true
                    if (declaredContentLength > maxBytes) {
                        hitMaxCap = true
                    } else {
                        val extra = try {
                            delegate.read()
                        } catch (ioe: IOException) {
                            ioInterrupted = true
                            throw ioe
                        }
                        if (extra >= 0) {
                            hitMaxCap = true
                        } else {
                            sawEof = true
                        }
                    }
                }
                return -1
            }
            val toRead = minOf(len.toLong(), remaining).toInt()
            val n = try {
                delegate.read(b, off, toRead)
            } catch (ioe: IOException) {
                ioInterrupted = true
                throw ioe
            }
            if (n < 0) {
                sawEof = true
                return -1
            }
            bytesRead += n
            return n
        }

        override fun close() {
            delegate.close()
        }

        fun hasUnreadData(): Boolean {
            if (sawEof) return false
            if (hitMaxCap) return true
            return try {
                val extra = delegate.read()
                if (extra < 0) {
                    sawEof = true
                    false
                } else {
                    true
                }
            } catch (_: IOException) {
                ioInterrupted = true
                true
            }
        }
    }

    /**
     * Conditional file fetch supporting ETag (`If-None-Match` -> 304), server-side thumbnails
     * (`?thumb=144|360|480` + `X-iFlyTerm-Thumb`), `X-File-Mtime-Ms`, `X-iFlyTerm-No-Cache`,
     * and strict truncation detection (when [maxBytes] is reached, `writtenBytes != contentLength`,
     * or the stream suffers an I/O interruption).
     *
     * Existing [downloadFile] remains completely unchanged for [DownloadTaskStore].
     */
    fun fetchFileConditional(
        remotePath: String,
        hostTag: HostTag,
        ifNoneMatch: String? = null,
        thumbPx: Int = 0,
        maxBytes: Long = Long.MAX_VALUE,
        onCallCreated: ((Call) -> Unit)? = null,
        sink: (input: InputStream, contentLength: Long) -> Long
    ): ConditionalFileResult {
        return fetchFileConditionalWithMeta(
            remotePath = remotePath,
            hostTag = hostTag,
            ifNoneMatch = ifNoneMatch,
            thumbPx = thumbPx,
            maxBytes = maxBytes,
            onCallCreated = onCallCreated
        ) { input, meta ->
            sink(input, meta.contentLength)
        }
    }

    /**
     * Conditional file fetch exposing parsed response headers ([ConditionalFileResponseMeta]) to
     * [sink] BEFORE reading the first response body byte so streaming callers can inspect
     * `X-iFlyTerm-No-Cache` / `X-iFlyTerm-Thumb` / `ETag` / `Content-Length` fail-closed before
     * touching encrypted disk cache.
     */
    fun fetchFileConditionalWithMeta(
        remotePath: String,
        hostTag: HostTag,
        ifNoneMatch: String? = null,
        thumbPx: Int = 0,
        maxBytes: Long = Long.MAX_VALUE,
        onCallCreated: ((Call) -> Unit)? = null,
        sink: (input: InputStream, meta: ConditionalFileResponseMeta) -> Long,
    ): ConditionalFileResult {
        val base = try {
            requireBaseUrl()
        } catch (t: Throwable) {
            return ConditionalFileResult.Error(0, t.message ?: "未连接主机")
        }
        val encoded = URLEncoder.encode(remotePath, "UTF-8")
        val thumbSuffix = if (thumbPx > 0) "&thumb=$thumbPx" else ""
        val reqBuilder = newReq("$base/api/agy/file?path=$encoded$thumbSuffix", hostTag)
            .get()
            .header("Accept-Encoding", "identity")
        val cleanEtag = ifNoneMatch?.trim().orEmpty()
        if (cleanEtag.isNotEmpty()) {
            reqBuilder.header("If-None-Match", cleanEtag)
        }

        val call = downloadClient.newCall(reqBuilder.build())
        onCallCreated?.invoke(call)

        return try {
            call.execute().use { resp ->
                val respEtag = resp.header("ETag").orEmpty().trim()
                val respMtimeMs = resp.header(CacheSensitivityGuard.HEADER_FILE_MTIME_MS)
                    ?.trim()
                    ?.toLongOrNull() ?: -1L
                when (resp.code) {
                    304 -> ConditionalFileResult.NotModified(
                        etag = respEtag,
                        mtimeMs = respMtimeMs
                    )
                    403, 404 -> {
                        val errMsg = runCatching { resp.body?.string().orEmpty().trim().take(160) }
                            .getOrDefault("")
                        ConditionalFileResult.GoneOrForbidden(
                            httpCode = resp.code,
                            message = errMsg
                        )
                    }
                    else -> {
                        if (!resp.isSuccessful) {
                            val errMsg = runCatching { resp.body?.string().orEmpty().trim().take(160) }
                                .getOrDefault("")
                            return ConditionalFileResult.Error(
                                httpCode = resp.code,
                                message = errMsg.ifBlank { "HTTP ${resp.code}" }
                            )
                        }
                        val body = resp.body
                            ?: return ConditionalFileResult.Error(resp.code, "空响应体")
                        val contentLength = body.contentLength()
                        val contentType = resp.header("Content-Type")
                            ?.substringBefore(';')
                            ?.trim()
                            ?.ifBlank { "application/octet-stream" }
                            ?: "application/octet-stream"
                        val noCache = CacheSensitivityGuard.isNoCacheHeaderSet(
                            resp.header(CacheSensitivityGuard.HEADER_NO_CACHE)
                        )
                        val respThumbPx = resp.header(CacheSensitivityGuard.HEADER_THUMB_PX)
                            ?.trim()
                            ?.toIntOrNull()
                            ?.takeIf { it > 0 } ?: 0
                        val meta = ConditionalFileResponseMeta(
                            etag = respEtag,
                            mtimeMs = respMtimeMs,
                            noCache = noCache,
                            thumbPx = respThumbPx,
                            contentType = contentType,
                            contentLength = contentLength,
                        )
                        val effectiveMaxBytes = if (maxBytes <= 0L) Long.MAX_VALUE else maxBytes

                        val counting = BoundedCountingInputStream(
                            delegate = body.byteStream(),
                            maxBytes = effectiveMaxBytes,
                            declaredContentLength = contentLength
                        )
                        var writtenBytes = 0L
                        var interrupted = false
                        var earlyConsumerStop = false
                        try {
                            counting.use { stream ->
                                val sinkWritten = sink(stream, meta)
                                writtenBytes = if (sinkWritten >= 0L) sinkWritten else stream.bytesRead
                                if (!stream.hitMaxCap && contentLength < 0L && !stream.sawEof) {
                                    earlyConsumerStop = stream.hasUnreadData()
                                    if (stream.ioInterrupted) {
                                        interrupted = true
                                    }
                                }
                            }
                        } catch (hse: HostSwitchingException) {
                            throw hse
                        } catch (ioe: IOException) {
                            if (call.isCanceled()) {
                                return ConditionalFileResult.Error(0, ioe.message ?: "请求已取消")
                            }
                            if (counting.ioInterrupted) {
                                interrupted = true
                                writtenBytes = counting.bytesRead
                            } else {
                                return ConditionalFileResult.Error(0, ioe.message ?: "写入失败")
                            }
                        }

                        val lengthMismatch = contentLength >= 0L && writtenBytes != contentLength
                        val truncated = interrupted ||
                            counting.ioInterrupted ||
                            counting.hitMaxCap ||
                            lengthMismatch ||
                            earlyConsumerStop

                        ConditionalFileResult.Ok(
                            etag = respEtag,
                            mtimeMs = respMtimeMs,
                            noCache = noCache,
                            thumbPx = respThumbPx,
                            contentType = contentType,
                            contentLength = contentLength,
                            writtenBytes = writtenBytes,
                            truncated = truncated
                        )
                    }
                }
            }
        } catch (hse: HostSwitchingException) {
            throw hse
        } catch (ioe: IOException) {
            ConditionalFileResult.Error(0, ioe.message ?: "网络异常")
        }
    }

    /**
     * Convenience overload of [fetchFileConditional] that streams directly into [output].
     */
    fun fetchFileConditional(
        remotePath: String,
        hostTag: HostTag,
        output: OutputStream,
        ifNoneMatch: String? = null,
        thumbPx: Int = 0,
        maxBytes: Long = Long.MAX_VALUE,
        onProgress: ((downloaded: Long, total: Long) -> Unit)? = null,
        onCallCreated: ((Call) -> Unit)? = null
    ): ConditionalFileResult {
        return fetchFileConditional(
            remotePath = remotePath,
            hostTag = hostTag,
            ifNoneMatch = ifNoneMatch,
            thumbPx = thumbPx,
            maxBytes = maxBytes,
            onCallCreated = onCallCreated
        ) { input, total ->
            val buf = ByteArray(32 * 1024)
            var written = 0L
            var lastNotify = 0L
            while (true) {
                val n = input.read(buf)
                if (n <= 0) break
                output.write(buf, 0, n)
                written += n
                if (onProgress != null) {
                    val now = System.currentTimeMillis()
                    if (now - lastNotify >= 120L || written == total) {
                        lastNotify = now
                        onProgress(written, total)
                    }
                }
            }
            output.flush()
            onProgress?.invoke(written, if (total > 0L) total else written)
            written
        }
    }

    private fun parseFileName(disposition: String?, fallbackPath: String): String {
        if (!disposition.isNullOrBlank()) {
            val utf8Match = Regex("filename\\*=UTF-8''([^;]+)", RegexOption.IGNORE_CASE).find(disposition)
            if (utf8Match != null) {
                val decoded = runCatching { URLDecoder.decode(utf8Match.groupValues[1], "UTF-8") }.getOrNull()
                if (!decoded.isNullOrBlank()) return DownloadTaskStore.sanitizeFileName(decoded)
            }
            val plainMatch = Regex("filename=\"?([^\";]+)\"?", RegexOption.IGNORE_CASE).find(disposition)
            if (plainMatch != null && plainMatch.groupValues[1].isNotBlank()) {
                return DownloadTaskStore.sanitizeFileName(plainMatch.groupValues[1])
            }
        }
        val clean = fallbackPath.substringBefore('#').trimEnd('/', '\\')
        val name = clean.substringAfterLast('/').substringAfterLast('\\')
        return DownloadTaskStore.sanitizeFileName(name.ifBlank { "download.bin" })
    }

    fun fetchConversations(hostTag: HostTag): ConversationsPayload {
        val base = requireBaseUrl()
        val req = newReq("$base/api/agy/conversations", hostTag).get().build()
        client.newCall(req).execute().use { resp ->
            val body = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${body.take(160)}")
            }
            val payload = AgyJsonParser.parseConversations(body)
            if (isHostTagCurrent(hostTag)) {
                for (c in payload.conversations) {
                    if (c.conversationId.isNotBlank()) {
                        putCachedResumeMeta(hostTag.hostId, c.conversationId, c.resumeMeta())
                    }
                }
                for (t in payload.tabs) {
                    if (t.conversationId.isNotBlank() && t.resumeMeta().hasAny()) {
                        putCachedResumeMeta(hostTag.hostId, t.conversationId, t.resumeMeta())
                    }
                }
            }
            return payload
        }
    }

    /**
     * Full-text search across conversations on the active PC daemon.
     * Uses suspendCancellableCoroutine + call.cancel() so rapid typing or host switching aborts
     * the underlying HTTP stream immediately and lets the server stop disk scanning via ctx.Done().
     */
    suspend fun searchConversations(
        query: String,
        limit: Int = 30,
        hostTag: HostTag
    ): AgySearchPayload {
        val base = requireBaseUrl()
        val encodedQ = URLEncoder.encode(query, "UTF-8")
        val clampedLimit = limit.coerceIn(1, 50)
        val req = newReq("$base/api/agy/search?q=$encodedQ&limit=$clampedLimit", hostTag).get().build()
        val call = searchClient.newCall(req)
        return suspendCancellableCoroutine { cont ->
            cont.invokeOnCancellation { runCatching { call.cancel() } }
            call.enqueue(object : Callback {
                override fun onFailure(call: Call, e: IOException) {
                    if (cont.isActive) cont.resumeWithException(e)
                }

                override fun onResponse(call: Call, response: Response) {
                    response.use { resp ->
                        val body = runCatching { resp.body?.string().orEmpty() }.getOrDefault("")
                        if (!cont.isActive) return
                        if (resp.code == 404 || resp.code == 405) {
                            cont.resume(AgySearchPayload(query = query, supported = false))
                            return
                        }
                        if (!resp.isSuccessful) {
                            cont.resumeWithException(IOException("HTTP ${resp.code}: ${body.take(160)}"))
                            return
                        }
                        val parsed = runCatching { AgyJsonParser.parseSearchPayload(body) }
                        if (parsed.isSuccess) {
                            cont.resume(parsed.getOrThrow())
                        } else {
                            cont.resumeWithException(parsed.exceptionOrNull() ?: IOException("解析搜索结果失败"))
                        }
                    }
                }
            })
        }
    }

    fun fetchMonitor(
        conversationId: String = "",
        rootConversationId: String = "",
        wtPid: Long = 0L,
        includeRbuild: Boolean = false,
        hostTag: HostTag,
        subagentHistoryLimit: Int? = null,
        taskHistoryLimit: Int? = null
    ): MonitorPayload {
        val base = requireBaseUrl()
        val qs = buildMonitorQuery(
            conversationId = conversationId,
            rootConversationId = rootConversationId,
            wtPid = wtPid,
            includeRbuild = includeRbuild,
            subagentHistoryLimit = subagentHistoryLimit,
            taskHistoryLimit = taskHistoryLimit
        )
        val req = newReq("$base/api/agy/monitor$qs", hostTag).get().build()
        client.newCall(req).execute().use { resp ->
            val body = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${body.take(160)}")
            }
            return AgyJsonParser.parseMonitorPayload(body)
        }
    }

    fun fetchChat(
        conversationId: String,
        wtPid: Long,
        limit: Int = 25,
        beforeSeq: Int = 0,
        includeSeq: Int = 0,
        aroundSeq: Int = 0,
        hostTag: HostTag,
        afterSeq: Long? = null,
        afterId: String? = null
    ): ChatSnapshot {
        val base = requireBaseUrl()
        val qs = buildQuery(conversationId, wtPid, limit, beforeSeq, includeSeq, aroundSeq, afterSeq, afterId)
        val req = newReq("$base/api/agy/chat?$qs", hostTag).get().build()
        client.newCall(req).execute().use { resp ->
            val body = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${body.take(160)}")
            }
            val snap = AgyJsonParser.parseChatSnapshot(body)
            val resolvedCid = snap.conversationId.ifBlank { conversationId }.trim()
            if (resolvedCid.isNotEmpty() && isHostTagCurrent(hostTag)) {
                if (snap.hasResumeMetaFields || (beforeSeq == 0 && aroundSeq == 0 && !snap.incremental && snap.type == "snapshot")) {
                    putCachedResumeMeta(hostTag.hostId, resolvedCid, snap.resumeMeta())
                }
            }
            return snap
        }
    }

    private val sessionFilesClient: OkHttpClient by lazy {
        client.newBuilder()
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(15, TimeUnit.SECONDS)
            .writeTimeout(10, TimeUnit.SECONDS)
            .callTimeout(18, TimeUnit.SECONDS)
            .build()
    }

    /**
     * Fetches paginated, category-filtered, full-history-searchable session files
     * (`GET /api/agy/session-files`). Cancels underlying OkHttp Call immediately on coroutine
     * cancellation and distinguishes legacy 404/501 PC servers from transient network errors.
     */
    suspend fun fetchSessionFiles(
        conversationId: String,
        wtPid: Long,
        category: String = "all",
        q: String = "",
        offset: Int = 0,
        limit: Int = 30,
        hostTag: HostTag
    ): SessionFilesFetchResult {
        val base = try {
            requireBaseUrl()
        } catch (t: Throwable) {
            return SessionFilesFetchResult.Error(t.message ?: "未连接主机")
        }
        val parts = mutableListOf<String>()
        if (conversationId.isNotBlank()) {
            parts.add("conversation_id=${URLEncoder.encode(conversationId.trim(), "UTF-8")}")
        }
        if (wtPid > 0L) {
            parts.add("pid=$wtPid")
        }
        val normCat = category.trim().lowercase().takeIf { it in setOf("all", "image", "doc", "code", "other") } ?: "all"
        parts.add("category=$normCat")
        val cleanQ = q.trim().take(100)
        if (cleanQ.isNotEmpty()) {
            parts.add("q=${URLEncoder.encode(cleanQ, "UTF-8")}")
        }
        parts.add("offset=${offset.coerceAtLeast(0)}")
        parts.add("limit=${limit.coerceIn(1, 100)}")

        val req = newReq("$base/api/agy/session-files?${parts.joinToString("&")}", hostTag).get().build()
        val call = sessionFilesClient.newCall(req)
        return suspendCancellableCoroutine { cont ->
            cont.invokeOnCancellation {
                runCatching { call.cancel() }
            }
            call.enqueue(object : Callback {
                override fun onFailure(call: Call, e: IOException) {
                    if (!cont.isActive) return
                    if (e is HostSwitchingException) {
                        cont.resumeWithException(e)
                        return
                    }
                    val res = if (e is java.io.InterruptedIOException) {
                        SessionFilesFetchResult.Error("加载超时，请重试", isTimeout = true)
                    } else {
                        SessionFilesFetchResult.Error(e.message?.take(100) ?: "网络连接失败")
                    }
                    cont.resume(res)
                }

                override fun onResponse(call: Call, response: Response) {
                    val result = try {
                        response.use { resp ->
                            val body = resp.body?.string().orEmpty()
                            val contentType = resp.header("Content-Type")
                            if (isLegacySessionFilesNotFound(resp.code, contentType, body)) {
                                SessionFilesFetchResult.UnsupportedLegacy
                            } else if (!resp.isSuccessful) {
                                val errMsg = runCatching {
                                    JSONObject(body).optString("error", "").trim()
                                }.getOrNull().orEmpty().ifBlank { "HTTP ${resp.code}" }
                                SessionFilesFetchResult.Error(errMsg)
                            } else {
                                val parsed = AgyJsonParser.parseSessionFilesResponse(body)
                                if (!parsed.ok) {
                                    SessionFilesFetchResult.Error("服务端返回异常")
                                } else {
                                    SessionFilesFetchResult.Success(parsed)
                                }
                            }
                        }
                    } catch (hse: HostSwitchingException) {
                        if (cont.isActive) {
                            cont.resumeWithException(hse)
                        }
                        return
                    } catch (t: Throwable) {
                        SessionFilesFetchResult.Error(t.message?.take(100) ?: "解析文件列表失败")
                    }
                    if (cont.isActive) {
                        cont.resume(result)
                    }
                }
            })
        }
    }

    internal companion object {
        /**
         * Distinguishes legacy PC servers (missing `/api/agy/session-files` route: HTTP 501 or Go's
         * plain-text `404 page not found` / non-JSON 404) from new servers returning a structured
         * JSON 404 business error (e.g. transcript missing on disk).
         */
        internal fun isLegacySessionFilesNotFound(
            httpCode: Int,
            contentType: String?,
            body: String
        ): Boolean {
            if (httpCode == 501) return true
            if (httpCode != 404) return false
            val trimmed = body.trim()
            if (trimmed.isEmpty()) return true
            if (trimmed.contains("404 page not found", ignoreCase = true)) return true
            val ct = contentType.orEmpty().lowercase()
            if (ct.isNotEmpty() && !ct.contains("json")) return true
            val keys = AgyJsonParser.parseJsonObjectKeysOrNull(trimmed) ?: return true
            return !("error" in keys || "ok" in keys)
        }

        internal data class RoundtableHttpErrorClassification(
            val isLegacyRouteMissing: Boolean,
            val errorCode: String,
            val readableMessage: String,
            val hasServerMessage: Boolean = false
        )

        /**
         * Encodes a URL path segment per RFC 3986 (spaces encoded as `%20`, never `+`).
         */
        internal fun encodeUrlPathSegment(raw: String): String =
            URLEncoder.encode(raw.trim(), "UTF-8").replace("+", "%20")

        /**
         * Distinguishes structured Roundtable business 404 errors (`not_found`, `seat_not_found`,
         * or JSON `error` payloads) from legacy PC servers that lack the v2 endpoint (`404 page not found`,
         * HTML/plain-text 404, or HTTP 405/501 without business error code).
         */
        internal fun classifyRoundtableHttpError(
            httpCode: Int,
            contentType: String?,
            body: String,
            legacyUnsupportedMessage: String
        ): RoundtableHttpErrorClassification {
            val trimmed = body.trim()
            val parsedMap = if (trimmed.startsWith("{")) AgyJsonParser.parseJsonObjectMapOrNull(trimmed) else null
            val code = parsedMap?.get("code")?.toString()?.trim().orEmpty()
            val errMsg = parsedMap?.get("error")?.toString()?.trim().orEmpty()
            val hasBusinessPayload = code.isNotEmpty() || errMsg.isNotEmpty()

            if (httpCode == 404 || httpCode == 405 || httpCode == 501) {
                if (!hasBusinessPayload) {
                    val ct = contentType.orEmpty().lowercase()
                    val isPlainLegacy = httpCode == 501 ||
                        httpCode == 405 ||
                        trimmed.isEmpty() ||
                        trimmed.contains("404 page not found", ignoreCase = true) ||
                        (ct.isNotEmpty() && !ct.contains("json")) ||
                        parsedMap == null ||
                        !("ok" in parsedMap || "error" in parsedMap || "code" in parsedMap)
                    if (isPlainLegacy) {
                        return RoundtableHttpErrorClassification(
                            isLegacyRouteMissing = true,
                            errorCode = "",
                            readableMessage = legacyUnsupportedMessage
                        )
                    }
                }
            }
            val readable = when {
                errMsg.isNotEmpty() -> errMsg
                code == "not_found" -> "未找到圆桌会话"
                code == "seat_not_found" -> "未找到目标席位"
                code == "round_in_progress" -> "本轮尚有席位发言中，请稍候或先点提前总结再追问"
                code == "proposal_preparing" -> "正在提炼第 3 轮投票议案，请稍候"
                code == "already_converging" -> "正在汇总结论，请稍候再发送"
                code == "forbidden_in_temp_web" -> "公网临时网页会话不支持触发新一轮并发派发"
                code == "invalid_state" -> "当前圆桌状态不支持此操作"
                else -> "HTTP $httpCode"
            }
            return RoundtableHttpErrorClassification(
                isLegacyRouteMissing = false,
                errorCode = code,
                readableMessage = readable,
                hasServerMessage = errMsg.isNotEmpty()
            )
        }

        /**
         * Pure-Kotlin builder for Android client environment metadata sent with `POST /api/voice/chat`
         * (zero `org.json.JSONObject` dependency so pure-JVM unit tests verify both flavors directly).
         */
        internal fun buildVoiceClientEnvFields(
            versionName: String = BuildConfig.VERSION_NAME,
            isVoiceBeta: Boolean = BuildConfig.IS_VOICE_BETA
        ): Map<String, String> {
            val fields = LinkedHashMap<String, String>(3)
            fields["client_platform"] = "android"
            val cleanVersion = versionName.trim()
            if (cleanVersion.isNotEmpty()) {
                fields["client_version"] = cleanVersion
            }
            fields["client_flavor"] = if (isVoiceBeta) "voiceBeta" else "standard"
            return fields
        }
    }

    fun sendPrompt(
        wtPid: Long,
        conversationId: String,
        text: String,
        mode: String = "",
        clientMsgId: String = "",
        hostTag: HostTag
    ) {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("pid", wtPid)
            put("conversation_id", conversationId)
            put("text", text)
            if (mode.isNotBlank()) put("mode", mode)
            if (clientMsgId.isNotBlank()) put("client_msg_id", clientMsgId)
        }
        val req = newReq("$base/api/agy/send", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                val parsed = runCatching { JSONObject(raw) }.getOrNull()
                if (resp.code == 409 || (parsed != null && (parsed.has("code") || parsed.has("error")))) {
                    val code = parsed?.optString("code", "")?.trim().orEmpty()
                    val err = parsed?.optString("error", "")?.trim().orEmpty()
                    if (code.isNotEmpty() || err.isNotEmpty()) {
                        throw IOException(io.qzz.ifly.agychat.ChatStateDecoupler.formatSendErrorMessage(code, err))
                    }
                }
                throw IOException("HTTP ${resp.code}: ${raw.take(200)}")
            }
        }
    }

    /**
     * Strict on-demand host CPU/memory metrics fetch (`GET /api/host/metrics`).
     * Uses a 4-second timeout, truly cancels the underlying OkHttp Call on coroutine cancellation,
     * checks `ok != false`, and distinguishes HTTP 404/501 (legacy PC server) from network errors.
     * NEVER call from a periodic background poller.
     */
    suspend fun fetchHostMetrics(hostTag: HostTag): io.qzz.ifly.agychat.HostMetricsFetchResult {
        val base = try {
            requireBaseUrl()
        } catch (t: Throwable) {
            return io.qzz.ifly.agychat.HostMetricsFetchResult.Error(t.message ?: "未连接主机")
        }
        val metricsClient = client.newBuilder()
            .connectTimeout(8, TimeUnit.SECONDS)
            .readTimeout(8, TimeUnit.SECONDS)
            .writeTimeout(8, TimeUnit.SECONDS)
            .callTimeout(10, TimeUnit.SECONDS)
            .build()
        val req = newReq("$base/api/host/metrics", hostTag).get().build()
        val call = metricsClient.newCall(req)
        return suspendCancellableCoroutine { cont ->
            cont.invokeOnCancellation {
                runCatching { call.cancel() }
            }
            call.enqueue(object : Callback {
                override fun onFailure(call: Call, e: IOException) {
                    if (!cont.isActive) return
                    if (e is HostSwitchingException) {
                        cont.resumeWithException(e)
                        return
                    }
                    val res = if (e is java.io.InterruptedIOException) {
                        io.qzz.ifly.agychat.HostMetricsFetchResult.Error("获取超时，请重试", isTimeout = true)
                    } else {
                        io.qzz.ifly.agychat.HostMetricsFetchResult.Error(e.message?.take(80) ?: "暂无法获取主机状态")
                    }
                    cont.resume(res)
                }

                override fun onResponse(call: Call, response: Response) {
                    val result = try {
                        response.use { resp ->
                            if (resp.code == 404 || resp.code == 501) {
                                io.qzz.ifly.agychat.HostMetricsFetchResult.UnsupportedLegacy
                            } else {
                                val body = resp.body?.string().orEmpty()
                                if (!resp.isSuccessful) {
                                    io.qzz.ifly.agychat.HostMetricsFetchResult.Error("HTTP ${resp.code}")
                                } else {
                                    val obj = JSONObject(body)
                                    if (!obj.optBoolean("ok", true)) {
                                        val errMsg = obj.optString("error", "").trim().ifEmpty { "主机指标采集失败" }
                                        io.qzz.ifly.agychat.HostMetricsFetchResult.Error(errMsg)
                                    } else {
                                        val metrics = io.qzz.ifly.agychat.HostMetrics(
                                            hostOs = obj.optString("host_os", "").trim(),
                                            arch = obj.optString("arch", "").trim(),
                                            cpuCores = obj.optInt("cpu_cores", 0),
                                            cpuPercent = obj.optDouble("cpu_percent", -1.0),
                                            memUsedBytes = obj.optLong("mem_used_bytes", 0L),
                                            memTotalBytes = obj.optLong("mem_total_bytes", 0L),
                                            memPercent = obj.optDouble("mem_percent", -1.0),
                                            uptimeSec = obj.optLong("uptime_sec", 0L),
                                            serverVersion = obj.optString("server_version", "").trim(),
                                            liveSessionsCount = obj.optInt("live_sessions_count", 0),
                                            sampledAtMs = obj.optLong("sampled_at_ms", System.currentTimeMillis())
                                        )
                                        io.qzz.ifly.agychat.HostMetricsFetchResult.Ok(metrics)
                                    }
                                }
                            }
                        }
                    } catch (e: HostSwitchingException) {
                        if (cont.isActive) cont.resumeWithException(e)
                        return
                    } catch (t: Throwable) {
                        io.qzz.ifly.agychat.HostMetricsFetchResult.Error(t.message?.take(80) ?: "响应解析失败")
                    }
                    if (cont.isActive) cont.resume(result)
                }
            })
        }
    }

    /**
     * Opens a hybrid `/btw` SSE side-channel ask stream (`POST /api/agy/btw`).
     * Supports native `agy` passthrough and universal sidecar fallback, skipping `: ping` comments
     * and remaining silent when the returned [Call] is explicitly canceled or the active host switches.
     */
    fun streamBtwAsk(
        conversationId: String,
        pid: Long,
        question: String,
        preferMode: String = "auto",
        history: List<BtwTurnMessage> = emptyList(),
        hostTag: HostTag = hostTagProvider(),
        listener: BtwStreamListener
    ): Call {
        val base = requireBaseUrl()
        val histArr = JSONArray()
        for (turn in history) {
            val role = turn.role.trim()
            val content = turn.content.trim()
            if (role.isNotEmpty() && content.isNotEmpty()) {
                histArr.put(
                    JSONObject().apply {
                        put("role", role)
                        put("content", content)
                    }
                )
            }
        }
        val payload = JSONObject().apply {
            val cid = conversationId.trim()
            if (cid.isNotEmpty()) put("conversation_id", cid)
            if (pid > 0L) put("pid", pid)
            put("question", question)
            put("prefer_mode", preferMode.ifBlank { "auto" })
            put("history", histArr)
        }
        val req = newReq("$base/api/agy/btw", hostTag)
            .header("Accept", "text/event-stream")
            .header("Accept-Encoding", "identity")
            .header("Cache-Control", "no-cache")
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        val call = btwSseClient.newCall(req)

        fun isTagStale(): Boolean {
            val cur = hostTagProvider()
            return cur.hostId != hostTag.hostId || cur.epoch != hostTag.epoch
        }

        call.enqueue(object : Callback {
            override fun onFailure(call: Call, e: IOException) {
                if (call.isCanceled() || isTagStale()) return
                if (e.javaClass.simpleName == "HostSwitchingException") return
                val msg = e.message?.trim().orEmpty().ifBlank { "网络连接中断" }
                listener.onError(msg, code = "network_error", httpStatus = 0)
            }

            override fun onResponse(call: Call, response: Response) {
                response.use { resp ->
                    if (call.isCanceled() || isTagStale()) return
                    if (!resp.isSuccessful) {
                        val rawErr = runCatching { resp.body?.string().orEmpty() }.getOrDefault("")
                        if (call.isCanceled() || isTagStale()) return
                        if (resp.code == 404 || resp.code == 405) {
                            listener.onError(
                                "当前电脑端版本暂不支持 /btw 旁路问答，请先升级电脑端",
                                code = "unsupported",
                                httpStatus = resp.code
                            )
                            return
                        }
                        val errObj = runCatching { JSONObject(rawErr) }.getOrNull()
                        val errCode = errObj?.optString("code", "").orEmpty().trim()
                        val errMsg = errObj?.optString("error", "").orEmpty().trim()
                            .ifBlank { errObj?.optString("message", "").orEmpty().trim() }
                            .ifBlank { rawErr.trim().take(200) }
                            .ifBlank { "HTTP ${resp.code}" }
                        listener.onError(errMsg, code = errCode, httpStatus = resp.code)
                        return
                    }

                    val body = resp.body
                    if (body == null) {
                        listener.onError("服务端返回空流响应", code = "empty_body", httpStatus = resp.code)
                        return
                    }

                    var eventName = "message"
                    val dataLines = mutableListOf<String>()
                    var finished = false
                    var errored = false

                    fun dispatchFrame() {
                        if (finished || errored) {
                            eventName = "message"
                            dataLines.clear()
                            return
                        }
                        if (dataLines.isEmpty()) {
                            eventName = "message"
                            return
                        }
                        val curEvent = eventName.trim().lowercase(java.util.Locale.ROOT).ifEmpty { "message" }
                        val rawData = dataLines.joinToString("\n")
                        eventName = "message"
                        dataLines.clear()
                        if (call.isCanceled() || isTagStale()) return

                        val obj = runCatching { JSONObject(rawData) }.getOrNull()
                        when (curEvent) {
                            "meta" -> {
                                if (obj != null) {
                                    listener.onMeta(
                                        BtwMetaEvent(
                                            mode = obj.optString("mode", "").trim(),
                                            engine = obj.optString("engine", "").trim(),
                                            btwConvId = obj.optString("btw_conv_id", "").trim(),
                                            fallbackReason = obj.optString("fallback_reason", "").trim()
                                        )
                                    )
                                }
                            }
                            "delta" -> {
                                val chunk = if (obj != null) {
                                    val t = obj.optString("text", "")
                                    if (t.isNotEmpty()) t else obj.optString("delta", "")
                                } else {
                                    rawData
                                }
                                if (chunk.isNotEmpty()) {
                                    listener.onDelta(chunk)
                                }
                            }
                            "done" -> {
                                finished = true
                                val doneEvt = if (obj != null) {
                                    BtwDoneEvent(
                                        mode = obj.optString("mode", "").trim(),
                                        engine = obj.optString("engine", "").trim(),
                                        btwConvId = obj.optString("btw_conv_id", "").trim(),
                                        answer = obj.optString("full_text", "").ifEmpty { obj.optString("answer", "") },
                                        fallbackReason = obj.optString("fallback_reason", "").trim(),
                                        elapsedMs = obj.optLong("elapsed_ms", 0L)
                                    )
                                } else {
                                    BtwDoneEvent()
                                }
                                listener.onDone(doneEvt)
                            }
                            "error" -> {
                                errored = true
                                val errCode = obj?.optString("code", "").orEmpty().trim()
                                val errMsg = obj?.optString("error", "").orEmpty().trim()
                                    .ifBlank { obj?.optString("message", "").orEmpty().trim() }
                                    .ifBlank { rawData.trim().take(200) }
                                    .ifBlank { "旁路问答失败" }
                                listener.onError(errMsg, code = errCode, httpStatus = resp.code)
                            }
                        }
                    }

                    try {
                        java.io.BufferedReader(
                            java.io.InputStreamReader(body.byteStream(), Charsets.UTF_8)
                        ).use { reader ->
                            while (true) {
                                val line = reader.readLine() ?: break
                                if (call.isCanceled() || isTagStale()) return
                                if (line.isEmpty()) {
                                    dispatchFrame()
                                    if (finished || errored) break
                                    continue
                                }
                                if (line.startsWith(":")) {
                                    // SSE heartbeat / comment line (e.g. `: ping`)
                                    continue
                                }
                                val colon = line.indexOf(':')
                                val field = if (colon >= 0) line.substring(0, colon) else line
                                var value = if (colon >= 0) line.substring(colon + 1) else ""
                                if (value.startsWith(" ")) value = value.substring(1)
                                when (field) {
                                    "event" -> eventName = value.trim().ifEmpty { "message" }
                                    "data" -> dataLines.add(value)
                                }
                            }
                        }
                        if (dataLines.isNotEmpty()) {
                            dispatchFrame()
                        }
                        if (!call.isCanceled() && !isTagStale() && !finished && !errored) {
                            listener.onDone(BtwDoneEvent())
                        }
                    } catch (e: IOException) {
                        if (call.isCanceled() || isTagStale()) return
                        if (!finished && !errored) {
                            val msg = e.message?.trim().orEmpty().ifBlank { "流式连接已断开" }
                            listener.onError(msg, code = "stream_io_error", httpStatus = resp.code)
                        }
                    }
                }
            }
        })
        return call
    }

    fun completeHostPath(
        query: String,
        mode: String = "dir",
        limit: Int = 30,
        hostTag: HostTag
    ): FsCompletePayload {
        val base = requireBaseUrl()
        val qEnc = URLEncoder.encode(query, "UTF-8")
        val mEnc = URLEncoder.encode(mode, "UTF-8")
        val req = newReq("$base/api/fs/complete?q=$qEnc&mode=$mEnc&limit=$limit", hostTag).get().build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${raw.take(160)}")
            }
            return AgyJsonParser.parseFsComplete(raw)
        }
    }

    fun saveServerDraft(
        wtPid: Long,
        conversationId: String,
        text: String,
        hostTag: HostTag
    ): Pair<String, Long> {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("pid", wtPid)
            put("conversation_id", conversationId)
            put("text", text)
        }
        val raw = postJson("$base/api/agy/draft", payload, hostTag)
        val obj = JSONObject(raw)
        return obj.optString("draft_text", text) to obj.optLong("draft_updated_at", 0L)
    }

    fun setSessionPinned(
        conversationId: String,
        wtPid: Long,
        pinned: Boolean,
        hostTag: HostTag
    ): Pair<Boolean, Long> {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            if (conversationId.isNotBlank()) put("conversation_id", conversationId)
            if (wtPid > 0L) put("pid", wtPid)
            put("pinned", pinned)
        }
        val raw = postJson("$base/api/agy/pin", payload, hostTag)
        val obj = JSONObject(raw)
        return obj.optBoolean("pinned", pinned) to obj.optLong("pinned_at", 0L)
    }

    fun fetchRolePresets(hostTag: HostTag): SessionRolePresetsPayload {
        val base = requireBaseUrl()
        val roleClient = client.newBuilder()
            .callTimeout(10, TimeUnit.SECONDS)
            .build()
        val req = newReq("$base/api/agy/roles/presets", hostTag).get().build()
        roleClient.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) {
                throw IOException("当前电脑端版本暂不支持会话角色，请先升级服务端")
            }
            if (!resp.isSuccessful) {
                throw IOException(extractRoleApiError(resp.code, raw))
            }
            return AgyJsonParser.parseRolePresetsPayload(raw)
        }
    }

    fun fetchSessionRole(
        conversationId: String,
        wtPid: Long,
        hostTag: HostTag
    ): SessionRoleDetail? {
        val base = requireBaseUrl()
        val parts = mutableListOf<String>()
        val cid = conversationId.trim()
        if (cid.isNotEmpty()) {
            parts.add("conversation_id=${URLEncoder.encode(cid, "UTF-8")}")
        }
        if (wtPid > 0L) {
            parts.add("pid=$wtPid")
        }
        val qs = if (parts.isEmpty()) "" else "?" + parts.joinToString("&")
        val roleClient = client.newBuilder()
            .callTimeout(10, TimeUnit.SECONDS)
            .build()
        val req = newReq("$base/api/agy/role$qs", hostTag).get().build()
        roleClient.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) {
                throw IOException("当前电脑端版本暂不支持会话角色，请先升级服务端")
            }
            if (!resp.isSuccessful) {
                throw IOException(extractRoleApiError(resp.code, raw))
            }
            return AgyJsonParser.parseSessionRoleGetResponse(raw)
        }
    }

    fun saveSessionRole(
        conversationId: String,
        wtPid: Long,
        roleId: String,
        name: String,
        badge: String,
        color: String,
        prompt: String,
        extraConstraints: String,
        enforcement: String,
        hostTag: HostTag
    ): SessionRoleSaveResult {
        val base = requireBaseUrl()
        val roleClient = client.newBuilder()
            .callTimeout(12, TimeUnit.SECONDS)
            .build()
        val payload = JSONObject().apply {
            val cid = conversationId.trim()
            if (cid.isNotEmpty()) put("conversation_id", cid)
            if (wtPid > 0L) put("pid", wtPid)
            put("role_id", roleId)
            put("name", name)
            put("badge", badge)
            put("color", color)
            put("prompt", prompt)
            put("extra_constraints", extraConstraints)
            put("enforcement", enforcement)
        }
        val req = newReq("$base/api/agy/role", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        roleClient.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) {
                throw IOException("当前电脑端版本暂不支持会话角色，请先升级服务端")
            }
            if (!resp.isSuccessful) {
                throw IOException(extractRoleApiError(resp.code, raw))
            }
            return AgyJsonParser.parseSessionRoleSaveResponse(raw)
        }
    }

    fun clearSessionRole(
        conversationId: String,
        wtPid: Long,
        hostTag: HostTag
    ): SessionRoleSaveResult {
        val base = requireBaseUrl()
        val roleClient = client.newBuilder()
            .callTimeout(12, TimeUnit.SECONDS)
            .build()
        val payload = JSONObject().apply {
            val cid = conversationId.trim()
            if (cid.isNotEmpty()) put("conversation_id", cid)
            if (wtPid > 0L) put("pid", wtPid)
            put("clear", true)
        }
        val req = newReq("$base/api/agy/role", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        roleClient.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) {
                throw IOException("当前电脑端版本暂不支持会话角色，请先升级服务端")
            }
            if (!resp.isSuccessful) {
                throw IOException(extractRoleApiError(resp.code, raw))
            }
            return AgyJsonParser.parseSessionRoleSaveResponse(raw)
        }
    }

    private fun extractRoleApiError(code: Int, raw: String): String {
        val parsedErr = runCatching { JSONObject(raw).optString("error", "").trim() }.getOrDefault("")
        if (parsedErr.isNotEmpty()) return parsedErr
        return "HTTP $code: ${raw.take(160)}"
    }

    fun setSessionAlias(
        conversationId: String,
        pid: Long,
        alias: String,
        clear: Boolean = false,
        forceTransfer: Boolean = false,
        hostTag: HostTag = hostTagProvider()
    ): SessionAliasSaveResult {
        val base = requireBaseUrl()
        val aliasClient = client.newBuilder()
            .callTimeout(12, TimeUnit.SECONDS)
            .build()
        val cid = conversationId.trim()
        val payload = JSONObject().apply {
            if (cid.isNotEmpty()) put("conversation_id", cid)
            if (pid > 0L) put("pid", pid)
            put("alias", if (clear) "" else alias.trim())
            if (clear) put("clear", true)
            if (forceTransfer) put("force_transfer", true)
        }
        val req = newReq("$base/api/agy/alias", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        aliasClient.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) {
                throw IOException("当前电脑端版本暂不支持会话别名，请先升级服务端")
            }
            val obj = runCatching { JSONObject(raw) }.getOrNull()
            if (resp.code == 409) {
                val errCode = obj?.optString("code", "").orEmpty().trim().ifEmpty { "alias_conflict" }
                val errMsg = obj?.optString("error", "").orEmpty().trim()
                    .ifEmpty { "该别名已被其他活跃会话占用" }
                val conflict = SessionAliasConflict(
                    ownerConvId = obj?.optString("owner_conv_id", "").orEmpty().trim(),
                    ownerShortId = obj?.optString("owner_short_id", "").orEmpty().trim(),
                    ownerPid = obj?.optLong("owner_pid", 0L) ?: 0L,
                    ownerTitle = obj?.optString("owner_title", "").orEmpty().trim(),
                    ownerActive = obj?.optBoolean("owner_active", true) ?: true,
                    errorMessage = errMsg
                )
                return SessionAliasSaveResult(
                    ok = false,
                    alias = alias.trim(),
                    conversationId = cid,
                    pid = pid,
                    conflict = conflict,
                    errorMessage = errMsg,
                    errorCode = errCode
                )
            }
            if (!resp.isSuccessful) {
                throw IOException(extractRoleApiError(resp.code, raw))
            }
            return SessionAliasSaveResult(
                ok = obj?.optBoolean("ok", true) ?: true,
                alias = obj?.optString("alias", if (clear) "" else alias.trim()).orEmpty().trim(),
                conversationId = obj?.optString("conversation_id", cid).orEmpty().trim().ifEmpty { cid },
                pid = obj?.optLong("pid", pid) ?: pid,
                transferredFrom = obj?.optString("transferred_from", "").orEmpty().trim()
            )
        }
    }

    fun dismissSessionState(
        conversationId: String,
        wtPid: Long,
        seq: Long,
        hostTag: HostTag
    ): DismissSessionStateResult {
        val base = requireBaseUrl()
        val dismissClient = client.newBuilder()
            .callTimeout(10, TimeUnit.SECONDS)
            .build()
        val payload = JSONObject().apply {
            val cid = conversationId.trim()
            if (cid.isNotEmpty()) put("conversation_id", cid)
            if (wtPid > 0L) put("wt_pid", wtPid)
            if (seq > 0L) put("seq", seq)
        }
        val req = newReq("$base/api/agy/state/dismiss", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        dismissClient.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) {
                throw IOException("当前电脑端版本暂不支持标为空闲，请先升级服务端")
            }
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${raw.take(160)}")
            }
            val obj = runCatching { JSONObject(raw) }.getOrNull()
                ?: return DismissSessionStateResult(
                    ok = true,
                    conversationId = conversationId.trim(),
                    wtPid = wtPid,
                    dismissedSeq = seq,
                    runState = SessionStateHelper.STATE_IDLE,
                    stateReason = "",
                    stateSeq = seq
                )
            val nextState = obj.optString("run_state", SessionStateHelper.STATE_IDLE).ifBlank { SessionStateHelper.STATE_IDLE }
            val nextReview = AgyJsonParser.normalizeReviewMeta(
                runState = nextState,
                reviewKind = obj.optString("review_kind", ""),
                reviewTargetSeq = obj.optInt("review_target_seq", 0)
            )
            return DismissSessionStateResult(
                ok = obj.optBoolean("ok", true),
                conversationId = obj.optString("conversation_id", conversationId.trim()),
                wtPid = obj.optLong("wt_pid", wtPid),
                dismissedSeq = obj.optLong("dismissed_seq", seq),
                runState = nextState,
                stateReason = obj.optString("state_reason", ""),
                stateSeq = obj.optLong("state_seq", seq),
                reviewKind = nextReview.reviewKind,
                reviewTargetSeq = nextReview.reviewTargetSeq
            )
        }
    }

    fun enqueueServerPrompt(
        wtPid: Long,
        conversationId: String,
        text: String,
        id: String,
        hostTag: HostTag
    ): List<QueuedPrompt> {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("pid", wtPid)
            put("conversation_id", conversationId)
            put("text", text)
            if (id.isNotBlank()) put("id", id)
        }
        val raw = postJson("$base/api/agy/queue", payload, hostTag)
        return AgyJsonParser.parseQueuedPrompts(JSONObject(raw).optJSONArray("queued_prompts"))
    }

    fun steerServerQueueItem(
        wtPid: Long,
        conversationId: String,
        id: String,
        text: String = "",
        hostTag: HostTag
    ): List<QueuedPrompt> {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("pid", wtPid)
            put("conversation_id", conversationId)
            put("id", id)
            if (text.isNotBlank()) put("text", text)
            put("steer_now", true)
        }
        val raw = putJson("$base/api/agy/queue", payload, hostTag)
        return AgyJsonParser.parseQueuedPrompts(JSONObject(raw).optJSONArray("queued_prompts"))
    }

    fun removeServerQueueItem(
        wtPid: Long,
        conversationId: String,
        id: String,
        hostTag: HostTag
    ): List<QueuedPrompt> {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("pid", wtPid)
            put("conversation_id", conversationId)
            put("id", id)
        }
        val raw = deleteJson("$base/api/agy/queue", payload, hostTag)
        return AgyJsonParser.parseQueuedPrompts(JSONObject(raw).optJSONArray("queued_prompts"))
    }

    fun clearServerQueue(
        wtPid: Long,
        conversationId: String,
        hostTag: HostTag
    ): List<QueuedPrompt> {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("pid", wtPid)
            put("conversation_id", conversationId)
            put("clear_all", true)
        }
        val raw = deleteJson("$base/api/agy/queue", payload, hostTag)
        return AgyJsonParser.parseQueuedPrompts(JSONObject(raw).optJSONArray("queued_prompts"))
    }

    fun closeTab(wtPid: Long, hostTag: HostTag) {
        val base = requireBaseUrl()
        val req = newReq("$base/api/sessions?pid=$wtPid", hostTag).delete().build()
        client.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful && resp.code != 204) {
                throw IOException("关闭失败 HTTP ${resp.code}")
            }
        }
    }

    fun sendControl(wtPid: Long, conversationId: String, control: String, hostTag: HostTag) {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("pid", wtPid)
            put("conversation_id", conversationId)
            put("control", control)
        }
        postJson("$base/api/agy/send", payload, hostTag)
    }

    fun submitQuestionAnswers(
        wtPid: Long,
        conversationId: String,
        answers: List<AgyAnswerItem>,
        hostTag: HostTag,
        questionHash: String = ""
    ) {
        val base = requireBaseUrl()
        val arr = JSONArray()
        for (a in answers) {
            val idxArr = JSONArray()
            a.selectedIndices.forEach { idxArr.put(it) }
            arr.put(
                JSONObject().apply {
                    put("selected_indices", idxArr)
                    put("use_other", a.useOther)
                    put("other_text", a.otherText)
                }
            )
        }
        val payload = JSONObject().apply {
            put("pid", wtPid)
            put("conversation_id", conversationId)
            put("answers", arr)
            if (questionHash.isNotBlank()) put("question_hash", questionHash)
        }
        postJson("$base/api/agy/answer", payload, hostTag)
    }

    fun fetchPendingAuthPrompt(wtPid: Long, hostTag: HostTag): PendingAuthPrompt? {
        if (wtPid <= 0L) return null
        val base = requireBaseUrl()
        val pollClient = client.newBuilder()
            .callTimeout(5, TimeUnit.SECONDS)
            .build()
        val req = newReq("$base/api/agy/auth/pending?pid=$wtPid", hostTag).get().build()
        pollClient.newCall(req).execute().use { resp ->
            val bodyStr = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) return null
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}")
            }
            val obj = runCatching { JSONObject(bodyStr) }.getOrNull() ?: return null
            return AgyJsonParser.parsePendingAuthPrompt(obj.optJSONObject("pending_auth_prompt"))
        }
    }

    fun submitAuthPrompt(
        promptId: String,
        wtPid: Long,
        manualMode: Boolean,
        confirmEchoOn: Boolean,
        values: Map<String, String>,
        hostTag: HostTag
    ): AuthSubmitResult {
        val base = requireBaseUrl()
        val authClient = client.newBuilder()
            .callTimeout(15, TimeUnit.SECONDS)
            .build()
        val valsObj = JSONObject()
        for ((k, v) in values) {
            valsObj.put(k, v)
        }
        val payload = JSONObject().apply {
            if (promptId.isNotBlank()) put("prompt_id", promptId)
            put("wt_pid", wtPid)
            put("manual_mode", manualMode)
            put("confirm_echo_on", confirmEchoOn)
            put("values", valsObj)
        }
        val body = payload.toString().toRequestBody(jsonMedia)
        val req = newReq("$base/api/agy/auth/submit", hostTag).post(body).build()
        authClient.newCall(req).execute().use { resp ->
            val respText = resp.body?.string().orEmpty()
            val obj = runCatching { JSONObject(respText) }.getOrNull()
            if (resp.isSuccessful) {
                return AuthSubmitResult(ok = true, httpCode = resp.code)
            }
            val parsedCode = obj?.optString("code", "").orEmpty()
            val mappedCode = when {
                parsedCode.isNotBlank() -> parsedCode
                resp.code == 404 || resp.code == 405 -> "unsupported"
                resp.code == 410 -> "expired"
                else -> "error"
            }
            val mappedErr = when (mappedCode) {
                "unsupported" -> "当前电脑端版本暂不支持安全凭据直传，请先升级电脑端"
                "expired" -> "认证提示已过期或已完成"
                else -> obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" }
            }
            return AuthSubmitResult(
                ok = false,
                code = mappedCode,
                error = mappedErr,
                httpCode = resp.code
            )
        }
    }

    fun cancelAuthPrompt(
        promptId: String,
        wtPid: Long,
        sendCtrlC: Boolean,
        hostTag: HostTag
    ) {
        val base = requireBaseUrl()
        val authClient = client.newBuilder()
            .callTimeout(8, TimeUnit.SECONDS)
            .build()
        val payload = JSONObject().apply {
            if (promptId.isNotBlank()) put("prompt_id", promptId)
            put("wt_pid", wtPid)
            put("send_ctrl_c", sendCtrlC)
        }
        val body = payload.toString().toRequestBody(jsonMedia)
        val req = newReq("$base/api/agy/auth/cancel", hostTag).post(body).build()
        authClient.newCall(req).execute().use { _ -> }
    }

    fun forwardOAuthCallback(
        promptId: String,
        wtPid: Long,
        callbackUrl: String,
        hostTag: HostTag
    ): OAuthCallbackResult {
        val base = requireBaseUrl()
        val authClient = client.newBuilder()
            .callTimeout(15, TimeUnit.SECONDS)
            .build()
        val payload = JSONObject().apply {
            put("prompt_id", promptId)
            put("wt_pid", wtPid)
            put("callback_url", callbackUrl)
        }
        val body = payload.toString().toRequestBody(jsonMedia)
        val req = newReq("$base/api/agy/auth/oauth-callback", hostTag).post(body).build()
        authClient.newCall(req).execute().use { resp ->
            val respText = resp.body?.string().orEmpty()
            val obj = runCatching { JSONObject(respText) }.getOrNull()
            if (resp.isSuccessful) {
                return OAuthCallbackResult(
                    ok = true,
                    httpStatus = obj?.optInt("http_status", resp.code) ?: resp.code,
                    message = obj?.optString("message", "本地 OAuth 回调已送达").orEmpty()
                )
            }
            val parsedCode = obj?.optString("code", "").orEmpty()
            val mappedCode = when {
                parsedCode.isNotBlank() -> parsedCode
                resp.code == 404 || resp.code == 405 -> "unsupported"
                resp.code == 410 -> "expired"
                else -> "error"
            }
            val mappedErr = when (mappedCode) {
                "unsupported" -> "当前电脑端版本暂不支持远程 OAuth 回调转发，请先升级电脑端"
                "expired" -> "授权提示已过期或已完成，请重新发起登录"
                else -> obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" }
            }
            return OAuthCallbackResult(
                ok = false,
                code = mappedCode,
                httpStatus = resp.code,
                error = mappedErr
            )
        }
    }

    fun createNewSession(cwd: String, command: String = "", args: String = "", hostTag: HostTag): Long {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("cwd", cwd)
            if (command.isNotBlank()) put("command", command)
            if (args.isNotBlank()) put("args", args)
        }
        val resp = postJson("$base/api/agy/new", payload, hostTag)
        return JSONObject(resp).optLong("wt_pid", 0)
    }

    fun resumeConversation(
        conversationId: String,
        cwd: String,
        command: String = "",
        args: String = "",
        fallbackCommand: String = "",
        fallbackArgs: String = "",
        saveAsDefault: Boolean = false,
        clearDefault: Boolean = false,
        hostTag: HostTag
    ): ResumeConversationResult {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("conversation_id", conversationId)
            put("cwd", cwd)
            put("command", command)
            put("args", args)
            if (fallbackCommand.isNotBlank()) put("fallback_command", fallbackCommand)
            if (fallbackArgs.isNotBlank()) put("fallback_args", fallbackArgs)
            if (clearDefault) {
                put("clear_default", true)
            } else if (saveAsDefault) {
                put("save_as_default", true)
            }
        }
        val resp = postJson("$base/api/agy/resume", payload, hostTag)
        val result = AgyJsonParser.parseResumeConversationResult(resp)
        val resolvedCid = result.conversationId.trim().ifBlank { conversationId.trim() }
        if (resolvedCid.isNotEmpty() && isHostTagCurrent(hostTag)) {
            putCachedResumeMeta(hostTag.hostId, resolvedCid, result.resumeMeta())
            val reqCanon = canonicalResumeMetaConvId(conversationId)
            val resCanon = canonicalResumeMetaConvId(resolvedCid)
            if (reqCanon.isNotEmpty() && reqCanon != resCanon) {
                putCachedResumeMeta(hostTag.hostId, reqCanon, result.resumeMeta())
            }
        }
        return result
    }

    fun bindConversation(wtPid: Long, conversationId: String, hostTag: HostTag) {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("pid", wtPid)
            put("conversation_id", conversationId)
        }
        postJson("$base/api/agy/bind", payload, hostTag)
    }

    fun updateConversationTitle(
        conversationId: String,
        title: String = "",
        mode: String = "",
        hostTag: HostTag
    ): String {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("conversation_id", conversationId)
            if (title.isNotEmpty()) put("title", title)
            if (mode.isNotEmpty()) put("mode", mode)
        }
        val resp = postJson("$base/api/agy/title", payload, hostTag)
        return JSONObject(resp).optString("title", title)
    }

    fun getAutoRetryConfig(hostTag: HostTag): AutoRetryConfig {
        val base = requireBaseUrl()
        val req = newReq("$base/api/agy/auto-retry/config", hostTag).get().build()
        client.newCall(req).execute().use { resp ->
            val body = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) {
                throw IOException("当前电脑端版本暂不支持在线配置自动续跑，请先升级电脑端")
            }
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${body.take(160)}")
            }
            return parseAutoRetryConfig(body)
        }
    }

    fun updateAutoRetryConfig(
        enabled: Boolean? = null,
        maxAttempts: Int? = null,
        baseDelaySec: Int? = null,
        cooldownSec: Int? = null,
        prompt: String? = null,
        hostTag: HostTag
    ): AutoRetryConfig {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            if (enabled != null) put("enabled", enabled)
            if (maxAttempts != null) put("max_attempts", maxAttempts)
            if (baseDelaySec != null) put("base_delay_sec", baseDelaySec)
            if (cooldownSec != null) put("cooldown_sec", cooldownSec)
            if (prompt != null) put("prompt", prompt)
        }
        val req = newReq("$base/api/agy/auto-retry/config", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { resp ->
            val body = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) {
                throw IOException("当前电脑端版本暂不支持在线配置自动续跑，请先升级电脑端")
            }
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${body.take(160)}")
            }
            return parseAutoRetryConfig(body)
        }
    }

    private fun parseAutoRetryConfig(body: String): AutoRetryConfig {
        val o = JSONObject(body)
        return AutoRetryConfig(
            enabled = o.optBoolean("enabled", true),
            maxAttempts = o.optInt("max_attempts", 3),
            baseDelaySec = o.optInt("base_delay_sec", 10),
            cooldownSec = o.optInt("cooldown_sec", 15),
            prompt = o.optString("prompt", "继续").ifBlank { "继续" },
            envForcedOff = o.optBoolean("env_forced_off", false)
        )
    }

    fun uploadDiagLog(
        report: String,
        device: String = "",
        version: String = "",
        reason: String = "manual_upload",
        hostTag: HostTag
    ) {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("report", report)
            if (device.isNotBlank()) put("device", device)
            if (version.isNotBlank()) put("version", version)
            if (reason.isNotBlank()) put("reason", reason)
        }
        postJson("$base/api/diag/log", payload, hostTag)
    }

    fun openDiagWebSocket(
        device: String,
        version: String,
        listener: WebSocketListener,
        hostTag: HostTag
    ): WebSocket {
        val base = requireBaseUrl()
        val wsBase = when {
            base.startsWith("https://") -> "wss://" + base.removePrefix("https://")
            base.startsWith("http://") -> "ws://" + base.removePrefix("http://")
            else -> base
        }
        val devEnc = URLEncoder.encode(device, "UTF-8")
        val verEnc = URLEncoder.encode(version, "UTF-8")
        val req = newReq("$wsBase/ws/diag/agent?device=$devEnc&version=$verEnc", hostTag).build()
        return client.newWebSocket(req, listener)
    }

    fun openChatWebSocket(
        conversationId: String,
        wtPid: Long,
        limit: Int = 25,
        listener: WebSocketListener,
        hostTag: HostTag
    ): WebSocket {
        val base = requireBaseUrl()
        val wsBase = when {
            base.startsWith("https://") -> "wss://" + base.removePrefix("https://")
            base.startsWith("http://") -> "ws://" + base.removePrefix("http://")
            else -> base
        }
        val qs = buildQuery(conversationId, wtPid, limit, 0)
        val req = newReq("$wsBase/ws/agy/chat?$qs", hostTag).build()
        return client.newWebSocket(req, listener)
    }

    fun uploadImage(
        bytes: ByteArray,
        fileName: String,
        mimeType: String,
        hostTag: HostTag
    ): UploadedImageResult {
        val base = requireBaseUrl()
        val mediaType = (mimeType.ifBlank { "image/png" }).toMediaType()
        val safeName = fileName.ifBlank { "image.png" }
        val multipart = MultipartBody.Builder()
            .setType(MultipartBody.FORM)
            .addFormDataPart("file", safeName, bytes.toRequestBody(mediaType))
            .build()
        val uploadClient = client.newBuilder()
            .writeTimeout(60, TimeUnit.SECONDS)
            .readTimeout(60, TimeUnit.SECONDS)
            .build()
        val req = newReq("$base/api/agy/upload", hostTag)
            .post(multipart)
            .build()
        uploadClient.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("上传图片失败 (HTTP ${resp.code}): ${raw.take(160)}")
            }
            val obj = JSONObject(raw)
            val path = obj.optString("path").trim()
            if (!obj.optBoolean("ok", false) || path.isEmpty()) {
                throw IOException("服务端未返回有效图片路径")
            }
            return UploadedImageResult(
                path = path,
                name = obj.optString("name", safeName),
                size = obj.optLong("size", bytes.size.toLong()),
                mime = obj.optString("mime", mimeType)
            )
        }
    }

    fun fetchSlashCommands(
        provider: String = "agy",
        cwd: String = "",
        refresh: Boolean = false,
        hostTag: HostTag
    ): List<AgySlashCommand> {
        val base = requireBaseUrl()
        val parts = mutableListOf<String>()
        if (provider.isNotBlank()) {
            parts.add("provider=${URLEncoder.encode(provider, "UTF-8")}")
        }
        if (cwd.isNotBlank()) {
            parts.add("cwd=${URLEncoder.encode(cwd, "UTF-8")}")
        }
        if (refresh) {
            parts.add("refresh=1")
        }
        val qs = if (parts.isEmpty()) "" else "?" + parts.joinToString("&")
        val req = newReq("$base/api/agy/commands$qs", hostTag).get().build()
        client.newCall(req).execute().use { resp ->
            val body = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${body.take(160)}")
            }
            return AgyJsonParser.parseSlashCommands(body)
        }
    }

    fun fetchSoundPacks(
        refresh: Boolean = false,
        hostTag: HostTag
    ): AgySoundPacksPayload {
        val base = requireBaseUrl()
        val qs = if (refresh) "?refresh=1" else ""
        val req = newReq("$base/api/agy/sound-packs$qs", hostTag).get().build()
        client.newCall(req).execute().use { resp ->
            val body = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${body.take(160)}")
            }
            return AgyJsonParser.parseSoundPacks(body)
        }
    }

    fun downloadSoundFile(
        pack: String,
        file: String,
        hostTag: HostTag
    ): ByteArray {
        val base = requireBaseUrl()
        val qs = "pack=${URLEncoder.encode(pack, "UTF-8")}&file=${URLEncoder.encode(file, "UTF-8")}"
        val req = newReq("$base/api/agy/sound-file?$qs", hostTag).get().build()
        client.newCall(req).execute().use { resp ->
            val maxBytes = 2 * 1024 * 1024
            if (!resp.isSuccessful) {
                val errPreview = runCatching { resp.peekBody(256).string() }.getOrDefault("").take(120)
                throw IOException("HTTP ${resp.code}: $errPreview")
            }
            val body = resp.body ?: throw IOException("空音频响应")
            val contentLen = body.contentLength()
            if (contentLen > maxBytes) {
                throw IOException("音频文件超过 2MB 上限")
            }
            val out = java.io.ByteArrayOutputStream()
            val buf = ByteArray(8192)
            body.byteStream().use { ins ->
                while (true) {
                    val n = ins.read(buf)
                    if (n <= 0) break
                    if (out.size() + n > maxBytes) {
                        throw IOException("音频文件超过 2MB 上限")
                    }
                    out.write(buf, 0, n)
                }
            }
            val bytes = out.toByteArray()
            if (bytes.isEmpty()) throw IOException("音频文件为空")
            return bytes
        }
    }

    fun triggerServerUpgrade(
        manual: Boolean,
        hostTag: HostTag,
        channel: String = ""
    ): ServerUpgradeTriggerResult {
        val base = requireBaseUrl()
        val body = JSONObject().apply {
            put("manual", manual)
            val cleanChannel = channel.trim().lowercase(java.util.Locale.ROOT)
            if (cleanChannel == UpdateChannelLogic.CHANNEL_BETA || cleanChannel == UpdateChannelLogic.CHANNEL_STABLE) {
                put("channel", cleanChannel)
            }
        }
        val req = newReq("$base/api/server/upgrade", hostTag)
            .post(body.toString().toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) {
                return ServerUpgradeTriggerResult(
                    ok = false,
                    status = "unsupported",
                    error = "旧版服务端不支持远程自动升级",
                    httpCode = resp.code
                )
            }
            if (resp.code == 409) {
                return ServerUpgradeTriggerResult(
                    ok = false,
                    status = "locked_by_env",
                    error = "该电脑已由环境变量锁定更新通道，无法远程修改",
                    httpCode = resp.code
                )
            }
            if (!resp.isSuccessful) {
                val parsedErr = runCatching { JSONObject(raw).optString("error", "") }.getOrDefault("")
                return ServerUpgradeTriggerResult(
                    ok = false,
                    status = "http_error",
                    error = parsedErr.ifBlank { "请求电脑端升级失败，请稍后重试" },
                    httpCode = resp.code
                )
            }
            return try {
                val obj = JSONObject(raw)
                ServerUpgradeTriggerResult(
                    ok = obj.optBoolean("ok", false),
                    status = obj.optString("status", "").ifBlank { if (obj.optBoolean("ok", false)) "started" else "failed" },
                    currentVersion = obj.optString("current_version", ""),
                    targetVersion = obj.optString("target_version", ""),
                    error = obj.optString("error", ""),
                    httpCode = resp.code
                )
            } catch (_: Throwable) {
                ServerUpgradeTriggerResult(
                    ok = false,
                    status = "failed",
                    error = "服务端升级响应格式异常",
                    httpCode = resp.code
                )
            }
        }
    }

    fun getServerUpdateChannel(hostTag: HostTag): ServerUpdateChannelResult {
        val base = requireBaseUrl()
        val req = newReq("$base/api/server/update-channel", hostTag).get().build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) {
                return ServerUpdateChannelResult(
                    ok = false,
                    unsupported = true,
                    error = "该电脑服务端版本较旧暂不支持通道同步，请先升级电脑端",
                    httpCode = resp.code
                )
            }
            if (!resp.isSuccessful) {
                return ServerUpdateChannelResult(
                    ok = false,
                    error = "无法获取电脑端更新通道状态，请稍后重试",
                    httpCode = resp.code
                )
            }
            return parseServerUpdateChannelJson(raw, resp.code)
        }
    }

    fun setServerUpdateChannel(
        channel: String,
        triggerCheck: Boolean = true,
        source: String = "mobile_sync",
        deviceLabel: String = "Android",
        hostTag: HostTag
    ): ServerUpdateChannelResult {
        val base = requireBaseUrl()
        val cleanChannel = UpdateChannelLogic.normalizeChannel(channel)
        val cleanSource = when (source.trim().lowercase(java.util.Locale.ROOT)) {
            "mobile_sync", "web_ui", "cli" -> source.trim().lowercase(java.util.Locale.ROOT)
            else -> "mobile_sync"
        }
        val cleanLabel = deviceLabel.filter { !it.isISOControl() }.trim().take(32).ifBlank { "Android" }
        val body = JSONObject().apply {
            put("channel", cleanChannel)
            put("trigger_check", triggerCheck)
            put("source", cleanSource)
            put("device_label", cleanLabel)
        }
        val req = newReq("$base/api/server/update-channel", hostTag)
            .post(body.toString().toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) {
                return ServerUpdateChannelResult(
                    ok = false,
                    unsupported = true,
                    error = "该电脑服务端版本较旧暂不支持通道同步，请先升级电脑端",
                    httpCode = resp.code
                )
            }
            if (resp.code == 409) {
                val obj = runCatching { JSONObject(raw) }.getOrNull()
                val curChannel = UpdateChannelLogic.normalizeChannel(obj?.optString("channel", "stable"))
                return ServerUpdateChannelResult(
                    ok = false,
                    channel = curChannel,
                    persistedChannel = curChannel,
                    lockedByEnv = true,
                    errorCode = obj?.optString("code", "").orEmpty().ifBlank { "channel_locked_by_env" },
                    error = "该电脑已由环境变量锁定更新通道，无法远程修改",
                    httpCode = resp.code
                )
            }
            if (resp.code == 403) {
                return ServerUpdateChannelResult(
                    ok = false,
                    error = "当前连接无权修改电脑端更新通道",
                    httpCode = resp.code
                )
            }
            if (!resp.isSuccessful) {
                return ServerUpdateChannelResult(
                    ok = false,
                    error = "同步电脑端更新通道失败，请稍后重试",
                    httpCode = resp.code
                )
            }
            return parseServerUpdateChannelJson(raw, resp.code)
        }
    }

    private fun parseServerUpdateChannelJson(raw: String, httpCode: Int): ServerUpdateChannelResult {
        return try {
            val obj = JSONObject(raw)
            val ch = UpdateChannelLogic.normalizeChannel(obj.optString("channel", "stable"))
            val persisted = UpdateChannelLogic.normalizeChannel(
                obj.optString("persisted_channel", ch).ifBlank { ch }
            )
            ServerUpdateChannelResult(
                ok = obj.optBoolean("ok", true),
                channel = ch,
                persistedChannel = persisted,
                lockedByEnv = obj.optBoolean("locked_by_env", false),
                changed = obj.optBoolean("changed", false),
                checkTriggered = obj.optBoolean("check_triggered", false),
                updatedAt = obj.optString("updated_at", ""),
                updatedBy = obj.optString("updated_by", ""),
                currentVersion = obj.optString("current_version", ""),
                autoUpdateEnabled = obj.optBoolean("auto_update_enabled", true),
                errorCode = obj.optString("code", ""),
                error = obj.optString("error", ""),
                httpCode = httpCode
            )
        } catch (_: Throwable) {
            ServerUpdateChannelResult(
                ok = false,
                error = "电脑端通道状态响应格式异常",
                httpCode = httpCode
            )
        }
    }

    // ── AStudio Remote Control APIs ───────────────────────────────────────────

    fun fetchAStudioStatus(
        refresh: Boolean = false,
        hostTag: HostTag = hostTagProvider()
    ): AStudioStatusSummary {
        val base = requireBaseUrl()
        val qs = if (refresh) "?refresh=1" else ""
        val req = newReq("$base/api/astudio/status$qs", hostTag).get().build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${raw.take(200)}")
            }
            return AgyJsonParser.parseAStudioStatus(raw)
        }
    }

    fun createAStudioWechatQR(hostTag: HostTag = hostTagProvider()): AStudioWechatQRResult {
        val base = requireBaseUrl()
        val raw = postJson("$base/api/astudio/qr-code", JSONObject(), hostTag)
        return AgyJsonParser.parseAStudioWechatQR(raw)
    }

    fun pollAStudioWechatQR(
        fd: String,
        accountId: String = "",
        hostTag: HostTag = hostTagProvider()
    ): AStudioWechatPollResult {
        val base = requireBaseUrl()
        val body = JSONObject().apply {
            put("fd", fd)
            if (accountId.isNotBlank()) put("account_id", accountId)
        }
        val raw = postJson("$base/api/astudio/qr-poll", body, hostTag)
        return AgyJsonParser.parseAStudioWechatPoll(raw)
    }

    fun selectAStudioDevice(
        deviceId: String = "",
        remoteUrl: String = "",
        name: String = "",
        hostTag: HostTag = hostTagProvider()
    ): String {
        val base = requireBaseUrl()
        val body = JSONObject().apply {
            if (deviceId.isNotBlank()) put("device_id", deviceId)
            if (remoteUrl.isNotBlank()) put("remote_url", remoteUrl)
            if (name.isNotBlank()) put("name", name)
        }
        val raw = postJson("$base/api/astudio/select-device", body, hostTag)
        return JSONObject(raw).optString("target_device_id", "")
    }

    fun fetchAStudioModels(
        conversationId: String = "",
        hostTag: HostTag = hostTagProvider()
    ): AStudioModelsPayload {
        val base = requireBaseUrl()
        val qs = if (conversationId.isNotBlank()) {
            "?conversation_id=${URLEncoder.encode(conversationId, "UTF-8")}"
        } else ""
        val req = newReq("$base/api/astudio/models$qs", hostTag).get().build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${raw.take(200)}")
            }
            return AgyJsonParser.parseAStudioModels(raw)
        }
    }

    fun updateAStudioSettings(
        conversationId: String = "",
        modelId: String = "",
        reasoningEffort: String = "",
        permissionMode: String = "",
        hostTag: HostTag = hostTagProvider()
    ) {
        val base = requireBaseUrl()
        val body = JSONObject().apply {
            if (conversationId.isNotBlank()) put("conversation_id", conversationId)
            if (modelId.isNotBlank()) put("model_id", modelId)
            if (reasoningEffort.isNotBlank()) put("reasoning_effort", reasoningEffort)
            if (permissionMode.isNotBlank()) put("permission_mode", permissionMode)
        }
        postJson("$base/api/astudio/settings", body, hostTag)
    }

    fun createAStudioSession(
        text: String,
        projectId: String = "",
        modelId: String = "",
        reasoningEffort: String = "",
        permissionMode: String = "",
        roleId: String = "",
        extraConstraints: String = "",
        hostTag: HostTag = hostTagProvider()
    ): AStudioCreateResult {
        val base = requireBaseUrl()
        val body = JSONObject().apply {
            put("text", text)
            if (projectId.isNotBlank()) put("project_id", projectId)
            if (modelId.isNotBlank()) put("model_id", modelId)
            if (reasoningEffort.isNotBlank()) put("reasoning_effort", reasoningEffort)
            if (permissionMode.isNotBlank()) put("permission_mode", permissionMode)
            if (roleId.isNotBlank()) put("role_id", roleId)
            if (extraConstraints.isNotBlank()) put("extra_constraints", extraConstraints)
        }
        val raw = postJson("$base/api/astudio/new", body, hostTag)
        return AgyJsonParser.parseAStudioCreateResult(raw)
    }

    fun logoutAStudio(hostTag: HostTag = hostTagProvider()) {
        val base = requireBaseUrl()
        postJson("$base/api/astudio/logout", JSONObject(), hostTag)
    }

    fun launchAStudioApp(hostTag: HostTag = hostTagProvider()) {
        val base = requireBaseUrl()
        postJson("$base/api/astudio/launch", JSONObject(), hostTag)
    }

    private fun postJson(url: String, body: JSONObject, hostTag: HostTag): String {
        val req = newReq(url, hostTag)
            .post(body.toString().toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${raw.take(200)}")
            }
            return raw
        }
    }

    private fun putJson(url: String, body: JSONObject, hostTag: HostTag): String {
        val req = newReq(url, hostTag)
            .put(body.toString().toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${raw.take(200)}")
            }
            return raw
        }
    }

    private fun deleteJson(url: String, body: JSONObject, hostTag: HostTag): String {
        val req = newReq(url, hostTag)
            .delete(body.toString().toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${raw.take(200)}")
            }
            return raw
        }
    }

    private fun buildQuery(
        conversationId: String,
        wtPid: Long,
        limit: Int = 0,
        beforeSeq: Int = 0,
        includeSeq: Int = 0,
        aroundSeq: Int = 0,
        afterSeq: Long? = null,
        afterId: String? = null
    ): String {
        val parts = mutableListOf<String>()
        if (conversationId.isNotBlank()) {
            parts.add("conversation_id=${URLEncoder.encode(conversationId, "UTF-8")}")
        }
        if (wtPid > 0) {
            parts.add("pid=$wtPid")
        }
        if (limit > 0) {
            parts.add("limit=$limit")
        }
        if (beforeSeq > 0) {
            parts.add("before_seq=$beforeSeq")
        } else if (aroundSeq > 0) {
            parts.add("around_seq=$aroundSeq")
        } else if (includeSeq > 0) {
            parts.add("include_seq=$includeSeq")
        } else if (afterSeq != null && afterSeq >= 0L) {
            parts.add("after_seq=$afterSeq")
            val cleanAfterId = afterId?.trim().orEmpty()
            if (cleanAfterId.isNotEmpty()) {
                parts.add("after_id=${URLEncoder.encode(cleanAfterId, "UTF-8")}")
            }
        }
        return parts.joinToString("&")
    }

    fun fetchVoiceStatus(hostTag: HostTag = hostTagProvider()): VoiceConciergeStatus {
        val base = requireBaseUrl()
        val req = newReq("$base/api/voice/status", hostTag).get().build()
        val raw = client.newCall(req).execute().use { resp ->
            val body = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${body.take(200)}")
            }
            body
        }
        return VoiceRuleJsonParser.parseVoiceStatusJson(raw)
    }

    private val polishClient: OkHttpClient by lazy {
        client.newBuilder()
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(28, TimeUnit.SECONDS)
            .writeTimeout(12, TimeUnit.SECONDS)
            .callTimeout(30, TimeUnit.SECONDS)
            .build()
    }

    /**
     * `POST /api/voice/polish` — zero-tool text refinement for chat composer (30s client ceiling
     * with headroom above server's 24s upstream timeout, truly cancellable).
     */
    suspend fun polishDraftText(
        rawText: String,
        wtPid: Long,
        conversationId: String,
        style: String = "structured",
        currentDraft: String = "",
        hostTag: HostTag = hostTagProvider()
    ): VoicePolishFetchResult {
        val base = try {
            requireBaseUrl()
        } catch (t: Throwable) {
            return VoicePolishFetchResult.Err(0, "disconnected", t.message ?: "未连接主机")
        }
        val startedMs = android.os.SystemClock.elapsedRealtime()
        val payload = JSONObject().apply {
            put("raw_text", rawText)
            if (wtPid > 0L) put("wt_pid", wtPid)
            if (conversationId.isNotBlank()) put("conversation_id", conversationId)
            put("style", style.ifBlank { "structured" })
            if (currentDraft.isNotBlank()) put("current_draft", currentDraft)
        }
        val req = newReq("$base/api/voice/polish", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        val call = polishClient.newCall(req)
        return suspendCancellableCoroutine { cont ->
            cont.invokeOnCancellation { runCatching { call.cancel() } }
            call.enqueue(object : Callback {
                override fun onFailure(call: Call, e: IOException) {
                    if (!cont.isActive) return
                    if (e is HostSwitchingException) {
                        cont.resumeWithException(e)
                        return
                    }
                    val wallMs = android.os.SystemClock.elapsedRealtime() - startedMs
                    val isTimeout = e is java.io.InterruptedIOException
                    val code = if (isTimeout) "client_timeout" else "network_error"
                    DiagLogStore.log(
                        "Voice",
                        "polish fail code=$code wall=${wallMs}ms pid=$wtPid style=$style err=${e.javaClass.simpleName}:${e.message?.take(80)}"
                    )
                    cont.resume(
                        VoicePolishFetchResult.Err(
                            httpCode = 0,
                            code = code,
                            message = e.message?.take(120) ?: "网络连接异常"
                        )
                    )
                }

                override fun onResponse(call: Call, response: Response) {
                    val wallMs = android.os.SystemClock.elapsedRealtime() - startedMs
                    val result = try {
                        response.use { resp ->
                            val raw = resp.body?.string().orEmpty()
                            val obj = runCatching { JSONObject(raw) }.getOrNull()
                            if (!resp.isSuccessful || obj == null || !obj.optBoolean("ok", true)) {
                                val errCode = obj?.optString("code", "").orEmpty()
                                val errMsg = obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" }
                                DiagLogStore.log(
                                    "Voice",
                                    "polish err http=${resp.code} code=$errCode wall=${wallMs}ms pid=$wtPid style=$style"
                                )
                                VoicePolishFetchResult.Err(
                                    httpCode = resp.code,
                                    code = errCode,
                                    message = errMsg,
                                    retryAfterSec = obj?.optInt("retry_after_sec", 0) ?: 0
                                )
                            } else {
                                val terms = mutableListOf<String>()
                                val arr = obj.optJSONArray("corrected_terms")
                                if (arr != null) {
                                    for (i in 0 until arr.length()) {
                                        val s = arr.optString(i, "").trim()
                                        if (s.isNotEmpty()) terms.add(s)
                                    }
                                }
                                val srvMs = obj.optLong("latency_ms", 0L)
                                val model = obj.optString("model", "")
                                DiagLogStore.log(
                                    "Voice",
                                    "polish ok http=200 wall=${wallMs}ms server=${srvMs}ms model=$model pid=$wtPid style=$style"
                                )
                                VoicePolishFetchResult.Ok(
                                    polishedText = obj.optString("polished_text", "").trim(),
                                    style = obj.optString("style", style),
                                    correctedTerms = terms,
                                    latencyMs = srvMs,
                                    model = model
                                )
                            }
                        }
                    } catch (e: HostSwitchingException) {
                        if (cont.isActive) cont.resumeWithException(e)
                        return
                    } catch (e: java.io.InterruptedIOException) {
                        DiagLogStore.log(
                            "Voice",
                            "polish body_timeout wall=${wallMs}ms err=${e.javaClass.simpleName}:${e.message?.take(80)}"
                        )
                        VoicePolishFetchResult.Err(0, "client_timeout", e.message?.take(120) ?: "响应读取超时")
                    } catch (t: Throwable) {
                        DiagLogStore.log(
                            "Voice",
                            "polish parse_err wall=${wallMs}ms err=${t.javaClass.simpleName}:${t.message?.take(80)}"
                        )
                        VoicePolishFetchResult.Err(0, "parse_error", t.message?.take(120) ?: "解析响应失败")
                    }
                    if (cont.isActive) cont.resume(result)
                }
            })
        }
    }

    /**
     * `POST /api/voice/stt` — optional server STT proxy (<=5MiB, 15s timeout, truly cancellable).
     */
    suspend fun transcribeAudioViaServer(
        audioBytes: ByteArray,
        fileName: String = "dictation.wav",
        mimeType: String = "audio/wav",
        language: String = "zh",
        focusWtPid: Long = 0L,
        hostTag: HostTag = hostTagProvider()
    ): VoiceSttFetchResult {
        if (audioBytes.isEmpty()) {
            return VoiceSttFetchResult.Err(400, "empty_audio", "未采集到有效音频")
        }
        if (audioBytes.size > io.qzz.ifly.agychat.voice.VoiceWave2Logic.CLOUD_STT_MAX_BYTES) {
            return VoiceSttFetchResult.Err(413, "audio_too_large", "音频超出 5 MB 上限")
        }
        val base = try {
            requireBaseUrl()
        } catch (t: Throwable) {
            return VoiceSttFetchResult.Err(0, "disconnected", t.message ?: "未连接主机")
        }
        val mpBuilder = MultipartBody.Builder()
            .setType(MultipartBody.FORM)
            .addFormDataPart("audio", fileName, audioBytes.toRequestBody(mimeType.toMediaType()))
            .addFormDataPart("language", language.ifBlank { "zh" })
        if (focusWtPid > 0L) {
            mpBuilder.addFormDataPart("focus_wt_pid", focusWtPid.toString())
        }
        val sttClient = client.newBuilder()
            .connectTimeout(10, TimeUnit.SECONDS)
            .writeTimeout(15, TimeUnit.SECONDS)
            .readTimeout(25, TimeUnit.SECONDS)
            .callTimeout(28, TimeUnit.SECONDS)
            .build()
        val req = newReq("$base/api/voice/stt", hostTag)
            .post(mpBuilder.build())
            .build()
        val call = sttClient.newCall(req)
        return suspendCancellableCoroutine { cont ->
            cont.invokeOnCancellation { runCatching { call.cancel() } }
            call.enqueue(object : Callback {
                override fun onFailure(call: Call, e: IOException) {
                    if (!cont.isActive) return
                    if (e is HostSwitchingException) {
                        cont.resumeWithException(e)
                        return
                    }
                    val isTimeout = e is java.io.InterruptedIOException
                    cont.resume(
                        VoiceSttFetchResult.Err(
                            httpCode = if (isTimeout) 504 else 0,
                            code = if (isTimeout) "timeout" else "network_error",
                            message = if (isTimeout) "语音转写超时，请重试" else (e.message?.take(100) ?: "网络异常")
                        )
                    )
                }

                override fun onResponse(call: Call, response: Response) {
                    val result = try {
                        response.use { resp ->
                            val raw = resp.body?.string().orEmpty()
                            val obj = runCatching { JSONObject(raw) }.getOrNull()
                            if (!resp.isSuccessful || obj == null || !obj.optBoolean("ok", true)) {
                                VoiceSttFetchResult.Err(
                                    httpCode = resp.code,
                                    code = obj?.optString("code", "").orEmpty(),
                                    message = obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" }
                                )
                            } else {
                                VoiceSttFetchResult.Ok(
                                    text = obj.optString("text", "").trim(),
                                    language = obj.optString("language", language),
                                    latencyMs = obj.optLong("latency_ms", 0L)
                                )
                            }
                        }
                    } catch (e: HostSwitchingException) {
                        if (cont.isActive) cont.resumeWithException(e)
                        return
                    } catch (t: Throwable) {
                        VoiceSttFetchResult.Err(0, "parse_error", t.message?.take(100) ?: "转写结果解析失败")
                    }
                    if (cont.isActive) cont.resume(result)
                }
            })
        }
    }

    /**
     * `GET /api/voice/hotwords?focus_wt_pid=...&limit=50` — fetches dynamic project hotwords.
     */
    fun fetchVoiceHotwords(
        focusWtPid: Long = 0L,
        limit: Int = 50,
        hostTag: HostTag = hostTagProvider()
    ): VoiceHotwordsPayload? {
        val base = runCatching { requireBaseUrl() }.getOrNull() ?: return null
        val safeLimit = limit.coerceIn(1, 60)
        val qs = buildString {
            append("?limit=").append(safeLimit)
            if (focusWtPid > 0L) append("&focus_wt_pid=").append(focusWtPid)
        }
        val req = newReq("$base/api/voice/hotwords$qs", hostTag).get().build()
        val hwClient = client.newBuilder()
            .callTimeout(12, TimeUnit.SECONDS)
            .build()
        return hwClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) return@use null
            val obj = runCatching { JSONObject(resp.body?.string().orEmpty()) }.getOrNull() ?: return@use null
            if (!obj.optBoolean("ok", true)) return@use null
            val arr = obj.optJSONArray("hotwords") ?: JSONArray()
            val items = ArrayList<io.qzz.ifly.agychat.voice.VoiceWave2Logic.HotwordItem>(arr.length())
            for (i in 0 until arr.length()) {
                val ho = arr.optJSONObject(i) ?: continue
                val txt = ho.optString("text", "").trim()
                if (txt.isEmpty()) continue
                val score = ho.optDouble("score", 1.5).toFloat()
                items.add(io.qzz.ifly.agychat.voice.VoiceWave2Logic.HotwordItem(txt, score))
            }
            VoiceHotwordsPayload(
                versionHash = obj.optString("version_hash", "").trim(),
                ttlSec = obj.optInt("ttl_sec", 60),
                items = items
            )
        }
    }

    /**
     * `POST /api/agy/draft/undo` — consumes single-step 10m TTL server draft undo snapshot.
     */
    suspend fun undoSessionDraft(
        wtPid: Long,
        conversationId: String,
        hostTag: HostTag = hostTagProvider()
    ): DraftUndoFetchResult {
        val base = try {
            requireBaseUrl()
        } catch (t: Throwable) {
            return DraftUndoFetchResult.Err(t.message ?: "未连接主机")
        }
        val payload = JSONObject().apply {
            if (wtPid > 0L) put("pid", wtPid)
            if (conversationId.isNotBlank()) put("conversation_id", conversationId)
        }
        val undoClient = client.newBuilder()
            .callTimeout(8, TimeUnit.SECONDS)
            .build()
        val req = newReq("$base/api/agy/draft/undo", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        val call = undoClient.newCall(req)
        return suspendCancellableCoroutine { cont ->
            cont.invokeOnCancellation { runCatching { call.cancel() } }
            call.enqueue(object : Callback {
                override fun onFailure(call: Call, e: IOException) {
                    if (!cont.isActive) return
                    if (e is HostSwitchingException) {
                        cont.resumeWithException(e)
                        return
                    }
                    cont.resume(DraftUndoFetchResult.Err(e.message?.take(100) ?: "撤销草稿失败"))
                }

                override fun onResponse(call: Call, response: Response) {
                    val res = try {
                        response.use { resp ->
                            val raw = resp.body?.string().orEmpty()
                            val obj = runCatching { JSONObject(raw) }.getOrNull()
                            val code = obj?.optString("code", "").orEmpty()
                            if (resp.code == 404 || code == "no_undo_snapshot") {
                                DraftUndoFetchResult.NoUndoSnapshot
                            } else if (!resp.isSuccessful || obj == null || !obj.optBoolean("ok", true)) {
                                DraftUndoFetchResult.Err(obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" })
                            } else {
                                DraftUndoFetchResult.Ok(
                                    conversationId = obj.optString("conversation_id", conversationId),
                                    boundPid = obj.optLong("bound_pid", wtPid),
                                    draftText = obj.optString("draft_text", ""),
                                    draftChars = obj.optInt("draft_chars", 0),
                                    draftUpdatedAt = obj.optLong("draft_updated_at", System.currentTimeMillis())
                                )
                            }
                        }
                    } catch (e: HostSwitchingException) {
                        if (cont.isActive) cont.resumeWithException(e)
                        return
                    } catch (t: Throwable) {
                        DraftUndoFetchResult.Err(t.message?.take(100) ?: "撤销响应解析失败")
                    }
                    if (cont.isActive) cont.resume(res)
                }
            })
        }
    }

    fun fetchVoiceAgentProfiles(): List<VoiceAgentProfileInfo> {
        val tag = hostTagProvider()
        val base = requireBaseUrl()
        val req = newReq("$base/api/voice/agent-profiles", tag).get().build()
        val raw = client.newCall(req).execute().use { resp ->
            val body = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${body.take(200)}")
            }
            body
        }
        val arr = JSONObject(raw).optJSONArray("profiles") ?: JSONArray()
        val out = ArrayList<VoiceAgentProfileInfo>()
        for (i in 0 until arr.length()) {
            val o = arr.optJSONObject(i) ?: continue
            out.add(
                VoiceAgentProfileInfo(
                    source = o.optString("source", ""),
                    label = o.optString("label", ""),
                    apiFormat = o.optString("api_format", ""),
                    model = o.optString("model", ""),
                    provider = o.optString("provider", ""),
                    hostLabel = o.optString("host_label", ""),
                    available = o.optBoolean("available", false),
                    reason = o.optString("reason", "")
                )
            )
        }
        return out
    }

    fun importVoiceConfigFromAgent(source: String = "auto", provider: String = "", model: String = ""): VoiceConciergeStatus {
        val tag = hostTagProvider()
        val base = requireBaseUrl()
        val body = JSONObject().apply {
            if (source.isNotBlank()) put("source", source)
            if (provider.isNotBlank()) put("provider", provider)
            if (model.isNotBlank()) put("model", model)
        }
        val raw = postJson("$base/api/voice/import-agent", body, tag)
        val obj = JSONObject(raw)
        return VoiceConciergeStatus(
            enabled = obj.optBoolean("ok", false),
            apiBaseHost = obj.optString("api_base_host", ""),
            model = obj.optString("model", ""),
            apiFormat = obj.optString("api_format", "openai"),
            provider = obj.optString("provider", ""),
            noKey = false,
            activeSessions = 0,
            gatewayReachable = obj.optBoolean("gateway_reachable", true),
            hint = obj.optString("warning", "")
        )
    }

    fun saveVoiceExternalConfig(
        apiBase: String,
        model: String,
        apiKey: String,
        apiFormat: String = "openai",
        noKey: Boolean = false,
        hostTag: HostTag = hostTagProvider()
    ): VoiceConciergeStatus {
        val base = requireBaseUrl()
        val body = JSONObject().apply {
            put("api_base", apiBase.trim())
            put("model", model.trim())
            put("api_key", apiKey.trim())
            put("api_format", apiFormat.trim().ifBlank { "openai" })
            put("no_key", noKey)
        }
        val raw = postJson("$base/api/voice/config/external", body, hostTag)
        val obj = JSONObject(raw)
        return VoiceConciergeStatus(
            enabled = obj.optBoolean("enabled", obj.optBoolean("ok", false)),
            apiBaseHost = obj.optString("api_base_host", ""),
            model = obj.optString("model", ""),
            apiFormat = obj.optString("api_format", "openai"),
            provider = obj.optString("provider", "custom"),
            noKey = obj.optBoolean("no_key", noKey),
            activeSessions = 0,
            routeMode = obj.optString("route_mode", "external"),
            routeSource = obj.optString("route_source", "external"),
            hasKey = obj.optBoolean("has_key", !noKey),
            apiBaseDisplay = obj.optString("api_base_display", "")
        )
    }

    fun resetVoiceRouteToAuto(hostTag: HostTag = hostTagProvider()): VoiceConciergeStatus {
        val base = requireBaseUrl()
        val raw = postJson("$base/api/voice/config/reset-auto", JSONObject(), hostTag)
        val obj = JSONObject(raw)
        return VoiceConciergeStatus(
            enabled = obj.optBoolean("enabled", false),
            apiBaseHost = obj.optString("api_base_host", ""),
            model = obj.optString("model", ""),
            apiFormat = obj.optString("api_format", "openai"),
            provider = obj.optString("provider", ""),
            noKey = obj.optBoolean("no_key", false),
            activeSessions = 0,
            routeMode = obj.optString("route_mode", "auto"),
            routeSource = obj.optString("route_source", ""),
            hasKey = obj.optBoolean("has_key", false)
        )
    }

    fun resetVoiceSession(voiceSessionId: String) {
        val tag = hostTagProvider()
        val base = requireBaseUrl()
        val enc = URLEncoder.encode(voiceSessionId, "UTF-8")
        val req = newReq("$base/api/voice/session?id=$enc", tag).delete().build()
        client.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}")
            }
        }
    }

    fun confirmVoiceDispatch(
        voiceSessionId: String,
        dispatchId: String,
        expectedHash: String,
        enqueueIfBusy: Boolean = false,
        hostTag: HostTag = hostTagProvider()
    ): VoiceConfirmResult {
        val base = requireBaseUrl()
        val body = JSONObject().apply {
            put("voice_session_id", voiceSessionId)
            put("dispatch_id", dispatchId)
            put("expected_hash", expectedHash)
            put("enqueue_if_busy", enqueueIfBusy)
        }
        val raw = postJson("$base/api/voice/dispatch/confirm", body, hostTag)
        val obj = JSONObject(raw)
        return VoiceConfirmResult(
            ok = obj.optBoolean("ok", false),
            deliveryMode = obj.optString("delivery_mode", "direct"),
            targetWtPid = obj.optLong("target_wt_pid", 0L),
            targetState = obj.optString("target_state", "")
        )
    }

    /**
     * Notifies the PC server that a pending dispatch draft was cancelled by voice/UI so the
     * in-call RAM memory retains the cancelled requirement for subsequent follow-ups without loss.
     */
    fun cancelVoiceDispatch(
        voiceSessionId: String,
        dispatchId: String,
        reason: String = "",
        hostTag: HostTag = hostTagProvider()
    ) {
        val base = requireBaseUrl()
        val body = JSONObject().apply {
            put("voice_session_id", voiceSessionId)
            if (dispatchId.isNotBlank()) put("dispatch_id", dispatchId)
            if (reason.isNotBlank()) put("reason", reason.take(64))
        }
        val req = newReq("$base/api/voice/dispatch/cancel", hostTag)
            .post(body.toString().toRequestBody(jsonMedia))
            .build()
        val quickClient = client.newBuilder()
            .callTimeout(5, java.util.concurrent.TimeUnit.SECONDS)
            .build()
        quickClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}")
            }
        }
    }

    // =========================================================================
    // Voice Personal Rules & Behavior Overrides APIs (/api/voice/rules*)
    // =========================================================================

    private fun <T> executeVoiceRuleRequest(
        req: Request,
        parseSuccess: (String) -> T?
    ): VoiceRuleApiResult<T> {
        return try {
            client.newCall(req).execute().use { resp ->
                val raw = resp.body?.string().orEmpty()
                if (!resp.isSuccessful) {
                    return VoiceRuleJsonParser.parseRuleApiError(resp.code, raw)
                }
                val parsed = parseSuccess(raw)
                if (parsed == null) {
                    VoiceRuleApiResult.Error(resp.code, "invalid_response", "服务端返回数据格式无效")
                } else {
                    VoiceRuleApiResult.Success(parsed)
                }
            }
        } catch (e: HostSwitchingException) {
            throw e
        } catch (e: IOException) {
            VoiceRuleApiResult.Error(0, "network_error", e.message ?: "网络连接异常")
        }
    }

    fun fetchVoiceRules(
        hostTag: HostTag = hostTagProvider()
    ): VoiceRuleApiResult<VoiceRulesListResponse> {
        val base = try {
            requireBaseUrl()
        } catch (e: IOException) {
            return VoiceRuleApiResult.Error(0, "disconnected", e.message ?: "未连接主机")
        }
        val req = newReq("$base/api/voice/rules", hostTag).get().build()
        return executeVoiceRuleRequest(req) { raw ->
            VoiceRuleJsonParser.parseRulesListResponseJson(raw)
        }
    }

    fun createVoiceRule(
        content: String,
        enabled: Boolean? = null,
        category: String? = null,
        hostTag: HostTag = hostTagProvider()
    ): VoiceRuleApiResult<VoicePersonalRule> {
        val base = try {
            requireBaseUrl()
        } catch (e: IOException) {
            return VoiceRuleApiResult.Error(0, "disconnected", e.message ?: "未连接主机")
        }
        val body = JSONObject().apply {
            put("content", content)
            if (enabled != null) put("enabled", enabled)
            if (!category.isNullOrBlank()) put("category", category.trim())
        }
        val req = newReq("$base/api/voice/rules", hostTag)
            .post(body.toString().toRequestBody(jsonMedia))
            .build()
        return executeVoiceRuleRequest(req) { raw ->
            VoiceRuleJsonParser.parseRuleMutationRuleJson(raw)
        }
    }

    fun updateVoiceRule(
        id: String,
        content: String? = null,
        enabled: Boolean? = null,
        category: String? = null,
        hostTag: HostTag = hostTagProvider()
    ): VoiceRuleApiResult<VoicePersonalRule> {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) {
            return VoiceRuleApiResult.Error(400, "rule_not_found", "规则编号不能为空")
        }
        val base = try {
            requireBaseUrl()
        } catch (e: IOException) {
            return VoiceRuleApiResult.Error(0, "disconnected", e.message ?: "未连接主机")
        }
        val body = JSONObject().apply {
            if (content != null) put("content", content)
            if (enabled != null) put("enabled", enabled)
            if (category != null) put("category", category.trim())
        }
        val encodedId = URLEncoder.encode(cleanId, "UTF-8")
        val req = newReq("$base/api/voice/rules/$encodedId", hostTag)
            .patch(body.toString().toRequestBody(jsonMedia))
            .build()
        return executeVoiceRuleRequest(req) { raw ->
            VoiceRuleJsonParser.parseRuleMutationRuleJson(raw)
        }
    }

    fun deleteVoiceRule(
        id: String,
        hostTag: HostTag = hostTagProvider()
    ): VoiceRuleApiResult<Unit> {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) {
            return VoiceRuleApiResult.Error(400, "rule_not_found", "规则编号不能为空")
        }
        val base = try {
            requireBaseUrl()
        } catch (e: IOException) {
            return VoiceRuleApiResult.Error(0, "disconnected", e.message ?: "未连接主机")
        }
        val encodedId = URLEncoder.encode(cleanId, "UTF-8")
        val req = newReq("$base/api/voice/rules/$encodedId", hostTag)
            .delete()
            .build()
        return executeVoiceRuleRequest(req) { Unit }
    }

    fun updateVoiceRuleBehavior(
        proactivePushIdleSec: Int? = null,
        proactivePushEnabled: Boolean? = null,
        reset: Boolean = false,
        hostTag: HostTag = hostTagProvider()
    ): VoiceRuleApiResult<VoiceBehaviorOverrides> {
        val base = try {
            requireBaseUrl()
        } catch (e: IOException) {
            return VoiceRuleApiResult.Error(0, "disconnected", e.message ?: "未连接主机")
        }
        val body = JSONObject().apply {
            if (proactivePushIdleSec != null) put("proactive_push_idle_sec", proactivePushIdleSec)
            if (proactivePushEnabled != null) put("proactive_push_enabled", proactivePushEnabled)
            if (reset) put("reset", true)
        }
        val req = newReq("$base/api/voice/rules/behavior", hostTag)
            .patch(body.toString().toRequestBody(jsonMedia))
            .build()
        return executeVoiceRuleRequest(req) { raw ->
            VoiceRuleJsonParser.parseNestedBehaviorOverridesJson(raw)
                ?: VoiceRuleJsonParser.parseBehaviorOverridesJson(raw)
        }
    }

    fun confirmVoiceRuleChange(
        voiceSessionId: String,
        proposalId: String,
        expectedHash: String,
        hostTag: HostTag = hostTagProvider()
    ): VoiceRuleApiResult<VoiceRuleConfirmResult> {
        val base = try {
            requireBaseUrl()
        } catch (e: IOException) {
            return VoiceRuleApiResult.Error(0, "disconnected", e.message ?: "未连接主机")
        }
        val body = JSONObject().apply {
            put("voice_session_id", voiceSessionId)
            put("proposal_id", proposalId)
            put("expected_hash", expectedHash)
        }
        val req = newReq("$base/api/voice/rules/confirm", hostTag)
            .post(body.toString().toRequestBody(jsonMedia))
            .build()
        return executeVoiceRuleRequest(req) { raw ->
            VoiceRuleJsonParser.parseRuleConfirmResultJson(raw)
        }
    }

    fun cancelVoiceRuleChange(
        voiceSessionId: String,
        proposalId: String,
        hostTag: HostTag = hostTagProvider()
    ): VoiceRuleApiResult<Unit> {
        val base = try {
            requireBaseUrl()
        } catch (e: IOException) {
            return VoiceRuleApiResult.Error(0, "disconnected", e.message ?: "未连接主机")
        }
        val body = JSONObject().apply {
            put("voice_session_id", voiceSessionId)
            put("proposal_id", proposalId)
        }
        val req = newReq("$base/api/voice/rules/cancel", hostTag)
            .post(body.toString().toRequestBody(jsonMedia))
            .build()
        return executeVoiceRuleRequest(req) { Unit }
    }

    /**
     * Synthesizes natural neural speech (MP3 audio bytes) via PC server's POST /api/voice/tts.
     * Supports optional per-call hard timeout ([callTimeoutMs]) sharing the primary connection pool.
     */
    fun synthesizeVoiceTts(
        text: String,
        voice: String = "zh-CN-XiaoxiaoNeural",
        rate: String = "+5%",
        traceId: String = "",
        isFirstSentence: Boolean = false,
        callTimeoutMs: Long = 0L,
        onCallCreated: ((Call) -> Unit)? = null
    ): ByteArray {
        val call = createVoiceTtsCall(text, voice, rate, traceId, isFirstSentence, callTimeoutMs)
        onCallCreated?.invoke(call)
        call.execute().use { resp ->
            return parseVoiceTtsResponse(resp)
        }
    }

    /**
     * Truly cancellable suspend variant of [synthesizeVoiceTts]: combines OkHttp `callTimeout`
     * with `suspendCancellableCoroutine` + `call.enqueue` + `invokeOnCancellation { call.cancel() }`
     * so `withTimeoutOrNull(2800L)` and barge-in cancellation abort underlying socket I/O immediately.
     */
    suspend fun synthesizeVoiceTtsSuspending(
        text: String,
        voice: String = "zh-CN-XiaoxiaoNeural",
        rate: String = "+5%",
        traceId: String = "",
        isFirstSentence: Boolean = false,
        callTimeoutMs: Long = 0L,
        onCallCreated: ((Call) -> Unit)? = null
    ): ByteArray {
        val call = createVoiceTtsCall(text, voice, rate, traceId, isFirstSentence, callTimeoutMs)
        onCallCreated?.invoke(call)
        return suspendCancellableCoroutine { cont ->
            cont.invokeOnCancellation {
                runCatching { call.cancel() }
            }
            call.enqueue(object : Callback {
                override fun onFailure(call: Call, e: IOException) {
                    if (cont.isActive) {
                        cont.resumeWithException(e)
                    }
                }

                override fun onResponse(call: Call, response: Response) {
                    response.use { resp ->
                        try {
                            val bytes = parseVoiceTtsResponse(resp)
                            if (cont.isActive) {
                                cont.resume(bytes)
                            }
                        } catch (t: Throwable) {
                            if (cont.isActive) {
                                cont.resumeWithException(t)
                            }
                        }
                    }
                }
            })
        }
    }

    private fun createVoiceTtsCall(
        text: String,
        voice: String,
        rate: String,
        traceId: String,
        isFirstSentence: Boolean,
        callTimeoutMs: Long
    ): Call {
        val tag = hostTagProvider()
        val base = requireBaseUrl()
        val body = JSONObject().apply {
            put("text", text)
            put("voice", voice)
            put("rate", rate)
            if (traceId.isNotBlank()) put("trace_id", traceId)
            if (isFirstSentence) put("first_sentence", true)
        }
        val reqBuilder = newReq("$base/api/voice/tts", tag)
            .header("Accept", "audio/mpeg")
        if (traceId.isNotBlank()) {
            reqBuilder.header("X-Voice-Trace-Id", traceId)
        }
        if (isFirstSentence) {
            reqBuilder.header("X-Voice-TTS-First", "1")
        }
        val req = reqBuilder
            .post(body.toString().toRequestBody(jsonMedia))
            .build()
        val effectiveClient = if (callTimeoutMs > 0L) {
            client.newBuilder()
                .callTimeout(callTimeoutMs, TimeUnit.MILLISECONDS)
                .build()
        } else {
            client
        }
        return effectiveClient.newCall(req)
    }

    private fun parseVoiceTtsResponse(resp: Response): ByteArray {
        if (!resp.isSuccessful) {
            val err = runCatching { resp.body?.string().orEmpty() }.getOrDefault("")
            throw IOException("TTS HTTP ${resp.code}: ${err.take(120)}")
        }
        val bytes = resp.body?.bytes() ?: throw IOException("空音频响应")
        if (bytes.isEmpty()) throw IOException("空音频响应")
        return bytes
    }

    fun setVoicePerfConfig(enabled: Boolean, hostTag: HostTag = hostTagProvider()) {
        val base = requireBaseUrl()
        val body = JSONObject().apply { put("enabled", enabled) }
        val req = newReq("$base/api/diag/voice-perf/config", hostTag)
            .post(body.toString().toRequestBody(jsonMedia))
            .build()
        perfClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}")
            }
        }
    }

    fun postVoicePerfReport(payload: JSONObject, hostTag: HostTag = hostTagProvider()) {
        val base = requireBaseUrl()
        val req = newReq("$base/api/diag/voice-perf/report", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        perfClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}")
            }
        }
    }

    /**
     * Pre-allocates a dedicated lightweight voice sub-agent session on the PC daemon when a call starts.
     */
    fun startVoiceSession(
        voiceSessionId: String,
        focusWtPid: Long = 0L,
        mode: String = "brainstorm",
        assistantName: String = "9527",
        ttsVoice: String = "",
        ttsVoiceLabel: String = "",
        engineMode: String = "light_http",
        hostTag: HostTag = hostTagProvider()
    ): JSONObject {
        val base = requireBaseUrl()
        val body = JSONObject().apply {
            put("voice_session_id", voiceSessionId)
            if (focusWtPid > 0L) put("focus_wt_pid", focusWtPid)
            put("mode", mode)
            if (assistantName.isNotBlank()) put("assistant_name", assistantName)
            if (ttsVoice.isNotBlank()) put("tts_voice", ttsVoice)
            if (ttsVoiceLabel.isNotBlank()) put("tts_voice_label", ttsVoiceLabel)
            if (engineMode.isNotBlank()) put("engine_mode", engineMode)
        }
        val req = newReq("$base/api/voice/session/start", hostTag)
            .post(body.toString().toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException("HTTP ${resp.code}: ${raw.take(160)}")
            }
            return runCatching { JSONObject(raw) }.getOrDefault(JSONObject())
        }
    }

    /**
     * Reports live assistant name / TTS voice changes mid-call so the concierge updates its
     * runtime self-identity context immediately.
     */
    fun updateVoiceSessionIdentity(
        voiceSessionId: String,
        assistantName: String,
        ttsVoice: String,
        ttsVoiceLabel: String,
        engineMode: String = "",
        hostTag: HostTag = hostTagProvider()
    ) {
        val base = requireBaseUrl()
        val body = JSONObject().apply {
            put("voice_session_id", voiceSessionId)
            if (assistantName.isNotBlank()) put("assistant_name", assistantName)
            if (ttsVoice.isNotBlank()) put("tts_voice", ttsVoice)
            if (ttsVoiceLabel.isNotBlank()) put("tts_voice_label", ttsVoiceLabel)
            if (engineMode.isNotBlank()) put("engine_mode", engineMode)
        }
        val req = newReq("$base/api/voice/session/identity", hostTag)
            .post(body.toString().toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { /* best-effort live identity sync */ }
    }

    /**
     * Opens a persistent SSE channel against GET /api/voice/events so the bound main session
     * actively pushes concise spoken summaries to 9527 whenever a new reply finishes.
     */
    fun subscribeVoiceEvents(
        voiceSessionId: String,
        focusWtPid: Long,
        hostTag: HostTag = hostTagProvider(),
        listener: VoicePushEventListener
    ): Call {
        val base = requireBaseUrl()
        val encSid = URLEncoder.encode(voiceSessionId, "UTF-8")
        val req = newReq("$base/api/voice/events?session_id=$encSid&focus_wt_pid=$focusWtPid", hostTag)
            .header("Accept", "text/event-stream")
            .header("Accept-Encoding", "identity")
            .get()
            .build()
        val call = voiceSseClient.newCall(req)
        call.enqueue(object : Callback {
            override fun onFailure(call: Call, e: IOException) {
                if (!call.isCanceled()) {
                    listener.onError(e.message ?: "推送连接断开")
                }
            }

            override fun onResponse(call: Call, response: Response) {
                response.use { resp ->
                    if (!resp.isSuccessful) {
                        val errBody = runCatching { resp.body?.string().orEmpty() }.getOrDefault("")
                        val errCode = runCatching { JSONObject(errBody).optString("code", "").trim() }.getOrDefault("")
                        listener.onError("HTTP ${resp.code}", resp.code, errCode)
                        return
                    }
                    val source = resp.body?.source() ?: run {
                        listener.onError("空推送流")
                        return
                    }
                    var currentEvent = ""
                    try {
                        while (!call.isCanceled() && !source.exhausted()) {
                            val line = source.readUtf8Line() ?: break
                            if (line.isEmpty()) {
                                currentEvent = ""
                                continue
                            }
                            if (line.startsWith(":")) continue
                            if (line.startsWith("event:")) {
                                currentEvent = line.removePrefix("event:").trim()
                                continue
                            }
                            if (line.startsWith("data:")) {
                                val data = line.removePrefix("data:").trim()
                                val obj = runCatching { JSONObject(data) }.getOrNull() ?: continue
                                when (currentEvent) {
                                    "ready" -> {
                                        VoiceRuleJsonParser.parseNestedBehaviorOverridesJson(data)?.let {
                                            listener.onReadyBehaviorOverrides(it)
                                        }
                                        listener.onReady()
                                        VoiceRuleJsonParser.parseNestedPendingRuleChangeJson(data, voiceSessionId)?.let {
                                            listener.onPendingRuleChange(it)
                                        }
                                    }
                                    "pending_rule_change" -> {
                                        VoiceRuleJsonParser.parsePendingRuleChangeJson(data, voiceSessionId)?.let {
                                            listener.onPendingRuleChange(it)
                                        }
                                    }
                                    "rule_change_resolved" -> {
                                        VoiceRuleJsonParser.parseRuleChangeResolvedJson(data)?.let {
                                            listener.onRuleChangeResolved(it)
                                        }
                                    }
                                    "voice_rules_updated" -> {
                                        VoiceRuleJsonParser.parseRulesUpdatedJson(data)?.let {
                                            listener.onVoiceRulesUpdated(it)
                                        }
                                    }
                                    "main_reply" -> {
                                        val summary = obj.optString("spoken_summary", "").trim()
                                        val key = obj.optString("message_key", "").trim()
                                        if (summary.isNotEmpty() && key.isNotEmpty()) {
                                            listener.onMainReply(
                                                VoiceMainReplyEvent(
                                                    messageKey = key,
                                                    traceId = obj.optString("trace_id", ""),
                                                    wtPid = obj.optLong("wt_pid", focusWtPid),
                                                    conversationId = obj.optString("conversation_id", ""),
                                                    runState = obj.optString("run_state", "idle"),
                                                    stateReason = obj.optString("state_reason", ""),
                                                    fromVoiceDispatch = obj.optBoolean("from_voice_dispatch", false),
                                                    hasDecision = obj.optBoolean("has_decision", false),
                                                    hasMoreDetails = obj.optBoolean("has_more_details", false),
                                                    spokenSummary = summary,
                                                    source = obj.optString("source", "").trim()
                                                )
                                            )
                                        }
                                    }
                                    "focus_state" -> {
                                        runCatching {
                                            val evPid = obj.optLong("wt_pid", 0L).let { if (it > 0L) it else focusWtPid }
                                            val authObj = obj.optJSONObject("pending_auth_summary")
                                            val pendingAuth = authObj?.let { ao ->
                                                val pId = ao.optString("prompt_id", "").trim()
                                                if (pId.isEmpty()) null else {
                                                    val opts = mutableListOf<VoiceAuthOption>()
                                                    val optArr = ao.optJSONArray("options")
                                                    if (optArr != null) {
                                                        for (i in 0 until optArr.length()) {
                                                            val oo = optArr.optJSONObject(i) ?: continue
                                                            val k = oo.optString("key", "").trim()
                                                            if (k.isNotEmpty()) {
                                                                opts.add(
                                                                    VoiceAuthOption(
                                                                        key = k,
                                                                        label = oo.optString("label", k),
                                                                        style = oo.optString("style", "")
                                                                    )
                                                                )
                                                            }
                                                        }
                                                    }
                                                    VoicePendingAuthSummary(
                                                        promptId = pId,
                                                        kind = ao.optString("kind", ""),
                                                        title = ao.optString("title", ""),
                                                        voiceApprovable = ao.optBoolean("voice_approvable", false),
                                                        options = opts
                                                    )
                                                }
                                            }
                                            val qObj = obj.optJSONObject("pending_question_summary")
                                            val pendingQuestion = qObj?.let { qo ->
                                                val qHash = qo.optString("question_hash", "").trim()
                                                val firstQ = qo.optString("first_question", "").trim()
                                                if (qHash.isEmpty() && firstQ.isEmpty()) null else {
                                                    val opts = mutableListOf<String>()
                                                    val optArr = qo.optJSONArray("options")
                                                    if (optArr != null) {
                                                        for (i in 0 until optArr.length()) {
                                                            val s = optArr.optString(i, "").trim()
                                                            if (s.isNotEmpty()) opts.add(s)
                                                        }
                                                    }
                                                    VoicePendingQuestionSummary(
                                                        questionHash = qHash,
                                                        count = qo.optInt("count", 1).coerceAtLeast(1),
                                                        firstQuestion = firstQ,
                                                        isMultiSelect = qo.optBoolean("is_multi_select", false),
                                                        options = opts
                                                    )
                                                }
                                            }
                                            listener.onFocusState(
                                                VoiceFocusStateEvent(
                                                    wtPid = evPid,
                                                    conversationId = obj.optString("conversation_id", ""),
                                                    effectiveRunState = obj.optString("effective_run_state", "idle"),
                                                    mainRunState = obj.optString("main_run_state", "idle"),
                                                    busyKind = obj.optString("busy_kind", "idle"),
                                                    stateReason = obj.optString("state_reason", ""),
                                                    runningSubagents = obj.optInt("running_subagents", 0).coerceAtLeast(0),
                                                    runningBgTasks = obj.optInt("running_bg_tasks", 0).coerceAtLeast(0),
                                                    waitingTimers = obj.optInt("waiting_timers", 0).coerceAtLeast(0),
                                                    hasPendingAuthPrompt = obj.optBoolean("has_pending_auth_prompt", pendingAuth != null),
                                                    pendingQueueCount = obj.optInt("pending_queue_count", 0).coerceAtLeast(0),
                                                    hasDraft = obj.optBoolean("has_draft", false),
                                                    summaryCn = obj.optString("summary_cn", ""),
                                                    pendingAuthSummary = pendingAuth,
                                                    pendingQuestionSummary = pendingQuestion
                                                )
                                            )
                                        }
                                    }
                                    "draft_updated" -> {
                                        runCatching {
                                            val evPid = obj.optLong("wt_pid", 0L).let { if (it > 0L) it else focusWtPid }
                                            val draftChars = obj.optInt("draft_chars", -1)
                                            val draftText = obj.optString("draft_text", obj.optString("text", ""))
                                            val hasDraft = when {
                                                obj.has("has_draft") -> obj.optBoolean("has_draft", true)
                                                draftChars >= 0 -> draftChars > 0
                                                obj.has("draft_text") || obj.has("text") -> draftText.isNotBlank()
                                                else -> true
                                            }
                                            listener.onDraftUpdated(
                                                VoiceDraftUpdatedEvent(
                                                    wtPid = evPid,
                                                    conversationId = obj.optString("conversation_id", ""),
                                                    hasDraft = hasDraft,
                                                    draftChars = if (draftChars >= 0) draftChars else draftText.length,
                                                    mode = obj.optString("mode", ""),
                                                    undoAvailable = obj.optBoolean("undo_available", false)
                                                )
                                            )
                                        }
                                    }
                                }
                            }
                        }
                        if (!call.isCanceled()) {
                            listener.onError("推送流已结束")
                        }
                    } catch (e: IOException) {
                        if (!call.isCanceled()) {
                            listener.onError(e.message ?: "推送流中断")
                        }
                    }
                }
            }
        })
        return call
    }

    /**
     * Releases the server-side voice sub-agent session and purges unconsumed dispatches / turn cache.
     */
    fun deleteVoiceSession(voiceSessionId: String, hostTag: HostTag) {
        val base = requireBaseUrl()
        val encoded = URLEncoder.encode(voiceSessionId, "UTF-8")
        val req = newReq("$base/api/voice/session?id=$encoded", hostTag)
            .delete()
            .build()
        client.newCall(req).execute().use { /* best-effort cleanup */ }
    }

    /**
     * Streams one turn against POST /api/voice/chat over SSE.
     * Caller receives the OkHttp Call handle so Barge-in / hang-up can cancel upstream immediately.
     */
    fun streamVoiceChat(
        voiceSessionId: String,
        turnId: String,
        text: String,
        focusWtPid: Long = 0L,
        mode: String = "brainstorm",
        assistantName: String = "9527",
        ttsVoice: String = "",
        ttsVoiceLabel: String = "",
        engineMode: String = "light_http",
        interruptedPrevSpokenText: String = "",
        interruptedPrevTurnId: String = "",
        traceId: String = "",
        hostTag: HostTag = hostTagProvider(),
        listener: VoiceChatStreamListener
    ): Call {
        val base = requireBaseUrl()
        val clientEnv = buildVoiceClientEnvFields()
        val body = JSONObject().apply {
            put("voice_session_id", voiceSessionId)
            put("turn_id", turnId)
            if (traceId.isNotBlank()) put("trace_id", traceId)
            put("text", text)
            if (focusWtPid > 0L) put("focus_wt_pid", focusWtPid)
            put("mode", mode)
            if (assistantName.isNotBlank()) put("assistant_name", assistantName)
            if (ttsVoice.isNotBlank()) put("tts_voice", ttsVoice)
            if (ttsVoiceLabel.isNotBlank()) put("tts_voice_label", ttsVoiceLabel)
            if (engineMode.isNotBlank()) put("engine_mode", engineMode)
            if (interruptedPrevSpokenText.isNotBlank()) {
                put("interrupted_prev_spoken", interruptedPrevSpokenText)
            }
            if (interruptedPrevTurnId.isNotBlank()) {
                put("interrupted_prev_turn_id", interruptedPrevTurnId)
            }
            for ((k, v) in clientEnv) {
                put(k, v)
            }
        }
        val reqBuilder = newReq("$base/api/voice/chat", hostTag)
            .header("Accept", "text/event-stream")
            .header("Accept-Encoding", "identity")
        clientEnv["client_platform"]?.let { reqBuilder.header("X-IFlyTerm-Client-Platform", it) }
        clientEnv["client_version"]?.let { reqBuilder.header("X-IFlyTerm-Client-Version", it) }
        clientEnv["client_flavor"]?.let { reqBuilder.header("X-IFlyTerm-Client-Flavor", it) }
        if (traceId.isNotBlank()) {
            reqBuilder.header("X-Voice-Trace-Id", traceId)
            reqBuilder.header("X-Voice-Turn-Id", turnId)
        }
        val req = reqBuilder
            .post(body.toString().toRequestBody(jsonMedia))
            .build()
        val call = voiceSseClient.newCall(req)
        call.enqueue(object : Callback {
            private val terminalDelivered = AtomicBoolean(false)

            private fun deliverDone(fullText: String, deferredToPush: Boolean) {
                if (terminalDelivered.compareAndSet(false, true)) {
                    listener.onDone(fullText, deferredToPush)
                }
            }

            private fun deliverError(message: String, errorCode: String) {
                if (terminalDelivered.compareAndSet(false, true)) {
                    listener.onError(message, errorCode)
                }
            }

            override fun onFailure(call: Call, e: IOException) {
                if (!call.isCanceled()) {
                    deliverError(e.message ?: "网络连接错误", "transport_error")
                }
            }

            override fun onResponse(call: Call, response: Response) {
                try {
                    listener.onFirstResponseByte()
                    response.use { resp ->
                        if (!resp.isSuccessful) {
                            val errBody = runCatching { resp.body?.string().orEmpty() }.getOrDefault("")
                            deliverError("HTTP ${resp.code}: ${errBody.take(160)}", "http_${resp.code}")
                            return
                        }
                        val source = resp.body?.source()
                        if (source == null) {
                            deliverError("空响应流", "transport_error")
                            return
                        }
                        var currentEvent = ""
                        try {
                            while (!call.isCanceled() && !source.exhausted()) {
                                val line = source.readUtf8Line() ?: break
                                if (line.isEmpty()) {
                                    currentEvent = ""
                                    continue
                                }
                                if (line.startsWith(":")) {
                                    // SSE heartbeat (: ping)
                                    continue
                                }
                                if (line.startsWith("event:")) {
                                    currentEvent = line.removePrefix("event:").trim()
                                    continue
                                }
                                if (line.startsWith("data:")) {
                                    val data = line.removePrefix("data:").trim()
                                    if (currentEvent == "ui_action") {
                                        val parsedAction = io.qzz.ifly.agychat.voice.VoiceUiActionLogic
                                            .parseVoiceUiActionJson(data)
                                        if (parsedAction != null) {
                                            listener.onUiAction(parsedAction)
                                        }
                                        continue
                                    }
                                    val obj = runCatching { JSONObject(data) }.getOrNull() ?: continue
                                    when (currentEvent) {
                                        "meta" -> {
                                            listener.onMeta(
                                                obj.optString("voice_session_id", voiceSessionId),
                                                obj.optString("turn_id", turnId),
                                                obj.optBoolean("replayed", false)
                                            )
                                            val eng = obj.optString("engine_mode", "")
                                            val mod = obj.optString("model", "")
                                            val src = obj.optString("route_source", "")
                                            if (eng.isNotEmpty() || mod.isNotEmpty()) {
                                                listener.onEngineInfo(eng, mod, src)
                                            }
                                        }
                                        "tool_status" -> listener.onToolStatus(
                                            obj.optString("tool", ""),
                                            obj.optString("message", "")
                                        )
                                        "delta" -> {
                                            val delta = obj.optString("text", "")
                                            if (delta.isNotEmpty()) listener.onDelta(delta)
                                        }
                                        "pending_dispatch" -> {
                                            listener.onPendingDispatch(
                                                VoicePendingDispatch(
                                                    dispatchId = obj.optString("dispatch_id", ""),
                                                    voiceSessionId = obj.optString("voice_session_id", voiceSessionId),
                                                    targetWtPid = obj.optLong("target_wt_pid", 0L),
                                                    targetShortCode = obj.optString("target_short_code", ""),
                                                    targetConvId = obj.optString("target_conv_id", ""),
                                                    targetTitle = obj.optString("target_title", ""),
                                                    targetCwd = obj.optString("target_cwd", ""),
                                                    targetState = obj.optString("target_state", ""),
                                                    targetStateReason = obj.optString("target_state_reason", ""),
                                                    prompt = obj.optString("prompt", ""),
                                                    summary = obj.optString("summary", ""),
                                                    expectedHash = obj.optString("expected_hash", ""),
                                                    expiresAtMs = obj.optLong("expires_at_ms", 0L)
                                                )
                                            )
                                        }
                                        "auto_dispatched" -> {
                                            listener.onAutoDispatched(
                                                obj.optString("delivery_mode", "direct"),
                                                obj.optString("summary", ""),
                                                obj.optString("reason", "")
                                            )
                                        }
                                        "pending_rule_change" -> {
                                            VoiceRuleJsonParser.parsePendingRuleChangeJson(data, voiceSessionId)?.let {
                                                listener.onPendingRuleChange(it)
                                            }
                                        }
                                        "rule_change_resolved" -> {
                                            VoiceRuleJsonParser.parseRuleChangeResolvedJson(data)?.let {
                                                listener.onRuleChangeResolved(it)
                                            }
                                        }
                                        "hangup" -> {
                                            listener.onHangup(
                                                obj.optString("reason", "user_requested"),
                                                obj.optString("farewell", "")
                                            )
                                        }
                                        "done" -> {
                                            deliverDone(
                                                obj.optString("full_text", ""),
                                                obj.optBoolean("deferred_to_push", false)
                                            )
                                        }
                                        "error" -> {
                                            deliverError(
                                                obj.optString("message", "语音助手返回错误"),
                                                obj.optString("code", "")
                                            )
                                        }
                                    }
                                }
                            }
                            if (!call.isCanceled() && !terminalDelivered.get()) {
                                deliverError("实时连接意外中断（发生网络错误），可重试当前轮", "transport_error")
                            }
                        } catch (e: IOException) {
                            if (!call.isCanceled() && !terminalDelivered.get()) {
                                deliverError("SSE 连接中断: ${e.message ?: "网络错误"}", "transport_error")
                            }
                        }
                    }
                } catch (t: Throwable) {
                    if (!call.isCanceled() && !terminalDelivered.get()) {
                        runCatching {
                            deliverError(
                                "SSE 解析异常: ${t.message?.takeIf { it.isNotBlank() } ?: t.javaClass.simpleName}",
                                "stream_exception"
                            )
                        }
                    }
                    if (t is Error) {
                        throw t
                    }
                }
            }
        })
        return call
    }

    private fun requireBaseUrl(): String {
        val base = baseUrlProvider().trim().trimEnd('/')
        if (base.isEmpty()) {
            throw IOException("尚未就绪：请先完成公网加密中转配对、内置 Tailscale 登录或切换到直连模式")
        }
        return base
    }

    // =========================================================================
    // Cross-Host Agent Federation APIs (/api/fed/*)
    // =========================================================================

    private fun executeFedRequest(req: Request): String {
        client.newCall(req).execute().use { resp ->
            val body = resp.body?.string().orEmpty()
            if (resp.isSuccessful) {
                return body
            }
            val parsed = runCatching { JSONObject(body) }.getOrNull()
            val errCode = parsed?.optString("code", "")?.trim()
                ?.ifEmpty { parsed.optString("error_code", "").trim() }
                ?.ifEmpty { parsed.optString("error", "").trim() }
                .orEmpty()
            val ruleId = parsed?.optString("rule_id", "")?.trim().orEmpty()
            val runState = parsed?.optString("run_state", "")?.trim().orEmpty()
            val msg = parsed?.optString("message", "")?.trim()
                ?.ifEmpty { parsed.optString("error", "").trim() }
                ?.ifEmpty { "HTTP ${resp.code}" }
                ?: "HTTP ${resp.code}: ${body.take(160)}"
            throw FedApiException(
                httpCode = resp.code,
                errorCode = errCode,
                ruleId = ruleId,
                runState = runState,
                rawBody = body,
                message = msg
            )
        }
    }

    fun getFedHosts(hostTag: HostTag = hostTagProvider()): FedHostsPayload {
        val base = requireBaseUrl()
        val req = newReq("$base/api/fed/hosts", hostTag).get().build()
        return AgyJsonParser.parseFedHostsPayload(executeFedRequest(req))
    }

    fun renameFedHost(
        hostHandleOrFp: String,
        newHandle: String,
        hostTag: HostTag = hostTagProvider()
    ) {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("host", hostHandleOrFp.trim())
            put("new_handle", newHandle.trim())
        }
        val req = newReq("$base/api/fed/hosts/alias", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        executeFedRequest(req)
    }

    fun revokeFedHost(
        hostHandleOrFp: String,
        hostTag: HostTag = hostTagProvider()
    ) {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("host", hostHandleOrFp.trim())
        }
        val req = newReq("$base/api/fed/hosts/revoke", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        executeFedRequest(req)
    }

    fun setFedLockdown(
        enabled: Boolean,
        reason: String = if (enabled) "manual_android_killswitch" else "",
        hostTag: HostTag = hostTagProvider()
    ): Boolean {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("lockdown", enabled)
            if (reason.isNotBlank()) put("reason", reason.trim())
        }
        val req = newReq("$base/api/fed/lockdown", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        val raw = executeFedRequest(req)
        return runCatching {
            val obj = JSONObject(raw)
            obj.optJSONObject("config")?.optBoolean("lockdown", enabled)
                ?: obj.optBoolean("lockdown", enabled)
        }.getOrDefault(enabled)
    }

    fun getFedHostSessions(
        handle: String,
        hostTag: HostTag = hostTagProvider()
    ): List<FedExposedSessionSummary> {
        val base = requireBaseUrl()
        val seg = URLEncoder.encode(handle.trim(), "UTF-8").replace("+", "%20")
        val req = newReq("$base/api/fed/hosts/$seg/sessions", hostTag)
            .get()
            .build()
        return AgyJsonParser.parseFedExposedSessions(executeFedRequest(req))
    }

    fun saveFedExposure(
        sessionKey: String,
        tier: String,
        expiresAtMs: Long,
        sessionLifetime: Boolean = false,
        allowedRoots: List<String> = emptyList(),
        allowedPrincipals: List<String> = emptyList(),
        unsafeSoftCli: Boolean = false,
        hostTag: HostTag = hostTagProvider()
    ): FedExposureSummary? {
        val base = requireBaseUrl()
        val payload = JSONObject().apply {
            put("session_key", sessionKey.trim())
            put("tier", tier.trim())
            if (expiresAtMs > 0L) put("expires_at_ms", expiresAtMs)
            put("session_lifetime", sessionLifetime)
            val rootsArr = JSONArray()
            allowedRoots.forEach { r ->
                val t = r.trim()
                if (t.isNotEmpty()) rootsArr.put(t)
            }
            put("allowed_roots", rootsArr)
            val principalsArr = JSONArray()
            allowedPrincipals.forEach { p ->
                val t = p.trim().lowercase(java.util.Locale.ROOT)
                if (t.isNotEmpty()) principalsArr.put(t)
            }
            put("allowed_principals", principalsArr)
            if (unsafeSoftCli) put("unsafe_soft_cli", true)
        }
        val req = newReq("$base/api/fed/exposures", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        val raw = executeFedRequest(req)
        val obj = runCatching { JSONObject(raw) }.getOrNull() ?: return null
        return AgyJsonParser.parseFedExposureSummary(obj.optJSONObject("exposure") ?: obj.optJSONObject("grant") ?: obj)
    }

    fun revokeFedExposure(
        grantIdOrSessionKey: String,
        hostTag: HostTag = hostTagProvider()
    ) {
        val base = requireBaseUrl()
        val seg = URLEncoder.encode(grantIdOrSessionKey.trim(), "UTF-8").replace("+", "%20")
        val req = newReq("$base/api/fed/exposures/$seg", hostTag)
            .delete()
            .build()
        executeFedRequest(req)
    }

    fun forceTakeoverFedTurn(
        wtPid: Long,
        hostTag: HostTag = hostTagProvider()
    ) {
        val base = requireBaseUrl()
        val req = newReq("$base/api/fed/turns/$wtPid/takeover", hostTag)
            .post("{}".toRequestBody(jsonMedia))
            .build()
        executeFedRequest(req)
    }

    fun sendFedMessage(
        host: String,
        session: String,
        text: String,
        queueIfBusy: Boolean = false,
        sourceWtPid: Long = 0L,
        sourceConversationId: String = "",
        tier: String = "",
        kind: String = "req",
        hostTag: HostTag = hostTagProvider()
    ): FedSendResult {
        val base = requireBaseUrl()
        val cleanConv = sourceConversationId.trim()
        val sourceSession = when {
            cleanConv.startsWith("conv:") || cleanConv.startsWith("pid:") -> cleanConv
            cleanConv.isNotEmpty() -> "conv:$cleanConv"
            else -> ""
        }
        val payload = JSONObject().apply {
            put("host", host.trim())
            put("session", session.trim())
            put("text", text)
            if (kind.isNotBlank()) put("kind", kind.trim())
            if (tier.isNotBlank()) put("tier", tier.trim())
            if (queueIfBusy) put("queue_if_busy", true)
            if (sourceWtPid > 0L) put("source_wt_pid", sourceWtPid)
            if (sourceSession.isNotEmpty()) put("source_session", sourceSession)
        }
        val req = newReq("$base/api/fed/send", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        return AgyJsonParser.parseFedSendResult(executeFedRequest(req))
    }

    fun getFedReqStatus(
        reqId: String,
        hostTag: HostTag = hostTagProvider()
    ): FedReqRecord {
        val base = requireBaseUrl()
        val seg = URLEncoder.encode(reqId.trim(), "UTF-8").replace("+", "%20")
        val req = newReq("$base/api/fed/reqs/$seg", hostTag)
            .get()
            .build()
        return AgyJsonParser.parseFedReqRecord(executeFedRequest(req))
    }

    fun cancelFedReq(
        reqId: String,
        hostTag: HostTag = hostTagProvider()
    ) {
        val base = requireBaseUrl()
        val seg = URLEncoder.encode(reqId.trim(), "UTF-8").replace("+", "%20")
        val req = newReq("$base/api/fed/reqs/$seg/cancel", hostTag)
            .post("{}".toRequestBody(jsonMedia))
            .build()
        executeFedRequest(req)
    }

    fun getFedAudit(
        host: String = "",
        decision: String = "",
        direction: String = "",
        reqId: String = "",
        tail: Int = 50,
        hostTag: HostTag = hostTagProvider()
    ): FedAuditPayload {
        val base = requireBaseUrl()
        val params = mutableListOf<String>()
        if (host.isNotBlank()) params.add("host=${URLEncoder.encode(host.trim(), "UTF-8")}")
        if (decision.isNotBlank()) params.add("decision=${URLEncoder.encode(decision.trim(), "UTF-8")}")
        if (direction.isNotBlank()) params.add("direction=${URLEncoder.encode(direction.trim(), "UTF-8")}")
        if (reqId.isNotBlank()) params.add("req_id=${URLEncoder.encode(reqId.trim(), "UTF-8")}")
        if (tail > 0) params.add("tail=$tail")
        val qs = if (params.isEmpty()) "" else "?" + params.joinToString("&")
        val req = newReq("$base/api/fed/audit$qs", hostTag)
            .get()
            .build()
        return AgyJsonParser.parseFedAuditPayload(executeFedRequest(req))
    }

    // =========================================================================
    // Wave 3: DoctorEngine (W3-B)
    // =========================================================================

    fun fetchDoctorReport(
        refresh: Boolean = false,
        hostTag: HostTag = hostTagProvider()
    ): io.qzz.ifly.agychat.Wave3AndroidLogic.DoctorReport {
        val base = requireBaseUrl()
        val qs = if (refresh) "?refresh=1" else ""
        val doctorClient = client.newBuilder()
            .connectTimeout(8, TimeUnit.SECONDS)
            .readTimeout(12, TimeUnit.SECONDS)
            .callTimeout(15, TimeUnit.SECONDS)
            .build()
        val req = newReq("$base/api/doctor$qs", hostTag).get().build()
        doctorClient.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                val obj = runCatching { JSONObject(raw) }.getOrNull()
                val errMsg = obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" }
                throw IOException(errMsg)
            }
            val obj = JSONObject(raw)
            return parseDoctorReportJson(obj)
        }
    }

    fun runDoctorFix(
        actionIds: List<String>,
        confirmHighImpact: Boolean = false,
        hostTag: HostTag = hostTagProvider()
    ): io.qzz.ifly.agychat.Wave3AndroidLogic.DoctorFixResponse {
        val base = requireBaseUrl()
        val arr = JSONArray()
        actionIds.forEach { if (it.isNotBlank()) arr.put(it) }
        val payload = JSONObject().apply {
            put("action_ids", arr)
            put("confirm_high_impact", confirmHighImpact)
        }
        val fixClient = client.newBuilder()
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(30, TimeUnit.SECONDS)
            .callTimeout(35, TimeUnit.SECONDS)
            .build()
        val req = newReq("$base/api/doctor/fix", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        fixClient.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            val obj = runCatching { JSONObject(raw) }.getOrNull()
            if (!resp.isSuccessful || obj == null) {
                val code = obj?.optString("code", "").orEmpty()
                val msg = obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" }
                throw IOException(if (code.isNotBlank()) "$code: $msg" else msg)
            }
            val results = mutableListOf<io.qzz.ifly.agychat.Wave3AndroidLogic.DoctorFixActionResult>()
            val rArr = obj.optJSONArray("results")
            if (rArr != null) {
                for (i in 0 until rArr.length()) {
                    val item = rArr.optJSONObject(i) ?: continue
                    results.add(
                        io.qzz.ifly.agychat.Wave3AndroidLogic.DoctorFixActionResult(
                            actionId = item.optString("action_id", ""),
                            ok = item.optBoolean("ok", false),
                            message = item.optString("message", "")
                        )
                    )
                }
            }
            val reportObj = obj.optJSONObject("report")
            return io.qzz.ifly.agychat.Wave3AndroidLogic.DoctorFixResponse(
                ok = obj.optBoolean("ok", true),
                results = results,
                report = reportObj?.let { parseDoctorReportJson(it) }
            )
        }
    }

    fun fetchDoctorBundleText(hostTag: HostTag = hostTagProvider()): String {
        val base = requireBaseUrl()
        val bundleClient = client.newBuilder()
            .connectTimeout(5, TimeUnit.SECONDS)
            .readTimeout(8, TimeUnit.SECONDS)
            .callTimeout(10, TimeUnit.SECONDS)
            .build()
        val req = newReq("$base/api/doctor/bundle?format=text", hostTag).get().build()
        bundleClient.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                val obj = runCatching { JSONObject(raw) }.getOrNull()
                throw IOException(obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" })
            }
            if (raw.trimStart().startsWith("{")) {
                val obj = runCatching { JSONObject(raw) }.getOrNull()
                val text = obj?.optString("bundle", "").orEmpty()
                    .ifBlank { obj?.optString("text", "").orEmpty() }
                if (text.isNotBlank()) return text
            }
            return raw
        }
    }

    private fun parseDoctorReportJson(obj: JSONObject): io.qzz.ifly.agychat.Wave3AndroidLogic.DoctorReport {
        val checks = mutableListOf<io.qzz.ifly.agychat.Wave3AndroidLogic.DoctorCheckItem>()
        val arr = obj.optJSONArray("checks")
        if (arr != null) {
            for (i in 0 until arr.length()) {
                val c = arr.optJSONObject(i) ?: continue
                checks.add(
                    io.qzz.ifly.agychat.Wave3AndroidLogic.DoctorCheckItem(
                        id = c.optString("id", ""),
                        title = c.optString("title", ""),
                        status = c.optString("status", "ok"),
                        summary = c.optString("summary", ""),
                        detail = c.optString("detail", ""),
                        fixable = c.optBoolean("fixable", false),
                        fixActionId = c.optString("fix_action_id", ""),
                        fixLabel = c.optString("fix_label", ""),
                        fixRisk = c.optString("fix_risk", "safe"),
                        durationMs = c.optLong("duration_ms", 0L)
                    )
                )
            }
        }
        return io.qzz.ifly.agychat.Wave3AndroidLogic.DoctorReport(
            overallStatus = obj.optString("overall_status", "ok"),
            generatedAtMs = obj.optLong("generated_at_ms", 0L),
            appVersion = obj.optString("app_version", ""),
            os = obj.optString("os", ""),
            arch = obj.optString("arch", ""),
            durationMs = obj.optLong("duration_ms", 0L),
            checks = checks
        )
    }

    // =========================================================================
    // Wave 3: CollabRoundtable v1 / v2 / v3 (W3-C)
    // =========================================================================

    fun listRoundtables(
        activeOnly: Boolean = false,
        limit: Int = 20,
        hostTag: HostTag = hostTagProvider()
    ): List<io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableRecord> {
        val status = if (activeOnly) "active" else "all"
        return listRoundtablesPage(
            status = status,
            offset = 0,
            limit = limit,
            includeMessages = false,
            activeOnlyCompat = activeOnly,
            hostTag = hostTag
        ).roundtables
    }

    /**
     * Roundtable 3.0 paginated list endpoint:
     * `GET /api/collab/roundtables?status=active|history|all&offset=0&limit=30[&include_messages=1]`
     * Default omits `messages` body for fast polling; full messages are fetched on-demand via [getRoundtable].
     */
    fun listRoundtablesPage(
        status: String = "all",
        offset: Int = 0,
        limit: Int = 30,
        includeMessages: Boolean = false,
        activeOnlyCompat: Boolean = false,
        hostTag: HostTag = hostTagProvider()
    ): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableListPayload {
        val base = requireBaseUrl()
        val normStatus = when (status.trim().lowercase(java.util.Locale.ROOT)) {
            "active", "history", "all" -> status.trim().lowercase(java.util.Locale.ROOT)
            else -> "all"
        }
        val qs = buildString {
            append("?status=").append(normStatus)
            append("&offset=").append(offset.coerceAtLeast(0))
            append("&limit=").append(limit.coerceIn(1, 100))
            if (activeOnlyCompat || normStatus == "active") append("&active=1")
            if (includeMessages) append("&include_messages=1")
        }
        val req = newReq("$base/api/collab/roundtables$qs", hostTag).get().build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) {
                return io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableListPayload()
            }
            if (!resp.isSuccessful) {
                val obj = runCatching { JSONObject(raw) }.getOrNull()
                throw IOException(obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" })
            }
            return AgyJsonParser.parseRoundtableListPayloadFromJson(raw)
        }
    }

    fun getRoundtable(
        roundtableId: String,
        hostTag: HostTag = hostTagProvider()
    ): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableRecord {
        val base = requireBaseUrl()
        val safeId = encodeUrlPathSegment(roundtableId)
        val req = newReq("$base/api/collab/roundtables/$safeId", hostTag).get().build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                val obj = runCatching { JSONObject(raw) }.getOrNull()
                throw IOException(obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" })
            }
            return AgyJsonParser.parseRoundtableRecordFromJson(raw)
        }
    }

    fun createRoundtable(
        topic: String,
        selectors: List<String>,
        mode: String = "review",
        maxRounds: Int = io.qzz.ifly.agychat.Wave3AndroidLogic.ROUNDTABLE_DEFAULT_ROUNDS,
        autoAdvance: Boolean = true,
        autoConverge: Boolean = true,
        roundTimeoutSec: Int = 180,
        hostTag: HostTag = hostTagProvider()
    ): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableRecord {
        val base = requireBaseUrl()
        val selArr = JSONArray()
        selectors.forEach { if (it.isNotBlank()) selArr.put(it.trim()) }
        val payload = JSONObject().apply {
            put("topic", topic.trim())
            put("selectors", selArr)
            put("mode", if (mode == "brainstorm") "brainstorm" else "review")
            put("max_rounds", maxRounds.coerceIn(1, io.qzz.ifly.agychat.Wave3AndroidLogic.ROUNDTABLE_V3_CREATE_MAX_ROUNDS))
            put("auto_advance", autoAdvance)
            put("auto_converge", autoConverge)
            put("round_timeout_sec", roundTimeoutSec.coerceIn(60, 300))
        }
        val req = newReq("$base/api/collab/roundtables", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            val obj = runCatching { JSONObject(raw) }.getOrNull()
            if (!resp.isSuccessful || obj == null) {
                throw IOException(obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" })
            }
            return AgyJsonParser.parseRoundtableRecordFromJson(raw)
        }
    }

    fun advanceRoundtableNext(
        roundtableId: String,
        hostTag: HostTag = hostTagProvider()
    ): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableRecord {
        val base = requireBaseUrl()
        val safeId = encodeUrlPathSegment(roundtableId)
        val req = newReq("$base/api/collab/roundtables/$safeId/next", hostTag)
            .post("{}".toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            val obj = runCatching { JSONObject(raw) }.getOrNull()
            if (!resp.isSuccessful || obj == null) {
                throw IOException(obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" })
            }
            return AgyJsonParser.parseRoundtableRecordFromJson(raw)
        }
    }

    fun convergeRoundtable(
        roundtableId: String,
        hostTag: HostTag = hostTagProvider()
    ): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableRecord {
        val base = requireBaseUrl()
        val safeId = encodeUrlPathSegment(roundtableId)
        val convergeClient = client.newBuilder()
            .readTimeout(25, TimeUnit.SECONDS)
            .callTimeout(30, TimeUnit.SECONDS)
            .build()
        val req = newReq("$base/api/collab/roundtables/$safeId/converge", hostTag)
            .post("{}".toRequestBody(jsonMedia))
            .build()
        convergeClient.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            val obj = runCatching { JSONObject(raw) }.getOrNull()
            if (!resp.isSuccessful || obj == null) {
                throw IOException(obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" })
            }
            return AgyJsonParser.parseRoundtableRecordFromJson(raw)
        }
    }

    fun stopRoundtable(
        roundtableId: String,
        sendCtrlC: Boolean = false,
        hostTag: HostTag = hostTagProvider()
    ): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableRecord {
        val base = requireBaseUrl()
        val safeId = encodeUrlPathSegment(roundtableId)
        val payload = JSONObject().apply { put("send_ctrl_c", sendCtrlC) }
        val req = newReq("$base/api/collab/roundtables/$safeId/stop", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            val obj = runCatching { JSONObject(raw) }.getOrNull()
            if (!resp.isSuccessful || obj == null) {
                throw IOException(obj?.optString("error", "").orEmpty().ifBlank { "HTTP ${resp.code}" })
            }
            return AgyJsonParser.parseRoundtableRecordFromJson(raw)
        }
    }

    /**
     * `POST /api/collab/roundtables/{id}/interject` — sends a human group-chat interjection,
     * decision, or targeted `@seat` follow-up (optionally re-opening a new round when settled).
     */
    fun interjectRoundtable(
        roundtableId: String,
        content: String,
        targetSeats: List<String> = emptyList(),
        triggerRound: Boolean = true,
        autoConverge: Boolean = true,
        hostTag: HostTag = hostTagProvider()
    ): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableInterjectResult {
        val base = requireBaseUrl()
        val safeId = encodeUrlPathSegment(roundtableId)
        val targetArr = JSONArray()
        targetSeats.forEach { t ->
            val clean = t.trim()
            if (clean.isNotEmpty()) targetArr.put(clean)
        }
        val payload = JSONObject().apply {
            put("content", content.trim())
            put("target_seats", targetArr)
            put("trigger_round", triggerRound)
            put("auto_converge", autoConverge)
        }
        val req = newReq("$base/api/collab/roundtables/$safeId/interject", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                val cls = classifyRoundtableHttpError(
                    httpCode = resp.code,
                    contentType = resp.header("Content-Type"),
                    body = raw,
                    legacyUnsupportedMessage = "当前电脑端版本暂不支持群聊插话续轮，请升级电脑端"
                )
                throw IOException(cls.readableMessage)
            }
            if (raw.trim().isEmpty()) {
                throw IOException("HTTP ${resp.code}")
            }
            return AgyJsonParser.parseRoundtableInterjectResultFromJson(raw)
        }
    }

    /**
     * Retries a single failed/timed-out seat.
     * - When [allowDirectRetry] is true and `seat.seatId` is present, calls the dedicated
     *   `POST /api/collab/roundtables/{id}/seats/{seat_id}/retry` endpoint (in-place `-T1` retry
     *   without consuming `interject_count` or the 6-round cap), falling back to targeted
     *   `/interject` ONLY when an older server truly lacks the route (non-business HTTP 404/405/501).
     *   Structured business 404s (`not_found` / `seat_not_found`) are surfaced directly without fallback.
     * - When [allowDirectRetry] is false (e.g. `DONE` roundtable follow-up), sends a targeted
     *   `/interject` directly.
     */
    fun retryRoundtableSeat(
        roundtableId: String,
        seat: io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableSeat,
        topic: String,
        allowDirectRetry: Boolean = true,
        hostTag: HostTag = hostTagProvider()
    ): io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableInterjectResult {
        val safeId = encodeUrlPathSegment(roundtableId)
        val rawSeatId = seat.seatId.trim()
        if (allowDirectRetry && rawSeatId.isNotEmpty()) {
            val base = requireBaseUrl()
            val safeSeatId = encodeUrlPathSegment(rawSeatId)
            val retryClient = client.newBuilder()
                .readTimeout(25, TimeUnit.SECONDS)
                .callTimeout(30, TimeUnit.SECONDS)
                .build()
            val req = newReq("$base/api/collab/roundtables/$safeId/seats/$safeSeatId/retry", hostTag)
                .post("{}".toRequestBody(jsonMedia))
                .build()
            retryClient.newCall(req).execute().use { resp ->
                val raw = resp.body?.string().orEmpty()
                if (resp.isSuccessful) {
                    return io.qzz.ifly.agychat.Wave3AndroidLogic.RoundtableInterjectResult(
                        ok = true,
                        roundtable = AgyJsonParser.parseRoundtableRecordFromJson(raw)
                    )
                }
                val cls = classifyRoundtableHttpError(
                    httpCode = resp.code,
                    contentType = resp.header("Content-Type"),
                    body = raw,
                    legacyUnsupportedMessage = "当前电脑端版本暂不支持单席原地重试"
                )
                if (!cls.isLegacyRouteMissing) {
                    val msg = if (cls.errorCode == "forbidden_in_temp_web" && !cls.hasServerMessage) {
                        "公网临时网页会话不支持单席重试派发"
                    } else if (cls.errorCode == "invalid_state" && !cls.hasServerMessage) {
                        "当前圆桌状态不支持原地重试，请在下方追问"
                    } else {
                        cls.readableMessage
                    }
                    throw IOException(msg)
                }
                // True legacy route missing (non-business 404/405/501): fall back to targeted `/interject`.
            }
        }
        val target = seat.alias.trim().trimStart('@').ifEmpty { rawSeatId }
        val mention = if (target.isNotEmpty()) "@$target " else ""
        val prompt = "${mention}上一轮未收到你的回复，请围绕议题「${topic.take(60)}」补充你的核心观点与建议。"
        return interjectRoundtable(
            roundtableId = roundtableId,
            content = prompt,
            targetSeats = if (target.isNotEmpty()) listOf(target) else emptyList(),
            triggerRound = true,
            autoConverge = true,
            hostTag = hostTag
        )
    }

    // =========================================================================
    // Wave 3: Federation M3.5 One-Shot Approval Tickets (W3-D)
    // =========================================================================

    fun fetchFedApprovals(
        hostTag: HostTag = hostTagProvider()
    ): List<io.qzz.ifly.agychat.Wave3AndroidLogic.FedPendingApprovalItem> {
        val base = requireBaseUrl()
        val fastClient = client.newBuilder().callTimeout(6, TimeUnit.SECONDS).build()
        val req = newReq("$base/api/fed/approvals", hostTag).get().build()
        fastClient.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            if (resp.code == 404 || resp.code == 405) return emptyList()
            if (!resp.isSuccessful) return emptyList()
            val obj = runCatching { JSONObject(raw) }.getOrNull() ?: return emptyList()
            val arr = obj.optJSONArray("approvals") ?: obj.optJSONArray("items") ?: return emptyList()
            val out = mutableListOf<io.qzz.ifly.agychat.Wave3AndroidLogic.FedPendingApprovalItem>()
            for (i in 0 until arr.length()) {
                val a = arr.optJSONObject(i) ?: continue
                val id = a.optString("approval_id", "").trim()
                if (id.isEmpty()) continue
                out.add(
                    io.qzz.ifly.agychat.Wave3AndroidLogic.FedPendingApprovalItem(
                        approvalId = id,
                        commandPreview = a.optString("command_preview", ""),
                        fromHostHandle = a.optString("from_host_handle", ""),
                        reqId = a.optString("req_id", ""),
                        wtPid = a.optLong("wt_pid", 0L),
                        actionHash = a.optString("action_hash", ""),
                        expiresAtMs = a.optLong("expires_at_ms", 0L)
                    )
                )
            }
            return out
        }
    }

    fun decideFedApproval(
        approvalId: String,
        decision: String, // "approve" | "deny"
        expectedActionHash: String,
        hostTag: HostTag = hostTagProvider()
    ): io.qzz.ifly.agychat.Wave3AndroidLogic.FedApprovalDecideResult {
        val base = requireBaseUrl()
        val safeId = URLEncoder.encode(approvalId.trim(), "UTF-8")
        val payload = JSONObject().apply {
            put("decision", decision)
            put("expected_action_hash", expectedActionHash)
        }
        val req = newReq("$base/api/fed/approvals/$safeId/decide", hostTag)
            .post(payload.toString().toRequestBody(jsonMedia))
            .build()
        client.newCall(req).execute().use { resp ->
            val raw = resp.body?.string().orEmpty()
            val obj = runCatching { JSONObject(raw) }.getOrNull()
            if (resp.isSuccessful && (obj == null || obj.optBoolean("ok", true))) {
                return io.qzz.ifly.agychat.Wave3AndroidLogic.FedApprovalDecideResult(
                    ok = true,
                    httpCode = resp.code,
                    message = obj?.optString("message", "").orEmpty(),
                    ticketTtlSec = obj?.optInt("ticket_ttl_sec", 120) ?: 120
                )
            }
            return io.qzz.ifly.agychat.Wave3AndroidLogic.FedApprovalDecideResult(
                ok = false,
                httpCode = resp.code,
                code = obj?.optString("code", "").orEmpty(),
                message = obj?.optString("message", "").orEmpty()
                    .ifBlank { obj?.optString("error", "").orEmpty() }
                    .ifBlank { "HTTP ${resp.code}" }
            )
        }
    }
}

class FedApiException(
    val httpCode: Int,
    val errorCode: String,
    val ruleId: String = "",
    val runState: String = "",
    val rawBody: String = "",
    override val message: String = "HTTP $httpCode"
) : IOException(message)

internal fun buildMonitorQuery(
    conversationId: String = "",
    rootConversationId: String = "",
    wtPid: Long = 0L,
    includeRbuild: Boolean = false,
    subagentHistoryLimit: Int? = null,
    taskHistoryLimit: Int? = null
): String {
    val parts = mutableListOf<String>()
    if (conversationId.isNotBlank()) {
        parts.add("conversation_id=${URLEncoder.encode(conversationId, "UTF-8")}")
    }
    if (rootConversationId.isNotBlank()) {
        parts.add("root_conversation_id=${URLEncoder.encode(rootConversationId, "UTF-8")}")
    }
    if (wtPid > 0L) {
        parts.add("pid=$wtPid")
    }
    if (includeRbuild) {
        parts.add("include_rbuild=1")
    }
    if (subagentHistoryLimit != null && subagentHistoryLimit > 0) {
        parts.add("subagent_history_limit=${subagentHistoryLimit.coerceIn(1, 200)}")
    }
    if (taskHistoryLimit != null && taskHistoryLimit > 0) {
        parts.add("task_history_limit=${taskHistoryLimit.coerceIn(1, 200)}")
    }
    return if (parts.isEmpty()) "" else "?" + parts.joinToString("&")
}
