package io.qzz.ifly.agychat

import android.Manifest
import android.animation.ObjectAnimator
import android.animation.ValueAnimator
import android.content.ClipData
import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.ColorStateList
import android.content.res.Configuration
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.ColorFilter
import android.graphics.Paint
import android.graphics.Path
import android.graphics.PixelFormat
import android.graphics.Rect
import android.graphics.RectF
import android.graphics.Typeface
import android.graphics.drawable.Drawable
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.InsetDrawable
import android.graphics.drawable.RippleDrawable
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.SystemClock
import android.text.Editable
import android.text.SpannableStringBuilder
import android.text.Spanned
import android.text.TextUtils
import android.text.TextWatcher
import android.util.LruCache
import android.view.ActionMode
import android.view.Gravity
import android.view.HapticFeedbackConstants
import android.view.LayoutInflater
import android.view.Menu
import android.view.MenuItem
import android.view.MotionEvent
import android.view.TouchDelegate
import android.view.View
import android.view.ViewConfiguration
import android.view.ViewGroup
import android.view.ViewTreeObserver
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.HorizontalScrollView
import android.widget.ImageButton
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.TextView
import android.widget.Toast
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.core.app.ActivityCompat
import androidx.core.content.ContextCompat
import androidx.core.graphics.ColorUtils
import androidx.core.view.ContentInfoCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsAnimationCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import androidx.lifecycle.Lifecycle
import androidx.recyclerview.widget.DiffUtil
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.RecyclerView
import com.google.android.material.bottomsheet.BottomSheetBehavior
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import com.google.android.material.checkbox.MaterialCheckBox
import com.google.android.material.snackbar.Snackbar
import io.noties.markwon.AbstractMarkwonPlugin
import io.noties.markwon.Markwon
import io.noties.markwon.MarkwonConfiguration
import io.noties.markwon.core.MarkwonTheme
import io.noties.markwon.ext.strikethrough.StrikethroughPlugin
import io.qzz.ifly.agychat.data.AgyAnswerItem
import io.qzz.ifly.agychat.data.AgyJsonParser
import io.qzz.ifly.agychat.data.AgyChatItem
import io.qzz.ifly.agychat.data.AgyChatTool
import io.qzz.ifly.agychat.data.AgyPendingQuestion
import io.qzz.ifly.agychat.data.AgyPlanStep
import io.qzz.ifly.agychat.data.AgySessionEntry
import io.qzz.ifly.agychat.data.AgySlashCommand
import io.qzz.ifly.agychat.data.AgyTabSummary
import io.qzz.ifly.agychat.data.ApkInspectResult
import io.qzz.ifly.agychat.data.ApkInstallComparison
import io.qzz.ifly.agychat.data.ApkInspector
import io.qzz.ifly.agychat.data.ChatIncrementalSyncLogic
import io.qzz.ifly.agychat.data.ChatSessionStore
import io.qzz.ifly.agychat.data.ChatSnapshot
import io.qzz.ifly.agychat.data.DownloadTask
import io.qzz.ifly.agychat.data.DownloadTaskStore
import io.qzz.ifly.agychat.data.FedActiveTurnSummary
import io.qzz.ifly.agychat.data.FedApiException
import io.qzz.ifly.agychat.data.FedExposedSessionSummary
import io.qzz.ifly.agychat.data.FedExposureSummary
import io.qzz.ifly.agychat.data.FedHostStatusView
import io.qzz.ifly.agychat.data.OptimisticPrompt
import io.qzz.ifly.agychat.data.PendingAuthPrompt
import io.qzz.ifly.agychat.data.ResumeMetaView
import io.qzz.ifly.agychat.data.SessionNotifier
import io.qzz.ifly.agychat.data.SessionRoleSummary
import io.qzz.ifly.agychat.data.SessionStateHelper
import io.qzz.ifly.agychat.data.SessionTeamInfo
import io.qzz.ifly.agychat.data.TabRoundtableState
import io.qzz.ifly.agychat.databinding.ActivityChatBinding
import io.qzz.ifly.agychat.databinding.ItemChatAssistantBinding
import io.qzz.ifly.agychat.databinding.ItemChatToolBinding
import io.qzz.ifly.agychat.databinding.ItemChatUserBinding
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.lang.ref.Reference
import java.lang.ref.WeakReference
import java.net.URLDecoder
import java.util.Locale

class ChatActivity : AppCompatActivity() {
    companion object {
        const val EXTRA_HOST_ID = "host_id"
        const val EXTRA_CONV_ID = "conv_id"
        const val EXTRA_WT_PID = "wt_pid"
        const val EXTRA_TITLE = "title"
        const val EXTRA_CWD = "cwd"
        const val EXTRA_INITIAL_SEARCH_QUERY = "initial_search_query"
        const val EXTRA_JUMP_SEQ = "jump_seq"
        const val EXTRA_FOCUS_REVIEW = "focus_review"
        const val EXTRA_OPEN_SESSION_PANEL = "open_session_panel"
        private val RECEIVE_IMAGE_MIME_TYPES = arrayOf(
            "image/*",
            "image/png",
            "image/jpeg",
            "image/webp",
            "image/gif"
        )
        internal val codeHighlightCache = android.util.LruCache<String, CharSequence>(48)
    }

    private lateinit var binding: ActivityChatBinding
    private lateinit var markwon: Markwon
    private lateinit var inlineAudioPlayer: ChatInlineAudioPlayer
    private lateinit var selectionController: SelectionActionController
    private lateinit var adapter: ChatMessageAdapter
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)

    private lateinit var warmSession: ChatSessionStore.WarmSession
    private var boundHostId: String = ""
    private var boundEpoch: Long = 0L
    private var conversationId: String = ""
    private var boundPid: Long = 0L

    internal fun isVoiceCallTargetChat(hostId: String, wtPid: Long, convId: String): Boolean {
        if (activeSessionKind != "main") return false
        if (hostId.isNotBlank() && boundHostId.isNotBlank() && hostId != boundHostId) return false
        if (wtPid > 0L && boundPid > 0L) return wtPid == boundPid
        if (convId.isNotBlank() && conversationId.isNotBlank()) return convId == conversationId
        return false
    }

    internal fun openVoiceRequestedPanel(targetId: String) {
        if (isFinishing || isDestroyed) return
        GlobalMoreSheetHelper.dismissAllMenuSheets(this)
        when (targetId.trim()) {
            io.qzz.ifly.agychat.voice.VoiceUiActionLogic.TARGET_SESSION_ROLE -> openSessionRoleSheet()
            io.qzz.ifly.agychat.voice.VoiceUiActionLogic.TARGET_SESSION_ALIAS -> showEditTitleSheet(focusAlias = true)
            io.qzz.ifly.agychat.voice.VoiceUiActionLogic.TARGET_SESSION_FED_EXPOSURE -> openFedExposureSheetForCurrentSession()
            io.qzz.ifly.agychat.voice.VoiceUiActionLogic.TARGET_SESSION_FILES -> openSessionFilesSheet()
            io.qzz.ifly.agychat.voice.VoiceUiActionLogic.TARGET_SESSION_MONITOR -> openMonitorSheet(MonitorSheetHelper.TAB_TASKS)
            io.qzz.ifly.agychat.voice.VoiceUiActionLogic.TARGET_SESSION_TERMINAL -> openEmbeddedTerminal()
        }
    }
    private var rootConversationId: String = ""
    private var rootBoundPid: Long = 0L
    private var rootTitle: String = ""
    private var activeSessionKind: String = "main" // main | subagent | btw
    private var activeSideTitle: String = ""
    private var cwd: String = ""
    private var runState: String = "idle"
    private var mainRunState: String = "idle"
    private var stateReason: String = ""
    private var stateSeq: Long = 0L
    private var reviewKind: String = ""
    private var reviewTargetSeq: Int = 0
    private var pendingFocusReview: Boolean = false
    private var reviewEntrySnapshotSeq: Long = 0L
    private var reviewEntryWsAlreadyLive: Boolean = false
    private var autoFocusedReviewKey: String = ""
    private var reviewStatePillClickable: Boolean = false
    private val dismissingStateKeys = mutableSetOf<String>()
    private var userScrolledUp = false
    private var firstLoadDone = false
    private var isSending = false
    private var hasMoreHistory = false
    private var isLoadingMore = false
    private var suppressDraftSave = false
    private var lastQueueRenderKey: String = ""
    private var lastPendingImagesKey: String = ""
    private var lastImagePreviewClickMs: Long = 0L
    private var returnedFromTerminal: Boolean = false
    private var isActivityStarted: Boolean = false
    private val pageSize = 25
    private val pendingImageUris = mutableListOf<Uri>()
    private val inFlightSendingImageUris = mutableSetOf<String>()
    private val maxPendingImages = 4
    private var inFlightPastedImages = 0
    private var chatSearchMatches: List<Int> = emptyList()
    private var chatSearchIndex: Int = -1
    private var chatSearchJob: Job? = null
    private var pendingJumpSeq: Int = -1
    private var pendingInitialSearchQuery: String = ""
    private var jumpBackfillJob: Job? = null
    private var loadOlderJob: Job? = null
    private var historyWindowGen: Long = 0L
    private var slashCatalog: List<AgySlashCommand> = emptyList()
    private var slashCatalogKey: String = ""
    private var slashCatalogJob: Job? = null
    private var mentionTabsFetchJob: Job? = null
    private var teamRefreshJob: Job? = null
    private var headerBadgeTickerJob: Job? = null
    private var lastMentionTabsFetchMs: Long = 0L
    private var pendingOpenMentionSheet: Boolean = false
    private var activeMentionSheetUpdater: ((List<AgyTabSummary>) -> Unit)? = null
    private val topPullLoadMoreDetector = TopPullLoadMoreDetector()
    private var slashDismissedText: String = ""
    private var lastSlashRenderKey: String = ""
    private var monitorPulseAnim: ObjectAnimator? = null
    private var lastMonitorActiveCount: Int = -1
    private var currentTeamInfo: SessionTeamInfo? = null
    private var floatingNavDock: ChatFloatingNavDockHelper? = null
    private var composerVoiceController: io.qzz.ifly.agychat.voice.ComposerVoiceController? = null
    private var runningSendMode = io.qzz.ifly.agychat.voice.VoiceWave2Logic.RunningSendMode.QUEUE
    private var lastRunningBarRenderedSig: String? = null
    private var lastVoiceUndoNotifiedForSession: Boolean = false
    private val dictationMicPermLauncher = registerForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { granted ->
        if (granted) {
            composerVoiceController?.onMicPermissionGranted()
        } else {
            composerVoiceController?.onMicPermissionDenied()
        }
    }
    private var cachedProtoCtxHostId: String = ""
    private var cachedProtoCtxActiveCid: String = ""
    private var cachedProtoCtxSelfAlias: String = ""
    private var cachedProtoCtxPayloadRef: io.qzz.ifly.agychat.data.ConversationsPayload? = null
    private var cachedProtoCtxTeamRef: SessionTeamInfo? = null
    private var cachedProtoCtxValue: AgentProtocolParseContext? = null
    private var isResumingConversation: Boolean = false
    private data class ResumeCwdProbeEntry(
        val exists: Boolean,
        val failed: Boolean,
        val atElapsedMs: Long
    )
    private val resumeCwdExistsCache = LruCache<String, ResumeCwdProbeEntry>(64)
    private val resumeCwdProbeInFlight = mutableSetOf<String>()
    private var activeCustomResumeSheet: BottomSheetDialog? = null
    private var activeRoleSheet: BottomSheetDialog? = null
    private var activeAliasSheet: BottomSheetDialog? = null
    private var activeBtwSheet: BottomSheetDialog? = null
    private var activeSessionFilesSheet: BottomSheetDialog? = null
    private var returnToLatestJob: Job? = null
    private var chatRoundtableChip: TextView? = null
    private var openingRoundtableId: String = ""
    private var openRoundtableJob: Job? = null

    private data class FedAlertCardState(
        val info: FedUiHelper.RecoveryInfo,
        val pendingCommand: FedUiHelper.DirectCrossHostCommand? = null
    )

    private data class FedTrackedJob(
        val reqId: String,
        val targetHost: String,
        val targetSession: String,
        var state: String = "OPEN",
        var queued: Boolean = false,
        var resultBody: String = "",
        var errorCode: String = "",
        var errorMessage: String = "",
        var ruleId: String = "",
        var redactedCount: Int = 0,
        var redactedCategories: Map<String, Int> = emptyMap(),
        var expanded: Boolean = false,
        var polling: Boolean = false,
        var cancelling: Boolean = false
    )

    private var fedHostsFetchJob: Job? = null
    private var fedStage2DebounceJob: Job? = null
    private var fedStage2FetchingHandle: String = ""
    private var fedStage2FetchError: String = ""
    private var activeFedAlert: FedAlertCardState? = null
    private val activeFedJobs = mutableListOf<FedTrackedJob>()
    private var pinnedOverride: Boolean? = null
    private var isPinToggling: Boolean = false
    private var pinToggleSeq: Long = 0L

    private val previewFileLauncher = registerForActivityResult(
        ActivityResultContracts.StartActivityForResult()
    ) { res ->
        if (res.resultCode == RESULT_OK) {
            val app = AgyChatApp.instance
            val resHostId = res.data?.getStringExtra(FilePreviewActivity.EXTRA_HOST_ID).orEmpty()
            if ((resHostId.isNotBlank() && resHostId != boundHostId) ||
                app.getActiveHostId() != boundHostId ||
                app.currentHostEpoch() != boundEpoch
            ) {
                return@registerForActivityResult
            }
            val quoted = res.data?.getStringExtra(FilePreviewActivity.EXTRA_QUOTED_PATH).orEmpty().trim()
            if (quoted.isNotEmpty() && !isFinishing && !isDestroyed) {
                insertQuotedPathIntoInput(formatDisplayPath(quoted))
            }
        }
    }

    private val voicePermissionLauncher = registerForActivityResult(
        ActivityResultContracts.RequestMultiplePermissions()
    ) { grants ->
        val micOk = grants[Manifest.permission.RECORD_AUDIO] == true ||
            ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED
        if (micOk) {
            startInlineVoiceCallForCurrentSession()
        } else {
            Toast.makeText(this, "需要麦克风权限才能发起语音通话", Toast.LENGTH_LONG).show()
        }
    }

    private var voiceWaveAnimJob: Job? = null
    private var lastConsumedVoiceDraftSeq: Long = 0L
    private var inlineVoiceComposerEditMode: Boolean = false
    private var lastInlineMicMuted: Boolean? = null
    private var lastInlineMicRouteKey: String = ""
    private var lastInlineSpeakerRoute: Int = -1 // 0=earpiece, 1=speaker, 2=bt, 3=wired
    private var lastHandledInlineSpeakerIgnoredSeq: Long = 0L
    private var inlineSpeakerIgnoredUntilMs: Long = 0L
    private var inlineSpeakerIgnoredResetRunnable: Runnable? = null

    private val pickImagesLauncher = registerForActivityResult(
        ActivityResultContracts.PickMultipleVisualMedia(4)
    ) { uris ->
        if (uris.isNullOrEmpty()) return@registerForActivityResult
        if (activeSessionKind != "main" || boundPid <= 0L) {
            Toast.makeText(this, "请先在电脑终端恢复对话后再发送图片", Toast.LENGTH_SHORT).show()
            return@registerForActivityResult
        }
        if (isSending) {
            Toast.makeText(this, "正在发送中，请稍候", Toast.LENGTH_SHORT).show()
            return@registerForActivityResult
        }
        val availableSlots = maxPendingImages - (pendingImageUris.size + inFlightPastedImages)
        if (availableSlots <= 0) {
            Toast.makeText(this, "单条消息最多附加 $maxPendingImages 张图片", Toast.LENGTH_SHORT).show()
            return@registerForActivityResult
        }
        val truncatedByLimit = uris.size > availableSlots
        val toImport = uris.take(availableSlots)
        val targetSession = warmSession
        val importCount = toImport.size
        inFlightPastedImages += importCount
        updateActionButton()

        val protectedUris = ChatSessionStore.allReferencedDraftImageUris() +
            pendingImageUris.map { it.toString() } +
            inFlightSendingImageUris
        scope.launch(Dispatchers.IO) {
            var accounted = true
            try {
                val imported = mutableListOf<Uri>()
                try {
                    for (src in toImport) {
                        ensureActive()
                        val cached = ChatImageHelper.cachePastedImageUri(
                            context = this@ChatActivity,
                            sourceUri = src,
                            protectedUris = protectedUris
                        )
                        if (cached != null) imported.add(cached)
                    }
                } catch (ce: CancellationException) {
                    ChatImageHelper.cleanupPastedImageFilesAsync(this@ChatActivity, imported)
                    throw ce
                }

                withContext(Dispatchers.Main) {
                    if (accounted) {
                        inFlightPastedImages = (inFlightPastedImages - importCount).coerceAtLeast(0)
                        accounted = false
                    }
                    if (isFinishing || isDestroyed ||
                        isSending ||
                        warmSession !== targetSession ||
                        activeSessionKind != "main" ||
                        boundPid <= 0L
                    ) {
                        ChatImageHelper.cleanupPastedImageFilesAsync(this@ChatActivity, imported)
                        if (!isFinishing && !isDestroyed) {
                            updateActionButton()
                        }
                        return@withContext
                    }

                    val existingHashes = pendingImageUris.mapNotNull {
                        ChatImageHelper.pastedImageHash(this@ChatActivity, it)
                    }.toMutableSet()
                    var added = 0
                    var duplicateCount = 0
                    val unusedCleanup = mutableListOf<Uri>()
                    for (u in imported) {
                        val h = ChatImageHelper.pastedImageHash(this@ChatActivity, u)
                        if (pendingImageUris.contains(u) || (h != null && !existingHashes.add(h))) {
                            duplicateCount++
                            unusedCleanup.add(u)
                            continue
                        }
                        if (pendingImageUris.size >= maxPendingImages) {
                            unusedCleanup.add(u)
                            continue
                        }
                        pendingImageUris.add(u)
                        added++
                    }
                    if (unusedCleanup.isNotEmpty()) {
                        ChatImageHelper.cleanupPastedImageFilesAsync(this@ChatActivity, unusedCleanup)
                    }
                    if (added > 0) {
                        persistPendingImagesToWarmSession()
                        renderPendingImagesPanel()
                        updateActionButton()
                        if (truncatedByLimit || unusedCleanup.size > duplicateCount) {
                            Toast.makeText(
                                this@ChatActivity,
                                "单条消息最多附加 $maxPendingImages 张图片",
                                Toast.LENGTH_SHORT
                            ).show()
                        }
                    } else {
                        updateActionButton()
                        if (duplicateCount > 0) {
                            Toast.makeText(this@ChatActivity, "该图片已在待发送列表中", Toast.LENGTH_SHORT).show()
                        } else {
                            Toast.makeText(this@ChatActivity, "无法读取所选图片", Toast.LENGTH_SHORT).show()
                        }
                    }
                }
            } finally {
                if (accounted) {
                    withContext(NonCancellable + Dispatchers.Main.immediate) {
                        inFlightPastedImages = (inFlightPastedImages - importCount).coerceAtLeast(0)
                        if (!isFinishing && !isDestroyed) {
                            updateActionButton()
                        }
                    }
                }
            }
        }
    }

    private val sessionListener = object : ChatSessionStore.WarmSession.Listener {
        override fun onSessionUpdated(session: ChatSessionStore.WarmSession, isIncremental: Boolean) {
            if (isFinishing || isDestroyed) return
            syncFromWarmSession(isIncremental)
        }

        override fun onConnectionStatus(text: String) {
            if (isFinishing || isDestroyed) return
            val wsFailed = text.contains("断开") || text.contains("失败") ||
                text.contains("重置") || text.contains("重试")
            if (!firstLoadDone) {
                hideChatRunDot()
                binding.tvChatSubtitle.text = text
                binding.tvChatSubtitle.setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.status_amber_text))
                updateChatStateOverlay(connectionHint = text)
            } else {
                updateModeBars()
            }
            // If WS failed before delivering the initial authoritative snapshot (including when
            // messages were pre-hydrated from encrypted disk cache), promote HTTP reconcile now.
            if (wsFailed && isActivityStarted && !warmSession.initialized &&
                jumpBackfillJob == null && initialLoadJob?.isActive != true
            ) {
                cancelInitialHttpFallback()
                fetchInitialChatForCurrentSession()
            }
        }

        override fun onConversationReplaced(
            newConversationId: String,
            newTitle: String,
            snap: ChatSnapshot
        ) {
            if (isFinishing || isDestroyed) return
            if (!isActivityStarted) {
                warmSession.pendingReplacement = ChatSessionStore.PendingReplacement(
                    newConversationId = newConversationId,
                    newTitle = newTitle,
                    snapshot = snap
                )
                return
            }
            switchToConversation(
                newConvId = newConversationId,
                newTitle = newTitle,
                initialSnapshot = snap,
                forceResetBlank = newConversationId.isBlank()
            )
        }
    }

    private var activeQuestionKey: String = ""
    private var initialLoadError: String = ""
    private var initialLoadJob: Job? = null
    private var initialHttpFallbackJob: Job? = null
    private var lastSendOrStopActionAtMs: Long = 0L
    private var currentPendingQuestion: AgyPendingQuestion? = null
    private val questionStates = mutableListOf<QuestionDraftState>()
    private var currentAuthPrompt: PendingAuthPrompt? = null
    private var tuiConfirmSubmittingPromptId: String = ""
    private var activeAuthSheet: BottomSheetDialog? = null
    private var dismissedAuthPromptId: String = ""
    private var authSheetOpen: Boolean = false
    private var authSheetGen: Long = 0L
    private var awaitingOAuthReturn: Boolean = false
    private var awaitingOAuthPaused: Boolean = false
    private var awaitingOAuthPromptId: String = ""

    private data class QuestionDraftState(
        val selectedIndices: MutableSet<Int> = linkedSetOf(),
        var useOther: Boolean = false,
        var otherText: String = ""
    )

    private var lastNavBottom = 0
    private var lastImeBottom = 0
    private var lastAppliedBottom = 0
    private var globalLayoutListener: ViewTreeObserver.OnGlobalLayoutListener? = null

    private val hostSwitchListener = object : HostSwitchListener {
        override fun onHostSwitched(newHostId: String, newEpoch: Long) {
            if (!isFinishing && !isDestroyed) {
                finish()
            }
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val app = AgyChatApp.instance
        boundHostId = intent.getStringExtra(EXTRA_HOST_ID).orEmpty().ifBlank { app.getActiveHostId() }
        boundEpoch = app.currentHostEpoch()
        if (boundHostId.isBlank() || boundHostId != app.getActiveHostId()) {
            finish()
            return
        }

        WindowCompat.setDecorFitsSystemWindows(window, false)
        ThemeHelper.applySystemBars(this)
        ThemeHelper.applyScreenSecurity(this)
        binding = ActivityChatBinding.inflate(layoutInflater)
        setContentView(binding.root)

        setupInsetsAndImeLifting()

        conversationId = intent.getStringExtra(EXTRA_CONV_ID).orEmpty()
        boundPid = intent.getLongExtra(EXTRA_WT_PID, 0L)
        rootConversationId = conversationId
        rootBoundPid = boundPid
        cwd = intent.getStringExtra(EXTRA_CWD).orEmpty()
        val initTitle = UiFormatHelper.cleanDisplayTitle(intent.getStringExtra(EXTRA_TITLE)).ifBlank { "终端对话" }
        pendingInitialSearchQuery = intent.getStringExtra(EXTRA_INITIAL_SEARCH_QUERY).orEmpty().trim()
        pendingJumpSeq = intent.getIntExtra(EXTRA_JUMP_SEQ, -1)
        val hasSearchJumpOnEntry = pendingJumpSeq > 0 || pendingInitialSearchQuery.isNotBlank()
        pendingFocusReview = !hasSearchJumpOnEntry && intent.getBooleanExtra(EXTRA_FOCUS_REVIEW, false)
        val pendingVoiceSessionPanel = intent.getStringExtra(EXTRA_OPEN_SESSION_PANEL).orEmpty().trim()
        if (pendingVoiceSessionPanel.isNotEmpty()) {
            intent.removeExtra(EXTRA_OPEN_SESSION_PANEL)
        }
        rootTitle = initTitle
        binding.tvChatTitle.text = initTitle
        warmSession = ChatSessionStore.getOrCreate(conversationId, boundPid, initTitle, hostId = boundHostId)
        reviewEntrySnapshotSeq = warmSession.authoritativeSnapshotSeq
        reviewEntryWsAlreadyLive = warmSession.initialized && warmSession.wsConnected && !warmSession.needsStateResync
        if (!warmSession.initialized) {
            val cachedPayload = ChatSessionStore.getCachedConversations(boundHostId)
            val cachedTab = cachedPayload?.tabs?.firstOrNull { t ->
                (conversationId.isNotBlank() && t.conversationId == conversationId) ||
                    (boundPid > 0L && t.wtPid == boundPid)
            }
            if (cachedTab != null) {
                runState = cachedTab.runState.ifBlank { SessionStateHelper.STATE_IDLE }
                mainRunState = cachedTab.effectiveMainRunState()
                stateReason = cachedTab.stateReason
                stateSeq = cachedTab.stateSeq
                val normReview = AgyJsonParser.normalizeReviewMeta(runState, cachedTab.reviewKind, cachedTab.reviewTargetSeq)
                reviewKind = normReview.reviewKind
                reviewTargetSeq = normReview.reviewTargetSeq
            } else if (conversationId.isNotBlank()) {
                val cachedConv = cachedPayload?.conversations?.firstOrNull { it.conversationId == conversationId }
                if (cachedConv != null) {
                    runState = cachedConv.runState.ifBlank { SessionStateHelper.STATE_IDLE }
                    mainRunState = cachedConv.mainRunState.ifBlank { runState }
                    stateReason = cachedConv.stateReason
                    stateSeq = cachedConv.stateSeq
                    val normReview = AgyJsonParser.normalizeReviewMeta(runState, cachedConv.reviewKind, cachedConv.reviewTargetSeq)
                    reviewKind = normReview.reviewKind
                    reviewTargetSeq = normReview.reviewTargetSeq
                }
            }
        } else {
            runState = warmSession.runState
            mainRunState = ChatStateDecoupler.resolveMainRunState(warmSession.mainRunState, warmSession.runState)
            stateReason = warmSession.stateReason
            stateSeq = warmSession.stateSeq
            val normReview = AgyJsonParser.normalizeReviewMeta(runState, warmSession.reviewKind, warmSession.reviewTargetSeq)
            reviewKind = normReview.reviewKind
            reviewTargetSeq = normReview.reviewTargetSeq
        }
        app.addHostSwitchListener(hostSwitchListener)

        markwon = Markwon.builder(this)
            .usePlugin(StrikethroughPlugin.create())
            .usePlugin(ListMetaMarkwonPlugin())
            .usePlugin(object : AbstractMarkwonPlugin() {
                override fun configureTheme(builder: MarkwonTheme.Builder) {
                    val dp = resources.displayMetrics.density
                    builder
                        .linkColor(ContextCompat.getColor(this@ChatActivity, R.color.accent_blue))
                        .codeBackgroundColor(ContextCompat.getColor(this@ChatActivity, R.color.bg_code_inline))
                        .codeBlockBackgroundColor(ContextCompat.getColor(this@ChatActivity, R.color.bg_code_block))
                        .codeTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_code_block))
                        .codeBlockTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_code_block))
                        .codeBlockMargin((10 * dp).toInt())
                        .blockQuoteColor(ContextCompat.getColor(this@ChatActivity, R.color.accent_blue))
                        .blockQuoteWidth((3 * dp).toInt())
                        .thematicBreakColor(ContextCompat.getColor(this@ChatActivity, R.color.border_subtle))
                }

                override fun configureConfiguration(builder: MarkwonConfiguration.Builder) {
                    builder.linkResolver { view, link ->
                        handleMarkdownLink(view.context, link)
                    }
                }
            })
            .build()

        inlineAudioPlayer = ChatInlineAudioPlayer(this) { HostTag(boundHostId, boundEpoch) }
        scope.launch {
            var lastErrorShown = ""
            inlineAudioPlayer.state.collect { st ->
                if (isFinishing || isDestroyed) return@collect
                updateVisibleInlineAudioCards(st)
                if (st.errorMessage.isNotBlank() && st.errorMessage != lastErrorShown) {
                    lastErrorShown = st.errorMessage
                    Toast.makeText(this@ChatActivity, st.errorMessage, Toast.LENGTH_SHORT).show()
                } else if (st.errorMessage.isBlank()) {
                    lastErrorShown = ""
                }
            }
        }

        setupSelectionActionController()

        adapter = ChatMessageAdapter(
            markwon = markwon,
            scope = scope,
            hostTagProvider = { HostTag(boundHostId, boundEpoch) },
            expandedToolIds = warmSession.expandedToolIds,
            expandedThinkingIds = warmSession.expandedThinkingIds,
            expandedRoundtableMsgIds = warmSession.expandedRoundtableMsgIds,
            inlineAudioPlayer = inlineAudioPlayer,
            selectionController = selectionController,
            onSaveAudioFile = { remotePath, fileName -> showAudioDownloadSheet(remotePath, fileName) },
            onDownloadFile = { remotePath, msgCreatedAtMs -> confirmAndDownloadFile(remotePath, msgCreatedAtMs) },
            onPreviewImage = { remotePath, galleryPaths ->
                val name = formatDisplayPath(remotePath).substringAfterLast('\\').substringAfterLast('/').ifBlank { "image.png" }
                openInAppPreviewRemote(remotePath, name, galleryRemotePaths = galleryPaths)
            },
            onOpenUrl = { url -> handleMarkdownLink(this, url) },
            onCopyText = { text -> copyToClipboard(text) },
            onFreeSelectText = { title, text, quoteSeq, quoteRole, isCodeSnippet, codeLang, sourceItem ->
                showFreeSelectDialog(title, text, quoteSeq, quoteRole, isCodeSnippet, codeLang, sourceItem)
            },
            onShareReply = { item -> openShareSheetForReply(item) },
            onQuoteItem = { item -> quoteChatItem(item) },
            onJumpToQuoteSeq = { seq -> jumpToMessageSeq(seq.toInt()) },
            onCopyLocalPath = { ref -> copyLocalPathRef(ref) },
            onUserLongPress = { item -> showUserMessageMenu(item) },
            onOptimisticClick = { opt -> handleOptimisticTap(opt) },
            onLoadMoreClick = { loadOlderMessages() },
            protocolParseContextProvider = { buildAgentProtocolParseContext() },
            onEnterRoundtable = { rtId, onNotFound -> openRoundtableRoomById(rtId, onNotFound) }
        ).apply {
            onTogglePlanSteps = {
                if (!isFinishing && !isDestroyed && ::warmSession.isInitialized) {
                    warmSession.planStepsCollapsed = !warmSession.planStepsCollapsed
                    val isRunning = (boundPid > 0L || activeSessionKind != "main") &&
                        runState == "running" && warmSession.pendingQuestion == null
                    val showFooter = isRunning || warmSession.planSteps.isNotEmpty()
                    updatePlanSteps(warmSession.planSteps, warmSession.planStepsCollapsed, showFooter, isRunning)
                }
            }
        }
        val lm = LinearLayoutManager(this).apply { stackFromEnd = true }
        binding.rvMessages.layoutManager = lm
        binding.rvMessages.adapter = adapter
        binding.rvMessages.itemAnimator = null

        floatingNavDock = ChatFloatingNavDockHelper(
            context = this,
            hostFrame = binding.frameChatMessages,
            recyclerView = binding.rvMessages,
            prefs = AgyChatApp.instance.prefs,
            lifecycleOwner = this,
            onScrollToBottom = { scrollToBottom() },
            onUserJumpRequested = { _, ordinal, total ->
                if (ordinal < total) {
                    userScrolledUp = true
                }
                binding.rvMessages.post {
                    if (!isFinishing && !isDestroyed) {
                        userScrolledUp = binding.rvMessages.canScrollVertically(1)
                    }
                }
            }
        )
        adapter.onRealUserPositionsChanged = { positions ->
            floatingNavDock?.updateRealUserMessagePositions(positions)
        }

        binding.rvMessages.addOnScrollListener(object : RecyclerView.OnScrollListener() {
            override fun onScrollStateChanged(rv: RecyclerView, newState: Int) {
                if (newState == RecyclerView.SCROLL_STATE_DRAGGING) {
                    if (pendingJumpSeq > 0 || jumpBackfillJob != null) {
                        cancelPendingJump()
                    }
                    if (lastAppliedBottom > lastNavBottom + 40) {
                        hideKeyboard()
                    }
                }
            }

            override fun onScrolled(rv: RecyclerView, dx: Int, dy: Int) {
                val canScrollDown = rv.canScrollVertically(1)
                userScrolledUp = canScrollDown

                if (dy < 0 && hasMoreHistory && !isLoadingMore && firstLoadDone) {
                    val firstVisible = lm.findFirstVisibleItemPosition()
                    if (firstVisible in 0..3) {
                        loadOlderMessages()
                    }
                }
            }
        })

        // Fix P1-ANDROID-LOADMORE-SCROLL: when already at top edge or short list
        // (`!rv.canScrollVertically(-1)`), downward pull produces `dy == 0` in OnScrollListener.
        // Observe touch events non-intrusively (always returning false) to trigger older history
        // loading once per explicit user downward pull exceeding touchSlop.
        val pullTouchSlop = android.view.ViewConfiguration.get(this).scaledTouchSlop.toFloat()
        binding.rvMessages.addOnItemTouchListener(object : RecyclerView.SimpleOnItemTouchListener() {
            override fun onInterceptTouchEvent(rv: RecyclerView, e: android.view.MotionEvent): Boolean {
                val firstVisible = lm.findFirstVisibleItemPosition()
                val canScrollUp = rv.canScrollVertically(-1)
                when (e.actionMasked) {
                    android.view.MotionEvent.ACTION_DOWN -> {
                        topPullLoadMoreDetector.onActionDown(
                            x = e.x,
                            y = e.y,
                            canScrollUp = canScrollUp,
                            firstVisiblePosition = firstVisible,
                            hasMoreHistory = hasMoreHistory,
                            isLoadingMore = isLoadingMore,
                            firstLoadDone = firstLoadDone
                        )
                    }
                    android.view.MotionEvent.ACTION_MOVE -> {
                        if (topPullLoadMoreDetector.onActionMove(
                                x = e.x,
                                y = e.y,
                                touchSlop = pullTouchSlop,
                                canScrollUp = canScrollUp,
                                firstVisiblePosition = firstVisible,
                                hasMoreHistory = hasMoreHistory,
                                isLoadingMore = isLoadingMore,
                                firstLoadDone = firstLoadDone
                            )
                        ) {
                            loadOlderMessages()
                        }
                    }
                    android.view.MotionEvent.ACTION_POINTER_DOWN,
                    android.view.MotionEvent.ACTION_UP,
                    android.view.MotionEvent.ACTION_CANCEL -> {
                        topPullLoadMoreDetector.onActionUpOrCancel()
                    }
                }
                return false
            }
        })

        binding.btnBack.setOnClickListener { finish() }
        binding.tvChatFedBadge.setOnClickListener { openFedExposureSheetForCurrentSession() }
        binding.ivFedTurnIcon.setImageDrawable(
            FedUiHelper.buildTintedIcon(
                this,
                R.drawable.ic_fed_lock,
                ContextCompat.getColor(this, R.color.fed_blue_text),
                16f
            )
        )
        binding.btnFedTakeover.background = FedUiHelper.buildPillRippleDrawable(
            context = this,
            fillColor = ContextCompat.getColor(this, R.color.fed_red_bg),
            strokeColor = ContextCompat.getColor(this, R.color.fed_red_border),
            rippleColor = ContextCompat.getColor(this, R.color.fed_ripple_red),
            cornerRadiusDp = 999f
        )
        val dpInit = resources.displayMetrics.density
        binding.btnFedTakeover.setPaddingRelative(
            (10 * dpInit).toInt(), (6 * dpInit).toInt(), (10 * dpInit).toInt(), (6 * dpInit).toInt()
        )
        binding.btnFedTakeover.setOnClickListener {
            val turn = resolveCurrentActiveFedTurn() ?: return@setOnClickListener
            if (boundPid <= 0L) return@setOnClickListener
            FedSheetHelper.showFedForceTakeoverConfirm(
                activity = this,
                scope = scope,
                wtPid = boundPid,
                turn = turn,
                onDone = {
                    if (::warmSession.isInitialized) {
                        warmSession.activeFedTurn = null
                        warmSession.activeFedTurnSynced = true
                    }
                    updateTeamBadgeUi()
                }
            )
        }
        refreshFedHostsForChat()
        binding.btnChatStateRetry.setOnClickListener { retryInitialChatLoad() }
        if (!warmSession.initialized) {
            updateChatStateOverlay()
        }
        binding.btnQuotePreviewClear.setOnClickListener { clearPendingQuote() }
        binding.barQuotePreview.setOnClickListener {
            val seq = warmSession.pendingQuote?.seq ?: 0L
            if (seq > 0L) {
                jumpToMessageSeq(seq.toInt())
            }
        }
        binding.btnAttachImage.setOnClickListener { openImagePicker() }
        binding.btnMentionSession.setOnClickListener { showMentionSessionSheet() }
        binding.btnVoiceCall.setOnClickListener { openDirectVoiceCall() }
        binding.btnModeQueue.setOnClickListener {
            if (runningSendMode != io.qzz.ifly.agychat.voice.VoiceWave2Logic.RunningSendMode.QUEUE) {
                it.performHapticFeedback(HapticFeedbackConstants.KEYBOARD_TAP)
                runningSendMode = io.qzz.ifly.agychat.voice.VoiceWave2Logic.RunningSendMode.QUEUE
                updateActionButton()
            }
        }
        binding.btnModeSteer.setOnClickListener {
            if (runningSendMode != io.qzz.ifly.agychat.voice.VoiceWave2Logic.RunningSendMode.STEER) {
                it.performHapticFeedback(HapticFeedbackConstants.KEYBOARD_TAP)
                runningSendMode = io.qzz.ifly.agychat.voice.VoiceWave2Logic.RunningSendMode.STEER
                updateActionButton()
            }
        }
        setupInlineVoiceCallDock()
        setupComposerVoiceController()
        refreshVoiceCallEnvironment()
        updateVoiceCallButtonVisibility(refreshGlobalBanner = true)
        if (::binding.isInitialized && ::warmSession.isInitialized) {
            updateActionButton()
        }
        binding.btnAuthPromptAction.setOnClickListener {
            currentAuthPrompt?.let { prompt ->
                if (prompt.kind == "tui_confirm") {
                    if (prompt.options.any { it.key == "trust" }) {
                        submitTuiConfirmOption(prompt, "trust")
                    }
                } else {
                    openAuthPromptSheet(prompt)
                }
            }
        }
        binding.btnAuthPromptCancel.setOnClickListener {
            val prompt = currentAuthPrompt
            if (prompt != null && prompt.kind == "tui_confirm" && prompt.options.any { it.key == "exit" }) {
                confirmTuiExitOption(prompt)
            } else {
                cancelCurrentAuthPrompt()
            }
        }
        val showAuthDetail = View.OnClickListener {
            currentAuthPrompt?.let { showAuthPromptDetailDialog(it) }
        }
        binding.cardPendingAuthPrompt.setOnClickListener(showAuthDetail)
        binding.tvAuthPromptHint.setOnClickListener(showAuthDetail)
        val longPressSendOptions = View.OnLongClickListener {
            val txt = binding.etMessage.text.toString().trim()
            if (pendingImageUris.isEmpty() && !isSending && inFlightPastedImages == 0) {
                val (isBtw, btwQuestion) = parseBtwCommand(txt)
                if (isBtw) {
                    clearInputAndDraft(preserveQuote = true)
                    hideSlashSuggestions()
                    openBtwSheet(btwQuestion)
                    return@OnLongClickListener true
                }
            }
            if ((txt.isNotEmpty() || pendingImageUris.isNotEmpty()) &&
                boundPid > 0L &&
                !isSending &&
                inFlightPastedImages == 0
            ) {
                if (isTuiConfirmBlocking()) return@OnLongClickListener true
                showSendOptionsDialog(txt)
                true
            } else false
        }
        binding.btnSend.setOnClickListener { onPrimaryActionClicked() }
        binding.btnSend.setOnLongClickListener(longPressSendOptions)
        binding.btnSendModePrimary.setOnClickListener { onPrimaryActionClicked() }
        binding.btnSendModePrimary.setOnLongClickListener(longPressSendOptions)
        binding.cardResumeMetaPreview.setOnClickListener {
            if (!isResumingConversation && !isCurrentAStudioSession()) {
                showCustomResumeDialog()
            }
        }
        binding.btnResumeCustom.setOnClickListener {
            if (!isResumingConversation && !isCurrentAStudioSession()) {
                showCustomResumeDialog()
            }
        }
        binding.btnResumeConv.setOnClickListener {
            if (isResumingConversation) return@setOnClickListener
            val targetConvId = conversationId.trim()
            val isAStudio = isCurrentAStudioSession()
            val (fbCmd, fbArgs) = if (isAStudio) "" to "" else resolveLocalFallbackResumeLaunch(targetConvId)
            val displayLabel = if (isAStudio) {
                "AStudio"
            } else {
                val meta = resolveSessionResumeMeta(targetConvId)
                val prov = resumeProviderForConversation(targetConvId)
                compactResumeCmdLabel(meta.resumeCmd.ifBlank { fbCmd }, prov)
            }
            // Send empty cwd/command/args with fallback_* so server-remembered session meta is never shadowed.
            resumeConversation(
                command = "",
                args = "",
                targetCwd = "",
                fallbackCommand = fbCmd,
                fallbackArgs = fbArgs,
                saveAsDefault = false,
                clearDefault = false,
                displayCmdHint = displayLabel
            )
        }
        binding.btnResumeConv.setOnLongClickListener {
            if (!isResumingConversation && !isCurrentAStudioSession()) {
                showCustomResumeDialog()
            }
            true
        }
        binding.llChatHeader.contentDescription = "点击编辑标题与别名，长按设置角色"
        binding.llChatHeader.setOnClickListener {
            if (activeSessionKind == "main" && (conversationId.isNotBlank() || boundPid > 0L)) {
                showEditTitleSheet(focusAlias = false)
            } else {
                openMonitorSheet(MonitorSheetHelper.TAB_SESSIONS)
            }
        }
        binding.llChatHeader.setOnLongClickListener {
            if (activeSessionKind == "main" && (conversationId.isNotBlank() || boundPid > 0L)) {
                openSessionRoleSheet()
                true
            } else {
                false
            }
        }
        binding.tvChatRoleBadge.setOnClickListener {
            if (activeSessionKind == "main") {
                openSessionRoleSheet()
            }
        }
        binding.llChatAliasChip.setOnClickListener {
            if (activeSessionKind != "main") return@setOnClickListener
            val curAlias = resolveCurrentSessionAlias()
            if (curAlias.isNotEmpty()) {
                showEditTitleSheet(focusAlias = true)
            } else {
                val cid = rootConversationId.ifBlank { conversationId }
                if (cid.isNotBlank()) {
                    UiFormatHelper.copySessionCode(this, cid)
                }
            }
        }
        binding.tvChatCtxBadge.setOnClickListener {
            openMonitorSheet(MonitorSheetHelper.TAB_CONTEXT)
        }
        binding.btnChatDismissState.setOnClickListener { dismissCurrentSessionState() }
        binding.tvChatTaskBadge.setOnClickListener { showActiveTasksSheet() }
        binding.tvChatTimerBadge.setOnClickListener { showActiveTimersSheet() }
        binding.tvChatTeamBadge.setOnClickListener { showTeamSquadSheet() }
        binding.btnChatTerminal.setOnClickListener { openEmbeddedTerminal() }
        binding.btnChatMonitor.setOnClickListener { openMonitorSheet() }
        binding.btnSwitchSideSession.setOnClickListener { openMonitorSheet(MonitorSheetHelper.TAB_SESSIONS) }
        binding.btnReturnMainSession.setOnClickListener { returnToMainSession() }
        binding.btnMoreActions.setOnClickListener { showControlsMenu() }
        styleSessionFilesAndHistoryBar()
        styleReviewBannerActions()
        binding.btnReviewLocate.setOnClickListener { focusPendingReviewTarget(userInitiated = true) }
        binding.btnReviewTerminal.setOnClickListener { openEmbeddedTerminal() }
        binding.btnReviewDismiss.setOnClickListener { dismissCurrentSessionState() }
        binding.btnChatSessionFiles.setOnClickListener { openSessionFilesSheet() }
        binding.btnHistoryBackToLatest.setOnClickListener { returnToLatestFromHistoryWindow(silent = false) }
        binding.btnQuestionCancel.setOnClickListener {
            sendControl("esc", "已发送跳过 (Esc)")
            binding.cardPendingQuestion.visibility = View.GONE
            activeQuestionKey = ""
            currentPendingQuestion = null
            updateModeBars()
        }
        binding.btnQuestionSubmit.setOnClickListener { submitPendingQuestion() }
        binding.llQueueHeader.setOnClickListener {
            warmSession.queueExpanded = !warmSession.queueExpanded
            renderQueuePanel()
        }
        binding.tvQueueClear.setOnClickListener {
            val count = warmSession.queuedPrompts.size
            if (count == 0) return@setOnClickListener
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "清空待发送队列？",
                message = "确定清空当前会话的 $count 条待发送消息吗？此操作会同步清空电脑端托管队列。",
                positiveText = "清空队列",
                isDangerous = true,
                onPositive = {
                    ChatSessionStore.clearQueuedPrompts(warmSession)
                    Toast.makeText(this, "已清空待发送队列", Toast.LENGTH_SHORT).show()
                }
            )
        }
        binding.tvSlashSuggestClose.setOnClickListener {
            slashDismissedText = binding.etMessage.text?.toString().orEmpty()
            hideSlashSuggestions()
        }
        binding.btnChatSearchClose.setOnClickListener { closeChatSearch() }
        binding.btnChatSearchClear.setOnClickListener {
            binding.etChatSearch.setText("")
            binding.etChatSearch.requestFocus()
        }
        binding.btnChatSearchPrev.setOnClickListener { stepChatSearch(-1) }
        binding.btnChatSearchNext.setOnClickListener { stepChatSearch(1) }
        binding.etChatSearch.setOnEditorActionListener { _, actionId, _ ->
            if (actionId == EditorInfo.IME_ACTION_SEARCH) {
                hideKeyboard()
                if (chatSearchMatches.isNotEmpty()) {
                    stepChatSearch(-1)
                } else {
                    updateChatSearchMatches(binding.etChatSearch.text?.toString().orEmpty(), jumpToLatest = true)
                }
                true
            } else {
                false
            }
        }
        binding.etChatSearch.addTextChangedListener(object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                val query = s?.toString().orEmpty()
                binding.btnChatSearchClear.visibility = if (query.isEmpty()) View.GONE else View.VISIBLE
                chatSearchJob?.cancel()
                if (query.isEmpty()) {
                    if (!isFinishing && !isDestroyed && binding.barChatSearch.visibility == View.VISIBLE) {
                        updateChatSearchMatches("", jumpToLatest = false)
                    }
                    return
                }
                chatSearchJob = scope.launch {
                    delay(120L)
                    if (!isFinishing && !isDestroyed && binding.barChatSearch.visibility == View.VISIBLE) {
                        updateChatSearchMatches(query, jumpToLatest = true)
                    }
                }
            }
        })

        // Restore per-session unsent draft text before attaching TextWatcher.
        // Baseline lastConsumedVoiceDraftSeq to current sticky StateFlow seq so opening a fresh
        // ChatActivity never resurrects a previously cleared/sent voice draft (P1-1).
        lastConsumedVoiceDraftSeq = io.qzz.ifly.agychat.voice.VoiceSessionService.state.value.handoffDraftSeq
        if (warmSession.draftText.isNotEmpty()) {
            suppressDraftSave = true
            binding.etMessage.setText(warmSession.draftText)
            binding.etMessage.setSelection(warmSession.draftText.length)
            suppressDraftSave = false
        }
        restorePendingImagesFromWarmSession()

        binding.etMessage.setOnEditorActionListener { _, actionId, _ ->
            if (actionId == android.view.inputmethod.EditorInfo.IME_ACTION_SEND &&
                composerVoiceController?.isDictating() == true
            ) {
                true
            } else {
                false
            }
        }
        binding.etMessage.setOnKeyListener { _, keyCode, event ->
            if (keyCode == android.view.KeyEvent.KEYCODE_ENTER &&
                composerVoiceController?.isDictating() == true
            ) {
                event?.action == android.view.KeyEvent.ACTION_DOWN || event?.action == android.view.KeyEvent.ACTION_UP
            } else {
                false
            }
        }

        binding.etMessage.addTextChangedListener(object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                val cur = s?.toString().orEmpty()
                if (composerVoiceController?.isDictating() == true) {
                    // Skip saveDraft(), slash parsing, and full toolbar rebuilds during live streaming dictation.
                    return
                }
                if (!suppressDraftSave && activeSessionKind == "main") {
                    ChatSessionStore.saveDraft(warmSession, cur)
                }
                composerVoiceController?.onComposerTextChanged(cur)
                if (slashDismissedText.isNotEmpty() && cur != slashDismissedText) {
                    slashDismissedText = ""
                }
                updateActionButton()
            }
        })

        setupInputImagePaste()

        // 0ms instant restore from warm in-memory cache if this conversation was opened before.
        if (pendingInitialSearchQuery.isNotBlank()) {
            binding.barChatSearch.visibility = View.VISIBLE
            binding.etChatSearch.setText(pendingInitialSearchQuery)
            binding.btnChatSearchClear.visibility = View.VISIBLE
            chatSearchJob?.cancel()
        }
        if (warmSession.initialized || warmSession.hydratedFromDiskCache) {
            syncFromWarmSession(isIncremental = false, restoringFromCache = true)
        } else {
            updateModeBars()
            renderQueuePanel()
            if (pendingJumpSeq > 0 && conversationId.isNotBlank()) {
                startJumpBackfillIfNeeded()
            } else if (conversationId.isNotBlank()) {
                ChatSessionStore.hydrateFromDiskCacheAsync(warmSession, HostTag(boundHostId, boundEpoch))
            }
        }
        if (savedInstanceState == null && pendingVoiceSessionPanel.isNotEmpty()) {
            binding.root.post {
                if (!isFinishing && !isDestroyed) {
                    openVoiceRequestedPanel(pendingVoiceSessionPanel)
                }
            }
        }
    }

    private fun hideKeyboard() {
        val imm = getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager ?: return
        imm.hideSoftInputFromWindow(binding.rootChat.windowToken, 0)
    }

    private fun copyToClipboard(text: String) {
        val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        cm.setPrimaryClip(ClipData.newPlainText("agy_msg", text))
        binding.rootChat.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
        Toast.makeText(this, "已复制到剪贴板", Toast.LENGTH_SHORT).show()
    }

    private fun setupSelectionActionController() {
        val dp = resources.displayMetrics.density
        val surfaceBg = ContextCompat.getColor(this, R.color.bg_surface)
        val borderColor = ContextCompat.getColor(this, R.color.border_subtle)
        val accentBlue = ContextCompat.getColor(this, R.color.accent_blue)

        // Capsule styling for outer rootChat selection bar (WCAG AA compliant in light & dark modes)
        binding.barSelectionActions.background = GradientDrawable().apply {
            setColor(surfaceBg)
            cornerRadius = 22f * dp
            setStroke((1 * dp).toInt().coerceAtLeast(1), borderColor)
        }
        val sharePill = RippleDrawable(
            ColorStateList.valueOf(Color.argb(64, 255, 255, 255)),
            GradientDrawable().apply {
                setColor(accentBlue)
                cornerRadius = 18f * dp
            },
            null
        )
        val insetV = (4 * dp).toInt()
        binding.btnSelShareCard.background = InsetDrawable(sharePill, 0, insetV, 0, insetV)
        // Restore horizontal padding after assigning InsetDrawable (setBackground overwrites view padding).
        binding.btnSelShareCard.setPaddingRelative((12 * dp).toInt(), insetV, (12 * dp).toInt(), insetV)

        // Enforce strict focus isolation on container + all children so clicks never clear TextView selection
        val nonFocusableViews = arrayOf<View>(
            binding.barSelectionActions,
            binding.tvSelectionCount,
            binding.viewSelDivider,
            binding.btnSelQuote,
            binding.btnSelShareCard,
            binding.btnSelClose
        )
        for (v in nonFocusableViews) {
            v.isFocusable = false
            v.isFocusableInTouchMode = false
        }

        selectionController = SelectionActionController(
            barContainer = binding.barSelectionActions,
            tvCount = binding.tvSelectionCount,
            viewDivider = binding.viewSelDivider,
            btnQuote = binding.btnSelQuote,
            btnShareCard = binding.btnSelShareCard,
            btnClose = binding.btnSelClose,
            canQuoteProvider = { canQuoteCurrentSession() },
            onQuoteSelection = { resolved ->
                setPendingQuote(
                    seq = resolved.meta.item.seq.toLong(),
                    role = resolved.meta.item.role.ifBlank { ChatQuoteHelper.ROLE_ASSISTANT },
                    rawText = resolved.markdown,
                    isSelection = true
                )
            },
            onShareSelection = { resolved ->
                openShareSheetForReply(
                    item = resolved.meta.item,
                    initialCustomMarkdown = resolved.markdown,
                    isSelection = true
                )
            },
            onSelectionEmptyHint = { msg ->
                Toast.makeText(this, msg, Toast.LENGTH_SHORT).show()
            }
        )
    }

    private fun wrapCodeMarkdown(code: String, lang: String): String {
        val fenceLen = maxOf(3, SpannedToMarkdown.longestBacktickRun(code) + 1)
        val fence = "`".repeat(fenceLen)
        val cleanLang = lang.trim()
        return "$fence$cleanLang\n$code\n$fence"
    }

    private fun showFreeSelectDialog(
        title: String,
        text: String,
        quoteSeq: Long = 0L,
        quoteRole: String = "",
        isCodeSnippet: Boolean = false,
        codeLang: String = "",
        sourceItem: AgyChatItem? = null
    ) {
        val dp = resources.displayMetrics.density
        val canQuote = quoteRole.isNotBlank() && canQuoteCurrentSession()
        val accentBlue = ContextCompat.getColor(this, R.color.accent_blue)
        val accentBlueText = ContextCompat.getColor(this, R.color.accent_blue_text)
        val textPrimary = ContextCompat.getColor(this, R.color.text_primary)
        val textSecondary = ContextCompat.getColor(this, R.color.text_secondary)
        val bgOptionSelected = ContextCompat.getColor(this, R.color.bg_option_selected)
        val bgCardTool = ContextCompat.getColor(this, R.color.bg_card_tool)
        val borderSubtle = ContextCompat.getColor(this, R.color.border_subtle)

        val (sheet, root) = ThemeHelper.createStyledSheet(this)
        // Lock dragging so selection handle drags never accidentally dismiss the sheet.
        // Do NOT overwrite setOnShowListener (ThemeHelper configures transparent background + EXPANDED).
        sheet.behavior.isDraggable = false
        if (root.childCount > 0) {
            root.getChildAt(0).visibility = View.GONE
        }

        // Top header row with 48dp Close button
        val headerRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, (6 * dp).toInt())
        }
        val tvTitle = TextView(this).apply {
            this.text = title
            textSize = 17f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(textPrimary)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val closeRipple = android.util.TypedValue()
        val hasCloseRipple = theme.resolveAttribute(android.R.attr.selectableItemBackgroundBorderless, closeRipple, true) && closeRipple.resourceId != 0
        val btnCloseTop = TextView(this).apply {
            this.text = "✕"
            textSize = 16f
            setTextColor(textSecondary)
            gravity = Gravity.CENTER
            contentDescription = "关闭"
            if (hasCloseRipple) setBackgroundResource(closeRipple.resourceId)
            isClickable = true
            isFocusable = false
            isFocusableInTouchMode = false
            setOnClickListener { sheet.dismiss() }
        }
        headerRow.addView(tvTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        headerRow.addView(btnCloseTop, LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()))
        root.addView(headerRow)

        // Real-time selection status banner
        val tvSelStatus = TextView(this).apply {
            this.text = "长按自由划选 · 底部按钮将自动切为「选中态」"
            textSize = 12f
            setTextColor(textSecondary)
            background = GradientDrawable().apply {
                setColor(bgCardTool)
                cornerRadius = 9f * dp
                setStroke((1 * dp).toInt().coerceAtLeast(1), borderSubtle)
            }
            setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt())
            isFocusable = false
            isFocusableInTouchMode = false
        }
        root.addView(
            tvSelStatus,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (8 * dp).toInt()
            }
        )

        var snapStart = -1
        var snapEnd = -1
        var snapTimeMs = 0L

        val tv = SelectionAwareTextView(this).apply {
            this.text = text
            textSize = 13f
            typeface = Typeface.MONOSPACE
            setTextColor(textPrimary)
            highlightColor = ContextCompat.getColor(this@ChatActivity, R.color.text_highlight)
            setLineSpacing(0f, 1.32f)
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            setTextIsSelectable(true)
        }
        val maxH = (resources.displayMetrics.heightPixels * 0.56f).toInt()
        val scroll = MaxHeightScrollView(this, maxH).apply {
            setBackgroundResource(R.drawable.bg_code_card)
            isVerticalScrollBarEnabled = true
            addView(tv)
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // Bottom 48dp three-button action bar (non-focusable to protect TextView selection)
        val btnRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (10 * dp).toInt(), 0, 0)
            isFocusable = false
            isFocusableInTouchMode = false
        }
        val btnHPad = (8 * dp).toInt()
        val btnMinH = (48 * dp).toInt()

        fun makeSheetActionButton(label: String): TextView = TextView(this).apply {
            this.text = label
            textSize = 13f
            setTypeface(typeface, Typeface.BOLD)
            gravity = Gravity.CENTER
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            minHeight = btnMinH
            setPadding(btnHPad, (10 * dp).toInt(), btnHPad, (10 * dp).toInt())
            isClickable = true
            isFocusable = false
            isFocusableInTouchMode = false
        }

        val btnQuote = if (canQuote) makeSheetActionButton("引用全文") else null
        val btnShare = makeSheetActionButton("分享卡片")
        val btnCopy = makeSheetActionButton("复制全部")

        fun styleButton(btn: TextView, primary: Boolean) {
            if (primary) {
                btn.setTextColor(Color.WHITE)
                btn.background = RippleDrawable(
                    ColorStateList.valueOf(Color.argb(64, 255, 255, 255)),
                    GradientDrawable().apply {
                        setColor(accentBlue)
                        cornerRadius = 12f * dp
                    },
                    null
                )
            } else {
                btn.setTextColor(textPrimary)
                btn.background = RippleDrawable(
                    ColorStateList.valueOf(Color.argb(36, 37, 99, 235)),
                    GradientDrawable().apply {
                        setColor(bgCardTool)
                        cornerRadius = 12f * dp
                        setStroke((1 * dp).toInt().coerceAtLeast(1), borderSubtle)
                    },
                    null
                )
            }
        }

        fun resolveSelectedText(): String? {
            val content = tv.text ?: return null
            val liveS = minOf(tv.selectionStart, tv.selectionEnd)
            val liveE = maxOf(tv.selectionStart, tv.selectionEnd)
            if (liveS >= 0 && liveE > liveS && liveE <= content.length) {
                val sub = content.subSequence(liveS, liveE).toString().trim()
                if (sub.isNotEmpty()) return sub
            }
            if (snapStart >= 0 && snapEnd > snapStart && snapEnd <= content.length &&
                SystemClock.elapsedRealtime() - snapTimeMs <= 600L
            ) {
                val sub = content.subSequence(snapStart, snapEnd).toString().trim()
                if (sub.isNotEmpty()) return sub
            }
            return null
        }

        fun updateSelectionButtons(selStart: Int, selEnd: Int) {
            val s = minOf(selStart, selEnd)
            val e = maxOf(selStart, selEnd)
            val content = tv.text ?: ""
            val hasSel = s >= 0 && e > s && e <= content.length
            if (hasSel) {
                snapStart = s
                snapEnd = e
                snapTimeMs = SystemClock.elapsedRealtime()
                val selStr = content.subSequence(s, e).toString()
                val statusLabel = if (isCodeSnippet) {
                    val lines = selStr.count { it == '\n' } + 1
                    "✓ 已选中代码 · $lines 行 · 按钮已自动切为「选中态」"
                } else {
                    "✓ 已选中 ${selStr.trim().length} 字 · 按钮已自动切为「选中态」"
                }
                tvSelStatus.text = statusLabel
                tvSelStatus.setTextColor(accentBlueText)
                (tvSelStatus.background as? GradientDrawable)?.apply {
                    setColor(bgOptionSelected)
                    setStroke((1 * dp).toInt().coerceAtLeast(1), ContextCompat.getColor(this@ChatActivity, R.color.border_alias_chip))
                }
                btnQuote?.text = "引用选中"
                btnShare.text = "↗\uFE0E 分享选中"
                btnCopy.text = "复制选中"
                btnQuote?.let { styleButton(it, primary = false) }
                styleButton(btnShare, primary = true)
                styleButton(btnCopy, primary = false)
            } else {
                tvSelStatus.text = "长按自由划选 · 底部按钮将自动切为「选中态」"
                tvSelStatus.setTextColor(textSecondary)
                (tvSelStatus.background as? GradientDrawable)?.apply {
                    setColor(bgCardTool)
                    setStroke((1 * dp).toInt().coerceAtLeast(1), borderSubtle)
                }
                btnQuote?.text = "引用全文"
                btnShare.text = "分享卡片"
                btnCopy.text = "复制全部"
                btnQuote?.let { styleButton(it, primary = false) }
                styleButton(btnShare, primary = false)
                styleButton(btnCopy, primary = false)
            }
        }

        tv.onSelectionChangedListener = { _, selStart, selEnd ->
            updateSelectionButtons(selStart, selEnd)
        }

        btnQuote?.setOnClickListener {
            val selected = resolveSelectedText()
            sheet.dismiss()
            if (!selected.isNullOrEmpty()) {
                setPendingQuote(quoteSeq, quoteRole, selected, isSelection = true)
            } else {
                setPendingQuote(quoteSeq, quoteRole, text, isSelection = isCodeSnippet)
            }
        }
        btnShare.setOnClickListener {
            val selected = resolveSelectedText()
            val fullMd = if (isCodeSnippet) wrapCodeMarkdown(text, codeLang) else text
            val hasExplicitSelection = !selected.isNullOrEmpty()
            val customMd = when {
                hasExplicitSelection -> if (isCodeSnippet) wrapCodeMarkdown(selected!!, codeLang) else selected
                isCodeSnippet || (sourceItem != null && fullMd != sourceItem.content) -> fullMd
                else -> null
            }
            sheet.dismiss()
            openShareSheetForSnippet(
                fullMarkdown = fullMd,
                selectedMarkdown = customMd,
                isSelection = customMd != null,
                sourceItem = sourceItem
            )
        }
        btnCopy.setOnClickListener {
            val selected = resolveSelectedText()
            sheet.dismiss()
            copyToClipboard(if (!selected.isNullOrEmpty()) selected else text)
        }

        if (btnQuote != null) {
            btnRow.addView(btnQuote, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            btnRow.addView(
                btnShare,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.15f).apply {
                    marginStart = (8 * dp).toInt()
                }
            )
        } else {
            btnRow.addView(btnShare, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.15f))
        }
        btnRow.addView(
            btnCopy,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginStart = (8 * dp).toInt()
            }
        )
        root.addView(btnRow)
        updateSelectionButtons(-1, -1)
        MonitorSheetHelper.showLifecycleBoundSheet(this, sheet, root)
    }

    private fun canQuoteCurrentSession(): Boolean = activeSessionKind == "main" && boundPid > 0L

    private fun quoteChatItem(item: AgyChatItem) {
        setPendingQuote(
            seq = item.seq.toLong(),
            role = item.role,
            rawText = item.content,
            isSelection = false
        )
    }

    private fun setPendingQuote(seq: Long, role: String, rawText: String, isSelection: Boolean) {
        if (isSending) return
        if (!canQuoteCurrentSession()) {
            Toast.makeText(this, "当前会话为只读模式，无法引用回复", Toast.LENGTH_SHORT).show()
            return
        }
        val excerpt = ChatQuoteHelper.sanitizeQuoteExcerpt(rawText, isSelection = isSelection)
        if (excerpt.isBlank()) {
            Toast.makeText(this, "该消息暂无可引用的文本内容", Toast.LENGTH_SHORT).show()
            return
        }
        warmSession.pendingQuote = PendingQuote(
            seq = seq.takeIf { it in 1L..Int.MAX_VALUE.toLong() } ?: 0L,
            role = ChatQuoteHelper.normalizeRole(role),
            excerpt = excerpt,
            isSelection = isSelection
        )
        binding.rootChat.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
        renderQuotePreview()
        updateActionButton()
        showKeyboard()
    }

    private fun clearPendingQuote() {
        if (isSending || warmSession.pendingQuote == null) return
        warmSession.pendingQuote = null
        renderQuotePreview()
        updateActionButton()
    }

    private fun renderQuotePreview() {
        if (!::binding.isInitialized) return
        val q = warmSession.pendingQuote
        if (!canQuoteCurrentSession() || q == null) {
            binding.barQuotePreview.visibility = View.GONE
            return
        }
        val label = ChatQuoteHelper.roleLabel(q.role)
        val seqPart = if (q.seq > 0L) " · #${q.seq}" else ""
        binding.tvQuotePreviewTitle.text = if (q.isSelection) "引用 $label$seqPart · 节选" else "引用 $label$seqPart"
        binding.tvQuotePreviewExcerpt.text = ChatQuoteHelper.formatPreviewSnippet(q.excerpt).ifBlank { q.excerpt }
        binding.barQuotePreview.visibility = View.VISIBLE
    }

    private fun jumpToMessageSeq(
        targetSeq: Int,
        quiet: Boolean = false,
        invalidSeqToast: String = "该引用未包含原消息定位编号",
        notFoundToast: String = "未找到原消息",
        locatingToast: String = "正在定位原消息…"
    ) {
        if (targetSeq <= 0) {
            if (!quiet && invalidSeqToast.isNotEmpty()) {
                Toast.makeText(this, invalidSeqToast, Toast.LENGTH_SHORT).show()
            }
            return
        }
        cancelPendingJump()
        pendingJumpSeq = targetSeq
        if (!tryExecutePendingJump()) {
            if (conversationId.isBlank()) {
                pendingJumpSeq = -1
                if (!quiet && notFoundToast.isNotEmpty()) {
                    Toast.makeText(this, notFoundToast, Toast.LENGTH_SHORT).show()
                }
            } else {
                if (!quiet && locatingToast.isNotEmpty()) {
                    Toast.makeText(this, locatingToast, Toast.LENGTH_SHORT).show()
                }
            }
        }
    }

    private fun copyLocalPathRef(ref: LocalPathRef) {
        val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        cm.setPrimaryClip(ClipData.newPlainText("local_path", ref.path))
        binding.rootChat.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
        val kindLabel = if (ref.isDir) "目录路径" else "文件路径"
        Toast.makeText(this, "已复制$kindLabel：${ChatQuoteHelper.displayPathBaseName(ref.path)}", Toast.LENGTH_SHORT).show()
    }

    private fun restoreMessageToInput(rawContent: String) {
        if (isSending) return
        val (restoredQuote, editableText) = ChatQuoteHelper.extractLeadingQuoteForEdit(rawContent)
        if (restoredQuote != null && canQuoteCurrentSession()) {
            warmSession.pendingQuote = restoredQuote
            renderQuotePreview()
        }
        if (editableText.isNotEmpty()) {
            putTextIntoInput(editableText)
        } else {
            binding.etMessage.requestFocus()
        }
        updateActionButton()
    }

    private fun openShareSheetForReply(
        item: AgyChatItem,
        initialCustomMarkdown: String? = null,
        isSelection: Boolean = false
    ) {
        val rawTitle = binding.tvChatTitle.text?.toString().orEmpty().trim()
        val cleanTitle = if (rawTitle == "加载中..." || rawTitle == "新会话" || rawTitle.isBlank()) {
            ""
        } else {
            rawTitle
        }
        val provider = when {
            conversationId.startsWith("agy-desktop:") -> "agy-desktop"
            conversationId.startsWith("claude:") -> "claude"
            conversationId.startsWith("codex:") -> "codex"
            conversationId.startsWith("pi:") -> "pi"
            conversationId.isNotBlank() -> "agy"
            else -> ""
        }
        val tsLabel = UiFormatHelper.parseIsoUtcMillis(item.createdAt)
            ?.let { UiFormatHelper.formatBubbleTime(it) }
            ?: formatRelativeTime(item.createdAt)
        val isAssistant = item.role != "user"
        val questionText = if (isAssistant) adapter.findPrecedingUserQuestion(item) else ""
        MessageShareHelper.showShareSheet(
            activity = this,
            scope = scope,
            payload = MessageShareHelper.SharePayload(
                answerMarkdown = item.content,
                questionText = questionText,
                sessionTitle = cleanTitle,
                provider = provider,
                timestampLabel = tsLabel
            ),
            initialCustomMarkdown = initialCustomMarkdown,
            isSelection = isSelection
        )
    }

    private fun openShareSheetForSnippet(
        fullMarkdown: String,
        selectedMarkdown: String?,
        isSelection: Boolean,
        sourceItem: AgyChatItem?
    ) {
        if (sourceItem != null) {
            openShareSheetForReply(
                item = sourceItem,
                initialCustomMarkdown = selectedMarkdown,
                isSelection = isSelection
            )
            return
        }
        val rawTitle = binding.tvChatTitle.text?.toString().orEmpty().trim()
        val cleanTitle = if (rawTitle == "加载中..." || rawTitle == "新会话" || rawTitle.isBlank()) {
            ""
        } else {
            rawTitle
        }
        val provider = when {
            conversationId.startsWith("agy-desktop:") -> "agy-desktop"
            conversationId.startsWith("claude:") -> "claude"
            conversationId.startsWith("codex:") -> "codex"
            conversationId.startsWith("pi:") -> "pi"
            conversationId.isNotBlank() -> "agy"
            else -> ""
        }
        MessageShareHelper.showShareSheet(
            activity = this,
            scope = scope,
            payload = MessageShareHelper.SharePayload(
                answerMarkdown = fullMarkdown,
                questionText = "",
                sessionTitle = cleanTitle,
                provider = provider,
                timestampLabel = ""
            ),
            initialCustomMarkdown = selectedMarkdown,
            isSelection = isSelection
        )
    }

    private fun showUserMessageMenu(item: AgyChatItem) {
        val isRoundtable = item.roundtableMeta != null || AgentProtocolParser.looksLikeLegacyRoundtableText(item.content)
        val parsed = ChatQuoteHelper.extractAll(item.content)
        val rawCopyText = parsed.bodyText.ifBlank { if (parsed.isVoice) "" else item.content }
        val copyText = if (isRoundtable) {
            AgentProtocolParser.sanitizeRoundtableText(item.content).ifBlank { rawCopyText }
        } else {
            rawCopyText
        }
        val opts = mutableListOf(
            ThemeHelper.SheetAction("复制内容") { copyToClipboard(copyText) },
            ThemeHelper.SheetAction("自由选字 / 分享卡片", "划选任意片段或生成分享卡片") {
                showFreeSelectDialog(
                    title = "用户消息 · 自由选字",
                    text = copyText.ifBlank { item.content },
                    quoteSeq = item.seq.toLong(),
                    quoteRole = ChatQuoteHelper.ROLE_USER,
                    isCodeSnippet = false,
                    sourceItem = item
                )
            }
        )
        if (isRoundtable) {
            val rtParsed = AgentProtocolParser.parse(
                AgentProtocolMessageInput(role = item.role, text = item.content, roundtableMeta = item.roundtableMeta),
                buildAgentProtocolParseContext()
            )
            val rtId = rtParsed?.roundtableId.orEmpty()
            if (rtId.isNotBlank()) {
                opts.add(0, ThemeHelper.SheetAction("进入圆桌会议室", "查看完整讨论进度、投票明细与结论卡") {
                    openRoundtableRoomById(rtId)
                })
            }
        }
        if (activeSessionKind == "main" && boundPid > 0L) {
            opts.add(ThemeHelper.SheetAction("引用回复") { quoteChatItem(item) })
            if (!isRoundtable) {
                opts.add(ThemeHelper.SheetAction("放回输入框重新编辑") { restoreMessageToInput(item.content) })
            }
        }
        ThemeHelper.showActionSheet(
            context = this,
            title = "消息操作",
            options = opts
        )
    }

    private fun handleOptimisticTap(opt: OptimisticPrompt) {
        val (title, message, positiveText, negativeText) = when (opt.status) {
            "failed" -> arrayOf(
                "消息发送失败",
                opt.errorMsg.ifBlank { "网络超时" },
                "立即重试",
                "删除"
            )
            "unconfirmed" -> arrayOf(
                "终端未确认收到",
                opt.errorMsg.ifBlank { "终端仍为空闲且未记录该消息，可能未被终端接收。可立即重发或放回编辑。" },
                "立即重发",
                "删除"
            )
            "sent" -> arrayOf(
                "等待终端响应",
                "消息已发送到终端，但暂未收到对话更新。你可以立即重发、放回编辑或移除提示。",
                "立即重发",
                "移除提示"
            )
            else -> return
        }
        ThemeHelper.showConfirmSheet(
            context = this,
            title = title,
            message = message,
            positiveText = positiveText,
            neutralText = "放回编辑",
            negativeText = negativeText,
            onPositive = {
                if (isTuiConfirmBlocking()) return@showConfirmSheet
                exitDeepHistoryForSendIfNeeded()
                ChatSessionStore.retryOptimistic(warmSession, opt.id)
            },
            onNeutral = {
                ChatSessionStore.removeOptimistic(warmSession, opt.id)
                restoreMessageToInput(opt.text)
            },
            onNegative = {
                ChatSessionStore.removeOptimistic(warmSession, opt.id)
            }
        )
    }

    private fun putTextIntoInput(text: String) {
        val cur = binding.etMessage.text.toString()
        val combined = if (cur.isBlank()) text else "$cur\n$text"
        binding.etMessage.setText(combined)
        binding.etMessage.setSelection(combined.length)
        binding.etMessage.requestFocus()
    }

    private fun insertQuotedPathIntoInput(rawDisplayPath: String) {
        val sanitized = buildString(rawDisplayPath.length) {
            for (ch in rawDisplayPath) {
                if (ch.code >= 0x20 && ch.code != 0x7F) append(ch)
            }
        }.trim()
        if (sanitized.isEmpty()) return
        val displayPath = if (sanitized.any { it.isWhitespace() } && !sanitized.startsWith("\"")) {
            "\"$sanitized\""
        } else {
            sanitized
        }
        if (activeSessionKind != "main" || boundPid <= 0L) {
            copyToClipboard(displayPath)
            Toast.makeText(this, "当前会话不可输入，已复制路径到剪贴板", Toast.LENGTH_SHORT).show()
            return
        }
        val editable = binding.etMessage.text
        val cur = editable?.toString().orEmpty()
        val rawStart = binding.etMessage.selectionStart
        val rawEnd = binding.etMessage.selectionEnd
        val start = if (rawStart < 0) cur.length else rawStart.coerceIn(0, cur.length)
        val end = if (rawEnd < 0) start else rawEnd.coerceIn(start, cur.length)
        val needLeadingSpace = start > 0 && !cur[start - 1].isWhitespace()
        val needTrailingSpace = end == cur.length || !cur[end].isWhitespace()
        val token = buildString {
            if (needLeadingSpace) append(' ')
            append(displayPath)
            if (needTrailingSpace) append(' ')
        }
        if (editable != null) {
            editable.replace(start, end, token)
        } else {
            binding.etMessage.setText(token)
        }
        binding.etMessage.setSelection((start + token.length).coerceAtMost(binding.etMessage.text?.length ?: 0))
        binding.etMessage.requestFocus()
        Toast.makeText(this, "已引用路径到输入框", Toast.LENGTH_SHORT).show()
    }

    private fun openChatSearch() {
        binding.barChatSearch.visibility = View.VISIBLE
        val curQuery = binding.etChatSearch.text?.toString().orEmpty()
        binding.btnChatSearchClear.visibility = if (curQuery.isEmpty()) View.GONE else View.VISIBLE
        binding.etChatSearch.requestFocus()
        val imm = getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager
        imm?.showSoftInput(binding.etChatSearch, InputMethodManager.SHOW_IMPLICIT)
        updateChatSearchMatches(curQuery, jumpToLatest = false)
    }

    private fun closeChatSearch() {
        chatSearchJob?.cancel()
        cancelPendingJump()
        binding.barChatSearch.visibility = View.GONE
        binding.etChatSearch.setText("")
        binding.btnChatSearchClear.visibility = View.GONE
        chatSearchMatches = emptyList()
        chatSearchIndex = -1
        binding.tvChatSearchCount.text = "0/0"
        hideKeyboard()
    }

    private fun cancelPendingJump() {
        pendingJumpSeq = -1
        val job = jumpBackfillJob
        jumpBackfillJob = null
        if (job != null) {
            isLoadingMore = false
            job.cancel()
        }
    }

    private fun tryExecutePendingJump(): Boolean {
        val targetSeq = pendingJumpSeq
        if (targetSeq <= 0) return false
        val loc = adapter.findRowBySeq(targetSeq)
        if (loc != null) {
            cancelPendingJump()

            val targetPos = loc.adapterPos
            if (loc.collapsedToolGroupKey != null) {
                warmSession.expandedToolIds.add(loc.collapsedToolGroupKey)
                adapter.notifyItemChanged(targetPos)
            }
            adapter.expandProtocolAtAdapterPosition(targetPos)
            val q = binding.etChatSearch.text?.toString().orEmpty().trim()
            if (q.isNotEmpty() && binding.barChatSearch.visibility == View.VISIBLE) {
                chatSearchMatches = adapter.findMatchingAdapterPositions(q)
                val matchIdx = chatSearchMatches.indexOf(targetPos)
                chatSearchIndex = when {
                    matchIdx >= 0 -> matchIdx
                    chatSearchMatches.isNotEmpty() -> chatSearchMatches.lastIndex
                    else -> -1
                }
                binding.tvChatSearchCount.text = if (chatSearchIndex >= 0) {
                    "${chatSearchIndex + 1}/${chatSearchMatches.size}"
                } else {
                    "0/0"
                }
            }
            userScrolledUp = true
            refreshFloatingNavDock()
            // Post scroll after ToolGroup expansion layout pass to prevent offset drift.
            binding.rvMessages.post {
                if (isFinishing || isDestroyed) return@post
                val lm = binding.rvMessages.layoutManager as? LinearLayoutManager ?: return@post
                val topOffset = (binding.rvMessages.height / 3)
                    .coerceAtLeast((48 * resources.displayMetrics.density).toInt())
                lm.scrollToPositionWithOffset(targetPos, topOffset)
                binding.rvMessages.post {
                    if (isFinishing || isDestroyed) return@post
                    val vh = binding.rvMessages.findViewHolderForAdapterPosition(targetPos)
                    val v = vh?.itemView ?: return@post
                    pulseLocatedMessageView(v)
                }
            }
            return true
        }
        startJumpBackfillIfNeeded()
        return false
    }

    private fun pulseLocatedMessageView(v: View) {
        val prevAnim = v.getTag(R.id.barHistoryWindow) as? ValueAnimator
        prevAnim?.cancel()
        val prevOrigFg = v.getTag(R.id.tvHistoryWindowHint) as? android.graphics.drawable.Drawable
        val origFg = if (prevAnim != null) prevOrigFg else v.foreground
        v.setTag(R.id.tvHistoryWindowHint, origFg)

        val dp = resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(this)
        val fillColor = Color.parseColor(if (night) "#383B82F6" else "#242563EB")
        val strokeColor = Color.parseColor(if (night) "#B360A5FA" else "#992563EB")
        val pulseDrawable = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 10f * dp
            setColor(fillColor)
            setStroke((1.5f * dp).toInt().coerceAtLeast(1), strokeColor)
            alpha = 255
        }
        v.foreground = pulseDrawable

        val animator = ValueAnimator.ofInt(255, 255, 0).apply {
            duration = 1300L
            addUpdateListener { anim ->
                pulseDrawable.alpha = anim.animatedValue as Int
                v.invalidate()
            }
            addListener(object : android.animation.AnimatorListenerAdapter() {
                private fun restore() {
                    if (v.foreground === pulseDrawable) {
                        v.foreground = origFg
                    }
                    if (v.getTag(R.id.barHistoryWindow) === this@apply) {
                        v.setTag(R.id.barHistoryWindow, null)
                        v.setTag(R.id.tvHistoryWindowHint, null)
                    }
                }
                override fun onAnimationEnd(animation: android.animation.Animator) = restore()
                override fun onAnimationCancel(animation: android.animation.Animator) = restore()
            })
        }
        v.setTag(R.id.barHistoryWindow, animator)
        animator.start()
    }

    private fun bumpHistoryWindowGenAndCancelLoadOlder() {
        historyWindowGen++
        val prev = loadOlderJob
        loadOlderJob = null
        if (prev != null) {
            prev.cancel()
            isLoadingMore = false
            if (::adapter.isInitialized) {
                adapter.setLoadMoreState(hasMoreHistory, false)
            }
        }
    }

    private fun startJumpBackfillIfNeeded() {
        val targetSeq = pendingJumpSeq
        if (targetSeq <= 0 || conversationId.isBlank() || jumpBackfillJob != null) return
        bumpHistoryWindowGenAndCancelLoadOlder()
        if (isLoadingMore) return
        val targetSession = warmSession
        val targetConv = conversationId
        val targetPid = boundPid
        val reqTag = HostTag(boundHostId, boundEpoch)

        isLoadingMore = true
        var myJob: Job? = null
        myJob = scope.launch {
            try {
                // Step 1: Try single-roundtrip contiguous suffix via include_seq (works within 300 items).
                val snap = withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.fetchChat(
                        conversationId = targetConv,
                        wtPid = targetPid,
                        limit = pageSize,
                        beforeSeq = 0,
                        includeSeq = targetSeq,
                        hostTag = reqTag
                    )
                }
                if (isFinishing || isDestroyed || warmSession !== targetSession ||
                    AgyChatApp.instance.currentHostEpoch() != boundEpoch || pendingJumpSeq != targetSeq
                ) return@launch

                if (!targetSession.initialized) {
                    // Hydrate full session metadata (title, runState, draft, pendingQuestion/Auth, context)
                    // on cold entry; applySnapshot triggers syncFromWarmSession -> tryExecutePendingJump().
                    ChatSessionStore.applySnapshot(targetSession, snap)
                    if (pendingJumpSeq != targetSeq) return@launch
                } else if (ChatSessionStore.isViewingDeepHistory(targetSession)) {
                    // Already anchored in an around_seq deep-history slice: NEVER merge a tail suffix
                    // into the deep-history island (which would create a mid-history gap!). Only exit
                    // deep history when the tail suffix actually contains targetSeq.
                    if (snap.items.any { it.seq == targetSeq }) {
                        bumpHistoryWindowGenAndCancelLoadOlder()
                        ChatSessionStore.exitAroundSeqWindow(targetSession, snap)
                        updateHistoryWindowBanner()
                        if (tryExecutePendingJump()) return@launch
                    }
                } else {
                    ChatSessionStore.mergeHistoricalItems(targetSession, snap.items, snap.hasMore)
                    hasMoreHistory = targetSession.hasMore
                    val isRunning = (boundPid > 0L || activeSessionKind != "main") &&
                        runState == "running" && targetSession.pendingQuestion == null
                    val showFooter = isRunning || targetSession.planSteps.isNotEmpty()
                    adapter.replaceAll(
                        targetSession.items,
                        targetSession.optimisticPrompts,
                        hasMoreHistory,
                        showFooter,
                        isRunning,
                        targetSession.planSteps,
                        targetSession.planStepsCollapsed
                    )
                    firstLoadDone = true
                    updateChatStateOverlay()
                    if (tryExecutePendingJump()) return@launch
                }

                // Step 2: Target is >300 items back; prefer single-roundtrip around_seq center window (<50ms).
                val aroundSnap = runCatching {
                    withContext(Dispatchers.IO) {
                        AgyChatApp.instance.api.fetchChat(
                            conversationId = targetConv,
                            wtPid = targetPid,
                            limit = 40,
                            aroundSeq = targetSeq,
                            hostTag = reqTag
                        )
                    }
                }.getOrNull()
                if (isFinishing || isDestroyed || warmSession !== targetSession ||
                    AgyChatApp.instance.currentHostEpoch() != boundEpoch || pendingJumpSeq != targetSeq
                ) return@launch

                if (aroundSnap != null && aroundSnap.items.isNotEmpty()) {
                    val isDeepCenter = aroundSnap.windowMode.equals("around_seq", ignoreCase = true) &&
                        aroundSnap.hasMoreNewer
                    val isServerTail = aroundSnap.windowMode.equals("tail", ignoreCase = true) ||
                        (aroundSnap.windowMode.equals("around_seq", ignoreCase = true) && !aroundSnap.hasMoreNewer)
                    if (isDeepCenter) {
                        bumpHistoryWindowGenAndCancelLoadOlder()
                        ChatSessionStore.enterAroundSeqWindow(targetSession, aroundSnap)
                        hasMoreHistory = targetSession.hasMore
                        val isRunning = (boundPid > 0L || activeSessionKind != "main") &&
                            runState == "running" && targetSession.pendingQuestion == null
                        val showFooter = isRunning || targetSession.planSteps.isNotEmpty()
                        adapter.replaceAll(
                            targetSession.items,
                            targetSession.optimisticPrompts,
                            hasMoreHistory,
                            showFooter,
                            isRunning,
                            targetSession.planSteps,
                            targetSession.planStepsCollapsed
                        )
                        firstLoadDone = true
                        updateHistoryWindowBanner()
                        updateChatStateOverlay()
                        if (tryExecutePendingJump()) return@launch
                    } else if (isServerTail) {
                        bumpHistoryWindowGenAndCancelLoadOlder()
                        ChatSessionStore.exitAroundSeqWindow(targetSession, aroundSnap)
                        updateHistoryWindowBanner()
                        if (tryExecutePendingJump()) return@launch
                    }
                }

                // Fallback for legacy servers without around_seq: fetch up to 6 older contiguous pages (100/page).
                var pagesFetched = 0
                while (pagesFetched < 6 && hasMoreHistory && pendingJumpSeq == targetSeq) {
                    val oldestSeq = adapter.oldestSeq() ?: break
                    if (oldestSeq <= targetSeq) break
                    val page = withContext(Dispatchers.IO) {
                        AgyChatApp.instance.api.fetchChat(
                            conversationId = targetConv,
                            wtPid = targetPid,
                            limit = 100,
                            beforeSeq = oldestSeq,
                            hostTag = reqTag
                        )
                    }
                    if (isFinishing || isDestroyed || warmSession !== targetSession ||
                        AgyChatApp.instance.currentHostEpoch() != boundEpoch || pendingJumpSeq != targetSeq
                    ) return@launch

                    pagesFetched++
                    val addedStore = ChatSessionStore.prependOlder(
                        session = targetSession,
                        older = page.items,
                        hasMore = page.hasMore,
                        expectedOldestSeq = oldestSeq
                    )
                    if (addedStore > 0) {
                        hasMoreHistory = page.hasMore
                        adapter.prependOlder(page.items, hasMoreHistory)
                    } else if (page.items.isEmpty()) {
                        hasMoreHistory = page.hasMore
                        adapter.setLoadMoreState(hasMoreHistory, false)
                    } else {
                        break
                    }
                    if (tryExecutePendingJump()) return@launch
                    if (addedStore == 0 || page.items.isEmpty()) break
                }

                if (pendingJumpSeq == targetSeq && !isFinishing && !isDestroyed && warmSession === targetSession) {
                    pendingJumpSeq = -1
                    refreshActiveSearchIfOpen()
                    Toast.makeText(this@ChatActivity, "目标消息较早，可继续下拉加载", Toast.LENGTH_SHORT).show()
                }
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (pendingJumpSeq == targetSeq) {
                    pendingJumpSeq = -1
                }
                if (!isFinishing && !isDestroyed && warmSession === targetSession && !targetSession.initialized) {
                    val errBrief = t.message?.take(48)?.ifBlank { null } ?: "网络异常或电脑端暂不可达"
                    initialLoadError = errBrief
                    hideChatRunDot()
                    binding.tvChatSubtitle.text = "加载失败（${errBrief.take(36)}），等待重连..."
                    binding.tvChatSubtitle.setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.status_amber_text))
                    updateChatStateOverlay()
                }
            } finally {
                if (jumpBackfillJob === myJob) {
                    jumpBackfillJob = null
                    isLoadingMore = false
                }
            }
        }
        jumpBackfillJob = myJob
    }

    private fun refreshActiveSearchIfOpen() {
        if (binding.barChatSearch.visibility != View.VISIBLE) return
        val q = binding.etChatSearch.text?.toString().orEmpty().trim()
        if (q.isEmpty()) return
        chatSearchMatches = adapter.findMatchingAdapterPositions(q)
        if (chatSearchMatches.isEmpty()) {
            chatSearchIndex = -1
            binding.tvChatSearchCount.text = "0/0"
        } else {
            chatSearchIndex = chatSearchIndex.coerceIn(0, chatSearchMatches.lastIndex)
            binding.tvChatSearchCount.text = "${chatSearchIndex + 1}/${chatSearchMatches.size}"
        }
    }

    private fun updateChatSearchMatches(rawQuery: String, jumpToLatest: Boolean) {
        val q = rawQuery.trim()
        if (q.isEmpty()) {
            chatSearchMatches = emptyList()
            chatSearchIndex = -1
            binding.tvChatSearchCount.text = "0/0"
            return
        }
        chatSearchMatches = adapter.findMatchingAdapterPositions(q)
        if (chatSearchMatches.isEmpty()) {
            chatSearchIndex = -1
            binding.tvChatSearchCount.text = "0/0"
            return
        }
        chatSearchIndex = if (jumpToLatest) chatSearchMatches.lastIndex else chatSearchIndex.coerceIn(0, chatSearchMatches.lastIndex)
        jumpToCurrentSearchMatch()
    }

    private fun stepChatSearch(delta: Int) {
        if (chatSearchMatches.isEmpty()) {
            Toast.makeText(this, "已加载消息中未找到匹配内容", Toast.LENGTH_SHORT).show()
            return
        }
        chatSearchIndex = (chatSearchIndex + delta + chatSearchMatches.size) % chatSearchMatches.size
        jumpToCurrentSearchMatch()
    }

    private fun jumpToCurrentSearchMatch() {
        if (chatSearchIndex !in chatSearchMatches.indices) return
        val targetPos = chatSearchMatches[chatSearchIndex]
        binding.tvChatSearchCount.text = "${chatSearchIndex + 1}/${chatSearchMatches.size}"
        val expandedProto = adapter.expandProtocolAtAdapterPosition(targetPos)
        val topOffset = (48 * resources.displayMetrics.density).toInt()
        val scrollAndPulse = {
            if (!isFinishing && !isDestroyed) {
                val lm = binding.rvMessages.layoutManager as? LinearLayoutManager
                lm?.scrollToPositionWithOffset(targetPos, topOffset)
                binding.rvMessages.post {
                    if (isFinishing || isDestroyed) return@post
                    val vh = binding.rvMessages.findViewHolderForAdapterPosition(targetPos)
                    val v = vh?.itemView ?: return@post
                    v.animate().cancel()
                    v.alpha = 0.45f
                    v.animate().alpha(1f).setDuration(380L).start()
                }
            }
        }
        if (expandedProto) {
            binding.rvMessages.post { scrollAndPulse() }
        } else {
            scrollAndPulse()
        }
    }

    private fun showSendOptionsDialog(text: String) {
        val (isBtw, btwQuestion) = parseBtwCommand(text)
        if (isBtw && pendingImageUris.isEmpty()) {
            clearInputAndDraft(preserveQuote = true)
            hideSlashSuggestions()
            openBtwSheet(btwQuestion)
            return
        }
        if (isTuiConfirmBlocking()) return
        ThemeHelper.showActionSheet(
            context = this,
            title = "选择发送方式",
            options = listOf(
                ThemeHelper.SheetAction("立即引导发送 (Alt+M)", "在 AI 当前轮次中立即插话引导") {
                    if (!isTuiConfirmBlocking()) {
                        exitDeepHistoryForSendIfNeeded()
                        sendWithOptionalImages(text, steer = true, enqueue = false)
                    }
                },
                ThemeHelper.SheetAction("加入待发送队列", "等本轮执行结束后自动发送") {
                    if (!isTuiConfirmBlocking()) {
                        exitDeepHistoryForSendIfNeeded()
                        sendWithOptionalImages(text, steer = false, enqueue = true)
                    }
                },
                ThemeHelper.SheetAction("直接发送 (Enter)", "立即向终端回车发送") {
                    if (!isTuiConfirmBlocking()) {
                        exitDeepHistoryForSendIfNeeded()
                        sendWithOptionalImages(text, steer = false, enqueue = false)
                    }
                }
            )
        )
    }

    private fun isSlashActionAllowed(): Boolean {
        if (isFinishing || isDestroyed || boundPid <= 0L || isSending) return false
        val app = AgyChatApp.instance
        return app.getActiveHostId() == boundHostId && app.currentHostEpoch() == boundEpoch
    }

    private fun showKeyboard() {
        binding.etMessage.requestFocus()
        binding.etMessage.postDelayed({
            if (isFinishing || isDestroyed) return@postDelayed
            binding.etMessage.requestFocus()
            WindowInsetsControllerCompat(window, binding.etMessage).show(WindowInsetsCompat.Type.ime())
            val imm = getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager
            imm?.showSoftInput(binding.etMessage, InputMethodManager.SHOW_IMPLICIT)
        }, 80L)
    }

    private fun applySlashPrefixToInput(prefix: String) {
        if (!isSlashActionAllowed()) return
        val trimmed = binding.etMessage.text.toString().trimStart()
        val updated = if (prefix == "/") {
            if (trimmed.startsWith("/")) trimmed else "/$trimmed"
        } else {
            val cmd = prefix.trim()
            val leadingCmdRe = Regex("^/[A-Za-z0-9_.:-]+(?:\\s+|$)")
            when {
                trimmed.isEmpty() -> prefix
                trimmed.equals(cmd, ignoreCase = true) -> "$cmd "
                trimmed.startsWith("$cmd ", ignoreCase = true) -> trimmed
                leadingCmdRe.containsMatchIn(trimmed) -> leadingCmdRe.replaceFirst(trimmed, Regex.escapeReplacement(prefix))
                else -> prefix + trimmed
            }
        }
        binding.etMessage.setText(updated)
        binding.etMessage.setSelection(updated.length)
        showKeyboard()
    }

    private fun parseBtwCommand(rawText: String): Pair<Boolean, String> {
        val trimmed = SlashCompletionHelper.normalizeLeadingSlash(rawText).trim()
        if (trimmed.equals("/btw", ignoreCase = true)) {
            return true to ""
        }
        if (trimmed.length > 4 &&
            trimmed.startsWith("/btw", ignoreCase = true) &&
            trimmed[4].isWhitespace()
        ) {
            return true to trimmed.substring(4).trim()
        }
        return false to ""
    }

    private fun openBtwSheet(initialQuestion: String = "") {
        if (isFinishing || isDestroyed) return
        val targetConvId = if (activeSessionKind == "main") conversationId else rootConversationId
        val targetPid = if (activeSessionKind == "main") boundPid else rootBoundPid
        if (targetConvId.isBlank() && targetPid <= 0L) {
            Toast.makeText(this, "当前会话尚未就绪，暂无法使用 /btw 旁路问答", Toast.LENGTH_SHORT).show()
            return
        }
        val displayTitle = rootTitle.ifBlank { binding.tvChatTitle.text?.toString().orEmpty() }
        activeBtwSheet = null
        var createdSheet: BottomSheetDialog? = null
        createdSheet = BtwSheetHelper.show(
            activity = this,
            markwon = markwon,
            conversationId = targetConvId,
            wtPid = targetPid,
            sessionTitle = displayTitle,
            initialQuestion = initialQuestion,
            canQuoteToMain = canQuoteCurrentSession(),
            onQuoteToMain = { answer ->
                if (!isFinishing && !isDestroyed && canQuoteCurrentSession()) {
                    setPendingQuote(0L, "AI 助手（/btw）", answer, isSelection = false)
                }
            },
            onDismiss = {
                if (activeBtwSheet === createdSheet) {
                    activeBtwSheet = null
                }
            }
        )
        activeBtwSheet = createdSheet
    }

    private fun dispatchSlashCommand(cmd: String) {
        val (isBtw, btwQuestion) = parseBtwCommand(cmd)
        if (isBtw) {
            openBtwSheet(btwQuestion)
            return
        }
        if (!isSlashActionAllowed() || isTuiConfirmBlocking()) return
        exitDeepHistoryForSendIfNeeded()
        if (ChatStateDecoupler.shouldAutoEnqueue(mainRunState, runState)) {
            enqueueText(cmd, clearInput = true)
        } else {
            dispatchTextNow(cmd, steer = false, clearInput = true)
        }
    }

    private fun confirmAndSendResetSlashCommand(cmd: String, desc: String) {
        if (!isSlashActionAllowed()) {
            Toast.makeText(this, "当前对话状态已变化，无法发送 $cmd", Toast.LENGTH_SHORT).show()
            return
        }
        if (isTuiConfirmBlocking()) return
        ThemeHelper.showConfirmSheet(
            context = this,
            title = "执行 $cmd",
            message = desc,
            positiveText = "确认发送",
            negativeText = "取消",
            isDangerous = true,
            onPositive = {
                dispatchSlashCommand(cmd)
            }
        )
    }

    private fun activeProviderName(): String {
        val cid = if (activeSessionKind == "main") conversationId else rootConversationId
        return when {
            cid.startsWith("agy-desktop:") -> "agy-desktop"
            cid.startsWith("claude:") -> "claude"
            cid.startsWith("codex:") -> "codex"
            cid.startsWith("pi:") -> "pi"
            cid.startsWith("astudio:") -> "astudio"
            else -> {
                val cmd = AgyChatApp.instance.getLaunchCommand().trim().lowercase(Locale.US)
                when {
                    cmd.startsWith("claude") -> "claude"
                    cmd.startsWith("codex") -> "codex"
                    cmd == "pi" || cmd.startsWith("pi ") -> "pi"
                    else -> "agy"
                }
            }
        }
    }

    private fun ensureSlashCatalogLoaded(forceRefresh: Boolean = false) {
        if (isFinishing || isDestroyed) return
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) return
        val prov = activeProviderName()
        val effectiveCwd = cwd.trim()
        val key = "$boundHostId::$prov::$effectiveCwd"
        val cached = if (!forceRefresh) SlashCompletionHelper.getCachedCatalog(boundHostId, prov, effectiveCwd) else null
        if (cached != null) {
            slashCatalog = cached
            slashCatalogKey = key
            lastSlashRenderKey = ""
            updateSlashSuggestions()
            return
        }
        if (slashCatalog.isEmpty() || slashCatalogKey != key) {
            slashCatalog = SlashCompletionHelper.defaultLocalCatalog(prov)
        }
        if (!forceRefresh && slashCatalogKey == key && slashCatalogJob?.isActive == true) {
            return
        }
        slashCatalogKey = key
        slashCatalogJob?.cancel()
        val reqTag = HostTag(boundHostId, boundEpoch)
        slashCatalogJob = scope.launch {
            try {
                val remote = withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.fetchSlashCommands(
                        provider = prov,
                        cwd = effectiveCwd,
                        refresh = forceRefresh,
                        hostTag = reqTag
                    )
                }
                if (isFinishing || isDestroyed ||
                    AgyChatApp.instance.getActiveHostId() != reqTag.hostId ||
                    AgyChatApp.instance.currentHostEpoch() != reqTag.epoch ||
                    slashCatalogKey != key
                ) {
                    return@launch
                }
                if (remote.isNotEmpty()) {
                    val normalized = SlashCompletionHelper.ensureBtwCommand(remote)
                    SlashCompletionHelper.putCachedCatalog(boundHostId, prov, effectiveCwd, normalized)
                    slashCatalog = normalized
                    lastSlashRenderKey = ""
                    updateSlashSuggestions()
                }
            } catch (e: CancellationException) {
                throw e
            } catch (_: Throwable) {
                // Keep local fallback catalog cleanly on offline / legacy server.
            }
        }
    }

    private fun hideSlashSuggestions() {
        if (binding.panelSlashSuggest.visibility != View.GONE) {
            binding.panelSlashSuggest.visibility = View.GONE
            binding.llSlashSuggestItems.removeAllViews()
        }
        lastSlashRenderKey = ""
    }

    private fun ensureMentionTabsFresh(force: Boolean = false, ttlMs: Long = 15_000L) {
        val now = System.currentTimeMillis()
        if (mentionTabsFetchJob?.isActive == true) {
            return
        }
        if (!force && !MentionStateHelper.shouldRefreshMentionTabs(lastMentionTabsFetchMs, now, ttlMs)) {
            return
        }
        // Reuse home screen's fresh conversations cache within [ttlMs] instead of firing a duplicate
        // GET /api/agy/conversations when state is still fresh.
        if (!force && ChatSessionStore.hasFreshCachedConversations(boundHostId, ttlMs)) {
            val updatedAtElapsed = ChatSessionStore.getCachedConversationsUpdatedAtElapsedMs(boundHostId)
            val ageMs = if (updatedAtElapsed > 0L) {
                (SystemClock.elapsedRealtime() - updatedAtElapsed).coerceIn(0L, ttlMs)
            } else {
                0L
            }
            lastMentionTabsFetchMs = now - ageMs
            updateTeamBadgeUi()
            val cachedTabs = ChatSessionStore.getCachedConversations(boundHostId)?.tabs.orEmpty()
            activeMentionSheetUpdater?.invoke(cachedTabs)
            if (pendingOpenMentionSheet) {
                pendingOpenMentionSheet = false
                presentMentionSessionSheet(cachedTabs)
            }
            return
        }
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) return
        val reqTag = HostTag(boundHostId, boundEpoch)
        mentionTabsFetchJob = scope.launch {
            var latestTabs: List<AgyTabSummary>? = null
            try {
                val payload = withContext(Dispatchers.IO) {
                    app.api.fetchConversations(hostTag = reqTag)
                }
                if (isFinishing || isDestroyed || app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) return@launch
                lastMentionTabsFetchMs = System.currentTimeMillis()
                ChatSessionStore.putCachedConversations(boundHostId, payload)
                latestTabs = payload.tabs
                updateTeamBadgeUi()
                activeMentionSheetUpdater?.invoke(payload.tabs)
                lastSlashRenderKey = ""
                updateSlashSuggestions()
            } catch (e: CancellationException) {
                throw e
            } catch (_: Throwable) {
                if (isFinishing || isDestroyed || app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) return@launch
                latestTabs = ChatSessionStore.getCachedConversations(boundHostId)?.tabs.orEmpty()
            }
            if (pendingOpenMentionSheet) {
                pendingOpenMentionSheet = false
                presentMentionSessionSheet(latestTabs ?: ChatSessionStore.getCachedConversations(boundHostId)?.tabs.orEmpty())
            }
        }
    }

    private fun updateSlashSuggestions() {
        if (!::binding.isInitialized || isFinishing || isDestroyed) return
        if (activeSessionKind != "main" || boundPid <= 0L || isSending || composerVoiceController?.isDictating() == true) {
            hideSlashSuggestions()
            return
        }
        val raw = binding.etMessage.text?.toString().orEmpty()
        if (raw.isEmpty() || raw == slashDismissedText) {
            hideSlashSuggestions()
            return
        }
        val catalog = slashCatalog.ifEmpty { SlashCompletionHelper.defaultLocalCatalog(activeProviderName()) }
        var result = SlashCompletionHelper.resolveSuggestions(raw, catalog)
        if (result == null) {
            val cursor = binding.etMessage.selectionStart.takeIf { it >= 0 } ?: raw.length
            val cachedFed = FedUiHelper.getCachedHosts(boundHostId)
            val pairedHosts = cachedFed?.hosts.orEmpty()
            val lockdown = cachedFed?.lockdown == true
            when (val crossStage = SlashCompletionHelper.detectCrossHostMentionStage(raw, cursor, pairedHosts)) {
                is SlashCompletionHelper.CrossHostMentionStage.UnpairedSlashToken -> {
                    // e.g. @types/node -> silently close with zero network requests
                    cancelFedStage2Fetch()
                    hideSlashSuggestions()
                    return
                }
                is SlashCompletionHelper.CrossHostMentionStage.Stage2 -> {
                    if (lockdown) {
                        cancelFedStage2Fetch()
                        hideSlashSuggestions()
                        return
                    }
                    val handle = crossStage.host.handle
                    val cachedRemote = FedUiHelper.getCachedRemoteSessions(boundHostId, handle)
                    if (cachedRemote == null && fedStage2FetchingHandle != handle) {
                        triggerFedStage2Fetch(handle)
                    }
                    result = SlashCompletionHelper.resolveCrossHostStage2Suggestions(
                        stage = crossStage,
                        sessions = cachedRemote,
                        loading = (cachedRemote == null && fedStage2FetchError.isEmpty()),
                        errorMsg = if (fedStage2FetchingHandle.isEmpty() || fedStage2FetchingHandle == handle) fedStage2FetchError else ""
                    )
                }
                SlashCompletionHelper.CrossHostMentionStage.None -> {
                    cancelFedStage2Fetch()
                    if (SlashCompletionHelper.extractMentionToken(raw, cursor) != null) {
                        val cachedTabs = ChatSessionStore.getCachedConversations(boundHostId)?.tabs.orEmpty()
                        ensureMentionTabsFresh(force = false, ttlMs = MentionStateHelper.MENTION_FRESHNESS_TTL_MS)
                        result = SlashCompletionHelper.resolveDualGroupMentions(
                            rawText = raw,
                            cursorPos = cursor,
                            currentConvId = conversationId,
                            currentBoundPid = boundPid,
                            tabs = cachedTabs,
                            pairedHosts = pairedHosts,
                            lockdown = lockdown
                        )
                    }
                }
            }
        }
        if (result == null || result.rows.isEmpty()) {
            hideSlashSuggestions()
            return
        }
        val renderKey = buildString {
            append(result.headerTitle).append('|')
            for (r in result.rows) {
                append(r.primary).append(':').append(r.stateKey).append(':').append(r.roleBadge)
                    .append(':').append(r.replacementText)
                    .append(':').append(r.replaceStart).append('-').append(r.replaceEnd).append('|')
            }
        }
        binding.panelSlashSuggest.visibility = View.VISIBLE
        binding.tvSlashSuggestHeader.text = result.headerTitle
        if (renderKey == lastSlashRenderKey) return
        lastSlashRenderKey = renderKey

        val dp = resources.displayMetrics.density
        val scrollLp = binding.scrollSlashSuggest.layoutParams
        val targetH = if (result.rows.size > 4) {
            (210 * dp).toInt()
        } else {
            ViewGroup.LayoutParams.WRAP_CONTENT
        }
        if (scrollLp.height != targetH) {
            scrollLp.height = targetH
            binding.scrollSlashSuggest.layoutParams = scrollLp
        }

        SlashCompletionHelper.renderInlineSuggestions(
            activity = this,
            container = binding.llSlashSuggestItems,
            rows = result.rows
        ) { picked ->
            if (picked.isDisabled || !isSlashActionAllowed()) {
                if (!picked.isDisabled) hideSlashSuggestions()
                return@renderInlineSuggestions
            }
            if (picked.fedStage2Action.isNotEmpty()) {
                val targetHandle = picked.fedStage2HostHandle
                when (picked.fedStage2Action) {
                    "back" -> {
                        cancelFedStage2Fetch()
                        if (picked.replaceStart >= 0 && picked.replaceEnd >= picked.replaceStart) {
                            val cur = binding.etMessage.text?.toString().orEmpty()
                            val s = picked.replaceStart.coerceIn(0, cur.length)
                            val e = picked.replaceEnd.coerceIn(s, cur.length)
                            val updated = cur.substring(0, s) + "@" + cur.substring(e)
                            binding.etMessage.setText(updated)
                            binding.etMessage.setSelection((s + 1).coerceIn(0, updated.length))
                            binding.etMessage.requestFocus()
                            updateSlashSuggestions()
                        }
                    }
                    "refresh", "retry" -> {
                        if (targetHandle.isNotBlank()) {
                            FedUiHelper.invalidateRemoteSessions(boundHostId, targetHandle)
                            fedStage2FetchError = ""
                            triggerFedStage2Fetch(targetHandle)
                            updateSlashSuggestions()
                        }
                    }
                }
                return@renderInlineSuggestions
            }
            if (picked.isRenameAction) {
                suppressDraftSave = true
                binding.etMessage.setText("")
                suppressDraftSave = false
                ChatSessionStore.saveDraft(warmSession, "", immediateSync = true)
                hideSlashSuggestions()
                showEditTitleSheet()
                return@renderInlineSuggestions
            }
            if (picked.replaceStart >= 0 && picked.replaceEnd >= picked.replaceStart) {
                val cur = binding.etMessage.text?.toString().orEmpty()
                val s = picked.replaceStart.coerceIn(0, cur.length)
                val e = picked.replaceEnd.coerceIn(s, cur.length)
                val hasTrailingSpace = cur.getOrNull(e)?.isWhitespace() == true
                val insertText = if (hasTrailingSpace && !picked.isCrossHostStage2Trigger) {
                    picked.replacementText.trimEnd()
                } else {
                    picked.replacementText
                }
                val updated = cur.substring(0, s) + insertText + cur.substring(e)
                val newCursor = (s + insertText.length).coerceIn(0, updated.length)
                slashDismissedText = ""
                binding.etMessage.setText(updated)
                binding.etMessage.setSelection(newCursor)
                binding.etMessage.requestFocus()
                if (!picked.isCrossHostStage2Trigger) {
                    hideSlashSuggestions()
                } else {
                    updateSlashSuggestions()
                }
                return@renderInlineSuggestions
            }
            if (!picked.hasNextStage) {
                slashDismissedText = picked.replacementText
            } else {
                slashDismissedText = ""
            }
            binding.etMessage.setText(picked.replacementText)
            binding.etMessage.setSelection(picked.replacementText.length)
            binding.etMessage.requestFocus()
            if (!picked.hasNextStage) {
                hideSlashSuggestions()
            }
        }
        binding.scrollSlashSuggest.scrollTo(0, 0)
    }

    private fun findInteractiveTuiCommand(rawText: String): AgySlashCommand? {
        val trimmed = SlashCompletionHelper.normalizeLeadingSlash(rawText).trim()
        if (!trimmed.startsWith("/") || trimmed.contains('\n')) return null
        val tokens = trimmed.split(Regex("\\s+")).filter { it.isNotEmpty() }
        if (tokens.isEmpty()) return null
        val cmdName = tokens[0].removePrefix("/").lowercase(Locale.ROOT)
        val catalog = slashCatalog.ifEmpty { SlashCompletionHelper.defaultLocalCatalog(activeProviderName()) }
        val matched = catalog.firstOrNull { it.name.equals(cmdName, ignoreCase = true) } ?: return null
        if (!matched.interactiveTui) return null
        // Bare interactive command (e.g. "/resume", "/model", "/config", "/mcp") always opens TUI overlay;
        // "/resume <query>" also opens the interactive searchable session picker.
        return if (tokens.size == 1 || cmdName == "resume") matched else null
    }

    private fun dispatchInteractiveTuiCommand(cmd: String, clearInput: Boolean = true) {
        if (!isSlashActionAllowed() || isTuiConfirmBlocking()) return
        if (!warmSession.wsConnected || ChatStateDecoupler.isMainSessionRunning(mainRunState, runState)) {
            Toast.makeText(
                this,
                "交互式终端指令需在线且空闲时执行，请等待当前任务完成或直接切入终端",
                Toast.LENGTH_LONG
            ).show()
            return
        }
        val targetPid = boundPid
        val targetConv = conversationId
        val reqTag = HostTag(boundHostId, boundEpoch)
        isSending = true
        updateActionButton()
        scope.launch {
            try {
                // Send directly without inserting optimistic chat bubbles or flipping session.runState,
                // because TUI overlay commands (/resume, /config, /model, etc.) do not start an Agent turn.
                withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.sendPrompt(
                        wtPid = targetPid,
                        conversationId = targetConv,
                        text = cmd,
                        mode = "",
                        hostTag = reqTag
                    )
                }
                if (isFinishing || isDestroyed ||
                    AgyChatApp.instance.getActiveHostId() != reqTag.hostId ||
                    AgyChatApp.instance.currentHostEpoch() != reqTag.epoch
                ) {
                    return@launch
                }
                if (clearInput) {
                    clearInputAndDraft()
                }
                Toast.makeText(this@ChatActivity, "已发送 $cmd，正切到终端以便搜索与选择", Toast.LENGTH_SHORT).show()
                if (isActivityStarted && boundPid == targetPid && targetPid > 0L) {
                    openEmbeddedTerminal()
                }
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (t !is HostSwitchingException && !isFinishing && !isDestroyed) {
                    Toast.makeText(this@ChatActivity, "发送 $cmd 失败: ${t.message}", Toast.LENGTH_LONG).show()
                }
            } finally {
                isSending = false
                if (!isFinishing && !isDestroyed) {
                    updateActionButton()
                }
            }
        }
    }

    private fun showMentionSessionSheet() {
        if (!isSlashActionAllowed()) return
        val cached = ChatSessionStore.getCachedConversations(boundHostId)?.tabs
        val now = System.currentTimeMillis()
        if (cached != null &&
            !MentionStateHelper.shouldRefreshMentionTabs(lastMentionTabsFetchMs, now, MentionStateHelper.MENTION_FRESHNESS_TTL_MS) &&
            mentionTabsFetchJob?.isActive != true
        ) {
            presentMentionSessionSheet(cached)
            return
        }
        pendingOpenMentionSheet = true
        ensureMentionTabsFresh(force = true, ttlMs = MentionStateHelper.MENTION_FRESHNESS_TTL_MS)
    }

    private fun buildMentionTabCard(
        code: String,
        tab: AgyTabSummary,
        onPick: () -> Unit
    ): LinearLayout {
        val dp = resources.displayMetrics.density
        val isBlankTab = tab.conversationId.isBlank()
        val cleanAlias = tab.alias.trim()
        val roleBadge = tab.role?.badge?.trim().orEmpty()
        val normState = MentionStateHelper.normalizeStateKey(tab.runState)
        val agentLabel = SlashCompletionHelper.providerDisplayLabel(SlashCompletionHelper.effectiveProvider(tab))
        val fallbackTitle = tab.cwd.substringAfterLast('\\').substringAfterLast('/')
            .ifBlank { code.removePrefix("#").ifBlank { cleanAlias.ifBlank { "新对话" } } }
        val title = tab.title.ifBlank { fallbackTitle }
        val primaryLabel = if (cleanAlias.isNotEmpty()) {
            if (code.isNotEmpty()) "@$cleanAlias · $code" else "@$cleanAlias"
        } else {
            "@$code"
        }
        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (48 * dp).toInt()
            setBackgroundResource(R.drawable.bg_option_normal_ripple)
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            isClickable = true
            isFocusable = true
            setOnClickListener { onPick() }
        }
        val topRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        topRow.addView(TextView(this).apply {
            text = primaryLabel
            textSize = 13.5f
            typeface = Typeface.MONOSPACE
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.accent_blue_text))
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            maxWidth = (144 * dp).toInt()
        })
        topRow.addView(
            SlashCompletionHelper.buildMentionStatePillView(this, normState),
            LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            ).apply {
                marginStart = (6 * dp).toInt()
            }
        )
        topRow.addView(View(this), LinearLayout.LayoutParams(0, 1, 1f))
        if (roleBadge.isNotEmpty()) {
            topRow.addView(TextView(this).apply {
                text = roleBadge
                textSize = 10.5f
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                maxWidth = (76 * dp).toInt()
                setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_secondary))
                setBackgroundResource(R.drawable.bg_badge_version)
                setPadding((6 * dp).toInt(), (1.5f * dp).toInt(), (6 * dp).toInt(), (1.5f * dp).toInt())
            }, LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            ).apply {
                marginStart = (6 * dp).toInt()
            })
        }
        card.addView(topRow)
        if (title.isNotBlank()) {
            card.addView(TextView(this).apply {
                text = title
                textSize = 13f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_primary))
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                setPadding(0, (3 * dp).toInt(), 0, 0)
            })
        }
        val meta = buildString {
            append(agentLabel)
            if (isBlankTab && normState == MentionStateHelper.STATE_IDLE) append(" · 待首轮对话")
            if (tab.stateReason.isNotBlank()) append(" · ${tab.stateReason.trim()}")
            if (tab.cwd.isNotBlank()) append(" · ${tab.cwd}")
        }
        card.addView(TextView(this).apply {
            text = meta
            textSize = 11.5f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_muted))
            setPadding(0, (2 * dp).toInt(), 0, 0)
        })
        return card
    }

    private fun presentMentionSessionSheet(tabs: List<AgyTabSummary>) {
        if (!isActivityStarted || !isSlashActionAllowed()) return
        val pairedHosts = FedUiHelper.getCachedHosts(boundHostId)?.hosts.orEmpty()
        val candidates = SlashCompletionHelper.eligibleMentionTabs(
            currentConvId = conversationId,
            currentBoundPid = boundPid,
            tabs = tabs
        )
        if (pairedHosts.isNotEmpty()) {
            presentDualTabMentionSheet(candidates, pairedHosts)
            return
        }
        if (candidates.isEmpty()) {
            Toast.makeText(this, "当前没有其他活跃的 Agent 会话可 @", Toast.LENGTH_SHORT).show()
            return
        }
        val dp = resources.displayMetrics.density
        val (sheet, root) = ThemeHelper.createStyledSheet(this)
        root.addView(
            ThemeHelper.createSheetHeader(
                this,
                "@ 提及活跃 Agent 会话",
                "按空闲优先排序 · 支持 AGY / Claude / Codex / Pi 等所有活跃会话"
            )
        )
        val listBox = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }

        fun populateLocalCards(list: List<Pair<String, AgyTabSummary>>) {
            listBox.removeAllViews()
            if (list.isEmpty()) {
                listBox.addView(TextView(this).apply {
                    text = "当前没有其他活跃的 Agent 会话"
                    textSize = 13f
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_muted))
                    setPadding((4 * dp).toInt(), (12 * dp).toInt(), (4 * dp).toInt(), (12 * dp).toInt())
                })
                return
            }
            for ((code, tab) in list) {
                val insertToken = tab.alias.trim().ifEmpty { code }
                val card = buildMentionTabCard(code, tab) {
                    sheet.dismiss()
                    insertMentionAtCursor(insertToken)
                }
                listBox.addView(
                    card,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (6 * dp).toInt()
                    }
                )
            }
        }
        populateLocalCards(candidates)

        val scroll = MaxHeightScrollView(this, (resources.displayMetrics.heightPixels * 0.62f).toInt()).apply {
            isVerticalScrollBarEnabled = true
            addView(listBox)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        val btnCancel = com.google.android.material.button.MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "取消"
            textSize = 13f
            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_secondary))
            setOnClickListener { sheet.dismiss() }
        }
        root.addView(
            btnCancel,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (8 * dp).toInt()
            }
        )
        ThemeHelper.applyBottomSheetInsets(root, (18 * dp).toInt(), scroll, 200f)
        sheet.setContentView(root)
        val updater: (List<AgyTabSummary>) -> Unit = { freshTabs ->
            if (sheet.isShowing && !isFinishing && !isDestroyed) {
                val freshCandidates = SlashCompletionHelper.eligibleMentionTabs(
                    currentConvId = conversationId,
                    currentBoundPid = boundPid,
                    tabs = freshTabs
                )
                populateLocalCards(freshCandidates)
            }
        }
        activeMentionSheetUpdater = updater
        val mentionLifecycleObserver = object : androidx.lifecycle.DefaultLifecycleObserver {
            override fun onDestroy(owner: androidx.lifecycle.LifecycleOwner) {
                if (activeMentionSheetUpdater === updater) {
                    activeMentionSheetUpdater = null
                }
                if (sheet.isShowing) runCatching { sheet.dismiss() }
            }
        }
        lifecycle.addObserver(mentionLifecycleObserver)
        sheet.setOnDismissListener {
            lifecycle.removeObserver(mentionLifecycleObserver)
            if (activeMentionSheetUpdater === updater) {
                activeMentionSheetUpdater = null
            }
        }
        if (!ThemeHelper.safeShowSheet(this, sheet)) {
            lifecycle.removeObserver(mentionLifecycleObserver)
            if (activeMentionSheetUpdater === updater) {
                activeMentionSheetUpdater = null
            }
        }
    }

    // =========================================================================
    // Cross-Host Agent Federation helpers (M3 Android)
    // =========================================================================

    private fun refreshFedHostsForChat(force: Boolean = false) {
        if (boundHostId.isBlank()) return
        if (!force && FedUiHelper.getCachedHosts(boundHostId) != null) return
        if (fedHostsFetchJob?.isActive == true) return
        val reqTag = HostTag(boundHostId, boundEpoch)
        fedHostsFetchJob = scope.launch {
            try {
                val payload = withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.getFedHosts(reqTag)
                }
                if (isFinishing || isDestroyed ||
                    AgyChatApp.instance.getActiveHostId() != reqTag.hostId ||
                    AgyChatApp.instance.currentHostEpoch() != reqTag.epoch
                ) return@launch
                FedUiHelper.putCachedHosts(boundHostId, payload)
            } catch (_: Throwable) {
                // Silent best-effort sync for servers without federation enabled.
            }
        }
    }

    private fun cancelFedStage2Fetch() {
        fedStage2DebounceJob?.cancel()
        fedStage2DebounceJob = null
        fedStage2FetchingHandle = ""
        fedStage2FetchError = ""
    }

    private fun resetFedTransientState() {
        fedHostsFetchJob?.cancel()
        fedHostsFetchJob = null
        cancelFedStage2Fetch()
        activeFedAlert = null
        activeFedJobs.clear()
        pinnedOverride = null
        isPinToggling = false
        pinToggleSeq++
        if (::binding.isInitialized) {
            binding.llFedAlertSlot.removeAllViews()
            binding.llFedAlertSlot.visibility = View.GONE
        }
    }

    private fun triggerFedStage2Fetch(handle: String) {
        fedStage2DebounceJob?.cancel()
        fedStage2FetchingHandle = handle
        fedStage2FetchError = ""
        val reqTag = HostTag(boundHostId, boundEpoch)
        fedStage2DebounceJob = scope.launch {
            delay(150L) // 150ms debounce per @UI spec
            if (isFinishing || isDestroyed ||
                AgyChatApp.instance.getActiveHostId() != reqTag.hostId ||
                AgyChatApp.instance.currentHostEpoch() != reqTag.epoch
            ) return@launch
            try {
                val sessions = withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.getFedHostSessions(handle, reqTag)
                }
                if (isFinishing || isDestroyed ||
                    AgyChatApp.instance.getActiveHostId() != reqTag.hostId ||
                    AgyChatApp.instance.currentHostEpoch() != reqTag.epoch
                ) return@launch
                FedUiHelper.putCachedRemoteSessions(boundHostId, handle, sessions)
                fedStage2FetchingHandle = ""
                fedStage2FetchError = ""
                updateSlashSuggestions()
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                fedStage2FetchingHandle = ""
                if (!isFinishing && !isDestroyed && t !is HostSwitchingException) {
                    fedStage2FetchError = "查询 @$handle 失败：${t.message ?: "网络不可达"}"
                    updateSlashSuggestions()
                }
            }
        }
    }

    private fun resolveCurrentFedExposure(): FedExposureSummary? {
        if (::warmSession.isInitialized && warmSession.fedExposureSynced) {
            return warmSession.fedExposure
        }
        val tabs = ChatSessionStore.getCachedConversations(boundHostId)?.tabs.orEmpty()
        val cid = rootConversationId.ifBlank { conversationId }.trim()
        val tab = tabs.firstOrNull { t ->
            (cid.isNotEmpty() && t.conversationId == cid) || (boundPid > 0L && t.wtPid == boundPid)
        }
        return tab?.fedExposure
    }

    private fun resolveCurrentActiveFedTurn(): FedActiveTurnSummary? {
        if (::warmSession.isInitialized && warmSession.activeFedTurnSynced) {
            return warmSession.activeFedTurn
        }
        val tabs = ChatSessionStore.getCachedConversations(boundHostId)?.tabs.orEmpty()
        val cid = rootConversationId.ifBlank { conversationId }.trim()
        val tab = tabs.firstOrNull { t ->
            (cid.isNotEmpty() && t.conversationId == cid) || (boundPid > 0L && t.wtPid == boundPid)
        }
        return tab?.activeFedTurn
    }

    private fun updateFedHeaderUi() {
        if (!::binding.isInitialized) return
        val nowMs = System.currentTimeMillis()
        val exp = resolveCurrentFedExposure()
        FedUiHelper.applyFedExposureBadge(binding.tvChatFedBadge, exp, verbose = true, nowMs = nowMs)
        val turn = resolveCurrentActiveFedTurn()
        if (turn != null) {
            val isCtrl = turn.tier.equals("controlled_task", ignoreCase = true)
            val tone = if (isCtrl) FedUiHelper.HostStatusTone.AMBER else FedUiHelper.HostStatusTone.BLUE
            val (fgColor, bgColor, _) = FedUiHelper.resolveToneColors(this, tone)
            binding.llFedTurnBanner.setBackgroundColor(bgColor)
            binding.ivFedTurnIcon.setImageDrawable(
                FedUiHelper.buildTintedIcon(this, R.drawable.ic_fed_lock, fgColor, 16f)
            )
            binding.tvFedTurnText.setTextColor(fgColor)
            binding.tvFedTurnText.text = FedUiHelper.formatActiveTurnHeadline(turn, nowMs)
            binding.btnFedTakeover.text = if (turn.doneSent) "中断并接管" else "强制终止并接管"
            binding.llFedTurnBanner.visibility = View.VISIBLE
            binding.tvFedTurnText.setOnClickListener {
                FedSheetHelper.showFedApprovalsSheet(
                    activity = this,
                    scope = scope,
                    filterWtPid = boundPid
                )
            }
        } else {
            binding.llFedTurnBanner.visibility = View.GONE
            binding.tvFedTurnText.setOnClickListener(null)
        }
    }

    private fun openFedExposureSheetForCurrentSession() {
        if (activeSessionKind != "main") return
        val cid = rootConversationId.ifBlank { conversationId }.trim()
        val sessionKey = when {
            cid.isNotEmpty() -> "conv:$cid"
            boundPid > 0L -> "pid:$boundPid"
            else -> ""
        }
        val tabs = ChatSessionStore.getCachedConversations(boundHostId)?.tabs.orEmpty()
        val activeTab = tabs.firstOrNull { t ->
            (cid.isNotEmpty() && t.conversationId == cid) || (boundPid > 0L && t.wtPid == boundPid)
        }
        val cwd = activeTab?.cwd?.ifBlank { warmSession.contextStats?.cwd.orEmpty() }.orEmpty()
            .ifBlank { activeTab?.resumeCwd.orEmpty() }
            .ifBlank { AgyChatApp.instance.api.getCachedResumeMeta(boundHostId, cid)?.resumeCwd.orEmpty() }
        val alias = resolveCurrentSessionAlias()
        val displayTitle = if (alias.isNotEmpty()) "@$alias" else binding.tvChatTitle.text?.toString().orEmpty()
        val pairedHosts = FedUiHelper.getCachedHosts(boundHostId)?.hosts.orEmpty()
        FedSheetHelper.showFedExposureSheet(
            activity = this,
            scope = scope,
            sessionKey = sessionKey,
            displayTitle = displayTitle,
            provider = activeProviderName(),
            cwd = cwd,
            existing = resolveCurrentFedExposure(),
            pairedHosts = pairedHosts,
            onChanged = { updated ->
                if (::warmSession.isInitialized) {
                    warmSession.fedExposure = updated
                    warmSession.fedExposureSynced = true
                }
                updateTeamBadgeUi()
            },
            onOpenAudit = {
                FedSheetHelper.showFedHubSheet(
                    activity = this,
                    scope = scope,
                    initialTab = 1,
                    onHostsChanged = { updateTeamBadgeUi() }
                )
            }
        )
    }

    private fun presentDualTabMentionSheet(
        localCandidates: List<Pair<String, AgyTabSummary>>,
        pairedHosts: List<FedHostStatusView>
    ) {
        val dp = resources.displayMetrics.density
        val (sheet, root) = ThemeHelper.createStyledSheet(this)
        root.addView(
            ThemeHelper.createSheetHeader(
                this,
                "@ 提及会话",
                "切换选择本机活跃会话或已配对主机的已暴露会话"
            )
        )

        var tabIdx = 0
        val tabBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            background = FedUiHelper.buildColorBox(this@ChatActivity, R.color.bg_input, R.color.border_subtle, 10f)
            setPadding((3 * dp).toInt(), (3 * dp).toInt(), (3 * dp).toInt(), (3 * dp).toInt())
        }
        val tvLocalTab = TextView(this).apply {
            text = "本机会话 (${localCandidates.size})"
            textSize = 13f
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            isClickable = true
            isFocusable = true
        }
        val tvCrossTab = TextView(this).apply {
            text = "跨机会话 (${pairedHosts.size} 主机)"
            textSize = 13f
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            isClickable = true
            isFocusable = true
        }
        tabBar.addView(tvLocalTab, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        tabBar.addView(tvCrossTab, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        root.addView(
            tabBar,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )

        val localBox = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        val crossBox = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
        }

        fun populateLocalBox(list: List<Pair<String, AgyTabSummary>>) {
            localBox.removeAllViews()
            tvLocalTab.text = "本机会话 (${list.size})"
            if (list.isEmpty()) {
                localBox.addView(TextView(this).apply {
                    text = "当前没有其他本机活跃会话"
                    textSize = 13f
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_muted))
                    setPadding((4 * dp).toInt(), (12 * dp).toInt(), (4 * dp).toInt(), (12 * dp).toInt())
                })
                return
            }
            for ((code, tab) in list) {
                val insertToken = tab.alias.trim().ifEmpty { code }
                val card = buildMentionTabCard(code, tab) {
                    sheet.dismiss()
                    insertMentionAtCursor(insertToken)
                }
                localBox.addView(
                    card,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (6 * dp).toInt()
                    }
                )
            }
        }
        populateLocalBox(localCandidates)

        val remoteJobs = mutableListOf<Job>()
        val reqTag = HostTag(boundHostId, boundEpoch)

        fun renderCrossTab() {
            crossBox.removeAllViews()
            val isLockdown = FedUiHelper.getCachedHosts(boundHostId)?.lockdown == true
            if (isLockdown) {
                crossBox.addView(TextView(this).apply {
                    text = "跨机全局急停已激活，当前禁止向任何配对主机派发跨机消息。请先前往「跨主机协同与互信」解除急停。"
                    textSize = 12f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.fed_red_text))
                    background = FedUiHelper.buildColorBox(this@ChatActivity, R.color.fed_red_bg, R.color.fed_red_border, 10f)
                    setPadding((11 * dp).toInt(), (9 * dp).toInt(), (11 * dp).toInt(), (9 * dp).toInt())
                }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (8 * dp).toInt()
                })
                return
            }
            for (h in pairedHosts) {
                val status = FedUiHelper.describeFedHostStatus(h)
                val (tColor, bColor, brColor) = FedUiHelper.resolveToneColors(this, status.tone)
                val hostBox = LinearLayout(this).apply {
                    orientation = LinearLayout.VERTICAL
                    background = FedUiHelper.buildColorBox(this@ChatActivity, R.color.bg_card, R.color.border_subtle, 10f)
                    setPadding((11 * dp).toInt(), (9 * dp).toInt(), (11 * dp).toInt(), (9 * dp).toInt())
                }
                val head = LinearLayout(this).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                head.addView(TextView(this).apply {
                    text = "@${h.handle}"
                    textSize = 13.5f
                    typeface = Typeface.MONOSPACE
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_primary))
                }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                head.addView(TextView(this).apply {
                    text = status.label
                    textSize = 10.5f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(tColor)
                    background = FedUiHelper.buildPillRippleDrawable(this@ChatActivity, bColor, brColor, Color.TRANSPARENT, 999f)
                    setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
                })
                hostBox.addView(head)

                val sessListBox = LinearLayout(this).apply {
                    orientation = LinearLayout.VERTICAL
                    setPadding(0, (6 * dp).toInt(), 0, 0)
                }
                hostBox.addView(sessListBox)
                crossBox.addView(
                    hostBox,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (8 * dp).toInt()
                    }
                )

                fun populateSessions(list: List<FedExposedSessionSummary>?, errMsg: String = "") {
                    sessListBox.removeAllViews()
                    if (errMsg.isNotBlank()) {
                        sessListBox.addView(TextView(this).apply {
                            text = errMsg
                            textSize = 11.5f
                            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.fed_amber_text))
                        })
                        return
                    }
                    if (list == null) {
                        sessListBox.addView(TextView(this).apply {
                            text = "正在加载已暴露会话…"
                            textSize = 11.5f
                            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_muted))
                        })
                        return
                    }
                    if (list.isEmpty()) {
                        sessListBox.addView(TextView(this).apply {
                            text = "暂无已暴露会话（需在对端会话开启跨机接入）"
                            textSize = 11.5f
                            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_muted))
                        })
                        return
                    }
                    val sortedList = list.sortedWith(
                        compareBy<FedExposedSessionSummary>(
                            { MentionStateHelper.mentionStateRank(it.runState, it.busy) },
                            { it.alias.ifBlank { it.shortCode.ifBlank { it.sessionKey } }.lowercase(Locale.ROOT) }
                        )
                    )
                    for (s in sortedList) {
                        val seg = s.alias.trim().ifEmpty { s.shortCode.trim().ifEmpty { s.sessionKey.trim() } }
                        val blockedByLockdown = FedUiHelper.getCachedHosts(boundHostId)?.lockdown == true
                        val normState = MentionStateHelper.normalizeStateKey(s.runState, s.busy)
                        val tierLbl = FedUiHelper.tierShortLabel(s.tier) + if (s.unsafeSoftCli) "(软)" else ""
                        val item = LinearLayout(this).apply {
                            orientation = LinearLayout.VERTICAL
                            gravity = Gravity.CENTER_VERTICAL
                            minimumHeight = (48 * dp).toInt()
                            setBackgroundResource(R.drawable.bg_option_normal_ripple)
                            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                            isClickable = !blockedByLockdown
                            isFocusable = !blockedByLockdown
                            alpha = if (blockedByLockdown) 0.5f else 1f
                            if (!blockedByLockdown) {
                                setOnClickListener {
                                    sheet.dismiss()
                                    insertMentionAtCursor("${h.handle}/$seg")
                                }
                            }
                        }
                        val topRow = LinearLayout(this).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.CENTER_VERTICAL
                        }
                        topRow.addView(TextView(this).apply {
                            text = "@${h.handle}/$seg"
                            textSize = 12.5f
                            typeface = Typeface.MONOSPACE
                            setTypeface(typeface, Typeface.BOLD)
                            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.fed_blue_text))
                            maxLines = 1
                            ellipsize = TextUtils.TruncateAt.END
                            maxWidth = (128 * dp).toInt()
                        })
                        topRow.addView(
                            SlashCompletionHelper.buildMentionStatePillView(this, normState),
                            LinearLayout.LayoutParams(
                                ViewGroup.LayoutParams.WRAP_CONTENT,
                                ViewGroup.LayoutParams.WRAP_CONTENT
                            ).apply {
                                marginStart = (6 * dp).toInt()
                            }
                        )
                        topRow.addView(View(this), LinearLayout.LayoutParams(0, 1, 1f))
                        val hasRoleBadge = s.roleBadge.trim().isNotEmpty()
                        val trailingRole = s.roleBadge.trim().ifBlank { tierLbl }
                        if (trailingRole.isNotEmpty()) {
                            topRow.addView(TextView(this).apply {
                                text = trailingRole
                                textSize = 10.5f
                                maxLines = 1
                                ellipsize = TextUtils.TruncateAt.END
                                maxWidth = (76 * dp).toInt()
                                setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_secondary))
                                setBackgroundResource(R.drawable.bg_badge_version)
                                setPadding((6 * dp).toInt(), (1.5f * dp).toInt(), (6 * dp).toInt(), (1.5f * dp).toInt())
                            }, LinearLayout.LayoutParams(
                                ViewGroup.LayoutParams.WRAP_CONTENT,
                                ViewGroup.LayoutParams.WRAP_CONTENT
                            ).apply {
                                marginStart = (6 * dp).toInt()
                            })
                        }
                        item.addView(topRow)
                        item.addView(TextView(this).apply {
                            text = buildString {
                                append(s.title.ifBlank { seg })
                                if (hasRoleBadge) append(" · ").append(tierLbl)
                                if (s.workspaceName.isNotBlank()) append(" · ").append(s.workspaceName)
                            }
                            textSize = 11f
                            maxLines = 1
                            ellipsize = TextUtils.TruncateAt.END
                            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_muted))
                            setPadding(0, (2 * dp).toInt(), 0, 0)
                        })
                        sessListBox.addView(
                            item,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                bottomMargin = (4 * dp).toInt()
                            }
                        )
                    }
                }

                val cached = FedUiHelper.getCachedRemoteSessions(boundHostId, h.handle)
                if (cached != null) {
                    populateSessions(cached)
                } else {
                    populateSessions(null)
                    remoteJobs.add(scope.launch {
                        try {
                            val fetched = withContext(Dispatchers.IO) {
                                AgyChatApp.instance.api.getFedHostSessions(h.handle, reqTag)
                            }
                            if (!sheet.isShowing) return@launch
                            FedUiHelper.putCachedRemoteSessions(boundHostId, h.handle, fetched)
                            populateSessions(fetched)
                        } catch (e: CancellationException) {
                            throw e
                        } catch (t: Throwable) {
                            if (sheet.isShowing) populateSessions(null, "获取失败：${t.message ?: "对端离线"}")
                        }
                    })
                }
            }
        }

        fun updateTabs() {
            val selBg = FedUiHelper.buildColorBox(this, R.color.bg_surface, R.color.border_subtle, 8f)
            tvLocalTab.isSelected = (tabIdx == 0)
            tvCrossTab.isSelected = (tabIdx == 1)
            if (tabIdx == 0) {
                tvLocalTab.background = selBg
                tvLocalTab.setTextColor(ContextCompat.getColor(this, R.color.text_primary))
                tvLocalTab.setTypeface(null, Typeface.BOLD)
                tvCrossTab.background = null
                tvCrossTab.setTextColor(ContextCompat.getColor(this, R.color.text_secondary))
                tvCrossTab.setTypeface(null, Typeface.NORMAL)
                localBox.visibility = View.VISIBLE
                crossBox.visibility = View.GONE
            } else {
                tvCrossTab.background = selBg
                tvCrossTab.setTextColor(ContextCompat.getColor(this, R.color.text_primary))
                tvCrossTab.setTypeface(null, Typeface.BOLD)
                tvLocalTab.background = null
                tvLocalTab.setTextColor(ContextCompat.getColor(this, R.color.text_secondary))
                tvLocalTab.setTypeface(null, Typeface.NORMAL)
                localBox.visibility = View.GONE
                crossBox.visibility = View.VISIBLE
                renderCrossTab()
            }
        }
        tvLocalTab.setOnClickListener { if (tabIdx != 0) { tabIdx = 0; updateTabs() } }
        tvCrossTab.setOnClickListener { if (tabIdx != 1) { tabIdx = 1; updateTabs() } }
        updateTabs()

        val container = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            addView(localBox)
            addView(crossBox)
        }
        val scroll = MaxHeightScrollView(this, (resources.displayMetrics.heightPixels * 0.65f).toInt()).apply {
            isVerticalScrollBarEnabled = false
            addView(container)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        ThemeHelper.applyBottomSheetInsets(root, (18 * dp).toInt(), scroll, 200f)
        sheet.setContentView(root)
        sheet.behavior.apply {
            isFitToContents = true
            skipCollapsed = true
            isDraggable = false
            state = BottomSheetBehavior.STATE_EXPANDED
        }
        val lifecycleObserver = object : androidx.lifecycle.DefaultLifecycleObserver {
            override fun onDestroy(owner: androidx.lifecycle.LifecycleOwner) {
                remoteJobs.forEach { it.cancel() }
                if (sheet.isShowing) runCatching { sheet.dismiss() }
            }
        }
        val dualUpdater: (List<AgyTabSummary>) -> Unit = { freshTabs ->
            if (sheet.isShowing && !isFinishing && !isDestroyed) {
                val freshCandidates = SlashCompletionHelper.eligibleMentionTabs(
                    currentConvId = conversationId,
                    currentBoundPid = boundPid,
                    tabs = freshTabs
                )
                populateLocalBox(freshCandidates)
            }
        }
        activeMentionSheetUpdater = dualUpdater
        lifecycle.addObserver(lifecycleObserver)
        sheet.setOnDismissListener {
            if (activeMentionSheetUpdater === dualUpdater) {
                activeMentionSheetUpdater = null
            }
            lifecycle.removeObserver(lifecycleObserver)
            remoteJobs.forEach { it.cancel() }
        }
        if (!ThemeHelper.safeShowSheet(this, sheet)) {
            if (activeMentionSheetUpdater === dualUpdater) {
                activeMentionSheetUpdater = null
            }
            lifecycle.removeObserver(lifecycleObserver)
            remoteJobs.forEach { it.cancel() }
        }
    }

    private fun sendDirectCrossHostMessage(
        cmd: FedUiHelper.DirectCrossHostCommand,
        queueIfBusy: Boolean
    ) {
        if (isSending) return
        exitDeepHistoryForSendIfNeeded()
        val reqTag = HostTag(boundHostId, boundEpoch)
        val targetDisplay = "@${cmd.hostHandle}/${cmd.targetSession}"
        isSending = true
        updateActionButton()
        scope.launch {
            try {
                val res = withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.sendFedMessage(
                        host = cmd.hostHandle,
                        session = cmd.targetSession,
                        text = cmd.body,
                        queueIfBusy = queueIfBusy,
                        sourceWtPid = boundPid,
                        sourceConversationId = rootConversationId.ifBlank { conversationId },
                        hostTag = reqTag
                    )
                }
                if (isFinishing || isDestroyed ||
                    AgyChatApp.instance.getActiveHostId() != reqTag.hostId ||
                    AgyChatApp.instance.currentHostEpoch() != reqTag.epoch
                ) return@launch
                activeFedAlert = null
                clearInputAndDraft(preserveQuote = false)
                val tracked = FedTrackedJob(
                    reqId = res.reqId.ifBlank { "req-${System.currentTimeMillis()}" },
                    targetHost = cmd.hostHandle,
                    targetSession = cmd.targetSession,
                    state = res.state.ifBlank { if (res.queued) "QUEUED" else "OPEN" },
                    queued = res.queued,
                    redactedCount = res.redactedCount,
                    redactedCategories = res.redactionSummary
                )
                activeFedJobs.removeAll { it.reqId == tracked.reqId }
                activeFedJobs.add(0, tracked)
                if (activeFedJobs.size > 4) {
                    activeFedJobs.removeAt(activeFedJobs.lastIndex)
                }
                renderFedAlertSlot()
                val toast = if (tracked.queued) {
                    "已排入 $targetDisplay 队列"
                } else {
                    "已发送跨机请求到 $targetDisplay"
                }
                Toast.makeText(this@ChatActivity, toast, Toast.LENGTH_SHORT).show()
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (isFinishing || isDestroyed || t is HostSwitchingException ||
                    AgyChatApp.instance.getActiveHostId() != reqTag.hostId ||
                    AgyChatApp.instance.currentHostEpoch() != reqTag.epoch
                ) return@launch
                val rec = if (t is FedApiException) {
                    FedUiHelper.buildFedRecoveryInfo(
                        httpCode = t.httpCode,
                        errorCode = t.errorCode,
                        ruleId = t.ruleId,
                        runState = t.runState,
                        targetDisplay = targetDisplay,
                        rawMessage = t.message
                    )
                } else {
                    FedUiHelper.buildFedRecoveryInfo(
                        httpCode = 0,
                        errorCode = "network_error",
                        targetDisplay = targetDisplay,
                        rawMessage = t.message ?: "网络连接失败"
                    )
                }
                // Preserve composer draft on any cross-host failure so user can edit and retry.
                activeFedAlert = FedAlertCardState(
                    info = rec,
                    pendingCommand = if (rec.canQueueRetry) cmd else null
                )
                renderFedAlertSlot()
            } finally {
                isSending = false
                if (!isFinishing && !isDestroyed) {
                    updateActionButton()
                }
            }
        }
    }

    private fun pollFedJob(job: FedTrackedJob) {
        if (job.polling || job.cancelling) return
        val reqTag = HostTag(boundHostId, boundEpoch)
        job.polling = true
        renderFedAlertSlot()
        scope.launch {
            try {
                val rec = withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.getFedReqStatus(job.reqId, reqTag)
                }
                if (isFinishing || isDestroyed ||
                    AgyChatApp.instance.getActiveHostId() != reqTag.hostId ||
                    AgyChatApp.instance.currentHostEpoch() != reqTag.epoch
                ) return@launch
                job.state = rec.state.ifBlank { job.state }
                job.resultBody = rec.resultBody
                job.errorCode = rec.errorCode
                job.ruleId = rec.ruleId
                val resRedTotal = rec.resultRedactions.values.sum()
                if (resRedTotal > 0) {
                    job.redactedCount = resRedTotal
                    job.redactedCategories = rec.resultRedactions
                }
                if (job.resultBody.isNotBlank()) job.expanded = true
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (!isFinishing && !isDestroyed && t !is HostSwitchingException &&
                    AgyChatApp.instance.getActiveHostId() == reqTag.hostId &&
                    AgyChatApp.instance.currentHostEpoch() == reqTag.epoch
                ) {
                    Toast.makeText(this@ChatActivity, "刷新失败：${t.message}", Toast.LENGTH_SHORT).show()
                }
            } finally {
                job.polling = false
                if (!isFinishing && !isDestroyed &&
                    AgyChatApp.instance.getActiveHostId() == reqTag.hostId &&
                    AgyChatApp.instance.currentHostEpoch() == reqTag.epoch
                ) renderFedAlertSlot()
            }
        }
    }

    private fun cancelFedJob(job: FedTrackedJob) {
        if (job.cancelling) return
        val reqTag = HostTag(boundHostId, boundEpoch)
        job.cancelling = true
        renderFedAlertSlot()
        scope.launch {
            try {
                withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.cancelFedReq(job.reqId, reqTag)
                }
                if (isFinishing || isDestroyed ||
                    AgyChatApp.instance.getActiveHostId() != reqTag.hostId ||
                    AgyChatApp.instance.currentHostEpoch() != reqTag.epoch
                ) return@launch
                job.state = "CLOSED"
                renderFedAlertSlot()
                Toast.makeText(this@ChatActivity, "已发送取消请求", Toast.LENGTH_SHORT).show()
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (!isFinishing && !isDestroyed && t !is HostSwitchingException &&
                    AgyChatApp.instance.getActiveHostId() == reqTag.hostId &&
                    AgyChatApp.instance.currentHostEpoch() == reqTag.epoch
                ) {
                    Toast.makeText(this@ChatActivity, "取消失败：${t.message}", Toast.LENGTH_SHORT).show()
                }
            } finally {
                job.cancelling = false
                if (!isFinishing && !isDestroyed &&
                    AgyChatApp.instance.getActiveHostId() == reqTag.hostId &&
                    AgyChatApp.instance.currentHostEpoch() == reqTag.epoch
                ) renderFedAlertSlot()
            }
        }
    }

    private fun renderFedAlertSlot() {
        if (!::binding.isInitialized) return
        val slot = binding.llFedAlertSlot
        slot.removeAllViews()
        val alert = activeFedAlert
        if (alert == null && activeFedJobs.isEmpty()) {
            slot.visibility = View.GONE
            return
        }
        val dp = resources.displayMetrics.density
        slot.visibility = View.VISIBLE

        if (alert != null) {
            val info = alert.info
            val isRedTone = info.tone == FedUiHelper.HostStatusTone.RED
            val bgRes = if (isRedTone) R.color.fed_red_bg else R.color.fed_amber_bg
            val borderRes = if (isRedTone) R.color.fed_red_border else R.color.fed_amber_border
            val textRes = if (isRedTone) R.color.fed_red_text else R.color.fed_amber_text
            val rippleRes = if (isRedTone) R.color.fed_ripple_red else R.color.fed_ripple_amber
            val card = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                background = FedUiHelper.buildColorBox(this@ChatActivity, bgRes, borderRes, 10f)
                setPadding((11 * dp).toInt(), (9 * dp).toInt(), (11 * dp).toInt(), (9 * dp).toInt())
            }
            val top = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            val iconColor = ContextCompat.getColor(this, textRes)
            top.addView(ImageView(this).apply {
                layoutParams = LinearLayout.LayoutParams((15 * dp).toInt(), (15 * dp).toInt())
                setImageDrawable(FedUiHelper.buildTintedIcon(this@ChatActivity, R.drawable.ic_fed_warn, iconColor, 15f))
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            })
            top.addView(TextView(this).apply {
                text = info.title
                textSize = 12.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(iconColor)
                setPadding((6 * dp).toInt(), 0, (6 * dp).toInt(), 0)
            }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            top.addView(TextView(this).apply {
                text = "关闭"
                textSize = 11.5f
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_muted))
                setPadding((10 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt())
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    activeFedAlert = null
                    renderFedAlertSlot()
                }
            })
            card.addView(top)

            card.addView(TextView(this).apply {
                text = buildString {
                    append(info.summary)
                    if (info.guidance.isNotBlank()) {
                        append("\n")
                        append(info.guidance)
                    }
                }
                textSize = 11.5f
                setLineSpacing(0f, 1.22f)
                setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_primary))
                setPadding(0, (4 * dp).toInt(), 0, 0)
            })

            val actionRow = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.END
                setPadding(0, (7 * dp).toInt(), 0, 0)
            }
            var hasBtn = false
            fun addRecoveryActionBtn(btn: View) {
                if (actionRow.childCount > 0) {
                    val prev = actionRow.getChildAt(actionRow.childCount - 1)
                    (prev.layoutParams as? LinearLayout.LayoutParams)?.marginEnd = (8 * dp).toInt()
                }
                actionRow.addView(
                    btn,
                    LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.WRAP_CONTENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    )
                )
                hasBtn = true
            }
            if (info.canQueueRetry && alert.pendingCommand != null) {
                val cmdToQueue = alert.pendingCommand
                addRecoveryActionBtn(TextView(this).apply {
                    text = "加入对端队列"
                    textSize = 12f
                    setTypeface(typeface, Typeface.BOLD)
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    setTextColor(ContextCompat.getColor(this@ChatActivity, textRes))
                    background = FedUiHelper.buildPillRippleDrawable(
                        this@ChatActivity,
                        ContextCompat.getColor(this@ChatActivity, R.color.bg_surface),
                        ContextCompat.getColor(this@ChatActivity, borderRes),
                        ContextCompat.getColor(this@ChatActivity, rippleRes),
                        cornerRadiusDp = 999f
                    )
                    setPadding((14 * dp).toInt(), (6 * dp).toInt(), (14 * dp).toInt(), (6 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener { sendDirectCrossHostMessage(cmdToQueue, queueIfBusy = true) }
                })
            }
            if (info.ruleId.isNotEmpty() || info.errorCode == "privacy_blocked" || info.errorCode == "payload_too_large") {
                addRecoveryActionBtn(TextView(this).apply {
                    text = "返回修改"
                    textSize = 12f
                    setTypeface(typeface, Typeface.BOLD)
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    setTextColor(ContextCompat.getColor(this@ChatActivity, textRes))
                    background = FedUiHelper.buildPillRippleDrawable(
                        this@ChatActivity,
                        ContextCompat.getColor(this@ChatActivity, R.color.bg_surface),
                        ContextCompat.getColor(this@ChatActivity, borderRes),
                        ContextCompat.getColor(this@ChatActivity, rippleRes),
                        cornerRadiusDp = 999f
                    )
                    setPadding((14 * dp).toInt(), (6 * dp).toInt(), (14 * dp).toInt(), (6 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        binding.etMessage.requestFocus()
                        binding.etMessage.setSelection(binding.etMessage.text?.length ?: 0)
                    }
                })
            }
            if (info.errorCode == "circuit_open" || info.errorCode == "lockdown_active") {
                addRecoveryActionBtn(TextView(this).apply {
                    text = "查看主机状态"
                    textSize = 12f
                    setTypeface(typeface, Typeface.BOLD)
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    setTextColor(ContextCompat.getColor(this@ChatActivity, textRes))
                    background = FedUiHelper.buildPillRippleDrawable(
                        this@ChatActivity,
                        ContextCompat.getColor(this@ChatActivity, R.color.bg_surface),
                        ContextCompat.getColor(this@ChatActivity, borderRes),
                        ContextCompat.getColor(this@ChatActivity, rippleRes),
                        cornerRadiusDp = 999f
                    )
                    setPadding((14 * dp).toInt(), (6 * dp).toInt(), (14 * dp).toInt(), (6 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        FedSheetHelper.showFedHubSheet(
                            activity = this@ChatActivity,
                            scope = scope,
                            onHostsChanged = { updateTeamBadgeUi() }
                        )
                    }
                })
            }
            if (info.copyCommand.isNotBlank()) {
                addRecoveryActionBtn(TextView(this).apply {
                    text = "复制 ${info.copyCommand}"
                    textSize = 12f
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    typeface = Typeface.MONOSPACE
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.fed_blue_text))
                    background = FedUiHelper.buildPillRippleDrawable(
                        this@ChatActivity,
                        ContextCompat.getColor(this@ChatActivity, R.color.fed_blue_bg),
                        ContextCompat.getColor(this@ChatActivity, R.color.fed_blue_border),
                        ContextCompat.getColor(this@ChatActivity, R.color.fed_ripple_blue),
                        cornerRadiusDp = 999f
                    )
                    setPadding((12 * dp).toInt(), (6 * dp).toInt(), (12 * dp).toInt(), (6 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                        cm?.setPrimaryClip(ClipData.newPlainText("fed_cmd", info.copyCommand))
                        Toast.makeText(this@ChatActivity, "已复制命令", Toast.LENGTH_SHORT).show()
                    }
                })
            }
            if (hasBtn) card.addView(actionRow)
            slot.addView(
                card,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    if (activeFedJobs.isNotEmpty()) bottomMargin = (6 * dp).toInt()
                }
            )
        }

        for ((idx, job) in activeFedJobs.withIndex()) {
            val st = job.state.uppercase(Locale.ROOT)
            val isTerminal = FedUiHelper.isReqTerminalState(st)
            val tone = when (st) {
                "DONE" -> FedUiHelper.HostStatusTone.GREEN
                "REJECTED", "FAILED" -> FedUiHelper.HostStatusTone.RED
                "TIMED_OUT" -> FedUiHelper.HostStatusTone.AMBER
                "CLOSED", "CANCELLED" -> FedUiHelper.HostStatusTone.MUTED
                else -> FedUiHelper.HostStatusTone.BLUE
            }
            val (tColor, bColor, brColor) = FedUiHelper.resolveToneColors(this, tone)
            val card = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                background = FedUiHelper.buildColorBox(this@ChatActivity, R.color.bg_card, R.color.border_subtle, 10f)
                setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
            }
            val canToggleResult = job.resultBody.isNotBlank()
            val head = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                minimumHeight = (44 * dp).toInt()
                if (canToggleResult) {
                    background = FedUiHelper.buildPillRippleDrawable(
                        context = this@ChatActivity,
                        fillColor = Color.TRANSPARENT,
                        strokeColor = Color.TRANSPARENT,
                        rippleColor = ContextCompat.getColor(this@ChatActivity, R.color.fed_ripple_blue),
                        cornerRadiusDp = 8f,
                        strokeWidthDp = 0f
                    )
                    setPadding((2 * dp).toInt(), 0, (2 * dp).toInt(), 0)
                    isClickable = true
                    isFocusable = true
                    contentDescription = "@${job.targetHost}/${job.targetSession}，${if (job.expanded) "已展开结果，点击收起" else "已折叠结果，点击展开"}"
                    setOnClickListener {
                        job.expanded = !job.expanded
                        renderFedAlertSlot()
                    }
                }
            }
            head.addView(TextView(this).apply {
                text = when (st) {
                    "DONE" -> "已完成"
                    "REJECTED" -> "已拒绝"
                    "FAILED" -> "失败"
                    "TIMED_OUT" -> "已超时"
                    "CLOSED", "CANCELLED" -> "已取消"
                    "QUEUED" -> "排队中"
                    "ACKED" -> "处理中"
                    else -> "异步已发出"
                }
                textSize = 10.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(tColor)
                background = FedUiHelper.buildPillRippleDrawable(this@ChatActivity, bColor, brColor, Color.TRANSPARENT, 999f)
                setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
            })
            head.addView(TextView(this).apply {
                text = "@${job.targetHost}/${job.targetSession}"
                textSize = 12f
                typeface = Typeface.MONOSPACE
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_primary))
                setPadding((6 * dp).toInt(), 0, (4 * dp).toInt(), 0)
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
            }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            if (canToggleResult) {
                head.addView(TextView(this).apply {
                    text = if (job.expanded) "▴\uFE0E" else "▾\uFE0E"
                    textSize = 11f
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_muted))
                    setPadding((4 * dp).toInt(), 0, (2 * dp).toInt(), 0)
                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                })
            }
            head.addView(TextView(this).apply {
                text = "移除"
                textSize = 11.5f
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_muted))
                background = FedUiHelper.buildPillRippleDrawable(
                    context = this@ChatActivity,
                    fillColor = Color.TRANSPARENT,
                    strokeColor = Color.TRANSPARENT,
                    rippleColor = ContextCompat.getColor(this@ChatActivity, R.color.fed_ripple_blue),
                    cornerRadiusDp = 6f,
                    strokeWidthDp = 0f
                )
                setPadding((8 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt())
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    activeFedJobs.removeAll { it.reqId == job.reqId }
                    renderFedAlertSlot()
                }
            })
            card.addView(head)

            if (job.redactedCount > 0) {
                val cats = FedUiHelper.formatRedactedCategories(job.redactedCategories)
                card.addView(TextView(this).apply {
                    text = if (cats.isNotEmpty()) "已脱敏 ${job.redactedCount} 处：$cats" else "已脱敏 ${job.redactedCount} 处"
                    textSize = 11f
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.fed_blue_text))
                    setPadding(0, (4 * dp).toInt(), 0, 0)
                })
            }
            if (job.errorCode.isNotBlank() || job.errorMessage.isNotBlank() || job.ruleId.isNotBlank()) {
                card.addView(TextView(this).apply {
                    text = buildString {
                        if (job.ruleId.isNotBlank()) append("规则 ${job.ruleId} · ")
                        append(job.errorMessage.ifBlank { job.errorCode })
                    }
                    textSize = 11.5f
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.fed_amber_text))
                    setPadding(0, (4 * dp).toInt(), 0, 0)
                })
            }
            if (job.resultBody.isNotBlank() && job.expanded) {
                card.addView(TextView(this).apply {
                    text = job.resultBody
                    textSize = 12f
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_primary))
                    background = FedUiHelper.buildColorBox(this@ChatActivity, R.color.bg_input, R.color.border_subtle, 8f)
                    setPadding((8 * dp).toInt(), (6 * dp).toInt(), (8 * dp).toInt(), (6 * dp).toInt())
                    setTextIsSelectable(true)
                    maxLines = 8
                    ellipsize = TextUtils.TruncateAt.END
                }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (5 * dp).toInt()
                })
            }

            val bar = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.END
                setPadding(0, (4 * dp).toInt(), 0, 0)
            }
            if (!isTerminal) {
                bar.addView(TextView(this).apply {
                    text = if (job.polling) "刷新中…" else "拉取状态"
                    textSize = 12f
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.fed_blue_text))
                    setPadding((10 * dp).toInt(), (4 * dp).toInt(), (10 * dp).toInt(), (4 * dp).toInt())
                    isClickable = !job.polling && !job.cancelling
                    isFocusable = true
                    setOnClickListener { pollFedJob(job) }
                })
                bar.addView(TextView(this).apply {
                    text = if (job.cancelling) "取消中…" else "取消"
                    textSize = 12f
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.fed_red_text))
                    setPadding((10 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt())
                    isClickable = !job.cancelling
                    isFocusable = true
                    setOnClickListener { cancelFedJob(job) }
                })
            } else if (job.resultBody.isNotBlank()) {
                bar.addView(TextView(this).apply {
                    text = if (job.expanded) "折叠结果" else "展开结果"
                    textSize = 12f
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.fed_blue_text))
                    setPadding((10 * dp).toInt(), (4 * dp).toInt(), (10 * dp).toInt(), (4 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        job.expanded = !job.expanded
                        renderFedAlertSlot()
                    }
                })
                bar.addView(TextView(this).apply {
                    text = "复制结果"
                    textSize = 12f
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_secondary))
                    setPadding((10 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                        cm?.setPrimaryClip(ClipData.newPlainText("fed_result", job.resultBody))
                        Toast.makeText(this@ChatActivity, "已复制脱敏结果", Toast.LENGTH_SHORT).show()
                    }
                })
            }
            if (bar.childCount > 0) card.addView(bar)
            slot.addView(
                card,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    if (idx < activeFedJobs.lastIndex) bottomMargin = (6 * dp).toInt()
                }
            )
        }
    }

    private fun insertMentionAtCursor(code: String) {
        if (!::binding.isInitialized || isFinishing || isDestroyed) return
        val cur = binding.etMessage.text?.toString().orEmpty()
        val selStart = binding.etMessage.selectionStart.takeIf { it >= 0 }?.coerceIn(0, cur.length) ?: cur.length
        val selEnd = binding.etMessage.selectionEnd.takeIf { it >= 0 }?.coerceIn(0, cur.length) ?: selStart
        var start = minOf(selStart, selEnd)
        var end = maxOf(selStart, selEnd)
        if (start == end) {
            SlashCompletionHelper.extractMentionToken(cur, start)?.let { tok ->
                start = tok.atIndex
                end = tok.endIndex
            }
        }
        val prev = cur.getOrNull(start - 1)
        val needsLeadingSpace = prev != null && (
            (prev in 'a'..'z') || (prev in 'A'..'Z') || (prev in '0'..'9') ||
                prev == '_' || prev == '.' || prev == '-' || prev == '+' || prev == '@'
            )
        val nextChar = cur.getOrNull(end)
        val hasTrailingSpace = nextChar?.isWhitespace() == true
        val insertText = buildString {
            if (needsLeadingSpace) append(' ')
            append('@').append(code)
            if (!hasTrailingSpace) append(' ')
        }
        val updated = cur.substring(0, start) + insertText + cur.substring(end)
        val extraSkip = if (nextChar == ' ') 1 else 0
        val newCursor = (start + insertText.length + extraSkip).coerceIn(0, updated.length)
        slashDismissedText = ""
        binding.etMessage.setText(updated)
        binding.etMessage.setSelection(newCursor)
        binding.etMessage.requestFocus()
        hideSlashSuggestions()
    }

    private fun showEditTitleSheet(focusAlias: Boolean = false) {
        if (isFinishing || isDestroyed || activeSessionKind != "main") return
        val targetConvId = rootConversationId.ifBlank { conversationId }.trim()
        val targetPid = if (boundPid > 0L) boundPid else rootBoundPid
        if (targetConvId.isEmpty() && targetPid <= 0L) {
            Toast.makeText(this, "当前会话尚未就绪，暂无法编辑名称与别名", Toast.LENGTH_SHORT).show()
            return
        }
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) {
            return
        }
        val curTitle = rootTitle.ifBlank { binding.tvChatTitle.text?.toString().orEmpty() }
        val curAlias = resolveCurrentSessionAlias()
        val targetSession = warmSession
        activeAliasSheet = null
        var createdSheet: BottomSheetDialog? = null
        createdSheet = SessionAliasSheetHelper.show(
            activity = this,
            scope = scope,
            conversationId = targetConvId,
            wtPid = targetPid,
            currentTitle = curTitle,
            currentAlias = curAlias,
            focusAlias = focusAlias,
            onAliasChanged = { newAlias, _, _ ->
                if (isFinishing || isDestroyed) return@show
                if (warmSession === targetSession) {
                    targetSession.alias = newAlias
                    targetSession.aliasSynced = true
                }
                updateTeamBadgeUi()
            },
            onTitleChanged = { newTitle ->
                if (isFinishing || isDestroyed) return@show
                val display = newTitle.ifBlank { curTitle }
                if (warmSession === targetSession) {
                    targetSession.title = display
                    rootTitle = display
                    binding.tvChatTitle.text = UiFormatHelper.cleanDisplayTitle(display).ifBlank { display }
                }
            },
            onDismiss = {
                if (activeAliasSheet === createdSheet) {
                    activeAliasSheet = null
                }
            }
        )
        activeAliasSheet = createdSheet
    }

    private fun setupInputImagePaste() {
        ViewCompat.setOnReceiveContentListener(
            binding.etMessage,
            RECEIVE_IMAGE_MIME_TYPES
        ) { _, payload ->
            val desc = payload.clip.description
            val split = payload.partition { item -> isImageClipItem(item, desc) }
            val imageContent = split.first
            val remaining = split.second
            if (imageContent != null) {
                handleReceivedImageContent(imageContent)
            }
            remaining
        }
    }

    private fun isImageClipItem(item: ClipData.Item, desc: ClipDescription): Boolean {
        val uri = item.uri ?: return false
        val scheme = uri.scheme?.lowercase(Locale.ROOT).orEmpty()
        if (scheme != "content") return false
        val resolvedMime = runCatching { contentResolver.getType(uri)?.lowercase(Locale.ROOT).orEmpty() }
            .getOrDefault("")
        if (resolvedMime.isNotEmpty() &&
            resolvedMime != "*/*" &&
            resolvedMime != "application/octet-stream"
        ) {
            return resolvedMime.startsWith("image/")
        }
        for (i in 0 until desc.mimeTypeCount) {
            if (desc.getMimeType(i).lowercase(Locale.ROOT).startsWith("image/")) {
                return true
            }
        }
        return false
    }

    private fun handleReceivedImageContent(imageContent: ContentInfoCompat) {
        val clip = imageContent.clip
        val fallbackMime = (0 until clip.description.mimeTypeCount)
            .map { clip.description.getMimeType(it).lowercase(Locale.ROOT) }
            .firstOrNull { it.startsWith("image/") && it != "image/*" }
        val rawUris = mutableListOf<Uri>()
        for (i in 0 until clip.itemCount) {
            val u = clip.getItemAt(i)?.uri ?: continue
            if (!rawUris.contains(u)) rawUris.add(u)
        }
        if (rawUris.isEmpty()) return

        if (activeSessionKind != "main" || boundPid <= 0L) {
            Toast.makeText(this, "请先在电脑终端恢复对话后再发送图片", Toast.LENGTH_SHORT).show()
            return
        }
        if (isSending) {
            Toast.makeText(this, "正在发送中，请稍候", Toast.LENGTH_SHORT).show()
            return
        }
        val availableSlots = maxPendingImages - (pendingImageUris.size + inFlightPastedImages)
        if (availableSlots <= 0) {
            Toast.makeText(this, "单条消息最多附加 $maxPendingImages 张图片", Toast.LENGTH_SHORT).show()
            return
        }
        val truncatedByLimit = rawUris.size > availableSlots
        val toImport = rawUris.take(availableSlots)
        val targetSession = warmSession
        val importCount = toImport.size
        inFlightPastedImages += importCount
        updateActionButton()

        val protectedUris = ChatSessionStore.allReferencedDraftImageUris() +
            pendingImageUris.map { it.toString() } +
            inFlightSendingImageUris
        scope.launch(Dispatchers.IO) {
            var accounted = true
            try {
                // Run IO immediately on Dispatchers.IO while keeping imageContent strongly reachable
                // so short-lived IME / clipboard URI read grants stay valid during copy.
                val imported = mutableListOf<Uri>()
                try {
                    for (src in toImport) {
                        ensureActive()
                        val cached = ChatImageHelper.cachePastedImageUri(
                            context = this@ChatActivity,
                            sourceUri = src,
                            fallbackMime = fallbackMime,
                            protectedUris = protectedUris
                        )
                        if (cached != null) imported.add(cached)
                    }
                } catch (ce: CancellationException) {
                    ChatImageHelper.cleanupPastedImageFilesAsync(this@ChatActivity, imported)
                    throw ce
                } finally {
                    if (Build.VERSION.SDK_INT >= 28) {
                        Reference.reachabilityFence(imageContent)
                    }
                }

                withContext(Dispatchers.Main) {
                    if (accounted) {
                        inFlightPastedImages = (inFlightPastedImages - importCount).coerceAtLeast(0)
                        accounted = false
                    }
                    if (isFinishing || isDestroyed ||
                        isSending ||
                        warmSession !== targetSession ||
                        activeSessionKind != "main" ||
                        boundPid <= 0L
                    ) {
                        ChatImageHelper.cleanupPastedImageFilesAsync(this@ChatActivity, imported)
                        if (!isFinishing && !isDestroyed) {
                            updateActionButton()
                        }
                        return@withContext
                    }

                    val existingHashes = pendingImageUris.mapNotNull {
                        ChatImageHelper.pastedImageHash(this@ChatActivity, it)
                    }.toMutableSet()
                    var added = 0
                    var duplicateCount = 0
                    val unusedCleanup = mutableListOf<Uri>()
                    for (u in imported) {
                        val h = ChatImageHelper.pastedImageHash(this@ChatActivity, u)
                        if (pendingImageUris.contains(u) || (h != null && !existingHashes.add(h))) {
                            duplicateCount++
                            unusedCleanup.add(u)
                            continue
                        }
                        if (pendingImageUris.size >= maxPendingImages) {
                            unusedCleanup.add(u)
                            continue
                        }
                        pendingImageUris.add(u)
                        added++
                    }
                    if (unusedCleanup.isNotEmpty()) {
                        ChatImageHelper.cleanupPastedImageFilesAsync(this@ChatActivity, unusedCleanup)
                    }
                    if (added > 0) {
                        persistPendingImagesToWarmSession()
                        binding.rootChat.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
                        renderPendingImagesPanel()
                        updateActionButton()
                        if (truncatedByLimit || unusedCleanup.size > duplicateCount) {
                            Toast.makeText(
                                this@ChatActivity,
                                "单条消息最多附加 $maxPendingImages 张图片",
                                Toast.LENGTH_SHORT
                            ).show()
                        }
                    } else {
                        updateActionButton()
                        if (duplicateCount > 0) {
                            Toast.makeText(this@ChatActivity, "该图片已在待发送列表中", Toast.LENGTH_SHORT).show()
                        } else {
                            Toast.makeText(this@ChatActivity, "无法读取剪贴板中的图片", Toast.LENGTH_SHORT).show()
                        }
                    }
                }
            } finally {
                if (accounted) {
                    withContext(NonCancellable + Dispatchers.Main.immediate) {
                        inFlightPastedImages = (inFlightPastedImages - importCount).coerceAtLeast(0)
                        if (!isFinishing && !isDestroyed) {
                            updateActionButton()
                        }
                    }
                }
            }
        }
    }

    private fun persistPendingImagesToWarmSession() {
        if (!::warmSession.isInitialized || activeSessionKind != "main") return
        ChatSessionStore.saveDraftImages(warmSession, pendingImageUris.map { it.toString() })
    }

    private fun cleanupUnreferencedDraftImagesAsync(uris: Collection<Uri>) {
        if (uris.isEmpty()) return
        val referenced = ChatSessionStore.allReferencedDraftImageUris() + inFlightSendingImageUris
        val toDelete = uris.filter { it.toString() !in referenced }
        if (toDelete.isNotEmpty()) {
            ChatImageHelper.cleanupPastedImageFilesAsync(applicationContext, toDelete)
        }
    }

    private fun restorePendingImagesFromWarmSession() {
        pendingImageUris.clear()
        lastPendingImagesKey = ""
        if (!::warmSession.isInitialized || activeSessionKind != "main") {
            renderPendingImagesPanel()
            updateActionButton()
            return
        }
        val targetSession = warmSession
        val stored = targetSession.draftImageUris.toList()
        if (stored.isEmpty()) {
            renderPendingImagesPanel()
            updateActionButton()
            return
        }
        val parsedUris = mutableListOf<Uri>()
        for (raw in stored) {
            val parsed = runCatching { Uri.parse(raw) }.getOrNull() ?: continue
            if (parsedUris.size < maxPendingImages && !parsedUris.contains(parsed)) {
                parsedUris.add(parsed)
            }
        }
        pendingImageUris.addAll(parsedUris)
        renderPendingImagesPanel()
        updateActionButton()

        // Verify readability off the main thread so OS cache eviction or expired URIs are pruned safely.
        val appCtx = applicationContext
        scope.launch(Dispatchers.IO) {
            val deadUris = parsedUris.filterNot { ChatImageHelper.isDraftImageReadable(appCtx, it) }
            if (deadUris.isEmpty()) return@launch
            val deadSet = deadUris.map { it.toString() }.toSet()
            withContext(Dispatchers.Main) {
                val remaining = targetSession.draftImageUris.filter { it !in deadSet }
                if (remaining.size != targetSession.draftImageUris.size) {
                    ChatSessionStore.saveDraftImages(targetSession, remaining)
                }
                if (!isFinishing && !isDestroyed && warmSession === targetSession && activeSessionKind == "main") {
                    if (pendingImageUris.removeAll { it.toString() in deadSet }) {
                        renderPendingImagesPanel()
                        updateActionButton()
                    }
                }
            }
        }
    }

    private fun openImagePicker() {
        if (boundPid <= 0L) {
            Toast.makeText(this, "请先在电脑终端恢复对话后再发送图片", Toast.LENGTH_SHORT).show()
            return
        }
        if (pendingImageUris.size + inFlightPastedImages >= maxPendingImages) {
            Toast.makeText(this, "单条消息最多附加 $maxPendingImages 张图片", Toast.LENGTH_SHORT).show()
            return
        }
        runCatching {
            pickImagesLauncher.launch(
                PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly)
            )
        }.onFailure {
            Toast.makeText(this, "无法打开图片选择器: ${it.message}", Toast.LENGTH_LONG).show()
        }
    }

    private fun renderPendingImagesPanel() {
        val online = boundPid > 0L
        val key = "$online|$isSending|${pendingImageUris.joinToString("\u0000")}"
        if (key == lastPendingImagesKey) return
        lastPendingImagesKey = key

        if (!online || pendingImageUris.isEmpty()) {
            binding.panelPendingImages.visibility = View.GONE
            binding.llPendingImages.removeAllViews()
            return
        }
        binding.panelPendingImages.visibility = View.VISIBLE
        binding.llPendingImages.removeAllViews()
        val dp = resources.displayMetrics.density
        val sizePx = (66 * dp).toInt()
        val badgePx = (20 * dp).toInt()

        for (uri in pendingImageUris.toList()) {
            val frame = FrameLayout(this).apply {
                setBackgroundResource(R.drawable.bg_code_card)
                clipToOutline = true
            }
            val iv = ImageView(this).apply {
                scaleType = ImageView.ScaleType.CENTER_CROP
                setBackgroundColor(ContextCompat.getColor(this@ChatActivity, R.color.bg_code_header))
                contentDescription = "预览图片"
                tag = uri
                setOnClickListener {
                    val now = System.currentTimeMillis()
                    if (now - lastImagePreviewClickMs < 350L) return@setOnClickListener
                    lastImagePreviewClickMs = now
                    openInAppPreviewLocal(uri, "", forceImage = true, galleryUris = pendingImageUris.toList())
                }
            }
            frame.addView(iv, FrameLayout.LayoutParams(sizePx, sizePx))

            if (!isSending) {
                val btnDel = TextView(this).apply {
                    text = "×"
                    contentDescription = "移除此图片"
                    textSize = 12f
                    gravity = Gravity.CENTER
                    setTextColor(Color.WHITE)
                    setBackgroundColor(Color.argb(185, 15, 23, 42))
                    setOnClickListener {
                        if (isSending) return@setOnClickListener
                        pendingImageUris.remove(uri)
                        persistPendingImagesToWarmSession()
                        cleanupUnreferencedDraftImagesAsync(listOf(uri))
                        renderPendingImagesPanel()
                        updateActionButton()
                    }
                }
                frame.addView(
                    btnDel,
                    FrameLayout.LayoutParams(badgePx, badgePx, Gravity.TOP or Gravity.END)
                )
            }

            binding.llPendingImages.addView(
                frame,
                LinearLayout.LayoutParams(sizePx, sizePx).apply {
                    marginEnd = (8 * dp).toInt()
                }
            )

            scope.launch {
                val bmp = withContext(Dispatchers.IO) {
                    ChatImageHelper.decodeLocalThumbnail(this@ChatActivity, uri, 220)
                }
                if (bmp != null && iv.tag == uri && !isFinishing && !isDestroyed) {
                    iv.setImageBitmap(bmp)
                }
            }
        }
    }

    private fun setupInsetsAndImeLifting() {
        val baseTop = binding.appBarChat.paddingTop
        val minKeyboardPx = (120 * resources.displayMetrics.density).toInt()

        fun applyRootBottom(newBottom: Int) {
            if (newBottom == lastAppliedBottom) return
            val wasKeyboardOpen = lastAppliedBottom > lastNavBottom + 20
            val isKeyboardOpen = newBottom > lastNavBottom + 20
            lastAppliedBottom = newBottom
            binding.rootChat.setPadding(
                binding.rootChat.paddingLeft,
                binding.rootChat.paddingTop,
                binding.rootChat.paddingRight,
                newBottom
            )
            if (!wasKeyboardOpen && isKeyboardOpen && !userScrolledUp) {
                binding.rvMessages.post { scrollToBottom() }
            }
        }

        ViewCompat.setOnApplyWindowInsetsListener(binding.rootChat) { _, insets ->
            val topBars = insets.getInsets(
                WindowInsetsCompat.Type.statusBars() or WindowInsetsCompat.Type.displayCutout()
            )
            val navBars = insets.getInsets(WindowInsetsCompat.Type.navigationBars())
            val imeBars = insets.getInsets(WindowInsetsCompat.Type.ime())

            binding.appBarChat.setPadding(
                binding.appBarChat.paddingLeft,
                baseTop + topBars.top,
                binding.appBarChat.paddingRight,
                binding.appBarChat.paddingBottom
            )
            lastNavBottom = navBars.bottom
            lastImeBottom = imeBars.bottom
            applyRootBottom(maxOf(lastNavBottom, lastImeBottom))
            WindowInsetsCompat.CONSUMED
        }

        ViewCompat.setWindowInsetsAnimationCallback(
            binding.rootChat,
            object : WindowInsetsAnimationCompat.Callback(DISPATCH_MODE_CONTINUE_ON_SUBTREE) {
                override fun onProgress(
                    insets: WindowInsetsCompat,
                    runningAnimations: MutableList<WindowInsetsAnimationCompat>
                ): WindowInsetsCompat {
                    val imeBottom = insets.getInsets(WindowInsetsCompat.Type.ime()).bottom
                    val navBottom = insets.getInsets(WindowInsetsCompat.Type.navigationBars()).bottom
                    lastNavBottom = navBottom
                    lastImeBottom = imeBottom
                    applyRootBottom(maxOf(navBottom, imeBottom))
                    return insets
                }
            }
        )

        // Fallback for Android 10 (API 29) and OEM ROMs where edge-to-edge reports ime.bottom == 0.
        val listener = ViewTreeObserver.OnGlobalLayoutListener {
            if (lastImeBottom > 0) return@OnGlobalLayoutListener
            val rect = Rect()
            window.decorView.getWindowVisibleDisplayFrame(rect)
            val decorH = window.decorView.height
            if (decorH <= 0) return@OnGlobalLayoutListener
            val diff = (decorH - rect.bottom).coerceAtLeast(0)
            val effective = if (diff >= minKeyboardPx) diff else lastNavBottom
            applyRootBottom(maxOf(lastNavBottom, effective))
        }
        globalLayoutListener = listener
        window.decorView.viewTreeObserver.addOnGlobalLayoutListener(listener)
        ViewCompat.requestApplyInsets(binding.rootChat)
    }

    private var downloadCardRefreshPending = false
    private val downloadCardRefreshRunnable = Runnable {
        downloadCardRefreshPending = false
        if (isActivityStarted && !isFinishing && !isDestroyed && ::adapter.isInitialized && adapter.hasAnyBoundFileCards()) {
            adapter.refreshFileCards()
        }
    }
    private val downloadStoreListener: () -> Unit = {
        if (!downloadCardRefreshPending && isActivityStarted && !isFinishing && !isDestroyed &&
            ::adapter.isInitialized && adapter.hasAnyBoundFileCards()
        ) {
            downloadCardRefreshPending = true
            binding.rootChat.postDelayed(downloadCardRefreshRunnable, 450L)
        }
    }

    override fun onStart() {
        super.onStart()
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) {
            finish()
            return
        }
        isActivityStarted = true
        DownloadTaskStore.init(this)
        DownloadTaskStore.addListener(downloadStoreListener)
        if (BuildConfig.IS_VOICE_BETA && ::binding.isInitialized) {
            renderInlineVoiceCallState(io.qzz.ifly.agychat.voice.VoiceSessionService.state.value)
        }
        SessionNotifier.setActiveChat(boundHostId, conversationId, boundPid)
        app.pokeNetworkAsync()
        ensureSlashCatalogLoaded(forceRefresh = false)
        updateTeamBadgeUi()
        if (activeSessionKind == "main" && boundPid > 0L) {
            ensureMentionTabsFresh(force = false)
        }
        teamRefreshJob?.cancel()
        teamRefreshJob = scope.launch {
            while (isActivityStarted && !isFinishing && !isDestroyed) {
                delay(15_000L)
                if (isActivityStarted && !isFinishing && !isDestroyed &&
                    activeSessionKind == "main" && boundPid > 0L && rootConversationId.isNotBlank()
                ) {
                    ensureMentionTabsFresh(force = false)
                }
            }
        }
        ChatSessionStore.attach(warmSession, pageSize, sessionListener)
        if (!warmSession.initialized && jumpBackfillJob == null) {
            if (warmSession.hydratedFromDiskCache && !firstLoadDone) {
                syncFromWarmSession(isIncremental = false, restoringFromCache = true)
            } else if (!warmSession.hydratedFromDiskCache && conversationId.isNotBlank() && pendingJumpSeq <= 0) {
                ChatSessionStore.hydrateFromDiskCacheAsync(warmSession, HostTag(boundHostId, boundEpoch))
            }
            initialLoadError = ""
            updateChatStateOverlay()
            scheduleInitialHttpFallback(delayMs = if (warmSession.hydratedFromDiskCache) 300L else 2_500L)
        } else {
            syncFromWarmSession(isIncremental = true)
        }
        if (activeSessionKind == "main" && (returnedFromTerminal || warmSession.boundPid == 0L) && boundPid > 0L) {
            returnedFromTerminal = false
            syncTabConversationAfterTerminal()
        } else if (returnedFromTerminal) {
            returnedFromTerminal = false
        }
    }

    override fun onPause() {
        composerVoiceController?.onPauseOrStop()
        if (::inlineAudioPlayer.isInitialized) {
            inlineAudioPlayer.pauseIfPlaying()
        }
        if (awaitingOAuthReturn) {
            awaitingOAuthPaused = true
        }
        super.onPause()
    }

    override fun onResume() {
        super.onResume()
        ThemeHelper.applyScreenSecurity(this)
        refreshVoiceCallEnvironment()
        updateVoiceCallButtonVisibility(refreshGlobalBanner = true)
        if (::binding.isInitialized && ::warmSession.isInitialized) {
            updateActionButton()
        }
        if (::adapter.isInitialized && adapter.hasAnyBoundFileCards()) {
            scope.launch {
                val changed = runCatching { ApkInspector.refreshCachedStates(this@ChatActivity) }
                    .getOrDefault(false)
                if (changed && !isFinishing && !isDestroyed && ::adapter.isInitialized) {
                    adapter.refreshFileCards()
                }
            }
        }
        if (hasWindowFocus()) {
            consumePendingOAuthReturnIfFocused()
        }
    }

    private fun setupInlineVoiceCallDock() {
        if (!BuildConfig.IS_VOICE_BETA) return

        fun ovalBg(color: Int) = android.graphics.drawable.GradientDrawable().apply {
            shape = android.graphics.drawable.GradientDrawable.OVAL
            setColor(color)
        }
        binding.circleVoiceInlineHangup.background = ovalBg(ContextCompat.getColor(this, R.color.danger_fill))
        binding.circleVoiceInlineMic.background = ovalBg(0xFF334155.toInt())
        binding.ivVoiceInlineMic.setColorFilter(Color.WHITE)
        binding.circleVoiceInlineSpeaker.background = ovalBg(0xFF2563EB.toInt())
        binding.ivVoiceInlineSpeaker.setColorFilter(Color.WHITE)

        binding.btnVoiceInlineMic.setOnClickListener {
            io.qzz.ifly.agychat.voice.VoiceSessionService.sendCommand(
                this,
                io.qzz.ifly.agychat.voice.VoiceSessionService.ACTION_TOGGLE_PAUSE
            )
        }
        binding.btnVoiceInlineMic.setOnLongClickListener {
            io.qzz.ifly.agychat.voice.VoiceAudioRouteSheet.show(this)
            true
        }
        binding.btnVoiceInlineHangup.setOnClickListener {
            io.qzz.ifly.agychat.voice.VoiceSessionService.sendCommand(
                this,
                io.qzz.ifly.agychat.voice.VoiceSessionService.ACTION_STOP
            )
        }
        binding.btnVoiceInlineSpeaker.setOnClickListener {
            if (io.qzz.ifly.agychat.voice.VoiceAudioRouteSheet.hasAnyExternalHeadset(this)) {
                io.qzz.ifly.agychat.voice.VoiceAudioRouteSheet.show(this)
            } else {
                io.qzz.ifly.agychat.voice.VoiceSessionService.sendCommand(
                    this,
                    io.qzz.ifly.agychat.voice.VoiceSessionService.ACTION_TOGGLE_SPEAKER
                )
            }
        }
        binding.btnVoiceInlineSpeaker.setOnLongClickListener {
            io.qzz.ifly.agychat.voice.VoiceAudioRouteSheet.show(this)
            true
        }
        binding.btnVoiceInlineQuickAction.setOnClickListener {
            io.qzz.ifly.agychat.voice.VoiceSessionService.sendCommand(
                this,
                io.qzz.ifly.agychat.voice.VoiceSessionService.ACTION_SEND_NOW
            )
        }
        binding.btnReturnToInlineVoice.setOnClickListener {
            inlineVoiceComposerEditMode = false
            binding.barReturnToInlineVoice.visibility = View.GONE
            renderInlineVoiceCallState(io.qzz.ifly.agychat.voice.VoiceSessionService.state.value)
        }
        binding.btnVoiceDispatchToInput.setOnClickListener {
            val pending = io.qzz.ifly.agychat.voice.VoiceSessionService.state.value.pendingDispatch
            if (pending != null) {
                inlineVoiceComposerEditMode = true
                io.qzz.ifly.agychat.voice.VoiceSessionService.sendCommand(
                    this,
                    io.qzz.ifly.agychat.voice.VoiceSessionService.ACTION_SAVE_DISPATCH_TO_DRAFT
                ) {
                    putExtra(io.qzz.ifly.agychat.voice.VoiceSessionService.EXTRA_PROMPT_TEXT, pending.prompt)
                }
                binding.cardInlineVoiceCall.visibility = View.GONE
                binding.cardComposer.visibility = View.VISIBLE
                binding.barReturnToInlineVoice.visibility = View.VISIBLE
                binding.etMessage.requestFocus()
            }
        }
        binding.btnVoiceDispatchConfirm.setOnClickListener {
            io.qzz.ifly.agychat.voice.VoiceSessionService.sendCommand(
                this,
                io.qzz.ifly.agychat.voice.VoiceSessionService.ACTION_CONFIRM_DISPATCH
            ) {
                putExtra(io.qzz.ifly.agychat.voice.VoiceSessionService.EXTRA_ENQUEUE_IF_BUSY, true)
            }
        }
        binding.btnVoiceDispatchCancel.setOnClickListener {
            io.qzz.ifly.agychat.voice.VoiceSessionService.sendCommand(
                this,
                io.qzz.ifly.agychat.voice.VoiceSessionService.ACTION_CANCEL_DISPATCH
            )
        }

        lastHandledInlineSpeakerIgnoredSeq =
            io.qzz.ifly.agychat.voice.VoiceSessionService.state.value.speakerIgnoredEventSeq
        scope.launch {
            io.qzz.ifly.agychat.voice.VoiceSessionService.state.collect { st ->
                if (isFinishing || isDestroyed) return@collect
                renderInlineVoiceCallState(st)
            }
        }
    }

    private fun cancelInlineSpeakerIgnoredHint() {
        inlineSpeakerIgnoredResetRunnable?.let { r ->
            if (::binding.isInitialized) {
                binding.tvVoiceInlineStatus.removeCallbacks(r)
            }
        }
        inlineSpeakerIgnoredResetRunnable = null
        inlineSpeakerIgnoredUntilMs = 0L
    }

    private fun renderInlineVoiceCallState(st: io.qzz.ifly.agychat.voice.VoiceSessionService.UiState) {
        if (!isActivityStarted || isFinishing || isDestroyed) return

        // Consume mid-call hangup draft handoff BEFORE !activeForThisChat returns (P0-5 & Reminder #2).
        // VoiceSessionService already persisted & merged the draft via ChatSessionStore; here we only
        // refresh the foreground EditText without re-appending or re-triggering TextWatcher sync.
        if (st.handoffDraftSeq > lastConsumedVoiceDraftSeq && st.handoffDraftText.isNotEmpty()) {
            val hostMatches = st.handoffDraftHostId.isNotBlank() &&
                st.handoffDraftHostId == boundHostId &&
                st.handoffDraftHostEpoch == boundEpoch
            val sessionMatches = (st.handoffDraftConvId.isNotBlank() && st.handoffDraftConvId == conversationId) ||
                (st.handoffDraftPid > 0L && st.handoffDraftPid == boundPid)
            if (hostMatches && sessionMatches && activeSessionKind == "main") {
                lastConsumedVoiceDraftSeq = st.handoffDraftSeq
                val merged = st.handoffDraftText
                if (binding.etMessage.text?.toString() != merged) {
                    suppressDraftSave = true
                    binding.etMessage.setText(merged)
                    binding.etMessage.setSelection(merged.length)
                    suppressDraftSave = false
                }
                Toast.makeText(this, "已将未发出的语音草稿保存到输入框", Toast.LENGTH_SHORT).show()
            }
        }
        if (st.draftUndoAvailable && !lastVoiceUndoNotifiedForSession &&
            isVoiceCallTargetChat(st.boundHostId, st.focusWtPid, st.focusConvId)
        ) {
            lastVoiceUndoNotifiedForSession = true
            composerVoiceController?.onServerDraftUpdated(true)
        } else if (!st.draftUndoAvailable) {
            lastVoiceUndoNotifiedForSession = false
        }

        val activeForThisChat = st.running && isVoiceCallTargetChat(st.boundHostId, st.focusWtPid, st.focusConvId)
        if (!activeForThisChat) {
            cancelInlineSpeakerIgnoredHint()
            inlineVoiceComposerEditMode = false
            binding.barReturnToInlineVoice.visibility = View.GONE
            if (binding.cardInlineVoiceCall.visibility != View.GONE) {
                binding.cardInlineVoiceCall.visibility = View.GONE
                binding.cardComposer.visibility = View.VISIBLE
            }
            stopVoiceWaveAnimation(muted = false)
            return
        }

        if (inlineVoiceComposerEditMode) {
            if (binding.cardInlineVoiceCall.visibility != View.GONE) {
                binding.cardInlineVoiceCall.visibility = View.GONE
            }
            if (binding.cardComposer.visibility != View.VISIBLE) {
                binding.cardComposer.visibility = View.VISIBLE
            }
            binding.barReturnToInlineVoice.visibility = View.VISIBLE
            return
        }

        binding.barReturnToInlineVoice.visibility = View.GONE
        if (binding.cardComposer.visibility != View.GONE) {
            binding.cardComposer.visibility = View.GONE
            binding.cardInlineVoiceCall.visibility = View.VISIBLE
        }

        val name = st.assistantName.ifBlank { io.qzz.ifly.agychat.voice.VoiceModelPluginStore.getAssistantName(this) }
        val muted = st.micMuted || st.phase == io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.PAUSED
        val phaseLabel = when (st.phase) {
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.INITIALIZING -> "正在连接..."
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.LISTENING -> if (muted) "麦已静音（播报正常）" else "聆听中"
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.BUFFERING_SEND -> if (muted) "麦已静音" else "即将发送..."
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.THINKING -> if (muted) "思考中（麦已静音）" else "思考中..."
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.SPEAKING -> if (muted) "讲话中（麦已静音）" else "讲话中"
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.HANGING_UP -> "正在挂断..."
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.PAUSED -> "麦已静音（播报正常）"
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.ERROR -> "异常"
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.IDLE -> "已挂断"
        }
        val nowMs = System.currentTimeMillis()
        val inListening = st.phase == io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.LISTENING ||
            st.phase == io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.BUFFERING_SEND
        if (st.speakerIgnoredEventSeq > lastHandledInlineSpeakerIgnoredSeq) {
            lastHandledInlineSpeakerIgnoredSeq = st.speakerIgnoredEventSeq
            val ageMs = if (st.lastSpeakerIgnoredAtMs > 0L) nowMs - st.lastSpeakerIgnoredAtMs else 0L
            if (ageMs in 0L..3000L && inListening && !muted) {
                inlineSpeakerIgnoredUntilMs = nowMs + 2000L
                binding.voiceWaveView.flashNeutralOnce()
                inlineSpeakerIgnoredResetRunnable?.let { binding.tvVoiceInlineStatus.removeCallbacks(it) }
                val reset = Runnable {
                    inlineSpeakerIgnoredResetRunnable = null
                    inlineSpeakerIgnoredUntilMs = 0L
                    if (isActivityStarted && !isFinishing && !isDestroyed && ::binding.isInitialized) {
                        renderInlineVoiceCallState(io.qzz.ifly.agychat.voice.VoiceSessionService.state.value)
                    }
                }
                inlineSpeakerIgnoredResetRunnable = reset
                binding.tvVoiceInlineStatus.postDelayed(reset, 2050L)
            }
        }
        val showInlineSpeakerIgnored = !muted && inListening && nowMs < inlineSpeakerIgnoredUntilMs
        binding.tvVoiceInlineStatus.text = if (showInlineSpeakerIgnored) {
            "已忽略旁人声音"
        } else {
            "$name · $phaseLabel"
        }

        val latestEntry = st.entries.lastOrNull()
        binding.tvVoiceInlineCaption.text = when {
            st.livePartialText.isNotBlank() -> "你：${st.livePartialText}"
            latestEntry != null && latestEntry.role == "assistant" -> "$name：${latestEntry.text}"
            latestEntry != null && latestEntry.role == "user" -> "你：${latestEntry.text}"
            else -> st.statusHint
        }

        val quickText = when {
            st.phase == io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.SPEAKING ||
                st.phase == io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.THINKING ->
                if (muted) "停播" else "打断"
            st.livePartialText.isNotBlank() && !muted -> "发送"
            else -> ""
        }
        binding.btnVoiceInlineQuickAction.visibility = if (quickText.isNotEmpty()) View.VISIBLE else View.GONE
        if (quickText.isNotEmpty()) binding.btnVoiceInlineQuickAction.text = quickText

        fun ovalBg(color: Int) = android.graphics.drawable.GradientDrawable().apply {
            shape = android.graphics.drawable.GradientDrawable.OVAL
            setColor(color)
        }
        val micRouteKey = "$muted:${st.audioInputRoute.name}"
        if (lastInlineMicMuted != muted || lastInlineMicRouteKey != micRouteKey) {
            lastInlineMicMuted = muted
            lastInlineMicRouteKey = micRouteKey
            val (micBgColor, micIconColor) = when {
                muted -> 0xFFE2E8F0.toInt() to 0xFF0F172A.toInt()
                st.audioInputRoute == io.qzz.ifly.agychat.voice.VoiceSessionService.AudioInputRoute.BLUETOOTH ->
                    0xFF0369A1.toInt() to Color.WHITE
                st.audioInputRoute == io.qzz.ifly.agychat.voice.VoiceSessionService.AudioInputRoute.WIRED ->
                    0xFF0F766E.toInt() to Color.WHITE
                else -> 0xFF334155.toInt() to Color.WHITE
            }
            binding.circleVoiceInlineMic.background = ovalBg(micBgColor)
            binding.ivVoiceInlineMic.setImageResource(if (muted) R.drawable.ic_call_mic_off else R.drawable.ic_call_mic_on)
            binding.ivVoiceInlineMic.setColorFilter(micIconColor)
            binding.tvVoiceInlineMic.text = when {
                muted -> "麦已静音"
                st.audioInputRoute == io.qzz.ifly.agychat.voice.VoiceSessionService.AudioInputRoute.BLUETOOTH -> "蓝牙麦"
                st.audioInputRoute == io.qzz.ifly.agychat.voice.VoiceSessionService.AudioInputRoute.WIRED -> "耳机麦"
                else -> "麦克风"
            }
        }

        val routeCode = when (st.audioOutputRoute) {
            io.qzz.ifly.agychat.voice.VoiceSessionService.AudioOutputRoute.BLUETOOTH -> 2
            io.qzz.ifly.agychat.voice.VoiceSessionService.AudioOutputRoute.WIRED -> 3
            io.qzz.ifly.agychat.voice.VoiceSessionService.AudioOutputRoute.SPEAKER -> 1
            io.qzz.ifly.agychat.voice.VoiceSessionService.AudioOutputRoute.EARPIECE -> 0
        }
        if (lastInlineSpeakerRoute != routeCode) {
            lastInlineSpeakerRoute = routeCode
            when (routeCode) {
                2 -> {
                    binding.circleVoiceInlineSpeaker.background = ovalBg(0xFF0369A1.toInt())
                    binding.ivVoiceInlineSpeaker.setImageResource(R.drawable.ic_call_speaker_on)
                    binding.ivVoiceInlineSpeaker.setColorFilter(Color.WHITE)
                    binding.tvVoiceInlineSpeaker.text = "蓝牙耳机"
                }
                3 -> {
                    binding.circleVoiceInlineSpeaker.background = ovalBg(0xFF0F766E.toInt())
                    binding.ivVoiceInlineSpeaker.setImageResource(R.drawable.ic_call_speaker_on)
                    binding.ivVoiceInlineSpeaker.setColorFilter(Color.WHITE)
                    binding.tvVoiceInlineSpeaker.text = "有线耳机"
                }
                1 -> {
                    binding.circleVoiceInlineSpeaker.background = ovalBg(0xFFE2E8F0.toInt())
                    binding.ivVoiceInlineSpeaker.setImageResource(R.drawable.ic_call_speaker_on)
                    binding.ivVoiceInlineSpeaker.setColorFilter(0xFF0F172A.toInt())
                    binding.tvVoiceInlineSpeaker.text = "扬声器"
                }
                else -> {
                    binding.circleVoiceInlineSpeaker.background = ovalBg(0xFF334155.toInt())
                    binding.ivVoiceInlineSpeaker.setImageResource(R.drawable.ic_call_earpiece)
                    binding.ivVoiceInlineSpeaker.setColorFilter(Color.WHITE)
                    binding.tvVoiceInlineSpeaker.text = "听筒"
                }
            }
        }

        // Only show pending dispatch card right before dispatching a proposal to this session
        val d = st.pendingDispatch
        if (d != null) {
            binding.cardVoicePendingDispatch.visibility = View.VISIBLE
            val busyTag = if (d.targetState == "running" || d.targetState == "needs_review") "（忙碌将排队）" else ""
            binding.tvVoiceDispatchTitle.text = "即将发给当前会话$busyTag"
            binding.tvVoiceDispatchBody.text = d.summary.ifBlank { d.prompt.take(120) }
            binding.tvVoiceDispatchHint.text = if (st.revokeCountdownMs > 0L) {
                "${(st.revokeCountdownMs + 999) / 1000} 秒后自动发给电脑，说「取消」撤回"
            } else {
                "说「发吧 / 发送」立即派发，说「取消」中止"
            }
        } else {
            binding.cardVoicePendingDispatch.visibility = View.GONE
        }

        // Drive the centered waveform across 4 well-defined states:
        // 1. LISTENING / BUFFERING_SEND (with mic perm): live mic amplitude.
        // 2. SPEAKING (and HANGING_UP while farewell audio plays): same lively wave driven by real TTS output amplitude.
        // 3. THINKING: calm, low-amplitude slow breathing pulse.
        // 4. All other / silent / muted states: completely still flat baseline with no active loop.
        val hasMicPerm = ContextCompat.checkSelfPermission(
            this,
            Manifest.permission.RECORD_AUDIO
        ) == PackageManager.PERMISSION_GRANTED
        val initialWaveMode = resolveVoiceWaveMode(st.phase, hasMicPerm, muted)

        if (initialWaveMode != null) {
            binding.voiceWaveView.visibility = View.VISIBLE
            val initialLevel = when (initialWaveMode) {
                io.qzz.ifly.agychat.voice.VoiceLevelWaveView.Mode.LISTENING ->
                    io.qzz.ifly.agychat.voice.VoiceSessionService.peekLiveMicLevel()
                io.qzz.ifly.agychat.voice.VoiceLevelWaveView.Mode.SPEAKING ->
                    io.qzz.ifly.agychat.voice.VoiceSessionService.peekLivePlaybackLevel()
                else -> 0f
            }
            binding.voiceWaveView.updateAudio(initialLevel, initialWaveMode)
            if (voiceWaveAnimJob == null || voiceWaveAnimJob?.isActive != true) {
                var launchedJob: Job? = null
                launchedJob = scope.launch {
                    try {
                        while (isActive && isActivityStarted && !isFinishing && !isDestroyed) {
                            val cur = io.qzz.ifly.agychat.voice.VoiceSessionService.state.value
                            val curActive = cur.running && isVoiceCallTargetChat(cur.boundHostId, cur.focusWtPid, cur.focusConvId)
                            if (!curActive) break
                            val curPerm = ContextCompat.checkSelfPermission(
                                this@ChatActivity,
                                Manifest.permission.RECORD_AUDIO
                            ) == PackageManager.PERMISSION_GRANTED
                            val curMuted = cur.micMuted || cur.phase == io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.PAUSED
                            val curMode = resolveVoiceWaveMode(cur.phase, curPerm, curMuted) ?: break
                            val curLevel = when (curMode) {
                                io.qzz.ifly.agychat.voice.VoiceLevelWaveView.Mode.LISTENING ->
                                    io.qzz.ifly.agychat.voice.VoiceSessionService.peekLiveMicLevel()
                                io.qzz.ifly.agychat.voice.VoiceLevelWaveView.Mode.SPEAKING ->
                                    io.qzz.ifly.agychat.voice.VoiceSessionService.peekLivePlaybackLevel()
                                else -> 0f
                            }
                            binding.voiceWaveView.updateAudio(curLevel, curMode)
                            delay(33L)
                        }
                    } finally {
                        if (voiceWaveAnimJob === launchedJob) {
                            voiceWaveAnimJob = null
                            if (!isDestroyed && ::binding.isInitialized) {
                                val cur = io.qzz.ifly.agychat.voice.VoiceSessionService.state.value
                                val curMuted = cur.micMuted ||
                                    cur.phase == io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.PAUSED ||
                                    cur.phase == io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.ERROR ||
                                    cur.phase == io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.IDLE
                                binding.voiceWaveView.resetToIdle(muted = curMuted)
                            }
                        }
                    }
                }
                voiceWaveAnimJob = launchedJob
            }
        } else {
            val isMutedOrError = !hasMicPerm ||
                muted ||
                st.phase == io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.ERROR ||
                st.phase == io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.IDLE
            stopVoiceWaveAnimation(muted = isMutedOrError)
        }
    }

    private fun resolveVoiceWaveMode(
        phase: io.qzz.ifly.agychat.voice.VoiceSessionService.Phase,
        hasMicPerm: Boolean,
        micMuted: Boolean
    ): io.qzz.ifly.agychat.voice.VoiceLevelWaveView.Mode? {
        return when (phase) {
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.LISTENING,
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.BUFFERING_SEND ->
                if (hasMicPerm && !micMuted) io.qzz.ifly.agychat.voice.VoiceLevelWaveView.Mode.LISTENING else null
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.SPEAKING,
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.HANGING_UP ->
                io.qzz.ifly.agychat.voice.VoiceLevelWaveView.Mode.SPEAKING
            io.qzz.ifly.agychat.voice.VoiceSessionService.Phase.THINKING ->
                io.qzz.ifly.agychat.voice.VoiceLevelWaveView.Mode.THINKING
            else -> null
        }
    }

    private fun stopVoiceWaveAnimation(muted: Boolean) {
        val prev = voiceWaveAnimJob
        voiceWaveAnimJob = null
        prev?.cancel()
        if (::binding.isInitialized) {
            binding.voiceWaveView.resetToIdle(muted = muted)
        }
    }

    private var cachedHasVoicePack: Boolean = false
    private var cachedVoiceAssistantName: String = "语音助手"

    private fun refreshVoiceCallEnvironment() {
        if (!BuildConfig.IS_VOICE_BETA) {
            cachedHasVoicePack = false
            return
        }
        cachedHasVoicePack = io.qzz.ifly.agychat.voice.VoiceModelPluginStore.hasAnyInstalledPack(this)
        cachedVoiceAssistantName = io.qzz.ifly.agychat.voice.VoiceModelPluginStore.getAssistantName(this)
    }

    private fun updateVoiceCallButtonVisibility(refreshGlobalBanner: Boolean = false) {
        if (composerVoiceController?.isDictating() == true) {
            if (refreshGlobalBanner && BuildConfig.IS_VOICE_BETA) {
                io.qzz.ifly.agychat.voice.GlobalVoiceCallBanner.refreshFor(this)
            }
            return
        }
        val draft = if (::binding.isInitialized) binding.etMessage.text?.toString().orEmpty() else ""
        val visible = pendingImageUris.isEmpty() &&
            io.qzz.ifly.agychat.voice.VoiceWave2Logic.shouldShowVoiceCallButtonInComposer(
                isVoiceBeta = BuildConfig.IS_VOICE_BETA,
                isMainSession = activeSessionKind == "main",
                boundPid = boundPid,
                hasInstalledPack = cachedHasVoicePack,
                draftText = draft
            )
        val nextVis = if (visible) View.VISIBLE else View.GONE
        val changed = binding.btnVoiceCall.visibility != nextVis
        binding.btnVoiceCall.visibility = nextVis
        if (visible) {
            val expectedDesc = "呼叫 $cachedVoiceAssistantName"
            if (binding.btnVoiceCall.contentDescription != expectedDesc) {
                binding.btnVoiceCall.contentDescription = expectedDesc
            }
        }
        if (changed) {
            composerVoiceController?.onToolbarLayoutMayHaveChanged()
        }
        if (refreshGlobalBanner && BuildConfig.IS_VOICE_BETA) {
            io.qzz.ifly.agychat.voice.GlobalVoiceCallBanner.refreshFor(this)
        }
    }

    private fun openDirectVoiceCall() {
        if (!BuildConfig.IS_VOICE_BETA ||
            boundPid <= 0L ||
            !io.qzz.ifly.agychat.voice.VoiceModelPluginStore.hasAnyInstalledPack(this)
        ) {
            return
        }
        hideKeyboard()
        val needed = ArrayList<String>()
        if (ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) != PackageManager.PERMISSION_GRANTED) {
            needed.add(Manifest.permission.RECORD_AUDIO)
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.BLUETOOTH_CONNECT) != PackageManager.PERMISSION_GRANTED
        ) {
            needed.add(Manifest.permission.BLUETOOTH_CONNECT)
        }
        if (needed.isEmpty()) {
            startInlineVoiceCallForCurrentSession()
        } else {
            voicePermissionLauncher.launch(needed.toTypedArray())
        }
    }

    private fun startInlineVoiceCallForCurrentSession() {
        // Mutual exclusion (AND-P1-1): stop any active offline press-and-hold dictation and release
        // cached warm dictation recognizer before starting VoiceSessionService.
        composerVoiceController?.onPauseOrStop(releaseWarmEngine = true)
        // Flush any unsent main-session input draft to PC server immediately so the voice assistant can read it.
        if (activeSessionKind == "main") {
            ChatSessionStore.saveDraft(warmSession, binding.etMessage.text?.toString().orEmpty(), immediateSync = true)
        }
        val title = binding.tvChatTitle.text?.toString().orEmpty()
        val hostId = boundHostId.ifBlank { AgyChatApp.instance.getActiveHostId() }
        val epoch = if (boundHostId.isNotBlank()) boundEpoch else AgyChatApp.instance.currentHostEpoch()
        io.qzz.ifly.agychat.voice.VoiceSessionService.sendCommand(
            this,
            io.qzz.ifly.agychat.voice.VoiceSessionService.ACTION_START
        ) {
            putExtra(io.qzz.ifly.agychat.voice.VoiceSessionService.EXTRA_HOST_ID, hostId)
            putExtra(io.qzz.ifly.agychat.voice.VoiceSessionService.EXTRA_HOST_EPOCH, epoch)
            putExtra(io.qzz.ifly.agychat.voice.VoiceSessionService.EXTRA_FOCUS_CONV_ID, conversationId)
            putExtra(io.qzz.ifly.agychat.voice.VoiceSessionService.EXTRA_FOCUS_WT_PID, boundPid)
            putExtra(io.qzz.ifly.agychat.voice.VoiceSessionService.EXTRA_FOCUS_TITLE, title)
        }
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (hasFocus) {
            consumePendingOAuthReturnIfFocused()
        }
    }

    private fun consumePendingOAuthReturnIfFocused() {
        if (!awaitingOAuthReturn || !awaitingOAuthPaused) return
        awaitingOAuthReturn = false
        awaitingOAuthPaused = false
        val targetPromptId = awaitingOAuthPromptId
        awaitingOAuthPromptId = ""
        val prompt = currentAuthPrompt
        if (prompt != null &&
            prompt.kind == "oauth_handoff" &&
            prompt.promptId == targetPromptId &&
            !authSheetOpen &&
            activeSessionKind == "main"
        ) {
            binding.rootChat.post {
                if (isFinishing || isDestroyed || authSheetOpen) return@post
                val latest = currentAuthPrompt ?: return@post
                if (latest.promptId != targetPromptId) return@post
                val matched = AuthPromptSheetHelper.extractMatchingOAuthCallbackFromClipboard(this, latest)
                if (!matched.isNullOrBlank()) {
                    Toast.makeText(this, "已识别到 OAuth 回调链接，请确认转发", Toast.LENGTH_SHORT).show()
                    openAuthPromptSheet(latest, prefillCallbackUrl = matched)
                }
            }
        }
    }

    private fun syncTabConversationAfterTerminal() {
        val pid = boundPid
        if (pid <= 0L) return
        val expectedSession = warmSession
        val expectedConvId = conversationId
        val reqTag = HostTag(boundHostId, boundEpoch)
        scope.launch {
            try {
                val payload = withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.fetchConversations(hostTag = reqTag)
                }
                if (isFinishing || isDestroyed || !isActivityStarted ||
                    AgyChatApp.instance.currentHostEpoch() != boundEpoch ||
                    warmSession !== expectedSession || conversationId != expectedConvId
                ) {
                    return@launch
                }
                ChatSessionStore.putCachedConversations(boundHostId, payload)
                updateTeamBadgeUi()
                val tab = payload.tabs.firstOrNull { it.wtPid == pid } ?: return@launch
                val newConvId = tab.conversationId.trim()
                val tabCleared = tab.bindSource == "clear" && newConvId.isBlank()
                if (newConvId.isNotBlank() && newConvId != conversationId) {
                    switchToConversation(newConvId, tab.title)
                } else if (tabCleared &&
                    warmSession.optimisticPrompts.isEmpty() &&
                    (conversationId.isNotBlank() || warmSession.items.isNotEmpty())
                ) {
                    switchToConversation("", "新对话", forceResetBlank = true)
                }
            } catch (_: Throwable) {
            }
        }
    }

    private fun switchToConversation(
        newConvId: String,
        newTitle: String,
        initialSnapshot: ChatSnapshot? = null,
        forceResetBlank: Boolean = false
    ) {
        if (isFinishing || isDestroyed || !isActivityStarted) {
            return
        }
        if (!forceResetBlank && newConvId == conversationId) {
            return
        }
        if (::selectionController.isInitialized) {
            selectionController.clearAll()
        }
        if (binding.barChatSearch.visibility == View.VISIBLE) {
            closeChatSearch()
        }
        dismissActiveAuthSheet()
        runCatching { activeRoleSheet?.dismiss() }
        activeRoleSheet = null
        runCatching { activeAliasSheet?.dismiss() }
        activeAliasSheet = null
        runCatching { activeBtwSheet?.dismiss() }
        activeBtwSheet = null
        runCatching { activeSessionFilesSheet?.dismiss() }
        activeSessionFilesSheet = null
        returnToLatestJob?.cancel()
        returnToLatestJob = null
        openRoundtableJob?.cancel()
        openRoundtableJob = null
        openingRoundtableId = ""
        bumpHistoryWindowGenAndCancelLoadOlder()
        resetFedTransientState()
        inlineVoiceComposerEditMode = false
        binding.barReturnToInlineVoice.visibility = View.GONE
        runningSendMode = io.qzz.ifly.agychat.voice.VoiceWave2Logic.RunningSendMode.QUEUE
        composerVoiceController?.onSessionSwitched()
        if (forceResetBlank || newConvId.isBlank()) {
            BtwSheetHelper.clearPidCache(boundHostId, boundPid)
        }
        if (warmSession.handedOffTo == null) {
            ChatSessionStore.saveDraft(warmSession, binding.etMessage.text.toString(), immediateSync = true)
            if (!isSending) {
                persistPendingImagesToWarmSession()
            }
        }
        cancelInitialHttpFallback()
        initialLoadJob?.cancel()
        initialLoadJob = null
        ChatSessionStore.releaseTabBinding(warmSession, sessionListener)

        conversationId = newConvId
        rootConversationId = newConvId
        if (initialSnapshot != null && initialSnapshot.boundPid > 0L) {
            boundPid = initialSnapshot.boundPid
        }
        rootBoundPid = boundPid
        activeSessionKind = "main"
        activeSideTitle = ""
        SessionNotifier.setActiveChat(boundHostId, conversationId, boundPid)
        val displayTitle = UiFormatHelper.cleanDisplayTitle(newTitle).ifBlank {
            if (newConvId.isBlank()) "新对话" else newConvId.substringAfter(':').take(8)
        }
        rootTitle = displayTitle
        binding.tvChatTitle.text = displayTitle

        val nextSession = if (newConvId.isBlank()) {
            ChatSessionStore.resetFreshPidSession(boundPid, displayTitle, hostId = boundHostId)
        } else {
            ChatSessionStore.getOrCreate(conversationId, boundPid, displayTitle, hostId = boundHostId)
        }
        warmSession = nextSession
        suppressDraftSave = true
        binding.etMessage.setText(nextSession.draftText)
        binding.etMessage.setSelection(nextSession.draftText.length)
        suppressDraftSave = false

        firstLoadDone = false
        initialLoadError = ""
        initialLoadJob?.cancel()
        initialLoadJob = null
        userScrolledUp = false
        isLoadingMore = false
        cancelPendingJump()
        runState = nextSession.runState
        mainRunState = ChatStateDecoupler.resolveMainRunState(nextSession.mainRunState, nextSession.runState)
        stateReason = nextSession.stateReason
        stateSeq = nextSession.stateSeq
        val nextNormReview = AgyJsonParser.normalizeReviewMeta(runState, nextSession.reviewKind, nextSession.reviewTargetSeq)
        reviewKind = nextNormReview.reviewKind
        reviewTargetSeq = nextNormReview.reviewTargetSeq
        pendingFocusReview = false
        reviewEntrySnapshotSeq = nextSession.authoritativeSnapshotSeq
        reviewEntryWsAlreadyLive = false
        autoFocusedReviewKey = ""
        binding.llReviewBanner.visibility = View.GONE
        hasMoreHistory = nextSession.hasMore
        floatingNavDock?.updateRealUserMessagePositions(emptyList())
        refreshFloatingNavDock()
        lastQueueRenderKey = ""
        slashDismissedText = ""
        lastSlashRenderKey = ""
        restorePendingImagesFromWarmSession()
        activeQuestionKey = ""
        currentPendingQuestion = null
        questionStates.clear()
        updatePendingQuestionUi(null)
        dismissActiveAuthSheet()
        dismissedAuthPromptId = ""
        awaitingOAuthReturn = false
        awaitingOAuthPaused = false
        awaitingOAuthPromptId = ""
        updatePendingAuthPromptUi(null)
        ensureSlashCatalogLoaded(forceRefresh = false)
        updateSlashSuggestions()
        adapter.rebindSessionSets(
            nextSession.expandedToolIds,
            nextSession.expandedThinkingIds,
            nextSession.expandedRoundtableMsgIds
        )
        adapter.replaceAll(emptyList(), emptyList(), hasMore = false, typing = false)

        ChatSessionStore.attach(nextSession, pageSize, sessionListener)
        if (initialSnapshot != null) {
            ChatSessionStore.applySnapshot(nextSession, initialSnapshot)
        } else if (nextSession.initialized) {
            syncFromWarmSession(isIncremental = false, restoringFromCache = true)
        } else if (nextSession.hydratedFromDiskCache) {
            syncFromWarmSession(isIncremental = false, restoringFromCache = true)
            scheduleInitialHttpFallback(delayMs = 300L)
        } else {
            if (nextSession.conversationId.isNotBlank()) {
                ChatSessionStore.hydrateFromDiskCacheAsync(nextSession, HostTag(boundHostId, boundEpoch))
            }
            updateHistoryWindowBanner()
            syncChatChipsBarVisibility()
            updateModeBars()
            renderQueuePanel()
            updateChatStateOverlay()
            scheduleInitialHttpFallback()
        }
        updateTeamBadgeUi()
        if (newConvId.isNotBlank() && boundPid > 0L) {
            ensureMentionTabsFresh(force = true)
        }
        val toastText = if (newConvId.isBlank()) "已切换为全新对话" else "已同步终端切换的新会话"
        Toast.makeText(this, toastText, Toast.LENGTH_SHORT).show()
    }

    private fun setupComposerVoiceController() {
        composerVoiceController?.dispose()
        composerVoiceController = io.qzz.ifly.agychat.voice.ComposerVoiceController(
            activity = this,
            scope = scope,
            cardComposer = binding.cardComposer,
            etMessage = binding.etMessage,
            llComposerToolbar = binding.llComposerToolbar,
            tvEmptyVoiceHoldZone = binding.tvEmptyVoiceHoldZone,
            tvDictationGestureHint = binding.tvDictationGestureHint,
            hsvComposerTools = binding.hsvComposerTools,
            llComposerTools = binding.llComposerTools,
            btnVoiceDictate = binding.btnVoiceDictate,
            btnPolishDraft = binding.btnPolishDraft,
            barDictation = binding.barVoiceDictation,
            barPolishPreview = binding.barVoicePolishPreview,
            barDraftUndo = binding.barDraftUndo,
            requestMicPermission = {
                dictationMicPermLauncher.launch(Manifest.permission.RECORD_AUDIO)
            },
            onOpenVoiceModelDownload = {
                if (BuildConfig.IS_VOICE_BETA) {
                    startActivity(Intent(this, io.qzz.ifly.agychat.voice.VoicePluginSettingsActivity::class.java))
                }
            },
            hostTagProvider = { HostTag(boundHostId, boundEpoch) },
            focusWtPidProvider = { boundPid },
            conversationIdProvider = { conversationId.ifBlank { rootConversationId } },
            hasPendingImagesProvider = { pendingImageUris.isNotEmpty() },
            hasPendingQuoteProvider = { warmSession.pendingQuote != null },
            isBusyImportingOrSendingProvider = { isSending || inFlightPastedImages > 0 },
            onDictationActiveChanged = { active ->
                if (!active && activeSessionKind == "main" && ::warmSession.isInitialized) {
                    ChatSessionStore.saveDraft(warmSession, binding.etMessage.text?.toString().orEmpty())
                }
                updateActionButton()
            },
            onReplaceDraftText = { newText ->
                val dictating = composerVoiceController?.isDictating() == true
                suppressDraftSave = true
                binding.etMessage.setText(newText)
                binding.etMessage.setSelection(newText.length)
                suppressDraftSave = false
                if (!dictating) {
                    if (activeSessionKind == "main") {
                        ChatSessionStore.saveDraft(warmSession, newText)
                    }
                    updateActionButton()
                }
            }
        )
        composerVoiceController?.refreshCapabilities(force = true)
    }

    override fun onTrimMemory(level: Int) {
        super.onTrimMemory(level)
        if (level >= TRIM_MEMORY_RUNNING_LOW || level >= TRIM_MEMORY_UI_HIDDEN) {
            io.qzz.ifly.agychat.voice.ComposerDictationEngine.releaseCachedEngine()
        }
    }

    override fun onStop() {
        isActivityStarted = false
        composerVoiceController?.onPauseOrStop(releaseWarmEngine = true)
        cancelInlineSpeakerIgnoredHint()
        stopVoiceWaveAnimation(muted = false)
        DownloadTaskStore.removeListener(downloadStoreListener)
        downloadCardRefreshPending = false
        if (::binding.isInitialized) {
            binding.rootChat.removeCallbacks(downloadCardRefreshRunnable)
        }
        teamRefreshJob?.cancel()
        teamRefreshJob = null
        fedHostsFetchJob?.cancel()
        fedHostsFetchJob = null
        cancelFedStage2Fetch()
        headerBadgeTickerJob?.cancel()
        headerBadgeTickerJob = null
        cancelInitialHttpFallback()
        initialLoadJob?.cancel()
        initialLoadJob = null
        stopMonitorPulse()
        SessionNotifier.clearActiveChat(boundHostId, conversationId, boundPid)
        if (::warmSession.isInitialized && ::binding.isInitialized) {
            // Persist draft unconditionally on exit (main session only).
            if (activeSessionKind == "main") {
                ChatSessionStore.saveDraft(warmSession, binding.etMessage.text.toString(), immediateSync = true)
                if (!isSending) {
                    persistPendingImagesToWarmSession()
                }
            }
            val lm = binding.rvMessages.layoutManager as? LinearLayoutManager
            if (lm != null && firstLoadDone) {
                val firstPos = lm.findFirstVisibleItemPosition()
                warmSession.savedFirstPos = firstPos
                warmSession.savedTopOffset = lm.findViewByPosition(firstPos)?.top ?: 0
                warmSession.savedAtBottom = !userScrolledUp
            }
            ChatSessionStore.detach(warmSession, sessionListener)
        }
        pendingOpenMentionSheet = false
        activeMentionSheetUpdater = null
        super.onStop()
    }

    override fun onDestroy() {
        composerVoiceController?.dispose()
        composerVoiceController = null
        cancelInlineSpeakerIgnoredHint()
        stopVoiceWaveAnimation(muted = false)
        io.qzz.ifly.agychat.voice.VoiceAudioRouteSheet.dismissIfShowing()
        if (::inlineAudioPlayer.isInitialized) {
            inlineAudioPlayer.release()
        }
        if (::selectionController.isInitialized) {
            selectionController.clearAll()
        }
        stopMonitorPulse()
        dismissActiveAuthSheet()
        runCatching { activeCustomResumeSheet?.dismiss() }
        activeCustomResumeSheet = null
        runCatching { activeRoleSheet?.dismiss() }
        activeRoleSheet = null
        runCatching { activeAliasSheet?.dismiss() }
        activeAliasSheet = null
        runCatching { activeBtwSheet?.dismiss() }
        activeBtwSheet = null
        runCatching { activeSessionFilesSheet?.dismiss() }
        activeSessionFilesSheet = null
        returnToLatestJob?.cancel()
        returnToLatestJob = null
        openRoundtableJob?.cancel()
        openRoundtableJob = null
        openingRoundtableId = ""
        bumpHistoryWindowGenAndCancelLoadOlder()
        floatingNavDock?.destroy()
        floatingNavDock = null
        pendingOpenMentionSheet = false
        activeMentionSheetUpdater = null
        slashCatalogJob?.cancel()
        mentionTabsFetchJob?.cancel()
        teamRefreshJob?.cancel()
        resetFedTransientState()
        cancelInitialHttpFallback()
        initialLoadJob?.cancel()
        initialLoadJob = null
        AgyChatApp.instance.removeHostSwitchListener(hostSwitchListener)
        if (::warmSession.isInitialized) {
            ChatSessionStore.detach(warmSession, sessionListener)
        }
        globalLayoutListener?.let {
            window.decorView.viewTreeObserver.removeOnGlobalLayoutListener(it)
        }
        super.onDestroy()
        scope.cancel()
    }

    private fun handleMarkdownLink(ctx: Context, link: String) {
        val trimmed = link.trim()
        if (trimmed.startsWith("file://", ignoreCase = true) ||
            Regex("^[A-Za-z]:[/\\\\].+").matches(trimmed) ||
            (trimmed.startsWith("/") && !trimmed.startsWith("//"))
        ) {
            confirmAndDownloadFile(trimmed)
            return
        }
        val parsed = runCatching { Uri.parse(trimmed) }.getOrNull()
        val scheme = parsed?.scheme?.lowercase().orEmpty()
        if (scheme != "http" && scheme != "https" && scheme != "mailto") {
            Toast.makeText(ctx, "已拦截不支持的链接协议: $scheme", Toast.LENGTH_SHORT).show()
            return
        }
        try {
            ctx.startActivity(Intent(Intent.ACTION_VIEW, parsed))
        } catch (t: Throwable) {
            Toast.makeText(ctx, "无法打开链接: ${t.message}", Toast.LENGTH_SHORT).show()
        }
    }

    private fun openInAppPreviewRemote(
        remotePath: String,
        fileName: String,
        galleryRemotePaths: List<String> = emptyList(),
        knownMtimeMs: Long = -1L,
        knownSizeBytes: Long = -1L
    ) {
        previewFileLauncher.launch(Intent(this, FilePreviewActivity::class.java).apply {
            putExtra(FilePreviewActivity.EXTRA_HOST_ID, boundHostId)
            putExtra(FilePreviewActivity.EXTRA_REMOTE_PATH, remotePath)
            putExtra(FilePreviewActivity.EXTRA_FILE_NAME, fileName)
            putExtra(FilePreviewActivity.EXTRA_ALLOW_QUOTE, true)
            if (knownMtimeMs > 0L) {
                putExtra(FilePreviewActivity.EXTRA_KNOWN_MTIME_MS, knownMtimeMs)
            }
            if (knownSizeBytes > 0L) {
                putExtra(FilePreviewActivity.EXTRA_KNOWN_SIZE_BYTES, knownSizeBytes)
            }
            val scoped = galleryRemotePaths.map { it.trim() }.filter { it.isNotEmpty() }.distinct()
            if (scoped.size > 1) {
                putStringArrayListExtra(FilePreviewActivity.EXTRA_GALLERY_REMOTE_PATHS, ArrayList(scoped))
                val idx = scoped.indexOf(remotePath.trim()).coerceAtLeast(0)
                putExtra(FilePreviewActivity.EXTRA_GALLERY_INDEX, idx)
            }
        })
    }

    private fun openInAppPreviewLocal(
        uri: Uri,
        fileName: String,
        forceImage: Boolean = false,
        galleryUris: List<Uri> = emptyList()
    ) {
        previewFileLauncher.launch(Intent(this, FilePreviewActivity::class.java).apply {
            putExtra(FilePreviewActivity.EXTRA_LOCAL_URI, uri.toString())
            if (fileName.isNotBlank()) {
                putExtra(FilePreviewActivity.EXTRA_FILE_NAME, fileName)
            }
            putExtra(FilePreviewActivity.EXTRA_FORCE_IMAGE, forceImage)
            val scoped = galleryUris.distinct()
            if (scoped.size > 1) {
                putStringArrayListExtra(
                    FilePreviewActivity.EXTRA_GALLERY_LOCAL_URIS,
                    ArrayList(scoped.map { it.toString() })
                )
                putExtra(FilePreviewActivity.EXTRA_GALLERY_INDEX, scoped.indexOf(uri).coerceAtLeast(0))
                val clip = ClipData.newUri(contentResolver, fileName.ifBlank { "image" }, scoped[0]).apply {
                    for (i in 1 until scoped.size) {
                        addItem(ClipData.Item(scoped[i]))
                    }
                }
                clipData = clip
            } else {
                clipData = ClipData.newUri(contentResolver, fileName.ifBlank { "image" }, uri)
            }
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        })
    }

    private fun updateVisibleInlineAudioCards(st: ChatInlineAudioPlayer.PlaybackState) {
        if (!::binding.isInitialized) return
        val rv = binding.rvMessages
        for (i in 0 until rv.childCount) {
            val child = rv.getChildAt(i)
            val container = child.findViewById<LinearLayout>(R.id.llFileCards) ?: continue
            for (j in 0 until container.childCount) {
                val card = container.getChildAt(j)
                val refs = card.tag as? ChatMessageAdapter.InlineAudioCardRefs ?: continue
                ChatMessageAdapter.applyInlineAudioCardState(refs, st, this)
            }
        }
    }

    private fun showAudioDownloadSheet(remotePath: String, fileName: String) {
        val displayPath = formatDisplayPath(remotePath)
        val app = AgyChatApp.instance
        val effectiveHostId = boundHostId.ifBlank { app.getActiveHostId() }
        val cachedSize = app.api.getCachedFileSize(effectiveHostId, remotePath)?.takeIf { it > 0L } ?: -1L
        val existingTask = DownloadTaskStore.findLatestHostFileTask(this, effectiveHostId, remotePath)
        if (existingTask != null && existingTask.status == DownloadTask.STATUS_COMPLETED) {
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "音频已保存",
                subtitle = fileName,
                message = "该音频已保存在手机 Download/iFlyTerm/ 目录，点击卡片可直接原地播放，也可调外部应用打开或重新下载。",
                positiveText = "外部应用打开",
                neutralText = "重新下载",
                onPositive = {
                    if (DownloadTaskStore.openDownloadedHostTask(this, existingTask) != DownloadTaskStore.OpenTaskResult.OPENED) {
                        Toast.makeText(this, "无法外部打开该音频", Toast.LENGTH_SHORT).show()
                    }
                },
                onNeutral = { startDownloadFile(remotePath, fileName, cachedSize) }
            )
            return
        }
        val sizeLine = if (cachedSize > 0L) "文件大小：${DownloadTaskStore.formatBytes(cachedSize)}\n" else ""
        ThemeHelper.showConfirmSheet(
            context = this,
            title = "保存音频到本地",
            subtitle = if (cachedSize > 0L) "$fileName · ${DownloadTaskStore.formatBytes(cachedSize)}" else fileName,
            message = "${sizeLine}电脑路径：$displayPath\n\n将保存到手机 Download/iFlyTerm/ 目录。",
            positiveText = "保存下载",
            neutralText = "复制路径",
            onPositive = { startDownloadFile(remotePath, fileName, cachedSize) },
            onNeutral = {
                val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                cm.setPrimaryClip(ClipData.newPlainText("path", displayPath))
                Toast.makeText(this, "已复制路径", Toast.LENGTH_SHORT).show()
            }
        )
    }

    private fun confirmAndDownloadFile(
        remotePath: String,
        messageCreatedAtMs: Long? = null,
        knownMtimeMs: Long = -1L,
        knownSizeBytes: Long = -1L
    ) {
        val displayPath = formatDisplayPath(remotePath)
        val fileName = displayPath.substringAfterLast('\\').substringAfterLast('/').ifBlank { displayPath }
        val app = AgyChatApp.instance
        val effectiveHostId = boundHostId.ifBlank { app.getActiveHostId() }

        // Audio files play directly inline in the chat view without opening a separate screen.
        if (CodeHighlighter.isAudio(fileName)) {
            inlineAudioPlayer.toggle(remotePath, fileName)
            return
        }

        val existingTask = DownloadTaskStore.findLatestHostFileTask(this, effectiveHostId, remotePath)
        val minFresh = messageCreatedAtMs ?: 0L
        val cachedMeta = app.api.getCachedFileMeta(effectiveHostId, remotePath, minFreshAtMs = minFresh)
        val completedStale = existingTask != null &&
            existingTask.status == DownloadTask.STATUS_COMPLETED &&
            DownloadTaskStore.isCompletedTaskStale(existingTask, cachedMeta, messageCreatedAtMs)

        val canPreview = CodeHighlighter.isInAppPreviewable(fileName)
        if (canPreview) {
            // Only reuse local cached URI when remote freshness is verified and matches;
            // otherwise stream the latest remote file in FilePreviewActivity.
            val localUri = if (cachedMeta != null && !completedStale) {
                existingTask
                    ?.takeIf { it.status == DownloadTask.STATUS_COMPLETED }
                    ?.let { DownloadTaskStore.resolveOpenUri(this, it) }
            } else null
            if (localUri != null) {
                startActivity(Intent(this, FilePreviewActivity::class.java).apply {
                    putExtra(FilePreviewActivity.EXTRA_HOST_ID, effectiveHostId)
                    putExtra(FilePreviewActivity.EXTRA_REMOTE_PATH, remotePath)
                    putExtra(FilePreviewActivity.EXTRA_LOCAL_URI, localUri.toString())
                    putExtra(FilePreviewActivity.EXTRA_FILE_NAME, fileName)
                    putExtra(FilePreviewActivity.EXTRA_ALLOW_QUOTE, true)
                    if (knownMtimeMs > 0L) {
                        putExtra(FilePreviewActivity.EXTRA_KNOWN_MTIME_MS, knownMtimeMs)
                    }
                    if (knownSizeBytes > 0L) {
                        putExtra(FilePreviewActivity.EXTRA_KNOWN_SIZE_BYTES, knownSizeBytes)
                    }
                })
                return
            }
            openInAppPreviewRemote(
                remotePath = remotePath,
                fileName = fileName,
                knownMtimeMs = knownMtimeMs,
                knownSizeBytes = knownSizeBytes
            )
            return
        }

        val cachedSize = cachedMeta?.bytes?.takeIf { it > 0L } ?: -1L

        if (existingTask != null && existingTask.status == DownloadTask.STATUS_DOWNLOADING) {
            val pct = if (existingTask.totalBytes > 0L) {
                ((existingTask.downloadedBytes * 100L) / existingTask.totalBytes).toInt().coerceIn(0, 100)
            } else -1
            val progText = if (pct >= 0) "$pct%" else DownloadTaskStore.formatBytes(existingTask.downloadedBytes)
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "正在下载文件",
                subtitle = "$fileName · $progText",
                message = "该文件正在后台下载中，可前往下载管理查看进度或暂停。",
                positiveText = "查看下载管理",
                neutralText = "复制路径",
                onPositive = {
                    startActivity(Intent(this, DownloadManagerActivity::class.java))
                },
                onNeutral = {
                    val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                    cm.setPrimaryClip(ClipData.newPlainText("path", displayPath))
                    Toast.makeText(this, "已复制路径", Toast.LENGTH_SHORT).show()
                }
            )
            return
        }

        if (existingTask != null && existingTask.status == DownloadTask.STATUS_COMPLETED) {
            if (completedStale) {
                Toast.makeText(this, "检测到文件已更新，正在重新下载...", Toast.LENGTH_SHORT).show()
                startDownloadFile(remotePath, fileName, cachedSize)
                return
            }
            // When remote metadata wasn't cached yet, verify freshness before offering install/open
            // so a rebuilt same-path APK is never mistaken for the old local copy.
            if (cachedMeta == null && effectiveHostId.isNotBlank()) {
                val reqTag = HostTag(effectiveHostId, boundEpoch)
                scope.launch {
                    val freshMeta = withContext(Dispatchers.IO) {
                        app.api.fetchFileMeta(remotePath, reqTag, minFreshAtMs = minFresh)
                    }
                    if (isFinishing || isDestroyed || app.currentHostEpoch() != reqTag.epoch) return@launch
                    if (DownloadTaskStore.isCompletedTaskStale(existingTask, freshMeta, messageCreatedAtMs)) {
                        adapter.refreshFileCards()
                        Toast.makeText(this@ChatActivity, "检测到文件已更新，正在重新下载...", Toast.LENGTH_SHORT).show()
                        startDownloadFile(remotePath, fileName, freshMeta?.bytes?.takeIf { it > 0L } ?: cachedSize)
                    } else {
                        showCompletedDownloadedFileSheet(
                            existingTask,
                            remotePath,
                            fileName,
                            freshMeta?.bytes?.takeIf { it > 0L } ?: cachedSize
                        )
                    }
                }
                return
            }
            showCompletedDownloadedFileSheet(existingTask, remotePath, fileName, cachedSize)
            return
        }

        val sizeLine = if (cachedSize > 0L) "文件大小：${DownloadTaskStore.formatBytes(cachedSize)}\n" else ""

        ThemeHelper.showConfirmSheet(
            context = this,
            title = "下载会话文件",
            subtitle = if (cachedSize > 0L) "$fileName · ${DownloadTaskStore.formatBytes(cachedSize)}" else fileName,
            message = "${sizeLine}电脑路径：$displayPath\n\n将保存到手机 Download/iFlyTerm/ 目录。",
            positiveText = "立即下载",
            neutralText = "复制路径",
            onPositive = {
                startDownloadFile(remotePath, fileName, cachedSize)
            },
            onNeutral = {
                val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                cm.setPrimaryClip(ClipData.newPlainText("path", displayPath))
                Toast.makeText(this, "已复制路径", Toast.LENGTH_SHORT).show()
            }
        )
    }

    private fun showCompletedDownloadedFileSheet(
        existingTask: DownloadTask,
        remotePath: String,
        fileName: String,
        cachedSize: Long
    ) {
        val isApk = fileName.endsWith(".apk", ignoreCase = true)
        val sizeLabel = when {
            existingTask.totalBytes > 0L -> DownloadTaskStore.formatBytes(existingTask.totalBytes)
            cachedSize > 0L -> DownloadTaskStore.formatBytes(cachedSize)
            else -> ""
        }
        ThemeHelper.showConfirmSheet(
            context = this,
            title = if (isApk) "安装包已下载" else "文件已下载",
            subtitle = if (sizeLabel.isNotEmpty()) "$fileName · $sizeLabel" else fileName,
            message = "该文件已保存在手机 Download/iFlyTerm/ 目录，可直接${if (isApk) "安装" else "打开"}；如果电脑端已重新生成新文件，也可选择重新下载。",
            positiveText = if (isApk) "立即安装" else "直接打开",
            neutralText = "重新下载",
            onPositive = {
                when (DownloadTaskStore.openDownloadedHostTask(this, existingTask)) {
                    DownloadTaskStore.OpenTaskResult.OPENED -> Unit
                    DownloadTaskStore.OpenTaskResult.NEED_INSTALL_PERMISSION -> {
                        Toast.makeText(this, "请授予「安装未知应用」权限后再次点击安装", Toast.LENGTH_LONG).show()
                    }
                    DownloadTaskStore.OpenTaskResult.FILE_MISSING -> {
                        Toast.makeText(this, "本地文件已被移除，正在重新下载...", Toast.LENGTH_SHORT).show()
                        startDownloadFile(remotePath, fileName, cachedSize)
                    }
                    DownloadTaskStore.OpenTaskResult.FAILED -> {
                        Toast.makeText(this, "无法直接打开该文件，请到下载管理中查看", Toast.LENGTH_LONG).show()
                    }
                }
            },
            onNeutral = {
                startDownloadFile(remotePath, fileName, cachedSize)
            }
        )
    }

    private fun ensureNotificationPermissionIfNeeded() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            if (ContextCompat.checkSelfPermission(this, Manifest.permission.POST_NOTIFICATIONS)
                != PackageManager.PERMISSION_GRANTED
            ) {
                ActivityCompat.requestPermissions(
                    this,
                    arrayOf(Manifest.permission.POST_NOTIFICATIONS),
                    1001
                )
            }
        }
    }

    private fun startDownloadFile(remotePath: String, fallbackName: String, knownTotalBytes: Long = -1L) {
        ensureNotificationPermissionIfNeeded()
        val task = DownloadTaskStore.enqueue(this, remotePath, fallbackName, knownTotalBytes)
        val sizeTag = when {
            task.totalBytes > 0L -> " (${DownloadTaskStore.formatBytes(task.totalBytes)})"
            knownTotalBytes > 0L -> " (${DownloadTaskStore.formatBytes(knownTotalBytes)})"
            else -> ""
        }
        val tip = if (task.downloadedBytes > 0L) {
            "继续断点续传：${task.fileName}（已下 ${DownloadTaskStore.formatBytes(task.downloadedBytes)}${if (task.totalBytes > 0L) " / ${DownloadTaskStore.formatBytes(task.totalBytes)}" else ""}）"
        } else {
            "已开始后台下载：${task.fileName}$sizeTag"
        }
        Snackbar.make(binding.rootChat, tip, Snackbar.LENGTH_LONG)
            .setAction("下载管理") {
                startActivity(Intent(this, DownloadManagerActivity::class.java))
            }
            .show()
    }

    private fun showManualDownloadDialog() {
        val dp = resources.displayMetrics.density
        val showBack = GlobalMoreSheetHelper.willHaveBackParent(this, "manual_download")
        val (sheet, root) = ThemeHelper.createStyledSheet(this)
        root.addView(
            ThemeHelper.createSheetHeader(
                context = this,
                title = "浏览与下载电脑文件",
                subtitle = "输入路径或直接点击下方目录/文件快速定位",
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(this) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(this) }
            )
        )

        val initialSeed = cwd.trim().let { c ->
            when {
                c.isEmpty() -> ""
                c.endsWith("/") || c.endsWith("\\") -> c
                c.contains('\\') -> "$c\\"
                else -> "$c/"
            }
        }
        val etPath = ThemeHelper.createStyledEditText(
            this,
            "例如 C:\\workspace\\demo\\report.pdf 或 /Users/me/report.pdf",
            initialSeed
        )

        val box = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (4 * dp).toInt(), 0, (4 * dp).toInt())
        }
        box.addView(ThemeHelper.createFieldLabel(this, "电脑文件路径（点击目录进入，点击文件选中）"))
        box.addView(etPath)

        val extraQuick = if (cwd.isNotBlank()) listOf("当前会话目录" to cwd) else emptyList()
        val completer = PathCompletionHelper(
            context = this,
            scope = scope,
            editText = etPath,
            mode = "all",
            hostTag = HostTag(boundHostId, boundEpoch),
            extraQuickPaths = extraQuick
        )
        box.addView(
            completer.container,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (8 * dp).toInt()
            }
        )
        val scroll = androidx.core.widget.NestedScrollView(this).apply {
            isVerticalScrollBarEnabled = false
            isNestedScrollingEnabled = true
            addView(box)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f))

        val actions = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (12 * dp).toInt(), 0, 0)
        }
        val btnPreview = MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "应用内预览"
            textSize = 13f
            setOnClickListener {
                val p = etPath.text.toString().trim()
                if (p.isEmpty() || p.endsWith("/") || p.endsWith("\\")) {
                    Toast.makeText(this@ChatActivity, "请先选择具体文件", Toast.LENGTH_SHORT).show()
                    return@setOnClickListener
                }
                val name = formatDisplayPath(p).substringAfterLast('\\').substringAfterLast('/').ifBlank { "file" }
                hideKeyboard()
                sheet.dismiss()
                openInAppPreviewRemote(p, name)
            }
        }
        val btnDownload = MaterialButton(this).apply {
            text = "开始下载"
            textSize = 13.5f
            setOnClickListener {
                val p = etPath.text.toString().trim()
                if (p.isEmpty() || p.endsWith("/") || p.endsWith("\\")) {
                    Toast.makeText(this@ChatActivity, "请先输入或选择具体文件路径", Toast.LENGTH_SHORT).show()
                    return@setOnClickListener
                }
                val name = formatDisplayPath(p).substringAfterLast('\\').substringAfterLast('/')
                hideKeyboard()
                sheet.dismiss()
                startDownloadFile(p, name.ifBlank { "file" })
            }
        }
        actions.addView(btnPreview, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
        actions.addView(btnDownload, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.3f))
        root.addView(actions)

        sheet.setContentView(root)
        sheet.setOnDismissListener {
            completer.dispose()
            hideKeyboard()
        }
        GlobalMoreSheetHelper.pushPageAndShow(
            activity = this,
            routeKey = "manual_download",
            dialog = sheet,
            reopenSelf = { showManualDownloadDialog() }
        )
    }

    private fun formatDisplayPath(raw: String): String {
        var s = raw.trim().substringBefore('#')
        if (s.startsWith("file://", ignoreCase = true)) {
            s = s.substring(7)
            s = runCatching { URLDecoder.decode(s, "UTF-8") }.getOrDefault(s)
            // Windows file:///C:/... -> C:\... ; POSIX file:///Users/... -> /Users/...
            if (s.length >= 3 && s[0] == '/' && s[2] == ':') {
                s = s.substring(1).replace('/', '\\')
            } else if (s.length >= 2 && s[1] == ':') {
                s = s.replace('/', '\\')
            }
        }
        return s
    }

    private fun formatBytes(bytes: Long): String {
        return when {
            bytes >= 1024L * 1024L -> String.format(Locale.US, "%.2f MB", bytes / (1024.0 * 1024.0))
            bytes >= 1024L -> String.format(Locale.US, "%.1f KB", bytes / 1024.0)
            else -> "$bytes B"
        }
    }

    private fun loadOlderMessages() {
        val oldestSeq = adapter.oldestSeq() ?: return
        if (conversationId.isBlank() || isLoadingMore || jumpBackfillJob != null || returnToLatestJob?.isActive == true || !hasMoreHistory) return
        val targetSession = warmSession
        if (targetSession.baselineStaleAfterHistoryExit) return
        val targetConv = conversationId
        val targetPid = boundPid
        val myGen = historyWindowGen
        val expectedOldestSeq = oldestSeq
        isLoadingMore = true
        adapter.setLoadMoreState(hasMoreHistory, true)

        val reqTag = HostTag(boundHostId, boundEpoch)
        var myJob: Job? = null
        myJob = scope.launch {
            try {
                val (pageItems, pageHasMore) = withContext(Dispatchers.IO) {
                    val app = AgyChatApp.instance
                    val allowPageCache = !targetConv.startsWith("astudio:") &&
                        app.cachePrivacyConfig.isDiskAllowed(reqTag.hostId)
                    val cachedPage = if (allowPageCache) {
                        runCatching {
                            ChatIncrementalSyncLogic.readHistoryPage(
                                cache = app.encryptedSnapshotCache,
                                hostTag = reqTag,
                                conversationId = targetConv,
                                beforeSeq = expectedOldestSeq,
                                limit = pageSize
                            )
                        }.getOrNull()
                    } else null
                    if (cachedPage != null && cachedPage.items.isNotEmpty()) {
                        cachedPage.items to cachedPage.hasMore
                    } else {
                        val writeGuard = if (allowPageCache) {
                            app.encryptedSnapshotCache.captureWriteGuard(reqTag)
                        } else null
                        val fetched = app.api.fetchChat(
                            conversationId = targetConv,
                            wtPid = targetPid,
                            limit = pageSize,
                            beforeSeq = expectedOldestSeq,
                            hostTag = reqTag
                        )
                        if (allowPageCache && fetched.items.isNotEmpty()) {
                            runCatching {
                                ChatIncrementalSyncLogic.persistHistoryPage(
                                    cache = app.encryptedSnapshotCache,
                                    hostTag = reqTag,
                                    conversationId = targetConv,
                                    beforeSeq = expectedOldestSeq,
                                    limit = pageSize,
                                    items = fetched.items,
                                    hasMore = fetched.hasMore,
                                    writeGuard = writeGuard
                                )
                            }
                        }
                        fetched.items to fetched.hasMore
                    }
                }
                if (isFinishing || isDestroyed || warmSession !== targetSession ||
                    AgyChatApp.instance.currentHostEpoch() != boundEpoch ||
                    myGen != historyWindowGen ||
                    targetSession.baselineStaleAfterHistoryExit ||
                    adapter.oldestSeq() != expectedOldestSeq
                ) return@launch
                if (!HistoryPrependGuard.canPrependOlder(
                        currentOldestSeq = adapter.oldestSeq(),
                        expectedBeforeSeq = expectedOldestSeq,
                        olderSeqs = pageItems.map { it.seq }
                    )
                ) {
                    adapter.setLoadMoreState(hasMoreHistory, false)
                    return@launch
                }
                val storedAdded = ChatSessionStore.prependOlder(
                    session = targetSession,
                    older = pageItems,
                    hasMore = pageHasMore,
                    expectedOldestSeq = expectedOldestSeq
                )
                if (pageItems.isNotEmpty() && storedAdded == 0 && targetSession.items.firstOrNull()?.seq != expectedOldestSeq) {
                    adapter.setLoadMoreState(hasMoreHistory, false)
                    return@launch
                }
                hasMoreHistory = pageHasMore
                val lm = binding.rvMessages.layoutManager as LinearLayoutManager
                val firstPos = lm.findFirstVisibleItemPosition()
                val topOffset = lm.findViewByPosition(firstPos)?.top ?: 0

                val added = adapter.prependOlder(pageItems, hasMoreHistory)
                if (added > 0 && firstPos >= 0) {
                    lm.scrollToPositionWithOffset(firstPos + added, topOffset)
                }
                refreshActiveSearchIfOpen()
            } catch (e: CancellationException) {
                throw e
            } catch (_: Throwable) {
                if (!isFinishing && !isDestroyed && warmSession === targetSession &&
                    AgyChatApp.instance.currentHostEpoch() == boundEpoch &&
                    myGen == historyWindowGen
                ) {
                    adapter.setLoadMoreState(hasMoreHistory, false)
                }
            } finally {
                if (loadOlderJob === myJob) {
                    loadOlderJob = null
                    isLoadingMore = false
                }
            }
        }
        loadOlderJob = myJob
    }

    private fun syncFromWarmSession(isIncremental: Boolean, restoringFromCache: Boolean = false) {
        if (warmSession.initialized) {
            cancelInitialHttpFallback()
            initialLoadJob?.cancel()
            initialLoadJob = null
        } else if (warmSession.hydratedFromDiskCache &&
            isActivityStarted &&
            jumpBackfillJob == null &&
            initialLoadJob?.isActive != true &&
            (!firstLoadDone || initialHttpFallbackJob?.isActive != true)
        ) {
            scheduleInitialHttpFallback(delayMs = 300L)
        }
        if (warmSession.conversationId != conversationId) {
            conversationId = warmSession.conversationId
            if (activeSessionKind == "main") {
                rootConversationId = conversationId
            }
            SessionNotifier.setActiveChat(boundHostId, conversationId, boundPid)
            ensureSlashCatalogLoaded(forceRefresh = false)
        }
        if (activeSessionKind == "main") {
            if (warmSession.boundPid != boundPid) {
                boundPid = warmSession.boundPid
                rootBoundPid = boundPid
                SessionNotifier.setActiveChat(boundHostId, conversationId, boundPid)
            }
            if (warmSession.title.isNotBlank()) {
                val cleanTitle = UiFormatHelper.cleanDisplayTitle(warmSession.title).ifBlank { warmSession.title }
                rootTitle = cleanTitle
                binding.tvChatTitle.text = cleanTitle
            }
            if (warmSession.pendingRemoteDraftSync && !warmSession.draftDirty) {
                warmSession.pendingRemoteDraftSync = false
                val curInput = binding.etMessage.text?.toString().orEmpty()
                if (curInput != warmSession.draftText) {
                    suppressDraftSave = true
                    binding.etMessage.setText(warmSession.draftText)
                    binding.etMessage.setSelection(warmSession.draftText.length)
                    suppressDraftSave = false
                    updateActionButton()
                }
            }
        } else {
            if (activeSideTitle.isNotBlank()) {
                binding.tvChatTitle.text = UiFormatHelper.cleanDisplayTitle(activeSideTitle).ifBlank { activeSideTitle }
            }
        }
        if (warmSession.initialized || !warmSession.hydratedFromDiskCache) {
            runState = warmSession.runState
            mainRunState = ChatStateDecoupler.resolveMainRunState(warmSession.mainRunState, warmSession.runState)
            stateReason = warmSession.stateReason
            stateSeq = warmSession.stateSeq
            val warmNormReview = AgyJsonParser.normalizeReviewMeta(runState, warmSession.reviewKind, warmSession.reviewTargetSeq)
            reviewKind = warmNormReview.reviewKind
            reviewTargetSeq = warmNormReview.reviewTargetSeq
        }
        hasMoreHistory = warmSession.hasMore

        val viewingDeepHistory = ChatSessionStore.isViewingDeepHistory(warmSession)
        val shouldAutoScroll = !viewingDeepHistory && pendingJumpSeq <= 0 && (!firstLoadDone || !userScrolledUp)
        val isRunning = (boundPid > 0L || activeSessionKind != "main") &&
            runState == "running" && warmSession.pendingQuestion == null
        val showFooter = isRunning || warmSession.planSteps.isNotEmpty()
        if (!firstLoadDone || !isIncremental) {
            if (!isIncremental) {
                bumpHistoryWindowGenAndCancelLoadOlder()
            }
            adapter.replaceAll(
                warmSession.items,
                warmSession.optimisticPrompts,
                hasMoreHistory,
                showFooter,
                isRunning,
                warmSession.planSteps,
                warmSession.planStepsCollapsed
            )
            firstLoadDone = true
            if (pendingJumpSeq > 0) {
                tryExecutePendingJump()
            } else if (restoringFromCache && !warmSession.savedAtBottom && warmSession.savedFirstPos >= 0) {
                val lm = binding.rvMessages.layoutManager as LinearLayoutManager
                lm.scrollToPositionWithOffset(warmSession.savedFirstPos, warmSession.savedTopOffset)
                userScrolledUp = true
                refreshFloatingNavDock()
            } else if (shouldAutoScroll) {
                scrollToBottom()
            }
        } else if (!viewingDeepHistory) {
            adapter.mergeTail(
                warmSession.items,
                warmSession.optimisticPrompts,
                hasMoreHistory,
                showFooter,
                isRunning,
                warmSession.planSteps,
                warmSession.planStepsCollapsed
            )
            if (pendingJumpSeq > 0) {
                tryExecutePendingJump()
            } else if (shouldAutoScroll) {
                scrollToBottom()
            }
        }
        updateHistoryWindowBanner()
        syncChatChipsBarVisibility()
        renderPendingImagesPanel()
        updatePendingQuestionUi(warmSession.pendingQuestion)
        updatePendingAuthPromptUi(warmSession.pendingAuthPrompt)
        updateModeBars()
        maybeAutoFocusPendingReview()
        renderQueuePanel()
        refreshActiveSearchIfOpen()
        initialLoadError = ""
        updateChatStateOverlay()
    }

    private fun cancelInitialHttpFallback() {
        initialHttpFallbackJob?.cancel()
        initialHttpFallbackJob = null
    }

    private fun scheduleInitialHttpFallback(delayMs: Long = 2_500L) {
        val targetSession = warmSession
        cancelInitialHttpFallback()
        initialHttpFallbackJob = scope.launch {
            if (delayMs > 0L) {
                delay(delayMs)
            }
            if (!isFinishing && !isDestroyed && isActivityStarted &&
                warmSession === targetSession &&
                !targetSession.initialized &&
                jumpBackfillJob == null &&
                initialLoadJob?.isActive != true &&
                AgyChatApp.instance.currentHostEpoch() == boundEpoch
            ) {
                fetchInitialChatForCurrentSession()
            }
        }
    }

    private fun fetchInitialChatForCurrentSession() {
        val targetSession = warmSession
        val targetConv = conversationId
        val targetPid = boundPid
        val reqTag = HostTag(boundHostId, boundEpoch)
        val syncAnchor = if (targetSession.hydratedFromDiskCache &&
            targetSession.items.isNotEmpty() &&
            targetConv.isNotBlank()
        ) {
            val prov = targetSession.provider.ifBlank {
                if (targetConv.contains(':')) targetConv.substringBefore(':') else ""
            }
            ChatIncrementalSyncLogic.computeIncrementalSyncAnchor(targetSession.items, prov)
        } else null
        val reqLimit = if (syncAnchor != null) maxOf(pageSize, 40) else pageSize
        cancelInitialHttpFallback()
        initialLoadJob?.cancel()
        initialLoadJob = scope.launch {
            try {
                val snap = withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.fetchChat(
                        conversationId = targetConv,
                        wtPid = targetPid,
                        limit = reqLimit,
                        hostTag = reqTag,
                        afterSeq = syncAnchor?.afterSeq,
                        afterId = syncAnchor?.afterId
                    )
                }
                if (!isFinishing && !isDestroyed && warmSession === targetSession &&
                    !targetSession.initialized &&
                    AgyChatApp.instance.currentHostEpoch() == boundEpoch
                ) {
                    initialLoadError = ""
                    ChatSessionStore.applySnapshot(targetSession, snap)
                }
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (!isFinishing && !isDestroyed && warmSession === targetSession && !warmSession.initialized) {
                    val errBrief = t.message?.take(48)?.ifBlank { null } ?: "网络异常或电脑端暂不可达"
                    initialLoadError = errBrief
                    hideChatRunDot()
                    binding.tvChatSubtitle.text = "加载失败（${errBrief.take(36)}），等待重连..."
                    binding.tvChatSubtitle.setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.status_amber_text))
                    updateChatStateOverlay()
                }
            }
        }
    }

    private fun retryInitialChatLoad() {
        if (isFinishing || isDestroyed) return
        initialLoadError = ""
        AgyChatApp.instance.pokeNetworkAsync()
        ChatSessionStore.attach(warmSession, pageSize, sessionListener)
        updateChatStateOverlay()
        fetchInitialChatForCurrentSession()
    }

    private fun updateChatStateOverlay(connectionHint: String = "") {
        if (!::binding.isInitialized || !::warmSession.isInitialized) return
        val hasContent = adapter.itemCount > 0 ||
            warmSession.items.isNotEmpty() ||
            warmSession.optimisticPrompts.isNotEmpty() ||
            ((boundPid > 0L || activeSessionKind != "main") && runState == "running")
        if (hasContent) {
            binding.layoutChatStateOverlay.visibility = View.GONE
            return
        }
        binding.layoutChatStateOverlay.visibility = View.VISIBLE
        if (!firstLoadDone && !warmSession.initialized) {
            if (initialLoadError.isNotBlank()) {
                binding.pbChatLoading.visibility = View.GONE
                binding.tvChatStateTitle.text = "加载对话失败"
                binding.tvChatStateSubtitle.text = initialLoadError
                binding.btnChatStateRetry.visibility = View.VISIBLE
            } else {
                binding.pbChatLoading.visibility = View.VISIBLE
                binding.tvChatStateTitle.text = "正在加载对话..."
                binding.tvChatStateSubtitle.text = connectionHint.ifBlank {
                    if (boundPid > 0L) "正在同步终端会话消息" else "正在拉取历史记录"
                }
                binding.btnChatStateRetry.visibility = View.GONE
            }
        } else {
            binding.pbChatLoading.visibility = View.GONE
            binding.tvChatStateTitle.text = "暂无消息"
            binding.tvChatStateSubtitle.text = when {
                activeSessionKind != "main" -> "该子会话暂无可展示的对话消息"
                boundPid > 0L -> "在下方输入问题或指令，开始新的对话"
                else -> "该历史会话暂无消息记录"
            }
            binding.btnChatStateRetry.visibility = View.GONE
        }
    }

    private fun formatQueueTimeHm(ms: Long): String {
        if (ms <= 0L) return ""
        return try {
            java.text.SimpleDateFormat("HH:mm", java.util.Locale.getDefault()).format(java.util.Date(ms))
        } catch (_: Throwable) {
            ""
        }
    }

    private fun renderQueuePanel(scrollToNewest: Boolean = false) {
        val queued = warmSession.queuedPrompts
        if (queued.isEmpty() || activeSessionKind != "main") {
            binding.panelQueue.visibility = View.GONE
            lastQueueRenderKey = ""
            return
        }
        binding.panelQueue.visibility = View.VISIBLE
        val online = boundPid > 0L
        val expanded = warmSession.queueExpanded
        val unsyncedCount = queued.count { !it.syncedToServer }
        val allSynced = unsyncedCount == 0 && warmSession.serverQueueSupported
        binding.tvQueueHeader.text = when {
            allSynced && online -> "待发送队列 (${queued.size} · 电脑托管 · 离线可续发)"
            online && unsyncedCount > 0 && warmSession.serverQueueSupported -> "待发送队列 (${queued.size} · 待同步 $unsyncedCount)"
            online -> "待发送队列 (${queued.size} · 本地已保存)"
            else -> "待发送队列 (${queued.size} · 本地离线暂存)"
        }
        binding.tvQueueClear.visibility = View.VISIBLE
        binding.tvQueueToggle.text = if (expanded) "收起 ▾" else "展开 ▸"

        if (!expanded) {
            binding.scrollQueueItems.visibility = View.GONE
            lastQueueRenderKey = "collapsed:${queued.size}:$online:$unsyncedCount:${warmSession.serverQueueSupported}"
            return
        }

        binding.scrollQueueItems.visibility = View.VISIBLE
        val renderKey = buildString {
            append("expanded:").append(online).append(':').append(warmSession.serverQueueSupported).append(':')
            for (q in queued) {
                append(q.id).append(':').append(q.syncedToServer).append(':').append(q.createdAt)
                    .append(':').append(q.text.hashCode()).append('|')
            }
        }
        if (renderKey == lastQueueRenderKey) {
            if (scrollToNewest) {
                binding.scrollQueueItems.post {
                    binding.scrollQueueItems.smoothScrollTo(0, binding.llQueueItems.bottom)
                }
            }
            return
        }
        lastQueueRenderKey = renderKey

        val container = binding.llQueueItems
        container.removeAllViews()
        val dp = resources.displayMetrics.density

        val maxVisibleRows = 3
        val scrollLp = binding.scrollQueueItems.layoutParams
        val targetH = if (queued.size > maxVisibleRows) {
            (maxVisibleRows * 64 * dp).toInt()
        } else {
            ViewGroup.LayoutParams.WRAP_CONTENT
        }
        if (scrollLp.height != targetH) {
            scrollLp.height = targetH
            binding.scrollQueueItems.layoutParams = scrollLp
        }

        val rippleAttr = android.util.TypedValue()
        val hasBorderlessRipple = theme.resolveAttribute(
            android.R.attr.selectableItemBackgroundBorderless,
            rippleAttr,
            true
        )

        for (q in queued) {
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = android.view.Gravity.CENTER_VERTICAL
                setBackgroundResource(R.drawable.bg_option_normal)
                setPadding((10 * dp).toInt(), (4 * dp).toInt(), (2 * dp).toInt(), (4 * dp).toInt())
            }
            val lp = LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            ).apply { bottomMargin = (5 * dp).toInt() }

            val tvText = TextView(this).apply {
                val prefix = if (!q.syncedToServer && warmSession.serverQueueSupported) "[待同步] " else ""
                val parsed = ChatQuoteHelper.extractAll(q.text)
                val summaryText = buildString {
                    if (parsed.isVoice) {
                        append("[语音] ")
                    }
                    if (parsed.quote != null) {
                        append("[引用 ").append(ChatQuoteHelper.roleLabel(parsed.quote.role)).append("] ")
                    }
                    if (parsed.imagePaths.isNotEmpty()) {
                        append("[图×").append(parsed.imagePaths.size).append("] ")
                    }
                    if (parsed.localPaths.isNotEmpty()) {
                        append("[路径×").append(parsed.localPaths.size).append("] ")
                    }
                    append(parsed.bodyText.ifBlank { if (parsed.isVoice) "" else q.text }.replace('\n', ' '))
                }
                val timeSuffix = formatQueueTimeHm(q.createdAt).let { if (it.isNotEmpty()) " · $it" else "" }
                text = prefix + summaryText + timeSuffix
                maxLines = 2
                ellipsize = android.text.TextUtils.TruncateAt.END
                textSize = 13f
                setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_primary))
            }
            val iconPad = (13 * dp).toInt()
            val btnSteer = ImageButton(this).apply {
                setImageResource(R.drawable.ic_bolt)
                if (hasBorderlessRipple) setBackgroundResource(rippleAttr.resourceId) else setBackgroundResource(android.R.color.transparent)
                scaleType = ImageView.ScaleType.CENTER_INSIDE
                contentDescription = "立即引导发送 (Alt+M)"
                setPadding(iconPad, iconPad, iconPad, iconPad)
                setOnClickListener { v ->
                    if (!v.isEnabled || isTuiConfirmBlocking()) return@setOnClickListener
                    exitDeepHistoryForSendIfNeeded()
                    v.isEnabled = false
                    v.alpha = 0.45f
                    v.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
                    ChatSessionStore.steerQueuedPrompt(
                        session = warmSession,
                        id = q.id,
                        onSuccess = {
                            if (!isFinishing && !isDestroyed) {
                                Toast.makeText(this@ChatActivity, "已引导发送 (Alt+M)", Toast.LENGTH_SHORT).show()
                            }
                        },
                        onError = { err ->
                            if (!isFinishing && !isDestroyed) {
                                v.isEnabled = true
                                v.alpha = 1f
                                Toast.makeText(this@ChatActivity, "引导发送失败: $err", Toast.LENGTH_LONG).show()
                            }
                        }
                    )
                }
            }
            val btnEdit = ImageButton(this).apply {
                setImageResource(R.drawable.ic_edit)
                if (hasBorderlessRipple) setBackgroundResource(rippleAttr.resourceId) else setBackgroundResource(android.R.color.transparent)
                scaleType = ImageView.ScaleType.CENTER_INSIDE
                contentDescription = "编辑"
                setPadding(iconPad, iconPad, iconPad, iconPad)
                setOnClickListener {
                    val removed = ChatSessionStore.removeQueuedPrompt(warmSession, q.id)
                    if (removed != null) {
                        restoreMessageToInput(removed.text)
                    }
                }
            }
            val btnDel = ImageButton(this).apply {
                setImageResource(R.drawable.ic_delete)
                if (hasBorderlessRipple) setBackgroundResource(rippleAttr.resourceId) else setBackgroundResource(android.R.color.transparent)
                scaleType = ImageView.ScaleType.CENTER_INSIDE
                contentDescription = "删除"
                setPadding(iconPad, iconPad, iconPad, iconPad)
                setOnClickListener {
                    ChatSessionStore.removeQueuedPrompt(warmSession, q.id)
                }
            }
            row.addView(tvText, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            val iconSize = (48 * dp).toInt()
            if (online) {
                row.addView(btnSteer, LinearLayout.LayoutParams(iconSize, iconSize))
            }
            row.addView(btnEdit, LinearLayout.LayoutParams(iconSize, iconSize))
            row.addView(btnDel, LinearLayout.LayoutParams(iconSize, iconSize))
            container.addView(row, lp)
        }

        if (scrollToNewest) {
            binding.scrollQueueItems.post {
                binding.scrollQueueItems.smoothScrollTo(0, binding.llQueueItems.bottom)
            }
        }
    }

    private fun updatePendingQuestionUi(pq: AgyPendingQuestion?) {
        val online = boundPid > 0L
        if (!online || pq == null || pq.questions.isEmpty()) {
            binding.cardPendingQuestion.visibility = View.GONE
            activeQuestionKey = ""
            currentPendingQuestion = null
            questionStates.clear()
            return
        }
        val key = "${pq.id}:${pq.seq}:${pq.questions.size}"
        if (key == activeQuestionKey && binding.cardPendingQuestion.visibility == View.VISIBLE) {
            return
        }
        activeQuestionKey = key
        currentPendingQuestion = pq
        questionStates.clear()
        repeat(pq.questions.size) { questionStates.add(QuestionDraftState()) }

        // Cap interactive question scroll area to ~42% of screen height so chat stays visible above it.
        val maxScrollH = (resources.displayMetrics.heightPixels * 0.42f).toInt()
        binding.scrollQuestionBody.layoutParams = binding.scrollQuestionBody.layoutParams.apply {
            height = ViewGroup.LayoutParams.WRAP_CONTENT
        }
        binding.cardPendingQuestion.visibility = View.VISIBLE
        binding.llReviewBanner.visibility = View.GONE
        binding.tvQuestionCardTitle.text =
            if (pq.questions.size == 1) "需要你确认选择" else "需要你回答 ${pq.questions.size} 个问题"

        rebuildQuestionViews(pq)
        binding.scrollQuestionBody.post {
            if (binding.scrollQuestionBody.height > maxScrollH) {
                binding.scrollQuestionBody.layoutParams = binding.scrollQuestionBody.layoutParams.apply {
                    height = maxScrollH
                }
            }
        }
    }

    private fun rebuildQuestionViews(pq: AgyPendingQuestion) {
        val container = binding.llQuestionContainer
        container.removeAllViews()
        val dp = resources.displayMetrics.density
        val accentTextColor = ContextCompat.getColor(this, R.color.accent_blue_text)
        val primaryTextColor = ContextCompat.getColor(this, R.color.text_primary)
        val secondaryTextColor = ContextCompat.getColor(this, R.color.text_secondary)
        val mutedTextColor = ContextCompat.getColor(this, R.color.text_muted)
        val maxScrollH = (resources.displayMetrics.heightPixels * 0.42f).toInt()

        pq.questions.forEachIndexed { qIdx, q ->
            val state = questionStates[qIdx]

            val headerRow = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = android.view.Gravity.CENTER_VERTICAL
                setPadding(0, if (qIdx == 0) 0 else (12 * dp).toInt(), 0, (6 * dp).toInt())
            }
            val tvMode = TextView(this).apply {
                text = if (q.isMultiSelect) "多选" else "单选"
                textSize = 11f
                setTextColor(accentTextColor)
                setBackgroundResource(R.drawable.bg_badge_version)
                setPadding((6 * dp).toInt(), (2 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt())
            }
            val tvQ = TextView(this).apply {
                text = if (pq.questions.size > 1) "${qIdx + 1}. ${q.question}" else q.question
                textSize = 14f
                setTextColor(primaryTextColor)
                setTypeface(typeface, android.graphics.Typeface.BOLD)
                setPadding((8 * dp).toInt(), 0, 0, 0)
            }
            headerRow.addView(tvMode)
            headerRow.addView(tvQ, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            container.addView(headerRow)

            data class OptionUi(
                val optIdx: Int,
                val card: LinearLayout,
                val indicator: TextView,
                val label: TextView
            )
            val optionUis = mutableListOf<OptionUi>()
            lateinit var otherCard: LinearLayout
            lateinit var tvOtherInd: TextView
            lateinit var tvOtherLabel: TextView
            lateinit var etOther: EditText

            fun syncQuestionUiInPlace(focusOtherIfShown: Boolean = false) {
                for (ui in optionUis) {
                    val selected = state.selectedIndices.contains(ui.optIdx)
                    ui.card.setBackgroundResource(
                        if (selected) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple
                    )
                    ui.indicator.text = when {
                        q.isMultiSelect && selected -> "☑"
                        q.isMultiSelect -> "☐"
                        selected -> "●"
                        else -> "○"
                    }
                    ui.indicator.setTextColor(if (selected) accentTextColor else mutedTextColor)
                    ui.label.setTextColor(if (selected) primaryTextColor else secondaryTextColor)
                }
                val otherSelected = state.useOther
                otherCard.setBackgroundResource(
                    if (otherSelected) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple
                )
                tvOtherInd.text = when {
                    q.isMultiSelect && otherSelected -> "☑"
                    q.isMultiSelect -> "☐"
                    otherSelected -> "●"
                    else -> "○"
                }
                tvOtherInd.setTextColor(if (otherSelected) accentTextColor else mutedTextColor)
                tvOtherLabel.setTextColor(if (otherSelected) primaryTextColor else secondaryTextColor)
                val wasVisible = etOther.visibility == View.VISIBLE
                etOther.visibility = if (otherSelected) View.VISIBLE else View.GONE
                if (otherSelected && !wasVisible) {
                    if (focusOtherIfShown) {
                        etOther.requestFocus()
                        etOther.setSelection(etOther.text?.length ?: 0)
                    }
                    binding.scrollQuestionBody.post {
                        if (binding.scrollQuestionBody.height > maxScrollH) {
                            binding.scrollQuestionBody.layoutParams = binding.scrollQuestionBody.layoutParams.apply {
                                height = maxScrollH
                            }
                        }
                    }
                } else if (!otherSelected && etOther.hasFocus()) {
                    etOther.clearFocus()
                }
                updateQuestionSubmitButton()
            }

            // Standard options
            q.options.forEachIndexed { optIdx, rawOpt ->
                val isRec = rawOpt.startsWith("(Recommended)", ignoreCase = true)
                val cleanOpt = rawOpt.removePrefix("(Recommended)").removePrefix("(recommended)").trim()

                val optCard = LinearLayout(this).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = android.view.Gravity.CENTER_VERTICAL
                    setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                }
                val lp = LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = (6 * dp).toInt() }

                val tvIndicator = TextView(this).apply {
                    textSize = 16f
                    setPadding(0, 0, (10 * dp).toInt(), 0)
                }

                val textCol = LinearLayout(this).apply {
                    orientation = LinearLayout.VERTICAL
                }
                val tvOptText = TextView(this).apply {
                    text = if (isRec) "推荐 · $cleanOpt" else cleanOpt
                    textSize = 13.5f
                }
                textCol.addView(tvOptText)

                optCard.addView(tvIndicator)
                optCard.addView(textCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                optionUis.add(OptionUi(optIdx, optCard, tvIndicator, tvOptText))
                optCard.setOnClickListener {
                    if (q.isMultiSelect) {
                        if (!state.selectedIndices.remove(optIdx)) {
                            state.selectedIndices.add(optIdx)
                        }
                    } else {
                        state.selectedIndices.clear()
                        state.selectedIndices.add(optIdx)
                        state.useOther = false
                    }
                    syncQuestionUiInPlace(focusOtherIfShown = false)
                }
                container.addView(optCard, lp)
            }

            // "Other" custom text input option (created once and toggled in-place to preserve IME & focus)
            otherCard = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
                isClickable = true
                isFocusable = true
            }
            val otherLp = LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            ).apply { bottomMargin = (6 * dp).toInt() }

            val otherHeader = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = android.view.Gravity.CENTER_VERTICAL
            }
            tvOtherInd = TextView(this).apply {
                textSize = 16f
                setPadding(0, 0, (10 * dp).toInt(), 0)
            }
            tvOtherLabel = TextView(this).apply {
                text = "其他（自定义输入内容）"
                textSize = 13.5f
            }
            otherHeader.addView(tvOtherInd)
            otherHeader.addView(tvOtherLabel)
            otherCard.addView(otherHeader)

            etOther = EditText(this).apply {
                hint = "在此输入自定义说明或补充选项..."
                setText(state.otherText)
                setSelection(state.otherText.length)
                setTextColor(primaryTextColor)
                setHintTextColor(mutedTextColor)
                textSize = 13.5f
                setBackgroundResource(R.drawable.bg_pill)
                setPadding((12 * dp).toInt(), (8 * dp).toInt(), (12 * dp).toInt(), (8 * dp).toInt())
                maxLines = 3
                visibility = if (state.useOther) View.VISIBLE else View.GONE
                addTextChangedListener(object : TextWatcher {
                    override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
                    override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
                    override fun afterTextChanged(s: Editable?) {
                        state.otherText = s?.toString().orEmpty()
                        updateQuestionSubmitButton()
                    }
                })
            }
            val etLp = LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = (8 * dp).toInt() }
            otherCard.addView(etOther, etLp)

            otherCard.setOnClickListener {
                if (q.isMultiSelect) {
                    state.useOther = !state.useOther
                } else {
                    if (state.useOther) {
                        etOther.requestFocus()
                        return@setOnClickListener
                    }
                    state.selectedIndices.clear()
                    state.useOther = true
                }
                syncQuestionUiInPlace(focusOtherIfShown = state.useOther)
            }
            container.addView(otherCard, otherLp)
            syncQuestionUiInPlace(focusOtherIfShown = false)
        }

        updateQuestionSubmitButton()
    }

    private fun updateQuestionSubmitButton() {
        val ready = questionStates.isNotEmpty() && questionStates.all { st ->
            st.selectedIndices.isNotEmpty() || (st.useOther && st.otherText.trim().isNotEmpty())
        }
        binding.btnQuestionSubmit.isEnabled = ready
    }

    private fun submitPendingQuestion() {
        val pq = currentPendingQuestion ?: return
        if (boundPid <= 0L) return
        exitDeepHistoryForSendIfNeeded()
        val answers = questionStates.map { st ->
            AgyAnswerItem(
                selectedIndices = st.selectedIndices.sorted(),
                useOther = st.useOther,
                otherText = st.otherText.trim()
            )
        }
        binding.btnQuestionSubmit.isEnabled = false
        binding.btnQuestionSubmit.text = "正在提交..."
        val reqTag = HostTag(boundHostId, boundEpoch)
        scope.launch {
            try {
                withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.submitQuestionAnswers(boundPid, conversationId, answers, hostTag = reqTag)
                }
                if (isFinishing || isDestroyed || AgyChatApp.instance.currentHostEpoch() != boundEpoch) return@launch
                Toast.makeText(this@ChatActivity, "已提交选择", Toast.LENGTH_SHORT).show()
                binding.cardPendingQuestion.visibility = View.GONE
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (t is HostSwitchingException || isFinishing || isDestroyed) return@launch
                Toast.makeText(this@ChatActivity, "提交失败: ${t.message}", Toast.LENGTH_LONG).show()
                updateQuestionSubmitButton()
            } finally {
                if (!isFinishing && !isDestroyed) {
                    binding.btnQuestionSubmit.text = "提交回答"
                }
            }
        }
    }

    private fun dismissActiveAuthSheet() {
        authSheetGen++
        val dlg = activeAuthSheet
        activeAuthSheet = null
        authSheetOpen = false
        if (dlg != null && dlg.isShowing) {
            runCatching { dlg.dismiss() }
        }
    }

    private fun updatePendingAuthPromptUi(prompt: PendingAuthPrompt?, clearDismissed: Boolean = true) {
        if (!::binding.isInitialized) return
        val expired = prompt != null && prompt.expiresAtMs > 0L && System.currentTimeMillis() >= prompt.expiresAtMs
        val dismissed = prompt != null && prompt.promptId.isNotBlank() && prompt.promptId == dismissedAuthPromptId
        val online = activeSessionKind == "main" && (boundPid > 0L || (prompt != null && prompt.kind == "askpass"))
        if (!online || prompt == null || prompt.promptId.isBlank() || expired || dismissed) {
            if (clearDismissed && (prompt == null || prompt.promptId.isBlank() || expired)) {
                dismissedAuthPromptId = ""
            }
            tuiConfirmSubmittingPromptId = ""
            val wasVisible = binding.cardPendingAuthPrompt.visibility == View.VISIBLE
            currentAuthPrompt = null
            binding.cardPendingAuthPrompt.visibility = View.GONE
            if (wasVisible && runState == SessionStateHelper.STATE_NEEDS_REVIEW) {
                updateModeBars()
            }
            return
        }
        if (dismissedAuthPromptId.isNotEmpty() && prompt.promptId != dismissedAuthPromptId) {
            dismissedAuthPromptId = ""
        }
        if (tuiConfirmSubmittingPromptId.isNotEmpty() && tuiConfirmSubmittingPromptId != prompt.promptId) {
            tuiConfirmSubmittingPromptId = ""
        }
        currentAuthPrompt = prompt
        binding.cardPendingAuthPrompt.visibility = View.VISIBLE
        binding.btnChatDismissState.visibility = View.GONE
        binding.llReviewBanner.visibility = View.GONE
        if (prompt.kind == "tui_confirm") {
            val trustOpt = prompt.options.firstOrNull { it.key == "trust" }
            val exitOpt = prompt.options.firstOrNull { it.key == "exit" }
            val busy = tuiConfirmSubmittingPromptId == prompt.promptId
            binding.tvAuthPromptTitle.text = prompt.title.ifBlank { "目录信任确认" }
            binding.tvAuthPromptHint.text = prompt.sourceHint.ifBlank { "终端正在等待目录信任确认" }
            binding.btnAuthPromptAction.text = if (busy) "处理中..." else (trustOpt?.label?.ifBlank { "信任并继续" } ?: "信任并继续")
            binding.btnAuthPromptAction.isEnabled = !busy && trustOpt != null
            binding.btnAuthPromptCancel.visibility = View.VISIBLE
            binding.btnAuthPromptCancel.text = exitOpt?.label?.ifBlank { "拒绝并退出" } ?: "忽略"
            binding.btnAuthPromptCancel.setTextColor(
                ContextCompat.getColor(this, if (exitOpt != null) R.color.status_red else R.color.text_muted)
            )
            binding.btnAuthPromptCancel.isEnabled = !busy
            return
        }
        tuiConfirmSubmittingPromptId = ""
        binding.tvAuthPromptTitle.text = prompt.title.ifBlank {
            if (prompt.kind == "oauth_handoff") "需要完成网页授权登录" else "终端等待安全凭据"
        }
        binding.tvAuthPromptHint.text = when {
            prompt.kind == "oauth_handoff" && prompt.deviceCode.isNotBlank() ->
                "验证码 ${prompt.deviceCode} · 手机浏览器授权，不留痕"
            prompt.kind == "oauth_handoff" && prompt.callbackPort > 0 ->
                "手机浏览器授权后回传至本机 localhost:${prompt.callbackPort}"
            prompt.sourceHint.isNotBlank() ->
                "${prompt.sourceHint} · 不入聊天记录"
            else ->
                "直写终端，不进入聊天记录、不保存密码"
        }
        binding.btnAuthPromptCancel.visibility = View.VISIBLE
        binding.btnAuthPromptCancel.text = "忽略"
        binding.btnAuthPromptCancel.setTextColor(ContextCompat.getColor(this, R.color.text_muted))
        binding.btnAuthPromptCancel.isEnabled = true
        binding.btnAuthPromptAction.text = if (prompt.kind == "oauth_handoff") "去授权" else "去输入"
        binding.btnAuthPromptAction.isEnabled = true
    }

    private fun isTuiConfirmBlocking(showToast: Boolean = true): Boolean {
        val prompt = currentAuthPrompt ?: return false
        if (prompt.kind != "tui_confirm") return false
        if (prompt.expiresAtMs > 0L && System.currentTimeMillis() >= prompt.expiresAtMs) {
            updatePendingAuthPromptUi(null, clearDismissed = true)
            return false
        }
        if (showToast) {
            Toast.makeText(this, "终端正在等待目录信任确认，请先点击上方卡片处理", Toast.LENGTH_SHORT).show()
        }
        return true
    }

    private fun showAuthPromptDetailDialog(prompt: PendingAuthPrompt) {
        if (isFinishing || isDestroyed) return
        val detail = buildString {
            val hint = prompt.sourceHint.trim()
            if (hint.isNotEmpty()) {
                append(hint)
            } else {
                append(binding.tvAuthPromptHint.text?.toString().orEmpty())
            }
            if (prompt.processName.isNotBlank()) {
                if (isNotEmpty()) append("\n\n")
                append("进程：").append(prompt.processName)
            }
            if (prompt.wtPid > 0L) {
                if (isNotEmpty()) append("\n")
                append("终端 PID：").append(prompt.wtPid)
            }
        }.ifBlank { "暂无更多详情" }
        ThemeHelper.showTextViewerSheet(
            context = this,
            title = prompt.title.ifBlank {
                if (prompt.kind == "tui_confirm") "目录信任确认详情" else "认证提示详情"
            },
            text = detail,
            monospace = false,
            primaryActionText = "复制详情",
            onPrimaryAction = {
                copyToClipboard(detail)
                Toast.makeText(this, "已复制详情", Toast.LENGTH_SHORT).show()
            }
        )
    }

    private fun confirmTuiExitOption(prompt: PendingAuthPrompt) {
        if (isFinishing || isDestroyed) return
        if (tuiConfirmSubmittingPromptId == prompt.promptId) return
        ThemeHelper.showConfirmSheet(
            context = this,
            title = "确认拒绝并退出？",
            subtitle = "拒绝目录信任将直接终止当前终端 CLI 进程",
            message = prompt.sourceHint.ifBlank { "终端正在等待目录信任确认" },
            positiveText = "确认拒绝并退出",
            negativeText = "取消",
            isDangerous = true,
            onPositive = {
                val latest = currentAuthPrompt
                if (latest != null && latest.promptId == prompt.promptId) {
                    submitTuiConfirmOption(latest, "exit")
                }
            }
        )
    }

    private fun submitTuiConfirmOption(prompt: PendingAuthPrompt, optionKey: String) {
        if (isFinishing || isDestroyed) return
        if (tuiConfirmSubmittingPromptId == prompt.promptId) return
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) return
        if (prompt.expiresAtMs > 0L && System.currentTimeMillis() >= prompt.expiresAtMs) {
            if (currentAuthPrompt?.promptId == prompt.promptId) {
                updatePendingAuthPromptUi(null, clearDismissed = true)
            }
            Toast.makeText(this, "目录信任提示已过期", Toast.LENGTH_SHORT).show()
            return
        }
        val targetWtPid = if (prompt.wtPid > 0L) prompt.wtPid else boundPid
        if (targetWtPid <= 0L) {
            Toast.makeText(this, "未找到对应的终端进程，请切到终端确认", Toast.LENGTH_SHORT).show()
            return
        }
        val reqTag = HostTag(boundHostId, boundEpoch)
        exitDeepHistoryForSendIfNeeded()
        tuiConfirmSubmittingPromptId = prompt.promptId
        updatePendingAuthPromptUi(prompt, clearDismissed = false)
        scope.launch {
            try {
                val res = withContext(Dispatchers.IO) {
                    app.api.submitAuthPrompt(
                        promptId = prompt.promptId,
                        wtPid = targetWtPid,
                        manualMode = false,
                        confirmEchoOn = true,
                        values = mapOf("option_key" to optionKey),
                        hostTag = reqTag
                    )
                }
                if (isFinishing || isDestroyed || app.currentHostEpoch() != boundEpoch || app.getActiveHostId() != boundHostId) {
                    return@launch
                }
                if (tuiConfirmSubmittingPromptId == prompt.promptId) {
                    tuiConfirmSubmittingPromptId = ""
                }
                val stillSamePrompt = currentAuthPrompt?.promptId == prompt.promptId
                when {
                    res.ok -> {
                        if (stillSamePrompt) {
                            dismissedAuthPromptId = prompt.promptId
                            updatePendingAuthPromptUi(null, clearDismissed = false)
                        }
                        val msg = if (optionKey == "trust") "已确认信任目录" else "已拒绝并退出"
                        Toast.makeText(this@ChatActivity, msg, Toast.LENGTH_SHORT).show()
                    }
                    res.httpCode == 409 || res.httpCode == 410 || res.code == "expired" -> {
                        if (stillSamePrompt) {
                            dismissedAuthPromptId = prompt.promptId
                            updatePendingAuthPromptUi(null, clearDismissed = false)
                        }
                        Toast.makeText(this@ChatActivity, "确认提示已过期或终端状态已变化", Toast.LENGTH_SHORT).show()
                    }
                    else -> {
                        if (stillSamePrompt) {
                            updatePendingAuthPromptUi(currentAuthPrompt, clearDismissed = false)
                        }
                        Toast.makeText(this@ChatActivity, "操作失败：${res.error.ifBlank { "HTTP ${res.httpCode}" }}", Toast.LENGTH_LONG).show()
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (t: Throwable) {
                if (isFinishing || isDestroyed || t is HostSwitchingException) return@launch
                if (tuiConfirmSubmittingPromptId == prompt.promptId) {
                    tuiConfirmSubmittingPromptId = ""
                }
                if (currentAuthPrompt?.promptId == prompt.promptId) {
                    updatePendingAuthPromptUi(currentAuthPrompt, clearDismissed = false)
                }
                Toast.makeText(this@ChatActivity, "发送确认失败：${t.message}", Toast.LENGTH_LONG).show()
            }
        }
    }

    private fun openAuthPromptSheet(prompt: PendingAuthPrompt, prefillCallbackUrl: String = "") {
        if (isFinishing || isDestroyed || authSheetOpen) return
        if (prompt.expiresAtMs > 0L && System.currentTimeMillis() >= prompt.expiresAtMs) {
            updatePendingAuthPromptUi(null, clearDismissed = true)
            Toast.makeText(this, "认证提示已过期", Toast.LENGTH_SHORT).show()
            return
        }
        val myGen = ++authSheetGen
        authSheetOpen = true
        val shown = AuthPromptSheetHelper.showPromptSheet(
            activity = this,
            scope = scope,
            prompt = prompt,
            fallbackWtPid = boundPid,
            hostTag = HostTag(boundHostId, boundEpoch),
            prefillCallbackUrl = prefillCallbackUrl,
            onBrowserLaunched = {
                if (prompt.callbackPort >= 1024) {
                    awaitingOAuthReturn = true
                    awaitingOAuthPaused = false
                    awaitingOAuthPromptId = prompt.promptId
                }
            },
            onCompleted = { msg ->
                if (!isFinishing && !isDestroyed) {
                    if (currentAuthPrompt?.promptId == prompt.promptId) {
                        dismissedAuthPromptId = prompt.promptId
                        updatePendingAuthPromptUi(null, clearDismissed = false)
                    }
                    Toast.makeText(this, msg, Toast.LENGTH_SHORT).show()
                }
            },
            onCanceled = {
                if (!isFinishing && !isDestroyed && currentAuthPrompt?.promptId == prompt.promptId) {
                    dismissedAuthPromptId = prompt.promptId
                    updatePendingAuthPromptUi(null, clearDismissed = false)
                }
            },
            onExpired = {
                if (!isFinishing && !isDestroyed && currentAuthPrompt?.promptId == prompt.promptId) {
                    dismissedAuthPromptId = prompt.promptId
                    updatePendingAuthPromptUi(null, clearDismissed = false)
                }
            },
            onDismissed = {
                if (authSheetGen == myGen) {
                    activeAuthSheet = null
                    authSheetOpen = false
                }
            }
        )
        if (authSheetGen == myGen) {
            activeAuthSheet = shown
            if (shown == null) authSheetOpen = false
        }
    }

    private fun cancelCurrentAuthPrompt() {
        val prompt = currentAuthPrompt ?: return
        val reqTag = HostTag(boundHostId, boundEpoch)
        val pid = prompt.promptId
        val targetWtPid = if (prompt.wtPid > 0L) prompt.wtPid else boundPid
        dismissedAuthPromptId = pid
        updatePendingAuthPromptUi(null, clearDismissed = false)
        scope.launch {
            runCatching {
                withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.cancelAuthPrompt(
                        promptId = pid,
                        wtPid = targetWtPid,
                        sendCtrlC = false,
                        hostTag = reqTag
                    )
                }
            }
        }
        Toast.makeText(this, "已忽略本次认证提示", Toast.LENGTH_SHORT).show()
    }

    private fun isCurrentAStudioSession(): Boolean {
        val targetConv = rootConversationId.ifBlank { conversationId }
        val targetPid = if (rootBoundPid > 0L) rootBoundPid else boundPid
        return UiFormatHelper.isAStudioSession(
            provider = resolveCurrentCliProvider(),
            conversationId = targetConv,
            wtPid = targetPid
        )
    }

    private fun openEmbeddedTerminal() {
        if (isCurrentAStudioSession()) {
            Toast.makeText(this, "AStudio 远程会话无本地终端视图", Toast.LENGTH_SHORT).show()
            return
        }
        returnedFromTerminal = true
        composerVoiceController?.dismissDraftUndo()
        val targetPid = if (rootBoundPid > 0L) rootBoundPid else boundPid
        val targetTitle = rootTitle.ifBlank { binding.tvChatTitle.text?.toString().orEmpty() }
        startActivity(
            Intent(this, TerminalActivity::class.java).apply {
                putExtra(TerminalActivity.EXTRA_HOST_ID, boundHostId)
                putExtra(TerminalActivity.EXTRA_WT_PID, targetPid)
                putExtra(TerminalActivity.EXTRA_TITLE, targetTitle)
            }
        )
    }

    private fun openMonitorSheet(initialTab: Int = MonitorSheetHelper.TAB_SESSIONS) {
        MonitorSheetHelper.show(
            context = this,
            scope = scope,
            conversationId = conversationId,
            rootConversationId = rootConversationId,
            wtPid = if (rootBoundPid > 0L) rootBoundPid else boundPid,
            initialContext = warmSession.contextStats,
            initialTab = initialTab,
            onSelectSession = { entry -> switchViewedSession(entry) }
        )
    }

    private fun returnToMainSession() {
        if (activeSessionKind == "main") return
        switchViewedSession(
            AgySessionEntry(
                conversationId = rootConversationId,
                kind = "main",
                title = rootTitle.ifBlank { "主会话" }
            )
        )
    }

    private fun switchViewedSession(entry: AgySessionEntry) {
        if (isFinishing || isDestroyed || !isActivityStarted) return
        val targetIsMain = entry.kind == "main" ||
            (rootConversationId.isNotBlank() && entry.conversationId == rootConversationId)
        if (targetIsMain && activeSessionKind == "main") return
        if (!targetIsMain && entry.conversationId == conversationId && entry.kind == activeSessionKind) return
        if (binding.barChatSearch.visibility == View.VISIBLE) {
            closeChatSearch()
        }
        dismissActiveAuthSheet()
        runCatching { activeAliasSheet?.dismiss() }
        activeAliasSheet = null
        runCatching { activeBtwSheet?.dismiss() }
        activeBtwSheet = null
        runCatching { activeSessionFilesSheet?.dismiss() }
        activeSessionFilesSheet = null
        returnToLatestJob?.cancel()
        returnToLatestJob = null
        openRoundtableJob?.cancel()
        openRoundtableJob = null
        openingRoundtableId = ""
        bumpHistoryWindowGenAndCancelLoadOlder()
        resetFedTransientState()
        inlineVoiceComposerEditMode = false
        binding.barReturnToInlineVoice.visibility = View.GONE
        runningSendMode = io.qzz.ifly.agychat.voice.VoiceWave2Logic.RunningSendMode.QUEUE
        composerVoiceController?.onSessionSwitched()

        // Persist current session's scroll position and (for main session) unsent draft without breaking its tab binding.
        if (activeSessionKind == "main") {
            ChatSessionStore.saveDraft(warmSession, binding.etMessage.text.toString(), immediateSync = true)
            if (!isSending) {
                persistPendingImagesToWarmSession()
            }
            if (warmSession.title.isNotBlank()) {
                rootTitle = warmSession.title
            }
        }
        val curLm = binding.rvMessages.layoutManager as? LinearLayoutManager
        if (curLm != null && firstLoadDone) {
            val firstPos = curLm.findFirstVisibleItemPosition()
            warmSession.savedFirstPos = firstPos
            warmSession.savedTopOffset = curLm.findViewByPosition(firstPos)?.top ?: 0
            warmSession.savedAtBottom = !userScrolledUp
        }
        cancelInitialHttpFallback()
        initialLoadJob?.cancel()
        initialLoadJob = null
        ChatSessionStore.detach(warmSession, sessionListener)

        val nextSession: ChatSessionStore.WarmSession
        val displayTitle: String
        if (targetIsMain) {
            activeSessionKind = "main"
            activeSideTitle = ""
            conversationId = rootConversationId.ifBlank { entry.conversationId }
            rootConversationId = conversationId
            displayTitle = entry.title.ifBlank { rootTitle }.ifBlank { "主会话" }
            rootTitle = displayTitle
            val existingMain = ChatSessionStore.findExisting(conversationId, boundHostId)
            val effectiveMainPid = if (existingMain != null && existingMain.initialized) {
                existingMain.boundPid
            } else {
                rootBoundPid
            }
            boundPid = effectiveMainPid
            rootBoundPid = effectiveMainPid
            nextSession = ChatSessionStore.getOrCreate(conversationId, effectiveMainPid, displayTitle, hostId = boundHostId)
            if (effectiveMainPid > 0L && conversationId.isNotBlank()) {
                ensureMentionTabsFresh(force = false)
            }
        } else {
            activeSessionKind = entry.kind.ifBlank { "subagent" }
            val prefix = if (activeSessionKind == "btw") "/btw" else "子Agent"
            val baseName = UiFormatHelper.cleanDisplayTitle(entry.title).ifBlank { entry.conversationId.take(8) }
            displayTitle = "$prefix · $baseName"
            activeSideTitle = displayTitle
            conversationId = entry.conversationId
            boundPid = 0L
            nextSession = ChatSessionStore.getOrCreate(conversationId, 0L, displayTitle, hostId = boundHostId)
        }

        warmSession = nextSession
        runCatching { activeSessionFilesSheet?.dismiss() }
        activeSessionFilesSheet = null
        returnToLatestJob?.cancel()
        returnToLatestJob = null
        openRoundtableJob?.cancel()
        openRoundtableJob = null
        openingRoundtableId = ""
        bumpHistoryWindowGenAndCancelLoadOlder()
        updateTeamBadgeUi()
        updateHistoryWindowBanner()
        binding.tvChatTitle.text = UiFormatHelper.cleanDisplayTitle(displayTitle).ifBlank { displayTitle }
        SessionNotifier.setActiveChat(boundHostId, conversationId, boundPid)

        suppressDraftSave = true
        binding.etMessage.setText(if (activeSessionKind == "main") nextSession.draftText else "")
        binding.etMessage.setSelection(binding.etMessage.text?.length ?: 0)
        suppressDraftSave = false
        restorePendingImagesFromWarmSession()

        firstLoadDone = false
        initialLoadError = ""
        initialLoadJob?.cancel()
        initialLoadJob = null
        userScrolledUp = false
        isLoadingMore = false
        cancelPendingJump()
        runState = nextSession.runState
        mainRunState = ChatStateDecoupler.resolveMainRunState(nextSession.mainRunState, nextSession.runState)
        stateReason = nextSession.stateReason
        stateSeq = nextSession.stateSeq
        val nextNormReview = AgyJsonParser.normalizeReviewMeta(runState, nextSession.reviewKind, nextSession.reviewTargetSeq)
        reviewKind = nextNormReview.reviewKind
        reviewTargetSeq = nextNormReview.reviewTargetSeq
        pendingFocusReview = false
        reviewEntrySnapshotSeq = nextSession.authoritativeSnapshotSeq
        reviewEntryWsAlreadyLive = false
        autoFocusedReviewKey = ""
        binding.llReviewBanner.visibility = View.GONE
        hasMoreHistory = nextSession.hasMore
        floatingNavDock?.updateRealUserMessagePositions(emptyList())
        refreshFloatingNavDock()
        lastQueueRenderKey = ""
        slashDismissedText = ""
        lastSlashRenderKey = ""
        activeQuestionKey = ""
        currentPendingQuestion = null
        questionStates.clear()
        updatePendingQuestionUi(null)
        dismissActiveAuthSheet()
        dismissedAuthPromptId = ""
        awaitingOAuthReturn = false
        awaitingOAuthPaused = false
        awaitingOAuthPromptId = ""
        updatePendingAuthPromptUi(null)
        ensureSlashCatalogLoaded(forceRefresh = false)
        updateSlashSuggestions()
        adapter.rebindSessionSets(
            nextSession.expandedToolIds,
            nextSession.expandedThinkingIds,
            nextSession.expandedRoundtableMsgIds
        )
        adapter.replaceAll(emptyList(), emptyList(), hasMore = false, typing = false)

        ChatSessionStore.attach(nextSession, pageSize, sessionListener)
        if (warmSession !== nextSession) {
            // attach() synchronously consumed a pendingReplacement and already switched sessions.
            return
        }
        if (nextSession.initialized) {
            syncFromWarmSession(isIncremental = false, restoringFromCache = true)
        } else if (nextSession.hydratedFromDiskCache) {
            syncFromWarmSession(isIncremental = false, restoringFromCache = true)
            scheduleInitialHttpFallback(delayMs = 300L)
        } else {
            if (nextSession.conversationId.isNotBlank()) {
                ChatSessionStore.hydrateFromDiskCacheAsync(nextSession, HostTag(boundHostId, boundEpoch))
            }
            updateHistoryWindowBanner()
            syncChatChipsBarVisibility()
            updateModeBars()
            renderQueuePanel()
            updateChatStateOverlay()
            scheduleInitialHttpFallback()
        }
        val toastMsg = if (targetIsMain) "已切回主会话" else "已切换到 $displayTitle"
        Toast.makeText(this, toastMsg, Toast.LENGTH_SHORT).show()
    }

    private fun resolveCurrentSessionPinned(): Boolean {
        if (activeSessionKind != "main") return false
        pinnedOverride?.let { return it }
        val cached = ChatSessionStore.getCachedConversations(boundHostId) ?: return false
        val cid = rootConversationId.trim().ifBlank { conversationId.trim() }
        val pid = if (boundPid > 0L) boundPid else rootBoundPid
        val tab = cached.tabs.firstOrNull { t ->
            (cid.isNotEmpty() && t.conversationId == cid) || (pid > 0L && t.wtPid == pid)
        }
        if (tab != null) return tab.pinned
        if (cid.isNotEmpty()) {
            val conv = cached.conversations.firstOrNull { it.conversationId == cid }
            if (conv != null) return conv.pinned
        }
        return false
    }

    private fun syncSessionPinnedToCache(
        hostId: String,
        cid: String,
        pid: Long,
        pinned: Boolean,
        pinnedAt: Long
    ) {
        val cached = ChatSessionStore.getCachedConversations(hostId) ?: return
        val effPinnedAt = if (pinned) pinnedAt else 0L
        var changed = false
        val nextTabs = cached.tabs.map { t ->
            val match = (cid.isNotEmpty() && t.conversationId == cid) || (pid > 0L && t.wtPid == pid)
            if (match && (t.pinned != pinned || t.pinnedAt != effPinnedAt)) {
                changed = true
                t.copy(pinned = pinned, pinnedAt = effPinnedAt)
            } else {
                t
            }
        }
        val nextConvs = cached.conversations.map { c ->
            val match = cid.isNotEmpty() && c.conversationId == cid
            if (match && (c.pinned != pinned || c.pinnedAt != effPinnedAt)) {
                changed = true
                c.copy(pinned = pinned, pinnedAt = effPinnedAt)
            } else {
                c
            }
        }
        if (changed) {
            ChatSessionStore.putCachedConversations(hostId, cached.copy(tabs = nextTabs, conversations = nextConvs))
        }
    }

    private fun toggleCurrentSessionPin() {
        if (isFinishing || isDestroyed || activeSessionKind != "main" || isPinToggling) return
        val cid = rootConversationId.trim().ifBlank { conversationId.trim() }
        val pid = if (boundPid > 0L) boundPid else rootBoundPid
        if (cid.isEmpty() && pid <= 0L) return
        val nextPin = !resolveCurrentSessionPinned()
        val reqTag = HostTag(boundHostId, boundEpoch)
        val mySeq = ++pinToggleSeq
        isPinToggling = true
        scope.launch {
            try {
                val (pinned, pinnedAt) = withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.setSessionPinned(cid, pid, nextPin, reqTag)
                }
                if (isFinishing || isDestroyed ||
                    AgyChatApp.instance.getActiveHostId() != reqTag.hostId ||
                    AgyChatApp.instance.currentHostEpoch() != reqTag.epoch
                ) return@launch
                syncSessionPinnedToCache(reqTag.hostId, cid, pid, pinned, pinnedAt)
                val curCid = rootConversationId.trim().ifBlank { conversationId.trim() }
                val curPid = if (boundPid > 0L) boundPid else rootBoundPid
                val sameSession = (cid.isNotEmpty() && curCid == cid) || (cid.isEmpty() && pid > 0L && curPid == pid)
                if (sameSession && activeSessionKind == "main") {
                    pinnedOverride = pinned
                    binding.tvChatPinIcon.visibility = if (pinned) View.VISIBLE else View.GONE
                }
                Toast.makeText(this@ChatActivity, if (pinned) "已置顶对话" else "已取消置顶", Toast.LENGTH_SHORT).show()
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (!isFinishing && !isDestroyed && t !is HostSwitchingException) {
                    Toast.makeText(this@ChatActivity, "置顶失败：${t.message}", Toast.LENGTH_SHORT).show()
                }
            } finally {
                if (pinToggleSeq == mySeq) {
                    isPinToggling = false
                }
            }
        }
    }

    private fun updateChatProviderIconUi() {
        val prov = resolveCurrentCliProvider()
        val provKey = UiFormatHelper.normalizeProviderKey(prov, conversationId, boundPid)
        val iconRes = UiFormatHelper.providerIconRes(provKey, conversationId, boundPid)
        if (iconRes != 0) {
            binding.ivChatProviderIcon.setImageResource(iconRes)
            binding.ivChatProviderIcon.visibility = View.VISIBLE
        } else {
            binding.ivChatProviderIcon.setImageDrawable(null)
            binding.ivChatProviderIcon.visibility = View.GONE
        }
        binding.tvChatProviderSubTag.visibility = if (provKey == "agy-desktop") View.VISIBLE else View.GONE
        binding.tvChatPinIcon.visibility = if (activeSessionKind == "main" && resolveCurrentSessionPinned()) View.VISIBLE else View.GONE
    }

    private fun applyCompactHeaderStatePill(
        label: String,
        tone: FedUiHelper.HostStatusTone,
        clickable: Boolean = false
    ) {
        val (fg, bg, br) = FedUiHelper.resolveToneColors(this, tone)
        val ripple = if (clickable) {
            ContextCompat.getColor(this, R.color.ripple_dismiss_pill)
        } else {
            Color.TRANSPARENT
        }
        binding.tvChatStatePill.text = label
        binding.tvChatStatePill.setTextColor(fg)
        binding.tvChatStatePill.background = FedUiHelper.buildPillRippleDrawable(
            context = this,
            fillColor = bg,
            strokeColor = br,
            rippleColor = ripple,
            cornerRadiusDp = 999f
        )
        binding.tvChatStatePill.visibility = View.VISIBLE
    }

    private fun applyHeaderCtxBadge() {
        val ctx = warmSession.contextStats
        if (ctx != null && ctx.contextUsed > 0 && ctx.contextLimit > 0) {
            val pct = ctx.contextPercent.coerceIn(0.0, 100.0)
            val fg = MonitorSheetHelper.resolveContextColor(this, pct)
            val bg = ContextCompat.getColor(this, R.color.bg_badge)
            val br = ContextCompat.getColor(this, R.color.border_subtle)
            val ripple = ContextCompat.getColor(this, R.color.ripple_alias_chip)
            binding.tvChatCtxBadge.text = String.format(Locale.US, "Ctx %.0f%%", pct)
            binding.tvChatCtxBadge.setTextColor(fg)
            binding.tvChatCtxBadge.background = FedUiHelper.buildPillRippleDrawable(
                context = this,
                fillColor = bg,
                strokeColor = br,
                rippleColor = ripple,
                cornerRadiusDp = 999f
            )
            binding.tvChatCtxBadge.visibility = View.VISIBLE
        } else {
            binding.tvChatCtxBadge.visibility = View.GONE
        }
    }

    private fun updateModeBars() {
        updateVoiceCallButtonVisibility(refreshGlobalBanner = true)
        if (::selectionController.isInitialized) {
            selectionController.refreshCanQuote()
        }
        val isSide = activeSessionKind != "main"
        val online = !isSide && boundPid > 0L
        val isAStudio = isCurrentAStudioSession()
        updateChatProviderIconUi()
        binding.btnChatTerminal.visibility = if (isAStudio) View.GONE else View.VISIBLE
        binding.barSideSession.visibility = if (isSide) View.VISIBLE else View.GONE
        if (isSide) {
            binding.tvSideSessionHint.text = when {
                activeSessionKind == "btw" -> "正在查看 /btw 旁路对话（只读）"
                runState == "running" -> "正在查看子 Agent（实时同步中）"
                else -> "正在查看子 Agent（只读）"
            }
        }
        binding.barInput.visibility = if (online) View.VISIBLE else View.GONE
        adapter.setCanQuote(online)
        renderQuotePreview()
        renderPendingImagesPanel()
        binding.barResume.visibility = if (!isSide && !online && conversationId.isNotBlank()) View.VISIBLE else View.GONE
        if (binding.barResume.visibility == View.VISIBLE) {
            refreshResumeBarUi()
        }

        val activeTasksForDedup = resolveActiveTasksForHeader()
        val activeTimersForDedup = resolveActiveTimersForHeader()
        val telemetry = MonitorSheetHelper.formatCompactSubtitleTelemetry(
            ctx = warmSession.contextStats,
            runningTasks = if (activeTasksForDedup.isNotEmpty()) 0 else warmSession.runningTasksCount,
            runningSubagents = warmSession.runningSubagentsCount,
            includeCtx = false
        )
        val wsDisconnected = !warmSession.wsConnected && warmSession.lastConnStatusText.isNotBlank()
        val hasRunningSubagents = !isSide && warmSession.runningSubagentsCount > 0
        val hasRunningTasks = !isSide && warmSession.runningTasksCount > 0
        val hasActiveBackground = hasRunningSubagents || hasRunningTasks
        val hasActiveAuth = currentAuthPrompt != null || warmSession.pendingAuthPrompt != null
        val canDismissState = !wsDisconnected && !isSide && online &&
            SessionStateHelper.canDismiss(runState, stateReason, hasPendingAuthPrompt = hasActiveAuth)
        val dismissKey = currentDismissStateLockKey()
        val dismissBusy = dismissKey.isNotEmpty() && dismissKey in dismissingStateKeys

        val effReviewKind = currentEffectiveReviewKind()
        val reviewBannerSpec = if (wsDisconnected) {
            SessionStateHelper.ReviewBannerSpec(visible = false)
        } else {
            SessionStateHelper.buildReviewBannerSpec(
                isSide = isSide,
                runState = runState,
                reviewKind = effReviewKind,
                online = online,
                isAStudio = isAStudio,
                canDismiss = canDismissState,
                authCardVisible = binding.cardPendingAuthPrompt.visibility == View.VISIBLE,
                questionCardVisible = binding.cardPendingQuestion.visibility == View.VISIBLE
            )
        }
        applyReviewBannerUi(reviewBannerSpec, dismissBusy)

        val showHeaderDismiss = canDismissState && !(reviewBannerSpec.visible && reviewBannerSpec.showDismiss)
        binding.btnChatDismissState.visibility = if (showHeaderDismiss) View.VISIBLE else View.GONE
        if (showHeaderDismiss) {
            binding.btnChatDismissState.isEnabled = !dismissBusy
            binding.btnChatDismissState.alpha = if (dismissBusy) 0.55f else 1f
            binding.btnChatDismissState.text = if (dismissBusy) "处理中" else "标为空闲"
        }

        val isAttentionState = !isSide &&
            (runState == SessionStateHelper.STATE_NEEDS_REVIEW || runState == SessionStateHelper.STATE_ERROR)
        val isWaitingState = !isSide && online && runState == SessionStateHelper.STATE_WAITING && !hasActiveBackground
        val isHeaderRunning = !wsDisconnected && !isAttentionState &&
            (online || isSide || hasActiveBackground) &&
            (runState == SessionStateHelper.STATE_RUNNING || hasActiveBackground)
        val isHeaderIdleOnline = !wsDisconnected && !isSide && online && !isAttentionState && !isWaitingState && !isHeaderRunning

        val effReason = stateReason.trim().let { r ->
            when {
                activeTimersForDedup.isNotEmpty() && r.contains("定时等待") -> ""
                activeTasksForDedup.isNotEmpty() && r.contains("后台任务") -> ""
                else -> r
            }
        }
        val statePillLabel = when {
            wsDisconnected -> "重连中"
            isSide && activeSessionKind == "btw" -> "/btw 旁路"
            isSide && runState == SessionStateHelper.STATE_RUNNING -> "子Agent 运行"
            isSide -> "子Agent 只读"
            runState == SessionStateHelper.STATE_NEEDS_REVIEW -> SessionStateHelper.label(runState)
            runState == SessionStateHelper.STATE_ERROR -> SessionStateHelper.label(runState)
            !online && hasActiveBackground -> "后台运行中"
            !online -> "历史只读"
            isHeaderRunning -> "运行中"
            isWaitingState -> "等待中"
            else -> "空闲"
        }
        val statePillTone = when {
            wsDisconnected -> FedUiHelper.HostStatusTone.AMBER
            !isSide && runState == SessionStateHelper.STATE_NEEDS_REVIEW -> FedUiHelper.HostStatusTone.AMBER
            !isSide && runState == SessionStateHelper.STATE_ERROR -> FedUiHelper.HostStatusTone.RED
            isHeaderRunning -> FedUiHelper.HostStatusTone.BLUE
            isWaitingState -> FedUiHelper.HostStatusTone.BLUE
            isHeaderIdleOnline -> FedUiHelper.HostStatusTone.GREEN
            else -> FedUiHelper.HostStatusTone.MUTED
        }
        val statePillClickable = !isSide && !wsDisconnected && runState == SessionStateHelper.STATE_NEEDS_REVIEW
        applyCompactHeaderStatePill(statePillLabel, statePillTone, clickable = statePillClickable)
        updateStatePillClickBinding(clickable = statePillClickable)
        if (isWaitingState && !wsDisconnected) {
            val indigoFg = ContextCompat.getColor(this, R.color.status_indigo_text)
            val indigoBg = ContextCompat.getColor(this, R.color.bg_state_bar_waiting)
            val indigoBr = ContextCompat.getColor(this, R.color.border_state_bar_waiting)
            binding.tvChatStatePill.setTextColor(indigoFg)
            binding.tvChatStatePill.background = FedUiHelper.buildPillRippleDrawable(
                this, indigoBg, indigoBr, Color.TRANSPARENT, cornerRadiusDp = 999f
            )
        }
        applyHeaderCtxBadge()

        val sessionCwd = warmSession.contextStats?.cwd.orEmpty().ifBlank {
            val tabs = ChatSessionStore.getCachedConversations(boundHostId)?.tabs.orEmpty()
            val cid = rootConversationId.ifBlank { conversationId }.trim()
            tabs.firstOrNull { (cid.isNotEmpty() && it.conversationId == cid) || (boundPid > 0L && it.wtPid == boundPid) }?.cwd.orEmpty()
        }
        val subMetaParts = mutableListOf<String>()
        if (wsDisconnected) {
            subMetaParts.add(warmSession.lastConnStatusText)
        } else if (isSide) {
            subMetaParts.add("点击标题切换会话")
        } else {
            if (effReason.isNotEmpty()) subMetaParts.add(effReason)
            if (telemetry.isNotBlank()) subMetaParts.add(telemetry)
            if (sessionCwd.isNotBlank()) {
                subMetaParts.add(UiFormatHelper.middleTruncatePath(sessionCwd, 28))
            } else if (!online && subMetaParts.isEmpty()) {
                subMetaParts.add("点击下方恢复终端")
            }
        }
        val displaySubtitle = subMetaParts.joinToString(" · ")
        binding.tvChatSubtitle.text = displaySubtitle
        binding.tvChatSubtitle.setTextColor(
            ContextCompat.getColor(
                this,
                when {
                    wsDisconnected -> R.color.status_amber_text
                    !isSide && runState == SessionStateHelper.STATE_NEEDS_REVIEW -> R.color.status_amber_text
                    !isSide && runState == SessionStateHelper.STATE_ERROR -> R.color.status_red_text
                    isWaitingState -> R.color.status_indigo_text
                    isHeaderRunning -> R.color.accent_blue_text
                    else -> R.color.text_secondary
                }
            )
        )
        updateMonitorIndicator(warmSession.runningTasksCount, warmSession.runningSubagentsCount)
        updateTeamBadgeUi()
        updateActionButton()
    }

    private fun currentDismissStateLockKey(): String {
        val cid = conversationId.trim()
        return when {
            cid.isNotEmpty() -> "$boundHostId::cid:$cid"
            boundPid > 0L -> "$boundHostId::pid:$boundPid"
            else -> ""
        }
    }

    private fun dismissCurrentSessionState() {
        if (isFinishing || isDestroyed || activeSessionKind != "main" || boundPid <= 0L) return
        val hasActiveAuth = currentAuthPrompt != null || warmSession.pendingAuthPrompt != null
        if (!SessionStateHelper.canDismiss(runState, stateReason, hasPendingAuthPrompt = hasActiveAuth)) return
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) return

        val targetSession = warmSession
        val targetConv = conversationId.trim()
        val targetPid = boundPid
        val lockKey = currentDismissStateLockKey()
        if (lockKey.isEmpty() || !dismissingStateKeys.add(lockKey)) return

        val effectiveSeq = stateSeq.takeIf { it > 0L } ?: (targetSession.items.lastOrNull()?.seq?.toLong() ?: 0L)
        val reqTag = HostTag(boundHostId, boundEpoch)
        updateModeBars()
        scope.launch {
            try {
                val res = withContext(Dispatchers.IO) {
                    app.api.dismissSessionState(
                        conversationId = targetConv,
                        wtPid = targetPid,
                        seq = effectiveSeq,
                        hostTag = reqTag
                    )
                }
                if (isFinishing || isDestroyed ||
                    app.getActiveHostId() != boundHostId ||
                    app.currentHostEpoch() != boundEpoch
                ) {
                    return@launch
                }
                val nextState = res.runState.ifBlank { SessionStateHelper.STATE_IDLE }
                val nextReason = res.stateReason
                val nextSeq = if (res.stateSeq > 0L) res.stateSeq else effectiveSeq
                val nextReview = AgyJsonParser.normalizeReviewMeta(nextState, res.reviewKind, res.reviewTargetSeq)
                ChatSessionStore.syncSessionStateAcrossCaches(
                    hostId = boundHostId,
                    conversationId = targetConv,
                    wtPid = targetPid,
                    runState = nextState,
                    stateReason = nextReason,
                    stateSeq = nextSeq,
                    reviewKind = nextReview.reviewKind,
                    reviewTargetSeq = nextReview.reviewTargetSeq
                )
                SessionNotifier.syncStateFromWs(boundHostId, targetPid, targetConv, nextState)
                if (warmSession === targetSession) {
                    targetSession.runState = nextState
                    targetSession.mainRunState = nextState
                    targetSession.stateReason = nextReason
                    if (nextSeq > 0L) targetSession.stateSeq = nextSeq
                    targetSession.reviewKind = nextReview.reviewKind
                    targetSession.reviewTargetSeq = nextReview.reviewTargetSeq
                    runState = nextState
                    mainRunState = nextState
                    stateReason = nextReason
                    if (nextSeq > 0L) stateSeq = nextSeq
                    reviewKind = nextReview.reviewKind
                    reviewTargetSeq = nextReview.reviewTargetSeq
                }
                val toastMsg = if (nextState == SessionStateHelper.STATE_NEEDS_REVIEW && nextReason.isNotBlank()) {
                    "当前存在待处理的「$nextReason」，请先完成确认"
                } else {
                    "已标记为空闲"
                }
                Toast.makeText(this@ChatActivity, toastMsg, Toast.LENGTH_SHORT).show()
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (t is HostSwitchingException) return@launch
                if (!isFinishing && !isDestroyed &&
                    app.getActiveHostId() == boundHostId &&
                    app.currentHostEpoch() == boundEpoch
                ) {
                    Toast.makeText(this@ChatActivity, "标为空闲失败：${t.message ?: "网络异常"}", Toast.LENGTH_LONG).show()
                }
            } finally {
                dismissingStateKeys.remove(lockKey)
                if (!isFinishing && !isDestroyed) {
                    updateModeBars()
                }
            }
        }
    }

    private fun hideChatRunDot() {
        if (!::binding.isInitialized) return
        binding.tvChatStatePill.visibility = View.GONE
        updateStatePillClickBinding(clickable = false)
        binding.btnChatDismissState.visibility = View.GONE
        binding.llReviewBanner.visibility = View.GONE
    }

    private fun currentEffectiveReviewKind(): String {
        val hasAuth = currentAuthPrompt != null || warmSession.pendingAuthPrompt != null || warmSession.hasPendingAuth
        val hasQuestion = currentPendingQuestion != null || warmSession.pendingQuestion != null
        return SessionStateHelper.deriveReviewKind(
            runState = runState,
            reviewKind = reviewKind,
            stateReason = stateReason,
            hasPendingAuth = hasAuth,
            hasPendingQuestion = hasQuestion
        )
    }

    private fun styleReviewBannerActions() {
        if (!::binding.isInitialized) return
        val dp = resources.displayMetrics.density
        fun px(v: Int): Int = (v * dp).toInt()
        val insetV = px(7)

        fun buildActionBg(fillRes: Int, strokeRes: Int, rippleRes: Int): Drawable {
            val bgShape = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 999f * dp
                setColor(ContextCompat.getColor(this@ChatActivity, fillRes))
                setStroke(px(1).coerceAtLeast(1), ContextCompat.getColor(this@ChatActivity, strokeRes))
            }
            val mask = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 999f * dp
                setColor(Color.WHITE)
            }
            val ripple = RippleDrawable(
                ColorStateList.valueOf(ContextCompat.getColor(this@ChatActivity, rippleRes)),
                bgShape,
                mask
            )
            return InsetDrawable(ripple, 0, insetV, 0, insetV)
        }

        binding.btnReviewLocate.background = buildActionBg(
            R.color.fed_blue_bg,
            R.color.fed_blue_border,
            R.color.fed_ripple_blue
        )
        binding.btnReviewLocate.setPadding(px(12), px(10), px(12), px(10))

        binding.btnReviewTerminal.background = buildActionBg(
            R.color.fed_blue_bg,
            R.color.fed_blue_border,
            R.color.fed_ripple_blue
        )
        binding.btnReviewTerminal.setPadding(px(12), px(10), px(12), px(10))

        binding.btnReviewDismiss.background = buildActionBg(
            R.color.bg_surface,
            R.color.border_dismiss_pill,
            R.color.ripple_dismiss_pill
        )
        binding.btnReviewDismiss.setPadding(px(12), px(10), px(12), px(10))
    }

    private fun applyReviewBannerUi(spec: SessionStateHelper.ReviewBannerSpec, dismissBusy: Boolean) {
        if (!::binding.isInitialized) return
        if (!spec.visible) {
            binding.llReviewBanner.visibility = View.GONE
            return
        }
        val dp = resources.displayMetrics.density
        binding.tvReviewBannerText.text = spec.text
        binding.btnReviewLocate.visibility = if (spec.showLocate) View.VISIBLE else View.GONE
        binding.btnReviewTerminal.visibility = if (spec.showTerminal) View.VISIBLE else View.GONE
        binding.btnReviewDismiss.visibility = if (spec.showDismiss) View.VISIBLE else View.GONE
        if (spec.showDismiss) {
            binding.btnReviewDismiss.isEnabled = !dismissBusy
            binding.btnReviewDismiss.alpha = if (dismissBusy) 0.55f else 1f
            binding.btnReviewDismiss.text = if (dismissBusy) "处理中" else spec.dismissLabel.ifBlank { "标为空闲" }
        }
        val hasAnyAction = spec.showLocate || spec.showTerminal || spec.showDismiss
        binding.hsvReviewBannerActions.visibility = if (hasAnyAction) View.VISIBLE else View.GONE
        binding.llReviewBannerHeader.setPadding(
            (12 * dp).toInt(),
            (7 * dp).toInt(),
            (12 * dp).toInt(),
            if (hasAnyAction) (2 * dp).toInt() else (7 * dp).toInt()
        )
        binding.llReviewBanner.visibility = View.VISIBLE
    }

    private fun updateStatePillClickBinding(clickable: Boolean) {
        reviewStatePillClickable = clickable
        val pill = binding.tvChatStatePill
        val parentView = pill.parent as? View
        if (clickable) {
            pill.setOnClickListener { focusPendingReviewTarget(userInitiated = true) }
            pill.isClickable = true
            pill.isFocusable = true
            pill.contentDescription = "待处理，点击定位确认点"
            parentView?.post {
                if (isFinishing || isDestroyed || !reviewStatePillClickable || pill.visibility != View.VISIBLE) {
                    parentView.touchDelegate = null
                    return@post
                }
                val r = Rect()
                pill.getHitRect(r)
                if (r.isEmpty) return@post
                val dp = resources.displayMetrics.density
                val minTouchPx = (44f * dp).toInt()
                val extraV = ((minTouchPx - r.height()) / 2).coerceAtLeast(0)
                val extraL = (8f * dp).toInt()
                val extraR = (4f * dp).toInt()
                r.top = (r.top - extraV).coerceAtLeast(0)
                r.bottom += extraV
                r.left = (r.left - extraL).coerceAtLeast(0)
                var maxRight = r.right + extraR
                if (binding.tvChatSubtitle.visibility == View.VISIBLE && binding.tvChatSubtitle.left > r.right) {
                    maxRight = maxRight.coerceAtMost(binding.tvChatSubtitle.left)
                }
                r.right = maxRight
                parentView.touchDelegate = TouchDelegate(r, pill)
            }
        } else {
            pill.setOnClickListener(null)
            pill.isClickable = false
            pill.isFocusable = false
            pill.contentDescription = null
            parentView?.touchDelegate = null
        }
    }

    private fun maybeAutoFocusPendingReview() {
        if (!pendingFocusReview) return
        if (pendingJumpSeq > 0 || pendingInitialSearchQuery.isNotBlank()) {
            pendingFocusReview = false
            return
        }
        if (activeSessionKind != "main") return
        val hasAuthoritativeState = (warmSession.authoritativeSnapshotSeq > reviewEntrySnapshotSeq) ||
            reviewEntryWsAlreadyLive
        if (!hasAuthoritativeState) return
        if (runState != SessionStateHelper.STATE_NEEDS_REVIEW) {
            pendingFocusReview = false
            return
        }
        val effKind = currentEffectiveReviewKind()
        val key = SessionStateHelper.shouldAutoFocusReview(
            pendingFocusReview = pendingFocusReview,
            pendingJumpSeq = pendingJumpSeq,
            initialSearchQuery = pendingInitialSearchQuery,
            isSide = activeSessionKind != "main",
            runState = runState,
            reviewKind = effKind,
            conversationId = conversationId,
            stateSeq = stateSeq,
            lastAutoFocusedKey = autoFocusedReviewKey,
            hasAuthoritativeState = hasAuthoritativeState
        ) ?: return
        autoFocusedReviewKey = key
        pendingFocusReview = false
        val targetHostId = boundHostId
        val targetEpoch = boundEpoch
        val targetConvId = conversationId
        binding.rootChat.post {
            if (isFinishing || isDestroyed) return@post
            val app = AgyChatApp.instance
            if (app.getActiveHostId() != targetHostId ||
                app.currentHostEpoch() != targetEpoch ||
                conversationId != targetConvId
            ) {
                return@post
            }
            focusPendingReviewTarget(userInitiated = false)
        }
    }

    private fun focusPendingReviewTarget(userInitiated: Boolean) {
        if (isFinishing || isDestroyed || activeSessionKind != "main") return
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) return
        if (!userInitiated && (pendingJumpSeq > 0 || pendingInitialSearchQuery.isNotBlank())) return
        if (runState != SessionStateHelper.STATE_NEEDS_REVIEW) {
            if (userInitiated) {
                Toast.makeText(this, "当前会话暂无待处理项", Toast.LENGTH_SHORT).show()
            }
            return
        }
        val effKind = currentEffectiveReviewKind()
        if (effKind.isBlank()) {
            if (userInitiated) {
                Toast.makeText(this, "当前会话暂无待处理项", Toast.LENGTH_SHORT).show()
            }
            return
        }
        when (effKind) {
            SessionStateHelper.REVIEW_KIND_AUTH_PROMPT -> {
                when {
                    binding.cardPendingAuthPrompt.visibility == View.VISIBLE -> {
                        binding.cardPendingAuthPrompt.requestFocus()
                        pulseLocatedMessageView(binding.cardPendingAuthPrompt)
                    }
                    binding.llReviewBanner.visibility == View.VISIBLE -> {
                        pulseLocatedMessageView(binding.llReviewBanner)
                    }
                    userInitiated -> {
                        Toast.makeText(this, "请在终端中完成身份或目录确认", Toast.LENGTH_SHORT).show()
                    }
                }
            }
            SessionStateHelper.REVIEW_KIND_QUESTION -> {
                if (binding.cardPendingQuestion.visibility == View.VISIBLE) {
                    binding.cardPendingQuestion.requestFocus()
                    pulseLocatedMessageView(binding.cardPendingQuestion)
                } else {
                    val targetSeq = SessionStateHelper.resolveReviewFallbackTargetSeq(
                        reviewKind = effKind,
                        explicitTargetSeq = reviewTargetSeq,
                        items = warmSession.items
                    )
                    if (targetSeq > 0) {
                        locateReviewMessageSeq(targetSeq, userInitiated)
                    } else if (binding.llReviewBanner.visibility == View.VISIBLE) {
                        pulseLocatedMessageView(binding.llReviewBanner)
                    } else if (userInitiated) {
                        Toast.makeText(this, "暂未定位到对应问题消息", Toast.LENGTH_SHORT).show()
                    }
                }
            }
            SessionStateHelper.REVIEW_KIND_PERMISSION_HOOK -> {
                if (binding.llReviewBanner.visibility == View.VISIBLE) {
                    pulseLocatedMessageView(binding.llReviewBanner)
                }
                if (userInitiated) {
                    Toast.makeText(this, "终端正在等待权限审批，请打开终端确认", Toast.LENGTH_SHORT).show()
                }
            }
            SessionStateHelper.REVIEW_KIND_PLAN_REVIEW,
            SessionStateHelper.REVIEW_KIND_DECISION_TEXT -> {
                val targetSeq = SessionStateHelper.resolveReviewFallbackTargetSeq(
                    reviewKind = effKind,
                    explicitTargetSeq = reviewTargetSeq,
                    items = warmSession.items
                )
                if (targetSeq > 0) {
                    locateReviewMessageSeq(targetSeq, userInitiated)
                } else if (binding.llReviewBanner.visibility == View.VISIBLE) {
                    pulseLocatedMessageView(binding.llReviewBanner)
                    if (userInitiated) {
                        Toast.makeText(this, "暂未定位到对应确认消息", Toast.LENGTH_SHORT).show()
                    }
                } else if (userInitiated) {
                    Toast.makeText(this, "暂未定位到对应确认消息", Toast.LENGTH_SHORT).show()
                }
            }
        }
    }

    private fun locateReviewMessageSeq(targetSeq: Int, userInitiated: Boolean) {
        val loc = adapter.findRowBySeq(targetSeq)
        if (loc != null && loc.collapsedToolGroupKey == null) {
            val lm = binding.rvMessages.layoutManager as? LinearLayoutManager
            val vh = binding.rvMessages.findViewHolderForAdapterPosition(loc.adapterPos)
            if (lm != null && vh != null && isViewClearlyVisibleInRecycler(lm, loc.adapterPos, vh.itemView)) {
                pulseLocatedMessageView(vh.itemView)
                return
            }
        }
        jumpToMessageSeq(
            targetSeq = targetSeq,
            quiet = !userInitiated,
            invalidSeqToast = "暂未找到对应确认消息",
            notFoundToast = "暂未找到对应确认消息",
            locatingToast = "正在定位待处理消息…"
        )
    }

    private fun isViewClearlyVisibleInRecycler(
        lm: LinearLayoutManager,
        adapterPos: Int,
        itemView: View
    ): Boolean {
        val firstComplete = lm.findFirstCompletelyVisibleItemPosition()
        val lastComplete = lm.findLastCompletelyVisibleItemPosition()
        if (firstComplete != RecyclerView.NO_POSITION && adapterPos in firstComplete..lastComplete) {
            return true
        }
        val rvHeight = binding.rvMessages.height
        if (rvHeight <= 0 || itemView.height <= 0) return false
        val visibleTop = itemView.top.coerceAtLeast(0)
        val visibleBottom = itemView.bottom.coerceAtMost(rvHeight)
        val visibleH = (visibleBottom - visibleTop).coerceAtLeast(0)
        val threshold = minOf(itemView.height, rvHeight) * 0.45f
        return visibleH >= threshold && visibleH > 0
    }

    private fun resolveActiveTasksForHeader(): List<io.qzz.ifly.agychat.data.AgyTaskSummary> {
        if (activeSessionKind != "main") return emptyList()
        if (warmSession.activeTasksLoaded) return warmSession.activeTasks
        val tabs = ChatSessionStore.getCachedConversations(boundHostId)?.tabs.orEmpty()
        val tab = tabs.firstOrNull {
            (rootConversationId.isNotBlank() && it.conversationId == rootConversationId) ||
                (boundPid > 0L && it.wtPid == boundPid)
        }
        return tab?.activeTasks.orEmpty()
    }

    private fun resolveActiveTimersForHeader(): List<io.qzz.ifly.agychat.data.AgyTimerSummary> {
        if (activeSessionKind != "main") return emptyList()
        if (warmSession.activeTimersLoaded) return warmSession.activeTimers
        val tabs = ChatSessionStore.getCachedConversations(boundHostId)?.tabs.orEmpty()
        val tab = tabs.firstOrNull {
            (rootConversationId.isNotBlank() && it.conversationId == rootConversationId) ||
                (boundPid > 0L && it.wtPid == boundPid)
        }
        return tab?.activeTimers.orEmpty()
    }

    private fun showActiveTasksSheet() {
        val tasks = resolveActiveTasksForHeader()
        if (tasks.isEmpty()) {
            updateTeamBadgeUi()
            return
        }
        MonitorSheetHelper.showActiveTasksSheet(
            context = this,
            tasks = tasks,
            onOpenMonitorTasks = { openMonitorSheet(MonitorSheetHelper.TAB_TASKS) }
        )
    }

    private fun showActiveTimersSheet() {
        val timers = resolveActiveTimersForHeader()
        if (timers.isEmpty()) {
            updateTeamBadgeUi()
            return
        }
        MonitorSheetHelper.showActiveTimersSheet(
            context = this,
            timers = timers,
            onOpenMonitorTasks = { openMonitorSheet(MonitorSheetHelper.TAB_TASKS) }
        )
    }

    private fun resolveCurrentSessionRole(): SessionRoleSummary? {
        if (activeSessionKind != "main") return null
        if (::warmSession.isInitialized && (warmSession.roleSynced || warmSession.role != null)) {
            return warmSession.role
        }
        val cached = ChatSessionStore.getCachedConversations(boundHostId) ?: return null
        val cid = rootConversationId.trim()
        val pid = if (boundPid > 0L) boundPid else rootBoundPid
        if (cid.isNotEmpty() || pid > 0L) {
            val matchedTab = cached.tabs.firstOrNull { t ->
                (cid.isNotEmpty() && t.conversationId == cid) || (pid > 0L && t.wtPid == pid)
            }
            if (matchedTab != null) return matchedTab.role
        }
        if (cid.isNotEmpty()) {
            val matchedConv = cached.conversations.firstOrNull { it.conversationId == cid }
            if (matchedConv != null) return matchedConv.role
        }
        return null
    }

    private fun resolveCurrentCliProvider(): String {
        if (::warmSession.isInitialized && warmSession.provider.isNotBlank()) {
            return warmSession.provider
        }
        val cached = ChatSessionStore.getCachedConversations(boundHostId)
        val cid = rootConversationId.trim().ifBlank { conversationId.trim() }
        val pid = if (boundPid > 0L) boundPid else rootBoundPid
        if (cached != null) {
            val matchedTab = cached.tabs.firstOrNull { t ->
                (cid.isNotEmpty() && t.conversationId == cid) || (pid > 0L && t.wtPid == pid)
            }
            if (matchedTab != null) {
                val p = SlashCompletionHelper.effectiveProvider(matchedTab)
                if (p.isNotBlank()) return p
            }
            if (cid.isNotEmpty()) {
                val matchedConv = cached.conversations.firstOrNull { it.conversationId == cid }
                if (matchedConv != null && matchedConv.provider.isNotBlank()) {
                    return matchedConv.provider
                }
            }
        }
        return if (cid.contains(':')) cid.substringBefore(':').trim() else ""
    }

    private fun syncChatChipsBarVisibility() {
        if (!::binding.isInitialized) return
        if (activeSessionKind != "main") {
            binding.hsvChatChips.visibility = View.GONE
            binding.viewChatChipsFilesDivider.visibility = View.GONE
            binding.btnChatSessionFiles.visibility = View.GONE
            binding.llChatChipsBar.visibility = View.GONE
            binding.viewChatChipsBottomHairline.visibility = View.GONE
            return
        }
        val anyChipVisible = chatRoundtableChip?.visibility == View.VISIBLE ||
            binding.tvChatRoleBadge.visibility == View.VISIBLE ||
            binding.llChatAliasChip.visibility == View.VISIBLE ||
            binding.tvChatFedBadge.visibility == View.VISIBLE ||
            binding.tvChatTaskBadge.visibility == View.VISIBLE ||
            binding.tvChatTimerBadge.visibility == View.VISIBLE ||
            binding.tvChatTeamBadge.visibility == View.VISIBLE
        val showFilesPill = conversationId.isNotBlank() ||
            rootConversationId.isNotBlank() ||
            boundPid > 0L ||
            rootBoundPid > 0L
        // Keep hsvChatChips INVISIBLE (retaining weight=1 spacer) when showFilesPill is true and
        // left has 0 dynamic chips so #btnChatSessionFiles stays pinned cleanly to the RIGHT edge.
        binding.hsvChatChips.visibility = when {
            anyChipVisible -> View.VISIBLE
            showFilesPill -> View.INVISIBLE
            else -> View.GONE
        }
        binding.btnChatSessionFiles.visibility = if (showFilesPill) View.VISIBLE else View.GONE
        binding.viewChatChipsFilesDivider.visibility = if (anyChipVisible && showFilesPill) View.VISIBLE else View.GONE
        val barVis = if (anyChipVisible || showFilesPill) View.VISIBLE else View.GONE
        binding.llChatChipsBar.visibility = barVis
        binding.viewChatChipsBottomHairline.visibility = barVis
    }

    private fun styleSessionFilesAndHistoryBar() {
        if (!::binding.isInitialized) return
        val dp = resources.displayMetrics.density
        fun px(v: Int): Int = (v * dp).toInt()
        val night = ThemeHelper.isNightMode(this)

        // Row 3 right fixed pill: visual 28dp pill inside 44dp touch area (InsetDrawable + post-setPadding).
        val pillFg = Color.parseColor(if (night) "#60A5FA" else "#1D4ED8")
        val pillBg = Color.parseColor(if (night) "#243B82F6" else "#EFF6FF")
        val pillShape = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(pillBg)
        }
        val pillMask = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(Color.WHITE)
        }
        val pillRipple = RippleDrawable(
            ColorStateList.valueOf(Color.argb(40, Color.red(pillFg), Color.green(pillFg), Color.blue(pillFg))),
            pillShape,
            pillMask
        )
        binding.btnChatSessionFiles.background = InsetDrawable(pillRipple, 0, px(8), 0, px(8))
        binding.btnChatSessionFiles.setPadding(px(8), px(4), px(8), px(4))
        binding.ivChatSessionFiles.setColorFilter(pillFg)
        binding.tvChatSessionFiles.setTextColor(pillFg)

        // around_seq deep history floating bar (WCAG AA: Light #1E3A8A/#DBEAFE 8.49:1, Dark #DBEAFE/#1E3A5F 9.43:1)
        val histBg = Color.parseColor(if (night) "#1E3A5F" else "#DBEAFE")
        val histFg = Color.parseColor(if (night) "#DBEAFE" else "#1E3A8A")
        binding.barHistoryWindow.background = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 12f * dp
            setColor(histBg)
        }
        binding.tvHistoryWindowHint.setTextColor(histFg)

        val btnShape = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(Color.parseColor("#2563EB"))
        }
        val btnMask = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(Color.WHITE)
        }
        val btnRipple = RippleDrawable(
            ColorStateList.valueOf(0x33FFFFFF),
            btnShape,
            btnMask
        )
        binding.btnHistoryBackToLatest.background = InsetDrawable(btnRipple, 0, px(6), 0, px(6))
        binding.btnHistoryBackToLatest.setPadding(px(12), px(6), px(12), px(6))
    }

    private fun openSessionFilesSheet() {
        if (isFinishing || isDestroyed) return
        val isMain = activeSessionKind == "main"
        val targetConvId = if (isMain) {
            conversationId.ifBlank { rootConversationId }
        } else {
            conversationId
        }
        val targetPid = if (isMain) {
            if (boundPid > 0L) boundPid else rootBoundPid
        } else {
            0L
        }
        if (targetConvId.isBlank() && targetPid <= 0L) {
            Toast.makeText(this, "当前会话尚未就绪", Toast.LENGTH_SHORT).show()
            return
        }
        activeSessionFilesSheet = null
        activeSessionFilesSheet = SessionFilesSheetHelper.show(
            activity = this,
            hostTag = HostTag(boundHostId, boundEpoch),
            conversationId = targetConvId,
            wtPid = targetPid,
            onOpenFile = { item ->
                if (CodeHighlighter.isAudio(item.name)) {
                    runCatching { activeSessionFilesSheet?.dismiss() }
                    Toast.makeText(this, "正在播放音频：${item.name}", Toast.LENGTH_SHORT).show()
                }
                confirmAndDownloadFile(
                    remotePath = item.path,
                    messageCreatedAtMs = item.mtimeMs.takeIf { it > 0L },
                    knownMtimeMs = item.mtimeMs,
                    knownSizeBytes = item.sizeBytes
                )
            },
            onOpenImageGallery = { item, galleryPaths ->
                openInAppPreviewRemote(
                    remotePath = item.path,
                    fileName = item.name,
                    galleryRemotePaths = galleryPaths,
                    knownMtimeMs = item.mtimeMs,
                    knownSizeBytes = item.sizeBytes
                )
            },
            onLocateMessage = { seq ->
                jumpToMessageSeq(seq)
            }
        )
    }

    private fun setHistoryBackButtonLoading(loading: Boolean, isRetry: Boolean = false) {
        if (!::binding.isInitialized) return
        binding.btnHistoryBackToLatest.isEnabled = !loading
        binding.btnHistoryBackToLatest.alpha = if (loading) 0.72f else 1f
        binding.btnHistoryBackToLatest.text = when {
            loading -> "返回中…"
            isRetry -> "重试同步"
            else -> "回到最新"
        }
    }

    private fun updateHistoryWindowBanner() {
        if (!::binding.isInitialized || !::warmSession.isInitialized) return
        val st = SessionFilesLogic.resolveHistoryWindowBanner(
            windowMode = warmSession.historyWindowMode,
            anchorSeq = warmSession.historyAnchorSeq,
            hasMoreNewer = warmSession.historyHasMoreNewer
        )
        val loading = returnToLatestJob?.isActive == true
        when {
            st.visible -> {
                binding.tvHistoryWindowHint.text = st.label
                setHistoryBackButtonLoading(loading, isRetry = false)
                binding.barHistoryWindow.visibility = View.VISIBLE
            }
            warmSession.baselineStaleAfterHistoryExit && !loading -> {
                binding.tvHistoryWindowHint.text = "最新消息同步中断，请重试回到最新"
                setHistoryBackButtonLoading(false, isRetry = true)
                binding.barHistoryWindow.visibility = View.VISIBLE
            }
            else -> {
                setHistoryBackButtonLoading(false, isRetry = false)
                binding.barHistoryWindow.visibility = View.GONE
            }
        }
    }

    /**
     * Immediately exits deep-history mode before sending any new prompt (text/image/steer/slash/voice/retry)
     * so optimistic bubbles are never calibrated against stale historical seqs and WS/HTTP resumes tail seamlessly.
     */
    private fun exitDeepHistoryForSendIfNeeded() {
        if (!::warmSession.isInitialized) return
        if (!ChatSessionStore.isViewingDeepHistory(warmSession)) return
        bumpHistoryWindowGenAndCancelLoadOlder()
        ChatSessionStore.exitAroundSeqWindow(warmSession, null)
        userScrolledUp = false
        returnToLatestFromHistoryWindow(silent = true)
        updateHistoryWindowBanner()
    }

    private fun returnToLatestFromHistoryWindow(silent: Boolean) {
        if (!::warmSession.isInitialized) return
        if (!silent && returnToLatestJob?.isActive == true) return
        val targetSession = warmSession
        val isMain = activeSessionKind == "main"
        val targetConv = if (isMain) conversationId.ifBlank { rootConversationId } else conversationId
        val targetPid = if (isMain) boundPid else 0L
        val reqTag = HostTag(boundHostId, boundEpoch)
        cancelPendingJump()
        bumpHistoryWindowGenAndCancelLoadOlder()
        returnToLatestJob?.cancel()
        if (targetConv.isBlank() && targetPid <= 0L) {
            ChatSessionStore.exitAroundSeqWindow(targetSession, null)
            updateHistoryWindowBanner()
            return
        }
        if (!silent) {
            setHistoryBackButtonLoading(true)
        }
        val myJob = scope.launch {
            try {
                val maxAttempts = if (silent) 3 else 1
                var lastErr: Throwable? = null
                var tailSnap: ChatSnapshot? = null
                for (attempt in 1..maxAttempts) {
                    try {
                        tailSnap = withContext(Dispatchers.IO) {
                            AgyChatApp.instance.api.fetchChat(
                                conversationId = targetConv,
                                wtPid = targetPid,
                                limit = pageSize,
                                beforeSeq = 0,
                                hostTag = reqTag
                            )
                        }
                        break
                    } catch (ce: CancellationException) {
                        throw ce
                    } catch (hse: HostSwitchingException) {
                        return@launch
                    } catch (t: Throwable) {
                        lastErr = t
                        if (attempt < maxAttempts) {
                            delay(if (attempt == 1) 1200L else 2500L)
                            if (isFinishing || isDestroyed || warmSession !== targetSession ||
                                AgyChatApp.instance.currentHostEpoch() != boundEpoch
                            ) return@launch
                        }
                    }
                }
                if (isFinishing || isDestroyed || warmSession !== targetSession ||
                    AgyChatApp.instance.currentHostEpoch() != boundEpoch
                ) return@launch
                if (tailSnap != null) {
                    bumpHistoryWindowGenAndCancelLoadOlder()
                    userScrolledUp = false
                    ChatSessionStore.exitAroundSeqWindow(targetSession, tailSnap)
                    scrollToBottom()
                } else if (lastErr != null) {
                    val hint = if (silent) {
                        "同步最新消息失败，请点击浮条重试"
                    } else {
                        "回到最新失败：${lastErr.message?.take(60) ?: "网络异常"}"
                    }
                    Toast.makeText(this@ChatActivity, hint, Toast.LENGTH_SHORT).show()
                }
            } catch (ce: CancellationException) {
                throw ce
            } finally {
                if (returnToLatestJob === coroutineContext[Job]) {
                    returnToLatestJob = null
                }
                if (!isFinishing && !isDestroyed && warmSession === targetSession) {
                    updateHistoryWindowBanner()
                }
            }
        }
        returnToLatestJob = myJob
    }

    private fun updateRoleBadgeUi() {
        if (!::binding.isInitialized) return
        if (activeSessionKind != "main") {
            binding.tvChatRoleBadge.visibility = View.GONE
            syncChatChipsBarVisibility()
            return
        }
        val role = resolveCurrentSessionRole()
        if (role != null) {
            binding.tvChatRoleBadge.visibility = View.VISIBLE
            UiFormatHelper.applyRoleBadge(binding.tvChatRoleBadge, role)
        } else {
            binding.tvChatRoleBadge.visibility = View.GONE
        }
        syncChatChipsBarVisibility()
    }

    private fun openSessionRoleSheet() {
        if (isFinishing || isDestroyed || activeSessionKind != "main") return
        val targetConvId = rootConversationId.ifBlank { conversationId }
        val targetPid = if (boundPid > 0L) boundPid else rootBoundPid
        if (targetConvId.isBlank() && targetPid <= 0L) {
            Toast.makeText(this, "当前会话尚未就绪，暂无法设置角色", Toast.LENGTH_SHORT).show()
            return
        }
        val displayTitle = rootTitle.ifBlank { binding.tvChatTitle.text?.toString().orEmpty() }
        val cliProvider = resolveCurrentCliProvider()
        val existingRole = resolveCurrentSessionRole()
        activeRoleSheet = null
        activeRoleSheet = SessionRoleSheetHelper.show(
            activity = this,
            scope = scope,
            conversationId = targetConvId,
            wtPid = targetPid,
            sessionTitle = displayTitle,
            cliProvider = cliProvider,
            currentRole = existingRole,
            onRoleSaved = { newRole ->
                if (isFinishing || isDestroyed) return@show
                if (::warmSession.isInitialized) {
                    warmSession.role = newRole
                    warmSession.roleSynced = true
                }
                updateRoleBadgeUi()
            }
        )
    }

    private fun resolveCurrentSessionAlias(): String {
        if (activeSessionKind != "main") return ""
        if (::warmSession.isInitialized && (warmSession.aliasSynced || warmSession.alias.isNotBlank())) {
            return warmSession.alias.trim()
        }
        val cached = ChatSessionStore.getCachedConversations(boundHostId) ?: return ""
        val cid = rootConversationId.trim().ifBlank { conversationId.trim() }
        val pid = if (boundPid > 0L) boundPid else rootBoundPid
        if (cid.isNotEmpty() || pid > 0L) {
            val matchedTab = cached.tabs.firstOrNull { t ->
                (cid.isNotEmpty() && t.conversationId == cid) || (pid > 0L && t.wtPid == pid)
            }
            if (matchedTab != null) return matchedTab.alias.trim()
        }
        if (cid.isNotEmpty()) {
            val matchedConv = cached.conversations.firstOrNull { it.conversationId == cid }
            if (matchedConv != null) return matchedConv.alias.trim()
        }
        return ""
    }

    private fun updateAliasBadgeUi() {
        if (!::binding.isInitialized) return
        if (activeSessionKind != "main") {
            binding.llChatAliasChip.visibility = View.GONE
            syncChatChipsBarVisibility()
            return
        }
        val alias = resolveCurrentSessionAlias()
        val shortCode = UiFormatHelper.shortSessionCode(rootConversationId.ifBlank { conversationId })
        UiFormatHelper.applyAliasCompoundChip(
            container = binding.llChatAliasChip,
            tvAlias = binding.tvChatAliasBadge,
            divider = binding.viewChatAliasDivider,
            tvShortCode = binding.tvChatShortCode,
            alias = alias,
            shortCode = shortCode
        )
        syncChatChipsBarVisibility()
    }

    private fun resolveCurrentRoundtableState(): TabRoundtableState {
        if (activeSessionKind != "main") return TabRoundtableState(inRoundtable = false)
        if (::warmSession.isInitialized && (warmSession.roundtableStateSynced || (warmSession.inRoundtable && warmSession.activeRoundtableId.isNotBlank()))) {
            val active = warmSession.inRoundtable && warmSession.activeRoundtableId.isNotBlank()
            return TabRoundtableState(
                inRoundtable = active,
                activeRoundtableId = if (active) warmSession.activeRoundtableId else "",
                activeRoundtableCount = if (active) warmSession.activeRoundtableCount.coerceAtLeast(1) else 0,
                roundtableTopic = if (active) warmSession.roundtableTopic else "",
                roundtableRound = if (active) warmSession.roundtableRound else 0,
                roundtableMaxRounds = if (active) warmSession.roundtableMaxRounds else 0,
                roundtablePhase = if (active) warmSession.roundtablePhase else "",
                roundtableSeatState = if (active) warmSession.roundtableSeatState else ""
            )
        }
        val cached = ChatSessionStore.getCachedConversations(boundHostId) ?: return TabRoundtableState(inRoundtable = false)
        val cid = rootConversationId.trim().ifBlank { conversationId.trim() }
        val pid = if (boundPid > 0L) boundPid else rootBoundPid
        if (cid.isNotEmpty() || pid > 0L) {
            val matchedTab = cached.tabs.firstOrNull { t ->
                (cid.isNotEmpty() && t.conversationId == cid) || (pid > 0L && t.wtPid == pid)
            }
            if (matchedTab != null) return matchedTab.roundtableState()
        }
        if (cid.isNotEmpty()) {
            val matchedConv = cached.conversations.firstOrNull { it.conversationId == cid }
            if (matchedConv != null) return matchedConv.roundtableState()
        }
        return TabRoundtableState(inRoundtable = false)
    }

    private fun ensureChatRoundtableChip(): TextView? {
        chatRoundtableChip?.let { return it }
        if (!::binding.isInitialized) return null
        val chipsRow = binding.hsvChatChips.getChildAt(0) as? LinearLayout ?: return null
        val dp = resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(this)
        val fgColor = Color.parseColor(if (night) "#A5B4FC" else "#4338CA")
        val bgColor = Color.parseColor(if (night) "#1E1B4B" else "#EEF2FF")
        val borderColor = Color.parseColor(if (night) "#4338CA" else "#C7D2FE")
        val rippleColor = Color.argb(if (night) 48 else 32, Color.red(fgColor), Color.green(fgColor), Color.blue(fgColor))
        val pillShape = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(bgColor)
            setStroke((1 * dp).toInt().coerceAtLeast(1), borderColor)
        }
        val pillMask = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(Color.WHITE)
        }
        val pillRipple = RippleDrawable(ColorStateList.valueOf(rippleColor), pillShape, pillMask)
        val insetV = (10 * dp).toInt()
        val tv = TextView(this).apply {
            textSize = 10.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(fgColor)
            includeFontPadding = false
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (44 * dp).toInt()
            // InsetDrawable before setPadding preserves 44dp touch target without inflating Row 3 height
            background = InsetDrawable(pillRipple, 0, insetV, 0, insetV)
            setPadding((8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt())
            isClickable = true
            isFocusable = true
            visibility = View.GONE
            UiFormatHelper.applyTintedChipStartIcon(
                this,
                R.drawable.ic_roundtable,
                fgColor,
                sizeDp = 12f,
                gapDp = 4f
            )
        }
        chipsRow.addView(
            tv,
            0,
            LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            ).apply {
                marginEnd = (6 * dp).toInt()
            }
        )
        chatRoundtableChip = tv
        return tv
    }

    private fun updateRoundtableChipUi() {
        if (!::binding.isInitialized) return
        val rtState = resolveCurrentRoundtableState()
        if (!rtState.inRoundtable || rtState.activeRoundtableId.isBlank()) {
            chatRoundtableChip?.visibility = View.GONE
            return
        }
        val chip = ensureChatRoundtableChip() ?: return
        val roundPart = if (rtState.roundtableRound > 0) {
            val maxR = rtState.roundtableMaxRounds.coerceAtLeast(rtState.roundtableRound)
            "第 ${rtState.roundtableRound}/$maxR 轮"
        } else {
            "回圆桌"
        }
        val extraPart = if (rtState.activeRoundtableCount > 1) " +${rtState.activeRoundtableCount - 1}" else ""
        chip.text = "会议中 · $roundPart$extraPart ›"
        val cleanTopic = AgentProtocolParser.sanitizeRoundtableText(rtState.roundtableTopic)
        chip.contentDescription = if (cleanTopic.isNotBlank()) {
            "当前会话正在参与圆桌会议「$cleanTopic」，点击进入圆桌"
        } else {
            "当前会话正在参与圆桌会议，点击进入圆桌"
        }
        val targetRtId = rtState.activeRoundtableId
        chip.setOnClickListener { openRoundtableRoomById(targetRtId) }
        chip.visibility = View.VISIBLE
    }

    private fun applyAdoptedRoundtableConsensus(text: String) {
        if (isFinishing || isDestroyed) return
        val clean = AgentProtocolParser.sanitizeRoundtableText(text).ifBlank { text.trim() }
        if (clean.isBlank()) return
        val canFillInput = activeSessionKind == "main" &&
            (boundPid > 0L || isCurrentAStudioSession()) &&
            ::binding.isInitialized &&
            binding.etMessage.isEnabled
        if (canFillInput) {
            binding.etMessage.setText(clean)
            binding.etMessage.setSelection(clean.length)
            binding.etMessage.requestFocus()
            Toast.makeText(this, "已将圆桌共识填入输入框", Toast.LENGTH_SHORT).show()
        } else {
            copyToClipboard(clean)
            Toast.makeText(this, "当前会话不可直接输入，已复制圆桌共识到剪贴板", Toast.LENGTH_SHORT).show()
        }
    }

    private fun openRoundtableRoomById(roundtableId: String, onNotFoundFallback: (() -> Unit)? = null) {
        if (isFinishing || isDestroyed) return
        val rtId = roundtableId.trim()
        if (rtId.isEmpty()) {
            Toast.makeText(this, "未找到关联的圆桌记录", Toast.LENGTH_SHORT).show()
            onNotFoundFallback?.invoke()
            return
        }
        if (openingRoundtableId == rtId && openRoundtableJob?.isActive == true) return
        val app = AgyChatApp.instance
        if (app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) return
        val reqTag = HostTag(boundHostId, boundEpoch)
        openingRoundtableId = rtId
        openRoundtableJob?.cancel()
        openRoundtableJob = scope.launch {
            try {
                val record = withContext(Dispatchers.IO) {
                    app.api.getRoundtable(rtId, hostTag = reqTag)
                }
                if (isFinishing || isDestroyed ||
                    app.getActiveHostId() != reqTag.hostId ||
                    app.currentHostEpoch() != reqTag.epoch
                ) {
                    return@launch
                }
                Wave3RoundtableSheetHelper.showRoundtableRoomSheet(
                    activity = this@ChatActivity,
                    scope = scope,
                    initial = record,
                    onAdoptConsensus = { consensusText -> applyAdoptedRoundtableConsensus(consensusText) }
                )
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (t is HostSwitchingException) return@launch
                if (isFinishing || isDestroyed ||
                    app.getActiveHostId() != reqTag.hostId ||
                    app.currentHostEpoch() != reqTag.epoch
                ) {
                    return@launch
                }
                val errMsg = t.message.orEmpty()
                val isNotFound = errMsg.contains("404") ||
                    errMsg.contains("not found", ignoreCase = true) ||
                    errMsg.contains("不存在")
                if (isNotFound) {
                    Toast.makeText(this@ChatActivity, "该圆桌记录已归档或不存在，已在当前会话展开内容", Toast.LENGTH_SHORT).show()
                    onNotFoundFallback?.invoke()
                } else {
                    Toast.makeText(this@ChatActivity, "打开圆桌失败：${errMsg.ifBlank { "网络异常" }}", Toast.LENGTH_SHORT).show()
                }
            } finally {
                if (openingRoundtableId == rtId) {
                    openingRoundtableId = ""
                }
            }
        }
    }

    private fun updateTeamBadgeUi() {
        if (!::binding.isInitialized) return
        updateRoleBadgeUi()
        updateAliasBadgeUi()
        if (activeSessionKind != "main") {
            currentTeamInfo = null
            chatRoundtableChip?.visibility = View.GONE
            binding.tvChatFedBadge.visibility = View.GONE
            binding.llFedTurnBanner.visibility = View.GONE
            binding.tvChatTaskBadge.visibility = View.GONE
            binding.tvChatTimerBadge.visibility = View.GONE
            binding.tvChatTeamBadge.visibility = View.GONE
            syncChatChipsBarVisibility()
            syncHeaderBadgeTicker(false)
            return
        }
        updateRoundtableChipUi()
        updateFedHeaderUi()
        val activeTasks = resolveActiveTasksForHeader()
        if (activeTasks.isNotEmpty()) {
            binding.tvChatTaskBadge.visibility = View.VISIBLE
            UiFormatHelper.applyTaskBadge(binding.tvChatTaskBadge, activeTasks, verbose = true)
        } else {
            binding.tvChatTaskBadge.visibility = View.GONE
        }
        val activeTimers = resolveActiveTimersForHeader()
        if (activeTimers.isNotEmpty()) {
            binding.tvChatTimerBadge.visibility = View.VISIBLE
            UiFormatHelper.applyTimerBadge(binding.tvChatTimerBadge, activeTimers, verbose = true)
        } else {
            binding.tvChatTimerBadge.visibility = View.GONE
        }
        val tabs = ChatSessionStore.getCachedConversations(boundHostId)?.tabs.orEmpty()
        val activeTab = if (boundPid > 0L && rootConversationId.isNotBlank()) {
            tabs.firstOrNull { tab -> tab.conversationId == rootConversationId }
        } else null
        val team = if (::warmSession.isInitialized && warmSession.teamSynced) {
            warmSession.team
        } else {
            activeTab?.team
        }
        if (team != null && team.memberCount >= 2) {
            currentTeamInfo = team
            binding.tvChatTeamBadge.visibility = View.VISIBLE
            UiFormatHelper.applyTeamBadge(binding.tvChatTeamBadge, team, verbose = true, activeTabs = tabs)
        } else {
            currentTeamInfo = null
            binding.tvChatTeamBadge.visibility = View.GONE
        }
        syncChatChipsBarVisibility()
        val hasFedDynamic = (resolveCurrentFedExposure()?.active == true) || (resolveCurrentActiveFedTurn() != null)
        syncHeaderBadgeTicker(activeTasks.isNotEmpty() || activeTimers.isNotEmpty() || hasFedDynamic)
    }

    private fun syncHeaderBadgeTicker(hasDynamic: Boolean) {
        if (isActivityStarted && activeSessionKind == "main" && hasDynamic) {
            if (headerBadgeTickerJob?.isActive == true) return
            headerBadgeTickerJob = scope.launch {
                while (isActive) {
                    delay(1000L)
                    if (!isActivityStarted || activeSessionKind != "main" || !::binding.isInitialized) break
                    val tasks = resolveActiveTasksForHeader()
                    val timers = resolveActiveTimersForHeader()
                    val fedExp = resolveCurrentFedExposure()
                    val fedTurn = resolveCurrentActiveFedTurn()
                    if (tasks.isEmpty() && timers.isEmpty() && (fedExp == null || !fedExp.active) && fedTurn == null) break
                    val nowMs = System.currentTimeMillis()
                    if (tasks.isNotEmpty() && binding.tvChatTaskBadge.visibility == View.VISIBLE) {
                        val primary = tasks[0]
                        val (icon, label) = UiFormatHelper.taskKindIconAndLabel(primary.kind, primary.label)
                        val elapsed = UiFormatHelper.formatTaskElapsed(primary.startedAt, nowMs)
                        val cntSuffix = if (tasks.size > 1) " ×${tasks.size}" else ""
                        val next = buildString {
                            if (icon.isNotEmpty()) append("$icon ")
                            append(label)
                            if (primary.stage.isNotBlank()) append(" · ${primary.stage}")
                            if (elapsed.isNotBlank()) append(" · $elapsed")
                            append(cntSuffix)
                            append(" ▾")
                        }
                        if (binding.tvChatTaskBadge.text.toString() != next) binding.tvChatTaskBadge.text = next
                    }
                    if (timers.isNotEmpty() && binding.tvChatTimerBadge.visibility == View.VISIBLE) {
                        val primary = timers[0]
                        val cd = UiFormatHelper.formatTimerCountdown(primary, nowMs)
                        val cntSuffix = if (timers.size > 1) " ×${timers.size}" else ""
                        val next = "$cd$cntSuffix ▾"
                        if (binding.tvChatTimerBadge.text.toString() != next) binding.tvChatTimerBadge.text = next
                    }
                    if (fedExp != null && fedExp.active && binding.tvChatFedBadge.visibility == View.VISIBLE) {
                        FedUiHelper.applyFedExposureBadge(binding.tvChatFedBadge, fedExp, verbose = true, nowMs = nowMs)
                    }
                    if (fedTurn != null && binding.llFedTurnBanner.visibility == View.VISIBLE) {
                        val nextTurnTxt = FedUiHelper.formatActiveTurnHeadline(fedTurn, nowMs)
                        if (binding.tvFedTurnText.text.toString() != nextTurnTxt) {
                            binding.tvFedTurnText.text = nextTurnTxt
                        }
                    }
                }
            }
        } else {
            headerBadgeTickerJob?.cancel()
            headerBadgeTickerJob = null
        }
    }

    private fun showTeamSquadSheet() {
        val team = currentTeamInfo
        if (team == null || team.memberCount < 2) {
            updateTeamBadgeUi()
            return
        }
        ensureMentionTabsFresh(force = false)
        val tabs = ChatSessionStore.getCachedConversations(boundHostId)?.tabs.orEmpty()
        val options = buildList {
            if (team.members.isNotEmpty()) {
                for (m in team.members.sortedByDescending { it.direct }) {
                    val peerTab = tabs.firstOrNull {
                        it.hasAgy &&
                            it.wtPid != rootBoundPid &&
                            it.conversationId != rootConversationId &&
                            ((m.conversationId.isNotBlank() && it.conversationId == m.conversationId) ||
                                (m.shortId.isNotBlank() && UiFormatHelper.shortSessionCode(it.conversationId).equals(m.shortId, ignoreCase = true)))
                    }
                    val peerCode = m.shortId.ifBlank {
                        peerTab?.let { UiFormatHelper.shortSessionCode(it.conversationId) }.orEmpty()
                    }
                    val liveAlias = if (peerTab != null) peerTab.alias.trim() else m.alias.trim()
                    val relLabel = if (m.direct) "直接协作" else "同组会话"
                    val displayIdentity = buildString {
                        if (liveAlias.isNotEmpty()) {
                            append("@$liveAlias")
                            if (peerCode.isNotEmpty()) append(" · $peerCode")
                        } else if (peerCode.isNotEmpty()) {
                            append(peerCode)
                        }
                    }
                    if (peerTab != null) {
                        val peerTitle = peerTab.title.ifBlank { m.title.ifBlank { "PID ${peerTab.wtPid}" } }
                        val provLabel = SlashCompletionHelper.providerDisplayLabel(SlashCompletionHelper.effectiveProvider(peerTab))
                        val stateLabel = SlashCompletionHelper.sessionStateLabel(peerTab.runState)
                        add(
                            ThemeHelper.SheetAction(
                                title = "切换到 $displayIdentity · $peerTitle",
                                subtitle = "$provLabel · $stateLabel · $relLabel"
                            ) {
                                startActivity(
                                    Intent(this@ChatActivity, ChatActivity::class.java).apply {
                                        putExtra(EXTRA_HOST_ID, boundHostId)
                                        putExtra(EXTRA_CONV_ID, peerTab.conversationId)
                                        putExtra(EXTRA_WT_PID, peerTab.wtPid)
                                        putExtra(EXTRA_TITLE, peerTab.title)
                                        putExtra(EXTRA_CWD, peerTab.cwd)
                                        if (peerTab.runState == SessionStateHelper.STATE_NEEDS_REVIEW) {
                                            putExtra(EXTRA_FOCUS_REVIEW, true)
                                        }
                                    }
                                )
                                finish()
                            }
                        )
                    }
                    val mentionToken = liveAlias.ifEmpty { peerCode }
                    if (isSlashActionAllowed() && mentionToken.isNotEmpty()) {
                        add(
                            ThemeHelper.SheetAction(
                                title = "在输入框插入 @$mentionToken",
                                subtitle = if (liveAlias.isNotEmpty() && peerCode.isNotEmpty()) {
                                    "快速提及该协同会话（$peerCode · $relLabel）"
                                } else {
                                    "快速提及该协同会话（$relLabel）"
                                }
                            ) {
                                insertMentionAtCursor(mentionToken)
                            }
                        )
                    }
                }
            } else {
                val orderedCodes = LinkedHashSet<String>().apply {
                    addAll(team.directPeers)
                    addAll(team.peers)
                }.toList()
                for (peerCode in orderedCodes) {
                    val peerTab = tabs.firstOrNull {
                        it.hasAgy &&
                            it.wtPid != rootBoundPid &&
                            it.conversationId != rootConversationId &&
                            it.team?.teamId == team.teamId &&
                            UiFormatHelper.shortSessionCode(it.conversationId).equals(peerCode, ignoreCase = true)
                    }
                    val liveAlias = if (peerTab != null) {
                        peerTab.alias.trim()
                    } else {
                        team.peerAliases.entries.firstOrNull { it.key.equals(peerCode, ignoreCase = true) }?.value?.trim().orEmpty()
                    }
                    val relLabel = if (team.directPeers.contains(peerCode)) "直接协作" else "同组会话"
                    val displayIdentity = if (liveAlias.isNotEmpty()) "@$liveAlias · $peerCode" else peerCode
                    if (peerTab != null) {
                        val peerTitle = peerTab.title.ifBlank { "PID ${peerTab.wtPid}" }
                        val provLabel = SlashCompletionHelper.providerDisplayLabel(SlashCompletionHelper.effectiveProvider(peerTab))
                        val stateLabel = SlashCompletionHelper.sessionStateLabel(peerTab.runState)
                        add(
                            ThemeHelper.SheetAction(
                                title = "切换到 $displayIdentity · $peerTitle",
                                subtitle = "$provLabel · $stateLabel · $relLabel"
                            ) {
                                startActivity(
                                    Intent(this@ChatActivity, ChatActivity::class.java).apply {
                                        putExtra(EXTRA_HOST_ID, boundHostId)
                                        putExtra(EXTRA_CONV_ID, peerTab.conversationId)
                                        putExtra(EXTRA_WT_PID, peerTab.wtPid)
                                        putExtra(EXTRA_TITLE, peerTab.title)
                                        putExtra(EXTRA_CWD, peerTab.cwd)
                                        if (peerTab.runState == SessionStateHelper.STATE_NEEDS_REVIEW) {
                                            putExtra(EXTRA_FOCUS_REVIEW, true)
                                        }
                                    }
                                )
                                finish()
                            }
                        )
                    }
                    val mentionToken = liveAlias.ifEmpty { peerCode }
                    if (isSlashActionAllowed()) {
                        add(
                            ThemeHelper.SheetAction(
                                title = "在输入框插入 @$mentionToken",
                                subtitle = "快速提及该协同会话（$relLabel）"
                            ) {
                                insertMentionAtCursor(mentionToken)
                            }
                        )
                    }
                }
            }
        }
        if (options.isEmpty()) {
            Toast.makeText(this, "当前协同组暂无其他在线会话", Toast.LENGTH_SHORT).show()
            return
        }
        ThemeHelper.showActionSheet(
            context = this,
            title = "当前协同组（${team.memberCount} 会话）",
            subtitle = "仅包含与本会话存在协作关系的活跃会话",
            options = options
        )
    }

    private fun stopMonitorPulse() {
        monitorPulseAnim?.cancel()
        monitorPulseAnim = null
        if (::binding.isInitialized) {
            binding.btnChatMonitor.alpha = 1f
        }
        lastMonitorActiveCount = -1
    }

    private fun updateMonitorIndicator(runningTasks: Int, runningSubagents: Int) {
        if (!::binding.isInitialized) return
        val activeCount = runningTasks + runningSubagents
        if (activeCount == lastMonitorActiveCount && (activeCount == 0 || monitorPulseAnim?.isRunning == true)) {
            return
        }
        lastMonitorActiveCount = activeCount
        if (activeCount > 0) {
            val accent = ContextCompat.getColor(this, R.color.accent_blue)
            binding.btnChatMonitor.imageTintList = android.content.res.ColorStateList.valueOf(accent)
            binding.tvMonitorBadge.text = if (activeCount > 9) "9+" else activeCount.toString()
            binding.tvMonitorBadge.visibility = View.VISIBLE
            if (isActivityStarted && (monitorPulseAnim == null || monitorPulseAnim?.isRunning != true)) {
                monitorPulseAnim?.cancel()
                monitorPulseAnim = ObjectAnimator.ofFloat(binding.btnChatMonitor, View.ALPHA, 1f, 0.35f).apply {
                    duration = 750L
                    repeatMode = ValueAnimator.REVERSE
                    repeatCount = ValueAnimator.INFINITE
                    start()
                }
            }
        } else {
            monitorPulseAnim?.cancel()
            monitorPulseAnim = null
            binding.btnChatMonitor.alpha = 1f
            binding.btnChatMonitor.imageTintList = null
            binding.tvMonitorBadge.visibility = View.GONE
        }
    }

    private fun applyRunningSendModeBarUi(
        state: io.qzz.ifly.agychat.voice.VoiceWave2Logic.RunningSendBarState
    ) {
        val nextVis = if (state.visible) View.VISIBLE else View.GONE
        val visChanged = binding.barRunningSendMode.visibility != nextVis
        binding.barRunningSendMode.visibility = nextVis
        if (!state.visible) {
            if (visChanged) {
                composerVoiceController?.onToolbarLayoutMayHaveChanged()
            }
            return
        }
        val night = ThemeHelper.isNightMode(this)
        val sig = "${state.mode}:$night"
        if (sig == lastRunningBarRenderedSig && !visChanged) return
        lastRunningBarRenderedSig = sig

        val dp = resources.displayMetrics.density
        fun px(v: Int): Int = (v * dp).toInt()
        val barBg = Color.parseColor(if (night) "#161B22" else "#F8FAFC")
        val hintFg = Color.parseColor(if (night) "#94A3B8" else "#475569")
        val isSteer = state.mode == io.qzz.ifly.agychat.voice.VoiceWave2Logic.RunningSendMode.STEER

        binding.llRunningSendModeRow.background = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadii = floatArrayOf(16f * dp, 16f * dp, 16f * dp, 16f * dp, 0f, 0f, 0f, 0f)
            setColor(barBg)
        }
        binding.viewRunningModeDot.background = GradientDrawable().apply {
            shape = GradientDrawable.OVAL
            setColor(Color.parseColor(if (isSteer) "#F59E0B" else "#10B981"))
        }
        binding.tvRunningModeHint.text = state.headerText
        binding.tvRunningModeHint.setTextColor(hintFg)

        val rippleTint = ContextCompat.getColor(this, R.color.fed_ripple_blue)
        fun makeSegBg(fill: Int, stroke: Int = Color.TRANSPARENT): InsetDrawable {
            val content = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 999f * dp
                setColor(fill)
                if (stroke != Color.TRANSPARENT) {
                    setStroke(px(1).coerceAtLeast(1), stroke)
                }
            }
            val mask = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 999f * dp
                setColor(Color.WHITE)
            }
            return InsetDrawable(RippleDrawable(ColorStateList.valueOf(rippleTint), content, mask), 0, px(8), 0, px(8))
        }

        val unselFill = Color.parseColor(if (night) "#1E293B" else "#E8EEF6")
        val unselFg = Color.parseColor(if (night) "#CBD5E1" else "#475569")

        // Queue segment
        val qFill = if (!isSteer) Color.parseColor("#2563EB") else unselFill
        val qFg = if (!isSteer) Color.WHITE else unselFg
        binding.btnModeQueue.background = makeSegBg(qFill)
        binding.btnModeQueue.setPadding(px(10), px(8), px(10), px(8))
        binding.btnModeQueue.setTextColor(qFg)

        // Steer segment (monochrome vector bolt, zero bare emoji!)
        val sFill = if (isSteer) {
            Color.parseColor(if (night) "#F59E0B" else "#B45309")
        } else {
            Color.parseColor(if (night) "#2E2009" else "#FFFBEB")
        }
        val sStroke = if (isSteer) Color.TRANSPARENT else Color.parseColor(if (night) "#D97706" else "#F59E0B")
        val sFg = if (isSteer) {
            Color.parseColor(if (night) "#111827" else "#FFFFFF")
        } else {
            Color.parseColor(if (night) "#FCD34D" else "#92400E")
        }
        binding.btnModeSteer.background = makeSegBg(sFill, sStroke)
        binding.btnModeSteer.setPadding(px(10), px(8), px(10), px(8))
        binding.btnModeSteer.setTextColor(sFg)
        UiFormatHelper.applyTintedChipStartIcon(binding.btnModeSteer, R.drawable.ic_bolt, sFg, sizeDp = 12f, gapDp = 3f)

        // Single semantic primary pill in bottom toolbar
        val primaryFill = if (isSteer) {
            Color.parseColor(if (night) "#F59E0B" else "#B45309")
        } else {
            Color.parseColor("#2563EB")
        }
        val primaryFg = if (isSteer) {
            Color.parseColor(if (night) "#111827" else "#FFFFFF")
        } else {
            Color.WHITE
        }
        val primaryContent = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(primaryFill)
        }
        val primaryMask = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(Color.WHITE)
        }
        binding.btnSendModePrimary.text = state.primaryButtonLabel
        binding.btnSendModePrimary.contentDescription = if (isSteer) "立即插话引导发送" else "加入待发送队列"
        binding.btnSendModePrimary.setTextColor(primaryFg)
        binding.btnSendModePrimary.background = InsetDrawable(
            RippleDrawable(ColorStateList.valueOf(rippleTint), primaryContent, primaryMask),
            0, px(4), 0, px(4)
        )
        binding.btnSendModePrimary.setPadding(px(14), px(6), px(14), px(6))
        if (isSteer) {
            UiFormatHelper.applyTintedChipStartIcon(binding.btnSendModePrimary, R.drawable.ic_bolt, primaryFg, sizeDp = 13f, gapDp = 4f)
        } else {
            binding.btnSendModePrimary.setCompoundDrawablesRelativeWithIntrinsicBounds(null, null, null, null)
        }
        if (visChanged) {
            composerVoiceController?.onToolbarLayoutMayHaveChanged()
        }
    }

    private fun updateActionButton() {
        val rawDraft = binding.etMessage.text?.toString().orEmpty()
        val hasText = rawDraft.trim().isNotEmpty()
        val hasImages = pendingImageUris.isNotEmpty()
        val isImportingImages = inFlightPastedImages > 0
        val isDictating = composerVoiceController?.isDictating() == true
        val hasPayload = hasText || hasImages
        val isMainRunning = ChatStateDecoupler.isMainSessionRunning(mainRunState, runState)
        val isStopMode = !isDictating && ChatStateDecoupler.shouldShowStopButton(
            mainRunState = mainRunState,
            aggregateRunState = runState,
            hasPayload = hasPayload,
            isSending = isSending,
            isImportingImages = isImportingImages
        )

        binding.btnAttachImage.isEnabled = !isSending && boundPid > 0L
        binding.btnAttachImage.alpha = if (binding.btnAttachImage.isEnabled) 1f else 0.45f
        binding.btnMentionSession.isEnabled = !isSending && boundPid > 0L
        binding.btnMentionSession.alpha = if (binding.btnMentionSession.isEnabled) 1f else 0.45f
        binding.btnQuotePreviewClear.isEnabled = !isSending
        binding.btnQuotePreviewClear.alpha = if (isSending) 0.45f else 1f
        binding.etMessage.isEnabled = !isSending
        renderPendingImagesPanel()

        // Hide low-frequency voice call icon whenever draft text or pending images exist.
        updateVoiceCallButtonVisibility()

        // v1.1: `etMessage` is always native left-aligned typing; during dictation preserve ComposerVoiceController hint.
        val voiceMode = composerVoiceController?.currentOfflineVoiceMode()
            ?: io.qzz.ifly.agychat.voice.VoiceWave2Logic.OfflineComposerVoiceMode.UNAVAILABLE
        if (!isDictating) {
            binding.etMessage.hint = io.qzz.ifly.agychat.voice.VoiceWave2Logic.resolveEmptyComposerPlaceholder(
                voiceMode = voiceMode,
                isSending = isSending,
                isImportingImages = isImportingImages,
                hasImages = hasImages,
                hasQuote = warmSession.pendingQuote != null,
                isMainRunning = isMainRunning
            )
            val targetGravity = Gravity.START or Gravity.TOP
            if (binding.etMessage.gravity != targetGravity) {
                binding.etMessage.gravity = targetGravity
            }
            val targetHintColor = ContextCompat.getColor(this, R.color.text_muted)
            if (binding.etMessage.currentHintTextColor != targetHintColor) {
                binding.etMessage.setHintTextColor(targetHintColor)
            }
        }

        // S1-b: Running-state send mode light bar & single semantic primary pill
        val runningBarState = io.qzz.ifly.agychat.voice.VoiceWave2Logic.resolveRunningSendBarState(
            isMainRunning = isMainRunning,
            hasPayload = hasPayload,
            boundPid = boundPid,
            isSending = isSending,
            isImportingImages = isImportingImages,
            isDictating = isDictating,
            selectedMode = runningSendMode
        )
        if (!runningBarState.visible) {
            runningSendMode = io.qzz.ifly.agychat.voice.VoiceWave2Logic.RunningSendMode.QUEUE
        }
        applyRunningSendModeBarUi(runningBarState)

        if (runningBarState.visible) {
            binding.btnSend.visibility = View.GONE
            binding.btnSendModePrimary.visibility = View.VISIBLE
            binding.btnSendModePrimary.isEnabled = true
        } else {
            binding.btnSendModePrimary.visibility = View.GONE
            binding.btnSend.visibility = View.VISIBLE
            when {
                isSending || isImportingImages || isDictating -> {
                    binding.btnSend.isEnabled = false
                    binding.btnSend.setImageResource(R.drawable.ic_send_up)
                    binding.btnSend.imageTintList = android.content.res.ColorStateList.valueOf(
                        ContextCompat.getColor(this, R.color.icon_send_disabled)
                    )
                    binding.btnSend.alpha = 1f
                    binding.btnSend.setBackgroundResource(R.drawable.bg_circle_disabled)
                    binding.btnSend.contentDescription = when {
                        isDictating -> "离线语音识别中"
                        isSending -> "发送中"
                        else -> "正在读取图片"
                    }
                }
                isStopMode -> {
                    binding.btnSend.isEnabled = true
                    binding.btnSend.setImageResource(R.drawable.ic_stop_square)
                    binding.btnSend.imageTintList = android.content.res.ColorStateList.valueOf(Color.WHITE)
                    binding.btnSend.alpha = 1f
                    binding.btnSend.setBackgroundResource(R.drawable.bg_circle_stop)
                    binding.btnSend.contentDescription = "停止生成"
                }
                hasPayload -> {
                    binding.btnSend.isEnabled = true
                    binding.btnSend.setImageResource(R.drawable.ic_send_up)
                    binding.btnSend.imageTintList = android.content.res.ColorStateList.valueOf(
                        ContextCompat.getColor(this, R.color.icon_send_active)
                    )
                    binding.btnSend.alpha = 1f
                    binding.btnSend.setBackgroundResource(R.drawable.bg_circle_send)
                    binding.btnSend.contentDescription = "发送消息"
                }
                else -> {
                    binding.btnSend.isEnabled = false
                    binding.btnSend.setImageResource(R.drawable.ic_send_up)
                    binding.btnSend.imageTintList = android.content.res.ColorStateList.valueOf(
                        ContextCompat.getColor(this, R.color.icon_send_disabled)
                    )
                    binding.btnSend.alpha = 1f
                    binding.btnSend.setBackgroundResource(R.drawable.bg_circle_disabled)
                    binding.btnSend.contentDescription = "发送消息"
                }
            }
        }
        composerVoiceController?.updateVisibility()
        updateSlashSuggestions()
    }

    private fun onPrimaryActionClicked() {
        if (composerVoiceController?.isDictating() == true) {
            return
        }
        if (inFlightPastedImages > 0) {
            Toast.makeText(this, "正在读取图片，请稍候", Toast.LENGTH_SHORT).show()
            return
        }
        val text = binding.etMessage.text.toString().trim()
        val hasImages = pendingImageUris.isNotEmpty()
        val isMainRunning = ChatStateDecoupler.isMainSessionRunning(mainRunState, runState)
        if (isMainRunning && text.isEmpty() && !hasImages) {
            val now = android.os.SystemClock.elapsedRealtime()
            if (now - lastSendOrStopActionAtMs < 500L) return
            lastSendOrStopActionAtMs = now
            binding.btnSend.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
            sendControl("ctrl_c", "已停止当前任务")
            return
        }
        if (text.isEmpty() && !hasImages) return
        val hapticView = if (binding.btnSendModePrimary.visibility == View.VISIBLE) binding.btnSendModePrimary else binding.btnSend
        val normalizedSlashText = SlashCompletionHelper.normalizeLeadingSlash(text)
        if (!hasImages) {
            val (isBtw, btwQuestion) = parseBtwCommand(normalizedSlashText)
            if (isBtw) {
                lastSendOrStopActionAtMs = android.os.SystemClock.elapsedRealtime()
                hapticView.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
                clearInputAndDraft(preserveQuote = true)
                hideSlashSuggestions()
                openBtwSheet(btwQuestion)
                return
            }
            if (activeSessionKind == "main" && warmSession.pendingQuote == null) {
                val pairedHosts = FedUiHelper.getCachedHosts(boundHostId)?.hosts.orEmpty()
                val directFed = FedUiHelper.parseDirectCrossHostCommand(text, pairedHosts)
                if (directFed != null) {
                    lastSendOrStopActionAtMs = android.os.SystemClock.elapsedRealtime()
                    hapticView.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
                    hideSlashSuggestions()
                    exitDeepHistoryForSendIfNeeded()
                    sendDirectCrossHostMessage(directFed, queueIfBusy = false)
                    return
                }
            }
        }
        if (boundPid <= 0L) {
            Toast.makeText(this, "当前对话未绑定活跃终端，请先恢复到终端", Toast.LENGTH_SHORT).show()
            return
        }
        if (isTuiConfirmBlocking()) return
        // Protect destructive session-reset slash commands (/clear, /new, /exit) with confirmation even when typed manually or quoted.
        if (!hasImages && normalizedSlashText.startsWith("/") && !normalizedSlashText.contains('\n')) {
            val firstTok = normalizedSlashText.split(Regex("\\s+")).firstOrNull().orEmpty()
            val cmdName = firstTok.removePrefix("/").lowercase(Locale.ROOT)
            val catalog = slashCatalog.ifEmpty { SlashCompletionHelper.defaultLocalCatalog(activeProviderName()) }
            val matchedReset = catalog.firstOrNull { it.confirm && it.name.equals(cmdName, ignoreCase = true) }
            if (matchedReset != null) {
                hapticView.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
                hideSlashSuggestions()
                confirmAndSendResetSlashCommand(
                    normalizedSlashText,
                    "将在当前终端发送 ${matchedReset.command}（${matchedReset.description.ifBlank { matchedReset.title }}），确认继续？"
                )
                return
            }
        }
        exitDeepHistoryForSendIfNeeded()
        lastSendOrStopActionAtMs = android.os.SystemClock.elapsedRealtime()
        hapticView.performHapticFeedback(HapticFeedbackConstants.VIRTUAL_KEY)
        val effectiveText = if (normalizedSlashText.startsWith("/")) normalizedSlashText else text
        if (!warmSession.wsConnected && !hasImages) {
            val finalPrompt = ChatQuoteHelper.buildQuotedPrompt(warmSession.pendingQuote, effectiveText)
            enqueueText(finalPrompt)
            Toast.makeText(this, "当前网络暂未连接，已保存到本地队列，联网后自动同步电脑发送", Toast.LENGTH_SHORT).show()
            return
        }
        if (ChatStateDecoupler.shouldAutoEnqueue(mainRunState, runState)) {
            val wantSteer = runningSendMode == io.qzz.ifly.agychat.voice.VoiceWave2Logic.RunningSendMode.STEER
            // Always auto-reset back to safe default QUEUE right after dispatching a steer prompt!
            runningSendMode = io.qzz.ifly.agychat.voice.VoiceWave2Logic.RunningSendMode.QUEUE
            if (wantSteer) {
                sendWithOptionalImages(effectiveText, steer = true, enqueue = false)
            } else {
                sendWithOptionalImages(effectiveText, steer = false, enqueue = true)
            }
        } else if (!hasImages && warmSession.pendingQuote == null && findInteractiveTuiCommand(effectiveText) != null) {
            dispatchInteractiveTuiCommand(effectiveText, clearInput = true)
        } else {
            sendWithOptionalImages(effectiveText, steer = false, enqueue = false)
        }
    }

    private fun sendWithOptionalImages(text: String, steer: Boolean, enqueue: Boolean) {
        if (isSending || inFlightPastedImages > 0) return
        if (isTuiConfirmBlocking()) return
        exitDeepHistoryForSendIfNeeded()
        if (pendingImageUris.isEmpty()) {
            if (text.isEmpty()) return
            val finalPrompt = ChatQuoteHelper.buildQuotedPrompt(warmSession.pendingQuote, text)
            if (enqueue) enqueueText(finalPrompt) else dispatchTextNow(finalPrompt, steer = steer)
            return
        }
        val uris = pendingImageUris.toList()
        val uriStrings = uris.map { it.toString() }
        val targetSession = warmSession
        val capturedQuote = targetSession.pendingQuote
        val reqTag = HostTag(boundHostId, boundEpoch)
        isSending = true
        inFlightSendingImageUris.addAll(uriStrings)
        updateActionButton()

        scope.launch {
            try {
                val uploadedPaths = mutableListOf<String>()
                for ((idx, uri) in uris.withIndex()) {
                    if (isFinishing || isDestroyed || AgyChatApp.instance.currentHostEpoch() != reqTag.epoch) {
                        return@launch
                    }
                    if (warmSession === targetSession) {
                        binding.etMessage.hint = "正在上传图片 (${idx + 1}/${uris.size})..."
                    }
                    val uploaded = withContext(Dispatchers.IO) {
                        val prepared = ChatImageHelper.prepareImageForUpload(this@ChatActivity, uri)
                        AgyChatApp.instance.api.uploadImage(
                            bytes = prepared.bytes,
                            fileName = prepared.fileName,
                            mimeType = prepared.mimeType,
                            hostTag = reqTag
                        )
                    }
                    uploadedPaths.add(uploaded.path)
                }
                if (isFinishing || isDestroyed || AgyChatApp.instance.currentHostEpoch() != reqTag.epoch) {
                    return@launch
                }
                if (isTuiConfirmBlocking()) {
                    isSending = false
                    return@launch
                }
                val imagePrompt = ChatImageHelper.buildPromptWithImages(uploadedPaths, text)
                val finalPrompt = ChatQuoteHelper.buildQuotedPrompt(capturedQuote, imagePrompt)
                val sentSet = uriStrings.toSet()
                val remainingForTarget = targetSession.draftImageUris.filter { it !in sentSet }
                ChatSessionStore.saveDraftImages(targetSession, remainingForTarget)
                inFlightSendingImageUris.removeAll(sentSet)
                if (warmSession === targetSession) {
                    pendingImageUris.removeAll(uris.toSet())
                    renderPendingImagesPanel()
                }
                cleanupUnreferencedDraftImagesAsync(uris)
                isSending = false
                if (warmSession === targetSession) {
                    if (enqueue) {
                        enqueueText(finalPrompt)
                    } else {
                        dispatchTextNow(finalPrompt, steer = steer)
                    }
                } else {
                    // User switched to a side session during upload: route safely to the original main session.
                    ChatSessionStore.saveDraft(targetSession, "", immediateSync = true)
                    if (targetSession.pendingQuote == capturedQuote) {
                        targetSession.pendingQuote = null
                    }
                    if (enqueue) {
                        ChatSessionStore.enqueuePrompt(targetSession, finalPrompt)
                    } else {
                        ChatSessionStore.dispatchNow(targetSession, finalPrompt, steer = steer) { err ->
                            Toast.makeText(this@ChatActivity, "发送失败: $err", Toast.LENGTH_LONG).show()
                        }
                    }
                }
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                isSending = false
                if (t !is HostSwitchingException && !isFinishing && !isDestroyed) {
                    Toast.makeText(
                        this@ChatActivity,
                        "图片上传失败（请确认电脑端已升级至 v0.5.0+）：${t.message}",
                        Toast.LENGTH_LONG
                    ).show()
                }
            } finally {
                inFlightSendingImageUris.removeAll(uriStrings.toSet())
                isSending = false
                if (!isFinishing && !isDestroyed) {
                    updateActionButton()
                }
            }
        }
    }

    private fun clearInputAndDraft(preserveQuote: Boolean = false) {
        suppressDraftSave = true
        binding.etMessage.setText("")
        suppressDraftSave = false
        if (!preserveQuote) {
            warmSession.pendingQuote = null
            renderQuotePreview()
        }
        ChatSessionStore.saveDraft(warmSession, "", immediateSync = true)
        runningSendMode = io.qzz.ifly.agychat.voice.VoiceWave2Logic.RunningSendMode.QUEUE
        composerVoiceController?.onDraftClearedOrSent()
        updateActionButton()
    }

    private fun enqueueText(text: String, clearInput: Boolean = true) {
        val err = ChatSessionStore.enqueuePrompt(warmSession, text)
        if (err != null) {
            Toast.makeText(this, err, Toast.LENGTH_LONG).show()
            return
        }
        if (clearInput) clearInputAndDraft()
        renderQueuePanel(scrollToNewest = true)
    }

    private fun dispatchTextNow(text: String, steer: Boolean, clearInput: Boolean = true) {
        val targetSession = warmSession
        val origInputBeforeClear = if (clearInput) binding.etMessage.text?.toString().orEmpty() else ""
        if (clearInput) clearInputAndDraft()
        userScrolledUp = false
        ChatSessionStore.dispatchNow(targetSession, text, steer = steer) { err ->
            if (!isFinishing && !isDestroyed) {
                val displayErr = if (err.startsWith("发送失败") || err.startsWith("终端正在等待") || err.startsWith("当前会话正在处理")) {
                    err
                } else {
                    "发送失败：$err"
                }
                Toast.makeText(this@ChatActivity, displayErr, Toast.LENGTH_LONG).show()
                if (clearInput &&
                    warmSession === targetSession &&
                    origInputBeforeClear.isNotBlank() &&
                    ChatStateDecoupler.shouldRestoreDraftOnSendError(binding.etMessage.text)
                ) {
                    putTextIntoInput(origInputBeforeClear)
                }
            }
        }
        if (steer) {
            Toast.makeText(this, "已引导发送 (Alt+M)", Toast.LENGTH_SHORT).show()
        }
        if (text.contains('@') && activeSessionKind == "main" && boundPid > 0L) {
            scope.launch {
                delay(900L)
                if (isActivityStarted && !isFinishing && !isDestroyed) {
                    ensureMentionTabsFresh(force = true)
                }
            }
        }
        scrollToBottom()
    }

    private fun buildAgentProtocolParseContext(): AgentProtocolParseContext {
        val activeCid = if (activeSessionKind == "main") {
            conversationId.ifBlank { rootConversationId }
        } else {
            conversationId
        }
        val cached = ChatSessionStore.getCachedConversations(boundHostId)
        val teamInfo = currentTeamInfo
        val selfAlias = resolveCurrentSessionAlias()
        val existing = cachedProtoCtxValue
        if (existing != null &&
            cachedProtoCtxHostId == boundHostId &&
            cachedProtoCtxActiveCid == activeCid &&
            cachedProtoCtxSelfAlias == selfAlias &&
            cachedProtoCtxPayloadRef === cached &&
            cachedProtoCtxTeamRef === teamInfo
        ) {
            return existing
        }
        val selfShort = AgentProtocolParser.normalizeShortCode(UiFormatHelper.shortSessionCode(activeCid))
        val aliasMap = LinkedHashMap<String, String>()
        if (cached != null) {
            for (t in cached.tabs) {
                val al = t.alias.trim()
                if (al.isNotEmpty() && t.conversationId.isNotBlank()) {
                    val code = AgentProtocolParser.normalizeShortCode(UiFormatHelper.shortSessionCode(t.conversationId))
                    if (code.isNotEmpty()) aliasMap[code] = al
                }
            }
            for (c in cached.conversations) {
                val al = c.alias.trim()
                if (al.isNotEmpty() && c.conversationId.isNotBlank()) {
                    val code = AgentProtocolParser.normalizeShortCode(UiFormatHelper.shortSessionCode(c.conversationId))
                    if (code.isNotEmpty() && !aliasMap.containsKey(code)) aliasMap[code] = al
                }
            }
        }
        teamInfo?.members?.forEach { m ->
            val al = m.alias.trim()
            val code = AgentProtocolParser.normalizeShortCode(
                m.shortId.ifBlank { UiFormatHelper.shortSessionCode(m.conversationId) }
            )
            if (al.isNotEmpty() && code.isNotEmpty()) {
                aliasMap[code] = al
            }
        }
        if (selfShort.isNotEmpty() && selfAlias.isNotEmpty()) {
            aliasMap[selfShort] = selfAlias
        }
        return AgentProtocolParseContext(selfShortCode = selfShort, aliasMap = aliasMap).also {
            cachedProtoCtxHostId = boundHostId
            cachedProtoCtxActiveCid = activeCid
            cachedProtoCtxSelfAlias = selfAlias
            cachedProtoCtxPayloadRef = cached
            cachedProtoCtxTeamRef = teamInfo
            cachedProtoCtxValue = it
        }
    }

    private fun refreshFloatingNavDock() {
        if (!::binding.isInitialized) return
        binding.rvMessages.post {
            if (!isFinishing && !isDestroyed) {
                floatingNavDock?.refreshVisibilityAndBounds()
            }
        }
    }

    private fun scrollToBottom() {
        val count = adapter.itemCount
        if (count > 0) {
            binding.rvMessages.scrollToPosition(count - 1)
            userScrolledUp = false
            refreshFloatingNavDock()
        }
    }

    private fun sendControl(control: String, okHint: String) {
        val targetPid = if (activeSessionKind == "main") boundPid else rootBoundPid
        val targetConv = if (activeSessionKind == "main") conversationId else rootConversationId
        if (targetPid <= 0L) {
            Toast.makeText(this, "未绑定活跃终端", Toast.LENGTH_SHORT).show()
            return
        }
        val reqTag = HostTag(boundHostId, boundEpoch)
        scope.launch {
            try {
                withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.sendControl(targetPid, targetConv, control, hostTag = reqTag)
                }
                if (isFinishing || isDestroyed || AgyChatApp.instance.currentHostEpoch() != boundEpoch) return@launch
                Toast.makeText(this@ChatActivity, okHint, Toast.LENGTH_SHORT).show()
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (t is HostSwitchingException || isFinishing || isDestroyed) return@launch
                Toast.makeText(this@ChatActivity, "发送失败: ${t.message}", Toast.LENGTH_SHORT).show()
            }
        }
    }

    private fun showCustomResumeDialog() {
        val targetConvId = conversationId.trim()
        if (targetConvId.isEmpty() || isFinishing || isDestroyed || isResumingConversation || isCurrentAStudioSession()) return
        if (activeCustomResumeSheet?.isShowing == true) return
        val app = AgyChatApp.instance
        val dp = resources.displayMetrics.density
        val targetProvider = resumeProviderForConversation(targetConvId)
        val serverMeta = resolveSessionResumeMeta(targetConvId)
        val wasServerLocked = serverMeta.resumeLocked || serverMeta.badgeState() == "locked"
        val initialBadgeState = serverMeta.badgeState()
        val origSessionCwd = resolveSessionEffectiveCwd(targetConvId, serverMeta)

        val (prefillCmd, prefillArgs) = resolveCustomResumePrefill(targetConvId, serverMeta)
        val prefillCwd = origSessionCwd

        // Draft target values when user clicks "恢复系统默认" (preserve non-manual dimension on single-dimension locks).
        val cmdManuallyLocked = serverMeta.resumeCmdSource.equals("manual", ignoreCase = true)
        val cwdManuallyLocked = serverMeta.resumeCwdSource.equals("manual", ignoreCase = true)
        val resetCmd = if (!cmdManuallyLocked && serverMeta.resumeCmd.isNotBlank() &&
            isResumeCommandCompatible(targetProvider, serverMeta.resumeCmd)
        ) {
            serverMeta.resumeCmd
        } else {
            targetProvider
        }
        val resetArgs = if (!cmdManuallyLocked && serverMeta.resumeCmd.isNotBlank() &&
            isResumeCommandCompatible(targetProvider, serverMeta.resumeCmd)
        ) {
            serverMeta.effectiveArgs()
        } else {
            ""
        }
        val resetCwd = if (!cwdManuallyLocked) origSessionCwd else ""

        val (sheet, root) = ThemeHelper.createStyledSheet(this)
        activeCustomResumeSheet = sheet
        root.addView(
            ThemeHelper.createSheetHeader(
                this,
                "自定义恢复对话",
                "指定在目标主机恢复 $targetProvider 对话的目录与参数"
            )
        )

        val etCmd = ThemeHelper.createStyledEditText(this, "例如 agxy / agy / claude / codex / pi", prefillCmd).apply {
            typeface = Typeface.MONOSPACE
            minHeight = (44 * dp).toInt()
        }
        val etArgs = ThemeHelper.createStyledEditText(this, "例如 --model ...", prefillArgs).apply {
            typeface = Typeface.MONOSPACE
            minHeight = (44 * dp).toInt()
        }
        val etCwd = ThemeHelper.createStyledEditText(this, "留空将按自动识别/系统默认恢复", prefillCwd).apply {
            typeface = Typeface.MONOSPACE
            minHeight = (44 * dp).toInt()
        }

        val box = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (2 * dp).toInt(), 0, (4 * dp).toInt())
        }

        // Top config summary bar: 2-row layout prevents description truncation on 360dp screens
        val summaryCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_tool_card)
            setPadding((10 * dp).toInt(), (9 * dp).toInt(), (10 * dp).toInt(), (9 * dp).toInt())
        }
        val summaryTopRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val tvSummaryBadge = TextView(this).apply {
            textSize = 10.5f
            setTypeface(typeface, Typeface.BOLD)
            includeFontPadding = false
            maxLines = 1
            gravity = Gravity.CENTER_VERTICAL
            compoundDrawablePadding = (4 * dp).toInt()
            setPadding((7 * dp).toInt(), (3 * dp).toInt(), (7 * dp).toInt(), (3 * dp).toInt())
        }
        val tvSummaryDesc = TextView(this).apply {
            textSize = 12f
            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_secondary))
            maxLines = 2
            ellipsize = TextUtils.TruncateAt.END
        }
        val btnResetDefault = TextView(this).apply {
            text = "恢复系统默认"
            textSize = 11.5f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.accent_blue_text))
            setBackgroundResource(R.drawable.bg_resume_reset_btn)
            gravity = Gravity.CENTER
            includeFontPadding = false
            maxLines = 1
            minHeight = (44 * dp).toInt()
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            isClickable = true
            isFocusable = true
            visibility = View.GONE
        }
        summaryTopRow.addView(
            tvSummaryBadge,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        summaryTopRow.addView(
            View(this),
            LinearLayout.LayoutParams(0, 1, 1f)
        )
        summaryTopRow.addView(
            btnResetDefault,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        summaryCard.addView(summaryTopRow)
        summaryCard.addView(
            tvSummaryDesc,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (6 * dp).toInt()
            }
        )

        val tvDraftResetHint = TextView(this).apply {
            text = "草稿态：点「恢复对话」后将解除默认锁定并按系统默认恢复，取消不会影响原设置"
            textSize = 11f
            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.status_amber_text))
            setBackgroundResource(R.drawable.bg_resume_badge_amber)
            setPadding((9 * dp).toInt(), (4 * dp).toInt(), (9 * dp).toInt(), (4 * dp).toInt())
            visibility = View.GONE
        }
        summaryCard.addView(
            tvDraftResetHint,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (7 * dp).toInt()
            }
        )
        box.addView(
            summaryCard,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (4 * dp).toInt()
            }
        )

        // Quick command presets strictly filtered by current provider (Agy includes agy/agxy/agx).
        val quickCmds = LinkedHashSet<String>().apply {
            when (targetProvider) {
                "agy" -> {
                    add("agy")
                    add("agxy")
                    add("agx")
                }
                else -> add(targetProvider)
            }
            if (prefillCmd.isNotBlank() && isResumeCommandCompatible(targetProvider, prefillCmd)) {
                add(prefillCmd)
            }
        }.toList()

        val chipViews = mutableListOf<Pair<TextView, String>>()
        fun refreshPresetChips() {
            val cur = etCmd.text.toString().trim()
            for ((tv, cmdVal) in chipViews) {
                val selected = cur.equals(cmdVal, ignoreCase = false)
                tv.text = if (selected) "$cmdVal ✓" else cmdVal
                tv.setBackgroundResource(if (selected) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
                tv.setTextColor(
                    ContextCompat.getColor(
                        this@ChatActivity,
                        if (selected) R.color.accent_blue_text else R.color.text_secondary
                    )
                )
                tv.setTypeface(null, if (selected) Typeface.BOLD else Typeface.NORMAL)
            }
        }

        val tvPreview = TextView(this).apply {
            textSize = 12f
            typeface = Typeface.MONOSPACE
            setLineSpacing(0f, 1.32f)
            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_primary))
            setBackgroundResource(R.drawable.bg_code_card)
            setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
        }
        val tvCompatWarn = TextView(this).apply {
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.status_amber_text))
            setPadding((4 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt(), 0)
            visibility = View.GONE
        }
        val tvRiskWarn = TextView(this).apply {
            text = "提示：包含跳过权限确认参数，请确认目标工作目录安全。"
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.status_amber_text))
            setPadding((4 * dp).toInt(), (4 * dp).toInt(), (4 * dp).toInt(), 0)
            visibility = View.GONE
        }
        val tvCwdMissingWarn = TextView(this).apply {
            text = "提示：目录不存在，将回退默认目录恢复。"
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.status_amber_text))
            setBackgroundResource(R.drawable.bg_resume_badge_amber)
            setPadding((9 * dp).toInt(), (5 * dp).toInt(), (9 * dp).toInt(), (5 * dp).toInt())
            visibility = View.GONE
        }

        // Save-as-default card: ONLY pre-checked when resumeLocked == true; NEVER auto-checked on edits.
        var pendingClearLock = false
        var suppressCheckboxListener = false
        var submitResumeBtnRef: MaterialButton? = null

        val tvHomeDirWarn = TextView(this).apply {
            text = "提示：目录留空或指向用户主目录，建议指定具体项目目录以便 Agent 定位代码。"
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.status_amber_text))
            setPadding((4 * dp).toInt(), (4 * dp).toInt(), (4 * dp).toInt(), 0)
            visibility = View.GONE
        }

        val saveCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_tool_card)
            setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
        }
        val cbSaveDefault = MaterialCheckBox(this).apply {
            text = "保存为该会话默认"
            textSize = 13f
            setTypeface(typeface, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_primary))
            minHeight = (36 * dp).toInt()
            isChecked = wasServerLocked
        }
        val tvSaveDefaultHint = TextView(this).apply {
            text = if (wasServerLocked) {
                "原已锁定态默认勾选；点「恢复系统默认」将取消勾选并清除锁定"
            } else {
                "临时修改不会自动锁定；仅会话原为「已锁定」时默认勾选"
            }
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.text_secondary))
            setPadding((32 * dp).toInt(), 0, (4 * dp).toInt(), 0)
        }
        saveCard.addView(cbSaveDefault)
        saveCard.addView(tvSaveDefaultHint)
        saveCard.setOnClickListener {
            if (cbSaveDefault.isEnabled) {
                cbSaveDefault.toggle()
            }
        }

        fun updateSummaryAndPreview() {
            val rawCmd = etCmd.text.toString().trim()
            val rawArgs = etArgs.text.toString().trim()
            val rawCwd = etCwd.text.toString().trim()
            val pureShell = isPureShellCommand(rawCmd)
            val cmdProv = inferKnownCliProvider(rawCmd)
            val mismatched = pureShell || (cmdProv != null && cmdProv != targetProvider)
            if (pureShell) {
                tvCompatWarn.text = "错误：「$rawCmd」是纯 Shell 命令，不可用于恢复 $targetProvider 对话，请修改为兼容命令。"
                tvCompatWarn.visibility = View.VISIBLE
                cbSaveDefault.isEnabled = false
                if (cbSaveDefault.isChecked) {
                    suppressCheckboxListener = true
                    cbSaveDefault.isChecked = false
                    suppressCheckboxListener = false
                }
            } else if (mismatched) {
                tvCompatWarn.text = "错误：「$rawCmd」属于 $cmdProv，无法恢复 $targetProvider 对话，请修改为兼容命令。"
                tvCompatWarn.visibility = View.VISIBLE
                cbSaveDefault.isEnabled = false
                if (cbSaveDefault.isChecked) {
                    suppressCheckboxListener = true
                    cbSaveDefault.isChecked = false
                    suppressCheckboxListener = false
                }
            } else {
                tvCompatWarn.visibility = View.GONE
                cbSaveDefault.isEnabled = true
            }
            submitResumeBtnRef?.let { btn ->
                btn.isEnabled = !mismatched
                btn.alpha = if (mismatched) 0.45f else 1f
            }
            val normCwdCheck = rawCwd.trim().trimEnd('\\', '/')
            val isHomeOrBlankCwd = normCwdCheck.isEmpty() ||
                normCwdCheck == "~" ||
                Regex("^[A-Za-z]:\\\\Users\\\\[^\\\\]+$", RegexOption.IGNORE_CASE).matches(normCwdCheck) ||
                Regex("^/(home|Users)/[^/]+$").matches(normCwdCheck)
            tvHomeDirWarn.visibility = if (isHomeOrBlankCwd) View.VISIBLE else View.GONE

            tvRiskWarn.visibility = if (!mismatched && hasDangerousSkipPermissionsArg(rawArgs)) View.VISIBLE else View.GONE
            val cwdMissing = rawCwd.isNotEmpty() && isResumeCwdMissing(rawCwd)
            tvCwdMissingWarn.visibility = if (cwdMissing) View.VISIBLE else View.GONE
            if (rawCwd.isNotEmpty()) {
                probeResumeCwdExists(rawCwd) {
                    if (sheet.isShowing && !isFinishing && !isDestroyed) {
                        val latestCwd = etCwd.text.toString().trim()
                        tvCwdMissingWarn.visibility = if (latestCwd.isNotEmpty() && isResumeCwdMissing(latestCwd)) View.VISIBLE else View.GONE
                    }
                }
            }

            val isDirtyFromInit = rawCmd != prefillCmd ||
                rawArgs != prefillArgs ||
                rawCwd != prefillCwd ||
                cbSaveDefault.isChecked != wasServerLocked
            val isDirtyFromReset = rawCmd != resetCmd || rawArgs != resetArgs || rawCwd != resetCwd
            val effectivePendingClear = wasServerLocked && pendingClearLock

            // Draft-mode "恢复系统默认" visibility: visible when originally locked or form is dirty.
            val showResetBtn = if (effectivePendingClear) {
                isDirtyFromReset
            } else {
                wasServerLocked || isDirtyFromInit
            }
            btnResetDefault.visibility = if (showResetBtn) View.VISIBLE else View.GONE
            tvDraftResetHint.visibility = if (effectivePendingClear) View.VISIBLE else View.GONE

            when {
                effectivePendingClear -> {
                    val hasRemainingAuto = (!cmdManuallyLocked && serverMeta.resumeCmdSource.isNotBlank()) ||
                        (!cwdManuallyLocked && serverMeta.resumeCwdSource.isNotBlank())
                    applyResumeSourceBadge(tvSummaryBadge, if (hasRemainingAuto) "auto" else "default")
                    tvSummaryDesc.text = "已还原默认，点击「恢复对话」后清除锁定"
                }
                cbSaveDefault.isChecked -> {
                    applyResumeSourceBadge(tvSummaryBadge, "locked")
                    tvSummaryDesc.text = if (wasServerLocked) {
                        "使用本会话锁定配置"
                    } else {
                        "本次恢复后将锁定为本会话默认"
                    }
                }
                wasServerLocked -> {
                    applyResumeSourceBadge(tvSummaryBadge, "locked")
                    tvSummaryDesc.text = "当前已锁定（本次为临时覆盖，不修改锁定）"
                }
                initialBadgeState == "auto" -> {
                    applyResumeSourceBadge(tvSummaryBadge, "auto")
                    tvSummaryDesc.text = "已自动识别原会话目录与启动参数"
                }
                else -> {
                    applyResumeSourceBadge(tvSummaryBadge, "default")
                    tvSummaryDesc.text = "使用当前主机 $targetProvider 系统默认配置"
                }
            }

            val effectiveCmd = if (rawCmd.isEmpty() || mismatched) targetProvider else rawCmd
            val effectiveArgs = if (mismatched) "" else rawArgs
            val previewCmd = buildResumePreviewCommand(targetConvId, effectiveCmd, effectiveArgs)
            val dirLabel = rawCwd.ifEmpty {
                if (effectivePendingClear) "(自动识别 / 系统默认目录)" else "(原会话目录)"
            }
            val shortCode = UiFormatHelper.shortSessionCode(targetConvId)
            val prefix = if (shortCode.isNotEmpty()) "[恢复 $shortCode] " else ""
            tvPreview.text = "${prefix}$dirLabel\n> $previewCmd"
        }

        cbSaveDefault.setOnCheckedChangeListener { _, isChecked ->
            if (suppressCheckboxListener) return@setOnCheckedChangeListener
            if (isChecked) {
                pendingClearLock = false
            }
            updateSummaryAndPreview()
        }

        btnResetDefault.setOnClickListener {
            pendingClearLock = wasServerLocked
            suppressCheckboxListener = true
            cbSaveDefault.isChecked = false
            suppressCheckboxListener = false
            etCmd.setText(resetCmd)
            etCmd.setSelection(resetCmd.length)
            etArgs.setText(resetArgs)
            etArgs.setSelection(resetArgs.length)
            etCwd.setText(resetCwd)
            etCwd.setSelection(resetCwd.length)
            refreshPresetChips()
            updateSummaryAndPreview()
        }

        box.addView(ThemeHelper.createFieldLabel(this, "快捷恢复命令"))
        val presetScroll = HorizontalScrollView(this).apply {
            isHorizontalScrollBarEnabled = false
        }
        val presetRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (2 * dp).toInt(), 0, (6 * dp).toInt())
        }
        for (cmdVal in quickCmds) {
            val chip = TextView(this).apply {
                text = cmdVal
                textSize = 12.5f
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                minHeight = (44 * dp).toInt()
                gravity = Gravity.CENTER
                setPadding((14 * dp).toInt(), (8 * dp).toInt(), (14 * dp).toInt(), (8 * dp).toInt())
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    etCmd.setText(cmdVal)
                    etCmd.setSelection(cmdVal.length)
                }
            }
            chipViews.add(chip to cmdVal)
            presetRow.addView(
                chip,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginEnd = (8 * dp).toInt()
                }
            )
        }
        presetScroll.addView(presetRow)
        box.addView(presetScroll)

        val recentPresets = app.getRecentLaunchPresets(boundHostId)
            .filter { isResumeCommandCompatible(targetProvider, it.command) }
        if (recentPresets.isNotEmpty()) {
            box.addView(ThemeHelper.createFieldLabel(this, "最近常用命令组合"))
            val scrollPresets = HorizontalScrollView(this).apply {
                isHorizontalScrollBarEnabled = false
            }
            val rowPresets = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                setPadding(0, (2 * dp).toInt(), 0, (6 * dp).toInt())
            }
            for (rp in recentPresets) {
                val chip = TextView(this).apply {
                    text = rp.displayLabel()
                    textSize = 12f
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                    minHeight = (44 * dp).toInt()
                    gravity = Gravity.CENTER
                    setTextColor(ContextCompat.getColor(this@ChatActivity, R.color.accent_blue_text))
                    setBackgroundResource(R.drawable.bg_pill_ripple)
                    setPadding((12 * dp).toInt(), (8 * dp).toInt(), (12 * dp).toInt(), (8 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        etCmd.setText(rp.command)
                        etCmd.setSelection(rp.command.length)
                        etArgs.setText(rp.args)
                        etArgs.setSelection(rp.args.length)
                    }
                }
                rowPresets.addView(
                    chip,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        marginEnd = (6 * dp).toInt()
                    }
                )
            }
            scrollPresets.addView(rowPresets)
            box.addView(scrollPresets)
        }

        val watcher = object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                refreshPresetChips()
                updateSummaryAndPreview()
            }
        }
        etCmd.addTextChangedListener(watcher)
        etArgs.addTextChangedListener(watcher)
        etCwd.addTextChangedListener(watcher)

        box.addView(ThemeHelper.createFieldLabel(this, "启动命令"))
        box.addView(etCmd, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        box.addView(ThemeHelper.createFieldLabel(this, "附加参数（可选）"))
        box.addView(etArgs, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        box.addView(ThemeHelper.createFieldLabel(this, "工作目录"))
        box.addView(etCwd, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        box.addView(
            tvCwdMissingWarn,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (6 * dp).toInt()
            }
        )

        val extraQuick = if (origSessionCwd.isNotBlank()) listOf("原会话目录" to origSessionCwd) else emptyList()
        val completer = PathCompletionHelper(
            context = this,
            scope = scope,
            editText = etCwd,
            mode = "dir",
            hostTag = HostTag(boundHostId, boundEpoch),
            extraQuickPaths = extraQuick,
            onPayloadLoaded = { payload ->
                val typed = etCwd.text.toString().trim()
                if (typed.isNotEmpty() && isAbsoluteHostPath(typed)) {
                    val exists = sameNormalizedDir(payload.baseDir, typed)
                    cacheResumeCwdProbeResult(typed, exists = exists, failed = false)
                    tvCwdMissingWarn.visibility = if (!exists) View.VISIBLE else View.GONE
                    refreshResumeBarUi()
                }
            }
        )
        box.addView(
            completer.container,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (8 * dp).toInt()
            }
        )

        box.addView(
            saveCard,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (10 * dp).toInt()
            }
        )
        box.addView(tvCompatWarn)
        box.addView(tvRiskWarn)
        box.addView(tvHomeDirWarn)
        box.addView(
            tvPreview,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (8 * dp).toInt()
            }
        )

        refreshPresetChips()
        updateSummaryAndPreview()

        val bodyMaxH = (resources.displayMetrics.heightPixels * 0.64f).toInt()
        val bodyScroll = MaxHeightScrollView(this, bodyMaxH).apply {
            isVerticalScrollBarEnabled = false
            addView(box)
        }
        root.addView(bodyScroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        val actions = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (12 * dp).toInt(), 0, 0)
        }
        val btnCancel = MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "取消"
            textSize = 13.5f
            insetTop = 0
            insetBottom = 0
            minHeight = (48 * dp).toInt()
            setOnClickListener {
                hideKeyboard()
                sheet.dismiss()
            }
        }
        val btnResume = MaterialButton(this).apply {
            text = "恢复对话"
            textSize = 13.5f
            insetTop = 0
            insetBottom = 0
            minHeight = (48 * dp).toInt()
            setOnClickListener {
                hideKeyboard()
                sheet.dismiss()
                if (isResumingConversation || conversationId.trim() != targetConvId) return@setOnClickListener
                if (app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) {
                    Toast.makeText(this@ChatActivity, "主机已切换，已取消恢复", Toast.LENGTH_SHORT).show()
                    return@setOnClickListener
                }
                val rawCmd = etCmd.text.toString().trim().ifEmpty { targetProvider }
                val rawArgs = etArgs.text.toString().trim()
                val targetCwd = etCwd.text.toString().trim()
                val compatible = isResumeCommandCompatible(targetProvider, rawCmd)
                val shouldClearDefault = wasServerLocked && pendingClearLock
                val shouldSaveAsDefault = !shouldClearDefault && compatible && cbSaveDefault.isChecked
                val untouchedAfterReset = shouldClearDefault &&
                    rawCmd == resetCmd &&
                    rawArgs == resetArgs &&
                    targetCwd == resetCwd

                if (untouchedAfterReset) {
                    val (fbCmd, fbArgs) = resolveLocalFallbackResumeLaunch(targetConvId)
                    resumeConversation(
                        command = "",
                        args = "",
                        targetCwd = "",
                        fallbackCommand = fbCmd,
                        fallbackArgs = fbArgs,
                        saveAsDefault = false,
                        clearDefault = true,
                        displayCmdHint = compactResumeCmdLabel(resetCmd, targetProvider),
                        recordRecentPresetOnSuccess = false
                    )
                    return@setOnClickListener
                }

                val effectiveCmd = if (compatible) {
                    rawCmd
                } else if (targetProvider == "agy") {
                    ""
                } else {
                    targetProvider
                }
                val effectiveArgs = if (compatible) rawArgs else ""
                resumeConversation(
                    command = effectiveCmd,
                    args = effectiveArgs,
                    targetCwd = targetCwd,
                    fallbackCommand = "",
                    fallbackArgs = "",
                    saveAsDefault = shouldSaveAsDefault,
                    clearDefault = shouldClearDefault,
                    displayCmdHint = compactResumeCmdLabel(effectiveCmd, targetProvider),
                    recordRecentPresetOnSuccess = compatible
                )
            }
        }
        actions.addView(btnCancel, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (10 * dp).toInt() })
        actions.addView(btnResume, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.5f))
        submitResumeBtnRef = btnResume
        updateSummaryAndPreview()
        root.addView(actions)

        ThemeHelper.applyBottomSheetInsets(
            root = root,
            baseBottomPaddingPx = (18 * dp).toInt(),
            scrollView = bodyScroll,
            imeScrollReserveDp = 175f
        )

        sheet.setContentView(root)
        sheet.setOnDismissListener {
            if (activeCustomResumeSheet === sheet) {
                activeCustomResumeSheet = null
            }
            completer.dispose()
            hideKeyboard()
        }
        ThemeHelper.safeShowSheet(this, sheet)
    }

    private fun applyResumeSourceBadge(tv: TextView, state: String) {
        when (state) {
            "locked" -> {
                tv.text = "已锁定"
                tv.setBackgroundResource(R.drawable.bg_resume_badge_locked)
                tv.setTextColor(ContextCompat.getColor(this, R.color.accent_blue_text))
                tv.setCompoundDrawablesRelativeWithIntrinsicBounds(R.drawable.bg_resume_ic_lock, 0, 0, 0)
            }
            "auto" -> {
                val dp = resources.displayMetrics.density
                val dotPx = (6 * dp).toInt().coerceAtLeast(4)
                val dot = GradientDrawable().apply {
                    shape = GradientDrawable.OVAL
                    setColor(ContextCompat.getColor(this@ChatActivity, R.color.status_green_text))
                    setBounds(0, 0, dotPx, dotPx)
                }
                tv.text = "自动识别"
                tv.setBackgroundResource(R.drawable.bg_resume_badge_auto)
                tv.setTextColor(ContextCompat.getColor(this, R.color.status_green_text))
                tv.setCompoundDrawablesRelative(dot, null, null, null)
            }
            else -> {
                tv.text = "系统默认"
                tv.setBackgroundResource(R.drawable.bg_resume_badge_default)
                tv.setTextColor(ContextCompat.getColor(this, R.color.text_secondary))
                tv.setCompoundDrawablesRelativeWithIntrinsicBounds(0, 0, 0, 0)
            }
        }
    }

    private fun isAbsoluteHostPath(path: String): Boolean {
        val t = path.trim()
        return t.startsWith("/") || Regex("^[A-Za-z]:[/\\\\]").containsMatchIn(t)
    }

    private fun normalizeComparableDir(dirPath: String): String {
        var s = dirPath.trim()
        if (s.isEmpty()) return ""
        s = s.replace('\\', '/')
        val isWinDrive = Regex("^[A-Za-z]:/").containsMatchIn(s) || Regex("^[A-Za-z]:$").matches(s)
        while (s.length > 1 && s.endsWith('/')) {
            if (isWinDrive && s.length == 3 && s[1] == ':') break
            s = s.dropLast(1)
        }
        if (isWinDrive) {
            if (s.length == 2 && s[1] == ':') s += "/"
            s = s.lowercase(Locale.US)
        }
        return s
    }

    private fun sameNormalizedDir(a: String, b: String): Boolean {
        val na = normalizeComparableDir(a)
        val nb = normalizeComparableDir(b)
        return na.isNotEmpty() && na == nb
    }

    private fun cacheResumeCwdProbeResult(dirPath: String, exists: Boolean, failed: Boolean) {
        val norm = normalizeComparableDir(dirPath)
        if (norm.isEmpty()) return
        resumeCwdExistsCache.put(
            "$boundHostId::$norm",
            ResumeCwdProbeEntry(exists = exists, failed = failed, atElapsedMs = SystemClock.elapsedRealtime())
        )
    }

    private fun markResumeCwdMissing(dirPath: String) {
        cacheResumeCwdProbeResult(dirPath, exists = false, failed = false)
    }

    private fun isResumeCwdMissing(dirPath: String): Boolean {
        val norm = normalizeComparableDir(dirPath)
        if (norm.isEmpty()) return false
        val entry = resumeCwdExistsCache.get("$boundHostId::$norm") ?: return false
        val age = SystemClock.elapsedRealtime() - entry.atElapsedMs
        return !entry.failed && age in 0L until 30_000L && !entry.exists
    }

    private fun probeResumeCwdExists(dirPath: String, onResolved: (() -> Unit)? = null) {
        val trimmed = dirPath.trim()
        if (trimmed.isEmpty() || !isAbsoluteHostPath(trimmed)) return
        val norm = normalizeComparableDir(trimmed)
        if (norm.isEmpty()) return
        val cacheKey = "$boundHostId::$norm"
        val cached = resumeCwdExistsCache.get(cacheKey)
        val now = SystemClock.elapsedRealtime()
        if (cached != null) {
            val ttl = if (cached.failed) 10_000L else 30_000L
            if (now - cached.atElapsedMs in 0L until ttl) return
        }
        if (!resumeCwdProbeInFlight.add(cacheKey)) return

        var queryPath = trimmed.trimEnd('/', '\\')
        if (Regex("^[A-Za-z]:$").matches(queryPath)) queryPath += "\\"
        if (queryPath.isEmpty()) queryPath = "/"

        val reqTag = HostTag(boundHostId, boundEpoch)
        scope.launch {
            try {
                val payload = withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.completeHostPath(
                        query = queryPath,
                        mode = "dir",
                        limit = 1,
                        hostTag = reqTag
                    )
                }
                if (isFinishing || isDestroyed || AgyChatApp.instance.currentHostEpoch() != boundEpoch) return@launch
                val exists = sameNormalizedDir(payload.baseDir, queryPath)
                resumeCwdExistsCache.put(
                    cacheKey,
                    ResumeCwdProbeEntry(exists = exists, failed = false, atElapsedMs = SystemClock.elapsedRealtime())
                )
                refreshResumeBarUi()
                onResolved?.invoke()
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: Throwable) {
                if (isFinishing || isDestroyed || AgyChatApp.instance.currentHostEpoch() != boundEpoch) return@launch
                resumeCwdExistsCache.put(
                    cacheKey,
                    ResumeCwdProbeEntry(exists = true, failed = true, atElapsedMs = SystemClock.elapsedRealtime())
                )
            } finally {
                resumeCwdProbeInFlight.remove(cacheKey)
            }
        }
    }

    private fun resolveSessionResumeMeta(convId: String): ResumeMetaView {
        val cleanId = convId.trim()
        if (cleanId.isEmpty()) return ResumeMetaView()
        AgyChatApp.instance.api.getCachedResumeMeta(boundHostId, cleanId)?.let { return it }
        val cached = ChatSessionStore.getCachedConversations(boundHostId) ?: return ResumeMetaView()
        val rawId = if (cleanId.startsWith("agy-desktop:")) cleanId.removePrefix("agy-desktop:") else cleanId
        val matchedConv = cached.conversations.firstOrNull { c ->
            c.conversationId == cleanId ||
                (c.conversationId.startsWith("agy-desktop:") && c.conversationId.removePrefix("agy-desktop:") == rawId) ||
                c.conversationId == rawId
        }
        if (matchedConv != null && matchedConv.resumeMeta().hasAny()) {
            return matchedConv.resumeMeta()
        }
        val matchedTab = cached.tabs.firstOrNull { t ->
            t.conversationId == cleanId ||
                (t.conversationId.startsWith("agy-desktop:") && t.conversationId.removePrefix("agy-desktop:") == rawId) ||
                t.conversationId == rawId
        }
        if (matchedTab != null && matchedTab.resumeMeta().hasAny()) {
            return matchedTab.resumeMeta()
        }
        return ResumeMetaView()
    }

    private fun resolveSessionEffectiveCwd(convId: String, meta: ResumeMetaView): String {
        if (meta.resumeCwd.isNotBlank()) return meta.resumeCwd.trim()
        if (cwd.isNotBlank()) return cwd.trim()
        val ctxCwd = warmSession.contextStats?.cwd.orEmpty().trim()
        if (ctxCwd.isNotEmpty()) return ctxCwd
        val cleanId = convId.trim()
        if (cleanId.isEmpty()) return ""
        val rawId = if (cleanId.startsWith("agy-desktop:")) cleanId.removePrefix("agy-desktop:") else cleanId
        val cached = ChatSessionStore.getCachedConversations(boundHostId) ?: return ""
        val matchedConv = cached.conversations.firstOrNull { c ->
            c.conversationId == cleanId ||
                (c.conversationId.startsWith("agy-desktop:") && c.conversationId.removePrefix("agy-desktop:") == rawId) ||
                c.conversationId == rawId
        }
        if (matchedConv != null && matchedConv.cwd.isNotBlank()) return matchedConv.cwd.trim()
        val matchedTab = cached.tabs.firstOrNull { t ->
            t.conversationId == cleanId ||
                (t.conversationId.startsWith("agy-desktop:") && t.conversationId.removePrefix("agy-desktop:") == rawId) ||
                t.conversationId == rawId
        }
        if (matchedTab != null && matchedTab.cwd.isNotBlank()) return matchedTab.cwd.trim()
        return ""
    }

    private fun containsSensitiveLaunchCredential(raw: String): Boolean {
        val text = raw.trim()
        if (text.isEmpty()) return false
        val sensitiveKeyPattern = Regex(
            "(?i)(?:^|[^a-z0-9])(api[_-]?key|token|secret|passwd|password|auth(?:orization)?|credential|cookie|private[_-]?key)(?:\\s*[:=]|\\b)"
        )
        val sensitiveValuePattern = Regex(
            "(?:(?i)\\b(?:Bearer|Basic)\\s+\\S+|\\bsk-|\\bghp_|\\bgho_|\\bgithub_pat_|\\bAIza|\\bAKIA|\\bASIA|\\bxox[baprs]?-|\\bglpat-|\\bhf_|\\bnpm_|\\beyJ[A-Za-z0-9_-]{6,})"
        )
        return sensitiveKeyPattern.containsMatchIn(text) || sensitiveValuePattern.containsMatchIn(text)
    }

    private fun hasDangerousSkipPermissionsArg(args: String): Boolean {
        if (args.isBlank()) return false
        val lower = args.lowercase(Locale.US)
        return Regex(
            """(?:^|\s)(?:--dangerously-skip-permissions|--dangerously-bypass-approvals-and-sandbox|--yolo|--full-auto|--approval-mode(?:=|\s+)never|--ask-for-approval(?:=|\s+)never|-a\s+never|--sandbox(?:=|\s+)danger-full-access)(?:\s|$)"""
        ).containsMatchIn(lower)
    }

    private fun compactShortDirForToast(path: String): String {
        val clean = path.trim()
        if (clean.length <= 42) return clean
        return clean.take(14) + "…" + clean.takeLast(24)
    }

    private fun resumeProviderForConversation(convId: String): String {
        val clean = convId.trim()
        return when {
            clean.startsWith("claude:") -> "claude"
            clean.startsWith("codex:") -> "codex"
            clean.startsWith("pi:") -> "pi"
            clean.startsWith("astudio:") -> "astudio"
            else -> "agy"
        }
    }

    private fun rawConversationIdForResume(convId: String): String {
        val clean = convId.trim()
        return when {
            clean.startsWith("agy-desktop:") -> clean.removePrefix("agy-desktop:")
            clean.startsWith("claude:") -> clean.removePrefix("claude:")
            clean.startsWith("codex:") -> clean.removePrefix("codex:")
            clean.startsWith("pi:") -> clean.removePrefix("pi:")
            clean.startsWith("astudio:") -> clean.removePrefix("astudio:")
            else -> clean
        }
    }

    private fun extractFirstLaunchToken(command: String): String {
        val trimmed = command.trim()
        if (trimmed.isEmpty()) return ""
        return if (trimmed[0] == '"' || trimmed[0] == '\'') {
            val quote = trimmed[0]
            val end = trimmed.indexOf(quote, startIndex = 1)
            if (end > 0) {
                trimmed.substring(1, end).trim()
            } else {
                trimmed.split(Regex("\\s+"), limit = 2).firstOrNull().orEmpty().trim('"', '\'').trim()
            }
        } else {
            trimmed.split(Regex("\\s+"), limit = 2).firstOrNull().orEmpty().trim('"', '\'').trim()
        }
    }

    private fun normalizeLaunchBinName(command: String): String {
        val firstToken = extractFirstLaunchToken(command)
        if (firstToken.isEmpty()) return ""
        val baseWithExt = firstToken.trimEnd('/', '\\').substringAfterLast('/').substringAfterLast('\\')
        var bin = baseWithExt.lowercase(Locale.US)
        for (ext in listOf(".exe", ".cmd", ".bat", ".ps1", ".mjs", ".js")) {
            if (bin.endsWith(ext)) {
                bin = bin.removeSuffix(ext)
            }
        }
        return bin
    }

    private fun isPureShellCommand(command: String): Boolean {
        val bin = normalizeLaunchBinName(command)
        return bin in setOf("pwsh", "powershell", "cmd", "bash", "sh", "zsh", "fish")
    }

    private fun inferKnownCliProvider(command: String): String? {
        val bin = normalizeLaunchBinName(command)
        if (bin.isEmpty()) return null
        return when {
            bin == "agy" || bin == "agx" || bin == "agxy" || bin.startsWith("antigravity") -> "agy"
            bin == "claude" || bin == "claude-code" -> "claude"
            bin == "codex" -> "codex"
            bin == "pi" -> "pi"
            else -> null
        }
    }

    private fun isResumeCommandCompatible(targetProvider: String, command: String): Boolean {
        val trimmed = command.trim()
        if (trimmed.isEmpty()) return false
        if (isPureShellCommand(trimmed)) return false
        val prov = inferKnownCliProvider(trimmed)
        return prov == null || prov == targetProvider
    }

    private fun compactResumeCmdLabel(command: String, fallbackProvider: String): String {
        val firstToken = extractFirstLaunchToken(command)
        if (firstToken.isEmpty()) return fallbackProvider
        val base = firstToken.trimEnd('/', '\\').substringAfterLast('/').substringAfterLast('\\')
        return base.ifBlank { fallbackProvider }
    }

    private fun buildResumePreviewCommand(convId: String, command: String, extraArgs: String): String {
        val prov = resumeProviderForConversation(convId)
        val rawId = rawConversationIdForResume(convId)
        val base = command.trim().ifEmpty { prov }
        val args = extraArgs.trim()
        val combined = if (args.isEmpty()) base else "$base $args"
        if (rawId.isEmpty()) return combined
        val lower = combined.lowercase(Locale.US)
        return when (prov) {
            "claude" -> if (!lower.contains("--resume") && !lower.contains(" -r ")) "$combined --resume $rawId" else combined
            "codex" -> if (!lower.contains("resume")) "$combined resume $rawId" else combined
            "pi" -> if (!lower.contains("--session")) "$combined --session $rawId" else combined
            else -> if (!lower.contains("--conversation") && !lower.contains("--resume") && !lower.contains(" -r ")) {
                "$combined --conversation $rawId"
            } else {
                combined
            }
        }
    }

    private fun refreshResumeBarUi() {
        if (isFinishing || isDestroyed) return
        val isAStudio = isCurrentAStudioSession()
        binding.btnResumeCustom.visibility = if (isAStudio) View.GONE else View.VISIBLE
        val showEchoCard = !isAStudio && conversationId.isNotBlank()
        binding.cardResumeMetaPreview.visibility = if (showEchoCard) View.VISIBLE else View.GONE

        if (showEchoCard) {
            val targetProvider = resumeProviderForConversation(conversationId)
            val meta = resolveSessionResumeMeta(conversationId)
            val (fbCmd, fbArgs) = resolveLocalFallbackResumeLaunch(conversationId)
            val effectiveCmd = meta.resumeCmd.ifBlank { fbCmd.ifBlank { targetProvider } }
            val effectiveArgs = if (meta.resumeCmd.isNotBlank()) {
                meta.effectiveArgs()
            } else if (fbCmd.isNotBlank()) {
                fbArgs
            } else {
                ""
            }
            val cmdDisplay = if (effectiveArgs.isBlank()) effectiveCmd else "$effectiveCmd $effectiveArgs"
            val effectiveCwd = resolveSessionEffectiveCwd(conversationId, meta)

            val badgeState = meta.badgeState()
            applyResumeSourceBadge(binding.tvResumeSourceBadge, badgeState)
            binding.tvResumeCmdPreview.text = cmdDisplay
            binding.tvResumeCwdPreview.text = effectiveCwd.ifBlank { "默认工作目录（自动识别）" }
            val hasRisk = hasDangerousSkipPermissionsArg(effectiveArgs)
            binding.tvResumeRiskHint.visibility = if (hasRisk) View.VISIBLE else View.GONE
            if (effectiveCwd.isNotBlank()) {
                probeResumeCwdExists(effectiveCwd)
            }
            val cwdMissing = effectiveCwd.isNotBlank() && isResumeCwdMissing(effectiveCwd)
            binding.tvResumeCwdMissingHint.visibility = if (cwdMissing) View.VISIBLE else View.GONE

            val sourceLabel = when (badgeState) {
                "locked" -> "已锁定"
                "auto" -> "自动识别"
                else -> "系统默认"
            }
            binding.cardResumeMetaPreview.contentDescription = buildString {
                append("恢复配置：").append(sourceLabel)
                append("，命令：").append(cmdDisplay)
                append("，目录：").append(effectiveCwd.ifBlank { "默认工作目录" })
                if (hasRisk) append("，含跳过权限确认模式")
                if (cwdMissing) append("，目录不存在，将回退默认")
                append("，点按自定义恢复")
            }
            binding.cardResumeMetaPreview.isEnabled = !isResumingConversation
            binding.cardResumeMetaPreview.alpha = if (isResumingConversation) 0.6f else 1f
        }

        if (isResumingConversation) {
            binding.btnResumeConv.isEnabled = false
            binding.btnResumeCustom.isEnabled = false
            return
        }
        binding.btnResumeConv.isEnabled = true
        binding.btnResumeCustom.isEnabled = !isAStudio
        if (conversationId.isBlank()) {
            binding.btnResumeConv.text = "一键恢复对话"
            return
        }
        if (isAStudio) {
            binding.btnResumeConv.text = "一键恢复 (AStudio)"
            return
        }
        val targetProvider = resumeProviderForConversation(conversationId)
        val meta = resolveSessionResumeMeta(conversationId)
        val (fbCmd, _) = resolveLocalFallbackResumeLaunch(conversationId)
        val label = compactResumeCmdLabel(meta.resumeCmd.ifBlank { fbCmd }, targetProvider)
        binding.btnResumeConv.text = "一键恢复 ($label)"
    }

    private fun resolveLocalFallbackResumeLaunch(convId: String): Pair<String, String> {
        val targetProvider = resumeProviderForConversation(convId)
        val app = AgyChatApp.instance
        val resumeDefault = app.getResumeDefaultPreset(targetProvider, boundHostId)
        if (resumeDefault != null && isResumeCommandCompatible(targetProvider, resumeDefault.command)) {
            return resumeDefault.command to resumeDefault.args
        }
        val savedCmd = app.getLaunchCommand(boundHostId).trim()
        val savedArgs = app.getLaunchArgs(boundHostId).trim()
        val savedProv = inferKnownCliProvider(savedCmd)
        if (targetProvider != "agy") {
            return if (savedProv == targetProvider) {
                savedCmd to savedArgs
            } else {
                "" to ""
            }
        }
        if (savedCmd.isEmpty() || (savedProv != null && savedProv != "agy")) {
            return "" to ""
        }
        return savedCmd to savedArgs
    }

    private fun resolveCustomResumePrefill(convId: String, serverMeta: ResumeMetaView): Pair<String, String> {
        val targetProvider = resumeProviderForConversation(convId)
        if (serverMeta.resumeCmd.isNotBlank() && isResumeCommandCompatible(targetProvider, serverMeta.resumeCmd)) {
            return serverMeta.resumeCmd to serverMeta.effectiveArgs()
        }
        val (fbCmd, fbArgs) = resolveLocalFallbackResumeLaunch(convId)
        if (fbCmd.isNotBlank()) {
            return fbCmd to fbArgs
        }
        return targetProvider to ""
    }

    private fun resumeConversation(
        command: String,
        args: String,
        targetCwd: String,
        fallbackCommand: String = "",
        fallbackArgs: String = "",
        saveAsDefault: Boolean = false,
        clearDefault: Boolean = false,
        displayCmdHint: String = "",
        recordRecentPresetOnSuccess: Boolean = false
    ) {
        if (conversationId.isBlank() || isResumingConversation) return
        val targetConv = conversationId
        val targetSession = warmSession
        val displayCmd = displayCmdHint.ifBlank {
            compactResumeCmdLabel(command.ifBlank { fallbackCommand }, resumeProviderForConversation(targetConv))
        }
        isResumingConversation = true
        binding.btnResumeConv.isEnabled = false
        binding.btnResumeCustom.isEnabled = false
        binding.cardResumeMetaPreview.isEnabled = false
        binding.cardResumeMetaPreview.alpha = 0.6f
        binding.btnResumeConv.text = "正在恢复 ($displayCmd)..."
        val reqTag = HostTag(boundHostId, boundEpoch)
        scope.launch {
            try {
                val res = withContext(Dispatchers.IO) {
                    AgyChatApp.instance.api.resumeConversation(
                        conversationId = targetConv,
                        cwd = targetCwd,
                        command = command,
                        args = args,
                        fallbackCommand = fallbackCommand,
                        fallbackArgs = fallbackArgs,
                        saveAsDefault = saveAsDefault,
                        clearDefault = clearDefault,
                        hostTag = reqTag
                    )
                }
                if (isFinishing || isDestroyed || AgyChatApp.instance.currentHostEpoch() != boundEpoch) return@launch
                if (recordRecentPresetOnSuccess) {
                    val prov = resumeProviderForConversation(targetConv)
                    val serverCmd = res.resumeCmd.trim()
                    val recCmd = if (serverCmd.isNotEmpty() && isResumeCommandCompatible(prov, serverCmd)) {
                        serverCmd
                    } else {
                        command.trim()
                    }
                    val recArgs = if (serverCmd.isNotEmpty() && isResumeCommandCompatible(prov, serverCmd)) {
                        res.resumeMeta().effectiveArgs()
                    } else {
                        args.trim()
                    }
                    if (recCmd.isNotEmpty() &&
                        isResumeCommandCompatible(prov, recCmd) &&
                        !containsSensitiveLaunchCredential(recCmd) &&
                        !containsSensitiveLaunchCredential(recArgs)
                    ) {
                        AgyChatApp.instance.recordRecentLaunchPreset(recCmd, recArgs, boundHostId)
                    }
                }
                val pid = res.wtPid
                val resolvedConvId = res.conversationId.trim().ifBlank { targetConv }
                if (res.cwd.isNotBlank()) {
                    cwd = res.cwd
                } else if (res.resumeCwd.isNotBlank()) {
                    cwd = res.resumeCwd
                } else if (targetCwd.isNotBlank()) {
                    cwd = targetCwd
                }
                val switchedConv = resolvedConvId != targetConv
                var shouldForceReconnect = !switchedConv
                if (switchedConv) {
                    if (activeSessionKind == "main" && conversationId == targetConv) {
                        if (isActivityStarted) {
                            boundPid = pid
                            rootBoundPid = pid
                            switchToConversation(resolvedConvId, rootTitle)
                        } else {
                            // Activity backgrounded mid-flight: let WS reconnect receive the new
                            // conversation_id and hand off via ChatSessionStore.pendingReplacement.
                            targetSession.boundPid = pid
                            boundPid = pid
                            rootBoundPid = pid
                            shouldForceReconnect = true
                        }
                    } else if (rootConversationId == targetConv) {
                        rootConversationId = resolvedConvId
                        rootBoundPid = pid
                    }
                } else {
                    targetSession.boundPid = pid
                    if (activeSessionKind == "main" && conversationId == targetConv) {
                        boundPid = pid
                        rootBoundPid = pid
                        if (isActivityStarted) {
                            SessionNotifier.setActiveChat(boundHostId, conversationId, boundPid)
                        }
                        updateModeBars()
                        renderQueuePanel()
                        ensureSlashCatalogLoaded(forceRefresh = false)
                        updateTeamBadgeUi()
                        ensureMentionTabsFresh(force = true)
                    } else if (rootConversationId == targetConv) {
                        rootBoundPid = pid
                    }
                }
                if (res.cwdFallback && res.origCwd.isNotBlank()) {
                    markResumeCwdMissing(res.origCwd)
                }
                val toastText = when {
                    res.cwdFallback && res.origCwd.isNotBlank() ->
                        "原目录不存在（${compactShortDirForToast(res.origCwd)}），已回退到默认目录恢复 (PID $pid)"
                    res.cwdFallback ->
                        "原目录已不存在，已降级到默认目录恢复 (PID $pid)"
                    clearDefault ->
                        "已清除锁定并恢复 (PID $pid)"
                    saveAsDefault ->
                        "已保存为该会话默认并恢复 (PID $pid)"
                    else ->
                        "已在电脑终端恢复 (PID $pid)"
                }
                Toast.makeText(
                    this@ChatActivity,
                    toastText,
                    if (res.cwdFallback) Toast.LENGTH_LONG else Toast.LENGTH_SHORT
                ).show()
                if (shouldForceReconnect) {
                    ChatSessionStore.forceReconnect(targetSession, pageSize)
                }
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (t is HostSwitchingException || isFinishing || isDestroyed) return@launch
                Toast.makeText(this@ChatActivity, "恢复失败: ${t.message}", Toast.LENGTH_LONG).show()
            } finally {
                isResumingConversation = false
                val app = AgyChatApp.instance
                if (!isFinishing && !isDestroyed &&
                    app.getActiveHostId() == boundHostId &&
                    app.currentHostEpoch() == boundEpoch
                ) {
                    refreshResumeBarUi()
                }
            }
        }
    }

    private fun showControlsMenu() {
        val groups = mutableListOf<GlobalMoreSheetHelper.MenuGroup>()

        // 1. 当前会话（搜索首位 + 置顶 + 精简去重，含终端控制与全局设置总数严格 ≤10 项）
        val sessionItems = mutableListOf<GlobalMoreSheetHelper.MenuItem>()
        sessionItems.add(
            GlobalMoreSheetHelper.MenuItem.Action(
                title = "搜索本会话消息",
                subtitle = "按关键词检索并快速定位到对应消息"
            ) { openChatSearch() }
        )
        if (conversationId.isNotBlank() || rootConversationId.isNotBlank() || boundPid > 0L || rootBoundPid > 0L) {
            sessionItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "会话文件",
                    subtitle = "按图片 / 文档 / 代码分类汇总与全量搜索本会话文件"
                ) { openSessionFilesSheet() }
            )
        }
        val curAlias = resolveCurrentSessionAlias()
        if (activeSessionKind == "main" && (conversationId.isNotBlank() || boundPid > 0L)) {
            val isPinned = resolveCurrentSessionPinned()
            sessionItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = if (isPinned) "取消置顶对话" else "置顶当前对话",
                    value = if (isPinned) "已置顶" else "",
                    subtitle = "将常用会话固定在首页顶部"
                ) { toggleCurrentSessionPin() }
            )
        }
        if (conversationId.isNotBlank() || rootConversationId.isNotBlank() || boundPid > 0L || rootBoundPid > 0L) {
            sessionItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "旁路提问（/btw）",
                    value = "无痕浮层",
                    subtitle = "不打断当前主线，在浮层快速旁路问答并可引用回主框"
                ) { openBtwSheet("") }
            )
        }
        if (activeSessionKind == "main" && (conversationId.isNotBlank() || boundPid > 0L)) {
            val curRole = resolveCurrentSessionRole()
            sessionItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "设置会话角色",
                    value = curRole?.badge ?: "未设置",
                    subtitle = if (curRole != null) {
                        val lockHint = if (curRole.enforcement == "guard_write") " · 写代码硬拦截已开" else ""
                        "当前角色：${curRole.name}$lockHint（点击修改或清除）"
                    } else {
                        "配置话事人 / 架构师 / 评审官 / 研发或自定义约束"
                    }
                ) { openSessionRoleSheet() }
            )
            sessionItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "名称与别名",
                    value = if (curAlias.isNotEmpty()) "@$curAlias" else "设置 / 复制短码",
                    subtitle = "编辑全局唯一 @别名、一键复制短码、修改或 AI 总结标题"
                ) { showEditTitleSheet(focusAlias = false) }
            )
            val curFedExp = resolveCurrentFedExposure()
            sessionItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "跨机接入设置",
                    value = if (curFedExp != null) {
                        "${FedUiHelper.tierShortLabel(curFedExp.tier)} · ${FedUiHelper.formatFedExposureRemaining(curFedExp.expiresAtMs, curFedExp.sessionLifetime)}"
                    } else {
                        "未暴露"
                    },
                    subtitle = "控制是否允许已配对电脑跨机接入本会话（默认零暴露）"
                ) { openFedExposureSheetForCurrentSession() }
            )
        }
        val isAStudio = isCurrentAStudioSession()
        if (isAStudio && activeSessionKind == "main" && conversationId.isNotBlank()) {
            sessionItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "切换 AStudio 模型 / 权限",
                    subtitle = "为当前会话选择模型、推理强度与权限模式"
                ) {
                    AStudioSheetHelper.showModelSheet(
                        activity = this,
                        scope = scope,
                        conversationId = conversationId,
                        sessionTitle = binding.tvChatTitle.text?.toString().orEmpty()
                    )
                }
            )
        }
        sessionItems.add(
            GlobalMoreSheetHelper.MenuItem.Action(
                title = "下载电脑文件",
                subtitle = "输入电脑绝对路径直接拉取"
            ) { showManualDownloadDialog() }
        )
        groups.add(GlobalMoreSheetHelper.MenuGroup(title = "当前会话", items = sessionItems))

        val subtitle = when (activeSessionKind) {
            "subagent" -> "子 Agent 会话 · 只读同步"
            "btw" -> "/btw 旁路对话 · 只读"
            else -> "当前对话 · 会话与设置"
        }
        GlobalMoreSheetHelper.show(
            context = this,
            scope = scope,
            pageSubtitle = subtitle,
            pageGroups = groups,
            includeDownloadsShortcut = false,
            collapseSystemSettings = true,
            routeKey = "more_chat",
            isRoot = true,
            reopenProvider = { showControlsMenu() }
        )
    }
}

object ChatFileExtractor {
    private val fileUriRe = Regex("""file:///[^\s)\]"'<>]+""", RegexOption.IGNORE_CASE)
    private val winPathRe = Regex("""(?<![A-Za-z0-9/\\])([A-Za-z]:\\[^\s"'<>|`*?\r\n]+?\.[A-Za-z0-9]{1,8})(?![A-Za-z0-9])""")

    private val highPriorityExts = setOf(
        "apk", "aab", "zip", "tar", "gz", "tgz", "7z", "rar",
        "pdf", "png", "jpg", "jpeg", "webp", "gif", "bmp", "svg",
        "mp4", "mov", "mp3", "wav",
        "doc", "docx", "xls", "xlsx", "ppt", "pptx", "csv",
        "exe", "msi", "deb", "dmg", "pkg"
    )
    private val mediumPriorityExts = setOf(
        "md", "txt", "log", "html", "htm", "json", "yaml", "yml", "ps1", "sh", "bat"
    )

    data class FileRef(val label: String, val remotePath: String, val tier: Int = 2)

    fun extract(markdown: String): List<FileRef> {
        if (markdown.isBlank()) return emptyList()
        val seen = LinkedHashSet<String>()
        val all = mutableListOf<FileRef>()

        fun addCandidate(raw: String) {
            val cleaned = raw.trim().trimEnd('.', ',', ';', ')', ']', '`', '。', '，')
            val noFrag = cleaned.substringBefore('#')
            val normKey = noFrag
                .removePrefix("file:///")
                .removePrefix("FILE:///")
                .replace('/', '\\')
                .lowercase(Locale.ROOT)
            if (normKey.isBlank() || !seen.add(normKey)) return
            val label = noFrag.substringAfterLast('/').substringAfterLast('\\')
            if (label.isBlank() || !label.contains('.')) return
            val ext = label.substringAfterLast('.', "").lowercase(Locale.ROOT)
            val tier = when {
                ext in highPriorityExts -> 0
                ext in mediumPriorityExts -> 1
                else -> 2
            }
            all.add(FileRef(label = label, remotePath = noFrag, tier = tier))
        }

        for (m in fileUriRe.findAll(markdown)) {
            addCandidate(m.value)
        }
        for (m in winPathRe.findAll(markdown)) {
            addCandidate(m.groupValues[1])
        }
        if (all.isEmpty()) return emptyList()

        // If downloadable deliverables (APK/archive/image/doc) are present, show them first
        // and omit low-priority source/icon XML files so they never clutter or crowd out APKs.
        val hasHigh = all.any { it.tier == 0 }
        val filtered = if (hasHigh) {
            all.filter { it.tier <= 1 }
        } else {
            all
        }
        return filtered
            .sortedBy { it.tier }
            .take(8)
    }
}

class ChatMessageAdapter(
    private val markwon: Markwon,
    private val scope: CoroutineScope,
    private val hostTagProvider: () -> HostTag,
    private var expandedToolIds: MutableSet<String>,
    private var expandedThinkingIds: MutableSet<String>,
    private var expandedRoundtableMsgIds: MutableSet<String> = mutableSetOf(),
    private val inlineAudioPlayer: ChatInlineAudioPlayer,
    private val selectionController: SelectionActionController,
    private val onSaveAudioFile: (String, String) -> Unit,
    private val onDownloadFile: (String, Long?) -> Unit,
    private val onPreviewImage: (String, List<String>) -> Unit,
    private val onOpenUrl: (String) -> Unit,
    private val onCopyText: (String) -> Unit,
    private val onFreeSelectText: (String, String, Long, String, Boolean, String, AgyChatItem?) -> Unit,
    private val onShareReply: (AgyChatItem) -> Unit,
    private val onQuoteItem: (AgyChatItem) -> Unit,
    private val onJumpToQuoteSeq: (Long) -> Unit,
    private val onCopyLocalPath: (LocalPathRef) -> Unit,
    private val onUserLongPress: (AgyChatItem) -> Unit,
    private val onOptimisticClick: (OptimisticPrompt) -> Unit,
    private val onLoadMoreClick: () -> Unit,
    private val protocolParseContextProvider: () -> AgentProtocolParseContext = { AgentProtocolParseContext() },
    private val onEnterRoundtable: (String, () -> Unit) -> Unit = { _, _ -> }
) : RecyclerView.Adapter<RecyclerView.ViewHolder>() {

    private var canQuote: Boolean = false

    data class InlineAudioCardRefs(
        val key: String,
        val btnPlayBg: GradientDrawable,
        val ivPlayIcon: ImageView,
        val pbPlayLoading: ProgressBar,
        val tvStatus: TextView,
        val progress: ProgressBar,
        var defaultSubText: String
    )

    companion object {
        private const val INLINE_AUDIO_PLAYING_GREEN_FILL = 0xFF15803D.toInt()
        private const val MARKDOWN_LRU_CAPACITY = 64
        private const val MAX_CACHEABLE_MARKDOWN_CHARS = 32_768

        fun applyInlineAudioCardState(
            refs: InlineAudioCardRefs,
            st: ChatInlineAudioPlayer.PlaybackState,
            ctx: Context
        ) {
            val isMine = st.activeKey == refs.key && st.phase != ChatInlineAudioPlayer.Phase.IDLE
            if (!isMine) {
                refs.ivPlayIcon.setImageResource(R.drawable.ic_play_arrow)
                refs.ivPlayIcon.visibility = View.VISIBLE
                refs.pbPlayLoading.visibility = View.GONE
                refs.btnPlayBg.setColor(ContextCompat.getColor(ctx, R.color.accent_blue))
                refs.progress.visibility = View.GONE
                refs.progress.isIndeterminate = false
                refs.progress.progress = 0
                refs.tvStatus.text = refs.defaultSubText
                refs.tvStatus.setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                return
            }
            when (st.phase) {
                ChatInlineAudioPlayer.Phase.LOADING -> {
                    refs.ivPlayIcon.visibility = View.GONE
                    refs.pbPlayLoading.visibility = View.VISIBLE
                    refs.btnPlayBg.setColor(ContextCompat.getColor(ctx, R.color.accent_blue))
                    refs.progress.visibility = View.VISIBLE
                    refs.progress.isIndeterminate = true
                    refs.tvStatus.text = "正在加载音频..."
                    refs.tvStatus.setTextColor(ContextCompat.getColor(ctx, R.color.accent_blue_text))
                }
                ChatInlineAudioPlayer.Phase.PLAYING -> {
                    refs.ivPlayIcon.setImageResource(R.drawable.ic_pause)
                    refs.ivPlayIcon.visibility = View.VISIBLE
                    refs.pbPlayLoading.visibility = View.GONE
                    refs.btnPlayBg.setColor(INLINE_AUDIO_PLAYING_GREEN_FILL)
                    refs.progress.visibility = View.VISIBLE
                    refs.progress.isIndeterminate = false
                    refs.progress.max = st.durationMs.coerceAtLeast(1)
                    refs.progress.progress = st.positionMs.coerceIn(0, refs.progress.max)
                    refs.tvStatus.text = "${ChatInlineAudioPlayer.formatTime(st.positionMs)} / ${ChatInlineAudioPlayer.formatTime(st.durationMs)} · 播放中"
                    refs.tvStatus.setTextColor(ContextCompat.getColor(ctx, R.color.status_green_text))
                }
                ChatInlineAudioPlayer.Phase.PAUSED -> {
                    refs.ivPlayIcon.setImageResource(R.drawable.ic_play_arrow)
                    refs.ivPlayIcon.visibility = View.VISIBLE
                    refs.pbPlayLoading.visibility = View.GONE
                    refs.btnPlayBg.setColor(ContextCompat.getColor(ctx, R.color.accent_blue))
                    refs.progress.visibility = View.VISIBLE
                    refs.progress.isIndeterminate = false
                    refs.progress.max = st.durationMs.coerceAtLeast(1)
                    refs.progress.progress = st.positionMs.coerceIn(0, refs.progress.max)
                    refs.tvStatus.text = "${ChatInlineAudioPlayer.formatTime(st.positionMs)} / ${ChatInlineAudioPlayer.formatTime(st.durationMs)} · 点击继续"
                    refs.tvStatus.setTextColor(ContextCompat.getColor(ctx, R.color.accent_blue_text))
                }
                ChatInlineAudioPlayer.Phase.IDLE -> Unit
            }
        }
    }

    fun setCanQuote(enabled: Boolean) {
        if (canQuote != enabled) {
            canQuote = enabled
            notifyDataSetChanged()
        }
    }

    fun rebindSessionSets(
        toolIds: MutableSet<String>,
        thinkingIds: MutableSet<String>,
        roundtableIds: MutableSet<String> = mutableSetOf()
    ) {
        expandedToolIds = toolIds
        expandedThinkingIds = thinkingIds
        expandedRoundtableMsgIds = roundtableIds
        expandedProtocolIds.clear()
        seqCardStates.clear()
    }

    private sealed class DisplayRow {
        abstract val stableId: String
        data class TimeDivider(val key: String, val tsMs: Long) : DisplayRow() {
            override val stableId: String get() = key
        }
        data class Single(val item: AgyChatItem) : DisplayRow() {
            override val stableId: String get() = item.id
        }
        data class ToolGroup(val groupKey: String, val items: List<AgyChatItem>) : DisplayRow() {
            override val stableId: String get() = groupKey
        }
    }

    private val items = mutableListOf<AgyChatItem>()
    private var displayRows: List<DisplayRow> = emptyList()
    private val optimistic = mutableListOf<OptimisticPrompt>()
    private var showHeader = false
    private var loadingMore = false
    private var showTypingFooter = false
    private var typingIsRunning = false
    private var planSteps: List<AgyPlanStep> = emptyList()
    private var planStepsCollapsed: Boolean = false
    var onTogglePlanSteps: (() -> Unit)? = null
    var onRealUserPositionsChanged: ((List<Int>) -> Unit)? = null

    private val expandedProtocolIds = LinkedHashMap<String, Boolean>(64, 0.75f, true)

    private fun setProtocolExpanded(key: String, expanded: Boolean) {
        if (expanded) {
            if (expandedProtocolIds.size >= 200 && !expandedProtocolIds.containsKey(key)) {
                expandedProtocolIds.keys.firstOrNull()?.let { expandedProtocolIds.remove(it) }
            }
            expandedProtocolIds[key] = true
        } else {
            expandedProtocolIds.remove(key)
        }
    }

    private fun roundtableExpandKey(item: AgyChatItem): String =
        item.id.ifBlank { "rt_seq:${item.seq}:${item.role}" }

    private fun protocolExpandKey(item: AgyChatItem): String =
        "${item.id.ifBlank { "seq:${item.seq}:${item.role}" }}:${item.content.hashCode()}"

    private val assistantMdImageRe = Regex("""!\[[^\]\r\n]{0,120}\]\([^)\r\n]{1,512}\)""")

    private fun parseProtocolText(
        role: String,
        rawContent: String,
        ctx: AgentProtocolParseContext
    ): ParsedAgentProtocolMessage? {
        if (!role.equals("user", ignoreCase = true)) return null
        val prefix = ChatQuoteHelper.parseUserMessagePrefix(rawContent)
        val (imagePaths, rawBodyText) = ChatImageHelper.extractUserImageRefs(prefix.remainingText)
        val inboundFed = FedUiHelper.parseInboundFedMessage(rawBodyText)
        val input = AgentProtocolMessageInput(
            role = role,
            text = rawBodyText,
            isVoice = prefix.isVoice,
            hasImages = imagePaths.isNotEmpty(),
            hasAttachments = prefix.localPaths.isNotEmpty(),
            hasQuote = prefix.quote != null || inboundFed != null
        )
        return AgentProtocolParser.parse(input, ctx)
    }

    private fun parseProtocolItem(item: AgyChatItem, ctx: AgentProtocolParseContext): ParsedAgentProtocolMessage? {
        if (item.roundtableMeta != null) {
            return AgentProtocolParser.parse(
                AgentProtocolMessageInput(
                    role = item.role,
                    text = item.content,
                    roundtableMeta = item.roundtableMeta
                ),
                ctx
            )
        }
        if (item.role.equals("assistant", ignoreCase = true)) {
            if (AgentProtocolParser.looksLikeLegacyRoundtableText(item.content)) {
                return AgentProtocolParser.parse(
                    AgentProtocolMessageInput(
                        role = item.role,
                        text = item.content
                    ),
                    ctx
                )
            }
            val prefix = ChatQuoteHelper.parseUserMessagePrefix(item.content)
            val (imagePaths, _) = ChatImageHelper.extractUserImageRefs(prefix.remainingText)
            val hasMarkdownImg = item.content.contains("![") && assistantMdImageRe.containsMatchIn(item.content)
            return AgentProtocolParser.parse(
                AgentProtocolMessageInput(
                    role = item.role,
                    text = item.content,
                    isVoice = prefix.isVoice,
                    hasImages = imagePaths.isNotEmpty() || hasMarkdownImg,
                    hasAttachments = prefix.localPaths.isNotEmpty(),
                    hasQuote = prefix.quote != null,
                    status = item.status
                ),
                ctx
            )
        }
        return parseProtocolText(item.role, item.content, ctx)
    }

    fun computeRealUserAdapterPositions(): List<Int> {
        val out = ArrayList<Int>()
        val ctx = protocolParseContextProvider()
        val headerOffset = if (showHeader) 1 else 0
        for (i in displayRows.indices) {
            val row = displayRows[i]
            if (row is DisplayRow.Single && row.item.role == "user") {
                if (!RoundtableV2Logic.isRoundtablePromptChatItem(row.item) &&
                    parseProtocolItem(row.item, ctx) == null
                ) {
                    out.add(headerOffset + i)
                }
            }
        }
        val optOffset = headerOffset + displayRows.size
        for (j in optimistic.indices) {
            val opt = optimistic[j]
            if (parseProtocolText("user", opt.text, ctx) == null) {
                out.add(optOffset + j)
            }
        }
        return out
    }

    private fun notifyRealUserPositions() {
        onRealUserPositionsChanged?.invoke(computeRealUserAdapterPositions())
    }

    fun expandProtocolAtAdapterPosition(adapterPos: Int): Boolean {
        val rowIdx = adapterPos - (if (showHeader) 1 else 0)
        if (rowIdx !in displayRows.indices) return false
        val row = displayRows[rowIdx] as? DisplayRow.Single ?: return false
        val item = row.item
        val ctx = protocolParseContextProvider()
        val parsed = parseProtocolItem(item, ctx) ?: return false
        if (parsed.isRoundtable) {
            val rtKey = roundtableExpandKey(item)
            if (expandedRoundtableMsgIds.contains(rtKey)) return false
            expandedRoundtableMsgIds.add(rtKey)
            notifyItemChanged(adapterPos)
            return true
        }
        val protoKey = protocolExpandKey(item)
        if (expandedProtocolIds[protoKey] == true) return false
        setProtocolExpanded(protoKey, true)
        notifyItemChanged(adapterPos)
        return true
    }

    fun updatePlanSteps(
        newPlanSteps: List<AgyPlanStep>,
        newCollapsed: Boolean,
        typing: Boolean = showTypingFooter,
        running: Boolean = typingIsRunning
    ) {
        val changed = planSteps != newPlanSteps || planStepsCollapsed != newCollapsed || typingIsRunning != running
        planSteps = newPlanSteps
        planStepsCollapsed = newCollapsed
        typingIsRunning = running
        if (changed && typing && showTypingFooter) {
            val pos = (if (showHeader) 1 else 0) + displayRows.size + optimistic.size
            notifyItemChanged(pos)
        }
    }

    fun oldestSeq(): Int? = items.firstOrNull()?.seq

    fun findPrecedingUserQuestion(target: AgyChatItem): String {
        val idx = when {
            target.id.isNotBlank() -> items.indexOfLast { it.id == target.id }
            target.seq > 0 -> items.indexOfLast { it.seq == target.seq }
            else -> -1
        }.let { found ->
            if (found >= 0) found else if (target.seq > 0) items.indexOfLast { it.seq == target.seq } else -1
        }
        if (idx <= 0) return ""
        for (i in (idx - 1) downTo 0) {
            val candidate = items[i]
            if (candidate.role == "user") {
                val parsed = ChatQuoteHelper.extractAll(candidate.content)
                return parsed.bodyText.ifBlank { if (parsed.isVoice) "" else candidate.content.trim() }
            }
        }
        return ""
    }

    data class SeqLocateResult(val adapterPos: Int, val collapsedToolGroupKey: String?)

    fun findRowBySeq(targetSeq: Int): SeqLocateResult? {
        if (targetSeq <= 0) return null
        val headerOffset = if (showHeader) 1 else 0
        displayRows.forEachIndexed { idx, row ->
            when (row) {
                is DisplayRow.TimeDivider -> Unit
                is DisplayRow.Single -> if (row.item.seq == targetSeq) {
                    return SeqLocateResult(headerOffset + idx, null)
                }
                is DisplayRow.ToolGroup -> if (row.items.any { it.seq == targetSeq }) {
                    val key = if (expandedToolIds.contains(row.groupKey)) null else row.groupKey
                    return SeqLocateResult(headerOffset + idx, key)
                }
            }
        }
        return null
    }

    fun findMatchingAdapterPositions(rawQuery: String): List<Int> {
        val tokens = rawQuery.trim()
            .split(Regex("\\s+"))
            .filter { it.isNotEmpty() }
            .distinctBy { it.lowercase(Locale.ROOT) }
            .take(5)
        if (tokens.isEmpty()) return emptyList()
        val headerOffset = if (showHeader) 1 else 0
        val matches = mutableListOf<Int>()
        fun containsAll(text: String): Boolean {
            if (text.isEmpty()) return false
            for (tok in tokens) {
                if (!text.contains(tok, ignoreCase = true)) return false
            }
            return true
        }
        fun itemMatches(it: AgyChatItem): Boolean {
            if (containsAll(it.content)) return true
            if (containsAll(it.thinking)) return true
            it.roundtableMeta?.let { meta ->
                if (containsAll(meta.topic) || containsAll(meta.summary)) return true
            }
            for (t in it.tools) {
                val combined = buildString {
                    if (t.name.isNotEmpty()) append(t.name).append(' ')
                    if (t.summary.isNotEmpty()) append(t.summary).append(' ')
                    if (t.argsPreview.isNotEmpty()) append(t.argsPreview).append(' ')
                    if (t.outputPreview.isNotEmpty()) append(t.outputPreview)
                }
                if (containsAll(combined)) return true
            }
            return false
        }
        displayRows.forEachIndexed { idx, row ->
            val hit = when (row) {
                is DisplayRow.TimeDivider -> false
                is DisplayRow.Single -> itemMatches(row.item)
                is DisplayRow.ToolGroup -> row.items.any { itemMatches(it) }
            }
            if (hit) {
                matches.add(headerOffset + idx)
            }
        }
        return matches
    }

    private fun isSameLocalDay(tsA: Long, tsB: Long): Boolean {
        val a = java.util.Calendar.getInstance().apply { timeInMillis = tsA }
        val b = java.util.Calendar.getInstance().apply { timeInMillis = tsB }
        return a.get(java.util.Calendar.YEAR) == b.get(java.util.Calendar.YEAR) &&
            a.get(java.util.Calendar.DAY_OF_YEAR) == b.get(java.util.Calendar.DAY_OF_YEAR)
    }

    private fun buildDisplayRows(src: List<AgyChatItem>): List<DisplayRow> {
        if (src.isEmpty()) return emptyList()
        val out = ArrayList<DisplayRow>(src.size + 8)
        var lastMsgTs = 0L
        var i = 0
        while (i < src.size) {
            if (src[i].role == "tool") {
                val start = i
                while (i < src.size && src[i].role == "tool") {
                    i++
                }
                if (i - start == 1) {
                    out.add(DisplayRow.Single(src[start]))
                } else {
                    val slice = src.subList(start, i).toList()
                    out.add(DisplayRow.ToolGroup("grp:${slice.first().id}", slice))
                }
            } else {
                val item = src[i]
                val tsMs = UiFormatHelper.parseIsoUtcMillis(item.createdAt) ?: 0L
                if (tsMs > 0L) {
                    val needDivider = lastMsgTs == 0L ||
                        kotlin.math.abs(tsMs - lastMsgTs) >= 5 * 60 * 1000L ||
                        !isSameLocalDay(tsMs, lastMsgTs)
                    if (needDivider) {
                        out.add(DisplayRow.TimeDivider("td:${item.id}", tsMs))
                    }
                    lastMsgTs = tsMs
                }
                out.add(DisplayRow.Single(item))
                i++
            }
        }
        return out
    }

    private fun dispatchDisplayRowDiff(oldRows: List<DisplayRow>, newRows: List<DisplayRow>, headerOffset: Int) {
        val diff = DiffUtil.calculateDiff(object : DiffUtil.Callback() {
            override fun getOldListSize(): Int = oldRows.size
            override fun getNewListSize(): Int = newRows.size
            override fun areItemsTheSame(oldPos: Int, newPos: Int): Boolean =
                oldRows[oldPos].stableId == newRows[newPos].stableId
            override fun areContentsTheSame(oldPos: Int, newPos: Int): Boolean =
                oldRows[oldPos] == newRows[newPos]
        }, false)
        displayRows = newRows
        diff.dispatchUpdatesTo(object : androidx.recyclerview.widget.ListUpdateCallback {
            override fun onInserted(position: Int, count: Int) = notifyItemRangeInserted(headerOffset + position, count)
            override fun onRemoved(position: Int, count: Int) = notifyItemRangeRemoved(headerOffset + position, count)
            override fun onMoved(fromPosition: Int, toPosition: Int) = notifyItemMoved(headerOffset + fromPosition, headerOffset + toPosition)
            override fun onChanged(position: Int, count: Int, payload: Any?) = notifyItemRangeChanged(headerOffset + position, count, payload)
        })
    }

    fun setLoadMoreState(hasMore: Boolean, loading: Boolean) {
        val hadHeader = showHeader
        showHeader = hasMore || loading
        loadingMore = loading
        when {
            !hadHeader && showHeader -> notifyItemInserted(0)
            hadHeader && !showHeader -> notifyItemRemoved(0)
            hadHeader && showHeader -> notifyItemChanged(0)
        }
        if (hadHeader != showHeader) {
            notifyRealUserPositions()
        }
    }

    fun replaceAll(
        newItems: List<AgyChatItem>,
        newOptimistic: List<OptimisticPrompt>,
        hasMore: Boolean,
        typing: Boolean,
        running: Boolean = typing,
        newPlanSteps: List<AgyPlanStep> = emptyList(),
        newPlanStepsCollapsed: Boolean = false
    ) {
        items.clear()
        items.addAll(newItems)
        displayRows = buildDisplayRows(items)
        optimistic.clear()
        optimistic.addAll(newOptimistic.map { it.copy() })
        showHeader = hasMore
        loadingMore = false
        showTypingFooter = typing
        typingIsRunning = running
        planSteps = newPlanSteps
        planStepsCollapsed = newPlanStepsCollapsed
        notifyDataSetChanged()
        notifyRealUserPositions()
    }

    fun prependOlder(older: List<AgyChatItem>, hasMore: Boolean): Int {
        val existingIds = items.map { it.id }.toHashSet()
        val toInsert = older.filter { existingIds.add(it.id) }
        val hadHeader = showHeader
        val willHaveHeader = hasMore
        loadingMore = false

        if (toInsert.isEmpty()) {
            setLoadMoreState(hasMore, false)
            return 0
        }

        val oldRows = displayRows
        items.addAll(0, toInsert)
        val newRows = buildDisplayRows(items)
        showHeader = willHaveHeader
        when {
            hadHeader && !willHaveHeader -> notifyItemRemoved(0)
            !hadHeader && willHaveHeader -> notifyItemInserted(0)
            hadHeader && willHaveHeader -> notifyItemChanged(0)
        }
        val headerOffset = if (willHaveHeader) 1 else 0
        dispatchDisplayRowDiff(oldRows, newRows, headerOffset)
        notifyRealUserPositions()
        return (newRows.size - oldRows.size).coerceAtLeast(0)
    }

    fun mergeTail(
        tail: List<AgyChatItem>,
        newOptimistic: List<OptimisticPrompt>,
        hasMore: Boolean,
        typing: Boolean,
        running: Boolean = typing,
        newPlanSteps: List<AgyPlanStep> = emptyList(),
        newPlanStepsCollapsed: Boolean = false
    ) {
        val idxById = HashMap<String, Int>(items.size)
        for (i in items.indices) {
            idxById[items[i].id] = i
        }
        var changed = false
        val toAppend = mutableListOf<AgyChatItem>()
        for (incoming in tail) {
            val idx = idxById[incoming.id]
            if (idx != null) {
                if (items[idx] != incoming) {
                    items[idx] = incoming
                    changed = true
                }
            } else {
                toAppend.add(incoming)
            }
        }
        if (toAppend.isNotEmpty()) {
            items.addAll(toAppend)
            changed = true
        }
        if (changed) {
            val oldRows = displayRows
            val newRows = buildDisplayRows(items)
            dispatchDisplayRowDiff(oldRows, newRows, if (showHeader) 1 else 0)
        }
        if (!hasMore && showHeader) {
            setLoadMoreState(false, false)
        }

        val optChanged = optimistic.size != newOptimistic.size ||
            optimistic.zip(newOptimistic).any { (a, b) ->
                a.id != b.id || a.status != b.status || a.errorMsg != b.errorMsg
            }
        val typingChanged = showTypingFooter != typing
        val stepsChanged = planSteps != newPlanSteps || planStepsCollapsed != newPlanStepsCollapsed || typingIsRunning != running
        planSteps = newPlanSteps
        planStepsCollapsed = newPlanStepsCollapsed
        typingIsRunning = running
        if (optChanged || typingChanged) {
            val tailStart = (if (showHeader) 1 else 0) + displayRows.size
            val oldTailCount = optimistic.size + (if (showTypingFooter) 1 else 0)
            optimistic.clear()
            optimistic.addAll(newOptimistic.map { it.copy() })
            showTypingFooter = typing
            val newTailCount = optimistic.size + (if (showTypingFooter) 1 else 0)
            val common = minOf(oldTailCount, newTailCount)
            if (common > 0) notifyItemRangeChanged(tailStart, common)
            if (newTailCount > oldTailCount) {
                notifyItemRangeInserted(tailStart + oldTailCount, newTailCount - oldTailCount)
            } else if (oldTailCount > newTailCount) {
                notifyItemRangeRemoved(tailStart + newTailCount, oldTailCount - newTailCount)
            }
        } else if (stepsChanged && showTypingFooter) {
            val pos = (if (showHeader) 1 else 0) + displayRows.size + optimistic.size
            notifyItemChanged(pos)
        }
        if (changed || optChanged) {
            notifyRealUserPositions()
        }
    }

    override fun getItemCount(): Int {
        var c = displayRows.size + optimistic.size
        if (showHeader) c++
        if (showTypingFooter) c++
        return c
    }

    override fun getItemViewType(position: Int): Int {
        var p = position
        if (showHeader) {
            if (p == 0) return 3
            p--
        }
        if (p < displayRows.size) {
            return when (val row = displayRows[p]) {
                is DisplayRow.TimeDivider -> 6
                is DisplayRow.ToolGroup -> 2
                is DisplayRow.Single -> when (row.item.role) {
                    "user" -> 0
                    "tool" -> 2
                    else -> 1
                }
            }
        }
        p -= displayRows.size
        if (p < optimistic.size) {
            return 5
        }
        return 4
    }

    override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): RecyclerView.ViewHolder {
        val inf = LayoutInflater.from(parent.context)
        return when (viewType) {
            3 -> {
                val tv = TextView(parent.context).apply {
                    layoutParams = ViewGroup.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    )
                    gravity = android.view.Gravity.CENTER
                    setPadding(24, 24, 24, 24)
                    textSize = 12f
                    setTextColor(ContextCompat.getColor(parent.context, R.color.text_muted))
                }
                LoadMoreVH(tv)
            }
            4 -> {
                val ctx = parent.context
                val dp = ctx.resources.displayMetrics.density
                val root = LinearLayout(ctx).apply {
                    layoutParams = RecyclerView.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    )
                    orientation = LinearLayout.VERTICAL
                    setPadding((14 * dp).toInt(), (6 * dp).toInt(), (14 * dp).toInt(), (10 * dp).toInt())
                }

                // Classic fallback row when no plan_steps exist
                val simpleRow = LinearLayout(ctx).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    setPadding(0, (2 * dp).toInt(), 0, (2 * dp).toInt())
                }
                val pbSimple = ProgressBar(ctx).apply { isIndeterminate = true }
                val tvSimple = TextView(ctx).apply {
                    text = "思考 / 处理中..."
                    textSize = 12.5f
                    setTextColor(ContextCompat.getColor(ctx, R.color.text_secondary))
                    setPadding((10 * dp).toInt(), 0, 0, 0)
                }
                simpleRow.addView(pbSimple, LinearLayout.LayoutParams((16 * dp).toInt(), (16 * dp).toInt()))
                simpleRow.addView(tvSimple)
                root.addView(simpleRow)

                // Structured plan_steps checklist card
                val stepsCard = LinearLayout(ctx).apply {
                    orientation = LinearLayout.VERTICAL
                    visibility = View.GONE
                    background = GradientDrawable().apply {
                        setColor(ContextCompat.getColor(ctx, R.color.bg_thinking))
                        setStroke((1 * dp).toInt().coerceAtLeast(1), ContextCompat.getColor(ctx, R.color.border_thinking))
                        cornerRadius = 12 * dp
                    }
                    setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
                }
                val headerRow = LinearLayout(ctx).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                val pbCard = ProgressBar(ctx).apply { isIndeterminate = true }
                val tvStaticDot = TextView(ctx).apply {
                    text = "∷"
                    textSize = 13f
                    gravity = Gravity.CENTER
                    setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                    visibility = View.GONE
                }
                val tvHeader = TextView(ctx).apply {
                    textSize = 12.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(ctx, R.color.text_primary))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                    setPadding((8 * dp).toInt(), 0, (8 * dp).toInt(), 0)
                }
                val tvChevron = TextView(ctx).apply {
                    text = "▾"
                    textSize = 13f
                    setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                }
                headerRow.addView(pbCard, LinearLayout.LayoutParams((15 * dp).toInt(), (15 * dp).toInt()))
                headerRow.addView(tvStaticDot, LinearLayout.LayoutParams((15 * dp).toInt(), ViewGroup.LayoutParams.WRAP_CONTENT))
                headerRow.addView(
                    tvHeader,
                    LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
                )
                headerRow.addView(tvChevron)
                stepsCard.addView(headerRow)

                val stepsList = LinearLayout(ctx).apply {
                    orientation = LinearLayout.VERTICAL
                    setPadding(0, (6 * dp).toInt(), 0, 0)
                }
                stepsCard.addView(stepsList)
                root.addView(
                    stepsCard,
                    LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    )
                )
                TypingVH(root, simpleRow, stepsCard, headerRow, pbCard, tvStaticDot, tvHeader, tvChevron, stepsList)
            }
            6 -> {
                val ctx = parent.context
                val dp = ctx.resources.displayMetrics.density
                val box = LinearLayout(ctx).apply {
                    layoutParams = RecyclerView.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    )
                    gravity = android.view.Gravity.CENTER
                    setPadding(0, (10 * dp).toInt(), 0, (4 * dp).toInt())
                }
                val tv = TextView(ctx).apply {
                    textSize = 11f
                    setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                    setBackgroundResource(R.drawable.bg_badge_version)
                    setPadding((10 * dp).toInt(), (3 * dp).toInt(), (10 * dp).toInt(), (3 * dp).toInt())
                }
                box.addView(tv)
                TimeDividerVH(box, tv)
            }
            0, 5 -> UserVH(ItemChatUserBinding.inflate(inf, parent, false))
            2 -> ToolVH(ItemChatToolBinding.inflate(inf, parent, false))
            else -> AssistantVH(ItemChatAssistantBinding.inflate(inf, parent, false))
        }
    }

    private var boundFileCardSeen = false
    private var fileCardsVersion: Long = 0L

    data class SeqCardUiState(
        var showSource: Boolean = false,
        var expanded: Boolean = false
    )

    // Per-Activity bounded caches (recreated on theme change & GC'd on Activity destroy)
    private val segmentCache = LruCache<String, List<MarkdownRichSegmenter.Segment>>(MARKDOWN_LRU_CAPACITY)
    private val proseSpannedCache = LruCache<String, Spanned>(MARKDOWN_LRU_CAPACITY)
    private val seqDiagramCache = LruCache<String, SeqParseResult>(48)
    private val seqCardStates = LinkedHashMap<String, SeqCardUiState>(64, 0.75f, true)

    private fun cachedParseSequenceDiagram(lang: String, code: String, closed: Boolean): SeqParseResult {
        if (!closed) {
            return SeqParseResult(ok = false, reason = SeqErrorReason.UNCLOSED, errorMessage = "时序图代码块尚未闭合")
        }
        val normalized = SequenceDiagramParser.normalizeSource(lang, code)
        if (normalized.length > MAX_CACHEABLE_MARKDOWN_CHARS) {
            return SequenceDiagramParser.parse(normalized, closed = true)
        }
        seqDiagramCache.get(normalized)?.let { return it }
        val parsed = SequenceDiagramParser.parse(normalized, closed = true)
        seqDiagramCache.put(normalized, parsed)
        return parsed
    }

    private fun getOrCreateSeqCardState(key: String): SeqCardUiState {
        seqCardStates[key]?.let { return it }
        if (seqCardStates.size >= 200) {
            val eldestKey = seqCardStates.keys.firstOrNull()
            if (eldestKey != null) seqCardStates.remove(eldestKey)
        }
        return SeqCardUiState().also { seqCardStates[key] = it }
    }

    private fun cachedSplitSegments(markdown: String): List<MarkdownRichSegmenter.Segment> {
        if (markdown.length > MAX_CACHEABLE_MARKDOWN_CHARS) {
            return MarkdownRichSegmenter.splitSegments(markdown)
        }
        segmentCache.get(markdown)?.let { return it }
        val parsed = MarkdownRichSegmenter.splitSegments(markdown)
        segmentCache.put(markdown, parsed)
        return parsed
    }

    private fun applyCachedMarkdown(tv: TextView, prose: String) {
        if (prose.length > MAX_CACHEABLE_MARKDOWN_CHARS) {
            markwon.setMarkdown(tv, prose)
            return
        }
        val cached = proseSpannedCache.get(prose) ?: markwon.toMarkdown(prose).also {
            proseSpannedCache.put(prose, it)
        }
        // Always wrap cached Spanned in a fresh SpannableStringBuilder copy so two TextViews
        // never share a mutable Spannable (preventing selection & span crosstalk).
        markwon.setParsedMarkdown(tv, SpannableStringBuilder(cached))
    }

    fun hasAnyBoundFileCards(): Boolean = boundFileCardSeen

    fun refreshFileCards() {
        fileCardsVersion += 1L
        notifyDataSetChanged()
    }

    override fun onBindViewHolder(holder: RecyclerView.ViewHolder, position: Int) {
        var p = position
        if (showHeader) {
            if (p == 0) {
                val tv = (holder as LoadMoreVH).tv
                tv.text = if (loadingMore) "正在加载更早消息..." else "↓ 下拉或点击加载更早消息"
                tv.setOnClickListener { if (!loadingMore) onLoadMoreClick() }
                return
            }
            p--
        }
        if (p < displayRows.size) {
            when (val row = displayRows[p]) {
                is DisplayRow.TimeDivider -> {
                    (holder as TimeDividerVH).tv.text = UiFormatHelper.formatDividerTime(row.tsMs)
                }
                is DisplayRow.ToolGroup -> {
                    (holder as ToolVH).bindGroup(row.groupKey, row.items, expandedToolIds, onCopyText) { t, txt ->
                        onFreeSelectText(t, txt, 0L, "", false, "", null)
                    }
                }
                is DisplayRow.Single -> {
                    val item = row.item
                    when (holder) {
                        is UserVH -> {
                            val protoCtx = protocolParseContextProvider()
                            val protoMsg = parseProtocolItem(item, protoCtx)
                            val isRoundtableCard = protoMsg?.isRoundtable == true
                            val rtKey = if (isRoundtableCard) roundtableExpandKey(item) else ""
                            val protoKey = protocolExpandKey(item)
                            val isExpanded = when {
                                protoMsg == null -> false
                                isRoundtableCard -> expandedRoundtableMsgIds.contains(rtKey)
                                else -> expandedProtocolIds[protoKey] == true
                            }
                            holder.bindReal(
                                item = item,
                                scope = scope,
                                hostTag = hostTagProvider(),
                                protocolMessage = protoMsg,
                                protocolExpanded = isExpanded,
                                onProtocolToggleExpanded = { exp ->
                                    if (isRoundtableCard) {
                                        if (exp) expandedRoundtableMsgIds.add(rtKey) else expandedRoundtableMsgIds.remove(rtKey)
                                    } else {
                                        setProtocolExpanded(protoKey, exp)
                                    }
                                },
                                onEnterRoundtable = if (isRoundtableCard) {
                                    { rtId ->
                                        onEnterRoundtable(rtId) {
                                            if (expandedRoundtableMsgIds.add(rtKey)) {
                                                val pos = holder.bindingAdapterPosition
                                                if (pos != RecyclerView.NO_POSITION) notifyItemChanged(pos)
                                            }
                                        }
                                    }
                                } else {
                                    null
                                },
                                onCopyRawText = onCopyText,
                                onPreviewImage = onPreviewImage,
                                onOpenUrl = onOpenUrl,
                                onJumpToQuoteSeq = onJumpToQuoteSeq,
                                onCopyLocalPath = onCopyLocalPath,
                                onUserLongPress = onUserLongPress
                            )
                        }
                        is AssistantVH -> {
                            val protoMsg = parseProtocolItem(item, protocolParseContextProvider())
                            if (protoMsg != null && protoMsg.isRoundtable) {
                                val rtKey = roundtableExpandKey(item)
                                holder.bindRoundtable(
                                    item = item,
                                    roundtableMessage = protoMsg,
                                    expanded = expandedRoundtableMsgIds.contains(rtKey),
                                    markdownApplier = ::applyCachedMarkdown,
                                    selectionController = selectionController,
                                    onToggleExpanded = { exp ->
                                        if (exp) expandedRoundtableMsgIds.add(rtKey) else expandedRoundtableMsgIds.remove(rtKey)
                                    },
                                    onEnterRoundtable = { rtId ->
                                        onEnterRoundtable(rtId) {
                                            if (expandedRoundtableMsgIds.add(rtKey)) {
                                                val pos = holder.bindingAdapterPosition
                                                if (pos != RecyclerView.NO_POSITION) notifyItemChanged(pos)
                                            }
                                        }
                                    },
                                    onOpenUrl = onOpenUrl,
                                    onCopyText = onCopyText
                                )
                            } else if (protoMsg != null && protoMsg.isOutboundReceipt) {
                                val protoKey = protocolExpandKey(item)
                                holder.bindOutboundReceipt(
                                    item = item,
                                    receiptMessage = protoMsg,
                                    expanded = expandedProtocolIds[protoKey] == true,
                                    markwon = markwon,
                                    segmentSplitter = ::cachedSplitSegments,
                                    markdownApplier = ::applyCachedMarkdown,
                                    expandedThinkingSet = expandedThinkingIds,
                                    selectionController = selectionController,
                                    onToggleExpanded = { exp ->
                                        setProtocolExpanded(protoKey, exp)
                                    },
                                    onOpenUrl = onOpenUrl,
                                    onCopyText = onCopyText
                                )
                            } else {
                                holder.bind(
                                    item = item,
                                    markwon = markwon,
                                    segmentSplitter = ::cachedSplitSegments,
                                    markdownApplier = ::applyCachedMarkdown,
                                    seqDiagramParser = ::cachedParseSequenceDiagram,
                                    seqCardStateProvider = ::getOrCreateSeqCardState,
                                    scope = scope,
                                    hostTag = hostTagProvider(),
                                    expandedSet = expandedThinkingIds,
                                    canQuote = canQuote,
                                    selectionController = selectionController,
                                    onDownloadFile = onDownloadFile,
                                    onPreviewImage = onPreviewImage,
                                    onOpenUrl = onOpenUrl,
                                    onCopyText = onCopyText,
                                    onFreeSelectText = onFreeSelectText,
                                    onQuoteItem = onQuoteItem,
                                    onShareReply = onShareReply,
                                    inlineAudioPlayer = inlineAudioPlayer,
                                    onSaveAudioFile = onSaveAudioFile,
                                    fileCardsVersion = fileCardsVersion,
                                    onFileCardBound = { boundFileCardSeen = true }
                                )
                            }
                        }
                        is ToolVH -> holder.bind(item, expandedToolIds, onCopyText) { t, txt ->
                            onFreeSelectText(t, txt, 0L, "", false, "", null)
                        }
                    }
                }
            }
            return
        }
        p -= displayRows.size
        if (p < optimistic.size) {
            (holder as UserVH).bindOptimistic(
                opt = optimistic[p],
                scope = scope,
                hostTag = hostTagProvider(),
                onPreviewImage = onPreviewImage,
                onJumpToQuoteSeq = onJumpToQuoteSeq,
                onCopyLocalPath = onCopyLocalPath,
                onOptimisticClick = onOptimisticClick
            )
            return
        }
        if (holder is TypingVH) {
            holder.bind(planSteps, planStepsCollapsed, typingIsRunning, onTogglePlanSteps)
        }
    }

    override fun onViewRecycled(holder: RecyclerView.ViewHolder) {
        super.onViewRecycled(holder)
        if (holder is AssistantVH) {
            holder.unbindSelection(selectionController)
        }
    }

    class LoadMoreVH(val tv: TextView) : RecyclerView.ViewHolder(tv)
    class TypingVH(
        view: View,
        private val simpleRow: View,
        private val stepsCard: View,
        private val headerRow: View,
        private val pbCard: ProgressBar,
        private val tvStaticDot: TextView,
        private val tvHeader: TextView,
        private val tvChevron: TextView,
        private val stepsList: LinearLayout
    ) : RecyclerView.ViewHolder(view) {
        private var boundSteps: List<AgyPlanStep>? = null
        private var boundCollapsed: Boolean? = null
        private var boundRunning: Boolean? = null

        fun bind(
            steps: List<AgyPlanStep>,
            collapsed: Boolean,
            isRunning: Boolean,
            onToggle: (() -> Unit)?
        ) {
            headerRow.setOnClickListener { onToggle?.invoke() }
            if (steps.isEmpty()) {
                boundSteps = emptyList()
                boundCollapsed = false
                boundRunning = isRunning
                simpleRow.visibility = if (isRunning) View.VISIBLE else View.GONE
                stepsCard.visibility = View.GONE
                return
            }
            simpleRow.visibility = View.GONE
            stepsCard.visibility = View.VISIBLE
            if (boundSteps == steps && boundCollapsed == collapsed && boundRunning == isRunning) return
            boundSteps = steps
            boundCollapsed = collapsed
            boundRunning = isRunning

            val ctx = itemView.context
            val dp = ctx.resources.displayMetrics.density
            val doneCount = steps.count { it.status == "done" }
            val hasFailed = steps.any { it.status == "failed" }
            val activeStep = steps.firstOrNull { it.status == "in_progress" }
            val statusLabel = when {
                isRunning -> "思考 / 处理中..."
                hasFailed -> "存在失败步骤"
                else -> "进行中步骤"
            }
            val suffix = if (collapsed && activeStep != null) activeStep.title else statusLabel
            pbCard.visibility = if (isRunning) View.VISIBLE else View.GONE
            tvStaticDot.visibility = if (isRunning) View.GONE else View.VISIBLE
            tvStaticDot.setTextColor(
                ContextCompat.getColor(
                    ctx,
                    if (hasFailed) R.color.status_red_text else R.color.text_muted
                )
            )
            tvHeader.text = "$doneCount/${steps.size} steps · $suffix"
            tvChevron.text = if (collapsed) "▸" else "▾"
            stepsList.visibility = if (collapsed) View.GONE else View.VISIBLE

            if (collapsed) return
            stepsList.removeAllViews()
            val iconWidth = (18 * dp).toInt()
            val rowPadV = (2.5f * dp).toInt()
            for (step in steps) {
                val row = LinearLayout(ctx).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.TOP
                    setPadding(0, rowPadV, 0, rowPadV)
                }
                val (symbol, iconColor, textColor, isBold, strike) = when (step.status) {
                    "done" -> StepStyle("✓", R.color.status_green_text, R.color.text_secondary, false, false)
                    "in_progress" -> StepStyle("●", R.color.accent_blue_text, R.color.text_primary, true, false)
                    "failed" -> StepStyle("✕", R.color.status_red_text, R.color.status_red_text, true, false)
                    "skipped" -> StepStyle("–", R.color.text_muted, R.color.text_muted, false, true)
                    else -> StepStyle("○", R.color.text_muted, R.color.text_muted, false, false)
                }
                val tvIcon = TextView(ctx).apply {
                    text = symbol
                    textSize = 12f
                    gravity = Gravity.CENTER_HORIZONTAL
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(ctx, iconColor))
                }
                val tvTitle = TextView(ctx).apply {
                    text = step.title
                    textSize = 12.5f
                    setLineSpacing(2 * dp, 1f)
                    setTextColor(ContextCompat.getColor(ctx, textColor))
                    if (isBold) setTypeface(null, Typeface.BOLD)
                    if (strike) paintFlags = paintFlags or Paint.STRIKE_THRU_TEXT_FLAG
                }
                row.addView(tvIcon, LinearLayout.LayoutParams(iconWidth, ViewGroup.LayoutParams.WRAP_CONTENT))
                row.addView(
                    tvTitle,
                    LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                        marginStart = (4 * dp).toInt()
                    }
                )
                stepsList.addView(row)
            }
        }

        private data class StepStyle(
            val symbol: String,
            val iconColorRes: Int,
            val textColorRes: Int,
            val bold: Boolean,
            val strike: Boolean
        )
    }
    class TimeDividerVH(view: View, val tv: TextView) : RecyclerView.ViewHolder(view)

    class UserVH(private val b: ItemChatUserBinding) : RecyclerView.ViewHolder(b.root) {
        private companion object {
            val PROTO_PATH_LINE_SUFFIX_RE = Regex(":\\d+(?:-\\d+)?$")
            val PROTO_WIN_ABS_PATH_RE = Regex("^[A-Za-z]:[/\\\\].+")
        }

        private var boundImageKey: String = ""
        private var allImagesLoaded: Boolean = false
        private var boundProtocolKey: String = ""

        private fun bindImageStrip(
            imagePaths: List<String>,
            scope: CoroutineScope,
            hostTag: HostTag,
            onPreviewImage: (String, List<String>) -> Unit
        ) {
            if (imagePaths.isEmpty()) {
                boundImageKey = ""
                allImagesLoaded = false
                b.scrollUserImages.visibility = View.GONE
                b.llUserImages.removeAllViews()
                return
            }
            val key = "${hostTag.hostId}|${imagePaths.joinToString("\u0000")}"
            if (key == boundImageKey && allImagesLoaded && b.scrollUserImages.visibility == View.VISIBLE) {
                return
            }
            boundImageKey = key
            var missingCount = 0
            b.scrollUserImages.visibility = View.VISIBLE
            b.llUserImages.removeAllViews()

            val ctx = b.root.context
            val dp = ctx.resources.displayMetrics.density
            val thumbPx = (108 * dp).toInt()
            for ((idx, remotePath) in imagePaths.withIndex()) {
                val frame = FrameLayout(ctx).apply {
                    setBackgroundResource(R.drawable.bg_code_card)
                    clipToOutline = true
                    setOnClickListener { onPreviewImage(remotePath, imagePaths) }
                }
                val iv = ImageView(ctx).apply {
                    scaleType = ImageView.ScaleType.CENTER_CROP
                    setBackgroundColor(ContextCompat.getColor(ctx, R.color.bg_code_header))
                    tag = remotePath
                }
                frame.addView(iv, FrameLayout.LayoutParams(thumbPx, thumbPx))
                b.llUserImages.addView(
                    frame,
                    LinearLayout.LayoutParams(thumbPx, thumbPx).apply {
                        if (idx > 0) marginStart = (6 * dp).toInt()
                    }
                )

                val cached = ChatImageHelper.getCachedThumbnail(hostTag.hostId, remotePath)
                if (cached != null) {
                    iv.setImageBitmap(cached)
                } else {
                    missingCount++
                    scope.launch {
                        val bmp = ChatImageHelper.loadRemoteThumbnail(
                            AgyChatApp.instance.api,
                            hostTag,
                            remotePath
                        )
                        if (bmp != null &&
                            boundImageKey == key &&
                            iv.tag == remotePath &&
                            AgyChatApp.instance.currentHostEpoch() == hostTag.epoch
                        ) {
                            iv.setImageBitmap(bmp)
                            if (imagePaths.all { ChatImageHelper.getCachedThumbnail(hostTag.hostId, it) != null }) {
                                allImagesLoaded = true
                            }
                        }
                    }
                }
            }
            allImagesLoaded = (missingCount == 0)
        }

        private fun bindQuoteAndLocalPaths(
            quote: PendingQuote?,
            localPaths: List<LocalPathRef>,
            hasBodyText: Boolean,
            onJumpToQuoteSeq: (Long) -> Unit,
            onCopyLocalPath: (LocalPathRef) -> Unit
        ) {
            val ctx = b.root.context
            val dp = ctx.resources.displayMetrics.density

            if (quote != null) {
                b.boxUserQuote.visibility = View.VISIBLE
                val seqPart = if (quote.seq > 0L) " · #${quote.seq}" else ""
                val arrow = if (quote.seq > 0L) " ↗\uFE0E" else ""
                b.tvUserQuoteHeader.text = "回复 ${ChatQuoteHelper.roleLabel(quote.role)}$seqPart$arrow"
                b.tvUserQuoteBody.text = quote.excerpt
                b.boxUserQuote.isClickable = quote.seq > 0L
                b.boxUserQuote.isFocusable = quote.seq > 0L
                b.boxUserQuote.setOnClickListener(
                    if (quote.seq > 0L) View.OnClickListener { onJumpToQuoteSeq(quote.seq) } else null
                )
            } else {
                b.boxUserQuote.visibility = View.GONE
                b.boxUserQuote.setOnClickListener(null)
            }

            if (localPaths.isNotEmpty()) {
                b.scrollUserLocalPaths.visibility = View.VISIBLE
                b.scrollUserLocalPaths.scrollTo(0, 0)
                val lpScroll = b.scrollUserLocalPaths.layoutParams as? ViewGroup.MarginLayoutParams
                if (lpScroll != null) {
                    val wantTop = if (quote != null) (6 * dp).toInt() else 0
                    if (lpScroll.topMargin != wantTop) {
                        lpScroll.topMargin = wantTop
                        b.scrollUserLocalPaths.layoutParams = lpScroll
                    }
                }
                b.llUserLocalPaths.removeAllViews()
                val maxChipW = (220 * dp).toInt()
                localPaths.forEachIndexed { idx, ref ->
                    val label = ChatQuoteHelper.displayPathBaseName(ref.path)
                    val pathTextColor = ContextCompat.getColor(ctx, R.color.text_user_bubble)
                    val chip = TextView(ctx).apply {
                        text = label
                        textSize = 11.5f
                        maxLines = 1
                        maxWidth = maxChipW
                        ellipsize = TextUtils.TruncateAt.MIDDLE
                        gravity = Gravity.CENTER_VERTICAL
                        setTextColor(pathTextColor)
                        UiFormatHelper.applyTintedChipStartIcon(
                            this,
                            if (ref.isDir) R.drawable.ic_fed_folder else R.drawable.ic_copy,
                            pathTextColor,
                            sizeDp = 12f,
                            gapDp = 4f
                        )
                        setBackgroundResource(R.drawable.bg_user_path_pill)
                        setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                        setOnClickListener { onCopyLocalPath(ref) }
                    }
                    val chipLp = LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.WRAP_CONTENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    ).apply {
                        if (idx > 0) marginStart = (6 * dp).toInt()
                    }
                    b.llUserLocalPaths.addView(chip, chipLp)
                }
            } else {
                b.scrollUserLocalPaths.visibility = View.GONE
                b.llUserLocalPaths.removeAllViews()
            }

            val hasAbove = quote != null || localPaths.isNotEmpty()
            val lpBody = b.tvUserContent.layoutParams as? ViewGroup.MarginLayoutParams
            if (lpBody != null) {
                val wantTop = if (hasAbove && hasBodyText) (6 * dp).toInt() else 0
                if (lpBody.topMargin != wantTop) {
                    lpBody.topMargin = wantTop
                    b.tvUserContent.layoutParams = lpBody
                }
            }
            b.boxUserBubble.visibility = if (hasAbove || hasBodyText) View.VISIBLE else View.GONE
        }

        fun bindReal(
            item: AgyChatItem,
            scope: CoroutineScope,
            hostTag: HostTag,
            protocolMessage: ParsedAgentProtocolMessage? = null,
            protocolExpanded: Boolean = false,
            onProtocolToggleExpanded: ((Boolean) -> Unit)? = null,
            onEnterRoundtable: ((String) -> Unit)? = null,
            onCopyRawText: ((String) -> Unit)? = null,
            onPreviewImage: (String, List<String>) -> Unit,
            onOpenUrl: (String) -> Unit,
            onJumpToQuoteSeq: (Long) -> Unit,
            onCopyLocalPath: (LocalPathRef) -> Unit,
            onUserLongPress: (AgyChatItem) -> Unit
        ) {
            if (protocolMessage != null) {
                val ctx = b.root.context
                val isDark = ThemeHelper.isNightMode(ctx)
                b.llUserBubbleGroup.visibility = View.GONE
                b.boxUserProtocolCard.visibility = View.VISIBLE
                val renderKey = "${item.id}:${item.content.hashCode()}:${protocolMessage.isRoundtable}:${protocolMessage.roundtableId}:${protocolMessage.title}:${protocolMessage.badgeLabel}:${protocolMessage.roundtablePhaseLabel}:$isDark:$protocolExpanded"
                if (boundProtocolKey != renderKey || b.boxUserProtocolCard.childCount == 0) {
                    boundProtocolKey = renderKey
                    b.boxUserProtocolCard.removeAllViews()
                    val cardView = AgentProtocolCardViewHelper.createProtocolCardView(
                        context = ctx,
                        parsed = protocolMessage,
                        initiallyExpanded = protocolExpanded,
                        onToggleExpanded = { exp ->
                            boundProtocolKey = "${item.id}:${item.content.hashCode()}:${protocolMessage.isRoundtable}:${protocolMessage.roundtableId}:${protocolMessage.title}:${protocolMessage.badgeLabel}:${protocolMessage.roundtablePhaseLabel}:$isDark:$exp"
                            onProtocolToggleExpanded?.invoke(exp)
                        },
                        onPathClick = { path ->
                            val trimmedPath = path.trim()
                            val cleanPath = PROTO_PATH_LINE_SUFFIX_RE.replace(trimmedPath, "")
                            val isAbsolute = cleanPath.startsWith("file://", ignoreCase = true) ||
                                PROTO_WIN_ABS_PATH_RE.matches(cleanPath) ||
                                (cleanPath.startsWith("/") && !cleanPath.startsWith("//"))
                            if (isAbsolute) {
                                onOpenUrl(cleanPath)
                            } else {
                                val cm = ctx.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                                cm?.setPrimaryClip(ClipData.newPlainText("File Path", trimmedPath))
                                Toast.makeText(ctx, "已复制路径", Toast.LENGTH_SHORT).show()
                            }
                        },
                        onCopyRaw = { raw ->
                            val toCopy = if (protocolMessage.isRoundtable) protocolMessage.bodyText else item.content
                            if (onCopyRawText != null) onCopyRawText(toCopy)
                            else {
                                val cm = ctx.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                                cm?.setPrimaryClip(ClipData.newPlainText("Agent Protocol", if (protocolMessage.isRoundtable) toCopy else raw))
                                Toast.makeText(ctx, "已复制文本", Toast.LENGTH_SHORT).show()
                            }
                        },
                        onEnterRoundtable = onEnterRoundtable
                    )
                    val longClick = View.OnLongClickListener {
                        onUserLongPress(item)
                        true
                    }
                    cardView.setOnLongClickListener(longClick)
                    val vg = cardView as? ViewGroup
                    vg?.getChildAt(0)?.setOnLongClickListener(longClick)
                    if (protocolMessage.isRoundtable) {
                        vg?.getChildAt(1)?.setOnLongClickListener(longClick)
                    }
                    b.boxUserProtocolCard.addView(
                        cardView,
                        FrameLayout.LayoutParams(
                            ViewGroup.LayoutParams.MATCH_PARENT,
                            ViewGroup.LayoutParams.WRAP_CONTENT
                        )
                    )
                }
                return
            }

            if (boundProtocolKey.isNotEmpty() || b.boxUserProtocolCard.childCount > 0) {
                boundProtocolKey = ""
                b.boxUserProtocolCard.removeAllViews()
            }
            b.boxUserProtocolCard.visibility = View.GONE
            b.llUserBubbleGroup.visibility = View.VISIBLE

            val parsed = ChatQuoteHelper.extractAll(item.content)
            bindImageStrip(parsed.imagePaths, scope, hostTag, onPreviewImage)
            val rawCleanText = parsed.bodyText
            val inboundFed = FedUiHelper.parseInboundFedMessage(rawCleanText)
            val cleanText = inboundFed?.body ?: rawCleanText
            val displayText = if (parsed.isVoice && cleanText.isNotEmpty()) "[语音] $cleanText" else cleanText
            if (inboundFed != null) {
                val ctx = b.root.context
                val isCtrl = inboundFed.tier.equals("controlled_task", ignoreCase = true)
                val tColor = ContextCompat.getColor(ctx, if (isCtrl) R.color.fed_amber_text else R.color.fed_blue_text)
                val bgRes = if (isCtrl) R.color.fed_amber_bg else R.color.fed_blue_bg
                val brRes = if (isCtrl) R.color.fed_amber_border else R.color.fed_blue_border
                b.llUserFedHeader.background = FedUiHelper.buildColorBox(ctx, bgRes, brRes, 7f)
                b.ivUserFedIcon.setImageDrawable(FedUiHelper.buildTintedIcon(ctx, R.drawable.ic_fed_globe, tColor, 12f))
                b.tvUserFedHeader.setTextColor(tColor)
                val fromStr = buildString {
                    append("来自 @").append(inboundFed.fromHost)
                    if (inboundFed.fromSession.isNotBlank()) append("/").append(inboundFed.fromSession)
                    append(" · ").append(FedUiHelper.tierShortLabel(inboundFed.tier))
                    if (inboundFed.hop.isNotBlank()) append(" · hop ").append(inboundFed.hop)
                }
                b.tvUserFedHeader.text = fromStr
                b.llUserFedHeader.isClickable = true
                b.llUserFedHeader.isFocusable = true
                b.llUserFedHeader.setOnClickListener {
                    val detailMsg = buildString {
                        append("来源主机：@").append(inboundFed.fromHost)
                        if (inboundFed.fromSession.isNotBlank()) append("/").append(inboundFed.fromSession)
                        append("\n权限档位：").append(FedUiHelper.tierFullLabel(inboundFed.tier))
                        if (inboundFed.reqId.isNotBlank()) append("\n请求编号：").append(inboundFed.reqId)
                        if (inboundFed.hop.isNotBlank()) append("\n调用跳数：hop ").append(inboundFed.hop)
                        if (inboundFed.trust.isNotBlank()) append("\n信任级别：").append(inboundFed.trust)
                    }
                    androidx.appcompat.app.AlertDialog.Builder(ctx)
                        .setTitle("跨机入站消息详情")
                        .setMessage(detailMsg)
                        .setPositiveButton("知道了", null)
                        .show()
                }
                b.llUserFedHeader.visibility = View.VISIBLE
            } else {
                b.llUserFedHeader.setOnClickListener(null)
                b.llUserFedHeader.visibility = View.GONE
            }
            bindQuoteAndLocalPaths(
                quote = parsed.quote,
                localPaths = parsed.localPaths,
                hasBodyText = displayText.isNotEmpty() || inboundFed != null,
                onJumpToQuoteSeq = onJumpToQuoteSeq,
                onCopyLocalPath = onCopyLocalPath
            )
            b.boxUserBubble.alpha = 1f
            b.tvUserContent.alpha = 1f
            if (displayText.isNotEmpty()) {
                b.tvUserContent.visibility = View.VISIBLE
                b.tvUserContent.text = UiFormatHelper.highlightAliasMentions(
                    b.root.context,
                    displayText,
                    onUserBubble = true
                )
                SelectableLinkMovementMethod.applyTo(b.tvUserContent, onOpenUrl)
            } else {
                b.tvUserContent.visibility = View.GONE
            }
            val timeLabel = UiFormatHelper.parseIsoUtcMillis(item.createdAt)
                ?.let { UiFormatHelper.formatBubbleTime(it) }
                .orEmpty()
            if (timeLabel.isNotBlank()) {
                b.tvUserStatus.visibility = View.VISIBLE
                b.tvUserStatus.text = timeLabel
                b.tvUserStatus.setTextColor(ContextCompat.getColor(b.root.context, R.color.text_muted))
            } else {
                b.tvUserStatus.visibility = View.GONE
            }
            val longClick = View.OnLongClickListener {
                onUserLongPress(item)
                true
            }
            b.boxUserBubble.setOnLongClickListener(longClick)
            b.boxUserBubble.setOnClickListener(null)
            b.boxUserQuote.setOnLongClickListener(longClick)
            b.tvUserContent.setOnLongClickListener(longClick)
            b.tvUserContent.setOnClickListener(null)
            b.tvUserStatus.setOnClickListener(null)
        }

        fun bindOptimistic(
            opt: OptimisticPrompt,
            scope: CoroutineScope,
            hostTag: HostTag,
            onPreviewImage: (String, List<String>) -> Unit,
            onJumpToQuoteSeq: (Long) -> Unit,
            onCopyLocalPath: (LocalPathRef) -> Unit,
            onOptimisticClick: (OptimisticPrompt) -> Unit
        ) {
            if (boundProtocolKey.isNotEmpty() || b.boxUserProtocolCard.childCount > 0) {
                boundProtocolKey = ""
                b.boxUserProtocolCard.removeAllViews()
            }
            b.boxUserProtocolCard.visibility = View.GONE
            b.llUserBubbleGroup.visibility = View.VISIBLE
            b.llUserFedHeader.visibility = View.GONE
            val parsed = ChatQuoteHelper.extractAll(opt.text)
            bindImageStrip(parsed.imagePaths, scope, hostTag, onPreviewImage)
            val cleanText = parsed.bodyText
            val displayText = if (parsed.isVoice && cleanText.isNotEmpty()) "[语音] $cleanText" else cleanText
            bindQuoteAndLocalPaths(
                quote = parsed.quote,
                localPaths = parsed.localPaths,
                hasBodyText = displayText.isNotEmpty(),
                onJumpToQuoteSeq = onJumpToQuoteSeq,
                onCopyLocalPath = onCopyLocalPath
            )
            b.boxUserBubble.alpha = when (opt.status) {
                "failed" -> 0.65f
                "unconfirmed" -> 0.72f
                else -> 0.85f
            }
            b.tvUserContent.alpha = 1f
            if (displayText.isNotEmpty()) {
                b.tvUserContent.visibility = View.VISIBLE
                b.tvUserContent.text = UiFormatHelper.highlightAliasMentions(
                    b.root.context,
                    displayText,
                    onUserBubble = true
                )
            } else {
                b.tvUserContent.visibility = View.GONE
            }
            val timePrefix = UiFormatHelper.formatBubbleTime(opt.createdAt).let {
                if (it.isNotBlank()) "$it · " else ""
            }
            b.tvUserStatus.visibility = View.VISIBLE
            when (opt.status) {
                "sending" -> {
                    b.tvUserStatus.text = timePrefix + if (opt.isSteer) "正在引导发送..." else "发送中..."
                    b.tvUserStatus.setTextColor(ContextCompat.getColor(b.root.context, R.color.text_muted))
                }
                "sent" -> {
                    b.tvUserStatus.text = timePrefix + if (opt.isSteer) "已引导发送 · 等待响应" else "已发出 · 等待响应"
                    b.tvUserStatus.setTextColor(ContextCompat.getColor(b.root.context, R.color.accent_blue_text))
                }
                "unconfirmed" -> {
                    b.tvUserStatus.text = "${timePrefix}终端未确认收到 · 点此重发或编辑"
                    b.tvUserStatus.setTextColor(ContextCompat.getColor(b.root.context, R.color.status_amber_text))
                }
                else -> {
                    b.tvUserStatus.text = "${timePrefix}发送失败 · 点此重试或编辑"
                    b.tvUserStatus.setTextColor(ContextCompat.getColor(b.root.context, R.color.status_red_text))
                }
            }
            b.boxUserBubble.setOnLongClickListener(null)
            b.boxUserQuote.setOnLongClickListener(null)
            b.tvUserContent.setOnLongClickListener(null)
            b.tvUserStatus.setOnClickListener { onOptimisticClick(opt) }
            val bubbleTap = View.OnClickListener {
                if (opt.status == "failed" || opt.status == "unconfirmed") onOptimisticClick(opt)
            }
            b.boxUserBubble.setOnClickListener(bubbleTap)
            b.tvUserContent.setOnClickListener(bubbleTap)
        }
    }

    class AssistantVH(private val b: ItemChatAssistantBinding) : RecyclerView.ViewHolder(b.root) {
        companion object {
            private val thinkingStartMsById = object : LinkedHashMap<String, Long>(64, 0.75f, true) {
                override fun removeEldestEntry(eldest: MutableMap.MutableEntry<String, Long>?): Boolean = size > 256
            }
            private val thinkingEndMsById = object : LinkedHashMap<String, Long>(64, 0.75f, true) {
                override fun removeEldestEntry(eldest: MutableMap.MutableEntry<String, Long>?): Boolean = size > 256
            }
        }
        private var boundItemId: String = ""
        private var boundContentKey: String = ""
        private var boundFileCardsVersion: Long = -1L
        private var fileCardsBindSeq: Long = 0L
        private var boundCardRefs: List<ChatFileExtractor.FileRef> = emptyList()
        private var boundMessageImagePaths: List<String> = emptyList()
        private var pendingContentBind: (() -> Unit)? = null
        private val assistantBubbleView: View? = b.root.getChildAt(0)
        private val assistantBubbleDefaultBg = assistantBubbleView?.background
        private val assistantBubblePadLeft = assistantBubbleView?.paddingLeft ?: 0
        private val assistantBubblePadTop = assistantBubbleView?.paddingTop ?: 0
        private val assistantBubblePadRight = assistantBubbleView?.paddingRight ?: 0
        private val assistantBubblePadBottom = assistantBubbleView?.paddingBottom ?: 0
        private val assistantFooterBar: View? = b.tvAssistantTime.parent as? View
        private var roundtableCardHost: FrameLayout? = null
        private var boundRoundtableKey: String = ""
        private var outboundReceiptCardHost: FrameLayout? = null
        private var boundOutboundReceiptKey: String = ""

        private fun restoreAssistantBubbleChrome() {
            assistantBubbleView?.let { bubble ->
                if (bubble.background !== assistantBubbleDefaultBg) {
                    bubble.background = assistantBubbleDefaultBg
                }
                bubble.setPadding(
                    assistantBubblePadLeft,
                    assistantBubblePadTop,
                    assistantBubblePadRight,
                    assistantBubblePadBottom
                )
            }
            assistantFooterBar?.visibility = View.VISIBLE
        }

        private fun clearOutboundReceiptHost(controller: SelectionActionController? = null) {
            if (boundOutboundReceiptKey.isNotEmpty() || (outboundReceiptCardHost?.childCount ?: 0) > 0) {
                boundOutboundReceiptKey = ""
                outboundReceiptCardHost?.let { host ->
                    if (controller != null) detachSelectionViewsInTree(host, controller)
                    host.removeAllViews()
                    host.visibility = View.GONE
                }
            }
        }

        private fun viewTreeHasSelection(v: View): Boolean {
            if (v is TextView && v.hasSelection()) return true
            if (v is ViewGroup) {
                for (i in 0 until v.childCount) {
                    if (viewTreeHasSelection(v.getChildAt(i))) return true
                }
            }
            return false
        }

        private fun hasActiveSelection(): Boolean {
            if (b.tvAssistantContent.hasSelection()) return true
            if (b.tvThinkingBody.hasSelection()) return true
            if (outboundReceiptCardHost?.let { viewTreeHasSelection(it) } == true) return true
            return viewTreeHasSelection(b.llAssistantBlocks)
        }

        private fun detachSelectionViewsInTree(v: View, controller: SelectionActionController) {
            if (v is SelectionAwareTextView) {
                controller.detach(v)
            } else if (v is ViewGroup) {
                for (i in 0 until v.childCount) {
                    detachSelectionViewsInTree(v.getChildAt(i), controller)
                }
            }
        }

        fun unbindSelection(controller: SelectionActionController) {
            pendingContentBind = null
            boundItemId = ""
            boundContentKey = ""
            boundRoundtableKey = ""
            roundtableCardHost?.let { host ->
                detachSelectionViewsInTree(host, controller)
                host.removeAllViews()
                host.visibility = View.GONE
            }
            clearOutboundReceiptHost(controller)
            restoreAssistantBubbleChrome()
            assistantBubbleView?.visibility = View.VISIBLE
            controller.detach(b.tvAssistantContent)
            controller.detach(b.tvThinkingBody)
            detachSelectionViewsInTree(b.llAssistantBlocks, controller)
        }

        fun bindRoundtable(
            item: AgyChatItem,
            roundtableMessage: ParsedAgentProtocolMessage,
            expanded: Boolean,
            markdownApplier: (TextView, String) -> Unit,
            selectionController: SelectionActionController,
            onToggleExpanded: (Boolean) -> Unit,
            onEnterRoundtable: (String) -> Unit,
            onOpenUrl: (String) -> Unit,
            onCopyText: (String) -> Unit
        ) {
            val ctx = b.root.context
            val isDark = ThemeHelper.isNightMode(ctx)
            val renderKey = "${item.id}:${item.content.hashCode()}:${roundtableMessage.roundtableId}:${roundtableMessage.title}:${roundtableMessage.roundtablePhaseLabel}:$isDark:$expanded"
            clearOutboundReceiptHost(selectionController)
            restoreAssistantBubbleChrome()
            if (boundItemId != item.id) {
                pendingContentBind = null
                boundContentKey = ""
                controllerDetachAll(selectionController)
                boundItemId = item.id
            }
            assistantBubbleView?.visibility = View.GONE
            val host = roundtableCardHost ?: FrameLayout(ctx).also { frame ->
                b.root.addView(
                    frame,
                    0,
                    LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    )
                )
                roundtableCardHost = frame
            }
            host.visibility = View.VISIBLE
            if (boundRoundtableKey == renderKey && host.childCount > 0) {
                return
            }
            boundRoundtableKey = renderKey
            host.removeAllViews()
            val cleanBody = roundtableMessage.bodyText
            val cardView = AgentProtocolCardViewHelper.createProtocolCardView(
                context = ctx,
                parsed = roundtableMessage,
                initiallyExpanded = expanded,
                onToggleExpanded = { exp ->
                    boundRoundtableKey = "${item.id}:${item.content.hashCode()}:${roundtableMessage.roundtableId}:${roundtableMessage.title}:${roundtableMessage.roundtablePhaseLabel}:$isDark:$exp"
                    onToggleExpanded(exp)
                },
                onPathClick = { path ->
                    val trimmedPath = path.trim()
                    if (AgentProtocolParser.isAbsoluteClickablePath(trimmedPath)) {
                        onOpenUrl(trimmedPath)
                    } else {
                        onCopyText(trimmedPath)
                    }
                },
                onEnterRoundtable = onEnterRoundtable,
                expandedContentViewProvider = {
                    SelectionAwareTextView(ctx).apply {
                        setTextColor(ContextCompat.getColor(ctx, R.color.text_primary))
                        highlightColor = ContextCompat.getColor(ctx, R.color.text_highlight)
                        textSize = 14f
                        setLineSpacing(0f, 1.3f)
                        setTextIsSelectable(true)
                        markdownApplier(this, cleanBody)
                        UiFormatHelper.applyAliasMentionSpans(this, onUserBubble = false)
                        SelectableLinkMovementMethod.applyTo(this, onOpenUrl)
                    }
                }
            )
            val copyCleanLongClick = View.OnLongClickListener {
                if (cleanBody.isNotBlank()) {
                    onCopyText(cleanBody)
                }
                true
            }
            cardView.setOnLongClickListener(copyCleanLongClick)
            val vg = cardView as? ViewGroup
            vg?.getChildAt(0)?.setOnLongClickListener(copyCleanLongClick)
            vg?.getChildAt(1)?.setOnLongClickListener(copyCleanLongClick)
            host.addView(
                cardView,
                FrameLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                )
            )
        }

        fun bindOutboundReceipt(
            item: AgyChatItem,
            receiptMessage: ParsedAgentProtocolMessage,
            expanded: Boolean,
            markwon: Markwon,
            segmentSplitter: (String) -> List<MarkdownRichSegmenter.Segment>,
            markdownApplier: (TextView, String) -> Unit,
            expandedThinkingSet: MutableSet<String>,
            selectionController: SelectionActionController,
            onToggleExpanded: (Boolean) -> Unit,
            onOpenUrl: (String) -> Unit,
            onCopyText: (String) -> Unit
        ) {
            val ctx = b.root.context
            val dp = ctx.resources.displayMetrics.density
            val isDark = ThemeHelper.isNightMode(ctx)
            if (boundRoundtableKey.isNotEmpty() || (roundtableCardHost?.childCount ?: 0) > 0) {
                boundRoundtableKey = ""
                roundtableCardHost?.let { rtHost ->
                    detachSelectionViewsInTree(rtHost, selectionController)
                    rtHost.removeAllViews()
                    rtHost.visibility = View.GONE
                }
            }
            val isSameItem = (boundItemId == item.id)
            if (!isSameItem) {
                pendingContentBind = null
                boundContentKey = ""
                controllerDetachAll(selectionController)
                boundItemId = item.id
            } else {
                pendingContentBind = null
                boundContentKey = ""
                selectionController.detach(b.tvAssistantContent)
                detachSelectionViewsInTree(b.llAssistantBlocks, selectionController)
            }

            // Hard redline: NEVER swallow `thinking` on assistant outbound receipts —
            // render `boxThinking` strictly ABOVE the collapsed/expanded protocol card.
            bindThinking(item, expandedThinkingSet, selectionController, onCopyText)
            b.llAssistantBlocks.visibility = View.GONE
            b.tvAssistantContent.visibility = View.GONE
            b.scrollCodeChips.visibility = View.GONE
            b.llFileCards.visibility = View.GONE
            b.llFileChips.visibility = View.GONE
            assistantFooterBar?.visibility = View.GONE
            if (item.thinking.isNotBlank()) {
                assistantBubbleView?.visibility = View.VISIBLE
                assistantBubbleView?.background = null
                assistantBubbleView?.setPadding(0, 0, 0, 0)
            } else {
                assistantBubbleView?.visibility = View.GONE
            }

            val host = outboundReceiptCardHost ?: FrameLayout(ctx).also { frame ->
                b.root.addView(
                    frame,
                    LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    )
                )
                outboundReceiptCardHost = frame
            }
            host.visibility = View.VISIBLE

            val renderKey = "${item.id}:${item.content.hashCode()}:${receiptMessage.themeKey}:${receiptMessage.title}:${receiptMessage.badgeLabel}:$isDark:$expanded"
            if (boundOutboundReceiptKey == renderKey && host.childCount > 0) {
                return
            }
            if (isSameItem && viewTreeHasSelection(host)) {
                return
            }
            boundOutboundReceiptKey = renderKey
            detachSelectionViewsInTree(host, selectionController)
            host.removeAllViews()

            val cardView = AgentProtocolCardViewHelper.createProtocolCardView(
                context = ctx,
                parsed = receiptMessage,
                initiallyExpanded = expanded,
                onToggleExpanded = { exp ->
                    boundOutboundReceiptKey = "${item.id}:${item.content.hashCode()}:${receiptMessage.themeKey}:${receiptMessage.title}:${receiptMessage.badgeLabel}:$isDark:$exp"
                    if (!exp) {
                        detachSelectionViewsInTree(host, selectionController)
                    }
                    onToggleExpanded(exp)
                },
                onPathClick = { path ->
                    val trimmedPath = path.trim()
                    if (AgentProtocolParser.isAbsoluteClickablePath(trimmedPath)) {
                        onOpenUrl(trimmedPath)
                    } else {
                        onCopyText(trimmedPath)
                    }
                },
                onCopyRaw = { raw ->
                    onCopyText(item.content.ifEmpty { raw })
                },
                expandedContentViewProvider = {
                    val segments = segmentSplitter(item.content)
                    if (segments.size == 1 && segments[0] is MarkdownRichSegmenter.Segment.Prose) {
                        SelectionAwareTextView(ctx).apply {
                            setTextColor(ContextCompat.getColor(ctx, R.color.text_primary))
                            highlightColor = ContextCompat.getColor(ctx, R.color.text_highlight)
                            textSize = 14f
                            setLineSpacing(0f, 1.3f)
                            setTextIsSelectable(true)
                            markdownApplier(this, item.content)
                            UiFormatHelper.applyAliasMentionSpans(this, onUserBubble = false)
                            SelectableLinkMovementMethod.applyTo(this, onOpenUrl)
                            selectionController.attach(
                                tv = this,
                                meta = SelectionHostMeta(
                                    hostId = "proto_prose:${item.id}",
                                    kind = SelectionHostKind.PROSE,
                                    item = item
                                ),
                                onActionModeDestroyed = { flushPendingContentIfIdle() }
                            )
                        }
                    } else {
                        LinearLayout(ctx).apply {
                            orientation = LinearLayout.VERTICAL
                            segments.forEachIndexed { segIdx, seg ->
                                when (seg) {
                                    is MarkdownRichSegmenter.Segment.Prose -> {
                                        val tv = SelectionAwareTextView(ctx).apply {
                                            setTextColor(ContextCompat.getColor(ctx, R.color.text_primary))
                                            highlightColor = ContextCompat.getColor(ctx, R.color.text_highlight)
                                            textSize = 14f
                                            setLineSpacing(0f, 1.3f)
                                            setTextIsSelectable(true)
                                        }
                                        markdownApplier(tv, seg.markdown)
                                        UiFormatHelper.applyAliasMentionSpans(tv, onUserBubble = false)
                                        SelectableLinkMovementMethod.applyTo(tv, onOpenUrl)
                                        selectionController.attach(
                                            tv = tv,
                                            meta = SelectionHostMeta(
                                                hostId = "proto_prose:${item.id}:$segIdx",
                                                kind = SelectionHostKind.PROSE,
                                                item = item
                                            ),
                                            onActionModeDestroyed = { flushPendingContentIfIdle() }
                                        )
                                        addView(
                                            tv,
                                            LinearLayout.LayoutParams(
                                                ViewGroup.LayoutParams.MATCH_PARENT,
                                                ViewGroup.LayoutParams.WRAP_CONTENT
                                            ).apply {
                                                if (segIdx > 0) topMargin = (6 * dp).toInt()
                                            }
                                        )
                                    }
                                    is MarkdownRichSegmenter.Segment.Table -> {
                                        val tableCard = MarkdownTableRenderer.createTableCard(
                                            context = ctx,
                                            table = seg,
                                            markwon = markwon,
                                            onOpenUrl = onOpenUrl,
                                            onCopyMarkdown = onCopyText
                                        )
                                        addView(
                                            tableCard,
                                            LinearLayout.LayoutParams(
                                                ViewGroup.LayoutParams.MATCH_PARENT,
                                                ViewGroup.LayoutParams.WRAP_CONTENT
                                            ).apply {
                                                topMargin = if (segIdx > 0) (6 * dp).toInt() else (2 * dp).toInt()
                                                bottomMargin = (2 * dp).toInt()
                                            }
                                        )
                                    }
                                    is MarkdownRichSegmenter.Segment.Code -> {
                                        val codeCard = LinearLayout(ctx).apply {
                                            orientation = LinearLayout.VERTICAL
                                            setBackgroundResource(R.drawable.bg_code_card)
                                        }
                                        val langText = seg.lang.ifBlank { "CODE" }.uppercase(Locale.US)
                                        val header = LinearLayout(ctx).apply {
                                            orientation = LinearLayout.HORIZONTAL
                                            gravity = Gravity.CENTER_VERTICAL
                                            setPadding((10 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt())
                                        }
                                        header.addView(
                                            TextView(ctx).apply {
                                                text = langText
                                                textSize = 10.5f
                                                setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                                                maxLines = 1
                                                ellipsize = TextUtils.TruncateAt.END
                                            },
                                            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
                                        )
                                        val copyCodeInsetV = (6 * dp).toInt()
                                        header.addView(
                                            TextView(ctx).apply {
                                                text = "复制"
                                                textSize = 11f
                                                setTextColor(ContextCompat.getColor(ctx, R.color.accent_blue_text))
                                                gravity = Gravity.CENTER
                                                minimumHeight = (44 * dp).toInt()
                                                background = InsetDrawable(
                                                    FedUiHelper.buildPillRippleDrawable(
                                                        context = ctx,
                                                        fillColor = Color.TRANSPARENT,
                                                        strokeColor = Color.TRANSPARENT,
                                                        rippleColor = ContextCompat.getColor(ctx, R.color.fed_ripple_blue),
                                                        cornerRadiusDp = 6f,
                                                        strokeWidthDp = 0f
                                                    ),
                                                    0,
                                                    copyCodeInsetV,
                                                    0,
                                                    copyCodeInsetV
                                                )
                                                setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
                                                isClickable = true
                                                isFocusable = true
                                                setOnClickListener { onCopyText(seg.code) }
                                            }
                                        )
                                        codeCard.addView(header)
                                        val highlightedCode: CharSequence = if (seg.lang.isNotBlank() && seg.code.length <= 12 * 1024) {
                                            val cacheKey = "${if (isDark) 1 else 0}:${seg.lang}:${seg.code.length}:${seg.code.hashCode()}"
                                            ChatActivity.codeHighlightCache.get(cacheKey) ?: run {
                                                val sp = CodeHighlighter.highlightSnippet(seg.code, seg.lang, isDark)
                                                ChatActivity.codeHighlightCache.put(cacheKey, sp)
                                                sp
                                            }
                                        } else {
                                            seg.code
                                        }
                                        val tvCode = SelectionAwareTextView(ctx).apply {
                                            text = highlightedCode
                                            textSize = 12.5f
                                            typeface = Typeface.MONOSPACE
                                            setLineSpacing(0f, 1.25f)
                                            setHorizontallyScrolling(true)
                                            setTextColor(ContextCompat.getColor(ctx, R.color.text_code_block))
                                            highlightColor = ContextCompat.getColor(ctx, R.color.text_highlight)
                                            setPadding((11 * dp).toInt(), (4 * dp).toInt(), (11 * dp).toInt(), (8 * dp).toInt())
                                            setTextIsSelectable(true)
                                        }
                                        selectionController.attach(
                                            tv = tvCode,
                                            meta = SelectionHostMeta(
                                                hostId = "proto_code:${item.id}:$segIdx",
                                                kind = SelectionHostKind.CODE,
                                                item = item,
                                                codeLang = seg.lang
                                            ),
                                            onActionModeDestroyed = { flushPendingContentIfIdle() }
                                        )
                                        val hScroll = CodeBlockHorizontalScrollView(ctx).apply {
                                            isFillViewport = true
                                            isHorizontalScrollBarEnabled = true
                                            overScrollMode = View.OVER_SCROLL_IF_CONTENT_SCROLLS
                                            addView(
                                                tvCode,
                                                FrameLayout.LayoutParams(
                                                    ViewGroup.LayoutParams.WRAP_CONTENT,
                                                    ViewGroup.LayoutParams.WRAP_CONTENT
                                                )
                                            )
                                        }
                                        codeCard.addView(
                                            hScroll,
                                            LinearLayout.LayoutParams(
                                                ViewGroup.LayoutParams.MATCH_PARENT,
                                                ViewGroup.LayoutParams.WRAP_CONTENT
                                            )
                                        )
                                        addView(
                                            codeCard,
                                            LinearLayout.LayoutParams(
                                                ViewGroup.LayoutParams.MATCH_PARENT,
                                                ViewGroup.LayoutParams.WRAP_CONTENT
                                            ).apply {
                                                topMargin = if (segIdx > 0) (6 * dp).toInt() else (2 * dp).toInt()
                                                bottomMargin = (2 * dp).toInt()
                                            }
                                        )
                                    }
                                }
                            }
                        }
                    }
                }
            )
            val copyRawLongClick = View.OnLongClickListener {
                if (item.content.isNotBlank()) {
                    onCopyText(item.content)
                }
                true
            }
            cardView.setOnLongClickListener(copyRawLongClick)
            val vg = cardView as? ViewGroup
            vg?.getChildAt(0)?.setOnLongClickListener(copyRawLongClick)
            host.addView(
                cardView,
                FrameLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                )
            )
        }

        private fun controllerDetachAll(controller: SelectionActionController) {
            controller.detach(b.tvAssistantContent)
            controller.detach(b.tvThinkingBody)
            detachSelectionViewsInTree(b.llAssistantBlocks, controller)
            roundtableCardHost?.let { detachSelectionViewsInTree(it, controller) }
            outboundReceiptCardHost?.let { detachSelectionViewsInTree(it, controller) }
        }

        private fun flushPendingContentIfIdle() {
            if (hasActiveSelection()) return
            val deferred = pendingContentBind ?: return
            pendingContentBind = null
            deferred.invoke()
        }

        private fun bindThinking(
            item: AgyChatItem,
            expandedSet: MutableSet<String>,
            selectionController: SelectionActionController,
            onCopyText: (String) -> Unit
        ) {
            if (item.thinking.isNotBlank()) {
                val open = expandedSet.contains(item.id)
                val nowMs = System.currentTimeMillis()
                val isStreamingThinking = (item.status == "running" || item.status == "streaming") && item.content.isBlank()
                val startMs = thinkingStartMsById.getOrPut(item.id) { nowMs }
                val endMs = if (isStreamingThinking) {
                    nowMs
                } else {
                    thinkingEndMsById.getOrPut(item.id) { nowMs }
                }
                val elapsedSec = ((endMs - startMs) / 1000L).coerceAtLeast(0L)
                val summaryPrefix = Wave3AndroidLogic.formatThinkingSummary(elapsedSec, isStreamingThinking)
                val ctx = b.tvThinkingToggle.context
                val dp = ctx.resources.displayMetrics.density
                val isNight = ThemeHelper.isNightMode(ctx)
                val rippleColor = if (isNight) Color.argb(38, 255, 255, 255) else Color.argb(24, 15, 23, 42)
                val toggleRippleTag = "thinking_toggle_ripple:$isNight"
                if (b.tvThinkingToggle.tag != toggleRippleTag) {
                    b.tvThinkingToggle.background = FedUiHelper.buildPillRippleDrawable(
                        context = ctx,
                        fillColor = Color.TRANSPARENT,
                        strokeColor = Color.TRANSPARENT,
                        rippleColor = rippleColor,
                        cornerRadiusDp = 6f,
                        strokeWidthDp = 0f
                    )
                    b.tvThinkingToggle.setPadding((4 * dp).toInt(), (4 * dp).toInt(), (4 * dp).toInt(), (4 * dp).toInt())
                    b.tvThinkingToggle.tag = toggleRippleTag
                }
                val toggleThinking = View.OnClickListener {
                    if (expandedSet.contains(item.id)) expandedSet.remove(item.id) else expandedSet.add(item.id)
                    bindThinking(item, expandedSet, selectionController, onCopyText)
                }
                b.boxThinking.visibility = View.VISIBLE
                when {
                    open -> {
                        b.tvThinkingToggle.text = "$summaryPrefix · 收起 ▴"
                        b.tvThinkingBody.visibility = View.VISIBLE
                        b.tvThinkingBody.setOnClickListener(null)
                        b.tvThinkingBody.isClickable = false
                        b.tvThinkingBody.isFocusable = false
                        b.tvThinkingBody.contentDescription = null
                        if (b.tvThinkingBody.tag != null) {
                            b.tvThinkingBody.background = null
                            b.tvThinkingBody.setPadding(0, 0, 0, 0)
                            b.tvThinkingBody.tag = null
                        }
                        b.tvThinkingBody.maxLines = Integer.MAX_VALUE
                        b.tvThinkingBody.ellipsize = null
                        b.tvThinkingBody.setTextIsSelectable(true)
                        b.llThinkingFooter.visibility = View.VISIBLE
                        if (!b.tvThinkingBody.hasSelection()) {
                            b.tvThinkingBody.text = item.thinking
                            SelectableLinkMovementMethod.ensureSelectable(b.tvThinkingBody)
                        }
                        selectionController.attach(
                            tv = b.tvThinkingBody,
                            meta = SelectionHostMeta(
                                hostId = "think:${item.id}",
                                kind = SelectionHostKind.THINKING,
                                item = item
                            ),
                            onActionModeDestroyed = { flushPendingContentIfIdle() }
                        )
                    }
                    isStreamingThinking -> {
                        // W3-D: 3-line live tail peek while thinking streams (Android ignores TruncateAt.START on multi-line TextView)
                        b.tvThinkingToggle.text = "$summaryPrefix · 展开全文 ▾"
                        b.tvThinkingBody.visibility = View.VISIBLE
                        b.tvThinkingBody.setTextIsSelectable(false)
                        b.tvThinkingBody.movementMethod = null
                        val peekRippleTag = "thinking_peek_ripple:$isNight"
                        if (b.tvThinkingBody.tag != peekRippleTag) {
                            b.tvThinkingBody.background = FedUiHelper.buildPillRippleDrawable(
                                context = ctx,
                                fillColor = Color.TRANSPARENT,
                                strokeColor = Color.TRANSPARENT,
                                rippleColor = rippleColor,
                                cornerRadiusDp = 6f,
                                strokeWidthDp = 0f
                            )
                            b.tvThinkingBody.setPadding((4 * dp).toInt(), (4 * dp).toInt(), (4 * dp).toInt(), (4 * dp).toInt())
                            b.tvThinkingBody.tag = peekRippleTag
                        }
                        b.tvThinkingBody.isClickable = true
                        b.tvThinkingBody.isFocusable = true
                        b.tvThinkingBody.contentDescription = "深度思考摘要，点击展开全文"
                        b.tvThinkingBody.setOnClickListener(toggleThinking)
                        b.tvThinkingBody.maxLines = 3
                        b.tvThinkingBody.ellipsize = android.text.TextUtils.TruncateAt.END
                        val rawTrim = item.thinking.trim()
                        val rawLines = rawTrim.lines().filter { it.isNotBlank() }
                        val tailPeek = when {
                            rawLines.size > 3 -> "…" + rawLines.takeLast(3).joinToString("\n")
                            rawTrim.length > 160 -> "…" + rawTrim.takeLast(158)
                            else -> rawTrim
                        }
                        b.tvThinkingBody.text = tailPeek
                        b.llThinkingFooter.visibility = View.GONE
                        selectionController.detach(b.tvThinkingBody)
                    }
                    else -> {
                        // W3-D: Auto-collapse to 1-line summary bar with duration once thinking finishes
                        b.tvThinkingToggle.text = "$summaryPrefix · 展开 ▾"
                        b.tvThinkingBody.setOnClickListener(null)
                        b.tvThinkingBody.isClickable = false
                        b.tvThinkingBody.contentDescription = null
                        if (b.tvThinkingBody.tag != null) {
                            b.tvThinkingBody.background = null
                            b.tvThinkingBody.setPadding(0, 0, 0, 0)
                            b.tvThinkingBody.tag = null
                        }
                        b.tvThinkingBody.visibility = View.GONE
                        b.llThinkingFooter.visibility = View.GONE
                        selectionController.detach(b.tvThinkingBody)
                    }
                }
                b.tvThinkingToggle.setOnClickListener(toggleThinking)
                b.llThinkingFooter.setOnClickListener(toggleThinking)
                b.btnThinkingCollapseBottom.setOnClickListener(toggleThinking)
                b.btnThinkingCopy.setOnClickListener { onCopyText(item.thinking) }
            } else {
                selectionController.detach(b.tvThinkingBody)
                b.tvThinkingBody.setOnClickListener(null)
                b.tvThinkingBody.isClickable = false
                b.tvThinkingBody.contentDescription = null
                if (b.tvThinkingBody.tag != null) {
                    b.tvThinkingBody.background = null
                    b.tvThinkingBody.setPadding(0, 0, 0, 0)
                    b.tvThinkingBody.tag = null
                }
                b.boxThinking.visibility = View.GONE
            }
        }

        fun bind(
            item: AgyChatItem,
            markwon: Markwon,
            segmentSplitter: (String) -> List<MarkdownRichSegmenter.Segment>,
            markdownApplier: (TextView, String) -> Unit,
            seqDiagramParser: (String, String, Boolean) -> SeqParseResult = { lang, code, closed ->
                SequenceDiagramParser.parse(SequenceDiagramParser.normalizeSource(lang, code), closed)
            },
            seqCardStateProvider: (String) -> SeqCardUiState = { SeqCardUiState() },
            scope: CoroutineScope,
            hostTag: HostTag,
            expandedSet: MutableSet<String>,
            canQuote: Boolean,
            selectionController: SelectionActionController,
            onDownloadFile: (String, Long?) -> Unit,
            onPreviewImage: (String, List<String>) -> Unit,
            onOpenUrl: (String) -> Unit,
            onCopyText: (String) -> Unit,
            onFreeSelectText: (String, String, Long, String, Boolean, String, AgyChatItem?) -> Unit,
            onQuoteItem: (AgyChatItem) -> Unit,
            onShareReply: (AgyChatItem) -> Unit,
            inlineAudioPlayer: ChatInlineAudioPlayer,
            onSaveAudioFile: (String, String) -> Unit,
            fileCardsVersion: Long = 0L,
            onFileCardBound: () -> Unit = {}
        ) {
            if (boundRoundtableKey.isNotEmpty() || (roundtableCardHost?.childCount ?: 0) > 0) {
                boundRoundtableKey = ""
                roundtableCardHost?.let { host ->
                    detachSelectionViewsInTree(host, selectionController)
                    host.removeAllViews()
                    host.visibility = View.GONE
                }
            }
            clearOutboundReceiptHost(selectionController)
            restoreAssistantBubbleChrome()
            assistantBubbleView?.visibility = View.VISIBLE
            // Defer streaming re-bind on the same message while user has an active selection
            if (boundItemId == item.id && hasActiveSelection()) {
                pendingContentBind = {
                    bind(
                        item = item,
                        markwon = markwon,
                        segmentSplitter = segmentSplitter,
                        markdownApplier = markdownApplier,
                        seqDiagramParser = seqDiagramParser,
                        seqCardStateProvider = seqCardStateProvider,
                        scope = scope,
                        hostTag = hostTag,
                        expandedSet = expandedSet,
                        canQuote = canQuote,
                        selectionController = selectionController,
                        onDownloadFile = onDownloadFile,
                        onPreviewImage = onPreviewImage,
                        onOpenUrl = onOpenUrl,
                        onCopyText = onCopyText,
                        onFreeSelectText = onFreeSelectText,
                        onQuoteItem = onQuoteItem,
                        onShareReply = onShareReply,
                        inlineAudioPlayer = inlineAudioPlayer,
                        onSaveAudioFile = onSaveAudioFile,
                        fileCardsVersion = fileCardsVersion,
                        onFileCardBound = onFileCardBound
                    )
                }
                return
            }
            if (boundItemId.isNotEmpty() && boundItemId != item.id) {
                unbindSelection(selectionController)
            }
            boundItemId = item.id
            pendingContentBind = null

            bindThinking(item, expandedSet, selectionController, onCopyText)
            b.tvAssistantTime.text = UiFormatHelper.parseIsoUtcMillis(item.createdAt)
                ?.let { UiFormatHelper.formatBubbleTime(it) }
                ?: formatRelativeTime(item.createdAt)
            b.btnQuoteReply.visibility = if (canQuote && item.content.isNotBlank()) View.VISIBLE else View.GONE
            b.btnQuoteReply.setOnClickListener { onQuoteItem(item) }
            b.btnCopyReply.setOnClickListener { onCopyText(item.content) }
            b.btnSelectReply.setOnClickListener {
                onFreeSelectText("自由选字", item.content, item.seq.toLong(), ChatQuoteHelper.ROLE_ASSISTANT, false, "", item)
            }
            b.btnShareReply.visibility = if (item.content.isNotBlank()) View.VISIBLE else View.GONE
            b.btnShareReply.setOnClickListener { onShareReply(item) }

            val contentKey = "${hostTag.hostId}:${item.id}:${item.content.length}:${item.content.hashCode()}"
            val contentChanged = contentKey != boundContentKey
            if (!contentChanged && (boundCardRefs.isEmpty() || boundFileCardsVersion == fileCardsVersion)) {
                return
            }

            val ctx = b.root.context
            val dp = ctx.resources.displayMetrics.density
            val itemCreatedAtMs = UiFormatHelper.parseIsoUtcMillis(item.createdAt)
            val cardRefs: List<ChatFileExtractor.FileRef>
            val chipRefs: List<ChatFileExtractor.FileRef>
            val messageImagePaths: List<String>

            if (contentChanged) {
                boundContentKey = contentKey
                val fileRefs = ChatFileExtractor.extract(item.content)
                cardRefs = fileRefs.filter { it.tier == 0 }
                chipRefs = fileRefs.filter { it.tier > 0 }
                messageImagePaths = fileRefs
                    .filter { CodeHighlighter.isImage(it.label) || CodeHighlighter.isImage(it.remotePath) }
                    .map { it.remotePath }
                    .distinct()
                boundCardRefs = cardRefs
                boundMessageImagePaths = messageImagePaths
            } else {
                cardRefs = boundCardRefs
                chipRefs = emptyList()
                messageImagePaths = boundMessageImagePaths
            }

            val onRefClick: (ChatFileExtractor.FileRef) -> Unit = { ref ->
                if (messageImagePaths.size > 1 &&
                    (CodeHighlighter.isImage(ref.label) || CodeHighlighter.isImage(ref.remotePath))
                ) {
                    onPreviewImage(ref.remotePath, messageImagePaths)
                } else {
                    onDownloadFile(ref.remotePath, itemCreatedAtMs)
                }
            }

            if (contentChanged) {
                fun normalizePathKey(raw: String): String {
                    var s = raw.trim().substringBefore('#')
                    if (s.startsWith("file://", ignoreCase = true)) {
                        s = s.substring(7)
                        s = runCatching { URLDecoder.decode(s, "UTF-8") }.getOrDefault(s)
                        if (s.length >= 3 && s[0] == '/' && s[2] == ':') {
                            s = s.substring(1)
                        }
                    }
                    return s.replace('\\', '/')
                }
                val scopedOpenUrl: (String) -> Unit = { url ->
                    if (messageImagePaths.size > 1) {
                        val trimmed = url.trim()
                        val key = normalizePathKey(trimmed)
                        val matched = messageImagePaths.firstOrNull { path ->
                            path == trimmed || normalizePathKey(path).equals(key, ignoreCase = true)
                        }
                        if (matched != null) {
                            onPreviewImage(matched, messageImagePaths)
                        } else {
                            onOpenUrl(url)
                        }
                    } else {
                        onOpenUrl(url)
                    }
                }
                val segments = segmentSplitter(item.content)
                detachSelectionViewsInTree(b.llAssistantBlocks, selectionController)
                b.llAssistantBlocks.removeAllViews()
                b.scrollCodeChips.visibility = View.GONE

                if (segments.size == 1 && segments[0] is MarkdownRichSegmenter.Segment.Prose) {
                    b.llAssistantBlocks.visibility = View.GONE
                    b.tvAssistantContent.visibility = View.VISIBLE
                    b.tvAssistantContent.highlightColor = ContextCompat.getColor(ctx, R.color.text_highlight)
                    markdownApplier(b.tvAssistantContent, item.content)
                    UiFormatHelper.applyAliasMentionSpans(b.tvAssistantContent, onUserBubble = false)
                    SelectableLinkMovementMethod.applyTo(b.tvAssistantContent, scopedOpenUrl)
                    selectionController.attach(
                        tv = b.tvAssistantContent,
                        meta = SelectionHostMeta(
                            hostId = "prose:${item.id}",
                            kind = SelectionHostKind.PROSE,
                            item = item
                        ),
                        onActionModeDestroyed = { flushPendingContentIfIdle() }
                    )
                } else {
                    selectionController.detach(b.tvAssistantContent)
                    b.tvAssistantContent.visibility = View.GONE
                    b.llAssistantBlocks.visibility = View.VISIBLE
                    segments.forEachIndexed { segIdx, seg ->
                        when (seg) {
                            is MarkdownRichSegmenter.Segment.Prose -> {
                                val tv = SelectionAwareTextView(ctx).apply {
                                    setTextColor(ContextCompat.getColor(ctx, R.color.text_primary))
                                    highlightColor = ContextCompat.getColor(ctx, R.color.text_highlight)
                                    textSize = 15f
                                    setLineSpacing(0f, 1.3f)
                                    setTextIsSelectable(true)
                                }
                                markdownApplier(tv, seg.markdown)
                                UiFormatHelper.applyAliasMentionSpans(tv, onUserBubble = false)
                                SelectableLinkMovementMethod.applyTo(tv, scopedOpenUrl)
                                selectionController.attach(
                                    tv = tv,
                                    meta = SelectionHostMeta(
                                        hostId = "prose:${item.id}:$segIdx",
                                        kind = SelectionHostKind.PROSE,
                                        item = item
                                    ),
                                    onActionModeDestroyed = { flushPendingContentIfIdle() }
                                )
                                val lp = LinearLayout.LayoutParams(
                                    ViewGroup.LayoutParams.MATCH_PARENT,
                                    ViewGroup.LayoutParams.WRAP_CONTENT
                                ).apply {
                                    if (segIdx > 0) topMargin = (8 * dp).toInt()
                                }
                                b.llAssistantBlocks.addView(tv, lp)
                            }
                            is MarkdownRichSegmenter.Segment.Table -> {
                                val tableCard = MarkdownTableRenderer.createTableCard(
                                    context = ctx,
                                    table = seg,
                                    markwon = markwon,
                                    onOpenUrl = scopedOpenUrl,
                                    onCopyMarkdown = onCopyText
                                )
                                val cardLp = LinearLayout.LayoutParams(
                                    ViewGroup.LayoutParams.MATCH_PARENT,
                                    ViewGroup.LayoutParams.WRAP_CONTENT
                                ).apply {
                                    topMargin = if (segIdx > 0) (8 * dp).toInt() else (2 * dp).toInt()
                                    bottomMargin = (2 * dp).toInt()
                                }
                                b.llAssistantBlocks.addView(tableCard, cardLp)
                            }
                            is MarkdownRichSegmenter.Segment.Code -> {
                                val isSeqCandidate = SequenceDiagramParser.isSequenceDiagramBlock(seg.lang, seg.code)
                                val seqParseRes = if (isSeqCandidate) {
                                    seqDiagramParser(seg.lang, seg.code, seg.closed)
                                } else {
                                    null
                                }
                                val parsedDiagram = seqParseRes?.takeIf { it.ok }?.diagram
                                if (parsedDiagram != null) {
                                    val normalizedSrc = SequenceDiagramParser.normalizeSource(seg.lang, seg.code)
                                    val cardStateKey = "${item.id}:$segIdx:${seg.code.hashCode()}"
                                    val cardState = seqCardStateProvider(cardStateKey)
                                    val seqCard = buildSequenceDiagramChatCard(
                                        ctx = ctx,
                                        dp = dp,
                                        item = item,
                                        segIdx = segIdx,
                                        seg = seg,
                                        normalizedSource = normalizedSrc,
                                        diagram = parsedDiagram,
                                        cardState = cardState,
                                        selectionController = selectionController,
                                        onCopyText = onCopyText,
                                        onActionModeDestroyed = { flushPendingContentIfIdle() }
                                    )
                                    val cardLp = LinearLayout.LayoutParams(
                                        ViewGroup.LayoutParams.MATCH_PARENT,
                                        ViewGroup.LayoutParams.WRAP_CONTENT
                                    ).apply {
                                        topMargin = if (segIdx > 0) (8 * dp).toInt() else (2 * dp).toInt()
                                        bottomMargin = (2 * dp).toInt()
                                    }
                                    b.llAssistantBlocks.addView(seqCard, cardLp)
                                    return@forEachIndexed
                                }

                                val card = LinearLayout(ctx).apply {
                                    orientation = LinearLayout.VERTICAL
                                    setBackgroundResource(R.drawable.bg_code_card)
                                }
                                // Top language badge (+ calm neutral status hint on streaming/fallback sequenceDiagram)
                                val langText = seg.lang.ifBlank { "CODE" }.uppercase(Locale.US)
                                val langRow = LinearLayout(ctx).apply {
                                    orientation = LinearLayout.HORIZONTAL
                                    gravity = Gravity.CENTER_VERTICAL
                                    setPadding((11 * dp).toInt(), (6 * dp).toInt(), (11 * dp).toInt(), (3 * dp).toInt())
                                }
                                val tvLang = TextView(ctx).apply {
                                    text = langText
                                    textSize = 10.5f
                                    setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                                    maxLines = 1
                                    ellipsize = TextUtils.TruncateAt.END
                                }
                                langRow.addView(tvLang, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                                if (isSeqCandidate && !seg.closed) {
                                    val tvStreamingHint = TextView(ctx).apply {
                                        text = "生成时序图中…"
                                        textSize = 10.5f
                                        setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                                        maxLines = 1
                                    }
                                    langRow.addView(tvStreamingHint)
                                } else if (isSeqCandidate && seqParseRes != null && !seqParseRes.ok) {
                                    val rawErr = seqParseRes.errorMessage.trim()
                                    val errHint = when {
                                        rawErr.isBlank() -> "时序图语法暂不支持，已回退源码"
                                        seqParseRes.errorLine > 0 &&
                                            !rawErr.startsWith("第 ") &&
                                            !rawErr.startsWith("第${seqParseRes.errorLine}") ->
                                            "第 ${seqParseRes.errorLine} 行：$rawErr"
                                        else -> rawErr
                                    }
                                    val tvFallbackBadge = TextView(ctx).apply {
                                        text = "已回退源码"
                                        textSize = 10.5f
                                        setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                                        background = GradientDrawable().apply {
                                            setColor(ContextCompat.getColor(ctx, R.color.bg_code_header))
                                            cornerRadius = 6f * dp
                                        }
                                        setPadding((6 * dp).toInt(), (2 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt())
                                    }
                                    langRow.apply {
                                        minimumHeight = (44 * dp).toInt()
                                        background = FedUiHelper.buildPillRippleDrawable(
                                            context = ctx,
                                            fillColor = Color.TRANSPARENT,
                                            strokeColor = Color.TRANSPARENT,
                                            rippleColor = ContextCompat.getColor(ctx, R.color.fed_ripple_blue),
                                            cornerRadiusDp = 6f,
                                            strokeWidthDp = 0f
                                        )
                                        setPadding((11 * dp).toInt(), (6 * dp).toInt(), (11 * dp).toInt(), (6 * dp).toInt())
                                        isClickable = true
                                        isFocusable = true
                                        contentDescription = "时序图已回退源码，点击查看原因"
                                        setOnClickListener {
                                            Toast.makeText(ctx, errHint, Toast.LENGTH_SHORT).show()
                                        }
                                    }
                                    langRow.addView(tvFallbackBadge)
                                }
                                card.addView(langRow)

                                // Native selectable code TextView inside horizontal scroller (long lines scroll cleanly without breaking vertical RV scroll)
                                val isNightCode = ThemeHelper.isNightMode(ctx)
                                val highlightedCode: CharSequence = if (seg.lang.isNotBlank() && seg.code.length <= 12 * 1024) {
                                    val cacheKey = "${if (isNightCode) 1 else 0}:${seg.lang}:${seg.code.length}:${seg.code.hashCode()}"
                                    ChatActivity.codeHighlightCache.get(cacheKey) ?: run {
                                        val sp = CodeHighlighter.highlightSnippet(seg.code, seg.lang, isNightCode)
                                        ChatActivity.codeHighlightCache.put(cacheKey, sp)
                                        sp
                                    }
                                } else {
                                    seg.code
                                }
                                val tvCode = SelectionAwareTextView(ctx).apply {
                                    text = highlightedCode
                                    typeface = android.graphics.Typeface.MONOSPACE
                                    textSize = 12.5f
                                    setLineSpacing(0f, 1.25f)
                                    setHorizontallyScrolling(true)
                                    setTextColor(ContextCompat.getColor(ctx, R.color.text_code_block))
                                    highlightColor = ContextCompat.getColor(ctx, R.color.text_highlight)
                                    setTextIsSelectable(true)
                                    setPadding((11 * dp).toInt(), (4 * dp).toInt(), (11 * dp).toInt(), (8 * dp).toInt())
                                }
                                selectionController.attach(
                                    tv = tvCode,
                                    meta = SelectionHostMeta(
                                        hostId = "code:${item.id}:$segIdx",
                                        kind = SelectionHostKind.CODE,
                                        item = item,
                                        codeLang = seg.lang
                                    ),
                                    onActionModeDestroyed = { flushPendingContentIfIdle() }
                                )
                                val hScroll = CodeBlockHorizontalScrollView(ctx).apply {
                                    isFillViewport = true
                                    isHorizontalScrollBarEnabled = true
                                    overScrollMode = View.OVER_SCROLL_IF_CONTENT_SCROLLS
                                    addView(
                                        tvCode,
                                        FrameLayout.LayoutParams(
                                            ViewGroup.LayoutParams.WRAP_CONTENT,
                                            ViewGroup.LayoutParams.WRAP_CONTENT
                                        )
                                    )
                                }
                                card.addView(
                                    hScroll,
                                    LinearLayout.LayoutParams(
                                        ViewGroup.LayoutParams.MATCH_PARENT,
                                        ViewGroup.LayoutParams.WRAP_CONTENT
                                    )
                                )

                                // Divider + Copy / Free Select bar directly below each code block!
                                val div = View(ctx).apply {
                                    setBackgroundColor(ContextCompat.getColor(ctx, R.color.border_subtle))
                                }
                                card.addView(div, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (1 * dp).toInt().coerceAtLeast(1)))

                                val footer = LinearLayout(ctx).apply {
                                    orientation = LinearLayout.HORIZONTAL
                                    gravity = android.view.Gravity.CENTER_VERTICAL
                                    setBackgroundColor(ContextCompat.getColor(ctx, R.color.bg_code_header))
                                    setPadding((10 * dp).toInt(), (5 * dp).toInt(), (10 * dp).toInt(), (5 * dp).toInt())
                                }
                                val btnCopyCode = TextView(ctx).apply {
                                    text = "复制代码"
                                    textSize = 11.5f
                                    setTextColor(ContextCompat.getColor(ctx, R.color.accent_blue))
                                    setCompoundDrawablesWithIntrinsicBounds(R.drawable.ic_copy, 0, 0, 0)
                                    compoundDrawablePadding = (4 * dp).toInt()
                                    setPadding((4 * dp).toInt(), (3 * dp).toInt(), (8 * dp).toInt(), (3 * dp).toInt())
                                    isClickable = true
                                    isFocusable = true
                                    setOnClickListener { onCopyText(seg.code) }
                                }
                                val btnSelectCode = TextView(ctx).apply {
                                    text = "自由选字"
                                    textSize = 11.5f
                                    setTextColor(ContextCompat.getColor(ctx, R.color.text_secondary))
                                    setPadding((8 * dp).toInt(), (3 * dp).toInt(), (4 * dp).toInt(), (3 * dp).toInt())
                                    isClickable = true
                                    isFocusable = true
                                    setOnClickListener {
                                        onFreeSelectText("$langText 代码", seg.code, item.seq.toLong(), ChatQuoteHelper.ROLE_ASSISTANT, true, seg.lang, item)
                                    }
                                }
                                footer.addView(btnCopyCode)
                                footer.addView(View(ctx), LinearLayout.LayoutParams(0, 1, 1f))
                                footer.addView(btnSelectCode)
                                card.addView(footer)

                                val cardLp = LinearLayout.LayoutParams(
                                    ViewGroup.LayoutParams.MATCH_PARENT,
                                    ViewGroup.LayoutParams.WRAP_CONTENT
                                ).apply {
                                    topMargin = if (segIdx > 0) (8 * dp).toInt() else (2 * dp).toInt()
                                    bottomMargin = (2 * dp).toInt()
                                }
                                b.llAssistantBlocks.addView(card, cardLp)
                            }
                        }
                    }
                }
            }

            boundFileCardsVersion = fileCardsVersion
            val expectedCardSeq = ++fileCardsBindSeq

            b.llFileCards.removeAllViews()
            if (cardRefs.isEmpty()) {
                b.llFileCards.visibility = View.GONE
            } else {
                onFileCardBound()
                b.llFileCards.visibility = View.VISIBLE
                val app = AgyChatApp.instance
                for ((cardIdx, ref) in cardRefs.withIndex()) {
                    val isAudioFile = CodeHighlighter.isAudio(ref.label)
                    if (isAudioFile) {
                        val audioKey = ChatInlineAudioPlayer.buildKey(hostTag.hostId, ref.remotePath)
                        val cachedSize = app.api.getCachedFileSize(hostTag.hostId, ref.remotePath)
                        val defaultSub = when {
                            cachedSize != null && cachedSize > 0L -> "${DownloadTaskStore.formatBytes(cachedSize)} · 点击原地播放"
                            cachedSize != null || hostTag.hostId.isBlank() -> "点击原地播放"
                            else -> "获取大小中... · 点击原地播放"
                        }

                        val card = LinearLayout(ctx).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = android.view.Gravity.CENTER_VERTICAL
                            setBackgroundResource(R.drawable.bg_tool_card_clickable)
                            setPadding((10 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt())
                            isClickable = true
                            isFocusable = true
                            setOnClickListener { inlineAudioPlayer.toggle(ref.remotePath, ref.label) }
                        }

                        val btnPlayBg = GradientDrawable().apply {
                            shape = GradientDrawable.OVAL
                            setColor(ContextCompat.getColor(ctx, R.color.accent_blue))
                        }
                        val ivPlayIcon = ImageView(ctx).apply {
                            setImageResource(R.drawable.ic_play_arrow)
                            setColorFilter(Color.WHITE)
                            scaleType = ImageView.ScaleType.CENTER_INSIDE
                        }
                        val pbPlayLoading = ProgressBar(ctx, null, android.R.attr.progressBarStyleSmall).apply {
                            isIndeterminate = true
                            indeterminateTintList = ColorStateList.valueOf(Color.WHITE)
                            visibility = View.GONE
                        }
                        val btnPlayBox = FrameLayout(ctx).apply {
                            background = btnPlayBg
                            addView(
                                ivPlayIcon,
                                FrameLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt(), android.view.Gravity.CENTER)
                            )
                            addView(
                                pbPlayLoading,
                                FrameLayout.LayoutParams((16 * dp).toInt(), (16 * dp).toInt(), android.view.Gravity.CENTER)
                            )
                        }
                        card.addView(
                            btnPlayBox,
                            LinearLayout.LayoutParams((36 * dp).toInt(), (36 * dp).toInt()).apply {
                                marginEnd = (10 * dp).toInt()
                            }
                        )

                        val infoCol = LinearLayout(ctx).apply {
                            orientation = LinearLayout.VERTICAL
                        }
                        val tvName = TextView(ctx).apply {
                            text = ref.label
                            textSize = 13.5f
                            setTypeface(typeface, android.graphics.Typeface.BOLD)
                            setTextColor(ContextCompat.getColor(ctx, R.color.text_primary))
                            maxLines = 1
                            ellipsize = android.text.TextUtils.TruncateAt.MIDDLE
                        }
                        val pbAudio = ProgressBar(ctx, null, android.R.attr.progressBarStyleHorizontal).apply {
                            max = 100
                            progress = 0
                            visibility = View.GONE
                            progressDrawable.setTint(ContextCompat.getColor(ctx, R.color.status_green))
                        }
                        val tvSub = TextView(ctx).apply {
                            text = defaultSub
                            textSize = 11.5f
                            setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                            maxLines = 1
                            ellipsize = android.text.TextUtils.TruncateAt.END
                            setPadding(0, (2 * dp).toInt(), 0, 0)
                            tag = "${hostTag.hostId}|${ref.remotePath}"
                        }
                        infoCol.addView(tvName)
                        infoCol.addView(
                            pbAudio,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (3 * dp).toInt()).apply {
                                topMargin = (5 * dp).toInt()
                                bottomMargin = (2 * dp).toInt()
                            }
                        )
                        infoCol.addView(tvSub)
                        card.addView(infoCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

                        val ivSaveVisual = ImageView(ctx).apply {
                            setImageResource(R.drawable.ic_download)
                            setColorFilter(ContextCompat.getColor(ctx, R.color.text_secondary))
                            setBackgroundResource(R.drawable.bg_pill_ripple)
                            setPadding((7 * dp).toInt(), (7 * dp).toInt(), (7 * dp).toInt(), (7 * dp).toInt())
                            isDuplicateParentStateEnabled = true
                        }
                        val btnSaveWrap = FrameLayout(ctx).apply {
                            contentDescription = "保存音频"
                            isClickable = true
                            isFocusable = true
                            setOnClickListener { onSaveAudioFile(ref.remotePath, ref.label) }
                            addView(
                                ivSaveVisual,
                                FrameLayout.LayoutParams((32 * dp).toInt(), (32 * dp).toInt(), android.view.Gravity.CENTER)
                            )
                        }
                        card.addView(
                            btnSaveWrap,
                            LinearLayout.LayoutParams((46 * dp).toInt(), (46 * dp).toInt()).apply {
                                marginStart = (2 * dp).toInt()
                            }
                        )

                        val audioRefs = InlineAudioCardRefs(audioKey, btnPlayBg, ivPlayIcon, pbPlayLoading, tvSub, pbAudio, defaultSub)
                        card.tag = audioRefs
                        applyInlineAudioCardState(audioRefs, inlineAudioPlayer.state.value, ctx)

                        b.llFileCards.addView(
                            card,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                if (cardIdx > 0) topMargin = (6 * dp).toInt()
                            }
                        )

                        if (cachedSize == null && hostTag.hostId.isNotBlank()) {
                            val expectedTag = "${hostTag.hostId}|${ref.remotePath}"
                            val expectedKey = contentKey
                            scope.launch {
                                val bytes = withContext(Dispatchers.IO) {
                                    app.api.fetchFileSize(ref.remotePath, hostTag)
                                }
                                if (boundContentKey == expectedKey &&
                                    fileCardsBindSeq == expectedCardSeq &&
                                    card.parent === b.llFileCards &&
                                    tvSub.tag == expectedTag &&
                                    app.currentHostEpoch() == hostTag.epoch
                                ) {
                                    audioRefs.defaultSubText = if (bytes > 0L) {
                                        "${DownloadTaskStore.formatBytes(bytes)} · 点击原地播放"
                                    } else {
                                        "点击原地播放"
                                    }
                                    applyInlineAudioCardState(audioRefs, inlineAudioPlayer.state.value, ctx)
                                }
                            }
                        }
                        continue
                    }

                    val badgeStyle = UiFormatHelper.fileBadgeStyle(ref.label)
                    val isAudioOrVideo = CodeHighlighter.isAudio(ref.label) || CodeHighlighter.isVideo(ref.label)
                    val canPreview = CodeHighlighter.isInAppPreviewable(ref.label)
                    val isApk = ref.label.endsWith(".apk", ignoreCase = true)
                    val existingTask = DownloadTaskStore.peekLatestHostFileTask(hostTag.hostId, ref.remotePath)
                    val isDownloading = existingTask?.status == DownloadTask.STATUS_DOWNLOADING
                    val isPaused = existingTask?.status == DownloadTask.STATUS_PAUSED && existingTask.downloadedBytes > 0L
                    val isCompletedTask = existingTask?.status == DownloadTask.STATUS_COMPLETED
                    val minFreshAt = itemCreatedAtMs ?: 0L
                    val cachedMeta = app.api.getCachedFileMeta(hostTag.hostId, ref.remotePath, minFreshAtMs = minFreshAt)
                    val cachedSize = cachedMeta?.bytes
                    var isStaleUpdate = isCompletedTask && existingTask != null &&
                        DownloadTaskStore.isCompletedTaskStale(existingTask, cachedMeta, itemCreatedAtMs)
                    var isDownloaded = isCompletedTask && !isStaleUpdate

                    val taskDownloadedBytes = (existingTask?.downloadedBytes ?: 0L).coerceAtLeast(0L)
                    val taskTotalBytes = when {
                        (existingTask?.totalBytes ?: -1L) > 0L -> existingTask!!.totalBytes
                        cachedSize != null && cachedSize > 0L -> cachedSize
                        else -> -1L
                    }
                    val taskProgressFraction = if (taskTotalBytes > 0L) {
                        (taskDownloadedBytes.toFloat() / taskTotalBytes.toFloat()).coerceIn(0f, 1f)
                    } else 0f
                    val taskProgressPct = if (taskTotalBytes > 0L) {
                        ((taskDownloadedBytes * 100L) / taskTotalBytes).toInt().coerceIn(0, 100)
                    } else -1

                    fun buildDownloadSubtext(
                        downloadedBytes: Long = taskDownloadedBytes,
                        totalOverride: Long = taskTotalBytes,
                        speedBps: Long = (existingTask?.speedBps ?: 0L).coerceAtLeast(0L)
                    ): String {
                        val dl = downloadedBytes.coerceAtLeast(0L)
                        val spd = speedBps.coerceAtLeast(0L)
                        return if (isPaused) {
                            when {
                                totalOverride > 0L ->
                                    "已暂停 · ${DownloadTaskStore.formatBytes(dl)} / ${DownloadTaskStore.formatBytes(totalOverride)}"
                                dl > 0L ->
                                    "已暂停 · ${DownloadTaskStore.formatBytes(dl)}"
                                else -> "已暂停 · 点击继续"
                            }
                        } else {
                            buildString {
                                when {
                                    totalOverride > 0L -> {
                                        append(DownloadTaskStore.formatBytes(dl))
                                        append(" / ")
                                        append(DownloadTaskStore.formatBytes(totalOverride))
                                        if (spd > 0L) {
                                            append(" · ")
                                            append(DownloadTaskStore.formatBytes(spd))
                                            append("/s")
                                        } else if (dl == 0L) {
                                            append(" · 连接中")
                                        }
                                    }
                                    dl > 0L -> {
                                        append("已下载 ")
                                        append(DownloadTaskStore.formatBytes(dl))
                                        if (spd > 0L) {
                                            append(" · ")
                                            append(DownloadTaskStore.formatBytes(spd))
                                            append("/s")
                                        }
                                    }
                                    else -> append("正在连接...")
                                }
                            }
                        }
                    }

                    fun buildActionHint(downloaded: Boolean, stale: Boolean): String = when {
                        isDownloading || isPaused -> buildDownloadSubtext()
                        stale -> "文件已更新，点击下载"
                        downloaded && isApk -> "已下载 · 点击安装"
                        downloaded -> "已下载 · 点击打开"
                        isAudioOrVideo -> "点击播放或下载"
                        canPreview -> "点击预览或下载"
                        else -> "点击下载"
                    }
                    val actionHint = buildActionHint(isDownloaded, isStaleUpdate)

                    val isNight = (ctx.resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK) ==
                        Configuration.UI_MODE_NIGHT_YES
                    val pausedTextColor = ContextCompat.getColor(ctx, R.color.status_amber_text)

                    var cardProgressDrawable: RoundedProgressCardDrawable? = null
                    val card = LinearLayout(ctx).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = android.view.Gravity.CENTER_VERTICAL
                        if (isDownloading || isPaused) {
                            val baseColor = ContextCompat.getColor(ctx, R.color.bg_card_tool)
                            val borderBase = ContextCompat.getColor(ctx, R.color.border_subtle)
                            val toneColor = ContextCompat.getColor(
                                ctx,
                                if (isPaused) R.color.status_amber else R.color.accent_blue
                            )
                            val fillAlpha = when {
                                isPaused && isNight -> 52
                                isPaused -> 26
                                isNight -> 58
                                else -> 46
                            }
                            val strokeAlpha = if (isNight) 96 else 80
                            val fillColor = ColorUtils.compositeColors(
                                ColorUtils.setAlphaComponent(toneColor, fillAlpha),
                                baseColor
                            )
                            val strokeColor = ColorUtils.compositeColors(
                                ColorUtils.setAlphaComponent(toneColor, strokeAlpha),
                                borderBase
                            )
                            val drawable = RoundedProgressCardDrawable(
                                baseColor = baseColor,
                                fillColor = fillColor,
                                strokeColor = strokeColor,
                                cornerRadiusPx = 12f * dp,
                                strokeWidthPx = 1f * dp,
                                initialProgress = taskProgressFraction
                            )
                            cardProgressDrawable = drawable
                            val rippleColor = ColorUtils.setAlphaComponent(toneColor, if (isNight) 44 else 32)
                            val rippleMask = GradientDrawable().apply {
                                shape = GradientDrawable.RECTANGLE
                                cornerRadius = 12f * dp
                                setColor(Color.WHITE)
                            }
                            background = RippleDrawable(ColorStateList.valueOf(rippleColor), drawable, rippleMask)
                        } else {
                            setBackgroundResource(R.drawable.bg_tool_card_clickable)
                        }
                        setPadding((10 * dp).toInt(), (9 * dp).toInt(), (10 * dp).toInt(), (9 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                        setOnClickListener { onRefClick(ref) }
                    }

                    val iconBox = FrameLayout(ctx)
                    val tvExt = TextView(ctx).apply {
                        text = badgeStyle.label
                        textSize = 10f
                        setTypeface(typeface, android.graphics.Typeface.BOLD)
                        setTextColor(android.graphics.Color.WHITE)
                        gravity = android.view.Gravity.CENTER
                        background = android.graphics.drawable.GradientDrawable().apply {
                            shape = android.graphics.drawable.GradientDrawable.RECTANGLE
                            cornerRadius = 9f * dp
                            setColor(badgeStyle.bgColor)
                        }
                    }
                    val ivApkIcon = ImageView(ctx).apply {
                        scaleType = ImageView.ScaleType.FIT_CENTER
                        visibility = View.GONE
                    }
                    iconBox.addView(tvExt, FrameLayout.LayoutParams(FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.MATCH_PARENT))
                    iconBox.addView(ivApkIcon, FrameLayout.LayoutParams(FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.MATCH_PARENT))
                    card.addView(
                        iconBox,
                        LinearLayout.LayoutParams((36 * dp).toInt(), (36 * dp).toInt()).apply {
                            marginEnd = (10 * dp).toInt()
                        }
                    )

                    val infoCol = LinearLayout(ctx).apply {
                        orientation = LinearLayout.VERTICAL
                    }
                    val tvName = TextView(ctx).apply {
                        text = ref.label
                        textSize = 13.5f
                        setTypeface(typeface, android.graphics.Typeface.BOLD)
                        setTextColor(ContextCompat.getColor(ctx, R.color.text_primary))
                        maxLines = 1
                        ellipsize = android.text.TextUtils.TruncateAt.MIDDLE
                    }
                    val tvSub = TextView(ctx).apply {
                        text = when {
                            isDownloading || isPaused -> actionHint
                            cachedSize != null && cachedSize > 0L -> "${DownloadTaskStore.formatBytes(cachedSize)} · $actionHint"
                            isDownloaded && (existingTask?.totalBytes ?: -1L) > 0L ->
                                "${DownloadTaskStore.formatBytes(existingTask!!.totalBytes)} · $actionHint"
                            cachedSize != null || hostTag.hostId.isBlank() -> actionHint
                            else -> "获取大小中... · $actionHint"
                        }
                        textSize = 11.5f
                        setTextColor(
                            when {
                                isPaused -> pausedTextColor
                                isDownloading -> ContextCompat.getColor(ctx, R.color.text_secondary)
                                isStaleUpdate -> ContextCompat.getColor(ctx, R.color.status_amber_text)
                                isDownloaded -> ContextCompat.getColor(ctx, R.color.status_green_text)
                                else -> ContextCompat.getColor(ctx, R.color.text_muted)
                            }
                        )
                        if (isDownloading || isPaused) {
                            fontFeatureSettings = "tnum"
                        }
                        maxLines = 1
                        ellipsize = android.text.TextUtils.TruncateAt.END
                        setPadding(0, (2 * dp).toInt(), 0, 0)
                        tag = "${hostTag.hostId}|${ref.remotePath}"
                    }
                    val tvApkPkg = TextView(ctx).apply {
                        textSize = 10.5f
                        setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                        maxLines = 1
                        ellipsize = android.text.TextUtils.TruncateAt.MIDDLE
                        visibility = View.GONE
                    }
                    infoCol.addView(tvName)
                    infoCol.addView(tvSub)
                    infoCol.addView(tvApkPkg)
                    card.addView(infoCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

                    var apkInspected = false
                    fun applyApkInspectToCard(info: ApkInspectResult) {
                        if (!info.valid || isStaleUpdate) return
                        apkInspected = true
                        info.iconBitmap?.let { bmp ->
                            if (!bmp.isRecycled) {
                                ivApkIcon.setImageBitmap(bmp)
                                ivApkIcon.visibility = View.VISIBLE
                                tvExt.visibility = View.GONE
                            }
                        }
                        val label = info.appLabel.ifBlank { ref.label }
                        tvName.text = "$label · ${info.versionDisplay()}"
                        val cmpLabel = when (info.comparison) {
                            ApkInstallComparison.UPGRADE -> "可覆盖升级"
                            ApkInstallComparison.SAME_VERSION -> "同版本重装"
                            ApkInstallComparison.DOWNGRADE -> "版本降级"
                            ApkInstallComparison.SIGNATURE_MISMATCH -> "⚠\uFE0E 签名不一致"
                            ApkInstallComparison.NOT_INSTALLED -> "未安装"
                        }
                        val sz = if (info.fileSize > 0L) DownloadTaskStore.formatBytes(info.fileSize) else ""
                        tvSub.text = listOfNotNull(
                            sz.takeIf { it.isNotEmpty() },
                            cmpLabel
                        ).joinToString(" · ")
                        tvSub.setTextColor(
                            ContextCompat.getColor(
                                ctx,
                                if (info.comparison == ApkInstallComparison.SIGNATURE_MISMATCH) R.color.status_amber_text else R.color.status_green_text
                            )
                        )
                        if (info.packageName.isNotBlank()) {
                            tvApkPkg.text = info.packageName
                            tvApkPkg.visibility = View.VISIBLE
                        }
                    }

                    val triggerApkInspectIfNeeded: () -> Unit = {
                        if (isDownloaded && isApk && existingTask != null && ApkInspector.isInspectableApkTask(existingTask)) {
                            val inspectKey = ApkInspector.memoryCacheKey(existingTask)
                            val cachedApk = ApkInspector.getCached(inspectKey)
                            if (cachedApk != null) {
                                applyApkInspectToCard(cachedApk)
                            } else {
                                val expectedTag = "${hostTag.hostId}|${ref.remotePath}"
                                val expectedKey = contentKey
                                scope.launch {
                                    val inspected = ApkInspector.inspect(ctx, existingTask)
                                    if (boundContentKey == expectedKey &&
                                        fileCardsBindSeq == expectedCardSeq &&
                                        card.parent === b.llFileCards &&
                                        tvSub.tag == expectedTag &&
                                        app.currentHostEpoch() == hostTag.epoch &&
                                        isDownloaded && !isStaleUpdate
                                    ) {
                                        applyApkInspectToCard(inspected)
                                    }
                                }
                            }
                        }
                    }

                    val bindDownloadedDirectOpen: (TextView) -> Unit = { btn ->
                        btn.setOnClickListener {
                            if (isStaleUpdate || existingTask == null) {
                                onRefClick(ref)
                                return@setOnClickListener
                            }
                            // Guard against stale same-path APK before launching installer directly.
                            val latestMeta = app.api.getCachedFileMeta(hostTag.hostId, ref.remotePath, minFreshAtMs = minFreshAt)
                            if (latestMeta == null ||
                                DownloadTaskStore.isCompletedTaskStale(existingTask, latestMeta, itemCreatedAtMs)
                            ) {
                                onRefClick(ref)
                                return@setOnClickListener
                            }
                            when (DownloadTaskStore.openDownloadedHostTask(ctx, existingTask)) {
                                DownloadTaskStore.OpenTaskResult.OPENED -> Unit
                                DownloadTaskStore.OpenTaskResult.NEED_INSTALL_PERMISSION -> {
                                    Toast.makeText(ctx, "请授予「安装未知应用」权限后再次点击安装", Toast.LENGTH_LONG).show()
                                }
                                DownloadTaskStore.OpenTaskResult.FILE_MISSING -> {
                                    Toast.makeText(ctx, "本地文件已被移除，请重新下载", Toast.LENGTH_SHORT).show()
                                    onRefClick(ref)
                                }
                                DownloadTaskStore.OpenTaskResult.FAILED -> {
                                    Toast.makeText(ctx, "无法直接打开该文件", Toast.LENGTH_LONG).show()
                                }
                            }
                        }
                    }

                    triggerApkInspectIfNeeded()

                    var actionPillView: TextView? = null
                    if (isDownloaded || isStaleUpdate || isDownloading || isPaused || canPreview) {
                        val pillLabel = when {
                            isDownloading -> if (taskProgressPct >= 0) "$taskProgressPct%" else "下载中"
                            isPaused -> if (taskProgressPct >= 0) "\u25B8 $taskProgressPct%" else "继续"
                            isStaleUpdate && canPreview -> if (isAudioOrVideo) "播放" else "预览"
                            isStaleUpdate -> "下载"
                            isDownloaded && isApk -> "安装"
                            isDownloaded -> "打开"
                            isAudioOrVideo -> "播放"
                            else -> "预览"
                        }
                        val pillColor = when {
                            isPaused -> pausedTextColor
                            isStaleUpdate -> ContextCompat.getColor(ctx, R.color.status_amber_text)
                            isDownloaded -> ContextCompat.getColor(ctx, R.color.status_green_text)
                            else -> ContextCompat.getColor(ctx, R.color.accent_blue_text)
                        }
                        val tvAction = TextView(ctx).apply {
                            text = pillLabel
                            textSize = 11.5f
                            setTypeface(typeface, android.graphics.Typeface.BOLD)
                            setTextColor(pillColor)
                            if (isDownloading || isPaused) {
                                val toneColor = ContextCompat.getColor(
                                    ctx,
                                    if (isPaused) R.color.status_amber else R.color.accent_blue
                                )
                                val surfaceBg = ContextCompat.getColor(
                                    ctx,
                                    if (isNight) R.color.bg_root else R.color.bg_surface
                                )
                                val pillStroke = ColorUtils.setAlphaComponent(toneColor, if (isNight) 110 else 96)
                                val pillShape = GradientDrawable().apply {
                                    shape = GradientDrawable.RECTANGLE
                                    cornerRadius = 20f * dp
                                    setColor(surfaceBg)
                                    setStroke((1 * dp).toInt().coerceAtLeast(1), pillStroke)
                                }
                                val pillMask = GradientDrawable().apply {
                                    shape = GradientDrawable.RECTANGLE
                                    cornerRadius = 20f * dp
                                    setColor(Color.WHITE)
                                }
                                val pillRipple = ColorUtils.setAlphaComponent(toneColor, if (isNight) 48 else 36)
                                background = RippleDrawable(ColorStateList.valueOf(pillRipple), pillShape, pillMask)
                                gravity = android.view.Gravity.CENTER
                                minWidth = (52 * dp).toInt()
                                fontFeatureSettings = "tnum"
                            } else {
                                setBackgroundResource(R.drawable.bg_pill_ripple)
                            }
                            setPadding((10 * dp).toInt(), (5 * dp).toInt(), (10 * dp).toInt(), (5 * dp).toInt())
                            when {
                                isStaleUpdate || isPaused -> setOnClickListener { onRefClick(ref) }
                                isDownloaded && existingTask != null && !canPreview -> bindDownloadedDirectOpen(this)
                                isDownloading -> {
                                    setOnClickListener {
                                        ctx.startActivity(Intent(ctx, DownloadManagerActivity::class.java))
                                    }
                                }
                            }
                        }
                        actionPillView = tvAction
                        card.addView(
                            tvAction,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                marginStart = (8 * dp).toInt()
                            }
                        )
                    } else {
                        val ivAction = ImageView(ctx).apply {
                            setImageResource(R.drawable.ic_download)
                            setColorFilter(ContextCompat.getColor(ctx, R.color.accent_blue_text))
                            setBackgroundResource(R.drawable.bg_pill_ripple)
                            setPadding((7 * dp).toInt(), (7 * dp).toInt(), (7 * dp).toInt(), (7 * dp).toInt())
                        }
                        card.addView(
                            ivAction,
                            LinearLayout.LayoutParams((32 * dp).toInt(), (32 * dp).toInt()).apply {
                                marginStart = (8 * dp).toInt()
                            }
                        )
                    }

                    b.llFileCards.addView(
                        card,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            if (cardIdx > 0) topMargin = (6 * dp).toInt()
                        }
                    )

                    if (cachedMeta == null && hostTag.hostId.isNotBlank()) {
                        val expectedTag = "${hostTag.hostId}|${ref.remotePath}"
                        val expectedKey = contentKey
                        scope.launch {
                            val freshMeta = withContext(Dispatchers.IO) {
                                app.api.fetchFileMeta(ref.remotePath, hostTag, minFreshAtMs = minFreshAt)
                            }
                            if (boundContentKey == expectedKey &&
                                fileCardsBindSeq == expectedCardSeq &&
                                card.parent === b.llFileCards &&
                                tvSub.tag == expectedTag &&
                                app.currentHostEpoch() == hostTag.epoch
                            ) {
                                val latestTask = DownloadTaskStore.peekLatestHostFileTask(hostTag.hostId, ref.remotePath)
                                if (latestTask?.status != existingTask?.status) {
                                    return@launch
                                }
                                val bytes = freshMeta?.bytes ?: -1L
                                if (isCompletedTask && existingTask != null &&
                                    latestTask?.id == existingTask.id &&
                                    DownloadTaskStore.isCompletedTaskStale(existingTask, freshMeta, itemCreatedAtMs)
                                ) {
                                    isStaleUpdate = true
                                    isDownloaded = false
                                    apkInspected = false
                                    ivApkIcon.visibility = View.GONE
                                    tvExt.visibility = View.VISIBLE
                                    tvName.text = ref.label
                                    tvApkPkg.visibility = View.GONE
                                    val updatedHint = buildActionHint(downloaded = false, stale = true)
                                    tvSub.text = if (bytes > 0L) {
                                        "${DownloadTaskStore.formatBytes(bytes)} · $updatedHint"
                                    } else {
                                        updatedHint
                                    }
                                    tvSub.setTextColor(ContextCompat.getColor(ctx, R.color.status_amber_text))
                                    actionPillView?.apply {
                                        text = if (canPreview) {
                                            if (isAudioOrVideo) "播放" else "预览"
                                        } else "下载"
                                        setTextColor(ContextCompat.getColor(ctx, R.color.status_amber_text))
                                        setOnClickListener { onRefClick(ref) }
                                    }
                                } else if (isCompletedTask && existingTask != null &&
                                    latestTask?.id == existingTask.id &&
                                    isStaleUpdate
                                ) {
                                    // HEAD confirmed remote content matches local copy; revert timestamp-fallback stale state.
                                    isStaleUpdate = false
                                    isDownloaded = true
                                    val freshHint = buildActionHint(downloaded = true, stale = false)
                                    val displayBytes = if (bytes > 0L) bytes else existingTask.totalBytes
                                    tvSub.text = if (displayBytes > 0L) {
                                        "${DownloadTaskStore.formatBytes(displayBytes)} · $freshHint"
                                    } else {
                                        freshHint
                                    }
                                    tvSub.setTextColor(ContextCompat.getColor(ctx, R.color.status_green_text))
                                    actionPillView?.apply {
                                        text = if (isApk) "安装" else "打开"
                                        setTextColor(ContextCompat.getColor(ctx, R.color.status_green_text))
                                        if (!canPreview) {
                                            bindDownloadedDirectOpen(this)
                                        } else {
                                            setOnClickListener { onRefClick(ref) }
                                        }
                                    }
                                    triggerApkInspectIfNeeded()
                                } else if ((isDownloading || isPaused) && latestTask != null) {
                                    val liveDl = latestTask.downloadedBytes.coerceAtLeast(0L)
                                    val liveTotal = when {
                                        latestTask.totalBytes > 0L -> latestTask.totalBytes
                                        bytes > 0L -> bytes
                                        else -> -1L
                                    }
                                    val liveSpeed = latestTask.speedBps.coerceAtLeast(0L)
                                    if (liveTotal > 0L) {
                                        tvSub.text = buildDownloadSubtext(
                                            downloadedBytes = liveDl,
                                            totalOverride = liveTotal,
                                            speedBps = liveSpeed
                                        )
                                        val frac = (liveDl.toFloat() / liveTotal.toFloat()).coerceIn(0f, 1f)
                                        val pct = ((liveDl * 100L) / liveTotal).toInt().coerceIn(0, 100)
                                        cardProgressDrawable?.setProgressFraction(frac)
                                        actionPillView?.text = if (isPaused) "\u25B8 $pct%" else "$pct%"
                                    }
                                } else if (!apkInspected && !isDownloading && !isPaused) {
                                    val hintNow = buildActionHint(isDownloaded, isStaleUpdate)
                                    tvSub.text = if (bytes > 0L) {
                                        "${DownloadTaskStore.formatBytes(bytes)} · $hintNow"
                                    } else {
                                        hintNow
                                    }
                                }
                            }
                        }
                    }
                }
            }

            if (contentChanged) {
                b.llFileChips.removeAllViews()
                if (chipRefs.isEmpty()) {
                    b.llFileChips.visibility = View.GONE
                } else {
                    b.llFileChips.visibility = View.VISIBLE
                    b.llFileChips.horizontalSpacingPx = (6 * dp).toInt()
                    b.llFileChips.verticalSpacingPx = (6 * dp).toInt()
                    for (ref in chipRefs) {
                        val chip = TextView(ctx).apply {
                            text = ref.label
                            textSize = 12f
                            isSingleLine = true
                            maxLines = 1
                            ellipsize = TextUtils.TruncateAt.MIDDLE
                            gravity = Gravity.CENTER_VERTICAL
                            setTextColor(ContextCompat.getColor(ctx, R.color.accent_blue_text))
                            setBackgroundResource(R.drawable.bg_pill_ripple)
                            setCompoundDrawablesWithIntrinsicBounds(R.drawable.ic_download, 0, 0, 0)
                            compoundDrawablePadding = (5 * dp).toInt()
                            setPadding((10 * dp).toInt(), (5 * dp).toInt(), (12 * dp).toInt(), (5 * dp).toInt())
                            isClickable = true
                            isFocusable = true
                            setOnClickListener { onRefClick(ref) }
                        }
                        val lp = ViewGroup.LayoutParams(
                            ViewGroup.LayoutParams.WRAP_CONTENT,
                            ViewGroup.LayoutParams.WRAP_CONTENT
                        )
                        b.llFileChips.addView(chip, lp)
                    }
                }
            }
        }

        private fun buildSequenceDiagramChatCard(
            ctx: Context,
            dp: Float,
            item: AgyChatItem,
            segIdx: Int,
            seg: MarkdownRichSegmenter.Segment.Code,
            normalizedSource: String,
            diagram: SeqDiagram,
            cardState: SeqCardUiState,
            selectionController: SelectionActionController,
            onCopyText: (String) -> Unit,
            onActionModeDestroyed: () -> Unit
        ): LinearLayout {
            val isNight = ThemeHelper.isNightMode(ctx)
            val seqTheme = SequenceDiagramThemes.forNightMode(isNight)

            val card = LinearLayout(ctx).apply {
                orientation = LinearLayout.VERTICAL
                setBackgroundResource(R.drawable.bg_code_card)
                clipToOutline = true
                foreground = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = 11f * dp
                    setColor(Color.TRANSPARENT)
                    setStroke(
                        (1 * dp).toInt().coerceAtLeast(1),
                        ContextCompat.getColor(ctx, R.color.border_subtle)
                    )
                }
            }

            // Header bar (44dp height, zero bare Emoji, 44dp touch targets via InsetDrawable + padding restoration)
            val headerBar = LinearLayout(ctx).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                minimumHeight = (44 * dp).toInt()
                setBackgroundColor(ContextCompat.getColor(ctx, R.color.bg_code_header))
                setPadding((10 * dp).toInt(), 0, (4 * dp).toInt(), 0)
            }
            headerBar.addView(
                ImageView(ctx).apply {
                    setImageResource(R.drawable.ic_peer_proto_exchange)
                    imageTintList = ColorStateList.valueOf(ContextCompat.getColor(ctx, R.color.accent_blue_text))
                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                },
                LinearLayout.LayoutParams((14 * dp).toInt(), (14 * dp).toInt()).apply {
                    marginEnd = (6 * dp).toInt()
                }
            )
            val tvTitle = TextView(ctx).apply {
                text = "时序图"
                textSize = 12f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(ctx, R.color.text_primary))
                maxLines = 1
            }
            headerBar.addView(tvTitle)

            val tvStats = TextView(ctx).apply {
                text = " · ${diagram.participantCount}×${diagram.stepCount}"
                textSize = 11f
                fontFeatureSettings = "tnum"
                setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
            }
            headerBar.addView(
                tvStats,
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = (4 * dp).toInt()
                }
            )

            fun makeHeaderAction(label: String, desc: String, accent: Boolean = false): TextView {
                val fg = ContextCompat.getColor(
                    ctx,
                    if (accent) R.color.accent_blue_text else R.color.text_secondary
                )
                val rippleColor = ContextCompat.getColor(ctx, R.color.fed_ripple_blue)
                val insetV = (8 * dp).toInt()
                return TextView(ctx).apply {
                    text = label
                    textSize = 11.5f
                    setTypeface(typeface, if (accent) Typeface.BOLD else Typeface.NORMAL)
                    setTextColor(fg)
                    gravity = Gravity.CENTER
                    minWidth = (44 * dp).toInt()
                    minHeight = (44 * dp).toInt()
                    isClickable = true
                    isFocusable = true
                    contentDescription = desc
                    val visualBg = FedUiHelper.buildPillRippleDrawable(
                        context = ctx,
                        fillColor = Color.TRANSPARENT,
                        strokeColor = Color.TRANSPARENT,
                        rippleColor = rippleColor,
                        cornerRadiusDp = 6f,
                        strokeWidthDp = 0f
                    )
                    background = InsetDrawable(visualBg, 0, insetV, 0, insetV)
                    setPaddingRelative((8 * dp).toInt(), insetV, (8 * dp).toInt(), insetV)
                }
            }

            val btnToggle = makeHeaderAction(
                if (cardState.showSource) "图表" else "源码",
                "切换查看时序图或 Mermaid 源码"
            )
            val btnCopy = makeHeaderAction("复制", "复制时序图源码")
            val btnFullscreen = makeHeaderAction("全屏", "全屏缩放预览时序图", accent = true)

            headerBar.addView(btnToggle, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            headerBar.addView(btnCopy, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            headerBar.addView(btnFullscreen, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            card.addView(headerBar, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

            card.addView(
                View(ctx).apply { setBackgroundColor(ContextCompat.getColor(ctx, R.color.border_subtle)) },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (1 * dp).toInt().coerceAtLeast(1))
            )

            // Diagram viewport (reuses single SequenceDiagramView across expand/collapse & mode switches)
            val diagramWrapper = LinearLayout(ctx).apply {
                orientation = LinearLayout.VERTICAL
                setBackgroundColor(seqTheme.canvasBg)
            }
            val seqView = SequenceDiagramView(ctx).apply {
                setDarkTheme(isNight)
                setDiagram(diagram)
            }
            val naturalHeightPx = ((seqView.getCurrentLayout()?.height ?: 0f) * dp).toInt()
            val maxCollapsedPx = (380 * dp).toInt()
            val needsCollapse = naturalHeightPx > maxCollapsedPx + (24 * dp).toInt()

            val hScroll = CodeBlockHorizontalScrollView(ctx).apply {
                isFillViewport = true
                isHorizontalScrollBarEnabled = true
                overScrollMode = View.OVER_SCROLL_IF_CONTENT_SCROLLS
                addView(
                    seqView,
                    FrameLayout.LayoutParams(
                        ViewGroup.LayoutParams.WRAP_CONTENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    )
                )
            }

            val shadowEdgeColor = if (isNight) Color.argb(92, 0, 0, 0) else Color.argb(22, 15, 23, 42)
            val leftShadow = View(ctx).apply {
                background = GradientDrawable(
                    GradientDrawable.Orientation.LEFT_RIGHT,
                    intArrayOf(shadowEdgeColor, Color.TRANSPARENT)
                )
                isClickable = false
                isFocusable = false
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                visibility = View.GONE
            }
            val rightShadow = View(ctx).apply {
                background = GradientDrawable(
                    GradientDrawable.Orientation.RIGHT_LEFT,
                    intArrayOf(shadowEdgeColor, Color.TRANSPARENT)
                )
                isClickable = false
                isFocusable = false
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                visibility = View.GONE
            }
            val bottomFade = View(ctx).apply {
                background = GradientDrawable(
                    GradientDrawable.Orientation.TOP_BOTTOM,
                    intArrayOf(Color.TRANSPARENT, seqTheme.canvasBg)
                )
                isClickable = false
                isFocusable = false
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            }

            fun updateScrollShadows() {
                val contentW = seqView.width
                val viewW = hScroll.width
                val scrollable = contentW > viewW + 4
                leftShadow.visibility = if (scrollable && hScroll.scrollX > 2) View.VISIBLE else View.GONE
                rightShadow.visibility = if (scrollable && hScroll.scrollX + viewW < contentW - 2) View.VISIBLE else View.GONE
            }
            hScroll.setOnScrollChangeListener { _, _, _, _, _ -> updateScrollShadows() }
            hScroll.addOnLayoutChangeListener { _, _, _, _, _, _, _, _, _ -> updateScrollShadows() }
            seqView.addOnLayoutChangeListener { _, _, _, _, _, _, _, _, _ -> updateScrollShadows() }
            hScroll.post { updateScrollShadows() }

            val diagramClipFrame = FrameLayout(ctx)
            diagramClipFrame.addView(
                hScroll,
                FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
            diagramClipFrame.addView(
                leftShadow,
                FrameLayout.LayoutParams((20 * dp).toInt(), ViewGroup.LayoutParams.MATCH_PARENT, Gravity.START)
            )
            diagramClipFrame.addView(
                rightShadow,
                FrameLayout.LayoutParams((20 * dp).toInt(), ViewGroup.LayoutParams.MATCH_PARENT, Gravity.END)
            )
            diagramClipFrame.addView(
                bottomFade,
                FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (44 * dp).toInt(), Gravity.BOTTOM)
            )
            diagramWrapper.addView(
                diagramClipFrame,
                LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    if (needsCollapse && !cardState.expanded) maxCollapsedPx else ViewGroup.LayoutParams.WRAP_CONTENT
                )
            )

            // Expand / collapse bar (only shown when natural height exceeds 380dp)
            val expandBar = LinearLayout(ctx).apply {
                orientation = LinearLayout.VERTICAL
                gravity = Gravity.CENTER_HORIZONTAL
                setBackgroundColor(ContextCompat.getColor(ctx, R.color.bg_code_header))
                visibility = if (needsCollapse) View.VISIBLE else View.GONE
            }
            expandBar.addView(
                View(ctx).apply { setBackgroundColor(ContextCompat.getColor(ctx, R.color.border_subtle)) },
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (1 * dp).toInt().coerceAtLeast(1))
            )
            val btnExpand = TextView(ctx).apply {
                textSize = 12f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(ctx, R.color.accent_blue_text))
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                background = FedUiHelper.buildPillRippleDrawable(
                    context = ctx,
                    fillColor = Color.TRANSPARENT,
                    strokeColor = Color.TRANSPARENT,
                    rippleColor = ContextCompat.getColor(ctx, R.color.fed_ripple_blue),
                    cornerRadiusDp = 0f,
                    strokeWidthDp = 0f
                )
                setPadding((14 * dp).toInt(), (10 * dp).toInt(), (14 * dp).toInt(), (10 * dp).toInt())
                isClickable = true
                isFocusable = true
            }
            expandBar.addView(
                btnExpand,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )
            diagramWrapper.addView(
                expandBar,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )

            val statsBaseText = " · ${diagram.participantCount}×${diagram.stepCount}"
            fun syncCollapseUi() {
                val collapsed = needsCollapse && !cardState.expanded
                val lp = diagramClipFrame.layoutParams
                val targetH = if (collapsed) maxCollapsedPx else ViewGroup.LayoutParams.WRAP_CONTENT
                if (lp.height != targetH) {
                    lp.height = targetH
                    diagramClipFrame.layoutParams = lp
                }
                bottomFade.visibility = if (collapsed) View.VISIBLE else View.GONE
                btnExpand.text = if (collapsed) {
                    "展开完整时序图（共 ${diagram.stepCount} 步）▾\uFE0E"
                } else {
                    "收起 ▴\uFE0E"
                }
                if (needsCollapse && !cardState.showSource) {
                    tvStats.text = "$statsBaseText ${if (collapsed) "▾\uFE0E" else "▴\uFE0E"}"
                    headerBar.contentDescription = if (collapsed) {
                        "时序图，共 ${diagram.stepCount} 步，已折叠，点击标题栏展开"
                    } else {
                        "时序图，共 ${diagram.stepCount} 步，已展开，点击标题栏收起"
                    }
                } else {
                    tvStats.text = statsBaseText
                    headerBar.contentDescription = null
                }
            }
            fun toggleSeqExpanded() {
                if (!needsCollapse || cardState.showSource) return
                cardState.expanded = !cardState.expanded
                syncCollapseUi()
                hScroll.post { updateScrollShadows() }
            }
            syncCollapseUi()
            btnExpand.setOnClickListener { toggleSeqExpanded() }

            // Source viewport (selectable Mermaid code inside axis-locked horizontal scroll)
            val sourceWrapper = LinearLayout(ctx).apply {
                orientation = LinearLayout.VERTICAL
            }
            val tvSource = SelectionAwareTextView(ctx).apply {
                text = seg.code
                typeface = Typeface.MONOSPACE
                textSize = 12.5f
                setLineSpacing(0f, 1.25f)
                setHorizontallyScrolling(true)
                setTextColor(ContextCompat.getColor(ctx, R.color.text_code_block))
                highlightColor = ContextCompat.getColor(ctx, R.color.text_highlight)
                setTextIsSelectable(true)
                setPadding((11 * dp).toInt(), (8 * dp).toInt(), (11 * dp).toInt(), (10 * dp).toInt())
            }
            selectionController.attach(
                tv = tvSource,
                meta = SelectionHostMeta(
                    hostId = "code:${item.id}:$segIdx",
                    kind = SelectionHostKind.CODE,
                    item = item,
                    codeLang = seg.lang
                ),
                onActionModeDestroyed = onActionModeDestroyed
            )
            val srcScroll = CodeBlockHorizontalScrollView(ctx).apply {
                isFillViewport = true
                isHorizontalScrollBarEnabled = true
                overScrollMode = View.OVER_SCROLL_IF_CONTENT_SCROLLS
                addView(
                    tvSource,
                    FrameLayout.LayoutParams(
                        ViewGroup.LayoutParams.WRAP_CONTENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    )
                )
            }
            sourceWrapper.addView(
                srcScroll,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            )

            card.addView(diagramWrapper, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            card.addView(sourceWrapper, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

            fun syncModeUi() {
                diagramWrapper.visibility = if (cardState.showSource) View.GONE else View.VISIBLE
                sourceWrapper.visibility = if (cardState.showSource) View.VISIBLE else View.GONE
                btnToggle.text = if (cardState.showSource) "图表" else "源码"
                btnToggle.setTextColor(
                    ContextCompat.getColor(
                        ctx,
                        if (cardState.showSource) R.color.accent_blue_text else R.color.text_secondary
                    )
                )
                if (needsCollapse) {
                    val canHeaderToggle = !cardState.showSource
                    if (canHeaderToggle) {
                        headerBar.background = FedUiHelper.buildPillRippleDrawable(
                            context = ctx,
                            fillColor = ContextCompat.getColor(ctx, R.color.bg_code_header),
                            strokeColor = Color.TRANSPARENT,
                            rippleColor = ContextCompat.getColor(ctx, R.color.fed_ripple_blue),
                            cornerRadiusDp = 0f,
                            strokeWidthDp = 0f
                        )
                        headerBar.setPadding((10 * dp).toInt(), 0, (4 * dp).toInt(), 0)
                        headerBar.isClickable = true
                        headerBar.isFocusable = true
                        headerBar.setOnClickListener { toggleSeqExpanded() }
                    } else {
                        headerBar.setBackgroundColor(ContextCompat.getColor(ctx, R.color.bg_code_header))
                        headerBar.setPadding((10 * dp).toInt(), 0, (4 * dp).toInt(), 0)
                        headerBar.setOnClickListener(null)
                        headerBar.isClickable = false
                        headerBar.isFocusable = false
                    }
                    syncCollapseUi()
                }
            }
            syncModeUi()

            btnToggle.setOnClickListener {
                cardState.showSource = !cardState.showSource
                syncModeUi()
                if (!cardState.showSource) {
                    hScroll.post { updateScrollShadows() }
                }
            }
            btnCopy.setOnClickListener {
                onCopyText(seg.code)
            }
            btnFullscreen.setOnClickListener {
                var c: Context? = ctx
                while (c is android.content.ContextWrapper && c !is android.app.Activity) {
                    c = c.baseContext
                }
                val act = c as? android.app.Activity
                if (act == null || act.isFinishing || act.isDestroyed) return@setOnClickListener
                SequenceDiagramFullscreenDialog(
                    context = act,
                    source = normalizedSource,
                    initialDiagram = diagram,
                    initialDark = ThemeHelper.isNightMode(ctx)
                ).show()
            }

            return card
        }
    }

    class ToolVH(private val b: ItemChatToolBinding) : RecyclerView.ViewHolder(b.root) {
        private companion object {
            val TOOL_CMD_LINE_RE = Regex("(?im)^[ \\t]*(?:CommandLine|command|cmd)[ \\t]*[:=][ \\t]*(.+)$")
            val WHITESPACE_RE = Regex("\\s+")
        }

        private fun extractToolDetail(t: AgyChatTool?, maxLen: Int = 56): String {
            if (t == null) return ""
            val fromArgs = TOOL_CMD_LINE_RE.find(t.argsPreview)?.groupValues?.getOrNull(1)
                ?.replace(WHITESPACE_RE, " ")?.trim().orEmpty()
            val raw = fromArgs.ifBlank { t.summary.replace(WHITESPACE_RE, " ").trim() }
            return if (raw.length > maxLen) raw.take(maxLen - 1) + "…" else raw
        }

        fun bindGroup(
            groupKey: String,
            groupItems: List<AgyChatItem>,
            expandedSet: MutableSet<String>,
            onCopyText: (String) -> Unit,
            onFreeSelectText: (String, String) -> Unit
        ) {
            val totalTools = groupItems.sumOf { it.tools.size.coerceAtLeast(1) }
            val allTools = groupItems.flatMap { it.tools }
            val runningTool = allTools.lastOrNull { it.status == "running" }
            val errorTools = allTools.filter { it.status == "error" }
            val errorTool = errorTools.lastOrNull()
            val errorCount = errorTools.size + groupItems.count { it.tools.isEmpty() && it.status == "error" }
            val status = when {
                runningTool != null || groupItems.any { it.tools.isEmpty() && it.status == "running" } -> "running"
                errorCount > 0 && errorCount < totalTools -> "warn"
                errorCount > 0 -> "error"
                else -> "done"
            }
            val icon = when (status) {
                "running" -> "●"
                "warn" -> "⚠\uFE0E"
                "error" -> "✗"
                else -> "✓"
            }
            val catSummary = Wave3AndroidLogic.summarizeToolGroup(
                tools = allTools,
                fallbackCount = totalTools,
                fallbackFailed = if (allTools.isEmpty()) errorCount else 0
            )
            val headerText = when (status) {
                "running" -> {
                    val activeName = runningTool?.name.orEmpty()
                    val detail = extractToolDetail(runningTool, 36)
                    when {
                        activeName.isNotBlank() && detail.isNotBlank() ->
                            "$icon ${catSummary.categoryText} · $activeName · $detail"
                        activeName.isNotBlank() ->
                            "$icon ${catSummary.categoryText} · $activeName"
                        else -> "$icon ${catSummary.categoryText}"
                    }
                }
                "warn", "error" -> {
                    val errName = errorTool?.name.orEmpty()
                    val detail = extractToolDetail(errorTool, 42)
                    when {
                        errName.isNotBlank() && detail.isNotBlank() ->
                            "$icon ${catSummary.categoryText} · $errName · $detail"
                        errName.isNotBlank() ->
                            "$icon ${catSummary.categoryText} · $errName"
                        else -> "$icon ${catSummary.categoryText}"
                    }
                }
                else -> "$icon ${catSummary.categoryText}"
            }
            b.tvToolHeader.text = headerText
            val ctx = b.root.context
            val isNightTool = ThemeHelper.isNightMode(ctx)
            val dpTool = ctx.resources.displayMetrics.density
            b.tvToolHeader.setTextColor(ContextCompat.getColor(ctx, R.color.text_primary))
            val (badgeLabel, badgeFgHex, badgeBgHex) = when (status) {
                "running" -> Triple("执行中", if (isNightTool) "#FBBF24" else "#92400E", if (isNightTool) "#24F59E0B" else "#FFFBEB")
                "warn", "error" -> Triple("${errorCount} 项失败", if (isNightTool) "#FCA5A5" else "#B91C1C", if (isNightTool) "#29EF4444" else "#FEF2F2")
                else -> Triple("全部成功", if (isNightTool) "#4ADE80" else "#166534", if (isNightTool) "#2422C55E" else "#F0FDF4")
            }
            b.tvToolStatusBadge.visibility = View.VISIBLE
            b.tvToolStatusBadge.text = badgeLabel
            b.tvToolStatusBadge.setTextColor(Color.parseColor(badgeFgHex))
            b.tvToolStatusBadge.background = android.graphics.drawable.GradientDrawable().apply {
                cornerRadius = 999f * dpTool
                setColor(Color.parseColor(badgeBgHex))
            }

            val open = expandedSet.contains(groupKey)
            b.tvToolExpandHint.text = if (open) "收起 ▴" else "展开 ▾"
            b.tvToolDetails.visibility = View.GONE
            b.llToolGroupChildren.visibility = if (open) View.VISIBLE else View.GONE
            b.llToolFooter.visibility = if (open) View.VISIBLE else View.GONE

            b.llToolGroupChildren.removeAllViews()
            if (open) {
                val ctx = b.root.context
                val inf = LayoutInflater.from(ctx)
                val dp = ctx.resources.displayMetrics.density
                // W3-D: Surface failed tool items first on expand so errors are immediately visible.
                val orderedChildren = if (errorCount > 0) {
                    val failedItems = groupItems.filter { it.status == "error" || it.tools.any { t -> t.status == "error" } }
                    val restItems = groupItems.filterNot { it.status == "error" || it.tools.any { t -> t.status == "error" } }
                    failedItems + restItems
                } else {
                    groupItems
                }
                for (subItem in orderedChildren) {
                    val subBinding = ItemChatToolBinding.inflate(inf, b.llToolGroupChildren, false)
                    subBinding.root.setPadding(0, (3 * dp).toInt(), 0, (3 * dp).toInt())
                    ToolVH(subBinding).bind(subItem, expandedSet, onCopyText, onFreeSelectText)
                    b.llToolGroupChildren.addView(subBinding.root)
                }
                b.btnToolCopyAll.visibility = View.GONE
                b.btnToolSelectText.visibility = View.GONE
                b.btnToolCollapseBottom.text = "收起全部 ▴"
            }

            val toggleGroup = View.OnClickListener {
                if (expandedSet.contains(groupKey)) expandedSet.remove(groupKey) else expandedSet.add(groupKey)
                bindGroup(groupKey, groupItems, expandedSet, onCopyText, onFreeSelectText)
            }
            b.llToolHeader.setOnClickListener(toggleGroup)
            b.llToolFooter.setOnClickListener(toggleGroup)
            b.btnToolCollapseBottom.setOnClickListener(toggleGroup)
        }

        fun bind(
            item: AgyChatItem,
            expandedSet: MutableSet<String>,
            onCopyText: (String) -> Unit,
            onFreeSelectText: (String, String) -> Unit
        ) {
            b.llToolGroupChildren.visibility = View.GONE
            b.llToolGroupChildren.removeAllViews()
            b.tvToolStatusBadge.visibility = View.GONE
            b.btnToolCopyAll.visibility = View.VISIBLE
            b.btnToolSelectText.visibility = View.VISIBLE
            b.btnToolCollapseBottom.text = "收起 ▴"

            val runningTool = item.tools.lastOrNull { it.status == "running" }
            val errorTools = item.tools.filter { it.status == "error" }
            val errorTool = errorTools.lastOrNull()
            val totalCount = item.tools.size.coerceAtLeast(1)
            val errCount = if (item.tools.isEmpty()) {
                if (item.status == "error") 1 else 0
            } else {
                errorTools.size
            }
            val effStatus = when {
                runningTool != null || (item.tools.isEmpty() && item.status == "running") -> "running"
                errCount > 0 && errCount < totalCount -> "warn"
                errCount > 0 -> "error"
                else -> "done"
            }
            val icon = when (effStatus) {
                "running" -> "●"
                "warn" -> "⚠\uFE0E"
                "error" -> "✗"
                else -> "✓"
            }
            val summary = if (item.tools.isEmpty()) {
                val raw = item.content.replace(WHITESPACE_RE, " ").trim()
                val detail = if (raw.length > 56) raw.take(55) + "…" else raw
                if (detail.isNotBlank()) "$icon tool · $detail" else "$icon tool"
            } else if (item.tools.size == 1) {
                val t = item.tools[0]
                val detail = extractToolDetail(t, 56)
                val exitTag = if (t.status == "error" && t.exitCode != null) " (exit=${t.exitCode})" else ""
                if (detail.isNotBlank()) "$icon ${t.name} · $detail$exitTag" else "$icon ${t.name}$exitTag"
            } else if (effStatus == "running") {
                val activeName = runningTool?.name.orEmpty()
                val detail = extractToolDetail(runningTool, 42)
                when {
                    activeName.isNotBlank() && detail.isNotBlank() ->
                        "$icon 调用了 ${item.tools.size} 个工具 · 正在执行: $activeName · $detail"
                    activeName.isNotBlank() ->
                        "$icon 调用了 ${item.tools.size} 个工具 · 正在执行: $activeName"
                    else -> "$icon 调用了 ${item.tools.size} 个工具 · 执行中"
                }
            } else if (effStatus == "warn" || effStatus == "error") {
                val errName = errorTool?.name.orEmpty()
                val detail = extractToolDetail(errorTool, 48)
                val prefix = if (effStatus == "warn") "${errCount} 项出错" else "全部出错 ($errCount)"
                when {
                    errName.isNotBlank() && detail.isNotBlank() ->
                        "$icon 调用了 ${item.tools.size} 个工具 · $prefix: $errName · $detail"
                    errName.isNotBlank() ->
                        "$icon 调用了 ${item.tools.size} 个工具 · $prefix: $errName"
                    else -> "$icon 调用了 ${item.tools.size} 个工具 · $prefix"
                }
            } else {
                val names = item.tools.joinToString(", ") { it.name }
                "$icon 调用了 ${item.tools.size} 个工具 · $names"
            }
            b.tvToolHeader.text = summary
            val headerColor = when (effStatus) {
                "running", "warn" -> R.color.status_amber_text
                "error" -> R.color.status_red_text
                else -> R.color.text_secondary
            }
            b.tvToolHeader.setTextColor(ContextCompat.getColor(b.root.context, headerColor))

            val open = expandedSet.contains(item.id)
            b.tvToolExpandHint.text = if (open) "收起 ▴" else "展开 ▾"
            b.tvToolDetails.visibility = if (open) View.VISIBLE else View.GONE
            b.llToolFooter.visibility = if (open) View.VISIBLE else View.GONE

            var detailText = ""
            if (open) {
                val sb = StringBuilder()
                if (item.thinking.isNotBlank()) {
                    sb.append("[思考] ").append(item.thinking).append("\n\n")
                }
                Wave3AndroidLogic.orderToolsFailedFirst(item.tools).forEachIndexed { idx, t ->
                    if (idx > 0) sb.append("\n────────────────\n")
                    sb.append("• ").append(t.name)
                    if (t.exitCode != null) sb.append(" (exit=").append(t.exitCode).append(")")
                    sb.append("\n")
                    if (t.argsPreview.isNotBlank()) {
                        sb.append(t.argsPreview).append("\n")
                    }
                    if (t.outputPreview.isNotBlank()) {
                        sb.append("\n[输出]\n").append(t.outputPreview).append("\n")
                    }
                }
                detailText = sb.toString().trim()
                b.tvToolDetails.text = detailText
                SelectableLinkMovementMethod.ensureSelectable(b.tvToolDetails)
                b.btnToolCopyAll.setOnClickListener { onCopyText(detailText) }
                b.btnToolSelectText.setOnClickListener { onFreeSelectText(summary, detailText) }
            }

            val toggleClick = View.OnClickListener {
                if (expandedSet.contains(item.id)) expandedSet.remove(item.id) else expandedSet.add(item.id)
                bind(item, expandedSet, onCopyText, onFreeSelectText)
            }
            b.llToolHeader.setOnClickListener(toggleClick)
            b.llToolFooter.setOnClickListener(toggleClick)
            b.btnToolCollapseBottom.setOnClickListener(toggleClick)
        }
    }

    private class RoundedProgressCardDrawable(
        baseColor: Int,
        fillColor: Int,
        strokeColor: Int,
        private val cornerRadiusPx: Float,
        private val strokeWidthPx: Float,
        initialProgress: Float
    ) : Drawable() {
        private val basePaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            style = Paint.Style.FILL
            color = baseColor
        }
        private val fillPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            style = Paint.Style.FILL
            color = fillColor
        }
        private val strokePaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
            style = Paint.Style.STROKE
            color = strokeColor
            strokeWidth = strokeWidthPx
        }
        private val rectF = RectF()
        private val clipPath = Path()
        private var progressFraction: Float = sanitizeProgress(initialProgress)

        private fun sanitizeProgress(value: Float): Float =
            if (value.isNaN()) 0f else value.coerceIn(0f, 1f)

        fun setProgressFraction(fraction: Float) {
            val clamped = sanitizeProgress(fraction)
            if (clamped != progressFraction) {
                progressFraction = clamped
                invalidateSelf()
            }
        }

        override fun onBoundsChange(bounds: Rect) {
            super.onBoundsChange(bounds)
            val halfStroke = strokeWidthPx / 2f
            rectF.set(
                bounds.left + halfStroke,
                bounds.top + halfStroke,
                bounds.right - halfStroke,
                bounds.bottom - halfStroke
            )
            clipPath.reset()
            if (rectF.width() > 0f && rectF.height() > 0f) {
                clipPath.addRoundRect(rectF, cornerRadiusPx, cornerRadiusPx, Path.Direction.CW)
            }
        }

        override fun draw(canvas: Canvas) {
            if (bounds.isEmpty || rectF.width() <= 0f || rectF.height() <= 0f) return
            canvas.drawPath(clipPath, basePaint)
            if (progressFraction > 0f) {
                val fillRight = rectF.left + rectF.width() * progressFraction
                val saveCount = canvas.save()
                try {
                    canvas.clipPath(clipPath)
                    canvas.drawRect(rectF.left, rectF.top, fillRight, rectF.bottom, fillPaint)
                } finally {
                    canvas.restoreToCount(saveCount)
                }
            }
            if (strokeWidthPx > 0f) {
                canvas.drawPath(clipPath, strokePaint)
            }
        }

        override fun setAlpha(alpha: Int) {
            basePaint.alpha = alpha
            fillPaint.alpha = alpha
            strokePaint.alpha = alpha
            invalidateSelf()
        }

        override fun setColorFilter(colorFilter: ColorFilter?) {
            basePaint.colorFilter = colorFilter
            fillPaint.colorFilter = colorFilter
            strokePaint.colorFilter = colorFilter
            invalidateSelf()
        }

        @Deprecated("Deprecated in Java")
        override fun getOpacity(): Int = PixelFormat.TRANSLUCENT
    }
}

private class CodeBlockHorizontalScrollView(context: Context) : HorizontalScrollView(context) {
    private val touchSlop = ViewConfiguration.get(context).scaledTouchSlop
    private var downX = 0f
    private var downY = 0f
    private var lastX = 0f
    private var decidedAxis = 0 // 0 = undecided, 1 = horizontal, 2 = vertical

    override fun onInterceptTouchEvent(ev: MotionEvent): Boolean {
        when (ev.actionMasked) {
            MotionEvent.ACTION_DOWN -> {
                downX = ev.x
                downY = ev.y
                lastX = ev.x
                decidedAxis = 0
                parent?.requestDisallowInterceptTouchEvent(false)
            }
            MotionEvent.ACTION_MOVE -> {
                val dx = ev.x - downX
                val dy = ev.y - downY
                if (decidedAxis == 0 && (kotlin.math.abs(dx) > touchSlop || kotlin.math.abs(dy) > touchSlop)) {
                    val dir = if (dx < 0f) 1 else -1
                    if (kotlin.math.abs(dx) > kotlin.math.abs(dy) && canScrollHorizontally(dir)) {
                        decidedAxis = 1
                        parent?.requestDisallowInterceptTouchEvent(true)
                    } else {
                        decidedAxis = 2
                        parent?.requestDisallowInterceptTouchEvent(false)
                    }
                }
                lastX = ev.x
                if (decidedAxis == 2) return false
            }
            MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                decidedAxis = 0
                parent?.requestDisallowInterceptTouchEvent(false)
            }
        }
        return super.onInterceptTouchEvent(ev)
    }

    override fun onTouchEvent(ev: MotionEvent): Boolean {
        when (ev.actionMasked) {
            MotionEvent.ACTION_DOWN -> {
                downX = ev.x
                downY = ev.y
                lastX = ev.x
                decidedAxis = 0
            }
            MotionEvent.ACTION_MOVE -> {
                if (decidedAxis == 0) {
                    val dx = ev.x - downX
                    val dy = ev.y - downY
                    if (kotlin.math.abs(dx) > touchSlop || kotlin.math.abs(dy) > touchSlop) {
                        val dir = if (dx < 0f) 1 else -1
                        if (kotlin.math.abs(dx) > kotlin.math.abs(dy) && canScrollHorizontally(dir)) {
                            decidedAxis = 1
                            parent?.requestDisallowInterceptTouchEvent(true)
                        } else {
                            decidedAxis = 2
                            parent?.requestDisallowInterceptTouchEvent(false)
                        }
                    }
                }
                val stepDx = ev.x - lastX
                lastX = ev.x
                if (decidedAxis == 1) {
                    val stepDir = if (stepDx < 0f) 1 else if (stepDx > 0f) -1 else 0
                    if (stepDir != 0 && !canScrollHorizontally(stepDir)) {
                        parent?.requestDisallowInterceptTouchEvent(false)
                    } else {
                        parent?.requestDisallowInterceptTouchEvent(true)
                    }
                } else if (decidedAxis == 2) {
                    parent?.requestDisallowInterceptTouchEvent(false)
                    return false
                }
            }
            MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                decidedAxis = 0
                parent?.requestDisallowInterceptTouchEvent(false)
            }
        }
        return super.onTouchEvent(ev)
    }
}

enum class SelectionHostKind {
    PROSE,
    THINKING,
    CODE
}

data class SelectionHostMeta(
    val hostId: String,
    val kind: SelectionHostKind,
    val item: AgyChatItem,
    val codeLang: String = ""
)

data class ResolvedTextSelection(
    val meta: SelectionHostMeta,
    val markdown: String,
    val plainText: String
)

/**
 * Zero-conflict selection controller coordinating:
 * 1. Primary bottom contextual bar (`barSelectionActions` in outer `rootChat`, visible even offline)
 *    with strict non-focusable buttons + 600ms selection snapshot fallback against OEM touch blur.
 * 2. Conservative standard [ActionMode.Callback] menu injection (`Menu.CATEGORY_SECONDARY + 10/11`),
 *    idempotent in both `onCreateActionMode` and `onPrepareActionMode`, never calling `menu.clear()`,
 *    with cross-bubble `activeHost?.mode !== mode` race guard in `onDestroyActionMode`.
 */
class SelectionActionController(
    private val barContainer: View,
    private val tvCount: TextView,
    private val viewDivider: View,
    private val btnQuote: TextView,
    private val btnShareCard: TextView,
    private val btnClose: TextView,
    private val canQuoteProvider: () -> Boolean,
    private val onQuoteSelection: (ResolvedTextSelection) -> Unit,
    private val onShareSelection: (ResolvedTextSelection) -> Unit,
    private val onSelectionEmptyHint: (String) -> Unit
) {
    companion object {
        private const val SNAPSHOT_TTL_MS = 600L
    }

    private data class ActiveHost(
        val viewRef: WeakReference<SelectionAwareTextView>,
        val meta: SelectionHostMeta,
        val mode: ActionMode,
        val onActionModeDestroyed: (() -> Unit)?
    )

    private data class SelectionSnapshot(
        val viewRef: WeakReference<SelectionAwareTextView>,
        val meta: SelectionHostMeta,
        val start: Int,
        val end: Int,
        val plainFallback: String,
        val timestampMs: Long
    )

    private var activeHost: ActiveHost? = null
    private var lastValidSelection: SelectionSnapshot? = null
    private var pendingHideCheck: Runnable? = null
    private var pendingDestroyedCallback: (() -> Unit)? = null

    private fun isAnyBarButtonPressed(): Boolean =
        btnQuote.isPressed || btnShareCard.isPressed || btnClose.isPressed

    private fun cancelPendingHide() {
        pendingHideCheck?.let { barContainer.removeCallbacks(it) }
        pendingHideCheck = null
    }

    init {
        btnQuote.setOnClickListener {
            val resolved = resolveCurrentSelection()
            finishActiveSelection()
            if (resolved != null) {
                onQuoteSelection(resolved)
            } else {
                onSelectionEmptyHint("请先划选要引用的内容")
            }
        }
        btnShareCard.setOnClickListener {
            val resolved = resolveCurrentSelection()
            finishActiveSelection()
            if (resolved != null) {
                onShareSelection(resolved)
            } else {
                onSelectionEmptyHint("请先划选要分享的内容")
            }
        }
        btnClose.setOnClickListener {
            finishActiveSelection()
        }
    }

    fun attach(
        tv: SelectionAwareTextView,
        meta: SelectionHostMeta,
        onActionModeDestroyed: (() -> Unit)? = null
    ) {
        tv.onSelectionChangedListener = { view, selStart, selEnd ->
            handleSelectionChanged(view, meta, selStart, selEnd)
        }
        tv.customSelectionActionModeCallback = object : ActionMode.Callback {
            override fun onCreateActionMode(mode: ActionMode, menu: Menu): Boolean {
                cancelPendingHide()
                pendingDestroyedCallback = null
                activeHost = ActiveHost(WeakReference(tv), meta, mode, onActionModeDestroyed)
                val s = minOf(tv.selectionStart, tv.selectionEnd)
                val e = maxOf(tv.selectionStart, tv.selectionEnd)
                if (s >= 0 && e > s) {
                    recordSnapshot(tv, meta, s, e)
                }
                showBarFor(tv, meta)
                injectSecondaryMenuItems(menu)
                return true
            }

            override fun onPrepareActionMode(mode: ActionMode, menu: Menu): Boolean {
                injectSecondaryMenuItems(menu)
                if (activeHost?.mode === mode) {
                    showBarFor(tv, meta)
                }
                return true
            }

            override fun onActionItemClicked(mode: ActionMode, item: MenuItem): Boolean {
                return when (item.itemId) {
                    R.id.menu_selection_share_card -> {
                        val resolved = resolveCurrentSelection()
                        mode.finish()
                        if (resolved != null) {
                            onShareSelection(resolved)
                        } else {
                            onSelectionEmptyHint("请先划选要分享的内容")
                        }
                        true
                    }
                    R.id.menu_selection_quote_reply -> {
                        val resolved = resolveCurrentSelection()
                        mode.finish()
                        if (resolved != null) {
                            onQuoteSelection(resolved)
                        } else {
                            onSelectionEmptyHint("请先划选要引用的内容")
                        }
                        true
                    }
                    else -> false
                }
            }

            override fun onDestroyActionMode(mode: ActionMode) {
                // Guard against cross-bubble race where old bubble A's delayed destroy clears bubble B's bar.
                if (activeHost?.mode !== mode) return
                val destroyed = activeHost
                activeHost = null
                val onDestroyed = destroyed?.onActionModeDestroyed
                cancelPendingHide()

                if (isAnyBarButtonPressed()) {
                    // Hold bar visible and defer streaming rebind until the in-flight bar button press completes
                    // so OEM ACTION_DOWN blur never drops the click or clears lastValidSelection mid-tap.
                    pendingDestroyedCallback = onDestroyed
                    var checks = 0
                    val waitRelease = object : Runnable {
                        override fun run() {
                            if (activeHost != null) {
                                pendingHideCheck = null
                                pendingDestroyedCallback = null
                                return
                            }
                            if (isAnyBarButtonPressed() && checks < 20) {
                                checks++
                                barContainer.postDelayed(this, 40L)
                                return
                            }
                            pendingHideCheck = null
                            val cb = pendingDestroyedCallback
                            pendingDestroyedCallback = null
                            barContainer.visibility = View.GONE
                            cb?.invoke()
                        }
                    }
                    pendingHideCheck = waitRelease
                    barContainer.postDelayed(waitRelease, 50L)
                } else {
                    barContainer.visibility = View.GONE
                    // Post so AOSP Editor finishes clearing TextView selection before flushing deferred streaming bind.
                    barContainer.post {
                        if (activeHost == null) {
                            onDestroyed?.invoke()
                        }
                    }
                }
            }
        }
    }

    fun detach(tv: SelectionAwareTextView) {
        tv.onSelectionChangedListener = null
        tv.customSelectionActionModeCallback = null
        val cur = activeHost
        if (cur != null && cur.viewRef.get() === tv) {
            cancelPendingHide()
            pendingDestroyedCallback = null
            activeHost = null
            runCatching { cur.mode.finish() }
            barContainer.visibility = View.GONE
        }
        if (!isAnyBarButtonPressed() && lastValidSelection?.viewRef?.get() === tv) {
            lastValidSelection = null
        }
    }

    fun refreshCanQuote() {
        if (barContainer.visibility == View.VISIBLE) {
            val allowQuote = canQuoteProvider()
            btnQuote.visibility = if (allowQuote) View.VISIBLE else View.GONE
            viewDivider.visibility = if (allowQuote) View.VISIBLE else View.GONE
        }
    }

    fun clearAll() {
        cancelPendingHide()
        pendingDestroyedCallback = null
        val cur = activeHost
        activeHost = null
        lastValidSelection = null
        if (cur != null) {
            runCatching { cur.mode.finish() }
        }
        barContainer.visibility = View.GONE
    }

    private fun finishActiveSelection() {
        cancelPendingHide()
        val deferredCb = pendingDestroyedCallback
        pendingDestroyedCallback = null
        val cur = activeHost
        activeHost = null
        if (cur != null) {
            runCatching { cur.mode.finish() }
            cur.viewRef.get()?.let { tv ->
                runCatching {
                    val sp = tv.text as? android.text.Spannable
                    if (sp != null) {
                        android.text.Selection.removeSelection(sp)
                    }
                }
            }
        }
        barContainer.visibility = View.GONE
        val postCb = cur?.onActionModeDestroyed ?: deferredCb
        if (postCb != null) {
            barContainer.post {
                if (activeHost == null) {
                    postCb.invoke()
                }
            }
        }
    }

    private fun injectSecondaryMenuItems(menu: Menu) {
        // NEVER call menu.clear(): preserve 100% of system Copy / Select All / Share items.
        if (menu.findItem(R.id.menu_selection_share_card) == null) {
            menu.add(
                Menu.NONE,
                R.id.menu_selection_share_card,
                Menu.CATEGORY_SECONDARY + 10,
                "分享卡片"
            ).setShowAsAction(MenuItem.SHOW_AS_ACTION_IF_ROOM)
        }
        val allowQuote = canQuoteProvider()
        val existingQuote = menu.findItem(R.id.menu_selection_quote_reply)
        if (allowQuote) {
            if (existingQuote == null) {
                menu.add(
                    Menu.NONE,
                    R.id.menu_selection_quote_reply,
                    Menu.CATEGORY_SECONDARY + 11,
                    "引用回复"
                ).setShowAsAction(MenuItem.SHOW_AS_ACTION_IF_ROOM)
            }
        } else if (existingQuote != null) {
            menu.removeItem(R.id.menu_selection_quote_reply)
        }
    }

    private fun handleSelectionChanged(
        tv: SelectionAwareTextView,
        meta: SelectionHostMeta,
        selStart: Int,
        selEnd: Int
    ) {
        val s = minOf(selStart, selEnd)
        val e = maxOf(selStart, selEnd)
        val content = tv.text ?: return
        if (s >= 0 && e > s && e <= content.length) {
            recordSnapshot(tv, meta, s, e)
            if (activeHost?.viewRef?.get() === tv) {
                updateCountLabel(content, s, e, meta)
                val allowQuote = canQuoteProvider()
                btnQuote.visibility = if (allowQuote) View.VISIBLE else View.GONE
                viewDivider.visibility = if (allowQuote) View.VISIBLE else View.GONE
                if (barContainer.visibility != View.VISIBLE) {
                    barContainer.visibility = View.VISIBLE
                }
            }
        }
    }

    private fun recordSnapshot(
        tv: SelectionAwareTextView,
        meta: SelectionHostMeta,
        start: Int,
        end: Int
    ) {
        val content = tv.text ?: return
        if (start < 0 || end <= start || end > content.length) return
        lastValidSelection = SelectionSnapshot(
            viewRef = WeakReference(tv),
            meta = meta,
            start = start,
            end = end,
            plainFallback = content.subSequence(start, end).toString(),
            timestampMs = SystemClock.elapsedRealtime()
        )
    }

    private fun showBarFor(tv: SelectionAwareTextView, meta: SelectionHostMeta) {
        val allowQuote = canQuoteProvider()
        btnQuote.visibility = if (allowQuote) View.VISIBLE else View.GONE
        viewDivider.visibility = if (allowQuote) View.VISIBLE else View.GONE

        val content = tv.text ?: ""
        val s = minOf(tv.selectionStart, tv.selectionEnd)
        val e = maxOf(tv.selectionStart, tv.selectionEnd)
        if (s >= 0 && e > s && e <= content.length) {
            updateCountLabel(content, s, e, meta)
        } else {
            val snap = lastValidSelection
            if (snap != null && snap.meta.hostId == meta.hostId &&
                SystemClock.elapsedRealtime() - snap.timestampMs <= SNAPSHOT_TTL_MS
            ) {
                updateCountLabel(snap.plainFallback, 0, snap.plainFallback.length, meta)
            } else {
                tvCount.text = if (meta.kind == SelectionHostKind.CODE) "已选代码" else "已选文本"
            }
        }
        barContainer.visibility = View.VISIBLE
    }

    private fun updateCountLabel(text: CharSequence, start: Int, end: Int, meta: SelectionHostMeta) {
        if (start < 0 || end <= start || end > text.length) return
        val selected = text.subSequence(start, end).toString()
        tvCount.text = if (meta.kind == SelectionHostKind.CODE) {
            val lines = selected.count { it == '\n' } + 1
            "已选代码 · $lines 行"
        } else {
            val chars = selected.trim().length.coerceAtLeast(selected.length.coerceAtMost(1))
            "已选 $chars 字"
        }
    }

    private fun resolveCurrentSelection(): ResolvedTextSelection? {
        val cur = activeHost
        val tv = cur?.viewRef?.get()
        if (cur != null && tv != null) {
            val text = tv.text
            if (text != null) {
                val s = minOf(tv.selectionStart, tv.selectionEnd)
                val e = maxOf(tv.selectionStart, tv.selectionEnd)
                if (s >= 0 && e > s && e <= text.length) {
                    val md = extractMarkdown(text, s, e, cur.meta)
                    val plain = text.subSequence(s, e).toString().trim()
                    if (md.isNotBlank()) {
                        return ResolvedTextSelection(cur.meta, md, plain)
                    }
                }
            }
        }

        // 600ms snapshot fallback for OEM ROMs that clear selection right before button click fires
        val snap = lastValidSelection ?: return null
        val age = SystemClock.elapsedRealtime() - snap.timestampMs
        if (age <= SNAPSHOT_TTL_MS) {
            val snapTv = snap.viewRef.get()
            val text = snapTv?.text
            val md = if (text != null && snap.start >= 0 && snap.end > snap.start && snap.end <= text.length) {
                extractMarkdown(text, snap.start, snap.end, snap.meta)
            } else {
                formatPlainFallback(snap.plainFallback, snap.meta)
            }
            if (md.isNotBlank()) {
                return ResolvedTextSelection(snap.meta, md, snap.plainFallback.trim())
            }
        }
        return null
    }

    private fun extractMarkdown(
        text: CharSequence,
        start: Int,
        end: Int,
        meta: SelectionHostMeta
    ): String {
        return when (meta.kind) {
            SelectionHostKind.CODE -> {
                val raw = text.subSequence(start, end).toString()
                if (raw.isBlank()) return ""
                val fenceLen = maxOf(3, SpannedToMarkdown.longestBacktickRun(raw) + 1)
                val fence = "`".repeat(fenceLen)
                val lang = meta.codeLang.trim()
                "$fence$lang\n$raw\n$fence"
            }
            SelectionHostKind.PROSE,
            SelectionHostKind.THINKING -> {
                SpannedToMarkdown.convert(text, start, end).trim()
                    .ifEmpty { text.subSequence(start, end).toString().trim() }
            }
        }
    }

    private fun formatPlainFallback(raw: String, meta: SelectionHostMeta): String {
        if (raw.isBlank()) return ""
        return if (meta.kind == SelectionHostKind.CODE) {
            val fenceLen = maxOf(3, SpannedToMarkdown.longestBacktickRun(raw) + 1)
            val fence = "`".repeat(fenceLen)
            val lang = meta.codeLang.trim()
            "$fence$lang\n$raw\n$fence"
        } else {
            raw.trim()
        }
    }
}
