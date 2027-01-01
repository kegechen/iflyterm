// Cross-Host Agent Federation UI module for iFlyTerm Web Chat (Phase 1, UI Contract R1~R5).
// Strictly adheres to Phase 1 boundaries: zero privileged_approval, zero mobile pairing bridge,
// single non-downgradeable strict egress privacy gateway, and zero Phase 2 placeholder controls.

import { escapeHtml, formatRelativeTime, shortConvId } from './markdown.js';
import { formatClockWithSeconds } from './components.js';
import { renderFedApprovalsHtml } from './wave3_panels.js';
import {
  fetchFedHosts,
  renameFedHostAlias,
  revokeFedHost,
  setFedLockdown,
  fetchFedHostSessions,
  saveFedExposure,
  revokeFedExposure,
  forceTakeoverFedTurn,
  fetchFedReqStatus,
  cancelFedReq,
  fetchFedAudit
} from './api.js';

// --- Pure Vector SVG Icons (no bare Unicode Emoji in security badges) ---

export const FED_SVG_GLOBE = '<svg class="fed-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zm6.93 9h-3.17a15.3 15.3 0 0 0-1.38-5.02A8.03 8.03 0 0 1 18.93 11zM12 4.04c.83 1.2 1.48 2.53 1.91 3.96h-3.82c.43-1.43 1.08-2.76 1.91-3.96zM4.26 14a8.1 8.1 0 0 1 0-4h3.38a16.5 16.5 0 0 0-.14 2c0 .68.05 1.35.14 2H4.26zm.81 2h3.17c.32 1.79.88 3.5 1.38 5.02A8.03 8.03 0 0 1 5.07 16zm3.17-8H5.07a8.03 8.03 0 0 1 4.55-5.02A15.3 15.3 0 0 0 8.24 8zM12 19.96c-.83-1.2-1.48-2.53-1.91-3.96h3.82c-.43 1.43-1.08 2.76-1.91 3.96zM14.34 14H9.66a14.6 14.6 0 0 1-.16-2c0-.68.06-1.35.16-2h4.68c.1.65.16 1.32.16 2s-.06 1.35-.16 2zm.28 5.02c.5-1.52 1.06-3.23 1.38-5.02h3.17a8.03 8.03 0 0 1-4.55 5.02zM16.36 14c.09-.65.14-1.32.14-2s-.05-1.35-.14-2h3.38a8.1 8.1 0 0 1 0 4h-3.38z"/></svg>';
export const FED_SVG_SHIELD = '<svg class="fed-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 2L4 5v6.09c0 5.05 3.41 9.76 8 10.91 4.59-1.15 8-5.86 8-10.91V5l-8-3zm0 17.93c-3.34-1.07-6-4.79-6-8.84V6.3l6-2.25 6 2.25v4.79c0 4.05-2.66 7.77-6 8.84z"/></svg>';
export const FED_SVG_LOCK = '<svg class="fed-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M18 8h-1V6c0-2.76-2.24-5-5-5S7 3.24 7 6v2H6c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V10c0-1.1-.9-2-2-2zm-6 9c-1.1 0-2-.9-2-2s.9-2 2-2 2 .9 2 2-.9 2-2 2zM9 8V6c0-1.66 1.34-3 3-3s3 1.34 3 3v2H9z"/></svg>';
export const FED_SVG_WARN = '<svg class="fed-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M1 21h22L12 2 1 21zm12-3h-2v-2h2v2zm0-4h-2v-4h2v4z"/></svg>';
export const FED_SVG_FOLDER = '<svg class="fed-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M10 4H4c-1.1 0-2 .9-2 2v12c0 1.1.9 2 2 2h16c1.1 0 2-.9 2-2V8c0-1.1-.9-2-2-2h-8l-2-2z"/></svg>';

const FED_RESERVED_HANDLES = new Set(['local', 'self', 'all', 'host', 'guest']);
const FED_HANDLE_CHAR_RE = /^[\p{L}\p{N}_-]+$/u;
const FED_HEX_4_RE = /^[0-9a-f]{4}$/i;
const FED_HEX_6_8_RE = /^[0-9a-f]{6,8}$/i;
const HARD_HOOK_PROVIDERS = new Set(['agy', 'claude']);

export function isHardHookProvider(provider) {
  return HARD_HOOK_PROVIDERS.has(String(provider || '').trim().toLowerCase());
}

export function validateFedHostHandle(raw, existingHosts = [], currentHandle = '') {
  const s = String(raw || '').trim().replace(/^@+/, '');
  if (!s) return { ok: false, error: '主机短别名不能为空' };
  const runes = Array.from(s);
  if (runes.length > 16) return { ok: false, error: '主机短别名最多 16 个字符' };
  if (s.startsWith('-')) return { ok: false, error: '主机短别名不能以连字符 "-" 开头' };
  if (!FED_HANDLE_CHAR_RE.test(s)) return { ok: false, error: '仅支持中英文、数字、下划线(_)与连字符(-)' };
  if (/^\d+$/.test(s)) return { ok: false, error: '主机短别名不能为纯数字' };
  if (FED_HEX_4_RE.test(s)) return { ok: false, error: '主机短别名不能为 4 位十六进制（避免与会话短码冲突）' };
  const low = s.toLowerCase();
  if (FED_RESERVED_HANDLES.has(low)) return { ok: false, error: '主机短别名不能使用系统保留词：' + s };
  const curLow = String(currentHandle || '').trim().toLowerCase();
  if (Array.isArray(existingHosts)) {
    for (const h of existingHosts) {
      const hLow = String((h && h.handle) || '').trim().toLowerCase();
      if (hLow && hLow === low && hLow !== curLow) {
        return { ok: false, error: '主机短别名 @' + s + ' 已被其他主机占用' };
      }
    }
  }
  return { ok: true, value: s };
}

export function middleTruncatePath(rawPath, maxLen = 42) {
  const s = String(rawPath || '').trim();
  if (!s || s.length <= maxLen) return s;
  const keepHead = Math.max(8, Math.floor((maxLen - 3) * 0.42));
  const keepTail = Math.max(10, maxLen - 3 - keepHead);
  return s.slice(0, keepHead) + '...' + s.slice(s.length - keepTail);
}

// Match @<seg1>/ strictly against locally paired non-revoked hosts (exact handle or unambiguous 6~8 hex node_id prefix).
// Guarantees zero false positives on npm scoped packages like @types/node or @babel/core.
export function matchPairedCrossHost(seg1, pairedHosts = []) {
  const tok = String(seg1 || '').trim().replace(/^@+/, '').toLowerCase();
  if (!tok || !Array.isArray(pairedHosts) || pairedHosts.length === 0) return null;
  for (const h of pairedHosts) {
    if (!h || h.revoked) continue;
    if (String(h.handle || '').trim().toLowerCase() === tok) return h;
  }
  if (FED_HEX_6_8_RE.test(tok)) {
    const matched = pairedHosts.filter(h => h && !h.revoked && String(h.node_id || '').toLowerCase().startsWith(tok));
    if (matched.length === 1) return matched[0];
  }
  return null;
}

// Detect whether an outgoing composer prompt starts directly with `@<paired_host>/<session> <body...>`
export function parseDirectCrossHostCommand(text, pairedHosts = []) {
  const s = String(text || '').trim();
  if (!s.startsWith('@') || !Array.isArray(pairedHosts) || pairedHosts.length === 0) return null;
  const m = /^@([^\s@/]+)\/([^\s@]+)\s+([\s\S]+)$/.exec(s);
  if (!m) return null;
  const host = matchPairedCrossHost(m[1], pairedHosts);
  if (!host) return null;
  return {
    host,
    hostHandle: host.handle,
    sessionRef: m[2],
    target: '@' + host.handle + '/' + m[2],
    body: m[3].trim()
  };
}

// Highlight `@<paired_host>/<session>` tokens in already-HTML-escaped text without touching npm packages.
export function highlightCrossHostMentionsHtml(escapedHtml, pairedHosts = []) {
  const html = String(escapedHtml || '');
  if (!html || !html.includes('@') || !Array.isArray(pairedHosts) || pairedHosts.length === 0) {
    return html;
  }
  return html.replace(/(^|[\s(>\[（【，。；：、])@([\p{L}\p{N}_-]{1,16})\/(#?[\p{L}\p{N}_-]{1,24})/gu, (full, pre, hTok, sTok) => {
    const host = matchPairedCrossHost(hTok, pairedHosts);
    if (!host) return full;
    return pre
      + '<span class="fed-mention-token" title="' + escapeHtml('跨主机目标 @' + host.handle + '/' + sTok) + '">'
      + FED_SVG_GLOBE
      + '@' + escapeHtml(hTok) + '/' + escapeHtml(sTok)
      + '</span>';
  });
}

// Parse inbound wrapped cross-host prompt injected by ExistingTabExecutor.Deliver (WrapUntrustedFedPayload).
export function parseInboundFedMessage(rawText) {
  const s = String(rawText || '');
  const hdrRe = /^\[iFlyTerm Cross-Host Message\s*\|\s*([^\]]+)\]\r?\n<iflyterm_fed_payload\b[^>]*>\r?\n([\s\S]*?)\r?\n<\/iflyterm_fed_payload>(?:\r?\n\[安全边界提示\][\s\S]*)?$/;
  const m = hdrRe.exec(s.trim());
  if (!m) return null;
  const meta = {};
  for (const part of m[1].split('|')) {
    const idx = part.indexOf('=');
    if (idx > 0) {
      meta[part.slice(0, idx).trim()] = part.slice(idx + 1).trim();
    }
  }
  return {
    trust: meta.trust || 'owned_host',
    from: meta.from || '',
    reqId: meta.req_id || '',
    tier: meta.tier || 'read_only',
    hop: meta.hop || '0/3',
    body: m[2] || ''
  };
}

export function renderInboundFedHeaderHtml(fedMeta) {
  if (!fedMeta) return '';
  const tierInfo = fedMeta.tier === 'controlled_task'
    ? { cls: 'amber', label: '受控' }
    : { cls: 'blue', label: '只读' };
  const isGuest = fedMeta.trust === 'guest_token';
  const fromClean = String(fedMeta.from || '').replace(/\s*\(fp=[^)]+\)\s*$/, '').trim();
  const detailTip = [
    isGuest ? '外部访客沙箱' : '自有互信主机',
    '来源 ' + fedMeta.from,
    '档位 ' + tierInfo.label,
    '跳数 ' + fedMeta.hop,
    fedMeta.reqId ? ('单号 ' + fedMeta.reqId) : ''
  ].filter(Boolean).join(' · ');
  return '<div class="fed-inbound-bar' + (isGuest ? ' guest' : '') + '" title="' + escapeHtml(detailTip) + '">'
    + '<span class="fed-inbound-left">'
    + FED_SVG_GLOBE
    + '<span class="fed-inbound-from">' + escapeHtml((isGuest ? '外部访客 · ' : '来自 ') + (fromClean || '远端主机')) + '</span>'
    + '</span>'
    + '<span class="fed-inbound-tags">'
    + '<span class="fed-mini-tag ' + tierInfo.cls + '">' + escapeHtml(tierInfo.label) + '</span>'
    + '<span class="fed-mini-tag muted tabular">hop ' + escapeHtml(fedMeta.hop) + '</span>'
    + (fedMeta.reqId ? '<span class="fed-inbound-req desktop-inline mono">' + escapeHtml(fedMeta.reqId) + '</span>' : '')
    + '</span></div>';
}

