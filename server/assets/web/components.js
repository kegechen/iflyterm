// UI rendering components for iFlyTerm Web Chat (Sidebar, Messages, Pending Cards, Composer Trays, Modals).

import {
  escapeHtml,
  renderMarkdown,
  parseUserMessageMeta,
  highlightAliasMentionsHtml,
  extractAssistantFiles,
  isImageFilePath,
  isPreviewableFilePath,
  highlightSearchHtml,
  formatFileSize,
  formatRelativeTime,
  formatTimeDividerLabel,
  formatShortClock,
  shortConvId,
  middleTruncatePath
} from './markdown.js';
import { fileDownloadUrl } from './api.js';
import { setBoundedMap, isAStudioItem } from './store.js';
import {
  parseAgentProtocolMessage,
  renderAgentProtocolCardHtml
} from './agent_protocol.js';
import {
  renderFedExposurePillHtml,
  parseInboundFedMessage,
  renderInboundFedHeaderHtml,
  highlightCrossHostMentionsHtml,
  FED_SVG_GLOBE
} from './fed.js';
import {
  W3_SVG_DOCTOR_SHIELD,
  W3_SVG_ROUNDTABLE,
  renderFourStateAttentionBarHtml,
  renderCommandDashboardHtml,
  isStatusFilterMatch,
  buildMemberRoundtableChipModel,
  stripRoundtableMachineNoise,
  buildToolGroupThreeSegmentSummary,
  sortToolsErrorsFirst,
  formatThinkingDurationSec,
  formatThinkingElapsedSec,
  extractThinkingPeekText
} from './wave3_panels.js';

// Monochrome inline SVGs (zero bare color emojis; inherit currentColor for Light/Dark WCAG AA).
export const UI_SVG_PIN = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 17v5"/><path d="M9 10.76a2 2 0 0 1-1.11 1.79l-1.78.9A2 2 0 0 0 5 15.24V16a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1v-.76a2 2 0 0 0-1.11-1.79l-1.78-.9A2 2 0 0 1 15 10.76V7a1 1 0 0 1 1-1 1 1 0 0 0 1-1V4a1 1 0 0 0-1-1H8a1 1 0 0 0-1 1v1a1 1 0 0 0 1 1 1 1 0 0 1 1 1z"/></svg>';
export const UI_SVG_LOCK = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="11" width="18" height="11" rx="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/></svg>';
export const UI_SVG_KEY = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="7.5" cy="15.5" r="5.5"/><path d="m21 2-9.6 9.6"/><path d="m15.5 7.5 3 3L22 7l-3-3"/></svg>';
export const UI_SVG_SHIELD = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/></svg>';
export const UI_SVG_HAND = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><path d="M9.09 9a3 3 0 0 1 5.83 1c0 2-3 3-3 3"/><line x1="12" y1="17" x2="12.01" y2="17"/></svg>';
export const UI_SVG_HAMMER = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m15 12-8.5 8.5c-.83.83-2.17.83-3 0 0 0 0 0 0 0a2.12 2.12 0 0 1 0-3L12 9"/><path d="M17.64 15 22 10.64"/><path d="m20.91 11.7-1.25-1.25c-.6-.6-.93-1.4-.93-2.25v-.86L16.01 4.6a5.56 5.56 0 0 0-3.94-1.64H9l.92.82A6.18 6.18 0 0 1 12 8.4v1.56l2 2h2.47l2.26 1.91"/></svg>';
export const UI_SVG_CLOUD = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M17.5 19H9a7 7 0 1 1 6.71-9h1.79a4.5 4.5 0 1 1 0 9Z"/></svg>';
export const UI_SVG_BOLT = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M13 2L3 14h9l-1 8 10-12h-9l1-8z"/></svg>';
export const UI_SVG_GEAR = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"/></svg>';
export const UI_SVG_CLOCK = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/></svg>';
export const UI_SVG_FOLDER = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/></svg>';
export const UI_SVG_FILE = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><polyline points="14 2 14 8 20 8"/></svg>';
export const UI_SVG_MIC = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 1a3 3 0 0 0-3 3v8a3 3 0 0 0 6 0V4a3 3 0 0 0-3-3z"/><path d="M19 10v2a7 7 0 0 1-14 0v-2"/><line x1="12" y1="19" x2="12" y2="23"/><line x1="8" y1="23" x2="16" y2="23"/></svg>';
export const UI_SVG_IMAGE = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="18" height="18" rx="2"/><circle cx="8.5" cy="8.5" r="1.5"/><polyline points="21 15 16 10 5 21"/></svg>';
export const UI_SVG_WARN = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0z"/><line x1="12" y1="9" x2="12" y2="13"/><line x1="12" y1="17" x2="12.01" y2="17"/></svg>';
export const UI_SVG_CHECK = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="20 6 9 17 4 12"/></svg>';
export const UI_SVG_CROSS = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><line x1="18" y1="6" x2="6" y2="18"/><line x1="6" y1="6" x2="18" y2="18"/></svg>';
export const UI_SVG_RUN = '<svg class="ui-svg ui-svg-spin" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" aria-hidden="true"><path d="M21 12a9 9 0 1 1-6.219-8.56"/></svg>';
export const UI_SVG_BOX_CHECK = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="18" height="18" rx="3"/><polyline points="8 12 11 15 16 9"/></svg>';
export const UI_SVG_BOX_EMPTY = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="18" height="18" rx="3"/></svg>';
export const UI_SVG_REFRESH = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="23 4 23 10 17 10"/><path d="M20.49 15a9 9 0 1 1-2.12-9.36L23 10"/></svg>';
export const UI_SVG_TAG = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20.59 13.41l-7.17 7.17a2 2 0 0 1-2.83 0L2 12V2h10l8.59 8.59a2 2 0 0 1 0 2.82z"/><line x1="7" y1="7" x2="7.01" y2="7"/></svg>';
export const UI_SVG_USER = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2"/><circle cx="12" cy="7" r="4"/></svg>';
export const UI_SVG_CHAT = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/></svg>';
export const UI_SVG_SEARCH = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="11" cy="11" r="8"/><line x1="21" y1="21" x2="16.65" y2="16.65"/></svg>';
export const UI_SVG_SPARKLE = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3l1.9 5.1L19 10l-5.1 1.9L12 17l-1.9-5.1L5 10l5.1-1.9L12 3z"/></svg>';
export const UI_SVG_BOT = '<svg class="ui-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="8" width="18" height="12" rx="2"/><path d="M12 8V4H8"/><line x1="9" y1="14" x2="9.01" y2="14"/><line x1="15" y1="14" x2="15.01" y2="14"/></svg>';

// Cross-day aware message bubble timestamp: HH:MM for today, MM/DD HH:MM same year, YYYY/MM/DD HH:MM cross year.
export function formatMessageBubbleClock(iso, nowMs = Date.now()) {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const now = new Date(nowMs);
  const pad = n => (n < 10 ? '0' + n : '' + n);
  const hm = pad(d.getHours()) + ':' + pad(d.getMinutes());
  if (d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()) {
    return hm;
  }
  const md = pad(d.getMonth() + 1) + '/' + pad(d.getDate());
  if (d.getFullYear() === now.getFullYear()) {
    return md + ' ' + hm;
  }
  return d.getFullYear() + '/' + md + ' ' + hm;
}

// Timestamp with seconds (HH:MM:SS today, MM/DD HH:MM:SS same year, YYYY/MM/DD HH:MM:SS cross year).
export function formatClockWithSeconds(ts, nowMs = Date.now()) {
  if (!ts) return '';
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return '';
  const now = new Date(nowMs);
  const pad = n => (n < 10 ? '0' + n : '' + n);
  const hms = pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds());
  if (d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()) {
    return hms;
  }
  const md = pad(d.getMonth() + 1) + '/' + pad(d.getDate());
  if (d.getFullYear() === now.getFullYear()) {
    return md + ' ' + hms;
  }
  return d.getFullYear() + '/' + md + ' ' + hms;
}

// Metric severity thresholds aligned to W1-E spec: <80% normal, 80-91.9% warn (amber), >=92% critical (red).
export function classifyMetricLevel(percent) {
  const n = Number(percent);
  if (!Number.isFinite(n) || n < 80) return 'normal';
  if (n < 92) return 'warn';
  return 'critical';
}

export function formatBytesGB(bytes) {
  const n = Number(bytes);
  if (!Number.isFinite(n) || n <= 0) return '0.0 GB';
  const gb = n / (1024 * 1024 * 1024);
  return gb >= 100 ? (Math.round(gb) + ' GB') : (gb.toFixed(1) + ' GB');
}

export function formatHostUptime(uptimeSec) {
  const sec = Math.floor(Number(uptimeSec || 0));
  if (!Number.isFinite(sec) || sec <= 0) return '刚刚启动';
  const days = Math.floor(sec / 86400);
  const hrs = Math.floor((sec % 86400) / 3600);
  const mins = Math.floor((sec % 3600) / 60);
  if (days > 0) return '运行 ' + days + ' 天 ' + hrs + ' 小时';
  if (hrs > 0) return '运行 ' + hrs + ' 小时 ' + mins + ' 分钟';
  return '运行 ' + Math.max(1, mins) + ' 分钟';
}

export function formatUpdateChannelSource(updatedBy) {
  const s = String(updatedBy || '').trim().toLowerCase();
  if (!s) return '';
  if (s === 'mobile_sync') return '由手机端同步';
  if (s === 'web_ui') return '由电脑网页设置';
  if (s === 'cli') return '由命令行设置';
  return '本机配置';
}

export function renderUpdateChannelSettingControlHtml({
  channel = 'stable',
  locked = false,
  isRemoteWeb = false,
  localDesktop = false,
  unsupported = false,
  forbidden = false,
  loading = false,
  saving = false,
  version = '',
  updatedBy = ''
} = {}) {
  const normChan = String(channel || '').trim().toLowerCase() === 'beta' ? 'beta' : 'stable';
  const isBeta = normChan === 'beta';
  const rawVer = String(version || '').trim();
  const verDisp = rawVer ? (/^v/i.test(rawVer) ? rawVer : ('v' + rawVer)) : '';
  const srcLabel = formatUpdateChannelSource(updatedBy);

  if (loading) {
    return {
      descText: '读取电脑端更新通道配置中…',
      controlHtml: '<span class="update-channel-badge is-stable">加载中</span>'
    };
  }
  if (unsupported) {
    return {
      descText: '当前电脑端版本暂不支持切换更新通道，请升级电脑端后重试',
      controlHtml: '<span class="update-channel-badge is-stable">正式版</span>'
    };
  }
  if (locked) {
    const label = isBeta ? '体验版 · 已锁定' : '正式版 · 已锁定';
    return {
      descText: '已由电脑端环境变量锁定，如需修改请在电脑调整环境变量后重启服务',
      controlHtml: '<span class="update-channel-badge is-locked" title="已由电脑端环境变量锁定">'
        + UI_SVG_LOCK + '<span>' + escapeHtml(label) + '</span></span>'
    };
  }
  if (isRemoteWeb || !localDesktop || forbidden) {
    const badgeCls = isBeta ? 'is-beta' : 'is-stable';
    const badgeText = isBeta ? '体验版 (Beta)' : '正式版';
    const prefix = isRemoteWeb
      ? '当前为公网网页访问，仅支持查看；如需切换请在本机浏览器或已配对手机 App 操作'
      : '当前为远程访问，仅支持查看；如需切换请在本机浏览器或已配对手机 App 操作';
    const extra = [verDisp ? ('当前版本 ' + verDisp) : '', srcLabel].filter(Boolean).join(' · ');
    return {
      descText: extra ? (extra + ' · ' + prefix) : prefix,
      controlHtml: '<span class="update-channel-badge ' + badgeCls + '">' + escapeHtml(badgeText) + '</span>'
    };
  }
  const descParts = [];
  if (verDisp) descParts.push('当前版本 ' + verDisp);
  if (srcLabel) descParts.push(srcLabel);
  descParts.push('体验版可提前接收 Beta 预发布更新，异常自动回退');
  const disAttr = saving ? ' disabled' : '';
  return {
    descText: descParts.join(' · '),
    controlHtml: '<div class="chip-row update-channel-seg" role="group" aria-label="电脑端更新通道">'
      + '<button type="button" class="chip-btn' + (!isBeta ? ' active' : '') + '" data-uc-val="stable" aria-pressed="' + (!isBeta ? 'true' : 'false') + '"' + disAttr + '>正式版</button>'
      + '<button type="button" class="chip-btn' + (isBeta ? ' active' : '') + '" data-uc-val="beta" aria-pressed="' + (isBeta ? 'true' : 'false') + '"' + disAttr + '>体验版 (Beta)</button>'
      + '</div>'
  };
}

