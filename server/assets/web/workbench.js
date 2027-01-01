// Desktop Right Workbench (3-Tab Monitor + Safe In-App File/Log Previewer) & Ctrl+K Command Palette (M2).

import { fetchMonitor, headFile, fileDownloadUrl, fetchFileBlob } from './api.js';
import {
  runStateBadge,
  cleanDisplayTitle,
  formatTimerCountdown,
  formatTimerConditionLabel,
  formatTaskElapsed,
  taskKindBadgeMeta,
  UI_SVG_CHAT,
  UI_SVG_BOT,
  UI_SVG_CLOCK,
  UI_SVG_GEAR
} from './components.js';
import { escapeHtml, renderMarkdown, formatFileSize, shortConvId, isImageFilePath, isBinaryFilePath } from './markdown.js';

const MAX_PREVIEW_BYTES = 1024 * 1024; // 1 MiB strict cap to prevent large-log OOM
const MAX_IMAGE_PREVIEW_BYTES = 20 * 1024 * 1024; // 20 MiB cap for inline image preview
const MAX_LINE_NUMBERED_LINES = 2000;
const FORCE_TEXT_XSS_RE = /\.(html?|svg|xhtml)$/i;
const MARKDOWN_EXT_RE = /\.(md|markdown)$/i;

// 4-tier terminal-aligned context usage severity: green (<50%) -> yellow (50-69%) -> orange (70-84%) -> red (>=85%).
export function contextUsageLevel(pct) {
  const n = Number(pct || 0);
  if (!Number.isFinite(n) || n < 50) return 'green';
  if (n < 70) return 'yellow';
  if (n < 85) return 'orange';
  return 'red';
}

export function contextUsageColorVar(pct) {
  return 'var(--ctx-' + contextUsageLevel(pct) + ')';
}

const MONITOR_STATUS_LABELS = {
  idle: '空闲',
  running: '运行中',
  in_progress: '运行中',
  active: '运行中',
  building: '构建中',
  done: '已完成',
  completed: '已完成',
  complete: '已完成',
  finished: '已完成',
  success: '已完成',
  succeeded: '已完成',
  ok: '正常',
  waiting: '等待中',
  pending: '等待中',
  queued: '排队中',
  needs_review: '待确认',
  review: '待确认',
  attention: '待确认',
  error: '异常',
  failed: '异常',
  fail: '异常',
  timeout: '超时',
  cancelled: '已取消',
  canceled: '已取消',
  aborted: '已取消',
  stopped: '已停止',
  offline: '离线',
  online: '在线'
};

export function formatMonitorStatusLabel(status, fallback = '') {
  const raw = String(status || '').trim();
  if (!raw) return fallback;
  const key = raw.toLowerCase();
  if (Object.prototype.hasOwnProperty.call(MONITOR_STATUS_LABELS, key)) {
    return MONITOR_STATUS_LABELS[key];
  }
  return raw;
}

// Safe streaming reader with strict 1 MiB byte cap when Content-Length is missing.
async function fetchTextCapped(filePath, signal) {
  const res = await fetch(fileDownloadUrl(filePath), { credentials: 'same-origin', signal });
  if (!res.ok) throw new Error('HTTP ' + res.status);
  const cl = Number(res.headers.get('Content-Length') || '-1');
  if (Number.isFinite(cl) && cl > MAX_PREVIEW_BYTES) {
    return { tooLarge: true, size: cl, text: '' };
  }
  if (!res.body || !res.body.getReader) {
    const buf = await res.arrayBuffer();
    if (buf.byteLength > MAX_PREVIEW_BYTES) return { tooLarge: true, size: buf.byteLength, text: '' };
    return { tooLarge: false, size: buf.byteLength, text: new TextDecoder('utf-8').decode(buf) };
  }
  const reader = res.body.getReader();
  const chunks = [];
  let total = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      total += value.byteLength;
      if (total > MAX_PREVIEW_BYTES) {
        try { await reader.cancel(); } catch {}
        return { tooLarge: true, size: total, text: '' };
      }
      chunks.push(value);
    }
  } finally {
    try { reader.releaseLock(); } catch {}
  }
  const merged = new Uint8Array(total);
  let off = 0;
  for (const c of chunks) {
    merged.set(c, off);
    off += c.byteLength;
  }
  return { tooLarge: false, size: total, text: new TextDecoder('utf-8').decode(merged) };
}

export class FilePreviewController {
  constructor({ mountEl, onCopy }) {
    this.mountEl = mountEl;
    this.onCopy = onCopy;
    this.currentPath = '';
    this.currentText = '';
    this.mdRenderMode = true;
    this.blobUrl = '';
    this.abortCtrl = null;
    this.backContext = null;
  }

  clearBlob() {
    if (this.abortCtrl) { this.abortCtrl.abort(); this.abortCtrl = null; }
    if (this.blobUrl) {
      try { URL.revokeObjectURL(this.blobUrl); } catch {}
      this.blobUrl = '';
    }
  }

  _backBtnHtml() {
    if (!this.backContext || !this.backContext.label) return '';
    return '<button type="button" class="mini-btn preview-back-btn" id="btnPrevBack" title="返回' + escapeHtml(this.backContext.label) + '">← ' + escapeHtml(this.backContext.label) + '</button>';
  }

  _bindBackBtn() {
    if (!this.mountEl || !this.backContext || typeof this.backContext.onBack !== 'function') return;
    const btn = this.mountEl.querySelector('#btnPrevBack');
    if (btn) {
      const cb = this.backContext.onBack;
      btn.onclick = () => cb();
    }
  }