// --- R1 Dual-Dimension Host Status Presentation ---

export function describeFedHostStatus(host) {
  const reach = String((host && host.reachable) || 'offline');
  const tr = String((host && host.transport) || 'idle');
  const rtt = Number((host && host.rtt_ms) || 0);
  const cd = Number((host && host.circuit_cooldown_sec) || 0);

  if (reach === 'circuit_open') {
    return {
      cls: 'amber',
      dotCls: 'amber',
      shortLabel: '熔断冷却',
      pillText: '熔断冷却' + (cd > 0 ? (' · ' + cd + 's') : ''),
      tooltip: '连续 3 次通信失败，冷却后自动半开探测'
    };
  }
  if (reach === 'online') {
    if (tr === 'p2p_lan') {
      return {
        cls: 'l1',
        dotCls: 'green',
        shortLabel: 'LAN直连',
        pillText: 'L1 局域网直连' + (rtt > 0 ? (' · ' + rtt + 'ms') : ''),
        tooltip: '局域网 QUIC mTLS 直连，零中转消耗'
      };
    }
    if (tr === 'p2p_wan') {
      return {
        cls: 'l1',
        dotCls: 'green',
        shortLabel: 'P2P直连',
        pillText: 'L1 P2P 直连' + (rtt > 0 ? (' · ' + rtt + 'ms') : ''),
        tooltip: '端到端 QUIC 直连，已释放中转通道'
      };
    }
    if (tr === 'relay') {
      return {
        cls: 'blue',
        dotCls: 'green',
        shortLabel: 'E2EE中转',
        pillText: 'L3 E2EE 中转' + (rtt > 0 ? (' · ' + rtt + 'ms') : ''),
        tooltip: '端到端加密中转活跃中，空闲 25 秒自动释放以保护手机名额'
      };
    }
    return {
      cls: 'green',
      dotCls: 'green',
      shortLabel: '在线待命',
      pillText: '在线 · 待命',
      tooltip: '已在线（空闲 25 秒已自动释放中转以保护手机名额，发消息毫秒级按需唤醒）'
    };
  }
  return {
    cls: 'muted',
    dotCls: 'muted',
    shortLabel: '离线',
    pillText: '离线',
    tooltip: '对端主机当前未连入中转服务'
  };
}

// --- Session Card & Header Exposure Pill + Active Turn Guard Banner (R2 & Scheme A+) ---

export function formatFedExposureRemaining(expiresAtMs, nowMs = Date.now()) {
  const exp = Number(expiresAtMs || 0);
  if (!exp) return { text: '', urgent: false, expired: false };
  const remSec = Math.floor((exp - nowMs) / 1000);
  if (remSec <= 0) return { text: '已过期', urgent: true, expired: true };
  const pad = n => String(n).padStart(2, '0');
  if (remSec < 600) {
    const m = Math.floor(remSec / 60);
    const s = remSec % 60;
    return { text: pad(m) + ':' + pad(s), urgent: true, expired: false };
  }
  const h = Math.floor(remSec / 3600);
  const m = Math.floor((remSec % 3600) / 60);
  if (h > 0) return { text: h + 'h' + pad(m) + 'm', urgent: false, expired: false };
  return { text: m + 'm', urgent: false, expired: false };
}

export function renderFedExposurePillHtml(exp, { clickable = true, headerMode = false, nowMs = Date.now() } = {}) {
  if (!exp || !exp.active) return '';
  const rem = formatFedExposureRemaining(exp.expires_at_ms, nowMs);
  if (rem.expired) return '';
  const isSoft = !!exp.unsafe_soft_cli;
  const isCtrl = exp.tier === 'controlled_task';
  let tone = 'blue';
  let label = headerMode ? '跨机·只读' : '只读';
  let iconHtml = FED_SVG_GLOBE;
  if (isSoft) {
    tone = 'red';
    label = headerMode ? '软约束·只读' : '软约束';
    iconHtml = FED_SVG_WARN;
  } else if (isCtrl) {
    tone = 'amber';
    label = headerMode ? '跨机·受控' : '受控';
  }
  const cdHtml = rem.text
    ? '<span class="fed-pill-cd tabular' + (rem.urgent ? ' urgent' : '') + '" data-fed-exp-at="' + escapeHtml(String(exp.expires_at_ms || 0)) + '">' + escapeHtml(rem.text) + '</span>'
    : '';
  const tip = (isSoft ? '跨机软约束只读暴露（无硬拦截）' : (isCtrl ? '跨机受控任务暴露' : '跨机只读协作暴露'))
    + (rem.text ? (' · 剩余 ' + rem.text) : '') + ' · 点击管理策略';
  const cls = (headerMode ? 'fed-header-pill ' : 'fed-card-pill ') + 'fed-tone-' + tone;
  if (clickable) {
    return '<button type="button" class="' + cls + '" data-card-act="fed" title="' + escapeHtml(tip) + '">'
      + iconHtml + '<span>' + escapeHtml(label) + '</span>' + cdHtml + '</button>';
  }
  return '<span class="' + cls + '" title="' + escapeHtml(tip) + '">'
    + iconHtml + '<span>' + escapeHtml(label) + '</span>' + cdHtml + '</span>';
}

export function formatElapsedMMSS(startedAtMs, nowMs = Date.now()) {
  const st = Number(startedAtMs || 0);
  if (!st) return '00:00';
  const sec = Math.max(0, Math.floor((nowMs - st) / 1000));
  const m = Math.floor(sec / 60);
  const s = sec % 60;
  return String(m).padStart(2, '0') + ':' + String(s).padStart(2, '0');
}

export function renderActiveFedTurnBannerHtml(turn, nowMs = Date.now()) {
  if (!turn || !turn.req_id) return '';
  const tierLabel = turn.tier === 'controlled_task' ? '受控任务' : '只读';
  const fromHandle = turn.from_host_handle ? ('@' + turn.from_host_handle) : '远端主机';
  const fromSess = turn.from_session ? ('/' + String(turn.from_session).replace(/^(?:conv:|pid:|alias:|short:)/, '').slice(0, 12)) : '';
  const elapsed = formatElapsedMMSS(turn.started_at_ms, nowMs);
  const text = turn.done_sent
    ? '已回传跨机结论，等待本地 Agent 停止回归空闲后自动解除护栏'
    : ('正在受控响应 ' + fromHandle + fromSess + ' 的跨机任务（' + tierLabel + ' · 已运行 ' + elapsed + '）');
  const btnText = turn.done_sent ? '中断并接管' : '强制终止并接管';
  return '<div class="fed-turn-banner-inner ' + (turn.tier === 'controlled_task' ? 'amber' : 'blue') + '">'
    + '<span class="fed-turn-banner-msg">'
    + FED_SVG_LOCK
    + '<span class="fed-turn-text">' + escapeHtml(text) + '</span>'
    + '<span class="fed-turn-req mono">' + escapeHtml(turn.req_id) + '</span>'
    + '</span>'
    + '<button type="button" class="fed-takeover-btn" data-fed-act="takeover">' + escapeHtml(btnText) + '</button>'
    + '</div>';
}

// --- 8 PRIV_* Rule Labels & Recovery Cards + 409 / 422 / 403 / 503 / ui_nonce_expired ---

export const FED_PRIV_RULE_META = {
  PRIV_PEM_PRIVATE_KEY: {
    label: 'PEM 私钥块',
    title: '出站拦截 · 检测到私钥块（PRIV_PEM_PRIVATE_KEY）',
    detail: '正文包含 PEM 私钥结构，已阻止外发（未回显原文）。请删除密钥片段后重试。'
  },
  PRIV_IFLYTERM_SECRET: {
    label: 'iFlyTerm 内部凭证',
    title: '出站拦截 · 检测到 iFlyTerm 内部凭证（PRIV_IFLYTERM_SECRET）',
    detail: '正文包含中转通行证、内部签名头或本机守护 Token，已阻止外发。请移除后重试。'
  },
  PRIV_ENCODED_SECRET: {
    label: '编码隐藏敏感凭证',
    title: '出站拦截 · 编码内容中检测到敏感凭证（PRIV_ENCODED_SECRET）',
    detail: 'URL / Base64 / Hex 编码段解码后命中高危凭证规则，已阻止外发。请清理敏感编码段后重试。'
  },
  PRIV_API_KEY: {
    label: 'API Key / 令牌',
    title: '出站拦截 · 检测到多处 API Key（PRIV_API_KEY）',
    detail: '单条消息命中超过 3 处 API Key / 访问令牌，已阻止外发。请清理后重试。'
  },
  PRIV_AUTH_TOKEN: {
    label: '认证 Token / 含密连接串',
    title: '出站拦截 · 检测到认证 Token 或含密 URL（PRIV_AUTH_TOKEN）',
    detail: '正文包含 Bearer/Basic 认证令牌或带密码的连接串，已阻止外发。请脱敏后重试。'
  },
  PRIV_SECRET_ASSIGN: {
    label: '敏感密钥赋值',
    title: '出站拦截 · 检测到敏感密钥赋值（PRIV_SECRET_ASSIGN）',
    detail: '正文包含疑似 password / secret / token 明文赋值，已阻止外发。请替换为占位符后重试。'
  },
  PRIV_RUNTIME_ENV: {
    label: '环境变量密钥',
    title: '出站拦截 · 检测到宿主机运行时环境变量密钥（PRIV_RUNTIME_ENV）',
    detail: '检测到当前宿主敏感环境变量值，已阻止外发。请移除敏感值后重试。'
  },
  PRIV_HIGH_ENTROPY: {
    label: '高熵疑似密钥',
    title: '出站拦截 · 检测到高熵疑似密钥串（PRIV_HIGH_ENTROPY）',
    detail: '检测到疑似密钥的高熵随机字符串，已阻止外发。请确认并替换为占位符后重试。'
  },
  PRIV_SENSITIVE_PATH: {
    label: '系统敏感凭证路径',
    title: '出站拦截 · 检测到系统敏感凭证路径（PRIV_SENSITIVE_PATH）',
    detail: '检测到 .ssh / .env / 凭证文件等受保护路径，已阻止外发。请改用工作区相对路径后重试。'
  },
  PRIV_HOST_PATH: {
    label: '工作区外绝对路径',
    title: '出站拦截 · 检测到受限宿主绝对路径（PRIV_HOST_PATH）',
    detail: '检测到工作区之外的宿主路径或用户名，已阻止外发。请改为工作区相对路径后重试。'
  },
  PRIV_PRIVATE_NET: {
    label: '内网 IP / 私有域名',
    title: '出站拦截 · 检测到受限内网地址（PRIV_PRIVATE_NET）',
    detail: '检测到局域网 / Tailscale / 私有内网地址，已阻止外发。请移除具体内网地址后重试。'
  },
  PAYLOAD_TOO_LARGE: {
    label: '正文超 64 KiB',
    title: '出站拦截 · 正文超出 64 KiB 上限（PAYLOAD_TOO_LARGE）',
    detail: '当前内容超过跨机单条 64 KiB 限制，请精简文本或拆分为多次协作后重试。'
  },
  PRIV_INTERNAL_ERROR: {
    label: '脱敏网关内部保护',
    title: '出站拦截 · 脱敏网关 Fail-Closed 保护（PRIV_INTERNAL_ERROR）',
    detail: '隐私网关处理异常，按安全优先原则已阻止外发。请简化内容后重试。'
  }
};

