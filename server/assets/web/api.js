// HTTP & WebSocket API client for iFlyTerm Web Chat.
// All mutations (including sending prompts) use REST endpoints so errors/409 conflicts are surfaced cleanly.

import {
  REMOTE_WEB_SESSION_ENDPOINT,
  REMOTE_WEB_LOGOUT_ENDPOINT,
  injectRemoteWebCsrfHeaders,
  normalizeRemoteWebSession,
  classifyRemoteWebHttpStatus
} from './remote_web.js';

let _remoteWebMode = false;
let _remoteWebHooks = {
  onUnauthorized: null,
  onServiceUnavailable: null,
  onServiceRecovered: null,
  onRestricted: null
};

export function setRemoteWebApiState({
  active = false,
  onUnauthorized = null,
  onServiceUnavailable = null,
  onServiceRecovered = null,
  onRestricted = null
} = {}) {
  _remoteWebMode = Boolean(active);
  _remoteWebHooks = {
    onUnauthorized,
    onServiceUnavailable,
    onServiceRecovered,
    onRestricted
  };
}

export function isRemoteWebMode() {
  return _remoteWebMode;
}

export async function probeRemoteWebSession() {
  try {
    const res = await fetch(REMOTE_WEB_SESSION_ENDPOINT, {
      method: 'GET',
      credentials: 'same-origin',
      cache: 'no-store'
    });
    if (!res.ok) {
      return { status: res.status, session: null };
    }
    const data = await res.json().catch(() => null);
    const session = normalizeRemoteWebSession(data);
    return { status: res.status, session };
  } catch {
    return { status: 0, session: null };
  }
}

export async function logoutRemoteWebSession() {
  const res = await fetch(REMOTE_WEB_LOGOUT_ENDPOINT, {
    method: 'POST',
    credentials: 'same-origin',
    headers: injectRemoteWebCsrfHeaders({ 'Content-Type': 'application/json' }, 'POST'),
    body: '{}'
  });
  const text = await res.text().catch(() => '');
  let data = null;
  if (text) {
    try { data = JSON.parse(text); } catch { data = null; }
  }
  if (!res.ok) {
    const msg = (data && (data.error || data.message || data.code)) || text || ('HTTP ' + res.status);
    throw new ApiError(msg, res.status, data);
  }
  return data || { ok: true };
}

const VOICE_SERVICE_503_EXEMPT_CODES = new Set([
  'voice_llm_unavailable',
  'voice_stt_unavailable',
  'stt_unavailable',
  'stt_disabled',
  'voice_upstream_unavailable',
  'voice_model_unavailable',
  'tts_unavailable',
  'voice_busy'
]);

export function isVoiceService503Exempt(url, status, data) {
  if (status !== 503) return false;
  const code = String((data && (data.code || data.error_code)) || '').trim().toLowerCase();
  if (!code) return false;
  if (VOICE_SERVICE_503_EXEMPT_CODES.has(code)) return true;
  return String(url || '').startsWith('/api/voice/') && code === 'request_canceled';
}

function handleRemoteWebResponse(url, method, status, data = null) {
  if (!_remoteWebMode) return null;
  const isWebMeta = String(url || '').startsWith('/_web/');
  if (isWebMeta) return null;
  if (status >= 200 && status < 300) {
    _remoteWebHooks.onServiceRecovered && _remoteWebHooks.onServiceRecovered();
    return null;
  }
  if (isVoiceService503Exempt(url, status, data)) {
    return null;
  }
  const decision = classifyRemoteWebHttpStatus({ status, url, method, isRemoteWeb: true });
  if (decision.action === 'expired_401') {
    _remoteWebHooks.onUnauthorized && _remoteWebHooks.onUnauthorized({ status, url, method });
  } else if (decision.action === 'offline_503') {
    _remoteWebHooks.onServiceUnavailable && _remoteWebHooks.onServiceUnavailable({ status, url, method });
  } else if (decision.action === 'restricted') {
    _remoteWebHooks.onRestricted && _remoteWebHooks.onRestricted(decision.message, url);
    return decision.message;
  }
  return null;
}

function authHeaders(extra = {}) {
  return { ...extra };
}

export class ApiError extends Error {
  constructor(message, status, data = null) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.data = data;
    this.code = (data && data.code) || '';
  }
}

export const DEFAULT_REQUEST_TIMEOUT_MS = 30_000;

export function createRequestAbortHelper(extSignal, timeoutMs = DEFAULT_REQUEST_TIMEOUT_MS) {
  const ms = Number(timeoutMs);
  const useTimeout = Number.isFinite(ms) && ms > 0 && typeof AbortController !== 'undefined';
  if (!useTimeout) {
    return { signal: extSignal, isTimedOut: () => false, cleanup: () => {} };
  }
  const ac = new AbortController();
  let timedOut = false;
  let timer = null;
  let onExtAbort = null;
  if (extSignal) {
    if (extSignal.aborted) {
      ac.abort(extSignal.reason);
    } else {
      onExtAbort = () => ac.abort(extSignal.reason);
      extSignal.addEventListener('abort', onExtAbort, { once: true });
    }
  }
  if (!ac.signal.aborted) {
    timer = setTimeout(() => {
      timedOut = true;
      ac.abort();
    }, ms);
  }
  return {
    signal: ac.signal,
    isTimedOut: () => timedOut,
    cleanup: () => {
      if (timer !== null) {
        clearTimeout(timer);
        timer = null;
      }
      if (extSignal && onExtAbort) {
        try { extSignal.removeEventListener('abort', onExtAbort); } catch {}
        onExtAbort = null;
      }
    }
  };
}

