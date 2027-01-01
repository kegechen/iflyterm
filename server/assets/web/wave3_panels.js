// Wave 3 Web UI pure logic & XSS-safe renderers (zero external dependencies):
// - W3-A: 760px Live Command Dashboard + 4-State Sidebar Attention Filter Strip
// - W3-B: 5-Item One-Click Health Doctor & Self-Heal Modal
// - W3-C: Controlled Multi-Model Roundtable ("Single Room, Multi-Voice") UI
// - W3-D: Tool Group 3-Segment Summary, Thinking 3-Line Peek, Table Export, Fed M3.5 Approval Cards

import {
  escapeHtml,
  middleTruncatePath,
  shortConvId,
  formatRelativeTime,
  renderMarkdown
} from './markdown.js';

// --- 10 Exact 24x24 Monochrome Vector Icons (Zero Bare Color Emojis) ---

function makeSvg(paths, extraCls = '') {
  const cls = 'w3-svg' + (extraCls ? (' ' + extraCls) : '');
  return '<svg class="' + cls + '" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">'
    + paths + '</svg>';
}

export const W3_SVG_CMD_DASHBOARD = makeSvg(
  '<path d="M3 3h8v8H3z"/><path d="M13 3h8v5h-8z"/><path d="M13 10h8v11h-8z"/><path d="M3 13h8v8H3z"/>'
);
export const W3_SVG_CMD_WORKSPACE = makeSvg(
  '<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7Z"/>'
);
export const W3_SVG_DOCTOR_SHIELD = makeSvg(
  '<path d="M12 2.5L4.5 5.5v6c0 4.6 3.2 8.7 7.5 10 4.3-1.3 7.5-5.4 7.5-10v-6L12 2.5Z"/><path d="M9 12l2 2 4-4"/>'
);
export const W3_SVG_DOCTOR_PASS = makeSvg(
  '<path d="M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0Z"/><path d="M8.5 12.5l2.5 2.5 5-5.5"/>'
);
export const W3_SVG_DOCTOR_WARN = makeSvg(
  '<path d="M10.3 3.9L1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0Z"/><path d="M12 9v4"/><path d="M12 17h.01"/>'
);
export const W3_SVG_DOCTOR_FAIL = makeSvg(
  '<path d="M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0Z"/><path d="M9 9l6 6"/><path d="M15 9l-6 6"/>'
);
export const W3_SVG_ROUNDTABLE = makeSvg(
  '<path d="M9 10a3 3 0 1 0 0-6 3 3 0 0 0 0 6Z"/><path d="M17 11a2.5 2.5 0 1 0 0-5 2.5 2.5 0 0 0 0 5Z"/><path d="M3 19c0-2.8 2.7-5 6-5s6 2.2 6 5"/><path d="M15.5 14.3c2.4.4 4.5 2.1 4.5 4.7"/>'
);
export const W3_SVG_ROUNDTABLE_STOP = makeSvg(
  '<path d="M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20Z"/><path d="M9 9h6v6H9z"/>'
);
export const W3_SVG_TABLE_EXPAND = makeSvg(
  '<path d="M15 3h6v6"/><path d="M9 21H3v-6"/><path d="M21 3l-7 7"/><path d="M3 21l7-7"/>'
);
export const W3_SVG_FED_BRIDGE = makeSvg(
  '<path d="M9 17H7a5 5 0 0 1 0-10h2"/><path d="M15 7h2a5 5 0 0 1 0 10h-2"/><path d="M8 12h8"/>'
);
export const W3_SVG_ROUNDTABLE_SEND = makeSvg(
  '<path d="M12 19V5"/><path d="M5 12l7-7 7 7"/>'
);
export const W3_SVG_ROUNDTABLE_COPY = makeSvg(
  '<rect x="9" y="9" width="13" height="13" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/>'
);
export const W3_SVG_ROUNDTABLE_RETRY = makeSvg(
  '<path d="M21 12a9 9 0 1 1-2.64-6.36"/><path d="M21 3v6h-6"/>'
);

const MORANDI_COLOR_SLOTS = new Set([
  'coral', 'amber', 'sage', 'emerald', 'teal', 'sky',
  'indigo', 'violet', 'plum', 'rose', 'stone', 'slate'
]);

export function normalizeMorandiSlot(slot) {
  const s = String(slot || '').trim().toLowerCase();
  return MORANDI_COLOR_SLOTS.has(s) ? s : 'slate';
}

function cleanDisplayText(raw) {
  return String(raw || '')
    .replace(/^[⟳↻⏳\u{1F504}⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⠁⠂⠐⠈⠠⠄◐◓◑◒✶✻✽✢]+\s*/u, '')
    .trim();
}

function pathBasename(rawPath) {
  const clean = String(rawPath || '').trim().replace(/[\\/]+$/, '');
  if (!clean) return '';
  const idx = Math.max(clean.lastIndexOf('/'), clean.lastIndexOf('\\'));
  return idx >= 0 ? clean.slice(idx + 1) : clean;
}

function formatMMSS(remSec) {
  const s = Math.max(0, Math.floor(Number(remSec || 0)));
  const m = Math.floor(s / 60);
  const sec = s % 60;
  return String(m).padStart(2, '0') + ':' + String(sec).padStart(2, '0');
}

// ============================================================================
// W3-A: Live Command Dashboard & 4-State Sidebar Attention Filter Strip
// ============================================================================

export function isStatusFilterMatch(tab, statusFilter) {
  const sf = String(statusFilter || '').trim();
  if (!sf) return true;
  if (!tab) return false;
  const rs = String(tab.run_state || 'idle');
  const eligible = Boolean(tab.has_agy || rs === 'needs_review' || rs === 'error');
  if (!eligible) return false;
  if (sf === 'urgent') return rs === 'needs_review' || rs === 'error';
  return rs === sf;
}

export function computeStatusFilterCounts(tabs = []) {
  let needsReview = 0;
  let running = 0;
  let error = 0;
  const list = Array.isArray(tabs) ? tabs : [];
  for (const t of list) {
    if (!t) continue;
    const rs = String(t.run_state || 'idle');
    if (!t.has_agy && rs !== 'needs_review' && rs !== 'error') continue;
    if (rs === 'needs_review') needsReview++;
    else if (rs === 'running') running++;
    else if (rs === 'error') error++;
  }
  return {
    needs_review: needsReview,
    running,
    error,
    online: list.length
  };
}

export function renderFourStateAttentionBarHtml(store) {
  const counts = computeStatusFilterCounts(store && store.tabs);
  const activeFilter = String((store && store.statusFilter) || '').trim();
  const hasAny = counts.needs_review > 0 || counts.running > 0 || counts.error > 0;
  if (!hasAny && !activeFilter) return '';

  const pills = [];
  const isUrgentMode = activeFilter === 'urgent';
  if (counts.needs_review > 0 || activeFilter === 'needs_review' || (isUrgentMode && counts.needs_review > 0)) {
    const isAct = activeFilter === 'needs_review' || isUrgentMode;
    pills.push(
      '<button type="button" class="attention-chip needs_review' + (isAct ? ' active' : '')
      + '" data-attn-state="needs_review" aria-pressed="' + (isAct ? 'true' : 'false')
      + '" title="筛选待处理会话">'
      + '<span class="badge-dot" aria-hidden="true"></span>'
      + '<span>待处理 <strong class="tabular">' + counts.needs_review + '</strong></span></button>'
    );
  }
  if (counts.running > 0 || activeFilter === 'running') {
    const isAct = activeFilter === 'running';
    pills.push(
      '<button type="button" class="attention-chip running' + (isAct ? ' active' : '')
      + '" data-attn-state="running" aria-pressed="' + (isAct ? 'true' : 'false')
      + '" title="筛选运行中会话">'
      + '<span class="badge-dot" aria-hidden="true"></span>'
      + '<span>运行中 <strong class="tabular">' + counts.running + '</strong></span></button>'
    );
  }
  if (counts.error > 0 || activeFilter === 'error' || (isUrgentMode && counts.error > 0)) {
    const isAct = activeFilter === 'error' || isUrgentMode;
    pills.push(
      '<button type="button" class="attention-chip error' + (isAct ? ' active' : '')
      + '" data-attn-state="error" aria-pressed="' + (isAct ? 'true' : 'false')
      + '" title="筛选异常会话">'
      + '<span class="badge-dot" aria-hidden="true"></span>'
      + '<span>异常 <strong class="tabular">' + counts.error + '</strong></span></button>'
    );
  }

  if (pills.length === 0) return '';
  const clearBtn = activeFilter
    ? '<button type="button" class="attention-clear-chip" data-attn-clear="1" title="清除状态筛选">× 清除</button>'
    : '';
  return '<div class="attention-bar-inner">'
    + '<div class="attention-chips" role="group" aria-label="按会话态势筛选">' + pills.join('') + clearBtn + '</div>'
    + '</div>';
}

export function computeCommandDashboardModel(store) {
  const tabs = Array.isArray(store && store.tabs) ? store.tabs : [];
  const convs = Array.isArray(store && store.conversations) ? store.conversations : [];
  const recentLaunches = Array.isArray(store && store.recentLaunches) ? store.recentLaunches : [];
  const counts = computeStatusFilterCounts(tabs);

  // Urgent queue: needs_review first, then error.
  const urgentAll = [];
  for (const t of tabs) {
    if (!t) continue;
    const rs = String(t.run_state || '');
    if (rs !== 'needs_review' && rs !== 'error') continue;
    const cid = String(t.conversation_id || '');
    const pid = Number(t.wt_pid || 0);
    const shortCode = cid ? shortConvId(cid) : (pid > 0 ? ('PID ' + pid) : '');
    const alias = String(t.alias || '').trim();
    const roleBadge = t.role ? String(t.role.badge || t.role.name || '').trim() : '';
    const roleColor = t.role ? normalizeMorandiSlot(t.role.color) : 'slate';
    const title = cleanDisplayText(t.title) || shortCode || '未命名会话';
    const reason = String(t.state_reason || '').trim()
      || (rs === 'needs_review' ? '等待你的确认或批复' : '运行异常或命令退出报错');
    urgentAll.push({
      cid,
      pid,
      kind: t.has_agy ? 'agy' : 'other',
      runState: rs,
      roleBadge,
      roleColor,
      alias,
      shortCode,
      title,
      reason,
      priority: rs === 'needs_review' ? 0 : 1,
      ts: Number(t.last_active_at || 0) || Date.parse(t.updated_at || '') || 0
    });
  }
  urgentAll.sort((a, b) => (a.priority - b.priority) || (b.ts - a.ts));

  // Recent workspaces: deduplicated by normalized cwd across tabs + conversations, up to 4.
  const wsMap = new Map();
  const pushWs = (item, isLive) => {
    const rawCwd = String((item && item.cwd) || '').trim();
    if (!rawCwd) return;
    const key = rawCwd.replace(/[\\/]+$/, '').toLowerCase();
    const ts = Number(item.last_active_at || 0) || Date.parse(item.updated_at || '') || (isLive ? Date.now() : 0);
    const provider = String(item.provider || '').trim().toLowerCase();
    const existing = wsMap.get(key);
    if (!existing || ts > existing.ts) {
      wsMap.set(key, {
        cwd: rawCwd,
        name: pathBasename(rawCwd) || rawCwd,
        displayPath: middleTruncatePath(rawCwd, 44),
        provider,
        ts,
        liveCount: (existing ? existing.liveCount : 0) + (isLive ? 1 : 0)
      });
    } else if (isLive) {
      existing.liveCount++;
    }
  };
  for (const t of tabs) pushWs(t, true);
  for (const c of convs) pushWs(c, false);

  const defaultCmd = recentLaunches.length > 0
    ? [recentLaunches[0].command, recentLaunches[0].args].filter(Boolean).join(' ').trim()
    : '';
  const providerCmdLabel = p => {
    switch (p) {
      case 'claude': return 'claude';
      case 'codex': return 'codex';
      case 'agy':
      case 'agy-desktop': return 'agx';
      case 'pi': return 'pi';
      default: return defaultCmd || 'agx';
    }
  };
  const workspaces = Array.from(wsMap.values())
    .sort((a, b) => b.ts - a.ts)
    .slice(0, 4)
    .map(w => {
      const cmdSum = providerCmdLabel(w.provider);
      const matchedRecent = recentLaunches.find(r => r && String(r.command || '').toLowerCase() === String(w.provider || '').toLowerCase())
        || (!w.provider && recentLaunches.length > 0 ? recentLaunches[0] : null);
      const cmdArgs = matchedRecent && matchedRecent.args ? String(matchedRecent.args).trim() : '';
      return {
        ...w,
        commandSummary: cmdSum,
        commandArgs: cmdArgs
      };
    });

  return {
    counts,
    urgentAll,
    urgentItems: urgentAll.slice(0, 3),
    urgentOverflow: Math.max(0, urgentAll.length - 3),
    workspaces
  };
}

