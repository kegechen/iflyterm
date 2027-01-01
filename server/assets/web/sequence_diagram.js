// Zero-dependency native Mermaid sequenceDiagram parser, layout engine,
// pure SVG renderer (no <foreignObject>), pure Canvas 2D exporter, and
// chat/Share Studio helpers for iFlyTerm Web Chat.
// Pure ES Module (runs in both Browser and Node.js without DOM).

export const SEQ_LIMITS = Object.freeze({
  MAX_SOURCE_BYTES: 65536,
  MAX_LINES: 2000,
  MAX_PARTICIPANTS: 60,
  MAX_STEPS: 400,
  MAX_NESTING_DEPTH: 12,
  MAX_ACTIVATION_DEPTH: 8,
  MAX_EXPORT_EDGE_PX: 8192,
  MAX_EXPORT_PIXELS: 24_000_000,
  MIN_EXPORT_SCALE: 0.05
});

// 12-color Morandi participant palette in high-contrast dispersed order
// Strictly 1:1 aligned with UI design spec §3.1 (WCAG 2.1 AA >= 4.83:1).
export const SEQ_PALETTE_LIGHT = Object.freeze([
  Object.freeze({ key: 'sky',     name: '晴雾蓝',   dot: '#3A84A6', bg: '#E9F1F5', border: 'rgba(58,132,166,0.30)',  fg: '#1D6485' }),
  Object.freeze({ key: 'emerald', name: '青玉绿',   dot: '#348C72', bg: '#E9F2EF', border: 'rgba(52,140,114,0.30)',  fg: '#1F6F58' }),
  Object.freeze({ key: 'indigo',  name: '雾靛蓝',   dot: '#6368B8', bg: '#EEEEF7', border: 'rgba(99,104,184,0.30)',  fg: '#464B9E' }),
  Object.freeze({ key: 'amber',   name: '暖琥珀',   dot: '#C27D2E', bg: '#F8F1E8', border: 'rgba(194,125,46,0.30)',  fg: '#9A5B13' }),
  Object.freeze({ key: 'coral',   name: '陶土橙',   dot: '#C46B52', bg: '#F9EFEC', border: 'rgba(196,107,82,0.30)',  fg: '#9E4B35' }),
  Object.freeze({ key: 'teal',    name: '松雾青',   dot: '#378B93', bg: '#E9F2F3', border: 'rgba(55,139,147,0.30)',  fg: '#1C6B72' }),
  Object.freeze({ key: 'violet',  name: '薰衣草',   dot: '#7E6BC0', bg: '#F1EFF8', border: 'rgba(126,107,192,0.30)', fg: '#5E4B9A' }),
  Object.freeze({ key: 'sage',    name: '鼠尾草',   dot: '#6A8C5D', bg: '#EFF2ED', border: 'rgba(106,140,93,0.30)',  fg: '#4A6B3E' }),
  Object.freeze({ key: 'plum',    name: '烟紫梅',   dot: '#9E649C', bg: '#F4EEF4', border: 'rgba(158,100,156,0.30)', fg: '#7B4479' }),
  Object.freeze({ key: 'rose',    name: '干枯玫瑰', dot: '#BE657B', bg: '#F8EEF0', border: 'rgba(190,101,123,0.30)', fg: '#9B445A' }),
  Object.freeze({ key: 'stone',   name: '暖沙棕',   dot: '#8F7C6C', bg: '#F3F1EF', border: 'rgba(143,124,108,0.30)', fg: '#6E5D4F' }),
  Object.freeze({ key: 'slate',   name: '冷岩灰',   dot: '#64748B', bg: '#EEF0F2', border: 'rgba(100,116,139,0.30)', fg: '#465569' })
]);

export const SEQ_PALETTE_DARK = Object.freeze([
  Object.freeze({ key: 'sky',     name: '晴雾蓝',   dot: '#5FA8CA', bg: '#1F3142', border: 'rgba(95,168,202,0.36)',  fg: '#8CC8E3' }),
  Object.freeze({ key: 'emerald', name: '青玉绿',   dot: '#5BB49A', bg: '#1E333A', border: 'rgba(91,180,154,0.36)',  fg: '#88CDB8' }),
  Object.freeze({ key: 'indigo',  name: '雾靛蓝',   dot: '#8A90DC', bg: '#262D45', border: 'rgba(138,144,220,0.36)', fg: '#B2B7EE' }),
  Object.freeze({ key: 'amber',   name: '暖琥珀',   dot: '#D49B4B', bg: '#332F2C', border: 'rgba(212,155,75,0.36)',  fg: '#E5B97A' }),
  Object.freeze({ key: 'coral',   name: '陶土橙',   dot: '#D28570', bg: '#332B33', border: 'rgba(210,133,112,0.36)', fg: '#E6A593' }),
  Object.freeze({ key: 'teal',    name: '松雾青',   dot: '#59B0B8', bg: '#1E333F', border: 'rgba(89,176,184,0.36)',  fg: '#85CCD2' }),
  Object.freeze({ key: 'violet',  name: '薰衣草',   dot: '#9E8EDB', bg: '#2A2D45', border: 'rgba(158,142,219,0.36)', fg: '#C3B5EC' }),
  Object.freeze({ key: 'sage',    name: '鼠尾草',   dot: '#85AD76', bg: '#263234', border: 'rgba(133,173,118,0.36)', fg: '#A9C89D' }),
  Object.freeze({ key: 'plum',    name: '烟紫梅',   dot: '#B980B7', bg: '#2E2B3F', border: 'rgba(185,128,183,0.36)', fg: '#D4A3D2' }),
  Object.freeze({ key: 'rose',    name: '干枯玫瑰', dot: '#CF8095', bg: '#322B39', border: 'rgba(207,128,149,0.36)', fg: '#E4A3B4' }),
  Object.freeze({ key: 'stone',   name: '暖沙棕',   dot: '#ACA093', bg: '#2C3039', border: 'rgba(172,160,147,0.36)', fg: '#CFC2B6' }),
  Object.freeze({ key: 'slate',   name: '冷岩灰',   dot: '#94A3B8', bg: '#28303F', border: 'rgba(148,163,184,0.36)', fg: '#C0CBD8' })
]);

// 26 core element tokens for Light & Dark themes (UI design spec §3.2)
export const SEQ_THEME_LIGHT = Object.freeze({
  isDark: false,
  canvasBg: '#FAFCFF',
  lifeline: '#CBD5E1',
  activationFillAlpha: 0.22,
  activationStrokeAlpha: 0.80,
  syncArrow: '#334155',
  dashedArrow: '#475569',
  failArrow: '#B91C1C',
  msgTextSolid: '#0F172A',
  msgTextDashed: '#334155',
  msgLabelBg: 'rgba(255,255,255,0.92)',
  msgLabelBorder: '#E2E8F0',
  autonumberBg: '#2563EB',
  autonumberFg: '#FFFFFF',
  noteBg: '#FFFBEB',
  noteBorder: 'rgba(217,119,6,0.42)',
  noteFold: '#FDE68A',
  noteText: '#78350F',
  groupCondText: '#334155',
  titleText: '#0F172A',
  mutedText: '#64748B',
  shareCardBg: '#FFFFFF',
  shareCardBorder: '#E2E8F0',
  rectAlphaMax: 0.10,
  groups: Object.freeze({
    loop:     Object.freeze({ tagFg: '#1D4ED8', tagBg: '#E0ECFF', border: 'rgba(37,99,235,0.34)',   fill: 'rgba(37,99,235,0.04)' }),
    opt:      Object.freeze({ tagFg: '#1D4ED8', tagBg: '#E0ECFF', border: 'rgba(37,99,235,0.34)',   fill: 'rgba(37,99,235,0.04)' }),
    alt:      Object.freeze({ tagFg: '#5E4B9A', tagBg: '#EFEAFA', border: 'rgba(126,107,192,0.38)', fill: 'rgba(126,107,192,0.045)' }),
    break:    Object.freeze({ tagFg: '#5E4B9A', tagBg: '#EFEAFA', border: 'rgba(126,107,192,0.38)', fill: 'rgba(126,107,192,0.045)' }),
    par:      Object.freeze({ tagFg: '#1C6B72', tagBg: '#E2F3F5', border: 'rgba(55,139,147,0.36)',  fill: 'rgba(55,139,147,0.04)' }),
    critical: Object.freeze({ tagFg: '#B91C1C', tagBg: '#FEECEC', border: 'rgba(220,38,38,0.36)',   fill: 'rgba(220,38,38,0.04)' })
  }),
  palette: SEQ_PALETTE_LIGHT
});

export const SEQ_THEME_DARK = Object.freeze({
  isDark: true,
  canvasBg: '#0E1525',
  lifeline: '#334155',
  activationFillAlpha: 0.28,
  activationStrokeAlpha: 0.85,
  syncArrow: '#94A3B8',
  dashedArrow: '#7F93AD',
  failArrow: '#F87171',
  msgTextSolid: '#E8EEF7',
  msgTextDashed: '#CBD5E1',
  msgLabelBg: 'rgba(22,32,51,0.92)',
  msgLabelBorder: 'rgba(51,65,85,0.55)',
  autonumberBg: '#60A5FA',
  autonumberFg: '#0B1120',
  noteBg: '#292214',
  noteBorder: 'rgba(245,158,11,0.45)',
  noteFold: '#453618',
  noteText: '#FDE68A',
  groupCondText: '#CBD5E1',
  titleText: '#F8FAFC',
  mutedText: '#94A3B8',
  shareCardBg: '#131B2E',
  shareCardBorder: '#24324D',
  rectAlphaMax: 0.16,
  groups: Object.freeze({
    loop:     Object.freeze({ tagFg: '#93C5FD', tagBg: '#1B2D4F', border: 'rgba(96,165,250,0.38)',  fill: 'rgba(59,130,246,0.07)' }),
    opt:      Object.freeze({ tagFg: '#93C5FD', tagBg: '#1B2D4F', border: 'rgba(96,165,250,0.38)',  fill: 'rgba(59,130,246,0.07)' }),
    alt:      Object.freeze({ tagFg: '#C3B5EC', tagBg: '#262040', border: 'rgba(158,142,219,0.40)', fill: 'rgba(158,142,219,0.075)' }),
    break:    Object.freeze({ tagFg: '#C3B5EC', tagBg: '#262040', border: 'rgba(158,142,219,0.40)', fill: 'rgba(158,142,219,0.075)' }),
    par:      Object.freeze({ tagFg: '#85CCD2', tagBg: '#173038', border: 'rgba(89,176,184,0.38)',  fill: 'rgba(89,176,184,0.07)' }),
    critical: Object.freeze({ tagFg: '#FCA5A5', tagBg: '#3A1D24', border: 'rgba(248,113,113,0.40)', fill: 'rgba(239,68,68,0.075)' })
  }),
  palette: SEQ_PALETTE_DARK
});

const FONT_SANS = '"Microsoft YaHei", "PingFang SC", "Noto Sans SC", -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif';

const ALLOWED_FENCE_LANGS = new Set(['', 'mermaid', 'mmd', 'sequence', 'sequencediagram']);

// Arrow tokens partitioned by priority tiers:
// Tier 1 (3+ chars), Tier 2 (2-char non-x), Tier 3 (-x last so hyphenated IDs like linux-x64->>win-x64 never mis-split).
const ARROW_TIERS = [
  [
    { token: '<<-->>', dashed: true,  head: 'filled', bidirectional: true },
    { token: '<<->>',  dashed: false, head: 'filled', bidirectional: true },
    { token: '-->>',   dashed: true,  head: 'filled', bidirectional: false },
    { token: '->>',    dashed: false, head: 'filled', bidirectional: false },
    { token: '--x',    dashed: true,  head: 'cross',  bidirectional: false },
    { token: '--)',    dashed: true,  head: 'async',  bidirectional: false },
    { token: '-->',    dashed: true,  head: 'open',   bidirectional: false }
  ],
  [
    { token: '->',     dashed: false, head: 'open',   bidirectional: false },
    { token: '-)',     dashed: false, head: 'async',  bidirectional: false }
  ],
  [
    { token: '-x',     dashed: false, head: 'cross',  bidirectional: false }
  ]
];

const NAMED_RECT_COLORS = Object.freeze({
  red: [220, 38, 38],
  blue: [37, 99, 235],
  green: [22, 163, 74],
  yellow: [234, 179, 8],
  amber: [217, 119, 6],
  orange: [234, 88, 12],
  purple: [126, 107, 192],
  violet: [126, 107, 192],
  pink: [190, 101, 123],
  cyan: [55, 139, 147],
  teal: [55, 139, 147],
  gray: [100, 116, 139],
  grey: [100, 116, 139],
  lightblue: [58, 132, 166],
  lightgreen: [52, 140, 114],
  lightyellow: [217, 155, 75],
  lavender: [126, 107, 192]
});

// Strictly linear-time regexes (zero catastrophic backtracking on 64KB adversarial inputs)
const RGB_COLOR_RE = /^rgba?\(\s*(\d{1,3})\s*,\s*(\d{1,3})\s*,\s*(\d{1,3})(?:\s*,\s*(\d+(?:\.\d+)?|\.\d+))?\s*\)$/i;
const HEX_COLOR_RE = /^#([0-9a-f]{3}|[0-9a-f]{6}|[0-9a-f]{8})$/i;
const NOTE_LINE_RE = /^note\s+(left\s+of|right\s+of|over)\s+([^:]+):(.*)$/i;

export function getSeqTheme(isDark) {
  return isDark ? SEQ_THEME_DARK : SEQ_THEME_LIGHT;
}

