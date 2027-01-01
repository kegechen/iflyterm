// Session Files Hub (WeChat-style per-session file browser) for iFlyTerm Web Chat.
// Pure rendering & state helpers run in both Browser and Node.js ESM without DOM dependencies.
// Strictly aligned with session_files_hub_arch.md & session_files_ui_design.md v1.0.

import { fetchSessionFiles, fileInlineUrl } from './api.js';
import { escapeHtml, formatFileSize } from './markdown.js';

// --- 4 Standardized 24x24 Monochrome Vector SVGs (Zero Bare Color Emojis) ---

export const SF_SVG_SESSION_FILES =
  '<svg class="ui-svg sf-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">'
  + '<path d="M3,7 C3,5.9 3.9,5 5,5 H9.5 L11.5,7 H19 C20.1,7 21,7.9 21,9 V17 C21,18.1 20.1,19 19,19 H5 C3.9,19 3,18.1 3,17 Z"/>'
  + '<path d="M8,13 H16 M8,16 H13"/></svg>';

export const SF_SVG_FILE_DOC =
  '<svg class="ui-svg sf-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">'
  + '<path d="M14,3 H7 C5.9,3 5,3.9 5,5 V19 C5,20.1 5.9,21 7,21 H17 C18.1,21 19,20.1 19,19 V8 Z"/>'
  + '<path d="M14,3 V8 H19"/><path d="M9,13 H15 M9,17 H13"/></svg>';

export const SF_SVG_FILE_CODE =
  '<svg class="ui-svg sf-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">'
  + '<path d="M8,8 L4,12 L8,16 M16,8 L20,12 L16,16 M13.5,6 L10.5,18"/></svg>';

export const SF_SVG_LOCATE_MSG =
  '<svg class="ui-svg sf-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">'
  + '<path d="M21,12 C21,16.4 17,20 12,20 C10.4,20 8.9,19.6 7.6,19 L3,20 L4.2,15.8 C3.4,14.7 3,13.4 3,12 C3,7.6 7,4 12,4 C17,4 21,7.6 21,12 Z"/>'
  + '<path d="M12,9 V15 M9.5,12.5 L12,15 L14.5,12.5"/></svg>';

export const SF_SVG_IMAGE =
  '<svg class="ui-svg sf-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">'
  + '<rect x="3" y="4" width="18" height="16" rx="2"/><circle cx="8.5" cy="9.5" r="1.5"/><path d="M21 15l-5-5L5 20"/></svg>';

export const SF_SVG_BROKEN_IMAGE =
  '<svg class="ui-svg sf-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">'
  + '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M3 16l5-5 4 4"/><path d="M14 14l2-2 5 5"/><path d="M4 4l16 16"/></svg>';

export const SF_SVG_SEARCH =
  '<svg class="ui-svg sf-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">'
  + '<circle cx="11" cy="11" r="7"/><path d="M20 20l-3.5-3.5"/></svg>';

export const SF_SVG_REFRESH =
  '<svg class="ui-svg sf-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">'
  + '<path d="M21 12a9 9 0 1 1-2.64-6.36"/><polyline points="21 3 21 9 15 9"/></svg>';

export const SESSION_FILE_CATEGORIES = Object.freeze([
  { id: 'all', label: '全部' },
  { id: 'image', label: '图片' },
  { id: 'doc', label: '文档' },
  { id: 'code', label: '代码' },
  { id: 'other', label: '其他' }
]);

export const SESSION_FILES_PAGE_LIMIT = 30;
const MARKDOWN_EXT_SET = new Set(['.md', '.markdown', '.mdx']);

// --- Pure Formatting, Truncation, Highlight, Grouping & Merge Helpers ---

export function isMarkdownFileItem(item) {
  if (!item) return false;
  const ext = String(item.ext || '').trim().toLowerCase();
  if (ext && MARKDOWN_EXT_SET.has(ext)) return true;
  const name = String(item.name || '').trim().toLowerCase();
  return name.endsWith('.md') || name.endsWith('.markdown') || name.endsWith('.mdx');
}

/**
 * Middle-truncates a filename while strictly preserving its full extension (e.g. .md/.kt/.png).
 */
export function middleTruncateFilename(name, maxLen = 30) {
  const raw = String(name || '');
  const limit = Math.max(10, Math.trunc(Number(maxLen) || 30));
  const chars = Array.from(raw);
  if (chars.length <= limit) return raw;

  const lastDot = raw.lastIndexOf('.');
  const hasExt = lastDot > 0 && lastDot < raw.length - 1 && (raw.length - lastDot) <= 10;
  if (!hasExt) {
    const head = Math.max(4, Math.ceil((limit - 1) * 0.6));
    const tail = Math.max(3, limit - 1 - head);
    return chars.slice(0, head).join('') + '…' + chars.slice(chars.length - tail).join('');
  }

  const extStr = raw.slice(lastDot);
  const extChars = Array.from(extStr);
  const baseChars = Array.from(raw.slice(0, lastDot));
  const avail = limit - extChars.length - 1; // 1 for '…'
  if (avail <= 2) {
    // Extremely long extension or tight budget: keep leading chars + … + extension
    return baseChars.slice(0, Math.max(1, Math.min(3, baseChars.length))).join('') + '…' + extStr;
  }
  const head = Math.max(2, Math.ceil(avail * 0.65));
  const tail = Math.max(0, avail - head);
  const headStr = baseChars.slice(0, head).join('');
  const tailStr = tail > 0 ? baseChars.slice(baseChars.length - tail).join('') : '';
  return headStr + '…' + tailStr + extStr;
}

