package io.qzz.ifly.agychat.voice

import io.qzz.ifly.agychat.data.AgyJsonParser
import java.util.Locale

/**
 * Validated UI navigation command pushed over `/api/voice/chat` SSE (`event: ui_action`).
 * Read-only navigation only: opens settings pages/sheets or switches to a target session.
 */
data class VoiceUiAction(
    val actionId: String,
    val turnId: String = "",
    val type: String,
    val targetId: String = "",
    val section: String = "",
    val targetKind: String = "",
    val hasAgy: Boolean = false,
    val wtPid: Long = 0L,
    val conversationId: String = "",
    val title: String = "",
    val cwd: String = "",
    val alreadyFocused: Boolean = false,
    val switchVoiceFocus: Boolean = false,
    val spokenHint: String = "",
    val issuedAtMs: Long = 0L,
    val expiresAtMs: Long = 0L
)

/**
 * Deterministic Android routing decision produced by [VoiceUiActionLogic.classifyAndroidUiRoute].
 */
sealed class AndroidUiRoute {
    data class HostScopeBlocked(
        val targetId: String,
        val boundHostId: String,
        val activeHostId: String
    ) : AndroidUiRoute()

    data class Unsupported(
        val reason: String,
        val targetId: String = ""
    ) : AndroidUiRoute()

    data class GlobalSheet(
        val targetId: String,
        val targetHostId: String,
        val initialTab: Int = 0
    ) : AndroidUiRoute()

    data class MainActivityPanel(
        val targetId: String
    ) : AndroidUiRoute()

    data class GlobalActivity(
        val targetId: String
    ) : AndroidUiRoute()

    data class VoicePluginSettings(
        val targetId: String,
        val section: String
    ) : AndroidUiRoute()

    data object VoiceAudioRoute : AndroidUiRoute()

    data class SessionPanel(
        val targetId: String,
        val targetHostId: String,
        val wtPid: Long,
        val conversationId: String,
        val title: String,
        val cwd: String
    ) : AndroidUiRoute()

    data class OpenChatSession(
        val targetHostId: String,
        val wtPid: Long,
        val conversationId: String,
        val title: String,
        val cwd: String,
        val alreadyFocused: Boolean
    ) : AndroidUiRoute()

    data class OpenTerminalSession(
        val targetHostId: String,
        val wtPid: Long,
        val title: String
    ) : AndroidUiRoute()
}

/**
 * Thread-safe bounded LRU deduplicator + expiry gate for `ui_action` events (default 64 entries).
 */
class VoiceUiActionDeduper(
    private val maxEntries: Int = VoiceUiActionLogic.MAX_DEDUP_ENTRIES
) {
    private val lock = Any()
    private val seen = LinkedHashMap<String, Long>(maxEntries.coerceAtLeast(1), 0.75f, true)

    fun shouldAccept(action: VoiceUiAction, nowMs: Long = System.currentTimeMillis()): Boolean {
        val id = action.actionId.trim()
        if (id.isEmpty()) return false
        if (VoiceUiActionLogic.isExpired(action, nowMs)) return false
        synchronized(lock) {
            if (seen.containsKey(id)) return false
            seen[id] = action.expiresAtMs
            val cap = maxEntries.coerceAtLeast(1)
            while (seen.size > cap) {
                val eldest = seen.entries.iterator().next().key
                seen.remove(eldest)
            }
            return true
        }
    }

    fun size(): Int = synchronized(lock) { seen.size }

    fun clear() {
        synchronized(lock) { seen.clear() }
    }
}

/**
 * Pure-JVM logic for parsing, validating, deduplicating and classifying voice `ui_action` events.
 * Strictly zero `org.json` / Android framework imports so unit tests execute directly on JVM.
 */
object VoiceUiActionLogic {

    const val TYPE_OPEN_SETTINGS = "open_settings"
    const val TYPE_OPEN_SESSION = "open_session"