export function renderCommandDashboardHtml(store, { isRemoteWeb = false, connState: connStateOverride = '' } = {}) {
  const model = computeCommandDashboardModel(store);
  const host = (store && store.host) || {};
  const hostName = String(host.name || 'iFlyTerm');
  const rawConn = connStateOverride || String(host.connState || (host.connected ? 'ok' : 'error'));
  const connState = rawConn === 'ok' ? (isRemoteWeb ? 'relay' : 'direct') : rawConn;
  const connLabelMap = {
    direct: '本机在线',
    relay: '中转在线',
    ok: isRemoteWeb ? '中转在线' : '本机在线',
    connecting: '正在连接…',
    offline: '主机离线',
    error: '连接异常'
  };
  const connLabel = connLabelMap[connState] || '连接异常';
  const c = model.counts;

  const statCard = (key, label, count, extraCls = '') => {
    const zeroCls = count === 0 ? ' is-zero' : '';
    const dotHtml = (key === 'running' && count > 0) ? '<span class="cmd-live-dot" aria-hidden="true"></span>' : '';
    return '<button type="button" class="cmd-stat-card tone-' + key + zeroCls + (extraCls ? (' ' + extraCls) : '')
      + '" data-dash-filter="' + key + '">'
      + '<span class="cmd-stat-top"><span class="cmd-stat-label">' + escapeHtml(label) + '</span>' + dotHtml + '</span>'
      + '<span class="cmd-stat-num tabular">' + Number(count) + '</span>'
      + '</button>';
  };

  let urgentSectionHtml = '';
  if (model.urgentItems.length > 0) {
    const rowsHtml = model.urgentItems.map(item => {
      const idText = item.alias
        ? ('@' + item.alias + (item.shortCode ? (' · ' + item.shortCode) : ''))
        : item.shortCode;
      const roleHtml = item.roleBadge
        ? '<span class="cmd-role-tag role-color-' + item.roleColor + '">' + escapeHtml(item.roleBadge) + '</span>'
        : '';
      return '<button type="button" class="cmd-urgent-row tone-' + item.runState
        + '" data-dash-open-cid="' + escapeHtml(item.cid)
        + '" data-dash-open-pid="' + Number(item.pid)
        + '" data-dash-open-kind="' + escapeHtml(item.kind)
        + '" data-dash-open-state="' + escapeHtml(item.runState) + '">'
        + '<span class="cmd-urgent-main">'
        + '<span class="cmd-urgent-head">'
        + roleHtml
        + (idText ? '<span class="cmd-urgent-id mono">' + escapeHtml(idText) + '</span>' : '')
        + '<span class="cmd-urgent-title">' + escapeHtml(item.title) + '</span>'
        + '</span>'
        + '<span class="cmd-urgent-reason">' + escapeHtml(item.reason) + '</span>'
        + '</span>'
        + '<span class="cmd-urgent-cta">立即查看 ›</span>'
        + '</button>';
    }).join('');
    const overflowHtml = model.urgentOverflow > 0
      ? '<button type="button" class="cmd-urgent-more" data-dash-act="view-all-urgent">查看全部 ' + model.urgentAll.length + ' 条待处理 →</button>'
      : '';
    urgentSectionHtml = '<section class="cmd-section" aria-label="需立即处理">'
      + '<div class="cmd-section-head"><span>需立即处理</span><span class="cmd-section-cnt tabular">' + model.urgentAll.length + ' 项</span></div>'
      + '<div class="cmd-urgent-list">' + rowsHtml + '</div>'
      + overflowHtml
      + '</section>';
  } else {
    urgentSectionHtml = '<div class="cmd-calm-strip">'
      + '<span class="cmd-calm-icon">' + W3_SVG_DOCTOR_PASS + '</span>'
      + '<span>当前所有活跃会话均无阻塞项</span>'
      + '<button type="button" class="cmd-calm-link" data-dash-act="open-doctor">系统健康自检</button>'
      + '</div>';
  }

  let wsSectionHtml = '';
  if (model.workspaces.length > 0) {
    const cardsHtml = model.workspaces.map(w =>
      '<button type="button" class="cmd-ws-card" data-dash-launch-cwd="' + escapeHtml(w.cwd)
      + '" data-dash-launch-provider="' + escapeHtml(w.provider)
      + '" data-dash-launch-args="' + escapeHtml(w.commandArgs || '')
      + '" title="' + escapeHtml(w.cwd) + '">'
      + '<span class="cmd-ws-head">'
      + '<span class="cmd-ws-ico">' + W3_SVG_CMD_WORKSPACE + '</span>'
      + '<span class="cmd-ws-name">' + escapeHtml(w.name) + '</span>'
      + '<span class="cmd-ws-cmd mono">' + escapeHtml(w.commandSummary) + '</span>'
      + '</span>'
      + '<span class="cmd-ws-path mono">' + escapeHtml(w.displayPath) + '</span>'
      + '</button>'
    ).join('');
    wsSectionHtml = '<section class="cmd-section" aria-label="最近工作区快速启动">'
      + '<div class="cmd-section-head"><span>最近工作区快速启动</span><span class="cmd-section-hint">点击预填目录新建对话</span></div>'
      + '<div class="cmd-ws-grid">' + cardsHtml + '</div>'
      + '</section>';
  } else {
    wsSectionHtml = '<section class="cmd-section" aria-label="快速开始">'
      + '<div class="cmd-ws-empty">暂无最近工作区记录，点击上方「+ 新建对话」开启第一个 AI 终端会话。</div>'
      + '</section>';
  }

  return '<div class="cmd-dashboard" id="welcomeState">'
    + '<div class="cmd-top-bar">'
    + '<div class="cmd-brand-block">'
    + '<span class="cmd-brand-ico">' + W3_SVG_CMD_DASHBOARD + '</span>'
    + '<span class="cmd-brand-title">iFlyTerm</span>'
    + '<span class="cmd-brand-sep" aria-hidden="true">·</span>'
    + '<span class="cmd-host-label">' + escapeHtml(hostName) + '</span>'
    + '<button type="button" class="cmd-conn-pill state-' + escapeHtml(connState) + '" data-dash-act="open-host-pop" title="查看连接状态、主机负载与全面自检">'
    + '<span class="conn-dot ' + escapeHtml(connState) + '" aria-hidden="true"></span>'
    + '<span>' + escapeHtml(connLabel) + '</span>'
    + '</button>'
    + '</div>'
    + '<div class="cmd-top-actions">'
    + '<button type="button" class="btn-secondary cmd-action-btn" data-dash-act="quick-palette" title="快速切换会话与操作 (Ctrl+K)">⌘K 快速跳转</button>'
    + '<button type="button" class="btn-primary cmd-action-btn" data-dash-act="new-chat">+ 新建对话</button>'
    + '</div>'
    + '</div>'
    + '<div class="cmd-stats-grid" role="group" aria-label="四态态势总览">'
    + statCard('needs_review', '待处理', c.needs_review)
    + statCard('running', '运行中', c.running)
    + statCard('error', '异常', c.error)
    + statCard('online', '在线总会话', c.online)
    + '</div>'
    + urgentSectionHtml
    + wsSectionHtml
    + '</div>';
}

// ============================================================================
// W3-B: 5-Item One-Click Health Doctor & Self-Heal Modal
// ============================================================================

export const DOCTOR_CHECK_ORDER = [
  'daemon_runtime',
  'network_relay',
  'hooks_and_guards',
  'voice_pipeline',
  'terminal_and_cache'
];

export const DOCTOR_TEMP_WEB_ALLOWED_FIXES = new Set([
  'prune_stale_locks',
  'reconnect_relay'
]);

const DOCTOR_FALLBACK_TITLES = {
  daemon_runtime: '守护进程与自更新',
  network_relay: '网络与中转隧道',
  hooks_and_guards: 'Hook 与安全护栏',
  voice_pipeline: '语音服务与音频通道',
  terminal_and_cache: '终端会话与本地缓存'
};

export function normalizeDoctorReport(raw) {
  if (!raw || typeof raw !== 'object') return null;
  const srcChecks = Array.isArray(raw.checks) ? raw.checks : [];
  const byId = new Map();
  const extras = [];
  for (const ch of srcChecks) {
    if (!ch || typeof ch !== 'object') continue;
    const id = String(ch.id || '').trim();
    const norm = {
      id,
      title: String(ch.title || DOCTOR_FALLBACK_TITLES[id] || id || '检测项'),
      status: ['ok', 'warn', 'error'].includes(String(ch.status || '').toLowerCase())
        ? String(ch.status).toLowerCase()
        : 'warn',
      summary: String(ch.summary || ''),
      detail: String(ch.detail || ''),
      fixable: Boolean(ch.fixable),
      fix_action_id: String(ch.fix_action_id || ''),
      fix_label: String(ch.fix_label || '').trim() || '一键修复',
      fix_risk: String(ch.fix_risk || '').toLowerCase() === 'confirm' ? 'confirm' : 'safe',
      duration_ms: Math.max(0, Number(ch.duration_ms || 0)),
      metrics: (ch.metrics && typeof ch.metrics === 'object') ? ch.metrics : null
    };
    if (id && DOCTOR_CHECK_ORDER.includes(id)) {
      byId.set(id, norm);
    } else {
      extras.push(norm);
    }
  }
  const ordered = [];
  for (const id of DOCTOR_CHECK_ORDER) {
    if (byId.has(id)) ordered.push(byId.get(id));
  }
  for (const ex of extras) ordered.push(ex);

  const overallRaw = String(raw.overall_status || '').toLowerCase();
  const overall = ['ok', 'warn', 'error'].includes(overallRaw)
    ? overallRaw
    : (ordered.some(c => c.status === 'error') ? 'error' : (ordered.some(c => c.status === 'warn') ? 'warn' : 'ok'));

  return {
    ok: raw.ok !== false,
    overall_status: overall,
    generated_at_ms: Number(raw.generated_at_ms || 0),
    app_version: String(raw.app_version || ''),
    os: String(raw.os || ''),
    arch: String(raw.arch || ''),
    duration_ms: Math.max(0, Number(raw.duration_ms || 0)),
    checks: ordered
  };
}

export function isDoctorFixAllowedInMode(fixActionId, { isTempWeb = false } = {}) {
  if (!isTempWeb) return true;
  return DOCTOR_TEMP_WEB_ALLOWED_FIXES.has(String(fixActionId || '').trim());
}

export function countSafeFixableChecks(report, { isTempWeb = false } = {}) {
  if (!report || !Array.isArray(report.checks)) return 0;
  let cnt = 0;
  for (const ch of report.checks) {
    if (!ch || !ch.fixable || ch.status === 'ok') continue;
    if (ch.fix_risk === 'confirm') continue;
    if (!ch.fix_action_id) continue;
    if (!isDoctorFixAllowedInMode(ch.fix_action_id, { isTempWeb })) continue;
    cnt++;
  }
  return cnt;
}

export function mapDoctorError(err) {
  const status = Number((err && err.status) || 0);
  const data = (err && err.data) || {};
  const code = String(data.code || data.error_code || (err && err.code) || '').trim();
  if (status === 404) {
    return {
      code: 'unsupported',
      message: '当前服务端版本暂未启用系统健康自检功能，请升级桌面服务端后重试。'
    };
  }
  if (status === 403 || code === 'forbidden_in_temp_web') {
    return {
      code: 'forbidden_in_temp_web',
      message: '临时公网网页仅允许只读核查与安全轻修复，高权限修复仅限本机或手机操作。'
    };
  }
  return {
    code: code || 'error',
    message: String(data.message || data.error || (err && err.message) || '自检请求失败，请稍后重试')
  };
}

export function renderDoctorModalFooterHtml({
  loading = false,
  fixingActionId = '',
  copyingBundle = false,
  unsupported = false,
  report = null,
  isTempWeb = false
} = {}) {
  if (unsupported || !report) {
    return '<button type="button" class="btn-secondary" data-doc-act="refresh"' + (loading ? ' disabled' : '') + '>'
      + (loading ? '检测中…' : '重新检测') + '</button>'
      + '<button type="button" class="btn-primary" data-doc-act="close">关闭</button>';
  }
  const safeFixCount = countSafeFixableChecks(report, { isTempWeb });
  return '<button type="button" class="btn-secondary doc-foot-btn" data-doc-act="copy-bundle"' + (copyingBundle ? ' disabled' : '') + '>'
    + (copyingBundle ? '正在生成脱敏包…' : '复制脱敏诊断包')
    + '</button>'
    + (safeFixCount > 0
      ? '<button type="button" class="btn-primary doc-foot-btn" data-doc-act="fix-all-safe"' + (fixingActionId ? ' disabled' : '') + '>'
        + (fixingActionId === 'all_safe' ? '正在自愈…' : ('一键自愈安全项（' + safeFixCount + ' 项）'))
        + '</button>'
      : '<button type="button" class="btn-primary doc-foot-btn" data-doc-act="close">关闭</button>');
}