export function fedRedactionCategoryLabel(key) {
  const k = String(key || '').trim();
  if (FED_PRIV_RULE_META[k]) return FED_PRIV_RULE_META[k].label;
  const map = {
    path: '路径',
    host_path: '路径',
    sensitive_path: '敏感路径',
    private_net: '内网IP',
    api_key: 'API Key',
    runtime_env: '环境变量',
    high_entropy: '高熵密钥'
  };
  return map[k.toLowerCase()] || k;
}

export function formatFedRedactionsCompact(redactions) {
  if (!redactions || typeof redactions !== 'object') return { total: 0, text: '', items: [] };
  const items = [];
  let total = 0;
  for (const [k, v] of Object.entries(redactions)) {
    const n = Number(v || 0);
    if (n <= 0) continue;
    total += n;
    items.push({ key: k, label: fedRedactionCategoryLabel(k), count: n });
  }
  const text = items.map(it => it.label + '×' + it.count).join(' · ');
  return { total, text, items };
}

export function buildFedErrorRecoveryCard(err, retryContext = null) {
  const data = (err && err.data) || {};
  const code = String(data.code || data.error_code || (err && err.code) || '').trim();
  const ruleId = String(data.rule_id || '').trim();
  const status = Number((err && err.status) || 0);
  const targetLabel = (retryContext && retryContext.target) || '对端会话';

  if (code === 'ui_nonce_expired') {
    return {
      tone: 'amber',
      code,
      ruleId: '',
      title: '页面安全会话已刷新',
      detail: '守护进程已重启或页面安全令牌已过期，点击刷新页面后即可继续修改安全策略。',
      actions: [{ id: 'reload-page', label: '立即刷新页面', primary: true }]
    };
  }
  if (code === 'hook_not_installed') {
    return {
      tone: 'amber',
      code,
      ruleId: '',
      title: '尚未安装硬护栏 Hook（hook_not_installed）',
      detail: '请先在本机终端运行 `iflyterm hook install` 安装并启用工具级硬拦截钩子，再开启跨机暴露。',
      actions: [{ id: 'copy-hook-install', label: '复制安装命令', primary: true }]
    };
  }
  if (status === 409 || code === 'session_busy') {
    const rs = data.run_state ? ('（' + data.run_state + '）') : '';
    return {
      tone: 'amber',
      code: 'session_busy',
      ruleId: '',
      title: '对端 ' + targetLabel + ' 正在忙碌' + rs,
      detail: '为防打断对端本地任务，本次未强行抢占（草稿已保留）。可加入对端队列等待空闲自动执行。',
      retryContext,
      actions: [
        { id: 'queue-busy', label: '加入对端队列', primary: true },
        { id: 'retry-send', label: '稍后重试', primary: false }
      ]
    };
  }
  if (code === 'privacy_blocked' || ruleId) {
    const meta = FED_PRIV_RULE_META[ruleId] || {
      title: '出站拦截 · 命中隐私保护规则' + (ruleId ? ('（' + ruleId + '）') : ''),
      detail: (data.message || (err && err.message) || '正文包含受保护敏感信息，已阻止跨机外发（草稿已保留）。')
    };
    return {
      tone: 'red',
      code: 'privacy_blocked',
      ruleId,
      title: meta.title,
      detail: meta.detail,
      actions: [{ id: 'focus-composer', label: '返回修改', primary: true }]
    };
  }
  if (code === 'hop_limit_exceeded' || code === 'loop_detected') {
    return {
      tone: 'amber',
      code,
      ruleId: '',
      title: '已触发跨机防回环熔断',
      detail: code === 'loop_detected'
        ? '检测到闭环调用（当前协作链已访问过目标会话），已阻止无限级联。'
        : '当前协作链跳数已达上限（3/3），已阻止继续级联转发。',
      actions: []
    };
  }
  if (code === 'exposure_closed' || code === 'tier_denied') {
    const acts = [];
    if (code === 'tier_denied' && retryContext && retryContext.tier === 'controlled_task') {
      acts.push({ id: 'retry-readonly', label: '改用只读发送', primary: true });
    }
    return {
      tone: 'amber',
      code,
      ruleId: '',
      title: code === 'tier_denied' ? '对端未开放此权限档位' : '对端未开启跨机接入',
      detail: code === 'tier_denied'
        ? (targetLabel + ' 仅开放只读档位（当前请求需受控任务）。')
        : (targetLabel + ' 未开启跨机暴露或未向本机授权。'),
      retryContext,
      actions: acts
    };
  }
  if (status === 503 || code === 'circuit_open' || code === 'lockdown_active') {
    return {
      tone: 'amber',
      code: code || 'circuit_open',
      ruleId: '',
      title: code === 'lockdown_active' ? '跨机全局急停生效中' : '与对端主机通信熔断冷却中',
      detail: data.message || (err && err.message) || '请查看跨主机联邦状态后重试。',
      actions: [{ id: 'open-fed-hub', label: '查看主机状态', primary: true }]
    };
  }
  return {
    tone: 'red',
    code: code || 'send_failed',
    ruleId: '',
    title: '跨主机协同操作失败',
    detail: (data.message || (err && err.message) || '请稍后重试'),
    actions: []
  };
}

export function renderFedInlineSlotHtml(store, { isRemoteWeb = false } = {}) {
  const fed = store && store.fed;
  if (!fed) return '';
  let html = '';

  const hasRetainedApproved = fed.approvalFeedbackById && Array.from(fed.approvalFeedbackById.values()).some(v => v && v.kind === 'approved');
  if ((Array.isArray(fed.approvals) && fed.approvals.length > 0) || hasRetainedApproved) {
    html += renderFedApprovalsHtml(fed.approvals, {
      decidingIds: fed.approvalDecidingIds,
      feedbackById: fed.approvalFeedbackById,
      expandedCmdIds: fed.approvalExpandedCmdIds,
      isRemoteWeb: Boolean(isRemoteWeb)
    });
  }

  if (fed.inlineAlert) {
    const al = fed.inlineAlert;
    const icon = al.tone === 'red' ? FED_SVG_WARN : FED_SVG_SHIELD;
    const actsHtml = (al.actions || []).map(a =>
      '<button type="button" class="' + (a.primary ? 'btn-primary sm' : 'btn-secondary sm') + '" data-fed-alert-act="' + escapeHtml(a.id) + '">' + escapeHtml(a.label) + '</button>'
    ).join('');
    html += '<div class="fed-recovery-card tone-' + escapeHtml(al.tone || 'amber') + '" role="alert">'
      + '<div class="fed-recovery-head">'
      + '<span class="fed-recovery-title">' + icon + '<span>' + escapeHtml(al.title || '') + '</span></span>'
      + '<button type="button" class="mini-btn" data-fed-alert-act="dismiss" aria-label="关闭提示">×</button>'
      + '</div>'
      + '<div class="fed-recovery-detail">' + escapeHtml(al.detail || '') + '</div>'
      + (actsHtml ? '<div class="fed-recovery-actions">' + actsHtml + '</div>' : '')
      + '</div>';
  }

  const jobs = Array.isArray(fed.recentJobs) ? fed.recentJobs.slice(0, 3) : [];
  if (jobs.length > 0) {
    html += '<div class="fed-jobs-strip">' + jobs.map(j => renderFedJobCardHtml(j)).join('') + '</div>';
  }
  return html;
}