    const val TARGET_KIND_CHAT = "chat"
    const val TARGET_KIND_TERMINAL = "terminal"

    const val DEFAULT_TTL_MS = 60_000L
    const val MAX_DEDUP_ENTRIES = 64

    // 2.1 Global settings, connection & federation panels (16)
    const val TARGET_APPEARANCE_THEME = "appearance_theme"
    const val TARGET_SOUND_SETTINGS = "sound_settings"
    const val TARGET_HOST_MANAGER = "host_manager"
    const val TARGET_HOST_CONNECTION = "host_connection"
    const val TARGET_P2P_STRATEGY = "p2p_strategy"
    const val TARGET_AUTO_RETRY = "auto_retry"
    const val TARGET_RELAY_QUOTA = "relay_quota"
    const val TARGET_WEB_SESSIONS = "web_sessions"
    const val TARGET_FEDERATION_HUB = "federation_hub"
    const val TARGET_FEDERATION_AUDIT = "federation_audit"
    const val TARGET_ROUNDTABLE_HUB = "roundtable_hub"
    const val TARGET_DOCTOR_HEALTH = "doctor_health"
    const val TARGET_DIAG_LOGS = "diag_logs"
    const val TARGET_DOWNLOADS = "downloads"
    const val TARGET_BETA_CHANNEL = "beta_channel"
    const val TARGET_ABOUT_UPGRADE = "about_upgrade"

    // 2.2 Voice plugin & call settings (8, Android voiceBeta exclusive)
    const val TARGET_VOICE_SETTINGS = "voice_settings"
    const val TARGET_VOICE_MODELS = "voice_models"
    const val TARGET_VOICE_BARGEIN = "voice_bargein"
    const val TARGET_VOICE_VOICEPRINT = "voice_voiceprint"
    const val TARGET_VOICE_AUDIO_ROUTE = "voice_audio_route"
    const val TARGET_VOICE_TTS_AND_NAME = "voice_tts_and_name"
    const val TARGET_VOICE_PC_MODEL = "voice_pc_model"
    const val TARGET_VOICE_PERF_TRACE = "voice_perf_trace"

    // 2.3 Session-level panels (6)
    const val TARGET_SESSION_ROLE = "session_role"
    const val TARGET_SESSION_ALIAS = "session_alias"
    const val TARGET_SESSION_FED_EXPOSURE = "session_fed_exposure"
    const val TARGET_SESSION_FILES = "session_files"
    const val TARGET_SESSION_MONITOR = "session_monitor"
    const val TARGET_SESSION_TERMINAL = "session_terminal"

    // Secondary section anchors
    const val SECTION_MODELS = "models"
    const val SECTION_BARGE_IN = "barge_in"
    const val SECTION_VOICEPRINT = "voiceprint"
    const val SECTION_VOICE_TTS = "voice_tts"
    const val SECTION_PC_ROUTE = "pc_route"
    const val SECTION_PERF_TRACE = "perf_trace"
    const val SECTION_PERSONAL_RULES = "personal_rules"
    const val SECTION_AUDIT = "audit"

    val GLOBAL_SETTING_TARGETS: Set<String> = setOf(
        TARGET_APPEARANCE_THEME,
        TARGET_SOUND_SETTINGS,
        TARGET_HOST_MANAGER,
        TARGET_HOST_CONNECTION,
        TARGET_P2P_STRATEGY,
        TARGET_AUTO_RETRY,
        TARGET_RELAY_QUOTA,
        TARGET_WEB_SESSIONS,
        TARGET_FEDERATION_HUB,
        TARGET_FEDERATION_AUDIT,
        TARGET_ROUNDTABLE_HUB,
        TARGET_DOCTOR_HEALTH,
        TARGET_DIAG_LOGS,
        TARGET_DOWNLOADS,
        TARGET_BETA_CHANNEL,
        TARGET_ABOUT_UPGRADE
    )