async function requestJson(url, opts = {}) {
  const { timeoutMs = DEFAULT_REQUEST_TIMEOUT_MS, signal: extSignal, ...fetchOpts } = (opts || {});
  const method = String((fetchOpts && fetchOpts.method) || 'GET').toUpperCase();
  const baseHeaders = {
    ...(fetchOpts.body && !(fetchOpts.body instanceof FormData) ? { 'Content-Type': 'application/json' } : {}),
    ...(fetchOpts.headers || {})
  };
  const headers = injectRemoteWebCsrfHeaders(baseHeaders, method);
  const abortHelper = createRequestAbortHelper(extSignal, timeoutMs);
  let res;
  let text = '';
  try {
    res = await fetch(url, {
      credentials: 'same-origin',
      ...fetchOpts,
      signal: abortHelper.signal,
      headers
    });
    if (res.status === 204) {
      handleRemoteWebResponse(url, method, res.status, null);
      return null;
    }
    text = await res.text();
  } catch (err) {
    if (abortHelper.isTimedOut()) {
      throw new ApiError('请求超时，请检查网络连接后重试', 408, { code: 'request_timeout' });
    }
    throw err;
  } finally {
    abortHelper.cleanup();
  }
  let data = null;
  if (text) {
    try { data = JSON.parse(text); } catch { data = null; }
  }
  const restrictedMsg = handleRemoteWebResponse(url, method, res.status, data);
  if (!res.ok) {
    const msg = restrictedMsg || (data && (data.error || data.message)) || text || ('HTTP ' + res.status);
    throw new ApiError(msg, res.status, data);
  }
  return data;
}

export function fetchConversations(tabsOnly = false) {
  const q = tabsOnly ? '?tabs_only=1' : '';
  return requestJson('/api/agy/conversations' + q);
}

// On-demand host CPU/memory/uptime metrics (only called when user opens the host status popover).
export function fetchHostMetrics({ signal } = {}) {
  return requestJson('/api/host/metrics', { method: 'GET', signal });
}

export function fetchChat({ conversationId = '', pid = 0, beforeSeq = 0, includeSeq = 0, aroundSeq = 0, limit = 25, signal } = {}) {
  const sp = new URLSearchParams();
  if (conversationId) sp.set('conversation_id', conversationId);
  if (pid > 0) sp.set('pid', String(pid));
  if (beforeSeq > 0) sp.set('before_seq', String(beforeSeq));
  if (aroundSeq > 0) sp.set('around_seq', String(aroundSeq));
  if (includeSeq > 0) sp.set('include_seq', String(includeSeq));
  if (limit > 0) sp.set('limit', String(limit));
  return requestJson('/api/agy/chat?' + sp.toString(), { signal });
}

export function fetchSessionFiles({
  conversationId = '',
  pid = 0,
  category = 'all',
  q = '',
  offset = 0,
  limit = 30,
  signal
} = {}) {
  const sp = new URLSearchParams();
  if (conversationId) sp.set('conversation_id', conversationId);
  if (pid > 0) sp.set('pid', String(pid));
  if (category && category !== 'all') sp.set('category', String(category));
  else sp.set('category', 'all');
  const cleanQ = String(q || '').trim();
  if (cleanQ) sp.set('q', cleanQ);
  if (offset > 0) sp.set('offset', String(Math.trunc(offset)));
  if (limit > 0) sp.set('limit', String(Math.trunc(limit)));
  return requestJson('/api/agy/session-files?' + sp.toString(), { signal });
}

export function sendChat({ pid = 0, conversationId = '', text = '', control = '', mode = '', clientMsgId = '' }) {
  const body = {};
  if (pid > 0) body.pid = Number(pid);
  if (conversationId) body.conversation_id = conversationId;
  if (control) body.control = control;
  else body.text = text;
  if (mode) body.mode = mode;
  if (clientMsgId) body.client_msg_id = String(clientMsgId);
  return requestJson('/api/agy/send', { method: 'POST', body: JSON.stringify(body) });
}

export function submitAnswer({ pid = 0, conversationId = '', answers = [] }) {
  const body = { answers };
  if (pid > 0) body.pid = Number(pid);
  if (conversationId) body.conversation_id = conversationId;
  return requestJson('/api/agy/answer', { method: 'POST', body: JSON.stringify(body) });
}

export function createNewChat({
  cwd = '',
  command = '',
  args = '',
  alias = '',
  roleId = '',
  badge = '',
  name = '',
  color = '',
  prompt = '',
  extraConstraints = '',
  enforcement = ''
} = {}) {
  const body = { cwd, command, args };
  if (alias) body.alias = String(alias).trim();
  if (roleId) body.role_id = roleId;
  if (badge) body.badge = badge;
  if (name) body.name = name;
  if (color) body.color = color;
  if (prompt) body.prompt = prompt;
  if (extraConstraints) body.extra_constraints = extraConstraints;
  if (enforcement) body.enforcement = enforcement;
  return requestJson('/api/agy/new', {
    method: 'POST',
    body: JSON.stringify(body)
  });
}
export const createNewSession = createNewChat;

export function resumeChat({
  conversationId,
  cwd = '',
  command = '',
  args = '',
  fallbackCommand,
  fallbackArgs,
  saveAsDefault,
  clearDefault,
  fallback_command,
  fallback_args,
  save_as_default,
  clear_default
} = {}) {
  const body = {
    conversation_id: conversationId,
    cwd: cwd || '',
    command: command || '',
    args: args || ''
  };
  const hasFallbackCmd = fallbackCommand !== undefined || fallback_command !== undefined;
  const hasFallbackArgs = fallbackArgs !== undefined || fallback_args !== undefined;
  if (hasFallbackCmd) {
    body.fallback_command = String(fallbackCommand ?? fallback_command ?? '');
  }
  if (hasFallbackArgs) {
    body.fallback_args = String(fallbackArgs ?? fallback_args ?? '');
  }
  const shouldClear = Boolean(clearDefault || clear_default);
  const shouldSave = Boolean(saveAsDefault || save_as_default);
  if (shouldClear) {
    body.clear_default = true;
  } else if (shouldSave) {
    body.save_as_default = true;
  }
  return requestJson('/api/agy/resume', {
    method: 'POST',
    body: JSON.stringify(body)
  });
}
export const resumeConversation = resumeChat;

export function closeSession(pid) {
  return requestJson('/api/sessions?pid=' + encodeURIComponent(String(pid)), { method: 'DELETE' });
}

export function openSessionInDesktopTerminal(pid) {
  return requestJson('/api/sessions/open-terminal', {
    method: 'POST',
    body: JSON.stringify({ pid: Number(pid) })
  });
}