/**
 * Escapes filename and wraps matched search tokens in <mark class="sf-hl">.
 * 100% XSS-safe: all raw segments pass through escapeHtml; HTML entities are never split.
 */
export function highlightFilenameHtml(name, query, { maxLen = 30 } = {}) {
  const display = middleTruncateFilename(name, maxLen);
  const rawQ = String(query || '').trim();
  if (!rawQ || !display) return escapeHtml(display);

  const tokens = rawQ
    .toLowerCase()
    .split(/\s+/)
    .map(t => t.trim())
    .filter(Boolean)
    .slice(0, 5);
  if (tokens.length === 0) return escapeHtml(display);

  const lower = display.toLowerCase();
  const ranges = [];
  for (const tok of tokens) {
    let idx = lower.indexOf(tok);
    if (idx >= 0) {
      while (idx >= 0) {
        ranges.push([idx, idx + tok.length]);
        idx = lower.indexOf(tok, idx + tok.length);
      }
      continue;
    }
    // Also match dotless extension token (e.g. "md" matching ".md")
    if (!tok.startsWith('.') && tok.length >= 2) {
      const dotTok = '.' + tok;
      const dotIdx = lower.lastIndexOf(dotTok);
      if (dotIdx >= 0 && dotIdx + dotTok.length === lower.length) {
        ranges.push([dotIdx + 1, lower.length]);
        continue;
      }
    }
    // Compact ordered subsequence highlight when backend matched via fuzzy subsequence
    if (tok.length >= 2) {
      const subIdxs = [];
      let pos = 0;
      for (let i = 0; i < tok.length; i++) {
        const hit = lower.indexOf(tok[i], pos);
        if (hit < 0) { subIdxs.length = 0; break; }
        subIdxs.push(hit);
        pos = hit + 1;
      }
      if (subIdxs.length === tok.length && (subIdxs[subIdxs.length - 1] - subIdxs[0]) <= tok.length * 4) {
        for (const si of subIdxs) ranges.push([si, si + 1]);
      }
    }
  }

  if (ranges.length === 0) return escapeHtml(display);

  ranges.sort((a, b) => (a[0] - b[0]) || (a[1] - b[1]));
  const merged = [];
  for (const r of ranges) {
    if (!merged.length || r[0] > merged[merged.length - 1][1]) {
      merged.push([r[0], r[1]]);
    } else if (r[1] > merged[merged.length - 1][1]) {
      merged[merged.length - 1][1] = r[1];
    }
  }

  let out = '';
  let cursor = 0;
  for (const [s, e] of merged) {
    if (s > cursor) out += escapeHtml(display.slice(cursor, s));
    out += '<mark class="sf-hl">' + escapeHtml(display.slice(s, e)) + '</mark>';
    cursor = e;
  }
  if (cursor < display.length) out += escapeHtml(display.slice(cursor));
  return out;
}

export function resolveItemTimestampMs(item) {
  if (!item) return 0;
  if (item.latest_at) {
    const parsed = Date.parse(String(item.latest_at));
    if (Number.isFinite(parsed) && parsed > 0) return parsed;
  }
  const mtime = Number(item.mtime_ms || 0);
  if (Number.isFinite(mtime) && mtime > 0) {
    return mtime < 1e12 ? mtime * 1000 : mtime;
  }
  return 0;
}

export function classifyTimeBucket(item, nowMs = Date.now()) {
  const ts = resolveItemTimestampMs(item);
  if (!ts) return 'earlier';
  const now = new Date(nowMs);
  const startOfToday = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
  if (ts >= startOfToday) return 'today';
  const startOfWeek = startOfToday - 6 * 24 * 60 * 60 * 1000;
  if (ts >= startOfWeek) return 'week';
  return 'earlier';
}

const TIME_BUCKET_LABELS = Object.freeze({
  today: '今天',
  week: '近 7 天',
  earlier: '更早'
});

/**
 * Groups items into 今天 / 近 7 天 / 更早 when query is empty.
 * When query is non-empty, preserves relevance sort order without time headers.
 */
export function groupSessionFilesByTime(items, { query = '', nowMs = Date.now() } = {}) {
  const list = Array.isArray(items) ? items : [];
  if (list.length === 0) return [];
  if (String(query || '').trim()) {
    return [{ key: 'search', label: '', items: list }];
  }
  const order = ['today', 'week', 'earlier'];
  const buckets = { today: [], week: [], earlier: [] };
  for (const it of list) {
    const b = classifyTimeBucket(it, nowMs);
    buckets[b].push(it);
  }
  const out = [];
  for (const key of order) {
    if (buckets[key].length > 0) {
      out.push({ key, label: TIME_BUCKET_LABELS[key], items: buckets[key] });
    }
  }
  return out;
}

export function formatSessionFileTime(item, nowMs = Date.now()) {
  const ts = resolveItemTimestampMs(item);
  if (!ts) return '';
  const d = new Date(ts);
  const now = new Date(nowMs);
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  if (d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()) {
    return hh + ':' + mm;
  }
  const mon = String(d.getMonth() + 1).padStart(2, '0');
  const day = String(d.getDate()).padStart(2, '0');
  if (d.getFullYear() === now.getFullYear()) {
    return mon + '-' + day;
  }
  return d.getFullYear() + '-' + mon + '-' + day;
}

