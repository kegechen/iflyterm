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

// v1.1 + Roundtable 3.0 Morandi soft-wash 7-state semantic theme tokens (all WCAG 2.1 AA >= 5.02:1)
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
  }),
  roundtable: Object.freeze({
    key: 'roundtable',
    paletteKey: 'indigo_violet',
    badgeLabel: '圆桌会议',
    // Morandi indigo-violet soft wash (Light 6.76:1, Dark 7.64:1 per roundtable_v3_ui_design.md v1.1 §4.2)
    light: Object.freeze({ washBg: '#F5F4FC', border: 'rgba(99,102,241,0.26)', accentBar: '#6366F1', badgeFg: '#4338CA', badgeBg: 'rgba(99,102,241,0.13)' }),
    dark:  Object.freeze({ washBg: '#1A1B2E', border: 'rgba(129,140,248,0.32)', accentBar: '#818CF8', badgeFg: '#C4B5FD', badgeBg: 'rgba(139,92,246,0.22)' })
  })
});

// Exact 24x24 vector SVG icons from UI design spec §2.2 & §1.4 & Roundtable 3.0 §4.2 (zero raw emojis)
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
    '<svg viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M7 8h11m0 0-3-3m3 3-3 3"/><path d="M17 16H6m0 0 3-3m-3 3 3 3"/></svg>',
  ic_roundtable:
    '<svg viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9 10a3 3 0 1 0 0-6 3 3 0 0 0 0 6Z"/><path d="M17 11a2.5 2.5 0 1 0 0-5 2.5 2.5 0 0 0 0 5Z"/><path d="M3 19c0-2.8 2.7-5 6-5s6 2.2 6 5"/><path d="M15.5 14.3c2.4.4 4.5 2.1 4.5 4.7"/></svg>'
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
const PLACEHOLDER_REQ_RE = /^REQ-(?:XXXX|0000)(?:-|$)/i;
const REQ_SHORT_CODE_RE = /^REQ-([A-Za-z0-9]{4})(?:-|$)/i;

