package io.qzz.ifly.agychat

import android.content.ClipData
import android.content.ClipboardManager
import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.pdf.PdfRenderer
import android.media.AudioAttributes
import android.media.MediaPlayer
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.os.ParcelFileDescriptor
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.webkit.MimeTypeMap
import android.widget.FrameLayout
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
import androidx.core.view.WindowInsetsControllerCompat
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.PagerSnapHelper
import androidx.recyclerview.widget.RecyclerView
import io.noties.markwon.AbstractMarkwonPlugin
import io.noties.markwon.Markwon
import io.noties.markwon.MarkwonConfiguration
import io.noties.markwon.ext.strikethrough.StrikethroughPlugin
import com.google.android.material.snackbar.Snackbar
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
import java.io.FileOutputStream
import java.io.IOException
import java.nio.charset.StandardCharsets
import java.util.Collections
import java.util.Locale
import java.util.UUID
import java.util.concurrent.atomic.AtomicReference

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
        private const val STATE_GALLERY_INDEX = "state_gallery_index"
        private const val MAX_GALLERY_ITEMS = 24
        private const val MAX_GALLERY_PREFETCH_DISTANCE = 1
        private const val MAX_TEXT_PREVIEW_BYTES = 1024 * 1024 // 1 MB cap for smooth mobile rendering
        private const val MAX_IMAGE_PREVIEW_BYTES = 12 * 1024 * 1024 // 12 MB cap for safe image decoding
        private const val MAX_AUDIO_PREVIEW_BYTES = 50 * 1024 * 1024 // 50 MB cap for audio preview
        private const val MAX_VIDEO_PREVIEW_BYTES = 80 * 1024 * 1024 // 80 MB cap for video preview
        private const val MAX_PDF_PREVIEW_BYTES = 40 * 1024 * 1024 // 40 MB cap for PDF preview
        private const val MAX_PDF_PREVIEW_PAGES = 40
        private const val MAX_SINGLE_IMAGE_EDGE_PX = 2560
        private const val MAX_GALLERY_IMAGE_EDGE_PX = 2048
        private const val MAX_GALLERY_IMAGE_PIXELS = 4_200_000
        private const val PREVIEW_TMP_DIR = "preview_tmp"
        private val previewCleanupScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    }

    private data class ReadResult(val bytes: ByteArray, val truncated: Boolean)

    private data class TempFileDownloadResult(
        val file: File,
        val byteSize: Long,
        val truncated: Boolean
    )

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
            val tempFile: File?
        ) : GalleryPageState()
        data class Error(val message: String) : GalleryPageState()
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
    private var imageBaseMeta: String = ""
    private var rawText: String = ""
    private var loadedBytes: ByteArray? = null
    private var loadedTruncated: Boolean = false
    private var isSharing: Boolean = false
    private var isMarkdownFile: Boolean = false
    private var showMarkdownRendered: Boolean = true
    private var highlightedCache: CharSequence? = null

    // Rich media (audio / video / PDF) preview state
    private var mediaPreviewTempFile: File? = null
    private var mediaPreviewByteSize: Long = -1L
    private var audioPlayer: MediaPlayer? = null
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
    private var galleryAdapter: ImageGalleryAdapter? = null
    private val galleryStates = HashMap<Int, GalleryPageState>()
    private val galleryLoadJobs = HashMap<Int, Job>()
    private var loadFileJob: Job? = null
    private val previewTempFiles = Collections.synchronizedSet(LinkedHashSet<File>())

    private fun deleteTempFileAsync(file: File?) {
        if (file == null) return
        previewTempFiles.remove(file)
        previewCleanupScope.launch {
            runCatching { file.delete() }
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
        binding = ActivityFilePreviewBinding.inflate(layoutInflater)
        setContentView(binding.root)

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
        binding.btnPreviewRetry.setOnClickListener { loadFileContent() }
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
            loadFileContent()
        }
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
        audioProgressJob?.cancel()
        audioProgressJob = null
        runCatching {
            audioPlayer?.let { mp ->
                if (mp.isPlaying) mp.stop()
                mp.release()
            }
        }
        audioPlayer = null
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
        val restoredIdx = savedInstanceState?.getInt(STATE_GALLERY_INDEX, -1) ?: -1
        val explicitIdx = intent.getIntExtra(EXTRA_GALLERY_INDEX, -1)
        val explicitMatchesTarget = explicitIdx in built.indices && (
            (remotePath.isNotBlank() && built[explicitIdx].remotePath == remotePath) ||
                (localUriStr.isNotBlank() && built[explicitIdx].localUriStr == localUriStr) ||
                (remotePath.isBlank() && localUriStr.isBlank())
            )
        currentGalleryIndex = when {
            restoredIdx in built.indices -> restoredIdx
            explicitMatchesTarget -> explicitIdx
            remotePath.isNotBlank() -> built.indexOfFirst { it.remotePath == remotePath }.takeIf { it >= 0 }
                ?: explicitIdx.coerceIn(0, built.lastIndex)
            localUriStr.isNotBlank() -> built.indexOfFirst { it.localUriStr == localUriStr }.takeIf { it >= 0 }
                ?: explicitIdx.coerceIn(0, built.lastIndex)
            explicitIdx in built.indices -> explicitIdx
            else -> 0
        }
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

        binding.tvPreviewTitle.text = fileName
        binding.btnPreviewDownload.visibility = if (remotePath.isNotBlank()) View.VISIBLE else View.GONE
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
        notifyLoading: Boolean = false
    ) {
        if (index !in galleryItems.indices) return
        val existing = galleryStates[index]
        if (!forceRetry && (existing is GalleryPageState.Ready || galleryLoadJobs[index]?.isActive == true)) {
            return
        }
        galleryLoadJobs[index]?.cancel()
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

        val item = galleryItems[index]
        var job: Job? = null
        job = scope.launch {
            var downloadedTempFile: File? = null
            try {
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
                    val dlRes = withContext(Dispatchers.IO) {
                        downloadRemoteImageToTempFile(item.remotePath, MAX_IMAGE_PREVIEW_BYTES)
                    }
                    downloadedTempFile = dlRes.file
                    if (dlRes.truncated) {
                        deleteTempFileAsync(dlRes.file)
                        downloadedTempFile = null
                        throw IOException("图片超过 12 MB，请点击右上角下载保存后查看")
                    }
                    val bmp = withContext(Dispatchers.Default) {
                        ChatImageHelper.decodeOrientedBitmapFromUri(
                            this@FilePreviewActivity,
                            Uri.fromFile(dlRes.file),
                            MAX_GALLERY_IMAGE_EDGE_PX,
                            MAX_GALLERY_IMAGE_PIXELS
                        )
                    }
                    if (bmp == null) {
                        deleteTempFileAsync(dlRes.file)
                        downloadedTempFile = null
                        throw IOException("无法解码该图片格式")
                    }
                    GalleryPageState.Ready(bmp, item.displayName, dlRes.byteSize, dlRes.file)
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
                downloadedTempFile = null
                safeNotifyGalleryItemChanged(index)
                if (index == currentGalleryIndex) {
                    fileName = item.displayName
                    loadedBytes = null
                    loadedTruncated = false
                    binding.tvPreviewTitle.text = fileName
                    updateGalleryHeaderMeta(index, 1f)
                }
                evictDistantGalleryCache(currentGalleryIndex)
            } catch (e: CancellationException) {
                deleteTempFileAsync(downloadedTempFile)
                throw e
            } catch (t: Throwable) {
                deleteTempFileAsync(downloadedTempFile)
                if (isFinishing || isDestroyed || t is HostSwitchingException) return@launch
                galleryStates[index] = GalleryPageState.Error(t.message.orEmpty().ifBlank { "图片加载失败" })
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

    private fun loadFileContent() {
        loadFileJob?.cancel()
        binding.viewPreviewLoading.visibility = View.VISIBLE
        binding.pbPreviewLoading.visibility = View.VISIBLE
        binding.btnPreviewRetry.visibility = View.GONE
        binding.tvLoadingHint.text = "正在读取文件内容..."
        binding.tvLoadingHint.setTextColor(ContextCompat.getColor(this, R.color.text_secondary))
        binding.tvPreviewMeta.text = "加载中..."
        binding.scrollMarkdown.visibility = View.GONE
        binding.scrollCodeVertical.visibility = View.GONE
        binding.imagePreviewContainer.visibility = View.GONE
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
                    loadAudioPreview()
                    return@launch
                }
                if (isVideo) {
                    loadVideoPreview()
                    return@launch
                }
                if (isPdf) {
                    loadPdfPreview()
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
                val readRes = withContext(Dispatchers.IO) { readFileBytesCapped(maxBytes) }
                val bytes = readRes.bytes
                loadedBytes = bytes
                loadedTruncated = readRes.truncated
                binding.viewPreviewLoading.visibility = View.GONE

                if (isImg) {
                    if (readRes.truncated) {
                        throw IOException("图片体积超过 12 MB，请点击右上角下载保存后使用系统相册查看")
                    }
                    val bmp = withContext(Dispatchers.Default) {
                        ChatImageHelper.decodeOrientedBitmap(bytes, MAX_SINGLE_IMAGE_EDGE_PX)
                    }
                    if (bmp != null) {
                        showImageBitmap(bmp, bytes.size.toLong())
                        return@launch
                    } else if (forceImage || localMime.startsWith("image/", ignoreCase = true)) {
                        throw IOException("无法解码该图片格式")
                    }
                }

                val truncated = readRes.truncated
                rawText = String(bytes, StandardCharsets.UTF_8)
                val lineCount = rawText.count { it == '\n' } + 1
                val ext = CodeHighlighter.extOf(fileName).uppercase(Locale.ROOT).ifBlank { "TEXT" }
                binding.tvPreviewMeta.text = buildString {
                    append("$ext · $lineCount 行 · ${formatSize(bytes.size.toLong())}")
                    if (truncated) append("（已截断前 1MB）")
                }

                if (isMarkdownFile) {
                    binding.btnToggleMode.visibility = View.VISIBLE
                    showMarkdownRendered = true
                } else {
                    binding.btnToggleMode.visibility = View.GONE
                    showMarkdownRendered = false
                }
                renderTextContent()
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (isFinishing || isDestroyed || t is HostSwitchingException) return@launch
                binding.viewPreviewLoading.visibility = View.VISIBLE
                binding.pbPreviewLoading.visibility = View.GONE
                binding.tvLoadingHint.text = "加载失败：${t.message.orEmpty().ifBlank { "无法读取文件内容" }}"
                binding.tvLoadingHint.setTextColor(ContextCompat.getColor(this@FilePreviewActivity, R.color.status_red_text))
                binding.btnPreviewRetry.visibility = View.VISIBLE
                binding.tvPreviewMeta.text = "加载失败"
            }
        }
    }

    private class PreviewCapReachedException : IOException("preview_cap_reached")

    private fun showImageBitmap(bmp: android.graphics.Bitmap, byteSize: Long) {
        imageBaseMeta = if (byteSize >= 0L) {
            "${bmp.width}×${bmp.height} · ${formatSize(byteSize)}"
        } else {
            "${bmp.width}×${bmp.height}"
        }
        binding.tvPreviewMeta.text = imageBaseMeta
        binding.btnPreviewCopy.visibility = View.GONE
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

    private suspend fun readFileBytesCapped(maxBytes: Int): ReadResult =
        readFileBytesCappedForSource(remotePath, localUriStr, maxBytes)

    private suspend fun downloadRemoteCappedToStream(
        srcRemotePath: String,
        maxBytes: Int,
        targetOut: java.io.OutputStream
    ): Pair<Long, Boolean> {
        val parentJob = currentCoroutineContext()[Job]
        val activeCallRef = AtomicReference<okhttp3.Call?>(null)
        val cancelHandle = parentJob?.invokeOnCompletion {
            activeCallRef.get()?.cancel()
        }
        var truncated = false
        var written = 0L
        val cappedOut = object : java.io.OutputStream() {
            override fun write(b: Int) {
                if (parentJob?.isActive == false) {
                    activeCallRef.get()?.cancel()
                    throw CancellationException("preview_download_cancelled")
                }
                if (written >= maxBytes) {
                    truncated = true
                    activeCallRef.get()?.cancel()
                    throw PreviewCapReachedException()
                }
                targetOut.write(b)
                written++
            }

            override fun write(b: ByteArray, off: Int, len: Int) {
                if (parentJob?.isActive == false) {
                    activeCallRef.get()?.cancel()
                    throw CancellationException("preview_download_cancelled")
                }
                val remaining = (maxBytes.toLong() - written).toInt()
                if (len > remaining) {
                    if (remaining > 0) {
                        targetOut.write(b, off, remaining)
                        written += remaining
                    }
                    truncated = true
                    activeCallRef.get()?.cancel()
                    throw PreviewCapReachedException()
                }
                targetOut.write(b, off, len)
                written += len
            }
        }
        try {
            AgyChatApp.instance.api.downloadFile(
                remotePath = srcRemotePath,
                outputFactory = { _, _ -> cappedOut },
                onProgress = { _, _ -> },
                onCallCreated = { call ->
                    activeCallRef.set(call)
                    if (parentJob?.isActive == false) {
                        call.cancel()
                    }
                },
                hostTag = HostTag(boundHostId, boundEpoch)
            )
        } catch (ce: CancellationException) {
            throw ce
        } catch (_: PreviewCapReachedException) {
            // Intentionally stopped early once preview cap reached.
        } catch (t: Throwable) {
            currentCoroutineContext().ensureActive()
            if (!truncated) throw t
        } finally {
            cancelHandle?.dispose()
        }
        return written to truncated
    }

    private suspend fun downloadSourceToTempFile(maxBytes: Int, suffix: String): TempFileDownloadResult {
        val tmpDir = File(cacheDir, PREVIEW_TMP_DIR).apply { mkdirs() }
        val safeSuffix = suffix.filter { it.isLetterOrDigit() }.lowercase(Locale.ROOT).ifBlank { "bin" }
        val tmpFile = File(tmpDir, "media_${UUID.randomUUID().toString().replace("-", "")}.$safeSuffix")
        previewTempFiles.add(tmpFile)
        try {
            if (localUriStr.isNotBlank()) {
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
            }
            if (remotePath.isNotBlank()) {
                val (written, truncated) = FileOutputStream(tmpFile).use { fos ->
                    downloadRemoteCappedToStream(remotePath, maxBytes, fos)
                }
                return TempFileDownloadResult(tmpFile, written, truncated)
            }
            throw IOException("未指定文件路径")
        } catch (t: Throwable) {
            previewTempFiles.remove(tmpFile)
            runCatching { tmpFile.delete() }
            throw t
        }
    }

    private fun formatMediaDuration(ms: Int): String {
        val totalSec = (ms / 1000).coerceAtLeast(0)
        val min = totalSec / 60
        val sec = totalSec % 60
        return String.format(Locale.US, "%02d:%02d", min, sec)
    }

    private suspend fun loadAudioPreview() {
        binding.tvLoadingHint.text = "正在加载音频..."
        val ext = CodeHighlighter.extOf(fileName).ifBlank { "mp3" }
        val res = withContext(Dispatchers.IO) { downloadSourceToTempFile(MAX_AUDIO_PREVIEW_BYTES, ext) }
        if (res.truncated) {
            throw IOException("音频体积超过 50 MB，请点击右上角下载后用系统播放器收听")
        }
        mediaPreviewTempFile = res.file
        mediaPreviewByteSize = res.byteSize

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
                    setDataSource(res.file.absolutePath)
                    prepare()
                }
                currentCoroutineContext().ensureActive()
                mp
            } catch (t: Throwable) {
                runCatching { localMp?.release() }
                throw t
            }
        }
        if (isFinishing || isDestroyed) {
            runCatching { preparedMp.release() }
            return
        }
        audioPlayer = preparedMp
        val durationMs = preparedMp.duration.coerceAtLeast(0)

        binding.viewPreviewLoading.visibility = View.GONE
        binding.btnPreviewCopy.visibility = View.GONE
        binding.btnToggleMode.visibility = View.GONE
        binding.audioPreviewContainer.visibility = View.VISIBLE
        binding.tvAudioFileName.text = fileName
        binding.tvAudioTotalTime.text = formatMediaDuration(durationMs)
        binding.tvAudioCurrentTime.text = "00:00"
        binding.seekAudio.max = durationMs.coerceAtLeast(1)
        binding.seekAudio.progress = 0
        binding.tvPreviewMeta.text = "${ext.uppercase(Locale.ROOT)} · ${formatMediaDuration(durationMs)} · ${formatSize(res.byteSize)}"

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
    }

    private suspend fun loadVideoPreview() {
        binding.tvLoadingHint.text = "正在加载视频..."
        val ext = CodeHighlighter.extOf(fileName).ifBlank { "mp4" }
        val res = withContext(Dispatchers.IO) { downloadSourceToTempFile(MAX_VIDEO_PREVIEW_BYTES, ext) }
        if (res.truncated) {
            throw IOException("视频体积超过 80 MB，请点击右上角下载后用系统播放器观看")
        }
        mediaPreviewTempFile = res.file
        mediaPreviewByteSize = res.byteSize

        binding.viewPreviewLoading.visibility = View.GONE
        binding.btnPreviewCopy.visibility = View.GONE
        binding.btnToggleMode.visibility = View.GONE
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
    }

    private suspend fun loadPdfPreview() {
        binding.tvLoadingHint.text = "正在加载 PDF 文档..."
        val res = withContext(Dispatchers.IO) { downloadSourceToTempFile(MAX_PDF_PREVIEW_BYTES, "pdf") }
        if (res.truncated) {
            throw IOException("PDF 体积超过 40 MB，请点击右上角下载后使用系统文档应用查看")
        }
        mediaPreviewTempFile = res.file
        mediaPreviewByteSize = res.byteSize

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
    }

    private suspend fun downloadRemoteImageToTempFile(
        srcRemotePath: String,
        maxBytes: Int
    ): TempFileDownloadResult {
        val tmpDir = File(cacheDir, PREVIEW_TMP_DIR).apply { mkdirs() }
        val tmpFile = File(tmpDir, "gal_${UUID.randomUUID().toString().replace("-", "")}.tmp")
        previewTempFiles.add(tmpFile)
        try {
            val (written, truncated) = FileOutputStream(tmpFile).use { fos ->
                downloadRemoteCappedToStream(srcRemotePath, maxBytes, fos)
            }
            return TempFileDownloadResult(tmpFile, written, truncated)
        } catch (t: Throwable) {
            previewTempFiles.remove(tmpFile)
            runCatching { tmpFile.delete() }
            throw t
        }
    }

    private suspend fun readFileBytesCappedForSource(
        srcRemotePath: String,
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
        if (srcRemotePath.isNotBlank()) {
            val baos = ByteArrayOutputStream()
            val (_, truncated) = downloadRemoteCappedToStream(srcRemotePath, maxBytes, baos)
            return ReadResult(baos.toByteArray(), truncated)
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
