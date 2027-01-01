// Zero-dependency Agent cross-session protocol card parser/renderer &
// unified floating chat navigation dock helpers for iFlyTerm Web Chat.
// Strictly aligned with chat_reading_navigation_ui_design.md v1.1.
// Pure ES Module (runs in both Browser and Node.js without DOM).

export const NAV_DOCK_STORAGE_KEY = 'ifly_nav_dock_side_v1';
export const NAV_DOCK_IDLE_FADE_MS = 1800;
export const NAV_DOCK_IDLE_OPACITY = 0.30;
export const NAV_JUMP_BADGE_HOLD_MS = 1600;
export const NAV_JUMP_TOP_OFFSET_PX = 16;
export const NAV_ANCHOR_REF_OFFSET_PX = NAV_JUMP_TOP_OFFSET_PX;
export const PROTOCOL_MAX_INPUT_BYTES = 65536;

// v1.1 Morandi soft-wash 6-state semantic theme tokens (all WCAG 2.1 AA >= 5.02:1)
export const AGENT_PROTOCOL_THEMES = Object.freeze({
  req: Object.freeze({
    key: 'req',
    paletteKey: 'sky',
    badgeLabel: '请求',
    light: Object.freeze({ washBg: '#F4F8FB', border: 'rgba(58,132,166,0.26)', accentBar: '#3A84A6', badgeFg: '#1D6485', badgeBg: 'rgba(58,132,166,0.13)' }),
    dark:  Object.freeze({ washBg: '#162432', border: 'rgba(95,168,202,0.32)', accentBar: '#5FA8CA', badgeFg: '#8CC8E3', badgeBg: 'rgba(95,168,202,0.18)' })
  }),
  ack: Object.freeze({
    key: 'ack',
    paletteKey: 'slate',
    badgeLabel: '已回执',
    light: Object.freeze({ washBg: '#F6F7F9', border: 'rgba(100,116,139,0.26)', accentBar: '#64748B', badgeFg: '#465569', badgeBg: 'rgba(100,116,139,0.13)' }),
    dark:  Object.freeze({ washBg: '#19202B', border: 'rgba(148,163,184,0.30)', accentBar: '#94A3B8', badgeFg: '#C0CBD8', badgeBg: 'rgba(148,163,184,0.18)' })
  }),
  done_pass: Object.freeze({
    key: 'done_pass',
    paletteKey: 'emerald',
    badgeLabel: '已完成',
    light: Object.freeze({ washBg: '#F3FAF7', border: 'rgba(52,140,114,0.26)', accentBar: '#348C72', badgeFg: '#1F6F58', badgeBg: 'rgba(52,140,114,0.13)' }),
    dark:  Object.freeze({ washBg: '#15262B', border: 'rgba(91,180,154,0.32)', accentBar: '#5BB49A', badgeFg: '#88CDB8', badgeBg: 'rgba(91,180,154,0.18)' })
  }),
  done_rework: Object.freeze({
    key: 'done_rework',
    paletteKey: 'coral',
    badgeLabel: '需修改',
    light: Object.freeze({ washBg: '#FCF6F4', border: 'rgba(196,107,82,0.28)', accentBar: '#C46B52', badgeFg: '#9E4B35', badgeBg: 'rgba(196,107,82,0.13)' }),
    dark:  Object.freeze({ washBg: '#261D22', border: 'rgba(210,133,112,0.34)', accentBar: '#D28570', badgeFg: '#E6A593', badgeBg: 'rgba(210,133,112,0.18)' })
  }),
  ping: Object.freeze({
    key: 'ping',
    paletteKey: 'amber',
    badgeLabel: '催办',
    // Note: Light text uses calibrated #92400E (6.12:1 / >=5.76:1), never #9A5B13
    light: Object.freeze({ washBg: '#FDF9F2', border: 'rgba(194,125,46,0.28)', accentBar: '#C27D2E', badgeFg: '#92400E', badgeBg: 'rgba(194,125,46,0.12)' }),
    dark:  Object.freeze({ washBg: '#24211A', border: 'rgba(212,155,75,0.34)', accentBar: '#D49B4B', badgeFg: '#E5B97A', badgeBg: 'rgba(212,155,75,0.18)' })
  }),
  progress: Object.freeze({
    key: 'progress',
    paletteKey: 'indigo',
    badgeLabel: '进展',
    light: Object.freeze({ washBg: '#F5F6FC', border: 'rgba(99,104,184,0.26)', accentBar: '#6368B8', badgeFg: '#464B9E', badgeBg: 'rgba(99,104,184,0.13)' }),
    dark:  Object.freeze({ washBg: '#1B1F33', border: 'rgba(138,144,220,0.32)', accentBar: '#8A90DC', badgeFg: '#B2B7EE', badgeBg: 'rgba(138,144,220,0.18)' })
  })
});