export function escapeXml(str) {
  return String(str == null ? '' : str)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

function hexToRgba(hex, alpha) {
  const clean = String(hex || '').replace('#', '').trim();
  if (clean.length !== 6) return `rgba(100,116,139,${alpha})`;
  const r = parseInt(clean.slice(0, 2), 16);
  const g = parseInt(clean.slice(2, 4), 16);
  const b = parseInt(clean.slice(4, 6), 16);
  if (!Number.isFinite(r) || !Number.isFinite(g) || !Number.isFinite(b)) {
    return `rgba(100,116,139,${alpha})`;
  }
  return `rgba(${r},${g},${b},${alpha})`;
}

export function parseRectColor(raw, isDark) {
  const maxAlpha = isDark ? SEQ_THEME_DARK.rectAlphaMax : SEQ_THEME_LIGHT.rectAlphaMax;
  const fallback = isDark ? `rgba(96,165,250,${maxAlpha})` : `rgba(37,99,235,${maxAlpha})`;
  const s = String(raw || '').trim();
  if (!s || s.length > 64) return fallback;

  const rgbMatch = RGB_COLOR_RE.exec(s);
  if (rgbMatch) {
    const r = Math.min(255, Math.max(0, parseInt(rgbMatch[1], 10)));
    const g = Math.min(255, Math.max(0, parseInt(rgbMatch[2], 10)));
    const b = Math.min(255, Math.max(0, parseInt(rgbMatch[3], 10)));
    const aRaw = rgbMatch[4] !== undefined ? parseFloat(rgbMatch[4]) : maxAlpha;
    const a = Math.min(maxAlpha, Math.max(0.02, Number.isFinite(aRaw) ? aRaw : maxAlpha));
    return `rgba(${r},${g},${b},${Number(a.toFixed(3))})`;
  }

  const hexMatch = HEX_COLOR_RE.exec(s);
  if (hexMatch) {
    let h = hexMatch[1];
    if (h.length === 3) {
      h = h[0] + h[0] + h[1] + h[1] + h[2] + h[2];
    }
    const r = parseInt(h.slice(0, 2), 16);
    const g = parseInt(h.slice(2, 4), 16);
    const b = parseInt(h.slice(4, 6), 16);
    let a = maxAlpha;
    if (h.length === 8) {
      const parsedA = parseInt(h.slice(6, 8), 16) / 255;
      a = Math.min(maxAlpha, Math.max(0.02, parsedA));
    }
    return `rgba(${r},${g},${b},${Number(a.toFixed(3))})`;
  }

  const named = NAMED_RECT_COLORS[s.toLowerCase()];
  if (named) {
    return `rgba(${named[0]},${named[1]},${named[2]},${maxAlpha})`;
  }
  return fallback;
}

function splitLabelBreaks(raw) {
  const s = String(raw == null ? '' : raw).trim();
  if (!s) return [''];
  return s
    .replace(/\\n/g, '\n')
    .split(/<br\s*\/?>|\n/gi)
    .map(part => part.trim());
}

function utf8ByteLength(str) {
  if (typeof TextEncoder !== 'undefined') {
    return new TextEncoder().encode(str).length;
  }
  let bytes = 0;
  for (let i = 0; i < str.length; i++) {
    const code = str.charCodeAt(i);
    if (code < 0x80) bytes += 1;
    else if (code < 0x800) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff) {
      bytes += 4;
      i++;
    } else bytes += 3;
  }
  return bytes;
}

function isValidParticipantId(id, allowSingleSpaces) {
  if (!id || id.length > 120) return false;
  if (id.indexOf(':') >= 0 || id.indexOf('\n') >= 0 || id.indexOf('\r') >= 0) return false;
  if (!allowSingleSpaces && /\s/.test(id)) return false;
  if (allowSingleSpaces && /\s{2,}|\t/.test(id)) return false;
  return true;
}

function isWsChar(code) {
  return code === 32 || code === 9;
}

function trimmedSlice(str, start, end) {
  let s = start;
  let e = end;
  while (s < e && isWsChar(str.charCodeAt(s))) s++;
  while (e > s && isWsChar(str.charCodeAt(e - 1))) e--;
  return str.slice(s, e);
}

/**
 * Detects whether a fenced code block (with optional language tag) is a Mermaid sequenceDiagram.
 */
export function isSequenceDiagramBlock(lang, code) {
  if (typeof code !== 'string') return false;
  const normLang = String(lang == null ? '' : lang).trim().toLowerCase();
  if (!ALLOWED_FENCE_LANGS.has(normLang)) return false;
  if (code.length === 0 || code.length > SEQ_LIMITS.MAX_SOURCE_BYTES * 2) return false;

  const normalized = code.replace(/\r\n/g, '\n').replace(/\r/g, '\n');
  let start = 0;
  let checked = 0;
  while (start < normalized.length && checked < 60) {
    const nl = normalized.indexOf('\n', start);
    const line = (nl >= 0 ? normalized.slice(start, nl) : normalized.slice(start)).trim();
    start = nl >= 0 ? nl + 1 : normalized.length;
    checked++;
    if (!line || line.startsWith('%%')) continue;
    return /^sequenceDiagram(?:\s|$|%%)/.test(line);
  }
  return false;
}

/**
 * Linear-time zero-copy cursor matcher for message lines.
 * Priority: Tier 1 (3+ char arrows) -> Tier 2 (-> / -)) -> Tier 3 (-x).
 * For Tier 3 (-x), prefers whitespace-delimited or already-declared participant boundaries
 * so hyphenated IDs like `linux-x64->>win-x64: connect` or `linux-x64 -x win-x64: err` never mis-split.
 */
function matchMessageLine(line, declaredIds) {
  const colonIdx = line.indexOf(':');
  const hasColon = colonIdx >= 0;
  const headEnd = hasColon ? colonIdx : line.length;
  if (headEnd < 4) return null;

  const allowSpaces = hasColon;

  function evaluateCandidate(pos, tok) {
    if (pos <= 0) return null;
    const fromId = trimmedSlice(line, 0, pos);
    if (!isValidParticipantId(fromId, allowSpaces)) return null;

    let afterPos = pos + tok.token.length;
    while (afterPos < headEnd && isWsChar(line.charCodeAt(afterPos))) afterPos++;
    let activateDelta = 0;
    if (afterPos < headEnd) {
      const c = line.charCodeAt(afterPos);
      if (c === 43 /* + */) {
        activateDelta = 1;
        afterPos++;
      } else if (c === 45 /* - */) {
        activateDelta = -1;
        afterPos++;
      }
    }
    const toId = trimmedSlice(line, afterPos, headEnd);
    if (!isValidParticipantId(toId, allowSpaces)) return null;

    const leftWs = pos > 0 && isWsChar(line.charCodeAt(pos - 1));
    const rightWs = (pos + tok.token.length) < headEnd && isWsChar(line.charCodeAt(pos + tok.token.length));
    const knownBoth = declaredIds && declaredIds.has(fromId) && declaredIds.has(toId);
    const knownEither = declaredIds && (declaredIds.has(fromId) || declaredIds.has(toId));
    const score =
      (knownBoth ? 8 : (knownEither ? 4 : 0)) +
      (leftWs && rightWs ? 3 : ((leftWs || rightWs) ? 1 : 0));

    return {
      pos,
      score,
      from: fromId,
      to: toId,
      dashed: tok.dashed,
      head: tok.head,
      bidirectional: tok.bidirectional,
      activateDelta,
      text: hasColon ? line.slice(colonIdx + 1).trim() : ''
    };
  }

  for (let t = 0; t < ARROW_TIERS.length; t++) {
    const tier = ARROW_TIERS[t];
    let best = null;

    for (let k = 0; k < tier.length; k++) {
      const tok = tier[k];
      let fromIdx = 1;
      while (fromIdx < headEnd) {
        const pos = line.indexOf(tok.token, fromIdx);
        if (pos < 0 || pos + tok.token.length >= headEnd) break;
        fromIdx = pos + 1;

        // Avoid matching a shorter token that is actually the suffix of a longer arrow (e.g. `->` inside `-->` or `->>`)
        if (tok.token === '->' && (line.charCodeAt(pos - 1) === 45 || line.charCodeAt(pos + 2) === 62)) continue;
        if (tok.token === '-)' && line.charCodeAt(pos - 1) === 45) continue;
        if (tok.token === '-x' && line.charCodeAt(pos - 1) === 45) continue;
        if (tok.token === '-->' && line.charCodeAt(pos + 3) === 62) continue;
        if (tok.token === '->>' && line.charCodeAt(pos - 1) === 45) continue;

        const cand = evaluateCandidate(pos, tok);
        if (!cand) continue;

        if (!best || cand.score > best.score || (cand.score === best.score && cand.pos < best.pos)) {
          best = cand;
        }
      }
    }

    if (best) return best;
  }

  return null;
}

/**
 * Parses Mermaid sequenceDiagram source into a normalized AST.
 * Never throws; enforces hard limits (64KB / 60 participants / 400 steps / 12 nesting / 8 activations)
 * and returns explicit structured failure info so callers can gracefully fall back to source code.
 */