export function setPin({ conversationId = '', pid = 0, pinned }) {
  const body = { pinned: !!pinned };
  if (conversationId) body.conversation_id = conversationId;
  if (pid > 0) body.pid = Number(pid);
  return requestJson('/api/agy/pin', { method: 'POST', body: JSON.stringify(body) });
}

export function dismissSessionState({ conversationId = '', wtPid = 0, seq = 0 }) {
  const body = {};
  if (conversationId) body.conversation_id = conversationId;
  if (wtPid > 0) body.wt_pid = Number(wtPid);
  if (seq > 0) body.seq = Number(seq);
  return requestJson('/api/agy/state/dismiss', { method: 'POST', body: JSON.stringify(body) });
}

export function updateTitle({ conversationId, title = '', mode = '' }) {
  const body = { conversation_id: conversationId };
  if (title) body.title = title;
  if (mode) body.mode = mode;
  return requestJson('/api/agy/title', { method: 'POST', body: JSON.stringify(body) });
}

// Session Alias API (POST /api/agy/alias; 409 conflicts surface owner metadata via ApiError.data)
export function setSessionAlias({
  conversationId = '',
  pid = 0,
  alias = '',
  clear = false,
  forceTransfer = false
} = {}) {
  const body = {};
  if (conversationId) body.conversation_id = conversationId;
  if (pid > 0) body.pid = Number(pid);
  const trimmed = String(alias || '').trim();
  if (clear || !trimmed) {
    body.clear = true;
  } else {
    body.alias = trimmed;
    if (forceTransfer) body.force_transfer = true;
  }
  return requestJson('/api/agy/alias', { method: 'POST', body: JSON.stringify(body) });
}

// Session Role API
export function fetchRolePresets() {
  return requestJson('/api/agy/roles/presets');
}

export function fetchSessionRole({ conversationId = '', pid = 0 } = {}) {
  const sp = new URLSearchParams();
  if (conversationId) sp.set('conversation_id', conversationId);
  if (pid > 0) sp.set('pid', String(pid));
  return requestJson('/api/agy/role?' + sp.toString());
}

export function saveSessionRole({
  conversationId = '',
  pid = 0,
  roleId = '',
  name = '',
  badge = '',
  color = '',
  prompt = '',
  extraConstraints = '',
  enforcement = '',
  clear = false
} = {}) {
  const body = {};
  if (conversationId) body.conversation_id = conversationId;
  if (pid > 0) body.pid = Number(pid);
  if (clear) {
    body.clear = true;
  } else {
    if (roleId) body.role_id = roleId;
    if (name) body.name = name;
    if (badge) body.badge = badge;
    if (color) body.color = color;
    body.prompt = prompt || '';
    body.extra_constraints = extraConstraints || '';
    if (enforcement) body.enforcement = enforcement;
  }
  return requestJson('/api/agy/role', { method: 'POST', body: JSON.stringify(body) });
}

export function fetchAutoRetryConfig() {
  return requestJson('/api/agy/auto-retry/config');
}

export function updateAutoRetryConfig(patch) {
  return requestJson('/api/agy/auto-retry/config', {
    method: 'POST',
    body: JSON.stringify(patch || {})
  });
}

export function fetchServerUpdateChannel({ signal } = {}) {
  return requestJson('/api/server/update-channel', { method: 'GET', signal });
}

export function setServerUpdateChannel(channel, { triggerCheck = true, source = 'web_ui', signal } = {}) {
  const norm = String(channel || '').trim().toLowerCase() === 'beta' ? 'beta' : 'stable';
  return requestJson('/api/server/update-channel', {
    method: 'POST',
    body: JSON.stringify({
      channel: norm,
      trigger_check: Boolean(triggerCheck),
      source: String(source || 'web_ui')
    }),
    signal
  });
}

export function mapUpdateChannelError(err) {
  const status = Number((err && err.status) || 0);
  const data = (err && err.data && typeof err.data === 'object') ? err.data : {};
  const code = String(data.code || data.error_code || (err && err.code) || '').trim().toLowerCase();
  const channel = data.channel !== undefined
    ? (String(data.channel || '').trim().toLowerCase() === 'beta' ? 'beta' : 'stable')
    : '';
  if (status === 409 || code === 'channel_locked_by_env') {
    return {
      kind: 'locked',
      locked: true,
      unsupported: false,
      channel,
      message: '已由电脑端环境变量锁定，无法远程修改'
    };
  }
  if (status === 403) {
    return {
      kind: 'forbidden',
      locked: false,
      unsupported: false,
      channel,
      message: '公网网页仅支持查看，请在本机浏览器或手机 App 中修改'
    };
  }
  if (status === 404 || status === 405) {
    return {
      kind: 'unsupported',
      locked: false,
      unsupported: true,
      channel,
      message: '当前电脑端版本暂不支持切换更新通道，请升级电脑端后重试'
    };
  }
  return {
    kind: 'error',
    locked: false,
    unsupported: false,
    channel,
    message: '更新通道切换失败，请稍后重试'
  };
}

export function searchGlobal(q, limit = 30) {
  const sp = new URLSearchParams({ q, limit: String(limit) });
  return requestJson('/api/agy/search?' + sp.toString());
}

export function fetchCommands(provider = '', cwd = '', refresh = false) {
  const sp = new URLSearchParams();
  if (provider) sp.set('provider', provider);
  if (cwd) sp.set('cwd', cwd);
  if (refresh) sp.set('refresh', '1');
  return requestJson('/api/agy/commands?' + sp.toString());
}

export function completeFsPath(q = '', mode = 'dir', limit = 30) {
  const sp = new URLSearchParams({ q, mode, limit: String(limit) });
  return requestJson('/api/fs/complete?' + sp.toString());
}

export function uploadImage(file) {
  const fd = new FormData();
  fd.append('file', file, file.name || 'image.png');
  return requestJson('/api/agy/upload', { method: 'POST', body: fd });
}

export function pickLocalPaths(mode = 'files', initialDir = '') {
  return requestJson('/api/local/pick-paths', {
    method: 'POST',
    body: JSON.stringify({ mode, initial_dir: initialDir || '' })
  });
}