// Exact 24x24 vector SVG icons from UI design spec §2.2 & §1.4 (zero raw emojis)
export const CHAT_NAV_SVG_ICONS = Object.freeze({
  ic_nav_user_prev:
    '<svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6.5 14.5L12 9l5.5 5.5"/></svg>',
  ic_nav_user_anchor:
    '<svg viewBox="0 0 24 24" width="13" height="13" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="8.5" r="3.5"/><path d="M5.5 19.5c0-3.3 2.9-5.5 6.5-5.5s6.5 2.2 6.5 5.5"/></svg>',
  ic_nav_user_next:
    '<svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6.5 9.5L12 15l5.5-5.5"/></svg>',
  ic_nav_to_bottom:
    '<svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 4.5v10.5"/><path d="M7.5 10.5L12 15l4.5-4.5"/><path d="M6 19.5h12"/></svg>',
  ic_nav_dock_flip:
    '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M7 8l-4 4 4 4"/><path d="M17 8l4 4-4 4"/><path d="M3 12h18"/></svg>',
  ic_peer_proto_exchange:
    '<svg viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M7 8h11m0 0-3-3m3 3-3 3"/><path d="M17 16H6m0 0 3-3m-3 3 3 3"/></svg>'
});

// Priority: DONE > PROGRESS > ACK > PING > REQ > NOTE (§1.1)
const KIND_PRIORITY = Object.freeze({
  DONE: 6,
  PROGRESS: 5,
  ACK: 4,
  PING: 3,
  REQ: 2,
  NOTE: 1
});

