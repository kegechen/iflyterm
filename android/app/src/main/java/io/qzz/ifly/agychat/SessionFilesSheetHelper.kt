package io.qzz.ifly.agychat

import android.app.Activity
import android.content.Intent
import android.content.res.ColorStateList
import android.graphics.Bitmap
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.InsetDrawable
import android.graphics.drawable.RippleDrawable
import android.os.Handler
import android.os.Looper
import android.text.Editable
import android.text.InputType
import android.text.Spannable
import android.text.SpannableString
import android.text.TextUtils
import android.text.TextWatcher
import android.text.style.BackgroundColorSpan
import android.text.style.ForegroundColorSpan
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.HorizontalScrollView
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import androidx.recyclerview.widget.GridLayoutManager
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.RecyclerView
import com.google.android.material.bottomsheet.BottomSheetBehavior
import com.google.android.material.bottomsheet.BottomSheetDialog
import io.qzz.ifly.agychat.cache.CacheLookupResult
import io.qzz.ifly.agychat.cache.CacheVariant
import io.qzz.ifly.agychat.cache.ContentCategory
import io.qzz.ifly.agychat.cache.EncryptedSnapshotCache
import io.qzz.ifly.agychat.cache.LocalContentCache
import io.qzz.ifly.agychat.cache.SnapshotNamespace
import io.qzz.ifly.agychat.data.SessionFileCounts
import io.qzz.ifly.agychat.data.SessionFileItem
import io.qzz.ifly.agychat.data.SessionFilesFetchResult
import io.qzz.ifly.agychat.data.SessionFilesResponse
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withPermit
import kotlinx.coroutines.withContext
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.IOException
import java.util.Locale

/**
 * Pure-JVM binary cache snapshot codec, page-0 guard, and `mtime_ms` reverse-calibration logic for
 * [SessionFilesSheetHelper]. Strictly zero `org.json.*`, `AgyJsonParser`, or Android runtime dependencies.
 */
object SessionFilesCacheLogic {
    const val SNAPSHOT_SCHEMA_VERSION: Int = 1

    private const val CODEC_MAGIC = 0x49465346 // "IFSF"
    private const val CODEC_VERSION = 1
    private const val MAX_DECODE_ITEMS = 1024
    private const val MAX_DECODE_RECENT_SEQS = 1024
    private const val MAX_DECODE_STRING_BYTES = 2 * 1024 * 1024

    data class ReconcileReport(
        val evictedDeleted: Int = 0,
        val evictedStale: Int = 0,
        val refreshedMtime: Int = 0
    )

    fun isSnapshotCacheable(offset: Int, query: String): Boolean {
        return EncryptedSnapshotCache.isSessionFilesCacheable(offset, query)
    }

    fun buildSnapshotKey(conversationId: String, wtPid: Long, category: String): String {
        val cleanCid = conversationId.trim()
        val cleanCat = category.trim().lowercase(Locale.US).ifBlank { SessionFilesLogic.CATEGORY_ALL }
        return "sf|cid=$cleanCid|pid=$wtPid|cat=$cleanCat"
    }

    fun encodeSessionFilesPayload(resp: SessionFilesResponse): ByteArray {
        val baos = ByteArrayOutputStream(512 + resp.items.size * 220)
        val dos = DataOutputStream(baos)
        dos.writeInt(CODEC_MAGIC)
        dos.writeInt(CODEC_VERSION)
        dos.writeBoolean(resp.ok)
        writeStr(dos, resp.conversationId)
        dos.writeLong(resp.boundPid)
        writeStr(dos, resp.category)
        writeStr(dos, resp.query)
        dos.writeInt(resp.counts.all)
        dos.writeInt(resp.counts.image)
        dos.writeInt(resp.counts.doc)
        dos.writeInt(resp.counts.code)
        dos.writeInt(resp.counts.other)
        dos.writeInt(resp.total)
        dos.writeInt(resp.offset)
        dos.writeInt(resp.limit)
        dos.writeBoolean(resp.hasMore)
        dos.writeInt(resp.items.size)
        for (item in resp.items) {
            writeStr(dos, item.id)
            writeStr(dos, item.path)
            writeStr(dos, item.displayPath)
            writeStr(dos, item.name)
            writeStr(dos, item.ext)
            writeStr(dos, item.category)
            writeStr(dos, item.mimeType)
            dos.writeLong(item.sizeBytes)
            dos.writeLong(item.mtimeMs)
            dos.writeBoolean(item.exists)
            dos.writeBoolean(item.downloadable)
            dos.writeBoolean(item.previewable)
            writeStr(dos, item.sourceKind)
            writeStr(dos, item.toolName)
            dos.writeInt(item.latestSeq)
            writeStr(dos, item.latestMsgId)
            writeStr(dos, item.latestRole)
            writeStr(dos, item.latestAt)
            dos.writeInt(item.occurrenceCount)
            dos.writeInt(item.recentSeqs.size)
            for (seq in item.recentSeqs) {
                dos.writeInt(seq)
            }
        }
        dos.flush()
        return baos.toByteArray()
    }

    fun decodeSessionFilesPayload(bytes: ByteArray): SessionFilesResponse? {
        if (bytes.size < 8) return null
        return try {
            val dis = DataInputStream(ByteArrayInputStream(bytes))
            if (dis.readInt() != CODEC_MAGIC) return null
            if (dis.readInt() != CODEC_VERSION) return null
            val ok = dis.readBoolean()
            val conversationId = readStr(dis)
            val boundPid = dis.readLong()
            val category = readStr(dis)
            val query = readStr(dis)
            val counts = SessionFileCounts(
                all = dis.readInt(),
                image = dis.readInt(),
                doc = dis.readInt(),
                code = dis.readInt(),
                other = dis.readInt()
            )
            val total = dis.readInt()
            val offset = dis.readInt()
            val limit = dis.readInt()
            val hasMore = dis.readBoolean()
            val itemCount = dis.readInt()
            if (itemCount < 0 || itemCount > MAX_DECODE_ITEMS) return null
            val items = ArrayList<SessionFileItem>(itemCount)
            repeat(itemCount) {
                val id = readStr(dis)
                val path = readStr(dis)
                val displayPath = readStr(dis)
                val name = readStr(dis)
                val ext = readStr(dis)
                val itemCat = readStr(dis)
                val mimeType = readStr(dis)
                val sizeBytes = dis.readLong()
                val mtimeMs = dis.readLong()
                val exists = dis.readBoolean()
                val downloadable = dis.readBoolean()
                val previewable = dis.readBoolean()
                val sourceKind = readStr(dis)
                val toolName = readStr(dis)
                val latestSeq = dis.readInt()
                val latestMsgId = readStr(dis)
                val latestRole = readStr(dis)
                val latestAt = readStr(dis)
                val occurrenceCount = dis.readInt()
                val seqCount = dis.readInt()
                if (seqCount < 0 || seqCount > MAX_DECODE_RECENT_SEQS) return null
                val recentSeqs = ArrayList<Int>(seqCount)
                repeat(seqCount) {
                    recentSeqs.add(dis.readInt())
                }
                items.add(
                    SessionFileItem(
                        id = id,
                        path = path,
                        displayPath = displayPath,
                        name = name,
                        ext = ext,
                        category = itemCat,
                        mimeType = mimeType,
                        sizeBytes = sizeBytes,
                        mtimeMs = mtimeMs,
                        exists = exists,
                        downloadable = downloadable,
                        previewable = previewable,
                        sourceKind = sourceKind,
                        toolName = toolName,
                        latestSeq = latestSeq,
                        latestMsgId = latestMsgId,
                        latestRole = latestRole,
                        latestAt = latestAt,
                        occurrenceCount = occurrenceCount,
                        recentSeqs = recentSeqs
                    )
                )
            }
            SessionFilesResponse(
                ok = ok,
                conversationId = conversationId,
                boundPid = boundPid,
                category = category,
                query = query,
                counts = counts,
                total = total,
                offset = offset,
                limit = limit,
                hasMore = hasMore,
                items = items
            )
        } catch (_: Throwable) {
            null
        }
    }

