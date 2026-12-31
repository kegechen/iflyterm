// High-resolution PNG Share Card Studio & Multi-turn Session Export for iFlyTerm Web Chat.
// Zero external dependencies, strict CSP compliant (Canvas 2D + embedded ISO/IEC 18004 QR matrix).

import {
  escapeHtml,
  renderMarkdown,
  renderInline,
  parsePipeRow,
  isTableSeparatorLine
} from './markdown.js';
import {
  isSequenceDiagramBlock,
  parseSequenceDiagram,
  layoutSequenceDiagram,
  renderSequenceDiagramSvg,
  computeShareLayout,
  drawSequenceDiagramToCanvas
} from './sequence_diagram.js';

export const OFFICIAL_WEBSITE_URL = 'https://term.ifly.qzz.io/';
const OFFICIAL_WEBSITE_DISPLAY = 'term.ifly.qzz.io';

const LS_SHARE_THEME = 'ifly_share_theme';
const LS_SHARE_QUESTION = 'ifly_share_include_question';
const LS_SHARE_HEADER = 'ifly_share_show_header';
const LS_SHARE_TITLE = 'ifly_share_show_title';
const LS_SHARE_FOOTER = 'ifly_share_show_footer';
const LS_SHARE_SPLIT = 'ifly_share_split_preview';

const CARD_WIDTH_PX = 1080;
const SCALE = 2; // 540 logical units -> 1080px crisp 2x export (aligned with Android UNIT_PX = 2.0)
const LOGICAL_W = CARD_WIDTH_PX / SCALE; // 540
const MAX_SINGLE_HEIGHT_PX = 7600;
const PAGE_SLICE_HEIGHT_PX = 6200;
const MAX_PAGES = 6;
const MAX_QUESTION_CHARS = 500;
const MAX_CODE_CHARS = 6000; // Applied ONLY during Canvas painting; Markdown copy/export is never truncated.
const LONG_REPLY_CHAR_THRESHOLD = 900;
const LONG_REPLY_LINE_THRESHOLD = 22;
const DIGEST_TARGET_CHARS = 1150;
const DIGEST_RESERVE_TAIL_CHARS = 280;
const DIGEST_MAX_CODE_LINES = 5;
const DIGEST_MAX_CODE_CHARS = 260;
const DIGEST_MAX_TABLE_ROWS = 4;
const DIGEST_MAX_BULLETS_PER_SECTION = 3;
const SPLIT_RENDER_THROTTLE_MS = 300;
const BLOCK_COLLAPSE_CHARS = 360;
const BLOCK_COLLAPSE_LINES = 10;
const BLOCK_COLLAPSE_CODE_LINES = 12;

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