export function readClipboardLocalPaths() {
  return requestJson('/api/local/clipboard-paths', {
    method: 'POST',
    body: JSON.stringify({})
  });
}

export function statLocalPaths(paths = []) {
  return requestJson('/api/local/stat-paths', {
    method: 'POST',
    body: JSON.stringify({ paths: Array.isArray(paths) ? paths : [] })
  });
}

export function fileDownloadUrl(filePath) {
  return '/api/agy/file?path=' + encodeURIComponent(filePath);
}

export function fileInlineUrl(filePath) {
  return '/api/agy/file?path=' + encodeURIComponent(filePath) + '&inline=1';
}

export async function headFile(filePath) {
  const url = fileDownloadUrl(filePath);
  const res = await fetch(url, { method: 'HEAD', credentials: 'same-origin' });
  handleRemoteWebResponse(url, 'HEAD', res.status);
  if (!res.ok) return null;
  const len = Number(res.headers.get('Content-Length') || '-1');
  return {
    size: Number.isFinite(len) && len >= 0 ? len : -1,
    contentType: res.headers.get('Content-Type') || ''
  };
}

export async function fetchFileBlob(filePath, signal) {
  const url = fileDownloadUrl(filePath);
  const res = await fetch(url, { credentials: 'same-origin', signal });
  const restrictedMsg = handleRemoteWebResponse(url, 'GET', res.status);
  if (!res.ok) throw new ApiError(restrictedMsg || '文件加载失败', res.status);
  return res.blob();
}

// Queue API (GET / POST / PUT / DELETE; PATCH is not supported by server)
export function queueAdd({ pid = 0, conversationId = '', text }) {
  const body = { text };
  if (pid > 0) body.pid = Number(pid);
  if (conversationId) body.conversation_id = conversationId;
  return requestJson('/api/agy/queue', { method: 'POST', body: JSON.stringify(body) });
}

export function queueUpdate({ pid = 0, conversationId = '', id, text = '', steerNow = false }) {
  const body = { id };
  if (pid > 0) body.pid = Number(pid);
  if (conversationId) body.conversation_id = conversationId;
  if (steerNow) body.steer_now = true;
  else body.text = text;
  return requestJson('/api/agy/queue', { method: 'PUT', body: JSON.stringify(body) });
}

export function queueDelete({ pid = 0, conversationId = '', id = '', clearAll = false }) {
  const body = {};
  if (pid > 0) body.pid = Number(pid);
  if (conversationId) body.conversation_id = conversationId;
  if (clearAll) body.clear_all = true;
  else body.id = id;
  return requestJson('/api/agy/queue', { method: 'DELETE', body: JSON.stringify(body) });
}

// Draft API
export function saveDraft({ pid = 0, conversationId = '', text, signal } = {}) {
  const body = { text };
  if (pid > 0) body.pid = Number(pid);
  if (conversationId) body.conversation_id = conversationId;
  return requestJson('/api/agy/draft', { method: 'POST', body: JSON.stringify(body), signal });
}

export function deleteDraft({ pid = 0, conversationId = '', signal } = {}) {
  const body = {};
  const sp = new URLSearchParams();
  if (pid > 0) {
    body.pid = Number(pid);
    sp.set('pid', String(pid));
  }
  if (conversationId) {
    body.conversation_id = conversationId;
    sp.set('conversation_id', conversationId);
  }
  const qs = sp.toString();
  // Send target in both query string and JSON body so proxies stripping DELETE bodies still succeed.
  return requestJson('/api/agy/draft' + (qs ? ('?' + qs) : ''), {
    method: 'DELETE',
    body: JSON.stringify(body),
    signal
  });
}

// Wave 2 Voice Dictation, AI Polish & Single-Step Draft Undo APIs
export function fetchVoiceStatus({ signal } = {}) {
  return requestJson('/api/voice/status', { method: 'GET', signal });
}

export function polishVoiceDraft({
  rawText = '',
  wtPid = 0,
  conversationId = '',
  style = 'structured',
  currentDraft = '',
  signal
} = {}) {
  const body = {
    raw_text: String(rawText || ''),
    style: String(style || 'structured')
  };
  if (wtPid > 0) body.wt_pid = Number(wtPid);
  if (conversationId) body.conversation_id = String(conversationId);
  if (body.style === 'revise' && currentDraft) {
    body.current_draft = String(currentDraft);
  }
  return requestJson('/api/voice/polish', {
    method: 'POST',
    body: JSON.stringify(body),
    signal
  });
}

export function transcribeVoiceAudio({
  blob,
  filename = 'dictation.webm',
  language = 'zh',
  focusWtPid = 0,
  signal
} = {}) {
  const fd = new FormData();
  fd.append('audio', blob, filename || 'dictation.webm');
  if (language) fd.append('language', String(language));
  if (focusWtPid > 0) fd.append('focus_wt_pid', String(Number(focusWtPid)));
  return requestJson('/api/voice/stt', {
    method: 'POST',
    body: fd,
    signal
  });
}

export function undoVoiceDraft({ pid = 0, conversationId = '', signal } = {}) {
  const body = {};
  if (pid > 0) body.pid = Number(pid);
  if (conversationId) body.conversation_id = String(conversationId);
  return requestJson('/api/agy/draft/undo', {
    method: 'POST',
    body: JSON.stringify(body),
    signal
  });
}

// Auth prompt API
export function authPending(pid) {
  return requestJson('/api/agy/auth/pending?pid=' + encodeURIComponent(String(pid)));
}

export function authSubmit({ promptId, wtPid, manualMode = false, confirmEchoOn = false, values = {} }) {
  return requestJson('/api/agy/auth/submit', {
    method: 'POST',
    body: JSON.stringify({
      prompt_id: promptId,
      wt_pid: Number(wtPid),
      manual_mode: !!manualMode,
      confirm_echo_on: !!confirmEchoOn,
      values
    })
  });
}

export function authCancel({ promptId, wtPid, sendCtrlC = false }) {
  return requestJson('/api/agy/auth/cancel', {
    method: 'POST',
    body: JSON.stringify({
      prompt_id: promptId,
      wt_pid: Number(wtPid),
      send_ctrl_c: !!sendCtrlC
    })
  });
}