function renderFedJobCardHtml(job) {
  const st = String(job.state || 'OPEN').toUpperCase();
  const target = job.target || ('@' + (job.hostHandle || 'peer'));
  let badgeCls = 'blue';
  let badgeText = '已投递 · 等待对端回执';
  let actionsHtml = '';

  switch (st) {
    case 'QUEUED':
      badgeCls = 'muted pulse';
      badgeText = '排队发送中 · ' + target;
      actionsHtml = '<button type="button" class="mini-btn" data-fed-job-act="cancel" data-req-id="' + escapeHtml(job.reqId) + '">取消</button>';
      break;
    case 'OPEN':
      badgeCls = 'blue';
      badgeText = '已投递 · 等待对端回执';
      actionsHtml = '<button type="button" class="mini-btn" data-fed-job-act="poll" data-req-id="' + escapeHtml(job.reqId) + '">刷新状态</button>'
        + '<button type="button" class="mini-btn" data-fed-job-act="cancel" data-req-id="' + escapeHtml(job.reqId) + '">取消</button>';
      break;
    case 'ACKED':
      badgeCls = 'indigo pulse';
      badgeText = '对端处理中 · ' + target;
      actionsHtml = '<button type="button" class="mini-btn" data-fed-job-act="poll" data-req-id="' + escapeHtml(job.reqId) + '">刷新结果</button>'
        + '<button type="button" class="mini-btn danger-txt" data-fed-job-act="cancel" data-req-id="' + escapeHtml(job.reqId) + '">取消任务</button>';
      break;
    case 'DONE': {
      badgeCls = 'green';
      const dur = job.elapsedSec > 0 ? (' · 耗时 ' + job.elapsedSec + 's') : '';
      badgeText = '已完成' + dur;
      actionsHtml = (job.resultBody ? '<button type="button" class="mini-btn" data-fed-job-act="copy-result" data-req-id="' + escapeHtml(job.reqId) + '">复制结果</button>' : '')
        + '<button type="button" class="mini-btn" data-fed-job-act="dismiss-job" data-req-id="' + escapeHtml(job.reqId) + '" aria-label="收起任务卡">×</button>';
      break;
    }
    case 'REJECTED':
      badgeCls = 'red';
      badgeText = '对端已拒绝' + (job.errorCode ? (' · ' + job.errorCode) : '');
      actionsHtml = '<button type="button" class="mini-btn" data-fed-job-act="dismiss-job" data-req-id="' + escapeHtml(job.reqId) + '">×</button>';
      break;
    case 'TIMED_OUT':
      badgeCls = 'amber';
      badgeText = '等待超时';
      actionsHtml = '<button type="button" class="mini-btn" data-fed-job-act="poll" data-req-id="' + escapeHtml(job.reqId) + '">查询最终结果</button>'
        + '<button type="button" class="mini-btn" data-fed-job-act="dismiss-job" data-req-id="' + escapeHtml(job.reqId) + '">×</button>';
      break;
    default:
      badgeCls = 'muted';
      badgeText = st === 'CLOSED' ? '已中断' : '发送失败';
      actionsHtml = '<button type="button" class="mini-btn" data-fed-job-act="dismiss-job" data-req-id="' + escapeHtml(job.reqId) + '">×</button>';
      break;
  }

  const redInfo = formatFedRedactionsCompact(job.redactions);
  const redPill = redInfo.total > 0
    ? '<button type="button" class="fed-redaction-pill" data-fed-job-act="redactions" data-req-id="' + escapeHtml(job.reqId) + '" title="点击查看脱敏类别与计数详情">'
      + FED_SVG_SHIELD + '<span>已脱敏 ' + redInfo.total + ' 处' + (redInfo.text ? ('（' + escapeHtml(redInfo.text) + '）') : '') + '</span></button>'
    : '';

  const resultHtml = job.resultBody
    ? '<div class="fed-job-result' + (job.expanded ? ' expanded' : '') + '" data-fed-job-act="toggle-result" data-req-id="' + escapeHtml(job.reqId) + '" title="点击展开/收起完整脱敏结果">'
      + escapeHtml(job.resultBody)
      + '</div>'
    : '';

  const rowToggleAttrs = job.resultBody
    ? ' data-fed-job-act="toggle-result" data-req-id="' + escapeHtml(job.reqId) + '" title="点击标题栏空白处展开/收起脱敏结果"'
    : '';

  return '<div class="fed-job-card" data-req-id="' + escapeHtml(job.reqId) + '">'
    + '<div class="fed-job-row' + (job.resultBody ? ' is-toggleable' : '') + '"' + rowToggleAttrs + '>'
    + '<span class="fed-job-left">'
    + '<span class="fed-mini-tag ' + badgeCls + '">' + escapeHtml(badgeText) + '</span>'
    + '<span class="fed-job-target">' + escapeHtml(target) + '</span>'
    + '<span class="fed-job-req mono">' + escapeHtml(job.reqId) + '</span>'
    + redPill
    + '</span>'
    + '<span class="fed-job-actions">' + actionsHtml + '</span>'
    + '</div>'
    + resultHtml
    + '</div>';
}

// --- Modal 1: Cross-Host Federation Management Hub (780px Wide, Dual Tab: Hosts | Audit) ---