export function renderDoctorModalBodyHtml({
  loading = false,
  fixingActionId = '',
  copyingBundle = false,
  error = '',
  unsupported = false,
  report = null,
  fixResults = null,
  expandedIds = null,
  isTempWeb = false,
  omitFooter = false
} = {}) {
  const expanded = expandedIds instanceof Set ? expandedIds : new Set();

  if (unsupported) {
    return '<div class="doc-empty-box">'
      + '<div class="doc-empty-ico">' + W3_SVG_DOCTOR_WARN + '</div>'
      + '<div class="doc-empty-title">当前服务端暂不支持系统自检</div>'
      + '<div class="doc-empty-desc">' + escapeHtml(error || '请将桌面端 iFlyTerm 升级至 v1.2.0 及以上版本。') + '</div>'
      + '</div>';
  }

  let html = '';

  // 1. Summary Banner
  if (loading && !report) {
    html += '<div class="doc-summary-banner state-loading" role="status" aria-live="polite">'
      + '<span class="spinner" aria-hidden="true"></span>'
      + '<div class="doc-summary-text">'
      + '<div class="doc-summary-title">正在检测 5 项核心服务状态…</div>'
      + '<div class="doc-summary-sub">守护进程 · 网络中转 · Hook 护栏 · 语音链路 · 终端缓存</div>'
      + '</div></div>';
    html += '<div class="doc-skel-list">'
      + '<div class="doc-skel-row"></div><div class="doc-skel-row"></div><div class="doc-skel-row"></div>'
      + '</div>';
    return html;
  }

  if (error && !report) {
    html += '<div class="doc-summary-banner state-error" role="alert">'
      + '<span class="doc-state-ico error">' + W3_SVG_DOCTOR_FAIL + '</span>'
      + '<div class="doc-summary-text">'
      + '<div class="doc-summary-title">全面自检执行失败</div>'
      + '<div class="doc-summary-sub">' + escapeHtml(error) + '</div>'
      + '</div>'
      + '<button type="button" class="btn-secondary sm" data-doc-act="refresh">重试</button>'
      + '</div>';
    return html;
  }

  if (report) {
    const checks = report.checks || [];
    const okCount = checks.filter(c => c.status === 'ok').length;
    const issueCount = checks.length - okCount;
    const safeFixCount = countSafeFixableChecks(report, { isTempWeb });
    const allFixableCount = checks.filter(c => c.fixable && c.status !== 'ok' && isDoctorFixAllowedInMode(c.fix_action_id, { isTempWeb })).length;
    const ov = report.overall_status || 'ok';
    const ovIcon = ov === 'error' ? W3_SVG_DOCTOR_FAIL : (ov === 'warn' ? W3_SVG_DOCTOR_WARN : W3_SVG_DOCTOR_PASS);
    const ovTitle = ov === 'ok'
      ? ('全部 ' + checks.length + ' 项检测正常 · 服务与链路健康')
      : (checks.length + ' 项检测：' + okCount + ' 项正常 · ' + issueCount + ' 项异常'
        + (allFixableCount > 0 ? ('（' + allFixableCount + ' 项可一键修复）') : ''));
    const metaParts = [];
    if (report.app_version) metaParts.push(report.app_version);
    if (report.os) metaParts.push(report.os + (report.arch ? ('/' + report.arch) : ''));
    if (report.duration_ms > 0) metaParts.push('耗时 ' + report.duration_ms + 'ms');

    html += '<div class="doc-summary-banner state-' + escapeHtml(ov) + '" role="status">'
      + '<span class="doc-state-ico ' + escapeHtml(ov) + '">' + ovIcon + '</span>'
      + '<div class="doc-summary-text">'
      + '<div class="doc-summary-title">' + escapeHtml(ovTitle) + '</div>'
      + (metaParts.length > 0 ? '<div class="doc-summary-sub mono">' + escapeHtml(metaParts.join(' · ')) + '</div>' : '')
      + '</div>'
      + (loading ? '<span class="spinner" aria-hidden="true"></span>' : '')
      + '</div>';

    if (error) {
      html += '<div class="doc-inline-warn" role="alert">' + W3_SVG_DOCTOR_WARN + '<span>' + escapeHtml(error) + '</span></div>';
    }

    if (Array.isArray(fixResults) && fixResults.length > 0) {
      html += '<div class="doc-fix-results" role="status">' + fixResults.map(r =>
        '<div class="doc-fix-res-row ' + (r.ok ? 'ok' : 'fail') + '">'
        + '<span class="doc-fix-res-ico">' + (r.ok ? W3_SVG_DOCTOR_PASS : W3_SVG_DOCTOR_FAIL) + '</span>'
        + '<span>' + escapeHtml((r.message || r.action_id || (r.ok ? '修复成功' : '修复失败'))) + '</span>'
        + '</div>'
      ).join('') + '</div>';
    }

    // 2. 5 Standardized Check Rows
    html += '<div class="doc-check-list">';
    for (const ch of checks) {
      const isExp = expanded.has(ch.id);
      const stIcon = ch.status === 'error' ? W3_SVG_DOCTOR_FAIL : (ch.status === 'warn' ? W3_SVG_DOCTOR_WARN : W3_SVG_DOCTOR_PASS);
      const showFix = ch.fixable && ch.status !== 'ok' && Boolean(ch.fix_action_id);
      const allowedInMode = isDoctorFixAllowedInMode(ch.fix_action_id, { isTempWeb });
      const isBusyThis = fixingActionId === ch.fix_action_id || fixingActionId === 'all_safe';

      let rightHtml = '';
      if (showFix) {
        if (!allowedInMode) {
          rightHtml = '<span class="doc-temp-restricted" title="当前为临时公网网页模式，此操作仅限本机或手机执行">仅限本机或手机操作</span>';
        } else {
          const btnCls = ch.fix_risk === 'confirm' ? 'btn-secondary doc-fix-btn is-confirm' : 'btn-primary doc-fix-btn';
          rightHtml = '<button type="button" class="' + btnCls
            + '" data-doc-act="fix-one" data-action-id="' + escapeHtml(ch.fix_action_id)
            + '" data-fix-risk="' + escapeHtml(ch.fix_risk)
            + '" data-fix-label="' + escapeHtml(ch.fix_label) + '"'
            + (fixingActionId ? ' disabled' : '') + '>'
            + escapeHtml(isBusyThis ? '修复中…' : ch.fix_label)
            + '</button>';
        }
      } else if (ch.detail || ch.metrics) {
        rightHtml = '<button type="button" class="doc-detail-toggle" data-doc-act="toggle-detail" data-check-id="' + escapeHtml(ch.id)
          + '" aria-expanded="' + (isExp ? 'true' : 'false') + '">'
          + (isExp ? '收起 ▴' : '查看指引 ▾') + '</button>';
      }

      let metricsHtml = '';
      if (isExp && ch.metrics && typeof ch.metrics === 'object') {
        const kv = Object.entries(ch.metrics).map(([k, v]) =>
          '<span class="doc-metric-chip mono">' + escapeHtml(k + '=' + String(v)) + '</span>'
        ).join('');
        if (kv) metricsHtml = '<div class="doc-metrics-row">' + kv + '</div>';
      }

      html += '<div class="doc-check-row state-' + escapeHtml(ch.status) + (isExp ? ' expanded' : '') + '">'
        + '<div class="doc-check-main">'
        + '<button type="button" class="doc-check-toggle-area" data-doc-act="toggle-detail" data-check-id="' + escapeHtml(ch.id)
        + '" aria-expanded="' + (isExp ? 'true' : 'false') + '">'
        + '<span class="doc-state-ico ' + escapeHtml(ch.status) + '">' + stIcon + '</span>'
        + '<span class="doc-check-text">'
        + '<span class="doc-check-title">' + escapeHtml(ch.title)
        + (ch.duration_ms > 0 ? '<span class="doc-check-ms tabular">' + ch.duration_ms + 'ms</span>' : '')
        + '</span>'
        + '<span class="doc-check-summary">' + escapeHtml(ch.summary || (ch.status === 'ok' ? '检测正常' : '存在告警')) + '</span>'
        + '</span>'
        + '</button>'
        + '<div class="doc-check-right">' + rightHtml + '</div>'
        + '</div>'
        + (isExp
          ? '<div class="doc-check-detail">'
            + (ch.detail ? '<div class="doc-detail-text mono">' + escapeHtml(ch.detail) + '</div>' : '<div class="doc-detail-text">暂无额外诊断详情</div>')
            + metricsHtml
            + '</div>'
          : '')
        + '</div>';
    }
    html += '</div>';

    // 3. Footer Action Bar (omitted when hoisted into fixed .modal-foot)
    if (!omitFooter) {
      html += '<div class="doc-footer-bar">'
        + '<button type="button" class="btn-secondary doc-foot-btn" data-doc-act="copy-bundle"' + (copyingBundle ? ' disabled' : '') + '>'
        + (copyingBundle ? '正在生成脱敏包…' : '复制脱敏诊断包')
        + '</button>';
      if (safeFixCount > 0) {
        html += '<button type="button" class="btn-primary doc-foot-btn" data-doc-act="fix-all-safe"' + (fixingActionId ? ' disabled' : '') + '>'
          + (fixingActionId === 'all_safe' ? '正在自愈…' : ('一键自愈安全项（' + safeFixCount + ' 项）'))
          + '</button>';
      }
      html += '</div>';
    }
  }
  return html;
}

// ============================================================================
// W3-C: Roundtable 2.0 ("Group Chat Multi-Model Meeting Room") UI & Logic
// ============================================================================

export const ROUNDTABLE_MIN_SEATS = 2;
export const ROUNDTABLE_MAX_SEATS = 5;
export const ROUNDTABLE_REMOTE_WEB_MAX_SEATS = 2;
export const ROUNDTABLE_MIN_ROUNDS = 1;
export const ROUNDTABLE_MAX_ROUNDS = 3;
export const ROUNDTABLE_REMOTE_WEB_MAX_ROUNDS = 1;
export const ROUNDTABLE_DEFAULT_ROUNDS = 2;
export const ROUNDTABLE_HARD_MAX_ROUNDS = 6;
export const ROUNDTABLE_MAX_INTERJECTS = 4;
export const ROUNDTABLE_INTERJECT_MAX_BYTES = 4096;

const RT_SETTLED_SEAT_STATES = new Set(['replied', 'failed', 'timed_out', 'stopped', 'skipped']);
const RT_BUSY_SEAT_STATES = new Set(['pending', 'thinking', 'queued']);

export function validateRoundtableDraft({
  topic = '',
  selectors = [],
  maxRounds = ROUNDTABLE_DEFAULT_ROUNDS,
  mode = 'review',
  autoAdvance,
  autoConverge,
  isRemoteWeb = false
} = {}) {
  const cleanTopic = String(topic || '').trim();
  const dedup = [];
  const seen = new Set();
  for (const s of (Array.isArray(selectors) ? selectors : [])) {
    const tok = String(s || '').trim();
    if (!tok) continue;
    const low = tok.toLowerCase();
    if (seen.has(low)) continue;
    seen.add(low);
    dedup.push(tok);
  }
  const rounds = Math.trunc(Number(maxRounds));
  const cleanMode = mode === 'brainstorm' ? 'brainstorm' : 'review';
  const maxSeatsAllowed = isRemoteWeb ? ROUNDTABLE_REMOTE_WEB_MAX_SEATS : ROUNDTABLE_MAX_SEATS;
  const maxRoundsAllowed = isRemoteWeb ? ROUNDTABLE_REMOTE_WEB_MAX_ROUNDS : ROUNDTABLE_MAX_ROUNDS;
  if (!cleanTopic) return { ok: false, error: '请输入圆桌讨论议题' };
  if (dedup.length < ROUNDTABLE_MIN_SEATS) {
    return { ok: false, error: '请至少选择 ' + ROUNDTABLE_MIN_SEATS + ' 位活跃协作者参与圆桌' };
  }
  if (dedup.length > maxSeatsAllowed) {
    return {
      ok: false,
      error: isRemoteWeb
        ? ('公网网页会话最多允许 ' + maxSeatsAllowed + ' 个圆桌席位')
        : ('单场圆桌最多允许 ' + maxSeatsAllowed + ' 个席位')
    };
  }
  if (!Number.isFinite(rounds) || rounds < ROUNDTABLE_MIN_ROUNDS || rounds > maxRoundsAllowed) {
    return {
      ok: false,
      error: isRemoteWeb
        ? ('公网网页会话最多允许 ' + maxRoundsAllowed + ' 轮圆桌讨论')
        : ('最大轮次须在 ' + ROUNDTABLE_MIN_ROUNDS + '~' + maxRoundsAllowed + ' 轮之间')
    };
  }
  const effAutoAdvance = isRemoteWeb
    ? false
    : (autoAdvance !== undefined ? Boolean(autoAdvance) : true);
  const effAutoConverge = isRemoteWeb
    ? false
    : (autoConverge !== undefined ? Boolean(autoConverge) : effAutoAdvance);
  return {
    ok: true,
    payload: {
      topic: cleanTopic,
      selectors: dedup,
      mode: cleanMode,
      max_rounds: rounds,
      auto_advance: effAutoAdvance,
      auto_converge: effAutoConverge,
      round_timeout_sec: 180
    }
  };
}