export function getSourceKindBadge(item) {
  const sk = String((item && item.source_kind) || '').trim().toLowerCase();
  if (sk === 'user_upload') return { label: '发送', cls: 'upload' };
  if (sk === 'tool_write' || sk === 'tool_generated') return { label: '生成', cls: 'generated' };
  if (sk === 'astudio_attachment') return { label: '云端附件', cls: 'cloud' };
  return { label: '提及', cls: 'ref' };
}

/**
 * Deduplicates paginated file slices while preserving order (handles concurrent new-message offset drift).
 */
export function mergeSessionFilesPage(existingItems, incomingItems, { reset = false } = {}) {
  const incoming = Array.isArray(incomingItems) ? incomingItems : [];
  const base = reset ? [] : (Array.isArray(existingItems) ? existingItems : []);
  const seen = new Set();
  const out = [];
  const keyOf = it => {
    if (!it) return '';
    if (it.id) return 'id:' + String(it.id);
    if (it.path) return 'p:' + String(it.path).toLowerCase();
    return 's:' + Number(it.latest_seq || 0) + ':' + String(it.name || '').toLowerCase();
  };
  for (const it of base) {
    const k = keyOf(it);
    if (!k || seen.has(k)) continue;
    seen.add(k);
    out.push(it);
  }
  for (const it of incoming) {
    const k = keyOf(it);
    if (!k || seen.has(k)) continue;
    seen.add(k);
    out.push(it);
  }
  return out;
}

export function normalizeSessionFilesCounts(raw) {
  const c = raw && typeof raw === 'object' ? raw : {};
  return {
    all: Math.max(0, Math.trunc(Number(c.all || 0))),
    image: Math.max(0, Math.trunc(Number(c.image || 0))),
    doc: Math.max(0, Math.trunc(Number(c.doc || 0))),
    code: Math.max(0, Math.trunc(Number(c.code || 0))),
    other: Math.max(0, Math.trunc(Number(c.other || 0)))
  };
}

/**
 * Computes visibility & copy for the bottom floating "viewing history · back to latest" banner.
 */
export function isSessionFilesUnsupportedError(err) {
  if (!err) return false;
  const status = Number(err.status || 0);
  if (status === 501) return true;
  if (status !== 404) return false;
  const data = err.data;
  if (data && typeof data === 'object' && (data.error || data.message || data.code)) {
    return false;
  }
  return /404\s+page\s+not\s+found/i.test(String(err.message || ''));
}

export function computeAroundSeqBannerState(active) {
  if (!active || active.windowMode !== 'around_seq' || !active.hasMoreNewer) {
    return { visible: false, anchorSeq: 0, text: '' };
  }
  const seq = Math.max(0, Math.trunc(Number(active.anchorSeq || 0)));
  return {
    visible: true,
    anchorSeq: seq,
    text: seq > 0 ? ('正在查看历史消息 · #' + seq) : '正在查看历史消息'
  };
}

// --- Pure HTML Renderers ---

export function renderSessionFilesTabsHtml(counts, activeCategory = 'all') {
  const norm = normalizeSessionFilesCounts(counts);
  return SESSION_FILE_CATEGORIES.map(cat => {
    const act = cat.id === activeCategory;
    const cnt = norm[cat.id] || 0;
    return '<button type="button" class="sf-cat-tab' + (act ? ' active' : '') + '" role="tab"'
      + ' aria-selected="' + (act ? 'true' : 'false') + '"'
      + ' data-sf-cat="' + cat.id + '">'
      + '<span>' + cat.label + '</span>'
      + '<span class="sf-cat-cnt tabular' + (cnt === 0 ? ' is-zero' : '') + '">' + cnt + '</span>'
      + '</button>';
  }).join('');
}

export function renderSessionFilesSkeletonHtml(category = 'all') {
  if (category === 'image') {
    return '<div class="sf-img-grid" aria-busy="true" aria-label="正在加载图片">'
      + Array.from({ length: 9 }, () => '<div class="sf-img-skel"></div>').join('')
      + '</div>';
  }
  return '<div class="sf-skel-list" aria-busy="true" aria-label="正在加载会话文件">'
    + Array.from({ length: 5 }, () =>
      '<div class="sf-skel-row"><div class="sf-skel-ico"></div><div class="sf-skel-lines"><div class="sf-skel-l1"></div><div class="sf-skel-l2"></div></div></div>'
    ).join('')
    + '</div>';
}

