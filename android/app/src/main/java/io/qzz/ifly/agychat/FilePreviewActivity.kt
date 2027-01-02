package io.qzz.ifly.agychat

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.res.ColorStateList
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.InsetDrawable
import android.graphics.drawable.RippleDrawable
import android.graphics.pdf.PdfRenderer
import android.media.AudioAttributes
import android.media.MediaDataSource
import android.media.MediaPlayer
import android.net.Uri
import android.os.Bundle
import android.os.ParcelFileDescriptor
import android.text.TextUtils
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.webkit.MimeTypeMap
import android.widget.FrameLayout
import android.widget.ImageButton
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.MediaController
import android.widget.ProgressBar
import android.widget.SeekBar
import android.widget.TextView
import android.widget.Toast
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import androidx.core.content.FileProvider
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.PagerSnapHelper
import androidx.recyclerview.widget.RecyclerView
import io.noties.markwon.AbstractMarkwonPlugin
import io.noties.markwon.Markwon
import io.noties.markwon.MarkwonConfiguration
import io.noties.markwon.ext.strikethrough.StrikethroughPlugin
import com.google.android.material.snackbar.Snackbar
import io.qzz.ifly.agychat.cache.CacheHitSource
import io.qzz.ifly.agychat.cache.CacheLookupResult
import io.qzz.ifly.agychat.cache.CachePutResult
import io.qzz.ifly.agychat.cache.CacheSensitivityGuard
import io.qzz.ifly.agychat.cache.CacheVariant
import io.qzz.ifly.agychat.cache.ContentCategory
import io.qzz.ifly.agychat.cache.LocalContentCache
import io.qzz.ifly.agychat.data.ConditionalFileResponseMeta
import io.qzz.ifly.agychat.data.ConditionalFileResult
import io.qzz.ifly.agychat.data.DownloadTaskStore
import io.qzz.ifly.agychat.databinding.ActivityFilePreviewBinding
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlin.math.abs
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.io.IOException
import java.io.InputStream
import java.nio.charset.StandardCharsets
import java.util.Collections
import java.util.Locale
import java.util.concurrent.atomic.AtomicReference

/**
 * Pure-JVM decision helpers for [FilePreviewActivity] SWR cache flow, anti-truncation ORIG gate,
 * and 304/200/403-404 revalidation routing. Strictly zero Android runtime dependencies.
 */
object FilePreviewCacheLogic {
    const val TOP_BAR_REFRESH_WIDE_SCREEN_DP: Int = 420
    const val MAX_AUDIO_PREVIEW_BYTES: Long = 50L * 1024L * 1024L
    const val MAX_AUDIO_RAM_PLAYBACK_BYTES: Long = 16L * 1024L * 1024L

    enum class InitialLoadAction {
        SHOW_FRESH_CACHE_NO_NET,
        SHOW_STALE_CACHE_AND_REVALIDATE,
        FETCH_FROM_NETWORK
    }

    enum class SwrRevalidateAction {
        SILENT_MARK_VERIFIED,
        SHOW_UPDATE_BANNER,
        APPLY_IMMEDIATELY,
        EVICT_AND_SHOW_GONE,
        KEEP_CURRENT_ON_ERROR
    }

    enum class RemoteAudioSinkPlan {
        /** Stream directly into encrypted LocalContentCache `.enc` blob via putStream (zero plaintext). */
        STREAM_TO_ENCRYPTED_DISK,

        /** Buffer into bounded RAM (<= 16 MiB) and play via PreviewMemoryMediaDataSource (zero plaintext). */
        BUFFER_TO_MEMORY,

        /** Abort safely without touching disk (exceeds 50 MiB disk cap or 16 MiB memory-only cap). */
        REJECT_TOO_LARGE
    }

    fun decideInitialLoad(hit: CacheLookupResult?, forceRefresh: Boolean): InitialLoadAction {
        if (forceRefresh) return InitialLoadAction.FETCH_FROM_NETWORK
        return when (hit) {
            is CacheLookupResult.Hit -> if (hit.fresh) {
                InitialLoadAction.SHOW_FRESH_CACHE_NO_NET
            } else {
                InitialLoadAction.SHOW_STALE_CACHE_AND_REVALIDATE
            }
            else -> InitialLoadAction.FETCH_FROM_NETWORK
        }
    }

    fun decideSwrOutcome(result: ConditionalFileResult, isManualRefresh: Boolean): SwrRevalidateAction {
        return when (result) {
            is ConditionalFileResult.NotModified -> SwrRevalidateAction.SILENT_MARK_VERIFIED
            is ConditionalFileResult.Ok -> if (isManualRefresh) {
                SwrRevalidateAction.APPLY_IMMEDIATELY
            } else {
                SwrRevalidateAction.SHOW_UPDATE_BANNER
            }
            is ConditionalFileResult.GoneOrForbidden -> SwrRevalidateAction.EVICT_AND_SHOW_GONE
            is ConditionalFileResult.Error -> SwrRevalidateAction.KEEP_CURRENT_ON_ERROR
        }
    }

    /**
     * Hard gate preventing truncated previews (e.g., >1 MB truncated text) or `X-iFlyTerm-No-Cache`
     * responses from ever polluting the `ORIG` bucket.
     */
    fun shouldPersistOrig(
        truncated: Boolean,
        noCache: Boolean,
        contentLength: Long,
        writtenBytes: Long,
        maxDiskEntryBytes: Long = LocalContentCache.MAX_DISK_ENTRY_BYTES
    ): Boolean {
        if (truncated || noCache) return false
        if (writtenBytes <= 0L || writtenBytes > maxDiskEntryBytes) return false
        if (contentLength >= 0L && writtenBytes != contentLength) return false
        return true
    }

    /**
     * Determines whether an HTTP 200 response requires evicting any existing cached `ORIG` entry:
     * true for `X-iFlyTerm-No-Cache`, sensitive paths, or truncated responses (e.g., remote text
     * grew past 1 MiB during SWR revalidation so the older cached `ORIG` is stale).
     */
    fun shouldEvictStaleCacheOnOk(
        noCache: Boolean,
        isSensitive: Boolean,
        truncated: Boolean
    ): Boolean = noCache || isSensitive || truncated

    /**
     * Zero-plaintext remote audio routing decision evaluated as soon as response headers arrive:
     * - `!allowDisk` / sensitive / `metaNoCache`: NEVER writes to disk; `<= 16 MiB` plays from RAM,
     *   `> 16 MiB` aborts cleanly.
     * - `allowDisk && !sensitive && !metaNoCache`: `<= 16 MiB` buffers to RAM (sync encrypted
     *   `putBytes`), `> 16 MiB` (and `<= 50 MiB`) streams directly to encrypted `.enc` via
     *   `putStream`, `> 50 MiB` rejects cleanly.
     */
    fun decideRemoteAudioSinkPlan(
        allowDisk: Boolean,
        isSensitive: Boolean,
        metaNoCache: Boolean,
        contentLength: Long,
        knownSizeBytes: Long = -1L,
        maxRamBytes: Long = MAX_AUDIO_RAM_PLAYBACK_BYTES,
        maxDiskBytes: Long = MAX_AUDIO_PREVIEW_BYTES
    ): RemoteAudioSinkPlan {
        val diskPermitted = allowDisk && !isSensitive && !metaNoCache
        if (!diskPermitted) {
            return if (contentLength > maxRamBytes) {
                RemoteAudioSinkPlan.REJECT_TOO_LARGE
            } else {
                RemoteAudioSinkPlan.BUFFER_TO_MEMORY
            }
        }
        if (contentLength > maxDiskBytes) {
            return RemoteAudioSinkPlan.REJECT_TOO_LARGE
        }
        val effectiveSize = when {
            contentLength >= 0L -> contentLength
            knownSizeBytes > 0L -> knownSizeBytes
            else -> -1L
        }
        if (effectiveSize in 0L..maxRamBytes) {
            return RemoteAudioSinkPlan.BUFFER_TO_MEMORY
        }
        return RemoteAudioSinkPlan.STREAM_TO_ENCRYPTED_DISK
    }

    /**
     * Prevents 360dp top-bar crowding on text/Markdown preview (where Copy / Source-Render buttons
     * are visible): on `< 420dp` narrow screens with text/Markdown actions visible, the refresh
     * action moves into the pinned top entry of the "More" menu; on image/audio/video/PDF or wide
     * screens (`>= 420dp`), the toolbar refresh button stays directly visible.
     */
    fun shouldShowTopBarRefreshButton(
        screenWidthDp: Int,
        hasRemotePath: Boolean,
        isTextOrMarkdownWithActions: Boolean
    ): Boolean {
        if (!hasRemotePath) return false
        if (screenWidthDp < TOP_BAR_REFRESH_WIDE_SCREEN_DP && isTextOrMarkdownWithActions) {
            return false
        }
        return true
    }

    fun resolveFreshnessCategory(
        isImg: Boolean,
        isAudio: Boolean,
        isVideo: Boolean,
        isPdf: Boolean,
        remotePath: String
    ): ContentCategory {
        return if (isImg || isAudio || isVideo || isPdf) {
            ContentCategory.STATIC_MEDIA
        } else {
            ContentCategory.fromPath(remotePath)
        }
    }
}

private class PreviewMemoryMediaDataSource(bytes: ByteArray) : MediaDataSource() {
    private val lock = Any()
    private var data: ByteArray? = bytes

    override fun readAt(position: Long, buffer: ByteArray, offset: Int, size: Int): Int {
        if (position < 0L || offset < 0 || size < 0 || offset > buffer.size - size) {
            throw IllegalArgumentException("Invalid readAt arguments")
        }
        if (size == 0) return 0
        synchronized(lock) {
            val arr = data ?: return -1
            if (position >= arr.size) return -1
            val pos = position.toInt()
            val len = minOf(size, arr.size - pos)
            if (len <= 0) return -1
            System.arraycopy(arr, pos, buffer, offset, len)
            return len
        }
    }

    override fun getSize(): Long = synchronized(lock) { data?.size?.toLong() ?: -1L }

    override fun close() {
        synchronized(lock) {
            data?.fill(0)
            data = null
        }
    }
}

class FilePreviewActivity : AppCompatActivity() {
    companion object {
        const val EXTRA_HOST_ID = "host_id"
        const val EXTRA_REMOTE_PATH = "remote_path"
        const val EXTRA_LOCAL_URI = "local_uri"
        const val EXTRA_FILE_NAME = "file_name"
        const val EXTRA_FORCE_IMAGE = "force_image"
        const val EXTRA_ALLOW_QUOTE = "allow_quote"
        const val EXTRA_QUOTED_PATH = "quoted_path"
        const val EXTRA_GALLERY_REMOTE_PATHS = "gallery_remote_paths"
        const val EXTRA_GALLERY_LOCAL_URIS = "gallery_local_uris"
        const val EXTRA_GALLERY_INDEX = "gallery_index"
        const val EXTRA_KNOWN_MTIME_MS = "extra_known_mtime_ms"
        const val EXTRA_KNOWN_SIZE_BYTES = "extra_known_size_bytes"
        private const val STATE_GALLERY_INDEX = "state_gallery_index"
        private const val MAX_GALLERY_ITEMS = 24
        private const val MAX_GALLERY_PREFETCH_DISTANCE = 1
        private const val MAX_TEXT_PREVIEW_BYTES = 1024 * 1024 // 1 MB cap for smooth mobile rendering
        private const val MAX_IMAGE_PREVIEW_BYTES = 12 * 1024 * 1024 // 12 MB cap for safe image decoding
        private const val MAX_AUDIO_PREVIEW_BYTES = 50 * 1024 * 1024 // 50 MB cap for audio preview
        private const val MAX_AUDIO_RAM_PLAYBACK_BYTES = 16 * 1024 * 1024 // 16 MB in-memory audio cap
        private const val MAX_VIDEO_PREVIEW_BYTES = 80 * 1024 * 1024 // 80 MB cap for video preview
        private const val MAX_PDF_PREVIEW_BYTES = 40 * 1024 * 1024 // 40 MB cap for PDF preview
        private const val MAX_PDF_PREVIEW_PAGES = 40
        private const val MAX_SINGLE_IMAGE_EDGE_PX = 2560
        private const val MAX_GALLERY_IMAGE_EDGE_PX = 2048
        private const val MAX_GALLERY_IMAGE_PIXELS = 4_200_000
        private val previewCleanupScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    }

    private data class ReadResult(
        val bytes: ByteArray,
        val truncated: Boolean,
        val etag: String = "",
        val fromCache: Boolean = false,
        val staleHit: CacheLookupResult.Hit? = null,
        val goneOrForbidden: Boolean = false
    )

    private data class TempFileDownloadResult(
        val file: File,
        val byteSize: Long,
        val truncated: Boolean,
        val etag: String = "",
        val staleHit: CacheLookupResult.Hit? = null
    )

    private class RemoteGoneOrForbiddenException(val httpCode: Int, message: String) : IOException(message)

    private data class GalleryItem(
        val remotePath: String = "",
        val localUriStr: String = "",
        var displayName: String = "图片预览"
    )

    private sealed class GalleryPageState {
        object Loading : GalleryPageState()
        data class Ready(
            val bitmap: android.graphics.Bitmap,
            val resolvedName: String,
            val byteSize: Long,
            val tempFile: File?,
            val etag: String = ""
        ) : GalleryPageState()
        data class Error(val message: String, val goneOrForbidden: Boolean = false) : GalleryPageState()
    }

    private data class ShareFileSnapshot(
        val fileName: String,
        val remotePath: String,
        val localUriStr: String,
        val loadedBytes: ByteArray?,
        val loadedTruncated: Boolean,
        val tempFile: File? = null,
        val knownByteSize: Long = -1L
    )

