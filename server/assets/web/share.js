// High-resolution PNG Share Card Studio & Multi-turn Session Export for iFlyTerm Web Chat.
// Zero external dependencies, strict CSP compliant (Canvas 2D + embedded ISO/IEC 18004 QR matrix).

import { escapeHtml } from './markdown.js';

export const OFFICIAL_WEBSITE_URL = 'https://term.ifly.qzz.io/';
const OFFICIAL_WEBSITE_DISPLAY = 'term.ifly.qzz.io';

const LS_SHARE_THEME = 'ifly_share_theme';
const LS_SHARE_QUESTION = 'ifly_share_include_question';
const LS_SHARE_HEADER = 'ifly_share_show_header';
const LS_SHARE_TITLE = 'ifly_share_show_title';
const LS_SHARE_FOOTER = 'ifly_share_show_footer';

const CARD_WIDTH_PX = 1080;
const SCALE = 2; // 540 logical units -> 1080px crisp 2x export (aligned with Android UNIT_PX = 2.0)
const LOGICAL_W = CARD_WIDTH_PX / SCALE; // 540
const MAX_SINGLE_HEIGHT_PX = 7600;
const PAGE_SLICE_HEIGHT_PX = 6200;
const MAX_PAGES = 6;
const MAX_QUESTION_CHARS = 500;
const MAX_CODE_CHARS = 6000;
const LONG_REPLY_CHAR_THRESHOLD = 900;
const LONG_REPLY_LINE_THRESHOLD = 22;
const DIGEST_TARGET_CHARS = 1150;
const DIGEST_RESERVE_TAIL_CHARS = 280;
const DIGEST_MAX_CODE_LINES = 5;
const DIGEST_MAX_CODE_CHARS = 260;
const DIGEST_MAX_TABLE_ROWS = 4;
const DIGEST_MAX_BULLETS_PER_SECTION = 3;

const FONT_SANS = '"Microsoft YaHei", "PingFang SC", "Noto Sans SC", -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif';
const FONT_MONO = '"Cascadia Mono", "JetBrains Mono", "Fira Code", Consolas, "Courier New", monospace';

// Precomputed ISO/IEC 18004 Version 2 ECC-M 25x25 QR matrix for "https://term.ifly.qzz.io/"
const OFFICIAL_QR_MATRIX = [
  '1111111000010010101111111',
  '1000001011011110101000001',
  '1011101011111001001011101',
  '1011101011100101001011101',
  '1011101001001010101011101',
  '1000001001111000001000001',
  '1111111010101010101111111',
  '0000000010100010100000000',
  '1000001011111110011001110',
  '0011100110000101000111110',
  '0001101001111101011001011',
  '0011000001000001111101001',
  '1001001110001001101000001',
  '1111110010000111110100010',
  '1000001000111101101111011',
  '1011110110110010100101101',
  '1000101000111100111110100',
  '0000000010101100100010000',
  '1111111000110000101010001',
  '1000001001010001100010011',
  '1011101000111111111110100',
  '1011101000011110011000011',
  '1011101000100000100001101',
  '1000001001010010110110001',
  '1111111010101001101001001'
];

// Palettes matched 1:1 with Android MessageShareHelper.kt
const LIGHT_PALETTE = {
  isDark: false,
  canvasBgTop: '#EEF2F7',
  canvasBgBottom: '#E7EEF5',
  cardBg: '#FFFFFF',
  cardBorder: '#E2E8F0',
  headerBg: '#FFFFFF',
  headerDivider: '#F1F5F9',
  titleText: '#0F172A',
  bodyText: '#1E293B',
  secondaryText: '#475569',
  mutedText: '#64748B',
  accent: '#10B981',
  accentText: '#059669',
  accentSoft: 'rgba(16, 185, 129, 0.12)',
  questionBg: '#F8FAFC',
  questionBorder: '#E2E8F0',
  codeBg: '#F8FAFC',
  codeBorder: '#E2E8F0',
  codeHeaderBg: '#F1F5F9',
  codeText: '#1E293B',
  inlineCodeBg: '#F1F5F9',
  tableBorder: '#E2E8F0',
  tableHeaderBg: '#F8FAFC',
  tableStripeBg: '#FAFBFD',
  footerBg: '#FAFBFD',
  footerDivider: '#CBD5E1',
  qrPadBg: '#FFFFFF',
  qrPadBorder: '#E2E8F0'
};

const DARK_PALETTE = {
  isDark: true,
  canvasBgTop: '#080D1A',
  canvasBgBottom: '#0F172A',
  cardBg: '#131B2E',
  cardBorder: '#24324D',
  headerBg: '#0E1525',
  headerDivider: '#1E293B',
  titleText: '#F8FAFC',
  bodyText: '#E2E8F0',
  secondaryText: '#CBD5E1',
  mutedText: '#94A3B8',
  accent: '#10B981',
  accentText: '#34D399',
  accentSoft: 'rgba(16, 185, 129, 0.16)',
  questionBg: '#0F192E',
  questionBorder: '#1E293B',
  codeBg: '#0A101D',
  codeBorder: '#1E293B',
  codeHeaderBg: '#111A2E',
  codeText: '#E2E8F0',
  inlineCodeBg: '#1E293B',
  tableBorder: '#24324D',
  tableHeaderBg: '#0E1525',
  tableStripeBg: '#10182B',
  footerBg: '#0B1220',
  footerDivider: '#1E293B',
  qrPadBg: '#FFFFFF',
  qrPadBorder: '#FFFFFF'
};