export function renderSessionFilesEmptyOrErrorHtml({
  loading = false,
  unsupported = false,
  error = '',
  query = '',
  category = 'all',
  counts = null,
  hasSession = true
} = {}) {
  if (!hasSession) {
    return '<div class="sf-empty">'
      + '<div class="sf-empty-ico">' + SF_SVG_SESSION_FILES + '</div>'
      + '<div class="sf-empty-title">请先选择一个会话</div>'
      + '<div class="sf-empty-desc">打开任意活跃或历史对话后，即可查看该会话的全部图片、文档与代码文件</div>'
      + '</div>';
  }
  if (loading) {
    return renderSessionFilesSkeletonHtml(category);
  }
  if (unsupported) {
    return '<div class="sf-empty">'
      + '<div class="sf-empty-ico">' + SF_SVG_SESSION_FILES + '</div>'
      + '<div class="sf-empty-title">当前服务端暂不支持会话文件汇总</div>'
      + '<div class="sf-empty-desc">请将桌面端 iFlyTerm 升级至最新版本后重试。</div>'
      + '</div>';
  }
  if (error) {
    return '<div class="sf-empty is-error" role="alert">'
      + '<div class="sf-empty-title">加载会话文件失败</div>'
      + '<div class="sf-empty-desc">' + escapeHtml(error) + '</div>'
      + '<button type="button" class="btn-secondary sf-empty-btn" data-sf-act="retry">重试</button>'
      + '</div>';
  }
  const cleanQ = String(query || '').trim();
  const norm = normalizeSessionFilesCounts(counts);
  if (cleanQ) {
    const crossHit = category !== 'all' && norm.all > 0;
    return '<div class="sf-empty">'
      + '<div class="sf-empty-ico">' + SF_SVG_SEARCH + '</div>'
      + '<div class="sf-empty-title">未找到匹配「' + escapeHtml(cleanQ) + '」的文件</div>'
      + (crossHit
        ? '<div class="sf-empty-desc">全部文件中有 ' + norm.all + ' 个匹配项</div>'
        : '<div class="sf-empty-desc">可尝试输入扩展名（如 .md / .png）或更短的关键词</div>')
      + '<div class="sf-empty-actions">'
      + (crossHit ? '<button type="button" class="btn-primary sf-empty-btn" data-sf-act="switch-all">查看全部（' + norm.all + '）</button>' : '')
      + '<button type="button" class="btn-secondary sf-empty-btn" data-sf-act="clear-search">清空搜索条件</button>'
      + '</div>'
      + '</div>';
  }
  if (category !== 'all' && norm.all > 0) {
    const catMeta = SESSION_FILE_CATEGORIES.find(c => c.id === category);
    const catName = catMeta ? catMeta.label : '当前分类';
    return '<div class="sf-empty">'
      + '<div class="sf-empty-ico">' + SF_SVG_SESSION_FILES + '</div>'
      + '<div class="sf-empty-title">暂无' + escapeHtml(catName) + '文件</div>'
      + '<div class="sf-empty-desc">本会话共有 ' + norm.all + ' 个其他类型文件</div>'
      + '<button type="button" class="btn-secondary sf-empty-btn" data-sf-act="switch-all">查看全部文件</button>'
      + '</div>';
  }
  return '<div class="sf-empty">'
    + '<div class="sf-empty-ico">' + SF_SVG_SESSION_FILES + '</div>'
    + '<div class="sf-empty-title">本会话暂无文件记录</div>'
    + '<div class="sf-empty-desc">发送图片、AI 生成文档或提及代码文件后会自动汇总在这里</div>'
    + '</div>';
}

export function renderSessionFilesGridHtml(items, { query = '', nowMs = Date.now() } = {}) {
  const list = Array.isArray(items) ? items : [];
  if (list.length === 0) return '';
  return '<div class="sf-img-grid" role="list" aria-label="会话图片宫格">'
    + list.map((it, idx) => {
      const exists = it.exists !== false;
      const downloadable = it.downloadable !== false;
      const canOpen = exists && downloadable && Boolean(it.path);
      const name = String(it.name || 'image');
      const timeTxt = formatSessionFileTime(it, nowMs);
      const extTxt = String(it.ext || '').replace(/^\./, '').toUpperCase();
      const footTxt = [timeTxt, extTxt].filter(Boolean).join(' · ');
      const seq = Number(it.latest_seq || 0);
      const imgSrc = canOpen ? fileInlineUrl(it.path) : '';
      return '<div class="sf-img-tile' + (canOpen ? '' : ' is-missing') + '" role="listitem" data-sf-idx="' + idx + '">'
        + '<button type="button" class="sf-img-main" data-sf-act="open" data-sf-idx="' + idx + '" title="' + escapeHtml(name) + '">'
        + (canOpen
          ? '<img class="sf-img-thumb" src="' + escapeHtml(imgSrc) + '" alt="' + escapeHtml(name) + '" loading="lazy" decoding="async">'
          : '<div class="sf-img-missing">' + SF_SVG_BROKEN_IMAGE + '<span>已删除</span></div>')
        + (footTxt ? '<span class="sf-img-meta">' + escapeHtml(footTxt) + '</span>' : '')
        + '</button>'
        + (seq > 0
          ? '<button type="button" class="sf-img-locate" data-sf-act="locate" data-sf-seq="' + seq + '" title="定位原消息 #' + seq + '" aria-label="定位原消息">'
            + '<span class="sf-img-locate-pill">' + SF_SVG_LOCATE_MSG + '</span>'
            + '</button>'
          : '')
        + '</div>';
    }).join('')
    + '</div>';
}

function renderFileTypeIconBlockHtml(it) {
  const cat = String(it.category || 'other').toLowerCase();
  const exists = it.exists !== false;
  const downloadable = it.downloadable !== false;
  const isMissing = !exists || !downloadable;
  if (cat === 'image') {
    if (!isMissing && it.path) {
      return '<span class="sf-type-box cat-image has-thumb">'
        + '<img src="' + escapeHtml(fileInlineUrl(it.path)) + '" alt="" loading="lazy" decoding="async">'
        + '</span>';
    }
    return '<span class="sf-type-box cat-image' + (isMissing ? ' is-muted' : '') + '" aria-hidden="true">' + SF_SVG_IMAGE + '</span>';
  }
  if (cat === 'doc' && isMarkdownFileItem(it)) {
    return '<span class="sf-type-box cat-doc is-md' + (isMissing ? ' is-muted' : '') + '" aria-hidden="true"><span class="sf-md-badge mono">MD</span></span>';
  }
  if (cat === 'doc') {
    return '<span class="sf-type-box cat-doc' + (isMissing ? ' is-muted' : '') + '" aria-hidden="true">' + SF_SVG_FILE_DOC + '</span>';
  }
  if (cat === 'code') {
    return '<span class="sf-type-box cat-code' + (isMissing ? ' is-muted' : '') + '" aria-hidden="true">' + SF_SVG_FILE_CODE + '</span>';
  }
  return '<span class="sf-type-box cat-other' + (isMissing ? ' is-muted' : '') + '" aria-hidden="true">' + SF_SVG_FILE_DOC + '</span>';
}