export function parseSequenceDiagram(source, options = {}) {
  try {
    const closed = options.closed !== false;
    if (!closed) {
      return {
        ok: false,
        reason: 'unclosed',
        errorLine: 0,
        errorMessage: '时序图代码块尚未闭合'
      };
    }

    if (typeof source !== 'string') {
      return {
        ok: false,
        reason: 'not_sequence',
        errorLine: 1,
        errorMessage: '源码为空或类型无效'
      };
    }

    if (utf8ByteLength(source) > SEQ_LIMITS.MAX_SOURCE_BYTES) {
      return {
        ok: false,
        reason: 'limit_exceeded',
        errorLine: 1,
        errorMessage: `源码超出 ${SEQ_LIMITS.MAX_SOURCE_BYTES / 1024}KB 安全上限`
      };
    }

    const rawLines = source.replace(/\r\n/g, '\n').replace(/\r/g, '\n').split('\n');
    if (rawLines.length > SEQ_LIMITS.MAX_LINES) {
      return {
        ok: false,
        reason: 'limit_exceeded',
        errorLine: SEQ_LIMITS.MAX_LINES,
        errorMessage: `行数超出 ${SEQ_LIMITS.MAX_LINES} 行安全上限`
      };
    }

    const participants = [];
    const participantMap = new Map();
    const events = [];
    const groups = [];
    const groupStack = [];
    const activationStacks = new Map();
    const activations = [];

    let headerSeen = false;
    let autonumber = false;
    let autonumberStart = 1;
    let autonumberStep = 1;
    let currentAutoNum = 1;
    let title = '';
    let stepCount = 0;
    let messageCount = 0;

    function ensureParticipant(id, kind = 'participant', explicitLabel = null) {
      if (!id) return null;
      const existing = participantMap.get(id);
      if (existing) {
        if (explicitLabel !== null) {
          existing.label = explicitLabel;
          existing.labelLines = splitLabelBreaks(explicitLabel);
        }
        if (kind === 'actor') {
          existing.kind = 'actor';
        }
        return existing;
      }
      if (participants.length >= SEQ_LIMITS.MAX_PARTICIPANTS) {
        return null;
      }
      const label = explicitLabel !== null ? explicitLabel : id;
      const entry = {
        id,
        kind,
        label,
        labelLines: splitLabelBreaks(label),
        index: participants.length,
        colorIndex: participants.length % 12
      };
      participants.push(entry);
      participantMap.set(id, entry);
      return entry;
    }

    function pushActivation(id, eventIndex) {
      let stack = activationStacks.get(id);
      if (!stack) {
        stack = [];
        activationStacks.set(id, stack);
      }
      if (stack.length >= SEQ_LIMITS.MAX_ACTIVATION_DEPTH) return false;
      stack.push({
        participantId: id,
        startEventIndex: eventIndex,
        depth: stack.length
      });
      return true;
    }

    function popActivation(id, eventIndex) {
      const stack = activationStacks.get(id);
      if (!stack || stack.length === 0) return;
      const top = stack.pop();
      activations.push({
        participantId: id,
        startEventIndex: top.startEventIndex,
        endEventIndex: Math.max(top.startEventIndex, eventIndex),
        depth: top.depth
      });
    }

    for (let i = 0; i < rawLines.length; i++) {
      const lineNo = i + 1;
      const trimmed = rawLines[i].trim();
      // Only treat full-line %% comments as comments so message bodies like "100%%20ok" stay intact
      if (!trimmed || trimmed.startsWith('%%')) continue;

      if (!headerSeen) {
        if (/^sequenceDiagram(?:\s|$|%%)/.test(trimmed)) {
          headerSeen = true;
          continue;
        }
        return {
          ok: false,
          reason: 'not_sequence',
          errorLine: lineNo,
          errorMessage: `第 ${lineNo} 行未以 sequenceDiagram 开头`
        };
      }

      const titleMatch = /^title(?:\s*:\s*|\s+)(.+)$/i.exec(trimmed);
      if (titleMatch) {
        title = titleMatch[1].trim();
        continue;
      }
      if (/^accTitle\s*:/i.test(trimmed) || /^accDescr\s*:/i.test(trimmed)) {
        continue;
      }

      const autoMatch = /^autonumber(?:\s+(\d+)(?:\s+(\d+))?)?$/i.exec(trimmed);
      if (autoMatch) {
        autonumber = true;
        autonumberStart = autoMatch[1] ? parseInt(autoMatch[1], 10) : 1;
        autonumberStep = autoMatch[2] ? parseInt(autoMatch[2], 10) : 1;
        currentAutoNum = autonumberStart;
        continue;
      }

      if (/^destroy\s+.+$/i.test(trimmed)) {
        continue;
      }

      // participant / actor declaration (supports single-spaced IDs consistently with message/note/activate)
      const declHead = /^(?:create\s+)?(participant|actor)\s+(.+)$/i.exec(trimmed);
      if (declHead) {
        const kind = declHead[1].toLowerCase();
        const rest = declHead[2].trim();
        const asMatch = /\s+as\s+/i.exec(rest);
        const id = (asMatch ? rest.slice(0, asMatch.index) : rest).trim();
        const alias = asMatch ? rest.slice(asMatch.index + asMatch[0].length).trim() : null;
        if (!isValidParticipantId(id, true)) {
          return {
            ok: false,
            reason: 'syntax_error',
            errorLine: lineNo,
            errorMessage: `第 ${lineNo} 行参与者名称非法`
          };
        }
        if (!ensureParticipant(id, kind, alias)) {
          return {
            ok: false,
            reason: 'limit_exceeded',
            errorLine: lineNo,
            errorMessage: `参与者数量超出 ${SEQ_LIMITS.MAX_PARTICIPANTS} 个上限`
          };
        }
        continue;
      }

      // activate / deactivate (anchors to last emitted event so `A->>B` + `activate B` aligns with `A->>+B`)
      const actMatch = /^(activate|deactivate)\s+(.+)$/i.exec(trimmed);
      if (actMatch) {
        const op = actMatch[1].toLowerCase();
        const id = actMatch[2].trim();
        if (!isValidParticipantId(id, true)) {
          return {
            ok: false,
            reason: 'syntax_error',
            errorLine: lineNo,
            errorMessage: `第 ${lineNo} 行 ${op} 目标参与者非法`
          };
        }
        if (!ensureParticipant(id)) {
          return {
            ok: false,
            reason: 'limit_exceeded',
            errorLine: lineNo,
            errorMessage: `参与者数量超出 ${SEQ_LIMITS.MAX_PARTICIPANTS} 个上限`
          };
        }
        const anchorIdx = Math.max(0, events.length - 1);
        if (op === 'activate') {
          if (!pushActivation(id, anchorIdx)) {
            return {
              ok: false,
              reason: 'limit_exceeded',
              errorLine: lineNo,
              errorMessage: `第 ${lineNo} 行激活嵌套超过 ${SEQ_LIMITS.MAX_ACTIVATION_DEPTH} 层上限`
            };
          }
        } else {
          popActivation(id, anchorIdx);
        }
        continue;
      }

      // Group start: loop / alt / opt / par / critical / break / rect
      const groupStartMatch = /^(loop|alt|opt|par|critical|break|rect)(?:\s+(.*))?$/i.exec(trimmed);
      if (groupStartMatch) {
        if (groupStack.length >= SEQ_LIMITS.MAX_NESTING_DEPTH) {
          return {
            ok: false,
            reason: 'limit_exceeded',
            errorLine: lineNo,
            errorMessage: `第 ${lineNo} 行分组嵌套超过 ${SEQ_LIMITS.MAX_NESTING_DEPTH} 层上限`
          };
        }
        const kind = groupStartMatch[1].toLowerCase();
        const label = (groupStartMatch[2] || '').trim();
        const groupObj = {
          id: groups.length,
          kind,
          label,
          depth: groupStack.length,
          startEventIndex: events.length,
          endEventIndex: -1,
          dividers: [],
          lineNo
        };
        groups.push(groupObj);
        groupStack.push(groupObj);
        events.push({
          kind: 'groupStart',
          groupId: groupObj.id,
          depth: groupObj.depth,
          lineNo
        });
        continue;
      }

      // Group divider: else / and / option
      const dividerMatch = /^(else|and|option)(?:\s+(.*))?$/i.exec(trimmed);
      if (dividerMatch) {
        const divKind = dividerMatch[1].toLowerCase();
        const divLabel = (dividerMatch[2] || '').trim();
        const top = groupStack[groupStack.length - 1];
        const validParent =
          top && (
            (divKind === 'else' && top.kind === 'alt') ||
            (divKind === 'and' && top.kind === 'par') ||
            (divKind === 'option' && top.kind === 'critical')
          );
        if (!validParent) {
          return {
            ok: false,
            reason: 'syntax_error',
            errorLine: lineNo,
            errorMessage: `第 ${lineNo} 行 ${divKind} 缺少匹配的父分组`
          };
        }
        top.dividers.push({
          kind: divKind,
          label: divLabel,
          eventIndex: events.length,
          lineNo
        });
        events.push({
          kind: 'groupDivider',
          groupId: top.id,
          dividerKind: divKind,
          label: divLabel,
          depth: top.depth,
          lineNo
        });
        continue;
      }

      if (/^end$/i.test(trimmed)) {
        if (groupStack.length === 0) {
          return {
            ok: false,
            reason: 'syntax_error',
            errorLine: lineNo,
            errorMessage: `第 ${lineNo} 行存在多余的 end`
          };
        }
        const closedGroup = groupStack.pop();
        closedGroup.endEventIndex = events.length;
        events.push({
          kind: 'groupEnd',
          groupId: closedGroup.id,
          depth: closedGroup.depth,
          lineNo
        });
        continue;
      }

      // Note (linear-time NOTE_LINE_RE, zero quadratic backtracking)
      const noteMatch = NOTE_LINE_RE.exec(trimmed);
      if (noteMatch) {
        if (stepCount >= SEQ_LIMITS.MAX_STEPS) {
          return {
            ok: false,
            reason: 'limit_exceeded',
            errorLine: lineNo,
            errorMessage: `步骤数量超出 ${SEQ_LIMITS.MAX_STEPS} 步上限`
          };
        }
        const posRaw = noteMatch[1].toLowerCase().replace(/\s+/g, ' ');
        const pos = posRaw === 'left of' ? 'left' : (posRaw === 'right of' ? 'right' : 'over');
        const targets = noteMatch[2].split(',').map(t => t.trim()).filter(Boolean);
        if (
          targets.length === 0 ||
          (pos !== 'over' && targets.length > 1) ||
          targets.length > 2 ||
          targets.some(tid => !isValidParticipantId(tid, true))
        ) {
          return {
            ok: false,
            reason: 'syntax_error',
            errorLine: lineNo,
            errorMessage: `第 ${lineNo} 行 Note 目标参与者语法错误`
          };
        }
        for (const tid of targets) {
          if (!ensureParticipant(tid)) {
            return {
              ok: false,
              reason: 'limit_exceeded',
              errorLine: lineNo,
              errorMessage: `参与者数量超出 ${SEQ_LIMITS.MAX_PARTICIPANTS} 个上限`
            };
          }
        }
        const text = noteMatch[3].trim();
        stepCount++;
        events.push({
          kind: 'note',
          position: pos,
          from: targets[0],
          to: targets[targets.length - 1],
          text,
          lines: splitLabelBreaks(text),
          lineNo
        });
        continue;
      }

      const msg = matchMessageLine(trimmed, participantMap);
      if (msg) {
        if (stepCount >= SEQ_LIMITS.MAX_STEPS) {
          return {
            ok: false,
            reason: 'limit_exceeded',
            errorLine: lineNo,
            errorMessage: `步骤数量超出 ${SEQ_LIMITS.MAX_STEPS} 步上限`
          };
        }
        if (!ensureParticipant(msg.from) || !ensureParticipant(msg.to)) {
          return {
            ok: false,
            reason: 'limit_exceeded',
            errorLine: lineNo,
            errorMessage: `参与者数量超出 ${SEQ_LIMITS.MAX_PARTICIPANTS} 个上限`
          };
        }
        const eventIdx = events.length;
        const number = autonumber ? currentAutoNum : null;
        if (autonumber) currentAutoNum += autonumberStep;
        stepCount++;
        messageCount++;
        events.push({
          kind: 'message',
          from: msg.from,
          to: msg.to,
          isSelf: msg.from === msg.to,
          dashed: msg.dashed,
          head: msg.head,
          bidirectional: msg.bidirectional,
          text: msg.text,
          lines: msg.text ? splitLabelBreaks(msg.text) : [],
          number,
          lineNo
        });
        if (msg.activateDelta === 1) {
          if (!pushActivation(msg.to, eventIdx)) {
            return {
              ok: false,
              reason: 'limit_exceeded',
              errorLine: lineNo,
              errorMessage: `第 ${lineNo} 行激活嵌套超过 ${SEQ_LIMITS.MAX_ACTIVATION_DEPTH} 层上限`
            };
          }
        } else if (msg.activateDelta === -1) {
          popActivation(msg.from, eventIdx);
        }
        continue;
      }

      return {
        ok: false,
        reason: 'syntax_error',
        errorLine: lineNo,
        errorMessage: `第 ${lineNo} 行无法解析的语法: ${trimmed.slice(0, 48)}`
      };
    }

    if (!headerSeen) {
      return {
        ok: false,
        reason: 'not_sequence',
        errorLine: 1,
        errorMessage: '未找到 sequenceDiagram 声明'
      };
    }

    if (groupStack.length > 0) {
      const unclosed = groupStack[groupStack.length - 1];
      return {
        ok: false,
        reason: 'syntax_error',
        errorLine: unclosed.lineNo,
        errorMessage: `第 ${unclosed.lineNo} 行的 ${unclosed.kind} 分组缺少闭合 end`
      };
    }

    if (participants.length === 0 || stepCount === 0) {
      return {
        ok: false,
        reason: 'empty',
        errorLine: 1,
        errorMessage: '时序图缺少有效的交互步骤'
      };
    }

    const lastIdx = Math.max(0, events.length - 1);
    for (const [id, stack] of activationStacks.entries()) {
      while (stack.length > 0) {
        const top = stack.pop();
        activations.push({
          participantId: id,
          startEventIndex: top.startEventIndex,
          endEventIndex: Math.max(top.startEventIndex, lastIdx),
          depth: top.depth
        });
      }
    }

    return {
      ok: true,
      reason: 'ok',
      errorLine: 0,
      errorMessage: '',
      diagram: {
        title,
        autonumber,
        participants,
        events,
        groups,
        activations,
        participantCount: participants.length,
        stepCount,
        messageCount
      }
    };
  } catch (err) {
    return {
      ok: false,
      reason: 'syntax_error',
      errorLine: 0,
      errorMessage: err && err.message ? String(err.message) : '解析异常'
    };
  }
}

// --- Text measurement & line wrapping (pure JS, no DOM dependency) ---

function isWideChar(code) {
  return (
    (code >= 0x1100 && code <= 0x115f) ||
    (code >= 0x2e80 && code <= 0xa4cf) ||
    (code >= 0xac00 && code <= 0xd7a3) ||
    (code >= 0xf900 && code <= 0xfaff) ||
    (code >= 0xfe10 && code <= 0xfe6f) ||
    (code >= 0xff00 && code <= 0xff60) ||
    (code >= 0xffe0 && code <= 0xffe6)
  );
}

export function estimateTextWidth(text, fontSize = 12, bold = false) {
  const s = String(text == null ? '' : text);
  if (!s) return 0;
  let units = 0;
  for (let i = 0; i < s.length; i++) {
    const code = s.charCodeAt(i);
    if (isWideChar(code)) {
      units += 1.02;
    } else if (code >= 0xd800 && code <= 0xdbff) {
      units += 1.15;
      i++;
    } else if (code === 32) {
      units += 0.30;
    } else if ('ijlI1.,!|:\';`'.indexOf(s[i]) >= 0) {
      units += 0.32;
    } else if ('mwMW@#%&'.indexOf(s[i]) >= 0) {
      units += 0.82;
    } else if (code >= 65 && code <= 90) {
      units += 0.68;
    } else {
      units += 0.56;
    }
  }
  return units * fontSize * (bold ? 1.05 : 1.0);
}

function truncateTextToWidth(text, maxWidth, fontSize, bold, measureFn) {
  if (!text) return '';
  if (maxWidth <= 0) return '';
  if (measureFn(text, fontSize, bold) <= maxWidth) return text;
  let lo = 0;
  let hi = text.length;
  while (lo < hi) {
    const mid = (lo + hi + 1) >> 1;
    if (measureFn(text.slice(0, mid) + '…', fontSize, bold) <= maxWidth) lo = mid;
    else hi = mid - 1;
  }
  return lo > 0 ? text.slice(0, lo).trimEnd() + '…' : '…';
}

function wrapSingleLine(line, maxWidth, fontSize, bold, measureFn) {
  const text = String(line == null ? '' : line);
  if (!text) return [''];
  if (measureFn(text, fontSize, bold) <= maxWidth) return [text];

  const out = [];
  let cur = '';
  let lastBreakIdx = -1;

  for (let i = 0; i < text.length; i++) {
    const ch = text[i];
    const next = cur + ch;
    if (measureFn(next, fontSize, bold) <= maxWidth || cur.length === 0) {
      cur = next;
      if (ch === ' ' || ch === '/' || ch === '-' || ch === '_' || ch === ',' || ch === '.') {
        lastBreakIdx = cur.length;
      }
    } else {
      if (lastBreakIdx > 0 && lastBreakIdx < cur.length && cur.length - lastBreakIdx <= 14) {
        out.push(cur.slice(0, lastBreakIdx).trimEnd());
        cur = cur.slice(lastBreakIdx).trimStart() + ch;
      } else {
        out.push(cur.trimEnd());
        cur = ch === ' ' ? '' : ch;
      }
      lastBreakIdx = -1;
    }
  }
  if (cur) out.push(cur.trimEnd());
  return out.length ? out : [''];
}