  async open(filePath, opts = {}) {
    this.clearBlob();
    this.currentPath = filePath || '';
    this.currentText = '';
    if (opts && opts.backLabel && typeof opts.onBack === 'function') {
      this.backContext = { label: String(opts.backLabel), onBack: opts.onBack };
    } else if (!opts || opts.preserveBack !== true) {
      this.backContext = null;
    }
    if (!this.currentPath) {
      this.mountEl.innerHTML = (this.backContext
        ? '<div class="preview-head">' + this._backBtnHtml() + '</div>'
        : '')
        + '<div class="empty-hint">点击消息中的文件链接、代码文件或后台任务日志即可在此预览</div>';
      this._bindBackBtn();
      return;
    }

    const baseName = this.currentPath.replace(/^.*[/\\]/, '');
    const dlUrl = fileDownloadUrl(this.currentPath);
    const headerBar = (extraInfo = '', extraBtns = '') =>
      '<div class="preview-head">'
      + this._backBtnHtml()
      + '<div class="preview-title-wrap"><div class="preview-name" title="' + escapeHtml(this.currentPath) + '">' + escapeHtml(baseName) + '</div>'
      + '<div class="preview-path">' + escapeHtml(extraInfo || this.currentPath) + '</div></div>'
      + '<div class="preview-actions">' + extraBtns
      + '<a class="mini-btn" style="text-decoration:none" href="' + escapeHtml(dlUrl) + '" download>下载原文件</a>'
      + '</div></div>';

    if (isBinaryFilePath(baseName)) {
      const info = await headFile(this.currentPath).catch(() => null);
      if (this.currentPath !== filePath) return;
      const sz = info && info.size >= 0 ? formatFileSize(info.size) : '未知大小';
      this.mountEl.innerHTML = headerBar('二进制文件 · ' + sz)
        + '<div class="empty-hint" style="padding:36px 16px">该文件为二进制格式（' + escapeHtml(sz) + '），不支持文本预览，请点击右上角「下载原文件」。</div>';
      this._bindBackBtn();
      return;
    }

    this.mountEl.innerHTML = headerBar('正在检查文件...') + '<div class="empty-hint">加载中...</div>';
    this._bindBackBtn();
    const ac = new AbortController();
    this.abortCtrl = ac;

    try {
      if (isImageFilePath(baseName)) {
        const imgMeta = await headFile(this.currentPath).catch(() => null);
        if (this.abortCtrl !== ac) return;
        if (imgMeta && imgMeta.size > MAX_IMAGE_PREVIEW_BYTES) {
          this.mountEl.innerHTML = headerBar('图片 · ' + formatFileSize(imgMeta.size) + ' · 超出 20 MB 预览上限')
            + '<div class="empty-hint" style="padding:36px 16px">图片体积较大（' + escapeHtml(formatFileSize(imgMeta.size))
            + '），已超出 20 MB 站内预览上限，请点击右上角「下载原文件」查看。</div>';
          this._bindBackBtn();
          return;
        }
        const blob = await fetchFileBlob(this.currentPath, ac.signal);
        if (this.abortCtrl !== ac) return;
        this.blobUrl = URL.createObjectURL(blob);
        this.mountEl.innerHTML = headerBar('图片 · ' + formatFileSize(blob.size))
          + '<div class="preview-img-wrap"><img src="' + this.blobUrl + '" alt="' + escapeHtml(baseName) + '"></div>';
        this._bindBackBtn();
        return;
      }

      // 1. Always HEAD first to reject > 1 MiB files before downloading body
      const meta = await headFile(this.currentPath).catch(() => null);
      if (this.abortCtrl !== ac) return;
      if (meta && meta.size > MAX_PREVIEW_BYTES) {
        this.mountEl.innerHTML = headerBar('大小 ' + formatFileSize(meta.size) + ' · 超出 1 MB 预览上限')
          + '<div class="empty-hint" style="padding:36px 16px">文件体积较大（' + escapeHtml(formatFileSize(meta.size))
          + '），为防止浏览器内存溢出已跳过站内加载，请点击右上角「下载原文件」查看。</div>';
        this._bindBackBtn();
        return;
      }

      // 2. Stream-read with strict 1 MiB byte cap fallback
      const res = await fetchTextCapped(this.currentPath, ac.signal);
      if (this.abortCtrl !== ac) return;
      if (res.tooLarge) {
        this.mountEl.innerHTML = headerBar('超出 1 MB 预览上限')
          + '<div class="empty-hint" style="padding:36px 16px">文件体积超过 1 MB 预览保护上限，请点击右上角「下载原文件」。</div>';
        this._bindBackBtn();
        return;
      }

      this.currentText = res.text;
      const isForceTextXss = FORCE_TEXT_XSS_RE.test(baseName);
      const isMd = MARKDOWN_EXT_RE.test(baseName) && !isForceTextXss;
      this._renderTextContent(baseName, res.size, isForceTextXss, isMd);
    } catch (e) {
      if (e.name === 'AbortError') return;
      this.mountEl.innerHTML = headerBar('加载失败')
        + '<div class="empty-hint" style="color:var(--status-red-text)">无法预览该文件：' + escapeHtml(e.message) + '</div>';
      this._bindBackBtn();
    }
  }

  _renderTextContent(baseName, size, isForceTextXss, isMd) {
    const dlUrl = fileDownloadUrl(this.currentPath);
    const infoParts = [formatFileSize(size)];
    if (isForceTextXss) infoParts.push('已按纯源码安全预览');
    const extraBtns = (isMd
      ? '<button type="button" class="mini-btn" id="btnPrevToggleMd">' + (this.mdRenderMode ? '看源码' : '看渲染') + '</button>'
      : '')
      + '<button type="button" class="mini-btn" id="btnPrevCopy">复制内容</button>';

    let bodyHtml;
    let usePlainPre = false;
    if (isMd && this.mdRenderMode) {
      bodyHtml = '<div class="preview-md-body md-body">' + renderMarkdown(this.currentText) + '</div>';
    } else {
      // Strictly escaped plain-text code view (never injects HTML/SVG into DOM)
      const lines = this.currentText.split('\n');
      if (lines.length > MAX_LINE_NUMBERED_LINES) {
        usePlainPre = true;
        infoParts.push(lines.length + ' 行 · 快速文本模式');
        bodyHtml = '<pre class="preview-code-pre" id="previewPlainPre"></pre>';
      } else {
        const numbered = lines.map((ln, i) =>
          '<div class="code-ln"><span class="ln-no">' + (i + 1) + '</span><span class="ln-txt">' + escapeHtml(ln) + '</span></div>'
        ).join('');
        bodyHtml = '<div class="preview-code-body">' + numbered + '</div>';
      }
    }

    const headFinal = '<div class="preview-head">'
      + this._backBtnHtml()
      + '<div class="preview-title-wrap"><div class="preview-name" title="' + escapeHtml(this.currentPath) + '">' + escapeHtml(baseName) + '</div>'
      + '<div class="preview-path">' + escapeHtml(infoParts.join(' · ')) + '</div></div>'
      + '<div class="preview-actions">' + extraBtns
      + '<a class="mini-btn" style="text-decoration:none" href="' + escapeHtml(dlUrl) + '" download>下载</a>'
      + '</div></div>';

    this.mountEl.innerHTML = headFinal + bodyHtml;
    this._bindBackBtn();
    if (isMd && this.mdRenderMode) {
      requestAnimationFrame(() => {
        if (!this.mountEl) return;
        this.mountEl.querySelectorAll('.md-seq-viewport').forEach(vp => {
          const stage = vp.closest('.md-seq-stage');
          if (!stage) return;
          const canScroll = vp.scrollWidth > vp.clientWidth + 2;
          const left = stage.querySelector('.md-seq-shadow-left');
          const right = stage.querySelector('.md-seq-shadow-right');
          if (left) left.classList.toggle('visible', canScroll && vp.scrollLeft > 2);
          if (right) right.classList.toggle('visible', canScroll && (vp.scrollLeft + vp.clientWidth < vp.scrollWidth - 2));
        });
      });
    }
    if (usePlainPre) {
      const preEl = this.mountEl.querySelector('#previewPlainPre');
      if (preEl) preEl.textContent = this.currentText;
    }
    const copyBtn = this.mountEl.querySelector('#btnPrevCopy');
    if (copyBtn) copyBtn.onclick = () => this.onCopy && this.onCopy(this.currentText, '已复制文件内容', copyBtn);
    const mdBtn = this.mountEl.querySelector('#btnPrevToggleMd');
    if (mdBtn) {
      mdBtn.onclick = () => {
        this.mdRenderMode = !this.mdRenderMode;
        this._renderTextContent(baseName, size, isForceTextXss, isMd);
      };
    }
  }
}