export function renderSessionFilesListHtml(items, { query = '', nowMs = Date.now() } = {}) {
  const list = Array.isArray(items) ? items : [];
  if (list.length === 0) return '';
  const groups = groupSessionFilesByTime(list, { query, nowMs });
  const idxMap = new Map();
  list.forEach((it, idx) => idxMap.set(it, idx));

  return groups.map(grp => {
    const headHtml = grp.label
      ? '<div class="sf-group-head">' + escapeHtml(grp.label) + '</div>'
      : '';
    const cardsHtml = grp.items.map(it => {
      const idx = idxMap.get(it);
      const exists = it.exists !== false;
      const downloadable = it.downloadable !== false;
      const isAStudio = String(it.source_kind || '') === 'astudio_attachment';
      const isUnavailable = !exists || !downloadable;
      const nameHtml = highlightFilenameHtml(it.name || '未命名文件', query, { maxLen: 32 });
      const sizeTxt = Number(it.size_bytes || 0) > 0 ? formatFileSize(Number(it.size_bytes)) : '';
      const timeTxt = formatSessionFileTime(it, nowMs);
      const srcBadge = getSourceKindBadge(it);
      const occ = Number(it.occurrence_count || 0);
      const seq = Number(it.latest_seq || 0);
      const dispPath = String(it.display_path || '').trim();

      const metaParts = [];
      if (sizeTxt) metaParts.push('<span class="tabular">' + escapeHtml(sizeTxt) + '</span>');
      if (timeTxt) metaParts.push('<span class="tabular">' + escapeHtml(timeTxt) + '</span>');
      metaParts.push('<span class="sf-src-tag kind-' + srcBadge.cls + '">' + escapeHtml(srcBadge.label) + '</span>');
      if (!exists) {
        metaParts.push('<span class="sf-src-tag kind-removed">原文件已移除</span>');
      } else if (!downloadable) {
        metaParts.push('<span class="sf-src-tag kind-removed">' + (isAStudio ? '仅消息记录' : '暂不可下载') + '</span>');
      }
      if (occ > 1) {
        metaParts.push('<span class="sf-occ-txt tabular">出现 ' + occ + ' 次</span>');
      }

      return '<div class="sf-card' + (isUnavailable ? ' is-unavailable' : '') + '" data-sf-idx="' + idx + '">'
        + '<button type="button" class="sf-card-main" data-sf-act="open" data-sf-idx="' + idx + '" title="' + escapeHtml(String(it.name || '') + (dispPath ? ('\n' + dispPath) : '')) + '">'
        + renderFileTypeIconBlockHtml(it)
        + '<span class="sf-card-body">'
        + '<span class="sf-card-name">' + nameHtml + '</span>'
        + '<span class="sf-card-meta">' + metaParts.join('<span class="sf-meta-dot" aria-hidden="true">·</span>') + '</span>'
        + (dispPath ? '<span class="sf-card-path mono">' + escapeHtml(dispPath) + '</span>' : '')
        + '</span>'
        + '</button>'
        + (seq > 0
          ? '<button type="button" class="sf-locate-btn" data-sf-act="locate" data-sf-seq="' + seq + '" title="定位到原消息 #' + seq + '" aria-label="定位原消息">'
            + SF_SVG_LOCATE_MSG
            + '<span class="sf-locate-lbl-full">定位消息</span>'
            + '<span class="sf-locate-lbl-short">定位</span>'
            + '</button>'
          : '')
        + '</div>';
    }).join('');
    return '<div class="sf-group">' + headHtml + '<div class="sf-card-list">' + cardsHtml + '</div></div>';
  }).join('');
}

export function renderSessionFilesFooterHtml({ loadingMore = false, hasMore = false, total = 0, loadedCount = 0 } = {}) {
  if (loadedCount <= 0) return '';
  if (loadingMore) {
    return '<div class="sf-list-foot" role="status"><span class="spinner sm" aria-hidden="true"></span><span>正在加载更多…</span></div>';
  }
  if (hasMore) {
    const rem = Math.max(1, Number(total || 0) - Number(loadedCount || 0));
    return '<div class="sf-list-foot">'
      + '<button type="button" class="btn-secondary sf-load-more-btn" data-sf-act="load-more">显示更多（剩余 ' + rem + ' 项）</button>'
      + '</div>';
  }
  return '<div class="sf-list-foot is-end tabular">已展示全部 ' + Math.max(loadedCount, Number(total || 0)) + ' 个文件</div>';
}

// --- Stateful Workbench Controller ---

