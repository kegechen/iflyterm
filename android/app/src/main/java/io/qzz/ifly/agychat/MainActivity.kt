package io.qzz.ifly.agychat

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.text.Editable
import android.text.Spannable
import android.text.SpannableStringBuilder
import android.text.TextWatcher
import android.text.style.ForegroundColorSpan
import android.view.Gravity
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.view.inputmethod.InputMethodManager
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.PopupWindow
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.recyclerview.widget.DiffUtil
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.RecyclerView
import com.google.android.material.snackbar.Snackbar
import com.journeyapps.barcodescanner.ScanContract
import com.journeyapps.barcodescanner.ScanOptions
import io.qzz.ifly.agychat.data.AgyConversationSummary
import io.qzz.ifly.agychat.data.AgySearchHit
import io.qzz.ifly.agychat.data.AgyTabSummary
import io.qzz.ifly.agychat.data.AppUpdateManager
import io.qzz.ifly.agychat.data.ChatSessionStore
import io.qzz.ifly.agychat.data.SessionRolePreset
import io.qzz.ifly.agychat.data.ColdStartSkeletonStore
import io.qzz.ifly.agychat.data.ConversationsPayload
import io.qzz.ifly.agychat.data.DiagLogStore
import io.qzz.ifly.agychat.data.AgyJsonParser
import io.qzz.ifly.agychat.data.DiagSyncAgent
import io.qzz.ifly.agychat.data.DuplicateHostMatch
import io.qzz.ifly.agychat.data.HostProfile
import io.qzz.ifly.agychat.data.HostStore
import io.qzz.ifly.agychat.data.RelayAccountStore
import io.qzz.ifly.agychat.data.ServerHealthInfo
import io.qzz.ifly.agychat.data.ServerUpgradeManager
import io.qzz.ifly.agychat.data.SessionNotifier
import io.qzz.ifly.agychat.data.SessionRoleSummary
import io.qzz.ifly.agychat.data.SessionStateHelper
import io.qzz.ifly.agychat.data.SkeletonBlueprint
import io.qzz.ifly.agychat.data.SkeletonRowSpec
import io.qzz.ifly.agychat.databinding.ActivityMainBinding
import io.qzz.ifly.agychat.databinding.ItemConversationBinding
import io.qzz.ifly.agychat.tsnet.TsnetBridge
import io.qzz.ifly.agychat.tsnet.TsnetStatus
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.Locale
import kotlin.math.roundToInt

class MainActivity : AppCompatActivity() {
    companion object {
        const val EXTRA_ROUTE_HOST_ID = "route_host_id"
        const val EXTRA_ROUTE_CONV_ID = "route_conv_id"
        const val EXTRA_ROUTE_WT_PID = "route_wt_pid"
        const val EXTRA_ROUTE_TITLE = "route_title"
        const val EXTRA_ROUTE_CWD = "route_cwd"
        const val EXTRA_ROUTE_FOCUS_REVIEW = "route_focus_review"
        const val EXTRA_ROUTE_SESSION_PANEL = "route_session_panel"
        const val EXTRA_ROUTE_MAIN_PANEL = "route_main_panel"
        private const val INITIAL_HISTORY_LIMIT = 8
        private const val HISTORY_EXPAND_BATCH = 12
        private const val TUNNEL_ERROR_GRACE_MS = 6_000L
        private const val TUNNEL_STOPPED_GRACE_MS = 4_000L
        private const val CONNECT_TIMEOUT_GRACE_MS = 12_000L
        private const val RUNNING_FETCH_GRACE_MS = 4_000L
        private const val DIRECT_FAST_FAIL_THRESHOLD_MS = 3_000L
    }

    private enum class HomeContentMode {
        LIST,
        SKELETON_LOADING,
        WELCOME_SETUP,
        PAIRING,
        AUTH_REQUIRED,
        HOST_OFFLINE,
        CONNECT_ERROR,
        EMPTY_CONVERSATIONS,
        EMPTY_SEARCH,
        SEARCHING_REMOTE
    }

    private enum class EmptyVisualType {
        ICON,
        SIGNAL,
        PROGRESS
    }

    private lateinit var binding: ActivityMainBinding
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)
    private var pollJob: Job? = null
    private var badgeTickerJob: Job? = null
    private var isActivityResumed: Boolean = false
    private var fetchJob: Job? = null
    private var currentAuthUrl: String = ""
    private var lastLoadedOk = false
    private var hasLiveLoaded = false
    private var lastFetchError: String = ""
    private var lastFetchRttMs: Int = 0
    private var addMenuPopup: PopupWindow? = null
    private var networkStatusSheet: com.google.android.material.bottomsheet.BottomSheetDialog? = null
    private var hostManagerSheet: com.google.android.material.bottomsheet.BottomSheetDialog? = null
    private var hostEditorSheet: com.google.android.material.bottomsheet.BottomSheetDialog? = null
    private var activeRoleSheet: com.google.android.material.bottomsheet.BottomSheetDialog? = null
    private var activeAliasSheet: com.google.android.material.bottomsheet.BottomSheetDialog? = null
    private var isQrScanInFlight: Boolean = false
    private val cachedWebSessionCounts = java.util.concurrent.ConcurrentHashMap<String, Int>()
    private var currentContentMode: HomeContentMode = HomeContentMode.SKELETON_LOADING
    private var skeletonFadeSeq: Long = 0L
    private var isSkeletonFadingOut: Boolean = false
    private var pendingSkeletonFadeRunnable: Runnable? = null
    private var pendingSkeletonCaptureRunnable: Runnable? = null
    private val skeletonBlueprintCache = mutableMapOf<String, SkeletonBlueprint?>()
    private var connectAttemptStartedAtMs: Long = 0L
    private var reconnectingSinceMs: Long = 0L
    private var runningSinceMs: Long = 0L
    private var tunnelErrorSinceMs: Long = 0L
    private var stoppedSinceMs: Long = 0L
    private var stoppedPokeSentForEpoch: Long = -1L
    private var pausedAtElapsedMs: Long = 0L
    private var directFailCount: Int = 0
    private var directRetryJob: Job? = null
    private var lastFetchDurationMs: Long = 0L
    private var autoErrorSheetShownKey: String = ""
    private var pendingAutoErrorDedupKey: String = ""
    private var appVersionLabel: String = ""
    private var appVersionFull: String = ""
    private var latestPayload: ConversationsPayload? = null
    private var selectedRoleFilterKey: String = ""
    private var lastRoleFilterSig: String = ""
    private var activeRoleOverflowSheet: com.google.android.material.bottomsheet.BottomSheetDialog? = null
    private val roleFilterBarVisibilityListener: (Boolean) -> Unit = { enabled ->
        runOnUiThread {
            if (!isFinishing && !isDestroyed) {
                if (!enabled) {
                    activeRoleOverflowSheet?.let { if (it.isShowing) runCatching { it.dismiss() } }
                    activeRoleOverflowSheet = null
                    selectedRoleFilterKey = ""
                    lastRoleFilterSig = ""
                    if (::binding.isInitialized) {
                        binding.barRoleFilter.visibility = View.GONE
                        binding.barRoleFilter.removeAllViews()
                    }
                } else {
                    lastRoleFilterSig = ""
                }
                latestPayload?.let { renderPayload(it) }
            }
        }
    }
    private var selectedAttentionFilter: Wave3AndroidLogic.AttentionFilterMode = Wave3AndroidLogic.AttentionFilterMode.NONE
    private var lastAttentionStripSig: String = ""
    private var lastRoundtableBannerSig: String = ""
    private val roundtableEventListener = RoundtableV2Logic.RoundtableEventListener { evHostId, _ ->
        runOnUiThread {
            if (isFinishing || isDestroyed) return@runOnUiThread
            val activeHostId = AgyChatApp.instance.getActiveHostId()
            if (activeHostId.isBlank() || evHostId != activeHostId) return@runOnUiThread
            lastRoundtableBannerSig = ""
            val updatedPayload = ChatSessionStore.getCachedConversations(activeHostId)
            if (updatedPayload != null) {
                renderPayload(updatedPayload)
            } else {
                updateRoundtableBanner()
            }
        }
    }
    private var searchQuery: String = ""
    private var searchJob: Job? = null
    private var isServerSearching: Boolean = false
    private var serverSearchQuery: String = ""
    private var serverSearchSupported: Boolean = true
    private var serverSearchHitsByConvId: Map<String, AgySearchHit> = emptyMap()
    private var serverSearchHitsByPid: Map<Long, AgySearchHit> = emptyMap()
    private var serverSearchHitsOrdered: List<AgySearchHit> = emptyList()
    private var isFetchingConversations = false
    private var fetchSeq = 0L
    private val expandedHistoryIds = LinkedHashSet<String>()
    private var lastConsumedPairUri: String = ""
    private data class PendingPinOp(
        val seq: Long,
        val pinned: Boolean,
        val pinnedAt: Long,
        val prevPinned: Boolean,
        val prevPinnedAt: Long,
        val prevHidden: Boolean = false,
        val prevExpanded: Boolean = false,
        val unhidOnOp: Boolean = false,
        val unexpandedOnOp: Boolean = false
    )
    private var pinOpSeq: Long = 0L
    private val latestPinOpSeqByKey = mutableMapOf<String, Long>()
    private val pendingPinOverrides = mutableMapOf<String, PendingPinOp>()
    private val dismissingStateKeys = mutableSetOf<String>()
    private var attentionReviewCycleIdx: Int = -1
    private var attentionErrorCycleIdx: Int = -1
    private var fedHostsFetchJob: Job? = null
    private var lastFedHostsFetchMs: Long = 0L
    private val orderStabilizer = ConversationOrderStabilizer()

    private val hostSwitchListener = object : HostSwitchListener {
        override fun onHostSwitched(newHostId: String, newEpoch: Long) {
            if (isFinishing || isDestroyed) return
            fetchJob?.cancel()
            fetchJob = null
            fedHostsFetchJob?.cancel()
            fedHostsFetchJob = null
            lastFedHostsFetchMs = 0L
            selectedRoleFilterKey = ""
            lastRoleFilterSig = ""
            activeRoleOverflowSheet?.let { if (it.isShowing) runCatching { it.dismiss() } }
            activeRoleOverflowSheet = null
            selectedAttentionFilter = Wave3AndroidLogic.AttentionFilterMode.NONE
            lastAttentionStripSig = ""
            lastRoundtableBannerSig = ""
            if (::binding.isInitialized) {
                binding.barRoleFilter.visibility = View.GONE
                binding.barRoleFilter.removeAllViews()
                binding.llAttentionStrip.removeAllViews()
                binding.barRoundtableBanner.visibility = View.GONE
                binding.llRoundtableBannerMain.setOnClickListener(null)
                binding.btnRoundtableBannerExtra.setOnClickListener(null)
                binding.btnRoundtableBannerDismiss.setOnClickListener(null)
            }
            updateFedLockdownPill(false)
            pendingSkeletonCaptureRunnable?.let { binding.rvConversations.removeCallbacks(it) }
            pendingSkeletonCaptureRunnable = null
            pendingSkeletonFadeRunnable?.let { binding.rvConversations.removeCallbacks(it) }
            pendingSkeletonFadeRunnable = null
            isSkeletonFadingOut = false
            skeletonFadeSeq++
            binding.layoutColdStartSkeleton.animate().cancel()
            binding.layoutColdStartSkeleton.visibility = View.GONE
            binding.layoutColdStartSkeleton.alpha = 1f
            isFetchingConversations = false
            lastLoadedOk = false
            hasLiveLoaded = false
            lastFetchError = ""
            lastFetchRttMs = 0
            latestPayload = null
            currentAuthUrl = ""
            expandedHistoryIds.clear()
            latestPinOpSeqByKey.clear()
            pendingPinOverrides.clear()
            dismissingStateKeys.clear()
            attentionReviewCycleIdx = -1
            attentionErrorCycleIdx = -1
            orderStabilizer.reset()
            binding.barAttentionSummary.visibility = View.GONE
            clearServerSearchState(resetSupported = true)
            adapter.closeOpenSwipe(animate = false)
            networkStatusSheet?.dismiss()
            networkStatusSheet = null
            hostManagerSheet?.dismiss()
            hostManagerSheet = null
            hostEditorSheet?.dismiss()
            hostEditorSheet = null
            activeRoleSheet?.dismiss()
            activeRoleSheet = null
            activeAliasSheet?.dismiss()
            activeAliasSheet = null
            resetConnectionTracking(clearFetchError = true)
            binding.swipeRefresh.isEnabled = true
            binding.swipeRefresh.isRefreshing = false
            updateTransportBoostBadge(null, null)

            updateHostHeaderUi()
            val cached = ChatSessionStore.getCachedConversations(newHostId)
            if (cached != null) {
                lastLoadedOk = true
                renderPayload(cached)
            } else {
                adapter.submit(emptyList())
                syncListBadgeTicker()
            }
            val ready = refreshStatusUi()
            if (ready) {
                loadConversations(showErrors = false)
            }
        }
    }

    private val qrScanLauncher = registerForActivityResult(ScanContract()) { result ->
        isQrScanInFlight = false
        val raw = result.contents?.trim().orEmpty()
        if (raw.isEmpty()) return@registerForActivityResult
        // QR scan succeeded: dismiss any suspended More-menu stack so pair/login sheet takes over cleanly.
        GlobalMoreSheetHelper.dismissAllMenuSheets(this)
        // Support scanning a new PC's https://auth.ifly.qzz.io/authorize?code=XXXX-YYYY QR for 1-tap approval.
        val authUserCode = RelayAccountStore.parseAuthorizeQrCode(raw)
        if (authUserCode != null) {
            RelayAccountHelper.handleAuthorizeQrCode(this, authUserCode)
            return@registerForActivityResult
        }
        // Support scanning a remote web QR login code (`iflyterm://web-login?...`) with zero-packet whitelist check.
        if (WebLoginSheetHelper.handleScannedWebLoginQr(
                activity = this,
                rawQr = raw,
                onRescan = { launchQrScanner() }
            )
        ) {
            return@registerForActivityResult
        }
        val parsed = AgyChatApp.instance.parsePairUri(raw)
        if (parsed == null) {
            Toast.makeText(
                this,
                "未识别到有效的 iFlyTerm 配对、授权或网页登录二维码（请在电脑运行 iflyterm pair --relay）",
                Toast.LENGTH_LONG
            ).show()
            return@registerForActivityResult
        }
        showConfirmPairDialog(parsed)
    }

    private fun launchQrScanner() {
        val opts = ScanOptions().apply {
            setCaptureActivity(QrScanActivity::class.java)
            setDesiredBarcodeFormats(ScanOptions.QR_CODE)
            setPrompt("对准电脑终端配对码或网页登录二维码")
            setBeepEnabled(false)
            setOrientationLocked(true)
            setBarcodeImageEnabled(false)
        }
        isQrScanInFlight = true
        try {
            GlobalMoreSheetHelper.launchActivityFromMore(this) {
                qrScanLauncher.launch(opts)
            }
        } catch (t: Throwable) {
            isQrScanInFlight = false
            Toast.makeText(this, "打开扫码器失败: ${t.message}", Toast.LENGTH_SHORT).show()
        }
    }

    private val adapter = ConversationListAdapter(
        onClick = { row ->
            val curHostId = AgyChatApp.instance.getActiveHostId()
            when (row) {
                is ListRow.TabRow -> {
                    if (row.tab.hasAgy) {
                        val intent = Intent(this, ChatActivity::class.java).apply {
                            putExtra(ChatActivity.EXTRA_HOST_ID, curHostId)
                            putExtra(ChatActivity.EXTRA_CONV_ID, row.tab.conversationId)
                            putExtra(ChatActivity.EXTRA_WT_PID, row.tab.wtPid)
                            putExtra(ChatActivity.EXTRA_TITLE, row.tab.title)
                            putExtra(ChatActivity.EXTRA_CWD, row.tab.cwd)
                            val hit = row.searchHit
                            val hasSearchJump = hit != null && hit.bestSeq > 0 && row.searchHighlightQuery.isNotBlank()
                            if (hasSearchJump) {
                                putExtra(ChatActivity.EXTRA_INITIAL_SEARCH_QUERY, row.searchHighlightQuery)
                                putExtra(ChatActivity.EXTRA_JUMP_SEQ, hit!!.bestSeq)
                            } else if (row.tab.runState == SessionStateHelper.STATE_NEEDS_REVIEW) {
                                putExtra(ChatActivity.EXTRA_FOCUS_REVIEW, true)
                            }
                        }
                        startActivity(intent)
                    } else {
                        val intent = Intent(this, TerminalActivity::class.java).apply {
                            putExtra(TerminalActivity.EXTRA_HOST_ID, curHostId)
                            putExtra(TerminalActivity.EXTRA_WT_PID, row.tab.wtPid)
                            putExtra(TerminalActivity.EXTRA_TITLE, row.tab.title.ifBlank { "终端 #${row.tab.wtPid}" })
                        }
                        startActivity(intent)
                    }
                }
                is ListRow.HistoryRow -> {
                    openHistoryConversation(row.conv, row.searchHit, row.searchHighlightQuery)
                }
                is ListRow.LoadMoreHistory -> {
                    if (row.remaining > 0) {
                        expandMoreHistoryBatch()
                    } else {
                        expandedHistoryIds.clear()
                        latestPayload?.let { renderPayload(it) }
                    }
                }
                is ListRow.AStudioFolderHeader -> {
                    ChatSessionStore.setAStudioFolderOpen(curHostId, !row.expanded)
                    latestPayload?.let { renderPayload(it) }
                }
                else -> Unit
            }
        },
        onLongClick = { row ->
            when (row) {
                is ListRow.TabRow -> showTabActionSheet(row.tab)
                is ListRow.HistoryRow -> showHistoryActionSheet(row.conv, row.isHidden)
                is ListRow.LoadMoreHistory -> {
                    if (row.hiddenCount > 0) {
                        confirmRestoreAllHiddenHistory(row.hiddenCount)
                    }
                }
                else -> Unit
            }
        },
        onSwipeAction = { row ->
            when (row) {
                is ListRow.TabRow -> {
                    val title = row.tab.title.ifBlank { "PID ${row.tab.wtPid}" }
                    toggleSessionPin(row.tab.conversationId, row.tab.wtPid, !row.tab.pinned, title)
                }
                is ListRow.HistoryRow -> {
                    hideHistoryConversationWithUndo(row.conv)
                }
                else -> Unit
            }
        },
        onSwipeDraggingChanged = { dragging ->
            binding.swipeRefresh.isEnabled = !dragging
        },
        onDismissState = { tab ->
            dismissTabState(tab)
        },
        onOpenTasks = { tab ->
            MonitorSheetHelper.showActiveTasksSheet(
                context = this,
                tasks = tab.activeTasks,
                onOpenMonitorTasks = {
                    MonitorSheetHelper.show(
                        context = this,
                        scope = scope,
                        conversationId = tab.conversationId,
                        rootConversationId = tab.conversationId,
                        wtPid = tab.wtPid,
                        initialTab = MonitorSheetHelper.TAB_TASKS
                    )
                }
            )
        },
        onOpenTimers = { tab ->
            MonitorSheetHelper.showActiveTimersSheet(
                context = this,
                timers = tab.activeTimers,
                onOpenMonitorTasks = {
                    MonitorSheetHelper.show(
                        context = this,
                        scope = scope,
                        conversationId = tab.conversationId,
                        rootConversationId = tab.conversationId,
                        wtPid = tab.wtPid,
                        initialTab = MonitorSheetHelper.TAB_TASKS
                    )
                }
            )
        },
        onRoleClick = { row ->
            when (row) {
                is ListRow.TabRow -> openSessionRoleSheetForTab(row.tab)
                is ListRow.HistoryRow -> openSessionRoleSheetForHistory(row.conv)
                else -> Unit
            }
        },
        onAliasClick = { row ->
            when (row) {
                is ListRow.TabRow -> openSessionAliasSheetForTab(row.tab, focusAlias = true)
                is ListRow.HistoryRow -> openSessionAliasSheetForHistory(row.conv, focusAlias = true)
                else -> Unit
            }
        },
        onFedClick = { tab ->
            openFedExposureForTab(tab)
        },
        onTeamClick = { tab ->
            showHomeTeamSquadSheet(tab)
        },
        onRoundtableClick = { _, chip ->
            Wave3RoundtableSheetHelper.openRoundtableById(
                activity = this,
                scope = scope,
                roundtableId = chip.roundtableId
            )
        }
    )

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        WindowCompat.setDecorFitsSystemWindows(window, false)
        ThemeHelper.applySystemBars(this)
        binding = ActivityMainBinding.inflate(layoutInflater)
        setContentView(binding.root)

        val baseTop = binding.appBarMain.paddingTop
        val baseListBottom = binding.rvConversations.paddingBottom
        val baseEmptyBottom = binding.layoutEmptyState.paddingBottom
        ViewCompat.setOnApplyWindowInsetsListener(binding.rootMain) { _, insets ->
            val bars = insets.getInsets(
                WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout()
            )
            val ime = insets.getInsets(WindowInsetsCompat.Type.ime())
            val bottomInset = maxOf(bars.bottom, ime.bottom)
            binding.appBarMain.setPadding(
                binding.appBarMain.paddingLeft,
                baseTop + bars.top,
                binding.appBarMain.paddingRight,
                binding.appBarMain.paddingBottom
            )
            binding.rvConversations.setPadding(
                binding.rvConversations.paddingLeft,
                binding.rvConversations.paddingTop,
                binding.rvConversations.paddingRight,
                baseListBottom + bottomInset
            )
            binding.layoutEmptyState.setPadding(
                binding.layoutEmptyState.paddingLeft,
                binding.layoutEmptyState.paddingTop,
                binding.layoutEmptyState.paddingRight,
                baseEmptyBottom + bottomInset
            )
            insets
        }
        ViewCompat.requestApplyInsets(binding.rootMain)
        binding.signalEmptyIcon.setCutoutColor(ContextCompat.getColor(this, R.color.bg_empty_icon))

        binding.rvConversations.layoutManager = LinearLayoutManager(this)
        binding.rvConversations.adapter = adapter
        (binding.rvConversations.itemAnimator as? androidx.recyclerview.widget.SimpleItemAnimator)
            ?.supportsChangeAnimations = false
        binding.rvConversations.addOnScrollListener(object : RecyclerView.OnScrollListener() {
            override fun onScrollStateChanged(recyclerView: RecyclerView, newState: Int) {
                if (newState == RecyclerView.SCROLL_STATE_DRAGGING) {
                    adapter.closeOpenSwipe(animate = true)
                }
            }
        })

        resolveAppVersion()
        updateHostHeaderUi()
        SessionNotifier.ensureChannel(this)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(this, android.Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
        ) {
            androidx.core.app.ActivityCompat.requestPermissions(
                this,
                arrayOf(android.Manifest.permission.POST_NOTIFICATIONS),
                1001
            )
        }

        val app = AgyChatApp.instance
        app.addHostSwitchListener(hostSwitchListener)
        app.addRoleFilterBarVisibilityListener(roleFilterBarVisibilityListener)
        RoundtableV2Logic.registerEventListener(roundtableEventListener)
        connectAttemptStartedAtMs = android.os.SystemClock.elapsedRealtime()

        // Delegate SwipeRefreshLayout scroll-up checks to the currently visible layer.
        binding.swipeRefresh.setOnChildScrollUpCallback { _, _ ->
            when (currentContentMode) {
                HomeContentMode.LIST -> binding.rvConversations.canScrollVertically(-1)
                HomeContentMode.SKELETON_LOADING -> false
                else -> binding.scrollEmptyState.canScrollVertically(-1)
            }
        }

        // Instant render from active host's in-memory cache so navigating back never flashes loading.
        val cachedInitial = ChatSessionStore.getCachedConversations(app.getActiveHostId())
        if (cachedInitial != null) {
            lastLoadedOk = true
            renderPayload(cachedInitial)
        } else {
            refreshStatusUi()
        }

        binding.swipeRefresh.setOnRefreshListener {
            adapter.closeOpenSwipe(animate = true)
            retryConnection(showToastOnError = true)
        }
        binding.btnHostSwitcher.setOnClickListener { showHostManagerSheet() }
        binding.btnHostSwitcher.addOnLayoutChangeListener { v, left, _, right, _, oldLeft, _, oldRight, _ ->
            val w = right - left
            if (w > 0 && w != (oldRight - oldLeft)) {
                val d = resources.displayMetrics.density
                val maxTitleW = (w - v.paddingStart - v.paddingEnd - (18 * d).toInt()).coerceAtLeast((80 * d).toInt())
                if (binding.tvHostSwitcher.maxWidth != maxTitleW) {
                    binding.tvHostSwitcher.maxWidth = maxTitleW
                }
            }
        }
        binding.btnFedLockdownPill.setOnClickListener {
            FedSheetHelper.showFedHubSheet(
                activity = this,
                scope = scope,
                onHostsChanged = { payload -> updateFedLockdownPill(payload.lockdown) }
            )
        }
        updateFedLockdownPill(FedUiHelper.getCachedHosts(app.getActiveHostId())?.lockdown == true)
        binding.btnNetworkSignal.setOnClickListener { showNetworkStatusSheet() }
        binding.btnAuthSettings.setOnClickListener {
            val active = app.getActiveHost()
            if (active != null) showHostEditorSheet(active) else showHostManagerSheet()
        }
        binding.btnOpenAuthUrl.setOnClickListener { openAuthInBrowser() }
        binding.btnAddMenu.setOnClickListener { showAddPopoverMenu(it) }
        binding.btnMainMore.setOnClickListener { showMainMoreMenu() }

        binding.btnSearchClear.setOnClickListener {
            binding.etSearch.setText("")
            binding.etSearch.requestFocus()
        }
        binding.etSearch.addTextChangedListener(object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                val raw = s?.toString().orEmpty()
                binding.btnSearchClear.visibility = if (raw.isEmpty()) View.GONE else View.VISIBLE
                adapter.closeOpenSwipe(animate = false)
                searchQuery = raw.trim()
                triggerDebouncedServerSearch(searchQuery)
                latestPayload?.let { renderPayload(it) }
            }
        })

        val fromHistory = (intent.flags and Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY) != 0
        if (savedInstanceState == null && !fromHistory) {
            handlePairIntent(intent)
            handleNotificationRoute(intent)
        }
        AppUpdateManager.checkAndPromptIfNeeded(this, scope, manual = false)
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        handlePairIntent(intent)
        handleNotificationRoute(intent)
    }

    private fun showMainMoreMenu() {
        val app = AgyChatApp.instance
        val active = app.getActiveHost()
        val hostCount = app.listHosts().size

        val hostItems = mutableListOf<GlobalMoreSheetHelper.MenuItem>(
            GlobalMoreSheetHelper.MenuItem.Action(
                title = "主机管理与切换",
                value = if (active != null) "${active.name} ($hostCount)" else "未配置"
            ) { showHostManagerSheet() }
        )
        if (active != null) {
            val cachedFed = FedUiHelper.getCachedHosts(active.id)
            val fedValue = when {
                cachedFed?.lockdown == true -> "已急停"
                cachedFed != null && cachedFed.hosts.isNotEmpty() -> "${cachedFed.hosts.size} 台主机"
                else -> "未配对"
            }
            hostItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "多模型圆桌讨论",
                    subtitle = "2~5 席受控只读评审或头脑风暴，随时急停与一键采纳共识"
                ) {
                    Wave3RoundtableSheetHelper.showRoundtableHubSheet(
                        activity = this@MainActivity,
                        scope = scope,
                        activeTabs = latestPayload?.tabs.orEmpty()
                    )
                }
            )
            hostItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "跨主机协同与互信",
                    value = fedValue,
                    subtitle = "管理已配对电脑、全局急停开关与跨机审计日志",
                    isDangerous = cachedFed?.lockdown == true
                ) {
                    FedSheetHelper.showFedHubSheet(
                        activity = this@MainActivity,
                        scope = scope,
                        onHostsChanged = { payload -> updateFedLockdownPill(payload.lockdown) }
                    )
                }
            )
            if (active.mode == ConnectionMode.RELAY && active.hasRelayConfigured()) {
                val cachedWebCount = cachedWebSessionCounts[active.id]
                hostItems.add(
                    GlobalMoreSheetHelper.MenuItem.Action(
                        title = "已授权网页会话",
                        value = if (cachedWebCount != null && cachedWebCount > 0) "$cachedWebCount 个活跃" else "管理",
                        subtitle = "管理当前电脑的公网网页登录与一键下线"
                    ) {
                        openWebSessionsForHost(active)
                    }
                )
            }
            hostItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "当前主机连接设置",
                    value = active.mode.displayName
                ) { showHostEditorSheet(active) }
            )
        }

        val dynamicSortEnabled = app.isDynamicConversationSortEnabled()
        val toolItems = buildList {
            if (isAStudioUiAvailable()) {
                add(
                    GlobalMoreSheetHelper.MenuItem.Action(
                        title = "AStudio 远程控制",
                        subtitle = "扫码登录、桌面设备切换与一键启动"
                    ) {
                        AStudioSheetHelper.showConfigSheet(
                            activity = this@MainActivity,
                            scope = scope,
                            onStatusChanged = { loadConversations(showErrors = false) },
                            onOpenNewAStudio = { showNewChatDialog(defaultPreset = "astudio") }
                        )
                    }
                )
            }
            add(
                GlobalMoreSheetHelper.MenuItem.Toggle(
                    title = "动态更新会话顺序",
                    subtitle = "开启后按最新活跃动态重排，关闭则保持固定顺序",
                    initialChecked = dynamicSortEnabled,
                    checkedLabel = "已开启",
                    uncheckedLabel = "已关闭"
                ) { next ->
                    app.setDynamicConversationSortEnabled(next)
                    orderStabilizer.reset()
                    latestPayload?.let {
                        renderPayload(it, fromLiveFetch = hasLiveLoaded, resetOrder = true)
                    }
                    Toast.makeText(
                        this@MainActivity,
                        if (next) "已开启：会话列表将按最新活跃动态重排" else "已关闭：会话按固定顺序排列，不再变动",
                        Toast.LENGTH_SHORT
                    ).show()
                }
            )
        }

        GlobalMoreSheetHelper.show(
            context = this,
            scope = scope,
            pageSubtitle = if (active != null) "首页 · ${active.name}" else "首页 · 主机与系统设置",
            pageGroups = listOf(
                GlobalMoreSheetHelper.MenuGroup(title = "主机与连接", items = hostItems),
                GlobalMoreSheetHelper.MenuGroup(title = "常用功能", items = toolItems)
            ),
            onServerUpgradeStateChanged = {
                if (!isFinishing && !isDestroyed) updateHostHeaderUi()
            },
            routeKey = "more_main",
            isRoot = true,
            reopenProvider = { showMainMoreMenu() }
        )
    }

    private fun updateHostHeaderUi() {
        val app = AgyChatApp.instance
        val active = app.getActiveHost()
        val count = app.listHosts().size
        if (active == null) {
            binding.tvHostSwitcher.text = "iFlyTerm · 添加主机 ▾"
            binding.tvAppVersion.text = appVersionLabel
            binding.viewCrossHostAttentionDot.visibility = View.GONE
            binding.btnHostSwitcher.contentDescription = "添加或切换主机"
        } else {
            // W3-A: Cross-host attention dot (zero extra polling; reads only in-memory cached payloads)
            val allHosts = app.listHosts()
            val cachedByHost = HashMap<String, ConversationsPayload>()
            for (h in allHosts) {
                if (h.id != active.id) {
                    ChatSessionStore.getCachedConversations(h.id)?.let { cachedByHost[h.id] = it }
                }
            }
            val crossAttn = Wave3AndroidLogic.computeCrossHostAttention(active.id, cachedByHost)
            if (crossAttn.hasAny) {
                val dp = resources.displayMetrics.density
                val dotColor = Color.parseColor(if (crossAttn.hasError) "#DC2626" else "#D97706")
                val strokeColor = ContextCompat.getColor(this, R.color.bg_surface)
                binding.viewCrossHostAttentionDot.background = GradientDrawable().apply {
                    shape = GradientDrawable.OVAL
                    setColor(dotColor)
                    setStroke((1.5f * dp).toInt().coerceAtLeast(1), strokeColor)
                }
                binding.viewCrossHostAttentionDot.visibility = View.VISIBLE
                binding.btnHostSwitcher.contentDescription = "当前主机 ${active.name}，另有 ${crossAttn.hostCount} 台主机有待处理项，点击切换主机"
            } else {
                binding.viewCrossHostAttentionDot.visibility = View.GONE
                binding.btnHostSwitcher.contentDescription = "当前主机 ${active.name}，点击切换主机"
            }
            val osTag = if (active.osHint.isNotBlank()) "[${active.osBadge()}] " else ""
            val health = app.getServerHealth(active.id)
            val upgradeStatus = ServerUpgradeManager.getHostStatus(active.id, health)
            val hasHeaderWarn = upgradeStatus.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED ||
                (health != null && (health.frozenVersions.isNotEmpty() || health.lastRollback != null))
            val amberColor = ContextCompat.getColor(this, R.color.status_amber)
            val blueColor = ContextCompat.getColor(this, R.color.accent_blue)

            if (hasHeaderWarn) {
                val titleSb = SpannableStringBuilder("⚠\uFE0E ")
                titleSb.setSpan(
                    ForegroundColorSpan(amberColor),
                    0,
                    1,
                    Spannable.SPAN_EXCLUSIVE_EXCLUSIVE
                )
                titleSb.append("$osTag${active.name} ▾")
                binding.tvHostSwitcher.text = titleSb
            } else {
                binding.tvHostSwitcher.text = "$osTag${active.name} ▾"
            }

            val serverVerTag = when {
                health == null -> ""
                health.versionMissing -> " · 服务端 旧版"
                health.serverVersion.isNotBlank() -> " · 服务端 ${health.serverVersion}"
                else -> ""
            }
            val subSb = SpannableStringBuilder()
            fun appendColored(text: String, color: Int) {
                val s = subSb.length
                subSb.append(text)
                subSb.setSpan(ForegroundColorSpan(color), s, subSb.length, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
            }
            when {
                upgradeStatus.kind == ServerUpgradeManager.StatusKind.UPGRADING -> {
                    appendColored("↻ ${upgradeStatus.shortLabel}", blueColor)
                    if (serverVerTag.isNotEmpty()) subSb.append(serverVerTag)
                }
                health != null && health.frozenVersions.isNotEmpty() -> {
                    appendColored("⚠\uFE0E 已冻结 ${health.frozenVersions.size} 版", amberColor)
                    if (serverVerTag.isNotEmpty()) subSb.append(serverVerTag)
                }
                upgradeStatus.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED -> {
                    appendColored("⚠\uFE0E ${upgradeStatus.shortLabel}", amberColor)
                    if (serverVerTag.isNotEmpty()) subSb.append(serverVerTag)
                }
                health?.lastRollback != null -> {
                    appendColored("⚠\uFE0E 已自动回退", amberColor)
                    if (serverVerTag.isNotEmpty()) subSb.append(serverVerTag)
                }
                health != null && health.stagedUpdateVersion.isNotBlank() -> {
                    subSb.append(appVersionLabel)
                    if (serverVerTag.isNotEmpty()) subSb.append(serverVerTag)
                    appendColored(" · 待升级 ${health.stagedUpdateVersion}", blueColor)
                }
                else -> {
                    subSb.append(appVersionLabel)
                    if (serverVerTag.isNotEmpty()) subSb.append(serverVerTag)
                    if (count > 1) subSb.append(" · 共 ${count} 台主机")
                }
            }
            binding.tvAppVersion.text = subSb
        }
    }

    internal fun openVoiceRequestedMainPanel(targetId: String) {
        if (isFinishing || isDestroyed) return
        GlobalMoreSheetHelper.dismissAllMenuSheets(this)
        when (targetId.trim()) {
            io.qzz.ifly.agychat.voice.VoiceUiActionLogic.TARGET_HOST_MANAGER -> showHostManagerSheet()
            io.qzz.ifly.agychat.voice.VoiceUiActionLogic.TARGET_HOST_CONNECTION -> showNetworkStatusSheet()
        }
    }

    private fun handleNotificationRoute(intent: Intent?) {
        if (intent == null) return
        val routeHostId = intent.getStringExtra(EXTRA_ROUTE_HOST_ID).orEmpty()
        val routeConvId = intent.getStringExtra(EXTRA_ROUTE_CONV_ID).orEmpty()
        val routeWtPid = intent.getLongExtra(EXTRA_ROUTE_WT_PID, 0L)
        val routeTitle = intent.getStringExtra(EXTRA_ROUTE_TITLE).orEmpty()
        val routeCwd = intent.getStringExtra(EXTRA_ROUTE_CWD).orEmpty()
        val routeFocusReview = intent.getBooleanExtra(EXTRA_ROUTE_FOCUS_REVIEW, false)
        val routeSessionPanel = intent.getStringExtra(EXTRA_ROUTE_SESSION_PANEL).orEmpty().trim()
        val routeMainPanel = intent.getStringExtra(EXTRA_ROUTE_MAIN_PANEL).orEmpty().trim()
        if (routeHostId.isBlank() && routeConvId.isBlank() && routeWtPid <= 0L && routeMainPanel.isBlank()) return

        // Immediately clear extras so configuration changes / rotation never replay navigation.
        intent.removeExtra(EXTRA_ROUTE_HOST_ID)
        intent.removeExtra(EXTRA_ROUTE_CONV_ID)
        intent.removeExtra(EXTRA_ROUTE_WT_PID)
        intent.removeExtra(EXTRA_ROUTE_TITLE)
        intent.removeExtra(EXTRA_ROUTE_CWD)
        intent.removeExtra(EXTRA_ROUTE_FOCUS_REVIEW)
        intent.removeExtra(EXTRA_ROUTE_SESSION_PANEL)
        intent.removeExtra(EXTRA_ROUTE_MAIN_PANEL)

        val app = AgyChatApp.instance
        if (routeHostId.isNotBlank()) {
            val targetHost = HostStore.getHost(routeHostId)
            if (targetHost == null) {
                Toast.makeText(this, "该通知对应的主机已被删除", Toast.LENGTH_LONG).show()
                return
            }
            if (app.getActiveHostId() != routeHostId) {
                app.switchActiveHost(routeHostId)
            }
        }
        if (routeMainPanel.isNotBlank() && routeConvId.isBlank() && routeWtPid <= 0L) {
            binding.root.post {
                if (!isFinishing && !isDestroyed) {
                    openVoiceRequestedMainPanel(routeMainPanel)
                }
            }
            return
        }
        val finalHostId = app.getActiveHostId()
        if (finalHostId.isNotBlank() && (routeConvId.isNotBlank() || routeWtPid > 0L)) {
            val cachedPayload = ChatSessionStore.getCachedConversations(finalHostId)
            val cachedNeedsReview = cachedPayload?.let { payload ->
                val matchedTab = payload.tabs.firstOrNull { t ->
                    (routeConvId.isNotBlank() && t.conversationId == routeConvId) ||
                        (routeWtPid > 0L && t.wtPid == routeWtPid)
                }
                if (matchedTab != null) {
                    matchedTab.runState == SessionStateHelper.STATE_NEEDS_REVIEW
                } else {
                    val matchedConv = payload.conversations.firstOrNull { c ->
                        routeConvId.isNotBlank() && c.conversationId == routeConvId
                    }
                    matchedConv?.runState == SessionStateHelper.STATE_NEEDS_REVIEW
                }
            } ?: false
            val shouldFocusReview = routeFocusReview || cachedNeedsReview
            startActivity(
                Intent(this, ChatActivity::class.java).apply {
                    putExtra(ChatActivity.EXTRA_HOST_ID, finalHostId)
                    putExtra(ChatActivity.EXTRA_CONV_ID, routeConvId)
                    putExtra(ChatActivity.EXTRA_WT_PID, routeWtPid)
                    putExtra(ChatActivity.EXTRA_TITLE, routeTitle)
                    putExtra(ChatActivity.EXTRA_CWD, routeCwd)
                    if (shouldFocusReview) {
                        putExtra(ChatActivity.EXTRA_FOCUS_REVIEW, true)
                    }
                    if (routeSessionPanel.isNotBlank()) {
                        putExtra(ChatActivity.EXTRA_OPEN_SESSION_PANEL, routeSessionPanel)
                    }
                }
            )
        }
    }

    private fun handlePairIntent(intent: Intent?) {
        val raw = intent?.dataString?.trim().orEmpty()
        if (raw.isEmpty()) return
        val uri = intent?.data
        intent?.data = null

        if (uri != null &&
            "iflyterm".equals(uri.scheme, ignoreCase = true) &&
            "auth".equals(uri.host, ignoreCase = true)
        ) {
            RelayAccountHelper.handleAuthDeepLink(this, uri) { refreshStatusUi() }
            return
        }

        if (raw == lastConsumedPairUri) return
        lastConsumedPairUri = raw

        val parsed = AgyChatApp.instance.parsePairUri(raw)
        if (parsed == null) {
            Toast.makeText(this, "配对链接无效（公网中转链接仅支持 wss://）", Toast.LENGTH_LONG).show()
            return
        }
        showConfirmPairDialog(parsed)
    }

    private fun showConfirmPairDialog(parsed: AgyChatApp.ParsedPair) {
        val dupMatch = HostStore.findDuplicateForPair(parsed)
        val fpShort = { fp: String ->
            if (fp.length >= 24) "${fp.take(12)}...${fp.takeLast(12)}" else fp
        }

        if (dupMatch is DuplicateHostMatch.RelayFingerprintConflict) {
            val oldHost = dupMatch.existing
            val warnMsg = buildString {
                append("⚠\uFE0E 安全警告：节点 ID 相同，但电脑公钥指纹已发生变化！\n\n")
                append("已有主机：${oldHost.name}\n")
                append("原指纹：${fpShort(oldHost.relayPcFp)}\n")
                append("新指纹：${fpShort(dupMatch.newPcFp)}\n\n")
                append("仅在您明确重装了该电脑系统或重置过服务端密钥时才可继续；否则可能存在中间人伪造风险！")
            }
            ThemeHelper.showConfirmSheet(
                context = this,
                title = "高危：电脑公钥指纹变更",
                message = warnMsg,
                positiveText = "确认覆盖并配对",
                isDangerous = true,
                onPositive = {
                    executeConfirmedPair(parsed, overwriteHostId = oldHost.id)
                }
            )
            return
        }

        val existingToUpdate = (dupMatch as? DuplicateHostMatch.Exact)?.existing
        val title = if (existingToUpdate != null) {
            "更新主机「${existingToUpdate.name}」？"
        } else {
            "添加新主机？"
        }

        val msg = buildString {
            append("连接模式：${parsed.mode.displayName}\n")
            when (parsed.mode) {
                ConnectionMode.RELAY -> {
                    val host = runCatching { Uri.parse(parsed.relayUrl).host }.getOrNull().orEmpty()
                    append("中转服务器：${host.ifBlank { parsed.relayUrl }}\n")
                    if (parsed.pcName.isNotBlank()) append("电脑名称：${parsed.pcName}\n")
                    append("节点 ID：${parsed.nodeId}\n")
                    append("电脑公钥指纹：${fpShort(parsed.pcFp)}\n")
                    if (parsed.pcFp.length == 64) {
                        append("完整指纹：\n${parsed.pcFp.chunked(16).joinToString("\n")}\n")
                    }
                    append("配对方式：${if (parsed.pairCode.isNotEmpty()) "一次性 E2EE 公钥配对" else "仅导入中转参数"}\n")
                }
                ConnectionMode.TSNET -> {
                    append("目标地址：${parsed.targetAddr}\n")
                    if (parsed.targetHost.isNotBlank()) append("Host：${parsed.targetHost}\n")
                }
                ConnectionMode.DIRECT -> {
                    append("直连地址：${parsed.directUrl}\n")
                }
            }
            if (existingToUpdate != null) {
                append("\n将更新已有主机配置，不会影响其他已添加的电脑。")
            } else {
                append("\n将作为一台新主机添加到主机列表中，您随时可在顶部一键切换。")
            }
        }.trim()

        ThemeHelper.showConfirmSheet(
            context = this,
            title = title,
            message = msg,
            positiveText = if (existingToUpdate != null) "确认更新" else "确认添加",
            onPositive = {
                executeConfirmedPair(parsed, overwriteHostId = existingToUpdate?.id)
            }
        )
    }

    private fun executeConfirmedPair(parsed: AgyChatApp.ParsedPair, overwriteHostId: String? = null) {
        val app = AgyChatApp.instance
        if (parsed.mode == ConnectionMode.RELAY && parsed.pairCode.isNotEmpty()) {
            RelayAccountHelper.confirmCrossAccountPairIfNeeded(this, parsed) {
                Toast.makeText(this, "正在后台与电脑进行端到端公钥配对...", Toast.LENGTH_SHORT).show()
                refreshStatusUi()
                app.pairAndStartRelayAsync(parsed, overwriteHostId) { res, savedHost, autoSwitched ->
                    runOnUiThread {
                        if (isFinishing || isDestroyed) return@runOnUiThread
                        if (res.ok && savedHost != null) {
                            updateHostHeaderUi()
                            if (autoSwitched) {
                                Toast.makeText(
                                    this@MainActivity,
                                    "E2EE 配对成功并已切换至：${savedHost.name}",
                                    Toast.LENGTH_LONG
                                ).show()
                            } else {
                                ThemeHelper.showConfirmSheet(
                                    context = this@MainActivity,
                                    title = "新主机配对成功",
                                    message = "已添加主机「${savedHost.name}」。是否立即切换到该主机？",
                                    positiveText = "立即切换",
                                    negativeText = "留在当前",
                                    onPositive = {
                                        app.switchActiveHost(savedHost.id)
                                    }
                                )
                            }
                        } else {
                            Toast.makeText(
                                this@MainActivity,
                                "配对失败：${res.error.ifBlank { "未知错误" }}",
                                Toast.LENGTH_LONG
                            ).show()
                        }
                        refreshStatusUi()
                    }
                }
            }
            return
        }

        val existing = overwriteHostId?.let { HostStore.getHost(it) }
        val resolvedName = existing?.name?.ifBlank { "" }.orEmpty().ifBlank {
            HostStore.defaultNameFor(
                parsed.mode,
                parsed.pcName,
                parsed.nodeId,
                parsed.targetAddr,
                parsed.targetHost,
                parsed.directUrl
            )
        }
        val profile = (existing ?: HostProfile(
            id = HostStore.newHostId(),
            name = resolvedName,
            mode = parsed.mode
        )).copy(
            name = resolvedName,
            mode = parsed.mode,
            relayUrl = if (parsed.mode == ConnectionMode.RELAY) parsed.relayUrl else existing?.relayUrl.orEmpty(),
            relayNodeId = if (parsed.mode == ConnectionMode.RELAY) parsed.nodeId else existing?.relayNodeId.orEmpty(),
            relayPcFp = if (parsed.mode == ConnectionMode.RELAY) parsed.pcFp else existing?.relayPcFp.orEmpty(),
            tsTargetAddr = if (parsed.mode == ConnectionMode.TSNET) parsed.targetAddr else existing?.tsTargetAddr.orEmpty(),
            tsTargetHost = if (parsed.mode == ConnectionMode.TSNET) parsed.targetHost else existing?.tsTargetHost.orEmpty(),
            directUrl = if (parsed.directUrl.isNotBlank()) parsed.directUrl else existing?.directUrl.orEmpty(),
            lastUsedAt = System.currentTimeMillis()
        )
        val saved = app.saveHostProfileAsync(
            profile = profile,
            relayTokenUpdate = if (parsed.mode == ConnectionMode.RELAY && parsed.relayToken.isNotBlank()) parsed.relayToken else null,
            switchToIt = true
        )
        updateHostHeaderUi()
        Toast.makeText(this, "已导入并切换至：${saved.name}", Toast.LENGTH_LONG).show()
        refreshStatusUi()
    }

    private fun showTabActionSheet(tab: AgyTabSummary) {
        adapter.closeOpenSwipe(animate = true)
        val isAStudio = UiFormatHelper.isAStudioSession(tab.provider, tab.conversationId, tab.wtPid)
        val code = UiFormatHelper.shortSessionCode(tab.conversationId)
        val curAlias = tab.alias.trim()
        val displayTitle = UiFormatHelper.cleanDisplayTitle(tab.title)
            .ifBlank { if (isAStudio) "AStudio 远程会话" else "PID ${tab.wtPid}" }
        val options = buildList {
            if (SessionStateHelper.canDismiss(tab.runState, tab.stateReason)) {
                add(
                    ThemeHelper.SheetAction(
                        title = "✓ 标为空闲",
                        subtitle = "已确认或无需处理（当前：${SessionStateHelper.labelWithReason(tab.runState, tab.stateReason)}）"
                    ) {
                        dismissTabState(tab)
                    }
                )
            }
            add(
                ThemeHelper.SheetAction(
                    title = if (tab.pinned) "取消置顶" else "置顶会话",
                    subtitle = if (tab.pinned) "恢复至常规排序位置" else "固定在活跃列表最顶部，跨重启持久化"
                ) {
                    toggleSessionPin(tab.conversationId, tab.wtPid, !tab.pinned, displayTitle)
                }
            )
            if (isAStudio && tab.conversationId.isNotBlank()) {
                val curHostId = AgyChatApp.instance.getActiveHostId()
                if (!tab.pinned) {
                    val promoted = tab.conversationId in ChatSessionStore.getAStudioPromotedIds(curHostId)
                    add(
                        ThemeHelper.SheetAction(
                            title = if (promoted) "收回到 AStudio 历史" else "↗\uFE0E 移出到主列表",
                            subtitle = if (promoted) "折叠收纳进「更多 AStudio 历史对话」" else "固定显示在主会话列表中"
                        ) {
                            if (promoted) {
                                ChatSessionStore.demoteAStudioConversation(curHostId, tab.conversationId)
                                Toast.makeText(this@MainActivity, "已收回到 AStudio 历史", Toast.LENGTH_SHORT).show()
                            } else {
                                ChatSessionStore.promoteAStudioConversation(curHostId, tab.conversationId)
                                Toast.makeText(this@MainActivity, "已移出到主列表", Toast.LENGTH_SHORT).show()
                            }
                            latestPayload?.let { renderPayload(it) }
                        }
                    )
                }
                add(
                    ThemeHelper.SheetAction(
                        title = "切换 AStudio 模型 / 权限",
                        subtitle = "为当前 AStudio 会话指定模型、推理强度与权限模式"
                    ) {
                        AStudioSheetHelper.showModelSheet(
                            activity = this@MainActivity,
                            scope = scope,
                            conversationId = tab.conversationId,
                            sessionTitle = displayTitle
                        )
                    }
                )
            }
            if (tab.hasAgy) {
                val curRole = tab.role
                add(
                    ThemeHelper.SheetAction(
                        title = if (curRole != null) "设置角色（当前：${curRole.badge}）" else "设置会话角色",
                        subtitle = if (curRole != null) {
                            "切换预设、调整徽标、附加约束或写代码拦截"
                        } else {
                            "指定话事人 / 架构师 / 评审官 / 研发或自定义职责"
                        }
                    ) {
                        openSessionRoleSheetForTab(tab)
                    }
                )
            }
            add(
                ThemeHelper.SheetAction(
                    title = if (curAlias.isNotEmpty()) "名称与别名（@$curAlias）" else "名称与别名",
                    subtitle = if (curAlias.isNotEmpty()) {
                        "修改/清除 @$curAlias 别名、复制短码或自定义标题"
                    } else {
                        "设置全局唯一 @别名、一键复制短码或修改标题"
                    }
                ) {
                    openSessionAliasSheetForTab(tab, focusAlias = true)
                }
            )
            if (tab.hasAgy) {
                val exp = tab.fedExposure
                val fedSubtitle = if (exp != null && exp.active) {
                    "已开启：${FedUiHelper.tierShortLabel(exp.tier)} · ${FedUiHelper.formatFedExposureRemaining(exp.expiresAtMs, exp.sessionLifetime)}"
                } else {
                    "配置是否允许已配对电脑跨机接入此会话（默认零暴露）"
                }
                add(
                    ThemeHelper.SheetAction(
                        title = if (exp != null && exp.active) "跨机接入设置（已开启）" else "跨机接入设置",
                        subtitle = fedSubtitle
                    ) {
                        openFedExposureForTab(tab)
                    }
                )
            }
            if (!isAStudio) {
                add(
                    ThemeHelper.SheetAction(
                        title = "关闭电脑终端标签",
                        subtitle = "历史对话记录仍会保留，随时可恢复",
                        isDangerous = true
                    ) {
                        confirmCloseTab(tab)
                    }
                )
            }
        }
        val sub = buildString {
            if (curAlias.isNotEmpty()) append("@$curAlias · ")
            if (code.isNotEmpty()) append("$code · ")
            append(if (isAStudio) "AStudio 远程会话" else "PID ${tab.wtPid}")
            if (tab.cwd.isNotBlank()) append(" · ${tab.cwd}")
        }
        ThemeHelper.showActionSheet(
            context = this,
            title = displayTitle,
            subtitle = sub,
            options = options
        )
    }

    private fun showHomeTeamSquadSheet(originTab: AgyTabSummary) {
        val team = originTab.team ?: return
        val tabs = latestPayload?.tabs.orEmpty()
        val curHostId = AgyChatApp.instance.getActiveHostId()
        val options = if (team.members.isNotEmpty()) {
            team.members.sortedByDescending { it.direct }.mapNotNull { m ->
                val peerTab = tabs.firstOrNull {
                    it.hasAgy &&
                        it.wtPid != originTab.wtPid &&
                        it.conversationId != originTab.conversationId &&
                        ((m.conversationId.isNotBlank() && it.conversationId == m.conversationId) ||
                            (m.shortId.isNotBlank() && UiFormatHelper.shortSessionCode(it.conversationId).equals(m.shortId, ignoreCase = true)))
                } ?: return@mapNotNull null
                val liveAlias = peerTab.alias.trim()
                val shortCode = m.shortId.ifBlank { UiFormatHelper.shortSessionCode(peerTab.conversationId) }
                val peerTitle = UiFormatHelper.cleanDisplayTitle(peerTab.title)
                    .ifBlank { UiFormatHelper.cleanDisplayTitle(m.title).ifBlank { "PID ${peerTab.wtPid}" } }
                val provLabel = SlashCompletionHelper.providerDisplayLabel(SlashCompletionHelper.effectiveProvider(peerTab))
                val stateLabel = SlashCompletionHelper.sessionStateLabel(peerTab.runState)
                val relLabel = if (m.direct) "直接协作" else "同组会话"
                val headline = buildString {
                    if (liveAlias.isNotEmpty()) {
                        append("@$liveAlias")
                        if (shortCode.isNotEmpty()) append(" · $shortCode")
                    } else if (shortCode.isNotEmpty()) {
                        append(shortCode)
                    }
                    if (isNotEmpty()) append(" · ")
                    append(peerTitle)
                }
                ThemeHelper.SheetAction(
                    title = headline,
                    subtitle = "$provLabel · $stateLabel · $relLabel · 点击直达对话"
                ) {
                    startActivity(
                        Intent(this, ChatActivity::class.java).apply {
                            putExtra(ChatActivity.EXTRA_HOST_ID, curHostId)
                            putExtra(ChatActivity.EXTRA_CONV_ID, peerTab.conversationId)
                            putExtra(ChatActivity.EXTRA_WT_PID, peerTab.wtPid)
                            putExtra(ChatActivity.EXTRA_TITLE, peerTab.title)
                            putExtra(ChatActivity.EXTRA_CWD, peerTab.cwd)
                            if (peerTab.runState == SessionStateHelper.STATE_NEEDS_REVIEW) {
                                putExtra(ChatActivity.EXTRA_FOCUS_REVIEW, true)
                            }
                        }
                    )
                }
            }
        } else {
            val orderedCodes = LinkedHashSet<String>().apply {
                addAll(team.directPeers)
                addAll(team.peers)
            }.toList()
            orderedCodes.mapNotNull { peerCode ->
                val peerTab = tabs.firstOrNull {
                    it.hasAgy &&
                        it.wtPid != originTab.wtPid &&
                        it.conversationId != originTab.conversationId &&
                        it.team?.teamId == team.teamId &&
                        UiFormatHelper.shortSessionCode(it.conversationId).equals(peerCode, ignoreCase = true)
                } ?: return@mapNotNull null
                val liveAlias = peerTab.alias.trim()
                val peerTitle = UiFormatHelper.cleanDisplayTitle(peerTab.title).ifBlank { "PID ${peerTab.wtPid}" }
                val provLabel = SlashCompletionHelper.providerDisplayLabel(SlashCompletionHelper.effectiveProvider(peerTab))
                val stateLabel = SlashCompletionHelper.sessionStateLabel(peerTab.runState)
                val relLabel = if (team.directPeers.contains(peerCode)) "直接协作" else "同组会话"
                val headline = if (liveAlias.isNotEmpty()) "@$liveAlias · $peerCode · $peerTitle" else "$peerCode · $peerTitle"
                ThemeHelper.SheetAction(
                    title = headline,
                    subtitle = "$provLabel · $stateLabel · $relLabel · 点击直达对话"
                ) {
                    startActivity(
                        Intent(this, ChatActivity::class.java).apply {
                            putExtra(ChatActivity.EXTRA_HOST_ID, curHostId)
                            putExtra(ChatActivity.EXTRA_CONV_ID, peerTab.conversationId)
                            putExtra(ChatActivity.EXTRA_WT_PID, peerTab.wtPid)
                            putExtra(ChatActivity.EXTRA_TITLE, peerTab.title)
                            putExtra(ChatActivity.EXTRA_CWD, peerTab.cwd)
                            if (peerTab.runState == SessionStateHelper.STATE_NEEDS_REVIEW) {
                                putExtra(ChatActivity.EXTRA_FOCUS_REVIEW, true)
                            }
                        }
                    )
                }
            }
        }
        if (options.isEmpty()) {
            Toast.makeText(this, "当前协同组暂无其他在线会话", Toast.LENGTH_SHORT).show()
            return
        }
        ThemeHelper.showActionSheet(
            context = this,
            title = "协同组（${team.memberCount} 会话）",
            subtitle = "独立协同分组，互不干扰其他并行会话组",
            options = options
        )
    }

    private fun pinOverrideKey(conversationId: String, wtPid: Long): String {
        val cid = conversationId.trim()
        return if (cid.isNotEmpty()) "c:$cid" else "p:$wtPid"
    }

    private fun applyPinOverrides(payload: ConversationsPayload): ConversationsPayload {
        if (pendingPinOverrides.isEmpty()) return payload
        val newTabs = payload.tabs.map { t ->
            val keyC = if (t.conversationId.isNotBlank()) "c:${t.conversationId.trim()}" else ""
            val keyP = if (t.wtPid > 0L) "p:${t.wtPid}" else ""
            val ov = (if (keyC.isNotEmpty()) pendingPinOverrides[keyC] else null)
                ?: (if (keyP.isNotEmpty()) pendingPinOverrides[keyP] else null)
            if (ov != null) t.copy(pinned = ov.pinned, pinnedAt = ov.pinnedAt) else t
        }
        val newConvs = payload.conversations.map { c ->
            val keyC = if (c.conversationId.isNotBlank()) "c:${c.conversationId.trim()}" else ""
            val ov = if (keyC.isNotEmpty()) pendingPinOverrides[keyC] else null
            if (ov != null) c.copy(pinned = ov.pinned, pinnedAt = ov.pinnedAt) else c
        }
        return payload.copy(tabs = newTabs, conversations = newConvs)
    }

    private fun applyPinStateToPayload(
        payload: ConversationsPayload,
        conversationId: String,
        wtPid: Long,
        pinned: Boolean,
        pinnedAt: Long
    ): ConversationsPayload {
        val cid = conversationId.trim()
        return payload.copy(
            tabs = payload.tabs.map { t ->
                val match = if (cid.isNotEmpty()) {
                    t.conversationId == cid
                } else {
                    wtPid > 0L && t.wtPid == wtPid
                }
                if (match) t.copy(pinned = pinned, pinnedAt = pinnedAt) else t
            },
            conversations = payload.conversations.map { c ->
                if (cid.isNotEmpty() && c.conversationId == cid) {
                    c.copy(pinned = pinned, pinnedAt = pinnedAt)
                } else c
            }
        )
    }

    private fun toggleSessionPin(
        conversationId: String,
        wtPid: Long,
        targetPinned: Boolean,
        displayTitle: String,
        unhideOnPin: Boolean = false
    ) {
        val app = AgyChatApp.instance
        val reqHostId = app.getActiveHostId()
        val reqEpoch = app.currentHostEpoch()
        if (reqHostId.isBlank()) return
        adapter.closeOpenSwipe(animate = false)

        val cid = conversationId.trim()
        val opKey = pinOverrideKey(cid, wtPid)
        val existingOp = pendingPinOverrides[opKey]
        val prevHidden = existingOp?.prevHidden
            ?: (cid.isNotEmpty() && cid in ChatSessionStore.getHiddenHistoryIds(reqHostId))
        val prevExpanded = existingOp?.prevExpanded
            ?: (cid.isNotEmpty() && cid in expandedHistoryIds)
        val didUnhide = (existingOp?.unhidOnOp == true) || (unhideOnPin && targetPinned && cid.isNotEmpty() && prevHidden)
        val didUnexpand = (existingOp?.unexpandedOnOp == true) || (targetPinned && cid.isNotEmpty() && prevExpanded)
        val (prevPinned, prevPinnedAt) = when {
            existingOp != null -> existingOp.prevPinned to existingOp.prevPinnedAt
            else -> {
                val cur = latestPayload
                val matchedTab = cur?.tabs?.firstOrNull {
                    if (cid.isNotEmpty()) it.conversationId == cid else (wtPid > 0L && it.wtPid == wtPid)
                }
                val matchedConv = if (cid.isNotEmpty()) cur?.conversations?.firstOrNull { it.conversationId == cid } else null
                when {
                    matchedTab != null -> matchedTab.pinned to matchedTab.pinnedAt
                    matchedConv != null -> matchedConv.pinned to matchedConv.pinnedAt
                    else -> (!targetPinned) to 0L
                }
            }
        }
        val mySeq = ++pinOpSeq
        val optimisticTs = if (targetPinned) System.currentTimeMillis() else 0L
        latestPinOpSeqByKey[opKey] = mySeq
        pendingPinOverrides[opKey] = PendingPinOp(
            seq = mySeq,
            pinned = targetPinned,
            pinnedAt = optimisticTs,
            prevPinned = prevPinned,
            prevPinnedAt = prevPinnedAt,
            prevHidden = prevHidden,
            prevExpanded = prevExpanded,
            unhidOnOp = didUnhide,
            unexpandedOnOp = didUnexpand
        )
        if (targetPinned && cid.isNotEmpty()) {
            expandedHistoryIds.remove(cid)
            if (unhideOnPin && prevHidden) {
                ChatSessionStore.unhideHistoryConversation(reqHostId, cid)
            }
        }
        latestPayload?.let { cur ->
            val optimistic = applyPinOverrides(cur)
            ChatSessionStore.putCachedConversations(reqHostId, optimistic)
            renderPayload(optimistic)
        }

        val reqTag = HostTag(reqHostId, reqEpoch)
        scope.launch {
            try {
                val (confirmedPinned, confirmedAt) = withContext(Dispatchers.IO) {
                    app.api.setSessionPinned(
                        conversationId = cid,
                        wtPid = wtPid,
                        pinned = targetPinned,
                        hostTag = reqTag
                    )
                }
                if (isFinishing || isDestroyed ||
                    app.currentHostEpoch() != reqEpoch ||
                    app.getActiveHostId() != reqHostId
                ) {
                    return@launch
                }
                if (latestPinOpSeqByKey[opKey] != mySeq) {
                    // A newer pin toggle for this same session superseded this in-flight request.
                    return@launch
                }
                pendingPinOverrides.remove(opKey)
                latestPayload?.let { cur ->
                    val synced = applyPinStateToPayload(cur, cid, wtPid, confirmedPinned, confirmedAt)
                    ChatSessionStore.putCachedConversations(reqHostId, synced)
                    renderPayload(synced)
                }
                val shortName = displayTitle.take(18)
                val msg = if (confirmedPinned) "已置顶「$shortName」" else "已取消置顶「$shortName」"
                Toast.makeText(this@MainActivity, msg, Toast.LENGTH_SHORT).show()
                loadConversations(showErrors = false, force = true)
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (t is HostSwitchingException) return@launch
                if (app.currentHostEpoch() != reqEpoch || app.getActiveHostId() != reqHostId) return@launch
                if (latestPinOpSeqByKey[opKey] != mySeq) {
                    return@launch
                }
                pendingPinOverrides.remove(opKey)
                if (cid.isNotEmpty()) {
                    if (didUnhide) {
                        ChatSessionStore.hideHistoryConversation(reqHostId, cid)
                    }
                    if (didUnexpand) {
                        expandedHistoryIds.add(cid)
                    }
                }
                val revertedPayload = latestPayload?.let { cur ->
                    applyPinStateToPayload(cur, cid, wtPid, prevPinned, prevPinnedAt).also { reverted ->
                        ChatSessionStore.putCachedConversations(reqHostId, reverted)
                    }
                }
                val errMsg = t.message.orEmpty()
                val friendly = if (errMsg.contains("HTTP 404") || errMsg.contains("HTTP 405")) {
                    "当前电脑端版本暂不支持置顶，请先升级服务端"
                } else {
                    "置顶操作失败: ${errMsg.ifBlank { "网络异常" }}"
                }
                if (!isFinishing && !isDestroyed) {
                    revertedPayload?.let { renderPayload(it) }
                    Toast.makeText(this@MainActivity, friendly, Toast.LENGTH_LONG).show()
                    loadConversations(showErrors = false)
                }
            }
        }
    }

    private fun confirmCloseTab(tab: AgyTabSummary) {
        if (UiFormatHelper.isAStudioSession(tab.provider, tab.conversationId, tab.wtPid)) {
            Toast.makeText(this, "AStudio 远程会话无本地终端标签可关闭", Toast.LENGTH_SHORT).show()
            return
        }
        val app = AgyChatApp.instance
        val reqTag = app.currentHostTag()
        ThemeHelper.showConfirmSheet(
            context = this,
            title = "关闭电脑终端标签？",
            message = "确定要关闭「${tab.title.ifBlank { "PID ${tab.wtPid}" }}」吗？\n历史对话记录仍会保留，之后可随时恢复。",
            positiveText = "关闭标签",
            isDangerous = true,
            onPositive = {
                scope.launch {
                    try {
                        withContext(Dispatchers.IO) {
                            app.api.closeTab(tab.wtPid, hostTag = reqTag)
                        }
                        if (app.currentHostEpoch() != reqTag.epoch) return@launch
                        Toast.makeText(this@MainActivity, "已关闭标签 PID=${tab.wtPid}", Toast.LENGTH_SHORT).show()
                        loadConversations(showErrors = false)
                    } catch (t: Throwable) {
                        if (t is HostSwitchingException) return@launch
                        Toast.makeText(this@MainActivity, "关闭失败: ${t.message}", Toast.LENGTH_LONG).show()
                    }
                }
            }
        )
    }

    private fun resolveAppVersion() {
        try {
            val pi = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                packageManager.getPackageInfo(packageName, PackageManager.PackageInfoFlags.of(0))
            } else {
                @Suppress("DEPRECATION")
                packageManager.getPackageInfo(packageName, 0)
            }
            val name = pi.versionName ?: BuildConfig.VERSION_NAME
            val code = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) pi.longVersionCode else {
                @Suppress("DEPRECATION")
                pi.versionCode.toLong()
            }
            appVersionLabel = "v$name"
            appVersionFull = "iFlyTerm v$name (Build $code)"
        } catch (_: Throwable) {
            val fallbackVer = BuildConfig.VERSION_NAME.ifBlank { "0.6.0" }
            appVersionLabel = "v$fallbackVer"
            appVersionFull = "iFlyTerm v$fallbackVer"
        }
    }

    override fun onResume() {
        super.onResume()
        isActivityResumed = true
        if (pausedAtElapsedMs > 0L) {
            val pausedDelta = (android.os.SystemClock.elapsedRealtime() - pausedAtElapsedMs).coerceAtLeast(0L)
            pausedAtElapsedMs = 0L
            // Shift connection-attempt timers forward by background duration only while still connecting,
            // so returning from lockscreen never triggers a false timeout and returning from permission/QR
            // dialogs never washes a confirmed CONNECT_ERROR back into the skeleton.
            if (!lastLoadedOk && currentContentMode != HomeContentMode.CONNECT_ERROR) {
                if (connectAttemptStartedAtMs > 0L) connectAttemptStartedAtMs += pausedDelta
                if (runningSinceMs > 0L) runningSinceMs += pausedDelta
                if (tunnelErrorSinceMs > 0L) tunnelErrorSinceMs += pausedDelta
                if (stoppedSinceMs > 0L) stoppedSinceMs += pausedDelta
            } else if (lastLoadedOk) {
                if (reconnectingSinceMs > 0L) reconnectingSinceMs += pausedDelta
                if (tunnelErrorSinceMs > 0L) tunnelErrorSinceMs += pausedDelta
                if (stoppedSinceMs > 0L) stoppedSinceMs += pausedDelta
            }
        }
        binding.swipeRefresh.isEnabled = true
        updateHostHeaderUi()
        val app = AgyChatApp.instance
        app.pokeNetworkAsync()
        val latest = ChatSessionStore.getCachedConversations(app.getActiveHostId()) ?: latestPayload
        if (latest != null) {
            renderPayload(latest)
        } else {
            updateRoundtableBanner()
        }
        startPolling()
        syncListBadgeTicker()
    }

    override fun onPause() {
        captureSkeletonBlueprintNow(AgyChatApp.instance.getActiveHostId())
        super.onPause()
        isActivityResumed = false
        pausedAtElapsedMs = android.os.SystemClock.elapsedRealtime()
        addMenuPopup?.dismiss()
        addMenuPopup = null
        pollJob?.cancel()
        badgeTickerJob?.cancel()
        badgeTickerJob = null
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (hasFocus && pendingAutoErrorDedupKey.isNotEmpty()) {
            val key = pendingAutoErrorDedupKey
            if (!lastLoadedOk && currentContentMode == HomeContentMode.CONNECT_ERROR) {
                maybeAutoShowErrorSheet(key)
            } else {
                pendingAutoErrorDedupKey = ""
            }
        }
    }

    private fun syncListBadgeTicker() {
        val hasDynamic = isActivityResumed && adapter.hasActiveDynamicBadges()
        if (hasDynamic) {
            if (badgeTickerJob?.isActive == true) return
            badgeTickerJob = scope.launch {
                while (isActive) {
                    delay(1000L)
                    if (!isActivityResumed) break
                    adapter.refreshVisibleBadgeTimers()
                }
            }
        } else {
            badgeTickerJob?.cancel()
            badgeTickerJob = null
        }
    }

    override fun onDestroy() {
        skeletonFadeSeq++
        isSkeletonFadingOut = false
        pendingSkeletonCaptureRunnable?.let { binding.rvConversations.removeCallbacks(it) }
        pendingSkeletonCaptureRunnable = null
        pendingSkeletonFadeRunnable?.let { binding.rvConversations.removeCallbacks(it) }
        pendingSkeletonFadeRunnable = null
        binding.layoutColdStartSkeleton.animate().cancel()
        addMenuPopup?.dismiss()
        addMenuPopup = null
        networkStatusSheet?.dismiss()
        networkStatusSheet = null
        hostManagerSheet?.dismiss()
        hostManagerSheet = null
        hostEditorSheet?.dismiss()
        hostEditorSheet = null
        activeRoleSheet?.dismiss()
        activeRoleSheet = null
        activeRoleOverflowSheet?.dismiss()
        activeRoleOverflowSheet = null
        activeAliasSheet?.dismiss()
        activeAliasSheet = null
        RoundtableV2Logic.unregisterEventListener(roundtableEventListener)
        AgyChatApp.instance.removeRoleFilterBarVisibilityListener(roleFilterBarVisibilityListener)
        AgyChatApp.instance.removeHostSwitchListener(hostSwitchListener)
        super.onDestroy()
        scope.cancel()
    }

    private fun openRawTerminal() {
        val app = AgyChatApp.instance
        startActivity(
            Intent(this, TerminalActivity::class.java).apply {
                putExtra(TerminalActivity.EXTRA_HOST_ID, app.getActiveHostId())
                putExtra(TerminalActivity.EXTRA_TITLE, "${app.getActiveHostName()} · 实时终端")
            }
        )
    }

    private fun showAddPopoverMenu(anchor: View) {
        if (isFinishing || isDestroyed || !anchor.isAttachedToWindow) return
        addMenuPopup?.dismiss()
        val dp = resources.displayMetrics.density
        val margin = (12 * dp).toInt()
        val rootW = anchor.rootView.width.takeIf { it > 0 } ?: resources.displayMetrics.widthPixels
        val popupW = (220 * dp).toInt().coerceAtMost((rootW - margin * 2).coerceAtLeast((136 * dp).toInt()))

        val container = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_popover_menu)
            outlineProvider = android.view.ViewOutlineProvider.BACKGROUND
            clipToOutline = true
            setPadding(0, (6 * dp).toInt(), 0, (6 * dp).toInt())
        }

        data class PopItem(val iconRes: Int, val label: String, val onClick: () -> Unit)
        val items = listOf(
            PopItem(R.drawable.ic_chat_new, "新建对话") { showNewChatDialog() },
            PopItem(R.drawable.ic_terminal, "打开实时终端") { openRawTerminal() },
            PopItem(R.drawable.ic_qr_scan, "扫一扫（配对 / 网页登录）") { launchQrScanner() },
            PopItem(R.drawable.ic_host_pc, "官方中转名额管理") { RelayAccountHelper.showRelayQuotaManagementDialog(this) }
        )

        val popup = PopupWindow(
            container,
            popupW,
            ViewGroup.LayoutParams.WRAP_CONTENT,
            true
        ).apply {
            isOutsideTouchable = true
            elevation = 12f * dp
            setBackgroundDrawable(ContextCompat.getDrawable(this@MainActivity, R.drawable.bg_popover_menu))
        }

        items.forEachIndexed { idx, item ->
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                val outVal = android.util.TypedValue()
                theme.resolveAttribute(android.R.attr.selectableItemBackground, outVal, true)
                setBackgroundResource(outVal.resourceId)
                setPadding((15 * dp).toInt(), (11 * dp).toInt(), (15 * dp).toInt(), (11 * dp).toInt())
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    popup.dismiss()
                    item.onClick()
                }
            }
            val iv = ImageView(this).apply {
                setImageResource(item.iconRes)
                setColorFilter(ContextCompat.getColor(this@MainActivity, R.color.icon_primary))
            }
            val tv = TextView(this).apply {
                text = item.label
                textSize = 14f
                setTextColor(ContextCompat.getColor(this@MainActivity, R.color.text_primary))
            }
            row.addView(iv, LinearLayout.LayoutParams((19 * dp).toInt(), (19 * dp).toInt()).apply {
                marginEnd = (12 * dp).toInt()
            })
            row.addView(tv, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            container.addView(row, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

            if (idx < items.lastIndex) {
                val divider = View(this).apply {
                    setBackgroundColor(ContextCompat.getColor(this@MainActivity, R.color.border_subtle))
                    alpha = 0.55f
                }
                container.addView(
                    divider,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (0.6f * dp).toInt().coerceAtLeast(1)).apply {
                        marginStart = (46 * dp).toInt()
                        marginEnd = (12 * dp).toInt()
                    }
                )
            }
        }

        popup.setOnDismissListener {
            if (addMenuPopup === popup) addMenuPopup = null
        }
        addMenuPopup = popup

        // Window-relative positioning safe across RTL, split-screen, and narrow windows
        val loc = IntArray(2)
        anchor.getLocationInWindow(loc)
        val isRtl = anchor.layoutDirection == View.LAYOUT_DIRECTION_RTL
        val desiredLeft = if (isRtl) margin else (rootW - margin - popupW).coerceAtLeast(margin)
        popup.showAsDropDown(anchor, desiredLeft - loc[0], (6 * dp).toInt(), Gravity.TOP or Gravity.LEFT)
    }

    private fun showNetworkStatusSheet(fromError: Boolean = false) {
        if (isFinishing || isDestroyed) return
        networkStatusSheet?.dismiss()
        val app = AgyChatApp.instance
        val active = app.getActiveHost()
        if (active == null) {
            showHostManagerSheet()
            return
        }
        networkStatusSheet = ConnectionStatusSheetHelper.show(
            activity = this,
            scope = scope,
            active = active,
            fromError = fromError,
            lastLoadedOk = lastLoadedOk,
            lastFetchError = lastFetchError,
            lastFetchRttMs = lastFetchRttMs,
            formatRelayTransportSubtitle = ::formatRelayTransportSubtitle,
            onP2PModeChanged = {
                refreshStatusUi()
                binding.root.postDelayed({
                    if (!isFinishing && !isDestroyed && app.getActiveHostId() == active.id) {
                        refreshStatusUi()
                    }
                }, 350L)
            },
            onOpenHostSettings = { showHostEditorSheet(active) },
            onReconnect = { retryConnection(showToastOnError = true) },
            onScanRepair = { launchQrScanner() },
            onOpenDiagLog = { startActivity(Intent(this@MainActivity, DiagLogActivity::class.java)) },
            onOpenHostManager = { showHostManagerSheet() },
            onSheetDismissed = { dismissed ->
                if (networkStatusSheet === dismissed) networkStatusSheet = null
            }
        )
    }

    private fun resetConnectionTracking(clearFetchError: Boolean = true) {
        directRetryJob?.cancel()
        directRetryJob = null
        if (clearFetchError) {
            lastFetchError = ""
        }
        connectAttemptStartedAtMs = android.os.SystemClock.elapsedRealtime()
        reconnectingSinceMs = 0L
        runningSinceMs = 0L
        tunnelErrorSinceMs = 0L
        stoppedSinceMs = 0L
        stoppedPokeSentForEpoch = -1L
        directFailCount = 0
        lastFetchDurationMs = 0L
        autoErrorSheetShownKey = ""
        pendingAutoErrorDedupKey = ""
    }

    private fun retryConnection(showToastOnError: Boolean) {
        resetConnectionTracking(clearFetchError = true)
        AgyChatApp.instance.pokeNetworkAsync()
        val ready = refreshStatusUi()
        if (ready) {
            loadConversations(showErrors = showToastOnError, force = true)
        } else {
            binding.swipeRefresh.isRefreshing = false
        }
    }

    private fun isDeterministicHttpError(err: String): Boolean {
        val t = err.trim()
        return t.startsWith("HTTP 401") || t.startsWith("HTTP 403") || t.startsWith("HTTP 404")
    }

    private fun maybeAutoShowErrorSheet(dedupKey: String) {
        if (dedupKey.isBlank() || lastLoadedOk) return
        if (autoErrorSheetShownKey == dedupKey) return
        if (!isActivityResumed || isFinishing || isDestroyed) {
            pendingAutoErrorDedupKey = dedupKey
            return
        }
        val hasFocus = window?.decorView?.hasWindowFocus() == true
        val anySheetShowing = networkStatusSheet?.isShowing == true ||
            hostManagerSheet?.isShowing == true ||
            hostEditorSheet?.isShowing == true ||
            activeRoleSheet?.isShowing == true ||
            activeAliasSheet?.isShowing == true
        if (!hasFocus || isQrScanInFlight || anySheetShowing) {
            pendingAutoErrorDedupKey = dedupKey
            return
        }
        pendingAutoErrorDedupKey = ""
        autoErrorSheetShownKey = dedupKey
        showNetworkStatusSheet(fromError = true)
    }

    private fun getOrLoadSkeletonBlueprint(hostId: String): SkeletonBlueprint? {
        val cleanId = hostId.trim()
        if (cleanId.isEmpty()) return null
        if (skeletonBlueprintCache.containsKey(cleanId)) {
            return skeletonBlueprintCache[cleanId]
        }
        val loaded = ColdStartSkeletonStore.load(this, cleanId)
        skeletonBlueprintCache[cleanId] = loaded
        return loaded
    }

    private fun clearSkeletonBlueprint(hostId: String) {
        val cleanId = hostId.trim()
        if (cleanId.isEmpty()) return
        skeletonBlueprintCache[cleanId] = null
        ColdStartSkeletonStore.clear(this, cleanId)
        if (AgyChatApp.instance.getActiveHostId() == cleanId) {
            binding.viewColdStartSkeleton.setBlueprint(null)
        }
    }

    private fun scheduleSkeletonBlueprintCapture(hostId: String) {
        val cleanId = hostId.trim()
        if (cleanId.isEmpty()) return
        pendingSkeletonCaptureRunnable?.let { binding.rvConversations.removeCallbacks(it) }
        val r = Runnable {
            pendingSkeletonCaptureRunnable = null
            if (!isFinishing && !isDestroyed) {
                captureSkeletonBlueprintNow(cleanId)
            }
        }
        pendingSkeletonCaptureRunnable = r
        binding.rvConversations.post(r)
    }

    private fun captureSkeletonBlueprintNow(hostId: String) {
        val cleanId = hostId.trim()
        if (cleanId.isEmpty()) return
        if (cleanId != AgyChatApp.instance.getActiveHostId()) return
        if (currentContentMode != HomeContentMode.LIST || !hasLiveLoaded || searchQuery.isNotBlank()) return
        val bp = adapter.captureTopSkeletonBlueprint(binding.rvConversations) ?: return
        val existing = getOrLoadSkeletonBlueprint(cleanId)
        if (existing == bp) return
        skeletonBlueprintCache[cleanId] = bp
        ColdStartSkeletonStore.save(this, cleanId, bp)
    }

    private fun renderHomeContentMode(
        mode: HomeContentMode,
        title: String = "",
        subtitle: String = "",
        visualType: EmptyVisualType = EmptyVisualType.ICON,
        iconRes: Int = R.drawable.ic_host_pc,
        iconTintRes: Int = R.color.accent_blue,
        signalState: NetworkSignalState = NetworkSignalState.ERROR,
        signalBadge: String = "",
        primaryText: String = "",
        onPrimary: (() -> Unit)? = null,
        secondaryText: String = "",
        onSecondary: (() -> Unit)? = null,
        tertiaryText: String = "",
        onTertiary: (() -> Unit)? = null,
        skeletonHint: String = ""
    ) {
        val prevMode = currentContentMode
        currentContentMode = mode
        val showSearch = mode != HomeContentMode.WELCOME_SETUP && mode != HomeContentMode.PAIRING
        binding.barSearch.visibility = if (showSearch) View.VISIBLE else View.GONE
        if (mode != HomeContentMode.LIST &&
            mode != HomeContentMode.EMPTY_SEARCH &&
            mode != HomeContentMode.SEARCHING_REMOTE
        ) {
            binding.barAttentionSummary.visibility = View.GONE
            binding.barRoundtableBanner.visibility = View.GONE
            lastRoundtableBannerSig = ""
        }

        when (mode) {
            HomeContentMode.LIST -> {
                binding.scrollEmptyState.visibility = View.GONE
                binding.rvConversations.visibility = View.VISIBLE
                val shouldCrossFade = prevMode == HomeContentMode.SKELETON_LOADING &&
                    binding.layoutColdStartSkeleton.visibility == View.VISIBLE &&
                    areSystemAnimatorsEnabled(this)
                if (shouldCrossFade) {
                    val seq = ++skeletonFadeSeq
                    isSkeletonFadingOut = true
                    pendingSkeletonFadeRunnable?.let { binding.rvConversations.removeCallbacks(it) }
                    binding.layoutColdStartSkeleton.animate().cancel()
                    // Wait one frame so RecyclerView lays out real items directly beneath the skeleton.
                    val fadeRunnable = Runnable {
                        pendingSkeletonFadeRunnable = null
                        if (isFinishing || isDestroyed || seq != skeletonFadeSeq || currentContentMode != HomeContentMode.LIST) {
                            return@Runnable
                        }
                        binding.layoutColdStartSkeleton.animate()
                            .alpha(0f)
                            .setDuration(160L)
                            .withEndAction {
                                if (!isFinishing && !isDestroyed && seq == skeletonFadeSeq && currentContentMode == HomeContentMode.LIST) {
                                    isSkeletonFadingOut = false
                                    binding.layoutColdStartSkeleton.visibility = View.GONE
                                    binding.layoutColdStartSkeleton.alpha = 1f
                                }
                            }
                            .start()
                    }
                    pendingSkeletonFadeRunnable = fadeRunnable
                    binding.rvConversations.post(fadeRunnable)
                } else if (prevMode == HomeContentMode.LIST && isSkeletonFadingOut &&
                    binding.layoutColdStartSkeleton.visibility == View.VISIBLE
                ) {
                    // Let the active 160ms cross-fade finish instead of snapping it off on a follow-up renderPayload.
                } else {
                    skeletonFadeSeq++
                    isSkeletonFadingOut = false
                    pendingSkeletonFadeRunnable?.let { binding.rvConversations.removeCallbacks(it) }
                    pendingSkeletonFadeRunnable = null
                    binding.layoutColdStartSkeleton.animate().cancel()
                    binding.layoutColdStartSkeleton.visibility = View.GONE
                    binding.layoutColdStartSkeleton.alpha = 1f
                }
            }
            HomeContentMode.SKELETON_LOADING -> {
                skeletonFadeSeq++
                isSkeletonFadingOut = false
                pendingSkeletonFadeRunnable?.let { binding.rvConversations.removeCallbacks(it) }
                pendingSkeletonFadeRunnable = null
                binding.layoutColdStartSkeleton.animate().cancel()
                binding.layoutColdStartSkeleton.alpha = 1f
                binding.rvConversations.visibility = View.GONE
                binding.scrollEmptyState.visibility = View.GONE
                val bp = getOrLoadSkeletonBlueprint(AgyChatApp.instance.getActiveHostId())
                binding.viewColdStartSkeleton.setBlueprint(bp)
                if (bp != null) {
                    // Blueprint aligns directly with rvConversations top (4dp); omit top hint bar so cards never jump.
                    binding.tvSkeletonHint.visibility = View.GONE
                } else {
                    binding.tvSkeletonHint.visibility = View.VISIBLE
                    binding.tvSkeletonHint.text = skeletonHint.ifBlank { "正在连接电脑…" }
                }
                binding.layoutColdStartSkeleton.visibility = View.VISIBLE
            }
            else -> {
                skeletonFadeSeq++
                isSkeletonFadingOut = false
                pendingSkeletonFadeRunnable?.let { binding.rvConversations.removeCallbacks(it) }
                pendingSkeletonFadeRunnable = null
                binding.layoutColdStartSkeleton.animate().cancel()
                binding.layoutColdStartSkeleton.alpha = 1f
                binding.rvConversations.visibility = View.GONE
                binding.layoutColdStartSkeleton.visibility = View.GONE
                binding.scrollEmptyState.visibility = View.VISIBLE
                when (visualType) {
                    EmptyVisualType.ICON -> {
                        binding.ivEmptyIcon.visibility = View.VISIBLE
                        binding.signalEmptyIcon.visibility = View.GONE
                        binding.pbEmptyLoading.visibility = View.GONE
                        binding.ivEmptyIcon.setImageResource(iconRes)
                        binding.ivEmptyIcon.imageTintList = ContextCompat.getColorStateList(this, iconTintRes)
                    }
                    EmptyVisualType.SIGNAL -> {
                        binding.ivEmptyIcon.visibility = View.GONE
                        binding.signalEmptyIcon.visibility = View.VISIBLE
                        binding.pbEmptyLoading.visibility = View.GONE
                        binding.signalEmptyIcon.setNetworkState(signalState, signalBadge, title)
                    }
                    EmptyVisualType.PROGRESS -> {
                        binding.ivEmptyIcon.visibility = View.GONE
                        binding.signalEmptyIcon.visibility = View.GONE
                        binding.pbEmptyLoading.visibility = View.VISIBLE
                    }
                }
                binding.tvEmptyTitle.text = title
                if (subtitle.isNotBlank()) {
                    binding.tvEmptySubtitle.visibility = View.VISIBLE
                    binding.tvEmptySubtitle.text = subtitle
                } else {
                    binding.tvEmptySubtitle.visibility = View.GONE
                }
                val hasPrimary = primaryText.isNotBlank() && onPrimary != null
                val hasSecondary = secondaryText.isNotBlank() && onSecondary != null
                binding.llEmptyActions.visibility = if (hasPrimary || hasSecondary) View.VISIBLE else View.GONE
                if (hasPrimary) {
                    binding.btnEmptyPrimary.visibility = View.VISIBLE
                    binding.btnEmptyPrimary.isEnabled = true
                    binding.btnEmptyPrimary.text = primaryText
                    binding.btnEmptyPrimary.setOnClickListener { onPrimary?.invoke() }
                } else {
                    binding.btnEmptyPrimary.visibility = View.GONE
                    binding.btnEmptyPrimary.setOnClickListener(null)
                }
                if (hasSecondary) {
                    binding.btnEmptySecondary.visibility = View.VISIBLE
                    binding.btnEmptySecondary.text = secondaryText
                    binding.btnEmptySecondary.setOnClickListener { onSecondary?.invoke() }
                    val lp = binding.btnEmptySecondary.layoutParams as? LinearLayout.LayoutParams
                    if (lp != null) {
                        lp.marginStart = if (hasPrimary) (10 * resources.displayMetrics.density).toInt() else 0
                        binding.btnEmptySecondary.layoutParams = lp
                    }
                } else {
                    binding.btnEmptySecondary.visibility = View.GONE
                    binding.btnEmptySecondary.setOnClickListener(null)
                }
                if (tertiaryText.isNotBlank() && onTertiary != null) {
                    binding.btnEmptyTertiary.visibility = View.VISIBLE
                    binding.btnEmptyTertiary.text = tertiaryText
                    binding.btnEmptyTertiary.setOnClickListener { onTertiary.invoke() }
                } else {
                    binding.btnEmptyTertiary.visibility = View.GONE
                    binding.btnEmptyTertiary.setOnClickListener(null)
                }
            }
        }
    }

    private fun renderConnectErrorEmptyState(hostName: String, badge: String, detail: String) {
        val pcLabel = hostName.ifBlank { "电脑" }
        renderHomeContentMode(
            mode = HomeContentMode.CONNECT_ERROR,
            title = "无法连接到「$pcLabel」",
            subtitle = detail.ifBlank { "请检查网络状态或电脑端服务是否运行，也可点击连接配置修改参数。" },
            visualType = EmptyVisualType.SIGNAL,
            signalState = NetworkSignalState.ERROR,
            signalBadge = badge,
            primaryText = "重试连接",
            onPrimary = { retryConnection(showToastOnError = true) },
            secondaryText = "连接配置",
            onSecondary = { showNetworkStatusSheet(fromError = true) },
            tertiaryText = "查看连接诊断日志",
            onTertiary = { startActivity(Intent(this, DiagLogActivity::class.java)) }
        )
    }

    private fun renderSkeletonConnecting(hostName: String) {
        val hint = if (hostName.isNotBlank()) "正在连接「$hostName」…" else "正在连接电脑…"
        renderHomeContentMode(
            mode = HomeContentMode.SKELETON_LOADING,
            skeletonHint = hint
        )
    }

    private fun startPolling() {
        pollJob?.cancel()
        pollJob = scope.launch {
            var tick = 0
            while (isActive) {
                val ready = refreshStatusUi()
                if (ready && (!lastLoadedOk || tick % 4 == 0)) {
                    loadConversations(showErrors = false)
                }
                tick++
                delay(1500)
            }
        }
    }

    private fun refreshStatusUi(): Boolean {
        val app = AgyChatApp.instance
        val nowMs = android.os.SystemClock.elapsedRealtime()
        if (connectAttemptStartedAtMs == 0L) {
            connectAttemptStartedAtMs = nowMs
        }
        val activeHostId = app.getActiveHostId()
        val activeEpoch = app.currentHostEpoch()
        val connectingSignal = if (lastLoadedOk) NetworkSignalState.RECONNECTING else NetworkSignalState.CONNECTING

        if (app.isPairingInProgress && !app.hasServerConfigured()) {
            updateTransportBoostBadge(null, null)
            setNetworkSignal(NetworkSignalState.CONNECTING, "", "配对中")
            binding.cardAuthBanner.visibility = View.GONE
            if (!lastLoadedOk) {
                renderHomeContentMode(
                    mode = HomeContentMode.PAIRING,
                    title = "正在完成 E2EE 公钥配对",
                    subtitle = "正在校验电脑指纹并交换设备公钥，中转服务器无法解密任何内容，请保持网络畅通。",
                    visualType = EmptyVisualType.PROGRESS
                )
            }
            return false
        }

        if (!app.hasServerConfigured()) {
            updateTransportBoostBadge(null, null)
            setNetworkSignal(NetworkSignalState.OFFLINE, "", "未添加主机")
            binding.cardAuthBanner.visibility = View.GONE
            if (!lastLoadedOk) {
                renderHomeContentMode(
                    mode = HomeContentMode.WELCOME_SETUP,
                    title = "连接你的电脑终端",
                    subtitle = "在 Windows / macOS / Linux 运行 iflyterm pair，扫码即可建立端到端加密通道并随时切机。",
                    visualType = EmptyVisualType.ICON,
                    iconRes = R.drawable.ic_host_pc,
                    iconTintRes = R.color.accent_blue,
                    primaryText = "扫码配对",
                    onPrimary = { launchQrScanner() },
                    secondaryText = "手动配置",
                    onSecondary = { showHostEditorSheet(null) }
                )
            }
            return false
        }

        val pcLabel = app.getActiveHostName()
        when (app.getConnectionMode()) {
            ConnectionMode.DIRECT -> {
                updateTransportBoostBadge(ConnectionMode.DIRECT, null)
                tunnelErrorSinceMs = 0L
                stoppedSinceMs = 0L
                binding.cardAuthBanner.visibility = View.GONE
                val directConfirmedFail = lastFetchError.isNotBlank() && (
                    lastLoadedOk ||
                        isDeterministicHttpError(lastFetchError) ||
                        directFailCount >= 2 ||
                        lastFetchDurationMs >= DIRECT_FAST_FAIL_THRESHOLD_MS
                    )
                val directSignal = when {
                    directConfirmedFail -> NetworkSignalState.ERROR
                    !lastLoadedOk -> NetworkSignalState.CONNECTING
                    else -> signalStateForRtt(lastFetchRttMs)
                }
                setNetworkSignal(directSignal, "LAN", "局域网直连 · ${signalDesc(directSignal, lastFetchRttMs)}")
                if (!lastLoadedOk) {
                    if (directConfirmedFail) {
                        val dedupKey = "$activeHostId|$activeEpoch|direct_error"
                        renderConnectErrorEmptyState(pcLabel, "LAN", lastFetchError)
                        maybeAutoShowErrorSheet(dedupKey)
                    } else {
                        renderSkeletonConnecting(pcLabel)
                    }
                }
                return true
            }

            ConnectionMode.RELAY -> {
                val st = app.getActiveTunnelStatus()
                updateTransportBoostBadge(ConnectionMode.RELAY, st)
                val isP2pActive = st.state == "running" &&
                    (st.transportPath == TsnetStatus.TRANSPORT_LAN_P2P ||
                        st.transportPath == TsnetStatus.TRANSPORT_WAN_P2P)
                val rtt = when {
                    isP2pActive && st.p2pRttMs > 0L -> st.p2pRttMs.coerceAtMost(Int.MAX_VALUE.toLong()).toInt()
                    st.rttMs > 0 -> st.rttMs
                    else -> lastFetchRttMs
                }
                return when (st.state) {
                    "running" -> {
                        tunnelErrorSinceMs = 0L
                        stoppedSinceMs = 0L
                        reconnectingSinceMs = 0L
                        if (runningSinceMs == 0L) runningSinceMs = nowMs
                        binding.cardAuthBanner.visibility = View.GONE
                        val elapsed = nowMs - connectAttemptStartedAtMs
                        val runningElapsed = nowMs - runningSinceMs
                        val timedOutWaiting = !lastLoadedOk && !isFetchingConversations &&
                            lastFetchError.isBlank() &&
                            elapsed >= CONNECT_TIMEOUT_GRACE_MS &&
                            runningElapsed >= RUNNING_FETCH_GRACE_MS
                        val sig = when {
                            lastFetchError.isNotBlank() || timedOutWaiting -> NetworkSignalState.ERROR
                            !lastLoadedOk -> NetworkSignalState.CONNECTING
                            else -> signalStateForRtt(rtt)
                        }
                        val pathPrefix = when (st.transportPath) {
                            TsnetStatus.TRANSPORT_LAN_P2P -> "局域网加速"
                            TsnetStatus.TRANSPORT_WAN_P2P -> "P2P 加速"
                            else -> "公网中转"
                        }
                        setNetworkSignal(sig, "", "$pathPrefix · ${signalDesc(sig, rtt)}")
                        if (!lastLoadedOk) {
                            if (lastFetchError.isNotBlank() || timedOutWaiting) {
                                val errDetail = lastFetchError.ifBlank { "隧道已就绪，但拉取「$pcLabel」会话超时" }
                                val dedupKey = "$activeHostId|$activeEpoch|relay_fetch_error"
                                renderConnectErrorEmptyState(pcLabel, "", errDetail)
                                maybeAutoShowErrorSheet(dedupKey)
                            } else {
                                renderSkeletonConnecting(pcLabel)
                            }
                        }
                        true
                    }
                    "revoked" -> {
                        tunnelErrorSinceMs = 0L
                        stoppedSinceMs = 0L
                        runningSinceMs = 0L
                        reconnectingSinceMs = 0L
                        setNetworkSignal(NetworkSignalState.ERROR, "", "设备已吊销")
                        DiagLogStore.recordFailureSnapshot(this, "relay_device_revoked")
                        val desc = st.lastError.ifBlank {
                            "该手机证书已从该主机授权列表移除。请在电脑重新运行 iflyterm pair --relay 并扫码重新配对。"
                        }
                        if (lastLoadedOk) {
                            binding.cardAuthBanner.visibility = View.VISIBLE
                            binding.tvAuthTitle.text = "此设备已被「$pcLabel」吊销"
                            binding.tvAuthDesc.text = desc
                            binding.btnOpenAuthUrl.visibility = View.GONE
                            binding.btnOpenAuthUrl.isEnabled = false
                            binding.btnOpenAuthUrl.setOnClickListener(null)
                        } else {
                            binding.cardAuthBanner.visibility = View.GONE
                            renderHomeContentMode(
                                mode = HomeContentMode.AUTH_REQUIRED,
                                title = "此设备已被「$pcLabel」吊销",
                                subtitle = desc,
                                visualType = EmptyVisualType.ICON,
                                iconRes = R.drawable.ic_lock_secret,
                                iconTintRes = R.color.status_red,
                                primaryText = "扫码重新配对",
                                onPrimary = { launchQrScanner() },
                                secondaryText = "连接设置",
                                onSecondary = { showHostEditorSheet(app.getActiveHost()) },
                                tertiaryText = "切换主机",
                                onTertiary = { showHostManagerSheet() }
                            )
                        }
                        false
                    }
                    "token_expired" -> {
                        tunnelErrorSinceMs = 0L
                        stoppedSinceMs = 0L
                        runningSinceMs = 0L
                        reconnectingSinceMs = 0L
                        setNetworkSignal(NetworkSignalState.ERROR, "", "通行证已过期")
                        DiagLogStore.recordFailureSnapshot(this, "relay_token_expired")
                        val desc = st.lastError.ifBlank {
                            "当前账号的中转通行证已过期，点击下方按钮一键刷新、重新登录或兑换邀请码恢复连接。"
                        }
                        if (lastLoadedOk) {
                            binding.cardAuthBanner.visibility = View.VISIBLE
                            binding.tvAuthTitle.text = "官方中转通行证已过期"
                            binding.tvAuthDesc.text = desc
                            binding.btnOpenAuthUrl.visibility = View.VISIBLE
                            binding.btnOpenAuthUrl.isEnabled = true
                            binding.btnOpenAuthUrl.text = "管理 / 刷新通行证"
                            binding.btnOpenAuthUrl.setOnClickListener {
                                RelayAccountHelper.showRelayQuotaManagementDialog(this)
                            }
                        } else {
                            binding.cardAuthBanner.visibility = View.GONE
                            renderHomeContentMode(
                                mode = HomeContentMode.AUTH_REQUIRED,
                                title = "官方中转通行证已过期",
                                subtitle = desc,
                                visualType = EmptyVisualType.ICON,
                                iconRes = R.drawable.ic_lock_secret,
                                iconTintRes = R.color.status_red,
                                primaryText = "管理 / 刷新通行证",
                                onPrimary = { RelayAccountHelper.showRelayQuotaManagementDialog(this) },
                                secondaryText = "切换主机",
                                onSecondary = { showHostManagerSheet() },
                                tertiaryText = "连接设置",
                                onTertiary = { showHostEditorSheet(app.getActiveHost()) }
                            )
                        }
                        false
                    }
                    "not_bound", "unbound" -> {
                        tunnelErrorSinceMs = 0L
                        stoppedSinceMs = 0L
                        runningSinceMs = 0L
                        reconnectingSinceMs = 0L
                        setNetworkSignal(NetworkSignalState.ERROR, "", "主机已解绑")
                        DiagLogStore.recordFailureSnapshot(this, "relay_host_${st.state}")
                        val desc = st.lastError.ifBlank {
                            "该主机已从当前中转账号解绑。请在电脑端重新执行 iflyterm pair --relay 并扫码重新绑定。"
                        }
                        if (lastLoadedOk) {
                            binding.cardAuthBanner.visibility = View.VISIBLE
                            binding.tvAuthTitle.text = "主机「$pcLabel」未绑定"
                            binding.tvAuthDesc.text = desc
                            binding.btnOpenAuthUrl.visibility = View.VISIBLE
                            binding.btnOpenAuthUrl.isEnabled = true
                            binding.btnOpenAuthUrl.text = "查看中转名额"
                            binding.btnOpenAuthUrl.setOnClickListener {
                                RelayAccountHelper.showRelayQuotaManagementDialog(this)
                            }
                        } else {
                            binding.cardAuthBanner.visibility = View.GONE
                            renderHomeContentMode(
                                mode = HomeContentMode.AUTH_REQUIRED,
                                title = "主机「$pcLabel」未绑定",
                                subtitle = desc,
                                visualType = EmptyVisualType.ICON,
                                iconRes = R.drawable.ic_lock_secret,
                                iconTintRes = R.color.status_red,
                                primaryText = "扫码重新配对",
                                onPrimary = { launchQrScanner() },
                                secondaryText = "查看中转名额",
                                onSecondary = { RelayAccountHelper.showRelayQuotaManagementDialog(this) },
                                tertiaryText = "切换主机",
                                onTertiary = { showHostManagerSheet() }
                            )
                        }
                        false
                    }
                    "pc_offline" -> {
                        tunnelErrorSinceMs = 0L
                        stoppedSinceMs = 0L
                        runningSinceMs = 0L
                        reconnectingSinceMs = 0L
                        setNetworkSignal(NetworkSignalState.OFFLINE, "", "主机离线")
                        binding.cardAuthBanner.visibility = View.GONE
                        if (!lastLoadedOk) {
                            renderHomeContentMode(
                                mode = HomeContentMode.HOST_OFFLINE,
                                title = "主机「$pcLabel」当前离线",
                                subtitle = st.lastError.ifBlank { "请确认电脑已开机并运行 iflyterm 服务，或切换到其他在线主机。" },
                                visualType = EmptyVisualType.SIGNAL,
                                signalState = NetworkSignalState.OFFLINE,
                                signalBadge = "",
                                primaryText = "重新连接",
                                onPrimary = { retryConnection(showToastOnError = true) },
                                secondaryText = "切换主机",
                                onSecondary = { showHostManagerSheet() },
                                tertiaryText = "连接配置",
                                onTertiary = { showNetworkStatusSheet(fromError = false) }
                            )
                        }
                        false
                    }
                    "error" -> {
                        stoppedSinceMs = 0L
                        runningSinceMs = 0L
                        binding.cardAuthBanner.visibility = View.GONE
                        val immediateBridgeFail = !TsnetBridge.loaded
                        if (tunnelErrorSinceMs == 0L) {
                            tunnelErrorSinceMs = nowMs
                            DiagLogStore.recordFailureSnapshot(this, "relay_state_error:${st.lastError}")
                        }
                        val errElapsed = nowMs - tunnelErrorSinceMs
                        val totalElapsed = nowMs - connectAttemptStartedAtMs
                        val confirmedError = immediateBridgeFail ||
                            errElapsed >= TUNNEL_ERROR_GRACE_MS ||
                            (!lastLoadedOk && totalElapsed >= CONNECT_TIMEOUT_GRACE_MS)
                        if (confirmedError) {
                            setNetworkSignal(NetworkSignalState.ERROR, "", "中转连接失败")
                            if (!lastLoadedOk) {
                                val detail = st.lastError.ifBlank { "无法建立加密中转通道，请检查网络或配置" }
                                val cat = if (immediateBridgeFail) "bridge_load_error" else "relay_error"
                                renderConnectErrorEmptyState(pcLabel, "", detail)
                                maybeAutoShowErrorSheet("$activeHostId|$activeEpoch|$cat")
                            }
                        } else {
                            setNetworkSignal(connectingSignal, "", if (lastLoadedOk) "网络波动 · 重连中" else "中转连接中")
                            if (!lastLoadedOk) {
                                renderSkeletonConnecting(pcLabel)
                            }
                        }
                        false
                    }
                    "stopped" -> {
                        tunnelErrorSinceMs = 0L
                        runningSinceMs = 0L
                        binding.cardAuthBanner.visibility = View.GONE
                        if (stoppedSinceMs == 0L) {
                            stoppedSinceMs = nowMs
                            if (stoppedPokeSentForEpoch != activeEpoch) {
                                stoppedPokeSentForEpoch = activeEpoch
                                app.pokeNetworkAsync()
                            }
                        }
                        val stoppedElapsed = nowMs - stoppedSinceMs
                        if (stoppedElapsed >= TUNNEL_STOPPED_GRACE_MS) {
                            setNetworkSignal(NetworkSignalState.ERROR, "", "通道未启动")
                            if (!lastLoadedOk) {
                                val detail = st.lastError.ifBlank { "加密中转通道未启动，请点击重试或检查主机配置" }
                                renderConnectErrorEmptyState(pcLabel, "", detail)
                                maybeAutoShowErrorSheet("$activeHostId|$activeEpoch|relay_stopped")
                            }
                        } else {
                            setNetworkSignal(connectingSignal, "", "中转连接中")
                            if (!lastLoadedOk) {
                                renderSkeletonConnecting(pcLabel)
                            }
                        }
                        false
                    }
                    else -> { // "starting" or transitional
                        tunnelErrorSinceMs = 0L
                        stoppedSinceMs = 0L
                        runningSinceMs = 0L
                        binding.cardAuthBanner.visibility = View.GONE
                        if (lastLoadedOk) {
                            if (reconnectingSinceMs == 0L) reconnectingSinceMs = nowMs
                            val reconnectElapsed = nowMs - reconnectingSinceMs
                            if (reconnectElapsed >= CONNECT_TIMEOUT_GRACE_MS) {
                                setNetworkSignal(NetworkSignalState.ERROR, "", "中转重连超时")
                            } else {
                                setNetworkSignal(NetworkSignalState.RECONNECTING, "", "中转重连中")
                            }
                        } else {
                            val totalElapsed = nowMs - connectAttemptStartedAtMs
                            if (totalElapsed >= CONNECT_TIMEOUT_GRACE_MS) {
                                setNetworkSignal(NetworkSignalState.ERROR, "", "中转连接超时")
                                val detail = app.lastPairError.ifBlank {
                                    st.lastError.ifBlank { "连接「$pcLabel」超时，请检查手机网络或主机配置" }
                                }
                                renderConnectErrorEmptyState(pcLabel, "", detail)
                                maybeAutoShowErrorSheet("$activeHostId|$activeEpoch|relay_timeout")
                            } else {
                                setNetworkSignal(NetworkSignalState.CONNECTING, "", "中转连接中")
                                renderSkeletonConnecting(pcLabel)
                            }
                        }
                        false
                    }
                }
            }

            ConnectionMode.TSNET -> {
                val st = app.getActiveTunnelStatus()
                updateTransportBoostBadge(ConnectionMode.TSNET, st)
                val rtt = if (st.rttMs > 0) st.rttMs else lastFetchRttMs
                currentAuthUrl = st.authUrl
                return when (st.state) {
                    "running" -> {
                        tunnelErrorSinceMs = 0L
                        stoppedSinceMs = 0L
                        reconnectingSinceMs = 0L
                        if (runningSinceMs == 0L) runningSinceMs = nowMs
                        binding.cardAuthBanner.visibility = View.GONE
                        val elapsed = nowMs - connectAttemptStartedAtMs
                        val runningElapsed = nowMs - runningSinceMs
                        val timedOutWaiting = !lastLoadedOk && !isFetchingConversations &&
                            lastFetchError.isBlank() &&
                            elapsed >= CONNECT_TIMEOUT_GRACE_MS &&
                            runningElapsed >= RUNNING_FETCH_GRACE_MS
                        val sig = when {
                            lastFetchError.isNotBlank() || timedOutWaiting -> NetworkSignalState.ERROR
                            !lastLoadedOk -> NetworkSignalState.CONNECTING
                            else -> signalStateForRtt(rtt)
                        }
                        setNetworkSignal(sig, "TS", "Tailscale · ${signalDesc(sig, rtt)}")
                        if (!lastLoadedOk) {
                            if (lastFetchError.isNotBlank() || timedOutWaiting) {
                                val errDetail = lastFetchError.ifBlank { "Tailscale 隧道已就绪，但拉取「$pcLabel」会话超时" }
                                renderConnectErrorEmptyState(pcLabel, "TS", errDetail)
                                maybeAutoShowErrorSheet("$activeHostId|$activeEpoch|tsnet_fetch_error")
                            } else {
                                renderSkeletonConnecting(pcLabel)
                            }
                        }
                        true
                    }
                    "needs_login" -> {
                        tunnelErrorSinceMs = 0L
                        stoppedSinceMs = 0L
                        runningSinceMs = 0L
                        reconnectingSinceMs = 0L
                        setNetworkSignal(NetworkSignalState.ERROR, "TS", "需登录 Tailscale")
                        val desc = if (st.authUrl.isNotBlank()) {
                            "登录一次后所有 Tailscale 主机共享节点状态，无需打开系统 Tailscale 应用。"
                        } else {
                            "正在获取 Tailscale 登录链接，也可以切回公网中转主机。"
                        }
                        if (lastLoadedOk) {
                            binding.cardAuthBanner.visibility = View.VISIBLE
                            binding.tvAuthTitle.text = "首次使用需登录内置 Tailscale"
                            binding.tvAuthDesc.text = desc
                            binding.btnOpenAuthUrl.visibility = View.VISIBLE
                            binding.btnOpenAuthUrl.isEnabled = st.authUrl.isNotBlank()
                            binding.btnOpenAuthUrl.text = "浏览器一键登录"
                            binding.btnOpenAuthUrl.setOnClickListener { openAuthInBrowser() }
                        } else {
                            binding.cardAuthBanner.visibility = View.GONE
                            renderHomeContentMode(
                                mode = HomeContentMode.AUTH_REQUIRED,
                                title = "需登录内置 Tailscale",
                                subtitle = desc,
                                visualType = EmptyVisualType.ICON,
                                iconRes = R.drawable.ic_lock_secret,
                                iconTintRes = R.color.accent_blue,
                                primaryText = if (st.authUrl.isNotBlank()) "浏览器一键登录" else "等待登录链接...",
                                onPrimary = { openAuthInBrowser() },
                                secondaryText = "AuthKey / 设置",
                                onSecondary = {
                                    val active = app.getActiveHost()
                                    if (active != null) showHostEditorSheet(active) else showHostManagerSheet()
                                },
                                tertiaryText = "切换主机",
                                onTertiary = { showHostManagerSheet() }
                            )
                            binding.btnEmptyPrimary.isEnabled = st.authUrl.isNotBlank()
                        }
                        false
                    }
                    "error" -> {
                        stoppedSinceMs = 0L
                        runningSinceMs = 0L
                        binding.cardAuthBanner.visibility = View.GONE
                        val immediateBridgeFail = !TsnetBridge.loaded
                        if (tunnelErrorSinceMs == 0L) {
                            tunnelErrorSinceMs = nowMs
                            DiagLogStore.recordFailureSnapshot(this, "tsnet_state_error:${st.lastError}")
                        }
                        val errElapsed = nowMs - tunnelErrorSinceMs
                        val totalElapsed = nowMs - connectAttemptStartedAtMs
                        val confirmedError = immediateBridgeFail ||
                            errElapsed >= TUNNEL_ERROR_GRACE_MS ||
                            (!lastLoadedOk && totalElapsed >= CONNECT_TIMEOUT_GRACE_MS)
                        if (confirmedError) {
                            setNetworkSignal(NetworkSignalState.ERROR, "TS", "Tailscale 连接失败")
                            if (!lastLoadedOk) {
                                val detail = st.lastError.ifBlank { "内置 Tailscale 连接失败，请检查网络或配置" }
                                val cat = if (immediateBridgeFail) "bridge_load_error" else "tsnet_error"
                                renderConnectErrorEmptyState(pcLabel, "TS", detail)
                                maybeAutoShowErrorSheet("$activeHostId|$activeEpoch|$cat")
                            }
                        } else {
                            setNetworkSignal(connectingSignal, "TS", if (lastLoadedOk) "Tailscale 重连中" else "Tailscale 连接中")
                            if (!lastLoadedOk) {
                                renderSkeletonConnecting(pcLabel)
                            }
                        }
                        false
                    }
                    "stopped" -> {
                        tunnelErrorSinceMs = 0L
                        runningSinceMs = 0L
                        binding.cardAuthBanner.visibility = View.GONE
                        if (stoppedSinceMs == 0L) {
                            stoppedSinceMs = nowMs
                            if (stoppedPokeSentForEpoch != activeEpoch) {
                                stoppedPokeSentForEpoch = activeEpoch
                                app.pokeNetworkAsync()
                            }
                        }
                        val stoppedElapsed = nowMs - stoppedSinceMs
                        if (stoppedElapsed >= TUNNEL_STOPPED_GRACE_MS) {
                            setNetworkSignal(NetworkSignalState.ERROR, "TS", "Tailscale 未启动")
                            if (!lastLoadedOk) {
                                val detail = st.lastError.ifBlank { "内置 Tailscale 通道未启动，请点击重试或检查配置" }
                                renderConnectErrorEmptyState(pcLabel, "TS", detail)
                                maybeAutoShowErrorSheet("$activeHostId|$activeEpoch|tsnet_stopped")
                            }
                        } else {
                            setNetworkSignal(connectingSignal, "TS", "Tailscale 连接中")
                            if (!lastLoadedOk) {
                                renderSkeletonConnecting(pcLabel)
                            }
                        }
                        false
                    }
                    else -> { // "starting" or transitional
                        tunnelErrorSinceMs = 0L
                        stoppedSinceMs = 0L
                        runningSinceMs = 0L
                        binding.cardAuthBanner.visibility = View.GONE
                        if (lastLoadedOk) {
                            if (reconnectingSinceMs == 0L) reconnectingSinceMs = nowMs
                            val reconnectElapsed = nowMs - reconnectingSinceMs
                            if (reconnectElapsed >= CONNECT_TIMEOUT_GRACE_MS) {
                                setNetworkSignal(NetworkSignalState.ERROR, "TS", "Tailscale 重连超时")
                            } else {
                                setNetworkSignal(NetworkSignalState.RECONNECTING, "TS", "Tailscale 重连中")
                            }
                        } else {
                            val totalElapsed = nowMs - connectAttemptStartedAtMs
                            if (totalElapsed >= CONNECT_TIMEOUT_GRACE_MS) {
                                setNetworkSignal(NetworkSignalState.ERROR, "TS", "Tailscale 连接超时")
                                val detail = st.lastError.ifBlank { "连接「$pcLabel」超时，请检查 Tailnet 状态或主机配置" }
                                renderConnectErrorEmptyState(pcLabel, "TS", detail)
                                maybeAutoShowErrorSheet("$activeHostId|$activeEpoch|tsnet_timeout")
                            } else {
                                setNetworkSignal(NetworkSignalState.CONNECTING, "TS", "Tailscale 连接中")
                                renderSkeletonConnecting(pcLabel)
                            }
                        }
                        false
                    }
                }
            }
        }
    }

    private fun signalStateForRtt(rttMs: Int): NetworkSignalState = when {
        rttMs <= 0 -> NetworkSignalState.ONLINE_STRONG
        rttMs < 120 -> NetworkSignalState.ONLINE_STRONG
        rttMs < 350 -> NetworkSignalState.ONLINE_MEDIUM
        else -> NetworkSignalState.ONLINE_WEAK
    }

    private fun signalDesc(state: NetworkSignalState, rttMs: Int): String = when (state) {
        NetworkSignalState.ONLINE_STRONG -> if (rttMs > 0) "信号优 ${rttMs}ms" else "在线"
        NetworkSignalState.ONLINE_MEDIUM -> "信号中 ${rttMs}ms"
        NetworkSignalState.ONLINE_WEAK -> "信号弱 ${rttMs}ms"
        NetworkSignalState.CONNECTING -> "连接中"
        NetworkSignalState.RECONNECTING -> "重连中"
        NetworkSignalState.OFFLINE -> "离线"
        NetworkSignalState.ERROR -> "网络异常"
    }

    private fun setNetworkSignal(state: NetworkSignalState, badge: String, label: String) {
        binding.btnNetworkSignal.setNetworkState(state, badge, "网络状态：$label")
    }

    private fun updateTransportBoostBadge(mode: ConnectionMode?, status: TsnetStatus?) {
        val st = status?.takeIf { mode == ConnectionMode.RELAY && it.state == "running" }
        val label = when (st?.transportPath) {
            TsnetStatus.TRANSPORT_LAN_P2P -> "局域网加速"
            TsnetStatus.TRANSPORT_WAN_P2P -> "P2P 加速"
            else -> ""
        }
        if (label.isEmpty() || st == null) {
            if (binding.btnTransportBoost.visibility != View.GONE) {
                binding.btnTransportBoost.visibility = View.GONE
            }
            return
        }
        if (binding.tvTransportBoost.text?.toString() != label) {
            binding.tvTransportBoost.text = label
        }
        binding.btnTransportBoost.contentDescription = if (st.p2pRttMs > 0L) {
            "$label (${st.p2pRttMs}ms)"
        } else {
            label
        }
        if (binding.btnTransportBoost.visibility != View.VISIBLE) {
            binding.btnTransportBoost.visibility = View.VISIBLE
        }
    }

    private fun formatRelayTransportSubtitle(st: TsnetStatus): String {
        if (st.state != "running") return "公网加密中转 (E2EE)"
        val rttSuffix = if (st.p2pRttMs > 0L) " (${st.p2pRttMs}ms)" else ""
        return when (st.transportPath) {
            TsnetStatus.TRANSPORT_LAN_P2P -> "中转建链 · 局域网直连加速$rttSuffix"
            TsnetStatus.TRANSPORT_WAN_P2P -> "中转建链 · P2P 直连加速$rttSuffix"
            else -> "公网加密中转 (E2EE)"
        }
    }

    private fun openAuthInBrowser() {
        val url = currentAuthUrl.trim()
        if (url.isEmpty()) {
            Toast.makeText(this, "登录链接尚未就绪，请稍候", Toast.LENGTH_SHORT).show()
            return
        }
        try {
            startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)))
        } catch (t: Throwable) {
            Toast.makeText(this, "打开浏览器失败: ${t.message}", Toast.LENGTH_SHORT).show()
        }
    }

    private fun loadConversations(
        showErrors: Boolean,
        force: Boolean = false
    ) {
        if (isFetchingConversations && !showErrors && !force) return
        val app = AgyChatApp.instance
        val reqHostId = app.getActiveHostId()
        val reqEpoch = app.currentHostEpoch()
        if (reqHostId.isBlank()) {
            binding.swipeRefresh.isRefreshing = false
            return
        }

        directRetryJob?.cancel()
        directRetryJob = null
        if (showErrors || force) {
            fetchJob?.cancel()
        }
        val myFetchSeq = ++fetchSeq
        isFetchingConversations = true
        fetchJob = scope.launch {
            val t0 = android.os.SystemClock.elapsedRealtime()
            try {
                val payload = withContext(Dispatchers.IO) {
                    app.api.fetchConversations(hostTag = HostTag(reqHostId, reqEpoch))
                }
                if (app.currentHostEpoch() != reqEpoch || app.getActiveHostId() != reqHostId) {
                    return@launch
                }
                val ms = (android.os.SystemClock.elapsedRealtime() - t0).coerceIn(1L, 60_000L)
                if (!lastLoadedOk || lastFetchError.isNotBlank()) {
                    DiagLogStore.log(
                        "API",
                        "fetchConversations OK host=${app.getActiveHostName()} in ${ms}ms (tabs=${payload.tabs.size}, convs=${payload.conversations.size}, os=${payload.hostOs})"
                    )
                }
                if (payload.hostOs.isNotBlank() || payload.hostName.isNotBlank()) {
                    HostStore.updateHostMetaFromServer(reqHostId, payload.hostOs, payload.hostName)
                }
                val healthInfo = ServerHealthInfo(
                    hostId = reqHostId,
                    hostOs = payload.hostOs,
                    hostName = payload.hostName,
                    serverVersion = payload.serverVersion,
                    versionMissing = payload.serverVersion.isBlank(),
                    updateChannel = payload.updateChannel,
                    updateChannelLocked = payload.updateChannelLocked,
                    updateChannelUpdatedBy = payload.updateChannelUpdatedBy,
                    stagedUpdateVersion = payload.stagedUpdateVersion,
                    remoteUpgradeState = payload.remoteUpgradeState,
                    remoteUpgradeTarget = payload.remoteUpgradeTarget,
                    remoteUpgradeError = payload.remoteUpgradeError,
                    lkgVersion = payload.lkgVersion,
                    frozenVersions = payload.frozenVersions,
                    lastRollback = payload.lastRollback,
                    updatedAtMs = System.currentTimeMillis()
                )
                app.updateServerHealth(healthInfo)
                ServerUpgradeManager.onServerHealthObserved(
                    app = app,
                    scope = scope,
                    hostEpoch = reqEpoch,
                    health = healthInfo,
                    onStateChanged = {
                        if (!isFinishing && !isDestroyed) updateHostHeaderUi()
                    },
                    onUpgraded = { fromV, toV ->
                        if (!isFinishing && !isDestroyed) {
                            Toast.makeText(
                                this@MainActivity,
                                "电脑端「${app.getActiveHostName()}」已升级：$fromV → $toV",
                                Toast.LENGTH_LONG
                            ).show()
                        }
                    },
                    onChannelSynced = { hostName, _ ->
                        if (!isFinishing && !isDestroyed) {
                            Toast.makeText(
                                this@MainActivity,
                                "已将「$hostName」同步至体验版通道",
                                Toast.LENGTH_SHORT
                            ).show()
                        }
                    }
                )
                updateHostHeaderUi()
                lastLoadedOk = true
                hasLiveLoaded = true
                lastFetchError = ""
                lastFetchRttMs = ms.toInt().coerceAtLeast(1)
                directFailCount = 0
                lastFetchDurationMs = ms
                reconnectingSinceMs = 0L
                tunnelErrorSinceMs = 0L
                stoppedSinceMs = 0L
                autoErrorSheetShownKey = ""
                pendingAutoErrorDedupKey = ""
                ChatSessionStore.putCachedConversations(reqHostId, payload)
                ChatSessionStore.putCachedActiveRoundtables(
                    hostId = reqHostId,
                    overviews = payload.activeRoundtables,
                    expectedEpoch = reqEpoch
                )
                // Render payload BEFORE refreshStatusUi so HomeContentMode never flashes empty for 1 frame.
                renderPayload(payload, fromLiveFetch = true)
                refreshStatusUi()
                refreshFedHostsSilent()
                SessionNotifier.onTabsPolled(this@MainActivity, reqHostId, reqEpoch, payload.tabs)
                DiagSyncAgent.ensureConnected(app, "conv_loaded")
            } catch (t: Throwable) {
                if (t is CancellationException || t is HostSwitchingException) return@launch
                if (app.currentHostEpoch() != reqEpoch || app.getActiveHostId() != reqHostId) return@launch
                val ms = (android.os.SystemClock.elapsedRealtime() - t0).coerceAtLeast(0L)
                lastFetchError = t.message ?: "连接超时"
                lastFetchDurationMs = ms
                val isDirect = app.getConnectionMode() == ConnectionMode.DIRECT
                if (isDirect) {
                    directFailCount++
                }
                DiagLogStore.log("API", "fetchConversations FAIL in ${ms}ms: ${t.javaClass.simpleName}: $lastFetchError")
                DiagLogStore.recordFailureSnapshot(app, "fetchConversations:$lastFetchError")
                val shouldSilentRetryDirect = !lastLoadedOk && isDirect && directFailCount == 1 &&
                    ms < DIRECT_FAST_FAIL_THRESHOLD_MS && !isDeterministicHttpError(lastFetchError)
                if (showErrors && !shouldSilentRetryDirect) {
                    Toast.makeText(this@MainActivity, "刷新失败: $lastFetchError", Toast.LENGTH_SHORT).show()
                }
                refreshStatusUi()
                if (shouldSilentRetryDirect) {
                    directRetryJob?.cancel()
                    directRetryJob = scope.launch {
                        delay(500L)
                        if (!isFinishing && !isDestroyed && !lastLoadedOk &&
                            !isFetchingConversations && directFailCount == 1 &&
                            app.currentHostEpoch() == reqEpoch && app.getActiveHostId() == reqHostId
                        ) {
                            loadConversations(showErrors = showErrors, force = true)
                        }
                    }
                }
            } finally {
                if (app.currentHostEpoch() == reqEpoch && fetchSeq == myFetchSeq) {
                    isFetchingConversations = false
                    binding.swipeRefresh.isRefreshing = false
                }
            }
        }
    }

    private fun updateFedLockdownPill(lockdown: Boolean) {
        if (!::binding.isInitialized || isFinishing || isDestroyed) return
        binding.btnFedLockdownPill.visibility = if (lockdown) View.VISIBLE else View.GONE
    }

    private fun refreshFedHostsSilent(force: Boolean = false) {
        val app = AgyChatApp.instance
        val reqHostId = app.getActiveHostId()
        val reqEpoch = app.currentHostEpoch()
        if (reqHostId.isBlank()) {
            updateFedLockdownPill(false)
            return
        }
        val now = android.os.SystemClock.elapsedRealtime()
        if (!force && lastFedHostsFetchMs > 0L && now - lastFedHostsFetchMs < 20_000L) {
            updateFedLockdownPill(FedUiHelper.getCachedHosts(reqHostId)?.lockdown == true)
            return
        }
        if (fedHostsFetchJob?.isActive == true) return
        lastFedHostsFetchMs = now
        fedHostsFetchJob = scope.launch {
            try {
                val payload = withContext(Dispatchers.IO) {
                    app.api.getFedHosts(HostTag(reqHostId, reqEpoch))
                }
                if (isFinishing || isDestroyed ||
                    app.getActiveHostId() != reqHostId ||
                    app.currentHostEpoch() != reqEpoch
                ) {
                    return@launch
                }
                FedUiHelper.putCachedHosts(reqHostId, payload)
                updateFedLockdownPill(payload.lockdown)
            } catch (_: Throwable) {
                // Silent best-effort sync: older servers without /api/fed/hosts stay silent.
            }
        }
    }

    private fun openFedExposureForTab(tab: AgyTabSummary) {
        val sessionKey = when {
            tab.conversationId.isNotBlank() -> "conv:${tab.conversationId.trim()}"
            tab.wtPid > 0L -> "pid:${tab.wtPid}"
            else -> ""
        }
        val displayTitle = tab.alias.trim().takeIf { it.isNotEmpty() }?.let { "@$it" }
            ?: tab.title.ifBlank { "终端会话 (PID ${tab.wtPid})" }
        val app = AgyChatApp.instance
        val pairedHosts = FedUiHelper.getCachedHosts(app.getActiveHostId())?.hosts.orEmpty()
        FedSheetHelper.showFedExposureSheet(
            activity = this,
            scope = scope,
            sessionKey = sessionKey,
            displayTitle = displayTitle,
            provider = SlashCompletionHelper.effectiveProvider(tab),
            cwd = tab.cwd,
            existing = tab.fedExposure,
            pairedHosts = pairedHosts,
            onChanged = { loadConversations(showErrors = false, force = true) },
            onOpenAudit = {
                FedSheetHelper.showFedHubSheet(
                    activity = this,
                    scope = scope,
                    initialTab = 1,
                    onHostsChanged = { payload -> updateFedLockdownPill(payload.lockdown) }
                )
            }
        )
    }

    private fun clearServerSearchState(resetSupported: Boolean = false) {
        searchJob?.cancel()
        searchJob = null
        isServerSearching = false
        serverSearchQuery = ""
        serverSearchHitsByConvId = emptyMap()
        serverSearchHitsByPid = emptyMap()
        serverSearchHitsOrdered = emptyList()
        if (resetSupported) {
            serverSearchSupported = true
        }
    }

    private fun shouldTriggerServerSearch(q: String): Boolean {
        if (q.isEmpty()) return false
        return q.length >= 2 || q.any { it.code >= 0x80 }
    }

    private fun triggerDebouncedServerSearch(q: String) {
        searchJob?.cancel()
        searchJob = null
        if (!shouldTriggerServerSearch(q) || !serverSearchSupported) {
            isServerSearching = false
            serverSearchQuery = ""
            serverSearchHitsByConvId = emptyMap()
            serverSearchHitsByPid = emptyMap()
            serverSearchHitsOrdered = emptyList()
            return
        }
        val app = AgyChatApp.instance
        val reqHostId = app.getActiveHostId()
        val reqEpoch = app.currentHostEpoch()
        if (reqHostId.isBlank()) {
            isServerSearching = false
            return
        }
        isServerSearching = true
        searchJob = scope.launch {
            delay(300L)
            if (isFinishing || isDestroyed || searchQuery != q ||
                app.getActiveHostId() != reqHostId || app.currentHostEpoch() != reqEpoch
            ) {
                return@launch
            }
            try {
                val res = app.api.searchConversations(
                    query = q,
                    limit = 30,
                    hostTag = HostTag(reqHostId, reqEpoch)
                )
                if (isFinishing || isDestroyed || searchQuery != q ||
                    app.getActiveHostId() != reqHostId || app.currentHostEpoch() != reqEpoch
                ) {
                    return@launch
                }
                isServerSearching = false
                if (!res.supported) {
                    serverSearchSupported = false
                    serverSearchQuery = ""
                    serverSearchHitsByConvId = emptyMap()
                    serverSearchHitsByPid = emptyMap()
                    serverSearchHitsOrdered = emptyList()
                } else {
                    serverSearchQuery = q
                    serverSearchHitsOrdered = res.hits
                    val byConv = LinkedHashMap<String, AgySearchHit>(res.hits.size)
                    val byPid = HashMap<Long, AgySearchHit>()
                    for (h in res.hits) {
                        if (h.conversationId.isNotBlank() && !byConv.containsKey(h.conversationId)) {
                            byConv[h.conversationId] = h
                        }
                        if (h.boundPid > 0L && !byPid.containsKey(h.boundPid)) {
                            byPid[h.boundPid] = h
                        }
                    }
                    serverSearchHitsByConvId = byConv
                    serverSearchHitsByPid = byPid
                }
                latestPayload?.let { renderPayload(it) }
            } catch (e: CancellationException) {
                throw e
            } catch (_: Throwable) {
                if (!isFinishing && !isDestroyed && searchQuery == q &&
                    app.getActiveHostId() == reqHostId && app.currentHostEpoch() == reqEpoch
                ) {
                    isServerSearching = false
                    latestPayload?.let { renderPayload(it) }
                }
            }
        }
    }

    private fun openHistoryConversation(
        conv: AgyConversationSummary,
        searchHit: AgySearchHit? = null,
        highlightQuery: String = ""
    ) {
        val curHostId = AgyChatApp.instance.getActiveHostId()
        startActivity(
            Intent(this, ChatActivity::class.java).apply {
                putExtra(ChatActivity.EXTRA_HOST_ID, curHostId)
                putExtra(ChatActivity.EXTRA_CONV_ID, conv.conversationId)
                putExtra(ChatActivity.EXTRA_WT_PID, conv.boundPid)
                putExtra(ChatActivity.EXTRA_TITLE, conv.title)
                putExtra(ChatActivity.EXTRA_CWD, conv.cwd)
                val hasSearchJump = searchHit != null && searchHit.bestSeq > 0 && highlightQuery.isNotBlank()
                if (hasSearchJump) {
                    putExtra(ChatActivity.EXTRA_INITIAL_SEARCH_QUERY, highlightQuery)
                    putExtra(ChatActivity.EXTRA_JUMP_SEQ, searchHit!!.bestSeq)
                } else if (conv.runState == SessionStateHelper.STATE_NEEDS_REVIEW) {
                    putExtra(ChatActivity.EXTRA_FOCUS_REVIEW, true)
                }
            }
        )
    }

    private fun showHistoryActionSheet(conv: AgyConversationSummary, isHidden: Boolean) {
        adapter.closeOpenSwipe(animate = true)
        val code = UiFormatHelper.shortSessionCode(conv.conversationId)
        val curAlias = conv.alias.trim()
        val displayTitle = UiFormatHelper.cleanDisplayTitle(conv.title)
            .ifBlank { conv.conversationId.substringAfter(':').take(8) }
        val curHostId = AgyChatApp.instance.getActiveHostId()
        val isAStudio = UiFormatHelper.isAStudioSession(conv.provider, conv.conversationId, conv.boundPid)
        val isFoldedAStudio = searchQuery.isEmpty() && isFoldedAStudioConversation(conv, curHostId)
        val options = buildList {
            add(
                ThemeHelper.SheetAction(
                    title = if (conv.pinned) "取消置顶" else "置顶对话",
                    subtitle = when {
                        conv.pinned -> "恢复至常规排序位置"
                        isHidden -> "置顶并恢复显示在历史对话顶部，跨重启持久化"
                        else -> "固定在历史对话顶部，跨重启持久化"
                    }
                ) {
                    toggleSessionPin(
                        conversationId = conv.conversationId,
                        wtPid = 0L,
                        targetPinned = !conv.pinned,
                        displayTitle = displayTitle,
                        unhideOnPin = isHidden && !conv.pinned
                    )
                }
            )
            if (isAStudio && conv.conversationId.isNotBlank()) {
                if (!conv.pinned) {
                    val promoted = conv.conversationId in ChatSessionStore.getAStudioPromotedIds(curHostId)
                    add(
                        ThemeHelper.SheetAction(
                            title = if (promoted) "收回到 AStudio 历史" else "↗\uFE0E 移出到主列表",
                            subtitle = if (promoted) "折叠收纳进「更多 AStudio 历史对话」" else "固定显示在主会话列表中"
                        ) {
                            if (promoted) {
                                ChatSessionStore.demoteAStudioConversation(curHostId, conv.conversationId)
                                expandedHistoryIds.remove(conv.conversationId)
                                Toast.makeText(this@MainActivity, "已收回到 AStudio 历史", Toast.LENGTH_SHORT).show()
                            } else {
                                ChatSessionStore.promoteAStudioConversation(curHostId, conv.conversationId)
                                expandedHistoryIds.add(conv.conversationId)
                                Toast.makeText(this@MainActivity, "已移出到主列表", Toast.LENGTH_SHORT).show()
                            }
                            latestPayload?.let { renderPayload(it) }
                        }
                    )
                }
                add(
                    ThemeHelper.SheetAction(
                        title = "切换 AStudio 模型 / 权限",
                        subtitle = "为当前 AStudio 会话指定模型、推理强度与权限模式"
                    ) {
                        AStudioSheetHelper.showModelSheet(
                            activity = this@MainActivity,
                            scope = scope,
                            conversationId = conv.conversationId,
                            sessionTitle = displayTitle
                        )
                    }
                )
            }
            val curRole = conv.role
            add(
                ThemeHelper.SheetAction(
                    title = if (curRole != null) "设置角色（当前：${curRole.badge}）" else "设置会话角色",
                    subtitle = if (curRole != null) {
                        "修改或清除该对话的角色与附加约束"
                    } else {
                        "为该对话绑定预设或自定义角色，恢复后继续生效"
                    }
                ) {
                    openSessionRoleSheetForHistory(conv)
                }
            )
            add(
                ThemeHelper.SheetAction(
                    title = if (curAlias.isNotEmpty()) "名称与别名（@$curAlias）" else "名称与别名",
                    subtitle = if (curAlias.isNotEmpty()) {
                        "修改/清除 @$curAlias 别名或自定义历史对话标题"
                    } else {
                        "设置会话别名或自定义/自动更新对话标题"
                    }
                ) {
                    openSessionAliasSheetForHistory(conv, focusAlias = true)
                }
            )
            if (curAlias.isNotEmpty()) {
                add(
                    ThemeHelper.SheetAction(
                        title = "复制会话别名 @$curAlias",
                        subtitle = "用于快速定位或在其他会话中引用"
                    ) {
                        UiFormatHelper.copySessionAlias(this@MainActivity, curAlias)
                    }
                )
            }
            if (code.isNotEmpty()) {
                add(
                    ThemeHelper.SheetAction(
                        title = "复制会话编号 $code",
                        subtitle = "用于快速定位或在其他会话中引用"
                    ) {
                        UiFormatHelper.copySessionCode(this@MainActivity, conv.conversationId)
                    }
                )
            }
            if (!isFoldedAStudio) {
                val inRecentWindow = isInRecentHistoryWindow(conv.conversationId)
                if (isHidden && inRecentWindow) {
                    add(
                        ThemeHelper.SheetAction(
                            title = "放回主列表",
                            subtitle = "重新显示在顶部「历史对话」主列表中"
                        ) {
                            unhideHistoryConversationWithUndo(conv)
                        }
                    )
                }
                if (searchQuery.isEmpty() || (!isHidden && inRecentWindow)) {
                    add(
                        ThemeHelper.SheetAction(
                            title = "完成并收起",
                            subtitle = if (searchQuery.isEmpty()) {
                                "从当前列表移出，收进底部「更多历史对话」"
                            } else {
                                "收进底部「更多历史对话」，不再占主列表位置"
                            }
                        ) {
                            hideHistoryConversationWithUndo(conv)
                        }
                    )
                }
            }
            add(
                ThemeHelper.SheetAction(
                    title = "打开历史对话",
                    subtitle = "查看历史消息或继续恢复到终端"
                ) {
                    openHistoryConversation(conv)
                }
            )
        }
        val baseSub = "历史对话 · ${conv.messageCount} 条记录"
        val sub = buildString {
            if (curAlias.isNotEmpty()) append("@$curAlias · ")
            if (code.isNotEmpty()) append("$code · ")
            append(baseSub)
        }
        ThemeHelper.showActionSheet(
            context = this,
            title = displayTitle,
            subtitle = sub,
            options = options
        )
    }

    private fun effectiveActivityMs(lastActiveAt: Long, updatedAt: String): Long {
        if (lastActiveAt > 0L) return lastActiveAt
        return UiFormatHelper.parseIsoUtcMillis(updatedAt) ?: 0L
    }

    private fun sortedUnboundHistory(payload: ConversationsPayload?): List<AgyConversationSummary> {
        if (payload == null) return emptyList()
        val effective = applyPinOverrides(payload)
        val dynamicSort = AgyChatApp.instance.isDynamicConversationSortEnabled()
        return effective.conversations
            .filter { it.boundPid == 0L }
            .sortedWith(orderStabilizer.historyComparator(dynamicSort, ::effectiveActivityMs))
    }

    private fun isFoldedAStudioConversation(conv: AgyConversationSummary, hostId: String): Boolean {
        if (!UiFormatHelper.isAStudioSession(conv.provider, conv.conversationId, conv.boundPid)) return false
        if (conv.pinned) return false
        val promoted = ChatSessionStore.getAStudioPromotedIds(hostId)
        return conv.conversationId.isBlank() || conv.conversationId !in promoted
    }

    private fun primaryUnboundHistory(payload: ConversationsPayload?, hostId: String): List<AgyConversationSummary> {
        return sortedUnboundHistory(payload).filter { !isFoldedAStudioConversation(it, hostId) }
    }

    private fun isInRecentHistoryWindow(conversationId: String): Boolean {
        val hostId = AgyChatApp.instance.getActiveHostId()
        return primaryUnboundHistory(latestPayload, hostId)
            .asSequence()
            .take(INITIAL_HISTORY_LIMIT)
            .any { it.conversationId == conversationId }
    }

    private fun expandMoreHistoryBatch(count: Int = HISTORY_EXPAND_BATCH) {
        val payload = latestPayload ?: return
        val hostId = AgyChatApp.instance.getActiveHostId()
        val hiddenIds = ChatSessionStore.getHiddenHistoryIds(hostId)
        val history = primaryUnboundHistory(payload, hostId)
        val primaryIds = history.asSequence()
            .take(INITIAL_HISTORY_LIMIT)
            .filter { it.conversationId !in hiddenIds }
            .mapTo(HashSet()) { it.conversationId }
        history.asSequence()
            .filter { it.conversationId !in primaryIds && it.conversationId !in expandedHistoryIds }
            .take(count)
            .forEach { expandedHistoryIds.add(it.conversationId) }
        renderPayload(payload)
    }

    private fun hideHistoryConversationWithUndo(conv: AgyConversationSummary) {
        val hostId = AgyChatApp.instance.getActiveHostId()
        if (hostId.isBlank()) return
        val cid = conv.conversationId
        val inRecentWindow = isInRecentHistoryWindow(cid)
        val wasHidden = cid in ChatSessionStore.getHiddenHistoryIds(hostId)
        val persistedHide = inRecentWindow && !wasHidden
        val wasExpanded = cid in expandedHistoryIds
        adapter.closeOpenSwipe(animate = false)
        if (persistedHide) {
            ChatSessionStore.hideHistoryConversation(hostId, cid)
        }
        expandedHistoryIds.remove(cid)
        latestPayload?.let { renderPayload(it) }
        val displayTitle = conv.title.ifBlank { cid.substringAfter(':').take(8) }.take(24)
        Snackbar.make(binding.rootMain, "已收进更多历史对话「$displayTitle」", Snackbar.LENGTH_LONG)
            .setBackgroundTint(ContextCompat.getColor(this, R.color.bg_card))
            .setTextColor(ContextCompat.getColor(this, R.color.text_primary))
            .setActionTextColor(ContextCompat.getColor(this, R.color.accent_blue))
            .setAction("撤销") {
                if (AgyChatApp.instance.getActiveHostId() == hostId) {
                    if (persistedHide) {
                        ChatSessionStore.unhideHistoryConversation(hostId, cid)
                    }
                    if (wasExpanded) {
                        expandedHistoryIds.add(cid)
                    }
                    latestPayload?.let { renderPayload(it) }
                }
            }
            .show()
    }

    private fun unhideHistoryConversationWithUndo(conv: AgyConversationSummary) {
        val hostId = AgyChatApp.instance.getActiveHostId()
        if (hostId.isBlank()) return
        val cid = conv.conversationId
        val wasExpanded = cid in expandedHistoryIds
        adapter.closeOpenSwipe(animate = false)
        ChatSessionStore.unhideHistoryConversation(hostId, cid)
        expandedHistoryIds.remove(cid)
        latestPayload?.let { renderPayload(it) }
        val displayTitle = conv.title.ifBlank { cid.substringAfter(':').take(8) }.take(24)
        Snackbar.make(binding.rootMain, "已放回主列表「$displayTitle」", Snackbar.LENGTH_LONG)
            .setBackgroundTint(ContextCompat.getColor(this, R.color.bg_card))
            .setTextColor(ContextCompat.getColor(this, R.color.text_primary))
            .setActionTextColor(ContextCompat.getColor(this, R.color.accent_blue))
            .setAction("撤销") {
                if (AgyChatApp.instance.getActiveHostId() == hostId) {
                    ChatSessionStore.hideHistoryConversation(hostId, cid)
                    if (wasExpanded) {
                        expandedHistoryIds.add(cid)
                    }
                    latestPayload?.let { renderPayload(it) }
                }
            }
            .show()
    }

    private fun confirmRestoreAllHiddenHistory(count: Int) {
        val hostId = AgyChatApp.instance.getActiveHostId()
        if (hostId.isBlank() || count <= 0) return
        ThemeHelper.showConfirmSheet(
            context = this,
            title = "恢复全部已收起的历史对话？",
            message = "将恢复当前主机全部 $count 条已收起的历史对话，近期会话将重新显示在主列表。",
            positiveText = "全部恢复",
            onPositive = {
                ChatSessionStore.clearHiddenHistory(hostId)
                expandedHistoryIds.clear()
                latestPayload?.let { renderPayload(it) }
                Toast.makeText(this, "已恢复全部 $count 条历史对话", Toast.LENGTH_SHORT).show()
            }
        )
    }

    private fun renderRoleFilterBar(payload: ConversationsPayload) {
        val showBar = AgyChatApp.instance.isShowRoleFilterBarEnabled()
        val entries = if (showBar) RoleFilterLogic.collectEntries(payload.tabs, payload.conversations) else emptyList()
        if (!RoleFilterVisibilityLogic.shouldShowRoleFilterBar(showBar, entries.size)) {
            activeRoleOverflowSheet?.let { if (it.isShowing) runCatching { it.dismiss() } }
            activeRoleOverflowSheet = null
            selectedRoleFilterKey = RoleFilterVisibilityLogic.resolveEffectiveRoleFilterKey(false, selectedRoleFilterKey)
            lastRoleFilterSig = ""
            binding.barRoleFilter.visibility = View.GONE
            binding.barRoleFilter.removeAllViews()
            return
        }
        val dp = resources.displayMetrics.density
        val availW = (binding.barRoleFilter.width - binding.barRoleFilter.paddingLeft - binding.barRoleFilter.paddingRight)
            .takeIf { it > (120 * dp).toInt() }
            ?: (resources.displayMetrics.widthPixels - (28 * dp).toInt()).coerceAtLeast((240 * dp).toInt())
        if (binding.barRoleFilter.tag != "role_filter_layout_bound") {
            binding.barRoleFilter.tag = "role_filter_layout_bound"
            binding.barRoleFilter.addOnLayoutChangeListener { v, left, _, right, _, oldLeft, _, oldRight, _ ->
                if ((right - left) != (oldRight - oldLeft) && (right - left) > 0) {
                    v.post {
                        if (!isFinishing && !isDestroyed) {
                            latestPayload?.let { renderRoleFilterBar(it) }
                        }
                    }
                }
            }
        }
        val gapPx = (6 * dp).toInt()
        val chipMaxW = ((availW - gapPx) / 2).coerceIn((68 * dp).toInt(), (116 * dp).toInt())
        val measurePaint = android.graphics.Paint(android.graphics.Paint.ANTI_ALIAS_FLAG).apply {
            textSize = android.util.TypedValue.applyDimension(
                android.util.TypedValue.COMPLEX_UNIT_SP,
                12f,
                resources.displayMetrics
            )
            typeface = Typeface.DEFAULT_BOLD
        }
        val allChipW = (measurePaint.measureText("全部") + 24f * dp).toInt()
        val chipPadExtra = (22f * dp).toInt()
        // Measure how many role chips fit cleanly on one row without ever clipping "+N ▾" off-screen (P0-A2).
        val activeEntry = if (selectedRoleFilterKey.isNotEmpty()) entries.firstOrNull { it.key == selectedRoleFilterKey } else null
        val orderedForFit = if (activeEntry != null) {
            listOf(activeEntry) + entries.filter { it.key != activeEntry.key }
        } else {
            entries
        }
        var maxVisible = 0
        for (candidateCount in orderedForFit.size downTo 1) {
            val overflowCount = orderedForFit.size - candidateCount
            val moreW = if (overflowCount > 0) {
                gapPx + (measurePaint.measureText("+$overflowCount ▾") + 22f * dp).toInt()
            } else 0
            var usedW = allChipW + moreW
            for (i in 0 until candidateCount) {
                val e = orderedForFit[i]
                val rawW = (measurePaint.measureText("${e.badge} ${e.count}") + chipPadExtra).toInt()
                usedW += gapPx + rawW.coerceAtMost(chipMaxW)
            }
            if (usedW <= availW) {
                maxVisible = candidateCount
                break
            }
        }
        maxVisible = maxVisible.coerceAtLeast(1)
        val packed = RoleFilterLogic.packSingleRow(entries, selectedRoleFilterKey, maxVisible)
        selectedRoleFilterKey = packed.resolvedActiveKey
        val sig = buildString {
            append(selectedRoleFilterKey).append('|').append(maxVisible).append('|').append(chipMaxW).append('|')
            append(ThemeHelper.isNightMode(this@MainActivity)).append('|')
            for (e in entries) {
                append(e.key).append(':').append(e.badge).append(':').append(e.color).append(':').append(e.count).append(';')
            }
        }
        binding.barRoleFilter.visibility = View.VISIBLE
        if (sig == lastRoleFilterSig && binding.barRoleFilter.childCount > 0) return
        lastRoleFilterSig = sig
        binding.barRoleFilter.removeAllViews()

        val night = ThemeHelper.isNightMode(this)
        val accentBlue = ContextCompat.getColor(this, R.color.accent_blue)
        val pillBg = ContextCompat.getColor(this, R.color.bg_badge)
        val borderSubtle = ContextCompat.getColor(this, R.color.border_subtle)
        val textSecondary = ContextCompat.getColor(this, R.color.text_secondary)
        val rippleBlue = ContextCompat.getColor(this, R.color.fed_ripple_blue)

        val insetV = (6 * dp).toInt()
        val padV = (10 * dp).toInt()
        fun createFilterChipBg(fill: Int, stroke: Int, ripple: Int): android.graphics.drawable.Drawable {
            val content = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 999f * dp
                setColor(fill)
                if (stroke != Color.TRANSPARENT) {
                    setStroke((1 * dp).toInt().coerceAtLeast(1), stroke)
                }
            }
            val mask = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 999f * dp
                setColor(Color.WHITE)
            }
            val rippleBg = android.graphics.drawable.RippleDrawable(
                android.content.res.ColorStateList.valueOf(ripple),
                content,
                mask
            )
            return android.graphics.drawable.InsetDrawable(rippleBg, 0, insetV, 0, insetV)
        }

        val allSelected = selectedRoleFilterKey.isEmpty()
        val btnAll = TextView(this).apply {
            text = "全部"
            textSize = 12f
            setTypeface(null, if (allSelected) Typeface.BOLD else Typeface.NORMAL)
            maxLines = 1
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            setTextColor(if (allSelected) Color.WHITE else textSecondary)
            background = createFilterChipBg(
                fill = if (allSelected) accentBlue else pillBg,
                stroke = if (allSelected) Color.TRANSPARENT else borderSubtle,
                ripple = rippleBlue
            )
            setPadding((11 * dp).toInt(), padV, (11 * dp).toInt(), padV)
            isClickable = true
            isFocusable = true
            setOnClickListener {
                if (selectedRoleFilterKey.isNotEmpty()) {
                    selectedRoleFilterKey = ""
                    latestPayload?.let { renderPayload(it) }
                }
            }
        }
        binding.barRoleFilter.addView(btnAll)

        val darkInkText = Color.parseColor("#0F172A")
        for (ent in packed.visible) {
            val active = selectedRoleFilterKey == ent.key
            val resolved = UiFormatHelper.resolveRoleColor(this, ent.color)
            val ripple = androidx.core.graphics.ColorUtils.setAlphaComponent(resolved.fg, if (night) 56 else 40)
            val chip = TextView(this).apply {
                text = "${ent.badge} ${ent.count}"
                textSize = 12f
                fontFeatureSettings = "tnum"
                setTypeface(null, Typeface.BOLD)
                maxLines = 1
                ellipsize = android.text.TextUtils.TruncateAt.END
                maxWidth = chipMaxW
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                if (active) {
                    // WCAG AA solid selected state: Light uses fg + white (>=5.3:1), Dark uses dot + #0F172A (>=7:1)
                    setTextColor(if (night) darkInkText else Color.WHITE)
                    background = createFilterChipBg(
                        fill = if (night) resolved.dot else resolved.fg,
                        stroke = Color.TRANSPARENT,
                        ripple = ripple
                    )
                } else {
                    setTextColor(resolved.fg)
                    background = createFilterChipBg(
                        fill = resolved.bg,
                        stroke = resolved.border,
                        ripple = ripple
                    )
                }
                setPadding((10 * dp).toInt(), padV, (10 * dp).toInt(), padV)
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    selectedRoleFilterKey = if (selectedRoleFilterKey == ent.key) "" else ent.key
                    latestPayload?.let { renderPayload(it) }
                }
            }
            binding.barRoleFilter.addView(
                chip,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginStart = gapPx
                }
            )
        }

        if (packed.overflow.isNotEmpty()) {
            val btnMore = TextView(this).apply {
                text = "+${packed.overflow.size} ▾"
                textSize = 12f
                fontFeatureSettings = "tnum"
                setTypeface(null, Typeface.BOLD)
                maxLines = 1
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                setTextColor(textSecondary)
                background = createFilterChipBg(pillBg, borderSubtle, rippleBlue)
                setPadding((10 * dp).toInt(), padV, (10 * dp).toInt(), padV)
                isClickable = true
                isFocusable = true
                contentDescription = "展开更多角色筛选"
                setOnClickListener {
                    val actions = buildList {
                        add(
                            ThemeHelper.SheetAction(
                                title = if (selectedRoleFilterKey.isEmpty()) "全部角色（当前）" else "全部角色",
                                subtitle = "取消角色筛选，显示全部会话"
                            ) {
                                selectedRoleFilterKey = ""
                                latestPayload?.let { renderPayload(it) }
                            }
                        )
                        for (ent in entries) {
                            val isSel = selectedRoleFilterKey == ent.key
                            add(
                                ThemeHelper.SheetAction(
                                    title = if (isSel) "${ent.badge}（${ent.count} · 当前）" else "${ent.badge}（${ent.count}）",
                                    subtitle = ent.name
                                ) {
                                    selectedRoleFilterKey = if (isSel) "" else ent.key
                                    latestPayload?.let { renderPayload(it) }
                                }
                            )
                        }
                    }
                    activeRoleOverflowSheet?.let { if (it.isShowing) runCatching { it.dismiss() } }
                    val overflowSheet = ThemeHelper.showActionSheet(
                        context = this@MainActivity,
                        title = "按会话角色筛选",
                        subtitle = "共 ${entries.size} 类角色",
                        options = actions
                    )
                    activeRoleOverflowSheet = overflowSheet
                    overflowSheet.setOnDismissListener {
                        if (activeRoleOverflowSheet == overflowSheet) {
                            activeRoleOverflowSheet = null
                        }
                    }
                }
            }
            binding.barRoleFilter.addView(
                btnMore,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginStart = gapPx
                }
            )
        }
    }

    private fun renderPayload(
        rawPayload: ConversationsPayload,
        fromLiveFetch: Boolean = false,
        resetOrder: Boolean = false
    ) {
        val payload = applyPinOverrides(rawPayload)
        latestPayload = payload
        renderRoleFilterBar(payload)
        val activeRoleKey = selectedRoleFilterKey
        val attnCounts = Wave3AndroidLogic.computeAttentionCounts(payload.tabs)
        selectedAttentionFilter = Wave3AndroidLogic.resolveActiveAttentionFilter(selectedAttentionFilter, attnCounts)
        val activeAttentionFilter = selectedAttentionFilter
        val hostId = AgyChatApp.instance.getActiveHostId()
        val dynamicSort = AgyChatApp.instance.isDynamicConversationSortEnabled()
        orderStabilizer.syncAnchors(
            hostId = hostId,
            payload = payload,
            dynamicSort = dynamicSort,
            resetAnchor = resetOrder,
            activityMs = ::effectiveActivityMs
        )
        val q = searchQuery.lowercase(Locale.ROOT)
        val qBare = q.removePrefix("#")
        val hasServerHits = q.isNotEmpty() && serverSearchQuery == searchQuery
        val rows = mutableListOf<ListRow>()
        val tabComparator = orderStabilizer.tabComparator(dynamicSort, ::effectiveActivityMs)
        val chatTabs = payload.tabs.filter { t ->
            if (!RoleFilterLogic.matchesRoleFilter(t.role, activeRoleKey)) return@filter false
            if (!Wave3AndroidLogic.matchesAttentionFilter(t, activeAttentionFilter)) return@filter false
            val code = UiFormatHelper.shortSessionCode(t.conversationId)
            val contentHit = hasServerHits && (
                (t.conversationId.isNotBlank() && serverSearchHitsByConvId.containsKey(t.conversationId)) ||
                    serverSearchHitsByPid.containsKey(t.wtPid)
                )
            t.hasAgy && (q.isEmpty() ||
                contentHit ||
                matchesAliasQuery(t.alias, q) ||
                t.title.lowercase(Locale.ROOT).contains(q) ||
                t.preview.lowercase(Locale.ROOT).contains(q) ||
                t.provider.lowercase(Locale.ROOT).contains(q) ||
                t.cwd.lowercase(Locale.ROOT).contains(q) ||
                t.stateReason.lowercase(Locale.ROOT).contains(q) ||
                matchesRoleQuery(t.role, q) ||
                (t.team != null && (q == "协同" || q == "协作" || q == "team" ||
                    t.team.peers.any { it.lowercase(Locale.ROOT).contains(q) } ||
                    t.team.peerAliases.values.any { matchesAliasQuery(it, q) } ||
                    t.team.members.any { matchesAliasQuery(it.alias, q) })) ||
                (code.isNotEmpty() && (code.contains(q) || (qBare.isNotEmpty() && code.removePrefix("#").contains(qBare)))))
        }.sortedWith(tabComparator)
        val activeTabConvIds = payload.tabs.asSequence()
            .filter { it.hasAgy }
            .mapNotNullTo(HashSet()) { it.conversationId.takeIf { id -> id.isNotBlank() } }
        val activeTabPids = payload.tabs.asSequence()
            .filter { it.hasAgy }
            .mapTo(HashSet()) { it.wtPid }

        val promotedAStudioIds = ChatSessionStore.getAStudioPromotedIds(hostId)
        val isAStudioFolderExpanded = ChatSessionStore.isAStudioFolderOpen(hostId)
        fun isFoldedAStudioTab(t: AgyTabSummary): Boolean =
            q.isEmpty() &&
                UiFormatHelper.isAStudioSession(t.provider, t.conversationId, t.wtPid) &&
                !t.pinned &&
                (t.conversationId.isBlank() || t.conversationId !in promotedAStudioIds)
        fun isFoldedAStudioConv(c: AgyConversationSummary): Boolean =
            q.isEmpty() &&
                UiFormatHelper.isAStudioSession(c.provider, c.conversationId, c.boundPid) &&
                !c.pinned &&
                (c.conversationId.isBlank() || c.conversationId !in promotedAStudioIds)

        val allowFoldAStudio = q.isEmpty() &&
            activeRoleKey.isEmpty() &&
            activeAttentionFilter == Wave3AndroidLogic.AttentionFilterMode.NONE
        val primaryChatTabs = if (allowFoldAStudio) chatTabs.filter { !isFoldedAStudioTab(it) } else chatTabs
        val foldedAStudioTabs = if (allowFoldAStudio) chatTabs.filter { isFoldedAStudioTab(it) } else emptyList()
        val allUnboundHistoryRaw = sortedUnboundHistory(payload).filter { c ->
            RoleFilterLogic.matchesRoleFilter(c.role, activeRoleKey)
        }
        val foldedAStudioHist = if (allowFoldAStudio) allUnboundHistoryRaw.filter { isFoldedAStudioConv(it) } else emptyList()
        val totalFoldedAStudio = foldedAStudioTabs.size + foldedAStudioHist.size

        if (primaryChatTabs.isNotEmpty()) {
            primaryChatTabs.forEach { t ->
                val draft = ChatSessionStore.resolveDraftPreviewForHome(t.conversationId, t.wtPid, t.draftText, t.draftUpdatedAt, hostId)
                val hit = if (hasServerHits) {
                    serverSearchHitsByConvId[t.conversationId] ?: serverSearchHitsByPid[t.wtPid]
                } else null
                val dismissing = dismissStateLockKey(hostId, t.conversationId, t.wtPid) in dismissingStateKeys
                val teamLabel = t.team?.takeIf { it.memberCount >= 2 }
                    ?.let { UiFormatHelper.formatTeamCompactLabel(it, verbose = false, activeTabs = payload.tabs) }
                    .orEmpty()
                rows.add(
                    ListRow.TabRow(
                        tab = t,
                        draftPreview = draft,
                        searchHit = hit,
                        searchHighlightQuery = if (hit != null) searchQuery else "",
                        isDismissingState = dismissing,
                        teamBadgeLabel = teamLabel
                    )
                )
            }
        }
        if (totalFoldedAStudio > 0) {
            rows.add(ListRow.AStudioFolderHeader(count = totalFoldedAStudio, expanded = isAStudioFolderExpanded))
            if (isAStudioFolderExpanded) {
                foldedAStudioTabs.forEach { t ->
                    val draft = ChatSessionStore.resolveDraftPreviewForHome(t.conversationId, t.wtPid, t.draftText, t.draftUpdatedAt, hostId)
                    val dismissing = dismissStateLockKey(hostId, t.conversationId, t.wtPid) in dismissingStateKeys
                    val teamLabel = t.team?.takeIf { it.memberCount >= 2 }
                        ?.let { UiFormatHelper.formatTeamCompactLabel(it, verbose = false, activeTabs = payload.tabs) }
                        .orEmpty()
                    rows.add(ListRow.TabRow(t, draft, isDismissingState = dismissing, teamBadgeLabel = teamLabel))
                }
                foldedAStudioHist.forEach { c ->
                    val draft = ChatSessionStore.resolveDraftPreviewForHome(c.conversationId, c.boundPid, c.draftText, c.draftUpdatedAt, hostId)
                    rows.add(ListRow.HistoryRow(c, isHidden = false, draftPreview = draft, allowSwipe = false))
                }
            }
        }
        val otherTabs = payload.tabs.filter { t ->
            if (t.hasAgy) return@filter false
            if (!Wave3AndroidLogic.matchesAttentionFilter(t, activeAttentionFilter)) return@filter false
            if (!RoleFilterLogic.matchesRoleFilter(t.role, activeRoleKey)) return@filter false
            q.isEmpty() ||
                matchesAliasQuery(t.alias, q) ||
                t.title.lowercase(Locale.ROOT).contains(q) ||
                t.cwd.lowercase(Locale.ROOT).contains(q) ||
                t.stateReason.lowercase(Locale.ROOT).contains(q) ||
                matchesRoleQuery(t.role, q)
        }.sortedWith(tabComparator)
        if (otherTabs.isNotEmpty()) {
            rows.add(ListRow.Header("other_tabs", "其他活跃终端（右滑置顶 · 长按更多）"))
            otherTabs.forEach { t ->
                val dismissing = dismissStateLockKey(hostId, t.conversationId, t.wtPid) in dismissingStateKeys
                rows.add(ListRow.TabRow(t, "", isDismissingState = dismissing))
            }
        }
        val allUnboundHistory = if (activeAttentionFilter != Wave3AndroidLogic.AttentionFilterMode.NONE) {
            emptyList()
        } else if (q.isEmpty() && activeRoleKey.isEmpty()) {
            allUnboundHistoryRaw.filter { !isFoldedAStudioConv(it) }
        } else {
            allUnboundHistoryRaw
        }
        val unboundById = allUnboundHistory.associateBy { it.conversationId }
        val history: List<AgyConversationSummary> = if (q.isEmpty()) {
            allUnboundHistory
        } else {
            val localMatches = allUnboundHistory.filter { c ->
                val code = UiFormatHelper.shortSessionCode(c.conversationId)
                val contentHit = hasServerHits && serverSearchHitsByConvId.containsKey(c.conversationId)
                contentHit ||
                    matchesAliasQuery(c.alias, q) ||
                    c.title.lowercase(Locale.ROOT).contains(q) ||
                    c.provider.lowercase(Locale.ROOT).contains(q) ||
                    c.preview.lowercase(Locale.ROOT).contains(q) ||
                    matchesRoleQuery(c.role, q) ||
                    (code.isNotEmpty() && (code.contains(q) || (qBare.isNotEmpty() && code.removePrefix("#").contains(qBare))))
            }
            if (!hasServerHits || serverSearchHitsOrdered.isEmpty()) {
                localMatches
            } else {
                val merged = ArrayList<AgyConversationSummary>(localMatches.size + serverSearchHitsOrdered.size)
                val seenIds = HashSet<String>(localMatches.size + serverSearchHitsOrdered.size)
                for (c in localMatches) {
                    if (seenIds.add(c.conversationId)) merged.add(c)
                }
                for (hit in serverSearchHitsOrdered) {
                    if (hit.conversationId in activeTabConvIds || (hit.boundPid > 0L && hit.boundPid in activeTabPids)) {
                        continue
                    }
                    if (!seenIds.add(hit.conversationId)) continue
                    val existing = unboundById[hit.conversationId]
                    if (existing != null) {
                        merged.add(existing)
                    } else {
                        merged.add(
                            AgyConversationSummary(
                                conversationId = hit.conversationId,
                                provider = hit.provider,
                                title = hit.title,
                                preview = hit.snippet,
                                updatedAt = hit.updatedAt,
                                lastActiveAt = hit.lastActiveAt,
                                pinned = false,
                                pinnedAt = 0L,
                                messageCount = hit.matchCount.coerceAtLeast(1),
                                boundPid = 0L,
                                runState = "idle"
                            )
                        )
                    }
                }
                merged
            }
        }
        val hiddenIds = ChatSessionStore.getHiddenHistoryIds(hostId)

        if (q.isNotEmpty()) {
            if (history.isNotEmpty()) {
                rows.add(ListRow.Header("history_search", "历史对话（匹配 ${history.size} 条）"))
                history.forEach { c ->
                    val draft = ChatSessionStore.resolveDraftPreviewForHome(c.conversationId, c.boundPid, c.draftText, c.draftUpdatedAt, hostId)
                    val hit = if (hasServerHits) serverSearchHitsByConvId[c.conversationId] else null
                    rows.add(
                        ListRow.HistoryRow(
                            conv = c,
                            isHidden = c.conversationId in hiddenIds,
                            draftPreview = draft,
                            searchHit = hit,
                            searchHighlightQuery = if (hit != null) searchQuery else "",
                            allowSwipe = false
                        )
                    )
                }
            }
            if (isServerSearching && serverSearchSupported && shouldTriggerServerSearch(searchQuery)) {
                rows.add(ListRow.Header("searching_content", "正在检索全部会话正文..."))
            }
        } else if (history.isNotEmpty()) {
            if (fromLiveFetch) {
                val liveIds = history.mapTo(HashSet(history.size)) { it.conversationId }
                expandedHistoryIds.retainAll(liveIds)
            }
            // Slice the default recent window BEFORE applying folded-history filters so
            // folding a conversation shrinks the visible list instead of backfilling
            // older items out of "more history".
            val recentWindow = history.take(INITIAL_HISTORY_LIMIT)
            val recentHiddenCount = recentWindow.count { it.conversationId in hiddenIds }
            val primaryHistory = recentWindow.filter { it.conversationId !in hiddenIds }
            val primaryIds = primaryHistory.mapTo(HashSet()) { it.conversationId }
            expandedHistoryIds.removeAll(primaryIds)
            val morePool = history.filter { it.conversationId !in primaryIds }
            val expandedFromMore = morePool.filter { it.conversationId in expandedHistoryIds }
            val remainingMore = (morePool.size - expandedFromMore.size).coerceAtLeast(0)

            rows.add(ListRow.Header("history", "历史对话（共 ${history.size} 条）"))
            primaryHistory.forEach { c ->
                val draft = ChatSessionStore.resolveDraftPreviewForHome(c.conversationId, c.boundPid, c.draftText, c.draftUpdatedAt, hostId)
                rows.add(ListRow.HistoryRow(c, isHidden = false, draftPreview = draft))
            }
            expandedFromMore.forEach { c ->
                val draft = ChatSessionStore.resolveDraftPreviewForHome(c.conversationId, c.boundPid, c.draftText, c.draftUpdatedAt, hostId)
                rows.add(ListRow.HistoryRow(c, isHidden = c.conversationId in hiddenIds, draftPreview = draft))
            }
            if (remainingMore > 0) {
                rows.add(
                    ListRow.LoadMoreHistory(
                        remaining = remainingMore,
                        hiddenCount = recentHiddenCount
                    )
                )
            } else if (expandedFromMore.isNotEmpty()) {
                rows.add(
                    ListRow.LoadMoreHistory(
                        remaining = 0,
                        hiddenCount = recentHiddenCount
                    )
                )
            }
        } else if (fromLiveFetch) {
            expandedHistoryIds.clear()
        }

        updateAttentionSummaryBar(
            counts = attnCounts,
            activeChatCount = primaryChatTabs.size,
            isSearching = q.isNotEmpty()
        )
        adapter.submit(rows)
        syncListBadgeTicker()
        if (rows.isNotEmpty()) {
            renderHomeContentMode(HomeContentMode.LIST)
            if (fromLiveFetch && q.isEmpty()) {
                scheduleSkeletonBlueprintCapture(hostId)
            }
        } else if (q.isNotEmpty() && isServerSearching) {
            renderHomeContentMode(
                mode = HomeContentMode.SEARCHING_REMOTE,
                title = "正在搜索云端历史…",
                subtitle = "正在检索包含「$searchQuery」的历史会话",
                visualType = EmptyVisualType.PROGRESS
            )
        } else if (q.isNotEmpty()) {
            renderHomeContentMode(
                mode = HomeContentMode.EMPTY_SEARCH,
                title = "未找到相关会话",
                subtitle = "没有包含「$searchQuery」的终端或历史对话",
                visualType = EmptyVisualType.ICON,
                iconRes = R.drawable.ic_search,
                iconTintRes = R.color.text_muted,
                secondaryText = "清空搜索",
                onSecondary = {
                    binding.etSearch.setText("")
                    binding.etSearch.requestFocus()
                }
            )
        } else if (activeRoleKey.isNotEmpty() || activeAttentionFilter != Wave3AndroidLogic.AttentionFilterMode.NONE) {
            renderHomeContentMode(
                mode = HomeContentMode.EMPTY_SEARCH,
                title = "当前筛选无匹配会话",
                subtitle = "当前角色或状态筛选条件下没有匹配的会话",
                visualType = EmptyVisualType.ICON,
                iconRes = R.drawable.ic_search,
                iconTintRes = R.color.text_muted,
                secondaryText = "清空筛选",
                onSecondary = {
                    selectedRoleFilterKey = ""
                    selectedAttentionFilter = Wave3AndroidLogic.AttentionFilterMode.NONE
                    latestPayload?.let { renderPayload(it) }
                }
            )
        } else {
            if (fromLiveFetch) {
                clearSkeletonBlueprint(hostId)
            }
            renderHomeContentMode(
                mode = HomeContentMode.EMPTY_CONVERSATIONS,
                title = "暂无终端会话",
                subtitle = "在电脑打开终端，或直接从手机发起一个新对话",
                visualType = EmptyVisualType.ICON,
                iconRes = R.drawable.ic_terminal,
                iconTintRes = R.color.accent_blue,
                primaryText = "新建对话",
                onPrimary = { showNewChatDialog() }
            )
        }
        updateRoundtableBanner()
    }

    private fun matchesRoleQuery(role: SessionRoleSummary?, lowerQuery: String): Boolean {
        if (role == null || lowerQuery.isEmpty()) return false
        return role.badge.lowercase(Locale.ROOT).contains(lowerQuery) ||
            role.name.lowercase(Locale.ROOT).contains(lowerQuery) ||
            role.roleId.lowercase(Locale.ROOT).contains(lowerQuery)
    }

    private fun matchesAliasQuery(alias: String, lowerQuery: String): Boolean {
        val clean = alias.trim().lowercase(Locale.ROOT)
        if (clean.isEmpty() || lowerQuery.isEmpty()) return false
        val qNoAt = lowerQuery.removePrefix("@")
        return clean.contains(lowerQuery) ||
            "@$clean".contains(lowerQuery) ||
            (qNoAt.isNotEmpty() && clean.contains(qNoAt))
    }

    private fun openSessionAliasSheetForTab(tab: AgyTabSummary, focusAlias: Boolean = true) {
        openSessionAliasSheet(
            conversationId = tab.conversationId,
            wtPid = tab.wtPid,
            currentTitle = tab.title,
            currentAlias = tab.alias,
            focusAlias = focusAlias
        )
    }

    private fun openSessionAliasSheetForHistory(conv: AgyConversationSummary, focusAlias: Boolean = true) {
        openSessionAliasSheet(
            conversationId = conv.conversationId,
            wtPid = conv.boundPid,
            currentTitle = conv.title,
            currentAlias = conv.alias,
            focusAlias = focusAlias
        )
    }

    private fun openSessionAliasSheet(
        conversationId: String,
        wtPid: Long,
        currentTitle: String,
        currentAlias: String,
        focusAlias: Boolean = true
    ) {
        if (isFinishing || isDestroyed) return
        val app = AgyChatApp.instance
        val reqHostId = app.getActiveHostId()
        val reqEpoch = app.currentHostEpoch()
        if (reqHostId.isBlank()) return
        adapter.closeOpenSwipe(animate = false)
        runCatching { activeAliasSheet?.dismiss() }
        var createdSheet: com.google.android.material.bottomsheet.BottomSheetDialog? = null
        createdSheet = SessionAliasSheetHelper.show(
            activity = this,
            scope = scope,
            conversationId = conversationId,
            wtPid = wtPid,
            currentTitle = currentTitle,
            currentAlias = currentAlias,
            focusAlias = focusAlias,
            onAliasChanged = { newAlias, clearOwnerConvId, clearOwnerPid ->
                if (isFinishing || isDestroyed ||
                    app.getActiveHostId() != reqHostId ||
                    app.currentHostEpoch() != reqEpoch
                ) {
                    return@show
                }
                val cid = conversationId.trim()
                val ownerCid = clearOwnerConvId.trim()
                val cleanNewAlias = newAlias.trim()
                latestPayload?.let { cur ->
                    val updated = cur.copy(
                        tabs = cur.tabs.map { t ->
                            val isSelf = (cid.isNotEmpty() && t.conversationId == cid) || (wtPid > 0L && t.wtPid == wtPid)
                            val isOldOwner = !isSelf && (
                                (ownerCid.isNotEmpty() && t.conversationId == ownerCid) ||
                                    (clearOwnerPid > 0L && t.wtPid == clearOwnerPid) ||
                                    (cleanNewAlias.isNotEmpty() && t.alias.trim().equals(cleanNewAlias, ignoreCase = true))
                                )
                            when {
                                isSelf -> t.copy(alias = cleanNewAlias)
                                isOldOwner -> t.copy(alias = "")
                                else -> t
                            }
                        },
                        conversations = cur.conversations.map { c ->
                            val isSelfConv = cid.isNotEmpty() && c.conversationId == cid
                            val isOldOwnerConv = !isSelfConv && (
                                (ownerCid.isNotEmpty() && c.conversationId == ownerCid) ||
                                    (cleanNewAlias.isNotEmpty() && c.alias.trim().equals(cleanNewAlias, ignoreCase = true))
                                )
                            when {
                                isSelfConv -> c.copy(alias = cleanNewAlias)
                                isOldOwnerConv -> c.copy(alias = "")
                                else -> c
                            }
                        }
                    )
                    ChatSessionStore.putCachedConversations(reqHostId, updated)
                    renderPayload(updated)
                }
                loadConversations(showErrors = false, force = true)
            },
            onTitleChanged = { newTitle ->
                if (isFinishing || isDestroyed ||
                    app.getActiveHostId() != reqHostId ||
                    app.currentHostEpoch() != reqEpoch
                ) {
                    return@show
                }
                val cid = conversationId.trim()
                latestPayload?.let { cur ->
                    val updated = cur.copy(
                        tabs = cur.tabs.map { t ->
                            val match = (cid.isNotEmpty() && t.conversationId == cid) || (wtPid > 0L && t.wtPid == wtPid)
                            if (match) t.copy(title = newTitle) else t
                        },
                        conversations = cur.conversations.map { c ->
                            if (cid.isNotEmpty() && c.conversationId == cid) c.copy(title = newTitle) else c
                        }
                    )
                    ChatSessionStore.putCachedConversations(reqHostId, updated)
                    renderPayload(updated)
                }
                loadConversations(showErrors = false, force = true)
            },
            onDismiss = {
                if (activeAliasSheet === createdSheet) {
                    activeAliasSheet = null
                }
            }
        )
        activeAliasSheet = createdSheet
    }

    private fun openSessionRoleSheetForTab(tab: AgyTabSummary) {
        val provider = SlashCompletionHelper.effectiveProvider(tab)
        openSessionRoleSheet(
            conversationId = tab.conversationId,
            wtPid = tab.wtPid,
            sessionTitle = tab.title.ifBlank { "PID ${tab.wtPid}" },
            cliProvider = provider,
            currentRole = tab.role
        )
    }

    private fun openSessionRoleSheetForHistory(conv: AgyConversationSummary) {
        val provider = conv.provider.ifBlank {
            if (conv.conversationId.contains(':')) conv.conversationId.substringBefore(':').trim() else ""
        }
        openSessionRoleSheet(
            conversationId = conv.conversationId,
            wtPid = conv.boundPid,
            sessionTitle = conv.title.ifBlank { conv.conversationId.substringAfter(':').take(8) },
            cliProvider = provider,
            currentRole = conv.role
        )
    }

    private fun openSessionRoleSheet(
        conversationId: String,
        wtPid: Long,
        sessionTitle: String,
        cliProvider: String,
        currentRole: SessionRoleSummary?
    ) {
        if (isFinishing || isDestroyed) return
        val app = AgyChatApp.instance
        val reqHostId = app.getActiveHostId()
        val reqEpoch = app.currentHostEpoch()
        if (reqHostId.isBlank()) return
        adapter.closeOpenSwipe(animate = false)
        activeRoleSheet?.dismiss()
        activeRoleSheet = SessionRoleSheetHelper.show(
            activity = this,
            scope = scope,
            conversationId = conversationId,
            wtPid = wtPid,
            sessionTitle = sessionTitle,
            cliProvider = cliProvider,
            currentRole = currentRole,
            onRoleSaved = { newRole ->
                if (isFinishing || isDestroyed ||
                    app.getActiveHostId() != reqHostId ||
                    app.currentHostEpoch() != reqEpoch
                ) {
                    return@show
                }
                val cid = conversationId.trim()
                latestPayload?.let { cur ->
                    val updated = cur.copy(
                        tabs = cur.tabs.map { t ->
                            val match = (cid.isNotEmpty() && t.conversationId == cid) || (wtPid > 0L && t.wtPid == wtPid)
                            if (match) t.copy(role = newRole) else t
                        },
                        conversations = cur.conversations.map { c ->
                            if (cid.isNotEmpty() && c.conversationId == cid) c.copy(role = newRole) else c
                        }
                    )
                    ChatSessionStore.putCachedConversations(reqHostId, updated)
                    renderPayload(updated)
                }
                loadConversations(showErrors = false, force = true)
            }
        )
    }

    private fun dismissStateLockKey(hostId: String, conversationId: String, wtPid: Long): String {
        val cid = conversationId.trim()
        return when {
            cid.isNotEmpty() -> "$hostId::cid:$cid"
            wtPid > 0L -> "$hostId::pid:$wtPid"
            else -> ""
        }
    }

    private fun updateAttentionSummaryBar(
        counts: Wave3AndroidLogic.AttentionCounts,
        activeChatCount: Int,
        isSearching: Boolean
    ) {
        val barState = HomeActiveHeaderBarLogic.resolveBarState(
            activeChatCount = activeChatCount,
            isSearching = isSearching,
            counts = counts,
            selectedFilter = selectedAttentionFilter
        )
        if (!barState.visible) {
            lastAttentionStripSig = ""
            binding.barAttentionSummary.visibility = View.GONE
            binding.llAttentionStrip.removeAllViews()
            return
        }
        binding.barAttentionSummary.visibility = View.VISIBLE
        if (binding.tvActiveSectionTitle.text?.toString() != barState.title) {
            binding.tvActiveSectionTitle.text = barState.title
        }
        if (barState.pills.isEmpty()) {
            lastAttentionStripSig = ""
            binding.hsvAttentionStrip.visibility = View.GONE
            if (binding.llAttentionStrip.childCount > 0) {
                binding.llAttentionStrip.removeAllViews()
            }
            return
        }
        binding.hsvAttentionStrip.visibility = View.VISIBLE
        val night = ThemeHelper.isNightMode(this)
        val sig = "${counts.urgent}|${counts.running}|${counts.error}|${selectedAttentionFilter.wireKey}|$night"
        if (sig == lastAttentionStripSig && binding.llAttentionStrip.childCount == barState.pills.size) return
        lastAttentionStripSig = sig
        binding.llAttentionStrip.removeAllViews()

        val dp = resources.displayMetrics.density
        val insetV = (5 * dp).toInt()
        val padH = (10 * dp).toInt()
        val padV = (9 * dp).toInt()
        val gapPx = (6 * dp).toInt()
        val rippleBlue = ContextCompat.getColor(this, R.color.fed_ripple_blue)

        fun addAttentionPill(
            pill: HomeActiveHeaderBarLogic.PillSpec,
            marginEndPx: Int
        ) {
            val (fgColor, bgColor, activeBgColor, activeFgColor) = when (pill.mode) {
                Wave3AndroidLogic.AttentionFilterMode.URGENT -> intArrayOf(
                    Color.parseColor(if (night) "#FBBF24" else "#92400E"),
                    Color.parseColor(if (night) "#24F59E0B" else "#FFFBEB"),
                    Color.parseColor(if (night) "#FBBF24" else "#92400E"),
                    if (night) Color.parseColor("#0F172A") else Color.WHITE
                )
                Wave3AndroidLogic.AttentionFilterMode.RUNNING -> intArrayOf(
                    Color.parseColor(if (night) "#A5B4FC" else "#4338CA"),
                    Color.parseColor(if (night) "#246366F1" else "#EEF2FF"),
                    Color.parseColor(if (night) "#A5B4FC" else "#4338CA"),
                    if (night) Color.parseColor("#0F172A") else Color.WHITE
                )
                Wave3AndroidLogic.AttentionFilterMode.ERROR -> intArrayOf(
                    Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"),
                    Color.parseColor(if (night) "#29EF4444" else "#FEF2F2"),
                    Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"),
                    if (night) Color.parseColor("#0F172A") else Color.WHITE
                )
                Wave3AndroidLogic.AttentionFilterMode.NONE -> return
            }
            val active = pill.selected
            val fill = if (active) activeBgColor else bgColor
            val fg = if (active) activeFgColor else fgColor
            val content = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 999f * dp
                setColor(fill)
                if (!active) {
                    setStroke(
                        (1 * dp).toInt().coerceAtLeast(1),
                        androidx.core.graphics.ColorUtils.setAlphaComponent(fgColor, if (night) 76 else 52)
                    )
                }
            }
            val mask = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 999f * dp
                setColor(Color.WHITE)
            }
            val ripple = android.graphics.drawable.RippleDrawable(
                android.content.res.ColorStateList.valueOf(rippleBlue),
                content,
                mask
            )
            val tv = TextView(this).apply {
                text = pill.displayLabel
                textSize = 12f
                fontFeatureSettings = "tnum"
                setTypeface(null, Typeface.BOLD)
                maxLines = 1
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                setTextColor(fg)
                background = android.graphics.drawable.InsetDrawable(ripple, 0, insetV, 0, insetV)
                setPadding(padH, padV, padH, padV)
                isClickable = true
                isFocusable = true
                contentDescription = pill.contentDescription
                setOnClickListener {
                    selectedAttentionFilter = if (selectedAttentionFilter == pill.mode) {
                        Wave3AndroidLogic.AttentionFilterMode.NONE
                    } else {
                        pill.mode
                    }
                    latestPayload?.let { renderPayload(it) }
                }
            }
            binding.llAttentionStrip.addView(
                tv,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginEnd = marginEndPx
                }
            )
        }

        barState.pills.forEachIndexed { idx, pill ->
            addAttentionPill(pill, marginEndPx = if (idx == barState.pills.lastIndex) 0 else gapPx)
        }
    }

    /**
     * Strict single-slot Roundtable 3.0 Home entry bar:
     * - 0 active & no unread recent DONE -> GONE (0dp).
     * - 1 active -> compact Morandi indigo bar, tap opens room directly.
     * - 2+ active -> STILL 1 bar + `+N 场` 44dp InsetDrawable badge (tap opens Hub).
     * - 0 active + unread recent DONE -> same single slot in emerald with dismiss button.
     */
    private fun updateRoundtableBanner() {
        if (!::binding.isInitialized) return
        val app = AgyChatApp.instance
        val hostId = app.getActiveHostId()
        val hostEpoch = app.currentHostEpoch()
        if (hostId.isBlank() ||
            currentContentMode == HomeContentMode.WELCOME_SETUP ||
            currentContentMode == HomeContentMode.PAIRING ||
            currentContentMode == HomeContentMode.AUTH_REQUIRED ||
            currentContentMode == HomeContentMode.HOST_OFFLINE ||
            currentContentMode == HomeContentMode.CONNECT_ERROR ||
            currentContentMode == HomeContentMode.SKELETON_LOADING
        ) {
            lastRoundtableBannerSig = ""
            binding.barRoundtableBanner.visibility = View.GONE
            return
        }

        val overviews = ChatSessionStore.getCachedActiveRoundtables(hostId)
        val seenMap = ChatSessionStore.getSeenRoundtableSummaryMap(hostId)
        val dismissedMap = ChatSessionStore.getDismissedDoneRoundtableMap(hostId)
        val state = RoundtableV2Logic.computeHomeSingleSlotBanner(
            overviews = overviews,
            seenSummaryAtById = seenMap,
            dismissedDoneAtById = dismissedMap,
            nowMs = System.currentTimeMillis()
        )
        if (state.mode == RoundtableV2Logic.HomeBannerMode.HIDDEN) {
            lastRoundtableBannerSig = ""
            binding.barRoundtableBanner.visibility = View.GONE
            binding.llRoundtableBannerMain.setOnClickListener(null)
            binding.btnRoundtableBannerExtra.setOnClickListener(null)
            binding.btnRoundtableBannerDismiss.setOnClickListener(null)
            return
        }

        val night = ThemeHelper.isNightMode(this)
        val sig = "$hostId|$hostEpoch|${state.mode}|${state.primaryRoundtableId}|${state.titleText}|${state.roundBadgeText}|${state.extraBadgeText}|${state.subtitleText}|${state.actionLabel}|${state.showDismissButton}|$night"
        binding.barRoundtableBanner.visibility = View.VISIBLE
        if (sig == lastRoundtableBannerSig) return
        lastRoundtableBannerSig = sig

        val dp = resources.displayMetrics.density
        val isUnreadDone = state.mode == RoundtableV2Logic.HomeBannerMode.UNREAD_DONE

        val shellFill = Color.parseColor(
            when {
                isUnreadDone && night -> "#0D2B22"
                isUnreadDone -> "#ECFDF5"
                night -> "#1A1B2E"
                else -> "#F5F4FC"
            }
        )
        val shellStroke = Color.parseColor(
            when {
                isUnreadDone && night -> "#059669"
                isUnreadDone -> "#6EE7B7"
                night -> "#4338CA"
                else -> "#C7D2FE"
            }
        )
        val accentBarColor = Color.parseColor(
            when {
                isUnreadDone && night -> "#34D399"
                isUnreadDone -> "#059669"
                night -> "#818CF8"
                else -> "#6366F1"
            }
        )
        val accentFg = Color.parseColor(
            when {
                isUnreadDone && night -> "#6EE7B7"
                isUnreadDone -> "#047857"
                night -> "#A5B4FC"
                else -> "#4338CA"
            }
        )
        val pillBg = Color.parseColor(
            when {
                isUnreadDone && night -> "#113B2E"
                isUnreadDone -> "#D1FAE5"
                night -> "#272459"
                else -> "#EEF2FF"
            }
        )
        val rippleCol = ContextCompat.getColor(this, R.color.fed_ripple_blue)

        binding.barRoundtableBanner.background = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 12f * dp
            setColor(shellFill)
            setStroke((1 * dp).toInt().coerceAtLeast(1), shellStroke)
        }
        binding.barRoundtableBanner.clipToOutline = true
        binding.viewRoundtableAccentBar.setBackgroundColor(accentBarColor)

        val mainRippleMask = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            setColor(Color.WHITE)
        }
        binding.llRoundtableBannerMain.background = android.graphics.drawable.RippleDrawable(
            android.content.res.ColorStateList.valueOf(rippleCol),
            null,
            mainRippleMask
        )
        binding.llRoundtableBannerMain.setPadding(
            (10 * dp).toInt(),
            (8 * dp).toInt(),
            (8 * dp).toInt(),
            (8 * dp).toInt()
        )

        binding.ivRoundtableBannerIcon.setImageDrawable(
            FedUiHelper.buildTintedIcon(this, R.drawable.ic_roundtable, accentFg, 15f)
        )
        binding.viewRoundtableBannerDot.background = GradientDrawable().apply {
            shape = GradientDrawable.OVAL
            setColor(accentBarColor)
        }

        binding.tvRoundtableBannerTitle.text = state.titleText
        binding.tvRoundtableBannerSubtitle.text = state.subtitleText
        binding.tvRoundtableBannerAction.text = state.actionLabel
        binding.tvRoundtableBannerAction.setTextColor(accentFg)

        binding.tvRoundtableBannerRound.text = state.roundBadgeText
        binding.tvRoundtableBannerRound.setTextColor(accentFg)
        binding.tvRoundtableBannerRound.background = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = 999f * dp
            setColor(pillBg)
        }
        binding.tvRoundtableBannerRound.setPadding(
            (7 * dp).toInt(),
            (2.5f * dp).toInt(),
            (7 * dp).toInt(),
            (2.5f * dp).toInt()
        )

        binding.llRoundtableBannerMain.contentDescription = "${state.titleText}，${state.subtitleText}，点击${state.actionLabel}"
        binding.llRoundtableBannerMain.setOnClickListener {
            if (isUnreadDone) {
                ChatSessionStore.markRoundtableSummarySeen(
                    hostId = hostId,
                    roundtableId = state.primaryRoundtableId,
                    updatedAtMs = if (state.primaryUpdatedAtMs > 0L) state.primaryUpdatedAtMs else System.currentTimeMillis()
                )
                lastRoundtableBannerSig = ""
                updateRoundtableBanner()
            }
            Wave3RoundtableSheetHelper.openRoundtableById(
                activity = this,
                scope = scope,
                roundtableId = state.primaryRoundtableId
            )
        }

        if (state.extraActiveCount > 0 && state.extraBadgeText.isNotEmpty()) {
            val insetV = (8 * dp).toInt()
            val extraContent = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 999f * dp
                setColor(pillBg)
                setStroke((1 * dp).toInt().coerceAtLeast(1), shellStroke)
            }
            val extraMask = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 999f * dp
                setColor(Color.WHITE)
            }
            val extraRipple = android.graphics.drawable.RippleDrawable(
                android.content.res.ColorStateList.valueOf(rippleCol),
                extraContent,
                extraMask
            )
            binding.btnRoundtableBannerExtra.visibility = View.VISIBLE
            binding.btnRoundtableBannerExtra.text = state.extraBadgeText
            binding.btnRoundtableBannerExtra.setTextColor(accentFg)
            binding.btnRoundtableBannerExtra.contentDescription = "另有 ${state.extraActiveCount} 场进行中的圆桌，点击查看全部圆桌"
            binding.btnRoundtableBannerExtra.background = android.graphics.drawable.InsetDrawable(extraRipple, 0, insetV, 0, insetV)
            binding.btnRoundtableBannerExtra.setPadding(
                (9 * dp).toInt(),
                (10 * dp).toInt(),
                (9 * dp).toInt(),
                (10 * dp).toInt()
            )
            binding.btnRoundtableBannerExtra.setOnClickListener {
                Wave3RoundtableSheetHelper.showRoundtableHubSheet(
                    activity = this,
                    scope = scope,
                    activeTabs = latestPayload?.tabs.orEmpty()
                )
            }
        } else {
            binding.btnRoundtableBannerExtra.visibility = View.GONE
            binding.btnRoundtableBannerExtra.setOnClickListener(null)
        }

        if (state.showDismissButton) {
            val insetV = (8 * dp).toInt()
            val dismissMask = GradientDrawable().apply {
                shape = GradientDrawable.OVAL
                setColor(Color.WHITE)
            }
            val dismissRipple = android.graphics.drawable.RippleDrawable(
                android.content.res.ColorStateList.valueOf(rippleCol),
                null,
                dismissMask
            )
            binding.btnRoundtableBannerDismiss.visibility = View.VISIBLE
            binding.btnRoundtableBannerDismiss.text = "✕\uFE0E"
            binding.btnRoundtableBannerDismiss.setTextColor(accentFg)
            binding.btnRoundtableBannerDismiss.background = android.graphics.drawable.InsetDrawable(dismissRipple, 0, insetV, 0, insetV)
            binding.btnRoundtableBannerDismiss.setPadding(
                (10 * dp).toInt(),
                (10 * dp).toInt(),
                (10 * dp).toInt(),
                (10 * dp).toInt()
            )
            binding.btnRoundtableBannerDismiss.setOnClickListener {
                ChatSessionStore.dismissDoneRoundtableBanner(
                    hostId = hostId,
                    roundtableId = state.primaryRoundtableId,
                    updatedAtMs = if (state.primaryUpdatedAtMs > 0L) state.primaryUpdatedAtMs else System.currentTimeMillis()
                )
                lastRoundtableBannerSig = ""
                updateRoundtableBanner()
            }
        } else {
            binding.btnRoundtableBannerDismiss.visibility = View.GONE
            binding.btnRoundtableBannerDismiss.setOnClickListener(null)
        }
    }

    private fun dismissTabState(tab: AgyTabSummary) {
        val app = AgyChatApp.instance
        val reqHostId = app.getActiveHostId()
        val reqEpoch = app.currentHostEpoch()
        if (reqHostId.isBlank()) return
        val cid = tab.conversationId.trim()
        val wtPid = tab.wtPid
        val lockKey = dismissStateLockKey(reqHostId, cid, wtPid)
        if (lockKey.isEmpty() || !dismissingStateKeys.add(lockKey)) return

        adapter.closeOpenSwipe(animate = false)
        latestPayload?.let { renderPayload(it) }

        val reqTag = HostTag(reqHostId, reqEpoch)
        scope.launch {
            try {
                val res = withContext(Dispatchers.IO) {
                    app.api.dismissSessionState(
                        conversationId = cid,
                        wtPid = wtPid,
                        seq = tab.stateSeq,
                        hostTag = reqTag
                    )
                }
                if (isFinishing || isDestroyed ||
                    app.getActiveHostId() != reqHostId ||
                    app.currentHostEpoch() != reqEpoch
                ) {
                    return@launch
                }
                val nextState = res.runState.ifBlank { SessionStateHelper.STATE_IDLE }
                val nextReason = res.stateReason
                val nextSeq = if (res.stateSeq > 0L) res.stateSeq else tab.stateSeq
                val nextReview = AgyJsonParser.normalizeReviewMeta(nextState, res.reviewKind, res.reviewTargetSeq)
                ChatSessionStore.syncSessionStateAcrossCaches(
                    hostId = reqHostId,
                    conversationId = cid,
                    wtPid = wtPid,
                    runState = nextState,
                    stateReason = nextReason,
                    stateSeq = nextSeq,
                    reviewKind = nextReview.reviewKind,
                    reviewTargetSeq = nextReview.reviewTargetSeq
                )
                SessionNotifier.syncStateFromWs(reqHostId, wtPid, cid, nextState)
                latestPayload?.let { cur ->
                    val updated = cur.copy(
                        tabs = cur.tabs.map { t ->
                            val match = (cid.isNotEmpty() && t.conversationId == cid) || (wtPid > 0L && t.wtPid == wtPid)
                            if (match) {
                                t.copy(
                                    runState = nextState,
                                    stateReason = nextReason,
                                    stateSeq = nextSeq,
                                    reviewKind = nextReview.reviewKind,
                                    reviewTargetSeq = nextReview.reviewTargetSeq
                                )
                            } else t
                        },
                        conversations = cur.conversations.map { c ->
                            val match = (cid.isNotEmpty() && c.conversationId == cid) || (wtPid > 0L && c.boundPid == wtPid)
                            if (match) {
                                c.copy(
                                    runState = nextState,
                                    stateReason = nextReason,
                                    stateSeq = nextSeq,
                                    reviewKind = nextReview.reviewKind,
                                    reviewTargetSeq = nextReview.reviewTargetSeq
                                )
                            } else c
                        }
                    )
                    ChatSessionStore.putCachedConversations(reqHostId, updated)
                    renderPayload(updated)
                }
                val toastMsg = if (nextState == SessionStateHelper.STATE_NEEDS_REVIEW && nextReason.isNotBlank()) {
                    "当前存在待处理的「$nextReason」，请先完成确认"
                } else {
                    "已标记为空闲"
                }
                Toast.makeText(this@MainActivity, toastMsg, Toast.LENGTH_SHORT).show()
                loadConversations(showErrors = false, force = true)
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (t is HostSwitchingException) return@launch
                if (isFinishing || isDestroyed ||
                    app.getActiveHostId() != reqHostId ||
                    app.currentHostEpoch() != reqEpoch
                ) {
                    return@launch
                }
                Toast.makeText(this@MainActivity, "标为空闲失败：${t.message ?: "网络异常"}", Toast.LENGTH_LONG).show()
            } finally {
                if (app.currentHostEpoch() == reqEpoch) {
                    dismissingStateKeys.remove(lockKey)
                }
                if (!isFinishing && !isDestroyed &&
                    app.getActiveHostId() == reqHostId &&
                    app.currentHostEpoch() == reqEpoch
                ) {
                    latestPayload?.let { renderPayload(it) }
                }
            }
        }
    }

    // =========================================================================
    // Multi-Host Switcher & Management Sheet
    // =========================================================================

    private fun showHostManagerSheet() {
        val app = AgyChatApp.instance
        val dp = resources.displayMetrics.density
        val hosts = app.listHosts()
        val activeId = app.getActiveHostId()

        val showBack = GlobalMoreSheetHelper.willHaveBackParent(this, "host_manager")
        hostManagerSheet = null
        val (sheet, root) = ThemeHelper.createStyledSheet(this)
        hostManagerSheet = sheet
        root.addView(
            ThemeHelper.createSheetHeader(
                context = this,
                title = "切换与管理主机",
                subtitle = if (hosts.isEmpty()) "支持同时管理多台 Windows / macOS / Linux 电脑" else "已保存 ${hosts.size} 台主机 · 点击快速切换",
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(this) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(this) }
            )
        )

        val listBox = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (4 * dp).toInt(), 0, (4 * dp).toInt())
        }

        if (hosts.isEmpty()) {
            val emptyTv = TextView(this).apply {
                text = "尚未添加任何主机。\n请在 Windows / macOS / Linux 电脑上运行 iflyterm pair --relay 后扫码添加。"
                textSize = 13f
                setTextColor(ContextCompat.getColor(this@MainActivity, R.color.text_secondary))
                setBackgroundResource(R.drawable.bg_tool_card)
                setPadding((14 * dp).toInt(), (14 * dp).toInt(), (14 * dp).toInt(), (14 * dp).toInt())
            }
            listBox.addView(emptyTv)
        } else {
            for (h in hosts) {
                val isCurrent = h.id == activeId
                val card = LinearLayout(this).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    setBackgroundResource(if (isCurrent) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
                    setPadding((12 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        GlobalMoreSheetHelper.dismissAllMenuSheets(this@MainActivity)
                        if (!isCurrent) {
                            app.switchActiveHost(h.id)
                            Toast.makeText(this@MainActivity, "已切换至：${h.name}", Toast.LENGTH_SHORT).show()
                        }
                    }
                }

                val badge = TextView(this).apply {
                    text = h.osBadge()
                    textSize = 11f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(this@MainActivity, if (isCurrent) R.color.accent_blue else R.color.text_secondary))
                    setBackgroundResource(R.drawable.bg_pill)
                    setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
                }
                card.addView(badge, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginEnd = (10 * dp).toInt()
                })

                val hHealth = app.getServerHealth(h.id)
                val upSt = ServerUpgradeManager.getHostStatus(h.id, hHealth)
                val hasFrozen = hHealth != null && hHealth.frozenVersions.isNotEmpty()
                val hasRollback = hHealth?.lastRollback != null
                val hasWarning = upSt.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED || hasFrozen || hasRollback
                val amberColor = ContextCompat.getColor(this@MainActivity, R.color.status_amber)
                val blueColor = ContextCompat.getColor(this@MainActivity, R.color.accent_blue)

                val infoCol = LinearLayout(this).apply {
                    orientation = LinearLayout.VERTICAL
                }
                val tvName = TextView(this).apply {
                    val baseName = if (isCurrent) "● ${h.name}" else h.name
                    if (hasWarning) {
                        val sb = SpannableStringBuilder("$baseName ")
                        val s = sb.length
                        sb.append("⚠\uFE0E")
                        sb.setSpan(ForegroundColorSpan(amberColor), s, sb.length, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
                        text = sb
                    } else {
                        text = baseName
                    }
                    textSize = 14.5f
                    setTypeface(typeface, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(this@MainActivity, if (isCurrent) R.color.accent_blue else R.color.text_primary))
                    maxLines = 1
                    ellipsize = android.text.TextUtils.TruncateAt.END
                }
                val tvSub = TextView(this).apply {
                    text = h.shortSummary()
                    textSize = 11.5f
                    setTextColor(ContextCompat.getColor(this@MainActivity, R.color.text_muted))
                    maxLines = 1
                    ellipsize = android.text.TextUtils.TruncateAt.END
                    setPadding(0, (2 * dp).toInt(), 0, 0)
                }
                infoCol.addView(tvName)
                infoCol.addView(tvSub)
                if (!isCurrent) {
                    val otherCached = ChatSessionStore.getCachedConversations(h.id)
                    if (otherCached != null) {
                        val otherAtt = Wave3AndroidLogic.computeAttentionCounts(otherCached.tabs)
                        if (otherAtt.error > 0 || otherAtt.urgent > 0) {
                            val isNightAtt = ThemeHelper.isNightMode(this@MainActivity)
                            val attRow = LinearLayout(this).apply {
                                orientation = LinearLayout.HORIZONTAL
                                gravity = Gravity.CENTER_VERTICAL
                                setPadding(0, (4 * dp).toInt(), 0, 0)
                            }
                            fun makeAttPill(label: String, fgHex: String, bgHex: String): TextView = TextView(this).apply {
                                text = label
                                textSize = 11f
                                setTypeface(null, Typeface.BOLD)
                                setTextColor(Color.parseColor(fgHex))
                                background = android.graphics.drawable.GradientDrawable().apply {
                                    cornerRadius = 999f * dp
                                    setColor(Color.parseColor(bgHex))
                                }
                                setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
                            }
                            if (otherAtt.error > 0) {
                                attRow.addView(
                                    makeAttPill(
                                        "异常 ${otherAtt.error}",
                                        if (isNightAtt) "#FCA5A5" else "#B91C1C",
                                        if (isNightAtt) "#29EF4444" else "#FEF2F2"
                                    ),
                                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                        marginEnd = (6 * dp).toInt()
                                    }
                                )
                            }
                            if (otherAtt.urgent > 0) {
                                attRow.addView(
                                    makeAttPill(
                                        "待处理 ${otherAtt.urgent}",
                                        if (isNightAtt) "#FBBF24" else "#92400E",
                                        if (isNightAtt) "#24F59E0B" else "#FFFBEB"
                                    )
                                )
                            }
                            infoCol.addView(attRow)
                        }
                    }
                }
                val webCount = cachedWebSessionCounts[h.id] ?: 0
                if (h.mode == ConnectionMode.RELAY && h.hasRelayConfigured() && webCount > 0) {
                    val isNightUi = ThemeHelper.isNightMode(this@MainActivity)
                    val pillFg = ContextCompat.getColor(this@MainActivity, R.color.fed_blue_text)
                    // Opaque pill fill ensures >= 6.0:1 contrast even over bg_option_selected in dark mode (P1-N2)
                    val pillBg = ContextCompat.getColor(
                        this@MainActivity,
                        if (isNightUi) R.color.bg_card_tool else R.color.fed_blue_bg
                    )
                    val pillBorder = ContextCompat.getColor(this@MainActivity, R.color.fed_blue_border)
                    val pillRipple = ContextCompat.getColor(this@MainActivity, R.color.fed_ripple_blue)
                    val btnWebSessions = TextView(this@MainActivity).apply {
                        text = "网页 $webCount"
                        textSize = 11f
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(pillFg)
                        gravity = Gravity.CENTER
                        minHeight = (44 * dp).toInt()
                        isClickable = true
                        isFocusable = true
                        contentDescription = "管理 ${h.name} 的 $webCount 个已授权网页会话"
                        val visualBg = FedUiHelper.buildPillRippleDrawable(
                            this@MainActivity,
                            pillBg,
                            pillBorder,
                            pillRipple,
                            cornerRadiusDp = 999f
                        )
                        val insetV = (7 * dp).toInt()
                        background = android.graphics.drawable.InsetDrawable(visualBg, 0, insetV, 0, insetV)
                        setPaddingRelative((10 * dp).toInt(), insetV, (10 * dp).toInt(), insetV)
                        setOnClickListener {
                            sheet.dismiss()
                            openWebSessionsForHost(h)
                        }
                    }
                    infoCol.addView(
                        btnWebSessions,
                        LinearLayout.LayoutParams(
                            ViewGroup.LayoutParams.WRAP_CONTENT,
                            ViewGroup.LayoutParams.WRAP_CONTENT
                        )
                    )
                }
                if (upSt.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED) {
                    infoCol.addView(TextView(this).apply {
                        text = "⚠\uFE0E 服务端 ${upSt.currentVersion} · ${upSt.shortLabel}"
                        textSize = 11f
                        setTextColor(amberColor)
                        maxLines = 1
                        ellipsize = android.text.TextUtils.TruncateAt.END
                        setPadding(0, (2 * dp).toInt(), 0, 0)
                    })
                } else if (upSt.kind == ServerUpgradeManager.StatusKind.UPGRADING) {
                    infoCol.addView(TextView(this).apply {
                        text = "↻ ${upSt.shortLabel}"
                        textSize = 11f
                        setTextColor(blueColor)
                        maxLines = 1
                        ellipsize = android.text.TextUtils.TruncateAt.END
                        setPadding(0, (2 * dp).toInt(), 0, 0)
                    })
                } else if (hasFrozen) {
                    infoCol.addView(TextView(this).apply {
                        text = "⚠\uFE0E 已冻结 ${hHealth!!.frozenVersions.size} 个升级版本，点击详情查看"
                        textSize = 11f
                        setTextColor(amberColor)
                        maxLines = 1
                        ellipsize = android.text.TextUtils.TruncateAt.END
                        setPadding(0, (2 * dp).toInt(), 0, 0)
                    })
                } else if (hasRollback) {
                    infoCol.addView(TextView(this).apply {
                        text = "⚠\uFE0E 上次升级已自动回退，点击详情查看"
                        textSize = 11f
                        setTextColor(amberColor)
                        maxLines = 1
                        ellipsize = android.text.TextUtils.TruncateAt.END
                        setPadding(0, (2 * dp).toInt(), 0, 0)
                    })
                }
                card.addView(infoCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

                if (hasWarning) {
                    val btnUpgrade = TextView(this).apply {
                        text = if (upSt.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED) "升级" else "详情"
                        textSize = 12f
                        setTypeface(typeface, Typeface.BOLD)
                        setTextColor(amberColor)
                        setPadding((8 * dp).toInt(), (6 * dp).toInt(), (8 * dp).toInt(), (6 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                        setOnClickListener {
                            showServerUpgradeSheet(h, upSt)
                        }
                    }
                    card.addView(btnUpgrade)
                }

                val btnEdit = TextView(this).apply {
                    text = "编辑"
                    textSize = 12f
                    setTextColor(ContextCompat.getColor(this@MainActivity, R.color.accent_blue))
                    setPadding((10 * dp).toInt(), (6 * dp).toInt(), (8 * dp).toInt(), (6 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        showHostEditorSheet(h)
                    }
                }
                val btnDel = TextView(this).apply {
                    text = "删除"
                    textSize = 12f
                    setTextColor(ContextCompat.getColor(this@MainActivity, R.color.status_red))
                    setPadding((8 * dp).toInt(), (6 * dp).toInt(), (8 * dp).toInt(), (6 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        RelayAccountHelper.confirmDeleteHostWithUnbind(this@MainActivity, h) {
                            cachedWebSessionCounts.remove(h.id)
                            clearSkeletonBlueprint(h.id)
                            GlobalMoreSheetHelper.dismissAllMenuSheets(this@MainActivity)
                            updateHostHeaderUi()
                            refreshStatusUi()
                        }
                    }
                }
                card.addView(btnEdit)
                card.addView(btnDel)

                listBox.addView(
                    card,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (8 * dp).toInt()
                    }
                )
            }
        }

        val scroll = ScrollView(this).apply {
            isVerticalScrollBarEnabled = false
            addView(listBox)
        }
        val maxScrollH = (resources.displayMetrics.heightPixels * 0.48f).toInt()
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        scroll.post {
            if (scroll.height > maxScrollH) {
                scroll.layoutParams = scroll.layoutParams.apply { height = maxScrollH }
            }
        }

        val addRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (10 * dp).toInt(), 0, (4 * dp).toInt())
        }
        val btnScan = com.google.android.material.button.MaterialButton(this).apply {
            text = "扫码添加主机"
            textSize = 13f
            setOnClickListener {
                launchQrScanner()
            }
        }
        val btnManual = com.google.android.material.button.MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "＋ 手动添加"
            textSize = 13f
            setOnClickListener {
                showHostEditorSheet(null)
            }
        }
        addRow.addView(btnScan, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.2f).apply { marginEnd = (8 * dp).toInt() })
        addRow.addView(btnManual, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        root.addView(addRow)

        val btnGlobal = com.google.android.material.button.MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "全局外观、升级与安全设置"
            textSize = 12.5f
            setOnClickListener {
                showGlobalSettingsSheet()
            }
        }
        root.addView(
            btnGlobal,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (4 * dp).toInt()
            }
        )

        sheet.setContentView(root)
        sheet.setOnDismissListener {
            if (hostManagerSheet === sheet) hostManagerSheet = null
        }
        GlobalMoreSheetHelper.pushPageAndShow(
            activity = this,
            routeKey = "host_manager",
            dialog = sheet,
            reopenSelf = { showHostManagerSheet() }
        )
    }

    private fun showServerUpgradeSheet(
        host: HostProfile,
        status: ServerUpgradeManager.HostVersionStatus
    ) {
        val app = AgyChatApp.instance
        val isCurrent = host.id == app.getActiveHostId()
        val health = app.getServerHealth(host.id)
        val hasFrozen = health != null && health.frozenVersions.isNotEmpty()
        val isWinHost = host.osHint.equals("windows", ignoreCase = true) ||
            (health?.hostOs.equals("windows", ignoreCase = true))
        val cliCmd = if (hasFrozen) {
            if (isWinHost) "iflyterm upgrade --unfreeze all; iflyterm upgrade"
            else "iflyterm upgrade --unfreeze all && iflyterm upgrade"
        } else {
            "iflyterm upgrade"
        }
        val options = buildList {
            if (isCurrent && status.canRemoteRetry) {
                add(
                    ThemeHelper.SheetAction(
                        title = "重试远程自动升级",
                        subtitle = "主动向电脑端发送升级指令（不影响已打开终端）"
                    ) {
                        ServerUpgradeManager.triggerManualUpgrade(
                            app = app,
                            scope = scope,
                            hostId = host.id,
                            onStateChanged = {
                                if (!isFinishing && !isDestroyed) updateHostHeaderUi()
                            },
                            onFeedback = { msg ->
                                if (!isFinishing && !isDestroyed) {
                                    Toast.makeText(this@MainActivity, msg, Toast.LENGTH_LONG).show()
                                }
                            }
                        )
                    }
                )
            }
            add(
                ThemeHelper.SheetAction(
                    title = if (hasFrozen) "复制解冻并升级命令" else "复制电脑端升级命令",
                    subtitle = "$cliCmd（在电脑终端运行即可一键升级）"
                ) {
                    val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                    cm?.setPrimaryClip(ClipData.newPlainText("iflyterm_upgrade", cliCmd))
                    Toast.makeText(this@MainActivity, "已复制命令：$cliCmd", Toast.LENGTH_SHORT).show()
                }
            )
            add(
                ThemeHelper.SheetAction(
                    title = "打开电脑端最新安装包页面",
                    subtitle = "GitHub Releases（如旧版不支持自动升级可手动覆盖安装）"
                ) {
                    try {
                        startActivity(
                            Intent(
                                Intent.ACTION_VIEW,
                                Uri.parse("https://github.com/${AppUpdateManager.REPO_SLUG}/releases/latest")
                            )
                        )
                    } catch (_: Throwable) {
                        Toast.makeText(this@MainActivity, "无法打开浏览器", Toast.LENGTH_SHORT).show()
                    }
                }
            )
        }
        val hasRollback = health?.lastRollback != null
        val sheetTitle = when {
            status.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED -> "⚠\uFE0E 服务端版本过低（${host.name}）"
            hasFrozen -> "⚠\uFE0E 升级版本已冻结（${host.name}）"
            hasRollback -> "⚠\uFE0E 上次升级已自动回退（${host.name}）"
            else -> "服务端升级与版本状态（${host.name}）"
        }
        val sheetSubtitle = buildString {
            if (status.detailMessage.isNotBlank()) {
                append(status.detailMessage)
            } else if (status.kind == ServerUpgradeManager.StatusKind.WARNING_OUTDATED) {
                append("当前服务端 ${status.currentVersion}，建议升级至 ${status.expectedVersion} 及以上版本。")
            } else {
                append("当前服务端 ${status.currentVersion.ifBlank { health?.serverVersion.orEmpty().ifBlank { "未知" } }}")
            }
            if (hasFrozen) {
                if (isNotEmpty()) append("\n")
                append("已冻结版本：${health!!.frozenVersions.joinToString(", ")}")
            }
            health?.lastRollback?.let { rb ->
                if (isNotEmpty()) append("\n")
                val reasonPart = if (rb.reason.isNotBlank()) "（${rb.reason}）" else ""
                append("最近回退：${rb.fromVersion} → ${rb.toVersion}$reasonPart")
            }
        }
        val showBack = GlobalMoreSheetHelper.willHaveBackParent(this, "server_upgrade")
        val upgradeSheet = ThemeHelper.showActionSheet(
            context = this,
            title = sheetTitle,
            subtitle = sheetSubtitle,
            options = options,
            onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(this) } } else null,
            onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(this) }
        )
        GlobalMoreSheetHelper.pushPageAndShow(
            activity = this,
            routeKey = "server_upgrade",
            dialog = upgradeSheet,
            reopenSelf = { showServerUpgradeSheet(host, status) }
        )
    }

    // =========================================================================
    // Global Appearance, Update & Security Settings Sheet
    // =========================================================================

    private fun showGlobalSettingsSheet() {
        val app = AgyChatApp.instance
        val dp = resources.displayMetrics.density
        val showBack = GlobalMoreSheetHelper.willHaveBackParent(this, "global_security")
        val (sheet, root) = ThemeHelper.createStyledSheet(this)
        root.addView(
            ThemeHelper.createSheetHeader(
                context = this,
                title = "全局与安全设置",
                subtitle = appVersionFull,
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(this) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(this) }
            )
        )

        val box = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (2 * dp).toInt(), 0, (6 * dp).toInt())
        }

        // Quick tools
        val quickRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (4 * dp).toInt(), 0, (6 * dp).toInt())
        }
        val btnUpdate = com.google.android.material.button.MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "检查更新"
            textSize = 12.5f
            setOnClickListener {
                AppUpdateManager.checkAndPromptIfNeeded(this@MainActivity, scope, manual = true)
            }
        }
        val btnDiag = com.google.android.material.button.MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "诊断日志"
            textSize = 12.5f
            setOnClickListener {
                GlobalMoreSheetHelper.launchActivityFromMore(this@MainActivity) {
                    startActivity(Intent(this@MainActivity, DiagLogActivity::class.java))
                }
            }
        }
        quickRow.addView(btnUpdate, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
        quickRow.addView(btnDiag, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        box.addView(quickRow)

        box.addView(ThemeHelper.createFieldLabel(this, "外观主题"))
        box.addView(ThemeHelper.createThemeSelectorRow(this, app.prefs) {
            sheet.dismiss()
        })

        val etUpdateProxy = ThemeHelper.createStyledEditText(
            this,
            "默认 ${AppUpdateManager.DEFAULT_CF_PROXY}（失败自动降级公共代理与 GitHub）",
            AppUpdateManager.getPrimaryProxy(this)
        )
        box.addView(ThemeHelper.createFieldLabel(this, "自升级 GitHub 加速代理"))
        box.addView(etUpdateProxy)

        val btnSaveProxy = com.google.android.material.button.MaterialButton(this).apply {
            text = "保存代理配置"
            textSize = 13f
            setOnClickListener {
                hideKeyboard(root)
                val v = etUpdateProxy.text.toString().trim()
                if (!AppUpdateManager.isValidCustomProxy(v)) {
                    Toast.makeText(this@MainActivity, "仅支持合法的 https:// 地址（留空使用默认代理）", Toast.LENGTH_LONG).show()
                    return@setOnClickListener
                }
                AppUpdateManager.setPrimaryProxy(this@MainActivity, v)
                Toast.makeText(this@MainActivity, "已保存自升级代理配置", Toast.LENGTH_SHORT).show()
                sheet.dismiss()
            }
        }
        box.addView(
            btnSaveProxy,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (10 * dp).toInt()
            }
        )

        // Dangerous global security actions (explicitly separated from per-host editor)
        box.addView(ThemeHelper.createFieldLabel(this, "全局设备身份安全操作（影响所有同类主机）"))
        val dangerRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (4 * dp).toInt(), 0, (4 * dp).toInt())
        }
        val btnResetRelay = com.google.android.material.button.MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "重置全局 E2EE 密钥"
            textSize = 12f
            setTextColor(ContextCompat.getColor(this@MainActivity, R.color.status_red))
            setOnClickListener {
                val relayHosts = app.listHosts().filter { it.mode == ConnectionMode.RELAY }
                val names = relayHosts.joinToString("、") { it.name }.ifBlank { "无" }
                val confirmDlg = ThemeHelper.showConfirmSheet(
                    context = this@MainActivity,
                    title = "确认重置全局 E2EE 设备密钥？",
                    message = "此操作将重新生成本机加密密钥对，导致全部 ${relayHosts.size} 台公网中转主机（$names）均需重新扫码配对。",
                    positiveText = "确认重置",
                    isDangerous = true,
                    onPositive = {
                        GlobalMoreSheetHelper.dismissAllMenuSheets(this@MainActivity)
                        lastLoadedOk = false
                        hasLiveLoaded = false
                        latestPayload = null
                        adapter.submit(emptyList())
                        syncListBadgeTicker()
                        binding.barAttentionSummary.visibility = View.GONE
                        binding.barRoundtableBanner.visibility = View.GONE
                        lastRoundtableBannerSig = ""
                        resetConnectionTracking(clearFetchError = true)
                        app.resetRelayIdentityAsync()
                        Toast.makeText(this@MainActivity, "已重置全局设备密钥，请重新配对中转主机", Toast.LENGTH_LONG).show()
                        refreshStatusUi()
                    }
                )
                GlobalMoreSheetHelper.showOverlaySheet(this@MainActivity, confirmDlg)
            }
        }
        val btnLogoutTs = com.google.android.material.button.MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "注销全局 Tailscale"
            textSize = 12f
            setTextColor(ContextCompat.getColor(this@MainActivity, R.color.status_red))
            setOnClickListener {
                val tsHosts = app.listHosts().filter { it.mode == ConnectionMode.TSNET }
                val names = tsHosts.joinToString("、") { it.name }.ifBlank { "无" }
                val confirmDlg = ThemeHelper.showConfirmSheet(
                    context = this@MainActivity,
                    title = "确认注销内置 Tailscale 节点？",
                    message = "此操作将清除共享的内置 Tailscale 登录状态，影响全部 ${tsHosts.size} 台 Tailscale 主机（$names），注销后需重新浏览器授权。",
                    positiveText = "确认注销",
                    isDangerous = true,
                    onPositive = {
                        GlobalMoreSheetHelper.dismissAllMenuSheets(this@MainActivity)
                        lastLoadedOk = false
                        hasLiveLoaded = false
                        latestPayload = null
                        adapter.submit(emptyList())
                        syncListBadgeTicker()
                        binding.barAttentionSummary.visibility = View.GONE
                        binding.barRoundtableBanner.visibility = View.GONE
                        lastRoundtableBannerSig = ""
                        resetConnectionTracking(clearFetchError = true)
                        app.logoutAndRestartTsnetAsync()
                        Toast.makeText(this@MainActivity, "正在后台注销内置 Tailscale...", Toast.LENGTH_SHORT).show()
                        refreshStatusUi()
                    }
                )
                GlobalMoreSheetHelper.showOverlaySheet(this@MainActivity, confirmDlg)
            }
        }
        dangerRow.addView(btnResetRelay, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
        dangerRow.addView(btnLogoutTs, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        box.addView(dangerRow)

        val scroll = ScrollView(this).apply {
            isVerticalScrollBarEnabled = false
            addView(box)
        }
        root.addView(scroll)
        sheet.setContentView(root)
        sheet.setOnDismissListener { hideKeyboard(root) }
        GlobalMoreSheetHelper.pushPageAndShow(
            activity = this,
            routeKey = "global_security",
            dialog = sheet,
            reopenSelf = { showGlobalSettingsSheet() }
        )
    }

    // =========================================================================
    // New Chat Sheet (OS-aware shell presets)
    // =========================================================================

    private fun isAStudioUiAvailable(): Boolean {
        val p = latestPayload ?: return false
        if (p.astudioAvailable) return true
        return p.tabs.any { UiFormatHelper.isAStudioSession(it.provider, it.conversationId, it.wtPid) } ||
            p.conversations.any { UiFormatHelper.isAStudioSession(it.provider, it.conversationId, it.boundPid) }
    }

    private fun showNewChatDialog(defaultPreset: String = "") {
        val app = AgyChatApp.instance
        val sheetTag = app.currentHostTag()
        val activeHost = app.getActiveHost()
        val dp = resources.displayMetrics.density
        val (sheet, root) = ThemeHelper.createStyledSheet(this)
        root.addView(
            ThemeHelper.createSheetHeader(
                this,
                "新建对话 · ${app.getActiveHostName()}",
                "选择预设或输入任意终端命令启动新会话"
            )
        )

        // W3-C: [单 Agent | 圆桌讨论] top segmented switch
        val launchModeTrack = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            background = GradientDrawable().apply {
                cornerRadius = 10f * dp
                setColor(ContextCompat.getColor(this@MainActivity, R.color.bg_badge))
                setStroke((1 * dp).toInt().coerceAtLeast(1), ContextCompat.getColor(this@MainActivity, R.color.border_subtle))
            }
            setPadding((3 * dp).toInt(), (3 * dp).toInt(), (3 * dp).toInt(), (3 * dp).toInt())
        }
        val tabSingleAgent = TextView(this).apply {
            text = "单 Agent 对话"
            textSize = 12.5f
            setTypeface(null, Typeface.BOLD)
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            setTextColor(Color.WHITE)
            background = GradientDrawable().apply {
                cornerRadius = 8f * dp
                setColor(ContextCompat.getColor(this@MainActivity, R.color.accent_blue))
            }
        }
        val tabRoundtable = TextView(this).apply {
            text = "圆桌讨论（2~5 席）"
            textSize = 12.5f
            setTypeface(null, Typeface.BOLD)
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            setTextColor(ContextCompat.getColor(this@MainActivity, R.color.text_secondary))
            isClickable = true
            isFocusable = true
            setOnClickListener {
                hideKeyboard(root)
                sheet.dismiss()
                Wave3RoundtableSheetHelper.showCreateRoundtableSheet(
                    activity = this@MainActivity,
                    scope = scope,
                    activeTabs = latestPayload?.tabs.orEmpty()
                )
            }
        }
        launchModeTrack.addView(tabSingleAgent, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (3 * dp).toInt() })
        launchModeTrack.addView(tabRoundtable, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        root.addView(
            launchModeTrack,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (8 * dp).toInt()
            }
        )

        val box = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (4 * dp).toInt(), 0, (4 * dp).toInt())
        }

        box.addView(ThemeHelper.createFieldLabel(this, "快捷命令预设（点击快速填充）"))

        val normDefault = defaultPreset.trim().lowercase(Locale.US)
        val showAStudio = isAStudioUiAvailable() || normDefault == "astudio"
        val presets = buildList {
            add("agy" to "agy")
            add("claude" to "claude")
            add("codex" to "codex")
            add("pi" to "pi")
            if (showAStudio) add("astudio" to "astudio")
            when (activeHost?.osHint?.lowercase(Locale.US)) {
                "windows" -> add("pwsh" to "pwsh")
                "darwin" -> { add("zsh" to "zsh"); add("bash" to "bash") }
                "linux" -> { add("bash" to "bash"); add("zsh" to "zsh") }
                else -> { add("pwsh" to "pwsh"); add("zsh" to "zsh"); add("bash" to "bash") }
            }
        }
        val presetScroll = android.widget.HorizontalScrollView(this).apply {
            isHorizontalScrollBarEnabled = false
        }
        val presetRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (4 * dp).toInt(), 0, (8 * dp).toInt())
        }
        presetScroll.addView(presetRow)

        val initialCmd = if (normDefault.isNotEmpty()) normDefault else app.getLaunchCommand()
        val etCommand = ThemeHelper.createStyledEditText(this, "启动命令，例如 claude / codex / pi / agy", initialCmd)
        val etArgs = ThemeHelper.createStyledEditText(this, "附加参数（可选），例如 --model <model-name>", app.getLaunchArgs())
        val etCwd = ThemeHelper.createStyledEditText(this, "工作目录（留空使用主机默认目录）", app.getLaunchCwd())

        val localSection = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        val astudioSection = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
        }
        val astudioStatusBox = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (6 * dp).toInt(), 0, (6 * dp).toInt())
        }
        val astudioFieldsBox = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
        }
        astudioSection.addView(astudioStatusBox)
        astudioSection.addView(astudioFieldsBox)

        val etAStudioPrompt = ThemeHelper.createStyledEditText(
            this,
            "输入首条任务或评审指令，直接发起 AStudio 会话...",
            ""
        ).apply {
            minLines = 3
            maxLines = 6
            gravity = Gravity.TOP or Gravity.START
            isSingleLine = false
        }
        var astudioReady = false
        var astudioLoaded = false
        var isCreatingAStudio = false
        var astudioLoadSeq = 0
        var astudioJob: Job? = null
        var astudioStartJob: Job? = null
        var astudioCreateJob: Job? = null
        var sheetClosed = false
        var selAStudioModelId = ""
        var selAStudioEffort = ""
        var selAStudioProjectId = ""
        var selAStudioPerm = ""
        var btnCreateRef: com.google.android.material.button.MaterialButton? = null

        fun isAStudioSelected(): Boolean =
            showAStudio && etCommand.text.toString().trim().equals("astudio", ignoreCase = true)

        fun isLaunchSheetAlive(seq: Int = astudioLoadSeq): Boolean =
            !sheetClosed && !isFinishing && !isDestroyed &&
                seq == astudioLoadSeq && app.currentHostEpoch() == sheetTag.epoch

        fun syncCreateButton() {
            val btn = btnCreateRef ?: return
            if (isCreatingAStudio) {
                btn.text = "创建中..."
                btn.isEnabled = false
                return
            }
            if (isAStudioSelected()) {
                btn.text = "创建并发送"
                btn.isEnabled = astudioReady
            } else {
                btn.text = "创建并进入"
                btn.isEnabled = true
            }
        }

        lateinit var loadAStudioLaunchMeta: (Boolean) -> Unit
        loadAStudioLaunchMeta = { force ->
            if (!force && (astudioLoaded || astudioJob?.isActive == true)) {
                syncCreateButton()
            } else {
                astudioJob?.cancel()
                astudioStartJob?.cancel()
                astudioStartJob = null
                val mySeq = ++astudioLoadSeq
                if (force) {
                    astudioLoaded = false
                    astudioReady = false
                }
                astudioStatusBox.visibility = View.VISIBLE
                astudioFieldsBox.visibility = View.GONE
                astudioStatusBox.removeAllViews()
                astudioStatusBox.addView(
                    TextView(this).apply {
                        text = "正在读取 AStudio 远控状态与可用模型..."
                        textSize = 12.5f
                        setTextColor(ContextCompat.getColor(this@MainActivity, R.color.text_secondary))
                        setPadding(0, (8 * dp).toInt(), 0, (8 * dp).toInt())
                    }
                )
                syncCreateButton()

                astudioJob = scope.launch {
                    try {
                        val st = withContext(Dispatchers.IO) { app.api.fetchAStudioStatus(force, sheetTag) }
                        if (!isLaunchSheetAlive(mySeq) || !isAStudioSelected()) return@launch
                        if (!st.signedIn) {
                            astudioLoaded = true
                            astudioReady = false
                            sheet.dismiss()
                            AStudioSheetHelper.showConfigSheet(
                                activity = this@MainActivity,
                                scope = scope,
                                onStatusChanged = { loadConversations(showErrors = false) },
                                onAuthenticated = { showNewChatDialog(defaultPreset = "astudio") }
                            )
                            return@launch
                        }
                        if (!st.connected || !st.desktopOnline) {
                            astudioLoaded = true
                            astudioReady = false
                            astudioStatusBox.removeAllViews()
                            val localOutdated = st.localInstalled && st.localVersion.isNotBlank() && !st.localVersionSupported
                            val localStopped = st.localInstalled && !localOutdated && !st.localRunning
                            val tvHint = TextView(this@MainActivity).apply {
                                text = when {
                                    localOutdated -> "电脑端 AStudio 版本为 ${st.localVersion}，远程控制需要 3.8.6 及以上版本，请先升级电脑端 AStudio。"
                                    localStopped -> "电脑端已安装 AStudio，但当前尚未启动。"
                                    else -> "AStudio 桌面端当前未在线，请确认电脑端已开启远程控制。"
                                }
                                textSize = 12.5f
                                setTextColor(ContextCompat.getColor(this@MainActivity, R.color.status_amber))
                                setPadding(0, (4 * dp).toInt(), 0, (10 * dp).toInt())
                            }
                            astudioStatusBox.addView(tvHint)
                            if (st.canLaunch) {
                                val btnStart = com.google.android.material.button.MaterialButton(this@MainActivity).apply {
                                    text = "启动电脑端 AStudio"
                                    textSize = 13f
                                }
                                btnStart.setOnClickListener {
                                    astudioStartJob?.cancel()
                                    btnStart.isEnabled = false
                                    btnStart.text = "正在启动..."
                                    tvHint.text = "正在启动电脑端 AStudio 并等待桌面端上线..."
                                    astudioStartJob = scope.launch {
                                        try {
                                            withContext(Dispatchers.IO) { app.api.launchAStudioApp(sheetTag) }
                                            if (!isLaunchSheetAlive(mySeq) || !isAStudioSelected()) return@launch
                                            Toast.makeText(this@MainActivity, "已启动电脑端 AStudio，等待上线", Toast.LENGTH_SHORT).show()
                                            for (i in 0 until 8) {
                                                if (!isLaunchSheetAlive(mySeq) || !isAStudioSelected()) return@launch
                                                kotlinx.coroutines.delay(1500L)
                                                if (!isLaunchSheetAlive(mySeq) || !isAStudioSelected()) return@launch
                                                val cur = try {
                                                    withContext(Dispatchers.IO) { app.api.fetchAStudioStatus(true, sheetTag) }
                                                } catch (ce: Throwable) {
                                                    if (ce is kotlinx.coroutines.CancellationException) throw ce
                                                    null
                                                }
                                                if (!isLaunchSheetAlive(mySeq) || !isAStudioSelected()) return@launch
                                                if (cur != null && cur.connected && cur.desktopOnline) {
                                                    loadAStudioLaunchMeta(true)
                                                    return@launch
                                                }
                                            }
                                            if (isLaunchSheetAlive(mySeq) && isAStudioSelected()) {
                                                tvHint.text = "已触发启动 AStudio，桌面端仍在上线中，可稍后点击刷新。"
                                                btnStart.isEnabled = true
                                                btnStart.text = "重新启动 AStudio"
                                            }
                                        } catch (e: Throwable) {
                                            if (e is kotlinx.coroutines.CancellationException) throw e
                                            if (e is HostSwitchingException) return@launch
                                            if (isLaunchSheetAlive(mySeq) && isAStudioSelected()) {
                                                Toast.makeText(this@MainActivity, "启动失败：${e.message}", Toast.LENGTH_SHORT).show()
                                                btnStart.isEnabled = true
                                                btnStart.text = "启动电脑端 AStudio"
                                            }
                                        }
                                    }
                                }
                                astudioStatusBox.addView(
                                    btnStart,
                                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                        bottomMargin = (6 * dp).toInt()
                                    }
                                )
                            }
                            val btnRow = LinearLayout(this@MainActivity).apply { orientation = LinearLayout.HORIZONTAL }
                            val btnRef = com.google.android.material.button.MaterialButton(
                                this@MainActivity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
                            ).apply {
                                text = "刷新状态"
                                textSize = 12.5f
                                setOnClickListener { loadAStudioLaunchMeta(true) }
                            }
                            val btnCfg = com.google.android.material.button.MaterialButton(
                                this@MainActivity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
                            ).apply {
                                text = "绑定管理"
                                textSize = 12.5f
                                setOnClickListener {
                                    sheet.dismiss()
                                    AStudioSheetHelper.showConfigSheet(
                                        activity = this@MainActivity,
                                        scope = scope,
                                        onStatusChanged = { loadConversations(showErrors = false) },
                                        onAuthenticated = { showNewChatDialog(defaultPreset = "astudio") }
                                    )
                                }
                            }
                            btnRow.addView(btnRef, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
                            btnRow.addView(btnCfg, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                            astudioStatusBox.addView(btnRow)
                            syncCreateButton()
                            return@launch
                        }

                        val meta = withContext(Dispatchers.IO) { app.api.fetchAStudioModels("", sheetTag) }
                        if (!isLaunchSheetAlive(mySeq) || !isAStudioSelected()) return@launch
                        astudioLoaded = true
                        astudioReady = true
                        astudioStatusBox.visibility = View.GONE
                        astudioFieldsBox.visibility = View.VISIBLE
                        astudioFieldsBox.removeAllViews()

                        val enabledModels = meta.models.filter { !it.disabled }

                        fun buildChipStrip(
                            title: String,
                            options: List<Pair<String, String>>,
                            currentGetter: () -> String,
                            onSelect: (String) -> Unit
                        ): Pair<View, () -> Unit> {
                            val wrap = LinearLayout(this@MainActivity).apply { orientation = LinearLayout.VERTICAL }
                            wrap.addView(ThemeHelper.createFieldLabel(this@MainActivity, title))
                            val row = LinearLayout(this@MainActivity).apply {
                                orientation = LinearLayout.HORIZONTAL
                                setPadding(0, (3 * dp).toInt(), 0, (8 * dp).toInt())
                            }
                            val hScroll = android.widget.HorizontalScrollView(this@MainActivity).apply {
                                isHorizontalScrollBarEnabled = false
                                addView(row)
                            }
                            wrap.addView(hScroll)
                            val rebuild: () -> Unit = {
                                val cur = currentGetter()
                                row.removeAllViews()
                                for ((v, lbl) in options) {
                                    val act = v == cur
                                    val chip = TextView(this@MainActivity).apply {
                                        text = lbl
                                        textSize = 12f
                                        setPadding((11 * dp).toInt(), (6 * dp).toInt(), (11 * dp).toInt(), (6 * dp).toInt())
                                        setBackgroundResource(if (act) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
                                        setTextColor(
                                            ContextCompat.getColor(
                                                this@MainActivity,
                                                if (act) R.color.accent_blue else R.color.text_secondary
                                            )
                                        )
                                        setOnClickListener { onSelect(v) }
                                    }
                                    row.addView(
                                        chip,
                                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                            marginEnd = (6 * dp).toInt()
                                        }
                                    )
                                }
                            }
                            rebuild()
                            return wrap to rebuild
                        }

                        val modelOpts = buildList {
                            add("" to "沿用默认")
                            for (m in enabledModels) {
                                val curMark = if (m.modelId == meta.settings.modelId) " (默认)" else ""
                                add(m.modelId to "${m.name.ifBlank { m.modelId }}$curMark")
                            }
                        }
                        val effortContainer = LinearLayout(this@MainActivity).apply { orientation = LinearLayout.VERTICAL }
                        fun refreshEffortStrip() {
                            effortContainer.removeAllViews()
                            val chosenId = selAStudioModelId.ifBlank { meta.settings.modelId }
                            val effs = enabledModels.firstOrNull { it.modelId == chosenId }?.reasoningEfforts.orEmpty()
                            if (effs.isEmpty()) {
                                selAStudioEffort = ""
                                return
                            }
                            if (selAStudioEffort.isNotBlank() && selAStudioEffort !in effs) selAStudioEffort = ""
                            val opts = listOf("" to "沿用默认") + effs.map { it to it }
                            var rebuildEf: (() -> Unit)? = null
                            val (v, rb) = buildChipStrip("推理强度", opts, { selAStudioEffort }) {
                                selAStudioEffort = it
                                rebuildEf?.invoke()
                            }
                            rebuildEf = rb
                            effortContainer.addView(v)
                        }

                        var rebuildModels: (() -> Unit)? = null
                        val (modelView, rbModels) = buildChipStrip("模型", modelOpts, { selAStudioModelId }) {
                            selAStudioModelId = it
                            rebuildModels?.invoke()
                            refreshEffortStrip()
                        }
                        rebuildModels = rbModels
                        astudioFieldsBox.addView(modelView)
                        astudioFieldsBox.addView(effortContainer)
                        refreshEffortStrip()

                        if (meta.projects.isNotEmpty()) {
                            val projOpts = listOf("" to "默认日常会话") + meta.projects.map {
                                it.id to it.title.ifBlank { it.workspaceRoot.ifBlank { it.id } }
                            }
                            var rebuildProj: (() -> Unit)? = null
                            val (projView, rbProj) = buildChipStrip("AStudio 项目", projOpts, { selAStudioProjectId }) {
                                selAStudioProjectId = it
                                rebuildProj?.invoke()
                            }
                            rebuildProj = rbProj
                            astudioFieldsBox.addView(projView)
                        }

                        val permOpts = listOf("" to "沿用默认") + (
                            if (meta.permissionModes.isNotEmpty()) meta.permissionModes.map { it.value to it.label }
                            else listOf("approval-required" to "操作前确认", "auto" to "自动", "full-access" to "完全访问")
                        )
                        var rebuildPerm: (() -> Unit)? = null
                        val (permView, rbPerm) = buildChipStrip("权限模式", permOpts, { selAStudioPerm }) {
                            selAStudioPerm = it
                            rebuildPerm?.invoke()
                        }
                        rebuildPerm = rbPerm
                        astudioFieldsBox.addView(permView)

                        astudioFieldsBox.addView(ThemeHelper.createFieldLabel(this@MainActivity, "首条任务 / 指令"))
                        (etAStudioPrompt.parent as? ViewGroup)?.removeView(etAStudioPrompt)
                        astudioFieldsBox.addView(etAStudioPrompt)
                        syncCreateButton()
                    } catch (e: Throwable) {
                        if (e is kotlinx.coroutines.CancellationException) throw e
                        if (e is HostSwitchingException) return@launch
                        if (!isLaunchSheetAlive(mySeq) || !isAStudioSelected()) return@launch
                        astudioLoaded = false
                        astudioReady = false
                        astudioStatusBox.removeAllViews()
                        astudioStatusBox.addView(
                            TextView(this@MainActivity).apply {
                                text = "加载 AStudio 信息失败：${e.message}"
                                textSize = 12.5f
                                setTextColor(ContextCompat.getColor(this@MainActivity, R.color.status_red_text))
                                setPadding(0, (4 * dp).toInt(), 0, (8 * dp).toInt())
                            }
                        )
                        astudioStatusBox.addView(
                            com.google.android.material.button.MaterialButton(
                                this@MainActivity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
                            ).apply {
                                text = "重试"
                                setOnClickListener { loadAStudioLaunchMeta(true) }
                            }
                        )
                        syncCreateButton()
                    }
                }
            }
        }

        val tvPreview = TextView(this).apply {
            textSize = 12f
            setTextColor(ContextCompat.getColor(this@MainActivity, R.color.accent_blue))
            setBackgroundResource(R.drawable.bg_tool_card)
            setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
        }
        val tvHomeCwdWarn = TextView(this).apply {
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(this@MainActivity, R.color.status_amber))
            setPadding((4 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt(), 0)
            visibility = View.GONE
        }
        var detectedHomeDir = ""
        var detectedDefaultIsHome = false
        var roleQuickWrapRef: View? = null

        fun normalizeDirKey(raw: String): String {
            val unified = raw.trim().replace('\\', '/')
            val trimmed = if (unified.length > 1) unified.trimEnd('/') else unified
            return trimmed.lowercase(Locale.ROOT)
        }

        fun updatePreview() {
            val astudioMode = isAStudioSelected()
            localSection.visibility = if (astudioMode) View.GONE else View.VISIBLE
            astudioSection.visibility = if (astudioMode) View.VISIBLE else View.GONE
            if (astudioMode) {
                roleQuickWrapRef?.visibility = View.VISIBLE
                tvHomeCwdWarn.visibility = View.GONE
                syncCreateButton()
                if (!astudioLoaded && astudioJob?.isActive != true) {
                    loadAStudioLaunchMeta(false)
                }
                return
            }
            astudioStartJob?.cancel()
            astudioStartJob = null
            syncCreateButton()
            val c = etCommand.text.toString().trim().ifEmpty { AgyChatApp.DEFAULT_LAUNCH_CMD }
            val a = etArgs.text.toString().trim()
            val full = if (a.isEmpty()) c else "$c $a"
            tvPreview.text = "将在「${app.getActiveHostName()}」新终端执行：$full"

            val cmdBase = c.lowercase(Locale.ROOT)
                .substringBefore(' ')
                .substringAfterLast('\\')
                .substringAfterLast('/')
                .removeSuffix(".exe")
            roleQuickWrapRef?.visibility = if (RoleFilterLogic.isPlainShellCommand(c)) View.GONE else View.VISIBLE
            val needsTrustCheck = cmdBase == "claude" || cmdBase == "codex"
            val cwdVal = etCwd.text.toString().trim()
            val normCwd = normalizeDirKey(cwdVal)
            val normHome = if (detectedHomeDir.isBlank()) "" else normalizeDirKey(detectedHomeDir)
            val landsInHome = (cwdVal.isEmpty() && detectedDefaultIsHome) ||
                (cwdVal.isNotEmpty() && (normCwd == "~" || (normHome.isNotEmpty() && normCwd == normHome)))
            if (needsTrustCheck && landsInHome) {
                val prefix = if (cwdVal.isEmpty()) "提示：未指定项目目录将落在家目录" else "提示：当前目录为家目录"
                tvHomeCwdWarn.text = if (cmdBase == "claude") {
                    "$prefix，Claude 每次启动都需重新确认信任"
                } else {
                    "$prefix，建议优先选择具体项目目录"
                }
                tvHomeCwdWarn.visibility = View.VISIBLE
            } else {
                tvHomeCwdWarn.visibility = View.GONE
            }
        }

        val chipViews = mutableListOf<Pair<TextView, String>>()
        fun refreshChips() {
            val cur = etCommand.text.toString().trim()
            for ((tv, cmdVal) in chipViews) {
                val selected = cur.equals(cmdVal, ignoreCase = true)
                tv.isEnabled = !isCreatingAStudio
                tv.setBackgroundResource(if (selected) R.drawable.bg_option_selected_ripple else R.drawable.bg_option_normal_ripple)
                tv.setTextColor(
                    ContextCompat.getColor(
                        this,
                        if (selected) R.color.accent_blue else R.color.text_secondary
                    )
                )
            }
        }

        for ((label, cmdVal) in presets) {
            val chip = TextView(this).apply {
                text = label
                textSize = 12.5f
                gravity = Gravity.CENTER_VERTICAL
                setPadding((12 * dp).toInt(), (7 * dp).toInt(), (12 * dp).toInt(), (7 * dp).toInt())
                UiFormatHelper.applyChipStartIcon(this, UiFormatHelper.providerIconRes(cmdVal), sizeDp = 14f, gapDp = 5f)
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    if (isCreatingAStudio) return@setOnClickListener
                    etCommand.setText(cmdVal)
                    etCommand.setSelection(cmdVal.length)
                    refreshChips()
                    updatePreview()
                }
            }
            chipViews.add(chip to cmdVal)
            presetRow.addView(
                chip,
                LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.WRAP_CONTENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply { marginEnd = (8 * dp).toInt() }
            )
        }
        box.addView(presetScroll)
        box.addView(localSection)
        box.addView(astudioSection)

        // Per-host recent command+args combinations (up to 5)
        val recentPresets = app.getRecentLaunchPresets(sheetTag.hostId)
        if (recentPresets.isNotEmpty()) {
            localSection.addView(ThemeHelper.createFieldLabel(this, "最近常用命令组合（点击一键填入）"))
            val recentScroll = android.widget.HorizontalScrollView(this).apply {
                isHorizontalScrollBarEnabled = false
            }
            val recentRow = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                setPadding(0, (2 * dp).toInt(), 0, (8 * dp).toInt())
            }
            for (rp in recentPresets) {
                val chip = TextView(this).apply {
                    text = rp.displayLabel()
                    textSize = 12f
                    maxLines = 1
                    ellipsize = android.text.TextUtils.TruncateAt.END
                    setTextColor(ContextCompat.getColor(this@MainActivity, R.color.accent_blue))
                    setBackgroundResource(R.drawable.bg_pill)
                    setPadding((11 * dp).toInt(), (6 * dp).toInt(), (11 * dp).toInt(), (6 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        etCommand.setText(rp.command)
                        etCommand.setSelection(rp.command.length)
                        etArgs.setText(rp.args)
                        etArgs.setSelection(rp.args.length)
                        refreshChips()
                        updatePreview()
                    }
                }
                recentRow.addView(
                    chip,
                    LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.WRAP_CONTENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    ).apply { marginEnd = (6 * dp).toInt() }
                )
            }
            recentScroll.addView(recentRow)
            localSection.addView(recentScroll)
        }

        val watcher = object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                refreshChips()
                updatePreview()
            }
        }
        etCommand.addTextChangedListener(watcher)
        etArgs.addTextChangedListener(watcher)
        etCwd.addTextChangedListener(watcher)

        localSection.addView(ThemeHelper.createFieldLabel(this, "启动命令（同时作为该主机恢复历史对话的默认命令）"))
        localSection.addView(etCommand)
        localSection.addView(ThemeHelper.createFieldLabel(this, "附加参数（可选）"))
        localSection.addView(etArgs)
        localSection.addView(ThemeHelper.createFieldLabel(this, "工作目录（输入或点击下方目录实时补全）"))
        localSection.addView(etCwd)

        val recentProjectPaths = buildList<Pair<String, String>> {
            val seen = LinkedHashSet<String>()
            fun compactDirLabel(raw: String): String {
                val parts = raw.trim().trimEnd('/', '\\').split('/', '\\').filter { it.isNotBlank() }
                val tail = when {
                    parts.size >= 2 -> "${parts[parts.size - 2]}/${parts.last()}"
                    parts.size == 1 -> parts[0]
                    else -> raw
                }
                return if (tail.length > 26) "…${tail.takeLast(25)}" else tail
            }
            fun offer(rawCwd: String) {
                if (size >= 6) return
                val clean = rawCwd.trim()
                if (clean.isEmpty()) return
                val key = normalizeDirKey(clean)
                if (seen.add(key)) {
                    add("项目: ${compactDirLabel(clean)}" to clean)
                }
            }
            val payload = latestPayload
            if (payload != null) {
                payload.tabs.sortedByDescending { it.lastActiveAt }.forEach { offer(it.cwd) }
                payload.conversations.sortedByDescending { it.lastActiveAt }.forEach { offer(it.cwd) }
            }
        }

        val pathCompleter = PathCompletionHelper(
            context = this,
            scope = scope,
            editText = etCwd,
            mode = "dir",
            hostTag = sheetTag,
            extraQuickPaths = recentProjectPaths,
            excludeHomeFromExtra = true,
            maxExtraQuickPaths = 3,
            onPayloadLoaded = { fsPayload ->
                detectedHomeDir = fsPayload.homeDir
                detectedDefaultIsHome = fsPayload.defaultCwdIsHome
                updatePreview()
            }
        )
        localSection.addView(
            pathCompleter.container,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (8 * dp).toInt()
            }
        )

        localSection.addView(
            tvPreview,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (12 * dp).toInt()
            }
        )
        localSection.addView(
            tvHomeCwdWarn,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // Initial Session Role Quick-Select (12-color Morandi chips; hidden for plain shell commands)
        val quickRolePresets = SessionRoleSheetHelper.getQuickPresets(sheetTag.hostId)
        var selectedInitialRole: SessionRolePreset? = null
        val roleQuickWrap = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (8 * dp).toInt(), 0, (2 * dp).toInt())
        }
        roleQuickWrap.addView(ThemeHelper.createFieldLabel(this, "初始角色（可选，创建后自动绑定）"))
        val roleQuickScroll = android.widget.HorizontalScrollView(this).apply {
            isHorizontalScrollBarEnabled = false
            isHorizontalFadingEdgeEnabled = true
            setFadingEdgeLength((24 * dp).toInt())
        }
        val roleQuickRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (4 * dp).toInt(), 0, (4 * dp).toInt())
        }
        val roleChipRefs = mutableListOf<Pair<SessionRolePreset?, TextView>>()
        val quickInsetV = (5 * dp).toInt()
        val quickPadV = (10 * dp).toInt()
        val darkInkRoleText = Color.parseColor("#0F172A")
        fun refreshQuickRoleChips() {
            val isNight = ThemeHelper.isNightMode(this@MainActivity)
            val accentBlue = ContextCompat.getColor(this@MainActivity, R.color.accent_blue)
            val pillBg = ContextCompat.getColor(this@MainActivity, R.color.bg_badge)
            val borderSubtle = ContextCompat.getColor(this@MainActivity, R.color.border_subtle)
            val textSec = ContextCompat.getColor(this@MainActivity, R.color.text_secondary)
            for ((preset, tv) in roleChipRefs) {
                val activeChip = selectedInitialRole?.roleId == preset?.roleId
                val bg = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = 999f * dp
                    if (preset == null) {
                        setColor(if (activeChip) accentBlue else pillBg)
                        if (!activeChip) setStroke((1 * dp).toInt().coerceAtLeast(1), borderSubtle)
                    } else {
                        val rc = UiFormatHelper.resolveRoleColor(this@MainActivity, preset.color)
                        if (activeChip) {
                            setColor(if (isNight) rc.dot else rc.fg)
                        } else {
                            setColor(rc.bg)
                            setStroke((1 * dp).toInt().coerceAtLeast(1), rc.border)
                        }
                    }
                }
                val mask = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = 999f * dp
                    setColor(Color.WHITE)
                }
                val rippleColor = if (preset == null) {
                    ContextCompat.getColor(this@MainActivity, R.color.fed_ripple_blue)
                } else {
                    val rc = UiFormatHelper.resolveRoleColor(this@MainActivity, preset.color)
                    androidx.core.graphics.ColorUtils.setAlphaComponent(rc.fg, if (isNight) 56 else 40)
                }
                val rippleBg = android.graphics.drawable.RippleDrawable(
                    android.content.res.ColorStateList.valueOf(rippleColor),
                    bg,
                    mask
                )
                tv.background = android.graphics.drawable.InsetDrawable(rippleBg, 0, quickInsetV, 0, quickInsetV)
                tv.setPadding((11 * dp).toInt(), quickPadV, (11 * dp).toInt(), quickPadV)
                tv.setTextColor(
                    when {
                        activeChip && preset == null -> Color.WHITE
                        activeChip -> if (isNight) darkInkRoleText else Color.WHITE
                        preset == null -> textSec
                        else -> UiFormatHelper.resolveRoleColor(this@MainActivity, preset.color).fg
                    }
                )
                tv.setTypeface(null, if (activeChip || preset != null) Typeface.BOLD else Typeface.NORMAL)
            }
        }
        val noneRoleChip = TextView(this).apply {
            text = "不指定"
            textSize = 12f
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            setPadding((11 * dp).toInt(), quickPadV, (11 * dp).toInt(), quickPadV)
            isClickable = true
            isFocusable = true
            setOnClickListener {
                selectedInitialRole = null
                refreshQuickRoleChips()
            }
        }
        roleChipRefs.add(null to noneRoleChip)
        roleQuickRow.addView(noneRoleChip, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            marginEnd = (6 * dp).toInt()
        })
        for (preset in quickRolePresets) {
            val chip = TextView(this).apply {
                text = preset.badge.ifBlank { preset.name }
                textSize = 12f
                maxLines = 1
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                setPadding((11 * dp).toInt(), quickPadV, (11 * dp).toInt(), quickPadV)
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    selectedInitialRole = if (selectedInitialRole?.roleId == preset.roleId) null else preset
                    refreshQuickRoleChips()
                }
            }
            roleChipRefs.add(preset to chip)
            roleQuickRow.addView(chip, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginEnd = (6 * dp).toInt()
            })
        }
        refreshQuickRoleChips()
        roleQuickScroll.addView(roleQuickRow)
        roleQuickWrap.addView(roleQuickScroll)
        roleQuickWrapRef = roleQuickWrap
        box.addView(roleQuickWrap)

        val scroll = androidx.core.widget.NestedScrollView(this).apply {
            isVerticalScrollBarEnabled = false
            isNestedScrollingEnabled = true
            addView(box)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f))

        val actions = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (14 * dp).toInt(), 0, 0)
        }
        val btnCancel = com.google.android.material.button.MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "取消"
            textSize = 13.5f
            setOnClickListener {
                hideKeyboard(root)
                sheet.dismiss()
            }
        }
        val btnCreate = com.google.android.material.button.MaterialButton(this).apply {
            text = "创建并进入"
            textSize = 13.5f
            setOnClickListener {
                hideKeyboard(root)
                if (app.currentHostEpoch() != sheetTag.epoch || app.getActiveHostId() != sheetTag.hostId) {
                    sheet.dismiss()
                    Toast.makeText(this@MainActivity, "主机已切换，已取消本次创建", Toast.LENGTH_SHORT).show()
                    return@setOnClickListener
                }
                val reqTag = sheetTag
                if (isAStudioSelected()) {
                    if (isCreatingAStudio) return@setOnClickListener
                    val promptText = etAStudioPrompt.text?.toString()?.trim().orEmpty()
                    if (promptText.isEmpty()) {
                        Toast.makeText(this@MainActivity, "请输入首条任务或指令", Toast.LENGTH_SHORT).show()
                        etAStudioPrompt.requestFocus()
                        return@setOnClickListener
                    }
                    isCreatingAStudio = true
                    refreshChips()
                    syncCreateButton()
                    astudioCreateJob?.cancel()
                    astudioCreateJob = scope.launch {
                        try {
                            val res = withContext(Dispatchers.IO) {
                                app.api.createAStudioSession(
                                    text = promptText,
                                    projectId = selAStudioProjectId,
                                    modelId = selAStudioModelId,
                                    reasoningEffort = selAStudioEffort,
                                    permissionMode = selAStudioPerm,
                                    hostTag = reqTag
                                )
                            }
                            if (app.currentHostEpoch() != reqTag.epoch || isFinishing || isDestroyed) return@launch
                            if (res.conversationId.isNotBlank()) {
                                ChatSessionStore.promoteAStudioConversation(reqTag.hostId, res.conversationId)
                            }
                            val initRole = selectedInitialRole
                            if (initRole != null && (res.conversationId.isNotBlank() || res.wtPid > 0L)) {
                                runCatching {
                                    withContext(Dispatchers.IO) {
                                        app.api.saveSessionRole(
                                            conversationId = res.conversationId,
                                            wtPid = res.wtPid,
                                            roleId = initRole.roleId,
                                            name = initRole.name,
                                            badge = initRole.badge,
                                            color = initRole.color,
                                            prompt = initRole.prompt,
                                            extraConstraints = "",
                                            enforcement = initRole.defaultEnforcement.ifBlank { "prompt_only" },
                                            hostTag = reqTag
                                        )
                                    }
                                }
                            }
                            if (sheet.isShowing) sheet.dismiss()
                            Toast.makeText(this@MainActivity, "已新建 AStudio 对话", Toast.LENGTH_SHORT).show()
                            loadConversations(showErrors = false)
                            if (res.conversationId.isNotBlank() || res.wtPid > 0L) {
                                startActivity(
                                    Intent(this@MainActivity, ChatActivity::class.java).apply {
                                        putExtra(ChatActivity.EXTRA_HOST_ID, reqTag.hostId)
                                        putExtra(ChatActivity.EXTRA_CONV_ID, res.conversationId)
                                        putExtra(ChatActivity.EXTRA_WT_PID, res.wtPid)
                                        putExtra(ChatActivity.EXTRA_TITLE, promptText.take(36))
                                    }
                                )
                            }
                        } catch (t: Throwable) {
                            if (t is kotlinx.coroutines.CancellationException) throw t
                            if (t is HostSwitchingException) return@launch
                            if (!sheetClosed && !isFinishing && !isDestroyed && app.currentHostEpoch() == reqTag.epoch) {
                                isCreatingAStudio = false
                                refreshChips()
                                syncCreateButton()
                                Toast.makeText(this@MainActivity, "创建 AStudio 对话失败: ${t.message}", Toast.LENGTH_LONG).show()
                            }
                        }
                    }
                    return@setOnClickListener
                }
                val cmd = etCommand.text.toString().trim().ifEmpty { AgyChatApp.DEFAULT_LAUNCH_CMD }
                val args = etArgs.text.toString().trim()
                val cwd = etCwd.text.toString().trim().ifEmpty { AgyChatApp.DEFAULT_LAUNCH_CWD }
                app.saveLaunchDefaults(cmd, args, cwd)
                val isPlainShell = RoleFilterLogic.isPlainShellCommand(cmd)
                val initRoleForNewTab = if (isPlainShell) null else selectedInitialRole
                sheet.dismiss()
                scope.launch {
                    try {
                        val pid = withContext(Dispatchers.IO) {
                            app.api.createNewSession(cwd, cmd, args, hostTag = reqTag)
                        }
                        if (app.currentHostEpoch() != reqTag.epoch) return@launch
                        if (initRoleForNewTab != null && pid > 0L) {
                            runCatching {
                                withContext(Dispatchers.IO) {
                                    app.api.saveSessionRole(
                                        conversationId = "",
                                        wtPid = pid,
                                        roleId = initRoleForNewTab.roleId,
                                        name = initRoleForNewTab.name,
                                        badge = initRoleForNewTab.badge,
                                        color = initRoleForNewTab.color,
                                        prompt = initRoleForNewTab.prompt,
                                        extraConstraints = "",
                                        enforcement = initRoleForNewTab.defaultEnforcement.ifBlank { "prompt_only" },
                                        hostTag = reqTag
                                    )
                                }
                            }
                        }
                        Toast.makeText(this@MainActivity, "已创建终端标签 PID=$pid", Toast.LENGTH_SHORT).show()
                        loadConversations(showErrors = false)
                        val intent = if (!isPlainShell) {
                            Intent(this@MainActivity, ChatActivity::class.java).apply {
                                putExtra(ChatActivity.EXTRA_HOST_ID, reqTag.hostId)
                                putExtra(ChatActivity.EXTRA_WT_PID, pid)
                                putExtra(ChatActivity.EXTRA_TITLE, if (cwd.isNotBlank()) "$cmd ($cwd)" else cmd)
                                putExtra(ChatActivity.EXTRA_CWD, cwd)
                            }
                        } else {
                            Intent(this@MainActivity, TerminalActivity::class.java).apply {
                                putExtra(TerminalActivity.EXTRA_HOST_ID, reqTag.hostId)
                                putExtra(TerminalActivity.EXTRA_WT_PID, pid)
                                putExtra(TerminalActivity.EXTRA_TITLE, if (cwd.isNotBlank()) "$cmd ($cwd)" else cmd)
                            }
                        }
                        startActivity(intent)
                    } catch (t: Throwable) {
                        if (t is HostSwitchingException) return@launch
                        Toast.makeText(this@MainActivity, "创建失败: ${t.message}", Toast.LENGTH_LONG).show()
                    }
                }
            }
        }
        btnCreateRef = btnCreate
        actions.addView(btnCancel, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (10 * dp).toInt() })
        actions.addView(btnCreate, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.6f))
        root.addView(actions)

        refreshChips()
        updatePreview()

        sheet.setContentView(root)
        sheet.setOnDismissListener {
            sheetClosed = true
            astudioJob?.cancel()
            astudioStartJob?.cancel()
            astudioCreateJob?.cancel()
            pathCompleter.dispose()
            hideKeyboard(root)
        }
        ThemeHelper.safeShowSheet(this, sheet)
    }

    private fun hideKeyboard(view: View? = currentFocus ?: window.decorView) {
        val imm = getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager ?: return
        val token = view?.windowToken ?: window.decorView.windowToken
        imm.hideSoftInputFromWindow(token, 0)
    }

    // =========================================================================
    // Single-Host Editor / Add Host Sheet
    // =========================================================================

    private fun openWebSessionsForHost(host: HostProfile) {
        if (host.mode != ConnectionMode.RELAY || !host.hasRelayConfigured()) {
            Toast.makeText(this, "仅公网加密中转（RELAY）主机支持公网网页会话管理", Toast.LENGTH_SHORT).show()
            return
        }
        WebLoginSheetHelper.showWebSessionsSheet(
            activity = this,
            host = host,
            onSessionsChanged = { count ->
                cachedWebSessionCounts[host.id] = count
            }
        )
    }

    private fun showHostEditorSheet(editingHost: HostProfile?) {
        val app = AgyChatApp.instance
        val latestEditingHost = editingHost?.let { HostStore.getHost(it.id) ?: it }
        val isEditingCurrent = latestEditingHost != null && latestEditingHost.id == app.getActiveHostId()
        val st = if (isEditingCurrent) app.getActiveTunnelStatus() else null
        val dp = resources.displayMetrics.density

        val showBack = GlobalMoreSheetHelper.willHaveBackParent(this, "host_editor")
        hostEditorSheet = null
        val (sheet, root) = ThemeHelper.createStyledSheet(this)
        hostEditorSheet = sheet
        val sheetTitle = if (editingHost != null) "主机设置 · ${editingHost.name}" else "添加新主机"
        root.addView(
            ThemeHelper.createSheetHeader(
                context = this,
                title = sheetTitle,
                subtitle = appVersionFull,
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(this) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(this) }
            )
        )

        val box = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, (2 * dp).toInt(), 0, (4 * dp).toInt())
        }

        if (isEditingCurrent && st != null) {
            val tvState = TextView(this).apply {
                text = buildString {
                    append("模式：${editingHost!!.mode.displayName}  ·  状态：${st.state}")
                    if (st.rttMs > 0) append(" (${st.rttMs}ms)")
                    append("\n")
                    if (editingHost.mode == ConnectionMode.RELAY) {
                        if (st.state == "running" &&
                            (st.transportPath == TsnetStatus.TRANSPORT_LAN_P2P ||
                                st.transportPath == TsnetStatus.TRANSPORT_WAN_P2P)
                        ) {
                            append("通道：${formatRelayTransportSubtitle(st)}\n")
                        }
                        if (editingHost.relayDeviceId.isNotBlank()) append("授权设备 ID：${editingHost.relayDeviceId}\n")
                        if (st.deviceFp.length >= 16) append("手机指纹：${st.deviceFp.take(10)}...${st.deviceFp.takeLast(6)}\n")
                    } else if (st.tailscaleIp.isNotBlank()) {
                        append("Tailscale IP：${st.tailscaleIp}\n")
                    }
                    if (st.proxyPort > 0) append("本地鉴权代理：127.0.0.1:${st.proxyPort}\n")
                    if (st.lastError.isNotBlank()) append("最近错误：${st.lastError}\n")
                }.trim()
                setTextColor(ContextCompat.getColor(this@MainActivity, R.color.text_secondary))
                textSize = 12f
                setLineSpacing(0f, 1.25f)
                setBackgroundResource(R.drawable.bg_tool_card)
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
            }
            box.addView(tvState)
        }

        if (editingHost != null && editingHost.mode == ConnectionMode.RELAY && editingHost.hasRelayConfigured()) {
            val cachedWebCount = cachedWebSessionCounts[editingHost.id] ?: 0
            val webSessionsCard = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                minimumHeight = (52 * dp).toInt()
                setBackgroundResource(R.drawable.bg_option_normal_ripple)
                setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                isClickable = true
                isFocusable = true
                contentDescription = "管理 ${editingHost.name} 的已授权网页会话"
                setOnClickListener {
                    openWebSessionsForHost(editingHost)
                }
            }
            webSessionsCard.addView(
                ImageView(this).apply {
                    setImageResource(R.drawable.ic_fed_shield)
                    setColorFilter(ContextCompat.getColor(this@MainActivity, R.color.accent_blue_text))
                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                },
                LinearLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt()).apply {
                    marginEnd = (10 * dp).toInt()
                }
            )
            val webInfoCol = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
            webInfoCol.addView(TextView(this).apply {
                text = "管理已授权网页会话"
                textSize = 13.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(this@MainActivity, R.color.text_primary))
            })
            webInfoCol.addView(TextView(this).apply {
                text = if (cachedWebCount > 0) {
                    "当前已知 $cachedWebCount 个活跃网页会话 · 点击查看或下线"
                } else {
                    "查看该电脑的公网网页登录会话并支持一键下线"
                }
                textSize = 11.5f
                setTextColor(ContextCompat.getColor(this@MainActivity, R.color.text_secondary))
                setPadding(0, (2 * dp).toInt(), 0, 0)
            })
            webSessionsCard.addView(webInfoCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            webSessionsCard.addView(TextView(this).apply {
                text = "管理 ›"
                textSize = 12.5f
                setTypeface(typeface, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(this@MainActivity, R.color.accent_blue_text))
                setPadding((8 * dp).toInt(), 0, 0, 0)
            })
            box.addView(
                webSessionsCard,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = if (isEditingCurrent && st != null) (10 * dp).toInt() else (2 * dp).toInt()
                }
            )
        }

        val quickRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (10 * dp).toInt(), 0, (4 * dp).toInt())
        }
        var selectedMode = editingHost?.mode ?: ConnectionMode.RELAY

        val etHostName = ThemeHelper.createStyledEditText(this, "主机别名，例如 MacBook Pro / 公司台式机", editingHost?.name.orEmpty())

        val relayGroup = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        val etRelayUrl = ThemeHelper.createStyledEditText(this, "中转地址 (wss://relay.example.com/v1)", editingHost?.relayUrl.orEmpty())
        val etRelayNode = ThemeHelper.createStyledEditText(this, "电脑节点 ID (32位 hex)", editingHost?.relayNodeId.orEmpty())
        val etRelayPcFp = ThemeHelper.createStyledEditText(this, "电脑公钥指纹（64 位十六进制）", editingHost?.relayPcFp.orEmpty())
        val etRelayToken = ThemeHelper.createStyledEditText(this, "中转访问令牌（留空保持已保存令牌）").apply {
            inputType = android.text.InputType.TYPE_CLASS_TEXT or android.text.InputType.TYPE_TEXT_VARIATION_PASSWORD
        }
        relayGroup.addView(ThemeHelper.createFieldLabel(this, "公网中转地址 (wss://)"))
        relayGroup.addView(etRelayUrl)
        relayGroup.addView(ThemeHelper.createFieldLabel(this, "电脑节点 ID"))
        relayGroup.addView(etRelayNode)
        relayGroup.addView(ThemeHelper.createFieldLabel(this, "电脑公钥指纹"))
        relayGroup.addView(etRelayPcFp)
        relayGroup.addView(ThemeHelper.createFieldLabel(this, "中转访问令牌（可选）"))
        relayGroup.addView(etRelayToken)

        val tsGroup = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        val etTargetAddr = ThemeHelper.createStyledEditText(this, "例如 http://100.x.y.z:7681 或 https://...", editingHost?.tsTargetAddr.orEmpty())
        val etTargetHost = ThemeHelper.createStyledEditText(this, "可选 HTTPS Host 域名 (HTTP 模式留空)", editingHost?.tsTargetHost.orEmpty())
        val etAuthKey = ThemeHelper.createStyledEditText(this, "可选：一次性 Tailscale AuthKey（不落盘）").apply {
            inputType = android.text.InputType.TYPE_CLASS_TEXT or android.text.InputType.TYPE_TEXT_VARIATION_PASSWORD
        }
        tsGroup.addView(ThemeHelper.createFieldLabel(this, "目标电脑地址"))
        tsGroup.addView(etTargetAddr)
        tsGroup.addView(ThemeHelper.createFieldLabel(this, "HTTPS Host 域名（可选）"))
        tsGroup.addView(etTargetHost)
        tsGroup.addView(ThemeHelper.createFieldLabel(this, "Tailscale AuthKey（可选）"))
        tsGroup.addView(etAuthKey)

        val directGroup = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        val etDirectUrl = ThemeHelper.createStyledEditText(this, "例如 http://ip:7681 或 https://host", editingHost?.directUrl.orEmpty())
        directGroup.addView(ThemeHelper.createFieldLabel(this, "直连服务地址"))
        directGroup.addView(etDirectUrl)

        val etDefaultCmd = ThemeHelper.createStyledEditText(
            this,
            "例如 claude / codex / pi / agy",
            editingHost?.launchCmd ?: AgyChatApp.DEFAULT_LAUNCH_CMD
        )

        val modeOptions = listOf(
            Triple(ConnectionMode.RELAY, "公网加密中转", "零信任 E2EE · 免 Tailscale"),
            Triple(ConnectionMode.TSNET, "内置 Tailscale", "免开系统 VPN"),
            Triple(ConnectionMode.DIRECT, "直连模式", "局域网 / 自定义地址")
        )
        val initialModeIdx = modeOptions.indexOfFirst { it.first == selectedMode }.coerceAtLeast(0)
        val modeTabBar = SlidingSegmentedTabBar(
            context = this,
            items = modeOptions.map { SlidingSegmentedTabBar.TabItem(it.second, it.third) },
            initialIndex = initialModeIdx
        )
        val modePager = SwipeableTabPager(
            context = this,
            pages = listOf(relayGroup, tsGroup, directGroup),
            initialPage = initialModeIdx,
            uniformHeight = false
        )
        val tvFormError = TextView(this).apply {
            textSize = 12f
            setTextColor(ContextCompat.getColor(this@MainActivity, R.color.status_red_text))
            setPadding((2 * dp).toInt(), (8 * dp).toInt(), (2 * dp).toInt(), 0)
            visibility = View.GONE
        }
        fun showFormError(msg: String, focusTarget: android.widget.EditText? = null) {
            tvFormError.text = msg
            tvFormError.visibility = View.VISIBLE
            focusTarget?.requestFocus()
        }
        fun clearFormError() {
            if (tvFormError.visibility != View.GONE) {
                tvFormError.text = ""
                tvFormError.visibility = View.GONE
            }
        }
        val clearErrorWatcher = object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                clearFormError()
            }
        }
        etRelayUrl.addTextChangedListener(clearErrorWatcher)
        etDirectUrl.addTextChangedListener(clearErrorWatcher)
        etRelayToken.addTextChangedListener(clearErrorWatcher)

        modePager.attachTabBar(modeTabBar)
        modePager.onPageSelected = { idx, _ ->
            selectedMode = modeOptions[idx.coerceIn(0, modeOptions.lastIndex)].first
            clearFormError()
        }

        fun updateModeUi(animate: Boolean = true) {
            val idx = modeOptions.indexOfFirst { it.first == selectedMode }.coerceAtLeast(0)
            modePager.setCurrentPage(idx, animate = animate)
            clearFormError()
        }

        val btnScanQr = com.google.android.material.button.MaterialButton(this).apply {
            text = "扫码配对"
            textSize = 12.5f
            setOnClickListener {
                launchQrScanner()
            }
        }
        val btnPastePair = com.google.android.material.button.MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "粘贴链接"
            textSize = 12.5f
            setOnClickListener {
                val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? android.content.ClipboardManager
                val clip = cm?.primaryClip?.getItemAt(0)?.coerceToText(this@MainActivity)?.toString().orEmpty()
                val parsed = app.parsePairUri(clip)
                if (parsed == null) {
                    Toast.makeText(
                        this@MainActivity,
                        "剪贴板未检测到有效配对链接（请在电脑运行 iflyterm pair --relay 或 pair）",
                        Toast.LENGTH_LONG
                    ).show()
                    return@setOnClickListener
                }
                if (parsed.mode == ConnectionMode.RELAY && parsed.pairCode.isNotEmpty()) {
                    sheet.dismiss()
                    showConfirmPairDialog(parsed)
                    return@setOnClickListener
                }
                selectedMode = parsed.mode
                if (parsed.pcName.isNotBlank() && etHostName.text.isNullOrBlank()) {
                    etHostName.setText(parsed.pcName)
                }
                when (parsed.mode) {
                    ConnectionMode.RELAY -> {
                        etRelayUrl.setText(parsed.relayUrl)
                        etRelayNode.setText(parsed.nodeId)
                        etRelayPcFp.setText(parsed.pcFp)
                        if (parsed.relayToken.isNotBlank()) etRelayToken.setText(parsed.relayToken)
                    }
                    ConnectionMode.TSNET -> {
                        etTargetAddr.setText(parsed.targetAddr)
                        etTargetHost.setText(parsed.targetHost)
                        etDirectUrl.setText(parsed.directUrl)
                    }
                    ConnectionMode.DIRECT -> {
                        etDirectUrl.setText(parsed.directUrl)
                    }
                }
                updateModeUi()
                Toast.makeText(this@MainActivity, "已填充配对信息，点「保存并连接」生效", Toast.LENGTH_SHORT).show()
            }
        }
        quickRow.addView(btnScanQr, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
        quickRow.addView(btnPastePair, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        box.addView(quickRow)

        val quickRow2 = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (4 * dp).toInt(), 0, (4 * dp).toInt())
        }
        val btnSwitchHost = com.google.android.material.button.MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "切换 / 管理主机"
            textSize = 12.5f
            setOnClickListener {
                showHostManagerSheet()
            }
        }
        val btnGlobalSettings = com.google.android.material.button.MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "全局与安全设置"
            textSize = 12.5f
            setOnClickListener {
                showGlobalSettingsSheet()
            }
        }
        quickRow2.addView(btnSwitchHost, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
        quickRow2.addView(btnGlobalSettings, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        box.addView(quickRow2)

        box.addView(ThemeHelper.createFieldLabel(this, "主机别名"))
        box.addView(etHostName)

        box.addView(ThemeHelper.createFieldLabel(this, "连接方式（支持左右滑动切换）"))
        box.addView(
            modeTabBar,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (4 * dp).toInt()
                bottomMargin = (4 * dp).toInt()
            }
        )
        box.addView(
            modePager,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        updateModeUi(animate = false)
        box.addView(ThemeHelper.createFieldLabel(this, "该主机默认启动 / 恢复命令"))
        box.addView(etDefaultCmd)

        val initialNoLocalCache = latestEditingHost?.noLocalCache == true
        val swNoLocalCache = com.google.android.material.materialswitch.MaterialSwitch(this).apply {
            isChecked = initialNoLocalCache
            isFocusable = false
            contentDescription = "此主机禁用本地缓存"
        }
        val noLocalCacheRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (56 * dp).toInt()
            val rippleTv = android.util.TypedValue()
            val rippleColor = if (theme.resolveAttribute(android.R.attr.colorControlHighlight, rippleTv, true)) {
                if (rippleTv.resourceId != 0) ContextCompat.getColor(this@MainActivity, rippleTv.resourceId) else rippleTv.data
            } else {
                ContextCompat.getColor(this@MainActivity, R.color.fed_ripple_blue)
            }
            val cardContent = ContextCompat.getDrawable(this@MainActivity, R.drawable.bg_settings_group)
            val rippleMask = android.graphics.drawable.GradientDrawable().apply {
                shape = android.graphics.drawable.GradientDrawable.RECTANGLE
                cornerRadius = 12f * dp
                setColor(android.graphics.Color.WHITE)
            }
            background = android.graphics.drawable.RippleDrawable(
                android.content.res.ColorStateList.valueOf(rippleColor),
                cardContent,
                rippleMask
            )
            setPadding((12 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt())
            isClickable = true
            isFocusable = true
            setOnClickListener { swNoLocalCache.toggle() }
        }
        val noCacheTextCol = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        noCacheTextCol.addView(TextView(this).apply {
            text = "此主机禁用本地缓存"
            textSize = 14f
            setTextColor(ContextCompat.getColor(this@MainActivity, R.color.text_primary))
        })
        noCacheTextCol.addView(TextView(this).apply {
            text = "开启后该主机预览与快照均不落盘，切换或退出即清内存"
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(this@MainActivity, R.color.text_secondary))
            setLineSpacing(0f, 1.25f)
            setPadding(0, (2 * dp).toInt(), 0, 0)
        })
        noLocalCacheRow.addView(
            noCacheTextCol,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginEnd = (10 * dp).toInt()
            }
        )
        noLocalCacheRow.addView(swNoLocalCache)
        box.addView(
            noLocalCacheRow,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (12 * dp).toInt()
            }
        )

        box.setPadding(box.paddingLeft, box.paddingTop, box.paddingRight, (12 * dp).toInt())
        val maxScrollH = (resources.displayMetrics.heightPixels * 0.60f).toInt()
        val scroll = MaxHeightScrollView(this, maxScrollH).apply {
            isVerticalScrollBarEnabled = true
            isVerticalFadingEdgeEnabled = true
            setFadingEdgeLength((16 * dp).toInt())
            addView(box)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        root.addView(
            tvFormError,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        root.addView(
            View(this).apply {
                setBackgroundColor(ContextCompat.getColor(this@MainActivity, R.color.border_subtle))
            },
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (1 * dp).toInt().coerceAtLeast(1)).apply {
                topMargin = (6 * dp).toInt()
            }
        )

        val bottomBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (10 * dp).toInt(), 0, 0)
        }
        val btnCancel = com.google.android.material.button.MaterialButton(
            this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle
        ).apply {
            text = "取消"
            textSize = 13f
            setOnClickListener {
                hideKeyboard(root)
                if (GlobalMoreSheetHelper.canGoBack(this@MainActivity)) {
                    GlobalMoreSheetHelper.navigateBack(this@MainActivity)
                } else {
                    GlobalMoreSheetHelper.dismissAllMenuSheets(this@MainActivity)
                }
            }
        }
        val btnSave = com.google.android.material.button.MaterialButton(this).apply {
            text = if (editingHost != null) "保存并连接" else "添加并连接"
            textSize = 13.5f
            setOnClickListener {
                val relayUrl = etRelayUrl.text.toString().trim()
                if (selectedMode == ConnectionMode.RELAY && relayUrl.isNotBlank() && !relayUrl.startsWith("wss://", ignoreCase = true)) {
                    showFormError("中转地址必须使用 wss:// 加密协议", etRelayUrl)
                    return@setOnClickListener
                }
                val directUrl = etDirectUrl.text.toString().trim()
                if (selectedMode == ConnectionMode.DIRECT && directUrl.isNotBlank() && !AgyChatApp.isValidHttpOrHttpsUrl(directUrl)) {
                    showFormError("请输入合法的 http:// 或 https:// 直连地址", etDirectUrl)
                    return@setOnClickListener
                }
                val targetAddr = etTargetAddr.text.toString().trim()
                val targetHost = etTargetHost.text.toString().trim()
                val authKey = etAuthKey.text.toString().trim()
                val relayNode = etRelayNode.text.toString().trim().lowercase(Locale.US)
                val relayFp = etRelayPcFp.text.toString().trim().lowercase(Locale.US)
                val relayTokInput = etRelayToken.text.toString().trim()
                if (selectedMode == ConnectionMode.RELAY && relayTokInput.startsWith("ift1.", ignoreCase = true)) {
                    showFormError(
                        "官方通行证仅支持通过登录或扫码配对自动下发，请勿手动填入自建令牌栏",
                        etRelayToken
                    )
                    return@setOnClickListener
                }
                clearFormError()
                hideKeyboard(root)
                val defaultCmd = etDefaultCmd.text.toString().trim().ifBlank { AgyChatApp.DEFAULT_LAUNCH_CMD }
                val rawName = etHostName.text.toString().trim()
                val resolvedName = rawName.ifBlank {
                    HostStore.defaultNameFor(selectedMode, "", relayNode, targetAddr, targetHost, directUrl)
                }

                val preservedRelaySub = if (
                    selectedMode == ConnectionMode.RELAY &&
                    relayTokInput.isEmpty() &&
                    !editingHost?.relaySub.isNullOrBlank() &&
                    io.qzz.ifly.agychat.data.RelayAccountStore.isOfficialRelayUrl(
                        app.getRelayStateDir().absolutePath,
                        relayUrl
                    )
                ) editingHost!!.relaySub else ""

                val nextNoLocalCache = swNoLocalCache.isChecked
                val profile = (latestEditingHost ?: HostProfile(
                    id = HostStore.newHostId(),
                    name = resolvedName,
                    mode = selectedMode
                )).copy(
                    name = resolvedName,
                    mode = selectedMode,
                    relayUrl = relayUrl,
                    relayNodeId = relayNode,
                    relayPcFp = relayFp,
                    relaySub = preservedRelaySub,
                    tsTargetAddr = targetAddr,
                    tsTargetHost = targetHost,
                    directUrl = directUrl,
                    launchCmd = defaultCmd,
                    lastUsedAt = System.currentTimeMillis(),
                    noLocalCache = nextNoLocalCache
                )
                sheet.dismiss()
                resetConnectionTracking(clearFetchError = true)
                val saved = app.saveHostProfileAsync(
                    profile = profile,
                    relayTokenUpdate = if (relayTokInput.isNotEmpty()) relayTokInput else null,
                    tsAuthKey = authKey,
                    switchToIt = true
                )
                updateHostHeaderUi()
                if (latestEditingHost != null && !initialNoLocalCache && nextNoLocalCache) {
                    app.clearHostLocalCachesAsync(saved.id) {
                        runOnUiThread {
                            if (!isFinishing && !isDestroyed) {
                                Toast.makeText(this@MainActivity, "已停用并清理该主机本地缓存", Toast.LENGTH_SHORT).show()
                            }
                        }
                    }
                } else {
                    Toast.makeText(this@MainActivity, "已保存「${saved.name}」，正在后台连接...", Toast.LENGTH_SHORT).show()
                }
                refreshStatusUi()
            }
        }
        bottomBar.addView(btnCancel, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (10 * dp).toInt() })
        bottomBar.addView(btnSave, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.5f))
        root.addView(bottomBar)

        sheet.setContentView(root)
        sheet.setOnDismissListener {
            if (hostEditorSheet === sheet) hostEditorSheet = null
            hideKeyboard(root)
        }
        GlobalMoreSheetHelper.pushPageAndShow(
            activity = this,
            routeKey = "host_editor",
            dialog = sheet,
            reopenSelf = { showHostEditorSheet(latestEditingHost?.let { HostStore.getHost(it.id) ?: it }) }
        )
    }
}

sealed class ListRow {
    abstract val stableKey: String
    data class Header(val id: String, val title: String) : ListRow() {
        override val stableKey: String get() = "hdr:$id"
    }
    data class TabRow(
        val tab: AgyTabSummary,
        val draftPreview: String,
        val searchHit: AgySearchHit? = null,
        val searchHighlightQuery: String = "",
        val isDismissingState: Boolean = false,
        val teamBadgeLabel: String = ""
    ) : ListRow() {
        override val stableKey: String get() = "tab:${tab.wtPid}"
    }
    data class HistoryRow(
        val conv: AgyConversationSummary,
        val isHidden: Boolean,
        val draftPreview: String,
        val searchHit: AgySearchHit? = null,
        val searchHighlightQuery: String = "",
        val allowSwipe: Boolean = true
    ) : ListRow() {
        override val stableKey: String get() = "hist:${conv.conversationId}"
    }
    data class LoadMoreHistory(
        val remaining: Int,
        val hiddenCount: Int = 0
    ) : ListRow() {
        override val stableKey: String get() = "load_more_history"
    }
    data class AStudioFolderHeader(
        val count: Int,
        val expanded: Boolean
    ) : ListRow() {
        override val stableKey: String get() = "astudio_folder"
    }
}

class ConversationListAdapter(
    private val onClick: (ListRow) -> Unit,
    private val onLongClick: (ListRow) -> Unit,
    private val onSwipeAction: (ListRow) -> Unit,
    private val onSwipeDraggingChanged: (Boolean) -> Unit,
    private val onDismissState: (AgyTabSummary) -> Unit,
    private val onOpenTasks: (AgyTabSummary) -> Unit,
    private val onOpenTimers: (AgyTabSummary) -> Unit,
    private val onRoleClick: (ListRow) -> Unit,
    private val onAliasClick: (ListRow) -> Unit,
    private val onFedClick: (AgyTabSummary) -> Unit,
    private val onTeamClick: (AgyTabSummary) -> Unit,
    private val onRoundtableClick: (AgyTabSummary, RoundtableV2Logic.HomeMemberRoundtableChip) -> Unit
) : RecyclerView.Adapter<RecyclerView.ViewHolder>() {

    private var rows: List<ListRow> = emptyList()
    private var openedSwipeKey: String? = null
    private var attachedRv: RecyclerView? = null

    fun currentRows(): List<ListRow> = rows

    fun findPositionByStableKey(stableKey: String): Int = rows.indexOfFirst { it.stableKey == stableKey }

    fun hasActiveDynamicBadges(): Boolean = rows.any { row ->
        row is ListRow.TabRow && (
            row.tab.activeTasks.isNotEmpty() ||
                row.tab.activeTimers.isNotEmpty() ||
                row.tab.fedExposure?.active == true
            )
    }

    fun refreshVisibleBadgeTimers() {
        val rv = attachedRv ?: return
        val nowMs = System.currentTimeMillis()
        for (i in 0 until rv.childCount) {
            val child = rv.getChildAt(i) ?: continue
            val vh = rv.getChildViewHolder(child) as? ItemVH ?: continue
            vh.refreshDynamicBadges(nowMs)
        }
    }

    override fun onAttachedToRecyclerView(recyclerView: RecyclerView) {
        super.onAttachedToRecyclerView(recyclerView)
        attachedRv = recyclerView
    }

    override fun onDetachedFromRecyclerView(recyclerView: RecyclerView) {
        if (attachedRv === recyclerView) attachedRv = null
        super.onDetachedFromRecyclerView(recyclerView)
    }

    override fun onViewAttachedToWindow(holder: RecyclerView.ViewHolder) {
        super.onViewAttachedToWindow(holder)
        if (holder is ItemVH) {
            holder.syncRevealed(openedSwipeKey != null && openedSwipeKey == holder.boundRowKey)
        }
    }

    fun closeOpenSwipe(animate: Boolean = true, exceptKey: String? = null) {
        val currentOpen = openedSwipeKey
        if (currentOpen != null && currentOpen != exceptKey) {
            openedSwipeKey = null
        }
        val rv = attachedRv ?: return
        for (i in 0 until rv.childCount) {
            val vh = rv.getChildViewHolder(rv.getChildAt(i)) as? ItemVH ?: continue
            if (exceptKey != null && vh.boundRowKey == exceptKey) continue
            vh.closeSwipe(animate)
        }
    }

    fun submit(newRows: List<ListRow>) {
        if (openedSwipeKey != null && newRows.none { row ->
            row.stableKey == openedSwipeKey && (row !is ListRow.HistoryRow || row.allowSwipe)
        }) {
            openedSwipeKey = null
        }
        val oldRows = rows
        val diff = DiffUtil.calculateDiff(object : DiffUtil.Callback() {
            override fun getOldListSize(): Int = oldRows.size
            override fun getNewListSize(): Int = newRows.size
            override fun areItemsTheSame(oldItemPosition: Int, newItemPosition: Int): Boolean =
                oldRows[oldItemPosition].stableKey == newRows[newItemPosition].stableKey
            override fun areContentsTheSame(oldItemPosition: Int, newItemPosition: Int): Boolean =
                oldRows[oldItemPosition] == newRows[newItemPosition]
        }, true)
        rows = newRows
        diff.dispatchUpdatesTo(this)
    }

    override fun getItemViewType(position: Int): Int = when (rows[position]) {
        is ListRow.Header -> 0
        is ListRow.LoadMoreHistory -> 2
        is ListRow.AStudioFolderHeader -> 3
        else -> 1
    }

    override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): RecyclerView.ViewHolder {
        val inf = LayoutInflater.from(parent.context)
        return when (viewType) {
            0 -> {
                val v = inf.inflate(R.layout.item_section_header, parent, false) as TextView
                HeaderVH(v)
            }
            2 -> {
                val ctx = parent.context
                val dp = ctx.resources.displayMetrics.density
                val box = LinearLayout(ctx).apply {
                    layoutParams = RecyclerView.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    )
                    gravity = Gravity.CENTER
                    setPadding((16 * dp).toInt(), (10 * dp).toInt(), (16 * dp).toInt(), (14 * dp).toInt())
                }
                val btn = TextView(ctx).apply {
                    textSize = 13f
                    setTextColor(ContextCompat.getColor(ctx, R.color.accent_blue))
                    setBackgroundResource(R.drawable.bg_pill)
                    setPadding((18 * dp).toInt(), (9 * dp).toInt(), (18 * dp).toInt(), (9 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                }
                box.addView(btn)
                LoadMoreVH(box, btn)
            }
            3 -> {
                val ctx = parent.context
                val dp = ctx.resources.displayMetrics.density
                val row = LinearLayout(ctx).apply {
                    layoutParams = RecyclerView.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    ).apply {
                        setMargins((12 * dp).toInt(), (6 * dp).toInt(), (12 * dp).toInt(), (4 * dp).toInt())
                    }
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    setBackgroundResource(R.drawable.bg_card_clickable)
                    setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                }
                val icon = android.widget.ImageView(ctx).apply {
                    setImageResource(R.drawable.ic_provider_astudio)
                    scaleType = android.widget.ImageView.ScaleType.FIT_CENTER
                }
                val titleTv = TextView(ctx).apply {
                    text = "更多 AStudio 历史对话"
                    textSize = 13.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(ContextCompat.getColor(ctx, R.color.text_primary))
                }
                val countTv = TextView(ctx).apply {
                    textSize = 11.5f
                    setTextColor(ContextCompat.getColor(ctx, R.color.text_secondary))
                    setBackgroundResource(R.drawable.bg_pill)
                    setPadding((8 * dp).toInt(), (2 * dp).toInt(), (8 * dp).toInt(), (2 * dp).toInt())
                }
                val chevronTv = TextView(ctx).apply {
                    textSize = 13f
                    setTextColor(ContextCompat.getColor(ctx, R.color.text_muted))
                }
                row.addView(icon, LinearLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt()).apply { marginEnd = (8 * dp).toInt() })
                row.addView(titleTv, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                row.addView(countTv, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (8 * dp).toInt() })
                row.addView(chevronTv, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
                AStudioFolderVH(row, countTv, chevronTv)
            }
            else -> {
                val b = ItemConversationBinding.inflate(inf, parent, false)
                ItemVH(b)
            }
        }
    }

    override fun getItemCount(): Int = rows.size

    override fun onViewRecycled(holder: RecyclerView.ViewHolder) {
        super.onViewRecycled(holder)
        if (holder is ItemVH) {
            holder.stopAnimations()
        }
    }

    override fun onBindViewHolder(holder: RecyclerView.ViewHolder, position: Int) {
        when (val row = rows[position]) {
            is ListRow.Header -> (holder as HeaderVH).tv.text = row.title
            is ListRow.TabRow -> (holder as ItemVH).bindTab(
                row = row,
                initiallyOpen = (openedSwipeKey == row.stableKey),
                onSwipeStart = { closeOpenSwipe(animate = true, exceptKey = row.stableKey) },
                onDraggingStateChanged = onSwipeDraggingChanged,
                onOpenStateChanged = { isOpen ->
                    if (isOpen) {
                        openedSwipeKey = row.stableKey
                    } else if (openedSwipeKey == row.stableKey) {
                        openedSwipeKey = null
                    }
                },
                onSwipeAction = { onSwipeAction(row) },
                onDismissState = { onDismissState(row.tab) },
                onOpenTasks = {
                    closeOpenSwipe(animate = true)
                    onOpenTasks(row.tab)
                },
                onOpenTimers = {
                    closeOpenSwipe(animate = true)
                    onOpenTimers(row.tab)
                },
                onRoleClick = {
                    closeOpenSwipe(animate = true)
                    onRoleClick(row)
                },
                onAliasClick = {
                    closeOpenSwipe(animate = true)
                    onAliasClick(row)
                },
                onFedClick = {
                    closeOpenSwipe(animate = true)
                    onFedClick(row.tab)
                },
                onTeamClick = {
                    closeOpenSwipe(animate = true)
                    onTeamClick(row.tab)
                },
                onRoundtableClick = { chip ->
                    closeOpenSwipe(animate = true)
                    onRoundtableClick(row.tab, chip)
                },
                click = {
                    if (openedSwipeKey != null) {
                        closeOpenSwipe(animate = true)
                    } else {
                        onClick(row)
                    }
                },
                longClick = {
                    closeOpenSwipe(animate = true)
                    onLongClick(row)
                }
            )
            is ListRow.HistoryRow -> (holder as ItemVH).bindHistory(
                row = row,
                initiallyOpen = (openedSwipeKey == row.stableKey),
                onSwipeStart = { closeOpenSwipe(animate = true, exceptKey = row.stableKey) },
                onDraggingStateChanged = onSwipeDraggingChanged,
                onOpenStateChanged = { isOpen ->
                    if (isOpen) {
                        openedSwipeKey = row.stableKey
                    } else if (openedSwipeKey == row.stableKey) {
                        openedSwipeKey = null
                    }
                },
                onSwipeAction = { onSwipeAction(row) },
                onRoleClick = {
                    closeOpenSwipe(animate = true)
                    onRoleClick(row)
                },
                onAliasClick = {
                    closeOpenSwipe(animate = true)
                    onAliasClick(row)
                },
                click = {
                    if (openedSwipeKey != null) {
                        closeOpenSwipe(animate = true)
                    } else {
                        onClick(row)
                    }
                },
                longClick = {
                    closeOpenSwipe(animate = true)
                    onLongClick(row)
                }
            )
            is ListRow.LoadMoreHistory -> {
                val vh = holder as LoadMoreVH
                val ctx = vh.btn.context
                if (row.remaining > 0) {
                    vh.btn.text = "更多历史对话（还有 ${row.remaining} 条） ▾"
                    vh.btn.setTextColor(ContextCompat.getColor(ctx, R.color.accent_blue))
                } else {
                    vh.btn.text = "收起更多历史对话 ▴"
                    vh.btn.setTextColor(ContextCompat.getColor(ctx, R.color.text_secondary))
                }
                vh.btn.setOnClickListener {
                    closeOpenSwipe(animate = true)
                    onClick(row)
                }
                if (row.hiddenCount > 0) {
                    vh.btn.setOnLongClickListener {
                        closeOpenSwipe(animate = true)
                        onLongClick(row)
                        true
                    }
                } else {
                    vh.btn.setOnLongClickListener(null)
                    vh.btn.isLongClickable = false
                }
            }
            is ListRow.AStudioFolderHeader -> {
                val vh = holder as AStudioFolderVH
                vh.countTv.text = row.count.toString()
                vh.chevronTv.text = if (row.expanded) "▾" else "▸"
                vh.itemView.setOnClickListener {
                    closeOpenSwipe(animate = true)
                    onClick(row)
                }
            }
        }
    }

    fun captureTopSkeletonBlueprint(rv: RecyclerView): SkeletonBlueprint? {
        if (rows.isEmpty() || rv.height <= 0 || rv.computeVerticalScrollOffset() > 0) return null
        val dp = rv.resources.displayMetrics.density
        if (!dp.isFinite() || dp <= 0f) return null
        val maxY = rv.height + (40f * dp)
        val out = ArrayList<SkeletonRowSpec>(rows.size.coerceAtMost(ColdStartSkeletonStore.MAX_ROWS))
        var accY = rv.paddingTop.toFloat()
        val limit = rows.size.coerceAtMost(ColdStartSkeletonStore.MAX_ROWS)
        for (i in 0 until limit) {
            if (accY > maxY) break
            val vh = rv.findViewHolderForAdapterPosition(i) ?: break
            val itemH = vh.itemView.height
            if (itemH <= 0) break
            val lp = vh.itemView.layoutParams as? ViewGroup.MarginLayoutParams
            val topM = lp?.topMargin ?: 0
            val botM = lp?.bottomMargin ?: 0
            when (val row = rows[i]) {
                is ListRow.Header -> {
                    val hvh = vh as? HeaderVH ?: break
                    val rawTextW = hvh.tv.paint.measureText(hvh.tv.text?.toString().orEmpty()) / dp
                    val safeHeaderW = (if (rawTextW.isFinite()) rawTextW else 68f).coerceIn(44f, 180f).roundToInt().toFloat()
                    out.add(
                        SkeletonRowSpec(
                            type = SkeletonRowSpec.TYPE_HEADER,
                            heightDp = (itemH / dp).coerceIn(22f, 56f).roundToInt().toFloat(),
                            headerWidthDp = safeHeaderW
                        )
                    )
                }
                is ListRow.TabRow -> {
                    val ivh = vh as? ItemVH ?: break
                    out.add(ivh.captureSkeletonRowSpec(dp, isHistory = false))
                }
                is ListRow.HistoryRow -> {
                    val ivh = vh as? ItemVH ?: break
                    out.add(ivh.captureSkeletonRowSpec(dp, isHistory = true))
                }
                is ListRow.LoadMoreHistory -> {
                    out.add(
                        SkeletonRowSpec(
                            type = SkeletonRowSpec.TYPE_LOAD_MORE,
                            heightDp = (itemH / dp).coerceIn(36f, 80f).roundToInt().toFloat()
                        )
                    )
                }
                is ListRow.AStudioFolderHeader -> {
                    out.add(
                        SkeletonRowSpec(
                            type = SkeletonRowSpec.TYPE_LOAD_MORE,
                            heightDp = (itemH / dp).coerceIn(36f, 64f).roundToInt().toFloat()
                        )
                    )
                }
            }
            accY += itemH + topM + botM
        }
        if (out.none { it.type == SkeletonRowSpec.TYPE_CARD }) return null
        return SkeletonBlueprint(out)
    }

    class HeaderVH(val tv: TextView) : RecyclerView.ViewHolder(tv)
    class LoadMoreVH(view: View, val btn: TextView) : RecyclerView.ViewHolder(view)
    class AStudioFolderVH(view: View, val countTv: TextView, val chevronTv: TextView) : RecyclerView.ViewHolder(view)

    class ItemVH(private val b: ItemConversationBinding) : RecyclerView.ViewHolder(b.root) {
        var boundRowKey: String = ""
            private set
        private var boundActiveTasks: List<io.qzz.ifly.agychat.data.AgyTaskSummary> = emptyList()
        private var boundActiveTimers: List<io.qzz.ifly.agychat.data.AgyTimerSummary> = emptyList()
        private var boundFedExposure: io.qzz.ifly.agychat.data.FedExposureSummary? = null

        private val tvRoundtableBadge: TextView = TextView(b.root.context).apply {
            textSize = 10.5f
            setTypeface(null, Typeface.BOLD)
            maxLines = 1
            ellipsize = android.text.TextUtils.TruncateAt.END
            gravity = Gravity.CENTER
            includeFontPadding = false
            isClickable = true
            isFocusable = true
            visibility = View.GONE
        }

        init {
            val insertIdx = (b.flowCardChips.indexOfChild(b.tvRoleBadge) + 1).coerceAtLeast(0)
            b.flowCardChips.addView(
                tvRoundtableBadge,
                insertIdx,
                ViewGroup.LayoutParams(
                    ViewGroup.LayoutParams.WRAP_CONTENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                )
            )
        }

        fun captureSkeletonRowSpec(dp: Float, isHistory: Boolean): SkeletonRowSpec {
            val cardPx = b.cardContent.height.takeIf { it > 0 } ?: itemView.height
            val rawHeightDp = cardPx / dp
            val heightDp = (if (rawHeightDp.isFinite()) rawHeightDp else 96f).coerceIn(56f, 220f).roundToInt().toFloat()
            val hasStateBar = !isHistory && b.llStateReasonBar.visibility == View.VISIBLE
            val previewLines = b.tvPreview.lineCount.coerceIn(1, 2)
            val hasChipRow = b.flowCardChips.visibility == View.VISIBLE
            val hasTeam = false
            val titleAvail = b.tvTitle.width
            val rawTitleFrac = if (titleAvail > 0) {
                b.tvTitle.paint.measureText(b.tvTitle.text?.toString().orEmpty()) / titleAvail.toFloat()
            } else 0.50f
            val safeTitle = if (rawTitleFrac.isFinite()) rawTitleFrac.coerceIn(0.25f, 0.85f) else 0.50f
            val titleFrac = ((safeTitle * 20f).roundToInt() / 20f).coerceIn(0.25f, 0.85f)
            val metaAvail = b.tvMeta.width
            val rawMetaFrac = if (metaAvail > 0) {
                b.tvMeta.paint.measureText(b.tvMeta.text?.toString().orEmpty()) / metaAvail.toFloat()
            } else 0.40f
            val safeMeta = if (rawMetaFrac.isFinite()) rawMetaFrac.coerceIn(0.25f, 0.80f) else 0.40f
            val metaFrac = ((safeMeta * 20f).roundToInt() / 20f).coerceIn(0.25f, 0.80f)
            return SkeletonRowSpec(
                type = SkeletonRowSpec.TYPE_CARD,
                heightDp = heightDp,
                isHistory = isHistory,
                hasStateBar = hasStateBar,
                previewLines = previewLines,
                hasChipRow = hasChipRow,
                hasTeam = hasTeam,
                titleFrac = titleFrac,
                metaFrac = metaFrac
            )
        }

        fun refreshDynamicBadges(nowMs: Long = System.currentTimeMillis()) {
            if (boundActiveTasks.isNotEmpty()) {
                val targetTaskView = when {
                    b.tvStateTaskBadge.visibility == View.VISIBLE -> b.tvStateTaskBadge
                    b.tvTaskBadge.visibility == View.VISIBLE -> b.tvTaskBadge
                    else -> null
                }
                if (targetTaskView != null) {
                    val primary = boundActiveTasks[0]
                    val (icon, label) = UiFormatHelper.taskKindIconAndLabel(primary.kind, primary.label)
                    val elapsed = UiFormatHelper.formatTaskElapsed(primary.startedAt, nowMs)
                    val cntSuffix = if (boundActiveTasks.size > 1) " ×${boundActiveTasks.size}" else ""
                    val next = buildString {
                        if (icon.isNotEmpty()) append("$icon ")
                        append(label)
                        if (elapsed.isNotBlank()) append(" $elapsed")
                        append(cntSuffix)
                    }
                    if (targetTaskView.text.toString() != next) targetTaskView.text = next
                }
            }
            if (boundActiveTimers.isNotEmpty()) {
                val targetTimerView = when {
                    b.tvStateTimerBadge.visibility == View.VISIBLE -> b.tvStateTimerBadge
                    b.tvTimerBadge.visibility == View.VISIBLE -> b.tvTimerBadge
                    else -> null
                }
                if (targetTimerView != null) {
                    val primary = boundActiveTimers[0]
                    val cd = UiFormatHelper.formatTimerCountdown(primary, nowMs)
                    val cntSuffix = if (boundActiveTimers.size > 1) " ×${boundActiveTimers.size}" else ""
                    val next = "$cd$cntSuffix"
                    if (targetTimerView.text.toString() != next) targetTimerView.text = next
                }
            }
            val fedExp = boundFedExposure
            if (fedExp != null && fedExp.active && b.tvFedBadge.visibility == View.VISIBLE) {
                FedUiHelper.applyFedExposureBadge(b.tvFedBadge, fedExp, verbose = false, nowMs = nowMs)
            }
        }

        fun closeSwipe(animate: Boolean) {
            b.swipeRow.close(animate)
        }

        fun syncRevealed(open: Boolean) {
            b.swipeRow.setRevealedImmediate(open)
        }

        fun stopAnimations() {
            b.tvBadge.stopAnimation()
            b.cardContent.animate().cancel()
            b.cardContent.alpha = 1f
            b.cardContent.scaleX = 1f
            b.cardContent.scaleY = 1f
            b.llStateReasonBar.animate().cancel()
            b.llStateReasonBar.alpha = 1f
            boundActiveTasks = emptyList()
            boundActiveTimers = emptyList()
            resetAllChipViews()
        }

        private fun resetAllChipViews() {
            b.flowCardChips.visibility = View.GONE
            b.tvRoleBadge.visibility = View.GONE
            b.tvRoleBadge.text = ""
            b.tvRoleBadge.contentDescription = null
            b.tvRoleBadge.setOnClickListener(null)

            tvRoundtableBadge.visibility = View.GONE
            tvRoundtableBadge.text = ""
            tvRoundtableBadge.contentDescription = null
            tvRoundtableBadge.setOnClickListener(null)

            b.llAliasChip.visibility = View.GONE
            b.llAliasChip.contentDescription = null
            b.llAliasChip.setOnClickListener(null)
            b.tvAliasText.text = ""
            b.viewAliasDivider.visibility = View.GONE
            b.tvAliasShortCode.visibility = View.GONE
            b.tvAliasShortCode.text = ""

            b.tvFedBadge.visibility = View.GONE
            b.tvFedBadge.text = ""
            b.tvFedBadge.contentDescription = null
            b.tvFedBadge.setOnClickListener(null)

            b.tvTimerBadge.visibility = View.GONE
            b.tvTimerBadge.text = ""
            b.tvTimerBadge.contentDescription = null
            b.tvTimerBadge.setOnClickListener(null)

            b.tvTaskBadge.visibility = View.GONE
            b.tvTaskBadge.text = ""
            b.tvTaskBadge.contentDescription = null
            b.tvTaskBadge.setOnClickListener(null)

            b.tvTeamBadge.visibility = View.GONE
            b.tvTeamBadge.text = ""
            b.tvTeamBadge.contentDescription = null

            b.tvStateTimerBadge.visibility = View.GONE
            b.tvStateTimerBadge.text = ""
            b.tvStateTimerBadge.contentDescription = null
            b.tvStateTimerBadge.setOnClickListener(null)

            b.tvStateTaskBadge.visibility = View.GONE
            b.tvStateTaskBadge.text = ""
            b.tvStateTaskBadge.contentDescription = null
            b.tvStateTaskBadge.setOnClickListener(null)
        }

        fun flashAttentionHighlight(targetState: String) {
            if (!areSystemAnimatorsEnabled(b.root.context)) return
            b.cardContent.animate().cancel()
            b.cardContent.alpha = 0.52f
            b.cardContent.scaleX = 0.985f
            b.cardContent.scaleY = 0.985f
            b.cardContent.animate()
                .alpha(1f)
                .scaleX(1f)
                .scaleY(1f)
                .setDuration(420L)
                .start()
            if (b.llStateReasonBar.visibility == View.VISIBLE &&
                (targetState == SessionStateHelper.STATE_NEEDS_REVIEW || targetState == SessionStateHelper.STATE_ERROR)
            ) {
                b.llStateReasonBar.animate().cancel()
                b.llStateReasonBar.alpha = 0.35f
                b.llStateReasonBar.animate().alpha(1f).setDuration(480L).start()
            }
        }

        private fun bindTitleHeader(
            showProvider: Boolean,
            provider: String,
            rawTitle: String,
            conversationId: String = "",
            wtPid: Long = 0L,
            pinned: Boolean = false
        ) {
            b.tvPinIcon.visibility = if (pinned) View.VISIBLE else View.GONE
            if (showProvider) {
                val key = UiFormatHelper.normalizeProviderKey(provider, conversationId, wtPid)
                val iconRes = UiFormatHelper.providerIconRes(key, conversationId, wtPid)
                if (iconRes != 0) {
                    b.ivProviderIcon.setImageResource(iconRes)
                    b.ivProviderIcon.visibility = View.VISIBLE
                } else {
                    b.ivProviderIcon.visibility = View.GONE
                }
                if (key == "agy-desktop") {
                    b.tvProviderSubTag.setTextColor(
                        Color.parseColor(if (ThemeHelper.isNightMode(b.root.context)) "#38BDF8" else "#0369A1")
                    )
                    b.tvProviderSubTag.visibility = View.VISIBLE
                } else {
                    b.tvProviderSubTag.visibility = View.GONE
                }
            } else {
                b.ivProviderIcon.visibility = View.GONE
                b.tvProviderSubTag.visibility = View.GONE
            }
            b.tvTitle.text = UiFormatHelper.cleanDisplayTitle(rawTitle)
        }

        private fun buildHighlightedSnippet(hit: AgySearchHit, query: String): CharSequence {
            val ctx = b.root.context
            val accent = ContextCompat.getColor(ctx, R.color.accent_blue)
            val roleTag = when (hit.matchField) {
                "tool" -> "工具"
                "thinking" -> "思考"
                else -> "正文"
            }
            val badge = "[命中 ${hit.matchCount.coerceAtLeast(1)} 处 · $roleTag] "
            val sb = SpannableStringBuilder(badge)
            sb.setSpan(ForegroundColorSpan(accent), 0, badge.length, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
            sb.setSpan(android.text.style.StyleSpan(Typeface.BOLD), 0, badge.length, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
            val snippetStart = sb.length
            val body = hit.snippet.replace('\n', ' ')
            sb.append(body)
            val tokens = query.trim().split(Regex("\\s+")).filter { it.isNotEmpty() }.take(5)
            val lowerBody = body.lowercase(Locale.ROOT)
            for (tok in tokens) {
                val lowTok = tok.lowercase(Locale.ROOT)
                var pos = lowerBody.indexOf(lowTok)
                while (pos >= 0 && pos + lowTok.length <= body.length) {
                    val s = snippetStart + pos
                    val e = s + lowTok.length
                    sb.setSpan(ForegroundColorSpan(accent), s, e, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
                    sb.setSpan(android.text.style.StyleSpan(Typeface.BOLD), s, e, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
                    pos = lowerBody.indexOf(lowTok, pos + lowTok.length)
                }
            }
            return sb
        }

        fun bindTab(
            row: ListRow.TabRow,
            initiallyOpen: Boolean,
            onSwipeStart: () -> Unit,
            onDraggingStateChanged: (Boolean) -> Unit,
            onOpenStateChanged: (Boolean) -> Unit,
            onSwipeAction: () -> Unit,
            onDismissState: () -> Unit,
            onOpenTasks: () -> Unit,
            onOpenTimers: () -> Unit,
            onRoleClick: () -> Unit,
            onAliasClick: () -> Unit,
            onFedClick: () -> Unit,
            onTeamClick: () -> Unit,
            onRoundtableClick: (RoundtableV2Logic.HomeMemberRoundtableChip) -> Unit,
            click: () -> Unit,
            longClick: () -> Unit
        ) {
            val tab = row.tab
            boundRowKey = row.stableKey
            b.swipeRow.swipeEnabled = true
            b.swipeRow.onSwipeStart = onSwipeStart
            b.swipeRow.onDraggingStateChanged = onDraggingStateChanged
            b.swipeRow.onOpenStateChanged = onOpenStateChanged
            b.swipeRow.setRevealedImmediate(initiallyOpen)
            b.cardContent.alpha = 1f

            if (tab.pinned) {
                b.btnSwipeAction.setBackgroundResource(R.drawable.bg_swipe_restore)
                b.ivSwipeActionIcon.visibility = View.GONE
                b.tvSwipeActionIcon.visibility = View.VISIBLE
                b.tvSwipeActionIcon.text = "✕"
                b.tvSwipeActionLabel.text = "取消置顶"
            } else {
                b.btnSwipeAction.setBackgroundResource(R.drawable.bg_swipe_pin)
                b.tvSwipeActionIcon.visibility = View.GONE
                b.ivSwipeActionIcon.visibility = View.VISIBLE
                b.tvSwipeActionLabel.text = "置顶"
            }
            b.btnSwipeAction.setOnClickListener { onSwipeAction() }

            val baseTitle = tab.title.ifBlank { "终端会话 (PID ${tab.wtPid})" }
            bindTitleHeader(
                showProvider = tab.hasAgy,
                provider = tab.provider,
                rawTitle = baseTitle,
                conversationId = tab.conversationId,
                wtPid = tab.wtPid,
                pinned = tab.pinned
            )
            if (row.searchHit != null && row.searchHit.snippet.isNotBlank()) {
                b.tvPreview.text = buildHighlightedSnippet(row.searchHit, row.searchHighlightQuery)
            } else if (row.draftPreview.isNotEmpty()) {
                val sb = SpannableStringBuilder("[草稿] ")
                sb.setSpan(ForegroundColorSpan(ContextCompat.getColor(b.root.context, R.color.status_red_text)), 0, 4, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
                sb.append(row.draftPreview.replace('\n', ' '))
                b.tvPreview.text = sb
            } else if (!tab.hasAgy) {
                b.tvPreview.text = "点击直接进入应用内实时终端..."
            } else {
                b.tvPreview.text = tab.preview.ifBlank { "点击进入实时对话..." }
            }
            val rel = if (tab.lastActiveAt > 0L) formatRelativeTimeMs(tab.lastActiveAt) else formatRelativeTime(tab.updatedAt)
            val shortCode = UiFormatHelper.shortSessionCode(tab.conversationId)
            val activeTasks = tab.activeTasks
            val activeTimers = tab.activeTimers
            boundActiveTasks = activeTasks
            boundActiveTimers = activeTimers
            val alias = tab.alias.trim().trimStart('@', '#')
            val role = tab.role
            val team = tab.team
            val ctx = b.root.context
            val isFiveState = SessionStateHelper.isFiveStateTab(tab.hasAgy, tab.runState)
            b.tvBadge.setSessionState(
                runState = tab.runState,
                hasAgy = tab.hasAgy,
                isHistory = false
            )

            val reason = tab.stateReason.trim()
            val canDismiss = SessionStateHelper.canDismiss(tab.runState, reason)
            val showReasonBar = isFiveState &&
                (tab.runState == SessionStateHelper.STATE_NEEDS_REVIEW ||
                    tab.runState == SessionStateHelper.STATE_ERROR ||
                    tab.runState == SessionStateHelper.STATE_WAITING) &&
                (reason.isNotEmpty() || canDismiss)
            // Place at most one inline badge right after the state reason (e.g. "等待中 · 定时等待 [02:06]")
            // when the state bar has no dismiss button, avoiding duplicate display in FlowChipLayout.
            val inlineTimerInStateBar = showReasonBar && !canDismiss && activeTimers.isNotEmpty()
            val inlineTaskInStateBar = showReasonBar && !canDismiss && activeTasks.isNotEmpty() && !inlineTimerInStateBar
            val showRoleChip = tab.hasAgy && role != null
            val rtChip = RoundtableV2Logic.buildHomeMemberRoundtableChip(tab)
            val showRtChip = rtChip != null
            val showAliasChip = alias.isNotEmpty()
            val showFedChip = tab.fedExposure != null
            val showTimerChip = activeTimers.isNotEmpty() && !inlineTimerInStateBar
            val showTaskChip = activeTasks.isNotEmpty() && !inlineTaskInStateBar
            val showTeamChip = team != null && team.memberCount >= 2

            // Unified FlowChipLayout (strict order: 1. Role -> 1b. 会议中 -> 2. @Alias|#Code -> 3. Timer / Task / Team)
            if (showRoleChip) {
                b.tvRoleBadge.visibility = View.VISIBLE
                UiFormatHelper.applyRoleBadge(b.tvRoleBadge, role!!)
                b.tvRoleBadge.contentDescription = "会话角色 ${b.tvRoleBadge.text}，点击编辑角色"
                b.tvRoleBadge.setOnClickListener { onRoleClick() }
            } else {
                b.tvRoleBadge.visibility = View.GONE
                b.tvRoleBadge.text = ""
                b.tvRoleBadge.contentDescription = null
                b.tvRoleBadge.setOnClickListener(null)
            }

            if (showRtChip) {
                val chip = rtChip!!
                val dp = ctx.resources.displayMetrics.density
                val night = ThemeHelper.isNightMode(ctx)
                val fg = Color.parseColor(if (night) "#A5B4FC" else "#4338CA")
                val fill = Color.parseColor(if (night) "#1E1B4B" else "#EEF2FF")
                val stroke = Color.parseColor(if (night) "#4338CA" else "#C7D2FE")
                val rippleCol = ContextCompat.getColor(ctx, R.color.fed_ripple_blue)
                val insetV = (10 * dp).toInt()
                val content = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = 999f * dp
                    setColor(fill)
                    setStroke((1 * dp).toInt().coerceAtLeast(1), stroke)
                }
                val mask = GradientDrawable().apply {
                    shape = GradientDrawable.RECTANGLE
                    cornerRadius = 999f * dp
                    setColor(Color.WHITE)
                }
                val ripple = android.graphics.drawable.RippleDrawable(
                    android.content.res.ColorStateList.valueOf(rippleCol),
                    content,
                    mask
                )
                tvRoundtableBadge.visibility = View.VISIBLE
                tvRoundtableBadge.text = "• ${chip.label}"
                tvRoundtableBadge.setTextColor(fg)
                tvRoundtableBadge.minWidth = (44 * dp).toInt()
                tvRoundtableBadge.minHeight = (44 * dp).toInt()
                tvRoundtableBadge.background = android.graphics.drawable.InsetDrawable(ripple, 0, insetV, 0, insetV)
                tvRoundtableBadge.setPadding(
                    (8 * dp).toInt(),
                    (12 * dp).toInt(),
                    (8 * dp).toInt(),
                    (12 * dp).toInt()
                )
                val descParts = buildList {
                    add(chip.label)
                    if (chip.topic.isNotBlank()) add(chip.topic)
                    if (chip.roundBadge.isNotBlank()) add(chip.roundBadge)
                    add("点击进入圆桌会议室")
                }
                tvRoundtableBadge.contentDescription = descParts.joinToString("，")
                tvRoundtableBadge.setOnClickListener { onRoundtableClick(chip) }
            } else {
                tvRoundtableBadge.visibility = View.GONE
                tvRoundtableBadge.text = ""
                tvRoundtableBadge.contentDescription = null
                tvRoundtableBadge.setOnClickListener(null)
            }

            if (showAliasChip) {
                b.llAliasChip.visibility = View.VISIBLE
                UiFormatHelper.applyAliasCompoundChip(
                    container = b.llAliasChip,
                    tvAlias = b.tvAliasText,
                    divider = b.viewAliasDivider,
                    tvShortCode = b.tvAliasShortCode,
                    alias = alias,
                    shortCode = shortCode
                )
                b.llAliasChip.setOnClickListener { onAliasClick() }
            } else {
                b.llAliasChip.visibility = View.GONE
                b.llAliasChip.contentDescription = null
                b.llAliasChip.setOnClickListener(null)
                b.tvAliasText.text = ""
                b.viewAliasDivider.visibility = View.GONE
                b.tvAliasShortCode.visibility = View.GONE
                b.tvAliasShortCode.text = ""
            }

            if (showFedChip) {
                FedUiHelper.applyFedExposureBadge(b.tvFedBadge, tab.fedExposure, verbose = false)
                b.tvFedBadge.setOnClickListener { onFedClick() }
            } else {
                b.tvFedBadge.visibility = View.GONE
                b.tvFedBadge.text = ""
                b.tvFedBadge.contentDescription = null
                b.tvFedBadge.setOnClickListener(null)
            }

            if (showTimerChip) {
                b.tvTimerBadge.visibility = View.VISIBLE
                UiFormatHelper.applyTimerBadge(b.tvTimerBadge, activeTimers, verbose = false)
                b.tvTimerBadge.contentDescription = "定时任务 ${b.tvTimerBadge.text}，点击查看"
                b.tvTimerBadge.setOnClickListener { onOpenTimers() }
            } else {
                b.tvTimerBadge.visibility = View.GONE
                b.tvTimerBadge.text = ""
                b.tvTimerBadge.contentDescription = null
                b.tvTimerBadge.setOnClickListener(null)
            }

            if (showTaskChip) {
                b.tvTaskBadge.visibility = View.VISIBLE
                UiFormatHelper.applyTaskBadge(b.tvTaskBadge, activeTasks, verbose = false)
                b.tvTaskBadge.contentDescription = "后台任务 ${b.tvTaskBadge.text}，点击查看"
                b.tvTaskBadge.setOnClickListener { onOpenTasks() }
            } else {
                b.tvTaskBadge.visibility = View.GONE
                b.tvTaskBadge.text = ""
                b.tvTaskBadge.contentDescription = null
                b.tvTaskBadge.setOnClickListener(null)
            }

            if (showTeamChip) {
                b.tvTeamBadge.visibility = View.VISIBLE
                UiFormatHelper.applyTeamBadge(
                    tv = b.tvTeamBadge,
                    team = team!!,
                    verbose = false,
                    labelOverride = row.teamBadgeLabel.ifBlank { null }
                )
                b.tvTeamBadge.contentDescription = "协同团队 ${b.tvTeamBadge.text}，点击查看成员"
                b.tvTeamBadge.isClickable = true
                b.tvTeamBadge.isFocusable = true
                b.tvTeamBadge.setOnClickListener { onTeamClick() }
            } else {
                b.tvTeamBadge.visibility = View.GONE
                b.tvTeamBadge.text = ""
                b.tvTeamBadge.contentDescription = null
                b.tvTeamBadge.setOnClickListener(null)
            }

            boundFedExposure = if (showFedChip) tab.fedExposure else null

            b.flowCardChips.visibility = if (
                showRoleChip || showRtChip || showAliasChip || showFedChip || showTimerChip || showTaskChip || showTeamChip
            ) View.VISIBLE else View.GONE

            // Pure bottom meta: [#shortCode (only when no alias) · ] relativeTime · middleTruncated(cwd)
            val showShortCodeInMeta = shortCode.isNotEmpty() && !showAliasChip
            val displayCwd = if (tab.cwd.isNotBlank()) UiFormatHelper.middleTruncatePath(tab.cwd, 30) else "PID ${tab.wtPid}"
            b.tvMeta.text = buildString {
                if (showShortCodeInMeta) append("$shortCode · ")
                if (rel.isNotBlank()) append("$rel · ")
                append(displayCwd)
            }

            if (showReasonBar) {
                b.llStateReasonBar.visibility = View.VISIBLE
                val (barBgRes, reasonColorRes) = when (tab.runState) {
                    SessionStateHelper.STATE_NEEDS_REVIEW -> R.drawable.bg_state_bar_review to R.color.status_amber_text
                    SessionStateHelper.STATE_ERROR -> R.drawable.bg_state_bar_error to R.color.status_red_text
                    else -> R.drawable.bg_state_bar_waiting to R.color.status_indigo
                }
                b.llStateReasonBar.setBackgroundResource(barBgRes)
                b.tvStateReason.text = SessionStateHelper.labelWithReason(tab.runState, reason)
                b.tvStateReason.setTextColor(ContextCompat.getColor(ctx, reasonColorRes))
                if (inlineTimerInStateBar) {
                    b.tvStateTimerBadge.visibility = View.VISIBLE
                    UiFormatHelper.applyTimerBadge(b.tvStateTimerBadge, activeTimers, verbose = false)
                    b.tvStateTimerBadge.contentDescription = "定时任务 ${b.tvStateTimerBadge.text}，点击查看"
                    b.tvStateTimerBadge.setOnClickListener { onOpenTimers() }
                } else {
                    b.tvStateTimerBadge.visibility = View.GONE
                    b.tvStateTimerBadge.text = ""
                    b.tvStateTimerBadge.contentDescription = null
                    b.tvStateTimerBadge.setOnClickListener(null)
                }
                if (inlineTaskInStateBar) {
                    b.tvStateTaskBadge.visibility = View.VISIBLE
                    UiFormatHelper.applyTaskBadge(b.tvStateTaskBadge, activeTasks, verbose = false)
                    b.tvStateTaskBadge.contentDescription = "后台任务 ${b.tvStateTaskBadge.text}，点击查看"
                    b.tvStateTaskBadge.setOnClickListener { onOpenTasks() }
                } else {
                    b.tvStateTaskBadge.visibility = View.GONE
                    b.tvStateTaskBadge.text = ""
                    b.tvStateTaskBadge.contentDescription = null
                    b.tvStateTaskBadge.setOnClickListener(null)
                }
                if (canDismiss) {
                    b.btnCardDismissState.visibility = View.VISIBLE
                    b.btnCardDismissState.isEnabled = !row.isDismissingState
                    b.btnCardDismissState.alpha = if (row.isDismissingState) 0.55f else 1f
                    b.btnCardDismissState.text = if (row.isDismissingState) "处理中" else "标为空闲"
                    b.btnCardDismissState.setOnClickListener {
                        if (!row.isDismissingState) onDismissState()
                    }
                } else {
                    b.btnCardDismissState.visibility = View.GONE
                    b.btnCardDismissState.setOnClickListener(null)
                }
            } else {
                b.llStateReasonBar.visibility = View.GONE
                b.tvStateTimerBadge.visibility = View.GONE
                b.tvStateTimerBadge.text = ""
                b.tvStateTimerBadge.contentDescription = null
                b.tvStateTimerBadge.setOnClickListener(null)
                b.tvStateTaskBadge.visibility = View.GONE
                b.tvStateTaskBadge.text = ""
                b.tvStateTaskBadge.contentDescription = null
                b.tvStateTaskBadge.setOnClickListener(null)
                b.btnCardDismissState.visibility = View.GONE
                b.btnCardDismissState.setOnClickListener(null)
            }
            b.cardContent.setOnClickListener { click() }
            b.cardContent.setOnLongClickListener {
                longClick()
                true
            }
        }

        fun bindHistory(
            row: ListRow.HistoryRow,
            initiallyOpen: Boolean,
            onSwipeStart: () -> Unit,
            onDraggingStateChanged: (Boolean) -> Unit,
            onOpenStateChanged: (Boolean) -> Unit,
            onSwipeAction: () -> Unit,
            onRoleClick: () -> Unit,
            onAliasClick: () -> Unit,
            click: () -> Unit,
            longClick: () -> Unit
        ) {
            val conv = row.conv
            boundRowKey = row.stableKey
            b.swipeRow.swipeEnabled = row.allowSwipe
            b.swipeRow.onSwipeStart = onSwipeStart
            b.swipeRow.onDraggingStateChanged = onDraggingStateChanged
            b.swipeRow.onOpenStateChanged = onOpenStateChanged
            b.swipeRow.setRevealedImmediate(row.allowSwipe && initiallyOpen)

            b.btnSwipeAction.setBackgroundResource(R.drawable.bg_swipe_done)
            b.ivSwipeActionIcon.visibility = View.GONE
            b.tvSwipeActionIcon.visibility = View.VISIBLE
            b.tvSwipeActionIcon.text = "✓"
            b.tvSwipeActionLabel.text = "完成"
            b.cardContent.alpha = 1f
            b.btnSwipeAction.setOnClickListener { onSwipeAction() }

            val baseTitle = conv.title.ifBlank { conv.conversationId.substringAfter(':').take(8) }
            bindTitleHeader(
                showProvider = true,
                provider = conv.provider,
                rawTitle = baseTitle,
                conversationId = conv.conversationId,
                wtPid = conv.boundPid,
                pinned = conv.pinned
            )
            boundActiveTasks = emptyList()
            boundActiveTimers = emptyList()
            resetAllChipViews()

            val shortCode = UiFormatHelper.shortSessionCode(conv.conversationId)
            val alias = conv.alias.trim().trimStart('@', '#')
            val role = conv.role
            val showRoleChip = role != null
            val showAliasChip = alias.isNotEmpty()

            if (showRoleChip) {
                b.tvRoleBadge.visibility = View.VISIBLE
                UiFormatHelper.applyRoleBadge(b.tvRoleBadge, role!!)
                b.tvRoleBadge.contentDescription = "会话角色 ${b.tvRoleBadge.text}，点击编辑角色"
                b.tvRoleBadge.setOnClickListener { onRoleClick() }
            }
            if (showAliasChip) {
                b.llAliasChip.visibility = View.VISIBLE
                UiFormatHelper.applyAliasCompoundChip(
                    container = b.llAliasChip,
                    tvAlias = b.tvAliasText,
                    divider = b.viewAliasDivider,
                    tvShortCode = b.tvAliasShortCode,
                    alias = alias,
                    shortCode = shortCode
                )
                b.llAliasChip.setOnClickListener { onAliasClick() }
            }
            b.flowCardChips.visibility = if (showRoleChip || showAliasChip) View.VISIBLE else View.GONE

            if (row.searchHit != null && row.searchHit.snippet.isNotBlank()) {
                b.tvPreview.text = buildHighlightedSnippet(row.searchHit, row.searchHighlightQuery)
            } else if (row.draftPreview.isNotEmpty()) {
                val sb = SpannableStringBuilder("[草稿] ")
                sb.setSpan(ForegroundColorSpan(ContextCompat.getColor(b.root.context, R.color.status_red_text)), 0, 4, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
                sb.append(row.draftPreview.replace('\n', ' '))
                b.tvPreview.text = sb
            } else {
                b.tvPreview.text = conv.preview.ifBlank { "${conv.messageCount} 条记录" }
            }
            val rel = if (conv.lastActiveAt > 0L) formatRelativeTimeMs(conv.lastActiveAt) else formatRelativeTime(conv.updatedAt)
            val timeText = rel.ifBlank { conv.updatedAt.take(16).replace('T', ' ') }
            val showShortCodeInMeta = shortCode.isNotEmpty() && !showAliasChip
            boundFedExposure = null
            b.tvMeta.text = buildString {
                if (showShortCodeInMeta) append("$shortCode · ")
                if (conv.cwd.isNotBlank()) {
                    if (timeText.isNotBlank()) append("$timeText · ")
                    append(UiFormatHelper.middleTruncatePath(conv.cwd, 30))
                } else {
                    append("${conv.messageCount} 条记录")
                    if (timeText.isNotBlank()) append(" · $timeText")
                }
            }
            b.llStateReasonBar.visibility = View.GONE
            b.btnCardDismissState.visibility = View.GONE
            b.btnCardDismissState.setOnClickListener(null)
            b.tvBadge.setSessionState(
                runState = SessionStateHelper.STATE_IDLE,
                label = "历史",
                hasAgy = false,
                isHistory = true
            )
            b.cardContent.setOnClickListener { click() }
            b.cardContent.setOnLongClickListener {
                longClick()
                true
            }
        }
    }
}

fun formatRelativeTimeMs(ts: Long): String {
    if (ts <= 0L) return ""
    val diffSec = ((System.currentTimeMillis() - ts) / 1000L).coerceAtLeast(0L)
    return when {
        diffSec < 60 -> "刚刚"
        diffSec < 3600 -> "${diffSec / 60} 分钟前"
        diffSec < 86400 -> "${diffSec / 3600} 小时前"
        diffSec < 172800 -> {
            val hm = java.text.SimpleDateFormat("HH:mm", Locale.US).format(java.util.Date(ts))
            "昨天 $hm"
        }
        else -> java.text.SimpleDateFormat("MM-dd HH:mm", Locale.US).format(java.util.Date(ts))
    }
}

fun formatRelativeTime(isoUtc: String): String {
    if (isoUtc.isBlank()) return ""
    val ts = UiFormatHelper.parseIsoUtcMillis(isoUtc) ?: return ""
    return formatRelativeTimeMs(ts)
}

/**
 * Keeps conversation order strictly static when "动态更新会话顺序" is turned off (default):
 * - Active tabs use immutable server `started_at` ascending (matching desktop terminal tab order),
 *   with a persisted per-host PID fallback for older servers that do not send `started_at`.
 * - Pull-to-refresh, cache->live transitions, app restarts, and transient poll hiccups NEVER
 *   shuffle existing tabs when dynamic sorting is disabled.
 */
internal class ConversationOrderStabilizer {
    private var anchoredHostId: String = ""
    private var hasAnchoredHistory: Boolean = false
    private var legacyOrderLoaded: Boolean = false
    private val legacyTabOrder = LinkedHashSet<Long>()
    private val legacyTabRanks = HashMap<Long, Int>()
    private val historyRanks = HashMap<String, Int>()
    private var nextNewHistoryRank: Int = -1

    fun reset() {
        hasAnchoredHistory = false
        legacyOrderLoaded = false
        legacyTabOrder.clear()
        legacyTabRanks.clear()
        historyRanks.clear()
        nextNewHistoryRank = -1
    }

    private fun activityTabComparator(activityMs: (Long, String) -> Long): Comparator<AgyTabSummary> =
        compareByDescending<AgyTabSummary> { activityMs(it.lastActiveAt, it.updatedAt) }
            .thenByDescending { it.pinnedAt }
            .thenBy { it.wtPid }

    private fun activityHistoryComparator(activityMs: (Long, String) -> Long): Comparator<AgyConversationSummary> =
        compareByDescending<AgyConversationSummary> { activityMs(it.lastActiveAt, it.updatedAt) }
            .thenByDescending { it.pinnedAt }
            .thenBy { it.conversationId }

    private fun liveTabComparator(activityMs: (Long, String) -> Long): Comparator<AgyTabSummary> =
        compareByDescending<AgyTabSummary> { it.pinned }
            .then(activityTabComparator(activityMs))

    private fun liveHistoryComparator(activityMs: (Long, String) -> Long): Comparator<AgyConversationSummary> =
        compareByDescending<AgyConversationSummary> { it.pinned }
            .then(activityHistoryComparator(activityMs))

    private fun rebuildLegacyRanks() {
        legacyTabRanks.clear()
        legacyTabOrder.forEachIndexed { idx, pid ->
            legacyTabRanks[pid] = idx
        }
    }

    fun syncAnchors(
        hostId: String,
        payload: ConversationsPayload,
        dynamicSort: Boolean,
        resetAnchor: Boolean,
        activityMs: (Long, String) -> Long
    ) {
        if (hostId != anchoredHostId) {
            anchoredHostId = hostId
            reset()
        }
        if (dynamicSort) {
            reset()
            return
        }

        // Only read/write persisted legacy PID order when older servers omit `started_at`.
        val legacyTabs = payload.tabs.filter { it.startedAt <= 0L && it.wtPid > 0L }
        if (legacyTabs.isNotEmpty()) {
            if (!legacyOrderLoaded && hostId.isNotBlank()) {
                legacyOrderLoaded = true
                val saved = AgyChatApp.instance.getStaticTabOrder(hostId)
                if (saved.isNotEmpty()) {
                    legacyTabOrder.addAll(saved)
                    rebuildLegacyRanks()
                }
            }
            var orderChanged = false
            val unseen = legacyTabs.filter { it.wtPid !in legacyTabRanks }
            if (unseen.isNotEmpty()) {
                // First seed on an empty store keeps the server's order; subsequent new tabs append at end.
                val ordered = if (legacyTabOrder.isEmpty()) unseen else unseen.sortedBy { it.wtPid }
                for (tab in ordered) {
                    if (legacyTabOrder.add(tab.wtPid)) {
                        orderChanged = true
                    }
                }
            }
            if (legacyTabOrder.size > 128) {
                val livePids = payload.tabs.mapTo(HashSet()) { it.wtPid }
                // First evict oldest non-live PIDs one by one until <= 128 to spare transiently absent tabs.
                val iter = legacyTabOrder.iterator()
                while (legacyTabOrder.size > 128 && iter.hasNext()) {
                    if (iter.next() !in livePids) {
                        iter.remove()
                        orderChanged = true
                    }
                }
                // If still > 128 (all live), drop oldest from front to stay aligned with saveStaticTabOrder().
                val frontIter = legacyTabOrder.iterator()
                while (legacyTabOrder.size > 128 && frontIter.hasNext()) {
                    frontIter.next()
                    frontIter.remove()
                    orderChanged = true
                }
            }
            if (orderChanged) {
                rebuildLegacyRanks()
                if (hostId.isNotBlank()) {
                    AgyChatApp.instance.saveStaticTabOrder(hostId, legacyTabOrder.toList())
                }
            }
        }

        val actHistCmp = activityHistoryComparator(activityMs)
        val unbound = payload.conversations.filter { it.boundPid == 0L }
        if (resetAnchor || !hasAnchoredHistory) {
            historyRanks.clear()
            unbound.sortedWith(actHistCmp).forEachIndexed { idx, conv ->
                historyRanks[conv.conversationId] = idx
            }
            nextNewHistoryRank = -1
            hasAnchoredHistory = true
            return
        }

        // Never drop existing historyRanks on transient absence; only newly closed conversations enter at top.
        val newHistory = unbound.filter { it.conversationId !in historyRanks }
        if (newHistory.isNotEmpty()) {
            newHistory.sortedWith(actHistCmp).asReversed().forEach { conv ->
                historyRanks[conv.conversationId] = nextNewHistoryRank--
            }
        }
    }

    fun tabComparator(
        dynamicSort: Boolean,
        activityMs: (Long, String) -> Long
    ): Comparator<AgyTabSummary> {
        if (dynamicSort) return liveTabComparator(activityMs)
        // Strict lexicographic total order: pinned first (by pinnedAt desc), then immutable startedAt asc
        // (or persisted legacy PID order asc for older servers), then wtPid asc.
        return compareBy<AgyTabSummary> { !it.pinned }
            .thenByDescending { if (it.pinned) it.pinnedAt else 0L }
            .thenBy { if (it.startedAt > 0L) 0 else 1 }
            .thenBy { if (it.startedAt > 0L) it.startedAt else (legacyTabRanks[it.wtPid]?.toLong() ?: Long.MAX_VALUE) }
            .thenBy { it.wtPid }
    }

    fun historyComparator(
        dynamicSort: Boolean,
        activityMs: (Long, String) -> Long
    ): Comparator<AgyConversationSummary> {
        if (dynamicSort) return liveHistoryComparator(activityMs)
        return compareBy<AgyConversationSummary> { !it.pinned }
            .thenByDescending { if (it.pinned) it.pinnedAt else 0L }
            .thenBy { historyRanks[it.conversationId] ?: Int.MAX_VALUE }
            .thenBy { it.conversationId }
    }
}