    val VOICE_BETA_TARGETS: Set<String> = setOf(
        TARGET_VOICE_SETTINGS,
        TARGET_VOICE_MODELS,
        TARGET_VOICE_BARGEIN,
        TARGET_VOICE_VOICEPRINT,
        TARGET_VOICE_AUDIO_ROUTE,
        TARGET_VOICE_TTS_AND_NAME,
        TARGET_VOICE_PC_MODEL,
        TARGET_VOICE_PERF_TRACE
    )

    val SESSION_PANEL_TARGETS: Set<String> = setOf(
        TARGET_SESSION_ROLE,
        TARGET_SESSION_ALIAS,
        TARGET_SESSION_FED_EXPOSURE,
        TARGET_SESSION_FILES,
        TARGET_SESSION_MONITOR,
        TARGET_SESSION_TERMINAL
    )

    /** 6 host-scoped sheets that must fail closed when active host != voice bound host. */
    val HOST_SCOPED_SHEET_TARGETS: Set<String> = setOf(
        TARGET_AUTO_RETRY,
        TARGET_WEB_SESSIONS,
        TARGET_FEDERATION_HUB,
        TARGET_FEDERATION_AUDIT,
        TARGET_ROUNDTABLE_HUB,
        TARGET_DOCTOR_HEALTH
    )

    val ALL_KNOWN_TARGETS: Set<String> =
        GLOBAL_SETTING_TARGETS + VOICE_BETA_TARGETS + SESSION_PANEL_TARGETS

    val KNOWN_VOICE_SETTINGS_SECTIONS: Set<String> = setOf(
        SECTION_MODELS,
        SECTION_BARGE_IN,
        SECTION_VOICEPRINT,
        SECTION_VOICE_TTS,
        SECTION_PC_ROUTE,
        SECTION_PERF_TRACE,
        SECTION_PERSONAL_RULES
    )

    fun parseVoiceUiActionJson(
        raw: String,
        nowMs: Long = System.currentTimeMillis()
    ): VoiceUiAction? {
        if (raw.isBlank()) return null
        val map = AgyJsonParser.parseJsonObjectMapOrNull(raw) ?: return null

        val actionId = map.strField("action_id").trim()
        if (actionId.isEmpty()) return null

        val type = map.strField("type").trim().lowercase(Locale.US)
        if (type != TYPE_OPEN_SETTINGS && type != TYPE_OPEN_SESSION) return null

        val turnId = map.strField("turn_id").trim()
        val targetId = map.strField("target_id").trim().lowercase(Locale.US)
        val section = map.strField("section").trim().lowercase(Locale.US)
        val rawKind = map.strField("target_kind").trim().lowercase(Locale.US)
        val hasAgy = map.boolField("has_agy", false)
        val wtPid = map.longField("wt_pid", 0L).coerceAtLeast(0L)
        val conversationId = map.strField("conversation_id").trim()
        val title = map.strField("title").trim().take(64)
        val cwd = map.strField("cwd").trim().take(512)
        val alreadyFocused = map.boolField("already_focused", false)
        val switchVoiceFocus = map.boolField("switch_voice_focus", false)
        val spokenHint = map.strField("spoken_hint").trim().take(256)
        val issuedAtMs = map.longField("issued_at_ms", 0L).coerceAtLeast(0L)
        val rawExpiresAtMs = map.longField("expires_at_ms", 0L).coerceAtLeast(0L)
        val expiresAtMs = when {
            rawExpiresAtMs > 0L -> rawExpiresAtMs
            issuedAtMs > 0L -> issuedAtMs + DEFAULT_TTL_MS
            else -> nowMs + DEFAULT_TTL_MS
        }

        val normalizedKind = when (type) {
            TYPE_OPEN_SETTINGS -> {
                if (targetId !in ALL_KNOWN_TARGETS) return null
                if (rawKind.isNotEmpty() && rawKind != TARGET_KIND_CHAT && rawKind != TARGET_KIND_TERMINAL) {
                    return null
                }
                rawKind
            }
            TYPE_OPEN_SESSION -> {
                if (wtPid <= 0L && conversationId.isEmpty()) return null
                when (rawKind) {
                    TARGET_KIND_CHAT -> TARGET_KIND_CHAT
                    TARGET_KIND_TERMINAL -> TARGET_KIND_TERMINAL
                    "" -> if (hasAgy || conversationId.isNotEmpty()) TARGET_KIND_CHAT else TARGET_KIND_TERMINAL
                    else -> return null
                }
            }
            else -> return null
        }

        return VoiceUiAction(
            actionId = actionId,
            turnId = turnId,
            type = type,
            targetId = targetId,
            section = section,
            targetKind = normalizedKind,
            hasAgy = hasAgy,
            wtPid = wtPid,
            conversationId = conversationId,
            title = title,
            cwd = cwd,
            alreadyFocused = alreadyFocused,
            switchVoiceFocus = switchVoiceFocus,
            spokenHint = spokenHint,
            issuedAtMs = issuedAtMs,
            expiresAtMs = expiresAtMs
        )
    }