export class SessionFilesController {
  constructor({
    mountEl,
    onOpenImage,
    onPreviewFile,
    onLocateSeq,
    onToast,
    getSessionGen
  }) {
    this.mountEl = mountEl;
    this.onOpenImage = onOpenImage;
    this.onPreviewFile = onPreviewFile;
    this.onLocateSeq = onLocateSeq;
    this.onToast = onToast;
    this.getSessionGen = getSessionGen;

    this.active = false;
    this.getTarget = null;
    this.lastSessionKey = '';

    this.category = 'all';
    this.query = '';
    this.counts = normalizeSessionFilesCounts(null);
    this.items = [];
    this.total = 0;
    this.offset = 0;
    this.hasMore = false;
    this.loading = false;
    this.loadingMore = false;
    this.searching = false;
    this.unsupported = false;
    this.error = '';

    this.reqGen = 0;
    this.abortCtrl = null;
    this.searchTimer = null;
    this.savedScrollTop = 0;

    this._shellMounted = false;
    this._els = {};
  }

  _targetKey(t) {
    if (!t) return '';
    return String(t.conversationId || '') + '|' + String(t.boundPid || 0);
  }

  _cancelInflight() {
    this.reqGen++;
    if (this.searchTimer) {
      clearTimeout(this.searchTimer);
      this.searchTimer = null;
    }
    if (this.abortCtrl) {
      try { this.abortCtrl.abort(); } catch {}
      this.abortCtrl = null;
    }
  }

  _ensureShell() {
    if (this._shellMounted || !this.mountEl) return;
    this._shellMounted = true;
    this.mountEl.innerHTML =
      '<div class="sf-shell">'
      + '<div class="sf-top">'
        + '<div class="sf-head-row">'
          + '<span class="sf-head-title">会话文件 <span class="sf-head-total tabular" id="sfHeadTotal"></span></span>'
          + '<button type="button" class="mini-btn sf-refresh-btn" id="sfBtnRefresh" title="刷新会话文件" aria-label="刷新会话文件">' + SF_SVG_REFRESH + '<span>刷新</span></button>'
        + '</div>'
        + '<div class="sf-search-box">'
          + '<span class="sf-search-ico" id="sfSearchIco" aria-hidden="true">' + SF_SVG_SEARCH + '</span>'
          + '<input type="search" class="sf-search-input" id="sfSearchInput" placeholder="搜索文件名或扩展名（如 .md / .png）" autocomplete="off" spellcheck="false" aria-label="搜索会话文件">'
          + '<button type="button" class="sf-search-clear hidden" id="sfBtnClearSearch" title="清空搜索" aria-label="清空搜索">×</button>'
        + '</div>'
        + '<div class="sf-cat-tabs" id="sfCatTabs" role="tablist" aria-label="文件分类筛选"></div>'
      + '</div>'
      + '<div class="sf-scroll" id="sfScrollBody"></div>'
      + '</div>';

    this._els = {
      headTotal: this.mountEl.querySelector('#sfHeadTotal'),
      refreshBtn: this.mountEl.querySelector('#sfBtnRefresh'),
      searchIco: this.mountEl.querySelector('#sfSearchIco'),
      searchInput: this.mountEl.querySelector('#sfSearchInput'),
      clearBtn: this.mountEl.querySelector('#sfBtnClearSearch'),
      catTabs: this.mountEl.querySelector('#sfCatTabs'),
      scrollBody: this.mountEl.querySelector('#sfScrollBody')
    };

    const { refreshBtn, searchInput, clearBtn, catTabs, scrollBody } = this._els;

    if (refreshBtn) {
      refreshBtn.onclick = () => this.refresh({ forceLoading: false });
    }
    if (searchInput) {
      let imeComposing = false;
      const scheduleSearch = () => {
        const nextQ = String(searchInput.value || '').trim();
        this.query = nextQ;
        if (clearBtn) clearBtn.classList.toggle('hidden', !nextQ);
        if (this.searchTimer) clearTimeout(this.searchTimer);
        this.searching = true;
        this._updateSearchIndicator();
        this.searchTimer = setTimeout(() => {
          this.searchTimer = null;
          this._loadPage({ reset: true, showSkeleton: this.items.length === 0 });
        }, 200);
      };
      searchInput.addEventListener('compositionstart', () => { imeComposing = true; });
      searchInput.addEventListener('compositionend', () => {
        imeComposing = false;
        scheduleSearch();
      });
      searchInput.oninput = e => {
        if (imeComposing || (e && e.isComposing)) return;
        scheduleSearch();
      };
    }
    if (clearBtn) {
      clearBtn.onclick = () => {
        this.clearSearch({ focusInput: true });
      };
    }
    if (catTabs) {
      catTabs.onclick = e => {
        const btn = e.target.closest('[data-sf-cat]');
        if (!btn) return;
        const nextCat = btn.dataset.sfCat || 'all';
        if (nextCat === this.category) return;
        this.category = nextCat;
        this.savedScrollTop = 0;
        if (scrollBody) scrollBody.scrollTop = 0;
        this._renderTabs();
        this._loadPage({ reset: true, showSkeleton: true });
      };
    }
    if (scrollBody) {
      scrollBody.addEventListener('scroll', () => {
        this.savedScrollTop = scrollBody.scrollTop;
        if (!this.active || this.loading || this.loadingMore || !this.hasMore) return;
        const dist = scrollBody.scrollHeight - (scrollBody.scrollTop + scrollBody.clientHeight);
        if (dist <= 240) {
          this._loadPage({ reset: false, showSkeleton: false });
        }
      }, { passive: true });

      // CSP-safe capture-phase image error fallback (no inline onerror attributes).
      scrollBody.addEventListener('error', e => {
        const img = e && e.target;
        if (!img || img.tagName !== 'IMG') return;
        const tileMain = img.closest && img.closest('.sf-img-main');
        if (tileMain) {
          const tile = tileMain.closest('.sf-img-tile');
          if (tile) tile.classList.add('is-missing');
          const placeholder = document.createElement('div');
          placeholder.className = 'sf-img-missing';
          placeholder.innerHTML = SF_SVG_BROKEN_IMAGE + '<span>加载失败</span>';
          img.replaceWith(placeholder);
          return;
        }
        const typeBox = img.closest && img.closest('.sf-type-box');
        if (typeBox) {
          typeBox.classList.remove('has-thumb');
          typeBox.classList.add('is-muted');
          typeBox.innerHTML = SF_SVG_IMAGE;
        }
      }, true);

      scrollBody.onclick = e => {
        const locateBtn = e.target.closest('[data-sf-act="locate"]');
        if (locateBtn) {
          e.stopPropagation();
          const seq = Number(locateBtn.dataset.sfSeq || 0);
          if (seq > 0 && this.onLocateSeq) this.onLocateSeq(seq);
          return;
        }
        const actBtn = e.target.closest('[data-sf-act]');
        if (!actBtn) return;
        const act = actBtn.dataset.sfAct;
        if (act === 'load-more') {
          this._loadPage({ reset: false, showSkeleton: false });
        } else if (act === 'retry') {
          this._loadPage({ reset: true, showSkeleton: true });
        } else if (act === 'clear-search') {
          this.clearSearch({ focusInput: true });
        } else if (act === 'switch-all') {
          this.category = 'all';
          this.savedScrollTop = 0;
          this._renderTabs();
          this._loadPage({ reset: true, showSkeleton: true });
        } else if (act === 'open') {
          const idx = Number(actBtn.dataset.sfIdx);
          const item = Number.isInteger(idx) ? this.items[idx] : null;
          if (item) this._handleOpenItem(item);
        }
      };
    }
  }