export function openFedHubModal({
  store,
  openModal,
  openConfirmDialog,
  copyText,
  showToast,
  onHostsUpdated,
  initialTab = 'hosts',
  initialAuditFilter = null
}) {
  let activeTab = initialTab === 'audit' ? 'audit' : 'hosts';
  let loadingHosts = true;
  let hostsError = '';
  let renamingHost = '';
  let renameInputVal = '';
  let renameError = '';
  let cliGuideOpen = false;

  let auditLoading = false;
  let auditError = '';
  let auditEntries = [];
  let auditTail = 50;
  let auditFilter = {
    host: (initialAuditFilter && initialAuditFilter.host) || '',
    decision: (initialAuditFilter && initialAuditFilter.decision) || '',
    direction: (initialAuditFilter && initialAuditFilter.direction) || '',
    reqId: (initialAuditFilter && initialAuditFilter.reqId) || ''
  };
  const expandedAuditIdx = new Set();

  let hubRoot = null;

  const handlePrivilegedError = async err => {
    const card = buildFedErrorRecoveryCard(err);
    if (card.code === 'ui_nonce_expired') {
      store.fed.inlineAlert = card;
      if (typeof openConfirmDialog === 'function') {
        const reloadNow = await openConfirmDialog({
          title: '安全会话已过期',
          message: '当前页面的安全凭证（UI Nonce）已过期或服务端已重启，刷新页面即可恢复跨主机管理操作。',
          confirmText: '立即刷新页面',
          cancelText: '稍后',
          danger: false
        });
        if (reloadNow && typeof window !== 'undefined' && window.location) {
          window.location.reload();
        }
      } else {
        showToast('安全会话已过期，请刷新页面后重试');
      }
      return true;
    }
    showToast(card.title + '：' + card.detail);
    return false;
  };

  async function loadHosts() {
    loadingHosts = true;
    hostsError = '';
    renderHub();
    try {
      const resp = await fetchFedHosts();
      store.fed.hosts = Array.isArray(resp && resp.hosts) ? resp.hosts : [];
      store.fed.lockdown = !!(resp && resp.lockdown);
      store.fed.lockdownAtMs = Number((resp && resp.lockdown_at_ms) || 0);
      store.fed.lockdownReason = String((resp && resp.lockdown_reason) || '');
      store.fed.selfNodeId = String((resp && resp.self_node_id) || '');
      store.fed.selfHostLabel = String((resp && resp.self_host_label) || '');
      store.fed.loaded = true;
      store.fed.loadedAt = Date.now();
      if (store.fed.hosts.length === 0) cliGuideOpen = true;
      if (onHostsUpdated) onHostsUpdated();
    } catch (err) {
      hostsError = err.message || '加载已配对主机失败';
    } finally {
      loadingHosts = false;
      renderHub();
    }
  }

  async function loadAudit() {
    auditLoading = true;
    auditError = '';
    renderHub();
    try {
      const resp = await fetchFedAudit({
        tail: auditTail,
        host: auditFilter.host,
        decision: auditFilter.decision,
        direction: auditFilter.direction,
        reqId: auditFilter.reqId
      });
      auditEntries = Array.isArray(resp && resp.entries) ? resp.entries : [];
    } catch (err) {
      auditError = err.message || '加载联邦审计日志失败';
    } finally {
      auditLoading = false;
      renderHub();
    }
  }

  function renderKillSwitchHtml() {
    if (store.fed.lockdown) {
      return '<div class="fed-killswitch locked" role="alert">'
        + '<div class="fed-ks-main">'
        + '<div class="fed-ks-title">' + FED_SVG_WARN + '<span>跨机全局急停生效中 · 所有联邦隧道已断开并拒绝入站</span></div>'
        + '<div class="fed-ks-sub">本地终端与手机控制通道不受影响。解除急停后将恢复按需建连。</div>'
        + '</div>'
        + '<button type="button" class="btn-danger-solid fed-ks-btn" data-hub-act="unlock-lockdown">解除急停</button>'
        + '</div>';
    }
    return '<div class="fed-killswitch">'
      + '<div class="fed-ks-main">'
      + '<div class="fed-ks-title">' + FED_SVG_SHIELD + '<span>跨机联邦通信已启用</span></div>'
      + '<div class="fed-ks-sub">当前允许已配对主机访问显式暴露的会话（默认零暴露，空闲 25s 自动释放中转）。</div>'
      + '</div>'
      + '<button type="button" class="btn-danger-outline fed-ks-btn" data-hub-act="engage-lockdown">紧急停止全部跨机</button>'
      + '</div>';
  }

  function renderCliPairGuideHtml() {
    const step1Cmd = 'iflyterm host pair --wait';
    const step2Cmd = 'iflyterm host accept --stdin';
    return '<div class="fed-cli-guide">'
      + '<button type="button" class="fed-cli-guide-toggle" data-hub-act="toggle-cli-guide" aria-expanded="' + (cliGuideOpen ? 'true' : 'false') + '">'
      + '<span>配对新主机（纯本机 CLI 双向互信）</span>'
      + '<span>' + (cliGuideOpen ? '▴ 收起' : '▾ 展开指引') + '</span>'
      + '</button>'
      + (cliGuideOpen
        ? '<div class="fed-cli-guide-body">'
          + '<div class="fed-cli-note">前置条件：两台主机均已启用并登录同一中转地址与账号体系。配对完成后自动建立双向 mTLS 互信。</div>'
          + '<div class="fed-cli-step">'
          + '<div class="fed-cli-step-head"><span>步骤 1 · 在目标主机终端执行</span><button type="button" class="mini-btn" data-hub-copy="' + escapeHtml(step1Cmd) + '">复制命令</button></div>'
          + '<pre class="fed-cli-code"><code>' + escapeHtml(step1Cmd) + '</code></pre>'
          + '<div class="fed-cli-hint">一次性配对码有效期 5 分钟，最多验证 5 次即自动销毁。</div>'
          + '</div>'
          + '<div class="fed-cli-step">'
          + '<div class="fed-cli-step-head"><span>步骤 2 · 在本机终端执行并粘贴配对 URI</span><button type="button" class="mini-btn" data-hub-copy="' + escapeHtml(step2Cmd) + '">复制命令</button></div>'
          + '<pre class="fed-cli-code"><code>' + escapeHtml(step2Cmd) + '</code></pre>'
          + '<div class="fed-cli-warn">' + FED_SVG_WARN + '<span>安全提示：请通过 <code>--stdin</code> 交互粘贴 <code>iflyterm://fed-pair?...</code>，切勿作为命令行参数直接拼接，防止进程列表（argv）泄露配对码。</span></div>'
          + '</div>'
          + '</div>'
        : '')
      + '</div>';
  }

  function renderHostsTabHtml() {
    let html = renderKillSwitchHtml();
    if (loadingHosts && !store.fed.loaded) {
      html += '<div class="fed-skel-list"><div class="fed-skel-card"></div><div class="fed-skel-card"></div></div>';
      return html;
    }
    if (hostsError) {
      html += '<div class="fed-empty-card error"><div>' + escapeHtml(hostsError) + '</div>'
        + '<button type="button" class="btn-secondary sm" data-hub-act="reload-hosts">重新加载</button></div>';
      return html;
    }
    const hosts = store.fed.hosts || [];
    if (hosts.length === 0) {
      html += '<div class="fed-empty-card">'
        + '<div class="fed-empty-icon">' + FED_SVG_GLOBE + '</div>'
        + '<div class="fed-empty-title">尚未配对其他主机</div>'
        + '<div class="fed-empty-sub">通过下方本机 CLI 两步命令，在多台开发/构建机间建立零信任 mTLS 互信。</div>'
        + '</div>';
    } else {
      html += '<div class="fed-host-list">' + hosts.map(h => {
        const st = describeFedHostStatus(h);
        const isRenaming = renamingHost === h.handle;
        const lastSeenStr = h.last_seen_ms > 0 ? formatRelativeTime(new Date(h.last_seen_ms).toISOString()) : '暂无通信';
        const osTag = h.os ? ('<span class="fed-os-tag">' + escapeHtml(String(h.os).toUpperCase()) + '</span>') : '';
        return '<div class="fed-host-card">'
          + '<div class="fed-host-main">'
          + '<div class="fed-host-top">'
          + '<span class="fed-dot ' + st.dotCls + '" aria-hidden="true"></span>'
          + '<span class="fed-host-handle mono" title="' + escapeHtml('@' + h.handle) + '">@' + escapeHtml(h.handle) + '</span>'
          + (h.host_label ? '<span class="fed-host-label" title="' + escapeHtml(h.host_label) + '">' + escapeHtml(h.host_label) + '</span>' : '')
          + osTag
          + '<span class="fed-status-pill ' + st.cls + ' tabular" title="' + escapeHtml(st.tooltip) + '">' + escapeHtml(st.pillText) + '</span>'
          + '</div>'
          + '<div class="fed-host-meta">'
          + '<span class="mono">fp: ' + escapeHtml(h.host_fp_short || '-') + '</span>'
          + (Number(h.exposed_sessions_count || 0) > 0
            ? '<span>·</span><span class="tabular">已暴露 ' + Number(h.exposed_sessions_count) + ' 个会话</span>'
            : '')
          + '<span>·</span><span>最近通信 ' + escapeHtml(lastSeenStr) + '</span>'
          + '</div>'
          + (isRenaming
            ? '<div class="fed-rename-row">'
              + '<input type="text" class="fed-rename-input" id="fedRenameInput" value="' + escapeHtml(renameInputVal) + '" maxlength="16" placeholder="输入新短别名 (1~16字符)" autocomplete="off">'
              + '<button type="button" class="btn-primary sm" id="btnFedRenameSave"' + (renameError ? ' disabled' : '') + '>保存</button>'
              + '<button type="button" class="btn-secondary sm" data-hub-act="cancel-rename">取消</button>'
              + (renameError ? '<div class="fed-field-err" id="fedRenameErr">' + escapeHtml(renameError) + '</div>' : '<div class="fed-field-err hidden" id="fedRenameErr"></div>')
              + '</div>'
            : '')
          + '</div>'
          + '<div class="fed-host-actions">'
          + '<button type="button" class="btn-secondary sm" data-hub-act="start-rename" data-handle="' + escapeHtml(h.handle) + '">改别名</button>'
          + '<button type="button" class="btn-danger-outline sm" data-hub-act="revoke-host" data-handle="' + escapeHtml(h.handle) + '">吊销</button>'
          + '</div>'
          + '</div>';
      }).join('') + '</div>';
    }
    html += renderCliPairGuideHtml();
    return html;
  }

  function renderAuditTabHtml() {
    const hosts = store.fed.hosts || [];
    const hostOptions = '<option value="">全部主机</option>' + hosts.map(h =>
      '<option value="' + escapeHtml(h.handle) + '"' + (auditFilter.host === h.handle ? ' selected' : '') + '>@' + escapeHtml(h.handle) + '</option>'
    ).join('');

    let html = '<div class="fed-audit-compliance">' + FED_SVG_LOCK + '<span>仅本机留存（0600 权限，14 天自动滚动清理），所有摘要均已二次脱敏，绝不记录原始明文。</span></div>'
      + '<div class="fed-audit-filters">'
      + '<select class="fed-select" id="fedAuditHostSel" aria-label="按主机筛选">' + hostOptions + '</select>'
      + '<select class="fed-select" id="fedAuditDecSel" aria-label="按决策筛选">'
      + '<option value=""' + (!auditFilter.decision ? ' selected' : '') + '>全部决策</option>'
      + '<option value="ALLOW"' + (auditFilter.decision === 'ALLOW' ? ' selected' : '') + '>已放行 (ALLOW)</option>'
      + '<option value="MASK"' + (auditFilter.decision === 'MASK' ? ' selected' : '') + '>已脱敏 (MASK)</option>'
      + '<option value="BLOCK"' + (auditFilter.decision === 'BLOCK' ? ' selected' : '') + '>已拦截 (BLOCK)</option>'
      + '<option value="REJECT"' + (auditFilter.decision === 'REJECT' ? ' selected' : '') + '>已拒绝 (REJECT)</option>'
      + '</select>'
      + '<select class="fed-select" id="fedAuditDirSel" aria-label="按方向筛选">'
      + '<option value=""' + (!auditFilter.direction ? ' selected' : '') + '>全部方向</option>'
      + '<option value="outbound"' + (auditFilter.direction === 'outbound' ? ' selected' : '') + '>出站 ↑</option>'
      + '<option value="inbound"' + (auditFilter.direction === 'inbound' ? ' selected' : '') + '>入站 ↓</option>'
      + '</select>'
      + '<input type="text" class="fed-search-input" id="fedAuditReqInput" value="' + escapeHtml(auditFilter.reqId) + '" placeholder="按 req_id 过滤..." autocomplete="off">'
      + '<button type="button" class="btn-secondary sm" data-hub-act="apply-audit-filter">查询</button>'
      + '</div>';

    if (auditLoading) {
      html += '<div class="fed-skel-list"><div class="fed-skel-card"></div><div class="fed-skel-card"></div></div>';
      return html;
    }
    if (auditError) {
      html += '<div class="fed-empty-card error"><div>' + escapeHtml(auditError) + '</div>'
        + '<button type="button" class="btn-secondary sm" data-hub-act="apply-audit-filter">重试</button></div>';
      return html;
    }
    const hasFilter = !!(auditFilter.host || auditFilter.decision || auditFilter.direction || auditFilter.reqId);
    if (auditEntries.length === 0) {
      html += '<div class="fed-empty-card">'
        + '<div class="fed-empty-title">' + (hasFilter ? '当前筛选条件无匹配记录' : '尚无跨机通信审计记录') + '</div>'
        + (hasFilter ? '<button type="button" class="btn-secondary sm" data-hub-act="reset-audit-filter">重置筛选</button>' : '')
        + '</div>';
      return html;
    }

    html += '<div class="fed-audit-list">' + auditEntries.map((ent, idx) => {
      const dec = String(ent.decision || 'ALLOW').toUpperCase();
      const decCls = dec === 'BLOCK' ? 'red' : (dec === 'REJECT' ? 'amber' : (dec === 'MASK' ? 'blue' : 'green'));
      const dirLabel = ent.direction === 'outbound' ? '↑ 出站' : '↓ 入站';
      const tsClock = ent.ts ? formatClockWithSeconds(ent.ts) : '';
      const redInfo = formatFedRedactionsCompact(ent.redactions);
      const isExp = expandedAuditIdx.has(idx);
      const rules = Array.isArray(ent.rule_ids) ? ent.rule_ids : [];
      return '<div class="fed-audit-item' + (isExp ? ' expanded' : '') + '" data-audit-idx="' + idx + '" tabindex="0" role="button" aria-expanded="' + (isExp ? 'true' : 'false') + '">'
        + '<div class="fed-audit-r1">'
        + '<span class="fed-audit-left">'
        + '<span class="fed-mini-tag muted">' + dirLabel + '</span>'
        + '<span class="fed-audit-peer mono">@' + escapeHtml(ent.peer_handle || 'unknown') + '</span>'
        + (ent.peer_host_fp_short ? '<span class="fed-audit-fp mono">' + escapeHtml(ent.peer_host_fp_short) + '</span>' : '')
        + '<span class="fed-mini-tag ' + decCls + '">' + escapeHtml(dec) + '</span>'
        + '</span>'
        + '<span class="fed-audit-right tabular">'
        + (ent.transport ? '<span>' + escapeHtml(ent.transport) + (Number(ent.latency_ms) > 0 ? (' · ' + Number(ent.latency_ms) + 'ms') : '') + '</span>' : '')
        + '<span>' + escapeHtml(tsClock) + '</span>'
        + '</span>'
        + '</div>'
        + '<div class="fed-audit-r2">'
        + (ent.req_id ? '<span class="mono">' + escapeHtml(ent.req_id) + '</span>' : '')
        + '<span class="tabular">hop ' + Number(ent.hop || 0) + '/' + Number(ent.max_hops || 3) + '</span>'
        + (ent.error_code ? '<span class="fed-mini-tag red">' + escapeHtml(ent.error_code) + '</span>' : '')
        + rules.map(r => '<span class="fed-mini-tag blue mono">' + escapeHtml(r) + '</span>').join('')
        + (redInfo.total > 0 ? '<span class="fed-mini-tag green">' + escapeHtml(redInfo.text) + '</span>' : '')
        + '</div>'
        + (ent.sanitized_preview ? '<div class="fed-audit-preview">' + escapeHtml(ent.sanitized_preview) + '</div>' : '')
        + (ent.payload_sha256_prefix ? '<div class="fed-audit-hash mono">sha256: ' + escapeHtml(ent.payload_sha256_prefix) + '</div>' : '')
        + '</div>';
    }).join('') + '</div>';

    if (auditEntries.length >= auditTail && auditTail < 500) {
      html += '<div class="fed-audit-more"><button type="button" class="btn-secondary sm" data-hub-act="load-more-audit">加载更多历史</button></div>';
    }
    return html;
  }

  function renderHub() {
    if (!hubRoot) return;
    const mount = hubRoot.querySelector('#fedHubMount');
    if (!mount) return;
    const hostCount = (store.fed.hosts || []).length;
    const hasBlock = auditEntries.some(e => String(e.decision || '').toUpperCase() === 'BLOCK');

    mount.innerHTML = ''
      + '<div class="fed-tablist" role="tablist" aria-label="跨主机联邦管理分类">'
      + '<button type="button" class="fed-tab' + (activeTab === 'hosts' ? ' active' : '') + '" role="tab" aria-selected="' + (activeTab === 'hosts' ? 'true' : 'false') + '" data-hub-tab="hosts">已配对主机 (' + hostCount + ')</button>'
      + '<button type="button" class="fed-tab' + (activeTab === 'audit' ? ' active' : '') + '" role="tab" aria-selected="' + (activeTab === 'audit' ? 'true' : 'false') + '" data-hub-tab="audit">审计日志' + (hasBlock ? '<span class="fed-tab-dot" aria-hidden="true"></span>' : '') + '</button>'
      + '</div>'
      + '<div class="fed-tab-panel">'
      + (activeTab === 'hosts' ? renderHostsTabHtml() : renderAuditTabHtml())
      + '</div>';

    bindHubEvents(mount);
  }

  function bindHubEvents(mount) {
    mount.querySelectorAll('[data-hub-tab]').forEach(btn => {
      btn.onclick = () => {
        const next = btn.dataset.hubTab;
        if (next === activeTab) return;
        activeTab = next;
        renderHub();
        if (activeTab === 'audit' && auditEntries.length === 0 && !auditLoading) {
          loadAudit();
        }
      };
    });

    const renameInput = mount.querySelector('#fedRenameInput');
    if (renameInput) {
      renameInput.focus();
      renameInput.select();
      let renameComposing = false;
      const syncRenameValidation = () => {
        renameInputVal = renameInput.value;
        const vr = validateFedHostHandle(renameInputVal, store.fed.hosts, renamingHost);
        renameError = vr.ok ? '' : vr.error;
        const errEl = mount.querySelector('#fedRenameErr');
        const saveBtn = mount.querySelector('#btnFedRenameSave');
        if (errEl) {
          errEl.textContent = renameError;
          errEl.classList.toggle('hidden', !renameError);
        }
        if (saveBtn) saveBtn.disabled = !vr.ok;
      };
      renameInput.addEventListener('compositionstart', () => { renameComposing = true; });
      renameInput.addEventListener('compositionend', () => {
        renameComposing = false;
        syncRenameValidation();
      });
      renameInput.oninput = e => {
        if (renameComposing || (e && e.isComposing)) return;
        syncRenameValidation();
      };
      const saveBtn = mount.querySelector('#btnFedRenameSave');
      const commitRename = async () => {
        const vr = validateFedHostHandle(renameInputVal, store.fed.hosts, renamingHost);
        if (!vr.ok) return;
        if (saveBtn) saveBtn.disabled = true;
        try {
          await renameFedHostAlias(renamingHost, vr.value);
          renamingHost = '';
          showToast('已更新主机短别名为 @' + vr.value);
          await loadHosts();
        } catch (err) {
          await handlePrivilegedError(err);
          if (saveBtn) saveBtn.disabled = false;
        }
      };
      renameInput.onkeydown = e => {
        if (e.isComposing || e.keyCode === 229) return;
        if (e.key === 'Escape') {
          e.preventDefault();
          e.stopPropagation();
          renamingHost = '';
          renameError = '';
          renderHub();
        } else if (e.key === 'Enter') {
          e.preventDefault();
          commitRename();
        }
      };
      if (saveBtn) {
        saveBtn.onclick = commitRename;
      }
    }

    const auditReqInput = mount.querySelector('#fedAuditReqInput');
    if (auditReqInput) {
      auditReqInput.onkeydown = e => {
        if (e.isComposing || e.keyCode === 229) return;
        if (e.key === 'Enter') {
          e.preventDefault();
          auditFilter.host = (mount.querySelector('#fedAuditHostSel') || {}).value || '';
          auditFilter.decision = (mount.querySelector('#fedAuditDecSel') || {}).value || '';
          auditFilter.direction = (mount.querySelector('#fedAuditDirSel') || {}).value || '';
          auditFilter.reqId = String(auditReqInput.value || '').trim();
          loadAudit();
        }
      };
    }

    mount.querySelectorAll('[data-hub-copy]').forEach(btn => {
      btn.onclick = async () => {
        const txt = btn.dataset.hubCopy || '';
        if (copyText) await copyText(txt);
        const orig = btn.textContent;
        btn.textContent = '已复制 ✓';
        setTimeout(() => { if (btn.isConnected) btn.textContent = orig; }, 1500);
      };
    });

    mount.querySelectorAll('[data-hub-act]').forEach(btn => {
      btn.onclick = async () => {
        const act = btn.dataset.hubAct;
        if (act === 'toggle-cli-guide') {
          cliGuideOpen = !cliGuideOpen;
          renderHub();
        } else if (act === 'reload-hosts') {
          await loadHosts();
        } else if (act === 'start-rename') {
          renamingHost = btn.dataset.handle || '';
          renameInputVal = renamingHost;
          renameError = '';
          renderHub();
        } else if (act === 'cancel-rename') {
          renamingHost = '';
          renameError = '';
          renderHub();
        } else if (act === 'revoke-host') {
          const h = btn.dataset.handle || '';
          const ok = await openConfirmDialog({
            title: '吊销已配对主机 @' + h,
            message: '吊销 @' + h + ' 将立即切断全部联邦隧道，对端无法再访问本机任何会话，后续需重新通过本机 CLI 配对。',
            confirmText: '确认吊销',
            danger: true
          });
          if (!ok) return;
          try {
            await revokeFedHost(h);
            showToast('已吊销主机 @' + h);
            await loadHosts();
          } catch (err) {
            handlePrivilegedError(err);
          }
        } else if (act === 'engage-lockdown') {
          const ok = await openConfirmDialog({
            title: '紧急停止全部跨机通信',
            message: '立即断开全部跨机 P2P 与中转隧道，并拒绝一切入站跨机请求？本地与手机连接不受影响。',
            confirmText: '确认紧急停止',
            danger: true
          });
          if (!ok) return;
          try {
            await setFedLockdown(true, 'manual_ui_killswitch');
            showToast('已开启跨主机全局急停');
            await loadHosts();
          } catch (err) {
            handlePrivilegedError(err);
          }
        } else if (act === 'unlock-lockdown') {
          const ok = await openConfirmDialog({
            title: '解除跨机全局急停',
            message: '确认解除急停并恢复已配对主机的按需联邦通信？',
            confirmText: '解除急停',
            danger: false
          });
          if (!ok) return;
          try {
            await setFedLockdown(false, '');
            showToast('已解除跨主机全局急停');
            await loadHosts();
          } catch (err) {
            handlePrivilegedError(err);
          }
        } else if (act === 'apply-audit-filter') {
          auditFilter.host = (mount.querySelector('#fedAuditHostSel') || {}).value || '';
          auditFilter.decision = (mount.querySelector('#fedAuditDecSel') || {}).value || '';
          auditFilter.direction = (mount.querySelector('#fedAuditDirSel') || {}).value || '';
          auditFilter.reqId = String((mount.querySelector('#fedAuditReqInput') || {}).value || '').trim();
          await loadAudit();
        } else if (act === 'reset-audit-filter') {
          auditFilter = { host: '', decision: '', direction: '', reqId: '' };
          await loadAudit();
        } else if (act === 'load-more-audit') {
          auditTail = Math.min(500, auditTail + 50);
          await loadAudit();
        }
      };
    });

    mount.querySelectorAll('[data-audit-idx]').forEach(row => {
      const toggleRow = () => {
        const idx = Number(row.dataset.auditIdx);
        if (expandedAuditIdx.has(idx)) expandedAuditIdx.delete(idx);
        else expandedAuditIdx.add(idx);
        const nowExp = expandedAuditIdx.has(idx);
        row.classList.toggle('expanded', nowExp);
        row.setAttribute('aria-expanded', nowExp ? 'true' : 'false');
      };
      row.onclick = toggleRow;
      row.onkeydown = e => {
        if (e.isComposing || e.keyCode === 229) return;
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault();
          toggleRow();
        }
      };
    });
  }

  openModal({
    title: '跨主机协同与互信',
    subtitle: store.fed.selfHostLabel ? ('本机：' + store.fed.selfHostLabel + (store.fed.selfNodeId ? (' (' + store.fed.selfNodeId.slice(0, 8) + ')') : '')) : '零信任端到端加密联邦管理',
    wide: true,
    cardClass: 'fed-hub-modal',
    bodyHtml: '<div id="fedHubMount"></div>',
    onMount: root => {
      hubRoot = root;
      renderHub();
      loadHosts();
      if (activeTab === 'audit') loadAudit();
    }
  });
}