    fun isExpired(action: VoiceUiAction, nowMs: Long = System.currentTimeMillis()): Boolean {
        return action.expiresAtMs > 0L && nowMs >= action.expiresAtMs
    }

    fun resolveTargetHostId(boundHostId: String, activeHostId: String): String {
        return boundHostId.trim().ifBlank { activeHostId.trim() }
    }

    fun isHostScopeMismatch(
        targetId: String,
        boundHostId: String,
        activeHostId: String
    ): Boolean {
        if (targetId !in HOST_SCOPED_SHEET_TARGETS) return false
        val bound = boundHostId.trim()
        val active = activeHostId.trim()
        return bound.isNotEmpty() && bound != active
    }

    fun resolveVoiceSettingsSection(targetId: String, rawSection: String): String {
        val clean = rawSection.trim().lowercase(Locale.US)
        if (clean in KNOWN_VOICE_SETTINGS_SECTIONS) return clean
        return when (targetId) {
            TARGET_VOICE_MODELS -> SECTION_MODELS
            TARGET_VOICE_BARGEIN -> SECTION_BARGE_IN
            TARGET_VOICE_VOICEPRINT -> SECTION_VOICEPRINT
            TARGET_VOICE_TTS_AND_NAME -> SECTION_VOICE_TTS
            TARGET_VOICE_PC_MODEL -> SECTION_PC_ROUTE
            TARGET_VOICE_PERF_TRACE -> SECTION_PERF_TRACE
            else -> ""
        }
    }

    fun shouldDeferVoiceFocusSwitch(action: VoiceUiAction): Boolean {
        return action.type == TYPE_OPEN_SESSION &&
            action.switchVoiceFocus &&
            action.hasAgy &&
            action.wtPid > 0L
    }