  _handleOpenItem(item) {
    const exists = item.exists !== false;
    const downloadable = item.downloadable !== false;
    if (!exists || !downloadable || !item.path) {
      const msg = !exists
        ? '原文件已移动或删除，可点击右侧「定位」查看原消息'
        : '该附件仅保留消息记录，可点击右侧「定位」查看原消息';
      if (this.onToast) this.onToast(msg);
      return;
    }
    if (String(item.category || '').toLowerCase() === 'image') {
      const gallery = this.items
        .filter(x => x && String(x.category || '').toLowerCase() === 'image' && x.exists !== false && x.downloadable !== false && x.path)
        .map(x => x.path);
      if (this.onOpenImage) {
        this.onOpenImage(item.path, gallery.length > 0 ? gallery : [item.path]);
      }
      return;
    }
    if (this.onPreviewFile) {
      this.onPreviewFile(item.path, item);
    }
  }

  _updateSearchIndicator() {
    if (!this._els.searchIco) return;
    if (this.searching) {
      this._els.searchIco.innerHTML = '<span class="spinner xs" aria-hidden="true"></span>';
    } else {
      this._els.searchIco.innerHTML = SF_SVG_SEARCH;
    }
  }

  _renderTabs() {
    if (this._els.catTabs) {
      this._els.catTabs.innerHTML = renderSessionFilesTabsHtml(this.counts, this.category);
    }
    if (this._els.headTotal) {
      this._els.headTotal.textContent = this.unsupported ? '' : ('(' + this.counts.all + ')');
    }
  }

  _renderBody() {
    const el = this._els.scrollBody;
    if (!el) return;
    const t = this.getTarget ? this.getTarget() : null;
    const hasSession = !!(t && (t.conversationId || Number(t.boundPid || 0) > 0));
    if (!hasSession || this.loading || this.unsupported || this.error || this.items.length === 0) {
      el.innerHTML = renderSessionFilesEmptyOrErrorHtml({
        loading: this.loading,
        unsupported: this.unsupported,
        error: this.error,
        query: this.query,
        category: this.category,
        counts: this.counts,
        hasSession
      });
      return;
    }
    const nowMs = Date.now();
    const contentHtml = this.category === 'image'
      ? renderSessionFilesGridHtml(this.items, { query: this.query, nowMs })
      : renderSessionFilesListHtml(this.items, { query: this.query, nowMs });
    const footHtml = renderSessionFilesFooterHtml({
      loadingMore: this.loadingMore,
      hasMore: this.hasMore,
      total: this.total,
      loadedCount: this.items.length
    });
    el.innerHTML = contentHtml + footHtml;
  }

  start(getTarget) {
    this.getTarget = getTarget;
    this.active = true;
    this._ensureShell();
    const t = getTarget ? getTarget() : null;
    const nextKey = this._targetKey(t);
    const sessionChanged = nextKey !== this.lastSessionKey;
    if (sessionChanged) {
      this.resetForSessionChange();
      return;
    }
    this._renderTabs();
    this._renderBody();
    if (this._els.scrollBody && this.savedScrollTop > 0) {
      const targetTop = this.savedScrollTop;
      requestAnimationFrame(() => {
        if (this.active && this._els.scrollBody) {
          this._els.scrollBody.scrollTop = targetTop;
        }
      });
    }
    if (this.items.length === 0 && !this.loading && !this.unsupported && (t && (t.conversationId || t.boundPid > 0))) {
      this._loadPage({ reset: true, showSkeleton: true });
    }
  }