// Assistant outbound procedural receipt matchers (REQ-3e11-635: strictly linear, bounded to head 120 chars, zero ReDoS)
const ASSISTANT_STRICT_HEAD_TAG_RE = /^\[\s*(ACK|PROGRESS|PROG|PING|NOTE)\s+(REQ-[A-Za-z0-9][A-Za-z0-9_-]{1,59})(?:\s+(@[^\]\r\n]{1,64}))?\s*\]/i;
const ASSISTANT_INLINE_ACTION_TAG_RE = /\[\s*(ACK|PROGRESS|PROG|PING|NOTE)\s+(REQ-[A-Za-z0-9][A-Za-z0-9_-]{1,59})(?:\s+(@[^\]\r\n]{1,64}))?\s*\]/i;
const ASSISTANT_DONE_TAG_GUARD_RE = /\[\s*DONE\s+REQ-[A-Za-z0-9]/i;
const ASSISTANT_OUTBOUND_INTENT_A_RE = /^(?:已|刚已|现已|刚才已|已完成并|已经)?(?:向|给|对|回复|回传|发给|发送给|发出|同步给|通知|回执给|转发给)/;
const ASSISTANT_OUTBOUND_INTENT_B_RE = /^(?:已收到|收到)[^。\n]{0,20}(?:并|，|,)?(?:已)?(?:向|给|回|发)/;
const ASSISTANT_OUTBOUND_VERB_RE = /(?:发出|发送|回复|回传|回执|同步|追问|催办|告知|送达|投递)/;
const ASSISTANT_TARGET_ALIAS_RE = /(?:向|给|对|回复|回传|发给|发送给|同步给|通知|回执给|转发给)\s*(@[^\s()[\],，。；：!?！？`*_<>'"]{1,24})/;
const ASSISTANT_TARGET_SHORT_RE = /\(\s*#([A-Za-z0-9]{4})\s*\)/;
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
const FENCE_OPEN_RE = /^\s*(`{3,}|~{3,})(.*)$/;

// --- Roundtable 3.0 protocol detection & noise stripping regexes (strictly linear-time, zero ReDoS) ---
const RT_FIRST_LINE_BRACKET_RE = /^\[\s*(?:(REQ|DONE)\s+)?(RT-[A-Za-z0-9][A-Za-z0-9_-]{2,48}|RTFF(?:[-_A-Za-z0-9]{1,48})?)\s*\]/i;
const RT_FIRST_LINE_RTFF_RE = /^(?:(REQ|DONE)\s+)?(RTFF(?:[-_][A-Za-z0-9_-]{1,48}|[A-Za-z0-9]{2,48})?)(?=\s*[:：\-]|\s|$)/i;
const RT_FIRST_LINE_COMMENT_RE = /^<!--\s*RT:([^>\r\n]{1,160})-->/i;
const RT_ID_PARTS_RE = /^RT-([A-Za-z0-9]{4,32})-R(\d+)-S(\d+)(?:-T\d+)?$/i;
const RT_PROMPT_ROUND_INFO_RE = /第\s*(\d+)\s*(?:\/\s*(\d+))?\s*轮(?:\s*[·•\-]\s*([^】\r\n]+))?/;
const RT_PROMPT_TOPIC_LINE_RE = /^(?:【议题】|议题\s*[:：])\s*(.+?)\s*$/;
const RT_PROMPT_BANNER_LINE_RE = /^\s*(?:\[\s*(?:(?:REQ|DONE)\s+)?(?:RT-[A-Za-z0-9_-]{2,48}|RTFF[A-Za-z0-9_-]{0,48})\s*\]\s*)?【(?:iFlyTerm\s*多模型圆桌|圆桌会议)[^】\r\n]*】\s*$/i;
const RT_REPLY_FOOTER_LINE_RE = /^\s*回复首行请携带\s*\[?\s*(?:DONE\s+)?(?:RT-[A-Za-z0-9_-]{2,48}|RTFF[A-Za-z0-9_-]{0,48})\s*\]?\s*以便圆桌自动归集[。.]?\s*$/i;
const RT_ALIAS_MAP_LINE_RE = /^\s*\[iFlyTerm\s*别名映射\s*[:：][^\r\n\]]*\]\s*$/;
const RT_LEADING_TAG_STRIP_RE = /^\s*(?:\[\s*(?:(?:REQ|DONE)\s+)?(?:RT-[A-Za-z0-9_-]{2,48}|RTFF[A-Za-z0-9_-]{0,48})\s*\]|(?:(?:REQ|DONE)\s+)?(?:RT-[A-Za-z0-9]{4,32}-R\d+-S\d+(?:-T\d+)?|RTFF(?:[-_][A-Za-z0-9_-]{1,48}|[A-Za-z0-9]{2,48})?(?=\s*[:：\-]|\s|$)))\s*[：:]?\s*/i;
const RT_LEADING_COMMENT_RE = /^\s*<!--\s*RT(?::|\b)[^>\r\n]*-->\s*/i;
const RT_INLINE_COMMENT_RE = /<!--\s*RT(?::|\b)[^>\r\n]*-->/gi;
const RT_INLINE_BRACKET_RE = /\[\s*(?:(?:REQ|DONE)\s+)?(?:RT-[A-Za-z0-9][A-Za-z0-9_-]{2,48}|RTFF(?:[-_A-Za-z0-9]{1,48})?)\s*\]/gi;
const RT_INLINE_TOKEN_RE = /(?<![A-Za-z0-9_])(?:(?:REQ|DONE)\s+)?(?:RT-[A-Za-z0-9]{4,32}-R\d+-S\d+(?:-T\d+)?|RT-[0-9A-Fa-f]{6,16}(?:-[A-Za-z0-9]+)*|RTFF(?:[-_][A-Za-z0-9_-]{1,48}|[A-Za-z0-9]{2,48}|(?![A-Za-z0-9_])))(?![A-Za-z0-9_])/gi;
const RT_CONSTRAINT_LINE_RE = /^\s*【(?:只读评审约束|只读约束|参会席位|议题)】/;
const RT_VOICE_DIRECTIVE_RE = /^\s*【语音输入[^】\r\n]*】\s*/;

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

function buildOutboundReceiptMeta(normKind, peerAlias) {
  const hasPeer = Boolean(peerAlias);
  switch (normKind) {
    case 'ACK':
      return {
        themeKey: 'ack',
        badgeLabel: '已回执',
        title: hasPeer ? `已向 ${peerAlias} 回复确认` : '已发出协同回执'
      };
    case 'PING':
      return {
        themeKey: 'ping',
        badgeLabel: '催办',
        title: hasPeer ? `已向 ${peerAlias} 发送催办` : '已发出进度催办'
      };
    case 'NOTE':
      return {
        themeKey: 'progress',
        badgeLabel: '说明',
        title: hasPeer ? `已向 ${peerAlias} 发送协同说明` : '已发出协同说明'
      };
    case 'PROGRESS':
    default:
      return {
        themeKey: 'progress',
        badgeLabel: '进展',
        title: hasPeer ? `已向 ${peerAlias} 同步进展` : '已发出进展同步'
      };
  }
}

function resolveOutboundPeerAlias({ probeSentence, tagMention, reqId, selfShortCode, aliasMap }) {
  const selfShort = normalizeShortCode(selfShortCode);

  // Priority 1: Explicit `@alias` immediately following outbound preposition/verb in head sentence
  const aliasM = ASSISTANT_TARGET_ALIAS_RE.exec(probeSentence || '');
  if (aliasM && aliasM[1]) {
    return aliasM[1];
  }
  if (tagMention && String(tagMention).startsWith('@')) {
    const cleanTagMention = String(tagMention).replace(/[`*_<>'"]/g, '').trim();
    if (cleanTagMention.length > 1) return cleanTagMention;
  }

  // Priority 2: `(#xxxx)` short code in head sentence resolved via aliasMap (excluding selfShortCode)
  const shortM = ASSISTANT_TARGET_SHORT_RE.exec(probeSentence || '');
  if (shortM && shortM[1]) {
    const code = normalizeShortCode(shortM[1]);
    if (code && code !== selfShort && aliasMap.has(code)) {
      return aliasMap.get(code);
    }
  }

  // Priority 3: `REQ-<4-char>` short code resolved via aliasMap (excluding selfShortCode)
  const reqShortM = REQ_SHORT_CODE_RE.exec(reqId || '');
  if (reqShortM && reqShortM[1]) {
    const reqShort = normalizeShortCode(reqShortM[1]);
    if (reqShort && reqShort !== selfShort && aliasMap.has(reqShort)) {
      return aliasMap.get(reqShort);
    }
  }

  // Priority 4: Unknown -> empty string (fallback generic title)
  return '';
}

function parseAssistantOutboundReceipt(rawText, { selfShortCode = '', aliasMap = new Map() } = {}) {
  if (!rawText) return null;
  const normalized = String(rawText).replace(/\r\n/g, '\n').replace(/\r/g, '\n');
  const trimmedHead = normalized.replace(/^\uFEFF/, '').trimStart();
  if (!trimmedHead) return null;

  const nlIdx = trimmedHead.indexOf('\n');
  const rawFirstLine = (nlIdx >= 0 ? trimmedHead.slice(0, nlIdx) : trimmedHead).trim();
  if (
    !rawFirstLine ||
    rawFirstLine.startsWith('```') ||
    rawFirstLine.startsWith('~~~') ||
    rawFirstLine.startsWith('>') ||
    rawFirstLine.startsWith('[引用消息')
  ) {
    return null;
  }

  // Inline Markdown shell-stripping probe (only for matching/extraction; rawText stays untouched for expansion)
  const head120 = rawFirstLine.slice(0, 120);
  const strippedHead = head120.replace(/`|\*\*|__/g, '').trim();
  if (!strippedHead) return null;

  // Hard redline: NEVER fold DONE verdicts even if another tag co-occurs in the same head sentence
  const firstSentence = strippedHead.split('。')[0];
  if (ASSISTANT_DONE_TAG_GUARD_RE.test(firstSentence)) return null;

  let match = null;
  let matchEnd = 0;

  // Path A: Strict head tag (`[ACK|PROGRESS|PROG|PING|NOTE REQ-...]`)
  const strictM = ASSISTANT_STRICT_HEAD_TAG_RE.exec(strippedHead);
  if (strictM) {
    match = strictM;
    matchEnd = strictM[0].length;
  } else {
    // Path B: Natural-language outbound receipt sentence in first line (head 120 chars, first sentence)
    const head24 = firstSentence.slice(0, 24);
    const hasIntent = ASSISTANT_OUTBOUND_INTENT_A_RE.test(head24) || ASSISTANT_OUTBOUND_INTENT_B_RE.test(firstSentence.slice(0, 40));
    if (hasIntent && ASSISTANT_OUTBOUND_VERB_RE.test(firstSentence)) {
      const inlineM = ASSISTANT_INLINE_ACTION_TAG_RE.exec(firstSentence);
      if (inlineM) {
        match = inlineM;
        matchEnd = inlineM.index + inlineM[0].length;
      }
    }
  }

  if (!match) return null;

  const rawKind = String(match[1] || '').toUpperCase();
  const kind = rawKind === 'PROG' ? 'PROGRESS' : rawKind;
  const reqId = String(match[2] || '').trim();
  const tagMention = String(match[3] || '').trim();
  if (!reqId || PLACEHOLDER_REQ_RE.test(reqId)) return null;

  const peerAlias = resolveOutboundPeerAlias({
    probeSentence: firstSentence,
    tagMention,
    reqId,
    selfShortCode,
    aliasMap
  });
  const { themeKey, badgeLabel, title } = buildOutboundReceiptMeta(kind, peerAlias);
  const theme = AGENT_PROTOCOL_THEMES[themeKey] || AGENT_PROTOCOL_THEMES.ack;

  // Build concise single-line desktop summary from text after tag (or next non-empty line)
  const fullFirstStripped = rawFirstLine.slice(0, 240).replace(/`|\*\*|__/g, '').trim();
  let afterTag = fullFirstStripped.slice(matchEnd).replace(/^[，,。：:\s\-—]+/, '').trim();
  if (!afterTag && nlIdx >= 0) {
    const nextLine = trimmedHead
      .slice(nlIdx + 1, nlIdx + 300)
      .split('\n')
      .map(l => l.trim())
      .find(Boolean) || '';
    afterTag = nextLine.replace(/`|\*\*|__/g, '').trim();
  }
  const summary = afterTag.length > 96 ? (afterTag.slice(0, 95).trimEnd() + '…') : afterTag;
  const blocks = parseStructuredProtocolBody(normalized.slice(0, PROTOCOL_MAX_INPUT_BYTES));

  return {
    isProtocol: true,
    isOutboundReceipt: true,
    direction: 'outbound',
    kind,
    themeKey,
    theme,
    reqId,
    allTags: [{ kind, reqId, mention: tagMention }],
    verdict: '',
    badgeLabel,
    senderAlias: '',
    peerAlias,
    title,
    summary,
    bodyText: rawText,
    blocks,
    hasFootnotes: false,
    footnoteSummary: '',
    footnoteRaw: '',
    aliasMappings: [],
    rawText
  };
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
  let codeFence = null; // { char, len, lang, lines }

  const flushList = () => {
    if (curList && curList.items.length > 0) {
      blocks.push(curList);
    }
    curList = null;
  };

  for (let i = 0; i < lines.length; i++) {
    const rawLine = lines[i];
    const trimmed = rawLine.trim();

    if (codeFence) {
      const closeRe = codeFence.char === '`'
        ? new RegExp('^`{' + codeFence.len + ',}\\s*$')
        : new RegExp('^~{' + codeFence.len + ',}\\s*$');
      if (closeRe.test(trimmed)) {
        blocks.push({ type: 'code', lang: codeFence.lang, text: codeFence.lines.join('\n') });
        codeFence = null;
      } else {
        codeFence.lines.push(rawLine);
      }
      continue;
    }

    const fenceOpen = FENCE_OPEN_RE.exec(rawLine);
    if (fenceOpen) {
      flushList();
      const marker = fenceOpen[1];
      codeFence = {
        char: marker[0],
        len: marker.length,
        lang: String(fenceOpen[2] || '').trim().split(/\s+/)[0] || '',
        lines: []
      };
      continue;
    }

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
  if (codeFence) {
    blocks.push({ type: 'code', lang: codeFence.lang, text: codeFence.lines.join('\n') });
  }
  flushList();
  return blocks;
}

// --- Roundtable 3.0 Pure Helpers ---

function roundtablePhaseLabelFor(phaseOrLabel, round) {
  const raw = String(phaseOrLabel || '').trim();
  const phaseMap = {
    initial_opinions: '独立观点',
    round1_independent: '独立观点',
    cross_debate: '互评表态',
    round2_critique: '互评表态',
    preparing_vote: '准备投票',
    formal_vote: '投票表决',
    round3_vote: '投票表决',
    followup: '追问续聊',
    converging: '收敛结论',
    completed: '已结束'
  };
  if (raw) {
    return phaseMap[raw.toLowerCase()] || raw;
  }
  const r = Number(round || 0);
  if (r === 1) return '独立观点';
  if (r === 2) return '互评表态';
  if (r === 3) return '投票表决';
  if (r > 3) return '追问续聊';
  return '';
}

function normalizeRoundtableId(raw) {
  const s = String(raw || '').trim();
  if (!s) return '';
  const m = RT_ID_PARTS_RE.exec(s);
  if (m) {
    return 'rt_' + m[1].toLowerCase();
  }
  return s;
}

function hasValidRoundtableMeta(meta) {
  if (!meta || typeof meta !== 'object' || Array.isArray(meta)) return false;
  return Boolean(
    meta.roundtable_id || meta.roundtableId ||
    meta.topic ||
    Number(meta.round || 0) > 0 ||
    meta.phase_label || meta.phaseLabel ||
    meta.seat_id || meta.seatId ||
    meta.kind ||
    meta.summary ||
    meta.collapsed_by_default === true || meta.collapsedByDefault === true
  );
}

function isClosingCodeFence(trimmedLine, fence) {
  if (!fence) return false;
  const ch = fence.char;
  let count = 0;
  while (count < trimmedLine.length && trimmedLine[count] === ch) count++;
  if (count < fence.len) return false;
  return trimmedLine.slice(count).trim() === '';
}

function cleanSingleRoundtableLine(rawLine, isFirstNonEmptyLine) {
  let line = String(rawLine == null ? '' : rawLine);
  const origIndentMatch = /^([ \t]*)/.exec(line);
  const origIndent = origIndentMatch ? origIndentMatch[1] : '';

  let commentGuard = 0;
  while (commentGuard < 4 && RT_LEADING_COMMENT_RE.test(line)) {
    commentGuard++;
    line = line.replace(RT_LEADING_COMMENT_RE, '');
  }
  line = line.replace(RT_INLINE_COMMENT_RE, ' ');
  if (isFirstNonEmptyLine) {
    let guard = 0;
    while (guard < 4 && RT_LEADING_TAG_STRIP_RE.test(line)) {
      guard++;
      line = line.replace(RT_LEADING_TAG_STRIP_RE, '');
    }
  } else if (/^\s*\[/.test(line)) {
    line = line.replace(RT_LEADING_TAG_STRIP_RE, '');
  }
  if (/RT-|RTFF/i.test(line)) {
    line = line.replace(RT_INLINE_BRACKET_RE, ' ');
    line = line.replace(RT_INLINE_TOKEN_RE, ' ');
  }
  // Normalize collapsed spaces caused by stripping machine tokens while preserving original indentation
  const body = line
    .trimStart()
    .replace(/[ \t]{2,}/g, ' ')
    .replace(/[ \t]+([,，。；：！？!?])/g, '$1')
    .trimEnd();
  if (!body) return '';
  return origIndent + body;
}

/**
 * Strips roundtable machine protocol noise (`RT-xxxx-Rx-Sx`, `RTFF*`, `[REQ RT-...]`,
 * `[DONE RT-...]`, `<!-- RT:... -->`, collection footers, prompt banners, alias mapping
 * footers) while strictly preserving Markdown fenced code blocks (``` / ~~~).
 */
export function stripRoundtableProtocolNoise(rawText) {
  const norm = String(rawText == null ? '' : rawText)
    .replace(/\r\n/g, '\n')
    .replace(/\r/g, '\n');
  if (!norm.trim()) return '';

  const lines = norm.split('\n');
  const out = [];
  let codeFence = null; // { char, len }
  let inHtmlRtComment = false;
  let prevBlank = false;
  let seenNonEmpty = false;

  for (let i = 0; i < lines.length; i++) {
    const rawLine = lines[i];
    const trimmed = rawLine.trim();

    if (codeFence) {
      out.push(rawLine);
      prevBlank = false;
      seenNonEmpty = true;
      if (isClosingCodeFence(trimmed, codeFence)) {
        codeFence = null;
      }
      continue;
    }

    if (inHtmlRtComment) {
      const endIdx = rawLine.indexOf('-->');
      if (endIdx < 0) continue;
      inHtmlRtComment = false;
      const after = rawLine.slice(endIdx + 3);
      if (!after.trim()) continue;
      const cleanedAfter = cleanSingleRoundtableLine(after, !seenNonEmpty);
      if (cleanedAfter.trim()) {
        out.push(cleanedAfter);
        prevBlank = false;
        seenNonEmpty = true;
      }
      continue;
    }

    const fenceOpen = FENCE_OPEN_RE.exec(rawLine);
    if (fenceOpen) {
      codeFence = { char: fenceOpen[1][0], len: fenceOpen[1].length };
      out.push(rawLine);
      prevBlank = false;
      seenNonEmpty = true;
      continue;
    }

    // Handle multi-line <!-- RT:... \n ... --> comment blocks outside fenced code blocks
    const rtCommentOpen = /<!--\s*RT(?::|\b)/i.exec(rawLine);
    if (rtCommentOpen && rawLine.indexOf('-->', rtCommentOpen.index) < 0) {
      inHtmlRtComment = true;
      const before = rawLine.slice(0, rtCommentOpen.index);
      if (before.trim()) {
        const cleanedBefore = cleanSingleRoundtableLine(before, !seenNonEmpty);
        if (cleanedBefore.trim()) {
          out.push(cleanedBefore);
          prevBlank = false;
          seenNonEmpty = true;
        }
      }
      continue;
    }

    if (
      RT_REPLY_FOOTER_LINE_RE.test(rawLine) ||
      RT_ALIAS_MAP_LINE_RE.test(rawLine) ||
      REPLY_GUIDE_HEADER_RE.test(trimmed) ||
      RT_PROMPT_BANNER_LINE_RE.test(rawLine)
    ) {
      continue;
    }

    const cleaned = cleanSingleRoundtableLine(rawLine, !seenNonEmpty);
    if (!cleaned.trim()) {
      if (out.length === 0 || prevBlank) continue;
      out.push('');
      prevBlank = true;
      continue;
    }

    out.push(cleaned);
    prevBlank = false;
    seenNonEmpty = true;
  }

  while (out.length > 0 && !out[out.length - 1].trim()) {
    out.pop();
  }
  return out.join('\n').trim();
}

function parseRtCommentPayload(payload) {
  const s = String(payload || '').trim();
  const out = { roundtableId: '', round: 0, maxRounds: 0, seatId: '', topic: '', phaseLabel: '', kind: '' };
  if (!s) return out;

  // Support key=value pairs separated by ; or whitespace (e.g. "id=rt_1;round=2;topic=字体")
  if (s.includes('=')) {
    const parts = s.split(/[;\s]+/).filter(Boolean);
    for (const part of parts) {
      const eq = part.indexOf('=');
      if (eq <= 0) continue;
      const k = part.slice(0, eq).trim().toLowerCase();
      const v = part.slice(eq + 1).trim();
      if (!v) continue;
      if (k === 'id' || k === 'rt' || k === 'roundtable_id') out.roundtableId = normalizeRoundtableId(v);
      else if (k === 'round' || k === 'r') out.round = Math.max(0, parseInt(v, 10) || 0);
      else if (k === 'max_rounds' || k === 'max') out.maxRounds = Math.max(0, parseInt(v, 10) || 0);
      else if (k === 'seat' || k === 'seat_id' || k === 's') out.seatId = v;
      else if (k === 'topic') out.topic = v;
      else if (k === 'phase' || k === 'phase_label') out.phaseLabel = v;
      else if (k === 'kind') out.kind = v.toLowerCase();
    }
    return out;
  }

  // Support colon-separated shorthand: "rt_8398f71f:R2:S1" or "RT-8398F71F-R2-S1"
  const idParts = RT_ID_PARTS_RE.exec(s);
  if (idParts) {
    out.roundtableId = 'rt_' + idParts[1].toLowerCase();
    out.round = parseInt(idParts[2], 10) || 0;
    out.seatId = 's' + idParts[3];
    return out;
  }

  const segs = s.split(':').map(x => x.trim()).filter(Boolean);
  if (segs[0]) out.roundtableId = normalizeRoundtableId(segs[0]);
  for (let i = 1; i < segs.length; i++) {
    const rm = /^R(\d+)$/i.exec(segs[i]);
    if (rm) {
      out.round = parseInt(rm[1], 10) || 0;
      continue;
    }
    const sm = /^S(\d+)$/i.exec(segs[i]);
    if (sm) {
      out.seatId = 's' + sm[1];
      continue;
    }
    if (!out.topic) out.topic = segs[i];
  }
  return out;
}

function detectFirstLineRoundtableAnchor(rawText) {
  const norm = String(rawText == null ? '' : rawText)
    .slice(0, PROTOCOL_MAX_INPUT_BYTES)
    .replace(/\r\n/g, '\n')
    .replace(/\r/g, '\n');
  let trimmed = norm.replace(/^\uFEFF/, '').trimStart();
  if (!trimmed || trimmed.startsWith('[引用消息')) return null;
  if (RT_VOICE_DIRECTIVE_RE.test(trimmed)) {
    trimmed = trimmed.replace(RT_VOICE_DIRECTIVE_RE, '').trimStart();
  }
  const nlIdx = trimmed.indexOf('\n');
  const firstLine = (nlIdx >= 0 ? trimmed.slice(0, nlIdx) : trimmed).trim();
  if (!firstLine) return null;

  let matchedKind = '';
  let roundtableId = '';
  let round = 0;
  let maxRounds = 0;
  let seatId = '';
  let topic = '';
  let phaseLabel = '';

  const bracketM = RT_FIRST_LINE_BRACKET_RE.exec(firstLine);
  const rtffM = !bracketM ? RT_FIRST_LINE_RTFF_RE.exec(firstLine) : null;
  const commentM = (!bracketM && !rtffM) ? RT_FIRST_LINE_COMMENT_RE.exec(firstLine) : null;

  if (!bracketM && !rtffM && !commentM) return null;

  if (bracketM) {
    matchedKind = String(bracketM[1] || '').toUpperCase();
    const rawTag = String(bracketM[2] || '').trim();
    const parts = RT_ID_PARTS_RE.exec(rawTag);
    if (parts) {
      roundtableId = 'rt_' + parts[1].toLowerCase();
      round = parseInt(parts[2], 10) || 0;
      seatId = 's' + parts[3];
    } else {
      roundtableId = rawTag.toLowerCase();
    }
  } else if (rtffM) {
    // Guard against code assignments like `RTFF = true`
    const afterRtff = firstLine.slice(rtffM[0].length);
    if (/^\s*=/.test(afterRtff)) return null;
    matchedKind = String(rtffM[1] || '').toUpperCase();
    roundtableId = String(rtffM[2] || '').trim().toLowerCase();
  } else if (commentM) {
    const parsedComment = parseRtCommentPayload(commentM[1]);
    roundtableId = parsedComment.roundtableId;
    round = parsedComment.round;
    maxRounds = parsedComment.maxRounds;
    seatId = parsedComment.seatId;
    topic = parsedComment.topic;
    phaseLabel = parsedComment.phaseLabel;
    if (parsedComment.kind === 'reply') matchedKind = 'DONE';
  }

  // Extract round / maxRounds / phaseLabel / topic from body lines (outside fenced code blocks)
  const scanLines = norm.split('\n');
  let scanFence = null;
  for (let i = 0; i < scanLines.length && i < 40; i++) {
    const l = scanLines[i];
    const t = l.trim();
    if (scanFence) {
      if (isClosingCodeFence(t, scanFence)) scanFence = null;
      continue;
    }
    const fOpen = FENCE_OPEN_RE.exec(l);
    if (fOpen) {
      scanFence = { char: fOpen[1][0], len: fOpen[1].length };
      continue;
    }
    if (!round || !maxRounds || !phaseLabel) {
      const rm = RT_PROMPT_ROUND_INFO_RE.exec(t);
      if (rm) {
        if (!round && rm[1]) round = parseInt(rm[1], 10) || 0;
        if (!maxRounds && rm[2]) maxRounds = parseInt(rm[2], 10) || 0;
        if (!phaseLabel && rm[3]) phaseLabel = rm[3].trim();
      }
    }
    if (!topic) {
      const tm = RT_PROMPT_TOPIC_LINE_RE.exec(t);
      if (tm && tm[1]) {
        topic = stripRoundtableProtocolNoise(tm[1]);
      }
    }
  }

  return {
    matchedKind,
    roundtableId,
    round,
    maxRounds,
    seatId,
    topic,
    phaseLabel
  };
}

function buildRoundtableSummaryExcerpt(cleanBody, topic, direction) {
  const norm = String(cleanBody || '').replace(/\r\n/g, '\n').replace(/\r/g, '\n').trim();
  if (!norm) return topic || '';
  const lines = norm.split('\n');
  const picked = [];
  let inCode = null;
  for (let i = 0; i < lines.length; i++) {
    const raw = lines[i];
    const t = raw.trim();
    if (inCode) {
      if (isClosingCodeFence(t, inCode)) inCode = null;
      continue;
    }
    const fOpen = FENCE_OPEN_RE.exec(raw);
    if (fOpen) {
      inCode = { char: fOpen[1][0], len: fOpen[1].length };
      continue;
    }
    if (!t) continue;
    if (direction === 'prompt' && RT_CONSTRAINT_LINE_RE.test(t)) continue;
    picked.push(t);
    if (picked.length >= 2 || picked.join(' ').length >= 110) break;
  }
  const joined = picked.length > 0 ? picked.join(' ') : (topic || norm.replace(/\s+/g, ' '));
  return joined.length > 110 ? (joined.slice(0, 109).trimEnd() + '…') : joined;
}

function formatRoundtableFoldTitle(round, topic) {
  const cleanTopic = String(topic || '').trim();
  const r = Number(round || 0);
  if (r > 0 && cleanTopic) return `圆桌会议 · 第 ${r} 轮 · ${cleanTopic}`;
  if (r > 0) return `圆桌会议 · 第 ${r} 轮`;
  if (cleanTopic) return `圆桌会议 · ${cleanTopic}`;
  return '圆桌会议';
}

function buildParsedRoundtableResult({ rawText, role, metaObj, fallbackInfo }) {
  const cleanBody = stripRoundtableProtocolNoise(rawText);
  const src = metaObj || {};
  const fb = fallbackInfo || {};

  const roundtableId = normalizeRoundtableId(
    src.roundtable_id || src.roundtableId || fb.roundtableId || ''
  );
  const rawTopic = String(src.topic || fb.topic || '').trim();
  const topic = rawTopic ? stripRoundtableProtocolNoise(rawTopic) : '';
  const round = Math.max(0, Number(src.round != null ? src.round : (fb.round || 0)) || 0);
  const maxRounds = Math.max(0, Number(src.max_rounds != null ? src.max_rounds : (src.maxRounds != null ? src.maxRounds : (fb.maxRounds || 0))) || 0);
  const rawPhase = String(src.phase_label || src.phaseLabel || src.round_phase || fb.phaseLabel || '').trim();
  const phaseLabel = rawPhase ? roundtablePhaseLabelFor(rawPhase, round) : (round > 0 ? roundtablePhaseLabelFor('', round) : '');
  const seatId = String(src.seat_id || src.seatId || fb.seatId || '').trim();

  let direction = String(src.kind || '').trim().toLowerCase();
  if (direction !== 'prompt' && direction !== 'reply') {
    if (role === 'assistant' || fb.matchedKind === 'DONE') {
      direction = 'reply';
    } else {
      direction = 'prompt';
    }
  }
  const directionLabel = direction === 'reply' ? '我的发言' : '收到派发';

  const title = formatRoundtableFoldTitle(round, topic);
  const rawMetaSummary = String(src.summary || '').trim();
  const cleanMetaSummary = rawMetaSummary ? stripRoundtableProtocolNoise(rawMetaSummary) : '';
  const summary = cleanMetaSummary || buildRoundtableSummaryExcerpt(cleanBody, topic, direction);
  const blocks = parseStructuredProtocolBody(cleanBody);
  const themeTokens = AGENT_PROTOCOL_THEMES.roundtable;

  return {
    isProtocol: true,
    isRoundtable: true,
    kind: 'ROUNDTABLE',
    theme: 'roundtable',
    themeKey: 'roundtable',
    themeTokens,
    reqId: '',
    roundtableId,
    topic,
    round,
    maxRounds,
    phaseLabel,
    seatId,
    direction,
    directionLabel,
    allTags: [],
    verdict: '',
    badgeLabel: themeTokens.badgeLabel,
    senderAlias: '',
    title,
    summary,
    bodyText: cleanBody,
    blocks,
    hasFootnotes: false,
    footnoteSummary: '',
    footnoteRaw: '',
    aliasMappings: [],
    roundtableMeta: {
      roundtable_id: roundtableId,
      topic,
      round,
      max_rounds: maxRounds,
      phase_label: phaseLabel,
      seat_id: seatId,
      kind: direction,
      summary,
      collapsed_by_default: true
    },
    rawText
  };
}

/**
 * Checks whether a chat item (or raw text string) is a Roundtable 3.0 protocol message
 * (either via explicit `roundtable_meta` or via first-line anchored `RT-`/`RTFF`/`<!-- RT:... -->`).
 * Never mis-classifies ordinary human messages mentioning `RT-` / `RTFF` mid-body.
 */
export function isRoundtableProtocolItem(item, opts = {}) {
  if (!item) return false;
  if (typeof item === 'string') {
    const rtMeta = opts && (opts.roundtableMeta || opts.roundtable_meta);
    if (hasValidRoundtableMeta(rtMeta)) return true;
    return detectFirstLineRoundtableAnchor(item) !== null;
  }
  if (typeof item !== 'object') return false;

  // Support wrapper entries such as `{ index, top, item }`
  if (item.item && typeof item.item === 'object' && isRoundtableProtocolItem(item.item, opts)) {
    return true;
  }
  if (item.message && typeof item.message === 'object' && isRoundtableProtocolItem(item.message, opts)) {
    return true;
  }
  if (item.msg && typeof item.msg === 'object' && isRoundtableProtocolItem(item.msg, opts)) {
    return true;
  }

  const rtMeta = (opts && (opts.roundtableMeta || opts.roundtable_meta)) || item.roundtable_meta || item.roundtableMeta;
  if (hasValidRoundtableMeta(rtMeta)) return true;

  const meta = item.meta || (opts && opts.meta) || {};
  if (meta.isVoice || item.isVoice) return false;
  if (Array.isArray(meta.images) && meta.images.length > 0) return false;
  if (Array.isArray(item.images) && item.images.length > 0) return false;
  if (meta.hasQuote || item.hasQuote || meta.quoteText) return false;

  const rawText = String(item.text != null ? item.text : (item.content != null ? item.content : ''));
  if (!rawText) return false;
  return detectFirstLineRoundtableAnchor(rawText) !== null;
}

/**
 * Deterministic, conservative parser for Agent cross-session protocol messages (§1.1 - §1.4)
 * and Roundtable 3.0 personal chat fold cards (both `parseAgentProtocolMessage(item, ctx)`
 * and `parseAgentProtocolMessage(rawText, opts)` signatures supported).
 * Returns `null` for any normal human message (never mis-folds normal user prompts).
 */
export function parseAgentProtocolMessage(itemOrText, ctx = {}) {
  const opts = (ctx && typeof ctx === 'object') ? ctx : {};
  const isStringInput = typeof itemOrText === 'string';
  if (!isStringInput && (!itemOrText || typeof itemOrText !== 'object')) return null;

  const item = isStringInput ? null : itemOrText;
  const rawText = isStringInput
    ? itemOrText
    : String(item.text != null ? item.text : (item.content != null ? item.content : ''));
  const role = String(
    opts.role != null
      ? opts.role
      : (item && item.role != null ? item.role : (isStringInput ? 'user' : ''))
  ).trim().toLowerCase();
  const explicitRtMeta = opts.roundtableMeta || opts.roundtable_meta || (item && (item.roundtable_meta || item.roundtableMeta)) || null;

  // Path 1 (Priority): Explicit server-projected `roundtable_meta` (supports both `user` and `assistant`)
  if (hasValidRoundtableMeta(explicitRtMeta)) {
    return buildParsedRoundtableResult({
      rawText,
      role,
      metaObj: explicitRtMeta,
      fallbackInfo: detectFirstLineRoundtableAnchor(rawText)
    });
  }

  const meta = (item && item.meta) || opts.meta || {};
  const hasAttachmentsOrQuote = Boolean(
    meta.isVoice || (item && item.isVoice) ||
    (Array.isArray(meta.images) && meta.images.length > 0) ||
    (item && Array.isArray(item.images) && item.images.length > 0) ||
    (Array.isArray(meta.attachments) && meta.attachments.length > 0) ||
    (item && Array.isArray(item.attachments) && item.attachments.length > 0) ||
    (Array.isArray(meta.localPaths) && meta.localPaths.length > 0) ||
    meta.hasQuote || (item && item.hasQuote) || meta.quoteText || (item && item.quoteText)
  );

  // Path 2 (Legacy server fallback): Strictly first-line anchored `RT-` / `RTFF` / `<!-- RT:... -->`
  if (!hasAttachmentsOrQuote && rawText && (role === 'user' || role === 'assistant' || role === '')) {
    const rtAnchor = detectFirstLineRoundtableAnchor(rawText);
    if (rtAnchor) {
      return buildParsedRoundtableResult({
        rawText,
        role,
        metaObj: null,
        fallbackInfo: rtAnchor
      });
    }
  }

  // Path 3 (REQ-3e11-635): Assistant outbound procedural receipts (ACK | PROGRESS | PROG | PING | NOTE)
  if (role === 'assistant') {
    const itemStatus = String((opts.status != null ? opts.status : (item && item.status)) || '').trim().toLowerCase();
    if (itemStatus === 'streaming' || hasAttachmentsOrQuote || !rawText) return null;
    const aliasMap = normalizeAliasMap(opts.aliasMap);
    return parseAssistantOutboundReceipt(rawText, {
      selfShortCode: opts.selfShortCode || '',
      aliasMap
    });
  }

  // Standard 6-state Agent cross-session protocol cards remain strictly `role === 'user'`
  if (role !== 'user') return null;
  if (hasAttachmentsOrQuote) return null;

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

  const aliasMap = normalizeAliasMap(opts.aliasMap);
  const senderAlias = resolveSenderAlias({
    primaryKind: primary.kind,
    reqId: primary.reqId,
    bodyAfterTags,
    selfShortCode: opts.selfShortCode || '',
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

function renderStructuredBlocksHtml(blocks) {
  return (Array.isArray(blocks) ? blocks : []).map(b => {
    if (b.type === 'heading') {
      return `<div class="peer-proto-section-heading">${escapeHtml(b.text)}</div>`;
    }
    if (b.type === 'code') {
      const langAttr = b.lang ? ` data-lang="${escapeHtml(b.lang)}"` : '';
      return `<pre class="peer-proto-code"${langAttr}><code>${escapeHtml(b.text)}</code></pre>`;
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
}

function renderRoundtableCardHtml(parsed, options = {}) {
  const isDark = Boolean(options.isDark);
  const expanded = Boolean(options.expanded);
  const themeObj = AGENT_PROTOCOL_THEMES.roundtable;
  const colors = isDark ? themeObj.dark : themeObj.light;

  const styleVars =
    `--p-wash:${colors.washBg};--p-bd:${colors.border};--p-bar:${colors.accentBar};` +
    `--p-badge-fg:${colors.badgeFg};--p-badge-bg:${colors.badgeBg};`;

  const rtId = String(parsed.roundtableId || '').trim();
  const round = Number(parsed.round || 0);
  const maxRounds = Number(parsed.maxRounds || 0);
  const phaseLabel = String(parsed.phaseLabel || '').trim();
  const roundTagParts = [];
  if (round > 0) {
    roundTagParts.push(maxRounds > 0 ? `第 ${round}/${maxRounds} 轮` : `第 ${round} 轮`);
  }
  if (phaseLabel) {
    roundTagParts.push(phaseLabel);
  }
  const roundMetaText = roundTagParts.join(' · ');
  const topicText = String(parsed.topic || '').trim();
  const directionLabel = String(parsed.directionLabel || '').trim();
  const foldTitle = String(parsed.title || '圆桌会议');
  const peekSummary = String(parsed.summary || '').trim();

  const bodyHtml = typeof options.renderMarkdown === 'function'
    ? String(options.renderMarkdown(parsed.bodyText || '') || '')
    : renderStructuredBlocksHtml(parsed.blocks);

  const openBtnHtml = rtId
    ? `<button type="button" class="mini-btn peer-proto-open-rt-btn" data-open-roundtable-id="${escapeHtml(rtId)}">进入圆桌 →</button>`
    : '';

  return (
    `<div class="peer-proto-card theme-roundtable${expanded ? ' is-expanded' : ''}" data-proto-kind="roundtable" ` +
    `data-roundtable-id="${escapeHtml(rtId)}" style="${styleVars}">` +
      `<button type="button" class="peer-proto-header peer-proto-rt-header" data-proto-toggle="1" ` +
      `aria-expanded="${expanded ? 'true' : 'false'}" aria-label="${escapeHtml(foldTitle)}">` +
        `<span class="peer-proto-icon" style="color:${colors.accentBar}">${CHAT_NAV_SVG_ICONS.ic_roundtable}</span>` +
        `<span class="peer-proto-badge peer-proto-rt-badge" style="color:${colors.badgeFg};background:${colors.badgeBg}">圆桌会议</span>` +
        (roundMetaText ? `<span class="peer-proto-rt-round">${escapeHtml(roundMetaText)}</span>` : '') +
        (topicText
          ? `<span class="peer-proto-title peer-proto-rt-topic">${escapeHtml(topicText)}</span>`
          : `<span class="peer-proto-title peer-proto-rt-topic">${escapeHtml(foldTitle)}</span>`) +
        `<span class="peer-proto-right">` +
          (directionLabel ? `<span class="peer-proto-rt-dir">${escapeHtml(directionLabel)}</span>` : '') +
          `<span class="peer-proto-chevron" aria-hidden="true">${expanded ? '▴\uFE0E' : '▾\uFE0E'}</span>` +
        `</span>` +
      `</button>` +
      `<div class="peer-proto-rt-peek" data-proto-toggle="1" data-proto-peek="1" role="button" tabindex="0"${expanded ? ' hidden' : ''}>` +
        `<div class="peer-proto-rt-peek-summary">${escapeHtml(peekSummary || foldTitle)}</div>` +
      `</div>` +
      `<div class="peer-proto-body peer-proto-rt-body"${expanded ? '' : ' hidden'}>` +
        `<div class="peer-proto-content peer-proto-rt-content">${bodyHtml}</div>` +
        `<div class="peer-proto-footer peer-proto-rt-footer" data-proto-collapse="1" title="点击空白处可收起">` +
          `<span class="peer-proto-footer-hint">收起圆桌消息 ▴\uFE0E</span>` +
          `<div class="peer-proto-footer-actions">` +
            `<button type="button" class="mini-btn peer-proto-collapse-btn" data-proto-collapse="1">收起 ▴\uFE0E</button>` +
            openBtnHtml +
          `</div>` +
        `</div>` +
      `</div>` +
    `</div>`
  );
}

export function renderAgentProtocolCardHtml(parsed, options = {}) {
  if (!parsed || !parsed.isProtocol) return '';
  if (parsed.theme === 'roundtable' || parsed.themeKey === 'roundtable' || parsed.kind === 'ROUNDTABLE') {
    return renderRoundtableCardHtml(parsed, options);
  }
  const isDark = Boolean(options.isDark);
  const expanded = Boolean(options.expanded);
  const themeObj = (typeof parsed.theme === 'string' ? AGENT_PROTOCOL_THEMES[parsed.theme] : parsed.theme)
    || AGENT_PROTOCOL_THEMES[parsed.themeKey]
    || AGENT_PROTOCOL_THEMES.req;
  const colors = isDark ? themeObj.dark : themeObj.light;

  const styleVars =
    `--p-wash:${colors.washBg};--p-bd:${colors.border};--p-bar:${colors.accentBar};` +
    `--p-badge-fg:${colors.badgeFg};--p-badge-bg:${colors.badgeBg};`;

  const blocksHtml = typeof options.renderMarkdown === 'function'
    ? `<div class="md-body">${String(options.renderMarkdown(parsed.rawText || parsed.bodyText || '') || '')}</div>`
    : renderStructuredBlocksHtml(parsed.blocks);

  const footnotesHtml = parsed.hasFootnotes
    ? `<details class="peer-proto-footnotes"><summary>${escapeHtml(parsed.footnoteSummary)}</summary>` +
      `<pre class="peer-proto-footnote-raw">${escapeHtml(parsed.footnoteRaw)}</pre></details>`
    : '';
  const dirAttr = parsed.direction ? ` data-proto-dir="${escapeHtml(parsed.direction)}"` : '';

  return (
    `<div class="peer-proto-card${expanded ? ' is-expanded' : ''}" data-proto-kind="${escapeHtml(parsed.themeKey)}" ` +
    `data-req-id="${escapeHtml(parsed.reqId)}"${dirAttr} style="${styleVars}">` +
      `<button type="button" class="peer-proto-header" data-proto-toggle="1" aria-expanded="${expanded ? 'true' : 'false'}">` +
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
        `<div class="peer-proto-footer" data-proto-collapse="1" title="点击空白处可收起">` +
          `<span class="peer-proto-footer-hint">点击空白处可收起</span>` +
          `<div class="peer-proto-footer-actions">` +
            `<button type="button" class="mini-btn peer-proto-copy-raw">复制原文</button>` +
            `<button type="button" class="mini-btn peer-proto-collapse-btn" data-proto-collapse="1">收起 ▴\uFE0E</button>` +
          `</div>` +
        `</div>` +
      `</div>` +
    `</div>`
  );
}

export function bindAgentProtocolCard(cardEl, rawText, callbacks = {}) {
  if (!cardEl || typeof cardEl.querySelector !== 'function') return () => {};
  const cleanups = [];
  const isRoundtableCard = Boolean(
    cardEl.classList && typeof cardEl.classList.contains === 'function' && cardEl.classList.contains('theme-roundtable')
  );
  const headerBtn = cardEl.querySelector('.peer-proto-header');
  const peekEl = cardEl.querySelector('.peer-proto-rt-peek[data-proto-peek]');
  const bodyEl = cardEl.querySelector('.peer-proto-body');
  const chevronEl = cardEl.querySelector('.peer-proto-chevron');
  const footerEl = cardEl.querySelector('.peer-proto-footer');
  const collapseBtn = cardEl.querySelector('.peer-proto-collapse-btn');
  const copyRawBtn = cardEl.querySelector('.peer-proto-copy-raw');
  const openRtBtn = cardEl.querySelector('.peer-proto-open-rt-btn[data-open-roundtable-id]');

  const setExpanded = next => {
    cardEl.classList.toggle('is-expanded', next);
    if (headerBtn) headerBtn.setAttribute('aria-expanded', next ? 'true' : 'false');
    if (peekEl) peekEl.hidden = next;
    if (bodyEl) bodyEl.hidden = !next;
    if (chevronEl) {
      chevronEl.textContent = isRoundtableCard
        ? (next ? '▴\uFE0E' : '▾\uFE0E')
        : (next ? '▾\uFE0E' : '▸\uFE0E');
    }
    if (typeof callbacks.onToggle === 'function') callbacks.onToggle(next, cardEl);
  };

  if (headerBtn) {
    const onHeader = () => setExpanded(!cardEl.classList.contains('is-expanded'));
    headerBtn.addEventListener('click', onHeader);
    cleanups.push(() => headerBtn.removeEventListener('click', onHeader));
  }
  if (peekEl) {
    const onPeekClick = () => setExpanded(true);
    const onPeekKey = e => {
      if (e && (e.key === 'Enter' || e.key === ' ')) {
        if (typeof e.preventDefault === 'function') e.preventDefault();
        setExpanded(true);
      }
    };
    peekEl.addEventListener('click', onPeekClick);
    peekEl.addEventListener('keydown', onPeekKey);
    cleanups.push(() => {
      peekEl.removeEventListener('click', onPeekClick);
      peekEl.removeEventListener('keydown', onPeekKey);
    });
  }
  if (footerEl) {
    const onFooter = e => {
      if (e && e.target && typeof e.target.closest === 'function' && e.target.closest('button, a, input, [data-copy-path], [data-open-roundtable-id], .peer-proto-footer-actions')) {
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
  if (openRtBtn) {
    const onOpenRt = e => {
      if (e && typeof e.stopPropagation === 'function') e.stopPropagation();
      const rtId = openRtBtn.getAttribute('data-open-roundtable-id') || '';
      if (rtId && typeof callbacks.onOpenRoundtable === 'function') {
        callbacks.onOpenRoundtable(rtId, openRtBtn, cardEl);
      }
    };
    openRtBtn.addEventListener('click', onOpenRt);
    cleanups.push(() => openRtBtn.removeEventListener('click', onOpenRt));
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
 * Returns message indices of REAL human user messages (strictly excluding folded Agent protocol
 * messages AND all Roundtable 3.0 dispatch prompts).
 */
export function collectRealUserMessageIndices(messages, ctx = {}) {
  if (!Array.isArray(messages)) return [];
  const out = [];
  for (let i = 0; i < messages.length; i++) {
    const msg = messages[i];
    if (!msg || String(msg.role || '').trim().toLowerCase() !== 'user') continue;
    if (isRoundtableProtocolItem(msg, ctx)) continue;
    if (parseAgentProtocolMessage(msg, ctx) !== null) continue;
    out.push(i);
  }
  return out;
}

function isExcludedNavEntry(entry, ctx = {}) {
  if (!entry || typeof entry !== 'object') return true;
  if (isRoundtableProtocolItem(entry, ctx)) return true;
  const embedded = entry.item || entry.message || entry.msg || null;
  if (embedded && typeof embedded === 'object') {
    if (isRoundtableProtocolItem(embedded, ctx)) return true;
    if (String(embedded.role || '').trim().toLowerCase() === 'user' && parseAgentProtocolMessage(embedded, ctx) !== null) {
      return true;
    }
  }
  if (entry.role != null || entry.text != null || entry.content != null) {
    const role = String(entry.role || 'user').trim().toLowerCase();
    if (role === 'user' && parseAgentProtocolMessage({ ...entry, role: 'user' }, ctx) !== null) {
      return true;
    }
  }
  return false;
}

/**
 * Checks whether jumping to the next user message would produce no visible scroll movement
 * because the viewport is already at (or within 4px of) the bottom scroll limit.
 */
export function isNextUserJumpBlockedByBottom(nextTargetTop, effectiveScrollTop, maxScrollTop, refOffsetPx = NAV_ANCHOR_REF_OFFSET_PX) {
  if (nextTargetTop == null || !Number.isFinite(Number(nextTargetTop))) return false;
  if (maxScrollTop == null || !Number.isFinite(Number(maxScrollTop))) return false;
  const maxTop = Math.max(0, Number(maxScrollTop));
  const curTop = Number(effectiveScrollTop || 0);
  const destTop = Number(nextTargetTop) - Number(refOffsetPx || 0);
  return curTop >= maxTop - 4 && destTop >= maxTop - 4;
}

/**
 * Evaluates container visibility & scroll-bottom state with a strict `clientHeight > 0` guard
 * so hidden (`display: none`) mobile containers never misreport `nearBottom = true` or pollute
 * cached scroll snapshots.
 */
export function evaluateChatScrollVisibility({
  clientHeight = 0,
  scrollHeight = 0,
  scrollTop = 0,
  followBottom = true,
  thresholdPx = 64
} = {}) {
  const ch = Number(clientHeight || 0);
  const sh = Number(scrollHeight || 0);
  const st = Number(scrollTop || 0);
  const threshold = Number.isFinite(Number(thresholdPx)) ? Number(thresholdPx) : 64;
  if (!(ch > 0)) {
    return {
      visible: false,
      canSnapshot: false,
      nearBottom: Boolean(followBottom),
      maxScrollTop: 0,
      scrollable: false
    };
  }
  const maxScrollTop = Math.max(0, sh - ch);
  const nearBottom = (sh - ch - st) <= threshold;
  return {
    visible: true,
    canSnapshot: true,
    nearBottom,
    maxScrollTop,
    scrollable: maxScrollTop > threshold
  };
}

/**
 * Determines whether the floating prev/next user message pill should be shown.
 * Prevents dead pills (both prev & next disabled with no older history) while keeping the pill
 * visible when `hasMore === true` and at least 1 real user message exists.
 */
export function shouldShowFloatingUserNavPill(navState, { scrollable = false, hasMore = false } = {}) {
  if (!navState || !navState.showUserNav) return false;
  if (!navState.canJumpPrev && !navState.canJumpNext) return false;
  return Boolean(scrollable || (hasMore && navState.canLoadOlderPrev));
}

/**
 * Selects the newest real user message among newly prepended history messages after
 * `loadOlderMessages()` completes.
 */
export function pickOlderUserOffsetTarget(nextOffsets, { prevFirstSeq = 0, prevCount = 0 } = {}) {
  const list = Array.isArray(nextOffsets) ? nextOffsets : [];
  if (list.length === 0) return null;
  const anchorSeq = Number(prevFirstSeq || 0);
  if (anchorSeq > 0) {
    for (let i = list.length - 1; i >= 0; i--) {
      const entry = list[i];
      const seq = Number((entry && (entry.seq || (entry.item && entry.item.seq))) || 0);
      if (seq > 0 && seq < anchorSeq) {
        return { ...entry, ordinal: i + 1 };
      }
    }
    return null;
  }
  const prevTotal = Math.max(0, Number(prevCount || 0));
  if (list.length > prevTotal) {
    const idx = list.length - prevTotal - 1;
    return { ...list[idx], ordinal: idx + 1 };
  }
  return null;
}

/**
 * Computes navigation state and prev/next jump targets relative to the viewport anchor.
 * Supports BOTH:
 * 1. `userTopOffsets`: array of `{ index, top, [item|roundtable_meta|role|content|text] }` sorted ascending by `top` (px),
 * 2. raw chat `items`: array of `{ role, content|text, roundtable_meta, ... }` (auto-filtering to real human user messages).
 * Optional `ctx` supports:
 * - `hasMore` (boolean): when true and `total >= 1`, allows `canJumpPrev` / `canLoadOlderPrev` to trigger history loading.
 * - `maxScrollTop` (number): when provided, masks `nextTarget` blocked at the bottom limit and suppresses dead pills.
 * Roundtable protocol items (`item.roundtable_meta != null` or first-line `RT-`/`RTFF`/`<!-- RT:... -->`) are strictly excluded.
 */
export function computeUserMessageNavState(userTopOffsetsOrItems, scrollTop, refOffsetPx = NAV_ANCHOR_REF_OFFSET_PX, ctx = {}) {
  const rawList = Array.isArray(userTopOffsetsOrItems) ? userTopOffsetsOrItems : [];
  const looksLikeRawItems = rawList.length > 0 && rawList.every(x => x && typeof x === 'object' && x.top == null && x.role != null);
  const hasMore = Boolean(ctx && ctx.hasMore);
  const hasMaxScrollTop = Boolean(ctx && typeof ctx.maxScrollTop === 'number' && Number.isFinite(ctx.maxScrollTop));
  const maxScrollTop = hasMaxScrollTop ? Math.max(0, ctx.maxScrollTop) : null;

  let list;
  let effectiveRefOffset = refOffsetPx;
  let effectiveScrollTop = scrollTop;
  let effectiveEps = 8;

  if (looksLikeRawItems) {
    const realIndices = collectRealUserMessageIndices(rawList, ctx);
    list = realIndices.map(idx => ({ index: idx, top: idx }));
    effectiveRefOffset = 0;
    effectiveEps = 0;
    if (effectiveScrollTop == null) {
      effectiveScrollTop = list.length > 0 ? list[0].top : 0;
    }
  } else {
    list = rawList.filter(entry => !isExcludedNavEntry(entry, ctx));
  }

  const total = list.length;
  if (total === 0) {
    return {
      total: 0,
      showUserNav: false,
      currentOrdinal: 0,
      prevTarget: null,
      nextTarget: null,
      canJumpPrev: false,
      canJumpNext: false,
      canLoadOlderPrev: false,
      nextBlockedByBottom: false
    };
  }

  const refY = Number(effectiveScrollTop || 0) + Number(effectiveRefOffset || 0);
  const eps = effectiveEps; // tolerance matching NAV_JUMP_TOP_OFFSET_PX so landing at top - 16 never loops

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

  // Prevent no-op loop when already at scrollTop <= 4 and prevTarget also clamps to destTop <= 4
  if (!looksLikeRawItems && prevIdx >= 0 && Number(effectiveScrollTop || 0) <= 4) {
    const prevDest = Number(list[prevIdx].top) - Number(effectiveRefOffset || 0);
    if (prevDest <= 4) {
      currentIdx = prevIdx;
      prevIdx = prevIdx > 0 ? prevIdx - 1 : -1;
    }
  }

  const prevTarget = prevIdx >= 0 ? { ...list[prevIdx], ordinal: prevIdx + 1 } : null;
  const nextTargetRaw = nextIdx >= 0 ? { ...list[nextIdx], ordinal: nextIdx + 1 } : null;
  const nextBlockedByBottom = Boolean(
    hasMaxScrollTop
    && nextTargetRaw
    && isNextUserJumpBlockedByBottom(nextTargetRaw.top, effectiveScrollTop, maxScrollTop, effectiveRefOffset)
  );
  const nextTarget = nextBlockedByBottom ? null : nextTargetRaw;
  const canLoadOlderPrev = prevIdx < 0 && hasMore && total >= 1;
  const canJumpPrev = prevIdx >= 0 || canLoadOlderPrev;
  const canJumpNext = nextTarget !== null;
  const rawShow = total >= 2 || (hasMore && total >= 1);
  const showUserNav = rawShow && (canJumpPrev || canJumpNext);

  return {
    total,
    showUserNav,
    currentOrdinal: currentIdx + 1,
    prevTarget,
    nextTarget,
    canJumpPrev,
    canJumpNext,
    canLoadOlderPrev,
    nextBlockedByBottom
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