export function authOAuthCallback({ promptId, wtPid, callbackUrl }) {
  return requestJson('/api/agy/auth/oauth-callback', {
    method: 'POST',
    body: JSON.stringify({
      prompt_id: promptId,
      wt_pid: Number(wtPid),
      callback_url: callbackUrl
    })
  });
}

export function fetchAStudioStatus(refresh = false) {
  return requestJson('/api/astudio/status' + (refresh ? '?refresh=1' : ''));
}

export function createAStudioWechatQR() {
  return requestJson('/api/astudio/qr-code', { method: 'POST' });
}

export function pollAStudioWechatQR(fd, accountId = '') {
  return requestJson('/api/astudio/qr-poll', {
    method: 'POST',
    body: JSON.stringify({ fd, account_id: accountId || '' })
  });
}

export function selectAStudioDevice({ deviceId = '', remoteUrl = '', name = '' }) {
  return requestJson('/api/astudio/select-device', {
    method: 'POST',
    body: JSON.stringify({ device_id: deviceId, remote_url: remoteUrl, name })
  });
}

export function fetchAStudioModels(conversationId = '') {
  const qs = conversationId ? '?conversation_id=' + encodeURIComponent(conversationId) : '';
  return requestJson('/api/astudio/models' + qs);
}

export function updateAStudioSettings({ conversationId = '', modelId = '', reasoningEffort = '', permissionMode = '' }) {
  return requestJson('/api/astudio/settings', {
    method: 'POST',
    body: JSON.stringify({
      conversation_id: conversationId,
      model_id: modelId,
      reasoning_effort: reasoningEffort,
      permission_mode: permissionMode
    })
  });
}

export function createAStudioSession({ text, projectId = '', cwd = '', modelId = '', reasoningEffort = '', permissionMode = '', roleId = '', extraConstraints = '' }) {
  return requestJson('/api/astudio/new', {
    method: 'POST',
    body: JSON.stringify({
      text,
      project_id: projectId,
      cwd,
      model_id: modelId,
      reasoning_effort: reasoningEffort,
      permission_mode: permissionMode,
      role_id: roleId,
      extra_constraints: extraConstraints
    })
  });
}

export function logoutAStudio() {
  return requestJson('/api/astudio/logout', { method: 'POST' });
}

export function launchAStudioApp() {
  return requestJson('/api/astudio/launch', { method: 'POST' });
}

export function fetchMonitor({
  conversationId = '',
  rootConversationId = '',
  pid = 0,
  includeRbuild = false,
  subagentHistoryLimit = 0,
  taskHistoryLimit = 0
} = {}) {
  const sp = new URLSearchParams();
  if (conversationId) sp.set('conversation_id', conversationId);
  if (rootConversationId) sp.set('root_conversation_id', rootConversationId);
  if (pid > 0) sp.set('pid', String(pid));
  if (includeRbuild) sp.set('include_rbuild', '1');
  if (subagentHistoryLimit === 'all') {
    sp.set('subagent_history_limit', 'all');
  } else {
    const nSub = Math.trunc(Number(subagentHistoryLimit));
    if (Number.isFinite(nSub) && nSub > 0) {
      sp.set('subagent_history_limit', String(Math.min(200, nSub)));
    }
  }
  if (taskHistoryLimit === 'all') {
    sp.set('task_history_limit', 'all');
  } else {
    const nTask = Math.trunc(Number(taskHistoryLimit));
    if (Number.isFinite(nTask) && nTask > 0) {
      sp.set('task_history_limit', String(Math.min(200, nTask)));
    }
  }
  return requestJson('/api/agy/monitor?' + sp.toString());
}

// Hybrid /btw side-channel SSE ask (native agy passthrough or universal sidecar).
export async function streamBtwAsk({
  conversationId = '',
  pid = 0,
  question = '',
  preferMode = '',
  history = [],
  signal,
  onMeta,
  onDelta,
  onDone,
  onError
} = {}) {
  const body = {
    question: String(question || ''),
    history: Array.isArray(history) ? history : []
  };
  if (preferMode === 'native_agy' || preferMode === 'generic') {
    body.prefer_mode = preferMode;
  }
  if (conversationId) body.conversation_id = conversationId;
  if (pid > 0) body.pid = Number(pid);

  const res = await fetch('/api/agy/btw', {
    method: 'POST',
    credentials: 'same-origin',
    headers: injectRemoteWebCsrfHeaders(authHeaders({
      'Content-Type': 'application/json',
      Accept: 'text/event-stream'
    }), 'POST'),
    body: JSON.stringify(body),
    signal
  });

  const restrictedMsg = handleRemoteWebResponse('/api/agy/btw', 'POST', res.status);
  if (!res.ok) {
    const text = await res.text().catch(() => '');
    let data = null;
    if (text) {
      try { data = JSON.parse(text); } catch { data = null; }
    }
    const msg = restrictedMsg || (data && (data.error || data.message)) || text || ('HTTP ' + res.status);
    const err = new ApiError(msg, res.status, data);
    if (onError) onError(err);
    throw err;
  }

  if (!res.body || typeof res.body.getReader !== 'function') {
    const err = new ApiError('当前浏览器不支持流式响应读取', 0);
    if (onError) onError(err);
    throw err;
  }

  const reader = res.body.getReader();
  const decoder = new TextDecoder('utf-8');
  let buf = '';
  let finished = false;
  let streamErr = null;

  const dispatchFrame = rawFrame => {
    const block = String(rawFrame || '').trim();
    if (!block) return;
    let eventName = 'message';
    const dataLines = [];
    for (const rawLine of block.split('\n')) {
      const line = rawLine.replace(/\r$/, '');
      if (!line || line.startsWith(':')) continue;
      const colon = line.indexOf(':');
      const field = colon >= 0 ? line.slice(0, colon) : line;
      let val = colon >= 0 ? line.slice(colon + 1) : '';
      if (val.startsWith(' ')) val = val.slice(1);
      if (field === 'event') eventName = val.trim() || 'message';
      else if (field === 'data') dataLines.push(val);
    }
    if (dataLines.length === 0) return;
    const rawData = dataLines.join('\n');
    let parsed = null;
    try { parsed = JSON.parse(rawData); } catch { parsed = { text: rawData }; }

    if (eventName === 'meta') {
      onMeta && onMeta(parsed);
    } else if (eventName === 'delta') {
      onDelta && onDelta(parsed);
    } else if (eventName === 'done') {
      finished = true;
      onDone && onDone(parsed);
    } else if (eventName === 'error') {
      if (!streamErr) {
        const msg = (parsed && (parsed.error || parsed.message)) || '旁路问答失败';
        const err = new ApiError(msg, 0, parsed);
        streamErr = err;
        onError && onError(err);
      }
    }
  };

  try {
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      if (value) {
        buf += decoder.decode(value, { stream: true });
        buf = buf.replace(/\r\n/g, '\n');
        let sepIdx;
        while ((sepIdx = buf.indexOf('\n\n')) !== -1) {
          const frame = buf.slice(0, sepIdx);
          buf = buf.slice(sepIdx + 2);
          dispatchFrame(frame);
        }
      }
    }
    const tail = decoder.decode();
    if (tail) buf += tail.replace(/\r\n/g, '\n');
    if (buf.trim()) {
      for (const frame of buf.split('\n\n')) {
        dispatchFrame(frame);
      }
    }
    if (streamErr) throw streamErr;
    if (!finished) {
      onDone && onDone({});
    }
  } finally {
    try { reader.releaseLock(); } catch {}
  }
}

