import test from 'node:test';
import assert from 'node:assert/strict';

import {
  REMOTE_WEB_CSRF_COOKIE,
  REMOTE_WEB_CSRF_HEADER,
  REMOTE_WEB_RESTRICTED_MESSAGE,
  readCookieValue,
  readRemoteWebCsrfToken,
  isWriteHttpMethod,
  injectRemoteWebCsrfHeaders,
  normalizeRemoteWebSession,
  isRemoteWebRestrictedRoute,
  formatRemoteRemaining,
  formatIdleTimeoutRule,
  buildRemoteWebBadgeModel,
  buildRemoteWebOfflineBannerText,
  buildRemoteWebPopoverHtml,
  classifyRemoteWebHttpStatus,
  shouldAllowRemoteFullPoll,
  isRemoteLogoutAlreadyEndedError
} from './remote_web.js';

test('CSRF cookie parsing and write-method header injection (including SSE POST)', () => {
  const cookie = `foo=1; ${REMOTE_WEB_CSRF_COOKIE}=abc123%2Bxyz; bar=2`;
  assert.equal(readCookieValue(cookie, REMOTE_WEB_CSRF_COOKIE), 'abc123+xyz');
  assert.equal(readRemoteWebCsrfToken(cookie), 'abc123+xyz');
  assert.equal(readRemoteWebCsrfToken('foo=1; other=2'), '');

  assert.equal(isWriteHttpMethod('GET'), false);
  assert.equal(isWriteHttpMethod('HEAD'), false);
  assert.equal(isWriteHttpMethod('POST'), true);
  assert.equal(isWriteHttpMethod('put'), true);
  assert.equal(isWriteHttpMethod('DELETE'), true);
  assert.equal(isWriteHttpMethod('PATCH'), true);

  // Safe methods never inject CSRF header
  const getHeaders = injectRemoteWebCsrfHeaders({ Accept: 'application/json' }, 'GET', cookie);
  assert.equal(getHeaders[REMOTE_WEB_CSRF_HEADER], undefined);

  // Write methods inject X-IFlyTerm-CSRF automatically without mutating input
  const baseHeaders = { 'Content-Type': 'application/json', Accept: 'text/event-stream' };
  const postHeaders = injectRemoteWebCsrfHeaders(baseHeaders, 'POST', cookie);
  assert.equal(postHeaders[REMOTE_WEB_CSRF_HEADER], 'abc123+xyz');
  assert.equal(baseHeaders[REMOTE_WEB_CSRF_HEADER], undefined);

  // No cookie -> no empty header
  const noCookieHeaders = injectRemoteWebCsrfHeaders({ 'Content-Type': 'application/json' }, 'POST', '');
  assert.equal(noCookieHeaders[REMOTE_WEB_CSRF_HEADER], undefined);
});