const MONITOR_HISTORY_DEFAULT_LIMIT = 5;
const MONITOR_HISTORY_STEP = 10;
const MONITOR_HISTORY_MAX_LIMIT = 200;

export function computeMonitorHistoryMeta(total, shown, hasMore) {
  const totalNum = Number(total);
  const shownNum = Number(shown);
  const hasValidTotal = Number.isFinite(totalNum) && totalNum > 0;
  const safeTotal = hasValidTotal ? Math.trunc(totalNum) : 0;
  const safeShown = (Number.isFinite(shownNum) && shownNum >= 0) ? Math.trunc(shownNum) : 0;
  const cappedTotal = Math.min(safeTotal, MONITOR_HISTORY_MAX_LIMIT);
  const canLoadMore = Boolean(hasMore) && safeShown < cappedTotal;
  const remaining = canLoadMore ? Math.max(1, cappedTotal - safeShown) : 0;
  const subtitleHint = (hasValidTotal && safeTotal > safeShown)
    ? ('已显示 ' + safeShown + ' / 共 ' + safeTotal)
    : '';
  return {
    total: safeTotal,
    shown: safeShown,
    cappedTotal,
    remaining,
    canLoadMore,
    subtitleHint
  };
}

export class MonitorPanelController {
  constructor({ mountEl, onOpenSubSession, onPreviewFile, onCopy, onRender }) {
    this.mountEl = mountEl;
    this.onOpenSubSession = onOpenSubSession;
    this.onPreviewFile = onPreviewFile;
    this.onCopy = onCopy;
    this.onRender = onRender;
    this.subTab = 'sessions'; // sessions | tasks | context
    this.data = null;
    this.lastScopeKey = '';
    this.lastRootKey = '';
    this.lastRbuildLoaded = false;
    this.loadingBuilds = false;
    this.subagentHistoryLimit = MONITOR_HISTORY_DEFAULT_LIMIT;
    this.taskHistoryLimit = MONITOR_HISTORY_DEFAULT_LIMIT;
    this.loadingMoreSubagents = false;
    this.loadingMoreTasks = false;
    this.pollTimer = null;
    this.active = false;
    this.refreshGen = 0;
    this.getTarget = null;
  }

  _resetPagination() {
    this.subagentHistoryLimit = MONITOR_HISTORY_DEFAULT_LIMIT;
    this.taskHistoryLimit = MONITOR_HISTORY_DEFAULT_LIMIT;
    this.loadingMoreSubagents = false;
    this.loadingMoreTasks = false;
  }

  start(getTarget) {
    const wasActive = this.active;
    this.getTarget = getTarget;
    this.active = true;
    if (!wasActive) {
      this._resetPagination();
    }
    // Initial fetch does NOT carry include_rbuild=1 unless user is on tasks tab
    this.refresh(this.subTab === 'tasks', false);
    if (this.pollTimer) clearInterval(this.pollTimer);
    this.pollTimer = setInterval(() => {
      if (this.active && !document.hidden && !this.loadingBuilds && !this.loadingMoreSubagents && !this.loadingMoreTasks) {
        // Routine polling never carries include_rbuild=1 and pauses while rbuild / pagination query is inflight
        this.refresh(false, false);
      }
    }, 5000);
  }

  stop() {
    this.active = false;
    this.loadingBuilds = false;
    this._resetPagination();
    this.refreshGen++;
    if (this.pollTimer) { clearInterval(this.pollTimer); this.pollTimer = null; }
  }

  resetForSessionChange() {
    this.refreshGen++;
    const t = this.getTarget ? this.getTarget() : null;
    const nextRootKey = t ? ((t.rootConversationId || t.conversationId || '') + '|' + (t.boundPid || 0)) : '';
    const sameRoot = !!(this.data && nextRootKey && nextRootKey === this.lastRootKey);
    if (sameRoot) {
      // Switching within the same session family (main <-> subagent/btw):
      // keep family list & pagination visible, move active highlight immediately, and refresh context in background.
      if (this.active) {
        this.render();
        this.refresh(false, false);
      }
      return;
    }
    this.data = null;
    this.lastScopeKey = '';
    this.lastRootKey = '';
    this.lastRbuildLoaded = false;
    this.loadingBuilds = false;
    this._resetPagination();
    if (this.active) {
      this.mountEl.innerHTML = '<div class="empty-hint">正在切换会话任务数据...</div>';
      this.refresh(this.subTab === 'tasks', true);
    }
  }

  loadMoreSubagents() {
    if (!this.active || this.loadingMoreSubagents) return;
    if (this.subagentHistoryLimit >= MONITOR_HISTORY_MAX_LIMIT) return;
    const prevLimit = this.subagentHistoryLimit;
    this.subagentHistoryLimit = Math.min(MONITOR_HISTORY_MAX_LIMIT, prevLimit + MONITOR_HISTORY_STEP);
    this.loadingMoreSubagents = true;
    if (this.data && this.subTab === 'sessions') this.render();
    this.refresh(false, false, { loadingMoreKind: 'subagents', prevLimit });
  }