// Real-time Chat WebSocket with generation guard, exponential backoff, and online/visibility watchdog.
export class ChatSocket {
  constructor({ onFrame, onStatus, onGen }) {
    this.onFrame = onFrame;
    this.onStatus = onStatus;
    this.onGen = onGen;
    this.ws = null;
    this.gen = 0;
    this.target = null;
    this.attempt = 0;
    this.reconnectTimer = null;
    this.closed = false;
    this.halted = false;
    this._probing = false;

    this._onResume = () => {
      if (this.halted || this.closed || this._probing) return;
      if (this.target && (!this.ws || this.ws.readyState === WebSocket.CLOSED)) {
        this._connect(this.gen);
      }
    };
    window.addEventListener('online', this._onResume);
    document.addEventListener('visibilitychange', () => {
      if (!document.hidden) this._onResume();
    });
    this._watchdog = setInterval(() => {
      if (this.halted || this.closed || this._probing) return;
      if (!document.hidden && this.target && (!this.ws || this.ws.readyState === WebSocket.CLOSED)) {
        this._connect(this.gen);
      }
    }, 25000);
  }

  connect({ conversationId = '', pid = 0, limit = 25 }) {
    if (this.halted) return this.gen;
    this.disconnect();
    this.closed = false;
    this.attempt = 0;
    this.target = { conversationId, pid, limit };
    this._connect(this.gen);
    return this.gen;
  }

  // Permanently stops all future reconnects and watchdogs (used on Remote Web 401 expiry).
  halt() {
    this.halted = true;
    this.disconnect();
    if (this._watchdog) {
      clearInterval(this._watchdog);
      this._watchdog = null;
    }
  }

  // Update reconnect target in-place (e.g. after pid-only promotion or /clear) without dropping active WS.
  updateTarget({ conversationId, pid } = {}) {
    if (!this.target) return;
    if (conversationId !== undefined) this.target.conversationId = conversationId || '';
    if (pid !== undefined) this.target.pid = Number(pid || 0);
  }

  // Send a prompt/control frame over the live Chat WS with client_msg_id for send_ack / send_error tracking.
  sendPrompt({ clientMsgId = '', text = '', mode = '', control = '' } = {}) {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) return false;
    const payload = { type: 'send' };
    if (clientMsgId) payload.client_msg_id = String(clientMsgId);
    if (control) payload.control = String(control);
    else payload.text = String(text || '');
    if (mode) payload.mode = String(mode);
    try {
      this.ws.send(JSON.stringify(payload));
      return true;
    } catch {
      return false;
    }
  }

  _connect(gen) {
    if (this.halted || this.closed || gen !== this.gen || !this.target) return;
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.ws) {
      const old = this.ws;
      this.ws = null;
      try { old.onclose = null; old.onerror = null; old.onmessage = null; old.close(); } catch {}
    }
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const sp = new URLSearchParams();
    if (this.target.conversationId) sp.set('conversation_id', this.target.conversationId);
    if (this.target.pid > 0) sp.set('pid', String(this.target.pid));
    sp.set('limit', String(this.target.limit || 25));

    this.onStatus && this.onStatus('connecting', gen);
    const sock = new WebSocket(proto + '//' + location.host + '/ws/agy/chat?' + sp.toString());
    this.ws = sock;

    sock.onopen = () => {
      if (gen !== this.gen || this.ws !== sock) return;
      this.attempt = 0;
      if (_remoteWebMode) {
        _remoteWebHooks.onServiceRecovered && _remoteWebHooks.onServiceRecovered();
      }
      this.onStatus && this.onStatus('open', gen);
    };
    sock.onmessage = ev => {
      if (gen !== this.gen || this.ws !== sock) return;
      if (typeof ev.data !== 'string') return;
      try {
        const frame = JSON.parse(ev.data);
        this.onFrame && this.onFrame(frame, gen);
      } catch {}
    };
    sock.onerror = () => {
      if (gen !== this.gen || this.ws !== sock) return;
      this.onStatus && this.onStatus('error', gen);
    };
    sock.onclose = ev => {
      if (gen !== this.gen || this.ws !== sock) return;
      this.ws = null;
      this.onStatus && this.onStatus('closed', gen);
      if (this.halted || this.closed) return;

      const scheduleNext = () => {
        if (this.halted || this.closed || gen !== this.gen) return;
        if (this.ws && (this.ws.readyState === WebSocket.OPEN || this.ws.readyState === WebSocket.CONNECTING)) {
          return;
        }
        const delay = Math.min(1000 * Math.pow(2, this.attempt), 6000);
        this.attempt++;
        this.reconnectTimer = setTimeout(() => {
          this.reconnectTimer = null;
          if (this.ws && (this.ws.readyState === WebSocket.OPEN || this.ws.readyState === WebSocket.CONNECTING)) {
            return;
          }
          this._connect(gen);
        }, delay);
      };

      const closeCode = ev && typeof ev.code === 'number' ? ev.code : 1006;
      if (_remoteWebMode && (closeCode === 1006 || closeCode === 1008 || closeCode === 1011)) {
        this._probing = true;
        probeRemoteWebSession().then(probe => {
          if (this.halted || this.closed || gen !== this.gen) return;
          if (probe.status === 401) {
            this.halt();
            _remoteWebHooks.onUnauthorized && _remoteWebHooks.onUnauthorized({ status: 401, source: 'ws' });
            return;
          }
          if (probe.status === 503) {
            _remoteWebHooks.onServiceUnavailable && _remoteWebHooks.onServiceUnavailable({ status: 503, source: 'ws' });
          }
          scheduleNext();
        }).catch(() => {
          scheduleNext();
        }).finally(() => {
          if (gen === this.gen) this._probing = false;
        });
        return;
      }
      scheduleNext();
    };
  }

  disconnect() {
    this.closed = true;
    this._probing = false;
    this.gen++;
    this.target = null;
    this.onGen && this.onGen(this.gen);
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.ws) {
      const old = this.ws;
      this.ws = null;
      try { old.onclose = null; old.onerror = null; old.onmessage = null; old.close(); } catch {}
    }
  }
}