// --- Modal 2: Session Exposure Strategy Drawer / Modal (Strict Phase 1: read_only | controlled_task ONLY) ---

export function openFedExposureModal({
  store,
  target, // { conversationId, pid, alias, provider, cwd, fedExposure }
  openModal,
  closeModal,
  openConfirmDialog,
  copyText,
  showToast,
  onExposureChanged,
  onOpenAudit
}) {
  const cid = String((target && target.conversationId) || '').trim();
  const pid = Number((target && target.pid) || 0);
  const provider = String((target && target.provider) || 'agy').toLowerCase();
  const hardHook = isHardHookProvider(provider);
  const existing = (target && target.fedExposure && target.fedExposure.active) ? target.fedExposure : null;
  const sessionKey = cid ? ('conv:' + cid) : (pid > 0 ? ('pid:' + pid) : '');

  const resolveHostPrincipalId = h => {
    if (!h) return '';
    const pidRaw = String(h.principal_id || '').trim().toLowerCase();
    if (/^host:[0-9a-f]{64}$/.test(pidRaw)) return pidRaw;
    const fpRaw = String(h.host_fp || '').trim().toLowerCase();
    if (/^[0-9a-f]{64}$/.test(fpRaw)) return 'host:' + fpRaw;
    return '';
  };

  const handleExpPrivilegedError = async err => {
    const card = buildFedErrorRecoveryCard(err);
    if (card.code === 'ui_nonce_expired') {
      store.fed.inlineAlert = card;
      if (typeof openConfirmDialog === 'function') {
        const reloadNow = await openConfirmDialog({
          title: '安全会话已过期',
          message: '当前页面的安全凭证（UI Nonce）已过期或服务端已重启，刷新页面即可恢复跨主机暴露策略配置。',
          confirmText: '立即刷新页面',
          cancelText: '稍后',
          danger: false
        });
        if (reloadNow && typeof window !== 'undefined' && window.location) {
          window.location.reload();
        }
      } else {
        showToast('安全会话已过期，请刷新页面后重试');
      }
      return card;
    }
    showToast(card.title + '：' + card.detail);
    return card;
  };

  const initPrincipals = new Set();
  if (existing && Array.isArray(existing.allowed_principals)) {
    for (const p of existing.allowed_principals) {
      const low = String(p || '').trim().toLowerCase();
      if (/^host:[0-9a-f]{64}$/.test(low)) initPrincipals.add(low);
      else if (/^[0-9a-f]{64}$/.test(low)) initPrincipals.add('host:' + low);
    }
  }

  const form = {
    enabled: !!existing,
    tier: existing ? (existing.tier || 'read_only') : 'read_only',
    ttlHours: 2,
    ttlTouched: !existing,
    sessionLifetime: existing ? !!existing.session_lifetime : true,
    principalMode: (existing && Array.isArray(existing.allowed_principals) && existing.allowed_principals.length > 0) ? 'selected' : 'all',
    selectedPrincipals: initPrincipals,
    roots: (existing && Array.isArray(existing.allowed_roots) && existing.allowed_roots.length > 0)
      ? existing.allowed_roots.slice()
      : (target && target.cwd ? [target.cwd] : []),
    unsafeSoftOptIn: existing ? !!existing.unsafe_soft_cli : false
  };
  if (!hardHook) form.tier = 'read_only';

  let modalEl = null;
  let hookInstallErr = false;

  const hosts = store.fed.hosts || [];
  const labelSeg = (target && target.alias ? ('@' + target.alias) : (shortConvId(cid) || ('PID ' + pid))) + ' · ' + provider;

  function renderForm() {
    if (!modalEl) return;
    const mount = modalEl.querySelector('#fedExpMount');
    if (!mount) return;

    const rem = existing ? formatFedExposureRemaining(existing.expires_at_ms) : null;
    const max24Reached = existing && (existing.expires_at_ms - Date.now() >= 23.5 * 3600 * 1000);

    let html = '';
    if (existing && rem && !rem.expired) {
      const expClock = formatShortClock(new Date(existing.expires_at_ms).toISOString());
      html += '<div class="fed-exp-status-bar">'
        + '<div class="fed-exp-status-left">'
        + renderFedExposurePillHtml(existing, { clickable: false, headerMode: true })
        + '<span class="fed-exp-cd tabular">剩余 ' + escapeHtml(rem.text) + (expClock ? (' · ' + expClock + ' 自动关闭') : '') + '</span>'
        + '</div>'
        + '<div class="fed-exp-status-acts">'
        + '<button type="button" class="btn-secondary sm" data-exp-act="renew"' + (max24Reached ? ' disabled title="已达 24h 上限"' : '') + '>+2小时续期</button>'
        + '<button type="button" class="btn-danger-outline sm" data-exp-act="revoke">立即收回</button>'
        + '</div></div>';
    }

    if (hookInstallErr) {
      html += '<div class="fed-soft-warn">'
        + '<div class="fed-soft-warn-title">' + FED_SVG_WARN + '<span>未检测到 iFlyTerm 工具级硬护栏 Hook（hook_not_installed）</span></div>'
        + '<div class="fed-soft-warn-sub">请先在本机终端运行 <code>iflyterm hook install</code> 后重试开启跨机暴露。</div>'
        + '<button type="button" class="btn-secondary sm" data-exp-act="copy-hook-install">复制 iflyterm hook install</button>'
        + '</div>';
    }

    if (!hardHook) {
      html += '<div class="fed-soft-warn">'
        + '<div class="fed-soft-warn-title">' + FED_SVG_WARN + '<span>当前会话使用 ' + escapeHtml(provider) + '（无 PreToolUse 工具级硬拦截）</span></div>'
        + '<div class="fed-soft-warn-sub">默认禁止开启跨机暴露，且永不允许开启「受控任务」档位。</div>'
        + '</div>';
    }

    html += '<label class="fed-switch-card">'
      + '<div class="fed-switch-text">'
      + '<div class="fed-switch-title">允许远端主机接入此会话</div>'
      + '<div class="fed-switch-sub">开启后仅对下方允许列表中的已配对主机可见；执行 /clear 后自动关闭暴露窗口。</div>'
      + '</div>'
      + '<input type="checkbox" id="fedExpToggle"' + (form.enabled ? ' checked' : '') + '>'
      + '</label>';

    if (form.enabled) {
      html += '<div class="fed-section-label">权限档位（一期仅支持两档）</div>'
        + '<div class="fed-tier-grid">'
        + '<button type="button" class="fed-tier-card' + (form.tier === 'read_only' ? ' active' : '') + '" data-exp-tier="read_only">'
        + '<div class="fed-tier-head"><span>只读协作（read_only）</span><span class="fed-mini-tag blue">推荐</span></div>'
        + '<div class="fed-tier-desc">仅允许读取工作区代码与检索文件，严格白名单拦截写文件、Shell 与未知 MCP；禁止同机转发。</div>'
        + '</button>'
        + '<button type="button" class="fed-tier-card' + (form.tier === 'controlled_task' ? ' active' : '') + (!hardHook ? ' disabled' : '') + '" data-exp-tier="controlled_task"' + (!hardHook ? ' disabled' : '') + '>'
        + '<div class="fed-tier-head"><span>受控任务（controlled_task）</span>' + (!hardHook ? '<span class="fed-mini-tag red">当前 CLI 不支持</span>' : '<span class="fed-mini-tag amber">目录围栏</span>') + '</div>'
        + '<div class="fed-tier-desc">允许在目录围栏内编辑代码与执行受控构建/测试；硬拦截系统凭证、Hook/守护配置、高危 Shell 及越界读写。</div>'
        + '</button>'
        + '</div>';

      if (!hardHook) {
        html += '<label class="fed-soft-optin">'
          + '<input type="checkbox" id="fedSoftOptIn"' + (form.unsafeSoftOptIn ? ' checked' : '') + '>'
          + '<span>我知晓此 CLI 缺乏工具级硬拦截，仅依赖提示词边界软约束，仍要开启只读暴露（--unsafe-soft-cli）</span>'
          + '</label>';
      }

      html += '<div class="fed-section-label">有效窗口（TTL，上限 24 小时）</div>'
        + '<div class="fed-ttl-row">'
        + [
          { h: 0.5, label: '30 分钟' },
          { h: 2, label: '2 小时（默认）' },
          { h: 8, label: '8 小时' },
          { h: 24, label: '24 小时（上限）' }
        ].map(opt =>
          '<button type="button" class="fed-ttl-chip' + (form.ttlTouched && form.ttlHours === opt.h ? ' active' : '') + '" data-exp-ttl="' + opt.h + '">' + opt.label + '</button>'
        ).join('')
        + '</div>'
        + (existing && !form.ttlTouched ? '<div class="fed-hint-line">未重选时长时，保存将保留原有到期时间。</div>' : '')
        + '<label class="fed-check-row">'
        + '<input type="checkbox" id="fedSessionLifetime"' + (form.sessionLifetime ? ' checked' : '') + '>'
        + '<span>终端退出或 /clear 时自动销毁此暴露窗口（session_lifetime）</span>'
        + '</label>';

      html += '<div class="fed-section-label">工作区目录围栏（AllowedRoots）</div>'
        + '<div class="fed-roots-box">'
        + (form.roots.length > 0
          ? form.roots.map((r, rIdx) => '<span class="fed-root-chip mono" title="' + escapeHtml(r) + '">' + FED_SVG_FOLDER + '<span>' + escapeHtml(middleTruncatePath(r, 44)) + '</span><button type="button" class="fed-root-rm" data-exp-rm-root="' + rIdx + '" aria-label="移除目录">×</button></span>').join('')
          : '<span class="fed-empty-sub">未识别工作区目录，请手动输入允许目录</span>')
        + '</div>'
        + '<div class="fed-root-add-row">'
        + '<input type="text" class="fed-search-input" id="fedRootInput" placeholder="可选：补充允许访问的绝对路径..." autocomplete="off">'
        + '<button type="button" class="btn-secondary sm" data-exp-act="add-root">添加</button>'
        + '</div>'
        + '<div class="fed-hint-line">跨机任务仅可访问围栏目录内文件，.ssh / .env / wt-mirror 等敏感路径永久硬屏蔽。</div>';

      html += '<div class="fed-section-label">允许接入的来源主机</div>'
        + '<div class="fed-principal-mode">'
        + '<label><input type="radio" name="fedPrincMode" value="all"' + (form.principalMode === 'all' ? ' checked' : '') + '> 所有已配对的自有主机（' + hosts.length + ' 台）</label>'
        + '<label><input type="radio" name="fedPrincMode" value="selected"' + (form.principalMode === 'selected' ? ' checked' : '') + '> 仅指定主机</label>'
        + '</div>';
      if (form.principalMode === 'selected') {
        if (hosts.length === 0) {
          html += '<div class="fed-field-err">当前暂无已配对主机，请先前往「跨主机协同与互信」完成 CLI 配对。</div>';
        } else {
          html += '<div class="fed-principal-list">' + hosts.map(h => {
            const princId = resolveHostPrincipalId(h);
            const checked = !!princId && form.selectedPrincipals.has(princId);
            const disabledAttr = princId ? '' : ' disabled';
            const missingHint = princId ? '' : ' <span class="fed-field-err">（缺少完整指纹，请刷新主机列表）</span>';
            return '<label class="fed-check-row"><input type="checkbox" data-princ-id="' + escapeHtml(princId) + '"' + (checked ? ' checked' : '') + disabledAttr + '> <span class="mono">@' + escapeHtml(h.handle) + '</span> <span class="fed-host-label">' + escapeHtml(h.host_label || '') + '</span>' + missingHint + '</label>';
          }).join('') + '</div>';
        }
      }
    }

    html += '<div class="fed-strict-lock">'
      + FED_SVG_LOCK
      + '<span>出站隐私脱敏：强校验（strict · 不可关闭） · 单条上限 64 KiB · 最大跳数 3</span>'
      + '</div>';

    if (onOpenAudit) {
      html += '<div class="fed-exp-audit-link"><button type="button" class="msg-act-link" data-exp-act="open-audit">查看跨机审计记录 →</button></div>';
    }

    mount.innerHTML = html;

    const saveDisabled = form.enabled && (
      (!hardHook && !form.unsafeSoftOptIn) ||
      (form.principalMode === 'selected' && form.selectedPrincipals.size === 0)
    );
    const saveBtn = modalEl.querySelector('#btnFedExpSave');
    if (saveBtn) {
      saveBtn.disabled = saveDisabled;
      saveBtn.textContent = !form.enabled
        ? (existing ? '确认关闭暴露' : '关闭')
        : (existing ? '保存修改' : '开启跨机接入');
    }

    bindExpEvents(mount);
  }

  function bindExpEvents(mount) {
    const toggle = mount.querySelector('#fedExpToggle');
    if (toggle) {
      toggle.onchange = () => {
        form.enabled = !!toggle.checked;
        renderForm();
      };
    }
    mount.querySelectorAll('[data-exp-tier]').forEach(btn => {
      btn.onclick = () => {
        if (btn.disabled) return;
        form.tier = btn.dataset.expTier;
        renderForm();
      };
    });
    const softChk = mount.querySelector('#fedSoftOptIn');
    if (softChk) {
      softChk.onchange = () => {
        form.unsafeSoftOptIn = !!softChk.checked;
        renderForm();
      };
    }
    mount.querySelectorAll('[data-exp-ttl]').forEach(btn => {
      btn.onclick = () => {
        form.ttlHours = Number(btn.dataset.expTtl || 2);
        form.ttlTouched = true;
        renderForm();
      };
    });
    mount.querySelectorAll('[data-exp-rm-root]').forEach(btn => {
      btn.onclick = () => {
        const idx = Number(btn.dataset.expRmRoot);
        if (idx >= 0 && idx < form.roots.length) {
          form.roots.splice(idx, 1);
          renderForm();
        }
      };
    });
    const lifeChk = mount.querySelector('#fedSessionLifetime');
    if (lifeChk) {
      lifeChk.onchange = () => { form.sessionLifetime = !!lifeChk.checked; };
    }
    mount.querySelectorAll('input[name="fedPrincMode"]').forEach(r => {
      r.onchange = () => {
        form.principalMode = r.value;
        renderForm();
      };
    });
    mount.querySelectorAll('[data-princ-id]').forEach(chk => {
      chk.onchange = () => {
        const pid = String(chk.dataset.princId || '').trim().toLowerCase();
        if (!pid) return;
        if (chk.checked) form.selectedPrincipals.add(pid);
        else form.selectedPrincipals.delete(pid);
        renderForm();
      };
    });
    mount.querySelectorAll('[data-exp-act]').forEach(btn => {
      btn.onclick = async () => {
        const act = btn.dataset.expAct;
        if (act === 'copy-hook-install') {
          if (copyText) await copyText('iflyterm hook install');
          showToast('已复制：iflyterm hook install');
        } else if (act === 'add-root') {
          const inp = mount.querySelector('#fedRootInput');
          const v = String((inp && inp.value) || '').trim();
          if (v && !form.roots.includes(v)) {
            form.roots.push(v);
            renderForm();
          }
        } else if (act === 'open-audit') {
          closeModal();
          if (onOpenAudit) onOpenAudit();
        } else if (act === 'revoke' && existing) {
          try {
            await revokeFedExposure(existing.grant_id || sessionKey);
            showToast('已收回该会话的跨机接入权限');
            closeModal();
            if (onExposureChanged) await onExposureChanged();
          } catch (err) {
            await handleExpPrivilegedError(err);
          }
        } else if (act === 'renew' && existing) {
          const nextExp = Math.min(Date.now() + 24 * 3600 * 1000, Math.max(Date.now(), existing.expires_at_ms) + 2 * 3600 * 1000);
          try {
            await saveFedExposure({
              session_key: sessionKey,
              tier: existing.tier,
              expires_at_ms: nextExp,
              session_lifetime: !!existing.session_lifetime,
              allowed_roots: existing.allowed_roots || form.roots,
              allowed_principals: existing.allowed_principals || [],
              unsafe_soft_cli: !!existing.unsafe_soft_cli
            });
            showToast('已续期 2 小时');
            closeModal();
            if (onExposureChanged) await onExposureChanged();
          } catch (err) {
            await handleExpPrivilegedError(err);
          }
        }
      };
    });
  }

  async function submitSave() {
    if (!form.enabled) {
      if (existing) {
        try {
          await revokeFedExposure(existing.grant_id || sessionKey);
          showToast('已收回该会话的跨机接入权限');
          closeModal();
          if (onExposureChanged) await onExposureChanged();
        } catch (err) {
          await handleExpPrivilegedError(err);
        }
      } else {
        closeModal();
      }
      return;
    }

    if (!hardHook) {
      const ok = await openConfirmDialog({
        title: '高风险确认：开启软约束只读暴露',
        message: '当前会话使用 ' + provider + '，缺乏 PreToolUse 工具级硬拦截，仅依赖提示词边界软约束。确认开启只读跨机暴露并在会话上显示红标警告？',
        confirmText: '确认开启软约束暴露',
        danger: true
      });
      if (!ok) return;
    }

    hookInstallErr = false;
    const expiresAtMs = (existing && !form.ttlTouched && existing.expires_at_ms > Date.now())
      ? existing.expires_at_ms
      : (Date.now() + Math.round(form.ttlHours * 3600 * 1000));
    const payload = {
      session_key: sessionKey,
      tier: hardHook ? form.tier : 'read_only',
      expires_at_ms: expiresAtMs,
      session_lifetime: !!form.sessionLifetime,
      allowed_roots: form.roots,
      unsafe_soft_cli: !hardHook && !!form.unsafeSoftOptIn
    };
    if (form.principalMode === 'selected' && form.selectedPrincipals.size > 0) {
      payload.allowed_principals = Array.from(form.selectedPrincipals).filter(p => /^host:[0-9a-f]{64}$/.test(p));
    }

    try {
      await saveFedExposure(payload);
      showToast('已保存该会话的跨机接入策略');
      closeModal();
      if (onExposureChanged) await onExposureChanged();
    } catch (err) {
      const card = buildFedErrorRecoveryCard(err);
      if (card.code === 'hook_not_installed') {
        hookInstallErr = true;
        renderForm();
        return;
      }
      await handleExpPrivilegedError(err);
    }
  }

  const footHtml = (existing ? '<button type="button" class="btn-danger-outline" id="btnFedExpRevokeFoot">一键收回</button>' : '')
    + '<button type="button" class="btn-secondary" id="btnFedExpCancel">取消</button>'
    + '<button type="button" class="btn-primary" id="btnFedExpSave">开启跨机接入</button>';

  openModal({
    title: '跨机接入设置',
    subtitle: labelSeg,
    cardClass: 'fed-exp-modal',
    bodyHtml: '<div id="fedExpMount"></div>',
    footHtml,
    onMount: root => {
      modalEl = root;
      renderForm();
      const cancelBtn = root.querySelector('#btnFedExpCancel');
      if (cancelBtn) cancelBtn.onclick = closeModal;
      const saveBtn = root.querySelector('#btnFedExpSave');
      if (saveBtn) saveBtn.onclick = submitSave;
      const revBtn = root.querySelector('#btnFedExpRevokeFoot');
      if (revBtn && existing) {
        revBtn.onclick = async () => {
          try {
            await revokeFedExposure(existing.grant_id || sessionKey);
            showToast('已收回该会话的跨机接入权限');
            closeModal();
            if (onExposureChanged) await onExposureChanged();
          } catch (err) {
            await handleExpPrivilegedError(err);
          }
        };
      }
    }
  });
}

