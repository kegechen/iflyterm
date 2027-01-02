package io.qzz.ifly.agychat

import android.content.Context
import android.text.Editable
import android.text.TextUtils
import android.text.TextWatcher
import android.view.Gravity
import android.view.MotionEvent
import android.view.View
import android.view.ViewGroup
import android.widget.EditText
import android.widget.HorizontalScrollView
import android.widget.LinearLayout
import android.widget.TextView
import androidx.core.content.ContextCompat
import io.qzz.ifly.agychat.cache.HostMetadataRamCache
import io.qzz.ifly.agychat.data.FsCompleteEntry
import io.qzz.ifly.agychat.data.FsCompletePayload
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.Locale

/**
 * Pure-JVM RAM cache helper for `/api/fs/complete` (30s TTL, 64-directory LRU cap in
 * [HostMetadataRamCache.NS_FS_COMPLETE], zero disk writes, cleared automatically on host switch).
 */
internal object PathCompletionCacheLogic {
    fun buildCacheKey(mode: String, query: String): String {
        val cleanMode = mode.trim().lowercase(Locale.ROOT).ifEmpty { "dir" }
        return "fs_complete|$cleanMode|${query.trim().take(1024)}"
    }

    fun lookupFresh(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag,
        mode: String,
        query: String
    ): FsCompletePayload? {
        return ramCache.getFreshOrNull(
            hostTag = hostTag,
            key = buildCacheKey(mode, query),
            namespace = HostMetadataRamCache.NS_FS_COMPLETE
        )
    }

    fun store(
        ramCache: HostMetadataRamCache,
        hostTag: HostTag,
        mode: String,
        query: String,
        payload: FsCompletePayload
    ): Boolean {
        val estBytes = (512L + payload.entries.size * 192L).coerceAtLeast(512L)
        return ramCache.put(
            hostTag = hostTag,
            key = buildCacheKey(mode, query),
            value = payload,
            ttlMs = HostMetadataRamCache.TTL_FS_COMPLETE_MS,
            namespace = HostMetadataRamCache.NS_FS_COMPLETE,
            estimatedBytes = estBytes
        )
    }

    fun invalidateHost(ramCache: HostMetadataRamCache, hostId: String): Int {
        return ramCache.invalidateNamespace(hostId, HostMetadataRamCache.NS_FS_COMPLETE)
    }
}

/**
 * Reusable BottomSheet-embedded host path completion & browsing panel.
 * Supports:
 * - Debounced live completion via GET /api/fs/complete (mode = "dir" | "all")
 * - One-tap parent directory navigation (↑ 上级)
 * - Quick chips for current CWD, host home/default CWD, and per-host recent CWDs
 * - Strict HostTag/epoch guarding and graceful fallback on older servers
 */