export function renderHostStatusPopoverHtml({
  connState = 'ok',
  host = {},
  activeCount = 0,
  historyCount = 0,
  wsStatus = 'idle',
  isRemoteWeb = false,
  remoteSession = null,
  metricsState = { status: 'idle', data: null, error: '', unsupported: false, fetchedAt: 0 },
  refreshCooldown = false
} = {}) {
  const normalizedConn = (connState === 'ok')
    ? (isRemoteWeb ? 'relay' : 'direct')
    : connState;
  const isOnline = normalizedConn === 'direct' || normalizedConn === 'relay';
  const stateMap = {
    direct: { cls: 'direct', title: '已直连', desc: '本机服务端在线运行' },
    relay: { cls: 'relay', title: '中转已连接', desc: '公网中转隧道在线' },
    connecting: { cls: 'connecting', title: '正在连接…', desc: '正在建立与主机的实时连接' },
    offline: { cls: 'offline', title: '主机离线', desc: isRemoteWeb ? '目标电脑暂时离线或网络中断' : '浏览器当前处于离线状态' },
    error: { cls: 'error', title: '连接异常', desc: host.lastError || '无法访问服务端接口，正在重试' }
  };
  const st = stateMap[normalizedConn] || stateMap.error;
  const hostName = String(host.name || 'iFlyTerm');
  const osBadge = String((metricsState.data && metricsState.data.host_os) || host.os || 'PC').toUpperCase();
  const archStr = (metricsState.data && metricsState.data.arch) ? ('/' + String(metricsState.data.arch)) : '';
  const rawVer = String((metricsState.data && metricsState.data.server_version) || host.version || '');
  const verStr = rawVer ? (/^v/i.test(rawVer) ? rawVer : ('v' + rawVer)) : '';
  const isBetaChannel = Boolean(host && host.updateChannel === 'beta');

  // Layer 1: Hero status card
  let html = '<div class="host-pop-wrap">'
    + '<div class="host-pop-hero state-' + st.cls + '">'
    + '<div class="host-pop-hero-top">'
    + '<span class="conn-dot ' + st.cls + '" aria-hidden="true"></span>'
    + '<span class="host-pop-state-title">' + escapeHtml(st.title) + '</span>'
    + (verStr ? '<span class="host-pop-ver mono">' + escapeHtml(verStr) + '</span>' : '')
    + (isBetaChannel ? '<span class="update-channel-badge is-beta" title="电脑端更新通道：体验版（Beta）">Beta</span>' : '')
    + '</div>'
    + '<div class="host-pop-hero-sub">' + escapeHtml(st.desc) + '</div>'
    + '<div class="host-pop-hero-meta">'
    + '<span class="host-os-badge">' + escapeHtml(osBadge + archStr) + '</span>'
    + '<span class="host-pop-name">' + escapeHtml(hostName) + '</span>'
    + '<span class="host-pop-sess">' + Number(activeCount) + ' 活跃 · ' + Number(historyCount) + ' 历史</span>'
    + '</div>'
    + '</div>';

  // Layer 2: On-demand CPU & Memory dual meter card
  const isLoadingMetrics = metricsState.status === 'loading';
  const refreshIconHtml = isLoadingMetrics ? UI_SVG_RUN : UI_SVG_REFRESH;
  html += '<div class="host-pop-metrics">'
    + '<div class="host-pop-metrics-head">'
    + '<span class="host-pop-section-title">实时主机负载</span>'
    + '<button type="button" class="host-pop-refresh-btn' + (isLoadingMetrics ? ' is-loading' : '') + '" data-host-pop="refresh-metrics"'
    + (!isOnline || isLoadingMetrics || refreshCooldown ? ' disabled' : '')
    + ' title="手动刷新主机 CPU 与内存指标">'
    + refreshIconHtml + '<span>' + (isLoadingMetrics ? '获取中…' : '刷新') + '</span></button>'
    + '</div>';

  if (!isOnline) {
    html += '<div class="host-pop-metrics-muted">连接恢复后可按需查看 CPU 与内存使用率</div>';
  } else if (isLoadingMetrics && !metricsState.data) {
    html += '<div class="host-pop-skel" role="status" aria-live="polite">'
      + '<div class="host-pop-loading-text">正在获取主机负载…</div>'
      + '<div class="host-pop-skel-row"><span class="host-pop-skel-bar w45"></span><span class="host-pop-skel-bar w25"></span></div>'
      + '<div class="host-pop-skel-track"></div>'
      + '<div class="host-pop-skel-row"><span class="host-pop-skel-bar w45"></span><span class="host-pop-skel-bar w35"></span></div>'
      + '<div class="host-pop-skel-track"></div>'
      + '</div>';
  } else if (metricsState.unsupported) {
    html += '<div class="host-pop-metrics-muted">当前服务端版本暂不支持实时性能指标接口</div>';
  } else if (metricsState.status === 'error' && !metricsState.data) {
    html += '<div class="host-pop-metrics-err">'
      + '<span>' + escapeHtml(metricsState.error || '指标获取失败') + '</span>'
      + '<button type="button" class="mini-btn host-pop-retry-btn" data-host-pop="refresh-metrics">重试</button>'
      + '</div>';
  } else if (metricsState.data) {
    const m = metricsState.data;
    const cpuPct = Math.max(0, Math.min(100, Number(m.cpu_percent || 0)));
    const memPct = Math.max(0, Math.min(100, Number(m.mem_percent || 0)));
    const cpuLvl = classifyMetricLevel(cpuPct);
    const memLvl = classifyMetricLevel(memPct);
    const coresStr = Number(m.cpu_cores || 0) > 0 ? (' · ' + Number(m.cpu_cores) + ' 核') : '';
    const memDetail = Number(m.mem_total_bytes || 0) > 0
      ? (formatBytesGB(m.mem_used_bytes) + ' / ' + formatBytesGB(m.mem_total_bytes))
      : '';
    const uptimeStr = Number(m.uptime_sec || 0) > 0 ? formatHostUptime(m.uptime_sec) : '';
    const sampledStr = metricsState.fetchedAt ? formatClockWithSeconds(metricsState.fetchedAt) : '';

    html += '<div class="host-metric-row">'
      + '<div class="host-metric-head">'
      + '<span class="host-metric-label">CPU' + escapeHtml(coresStr) + '</span>'
      + '<span class="host-metric-val lvl-' + cpuLvl + ' tabular">' + cpuPct.toFixed(1) + '%</span>'
      + '</div>'
      + '<div class="host-metric-track"><div class="host-metric-fill lvl-' + cpuLvl + '" style="width:' + cpuPct.toFixed(1) + '%"></div></div>'
      + '</div>'
      + '<div class="host-metric-row">'
      + '<div class="host-metric-head">'
      + '<span class="host-metric-label">内存' + (memDetail ? (' · ' + escapeHtml(memDetail)) : '') + '</span>'
      + '<span class="host-metric-val lvl-' + memLvl + ' tabular">' + memPct.toFixed(1) + '%</span>'
      + '</div>'
      + '<div class="host-metric-track"><div class="host-metric-fill lvl-' + memLvl + '" style="width:' + memPct.toFixed(1) + '%"></div></div>'
      + '</div>';
    if (isLoadingMetrics) {
      html += '<div class="host-metric-foot host-metric-refreshing" role="status" aria-live="polite">'
        + '<span>正在刷新主机负载…</span>'
        + (sampledStr ? '<span class="tabular">上次 ' + escapeHtml(sampledStr) + '</span>' : '')
        + '</div>';
    } else if (uptimeStr || sampledStr) {
      html += '<div class="host-metric-foot">'
        + '<span>' + escapeHtml(uptimeStr) + '</span>'
        + (sampledStr ? '<span class="tabular">采样 ' + escapeHtml(sampledStr) + '</span>' : '')
        + '</div>';
    }
  } else {
    html += '<div class="host-pop-metrics-muted">点击刷新获取主机实时负载</div>';
  }
  html += '</div>';

  // Layer 3: Collapsible Technical Details
  const wsLabelMap = { open: '实时通道已建立', connecting: '连接中', closed: '已断开', error: '通道异常', idle: '未打开会话' };
  const connModeLabel = isRemoteWeb
    ? ('中转网页 (' + (remoteSession && remoteSession.isTemp ? '临时模式' : '信任模式') + ')')
    : '本地直连';
  html += '<details class="host-pop-details">'
    + '<summary>技术详情</summary>'
    + '<div class="host-pop-kv-list">'
    + '<div class="host-pop-kv"><span>连接方式</span><span>' + escapeHtml(connModeLabel) + '</span></div>'
    + '<div class="host-pop-kv"><span>对话通道</span><span>' + escapeHtml(wsLabelMap[wsStatus] || wsStatus) + '</span></div>'
    + (verStr ? '<div class="host-pop-kv"><span>服务端版本</span><span class="mono">' + escapeHtml(verStr) + '</span></div>' : '')
    + (host.lastCheckedAt ? '<div class="host-pop-kv"><span>最近心跳</span><span class="tabular">' + escapeHtml(formatClockWithSeconds(host.lastCheckedAt)) + '</span></div>' : '')
    + '</div>'
    + '</details>';

  // Layer 4: Bottom Action Buttons (Wave 3B: Primary entry for 5-item Health Doctor)
  html += '<div class="host-pop-actions">'
    + '<button type="button" class="btn-secondary host-pop-act-btn host-pop-doctor-btn" data-host-pop="doctor">'
    + W3_SVG_DOCTOR_SHIELD + '<span>运行全面自检</span></button>'
    + '<button type="button" class="btn-secondary host-pop-act-btn" data-host-pop="diag">诊断日志</button>'
    + '<button type="button" class="btn-primary host-pop-act-btn" data-host-pop="refresh-all">刷新状态</button>'
    + '</div>'
    + '</div>';

  return html;
}