  loadMoreTasks() {
    if (!this.active || this.loadingMoreTasks) return;
    if (this.taskHistoryLimit >= MONITOR_HISTORY_MAX_LIMIT) return;
    const prevLimit = this.taskHistoryLimit;
    this.taskHistoryLimit = Math.min(MONITOR_HISTORY_MAX_LIMIT, prevLimit + MONITOR_HISTORY_STEP);
    this.loadingMoreTasks = true;
    if (this.data && this.subTab === 'tasks') this.render();
    this.refresh(false, false, { loadingMoreKind: 'tasks', prevLimit });
  }

  async refresh(includeRbuild = false, forceLoading = false, opts = {}) {
    if (!this.getTarget || !this.active) return;
    const loadingMoreKind = (opts && opts.loadingMoreKind) || '';
    const prevLimit = (opts && typeof opts.prevLimit === 'number') ? opts.prevLimit : 0;
    const t = this.getTarget();
    if (!t || (!t.conversationId && !(t.boundPid > 0))) {
      this.refreshGen++;
      this.data = null;
      this.lastScopeKey = '';
      this.lastRootKey = '';
      this.lastRbuildLoaded = false;
      this.loadingBuilds = false;
      this._resetPagination();
      this.mountEl.innerHTML = '<div class="empty-hint">请选择左侧任意会话查看会话级任务与上下文（子 Agent / 后台任务 / Context）</div>';
      return;
    }
    const scopeKey = (t.conversationId || '') + '|' + (t.rootConversationId || '') + '|' + (t.boundPid || 0);
    const rootKey = (t.rootConversationId || t.conversationId || '') + '|' + (t.boundPid || 0);
    const sameRoot = !!(this.data && rootKey && rootKey === this.lastRootKey);
    if (scopeKey !== this.lastScopeKey) {
      this.lastScopeKey = scopeKey;
      this.lastRootKey = rootKey;
      if (!sameRoot) {
        this.data = null;
        this.lastRbuildLoaded = false;
        this.loadingBuilds = false;
        this._resetPagination();
        forceLoading = true;
      }
    }
    if (forceLoading && !this.data) {
      this.mountEl.innerHTML = '<div class="empty-hint">正在加载「' + escapeHtml(cleanDisplayTitle(t.title) || shortConvId(t.conversationId) || ('PID ' + t.boundPid)) + '」任务数据...</div>';
    }
    if (includeRbuild) {
      this.loadingBuilds = true;
      if (this.data && this.subTab === 'tasks') this.render();
    }
    const gen = ++this.refreshGen;
    try {
      const data = (await fetchMonitor({
        conversationId: t.conversationId || '',
        rootConversationId: t.rootConversationId || t.conversationId || '',
        pid: t.boundPid || 0,
        includeRbuild,
        subagentHistoryLimit: this.subagentHistoryLimit,
        taskHistoryLimit: this.taskHistoryLimit
      })) || {};
      if (!this.active || gen !== this.refreshGen) return;
      if (includeRbuild) {
        this.lastRbuildLoaded = true;
      }
      this.loadingBuilds = false;
      this.loadingMoreSubagents = false;
      this.loadingMoreTasks = false;
      // Preserve previously loaded external build statuses on lightweight 5s refreshes
      if (!includeRbuild && this.data &&
        (!data.external_builds || data.external_builds.length === 0) &&
        !data.rbuild_status
      ) {
        data.external_builds = this.data.external_builds || [];
        data.rbuild_status = this.data.rbuild_status || '';
      }
      this.data = data;
      this.render();
    } catch (e) {
      if (!this.active || gen !== this.refreshGen) return;
      this.loadingBuilds = false;
      this.loadingMoreSubagents = false;
      this.loadingMoreTasks = false;
      if (loadingMoreKind === 'subagents' && prevLimit > 0) {
        this.subagentHistoryLimit = prevLimit;
      } else if (loadingMoreKind === 'tasks' && prevLimit > 0) {
        this.taskHistoryLimit = prevLimit;
      }
      const errMsg = (e && e.message) ? e.message : String(e || '未知错误');
      this.renderError(t, errMsg);
    }
  }

  renderError(t, errMsg) {
    const d = this.data || {};
    const activeCid = (t && t.conversationId) || d.conversation_id || '';
    const ctx = d.context || {};
    const scopeTitle = cleanDisplayTitle(ctx.active_title || (t && t.title)) || shortConvId(activeCid) || (t && t.boundPid ? ('终端 #' + t.boundPid) : '当前会话');
    const scopeShort = shortConvId(activeCid);
    const sessions = Array.isArray(d.sessions) ? d.sessions : [];
    const tasks = Array.isArray(d.tasks) ? d.tasks : [];
    const localBuilds = Array.isArray(d.local_builds) ? d.local_builds : [];
    const runningTasksCount = tasks.filter(x => x.status === 'running').length + localBuilds.length;

    const html = '<div class="mon-scope-bar">'
      + '<span class="mon-scope-tag">会话任务</span>'
      + '<span class="mon-scope-title" title="' + escapeHtml(scopeTitle) + '">' + escapeHtml(scopeTitle) + (scopeShort ? ' · ' + escapeHtml(scopeShort) : '') + '</span>'
      + '</div>'
      + '<div class="mon-subtabs">'
      + '<button type="button" class="mon-subtab' + (this.subTab === 'sessions' ? ' active' : '') + '" data-mtab="sessions">会话' + (sessions.length ? ' (' + sessions.length + ')' : '') + '</button>'
      + '<button type="button" class="mon-subtab' + (this.subTab === 'tasks' ? ' active' : '') + '" data-mtab="tasks">任务' + (runningTasksCount > 0 ? ' (' + runningTasksCount + ')' : (tasks.length ? ' (' + tasks.length + ')' : '')) + '</button>'
      + '<button type="button" class="mon-subtab' + (this.subTab === 'context' ? ' active' : '') + '" data-mtab="context">Context</button>'
      + '<button type="button" class="mini-btn" data-mact="refresh" title="刷新（任务页同时查询远端构建）" style="margin-left:auto">↻</button>'
      + '</div>'
      + '<div class="mon-body">'
      + '<div class="state-error-card" role="alert">'
      + '<div class="state-error-title">任务数据加载失败</div>'
      + '<div class="state-error-msg">' + escapeHtml(errMsg) + '</div>'
      + '<button type="button" class="btn-secondary" data-mact="retry">重试</button>'
      + '</div>'
      + '</div>';
    this.mountEl.innerHTML = html;

    this.mountEl.querySelectorAll('[data-mtab]').forEach(btn => {
      btn.onclick = () => {
        this.subTab = btn.dataset.mtab;
        this.refresh(this.subTab === 'tasks' || this.lastRbuildLoaded, true);
      };
    });
    const refBtn = this.mountEl.querySelector('[data-mact="refresh"]');
    if (refBtn) refBtn.onclick = () => this.refresh(this.subTab === 'tasks' || this.lastRbuildLoaded, true);
    const retryBtn = this.mountEl.querySelector('[data-mact="retry"]');
    if (retryBtn) retryBtn.onclick = () => this.refresh(this.subTab === 'tasks' || this.lastRbuildLoaded, true);
  }