class PathCompletionHelper(
    private val context: Context,
    private val scope: CoroutineScope,
    private val editText: EditText,
    private val mode: String = "dir", // "dir" | "all"
    private val hostTag: HostTag = AgyChatApp.instance.currentHostTag(),
    private val extraQuickPaths: List<Pair<String, String>> = emptyList(),
    private val excludeHomeFromExtra: Boolean = false,
    private val maxExtraQuickPaths: Int = Int.MAX_VALUE,
    private val onPayloadLoaded: ((FsCompletePayload) -> Unit)? = null,
    private val onFileSelected: ((FsCompleteEntry) -> Unit)? = null
) {
    private val dp = context.resources.displayMetrics.density
    private var fetchJob: Job? = null
    private var suppressWatcher = false
    private var lastPayload: FsCompletePayload? = null
    private var initialFetchFailed = false
    private var disposed = false

    val container: LinearLayout
    private val btnParent: TextView
    private val tvStatus: TextView
    private val quickChipRow: LinearLayout
    private val listContainer: LinearLayout
    private val listScroll: MaxHeightScrollView

    private val watcher = object : TextWatcher {
        override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
        override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
        override fun afterTextChanged(s: Editable?) {
            if (suppressWatcher || disposed) return
            scheduleFetch(s?.toString().orEmpty(), debounceMs = 180L)
        }
    }

    init {
        container = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundResource(R.drawable.bg_tool_card)
            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
        }

        // Top bar: [↑ 上级] + status / hint
        val topBar = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, (6 * dp).toInt())
        }
        btnParent = TextView(context).apply {
            text = "↑ 上级"
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(context, R.color.accent_blue))
            setBackgroundResource(R.drawable.bg_pill)
            setPadding((9 * dp).toInt(), (4 * dp).toInt(), (9 * dp).toInt(), (4 * dp).toInt())
            visibility = View.GONE
            isClickable = true
            isFocusable = true
            setOnClickListener {
                val p = lastPayload?.parentDir.orEmpty()
                if (p.isNotBlank()) {
                    val sep = lastPayload?.sep.orEmpty().ifBlank { if (p.contains('\\')) "\\" else "/" }
                    val next = if (p.endsWith("/") || p.endsWith("\\")) p else "$p$sep"
                    setPathText(next, fetchImmediately = true)
                } else if (lastPayload?.os == "windows" && lastPayload?.baseDir?.isNotBlank() == true) {
                    setPathText("", fetchImmediately = true)
                }
            }
        }
        tvStatus = TextView(context).apply {
            text = "正在加载电脑路径提示..."
            textSize = 11.5f
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.MIDDLE
            setTextColor(ContextCompat.getColor(context, R.color.text_muted))
        }
        topBar.addView(
            btnParent,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginEnd = (8 * dp).toInt()
            }
        )
        topBar.addView(
            tvStatus,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        )
        container.addView(topBar)

        // Quick directory chips (current CWD, recent CWDs, home/default)
        val chipScroll = HorizontalScrollView(context).apply {
            isHorizontalScrollBarEnabled = false
        }
        quickChipRow = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, 0, 0, (6 * dp).toInt())
        }
        chipScroll.addView(quickChipRow)
        container.addView(chipScroll)

        // Scrollable candidate entries list
        listContainer = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
        }
        listScroll = MaxHeightScrollView(context, (176 * dp).toInt()).apply {
            isVerticalScrollBarEnabled = true
            isNestedScrollingEnabled = false
            setOnTouchListener { v, ev ->
                if (v.canScrollVertically(-1) || v.canScrollVertically(1)) {
                    when (ev.actionMasked) {
                        MotionEvent.ACTION_DOWN, MotionEvent.ACTION_MOVE ->
                            v.parent?.requestDisallowInterceptTouchEvent(true)
                        MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL ->
                            v.parent?.requestDisallowInterceptTouchEvent(false)
                    }
                }
                false
            }
            addView(listContainer)
        }
        container.addView(
            listScroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        rebuildQuickChips(null)
        editText.addTextChangedListener(watcher)
        scheduleFetch(editText.text?.toString().orEmpty(), debounceMs = 40L)
    }

    fun dispose() {
        disposed = true
        fetchJob?.cancel()
        editText.removeTextChangedListener(watcher)
    }

    fun setPathText(value: String, fetchImmediately: Boolean) {
        suppressWatcher = true
        editText.setText(value)
        editText.setSelection(editText.text?.length ?: 0)
        suppressWatcher = false
        if (fetchImmediately) {
            scheduleFetch(value, fetchImmediatelyMs = 0L)
        }
    }

    fun refreshCurrent() {
        scheduleFetch(editText.text?.toString().orEmpty(), fetchImmediatelyMs = 0L, forceRefresh = true)
    }

    private fun scheduleFetch(
        query: String,
        debounceMs: Long = 180L,
        fetchImmediatelyMs: Long? = null,
        forceRefresh: Boolean = false
    ) {
        val waitMs = fetchImmediatelyMs ?: debounceMs
        if (disposed) return
        fetchJob?.cancel()
        val safeQuery = query.take(1024)
        fetchJob = scope.launch {
            if (waitMs > 0L) delay(waitMs)
            if (disposed) return@launch
            val app = AgyChatApp.instance
            if (app.currentHostEpoch() != hostTag.epoch || app.getActiveHostId() != hostTag.hostId) return@launch
            if (!forceRefresh) {
                val cached = PathCompletionCacheLogic.lookupFresh(
                    ramCache = app.hostMetadataRamCache,
                    hostTag = hostTag,
                    mode = mode,
                    query = safeQuery
                )
                if (cached != null) {
                    lastPayload = cached
                    initialFetchFailed = false
                    renderPayload(cached)
                    onPayloadLoaded?.invoke(cached)
                    return@launch
                }
            }
            tvStatus.text = "检索电脑路径中..."
            try {
                val payload = withContext(Dispatchers.IO) {
                    app.api.completeHostPath(query = safeQuery, mode = mode, limit = 30, hostTag = hostTag)
                }
                if (disposed || app.currentHostEpoch() != hostTag.epoch || app.getActiveHostId() != hostTag.hostId) {
                    return@launch
                }
                PathCompletionCacheLogic.store(
                    ramCache = app.hostMetadataRamCache,
                    hostTag = hostTag,
                    mode = mode,
                    query = safeQuery,
                    payload = payload
                )
                lastPayload = payload
                initialFetchFailed = false
                renderPayload(payload)
                onPayloadLoaded?.invoke(payload)
            } catch (ce: CancellationException) {
                throw ce
            } catch (t: Throwable) {
                if (disposed || t is HostSwitchingException ||
                    app.currentHostEpoch() != hostTag.epoch || app.getActiveHostId() != hostTag.hostId
                ) {
                    return@launch
                }
                val msg = t.message.orEmpty()
                if (msg.contains("HTTP 404")) {
                    tvStatus.text = "当前主机版本暂不支持路径补全（升级电脑端后可用）"
                } else {
                    tvStatus.text = "路径补全暂不可用：${msg.take(40)}"
                }
                btnParent.visibility = View.GONE
                listContainer.removeAllViews()
                if (lastPayload == null && !initialFetchFailed) {
                    initialFetchFailed = true
                    rebuildQuickChips(null)
                }
            }
        }
    }

    private fun renderPayload(payload: FsCompletePayload) {
        val canGoUp = payload.parentDir.isNotBlank() || (payload.os == "windows" && payload.baseDir.isNotBlank())
        btnParent.visibility = if (canGoUp) View.VISIBLE else View.GONE
        val modeHint = if (mode == "all") "文件与目录" else "目录"
        val baseLabel = payload.baseDir.ifBlank { if (payload.os == "windows") "磁盘列表" else "/" }
        val truncSuffix = if (payload.truncated) "+" else ""
        tvStatus.text = "$modeHint · ${payload.entries.size}$truncSuffix 项 · $baseLabel"

        rebuildQuickChips(payload)

        listContainer.removeAllViews()
        listScroll.scrollTo(0, 0)
        if (payload.entries.isEmpty()) {
            listContainer.addView(TextView(context).apply {
                text = if (mode == "all") "该路径下无匹配文件或子目录" else "该路径下无匹配子目录"
                textSize = 12f
                setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                setPadding((4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt())
            })
            return
        }

        val sep = payload.sep.ifBlank { if (payload.os == "windows") "\\" else "/" }
        payload.entries.forEachIndexed { idx, entry ->
            if (idx > 0) {
                listContainer.addView(
                    View(context).apply {
                        setBackgroundColor(ContextCompat.getColor(context, R.color.border_subtle))
                    },
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, maxOf(1, (0.5f * dp).toInt()))
                )
            }
            val row = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding((6 * dp).toInt(), (8 * dp).toInt(), (6 * dp).toInt(), (8 * dp).toInt())
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    if (entry.isDir) {
                        val next = if (entry.path.endsWith("/") || entry.path.endsWith("\\")) {
                            entry.path
                        } else {
                            entry.path + sep
                        }
                        setPathText(next, fetchImmediately = true)
                    } else {
                        setPathText(entry.path, fetchImmediately = false)
                        onFileSelected?.invoke(entry)
                    }
                }
            }
            val icon = TextView(context).apply {
                text = if (entry.isDir) "📁" else "📄"
                textSize = 13f
                setPadding(0, 0, (6 * dp).toInt(), 0)
            }
            val tvName = TextView(context).apply {
                text = if (entry.isDir && !entry.name.endsWith("/") && !entry.name.endsWith("\\")) {
                    "${entry.name}$sep"
                } else {
                    entry.name
                }
                textSize = 13f
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.MIDDLE
                setTextColor(
                    ContextCompat.getColor(
                        context,
                        if (entry.isDir) R.color.text_primary else R.color.accent_blue
                    )
                )
            }
            row.addView(icon)
            row.addView(tvName, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            if (!entry.isDir && entry.size > 0L) {
                row.addView(TextView(context).apply {
                    text = formatSize(entry.size)
                    textSize = 11f
                    setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                    setPadding((8 * dp).toInt(), 0, 0, 0)
                })
            } else if (entry.isDir) {
                row.addView(TextView(context).apply {
                    text = "进入 ▸"
                    textSize = 11f
                    setTextColor(ContextCompat.getColor(context, R.color.text_muted))
                    setPadding((8 * dp).toInt(), 0, 0, 0)
                })
            }
            listContainer.addView(row)
        }
    }

    private fun normalizeDirKey(raw: String): String {
        val unified = raw.trim().replace('\\', '/')
        val trimmed = if (unified.length > 1) unified.trimEnd('/') else unified
        return trimmed.lowercase(Locale.ROOT)
    }

    private fun rebuildQuickChips(payload: FsCompletePayload?) {
        quickChipRow.removeAllViews()
        val seen = LinkedHashSet<String>()
        val chips = mutableListOf<Pair<String, String>>()

        fun addChip(label: String, rawPath: String, allowEmpty: Boolean = false): Boolean {
            val clean = rawPath.trim()
            if (clean.isEmpty() && !allowEmpty) return false
            val key = if (clean.isEmpty()) "__ROOT__" else normalizeDirKey(clean)
            if (seen.add(key)) {
                chips.add(label to clean)
                return true
            }
            return false
        }

        val homeKey = payload?.homeDir?.let { if (it.isBlank()) "" else normalizeDirKey(it) }.orEmpty()
        if (!excludeHomeFromExtra || payload != null || initialFetchFailed) {
            var extraAdded = 0
            for ((label, p) in extraQuickPaths) {
                if (extraAdded >= maxExtraQuickPaths) break
                if (excludeHomeFromExtra && homeKey.isNotEmpty() && normalizeDirKey(p) == homeKey) {
                    continue
                }
                if (addChip(label, p)) {
                    extraAdded++
                }
            }
        }
        val recentCwds = AgyChatApp.instance.getRecentCwds(hostTag.hostId)
        for (rc in recentCwds) {
            val shortName = rc.trimEnd('/', '\\').substringAfterLast('\\').substringAfterLast('/').ifBlank { rc }
            addChip("最近: $shortName", rc)
        }
        if (payload != null) {
            if (payload.defaultCwd.isNotBlank()) {
                val shortDef = payload.defaultCwd.trimEnd('/', '\\').substringAfterLast('\\').substringAfterLast('/')
                    .ifBlank { payload.defaultCwd }
                addChip("默认: $shortDef", payload.defaultCwd)
            }
            if (payload.homeDir.isNotBlank()) {
                addChip("主目录 ~", payload.homeDir)
            }
            if (payload.os == "windows") {
                addChip("磁盘根目录", "", allowEmpty = true)
            } else if (payload.os.isNotBlank()) {
                addChip("根目录 /", "/")
            }
        }

        val sep = payload?.sep?.ifBlank { "/" } ?: ""
        for ((label, target) in chips) {
            val chip = TextView(context).apply {
                text = label
                textSize = 11.5f
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                setTextColor(ContextCompat.getColor(context, R.color.text_secondary))
                setBackgroundResource(R.drawable.bg_option_normal_ripple)
                setPadding((10 * dp).toInt(), (5 * dp).toInt(), (10 * dp).toInt(), (5 * dp).toInt())
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    val fill = if (target.isEmpty()) {
                        ""
                    } else if (target.endsWith("/") || target.endsWith("\\")) {
                        target
                    } else if (sep.isNotBlank()) {
                        target + sep
                    } else if (target.contains('\\')) {
                        "$target\\"
                    } else {
                        "$target/"
                    }
                    setPathText(fill, fetchImmediately = true)
                }
            }
            quickChipRow.addView(
                chip,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginEnd = (6 * dp).toInt()
                }
            )
        }
    }

    private fun formatSize(bytes: Long): String = when {
        bytes >= 1024L * 1024L -> String.format(Locale.US, "%.1f MB", bytes / (1024.0 * 1024.0))
        bytes >= 1024L -> String.format(Locale.US, "%.1f KB", bytes / 1024.0)
        else -> "$bytes B"
    }
}