function wrapTextLines(rawLines, maxWidth, fontSize, bold, maxLines = 0, measureFn = estimateTextWidth) {
  const result = [];
  for (const raw of rawLines) {
    const wrapped = wrapSingleLine(raw, maxWidth, fontSize, bold, measureFn);
    for (const w of wrapped) result.push(w);
  }
  if (maxLines > 0 && result.length > maxLines) {
    const kept = result.slice(0, maxLines);
    kept[maxLines - 1] = truncateTextToWidth(kept[maxLines - 1], maxWidth, fontSize, bold, measureFn);
    return kept;
  }
  return result;
}

// --- Core Layout Engine (shared by SVG, Canvas 2D, and Share Studio) ---

export function layoutSequenceDiagram(diagram, options = {}) {
  const compact = Boolean(options.compact);
  const measureFn = typeof options.measureText === 'function' ? options.measureText : estimateTextWidth;

  // Compact dimensions strictly aligned with §4.3 (maxBoxW=78, colGap=12)
  const pad = compact ? 12 : 16;
  const pFontSize = compact ? 11 : 12.5;
  const msgFontSize = compact ? 10.5 : 12;
  const noteFontSize = compact ? 10.5 : 11.5;
  const minBoxW = compact ? 58 : 88;
  const maxBoxW = compact ? 78 : 148;
  const minBoxH = compact ? 34 : 38;
  const boxPadX = compact ? 8 : 14;
  const boxPadY = 8;
  const pLineH = compact ? 14.5 : 16;
  const actorIconH = 26;
  const baseColGap = compact ? 12 : 28;
  const baseColPitchMin = compact ? 84 : 148;
  const maxPairPitch = compact ? 156 : 260;

  const pIndexById = new Map();
  diagram.participants.forEach((p, idx) => pIndexById.set(p.id, idx));

  // 1. Measure participant boxes (uniform height across all boxes)
  let maxBoxWMeasured = minBoxW;
  let maxBoxHMeasured = minBoxH;
  const pLayouts = diagram.participants.map(p => {
    const wrapped = wrapTextLines(p.labelLines, maxBoxW - boxPadX * 2, pFontSize, true, 3, measureFn);
    let textW = 0;
    for (const l of wrapped) textW = Math.max(textW, measureFn(l, pFontSize, true));
    const boxW = Math.max(minBoxW, Math.min(maxBoxW, Math.ceil(textW + boxPadX * 2)));
    const contentH = wrapped.length * pLineH + boxPadY * 2 + (p.kind === 'actor' ? actorIconH : 3);
    const boxH = Math.max(minBoxH, Math.ceil(contentH));
    maxBoxWMeasured = Math.max(maxBoxWMeasured, boxW);
    maxBoxHMeasured = Math.max(maxBoxHMeasured, boxH);
    return {
      ...p,
      wrappedLines: wrapped,
      boxW,
      boxH: 0,
      cx: 0,
      topY: 0,
      bottomY: 0
    };
  });
  for (const pl of pLayouts) pl.boxH = maxBoxHMeasured;

  // 2. Dynamic column spacing
  const n = pLayouts.length;
  const defaultPitch = Math.max(maxBoxWMeasured + baseColGap, baseColPitchMin);
  const pairPitches = new Array(Math.max(0, n - 1)).fill(defaultPitch);

  for (const ev of diagram.events) {
    if (ev.kind === 'message' && !ev.isSelf && ev.lines.length > 0) {
      const i1 = pIndexById.get(ev.from);
      const i2 = pIndexById.get(ev.to);
      if (i1 === undefined || i2 === undefined) continue;
      if (Math.abs(i2 - i1) === 1) {
        const pairIdx = Math.min(i1, i2);
        const badgeExtra = ev.number !== null ? 24 : 0;
        let longestTokenW = 0;
        let naturalLineW = 0;
        for (const rawLine of ev.lines) {
          naturalLineW = Math.max(naturalLineW, measureFn(rawLine, msgFontSize, false));
          const tokens = rawLine.split(/\s+/);
          for (const tok of tokens) {
            longestTokenW = Math.max(longestTokenW, measureFn(tok, msgFontSize, false));
          }
        }
        const naturalW = naturalLineW + badgeExtra + 28;
        const desired = Math.min(
          maxPairPitch,
          Math.max(pairPitches[pairIdx], Math.min(naturalW, Math.max(defaultPitch, longestTokenW + badgeExtra + 34)))
        );
        pairPitches[pairIdx] = Math.ceil(desired);
      }
    }
  }

  // Reserve exact left/right margins for outer Notes (prevent overlapping first/last lifeline),
  // last-column self-calls, and nested group boxes.
  const maxGroupDepth = diagram.groups.reduce((m, g) => Math.max(m, g.depth + 1), 0);
  const groupMarginX = maxGroupDepth * 8 + (maxGroupDepth > 0 ? 10 : 0);
  let extraLeft = groupMarginX;
  let extraRight = groupMarginX;

  const noteMaxW = compact ? 150 : 210;
  for (const ev of diagram.events) {
    if (ev.kind === 'note') {
      const fi = pIndexById.get(ev.from);
      const ti = pIndexById.get(ev.to);
      if ((ev.position === 'left' && fi === 0) || (ev.position === 'right' && ti === n - 1)) {
        const wrapped = wrapTextLines(ev.lines, noteMaxW - 22, noteFontSize, false, 0, measureFn);
        let maxLineW = 0;
        for (const l of wrapped) maxLineW = Math.max(maxLineW, measureFn(l, noteFontSize, false));
        const actualBoxW = Math.max(84, Math.min(noteMaxW, Math.ceil(maxLineW + 24)));
        if (ev.position === 'left' && fi === 0) {
          const needed = Math.max(0, actualBoxW + 14 - pLayouts[0].boxW / 2);
          extraLeft = Math.max(extraLeft, Math.ceil(needed));
        }
        if (ev.position === 'right' && ti === n - 1) {
          const needed = Math.max(0, actualBoxW + 14 - pLayouts[n - 1].boxW / 2);
          extraRight = Math.max(extraRight, Math.ceil(needed));
        }
      }
    } else if (ev.kind === 'message' && ev.isSelf) {
      const fi = pIndexById.get(ev.from);
      if (fi === n - 1) {
        const badgeExtra = ev.number !== null ? 24 : 0;
        const selfLabelW = ev.lines.length
          ? Math.min(180, Math.max(...ev.lines.map(l => measureFn(l, msgFontSize, false))) + badgeExtra + 16)
          : 0;
        extraRight = Math.max(extraRight, Math.ceil(46 + selfLabelW));
      }
    }
  }

  let curX = pad + extraLeft + pLayouts[0].boxW / 2;
  pLayouts[0].cx = Math.round(curX);
  for (let i = 1; i < n; i++) {
    curX += pairPitches[i - 1];
    pLayouts[i].cx = Math.round(curX);
  }
  const contentRight = pLayouts[n - 1].cx + pLayouts[n - 1].boxW / 2 + extraRight;
  const totalWidth = Math.ceil(contentRight + pad);

  let curY = pad;
  let titleLayout = null;
  if (diagram.title) {
    titleLayout = {
      text: truncateTextToWidth(diagram.title, Math.max(120, totalWidth - pad * 2), 13.5, true, measureFn),
      x: totalWidth / 2,
      y: curY + 14
    };
    curY += 28;
  }

  const topBoxY = curY;
  for (const pl of pLayouts) pl.topY = topBoxY;
  curY = topBoxY + maxBoxHMeasured + 18;

  // 3. Timeline walk
  const eventLayouts = [];
  const activeGroups = [];
  const groupBounds = new Map();
  const safeCuts = [];
  const stepAnchorY = new Map();

  function recordSafeCut(y) {
    const ry = Math.round(y);
    if (safeCuts.length === 0 || ry - safeCuts[safeCuts.length - 1] >= 8) {
      safeCuts.push(ry);
    }
  }

  recordSafeCut(curY - 8);

  const msgLineH = 16;
  const noteLineH = 16;

  for (let idx = 0; idx < diagram.events.length; idx++) {
    const ev = diagram.events[idx];

    if (ev.kind === 'groupStart') {
      const grp = diagram.groups[ev.groupId];
      if (activeGroups.length === 0) recordSafeCut(curY - 4);
      const topY = curY;
      const gBounds = {
        ...grp,
        topY,
        bottomY: topY,
        leftX: Infinity,
        rightX: -Infinity,
        dividerLayouts: []
      };
      groupBounds.set(grp.id, gBounds);
      activeGroups.push(gBounds);
      curY += grp.kind === 'rect' ? 12 : 30;
      stepAnchorY.set(idx, { topY, midY: curY, bottomY: curY });
      continue;
    }

    if (ev.kind === 'groupDivider') {
      const gBounds = groupBounds.get(ev.groupId);
      curY += 6;
      const divY = curY;
      if (gBounds) {
        gBounds.dividerLayouts.push({
          kind: ev.dividerKind,
          label: ev.label,
          displayText: ev.label ? `[${ev.dividerKind}: ${ev.label}]` : `[${ev.dividerKind}]`,
          y: divY
        });
      }
      curY += 24;
      stepAnchorY.set(idx, { topY: divY, midY: divY + 12, bottomY: curY });
      continue;
    }

    if (ev.kind === 'groupEnd') {
      const gBounds = groupBounds.get(ev.groupId);
      curY += 10;
      if (gBounds) {
        gBounds.bottomY = curY;
      }
      if (activeGroups.length > 0 && activeGroups[activeGroups.length - 1].id === ev.groupId) {
        activeGroups.pop();
      }
      curY += 10;
      stepAnchorY.set(idx, { topY: curY - 10, midY: curY - 5, bottomY: curY });
      if (activeGroups.length === 0) recordSafeCut(curY - 4);
      continue;
    }

    if (ev.kind === 'note') {
      const fi = pIndexById.get(ev.from);
      const ti = pIndexById.get(ev.to);
      const leftIdx = Math.min(fi, ti);
      const rightIdx = Math.max(fi, ti);
      const leftCx = pLayouts[leftIdx].cx;
      const rightCx = pLayouts[rightIdx].cx;

      let noteMaxInnerW;
      if (ev.position === 'over' && leftIdx !== rightIdx) {
        noteMaxInnerW = Math.max(120, (rightCx - leftCx) + pLayouts[leftIdx].boxW * 0.6 - 24);
      } else {
        noteMaxInnerW = noteMaxW - 22;
      }
      const wrapped = wrapTextLines(ev.lines, noteMaxInnerW, noteFontSize, false, 0, measureFn);
      let maxLineW = 0;
      for (const l of wrapped) maxLineW = Math.max(maxLineW, measureFn(l, noteFontSize, false));
      const boxW = Math.max(
        ev.position === 'over' && leftIdx !== rightIdx ? (rightCx - leftCx) + 48 : 84,
        Math.min(noteMaxInnerW + 24, Math.ceil(maxLineW + 24))
      );
      const boxH = Math.ceil(wrapped.length * noteLineH + 14);

      let boxX;
      if (ev.position === 'left') {
        boxX = leftCx - 14 - boxW;
      } else if (ev.position === 'right') {
        boxX = rightCx + 14;
      } else {
        boxX = (leftCx + rightCx) / 2 - boxW / 2;
      }
      boxX = Math.max(pad, Math.min(totalWidth - pad - boxW, Math.round(boxX)));

      curY += 8;
      const boxY = curY;
      curY += boxH + 10;

      eventLayouts.push({
        kind: 'note',
        eventIndex: idx,
        position: ev.position,
        x: boxX,
        y: boxY,
        w: boxW,
        h: boxH,
        lines: wrapped,
        fontSize: noteFontSize
      });
      stepAnchorY.set(idx, { topY: boxY, midY: boxY + boxH / 2, bottomY: boxY + boxH });

      for (const ag of activeGroups) {
        ag.leftX = Math.min(ag.leftX, boxX);
        ag.rightX = Math.max(ag.rightX, boxX + boxW);
      }
      recordSafeCut(curY - 4);
      continue;
    }

    if (ev.kind === 'message') {
      const fi = pIndexById.get(ev.from);
      const ti = pIndexById.get(ev.to);
      const fromX = pLayouts[fi].cx;
      const toX = pLayouts[ti].cx;
      const badgeW = ev.number !== null ? 23 : 0;

      if (ev.isSelf) {
        const selfLoopW = 38;
        const selfLoopH = 26;
        const maxSelfLabelW = Math.max(96, Math.min(200, totalWidth - pad - (fromX + selfLoopW + 14) - badgeW));
        const wrapped = ev.lines.length
          ? wrapTextLines(ev.lines, maxSelfLabelW, msgFontSize, false, 3, measureFn)
          : [];
        let maxTextW = 0;
        for (const l of wrapped) maxTextW = Math.max(maxTextW, measureFn(l, msgFontSize, false));
        const extraLines = Math.max(0, wrapped.length - 1);
        const stepH = 50 + extraLines * msgLineH;
        const startY = curY + 10;
        const endY = startY + selfLoopH + extraLines * 6;
        const labelPadX = 6;
        const labelPadY = 3;
        const labelW = wrapped.length > 0 || ev.number !== null ? Math.ceil(maxTextW + badgeW + labelPadX * 2) : 0;
        const labelH = wrapped.length > 0 ? wrapped.length * msgLineH + labelPadY * 2 : (ev.number !== null ? 22 : 0);
        const labelX = fromX + selfLoopW + 8;
        const labelY = Math.round((startY + endY) / 2 - labelH / 2);

        eventLayouts.push({
          kind: 'message',
          eventIndex: idx,
          fromIndex: fi,
          toIndex: ti,
          isSelf: true,
          dashed: ev.dashed,
          head: ev.head,
          bidirectional: ev.bidirectional,
          number: ev.number,
          numberText: ev.number !== null ? String(ev.number) : '',
          fromX,
          toX,
          y: startY,
          endY,
          selfLoopW,
          lines: wrapped,
          fontSize: msgFontSize,
          labelX,
          labelY,
          labelW,
          labelH
        });
        stepAnchorY.set(idx, { topY: startY, midY: (startY + endY) / 2, bottomY: endY });
        curY += Math.max(stepH, (endY - curY) + 14);

        for (const ag of activeGroups) {
          ag.leftX = Math.min(ag.leftX, fromX - 24);
          ag.rightX = Math.max(ag.rightX, labelX + labelW + 8, fromX + selfLoopW + 14);
        }
        recordSafeCut(curY - 4);
      } else {
        const spanW = Math.abs(toX - fromX);
        const maxLabelW = Math.max(72, Math.min(spanW - 22 - badgeW, compact ? 180 : 240));
        const wrapped = ev.lines.length
          ? wrapTextLines(ev.lines, maxLabelW, msgFontSize, false, 3, measureFn)
          : [];
        let maxTextW = 0;
        for (const l of wrapped) maxTextW = Math.max(maxTextW, measureFn(l, msgFontSize, false));
        const extraLines = Math.max(0, wrapped.length - 1);
        const labelPadX = 6;
        const labelPadY = 2;
        const labelW = wrapped.length > 0 || ev.number !== null ? Math.ceil(maxTextW + badgeW + labelPadX * 2) : 0;
        const labelH = wrapped.length > 0 ? wrapped.length * msgLineH + labelPadY * 2 : (ev.number !== null ? 20 : 0);

        const stepH = 42 + extraLines * msgLineH;
        const arrowY = curY + Math.max(24, labelH + 8);
        const midX = (fromX + toX) / 2;
        const labelX = Math.round(midX - labelW / 2);
        const labelY = Math.round(arrowY - labelH - 5);

        eventLayouts.push({
          kind: 'message',
          eventIndex: idx,
          fromIndex: fi,
          toIndex: ti,
          isSelf: false,
          dashed: ev.dashed,
          head: ev.head,
          bidirectional: ev.bidirectional,
          number: ev.number,
          numberText: ev.number !== null ? String(ev.number) : '',
          fromX,
          toX,
          y: arrowY,
          lines: wrapped,
          fontSize: msgFontSize,
          labelX,
          labelY,
          labelW,
          labelH
        });
        stepAnchorY.set(idx, { topY: labelY, midY: arrowY, bottomY: arrowY + 6 });
        curY += Math.max(stepH, (arrowY - curY) + 14);

        const minX = Math.min(fromX, toX, labelX);
        const maxX = Math.max(fromX, toX, labelX + labelW);
        for (const ag of activeGroups) {
          ag.leftX = Math.min(ag.leftX, minX - 18);
          ag.rightX = Math.max(ag.rightX, maxX + 18);
        }
        recordSafeCut(curY - 4);
      }
    }
  }

  // Finalize group box widths and truncate any overly long group/divider condition labels cleanly inside box bounds
  const groupLayouts = diagram.groups.map(g => {
    const gb = groupBounds.get(g.id);
    const padX = 16 + (maxGroupDepth - 1 - g.depth) * 8;
    const defaultLeft = pLayouts[0].cx - pLayouts[0].boxW / 2;
    const defaultRight = pLayouts[n - 1].cx + pLayouts[n - 1].boxW / 2;
    let leftX = Number.isFinite(gb.leftX) ? gb.leftX - padX : defaultLeft - padX;
    let rightX = Number.isFinite(gb.rightX) ? gb.rightX + padX : defaultRight + padX;
    const minLeftBound = pad / 2 + g.depth * 4;
    const maxRightBound = totalWidth - pad / 2 - g.depth * 4;

    const tagW = g.kind === 'rect' ? 0 : Math.max(44, Math.ceil(measureFn(g.kind, 11, true) + 22));
    const rawCond = g.kind !== 'rect' && g.label ? `[${g.label}]` : '';
    const desiredMinW = Math.max(120, rawCond ? tagW + 18 + Math.ceil(measureFn(rawCond, 11, false)) : 120);

    leftX = Math.max(minLeftBound, Math.round(leftX));
    rightX = Math.min(maxRightBound, Math.round(Math.max(rightX, leftX + desiredMinW)));
    const boxW = Math.max(120, Math.round(rightX - leftX));

    const availCondW = Math.max(24, boxW - tagW - 18);
    const condDisplayText = rawCond ? truncateTextToWidth(rawCond, availCondW, 11, false, measureFn) : '';
    const dividers = gb.dividerLayouts.map(d => ({
      ...d,
      displayText: truncateTextToWidth(d.displayText, Math.max(24, boxW - 20), 11, false, measureFn)
    }));

    return {
      id: g.id,
      kind: g.kind,
      label: g.label,
      tagW,
      condDisplayText,
      rectFillLight: g.kind === 'rect' ? parseRectColor(g.label, false) : '',
      rectFillDark: g.kind === 'rect' ? parseRectColor(g.label, true) : '',
      depth: g.depth,
      x: leftX,
      y: Math.round(gb.topY),
      w: boxW,
      h: Math.max(36, Math.round(gb.bottomY - gb.topY)),
      dividers
    };
  });

  const activationLayouts = diagram.activations.map(act => {
    const pIdx = pIndexById.get(act.participantId);
    const p = pLayouts[pIdx];
    const startA = stepAnchorY.get(act.startEventIndex) || { midY: topBoxY + maxBoxHMeasured + 16 };
    const endA = stepAnchorY.get(act.endEventIndex) || { midY: curY - 10 };
    const visualDepth = Math.min(2, act.depth);
    const barW = 10;
    const x = Math.round(p.cx - barW / 2 + visualDepth * 5);
    const y = Math.round(startA.midY);
    const h = Math.max(18, Math.round(endA.midY - startA.midY + 6));
    return {
      participantIndex: pIdx,
      colorIndex: p.colorIndex,
      depth: visualDepth,
      x,
      y,
      w: barW,
      h
    };
  });

  const lifelineTopY = topBoxY + maxBoxHMeasured;
  const lifelineBottomY = curY + 8;

  const provisionalHeight = lifelineBottomY + pad;
  const showBottomBoxes = diagram.stepCount > 6 || provisionalHeight > 360;
  let totalHeight = provisionalHeight;
  if (showBottomBoxes) {
    for (const pl of pLayouts) pl.bottomY = lifelineBottomY;
    totalHeight = lifelineBottomY + maxBoxHMeasured + pad;
  }

  return {
    diagram,
    width: totalWidth,
    height: Math.ceil(totalHeight),
    padding: pad,
    compact,
    titleLayout,
    participants: pLayouts,
    events: eventLayouts,
    groups: groupLayouts,
    activations: activationLayouts,
    lifelineTopY,
    lifelineBottomY,
    showBottomBoxes,
    safeCuts
  };
}