// Detect 2~5 distinct live local session mentions (@alias or @#short) in composer text.
export function extractRoundtableMentionCandidates(text, store) {
  const raw = String(text || '');
  if (!raw.includes('@')) return [];
  const tabs = Array.isArray(store && store.tabs) ? store.tabs : [];
  const liveTabs = tabs.filter(t => t && t.has_agy && Number(t.wt_pid || 0) > 0);
  if (liveTabs.length < ROUNDTABLE_MIN_SEATS) return [];

  const byAlias = new Map();
  const byShort = new Map();
  for (const t of liveTabs) {
    const alias = String(t.alias || '').trim();
    const sc = shortConvId(t.conversation_id || '');
    if (alias) byAlias.set(alias.toLowerCase(), t);
    if (sc) {
      byShort.set(sc.toLowerCase(), t);
      byShort.set(sc.replace(/^#/, '').toLowerCase(), t);
    }
  }

  const matched = [];
  const seenPid = new Set();
  const re = /(?:^|[\s(（【\[,，;；])@(#?[a-zA-Z0-9_\u4e00-\u9fa5-]{1,24})/g;
  let m;
  while ((m = re.exec(raw)) !== null) {
    const tok = m[1];
    if (!tok) continue;
    const low = tok.toLowerCase();
    const tab = tok.startsWith('#') ? byShort.get(low) : (byAlias.get(low) || byShort.get(low));
    if (!tab) continue;
    const pid = Number(tab.wt_pid || 0);
    if (seenPid.has(pid)) continue;
    seenPid.add(pid);
    const alias = String(tab.alias || '').trim();
    const sc = shortConvId(tab.conversation_id || '');
    matched.push({
      selector: alias ? ('@' + alias) : ('@' + sc),
      alias: alias || sc,
      shortCode: sc,
      wtPid: pid,
      roleBadge: tab.role ? String(tab.role.badge || tab.role.name || '').trim() : '',
      colorSlot: tab.role ? normalizeMorandiSlot(tab.role.color) : 'slate'
    });
    if (matched.length >= ROUNDTABLE_MAX_SEATS) break;
  }
  return matched;
}

// Parse @mentions inside roundtable interject text against current roundtable seats.
// Returns array of matched seat identifiers (alias || seat_id). Empty array means broadcast to all seats.
export function extractRoundtableTargetSeats(text, seats = []) {
  const raw = String(text || '');
  if (!raw.includes('@')) return [];
  const list = Array.isArray(seats) ? seats : [];
  if (list.length === 0) return [];
  const lookup = new Map();
  for (const s of list) {
    if (!s) continue;
    const id = String(s.seat_id || '').trim();
    const alias = String(s.alias || '').trim();
    const sc = String(s.short_code || '').trim();
    const canonical = alias || id;
    if (!canonical) continue;
    if (alias) lookup.set(alias.toLowerCase(), canonical);
    if (id) lookup.set(id.toLowerCase(), canonical);
    if (sc) {
      lookup.set(sc.toLowerCase(), canonical);
      lookup.set(sc.replace(/^#/, '').toLowerCase(), canonical);
    }
  }
  const out = [];
  const seen = new Set();
  const re = /(?:^|[\s(（【\[,，;；:：])@(#?[a-zA-Z0-9_\u4e00-\u9fa5-]{1,32})/g;
  let m;
  while ((m = re.exec(raw)) !== null) {
    const tok = String(m[1] || '').trim();
    if (!tok) continue;
    const low = tok.toLowerCase();
    if (low === '全员' || low === 'all' || low === '所有人') {
      return [];
    }
    const target = lookup.get(low) || (tok.startsWith('#') ? lookup.get(low.slice(1)) : '');
    if (!target || seen.has(target.toLowerCase())) continue;
    seen.add(target.toLowerCase());
    out.push(target);
  }
  return out;
}

export function formatRoundtableCountdown(deadlineMs, nowMs = Date.now()) {
  const dl = Number(deadlineMs || 0);
  if (!dl) return '';
  const remSec = Math.max(0, Math.ceil((dl - nowMs) / 1000));
  return formatMMSS(remSec);
}

export function formatRoundtableElapsed(startedAtMs, nowMs = Date.now()) {
  const st = Number(startedAtMs || 0);
  if (!Number.isFinite(st) || st <= 0) return '00:00';
  const sec = Math.max(0, Math.floor((nowMs - st) / 1000));
  return formatMMSS(sec);
}

function getSeatInitialChar(alias, roleBadge, seatId) {
  const src = String(alias || roleBadge || seatId || '席').replace(/^[@#]+/, '').trim();
  if (!src) return '席';
  const chars = Array.from(src);
  const first = chars[0] || '席';
  return /^[a-z]$/.test(first) ? first.toUpperCase() : first;
}

function formatProviderShortLabel(provider) {
  const p = String(provider || '').trim().toLowerCase();
  if (!p) return '';
  if (p === 'claude') return 'Claude';
  if (p === 'codex') return 'Codex';
  if (p === 'agy' || p === 'agy-desktop') return 'AGY';
  if (p === 'gemini') return 'Gemini';
  if (p === 'pi') return 'Pi';
  return String(provider).trim();
}

export function getRoundtablePhaseMeta(rt) {
  const status = String((rt && rt.status) || 'RUNNING').toUpperCase();
  const phase = String((rt && rt.round_phase) || '').trim().toLowerCase();
  const curRound = Math.max(1, Number((rt && rt.current_round) || 1));

  if (status === 'CONVERGING' || phase === 'converging') {
    return {
      key: 'converging',
      label: '正在收敛结论…',
      shortLabel: '收敛中…',
      tone: 'converging'
    };
  }
  if (status === 'DONE' || phase === 'completed') {
    return {
      key: 'completed',
      label: '已收敛 · 待你决策',
      shortLabel: '已收敛 · 待决策',
      tone: 'completed'
    };
  }
  if (status === 'STOPPED') {
    return {
      key: 'stopped',
      label: '已暂停',
      shortLabel: '已暂停',
      tone: 'stopped'
    };
  }
  if (status === 'TIMED_OUT') {
    return {
      key: 'timed_out',
      label: '部分超时',
      shortLabel: '部分超时',
      tone: 'timed_out'
    };
  }
  if (phase === 'followup' || curRound >= 3) {
    return {
      key: 'followup',
      label: '第 ' + curRound + ' 轮 · 追问续聊',
      shortLabel: '第 ' + curRound + ' 轮 · 续聊',
      tone: 'followup'
    };
  }
  if (phase === 'cross_debate' || curRound === 2) {
    return {
      key: 'cross_debate',
      label: '第 ' + curRound + ' 轮 · 互评交锋',
      shortLabel: '第 ' + curRound + ' 轮 · 互评',
      tone: 'cross_debate'
    };
  }
  return {
    key: 'initial_opinions',
    label: '第 ' + curRound + ' 轮 · 各抒己见',
    shortLabel: '第 ' + curRound + ' 轮 · 观点',
    tone: 'initial_opinions'
  };
}

export function getRoundtableSeatStateMeta(seat) {
  const raw = String((seat && seat.state) || 'pending').trim().toLowerCase();
  switch (raw) {
    case 'queued':
      return { state: 'queued', label: '排队中', isSettled: false, isBusy: true };
    case 'thinking':
      return { state: 'thinking', label: '思考中', isSettled: false, isBusy: true };
    case 'replied':
      return { state: 'replied', label: '已发言', isSettled: true, isBusy: false };
    case 'failed':
      return { state: 'failed', label: '投递失败', isSettled: true, isBusy: false };
    case 'timed_out':
      return { state: 'timed_out', label: '本轮超时', isSettled: true, isBusy: false };
    case 'skipped':
      return { state: 'skipped', label: '本轮未点名', isSettled: true, isBusy: false };
    case 'stopped':
      return { state: 'stopped', label: '已暂停', isSettled: true, isBusy: false };
    default:
      return { state: 'pending', label: '等待中', isSettled: false, isBusy: true };
  }
}

export function renderRoundtableHeaderPhaseHtml(rt) {
  if (!rt || !rt.roundtable_id) return '';
  const phase = getRoundtablePhaseMeta(rt);
  return '<span class="rt-phase-pill tone-' + escapeHtml(phase.tone) + '" title="' + escapeHtml(phase.label) + '">'
    + '<span class="rt-phase-label-full">' + escapeHtml(phase.label) + '</span>'
    + '<span class="rt-phase-label-short">' + escapeHtml(phase.shortLabel) + '</span>'
    + '</span>'
    + '<button type="button" class="rt-exit-btn" data-rt-act="exit" title="退出圆桌视图返回普通会话" aria-label="退出圆桌">退出</button>';
}

export function renderRoundtableSeatBarHtml(rt, nowMs = Date.now()) {
  if (!rt || !rt.roundtable_id) return '';
  const seats = Array.isArray(rt.seats) ? rt.seats : [];
  const phase = getRoundtablePhaseMeta(rt);

  const seatChipsHtml = seats.map(s => {
    if (!s) return '';
    const slot = normalizeMorandiSlot(s.color_slot);
    const sm = getRoundtableSeatStateMeta(s);
    const initial = getSeatInitialChar(s.alias, s.role_badge, s.seat_id);
    const label = s.alias ? ('@' + s.alias) : (s.role_badge || s.short_code || s.seat_id || '席位');
    const hostSuffix = s.host_handle ? ('@' + s.host_handle) : '';
    const subTag = sm.state === 'thinking'
      ? ' · 思考中'
      : (sm.state === 'queued'
        ? ' · 排队中'
        : (sm.state === 'failed'
          ? ' · 失败'
          : (sm.state === 'timed_out'
            ? ' · 超时'
            : (sm.state === 'skipped' ? ' · 未点名' : ''))));
    const tipParts = [
      label + hostSuffix,
      s.role_badge && s.alias ? ('角色：' + s.role_badge) : '',
      s.short_code ? ('短码：' + s.short_code) : '',
      s.provider ? ('引擎：' + s.provider) : '',
      '状态：' + sm.label,
      s.error_reason ? ('原因：' + s.error_reason) : '',
      s.reply_count ? ('已发言 ' + s.reply_count + ' 次') : '',
      '点击插入 @ 点名'
    ].filter(Boolean).join(' · ');

    return '<button type="button" class="rt-seat-chip role-color-' + slot + ' state-' + escapeHtml(sm.state)
      + '" data-rt-act="mention-seat" data-seat-id="' + escapeHtml(s.seat_id || '')
      + '" data-seat-alias="' + escapeHtml(s.alias || s.short_code || s.seat_id || '')
      + '" title="' + escapeHtml(tipParts) + '">'
      + '<span class="rt-avatar sm role-color-' + slot + '" aria-hidden="true">'
      + '<span class="rt-avatar-char">' + escapeHtml(initial) + '</span>'
      + '<span class="rt-avatar-dot state-' + escapeHtml(sm.state) + '"></span>'
      + '</span>'
      + '<span class="rt-seat-name">' + escapeHtml(label) + '</span>'
      + (subTag ? '<span class="rt-seat-sub state-' + escapeHtml(sm.state) + '">' + escapeHtml(subTag) + '</span>' : '')
      + (hostSuffix ? '<span class="rt-seat-host mono">' + escapeHtml(hostSuffix) + '</span>' : '')
      + '</button>';
  }).join('');

  return '<div class="rt-seatbar-inner" data-rt-id="' + escapeHtml(rt.roundtable_id)
    + '" data-rt-phase="' + escapeHtml(phase.key) + '">'
    + '<div class="rt-seats-scroll" role="list" aria-label="圆桌成员列表（点击可 @ 点名）">'
    + seatChipsHtml
    + '</div>'
    + '</div>';
}

export function getRoundtableInterjectGuard(rt, { isRemoteWeb = false } = {}) {
  const status = String((rt && rt.status) || 'RUNNING').toUpperCase();
  const seats = Array.isArray(rt && rt.seats) ? rt.seats : [];
  const curRound = Math.max(1, Number((rt && rt.current_round) || 1));
  const interjectCount = Math.max(0, Number((rt && rt.interject_count) || 0));
  const isBusySeats = seats.some(s => s && RT_BUSY_SEAT_STATES.has(String(s.state || '').toLowerCase()));
  const allSettled = seats.length > 0 && seats.every(s => s && RT_SETTLED_SEAT_STATES.has(String(s.state || '').toLowerCase()));
  const limitReached = interjectCount >= ROUNDTABLE_MAX_INTERJECTS || curRound >= ROUNDTABLE_HARD_MAX_ROUNDS;

  if (status === 'CONVERGING') {
    return {
      canSend: false,
      triggerRound: false,
      mode: 'converging',
      modeLabel: '收敛中',
      sendLabel: '正在收敛',
      placeholder: '正在汇总共识与分歧，请稍候…',
      limitReached: false,
      reason: '圆桌正在收敛结论中，请稍候完成后再插话',
      isBusySeats,
      allSettled
    };
  }
  if (isRemoteWeb) {
    return {
      canSend: false,
      triggerRound: false,
      mode: 'remote_readonly',
      modeLabel: '公网只读',
      sendLabel: '仅限桌面/手机',
      placeholder: '公网临时网页仅支持查看进度，插话与续聊请在桌面端或手机 App 操作…',
      limitReached: false,
      reason: '公网临时网页仅支持只读查看，群内插话、总结、重试与停止操作请在桌面端或手机 App 执行',
      isBusySeats,
      allSettled
    };
  }
  if (status === 'RUNNING' && isBusySeats) {
    return {
      canSend: true,
      triggerRound: false,
      mode: 'supplement',
      modeLabel: '发送补充',
      sendLabel: '发送补充',
      placeholder: '本轮发言中，输入补充背景或约束（发送后不打断当前思考）…',
      limitReached: false,
      reason: '当前有席位思考或排队中，自动切换为仅补充发言模式',
      isBusySeats,
      allSettled
    };
  }
  if (limitReached) {
    return {
      canSend: true,
      triggerRound: false,
      mode: 'limit_note',
      modeLabel: '仅记录备注',
      sendLabel: '记录备注',
      placeholder: '已达 6 轮 / 4 次插话上限，可输入备注记录你的决定…',
      limitReached: true,
      reason: '已达 6 轮 / 4 次插话上限，仅支持记录结论备注',
      isBusySeats,
      allSettled
    };
  }
  return {
    canSend: true,
    triggerRound: true,
    mode: 'followup',
    modeLabel: '插话并续聊',
    sendLabel: '发送并追问',
    placeholder: '在圆桌群里插话引导、@成员追问或给出决定…',
    limitReached: false,
    reason: '',
    isBusySeats,
    allSettled
  };
}

export function isRoundtableBusinessNotFound(err) {
  const status = Number((err && err.status) || 0);
  if (status !== 404) return false;
  const data = (err && err.data) || {};
  const code = String(data.code || data.error_code || (err && err.code) || '').trim().toLowerCase();
  return code === 'not_found' || code === 'seat_not_found';
}

export function mapRoundtableInterjectError(err) {
  const status = Number((err && err.status) || 0);
  const data = (err && err.data) || {};
  const code = String(data.code || data.error_code || (err && err.code) || '').trim().toLowerCase();
  const rawMsg = String(data.message || data.error || (err && err.message) || '').trim();
  if (code === 'round_in_progress' || (status === 409 && /in_progress|发言中/i.test(rawMsg))) {
    return {
      code: 'round_in_progress',
      message: '本轮尚有席位发言中，请稍候或切换为仅发送补充信息。'
    };
  }
  if (code === 'already_converging' || (status === 409 && /converg/i.test(rawMsg))) {
    return {
      code: 'already_converging',
      message: '圆桌正在汇总共识与分歧，请稍候完成后再插话。'
    };
  }
  if (code === 'forbidden_in_temp_web' || (status === 403 && /temp_web|公网/i.test(rawMsg))) {
    return {
      code: 'forbidden_in_temp_web',
      message: '公网临时网页仅支持只读查看，群内插话与控制操作请在桌面端或手机 App 执行。'
    };
  }
  if (status === 403 || code.includes('lock')) {
    return {
      code: code || 'forbidden',
      message: '当前处于安全锁保护或权限受限状态，请确认后重试。'
    };
  }
  if (code === 'interject_limit_reached' || status === 429 || code.includes('limit') || code.includes('max_rounds') || code.includes('interject')) {
    return {
      code: code || 'interject_limit_reached',
      message: '已达本场圆桌最大轮次（6 轮）或插话次数（4 次）上限。'
    };
  }
  if (code === 'seat_not_retryable') {
    return {
      code: 'seat_not_retryable',
      message: rawMsg || '该席位当前状态无需或不可直接重试。'
    };
  }
  if (status === 404) {
    if (code === 'seat_not_found') {
      return {
        code: 'seat_not_found',
        message: rawMsg || '未找到指定圆桌席位，请刷新后重试。'
      };
    }
    if (code === 'not_found') {
      return {
        code: 'not_found',
        message: rawMsg || '该圆桌会话不存在或已过期，请刷新列表。'
      };
    }
    return {
      code: 'unsupported',
      message: '当前服务端版本暂不支持该圆桌操作接口，请升级桌面服务端后重试。'
    };
  }
  if (status === 405) {
    return {
      code: 'unsupported',
      message: '当前服务端版本暂不支持该圆桌操作接口，请升级桌面服务端后重试。'
    };
  }
  if (status === 400) {
    return {
      code: code || 'bad_request',
      message: rawMsg || '插话内容不能为空或超出 4096 字节长度限制。'
    };
  }
  return {
    code: code || 'error',
    message: rawMsg || '发送群内插话失败，请稍后重试。'
  };
}

export function renderRoundtableDockCtrlHtml(rt, { nowMs = Date.now(), isRemoteWeb = false } = {}) {
  if (!rt || !rt.roundtable_id) return '';
  const status = String(rt.status || 'RUNNING').toUpperCase();
  const seats = Array.isArray(rt.seats) ? rt.seats : [];
  const totalSeats = seats.length;
  const curRound = Math.max(1, Number(rt.current_round || 1));
  const maxRounds = Math.max(1, Number(rt.max_rounds || ROUNDTABLE_DEFAULT_ROUNDS));
  const repliedCnt = seats.filter(s => s && s.state === 'replied').length;
  const hasReplied = repliedCnt > 0;
  const guard = getRoundtableInterjectGuard(rt, { isRemoteWeb });

  const cd = status === 'RUNNING' ? formatRoundtableCountdown(rt.round_deadline_ms, nowMs) : '';
  let statusText = '';
  let dotCls = 'idle';
  if (status === 'CONVERGING') {
    statusText = '正在汇总共识、保留意见与待决策项…';
    dotCls = 'pulse';
  } else if (status === 'RUNNING') {
    statusText = '第 ' + curRound + ' 轮 · ' + repliedCnt + '/' + totalSeats + ' 已发言';
    dotCls = guard.isBusySeats ? 'pulse' : 'ready';
  } else if (status === 'DONE') {
    statusText = guard.limitReached
      ? ('第 ' + curRound + ' 轮已收敛 · 已达续轮上限')
      : ('第 ' + curRound + ' 轮已收敛 · 可继续插话补充或直接采纳');
    dotCls = 'done';
  } else if (status === 'STOPPED') {
    statusText = '已暂停 · ' + repliedCnt + '/' + totalSeats + ' 已发言';
    dotCls = 'stopped';
  } else if (status === 'TIMED_OUT') {
    statusText = '本轮部分超时 · ' + repliedCnt + '/' + totalSeats + ' 已发言';
    dotCls = 'warn';
  } else {
    statusText = '第 ' + curRound + '/' + maxRounds + ' 轮';
  }

  const canConverge = !isRemoteWeb && hasReplied && status !== 'CONVERGING' && status !== 'DONE' && status !== 'STOPPED';
  const canNext = !isRemoteWeb && !guard.limitReached && !guard.isBusySeats && status !== 'CONVERGING' && (
    (status === 'RUNNING' && curRound < maxRounds)
    || (status === 'DONE' && curRound < ROUNDTABLE_HARD_MAX_ROUNDS)
    || (status === 'STOPPED' && hasReplied && curRound < ROUNDTABLE_HARD_MAX_ROUNDS)
    || (status === 'TIMED_OUT' && hasReplied && curRound < ROUNDTABLE_HARD_MAX_ROUNDS)
  );
  const canStop = !isRemoteWeb && status === 'RUNNING';

  return '<div class="rt-ctrl-status">'
    + '<span class="rt-speaking-dot state-' + escapeHtml(dotCls) + '" aria-hidden="true"></span>'
    + '<span class="rt-speaking-text">' + escapeHtml(statusText) + '</span>'
    + (cd
      ? '<span class="rt-speaking-meta tabular" data-rt-deadline="' + escapeHtml(String(rt.round_deadline_ms || 0)) + '"> · ' + escapeHtml(cd) + '</span>'
      : '')
    + '</div>'
    + '<div class="rt-ctrl-actions">'
    + (canConverge
      ? '<button type="button" class="rt-ctrl-btn converge" data-rt-act="converge" title="立即汇总当前所有发言生成结论卡">提前总结</button>'
      : '')
    + (canNext
      ? '<button type="button" class="rt-ctrl-btn next" data-rt-act="next" title="进入下一轮互评交锋">再聊一轮</button>'
      : '')
    + (canStop
      ? '<button type="button" class="rt-stop-btn compact" data-rt-act="stop" title="立即停止本场圆桌并清理待发排队消息">'
        + W3_SVG_ROUNDTABLE_STOP + '<span>停止</span></button>'
      : '')
    + '</div>';
}

export function renderRoundtableDockNoticeHtml(rt, { isRemoteWeb = false } = {}) {
  if (!rt || !rt.roundtable_id) return '';
  const guard = getRoundtableInterjectGuard(rt, { isRemoteWeb });
  if (guard.limitReached) {
    return '<div class="rt-interject-notice warn" role="status">' + escapeHtml(guard.reason) + '</div>';
  }
  if (isRemoteWeb) {
    return '<div class="rt-interject-notice info" role="note">' + escapeHtml(guard.reason) + '</div>';
  }
  if (guard.mode === 'supplement') {
    return '<div class="rt-interject-notice info" role="status">' + escapeHtml(guard.reason) + '</div>';
  }
  return '';
}

export function renderRoundtableDockMentionPickerHtml(rt, { mentionOpen = false } = {}) {
  const seats = Array.isArray(rt && rt.seats) ? rt.seats : [];
  if (!mentionOpen || seats.length === 0) return '';
  const items = seats.map(s => {
    if (!s) return '';
    const slot = normalizeMorandiSlot(s.color_slot);
    const initial = getSeatInitialChar(s.alias, s.role_badge, s.seat_id);
    const alias = s.alias || s.short_code || s.seat_id || '';
    const roleText = s.role_badge || formatProviderShortLabel(s.provider) || '';
    return '<button type="button" class="rt-mention-pick-item" data-rt-act="pick-mention" data-seat-alias="' + escapeHtml(alias) + '">'
      + '<span class="rt-avatar xs role-color-' + slot + '" aria-hidden="true">' + escapeHtml(initial) + '</span>'
      + '<span class="rt-mp-name">@' + escapeHtml(alias) + '</span>'
      + (roleText ? '<span class="rt-mp-role">' + escapeHtml(roleText) + '</span>' : '')
      + '</button>';
  }).join('');
  return '<div class="rt-mention-picker" role="listbox" aria-label="点名圆桌成员">'
    + '<button type="button" class="rt-mention-pick-item is-all" data-rt-act="pick-mention" data-seat-alias="全员">'
    + '<span class="rt-mp-name">@全员</span><span class="rt-mp-role">广播给所有成员</span>'
    + '</button>'
    + items
    + '</div>';
}

export function renderRoundtableSpeakingBarHtml(rt, opts = {}) {
  if (!rt || !rt.roundtable_id) return '';
  const options = typeof opts === 'number' ? { nowMs: opts } : (opts || {});
  const nowMs = Number(options.nowMs || Date.now());
  const isRemoteWeb = Boolean(options.isRemoteWeb);
  const draft = String(options.draft || '');
  const sending = Boolean(options.sending);
  const mentionOpen = Boolean(options.mentionOpen);
  const guard = getRoundtableInterjectGuard(rt, { isRemoteWeb });
  const ctrlHtml = renderRoundtableDockCtrlHtml(rt, { nowMs, isRemoteWeb });
  const modeBannerHtml = renderRoundtableDockNoticeHtml(rt, { isRemoteWeb });
  const mentionPickerHtml = renderRoundtableDockMentionPickerHtml(rt, { mentionOpen });
  const sendDisabled = !guard.canSend || sending || !draft.trim();

  return '<div class="rt-bottom-dock" data-rt-id="' + escapeHtml(rt.roundtable_id)
    + '" data-rt-dock-id="' + escapeHtml(rt.roundtable_id)
    + '" data-rt-interject-mode="' + escapeHtml(guard.mode) + '">'
    + '<div class="rt-ctrl-strip" data-rt-slot="ctrl">' + ctrlHtml + '</div>'
    + '<div class="rt-interject-notice-slot' + (modeBannerHtml ? '' : ' hidden') + '" data-rt-slot="notice">' + modeBannerHtml + '</div>'
    + '<div class="rt-interject-wrap">'
    + '<div class="rt-mention-picker-slot" data-rt-slot="mention">' + mentionPickerHtml + '</div>'
    + '<div class="rt-interject-box' + (!guard.canSend ? ' is-disabled' : '') + '">'
    + '<button type="button" class="rt-at-btn" data-rt-act="toggle-mention-picker" title="点名圆桌成员 (@)" aria-label="点名圆桌成员"'
    + (!guard.canSend ? ' disabled' : '') + '>@</button>'
    + '<textarea id="rtInterjectInput" class="rt-interject-input" rows="1" placeholder="' + escapeHtml(guard.placeholder) + '"'
    + (!guard.canSend ? ' disabled' : '') + '>' + escapeHtml(draft) + '</textarea>'
    + '<button type="button" id="btnRtInterjectSend" class="rt-send-btn' + (sendDisabled ? ' disabled' : '')
    + '" data-rt-act="send-interject" title="' + escapeHtml(guard.sendLabel) + '" aria-label="' + escapeHtml(guard.sendLabel) + '"'
    + (sendDisabled ? ' disabled' : '') + '>'
    + W3_SVG_ROUNDTABLE_SEND
    + '</button>'
    + '</div>'
    + '</div>'
    + '</div>';
}

const STANCE_CONFIG = {
  opening: { label: '初始观点', cls: 'opening' },
  agree: { label: '认同', cls: 'agree' },
  disagree: { label: '不同意见', cls: 'disagree' },
  reserve: { label: '保留意见', cls: 'reserve' },
  supplement: { label: '补充建议', cls: 'supplement' }
};

function findMentionedSeatAlias(text, seats = [], selfAlias = '') {
  const raw = String(text || '');
  if (!raw.includes('@')) return '';
  const selfLow = String(selfAlias || '').trim().toLowerCase();
  const aliasList = (Array.isArray(seats) ? seats : [])
    .map(s => String((s && s.alias) || '').trim())
    .filter(a => a && a.toLowerCase() !== selfLow);
  const re = /@([a-zA-Z0-9_\u4e00-\u9fa5-]{1,24})/g;
  let m;
  while ((m = re.exec(raw)) !== null) {
    const tok = m[1];
    if (!tok) continue;
    const hit = aliasList.find(a => a.toLowerCase() === tok.toLowerCase());
    if (hit) return hit;
  }
  return '';
}

export function stripRoundtableDoneReceiptPrefix(raw) {
  const src = String(raw || '');
  if (!src) return '';
  const stripped = src.replace(/^\s*\[DONE\s+RT-[^\]]+\][ \t]*(?:\r?\n)?/i, '');
  return stripped.trim() ? stripped : src;
}

function summarizeFirstSentence(text, maxLen = 58) {
  const clean = stripRoundtableDoneReceiptPrefix(text)
    .replace(/```[\s\S]*?```/g, '')
    .replace(/^\[DONE\s+[^\]]+\]\s*/i, '')
    .replace(/^#{1,6}\s+/gm, '')
    .replace(/\*\*([^*]+)\*\*/g, '$1')
    .replace(/`([^`]+)`/g, '$1')
    .replace(/\s+/g, ' ')
    .trim();
  if (!clean) return '';
  const chars = Array.from(clean);
  if (chars.length <= maxLen) return clean;
  return chars.slice(0, maxLen).join('') + '…';
}

export function deriveRoundtableMessageMeta(msg, rt) {
  const kind = String((msg && msg.kind) || 'opinion').toLowerCase();
  const round = Math.max(1, Number((msg && msg.round) || 1));
  const seats = Array.isArray(rt && rt.seats) ? rt.seats : [];
  const seat = seats.find(s => s && ((msg.seat_id && s.seat_id === msg.seat_id) || (msg.alias && s.alias === msg.alias))) || null;
  const selfAlias = String((msg && msg.alias) || (seat && seat.alias) || '').trim();
  const content = stripRoundtableDoneReceiptPrefix((msg && msg.content) || '');
  const sections = (msg && msg.structured_sections && typeof msg.structured_sections === 'object')
    ? msg.structured_sections
    : null;
  const cleanSectionList = list => (Array.isArray(list) ? list.filter(Boolean).map(x => stripRoundtableDoneReceiptPrefix(x)) : []);
  const agrees = sections ? cleanSectionList(sections.agrees) : [];
  const disagrees = sections ? cleanSectionList(sections.disagrees) : [];
  const additions = sections ? cleanSectionList(sections.additions) : [];
  const hasSections = agrees.length > 0 || disagrees.length > 0 || additions.length > 0;

  const badges = [];
  const pushBadge = (type, targetAlias = '') => {
    const cfg = STANCE_CONFIG[type];
    if (!cfg) return;
    let label = cfg.label;
    if (targetAlias) {
      if (type === 'agree') label = '认同 @' + targetAlias;
      else if (type === 'disagree') label = '不同意见 · @' + targetAlias;
    }
    if (!badges.some(b => b.cls === cfg.cls && b.label === label)) {
      badges.push({ cls: cfg.cls, label });
    }
  };

  const explicitStance = String((msg && msg.stance) || '').trim().toLowerCase();
  const explicitTarget = String((msg && (msg.reply_to_alias || msg.target_alias)) || '').replace(/^@+/, '').trim();

  if (explicitStance && STANCE_CONFIG[explicitStance]) {
    pushBadge(explicitStance, explicitTarget || findMentionedSeatAlias(content, seats, selfAlias));
  } else if (hasSections) {
    if (disagrees.length > 0) {
      const disText = disagrees.join(' ');
      const disTarget = findMentionedSeatAlias(disText, seats, selfAlias);
      const hasReserveWord = /保留意见|顾虑|谨慎/.test(disText);
      const hasOpposeWord = /不同意|反对|反驳|质疑|不建议|无需/.test(disText);
      if (hasOpposeWord || disTarget) pushBadge('disagree', disTarget);
      if (hasReserveWord || (!hasOpposeWord && !disTarget)) pushBadge('reserve');
    }
    if (agrees.length > 0) {
      const agTarget = findMentionedSeatAlias(agrees.join(' '), seats, selfAlias);
      pushBadge('agree', agTarget);
    }
    if (badges.length === 0 && additions.length > 0) {
      pushBadge('supplement');
    }
  } else if (kind === 'rebuttal' || round >= 2) {
    const hasAgreeHeading = /【认同】|赞同|认同\s*@/.test(content);
    const hasDisagreeHeading = /【反驳|不同意|反对|质疑/.test(content);
    const hasReserveHeading = /保留意见|有顾虑/.test(content);
    const mentioned = explicitTarget || findMentionedSeatAlias(content, seats, selfAlias);
    if (hasDisagreeHeading) pushBadge('disagree', mentioned);
    if (hasReserveHeading) pushBadge('reserve');
    if (hasAgreeHeading && !hasDisagreeHeading) pushBadge('agree', mentioned);
    if (badges.length === 0) pushBadge('supplement');
  } else {
    pushBadge('opening');
  }

  // Light quote bar above bubble body when replying to a specific peer
  let quote = null;
  const rawQuoteText = String((msg && msg.quote_text) || '').trim();
  if (rawQuoteText) {
    quote = {
      target: explicitTarget ? ('@' + explicitTarget) : '',
      text: summarizeFirstSentence(rawQuoteText, 72)
    };
  } else if (round >= 2) {
    const replyTarget = explicitTarget
      || findMentionedSeatAlias(disagrees.join(' ') || agrees.join(' ') || content, seats, selfAlias);
    if (replyTarget && Array.isArray(rt && rt.messages)) {
      const prevMsgs = rt.messages.filter(x =>
        x && x.msg_id !== msg.msg_id
        && Number(x.round || 0) < round
        && String(x.alias || '').toLowerCase() === replyTarget.toLowerCase()
        && (x.kind === 'opinion' || x.kind === 'rebuttal')
      );
      const refMsg = prevMsgs.length > 0 ? prevMsgs[prevMsgs.length - 1] : null;
      const snippet = refMsg ? summarizeFirstSentence(refMsg.content || '', 56) : '';
      if (snippet) {
        quote = { target: '@' + replyTarget, text: snippet };
      }
    }
  }

  return {
    badges,
    quote,
    providerLabel: formatProviderShortLabel((msg && msg.provider) || (seat && seat.provider) || ''),
    hasSections,
    sections: hasSections ? { agrees, disagrees, additions } : null
  };
}

function getRoundtableSummaryDecisions(card) {
  if (!card || typeof card !== 'object') return [];
  if (Array.isArray(card.decisions_needed) && card.decisions_needed.length > 0) {
    return card.decisions_needed.filter(Boolean);
  }
  if (Array.isArray(card.decisions_for_user) && card.decisions_for_user.length > 0) {
    return card.decisions_for_user.filter(Boolean);
  }
  return [];
}

function normSummaryKeyPart(raw) {
  return String(raw || '').trim().replace(/\s+/g, ' ').toLowerCase();
}

function normSummarySeatKey(raw) {
  return normSummaryKeyPart(String(raw || '').replace(/^@+/, ''));
}

// Merge dissents + divergences by normalized (point, seat, stance/reason) tuple so same-point seats never overwrite each other.
function mergeRoundtableSummaryDisagreements(dissents = [], divergences = []) {
  const groups = new Map();
  const ensureGroup = rawPoint => {
    const cleanPoint = String(rawPoint || '').trim();
    const key = normSummaryKeyPart(cleanPoint) || '__default__';
    if (!groups.has(key)) {
      groups.set(key, { point: cleanPoint, rows: [], seenKeys: new Set() });
    }
    return { key, group: groups.get(key) };
  };

  for (const d of (Array.isArray(dissents) ? dissents : [])) {
    if (!d) continue;
    const pt = String(d.point || '保留意见').trim();
    const seat = String(d.seat || '').trim();
    const reason = String(d.reason || '').trim();
    const { key, group } = ensureGroup(pt);
    const tripleKey = key + '|' + normSummarySeatKey(seat) + '|' + normSummaryKeyPart(reason);
    if (group.seenKeys.has(tripleKey)) continue;
    group.seenKeys.add(tripleKey);
    group.rows.push({
      slot: normalizeMorandiSlot(d.color_slot),
      seat,
      isDissent: true,
      text: reason
    });
  }

  for (const div of (Array.isArray(divergences) ? divergences : [])) {
    if (!div) continue;
    const pt = String(div.point || '').trim();
    const positions = Array.isArray(div.positions) ? div.positions : [];
    const { key, group } = ensureGroup(pt);
    for (const p of positions) {
      if (!p) continue;
      const seat = String(p.seat || '').trim();
      const stance = String(p.stance || '').trim();
      const tripleKey = key + '|' + normSummarySeatKey(seat) + '|' + normSummaryKeyPart(stance);
      if (group.seenKeys.has(tripleKey)) continue;
      group.seenKeys.add(tripleKey);
      group.rows.push({
        slot: normalizeMorandiSlot(p.color_slot),
        seat,
        isDissent: false,
        text: stance
      });
    }
  }

  return Array.from(groups.values()).filter(g => g.rows.length > 0 || g.point);
}

export function renderRoundtableSummaryCardHtml(rt, { isRemoteWeb = false } = {}) {
  if (!rt || !rt.summary_card || typeof rt.summary_card !== 'object') return '';
  const card = rt.summary_card;
  const consensus = Array.isArray(card.consensus) ? card.consensus.filter(Boolean) : [];
  const divergences = Array.isArray(card.divergences) ? card.divergences.filter(Boolean) : [];
  const dissents = Array.isArray(card.dissents) ? card.dissents.filter(Boolean) : [];
  const decisions = getRoundtableSummaryDecisions(card);
  const nextAct = String(card.recommended_next_action || '').trim();
  const genBy = String(card.generated_by || '').trim();
  const fallbackTag = genBy === 'rule_fallback'
    ? '规则要点提取'
    : (genBy === 'markdown_fallback' ? '结构化提取' : '');
  const curRound = Math.max(1, Number(rt.current_round || 1));
  const seatCnt = Array.isArray(rt.seats) ? rt.seats.length : 0;
  const guard = getRoundtableInterjectGuard(rt, { isRemoteWeb });
  const canDiscussDivergence = !isRemoteWeb
    && !guard.limitReached
    && String(rt.status || '').toUpperCase() !== 'CONVERGING'
    && !guard.isBusySeats;

  let bodyHtml = '';

  // Segment 1: Consensus
  if (consensus.length > 0) {
    bodyHtml += '<section class="rt-sum-section is-consensus">'
      + '<div class="rt-sum-sec-pill consensus">1. 达成共识（统一结论）</div>'
      + '<ul class="rt-sum-list">' + consensus.map(x => '<li>' + escapeHtml(String(x)) + '</li>').join('') + '</ul>'
      + '</section>';
  }

  // Segment 2: Dissents + Divergences (tuple-deduplicated by point+seat+stance/reason; never swallows same-point peers)
  const mergedGroups = mergeRoundtableSummaryDisagreements(dissents, divergences);
  if (mergedGroups.length > 0) {
    const dissentCardsHtml = mergedGroups.map(g => {
      const rowsHtml = g.rows.map(row => {
        const dispSeat = row.seat ? (row.seat.startsWith('@') ? row.seat : ('@' + row.seat)) : '@成员';
        const initial = getSeatInitialChar(row.seat, '', '');
        const badgeText = row.isDissent ? (dispSeat + ' · 保留意见') : dispSeat;
        return '<div class="rt-div-pos">'
          + '<span class="rt-avatar xs role-color-' + row.slot + '" aria-hidden="true">' + escapeHtml(initial) + '</span>'
          + '<span class="rt-div-seat role-color-' + row.slot + '">' + escapeHtml(badgeText) + '</span>'
          + '<span class="rt-div-stance">' + escapeHtml(row.text) + '</span>'
          + '</div>';
      }).join('');
      return '<div class="rt-div-item">'
        + (g.point ? '<div class="rt-div-point">' + escapeHtml(g.point) + '</div>' : '')
        + rowsHtml
        + '</div>';
    });
    bodyHtml += '<section class="rt-sum-section is-divergence">'
      + '<div class="rt-sum-sec-pill divergence">2. 保留意见与分歧</div>'
      + '<div class="rt-div-list">' + dissentCardsHtml.join('') + '</div>'
      + '</section>';
  }

  // Segment 3: Decisions Needed
  if (decisions.length > 0 || nextAct) {
    bodyHtml += '<section class="rt-sum-section is-decision">'
      + '<div class="rt-sum-sec-pill decision">3. 待你决策</div>'
      + '<div class="rt-sum-decision-box">'
      + (decisions.length > 0
        ? '<ol class="rt-sum-ol">' + decisions.map(d => '<li>' + escapeHtml(String(d)) + '</li>').join('') + '</ol>'
        : '')
      + (nextAct
        ? '<div class="rt-next-action"><strong>推荐行动：</strong>' + escapeHtml(nextAct) + '</div>'
        : '')
      + '</div>'
      + '</section>';
  }

  return '<div class="rt-phase-divider"><span>已生成圆桌讨论结论</span></div>'
    + '<section class="rt-summary-card" data-rt-id="' + escapeHtml(rt.roundtable_id || '') + '" aria-label="圆桌讨论结论">'
    + '<div class="rt-summary-head">'
    + '<span class="rt-summary-title">' + W3_SVG_ROUNDTABLE
    + '<span>圆桌讨论结论</span></span>'
    + '<span class="rt-summary-meta-right">'
    + (fallbackTag ? '<span class="rt-fallback-tag">' + escapeHtml(fallbackTag) + '</span>' : '')
    + '<span class="rt-summary-meta tabular">共 ' + curRound + ' 轮 · ' + seatCnt + ' 位成员</span>'
    + '</span>'
    + '</div>'
    + '<div class="rt-summary-body">' + bodyHtml + '</div>'
    + '<div class="rt-summary-foot">'
    + (canDiscussDivergence
      ? '<button type="button" class="btn-secondary rt-foot-btn" data-rt-act="discuss-divergence">就分歧再聊一轮</button>'
      : '')
    + '<button type="button" class="btn-primary rt-foot-btn" data-rt-act="adopt-summary">采纳共识并执行</button>'
    + '<button type="button" class="btn-secondary rt-foot-btn rt-copy-btn" data-rt-act="copy-summary">'
    + W3_SVG_ROUNDTABLE_COPY + '<span>复制结论</span></button>'
    + '</div>'
    + '</section>';
}

export function buildRoundtableAdoptDraft(rt) {
  if (!rt || !rt.summary_card) return '';
  const card = rt.summary_card;
  const lines = [];
  if (rt.topic) lines.push('【圆桌共识结论】' + String(rt.topic).trim());
  const consensus = Array.isArray(card.consensus) ? card.consensus.filter(Boolean) : [];
  if (consensus.length > 0) {
    lines.push('达成共识：');
    consensus.forEach((c, idx) => lines.push((idx + 1) + '. ' + String(c).trim()));
  }
  const nextAct = String(card.recommended_next_action || '').trim();
  if (nextAct) {
    lines.push('下一步行动：' + nextAct);
  }
  return lines.join('\n').trim();
}

export function buildRoundtableSummaryMarkdown(rt) {
  if (!rt || !rt.summary_card) return '';
  const card = rt.summary_card;
  const lines = [];
  lines.push('# 圆桌讨论结论：' + String(rt.topic || rt.roundtable_id || '圆桌讨论').trim());
  lines.push('');
  const consensus = Array.isArray(card.consensus) ? card.consensus.filter(Boolean) : [];
  if (consensus.length > 0) {
    lines.push('## 1. 达成共识（统一结论）');
    consensus.forEach((c, idx) => lines.push((idx + 1) + '. ' + String(c).trim()));
    lines.push('');
  }
  const dissents = Array.isArray(card.dissents) ? card.dissents.filter(Boolean) : [];
  const divergences = Array.isArray(card.divergences) ? card.divergences.filter(Boolean) : [];
  const mergedGroups = mergeRoundtableSummaryDisagreements(dissents, divergences);
  if (mergedGroups.length > 0) {
    lines.push('## 2. 保留意见与分歧');
    for (const g of mergedGroups) {
      if (g.point) lines.push('- **' + g.point + '**');
      for (const row of g.rows) {
        const disp = row.seat ? (row.seat.startsWith('@') ? row.seat : ('@' + row.seat)) : '@成员';
        lines.push('  - ' + disp + (row.isDissent ? '（保留意见）' : '') + '：' + row.text);
      }
    }
    lines.push('');
  }
  const decisions = getRoundtableSummaryDecisions(card);
  const nextAct = String(card.recommended_next_action || '').trim();
  if (decisions.length > 0 || nextAct) {
    lines.push('## 3. 待你决策');
    decisions.forEach((d, idx) => lines.push((idx + 1) + '. ' + String(d).trim()));
    if (nextAct) lines.push('- **推荐行动**：' + nextAct);
  }
  return lines.join('\n').trim();
}

export function buildRoundtableDivergencePrompt(rt) {
  if (!rt || !rt.summary_card) return '请各位针对尚未收敛的分歧点继续展开一轮深入讨论并给出明确建议。';
  const card = rt.summary_card;
  const points = [];
  for (const d of (Array.isArray(card.dissents) ? card.dissents : [])) {
    if (d && d.point && !points.includes(d.point)) points.push(String(d.point).trim());
  }
  for (const div of (Array.isArray(card.divergences) ? card.divergences : [])) {
    if (div && div.point && !points.includes(div.point)) points.push(String(div.point).trim());
  }
  for (const dec of getRoundtableSummaryDecisions(card)) {
    if (dec && !points.includes(dec)) points.push(String(dec).trim());
  }
  if (points.length === 0) {
    return '请各位就上述结论的边界风险与执行细节再补充讨论一轮。';
  }
  return '请各位重点围绕以下分歧与待决策点再讨论一轮，给出可落地取舍建议：' + points.slice(0, 3).join('；');
}

function getRoundDividerText(round, seatCnt) {
  const r = Math.max(1, Number(round || 1));
  if (r === 1) {
    return '第 1 轮 · 各抒己见' + (seatCnt > 0 ? ('（' + seatCnt + ' 位成员并发发表独立观点）') : '');
  }
  if (r === 2) {
    return '第 2 轮 · 互评交锋（成员阅读彼此观点，表达认同、质疑或保留意见）';
  }
  return '第 ' + r + ' 轮 · 追问续聊（围绕最新插话深入讨论）';
}

export function renderRoundtableMessagesHtml(rt, {
  isDark = false,
  nowMs = Date.now(),
  isRemoteWeb = false,
  thinkingSinceBySeat = null
} = {}) {
  if (!rt || !rt.roundtable_id) return '';
  const modeLabel = rt.mode === 'brainstorm' ? '头脑风暴' : '只读评审';
  const msgs = Array.isArray(rt.messages) ? rt.messages : [];
  const seats = Array.isArray(rt.seats) ? rt.seats : [];
  const seatCnt = seats.length;
  const status = String(rt.status || 'RUNNING').toUpperCase();
  const curRound = Math.max(1, Number(rt.current_round || 1));
  const sinceMap = thinkingSinceBySeat instanceof Map ? thinkingSinceBySeat : null;

  let html = '<div class="chat-messages-inner rt-stream-wrap">'
    + '<div class="rt-topic-card">'
    + '<div class="rt-topic-meta">'
    + '<span class="rt-mode-tag">' + escapeHtml(modeLabel) + '</span>'
    + '<span class="rt-id-tag mono">' + escapeHtml(rt.roundtable_id) + '</span>'
    + (rt.created_at_ms ? '<span class="rt-time-tag">' + escapeHtml(formatRelativeTime(new Date(rt.created_at_ms).toISOString())) + '</span>' : '')
    + '</div>'
    + '<div class="rt-topic-text">' + escapeHtml(rt.topic || '') + '</div>'
    + '</div>';

  let lastRoundShown = 0;

  for (const m of msgs) {
    if (!m) continue;
    const kind = String(m.kind || 'opinion').toLowerCase();
    if (kind === 'topic') continue;

    if (kind === 'summary') {
      const mRound = Number(m.round || 0);
      // Skip duplicate current-round summary text when structured summary_card is rendered below,
      // while preserving historical round summary records in the group timeline.
      if (rt.summary_card && (mRound === 0 || mRound >= curRound)) continue;
      html += '<div class="rt-system-pill is-history-summary">' + escapeHtml(m.content || '') + '</div>';
      continue;
    }

    if (kind === 'system') {
      html += '<div class="rt-system-pill">' + escapeHtml(m.content || '') + '</div>';
      continue;
    }

    if (kind === 'user_interject' || kind === 'user') {
      const timeStr = m.created_at_ms ? formatRelativeTime(new Date(m.created_at_ms).toISOString()) : '';
      html += '<div class="rt-chat-row is-user" data-rt-msg-id="' + escapeHtml(m.msg_id || '') + '">'
        + '<div class="rt-chat-user-col">'
        + '<div class="rt-bubble is-user">'
        + '<div class="rt-user-text">' + escapeHtml(m.content || '').replace(/\n/g, '<br>') + '</div>'
        + '</div>'
        + (timeStr ? '<div class="rt-user-time">' + escapeHtml(timeStr) + '</div>' : '')
        + '</div>'
        + '</div>';
      continue;
    }

    const msgRound = Math.max(1, Number(m.round || 1));
    if (msgRound !== lastRoundShown) {
      lastRoundShown = msgRound;
      html += '<div class="rt-phase-divider"><span>' + escapeHtml(getRoundDividerText(msgRound, seatCnt)) + '</span></div>';
    }

    const slot = normalizeMorandiSlot(m.color_slot);
    const speaker = m.alias ? ('@' + m.alias) : (m.role_badge || m.seat_id || '席位');
    const initial = getSeatInitialChar(m.alias, m.role_badge, m.seat_id);
    const meta = deriveRoundtableMessageMeta(m, rt);
    const roleChip = (m.role_badge && m.alias && m.role_badge !== m.alias)
      ? '<span class="rt-voice-role">' + escapeHtml(m.role_badge) + '</span>'
      : '';
    const providerChip = meta.providerLabel
      ? '<span class="rt-voice-provider">' + escapeHtml(meta.providerLabel) + '</span>'
      : '';
    const badgesHtml = meta.badges.map(b =>
      '<span class="rt-stance-tag tone-' + escapeHtml(b.cls) + '">' + escapeHtml(b.label) + '</span>'
    ).join('');
    const timeStr = m.created_at_ms ? formatRelativeTime(new Date(m.created_at_ms).toISOString()) : '';

    let quoteHtml = '';
    if (meta.quote && meta.quote.text) {
      quoteHtml = '<div class="rt-bubble-quote">'
        + (meta.quote.target ? ('回应 ' + escapeHtml(meta.quote.target) + '：') : '引用：')
        + escapeHtml(meta.quote.text)
        + '</div>';
    }

    let bodyContentHtml = '';
    if (meta.hasSections && meta.sections) {
      const secBlocks = [];
      if (meta.sections.agrees.length > 0) {
        secBlocks.push(
          '<div class="rt-sec-block tone-agree">'
          + '<div class="rt-sec-label">认同</div>'
          + '<div class="rt-sec-body md-body">' + renderMarkdown(meta.sections.agrees.join('\n\n'), { isDark }) + '</div>'
          + '</div>'
        );
      }
      if (meta.sections.disagrees.length > 0) {
        secBlocks.push(
          '<div class="rt-sec-block tone-disagree">'
          + '<div class="rt-sec-label">反驳 / 保留意见</div>'
          + '<div class="rt-sec-body md-body">' + renderMarkdown(meta.sections.disagrees.join('\n\n'), { isDark }) + '</div>'
          + '</div>'
        );
      }
      if (meta.sections.additions.length > 0) {
        secBlocks.push(
          '<div class="rt-sec-block tone-supplement">'
          + '<div class="rt-sec-label">补充建议</div>'
          + '<div class="rt-sec-body md-body">' + renderMarkdown(meta.sections.additions.join('\n\n'), { isDark }) + '</div>'
          + '</div>'
        );
      }
      bodyContentHtml = '<div class="rt-structured-sections">' + secBlocks.join('') + '</div>';
    } else {
      const displayContent = stripRoundtableDoneReceiptPrefix(m.content || '');
      bodyContentHtml = '<div class="rt-voice-body md-body">' + renderMarkdown(displayContent, { isDark }) + '</div>';
    }

    html += '<article class="rt-chat-row is-agent role-color-' + slot + '" data-rt-msg-id="' + escapeHtml(m.msg_id || '') + '">'
      + '<button type="button" class="rt-avatar md role-color-' + slot + '" data-rt-act="mention-seat" data-seat-id="' + escapeHtml(m.seat_id || '')
      + '" data-seat-alias="' + escapeHtml(m.alias || m.seat_id || '')
      + '" title="点击在底栏 @ ' + escapeHtml(m.alias || m.seat_id || '') + '">'
      + '<span class="rt-avatar-char">' + escapeHtml(initial) + '</span>'
      + '</button>'
      + '<div class="rt-chat-col">'
      + '<div class="rt-chat-head">'
      + '<span class="rt-chat-name">' + escapeHtml(speaker) + '</span>'
      + '<span class="rt-voice-round tabular">R' + msgRound + '</span>'
      + providerChip
      + roleChip
      + badgesHtml
      + (timeStr ? '<span class="rt-voice-time">' + escapeHtml(timeStr) + '</span>' : '')
      + '</div>'
      + '<div class="rt-bubble is-agent">'
      + quoteHtml
      + bodyContentHtml
      + '</div>'
      + '</div>'
      + '</article>';
  }

  // Ensure active round divider appears even before the first reply arrives
  if (status === 'RUNNING' && curRound > lastRoundShown) {
    html += '<div class="rt-phase-divider"><span>' + escapeHtml(getRoundDividerText(curRound, seatCnt)) + '</span></div>';
  }

  // Live thinking / queued / pending seat placeholder bubbles
  if (status === 'RUNNING') {
    for (const s of seats) {
      if (!s) continue;
      const st = String(s.state || '').toLowerCase();
      if (st !== 'thinking' && st !== 'queued' && st !== 'pending') continue;
      const slot = normalizeMorandiSlot(s.color_slot);
      const initial = getSeatInitialChar(s.alias, s.role_badge, s.seat_id);
      const speaker = s.alias ? ('@' + s.alias) : (s.role_badge || s.short_code || s.seat_id || '席位');
      const provChip = formatProviderShortLabel(s.provider)
        ? '<span class="rt-voice-provider">' + escapeHtml(formatProviderShortLabel(s.provider)) + '</span>'
        : '';
      const sinceKey = String(rt.roundtable_id || '') + ':' + curRound + ':' + String(s.seat_id || s.alias || '');
      const sinceMs = Number(
        (sinceMap && sinceMap.get(sinceKey))
        || s.thinking_started_at_ms
        || rt.round_started_at_ms
        || rt.updated_at_ms
        || rt.created_at_ms
        || nowMs
      );
      const elapsedStr = formatRoundtableElapsed(sinceMs, nowMs);
      const bubbleHtml = st === 'thinking'
        ? '<div class="rt-bubble is-thinking">'
          + '<span class="rt-typing-dots" aria-hidden="true"><span></span><span></span><span></span></span>'
          + '<span class="rt-thinking-text">正在阅读群内观点并思考…</span>'
          + '<span class="rt-think-elapsed tabular" data-rt-think-since="' + escapeHtml(String(sinceMs)) + '">' + escapeHtml(elapsedStr) + '</span>'
          + '</div>'
        : '<div class="rt-bubble is-queued">'
          + '<span class="rt-queued-dot" aria-hidden="true"></span>'
          + '<span class="rt-queued-text">'
          + (st === 'pending' ? '正在准备派发本轮发言指令…' : '目标会话正忙，发言指令已安全排队等待出队…')
          + '</span>'
          + '</div>';
      html += '<div class="rt-chat-row is-agent is-' + escapeHtml(st) + ' role-color-' + slot + '" data-rt-seat-id="' + escapeHtml(s.seat_id || '') + '">'
        + '<span class="rt-avatar md role-color-' + slot + '" aria-hidden="true">'
        + '<span class="rt-avatar-char">' + escapeHtml(initial) + '</span>'
        + '<span class="rt-avatar-dot state-' + escapeHtml(st) + '"></span>'
        + '</span>'
        + '<div class="rt-chat-col">'
        + '<div class="rt-chat-head">'
        + '<span class="rt-chat-name">' + escapeHtml(speaker) + '</span>'
        + provChip
        + '</div>'
        + bubbleHtml
        + '</div>'
        + '</div>';
    }
  }

  // Per-seat delivery failed / timed_out bubbles with state-aware recovery action:
  // - CONVERGING: disabled/hidden (avoid 409 already_converging)
  // - DONE: targeted followup via POST /interject ("单独追问此席", avoid /retry 409)
  // - RUNNING / STOPPED / TIMED_OUT: direct single-seat retry via POST /seats/{id}/retry ("重试此席")
  const interjectGuard = getRoundtableInterjectGuard(rt, { isRemoteWeb });
  for (const s of seats) {
    if (!s) continue;
    const st = String(s.state || '').toLowerCase();
    if (st !== 'failed' && st !== 'timed_out') continue;
    const slot = normalizeMorandiSlot(s.color_slot);
    const initial = getSeatInitialChar(s.alias, s.role_badge, s.seat_id);
    const speaker = s.alias ? ('@' + s.alias) : (s.role_badge || s.short_code || s.seat_id || '席位');
    const reason = String(s.error_reason || '').trim()
      || (st === 'timed_out' ? '本轮响应超时，不阻塞其余席位' : '目标会话离线或暂时忙碌');
    let actionBtnHtml = '';
    if (!isRemoteWeb && status !== 'CONVERGING') {
      if (status === 'DONE') {
        if (!interjectGuard.limitReached) {
          actionBtnHtml = '<button type="button" class="rt-retry-seat-btn" data-rt-act="followup-seat" data-seat-id="' + escapeHtml(s.seat_id || '')
            + '" data-seat-alias="' + escapeHtml(s.alias || s.short_code || s.seat_id || '') + '">'
            + W3_SVG_ROUNDTABLE_RETRY + '<span>单独追问此席</span></button>';
        }
      } else {
        actionBtnHtml = '<button type="button" class="rt-retry-seat-btn" data-rt-act="retry-seat" data-seat-id="' + escapeHtml(s.seat_id || '')
          + '" data-seat-alias="' + escapeHtml(s.alias || s.short_code || s.seat_id || '') + '">'
          + W3_SVG_ROUNDTABLE_RETRY + '<span>重试此席</span></button>';
      }
    }
    html += '<div class="rt-chat-row is-agent is-failed role-color-' + slot + '" data-rt-failed-seat="' + escapeHtml(s.seat_id || '') + '">'
      + '<span class="rt-avatar md role-color-' + slot + '" aria-hidden="true">'
      + '<span class="rt-avatar-char">' + escapeHtml(initial) + '</span>'
      + '<span class="rt-avatar-dot state-' + escapeHtml(st) + '"></span>'
      + '</span>'
      + '<div class="rt-chat-col">'
      + '<div class="rt-bubble is-failed">'
      + '<div class="rt-failed-body">'
      + '<span class="rt-failed-msg"><strong>' + escapeHtml(speaker) + '</strong> 暂未收到回复（' + escapeHtml(reason) + '）</span>'
      + '</div>'
      + actionBtnHtml
      + '</div>'
      + '</div>'
      + '</div>';
  }

  if (status === 'CONVERGING') {
    html += '<div class="rt-converging-pill" role="status">'
      + '<span class="rt-typing-dots" aria-hidden="true"><span></span><span></span><span></span></span>'
      + '<span>正在汇总各方共识、保留意见与待决策项…</span>'
      + '</div>';
  }

  if (rt.summary_card) {
    html += renderRoundtableSummaryCardHtml(rt, { isRemoteWeb });
  }
  html += '</div>';
  return html;
}

// Merge incremental WS `roundtable_updated` frame with monotonic event_seq deduplication.
// Backward-compatible with v1 servers that omit event_seq / latest_message / round_phase.
export function mergeRoundtableUpdateFrame(currentRt, frame, lastEventSeq = 0) {
  if (!frame || typeof frame !== 'object') {
    return { applied: false, nextRt: currentRt, nextEventSeq: Number(lastEventSeq || 0), needsDetailSync: false };
  }
  const incomingSeq = Number(frame.event_seq || 0);
  const prevSeq = Math.max(Number(lastEventSeq || 0), Number((currentRt && currentRt.event_seq) || 0));
  if (incomingSeq > 0 && prevSeq > 0 && incomingSeq <= prevSeq) {
    return { applied: false, nextRt: currentRt, nextEventSeq: prevSeq, needsDetailSync: false };
  }
  const nextEventSeq = incomingSeq > 0 ? incomingSeq : prevSeq;
  if (!currentRt || !currentRt.roundtable_id) {
    return { applied: true, nextRt: currentRt, nextEventSeq, needsDetailSync: true };
  }

  const next = { ...currentRt };
  if (frame.status) next.status = frame.status;
  if (frame.round_phase !== undefined) next.round_phase = frame.round_phase;
  if (frame.current_round !== undefined) next.current_round = Number(frame.current_round);
  if (frame.max_rounds !== undefined) next.max_rounds = Number(frame.max_rounds);
  if (frame.round_deadline_ms !== undefined) next.round_deadline_ms = Number(frame.round_deadline_ms);
  if (frame.interject_count !== undefined) next.interject_count = Number(frame.interject_count);
  if (frame.updated_at_ms !== undefined) next.updated_at_ms = Number(frame.updated_at_ms);
  else next.updated_at_ms = Date.now();
  if (incomingSeq > 0) next.event_seq = incomingSeq;
  if (Array.isArray(frame.seats)) next.seats = frame.seats;

  let needsDetailSync = prevSeq > 0 && incomingSeq > prevSeq + 1;
  const msgs = Array.isArray(currentRt.messages) ? currentRt.messages.slice() : [];
  if (frame.latest_message && typeof frame.latest_message === 'object' && frame.latest_message.msg_id) {
    const mid = String(frame.latest_message.msg_id);
    const idx = msgs.findIndex(m => m && String(m.msg_id) === mid);
    if (idx >= 0) msgs[idx] = { ...msgs[idx], ...frame.latest_message };
    else msgs.push(frame.latest_message);
    next.messages = msgs;
  } else if (frame.latest_msg_id) {
    const hasMsg = msgs.some(m => m && String(m.msg_id) === String(frame.latest_msg_id));
    if (!hasMsg) needsDetailSync = true;
  } else if (!incomingSeq) {
    // Legacy v1 frame only sends status/round/seats without latest_message -> fetch detail to stay in sync
    needsDetailSync = true;
  }

  if (frame.summary_card && typeof frame.summary_card === 'object') {
    next.summary_card = frame.summary_card;
  } else if (String(next.status || '').toUpperCase() === 'RUNNING' && frame.current_round !== undefined && Number(frame.current_round) > Number(currentRt.current_round || 1)) {
    next.summary_card = null;
  }

  return {
    applied: true,
    nextRt: next,
    nextEventSeq,
    needsDetailSync
  };
}

// ============================================================================
// W3-D: Tool Group 3-Segment Summary, Thinking Peek, Table Export & M3.5 Approval
// ============================================================================

const TOOL_READ_RE = /(?:^|_)(?:read|view|list|find|grep|glob|search|ls|cat|stat|inspect|fetch|get|query|check)(?:$|_)/i;
const TOOL_EDIT_RE = /(?:^|_)(?:edit|write|replace|patch|apply|create|delete|remove|rename|move|insert|append|update|save|format)(?:$|_)/i;
const TOOL_CMD_RE = /(?:^|_)(?:run|exec|bash|shell|cmd|command|terminal|pty|build|test|winbuild|rbuild|gradle|npm|cargo|go|python|pwsh|sh)(?:$|_)/i;

export function categorizeToolName(name) {
  const s = String(name || '').trim().toLowerCase().replace(/[-\s.]+/g, '_');
  if (!s) return 'other';
  if (TOOL_CMD_RE.test(s)) return 'cmd';
  if (TOOL_EDIT_RE.test(s)) return 'edit';
  if (TOOL_READ_RE.test(s)) return 'read';
  return 'other';
}

const TOOL_CATEGORY_LABELS = {
  read: '读文件',
  edit: '改代码',
  cmd: '跑命令',
  other: '其他'
};

export function buildToolGroupThreeSegmentSummary(allTools = []) {
  const list = Array.isArray(allTools) ? allTools : [];
  const counts = { read: 0, edit: 0, cmd: 0, other: 0 };
  let errCount = 0;
  let runningCount = 0;
  for (const t of list) {
    if (!t) continue;
    counts[categorizeToolName(t.name)]++;
    if (t.status === 'error') errCount++;
    else if (t.status === 'running') runningCount++;
  }
  const primary = ['read', 'edit', 'cmd']
    .filter(k => counts[k] > 0)
    .sort((a, b) => counts[b] - counts[a]);
  const segments = primary.map(k => ({
    key: k,
    label: TOOL_CATEGORY_LABELS[k],
    count: counts[k],
    text: TOOL_CATEGORY_LABELS[k] + ' ' + counts[k]
  }));
  if (counts.other > 0) {
    segments.push({
      key: 'other',
      label: TOOL_CATEGORY_LABELS.other,
      count: counts.other,
      text: TOOL_CATEGORY_LABELS.other + ' ' + counts.other
    });
  }
  const text = segments.length > 0
    ? segments.map(s => s.text).join(' · ')
    : ('调用了 ' + list.length + ' 个工具');
  return {
    text,
    segments,
    totalCount: list.length,
    errCount,
    runningCount,
    allSuccess: errCount === 0 && runningCount === 0
  };
}

export function sortToolsErrorsFirst(allTools = []) {
  const list = Array.isArray(allTools) ? allTools : [];
  const indexed = list.map((tool, origIdx) => ({ tool, origIdx }));
  const hasErr = indexed.some(x => x.tool && x.tool.status === 'error');
  if (!hasErr) return indexed;
  const rank = t => (t && t.status === 'error' ? 0 : (t && t.status === 'running' ? 1 : 2));
  indexed.sort((a, b) => (rank(a.tool) - rank(b.tool)) || (a.origIdx - b.origIdx));
  return indexed;
}

export function formatThinkingDurationSec(item, fallbackMs = 0) {
  const msFromItem = (item && typeof item === 'object')
    ? Number(item.thinking_ms || item.thinking_duration_ms || item.duration_ms || 0)
    : 0;
  const ms = (Number.isFinite(msFromItem) && msFromItem > 0) ? msFromItem : Number(fallbackMs || 0);
  if (!Number.isFinite(ms) || ms <= 0) return '';
  const sec = Math.max(1, Math.round(ms / 1000));
  if (sec < 60) return sec + 's';
  const m = Math.floor(sec / 60);
  const rem = sec % 60;
  return rem > 0 ? (m + 'm ' + rem + 's') : (m + 'm');
}

export function formatThinkingElapsedSec(startedAtMs, nowMs = Date.now()) {
  const st = Number(startedAtMs || 0);
  if (!Number.isFinite(st) || st <= 0) return '';
  const sec = Math.max(1, Math.floor((nowMs - st) / 1000));
  if (sec < 60) return sec + 's';
  const m = Math.floor(sec / 60);
  const rem = sec % 60;
  return rem > 0 ? (m + 'm ' + rem + 's') : (m + 'm');
}

export function extractThinkingPeekText(rawThinking, maxLines = 3) {
  const text = String(rawThinking || '').replace(/\r\n/g, '\n').trim();
  if (!text) return '';
  const lines = text.split('\n').map(l => l.trim()).filter(Boolean);
  if (lines.length <= maxLines) return lines.join('\n');
  return lines.slice(-maxLines).join('\n');
}

export function escapeCsvCell(val) {
  let s = String(val == null ? '' : val).replace(/\r\n/g, '\n').replace(/\r/g, '\n');
  if ((/^[\t\r]*[=+\-@]|^[\t\r]/.test(s)) && !/^-\d+(?:\.\d+)?$/.test(s)) {
    s = "'" + s;
  }
  if (/[",\n]/.test(s)) {
    return '"' + s.replace(/"/g, '""') + '"';
  }
  return s;
}

export function serializeTableMatrixToCsv(headers = [], rows = []) {
  const lines = [];
  if (Array.isArray(headers) && headers.length > 0) {
    lines.push(headers.map(escapeCsvCell).join(','));
  }
  for (const r of (Array.isArray(rows) ? rows : [])) {
    lines.push((Array.isArray(r) ? r : []).map(escapeCsvCell).join(','));
  }
  return lines.join('\r\n');
}

export function serializeTableMatrixToMarkdown(headers = [], rows = []) {
  const cols = Math.max(
    Array.isArray(headers) ? headers.length : 0,
    ...(Array.isArray(rows) ? rows.map(r => (Array.isArray(r) ? r.length : 0)) : []),
    0
  );
  if (cols === 0) return '';
  const cleanCell = v => String(v == null ? '' : v).replace(/\r?\n/g, '<br>').replace(/\|/g, '\\|').trim();
  const pad = arr => {
    const out = [];
    for (let i = 0; i < cols; i++) out.push(cleanCell(arr && arr[i] !== undefined ? arr[i] : ''));
    return '| ' + out.join(' | ') + ' |';
  };
  const sep = '| ' + new Array(cols).fill('---').join(' | ') + ' |';
  return [pad(headers), sep, ...(Array.isArray(rows) ? rows : []).map(pad)].join('\n');
}

export function extractTableMatrixFromEl(tableEl) {
  if (!tableEl || typeof tableEl.querySelectorAll !== 'function') {
    return { headers: [], rows: [] };
  }
  const readCells = tr => Array.from(tr.children || [])
    .filter(c => c.tagName === 'TH' || c.tagName === 'TD')
    .map(c => String(c.textContent || '').trim());
  const headTr = tableEl.querySelector('thead tr');
  const bodyTrs = Array.from(tableEl.querySelectorAll('tbody tr'));
  if (headTr) {
    return { headers: readCells(headTr), rows: bodyTrs.map(readCells) };
  }
  const allTrs = Array.from(tableEl.querySelectorAll('tr'));
  if (allTrs.length === 0) return { headers: [], rows: [] };
  return { headers: readCells(allTrs[0]), rows: allTrs.slice(1).map(readCells) };
}

// --- Federation M3.5 One-Time action_hash Approval Ticket Cards ---

export function formatFedApprovalCountdown(expiresAtMs, nowMs = Date.now()) {
  const exp = Number(expiresAtMs || 0);
  if (!exp) return { text: '', expired: false, urgent: false };
  const remSec = Math.ceil((exp - nowMs) / 1000);
  if (remSec <= 0) return { text: '已过期', expired: true, urgent: true };
  return { text: formatMMSS(remSec), expired: false, urgent: remSec <= 30 };
}

export function mapFedApprovalDecideError(err) {
  const status = Number((err && err.status) || 0);
  const data = (err && err.data) || {};
  const code = String(data.code || data.error_code || (err && err.code) || '').trim();
  if (code === 'ui_nonce_expired') {
    return {
      isLoopbackBlocked: false,
      needsReload: true,
      message: '当前页面安全凭证已过期，请刷新页面后重试。'
    };
  }
  if (status === 403 && (code === 'forbidden_loopback_token' || !code)) {
    return {
      isLoopbackBlocked: true,
      message: '安全策略禁止普通本地令牌自审批，请在手机 App 或已提权桌面会话中批复。'
    };
  }
  if (code === 'action_hash_mismatch' || code === 'hash_mismatch') {
    return {
      isLoopbackBlocked: false,
      message: '审批指纹与待执行命令不一致，已拒绝签发票据。'
    };
  }
  if (code === 'turn_inactive') {
    return {
      isLoopbackBlocked: false,
      message: '该跨机受控回合已结束或已被接管，审批单已失效。'
    };
  }
  if (status === 409) {
    return {
      isLoopbackBlocked: false,
      message: String(data.message || data.error || '审批状态已发生变化，请刷新后确认。')
    };
  }
  if (status === 404 || code === 'expired' || code === 'not_found') {
    return {
      isLoopbackBlocked: false,
      message: '该跨机审批单已过期或已处理完毕。'
    };
  }
  return {
    isLoopbackBlocked: false,
    message: String(data.message || data.error || (err && err.message) || '审批提交失败，请稍后重试')
  };
}

export function renderFedApprovalsHtml(approvals = [], {
  decidingIds = null,
  feedbackById = null,
  expandedCmdIds = null,
  nowMs = Date.now(),
  isRemoteWeb = false
} = {}) {
  const list = Array.isArray(approvals) ? approvals : [];
  const deciding = decidingIds instanceof Set ? decidingIds : new Set();
  const feedback = feedbackById instanceof Map ? feedbackById : new Map();
  const expandedCmds = expandedCmdIds instanceof Set ? expandedCmdIds : new Set();
  const seenIds = new Set();
  const combined = list.slice();
  // Retain recently approved 120s one-time ticket notices even after server removes the pending approval ID.
  for (const [fid, fb] of feedback.entries()) {
    if (!fb || fb.kind !== 'approved') continue;
    if (fb.expiresAtMs && nowMs >= fb.expiresAtMs) continue;
    if (!combined.some(a => a && String(a.approval_id) === String(fid))) {
      combined.push({
        approval_id: fid,
        from_host_handle: fb.fromHostHandle || '',
        req_id: fb.reqId || '',
        action_hash: fb.actionHash || '',
        command_preview: fb.commandPreview || '',
        expires_at_ms: fb.expiresAtMs || 0
      });
    }
  }
  if (combined.length === 0) return '';

  const cards = [];
  for (const ap of combined) {
    if (!ap || !ap.approval_id) continue;
    const id = String(ap.approval_id);
    if (seenIds.has(id)) continue;
    seenIds.add(id);
    const fb = feedback.get(id) || null;
    const cd = formatFedApprovalCountdown(ap.expires_at_ms, nowMs);
    if (cd.expired && (!fb || fb.kind !== 'approved')) continue;

    const fromHost = ap.from_host_handle ? ('@' + ap.from_host_handle) : '远端主机';
    const hashFull = String(ap.action_hash || '');
    const hashShort = hashFull.slice(0, 8);
    const cmdText = String(ap.command_preview || '');
    const isCmdLong = cmdText.split('\n').length > 4 || cmdText.length > 220;
    const isCmdExp = expandedCmds.has(id);
    const isBusy = deciding.has(id);
    const disableBtns = isBusy || cd.expired;

    let footHtml = '';
    if (fb && fb.kind === 'approved') {
      footHtml = '<div class="fed-ap-status approved" role="status">'
        + W3_SVG_DOCTOR_PASS
        + '<span>' + escapeHtml(fb.message || '已签发一次性票据（120s 有效），等待远端重试完全一致命令') + '</span>'
        + '</div>';
    } else if (fb && fb.kind === 'denied') {
      footHtml = '<div class="fed-ap-status denied" role="status">'
        + W3_SVG_DOCTOR_FAIL
        + '<span>' + escapeHtml(fb.message || '已拒绝本次跨机命令执行') + '</span>'
        + '</div>';
    } else if (isRemoteWeb) {
      footHtml = '<div class="fed-ap-hint info" role="note">'
        + W3_SVG_DOCTOR_SHIELD
        + '<span>公网网页仅支持只读查看，请在手机 App 或本机桌面端批复。</span>'
        + '</div>';
    } else {
      const hintHtml = (fb && fb.message)
        ? '<div class="fed-ap-hint ' + (fb.isLoopbackBlocked ? 'info' : 'warn') + '" role="alert">'
          + W3_SVG_DOCTOR_WARN + '<span>' + escapeHtml(fb.message) + '</span></div>'
        : '';
      footHtml = hintHtml
        + '<div class="fed-ap-actions">'
        + '<button type="button" class="fed-ap-btn deny" data-fed-ap-act="deny" data-approval-id="' + escapeHtml(id)
        + '" data-action-hash="' + escapeHtml(hashFull) + '"' + (disableBtns ? ' disabled' : '') + '>拒绝</button>'
        + '<button type="button" class="fed-ap-btn approve" data-fed-ap-act="approve" data-approval-id="' + escapeHtml(id)
        + '" data-action-hash="' + escapeHtml(hashFull) + '"' + (disableBtns ? ' disabled' : '') + '>'
        + (isBusy ? '提交中…' : '批准此单次执行') + '</button>'
        + '</div>';
    }

    cards.push(
      '<div class="fed-approval-card" data-approval-id="' + escapeHtml(id) + '">'
      + '<div class="fed-ap-head">'
      + '<span class="fed-ap-title">' + W3_SVG_DOCTOR_SHIELD + '<span>跨机高危命令单次预批</span></span>'
      + (cd.text && (!fb || fb.kind !== 'approved')
        ? '<span class="fed-ap-cd tabular' + (cd.urgent ? ' urgent' : '') + '" data-fed-ap-exp="' + escapeHtml(String(ap.expires_at_ms || 0)) + '">剩余 ' + escapeHtml(cd.text) + '</span>'
        : '')
      + '</div>'
      + '<div class="fed-ap-meta">'
      + '<span class="fed-ap-meta-chip">' + escapeHtml('来源 ' + fromHost) + '</span>'
      + (ap.req_id ? '<span class="fed-ap-meta-chip mono">' + escapeHtml(ap.req_id) + '</span>' : '')
      + (hashShort ? '<span class="fed-ap-meta-chip mono" title="' + escapeHtml('操作指纹: ' + hashFull) + '">#' + escapeHtml(hashShort) + '</span>' : '')
      + '</div>'
      + '<pre class="fed-ap-cmd' + (isCmdExp ? ' expanded' : '') + '"><code>' + escapeHtml(cmdText) + '</code></pre>'
      + (isCmdLong
        ? '<button type="button" class="mini-btn fed-ap-cmd-toggle" data-fed-ap-act="toggle-cmd" data-approval-id="' + escapeHtml(id) + '">'
          + (isCmdExp ? '收起命令 ▴' : '展开完整命令 ▾') + '</button>'
        : '')
      + footHtml
      + '</div>'
    );
  }
  return cards.length > 0 ? '<div class="fed-approvals-strip">' + cards.join('') + '</div>' : '';
}