const SENSITIVE_SECRET_RE = /-----BEGIN [^\r\n]*PRIVATE KEY-----|\bBearer\s+(?!\[已脱敏\])[A-Za-z0-9._~+/=-]{6,}|\bsk-(?!\[已脱敏\])[A-Za-z0-9_-]{8,}|\bghp_(?!\[已脱敏\])[A-Za-z0-9]{8,}|\bgithub_pat_(?!\[已脱敏\])[A-Za-z0-9_]{8,}|\bAKIA[0-9A-Z]{16}\b|\b(?:password|passwd|token|api_?key|secret)['"]?\s*[:=]\s*['"]?(?!\[已脱敏\])[^\s'",;}]{4,}['"]?/i;

const CONCLUSION_HINT_RE = /结论|总结|核心|要点|根因|修复|方案|改动|结果|验证|建议|下一步|对比|影响|收益|tl;dr|summary|conclusion|root cause|result|fix|takeaway/i;

function readLS(key, fallback) {
  try {
    const v = localStorage.getItem(key);
    return v === null ? fallback : v;
  } catch {
    return fallback;
  }
}

function writeLS(key, val) {
  try { localStorage.setItem(key, val); } catch {}
}

export function detectSensitiveSecrets(text) {
  return SENSITIVE_SECRET_RE.test(String(text || ''));
}

export function redactSensitiveText(text) {
  let out = String(text || '');
  // Redact PEM private key blocks first
  out = out.replace(/-----BEGIN [^\r\n]*PRIVATE KEY-----[\s\S]*?-----END [^\r\n]*PRIVATE KEY-----/g, '[PRIVATE KEY 已脱敏]');
  out = out.replace(/-----BEGIN [^\r\n]*PRIVATE KEY-----/g, '[PRIVATE KEY 已脱敏]');
  // Bearer tokens
  out = out.replace(/(\bBearer\s+)[A-Za-z0-9._~+/=-]{6,}/gi, '$1[已脱敏]');
  // Common API key prefixes
  out = out.replace(/\bsk-[A-Za-z0-9_-]{8,}/g, 'sk-[已脱敏]');
  out = out.replace(/\bghp_[A-Za-z0-9]{8,}/g, 'ghp_[已脱敏]');
  out = out.replace(/\bgithub_pat_[A-Za-z0-9_]{8,}/g, 'github_pat_[已脱敏]');
  out = out.replace(/\bAKIA[0-9A-Z]{16}\b/g, 'AKIA[已脱敏]');
  // Key-value secrets (password=..., token=..., "api_key": "...")
  out = out.replace(/(\b(?:password|passwd|token|api_?key|secret)['"]?\s*[:=]\s*['"]?)[^\s'",;}]{4,}(['"]?)/gi, '$1[已脱敏]$2');
  return out;
}

export function isLongReply(md) {
  const s = String(md || '').trim();
  if (!s) return false;
  if (s.length >= LONG_REPLY_CHAR_THRESHOLD) return true;
  return s.split('\n').length >= LONG_REPLY_LINE_THRESHOLD;
}

// Compact long Markdown reply into concise key-point digest (aligned with Android MessageShareHelper).
export function buildDigestMarkdown(raw) {
  const src = String(raw || '').replace(/\r\n/g, '\n').trim();
  const originalChars = src.length;
  if (!isLongReply(src)) {
    return { markdown: src, originalChars, digestChars: originalChars, wasCompacted: false };
  }

  const blocks = parseMarkdownBlocks(src);
  const out = [];
  let charBudget = DIGEST_TARGET_CHARS - DIGEST_RESERVE_TAIL_CHARS;
  let used = 0;
  let bulletsInSection = 0;
  let omittedBlocks = 0;

  // Reserve a meaningful tail conclusion block if one exists near the end
  let tailIdx = -1;
  for (let i = blocks.length - 1; i >= Math.max(0, blocks.length - 3); i--) {
    const b = blocks[i];
    if (b.type === 'paragraph' || b.type === 'list') {
      const txt = b.type === 'paragraph' ? b.text : b.items.map(x => x.text).join(' ');
      if (CONCLUSION_HINT_RE.test(txt)) {
        tailIdx = i;
        break;
      }
    }
  }

  const formatBlockBack = (b, compact) => {
    if (b.type === 'heading') {
      return '#'.repeat(b.level) + ' ' + b.text;
    }
    if (b.type === 'hr') return '---';
    if (b.type === 'quote') {
      const q = compact && b.text.length > 160 ? b.text.slice(0, 158) + '…' : b.text;
      return '> ' + q.replace(/\n/g, '\n> ');
    }
    if (b.type === 'code') {
      const lines = b.code.split('\n');
      let body = b.code;
      if (compact && (lines.length > DIGEST_MAX_CODE_LINES || body.length > DIGEST_MAX_CODE_CHARS)) {
        const sliced = lines.slice(0, DIGEST_MAX_CODE_LINES).join('\n');
        body = (sliced.length > DIGEST_MAX_CODE_CHARS ? sliced.slice(0, DIGEST_MAX_CODE_CHARS) : sliced)
          + '\n...（已精简，共 ' + lines.length + ' 行）';
      }
      return '```' + (b.lang || '') + '\n' + body + '\n```';
    }
    if (b.type === 'table') {
      const rows = compact && b.rows.length > DIGEST_MAX_TABLE_ROWS ? b.rows.slice(0, DIGEST_MAX_TABLE_ROWS) : b.rows;
      const head = '| ' + b.headers.join(' | ') + ' |';
      const sep = '| ' + b.headers.map(() => '---').join(' | ') + ' |';
      const body = rows.map(r => '| ' + r.join(' | ') + ' |');
      if (compact && b.rows.length > DIGEST_MAX_TABLE_ROWS) {
        body.push('| ' + b.headers.map((_, idx) => idx === 0 ? ('… 其余 ' + (b.rows.length - DIGEST_MAX_TABLE_ROWS) + ' 行') : '').join(' | ') + ' |');
      }
      return [head, sep, ...body].join('\n');
    }
    if (b.type === 'list') {
      const items = compact ? b.items.slice(0, DIGEST_MAX_BULLETS_PER_SECTION) : b.items;
      const lines = items.map(it => {
        const t = compact && it.text.length > 140 ? it.text.slice(0, 138) + '…' : it.text;
        return (it.ordered ? (it.marker + ' ') : '- ') + t;
      });
      if (compact && b.items.length > DIGEST_MAX_BULLETS_PER_SECTION) {
        lines.push('- …（其余 ' + (b.items.length - DIGEST_MAX_BULLETS_PER_SECTION) + ' 项已精简）');
      }
      return lines.join('\n');
    }
    // paragraph
    if (compact && b.text.length > 200) {
      return b.text.slice(0, 198) + '…';
    }
    return b.text;
  };

  for (let i = 0; i < blocks.length; i++) {
    if (i === tailIdx) continue;
    const b = blocks[i];
    if (b.type === 'heading') {
      bulletsInSection = 0;
    }
    if (b.type === 'list') {
      if (bulletsInSection >= DIGEST_MAX_BULLETS_PER_SECTION) {
        omittedBlocks++;
        continue;
      }
      bulletsInSection += Math.min(b.items.length, DIGEST_MAX_BULLETS_PER_SECTION);
    }
    const piece = formatBlockBack(b, true);
    if (used > 0 && used + piece.length > charBudget) {
      omittedBlocks++;
      continue;
    }
    out.push(piece);
    used += piece.length;
  }

  if (tailIdx >= 0) {
    if (omittedBlocks > 0) {
      out.push('> …（已精简中间 ' + omittedBlocks + ' 处细节，保留核心结论）');
    }
    out.push(formatBlockBack(blocks[tailIdx], true));
  } else if (omittedBlocks > 0) {
    out.push('> …（已精简 ' + omittedBlocks + ' 处次要细节）');
  }

  const digestMd = out.join('\n\n').trim() || src.slice(0, DIGEST_TARGET_CHARS);
  const wasCompacted = digestMd.length < Math.floor(originalChars * 0.92);
  return {
    markdown: wasCompacted ? digestMd : src,
    originalChars,
    digestChars: wasCompacted ? digestMd.length : originalChars,
    wasCompacted
  };
}

function splitTableRow(line) {
  let s = line.trim();
  if (s.startsWith('|')) s = s.slice(1);
  if (s.endsWith('|')) s = s.slice(0, -1);
  return s.split('|').map(c => c.trim());
}

function isTableSep(line) {
  const s = line.trim();
  if (!s.includes('|') && !s.includes('-')) return false;
  const cells = splitTableRow(s);
  return cells.length >= 1 && cells.every(c => /^:?-{2,}:?$/.test(c));
}

export function parseMarkdownBlocks(raw) {
  const src = String(raw || '').replace(/\r\n/g, '\n');
  const lines = src.split('\n');
  const blocks = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];
    if (!line.trim()) {
      i++;
      continue;
    }

    // Fenced code block
    const fence = line.match(/^\s*```([\w#+. -]*)\s*$/);
    if (fence) {
      const lang = (fence[1] || '').trim();
      const codeLines = [];
      i++;
      while (i < lines.length && !/^\s*```\s*$/.test(lines[i])) {
        codeLines.push(lines[i]);
        i++;
      }
      if (i < lines.length) i++;
      let code = codeLines.join('\n');
      if (code.length > MAX_CODE_CHARS) {
        code = code.slice(0, MAX_CODE_CHARS) + '\n...（代码块过长已截断）';
      }
      blocks.push({ type: 'code', lang, code });
      continue;
    }

    // Heading
    const hd = line.match(/^(#{1,6})\s+(.+?)\s*#*\s*$/);
    if (hd) {
      blocks.push({ type: 'heading', level: Math.min(4, hd[1].length), text: hd[2].trim() });
      i++;
      continue;
    }

    // Horizontal rule
    if (/^\s*([-*_])(?:\s*\1){2,}\s*$/.test(line)) {
      blocks.push({ type: 'hr' });
      i++;
      continue;
    }

    // Markdown Table
    if (line.includes('|') && i + 1 < lines.length && isTableSep(lines[i + 1])) {
      const headers = splitTableRow(line);
      const rows = [];
      i += 2;
      while (i < lines.length && lines[i].trim() && lines[i].includes('|')) {
        const r = splitTableRow(lines[i]);
        while (r.length < headers.length) r.push('');
        rows.push(r.slice(0, headers.length));
        i++;
      }
      blocks.push({ type: 'table', headers, rows });
      continue;
    }

    // Blockquote
    if (/^\s*>\s?/.test(line)) {
      const qLines = [];
      while (i < lines.length && /^\s*>\s?/.test(lines[i])) {
        qLines.push(lines[i].replace(/^\s*>\s?/, ''));
        i++;
      }
      blocks.push({ type: 'quote', text: qLines.join('\n').trim() });
      continue;
    }

    // List (unordered or ordered)
    if (/^\s*(?:[-*+]|\d{1,3}[.)])\s+/.test(line)) {
      const items = [];
      while (i < lines.length) {
        const m = lines[i].match(/^(\s*)([-*+]|\d{1,3}[.)])\s+(.*)$/);
        if (!m) break;
        const indent = Math.min(2, Math.floor((m[1] || '').length / 2));
        const ordered = /^\d/.test(m[2]);
        items.push({ indent, ordered, marker: ordered ? m[2] : '•', text: m[3].trim() });
        i++;
      }
      blocks.push({ type: 'list', items });
      continue;
    }

    // Paragraph
    const pLines = [];
    while (i < lines.length) {
      const cur = lines[i];
      if (
        !cur.trim() ||
        /^\s*```/.test(cur) ||
        /^#{1,6}\s+/.test(cur) ||
        /^\s*([-*_])(?:\s*\1){2,}\s*$/.test(cur) ||
        /^\s*>\s?/.test(cur) ||
        /^\s*(?:[-*+]|\d{1,3}[.)])\s+/.test(cur) ||
        (cur.includes('|') && i + 1 < lines.length && isTableSep(lines[i + 1]))
      ) {
        break;
      }
      pLines.push(cur);
      i++;
    }
    if (pLines.length > 0) {
      blocks.push({ type: 'paragraph', text: pLines.join('\n') });
    } else {
      i++;
    }
  }

  return blocks;
}

// Parse inline markdown (bold, inline code, links, strikethrough) into styled segments for Canvas2D.
function parseInlineRuns(raw) {
  const src = String(raw || '');
  const runs = [];
  const re = /`([^`]+)`|\*\*([^*]+)\*\*|__([^_]+)__|\[([^\]]+)\]\(([^)]+)\)|~~([^~]+)~~/g;
  let last = 0;
  let m;
  while ((m = re.exec(src)) !== null) {
    if (m.index > last) {
      runs.push({ kind: 'text', text: src.slice(last, m.index) });
    }
    if (m[1] !== undefined) {
      runs.push({ kind: 'code', text: m[1] });
    } else if (m[2] !== undefined || m[3] !== undefined) {
      runs.push({ kind: 'bold', text: m[2] !== undefined ? m[2] : m[3] });
    } else if (m[4] !== undefined) {
      runs.push({ kind: 'link', text: m[4] });
    } else if (m[6] !== undefined) {
      runs.push({ kind: 'strike', text: m[6] });
    }
    last = m.index + m[0].length;
  }
  if (last < src.length) {
    runs.push({ kind: 'text', text: src.slice(last) });
  }
  return runs.length ? runs : [{ kind: 'text', text: '' }];
}

function stripInlineMd(raw) {
  return parseInlineRuns(raw).map(r => r.text).join('');
}

// Wrap plain text to fit maxW in logical coordinates (supports CJK char wrap + Latin word wrap).
function wrapPlainLines(ctx, text, maxW, font) {
  ctx.font = font;
  const paragraphs = String(text || '').split('\n');
  const out = [];
  for (const para of paragraphs) {
    if (!para) {
      out.push('');
      continue;
    }
    let cur = '';
    for (const ch of para) {
      const next = cur + ch;
      if (ctx.measureText(next).width <= maxW || !cur) {
        cur = next;
      } else {
        // Try soft break at last space for Latin runs
        const lastSpace = cur.lastIndexOf(' ');
        if (lastSpace > 0 && /[A-Za-z0-9]/.test(ch) && cur.length - lastSpace <= 22) {
          out.push(cur.slice(0, lastSpace));
          cur = cur.slice(lastSpace + 1) + ch;
        } else {
          out.push(cur);
          cur = ch;
        }
      }
    }
    if (cur) out.push(cur);
  }
  return out;
}

// Wrap inline styled runs into lines of draw commands: [{ kind, text, w }]
function wrapRichRuns(ctx, rawText, maxW, baseSize, boldDefault = false) {
  const normalFont = (boldDefault ? '700 ' : '400 ') + baseSize + 'px ' + FONT_SANS;
  const boldFont = '700 ' + baseSize + 'px ' + FONT_SANS;
  const codeFont = '500 ' + Math.max(10.5, baseSize - 1) + 'px ' + FONT_MONO;

  const fontFor = kind => {
    if (kind === 'code') return codeFont;
    if (kind === 'bold') return boldFont;
    return normalFont;
  };

  const rawLines = String(rawText || '').split('\n');
  const resultLines = [];

  for (const rawLine of rawLines) {
    const runs = parseInlineRuns(rawLine);
    let curLine = [];
    let curW = 0;

    const pushLine = () => {
      resultLines.push(curLine);
      curLine = [];
      curW = 0;
    };

    for (const run of runs) {
      const font = fontFor(run.kind);
      ctx.font = font;
      const padX = run.kind === 'code' ? 6 : 0;

      if (run.kind === 'code') {
        const w = ctx.measureText(run.text).width + padX * 2;
        if (curW > 0 && curW + w > maxW) {
          pushLine();
        }
        if (w <= maxW) {
          curLine.push({ kind: 'code', text: run.text, w, font, padX });
          curW += w;
          continue;
        }
        // Very long inline code: split char by char
        let seg = '';
        for (const ch of run.text) {
          const nw = ctx.measureText(seg + ch).width + padX * 2;
          if (nw > maxW - curW && seg) {
            const sw = ctx.measureText(seg).width + padX * 2;
            curLine.push({ kind: 'code', text: seg, w: sw, font, padX });
            pushLine();
            seg = ch;
          } else {
            seg += ch;
          }
        }
        if (seg) {
          const sw = ctx.measureText(seg).width + padX * 2;
          curLine.push({ kind: 'code', text: seg, w: sw, font, padX });
          curW += sw;
        }
        continue;
      }

      // Stream by Unicode code points so Emoji surrogate pairs are never split on wrap
      let buf = '';
      let bufW = 0;
      for (const ch of run.text) {
        const cw = ctx.measureText(ch).width;
        if (curW + bufW + cw > maxW && (curW > 0 || buf.length > 0)) {
          if (buf) {
            curLine.push({ kind: run.kind, text: buf, w: bufW, font, padX: 0 });
            buf = '';
            bufW = 0;
          }
          pushLine();
        }
        buf += ch;
        bufW += cw;
      }
      if (buf) {
        curLine.push({ kind: run.kind, text: buf, w: bufW, font, padX: 0 });
        curW += bufW;
      }
    }

    if (curLine.length > 0 || resultLines.length === 0) {
      resultLines.push(curLine);
    }
  }
  return resultLines;
}

function fillRoundRect(ctx, x, y, w, h, r) {
  const rr = Math.min(r, w / 2, h / 2);
  ctx.beginPath();
  ctx.moveTo(x + rr, y);
  ctx.arcTo(x + w, y, x + w, y + h, rr);
  ctx.arcTo(x + w, y + h, x, y + h, rr);
  ctx.arcTo(x, y + h, x, y, rr);
  ctx.arcTo(x, y, x + w, y, rr);
  ctx.closePath();
}

function providerLabel(provider) {
  const p = String(provider || '').toLowerCase();
  if (p === 'claude') return 'Claude';
  if (p === 'codex') return 'Codex';
  if (p === 'pi') return 'pi';
  if (p === 'astudio') return 'AStudio';
  if (p === 'agy-desktop') return 'Antigravity Desktop';
  if (p === 'agy') return 'Antigravity';
  return p ? p.toUpperCase() : 'AI';
}

// Build layout instructions (pure logical coords in 540px space) + safe cut Y coordinates.
function buildCardLayout(ctx, payload, options, palette) {
  const outerPadX = 20;
  const outerPadY = 22;
  const cardX = outerPadX;
  const cardW = LOGICAL_W - outerPadX * 2; // 500
  const innerPadX = 24;
  const contentX = cardX + innerPadX;
  const contentW = cardW - innerPadX * 2; // 452

  const ops = []; // draw operations: { yTop, yBottom, draw(ctx) }
  const safeCuts = []; // logical Y positions safe for page slicing
  let y = outerPadY;

  const markCut = cutY => {
    if (cutY > outerPadY + 60) safeCuts.push(Math.round(cutY));
  };

  const addDigestNote = (topGap, bottomGap) => {
    if (!options.digestNote) return;
    y += topGap;
    const noteY = y;
    const noteTxt = options.digestNote;
    ops.push({
      yTop: noteY,
      yBottom: noteY + 20,
      draw(c) {
        c.font = '500 11px ' + FONT_SANS;
        const nw = Math.min(contentW, c.measureText(noteTxt).width + 16);
        fillRoundRect(c, contentX, noteY, nw, 20, 6);
        c.fillStyle = palette.accentSoft;
        c.fill();
        c.fillStyle = palette.accentText;
        c.textBaseline = 'middle';
        c.fillText(noteTxt, contentX + 8, noteY + 10);
      }
    });
    y += 20 + bottomGap;
  };

  // --- Card Header ---
  const cardTopY = y;
  const showHeader = options.showHeader !== false;
  if (showHeader) {
    y += 20;
    const headerTopY = y;
    const brandRowH = 22;
    const provText = providerLabel(payload.provider);
    const tsText = payload.timestampLabel || '';

    ops.push({
      yTop: headerTopY,
      yBottom: headerTopY + brandRowH,
      draw(c) {
        // Emerald brand dot
        c.fillStyle = palette.accent;
        c.beginPath();
        c.arc(contentX + 5, headerTopY + 10, 4.5, 0, Math.PI * 2);
        c.fill();

        // Brand name
        c.font = '700 14px ' + FONT_SANS;
        c.fillStyle = palette.titleText;
        c.textBaseline = 'middle';
        c.fillText('iFlyTerm', contentX + 16, headerTopY + 10.5);

        const brandW = c.measureText('iFlyTerm').width;
        // Provider badge pill
        c.font = '600 10.5px ' + FONT_SANS;
        const badgeW = c.measureText(provText).width + 14;
        const bx = contentX + 16 + brandW + 8;
        fillRoundRect(c, bx, headerTopY + 1.5, badgeW, 18, 9);
        c.fillStyle = palette.accentSoft;
        c.fill();
        c.fillStyle = palette.accentText;
        c.fillText(provText, bx + 7, headerTopY + 10.5);

        if (tsText) {
          c.font = '400 11px ' + FONT_SANS;
          c.fillStyle = palette.mutedText;
          const tw = c.measureText(tsText).width;
          c.fillText(tsText, contentX + contentW - tw, headerTopY + 10.5);
        }
      }
    });
    y += brandRowH;

    if (options.showTitle && payload.sessionTitle) {
      y += 10;
      const titleFont = '700 17px ' + FONT_SANS;
      const titleLines = wrapPlainLines(ctx, payload.sessionTitle, contentW, titleFont).slice(0, 2);
      const lineH = 24;
      const startY = y;
      ops.push({
        yTop: startY,
        yBottom: startY + titleLines.length * lineH,
        draw(c) {
          c.font = titleFont;
          c.fillStyle = palette.titleText;
          c.textBaseline = 'top';
          titleLines.forEach((ln, idx) => {
            c.fillText(ln, contentX, startY + idx * lineH);
          });
        }
      });
      y += titleLines.length * lineH;
    }

    addDigestNote(8, 0);

    y += 14;
    const headerDivY = y;
    ops.push({
      yTop: headerDivY,
      yBottom: headerDivY + 1,
      draw(c) {
        c.fillStyle = palette.headerDivider;
        c.fillRect(cardX + 1, headerDivY, cardW - 2, 1);
      }
    });
    y += 16;
    markCut(y);
  } else {
    y += 22;
    addDigestNote(0, 12);
  }

  // Helper to draw rich wrapped lines and advance y
  const addRichLines = (rawText, x, maxW, fontSize, lineH, color, boldDefault = false) => {
    const lines = wrapRichRuns(ctx, rawText, maxW, fontSize, boldDefault);
    for (const segs of lines) {
      const ly = y;
      ops.push({
        yTop: ly,
        yBottom: ly + lineH,
        draw(c) {
          let cx = x;
          c.textBaseline = 'middle';
          const midY = ly + lineH * 0.5;
          for (const seg of segs) {
            c.font = seg.font;
            if (seg.kind === 'code') {
              fillRoundRect(c, cx + 1, midY - fontSize * 0.62, seg.w - 2, fontSize * 1.24, 4);
              c.fillStyle = palette.inlineCodeBg;
              c.fill();
              c.fillStyle = palette.accentText;
              c.fillText(seg.text, cx + seg.padX, midY);
            } else if (seg.kind === 'link') {
              c.fillStyle = palette.accentText;
              c.fillText(seg.text, cx, midY);
            } else {
              c.fillStyle = color;
              c.fillText(seg.text, cx, midY);
              if (seg.kind === 'strike') {
                c.strokeStyle = color;
                c.lineWidth = 1;
                c.beginPath();
                c.moveTo(cx, midY);
                c.lineTo(cx + seg.w, midY);
                c.stroke();
              }
            }
            cx += seg.w;
          }
        }
      });
      y += lineH;
      markCut(y);
    }
  };

  // Helper to draw a user question callout box
  const addQuestionBox = (qText, label = '提问') => {
    const trimmed = String(qText || '').trim();
    if (!trimmed) return;
    const clipped = trimmed.length > MAX_QUESTION_CHARS ? trimmed.slice(0, MAX_QUESTION_CHARS) + '…' : trimmed;
    const qPadX = 14;
    const qPadY = 11;
    const qFont = '500 13px ' + FONT_SANS;
    const qLineH = 19.5;
    const qLines = wrapPlainLines(ctx, clipped, contentW - qPadX * 2, qFont);
    const boxTop = y;
    const labelH = 17;
    const boxH = qPadY * 2 + labelH + 4 + qLines.length * qLineH;

    ops.push({
      yTop: boxTop,
      yBottom: boxTop + boxH,
      draw(c) {
        fillRoundRect(c, contentX, boxTop, contentW, boxH, 10);
        c.fillStyle = palette.questionBg;
        c.fill();
        c.strokeStyle = palette.questionBorder;
        c.lineWidth = 1;
        c.stroke();

        // Left emerald accent bar
        fillRoundRect(c, contentX, boxTop, 3.5, boxH, 2);
        c.fillStyle = palette.accent;
        c.fill();

        c.font = '700 11px ' + FONT_SANS;
        c.fillStyle = palette.accentText;
        c.textBaseline = 'top';
        c.fillText(label, contentX + qPadX, boxTop + qPadY);

        c.font = qFont;
        c.fillStyle = palette.secondaryText;
        qLines.forEach((ln, idx) => {
          c.fillText(ln, contentX + qPadX, boxTop + qPadY + labelH + 4 + idx * qLineH);
        });
      }
    });
    y += boxH + 14;
    markCut(y);
  };

  // Helper to render Markdown blocks into ops
  const addMarkdownBlocks = markdown => {
    const blocks = parseMarkdownBlocks(markdown);
    for (let bi = 0; bi < blocks.length; bi++) {
      const b = blocks[bi];
      if (b.type === 'heading') {
        if (bi > 0) y += 6;
        const sizeMap = { 1: 18, 2: 16, 3: 14.5, 4: 13.5 };
        const sz = sizeMap[b.level] || 14;
        const lh = Math.round(sz * 1.42);
        addRichLines(b.text, contentX, contentW, sz, lh, palette.titleText, true);
        y += 6;
        markCut(y);
      } else if (b.type === 'hr') {
        y += 4;
        const hy = y;
        ops.push({
          yTop: hy,
          yBottom: hy + 1,
          draw(c) {
            c.fillStyle = palette.headerDivider;
            c.fillRect(contentX, hy, contentW, 1);
          }
        });
        y += 12;
        markCut(y);
      } else if (b.type === 'quote') {
        const qFont = '400 13px ' + FONT_SANS;
        const qLineH = 20;
        const qLines = wrapPlainLines(ctx, stripInlineMd(b.text), contentW - 22, qFont);
        const top = y;
        const boxH = qLines.length * qLineH + 14;
        ops.push({
          yTop: top,
          yBottom: top + boxH,
          draw(c) {
            fillRoundRect(c, contentX, top, contentW, boxH, 7);
            c.fillStyle = palette.questionBg;
            c.fill();
            fillRoundRect(c, contentX, top, 3, boxH, 1.5);
            c.fillStyle = palette.accent;
            c.fill();
            c.font = qFont;
            c.fillStyle = palette.secondaryText;
            c.textBaseline = 'top';
            qLines.forEach((ln, idx) => {
              c.fillText(ln, contentX + 12, top + 7 + idx * qLineH);
            });
          }
        });
        y += boxH + 10;
        markCut(y);
      } else if (b.type === 'code') {
        const codeFont = '400 11.5px ' + FONT_MONO;
        const codeLineH = 17;
        const wrapped = wrapPlainLines(ctx, b.code, contentW - 24, codeFont);
        const headH = 24;
        const top = y;
        const totalH = headH + wrapped.length * codeLineH + 16;

        // Draw frame & header
        ops.push({
          yTop: top,
          yBottom: top + totalH,
          draw(c) {
            fillRoundRect(c, contentX, top, contentW, totalH, 8);
            c.fillStyle = palette.codeBg;
            c.fill();
            c.strokeStyle = palette.codeBorder;
            c.lineWidth = 1;
            c.stroke();

            // Header bar
            c.save();
            fillRoundRect(c, contentX, top, contentW, totalH, 8);
            c.clip();
            c.fillStyle = palette.codeHeaderBg;
            c.fillRect(contentX, top, contentW, headH);
            c.fillStyle = palette.codeBorder;
            c.fillRect(contentX, top + headH, contentW, 1);
            c.restore();

            c.font = '600 10.5px ' + FONT_MONO;
            c.fillStyle = palette.mutedText;
            c.textBaseline = 'middle';
            c.fillText(b.lang || 'code', contentX + 12, top + headH * 0.5);

            c.font = codeFont;
            c.fillStyle = palette.codeText;
            c.textBaseline = 'top';
            wrapped.forEach((ln, idx) => {
              c.fillText(ln, contentX + 12, top + headH + 8 + idx * codeLineH);
            });
          }
        });
        for (let li = 1; li < wrapped.length; li++) {
          markCut(top + headH + 8 + li * codeLineH);
        }
        y += totalH + 10;
        markCut(y);
      } else if (b.type === 'table') {
        const colCount = Math.max(1, b.headers.length);
        const colW = Math.floor(contentW / colCount);
        const cellPadX = 8;
        const cellPadY = 7;
        const cellFont = '400 11.5px ' + FONT_SANS;
        const headFont = '700 11.5px ' + FONT_SANS;
        const cellLineH = 16.5;

        const measureRow = (cells, font) => {
          const wrappedCells = cells.map(cell =>
            wrapPlainLines(ctx, stripInlineMd(cell), Math.max(36, colW - cellPadX * 2), font)
          );
          const maxLines = Math.max(1, ...wrappedCells.map(arr => arr.length));
          return { wrappedCells, h: maxLines * cellLineH + cellPadY * 2 };
        };

        const headMeasured = measureRow(b.headers, headFont);
        const bodyMeasured = b.rows.map(r => measureRow(r, cellFont));
        const tableTop = y;
        const tableH = headMeasured.h + bodyMeasured.reduce((s, r) => s + r.h, 0);

        ops.push({
          yTop: tableTop,
          yBottom: tableTop + tableH,
          draw(c) {
            c.save();
            fillRoundRect(c, contentX, tableTop, contentW, tableH, 8);
            c.clip();

            // Header row
            c.fillStyle = palette.tableHeaderBg;
            c.fillRect(contentX, tableTop, contentW, headMeasured.h);
            c.font = headFont;
            c.fillStyle = palette.titleText;
            c.textBaseline = 'top';
            headMeasured.wrappedCells.forEach((lines, ci) => {
              lines.forEach((ln, li) => {
                c.fillText(ln, contentX + ci * colW + cellPadX, tableTop + cellPadY + li * cellLineH);
              });
            });

            // Body rows
            let ry = tableTop + headMeasured.h;
            bodyMeasured.forEach((rm, ri) => {
              c.fillStyle = ri % 2 === 1 ? palette.tableStripeBg : palette.cardBg;
              c.fillRect(contentX, ry, contentW, rm.h);
              c.fillStyle = palette.tableBorder;
              c.fillRect(contentX, ry, contentW, 1);

              c.font = cellFont;
              c.fillStyle = palette.bodyText;
              rm.wrappedCells.forEach((lines, ci) => {
                lines.forEach((ln, li) => {
                  c.fillText(ln, contentX + ci * colW + cellPadX, ry + cellPadY + li * cellLineH);
                });
              });
              ry += rm.h;
            });

            // Vertical column dividers
            c.fillStyle = palette.tableBorder;
            for (let ci = 1; ci < colCount; ci++) {
              c.fillRect(contentX + ci * colW, tableTop, 1, tableH);
            }
            c.restore();

            // Outer border
            fillRoundRect(c, contentX, tableTop, contentW, tableH, 8);
            c.strokeStyle = palette.tableBorder;
            c.lineWidth = 1;
            c.stroke();
          }
        });
        let rowCut = tableTop + headMeasured.h;
        for (const rm of bodyMeasured) {
          markCut(rowCut);
          rowCut += rm.h;
        }
        y += tableH + 10;
        markCut(y);
      } else if (b.type === 'list') {
        for (const it of b.items) {
          const indentPx = it.indent * 16;
          const markerW = it.ordered ? 22 : 14;
          const itemY = y;
          ops.push({
            yTop: itemY,
            yBottom: itemY + 21,
            draw(c) {
              c.font = '700 13px ' + FONT_SANS;
              c.fillStyle = palette.accentText;
              c.textBaseline = 'middle';
              c.fillText(it.marker, contentX + indentPx, itemY + 10.5);
            }
          });
          addRichLines(it.text, contentX + indentPx + markerW, contentW - indentPx - markerW, 13.5, 21, palette.bodyText, false);
          y += 3;
          markCut(y);
        }
        y += 5;
      } else {
        // Paragraph
        addRichLines(b.text, contentX, contentW, 13.5, 21.5, palette.bodyText, false);
        y += 9;
        markCut(y);
      }
    }
  };

  // --- Body: Single Message OR Multi-turn Session ---
  if (payload.mode === 'session' && Array.isArray(payload.turns)) {
    const turns = payload.turns;
    for (let ti = 0; ti < turns.length; ti++) {
      const turn = turns[ti];
      if (ti > 0) {
        y += 4;
        const divY = y;
        ops.push({
          yTop: divY,
          yBottom: divY + 1,
          draw(c) {
            c.fillStyle = palette.headerDivider;
            c.fillRect(contentX, divY, contentW, 1);
          }
        });
        y += 14;
        markCut(y);
      }
      if (turn.role === 'user') {
        addQuestionBox(turn.content, turn.clock ? ('提问 · ' + turn.clock) : '提问');
      } else {
        const metaTxt = [turn.model || providerLabel(payload.provider), turn.clock].filter(Boolean).join(' · ');
        if (metaTxt) {
          const my = y;
          ops.push({
            yTop: my,
            yBottom: my + 18,
            draw(c) {
              c.font = '600 11px ' + FONT_SANS;
              c.fillStyle = palette.mutedText;
              c.textBaseline = 'top';
              c.fillText(metaTxt, contentX, my);
            }
          });
          y += 20;
        }
        addMarkdownBlocks(turn.content);
      }
    }
  } else {
    if (options.includeQuestion && payload.questionText) {
      addQuestionBox(payload.questionText, '提问');
    }
    addMarkdownBlocks(payload.answerMarkdown || '');
  }

  // --- Brand Footer with QR Code ---
  let footerTopY = 0;
  let footerH = 0;
  if (options.showFooter) {
    y += 8;
    footerTopY = y;
    footerH = 82;
    ops.push({
      yTop: footerTopY,
      yBottom: footerTopY + footerH,
      draw(c) {
        // Dashed divider
        c.save();
        c.strokeStyle = palette.footerDivider;
        c.lineWidth = 1;
        c.setLineDash([4, 4]);
        c.beginPath();
        c.moveTo(contentX, footerTopY);
        c.lineTo(contentX + contentW, footerTopY);
        c.stroke();
        c.restore();

        // Brand text on left
        c.font = '700 13px ' + FONT_SANS;
        c.fillStyle = palette.titleText;
        c.textBaseline = 'top';
        c.fillText('iFlyTerm · 随时随地手机 & 网页操控终端与 AI 编程', contentX, footerTopY + 18);

        c.font = '500 11.5px ' + FONT_MONO;
        c.fillStyle = palette.accentText;
        c.fillText(OFFICIAL_WEBSITE_DISPLAY, contentX, footerTopY + 40);

        c.font = '400 10.5px ' + FONT_SANS;
        c.fillStyle = palette.mutedText;
        c.fillText('随时随地掌控你的 AI 编码终端 · 扫码即用', contentX, footerTopY + 58);

        // QR Code pad on right
        const qrPadSize = 62;
        const qrPadX = contentX + contentW - qrPadSize;
        const qrPadY = footerTopY + 12;
        fillRoundRect(c, qrPadX, qrPadY, qrPadSize, qrPadSize, 7);
        c.fillStyle = palette.qrPadBg;
        c.fill();
        c.strokeStyle = palette.qrPadBorder;
        c.lineWidth = 1;
        c.stroke();

        const n = OFFICIAL_QR_MATRIX.length; // 25
        const qz = 2; // 2-module quiet zone
        const innerSize = qrPadSize - 6;
        const mod = innerSize / (n + qz * 2);
        const startX = qrPadX + 3 + qz * mod;
        const startY = qrPadY + 3 + qz * mod;
        c.fillStyle = '#0F172A';
        for (let r = 0; r < n; r++) {
          const row = OFFICIAL_QR_MATRIX[r];
          for (let col = 0; col < n; col++) {
            if (row[col] === '1') {
              c.fillRect(
                startX + col * mod,
                startY + r * mod,
                Math.ceil(mod * SCALE) / SCALE,
                Math.ceil(mod * SCALE) / SCALE
              );
            }
          }
        }
      }
    });
    y += footerH;
  } else {
    y += 14;
  }

  const cardBottomY = y;
  const totalLogicalH = Math.max(88, Math.ceil(cardBottomY + outerPadY));

  return {
    cardX,
    cardTopY,
    cardW,
    cardH: cardBottomY - cardTopY,
    footerTopY,
    footerH,
    totalLogicalH,
    ops,
    safeCuts: Array.from(new Set(safeCuts)).sort((a, b) => a - b)
  };
}

function computePageSlicesPx(totalPx, safeCutsLogical) {
  if (totalPx <= MAX_SINGLE_HEIGHT_PX) {
    return { slices: [[0, totalPx]], truncated: false };
  }
  const cutsPx = safeCutsLogical.map(v => Math.round(v * SCALE));
  const minStep = Math.round(PAGE_SLICE_HEIGHT_PX * 0.45);
  const slices = [];
  let cursor = 0;
  while (cursor < totalPx && slices.length < MAX_PAGES) {
    const rem = totalPx - cursor;
    if (rem <= PAGE_SLICE_HEIGHT_PX) {
      slices.push([cursor, totalPx]);
      cursor = totalPx;
      break;
    }
    const ideal = cursor + PAGE_SLICE_HEIGHT_PX;
    const minOk = cursor + minStep;
    let best = -1;
    for (const c of cutsPx) {
      if (c <= ideal) best = c;
      else break;
    }
    const next = best >= minOk ? best : ideal;
    slices.push([cursor, next]);
    cursor = next;
  }
  return { slices, truncated: cursor < totalPx };
}

function drawFullCardIntoCanvas(canvas, layout, palette, sliceTopPx, sliceBottomPx, pageNum, pageCount) {
  const sliceH = Math.max(1, sliceBottomPx - sliceTopPx);
  canvas.width = CARD_WIDTH_PX;
  canvas.height = sliceH;
  const ctx = canvas.getContext('2d');
  if (!ctx) throw new Error('浏览器不支持 Canvas 2D');

  ctx.save();
  // Backdrop gradient
  const grad = ctx.createLinearGradient(0, -sliceTopPx, 0, layout.totalLogicalH * SCALE - sliceTopPx);
  grad.addColorStop(0, palette.canvasBgTop);
  grad.addColorStop(1, palette.canvasBgBottom);
  ctx.fillStyle = grad;
  ctx.fillRect(0, 0, CARD_WIDTH_PX, sliceH);

  ctx.scale(SCALE, SCALE);
  ctx.translate(0, -sliceTopPx / SCALE);

  // Outer card background & border
  ctx.save();
  ctx.shadowColor = palette.isDark ? 'rgba(0,0,0,0.45)' : 'rgba(15,23,42,0.08)';
  ctx.shadowBlur = 18;
  ctx.shadowOffsetY = 6;
  fillRoundRect(ctx, layout.cardX, layout.cardTopY, layout.cardW, layout.cardH, 16);
  ctx.fillStyle = palette.cardBg;
  ctx.fill();
  ctx.restore();

  fillRoundRect(ctx, layout.cardX, layout.cardTopY, layout.cardW, layout.cardH, 16);
  ctx.strokeStyle = palette.cardBorder;
  ctx.lineWidth = 1;
  ctx.stroke();

  // Footer tinted band if enabled
  if (layout.footerH > 0) {
    ctx.save();
    fillRoundRect(ctx, layout.cardX, layout.cardTopY, layout.cardW, layout.cardH, 16);
    ctx.clip();
    ctx.fillStyle = palette.footerBg;
    ctx.fillRect(layout.cardX, layout.footerTopY, layout.cardW, layout.footerH + 4);
    ctx.restore();
  }

  // Draw only operations intersecting this slice
  const minLogY = sliceTopPx / SCALE - 32;
  const maxLogY = sliceBottomPx / SCALE + 32;
  for (const op of layout.ops) {
    if (op.yBottom < minLogY || op.yTop > maxLogY) continue;
    op.draw(ctx);
  }
  ctx.restore();

  // Subtle page badge for multi-page exports
  if (pageCount > 1) {
    ctx.save();
    ctx.scale(SCALE, SCALE);
    const label = '第 ' + pageNum + ' / ' + pageCount + ' 页';
    ctx.font = '600 10px ' + FONT_SANS;
    const lw = ctx.measureText(label).width + 14;
    const lh = 18;
    const px = LOGICAL_W - 28 - lw;
    const py = sliceH / SCALE - 24;
    fillRoundRect(ctx, px, py, lw, lh, 9);
    ctx.fillStyle = palette.isDark ? 'rgba(15,23,42,0.82)' : 'rgba(15,23,42,0.68)';
    ctx.fill();
    ctx.fillStyle = '#FFFFFF';
    ctx.textBaseline = 'middle';
    ctx.fillText(label, px + 7, py + lh / 2);
    ctx.restore();
  }
}

function canvasToPngBlob(canvas) {
  return new Promise((resolve, reject) => {
    canvas.toBlob(blob => {
      if (blob) resolve(blob);
      else reject(new Error('生成 PNG 图片失败'));
    }, 'image/png');
  });
}

export async function renderShareCardPages(payload, options) {
  const palette = options.theme === 'dark' ? DARK_PALETTE : LIGHT_PALETTE;
  const measureCanvas = document.createElement('canvas');
  measureCanvas.width = 4;
  measureCanvas.height = 4;
  const mctx = measureCanvas.getContext('2d');
  if (!mctx) throw new Error('浏览器不支持 Canvas 2D');

  let layout;
  try {
    layout = buildCardLayout(mctx, payload, options, palette);
  } finally {
    measureCanvas.width = 0;
    measureCanvas.height = 0;
  }
  const totalHeightPx = Math.round(layout.totalLogicalH * SCALE);
  const { slices, truncated } = computePageSlicesPx(totalHeightPx, layout.safeCuts);

  const pages = [];
  const pageCanvas = document.createElement('canvas');
  try {
    for (let i = 0; i < slices.length; i++) {
      const [topPx, bottomPx] = slices[i];
      drawFullCardIntoCanvas(pageCanvas, layout, palette, topPx, bottomPx, i + 1, slices.length);
      const blob = await canvasToPngBlob(pageCanvas);
      pages.push({
        index: i,
        width: CARD_WIDTH_PX,
        height: bottomPx - topPx,
        blob
      });
    }
  } finally {
    pageCanvas.width = 0;
    pageCanvas.height = 0;
  }

  return {
    width: CARD_WIDTH_PX,
    totalHeightPx,
    pages,
    truncated,
    maxPages: MAX_PAGES
  };
}

export function formatShareMarkdownText(payload, options) {
  const lines = [];
  if (options.showHeader !== false && options.showTitle && payload.sessionTitle) {
    lines.push('# ' + payload.sessionTitle);
    const meta = [providerLabel(payload.provider), payload.timestampLabel].filter(Boolean).join(' · ');
    if (meta) lines.push('> ' + meta);
    lines.push('');
  }
  if (payload.mode === 'session' && Array.isArray(payload.turns)) {
    for (const t of payload.turns) {
      if (t.role === 'user') {
        lines.push('### 提问' + (t.clock ? ('（' + t.clock + '）') : ''));
        lines.push(t.content.trim());
        lines.push('');
      } else {
        lines.push('### 回复' + (t.model ? (' · ' + t.model) : '') + (t.clock ? ('（' + t.clock + '）') : ''));
        lines.push(t.content.trim());
        lines.push('');
      }
    }
  } else {
    if (options.includeQuestion && payload.questionText) {
      lines.push('> **提问**：' + payload.questionText.trim().replace(/\n/g, '\n> '));
      lines.push('');
    }
    lines.push((payload.answerMarkdown || '').trim());
  }
  if (options.showFooter) {
    lines.push('');
    lines.push('---');
    lines.push('Generated by iFlyTerm · ' + OFFICIAL_WEBSITE_URL);
  }
  return lines.join('\n').trim() + '\n';
}

function downloadBlob(blob, filename) {
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => { try { URL.revokeObjectURL(url); } catch {} }, 4000);
}

function safeFileSlug(title) {
  const base = String(title || 'iflyterm-share')
    .replace(/[\\/:*?"<>|\r\n]+/g, ' ')
    .trim()
    .slice(0, 32)
    .replace(/\s+/g, '-');
  const d = new Date();
  const stamp = String(d.getFullYear())
    + String(d.getMonth() + 1).padStart(2, '0')
    + String(d.getDate()).padStart(2, '0')
    + '-'
    + String(d.getHours()).padStart(2, '0')
    + String(d.getMinutes()).padStart(2, '0');
  return (base || 'iflyterm-share') + '-' + stamp;
}

// Share Studio Modal Controller
export function openShareModal({
  rootEl,
  mode = 'single', // 'single' | 'session'
  singlePayload = null,
  sessionPayload = null,
  onCopyText,
  onToast
}) {
  const notify = msg => onToast && onToast(msg);
  const defaultTheme = (() => {
    const saved = readLS(LS_SHARE_THEME, '');
    if (saved === 'light' || saved === 'dark') return saved;
    return document.documentElement.getAttribute('data-theme') === 'dark' ? 'dark' : 'light';
  })();

  const isSessionMode = mode === 'session';
  const sessionTurns = isSessionMode
    ? (sessionPayload && Array.isArray(sessionPayload.turns) ? sessionPayload.turns.map(t => ({ ...t, selected: true })) : [])
    : [];
  const baseSingle = singlePayload || { answerMarkdown: '', questionText: '', sessionTitle: '', provider: '', timestampLabel: '' };
  const digest = isSessionMode ? null : buildDigestMarkdown(baseSingle.answerMarkdown);

  const state = {
    theme: defaultTheme,
    includeQuestion: !isSessionMode && !!baseSingle.questionText && readLS(LS_SHARE_QUESTION, '1') !== '0',
    showHeader: readLS(LS_SHARE_HEADER, '1') !== '0',
    showTitle: readLS(LS_SHARE_TITLE, '1') !== '0',
    showFooter: readLS(LS_SHARE_FOOTER, '1') !== '0',
    contentMode: 'full', // 'full' | 'digest' | 'custom'
    customMarkdown: baseSingle.answerMarkdown || '',
    customQuestion: baseSingle.questionText || '',
    turns: sessionTurns,
    activePageIdx: 0,
    zoomActual: false,
    renderGen: 0,
    lastResult: null,
    previewUrls: [],
    redactedApplied: false
  };

  let customEditTimer = null;
  const prevFocusEl = document.activeElement;
  let shareTrapHandler = null;

  const getShareFocusables = container => {
    if (!container) return [];
    const sel = 'button:not([disabled]), [href], input:not([disabled]):not([type="hidden"]), textarea:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])';
    return Array.from(container.querySelectorAll(sel)).filter(el => el.offsetParent !== null && !el.closest('.hidden'));
  };

  const revokePreviewUrls = () => {
    for (const u of state.previewUrls) {
      try { URL.revokeObjectURL(u); } catch {}
    }
    state.previewUrls = [];
  };

  const close = () => {
    if (customEditTimer) { clearTimeout(customEditTimer); customEditTimer = null; }
    if (shareTrapHandler) {
      rootEl.removeEventListener('keydown', shareTrapHandler);
      shareTrapHandler = null;
    }
    state.renderGen++;
    revokePreviewUrls();
    rootEl.classList.add('hidden');
    rootEl.innerHTML = '';
    if (rootEl._shareClose === close) rootEl._shareClose = null;
    if (prevFocusEl && prevFocusEl.isConnected && typeof prevFocusEl.focus === 'function') {
      try { prevFocusEl.focus(); } catch {}
    }
  };

  const resolveActivePayload = () => {
    if (isSessionMode) {
      const picked = state.turns.filter(t => t.selected);
      return {
        mode: 'session',
        turns: picked,
        sessionTitle: (sessionPayload && sessionPayload.sessionTitle) || '',
        provider: (sessionPayload && sessionPayload.provider) || '',
        timestampLabel: (sessionPayload && sessionPayload.timestampLabel) || ''
      };
    }
    let answerMd = baseSingle.answerMarkdown || '';
    let digestNote = '';
    if (state.contentMode === 'digest' && digest && digest.wasCompacted) {
      answerMd = digest.markdown;
      digestNote = '精简要点 · 原文 ' + digest.originalChars + ' 字 → ' + digest.digestChars + ' 字';
    } else if (state.contentMode === 'custom') {
      answerMd = state.customMarkdown;
    }
    return {
      mode: 'single',
      answerMarkdown: answerMd,
      questionText: state.contentMode === 'custom' ? state.customQuestion : (baseSingle.questionText || ''),
      sessionTitle: baseSingle.sessionTitle || '',
      provider: baseSingle.provider || '',
      timestampLabel: baseSingle.timestampLabel || '',
      digestNote
    };
  };

  const activeTextForSecretScan = payload => {
    if (payload.mode === 'session') {
      return (payload.turns || []).map(t => t.content).join('\n');
    }
    return (state.includeQuestion ? (payload.questionText + '\n') : '') + (payload.answerMarkdown || '');
  };

  const modalTitle = isSessionMode ? '分享 / 导出当前会话' : '分享消息卡片';
  const modalSub = isSessionMode
    ? '勾选轮次生成多轮高清长图或导出 Markdown 文档'
    : '生成 1080px 高清长图（带官网二维码），支持直接粘贴到飞书/微信';

  rootEl.innerHTML = '<div class="modal-card share-modal-card" role="dialog" aria-modal="true" aria-labelledby="shareModalTitle" tabindex="-1">'
    + '<div class="modal-head share-modal-head">'
    + '<div><div id="shareModalTitle" style="font-size:15px;font-weight:700">' + escapeHtml(modalTitle) + '</div>'
    + '<div style="font-size:11.5px;color:var(--text-muted);font-weight:400;margin-top:2px">' + escapeHtml(modalSub) + '</div></div>'
    + '<button type="button" class="icon-btn" id="btnShareClose" title="关闭" aria-label="关闭分享弹窗">×</button>'
    + '</div>'
    + '<div class="share-studio-body">'
    + '<div class="share-preview-pane">'
    + '<div class="share-preview-toolbar">'
    + '<span class="share-meta-pill" id="shareMetaPill">正在生成高清预览...</span>'
    + '<div style="display:flex;align-items:center;gap:6px">'
    + '<div class="share-page-nav hidden" id="sharePageNav">'
    + '<button type="button" class="mini-btn" id="btnSharePrevPage">‹</button>'
    + '<span id="sharePageLabel" style="font-size:11.5px;color:var(--text-secondary)">1/1</span>'
    + '<button type="button" class="mini-btn" id="btnShareNextPage">›</button>'
    + '</div>'
    + '<button type="button" class="mini-btn" id="btnShareZoom" title="切换预览缩放">适应宽度</button>'
    + '</div></div>'
    + '<div class="share-preview-stage" id="sharePreviewStage">'
    + '<div class="empty-hint">正在渲染高清卡片...</div>'
    + '</div></div>'
    + '<div class="share-controls-pane">'
    + '<div class="share-secret-banner hidden" id="shareSecretBanner">'
    + '<span>⚠ 检测到可能含密钥/Token，建议先脱敏再分享</span>'
    + '<button type="button" class="mini-btn share-redact-btn" id="btnShareRedact">一键脱敏</button>'
    + '</div>'
    + (isSessionMode
      ? '<div class="share-ctrl-group">'
        + '<div class="share-ctrl-head"><span class="share-ctrl-label">选择要分享的对话轮次 (<span id="shareTurnCount">0</span>)</span>'
        + '<div class="share-turn-quick">'
        + '<button type="button" class="mini-btn" data-turn-act="all">全选</button>'
        + '<button type="button" class="mini-btn" data-turn-act="recent3">最近3轮</button>'
        + '<button type="button" class="mini-btn" data-turn-act="ai-only">仅AI</button>'
        + '</div></div>'
        + '<div class="share-turn-list" id="shareTurnList"></div>'
        + '</div>'
      : '<div class="share-ctrl-group">'
        + '<div class="share-ctrl-label">内容模式</div>'
        + '<div class="chip-row" id="shareContentModeRow">'
        + '<button type="button" class="chip-btn active" data-cmode="full">全文</button>'
        + (digest && digest.wasCompacted ? '<button type="button" class="chip-btn" data-cmode="digest">精简要点</button>' : '')
        + '<button type="button" class="chip-btn" data-cmode="custom">自定义节选</button>'
        + '</div>'
        + '<div class="share-custom-wrap hidden" id="shareCustomWrap">'
        + '<textarea class="share-custom-input" id="shareCustomInput" rows="7" placeholder="自由删减或编辑要分享的 Markdown 内容..."></textarea>'
        + '</div></div>')
    + '<div class="share-ctrl-group">'
    + '<div class="share-ctrl-label">卡片风格</div>'
    + '<div class="chip-row" id="shareThemeRow">'
    + '<button type="button" class="chip-btn' + (state.theme === 'light' ? ' active' : '') + '" data-stheme="light">浅色卡片</button>'
    + '<button type="button" class="chip-btn' + (state.theme === 'dark' ? ' active' : '') + '" data-stheme="dark">深色卡片</button>'
    + '</div></div>'
    + '<div class="share-ctrl-group">'
    + '<div class="share-ctrl-label">显示元素</div>'
    + '<div class="share-toggle-list">'
    + (!isSessionMode && baseSingle.questionText
      ? '<label class="share-toggle-row"><input type="checkbox" id="chkShareQuestion"' + (state.includeQuestion ? ' checked' : '') + '><span>附带对应用户提问</span></label>'
      : '')
    + '<label class="share-toggle-row"><input type="checkbox" id="chkShareHeader"' + (state.showHeader ? ' checked' : '') + '><span>显示顶部标题栏（品牌 / 标题 / 时间）</span></label>'
    + ((isSessionMode ? (sessionPayload && sessionPayload.sessionTitle) : baseSingle.sessionTitle)
      ? '<label class="share-toggle-row" id="rowShareTitle"' + (state.showHeader ? '' : ' style="opacity:0.45;cursor:not-allowed"') + '><input type="checkbox" id="chkShareTitle"' + (state.showTitle ? ' checked' : '') + (state.showHeader ? '' : ' disabled') + '><span>显示会话标题</span></label>'
      : '')
    + '<label class="share-toggle-row"><input type="checkbox" id="chkShareFooter"' + (state.showFooter ? ' checked' : '') + '><span>显示 iFlyTerm 品牌页脚与官网二维码</span></label>'
    + '</div></div>'
    + '</div></div>'
    + '<div class="modal-foot share-modal-foot">'
    + '<div class="share-foot-left">'
    + '<button type="button" class="btn-secondary" id="btnShareCopyMd">复制 Markdown</button>'
    + '<button type="button" class="btn-secondary" id="btnShareDlMd">导出 .md</button>'
    + '</div>'
    + '<div class="share-foot-right">'
    + ((window.isSecureContext && navigator.clipboard && typeof navigator.clipboard.write === 'function' && typeof window.ClipboardItem === 'function')
      ? ('<button type="button" class="btn-secondary" id="btnShareDlPng">下载 PNG</button>'
        + '<button type="button" class="btn-primary" id="btnShareCopyImg">复制图片</button>')
      : ('<button type="button" class="btn-secondary" id="btnShareCopyImg" title="当前非 HTTPS 环境不支持直接写入剪贴板图片，请使用「下载 PNG」">复制图片（需 HTTPS/本机）</button>'
        + '<button type="button" class="btn-primary" id="btnShareDlPng">下载 PNG</button>'))
    + '</div></div></div>';

  rootEl.classList.remove('hidden');
  rootEl._shareClose = close;

  const shareDialog = rootEl.querySelector('.share-modal-card') || rootEl;
  shareTrapHandler = e => {
    if (e.key !== 'Tab') return;
    const focusables = getShareFocusables(shareDialog);
    if (!focusables.length) {
      e.preventDefault();
      shareDialog.focus();
      return;
    }
    const first = focusables[0];
    const last = focusables[focusables.length - 1];
    if (e.shiftKey && (document.activeElement === first || !shareDialog.contains(document.activeElement))) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && (document.activeElement === last || !shareDialog.contains(document.activeElement))) {
      e.preventDefault();
      first.focus();
    }
  };
  rootEl.addEventListener('keydown', shareTrapHandler);
  const initFocusables = getShareFocusables(shareDialog);
  if (initFocusables.length) initFocusables[0].focus();
  else shareDialog.focus();

  const $m = id => rootEl.querySelector('#' + id);
  const previewStage = $m('sharePreviewStage');
  const metaPill = $m('shareMetaPill');
  const pageNav = $m('sharePageNav');
  const pageLabel = $m('sharePageLabel');
  const btnPrevPage = $m('btnSharePrevPage');
  const btnNextPage = $m('btnShareNextPage');
  const btnZoom = $m('btnShareZoom');
  const secretBanner = $m('shareSecretBanner');
  const btnRedact = $m('btnShareRedact');
  const btnCopyImg = $m('btnShareCopyImg');
  const btnDlPng = $m('btnShareDlPng');
  const btnCopyMd = $m('btnShareCopyMd');
  const btnDlMd = $m('btnShareDlMd');
  const downloadedPageSet = new Set();
  const pageDlBar = document.createElement('div');
  pageDlBar.id = 'sharePageDlBar';
  pageDlBar.className = 'share-page-dl-bar hidden';
  if (previewStage && previewStage.parentElement) {
    previewStage.parentElement.insertBefore(pageDlBar, previewStage);
  }

  const renderTurnList = () => {
    if (!isSessionMode) return;
    const listEl = $m('shareTurnList');
    const cntEl = $m('shareTurnCount');
    const selectedCnt = state.turns.filter(t => t.selected).length;
    if (cntEl) cntEl.textContent = selectedCnt + '/' + state.turns.length;
    if (!listEl) return;
    if (!state.turns.length) {
      listEl.innerHTML = '<div class="empty-hint" style="padding:12px">当前会话暂无可分享文本消息</div>';
      return;
    }
    listEl.innerHTML = state.turns.map((t, idx) => {
      const preview = String(t.content || '').replace(/\s+/g, ' ').trim().slice(0, 68);
      return '<label class="share-turn-item">'
        + '<input type="checkbox" data-turn-idx="' + idx + '"' + (t.selected ? ' checked' : '') + '>'
        + '<span class="share-turn-role ' + (t.role === 'user' ? 'user' : 'assistant') + '">' + (t.role === 'user' ? '问' : '答') + '</span>'
        + '<span class="share-turn-txt">' + escapeHtml(preview || '（空消息）') + '</span>'
        + '</label>';
    }).join('');
    listEl.querySelectorAll('input[data-turn-idx]').forEach(chk => {
      chk.onchange = () => {
        const idx = Number(chk.dataset.turnIdx);
        if (state.turns[idx]) {
          state.turns[idx].selected = chk.checked;
          if (cntEl) cntEl.textContent = state.turns.filter(t => t.selected).length + '/' + state.turns.length;
          scheduleRender();
        }
      };
    });
  };

  const renderPageDlBar = () => {
    const res = state.lastResult;
    if (!res || res.pages.length <= 1) {
      pageDlBar.classList.add('hidden');
      pageDlBar.innerHTML = '';
      btnDlPng.textContent = '下载 PNG';
      return;
    }
    btnDlPng.textContent = '下载第 ' + (state.activePageIdx + 1) + '/' + res.pages.length + ' 页 PNG';
    pageDlBar.classList.remove('hidden');
    pageDlBar.innerHTML = '<span class="share-page-dl-hint">共 ' + res.pages.length + ' 页，逐页点击下载防拦截：</span>'
      + '<div class="share-page-dl-chips">'
      + res.pages.map((_, idx) => {
        const done = downloadedPageSet.has(idx);
        const active = idx === state.activePageIdx;
        return '<button type="button" class="mini-btn share-page-dl-chip' + (active ? ' active' : '') + (done ? ' done' : '') + '" data-dl-page="' + idx + '">'
          + '第 ' + (idx + 1) + ' 页 ' + (done ? '✓' : '↓') + '</button>';
      }).join('')
      + '</div>';
    pageDlBar.querySelectorAll('[data-dl-page]').forEach(btn => {
      btn.onclick = () => {
        const idx = Number(btn.dataset.dlPage);
        const curRes = state.lastResult;
        if (!curRes || !curRes.pages[idx]) return;
        const payload = resolveActivePayload();
        const slug = safeFileSlug((state.showHeader && state.showTitle) ? payload.sessionTitle : '');
        state.activePageIdx = idx;
        downloadBlob(curRes.pages[idx].blob, slug + '-p' + (idx + 1) + '.png');
        downloadedPageSet.add(idx);
        renderPreviewImage();
        notify('已开始下载第 ' + (idx + 1) + '/' + curRes.pages.length + ' 页高清 PNG');
      };
    });
  };

  const renderPreviewImage = () => {
    const res = state.lastResult;
    if (!res || !res.pages.length) return;
    if (state.activePageIdx >= res.pages.length) state.activePageIdx = 0;
    const url = state.previewUrls[state.activePageIdx];
    const page = res.pages[state.activePageIdx];
    previewStage.innerHTML = '<img class="share-preview-img' + (state.zoomActual ? ' actual' : '') + '" src="' + escapeHtml(url) + '" alt="分享卡片预览">';
    if (res.pages.length > 1) {
      pageNav.classList.remove('hidden');
      pageLabel.textContent = (state.activePageIdx + 1) + '/' + res.pages.length;
      btnPrevPage.disabled = state.activePageIdx <= 0;
      btnNextPage.disabled = state.activePageIdx >= res.pages.length - 1;
    } else {
      pageNav.classList.add('hidden');
    }
    renderPageDlBar();
    const pageSummary = res.pages.length > 1
      ? (res.width + '×' + page.height + ' · 共 ' + res.pages.length + ' 页' + (res.truncated ? '（超长已截断至前 ' + res.maxPages + ' 页）' : ''))
      : (res.width + '×' + page.height + ' px');
    metaPill.textContent = pageSummary;
    metaPill.classList.toggle('warn', !!res.truncated);
  };

  const scheduleRender = async () => {
    const gen = ++state.renderGen;
    const payload = resolveActivePayload();
    const hasSecret = detectSensitiveSecrets(activeTextForSecretScan(payload));
    secretBanner.classList.toggle('hidden', !hasSecret);

    const hasContent = payload.mode === 'session'
      ? (payload.turns && payload.turns.length > 0)
      : !!(payload.answerMarkdown && payload.answerMarkdown.trim());

    btnCopyImg.disabled = !hasContent;
    btnDlPng.disabled = !hasContent;
    btnCopyMd.disabled = !hasContent;
    btnDlMd.disabled = !hasContent;

    if (!hasContent) {
      revokePreviewUrls();
      state.lastResult = null;
      downloadedPageSet.clear();
      pageNav.classList.add('hidden');
      pageDlBar.classList.add('hidden');
      pageDlBar.innerHTML = '';
      btnDlPng.textContent = '下载 PNG';
      metaPill.textContent = '暂无内容';
      metaPill.classList.remove('warn');
      previewStage.innerHTML = '<div class="empty-hint">' + (isSessionMode ? '请至少勾选 1 条对话轮次' : '请输入或保留要分享的正文内容') + '</div>';
      return;
    }

    metaPill.textContent = '正在渲染高清卡片...';
    try {
      const res = await renderShareCardPages(payload, {
        theme: state.theme,
        includeQuestion: state.includeQuestion,
        showHeader: state.showHeader,
        showTitle: state.showTitle,
        showFooter: state.showFooter,
        digestNote: payload.digestNote || ''
      });
      if (gen !== state.renderGen) return;
      revokePreviewUrls();
      downloadedPageSet.clear();
      state.lastResult = res;
      state.previewUrls = res.pages.map(p => URL.createObjectURL(p.blob));
      if (state.activePageIdx >= res.pages.length) state.activePageIdx = 0;
      renderPreviewImage();
    } catch (e) {
      if (gen !== state.renderGen) return;
      metaPill.textContent = '渲染失败';
      previewStage.innerHTML = '<div class="empty-hint">预览渲染失败：' + escapeHtml((e && e.message) || String(e || '未知错误')) + '</div>';
    }
  };

  // Wire controls
  $m('btnShareClose').onclick = close;
  btnZoom.onclick = () => {
    state.zoomActual = !state.zoomActual;
    btnZoom.textContent = state.zoomActual ? '1:1 原尺寸' : '适应宽度';
    renderPreviewImage();
  };
  btnPrevPage.onclick = () => {
    if (state.activePageIdx > 0) {
      state.activePageIdx--;
      renderPreviewImage();
    }
  };
  btnNextPage.onclick = () => {
    if (state.lastResult && state.activePageIdx < state.lastResult.pages.length - 1) {
      state.activePageIdx++;
      renderPreviewImage();
    }
  };

  // One-click redaction
  btnRedact.onclick = () => {
    if (isSessionMode) {
      for (const t of state.turns) {
        t.content = redactSensitiveText(t.content);
      }
      renderTurnList();
    } else {
      const curPayload = resolveActivePayload();
      state.customMarkdown = redactSensitiveText(curPayload.answerMarkdown);
      state.customQuestion = redactSensitiveText(curPayload.questionText);
      state.contentMode = 'custom';
      const cmRow = $m('shareContentModeRow');
      if (cmRow) {
        cmRow.querySelectorAll('[data-cmode]').forEach(b => b.classList.toggle('active', b.dataset.cmode === 'custom'));
      }
      const cWrap = $m('shareCustomWrap');
      const cInp = $m('shareCustomInput');
      if (cWrap) cWrap.classList.remove('hidden');
      if (cInp) cInp.value = state.customMarkdown;
    }
    state.redactedApplied = true;
    notify('已自动脱敏检测到的密钥/Token，请核对预览');
    scheduleRender();
  };

  // Single-mode content tabs & custom editor
  const cmRow = $m('shareContentModeRow');
  if (cmRow) {
    const cWrap = $m('shareCustomWrap');
    const cInp = $m('shareCustomInput');
    if (cInp) {
      cInp.value = state.customMarkdown;
      cInp.oninput = () => {
        state.customMarkdown = cInp.value;
        if (customEditTimer) clearTimeout(customEditTimer);
        customEditTimer = setTimeout(() => {
          customEditTimer = null;
          scheduleRender();
        }, 250);
      };
    }
    cmRow.querySelectorAll('[data-cmode]').forEach(btn => {
      btn.onclick = () => {
        state.contentMode = btn.dataset.cmode;
        cmRow.querySelectorAll('[data-cmode]').forEach(b => b.classList.toggle('active', b === btn));
        if (cWrap) cWrap.classList.toggle('hidden', state.contentMode !== 'custom');
        if (state.contentMode === 'custom' && cInp && !cInp.value) {
          cInp.value = state.customMarkdown;
        }
        state.activePageIdx = 0;
        scheduleRender();
      };
    });
  }

  // Session-mode quick selection chips
  rootEl.querySelectorAll('[data-turn-act]').forEach(btn => {
    btn.onclick = () => {
      const act = btn.dataset.turnAct;
      if (act === 'all') {
        state.turns.forEach(t => { t.selected = true; });
      } else if (act === 'ai-only') {
        state.turns.forEach(t => { t.selected = t.role !== 'user'; });
      } else if (act === 'recent3') {
        // Pick last 3 user turns (and their following assistant replies)
        let userSeen = 0;
        let startIdx = 0;
        for (let i = state.turns.length - 1; i >= 0; i--) {
          if (state.turns[i].role === 'user') {
            userSeen++;
            if (userSeen === 3) {
              startIdx = i;
              break;
            }
          }
        }
        state.turns.forEach((t, idx) => { t.selected = idx >= startIdx; });
      }
      state.activePageIdx = 0;
      renderTurnList();
      scheduleRender();
    };
  });

  // Theme chips
  const themeRow = $m('shareThemeRow');
  if (themeRow) {
    themeRow.querySelectorAll('[data-stheme]').forEach(btn => {
      btn.onclick = () => {
        state.theme = btn.dataset.stheme;
        writeLS(LS_SHARE_THEME, state.theme);
        themeRow.querySelectorAll('[data-stheme]').forEach(b => b.classList.toggle('active', b === btn));
        scheduleRender();
      };
    });
  }

  // Element checkboxes
  const chkQ = $m('chkShareQuestion');
  if (chkQ) {
    chkQ.onchange = () => {
      state.includeQuestion = chkQ.checked;
      writeLS(LS_SHARE_QUESTION, chkQ.checked ? '1' : '0');
      scheduleRender();
    };
  }
  const chkH = $m('chkShareHeader');
  const chkT = $m('chkShareTitle');
  const rowT = $m('rowShareTitle');
  if (chkH) {
    chkH.onchange = () => {
      state.showHeader = chkH.checked;
      writeLS(LS_SHARE_HEADER, chkH.checked ? '1' : '0');
      if (chkT) chkT.disabled = !state.showHeader;
      if (rowT) {
        rowT.style.opacity = state.showHeader ? '' : '0.45';
        rowT.style.cursor = state.showHeader ? '' : 'not-allowed';
      }
      scheduleRender();
    };
  }
  if (chkT) {
    chkT.onchange = () => {
      state.showTitle = chkT.checked;
      writeLS(LS_SHARE_TITLE, chkT.checked ? '1' : '0');
      scheduleRender();
    };
  }
  const chkF = $m('chkShareFooter');
  if (chkF) {
    chkF.onchange = () => {
      state.showFooter = chkF.checked;
      writeLS(LS_SHARE_FOOTER, chkF.checked ? '1' : '0');
      scheduleRender();
    };
  }

  // Actions
  btnCopyImg.onclick = async () => {
    const res = state.lastResult;
    if (!res || !res.pages.length) return;
    const page = res.pages[state.activePageIdx] || res.pages[0];
    try {
      if (navigator.clipboard && typeof navigator.clipboard.write === 'function' && typeof window.ClipboardItem === 'function') {
        await navigator.clipboard.write([new window.ClipboardItem({ 'image/png': page.blob })]);
        notify(res.pages.length > 1
          ? ('已复制第 ' + (state.activePageIdx + 1) + ' 页 PNG 到剪贴板（可直接 Ctrl+V 粘贴）')
          : '已复制高清 PNG 到剪贴板（可直接 Ctrl+V 粘贴到飞书/微信）');
      } else {
        notify('当前浏览器或非 HTTPS 环境不支持直接复制图片，请点击「下载 PNG」');
      }
    } catch {
      notify('复制图片被浏览器限制（非 HTTPS 局域网常见），请点击「下载 PNG」');
    }
  };

  btnDlPng.onclick = () => {
    const res = state.lastResult;
    if (!res || !res.pages.length) return;
    const payload = resolveActivePayload();
    const slug = safeFileSlug((state.showHeader && state.showTitle) ? payload.sessionTitle : '');
    if (res.pages.length === 1) {
      downloadBlob(res.pages[0].blob, slug + '.png');
      notify('已开始下载高清 PNG');
    } else {
      const idx = Math.max(0, Math.min(res.pages.length - 1, state.activePageIdx));
      downloadBlob(res.pages[idx].blob, slug + '-p' + (idx + 1) + '.png');
      downloadedPageSet.add(idx);
      renderPageDlBar();
      const remaining = res.pages.length - downloadedPageSet.size;
      notify(remaining > 0
        ? ('已开始下载第 ' + (idx + 1) + '/' + res.pages.length + ' 页（其余 ' + remaining + ' 页可点上方页码逐页下载）')
        : ('已全部下载共 ' + res.pages.length + ' 页高清 PNG'));
    }
  };

  btnCopyMd.onclick = () => {
    const payload = resolveActivePayload();
    const md = formatShareMarkdownText(payload, state);
    if (onCopyText) onCopyText(md, '已复制 Markdown 文本');
  };

  btnDlMd.onclick = () => {
    const payload = resolveActivePayload();
    const md = formatShareMarkdownText(payload, state);
    const slug = safeFileSlug((state.showHeader && state.showTitle) ? payload.sessionTitle : '');
    downloadBlob(new Blob([md], { type: 'text/markdown; charset=utf-8' }), slug + '.md');
    notify('已导出 Markdown 文件');
  };

  renderTurnList();
  scheduleRender();
}