// --- Pure SVG Renderer (NO <foreignObject>, 100% XSS-safe & PNG-export clean) ---

let svgInstanceCounter = 0;

function renderParticipantBoxSvg(p, boxY, theme, palette, idPrefix) {
  const c = palette[p.colorIndex % palette.length];
  const x = Math.round(p.cx - p.boxW / 2);
  const y = Math.round(boxY);
  const w = p.boxW;
  const h = p.boxH;
  const parts = [];

  if (p.kind === 'actor') {
    const iconR = 11;
    const iconCx = p.cx;
    const iconCy = y + iconR + 3;
    parts.push(`<circle cx="${iconCx}" cy="${iconCy}" r="${iconR}" fill="${c.bg}" stroke="${c.dot}" stroke-width="1.5"/>`);
    parts.push(`<circle cx="${iconCx}" cy="${iconCy - 3.2}" r="3.1" fill="none" stroke="${c.dot}" stroke-width="1.4"/>`);
    parts.push(`<path d="M ${iconCx - 5.8} ${iconCy + 6.4} A 6 5.2 0 0 1 ${iconCx + 5.8} ${iconCy + 6.4}" fill="none" stroke="${c.dot}" stroke-width="1.4" stroke-linecap="round"/>`);

    const labelBoxY = y + 26;
    const labelBoxH = Math.max(22, h - 26);
    parts.push(`<rect x="${x}" y="${labelBoxY}" width="${w}" height="${labelBoxH}" rx="7" ry="7" fill="${c.bg}" stroke="${c.border}" stroke-width="1"/>`);
    const textStartY = labelBoxY + (labelBoxH - p.wrappedLines.length * 15) / 2 + 11.5;
    p.wrappedLines.forEach((line, li) => {
      parts.push(`<text x="${p.cx}" y="${(textStartY + li * 15).toFixed(1)}" text-anchor="middle" font-family='${FONT_SANS}' font-size="12" font-weight="600" fill="${c.fg}">${escapeXml(line)}</text>`);
    });
  } else {
    const clipId = `seq-pclip-${idPrefix}-${p.index}-${y}`;
    parts.push(`<defs><clipPath id="${clipId}"><rect x="${x}" y="${y}" width="${w}" height="${h}" rx="8" ry="8"/></clipPath></defs>`);
    parts.push(`<rect x="${x}" y="${y}" width="${w}" height="${h}" rx="8" ry="8" fill="${c.bg}" stroke="${c.border}" stroke-width="1"/>`);
    parts.push(`<rect x="${x}" y="${y}" width="${w}" height="3" fill="${c.dot}" clip-path="url(#${clipId})"/>`);
    const lineH = 16;
    const textStartY = y + 3 + (h - 3 - p.wrappedLines.length * lineH) / 2 + 12;
    p.wrappedLines.forEach((line, li) => {
      parts.push(`<text x="${p.cx}" y="${(textStartY + li * lineH).toFixed(1)}" text-anchor="middle" font-family='${FONT_SANS}' font-size="12.5" font-weight="600" fill="${c.fg}">${escapeXml(line)}</text>`);
    });
  }
  return parts.join('');
}

function renderArrowHeadSvg(tipX, tipY, dir, head, color) {
  if (head === 'cross') {
    const s = 4;
    const cx = tipX - dir * 5;
    return `<path d="M ${cx - s} ${tipY - s} L ${cx + s} ${tipY + s} M ${cx + s} ${tipY - s} L ${cx - s} ${tipY + s}" stroke="${color}" stroke-width="1.8" stroke-linecap="round"/>`;
  }
  if (head === 'async') {
    const bx = tipX - dir * 9;
    return `<path d="M ${bx} ${tipY - 4.5} L ${tipX} ${tipY}" fill="none" stroke="${color}" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/>`;
  }
  if (head === 'open') {
    const bx = tipX - dir * 8.5;
    return `<path d="M ${bx} ${tipY - 3.8} L ${tipX} ${tipY} L ${bx} ${tipY + 3.8}" fill="none" stroke="${color}" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/>`;
  }
  const bx = tipX - dir * 9;
  return `<polygon points="${tipX},${tipY} ${bx},${tipY - 3.5} ${bx},${tipY + 3.5}" fill="${color}"/>`;
}

