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
// W3-C: Controlled Multi-Model Roundtable ("Single Room, Multi-Voice") UI
// ============================================================================

export const ROUNDTABLE_MIN_SEATS = 2;
export const ROUNDTABLE_MAX_SEATS = 5;
export const ROUNDTABLE_REMOTE_WEB_MAX_SEATS = 2;
export const ROUNDTABLE_MIN_ROUNDS = 1;
export const ROUNDTABLE_MAX_ROUNDS = 3;
export const ROUNDTABLE_REMOTE_WEB_MAX_ROUNDS = 1;
export const ROUNDTABLE_DEFAULT_ROUNDS = 2;

export function validateRoundtableDraft({
  topic = '',
  selectors = [],
  maxRounds = ROUNDTABLE_DEFAULT_ROUNDS,
  mode = 'review',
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
  return {
    ok: true,
    payload: {
      topic: cleanTopic,
      selectors: dedup,
      mode: cleanMode,
      max_rounds: rounds,
      auto_advance: false,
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

export function formatRoundtableCountdown(deadlineMs, nowMs = Date.now()) {
  const dl = Number(deadlineMs || 0);
  if (!dl) return '';
  const remSec = Math.max(0, Math.ceil((dl - nowMs) / 1000));
  return formatMMSS(remSec);
}

export function renderRoundtableSeatBarHtml(rt, nowMs = Date.now()) {
  if (!rt || !rt.roundtable_id) return '';
  const seats = Array.isArray(rt.seats) ? rt.seats : [];
  const status = String(rt.status || 'RUNNING').toUpperCase();
  const curRound = Number(rt.current_round || 1);
  const maxRounds = Number(rt.max_rounds || ROUNDTABLE_DEFAULT_ROUNDS);
  const hasReplied = seats.some(s => s && s.state === 'replied');

  const seatPillsHtml = seats.map(s => {
    const slot = normalizeMorandiSlot(s.color_slot);
    const st = String(s.state || 'pending').toLowerCase();
    const label = s.alias ? ('@' + s.alias) : (s.role_badge || s.short_code || s.seat_id);
    const hostSuffix = s.host_handle ? ('@' + s.host_handle) : '';
    let stateMark = '<span class="rt-seat-dot pending" aria-hidden="true"></span>';
    let stateTip = '等待中';
    if (st === 'thinking') {
      stateMark = '<span class="rt-seat-dot thinking" aria-hidden="true"></span>';
      stateTip = '思考中';
    } else if (st === 'replied') {
      stateMark = '<span class="rt-seat-mark replied" aria-hidden="true">✓</span>';
      stateTip = '已回复';
    } else if (st === 'timed_out') {
      stateMark = '<span class="rt-seat-mark timed_out" aria-hidden="true">–</span>';
      stateTip = '本轮超时（不阻塞其余席位）';
    } else if (st === 'stopped') {
      stateMark = '<span class="rt-seat-mark stopped" aria-hidden="true">■</span>';
      stateTip = '已急停';
    }
    const tipParts = [
      label + hostSuffix,
      s.role_badge && s.alias ? ('角色：' + s.role_badge) : '',
      s.short_code ? ('短码：' + s.short_code) : '',
      s.provider ? ('引擎：' + s.provider) : '',
      '状态：' + stateTip,
      s.reply_count ? ('已发言 ' + s.reply_count + ' 次') : ''
    ].filter(Boolean).join(' · ');
    return '<button type="button" class="rt-seat-pill role-color-' + slot + ' state-' + escapeHtml(st)
      + '" data-rt-act="mention-seat" data-seat-id="' + escapeHtml(s.seat_id || '')
      + '" data-seat-alias="' + escapeHtml(s.alias || s.short_code || '')
      + '" title="' + escapeHtml(tipParts) + '">'
      + stateMark
      + '<span class="rt-seat-name">' + escapeHtml(label) + '</span>'
      + (hostSuffix ? '<span class="rt-seat-host mono">' + escapeHtml(hostSuffix) + '</span>' : '')
      + '</button>';
  }).join('');

  let roundPillLabel = '第 ' + curRound + '/' + maxRounds + ' 轮';
  let roundPillCls = 'running';
  if (status === 'CONVERGING') {
    roundPillLabel = '收敛中…';
    roundPillCls = 'converging';
  } else if (status === 'DONE') {
    roundPillLabel = '已收敛 · ' + curRound + '/' + maxRounds + ' 轮';
    roundPillCls = 'done';
  } else if (status === 'STOPPED') {
    roundPillLabel = '已急停';
    roundPillCls = 'stopped';
  } else if (status === 'TIMED_OUT') {
    roundPillLabel = '已超时';
    roundPillCls = 'timed_out';
  }

  const canNext = status === 'RUNNING' && curRound < maxRounds;
  const canConverge = hasReplied && status !== 'CONVERGING' && status !== 'DONE';
  const canStop = status === 'RUNNING';

  return '<div class="rt-seatbar-inner" data-rt-id="' + escapeHtml(rt.roundtable_id) + '">'
    + '<div class="rt-seatbar-left">'
    + '<span class="rt-seatbar-ico" title="多模型协同圆桌">' + W3_SVG_ROUNDTABLE + '</span>'
    + '<div class="rt-seats-scroll" role="list" aria-label="圆桌席位">' + seatPillsHtml + '</div>'
    + '</div>'
    + '<div class="rt-seatbar-controls">'
    + '<span class="rt-round-pill state-' + roundPillCls + ' tabular">' + escapeHtml(roundPillLabel) + '</span>'
    + (canNext
      ? '<button type="button" class="rt-ctrl-btn next" data-rt-act="next" title="进入下一轮互评">下一轮</button>'
      : '')
    + (canConverge
      ? '<button type="button" class="rt-ctrl-btn converge" data-rt-act="converge" title="汇总共识与分歧">总结共识</button>'
      : '')
    + (canStop
      ? '<button type="button" class="rt-stop-btn" data-rt-act="stop" title="立即暂停全员并清理待发排队消息">'
        + W3_SVG_ROUNDTABLE_STOP + '<span>暂停全员</span></button>'
      : '')
    + '<button type="button" class="rt-ctrl-btn close" data-rt-act="exit" title="退出圆桌视图返回普通会话">退出</button>'
    + '</div>'
    + '</div>';
}

export function renderRoundtableSpeakingBarHtml(rt, nowMs = Date.now()) {
  if (!rt || String(rt.status || '').toUpperCase() !== 'RUNNING') return '';
  const seats = Array.isArray(rt.seats) ? rt.seats : [];
  const activeSeats = seats.filter(s => s && (s.state === 'thinking' || s.state === 'pending'));
  if (activeSeats.length === 0) return '';

  const parts = seats.map(s => {
    const name = s.alias ? ('@' + s.alias) : (s.role_badge || s.short_code || s.seat_id);
    if (s.state === 'thinking') return name + ' 思考中';
    if (s.state === 'pending') return name + ' 排队中';
    if (s.state === 'replied') return name + ' 已回复';
    if (s.state === 'timed_out') return name + ' 已超时';
    return name + ' 已停止';
  });
  const cd = formatRoundtableCountdown(rt.round_deadline_ms, nowMs);
  const roundInfo = '第 ' + Number(rt.current_round || 1) + '/' + Number(rt.max_rounds || ROUNDTABLE_DEFAULT_ROUNDS) + ' 轮'
    + (cd ? (' · 剩余 ' + cd) : '');

  return '<div class="rt-speaking-inner">'
    + '<span class="rt-speaking-dot" aria-hidden="true"></span>'
    + '<span class="rt-speaking-text">' + escapeHtml(parts.join(' · ')) + '</span>'
    + '<span class="rt-speaking-meta tabular" data-rt-deadline="' + escapeHtml(String(rt.round_deadline_ms || 0)) + '">（' + escapeHtml(roundInfo) + '）</span>'
    + '<button type="button" class="rt-stop-btn compact" data-rt-act="stop">' + W3_SVG_ROUNDTABLE_STOP + '<span>暂停全员</span></button>'
    + '</div>';
}

export function renderRoundtableSummaryCardHtml(rt) {
  if (!rt || !rt.summary_card || typeof rt.summary_card !== 'object') return '';
  const card = rt.summary_card;
  const consensus = Array.isArray(card.consensus) ? card.consensus.filter(Boolean) : [];
  const divergences = Array.isArray(card.divergences) ? card.divergences.filter(Boolean) : [];
  const decisions = Array.isArray(card.decisions_needed) ? card.decisions_needed.filter(Boolean) : [];
  const nextAct = String(card.recommended_next_action || '').trim();
  const isRuleFallback = String(card.generated_by || '') === 'rule_fallback';
  const curRound = Number(rt.current_round || 1);
  const maxRounds = Number(rt.max_rounds || ROUNDTABLE_DEFAULT_ROUNDS);
  const seatCnt = Array.isArray(rt.seats) ? rt.seats.length : 0;
  const canNext = String(rt.status || '').toUpperCase() === 'RUNNING' && curRound < maxRounds;

  let bodyHtml = '';
  if (consensus.length > 0) {
    bodyHtml += '<div class="rt-sum-section">'
      + '<div class="rt-sum-sec-title consensus">已达成共识</div>'
      + '<ul class="rt-sum-list">' + consensus.map(x => '<li>' + escapeHtml(String(x)) + '</li>').join('') + '</ul>'
      + '</div>';
  }
  if (divergences.length > 0) {
    bodyHtml += '<div class="rt-sum-section">'
      + '<div class="rt-sum-sec-title divergence">待决策分歧</div>'
      + '<div class="rt-div-list">' + divergences.map(d => {
        const positions = Array.isArray(d.positions) ? d.positions : [];
        const posHtml = positions.map(p => {
          const slot = normalizeMorandiSlot(p.color_slot);
          return '<div class="rt-div-pos">'
            + '<span class="rt-div-seat role-color-' + slot + '">' + escapeHtml(String(p.seat || '')) + '</span>'
            + '<span class="rt-div-stance">' + escapeHtml(String(p.stance || '')) + '</span>'
            + '</div>';
        }).join('');
        return '<div class="rt-div-item">'
          + '<div class="rt-div-point">' + escapeHtml(String(d.point || '')) + '</div>'
          + posHtml
          + '</div>';
      }).join('') + '</div>'
      + '</div>';
  }
  if (decisions.length > 0 || nextAct) {
    bodyHtml += '<div class="rt-sum-section">'
      + '<div class="rt-sum-sec-title decision">待决策事项</div>'
      + (decisions.length > 0
        ? '<ol class="rt-sum-ol">' + decisions.map(d => '<li>' + escapeHtml(String(d)) + '</li>').join('') + '</ol>'
        : '')
      + (nextAct
        ? '<div class="rt-next-action"><strong>建议行动：</strong>' + escapeHtml(nextAct) + '</div>'
        : '')
      + '</div>';
  }

  return '<div class="rt-summary-card" data-rt-id="' + escapeHtml(rt.roundtable_id || '') + '">'
    + '<div class="rt-summary-head">'
    + '<span class="rt-summary-title">' + W3_SVG_ROUNDTABLE
    + '<span>圆桌讨论已收敛（共 ' + curRound + ' 轮 · ' + seatCnt + ' 位参与）</span></span>'
    + (isRuleFallback ? '<span class="rt-fallback-tag">规则要点提取</span>' : '')
    + '</div>'
    + '<div class="rt-summary-body">' + bodyHtml + '</div>'
    + '<div class="rt-summary-foot">'
    + (canNext
      ? '<button type="button" class="btn-secondary rt-foot-btn" data-rt-act="next">进入下一轮（第 ' + (curRound + 1) + ' 轮）</button>'
      : '')
    + '<button type="button" class="btn-primary rt-foot-btn" data-rt-act="adopt-summary">采纳共识并填入输入框</button>'
    + '</div>'
    + '</div>';
}

export function buildRoundtableAdoptDraft(rt) {
  if (!rt || !rt.summary_card) return '';
  const card = rt.summary_card;
  const lines = [];
  if (rt.topic) lines.push('【圆桌共识结论】' + String(rt.topic).trim());
  const consensus = Array.isArray(card.consensus) ? card.consensus.filter(Boolean) : [];
  if (consensus.length > 0) {
    lines.push('已达成共识：');
    consensus.forEach((c, idx) => lines.push((idx + 1) + '. ' + String(c).trim()));
  }
  const nextAct = String(card.recommended_next_action || '').trim();
  if (nextAct) {
    lines.push('下一步行动：' + nextAct);
  }
  return lines.join('\n').trim();
}

export function renderRoundtableMessagesHtml(rt, { isDark = false } = {}) {
  if (!rt || !rt.roundtable_id) return '';
  const modeLabel = rt.mode === 'brainstorm' ? '头脑风暴' : '只读评审';
  const msgs = Array.isArray(rt.messages) ? rt.messages : [];
  let html = '<div class="chat-messages-inner rt-stream-wrap">'
    + '<div class="rt-topic-card">'
    + '<div class="rt-topic-meta">'
    + '<span class="rt-mode-tag">' + escapeHtml(modeLabel) + '</span>'
    + '<span class="rt-id-tag mono">' + escapeHtml(rt.roundtable_id) + '</span>'
    + (rt.created_at_ms ? '<span class="rt-time-tag">' + escapeHtml(formatRelativeTime(new Date(rt.created_at_ms).toISOString())) + '</span>' : '')
    + '</div>'
    + '<div class="rt-topic-text">' + escapeHtml(rt.topic || '') + '</div>'
    + '</div>';

  for (const m of msgs) {
    if (!m) continue;
    const kind = String(m.kind || 'opinion').toLowerCase();
    if (kind === 'topic') continue;
    if (kind === 'summary') {
      if (rt.summary_card) continue;
      html += '<div class="rt-system-pill">' + escapeHtml(m.content || '') + '</div>';
      continue;
    }
    if (kind === 'system') {
      html += '<div class="rt-system-pill">' + escapeHtml(m.content || '') + '</div>';
      continue;
    }
    const slot = normalizeMorandiSlot(m.color_slot);
    const speaker = m.alias ? ('@' + m.alias) : (m.role_badge || m.seat_id || '席位');
    const roleChip = (m.role_badge && m.alias && m.role_badge !== m.alias)
      ? '<span class="rt-voice-role">' + escapeHtml(m.role_badge) + '</span>'
      : '';
    const roundTag = Number(m.round || 0) > 0 ? ('R' + Number(m.round)) : '';
    const rebuttalTag = kind === 'rebuttal' ? '<span class="rt-rebuttal-tag">互评</span>' : '';
    const timeStr = m.created_at_ms ? formatRelativeTime(new Date(m.created_at_ms).toISOString()) : '';
    html += '<article class="rt-voice-card role-color-' + slot + '" data-rt-msg-id="' + escapeHtml(m.msg_id || '') + '">'
      + '<div class="rt-voice-head">'
      + '<span class="rt-voice-badge role-color-' + slot + '">' + escapeHtml(speaker) + '</span>'
      + roleChip
      + (roundTag ? '<span class="rt-voice-round tabular">' + escapeHtml(roundTag) + '</span>' : '')
      + rebuttalTag
      + (timeStr ? '<span class="rt-voice-time">' + escapeHtml(timeStr) + '</span>' : '')
      + '</div>'
      + '<div class="rt-voice-body md-body">' + renderMarkdown(m.content || '', { isDark }) + '</div>'
      + '</article>';
  }

  if (rt.summary_card) {
    html += renderRoundtableSummaryCardHtml(rt);
  }
  html += '</div>';
  return html;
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