    fun classifyAndroidUiRoute(
        action: VoiceUiAction,
        isVoiceBetaSupported: Boolean,
        boundHostId: String,
        activeHostId: String,
        isVoiceCallRunning: Boolean
    ): AndroidUiRoute {
        val targetHostId = resolveTargetHostId(boundHostId, activeHostId)

        if (action.type == TYPE_OPEN_SESSION) {
            val isTerminal = action.targetKind == TARGET_KIND_TERMINAL ||
                (!action.hasAgy && action.targetKind != TARGET_KIND_CHAT && action.conversationId.isBlank())
            return if (isTerminal) {
                if (action.wtPid <= 0L) {
                    AndroidUiRoute.Unsupported("missing_terminal_pid")
                } else {
                    AndroidUiRoute.OpenTerminalSession(
                        targetHostId = targetHostId,
                        wtPid = action.wtPid,
                        title = action.title
                    )
                }
            } else {
                if (action.wtPid <= 0L && action.conversationId.isBlank()) {
                    AndroidUiRoute.Unsupported("missing_session_target")
                } else {
                    AndroidUiRoute.OpenChatSession(
                        targetHostId = targetHostId,
                        wtPid = action.wtPid,
                        conversationId = action.conversationId,
                        title = action.title,
                        cwd = action.cwd,
                        alreadyFocused = action.alreadyFocused
                    )
                }
            }
        }

        if (action.type != TYPE_OPEN_SETTINGS) {
            return AndroidUiRoute.Unsupported("unknown_action_type", action.targetId)
        }

        val targetId = action.targetId
        if (targetId in VOICE_BETA_TARGETS) {
            if (!isVoiceBetaSupported) {
                return AndroidUiRoute.Unsupported("voice_beta_required", targetId)
            }
            if (targetId == TARGET_VOICE_AUDIO_ROUTE) {
                return if (isVoiceCallRunning) {
                    AndroidUiRoute.VoiceAudioRoute
                } else {
                    AndroidUiRoute.Unsupported("voice_call_not_running", targetId)
                }
            }
            return AndroidUiRoute.VoicePluginSettings(
                targetId = targetId,
                section = resolveVoiceSettingsSection(targetId, action.section)
            )
        }

        if (targetId in HOST_SCOPED_SHEET_TARGETS) {
            if (isHostScopeMismatch(targetId, boundHostId, activeHostId)) {
                return AndroidUiRoute.HostScopeBlocked(
                    targetId = targetId,
                    boundHostId = boundHostId.trim(),
                    activeHostId = activeHostId.trim()
                )
            }
            if (targetHostId.isBlank()) {
                return AndroidUiRoute.Unsupported("no_active_host", targetId)
            }
            val initialTab = when (targetId) {
                TARGET_FEDERATION_AUDIT -> 1
                TARGET_FEDERATION_HUB -> if (action.section == SECTION_AUDIT) 1 else 0
                else -> 0
            }
            return AndroidUiRoute.GlobalSheet(
                targetId = targetId,
                targetHostId = targetHostId,
                initialTab = initialTab
            )
        }

        return when (targetId) {
            TARGET_HOST_MANAGER,
            TARGET_HOST_CONNECTION -> AndroidUiRoute.MainActivityPanel(targetId)

            TARGET_DIAG_LOGS,
            TARGET_DOWNLOADS -> AndroidUiRoute.GlobalActivity(targetId)

            TARGET_APPEARANCE_THEME,
            TARGET_SOUND_SETTINGS,
            TARGET_P2P_STRATEGY,
            TARGET_RELAY_QUOTA,
            TARGET_BETA_CHANNEL,
            TARGET_ABOUT_UPGRADE -> AndroidUiRoute.GlobalSheet(
                targetId = targetId,
                targetHostId = targetHostId
            )

            in SESSION_PANEL_TARGETS -> AndroidUiRoute.SessionPanel(
                targetId = targetId,
                targetHostId = targetHostId,
                wtPid = action.wtPid,
                conversationId = action.conversationId,
                title = action.title,
                cwd = action.cwd
            )

            else -> AndroidUiRoute.Unsupported("unknown_target", targetId)
        }
    }

    private fun Map<String, Any?>.strField(key: String): String {
        return when (val v = this[key]) {
            null -> ""
            is String -> v
            else -> ""
        }
    }

    private fun Map<String, Any?>.boolField(key: String, default: Boolean): Boolean {
        return when (val v = this[key]) {
            is Boolean -> v
            is String -> when (v.trim().lowercase(Locale.US)) {
                "true" -> true
                "false" -> false
                else -> default
            }
            else -> default
        }
    }

    private fun Map<String, Any?>.longField(key: String, default: Long): Long {
        return when (val v = this[key]) {
            is Long -> v
            is Int -> v.toLong()
            is Number -> v.toLong()
            is String -> v.trim().toLongOrNull() ?: default
            else -> default
        }
    }
}