export function renderSequenceDiagramSvg(diagramOrLayout, options = {}) {
  const layout = diagramOrLayout && diagramOrLayout.participants && diagramOrLayout.events && typeof diagramOrLayout.width === 'number'
    ? diagramOrLayout
    : layoutSequenceDiagram(diagramOrLayout, options);

  const isDark = Boolean(options.isDark);
  const theme = getSeqTheme(isDark);
  const palette = theme.palette;
  const shareMode = Boolean(options.shareMode);
  const scale = typeof options.scale === 'number' && options.scale > 0 ? options.scale : 1;
  const idPrefix = options.idPrefix ? String(options.idPrefix).replace(/[^a-zA-Z0-9_-]/g, '') : String(++svgInstanceCounter);
  const widthAttr = Math.round(layout.width * scale);
  const heightAttr = Math.round(layout.height * scale);

  const out = [];
  out.push(
    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${layout.width} ${layout.height}" ` +
    `width="${widthAttr}" height="${heightAttr}" role="img" ` +
    `aria-label="${escapeXml(`时序图，共 ${layout.diagram.participantCount} 个参与者，${layout.diagram.stepCount} 步`)}">`
  );

  const bgColor = shareMode ? theme.shareCardBg : theme.canvasBg;
  out.push(`<rect x="0" y="0" width="${layout.width}" height="${layout.height}" rx="${shareMode ? 10 : 0}" fill="${bgColor}"/>`);

  if (layout.titleLayout) {
    out.push(
      `<text x="${layout.titleLayout.x}" y="${layout.titleLayout.y}" text-anchor="middle" ` +
      `font-family='${FONT_SANS}' font-size="13.5" font-weight="700" fill="${theme.titleText}">` +
      `${escapeXml(layout.titleLayout.text)}</text>`
    );
  }

  for (const g of layout.groups) {
    if (g.kind !== 'rect') continue;
    const fill = isDark ? g.rectFillDark : g.rectFillLight;
    out.push(`<rect x="${g.x}" y="${g.y}" width="${g.w}" height="${g.h}" rx="6" ry="6" fill="${fill}"/>`);
  }

  for (const g of layout.groups) {
    if (g.kind === 'rect') continue;
    const style = theme.groups[g.kind] || theme.groups.loop;
    out.push(`<rect x="${g.x}" y="${g.y}" width="${g.w}" height="${g.h}" rx="8" ry="8" fill="${style.fill}" stroke="${style.border}" stroke-width="1.25"/>`);
  }

  for (const p of layout.participants) {
    out.push(
      `<line x1="${p.cx}" y1="${layout.lifelineTopY}" x2="${p.cx}" y2="${layout.lifelineBottomY}" ` +
      `stroke="${theme.lifeline}" stroke-width="1.5" stroke-dasharray="4 4"/>`
    );
  }

  for (const act of layout.activations) {
    const c = palette[act.colorIndex % palette.length];
    const fill = hexToRgba(c.dot, theme.activationFillAlpha);
    const stroke = hexToRgba(c.dot, theme.activationStrokeAlpha);
    out.push(`<rect x="${act.x}" y="${act.y}" width="${act.w}" height="${act.h}" rx="2" ry="2" fill="${fill}" stroke="${stroke}" stroke-width="1"/>`);
  }

  for (const g of layout.groups) {
    if (g.kind === 'rect') continue;
    const style = theme.groups[g.kind] || theme.groups.loop;
    const tagW = g.tagW;
    const tagH = 22;
    const cut = 8;
    const x0 = g.x;
    const y0 = g.y;
    const pentagon = `${x0},${y0} ${x0 + tagW},${y0} ${x0 + tagW},${y0 + tagH - cut} ${x0 + tagW - cut},${y0 + tagH} ${x0},${y0 + tagH}`;
    out.push(`<polygon points="${pentagon}" fill="${style.tagBg}" stroke="${style.border}" stroke-width="1"/>`);
    out.push(`<text x="${x0 + 9}" y="${y0 + 14.5}" font-family='${FONT_SANS}' font-size="11" font-weight="700" fill="${style.tagFg}">${escapeXml(g.kind)}</text>`);
    if (g.condDisplayText) {
      out.push(`<text x="${x0 + tagW + 8}" y="${y0 + 14.5}" font-family='${FONT_SANS}' font-size="11" font-weight="500" fill="${theme.groupCondText}">${escapeXml(g.condDisplayText)}</text>`);
    }
    for (const d of g.dividers) {
      out.push(`<line x1="${x0 + 1}" y1="${d.y}" x2="${x0 + g.w - 1}" y2="${d.y}" stroke="${style.border}" stroke-width="1.25" stroke-dasharray="5 4"/>`);
      out.push(`<text x="${x0 + 10}" y="${d.y + 15}" font-family='${FONT_SANS}' font-size="11" font-weight="500" fill="${theme.groupCondText}">${escapeXml(d.displayText)}</text>`);
    }
  }

  for (const ev of layout.events) {
    if (ev.kind === 'note') {
      const fold = 10;
      const { x, y, w, h } = ev;
      const bodyPath =
        `M ${x + 6} ${y} L ${x + w - fold} ${y} L ${x + w} ${y + fold} ` +
        `L ${x + w} ${y + h - 6} Q ${x + w} ${y + h} ${x + w - 6} ${y + h} ` +
        `L ${x + 6} ${y + h} Q ${x} ${y + h} ${x} ${y + h - 6} ` +
        `L ${x} ${y + 6} Q ${x} ${y} ${x + 6} ${y} Z`;
      out.push(`<path d="${bodyPath}" fill="${theme.noteBg}" stroke="${theme.noteBorder}" stroke-width="1.2"/>`);
      const foldPoly = `${x + w - fold},${y} ${x + w - fold},${y + fold} ${x + w},${y + fold}`;
      out.push(`<polygon points="${foldPoly}" fill="${theme.noteFold}" stroke="${theme.noteBorder}" stroke-width="0.9"/>`);
      ev.lines.forEach((line, li) => {
        out.push(
          `<text x="${x + 10}" y="${(y + 17 + li * 16).toFixed(1)}" font-family='${FONT_SANS}' ` +
          `font-size="${ev.fontSize}" fill="${theme.noteText}">${escapeXml(line)}</text>`
        );
      });
      continue;
    }

    if (ev.kind === 'message') {
      const isFail = ev.head === 'cross';
      const strokeColor = isFail ? theme.failArrow : (ev.dashed ? theme.dashedArrow : theme.syncArrow);
      const textColor = isFail ? theme.failArrow : (ev.dashed ? theme.msgTextDashed : theme.msgTextSolid);
      const strokeW = ev.dashed && !isFail ? 1.5 : 1.6;
      const dashAttr = ev.dashed ? ' stroke-dasharray="5 3.5"' : '';

      if (ev.isSelf) {
        const sx = ev.fromX;
        const sy = ev.y;
        const ey = ev.endY;
        const rx = sx + ev.selfLoopW;
        const r = 6;
        const endTipX = sx + (ev.head === 'cross' ? 3 : 2);
        const dPath =
          `M ${sx} ${sy} L ${rx - r} ${sy} Q ${rx} ${sy} ${rx} ${sy + r} ` +
          `L ${rx} ${ey - r} Q ${rx} ${ey} ${rx - r} ${ey} L ${endTipX} ${ey}`;
        out.push(`<path d="${dPath}" fill="none" stroke="${strokeColor}" stroke-width="${strokeW}"${dashAttr}/>`);
        out.push(renderArrowHeadSvg(sx + 1, ey, -1, ev.head, strokeColor));
      } else {
        const dir = ev.toX >= ev.fromX ? 1 : -1;
        const lineEndX = ev.head === 'filled' ? ev.toX - dir * 8 : (ev.head === 'cross' ? ev.toX - dir * 5 : ev.toX - dir * 1);
        const lineStartX = ev.bidirectional ? ev.fromX + dir * 8 : ev.fromX;
        out.push(`<line x1="${lineStartX}" y1="${ev.y}" x2="${lineEndX}" y2="${ev.y}" stroke="${strokeColor}" stroke-width="${strokeW}"${dashAttr}/>`);
        out.push(renderArrowHeadSvg(ev.toX, ev.y, dir, ev.head, strokeColor));
        if (ev.bidirectional) {
          out.push(renderArrowHeadSvg(ev.fromX, ev.y, -dir, ev.head, strokeColor));
        }
      }

      if (ev.labelW > 0 && ev.labelH > 0) {
        out.push(
          `<rect x="${ev.labelX}" y="${ev.labelY}" width="${ev.labelW}" height="${ev.labelH}" ` +
          `rx="4" ry="4" fill="${theme.msgLabelBg}" stroke="${theme.msgLabelBorder}" stroke-width="0.75"/>`
        );
        let textStartX = ev.labelX + 6;
        if (ev.number !== null) {
          const cx = ev.labelX + 14;
          const cy = ev.labelY + ev.labelH / 2;
          out.push(`<circle cx="${cx}" cy="${cy.toFixed(1)}" r="8.5" fill="${theme.autonumberBg}"/>`);
          out.push(
            `<text x="${cx}" y="${(cy + 3.4).toFixed(1)}" text-anchor="middle" font-family='${FONT_SANS}' ` +
            `font-size="9.5" font-weight="700" fill="${theme.autonumberFg}">${escapeXml(ev.numberText)}</text>`
          );
          textStartX += 22;
        }
        const firstBaseline = ev.labelY + (ev.labelH - ev.lines.length * 16) / 2 + 12.2;
        ev.lines.forEach((line, li) => {
          out.push(
            `<text x="${textStartX}" y="${(firstBaseline + li * 16).toFixed(1)}" font-family='${FONT_SANS}' ` +
            `font-size="${ev.fontSize}" fill="${textColor}">${escapeXml(line)}</text>`
          );
        });
      }
    }
  }

  for (const p of layout.participants) {
    out.push(renderParticipantBoxSvg(p, p.topY, theme, palette, idPrefix));
    if (layout.showBottomBoxes) {
      out.push(renderParticipantBoxSvg(p, p.bottomY, theme, palette, idPrefix));
    }
  }

  out.push('</svg>');
  return out.join('');
}

// --- Pure Canvas 2D Vector Renderer ---

function traceRoundedRect(ctx, x, y, w, h, r) {
  const rad = Math.max(0, Math.min(r, w / 2, h / 2));
  ctx.beginPath();
  ctx.moveTo(x + rad, y);
  ctx.lineTo(x + w - rad, y);
  ctx.quadraticCurveTo(x + w, y, x + w, y + rad);
  ctx.lineTo(x + w, y + h - rad);
  ctx.quadraticCurveTo(x + w, y + h, x + w - rad, y + h);
  ctx.lineTo(x + rad, y + h);
  ctx.quadraticCurveTo(x, y + h, x, y + h - rad);
  ctx.lineTo(x, y + rad);
  ctx.quadraticCurveTo(x, y, x + rad, y);
  ctx.closePath();
}

function drawArrowHeadCanvas(ctx, tipX, tipY, dir, head, color) {
  ctx.save();
  ctx.strokeStyle = color;
  ctx.fillStyle = color;
  ctx.setLineDash([]);
  if (head === 'cross') {
    const s = 4;
    const cx = tipX - dir * 5;
    ctx.lineWidth = 1.8;
    ctx.lineCap = 'round';
    ctx.beginPath();
    ctx.moveTo(cx - s, tipY - s);
    ctx.lineTo(cx + s, tipY + s);
    ctx.moveTo(cx + s, tipY - s);
    ctx.lineTo(cx - s, tipY + s);
    ctx.stroke();
  } else if (head === 'async') {
    const bx = tipX - dir * 9;
    ctx.lineWidth = 1.8;
    ctx.lineCap = 'round';
    ctx.lineJoin = 'round';
    ctx.beginPath();
    ctx.moveTo(bx, tipY - 4.5);
    ctx.lineTo(tipX, tipY);
    ctx.stroke();
  } else if (head === 'open') {
    const bx = tipX - dir * 8.5;
    ctx.lineWidth = 1.6;
    ctx.lineCap = 'round';
    ctx.lineJoin = 'round';
    ctx.beginPath();
    ctx.moveTo(bx, tipY - 3.8);
    ctx.lineTo(tipX, tipY);
    ctx.lineTo(bx, tipY + 3.8);
    ctx.stroke();
  } else {
    const bx = tipX - dir * 9;
    ctx.beginPath();
    ctx.moveTo(tipX, tipY);
    ctx.lineTo(bx, tipY - 3.5);
    ctx.lineTo(bx, tipY + 3.5);
    ctx.closePath();
    ctx.fill();
  }
  ctx.restore();
}

function drawParticipantBoxCanvas(ctx, p, boxY, palette) {
  const c = palette[p.colorIndex % palette.length];
  const x = Math.round(p.cx - p.boxW / 2);
  const y = Math.round(boxY);
  const w = p.boxW;
  const h = p.boxH;

  ctx.save();
  if (p.kind === 'actor') {
    const iconR = 11;
    const iconCx = p.cx;
    const iconCy = y + iconR + 3;
    ctx.beginPath();
    ctx.arc(iconCx, iconCy, iconR, 0, Math.PI * 2);
    ctx.fillStyle = c.bg;
    ctx.fill();
    ctx.strokeStyle = c.dot;
    ctx.lineWidth = 1.5;
    ctx.stroke();

    ctx.beginPath();
    ctx.arc(iconCx, iconCy - 3.2, 3.1, 0, Math.PI * 2);
    ctx.lineWidth = 1.4;
    ctx.stroke();

    ctx.beginPath();
    ctx.arc(iconCx, iconCy + 6.4, 5.6, Math.PI, 0, false);
    ctx.lineCap = 'round';
    ctx.stroke();

    const labelBoxY = y + 26;
    const labelBoxH = Math.max(22, h - 26);
    traceRoundedRect(ctx, x, labelBoxY, w, labelBoxH, 7);
    ctx.fillStyle = c.bg;
    ctx.fill();
    ctx.strokeStyle = c.border;
    ctx.lineWidth = 1;
    ctx.stroke();

    ctx.fillStyle = c.fg;
    ctx.font = `600 12px ${FONT_SANS}`;
    ctx.textAlign = 'center';
    ctx.textBaseline = 'alphabetic';
    const textStartY = labelBoxY + (labelBoxH - p.wrappedLines.length * 15) / 2 + 11.5;
    p.wrappedLines.forEach((line, li) => {
      ctx.fillText(line, p.cx, textStartY + li * 15);
    });
  } else {
    traceRoundedRect(ctx, x, y, w, h, 8);
    ctx.fillStyle = c.bg;
    ctx.fill();

    ctx.save();
    traceRoundedRect(ctx, x, y, w, h, 8);
    ctx.clip();
    ctx.fillStyle = c.dot;
    ctx.fillRect(x, y, w, 3);
    ctx.restore();

    traceRoundedRect(ctx, x, y, w, h, 8);
    ctx.strokeStyle = c.border;
    ctx.lineWidth = 1;
    ctx.stroke();

    ctx.fillStyle = c.fg;
    ctx.font = `600 12.5px ${FONT_SANS}`;
    ctx.textAlign = 'center';
    ctx.textBaseline = 'alphabetic';
    const lineH = 16;
    const textStartY = y + 3 + (h - 3 - p.wrappedLines.length * lineH) / 2 + 12;
    p.wrappedLines.forEach((line, li) => {
      ctx.fillText(line, p.cx, textStartY + li * lineH);
    });
  }
  ctx.restore();
}

