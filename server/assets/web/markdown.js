// Zero-dependency XSS-safe Markdown renderer & content extractors for iFlyTerm Web Chat.
// Pure module (no DOM required) so it can be unit-tested directly under Node.js.

import { isSequenceDiagramBlock, renderSequenceCardHtml } from './sequence_diagram.js';

export function escapeHtml(str) {
  return String(str == null ? '' : str)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

export function sanitizeUrl(raw) {
  const s = String(raw || '').trim();
  if (!s) return null;
  // Strip ASCII control characters & whitespace obfuscation before scheme inspection.
  const cleaned = s.replace(/[\u0000-\u001f\u007f]+/g, '');
  if (/^file:\/\//i.test(cleaned)) {
    return { kind: 'file', href: cleaned };
  }
  if (/^(https?:|mailto:)/i.test(cleaned)) {
    return { kind: 'external', href: cleaned };
  }
  return null;
}

export function normalizeFileLinkPath(raw) {
  let s = String(raw || '').trim();
  if (!s) return '';
  if (/^file:\/\//i.test(s)) {
    try {
      let p = decodeURIComponent(s.replace(/^file:\/+/i, ''));
      if (/^[a-zA-Z]:/.test(p)) {
        return p.replace(/\//g, '\\').replace(/#L\d+(?:-L?\d+)?$/i, '');
      }
      return ('/' + p).replace(/#L\d+(?:-L?\d+)?$/i, '');
    } catch {
      return s;
    }
  }
  return s.replace(/#L\d+(?:-L?\d+)?$/i, '');
}

export function shortConvId(convId) {
  if (!convId) return '';
  let raw = String(convId);
  const isAStudio = raw.startsWith('astudio:');
  const colon = raw.indexOf(':');
  if (colon >= 0) raw = raw.slice(colon + 1);
  if (isAStudio && raw.toLowerCase().startsWith('thread-')) raw = raw.slice(7);
  const alnum = raw.replace(/[^a-zA-Z0-9]/g, '');
  return alnum ? '#' + alnum.slice(0, 4).toLowerCase() : '';
}

export function middleTruncatePath(rawPath, maxLen = 36) {
  const s = String(rawPath || '').trim();
  if (!s || maxLen <= 5 || s.length <= maxLen) return s;
  const sep = s.includes('\\') && !s.includes('/') ? '\\' : '/';
  const normalized = s.replace(/[\\/]+$/, '');
  const parts = normalized.split(/[\\/]+/).filter(Boolean);
  if (parts.length >= 3) {
    const driveMatch = /^[a-zA-Z]:/.exec(normalized);
    const head = driveMatch ? (driveMatch[0] + sep) : (normalized.startsWith('/') ? '/' + parts[0] : parts[0]);
    const tail = parts[parts.length - 1];
    const tail2 = parts[parts.length - 2] + sep + tail;
    const cand2 = head + (head.endsWith(sep) ? '' : sep) + '…' + sep + tail2;
    if (cand2.length <= maxLen) return cand2;
    const cand1 = head + (head.endsWith(sep) ? '' : sep) + '…' + sep + tail;
    if (cand1.length <= maxLen) return cand1;
  }
  const keepRight = Math.max(8, Math.floor((maxLen - 1) * 0.6));
  const keepLeft = Math.max(3, maxLen - 1 - keepRight);
  return s.slice(0, keepLeft) + '…' + s.slice(s.length - keepRight);
}

export function formatFileSize(bytes) {
  const n = Number(bytes);
  if (!Number.isFinite(n) || n < 0) return '';
  if (n < 1024) return n + ' B';
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
  if (n < 1024 * 1024 * 1024) return (n / (1024 * 1024)).toFixed(1) + ' MB';
  return (n / (1024 * 1024 * 1024)).toFixed(2) + ' GB';
}

export function formatRelativeTime(isoOrMs) {
  if (!isoOrMs) return '';
  const ts = typeof isoOrMs === 'number' ? (isoOrMs < 1e12 ? isoOrMs * 1000 : isoOrMs) : Date.parse(isoOrMs);
  if (!Number.isFinite(ts) || ts <= 0) return '';
  const diff = Math.max(0, Date.now() - ts);
  if (diff < 60_000) return '刚刚';
  if (diff < 3_600_000) return Math.floor(diff / 60_000) + ' 分钟前';
  if (diff < 86_400_000) return Math.floor(diff / 3_600_000) + ' 小时前';
  if (diff < 7 * 86_400_000) return Math.floor(diff / 86_400_000) + ' 天前';
  const d = new Date(ts);
  return (d.getMonth() + 1) + '/' + d.getDate();
}

export function formatTimeDividerLabel(ts, nowMs = Date.now()) {
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return '';
  const now = new Date(nowMs);
  const pad = n => (n < 10 ? '0' + n : '' + n);
  const hm = pad(d.getHours()) + ':' + pad(d.getMinutes());
  const startOfDay = dt => new Date(dt.getFullYear(), dt.getMonth(), dt.getDate()).getTime();
  const dayDiff = Math.round((startOfDay(now) - startOfDay(d)) / 86_400_000);
  if (dayDiff === 0) return '今天 ' + hm;
  if (dayDiff === 1) return '昨天 ' + hm;
  if (d.getFullYear() !== now.getFullYear()) {
    return d.getFullYear() + '年' + (d.getMonth() + 1) + '月' + d.getDate() + '日 ' + hm;
  }
  return (d.getMonth() + 1) + '月' + d.getDate() + '日 ' + hm;
}

export function formatShortClock(iso) {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const pad = n => (n < 10 ? '0' + n : '' + n);
  return pad(d.getHours()) + ':' + pad(d.getMinutes());
}

const QUOTE_MAX_CHARS = 600;
const QUOTE_MAX_LINES = 10;
const QUOTE_CODE_FOLD_LINES = 6;

function localPathBaseName(rawPath) {
  const s = String(rawPath || '').replace(/[/\\]+$/, '');
  if (!s) return String(rawPath || '');
  const idx = Math.max(s.lastIndexOf('/'), s.lastIndexOf('\\'));
  return idx >= 0 ? (s.slice(idx + 1) || s) : s;
}

function collapseLongFencedCodeBlocks(text) {
  const lines = text.split('\n');
  const out = [];
  let i = 0;
  while (i < lines.length) {
    const m = /^\s*(```+|~~~+)\s*([^\s`~]*)\s*$/.exec(lines[i]);
    if (!m) {
      out.push(lines[i]);
      i++;
      continue;
    }
    const fence = m[1];
    const fenceChar = fence[0];
    const fenceLen = fence.length;
    const lang = m[2] || '';
    const closeRe = new RegExp('^\\s*' + fenceChar + '{' + fenceLen + ',}\\s*$');
    const codeLines = [];
    let closed = false;
    i++;
    while (i < lines.length) {
      if (closeRe.test(lines[i])) {
        closed = true;
        i++;
        break;
      }
      codeLines.push(lines[i]);
      i++;
    }
    if (codeLines.length > QUOTE_CODE_FOLD_LINES) {
      out.push(fence + lang);
      out.push('...（代码已省略）');
      out.push(fence);
    } else {
      out.push(fence + lang);
      for (const cl of codeLines) out.push(cl);
      if (closed) out.push(fence);
    }
  }
  return out.join('\n');
}

// Strip leading hidden voice-mode directive protocol block (`[语音模式指令]...[/语音模式指令]`)
// as well as legacy direct-main voice headers so Web UI only renders the user's spoken words.
export function stripLeadingVoiceDirective(raw) {
  const s = String(raw == null ? '' : raw).replace(/\r\n/g, '\n').replace(/\r/g, '\n');
  const trimmed = s.replace(/^[ \t\n]+/, '');
  if (trimmed.startsWith('[语音模式指令]')) {
    const rest = trimmed.slice('[语音模式指令]'.length);
    const endIdx = rest.indexOf('[/语音模式指令]');
    if (endIdx >= 0) {
      return {
        isVoice: true,
        text: rest.slice(endIdx + '[/语音模式指令]'.length).replace(/^[ \t\n]+/, '')
      };
    }
  }
  if (trimmed.startsWith('[语音通话・需求整理模式续接：') || trimmed.startsWith('[语音通话需求整理模式续接：')) {
    const closeIdx = trimmed.indexOf(']');
    if (closeIdx >= 0) {
      return {
        isVoice: true,
        text: trimmed.slice(closeIdx + 1).replace(/^[ \t\n]+/, '')
      };
    }
  }
  if (trimmed.startsWith('[语音通话・需求整理模式 |') || trimmed.startsWith('[语音通话需求整理模式 |')) {
    const markerIdx = trimmed.indexOf('\n用户语音：');
    if (markerIdx >= 0) {
      return {
        isVoice: true,
        text: trimmed.slice(markerIdx + '\n用户语音：'.length).replace(/^[ \t\n]+/, '')
      };
    }
  }
  if (trimmed.startsWith('[语音通话模式进行中：')) {
    const closeIdx = trimmed.indexOf(']');
    if (closeIdx >= 0) {
      return {
        isVoice: true,
        text: trimmed.slice(closeIdx + 1).replace(/^[ \t\n]+/, '')
      };
    }
  }
  return { isVoice: false, text: s };
}

// Sanitize a message or user selection into a clean, bounded quote excerpt
// (anti-nesting, base64 cleanup, long fenced code folding, max 10 lines / 600 chars).
export function sanitizeQuoteExcerpt(raw, isSelection = false) {
  let s = stripLeadingVoiceDirective(raw).text;

  // Strip nested quote blocks to prevent quote-inside-quote loops.
  const nestedQuoteRe = /\[引用消息[^\]]*\][\s\S]*?\[\/引用消息\]\s*/g;
  let prev = '';
  while (s !== prev) {
    prev = s;
    s = s.replace(nestedQuoteRe, '');
  }

  // Strip attachment / local path header lines and trailing alias-mapping footer lines.
  const keptLines = [];
  for (const line of s.split('\n')) {
    if (/^\s*\[(附图路径|本地路径|本地目录):\s*.+?\]\s*$/.test(line)) {
      continue;
    }
    if (/^\s*\[iFlyTerm 别名映射:\s*[^\r\n\]]+\]\s*$/.test(line)) {
      continue;
    }
    keptLines.push(line);
  }
  s = keptLines.join('\n');

  // Replace Markdown inline base64 images first, then bare base64 data-URI images.
  s = s.replace(/!\[[^\]]*\]\(data:image\/[a-z0-9.+-]+;base64,[A-Za-z0-9+/=_-]+\)/gi, '[图片]');
  s = s.replace(/data:image\/[a-z0-9.+-]+;base64,[A-Za-z0-9+/=_-]+/gi, '[图片]');

  // Fold long fenced code blocks (> 6 lines) when quoting an entire message.
  if (!isSelection) {
    s = collapseLongFencedCodeBlocks(s);
  }

  // Normalize excessive blank lines and trim outer whitespace.
  s = s.replace(/\n{3,}/g, '\n\n').trim();
  if (!s) return '';

  let lines = s.split('\n');
  let truncated = false;
  if (lines.length > QUOTE_MAX_LINES) {
    lines = lines.slice(0, QUOTE_MAX_LINES);
    truncated = true;
  }
  let res = lines.join('\n').trimEnd();
  if (res.length > QUOTE_MAX_CHARS) {
    res = res.slice(0, QUOTE_MAX_CHARS - 1).trimEnd();
    truncated = true;
  }
  if (truncated) {
    if (!res.endsWith('…')) {
      if (res.length >= QUOTE_MAX_CHARS) {
        res = res.slice(0, QUOTE_MAX_CHARS - 1).trimEnd();
      }
      res += '…';
    }
  }
  return res;
}