  render({ resetScroll = false } = {}) {
    const d = this.data;
    if (!d) return;
    const prevBodyEl = this.mountEl ? this.mountEl.querySelector('.mon-body') : null;
    const prevScrollTop = (!resetScroll && prevBodyEl) ? prevBodyEl.scrollTop : 0;
    const t = this.getTarget ? this.getTarget() : null;
    const activeCid = (t && t.conversationId) || d.conversation_id || '';
    const ctx = d.context || {};
    let sessions = Array.isArray(d.sessions) ? d.sessions : [];
    if (sessions.length === 0 && activeCid) {
      sessions = [{
        conversation_id: activeCid,
        kind: 'main',
        title: cleanDisplayTitle(ctx.active_title || (t && t.title)) || '当前主会话',
        status: 'idle',
        model: ctx.model || '',
        step_count: ctx.total_steps || 0
      }];
    }
    const tasks = Array.isArray(d.tasks) ? d.tasks : [];
    const localBuilds = Array.isArray(d.local_builds) ? d.local_builds : [];
    const runningTasksCount = tasks.filter(x => x.status === 'running').length + localBuilds.length;
    const subMeta = computeMonitorHistoryMeta(
      d.subagents_history_total,
      d.subagents_history_shown,
      d.subagents_history_has_more
    );
    const taskMeta = computeMonitorHistoryMeta(
      d.tasks_history_total,
      d.tasks_history_shown,
      d.tasks_history_has_more
    );
    const scopeTitle = cleanDisplayTitle(ctx.active_title || (t && t.title)) || shortConvId(activeCid) || (t && t.boundPid ? ('终端 #' + t.boundPid) : '当前会话');
    const scopeShort = shortConvId(activeCid);
    const rawPct = Number(ctx.context_percent || 0);
    const pctNum = Number.isFinite(rawPct) ? Math.min(100, Math.max(0, rawPct)) : 0;
    const hasCtxUsage = ctx.context_used > 0 && ctx.context_limit > 0;
    const ctxLvl = contextUsageLevel(pctNum);
    const ctxTabHtml = hasCtxUsage
      ? ('Context <span class="ctx-text-' + ctxLvl + '" style="font-weight:700">' + Math.round(pctNum) + '%</span>')
      : 'Context';

    let html = '<div class="mon-scope-bar">'
      + '<span class="mon-scope-tag">会话任务</span>'
      + '<span class="mon-scope-title" title="' + escapeHtml(scopeTitle) + '">' + escapeHtml(scopeTitle) + (scopeShort ? ' · ' + escapeHtml(scopeShort) : '') + '</span>'
      + '</div>'
      + '<div class="mon-subtabs">'
      + '<button type="button" class="mon-subtab' + (this.subTab === 'sessions' ? ' active' : '') + '" data-mtab="sessions">会话 (' + sessions.length + ')</button>'
      + '<button type="button" class="mon-subtab' + (this.subTab === 'tasks' ? ' active' : '') + '" data-mtab="tasks">任务' + (runningTasksCount > 0 ? ' (' + runningTasksCount + ')' : (tasks.length ? ' (' + tasks.length + ')' : '')) + '</button>'
      + '<button type="button" class="mon-subtab' + (this.subTab === 'context' ? ' active' : '') + '" data-mtab="context">' + ctxTabHtml + '</button>'
      + '<button type="button" class="mini-btn" data-mact="refresh" title="刷新（任务页同时查询远端构建）" style="margin-left:auto">↻</button>'
      + '</div><div class="mon-body">';

    if (this.subTab === 'sessions') {
      const subCnt = sessions.filter(s => s.kind === 'subagent').length;
      const btwCnt = sessions.filter(s => s.kind === 'btw').length;
      const runCnt = sessions.filter(s => s.status === 'running').length;
      const bits = [];
      if (subCnt > 0) bits.push(subCnt + ' 个子 Agent');
      if (btwCnt > 0) bits.push(btwCnt + ' 条 /btw');
      if (runCnt > 0) bits.push(runCnt + ' 运行中');
      if (subMeta.subtitleHint) bits.push(subMeta.subtitleHint);
      html += '<div class="section-header" style="padding-top:2px"><span>当前会话家族（点击切换视图）</span>'
        + (bits.length ? '<span class="mon-hist-summary">' + escapeHtml(bits.join(' · ')) + '</span>' : '') + '</div>';
      if (!sessions.length) {
        html += '<div class="empty-hint">当前为空白新会话，发送首条消息后即可查看主会话、子 Agent 与 /btw 分支。</div>';
      } else {
        html += sessions.map(s => {
          const isCur = activeCid && s.conversation_id === activeCid;
          const rawSt = String(s.status || 'done').trim().toLowerCase();
          const stCls = rawSt === 'running' ? 'running'
            : ((rawSt === 'error' || rawSt === 'failed') ? 'error'
              : ((rawSt === 'waiting' || rawSt === 'pending' || rawSt === 'queued') ? 'waiting'
                : (rawSt === 'needs_review' ? 'needs_review' : 'idle')));
          const stLabel = formatMonitorStatusLabel(s.status || 'done', '已完成');
          return '<button type="button" class="mon-card' + (isCur ? ' current' : '') + '" data-sub-cid="' + escapeHtml(s.conversation_id)
            + '" data-sub-kind="' + escapeHtml(s.kind) + '" data-sub-title="' + escapeHtml(cleanDisplayTitle(s.title) || s.role || s.kind) + '">'
            + '<div class="mon-card-top"><span>' + (s.kind === 'main' ? (UI_SVG_CHAT + ' 主会话 · ') : (s.kind === 'btw' ? (UI_SVG_CHAT + ' /btw · ') : (UI_SVG_BOT + ' ')))
            + escapeHtml(cleanDisplayTitle(s.title) || s.role || shortConvId(s.conversation_id)) + '</span>'
            + '<span class="status-badge ' + stCls + '">'
            + '<span class="badge-dot" aria-hidden="true"></span>'
            + '<span>' + (isCur ? '当前 · ' : '') + escapeHtml(stLabel) + '</span></span></div>'
            + (s.preview ? '<div class="mon-card-sub">' + escapeHtml(s.preview) + '</div>' : '')
            + '<div class="mon-card-meta">' + escapeHtml([shortConvId(s.conversation_id), s.role, s.model, s.step_count ? (s.step_count + ' 步') : ''].filter(Boolean).join(' · ')) + '</div>'
            + '</button>';
        }).join('');
        if (subMeta.canLoadMore) {
          html += '<div class="mon-load-more-wrap">'
            + '<button type="button" class="mon-load-more-btn" data-mact="load-more-subagents"'
            + (this.loadingMoreSubagents ? ' disabled' : '') + '>'
            + (this.loadingMoreSubagents
              ? '加载中...'
              : ('加载更多历史会话（还有 ' + subMeta.remaining + ' 条）'))
            + '</button></div>';
        }
      }
    } else if (this.subTab === 'tasks') {
      html += '<div class="section-header" style="padding-top:2px"><span>本会话后台任务 (' + tasks.length + ')</span>'
        + (taskMeta.subtitleHint ? '<span class="mon-hist-summary">' + escapeHtml(taskMeta.subtitleHint) + '</span>' : '')
        + '</div>';
      if (!tasks.length) {
        html += '<div class="empty-hint" style="padding:14px">当前会话暂无后台任务</div>';
      } else {
        html += tasks.map(tk => {
          const rawTkSt = String(tk.status || '').trim().toLowerCase();
          const tkCls = (rawTkSt === 'failed' || rawTkSt === 'error') ? 'error'
            : (rawTkSt === 'running' ? (tk.is_timer ? 'waiting' : 'running')
              : ((rawTkSt === 'waiting' || rawTkSt === 'pending' || rawTkSt === 'queued') ? 'waiting'
                : (rawTkSt === 'needs_review' ? 'needs_review' : 'idle')));
          const tMeta = !tk.is_timer ? taskKindBadgeMeta(tk) : null;
          const titlePrefix = tk.is_timer ? (UI_SVG_CLOCK + ' ') : (tMeta ? (tMeta.icon + ' ') : '');
          const kindPillHtml = (!tk.is_timer && tk.label)
            ? '<span class="task-kind-tag">' + escapeHtml(tk.label) + '</span> '
            : '';
          let statusText = formatMonitorStatusLabel(tk.status, '空闲');
          let timerBadgeHtml = '';
          if (tk.is_timer && rawTkSt === 'running') {
            statusText = tk.cron_expression ? '循环定时' : '定时等待';
            const isCron = !!tk.cron_expression;
            const cdPrefix = isCron ? '周期 ' : '剩余 ';
            const fireAttr = (!isCron && tk.fire_at)
              ? (' data-timer-fire-at="' + escapeHtml(tk.fire_at) + '" data-timer-prefix="' + escapeHtml(cdPrefix) + '"')
              : '';
            timerBadgeHtml = '<span class="timer-pop-cd"' + fireAttr + '>' + escapeHtml(cdPrefix + formatTimerCountdown(tk)) + '</span>';
          } else if (!tk.is_timer && rawTkSt === 'running') {
            statusText = formatMonitorStatusLabel(tk.stage, '运行中') || '运行中';
            const elapsed = formatTaskElapsed(tk.started_at);
            if (elapsed) {
              const elapsedAttr = tk.started_at
                ? (' data-task-started-at="' + escapeHtml(tk.started_at) + '" data-task-prefix="已运行 "')
                : '';
              timerBadgeHtml = '<span class="task-pop-cd"' + elapsedAttr + '>' + escapeHtml('已运行 ' + elapsed) + '</span>';
            }
          }
          const condHint = tk.is_timer ? formatTimerConditionLabel(tk.timer_condition) : '';
          const metaParts = [tk.duration, condHint, tk.log_bytes ? formatFileSize(tk.log_bytes) : ''].filter(Boolean);
          return '<div class="mon-card" style="cursor:default">'
            + '<div class="mon-card-top"><span>' + titlePrefix + kindPillHtml + escapeHtml(tk.description || tk.task_id) + '</span>'
            + '<span class="status-badge ' + tkCls + '">'
            + '<span class="badge-dot" aria-hidden="true"></span>'
            + '<span>' + escapeHtml(statusText) + '</span></span></div>'
            + '<div class="mon-card-meta">'
            + (timerBadgeHtml ? (timerBadgeHtml + (metaParts.length ? ' · ' : '')) : '')
            + '<span>' + escapeHtml(metaParts.join(' · ')) + '</span>'
            + (tk.log_path ? ' <button type="button" class="mini-btn" data-log-path="' + escapeHtml(tk.log_path) + '">查看日志</button>' : '')
            + '</div></div>';
        }).join('');
        if (taskMeta.canLoadMore) {
          html += '<div class="mon-load-more-wrap">'
            + '<button type="button" class="mon-load-more-btn" data-mact="load-more-tasks"'
            + (this.loadingMoreTasks ? ' disabled' : '') + '>'
            + (this.loadingMoreTasks
              ? '加载中...'
              : ('加载更多历史任务（还有 ' + taskMeta.remaining + ' 条）'))
            + '</button></div>';
        }
      }

      if (localBuilds.length > 0) {
        html += '<div class="section-header"><span>本机构建进程 (' + localBuilds.length + ')</span></div>';
        html += localBuilds.map(lb =>
          '<div class="mon-card" style="cursor:default"><div class="mon-card-top"><span>' + UI_SVG_GEAR + ' ' + escapeHtml(lb.name || lb.kind || 'build') + '</span>'
          + '<span class="status-badge running"><span class="badge-dot" aria-hidden="true"></span><span>PID ' + Number(lb.pid || 0) + '</span></span></div></div>'
        ).join('');
      }

      html += '<div class="section-header"><span>远端构建节点 (rbuild / winbuild)</span>'
        + '<button type="button" class="mini-btn" data-mact="query-rbuild"' + (this.loadingBuilds ? ' disabled' : '') + '>'
        + (this.loadingBuilds ? '查询中...' : '查询构建机') + '</button></div>';
      const extBuilds = d.external_builds || [];
      if (extBuilds.length > 0) {
        html += extBuilds.map(b =>
          '<div class="mon-card" style="cursor:default"><div class="mon-card-top"><span>' + escapeHtml(b.name) + '</span>'
          + '<span class="status-badge">' + escapeHtml(formatMonitorStatusLabel(b.status, '空闲')) + '</span></div>'
          + (b.output ? '<pre class="tool-pre" style="max-height:120px">' + escapeHtml(b.output) + '</pre>' : '')
          + '</div>'
        ).join('');
      } else if (d.rbuild_status) {
        html += '<div class="mon-card" style="cursor:default"><pre class="tool-pre" style="max-height:140px">' + escapeHtml(d.rbuild_status) + '</pre></div>';
      } else if (!this.loadingBuilds) {
        html += '<div class="empty-hint" style="padding:12px">' + (this.lastRbuildLoaded ? '当前无活跃远端构建任务' : '点击「查询构建机」获取 rbuild / winbuild 状态') + '</div>';
      }
    } else {
      const barCol = contextUsageColorVar(pctNum);
      html += '<div class="ctx-box">'
        + '<div style="display:flex;justify-content:space-between;font-size:13px;font-weight:600;margin-bottom:6px">'
        + '<span>当前会话上下文使用率</span><span class="ctx-text-' + ctxLvl + '">' + pctNum.toFixed(1) + '%</span></div>'
        + '<div class="ctx-bar-track"><div class="ctx-bar-fill" style="width:' + pctNum.toFixed(1) + '%;background:' + barCol + '"></div></div>'
        + '<div style="font-size:12px;color:var(--text-muted);margin-top:6px">'
        + escapeHtml((ctx.context_used || 0).toLocaleString() + ' / ' + (ctx.context_limit || 1000000).toLocaleString() + ' tokens')
        + (ctx.model ? ' · ' + escapeHtml(ctx.model) : '') + '</div></div>'
        + '<div class="ctx-grid">'
        + '<div class="ctx-stat"><div class="ctx-val">' + (ctx.user_turns || 0) + '</div><div class="ctx-lbl">用户轮次</div></div>'
        + '<div class="ctx-stat"><div class="ctx-val">' + (ctx.total_steps || 0) + '</div><div class="ctx-lbl">总步骤</div></div>'
        + '<div class="ctx-stat"><div class="ctx-val">' + (ctx.tool_calls_count || 0) + '</div><div class="ctx-lbl">工具调用</div></div>'
        + '<div class="ctx-stat"><div class="ctx-val">' + Math.round(Number(ctx.cache_hit_percent || 0)) + '%</div><div class="ctx-lbl">缓存命中</div></div>'
        + '<div class="ctx-stat"><div class="ctx-val">' + (ctx.compact_count || 0) + '</div><div class="ctx-lbl">压缩次数</div></div>'
        + '<div class="ctx-stat"><div class="ctx-val">' + (ctx.subagent_count || 0) + ' / ' + (ctx.btw_count || 0) + '</div><div class="ctx-lbl">子Agent / btw</div></div>'
        + '</div>'
        + '<div class="ctx-meta-list">'
        + '<div class="ctx-meta-row"><span>输入 / 缓存读 / 输出</span><span class="ctx-meta-val">'
        + escapeHtml((ctx.input_tokens || 0).toLocaleString() + ' / ' + (ctx.cache_read_tokens || 0).toLocaleString() + ' / ' + (ctx.output_tokens || 0).toLocaleString()) + '</span></div>'
        + (activeCid ? '<div class="ctx-meta-row"><span>会话 ID</span><span class="ctx-meta-val" data-copy-val="' + escapeHtml(activeCid) + '" style="cursor:pointer;color:var(--accent-blue-text)" title="点击复制">' + escapeHtml(activeCid) + '</span></div>' : '')
        + (ctx.cwd ? '<div class="ctx-meta-row"><span>工作目录</span><span class="ctx-meta-val" data-copy-val="' + escapeHtml(ctx.cwd) + '" style="cursor:pointer" title="点击复制">' + escapeHtml(ctx.cwd) + '</span></div>' : '')
        + '</div>';
    }

    html += '</div>';
    this.mountEl.innerHTML = html;
    if (prevScrollTop > 0) {
      const nextBodyEl = this.mountEl.querySelector('.mon-body');
      if (nextBodyEl) nextBodyEl.scrollTop = prevScrollTop;
    }

    this.mountEl.querySelectorAll('[data-mtab]').forEach(btn => {
      btn.onclick = () => {
        const nextTab = btn.dataset.mtab;
        const tabChanged = nextTab !== this.subTab;
        this.subTab = nextTab;
        this.render({ resetScroll: tabChanged });
        if (this.subTab === 'tasks' && !this.lastRbuildLoaded && !this.loadingBuilds) {
          this.refresh(true, false);
        }
      };
    });
    const refBtn = this.mountEl.querySelector('[data-mact="refresh"]');
    if (refBtn) refBtn.onclick = () => this.refresh(this.subTab === 'tasks' || this.lastRbuildLoaded, false);
    const qBuildBtn = this.mountEl.querySelector('[data-mact="query-rbuild"]');
    if (qBuildBtn) qBuildBtn.onclick = () => this.refresh(true, false);
    const moreSubBtn = this.mountEl.querySelector('[data-mact="load-more-subagents"]');
    if (moreSubBtn) moreSubBtn.onclick = () => this.loadMoreSubagents();
    const moreTaskBtn = this.mountEl.querySelector('[data-mact="load-more-tasks"]');
    if (moreTaskBtn) moreTaskBtn.onclick = () => this.loadMoreTasks();
    this.mountEl.querySelectorAll('[data-sub-cid]').forEach(btn => {
      btn.onclick = () => this.onOpenSubSession && this.onOpenSubSession({
        conversationId: btn.dataset.subCid,
        isMain: btn.dataset.subKind === 'main',
        title: btn.dataset.subTitle
      });
    });
    this.mountEl.querySelectorAll('[data-log-path]').forEach(btn => {
      btn.onclick = () => this.onPreviewFile && this.onPreviewFile(btn.dataset.logPath);
    });
    this.mountEl.querySelectorAll('[data-copy-val]').forEach(el => {
      el.onclick = () => this.onCopy && this.onCopy(el.dataset.copyVal, '已复制');
    });
    if (this.onRender) this.onRender();
  }
}

