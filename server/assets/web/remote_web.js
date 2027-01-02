// Pure, zero-dependency helper module for iFlyTerm Remote Web (Relay QR Login M3).
// Strictly aligned with remote_web_qr_login_arch.md v2.0 (§4.3-4.5) and
// remote_web_qr_login_ui_design.md v1.0 (§0 C2, §1, §3).
// Runs in both Browser and Node.js ESM without DOM requirements.

export const REMOTE_WEB_CSRF_COOKIE = '__Host-ift_web_csrf';
export const REMOTE_WEB_CSRF_HEADER = 'X-IFlyTerm-CSRF';
export const REMOTE_WEB_SESSION_ENDPOINT = '/_web/api/session';
export const REMOTE_WEB_LOGOUT_ENDPOINT = '/_web/api/logout';
export const REMOTE_WEB_LOGIN_LOGGED_OUT_URL = '/_web/login?reason=logged_out';
export const REMOTE_WEB_LOGIN_EXPIRED_URL = '/_web/login?reason=expired';
export const REMOTE_WEB_USER_ACTIVE_WINDOW_MS = 60_000;

export const REMOTE_WEB_RESTRICTED_HINT = '仅限本机或手机 App 操作';
export const REMOTE_WEB_RESTRICTED_MESSAGE =
  '为保护目标主机安全，公网中转网页暂不支持此项高敏感操作（如跨机提权/语音配置/启动桌面应用），请在手机 App 或本机操作。';

// Clean 24x24 vector SVG icons (zero raw emojis)
export const REMOTE_WEB_SVG_ICONS = Object.freeze({
  cloud:
    '<svg viewBox="0 0 24 24" width="13" height="13" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M17.5 19H7a4 4 0 0 1-.5-7.97A5.5 5.5 0 0 1 17.2 9.5 3.8 3.8 0 0 1 17.5 19Z"/></svg>',
  tempLock:
    '<svg viewBox="0 0 24 24" width="13" height="13" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="4" y="11" width="16" height="9" rx="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/></svg>',
  offlineWarn:
    '<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10.29 3.86 1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0Z"/><path d="M12 9v4"/><path d="M12 17h.01"/></svg>',
  expiredLock:
    '<svg viewBox="0 0 24 24" width="28" height="28" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="4" y="11" width="16" height="9" rx="2.5"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/><path d="M12 15v2"/></svg>'
});

const WRITE_METHODS = new Set(['POST', 'PUT', 'DELETE', 'PATCH']);

// Hard-blocked route prefixes mirrored 1:1 from server/cmd/tailterm-relay/web_proxy.go (§4.4)
const BLOCKED_PREFIXES = Object.freeze([
  '/_iflyterm',
  '/api/agy/hook',
  '/api/agy/internal',
  '/api/agy/auto-retry/config',
  '/api/fs/complete',
  '/api/local',
  '/api/voice/config',
  '/api/voice/habits',
  '/api/voice/profile',
  '/api/voice/rules',
  '/api/voice/agent-profiles',
  '/api/voice/memory/export',
  '/api/voice/memory/import',
  '/api/diag',
  '/api/astudio/launch',
  '/api/astudio/auth/bearer',
  '/api/astudio/select-device',
  '/api/astudio/logout',
  '/api/server/upgrade',
  '/api/sessions/open-terminal',
  '/api/fed/hosts/alias',
  '/api/fed/hosts/revoke',
  '/api/fed/lockdown',
  '/api/fed/send'
]);

function hasPathSegmentPrefix(cleanPath, prefix) {
  return cleanPath === prefix || cleanPath.startsWith(prefix + '/');
}