    /**
     * Reverse-calibrates [LocalContentCache] using the latest authoritative `exists`, `mtime_ms`,
     * and `size_bytes` returned by `GET /api/agy/session-files`:
     * - Deleted files (`!item.exists`): immediately evict all variants & L1 thumbnails.
     * - Changed files (`mtime_ms` or `size_bytes` mismatch vs cached entry): immediately evict
     *   stale variants so thumbnails and previews fetch the updated file cleanly.
     * - Matching files missing `remoteMtimeMs` in index: backfill `mtime_ms` so subsequent opens
     *   with `EXTRA_KNOWN_MTIME_MS` achieve zero-network instant open.
     */
    fun reconcileItemsWithContentCache(
        hostTag: HostTag,
        items: List<SessionFileItem>,
        contentCache: LocalContentCache,
        onPathInvalidated: (String) -> Unit = {}
    ): ReconcileReport {
        var evictedDeleted = 0
        var evictedStale = 0
        var refreshedMtime = 0
        for (item in items) {
            val path = item.path.trim()
            if (path.isEmpty()) continue
            if (!item.exists) {
                val removed = contentCache.evictAllVariants(hostTag, path)
                onPathInvalidated(path)
                if (removed > 0) evictedDeleted++
                continue
            }
            if (item.mtimeMs <= 0L) continue

            val origHit = contentCache.lookup(
                hostTag = hostTag,
                remotePath = path,
                variant = CacheVariant.ORIG,
                knownSizeBytes = item.sizeBytes,
                knownMtimeMs = item.mtimeMs
            )
            if (origHit is CacheLookupResult.Hit) {
                val mtimeMismatch = origHit.entry.remoteMtimeMs > 0L && origHit.entry.remoteMtimeMs != item.mtimeMs
                val sizeMismatch = item.sizeBytes > 0L && origHit.entry.plainSize != item.sizeBytes
                if (mtimeMismatch || sizeMismatch) {
                    contentCache.evictAllVariants(hostTag, path)
                    onPathInvalidated(path)
                    evictedStale++
                    continue
                } else if (origHit.entry.remoteMtimeMs <= 0L) {
                    if (contentCache.markVerifiedNotModified(
                            hostTag = hostTag,
                            remotePath = path,
                            variant = CacheVariant.ORIG,
                            newRemoteMtimeMs = item.mtimeMs
                        )
                    ) {
                        refreshedMtime++
                    }
                }
            }

            // Also check cached thumbnail variants against latest mtime_ms.
            var thumbStale = false
            for (v in listOf(CacheVariant.THUMB_144, CacheVariant.THUMB_360, CacheVariant.THUMB_480)) {
                val tHit = contentCache.lookup(
                    hostTag = hostTag,
                    remotePath = path,
                    variant = v,
                    knownSizeBytes = -1L,
                    knownMtimeMs = item.mtimeMs,
                    categoryOverride = ContentCategory.STATIC_MEDIA
                )
                if (tHit is CacheLookupResult.Hit) {
                    if (tHit.entry.remoteMtimeMs > 0L && tHit.entry.remoteMtimeMs != item.mtimeMs) {
                        thumbStale = true
                        break
                    } else if (tHit.entry.remoteMtimeMs <= 0L) {
                        contentCache.markVerifiedNotModified(
                            hostTag = hostTag,
                            remotePath = path,
                            variant = v,
                            newRemoteMtimeMs = item.mtimeMs
                        )
                    }
                }
            }
            if (thumbStale) {
                contentCache.evictAllVariants(hostTag, path)
                onPathInvalidated(path)
                evictedStale++
            }
        }
        return ReconcileReport(
            evictedDeleted = evictedDeleted,
            evictedStale = evictedStale,
            refreshedMtime = refreshedMtime
        )
    }

    private fun writeStr(dos: DataOutputStream, s: String) {
        val bytes = s.toByteArray(Charsets.UTF_8)
        dos.writeInt(bytes.size)
        if (bytes.isNotEmpty()) dos.write(bytes)
    }

    private fun readStr(dis: DataInputStream): String {
        val len = dis.readInt()
        if (len < 0 || len > MAX_DECODE_STRING_BYTES) {
            throw IOException("Invalid string length: $len")
        }
        if (len == 0) return ""
        val buf = ByteArray(len)
        dis.readFully(buf)
        return String(buf, Charsets.UTF_8)
    }
}

/**
 * 90% screen-height single-layer BottomSheet for Session Files Hub
 * (`session_files_ui_design.md` §1–§6).
 *
 * Guarantees:
 * - Always shown via `GlobalMoreSheetHelper.pushPageAndShow(...)` (zero bare `.show()`).
 * - `behavior.isDraggable = false` so vertical file/grid scrolling never conflicts with sheet drag.
 * - Explicitly bound to [HostTag] with `HostSwitchListener` auto-dismiss + unregister on cleanup.
 * - Encrypted page-0 SWR snapshot (`offset == 0 && q.isBlank()`) via `EncryptedSnapshotCache`
 *   plus `mtime_ms` reverse-calibration against `LocalContentCache`.
 * - Cancels all in-flight search, pagination, and thumbnail jobs on dismiss / Lifecycle.onDestroy.
 * - Zero nested clickable views (file content area and Locate Message button are sibling containers).
 * - Zero bare emojis; all 44dp+ touch targets and 28/28 WCAG AA DayNight contrast ratios.
 */
object SessionFilesSheetHelper {

    private val persistScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

    /**
     * Helper to forward known `mtime_ms` / `size_bytes` extras onto a [FilePreviewActivity] intent
     * so previews achieve zero-network instant open when the cached version matches.
     */
    fun putKnownFileMetaExtras(intent: Intent, item: SessionFileItem): Intent {
        if (item.mtimeMs > 0L) {
            intent.putExtra(FilePreviewActivity.EXTRA_KNOWN_MTIME_MS, item.mtimeMs)
        }
        if (item.sizeBytes > 0L) {
            intent.putExtra(FilePreviewActivity.EXTRA_KNOWN_SIZE_BYTES, item.sizeBytes)
        }
        return intent
    }

    fun show(
        activity: Activity,
        hostTag: HostTag,
        conversationId: String,
        wtPid: Long,
        onOpenFile: (SessionFileItem) -> Unit,
        onOpenImageGallery: (SessionFileItem, List<String>) -> Unit,
        onLocateMessage: (seq: Int) -> Unit
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        if (conversationId.isBlank() && wtPid <= 0L) {
            Toast.makeText(activity, "当前会话尚未就绪", Toast.LENGTH_SHORT).show()
            return null
        }

        val dp = activity.resources.displayMetrics.density
        fun px(v: Int): Int = (v * dp).toInt()
        val night = ThemeHelper.isNightMode(activity)
        val screenH = activity.resources.displayMetrics.heightPixels
        val sheetHeightPx = (screenH * 0.90f).toInt().coerceIn(minOf(px(320), screenH), screenH)

        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        // Sheet is non-draggable so scrolling never fights drag; hide decorative drag handle pill.
        if (root.childCount > 0) {
            root.getChildAt(0).visibility = View.GONE
        }
        sheet.behavior.isDraggable = false
        sheet.behavior.skipCollapsed = true
        sheet.behavior.peekHeight = sheetHeightPx

        val sheetScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        var thumbBatchJob = SupervisorJob(sheetScope.coroutineContext[Job])
        val thumbSemaphore = Semaphore(3)
        val inFlightThumbs = HashMap<String, Deferred<Bitmap?>>()
        val genGuard = SessionFilesLogic.RequestGenerationGuard()
        var activeCategory = SessionFilesLogic.CATEGORY_ALL
        var activeQuery = ""
        var currentCounts = SessionFileCounts()
        var currentTotal = 0
        var currentHasMore = false
        var loadedItems = emptyList<SessionFileItem>()
        var isFetchingInitial = false
        var isFetchingMore = false
        var fetchJob: Job? = null
        var debounceJob: Job? = null
        var dismissed = false

        fun hideIme(target: View?) {
            if (target == null) return
            val imm = activity.getSystemService(Activity.INPUT_METHOD_SERVICE) as? InputMethodManager
            imm?.hideSoftInputFromWindow(target.windowToken, 0)
        }

        fun resetThumbBatch() {
            inFlightThumbs.clear()
            thumbBatchJob.cancel()
            thumbBatchJob = SupervisorJob(sheetScope.coroutineContext[Job])
        }

        suspend fun loadThumbDeduplicated(
            remotePath: String,
            maxSidePx: Int,
            knownMtimeMs: Long = -1L,
            knownSizeBytes: Long = -1L
        ): Bitmap? {
            val cached = ChatImageHelper.getCachedThumbnail(hostTag.hostId, remotePath, maxSidePx)
            if (cached != null) return cached
            val key = "$remotePath|$maxSidePx"
            val existing = inFlightThumbs[key]
            if (existing != null) {
                return existing.await()
            }
            val deferred = sheetScope.async(thumbBatchJob) {
                try {
                    thumbSemaphore.withPermit {
                        ChatImageHelper.loadRemoteThumbnail(
                            api = AgyChatApp.instance.api,
                            hostTag = hostTag,
                            remotePath = remotePath,
                            maxSidePx = maxSidePx,
                            knownMtimeMs = knownMtimeMs,
                            knownSizeBytes = knownSizeBytes
                        )
                    }
                } finally {
                    inFlightThumbs.remove(key)
                }
            }
            inFlightThumbs[key] = deferred
            return deferred.await()
        }

        fun isHostStillCurrent(): Boolean {
            val app = AgyChatApp.instance
            return app.getActiveHostId() == hostTag.hostId && app.currentHostEpoch() == hostTag.epoch
        }

        lateinit var hostSwitchListener: HostSwitchListener

        fun cleanup() {
            if (dismissed) return
            dismissed = true
            runCatching { AgyChatApp.instance.removeHostSwitchListener(hostSwitchListener) }
            genGuard.invalidate()
            debounceJob?.cancel()
            fetchJob?.cancel()
            inFlightThumbs.clear()
            thumbBatchJob.cancel()
            sheetScope.cancel()
        }

        hostSwitchListener = object : HostSwitchListener {
            override fun onHostSwitched(newHostId: String, newEpoch: Long) {
                if (newHostId != hostTag.hostId || newEpoch != hostTag.epoch) {
                    cleanup()
                    runCatching { sheet.dismiss() }
                }
            }
        }
        AgyChatApp.instance.addHostSwitchListener(hostSwitchListener)

        val owner = activity as? LifecycleOwner
        val lifecycleObserver = object : DefaultLifecycleObserver {
            override fun onDestroy(owner: LifecycleOwner) {
                cleanup()
                runCatching { sheet.dismiss() }
            }
        }
        owner?.lifecycle?.addObserver(lifecycleObserver)
        sheet.setOnDismissListener {
            owner?.lifecycle?.removeObserver(lifecycleObserver)
            cleanup()
        }

        fun colorOf(resId: Int): Int = ContextCompat.getColor(activity, resId)

        fun boxBg(fill: Int, stroke: Int = Color.TRANSPARENT, radiusDp: Float = 10f): GradientDrawable =
            GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = radiusDp * dp
                setColor(fill)
                if (stroke != Color.TRANSPARENT) {
                    setStroke(px(1).coerceAtLeast(1), stroke)
                }
            }