// Ctrl/Cmd+K Quick Switcher & Command Palette
export function openCommandPalette({ rootEl, store, actions }) {
  let query = '';
  let activeIdx = 0;
  let items = [];

  const buildItems = () => {
    const q = query.trim().toLowerCase();
    const list = [];

    const quickActions = [
      { kind: 'action', label: '+ 新建对话 / 终端', desc: '启动新 agy / claude / codex / shell 会话', badge: '操作', run: actions.newChat },
      { kind: 'action', label: '开关右侧分屏终端', desc: '大屏边对话边看实时终端 (Ctrl+J)', badge: '工作台', run: actions.toggleTerm },
      { kind: 'action', label: '打开任务与上下文面板', desc: '查看子 Agent、后台任务与 Context 用量', badge: '工作台', run: actions.openMonitor },
      { kind: 'action', label: '折叠 / 展开左侧会话栏', desc: '增大对话阅读视野 (Ctrl+B)', badge: '布局', run: actions.toggleSidebar },
      { kind: 'action', label: '切换浅色 / 深色主题', desc: '快速切换外观', badge: '外观', run: actions.toggleTheme },
      { kind: 'action', label: '切换静态 / 动态会话排序', desc: '当前：' + (store.prefs.dynamicSort ? '动态排序' : '静态排序'), badge: '排序', run: actions.toggleSort }
    ];

    for (const t of store.stabilizer.sortTabs(store.tabs, store.prefs.dynamicSort)) {
      const sc = shortConvId(t.conversation_id);
      const b = runStateBadge(t.run_state, !!t.has_agy, false);
      const fullBadge = b.isFiveState && t.state_reason ? (b.label + ' · ' + t.state_reason) : b.label;
      list.push({
        kind: t.has_agy ? 'tab' : 'term',
        label: (t.pinned ? '[置顶] ' : '') + (cleanDisplayTitle(t.title) || ('终端 #' + t.wt_pid)),
        desc: [sc, t.provider, t.cwd].filter(Boolean).join(' · '),
        badge: fullBadge,
        badgeCls: b.isFiveState ? b.cls : '',
        run: () => actions.openTab(t)
      });
    }
    for (const c of store.stabilizer.sortHistory(store.conversations, store.prefs.dynamicSort).slice(0, 30)) {
      const sc = shortConvId(c.conversation_id);
      list.push({
        kind: 'hist',
        label: (c.pinned ? '[置顶] ' : '') + (cleanDisplayTitle(c.title) || sc || '历史对话'),
        desc: [sc, c.provider, c.preview].filter(Boolean).join(' · '),
        badge: '历史',
        run: () => actions.openHistory(c)
      });
    }
    list.push(...quickActions);

    items = q
      ? list.filter(x => (x.label + ' ' + x.desc + ' ' + x.badge).toLowerCase().includes(q)).slice(0, 24)
      : list.slice(0, 20);
    if (activeIdx >= items.length) activeIdx = Math.max(0, items.length - 1);
  };

  const prevFocus = document.activeElement;
  let palTrapHandler = null;
  const close = () => {
    if (palTrapHandler) {
      rootEl.removeEventListener('keydown', palTrapHandler);
      palTrapHandler = null;
    }
    if (rootEl._shareClose === close) rootEl._shareClose = null;
    rootEl.classList.add('hidden');
    rootEl.innerHTML = '';
    if (prevFocus && prevFocus.isConnected && typeof prevFocus.focus === 'function') {
      try { prevFocus.focus(); } catch {}
    }
  };
  rootEl._shareClose = close;

  const renderList = () => {
    buildItems();
    const box = rootEl.querySelector('#paletteList');
    if (!box) return;
    if (!items.length) {
      box.innerHTML = '<div class="empty-hint" style="padding:18px">无匹配会话或指令</div>';
      return;
    }
    box.innerHTML = items.map((it, idx) =>
      '<button type="button" class="suggest-item' + (idx === activeIdx ? ' active' : '') + '" data-pal-idx="' + idx + '">'
      + '<div class="suggest-main"><div class="suggest-name">' + escapeHtml(it.label) + '</div>'
      + (it.desc ? '<div class="suggest-desc">' + escapeHtml(it.desc) + '</div>' : '')
      + '</div>'
      + (it.badgeCls
        ? ('<span class="status-badge ' + it.badgeCls + '"><span class="badge-dot" aria-hidden="true"></span><span>' + escapeHtml(it.badge) + '</span></span>')
        : ('<span class="suggest-cat">' + escapeHtml(it.badge) + '</span>'))
      + '</button>'
    ).join('');
    box.querySelectorAll('[data-pal-idx]').forEach(btn => {
      btn.onclick = () => {
        const chosen = items[Number(btn.dataset.palIdx)];
        close();
        if (chosen && chosen.run) chosen.run();
      };
    });
    const activeEl = box.querySelector('.suggest-item.active');
    if (activeEl && typeof activeEl.scrollIntoView === 'function') {
      activeEl.scrollIntoView({ block: 'nearest' });
    }
  };

  rootEl.innerHTML = '<div class="modal-card" role="dialog" aria-modal="true" aria-label="快速命令面板" style="max-width:580px">'
    + '<div class="modal-head" style="padding:10px 12px">'
    + '<input class="field-input" id="paletteInput" placeholder="快速跳转会话、#短码或执行操作...（↑↓ 选择，Enter 确认，Esc 关闭）" autocomplete="off">'
    + '</div>'
    + '<div class="suggest-list" id="paletteList" style="max-height:55vh"></div>'
    + '</div>';
  rootEl.classList.remove('hidden');

  palTrapHandler = e => {
    if (e.key !== 'Tab') return;
    const focusables = Array.from(rootEl.querySelectorAll('button:not([disabled]), input:not([disabled]), [tabindex]:not([tabindex="-1"])'))
      .filter(el => el.offsetParent !== null);
    if (!focusables.length) return;
    const first = focusables[0];
    const last = focusables[focusables.length - 1];
    if (e.shiftKey && (document.activeElement === first || !rootEl.contains(document.activeElement))) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && (document.activeElement === last || !rootEl.contains(document.activeElement))) {
      e.preventDefault();
      first.focus();
    }
  };
  rootEl.addEventListener('keydown', palTrapHandler);

  const inp = rootEl.querySelector('#paletteInput');
  renderList();
  inp.focus();
  inp.oninput = () => { query = inp.value; activeIdx = 0; renderList(); };
  inp.onkeydown = e => {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      if (items.length) { activeIdx = (activeIdx + 1) % items.length; renderList(); }
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      if (items.length) { activeIdx = (activeIdx - 1 + items.length) % items.length; renderList(); }
    } else if (e.key === 'Enter') {
      e.preventDefault();
      const chosen = items[activeIdx];
      close();
      if (chosen && chosen.run) chosen.run();
    } else if (e.key === 'Escape') {
      e.preventDefault();
      close();
    }
  };
}