export function drawSequenceDiagramToCanvas(ctx, diagramOrLayout, options = {}) {
  const layout = diagramOrLayout && diagramOrLayout.participants && diagramOrLayout.events && typeof diagramOrLayout.width === 'number'
    ? diagramOrLayout
    : layoutSequenceDiagram(diagramOrLayout, options);

  const isDark = Boolean(options.isDark);
  const shareMode = Boolean(options.shareMode);
  const offsetX = Number(options.x) || 0;
  const offsetY = Number(options.y) || 0;
  const scale = typeof options.scale === 'number' && options.scale > 0 ? options.scale : 1;
  const theme = getSeqTheme(isDark);
  const palette = theme.palette;

  ctx.save();
  ctx.translate(offsetX, offsetY);
  ctx.scale(scale, scale);

  const bgColor = shareMode ? theme.shareCardBg : theme.canvasBg;
  if (shareMode) {
    traceRoundedRect(ctx, 0, 0, layout.width, layout.height, 10);
    ctx.fillStyle = bgColor;
    ctx.fill();
  } else {
    ctx.fillStyle = bgColor;
    ctx.fillRect(0, 0, layout.width, layout.height);
  }

  if (layout.titleLayout) {
    ctx.fillStyle = theme.titleText;
    ctx.font = `700 13.5px ${FONT_SANS}`;
    ctx.textAlign = 'center';
    ctx.textBaseline = 'alphabetic';
    ctx.fillText(layout.titleLayout.text, layout.titleLayout.x, layout.titleLayout.y);
  }

  for (const g of layout.groups) {
    if (g.kind !== 'rect') continue;
    traceRoundedRect(ctx, g.x, g.y, g.w, g.h, 6);
    ctx.fillStyle = isDark ? g.rectFillDark : g.rectFillLight;
    ctx.fill();
  }

  for (const g of layout.groups) {
    if (g.kind === 'rect') continue;
    const style = theme.groups[g.kind] || theme.groups.loop;
    traceRoundedRect(ctx, g.x, g.y, g.w, g.h, 8);
    ctx.fillStyle = style.fill;
    ctx.fill();
    ctx.strokeStyle = style.border;
    ctx.lineWidth = 1.25;
    ctx.stroke();
  }

  ctx.save();
  ctx.strokeStyle = theme.lifeline;
  ctx.lineWidth = 1.5;
  ctx.setLineDash([4, 4]);
  for (const p of layout.participants) {
    ctx.beginPath();
    ctx.moveTo(p.cx, layout.lifelineTopY);
    ctx.lineTo(p.cx, layout.lifelineBottomY);
    ctx.stroke();
  }
  ctx.restore();

  for (const act of layout.activations) {
    const c = palette[act.colorIndex % palette.length];
    traceRoundedRect(ctx, act.x, act.y, act.w, act.h, 2);
    ctx.fillStyle = hexToRgba(c.dot, theme.activationFillAlpha);
    ctx.fill();
    ctx.strokeStyle = hexToRgba(c.dot, theme.activationStrokeAlpha);
    ctx.lineWidth = 1;
    ctx.stroke();
  }

  for (const g of layout.groups) {
    if (g.kind === 'rect') continue;
    const style = theme.groups[g.kind] || theme.groups.loop;
    const tagW = g.tagW;
    const tagH = 22;
    const cut = 8;
    const x0 = g.x;
    const y0 = g.y;

    ctx.beginPath();
    ctx.moveTo(x0, y0);
    ctx.lineTo(x0 + tagW, y0);
    ctx.lineTo(x0 + tagW, y0 + tagH - cut);
    ctx.lineTo(x0 + tagW - cut, y0 + tagH);
    ctx.lineTo(x0, y0 + tagH);
    ctx.closePath();
    ctx.fillStyle = style.tagBg;
    ctx.fill();
    ctx.strokeStyle = style.border;
    ctx.lineWidth = 1;
    ctx.stroke();

    ctx.fillStyle = style.tagFg;
    ctx.font = `700 11px ${FONT_SANS}`;
    ctx.textAlign = 'left';
    ctx.textBaseline = 'alphabetic';
    ctx.fillText(g.kind, x0 + 9, y0 + 14.5);

    if (g.condDisplayText) {
      ctx.fillStyle = theme.groupCondText;
      ctx.font = `500 11px ${FONT_SANS}`;
      ctx.fillText(g.condDisplayText, x0 + tagW + 8, y0 + 14.5);
    }

    for (const d of g.dividers) {
      ctx.save();
      ctx.strokeStyle = style.border;
      ctx.lineWidth = 1.25;
      ctx.setLineDash([5, 4]);
      ctx.beginPath();
      ctx.moveTo(x0 + 1, d.y);
      ctx.lineTo(x0 + g.w - 1, d.y);
      ctx.stroke();
      ctx.restore();

      ctx.fillStyle = theme.groupCondText;
      ctx.font = `500 11px ${FONT_SANS}`;
      ctx.textAlign = 'left';
      ctx.fillText(d.displayText, x0 + 10, d.y + 15);
    }
  }

  for (const ev of layout.events) {
    if (ev.kind === 'note') {
      const fold = 10;
      const { x, y, w, h } = ev;
      ctx.beginPath();
      ctx.moveTo(x + 6, y);
      ctx.lineTo(x + w - fold, y);
      ctx.lineTo(x + w, y + fold);
      ctx.lineTo(x + w, y + h - 6);
      ctx.quadraticCurveTo(x + w, y + h, x + w - 6, y + h);
      ctx.lineTo(x + 6, y + h);
      ctx.quadraticCurveTo(x, y + h, x, y + h - 6);
      ctx.lineTo(x, y + 6);
      ctx.quadraticCurveTo(x, y, x + 6, y);
      ctx.closePath();
      ctx.fillStyle = theme.noteBg;
      ctx.fill();
      ctx.strokeStyle = theme.noteBorder;
      ctx.lineWidth = 1.2;
      ctx.stroke();

      ctx.beginPath();
      ctx.moveTo(x + w - fold, y);
      ctx.lineTo(x + w - fold, y + fold);
      ctx.lineTo(x + w, y + fold);
      ctx.closePath();
      ctx.fillStyle = theme.noteFold;
      ctx.fill();
      ctx.strokeStyle = theme.noteBorder;
      ctx.lineWidth = 0.9;
      ctx.stroke();

      ctx.fillStyle = theme.noteText;
      ctx.font = `400 ${ev.fontSize}px ${FONT_SANS}`;
      ctx.textAlign = 'left';
      ctx.textBaseline = 'alphabetic';
      ev.lines.forEach((line, li) => {
        ctx.fillText(line, x + 10, y + 17 + li * 16);
      });
      continue;
    }

    if (ev.kind === 'message') {
      const isFail = ev.head === 'cross';
      const strokeColor = isFail ? theme.failArrow : (ev.dashed ? theme.dashedArrow : theme.syncArrow);
      const textColor = isFail ? theme.failArrow : (ev.dashed ? theme.msgTextDashed : theme.msgTextSolid);
      const strokeW = ev.dashed && !isFail ? 1.5 : 1.6;

      ctx.save();
      ctx.strokeStyle = strokeColor;
      ctx.lineWidth = strokeW;
      if (ev.dashed) ctx.setLineDash([5, 3.5]);

      if (ev.isSelf) {
        const sx = ev.fromX;
        const sy = ev.y;
        const ey = ev.endY;
        const rx = sx + ev.selfLoopW;
        const r = 6;
        const endTipX = sx + (ev.head === 'cross' ? 3 : 2);
        ctx.beginPath();
        ctx.moveTo(sx, sy);
        ctx.lineTo(rx - r, sy);
        ctx.quadraticCurveTo(rx, sy, rx, sy + r);
        ctx.lineTo(rx, ey - r);
        ctx.quadraticCurveTo(rx, ey, rx - r, ey);
        ctx.lineTo(endTipX, ey);
        ctx.stroke();
        ctx.restore();
        drawArrowHeadCanvas(ctx, sx + 1, ey, -1, ev.head, strokeColor);
      } else {
        const dir = ev.toX >= ev.fromX ? 1 : -1;
        const lineEndX = ev.head === 'filled' ? ev.toX - dir * 8 : (ev.head === 'cross' ? ev.toX - dir * 5 : ev.toX - dir * 1);
        const lineStartX = ev.bidirectional ? ev.fromX + dir * 8 : ev.fromX;
        ctx.beginPath();
        ctx.moveTo(lineStartX, ev.y);
        ctx.lineTo(lineEndX, ev.y);
        ctx.stroke();
        ctx.restore();
        drawArrowHeadCanvas(ctx, ev.toX, ev.y, dir, ev.head, strokeColor);
        if (ev.bidirectional) {
          drawArrowHeadCanvas(ctx, ev.fromX, ev.y, -dir, ev.head, strokeColor);
        }
      }

      if (ev.labelW > 0 && ev.labelH > 0) {
        traceRoundedRect(ctx, ev.labelX, ev.labelY, ev.labelW, ev.labelH, 4);
        ctx.fillStyle = theme.msgLabelBg;
        ctx.fill();
        ctx.strokeStyle = theme.msgLabelBorder;
        ctx.lineWidth = 0.75;
        ctx.stroke();

        let textStartX = ev.labelX + 6;
        if (ev.number !== null) {
          const cx = ev.labelX + 14;
          const cy = ev.labelY + ev.labelH / 2;
          ctx.beginPath();
          ctx.arc(cx, cy, 8.5, 0, Math.PI * 2);
          ctx.fillStyle = theme.autonumberBg;
          ctx.fill();
          ctx.fillStyle = theme.autonumberFg;
          ctx.font = `700 9.5px ${FONT_SANS}`;
          ctx.textAlign = 'center';
          ctx.textBaseline = 'alphabetic';
          ctx.fillText(ev.numberText, cx, cy + 3.4);
          textStartX += 22;
        }
        ctx.fillStyle = textColor;
        ctx.font = `400 ${ev.fontSize}px ${FONT_SANS}`;
        ctx.textAlign = 'left';
        ctx.textBaseline = 'alphabetic';
        const firstBaseline = ev.labelY + (ev.labelH - ev.lines.length * 16) / 2 + 12.2;
        ev.lines.forEach((line, li) => {
          ctx.fillText(line, textStartX, firstBaseline + li * 16);
        });
      }
    }
  }

  for (const p of layout.participants) {
    drawParticipantBoxCanvas(ctx, p, p.topY, palette);
    if (layout.showBottomBoxes) {
      drawParticipantBoxCanvas(ctx, p, p.bottomY, palette);
    }
  }

  ctx.restore();
  return layout;
}

// --- Share Studio 1080px Pure Mode Layout & Strictly Monotonic Safe Cuts (§4.3) ---

export function computeShareLayout(source, options = {}) {
  const targetWidth = Number(options.targetWidth) > 0 ? Number(options.targetWidth) : 452;
  const parsed = typeof source === 'string'
    ? parseSequenceDiagram(source, { closed: true })
    : { ok: true, diagram: source };
  if (!parsed.ok) return { ok: false, error: parsed };

  const diagram = parsed.diagram;
  const pCount = diagram.participantCount;
  const compact = pCount >= 5;
  const layout = layoutSequenceDiagram(diagram, {
    compact,
    measureText: options.measureText
  });

  const scale = layout.width > targetWidth ? (targetWidth / layout.width) : 1;
  const showScaleHint = pCount >= 7 && scale < 0.68;
  const captionH = options.showCaption === false ? 0 : 18;
  const hintH = showScaleHint ? 18 : 0;
  const diagramHeight = Math.ceil(layout.height * scale);
  const totalHeight = captionH + diagramHeight + hintH;

  // Strictly increasing deduplicated safeCuts after scaling
  const safeCuts = [];
  for (const y of layout.safeCuts) {
    const sy = Math.round(captionH + y * scale);
    if (safeCuts.length === 0 || sy - safeCuts[safeCuts.length - 1] >= 4) {
      safeCuts.push(sy);
    }
  }

  return {
    ok: true,
    diagram,
    layout,
    targetWidth,
    scale,
    compact,
    showScaleHint,
    scaleHintText: showScaleHint ? '宽幅时序图已等比缩放，建议在全屏查看高清原图' : '',
    captionText: `SEQUENCE DIAGRAM · ${diagram.participantCount} 参与者`,
    captionH,
    hintH,
    diagramWidth: Math.round(layout.width * scale),
    diagramHeight,
    totalHeight,
    safeCuts
  };
}

// --- Chat Inline Card HTML Generator & Interaction Binder (§1.2 & §2) ---

const SEQ_ICON_SVG =
  '<svg class="md-seq-icon" viewBox="0 0 16 16" width="14" height="14" aria-hidden="true" fill="none">' +
  '<rect x="1.5" y="1.5" width="4.5" height="3.2" rx="1" stroke="currentColor" stroke-width="1.3"/>' +
  '<rect x="10" y="1.5" width="4.5" height="3.2" rx="1" stroke="currentColor" stroke-width="1.3"/>' +
  '<line x1="3.75" y1="5" x2="3.75" y2="14.5" stroke="currentColor" stroke-width="1.2" stroke-dasharray="2 1.5"/>' +
  '<line x1="12.25" y1="5" x2="12.25" y2="14.5" stroke="currentColor" stroke-width="1.2" stroke-dasharray="2 1.5"/>' +
  '<path d="M4.5 8.5H11.5M9.5 6.8L11.5 8.5L9.5 10.2" stroke="currentColor" stroke-width="1.3" stroke-linecap="round" stroke-linejoin="round"/>' +
  '</svg>';

const EXPAND_ICON_SVG =
  '<svg viewBox="0 0 16 16" width="13" height="13" aria-hidden="true" fill="none">' +
  '<path d="M2.5 6V2.5H6M10 2.5H13.5V6M13.5 10V13.5H10M6 13.5H2.5V10" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"/>' +
  '</svg>';