        fun rippleBg(fill: Int, stroke: Int = Color.TRANSPARENT, radiusDp: Float = 10f, rippleTint: Int = colorOf(R.color.fed_ripple_blue)): RippleDrawable {
            val content = boxBg(fill, stroke, radiusDp)
            val mask = boxBg(Color.WHITE, Color.TRANSPARENT, radiusDp)
            return RippleDrawable(ColorStateList.valueOf(rippleTint), content, mask)
        }

        // Outer sheet root fills 90% height so RecyclerView gets smooth dedicated scroll viewport
        root.layoutParams = ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, sheetHeightPx)
        root.setPadding(px(16), px(10), px(16), px(12))

        // --- 1. Header Bar: 会话文件 (total) + Refresh + Close (48dp) ---
        val headerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, px(6))
        }
        val tvHeaderTitle = TextView(activity).apply {
            text = "会话文件"
            textSize = 17f
            setTypeface(null, Typeface.BOLD)
            setTextColor(colorOf(R.color.text_primary))
            maxLines = 1
        }
        val tvHeaderCount = TextView(activity).apply {
            text = ""
            textSize = 14f
            setTypeface(null, Typeface.BOLD)
            setTextColor(colorOf(R.color.text_muted))
            fontFeatureSettings = "tnum"
            setPadding(px(6), 0, 0, 0)
            maxLines = 1
        }
        val titleWrap = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            addView(tvHeaderTitle)
            addView(tvHeaderCount)
        }
        if (GlobalMoreSheetHelper.willHaveBackParent(activity, "session_files")) {
            headerRow.addView(
                ThemeHelper.createHeaderBackButton(activity) {
                    hideIme(root)
                    GlobalMoreSheetHelper.navigateBack(activity)
                },
                LinearLayout.LayoutParams(px(48), px(48)).apply {
                    marginStart = px(-10)
                    marginEnd = px(4)
                }
            )
        }
        headerRow.addView(titleWrap, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

        val btnRefresh = ImageView(activity).apply {
            setImageResource(R.drawable.ic_refresh)
            setColorFilter(colorOf(R.color.icon_secondary))
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            contentDescription = "刷新会话文件"
            background = rippleBg(Color.TRANSPARENT, Color.TRANSPARENT, 12f)
            setPadding(px(12), px(12), px(12), px(12))
            isClickable = true
            isFocusable = true
        }
        headerRow.addView(btnRefresh, LinearLayout.LayoutParams(px(44), px(44)))

        val btnClose = TextView(activity).apply {
            text = "✕\uFE0E"
            textSize = 15f
            setTextColor(colorOf(R.color.text_secondary))
            gravity = Gravity.CENTER
            contentDescription = "关闭会话文件"
            background = rippleBg(Color.TRANSPARENT, Color.TRANSPARENT, 12f)
            isClickable = true
            isFocusable = true
            setOnClickListener {
                hideIme(root)
                GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
            }
        }
        headerRow.addView(btnClose, LinearLayout.LayoutParams(px(48), px(48)))
        root.addView(headerRow)

        // --- 2. Search Bar (200ms debounce, full-history search) ---
        val searchBox = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = px(44)
            background = boxBg(colorOf(R.color.bg_input), colorOf(R.color.border_subtle), 12f)
            setPadding(px(12), 0, px(4), 0)
        }
        val searchLeadHost = FrameLayout(activity)
        val ivSearch = ImageView(activity).apply {
            setImageResource(R.drawable.ic_search)
            setColorFilter(colorOf(R.color.icon_secondary))
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        val pbSearch = ProgressBar(activity).apply {
            isIndeterminate = true
            visibility = View.GONE
        }
        searchLeadHost.addView(ivSearch, FrameLayout.LayoutParams(px(16), px(16), Gravity.CENTER))
        searchLeadHost.addView(pbSearch, FrameLayout.LayoutParams(px(16), px(16), Gravity.CENTER))
        searchBox.addView(searchLeadHost, LinearLayout.LayoutParams(px(20), px(20)).apply {
            marginEnd = px(8)
        })

        val etSearch = EditText(activity).apply {
            hint = "搜索文件名或扩展名（如 .md / .png）"
            textSize = 13.5f
            setTextColor(colorOf(R.color.text_primary))
            setHintTextColor(colorOf(R.color.text_muted))
            background = null
            isSingleLine = true
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
            imeOptions = EditorInfo.IME_ACTION_SEARCH
            setPadding(0, px(10), 0, px(10))
        }
        searchBox.addView(etSearch, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

        val btnClearSearch = TextView(activity).apply {
            text = "✕"
            textSize = 13.5f
            setTextColor(colorOf(R.color.text_secondary))
            gravity = Gravity.CENTER
            contentDescription = "清空搜索"
            background = rippleBg(Color.TRANSPARENT, Color.TRANSPARENT, 10f)
            isClickable = true
            isFocusable = true
            visibility = View.GONE
        }
        searchBox.addView(btnClearSearch, LinearLayout.LayoutParams(px(44), px(44)))
        root.addView(
            searchBox,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = px(6)
            }
        )

        // --- 3. 5-Category Horizontal Tabs (16dp fading edge, 44dp touch height via InsetDrawable) ---
        val tabViews = LinkedHashMap<String, TextView>()
        val tabRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val tabScroll = HorizontalScrollView(activity).apply {
            isHorizontalScrollBarEnabled = false
            isHorizontalFadingEdgeEnabled = true
            setFadingEdgeLength(px(16))
            addView(tabRow)
        }
        root.addView(
            tabScroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = px(4)
            }
        )

        // --- 4. Content Host: RecyclerView + Skeleton + Empty/Error State ---
        val contentHost = FrameLayout(activity)
        val rvFiles = RecyclerView(activity).apply {
            clipToPadding = false
            setPadding(0, px(4), 0, px(12))
            itemAnimator = null
        }
        contentHost.addView(
            rvFiles,
            FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT)
        )

        val skeletonWrap = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, px(8), 0, px(8))
            visibility = View.GONE
        }
        repeat(4) {
            val row = LinearLayout(activity).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                background = boxBg(colorOf(R.color.bg_card), colorOf(R.color.border_subtle), 10f)
                setPadding(px(12), px(12), px(12), px(12))
            }
            row.addView(View(activity).apply {
                background = boxBg(colorOf(R.color.bg_input), Color.TRANSPARENT, 8f)
            }, LinearLayout.LayoutParams(px(36), px(36)).apply { marginEnd = px(10) })
            val col = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
            col.addView(View(activity).apply {
                background = boxBg(colorOf(R.color.bg_input), Color.TRANSPARENT, 4f)
            }, LinearLayout.LayoutParams(px(150), px(13)).apply { bottomMargin = px(7) })
            col.addView(View(activity).apply {
                background = boxBg(colorOf(R.color.bg_input), Color.TRANSPARENT, 4f)
            }, LinearLayout.LayoutParams(px(105), px(10)))
            row.addView(col, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            skeletonWrap.addView(row, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = px(8)
            })
        }
        contentHost.addView(
            skeletonWrap,
            FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT)
        )

        val stateOverlay = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER
            setPadding(px(24), px(28), px(24), px(28))
            visibility = View.GONE
        }
        val ivStateIcon = ImageView(activity).apply {
            setImageResource(R.drawable.ic_session_files)
            setColorFilter(colorOf(R.color.text_muted))
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        val tvStateTitle = TextView(activity).apply {
            textSize = 15f
            setTypeface(null, Typeface.BOLD)
            setTextColor(colorOf(R.color.text_primary))
            gravity = Gravity.CENTER
            setPadding(0, px(12), 0, px(4))
        }
        val tvStateSub = TextView(activity).apply {
            textSize = 12.5f
            setTextColor(colorOf(R.color.text_secondary))
            gravity = Gravity.CENTER
            setLineSpacing(0f, 1.35f)
        }
        val stateBtnRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER
            setPadding(0, px(14), 0, 0)
        }
        stateOverlay.addView(ivStateIcon, LinearLayout.LayoutParams(px(40), px(40)))
        stateOverlay.addView(tvStateTitle)
        stateOverlay.addView(tvStateSub)
        stateOverlay.addView(stateBtnRow)
        contentHost.addView(
            stateOverlay,
            FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT)
        )

        root.addView(contentHost, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f))

        // --- Highlight helper (apply spans directly on rawName; TextView handles pixel-accurate MIDDLE ellipsize) ---
        val markBgColor = Color.parseColor(if (night) "#713F12" else "#FEF08A")
        val markFgColor = Color.parseColor(if (night) "#FEF08A" else "#78350F")
        fun formatHighlightedName(rawName: String, query: String): CharSequence {
            if (query.isBlank()) return rawName
            val ranges = SessionFilesLogic.findMatchRanges(rawName, query)
            if (ranges.isEmpty()) return rawName
            val sp = SpannableString(rawName)
            for (r in ranges) {
                val start = r.first.coerceIn(0, rawName.length)
                val end = (r.last + 1).coerceIn(start, rawName.length)
                if (end > start) {
                    sp.setSpan(BackgroundColorSpan(markBgColor), start, end, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
                    sp.setSpan(ForegroundColorSpan(markFgColor), start, end, Spannable.SPAN_EXCLUSIVE_EXCLUSIVE)
                }
            }
            return sp
        }

        // --- Adapter (supports both Image 3-col Grid and Grouped List + Footer) ---
        val TYPE_HEADER = 1
        val TYPE_LIST_FILE = 2
        val TYPE_GRID_IMAGE = 3
        val TYPE_FOOTER = 4

        var displayRows: List<SessionFilesLogic.SessionFileListRow> = emptyList()
        var isImageGridMode = false
        var loadMoreCallback: () -> Unit = {}

        fun handleFileBodyClick(item: SessionFileItem) {
            if (!item.exists) {
                val msg = when {
                    item.latestSeq <= 0 -> "原文件已移动或删除，且缺少原消息定位编号"
                    isImageGridMode -> "原图片已移动或删除，可点击右下角定位查看原消息"
                    else -> "原文件已移动或删除，可点击右侧定位查看原消息"
                }
                Toast.makeText(activity, msg, Toast.LENGTH_SHORT).show()
                return
            }
            if (!item.downloadable) {
                val msg = when {
                    item.latestSeq <= 0 -> "该附件仅保留消息记录，且缺少原消息定位编号"
                    isImageGridMode -> "该图片仅保留消息记录，可点击右下角定位查看原消息"
                    else -> "该附件仅保留消息记录，可点击右侧定位查看原消息"
                }
                Toast.makeText(activity, msg, Toast.LENGTH_SHORT).show()
                return
            }
            if (item.category == SessionFilesLogic.CATEGORY_IMAGE && item.previewable) {
                val galleryPaths = loadedItems
                    .filter { it.category == SessionFilesLogic.CATEGORY_IMAGE && it.exists && it.previewable && it.path.isNotBlank() }
                    .map { it.path }
                    .ifEmpty { listOf(item.path) }
                onOpenImageGallery(item, galleryPaths)
            } else {
                onOpenFile(item)
            }
        }

        fun handleLocateClick(item: SessionFileItem) {
            if (item.latestSeq <= 0) {
                Toast.makeText(activity, "该文件缺少原消息定位编号", Toast.LENGTH_SHORT).show()
                return
            }
            hideIme(etSearch)
            sheet.dismiss()
            val seq = item.latestSeq
            Handler(Looper.getMainLooper()).postDelayed({
                if (!activity.isFinishing && !activity.isDestroyed) {
                    onLocateMessage(seq)
                }
            }, 200L)
        }

        class SimpleVH(itemView: View) : RecyclerView.ViewHolder(itemView)

        val adapter = object : RecyclerView.Adapter<SimpleVH>() {
            override fun getItemCount(): Int {
                val bodyCount = if (isImageGridMode) loadedItems.size else displayRows.size
                return if (bodyCount == 0) 0 else bodyCount + 1 // +1 footer
            }

            override fun getItemViewType(position: Int): Int {
                val bodyCount = if (isImageGridMode) loadedItems.size else displayRows.size
                if (position >= bodyCount) return TYPE_FOOTER
                if (isImageGridMode) return TYPE_GRID_IMAGE
                return when (displayRows[position]) {
                    is SessionFilesLogic.SessionFileListRow.Header -> TYPE_HEADER
                    is SessionFilesLogic.SessionFileListRow.FileRow -> TYPE_LIST_FILE
                }
            }

            override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): SimpleVH {
                return when (viewType) {
                    TYPE_HEADER -> {
                        val tv = TextView(activity).apply {
                            textSize = 11.5f
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(colorOf(R.color.text_muted))
                            setPadding(px(4), px(10), px(4), px(4))
                            layoutParams = RecyclerView.LayoutParams(
                                ViewGroup.LayoutParams.MATCH_PARENT,
                                ViewGroup.LayoutParams.WRAP_CONTENT
                            )
                        }
                        SimpleVH(tv)
                    }
                    TYPE_FOOTER -> {
                        val box = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.CENTER
                            setPadding(px(8), px(10), px(8), px(14))
                            layoutParams = RecyclerView.LayoutParams(
                                ViewGroup.LayoutParams.MATCH_PARENT,
                                ViewGroup.LayoutParams.WRAP_CONTENT
                            )
                        }
                        SimpleVH(box)
                    }
                    TYPE_GRID_IMAGE -> {
                        val cell = object : FrameLayout(activity) {
                            override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
                                // Enforce 1:1 square thumbnail cell
                                super.onMeasure(widthMeasureSpec, widthMeasureSpec)
                            }
                        }.apply {
                            layoutParams = RecyclerView.LayoutParams(
                                ViewGroup.LayoutParams.MATCH_PARENT,
                                ViewGroup.LayoutParams.WRAP_CONTENT
                            ).apply {
                                val m = px(2)
                                setMargins(m, m, m, m)
                            }
                            background = boxBg(colorOf(R.color.bg_input), colorOf(R.color.border_subtle), 8f)
                            clipToOutline = true
                        }
                        SimpleVH(cell)
                    }
                    else -> {
                        // Zero-nested-click sibling row: left clickable main body + right clickable locate button
                        val card = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.CENTER_VERTICAL
                            minimumHeight = px(64)
                            background = boxBg(colorOf(R.color.bg_card), colorOf(R.color.border_subtle), 10f)
                            clipToOutline = true
                            layoutParams = RecyclerView.LayoutParams(
                                ViewGroup.LayoutParams.MATCH_PARENT,
                                ViewGroup.LayoutParams.WRAP_CONTENT
                            ).apply {
                                bottomMargin = px(7)
                            }
                        }
                        SimpleVH(card)
                    }
                }
            }

            override fun onBindViewHolder(holder: SimpleVH, position: Int) {
                val bodyCount = if (isImageGridMode) loadedItems.size else displayRows.size
                if (position >= bodyCount) {
                    val box = holder.itemView as LinearLayout
                    box.removeAllViews()
                    when {
                        isFetchingMore -> {
                            box.addView(ProgressBar(activity).apply { isIndeterminate = true }, LinearLayout.LayoutParams(px(16), px(16)).apply {
                                marginEnd = px(8)
                            })
                            box.addView(TextView(activity).apply {
                                text = "正在加载更多…"
                                textSize = 12.5f
                                setTextColor(colorOf(R.color.text_secondary))
                            })
                        }
                        currentHasMore -> {
                            val remain = (currentTotal - loadedItems.size).coerceAtLeast(1)
                            val btnMore = TextView(activity).apply {
                                text = "显示更多（剩余 $remain 项）"
                                textSize = 13f
                                setTypeface(null, Typeface.BOLD)
                                setTextColor(Color.parseColor(if (night) "#60A5FA" else "#1D4ED8"))
                                gravity = Gravity.CENTER
                                minimumHeight = px(44)
                                background = rippleBg(
                                    Color.parseColor(if (night) "#243B82F6" else "#EFF6FF"),
                                    Color.TRANSPARENT,
                                    10f
                                )
                                setPadding(px(18), px(8), px(18), px(8))
                                isClickable = true
                                isFocusable = true
                                setOnClickListener { loadMoreCallback() }
                            }
                            box.addView(btnMore)
                        }
                        else -> {
                            box.addView(TextView(activity).apply {
                                text = "已展示全部 ${maxOf(currentTotal, loadedItems.size)} 个文件"
                                textSize = 12f
                                setTextColor(colorOf(R.color.text_muted))
                                fontFeatureSettings = "tnum"
                            })
                        }
                    }
                    return
                }

                if (isImageGridMode) {
                    val item = loadedItems[position]
                    val cell = holder.itemView as FrameLayout
                    cell.removeAllViews()
                    cell.tag = item.path

                    val ivThumb = ImageView(activity).apply {
                        scaleType = ImageView.ScaleType.CENTER_CROP
                        isClickable = true
                        isFocusable = true
                        contentDescription = "预览图片：${item.name}"
                        setOnClickListener { handleFileBodyClick(item) }
                    }
                    cell.addView(
                        ivThumb,
                        FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT)
                    )

                    if (!item.exists) {
                        val brokenBox = LinearLayout(activity).apply {
                            orientation = LinearLayout.VERTICAL
                            gravity = Gravity.CENTER
                            setBackgroundColor(colorOf(R.color.bg_input))
                            isClickable = true
                            isFocusable = true
                            setOnClickListener { handleFileBodyClick(item) }
                        }
                        brokenBox.addView(ImageView(activity).apply {
                            setImageResource(R.drawable.ic_add_photo)
                            setColorFilter(colorOf(R.color.text_muted))
                            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                        }, LinearLayout.LayoutParams(px(24), px(24)))
                        brokenBox.addView(TextView(activity).apply {
                            text = "已删除"
                            textSize = 11f
                            setTextColor(colorOf(R.color.text_muted))
                            setPadding(0, px(4), 0, 0)
                        })
                        cell.addView(
                            brokenBox,
                            FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT)
                        )
                    } else if (item.path.isNotBlank()) {
                        val cached = ChatImageHelper.getCachedThumbnail(hostTag.hostId, item.path, maxSidePx = 360)
                        if (cached != null) {
                            ivThumb.setImageBitmap(cached)
                        } else {
                            ivThumb.setBackgroundColor(colorOf(R.color.bg_input))
                            val expectedPath = item.path
                            val extLabel = item.ext.removePrefix(".").ifBlank {
                                item.name.substringAfterLast('.', "")
                            }.uppercase().take(5).ifBlank { "IMG" }
                            sheetScope.launch(thumbBatchJob) {
                                val bmp = loadThumbDeduplicated(
                                    remotePath = expectedPath,
                                    maxSidePx = 360,
                                    knownMtimeMs = item.mtimeMs,
                                    knownSizeBytes = item.sizeBytes
                                )
                                if (!dismissed && isHostStillCurrent() && cell.tag == expectedPath) {
                                    if (bmp != null) {
                                        ivThumb.setImageBitmap(bmp)
                                    } else {
                                        // Non-bitmap image (e.g. SVG / ICO) fallback type tile
                                        val fallbackTile = LinearLayout(activity).apply {
                                            orientation = LinearLayout.VERTICAL
                                            gravity = Gravity.CENTER
                                            setBackgroundColor(colorOf(R.color.bg_input))
                                            isClickable = true
                                            isFocusable = true
                                            setOnClickListener { handleFileBodyClick(item) }
                                        }
                                        fallbackTile.addView(ImageView(activity).apply {
                                            setImageResource(R.drawable.ic_add_photo)
                                            setColorFilter(Color.parseColor(if (night) "#34D399" else "#047857"))
                                            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                                        }, LinearLayout.LayoutParams(px(24), px(24)))
                                        fallbackTile.addView(TextView(activity).apply {
                                            text = extLabel
                                            textSize = 11f
                                            typeface = Typeface.MONOSPACE
                                            setTypeface(typeface, Typeface.BOLD)
                                            setTextColor(colorOf(R.color.text_secondary))
                                            setPadding(0, px(4), 0, 0)
                                        })
                                        cell.addView(
                                            fallbackTile,
                                            0,
                                            FrameLayout.LayoutParams(
                                                ViewGroup.LayoutParams.MATCH_PARENT,
                                                ViewGroup.LayoutParams.MATCH_PARENT
                                            )
                                        )
                                        ivThumb.visibility = View.GONE
                                    }
                                }
                            }
                        }
                    }

                    // Bottom-left subtle time chip
                    val shortTime = SessionFilesLogic.formatShortTime(item, System.currentTimeMillis())
                    if (shortTime.isNotEmpty()) {
                        val tvTime = TextView(activity).apply {
                            text = shortTime
                            textSize = 10f
                            setTextColor(Color.WHITE)
                            fontFeatureSettings = "tnum"
                            background = boxBg(0xAA0F172A.toInt(), Color.TRANSPARENT, 6f)
                            setPadding(px(5), px(2), px(5), px(2))
                        }
                        cell.addView(
                            tvTime,
                            FrameLayout.LayoutParams(
                                ViewGroup.LayoutParams.WRAP_CONTENT,
                                ViewGroup.LayoutParams.WRAP_CONTENT,
                                Gravity.BOTTOM or Gravity.START
                            ).apply {
                                marginStart = px(4)
                                bottomMargin = px(4)
                            }
                        )
                    }

                    // Bottom-right independent 44dp locate hit box (sibling of ivThumb, never nested!)
                    if (item.latestSeq > 0) {
                        val locateHit = FrameLayout(activity).apply {
                            isClickable = true
                            isFocusable = true
                            contentDescription = "定位图片所在原消息"
                            setOnClickListener { handleLocateClick(item) }
                        }
                        val visualCircle = FrameLayout(activity).apply {
                            background = boxBg(0xB00F172A.toInt(), Color.TRANSPARENT, 999f)
                        }
                        visualCircle.addView(
                            ImageView(activity).apply {
                                setImageResource(R.drawable.ic_locate_msg)
                                setColorFilter(Color.WHITE)
                                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                            },
                            FrameLayout.LayoutParams(px(14), px(14), Gravity.CENTER)
                        )
                        locateHit.addView(
                            visualCircle,
                            FrameLayout.LayoutParams(px(28), px(28), Gravity.BOTTOM or Gravity.END).apply {
                                marginEnd = px(4)
                                bottomMargin = px(4)
                            }
                        )
                        cell.addView(
                            locateHit,
                            FrameLayout.LayoutParams(px(44), px(44), Gravity.BOTTOM or Gravity.END)
                        )
                    }
                    return
                }

                // List mode
                when (val row = displayRows[position]) {
                    is SessionFilesLogic.SessionFileListRow.Header -> {
                        (holder.itemView as TextView).text = row.group.label
                    }
                    is SessionFilesLogic.SessionFileListRow.FileRow -> {
                        val item = row.item
                        val card = holder.itemView as LinearLayout
                        card.removeAllViews()
                        card.tag = item.path

                        // Left clickable content body (zero nesting with right locate button!)
                        val mainArea = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.CENTER_VERTICAL
                            minimumHeight = px(64)
                            background = rippleBg(Color.TRANSPARENT, Color.TRANSPARENT, 10f)
                            setPadding(px(10), px(9), px(6), px(9))
                            isClickable = true
                            isFocusable = true
                            setOnClickListener { handleFileBodyClick(item) }
                        }

                        // 36dp type icon block
                        val iconBox = FrameLayout(activity).apply {
                            clipToOutline = true
                        }
                        val isMd = SessionFilesLogic.isMarkdownFile(item)
                        when {
                            !item.exists -> {
                                iconBox.background = boxBg(colorOf(R.color.bg_input), Color.TRANSPARENT, 8f)
                                iconBox.addView(ImageView(activity).apply {
                                    setImageResource(R.drawable.ic_file_doc)
                                    setColorFilter(colorOf(R.color.text_muted))
                                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                                }, FrameLayout.LayoutParams(px(18), px(18), Gravity.CENTER))
                            }
                            item.category == SessionFilesLogic.CATEGORY_IMAGE -> {
                                iconBox.background = boxBg(
                                    Color.parseColor(if (night) "#2410B981" else "#ECFDF5"),
                                    Color.TRANSPARENT,
                                    8f
                                )
                                val ivMini = ImageView(activity).apply {
                                    scaleType = ImageView.ScaleType.CENTER_CROP
                                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                                }
                                val cached = ChatImageHelper.getCachedThumbnail(hostTag.hostId, item.path, maxSidePx = 144)
                                if (cached != null) {
                                    ivMini.setImageBitmap(cached)
                                    iconBox.addView(ivMini, FrameLayout.LayoutParams(px(36), px(36)))
                                } else {
                                    val fallbackIcon = ImageView(activity).apply {
                                        setImageResource(R.drawable.ic_add_photo)
                                        setColorFilter(Color.parseColor(if (night) "#34D399" else "#047857"))
                                        importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                                    }
                                    iconBox.addView(fallbackIcon, FrameLayout.LayoutParams(px(18), px(18), Gravity.CENTER))
                                    if (item.path.isNotBlank()) {
                                        val expectedPath = item.path
                                        sheetScope.launch(thumbBatchJob) {
                                            val bmp = loadThumbDeduplicated(
                                                remotePath = expectedPath,
                                                maxSidePx = 144,
                                                knownMtimeMs = item.mtimeMs,
                                                knownSizeBytes = item.sizeBytes
                                            )
                                            if (!dismissed && isHostStillCurrent() && card.tag == expectedPath && bmp != null) {
                                                iconBox.removeAllViews()
                                                ivMini.setImageBitmap(bmp)
                                                iconBox.addView(ivMini, FrameLayout.LayoutParams(px(36), px(36)))
                                            }
                                        }
                                    }
                                }
                            }
                            isMd -> {
                                iconBox.background = boxBg(
                                    Color.parseColor(if (night) "#243B82F6" else "#EFF6FF"),
                                    Color.TRANSPARENT,
                                    8f
                                )
                                iconBox.addView(TextView(activity).apply {
                                    text = "MD"
                                    textSize = 11.5f
                                    typeface = Typeface.MONOSPACE
                                    setTypeface(typeface, Typeface.BOLD)
                                    setTextColor(Color.parseColor(if (night) "#60A5FA" else "#1D4ED8"))
                                    gravity = Gravity.CENTER
                                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                                }, FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
                            }
                            item.category == SessionFilesLogic.CATEGORY_DOC -> {
                                iconBox.background = boxBg(
                                    Color.parseColor(if (night) "#243B82F6" else "#EFF6FF"),
                                    Color.TRANSPARENT,
                                    8f
                                )
                                iconBox.addView(ImageView(activity).apply {
                                    setImageResource(R.drawable.ic_file_doc)
                                    setColorFilter(Color.parseColor(if (night) "#60A5FA" else "#1D4ED8"))
                                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                                }, FrameLayout.LayoutParams(px(18), px(18), Gravity.CENTER))
                            }
                            item.category == SessionFilesLogic.CATEGORY_CODE -> {
                                iconBox.background = boxBg(
                                    Color.parseColor(if (night) "#296366F1" else "#EEF2FF"),
                                    Color.TRANSPARENT,
                                    8f
                                )
                                iconBox.addView(ImageView(activity).apply {
                                    setImageResource(R.drawable.ic_file_code)
                                    setColorFilter(Color.parseColor(if (night) "#A5B4FC" else "#4338CA"))
                                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                                }, FrameLayout.LayoutParams(px(18), px(18), Gravity.CENTER))
                            }
                            else -> {
                                iconBox.background = boxBg(
                                    Color.parseColor(if (night) "#1F2736" else "#F1F5F9"),
                                    Color.TRANSPARENT,
                                    8f
                                )
                                iconBox.addView(ImageView(activity).apply {
                                    setImageResource(R.drawable.ic_file_doc)
                                    setColorFilter(Color.parseColor(if (night) "#CBD5E1" else "#475569"))
                                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                                }, FrameLayout.LayoutParams(px(18), px(18), Gravity.CENTER))
                            }
                        }
                        mainArea.addView(iconBox, LinearLayout.LayoutParams(px(36), px(36)).apply {
                            marginEnd = px(10)
                        })

                        // Center metadata column
                        val metaCol = LinearLayout(activity).apply {
                            orientation = LinearLayout.VERTICAL
                        }
                        val tvName = TextView(activity).apply {
                            text = formatHighlightedName(item.name, activeQuery)
                            textSize = 13.5f
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(
                                if (item.exists && item.downloadable) colorOf(R.color.text_primary)
                                else colorOf(R.color.text_muted)
                            )
                            maxLines = 1
                            ellipsize = TextUtils.TruncateAt.MIDDLE
                        }
                        metaCol.addView(tvName)

                        val metaLine = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.CENTER_VERTICAL
                            setPadding(0, px(3), 0, 0)
                        }
                        val badge = SessionFilesLogic.sourceBadgeMeta(item)
                        val (bFg, bBg) = when (badge.tone) {
                            SessionFilesLogic.SourceTone.UPLOAD_BLUE ->
                                if (night) "#38BDF8" to "#1F0284C7" else "#0369A1" to "#E0F2FE"
                            SessionFilesLogic.SourceTone.GENERATED_TEAL ->
                                if (night) "#2DD4BF" to "#2414B8A6" else "#0F766E" to "#CCFBF1"
                            SessionFilesLogic.SourceTone.CLOUD_INDIGO ->
                                if (night) "#A5B4FC" to "#296366F1" else "#4338CA" to "#EEF2FF"
                            SessionFilesLogic.SourceTone.REMOVED_MUTED,
                            SessionFilesLogic.SourceTone.MENTION_SLATE ->
                                if (night) "#94A3B8" to "#1F2736" else "#475569" to "#EEF2F7"
                        }
                        metaLine.addView(TextView(activity).apply {
                            text = badge.label
                            textSize = 10.5f
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(Color.parseColor(bFg))
                            maxLines = 1
                            background = boxBg(Color.parseColor(bBg), Color.TRANSPARENT, 6f)
                            setPadding(px(5), px(1), px(5), px(1))
                        }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            marginEnd = px(6)
                        })
                        val sizeStr = SessionFilesLogic.formatFileSize(item.sizeBytes)
                        val timeStr = SessionFilesLogic.formatShortTime(item, System.currentTimeMillis())
                        val occStr = if (item.occurrenceCount > 1) "×${item.occurrenceCount}次" else ""
                        val partsStr = listOf(sizeStr, timeStr, occStr).filter { it.isNotEmpty() }.joinToString(" · ")
                        if (partsStr.isNotEmpty()) {
                            metaLine.addView(TextView(activity).apply {
                                text = partsStr
                                textSize = 11.5f
                                setTextColor(colorOf(R.color.text_secondary))
                                fontFeatureSettings = "tnum"
                                maxLines = 1
                                ellipsize = TextUtils.TruncateAt.END
                            }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                        }
                        metaCol.addView(metaLine)

                        if (item.displayPath.isNotBlank() && item.displayPath != item.name) {
                            metaCol.addView(TextView(activity).apply {
                                text = item.displayPath
                                textSize = 11f
                                typeface = Typeface.MONOSPACE
                                setTextColor(colorOf(R.color.text_muted))
                                maxLines = 1
                                ellipsize = TextUtils.TruncateAt.MIDDLE
                                setPadding(0, px(2), 0, 0)
                            })
                        }

                        mainArea.addView(metaCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                        card.addView(mainArea, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))

                        // Right independent 44dp Locate Message button (sibling of mainArea!)
                        if (item.latestSeq > 0) {
                            val locateFg = Color.parseColor(if (night) "#93C5FD" else "#1D4ED8")
                            val locateBg = Color.parseColor(if (night) "#1E3A5F" else "#EFF6FF")
                            val locateShape = boxBg(locateBg, Color.TRANSPARENT, 9f)
                            val locateMask = boxBg(Color.WHITE, Color.TRANSPARENT, 9f)
                            val locateRipple = RippleDrawable(
                                ColorStateList.valueOf(Color.argb(40, Color.red(locateFg), Color.green(locateFg), Color.blue(locateFg))),
                                locateShape,
                                locateMask
                            )
                            val btnLocate = LinearLayout(activity).apply {
                                orientation = LinearLayout.HORIZONTAL
                                gravity = Gravity.CENTER
                                minimumHeight = px(44)
                                background = InsetDrawable(locateRipple, px(4), px(6), px(8), px(6))
                                // Restore padding AFTER setting InsetDrawable background!
                                setPadding(px(12), px(8), px(16), px(8))
                                isClickable = true
                                isFocusable = true
                                contentDescription = "定位原消息"
                                setOnClickListener { handleLocateClick(item) }
                            }
                            btnLocate.addView(ImageView(activity).apply {
                                setImageResource(R.drawable.ic_locate_msg)
                                setColorFilter(locateFg)
                                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                            }, LinearLayout.LayoutParams(px(14), px(14)).apply {
                                marginEnd = px(4)
                            })
                            btnLocate.addView(TextView(activity).apply {
                                text = "定位"
                                textSize = 11.5f
                                setTypeface(null, Typeface.BOLD)
                                setTextColor(locateFg)
                                maxLines = 1
                            })
                            card.addView(btnLocate)
                        }
                    }
                }
            }
        }

        val gridLayoutManager = GridLayoutManager(activity, 3).apply {
            spanSizeLookup = object : GridLayoutManager.SpanSizeLookup() {
                override fun getSpanSize(position: Int): Int {
                    return if (adapter.getItemViewType(position) == TYPE_GRID_IMAGE) 1 else 3
                }
            }
        }
        val listLayoutManager = LinearLayoutManager(activity)
        rvFiles.layoutManager = listLayoutManager
        rvFiles.adapter = adapter

        fun renderCategoryTabs() {
            val selFill = Color.parseColor("#2563EB")
            val unselFill = Color.parseColor(if (night) "#1F2736" else "#EEF2F7")
            val unselFg = Color.parseColor(if (night) "#94A3B8" else "#475569")
            for ((catKey, label) in SessionFilesLogic.ORDERED_CATEGORIES) {
                val tv = tabViews[catKey] ?: continue
                val selected = catKey == activeCategory
                val cnt = currentCounts.countFor(catKey)
                tv.text = "$label $cnt"
                val fill = if (selected) selFill else unselFill
                val fg = if (selected) Color.WHITE else unselFg
                val shape = boxBg(fill, Color.TRANSPARENT, 999f)
                val mask = boxBg(Color.WHITE, Color.TRANSPARENT, 999f)
                val ripple = RippleDrawable(
                    ColorStateList.valueOf(Color.argb(38, Color.red(fg), Color.green(fg), Color.blue(fg))),
                    shape,
                    mask
                )
                tv.background = InsetDrawable(ripple, 0, px(6), 0, px(6))
                // Restore padding AFTER setting InsetDrawable background!
                tv.setPadding(px(12), px(6), px(12), px(6))
                tv.setTextColor(fg)
                tv.setTypeface(null, if (selected) Typeface.BOLD else Typeface.NORMAL)
                tv.isSelected = selected
            }
            tvHeaderCount.text = if (currentCounts.all > 0) "(${currentCounts.all})" else ""
        }

        fun makeStateButton(label: String, primary: Boolean, onClick: () -> Unit): TextView {
            val fg = if (primary) Color.WHITE else Color.parseColor(if (night) "#60A5FA" else "#1D4ED8")
            val bg = if (primary) Color.parseColor("#2563EB") else Color.parseColor(if (night) "#243B82F6" else "#EFF6FF")
            return TextView(activity).apply {
                text = label
                textSize = 13f
                setTypeface(null, Typeface.BOLD)
                setTextColor(fg)
                gravity = Gravity.CENTER
                minimumHeight = px(44)
                background = rippleBg(bg, Color.TRANSPARENT, 10f)
                setPadding(px(16), px(8), px(16), px(8))
                isClickable = true
                isFocusable = true
                setOnClickListener { onClick() }
            }
        }

        lateinit var fetchPage: (reset: Boolean, forceNetwork: Boolean) -> Unit

        fun renderEmptyOrError(title: String, subtitle: String, actions: List<Pair<String, Pair<Boolean, () -> Unit>>> = emptyList()) {
            rvFiles.visibility = View.GONE
            skeletonWrap.visibility = View.GONE
            stateOverlay.visibility = View.VISIBLE
            tvStateTitle.text = title
            tvStateSub.text = subtitle
            stateBtnRow.removeAllViews()
            actions.forEachIndexed { idx, (label, spec) ->
                val btn = makeStateButton(label, spec.first, spec.second)
                stateBtnRow.addView(btn, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    if (idx > 0) marginStart = px(8)
                })
            }
        }

        fun applyLoadedList() {
            skeletonWrap.visibility = View.GONE
            val wantGrid = activeCategory == SessionFilesLogic.CATEGORY_IMAGE
            if (isImageGridMode != wantGrid) {
                isImageGridMode = wantGrid
                rvFiles.layoutManager = if (wantGrid) gridLayoutManager else listLayoutManager
            }
            displayRows = if (wantGrid) {
                emptyList()
            } else {
                SessionFilesLogic.buildGroupedDisplayRows(
                    items = loadedItems,
                    hasQuery = activeQuery.isNotBlank(),
                    nowMs = System.currentTimeMillis()
                )
            }
            if (loadedItems.isEmpty()) {
                if (activeQuery.isNotBlank()) {
                    val acts = mutableListOf<Pair<String, Pair<Boolean, () -> Unit>>>()
                    if (activeCategory != SessionFilesLogic.CATEGORY_ALL && currentCounts.all > 0) {
                        acts.add("查看全部 (${currentCounts.all})" to (true to {
                            activeCategory = SessionFilesLogic.CATEGORY_ALL
                            renderCategoryTabs()
                            fetchPage(true, false)
                        }))
                    }
                    acts.add("清空搜索条件" to (acts.isEmpty() to {
                        etSearch.setText("")
                    }))
                    val crossHint = if (activeCategory != SessionFilesLogic.CATEGORY_ALL && currentCounts.all > 0) {
                        "「全部」分类中有 ${currentCounts.all} 个匹配项"
                    } else {
                        "可尝试按扩展名（如 .md / .png）或更短关键词搜索"
                    }
                    renderEmptyOrError("未找到匹配「$activeQuery」的文件", crossHint, acts)
                } else if (activeCategory != SessionFilesLogic.CATEGORY_ALL && currentCounts.all > 0) {
                    renderEmptyOrError(
                        "该分类下暂无文件",
                        "本会话共汇总了 ${currentCounts.all} 个其他类型文件",
                        listOf("查看全部 (${currentCounts.all})" to (true to {
                            activeCategory = SessionFilesLogic.CATEGORY_ALL
                            renderCategoryTabs()
                            fetchPage(true, false)
                        }))
                    )
                } else {
                    renderEmptyOrError(
                        "本会话暂无文件记录",
                        "发送图片、AI 生成文档或提及代码文件后会自动汇总在这里"
                    )
                }
            } else {
                stateOverlay.visibility = View.GONE
                rvFiles.visibility = View.VISIBLE
            }
            adapter.notifyDataSetChanged()
        }

        fetchPage = { reset, forceNetwork ->
            if (!dismissed && isHostStillCurrent()) {
                var shouldRun = false
                if (reset) {
                    debounceJob?.cancel()
                    fetchJob?.cancel()
                    resetThumbBatch()
                    isFetchingInitial = true
                    isFetchingMore = false
                    shouldRun = true
                    ivSearch.visibility = View.GONE
                    pbSearch.visibility = View.VISIBLE
                    if (loadedItems.isEmpty()) {
                        rvFiles.visibility = View.GONE
                        stateOverlay.visibility = View.GONE
                        skeletonWrap.visibility = View.VISIBLE
                    }
                } else {
                    if (!isFetchingInitial && !isFetchingMore && currentHasMore) {
                        isFetchingMore = true
                        shouldRun = true
                        rvFiles.post {
                            if (!dismissed) {
                                adapter.notifyDataSetChanged()
                            }
                        }
                    }
                }

                if (shouldRun) {
                    val reqGen = if (reset) genGuard.next() else genGuard.current()
                    val offset = if (reset) 0 else loadedItems.size
                    val reqCat = activeCategory
                    val reqQ = activeQuery
                    val cacheableSnapshot = reset && SessionFilesCacheLogic.isSnapshotCacheable(offset, reqQ)
                    val snapshotKey = if (cacheableSnapshot) {
                        SessionFilesCacheLogic.buildSnapshotKey(conversationId, wtPid, reqCat)
                    } else {
                        ""
                    }

                    fetchJob = sheetScope.launch {
                        val app = AgyChatApp.instance
                        val snapCache = app.encryptedSnapshotCache
                        var hydratedFromSnapshot = false
                        // 1. SWR instant paint from encrypted page-0 snapshot when offset == 0 && q.isBlank().
                        if (cacheableSnapshot && !forceNetwork) {
                            val cachedResp = withContext(Dispatchers.IO) {
                                val read = snapCache.get(
                                    hostTag = hostTag,
                                    namespace = SnapshotNamespace.SESSION_FILES,
                                    key = snapshotKey,
                                    expectedSchemaVersion = SessionFilesCacheLogic.SNAPSHOT_SCHEMA_VERSION
                                )
                                read?.payloadBytes?.let { SessionFilesCacheLogic.decodeSessionFilesPayload(it) }
                            }
                            if (cachedResp != null && !dismissed && genGuard.isCurrent(reqGen) && isHostStillCurrent()) {
                                hydratedFromSnapshot = true
                                currentCounts = cachedResp.counts
                                currentTotal = cachedResp.total
                                currentHasMore = cachedResp.hasMore
                                loadedItems = SessionFilesLogic.mergePaginatedFiles(
                                    existing = emptyList(),
                                    incoming = cachedResp.items,
                                    reset = true
                                )
                                renderCategoryTabs()
                                applyLoadedList()
                            }
                        }

                        // 2. Fetch latest authoritative list from PC host (always bound to explicit hostTag).
                        val snapGuard = if (cacheableSnapshot) snapCache.captureWriteGuard(hostTag) else null
                        try {
                            val res = app.api.fetchSessionFiles(
                                conversationId = conversationId,
                                wtPid = wtPid,
                                category = reqCat,
                                q = reqQ,
                                offset = offset,
                                limit = SessionFilesLogic.PAGE_LIMIT,
                                hostTag = hostTag
                            )
                            if (dismissed || !genGuard.isCurrent(reqGen) || !isHostStillCurrent()) return@launch
                            isFetchingInitial = false
                            isFetchingMore = false
                            ivSearch.visibility = View.VISIBLE
                            pbSearch.visibility = View.GONE
                            when (res) {
                                is SessionFilesFetchResult.Success -> {
                                    val data = res.response
                                    currentCounts = data.counts
                                    currentTotal = data.total
                                    currentHasMore = data.hasMore
                                    loadedItems = SessionFilesLogic.mergePaginatedFiles(
                                        existing = loadedItems,
                                        incoming = data.items,
                                        reset = reset
                                    )
                                    renderCategoryTabs()
                                    applyLoadedList()

                                    // Persist page-0 encrypted snapshot & reverse-calibrate LocalContentCache on a
                                    // sheet-independent IO scope so closing the sheet right after fetch does not drop
                                    // the freshly fetched snapshot (still protected by snapGuard's 4-way gate).
                                    persistScope.launch {
                                        runCatching {
                                            val hostStillCurrent =
                                                app.getActiveHostId() == hostTag.hostId &&
                                                    app.currentHostEpoch() == hostTag.epoch
                                            if (cacheableSnapshot && hostStillCurrent) {
                                                val encoded = SessionFilesCacheLogic.encodeSessionFilesPayload(data)
                                                snapCache.putBytes(
                                                    hostTag = hostTag,
                                                    namespace = SnapshotNamespace.SESSION_FILES,
                                                    key = snapshotKey,
                                                    payloadBytes = encoded,
                                                    schemaVersion = SessionFilesCacheLogic.SNAPSHOT_SCHEMA_VERSION,
                                                    writeGuard = snapGuard
                                                )
                                            }
                                            val stillCurrentAfterPut =
                                                app.getActiveHostId() == hostTag.hostId &&
                                                    app.currentHostEpoch() == hostTag.epoch
                                            if (stillCurrentAfterPut && data.items.isNotEmpty()) {
                                                SessionFilesCacheLogic.reconcileItemsWithContentCache(
                                                    hostTag = hostTag,
                                                    items = data.items,
                                                    contentCache = app.localContentCache
                                                ) { invalidatedPath ->
                                                    ChatImageHelper.clearPathThumbnails(hostTag.hostId, invalidatedPath)
                                                }
                                            }
                                        }
                                    }
                                }
                                is SessionFilesFetchResult.UnsupportedLegacy -> {
                                    if (reset) {
                                        loadedItems = emptyList()
                                        currentCounts = SessionFileCounts()
                                        currentTotal = 0
                                        currentHasMore = false
                                        renderCategoryTabs()
                                        renderEmptyOrError(
                                            "电脑端暂不支持会话文件",
                                            "当前连接的电脑端 iFlyTerm 版本较旧，升级电脑端后即可使用会话文件汇总与全量搜索"
                                        )
                                    }
                                }
                                is SessionFilesFetchResult.Error -> {
                                    if (reset && loadedItems.isEmpty() && !hydratedFromSnapshot) {
                                        renderEmptyOrError(
                                            "加载会话文件失败",
                                            res.message.ifBlank { "请检查电脑连接后重试" },
                                            listOf("重试" to (true to { fetchPage(true, true) }))
                                        )
                                    } else {
                                        Toast.makeText(activity, res.message.ifBlank { "加载失败" }, Toast.LENGTH_SHORT).show()
                                        adapter.notifyDataSetChanged()
                                    }
                                }
                            }
                        } catch (ce: CancellationException) {
                            throw ce
                        } catch (_: HostSwitchingException) {
                            runCatching { sheet.dismiss() }
                        } catch (t: Throwable) {
                            if (dismissed || !genGuard.isCurrent(reqGen) || !isHostStillCurrent()) return@launch
                            isFetchingInitial = false
                            isFetchingMore = false
                            ivSearch.visibility = View.VISIBLE
                            pbSearch.visibility = View.GONE
                            if (reset && loadedItems.isEmpty() && !hydratedFromSnapshot) {
                                renderEmptyOrError(
                                    "加载会话文件失败",
                                    t.message?.take(80) ?: "网络连接异常",
                                    listOf("重试" to (true to { fetchPage(true, true) }))
                                )
                            } else {
                                adapter.notifyDataSetChanged()
                            }
                        }
                    }
                }
            }
        }

        loadMoreCallback = { fetchPage(false, false) }

        // Build the 5 category tabs
        SessionFilesLogic.ORDERED_CATEGORIES.forEachIndexed { idx, (catKey, label) ->
            val tv = TextView(activity).apply {
                text = "$label 0"
                textSize = 12.5f
                gravity = Gravity.CENTER
                maxLines = 1
                fontFeatureSettings = "tnum"
                minimumHeight = px(44)
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    if (activeCategory == catKey) return@setOnClickListener
                    debounceJob?.cancel()
                    activeCategory = catKey
                    loadedItems = emptyList()
                    currentHasMore = false
                    renderCategoryTabs()
                    fetchPage(true, false)
                }
            }
            tabViews[catKey] = tv
            tabRow.addView(tv, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                if (idx > 0) marginStart = px(6)
            })
        }
        renderCategoryTabs()

        // Infinite scroll listener (auto-loads next page within 5 items of bottom)
        rvFiles.addOnScrollListener(object : RecyclerView.OnScrollListener() {
            override fun onScrolled(recyclerView: RecyclerView, dx: Int, dy: Int) {
                if (dy <= 0 || isFetchingInitial || isFetchingMore || !currentHasMore) return
                val lm = recyclerView.layoutManager
                val lastVisible = when (lm) {
                    is LinearLayoutManager -> lm.findLastVisibleItemPosition()
                    else -> RecyclerView.NO_POSITION
                }
                val totalCount = adapter.itemCount
                if (lastVisible != RecyclerView.NO_POSITION && totalCount - lastVisible <= 6) {
                    fetchPage(false, false)
                }
            }
        })

        // Search input watcher (200ms debounce)
        etSearch.addTextChangedListener(object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) {
                btnClearSearch.visibility = if (!s.isNullOrEmpty()) View.VISIBLE else View.GONE
                val nextQ = s?.toString().orEmpty().trim()
                if (nextQ == activeQuery) return
                activeQuery = nextQ
                debounceJob?.cancel()
                debounceJob = sheetScope.launch {
                    delay(200L)
                    loadedItems = emptyList()
                    currentHasMore = false
                    fetchPage(true, false)
                }
            }
        })
        etSearch.setOnEditorActionListener { v, actionId, _ ->
            if (actionId == EditorInfo.IME_ACTION_SEARCH) {
                hideIme(v)
                debounceJob?.cancel()
                loadedItems = emptyList()
                currentHasMore = false
                fetchPage(true, false)
                true
            } else {
                false
            }
        }
        btnClearSearch.setOnClickListener {
            etSearch.setText("")
            etSearch.requestFocus()
        }
        btnRefresh.setOnClickListener {
            debounceJob?.cancel()
            loadedItems = emptyList()
            currentHasMore = false
            fetchPage(true, true)
        }

        ThemeHelper.applyBottomSheetInsets(root)
        sheet.setContentView(root)
        sheet.setOnShowListener {
            val bs = sheet.findViewById<View>(com.google.android.material.R.id.design_bottom_sheet)
            if (bs != null) {
                bs.setBackgroundColor(Color.TRANSPARENT)
                bs.layoutParams = bs.layoutParams.apply { height = sheetHeightPx }
                BottomSheetBehavior.from(bs).apply {
                    peekHeight = sheetHeightPx
                    state = BottomSheetBehavior.STATE_EXPANDED
                    skipCollapsed = true
                    isDraggable = false
                }
            }
        }
        if (!GlobalMoreSheetHelper.pushPageAndShow(
                activity = activity,
                routeKey = "session_files",
                dialog = sheet,
                reopenSelf = {
                    show(
                        activity = activity,
                        hostTag = hostTag,
                        conversationId = conversationId,
                        wtPid = wtPid,
                        onOpenFile = onOpenFile,
                        onOpenImageGallery = onOpenImageGallery,
                        onLocateMessage = onLocateMessage
                    )
                }
            )
        ) {
            cleanup()
            return null
        }

        fetchPage(true, false)
        return sheet
    }
}