    private lateinit var binding: ActivityFilePreviewBinding
    private lateinit var markwon: Markwon
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)

    private var boundHostId: String = ""
    private var boundEpoch: Long = 0L
    private var remotePath: String = ""
    private var localUriStr: String = ""
    private var fileName: String = "文件"
    private var forceImage: Boolean = false
    private var allowQuote: Boolean = false
    private var knownMtimeMs: Long = -1L
    private var knownSizeBytes: Long = -1L
    private var currentEtag: String = ""
    private var imageBaseMeta: String = ""
    private var rawText: String = ""
    private var loadedBytes: ByteArray? = null
    private var loadedTruncated: Boolean = false
    private var isSharing: Boolean = false
    private var isMarkdownFile: Boolean = false
    private var showMarkdownRendered: Boolean = true
    private var highlightedCache: CharSequence? = null

    // Dynamic UI controls (48dp toolbar refresh, SWR update banner, 403/404 gone card)
    private var btnPreviewRefresh: ImageButton? = null
    private var swrUpdateBanner: LinearLayout? = null
    private var goneStateOverlay: LinearLayout? = null
    private var pendingSwrApplyAction: (() -> Unit)? = null

    // Rich media (audio / video / PDF) preview state
    private var mediaPreviewTempFile: File? = null
    private var mediaPreviewByteSize: Long = -1L
    private var audioPlayer: MediaPlayer? = null
    private var audioDataSource: MediaDataSource? = null
    private var audioProgressJob: Job? = null
    private var audioUserSeeking: Boolean = false
    private var pdfPfd: ParcelFileDescriptor? = null
    private var pdfRenderer: PdfRenderer? = null
    private val pdfMutex = Mutex()
    private val pdfPageBitmaps = Collections.synchronizedMap(object : LinkedHashMap<Int, Bitmap>(6, 0.75f, true) {
        override fun removeEldestEntry(eldest: MutableMap.MutableEntry<Int, Bitmap>?): Boolean {
            return size > 6
        }
    })

    // Strictly closed-allowlist image gallery (never scans directories or MediaStore).
    private var galleryItems: List<GalleryItem> = emptyList()
    private var currentGalleryIndex: Int = 0
    private var initialGalleryIndex: Int = -1
    private var initialGalleryRemotePath: String = ""
    private var galleryAdapter: ImageGalleryAdapter? = null
    private val galleryStates = HashMap<Int, GalleryPageState>()
    private val galleryLoadJobs = HashMap<Int, Job>()
    private var loadFileJob: Job? = null
    private var swrValidateJob: Job? = null
    private val previewTempFiles = Collections.synchronizedSet(LinkedHashSet<File>())

    private fun currentHostTag(): HostTag = HostTag(boundHostId, boundEpoch)

    private fun createTrackedEphemeralTempFile(suffix: String): File {
        val safeSuffix = suffix.filter { it.isLetterOrDigit() }.lowercase(Locale.ROOT).ifBlank { "tmp" }
        val file = AgyChatApp.instance.localContentCache.createEphemeralTempFile(cacheDir, ".$safeSuffix")
        previewTempFiles.add(file)
        return file
    }

    private fun deleteTempFileAsync(file: File?) {
        if (file == null) return
        previewTempFiles.remove(file)
        previewCleanupScope.launch {
            runCatching { file.delete() }
        }
    }

    private fun cleanupActiveMediaResources() {
        audioProgressJob?.cancel()
        audioProgressJob = null
        runCatching {
            audioPlayer?.let { mp ->
                if (mp.isPlaying) mp.stop()
                mp.release()
            }
        }
        audioPlayer = null
        runCatching { audioDataSource?.close() }
        audioDataSource = null
        runCatching {
            binding.videoPreviewView.setMediaController(null)
            binding.videoPreviewView.stopPlayback()
        }
        val rendererToClose = pdfRenderer
        val pfdToClose = pdfPfd
        pdfRenderer = null
        pdfPfd = null
        runCatching { binding.rvPdfPages.adapter = null }
        synchronized(pdfPageBitmaps) {
            pdfPageBitmaps.clear()
        }
        val oldTemp = mediaPreviewTempFile
        mediaPreviewTempFile = null
        mediaPreviewByteSize = -1L
        if (rendererToClose != null || pfdToClose != null || oldTemp != null) {
            if (oldTemp != null) previewTempFiles.remove(oldTemp)
            previewCleanupScope.launch {
                pdfMutex.withLock {
                    runCatching { rendererToClose?.close() }
                    runCatching { pfdToClose?.close() }
                }
                oldTemp?.let { runCatching { it.delete() } }
            }
        }
    }

    private fun hasRemoteSource(): Boolean =
        remotePath.isNotBlank() || galleryItems.any { it.remotePath.isNotBlank() }

    private val hostSwitchListener = object : HostSwitchListener {
        override fun onHostSwitched(newHostId: String, newEpoch: Long) {
            if (hasRemoteSource() && !isFinishing && !isDestroyed) {
                finish()
            }
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val app = AgyChatApp.instance
        remotePath = intent.getStringExtra(EXTRA_REMOTE_PATH).orEmpty()
        localUriStr = intent.getStringExtra(EXTRA_LOCAL_URI).orEmpty()
        forceImage = intent.getBooleanExtra(EXTRA_FORCE_IMAGE, false)
        allowQuote = intent.getBooleanExtra(EXTRA_ALLOW_QUOTE, false)
        knownMtimeMs = intent.getLongExtra(EXTRA_KNOWN_MTIME_MS, -1L)
        knownSizeBytes = intent.getLongExtra(EXTRA_KNOWN_SIZE_BYTES, -1L)
        initScopedGalleryFromIntent(savedInstanceState)
        if (hasRemoteSource()) {
            boundHostId = intent.getStringExtra(EXTRA_HOST_ID).orEmpty().ifBlank { app.getActiveHostId() }
            boundEpoch = app.currentHostEpoch()
            if (boundHostId.isNotBlank() && boundHostId != app.getActiveHostId()) {
                finish()
                return
            }
            app.addHostSwitchListener(hostSwitchListener)
        }

        WindowCompat.setDecorFitsSystemWindows(window, false)
        ThemeHelper.applySystemBars(this)
        ThemeHelper.applyScreenSecurity(this)
        binding = ActivityFilePreviewBinding.inflate(layoutInflater)
        setContentView(binding.root)
        installDynamicCacheUiControls()

        val baseTop = binding.appBarPreview.paddingTop
        ViewCompat.setOnApplyWindowInsetsListener(binding.rootPreview) { _, insets ->
            val topBars = insets.getInsets(
                WindowInsetsCompat.Type.statusBars() or WindowInsetsCompat.Type.displayCutout()
            )
            val navBars = insets.getInsets(WindowInsetsCompat.Type.navigationBars())
            binding.appBarPreview.setPadding(
                binding.appBarPreview.paddingLeft,
                baseTop + topBars.top,
                binding.appBarPreview.paddingRight,
                binding.appBarPreview.paddingBottom
            )
            binding.rootPreview.setPadding(
                binding.rootPreview.paddingLeft,
                binding.rootPreview.paddingTop,
                binding.rootPreview.paddingRight,
                navBars.bottom
            )
            WindowInsetsCompat.CONSUMED
        }
        ViewCompat.requestApplyInsets(binding.rootPreview)

        fileName = intent.getStringExtra(EXTRA_FILE_NAME).orEmpty().ifBlank {
            remotePath.substringBefore('#').substringAfterLast('/').substringAfterLast('\\')
                .ifBlank { if (forceImage) "图片预览" else "文件" }
        }
        isMarkdownFile = CodeHighlighter.isMarkdown(fileName)

        binding.tvPreviewTitle.text = fileName
        binding.btnPreviewBack.setOnClickListener { finish() }
        binding.btnPreviewCopy.setOnClickListener { copyFullText() }
        binding.btnPreviewDownload.visibility = if (remotePath.isNotBlank()) View.VISIBLE else View.GONE
        binding.btnPreviewDownload.setOnClickListener { saveRemoteFileToDownloads() }
        binding.btnPreviewShare.setOnClickListener { shareCurrentFile() }
        binding.btnPreviewMore.setOnClickListener { showPreviewMoreMenu() }
        binding.btnPreviewRetry.setOnClickListener { loadFileContent(forceRefresh = true) }
        binding.btnToggleMode.setOnClickListener {
            showMarkdownRendered = !showMarkdownRendered
            renderTextContent()
        }

        markwon = Markwon.builder(this)
            .usePlugin(StrikethroughPlugin.create())
            .usePlugin(object : AbstractMarkwonPlugin() {
                override fun configureConfiguration(builder: MarkwonConfiguration.Builder) {
                    builder.linkResolver { view, link ->
                        val trimmed = link.trim()
                        if (trimmed.startsWith("file://", ignoreCase = true) ||
                            Regex("^[A-Za-z]:[/\\\\].+").matches(trimmed) ||
                            (trimmed.startsWith("/") && !trimmed.startsWith("//"))
                        ) {
                            val nextName = trimmed.substringBefore('#').substringAfterLast('/').substringAfterLast('\\')
                            if (CodeHighlighter.isInAppPreviewable(nextName)) {
                                startActivity(Intent(view.context, FilePreviewActivity::class.java).apply {
                                    putExtra(EXTRA_HOST_ID, boundHostId)
                                    putExtra(EXTRA_REMOTE_PATH, trimmed)
                                    putExtra(EXTRA_FILE_NAME, nextName)
                                })
                                return@linkResolver
                            }
                        }
                        val parsed = runCatching { Uri.parse(trimmed) }.getOrNull()
                        val scheme = parsed?.scheme?.lowercase().orEmpty()
                        if (scheme != "http" && scheme != "https" && scheme != "mailto") {
                            Toast.makeText(view.context, "已拦截不支持的链接协议: $scheme", Toast.LENGTH_SHORT).show()
                            return@linkResolver
                        }
                        runCatching {
                            view.context.startActivity(Intent(Intent.ACTION_VIEW, parsed))
                        }.onFailure {
                            Toast.makeText(view.context, "无法打开链接: ${it.message}", Toast.LENGTH_SHORT).show()
                        }
                    }
                }
            })
            .build()

        if (galleryItems.size > 1) {
            setupMultiImageGallery()
        } else {
            loadFileContent(forceRefresh = false)
        }
    }

    override fun onResume() {
        super.onResume()
        ThemeHelper.applyScreenSecurity(this)
    }

    private fun installDynamicCacheUiControls() {
        val dp = resources.displayMetrics.density
        fun px(v: Int): Int = (v * dp).toInt()
        val night = ThemeHelper.isNightMode(this)

        // 1. Toolbar 40x48dp manual force-refresh button (zero bare emoji, WCAG AA dual-theme).
        val borderlessRipple = TypedValue().also {
            theme.resolveAttribute(android.R.attr.selectableItemBackgroundBorderless, it, true)
        }.resourceId
        val refreshBtn = ImageButton(this).apply {
            setImageResource(R.drawable.ic_refresh)
            setColorFilter(ContextCompat.getColor(this@FilePreviewActivity, R.color.icon_secondary))
            scaleType = ImageView.ScaleType.CENTER_INSIDE
            contentDescription = "重新获取最新版本"
            if (borderlessRipple != 0) setBackgroundResource(borderlessRipple)
            setPadding(px(9), px(13), px(9), px(13))
            visibility = View.GONE
            setOnClickListener { onManualForceRefresh() }
        }
        val insertIdx = binding.appBarPreview.indexOfChild(binding.btnPreviewDownload)
            .takeIf { it >= 0 } ?: binding.appBarPreview.childCount
        binding.appBarPreview.addView(
            refreshBtn,
            insertIdx,
            LinearLayout.LayoutParams(px(40), px(48))
        )
        btnPreviewRefresh = refreshBtn
        updateTopBarRefreshVisibility()

        // 2. SWR non-blocking update banner directly below appBarPreview (never steals scroll pos).
        val bannerBgColor = Color.parseColor(if (night) "#172554" else "#EFF6FF")
        val bannerBorderColor = Color.parseColor(if (night) "#1E3A8A" else "#BFDBFE")
        val bannerFgColor = Color.parseColor(if (night) "#93C5FD" else "#1D4ED8")
        val bannerDrawable = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            setColor(bannerBgColor)
            setStroke(px(1).coerceAtLeast(1), bannerBorderColor)
        }
        val banner = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = px(44)
            background = bannerDrawable
            setPadding(px(12), px(2), px(4), px(2))
            visibility = View.GONE
        }
        val ivBannerIcon = ImageView(this).apply {
            setImageResource(R.drawable.ic_refresh)
            setColorFilter(bannerFgColor)
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        val tvBannerMsg = TextView(this).apply {
            text = "文件已更新"
            textSize = 12.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(bannerFgColor)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val btnApplyRefresh = TextView(this).apply {
            text = "点击刷新"
            textSize = 12f
            setTypeface(null, Typeface.BOLD)
            setTextColor(Color.WHITE)
            gravity = Gravity.CENTER
            maxLines = 1
            minimumHeight = px(44)
            val pillFill = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 999f * dp
                setColor(Color.parseColor("#2563EB"))
            }
            val pillMask = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 999f * dp
                setColor(Color.WHITE)
            }
            val ripple = RippleDrawable(ColorStateList.valueOf(0x33FFFFFF), pillFill, pillMask)
            background = InsetDrawable(ripple, 0, px(7), 0, px(7))
            // Restore padding AFTER setting InsetDrawable background!
            setPadding(px(12), px(6), px(12), px(6))
            isClickable = true
            isFocusable = true
            setOnClickListener {
                val action = pendingSwrApplyAction
                hideSwrUpdateBanner()
                action?.invoke()
            }
        }
        val btnDismissBanner = TextView(this).apply {
            text = "✕\uFE0E"
            textSize = 13.5f
            setTextColor(bannerFgColor)
            gravity = Gravity.CENTER
            contentDescription = "忽略本次更新提示"
            if (borderlessRipple != 0) setBackgroundResource(borderlessRipple)
            isClickable = true
            isFocusable = true
            setOnClickListener { hideSwrUpdateBanner() }
        }
        banner.addView(ivBannerIcon, LinearLayout.LayoutParams(px(15), px(15)).apply {
            marginEnd = px(6)
        })
        banner.addView(tvBannerMsg, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
            marginEnd = px(8)
        })
        banner.addView(btnApplyRefresh, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        banner.addView(btnDismissBanner, LinearLayout.LayoutParams(px(44), px(44)))
        binding.rootPreview.addView(
            banner,
            1,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        swrUpdateBanner = banner

        // 3. 403/404 Gone-or-Forbidden state overlay inside Body FrameLayout (hides stale preview).
        val bodyFrame = binding.viewPreviewLoading.parent as? FrameLayout
        if (bodyFrame != null) {
            val goneWrap = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                gravity = Gravity.CENTER
                setBackgroundColor(ContextCompat.getColor(this@FilePreviewActivity, R.color.bg_root))
                setPadding(px(28), px(24), px(28), px(24))
                visibility = View.GONE
            }
            val ivWarn = ImageView(this).apply {
                setImageResource(R.drawable.ic_fed_warn)
                setColorFilter(Color.parseColor(if (night) "#FBBF24" else "#D97706"))
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            }
            val tvTitle = TextView(this).apply {
                text = "远端文件已失效或无权限"
                textSize = 15.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(ContextCompat.getColor(this@FilePreviewActivity, R.color.text_primary))
                gravity = Gravity.CENTER
                setPadding(0, px(12), 0, px(6))
            }
            val tvSub = TextView(this).apply {
                text = "已自动清理本机加密缓存，请确认电脑端文件是否存在或权限是否变更"
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(this@FilePreviewActivity, R.color.text_secondary))
                gravity = Gravity.CENTER
                setLineSpacing(0f, 1.35f)
            }
            val outlineColor = ContextCompat.getColor(this, R.color.text_secondary)
            val outlineBg = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 10f * dp
                setColor(Color.TRANSPARENT)
                setStroke(px(1).coerceAtLeast(1), ContextCompat.getColor(this@FilePreviewActivity, R.color.border_subtle))
            }
            val outlineMask = GradientDrawable().apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = 10f * dp
                setColor(Color.WHITE)
            }
            val btnBack = TextView(this).apply {
                text = "返回上一页"
                textSize = 13.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(outlineColor)
                gravity = Gravity.CENTER
                minimumHeight = px(48)
                background = RippleDrawable(
                    ColorStateList.valueOf(Color.argb(32, Color.red(outlineColor), Color.green(outlineColor), Color.blue(outlineColor))),
                    outlineBg,
                    outlineMask
                )
                setPadding(px(24), px(10), px(24), px(10))
                isClickable = true
                isFocusable = true
                setOnClickListener { finish() }
            }
            goneWrap.addView(ivWarn, LinearLayout.LayoutParams(px(32), px(32)))
            goneWrap.addView(tvTitle)
            goneWrap.addView(tvSub)
            goneWrap.addView(
                btnBack,
                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = px(18)
                }
            )
            bodyFrame.addView(
                goneWrap,
                FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT)
            )
            goneStateOverlay = goneWrap
        }
    }

    private fun updateTopBarRefreshVisibility() {
        val btn = btnPreviewRefresh ?: return
        if (goneStateOverlay?.visibility == View.VISIBLE) {
            btn.visibility = View.GONE
            return
        }
        val hasRemote = if (galleryItems.size > 1) remotePath.isNotBlank() else hasRemoteSource()
        val isTextOrMarkdownWithActions = binding.btnPreviewCopy.visibility == View.VISIBLE ||
            binding.btnToggleMode.visibility == View.VISIBLE
        val screenWidthDp = resources.configuration.screenWidthDp.takeIf { it > 0 }
            ?: (resources.displayMetrics.widthPixels / resources.displayMetrics.density).toInt()
        val show = FilePreviewCacheLogic.shouldShowTopBarRefreshButton(
            screenWidthDp = screenWidthDp,
            hasRemotePath = hasRemote,
            isTextOrMarkdownWithActions = isTextOrMarkdownWithActions
        )
        btn.visibility = if (show) View.VISIBLE else View.GONE
    }

    private fun showSwrUpdateBanner(onApply: () -> Unit) {
        if (isFinishing || isDestroyed) return
        pendingSwrApplyAction = onApply
        swrUpdateBanner?.visibility = View.VISIBLE
    }

    private fun hideSwrUpdateBanner() {
        pendingSwrApplyAction = null
        swrUpdateBanner?.visibility = View.GONE
    }

    private fun showGoneOrForbiddenState() {
        if (isFinishing || isDestroyed) return
        swrValidateJob?.cancel()
        loadFileJob?.cancel()
        hideSwrUpdateBanner()
        cleanupActiveMediaResources()
        loadedBytes = null
        loadedTruncated = false
        rawText = ""
        highlightedCache = null
        currentEtag = ""

        binding.viewPreviewLoading.visibility = View.GONE
        binding.scrollMarkdown.visibility = View.GONE
        binding.scrollCodeVertical.visibility = View.GONE
        binding.imagePreviewContainer.visibility = View.GONE
        binding.audioPreviewContainer.visibility = View.GONE
        binding.videoPreviewContainer.visibility = View.GONE
        binding.pdfPreviewContainer.visibility = View.GONE
        binding.btnPreviewCopy.visibility = View.GONE
        binding.btnPreviewDownload.visibility = View.GONE
        binding.btnPreviewShare.visibility = View.GONE
        binding.btnToggleMode.visibility = View.GONE
        btnPreviewRefresh?.visibility = View.GONE
        binding.tvPreviewMeta.text = "文件不可访问"
        goneStateOverlay?.visibility = View.VISIBLE
    }

    private fun onManualForceRefresh() {
        if (isFinishing || isDestroyed) return
        if (galleryItems.size > 1) {
            hideSwrUpdateBanner()
            ensureGalleryPageLoaded(
                index = currentGalleryIndex,
                forceRetry = true,
                notifyLoading = false,
                forceRefresh = true
            )
            return
        }
        if (remotePath.isBlank()) return
        hideSwrUpdateBanner()
        loadFileContent(forceRefresh = true)
    }

    override fun onSaveInstanceState(outState: Bundle) {
        super.onSaveInstanceState(outState)
        if (galleryItems.size > 1) {
            outState.putInt(STATE_GALLERY_INDEX, currentGalleryIndex)
        }
    }

    override fun onStart() {
        super.onStart()
        if (hasRemoteSource()) {
            val app = AgyChatApp.instance
            if (app.getActiveHostId() != boundHostId || app.currentHostEpoch() != boundEpoch) {
                finish()
            }
        }
    }

    override fun onPause() {
        super.onPause()
        runCatching {
            if (audioPlayer?.isPlaying == true) {
                audioPlayer?.pause()
                binding.btnAudioPlayPause.text = "播放"
            }
        }
        runCatching {
            if (binding.videoPreviewView.isPlaying) {
                binding.videoPreviewView.pause()
            }
        }
    }

    override fun onDestroy() {
        swrValidateJob?.cancel()
        loadFileJob?.cancel()
        audioProgressJob?.cancel()
        audioProgressJob = null
        runCatching {
            audioPlayer?.let { mp ->
                if (mp.isPlaying) mp.stop()
                mp.release()
            }
        }
        audioPlayer = null
        runCatching { audioDataSource?.close() }
        audioDataSource = null
        runCatching {
            binding.videoPreviewView.setMediaController(null)
            binding.videoPreviewView.stopPlayback()
        }
        val rendererToClose = pdfRenderer
        val pfdToClose = pdfPfd
        pdfRenderer = null
        pdfPfd = null
        runCatching { binding.rvPdfPages.adapter = null }
        synchronized(pdfPageBitmaps) {
            pdfPageBitmaps.clear()
        }
        galleryLoadJobs.values.forEach { it.cancel() }
        galleryLoadJobs.clear()
        galleryStates.clear()
        val filesToDelete = synchronized(previewTempFiles) {
            val copy = previewTempFiles.toList()
            previewTempFiles.clear()
            copy
        }
        AgyChatApp.instance.removeHostSwitchListener(hostSwitchListener)
        scope.cancel()
        if (rendererToClose != null || pfdToClose != null || filesToDelete.isNotEmpty()) {
            previewCleanupScope.launch {
                pdfMutex.withLock {
                    runCatching { rendererToClose?.close() }
                    runCatching { pfdToClose?.close() }
                }
                filesToDelete.forEach { f -> runCatching { f.delete() } }
            }
        }
        super.onDestroy()
    }

    private fun extractDisplayNameFromPath(path: String): String {
        return path.substringBefore('#')
            .substringAfterLast('/')
            .substringAfterLast('\\')
            .trim()
            .ifBlank { "图片预览" }
    }

    private fun isAllowedLocalGalleryUri(uriStr: String): Boolean {
        val parsed = runCatching { Uri.parse(uriStr) }.getOrNull() ?: return false
        val scheme = parsed.scheme?.lowercase(Locale.ROOT).orEmpty()
        if (scheme == "content") {
            return !parsed.authority.isNullOrBlank()
        }
        if (scheme == "file") {
            if (!parsed.authority.isNullOrEmpty()) return false
            val path = parsed.path?.takeIf { it.isNotBlank() } ?: return false
            val targetFile = File(path)
            val targetCanon = runCatching { targetFile.canonicalPath }.getOrNull() ?: return false
            if (!File(targetCanon).isFile) return false
            val allowedRoots = listOfNotNull(
                runCatching { cacheDir.canonicalPath }.getOrNull(),
                runCatching { filesDir.canonicalPath }.getOrNull(),
                runCatching { getExternalFilesDir(null)?.canonicalPath }.getOrNull()
            )
            return allowedRoots.any { root -> targetCanon.startsWith(root + File.separator) }
        }
        return false
    }

    /**
     * Builds a strictly closed-allowlist image gallery ONLY from explicit Intent extras passed
     * for the current message or composer attachment strip. Never scans directories or MediaStore.
     */
    private fun initScopedGalleryFromIntent(savedInstanceState: Bundle?) {
        val remoteList = intent.getStringArrayListExtra(EXTRA_GALLERY_REMOTE_PATHS).orEmpty()
        val localList = intent.getStringArrayListExtra(EXTRA_GALLERY_LOCAL_URIS).orEmpty()
        if (remoteList.isNotEmpty() && localList.isNotEmpty()) {
            // Never mix remote and local sources in a single gallery.
            return
        }
        val built = mutableListOf<GalleryItem>()
        if (remoteList.isNotEmpty()) {
            val seen = LinkedHashSet<String>()
            for (raw in remoteList) {
                val p = raw.orEmpty().trim()
                if (p.isEmpty() || !seen.add(p)) continue
                val name = extractDisplayNameFromPath(p)
                if (!forceImage && !CodeHighlighter.isImage(name)) continue
                built.add(GalleryItem(remotePath = p, displayName = name))
                if (built.size >= MAX_GALLERY_ITEMS) break
            }
        } else if (localList.isNotEmpty()) {
            val seen = LinkedHashSet<String>()
            for (raw in localList) {
                val u = raw.orEmpty().trim()
                if (u.isEmpty() || !seen.add(u) || !isAllowedLocalGalleryUri(u)) continue
                built.add(GalleryItem(localUriStr = u, displayName = "图片预览"))
                if (built.size >= MAX_GALLERY_ITEMS) break
            }
        }
        if (built.size <= 1) {
            galleryItems = emptyList()
            return
        }

        galleryItems = built
        val intentInitialRemotePath = remotePath
        val restoredIdx = savedInstanceState?.getInt(STATE_GALLERY_INDEX, -1) ?: -1
        val explicitIdx = intent.getIntExtra(EXTRA_GALLERY_INDEX, -1)
        val explicitMatchesTarget = explicitIdx in built.indices && (
            (intentInitialRemotePath.isNotBlank() && built[explicitIdx].remotePath == intentInitialRemotePath) ||
                (localUriStr.isNotBlank() && built[explicitIdx].localUriStr == localUriStr) ||
                (intentInitialRemotePath.isBlank() && localUriStr.isBlank())
            )
        val initialIdx = when {
            explicitMatchesTarget -> explicitIdx
            intentInitialRemotePath.isNotBlank() -> built.indexOfFirst { it.remotePath == intentInitialRemotePath }
                .takeIf { it >= 0 } ?: explicitIdx.coerceIn(0, built.lastIndex)
            localUriStr.isNotBlank() -> built.indexOfFirst { it.localUriStr == localUriStr }
                .takeIf { it >= 0 } ?: explicitIdx.coerceIn(0, built.lastIndex)
            explicitIdx in built.indices -> explicitIdx
            else -> 0
        }
        initialGalleryIndex = initialIdx
        initialGalleryRemotePath = intentInitialRemotePath.ifBlank { built[initialIdx].remotePath }
        currentGalleryIndex = if (restoredIdx in built.indices) restoredIdx else initialIdx
        val active = built[currentGalleryIndex]
        remotePath = active.remotePath
        localUriStr = active.localUriStr
        forceImage = true
    }

    private fun safeNotifyGalleryItemChanged(index: Int) {
        if (isFinishing || isDestroyed || index !in galleryItems.indices) return
        val rv = binding.rvImagePager
        if (rv.isComputingLayout || rv.scrollState != RecyclerView.SCROLL_STATE_IDLE) {
            rv.post {
                if (!isFinishing && !isDestroyed && index in galleryItems.indices) {
                    galleryAdapter?.notifyItemChanged(index)
                }
            }
        } else {
            galleryAdapter?.notifyItemChanged(index)
        }
    }

    private fun resetOffscreenGalleryZoom(activeIndex: Int) {
        for (i in 0 until binding.rvImagePager.childCount) {
            val child = binding.rvImagePager.getChildAt(i)
            val vh = binding.rvImagePager.getChildViewHolder(child) as? ImageGalleryAdapter.PageVH ?: continue
            if (vh.bindingAdapterPosition != activeIndex) {
                vh.zoomView.resetZoom()
            }
        }
    }

    private fun setupMultiImageGallery() {
        binding.viewPreviewLoading.visibility = View.GONE
        binding.btnPreviewCopy.visibility = View.GONE
        binding.btnToggleMode.visibility = View.GONE
        binding.ivPreviewImage.visibility = View.GONE
        binding.imagePreviewContainer.visibility = View.VISIBLE
        binding.rvImagePager.visibility = View.VISIBLE
        binding.tvImageIndexBadge.visibility = View.VISIBLE

        val lm = LinearLayoutManager(this, LinearLayoutManager.HORIZONTAL, false)
        binding.rvImagePager.layoutManager = lm
        val snapHelper = PagerSnapHelper()
        snapHelper.attachToRecyclerView(binding.rvImagePager)

        val adapter = ImageGalleryAdapter(
            items = galleryItems,
            stateProvider = { idx -> galleryStates[idx] ?: GalleryPageState.Loading },
            onEnsureLoad = { idx -> ensureGalleryPageLoaded(idx, notifyLoading = false) },
            onRetry = { idx -> ensureGalleryPageLoaded(idx, forceRetry = true, notifyLoading = true) },
            onScaleChanged = { idx, scale ->
                if (idx == currentGalleryIndex) {
                    updateGalleryHeaderMeta(idx, scale)
                }
            }
        )
        galleryAdapter = adapter
        binding.rvImagePager.adapter = adapter
        binding.rvImagePager.addOnScrollListener(object : RecyclerView.OnScrollListener() {
            override fun onScrollStateChanged(rv: RecyclerView, newState: Int) {
                if (newState == RecyclerView.SCROLL_STATE_IDLE) {
                    val snapped = snapHelper.findSnapView(lm)?.let { lm.getPosition(it) } ?: currentGalleryIndex
                    if (snapped in galleryItems.indices) {
                        if (snapped != currentGalleryIndex) {
                            onGalleryPageSelected(snapped)
                        }
                        resetOffscreenGalleryZoom(snapped)
                    }
                }
            }

            override fun onScrolled(rv: RecyclerView, dx: Int, dy: Int) {
                if (dx == 0) return
                val snapped = snapHelper.findSnapView(lm)?.let { lm.getPosition(it) } ?: return
                if (snapped in galleryItems.indices && snapped != currentGalleryIndex) {
                    onGalleryPageSelected(snapped)
                }
            }
        })

        binding.rvImagePager.scrollToPosition(currentGalleryIndex)
        onGalleryPageSelected(currentGalleryIndex)
    }

    private fun onGalleryPageSelected(index: Int) {
        if (index !in galleryItems.indices) return
        currentGalleryIndex = index
        val item = galleryItems[index]
        remotePath = item.remotePath
        localUriStr = item.localUriStr
        fileName = item.displayName
        isMarkdownFile = false

        loadedBytes = null
        loadedTruncated = false
        hideSwrUpdateBanner()

        binding.tvPreviewTitle.text = fileName
        binding.btnPreviewDownload.visibility = if (remotePath.isNotBlank()) View.VISIBLE else View.GONE
        updateTopBarRefreshVisibility()
        binding.tvImageIndexBadge.text = "${index + 1} / ${galleryItems.size}"
        updateGalleryHeaderMeta(index, 1f)

        ensureGalleryPageLoaded(index, notifyLoading = false)
        if (index + 1 in galleryItems.indices) ensureGalleryPageLoaded(index + 1, notifyLoading = false)
        if (index - 1 in galleryItems.indices) ensureGalleryPageLoaded(index - 1, notifyLoading = false)
        evictDistantGalleryCache(index)
    }

    private fun updateGalleryHeaderMeta(index: Int, scale: Float) {
        val prefix = "${index + 1} / ${galleryItems.size}"
        when (val st = galleryStates[index]) {
            is GalleryPageState.Ready -> {
                val base = if (st.byteSize >= 0L) {
                    "$prefix · ${st.bitmap.width}×${st.bitmap.height} · ${formatSize(st.byteSize)}"
                } else {
                    "$prefix · ${st.bitmap.width}×${st.bitmap.height}"
                }
                imageBaseMeta = base
                binding.tvPreviewMeta.text = if (scale >= 1.05f) {
                    String.format(Locale.US, "%s · %.1f×", base, scale)
                } else {
                    base
                }
            }
            is GalleryPageState.Error -> {
                binding.tvPreviewMeta.text = "$prefix · 加载失败"
            }
            else -> {
                binding.tvPreviewMeta.text = "$prefix · 加载中..."
            }
        }
    }

    private fun evictDistantGalleryCache(activeIdx: Int) {
        val distantJobs = galleryLoadJobs.keys.filter { abs(it - activeIdx) > MAX_GALLERY_PREFETCH_DISTANCE }
        for (idx in distantJobs) {
            galleryLoadJobs.remove(idx)?.cancel()
            if (galleryStates[idx] is GalleryPageState.Loading) {
                galleryStates.remove(idx)
            }
        }
        val distantReady = galleryStates.entries
            .filter { it.value is GalleryPageState.Ready && abs(it.key - activeIdx) > MAX_GALLERY_PREFETCH_DISTANCE }
            .map { it.key }
        for (idx in distantReady) {
            val removed = galleryStates.remove(idx) as? GalleryPageState.Ready
            deleteTempFileAsync(removed?.tempFile)
        }
    }

    private fun ensureGalleryPageLoaded(
        index: Int,
        forceRetry: Boolean = false,
        notifyLoading: Boolean = false,
        forceRefresh: Boolean = false
    ) {
        if (index !in galleryItems.indices) return
        val existing = galleryStates[index]
        if (!forceRetry && !forceRefresh && (existing is GalleryPageState.Ready || galleryLoadJobs[index]?.isActive == true)) {
            return
        }
        galleryLoadJobs[index]?.cancel()
        val existingEtag = (existing as? GalleryPageState.Ready)?.etag.orEmpty()
        if (!forceRefresh) {
            if (existing is GalleryPageState.Ready) {
                deleteTempFileAsync(existing.tempFile)
            }
            galleryStates[index] = GalleryPageState.Loading
            if (notifyLoading) {
                safeNotifyGalleryItemChanged(index)
            }
            if (index == currentGalleryIndex) {
                updateGalleryHeaderMeta(index, 1f)
            }
        }

        val item = galleryItems[index]
        var job: Job? = null
        job = scope.launch {
            try {
                var staleHitForReval: CacheLookupResult.Hit? = null
                val ready: GalleryPageState.Ready = if (item.localUriStr.isNotBlank()) {
                    val uri = Uri.parse(item.localUriStr)
                    withContext(Dispatchers.IO) {
                        val resolvedName = if (item.displayName.isBlank() || item.displayName == "图片预览") {
                            ChatImageHelper.queryImageDisplayName(this@FilePreviewActivity, uri).ifBlank { "图片 ${index + 1}" }
                        } else {
                            item.displayName
                        }
                        val sz = ChatImageHelper.queryUriFileSize(this@FilePreviewActivity, uri)
                        val bmp = ChatImageHelper.decodeOrientedBitmapFromUri(
                            this@FilePreviewActivity,
                            uri,
                            MAX_GALLERY_IMAGE_EDGE_PX,
                            MAX_GALLERY_IMAGE_PIXELS
                        ) ?: throw IOException("无法解码该本地图片")
                        GalleryPageState.Ready(bmp, resolvedName, sz, null)
                    }
                } else {
                    if (forceRefresh && existing is GalleryPageState.Ready) {
                        // Manual force refresh for current gallery image via conditional request.
                        val fetched = withContext(Dispatchers.IO) {
                            fetchRemoteBytesIntoCache(
                                srcRemotePath = item.remotePath,
                                maxBytes = MAX_IMAGE_PREVIEW_BYTES,
                                ifNoneMatch = existingEtag.ifBlank { null },
                                persistOrig = true
                            )
                        }
                        when (fetched) {
                            is RemoteBytesFetchOutcome.NotModified -> {
                                if (index == currentGalleryIndex && !isFinishing && !isDestroyed) {
                                    Toast.makeText(this@FilePreviewActivity, "已是最新版本", Toast.LENGTH_SHORT).show()
                                }
                                return@launch
                            }
                            is RemoteBytesFetchOutcome.GoneOrForbidden -> {
                                throw RemoteGoneOrForbiddenException(fetched.httpCode, "远端图片已失效或无权限")
                            }
                            is RemoteBytesFetchOutcome.Error -> {
                                if (index == currentGalleryIndex && !isFinishing && !isDestroyed) {
                                    Toast.makeText(this@FilePreviewActivity, "刷新失败：${fetched.message}", Toast.LENGTH_SHORT).show()
                                }
                                return@launch
                            }
                            is RemoteBytesFetchOutcome.Ok -> {
                                if (fetched.truncated) {
                                    throw IOException("图片超过 12 MB，请点击右上角下载保存后查看")
                                }
                                val bmp = withContext(Dispatchers.Default) {
                                    ChatImageHelper.decodeOrientedBitmap(
                                        fetched.bytes,
                                        MAX_GALLERY_IMAGE_EDGE_PX,
                                        MAX_GALLERY_IMAGE_PIXELS
                                    )
                                } ?: throw IOException("无法解码该图片格式")
                                GalleryPageState.Ready(
                                    bitmap = bmp,
                                    resolvedName = item.displayName,
                                    byteSize = fetched.bytes.size.toLong(),
                                    tempFile = null,
                                    etag = fetched.etag
                                )
                            }
                        }
                    } else {
                        val matchesInitialKnownMeta =
                            (initialGalleryRemotePath.isNotBlank() && item.remotePath == initialGalleryRemotePath) ||
                                (initialGalleryRemotePath.isBlank() && index == initialGalleryIndex)
                        val itemKnownSize = if (matchesInitialKnownMeta) knownSizeBytes else -1L
                        val itemKnownMtime = if (matchesInitialKnownMeta) knownMtimeMs else -1L
                        val readRes = withContext(Dispatchers.IO) {
                            readRemoteBytesWithCache(
                                srcRemotePath = item.remotePath,
                                maxBytes = MAX_IMAGE_PREVIEW_BYTES,
                                category = ContentCategory.STATIC_MEDIA,
                                knownSize = itemKnownSize,
                                knownMtime = itemKnownMtime,
                                forceRefresh = forceRefresh,
                                persistOrig = true
                            )
                        }
                        if (readRes.goneOrForbidden) {
                            throw RemoteGoneOrForbiddenException(404, "远端图片已失效或无权限")
                        }
                        if (readRes.truncated) {
                            throw IOException("图片超过 12 MB，请点击右上角下载保存后查看")
                        }
                        staleHitForReval = readRes.staleHit
                        val bmp = withContext(Dispatchers.Default) {
                            ChatImageHelper.decodeOrientedBitmap(
                                readRes.bytes,
                                MAX_GALLERY_IMAGE_EDGE_PX,
                                MAX_GALLERY_IMAGE_PIXELS
                            )
                        } ?: throw IOException("无法解码该图片格式")
                        GalleryPageState.Ready(
                            bitmap = bmp,
                            resolvedName = item.displayName,
                            byteSize = readRes.bytes.size.toLong(),
                            tempFile = null,
                            etag = readRes.etag
                        )
                    }
                }

                if (isFinishing || isDestroyed || abs(index - currentGalleryIndex) > MAX_GALLERY_PREFETCH_DISTANCE) {
                    deleteTempFileAsync(ready.tempFile)
                    return@launch
                }
                if (ready.resolvedName.isNotBlank()) {
                    item.displayName = ready.resolvedName
                }
                val prev = galleryStates[index] as? GalleryPageState.Ready
                if (prev != null && prev.tempFile != ready.tempFile) {
                    deleteTempFileAsync(prev.tempFile)
                }
                galleryStates[index] = ready
                safeNotifyGalleryItemChanged(index)
                if (index == currentGalleryIndex) {
                    fileName = item.displayName
                    loadedBytes = null
                    loadedTruncated = false
                    currentEtag = ready.etag
                    binding.tvPreviewTitle.text = fileName
                    updateGalleryHeaderMeta(index, 1f)
                }
                evictDistantGalleryCache(currentGalleryIndex)

                val stale = staleHitForReval
                if (stale != null && item.remotePath.isNotBlank()) {
                    launchGalleryPageSwrRevalidate(index, item, stale)
                }
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (isFinishing || isDestroyed || t is HostSwitchingException) return@launch
                val isGone = t is RemoteGoneOrForbiddenException
                galleryStates[index] = GalleryPageState.Error(
                    message = t.message.orEmpty().ifBlank { "图片加载失败" },
                    goneOrForbidden = isGone
                )
                safeNotifyGalleryItemChanged(index)
                if (index == currentGalleryIndex) {
                    updateGalleryHeaderMeta(index, 1f)
                }
            } finally {
                if (galleryLoadJobs[index] === job) {
                    galleryLoadJobs.remove(index)
                }
            }
        }
        galleryLoadJobs[index] = job
    }

    private fun launchGalleryPageSwrRevalidate(
        index: Int,
        item: GalleryItem,
        staleHit: CacheLookupResult.Hit
    ) {
        scope.launch {
            val outcome = withContext(Dispatchers.IO) {
                fetchRemoteBytesIntoCache(
                    srcRemotePath = item.remotePath,
                    maxBytes = MAX_IMAGE_PREVIEW_BYTES,
                    ifNoneMatch = staleHit.entry.etag.ifBlank { null },
                    persistOrig = true
                )
            }
            if (isFinishing || isDestroyed) return@launch
            when (outcome) {
                is RemoteBytesFetchOutcome.NotModified,
                is RemoteBytesFetchOutcome.Error -> Unit
                is RemoteBytesFetchOutcome.GoneOrForbidden -> {
                    galleryStates[index] = GalleryPageState.Error(
                        message = "远端图片已失效或无权限（已清理本地缓存）",
                        goneOrForbidden = true
                    )
                    safeNotifyGalleryItemChanged(index)
                    if (index == currentGalleryIndex) {
                        updateGalleryHeaderMeta(index, 1f)
                    }
                }
                is RemoteBytesFetchOutcome.Ok -> {
                    if (outcome.truncated) return@launch
                    val newBmp = withContext(Dispatchers.Default) {
                        ChatImageHelper.decodeOrientedBitmap(
                            outcome.bytes,
                            MAX_GALLERY_IMAGE_EDGE_PX,
                            MAX_GALLERY_IMAGE_PIXELS
                        )
                    } ?: return@launch
                    if (isFinishing || isDestroyed) return@launch
                    val applyUpdated: () -> Unit = {
                        if (index in galleryItems.indices && galleryItems[index].remotePath == item.remotePath) {
                            galleryStates[index] = GalleryPageState.Ready(
                                bitmap = newBmp,
                                resolvedName = item.displayName,
                                byteSize = outcome.bytes.size.toLong(),
                                tempFile = null,
                                etag = outcome.etag
                            )
                            safeNotifyGalleryItemChanged(index)
                            if (index == currentGalleryIndex) {
                                currentEtag = outcome.etag
                                updateGalleryHeaderMeta(index, 1f)
                            }
                        }
                    }
                    if (index == currentGalleryIndex) {
                        showSwrUpdateBanner(applyUpdated)
                    } else {
                        applyUpdated()
                    }
                }
            }
        }
    }

    private class ImageGalleryAdapter(
        private val items: List<GalleryItem>,
        private val stateProvider: (Int) -> GalleryPageState,
        private val onEnsureLoad: (Int) -> Unit,
        private val onRetry: (Int) -> Unit,
        private val onScaleChanged: (Int, Float) -> Unit
    ) : RecyclerView.Adapter<ImageGalleryAdapter.PageVH>() {

        class PageVH(
            root: FrameLayout,
            val zoomView: ZoomableImageView,
            val progress: ProgressBar,
            val errorBox: LinearLayout,
            val tvError: TextView
        ) : RecyclerView.ViewHolder(root)

        override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): PageVH {
            val ctx = parent.context
            val dp = ctx.resources.displayMetrics.density
            val root = FrameLayout(ctx).apply {
                layoutParams = RecyclerView.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.MATCH_PARENT
                )
            }
            val zoomView = ZoomableImageView(ctx).apply {
                contentDescription = "图片预览"
            }
            val progress = ProgressBar(ctx).apply {
                isIndeterminate = true
            }
            val errorBox = LinearLayout(ctx).apply {
                orientation = LinearLayout.VERTICAL
                gravity = Gravity.CENTER
                setPadding((24 * dp).toInt(), (16 * dp).toInt(), (24 * dp).toInt(), (16 * dp).toInt())
                visibility = View.GONE
            }
            val tvError = TextView(ctx).apply {
                textSize = 13f
                gravity = Gravity.CENTER
                setTextColor(ContextCompat.getColor(ctx, R.color.text_secondary))
            }
            val tvRetry = TextView(ctx).apply {
                text = "点击重试"
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(ctx, R.color.accent_blue))
                setBackgroundResource(R.drawable.bg_pill)
                setPadding((14 * dp).toInt(), (7 * dp).toInt(), (14 * dp).toInt(), (7 * dp).toInt())
            }
            errorBox.addView(tvError)
            errorBox.addView(
                tvRetry,
                LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.WRAP_CONTENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply { topMargin = (10 * dp).toInt() }
            )

            root.addView(
                zoomView,
                FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT)
            )
            root.addView(
                progress,
                FrameLayout.LayoutParams((34 * dp).toInt(), (34 * dp).toInt(), Gravity.CENTER)
            )
            root.addView(
                errorBox,
                FrameLayout.LayoutParams(
                    ViewGroup.LayoutParams.WRAP_CONTENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT,
                    Gravity.CENTER
                )
            )
            return PageVH(root, zoomView, progress, errorBox, tvError)
        }

        override fun getItemCount(): Int = items.size

        override fun onBindViewHolder(holder: PageVH, position: Int) {
            holder.zoomView.onScaleChanged = { scale ->
                val pos = holder.bindingAdapterPosition
                if (pos != RecyclerView.NO_POSITION) {
                    onScaleChanged(pos, scale)
                }
            }
            when (val st = stateProvider(position)) {
                is GalleryPageState.Ready -> {
                    holder.progress.visibility = View.GONE
                    holder.errorBox.visibility = View.GONE
                    holder.zoomView.visibility = View.VISIBLE
                    holder.zoomView.setImageBitmap(st.bitmap)
                }
                is GalleryPageState.Error -> {
                    holder.progress.visibility = View.GONE
                    holder.zoomView.visibility = View.GONE
                    holder.zoomView.setImageDrawable(null)
                    holder.errorBox.visibility = View.VISIBLE
                    holder.tvError.text = "加载失败：${st.message}"
                    holder.errorBox.setOnClickListener {
                        val pos = holder.bindingAdapterPosition
                        if (pos != RecyclerView.NO_POSITION) onRetry(pos)
                    }
                }
                GalleryPageState.Loading -> {
                    holder.zoomView.visibility = View.GONE
                    holder.zoomView.setImageDrawable(null)
                    holder.errorBox.visibility = View.GONE
                    holder.progress.visibility = View.VISIBLE
                    onEnsureLoad(position)
                }
            }
        }

        override fun onViewRecycled(holder: PageVH) {
            holder.zoomView.resetZoom()
            holder.zoomView.setImageDrawable(null)
            super.onViewRecycled(holder)
        }
    }

    private sealed class RemoteBytesFetchOutcome {
        data class NotModified(val etag: String, val mtimeMs: Long) : RemoteBytesFetchOutcome()
        data class Ok(
            val bytes: ByteArray,
            val truncated: Boolean,
            val etag: String,
            val mtimeMs: Long,
            val noCache: Boolean
        ) : RemoteBytesFetchOutcome()
        data class GoneOrForbidden(val httpCode: Int, val message: String) : RemoteBytesFetchOutcome()
        data class Error(val message: String) : RemoteBytesFetchOutcome()
    }

    private sealed class RemoteTempFetchOutcome {
        data class NotModified(val etag: String, val mtimeMs: Long) : RemoteTempFetchOutcome()
        data class Ok(
            val file: File,
            val byteSize: Long,
            val truncated: Boolean,
            val etag: String,
            val mtimeMs: Long,
            val noCache: Boolean
        ) : RemoteTempFetchOutcome()
        data class GoneOrForbidden(val httpCode: Int, val message: String) : RemoteTempFetchOutcome()
        data class Error(val message: String) : RemoteTempFetchOutcome()
    }

    private suspend fun fetchRemoteBytesIntoCache(
        srcRemotePath: String,
        maxBytes: Int,
        ifNoneMatch: String?,
        persistOrig: Boolean
    ): RemoteBytesFetchOutcome {
        val app = AgyChatApp.instance
        val cache = app.localContentCache
        val hostTag = currentHostTag()
        val sensitive = CacheSensitivityGuard.isSensitivePath(srcRemotePath)
        val writeGuard = cache.captureWriteGuard(hostTag)
        val parentJob = currentCoroutineContext()[Job]
        val activeCallRef = AtomicReference<okhttp3.Call?>(null)
        val cancelHandle = parentJob?.invokeOnCompletion {
            activeCallRef.get()?.cancel()
        }
        return try {
            val baos = ByteArrayOutputStream()
            val res = app.api.fetchFileConditional(
                remotePath = srcRemotePath,
                hostTag = hostTag,
                output = baos,
                ifNoneMatch = ifNoneMatch,
                thumbPx = 0,
                maxBytes = maxBytes.toLong(),
                onCallCreated = { call ->
                    activeCallRef.set(call)
                    if (parentJob?.isActive == false) {
                        call.cancel()
                    }
                }
            )
            currentCoroutineContext().ensureActive()
            when (res) {
                is ConditionalFileResult.NotModified -> {
                    cache.markVerifiedNotModified(
                        hostTag = hostTag,
                        remotePath = srcRemotePath,
                        variant = CacheVariant.ORIG,
                        newRemoteMtimeMs = res.mtimeMs,
                        newEtag = res.etag
                    )
                    RemoteBytesFetchOutcome.NotModified(res.etag, res.mtimeMs)
                }
                is ConditionalFileResult.GoneOrForbidden -> {
                    cache.evictOnGoneOrForbidden(hostTag, srcRemotePath)
                    ChatImageHelper.clearPathThumbnails(hostTag.hostId, srcRemotePath)
                    RemoteBytesFetchOutcome.GoneOrForbidden(res.httpCode, res.message)
                }
                is ConditionalFileResult.Error -> {
                    RemoteBytesFetchOutcome.Error(res.message.ifBlank { "网络异常" })
                }
                is ConditionalFileResult.Ok -> {
                    val bytes = baos.toByteArray()
                    if (FilePreviewCacheLogic.shouldEvictStaleCacheOnOk(
                            noCache = res.noCache,
                            isSensitive = sensitive,
                            truncated = res.truncated
                        )
                    ) {
                        cache.evictAllVariants(hostTag, srcRemotePath)
                        ChatImageHelper.clearPathThumbnails(hostTag.hostId, srcRemotePath)
                    } else if (persistOrig && FilePreviewCacheLogic.shouldPersistOrig(
                            truncated = res.truncated,
                            noCache = res.noCache,
                            contentLength = res.contentLength,
                            writtenBytes = res.writtenBytes
                        )
                    ) {
                        cache.putBytes(
                            hostTag = hostTag,
                            remotePath = srcRemotePath,
                            bytes = bytes,
                            variant = CacheVariant.ORIG,
                            etag = res.etag,
                            remoteMtimeMs = res.mtimeMs.coerceAtLeast(0L),
                            contentType = res.contentType,
                            truncated = false,
                            expectedContentLength = res.contentLength,
                            noCacheHeader = false,
                            writeGuard = writeGuard
                        )
                    }
                    RemoteBytesFetchOutcome.Ok(
                        bytes = bytes,
                        truncated = res.truncated,
                        etag = res.etag,
                        mtimeMs = res.mtimeMs,
                        noCache = res.noCache
                    )
                }
            }
        } finally {
            cancelHandle?.dispose()
        }
    }

    private suspend fun fetchRemoteToEphemeralAndCache(
        srcRemotePath: String,
        maxBytes: Int,
        suffix: String,
        ifNoneMatch: String?
    ): RemoteTempFetchOutcome {
        val app = AgyChatApp.instance
        val cache = app.localContentCache
        val hostTag = currentHostTag()
        val sensitive = CacheSensitivityGuard.isSensitivePath(srcRemotePath)
        val writeGuard = cache.captureWriteGuard(hostTag)
        val tmpFile = createTrackedEphemeralTempFile(suffix)
        val parentJob = currentCoroutineContext()[Job]
        val activeCallRef = AtomicReference<okhttp3.Call?>(null)
        val cancelHandle = parentJob?.invokeOnCompletion {
            activeCallRef.get()?.cancel()
        }
        try {
            val res = FileOutputStream(tmpFile).use { fos ->
                app.api.fetchFileConditional(
                    remotePath = srcRemotePath,
                    hostTag = hostTag,
                    output = fos,
                    ifNoneMatch = ifNoneMatch,
                    thumbPx = 0,
                    maxBytes = maxBytes.toLong(),
                    onCallCreated = { call ->
                        activeCallRef.set(call)
                        if (parentJob?.isActive == false) {
                            call.cancel()
                        }
                    }
                )
            }
            currentCoroutineContext().ensureActive()
            return when (res) {
                is ConditionalFileResult.NotModified -> {
                    deleteTempFileAsync(tmpFile)
                    cache.markVerifiedNotModified(
                        hostTag = hostTag,
                        remotePath = srcRemotePath,
                        variant = CacheVariant.ORIG,
                        newRemoteMtimeMs = res.mtimeMs,
                        newEtag = res.etag
                    )
                    RemoteTempFetchOutcome.NotModified(res.etag, res.mtimeMs)
                }
                is ConditionalFileResult.GoneOrForbidden -> {
                    deleteTempFileAsync(tmpFile)
                    cache.evictOnGoneOrForbidden(hostTag, srcRemotePath)
                    ChatImageHelper.clearPathThumbnails(hostTag.hostId, srcRemotePath)
                    RemoteTempFetchOutcome.GoneOrForbidden(res.httpCode, res.message)
                }
                is ConditionalFileResult.Error -> {
                    deleteTempFileAsync(tmpFile)
                    RemoteTempFetchOutcome.Error(res.message.ifBlank { "网络异常" })
                }
                is ConditionalFileResult.Ok -> {
                    if (FilePreviewCacheLogic.shouldEvictStaleCacheOnOk(
                            noCache = res.noCache,
                            isSensitive = sensitive,
                            truncated = res.truncated
                        )
                    ) {
                        cache.evictAllVariants(hostTag, srcRemotePath)
                        ChatImageHelper.clearPathThumbnails(hostTag.hostId, srcRemotePath)
                    } else if (FilePreviewCacheLogic.shouldPersistOrig(
                            truncated = res.truncated,
                            noCache = res.noCache,
                            contentLength = res.contentLength,
                            writtenBytes = res.writtenBytes
                        )
                    ) {
                        runCatching {
                            FileInputStream(tmpFile).use { fis ->
                                cache.putStream(
                                    hostTag = hostTag,
                                    remotePath = srcRemotePath,
                                    input = fis,
                                    knownPlainSize = res.writtenBytes,
                                    variant = CacheVariant.ORIG,
                                    etag = res.etag,
                                    remoteMtimeMs = res.mtimeMs.coerceAtLeast(0L),
                                    contentType = res.contentType,
                                    truncated = false,
                                    expectedContentLength = res.contentLength,
                                    noCacheHeader = false,
                                    writeGuard = writeGuard
                                )
                            }
                        }
                    }
                    RemoteTempFetchOutcome.Ok(
                        file = tmpFile,
                        byteSize = res.writtenBytes,
                        truncated = res.truncated,
                        etag = res.etag,
                        mtimeMs = res.mtimeMs,
                        noCache = res.noCache
                    )
                }
            }
        } catch (t: Throwable) {
            deleteTempFileAsync(tmpFile)
            throw t
        } finally {
            cancelHandle?.dispose()
        }
    }

    private suspend fun readRemoteBytesWithCache(
        srcRemotePath: String,
        maxBytes: Int,
        category: ContentCategory,
        knownSize: Long,
        knownMtime: Long,
        forceRefresh: Boolean,
        persistOrig: Boolean
    ): ReadResult {
        val app = AgyChatApp.instance
        val cache = app.localContentCache
        val hostTag = currentHostTag()
        val hit = if (!forceRefresh) {
            cache.lookup(
                hostTag = hostTag,
                remotePath = srcRemotePath,
                variant = CacheVariant.ORIG,
                knownSizeBytes = knownSize,
                knownMtimeMs = knownMtime,
                categoryOverride = category
            )
        } else {
            CacheLookupResult.Miss
        }

        when (FilePreviewCacheLogic.decideInitialLoad(hit, forceRefresh)) {
            FilePreviewCacheLogic.InitialLoadAction.SHOW_FRESH_CACHE_NO_NET -> {
                val h = hit as CacheLookupResult.Hit
                val bytes = cache.readDecryptedBytes(h)
                if (bytes != null) {
                    val overCap = bytes.size > maxBytes
                    val displayBytes = if (overCap) bytes.copyOf(maxBytes) else bytes
                    return ReadResult(
                        bytes = displayBytes,
                        truncated = overCap,
                        etag = h.entry.etag,
                        fromCache = true,
                        staleHit = null
                    )
                }
            }
            FilePreviewCacheLogic.InitialLoadAction.SHOW_STALE_CACHE_AND_REVALIDATE -> {
                val h = hit as CacheLookupResult.Hit
                val bytes = cache.readDecryptedBytes(h)
                if (bytes != null) {
                    val overCap = bytes.size > maxBytes
                    val displayBytes = if (overCap) bytes.copyOf(maxBytes) else bytes
                    return ReadResult(
                        bytes = displayBytes,
                        truncated = overCap,
                        etag = h.entry.etag,
                        fromCache = true,
                        staleHit = h
                    )
                }
            }
            FilePreviewCacheLogic.InitialLoadAction.FETCH_FROM_NETWORK -> Unit
        }

        val outcome = cache.singleFlight(hostTag, srcRemotePath, CacheVariant.ORIG) {
            fetchRemoteBytesIntoCache(
                srcRemotePath = srcRemotePath,
                maxBytes = maxBytes,
                ifNoneMatch = null,
                persistOrig = persistOrig
            )
        }
        return when (outcome) {
            is RemoteBytesFetchOutcome.Ok -> ReadResult(
                bytes = outcome.bytes,
                truncated = outcome.truncated,
                etag = outcome.etag,
                fromCache = false
            )
            is RemoteBytesFetchOutcome.GoneOrForbidden -> ReadResult(
                bytes = ByteArray(0),
                truncated = false,
                goneOrForbidden = true
            )
            is RemoteBytesFetchOutcome.NotModified -> {
                throw IOException("文件校验响应异常，请重试")
            }
            is RemoteBytesFetchOutcome.Error -> {
                throw IOException(outcome.message)
            }
        }
    }

    private fun loadFileContent(forceRefresh: Boolean = false) {
        loadFileJob?.cancel()
        swrValidateJob?.cancel()
        hideSwrUpdateBanner()
        goneStateOverlay?.visibility = View.GONE
        val hasExistingVisual = forceRefresh && (
            binding.scrollMarkdown.visibility == View.VISIBLE ||
                binding.scrollCodeVertical.visibility == View.VISIBLE ||
                binding.imagePreviewContainer.visibility == View.VISIBLE ||
                binding.audioPreviewContainer.visibility == View.VISIBLE ||
                binding.videoPreviewContainer.visibility == View.VISIBLE ||
                binding.pdfPreviewContainer.visibility == View.VISIBLE
            )
        if (!hasExistingVisual) {
            cleanupActiveMediaResources()
            binding.viewPreviewLoading.visibility = View.VISIBLE
            binding.pbPreviewLoading.visibility = View.VISIBLE
            binding.btnPreviewRetry.visibility = View.GONE
            binding.tvLoadingHint.text = "正在读取文件内容..."
            binding.tvLoadingHint.setTextColor(ContextCompat.getColor(this, R.color.text_secondary))
            binding.tvPreviewMeta.text = "加载中..."
            binding.scrollMarkdown.visibility = View.GONE
            binding.scrollCodeVertical.visibility = View.GONE
            binding.imagePreviewContainer.visibility = View.GONE
            binding.audioPreviewContainer.visibility = View.GONE
            binding.videoPreviewContainer.visibility = View.GONE
            binding.pdfPreviewContainer.visibility = View.GONE
        }

        loadFileJob = scope.launch {
            try {
                if (remotePath.isBlank() && localUriStr.isBlank()) {
                    throw IOException("缺少文件路径，无法预览")
                }
                val localMime = if (localUriStr.isNotBlank()) {
                    runCatching { contentResolver.getType(Uri.parse(localUriStr)) }.getOrNull().orEmpty()
                } else {
                    ""
                }
                val isImg = forceImage ||
                    CodeHighlighter.isImage(fileName) ||
                    localMime.startsWith("image/", ignoreCase = true)
                val isAudio = !isImg && (CodeHighlighter.isAudio(fileName) ||
                    localMime.startsWith("audio/", ignoreCase = true))
                val isVideo = !isImg && !isAudio && (CodeHighlighter.isVideo(fileName) ||
                    localMime.startsWith("video/", ignoreCase = true))
                val isPdf = !isImg && !isAudio && !isVideo && (CodeHighlighter.isPdf(fileName) ||
                    localMime.equals("application/pdf", ignoreCase = true))

                if (isAudio) {
                    loadAudioPreview(forceRefresh = forceRefresh, hasExistingVisual = hasExistingVisual)
                    return@launch
                }
                if (isVideo) {
                    loadVideoPreview(forceRefresh = forceRefresh, hasExistingVisual = hasExistingVisual)
                    return@launch
                }
                if (isPdf) {
                    loadPdfPreview(forceRefresh = forceRefresh, hasExistingVisual = hasExistingVisual)
                    return@launch
                }

                if (isImg && localUriStr.isNotBlank()) {
                    val uri = Uri.parse(localUriStr)
                    val (resolvedName, localSize, bmp) = withContext(Dispatchers.IO) {
                        val name = if (fileName.isBlank() || fileName == "文件" || fileName == "图片预览") {
                            ChatImageHelper.queryImageDisplayName(this@FilePreviewActivity, uri)
                        } else {
                            fileName
                        }
                        val sz = ChatImageHelper.queryUriFileSize(this@FilePreviewActivity, uri)
                        val decoded = ChatImageHelper.decodeOrientedBitmapFromUri(
                            this@FilePreviewActivity,
                            uri,
                            MAX_SINGLE_IMAGE_EDGE_PX
                        )
                        Triple(name, sz, decoded)
                    }
                    binding.viewPreviewLoading.visibility = View.GONE
                    if (resolvedName.isNotBlank() && resolvedName != fileName) {
                        fileName = resolvedName
                        binding.tvPreviewTitle.text = fileName
                    }
                    if (bmp != null) {
                        showImageBitmap(bmp, localSize)
                        return@launch
                    }
                    throw IOException("无法解码该本地图片")
                }

                val maxBytes = if (isImg) MAX_IMAGE_PREVIEW_BYTES else MAX_TEXT_PREVIEW_BYTES
                if (forceRefresh && hasExistingVisual && remotePath.isNotBlank()) {
                    // Manual force refresh while keeping current content visible until response arrives.
                    val outcome = withContext(Dispatchers.IO) {
                        fetchRemoteBytesIntoCache(
                            srcRemotePath = remotePath,
                            maxBytes = maxBytes,
                            ifNoneMatch = currentEtag.ifBlank { null },
                            persistOrig = true
                        )
                    }
                    when (outcome) {
                        is RemoteBytesFetchOutcome.NotModified -> {
                            Toast.makeText(this@FilePreviewActivity, "已是最新版本", Toast.LENGTH_SHORT).show()
                            return@launch
                        }
                        is RemoteBytesFetchOutcome.GoneOrForbidden -> {
                            showGoneOrForbiddenState()
                            return@launch
                        }
                        is RemoteBytesFetchOutcome.Error -> {
                            Toast.makeText(this@FilePreviewActivity, "刷新失败：${outcome.message}", Toast.LENGTH_SHORT).show()
                            return@launch
                        }
                        is RemoteBytesFetchOutcome.Ok -> {
                            applyBytesPreviewPayload(
                                bytes = outcome.bytes,
                                truncated = outcome.truncated,
                                etag = outcome.etag,
                                isImg = isImg,
                                localMime = localMime,
                                preserveScroll = true
                            )
                            Toast.makeText(this@FilePreviewActivity, "已更新至最新版本", Toast.LENGTH_SHORT).show()
                            return@launch
                        }
                    }
                }

                val category = FilePreviewCacheLogic.resolveFreshnessCategory(
                    isImg = isImg,
                    isAudio = false,
                    isVideo = false,
                    isPdf = false,
                    remotePath = remotePath
                )
                val readRes = withContext(Dispatchers.IO) {
                    if (remotePath.isNotBlank()) {
                        readRemoteBytesWithCache(
                            srcRemotePath = remotePath,
                            maxBytes = maxBytes,
                            category = category,
                            knownSize = knownSizeBytes,
                            knownMtime = knownMtimeMs,
                            forceRefresh = forceRefresh,
                            persistOrig = true
                        )
                    } else {
                        readLocalUriBytesCapped(localUriStr, maxBytes)
                    }
                }
                if (readRes.goneOrForbidden) {
                    showGoneOrForbiddenState()
                    return@launch
                }
                applyBytesPreviewPayload(
                    bytes = readRes.bytes,
                    truncated = readRes.truncated,
                    etag = readRes.etag,
                    isImg = isImg,
                    localMime = localMime,
                    preserveScroll = false
                )

                val staleHit = readRes.staleHit
                if (staleHit != null && remotePath.isNotBlank()) {
                    launchBytesSwrRevalidate(
                        staleHit = staleHit,
                        maxBytes = maxBytes,
                        isImg = isImg,
                        localMime = localMime
                    )
                }
            } catch (e: CancellationException) {
                throw e
            } catch (e: RemoteGoneOrForbiddenException) {
                if (!isFinishing && !isDestroyed) {
                    showGoneOrForbiddenState()
                }
            } catch (t: Throwable) {
                if (isFinishing || isDestroyed || t is HostSwitchingException) return@launch
                if (hasExistingVisual) {
                    Toast.makeText(
                        this@FilePreviewActivity,
                        "刷新失败：${t.message.orEmpty().ifBlank { "网络异常" }}",
                        Toast.LENGTH_SHORT
                    ).show()
                    return@launch
                }
                binding.viewPreviewLoading.visibility = View.VISIBLE
                binding.pbPreviewLoading.visibility = View.GONE
                binding.tvLoadingHint.text = "加载失败：${t.message.orEmpty().ifBlank { "无法读取文件内容" }}"
                binding.tvLoadingHint.setTextColor(ContextCompat.getColor(this@FilePreviewActivity, R.color.status_red_text))
                binding.btnPreviewRetry.visibility = View.VISIBLE
                binding.tvPreviewMeta.text = "加载失败"
            }
        }
    }

    private suspend fun applyBytesPreviewPayload(
        bytes: ByteArray,
        truncated: Boolean,
        etag: String,
        isImg: Boolean,
        localMime: String,
        preserveScroll: Boolean
    ) {
        val savedMdScrollY = if (preserveScroll) binding.scrollMarkdown.scrollY else 0
        val savedCodeScrollY = if (preserveScroll) binding.scrollCodeVertical.scrollY else 0
        loadedBytes = bytes
        loadedTruncated = truncated
        if (etag.isNotBlank()) currentEtag = etag
        binding.viewPreviewLoading.visibility = View.GONE

        if (isImg) {
            if (truncated) {
                throw IOException("图片体积超过 12 MB，请点击右上角下载保存后使用系统相册查看")
            }
            val bmp = withContext(Dispatchers.Default) {
                ChatImageHelper.decodeOrientedBitmap(bytes, MAX_SINGLE_IMAGE_EDGE_PX)
            }
            if (bmp != null) {
                showImageBitmap(bmp, bytes.size.toLong())
                return
            } else if (forceImage || localMime.startsWith("image/", ignoreCase = true)) {
                throw IOException("无法解码该图片格式")
            }
        }

        rawText = String(bytes, StandardCharsets.UTF_8)
        highlightedCache = null
        val lineCount = rawText.count { it == '\n' } + 1
        val ext = CodeHighlighter.extOf(fileName).uppercase(Locale.ROOT).ifBlank { "TEXT" }
        binding.tvPreviewMeta.text = buildString {
            append("$ext · $lineCount 行 · ${formatSize(bytes.size.toLong())}")
            if (truncated) append("（已截断前 1MB）")
        }

        binding.btnPreviewCopy.visibility = View.VISIBLE
        if (isMarkdownFile) {
            binding.btnToggleMode.visibility = View.VISIBLE
            if (!preserveScroll) {
                showMarkdownRendered = true
            }
        } else {
            binding.btnToggleMode.visibility = View.GONE
            showMarkdownRendered = false
        }
        updateTopBarRefreshVisibility()
        renderTextContent()
        if (preserveScroll) {
            binding.scrollMarkdown.post { binding.scrollMarkdown.scrollTo(0, savedMdScrollY) }
            binding.scrollCodeVertical.post { binding.scrollCodeVertical.scrollTo(0, savedCodeScrollY) }
        }
    }

    private fun launchBytesSwrRevalidate(
        staleHit: CacheLookupResult.Hit,
        maxBytes: Int,
        isImg: Boolean,
        localMime: String
    ) {
        swrValidateJob?.cancel()
        val expectedPath = remotePath
        swrValidateJob = scope.launch {
            val outcome = withContext(Dispatchers.IO) {
                AgyChatApp.instance.localContentCache.singleFlight(
                    currentHostTag(),
                    expectedPath,
                    CacheVariant.ORIG
                ) {
                    fetchRemoteBytesIntoCache(
                        srcRemotePath = expectedPath,
                        maxBytes = maxBytes,
                        ifNoneMatch = staleHit.entry.etag.ifBlank { null },
                        persistOrig = true
                    )
                }
            }
            if (isFinishing || isDestroyed || remotePath != expectedPath) return@launch
            when (outcome) {
                is RemoteBytesFetchOutcome.NotModified,
                is RemoteBytesFetchOutcome.Error -> Unit
                is RemoteBytesFetchOutcome.GoneOrForbidden -> {
                    showGoneOrForbiddenState()
                }
                is RemoteBytesFetchOutcome.Ok -> {
                    val freshBytes = outcome.bytes
                    val freshTruncated = outcome.truncated
                    val freshEtag = outcome.etag
                    showSwrUpdateBanner {
                        scope.launch {
                            runCatching {
                                applyBytesPreviewPayload(
                                    bytes = freshBytes,
                                    truncated = freshTruncated,
                                    etag = freshEtag,
                                    isImg = isImg,
                                    localMime = localMime,
                                    preserveScroll = true
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    private fun showImageBitmap(bmp: android.graphics.Bitmap, byteSize: Long) {
        imageBaseMeta = if (byteSize >= 0L) {
            "${bmp.width}×${bmp.height} · ${formatSize(byteSize)}"
        } else {
            "${bmp.width}×${bmp.height}"
        }
        binding.tvPreviewMeta.text = imageBaseMeta
        binding.btnPreviewCopy.visibility = View.GONE
        binding.btnToggleMode.visibility = View.GONE
        updateTopBarRefreshVisibility()
        binding.imagePreviewContainer.visibility = View.VISIBLE
        binding.ivPreviewImage.onScaleChanged = { scale ->
            binding.tvPreviewMeta.text = if (scale >= 1.05f) {
                String.format(Locale.US, "%s · %.1f×", imageBaseMeta, scale)
            } else {
                imageBaseMeta
            }
        }
        binding.ivPreviewImage.setImageBitmap(bmp)
    }

    private suspend fun downloadSourceToEphemeralFile(
        maxBytes: Int,
        suffix: String,
        forceRefresh: Boolean
    ): TempFileDownloadResult {
        if (localUriStr.isNotBlank()) {
            val tmpFile = createTrackedEphemeralTempFile(suffix)
            try {
                val uri = Uri.parse(localUriStr)
                var written = 0L
                var truncated = false
                contentResolver.openInputStream(uri)?.use { input ->
                    FileOutputStream(tmpFile).use { fos ->
                        val buf = ByteArray(32 * 1024)
                        while (true) {
                            currentCoroutineContext().ensureActive()
                            val n = input.read(buf)
                            if (n <= 0) break
                            val remaining = maxBytes.toLong() - written
                            if (n > remaining) {
                                if (remaining > 0) {
                                    fos.write(buf, 0, remaining.toInt())
                                    written += remaining
                                }
                                truncated = true
                                break
                            }
                            fos.write(buf, 0, n)
                            written += n
                        }
                    }
                } ?: throw IOException("无法读取本地文件")
                return TempFileDownloadResult(tmpFile, written, truncated)
            } catch (t: Throwable) {
                deleteTempFileAsync(tmpFile)
                throw t
            }
        }
        if (remotePath.isNotBlank()) {
            val app = AgyChatApp.instance
            val cache = app.localContentCache
            val hostTag = currentHostTag()
            val hit = if (!forceRefresh) {
                cache.lookup(
                    hostTag = hostTag,
                    remotePath = remotePath,
                    variant = CacheVariant.ORIG,
                    knownSizeBytes = knownSizeBytes,
                    knownMtimeMs = knownMtimeMs,
                    categoryOverride = ContentCategory.STATIC_MEDIA
                )
            } else {
                CacheLookupResult.Miss
            }
            if (hit is CacheLookupResult.Hit && !forceRefresh) {
                val ephFile = createTrackedEphemeralTempFile(suffix)
                val decryptedSize = try {
                    FileOutputStream(ephFile).use { fos ->
                        cache.readDecryptedToStream(hit, fos)
                    }
                } catch (_: Throwable) {
                    -1L
                }
                if (decryptedSize > 0L) {
                    return TempFileDownloadResult(
                        file = ephFile,
                        byteSize = decryptedSize,
                        truncated = decryptedSize > maxBytes.toLong(),
                        etag = hit.entry.etag,
                        staleHit = if (hit.fresh) null else hit
                    )
                }
                deleteTempFileAsync(ephFile)
            }

            val outcome = fetchRemoteToEphemeralAndCache(
                srcRemotePath = remotePath,
                maxBytes = maxBytes,
                suffix = suffix,
                ifNoneMatch = null
            )
            return when (outcome) {
                is RemoteTempFetchOutcome.Ok -> TempFileDownloadResult(
                    file = outcome.file,
                    byteSize = outcome.byteSize,
                    truncated = outcome.truncated,
                    etag = outcome.etag
                )
                is RemoteTempFetchOutcome.GoneOrForbidden -> {
                    throw RemoteGoneOrForbiddenException(outcome.httpCode, "远端文件已失效或无权限")
                }
                is RemoteTempFetchOutcome.NotModified -> {
                    throw IOException("文件校验响应异常，请重试")
                }
                is RemoteTempFetchOutcome.Error -> {
                    throw IOException(outcome.message)
                }
            }
        }
        throw IOException("未指定文件路径")
    }

    private fun formatMediaDuration(ms: Int): String {
        val totalSec = (ms / 1000).coerceAtLeast(0)
        val min = totalSec / 60
        val sec = totalSec % 60
        return String.format(Locale.US, "%02d:%02d", min, sec)
    }

    private sealed class PreviewAudioMediaSource {
        data class EphemeralFile(val file: File, val byteSize: Long, val etag: String, val staleHit: CacheLookupResult.Hit?) : PreviewAudioMediaSource()
        data class EncryptedOrMemoryDs(val ds: MediaDataSource, val byteSize: Long, val etag: String, val staleHit: CacheLookupResult.Hit?) : PreviewAudioMediaSource()
    }

    private sealed class RemoteAudioFetchOutcome {
        data class NotModified(val etag: String, val mtimeMs: Long) : RemoteAudioFetchOutcome()
        data class Ready(
            val source: PreviewAudioMediaSource.EncryptedOrMemoryDs,
            val noCache: Boolean
        ) : RemoteAudioFetchOutcome()
        data class GoneOrForbidden(val httpCode: Int, val message: String) : RemoteAudioFetchOutcome()
        data class Error(val message: String) : RemoteAudioFetchOutcome()
    }

    private fun readCappedAudioBytes(
        input: InputStream,
        maxBytes: Long,
        parentJob: Job?,
        activeCallRef: AtomicReference<okhttp3.Call?>
    ): ByteArray {
        val baos = ByteArrayOutputStream(32 * 1024)
        val buf = ByteArray(32 * 1024)
        var total = 0L
        while (true) {
            if (parentJob?.isActive == false) {
                activeCallRef.get()?.cancel()
                throw CancellationException("audio_preview_cancelled")
            }
            val n = input.read(buf)
            if (n < 0) break
            if (n == 0) continue
            total += n.toLong()
            if (total > maxBytes) {
                activeCallRef.get()?.cancel()
                throw IOException("audio_memory_cap_exceeded")
            }
            baos.write(buf, 0, n)
        }
        return baos.toByteArray()
    }

    /**
     * Fetches remote audio with 100% ZERO plaintext temp files on disk:
     * - `!isDiskAllowed` / sensitive / `meta.noCache` / `<= 16 MiB`: buffers into RAM (`<= 16 MiB`)
     *   and plays via [PreviewMemoryMediaDataSource] (sync encrypted `putBytes` when cacheable).
     * - `isDiskAllowed && !sensitive && !meta.noCache && > 16 MiB (<= 50 MiB)`: streams straight
     *   into `LocalContentCache.putStream` with real `meta` headers & 4-way `writeGuard`, then
     *   plays via `openEncryptedMediaDataSource`.
     */
    private suspend fun fetchRemoteAudioZeroPlaintext(
        srcRemotePath: String,
        ifNoneMatch: String?,
        knownSizeHint: Long = knownSizeBytes
    ): RemoteAudioFetchOutcome {
        val app = AgyChatApp.instance
        val cache = app.localContentCache
        val privacy = app.cachePrivacyConfig
        val hostTag = currentHostTag()
        val allowDisk = privacy.isDiskAllowed(hostTag.hostId)
        val allowMemory = privacy.isMemoryAllowed(hostTag.hostId)
        val sensitive = CacheSensitivityGuard.isSensitivePath(srcRemotePath)
        val writeGuard = cache.captureWriteGuard(hostTag)
        val parentJob = currentCoroutineContext()[Job]
        val activeCallRef = AtomicReference<okhttp3.Call?>(null)
        val cancelHandle = parentJob?.invokeOnCompletion {
            activeCallRef.get()?.cancel()
        }

        var bufferedMemoryBytes: ByteArray? = null
        var streamedToEncryptedDisk = false
        var abortErrorMessage: String? = null
        val maxRequestBytes = if (allowDisk && !sensitive) {
            MAX_AUDIO_PREVIEW_BYTES.toLong()
        } else {
            MAX_AUDIO_RAM_PLAYBACK_BYTES.toLong()
        }

        return try {
            val res = app.api.fetchFileConditionalWithMeta(
                remotePath = srcRemotePath,
                hostTag = hostTag,
                ifNoneMatch = ifNoneMatch,
                thumbPx = 0,
                maxBytes = maxRequestBytes + 1L,
                onCallCreated = { call ->
                    activeCallRef.set(call)
                    if (parentJob?.isActive == false) {
                        call.cancel()
                    }
                }
            ) { input: InputStream, meta: ConditionalFileResponseMeta ->
                if (parentJob?.isActive == false) {
                    activeCallRef.get()?.cancel()
                    throw CancellationException("audio_preview_cancelled")
                }
                if (meta.noCache || sensitive) {
                    cache.evictAllVariants(hostTag, srcRemotePath)
                }

                when (FilePreviewCacheLogic.decideRemoteAudioSinkPlan(
                    allowDisk = allowDisk,
                    isSensitive = sensitive,
                    metaNoCache = meta.noCache,
                    contentLength = meta.contentLength,
                    knownSizeBytes = knownSizeHint
                )) {
                    FilePreviewCacheLogic.RemoteAudioSinkPlan.REJECT_TOO_LARGE -> {
                        activeCallRef.get()?.cancel()
                        val diskDisallowed = meta.noCache || sensitive || !allowDisk
                        val msg = if (diskDisallowed) {
                            "该音频禁止本地缓存且体积超过 16 MB，请点击右上角下载后用系统播放器收听"
                        } else {
                            "音频体积超过 50 MB，请点击右上角下载后用系统播放器收听"
                        }
                        abortErrorMessage = msg
                        throw IOException(if (diskDisallowed) msg else "Audio exceeds 50MB cache limit")
                    }
                    FilePreviewCacheLogic.RemoteAudioSinkPlan.STREAM_TO_ENCRYPTED_DISK -> {
                        val guardedInput = InlineAudioCacheLogic.SizeCappedAudioInputStream(
                            delegate = input,
                            maxBytes = MAX_AUDIO_PREVIEW_BYTES.toLong(),
                            onCancelCheck = {
                                if (parentJob?.isActive == false) {
                                    activeCallRef.get()?.cancel()
                                    throw CancellationException("audio_preview_cancelled")
                                }
                            },
                            onExceeded = { activeCallRef.get()?.cancel() }
                        )
                        val putRes = cache.putStream(
                            hostTag = hostTag,
                            remotePath = srcRemotePath,
                            input = guardedInput,
                            knownPlainSize = meta.contentLength,
                            variant = CacheVariant.ORIG,
                            etag = meta.etag,
                            remoteMtimeMs = meta.mtimeMs.coerceAtLeast(0L),
                            contentType = meta.contentType,
                            truncated = false,
                            expectedContentLength = meta.contentLength,
                            noCacheHeader = meta.noCache,
                            writeGuard = writeGuard
                        )
                        if (parentJob?.isActive == false) {
                            throw CancellationException("audio_preview_cancelled")
                        }
                        if (guardedInput.exceededLimit) {
                            abortErrorMessage = "音频体积超过 50 MB，请点击右上角下载后用系统播放器收听"
                            throw IOException("Audio exceeds 50MB cache limit")
                        }
                        if (putRes is CachePutResult.Stored && putRes.source == CacheHitSource.DISK) {
                            streamedToEncryptedDisk = true
                            putRes.entry.plainSize
                        } else {
                            throw IOException("音频写入加密缓存失败")
                        }
                    }
                    FilePreviewCacheLogic.RemoteAudioSinkPlan.BUFFER_TO_MEMORY -> {
                        val bytes = try {
                            readCappedAudioBytes(
                                input = input,
                                maxBytes = MAX_AUDIO_RAM_PLAYBACK_BYTES.toLong(),
                                parentJob = parentJob,
                                activeCallRef = activeCallRef
                            )
                        } catch (ioe: IOException) {
                            if (ioe.message == "audio_memory_cap_exceeded") {
                                abortErrorMessage = if (meta.noCache || sensitive || !allowDisk) {
                                    "该音频禁止本地缓存且体积超过 16 MB，请点击右上角下载后用系统播放器收听"
                                } else {
                                    "音频体积超过 16 MB，请点击右上角下载后用系统播放器收听"
                                }
                            }
                            throw ioe
                        }
                        bufferedMemoryBytes = bytes
                        bytes.size.toLong()
                    }
                }
            }

            currentCoroutineContext().ensureActive()

            when (res) {
                is ConditionalFileResult.NotModified -> {
                    cache.markVerifiedNotModified(
                        hostTag = hostTag,
                        remotePath = srcRemotePath,
                        variant = CacheVariant.ORIG,
                        newRemoteMtimeMs = res.mtimeMs,
                        newEtag = res.etag
                    )
                    RemoteAudioFetchOutcome.NotModified(res.etag, res.mtimeMs)
                }
                is ConditionalFileResult.GoneOrForbidden -> {
                    cache.evictOnGoneOrForbidden(hostTag, srcRemotePath)
                    RemoteAudioFetchOutcome.GoneOrForbidden(res.httpCode, res.message)
                }
                is ConditionalFileResult.Error -> {
                    if (streamedToEncryptedDisk) {
                        cache.evictAllVariants(hostTag, srcRemotePath)
                    }
                    RemoteAudioFetchOutcome.Error(abortErrorMessage ?: res.message.ifBlank { "音频加载失败" })
                }
                is ConditionalFileResult.Ok -> {
                    if (res.truncated) {
                        if (streamedToEncryptedDisk) {
                            cache.evictAllVariants(hostTag, srcRemotePath)
                        }
                        RemoteAudioFetchOutcome.Error(
                            abortErrorMessage ?: "音频体积超过预览上限，请点击右上角下载后用系统播放器收听"
                        )
                    } else if (streamedToEncryptedDisk) {
                        if (res.noCache || sensitive) {
                            cache.evictAllVariants(hostTag, srcRemotePath)
                            RemoteAudioFetchOutcome.Error("该音频禁止本地缓存且体积较大，请点击右上角下载后用系统播放器收听")
                        } else {
                            val encDs = cache.openEncryptedMediaDataSource(hostTag, srcRemotePath, CacheVariant.ORIG)
                            if (encDs != null) {
                                RemoteAudioFetchOutcome.Ready(
                                    PreviewAudioMediaSource.EncryptedOrMemoryDs(encDs, res.writtenBytes, res.etag, null),
                                    noCache = false
                                )
                            } else {
                                RemoteAudioFetchOutcome.Error("无法打开加密音频流")
                            }
                        }
                    } else {
                        val bytes = bufferedMemoryBytes
                        if (bytes == null || bytes.isEmpty()) {
                            RemoteAudioFetchOutcome.Error("音频文件为空")
                        } else if (res.noCache || sensitive) {
                            cache.evictAllVariants(hostTag, srcRemotePath)
                            RemoteAudioFetchOutcome.Ready(
                                PreviewAudioMediaSource.EncryptedOrMemoryDs(
                                    PreviewMemoryMediaDataSource(bytes),
                                    bytes.size.toLong(),
                                    res.etag,
                                    null
                                ),
                                noCache = true
                            )
                        } else {
                            if (allowMemory && FilePreviewCacheLogic.shouldPersistOrig(
                                    truncated = false,
                                    noCache = false,
                                    contentLength = res.contentLength,
                                    writtenBytes = bytes.size.toLong()
                                )
                            ) {
                                cache.putBytes(
                                    hostTag = hostTag,
                                    remotePath = srcRemotePath,
                                    bytes = bytes,
                                    variant = CacheVariant.ORIG,
                                    etag = res.etag,
                                    remoteMtimeMs = res.mtimeMs.coerceAtLeast(0L),
                                    contentType = res.contentType,
                                    truncated = false,
                                    expectedContentLength = res.contentLength,
                                    noCacheHeader = false,
                                    writeGuard = writeGuard
                                )
                            }
                            RemoteAudioFetchOutcome.Ready(
                                PreviewAudioMediaSource.EncryptedOrMemoryDs(
                                    PreviewMemoryMediaDataSource(bytes),
                                    bytes.size.toLong(),
                                    res.etag,
                                    null
                                ),
                                noCache = false
                            )
                        }
                    }
                }
            }
        } catch (ce: CancellationException) {
            if (streamedToEncryptedDisk) {
                cache.evictAllVariants(hostTag, srcRemotePath)
            }
            throw ce
        } finally {
            cancelHandle?.dispose()
        }
    }

    private suspend fun resolveAudioPreviewSource(ext: String, forceRefresh: Boolean): PreviewAudioMediaSource {
        if (localUriStr.isNotBlank() || remotePath.isBlank()) {
            val res = downloadSourceToEphemeralFile(MAX_AUDIO_PREVIEW_BYTES, ext, forceRefresh)
            if (res.truncated) {
                deleteTempFileAsync(res.file)
                throw IOException("音频体积超过 50 MB，请点击右上角下载后用系统播放器收听")
            }
            return PreviewAudioMediaSource.EphemeralFile(res.file, res.byteSize, res.etag, res.staleHit)
        }

        val app = AgyChatApp.instance
        val cache = app.localContentCache
        val hostTag = currentHostTag()
        val sensitive = CacheSensitivityGuard.isSensitivePath(remotePath)
        if (!forceRefresh && !sensitive) {
            val hit = cache.lookup(
                hostTag = hostTag,
                remotePath = remotePath,
                variant = CacheVariant.ORIG,
                knownSizeBytes = knownSizeBytes,
                knownMtimeMs = knownMtimeMs,
                categoryOverride = ContentCategory.STATIC_MEDIA
            )
            if (hit is CacheLookupResult.Hit) {
                val stale = if (hit.fresh) null else hit
                if (hit.source == CacheHitSource.DISK) {
                    val encDs = cache.openEncryptedMediaDataSource(hostTag, remotePath, CacheVariant.ORIG)
                    if (encDs != null) {
                        return PreviewAudioMediaSource.EncryptedOrMemoryDs(encDs, hit.entry.plainSize, hit.entry.etag, stale)
                    }
                } else if (hit.source == CacheHitSource.RAM) {
                    val bytes = hit.ramBytes
                    if (bytes != null && bytes.isNotEmpty()) {
                        return PreviewAudioMediaSource.EncryptedOrMemoryDs(
                            PreviewMemoryMediaDataSource(bytes),
                            bytes.size.toLong(),
                            hit.entry.etag,
                            stale
                        )
                    }
                }
            }
        }

        return when (val outcome = fetchRemoteAudioZeroPlaintext(
            srcRemotePath = remotePath,
            ifNoneMatch = null,
            knownSizeHint = knownSizeBytes
        )) {
            is RemoteAudioFetchOutcome.GoneOrForbidden -> {
                throw RemoteGoneOrForbiddenException(outcome.httpCode, "远端音频已失效或无权限")
            }
            is RemoteAudioFetchOutcome.NotModified -> {
                throw IOException("音频校验响应异常，请重试")
            }
            is RemoteAudioFetchOutcome.Error -> {
                throw IOException(outcome.message)
            }
            is RemoteAudioFetchOutcome.Ready -> outcome.source
        }
    }

    private suspend fun loadAudioPreview(forceRefresh: Boolean = false, hasExistingVisual: Boolean = false) {
        if (!hasExistingVisual) {
            binding.tvLoadingHint.text = "正在加载音频..."
        }
        val ext = CodeHighlighter.extOf(fileName).ifBlank { "mp3" }
        val resolved = if (forceRefresh && hasExistingVisual && remotePath.isNotBlank()) {
            when (val check = withContext(Dispatchers.IO) {
                fetchRemoteAudioZeroPlaintext(
                    srcRemotePath = remotePath,
                    ifNoneMatch = currentEtag.ifBlank { null },
                    knownSizeHint = mediaPreviewByteSize.takeIf { it > 0L } ?: knownSizeBytes
                )
            }) {
                is RemoteAudioFetchOutcome.NotModified -> {
                    Toast.makeText(this, "已是最新版本", Toast.LENGTH_SHORT).show()
                    return
                }
                is RemoteAudioFetchOutcome.GoneOrForbidden -> {
                    showGoneOrForbiddenState()
                    return
                }
                is RemoteAudioFetchOutcome.Error -> {
                    Toast.makeText(this, "刷新失败：${check.message}", Toast.LENGTH_SHORT).show()
                    return
                }
                is RemoteAudioFetchOutcome.Ready -> {
                    cleanupActiveMediaResources()
                    check.source
                }
            }
        } else {
            withContext(Dispatchers.IO) { resolveAudioPreviewSource(ext, forceRefresh = forceRefresh) }
        }
        val byteSize: Long
        val etag: String
        val staleHit: CacheLookupResult.Hit?
        var openedDs: MediaDataSource? = null
        when (resolved) {
            is PreviewAudioMediaSource.EphemeralFile -> {
                mediaPreviewTempFile = resolved.file
                mediaPreviewByteSize = resolved.byteSize
                byteSize = resolved.byteSize
                etag = resolved.etag
                staleHit = resolved.staleHit
            }
            is PreviewAudioMediaSource.EncryptedOrMemoryDs -> {
                mediaPreviewTempFile = null
                mediaPreviewByteSize = resolved.byteSize
                openedDs = resolved.ds
                byteSize = resolved.byteSize
                etag = resolved.etag
                staleHit = resolved.staleHit
            }
        }
        if (etag.isNotBlank()) currentEtag = etag

        val preparedMp = withContext(Dispatchers.IO) {
            var localMp: MediaPlayer? = null
            try {
                val mp = MediaPlayer()
                localMp = mp
                mp.apply {
                    setAudioAttributes(
                        AudioAttributes.Builder()
                            .setUsage(AudioAttributes.USAGE_MEDIA)
                            .setContentType(AudioAttributes.CONTENT_TYPE_MUSIC)
                            .build()
                    )
                    when (resolved) {
                        is PreviewAudioMediaSource.EphemeralFile -> setDataSource(resolved.file.absolutePath)
                        is PreviewAudioMediaSource.EncryptedOrMemoryDs -> setDataSource(resolved.ds)
                    }
                    prepare()
                }
                currentCoroutineContext().ensureActive()
                mp
            } catch (t: Throwable) {
                runCatching { localMp?.release() }
                runCatching { openedDs?.close() }
                throw t
            }
        }
        if (isFinishing || isDestroyed) {
            runCatching { preparedMp.release() }
            runCatching { openedDs?.close() }
            return
        }
        audioPlayer = preparedMp
        audioDataSource = openedDs
        val durationMs = preparedMp.duration.coerceAtLeast(0)

        binding.viewPreviewLoading.visibility = View.GONE
        binding.btnPreviewCopy.visibility = View.GONE
        binding.btnToggleMode.visibility = View.GONE
        updateTopBarRefreshVisibility()
        binding.audioPreviewContainer.visibility = View.VISIBLE
        binding.tvAudioFileName.text = fileName
        binding.tvAudioTotalTime.text = formatMediaDuration(durationMs)
        binding.tvAudioCurrentTime.text = "00:00"
        binding.seekAudio.max = durationMs.coerceAtLeast(1)
        binding.seekAudio.progress = 0
        binding.tvPreviewMeta.text = "${ext.uppercase(Locale.ROOT)} · ${formatMediaDuration(durationMs)} · ${formatSize(byteSize)}"

        preparedMp.setOnCompletionListener {
            binding.btnAudioPlayPause.text = "重新播放"
            binding.seekAudio.progress = binding.seekAudio.max
            binding.tvAudioCurrentTime.text = formatMediaDuration(durationMs)
        }
        preparedMp.setOnErrorListener { _, _, _ ->
            Toast.makeText(this, "音频播放失败，可尝试下载后用系统播放器打开", Toast.LENGTH_SHORT).show()
            binding.btnAudioPlayPause.text = "播放"
            true
        }

        binding.seekAudio.setOnSeekBarChangeListener(object : SeekBar.OnSeekBarChangeListener {
            override fun onProgressChanged(seekBar: SeekBar?, progress: Int, fromUser: Boolean) {
                if (fromUser) {
                    binding.tvAudioCurrentTime.text = formatMediaDuration(progress)
                }
            }
            override fun onStartTrackingTouch(seekBar: SeekBar?) {
                audioUserSeeking = true
            }
            override fun onStopTrackingTouch(seekBar: SeekBar?) {
                audioUserSeeking = false
                runCatching { audioPlayer?.seekTo(seekBar?.progress ?: 0) }
            }
        })

        binding.btnAudioPlayPause.setOnClickListener {
            val mp = audioPlayer ?: return@setOnClickListener
            runCatching {
                if (mp.isPlaying) {
                    mp.pause()
                    binding.btnAudioPlayPause.text = "播放"
                } else {
                    mp.start()
                    binding.btnAudioPlayPause.text = "暂停"
                }
            }.onFailure {
                binding.btnAudioPlayPause.text = "播放"
                Toast.makeText(this, "音频播放器状态异常，请重新打开预览", Toast.LENGTH_SHORT).show()
            }
        }

        // Auto-start playback for 1-tap audio listening experience
        preparedMp.start()
        binding.btnAudioPlayPause.text = "暂停"

        audioProgressJob?.cancel()
        audioProgressJob = scope.launch {
            while (isActive) {
                val mp = audioPlayer ?: break
                if (!audioUserSeeking && runCatching { mp.isPlaying }.getOrDefault(false)) {
                    val pos = runCatching { mp.currentPosition }.getOrDefault(0).coerceIn(0, binding.seekAudio.max)
                    binding.seekAudio.progress = pos
                    binding.tvAudioCurrentTime.text = formatMediaDuration(pos)
                }
                delay(250L)
            }
        }

        if (staleHit != null && remotePath.isNotBlank()) {
            launchAudioSwrRevalidate(staleHit)
        }
    }

    private fun launchAudioSwrRevalidate(staleHit: CacheLookupResult.Hit) {
        swrValidateJob?.cancel()
        val expectedPath = remotePath
        swrValidateJob = scope.launch {
            val outcome = withContext(Dispatchers.IO) {
                AgyChatApp.instance.localContentCache.singleFlight(
                    currentHostTag(),
                    expectedPath,
                    CacheVariant.ORIG
                ) {
                    fetchRemoteAudioZeroPlaintext(
                        srcRemotePath = expectedPath,
                        ifNoneMatch = staleHit.entry.etag.ifBlank { null },
                        knownSizeHint = staleHit.entry.plainSize
                    )
                }
            }
            if (outcome is RemoteAudioFetchOutcome.Ready) {
                runCatching { outcome.source.ds.close() }
            }
            if (isFinishing || isDestroyed || remotePath != expectedPath) return@launch
            when (outcome) {
                is RemoteAudioFetchOutcome.NotModified,
                is RemoteAudioFetchOutcome.Error -> Unit
                is RemoteAudioFetchOutcome.GoneOrForbidden -> {
                    showGoneOrForbiddenState()
                }
                is RemoteAudioFetchOutcome.Ready -> {
                    showSwrUpdateBanner {
                        cleanupActiveMediaResources()
                        loadFileContent(forceRefresh = outcome.noCache)
                    }
                }
            }
        }
    }

    private suspend fun loadVideoPreview(forceRefresh: Boolean = false, hasExistingVisual: Boolean = false) {
        if (!hasExistingVisual) {
            binding.tvLoadingHint.text = "正在加载视频..."
        }
        val ext = CodeHighlighter.extOf(fileName).ifBlank { "mp4" }
        val res = if (forceRefresh && hasExistingVisual && remotePath.isNotBlank()) {
            when (val check = withContext(Dispatchers.IO) {
                fetchRemoteToEphemeralAndCache(remotePath, MAX_VIDEO_PREVIEW_BYTES, ext, currentEtag.ifBlank { null })
            }) {
                is RemoteTempFetchOutcome.NotModified -> {
                    Toast.makeText(this, "已是最新版本", Toast.LENGTH_SHORT).show()
                    return
                }
                is RemoteTempFetchOutcome.GoneOrForbidden -> {
                    showGoneOrForbiddenState()
                    return
                }
                is RemoteTempFetchOutcome.Error -> {
                    Toast.makeText(this, "刷新失败：${check.message}", Toast.LENGTH_SHORT).show()
                    return
                }
                is RemoteTempFetchOutcome.Ok -> {
                    cleanupActiveMediaResources()
                    TempFileDownloadResult(check.file, check.byteSize, check.truncated, check.etag)
                }
            }
        } else {
            withContext(Dispatchers.IO) { downloadSourceToEphemeralFile(MAX_VIDEO_PREVIEW_BYTES, ext, forceRefresh) }
        }
        if (res.truncated) {
            deleteTempFileAsync(res.file)
            throw IOException("视频体积超过 80 MB，请点击右上角下载后用系统播放器观看")
        }
        mediaPreviewTempFile = res.file
        mediaPreviewByteSize = res.byteSize
        if (res.etag.isNotBlank()) currentEtag = res.etag

        binding.viewPreviewLoading.visibility = View.GONE
        binding.btnPreviewCopy.visibility = View.GONE
        binding.btnToggleMode.visibility = View.GONE
        updateTopBarRefreshVisibility()
        binding.videoPreviewContainer.visibility = View.VISIBLE
        binding.tvPreviewMeta.text = "${ext.uppercase(Locale.ROOT)} · ${formatSize(res.byteSize)}"

        val controller = MediaController(this)
        controller.setAnchorView(binding.videoPreviewView)
        binding.videoPreviewView.setMediaController(controller)
        binding.videoPreviewView.setOnPreparedListener { mp ->
            val dur = mp.duration.coerceAtLeast(0)
            val w = mp.videoWidth
            val h = mp.videoHeight
            val dim = if (w > 0 && h > 0) "${w}×${h} · " else ""
            binding.tvPreviewMeta.text = "${ext.uppercase(Locale.ROOT)} · $dim${formatMediaDuration(dur)} · ${formatSize(res.byteSize)}"
            binding.videoPreviewView.start()
        }
        binding.videoPreviewView.setOnErrorListener { _, _, _ ->
            Toast.makeText(this, "当前视频编码暂不支持内置播放，请点击右上角下载或分享后用系统播放器打开", Toast.LENGTH_LONG).show()
            true
        }
        binding.videoPreviewView.setVideoPath(res.file.absolutePath)

        val stale = res.staleHit
        if (stale != null && remotePath.isNotBlank()) {
            launchMediaSwrRevalidate(stale, MAX_VIDEO_PREVIEW_BYTES, ext) {
                cleanupActiveMediaResources()
                loadFileContent(forceRefresh = false)
            }
        }
    }

    private suspend fun loadPdfPreview(forceRefresh: Boolean = false, hasExistingVisual: Boolean = false) {
        if (!hasExistingVisual) {
            binding.tvLoadingHint.text = "正在加载 PDF 文档..."
        }
        val res = if (forceRefresh && hasExistingVisual && remotePath.isNotBlank()) {
            when (val check = withContext(Dispatchers.IO) {
                fetchRemoteToEphemeralAndCache(remotePath, MAX_PDF_PREVIEW_BYTES, "pdf", currentEtag.ifBlank { null })
            }) {
                is RemoteTempFetchOutcome.NotModified -> {
                    Toast.makeText(this, "已是最新版本", Toast.LENGTH_SHORT).show()
                    return
                }
                is RemoteTempFetchOutcome.GoneOrForbidden -> {
                    showGoneOrForbiddenState()
                    return
                }
                is RemoteTempFetchOutcome.Error -> {
                    Toast.makeText(this, "刷新失败：${check.message}", Toast.LENGTH_SHORT).show()
                    return
                }
                is RemoteTempFetchOutcome.Ok -> {
                    cleanupActiveMediaResources()
                    TempFileDownloadResult(check.file, check.byteSize, check.truncated, check.etag)
                }
            }
        } else {
            withContext(Dispatchers.IO) { downloadSourceToEphemeralFile(MAX_PDF_PREVIEW_BYTES, "pdf", forceRefresh) }
        }
        if (res.truncated) {
            deleteTempFileAsync(res.file)
            throw IOException("PDF 体积超过 40 MB，请点击右上角下载后使用系统文档应用查看")
        }
        mediaPreviewTempFile = res.file
        mediaPreviewByteSize = res.byteSize
        if (res.etag.isNotBlank()) currentEtag = res.etag

        val (pfd, renderer, totalPages) = withContext(Dispatchers.IO) {
            var localFd: ParcelFileDescriptor? = null
            var localRenderer: PdfRenderer? = null
            try {
                val fd = ParcelFileDescriptor.open(res.file, ParcelFileDescriptor.MODE_READ_ONLY)
                localFd = fd
                val r = PdfRenderer(fd)
                localRenderer = r
                val count = r.pageCount
                currentCoroutineContext().ensureActive()
                Triple(fd, r, count)
            } catch (t: Throwable) {
                runCatching { localRenderer?.close() }
                runCatching { localFd?.close() }
                throw t
            }
        }
        if (isFinishing || isDestroyed) {
            runCatching { renderer.close() }
            runCatching { pfd.close() }
            return
        }
        pdfPfd = pfd
        pdfRenderer = renderer
        val shownPages = totalPages.coerceAtMost(MAX_PDF_PREVIEW_PAGES)

        binding.viewPreviewLoading.visibility = View.GONE
        binding.btnPreviewCopy.visibility = View.GONE
        binding.btnToggleMode.visibility = View.GONE
        updateTopBarRefreshVisibility()
        binding.pdfPreviewContainer.visibility = View.VISIBLE
        binding.tvPreviewMeta.text = buildString {
            append("PDF · 共 $totalPages 页 · ${formatSize(res.byteSize)}")
            if (totalPages > MAX_PDF_PREVIEW_PAGES) append("（预览前 $MAX_PDF_PREVIEW_PAGES 页）")
        }

        val targetWidth = resources.displayMetrics.widthPixels.coerceIn(720, 1440)
        class PdfPageHolder(
            root: LinearLayout,
            val img: ImageView,
            val label: TextView
        ) : RecyclerView.ViewHolder(root) {
            var renderJob: Job? = null
        }

        binding.rvPdfPages.layoutManager = LinearLayoutManager(this)
        binding.rvPdfPages.adapter = object : RecyclerView.Adapter<PdfPageHolder>() {
            override fun getItemCount(): Int = shownPages
            override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): PdfPageHolder {
                val dp = resources.displayMetrics.density
                val box = LinearLayout(parent.context).apply {
                    orientation = LinearLayout.VERTICAL
                    layoutParams = RecyclerView.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT,
                        ViewGroup.LayoutParams.WRAP_CONTENT
                    ).apply { bottomMargin = (12 * dp).toInt() }
                }
                val img = ImageView(parent.context).apply {
                    id = View.generateViewId()
                    adjustViewBounds = true
                    scaleType = ImageView.ScaleType.FIT_CENTER
                    setBackgroundColor(Color.WHITE)
                    minimumHeight = (220 * dp).toInt()
                }
                val label = TextView(parent.context).apply {
                    id = View.generateViewId()
                    gravity = Gravity.CENTER
                    textSize = 11.5f
                    setTextColor(ContextCompat.getColor(parent.context, R.color.text_muted))
                    setPadding(0, (4 * dp).toInt(), 0, 0)
                }
                box.addView(img, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
                box.addView(label, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
                return PdfPageHolder(box, img, label)
            }

            override fun onBindViewHolder(holder: PdfPageHolder, position: Int) {
                holder.renderJob?.cancel()
                holder.renderJob = null
                holder.label.text = "第 ${position + 1} / $totalPages 页"
                holder.img.tag = position
                val cached = synchronized(pdfPageBitmaps) { pdfPageBitmaps[position] }
                if (cached != null && !cached.isRecycled) {
                    holder.img.setImageBitmap(cached)
                    return
                }
                holder.img.setImageDrawable(null)
                holder.renderJob = scope.launch {
                    val bmp = withContext(Dispatchers.IO) {
                        pdfMutex.withLock {
                            if (!isActive) return@withLock null
                            val hit = synchronized(pdfPageBitmaps) { pdfPageBitmaps[position] }
                            if (hit != null && !hit.isRecycled) return@withLock hit
                            val r = pdfRenderer ?: return@withLock null
                            if (position !in 0 until r.pageCount) return@withLock null
                            r.openPage(position).use { page ->
                                if (!isActive) return@withLock null
                                val scale = targetWidth.toFloat() / page.width.coerceAtLeast(1)
                                val h = (page.height * scale).toInt().coerceIn(200, 3200)
                                val b = Bitmap.createBitmap(targetWidth, h, Bitmap.Config.ARGB_8888)
                                Canvas(b).drawColor(Color.WHITE)
                                page.render(b, null, null, PdfRenderer.Page.RENDER_MODE_FOR_DISPLAY)
                                b
                            }
                        }
                    }
                    if (bmp != null && !isFinishing && !isDestroyed) {
                        synchronized(pdfPageBitmaps) { pdfPageBitmaps[position] = bmp }
                        if (holder.img.tag == position) {
                            holder.img.setImageBitmap(bmp)
                        }
                    }
                }
            }

            override fun onViewRecycled(holder: PdfPageHolder) {
                holder.renderJob?.cancel()
                holder.renderJob = null
                holder.img.setImageDrawable(null)
                super.onViewRecycled(holder)
            }
        }

        val stale = res.staleHit
        if (stale != null && remotePath.isNotBlank()) {
            launchMediaSwrRevalidate(stale, MAX_PDF_PREVIEW_BYTES, "pdf") {
                cleanupActiveMediaResources()
                loadFileContent(forceRefresh = false)
            }
        }
    }

    private fun launchMediaSwrRevalidate(
        staleHit: CacheLookupResult.Hit,
        maxBytes: Int,
        suffix: String,
        onApplyUpdated: () -> Unit
    ) {
        swrValidateJob?.cancel()
        val expectedPath = remotePath
        swrValidateJob = scope.launch {
            val outcome = withContext(Dispatchers.IO) {
                AgyChatApp.instance.localContentCache.singleFlight(
                    currentHostTag(),
                    expectedPath,
                    CacheVariant.ORIG
                ) {
                    fetchRemoteToEphemeralAndCache(
                        srcRemotePath = expectedPath,
                        maxBytes = maxBytes,
                        suffix = suffix,
                        ifNoneMatch = staleHit.entry.etag.ifBlank { null }
                    )
                }
            }
            if (isFinishing || isDestroyed || remotePath != expectedPath) {
                if (outcome is RemoteTempFetchOutcome.Ok) deleteTempFileAsync(outcome.file)
                return@launch
            }
            when (outcome) {
                is RemoteTempFetchOutcome.NotModified,
                is RemoteTempFetchOutcome.Error -> Unit
                is RemoteTempFetchOutcome.GoneOrForbidden -> {
                    showGoneOrForbiddenState()
                }
                is RemoteTempFetchOutcome.Ok -> {
                    deleteTempFileAsync(outcome.file)
                    if (!outcome.truncated) {
                        showSwrUpdateBanner {
                            if (outcome.noCache) {
                                loadFileContent(forceRefresh = true)
                            } else {
                                onApplyUpdated()
                            }
                        }
                    }
                }
            }
        }
    }

    private suspend fun readLocalUriBytesCapped(
        srcLocalUriStr: String,
        maxBytes: Int
    ): ReadResult {
        if (srcLocalUriStr.isNotBlank()) {
            val uri = Uri.parse(srcLocalUriStr)
            contentResolver.openInputStream(uri)?.use { input ->
                val baos = ByteArrayOutputStream()
                val buf = ByteArray(16 * 1024)
                var total = 0
                var truncated = false
                while (true) {
                    currentCoroutineContext().ensureActive()
                    val n = input.read(buf)
                    if (n <= 0) break
                    val remaining = maxBytes - total
                    if (n > remaining) {
                        if (remaining > 0) baos.write(buf, 0, remaining)
                        truncated = true
                        break
                    }
                    baos.write(buf, 0, n)
                    total += n
                }
                return ReadResult(baos.toByteArray(), truncated)
            } ?: throw IOException("无法读取本地文件")
        }
        throw IOException("未指定文件路径")
    }

    private fun renderTextContent() {
        if (isMarkdownFile && showMarkdownRendered) {
            binding.btnToggleMode.text = "源码"
            binding.scrollCodeVertical.visibility = View.GONE
            binding.scrollMarkdown.visibility = View.VISIBLE
            renderMarkdownBlocks(rawText)
        } else {
            if (isMarkdownFile) {
                binding.btnToggleMode.text = "渲染"
            }
            binding.scrollMarkdown.visibility = View.GONE
            binding.scrollCodeVertical.visibility = View.VISIBLE
            val cached = highlightedCache
            if (cached != null) {
                binding.tvCodeBody.text = cached
            } else {
                binding.tvCodeBody.text = rawText
                val isNight = ThemeHelper.isNightMode(this)
                scope.launch {
                    val highlighted = withContext(Dispatchers.Default) {
                        CodeHighlighter.highlightWithLineNumbers(rawText, fileName, isNight)
                    }
                    highlightedCache = highlighted
                    binding.tvCodeBody.text = highlighted
                }
            }
        }
    }

    private fun renderMarkdownBlocks(markdown: String) {
        val container = binding.llMarkdownBlocks
        container.removeAllViews()
        val dp = resources.displayMetrics.density
        val onCopy: (String) -> Unit = { txt ->
            val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
            cm.setPrimaryClip(ClipData.newPlainText("markdown", txt))
            Toast.makeText(this, "已复制到剪贴板", Toast.LENGTH_SHORT).show()
        }
        val onOpenUrl: (String) -> Unit = { url ->
            runCatching { startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url))) }
        }
        val segments = MarkdownRichSegmenter.splitSegments(markdown)
        segments.forEachIndexed { idx, seg ->
            val topMarginPx = if (idx > 0) (10 * dp).toInt() else 0
            when (seg) {
                is MarkdownRichSegmenter.Segment.Prose -> {
                    val tv = android.widget.TextView(this).apply {
                        setTextColor(ContextCompat.getColor(this@FilePreviewActivity, R.color.text_primary))
                        highlightColor = ContextCompat.getColor(this@FilePreviewActivity, R.color.text_highlight)
                        textSize = 15f
                        setLineSpacing(0f, 1.35f)
                        setTextIsSelectable(true)
                    }
                    markwon.setMarkdown(tv, seg.markdown)
                    SelectableLinkMovementMethod.applyTo(tv, onOpenUrl)
                    container.addView(
                        tv,
                        android.widget.LinearLayout.LayoutParams(
                            android.view.ViewGroup.LayoutParams.MATCH_PARENT,
                            android.view.ViewGroup.LayoutParams.WRAP_CONTENT
                        ).apply { topMargin = topMarginPx }
                    )
                }
                is MarkdownRichSegmenter.Segment.Code -> {
                    val card = android.widget.LinearLayout(this).apply {
                        orientation = android.widget.LinearLayout.VERTICAL
                        setBackgroundResource(R.drawable.bg_code_card)
                    }
                    val header = android.widget.LinearLayout(this).apply {
                        orientation = android.widget.LinearLayout.HORIZONTAL
                        gravity = android.view.Gravity.CENTER_VERTICAL
                        setBackgroundColor(ContextCompat.getColor(this@FilePreviewActivity, R.color.bg_code_header))
                        setPadding((10 * dp).toInt(), (5 * dp).toInt(), (10 * dp).toInt(), (5 * dp).toInt())
                    }
                    header.addView(
                        android.widget.TextView(this).apply {
                            text = seg.lang.ifBlank { "CODE" }.uppercase(Locale.US)
                            textSize = 10.5f
                            setTextColor(ContextCompat.getColor(this@FilePreviewActivity, R.color.text_muted))
                        },
                        android.widget.LinearLayout.LayoutParams(0, android.view.ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
                    )
                    header.addView(
                        android.widget.TextView(this).apply {
                            text = "复制"
                            textSize = 11.5f
                            setTextColor(ContextCompat.getColor(this@FilePreviewActivity, R.color.accent_blue))
                            setPadding((8 * dp).toInt(), (2 * dp).toInt(), (4 * dp).toInt(), (2 * dp).toInt())
                            setOnClickListener { onCopy(seg.code) }
                        }
                    )
                    card.addView(header)
                    val hScroll = android.widget.HorizontalScrollView(this).apply {
                        isHorizontalScrollBarEnabled = true
                        addView(android.widget.TextView(this@FilePreviewActivity).apply {
                            text = seg.code
                            typeface = android.graphics.Typeface.MONOSPACE
                            textSize = 12.5f
                            setLineSpacing(0f, 1.25f)
                            setTextColor(ContextCompat.getColor(this@FilePreviewActivity, R.color.text_code_block))
                            highlightColor = ContextCompat.getColor(this@FilePreviewActivity, R.color.text_highlight)
                            setTextIsSelectable(true)
                            setPadding((11 * dp).toInt(), (8 * dp).toInt(), (11 * dp).toInt(), (10 * dp).toInt())
                        })
                    }
                    card.addView(hScroll)
                    container.addView(
                        card,
                        android.widget.LinearLayout.LayoutParams(
                            android.view.ViewGroup.LayoutParams.MATCH_PARENT,
                            android.view.ViewGroup.LayoutParams.WRAP_CONTENT
                        ).apply { topMargin = topMarginPx }
                    )
                }
                is MarkdownRichSegmenter.Segment.Table -> {
                    val tableCard = MarkdownTableRenderer.createTableCard(
                        context = this,
                        table = seg,
                        markwon = markwon,
                        onOpenUrl = onOpenUrl,
                        onCopyMarkdown = onCopy
                    )
                    container.addView(
                        tableCard,
                        android.widget.LinearLayout.LayoutParams(
                            android.view.ViewGroup.LayoutParams.MATCH_PARENT,
                            android.view.ViewGroup.LayoutParams.WRAP_CONTENT
                        ).apply { topMargin = topMarginPx }
                    )
                }
            }
        }
    }

    private fun copyFullText() {
        if (rawText.isEmpty()) return
        val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        cm.setPrimaryClip(ClipData.newPlainText(fileName, rawText))
        Toast.makeText(this, "已复制全文到剪贴板", Toast.LENGTH_SHORT).show()
    }

    private fun captureCurrentSnapshot(): ShareFileSnapshot {
        if (galleryItems.size > 1) {
            binding.rvImagePager.stopScroll()
            val ready = galleryStates[currentGalleryIndex] as? GalleryPageState.Ready
            return ShareFileSnapshot(
                fileName = fileName,
                remotePath = remotePath,
                localUriStr = localUriStr,
                loadedBytes = null,
                loadedTruncated = false,
                tempFile = ready?.tempFile,
                knownByteSize = ready?.byteSize ?: -1L
            )
        }
        return ShareFileSnapshot(
            fileName = fileName,
            remotePath = remotePath,
            localUriStr = localUriStr,
            loadedBytes = loadedBytes,
            loadedTruncated = loadedTruncated,
            tempFile = mediaPreviewTempFile,
            knownByteSize = if (mediaPreviewByteSize >= 0L) mediaPreviewByteSize else (loadedBytes?.size?.toLong() ?: -1L)
        )
    }

    private fun shareCurrentFile(explicitSnap: ShareFileSnapshot? = null) {
        if (isSharing) return
        val snap = explicitSnap ?: captureCurrentSnapshot()
        if (snap.loadedBytes == null && snap.tempFile == null && snap.localUriStr.isBlank() && snap.remotePath.isBlank()) {
            Toast.makeText(this, "文件尚未加载完成", Toast.LENGTH_SHORT).show()
            return
        }
        isSharing = true
        binding.btnPreviewShare.isEnabled = false
        val hasReadyCache = !snap.loadedTruncated && (snap.loadedBytes != null || snap.tempFile?.isFile == true)
        val needFullDownload = !hasReadyCache
        if (needFullDownload && snap.remotePath.isNotBlank()) {
            Toast.makeText(this, "正在准备完整文件用于分享...", Toast.LENGTH_SHORT).show()
        }
        scope.launch {
            try {
                val outFile = withContext(Dispatchers.IO) { prepareShareFile(snap, needFullDownload) }
                if (isFinishing || isDestroyed) return@launch
                val ext = outFile.extension.lowercase(Locale.ROOT)
                val mime = MimeTypeMap.getSingleton().getMimeTypeFromExtension(ext) ?: when {
                    forceImage || CodeHighlighter.isImage(outFile.name) -> "image/*"
                    CodeHighlighter.isPreviewableText(outFile.name) -> "text/plain"
                    else -> "application/octet-stream"
                }
                val contentUri = FileProvider.getUriForFile(
                    this@FilePreviewActivity,
                    "${packageName}.fileprovider",
                    outFile
                )
                val shareIntent = Intent(Intent.ACTION_SEND).apply {
                    type = mime
                    putExtra(Intent.EXTRA_STREAM, contentUri)
                    putExtra(Intent.EXTRA_SUBJECT, outFile.name)
                    clipData = ClipData.newUri(contentResolver, outFile.name, contentUri)
                    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                }
                val chooser = Intent.createChooser(shareIntent, "分享 ${outFile.name}").apply {
                    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                }
                startActivity(chooser)
            } catch (ce: CancellationException) {
                throw ce
            } catch (t: Throwable) {
                if (!isFinishing && !isDestroyed) {
                    Toast.makeText(this@FilePreviewActivity, "分享失败：${t.message}", Toast.LENGTH_LONG).show()
                }
            } finally {
                isSharing = false
                if (!isFinishing && !isDestroyed) {
                    binding.btnPreviewShare.isEnabled = true
                }
            }
        }
    }

    private fun prepareShareFile(snap: ShareFileSnapshot, needFullDownload: Boolean): File {
        val sharedDir = File(cacheDir, "shared").apply { mkdirs() }
        // Evict stale temporary shared files older than 2 hours.
        val cutoff = System.currentTimeMillis() - 2L * 3600L * 1000L
        sharedDir.listFiles()?.forEach { f ->
            if (f.isFile && f.lastModified() < cutoff) {
                runCatching { f.delete() }
            }
        }
        val safeName = snap.fileName
            .substringAfterLast('/')
            .substringAfterLast('\\')
            .replace(Regex("""[<>:"/\\|?*\x00-\x1F]"""), "_")
            .trim()
            .let { if (it.isBlank() || it == "." || it == "..") "shared_file.txt" else it }
        val outFile = File(sharedDir, safeName)
        if (!outFile.canonicalPath.startsWith(sharedDir.canonicalPath + File.separator)) {
            throw IOException("非法文件名")
        }
        val tempCached = snap.tempFile
        if (!needFullDownload && tempCached != null && tempCached.isFile) {
            tempCached.inputStream().use { input ->
                FileOutputStream(outFile).use { output -> input.copyTo(output) }
            }
            return outFile
        }
        val cached = snap.loadedBytes
        if (!needFullDownload && cached != null) {
            FileOutputStream(outFile).use { it.write(cached) }
            return outFile
        }
        // Reuse encrypted ORIG cache when complete (never used if loadedTruncated == true).
        if (!snap.loadedTruncated && snap.remotePath.isNotBlank()) {
            val cache = AgyChatApp.instance.localContentCache
            val hit = cache.lookup(
                hostTag = currentHostTag(),
                remotePath = snap.remotePath,
                variant = CacheVariant.ORIG
            )
            if (hit is CacheLookupResult.Hit) {
                val exported = runCatching {
                    FileOutputStream(outFile).use { fos -> cache.readDecryptedToStream(hit, fos) }
                }.getOrDefault(-1L)
                if (exported > 0L) {
                    return outFile
                }
                runCatching { outFile.delete() }
            }
        }
        if (snap.localUriStr.isNotBlank()) {
            contentResolver.openInputStream(Uri.parse(snap.localUriStr))?.use { input ->
                FileOutputStream(outFile).use { output -> input.copyTo(output) }
            } ?: throw IOException("无法读取本地文件")
            return outFile
        }
        if (snap.remotePath.isNotBlank()) {
            try {
                AgyChatApp.instance.api.downloadFile(
                    remotePath = snap.remotePath,
                    outputFactory = { _, _ -> FileOutputStream(outFile) },
                    onProgress = { _, _ -> },
                    hostTag = HostTag(boundHostId, boundEpoch)
                )
            } catch (t: Throwable) {
                runCatching { outFile.delete() }
                throw t
            }
            return outFile
        }
        throw IOException("无可用文件源")
    }

    private fun showPreviewMoreMenu() {
        val snap = captureCurrentSnapshot()
        val fileItems = mutableListOf<GlobalMoreSheetHelper.MenuItem>()
        if (snap.remotePath.isNotBlank()) {
            fileItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "重新获取最新版本",
                    subtitle = "忽略本地缓存校验并拉取电脑端最新内容"
                ) { onManualForceRefresh() }
            )
            if (allowQuote) {
                fileItems.add(
                    GlobalMoreSheetHelper.MenuItem.Action(
                        title = "引用路径到对话",
                        subtitle = "一键将电脑文件路径插入对话输入框"
                    ) {
                        setResult(
                            RESULT_OK,
                            Intent().apply {
                                putExtra(EXTRA_HOST_ID, boundHostId)
                                putExtra(EXTRA_QUOTED_PATH, snap.remotePath)
                            }
                        )
                        finish()
                    }
                )
            }
            fileItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "复制电脑路径",
                    subtitle = snap.remotePath
                ) {
                    val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                    cm.setPrimaryClip(ClipData.newPlainText("remote_path", snap.remotePath))
                    Toast.makeText(this, "已复制电脑路径", Toast.LENGTH_SHORT).show()
                }
            )
            fileItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "保存到下载目录",
                    subtitle = "保存至手机 Download/iFlyTerm/"
                ) { saveRemoteFileToDownloads(snap) }
            )
        }
        if (rawText.isNotEmpty()) {
            fileItems.add(
                GlobalMoreSheetHelper.MenuItem.Action(
                    title = "复制全文内容"
                ) { copyFullText() }
            )
        }
        fileItems.add(
            GlobalMoreSheetHelper.MenuItem.Action(
                title = "分享文件"
            ) { shareCurrentFile(snap) }
        )
        fileItems.add(
            GlobalMoreSheetHelper.MenuItem.Action(
                title = "下载管理",
                subtitle = "查看断点下载进度与本地文件"
            ) {
                GlobalMoreSheetHelper.launchActivityFromMore(this) {
                    startActivity(Intent(this, DownloadManagerActivity::class.java))
                }
            }
        )

        GlobalMoreSheetHelper.show(
            context = this,
            scope = scope,
            pageSubtitle = "文件预览 · ${snap.fileName}",
            pageGroups = listOf(
                GlobalMoreSheetHelper.MenuGroup(title = "当前文件", items = fileItems)
            ),
            includeDownloadsShortcut = false,
            routeKey = "more_file_preview",
            isRoot = true,
            reopenProvider = { showPreviewMoreMenu() }
        )
    }

    private fun saveRemoteFileToDownloads(explicitSnap: ShareFileSnapshot? = null) {
        val snap = explicitSnap ?: captureCurrentSnapshot()
        if (snap.remotePath.isBlank()) return
        val knownBytes = when {
            !snap.loadedTruncated && snap.knownByteSize > 0L -> snap.knownByteSize
            !snap.loadedTruncated && snap.tempFile?.isFile == true -> snap.tempFile.length()
            !snap.loadedTruncated && snap.loadedBytes != null -> snap.loadedBytes.size.toLong()
            else -> AgyChatApp.instance.api.getCachedFileSize(boundHostId, snap.remotePath)?.takeIf { it > 0L } ?: -1L
        }
        val task = DownloadTaskStore.enqueue(this, snap.remotePath, snap.fileName, knownBytes)
        val tip = if (task.downloadedBytes > 0L) {
            "继续断点续传：${task.fileName}（已下 ${DownloadTaskStore.formatBytes(task.downloadedBytes)}）"
        } else {
            "已加入后台下载：${task.fileName}"
        }
        Snackbar.make(binding.rootPreview, tip, Snackbar.LENGTH_LONG)
            .setAction("下载管理") {
                startActivity(Intent(this, DownloadManagerActivity::class.java))
            }
            .show()
    }

    private fun formatSize(bytes: Long): String = when {
        bytes >= 1024L * 1024L -> String.format(Locale.US, "%.2f MB", bytes / (1024.0 * 1024.0))
        bytes >= 1024L -> String.format(Locale.US, "%.1f KB", bytes / 1024.0)
        else -> "$bytes B"
    }
}
