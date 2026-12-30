// Zero-dependency XSS-safe Markdown renderer & content extractors for iFlyTerm Web Chat.
// Pure module (no DOM required) so it can be unit-tested directly under Node.js.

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

export function formatTimeDividerLabel(ts) {
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return '';
  const now = new Date();
  const pad = n => (n < 10 ? '0' + n : '' + n);
  const hm = pad(d.getHours()) + ':' + pad(d.getMinutes());
  const startOfDay = dt => new Date(dt.getFullYear(), dt.getMonth(), dt.getDate()).getTime();
  const dayDiff = Math.round((startOfDay(now) - startOfDay(d)) / 86_400_000);
  if (dayDiff === 0) return '今天 ' + hm;
  if (dayDiff === 1) return '昨天 ' + hm;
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

function splitTableRow(line) {
  let trimmed = line.trim();
  if (trimmed.startsWith('|')) trimmed = trimmed.slice(1);
  if (trimmed.endsWith('|')) trimmed = trimmed.slice(0, -1);
  return trimmed.split('|').map(c => c.trim());
}

function isTableSeparator(line) {
  const trimmed = line.trim();
  if (!trimmed.includes('|') || !trimmed.includes('-')) return false;
  const cells = splitTableRow(trimmed);
  return cells.length > 0 && cells.every(c => /^:?-{2,}:?$/.test(c));
}

function renderTableCard(headerLine, sepLine, bodyLines) {
  const headers = splitTableRow(headerLine);
  const rawMd = [headerLine, sepLine, ...bodyLines].join('\n');
  const rows = bodyLines.map(splitTableRow);
  let html = '<div class="md-table-card" data-table-md="' + escapeHtml(rawMd) + '">';
  html += '<div class="md-table-bar"><span>表格 · ' + rows.length + ' 行</span><div>';
  html += '<button type="button" class="mini-btn" data-act="copy-table">复制 Markdown</button> ';
  html += '<button type="button" class="mini-btn" data-act="expand-table">全屏查看</button>';
  html += '</div></div>';
  html += '<div class="md-table-scroll"><table><thead><tr>';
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
  html += '</tbody></table></div></div>';
  return html;
}

function renderCodeCard(lang, code) {
  const label = escapeHtml((lang || 'CODE').trim() || 'CODE');
  return '<div class="md-code-card">'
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

export function renderMarkdown(raw) {
  const src = String(raw || '').replace(/\r\n/g, '\n');
  if (!src.trim()) return '';
  const cacheable = src.length <= MARKDOWN_CACHE_MAX_LEN;
  if (cacheable && markdownCache.has(src)) {
    const cached = markdownCache.get(src);
    // Refresh LRU order
    markdownCache.delete(src);
    markdownCache.set(src, cached);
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
      i++;
      while (i < lines.length) {
        const closeMatch = new RegExp('^\\s*' + fenceChar + '{' + fenceLen + ',}\\s*$');
        if (closeMatch.test(lines[i])) {
          i++;
          break;
        }
        codeLines.push(lines[i]);
        i++;
      }
      out.push(renderCodeCard(lang, codeLines.join('\n')));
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
    markdownCache.set(src, html);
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