test('session normalization supports temp, trust, trusted, and session_cookie_only (and rejects non-ok or local direct mode)', () => {
  assert.equal(normalizeRemoteWebSession(null), null);
  assert.equal(normalizeRemoteWebSession({ ok: false }), null);
  // Local direct mode 200 payload MUST NEVER activate remote web badge or temp/trusted mode
  assert.equal(normalizeRemoteWebSession({ ok: true, remote: false, mode: 'local' }), null);
  assert.equal(normalizeRemoteWebSession({ ok: true, remote: false, mode: 'temp', session_cookie_only: true }), null);
  assert.equal(normalizeRemoteWebSession({ ok: true, mode: 'local' }), null);
  assert.equal(normalizeRemoteWebSession({ ok: true }), null);
  assert.equal(normalizeRemoteWebSession({ ok: true, mode: 'unknown' }), null);
  assert.equal(normalizeRemoteWebSession({ ok: true, remote: true }), null);

  const explicitRemoteTemp = normalizeRemoteWebSession({
    ok: true,
    remote: true,
    web_session_id: 'ws_r1',
    pc_name: '办公室-Win',
    mode: 'temp',
    session_cookie_only: true,
    expires_at: 1800007200,
    idle_timeout_sec: 1800,
    gateway_host: 'app.ifly.qzz.io'
  });
  assert.equal(explicitRemoteTemp.isTemp, true);
  assert.equal(explicitRemoteTemp.mode, 'temp');

  const explicitRemoteTrusted = normalizeRemoteWebSession({
    ok: true,
    remote: true,
    web_session_id: 'ws_r2',
    pc_name: '家用-Win',
    mode: 'trusted',
    session_cookie_only: false,
    expires_at: 1800086400,
    idle_timeout_sec: 7200,
    gateway_host: 'app.ifly.qzz.io'
  });
  assert.equal(explicitRemoteTrusted.isTemp, false);
  assert.equal(explicitRemoteTrusted.mode, 'trusted');

  const tempSess = normalizeRemoteWebSession({
    ok: true,
    web_session_id: 'ws_1',
    pc_name: '办公室-Win',
    mode: 'temp',
    session_cookie_only: true,
    expires_at: 1800007200,
    idle_timeout_sec: 1800,
    gateway_host: 'app.ifly.qzz.io'
  });
  assert.equal(tempSess.isTemp, true);
  assert.equal(tempSess.mode, 'temp');
  assert.equal(tempSess.pcName, '办公室-Win');

  // Compat with PC-side mode="trust" and gateway-side mode="trusted"
  const trustCompat = normalizeRemoteWebSession({
    ok: true,
    pc_name: '家用-Mac',
    mode: 'trust',
    expires_at: 1800086400,
    idle_timeout_sec: 7200,
    gateway_host: 'app.ifly.qzz.io'
  });
  assert.equal(trustCompat.isTemp, false);
  assert.equal(trustCompat.mode, 'trusted');

  const trustedSess = normalizeRemoteWebSession({
    ok: true,
    pc_name: '家用-Win',
    mode: 'trusted',
    session_cookie_only: false,
    expires_at: 1800086400,
    idle_timeout_sec: 7200,
    gateway_host: 'app.ifly.qzz.io'
  });
  assert.equal(trustedSess.isTemp, false);
  assert.equal(trustedSess.mode, 'trusted');
});