// 100% aligned with Android MessageShareHelper.kt (includes gho_, AIza, xox[baprs]-).
const REDACT_RULES = [
  { re: /-----BEGIN [^\r\n]*PRIVATE KEY-----[\s\S]*?-----END [^\r\n]*PRIVATE KEY-----/g, rep: '[PRIVATE KEY 已脱敏]' },
  { re: /-----BEGIN [^\r\n]*PRIVATE KEY-----/g, rep: '[PRIVATE KEY 已脱敏]' },
  { re: /(\bBearer\s+)(?!\[已脱敏\])[A-Za-z0-9._~+/=-]{6,}/gi, rep: '$1[已脱敏]' },
  { re: /\bsk-(?!\[已脱敏\])[A-Za-z0-9_-]{8,}/g, rep: 'sk-[已脱敏]' },
  { re: /\bghp_(?!\[已脱敏\])[A-Za-z0-9]{8,}/g, rep: 'ghp_[已脱敏]' },
  { re: /\bgho_(?!\[已脱敏\])[A-Za-z0-9]{8,}/g, rep: 'gho_[已脱敏]' },
  { re: /\bgithub_pat_(?!\[已脱敏\])[A-Za-z0-9_]{8,}/g, rep: 'github_pat_[已脱敏]' },
  { re: /\bAIza(?!\[已脱敏\])[0-9A-Za-z_-]{20,}/g, rep: 'AIza[已脱敏]' },
  { re: /\b(xox[baprs]-)(?!\[已脱敏\])[0-9A-Za-z-]{10,}/g, rep: '$1[已脱敏]' },
  { re: /\bAKIA[0-9A-Z]{16}\b/g, rep: 'AKIA[已脱敏]' },
  { re: /(\b(?:password|passwd|token|api_?key|secret)['"]?\s*[:=]\s*['"]?)(?!(?:(?:sk-|ghp_|gho_|github_pat_|AIza|xox[baprs]-|AKIA)?\[已脱敏\]))[^\s'",;}]{4,}(['"]?)/gi, rep: '$1[已脱敏]$2' }
];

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

export function countSensitiveSecrets(text) {
  let work = String(text || '');
  if (!work) return 0;
  let total = 0;
  for (const rule of REDACT_RULES) {
    rule.re.lastIndex = 0;
    work = work.replace(rule.re, (...args) => {
      total++;
      if (typeof rule.rep === 'string') {
        return rule.rep.replace(/\$(\d)/g, (_m, n) => args[Number(n)] || '');
      }
      return '';
    });
  }
  return total;
}

export function detectSensitiveSecrets(text) {
  return countSensitiveSecrets(text) > 0;
}

export function redactSensitiveText(text) {
  let out = String(text || '');
  if (!out) return out;
  for (const rule of REDACT_RULES) {
    rule.re.lastIndex = 0;
    out = out.replace(rule.re, rule.rep);
  }
  return out;
}

export function isLongReply(md) {
  const s = String(md || '').trim();
  if (!s) return false;
  if (s.length >= LONG_REPLY_CHAR_THRESHOLD) return true;
  return s.split('\n').length >= LONG_REPLY_LINE_THRESHOLD;
}

// --- Unified 7-type Markdown Block Parser & Lossless Serializer (§3.1) ---

const HR_LINE_RE = /^\s*([-*_])(?:\s*\1){2,}\s*$/;
const SETEXT_EQ_RE = /^\s*={2,}\s*$/;
const SETEXT_DASH_RE = /^\s*-{2,}\s*$/;

function measureIndentCols(rawIndent) {
  let cols = 0;
  for (let i = 0; i < rawIndent.length; i++) {
    const ch = rawIndent[i];
    if (ch === ' ') cols++;
    else if (ch === '\t') cols += 4 - (cols % 4);
  }
  return cols;
}

function matchFenceOpen(line) {
  const m = /^\s*(`{3,}|~{3,})([^\n]*)$/.exec(line);
  if (!m) return null;
  const fenceChar = m[1][0];
  const fenceLen = m[1].length;
  const info = m[2] || '';
  // CommonMark: backtick fence info strings cannot contain backticks.
  if (fenceChar === '`' && info.includes('`')) return null;
  const lang = info.trim().split(/\s+/)[0] || '';
  return { fenceChar, fenceLen, lang, info: info.trim() };
}

function isFenceClose(line, fenceChar, fenceLen) {
  const trimmed = line.trim();
  if (trimmed.length < fenceLen) return false;
  for (let i = 0; i < trimmed.length; i++) {
    if (trimmed[i] !== fenceChar) return false;
  }
  return true;
}

function parseListLine(line) {
  if (!line || HR_LINE_RE.test(line)) return null;
  const m = /^([ \t]*)([-*+]|\d{1,9}[.)])\s+(.*)$/.exec(line);
  if (!m) return null;
  const rawIndent = m[1] || '';
  const indentCols = measureIndentCols(rawIndent);
  const indent = Math.min(3, Math.floor(indentCols / 2));
  const marker = m[2];
  const ordered = /^\d/.test(marker);
  let text = m[3];
  let taskState = null;
  if (!ordered) {
    if (/^\[x\]\s+/i.test(text)) {
      taskState = 'checked';
      text = text.replace(/^\[x\]\s+/i, '');
    } else if (/^\[\s\]\s+/.test(text)) {
      taskState = 'unchecked';
      text = text.replace(/^\[\s\]\s+/, '');
    }
  }
  return { rawIndent, indentCols, indent, ordered, marker, taskState, text };
}

function parseTableAlignments(sepLine, colCount) {
  const cells = parsePipeRow(sepLine);
  const out = [];
  for (let i = 0; i < colCount; i++) {
    const c = (cells[i] || '').trim();
    if (c.startsWith(':') && c.endsWith(':')) out.push('center');
    else if (c.startsWith(':')) out.push('left');
    else if (c.endsWith(':')) out.push('right');
    else out.push('none');
  }
  return out;
}

function alignmentCellStr(align) {
  if (align === 'center') return ':---:';
  if (align === 'left') return ':---';
  if (align === 'right') return '---:';
  return '---';
}

function hasMatchingBackticksInCell(str, fromIdx, runLen) {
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

function escapeTableCellPipe(cell) {
  const s = String(cell == null ? '' : cell);
  let out = '';
  let i = 0;
  let tickFence = 0;
  while (i < s.length) {
    const ch = s[i];
    if (ch === '`') {
      let run = 1;
      while (i + run < s.length && s[i + run] === '`') run++;
      if (tickFence === 0) {
        if (hasMatchingBackticksInCell(s, i + run, run)) tickFence = run;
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

function rebuildTableMarkdown(headers, alignments, rows) {
  const colCount = Math.max(headers.length, ...rows.map(r => r.length), 1);
  const pad = arr => {
    const out = arr.slice(0, colCount).map(escapeTableCellPipe);
    while (out.length < colCount) out.push('');
    return '| ' + out.join(' | ') + ' |';
  };
  const sep = [];
  for (let i = 0; i < colCount; i++) {
    sep.push(alignmentCellStr((alignments && alignments[i]) || 'none'));
  }
  return [pad(headers), '| ' + sep.join(' | ') + ' |', ...rows.map(pad)].join('\n');
}

function formatListItemLine(it) {
  const prefix = (it.rawIndent || '') + it.marker + ' '
    + (it.taskState === 'checked' ? '[x] ' : it.taskState === 'unchecked' ? '[ ] ' : '');
  const parts = String(it.text == null ? '' : it.text).split('\n');
  if (parts.length <= 1) return prefix + (parts[0] || '');
  const contPad = (it.rawIndent || '') + '  ';
  return parts.map((p, idx) => (idx === 0 ? (prefix + p) : (contPad + p))).join('\n');
}

function computeCodeFence(code, preferredChar = '`', preferredLen = 3) {
  const ch = preferredChar === '~' ? '~' : '`';
  let minLen = Math.max(3, Number(preferredLen) || 3);
  const re = ch === '`' ? /`+/g : /~+/g;
  let m;
  const text = String(code == null ? '' : code);
  while ((m = re.exec(text)) !== null) {
    if (m[0].length >= minLen) minLen = m[0].length + 1;
  }
  return { fenceChar: ch, fenceLen: minLen, fence: ch.repeat(minLen) };
}

function isBlockStarter(lines, idx) {
  const cur = lines[idx];
  if (!cur || !cur.trim()) return true;
  if (matchFenceOpen(cur)) return true;
  if (/^\s*#{1,6}\s+/.test(cur)) return true;
  if (HR_LINE_RE.test(cur)) return true;
  if (/^\s*>\s?/.test(cur)) return true;
  if (parseListLine(cur)) return true;
  if (cur.includes('|') && idx + 1 < lines.length && isTableSeparatorLine(lines[idx + 1])) return true;
  return false;
}

export function parseMarkdownBlocks(raw) {
  const src = String(raw == null ? '' : raw).replace(/\r\n/g, '\n').replace(/\r/g, '\n');
  const lines = src.split('\n');
  const blocks = [];
  let i = 0;
  let blockSeq = 0;
  let seenBodyText = false;

  const nextId = () => 'blk-' + (++blockSeq);

  while (i < lines.length) {
    const line = lines[i];
    if (!line.trim()) {
      i++;
      continue;
    }

    // 1. Fenced code block (``` or ~~~, supports 4+ nested fences; NEVER truncates here)
    const fenceOpen = matchFenceOpen(line);
    if (fenceOpen) {
      const startIdx = i;
      const codeLines = [];
      i++;
      let closed = false;
      while (i < lines.length) {
        if (isFenceClose(lines[i], fenceOpen.fenceChar, fenceOpen.fenceLen)) {
          closed = true;
          i++;
          break;
        }
        codeLines.push(lines[i]);
        i++;
      }
      const code = codeLines.join('\n');
      const rawLines = lines.slice(startIdx, i);
      const rawMd = closed
        ? rawLines.join('\n')
        : (rawLines.join('\n') + '\n' + fenceOpen.fenceChar.repeat(fenceOpen.fenceLen));
      blocks.push({
        id: nextId(),
        type: 'code',
        lang: fenceOpen.lang,
        code,
        fenceChar: fenceOpen.fenceChar,
        fenceLen: fenceOpen.fenceLen,
        closed,
        selected: true,
        isKeyPoint: false,
        edited: false,
        rawMarkdown: rawMd,
        beforeRedactRaw: undefined
      });
      continue;
    }

    // 2. ATX Heading
    const hd = /^\s*(#{1,6})\s+(.+?)\s*#*\s*$/.exec(line);
    if (hd) {
      const level = hd[1].length;
      const text = hd[2].trim();
      blocks.push({
        id: nextId(),
        type: 'heading',
        level,
        text,
        selected: true,
        isKeyPoint: true,
        edited: false,
        rawMarkdown: line.trim(),
        beforeRedactRaw: undefined
      });
      i++;
      continue;
    }

    // 3. Standalone Horizontal Rule (not immediately underlining a paragraph)
    if (HR_LINE_RE.test(line)) {
      blocks.push({
        id: nextId(),
        type: 'hr',
        selected: true,
        isKeyPoint: false,
        edited: false,
        rawMarkdown: line.trim() || '---',
        beforeRedactRaw: undefined
      });
      i++;
      continue;
    }

    // 4. GFM Table (reuses unified parsePipeRow & isTableSeparatorLine)
    if (line.includes('|') && i + 1 < lines.length && isTableSeparatorLine(lines[i + 1])) {
      const startIdx = i;
      const headers = parsePipeRow(line);
      const alignments = parseTableAlignments(lines[i + 1], headers.length);
      const rows = [];
      i += 2;
      while (i < lines.length && lines[i].trim() && lines[i].includes('|')) {
        const r = parsePipeRow(lines[i]);
        while (r.length < headers.length) r.push('');
        rows.push(r.slice(0, headers.length));
        i++;
      }
      const rawMd = lines.slice(startIdx, i).join('\n');
      blocks.push({
        id: nextId(),
        type: 'table',
        headers,
        alignments,
        rows,
        selected: true,
        isKeyPoint: false,
        edited: false,
        rawMarkdown: rawMd,
        beforeRedactRaw: undefined
      });
      continue;
    }

    // 5. Blockquote
    if (/^\s*>\s?/.test(line)) {
      const startIdx = i;
      const qLines = [];
      while (i < lines.length && /^\s*>\s?/.test(lines[i])) {
        qLines.push(lines[i].replace(/^\s*>\s?/, ''));
        i++;
      }
      const text = qLines.join('\n').trim();
      blocks.push({
        id: nextId(),
        type: 'quote',
        text,
        selected: true,
        isKeyPoint: true,
        edited: false,
        rawMarkdown: lines.slice(startIdx, i).join('\n'),
        beforeRedactRaw: undefined
      });
      continue;
    }

    // 6. List (ordered/unordered, nested, task lists, loose lists with blank lines)
    const firstList = parseListLine(line);
    if (firstList) {
      const id = nextId();
      const startIdx = i;
      const rootIndentCols = firstList.indentCols;
      const rootOrdered = firstList.ordered;
      const items = [];
      let itemSeq = 0;

      const pushItem = parsed => {
        items.push({
          id: id + '-it-' + (++itemSeq),
          rawIndent: parsed.rawIndent,
          indent: parsed.indent,
          ordered: parsed.ordered,
          marker: parsed.marker,
          taskState: parsed.taskState,
          text: parsed.text.trimEnd(),
          selected: true
        });
      };

      pushItem(firstList);
      i++;

      while (i < lines.length) {
        const cur = lines[i];
        // Loose list: allow blank lines when next non-blank line is same-type root sibling or deeper sub-item
        if (!cur.trim()) {
          let j = i + 1;
          while (j < lines.length && !lines[j].trim()) j++;
          if (j >= lines.length) break;
          const nextItem = parseListLine(lines[j]);
          if (
            nextItem &&
            (nextItem.indentCols > rootIndentCols ||
              (nextItem.indentCols === rootIndentCols && nextItem.ordered === rootOrdered))
          ) {
            i = j;
            continue;
          }
          break;
        }
        if (HR_LINE_RE.test(cur)) break;
        const parsed = parseListLine(cur);
        if (parsed) {
          if (
            parsed.indentCols > rootIndentCols ||
            (parsed.indentCols === rootIndentCols && parsed.ordered === rootOrdered)
          ) {
            pushItem(parsed);
            i++;
            continue;
          }
          break;
        }
        // Indented continuation line belonging to the previous list item
        if (
          items.length > 0 &&
          measureIndentCols(cur) > rootIndentCols &&
          !matchFenceOpen(cur) &&
          !/^\s*#{1,6}\s+/.test(cur) &&
          !/^\s*>\s?/.test(cur) &&
          !(cur.includes('|') && i + 1 < lines.length && isTableSeparatorLine(lines[i + 1]))
        ) {
          items[items.length - 1].text += '\n' + cur.trim();
          i++;
          continue;
        }
        break;
      }

      const combinedText = items.map(it => it.text).join(' ');
      const isKey = CONCLUSION_HINT_RE.test(combinedText) || (!seenBodyText && items.length <= 6);
      seenBodyText = true;
      blocks.push({
        id,
        type: 'list',
        items,
        selected: true,
        isKeyPoint: isKey,
        edited: false,
        rawMarkdown: lines.slice(startIdx, i).join('\n'),
        beforeRedactRaw: undefined
      });
      continue;
    }

    // 7. Paragraph (with Setext heading vs HR disambiguation)
    const startIdx = i;
    const pLines = [line];
    i++;
    let setextLevel = 0;
    while (i < lines.length) {
      const cur = lines[i];
      if (!cur.trim()) break;
      // Setext underline directly beneath non-blank paragraph text (no blank line between)
      if (SETEXT_EQ_RE.test(cur) || SETEXT_DASH_RE.test(cur)) {
        if (pLines.length === 1) {
          setextLevel = SETEXT_EQ_RE.test(cur) ? 1 : 2;
          i++;
        } else {
          // Multi-line paragraph followed directly by --- / ===: treat as Setext heading if clean single-purpose
          // or keep intact inside paragraph rawMarkdown without wrongly splitting into HR.
          setextLevel = SETEXT_EQ_RE.test(cur) ? 1 : 2;
          i++;
        }
        break;
      }
      if (isBlockStarter(lines, i)) break;
      pLines.push(cur);
      i++;
    }

    if (setextLevel > 0) {
      const text = pLines.map(s => s.trim()).join(' ').trim();
      blocks.push({
        id: nextId(),
        type: 'heading',
        level: setextLevel,
        text,
        selected: true,
        isKeyPoint: true,
        edited: false,
        rawMarkdown: lines.slice(startIdx, i).join('\n'),
        beforeRedactRaw: undefined
      });
      continue;
    }

    const text = pLines.join('\n');
    const isKey = CONCLUSION_HINT_RE.test(text) || (!seenBodyText && text.length <= 360);
    seenBodyText = true;
    blocks.push({
      id: nextId(),
      type: 'paragraph',
      text,
      selected: true,
      isKeyPoint: isKey,
      edited: false,
      rawMarkdown: text,
      beforeRedactRaw: undefined
    });
  }

  return blocks;
}

export function getListBlockSelectionState(block) {
  if (!block || block.type !== 'list' || !Array.isArray(block.items) || block.items.length === 0) {
    return block && block.selected ? 'all' : 'none';
  }
  let picked = 0;
  for (const it of block.items) {
    if (it.selected !== false) picked++;
  }
  if (picked === 0) return 'none';
  if (picked === block.items.length) return 'all';
  return 'partial';
}

export function syncListBlockSelection(block) {
  if (!block || block.type !== 'list') return;
  const st = getListBlockSelectionState(block);
  block.selected = st !== 'none';
}

export function serializeSingleBlock(b, options = {}) {
  if (!b) return '';
  const includeUnselected = !!options.includeUnselected;
  if (!includeUnselected && b.type !== 'list' && b.selected === false) {
    return '';
  }

  if (b.type === 'heading') {
    if (!b.edited && !b.beforeRedactRaw && b.rawMarkdown) {
      return b.rawMarkdown;
    }
    const lvl = Math.max(1, Math.min(6, Number(b.level) || 1));
    return '#'.repeat(lvl) + ' ' + String(b.text || '').trim();
  }

  if (b.type === 'hr') {
    return b.rawMarkdown || '---';
  }

  if (b.type === 'quote') {
    const lines = String(b.text || '').split('\n');
    return lines.map(l => (l ? ('> ' + l) : '>')).join('\n');
  }

  if (b.type === 'code') {
    const { fence } = computeCodeFence(b.code || '', b.fenceChar || '`', b.fenceLen || 3);
    const lang = String(b.lang || '').trim();
    return fence + lang + '\n' + String(b.code || '') + '\n' + fence;
  }

  if (b.type === 'table') {
    if (!b.edited && !b.beforeRedactRaw && b.rawMarkdown) {
      return b.rawMarkdown;
    }
    return rebuildTableMarkdown(b.headers || [], b.alignments || [], b.rows || []);
  }

  if (b.type === 'list') {
    const items = Array.isArray(b.items) ? b.items : [];
    const chosen = includeUnselected ? items : items.filter(it => it.selected !== false);
    if (!chosen.length) return '';
    return chosen.map(formatListItemLine).join('\n');
  }

  // paragraph
  return String(b.text || '');
}

export function serializeBlocksToMarkdown(blocks) {
  if (!Array.isArray(blocks) || blocks.length === 0) return '';
  const parts = [];
  for (const b of blocks) {
    const md = serializeSingleBlock(b);
    if (md && md.trim()) parts.push(md);
  }
  return parts.join('\n\n');
}

function refreshBlockFromMarkdown(targetBlock, rawMd) {
  const parsed = parseMarkdownBlocks(rawMd);
  if (!parsed.length) return false;
  const fresh = parsed[0];
  const prevSelected = targetBlock.selected;
  const prevItemSel = targetBlock.type === 'list' && Array.isArray(targetBlock.items)
    ? targetBlock.items.map(it => it.selected !== false)
    : null;

  // Replace structured fields while preserving stable ID and selection states
  delete targetBlock.level;
  delete targetBlock.text;
  delete targetBlock.items;
  delete targetBlock.lang;
  delete targetBlock.code;
  delete targetBlock.fenceChar;
  delete targetBlock.fenceLen;
  delete targetBlock.closed;
  delete targetBlock.headers;
  delete targetBlock.alignments;
  delete targetBlock.rows;

  Object.assign(targetBlock, fresh, {
    id: targetBlock.id,
    selected: prevSelected
  });

  if (targetBlock.type === 'list' && prevItemSel && Array.isArray(targetBlock.items)) {
    targetBlock.items.forEach((it, idx) => {
      it.id = targetBlock.id + '-it-' + (idx + 1);
      if (idx < prevItemSel.length) it.selected = prevItemSel[idx];
    });
    syncListBlockSelection(targetBlock);
  }
  return true;
}

// Redact a single block in-place while preserving selection state & enabling undo.
export function redactBlockInPlace(block) {
  if (!block) return false;
  const fullRaw = serializeSingleBlock(block, { includeUnselected: true });
  const redactedRaw = redactSensitiveText(fullRaw);
  if (redactedRaw === fullRaw) return false;

  if (block.beforeRedactRaw === undefined) {
    block.beforeRedactRaw = fullRaw;
  }

  if (block.type === 'list' && Array.isArray(block.items)) {
    for (const it of block.items) {
      it.text = redactSensitiveText(it.text);
    }
    block.rawMarkdown = serializeSingleBlock(block, { includeUnselected: true });
    return true;
  }
  if (block.type === 'code') {
    block.code = redactSensitiveText(block.code);
    block.rawMarkdown = serializeSingleBlock(block, { includeUnselected: true });
    return true;
  }
  if (block.type === 'table') {
    block.headers = (block.headers || []).map(redactSensitiveText);
    block.rows = (block.rows || []).map(r => r.map(redactSensitiveText));
    block.rawMarkdown = rebuildTableMarkdown(block.headers, block.alignments, block.rows);
    return true;
  }
  if (block.type === 'heading' || block.type === 'quote' || block.type === 'paragraph') {
    block.text = redactSensitiveText(block.text);
    block.rawMarkdown = serializeSingleBlock(block, { includeUnselected: true });
    return true;
  }
  return false;
}

export function undoBlockRedact(block) {
  if (!block || block.beforeRedactRaw === undefined) return false;
  const origRaw = block.beforeRedactRaw;
  const wasEdited = !!block.edited;
  const ok = refreshBlockFromMarkdown(block, origRaw);
  if (ok) {
    block.beforeRedactRaw = undefined;
    block.edited = wasEdited;
  }
  return ok;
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
  const charBudget = DIGEST_TARGET_CHARS - DIGEST_RESERVE_TAIL_CHARS;
  let used = 0;
  let bulletsInSection = 0;
  let omittedBlocks = 0;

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
      const { fence } = computeCodeFence(body, b.fenceChar || '`', b.fenceLen || 3);
      return fence + (b.lang || '') + '\n' + body + '\n' + fence;
    }
    if (b.type === 'table') {
      const rows = compact && b.rows.length > DIGEST_MAX_TABLE_ROWS ? b.rows.slice(0, DIGEST_MAX_TABLE_ROWS) : b.rows;
      const bodyRows = rows.slice();
      if (compact && b.rows.length > DIGEST_MAX_TABLE_ROWS) {
        bodyRows.push(b.headers.map((_, idx) => (idx === 0 ? ('… 其余 ' + (b.rows.length - DIGEST_MAX_TABLE_ROWS) + ' 行') : '')));
      }
      return rebuildTableMarkdown(b.headers, b.alignments, bodyRows);
    }
    if (b.type === 'list') {
      const items = compact ? b.items.slice(0, DIGEST_MAX_BULLETS_PER_SECTION) : b.items;
      const lines = items.map(it => {
        const t = compact && it.text.length > 140 ? it.text.slice(0, 138) + '…' : it.text;
        return formatListItemLine({ ...it, text: t });
      });
      if (compact && b.items.length > DIGEST_MAX_BULLETS_PER_SECTION) {
        lines.push('- …（其余 ' + (b.items.length - DIGEST_MAX_BULLETS_PER_SECTION) + ' 项已精简）');
      }
      return lines.join('\n');
    }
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

  const ops = [];
  const safeCuts = [];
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
        c.fillStyle = palette.accent;
        c.beginPath();
        c.arc(contentX + 5, headerTopY + 10, 4.5, 0, Math.PI * 2);
        c.fill();

        c.font = '700 14px ' + FONT_SANS;
        c.fillStyle = palette.titleText;
        c.textBaseline = 'middle';
        c.fillText('iFlyTerm', contentX + 16, headerTopY + 10.5);

        const brandW = c.measureText('iFlyTerm').width;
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

  const addMarkdownBlocks = markdown => {
    const blocks = parseMarkdownBlocks(markdown);
    for (let bi = 0; bi < blocks.length; bi++) {
      const b = blocks[bi];
      if (b.type === 'heading') {
        if (bi > 0) y += 6;
        const sizeMap = { 1: 18, 2: 16, 3: 14.5, 4: 13.5 };
        const sz = sizeMap[Math.min(4, b.level || 2)] || 14;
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
        // Pure-mode native sequenceDiagram rendering (zero chrome + 452u adaptive scaling + row-level safeCuts)
        if (isSequenceDiagramBlock(b.lang, b.code)) {
          const innerPadX = 8;
          const innerPadY = 8;
          const seqTargetW = Math.max(200, contentW - innerPadX * 2);
          const shareSeq = computeShareLayout(b.code, {
            targetWidth: seqTargetW,
            showCaption: true,
            measureText: (txt, fs, bold) => {
              ctx.font = (bold ? '600 ' : '400 ') + fs + 'px ' + FONT_SANS;
              return ctx.measureText(txt).width;
            }
          });
          if (shareSeq.ok) {
            const top = y;
            const boxH = innerPadY * 2 + shareSeq.totalHeight;
            const offsetX = contentX + innerPadX + Math.max(0, (seqTargetW - shareSeq.diagramWidth) / 2);
            const diagramTopY = top + innerPadY + shareSeq.captionH;

            ops.push({
              yTop: top,
              yBottom: top + boxH,
              draw(c) {
                fillRoundRect(c, contentX, top, contentW, boxH, 10);
                c.fillStyle = palette.cardBg;
                c.fill();
                c.strokeStyle = palette.cardBorder;
                c.lineWidth = 1;
                c.stroke();

                c.save();
                fillRoundRect(c, contentX, top, contentW, boxH, 10);
                c.clip();

                if (shareSeq.captionH > 0) {
                  c.font = '600 9.5px ' + FONT_MONO;
                  c.fillStyle = palette.mutedText;
                  c.textBaseline = 'middle';
                  c.fillText(shareSeq.captionText, contentX + innerPadX + 2, top + innerPadY + shareSeq.captionH * 0.5);
                }

                drawSequenceDiagramToCanvas(c, shareSeq.layout, {
                  isDark: palette.isDark,
                  shareMode: true,
                  scale: shareSeq.scale,
                  x: offsetX,
                  y: diagramTopY
                });

                if (shareSeq.showScaleHint && shareSeq.hintH > 0) {
                  c.font = '400 9.5px ' + FONT_SANS;
                  c.fillStyle = palette.mutedText;
                  c.textBaseline = 'middle';
                  c.textAlign = 'center';
                  c.fillText(
                    shareSeq.scaleHintText,
                    contentX + contentW * 0.5,
                    diagramTopY + shareSeq.diagramHeight + shareSeq.hintH * 0.5
                  );
                  c.textAlign = 'left';
                }
                c.restore();
              }
            });

            for (const cutY of shareSeq.safeCuts) {
              markCut(top + innerPadY + cutY);
            }
            y += boxH + 12;
            markCut(y);
            continue;
          }
        }

        // Truncate overly long code ONLY during Canvas card painting (never during parsing / .md export).
        let displayCode = String(b.code || '');
        if (displayCode.length > MAX_CODE_CHARS) {
          displayCode = displayCode.slice(0, MAX_CODE_CHARS) + '\n...（代码块过长，图片预览已截断；复制/导出 .md 保留全文）';
        }
        const codeFont = '400 11.5px ' + FONT_MONO;
        const codeLineH = 17;
        const wrapped = wrapPlainLines(ctx, displayCode, contentW - 24, codeFont);
        const headH = 24;
        const top = y;
        const totalH = headH + wrapped.length * codeLineH + 16;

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

            c.fillStyle = palette.tableBorder;
            for (let ci = 1; ci < colCount; ci++) {
              c.fillRect(contentX + ci * colW, tableTop, 1, tableH);
            }
            c.restore();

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
          if (it.selected === false) continue;
          const indentPx = Math.min(3, it.indent || 0) * 16;
          const displayMarker = it.taskState === 'checked'
            ? '✓'
            : it.taskState === 'unchecked'
              ? '○'
              : (it.ordered ? it.marker : '•');
          const markerW = it.ordered ? Math.max(22, displayMarker.length * 8 + 6) : 16;
          const itemY = y;
          ops.push({
            yTop: itemY,
            yBottom: itemY + 21,
            draw(c) {
              c.font = '700 13px ' + FONT_SANS;
              c.fillStyle = palette.accentText;
              c.textBaseline = 'middle';
              c.fillText(displayMarker, contentX + indentPx, itemY + 10.5);
            }
          });
          addRichLines(it.text, contentX + indentPx + markerW, contentW - indentPx - markerW, 13.5, 21, palette.bodyText, false);
          y += 3;
          markCut(y);
        }
        y += 5;
      } else {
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
        c.save();
        c.strokeStyle = palette.footerDivider;
        c.lineWidth = 1;
        c.setLineDash([4, 4]);
        c.beginPath();
        c.moveTo(contentX, footerTopY);
        c.lineTo(contentX + contentW, footerTopY);
        c.stroke();
        c.restore();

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
        const qz = 2;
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
  const grad = ctx.createLinearGradient(0, -sliceTopPx, 0, layout.totalLogicalH * SCALE - sliceTopPx);
  grad.addColorStop(0, palette.canvasBgTop);
  grad.addColorStop(1, palette.canvasBgBottom);
  ctx.fillStyle = grad;
  ctx.fillRect(0, 0, CARD_WIDTH_PX, sliceH);

  ctx.scale(SCALE, SCALE);
  ctx.translate(0, -sliceTopPx / SCALE);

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

  if (layout.footerH > 0) {
    ctx.save();
    fillRoundRect(ctx, layout.cardX, layout.cardTopY, layout.cardW, layout.cardH, 16);
    ctx.clip();
    ctx.fillStyle = palette.footerBg;
    ctx.fillRect(layout.cardX, layout.footerTopY, layout.cardW, layout.footerH + 4);
    ctx.restore();
  }

  const minLogY = sliceTopPx / SCALE - 32;
  const maxLogY = sliceBottomPx / SCALE + 32;
  for (const op of layout.ops) {
    if (op.yBottom < minLogY || op.yTop > maxLogY) continue;
    op.draw(ctx);
  }
  ctx.restore();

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

function describeBlockMeta(blk) {
  if (!blk) return { label: '内容块', lineCount: 0, collapsible: false };
  const raw = serializeSingleBlock(blk, { includeUnselected: true });
  const lineCount = raw ? raw.split('\n').length : 0;
  if (blk.type === 'heading') {
    return { label: '标题 · H' + (blk.level || 1), lineCount, collapsible: false };
  }
  if (blk.type === 'code') {
    const codeLines = String(blk.code || '').split('\n').length;
    if (isSequenceDiagramBlock(blk.lang, blk.code)) {
      const parsed = parseSequenceDiagram(blk.code, { closed: true });
      if (parsed.ok) {
        const lay = layoutSequenceDiagram(parsed.diagram);
        return {
          label: '时序图 · ' + parsed.diagram.stepCount + ' 步',
          lineCount: codeLines,
          collapsible: lay.height > 185,
          isSequenceDiagram: true
        };
      }
      return {
        label: '时序图（源码）',
        lineCount: codeLines,
        collapsible: codeLines > BLOCK_COLLAPSE_CODE_LINES || (blk.code || '').length > BLOCK_COLLAPSE_CHARS,
        isSequenceDiagram: true
      };
    }
    return {
      label: '代码' + (blk.lang ? (' · ' + blk.lang) : ''),
      lineCount: codeLines,
      collapsible: codeLines > BLOCK_COLLAPSE_CODE_LINES || (blk.code || '').length > BLOCK_COLLAPSE_CHARS
    };
  }
  if (blk.type === 'table') {
    const rows = Array.isArray(blk.rows) ? blk.rows.length : 0;
    return {
      label: '表格 · ' + rows + ' 行',
      lineCount: rows + 2,
      collapsible: rows > 6 || raw.length > BLOCK_COLLAPSE_CHARS
    };
  }
  if (blk.type === 'list') {
    const items = Array.isArray(blk.items) ? blk.items : [];
    const selCount = items.filter(it => it.selected !== false).length;
    return {
      label: '列表（已选 ' + selCount + '/' + items.length + ' 项）',
      lineCount: items.length,
      collapsible: items.length > 10 || raw.length > BLOCK_COLLAPSE_CHARS * 1.5
    };
  }
  if (blk.type === 'quote') {
    return {
      label: '引用',
      lineCount,
      collapsible: lineCount > BLOCK_COLLAPSE_LINES || raw.length > BLOCK_COLLAPSE_CHARS
    };
  }
  if (blk.type === 'hr') {
    return { label: '分割线', lineCount: 1, collapsible: false };
  }
  return {
    label: '段落',
    lineCount,
    collapsible: lineCount > BLOCK_COLLAPSE_LINES || raw.length > BLOCK_COLLAPSE_CHARS
  };
}

// Share Studio Modal Controller (aligned with design §3.3.1 & mockup_3_share_editor.png)
export function openShareModal({
  rootEl,
  mode = 'single', // 'single' | 'session'
  singlePayload = null,
  sessionPayload = null,
  initialView = 'preview', // 'preview' | 'blocks' | 'source'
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

  const baseSingle = singlePayload || {
    answerMarkdown: '',
    fullAnswerMarkdown: '',
    isSelection: false,
    questionText: '',
    sessionTitle: '',
    provider: '',
    timestampLabel: ''
  };
  const initialIsSelection = !isSessionMode && !!baseSingle.isSelection;
  const fullAnswerText = String(baseSingle.fullAnswerMarkdown || baseSingle.answerMarkdown || '');
  const initialAnswerText = String(baseSingle.answerMarkdown || '');

  // Selection mode skips auto-digest; full mode computes optional digest availability.
  let digest = (!isSessionMode && !initialIsSelection) ? buildDigestMarkdown(initialAnswerText) : null;

  const mqWide = typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    ? window.matchMedia('(min-width: 1280px)')
    : { matches: false };
  const mqMobile = typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    ? window.matchMedia('(max-width: 860px)')
    : { matches: false };

  const state = {
    theme: defaultTheme,
    // Selection mode defaults "include user question" to unchecked (§2.1.2 / P0-1).
    includeQuestion: !isSessionMode && !!baseSingle.questionText && (initialIsSelection ? false : readLS(LS_SHARE_QUESTION, '1') !== '0'),
    showHeader: readLS(LS_SHARE_HEADER, '1') !== '0',
    showTitle: readLS(LS_SHARE_TITLE, '1') !== '0',
    showFooter: readLS(LS_SHARE_FOOTER, '1') !== '0',
    isSelection: initialIsSelection,
    activeOriginalMarkdown: initialAnswerText,
    blocks: isSessionMode ? [] : parseMarkdownBlocks(initialAnswerText),
    activeView: isSessionMode ? 'preview' : (['preview', 'blocks', 'source'].includes(initialView) ? initialView : 'preview'),
    mobileTab: 'preview', // 'preview' | 'edit' | 'settings' (for <= 860px)
    splitPreview: readLS(LS_SHARE_SPLIT, '1') !== '0',
    sourceMarkdown: initialAnswerText,
    sourceDirty: false,
    editingBlockId: null,
    expandedBlocks: new Set(),
    digestApplied: false,
    digestNote: '',
    customQuestion: baseSingle.questionText || '',
    beforeRedactQuestion: undefined,
    turns: sessionTurns,
    activePageIdx: 0,
    zoomActual: false,
    renderGen: 0,
    lastResult: null,
    previewDirty: true,
    previewUrls: [],
    redactedApplied: false
  };

  let throttleRenderTimer = null;
  let lastThrottleRunAt = 0;
  let isClosed = false;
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

  const isWideViewport = () => !!mqWide.matches;
  const isMobileViewport = () => !!mqMobile.matches;

  const isPreviewCurrentlyVisible = () => {
    if (isSessionMode) {
      return !isMobileViewport() || state.mobileTab === 'preview';
    }
    if (isMobileViewport()) {
      return state.mobileTab === 'preview';
    }
    if (state.activeView === 'preview') return true;
    return isWideViewport() && state.splitPreview;
  };

  const resolveActiveAnswerMarkdown = () => {
    if (state.sourceDirty) {
      return state.sourceMarkdown;
    }
    return serializeBlocksToMarkdown(state.blocks);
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
    const answerMd = resolveActiveAnswerMarkdown();
    return {
      mode: 'single',
      answerMarkdown: answerMd,
      questionText: state.customQuestion,
      sessionTitle: baseSingle.sessionTitle || '',
      provider: baseSingle.provider || '',
      timestampLabel: baseSingle.timestampLabel || '',
      digestNote: state.digestApplied ? state.digestNote : ''
    };
  };

  const activeTextForSecretScan = payload => {
    if (payload.mode === 'session') {
      return (payload.turns || []).map(t => t.content).join('\n');
    }
    return (state.includeQuestion ? (payload.questionText + '\n') : '') + (payload.answerMarkdown || '');
  };

  const onViewportChange = () => {
    updateLayoutState();
    if (isPreviewCurrentlyVisible() && state.previewDirty) {
      scheduleRender(true);
    }
  };

  const close = () => {
    isClosed = true;
    if (throttleRenderTimer) { clearTimeout(throttleRenderTimer); throttleRenderTimer = null; }
    if (shareTrapHandler) {
      rootEl.removeEventListener('keydown', shareTrapHandler, true);
      shareTrapHandler = null;
    }
    if (typeof mqWide.removeEventListener === 'function') mqWide.removeEventListener('change', onViewportChange);
    else if (typeof mqWide.removeListener === 'function') mqWide.removeListener(onViewportChange);
    if (typeof mqMobile.removeEventListener === 'function') mqMobile.removeEventListener('change', onViewportChange);
    else if (typeof mqMobile.removeListener === 'function') mqMobile.removeListener(onViewportChange);

    state.renderGen++;
    revokePreviewUrls();
    rootEl.classList.add('hidden');
    rootEl.innerHTML = '';
    if (rootEl._shareClose === close) rootEl._shareClose = null;
    if (prevFocusEl && prevFocusEl.isConnected && typeof prevFocusEl.focus === 'function') {
      try { prevFocusEl.focus(); } catch {}
    }
  };

  const modalTitle = isSessionMode ? '分享 / 导出当前会话' : '分享消息卡片';
  const modalSub = isSessionMode
    ? '勾选轮次生成多轮高清长图或导出 Markdown 文档'
    : '支持可视化选块、原地精修脱敏与 1080px 高清长图导出';

  const canCopyImg = typeof window !== 'undefined'
    && window.isSecureContext
    && typeof navigator !== 'undefined'
    && navigator.clipboard
    && typeof navigator.clipboard.write === 'function'
    && typeof window.ClipboardItem === 'function';

  const selectionRestorePillHtml = (!isSessionMode && state.isSelection && fullAnswerText && fullAnswerText.trim() !== initialAnswerText.trim())
    ? '<button type="button" class="mini-btn share-selection-badge" id="btnShareRestoreFullMsg" title="放弃局部选区，载入整条回复全文">已载入选中片段 · 恢复整条回复</button>'
    : '';

  const mobileTabsHtml = isSessionMode
    ? '<div class="share-mobile-tabs" id="shareMobileTabs" role="tablist">'
      + '<button type="button" class="share-mobile-tab active" role="tab" aria-selected="true" data-mtab="preview">卡片预览</button>'
      + '<button type="button" class="share-mobile-tab" role="tab" aria-selected="false" data-mtab="settings">轮次与设置</button>'
      + '</div>'
    : '<div class="share-mobile-tabs" id="shareMobileTabs" role="tablist">'
      + '<button type="button" class="share-mobile-tab active" role="tab" aria-selected="true" data-mtab="preview">卡片预览</button>'
      + '<button type="button" class="share-mobile-tab" role="tab" aria-selected="false" data-mtab="edit">选块 / 编辑</button>'
      + '<button type="button" class="share-mobile-tab" role="tab" aria-selected="false" data-mtab="settings">外观设置</button>'
      + '</div>';

  const stageTopBarHtml = isSessionMode
    ? ''
    : '<div class="share-stage-toolbar" id="shareStageToolbar">'
      + '<div class="share-view-tabs" id="shareViewTabs" role="tablist">'
      + '<button type="button" class="chip-btn' + (state.activeView === 'preview' ? ' active' : '') + '" role="tab" aria-selected="' + (state.activeView === 'preview' ? 'true' : 'false') + '" data-sview="preview">卡片预览</button>'
      + '<button type="button" class="chip-btn' + (state.activeView === 'blocks' ? ' active' : '') + '" role="tab" aria-selected="' + (state.activeView === 'blocks' ? 'true' : 'false') + '" data-sview="blocks">可视选块</button>'
      + '<button type="button" class="chip-btn' + (state.activeView === 'source' ? ' active' : '') + '" role="tab" aria-selected="' + (state.activeView === 'source' ? 'true' : 'false') + '" data-sview="source">源码编辑</button>'
      + '</div>'
      + '<button type="button" class="mini-btn share-split-toggle hidden" id="btnShareSplitToggle" aria-pressed="' + (state.splitPreview ? 'true' : 'false') + '" title="宽屏左右分屏实时对照预览">'
      + (state.splitPreview ? '分屏预览 ✓' : '分屏预览') + '</button>'
      + '</div>';

  const blocksPaneHtml = isSessionMode
    ? ''
    : '<div class="share-blocks-pane hidden" id="shareBlocksPane">'
      + '<div class="share-blocks-toolbar">'
      + '<span class="share-blocks-stat" id="shareBlocksStat">已选 0/0 块</span>'
      + '<div class="share-blocks-quick">'
      + '<button type="button" class="mini-btn" data-blk-act="all">全选</button>'
      + '<button type="button" class="mini-btn" data-blk-act="keypoints">仅选要点</button>'
      + '<button type="button" class="mini-btn" data-blk-act="no-code">去代码块</button>'
      + '<button type="button" class="mini-btn" data-blk-act="clear">清空</button>'
      + '<button type="button" class="mini-btn" id="btnShareBlocksRestore" data-blk-act="restore">' + (state.isSelection ? '恢复完整消息' : '恢复全文') + '</button>'
      + '</div></div>'
      + '<div class="share-blocks-list" id="shareBlocksList"></div>'
      + '</div>';

  const sourcePaneHtml = isSessionMode
    ? ''
    : '<div class="share-source-pane hidden" id="shareSourcePane">'
      + '<div class="share-source-bar">'
      + '<span class="share-source-hint" id="shareSourceHint">编辑源码后切回「可视选块」将自动重新分块；未修改时保留已排除块</span>'
      + '<button type="button" class="mini-btn" id="btnShareSourceRestore">' + (state.isSelection ? '恢复完整消息' : '恢复全文') + '</button>'
      + '</div>'
      + '<textarea class="share-source-input" id="shareSourceInput" spellcheck="false" placeholder="自由删减或编辑要分享的 Markdown 源码..."></textarea>'
      + '</div>';

  rootEl.innerHTML = '<div class="modal-card share-modal-card share-studio-v2" role="dialog" aria-modal="true" aria-labelledby="shareModalTitle" tabindex="-1">'
    + '<div class="modal-head share-modal-head">'
    + '<div class="share-modal-head-left">'
    + '<div class="share-modal-title-row">'
    + '<div id="shareModalTitle" style="font-size:15px;font-weight:700">' + escapeHtml(modalTitle) + '</div>'
    + selectionRestorePillHtml
    + '</div>'
    + '<div style="font-size:11.5px;color:var(--text-muted);font-weight:400;margin-top:2px">' + escapeHtml(modalSub) + '</div>'
    + '</div>'
    + '<button type="button" class="icon-btn" id="btnShareClose" title="关闭" aria-label="关闭分享弹窗">×</button>'
    + '</div>'
    + mobileTabsHtml
    + '<div class="share-secret-banner hidden" id="shareSecretBanner" role="alert">'
    + '<span id="shareSecretText"><svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0z"/><line x1="12" y1="9" x2="12" y2="13"/><line x1="12" y1="17" x2="12.01" y2="17"/></svg> 检测到可能含密钥/Token，建议先脱敏再分享</span>'
    + '<button type="button" class="mini-btn share-redact-btn" id="btnShareRedact">一键全部脱敏</button>'
    + '</div>'
    + '<div class="share-studio-body" id="shareStudioBody" data-mobile-tab="preview" data-view="' + state.activeView + '">'
    + '<div class="share-stage-pane" id="shareStagePane">'
    + stageTopBarHtml
    + '<div class="share-stage-content" id="shareStageContent">'
    + blocksPaneHtml
    + sourcePaneHtml
    + '<div class="share-preview-pane" id="sharePreviewPane">'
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
    + '</div></div>'
    + '<div class="share-controls-pane" id="shareControlsPane">'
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
      : '<div class="share-ctrl-group' + (digest && digest.wasCompacted ? '' : ' hidden') + '" id="shareDigestGroup">'
        + '<div class="share-ctrl-label">长回复快捷精简</div>'
        + '<div class="chip-row" id="shareDigestRow">'
        + '<button type="button" class="chip-btn active" data-dmode="full">保留完整块</button>'
        + '<button type="button" class="chip-btn" data-dmode="digest">一键精简要点</button>'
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
      ? '<label class="share-toggle-row"><input type="checkbox" id="chkShareQuestion"' + (state.includeQuestion ? ' checked' : '') + '><span>附带对应用户提问'
        + (state.isSelection ? '<small class="share-toggle-sub">选区分享默认关闭，可随时勾选</small>' : '')
        + '</span></label>'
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
    + (canCopyImg
      ? ('<button type="button" class="btn-secondary" id="btnShareDlPng">下载 PNG</button>'
        + '<button type="button" class="btn-primary" id="btnShareCopyImg">复制图片</button>')
      : ('<button type="button" class="btn-secondary" id="btnShareCopyImg" title="当前非 HTTPS 环境不支持直接写入剪贴板图片，请使用「下载 PNG」">复制图片（需 HTTPS/本机）</button>'
        + '<button type="button" class="btn-primary" id="btnShareDlPng">下载 PNG</button>'))
    + '</div></div></div>';

  rootEl.classList.remove('hidden');
  rootEl._shareClose = close;

  const exitBlockEdit = (restoreFocus = false) => {
    const prevId = state.editingBlockId;
    state.editingBlockId = null;
    renderBlocksList();
    if (restoreFocus && prevId && blocksListEl) {
      const editBtn = blocksListEl.querySelector('[data-blk-edit="' + prevId + '"]');
      if (editBtn && typeof editBtn.focus === 'function') {
        try { editBtn.focus(); } catch {}
      }
    }
  };

  const shareDialog = rootEl.querySelector('.share-modal-card') || rootEl;
  shareTrapHandler = e => {
    // P1-W4: Never cancel inline block editing while an IME composition (e.g. Chinese Pinyin) is active.
    if (e.isComposing || e.keyCode === 229) return;
    // P1-3 & P2-5: Pressing Escape inside an inline block editor exits block editing first without closing Share Studio,
    // and restores keyboard focus to the block's Edit button.
    if (e.key === 'Escape' && state.editingBlockId) {
      e.preventDefault();
      e.stopPropagation();
      exitBlockEdit(true);
      return;
    }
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
  rootEl.addEventListener('keydown', shareTrapHandler, true);
  const initFocusables = getShareFocusables(shareDialog);
  if (initFocusables.length) initFocusables[0].focus();
  else shareDialog.focus();

  const $m = id => rootEl.querySelector('#' + id);
  const studioBody = $m('shareStudioBody');
  const stageContent = $m('shareStageContent');
  const previewPane = $m('sharePreviewPane');
  const blocksPane = $m('shareBlocksPane');
  const blocksListEl = $m('shareBlocksList');
  const blocksStatEl = $m('shareBlocksStat');
  const sourcePane = $m('shareSourcePane');
  const sourceInput = $m('shareSourceInput');
  const sourceHintEl = $m('shareSourceHint');
  const splitToggleBtn = $m('btnShareSplitToggle');
  const viewTabs = $m('shareViewTabs');
  const mobileTabs = $m('shareMobileTabs');
  const previewStage = $m('sharePreviewStage');
  const metaPill = $m('shareMetaPill');
  const pageNav = $m('sharePageNav');
  const pageLabel = $m('sharePageLabel');
  const btnPrevPage = $m('btnSharePrevPage');
  const btnNextPage = $m('btnShareNextPage');
  const btnZoom = $m('btnShareZoom');
  const secretBanner = $m('shareSecretBanner');
  const secretText = $m('shareSecretText');
  const btnRedact = $m('btnShareRedact');
  const btnCopyImg = $m('btnShareCopyImg');
  const btnDlPng = $m('btnShareDlPng');
  const btnCopyMd = $m('btnShareCopyMd');
  const btnDlMd = $m('btnShareDlMd');
  const digestGroup = $m('shareDigestGroup');
  const digestRow = $m('shareDigestRow');
  const btnRestoreFullMsg = $m('btnShareRestoreFullMsg');
  const btnBlocksRestore = $m('btnShareBlocksRestore');
  const btnSourceRestore = $m('btnShareSourceRestore');

  const downloadedPageSet = new Set();
  const pageDlBar = document.createElement('div');
  pageDlBar.id = 'sharePageDlBar';
  pageDlBar.className = 'share-page-dl-bar hidden';
  if (previewStage && previewStage.parentElement) {
    previewStage.parentElement.insertBefore(pageDlBar, previewStage);
  }

  const updateSecretAndActionState = () => {
    const payload = resolveActivePayload();
    const secretCount = countSensitiveSecrets(activeTextForSecretScan(payload));
    secretBanner.classList.toggle('hidden', secretCount === 0);
    if (secretText && secretCount > 0) {
      secretText.innerHTML = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0z"/><line x1="12" y1="9" x2="12" y2="13"/><line x1="12" y1="17" x2="12.01" y2="17"/></svg> 共发现 ' + secretCount + ' 处敏感凭据，建议先脱敏再分享';
    }

    const hasContent = payload.mode === 'session'
      ? (payload.turns && payload.turns.length > 0)
      : !!(payload.answerMarkdown && payload.answerMarkdown.trim());

    btnCopyImg.disabled = !hasContent;
    btnDlPng.disabled = !hasContent;
    btnCopyMd.disabled = !hasContent;
    btnDlMd.disabled = !hasContent;
    return { payload, hasContent };
  };

  const updateLayoutState = () => {
    const wide = isWideViewport();
    const mobile = isMobileViewport();
    if (studioBody) {
      studioBody.dataset.mobileTab = state.mobileTab;
      studioBody.dataset.view = state.activeView;
    }

    if (mobileTabs) {
      mobileTabs.querySelectorAll('[data-mtab]').forEach(btn => {
        const active = btn.dataset.mtab === state.mobileTab;
        btn.classList.toggle('active', active);
        btn.setAttribute('aria-selected', active ? 'true' : 'false');
      });
    }

    if (isSessionMode) {
      if (previewPane) previewPane.classList.toggle('hidden', mobile && state.mobileTab !== 'preview');
      const ctrlPane = $m('shareControlsPane');
      if (ctrlPane) ctrlPane.classList.toggle('hidden', mobile && state.mobileTab !== 'settings');
      return;
    }

    if (viewTabs) {
      viewTabs.querySelectorAll('[data-sview]').forEach(btn => {
        const active = btn.dataset.sview === state.activeView;
        btn.classList.toggle('active', active);
        btn.setAttribute('aria-selected', active ? 'true' : 'false');
      });
    }

    const canSplit = wide && !mobile && (state.activeView === 'blocks' || state.activeView === 'source');
    const isSplit = canSplit && state.splitPreview;

    if (splitToggleBtn) {
      splitToggleBtn.classList.toggle('hidden', !canSplit);
      splitToggleBtn.classList.toggle('active', isSplit);
      splitToggleBtn.setAttribute('aria-pressed', isSplit ? 'true' : 'false');
      splitToggleBtn.textContent = isSplit ? '分屏预览 ✓' : '分屏预览';
    }

    if (stageContent) {
      stageContent.classList.toggle('is-split', isSplit);
      stageContent.dataset.split = isSplit ? '1' : '0';
    }

    const showBlocks = mobile
      ? (state.mobileTab === 'edit' && state.activeView !== 'source')
      : (state.activeView === 'blocks');
    const showSource = mobile
      ? (state.mobileTab === 'edit' && state.activeView === 'source')
      : (state.activeView === 'source');
    const showPreview = mobile
      ? (state.mobileTab === 'preview')
      : (state.activeView === 'preview' || isSplit);

    if (blocksPane) blocksPane.classList.toggle('hidden', !showBlocks);
    if (sourcePane) sourcePane.classList.toggle('hidden', !showSource);
    if (previewPane) previewPane.classList.toggle('hidden', !showPreview);

    const ctrlPane = $m('shareControlsPane');
    if (ctrlPane) {
      ctrlPane.classList.toggle('hidden', mobile && state.mobileTab !== 'settings');
    }
    renderBlocksStats();
  };

  const renderBlocksStats = () => {
    if (!blocksStatEl || isSessionMode) return;
    const total = state.blocks.length;
    let selectedCount = 0;
    for (const b of state.blocks) {
      if (b.type === 'list') {
        if (getListBlockSelectionState(b) !== 'none') selectedCount++;
      } else if (b.selected !== false) {
        selectedCount++;
      }
    }
    const serialized = serializeBlocksToMarkdown(state.blocks);
    const charLen = serialized.replace(/\s+/g, '').length;
    blocksStatEl.textContent = selectedCount === 0 && !isPreviewCurrentlyVisible()
      ? ('已选 0/' + total + ' 块 · 请至少勾选 1 块以启用导出')
      : ('已选 ' + selectedCount + '/' + total + ' 块 · 约 ' + charLen + ' 字');
    blocksStatEl.classList.toggle('empty', selectedCount === 0);
  };

  const renderBlocksList = () => {
    if (isSessionMode || !blocksListEl) return;
    renderBlocksStats();
    if (!state.blocks.length) {
      blocksListEl.innerHTML = '<div class="empty-hint" style="padding:20px">暂无可拆分的 Markdown 内容块</div>';
      return;
    }

    blocksListEl.innerHTML = state.blocks.map((blk, idx) => {
      const isList = blk.type === 'list';
      const listState = isList ? getListBlockSelectionState(blk) : (blk.selected !== false ? 'all' : 'none');
      const isExcluded = listState === 'none';
      const isEditing = state.editingBlockId === blk.id;
      const meta = describeBlockMeta(blk);
      const isCollapsed = meta.collapsible && !state.expandedBlocks.has(blk.id) && !isEditing;
      const fullRaw = serializeSingleBlock(blk, { includeUnselected: true });
      const secretCnt = countSensitiveSecrets(fullRaw);
      const hasRedactedUndo = blk.beforeRedactRaw !== undefined;

      let bodyHtml = '';
      const isSeqBlock = blk.type === 'code' && isSequenceDiagramBlock(blk.lang, blk.code);
      if (isEditing) {
        bodyHtml = '<div class="share-block-edit-wrap">'
          + '<textarea class="share-block-editor" data-blk-editor="' + escapeHtml(blk.id) + '" rows="6" spellcheck="false">'
          + escapeHtml(fullRaw) + '</textarea>'
          + '<div class="share-block-edit-actions">'
          + '<span class="share-block-edit-hint">Esc 取消编辑 · Ctrl+Enter 保存</span>'
          + '<div>'
          + '<button type="button" class="mini-btn" data-blk-cancel="' + escapeHtml(blk.id) + '">取消</button> '
          + '<button type="button" class="mini-btn share-blk-save-btn" data-blk-save="' + escapeHtml(blk.id) + '">保存此块</button>'
          + '</div></div></div>';
      } else if (isList) {
        const itemsHtml = (blk.items || []).map((it, itemIdx) => {
          const checked = it.selected !== false;
          const indentPx = Math.min(3, it.indent || 0) * 16;
          const itemPrefix = it.taskState === 'checked'
            ? '[x] '
            : it.taskState === 'unchecked'
              ? '[ ] '
              : (it.ordered ? (it.marker + ' ') : '');
          return '<label class="share-block-list-item' + (checked ? '' : ' is-excluded') + '" style="padding-left:' + indentPx + 'px">'
            + '<input type="checkbox" data-blk-item="' + escapeHtml(blk.id) + ':' + itemIdx + '"' + (checked ? ' checked' : '') + '>'
            + '<span class="share-block-list-text">' + (itemPrefix ? '<span class="share-block-list-marker">' + escapeHtml(itemPrefix) + '</span>' : '') + renderInline(it.text) + '</span>'
            + '</label>';
        }).join('');
        bodyHtml = '<div class="share-block-list-wrap' + (isCollapsed ? ' is-collapsed' : '') + '">' + itemsHtml + '</div>';
      } else if (blk.type === 'code' && isSequenceDiagramBlock(blk.lang, blk.code)) {
        const parsedSeq = parseSequenceDiagram(blk.code, { closed: true });
        if (parsedSeq.ok) {
          const lay = layoutSequenceDiagram(parsedSeq.diagram);
          const svg = renderSequenceDiagramSvg(lay, { isDark: state.theme === 'dark' });
          bodyHtml = '<div class="share-seq-preview' + (isCollapsed ? ' is-collapsed' : '') + '">'
            + svg
            + '</div>';
        } else {
          bodyHtml = '<div class="share-block-md md-content' + (isCollapsed ? ' is-collapsed' : '') + '">'
            + '<pre class="md-seq-code"><code>' + escapeHtml(blk.code || '') + '</code></pre>'
            + '</div>';
        }
      } else {
        // P2-2: Render Setext headings using ATX syntax in preview so they visually match H1/H2,
        // while keeping rawMarkdown untouched for lossless export.
        const previewMd = blk.type === 'heading'
          ? ('#'.repeat(Math.max(1, Math.min(6, Number(blk.level) || 1))) + ' ' + String(blk.text || '').trim())
          : fullRaw;
        bodyHtml = '<div class="share-block-md md-content' + (isCollapsed ? ' is-collapsed' : '') + '">'
          + renderMarkdown(previewMd)
          + '</div>';
      }

      const collapseBarHtml = (!isEditing && meta.collapsible)
        ? '<div class="share-block-foot">'
          + '<button type="button" class="mini-btn share-block-expand-btn" data-blk-expand="' + escapeHtml(blk.id) + '">'
          + (isCollapsed
            ? (isSeqBlock ? '展开完整时序图 ▾\uFE0E' : ('展开全部 ' + meta.lineCount + ' 行 ▾'))
            : '收起 ▴\uFE0E')
          + '</button></div>'
        : '';

      const statusChipsHtml = (secretCnt > 0
        ? ('<span class="share-blk-badge warn"><svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0z"/><line x1="12" y1="9" x2="12" y2="13"/><line x1="12" y1="17" x2="12.01" y2="17"/></svg> 敏感(' + secretCnt + ')</span>'
          + '<button type="button" class="mini-btn share-blk-redact-btn" data-blk-redact="' + escapeHtml(blk.id) + '">脱敏此块</button>')
        : '')
        + (hasRedactedUndo
          ? ('<span class="share-blk-badge ok">✓ 已脱敏</span>'
            + '<button type="button" class="mini-btn share-blk-undo-btn" data-blk-undo="' + escapeHtml(blk.id) + '">撤销</button>')
          : '')
        + (blk.edited ? '<span class="share-blk-badge info">已编辑</span>' : '');

      const headRightHtml = isExcluded
        ? '<button type="button" class="mini-btn share-blk-restore-btn" data-blk-toggle-card="' + escapeHtml(blk.id) + '">点击恢复</button>'
        : (statusChipsHtml
          + (isEditing ? '' : '<button type="button" class="mini-btn" data-blk-edit="' + escapeHtml(blk.id) + '">编辑</button>'));

      return '<div class="share-block-card'
        + (isExcluded ? ' is-excluded' : '')
        + (isEditing ? ' is-editing' : '')
        + (isCollapsed ? ' is-collapsed' : '')
        + '" data-blk-id="' + escapeHtml(blk.id) + '" data-blk-idx="' + idx + '">'
        + '<div class="share-block-head">'
        + '<label class="share-block-check">'
        + '<input type="checkbox" data-blk-chk="' + escapeHtml(blk.id) + '"' + (listState === 'all' ? ' checked' : '') + '>'
        + '<span class="share-block-type">' + escapeHtml(meta.label) + (isExcluded ? ' · 已排除' : '') + '</span>'
        + '</label>'
        + '<div class="share-block-actions">' + headRightHtml + '</div>'
        + '</div>'
        + '<div class="share-block-body">' + bodyHtml + '</div>'
        + collapseBarHtml
        + '</div>';
    }).join('');

    // Set true tri-state indeterminate property & ARIA mixed state on list parent checkboxes
    for (const blk of state.blocks) {
      if (blk.type === 'list') {
        const chk = blocksListEl.querySelector('input[data-blk-chk="' + blk.id + '"]');
        if (chk) {
          const st = getListBlockSelectionState(blk);
          chk.checked = st === 'all';
          chk.indeterminate = st === 'partial';
          if (st === 'partial') chk.setAttribute('aria-checked', 'mixed');
          else chk.removeAttribute('aria-checked');
        }
      }
    }

    // Bind block checkbox
    blocksListEl.querySelectorAll('input[data-blk-chk]').forEach(chk => {
      chk.onchange = () => {
        const blk = state.blocks.find(b => b.id === chk.dataset.blkChk);
        if (!blk) return;
        if (blk.type === 'list' && Array.isArray(blk.items)) {
          const nextSel = chk.checked;
          blk.items.forEach(it => { it.selected = nextSel; });
          blk.selected = nextSel;
        } else {
          blk.selected = chk.checked;
        }
        state.sourceDirty = false;
        state.activePageIdx = 0;
        renderBlocksList();
        onContentMutated();
      };
    });

    // Bind list sub-item checkboxes
    blocksListEl.querySelectorAll('input[data-blk-item]').forEach(chk => {
      chk.onchange = () => {
        const [blkId, itemIdxStr] = String(chk.dataset.blkItem || '').split(':');
        const blk = state.blocks.find(b => b.id === blkId);
        const itemIdx = Number(itemIdxStr);
        if (!blk || blk.type !== 'list' || !blk.items || !blk.items[itemIdx]) return;
        blk.items[itemIdx].selected = chk.checked;
        syncListBlockSelection(blk);
        state.sourceDirty = false;
        state.activePageIdx = 0;
        renderBlocksList();
        onContentMutated();
      };
    });

    // Bind restore excluded card button
    blocksListEl.querySelectorAll('[data-blk-toggle-card]').forEach(btn => {
      btn.onclick = () => {
        const blk = state.blocks.find(b => b.id === btn.dataset.blkToggleCard);
        if (!blk) return;
        blk.selected = true;
        if (blk.type === 'list' && Array.isArray(blk.items)) {
          blk.items.forEach(it => { it.selected = true; });
        }
        state.sourceDirty = false;
        renderBlocksList();
        onContentMutated();
      };
    });

    // Bind inline block edit button
    blocksListEl.querySelectorAll('[data-blk-edit]').forEach(btn => {
      btn.onclick = () => {
        state.editingBlockId = btn.dataset.blkEdit;
        renderBlocksList();
        const ta = blocksListEl.querySelector('textarea[data-blk-editor="' + state.editingBlockId + '"]');
        if (ta) {
          ta.focus();
          ta.setSelectionRange(ta.value.length, ta.value.length);
        }
      };
    });

    // Bind inline block editor keyboard shortcuts (P1-3, P1-W4 IME guard & P2-5 focus restore)
    blocksListEl.querySelectorAll('textarea[data-blk-editor]').forEach(ta => {
      ta.addEventListener('keydown', e => {
        if (e.isComposing || e.keyCode === 229) return;
        if (e.key === 'Escape') {
          e.preventDefault();
          e.stopPropagation();
          exitBlockEdit(true);
          return;
        }
        if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
          e.preventDefault();
          e.stopPropagation();
          commitBlockEdit(ta.dataset.blkEditor, ta.value);
        }
      });
    });

    blocksListEl.querySelectorAll('[data-blk-cancel]').forEach(btn => {
      btn.onclick = () => {
        exitBlockEdit(true);
      };
    });

    blocksListEl.querySelectorAll('[data-blk-save]').forEach(btn => {
      btn.onclick = () => {
        const id = btn.dataset.blkSave;
        const ta = blocksListEl.querySelector('textarea[data-blk-editor="' + id + '"]');
        if (ta) commitBlockEdit(id, ta.value);
      };
    });

    // Bind per-block redaction & undo
    blocksListEl.querySelectorAll('[data-blk-redact]').forEach(btn => {
      btn.onclick = () => {
        const blk = state.blocks.find(b => b.id === btn.dataset.blkRedact);
        if (!blk) return;
        if (redactBlockInPlace(blk)) {
          state.sourceDirty = false;
          state.redactedApplied = true;
          notify('已脱敏此块中的敏感凭据（可随时点击撤销）');
          renderBlocksList();
          onContentMutated();
        }
      };
    });

    blocksListEl.querySelectorAll('[data-blk-undo]').forEach(btn => {
      btn.onclick = () => {
        const blk = state.blocks.find(b => b.id === btn.dataset.blkUndo);
        if (!blk) return;
        if (undoBlockRedact(blk)) {
          state.sourceDirty = false;
          notify('已撤销此块脱敏');
          renderBlocksList();
          onContentMutated();
        }
      };
    });

    // Bind collapse/expand toggle
    blocksListEl.querySelectorAll('[data-blk-expand]').forEach(btn => {
      btn.onclick = () => {
        const id = btn.dataset.blkExpand;
        if (state.expandedBlocks.has(id)) state.expandedBlocks.delete(id);
        else state.expandedBlocks.add(id);
        renderBlocksList();
      };
    });
  };

  const commitBlockEdit = (blockId, newRawText) => {
    const idx = state.blocks.findIndex(b => b.id === blockId);
    if (idx < 0) return;
    const trimmed = String(newRawText || '').trim();
    if (!trimmed) {
      notify('块内容不能为空；若要排除请取消勾选该块');
      return;
    }
    const parsed = parseMarkdownBlocks(trimmed);
    if (!parsed.length) {
      notify('块内容不能为空；若要排除请取消勾选该块');
      return;
    }
    const target = state.blocks[idx];
    if (parsed.length === 1) {
      refreshBlockFromMarkdown(target, trimmed);
      target.selected = true;
      target.edited = true;
      target.beforeRedactRaw = undefined;
    } else {
      const first = parsed[0];
      first.id = target.id;
      first.edited = true;
      first.selected = true;
      const extras = parsed.slice(1).map((nb, k) => ({
        ...nb,
        id: target.id + '-sub-' + Date.now() + '-' + k,
        edited: true,
        selected: true
      }));
      state.blocks.splice(idx, 1, first, ...extras);
    }
    state.editingBlockId = null;
    state.sourceDirty = false;
    state.digestApplied = false;
    renderBlocksList();
    if (blocksListEl) {
      const editBtn = blocksListEl.querySelector('[data-blk-edit="' + blockId + '"]');
      if (editBtn && typeof editBtn.focus === 'function') {
        try { editBtn.focus(); } catch {}
      }
    }
    onContentMutated();
  };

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
          onContentMutated();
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

  const doRenderNow = async () => {
    const gen = ++state.renderGen;
    const { payload, hasContent } = updateSecretAndActionState();

    if (!hasContent) {
      revokePreviewUrls();
      state.lastResult = null;
      state.previewDirty = false;
      downloadedPageSet.clear();
      pageNav.classList.add('hidden');
      pageDlBar.classList.add('hidden');
      pageDlBar.innerHTML = '';
      btnDlPng.textContent = '下载 PNG';
      metaPill.textContent = '暂无内容';
      metaPill.classList.remove('warn');
      previewStage.innerHTML = '<div class="empty-hint">'
        + (isSessionMode ? '请至少勾选 1 条对话轮次' : '当前未选中任何内容块，请勾选至少 1 块或点击「全选」')
        + '</div>';
      return;
    }

    if (!isPreviewCurrentlyVisible()) {
      state.previewDirty = true;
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
      state.previewDirty = false;
      state.previewUrls = res.pages.map(p => URL.createObjectURL(p.blob));
      if (state.activePageIdx >= res.pages.length) state.activePageIdx = 0;
      renderPreviewImage();
    } catch (e) {
      if (gen !== state.renderGen) return;
      state.previewDirty = true;
      metaPill.textContent = '渲染失败';
      previewStage.innerHTML = '<div class="empty-hint">预览渲染失败：' + escapeHtml((e && e.message) || String(e || '未知错误')) + '</div>';
    }
  };

  // Leading + trailing 300ms throttle for live split-preview Canvas updates (§3.3.1)
  const scheduleRender = (immediate = false) => {
    state.previewDirty = true;
    updateSecretAndActionState();
    if (!isPreviewCurrentlyVisible()) {
      if (throttleRenderTimer) { clearTimeout(throttleRenderTimer); throttleRenderTimer = null; }
      return;
    }
    if (immediate) {
      if (throttleRenderTimer) { clearTimeout(throttleRenderTimer); throttleRenderTimer = null; }
      lastThrottleRunAt = Date.now();
      doRenderNow();
      return;
    }
    const now = Date.now();
    const elapsed = now - lastThrottleRunAt;
    if (elapsed >= SPLIT_RENDER_THROTTLE_MS && !throttleRenderTimer) {
      lastThrottleRunAt = now;
      doRenderNow();
    } else if (!throttleRenderTimer) {
      const wait = Math.max(40, SPLIT_RENDER_THROTTLE_MS - elapsed);
      throttleRenderTimer = setTimeout(() => {
        throttleRenderTimer = null;
        lastThrottleRunAt = Date.now();
        doRenderNow();
      }, wait);
    }
  };

  const onContentMutated = () => {
    scheduleRender(false);
  };

  // Switch between 'preview' | 'blocks' | 'source' with strict sourceDirty guard (P0-1)
  const switchSingleView = targetView => {
    if (isSessionMode || !['preview', 'blocks', 'source'].includes(targetView)) return;
    const prevView = state.activeView;
    if (prevView === targetView) {
      updateLayoutState();
      return;
    }

    if (state.editingBlockId) {
      state.editingBlockId = null;
    }

    if (targetView === 'source') {
      if (!state.sourceDirty) {
        state.sourceMarkdown = serializeBlocksToMarkdown(state.blocks);
      }
      if (sourceInput) sourceInput.value = state.sourceMarkdown;
      if (sourceHintEl) {
        sourceHintEl.textContent = state.sourceDirty
          ? '源码已修改：切回「可视选块」时将按新内容重新分块'
          : '编辑源码后切回「可视选块」将自动重新分块；未修改时保留已排除块';
      }
    } else if (targetView === 'blocks') {
      if (state.sourceDirty) {
        state.blocks = parseMarkdownBlocks(state.sourceMarkdown);
        state.sourceDirty = false;
        state.digestApplied = false;
        state.activePageIdx = 0;
        notify('已按修改后的源码重新拆分为 ' + state.blocks.length + ' 块');
      }
      // If !state.sourceDirty, keep original state.blocks untouched (preserving greyed-out excluded blocks).
    }

    state.activeView = targetView;
    if (isMobileViewport()) {
      state.mobileTab = targetView === 'preview' ? 'preview' : 'edit';
    }
    updateLayoutState();
    if (targetView === 'blocks') {
      renderBlocksList();
    }
    if (isPreviewCurrentlyVisible() && state.previewDirty) {
      scheduleRender(true);
    } else {
      updateSecretAndActionState();
    }
  };

  const restoreFullMessageContent = () => {
    if (state.isSelection && fullAnswerText) {
      state.isSelection = false;
      state.activeOriginalMarkdown = fullAnswerText;
      digest = buildDigestMarkdown(fullAnswerText);
      if (digestGroup) digestGroup.classList.toggle('hidden', !(digest && digest.wasCompacted));
      if (btnRestoreFullMsg) btnRestoreFullMsg.classList.add('hidden');
      if (btnBlocksRestore) btnBlocksRestore.textContent = '恢复全文';
      if (btnSourceRestore) btnSourceRestore.textContent = '恢复全文';
    }
    state.blocks = parseMarkdownBlocks(state.activeOriginalMarkdown);
    state.editingBlockId = null;
    state.expandedBlocks.clear();
    state.digestApplied = false;
    state.digestNote = '';
    state.customQuestion = baseSingle.questionText || '';
    state.beforeRedactQuestion = undefined;
    state.sourceMarkdown = state.activeOriginalMarkdown;
    state.sourceDirty = false;
    state.activePageIdx = 0;
    if (sourceInput) sourceInput.value = state.sourceMarkdown;
    if (digestRow) {
      digestRow.querySelectorAll('[data-dmode]').forEach(b => b.classList.toggle('active', b.dataset.dmode === 'full'));
    }
    renderBlocksList();
    scheduleRender(true);
    notify('已恢复整条回复全文');
  };

  // --- Wire Events ---
  $m('btnShareClose').onclick = close;

  if (typeof mqWide.addEventListener === 'function') mqWide.addEventListener('change', onViewportChange);
  else if (typeof mqWide.addListener === 'function') mqWide.addListener(onViewportChange);
  if (typeof mqMobile.addEventListener === 'function') mqMobile.addEventListener('change', onViewportChange);
  else if (typeof mqMobile.addListener === 'function') mqMobile.addListener(onViewportChange);

  if (btnRestoreFullMsg) {
    btnRestoreFullMsg.onclick = restoreFullMessageContent;
  }

  if (viewTabs) {
    viewTabs.querySelectorAll('[data-sview]').forEach(btn => {
      btn.onclick = () => switchSingleView(btn.dataset.sview);
    });
  }

  if (mobileTabs) {
    mobileTabs.querySelectorAll('[data-mtab]').forEach(btn => {
      btn.onclick = () => {
        const nextTab = btn.dataset.mtab;
        if (nextTab === 'edit' && !isSessionMode && state.activeView === 'preview') {
          state.activeView = 'blocks';
          renderBlocksList();
        }
        state.mobileTab = nextTab;
        updateLayoutState();
        if (nextTab === 'preview' && state.previewDirty) {
          scheduleRender(true);
        }
      };
    });
  }

  if (splitToggleBtn) {
    splitToggleBtn.onclick = () => {
      state.splitPreview = !state.splitPreview;
      writeLS(LS_SHARE_SPLIT, state.splitPreview ? '1' : '0');
      updateLayoutState();
      if (isPreviewCurrentlyVisible() && state.previewDirty) {
        scheduleRender(true);
      }
    };
  }

  if (sourceInput) {
    sourceInput.value = state.sourceMarkdown;
    sourceInput.oninput = () => {
      state.sourceMarkdown = sourceInput.value;
      state.sourceDirty = true;
      state.digestApplied = false;
      state.activePageIdx = 0;
      if (sourceHintEl) {
        sourceHintEl.textContent = '源码已修改：切回「可视选块」时将按新内容重新分块';
      }
      onContentMutated();
    };
  }

  if (btnSourceRestore) {
    btnSourceRestore.onclick = restoreFullMessageContent;
  }

  // Blocks quick action buttons
  rootEl.querySelectorAll('[data-blk-act]').forEach(btn => {
    btn.onclick = () => {
      const act = btn.dataset.blkAct;
      if (act === 'restore') {
        restoreFullMessageContent();
        return;
      }
      state.editingBlockId = null;
      if (act === 'all') {
        for (const b of state.blocks) {
          b.selected = true;
          if (b.type === 'list' && Array.isArray(b.items)) {
            b.items.forEach(it => { it.selected = true; });
          }
        }
      } else if (act === 'keypoints') {
        let hitCount = 0;
        for (const b of state.blocks) {
          const keep = !!b.isKeyPoint;
          b.selected = keep;
          if (b.type === 'list' && Array.isArray(b.items)) {
            b.items.forEach(it => { it.selected = keep; });
          }
          if (keep) hitCount++;
        }
        if (hitCount === 0) {
          for (const b of state.blocks) {
            const keep = b.type !== 'hr';
            b.selected = keep;
            if (b.type === 'list' && Array.isArray(b.items)) {
              b.items.forEach(it => { it.selected = keep; });
            }
          }
        }
      } else if (act === 'no-code') {
        for (const b of state.blocks) {
          if (b.type === 'code') b.selected = false;
        }
      } else if (act === 'clear') {
        for (const b of state.blocks) {
          b.selected = false;
          if (b.type === 'list' && Array.isArray(b.items)) {
            b.items.forEach(it => { it.selected = false; });
          }
        }
      }
      state.sourceDirty = false;
      state.activePageIdx = 0;
      renderBlocksList();
      onContentMutated();
    };
  });

  // Optional digest toggle (non-selection long replies only)
  if (digestRow) {
    digestRow.querySelectorAll('[data-dmode]').forEach(btn => {
      btn.onclick = () => {
        const dmode = btn.dataset.dmode;
        digestRow.querySelectorAll('[data-dmode]').forEach(b => b.classList.toggle('active', b === btn));
        if (dmode === 'digest' && digest && digest.wasCompacted) {
          state.blocks = parseMarkdownBlocks(digest.markdown);
          state.digestApplied = true;
          state.digestNote = '精简要点 · 原文 ' + digest.originalChars + ' 字 → ' + digest.digestChars + ' 字';
          state.sourceMarkdown = digest.markdown;
          state.sourceDirty = false;
        } else {
          state.blocks = parseMarkdownBlocks(state.activeOriginalMarkdown);
          state.digestApplied = false;
          state.digestNote = '';
          state.sourceMarkdown = state.activeOriginalMarkdown;
          state.sourceDirty = false;
        }
        state.editingBlockId = null;
        state.activePageIdx = 0;
        if (sourceInput) sourceInput.value = state.sourceMarkdown;
        renderBlocksList();
        scheduleRender(true);
      };
    });
  }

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

  // One-click redaction: operates IN-PLACE on each block & preserves all selection states (never kicks to source box)
  btnRedact.onclick = () => {
    let changedBlocks = 0;
    if (isSessionMode) {
      for (const t of state.turns) {
        const next = redactSensitiveText(t.content);
        if (next !== t.content) {
          t.content = next;
          changedBlocks++;
        }
      }
      renderTurnList();
    } else if (state.sourceDirty) {
      const nextSrc = redactSensitiveText(state.sourceMarkdown);
      if (nextSrc !== state.sourceMarkdown) {
        state.sourceMarkdown = nextSrc;
        if (sourceInput) sourceInput.value = nextSrc;
        changedBlocks++;
      }
    } else {
      for (const b of state.blocks) {
        if (redactBlockInPlace(b)) changedBlocks++;
      }
      if (state.activeView === 'source' && sourceInput) {
        state.sourceMarkdown = serializeBlocksToMarkdown(state.blocks);
        sourceInput.value = state.sourceMarkdown;
      }
      renderBlocksList();
    }

    if (!isSessionMode && state.customQuestion) {
      const nextQ = redactSensitiveText(state.customQuestion);
      if (nextQ !== state.customQuestion) {
        if (state.beforeRedactQuestion === undefined) state.beforeRedactQuestion = state.customQuestion;
        state.customQuestion = nextQ;
        changedBlocks++;
      }
    }

    state.redactedApplied = true;
    notify(changedBlocks > 0
      ? ('已完成原地脱敏（共处理 ' + changedBlocks + ' 处，已保留全部选块状态）')
      : '未检测到可脱敏的敏感凭据');
    scheduleRender(true);
  };

  // Session-mode quick selection chips
  rootEl.querySelectorAll('[data-turn-act]').forEach(btn => {
    btn.onclick = () => {
      const act = btn.dataset.turnAct;
      if (act === 'all') {
        state.turns.forEach(t => { t.selected = true; });
      } else if (act === 'ai-only') {
        state.turns.forEach(t => { t.selected = t.role !== 'user'; });
      } else if (act === 'recent3') {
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
      scheduleRender(true);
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
        if (!isSessionMode && !state.editingBlockId) {
          renderBlocksList();
        }
        scheduleRender(true);
      };
    });
  }

  // Element checkboxes
  const chkQ = $m('chkShareQuestion');
  if (chkQ) {
    chkQ.onchange = () => {
      state.includeQuestion = chkQ.checked;
      if (!state.isSelection) {
        writeLS(LS_SHARE_QUESTION, chkQ.checked ? '1' : '0');
      }
      scheduleRender(true);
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
      scheduleRender(true);
    };
  }
  if (chkT) {
    chkT.onchange = () => {
      state.showTitle = chkT.checked;
      writeLS(LS_SHARE_TITLE, chkT.checked ? '1' : '0');
      scheduleRender(true);
    };
  }
  const chkF = $m('chkShareFooter');
  if (chkF) {
    chkF.onchange = () => {
      state.showFooter = chkF.checked;
      writeLS(LS_SHARE_FOOTER, chkF.checked ? '1' : '0');
      scheduleRender(true);
    };
  }

  const getFreshRenderResult = async () => {
    if (!state.previewDirty && state.lastResult && state.lastResult.pages.length) {
      return state.lastResult;
    }
    const gen = ++state.renderGen;
    const payload = resolveActivePayload();
    const res = await renderShareCardPages(payload, {
      theme: state.theme,
      includeQuestion: state.includeQuestion,
      showHeader: state.showHeader,
      showTitle: state.showTitle,
      showFooter: state.showFooter,
      digestNote: payload.digestNote || ''
    });
    // P2-3: Guard against modal close or superseded render generation to prevent leaking ObjectURLs.
    if (isClosed || gen !== state.renderGen) {
      return res;
    }
    if (res && res.pages.length) {
      revokePreviewUrls();
      state.lastResult = res;
      state.previewDirty = false;
      state.previewUrls = res.pages.map(p => URL.createObjectURL(p.blob));
      if (state.activePageIdx >= res.pages.length) state.activePageIdx = 0;
      if (isPreviewCurrentlyVisible()) renderPreviewImage();
    }
    return res;
  };

  // P1-3: Synchronously invoke navigator.clipboard.write([new ClipboardItem({ 'image/png': promise })])
  // inside the click gesture stack so Safari & Chromium never reject with NotAllowedError.
  btnCopyImg.onclick = () => {
    if (btnCopyImg.disabled) return;
    if (!(typeof navigator !== 'undefined' && navigator.clipboard && typeof navigator.clipboard.write === 'function' && typeof window.ClipboardItem === 'function')) {
      notify('当前浏览器或非 HTTPS 环境不支持直接复制图片，请点击「下载 PNG」');
      return;
    }
    try {
      const blobPromise = (!state.previewDirty && state.lastResult && state.lastResult.pages.length)
        ? Promise.resolve((state.lastResult.pages[state.activePageIdx] || state.lastResult.pages[0]).blob)
        : getFreshRenderResult().then(res => {
          if (!res || !res.pages.length) throw new Error('无可复制图片');
          const idx = Math.max(0, Math.min(res.pages.length - 1, state.activePageIdx));
          return res.pages[idx].blob;
        });

      const clipItem = new window.ClipboardItem({ 'image/png': blobPromise });
      navigator.clipboard.write([clipItem]).then(() => {
        const pageCount = state.lastResult && state.lastResult.pages ? state.lastResult.pages.length : 1;
        notify(pageCount > 1
          ? ('已复制第 ' + (state.activePageIdx + 1) + ' 页 PNG 到剪贴板（可直接 Ctrl+V 粘贴）')
          : '已复制高清 PNG 到剪贴板（可直接 Ctrl+V 粘贴到飞书/微信）');
      }).catch(() => {
        notify('复制图片被浏览器限制（非 HTTPS 局域网常见），请点击「下载 PNG」');
      });
    } catch {
      notify('复制图片被浏览器限制（非 HTTPS 局域网常见），请点击「下载 PNG」');
    }
  };

  btnDlPng.onclick = async () => {
    if (btnDlPng.disabled) return;
    let res;
    try {
      res = await getFreshRenderResult();
    } catch (e) {
      notify('生成 PNG 失败：' + ((e && e.message) || '未知错误'));
      return;
    }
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
    if (btnCopyMd.disabled) return;
    const payload = resolveActivePayload();
    const md = formatShareMarkdownText(payload, state);
    if (onCopyText) onCopyText(md, '已复制 Markdown 文本');
  };

  btnDlMd.onclick = () => {
    if (btnDlMd.disabled) return;
    const payload = resolveActivePayload();
    const md = formatShareMarkdownText(payload, state);
    const slug = safeFileSlug((state.showHeader && state.showTitle) ? payload.sessionTitle : '');
    downloadBlob(new Blob([md], { type: 'text/markdown; charset=utf-8' }), slug + '.md');
    notify('已导出 Markdown 文件');
  };

  updateLayoutState();
  renderTurnList();
  renderBlocksList();
  scheduleRender(true);
}