  stop() {
    if (this._els.scrollBody) {
      this.savedScrollTop = this._els.scrollBody.scrollTop;
    }
    this.active = false;
    this._cancelInflight();
    this.loading = false;
    this.loadingMore = false;
    this.searching = false;
    this._updateSearchIndicator();
  }

  resetForSessionChange() {
    this._cancelInflight();
    const t = this.getTarget ? this.getTarget() : null;
    this.lastSessionKey = this._targetKey(t);
    this.category = 'all';
    this.query = '';
    this.counts = normalizeSessionFilesCounts(null);
    this.items = [];
    this.total = 0;
    this.offset = 0;
    this.hasMore = false;
    this.loading = false;
    this.loadingMore = false;
    this.searching = false;
    this.unsupported = false;
    this.error = '';
    this.savedScrollTop = 0;
    if (this._els.searchInput) this._els.searchInput.value = '';
    if (this._els.clearBtn) this._els.clearBtn.classList.add('hidden');
    if (this._els.scrollBody) this._els.scrollBody.scrollTop = 0;
    this._updateSearchIndicator();
    if (this.active) {
      this._renderTabs();
      if (t && (t.conversationId || Number(t.boundPid || 0) > 0)) {
        this._loadPage({ reset: true, showSkeleton: true });
      } else {
        this._renderBody();
      }
    }
  }

  clearSearch({ focusInput = false } = {}) {
    this.query = '';
    if (this._els.searchInput) {
      this._els.searchInput.value = '';
      if (focusInput) {
        try { this._els.searchInput.focus(); } catch {}
      }
    }
    if (this._els.clearBtn) this._els.clearBtn.classList.add('hidden');
    this._loadPage({ reset: true, showSkeleton: this.items.length === 0 });
  }

  /**
   * Returns true if Escape cleared an active search query (keeping drawer open);
   * returns false when query is already empty so caller can close drawer & restore focus.
   */
  handleEscape() {
    if (!this.active) return false;
    const curVal = this._els.searchInput ? String(this._els.searchInput.value || '').trim() : this.query;
    if (curVal) {
      this.clearSearch({ focusInput: true });
      return true;
    }
    return false;
  }

  refresh({ forceLoading = false } = {}) {
    if (!this.active) return;
    this._loadPage({ reset: true, showSkeleton: forceLoading || this.items.length === 0 });
  }

  async _loadPage({ reset = true, showSkeleton = false } = {}) {
    if (!this.active || !this.getTarget) return;
    const t = this.getTarget();
    const convId = (t && t.conversationId) || '';
    const pid = Number((t && t.boundPid) || 0);
    if (!convId && !(pid > 0)) {
      this.loading = false;
      this.loadingMore = false;
      this.searching = false;
      this._updateSearchIndicator();
      this._renderTabs();
      this._renderBody();
      return;
    }
    if (!reset && (this.loadingMore || !this.hasMore)) return;

    this._cancelInflight();
    const myGen = this.reqGen;
    const mySessGen = this.getSessionGen ? this.getSessionGen() : 0;
    const reqKey = this._targetKey(t);
    const ac = new AbortController();
    this.abortCtrl = ac;

    const reqOffset = reset ? 0 : this.offset;
    if (reset) {
      this.loading = showSkeleton;
      this.loadingMore = false;
      this.error = '';
      this.unsupported = false;
    } else {
      this.loadingMore = true;
    }
    this._renderTabs();
    this._renderBody();

    try {
      const resp = await fetchSessionFiles({
        conversationId: convId,
        pid,
        category: this.category,
        q: this.query,
        offset: reqOffset,
        limit: SESSION_FILES_PAGE_LIMIT,
        signal: ac.signal
      });
      if (myGen !== this.reqGen || !this.active) return;
      if (this.getSessionGen && this.getSessionGen() !== mySessGen) return;
      if (this._targetKey(this.getTarget()) !== reqKey) return;

      const list = Array.isArray(resp && resp.items) ? resp.items : [];
      this.counts = normalizeSessionFilesCounts(resp && resp.counts);
      this.total = Math.max(0, Math.trunc(Number((resp && resp.total) || list.length)));
      this.items = mergeSessionFilesPage(this.items, list, { reset });
      this.offset = reqOffset + list.length;
      this.hasMore = Boolean(resp && resp.has_more) && list.length > 0 && this.items.length < this.total;
      this.error = '';
      this.unsupported = false;
    } catch (err) {
      if (err && err.name === 'AbortError') return;
      if (myGen !== this.reqGen || !this.active) return;
      if (this.getSessionGen && this.getSessionGen() !== mySessGen) return;
      if (reset && isSessionFilesUnsupportedError(err)) {
        this.unsupported = true;
        this.error = '';
        this.items = [];
      } else {
        const msg = (err && err.message) || '请求失败，请稍后重试';
        if (reset) {
          this.unsupported = false;
          this.error = msg;
          this.items = [];
        } else if (this.onToast) {
          this.onToast('加载更多文件失败：' + msg);
        }
      }
    } finally {
      if (myGen === this.reqGen) {
        this.loading = false;
        this.loadingMore = false;
        this.searching = false;
        if (this.abortCtrl === ac) this.abortCtrl = null;
        this._updateSearchIndicator();
        this._renderTabs();
        this._renderBody();
      }
    }
  }
}