function normalizeQuoteRoleLabel(rawRole) {
  const s = String(rawRole == null ? '' : rawRole).trim();
  if (!s) return 'AI 助手';
  const low = s.toLowerCase();
  if (low === 'user' || s === '你') return '你';
  if (low === 'assistant' || low === 'ai' || s === 'AI 助手') return 'AI 助手';
  return s;
}

// Build cross-platform plain-text quoted prompt compatible with Web & Android & all CLIs.
// Uses pure ASCII `|` separator in the header so Windows ConPTY / CLI paste layers never strip it.
export function buildQuotedPrompt(quote, bodyText) {
  const body = String(bodyText == null ? '' : bodyText).trim();
  if (!quote) return body;
  const seqNum = Number(quote.seq || 0);
  const roleLabel = normalizeQuoteRoleLabel(quote.role);
  const excerpt = sanitizeQuoteExcerpt(quote.text || '', !!quote.isSelection) || '（空消息）';
  const quotedLines = excerpt.split('\n').map(l => (l ? '> ' + l : '>')).join('\n');
  const header = seqNum > 0
    ? ('[引用消息 #' + seqNum + ' | ' + roleLabel + ']')
    : ('[引用消息 | ' + roleLabel + ']');
  const block = header + '\n' + quotedLines + '\n[/引用消息]';
  if (!body) return block;
  const startsWithMetaHeader = body.startsWith('[附图路径:')
    || body.startsWith('[本地路径:')
    || body.startsWith('[本地目录:');
  return block + (startsWithMetaHeader ? '\n' : '\n\n') + body;
}

// Unified parser for user messages (aligned 100% with Android ChatQuoteHelper):
// extracts optional leading quote block, then leading contiguous [附图路径: ...],
// [本地路径: ...], [本地目录: ...] header lines, preserving all remaining lines verbatim as cleanText.
// Accepts new ASCII `|` separator, legacy `·`/`•`/`-` separators, and whitespace-only headers
// (produced when Windows ConPTY / CLI paste layers drop `·` U+00B7).
export function parseUserMessageMeta(content) {
  const voiceStripped = stripLeadingVoiceDirective(content);
  const isVoice = voiceStripped.isVoice;
  let raw = voiceStripped.text;
  let quote = null;

  const quoteRe = /^\s*\[引用消息(?:[ \t]*#(\d+))?(?:(?:[ \t]*[·•|\-][ \t]*|[ \t]+)([^\s·•|\-\]][^\r\n\]]*?))?(?:[ \t]*[·•|\-])?[ \t]*\][ \t]*\n([\s\S]*?)\n[ \t]*\[\/引用消息\][ \t]*(?:\n)*/;
  const qm = quoteRe.exec(raw);
  if (qm) {
    const seq = Number(qm[1] || 0);
    const role = normalizeQuoteRoleLabel(qm[2]);
    const bodyLines = (qm[3] || '').split('\n').map(ln => ln.replace(/^\s*>\s?/, ''));
    const excerptText = bodyLines.join('\n').trim();
    if (excerptText) {
      quote = {
        seq: Number.isSafeInteger(seq) && seq > 0 && seq <= 2147483647 ? seq : 0,
        role,
        text: excerptText
      };
    }
    raw = raw.slice(qm[0].length);
  }

  const images = [];
  const localPaths = [];
  const imgLineRe = /^\s*\[附图路径:\s*(.+?)\]\s*$/;
  const localFileRe = /^\s*\[本地路径:\s*(.+?)\]\s*$/;
  const localDirRe = /^\s*\[本地目录:\s*(.+?)\]\s*$/;

  const lines = raw.split('\n');
  let bodyStart = lines.length;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (line.trim() === '') {
      continue;
    }
    let m = imgLineRe.exec(line);
    if (m && m[1]) {
      images.push(m[1].trim());
      continue;
    }
    m = localFileRe.exec(line);
    if (m && m[1]) {
      const p = m[1].trim();
      localPaths.push({ path: p, isDir: false, name: localPathBaseName(p) });
      continue;
    }
    m = localDirRe.exec(line);
    if (m && m[1]) {
      const p = m[1].trim();
      localPaths.push({ path: p, isDir: true, name: localPathBaseName(p) });
      continue;
    }
    bodyStart = i;
    break;
  }

  let cleanText = bodyStart < lines.length
    ? lines.slice(bodyStart).join('\n').replace(/^\n+/, '').replace(/\n+$/, '')
    : '';

  // Strip trailing single-line "[iFlyTerm 别名映射: ...]" annotation appended for backend routing,
  // without touching user prose in the middle of the message.
  const aliasFooterRe = /(?:^|\n)[ \t]*\[iFlyTerm 别名映射:\s*[^\r\n\]]+\][ \t]*$/;
  while (aliasFooterRe.test(cleanText)) {
    cleanText = cleanText.replace(aliasFooterRe, '').replace(/\n+$/, '');
  }

  return {
    isVoice,
    quote,
    images,
    localPaths,
    cleanText
  };
}

// Extract "[附图路径: <path>]" lines from user messages (aligned with Android ChatImageHelper).
export function extractUserImages(text) {
  const meta = parseUserMessageMeta(text);
  return {
    images: meta.images,
    cleanText: meta.cleanText
  };
}

const DELIVERABLE_EXTS = new Set([
  'apk', 'aab', 'ipa', 'exe', 'msi', 'dmg', 'pkg', 'deb', 'rpm', 'appimage',
  'zip', 'tar', 'gz', 'tgz', '7z', 'rar', 'pdf', 'doc', 'docx', 'xls', 'xlsx', 'ppt', 'pptx',
  'png', 'jpg', 'jpeg', 'webp', 'gif', 'mp4', 'mov', 'mp3', 'wav'
]);
const PILL_EXTS = new Set([
  'md', 'txt', 'log', 'json', 'yaml', 'yml', 'toml', 'xml', 'csv', 'sql',
  'go', 'kt', 'java', 'py', 'js', 'ts', 'tsx', 'jsx', 'css', 'scss', 'html', 'htm',
  'c', 'cc', 'cpp', 'h', 'hpp', 'rs', 'sh', 'ps1', 'bat', 'cmd', 'svg'
]);

const IMAGE_FILE_RE = /\.(png|jpe?g|webp|gif)$/i;
const BINARY_FILE_RE = /\.(apk|aab|ipa|exe|msi|dll|so|dylib|dmg|pkg|deb|rpm|appimage|zip|tar|gz|tgz|7z|rar|pdf|docx?|xlsx?|pptx?|mp4|mov|mp3|wav|woff2?|ttf|otf|bin|dat|iso|img|class|pyc|o|a|lib|pdb|dmp)$/i;

export function isImageFilePath(filePath) {
  return IMAGE_FILE_RE.test(normalizeFileLinkPath(filePath));
}

export function isBinaryFilePath(filePath) {
  return BINARY_FILE_RE.test(normalizeFileLinkPath(filePath));
}

export function isPreviewableFilePath(filePath) {
  const clean = normalizeFileLinkPath(filePath);
  if (!clean) return false;
  return isImageFilePath(clean) || !isBinaryFilePath(clean);
}