function defaultEscapeHtml(str) {
  return String(str == null ? '' : str)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

/**
 * Extracts a named cookie value from a raw document.cookie string.
 */
export function readCookieValue(cookieStr, name) {
  if (!cookieStr || !name) return '';
  const parts = String(cookieStr).split(';');
  for (let i = 0; i < parts.length; i++) {
    const item = parts[i].trim();
    if (!item) continue;
    const eq = item.indexOf('=');
    if (eq <= 0) continue;
    const key = item.slice(0, eq).trim();
    if (key !== name) continue;
    const rawVal = item.slice(eq + 1).trim();
    try {
      return decodeURIComponent(rawVal);
    } catch {
      return rawVal;
    }
  }
  return '';
}

export function readRemoteWebCsrfToken(cookieStr) {
  const src = cookieStr !== undefined
    ? cookieStr
    : (typeof document !== 'undefined' && document && typeof document.cookie === 'string' ? document.cookie : '');
  return readCookieValue(src, REMOTE_WEB_CSRF_COOKIE);
}

export function isWriteHttpMethod(method) {
  return WRITE_METHODS.has(String(method || 'GET').trim().toUpperCase());
}

/**
 * Returns a new headers object with X-IFlyTerm-CSRF injected for write methods
 * whenever the __Host-ift_web_csrf cookie is present.
 */
export function injectRemoteWebCsrfHeaders(headers = {}, method = 'GET', cookieStr) {
  const out = {};
  if (headers && typeof headers === 'object') {
    for (const [k, v] of Object.entries(headers)) {
      if (v !== undefined) out[k] = v;
    }
  }
  if (!isWriteHttpMethod(method)) return out;
  const tok = readRemoteWebCsrfToken(cookieStr);
  if (!tok) return out;
  const hasExisting = Object.keys(out).some(k => k.toLowerCase() === REMOTE_WEB_CSRF_HEADER.toLowerCase());
  if (!hasExisting) {
    out[REMOTE_WEB_CSRF_HEADER] = tok;
  }
  return out;
}

/**
 * Normalizes GET /_web/api/session payload (compatible with mode "temp" | "trust" | "trusted"
 * and session_cookie_only). Returns null for local direct mode ({ ok: true, remote: false, mode: "local" })
 * or any payload that is not an explicit active remote web session.
 */
export function normalizeRemoteWebSession(raw) {
  if (!raw || typeof raw !== 'object' || raw.ok !== true) return null;
  if (raw.remote === false) return null;
  const rawMode = String(raw.mode || '').trim().toLowerCase();
  if (rawMode === 'local') return null;
  const isKnownRemoteMode = rawMode === 'temp' || rawMode === 'trust' || rawMode === 'trusted';
  const hasSessionCookieFlag = typeof raw.session_cookie_only === 'boolean';
  if (raw.remote !== true && !isKnownRemoteMode) return null;
  if (raw.remote === true && !isKnownRemoteMode && !hasSessionCookieFlag) return null;
  const isTemp = hasSessionCookieFlag
    ? raw.session_cookie_only
    : (rawMode === 'temp');
  const expiresAtSec = Number(raw.expires_at || 0);
  const idleTimeoutSec = Number(raw.idle_timeout_sec || 0);
  return {
    webSessionId: String(raw.web_session_id || ''),
    nodeId: String(raw.node_id || ''),
    pcName: String(raw.pc_name || '').trim() || '目标电脑',
    mode: isTemp ? 'temp' : 'trusted',
    isTemp,
    sessionCookieOnly: isTemp,
    expiresAt: Number.isFinite(expiresAtSec) && expiresAtSec > 0 ? expiresAtSec : 0,
    idleTimeoutSec: Number.isFinite(idleTimeoutSec) && idleTimeoutSec > 0 ? idleTimeoutSec : (isTemp ? 1800 : 7200),
    gatewayHost: String(raw.gateway_host || '').trim() || (typeof location !== 'undefined' && location ? location.host : ''),
    tunnelConnected: Boolean(raw.tunnel_connected)
  };
}

/**
 * Normalizes a request URL or path string to a clean lowercase pathname.
 */
export function extractPathname(urlOrPath) {
  const raw = String(urlOrPath || '').trim();
  if (!raw) return '/';
  let p = raw;
  if (/^https?:\/\//i.test(p)) {
    try {
      p = new URL(p).pathname || '/';
    } catch {
      const idx = p.indexOf('/', 8);
      p = idx >= 0 ? p.slice(idx) : '/';
    }
  }
  const qIdx = p.indexOf('?');
  if (qIdx >= 0) p = p.slice(0, qIdx);
  const hIdx = p.indexOf('#');
  if (hIdx >= 0) p = p.slice(0, hIdx);
  if (!p.startsWith('/')) p = '/' + p;
  // Collapse duplicate slashes and trailing slash (except root)
  p = p.replace(/\/{2,}/g, '/');
  if (p.length > 1 && p.endsWith('/')) p = p.slice(0, -1);
  return p.toLowerCase();
}

/**
 * Returns true if the URL/path + HTTP method falls under the §4.4 restricted remote web policy.
 */
export function isRemoteWebRestrictedRoute(urlOrPath, method = 'GET') {
  const p = extractPathname(urlOrPath);
  const m = String(method || 'GET').trim().toUpperCase();
  for (let i = 0; i < BLOCKED_PREFIXES.length; i++) {
    if (hasPathSegmentPrefix(p, BLOCKED_PREFIXES[i])) return true;
  }
  if (p.startsWith('/api/voice/import-')) return true;
  if (p.startsWith('/api/fed/turns/') && p.endsWith('/takeover')) return true;
  if (p.startsWith('/api/fed/reqs/') && p.endsWith('/cancel')) return true;
  if (hasPathSegmentPrefix(p, '/api/fed') && m !== 'GET' && m !== 'HEAD') return true;
  if (hasPathSegmentPrefix(p, '/api/server/update-channel') && m !== 'GET' && m !== 'HEAD') return true;
  return false;
}

export function formatRemoteRemaining(expiresAtSec, nowMs = Date.now()) {
  const exp = Number(expiresAtSec || 0);
  if (!Number.isFinite(exp) || exp <= 0) return '有效中';
  const remSec = Math.floor((exp * 1000 - nowMs) / 1000);
  if (remSec <= 0) return '已过期';
  if (remSec < 60) return '<1m';
  const totalMin = Math.floor(remSec / 60);
  const days = Math.floor(totalMin / 1440);
  const hours = Math.floor((totalMin % 1440) / 60);
  const mins = totalMin % 60;
  if (days > 0) {
    return hours > 0 ? `${days}d ${hours}h` : `${days}d`;
  }
  if (hours > 0) {
    return mins > 0 ? `${hours}h ${mins}m` : `${hours}h`;
  }
  return `${mins}m`;
}

export function formatIdleTimeoutRule(idleTimeoutSec, isTemp) {
  const sec = Number(idleTimeoutSec || 0) || (isTemp ? 1800 : 7200);
  const mins = Math.max(1, Math.round(sec / 60));
  if (mins >= 60 && mins % 60 === 0) {
    return `无操作 ${mins / 60} 小时自动登出`;
  }
  return `无操作 ${mins} 分钟自动登出`;
}

export function buildRemoteWebBadgeModel(session, nowMs = Date.now()) {
  if (!session) return null;
  const isTemp = Boolean(session.isTemp);
  const remainingText = formatRemoteRemaining(session.expiresAt, nowMs);
  const idleRuleText = formatIdleTimeoutRule(session.idleTimeoutSec, isTemp);
  const label = isTemp ? '临时网页' : '中转网页';
  const modeDesc = isTemp ? '临时公用电脑模式' : '信任个人电脑模式';
  const title = `${modeDesc} · 目标 ${session.pcName} · 剩余 ${remainingText} · ${idleRuleText}`;
  return {
    isTemp,
    variant: isTemp ? 'temp' : 'trusted',
    label,
    iconSvg: isTemp ? REMOTE_WEB_SVG_ICONS.tempLock : REMOTE_WEB_SVG_ICONS.cloud,
    remainingText,
    idleRuleText,
    title
  };
}

export function buildRemoteWebOfflineBannerText(session) {
  const name = (session && session.pcName) ? session.pcName : '目标电脑';
  return `目标电脑「${name}」暂时离线或正在重连（登录态已保留，不会退出）`;
}

export function buildRemoteWebPopoverHtml(session, escapeHtmlFn = defaultEscapeHtml, nowMs = Date.now()) {
  const model = buildRemoteWebBadgeModel(session, nowMs);
  if (!model) return '';
  const esc = typeof escapeHtmlFn === 'function' ? escapeHtmlFn : defaultEscapeHtml;
  const pillCls = model.isTemp ? 'remote-web-pill temp' : 'remote-web-pill trusted';
  const gwHost = session.gatewayHost || '';
  return (
    '<div class="remote-web-popover">'
    + '<div class="remote-web-pop-head">'
      + '<span class="remote-web-pop-pc" title="' + esc(session.pcName) + '">' + esc(session.pcName) + '</span>'
      + '<span class="' + pillCls + '">' + model.iconSvg + '<span>' + esc(model.label) + '</span></span>'
    + '</div>'
    + '<div class="remote-web-pop-meta">'
      + (gwHost
        ? '<div class="remote-web-pop-row"><span class="remote-web-pop-k">中转网关</span><span class="remote-web-pop-v mono" title="' + esc(gwHost) + '">' + esc(gwHost) + '</span></div>'
        : '')
      + '<div class="remote-web-pop-row"><span class="remote-web-pop-k">剩余有效</span><span class="remote-web-pop-v tabular" data-rw-remaining="1">' + esc(model.remainingText) + '</span></div>'
      + '<div class="remote-web-pop-row"><span class="remote-web-pop-k">闲置保护</span><span class="remote-web-pop-v">' + esc(model.idleRuleText) + '</span></div>'
    + '</div>'
    + (model.isTemp
      ? '<div class="remote-web-pop-note">临时公用电脑模式：关闭浏览器后将自动清空登录状态</div>'
      : '')
    + '<button type="button" class="remote-web-logout-btn" data-pop="remote-web-logout">退出登录</button>'
    + '</div>'
  );
}

/**
 * Classifies an HTTP failure status when Remote Web mode is active.
 * Always returns `{ action: 'none', message: '' }` in local direct mode (0 intrusion).
 */
export function classifyRemoteWebHttpStatus({ status = 0, url = '', method = 'GET', isRemoteWeb = false } = {}) {
  if (!isRemoteWeb) return { action: 'none', message: '' };
  const p = extractPathname(url);
  if (p.startsWith('/_web/')) return { action: 'none', message: '' };
  const code = Number(status || 0);
  if (code === 401) {
    return { action: 'expired_401', message: '中转网页登录已失效' };
  }
  if (code === 503) {
    return { action: 'offline_503', message: '目标电脑暂时离线或正在重连（登录态已保留）' };
  }
  if ((code === 403 || code === 404) && isRemoteWebRestrictedRoute(url, method)) {
    return { action: 'restricted', message: REMOTE_WEB_RESTRICTED_MESSAGE };
  }
  return { action: 'none', message: '' };
}

/**
 * Decides whether background polling may issue a full GET /api/agy/conversations (without tabs_only=1).
 * In Remote Web mode, only foreground tabs with genuine user input within the last 60s may run full polls;
 * idle or hidden tabs MUST stick to tabs_only=1 so the relay gateway's idle auto-logout (30m/2h) is never bypassed.
 */
export function shouldAllowRemoteFullPoll(
  isRemote,
  isHidden,
  nowMs,
  lastUserInputAt,
  activeWindowMs = REMOTE_WEB_USER_ACTIVE_WINDOW_MS
) {
  if (!isRemote) return true;
  if (isHidden) return false;
  const now = Number(nowMs);
  const last = Number(lastUserInputAt);
  if (!Number.isFinite(now) || !Number.isFinite(last)) return false;
  return (now - last) < activeWindowMs;
}

/**
 * Returns true if a POST /_web/api/logout failure means the server-side session is already gone
 * (e.g. logged out in another tab or revoked from Android), so the browser should immediately
 * halt reconnects and redirect to /_web/login?reason=logged_out instead of trapping the user.
 */
export function isRemoteLogoutAlreadyEndedError(status, code = '') {
  const s = Number(status || 0);
  if (s === 401) return true;
  if (s === 403 && String(code || '').trim().toLowerCase() === 'csrf_failed') return true;
  return false;
}