// Helper for fetching remote exposed sessions with 10s local cache for @host/ Stage 2 completion.
export async function getCachedRemoteFedSessions(store, handle, forceRefresh = false) {
  const key = String(handle || '').toLowerCase();
  const cache = store && store.fed && store.fed.remoteSessionsCache;
  if (!forceRefresh && cache && cache.has(key)) {
    const ent = cache.get(key);
    if (Date.now() - ent.at < 10000) return ent;
  }
  try {
    const resp = await fetchFedHostSessions(handle);
    const ent = {
      at: Date.now(),
      transport: (resp && resp.transport) || '',
      sessions: Array.isArray(resp && resp.sessions) ? resp.sessions : [],
      error: ''
    };
    if (cache) cache.set(key, ent);
    return ent;
  } catch (err) {
    const ent = {
      at: Date.now(),
      transport: '',
      sessions: [],
      error: (err && err.message) || '查询远端会话失败'
    };
    if (cache) cache.set(key, ent);
    return ent;
  }
}

export async function triggerFedForceTakeover({ wtPid, openConfirmDialog, showToast, store, onDone }) {
  if (!wtPid) return;
  const ok = await openConfirmDialog({
    title: '强制终止并接管当前会话',
    message: '将立即向本会话发送中断信号（Ctrl-C）、关闭当前跨机受控任务并解除护栏。确认接管？',
    confirmText: '确认终止并接管',
    danger: true
  });
  if (!ok) return;
  try {
    await forceTakeoverFedTurn(wtPid);
    showToast('已强制终止跨机任务并恢复本地控制权');
    if (onDone) await onDone();
  } catch (err) {
    const card = buildFedErrorRecoveryCard(err);
    if (card.code === 'ui_nonce_expired') {
      if (store && store.fed) {
        store.fed.inlineAlert = card;
      }
      if (typeof openConfirmDialog === 'function') {
        const reloadNow = await openConfirmDialog({
          title: '安全会话已过期',
          message: '当前页面的安全凭证（UI Nonce）已过期或服务端已重启，刷新页面即可恢复强制接管操作。',
          confirmText: '立即刷新页面',
          cancelText: '稍后',
          danger: false
        });
        if (reloadNow && typeof window !== 'undefined' && window.location) {
          window.location.reload();
        }
        return;
      }
    }
    showToast(card.title + '：' + card.detail);
  }
}

export async function pollFedJobRecord(store, reqId) {
  const job = (store.fed.recentJobs || []).find(j => j.reqId === reqId);
  const resp = await fetchFedReqStatus(reqId, job ? job.hostHandle : '');
  const rec = resp && resp.req;
  if (rec && job) {
    job.state = rec.state || job.state;
    if (rec.result_body) job.resultBody = rec.result_body;
    if (rec.result_redactions) job.redactions = rec.result_redactions;
    if (rec.error_code) job.errorCode = rec.error_code;
    if (rec.created_at_ms && rec.updated_at_ms && rec.updated_at_ms > rec.created_at_ms) {
      job.elapsedSec = Math.max(1, Math.round((rec.updated_at_ms - rec.created_at_ms) / 1000));
    }
  }
  return rec;
}

export async function cancelFedJobRecord(store, reqId) {
  const job = (store.fed.recentJobs || []).find(j => j.reqId === reqId);
  await cancelFedReq(reqId, job ? job.hostHandle : '');
  if (job) job.state = 'CLOSED';
}