export function extractAssistantFiles(text) {
  const raw = String(text || '');
  const seen = new Set();
  const deliverables = [];
  const pills = [];
  const addPath = candidate => {
    const p = normalizeFileLinkPath(candidate).replace(/[),.;:!?`'"\]>，。；：！？）】]+$/, '');
    if (!p || p.length < 4 || p.length > 420) return;
    const key = p.toLowerCase();
    if (seen.has(key)) return;
    const base = p.replace(/^.*[/\\]/, '');
    const dot = base.lastIndexOf('.');
    if (dot <= 0 || dot === base.length - 1) return;
    const ext = base.slice(dot + 1).toLowerCase();
    if (!DELIVERABLE_EXTS.has(ext) && !PILL_EXTS.has(ext)) return;
    seen.add(key);
    const entry = { path: p, name: base, ext };
    if (DELIVERABLE_EXTS.has(ext)) deliverables.push(entry);
    else pills.push(entry);
  };

  // Match file:/// URLs and Windows absolute paths (e.g. C:\workspace\demo.go or C:/tmp/a.apk)
  const fileUrlRe = /file:\/\/\/[^\s<>)"'`]+/gi;
  let m;
  while ((m = fileUrlRe.exec(raw)) !== null) {
    addPath(m[0]);
  }
  const winPathRe = /(?:^|[\s(`"'\[：:，,（【])([A-Za-z]:\\[^\s<>|"*?`'"\])，。；：！？）】]+(?:\.[A-Za-z0-9]{1,10}))/g;
  while ((m = winPathRe.exec(raw)) !== null) {
    addPath(m[1]);
  }
  return { deliverables: deliverables.slice(0, 8), pills: pills.slice(0, 12) };
}

// Lightweight token-safe syntax highlighter (operates on raw text, escapes every slice).
const KW_SET = new Set([
  'func', 'return', 'if', 'else', 'for', 'range', 'switch', 'case', 'default', 'defer', 'go',
  'package', 'import', 'type', 'struct', 'interface', 'var', 'const', 'let', 'function', 'async',
  'await', 'class', 'extends', 'new', 'try', 'catch', 'finally', 'throw', 'export', 'from',
  'def', 'elif', 'with', 'as', 'in', 'not', 'and', 'or', 'True', 'False', 'None', 'true', 'false',
  'null', 'nil', 'undefined', 'public', 'private', 'protected', 'val', 'fun', 'object', 'override',
  'SELECT', 'FROM', 'WHERE', 'INSERT', 'UPDATE', 'DELETE', 'JOIN', 'LIMIT', 'ORDER', 'BY'
]);

function highlightCode(rawCode, lang) {
  const lowLang = String(lang || '').toLowerCase();
  if (!rawCode) return '';
  if (rawCode.length > 24000) return escapeHtml(rawCode);
  const hashComment = /^(py|python|sh|bash|zsh|yaml|yml|toml|ps1|powershell|dockerfile|makefile)$/i.test(lowLang);
  const tokenRe = hashComment
    ? /(#[^\n]*|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`|\b\d+(?:\.\d+)?\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g
    : /(\/\/[^\n]*|\/\*[\s\S]*?\*\/|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`|\b\d+(?:\.\d+)?\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g;

  let out = '';
  let last = 0;
  let m;
  while ((m = tokenRe.exec(rawCode)) !== null) {
    if (m.index > last) {
      out += escapeHtml(rawCode.slice(last, m.index));
    }
    const tok = m[0];
    const esc = escapeHtml(tok);
    if (tok.startsWith('//') || tok.startsWith('/*') || (hashComment && tok.startsWith('#'))) {
      out += '<span class="hl-cmt">' + esc + '</span>';
    } else if (tok.startsWith('"') || tok.startsWith("'") || tok.startsWith('`')) {
      out += '<span class="hl-str">' + esc + '</span>';
    } else if (/^\d/.test(tok)) {
      out += '<span class="hl-num">' + esc + '</span>';
    } else if (KW_SET.has(tok)) {
      out += '<span class="hl-kw">' + esc + '</span>';
    } else {
      out += esc;
    }
    last = m.index + tok.length;
  }
  if (last < rawCode.length) {
    out += escapeHtml(rawCode.slice(last));
  }
  return out;
}

function makeInlineSentinel(text) {
  let open = '\uE000';
  let close = '\uE001';
  let pad = 'S';
  while (text.includes(open) || text.includes(close)) {
    pad += pad;
    open = '\uE000' + pad;
    close = pad + '\uE001';
  }
  return { open, close };
}

function formatInlineEmphasis(escaped) {
  let s = escaped;
  s = s.replace(/\*\*([^*\n]+?)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/~~([^~\n]+?)~~/g, '<del>$1</del>');
  s = s.replace(/(^|[^*])\*([^*\n]+?)\*(?!\*)/g, '$1<em>$2</em>');
  return s;
}

// Linear-time O(N) matcher for Markdown links [label](url) or [label](url "title"),
// avoiding quadratic regex backtracking on unclosed `[a](b` repetitions.
function replaceMarkdownLinksLinear(text, onMatch) {
  if (!text.includes('](') || !text.includes(')')) return text;
  let out = '';
  let emitPos = 0;
  let scanPos = 0;
  while (scanPos < text.length) {
    const mid = text.indexOf('](', scanPos);
    if (mid < 0) break;
    const openBr = text.lastIndexOf('[', mid - 1);
    if (openBr < emitPos || openBr + 1 >= mid) {
      scanPos = mid + 2;
      continue;
    }
    const label = text.slice(openBr + 1, mid);
    if (label.includes(']') || label.includes('\n')) {
      scanPos = mid + 2;
      continue;
    }
    const closePar = text.indexOf(')', mid + 2);
    if (closePar < 0) break;
    const urlPart = text.slice(mid + 2, closePar);
    if (!urlPart || urlPart.includes('\n') || !/^[^\s)]+(?:\s+"[^"\n]*")?$/.test(urlPart)) {
      scanPos = mid + 2;
      continue;
    }
    const full = text.slice(openBr, closePar + 1);
    const replacement = onMatch(full, label, urlPart);
    if (replacement === null) {
      scanPos = mid + 2;
      continue;
    }
    if (openBr > emitPos) out += text.slice(emitPos, openBr);
    out += replacement;
    emitPos = closePar + 1;
    scanPos = emitPos;
  }
  if (emitPos === 0) return text;
  if (emitPos < text.length) out += text.slice(emitPos);
  return out;
}

// Highlight @alias mentions in already-escaped text while excluding emails, paths, and HTML tags.
const ALIAS_MENTION_RE = /(^|[\s>(（\[【「『《"'：:，,。；;！!？?、])(@[\p{L}\p{N}_-]{1,16})(?=$|[\s<)）\]】」』》"'，,。；;！!？?、：:·]|&(?:quot|#39|lt|gt|amp);)/gu;

export function highlightAliasMentionsHtml(escapedText) {
  return String(escapedText || '').replace(
    ALIAS_MENTION_RE,
    '$1<span class="alias-mention">$2</span>'
  );
}

export function renderInline(raw) {
  const s = String(raw || '');
  if (!s) return '';
  const { open, close } = makeInlineSentinel(s);
  const escRe = str => str.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const codeTokens = [];
  const linkTokens = [];
  const stashCode = html => {
    const id = codeTokens.length;
    codeTokens.push(html);
    return open + 'C' + id + close;
  };
  const stashLink = html => {
    const id = linkTokens.length;
    linkTokens.push(html);
    return open + 'L' + id + close;
  };
  const codeTokRe = new RegExp(escRe(open) + 'C(\\d+)' + escRe(close), 'g');
  const restoreCodeOnly = str => {
    if (codeTokens.length === 0 || !str.includes(open)) return str;
    return str.replace(codeTokRe, (_m, idxStr) => {
      const idx = Number(idxStr);
      return idx >= 0 && idx < codeTokens.length ? codeTokens[idx] : '';
    });
  };

  // 1. Stash inline code spans first (double backticks may wrap single backticks, without letting an
  //    unclosed `` steal a later single `) so code stays literal while outer emphasis can wrap across `code`.
  let work = s.replace(/(?<!`)``((?:[^`\n]|(?<!`)`(?!`))+)``(?!`)|(?<!`)`([^`\n]+)`(?!`)/g, (_m, dbl, sgl) => {
    const inner = dbl !== undefined ? dbl.trim() : sgl;
    return stashCode('<code class="inline-code">' + escapeHtml(inner) + '</code>');
  });

  // 2. Stash Markdown links [label](url). Reject any URL containing a stashed token so HTML can
  //    never be expanded inside href/data-file-path; restore code tokens ONLY inside the link label.
  work = replaceMarkdownLinksLinear(work, (_full, rawLabel, rawUrlPart) => {
    if (rawUrlPart.includes(open)) return null;
    const label = restoreCodeOnly(formatInlineEmphasis(escapeHtml(rawLabel)));
    const urlPart = rawUrlPart.replace(/\s+"[^"]*"$/, '');
    const safe = sanitizeUrl(urlPart);
    if (safe && safe.kind === 'external') {
      return stashLink('<a href="' + escapeHtml(safe.href) + '" target="_blank" rel="noopener noreferrer">' + label + '</a>');
    }
    if (safe && safe.kind === 'file') {
      const fpath = normalizeFileLinkPath(safe.href);
      return stashLink('<button type="button" class="file-link" data-file-path="' + escapeHtml(fpath) + '">' + label + '</button>');
    }
    // Blocked scheme (e.g. javascript:, data:, vbscript:) -> render inert plain text
    return stashLink(label + ' (' + escapeHtml(urlPart) + ')');
  });

  // 3. Stash bare http(s) URLs BEFORE escapeHtml/emphasis. Strip trailing punctuation & closing
  //    emphasis markers (`*`, `~`) so **https://example.com** stays bold with a clean href.
  work = work.replace(/https?:\/\/[^\s<>"'`)\]}\uE000\uE001]+/g, rawUrl => {
    const clean = rawUrl.replace(/[.,;:!?'"）)】。，；！？、*~]+$/, '');
    if (!/^https?:\/\/[^/\s]+/i.test(clean)) return rawUrl;
    const trail = rawUrl.slice(clean.length);
    const escUrl = escapeHtml(clean);
    return stashLink('<a href="' + escUrl + '" target="_blank" rel="noopener noreferrer">' + escUrl + '</a>') + trail;
  });

  // 4. Escape remaining plain text, apply emphasis across the full line, and highlight @alias mentions.
  let out = highlightAliasMentionsHtml(formatInlineEmphasis(escapeHtml(work)));

  // 5. Strict SINGLE-PASS token restoration: never re-scan restored HTML, eliminating attribute
  //    escape via percent-decoded file:/// URLs and exponential expansion DoS.
  if (codeTokens.length > 0 || linkTokens.length > 0) {
    const anyTokRe = new RegExp(escRe(open) + '([CL])(\\d+)' + escRe(close), 'g');
    out = out.replace(anyTokRe, (_m, kind, idxStr) => {
      const idx = Number(idxStr);
      const list = kind === 'C' ? codeTokens : linkTokens;
      return idx >= 0 && idx < list.length ? list[idx] : '';
    });
  }
  return out;
}

function hasMatchingBackticks(str, fromIdx, runLen) {
  let i = fromIdx;
  while (i < str.length) {
    if (str[i] === '`') {
      let run = 1;
      while (i + run < str.length && str[i + run] === '`') run++;
      if (run === runLen) return true;
      i += run;
    } else {
      i++;
    }
  }
  return false;
}

// Unified GFM pipe-row parser: respects `\|` escapes and `|` inside single/multi-backtick inline code.
export function parsePipeRow(line) {
  let s = String(line == null ? '' : line).trim();
  if (!s) return [];
  if (s.startsWith('|')) s = s.slice(1);
  if (s.endsWith('|')) {
    let bs = 0;
    for (let k = s.length - 2; k >= 0 && s[k] === '\\'; k--) bs++;
    if (bs % 2 === 0) s = s.slice(0, -1);
  }
  const cells = [];
  let cur = '';
  let i = 0;
  let tickFence = 0;
  while (i < s.length) {
    const ch = s[i];
    if (ch === '\\' && tickFence === 0 && i + 1 < s.length && s[i + 1] === '|') {
      cur += '|';
      i += 2;
      continue;
    }
    if (ch === '`') {
      let run = 1;
      while (i + run < s.length && s[i + run] === '`') run++;
      if (tickFence === 0) {
        if (hasMatchingBackticks(s, i + run, run)) {
          tickFence = run;
        }
      } else if (run === tickFence) {
        tickFence = 0;
      }
      cur += s.slice(i, i + run);
      i += run;
      continue;
    }
    if (ch === '|' && tickFence === 0) {
      cells.push(cur.trim());
      cur = '';
      i++;
      continue;
    }
    cur += ch;
    i++;
  }
  cells.push(cur.trim());
  return cells;
}

export function isTableSeparatorLine(line) {
  const trimmed = String(line == null ? '' : line).trim();
  if (!trimmed.includes('|') || !trimmed.includes('-')) return false;
  const cells = parsePipeRow(trimmed);
  return cells.length > 0 && cells.every(c => /^:?-{2,}:?$/.test(c));
}

function splitTableRow(line) {
  return parsePipeRow(line);
}

function isTableSeparator(line) {
  return isTableSeparatorLine(line);
}

function renderTableCard(headerLine, sepLine, bodyLines) {
  const headers = splitTableRow(headerLine);
  const rawMd = [headerLine, sepLine, ...bodyLines].join('\n');
  const rows = bodyLines.map(splitTableRow);
  const isWideDefault = headers.length >= 4;
  const expandSvg = '<svg class="w3-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M15 3h6v6"/><path d="M9 21H3v-6"/><path d="M21 3l-7 7"/><path d="M3 21l7-7"/></svg>';
  let html = '<div class="md-table-card' + (isWideDefault ? ' is-wide-table' : '') + '" data-table-md="' + escapeHtml(rawMd) + '" data-table-cols="' + headers.length + '">';
  html += '<div class="md-table-bar"><span>表格 · ' + rows.length + ' 行 × ' + headers.length + ' 列</span><div class="md-table-actions">';
  html += '<button type="button" class="mini-btn md-table-copy-btn" data-act="copy-table">复制 Markdown</button>';
  html += '<button type="button" class="mini-btn md-table-expand-btn' + (isWideDefault ? '' : ' is-auto-hidden') + '" data-act="expand-table" title="全屏查看宽表格（吸顶表头 · 冻结首列 · 导出 CSV）">' + expandSvg + '<span>全屏</span></button>';
  html += '</div></div>';
  html += '<div class="md-table-scroll-wrap">'
    + '<div class="md-table-shadow-left" aria-hidden="true"></div>'
    + '<div class="md-table-shadow-right" aria-hidden="true"></div>'
    + '<div class="md-table-scroll"><table><thead><tr>';
  for (const h of headers) {
    html += '<th>' + renderInline(h) + '</th>';
  }
  html += '</tr></thead><tbody>';
  for (const r of rows) {
    html += '<tr>';
    for (let i = 0; i < headers.length; i++) {
      html += '<td>' + renderInline(r[i] || '') + '</td>';
    }
    html += '</tr>';
  }
  html += '</tbody></table></div></div></div>';
  return html;
}

function renderCodeCard(lang, code) {
  const rawLang = String(lang || '').trim();
  const label = escapeHtml(rawLang || 'CODE');
  return '<div class="md-code-card" data-code-lang="' + escapeHtml(rawLang) + '">'
    + '<div class="md-code-header"><span class="md-code-lang">' + label + '</span>'
    + '<button type="button" class="mini-btn" data-act="copy-code">复制代码</button></div>'
    + '<pre><code>' + highlightCode(code, lang) + '</code></pre>'
    + '</div>';
}

const HR_LINE_RE = /^\s*(?:[-*_]\s*){3,}$/;
const FENCE_OPEN_RE = /^\s*(```+|~~~+)\s*([^\s`~]*)(?:\s.*)?$/;
const LIST_MAX_DEPTH = 12;

function measureLineIndent(line) {
  let cols = 0;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (ch === ' ') cols++;
    else if (ch === '\t') cols += 4 - (cols % 4);
    else break;
  }
  return cols;
}

function parseListMarker(line) {
  if (!line || HR_LINE_RE.test(line)) return null;
  let m = /^([ \t]*)([-*+])\s+(.*)$/.exec(line);
  if (m) {
    return { indent: measureLineIndent(m[1]), type: 'ul', start: 1, text: m[3] };
  }
  m = /^([ \t]*)(\d{1,9})\.\s+(.*)$/.exec(line);
  if (m) {
    return { indent: measureLineIndent(m[1]), type: 'ol', start: parseInt(m[2], 10), text: m[3] };
  }
  return null;
}

function formatListItemInline(text, type) {
  let itemText = text;
  if (type === 'ul') {
    if (/^\[x\]\s+/i.test(itemText)) {
      itemText = '☑ ' + itemText.replace(/^\[x\]\s+/i, '');
    } else if (/^\[\s\]\s+/.test(itemText)) {
      itemText = '☐ ' + itemText.replace(/^\[\s\]\s+/, '');
    }
  }
  return renderInline(itemText);
}

function parseListBlock(lines, startIdx) {
  const first = parseListMarker(lines[startIdx]);
  const stack = [{
    type: first.type,
    indent: first.indent,
    start: first.start,
    items: [formatListItemInline(first.text, first.type)]
  }];

  const closeTop = () => {
    const top = stack.pop();
    const openTag = (top.type === 'ol' && top.start !== 1)
      ? ('<ol start="' + top.start + '">')
      : ('<' + top.type + '>');
    const html = openTag + top.items.map(it => '<li>' + it + '</li>').join('') + '</' + top.type + '>';
    if (stack.length > 0) {
      const parent = stack[stack.length - 1];
      if (parent.items.length > 0) {
        parent.items[parent.items.length - 1] += html;
      } else {
        parent.items.push(html);
      }
      return '';
    }
    return html;
  };

  let i = startIdx + 1;
  while (i < lines.length) {
    const line = lines[i];

    // Allow blank lines inside loose lists when followed by a nested sub-item or same-type root sibling.
    if (/^\s*$/.test(line)) {
      let j = i + 1;
      while (j < lines.length && /^\s*$/.test(lines[j])) j++;
      if (j >= lines.length) break;
      const next = parseListMarker(lines[j]);
      if (!next) break;
      const root = stack[0];
      if (next.indent > root.indent || (next.indent === root.indent && next.type === root.type)) {
        i = j;
        continue;
      }
      break;
    }

    if (HR_LINE_RE.test(line)) break;

    const m = parseListMarker(line);
    if (m) {
      while (stack.length > 1 && m.indent < stack[stack.length - 1].indent) {
        closeTop();
      }
      const top = stack[stack.length - 1];
      if (m.indent < top.indent) break;
      if (m.indent > top.indent && stack.length < LIST_MAX_DEPTH) {
        stack.push({
          type: m.type,
          indent: m.indent,
          start: m.start,
          items: [formatListItemInline(m.text, m.type)]
        });
      } else if (m.type === top.type) {
        top.items.push(formatListItemInline(m.text, m.type));
      } else if (stack.length === 1) {
        break;
      } else {
        closeTop();
        stack.push({
          type: m.type,
          indent: m.indent,
          start: m.start,
          items: [formatListItemInline(m.text, m.type)]
        });
      }
      i++;
      continue;
    }

    // Indented soft-wrapped continuation line belonging to the current list item.
    const top = stack[stack.length - 1];
    if (
      measureLineIndent(line) > top.indent &&
      !FENCE_OPEN_RE.test(line) &&
      !/^\s*#{1,6}\s+/.test(line) &&
      !/^\s*>\s?/.test(line) &&
      !(line.includes('|') && i + 1 < lines.length && isTableSeparator(lines[i + 1]))
    ) {
      top.items[top.items.length - 1] += '<br>' + renderInline(line.trim());
      i++;
      continue;
    }
    break;
  }

  while (stack.length > 1) {
    closeTop();
  }
  return { html: closeTop(), nextIdx: i };
}

const MARKDOWN_CACHE_LIMIT = 300;
const MARKDOWN_CACHE_MAX_LEN = 65536;
const markdownCache = new Map();

function isCurrentDocDark() {
  return typeof document !== 'undefined'
    && document.documentElement
    && document.documentElement.getAttribute('data-theme') === 'dark';
}

export function renderMarkdown(raw, options = {}) {
  const src = String(raw || '').replace(/\r\n/g, '\n');
  if (!src.trim()) return '';
  const isDark = options && options.isDark !== undefined ? Boolean(options.isDark) : isCurrentDocDark();
  const cacheKey = (isDark ? 'D:' : 'L:') + src;
  const cacheable = src.length <= MARKDOWN_CACHE_MAX_LEN;
  if (cacheable && markdownCache.has(cacheKey)) {
    const cached = markdownCache.get(cacheKey);
    // Refresh LRU order
    markdownCache.delete(cacheKey);
    markdownCache.set(cacheKey, cached);
    return cached;
  }
  const lines = src.split('\n');
  const out = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];

    // 1. Fenced code block (``` or ~~~), tolerating optional metadata after language token
    const fenceMatch = FENCE_OPEN_RE.exec(line);
    if (fenceMatch) {
      const fenceChar = fenceMatch[1][0];
      const fenceLen = fenceMatch[1].length;
      const lang = fenceMatch[2] || '';
      const codeLines = [];
      let closed = false;
      i++;
      while (i < lines.length) {
        const closeMatch = new RegExp('^\\s*' + fenceChar + '{' + fenceLen + ',}\\s*$');
        if (closeMatch.test(lines[i])) {
          closed = true;
          i++;
          break;
        }
        codeLines.push(lines[i]);
        i++;
      }
      const codeText = codeLines.join('\n');
      if (isSequenceDiagramBlock(lang, codeText)) {
        out.push(renderSequenceCardHtml(codeText, { closed, isDark }));
      } else {
        out.push(renderCodeCard(lang, codeText));
      }
      continue;
    }

    // 2. Blank line
    if (/^\s*$/.test(line)) {
      i++;
      continue;
    }

    // 3. Heading
    const hMatch = /^\s*(#{1,6})\s+(.+?)\s*#*\s*$/.exec(line);
    if (hMatch) {
      const lvl = hMatch[1].length;
      out.push('<h' + lvl + '>' + renderInline(hMatch[2]) + '</h' + lvl + '>');
      i++;
      continue;
    }

    // 4. Horizontal rule
    if (HR_LINE_RE.test(line)) {
      out.push('<hr>');
      i++;
      continue;
    }

    // 5. GFM Table
    if (line.includes('|') && i + 1 < lines.length && isTableSeparator(lines[i + 1])) {
      const headerLine = line;
      const sepLine = lines[i + 1];
      const bodyLines = [];
      i += 2;
      while (i < lines.length && lines[i].trim() !== '' && lines[i].includes('|')) {
        bodyLines.push(lines[i]);
        i++;
      }
      out.push(renderTableCard(headerLine, sepLine, bodyLines));
      continue;
    }

    // 6. Blockquote
    if (/^\s*>\s?/.test(line)) {
      const qLines = [];
      while (i < lines.length && /^\s*>\s?/.test(lines[i])) {
        qLines.push(lines[i].replace(/^\s*>\s?/, ''));
        i++;
      }
      out.push('<blockquote>' + qLines.map(l => renderInline(l)).join('<br>') + '</blockquote>');
      continue;
    }

    // 7. Ordered / Unordered list (supports indentation nesting, loose lists & <ol start="N">)
    if (parseListMarker(line)) {
      const parsed = parseListBlock(lines, i);
      out.push(parsed.html);
      i = parsed.nextIdx;
      continue;
    }

    // 8. Paragraph
    const pLines = [];
    while (
      i < lines.length &&
      !/^\s*$/.test(lines[i]) &&
      !FENCE_OPEN_RE.test(lines[i]) &&
      !/^\s*#{1,6}\s+/.test(lines[i]) &&
      !HR_LINE_RE.test(lines[i]) &&
      !/^\s*>\s?/.test(lines[i]) &&
      !parseListMarker(lines[i]) &&
      !(lines[i].includes('|') && i + 1 < lines.length && isTableSeparator(lines[i + 1]))
    ) {
      pLines.push(renderInline(lines[i]));
      i++;
    }
    if (pLines.length > 0) {
      out.push('<p>' + pLines.join('<br>') + '</p>');
    } else {
      // Defensive forward-progress guarantee so malformed block starters (e.g. `# `) can never loop forever.
      out.push('<p>' + renderInline(lines[i]) + '</p>');
      i++;
    }
  }
  const html = out.join('\n');
  if (cacheable) {
    if (markdownCache.size >= MARKDOWN_CACHE_LIMIT) {
      const oldestKey = markdownCache.keys().next().value;
      if (oldestKey !== undefined) markdownCache.delete(oldestKey);
    }
    markdownCache.set(cacheKey, html);
  }
  return html;
}

export function highlightSearchHtml(rawText, query) {
  const text = String(rawText || '');
  const q = String(query || '').trim();
  if (!q) return escapeHtml(text);
  const lowText = text.toLowerCase();
  const lowQ = q.toLowerCase();
  let out = '';
  let pos = 0;
  while (pos < text.length) {
    const idx = lowText.indexOf(lowQ, pos);
    if (idx < 0) {
      out += escapeHtml(text.slice(pos));
      break;
    }
    if (idx > pos) out += escapeHtml(text.slice(pos, idx));
    out += '<mark class="search-mark">' + escapeHtml(text.slice(idx, idx + q.length)) + '</mark>';
    pos = idx + q.length;
  }
  return out;
}

// Complete UI chrome / noise selector stripped before serializing a DOM selection into Markdown.
export const SELECTION_NOISE_SELECTOR = [
  '.md-code-header',
  '.md-seq-header',
  '.md-seq-expand-bar',
  '.md-seq-fade-mask',
  '.md-seq-shadow-left',
  '.md-seq-shadow-right',
  '.peer-proto-header',
  '.peer-proto-footer',
  '.peer-proto-footnotes summary',
  '.md-table-bar',
  '.md-table-shadow-left',
  '.md-table-shadow-right',
  '.msg-footer-bar',
  '.msg-time',
  '.msg-actions',
  '.thinking-peek',
  '.thinking-actions',
  '.assistant-img-grid',
  '.file-attach-list',
  '.file-pill-row',
  '.user-quote-block',
  '.msg-voice-tag',
  '.user-local-paths',
  'button:not(.file-link):not(.peer-proto-path-pill)'
].join(', ');

function wrapFencedCode(code, lang) {
  const cleanCode = String(code == null ? '' : code).replace(/\r\n/g, '\n').replace(/\r/g, '\n').replace(/\n$/, '');
  let maxTicks = 0;
  const re = /`+/g;
  let m;
  while ((m = re.exec(cleanCode)) !== null) {
    if (m[0].length > maxTicks) maxTicks = m[0].length;
  }
  const fence = '`'.repeat(Math.max(3, maxTicks + 1));
  const cleanLang = String(lang || '').trim();
  return fence + cleanLang + '\n' + cleanCode + '\n' + fence;
}

function wrapInlineCode(text) {
  const raw = String(text == null ? '' : text);
  if (!raw) return '';
  const used = new Set();
  const re = /`+/g;
  let m;
  while ((m = re.exec(raw)) !== null) {
    used.add(m[0].length);
  }
  let n = 1;
  while (used.has(n)) n++;
  const ticks = '`'.repeat(n);
  const needSpace = raw.startsWith('`') || raw.endsWith('`') || (n > 1 && (/^\s/.test(raw) || /\s$/.test(raw)));
  return needSpace ? (ticks + ' ' + raw + ' ' + ticks) : (ticks + raw + ticks);
}

function escapePipesOutsideBackticks(str) {
  const s = String(str == null ? '' : str);
  let out = '';
  let i = 0;
  let tickFence = 0;
  while (i < s.length) {
    const ch = s[i];
    if (ch === '`') {
      let run = 1;
      while (i + run < s.length && s[i + run] === '`') run++;
      if (tickFence === 0) {
        if (hasMatchingBackticks(s, i + run, run)) tickFence = run;
      } else if (run === tickFence) {
        tickFence = 0;
      }
      out += s.slice(i, i + run);
      i += run;
      continue;
    }
    if (ch === '|' && tickFence === 0) {
      out += '\\|';
      i++;
      continue;
    }
    out += ch;
    i++;
  }
  return out;
}

function asElement(node) {
  if (!node) return null;
  if (node.nodeType === 1) return node;
  return node.parentElement || (node.parentNode && node.parentNode.nodeType === 1 ? node.parentNode : null);
}

function closestEl(node, selector, boundary) {
  const el = asElement(node);
  if (!el || typeof el.closest !== 'function') return null;
  const hit = el.closest(selector);
  if (!hit) return null;
  if (boundary && boundary.nodeType === 1 && hit !== boundary && typeof boundary.contains === 'function' && !boundary.contains(hit)) {
    return null;
  }
  return hit;
}

function readCodeCardLang(cardEl) {
  if (!cardEl || cardEl.nodeType !== 1) return '';
  if (typeof cardEl.hasAttribute === 'function' && cardEl.hasAttribute('data-code-lang')) {
    const v = String(cardEl.getAttribute('data-code-lang') || '').trim();
    return v.toUpperCase() === 'CODE' ? '' : v;
  }
  const langEl = typeof cardEl.querySelector === 'function' ? cardEl.querySelector('.md-code-lang') : null;
  const txt = langEl ? String(langEl.textContent || '').trim() : '';
  return txt.toUpperCase() === 'CODE' ? '' : txt;
}

function rangeIntersectsNode(range, node) {
  if (!range || !node) return false;
  if (typeof range.intersectsNode === 'function') {
    try {
      return !!range.intersectsNode(node);
    } catch {}
  }
  const doc = node.ownerDocument || (range.commonAncestorContainer && range.commonAncestorContainer.ownerDocument);
  if (!doc || typeof doc.createRange !== 'function' || typeof range.compareBoundaryPoints !== 'function') {
    return false;
  }
  try {
    const nr = doc.createRange();
    nr.selectNode(node);
    // START_TO_END = 1, END_TO_START = 3
    return range.compareBoundaryPoints(1, nr) > 0 && range.compareBoundaryPoints(3, nr) < 0;
  } catch {
    return false;
  }
}

function stripSelectionNoise(container) {
  if (!container || typeof container.querySelectorAll !== 'function') return 0;
  // Preserve code language onto `.md-code-card[data-code-lang]` BEFORE removing `.md-code-header`.
  const cards = container.querySelectorAll('.md-code-card');
  for (const card of cards) {
    if (typeof card.hasAttribute === 'function' && !card.hasAttribute('data-code-lang')) {
      const lang = readCodeCardLang(card);
      if (typeof card.setAttribute === 'function') {
        card.setAttribute('data-code-lang', lang);
      }
    }
  }
  const noiseNodes = container.querySelectorAll(SELECTION_NOISE_SELECTOR);
  let removedCount = 0;
  for (const n of noiseNodes) {
    if (typeof n.remove === 'function') {
      n.remove();
      removedCount++;
    } else if (n.parentNode) {
      n.parentNode.removeChild(n);
      removedCount++;
    }
  }
  return removedCount;
}

function hasClass(el, cls) {
  if (!el || el.nodeType !== 1) return false;
  if (el.classList && typeof el.classList.contains === 'function') {
    return el.classList.contains(cls);
  }
  const attr = typeof el.getAttribute === 'function' ? (el.getAttribute('class') || '') : '';
  return (' ' + attr + ' ').includes(' ' + cls + ' ');
}

function serializeInlineNodes(parentNode, opts) {
  const preserveNewlines = !!(opts && opts.preserveNewlines);
  const inTableCell = !!(opts && opts.inTableCell);
  let out = '';
  const children = parentNode && parentNode.childNodes ? Array.from(parentNode.childNodes) : [];
  for (const child of children) {
    if (child.nodeType === 3) {
      let txt = String(child.nodeValue || '').replace(/\r\n/g, '\n').replace(/\r/g, '\n');
      if (!preserveNewlines) {
        txt = txt.replace(/\n+/g, ' ');
      }
      out += txt;
      continue;
    }
    if (child.nodeType !== 1) continue;
    const tag = String(child.tagName || '').toUpperCase();
    if (tag === 'BR') {
      out += inTableCell ? '<br>' : '\n';
      continue;
    }
    if (tag === 'STRONG' || tag === 'B') {
      const inner = serializeInlineNodes(child, opts);
      if (inner.trim()) {
        const lead = inner.match(/^\s*/)[0];
        const trail = inner.match(/\s*$/)[0];
        out += lead + '**' + inner.trim() + '**' + trail;
      } else {
        out += inner;
      }
      continue;
    }
    if (tag === 'EM' || tag === 'I') {
      const inner = serializeInlineNodes(child, opts);
      if (inner.trim()) {
        const lead = inner.match(/^\s*/)[0];
        const trail = inner.match(/\s*$/)[0];
        out += lead + '*' + inner.trim() + '*' + trail;
      } else {
        out += inner;
      }
      continue;
    }
    if (tag === 'DEL' || tag === 'S') {
      const inner = serializeInlineNodes(child, opts);
      if (inner.trim()) {
        const lead = inner.match(/^\s*/)[0];
        const trail = inner.match(/\s*$/)[0];
        out += lead + '~~' + inner.trim() + '~~' + trail;
      } else {
        out += inner;
      }
      continue;
    }
    if (tag === 'CODE') {
      const codeTxt = String(child.textContent || '');
      out += codeTxt ? wrapInlineCode(codeTxt) : '';
      continue;
    }
    if (tag === 'BUTTON' && hasClass(child, 'file-link')) {
      const label = String(child.textContent || '').trim();
      if (label) out += wrapInlineCode(label);
      continue;
    }
    if (tag === 'BUTTON' && hasClass(child, 'peer-proto-path-pill')) {
      const copyPath = typeof child.getAttribute === 'function'
        ? String(child.getAttribute('data-copy-path') || '').trim()
        : '';
      const label = copyPath || String(child.textContent || '').trim();
      if (label) out += wrapInlineCode(label);
      continue;
    }
    if (tag === 'A') {
      const label = serializeInlineNodes(child, opts).trim();
      const rawHref = typeof child.getAttribute === 'function' ? (child.getAttribute('href') || '') : '';
      const safe = sanitizeUrl(rawHref);
      if (!safe) {
        out += label;
      } else if (safe.kind === 'file') {
        const fallbackName = normalizeFileLinkPath(safe.href).replace(/^.*[/\\]/, '');
        out += wrapInlineCode(label || fallbackName);
      } else {
        if (!label || label === safe.href) {
          out += safe.href;
        } else {
          out += '[' + label + '](' + safe.href + ')';
        }
      }
      continue;
    }
    // Transparent inline wrappers (span.alias-mention, mark.search-mark, etc.)
    out += serializeInlineNodes(child, {
      ...opts,
      preserveNewlines: preserveNewlines || hasClass(child, 'thinking-content')
    });
  }
  return out;
}

function serializeTableCell(cellNode, doc) {
  const frag = typeof cellNode.cloneNode === 'function' ? cellNode.cloneNode(true) : cellNode;
  if (frag && frag.nodeType === 1) stripSelectionNoise(frag);
  const raw = serializeInlineNodes(frag, { inTableCell: true, preserveNewlines: false });
  return escapePipesOutsideBackticks(raw.replace(/\n+/g, '<br>').replace(/\s{2,}/g, ' ').trim());
}

function serializeTableElement(tableEl, doc) {
  const theadRows = Array.from(tableEl.querySelectorAll('thead tr'));
  const tbodyRows = Array.from(tableEl.querySelectorAll('tbody tr'));
  const allRows = theadRows.length || tbodyRows.length
    ? null
    : Array.from(tableEl.querySelectorAll('tr'));

  const readRowCells = tr => Array.from(tr.children || []).filter(c => {
    const t = String(c.tagName || '').toUpperCase();
    return t === 'TH' || t === 'TD';
  }).map(c => serializeTableCell(c, doc));

  let headers = [];
  let bodyRows = [];
  if (theadRows.length) {
    headers = readRowCells(theadRows[0]);
    bodyRows = tbodyRows.map(readRowCells);
  } else if (allRows && allRows.length) {
    headers = readRowCells(allRows[0]);
    bodyRows = allRows.slice(1).map(readRowCells);
  } else if (tbodyRows.length) {
    bodyRows = tbodyRows.map(readRowCells);
    if (bodyRows.length === 1 && bodyRows[0].length === 1) {
      return bodyRows[0][0].replace(/\\\|/g, '|');
    }
    headers = bodyRows.shift() || [];
  }

  const colCount = Math.max(headers.length, ...bodyRows.map(r => r.length), 0);
  if (colCount === 0) return '';
  if (colCount === 1 && bodyRows.length === 0 && !theadRows.length) {
    return (headers[0] || '').replace(/\\\|/g, '|');
  }
  const padRow = r => {
    const out = r.slice(0, colCount);
    while (out.length < colCount) out.push('');
    return '| ' + out.join(' | ') + ' |';
  };
  const sep = '| ' + new Array(colCount).fill('---').join(' | ') + ' |';
  const lines = [padRow(headers), sep, ...bodyRows.map(padRow)];
  return lines.join('\n');
}

function serializeListElement(listEl, depth, opts) {
  const tag = String(listEl.tagName || '').toUpperCase();
  const isOrdered = tag === 'OL';
  const startAttr = isOrdered && typeof listEl.getAttribute === 'function'
    ? parseInt(listEl.getAttribute('start') || '1', 10)
    : 1;
  let num = Number.isFinite(startAttr) ? startAttr : 1;
  const indent = '  '.repeat(depth);
  const lines = [];

  const children = Array.from(listEl.children || []);
  for (const child of children) {
    if (String(child.tagName || '').toUpperCase() !== 'LI') continue;
    const inlineParts = [];
    const nestedLists = [];
    for (const sub of Array.from(child.childNodes || [])) {
      if (sub.nodeType === 1) {
        const subTag = String(sub.tagName || '').toUpperCase();
        if (subTag === 'UL' || subTag === 'OL') {
          nestedLists.push(sub);
          continue;
        }
        if (subTag === 'P') {
          const pTxt = serializeInlineNodes(sub, opts).trim();
          if (pTxt) inlineParts.push(pTxt);
          continue;
        }
      }
      const wrapper = { childNodes: [sub] };
      inlineParts.push(serializeInlineNodes(wrapper, opts));
    }
    let itemText = inlineParts.join('').replace(/[ \t]+\n/g, '\n').trim();
    let prefix = isOrdered ? (num + '. ') : '- ';
    if (!isOrdered) {
      if (/^☑(?:\s+|$)/.test(itemText)) {
        prefix = '- [x] ';
        itemText = itemText.replace(/^☑\s*/, '');
      } else if (/^☐(?:\s+|$)/.test(itemText)) {
        prefix = '- [ ] ';
        itemText = itemText.replace(/^☐\s*/, '');
      }
    }
    if (isOrdered) num++;
    const itemLines = itemText.split('\n');
    const contIndent = indent + ' '.repeat(prefix.length);
    const formattedItem = itemLines.map((ln, idx) => (idx === 0 ? (indent + prefix + ln) : (contIndent + ln))).join('\n');
    lines.push(formattedItem);
    for (const nl of nestedLists) {
      const subMd = serializeListElement(nl, depth + 1, opts);
      if (subMd) lines.push(subMd);
    }
  }
  return lines.join('\n');
}

function serializeBlockNodes(container, opts) {
  const preserveNewlines = !!(opts && opts.preserveNewlines);
  const doc = opts && opts.doc;
  const bareListContext = opts && opts.bareListContext;
  const fallbackCodeLang = (opts && opts.fallbackCodeLang) || '';
  const blocks = [];
  let inlineBuf = [];
  let bareLiBuf = [];

  const flushInline = () => {
    if (!inlineBuf.length) return;
    const raw = serializeInlineNodes({ childNodes: inlineBuf }, { preserveNewlines, inTableCell: false });
    inlineBuf = [];
    const cleaned = preserveNewlines
      ? raw.replace(/^\n+|\n+$/g, '')
      : raw.replace(/[ \t]+\n/g, '\n').trim();
    if (cleaned) blocks.push(cleaned);
  };

  const flushBareLis = () => {
    if (!bareLiBuf.length) return;
    const tag = (bareListContext && bareListContext.tagName === 'OL') ? 'OL' : 'UL';
    const startVal = (bareListContext && Number.isFinite(bareListContext.start)) ? String(bareListContext.start) : '1';
    const fakeList = {
      tagName: tag,
      children: bareLiBuf,
      getAttribute: attr => (tag === 'OL' && String(attr).toLowerCase() === 'start' ? startVal : null)
    };
    bareLiBuf = [];
    const listMd = serializeListElement(fakeList, 0, opts);
    if (listMd) blocks.push(listMd);
  };

  const children = Array.from(container.childNodes || []);
  for (const node of children) {
    if (node.nodeType === 3) {
      if (bareLiBuf.length > 0 && !String(node.nodeValue || '').trim()) {
        continue;
      }
      if (bareLiBuf.length > 0) flushBareLis();
      if (node.nodeValue) inlineBuf.push(node);
      continue;
    }
    if (node.nodeType !== 1) continue;
    const tag = String(node.tagName || '').toUpperCase();

    if (tag === 'LI') {
      flushInline();
      bareLiBuf.push(node);
      continue;
    }
    flushBareLis();

    if (hasClass(node, 'md-seq-card')) {
      flushInline();
      const rawSrc = (typeof node.getAttribute === 'function' ? node.getAttribute('data-mermaid-src') : '') || '';
      const codeEl = typeof node.querySelector === 'function' ? node.querySelector('.md-seq-source-wrap code, pre code') : null;
      const codeTxt = rawSrc || (codeEl ? String(codeEl.textContent || '') : '');
      if (codeTxt.trim().length > 0) blocks.push(wrapFencedCode(codeTxt, 'mermaid'));
      continue;
    }
    if (hasClass(node, 'md-code-card')) {
      flushInline();
      const lang = readCodeCardLang(node) || fallbackCodeLang;
      const codeEl = typeof node.querySelector === 'function' ? (node.querySelector('pre code') || node.querySelector('pre')) : null;
      const codeTxt = codeEl ? String(codeEl.textContent || '') : '';
      if (codeTxt.length > 0) blocks.push(wrapFencedCode(codeTxt, lang));
      continue;
    }
    if (tag === 'PRE') {
      flushInline();
      const codeEl = typeof node.querySelector === 'function' ? node.querySelector('code') : null;
      const codeTxt = String((codeEl || node).textContent || '');
      const card = closestEl(node, '.md-code-card');
      const lang = (card ? readCodeCardLang(card) : '') || fallbackCodeLang;
      if (codeTxt.length > 0) blocks.push(wrapFencedCode(codeTxt, lang));
      continue;
    }
    if (hasClass(node, 'md-table-card')) {
      flushInline();
      const tbl = typeof node.querySelector === 'function' ? node.querySelector('table') : null;
      if (tbl) {
        const md = serializeTableElement(tbl, doc);
        if (md) blocks.push(md);
      }
      continue;
    }
    if (tag === 'TABLE') {
      flushInline();
      const md = serializeTableElement(node, doc);
      if (md) blocks.push(md);
      continue;
    }
    if (/^H[1-6]$/.test(tag)) {
      flushInline();
      const lvl = parseInt(tag[1], 10);
      const txt = serializeInlineNodes(node, { preserveNewlines: false, inTableCell: false }).trim();
      if (txt) blocks.push('#'.repeat(lvl) + ' ' + txt);
      continue;
    }
    if (tag === 'P') {
      flushInline();
      const txt = serializeInlineNodes(node, { preserveNewlines, inTableCell: false })
        .replace(/[ \t]+\n/g, '\n')
        .trim();
      if (txt) blocks.push(txt);
      continue;
    }
    if (tag === 'HR') {
      flushInline();
      blocks.push('---');
      continue;
    }
    if (tag === 'BLOCKQUOTE') {
      flushInline();
      const inner = serializeBlockNodes(node, opts);
      if (inner) {
        blocks.push(inner.split('\n').map(l => (l ? ('> ' + l) : '>')).join('\n'));
      }
      continue;
    }
    if (tag === 'UL' || tag === 'OL') {
      flushInline();
      const listMd = serializeListElement(node, 0, opts);
      if (listMd) blocks.push(listMd);
      continue;
    }
    if (hasClass(node, 'thinking-content')) {
      flushInline();
      const tMd = serializeBlockNodes(node, { ...opts, preserveNewlines: true });
      if (tMd) blocks.push(tMd);
      continue;
    }
    // Generic block container (DIV, SECTION, ARTICLE, DETAILS, etc.)
    if (
      tag === 'DIV' || tag === 'SECTION' || tag === 'ARTICLE' ||
      tag === 'DETAILS' || tag === 'SUMMARY' || tag === 'MAIN'
    ) {
      flushInline();
      const subMd = serializeBlockNodes(node, opts);
      if (subMd) blocks.push(subMd);
      continue;
    }

    // Inline element
    inlineBuf.push(node);
  }
  flushBareLis();
  flushInline();
  return blocks.join('\n\n');
}

function extractTableRangeMarkdown(range, tableEl, doc) {
  const theadRow = typeof tableEl.querySelector === 'function' ? tableEl.querySelector('thead tr') : null;
  const tbodyRows = typeof tableEl.querySelectorAll === 'function'
    ? Array.from(tableEl.querySelectorAll('tbody tr'))
    : [];
  const fallbackRows = (!theadRow && !tbodyRows.length && typeof tableEl.querySelectorAll === 'function')
    ? Array.from(tableEl.querySelectorAll('tr'))
    : [];

  const getRowCells = tr => tr ? Array.from(tr.children || []).filter(c => {
    const t = String(c.tagName || '').toUpperCase();
    return t === 'TH' || t === 'TD';
  }) : [];

  const extractCellSlice = cell => {
    if (doc && typeof doc.createRange === 'function' && typeof range.compareBoundaryPoints === 'function') {
      try {
        const cr = doc.createRange();
        cr.selectNodeContents(cell);
        // START_TO_START = 0, END_TO_END = 2
        if (range.compareBoundaryPoints(0, cr) > 0) {
          cr.setStart(range.startContainer, range.startOffset);
        }
        if (range.compareBoundaryPoints(2, cr) < 0) {
          cr.setEnd(range.endContainer, range.endOffset);
        }
        const wrap = doc.createElement('div');
        wrap.appendChild(cr.cloneContents());
        stripSelectionNoise(wrap);
        const md = serializeInlineNodes(wrap, { inTableCell: true, preserveNewlines: false });
        return escapePipesOutsideBackticks(md.replace(/\n+/g, '<br>').replace(/\s{2,}/g, ' ').trim());
      } catch {}
    }
    return serializeTableCell(cell, doc);
  };

  const colSet = new Set();
  const pickedBody = [];
  const headCells = getRowCells(theadRow);
  const dataRows = tbodyRows.length ? tbodyRows : fallbackRows.slice(theadRow ? 0 : 1);
  const effectiveHeadCells = headCells.length ? headCells : (fallbackRows.length ? getRowCells(fallbackRows[0]) : []);

  for (const tr of dataRows) {
    if (!rangeIntersectsNode(range, tr)) continue;
    const cells = getRowCells(tr);
    const rowMap = new Map();
    for (let ci = 0; ci < cells.length; ci++) {
      if (!rangeIntersectsNode(range, cells[ci])) continue;
      const val = extractCellSlice(cells[ci]);
      rowMap.set(ci, val);
      colSet.add(ci);
    }
    if (rowMap.size > 0) pickedBody.push(rowMap);
  }

  let pickedHeadMap = null;
  if (theadRow && rangeIntersectsNode(range, theadRow)) {
    pickedHeadMap = new Map();
    for (let ci = 0; ci < headCells.length; ci++) {
      if (!rangeIntersectsNode(range, headCells[ci])) continue;
      pickedHeadMap.set(ci, extractCellSlice(headCells[ci]));
      colSet.add(ci);
    }
  }

  const colIndices = Array.from(colSet).sort((a, b) => a - b);
  if (colIndices.length === 0) return '';

  // Single cell selected (e.g. only 1 row x 1 col): degrade to inline text instead of a 1x1 table.
  if (colIndices.length === 1 && pickedBody.length <= 1 && (!pickedHeadMap || pickedBody.length === 0)) {
    const onlyVal = pickedBody.length === 1
      ? (pickedBody[0].get(colIndices[0]) || '')
      : (pickedHeadMap ? (pickedHeadMap.get(colIndices[0]) || '') : '');
    return onlyVal.replace(/\\\|/g, '|').replace(/<br>/g, '\n').trim();
  }

  const headerOut = colIndices.map(ci => {
    if (pickedHeadMap && pickedHeadMap.has(ci)) return pickedHeadMap.get(ci);
    if (effectiveHeadCells[ci]) return serializeTableCell(effectiveHeadCells[ci], doc);
    return '';
  });
  const sepOut = colIndices.map(() => '---');
  const lines = [
    '| ' + headerOut.join(' | ') + ' |',
    '| ' + sepOut.join(' | ') + ' |'
  ];
  for (const rowMap of pickedBody) {
    const rowOut = colIndices.map(ci => (rowMap.has(ci) ? rowMap.get(ci) : ''));
    lines.push('| ' + rowOut.join(' | ') + ' |');
  }
  return lines.join('\n');
}

// Zero-dependency DOM Range -> clean Markdown extractor (per final design §2.1.1).
export function extractSelectionMarkdown(range, rootEl) {
  if (!range) return '';
  const fallbackRaw = String(typeof range.toString === 'function' ? range.toString() : '').replace(/\r\n/g, '\n');
  if (!fallbackRaw.trim()) return '';

  const doc = (range.commonAncestorContainer && range.commonAncestorContainer.ownerDocument)
    || (rootEl && rootEl.ownerDocument)
    || (typeof document !== 'undefined' ? document : null);

  // 0. Guard against pure-noise selections (e.g. `.file-attach-list` / `.file-card-path`, `.user-local-paths`, `.msg-footer-bar`)
  //    so local machine absolute paths or UI chrome can NEVER leak into share cards.
  const startNoise = closestEl(range.startContainer, SELECTION_NOISE_SELECTOR, rootEl);
  const endNoise = closestEl(range.endContainer, SELECTION_NOISE_SELECTOR, rootEl);
  const ancestorNoise = closestEl(range.commonAncestorContainer, SELECTION_NOISE_SELECTOR, rootEl);
  if (ancestorNoise || (startNoise && endNoise && startNoise === endNoise)) {
    return '';
  }

  // 1. Inspect ORIGINAL DOM context BEFORE cloning contents.
  const startSeqCard = closestEl(range.startContainer, '.md-seq-card', rootEl);
  const endSeqCard = closestEl(range.endContainer, '.md-seq-card', rootEl);
  if (startSeqCard && startSeqCard === endSeqCard) {
    const startSeqCode = closestEl(range.startContainer, '.md-seq-source-wrap code', rootEl);
    const endSeqCode = closestEl(range.endContainer, '.md-seq-source-wrap code', rootEl);
    if (startSeqCode && startSeqCode === endSeqCode) {
      return wrapFencedCode(fallbackRaw, 'mermaid');
    }
    const rawSrc = (typeof startSeqCard.getAttribute === 'function' ? startSeqCard.getAttribute('data-mermaid-src') : '') || '';
    if (rawSrc.trim()) return wrapFencedCode(rawSrc, 'mermaid');
  }

  const startCodeEl = closestEl(range.startContainer, '.md-code-card pre code', rootEl);
  const endCodeEl = closestEl(range.endContainer, '.md-code-card pre code', rootEl);
  if (startCodeEl && startCodeEl === endCodeEl) {
    const card = closestEl(startCodeEl, '.md-code-card', rootEl);
    const lang = readCodeCardLang(card);
    return wrapFencedCode(fallbackRaw, lang);
  }

  const startTable = closestEl(range.startContainer, '.md-table-card table', rootEl);
  const endTable = closestEl(range.endContainer, '.md-table-card table', rootEl);
  if (startTable && startTable === endTable) {
    const startCell = closestEl(range.startContainer, 'th, td', startTable);
    const endCell = closestEl(range.endContainer, 'th, td', startTable);
    if (startCell && startCell === endCell) {
      if (doc && typeof range.cloneContents === 'function') {
        const tmp = doc.createElement('div');
        tmp.appendChild(range.cloneContents());
        const removed = stripSelectionNoise(tmp);
        const inlineMd = serializeInlineNodes(tmp, { inTableCell: false, preserveNewlines: false }).trim();
        if (inlineMd) return inlineMd;
        return removed > 0 ? '' : fallbackRaw.trim();
      }
      return fallbackRaw.trim();
    }
    const tableMd = extractTableRangeMarkdown(range, startTable, doc);
    if (tableMd) return tableMd;
  }

  const startFileBtn = closestEl(range.startContainer, 'button.file-link', rootEl);
  const endFileBtn = closestEl(range.endContainer, 'button.file-link', rootEl);
  if (startFileBtn && startFileBtn === endFileBtn) {
    return wrapInlineCode(fallbackRaw.trim());
  }

  const startProtoPathBtn = closestEl(range.startContainer, 'button.peer-proto-path-pill', rootEl);
  const endProtoPathBtn = closestEl(range.endContainer, 'button.peer-proto-path-pill', rootEl);
  if (startProtoPathBtn && startProtoPathBtn === endProtoPathBtn) {
    const copyPath = typeof startProtoPathBtn.getAttribute === 'function'
      ? String(startProtoPathBtn.getAttribute('data-copy-path') || '').trim()
      : '';
    return wrapInlineCode(copyPath || fallbackRaw.trim());
  }

  const startInlineCode = closestEl(range.startContainer, 'code.inline-code', rootEl);
  const endInlineCode = closestEl(range.endContainer, 'code.inline-code', rootEl);
  if (startInlineCode && startInlineCode === endInlineCode) {
    return wrapInlineCode(fallbackRaw);
  }

  const startAnchor = closestEl(range.startContainer, 'a', rootEl);
  const endAnchor = closestEl(range.endContainer, 'a', rootEl);
  if (startAnchor && startAnchor === endAnchor && typeof startAnchor.getAttribute === 'function') {
    const rawHref = startAnchor.getAttribute('href') || '';
    const safe = sanitizeUrl(rawHref);
    const trimmedSel = fallbackRaw.trim();
    const fullAnchorTxt = String(startAnchor.textContent || '').trim();
    if (safe && trimmedSel && trimmedSel === fullAnchorTxt) {
      if (safe.kind === 'file') {
        const fallbackName = normalizeFileLinkPath(safe.href).replace(/^.*[/\\]/, '');
        return wrapInlineCode(trimmedSel || fallbackName);
      }
      return trimmedSel === safe.href ? safe.href : ('[' + trimmedSel + '](' + safe.href + ')');
    }
  }

  const startThinking = closestEl(range.startContainer, '.thinking-content', rootEl);
  const endThinking = closestEl(range.endContainer, '.thinking-content', rootEl);
  const insideThinking = !!(startThinking && startThinking === endThinking);

  const startBq = closestEl(range.startContainer, 'blockquote', rootEl);
  const endBq = closestEl(range.endContainer, 'blockquote', rootEl);
  const insideBlockquote = !!(startBq && startBq === endBq);

  const startHeading = closestEl(range.startContainer, 'h1, h2, h3, h4, h5, h6', rootEl);
  const endHeading = closestEl(range.endContainer, 'h1, h2, h3, h4, h5, h6', rootEl);
  const insideSameHeading = (startHeading && startHeading === endHeading) ? startHeading : null;

  const startCard = closestEl(range.startContainer, '.md-code-card', rootEl);
  const endCard = closestEl(range.endContainer, '.md-code-card', rootEl);
  const startCardLang = startCard ? readCodeCardLang(startCard) : '';
  const endCardLang = endCard ? readCodeCardLang(endCard) : '';

  // Detect multi-item selection inside a single <ol> / <ul> so cloned bare <li> elements
  // stay grouped into one list with accurate starting ordinal (P1-2).
  let bareListContext = null;
  const commonEl = asElement(range.commonAncestorContainer);
  const directListEl = (() => {
    if (commonEl) {
      const ct = String(commonEl.tagName || '').toUpperCase();
      if (ct === 'OL' || ct === 'UL') return commonEl;
    }
    const sLi = closestEl(range.startContainer, 'li', rootEl);
    const eLi = closestEl(range.endContainer, 'li', rootEl);
    if (sLi && eLi && sLi.parentElement && sLi.parentElement === eLi.parentElement) {
      const pt = String(sLi.parentElement.tagName || '').toUpperCase();
      if (pt === 'OL' || pt === 'UL') return sLi.parentElement;
    }
    return null;
  })();
  if (directListEl) {
    const listTag = String(directListEl.tagName || '').toUpperCase();
    let startNum = 1;
    if (listTag === 'OL') {
      const baseStart = typeof directListEl.getAttribute === 'function'
        ? parseInt(directListEl.getAttribute('start') || '1', 10)
        : 1;
      const safeBase = Number.isFinite(baseStart) ? baseStart : 1;
      const liChildren = Array.from(directListEl.children || []).filter(c => String(c.tagName || '').toUpperCase() === 'LI');
      let firstIdx = 0;
      for (let idx = 0; idx < liChildren.length; idx++) {
        if (rangeIntersectsNode(range, liChildren[idx])) {
          firstIdx = idx;
          break;
        }
      }
      startNum = safeBase + firstIdx;
    }
    bareListContext = { tagName: listTag, start: startNum };
  }

  if (!doc || typeof doc.createElement !== 'function' || typeof range.cloneContents !== 'function') {
    if (startNoise || endNoise) return '';
    const plain = fallbackRaw.trim();
    if (insideBlockquote && plain) {
      return plain.split('\n').map(l => (l ? ('> ' + l) : '>')).join('\n');
    }
    return plain;
  }

  // 2. Clone fragment offscreen, propagate code-card langs, then strip all UI chrome noise.
  const container = doc.createElement('div');
  container.appendChild(range.cloneContents());

  const clonedCards = typeof container.querySelectorAll === 'function'
    ? Array.from(container.querySelectorAll('.md-code-card'))
    : [];
  if (clonedCards.length > 0) {
    if (startCardLang && typeof clonedCards[0].hasAttribute === 'function' && !clonedCards[0].hasAttribute('data-code-lang')) {
      clonedCards[0].setAttribute('data-code-lang', startCardLang);
    }
    const lastCard = clonedCards[clonedCards.length - 1];
    if (endCardLang && typeof lastCard.hasAttribute === 'function' && !lastCard.hasAttribute('data-code-lang')) {
      lastCard.setAttribute('data-code-lang', endCardLang);
    }
  }

  const removedCount = stripSelectionNoise(container);

  // 3. Serialize cleaned DOM back to clean Markdown (pass fallbackCodeLang for header->pre drags, P2-1).
  let md = serializeBlockNodes(container, {
    preserveNewlines: insideThinking,
    doc,
    bareListContext,
    fallbackCodeLang: startCardLang || endCardLang || ''
  });

  // Restore surrounding heading prefix only when the selection covers the full heading text.
  if (insideSameHeading && md && !/^#{1,6}\s/.test(md)) {
    const fullHeadingTxt = String(insideSameHeading.textContent || '').trim();
    if (fullHeadingTxt && fallbackRaw.trim() === fullHeadingTxt) {
      const lvl = parseInt(String(insideSameHeading.tagName || 'H2')[1], 10) || 2;
      md = '#'.repeat(lvl) + ' ' + md;
    }
  }

  // Restore surrounding blockquote prefix when the whole selection is inside one blockquote.
  if (insideBlockquote && md && !(typeof container.querySelector === 'function' && container.querySelector('blockquote'))) {
    md = md.split('\n').map(l => (l ? ('> ' + l) : '>')).join('\n');
  }

  md = md.replace(/\n{3,}/g, '\n\n').trim();
  if (md) return md;
  // P1-1: Never fall back to raw text if stripping UI noise emptied the fragment.
  if (removedCount > 0) return '';
  return fallbackRaw.trim();
}