// Strictly linear single-tag regex (consumed in a bounded loop, zero nested-quantifier ReDoS)
const SINGLE_TAG_RE = /^\[\s*(?:(ACK|DONE|PING|PROGRESS|NOTE)\s+)?(REQ-[A-Za-z0-9][A-Za-z0-9_-]{1,59})(?:\s+(@[^\]\r\n]{1,64}))?\s*\]/i;
const PLACEHOLDER_REQ_RE = /^REQ-(?:XXXX|0000(?:-00)?$)/i;
const REQ_SHORT_CODE_RE = /^REQ-([A-Za-z0-9]{4})(?:-|$)/i;
const ALIAS_MAPPING_LINE_RE = /^\[iFlyTerm\s*别名映射:\s*([^\r\n\]]+)\]$/;
const ALIAS_PAIR_RE = /@([^\s=<>()[\];,]+)\s*=>\s*#([A-Za-z0-9]{4})/g;
const REPLY_GUIDE_HEADER_RE = /^\[iFlyTerm\s*协同回信指引\]/;
const REPLY_GUIDE_PEER_RE = /兄弟会话\s*#([A-Za-z0-9]{4})/;
const SELF_REPORT_PEER_RE = /(?:来自|我是[^@#\r\n]{0,12})?\s*(@[^\s()[\],，。；：!?！？]{1,24})\s*\(\s*#([A-Za-z0-9]{4})\s*\)/;
// Standalone explicit verdict token (rejects hyphen/underscore code identifiers like fail-closed)
const VERDICT_TOKEN_RE = /(?<![A-Za-z0-9_-])(PASS|AGREE|APPROVED|REWORK|REVISE|FAIL|REJECT|BLOCKED)(?![A-Za-z0-9_-])/i;
const REWORK_VERDICT_SET = new Set(['REWORK', 'REVISE', 'FAIL', 'REJECT', 'BLOCKED']);
const BRACKET_HEADING_RE = /^【([^】]{1,80})】(.*)$/;
const MD_HEADING_RE = /^#{1,4}\s+(.+)$/;
const ORDERED_LIST_RE = /^(\d{1,3}[.)、])\s+(.+)$/;
const BULLET_LIST_RE = /^([-*•])\s+(.+)$/;

// Linear-time file path matcher (Windows drive paths, Unix paths with 2+ segments, or repo code paths)
const FILE_PATH_RE = /(?:https?:\/\/\S+)|(?:[A-Za-z]:[\\/][^\s"'`<>()[\]，。；：！？]+)|(?:(?<![A-Za-z0-9_:])\/(?:[A-Za-z0-9._-]+\/)+[A-Za-z0-9._-]+(?:\.[A-Za-z0-9]{1,10})?(?::\d+(?:-\d+)?)?)|(?:(?<![A-Za-z0-9_./:-])[A-Za-z0-9_-]+(?:\/[A-Za-z0-9._-]+)+\.(?:md|kt|java|js|mjs|ts|tsx|go|css|html|xml|json|yml|yaml|sh|ps1|png|svg)(?::\d+(?:-\d+)?)?)/g;

export function escapeHtml(str) {
  return String(str == null ? '' : str)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

export function normalizeShortCode(raw) {
  if (!raw) return '';
  let s = String(raw).trim().toLowerCase();
  if (s.startsWith('#')) s = s.slice(1);
  if (s.length > 4 && /^[0-9a-f-]+$/.test(s)) {
    s = s.replace(/[^a-z0-9]/g, '').slice(0, 4);
  }
  return /^[a-z0-9]{4}$/.test(s) ? s : '';
}

function normalizeAliasMap(rawMap) {
  const out = new Map();
  if (!rawMap) return out;
  const entries = rawMap instanceof Map ? Array.from(rawMap.entries()) : Object.entries(rawMap);
  for (const [k, v] of entries) {
    const code = normalizeShortCode(k);
    const val = String(v == null ? '' : v).trim();
    if (code && val) {
      out.set(code, val.startsWith('@') ? val : '@' + val);
    }
  }
  return out;
}

function extractTechnicalFootnotes(text) {
  const lines = text.split('\n');
  const bodyLines = [];
  const aliasMappings = [];
  const rawAliasLines = [];
  let replyGuide = '';
  let replyGuideShort = '';

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const trimmed = line.trim();
    const aliasMatch = ALIAS_MAPPING_LINE_RE.exec(trimmed);
    if (aliasMatch) {
      rawAliasLines.push(trimmed);
      ALIAS_PAIR_RE.lastIndex = 0;
      let pm;
      while ((pm = ALIAS_PAIR_RE.exec(aliasMatch[1])) !== null) {
        aliasMappings.push({
          alias: '@' + pm[1],
          shortCode: pm[2].toLowerCase()
        });
      }
      continue;
    }
    if (REPLY_GUIDE_HEADER_RE.test(trimmed)) {
      replyGuide = replyGuide ? (replyGuide + '\n' + trimmed) : trimmed;
      const peerM = REPLY_GUIDE_PEER_RE.exec(trimmed);
      if (peerM && !replyGuideShort) {
        replyGuideShort = peerM[1].toLowerCase();
      }
      continue;
    }
    bodyLines.push(line);
  }

  return {
    cleanText: bodyLines.join('\n').trim(),
    aliasMappings,
    rawAliasLines,
    replyGuide,
    replyGuideShort
  };
}

function resolveSenderAlias({
  primaryKind,
  reqId,
  bodyAfterTags,
  selfShortCode,
  aliasMap,
  aliasMappings,
  replyGuideShort
}) {
  const selfShort = normalizeShortCode(selfShortCode);
  const inlineMap = new Map();
  for (const item of aliasMappings) {
    if (item.shortCode && !inlineMap.has(item.shortCode)) {
      inlineMap.set(item.shortCode, item.alias);
    }
  }

  const lookup = code => {
    const c = normalizeShortCode(code);
    if (!c) return '';
    return aliasMap.get(c) || inlineMap.get(c) || ('#' + c);
  };

  // Priority 1: Explicit [iFlyTerm 协同回信指引] peer short code
  if (replyGuideShort && replyGuideShort !== selfShort) {
    return lookup(replyGuideShort);
  }

  const reqShortMatch = REQ_SHORT_CODE_RE.exec(reqId || '');
  const reqShort = reqShortMatch ? reqShortMatch[1].toLowerCase() : '';

  // Priority 2: REQ / PING initiated by peer
  if (primaryKind === 'REQ' || primaryKind === 'PING') {
    if (reqShort && reqShort !== selfShort) {
      return lookup(reqShort);
    }
    return '';
  }

  // Priority 3: ACK / DONE / PROGRESS / NOTE
  if (reqShort && reqShort !== selfShort) {
    return lookup(reqShort);
  }

  // When reqShort == selfShort (someone replying to our own request), NEVER label as "from self"!
  const firstSentence = String(bodyAfterTags || '').slice(0, 200).split('\n')[0] || '';
  const selfReport = SELF_REPORT_PEER_RE.exec(firstSentence);
  if (selfReport) {
    const reportedShort = selfReport[2].toLowerCase();
    if (reportedShort !== selfShort) {
      return aliasMap.get(reportedShort) || selfReport[1];
    }
  }

  // Unique non-self entry from [iFlyTerm 别名映射: ...]
  const nonSelfInline = [];
  const seenNonSelf = new Set();
  for (const entry of aliasMappings) {
    if (entry.shortCode && entry.shortCode !== selfShort && !seenNonSelf.has(entry.shortCode)) {
      seenNonSelf.add(entry.shortCode);
      nonSelfInline.push(entry);
    }
  }
  if (nonSelfInline.length === 1) {
    const only = nonSelfInline[0];
    return aliasMap.get(only.shortCode) || only.alias;
  }

  // Ambiguous or unknown -> conservatively leave empty so generic fallback title is used
  return '';
}

function buildProtocolTitle(themeKey, senderAlias) {
  const hasSender = Boolean(senderAlias);
  switch (themeKey) {
    case 'req':
      return hasSender ? `收到来自 ${senderAlias} 的请求` : '收到 Agent 协同请求';
    case 'ack':
      return hasSender ? `收到来自 ${senderAlias} 的回执` : '收到 Agent 协同回执';
    case 'done_rework':
      return hasSender ? `收到来自 ${senderAlias} 的退回意见` : '收到 Agent 复核意见';
    case 'done_pass':
      return hasSender ? `收到来自 ${senderAlias} 的答复` : '收到 Agent 协同答复';
    case 'ping':
      return hasSender ? `收到来自 ${senderAlias} 的催办` : '收到 Agent 进度催办';
    case 'progress':
    default:
      return hasSender ? `收到来自 ${senderAlias} 的进展同步` : '收到 Agent 进展同步';
  }
}

export function shortenDisplayPath(rawPath, maxLen = 42) {
  const s = String(rawPath || '');
  if (s.length <= maxLen) return s;
  const sep = s.includes('\\') && !s.includes('/') ? '\\' : '/';
  const parts = s.split(/[\\/]/);
  if (parts.length <= 2) {
    return s.slice(0, Math.max(8, maxLen - 14)) + '…' + s.slice(-12);
  }
  const tail = parts.slice(-2).join(sep);
  const head = parts[0] || '';
  const candidate = `${head}${sep}…${sep}${tail}`;
  if (candidate.length <= maxLen) return candidate;
  const fileOnly = parts[parts.length - 1];
  if (fileOnly.length + 4 <= maxLen) return `…${sep}${fileOnly}`;
  return '…' + fileOnly.slice(-(maxLen - 1));
}

export function extractInlineTokens(line) {
  const s = String(line == null ? '' : line);
  const tokens = [];
  if (!s) return tokens;

  FILE_PATH_RE.lastIndex = 0;
  let lastIdx = 0;
  let match;
  let guard = 0;
  while ((match = FILE_PATH_RE.exec(s)) !== null && guard < 120) {
    guard++;
    const matched = match[0];
    const start = match.index;
    // Skip http/https URLs so they stay plain text (not misclassified as local file paths)
    if (/^https?:\/\//i.test(matched)) continue;
    // Trim trailing punctuation commonly attached in prose
    let trimmedPath = matched;
    while (trimmedPath.length > 3 && /[.,;:!?)]$/.test(trimmedPath)) {
      trimmedPath = trimmedPath.slice(0, -1);
    }
    if (start > lastIdx) {
      tokens.push({ type: 'text', value: s.slice(lastIdx, start) });
    }
    tokens.push({
      type: 'path',
      path: trimmedPath,
      display: shortenDisplayPath(trimmedPath)
    });
    lastIdx = start + trimmedPath.length;
  }
  if (lastIdx < s.length) {
    tokens.push({ type: 'text', value: s.slice(lastIdx) });
  }
  return tokens;
}

export function parseStructuredProtocolBody(bodyText) {
  const safeText = String(bodyText == null ? '' : bodyText).slice(0, PROTOCOL_MAX_INPUT_BYTES);
  const lines = safeText.replace(/\r\n/g, '\n').replace(/\r/g, '\n').split('\n');
  const blocks = [];
  let curList = null;

  const flushList = () => {
    if (curList && curList.items.length > 0) {
      blocks.push(curList);
    }
    curList = null;
  };

  for (let i = 0; i < lines.length; i++) {
    const trimmed = lines[i].trim();
    if (!trimmed) {
      flushList();
      continue;
    }

    const brHead = BRACKET_HEADING_RE.exec(trimmed);
    if (brHead) {
      flushList();
      blocks.push({ type: 'heading', text: brHead[1].trim() });
      const tail = brHead[2].trim();
      if (tail) {
        blocks.push({ type: 'paragraph', text: tail, tokens: extractInlineTokens(tail) });
      }
      continue;
    }

    const mdHead = MD_HEADING_RE.exec(trimmed);
    if (mdHead) {
      flushList();
      blocks.push({ type: 'heading', text: mdHead[1].trim() });
      continue;
    }

    const ordM = ORDERED_LIST_RE.exec(trimmed);
    if (ordM) {
      if (!curList || !curList.ordered) {
        flushList();
        curList = { type: 'list', ordered: true, items: [] };
      }
      curList.items.push({
        marker: ordM[1],
        text: ordM[2],
        tokens: extractInlineTokens(ordM[2])
      });
      continue;
    }

    const bulM = BULLET_LIST_RE.exec(trimmed);
    if (bulM) {
      if (!curList || curList.ordered) {
        flushList();
        curList = { type: 'list', ordered: false, items: [] };
      }
      curList.items.push({
        marker: '•',
        text: bulM[2],
        tokens: extractInlineTokens(bulM[2])
      });
      continue;
    }

    flushList();
    blocks.push({
      type: 'paragraph',
      text: trimmed,
      tokens: extractInlineTokens(trimmed)
    });
  }
  flushList();
  return blocks;
}

/**
 * Deterministic, conservative parser for Agent cross-session protocol messages (§1.1 - §1.4).
 * Returns `null` for any normal human message (never mis-folds normal user prompts).
 */
export function parseAgentProtocolMessage(item, ctx = {}) {
  if (!item || typeof item !== 'object') return null;
  const role = String(item.role || '').trim().toLowerCase();
  if (role !== 'user') return null;

  const meta = item.meta || ctx.meta || {};
  if (meta.isVoice || item.isVoice) return null;
  if (Array.isArray(meta.images) && meta.images.length > 0) return null;
  if (Array.isArray(item.images) && item.images.length > 0) return null;
  if (meta.hasQuote || item.hasQuote || meta.quoteText) return null;

  const rawText = String(item.text != null ? item.text : (item.content != null ? item.content : ''));
  if (!rawText) return null;
  const normalized = rawText.replace(/\r\n/g, '\n').replace(/\r/g, '\n');

  // Inspect only bounded head for fast linear matching even on 64KB+ messages
  const trimmedHead = normalized.trimStart();
  if (!trimmedHead || trimmedHead.startsWith('[引用消息')) return null;

  // Separate technical footnotes ([iFlyTerm 别名映射: ...] & [iFlyTerm 协同回信指引])
  const { cleanText, aliasMappings, rawAliasLines, replyGuide, replyGuideShort } =
    extractTechnicalFootnotes(normalized.slice(0, PROTOCOL_MAX_INPUT_BYTES));
  if (!cleanText) return null;

  const nlIdx = cleanText.indexOf('\n');
  const firstLine = (nlIdx >= 0 ? cleanText.slice(0, nlIdx) : cleanText).trim();
  if (!firstLine.startsWith('[')) return null;

  // Bounded linear loop consuming leading protocol tags on the first non-empty line
  const matchedTags = [];
  let cursor = 0;
  for (let count = 0; count < 8 && cursor < firstLine.length; count++) {
    while (cursor < firstLine.length && (firstLine[cursor] === ' ' || firstLine[cursor] === '\t')) {
      cursor++;
    }
    if (cursor >= firstLine.length || firstLine[cursor] !== '[') break;
    const slice = firstLine.slice(cursor, Math.min(firstLine.length, cursor + 160));
    const m = SINGLE_TAG_RE.exec(slice);
    if (!m) break;
    const kind = m[1] ? m[1].toUpperCase() : 'REQ';
    const reqId = m[2];
    const mention = m[3] || '';
    cursor += m[0].length;
    if (!PLACEHOLDER_REQ_RE.test(reqId)) {
      matchedTags.push({ kind, reqId, mention });
    }
  }

  if (matchedTags.length === 0) return null;

  // Choose primary tag strictly by priority: DONE > PROGRESS > ACK > PING > REQ > NOTE
  let primary = matchedTags[0];
  for (let i = 1; i < matchedTags.length; i++) {
    if ((KIND_PRIORITY[matchedTags[i].kind] || 0) > (KIND_PRIORITY[primary.kind] || 0)) {
      primary = matchedTags[i];
    }
  }

  const firstLineRest = firstLine.slice(cursor).trim();
  const restLines = nlIdx >= 0 ? cleanText.slice(nlIdx + 1) : '';
  const bodyAfterTags = [firstLineRest, restLines].filter(Boolean).join('\n').trim();

  // Extract explicit verdict ONLY for DONE cards, preferring earliest standalone token in first line / head
  let verdict = '';
  if (primary.kind === 'DONE') {
    const firstNonEmptyLine = (bodyAfterTags.split('\n').find(l => l.trim()) || '').trim().slice(0, 120);
    const headProbe = bodyAfterTags.slice(0, 120);
    const m = VERDICT_TOKEN_RE.exec(firstNonEmptyLine) || VERDICT_TOKEN_RE.exec(headProbe);
    if (m) {
      verdict = m[1].toUpperCase();
    }
  }

  // Select v1.1 6-state semantic theme variant
  let themeKey;
  if (primary.kind === 'DONE') {
    themeKey = REWORK_VERDICT_SET.has(verdict) ? 'done_rework' : 'done_pass';
  } else if (primary.kind === 'ACK') {
    themeKey = 'ack';
  } else if (primary.kind === 'PING') {
    themeKey = 'ping';
  } else if (primary.kind === 'PROGRESS' || primary.kind === 'NOTE') {
    themeKey = 'progress';
  } else {
    themeKey = 'req';
  }

  const theme = AGENT_PROTOCOL_THEMES[themeKey];
  const VERDICT_LABEL_MAP = { PASS: '通过', REWORK: '需修改', FAIL: '未通过', BLOCKED: '已阻塞' };
  const badgeLabel = (primary.kind === 'DONE' && verdict)
    ? (VERDICT_LABEL_MAP[verdict] || theme.badgeLabel)
    : theme.badgeLabel;

  const aliasMap = normalizeAliasMap(ctx.aliasMap);
  const senderAlias = resolveSenderAlias({
    primaryKind: primary.kind,
    reqId: primary.reqId,
    bodyAfterTags,
    selfShortCode: ctx.selfShortCode || '',
    aliasMap,
    aliasMappings,
    replyGuideShort
  });

  const title = buildProtocolTitle(themeKey, senderAlias);
  const summaryRaw = firstLineRest || (bodyAfterTags.split('\n').find(l => l.trim()) || '').trim();
  const summary = summaryRaw.length > 96 ? (summaryRaw.slice(0, 95).trimEnd() + '…') : summaryRaw;

  const blocks = parseStructuredProtocolBody(bodyAfterTags);

  const footnoteParts = [];
  if (aliasMappings.length > 0) {
    footnoteParts.push(`别名映射 (${aliasMappings.length})`);
  } else if (rawAliasLines.length > 0) {
    footnoteParts.push('别名映射');
  }
  if (replyGuide) {
    footnoteParts.push('协同指引');
  }
  const footnoteSummary = footnoteParts.length > 0 ? ('技术附注：' + footnoteParts.join(' · ')) : '';
  const footnoteRaw = [...rawAliasLines, ...(replyGuide ? [replyGuide] : [])].join('\n');

  return {
    isProtocol: true,
    kind: primary.kind,
    themeKey,
    theme,
    reqId: primary.reqId,
    allTags: matchedTags,
    verdict,
    badgeLabel,
    senderAlias,
    title,
    summary,
    bodyText: bodyAfterTags,
    blocks,
    hasFootnotes: footnoteParts.length > 0,
    footnoteSummary,
    footnoteRaw,
    aliasMappings,
    rawText
  };
}

// --- Web Protocol Card HTML Renderer & Binder (§1.4) ---

function renderInlineTokensHtml(tokens) {
  return tokens.map(tok => {
    if (tok.type === 'path') {
      return (
        `<button type="button" class="peer-proto-path-pill" data-copy-path="${escapeHtml(tok.path)}" ` +
        `title="点击复制路径: ${escapeHtml(tok.path)}">${escapeHtml(tok.display)}</button>`
      );
    }
    return escapeHtml(tok.value);
  }).join('');
}

export function renderAgentProtocolCardHtml(parsed, options = {}) {
  if (!parsed || !parsed.isProtocol) return '';
  const isDark = Boolean(options.isDark);
  const expanded = Boolean(options.expanded);
  const colors = isDark ? parsed.theme.dark : parsed.theme.light;

  const styleVars =
    `--p-wash:${colors.washBg};--p-bd:${colors.border};--p-bar:${colors.accentBar};` +
    `--p-badge-fg:${colors.badgeFg};--p-badge-bg:${colors.badgeBg};`;

  const blocksHtml = parsed.blocks.map(b => {
    if (b.type === 'heading') {
      return `<div class="peer-proto-section-heading">${escapeHtml(b.text)}</div>`;
    }
    if (b.type === 'list') {
      const itemsHtml = b.items.map(it =>
        `<li class="peer-proto-list-item"><span class="peer-proto-list-marker">${escapeHtml(it.marker)}</span>` +
        `<span class="peer-proto-list-text">${renderInlineTokensHtml(it.tokens)}</span></li>`
      ).join('');
      return `<ul class="peer-proto-list">${itemsHtml}</ul>`;
    }
    return `<p class="peer-proto-para">${renderInlineTokensHtml(b.tokens)}</p>`;
  }).join('');

  const footnotesHtml = parsed.hasFootnotes
    ? `<details class="peer-proto-footnotes"><summary>${escapeHtml(parsed.footnoteSummary)}</summary>` +
      `<pre class="peer-proto-footnote-raw">${escapeHtml(parsed.footnoteRaw)}</pre></details>`
    : '';

  return (
    `<div class="peer-proto-card${expanded ? ' is-expanded' : ''}" data-proto-kind="${escapeHtml(parsed.themeKey)}" ` +
    `data-req-id="${escapeHtml(parsed.reqId)}" style="${styleVars}">` +
      `<button type="button" class="peer-proto-header" aria-expanded="${expanded ? 'true' : 'false'}">` +
        `<span class="peer-proto-icon" style="color:${colors.accentBar}">${CHAT_NAV_SVG_ICONS.ic_peer_proto_exchange}</span>` +
        `<span class="peer-proto-title">${escapeHtml(parsed.title)}</span>` +
        (parsed.summary ? `<span class="peer-proto-summary"> · ${escapeHtml(parsed.summary)}</span>` : '') +
        `<span class="peer-proto-right">` +
          `<span class="peer-proto-req-id">${escapeHtml(parsed.reqId)}</span>` +
          `<span class="peer-proto-badge" style="color:${colors.badgeFg};background:${colors.badgeBg}">${escapeHtml(parsed.badgeLabel)}</span>` +
          `<span class="peer-proto-chevron" aria-hidden="true">${expanded ? '▾\uFE0E' : '▸\uFE0E'}</span>` +
        `</span>` +
      `</button>` +
      `<div class="peer-proto-body"${expanded ? '' : ' hidden'}>` +
        `<div class="peer-proto-content">${blocksHtml}</div>` +
        footnotesHtml +
        `<div class="peer-proto-footer" title="点击空白处可收起">` +
          `<span class="peer-proto-footer-hint">点击空白处可收起</span>` +
          `<div class="peer-proto-footer-actions">` +
            `<button type="button" class="mini-btn peer-proto-copy-raw">复制原文</button>` +
            `<button type="button" class="mini-btn peer-proto-collapse-btn">收起 ▴\uFE0E</button>` +
          `</div>` +
        `</div>` +
      `</div>` +
    `</div>`
  );
}

export function bindAgentProtocolCard(cardEl, rawText, callbacks = {}) {
  if (!cardEl || typeof cardEl.querySelector !== 'function') return () => {};
  const cleanups = [];
  const headerBtn = cardEl.querySelector('.peer-proto-header');
  const bodyEl = cardEl.querySelector('.peer-proto-body');
  const chevronEl = cardEl.querySelector('.peer-proto-chevron');
  const footerEl = cardEl.querySelector('.peer-proto-footer');
  const collapseBtn = cardEl.querySelector('.peer-proto-collapse-btn');
  const copyRawBtn = cardEl.querySelector('.peer-proto-copy-raw');

  const setExpanded = next => {
    cardEl.classList.toggle('is-expanded', next);
    if (headerBtn) headerBtn.setAttribute('aria-expanded', next ? 'true' : 'false');
    if (bodyEl) bodyEl.hidden = !next;
    if (chevronEl) chevronEl.textContent = next ? '▾\uFE0E' : '▸\uFE0E';
    if (typeof callbacks.onToggle === 'function') callbacks.onToggle(next, cardEl);
  };

  if (headerBtn) {
    const onHeader = () => setExpanded(!cardEl.classList.contains('is-expanded'));
    headerBtn.addEventListener('click', onHeader);
    cleanups.push(() => headerBtn.removeEventListener('click', onHeader));
  }
  if (footerEl) {
    const onFooter = e => {
      if (e && e.target && typeof e.target.closest === 'function' && e.target.closest('button, a, input, [data-copy-path], .peer-proto-footer-actions')) {
        return;
      }
      setExpanded(false);
    };
    footerEl.addEventListener('click', onFooter);
    cleanups.push(() => footerEl.removeEventListener('click', onFooter));
  }
  if (collapseBtn) {
    const onCollapse = e => {
      if (e && typeof e.stopPropagation === 'function') e.stopPropagation();
      setExpanded(false);
    };
    collapseBtn.addEventListener('click', onCollapse);
    cleanups.push(() => collapseBtn.removeEventListener('click', onCollapse));
  }
  if (copyRawBtn) {
    let timer = null;
    const onCopy = async () => {
      try {
        if (typeof callbacks.onCopyRaw === 'function') {
          await callbacks.onCopyRaw(rawText, cardEl);
        } else if (typeof navigator !== 'undefined' && navigator.clipboard && navigator.clipboard.writeText) {
          await navigator.clipboard.writeText(rawText);
        }
        copyRawBtn.textContent = '已复制 ✓';
        if (timer) clearTimeout(timer);
        timer = setTimeout(() => { copyRawBtn.textContent = '复制原文'; }, 1500);
      } catch {
        copyRawBtn.textContent = '复制失败';
        if (timer) clearTimeout(timer);
        timer = setTimeout(() => { copyRawBtn.textContent = '复制原文'; }, 1500);
      }
    };
    copyRawBtn.addEventListener('click', onCopy);
    cleanups.push(() => {
      copyRawBtn.removeEventListener('click', onCopy);
      if (timer) clearTimeout(timer);
    });
  }

  const pathPills = cardEl.querySelectorAll('.peer-proto-path-pill[data-copy-path]');
  pathPills.forEach(btn => {
    const onPath = async () => {
      const p = btn.getAttribute('data-copy-path') || '';
      if (!p) return;
      if (typeof callbacks.onPathClick === 'function') {
        await callbacks.onPathClick(p, btn);
      } else if (typeof navigator !== 'undefined' && navigator.clipboard && navigator.clipboard.writeText) {
        try { await navigator.clipboard.writeText(p); } catch {}
      }
    };
    btn.addEventListener('click', onPath);
    cleanups.push(() => btn.removeEventListener('click', onPath));
  });

  return () => {
    for (const fn of cleanups) fn();
  };
}

// --- Unified Floating Chat Navigation Logic (§2.1 - §2.4) ---

export function normalizeDockSide(raw) {
  return String(raw || '').trim().toLowerCase() === 'left' ? 'left' : 'right';
}

export function loadNavDockSide(storage) {
  try {
    const store = storage || (typeof localStorage !== 'undefined' ? localStorage : null);
    if (!store) return 'right';
    return normalizeDockSide(store.getItem(NAV_DOCK_STORAGE_KEY));
  } catch {
    return 'right';
  }
}

export function saveNavDockSide(side, storage) {
  const norm = normalizeDockSide(side);
  try {
    const store = storage || (typeof localStorage !== 'undefined' ? localStorage : null);
    if (store) store.setItem(NAV_DOCK_STORAGE_KEY, norm);
  } catch {}
  return norm;
}

/**
 * Returns message indices of REAL human user messages (strictly excluding folded Agent protocol messages).
 */
export function collectRealUserMessageIndices(messages, ctx = {}) {
  if (!Array.isArray(messages)) return [];
  const out = [];
  for (let i = 0; i < messages.length; i++) {
    const msg = messages[i];
    if (!msg || String(msg.role || '').trim().toLowerCase() !== 'user') continue;
    if (parseAgentProtocolMessage(msg, ctx) !== null) continue;
    out.push(i);
  }
  return out;
}

/**
 * Computes navigation state and prev/next jump targets relative to the viewport anchor.
 * `userTopOffsets`: array of `{ index, top }` sorted ascending by `top` (px relative to scroll content).
 * `scrollTop`: current scroll container scrollTop.
 */
export function computeUserMessageNavState(userTopOffsets, scrollTop, refOffsetPx = NAV_ANCHOR_REF_OFFSET_PX) {
  const list = Array.isArray(userTopOffsets) ? userTopOffsets : [];
  const total = list.length;
  if (total === 0) {
    return {
      total: 0,
      showUserNav: false,
      currentOrdinal: 0,
      prevTarget: null,
      nextTarget: null,
      canJumpPrev: false,
      canJumpNext: false
    };
  }

  const refY = Number(scrollTop || 0) + Number(refOffsetPx || 0);
  const eps = 8; // tolerance matching NAV_JUMP_TOP_OFFSET_PX so landing at top - 16 never loops

  let prevIdx = -1;
  let nextIdx = -1;
  let currentIdx = 0;

  for (let i = 0; i < total; i++) {
    const y = Number(list[i].top);
    if (y < refY - eps) {
      prevIdx = i;
      currentIdx = i;
    } else if (Math.abs(y - refY) <= eps) {
      currentIdx = i;
      prevIdx = i > 0 ? i - 1 : -1;
      if (i + 1 < total && nextIdx < 0) nextIdx = i + 1;
    } else if (nextIdx < 0) {
      nextIdx = i;
    }
  }

  return {
    total,
    showUserNav: total >= 2,
    currentOrdinal: currentIdx + 1,
    prevTarget: prevIdx >= 0 ? { ...list[prevIdx], ordinal: prevIdx + 1 } : null,
    nextTarget: nextIdx >= 0 ? { ...list[nextIdx], ordinal: nextIdx + 1 } : null,
    canJumpPrev: prevIdx >= 0,
    canJumpNext: nextIdx >= 0
  };
}

/**
 * Pure index-based prev/next jumper (used by RecyclerView or keyboard stepping without pixel map).
 */
export function resolveUserJumpByAnchorIndex(userIndices, anchorMsgIndex, direction) {
  const list = Array.isArray(userIndices) ? userIndices : [];
  const total = list.length;
  if (total === 0) {
    return { found: false, targetIndex: -1, ordinal: 0, total: 0, canJumpPrev: false, canJumpNext: false };
  }
  const dir = direction < 0 ? -1 : 1;
  let pickedPos = -1;
  if (dir < 0) {
    for (let i = list.length - 1; i >= 0; i--) {
      if (list[i] < anchorMsgIndex) {
        pickedPos = i;
        break;
      }
    }
  } else {
    for (let i = 0; i < list.length; i++) {
      if (list[i] > anchorMsgIndex) {
        pickedPos = i;
        break;
      }
    }
  }
  if (pickedPos < 0) {
    return {
      found: false,
      targetIndex: -1,
      ordinal: 0,
      total,
      canJumpPrev: list[0] < anchorMsgIndex,
      canJumpNext: list[total - 1] > anchorMsgIndex
    };
  }
  return {
    found: true,
    targetIndex: list[pickedPos],
    ordinal: pickedPos + 1,
    total,
    canJumpPrev: pickedPos > 0,
    canJumpNext: pickedPos < total - 1
  };
}

export function formatUserJumpBadge(ordinal, total) {
  if (!total || total <= 0) return '';
  const ord = Math.max(1, Math.min(total, ordinal));
  return `我 ${ord} / ${total}`;
}

export function shouldHandleNavShortcut(event, guards = {}) {
  if (!event || !event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return false;
  if (event.key !== 'ArrowUp' && event.key !== 'ArrowDown') return false;
  if (event.isComposing || event.keyCode === 229) return false;
  if (guards.inTerminal || guards.modalOpen || guards.lightboxOpen) return false;
  return true;
}

export function renderFloatingNavDockHtml(side = 'right') {
  const normSide = normalizeDockSide(side);
  const flipLabel = normSide === 'right' ? '切换悬浮导航到左侧' : '切换悬浮导航到右侧';
  return (
    `<div id="chatNavDock" class="chat-nav-dock dock-${normSide}" data-dock-side="${normSide}">` +
      `<div class="chat-nav-jump-badge" role="status" aria-live="polite" hidden></div>` +
      `<div class="chat-nav-user-pill" hidden>` +
        `<button type="button" class="chat-nav-btn chat-nav-prev" title="上一条我的消息 (Alt+↑)" aria-label="上一条我的消息">${CHAT_NAV_SVG_ICONS.ic_nav_user_prev}</button>` +
        `<span class="chat-nav-anchor" aria-hidden="true">${CHAT_NAV_SVG_ICONS.ic_nav_user_anchor}</span>` +
        `<button type="button" class="chat-nav-btn chat-nav-next" title="下一条我的消息 (Alt+↓)" aria-label="下一条我的消息">${CHAT_NAV_SVG_ICONS.ic_nav_user_next}</button>` +
      `</div>` +
      `<button type="button" class="chat-nav-bottom-btn" title="回到底部" aria-label="回到底部" hidden>${CHAT_NAV_SVG_ICONS.ic_nav_to_bottom}</button>` +
      `<button type="button" class="chat-nav-flip-btn" title="${escapeHtml(flipLabel)}" aria-label="${escapeHtml(flipLabel)}">${CHAT_NAV_SVG_ICONS.ic_nav_dock_flip}</button>` +
    `</div>`
  );
}