test('§4.4 restricted route classification and 503 vs 401 vs local-mode zero-intrusion', () => {
  // Blocked high-sensitivity endpoints
  assert.equal(isRemoteWebRestrictedRoute('/api/astudio/launch', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/astudio/auth/bearer', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/astudio/select-device', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/astudio/logout', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/agy/auto-retry/config', 'GET'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/agy/auto-retry/config', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/fs/complete', 'GET'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/server/upgrade', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/server/update-channel', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/server/update-channel', 'PUT'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/server/update-channel', 'DELETE'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/server/update-channel', 'PATCH'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/server/update-channel', 'GET'), false);
  assert.equal(isRemoteWebRestrictedRoute('/api/server/update-channel', 'HEAD'), false);
  assert.equal(isRemoteWebRestrictedRoute('/api/sessions/open-terminal', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/voice/config/save', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/voice/habits', 'GET'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/voice/profile', 'GET'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/voice/rules', 'GET'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/voice/rules', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/voice/rules/behavior', 'PATCH'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/voice/rules/confirm', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/voice/rules/pr_12345678', 'DELETE'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/voice/agent-profiles', 'GET'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/voice/import-agent', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/voice/memory/export', 'GET'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/diag/voice-perf/1', 'GET'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/local/pick-paths', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/fed/hosts/alias', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/fed/exposures', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/fed/exposures/abc', 'DELETE'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/fed/turns/123/takeover', 'POST'), true);
  assert.equal(isRemoteWebRestrictedRoute('/api/fed/reqs/REQ-1/cancel', 'POST'), true);

  // Normal read-only fed or regular chat routes are NOT restricted
  assert.equal(isRemoteWebRestrictedRoute('/api/fed/hosts', 'GET'), false);
  assert.equal(isRemoteWebRestrictedRoute('/api/agy/conversations?tabs_only=1', 'GET'), false);
  assert.equal(isRemoteWebRestrictedRoute('/api/agy/send', 'POST'), false);
  assert.equal(isRemoteWebRestrictedRoute('/api/agy/btw', 'POST'), false);

  // Local direct mode: zero intrusion on any status
  assert.equal(classifyRemoteWebHttpStatus({ status: 401, url: '/api/agy/chat', method: 'GET', isRemoteWeb: false }).action, 'none');
  assert.equal(classifyRemoteWebHttpStatus({ status: 503, url: '/api/agy/chat', method: 'GET', isRemoteWeb: false }).action, 'none');
  assert.equal(classifyRemoteWebHttpStatus({ status: 403, url: '/api/astudio/launch', method: 'POST', isRemoteWeb: false }).action, 'none');

  // Remote web mode: strict 401 vs 503 vs restricted 403/404 split
  assert.equal(classifyRemoteWebHttpStatus({ status: 401, url: '/api/agy/chat', method: 'GET', isRemoteWeb: true }).action, 'expired_401');
  assert.equal(classifyRemoteWebHttpStatus({ status: 503, url: '/api/agy/chat', method: 'GET', isRemoteWeb: true }).action, 'offline_503');
  const restricted = classifyRemoteWebHttpStatus({ status: 404, url: '/api/astudio/launch', method: 'POST', isRemoteWeb: true });
  assert.equal(restricted.action, 'restricted');
  assert.equal(restricted.message, REMOTE_WEB_RESTRICTED_MESSAGE);
  // /_web/* endpoints never self-intercept
  assert.equal(classifyRemoteWebHttpStatus({ status: 401, url: '/_web/api/session', method: 'GET', isRemoteWeb: true }).action, 'none');
});

test('badge model, remaining time formatting, offline banner text, and XSS-safe popover HTML', () => {
  const nowMs = 1_700_000_000_000;
  const sess = normalizeRemoteWebSession({
    ok: true,
    pc_name: '办公室<script>alert(1)</script>',
    mode: 'temp',
    session_cookie_only: true,
    expires_at: Math.floor(nowMs / 1000) + 6120, // 1h 42m
    idle_timeout_sec: 1800,
    gateway_host: 'app.ifly.qzz.io'
  });

  assert.equal(formatRemoteRemaining(sess.expiresAt, nowMs), '1h 42m');
  assert.equal(formatRemoteRemaining(Math.floor(nowMs / 1000) - 5, nowMs), '已过期');
  assert.equal(formatIdleTimeoutRule(1800, true), '无操作 30 分钟自动登出');
  assert.equal(formatIdleTimeoutRule(7200, false), '无操作 2 小时自动登出');

  const badge = buildRemoteWebBadgeModel(sess, nowMs);
  assert.equal(badge.label, '临时网页');
  assert.equal(badge.variant, 'temp');
  assert.ok(badge.title.includes('1h 42m'));

  const bannerText = buildRemoteWebOfflineBannerText(sess);
  assert.ok(bannerText.includes('暂时离线或正在重连'));
  assert.ok(bannerText.includes('登录态已保留'));

  const html = buildRemoteWebPopoverHtml(sess, undefined, nowMs);
  assert.equal(html.includes('<script>'), false);
  assert.ok(html.includes('&lt;script&gt;alert(1)&lt;/script&gt;'));
  assert.ok(html.includes('data-pop="remote-web-logout"'));
  assert.ok(html.includes('关闭浏览器后将自动清空登录状态'));
});

test('P0-1 idle auto-logout guard and P1-2 multi-tab logout fallback', () => {
  const t0 = 1_700_000_000_000;

  // Local mode always allows full polls regardless of hidden/idle state
  assert.equal(shouldAllowRemoteFullPoll(false, true, t0 + 300_000, t0), true);
  assert.equal(shouldAllowRemoteFullPoll(false, false, t0 + 300_000, t0), true);

  // Remote mode: foreground + recent real user input (<60s) allows full poll
  assert.equal(shouldAllowRemoteFullPoll(true, false, t0 + 10_000, t0), true);
  assert.equal(shouldAllowRemoteFullPoll(true, false, t0 + 59_999, t0), true);

  // Remote mode: idle >= 60s or hidden tab MUST block full poll so tabs_only=1 preserves idle auto-logout
  assert.equal(shouldAllowRemoteFullPoll(true, false, t0 + 60_000, t0), false);
  assert.equal(shouldAllowRemoteFullPoll(true, false, t0 + 120_000, t0), false);
  assert.equal(shouldAllowRemoteFullPoll(true, true, t0 + 5_000, t0), false);
  assert.equal(shouldAllowRemoteFullPoll(true, false, t0, NaN), false);

  // P1-2: 401 or 403 csrf_failed on logout means session already ended
  assert.equal(isRemoteLogoutAlreadyEndedError(401, ''), true);
  assert.equal(isRemoteLogoutAlreadyEndedError(403, 'csrf_failed'), true);
  assert.equal(isRemoteLogoutAlreadyEndedError(403, 'CSRF_FAILED'), true);
  assert.equal(isRemoteLogoutAlreadyEndedError(403, 'other_reason'), false);
  assert.equal(isRemoteLogoutAlreadyEndedError(500, ''), false);
  assert.equal(isRemoteLogoutAlreadyEndedError(503, 'pc_offline'), false);
});

test('P1-T4 & P2-X1: api.js 503 voice exemption does not swallow pc_offline and AbortHelper times out cleanly', async () => {
  const { isVoiceService503Exempt, createRequestAbortHelper, DEFAULT_REQUEST_TIMEOUT_MS } = await import('./api.js');
  assert.ok(DEFAULT_REQUEST_TIMEOUT_MS >= 10_000);

  // Genuine voice service 503 codes stay exempt
  assert.equal(isVoiceService503Exempt('/api/voice/polish', 503, { code: 'voice_llm_unavailable' }), true);
  assert.equal(isVoiceService503Exempt('/api/voice/stt', 503, { code: 'voice_stt_unavailable' }), true);
  assert.equal(isVoiceService503Exempt('/api/voice/stt', 503, { code: 'stt_unavailable' }), true);
  assert.equal(isVoiceService503Exempt('/api/voice/stt', 503, { code: 'stt_disabled' }), true);
  assert.equal(isVoiceService503Exempt('/api/voice/polish', 503, { code: 'request_canceled' }), true);
  assert.equal(isVoiceService503Exempt('/api/agy/chat', 503, { code: 'request_canceled' }), false);

  // Gateway offline 503 codes MUST NOT be swallowed on /api/voice/*
  assert.equal(isVoiceService503Exempt('/api/voice/polish', 503, { code: 'pc_offline' }), false);
  assert.equal(isVoiceService503Exempt('/api/voice/stt', 503, { code: 'tunnel_unavailable' }), false);
  assert.equal(isVoiceService503Exempt('/api/voice/polish', 503, { code: 'pc_unreachable' }), false);
  assert.equal(isVoiceService503Exempt('/api/voice/polish', 502, { code: 'voice_llm_unavailable' }), false);

  // AbortHelper fires timeout cleanly and marks isTimedOut() === true
  const h = createRequestAbortHelper(undefined, 35);
  assert.equal(h.signal.aborted, false);
  await new Promise(r => setTimeout(r, 70));
  assert.equal(h.signal.aborted, true);
  assert.equal(h.isTimedOut(), true);
  h.cleanup();

  // External AbortController abort propagates without marking isTimedOut()
  const ext = new AbortController();
  const h2 = createRequestAbortHelper(ext.signal, 5000);
  ext.abort();
  assert.equal(h2.signal.aborted, true);
  assert.equal(h2.isTimedOut(), false);
  h2.cleanup();
});