function fastTextSig(str) {
  const s = String(str || '');
  const len = s.length;
  if (len === 0) return '0';
  let h = 2166136261;
  for (let i = 0; i < len; i++) {
    h ^= s.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return len + ':' + (h >>> 0).toString(36);
}

export function isAuthPromptExpired(ap) {
  if (!ap || !ap.prompt_id) return true;
  const exp = Number(ap.expires_at_ms || 0);
  return exp > 0 && Date.now() >= exp;
}

// 8-hue Light/Dark palette aligned 1:1 (indices 0..7) with Android UiFormatHelper.kt
const TEAM_COLORS_LIGHT = [
  '#047857', // 0 Emerald
  '#4338CA', // 1 Indigo
  '#B45309', // 2 Amber
  '#BE123C', // 3 Rose
  '#0E7490', // 4 Cyan
  '#6D28D9', // 5 Violet
  '#4D7C0F', // 6 Lime
  '#0369A1'  // 7 Sky
];

const TEAM_COLORS_DARK = [
  '#34D399', // 0 Emerald
  '#818CF8', // 1 Indigo
  '#FBBF24', // 2 Amber
  '#FB7185', // 3 Rose
  '#22D3EE', // 4 Cyan
  '#A78BFA', // 5 Violet
  '#A3E635', // 6 Lime
  '#38BDF8'  // 7 Sky
];

export function teamColorIndex(index) {
  const n = Math.trunc(Number(index || 0));
  const len = TEAM_COLORS_LIGHT.length;
  return Number.isFinite(n) ? (((n % len) + len) % len) : 0;
}

export function teamColor(index) {
  const idx = teamColorIndex(index);
  const isDark = typeof document !== 'undefined' && document.documentElement?.dataset?.theme === 'dark';
  return (isDark ? TEAM_COLORS_DARK : TEAM_COLORS_LIGHT)[idx];
}

export function teamColorVars(index) {
  const idx = teamColorIndex(index);
  return {
    color: 'var(--team-color-' + idx + ')',
    bg: 'var(--team-bg-' + idx + ')'
  };
}

export const LEADING_CLI_SPINNER_RE = /^[⟳↻⏳\u{1F504}⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⠁⠂⠐⠈⠠⠄◐◓◑◒✶✻✽✢]+\s*/u;

// Strip static CLI terminal-title spinner prefixes (e.g. "⟳ Review PR...") so cards
// and headers don't display a frozen loading glyph next to our real status indicators.
const CONV_PREVIEW_RT_PREFIX_RE = /^\s*(?:\[\s*(?:(?:REQ|DONE|ACK|PING|PROGRESS|PROG|NOTE)\s+)?(?:RT-[A-Za-z0-9][A-Za-z0-9_-]{2,48}|RTFF[A-Za-z0-9_-]{0,48})\s*\]|(?:(?:REQ|DONE|ACK|PING|PROGRESS|PROG|NOTE)\s+)?(?:RT-[0-9A-Fa-f]{4,32}(?:-[A-Za-z0-9_-]{1,24})*|RTFF(?:[-_][A-Za-z0-9_-]{1,48}|[A-Za-z0-9]{2,48})?(?=\s*[:：\-]|\s|$))|<!--\s*RT(?::|\b)[^>\r\n]*-->)\s*[：:\-]?\s*/i;
const CONV_PREVIEW_RT_INLINE_RE = /\[\s*(?:(?:REQ|DONE|ACK|PING|PROGRESS|PROG|NOTE)\s+)?(?:RT-[A-Za-z0-9][A-Za-z0-9_-]{2,48}|RTFF[A-Za-z0-9_-]{0,48})\s*\]/gi;

function cleanConvPreviewText(rawPreview) {
  const src = String(rawPreview || '').trim();
  if (!src) return '';
  let s = src;
  let hadRtTag = false;
  for (let i = 0; i < 4 && CONV_PREVIEW_RT_PREFIX_RE.test(s); i++) {
    hadRtTag = true;
    s = s.replace(CONV_PREVIEW_RT_PREFIX_RE, '');
  }
  if (hadRtTag || /RT-|RTFF|<!--\s*RT|iFlyTerm\s*多模型圆桌/i.test(s)) {
    const before = s;
    s = stripRoundtableMachineNoise(s.replace(CONV_PREVIEW_RT_INLINE_RE, ' '));
    if (s !== before) hadRtTag = true;
  }
  s = s.replace(/\s+/g, ' ').trim();
  if (!s && hadRtTag) return '圆桌会议发言';
  return s;
}

export function cleanDisplayTitle(title) {
  const s = String(title || '').trim();
  if (!s) return '';
  const cleaned = s.replace(LEADING_CLI_SPINNER_RE, '').trim();
  return cleaned || s;
}

const PROVIDER_ICON_MAP = {
  claude: { src: '/assets/web/icons/claude.svg', label: 'Claude' },
  codex: { src: '/assets/web/icons/codex.svg', label: 'Codex' },
  pi: { src: '/assets/web/icons/pi.svg', label: 'pi' },
  astudio: { src: '/assets/web/icons/astudio.svg', label: 'AStudio' },
  agy: { src: '/assets/web/icons/agy.svg', label: 'Antigravity' },
  'agy-desktop': { src: '/assets/web/icons/agy.svg', label: 'Antigravity Desktop', sub: 'Desktop' }
};

export function providerBadgeHtml(provider, { size = 15, extraClass = '' } = {}) {
  const p = String(provider || '').toLowerCase();
  if (!Object.prototype.hasOwnProperty.call(PROVIDER_ICON_MAP, p)) return '';
  const meta = PROVIDER_ICON_MAP[p];
  const sz = Math.max(12, Math.min(28, Number(size) || 15));
  const cls = 'prov-icon prov-icon-' + escapeHtml(p) + (extraClass ? (' ' + escapeHtml(extraClass)) : '');
  let html = '<img class="' + cls + '" src="' + meta.src
    + '" alt="' + escapeHtml(meta.label) + '" title="' + escapeHtml(meta.label)
    + '" width="' + sz + '" height="' + sz + '" decoding="async">';
  if (meta.sub) {
    html += '<span class="prov-tag prov-agy prov-sub-tag" title="' + escapeHtml(meta.label) + '">' + escapeHtml(meta.sub) + '</span>';
  }
  return html;
}

const HARD_BLOCK_REASONS = new Set(['目录信任', '凭据验证', 'OAuth 授权', '认证确认']);

export function isHardBlockStateReason(reason) {
  return HARD_BLOCK_REASONS.has(String(reason || '').trim());
}

export const REVIEW_KINDS = Object.freeze([
  'auth_prompt',
  'permission_hook',
  'question',
  'plan_review',
  'decision_text'
]);

const REVIEW_KIND_SET = new Set(REVIEW_KINDS);

export function deriveReviewKind(runState, reviewKind, stateReason, hasPendingAuth = false, hasPendingQuestion = false) {
  if (String(runState || '').trim() !== 'needs_review') return '';
  const explicit = String(reviewKind || '').trim();
  if (REVIEW_KIND_SET.has(explicit)) return explicit;
  if (hasPendingAuth) return 'auth_prompt';
  if (hasPendingQuestion) return 'question';
  const reason = String(stateReason || '').trim();
  if (reason === '计划审批') return 'plan_review';
  if (reason === '方案拍板') return 'decision_text';
  if (isHardBlockStateReason(reason)) return 'auth_prompt';
  return 'permission_hook';
}

export function resolveReviewTargetSeq(items, reviewKind, reviewTargetSeq = 0) {
  const explicit = Math.trunc(Number(reviewTargetSeq || 0));
  if (explicit > 0) return explicit;
  const list = Array.isArray(items) ? items : [];
  if (list.length === 0) return 0;
  const kind = String(reviewKind || '').trim();
  if (kind === 'question' || kind === 'plan_review') {
    for (let i = list.length - 1; i >= 0; i--) {
      const it = list[i];
      if (it && it.role === 'tool' && Number(it.seq || 0) > 0) return Math.trunc(Number(it.seq));
    }
    for (let i = list.length - 1; i >= 0; i--) {
      const it = list[i];
      if (it && it.role !== 'user' && Number(it.seq || 0) > 0) return Math.trunc(Number(it.seq));
    }
    return 0;
  }
  if (kind === 'decision_text') {
    for (let i = list.length - 1; i >= 0; i--) {
      const it = list[i];
      if (it && it.role === 'assistant' && Number(it.seq || 0) > 0) return Math.trunc(Number(it.seq));
    }
    for (let i = list.length - 1; i >= 0; i--) {
      const it = list[i];
      if (it && it.role !== 'user' && Number(it.seq || 0) > 0) return Math.trunc(Number(it.seq));
    }
    return 0;
  }
  return 0;
}

export function getReviewBannerModel({
  runState = 'idle',
  reviewKind = '',
  stateReason = '',
  hasPendingAuth = false,
  hasPendingQuestion = false,
  hasVisibleAuthCard = false,
  hasVisibleQuestionCard = false,
  isSide = false,
  isOnline = false,
  isAStudio = false,
  canDismiss = false,
  wsDisconnected = false
} = {}) {
  if (isSide || wsDisconnected || String(runState || '').trim() !== 'needs_review') return null;
  if (hasVisibleAuthCard || hasVisibleQuestionCard) return null;
  const kind = deriveReviewKind(runState, reviewKind, stateReason, hasPendingAuth, hasPendingQuestion);
  if (!kind) return null;
  const canOpenTerminal = Boolean(isOnline && !isAStudio);
  const canDismissBtn = Boolean(canDismiss);
  switch (kind) {
    case 'auth_prompt':
      return {
        kind,
        text: '终端正在等待身份/目录确认',
        showLocate: false,
        showTerminal: canOpenTerminal,
        showDismiss: false,
        dismissLabel: ''
      };
    case 'question':
      return {
        kind,
        text: '有待选择的问题',
        showLocate: true,
        showTerminal: false,
        showDismiss: false,
        dismissLabel: ''
      };
    case 'permission_hook':
      return {
        kind,
        text: '终端正在等待权限审批（请在终端确认）',
        showLocate: false,
        showTerminal: canOpenTerminal,
        showDismiss: canDismissBtn,
        dismissLabel: '标为空闲'
      };
    case 'plan_review':
      return {
        kind,
        text: '等待计划审批',
        showLocate: true,
        showTerminal: canOpenTerminal,
        showDismiss: canDismissBtn,
        dismissLabel: '标为空闲'
      };
    case 'decision_text':
      return {
        kind,
        text: '系统识别到回复可能需你决策',
        showLocate: true,
        showTerminal: false,
        showDismiss: canDismissBtn,
        dismissLabel: '无需确认'
      };
    default:
      return null;
  }
}

export function renderChatReviewBannerHtml(model) {
  if (!model || !model.kind) return '';
  let iconSvg = UI_SVG_WARN;
  if (model.kind === 'auth_prompt' || model.kind === 'permission_hook') iconSvg = UI_SVG_SHIELD;
  else if (model.kind === 'question') iconSvg = UI_SVG_HAND;

  const btns = [];
  if (model.showLocate) {
    btns.push('<button type="button" class="review-banner-btn primary" data-review-act="locate">定位消息</button>');
  }
  if (model.showTerminal) {
    btns.push('<button type="button" class="review-banner-btn secondary" data-review-act="terminal">打开终端</button>');
  }
  if (model.showDismiss && model.dismissLabel) {
    btns.push('<button type="button" class="review-banner-btn ghost" data-review-act="dismiss">' + escapeHtml(model.dismissLabel) + '</button>');
  }
  return '<div class="chat-review-banner-inner kind-' + escapeHtml(model.kind) + '">'
    + '<div class="chat-review-banner-msg">'
    + '<span class="chat-review-banner-ico" aria-hidden="true">' + iconSvg + '</span>'
    + '<span class="chat-review-banner-text">' + escapeHtml(model.text) + '</span>'
    + '</div>'
    + (btns.length > 0 ? ('<div class="chat-review-banner-actions">' + btns.join('') + '</div>') : '')
    + '</div>';
}

export function runStateBadge(runState, hasAgy = true, isHistory = false) {
  if (isHistory) return { cls: 'history', label: '历史', isFiveState: false };
  if (!hasAgy && runState !== 'needs_review' && runState !== 'error') {
    return { cls: 'term', label: '>_ 终端', isFiveState: false };
  }
  switch (runState) {
    case 'needs_review': return { cls: 'needs_review', label: '待处理', isFiveState: true };
    case 'error': return { cls: 'error', label: '异常', isFiveState: true };
    case 'running': return { cls: 'running', label: '运行中', isFiveState: true };
    case 'waiting': return { cls: 'waiting', label: '等待中', isFiveState: true };
    default: return { cls: 'idle', label: '空闲', isFiveState: true };
  }
}

export const AT_SUGGEST_STATE_RANK = Object.freeze({
  idle: 0,
  waiting: 1,
  running: 2,
  needs_review: 3,
  error: 4
});

export function getAtSuggestStateRank(runState) {
  const key = String(runState || 'idle').trim().toLowerCase() || 'idle';
  return Object.prototype.hasOwnProperty.call(AT_SUGGEST_STATE_RANK, key)
    ? AT_SUGGEST_STATE_RANK[key]
    : AT_SUGGEST_STATE_RANK.idle;
}

export function renderSuggestStatePillHtml(runState) {
  const b = runStateBadge(runState || 'idle', true, false);
  return '<span class="suggest-state-pill state-' + b.cls + '">'
    + '<span class="suggest-state-dot" aria-hidden="true"></span>'
    + '<span>' + escapeHtml(b.label) + '</span>'
    + '</span>';
}

export function renderAttentionBarHtml(store) {
  return renderFourStateAttentionBarHtml(store);
}

export function formatTimerCountdown(timer, nowMs = Date.now()) {
  if (!timer) return '定时';
  if (timer.fire_at) {
    const targetMs = Date.parse(timer.fire_at);
    if (Number.isFinite(targetMs)) {
      const remSec = Math.ceil((targetMs - nowMs) / 1000);
      if (remSec <= 0) return '即将触发';
      const hrs = Math.floor(remSec / 3600);
      const mins = Math.floor((remSec % 3600) / 60);
      const secs = remSec % 60;
      const pad = n => String(n).padStart(2, '0');
      if (hrs > 0) return hrs + ':' + pad(mins) + ':' + pad(secs);
      return pad(mins) + ':' + pad(secs);
    }
  }
  if (timer.cron_expression) return timer.cron_expression;
  if (timer.duration_seconds > 0) {
    const s = Number(timer.duration_seconds);
    return s >= 60 ? (Math.round(s / 60) + 'm') : (s + 's');
  }
  return '定时';
}

export function formatTimerConditionLabel(cond) {
  const c = String(cond || '').trim();
  if (!c || c.toLowerCase() === 'never') return '';
  if (c.toLowerCase() === 'any') return '收到新消息自动取消';
  return '收到 ' + shortConvId(c) + ' 回复自动取消';
}

export function formatTaskElapsed(startedAt, nowMs = Date.now()) {
  if (!startedAt) return '';
  const startMs = Date.parse(startedAt);
  if (!Number.isFinite(startMs)) return '';
  const sec = Math.max(0, Math.floor((nowMs - startMs) / 1000));
  const hrs = Math.floor(sec / 3600);
  const mins = Math.floor((sec % 3600) / 60);
  const rem = sec % 60;
  const pad = n => String(n).padStart(2, '0');
  if (hrs > 0) return hrs + ':' + pad(mins) + ':' + pad(rem);
  return pad(mins) + ':' + pad(rem);
}

export function taskKindBadgeMeta(task) {
  const kind = String((task && task.kind) || '').toLowerCase();
  const label = String((task && task.label) || '').trim();
  switch (kind) {
    case 'winbuild':
      return { icon: UI_SVG_HAMMER, label: label || 'winbuild' };
    case 'rbuild':
      return { icon: UI_SVG_HAMMER, label: label || 'rbuild' };
    case 'build_tea':
      return { icon: UI_SVG_CLOUD, label: label || 'build_tea' };
    case 'ibuild':
      return { icon: UI_SVG_CLOUD, label: label || 'ibuild' };
    case 'devops':
      return { icon: UI_SVG_CLOUD, label: label || 'devops' };
    case 'workflow':
      return { icon: UI_SVG_BOLT, label: label || 'workflow' };
    default:
      return { icon: UI_SVG_GEAR, label: label || '后台任务' };
  }
}

function renderTaskPillHtml(tasks) {
  if (!Array.isArray(tasks) || tasks.length === 0) return '';
  const primary = tasks[0];
  const meta = taskKindBadgeMeta(primary);
  const elapsed = formatTaskElapsed(primary.started_at);
  const elapsedAttr = primary.started_at
    ? (' data-task-started-at="' + escapeHtml(primary.started_at) + '"')
    : '';
  const cntHtml = tasks.length > 1 ? ('<span class="timer-pill-cnt">×' + tasks.length + '</span>') : '';
  const tipParts = [meta.label, primary.stage, primary.description].filter(Boolean);
  return '<button type="button" class="task-pill" data-card-act="tasks" title="' + escapeHtml(tipParts.join(' · ') || '点击查看活跃后台任务') + '">'
    + '<span class="pill-icon" aria-hidden="true">' + meta.icon + '</span>'
    + '<span class="task-pill-label">' + escapeHtml(meta.label) + '</span>'
    + (elapsed ? ('<span class="task-pill-cd"' + elapsedAttr + '>' + escapeHtml(elapsed) + '</span>') : '')
    + cntHtml
    + '</button>';
}

function renderTimerPillHtml(timers) {
  if (!Array.isArray(timers) || timers.length === 0) return '';
  const primary = timers[0];
  const label = formatTimerCountdown(primary);
  const fireAttr = (!primary.cron_expression && primary.fire_at) ? (' data-timer-fire-at="' + escapeHtml(primary.fire_at) + '"') : '';
  const cntHtml = timers.length > 1 ? ('<span class="timer-pill-cnt">×' + timers.length + '</span>') : '';
  return '<button type="button" class="timer-pill" data-card-act="timers" title="点击查看定时任务与倒计时">'
    + '<span class="pill-icon" aria-hidden="true">' + UI_SVG_CLOCK + '</span>'
    + '<span class="timer-pill-cd"' + fireAttr + '>' + escapeHtml(label) + '</span>'
    + cntHtml
    + '</button>';
}

function findTeamMember(peerRef, team) {
  if (peerRef && typeof peerRef === 'object') return peerRef;
  const ref = String(peerRef || '').trim();
  if (!ref || !team || !Array.isArray(team.members)) return null;
  return team.members.find(m => m && (m.conversation_id === ref || m.short_id === ref)) || null;
}

export function resolvePeerAlias(peerRef, aliasByConvId = null, team = null) {
  const isObj = peerRef && typeof peerRef === 'object';
  const refStr = isObj ? '' : String(peerRef || '').trim();
  const member = findTeamMember(peerRef, team);
  const cid = String((member && (member.conversation_id || member.id)) || (isObj ? (peerRef.conversation_id || peerRef.id || '') : (!refStr.startsWith('#') ? refStr : '')) || '').trim();
  const shortId = String((member && member.short_id) || (isObj && peerRef.short_id) || (refStr.startsWith('#') ? refStr : (cid ? shortConvId(cid) : '')) || '').trim();

  if (aliasByConvId && typeof aliasByConvId.has === 'function') {
    if (cid && aliasByConvId.has(cid)) {
      return String(aliasByConvId.get(cid) || '').trim();
    }
    if (shortId && aliasByConvId.has(shortId)) {
      return String(aliasByConvId.get(shortId) || '').trim();
    }
  }
  if (member && member.alias) return String(member.alias).trim();
  if (isObj && peerRef.alias) return String(peerRef.alias).trim();
  if (team && team.peer_aliases && typeof team.peer_aliases === 'object') {
    if (shortId && team.peer_aliases[shortId]) return String(team.peer_aliases[shortId]).trim();
    if (cid && team.peer_aliases[cid]) return String(team.peer_aliases[cid]).trim();
    if (refStr && team.peer_aliases[refStr]) return String(team.peer_aliases[refStr]).trim();
  }
  return '';
}

export function resolvePeerLabel(peerRef, aliasByConvId = null, team = null) {
  const isObj = peerRef && typeof peerRef === 'object';
  const refStr = isObj ? '' : String(peerRef || '').trim();
  const member = findTeamMember(peerRef, team);
  const alias = resolvePeerAlias(peerRef, aliasByConvId, team);
  if (alias) return '@' + alias;
  if (member && member.short_id) return String(member.short_id);
  if (isObj && peerRef.short_id) return String(peerRef.short_id);
  if (refStr.startsWith('#')) return refStr;
  const cid = String((member && member.conversation_id) || (isObj ? (peerRef.conversation_id || peerRef.id || '') : refStr) || '').trim();
  return shortConvId(cid);
}

export function renderTeamPillHtml(team, aliasByConvId = null) {
  if (!team || (team.member_count || 0) < 2) return '';
  const peers = team.direct_peers && team.direct_peers.length
    ? team.direct_peers
    : (team.peers && team.peers.length ? team.peers : (Array.isArray(team.members) ? team.members : []));
  const first = peers.length ? resolvePeerLabel(peers[0], aliasByConvId, team) : '';
  const extra = peers.length > 1 ? ' +' + (peers.length - 1) : '';
  const vars = teamColorVars(team.color_index);
  const label = (first || ('×' + team.member_count)) + extra;
  return '<button type="button" class="team-pill" data-card-act="team" style="color:' + vars.color + ';background:' + vars.bg + '" title="' + escapeHtml('协同团队 · ' + label + '（点击查看成员）') + '">'
    + '<span class="pill-icon" aria-hidden="true">' + UI_SVG_BOLT + '</span>'
    + '<span class="team-pill-text">' + escapeHtml(label) + '</span>'
    + '</button>';
}

export const ROLE_COLORS = [
  'coral',
  'amber',
  'sage',
  'emerald',
  'teal',
  'sky',
  'indigo',
  'violet',
  'plum',
  'rose',
  'stone',
  'slate'
];
export const ROLE_COLOR_LABELS = {
  coral: '陶土橙',
  amber: '暖琥珀',
  sage: '鼠尾草',
  emerald: '青玉绿',
  teal: '松雾青',
  sky: '晴雾蓝',
  indigo: '雾靛蓝',
  violet: '薰衣草',
  plum: '烟紫梅',
  rose: '干枯玫瑰',
  stone: '暖沙棕',
  slate: '冷岩灰'
};
const ROLE_COLOR_SET = new Set(ROLE_COLORS);

export function normalizeRoleColor(color) {
  const c = String(color || '').trim().toLowerCase();
  return ROLE_COLOR_SET.has(c) ? c : 'slate';
}

export function roleBadgeText(role) {
  if (!role || typeof role !== 'object') return '';
  return String(role.badge || role.name || role.role_id || '').trim();
}

export function roleFilterKey(role) {
  const badge = roleBadgeText(role);
  if (!badge) return '';
  const rid = String(role.role_id || '').trim().toLowerCase();
  return rid + '|' + badge.toLowerCase();
}

export function buildRoleTooltip(role, { interactive = true } = {}) {
  const badge = roleBadgeText(role);
  if (!badge) return interactive ? '点击设置会话角色' : '';
  const name = String(role.name || '').trim();
  const label = (name && name !== badge) ? (badge + '（' + name + '）') : badge;
  const parts = ['角色：' + label];
  if (role.enforcement === 'guard_write') parts.push('已开启写代码硬拦截');
  if (role.has_extra_constraints) parts.push('含临时附加约束');
  if (interactive) parts.push('点击修改');
  return parts.join(' · ');
}

export function renderRolePillInnerHtml(role) {
  const text = roleBadgeText(role);
  if (!text) return '';
  const hasLock = role.enforcement === 'guard_write';
  return (hasLock ? '<span class="role-pill-lock" aria-hidden="true" title="写代码硬拦截">' + UI_SVG_LOCK + '</span>' : '')
    + '<span class="role-pill-text">' + escapeHtml(text) + '</span>';
}

export function renderRolePillHtml(role, { clickable = true, extraClass = '' } = {}) {
  const text = roleBadgeText(role);
  if (!text) return '';
  const color = normalizeRoleColor(role.color);
  const tip = buildRoleTooltip(role, { interactive: clickable });
  const cls = 'role-pill role-color-' + color + (extraClass ? (' ' + escapeHtml(extraClass)) : '');
  const inner = renderRolePillInnerHtml(role);
  if (clickable) {
    return '<button type="button" class="' + cls + '" data-card-act="role" title="' + escapeHtml(tip) + '">'
      + inner + '</button>';
  }
  return '<span class="' + cls + '" title="' + escapeHtml(tip) + '">' + inner + '</span>';
}

export function renderAliasPillHtml(alias, { shortCode = '', clickable = true, extraClass = '' } = {}) {
  const clean = String(alias || '').trim();
  if (!clean) return '';
  const code = String(shortCode || '').trim();
  const cls = 'alias-pill' + (code ? ' alias-pill-merged' : '') + (extraClass ? (' ' + escapeHtml(extraClass)) : '');
  const label = '@' + clean;
  const inner = '<span class="alias-pill-text">' + escapeHtml(label) + '</span>'
    + (code
      ? ('<span class="alias-pill-sep" aria-hidden="true"></span>'
        + '<span class="alias-pill-code">' + escapeHtml(code) + '</span>')
      : '');
  const desc = '会话别名 ' + label + (code ? (' (' + code + ')') : '');
  if (clickable) {
    return '<button type="button" class="' + cls + '" data-card-act="alias" title="' + escapeHtml(desc + ' · 点击修改名称与别名') + '">'
      + inner + '</button>';
  }
  return '<span class="' + cls + '" title="' + escapeHtml(desc) + '">' + inner + '</span>';
}

export function collectRoleFilterEntries(store) {
  const entries = new Map();
  const seenConv = new Set();
  const collect = item => {
    if (!item || !item.role) return;
    const key = roleFilterKey(item.role);
    if (!key) return;
    const cid = item.conversation_id || '';
    if (cid) {
      if (seenConv.has(cid)) return;
      seenConv.add(cid);
    }
    const cur = entries.get(key);
    if (cur) {
      cur.count++;
    } else {
      entries.set(key, {
        key,
        badge: roleBadgeText(item.role),
        name: String(item.role.name || '').trim(),
        color: normalizeRoleColor(item.role.color),
        count: 1
      });
    }
  };
  for (const t of (store.tabs || [])) collect(t);
  for (const c of (store.conversations || [])) {
    if (c.bound_pid > 0) continue;
    if (store.hiddenHistory && store.hiddenHistory.has(c.conversation_id)) continue;
    collect(c);
  }
  const list = Array.from(entries.values());
  list.sort((a, b) => b.count - a.count);
  return list;
}

export function renderRoleFilterAllChipHtml({ active = false } = {}) {
  return '<button type="button" class="role-filter-chip role-filter-all' + (active ? ' active' : '')
    + '" data-role-filter="" aria-pressed="' + (active ? 'true' : 'false') + '" title="显示全部会话">全部</button>';
}

export function renderRoleFilterChipHtml(ent, { active = false } = {}) {
  const fullLabel = (ent.name && ent.name !== ent.badge)
    ? (ent.badge + ' · ' + ent.name)
    : ent.badge;
  const tip = fullLabel + '（' + ent.count + ' 个会话）';
  return '<button type="button" class="role-filter-chip role-filter-item role-color-' + ent.color + (active ? ' active' : '')
    + '" data-role-filter="' + escapeHtml(ent.key)
    + '" aria-pressed="' + (active ? 'true' : 'false')
    + '" title="' + escapeHtml(tip) + '">'
    + '<span class="role-filter-dot" aria-hidden="true"></span>'
    + '<span class="role-filter-label">' + escapeHtml(ent.badge) + '</span>'
    + '<span class="role-filter-cnt">' + ent.count + '</span>'
    + '</button>';
}

export function renderRoleFilterMoreBtnHtml(overflowCount, { expanded = false } = {}) {
  const n = Math.max(0, Number(overflowCount || 0));
  if (n <= 0) return '';
  const arrow = expanded ? '▴' : '▾';
  const label = '展开其余 ' + n + ' 个角色筛选';
  return '<button type="button" class="role-filter-more' + (expanded ? ' open' : '')
    + '" data-role-more="1" aria-haspopup="true" aria-expanded="' + (expanded ? 'true' : 'false')
    + '" aria-label="' + escapeHtml(label)
    + '" title="' + escapeHtml('查看全部角色筛选（已折叠 ' + n + ' 项）') + '">'
    + '<span class="role-filter-more-cnt">+' + n + '</span>'
    + '<span class="role-filter-more-arrow" aria-hidden="true">' + arrow + '</span>'
    + '</button>';
}

export function renderRoleFilterPopoverHtml(entries, { activeKey = '', overflowCount = 0 } = {}) {
  const list = Array.isArray(entries) ? entries : [];
  if (list.length === 0) return '';
  const hasFilter = Boolean(activeKey);
  const metaText = overflowCount > 0
    ? ('全部角色（' + list.length + ' · 折叠 ' + overflowCount + '）')
    : ('全部角色（' + list.length + '）');
  let html = '<div class="role-popover-head">'
    + '<span class="role-popover-title">' + escapeHtml(metaText) + '</span>'
    + '<button type="button" class="role-popover-clear" data-role-pop-clear="1"' + (hasFilter ? '' : ' disabled') + '>清除筛选</button>'
    + '</div>';
  html += '<div class="role-popover-grid" role="group" aria-label="全部角色筛选">';
  for (const ent of list) {
    const isAct = activeKey === ent.key;
    const fullLabel = (ent.name && ent.name !== ent.badge)
      ? (ent.badge + ' · ' + ent.name)
      : ent.badge;
    const tip = fullLabel + '（' + ent.count + ' 个会话）';
    html += '<button type="button" class="role-popover-item role-color-' + ent.color + (isAct ? ' active' : '')
      + '" data-role-pop-filter="' + escapeHtml(ent.key)
      + '" aria-pressed="' + (isAct ? 'true' : 'false')
      + '" title="' + escapeHtml(tip) + '">'
      + '<span class="role-filter-dot" aria-hidden="true"></span>'
      + '<span class="role-popover-name">' + escapeHtml(ent.badge) + '</span>'
      + '<span class="role-filter-cnt">' + ent.count + '</span>'
      + '</button>';
  }
  html += '</div>';
  return html;
}

export function renderRoleFilterBarHtml(store, { visibleEntries = null, overflowCount = 0, expanded = false, chipMaxWidth = 0 } = {}) {
  const allEntries = collectRoleFilterEntries(store);
  if (allEntries.length === 0) return '';
  const activeKey = allEntries.some(e => e.key === store.roleFilter) ? store.roleFilter : '';
  const shown = Array.isArray(visibleEntries) ? visibleEntries : allEntries;
  const styleAttr = chipMaxWidth > 0 ? (' style="--role-chip-max-w:' + Math.round(chipMaxWidth) + 'px"') : '';
  let html = '<div class="role-filter-inner"' + styleAttr + '>';
  html += renderRoleFilterAllChipHtml({ active: !activeKey });
  for (const ent of shown) {
    html += renderRoleFilterChipHtml(ent, { active: activeKey === ent.key });
  }
  if (overflowCount > 0) {
    html += renderRoleFilterMoreBtnHtml(overflowCount, { expanded });
  }
  html += '</div>';
  return html;
}

function matchFieldLabel(field) {
  if (field === 'tool') return '工具';
  if (field === 'thinking') return '思考';
  if (field === 'title') return '标题';
  return '正文';
}

export function matchesLocalFilter(item, q) {
  if (!q) return true;
  const low = q.toLowerCase();
  const role = item && item.role;
  const alias = String((item && item.alias) || '').trim();
  const hay = [
    item.title,
    alias,
    alias ? ('@' + alias) : '',
    item.preview,
    item.provider,
    item.cwd,
    item.conversation_id,
    shortConvId(item.conversation_id),
    item.wt_pid ? String(item.wt_pid) : '',
    role && role.badge,
    role && role.name,
    role && role.role_id
  ].filter(Boolean).join(' ').toLowerCase();
  return hay.includes(low);
}

export function renderSidebarHtml(store, opts = {}) {
  const omitRoundtableList = Boolean(opts && opts.omitRoundtableList);
  const q = (store.globalSearch.query || '').trim();
  const dyn = store.prefs.dynamicSort;
  const activeConv = store.active.rootConversationId || store.active.conversationId;
  const activePid = store.active.rootBoundPid || store.active.boundPid;

  const sortedTabs = store.stabilizer.sortTabs(store.tabs, dyn);
  const agyTabs = sortedTabs.filter(t => t.has_agy);
  const otherTabs = sortedTabs.filter(t => !t.has_agy);
  const allHistory = store.stabilizer.sortHistory(store.conversations, dyn);

  const aliasByConvId = new Map();
  const putAlias = (cid, alias) => {
    if (!cid) return;
    const clean = String(alias || '').trim();
    aliasByConvId.set(cid, clean);
    const sc = shortConvId(cid);
    if (sc) aliasByConvId.set(sc, clean);
  };
  for (const c of (store.conversations || [])) {
    if (c && c.conversation_id) putAlias(c.conversation_id, c.alias);
  }
  for (const t of (store.tabs || [])) {
    if (t && t.conversation_id) putAlias(t.conversation_id, t.alias);
  }

  const roleBarVisible = !(store.prefs && store.prefs.showRoleFilterBar === false);
  let activeRoleFilter = roleBarVisible ? (store.roleFilter || '') : '';
  if (activeRoleFilter) {
    const hasMatchInAll = sortedTabs.some(t => t.role && roleFilterKey(t.role) === activeRoleFilter)
      || allHistory.some(c => (!store.hiddenHistory || !store.hiddenHistory.has(c.conversation_id)) && c.role && roleFilterKey(c.role) === activeRoleFilter);
    if (!hasMatchInAll) activeRoleFilter = '';
  }

  const hitByConv = new Map();
  if (q && store.globalSearch.hits.length) {
    for (const h of store.globalSearch.hits) {
      hitByConv.set(h.conversation_id, h);
    }
  }

  const activeStatusFilter = String(store.statusFilter || '').trim();
  const matchesRole = it => !activeRoleFilter || (it && it.role && roleFilterKey(it.role) === activeRoleFilter);
  const matchesStatus = (it, isHist = false) => !activeStatusFilter || (!isHist && isStatusFilterMatch(it, activeStatusFilter));
  const filterTab = it => matchesRole(it) && matchesStatus(it, false) && (!q || matchesLocalFilter(it, q) || (it.conversation_id && hitByConv.has(it.conversation_id)));
  const filterHist = it => !activeStatusFilter && matchesRole(it) && (!q || matchesLocalFilter(it, q) || (it.conversation_id && hitByConv.has(it.conversation_id)));
  const isFoldedAStudio = it => isAStudioItem(it) && !it.pinned && !(store.astudioPromoted && it.conversation_id && store.astudioPromoted.has(it.conversation_id));

  const visAgyTabsAll = agyTabs.filter(filterTab);
  const visAgyTabs = [];
  const folderAStudioEntries = [];
  const folderSeenCids = new Set();
  for (const t of visAgyTabsAll) {
    if (isFoldedAStudio(t)) {
      folderAStudioEntries.push({ item: t, kind: 'agy' });
      if (t.conversation_id) folderSeenCids.add(t.conversation_id);
    } else {
      visAgyTabs.push(t);
    }
  }
  const visOtherTabs = otherTabs.filter(filterTab);

  let visHistory;
  let totalHiddenCount = 0;
  let showExpandBtn = false;
  let showCollapseBtn = false;
  if (activeStatusFilter) {
    visHistory = [];
  } else if (q || activeRoleFilter) {
    // Combine local history + server search hits not already in tabs
    const tabCids = new Set(sortedTabs.map(t => t.conversation_id).filter(Boolean));
    const histMap = new Map();
    for (const c of allHistory) {
      if (!q && store.hiddenHistory && store.hiddenHistory.has(c.conversation_id)) continue;
      if (!filterHist(c)) continue;
      if (isFoldedAStudio(c)) {
        if (c.conversation_id && !folderSeenCids.has(c.conversation_id)) {
          folderSeenCids.add(c.conversation_id);
          folderAStudioEntries.push({ item: c, kind: 'history' });
        }
        continue;
      }
      histMap.set(c.conversation_id, c);
    }
    if (q && !activeRoleFilter) {
      for (const h of store.globalSearch.hits) {
        if (!tabCids.has(h.conversation_id) && !histMap.has(h.conversation_id) && !folderSeenCids.has(h.conversation_id)) {
          const hitItem = {
            conversation_id: h.conversation_id,
            provider: h.provider || '',
            title: h.title || shortConvId(h.conversation_id) || '历史对话',
            preview: h.snippet || '',
            updated_at: h.updated_at || '',
            last_active_at: h.last_active_at || 0,
            message_count: 0,
            bound_pid: h.bound_pid || 0
          };
          if (isFoldedAStudio(hitItem)) {
            folderSeenCids.add(h.conversation_id);
            folderAStudioEntries.push({ item: hitItem, kind: 'history' });
          } else {
            histMap.set(h.conversation_id, hitItem);
          }
        }
      }
    }
    visHistory = Array.from(histMap.values());
  } else {
    // Separate folded AStudio history so it lives inside the AStudio folder without crowding regular history.
    const regularHistory = [];
    for (const c of allHistory) {
      if (isFoldedAStudio(c)) {
        if (store.hiddenHistory && store.hiddenHistory.has(c.conversation_id)) continue;
        if (c.conversation_id && !folderSeenCids.has(c.conversation_id)) {
          folderSeenCids.add(c.conversation_id);
          folderAStudioEntries.push({ item: c, kind: 'history' });
        }
        continue;
      }
      regularHistory.push(c);
    }
    // Slice initial window first, then exclude locally hidden items (aligned with Android MainActivity).
    const limit = store.historyVisibleLimit;
    const windowSlice = regularHistory.slice(0, limit);
    visHistory = windowSlice.filter(c => !store.hiddenHistory.has(c.conversation_id));
    totalHiddenCount = Math.max(0, regularHistory.length - limit);
    showExpandBtn = totalHiddenCount > 0;
    showCollapseBtn = limit > 8 && totalHiddenCount === 0 && regularHistory.length > 8;
  }

  const hasActiveRoundtable = Boolean(store.activeRoundtable && store.activeRoundtable.roundtable_id);

  const renderCard = (item, kind) => {
    const isHistory = kind === 'history';
    const isTermOnly = kind === 'other';
    const cid = item.conversation_id || '';
    const pid = isHistory ? (item.bound_pid || 0) : (item.wt_pid || 0);
    const isSelected = !hasActiveRoundtable && (isTermOnly
      ? (pid > 0 && pid === activePid && !activeConv)
      : (
        (cid && activeConv && cid === activeConv) ||
        (!isHistory && pid > 0 && pid === activePid && !activeConv)
      ));
    const badge = runStateBadge(item.run_state, !isTermOnly, isHistory);
    const stateReason = String(item.state_reason || '').trim();
    const stateSeq = Number(item.state_seq || 0);
    const canDismiss = !isHistory && item.run_state === 'needs_review' && !isHardBlockStateReason(stateReason);
    const hit = cid ? hitByConv.get(cid) : null;
    const rawTitle = cleanDisplayTitle(item.title) || (isTermOnly ? ('终端 #' + pid) : (shortConvId(cid) || '新对话'));

    const short = shortConvId(cid);
    const aliasText = !isTermOnly ? String(item.alias || '').trim() : '';
    const aliasHtml = aliasText ? renderAliasPillHtml(aliasText, { shortCode: short, clickable: true }) : '';
    const roleHtml = !isTermOnly ? renderRolePillHtml(item.role, { clickable: true }) : '';
    const rtChip = (!isTermOnly && !isHistory) ? buildMemberRoundtableChipModel(item) : null;
    const rtChipHtml = (rtChip && rtChip.visible)
      ? '<button type="button" class="rt-member-chip" data-rt-chip-act="open" data-rt-id="'
        + escapeHtml(rtChip.roundtableId) + '" title="' + escapeHtml(rtChip.tooltip) + '">'
        + '<span class="rt-member-chip-dot" aria-hidden="true"></span>'
        + '<span>' + escapeHtml(rtChip.label) + '</span>'
        + '</button>'
      : '';
    const fedExpHtml = (!isTermOnly && !isHistory) ? renderFedExposurePillHtml(item.fed_exposure, { clickable: true }) : '';
    const teamHtml = renderTeamPillHtml(item.team, aliasByConvId);
    const taskHtml = !isHistory ? renderTaskPillHtml(item.active_tasks) : '';
    const timerHtml = !isHistory ? renderTimerPillHtml(item.active_timers) : '';

    const showStateBar = !isHistory
      && (badge.cls === 'needs_review' || badge.cls === 'error' || badge.cls === 'waiting')
      && (stateReason || canDismiss);
    const inlineTimerInStateBar = showStateBar && !canDismiss && Boolean(timerHtml);
    const inlineTaskInStateBar = showStateBar && !canDismiss && Boolean(taskHtml) && !inlineTimerInStateBar;
    const metaTaskHtml = inlineTaskInStateBar ? '' : taskHtml;
    const metaTimerHtml = inlineTimerInStateBar ? '' : timerHtml;

    // Scheme A+: Role -> Roundtable In-Meeting Chip -> @Alias -> Cross-Host Exposure -> Timer / Task / Team
    const pillItems = [roleHtml, rtChipHtml, aliasHtml, fedExpHtml, metaTimerHtml, metaTaskHtml, teamHtml].filter(Boolean);
    const pillsBarHtml = pillItems.length > 0
      ? '<div class="conv-pills">' + pillItems.join('') + '</div>'
      : '';

    let stateBarHtml = '';
    if (showStateBar) {
      const subText = stateReason ? (badge.label + ' · ' + stateReason) : badge.label;
      stateBarHtml = '<div class="conv-state-bar ' + badge.cls + '">'
        + '<span class="conv-state-reason" title="' + escapeHtml(subText) + '">' + escapeHtml(subText) + '</span>'
        + (inlineTimerInStateBar ? timerHtml : '')
        + (inlineTaskInStateBar ? taskHtml : '')
        + (canDismiss
          ? '<button type="button" class="state-dismiss-btn" data-card-act="dismiss-state" title="已确认或无需处理，标记为空闲">标为空闲</button>'
          : '')
        + '</div>';
    }

    const stashedAtt = !isTermOnly && store.ui && store.ui.pendingAttachments
      ? (cid
        ? (store.ui.pendingAttachments.get('cid:' + cid) || null)
        : ((!isHistory && pid > 0) ? (store.ui.pendingAttachments.get('pid:' + pid) || null) : null))
      : null;
    const useActiveAtt = !isTermOnly && isSelected && !(store.active && store.active.rootConversationId);
    const draftImgCount = useActiveAtt
      ? ((store.ui && store.ui.pendingImages) ? store.ui.pendingImages.length : 0)
      : (stashedAtt && Array.isArray(stashedAtt.images) ? stashedAtt.images.length : 0);
    const draftPathCount = useActiveAtt
      ? ((store.ui && store.ui.pendingLocalPaths) ? store.ui.pendingLocalPaths.length : 0)
      : (stashedAtt && Array.isArray(stashedAtt.localPaths) ? stashedAtt.localPaths.length : 0);
    const draftAttTags = [];
    if (draftImgCount > 0) draftAttTags.push(draftImgCount === 1 ? '[图片]' : ('[' + draftImgCount + ' 张图片]'));
    if (draftPathCount > 0) draftAttTags.push(draftPathCount === 1 ? '[本地路径]' : ('[' + draftPathCount + ' 个路径]'));
    const hasDraftPreview = Boolean(item.draft_text) || draftAttTags.length > 0;

    let previewHtml;
    if (hit && hit.snippet) {
      const cleanSnip = cleanConvPreviewText(hit.snippet) || hit.snippet;
      previewHtml = '<span class="search-hit-tag">[命中 ' + (hit.match_count || 1) + ' 处 · '
        + matchFieldLabel(hit.match_field) + ']</span>' + highlightSearchHtml(cleanSnip, q);
    } else if (hasDraftPreview) {
      const draftSummary = draftAttTags.join(' ') + (draftAttTags.length && item.draft_text ? ' ' : '') + (item.draft_text || '');
      previewHtml = '<span class="draft-prefix">[草稿]</span>' + escapeHtml(draftSummary);
    } else if (item.preview) {
      const cleanPrev = cleanConvPreviewText(item.preview);
      previewHtml = q ? highlightSearchHtml(cleanPrev, q) : escapeHtml(cleanPrev);
    } else {
      previewHtml = escapeHtml(isHistory ? ((item.message_count || 0) + ' 条记录') : (isTermOnly ? (item.cwd || '点击进入终端') : '点击进入实时对话...'));
    }

    const relTime = formatRelativeTime(item.last_active_at || item.updated_at);
    const metaParts = [];
    const fullMetaParts = [];
    if (short && !aliasHtml) {
      metaParts.push(short);
      fullMetaParts.push(short);
    }
    if (isHistory && item.message_count > 0) {
      const cntTxt = item.message_count + ' 条';
      metaParts.push(cntTxt);
      fullMetaParts.push(cntTxt);
    }
    if (relTime) {
      metaParts.push(relTime);
      fullMetaParts.push(relTime);
    }
    if (!isHistory) {
      const rawLoc = item.cwd || ('PID ' + pid);
      fullMetaParts.push(rawLoc);
      metaParts.push(item.cwd ? middleTruncatePath(item.cwd, 34) : rawLoc);
    }
    const metaText = metaParts.join(' · ');
    const fullMetaText = fullMetaParts.join(' · ');

    const hitSeqAttr = hit && hit.best_seq ? ' data-include-seq="' + Number(hit.best_seq) + '"' : '';

    const badgeTitle = stateReason ? (badge.label + ' · ' + stateReason) : badge.label;
    return '<div class="conv-card' + (isSelected ? ' selected' : '') + (badge.isFiveState ? (' state-' + badge.cls) : '') + '"'
      + ' tabindex="0"'
      + ' data-kind="' + kind + '"'
      + ' data-cid="' + escapeHtml(cid) + '"'
      + ' data-pid="' + Number(pid || 0) + '"'
      + ' data-pinned="' + (item.pinned ? '1' : '0') + '"'
      + ' data-run-state="' + escapeHtml(item.run_state || 'idle') + '"'
      + ' data-state-seq="' + stateSeq + '"'
      + hitSeqAttr + '>'
      + '<div class="conv-top">'
      + '<div class="conv-title">'
      + providerBadgeHtml(item.provider)
      + '<span class="conv-title-text">' + escapeHtml(rawTitle) + '</span>'
      + '</div>'
      + (item.pinned ? '<span class="conv-pin-icon" role="img" aria-label="已置顶" title="已置顶">' + UI_SVG_PIN + '</span>' : '')
      + '<span class="status-badge ' + badge.cls + '" title="' + escapeHtml(badgeTitle) + '">'
      + (badge.isFiveState ? '<span class="badge-dot" aria-hidden="true"></span>' : '')
      + '<span>' + escapeHtml(badge.label) + '</span></span>'
      + '</div>'
      + pillsBarHtml
      + stateBarHtml
      + '<div class="conv-preview">' + previewHtml + '</div>'
      + '<div class="conv-meta">'
      + '<span class="conv-meta-text" title="' + escapeHtml(fullMetaText) + '">' + escapeHtml(metaText) + '</span>'
      + '<button type="button" class="conv-menu-btn" data-card-act="menu" title="更多操作（也可右键卡片）" aria-label="更多操作">⋯</button>'
      + '</div>'
      + '</div>';
  };

  let html = '';
  if (q && store.globalSearch.loading) {
    html += '<div class="section-header"><span>正在检索历史消息...</span></div>';
  }

  // Active Multi-Model Roundtables lightweight section (omitted when single-slot #sidebarRoundtableBanner owns sidebar entry)
  const rtList = omitRoundtableList ? [] : (Array.isArray(store.roundtables) ? store.roundtables : []);
  if (rtList.length > 0 && !activeRoleFilter && !activeStatusFilter) {
    const activeRtId = (store.activeRoundtable && store.activeRoundtable.roundtable_id) || '';
    const matchingRts = q
      ? rtList.filter(r => (String(r.topic || '') + ' ' + String(r.roundtable_id || '')).toLowerCase().includes(q.toLowerCase()))
      : rtList;
    if (matchingRts.length > 0) {
      html += '<div class="section-header"><span>多模型圆桌 (' + matchingRts.length + ')</span></div>';
      html += matchingRts.map(r => {
        const isSel = activeRtId && r.roundtable_id === activeRtId;
        const st = String(r.status || 'RUNNING').toUpperCase();
        const stLabel = st === 'RUNNING' ? ('第 ' + Number(r.current_round || 1) + '/' + Number(r.max_rounds || 3) + ' 轮')
          : (st === 'CONVERGING' ? '收敛中' : (st === 'DONE' ? '已收敛' : (st === 'STOPPED' ? '已暂停' : '部分超时')));
        const stCls = st === 'RUNNING' ? 'running' : (st === 'DONE' ? 'done' : (st === 'STOPPED' ? 'stopped' : 'warn'));
        const seatCnt = Array.isArray(r.seats) ? r.seats.length : 0;
        const cleanTitle = stripRoundtableMachineNoise(r.topic || '') || '圆桌讨论';
        return '<button type="button" class="rt-sidebar-card' + (isSel ? ' selected' : '')
          + '" data-open-rt="' + escapeHtml(r.roundtable_id || '') + '">'
          + '<span class="rt-sb-top">'
          + '<span class="rt-sb-ico">' + W3_SVG_ROUNDTABLE + '</span>'
          + '<span class="rt-sb-title">' + escapeHtml(cleanTitle) + '</span>'
          + '<span class="rt-sb-badge state-' + stCls + ' tabular">' + escapeHtml(stLabel) + '</span>'
          + '</span>'
          + '<span class="rt-sb-meta">' + seatCnt + ' 位席位 · ' + escapeHtml(r.mode === 'brainstorm' ? '头脑风暴' : '只读评审') + '</span>'
          + '</button>';
      }).join('');
    }
  }

  if (visAgyTabs.length > 0) {
    html += '<div class="section-header"><span>活跃对话终端 (' + visAgyTabs.length + ')</span><span>'
      + (dyn ? '动态排序' : '静态排序') + '</span></div>';
    html += visAgyTabs.map(t => renderCard(t, 'agy')).join('');
  }
  if (folderAStudioEntries.length > 0) {
    const isFiltered = Boolean(q || activeRoleFilter);
    const folderExpanded = isFiltered ? !store.astudioFolderFilterCollapsed : Boolean(store.astudioFolderOpen);
    let runningCnt = 0;
    let attentionCnt = 0;
    for (const ent of folderAStudioEntries) {
      if (ent.kind === 'history') continue;
      const rs = ent.item && ent.item.run_state;
      if (rs === 'running') runningCnt++;
      else if (rs === 'needs_review' || rs === 'error' || rs === 'waiting') attentionCnt++;
    }
    const statusPills = (runningCnt > 0 ? '<span class="astudio-folder-pill running">' + runningCnt + ' 运行中</span>' : '')
      + (attentionCnt > 0 ? '<span class="astudio-folder-pill attention">' + attentionCnt + ' 待处理</span>' : '');
    html += '<div class="astudio-folder' + (folderExpanded ? ' open' : '') + '">'
      + '<div class="astudio-folder-header">'
      + '<button type="button" class="astudio-folder-toggle" data-act="toggle-astudio-folder" aria-expanded="' + (folderExpanded ? 'true' : 'false') + '">'
      + '<img class="prov-icon astudio-folder-icon" src="/assets/web/icons/astudio.svg" alt="" aria-hidden="true" width="16" height="16" decoding="async">'
      + '<span class="astudio-folder-title">更多 AStudio 历史对话</span>'
      + '<span class="astudio-folder-count">' + folderAStudioEntries.length + '</span>'
      + statusPills
      + '<span class="astudio-folder-chevron" aria-hidden="true">' + (folderExpanded ? '▾' : '▸') + '</span>'
      + '</button>'
      + '</div>';
    if (folderExpanded) {
      html += '<div class="astudio-folder-body">'
        + folderAStudioEntries.map(ent => renderCard(ent.item, ent.kind)).join('')
        + '</div>';
    }
    html += '</div>';
  }
  if (visOtherTabs.length > 0) {
    html += '<div class="section-header"><span>其他活跃终端 (' + visOtherTabs.length + ')</span></div>';
    html += visOtherTabs.map(t => renderCard(t, 'other')).join('');
  }
  if (visHistory.length > 0 || showExpandBtn || showCollapseBtn) {
    const regularHistCount = (q || activeRoleFilter) ? visHistory.length : allHistory.filter(c => !isFoldedAStudio(c)).length;
    html += '<div class="section-header"><span>历史对话 (' + regularHistCount + ')</span></div>';
    html += visHistory.map(c => renderCard(c, 'history')).join('');
    if (showExpandBtn) {
      html += '<button type="button" class="history-toggle-btn" data-act="expand-history">更多历史对话（还有 ' + totalHiddenCount + ' 条） ▾</button>';
    } else if (showCollapseBtn) {
      html += '<button type="button" class="history-toggle-btn" data-act="collapse-history">收起更多历史对话 ▴</button>';
    }
  }

  if (!html) {
    const hasFilter = Boolean(q || activeRoleFilter || activeStatusFilter);
    html = '<div class="empty-hint">'
      + '<div>' + (hasFilter ? '当前筛选无匹配会话' : '暂无活跃会话，点击左上角 + 新建对话') + '</div>'
      + (hasFilter ? '<button type="button" class="btn-secondary sm sidebar-clear-filter-btn" data-act="clear-sidebar-filters">清空筛选</button>' : '')
      + '</div>';
  }
  return html;
}

// Group consecutive tool items together while keeping user/assistant/system items individual.
export function buildDisplayEntries(items) {
  const entries = [];
  let prevTimeMs = 0;
  let prevDayKey = '';

  const maybePushDivider = (createdAt, anchorSeq) => {
    const ts = Date.parse(createdAt || '');
    if (!Number.isFinite(ts) || ts <= 0) return;
    const d = new Date(ts);
    const dayKey = d.getFullYear() + '-' + d.getMonth() + '-' + d.getDate();
    if (prevTimeMs === 0 || dayKey !== prevDayKey || Math.abs(ts - prevTimeMs) >= 5 * 60_000) {
      entries.push({ kind: 'divider', key: 'div_' + anchorSeq, label: formatTimeDividerLabel(ts) });
    }
    prevTimeMs = ts;
    prevDayKey = dayKey;
  };

  let i = 0;
  while (i < items.length) {
    const it = items[i];
    if (it.role === 'tool') {
      const group = [];
      while (i < items.length && items[i].role === 'tool') {
        group.push(items[i]);
        i++;
      }
      entries.push({ kind: 'tool_group', items: group, key: 'tg_' + group[0].seq });
      continue;
    }
    maybePushDivider(it.created_at, it.seq);
    entries.push({ kind: 'msg', item: it });
    i++;
  }
  return entries;
}

function extractToolCommandOrSummary(t, maxLen = 72) {
  const args = String((t && t.args_preview) || '');
  let detail = '';
  if (args) {
    const m = /(?:^|\n)[ \t]*(?:CommandLine|command|cmd)[ \t]*[:=][ \t]*(.+)/i.exec(args);
    if (m && m[1]) {
      detail = m[1].replace(/\s+/g, ' ').trim();
    }
  }
  if (!detail && t && t.summary) {
    detail = String(t.summary).replace(/\s+/g, ' ').trim();
  }
  if (detail.length > maxLen) {
    detail = detail.slice(0, maxLen - 1) + '…';
  }
  return detail;
}

function hasValidExitCode(t) {
  return t && t.exit_code !== undefined && t.exit_code !== null && t.exit_code !== '' && Number.isFinite(Number(t.exit_code));
}

function buildToolGroupSig(group, expandedTools, expandedFullOut, highlightSeq) {
  const isOpen = expandedTools.has(group.key);
  const isHit = group.items.some(x => x.seq === highlightSeq);
  const parts = [group.key, isOpen ? '1' : '0', isHit ? '1' : '0'];
  let toolIdx = 0;
  for (const it of group.items) {
    parts.push(String(it.seq), it.status || '', fastTextSig(it.thinking));
    if (Array.isArray(it.tools) && it.tools.length > 0) {
      for (const t of it.tools) {
        const outKey = group.key + '_' + toolIdx;
        const needArgsSig = isOpen || t.status === 'error' || t.status === 'running' || group.items.length === 1;
        parts.push(
          t.name || '',
          t.status || '',
          t.exit_code === undefined || t.exit_code === null ? '' : String(t.exit_code),
          fastTextSig(t.summary),
          needArgsSig ? fastTextSig(t.args_preview) : '',
          isOpen ? fastTextSig(t.output_preview) : '',
          expandedFullOut.has(outKey) ? '1' : '0'
        );
        toolIdx++;
      }
    } else {
      const outKey = group.key + '_' + toolIdx;
      parts.push('raw', fastTextSig(it.content), expandedFullOut.has(outKey) ? '1' : '0');
      toolIdx++;
    }
  }
  return parts.join('|');
}

function renderToolGroupHtml(group, expandedTools, expandedFullOut, highlightSeq) {
  const allTools = [];
  for (const it of group.items) {
    if (Array.isArray(it.tools) && it.tools.length > 0) {
      for (const t of it.tools) {
        allTools.push({ seq: it.seq, thinking: it.thinking || '', ...t });
      }
    } else {
      allTools.push({
        seq: it.seq,
        name: 'tool',
        summary: (it.content || '').slice(0, 80),
        args_preview: '',
        output_preview: it.content || '',
        status: it.status || 'done',
        thinking: it.thinking || ''
      });
    }
  }
  const summaryMeta = buildToolGroupThreeSegmentSummary(allTools);
  const runningTools = allTools.filter(t => t.status === 'running');
  const errorTools = allTools.filter(t => t.status === 'error');
  const hasRunning = runningTools.length > 0;
  const errCount = errorTools.length;
  const isPartialError = !hasRunning && errCount > 0 && errCount < allTools.length;
  const isAllError = !hasRunning && errCount > 0 && errCount === allTools.length;
  const stateCls = hasRunning ? 'running' : (isPartialError ? 'warn' : (isAllError ? 'error' : 'done'));
  const stateIcon = hasRunning ? UI_SVG_RUN : (isPartialError ? UI_SVG_WARN : (isAllError ? UI_SVG_CROSS : UI_SVG_CHECK));

  let headerSummaryHtml = '';
  let headerTooltip = '';
  let statusPillHtml = '';
  if (allTools.length === 1) {
    const t = allTools[0];
    const detail = extractToolCommandOrSummary(t, 88);
    const fullDetail = extractToolCommandOrSummary(t, 120);
    const exitTag = (t.status === 'error' && hasValidExitCode(t))
      ? (' (exit=' + Number(t.exit_code) + ')')
      : '';
    headerSummaryHtml = escapeHtml(t.name || 'tool')
      + (detail ? (' · <code class="tool-group-cmd">' + escapeHtml(detail) + '</code>') : '')
      + (exitTag ? (' <span class="tool-group-err-meta">' + escapeHtml(exitTag.trim()) + '</span>') : '');
    headerTooltip = (t.name || 'tool') + (fullDetail ? ' · ' + fullDetail : '') + exitTag;
    statusPillHtml = hasRunning
      ? '<span class="tool-group-pill running">执行中</span>'
      : (errCount > 0
        ? '<span class="tool-group-pill error">1 项失败</span>'
        : '<span class="tool-group-pill ok">成功</span>');
  } else if (hasRunning) {
    const focus = runningTools[runningTools.length - 1];
    const detail = extractToolCommandOrSummary(focus, 56);
    const fullDetail = extractToolCommandOrSummary(focus, 120);
    headerSummaryHtml = '<span class="tool-seg-text">' + escapeHtml(summaryMeta.text) + '</span>'
      + ' · 正在执行: ' + escapeHtml(focus.name || 'tool')
      + (detail ? (' · <code class="tool-group-cmd">' + escapeHtml(detail) + '</code>') : '');
    headerTooltip = summaryMeta.text + ' · 正在执行: ' + (focus.name || 'tool') + (fullDetail ? ' · ' + fullDetail : '');
    statusPillHtml = '<span class="tool-group-pill running">执行中</span>';
  } else if (errCount > 0) {
    headerSummaryHtml = '<span class="tool-seg-text">' + escapeHtml(summaryMeta.text) + '</span>';
    headerTooltip = summaryMeta.text + '\n' + errorTools.map(t => {
      const d = extractToolCommandOrSummary(t, 120);
      const ex = hasValidExitCode(t) ? (' (exit=' + Number(t.exit_code) + ')') : '';
      return (t.name || 'tool') + (d ? ': ' + d : '') + ex;
    }).join('\n');
    statusPillHtml = '<span class="tool-group-pill error tabular">' + errCount + ' 项失败</span>';
  } else {
    headerSummaryHtml = '<span class="tool-seg-text">' + escapeHtml(summaryMeta.text) + '</span>';
    headerTooltip = summaryMeta.text + ' · 共 ' + allTools.length + ' 次调用全部成功';
    statusPillHtml = '<span class="tool-group-pill ok">全部成功</span>';
  }

  const isOpen = expandedTools.has(group.key);
  const isHit = group.items.some(x => x.seq === highlightSeq);

  let bodyHtml = '';
  if (isOpen) {
    const orderedTools = sortToolsErrorsFirst(allTools);
    bodyHtml = '<div class="tool-group-body">';
    for (const { tool: t, origIdx } of orderedTools) {
      const tCls = t.status === 'running' ? 'running' : (t.status === 'error' ? 'error' : 'done');
      const tIcon = t.status === 'running' ? UI_SVG_RUN : (t.status === 'error' ? UI_SVG_CROSS : UI_SVG_CHECK);
      const outKey = group.key + '_' + origIdx;
      const rawOut = String(t.output_preview || '');
      const truncated = rawOut.length > 8000 && !expandedFullOut.has(outKey);
      const shownOut = truncated ? rawOut.slice(0, 8000) + '\n...（已截断，共 ' + rawOut.length + ' 字符）' : rawOut;

      bodyHtml += '<div class="tool-entry' + (t.status === 'error' ? ' is-error-pinned' : '') + '" data-seq="' + Number(t.seq || 0) + '">'
        + '<div class="tool-entry-head">'
        + '<span class="tool-state-icon ' + tCls + '">' + tIcon + '</span>'
        + '<span>' + escapeHtml(t.name || 'tool') + '</span>'
        + (t.status === 'error' && errCount > 0 && allTools.length > 1 ? '<span class="tool-err-pin-tag">失败置顶</span>' : '')
        + (t.exit_code !== undefined && t.exit_code !== null
          ? '<span class="tool-exit-badge' + (t.exit_code !== 0 ? ' err' : '') + '">exit=' + Number(t.exit_code) + '</span>'
          : '')
        + (t.summary ? '<span style="color:var(--text-muted);font-weight:400">' + escapeHtml(t.summary) + '</span>' : '')
        + '</div>';
      if (t.thinking) {
        bodyHtml += '<pre class="tool-pre">思考: ' + escapeHtml(t.thinking) + '</pre>';
      }
      if (t.args_preview) {
        bodyHtml += '<pre class="tool-pre">' + escapeHtml(t.args_preview) + '</pre>';
      }
      if (shownOut) {
        bodyHtml += '<pre class="tool-pre">' + escapeHtml(shownOut) + '</pre>';
      }
      if (truncated) {
        bodyHtml += '<div style="margin-top:5px"><button type="button" class="mini-btn" data-act="expand-tool-out" data-key="' + escapeHtml(outKey) + '">展开全部输出</button></div>';
      }
      bodyHtml += '</div>';
    }
    bodyHtml += '<div class="tool-group-footer" data-act="toggle-tool" data-key="' + escapeHtml(group.key) + '" title="点击收起工具详情">'
      + '<span class="collapse-hint">点击空白处可收起</span>'
      + '<div class="tool-group-footer-btns">'
      + '<button type="button" class="mini-btn" data-act="copy-tool-group" data-key="' + escapeHtml(group.key) + '">复制全部</button>'
      + '<button type="button" class="mini-btn" data-act="toggle-tool" data-key="' + escapeHtml(group.key) + '">收起 ▴</button>'
      + '</div></div></div>';
  }

  return '<div class="msg-row assistant' + (isHit ? ' highlight-hit' : '') + '" data-seq="' + group.items[0].seq + '" data-tool-group-key="' + escapeHtml(group.key) + '">'
    + '<div class="tool-group-card">'
    + '<button type="button" class="tool-group-header" data-act="toggle-tool" data-key="' + escapeHtml(group.key) + '"'
    + (headerTooltip ? (' title="' + escapeHtml(headerTooltip) + '"') : '') + '>'
    + '<span class="tool-state-icon ' + stateCls + '">' + stateIcon + '</span>'
    + '<span class="tool-group-summary">' + headerSummaryHtml + '</span>'
    + statusPillHtml
    + '<span class="tool-group-chevron" aria-hidden="true">' + (isOpen ? '▴' : '▸') + '</span>'
    + '</button>'
    + bodyHtml
    + '</div></div>';
}

function shortParentDirHint(fullPath) {
  const s = String(fullPath || '').replace(/[/\\]+$/, '');
  const idx = Math.max(s.lastIndexOf('/'), s.lastIndexOf('\\'));
  if (idx <= 0) return '';
  const dir = s.slice(0, idx);
  return dir.length > 42 ? ('…' + dir.slice(-40)) : dir;
}

function renderUserQuoteBlockHtml(quote) {
  if (!quote) return '';
  const roleLabel = escapeHtml(quote.role || 'AI 助手');
  const seqTag = quote.seq > 0 ? (' #' + Number(quote.seq)) : '';
  const head = '引用 ' + roleLabel + seqTag;
  const textHtml = escapeHtml(quote.text || '');
  if (quote.seq > 0) {
    return '<button type="button" class="msg-quote-block clickable" data-act="jump-quote" data-quote-seq="' + Number(quote.seq) + '" title="点击定位原消息 #' + Number(quote.seq) + '">'
      + '<span class="msg-quote-head">' + head + '</span>'
      + '<span class="msg-quote-text">' + textHtml + '</span>'
      + '</button>';
  }
  return '<div class="msg-quote-block">'
    + '<span class="msg-quote-head">' + head + '</span>'
    + '<span class="msg-quote-text">' + textHtml + '</span>'
    + '</div>';
}

function renderUserLocalPathsHtml(localPaths) {
  if (!Array.isArray(localPaths) || localPaths.length === 0) return '';
  return '<div class="user-local-path-strip">'
    + localPaths.map(lp => {
      const icon = lp.isDir ? UI_SVG_FOLDER : UI_SVG_FILE;
      const dirHint = shortParentDirHint(lp.path);
      const canPreview = !lp.isDir && isPreviewableFilePath(lp.path);
      return '<div class="user-local-path-pill">'
        + '<button type="button" class="user-local-path-main" data-act="copy-local-path" data-local-path="' + escapeHtml(lp.path) + '" title="点击复制完整路径：' + escapeHtml(lp.path) + '">'
        + '<span class="user-local-path-icon" aria-hidden="true">' + icon + '</span>'
        + '<span class="user-local-path-name">' + escapeHtml(lp.name || lp.path) + '</span>'
        + (dirHint ? '<span class="user-local-path-dir">' + escapeHtml(dirHint) + '</span>' : '')
        + '</button>'
        + (canPreview
          ? '<button type="button" class="user-local-path-preview" data-file-path="' + escapeHtml(lp.path) + '" title="预览该文件">预览</button>'
          : '')
        + '</div>';
    }).join('')
    + '</div>';
}

export function buildMessageNodeSpecs(store, fileSizeCache) {
  const active = store.active;
  const hasSession = !!(active.conversationId || active.boundPid > 0);
  if (!hasSession) {
    return {
      emptyMode: true,
      emptyHtml: renderCommandDashboardHtml(store),
      nodes: []
    };
  }

  const nodes = [];
  if (active.hasMore || active.loadingMore) {
    const loading = !!active.loadingMore;
    nodes.push({
      key: 'sys_load_more',
      sig: loading ? '1' : '0',
      renderHtml: () => '<div class="load-more-row"><button type="button" class="load-more-btn" data-act="load-more"'
        + (loading ? ' disabled' : '') + '>'
        + (loading ? '正在加载更早消息...' : '加载更早消息') + '</button></div>'
    });
  }

  if (active.items.length === 0 && active.optimistic.length === 0) {
    if (!active.initialized) {
      nodes.push({
        key: 'sys_loading',
        sig: 'loading',
        renderHtml: () => '<div class="chat-loading-state" role="status" aria-live="polite">'
          + '<div class="chat-skel-row"><span class="chat-skel-bar w60"></span></div>'
          + '<div class="chat-skel-row"><span class="chat-skel-bar w85"></span><span class="chat-skel-bar w45"></span></div>'
          + '<div class="chat-loading-label">正在加载对话内容...</div>'
          + '</div>'
      });
    } else {
      const live = active.boundPid > 0;
      nodes.push({
        key: 'sys_empty',
        sig: live ? 'live' : 'hist',
        renderHtml: () => '<div class="empty-hint">'
          + (live ? '全新对话已就绪，在下方输入第一条消息开始交流' : '暂无消息记录')
          + '</div>'
      });
    }
  }

  const selfShortCode = shortConvId(active.conversationId || '');
  const protoAliasMap = new Map();
  const putProtoAlias = (cid, alias) => {
    const clean = String(alias || '').trim();
    if (!cid || !clean) return;
    const sc = shortConvId(cid);
    if (sc) protoAliasMap.set(sc, clean);
  };
  for (const c of (store.conversations || [])) {
    if (c && c.conversation_id) putProtoAlias(c.conversation_id, c.alias);
  }
  for (const t of (store.tabs || [])) {
    if (t && t.conversation_id) putProtoAlias(t.conversation_id, t.alias);
  }
  if (active.team) {
    const teamLists = [
      ...(Array.isArray(active.team.peers) ? active.team.peers : []),
      ...(Array.isArray(active.team.members) ? active.team.members : [])
    ];
    for (const p of teamLists) {
      if (!p || !p.alias) continue;
      if (p.conversation_id) {
        putProtoAlias(p.conversation_id, p.alias);
      } else if (p.short_code) {
        const sc = String(p.short_code).replace(/^#/, '').trim().toLowerCase();
        if (sc) protoAliasMap.set(sc, String(p.alias).trim());
      }
    }
  }
  const isDocDark = typeof document !== 'undefined'
    && document.documentElement
    && document.documentElement.getAttribute('data-theme') === 'dark';
  const expandedProtos = (store.ui && store.ui.expandedProtocols) || null;
  const expandedRtMsgs = (store.ui && store.ui.expandedRoundtableMsgs) || null;
  const isProtoKeyExpanded = key => Boolean(
    (expandedProtos && expandedProtos.has(key)) ||
    (expandedRtMsgs && expandedRtMsgs.has(key))
  );
  const renderRtCardMd = mdText => renderMarkdown(mdText || '', { isDark: isDocDark });

  const entries = buildDisplayEntries(active.items);
  for (const entry of entries) {
    if (entry.kind === 'divider') {
      nodes.push({
        key: entry.key,
        sig: entry.label,
        renderHtml: () => '<div class="time-divider"><span>' + escapeHtml(entry.label) + '</span></div>'
      });
      continue;
    }
    if (entry.kind === 'tool_group') {
      const sig = buildToolGroupSig(entry, store.ui.expandedTools, store.ui.expandedToolFullOutput, active.highlightSeq);
      nodes.push({
        key: entry.key,
        sig,
        renderHtml: () => renderToolGroupHtml(entry, store.ui.expandedTools, store.ui.expandedToolFullOutput, active.highlightSeq)
      });
      continue;
    }
    const it = entry.item;
    const isHit = !!(active.highlightSeq && it.seq === active.highlightSeq);
    const clock = formatMessageBubbleClock(it.created_at);

    if (it.role === 'user') {
      const parsedMeta = parseUserMessageMeta(it.content);
      const explicitRtMeta = it.roundtable_meta || it.roundtableMeta || null;
      const isPlainProtocolCandidate = !parsedMeta.isVoice
        && !parsedMeta.quote
        && parsedMeta.images.length === 0
        && parsedMeta.localPaths.length === 0;
      // Pass raw it.content (preserving trailing [iFlyTerm 别名映射: ...] footer) and server roundtable_meta.
      const proto = (explicitRtMeta || isPlainProtocolCandidate)
        ? parseAgentProtocolMessage(
            { role: 'user', text: it.content, roundtable_meta: explicitRtMeta },
            { roundtableMeta: explicitRtMeta, role: 'user', selfShortCode, aliasMap: protoAliasMap }
          )
        : null;
      if (proto) {
        const isRtCard = proto.theme === 'roundtable' || proto.themeKey === 'roundtable';
        const protoKey = 'proto_' + it.seq;
        const isExpanded = isProtoKeyExpanded(protoKey);
        const rtMetaSig = isRtCard
          ? ('|rt:' + (proto.roundtableId || '') + ':' + Number(proto.round || 0) + ':' + fastTextSig(proto.topic || ''))
          : '';
        const sig = 'p|' + it.seq + '|' + (isDocDark ? 'D' : 'L') + '|' + (isExpanded ? '1' : '0')
          + '|' + (isHit ? '1' : '0') + '|' + (proto.senderAlias || '') + rtMetaSig + '|' + fastTextSig(it.content);
        nodes.push({
          key: 'seq_' + it.seq,
          sig,
          renderHtml: () => '<div class="msg-row peer-proto-row'
            + (isRtCard ? ' is-roundtable-proto' : '')
            + (isHit ? ' highlight-hit' : '')
            + '" data-seq="' + it.seq + '" data-proto-key="' + protoKey + '">'
            + renderAgentProtocolCardHtml(proto, {
                isDark: isDocDark,
                expanded: isExpanded,
                renderMarkdown: isRtCard ? renderRtCardMd : undefined
              })
            + '</div>'
        });
        continue;
      }

      const sig = 'u|' + it.seq + '|' + clock + '|' + (isHit ? '1' : '0') + '|' + fastTextSig(it.content);
      nodes.push({
        key: 'seq_' + it.seq,
        sig,
        renderHtml: () => {
          const { isVoice, quote, images, localPaths, cleanText } = parsedMeta;
          let imgHtml = '';
          if (images.length > 0) {
            imgHtml = '<div class="user-img-strip">'
              + images.map(p => '<img class="user-img-thumb" src="' + escapeHtml(fileDownloadUrl(p))
                + '" data-act="open-image" data-file-path="' + escapeHtml(p) + '" alt="附图" loading="lazy">').join('')
              + '</div>';
          }
          const localPathsHtml = renderUserLocalPathsHtml(localPaths);
          const quoteHtml = renderUserQuoteBlockHtml(quote);
          const voiceTagHtml = isVoice ? '<div class="msg-voice-tag">' + UI_SVG_MIC + '<span>语音</span></div>' : '';
          const inboundFed = parseInboundFedMessage(cleanText);
          const displayText = inboundFed ? inboundFed.body : cleanText;
          const inboundBarHtml = inboundFed ? renderInboundFedHeaderHtml(inboundFed) : '';
          const pairedHosts = (store && store.fed && Array.isArray(store.fed.hosts)) ? store.fed.hosts : [];
          const renderedTextHtml = displayText
            ? highlightCrossHostMentionsHtml(highlightAliasMentionsHtml(escapeHtml(displayText)), pairedHosts)
            : '';
          const hasBubble = !!(quoteHtml || displayText || isVoice || inboundBarHtml);
          return '<div class="msg-row user' + (isHit ? ' highlight-hit' : '') + '" data-seq="' + it.seq + '">'
            + imgHtml
            + localPathsHtml
            + (hasBubble
              ? '<div class="msg-bubble' + (inboundBarHtml ? ' has-fed-inbound' : '') + '">'
                + inboundBarHtml
                + voiceTagHtml
                + quoteHtml
                + (renderedTextHtml ? '<div class="msg-user-text">' + renderedTextHtml + '</div>' : '')
                + '</div>'
              : '')
            + '<div class="msg-footer-bar">'
            + (clock ? '<span>' + escapeHtml(clock) + '</span>' : '')
            + '<button type="button" class="msg-act-link" data-act="quote-msg" data-seq="' + it.seq + '">引用</button>'
            + '<button type="button" class="msg-act-link" data-act="copy-msg" data-seq="' + it.seq + '">复制</button>'
            + '<button type="button" class="msg-act-link" data-act="refill-msg" data-seq="' + it.seq + '">重新填入</button>'
            + '</div></div>';
        }
      });
      continue;
    }

    // Assistant or system bubble
    let assistantOutboundProto = null;
    if (it.role === 'assistant') {
      const explicitRtMeta = it.roundtable_meta || it.roundtableMeta || null;
      const assistantProto = parseAgentProtocolMessage(
        {
          role: 'assistant',
          text: it.content,
          status: it.status,
          images: it.images,
          attachments: it.attachments,
          hasQuote: it.hasQuote,
          quoteText: it.quoteText,
          roundtable_meta: explicitRtMeta
        },
        {
          roundtableMeta: explicitRtMeta,
          role: 'assistant',
          status: it.status,
          selfShortCode,
          aliasMap: protoAliasMap
        }
      );
      if (assistantProto && (assistantProto.theme === 'roundtable' || assistantProto.themeKey === 'roundtable')) {
        const protoKey = 'proto_' + it.seq;
        const isExpanded = isProtoKeyExpanded(protoKey);
        const rtMetaSig = '|rt:' + (assistantProto.roundtableId || '') + ':' + Number(assistantProto.round || 0)
          + ':' + fastTextSig(assistantProto.topic || '');
        const sig = 'pr|' + it.seq + '|' + (isDocDark ? 'D' : 'L') + '|' + (isExpanded ? '1' : '0')
          + '|' + (isHit ? '1' : '0') + rtMetaSig + '|' + fastTextSig(it.content);
        nodes.push({
          key: 'seq_' + it.seq,
          sig,
          renderHtml: () => '<div class="msg-row peer-proto-row is-roundtable-proto is-rt-reply'
            + (isHit ? ' highlight-hit' : '')
            + '" data-seq="' + it.seq + '" data-proto-key="' + protoKey + '">'
            + renderAgentProtocolCardHtml(assistantProto, {
                isDark: isDocDark,
                expanded: isExpanded,
                renderMarkdown: renderRtCardMd
              })
            + '</div>'
        });
        continue;
      }
      if (assistantProto && assistantProto.isOutboundReceipt) {
        assistantOutboundProto = assistantProto;
      }
    }

    const thinkKey = 'th_' + it.seq;
    const thinkOpen = store.ui.expandedThinkings.has(thinkKey);
    const isLastItem = active.items.length > 0 && active.items[active.items.length - 1].seq === it.seq;
    const isThinkingStreaming = Boolean(
      it.thinking
      && !String(it.content || '').trim()
      && (it.status === 'streaming' || (isLastItem && active.runState === 'running'))
    );
    let thinkStartedAtMs = 0;
    let thinkFallbackMs = 0;
    if (it.thinking) {
      if (!store.ui.thinkingTimers) store.ui.thinkingTimers = new Map();
      const parsedCreated = Date.parse(it.created_at || '');
      let rec = store.ui.thinkingTimers.get(thinkKey);
      if (isThinkingStreaming) {
        if (!rec) {
          rec = {
            startedAtMs: (Number.isFinite(parsedCreated) && parsedCreated > 0) ? parsedCreated : Date.now(),
            durationMs: 0
          };
          store.ui.thinkingTimers.set(thinkKey, rec);
        }
        thinkStartedAtMs = rec.startedAtMs;
      } else if (rec) {
        if (!rec.durationMs && rec.startedAtMs > 0) {
          rec.durationMs = Math.max(1000, Date.now() - rec.startedAtMs);
        }
        thinkFallbackMs = rec.durationMs || 0;
      }
    }
    const thinkDurStr = isThinkingStreaming
      ? formatThinkingElapsedSec(thinkStartedAtMs)
      : formatThinkingDurationSec(it, thinkFallbackMs);

    const renderThinkingBoxHtml = () => {
      if (!it.thinking) return '';
      const headLabel = isThinkingStreaming
        ? ('思考中' + (thinkDurStr ? (' ' + thinkDurStr) : '…'))
        : ('已思考' + (thinkDurStr ? (' ' + thinkDurStr) : ''));
      const startedAttr = (isThinkingStreaming && thinkStartedAtMs > 0)
        ? (' data-thinking-started-at="' + thinkStartedAtMs + '"')
        : '';
      const actionLabel = thinkOpen ? '收起 ▴' : (isThinkingStreaming ? '展开全文 ▾' : '展开 ▾');
      const peekText = (!thinkOpen && isThinkingStreaming) ? extractThinkingPeekText(it.thinking, 3) : '';
      return '<div class="thinking-box' + (isThinkingStreaming ? ' is-streaming' : ' is-done') + (thinkOpen ? ' is-open' : '') + '">'
        + '<button type="button" class="thinking-toggle" data-act="toggle-thinking" data-key="' + thinkKey + '" aria-expanded="' + (thinkOpen ? 'true' : 'false') + '">'
        + '<span class="thinking-toggle-left">' + UI_SVG_SPARKLE + '<span class="thinking-toggle-label tabular"' + startedAttr + '>' + escapeHtml(headLabel) + '</span></span>'
        + '<span class="thinking-toggle-action">' + escapeHtml(actionLabel) + '</span>'
        + '</button>'
        + (peekText
          ? '<div class="thinking-peek" data-act="toggle-thinking" data-key="' + thinkKey + '" title="点击展开完整思考内容">' + escapeHtml(peekText) + '</div>'
          : '')
        + (thinkOpen
          ? '<div class="thinking-content">' + escapeHtml(it.thinking) + '</div>'
            + '<div class="thinking-actions" data-act="toggle-thinking" data-key="' + thinkKey + '" title="点击收起思考过程">'
            + '<span class="collapse-hint">点击空白处可收起</span>'
            + '<div style="display:inline-flex;gap:6px">'
            + '<button type="button" class="mini-btn" data-act="copy-thinking" data-seq="' + it.seq + '">复制思考</button>'
            + '<button type="button" class="mini-btn" data-act="toggle-thinking" data-key="' + thinkKey + '">收起思考 ▴</button>'
            + '</div></div>'
          : '')
        + '</div>';
    };

    if (assistantOutboundProto) {
      const protoKey = 'proto_' + it.seq;
      const isExpanded = isProtoKeyExpanded(protoKey);
      const sig = 'pa|' + it.seq + '|' + (isDocDark ? 'D' : 'L') + '|' + (isExpanded ? '1' : '0')
        + '|' + (isHit ? '1' : '0')
        + '|' + (thinkOpen ? '1' : '0')
        + '|' + (isThinkingStreaming ? ('S:' + thinkStartedAtMs) : ('D:' + thinkDurStr))
        + '|' + (assistantOutboundProto.themeKey || '')
        + '|' + (assistantOutboundProto.peerAlias || '')
        + '|' + fastTextSig(it.thinking)
        + '|' + fastTextSig(it.content);
      nodes.push({
        key: 'seq_' + it.seq,
        sig,
        renderHtml: () => '<div class="msg-row peer-proto-row is-assistant-outbound'
          + (isHit ? ' highlight-hit' : '')
          + '" data-seq="' + it.seq + '" data-proto-key="' + protoKey + '">'
          + renderThinkingBoxHtml()
          + renderAgentProtocolCardHtml(assistantOutboundProto, {
              isDark: isDocDark,
              expanded: isExpanded,
              renderMarkdown: renderRtCardMd
            })
          + '</div>'
      });
      continue;
    }

    const roleCls = it.role === 'system' ? 'system' : 'assistant';
    const sig = roleCls + '|' + it.seq + '|' + clock + '|' + (it.model || '')
      + '|' + (isHit ? '1' : '0')
      + '|' + (thinkOpen ? '1' : '0')
      + '|' + (isThinkingStreaming ? ('S:' + thinkStartedAtMs) : ('D:' + thinkDurStr))
      + '|' + fastTextSig(it.thinking)
      + '|' + fastTextSig(it.content);

    nodes.push({
      key: 'seq_' + it.seq,
      sig,
      renderHtml: () => {
        const thinkHtml = renderThinkingBoxHtml();

        const bodyMd = renderMarkdown(it.content || '');
        const files = extractAssistantFiles(it.content || '');
        let filesHtml = '';
        if (files.deliverables.length > 0) {
          const imgDeliverables = [];
          const otherDeliverables = [];
          for (const f of files.deliverables) {
            if (isImageFilePath(f.path)) imgDeliverables.push(f);
            else otherDeliverables.push(f);
          }
          if (imgDeliverables.length > 0) {
            filesHtml += '<div class="assistant-img-grid">' + imgDeliverables.map(f => {
              const cachedSize = fileSizeCache.get(f.path);
              const sizeLabel = cachedSize > 0 ? (' · ' + formatFileSize(cachedSize)) : '';
              return '<button type="button" class="img-thumb-card" data-act="open-image" data-file-path="' + escapeHtml(f.path)
                + '" data-file-card="' + escapeHtml(f.path) + '" title="点击预览大图：' + escapeHtml(f.path) + '">'
                + '<span class="img-thumb-frame">'
                + '<img class="img-thumb-img" src="' + escapeHtml(fileDownloadUrl(f.path)) + '" alt="' + escapeHtml(f.name) + '" loading="lazy" decoding="async">'
                + '<span class="img-thumb-fallback">' + UI_SVG_IMAGE + ' 预览</span>'
                + '</span>'
                + '<span class="img-thumb-meta file-card-name">' + escapeHtml(f.name + sizeLabel) + '</span>'
                + '</button>';
            }).join('') + '</div>';
          }
          if (otherDeliverables.length > 0) {
            filesHtml += '<div class="file-attach-list">' + otherDeliverables.map(f => {
              const cachedSize = fileSizeCache.get(f.path);
              const sizeLabel = cachedSize > 0 ? (' · ' + formatFileSize(cachedSize)) : '';
              const canPreview = isPreviewableFilePath(f.path);
              return '<div class="file-card" data-file-card="' + escapeHtml(f.path) + '">'
                + '<span class="file-ext-badge">' + escapeHtml(f.ext) + '</span>'
                + '<div class="file-card-info"' + (canPreview ? (' data-act="preview-file" data-file-path="' + escapeHtml(f.path) + '" style="cursor:pointer"') : '') + '>'
                + '<div class="file-card-name">' + escapeHtml(f.name + sizeLabel) + '</div>'
                + '<div class="file-card-path">' + escapeHtml(f.path) + '</div></div>'
                + '<div class="file-card-actions">'
                + (canPreview ? ('<button type="button" class="mini-btn" data-act="preview-file" data-file-path="' + escapeHtml(f.path) + '">预览</button>') : '')
                + '<a class="mini-btn" style="text-decoration:none" href="' + escapeHtml(fileDownloadUrl(f.path)) + '" download>下载</a>'
                + '</div></div>';
            }).join('') + '</div>';
          }
        }
        if (files.pills.length > 0) {
          filesHtml += '<div class="file-pill-row">' + files.pills.map(f =>
            '<button type="button" class="file-pill" data-file-path="' + escapeHtml(f.path) + '" title="' + escapeHtml(f.path) + '">' + UI_SVG_FILE + '<span>' + escapeHtml(f.name) + '</span></button>'
          ).join('') + '</div>';
        }

        return '<div class="msg-row ' + roleCls + (isHit ? ' highlight-hit' : '') + '" data-seq="' + it.seq + '">'
          + '<div class="msg-bubble">'
          + thinkHtml
          + '<div class="md-body">' + (bodyMd || (it.thinking ? '' : '<span style="color:var(--text-muted)">（空内容）</span>')) + '</div>'
          + filesHtml
          + '<div class="msg-footer-bar">'
          + (clock ? '<span>' + escapeHtml(clock) + '</span>' : '')
          + (it.model ? '<span>' + escapeHtml(it.model) + '</span>' : '')
          + (it.role !== 'system'
            ? '<button type="button" class="msg-act-link" data-act="quote-msg" data-seq="' + it.seq + '">引用</button>'
            : '')
          + '<button type="button" class="msg-act-link" data-act="copy-msg" data-seq="' + it.seq + '">复制</button>'
          + (it.role !== 'system' && (it.content || '').trim()
            ? '<button type="button" class="msg-act-link" data-act="share-msg" data-seq="' + it.seq + '">分享卡片</button>'
            : '')
          + '</div></div></div>';
      }
    });
  }

  // Optimistic user prompts (4 states)
  for (const op of active.optimistic) {
    const sig = 'op|' + op.status + '|' + (op.verifying ? '1' : '0') + '|' + (op.mode || '') + '|' + (op.error || '') + '|' + fastTextSig(op.text);
    nodes.push({
      key: op.localId,
      sig,
      renderHtml: () => {
        const { isVoice, quote, images, localPaths, cleanText } = parseUserMessageMeta(op.text);
        let stHtml = '';
        if (op.status === 'sending') {
          stHtml = '<div class="opt-status sending">' + (op.mode === 'steer' ? (UI_SVG_BOLT + ' 正在引导发送...') : '发送中...') + '</div>';
        } else if (op.status === 'sent') {
          stHtml = '<div class="opt-status">已发出 · 等待终端响应</div>';
        } else if (op.status === 'unconfirmed') {
          stHtml = op.verifying
            ? '<div class="opt-status sending">正在核验终端状态...</div>'
            : '<div class="opt-status unconfirmed">终端未确认 '
              + '<button type="button" data-act="retry-opt" data-opt-id="' + escapeHtml(op.localId) + '">重发</button>'
              + '<button type="button" data-act="edit-opt" data-opt-id="' + escapeHtml(op.localId) + '">编辑</button>'
              + '<button type="button" data-act="drop-opt" data-opt-id="' + escapeHtml(op.localId) + '">移除</button></div>';
        } else if (op.status === 'failed') {
          stHtml = '<div class="opt-status failed">发送失败' + (op.error ? '：' + escapeHtml(op.error) : '') + ' '
            + '<button type="button" data-act="retry-opt" data-opt-id="' + escapeHtml(op.localId) + '">重试</button>'
            + '<button type="button" data-act="edit-opt" data-opt-id="' + escapeHtml(op.localId) + '">编辑</button>'
            + '<button type="button" data-act="drop-opt" data-opt-id="' + escapeHtml(op.localId) + '">放弃</button></div>';
        }
        const localPathsHtml = renderUserLocalPathsHtml(localPaths);
        const quoteHtml = renderUserQuoteBlockHtml(quote);
        const voiceTagHtml = isVoice ? '<div class="msg-voice-tag">' + UI_SVG_MIC + '<span>语音</span></div>' : '';
        const bodyText = cleanText || (!images.length && !localPaths.length && !quote && !isVoice ? op.text : '');
        const hasBubble = !!(quoteHtml || bodyText || isVoice);
        return '<div class="msg-row user">'
          + (images.length ? '<div class="user-img-strip">' + images.map(p => '<img class="user-img-thumb" src="' + escapeHtml(fileDownloadUrl(p)) + '" alt="附图">').join('') + '</div>' : '')
          + localPathsHtml
          + (hasBubble
            ? '<div class="msg-bubble">'
              + voiceTagHtml
              + quoteHtml
              + (bodyText ? '<div class="msg-user-text">' + highlightAliasMentionsHtml(escapeHtml(bodyText)) + '</div>' : '')
              + '</div>'
            : '')
          + stHtml
          + '</div>';
      }
    });
  }

  const planSteps = Array.isArray(active.planSteps) ? active.planSteps : [];
  const isRunning = active.runState === 'running';
  if (isRunning || planSteps.length > 0) {
    if (planSteps.length === 0) {
      nodes.push({
        key: 'sys_typing',
        sig: '1',
        renderHtml: () => '<div class="typing-footer"><span class="spinner"></span><span>思考 / 处理中...</span></div>'
      });
    } else {
      const collapsed = !!(store.ui && store.ui.planStepsCollapsed);
      const normStatus = (raw) => {
        const s = String(raw || '').trim().toLowerCase().replace(/[-\s]+/g, '_');
        if (s === 'done' || s === 'completed' || s === 'complete' || s === 'finished' || s === 'success') return 'done';
        if (s === 'in_progress' || s === 'running' || s === 'active' || s === 'working') return 'in_progress';
        if (s === 'failed' || s === 'fail' || s === 'error') return 'failed';
        if (s === 'skipped' || s === 'skip' || s === 'cancelled' || s === 'canceled') return 'skipped';
        return 'pending';
      };
      const stepSig = (isRunning ? 'R' : 'I') + '|' + (collapsed ? 'C' : 'E') + '|'
        + JSON.stringify(planSteps.map(s => [normStatus(s.status), String(s.title || '')]));
      nodes.push({
        key: 'sys_typing',
        sig: stepSig,
        renderHtml: () => {
          let doneCount = 0;
          let failedCount = 0;
          for (const s of planSteps) {
            const st = normStatus(s.status);
            if (st === 'done') doneCount++;
            else if (st === 'failed') failedCount++;
          }
          const statusLabel = isRunning
            ? '思考 / 处理中...'
            : (failedCount > 0 ? '存在失败步骤' : '进行中步骤');
          const iconFor = (st) => {
            if (st === 'done') return UI_SVG_CHECK;
            if (st === 'in_progress') return '●';
            if (st === 'failed') return UI_SVG_CROSS;
            if (st === 'skipped') return '–';
            return '○';
          };
          const listHtml = collapsed ? '' : '<ul class="plan-steps-list">' + planSteps.map((s) => {
            const st = normStatus(s.status);
            return '<li class="plan-step-item is-' + st + '">'
              + '<span class="plan-step-icon is-' + st + '" aria-hidden="true">' + iconFor(st) + '</span>'
              + '<span class="plan-step-title">' + escapeHtml(s.title || '') + '</span>'
              + '</li>';
          }).join('') + '</ul>';
          return '<div class="plan-steps-card' + (isRunning ? ' is-running' : '') + '">'
            + '<button type="button" class="plan-steps-head" data-act="toggle-plan-steps" aria-expanded="' + (!collapsed) + '">'
            + (isRunning ? '<span class="spinner"></span>' : '<span class="plan-steps-head-dot" aria-hidden="true">∷</span>')
            + '<span class="plan-steps-count">' + doneCount + '/' + planSteps.length + ' 步</span>'
            + '<span class="plan-steps-sep" aria-hidden="true">·</span>'
            + '<span class="plan-steps-status">' + statusLabel + '</span>'
            + '<span class="plan-steps-chevron" aria-hidden="true">' + (collapsed ? '▸' : '▾') + '</span>'
            + '</button>'
            + listHtml
            + '</div>';
        }
      });
    }
  }

  return { emptyMode: false, emptyHtml: '', nodes };
}

export function renderMessagesHtml(store, fileSizeCache) {
  const spec = buildMessageNodeSpecs(store, fileSizeCache);
  if (spec.emptyMode) return spec.emptyHtml;
  return '<div class="chat-messages-inner">' + spec.nodes.map(n => n.renderHtml()).join('') + '</div>';
}

// Render pending_question card with preserved user selection drafts.
export function renderPendingQuestionHtml(store) {
  const pq = store.active.pendingQuestion;
  if (!pq || !Array.isArray(pq.questions) || pq.questions.length === 0 || store.active.boundPid <= 0 || store.active.rootConversationId) {
    return '';
  }
  const qid = pq.id || ('q_' + pq.seq);
  if (!store.ui.questionDrafts.has(qid)) {
    setBoundedMap(store.ui.questionDrafts, qid, pq.questions.map(() => ({
      selected: new Set(),
      useOther: false,
      otherText: ''
    })), 200);
  }
  const drafts = store.ui.questionDrafts.get(qid);

  let allValid = true;
  let bodyHtml = '';
  pq.questions.forEach((q, qi) => {
    const d = drafts[qi] || { selected: new Set(), useOther: false, otherText: '' };
    const qValid = d.selected.size > 0 || (d.useOther && d.otherText.trim().length > 0);
    if (!qValid) allValid = false;

    bodyHtml += '<div class="q-block">'
      + '<div class="q-title"><span class="q-type-tag">' + (q.is_multi_select ? '多选' : '单选') + '</span>'
      + '<span>' + escapeHtml(q.question || '') + '</span></div>'
      + '<div class="q-options">';

    (q.options || []).forEach((opt, oi) => {
      const sel = d.selected.has(oi);
      const isRec = /^\(Recommended\)\s*/i.test(opt);
      const cleanOpt = opt.replace(/^\(Recommended\)\s*/i, '');
      bodyHtml += '<button type="button" class="q-opt' + (sel ? ' selected' : '') + '"'
        + ' data-q-act="toggle-opt" data-qid="' + escapeHtml(qid) + '" data-qi="' + qi + '" data-oi="' + oi + '">'
        + '<span>' + (sel ? (q.is_multi_select ? UI_SVG_BOX_CHECK : '●') : (q.is_multi_select ? UI_SVG_BOX_EMPTY : '○')) + '</span>'
        + (isRec ? '<span class="rec-tag">推荐</span>' : '')
        + '<span>' + escapeHtml(cleanOpt) + '</span></button>';
    });

    bodyHtml += '<button type="button" class="q-opt' + (d.useOther ? ' selected' : '') + '"'
      + ' data-q-act="toggle-other" data-qid="' + escapeHtml(qid) + '" data-qi="' + qi + '">'
      + '<span>' + (d.useOther ? (q.is_multi_select ? UI_SVG_BOX_CHECK : '●') : (q.is_multi_select ? UI_SVG_BOX_EMPTY : '○')) + '</span>'
      + '<span>其他（自定义输入内容）</span></button>';

    if (d.useOther) {
      bodyHtml += '<textarea class="q-other-input" data-q-other="' + escapeHtml(qid) + '" data-qi="' + qi + '" placeholder="请输入自定义回答...">'
        + escapeHtml(d.otherText) + '</textarea>';
    }
    bodyHtml += '</div></div>';
  });

  return '<div class="pending-card">'
    + '<div class="pending-card-head"><span class="pending-card-title">' + UI_SVG_HAND + '<span>Agent 等待你的确认</span></span>'
    + '<button type="button" class="mini-btn" data-q-act="skip">跳过 / Esc</button></div>'
    + '<div class="pending-card-body">' + bodyHtml + '</div>'
    + '<div class="pending-card-foot">'
    + '<button type="button" class="btn-primary" data-q-act="submit" data-qid="' + escapeHtml(qid) + '"'
    + (allValid ? '' : ' disabled') + '>提交回答</button>'
    + '</div></div>';
}

// Render all 4 kinds of pending_auth_prompt: askpass, pty_secret, oauth_handoff, tui_confirm.
export function renderPendingAuthHtml(store) {
  const ap = store.active.pendingAuthPrompt;
  if (!ap || !ap.prompt_id || isAuthPromptExpired(ap)) return '';
  const pid = ap.wt_pid || store.active.boundPid;

  if (ap.kind === 'tui_confirm') {
    const dynOpts = Array.isArray(ap.options) && ap.options.length > 0
      ? ap.options
      : [
          { key: 'exit', label: '拒绝并退出', style: 'danger' },
          { key: 'trust', label: '信任并继续', style: 'primary' }
        ];
    const btnsHtml = dynOpts.map(opt => {
      const cls = opt.style === 'danger' ? 'btn-danger' : (opt.style === 'secondary' ? 'btn-secondary' : 'btn-primary');
      return '<button type="button" class="' + cls + '" data-auth-act="tui-choice" data-choice="'
        + escapeHtml(opt.key || '') + '">' + escapeHtml(opt.label || opt.key || '确认') + '</button>';
    }).join('');
    return '<div class="pending-card auth-card" data-auth-id="' + escapeHtml(ap.prompt_id) + '" data-auth-pid="' + Number(pid) + '">'
      + '<div class="pending-card-head"><span class="pending-card-title">' + UI_SVG_SHIELD + '<span>目录信任确认</span></span>'
      + '<button type="button" class="mini-btn" data-auth-act="cancel">忽略</button></div>'
      + '<div class="pending-card-body">'
      + '<div class="auth-meta">' + escapeHtml(ap.title || 'CLI 请求确认信任当前工作目录')
      + (ap.source_hint ? ' · ' + escapeHtml(ap.source_hint) : '') + '</div>'
      + '</div>'
      + '<div class="pending-card-foot">' + btnsHtml + '</div></div>';
  }

  if (ap.kind === 'oauth_handoff') {
    const safeAuthUrl = /^https:\/\//i.test(ap.authorize_url || '') ? ap.authorize_url : '';
    const needCb = Number(ap.callback_port || 0) >= 1024;
    return '<div class="pending-card auth-card" data-auth-id="' + escapeHtml(ap.prompt_id) + '" data-auth-pid="' + Number(pid) + '">'
      + '<div class="pending-card-head"><span class="pending-card-title">' + UI_SVG_KEY + '<span>网页登录授权 (OAuth)</span></span>'
      + '<button type="button" class="mini-btn" data-auth-act="cancel">忽略</button></div>'
      + '<div class="pending-card-body">'
      + '<div class="auth-meta">' + escapeHtml(ap.title || '终端触发了网页登录流程')
      + (ap.process_name ? ' · ' + escapeHtml(ap.process_name) : '') + '</div>'
      + (ap.device_code
        ? '<div class="auth-code-box"><span>设备码: ' + escapeHtml(ap.device_code) + '</span>'
          + '<button type="button" class="mini-btn" data-auth-act="copy-code" data-code="' + escapeHtml(ap.device_code) + '">复制</button></div>'
        : '')
      + (safeAuthUrl
        ? '<div style="margin-bottom:8px"><a class="btn-primary" style="display:inline-block;text-decoration:none" href="'
          + escapeHtml(safeAuthUrl) + '" target="_blank" rel="noopener noreferrer">在新标签打开授权网页 ↗</a></div>'
        : '')
      + (needCb
        ? '<div class="field-group"><label class="field-label">授权完成后，粘贴浏览器地址栏中的 http://localhost:'
          + Number(ap.callback_port) + escapeHtml(ap.callback_path || '') + '... 回调地址：</label>'
          + '<input class="field-input" id="oauthCallbackInput" type="text" placeholder="http://localhost:' + Number(ap.callback_port) + '/..."></div>'
          + '<div class="auth-inline-error hidden" role="alert"></div>'
        : '')
      + '</div>'
      + (needCb
        ? '<div class="pending-card-foot"><button type="button" class="btn-primary" data-auth-act="oauth-submit">转发回调到电脑</button></div>'
        : '')
      + '</div>';
  }

  // askpass or pty_secret
  const isPtySecret = ap.kind === 'pty_secret';
  const echoWarn = isPtySecret && ap.echo_state !== 'disabled';
  const fields = Array.isArray(ap.fields) && ap.fields.length > 0
    ? ap.fields
    : [{ key: 'secret', label: '请输入凭据 / 密码', kind: 'password', required: true }];

  let fieldsHtml = '';
  for (const f of fields) {
    const isPwd = f.kind === 'password';
    fieldsHtml += '<div class="field-group" style="margin-bottom:8px">'
      + '<label class="field-label">' + escapeHtml(f.label || f.key) + (f.required ? ' *' : '') + '</label>'
      + '<div style="display:flex;gap:6px">'
      + '<input class="field-input auth-field-input" data-field-key="' + escapeHtml(f.key) + '"'
      + ' data-required="' + (f.required ? '1' : '0') + '"'
      + ' data-field-label="' + escapeHtml(f.label || f.key) + '"'
      + ' type="' + (isPwd ? 'password' : 'text') + '"'
      + ' placeholder="' + escapeHtml(f.placeholder || '') + '" autocomplete="off">'
      + (isPwd ? '<button type="button" class="mini-btn" data-auth-act="toggle-pwd">显示</button>' : '')
      + '</div></div>';
  }

  return '<div class="pending-card auth-card" data-auth-id="' + escapeHtml(ap.prompt_id) + '" data-auth-pid="' + Number(pid) + '">'
    + '<div class="pending-card-head"><span class="pending-card-title">' + UI_SVG_LOCK + '<span>' + escapeHtml(isPtySecret ? '终端安全输入' : 'SSH / Git 凭据请求') + '</span></span>'
    + '<button type="button" class="mini-btn" data-auth-act="cancel">忽略</button></div>'
    + '<div class="pending-card-body">'
    + '<div class="auth-meta">' + escapeHtml(ap.title || '')
    + (ap.source_hint ? ' · ' + escapeHtml(ap.source_hint) : '')
    + '（安全通道直传，不写入对话记录、不保存至磁盘）</div>'
    + (echoWarn
      ? '<div class="auth-warn">' + UI_SVG_WARN + ' 终端当前回显状态为 ' + escapeHtml(ap.echo_state || 'unknown')
        + '，直接注入可能会在终端画面中可见，请确认是否继续。</div>'
      : '')
    + fieldsHtml
    + '<div class="auth-inline-error hidden" role="alert"></div>'
    + '</div>'
    + '<div class="pending-card-foot">'
    + '<button type="button" class="btn-secondary" data-auth-act="cancel-ctrlc">取消并发 Ctrl+C</button>'
    + '<button type="button" class="btn-primary" data-auth-act="submit-secret" data-echo-warn="' + (echoWarn ? '1' : '0') + '">安全提交</button>'
    + '</div></div>';
}

function summarizeQueuedPromptText(rawText) {
  const meta = parseUserMessageMeta(rawText || '');
  const parts = [];
  if (meta.isVoice) {
    parts.push('[语音]');
  }
  if (meta.quote) {
    parts.push(meta.quote.seq > 0 ? ('[引用 #' + meta.quote.seq + ']') : '[引用]');
  }
  if (meta.images.length > 0) {
    parts.push(meta.images.length === 1 ? '[图片]' : ('[图片×' + meta.images.length + ']'));
  }
  if (meta.localPaths.length > 0) {
    if (meta.localPaths.length === 1) {
      parts.push((meta.localPaths[0].isDir ? '[目录] ' : '[路径] ') + meta.localPaths[0].name);
    } else {
      parts.push('[本地路径×' + meta.localPaths.length + ']');
    }
  }
  const clean = (meta.cleanText || '').replace(/\s+/g, ' ').trim();
  if (clean) parts.push(clean);
  return parts.join(' ') || String(rawText || '').replace(/\s+/g, ' ').trim();
}

function formatQueueTimeHM(ms) {
  const n = Number(ms || 0);
  if (!Number.isFinite(n) || n <= 0) return '';
  const d = new Date(n);
  if (Number.isNaN(d.getTime())) return '';
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  return hh + ':' + mm;
}

export function renderQueueTrayHtml(store) {
  const q = store.active.queuedPrompts || [];
  if (q.length === 0) return '';
  const collapsed = store.ui.queueCollapsed;
  let html = '<div class="queue-head" data-qtray-act="toggle" title="' + (collapsed ? '点击展开待发送队列' : '点击收起待发送队列') + '">'
    + '<span>待发送队列 (' + q.length + ' · 电脑托管 · 离线可续发)</span>'
    + '<div class="queue-head-btns">'
    + '<button type="button" class="mini-btn" data-qtray-act="clear">清空</button>'
    + '<button type="button" class="mini-btn" data-qtray-act="toggle">' + (collapsed ? '展开 ▸' : '收起 ▾') + '</button>'
    + '</div></div>';
  if (!collapsed) {
    html += '<div class="queue-items">' + q.map(item => {
      const summary = summarizeQueuedPromptText(item.text);
      const tStr = formatQueueTimeHM(item.created_at);
      return '<div class="queue-item" data-qid="' + escapeHtml(item.id) + '">'
        + '<span class="queue-item-text" title="' + escapeHtml(summary) + '">' + escapeHtml(summary) + '</span>'
        + (tStr ? '<span class="queue-item-time">' + escapeHtml(tStr) + '</span>' : '')
        + '<button type="button" class="mini-btn" data-qtray-act="steer" data-qid="' + escapeHtml(item.id) + '" title="立即引导发送 (Alt+M)">' + UI_SVG_BOLT + ' 引导</button>'
        + '<button type="button" class="mini-btn" data-qtray-act="edit" data-qid="' + escapeHtml(item.id) + '" title="编辑回填">编辑</button>'
        + '<button type="button" class="mini-btn" data-qtray-act="del" data-qid="' + escapeHtml(item.id) + '" title="删除">删除</button>'
        + '</div>';
    }).join('') + '</div>';
  }
  return html;
}

export function renderSuggestTrayHtml(suggestState) {
  if (!suggestState || !suggestState.open) return '';
  const { mode, atTab, items, activeIndex, title, fedStage2 } = suggestState;
  let head = '<div class="suggest-head">';
  if (mode === 'at' && atTab === 'session' && fedStage2 && fedStage2.handle) {
    head += '<span class="suggest-fed-nav">'
      + '<button type="button" class="mini-btn" data-sug-fed-back="1" title="返回跨机主机列表">← 跨机 · @' + escapeHtml(fedStage2.handle) + '</button>'
      + (fedStage2.transport ? '<span class="fed-mini-tag green">' + escapeHtml(fedStage2.transport) + '</span>' : '')
      + '</span>'
      + '<div class="suggest-tabs">'
      + '<button type="button" class="mini-btn" data-sug-fed-refresh="' + escapeHtml(fedStage2.handle) + '" title="刷新远端暴露会话">刷新</button>'
      + '</div>';
  } else {
    head += '<span>' + escapeHtml(title || '') + '</span>';
    if (mode === 'at') {
      head += '<div class="suggest-tabs">'
        + '<button type="button" class="suggest-tab' + (atTab === 'session' ? ' active' : '') + '" data-sug-tab="session">活跃会话</button>'
        + '<button type="button" class="suggest-tab' + (atTab === 'file' ? ' active' : '') + '" data-sug-tab="file">电脑路径</button>'
        + '</div>';
    }
  }
  head += '</div>';

  if (fedStage2 && fedStage2.loading) {
    return head + '<div class="fed-skel-list compact"><div class="fed-skel-line"></div><div class="fed-skel-line"></div></div>';
  }
  if (fedStage2 && fedStage2.error) {
    return head + '<div class="empty-hint" style="padding:12px">' + escapeHtml(fedStage2.error)
      + ' <button type="button" class="mini-btn" data-sug-fed-refresh="' + escapeHtml(fedStage2.handle) + '">重试</button></div>';
  }

  if (!items || items.length === 0) {
    return head + '<div class="empty-hint" style="padding:12px">' + escapeHtml(suggestState.emptyText || '无匹配项') + '</div>';
  }

  let lastGroup = '';
  const list = '<div class="suggest-list">' + items.map((it, idx) => {
    let groupHtml = '';
    if (it.groupLabel && it.groupLabel !== lastGroup) {
      lastGroup = it.groupLabel;
      groupHtml = '<div class="suggest-group-head"><span>' + escapeHtml(it.groupLabel) + '</span>'
        + (it.groupBadge ? '<span class="fed-mini-tag red">' + escapeHtml(it.groupBadge) + '</span>' : '')
        + '</div>';
    }
    if (it.kind === 'fed_host') {
      return groupHtml + '<button type="button" class="suggest-item suggest-fed-host' + (idx === activeIndex ? ' active' : '') + (it.disabled ? ' disabled' : '') + '" data-sug-idx="' + idx + '"' + (it.disabled ? ' disabled' : '') + '>'
        + '<span class="fed-dot ' + escapeHtml(it.dotCls || 'muted') + '" aria-hidden="true"></span>'
        + '<div class="suggest-session-main">'
        + '<div class="suggest-session-top">'
        + '<span class="fed-sug-handle mono">@' + escapeHtml(it.handle) + '</span>'
        + (it.hostLabel ? '<span class="suggest-session-title">' + escapeHtml(it.hostLabel) + '</span>' : '')
        + '</div>'
        + '</div>'
        + '<span class="fed-mini-tag ' + escapeHtml(it.statusCls || 'muted') + '">' + escapeHtml(it.statusLabel || '') + '</span>'
        + '<span class="suggest-chevron" aria-hidden="true">›</span>'
        + '</button>';
    }
    if (it.kind === 'fed_session') {
      const tierTag = it.unsafeSoft
        ? '<span class="fed-mini-tag red">软约束</span>'
        : (it.tier === 'controlled_task' ? '<span class="fed-mini-tag amber">受控</span>' : '<span class="fed-mini-tag blue">只读</span>');
      const statePillHtml = it.runState ? renderSuggestStatePillHtml(it.runState) : '';
      return groupHtml + '<button type="button" class="suggest-item suggest-session-item' + (idx === activeIndex ? ' active' : '') + '" data-sug-idx="' + idx + '">'
        + '<span class="fed-sug-globe" aria-hidden="true">' + FED_SVG_GLOBE + '</span>'
        + '<div class="suggest-session-main">'
        + '<div class="suggest-session-top">'
        + '<span class="fed-sug-handle mono">' + escapeHtml(it.refLabel) + '</span>'
        + statePillHtml
        + tierTag
        + '</div>'
        + (it.desc ? '<div class="suggest-desc">' + escapeHtml(it.desc) + '</div>' : '')
        + '</div>'
        + (it.roleBadge ? '<span class="fed-mini-tag muted suggest-role-trailing">' + escapeHtml(it.roleBadge) + '</span>' : '')
        + '</button>';
    }
    if (it.kind === 'session') {
      const aliasHtml = it.alias ? renderAliasPillHtml(it.alias, { clickable: false, extraClass: 'suggest-alias-pill' }) : '';
      const shortHtml = it.shortId ? '<span class="suggest-short-code">' + escapeHtml(it.shortId) + '</span>' : '';
      const roleHtml = it.role ? renderRolePillHtml(it.role, { clickable: false, extraClass: 'suggest-role-pill' }) : '';
      const statePillHtml = renderSuggestStatePillHtml(it.runState || 'idle');
      const primaryHeadHtml = aliasHtml
        ? (aliasHtml + statePillHtml + shortHtml)
        : (shortHtml + statePillHtml);
      return groupHtml + '<button type="button" class="suggest-item suggest-session-item' + (idx === activeIndex ? ' active' : '') + '" data-sug-idx="' + idx + '">'
        + '<div class="suggest-session-main">'
        + '<div class="suggest-session-top">'
        + primaryHeadHtml
        + '<span class="suggest-session-title">' + escapeHtml(it.title || it.label || '会话') + '</span>'
        + '</div>'
        + (it.desc ? '<div class="suggest-desc">' + escapeHtml(it.desc) + '</div>' : '')
        + '</div>'
        + roleHtml
        + '</button>';
    }
    return groupHtml + '<button type="button" class="suggest-item' + (idx === activeIndex ? ' active' : '') + '" data-sug-idx="' + idx + '">'
      + '<div class="suggest-main"><div class="suggest-name">' + escapeHtml(it.label) + '</div>'
      + (it.desc ? '<div class="suggest-desc">' + escapeHtml(it.desc) + '</div>' : '')
      + '</div>'
      + (it.badge ? '<span class="suggest-cat">' + escapeHtml(it.badge) + '</span>' : '')
      + '</button>';
  }).join('') + '</div>';
  return head + list;
}