// --- Cross-Host Agent Federation API (Phase 1, UI Contract R1~R5) ---

export function readFedUINonce() {
  if (typeof document === 'undefined') return '';
  const el = document.querySelector('meta[name="iflyterm-ui-nonce"]');
  return el ? String(el.getAttribute('content') || '').trim() : '';
}

function fedPrivilegedHeaders(extra = {}) {
  const nonce = readFedUINonce();
  return {
    ...extra,
    ...(nonce ? { 'X-IFlyTerm-UI-Nonce': nonce } : {})
  };
}

export function fetchFedHosts() {
  return requestJson('/api/fed/hosts');
}

export function renameFedHostAlias(host, newHandle) {
  return requestJson('/api/fed/hosts/alias', {
    method: 'POST',
    headers: fedPrivilegedHeaders(),
    body: JSON.stringify({ host: String(host || ''), new_handle: String(newHandle || '') })
  });
}

export function revokeFedHost(host) {
  return requestJson('/api/fed/hosts/revoke', {
    method: 'POST',
    headers: fedPrivilegedHeaders(),
    body: JSON.stringify({ host: String(host || '') })
  });
}

export function setFedLockdown(lockdown, reason = '') {
  return requestJson('/api/fed/lockdown', {
    method: 'POST',
    headers: fedPrivilegedHeaders(),
    body: JSON.stringify({ lockdown: !!lockdown, reason: String(reason || '') })
  });
}

export function fetchFedHostSessions(handle) {
  return requestJson('/api/fed/hosts/' + encodeURIComponent(String(handle || '')) + '/sessions');
}

export function fetchFedExposures() {
  return requestJson('/api/fed/exposures');
}

export function saveFedExposure(grant) {
  return requestJson('/api/fed/exposures', {
    method: 'POST',
    headers: fedPrivilegedHeaders(),
    body: JSON.stringify(grant || {})
  });
}

export function revokeFedExposure(grantOrSessionKey) {
  return requestJson('/api/fed/exposures/' + encodeURIComponent(String(grantOrSessionKey || '')), {
    method: 'DELETE',
    headers: fedPrivilegedHeaders()
  });
}

export function forceTakeoverFedTurn(wtPid) {
  return requestJson('/api/fed/turns/' + encodeURIComponent(String(wtPid || 0)) + '/takeover', {
    method: 'POST',
    headers: fedPrivilegedHeaders(),
    body: JSON.stringify({})
  });
}

export function sendFedMessage({
  target = '',
  host = '',
  session = '',
  text = '',
  kind = 'req',
  reqId = '',
  tier = 'read_only',
  ttlSec = 1800,
  queueIfBusy = false,
  sourceWtPid = 0,
  sourceSession = ''
} = {}) {
  const body = {
    text: String(text || ''),
    kind: String(kind || 'req'),
    tier: String(tier || 'read_only'),
    ttl_sec: Number(ttlSec || 1800),
    queue_if_busy: !!queueIfBusy
  };
  if (target) body.target = String(target);
  if (host) body.host = String(host);
  if (session) body.session = String(session);
  if (reqId) body.req_id = String(reqId);
  if (sourceWtPid > 0) body.source_wt_pid = Number(sourceWtPid);
  if (sourceSession) body.source_session = String(sourceSession);
  return requestJson('/api/fed/send', {
    method: 'POST',
    body: JSON.stringify(body)
  });
}

export function fetchFedReqs(limit = 30) {
  return requestJson('/api/fed/reqs?limit=' + encodeURIComponent(String(limit)));
}

export function fetchFedReqStatus(reqId, remoteHost = '') {
  const q = remoteHost ? ('?remote=' + encodeURIComponent(String(remoteHost))) : '';
  return requestJson('/api/fed/reqs/' + encodeURIComponent(String(reqId || '')) + q);
}

export function cancelFedReq(reqId, remoteHost = '') {
  const q = remoteHost ? ('?remote=' + encodeURIComponent(String(remoteHost))) : '';
  return requestJson('/api/fed/reqs/' + encodeURIComponent(String(reqId || '')) + '/cancel' + q, {
    method: 'POST',
    body: JSON.stringify({})
  });
}

export function fetchFedAudit({ tail = 50, reqId = '', host = '', decision = '', direction = '' } = {}) {
  const sp = new URLSearchParams();
  if (tail > 0) sp.set('tail', String(tail));
  if (reqId) sp.set('req_id', String(reqId).trim());
  if (host) sp.set('host', String(host).trim());
  if (decision) sp.set('decision', String(decision).trim());
  if (direction) sp.set('direction', String(direction).trim());
  return requestJson('/api/fed/audit?' + sp.toString());
}