export function renderSequenceCardHtml(source, options = {}) {
  const closed = options.closed !== false;
  const isDark = Boolean(options.isDark);
  const maxInlineHeight = Number(options.maxInlineHeight) > 0 ? Number(options.maxInlineHeight) : 460;
  const rawSource = String(source == null ? '' : source);
  const escapedSrc = escapeXml(rawSource);

  if (!closed) {
    return (
      `<div class="md-seq-card md-seq-streaming" data-seq-state="streaming" data-mermaid-src="${escapedSrc}">` +
      `<div class="md-seq-header">` +
        `<div class="md-seq-title">${SEQ_ICON_SVG}<span class="md-seq-pulse-dot" aria-hidden="true"></span><strong>生成时序图中…</strong></div>` +
        `<div class="md-seq-actions">` +
          `<div class="md-seq-tabs" role="tablist" aria-label="视图切换">` +
            `<button type="button" class="md-seq-tab" role="tab" aria-selected="false" disabled>图表</button>` +
            `<button type="button" class="md-seq-tab active" role="tab" aria-selected="true">源码</button>` +
          `</div>` +
          `<button type="button" class="mini-btn md-seq-copy-btn">复制</button>` +
        `</div>` +
      `</div>` +
      `<div class="md-seq-source-wrap"><pre class="md-seq-code"><code>${escapedSrc}</code></pre></div>` +
      `</div>`
    );
  }

  const parsed = parseSequenceDiagram(rawSource, { closed: true });

  if (!parsed.ok) {
    const tip = escapeXml(parsed.errorMessage || '语法无法解析，已回退源码展示');
    return (
      `<div class="md-seq-card md-seq-fallback" data-seq-state="fallback" data-mermaid-src="${escapedSrc}">` +
      `<div class="md-seq-header">` +
        `<div class="md-seq-title">${SEQ_ICON_SVG}<strong>mermaid</strong></div>` +
        `<div class="md-seq-actions">` +
          `<span class="md-seq-fallback-badge" title="${tip}">已回退源码</span>` +
          `<button type="button" class="mini-btn md-seq-copy-btn">复制</button>` +
        `</div>` +
      `</div>` +
      `<div class="md-seq-source-wrap"><pre class="md-seq-code"><code>${escapedSrc}</code></pre></div>` +
      `</div>`
    );
  }

  const layout = layoutSequenceDiagram(parsed.diagram);
  const svgHtml = renderSequenceDiagramSvg(layout, { isDark });
  const isCollapsed = layout.height > maxInlineHeight;
  const pCount = parsed.diagram.participantCount;
  const sCount = parsed.diagram.stepCount;

  return (
    `<div class="md-seq-card${isCollapsed ? ' is-collapsed' : ''}" data-seq-state="ready" ` +
    `data-seq-view="diagram" data-seq-width="${layout.width}" data-seq-height="${layout.height}" ` +
    `data-seq-participants="${pCount}" data-seq-steps="${sCount}" data-mermaid-src="${escapedSrc}">` +
    `<div class="md-seq-header${isCollapsed ? ' is-collapsible' : ''}"` +
    (isCollapsed ? ` data-seq-collapsible="true" title="点击标题空白处展开/收起完整时序图"` : '') + `>` +
      `<div class="md-seq-title">${SEQ_ICON_SVG}<strong>时序图</strong>` +
        `<span class="md-seq-meta-full"> · ${pCount} 参与者 · ${sCount} 步</span>` +
        `<span class="md-seq-meta-compact"> · ${pCount}×${sCount}</span>` +
      `</div>` +
      `<div class="md-seq-actions">` +
        `<div class="md-seq-tabs" role="tablist" aria-label="视图切换">` +
          `<button type="button" class="md-seq-tab active" role="tab" data-seq-tab="diagram" aria-selected="true">图表</button>` +
          `<button type="button" class="md-seq-tab" role="tab" data-seq-tab="source" aria-selected="false">源码</button>` +
        `</div>` +
        `<button type="button" class="mini-btn md-seq-copy-btn">复制</button>` +
        `<button type="button" class="mini-btn md-seq-fullscreen-btn" title="全屏查看" aria-label="全屏查看时序图">${EXPAND_ICON_SVG}</button>` +
      `</div>` +
    `</div>` +
    `<div class="md-seq-stage">` +
      `<div class="md-seq-shadow-left" aria-hidden="true"></div>` +
      `<div class="md-seq-shadow-right" aria-hidden="true"></div>` +
      `<div class="md-seq-viewport"${isCollapsed ? ` style="max-height:${maxInlineHeight}px"` : ''}>` +
        `<div class="md-seq-svg-host">${svgHtml}</div>` +
      `</div>` +
      (isCollapsed
        ? `<div class="md-seq-fade-mask" aria-hidden="true"></div>` +
          `<button type="button" class="md-seq-expand-bar" data-seq-expanded="false">展开完整时序图（共 ${sCount} 步） ▾\uFE0E</button>`
        : '') +
    `</div>` +
    `<div class="md-seq-source-wrap" hidden><pre class="md-seq-code"><code>${escapedSrc}</code></pre></div>` +
    `</div>`
  );
}

export function bindSequenceCardInteractions(cardEl, callbacks = {}) {
  if (!cardEl || typeof cardEl.querySelector !== 'function') return () => {};
  const cleanups = [];

  const viewport = cardEl.querySelector('.md-seq-viewport');
  const shadowLeft = cardEl.querySelector('.md-seq-shadow-left');
  const shadowRight = cardEl.querySelector('.md-seq-shadow-right');
  const updateScrollShadows = () => {
    if (!viewport) return;
    const canScroll = viewport.scrollWidth > viewport.clientWidth + 2;
    const showLeft = canScroll && viewport.scrollLeft > 2;
    const showRight = canScroll && (viewport.scrollLeft + viewport.clientWidth < viewport.scrollWidth - 2);
    if (shadowLeft) shadowLeft.classList.toggle('visible', showLeft);
    if (shadowRight) shadowRight.classList.toggle('visible', showRight);
  };
  if (viewport) {
    viewport.addEventListener('scroll', updateScrollShadows, { passive: true });
    cleanups.push(() => viewport.removeEventListener('scroll', updateScrollShadows));
    updateScrollShadows();
  }

  const tabBtns = cardEl.querySelectorAll('.md-seq-tab[data-seq-tab]');
  const stageEl = cardEl.querySelector('.md-seq-stage');
  const srcWrap = cardEl.querySelector('.md-seq-source-wrap');
  tabBtns.forEach(btn => {
    const onClick = () => {
      const target = btn.getAttribute('data-seq-tab');
      if (!target) return;
      cardEl.setAttribute('data-seq-view', target);
      tabBtns.forEach(b => {
        const active = b === btn;
        b.classList.toggle('active', active);
        b.setAttribute('aria-selected', active ? 'true' : 'false');
      });
      if (stageEl) stageEl.hidden = target !== 'diagram';
      if (srcWrap) srcWrap.hidden = target !== 'source';
      if (target === 'diagram') updateScrollShadows();
      if (typeof callbacks.onViewChange === 'function') {
        callbacks.onViewChange(target, cardEl);
      }
    };
    btn.addEventListener('click', onClick);
    cleanups.push(() => btn.removeEventListener('click', onClick));
  });

  const expandBtn = cardEl.querySelector('.md-seq-expand-bar');
  if (expandBtn && viewport) {
    const steps = cardEl.getAttribute('data-seq-steps') || '';
    const maxH = viewport.style.maxHeight || '460px';
    const onExpand = () => {
      const expanded = expandBtn.getAttribute('data-seq-expanded') === 'true';
      const next = !expanded;
      expandBtn.setAttribute('data-seq-expanded', next ? 'true' : 'false');
      cardEl.classList.toggle('is-collapsed', !next);
      viewport.style.maxHeight = next ? 'none' : maxH;
      expandBtn.textContent = next ? '收起 ▴\uFE0E' : `展开完整时序图（共 ${steps} 步） ▾\uFE0E`;
    };
    expandBtn.addEventListener('click', onExpand);
    cleanups.push(() => expandBtn.removeEventListener('click', onExpand));

    const headerEl = cardEl.querySelector('.md-seq-header[data-seq-collapsible="true"]');
    if (headerEl) {
      const onHeaderToggle = e => {
        if (e && e.target && typeof e.target.closest === 'function' && e.target.closest('.md-seq-actions, button, a, input')) {
          return;
        }
        if (cardEl.getAttribute('data-seq-view') === 'source') return;
        onExpand();
      };
      headerEl.addEventListener('click', onHeaderToggle);
      cleanups.push(() => headerEl.removeEventListener('click', onHeaderToggle));
    }
  }

  const copyBtn = cardEl.querySelector('.md-seq-copy-btn');
  if (copyBtn) {
    let copyTimer = null;
    const onCopy = async () => {
      const src = cardEl.getAttribute('data-mermaid-src') || '';
      try {
        if (typeof callbacks.onCopy === 'function') {
          await callbacks.onCopy(src, cardEl);
        } else if (typeof navigator !== 'undefined' && navigator.clipboard && navigator.clipboard.writeText) {
          await navigator.clipboard.writeText(src);
        }
        copyBtn.textContent = '已复制 ✓';
        if (copyTimer) clearTimeout(copyTimer);
        copyTimer = setTimeout(() => { copyBtn.textContent = '复制'; }, 1500);
      } catch {
        copyBtn.textContent = '复制失败';
        if (copyTimer) clearTimeout(copyTimer);
        copyTimer = setTimeout(() => { copyBtn.textContent = '复制'; }, 1500);
      }
    };
    copyBtn.addEventListener('click', onCopy);
    cleanups.push(() => {
      copyBtn.removeEventListener('click', onCopy);
      if (copyTimer) clearTimeout(copyTimer);
    });
  }

  const fsBtn = cardEl.querySelector('.md-seq-fullscreen-btn');
  if (fsBtn) {
    const onFs = () => {
      const src = cardEl.getAttribute('data-mermaid-src') || '';
      if (typeof callbacks.onFullscreen === 'function') {
        callbacks.onFullscreen(src, fsBtn, cardEl);
      }
    };
    fsBtn.addEventListener('click', onFs);
    cleanups.push(() => fsBtn.removeEventListener('click', onFs));
  }

  return () => {
    for (const fn of cleanups) fn();
  };
}

// --- Standalone SVG & Safe Bounded 2x PNG Export Helpers (Zero <foreignObject>, Zero OOM) ---

export function computeSafeExportDimensions(logicalW, logicalH, requestedScale = 2) {
  const w = Math.max(1, Number(logicalW) || 1);
  const h = Math.max(1, Number(logicalH) || 1);
  const req = typeof requestedScale === 'number' && Number.isFinite(requestedScale) && requestedScale > 0
    ? requestedScale
    : 2;
  const maxEdgeScale = Math.min(SEQ_LIMITS.MAX_EXPORT_EDGE_PX / w, SEQ_LIMITS.MAX_EXPORT_EDGE_PX / h);
  const maxAreaScale = Math.sqrt(SEQ_LIMITS.MAX_EXPORT_PIXELS / (w * h));
  let scale = Math.max(SEQ_LIMITS.MIN_EXPORT_SCALE, Math.min(req, maxEdgeScale, maxAreaScale));

  let outW = Math.max(1, Math.min(SEQ_LIMITS.MAX_EXPORT_EDGE_PX, Math.floor(w * scale)));
  let outH = Math.max(1, Math.min(SEQ_LIMITS.MAX_EXPORT_EDGE_PX, Math.floor(h * scale)));
  if (outW * outH > SEQ_LIMITS.MAX_EXPORT_PIXELS) {
    const shrink = Math.sqrt(SEQ_LIMITS.MAX_EXPORT_PIXELS / (outW * outH));
    scale *= shrink;
    outW = Math.max(1, Math.min(SEQ_LIMITS.MAX_EXPORT_EDGE_PX, Math.floor(w * scale)));
    outH = Math.max(1, Math.min(SEQ_LIMITS.MAX_EXPORT_EDGE_PX, Math.floor(h * scale)));
  }
  return { scale: Math.min(outW / w, outH / h), width: outW, height: outH };
}

export function exportSequenceSvgString(sourceOrDiagram, options = {}) {
  const diagram = typeof sourceOrDiagram === 'string'
    ? parseSequenceDiagram(sourceOrDiagram, { closed: true }).diagram
    : sourceOrDiagram;
  if (!diagram) return null;
  const layout = layoutSequenceDiagram(diagram, options);
  return '<?xml version="1.0" encoding="UTF-8"?>\n' + renderSequenceDiagramSvg(layout, options);
}

export function exportSequenceSvgBlob(sourceOrDiagram, options = {}) {
  const svgStr = exportSequenceSvgString(sourceOrDiagram, options);
  if (!svgStr || typeof Blob === 'undefined') return null;
  return new Blob([svgStr], { type: 'image/svg+xml;charset=utf-8' });
}

export function renderSequenceToOffscreenCanvas(sourceOrDiagram, options = {}) {
  if (typeof document === 'undefined') return null;
  try {
    const diagram = typeof sourceOrDiagram === 'string'
      ? parseSequenceDiagram(sourceOrDiagram, { closed: true }).diagram
      : sourceOrDiagram;
    if (!diagram) return null;

    const layout = layoutSequenceDiagram(diagram, options);
    const dims = computeSafeExportDimensions(layout.width, layout.height, options.scale);
    const canvas = document.createElement('canvas');
    canvas.width = dims.width;
    canvas.height = dims.height;
    const ctx = canvas.getContext('2d');
    if (!ctx) return null;
    drawSequenceDiagramToCanvas(ctx, layout, {
      isDark: Boolean(options.isDark),
      shareMode: Boolean(options.shareMode),
      scale: dims.scale
    });
    return canvas;
  } catch {
    return null;
  }
}

export function exportSequencePngDataUrl(sourceOrDiagram, options = {}) {
  const canvas = renderSequenceToOffscreenCanvas(sourceOrDiagram, options);
  return canvas ? canvas.toDataURL('image/png') : null;
}

export function exportSequencePngBlob(sourceOrDiagram, options = {}) {
  return new Promise(resolve => {
    const canvas = renderSequenceToOffscreenCanvas(sourceOrDiagram, options);
    if (!canvas || typeof canvas.toBlob !== 'function') {
      resolve(null);
      return;
    }
    canvas.toBlob(blob => resolve(blob || null), 'image/png');
  });
}