// --- Wave 3B: DoctorEngine Health Check & Self-Heal API ---

export function fetchDoctor({ refresh = false, signal } = {}) {
  const q = refresh ? '?refresh=1' : '';
  return requestJson('/api/doctor' + q, { signal });
}

export function runDoctorFix({ actionIds = [], confirmHighImpact = false, signal } = {}) {
  return requestJson('/api/doctor/fix', {
    method: 'POST',
    body: JSON.stringify({
      action_ids: Array.isArray(actionIds) ? actionIds : [],
      confirm_high_impact: Boolean(confirmHighImpact)
    }),
    timeoutMs: 45_000,
    signal
  });
}

export async function fetchDoctorBundle({ format = 'text', signal } = {}) {
  const fmt = format === 'json' ? 'json' : 'text';
  const url = '/api/doctor/bundle?format=' + encodeURIComponent(fmt);
  if (fmt === 'json') {
    return requestJson(url, { signal });
  }
  const headers = injectRemoteWebCsrfHeaders({}, 'GET');
  const abortHelper = createRequestAbortHelper(signal, DEFAULT_REQUEST_TIMEOUT_MS);
  let res;
  let text = '';
  try {
    res = await fetch(url, { credentials: 'same-origin', headers, signal: abortHelper.signal });
    text = await res.text();
  } catch (err) {
    if (abortHelper.isTimedOut()) {
      throw new ApiError('请求超时，请检查网络连接后重试', 408, { code: 'request_timeout' });
    }
    throw err;
  } finally {
    abortHelper.cleanup();
  }
  const restrictedMsg = handleRemoteWebResponse(url, 'GET', res.status);
  if (!res.ok) {
    let data = null;
    try { data = text ? JSON.parse(text) : null; } catch { data = null; }
    const msg = restrictedMsg || (data && (data.error || data.message)) || text || ('HTTP ' + res.status);
    throw new ApiError(msg, res.status, data);
  }
  return text;
}

// --- Wave 3C / Roundtable 3.0: Controlled Multi-Model Group Chat API ---

export function createRoundtable(payload = {}) {
  return requestJson('/api/collab/roundtables', {
    method: 'POST',
    body: JSON.stringify(payload || {})
  });
}

export function fetchRoundtables({
  active,
  status = '',
  offset = 0,
  limit = 20,
  includeMessages = false,
  signal
} = {}) {
  const sp = new URLSearchParams();
  const cleanStatus = String(status || '').trim().toLowerCase();
  if (cleanStatus === 'active' || cleanStatus === 'history' || cleanStatus === 'all') {
    sp.set('status', cleanStatus);
    if (cleanStatus === 'active') sp.set('active', '1');
  } else if (active === true) {
    sp.set('status', 'active');
    sp.set('active', '1');
  } else if (active === false) {
    sp.set('status', 'all');
  }
  const cleanOffset = Math.trunc(Number(offset || 0));
  if (Number.isFinite(cleanOffset) && cleanOffset > 0) {
    sp.set('offset', String(cleanOffset));
  }
  const cleanLimit = Math.trunc(Number(limit || 0));
  if (Number.isFinite(cleanLimit) && cleanLimit > 0) {
    sp.set('limit', String(cleanLimit));
  }
  if (includeMessages) {
    sp.set('include_messages', '1');
  }
  const qs = sp.toString();
  return requestJson('/api/collab/roundtables' + (qs ? ('?' + qs) : ''), { signal });
}

export function fetchRoundtableDetail(roundtableId, { signal } = {}) {
  return requestJson('/api/collab/roundtables/' + encodeURIComponent(String(roundtableId || '')), { signal });
}

export function advanceRoundtableNext(roundtableId) {
  return requestJson('/api/collab/roundtables/' + encodeURIComponent(String(roundtableId || '')) + '/next', {
    method: 'POST',
    body: JSON.stringify({})
  });
}

export function convergeRoundtable(roundtableId) {
  return requestJson('/api/collab/roundtables/' + encodeURIComponent(String(roundtableId || '')) + '/converge', {
    method: 'POST',
    body: JSON.stringify({}),
    timeoutMs: 45_000
  });
}

export function stopRoundtable(roundtableId, { sendCtrlC = false } = {}) {
  return requestJson('/api/collab/roundtables/' + encodeURIComponent(String(roundtableId || '')) + '/stop', {
    method: 'POST',
    body: JSON.stringify({ send_ctrl_c: Boolean(sendCtrlC) })
  });
}

export function interjectRoundtable(roundtableId, {
  content = '',
  targetSeats = [],
  triggerRound = true,
  autoConverge = true
} = {}) {
  return requestJson('/api/collab/roundtables/' + encodeURIComponent(String(roundtableId || '')) + '/interject', {
    method: 'POST',
    body: JSON.stringify({
      content: String(content || ''),
      target_seats: Array.isArray(targetSeats) ? targetSeats : [],
      trigger_round: Boolean(triggerRound),
      auto_converge: Boolean(autoConverge)
    }),
    timeoutMs: 30_000
  });
}

export function retryRoundtableSeat(roundtableId, seatId) {
  return requestJson(
    '/api/collab/roundtables/' + encodeURIComponent(String(roundtableId || ''))
    + '/seats/' + encodeURIComponent(String(seatId || '')) + '/retry',
    {
      method: 'POST',
      body: JSON.stringify({}),
      timeoutMs: 30_000
    }
  );
}

// --- Wave 3D: Cross-Host Federation M3.5 One-Time action_hash Approval API ---

export function fetchFedApprovals({ signal } = {}) {
  return requestJson('/api/fed/approvals', { signal });
}

export function decideFedApproval({ approvalId = '', decision = 'deny', expectedActionHash = '' } = {}) {
  return requestJson('/api/fed/approvals/' + encodeURIComponent(String(approvalId || '')) + '/decide', {
    method: 'POST',
    headers: fedPrivilegedHeaders(),
    body: JSON.stringify({
      decision: decision === 'approve' ? 'approve' : 'deny',
      expected_action_hash: String(expectedActionHash || '')
    })
  });
}
