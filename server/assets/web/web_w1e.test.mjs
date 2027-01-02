import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';

import {
  createInitialStore,
  mergeChatFrame,
  promptsMatch,
  createOptimisticPrompt,
  reconcileOptimisticPrompts,
  saveChatSnapshotCache,
  getChatSnapshotCache,
  isElementRectVisibleInViewport,
  setShowRoleFilterBarPref,
  normalizeUpdateChannel,
  applyHostUpdateChannelFields
} from './store.js';
import {
  sendChat,
  ChatSocket,
  fetchServerUpdateChannel,
  setServerUpdateChannel,
  mapUpdateChannelError,
  ApiError
} from './api.js';
import { buildQuotedPrompt, formatTimeDividerLabel, escapeHtml } from './markdown.js';
import {
  formatMessageBubbleClock,
  formatClockWithSeconds,
  classifyMetricLevel,
  formatBytesGB,
  formatHostUptime,
  renderHostStatusPopoverHtml,
  formatUpdateChannelSource,
  renderUpdateChannelSettingControlHtml,
  renderSidebarHtml,
  renderSuggestTrayHtml,
  renderSuggestStatePillHtml,
  getAtSuggestStateRank,
  buildMessageNodeSpecs,
  formatTaskElapsed,
  taskKindBadgeMeta,
  deriveReviewKind,
  resolveReviewTargetSeq,
  getReviewBannerModel,
  renderChatReviewBannerHtml
} from './components.js';
import { renderCommandDashboardHtml } from './wave3_panels.js';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

test('mergeChatFrame decouples main_run_state from aggregate run_state and falls back on legacy servers', () => {
  const store = createInitialStore();
  const a = store.active;

  // W1-A server: main session is idle while background timer/subagent keeps run_state=waiting
  mergeChatFrame(a, {
    type: 'snapshot',
    conversation_id: 'conv-1',
    bound_pid: 1234,
    run_state: 'waiting',
    main_run_state: 'idle',
    waiting_timers: 2,
    has_pending_auth: false,
    items: []
  });
  assert.equal(a.runState, 'waiting');
  assert.equal(a.mainRunState, 'idle');
  assert.equal(a.waitingTimers, 2);
  assert.equal(a.hasPendingAuth, false);

  // Legacy server frame omitting main_run_state inherits run_state
  mergeChatFrame(a, {
    type: 'tail',
    conversation_id: 'conv-1',
    bound_pid: 1234,
    run_state: 'running',
    items: []
  });
  assert.equal(a.runState, 'running');
  assert.equal(a.mainRunState, 'running');

  // /clear resets decoupled fields
  mergeChatFrame(a, {
    type: 'snapshot',
    conversation_id: '',
    bound_pid: 1234,
    run_state: 'idle',
    items: []
  });
  assert.equal(a.mainRunState, 'idle');
  assert.equal(a.waitingTimers, 0);
  assert.equal(a.hasPendingAuth, false);
});

test('formatMessageBubbleClock shows HH:MM for same day and date for cross-day / cross-year', () => {
  const now = new Date(2026, 3, 18, 15, 30, 0).getTime(); // 2026-04-18 15:30 local
  const sameDay = new Date(2026, 3, 18, 9, 5, 0).toISOString();
  const prevDay = new Date(2026, 3, 17, 21, 45, 0).toISOString();
  const prevYear = new Date(2025, 11, 31, 23, 59, 0).toISOString();

  assert.equal(formatMessageBubbleClock(sameDay, now), '09:05');
  assert.equal(formatMessageBubbleClock(prevDay, now), '04/17 21:45');
  assert.equal(formatMessageBubbleClock(prevYear, now), '2025/12/31 23:59');
});

test('formatClockWithSeconds includes HH:MM:SS', () => {
  const now = new Date(2026, 3, 18, 15, 30, 0).getTime();
  const sameDay = new Date(2026, 3, 18, 8, 7, 9).toISOString();
  const prevDay = new Date(2026, 3, 16, 14, 2, 55).toISOString();

  assert.equal(formatClockWithSeconds(sameDay, now), '08:07:09');
  assert.equal(formatClockWithSeconds(prevDay, now), '04/16 14:02:55');
  const prevYear = new Date(2025, 11, 31, 23, 59, 58).getTime();
  assert.equal(formatClockWithSeconds(prevYear, now), '2025/12/31 23:59:58');
  assert.equal(formatTimeDividerLabel(prevYear, now), '2025年12月31日 23:59');
});

test('host metrics helpers classify 80%/92% thresholds and format GB/uptime', () => {
  assert.equal(classifyMetricLevel(0), 'normal');
  assert.equal(classifyMetricLevel(79.9), 'normal');
  assert.equal(classifyMetricLevel(80), 'warn');
  assert.equal(classifyMetricLevel(91.9), 'warn');
  assert.equal(classifyMetricLevel(92), 'critical');
  assert.equal(classifyMetricLevel(100), 'critical');

  assert.equal(formatBytesGB(8 * 1024 ** 3), '8.0 GB');
  assert.equal(formatBytesGB(128 * 1024 ** 3), '128 GB');
  assert.equal(formatHostUptime(0), '刚刚启动');
  assert.equal(formatHostUptime(90060), '运行 1 天 1 小时');
  assert.equal(formatHostUptime(3720), '运行 1 小时 2 分钟');
});

test('renderHostStatusPopoverHtml covers 4 states, metrics bars, unsupported 404, and XSS escaping', () => {
  const loadedHtml = renderHostStatusPopoverHtml({
    connState: 'ok',
    host: { name: 'Dev<PC>', os: 'windows', version: 'v1.2.0', lastCheckedAt: Date.now() },
    activeCount: 3,
    historyCount: 12,
    wsStatus: 'open',
    metricsState: {
      status: 'ready',
      fetchedAt: Date.now(),
      data: {
        host_os: 'windows',
        arch: 'amd64',
        cpu_cores: 16,
        cpu_percent: 84.5,
        mem_used_bytes: 29.5 * 1024 ** 3,
        mem_total_bytes: 32 * 1024 ** 3,
        mem_percent: 92.2,
        uptime_sec: 172800,
        server_version: 'v1.2.0'
      }
    }
  });
  assert.ok(loadedHtml.includes('state-direct'));
  assert.ok(loadedHtml.includes('Dev&lt;PC&gt;'));
  assert.ok(!loadedHtml.includes('Dev<PC>'));
  assert.ok(loadedHtml.includes('lvl-warn'));
  assert.ok(loadedHtml.includes('lvl-critical'));
  assert.ok(loadedHtml.includes('84.5%'));
  assert.ok(loadedHtml.includes('92.2%'));
  assert.ok(loadedHtml.includes('诊断日志'));

  const relayLoadingHtml = renderHostStatusPopoverHtml({
    connState: 'ok',
    isRemoteWeb: true,
    host: { name: 'RelayPC' },
    metricsState: { status: 'loading', data: null }
  });
  assert.ok(relayLoadingHtml.includes('state-relay'));
  assert.ok(relayLoadingHtml.includes('正在获取主机负载'));
  assert.ok(relayLoadingHtml.includes('获取中'));

  const cachedRefreshingHtml = renderHostStatusPopoverHtml({
    connState: 'direct',
    host: { name: 'DirectPC' },
    metricsState: {
      status: 'loading',
      fetchedAt: Date.now(),
      data: { cpu_percent: 20, mem_percent: 40 }
    }
  });
  assert.ok(cachedRefreshingHtml.includes('正在刷新主机负载'));
  assert.ok(cachedRefreshingHtml.includes('获取中'));

  const unsupportedHtml = renderHostStatusPopoverHtml({
    connState: 'ok',
    host: { name: 'OldHost' },
    metricsState: { status: 'error', unsupported: true, data: null }
  });
  assert.ok(unsupportedHtml.includes('暂不支持实时性能指标'));

  const offlineHtml = renderHostStatusPopoverHtml({
    connState: 'offline',
    host: { name: 'OfflinePC' }
  });
  assert.ok(offlineHtml.includes('state-offline'));
  assert.ok(offlineHtml.includes('连接恢复后可按需查看'));
});

test('quote block header consistently includes #seq', () => {
  const store = createInitialStore();
  store.active.conversationId = 'conv-q';
  store.active.boundPid = 100;
  store.active.initialized = true;
  store.active.items = [
    {
      seq: 50,
      role: 'user',
      created_at: new Date().toISOString(),
      content: buildQuotedPrompt({ seq: 42, role: 'assistant', text: '这是原消息内容' }, '请进一步说明')
    }
  ];
  const spec = buildMessageNodeSpecs(store, new Map());
  const msgNode = spec.nodes.find(n => n.key === 'seq_50');
  assert.ok(msgNode, 'should render user message node');
  const html = msgNode.renderHtml();
  assert.ok(html.includes('引用 AI 助手 #42'), 'quote header must include #seq');
  assert.ok(html.includes('data-quote-seq="42"'));
});

test('Batch 3 hygiene: zero bare color emojis in index.html, components.js & app.js; monitor tab unified to 任务; fed.js audit uses seconds', () => {
  const emojiRe = /[\u{1F300}-\u{1FAFF}\u2600-\u27BF]/u;
  const indexHtml = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  assert.ok(!emojiRe.test(indexHtml), 'index.html must not contain bare color emojis');
  assert.ok(indexHtml.includes('data-wb-tab="monitor"') && indexHtml.includes('任务</button>'));
  assert.ok(indexHtml.includes('id="btnWbRefit"'));

  const compLines = fs.readFileSync(path.join(__dirname, 'components.js'), 'utf8').split('\n');
  for (let i = 0; i < compLines.length; i++) {
    const line = compLines[i];
    if (line.includes('LEADING_CLI_SPINNER_RE')) continue;
    assert.ok(!emojiRe.test(line), `components.js:${i + 1} still contains bare emoji: ${line.trim()}`);
  }

  const appEmojiRe = /[\u{1F300}-\u{1FAFF}\u26A0\u26A1\u23F0\u23F3\u2728]/u;
  const appLines = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8').split('\n');
  for (let i = 0; i < appLines.length; i++) {
    const line = appLines[i];
    assert.ok(!appEmojiRe.test(line), `app.js:${i + 1} still contains bare emoji: ${line.trim()}`);
  }

  const fedSrc = fs.readFileSync(path.join(__dirname, 'fed.js'), 'utf8');
  assert.ok(fedSrc.includes('formatClockWithSeconds(ent.ts)'), 'fed.js audit log must include seconds');

  for (const extraFile of ['workbench.js', 'share.js']) {
    const src = fs.readFileSync(path.join(__dirname, extraFile), 'utf8');
    assert.ok(!appEmojiRe.test(src), extraFile + ' must not contain bare color emojis');
  }
});

test('REQ-3e11-536 Item 1: role filter bar defaults hidden, persists pref, clears roleFilter on disable without touching statusFilter', () => {
  const mem = new Map();
  const prevLS = globalThis.localStorage;
  globalThis.localStorage = {
    getItem: k => (mem.has(k) ? mem.get(k) : null),
    setItem: (k, v) => { mem.set(k, String(v)); },
    removeItem: k => { mem.delete(k); }
  };
  try {
    const store = createInitialStore();
    assert.equal(store.prefs.showRoleFilterBar, false, 'role filter bar must default to hidden');

    store.tabs = [
      { wt_pid: 101, conversation_id: 'c1', has_agy: true, run_state: 'idle', title: '前端', role: { id: 'fe', name: '研发', badge: '前端', color: 'sky' } },
      { wt_pid: 102, conversation_id: 'c2', has_agy: true, run_state: 'running', title: '设计', role: { id: 'ui', name: '设计', badge: 'UI', color: 'violet' } }
    ];

    // Even if roleFilter was stale while hidden, renderSidebarHtml must not produce ghost filtering
    store.roleFilter = 'id:fe';
    const hiddenHtml = renderSidebarHtml(store);
    assert.ok(hiddenHtml.includes('前端') && hiddenHtml.includes('设计'), 'hidden role bar must not ghost-filter sidebar');

    // Enable bar -> role filtering works normally and persists '1'
    setShowRoleFilterBarPref(store, true);
    assert.equal(mem.get('ifly_show_role_filter_bar'), '1');
    store.roleFilter = 'id:fe';
    store.statusFilter = 'idle';
    const enabledHtml = renderSidebarHtml(store);
    assert.ok(enabledHtml.includes('前端') && !enabledHtml.includes('设计'), 'enabled role bar filters by selected role');

    // Disable bar -> clears roleFilter immediately, persists '0', preserves statusFilter
    setShowRoleFilterBarPref(store, false);
    assert.equal(store.prefs.showRoleFilterBar, false);
    assert.equal(store.roleFilter, '', 'disabling role filter bar must clear active roleFilter');
    assert.equal(store.statusFilter, 'idle', 'disabling role filter bar must NOT clear 4-state statusFilter');
    assert.equal(mem.get('ifly_show_role_filter_bar'), '0');

    // Fresh store hydrates persisted value cleanly
    mem.set('ifly_show_role_filter_bar', '1');
    assert.equal(createInitialStore().prefs.showRoleFilterBar, true);
  } finally {
    if (prevLS === undefined) delete globalThis.localStorage;
    else globalThis.localStorage = prevLS;
  }
});

test('REQ-3e11-536 Item 4: @ mention suggest prioritizes idle Agents and renders unified 5-state pill beside name without role override', () => {
  // Priority order: idle(0) -> waiting(1) -> running(2) -> needs_review(3) -> error(4)
  const states = ['error', 'needs_review', 'running', 'waiting', 'idle', ''];
  const sorted = states.slice().sort((a, b) => getAtSuggestStateRank(a) - getAtSuggestStateRank(b));
  assert.deepEqual(sorted.slice(0, 2).sort(), ['', 'idle']);
  assert.deepEqual(sorted.slice(2), ['waiting', 'running', 'needs_review', 'error']);

  // Unified 5-state Chinese labels matching main UI
  assert.match(renderSuggestStatePillHtml('idle'), /state-idle.*空闲/);
  assert.match(renderSuggestStatePillHtml('running'), /state-running.*运行中/);
  assert.match(renderSuggestStatePillHtml('waiting'), /state-waiting.*等待中/);
  assert.match(renderSuggestStatePillHtml('needs_review'), /state-needs_review.*待处理/);
  assert.match(renderSuggestStatePillHtml('error'), /state-error.*异常/);

  // Local session row places state pill right after alias (or shortId) and keeps role pill separate on trailing right
  const trayHtml = renderSuggestTrayHtml({
    open: true,
    mode: 'at',
    atTab: 'session',
    title: '提及活跃会话',
    activeIndex: 0,
    items: [
      {
        kind: 'session',
        alias: '小二',
        shortId: '#1eb4',
        title: 'Web 前端开发',
        role: { id: 'engineer', name: '研发', badge: '研发', color: 'sky' },
        runState: 'idle',
        desc: '/workspace/demo-app',
        insert: '@小二 '
      },
      {
        kind: 'session',
        alias: '',
        shortId: '#7001',
        title: 'Android 语音模块',
        role: null,
        runState: 'running',
        desc: '/workspace/demo-app',
        insert: '@#7001 '
      },
      {
        kind: 'fed_session',
        refLabel: '@mac/architect',
        runState: 'waiting',
        tier: 'read_only',
        roleBadge: '架构师',
        desc: '架构评审',
        insert: '@mac/architect '
      }
    ]
  });

  const idxAlias = trayHtml.indexOf('@小二');
  const idxIdlePill = trayHtml.indexOf('suggest-state-pill state-idle');
  const idxShort = trayHtml.indexOf('#1eb4');
  const idxRole = trayHtml.indexOf('suggest-role-pill');
  assert.ok(idxAlias >= 0 && idxIdlePill > idxAlias && idxShort > idxIdlePill, 'state pill must sit immediately after @alias');
  assert.ok(idxRole > idxShort, 'role pill must not overwrite state pill and stays on trailing right');
  assert.ok(trayHtml.includes('空闲') && trayHtml.includes('运行中') && trayHtml.includes('等待中'));
  assert.ok(!trayHtml.includes('<span class="status-dot '), 'legacy standalone status-dot should be replaced by inline state pill');
});

test('REQ-3e11-536 Items 2 & 3: chat more menu removes terminal control chips and preserves stop button & Esc single-dismiss', () => {
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
  const cssSrc = fs.readFileSync(path.join(__dirname, 'styles.css'), 'utf8');
  assert.ok(!appSrc.includes('终端快捷控制'), 'chat more menu must remove 终端快捷控制');
  assert.ok(!appSrc.includes('data-ctrl='), 'chat more menu must not render data-ctrl chips');
  assert.ok(!appSrc.includes('dataset.ctrl'), 'dead popover ctrl handler must be removed');
  assert.ok(!cssSrc.includes('.popover-chips') && !cssSrc.includes('.popover-chip'), 'dead popover chip CSS must be removed');
  assert.ok(appSrc.includes("control: 'ctrl_c'"), 'composer red stop button Ctrl+C must remain intact');
  assert.ok(appSrc.includes('显示顶部角色筛选栏') && appSrc.includes('chkShowRoleFilterBar'), 'settings modal must expose role filter bar toggle');
  assert.ok(appSrc.includes('refreshOpenAtSuggestIfNeeded'), 'live WS/poll tab updates must refresh open @ suggest tray');
  assert.ok(!appSrc.includes('待确认') && !appSrc.includes('出错'), 'tab title prefix must use unified 待处理/异常 labels');
  const wbSrc = fs.readFileSync(path.join(__dirname, 'workbench.js'), 'utf8');
  assert.ok(!wbSrc.includes("'待确认'"), 'monitor status map must use 待处理');
  assert.ok(cssSrc.includes('inset: -10px 0;') && !cssSrc.includes('inset: -10px -4px;'), 'S1-b mobile hit target must not overlap horizontally');
});

test('REQ-3e11-544: WS->HTTP fallback timeout is 10000ms and both WS & HTTP paths carry identical client_msg_id', async () => {
  const sharedClientMsgId = 'opt_1798790000000_ab12';

  // 1. Live WS sendPrompt frame includes client_msg_id
  const prevWS = globalThis.WebSocket;
  globalThis.WebSocket = { OPEN: 1 };
  let sentWsPayload = null;
  try {
    const fakeSock = {
      ws: {
        readyState: 1,
        send(raw) { sentWsPayload = JSON.parse(raw); }
      }
    };
    const ok = ChatSocket.prototype.sendPrompt.call(fakeSock, { clientMsgId: sharedClientMsgId, text: '测试幂等发送', mode: '' });
    assert.equal(ok, true);
    assert.equal(sentWsPayload.type, 'send');
    assert.equal(sentWsPayload.client_msg_id, sharedClientMsgId);
    assert.equal(sentWsPayload.text, '测试幂等发送');
  } finally {
    if (prevWS === undefined) delete globalThis.WebSocket;
    else globalThis.WebSocket = prevWS;
  }

  // 2. HTTP POST /api/agy/send fallback carries the exact same client_msg_id
  const prevFetch = globalThis.fetch;
  let sentHttpUrl = '';
  let sentHttpBody = null;
  globalThis.fetch = async (url, init) => {
    sentHttpUrl = String(url);
    sentHttpBody = JSON.parse(String(init && init.body || '{}'));
    return {
      ok: true,
      status: 200,
      headers: { get: () => 'application/json' },
      text: async () => JSON.stringify({ ok: true, deduplicated: true })
    };
  };
  try {
    const resp = await sendChat({
      pid: 12345,
      conversationId: 'conv-dedup',
      text: '测试幂等发送',
      mode: '',
      clientMsgId: sharedClientMsgId
    });
    assert.equal(resp.ok, true);
    assert.equal(sentHttpUrl, '/api/agy/send');
    assert.equal(sentHttpBody.client_msg_id, sharedClientMsgId);
    assert.equal(sentHttpBody.client_msg_id, sentWsPayload.client_msg_id);
  } finally {
    if (prevFetch === undefined) delete globalThis.fetch;
    else globalThis.fetch = prevFetch;
  }

  // 3. app.js fallback timeout is 10000ms and both send paths pass opt.localId
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
  assert.ok(appSrc.includes('const WS_SEND_FALLBACK_TIMEOUT_MS = 10000;'), 'WS->HTTP fallback timeout must be 10000ms');
  assert.ok(appSrc.includes('chatSocket.sendPrompt({ clientMsgId: opt.localId'), 'WS sendPrompt must pass opt.localId');
  assert.ok(appSrc.includes('clientMsgId: opt.localId'), 'HTTP sendChat fallback must pass opt.localId');
});

test('REQ-3e11-549: P1-3 optimistic send_ack/fallback race guards, P1-4 around_seq race guards, P2 dead arg cleanup, and public path hygiene', () => {
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');

  // P1-3: late failure or fallback response must not clobber already-sent optimistic prompt
  const failFnIdx = appSrc.indexOf('function handlePromptSendFailure');
  const failFnSlice = appSrc.slice(failFnIdx, failFnIdx + 700);
  assert.ok(failFnSlice.includes("if (failedOpt.status !== 'sending') return;"), 'handlePromptSendFailure must guard status !== sending');

  const fbFnIdx = appSrc.indexOf('async function sendPromptViaHttpFallback');
  const fbFnSlice = appSrc.slice(fbFnIdx, fbFnIdx + 900);
  assert.ok(fbFnSlice.includes("if (still.status !== 'sending') return;"), 'sendPromptViaHttpFallback must guard status !== sending');

  // P1-4 + P2: around_seq race guards & dead forceBottom arg removal
  const retIdx = appSrc.indexOf('async function returnToLatestWindow');
  const retSlice = appSrc.slice(retIdx, retIdx + 2200);
  assert.ok(!retSlice.includes('forceBottom: true'), 'dead forceBottom option must be removed');
  assert.ok(retSlice.includes('store.active.items = []') && retSlice.includes('store.active.loadedOlder = false') && retSlice.includes('store.active.hasMore = false'), 'returnToLatestWindow(!reconnectWs) catch must clear stale deep-history items');
  assert.ok(retSlice.indexOf('chatSocket.connect(') !== retSlice.lastIndexOf('chatSocket.connect('), 'returnToLatestWindow(!reconnectWs) catch must reconnect WS');

  const olderIdx = appSrc.indexOf('async function loadOlderMessages');
  const olderSlice = appSrc.slice(olderIdx, olderIdx + 1200);
  assert.ok(olderSlice.includes('const reqOpenSeq = openSessionSeq;') && olderSlice.includes('const reqJumpId = jumpMessageReqGen;'), 'loadOlderMessages must capture openSessionSeq and jumpMessageReqGen');
  assert.ok(olderSlice.includes('reqOpenSeq !== openSessionSeq || reqJumpId !== jumpMessageReqGen'), 'loadOlderMessages must reject stale page after jump/session switch');

  const sendIdx = appSrc.indexOf('async function sendPromptNow');
  const sendSlice = appSrc.slice(sendIdx, sendIdx + 450);
  assert.ok(sendSlice.includes('reqOpenSeq !== openSessionSeq || isInAroundSeqHistory()'), 'sendPromptNow must re-check !isInAroundSeqHistory() after returnToLatestWindow');

  // Public repo hygiene: no local developer paths in this test file
  const selfSrc = fs.readFileSync(path.join(__dirname, 'web_w1e.test.mjs'), 'utf8');
  assert.ok(!/D:\/src\//i.test(selfSrc), 'web_w1e.test.mjs must not contain local developer workspace paths');
});

test('REQ-3e11-557: update_channel store parsing, API helpers, and friendly error mapping', async () => {
  const store = createInitialStore();
  assert.equal(store.host.updateChannel, 'stable');
  assert.equal(store.host.updateChannelLocked, false);
  assert.equal(store.host.updateChannelUpdatedBy, '');

  assert.equal(normalizeUpdateChannel('BETA'), 'beta');
  assert.equal(normalizeUpdateChannel('beta'), 'beta');
  assert.equal(normalizeUpdateChannel('stable'), 'stable');
  assert.equal(normalizeUpdateChannel('unknown'), 'stable');

  // Parse GET /api/agy/conversations fields
  applyHostUpdateChannelFields(store.host, {
    update_channel: 'beta',
    update_channel_locked: true,
    update_channel_updated_by: 'mobile_sync'
  });
  assert.equal(store.host.updateChannel, 'beta');
  assert.equal(store.host.updateChannelLocked, true);
  assert.equal(store.host.updateChannelUpdatedBy, 'mobile_sync');

  // Parse GET/POST /api/server/update-channel fields
  applyHostUpdateChannelFields(store.host, {
    channel: 'stable',
    locked_by_env: false,
    updated_by: 'web_ui'
  });
  assert.equal(store.host.updateChannel, 'stable');
  assert.equal(store.host.updateChannelLocked, false);
  assert.equal(store.host.updateChannelUpdatedBy, 'web_ui');

  // Legacy server missing fields preserves existing defaults cleanly
  const legacyStore = createInitialStore();
  applyHostUpdateChannelFields(legacyStore.host, { server_version: 'v1.2.0' });
  assert.equal(legacyStore.host.updateChannel, 'stable');
  assert.equal(legacyStore.host.updateChannelLocked, false);

  // Verify GET & POST /api/server/update-channel request payloads
  const prevFetch = globalThis.fetch;
  const calls = [];
  globalThis.fetch = async (url, opts = {}) => {
    calls.push({ url: String(url), method: opts.method || 'GET', body: opts.body || '' });
    return {
      ok: true,
      status: 200,
      text: async () => JSON.stringify({
        ok: true,
        channel: 'beta',
        locked_by_env: false,
        updated_by: 'web_ui',
        current_version: 'v1.2.1-beta'
      })
    };
  };
  try {
    const info = await fetchServerUpdateChannel();
    assert.equal(info.channel, 'beta');
    assert.equal(calls[0].url, '/api/server/update-channel');
    assert.equal(calls[0].method, 'GET');

    const saved = await setServerUpdateChannel('beta', { triggerCheck: true, source: 'web_ui' });
    assert.equal(saved.channel, 'beta');
    assert.equal(calls[1].url, '/api/server/update-channel');
    assert.equal(calls[1].method, 'POST');
    assert.deepEqual(JSON.parse(calls[1].body), {
      channel: 'beta',
      trigger_check: true,
      source: 'web_ui'
    });
  } finally {
    if (prevFetch === undefined) delete globalThis.fetch;
    else globalThis.fetch = prevFetch;
  }

  // Friendly error mapping: 409 channel_locked_by_env, 403, 404/405, generic
  const err409 = mapUpdateChannelError(new ApiError('locked', 409, {
    code: 'channel_locked_by_env',
    channel: 'stable'
  }));
  assert.equal(err409.kind, 'locked');
  assert.equal(err409.locked, true);
  assert.equal(err409.channel, 'stable');

  const err403 = mapUpdateChannelError(new ApiError('forbidden', 403, {}));
  assert.equal(err403.kind, 'forbidden');

  const err404 = mapUpdateChannelError(new ApiError('not found', 404, {}));
  assert.equal(err404.kind, 'unsupported');
  assert.equal(err404.unsupported, true);

  const err405 = mapUpdateChannelError(new ApiError('method not allowed', 405, {}));
  assert.equal(err405.kind, 'unsupported');

  const err500 = mapUpdateChannelError(new ApiError('boom', 500, {}));
  assert.equal(err500.kind, 'error');

  // Copywriting redline: never leak internal env var / HTTP code / protocol terms
  for (const mapped of [err409, err403, err404, err500]) {
    assert.ok(!/IFLYTERM_UPDATE_CHANNEL|RelayTransportWeb|channel_locked_by_env|mobile_sync|更新渠道|\b409\b/i.test(mapped.message));
  }
});

test('REQ-3e11-557: update channel 4-state UI gating, lock SVG, Beta badge visibility, and zero raw terms', () => {
  assert.equal(formatUpdateChannelSource('mobile_sync'), '由手机端同步');
  assert.equal(formatUpdateChannelSource('web_ui'), '由电脑网页设置');
  assert.equal(formatUpdateChannelSource('cli'), '由命令行设置');
  assert.equal(formatUpdateChannelSource('other'), '本机配置');
  assert.equal(formatUpdateChannelSource(''), '');

  // State 1: Local desktop & unlocked renders interactive segmented buttons
  const localView = renderUpdateChannelSettingControlHtml({
    channel: 'beta',
    locked: false,
    isRemoteWeb: false,
    localDesktop: true,
    version: '1.2.1-beta',
    updatedBy: 'mobile_sync'
  });
  assert.ok(localView.controlHtml.includes('data-uc-val="stable"'));
  assert.ok(localView.controlHtml.includes('data-uc-val="beta"'));
  assert.ok(localView.controlHtml.includes('class="chip-btn active" data-uc-val="beta"'));
  assert.ok(localView.descText.includes('当前版本 v1.2.1-beta'));
  assert.ok(localView.descText.includes('由手机端同步'));

  // State 2: Env locked renders monochrome SVG lock + read-only badge and ZERO write buttons
  const lockedView = renderUpdateChannelSettingControlHtml({
    channel: 'stable',
    locked: true,
    isRemoteWeb: false,
    localDesktop: true,
    version: '1.2.0'
  });
  assert.equal(lockedView.controlHtml.includes('<button'), false);
  assert.equal(lockedView.controlHtml.includes('data-uc-val='), false);
  assert.ok(lockedView.controlHtml.includes('<svg'));
  assert.ok(lockedView.controlHtml.includes('正式版 · 已锁定'));
  assert.ok(lockedView.descText.includes('环境变量锁定'));

  // State 3: Remote web gateway NEVER renders write buttons even if localDesktop were somehow true
  const remoteView = renderUpdateChannelSettingControlHtml({
    channel: 'beta',
    locked: false,
    isRemoteWeb: true,
    localDesktop: true,
    version: '1.2.1-beta'
  });
  assert.equal(remoteView.controlHtml.includes('<button'), false);
  assert.equal(remoteView.controlHtml.includes('data-uc-val='), false);
  assert.ok(remoteView.controlHtml.includes('体验版 (Beta)'));
  assert.ok(remoteView.descText.includes('公网网页访问，仅支持查看'));

  // Non-local desktop also renders read-only with ZERO write buttons
  const nonLocalView = renderUpdateChannelSettingControlHtml({
    channel: 'stable',
    locked: false,
    isRemoteWeb: false,
    localDesktop: false
  });
  assert.equal(nonLocalView.controlHtml.includes('<button'), false);
  assert.ok(nonLocalView.controlHtml.includes('正式版'));

  // State 4: Unsupported old server (404/405) renders gray read-only badge + upgrade hint
  const unsupportedView = renderUpdateChannelSettingControlHtml({
    channel: 'stable',
    unsupported: true,
    localDesktop: true
  });
  assert.equal(unsupportedView.controlHtml.includes('<button'), false);
  assert.ok(unsupportedView.controlHtml.includes('is-stable'));
  assert.ok(unsupportedView.descText.includes('暂不支持切换更新通道'));

  // Zero bare emojis or leaked internal strings across all rendered outputs
  const emojiRe = /[\u{1F300}-\u{1FAFF}]/u;
  const leakRe = /IFLYTERM_UPDATE_CHANNEL|RelayTransportWeb|channel_locked_by_env|mobile_sync|web_ui|更新渠道|\b409\b/i;
  for (const v of [localView, lockedView, remoteView, nonLocalView, unsupportedView]) {
    assert.equal(emojiRe.test(v.descText + v.controlHtml), false);
    assert.equal(leakRe.test(v.descText + v.controlHtml), false);
  }

  // Host Status Popover: Beta pill shown ONLY on beta channel, 0px omitted on stable
  const betaPop = renderHostStatusPopoverHtml({
    connState: 'direct',
    host: { name: 'DevPC', os: 'windows', version: '1.2.1-beta', updateChannel: 'beta' }
  });
  assert.ok(betaPop.includes('update-channel-badge is-beta'));
  assert.ok(betaPop.includes('>Beta<'));

  const stablePop = renderHostStatusPopoverHtml({
    connState: 'direct',
    host: { name: 'DevPC', os: 'windows', version: '1.2.0', updateChannel: 'stable' }
  });
  assert.equal(stablePop.includes('update-channel-badge'), false);

  // Static check: index.html has hidden #hostBetaBadge and app.js wires renderHostHeader + openSettingsModal
  const htmlSrc = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  assert.ok(htmlSrc.includes('id="hostBetaBadge"') && htmlSrc.includes('update-channel-badge is-beta hidden'));
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
  assert.ok(appSrc.includes('applyHostUpdateChannelFields(store.host, data)'));
  assert.ok(appSrc.includes("hostBetaBadge.classList.toggle('hidden', store.host.updateChannel !== 'beta')"));
  assert.ok(appSrc.includes('fetchServerUpdateChannel(') && appSrc.includes('setServerUpdateChannel('));
});

test('REQ-3e11-568: task badge falls back to rune-truncated description and popover prioritizes description before deduplicated stage', () => {
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
  const startIdx = appSrc.indexOf('function normalizeTaskInlineText(');
  const endIdx = appSrc.indexOf('\nfunction inferCliKey(', startIdx);
  assert.ok(startIdx >= 0 && endIdx > startIdx, 'task badge/popover helpers must exist in app.js');

  const helpersCode = appSrc.slice(startIdx, endIdx)
    + '\n;({ normalizeTaskInlineText, truncateTaskBadgeText, buildTaskBadgeView, buildTasksPopoverHtml })';
  const helpers = vm.runInNewContext(helpersCode, {
    taskKindBadgeMeta,
    formatTaskElapsed,
    escapeHtml,
    formatShortClock: () => '12:34',
    formatFileSize: n => n + ' B'
  });

  const nowMs = Date.parse('2026-04-20T12:01:30Z');
  const startedAt = '2026-04-20T12:00:00Z';

  // 1. Top bar capsule prefers stage when non-empty.
  const withStage = helpers.buildTaskBadgeView([{
    task_id: 'task-1',
    kind: 'shell',
    description: '下载新版语音模型文件',
    stage: 'Downloading v1.2.1-beta...',
    started_at: startedAt
  }], nowMs);
  assert.equal(withStage.subtext, 'Downloading v1.2.1-beta...');
  assert.ok(withStage.html.includes('<span class="task-chip-stage"> · Downloading v1.2.1-beta...</span>'));
  assert.ok(withStage.title.includes('下载新版语音模型文件') && withStage.title.includes('Downloading v1.2.1-beta...'));
  assert.ok(withStage.ariaLabel.includes('后台任务') && withStage.ariaLabel.includes('Downloading v1.2.1-beta...'));

  // 2. When stage is empty or whitespace-only, capsule falls back to 28-rune truncated description with whitespace cleaned and XSS escaped.
  const longDesc = '  下载并校验新版语音识别模型压缩包\n然后解压到本地缓存目录以确保完整性超过二十八个字符  ';
  const fallbackLong = helpers.buildTaskBadgeView([{
    task_id: 'task-2',
    kind: 'shell',
    description: longDesc,
    stage: '   \n\t  ',
    started_at: startedAt
  }], nowMs);
  const expectedTrunc = Array.from('下载并校验新版语音识别模型压缩包 然后解压到本地缓存目录以确保完整性超过二十八个字符').slice(0, 28).join('') + '…';
  assert.equal(fallbackLong.subtext, expectedTrunc);
  assert.equal(Array.from(fallbackLong.subtext).length, 29);
  assert.ok(fallbackLong.html.includes('<span class="task-chip-stage"> · ' + expectedTrunc + '</span>'));

  // 3. Surrogate-pair safe truncation & XSS escaping in badge fallback.
  const xssDesc = '<img src=x onerror=alert(1)> 下载校验任务描述超长测试字符串ABCDEFGHIJKLMNOPQRSTUVWXYZ';
  const fallbackXss = helpers.buildTaskBadgeView([{
    task_id: 'task-3',
    kind: 'shell',
    description: xssDesc,
    stage: '',
    started_at: startedAt
  }], nowMs);
  assert.ok(!fallbackXss.html.includes('<img src=x'), 'badge fallback must escape HTML/XSS');
  assert.ok(fallbackXss.html.includes('&lt;img src=x onerror=alert(1)&gt;'));

  // Surrogate pair (U+1D400 mathematical bold A) at boundary must not split into lone surrogate.
  const astralDesc = 'A'.repeat(27) + '\u{1D400}' + 'Z';
  const truncatedAstral = helpers.truncateTaskBadgeText(astralDesc, 28);
  assert.equal(truncatedAstral, 'A'.repeat(27) + '\u{1D400}…');
  assert.equal(/[\uD800-\uDFFF]/.test(truncatedAstral.replace(/\u{1D400}/u, '')), false);

  // 4. Title & aria-label avoid duplication when description/stage match label.
  const dupView = helpers.buildTaskBadgeView([{
    task_id: 'task-4',
    kind: 'shell',
    description: '后台任务',
    stage: '后台任务',
    started_at: startedAt
  }], nowMs);
  assert.equal(dupView.subtext, '');
  assert.equal(dupView.html.includes('task-chip-stage'), false);
  assert.equal(dupView.title, '后台任务 · 点击查看详情');
  assert.equal(dupView.ariaLabel, '后台任务，已运行 01:30');

  // 4b. When stage equals label, fall back to description; also verify multi-task count suffix & labels.
  const multiStageDupView = helpers.buildTaskBadgeView([
    {
      task_id: 'task-5',
      kind: 'shell',
      description: '同步模型权重文件',
      stage: '后台任务',
      started_at: startedAt
    },
    {
      task_id: 'task-6',
      kind: 'winbuild',
      label: 'winbuild',
      description: '远端编译',
      stage: '排队中 #1',
      started_at: startedAt
    }
  ], nowMs);
  assert.equal(multiStageDupView.subtext, '同步模型权重文件');
  assert.ok(multiStageDupView.html.includes('<span class="task-chip-stage"> · 同步模型权重文件</span>'));
  assert.ok(multiStageDupView.html.includes('<span> ×2</span>'));
  assert.ok(multiStageDupView.title.includes('共 2 个活跃后台任务'));
  assert.ok(multiStageDupView.ariaLabel.includes('共 2 个活跃任务'));

  // 5. Detail popover renders description (.timer-pop-desc) BEFORE stage (.task-pop-stage), skipping null entries safely.
  const popHtml = helpers.buildTasksPopoverHtml([
    null,
    {
      task_id: 'task-10',
      kind: 'winbuild',
      label: 'winbuild',
      description: '编译 Go 服务端并跑单测',
      stage: '远端编译中',
      started_at: startedAt,
      log_bytes: 2048
    },
    {
      // Identical stage & description must NOT render duplicate secondary stage line.
      task_id: 'task-11',
      kind: 'shell',
      description: '同步产物中  ',
      stage: '  同步产物中',
      started_at: startedAt
    },
    {
      // Empty stage renders only primary description line.
      task_id: 'task-12',
      kind: 'shell',
      description: '<script>alert(1)</script>拉取镜像',
      stage: '',
      started_at: startedAt
    },
    {
      // Empty description falls back to task_id, and empty both falls back to '后台任务'.
      task_id: 'task-13',
      kind: 'shell',
      description: '   ',
      stage: 'Step 2/5: verifying SHA-256',
      started_at: startedAt
    },
    {
      task_id: '',
      kind: 'shell',
      description: '',
      stage: '',
      started_at: startedAt
    }
  ], { cid: 'conv-1', pid: 42, nowMs });

  const descIdx = popHtml.indexOf('<div class="timer-pop-desc">编译 Go 服务端并跑单测</div>');
  const stageIdx = popHtml.indexOf('<div class="task-pop-stage">远端编译中</div>');
  assert.ok(descIdx > 0 && stageIdx > descIdx, 'popover must render .timer-pop-desc before .task-pop-stage');

  // Deduplicated stage for task-11: '同步产物中' appears once (as desc), NOT as .task-pop-stage.
  assert.equal(popHtml.includes('<div class="task-pop-stage">同步产物中</div>'), false);
  assert.ok(popHtml.includes('<div class="timer-pop-desc">同步产物中</div>'));

  // XSS escaped in popover description.
  assert.equal(popHtml.includes('<script>alert(1)</script>'), false);
  assert.ok(popHtml.includes('&lt;script&gt;alert(1)&lt;/script&gt;拉取镜像'));

  // Fallbacks for empty description.
  assert.ok(popHtml.includes('<div class="timer-pop-desc">task-13</div><div class="task-pop-stage">Step 2/5: verifying SHA-256</div>'));
  assert.ok(popHtml.includes('<div class="timer-pop-desc">后台任务</div>'));

  // Static wiring check in app.js.
  assert.ok(appSrc.includes('const taskView = buildTaskBadgeView(activeTasks);'));
  assert.ok(appSrc.includes('btnChatTaskBadge.title = taskView.title;'));
  assert.ok(appSrc.includes("btnChatTaskBadge.setAttribute('aria-label', taskView.ariaLabel);"));
  assert.ok(appSrc.includes('const html = buildTasksPopoverHtml(tasks, { cid, pid, nowMs: Date.now() });'));
});

test('REQ-3e11-571: store parses review_kind & review_target_seq, persists SWR cache, and clears stale values on state/session reset', () => {
  const store = createInitialStore();
  const a = store.active;
  assert.equal(a.reviewKind, '');
  assert.equal(a.reviewTargetSeq, 0);
  assert.equal(a.pendingFocusReview, false);
  assert.equal(a.autoFocusedReviewKey, '');

  // 1. Server sends explicit review_kind & review_target_seq
  mergeChatFrame(a, {
    type: 'snapshot',
    conversation_id: 'conv-rev-1',
    bound_pid: 4100,
    run_state: 'needs_review',
    state_reason: '计划审批',
    state_seq: 18,
    review_kind: 'plan_review',
    review_target_seq: 17,
    items: [{ seq: 17, role: 'tool', content: 'ExitPlanMode' }]
  });
  assert.equal(a.reviewKind, 'plan_review');
  assert.equal(a.reviewTargetSeq, 17);

  // 2. SWR cache persists & restores reviewKind and reviewTargetSeq
  assert.equal(saveChatSnapshotCache(store, a, { atBottom: true, scrollTop: 0 }), true);
  const cached = getChatSnapshotCache(store, 'conv-rev-1');
  assert.ok(cached);
  assert.equal(cached.reviewKind, 'plan_review');
  assert.equal(cached.reviewTargetSeq, 17);

  // 3. Legacy server frame under needs_review without review_kind clears old cached value so deriveReviewKind degrades cleanly
  mergeChatFrame(a, {
    type: 'tail',
    conversation_id: 'conv-rev-1',
    bound_pid: 4100,
    run_state: 'needs_review',
    state_reason: '方案拍板',
    items: [{ seq: 18, role: 'assistant', content: '方案 A 还是方案 B？' }]
  });
  assert.equal(a.reviewKind, '');
  assert.equal(a.reviewTargetSeq, 0);

  // 4. Transitioning away from needs_review clears review metadata
  mergeChatFrame(a, {
    type: 'tail',
    conversation_id: 'conv-rev-1',
    bound_pid: 4100,
    run_state: 'needs_review',
    review_kind: 'decision_text',
    review_target_seq: 18,
    items: []
  });
  assert.equal(a.reviewKind, 'decision_text');
  assert.equal(a.reviewTargetSeq, 18);

  mergeChatFrame(a, {
    type: 'tail',
    conversation_id: 'conv-rev-1',
    bound_pid: 4100,
    run_state: 'idle',
    items: []
  });
  assert.equal(a.reviewKind, '');
  assert.equal(a.reviewTargetSeq, 0);

  // 5. /clear resets review & auto-focus tracking
  a.reviewKind = 'permission_hook';
  a.reviewTargetSeq = 9;
  a.pendingFocusReview = true;
  a.autoFocusedReviewKey = 'conv-rev-1|18|permission_hook|0';
  mergeChatFrame(a, {
    type: 'snapshot',
    conversation_id: '',
    bound_pid: 4100,
    run_state: 'idle',
    items: []
  });
  assert.equal(a.reviewKind, '');
  assert.equal(a.reviewTargetSeq, 0);
  assert.equal(a.pendingFocusReview, false);
  assert.equal(a.autoFocusedReviewKey, '');
});

test('REQ-3e11-571: deriveReviewKind & resolveReviewTargetSeq support explicit 5 kinds and legacy server fallback', () => {
  // Non needs_review always returns ''
  assert.equal(deriveReviewKind('idle', 'plan_review', '计划审批', true, true), '');
  assert.equal(deriveReviewKind('running', 'question', '方案拍板', false, true), '');

  // Explicit 5 server review_kind values take precedence
  for (const kind of ['auth_prompt', 'permission_hook', 'question', 'plan_review', 'decision_text']) {
    assert.equal(deriveReviewKind('needs_review', kind, '无关原因', false, false), kind);
  }

  // Legacy server fallback (empty or unknown review_kind)
  assert.equal(deriveReviewKind('needs_review', '', '', true, false), 'auth_prompt');
  assert.equal(deriveReviewKind('needs_review', '', '', false, true), 'question');
  assert.equal(deriveReviewKind('needs_review', '', '计划审批', false, false), 'plan_review');
  assert.equal(deriveReviewKind('needs_review', '', '方案拍板', false, false), 'decision_text');
  for (const hardReason of ['目录信任', '凭据验证', 'OAuth 授权', '认证确认']) {
    assert.equal(deriveReviewKind('needs_review', '', hardReason, false, false), 'auth_prompt');
  }
  assert.equal(deriveReviewKind('needs_review', 'unknown_future_kind', '权限审批', false, false), 'permission_hook');
  assert.equal(deriveReviewKind('needs_review', '', '', false, false), 'permission_hook');

  // Target seq resolution
  const items = [
    { seq: 1, role: 'user', content: 'hi' },
    { seq: 2, role: 'tool', content: 'ExitPlanMode' },
    { seq: 3, role: 'assistant', content: '请拍板方案 A 还是方案 B？' },
    { seq: 4, role: 'user', content: 'follow-up' }
  ];
  assert.equal(resolveReviewTargetSeq(items, 'plan_review', 12), 12);
  assert.equal(resolveReviewTargetSeq(items, 'plan_review', 0), 2);
  assert.equal(resolveReviewTargetSeq(items, 'question', 0), 2);
  assert.equal(resolveReviewTargetSeq(items, 'decision_text', 0), 3);
  assert.equal(resolveReviewTargetSeq(items, 'auth_prompt', 0), 0);
  assert.equal(resolveReviewTargetSeq(items, 'permission_hook', 0), 0);
  // Fallback to last non-user when preferred role is absent
  const noToolItems = [
    { seq: 5, role: 'assistant', content: 'summary' },
    { seq: 6, role: 'user', content: 'ok' }
  ];
  assert.equal(resolveReviewTargetSeq(noToolItems, 'plan_review', 0), 5);
});

test('REQ-3e11-571: #chatReviewBanner model, button gating, dismiss dedup, XSS/copywriting/emoji hygiene', () => {
  // Hidden when side session, ws disconnected, non needs_review, or matching bottom card visible
  assert.equal(getReviewBannerModel({ runState: 'idle', reviewKind: 'decision_text' }), null);
  assert.equal(getReviewBannerModel({ runState: 'needs_review', reviewKind: 'decision_text', isSide: true }), null);
  assert.equal(getReviewBannerModel({ runState: 'needs_review', reviewKind: 'decision_text', wsDisconnected: true }), null);
  assert.equal(getReviewBannerModel({ runState: 'needs_review', reviewKind: 'auth_prompt', hasVisibleAuthCard: true, isOnline: true }), null);
  assert.equal(getReviewBannerModel({ runState: 'needs_review', reviewKind: 'question', hasVisibleQuestionCard: true, isOnline: true }), null);

  // 1. auth_prompt without bottom card
  const mAuth = getReviewBannerModel({ runState: 'needs_review', reviewKind: 'auth_prompt', isOnline: true, isAStudio: false, canDismiss: false });
  assert.equal(mAuth.text, '终端正在等待身份/目录确认');
  assert.equal(mAuth.showLocate, false);
  assert.equal(mAuth.showTerminal, true);
  assert.equal(mAuth.showDismiss, false);

  // AStudio hides [打开终端]
  const mAuthAStudio = getReviewBannerModel({ runState: 'needs_review', reviewKind: 'auth_prompt', isOnline: true, isAStudio: true });
  assert.equal(mAuthAStudio.showTerminal, false);

  // 2. question without bottom card
  const mQ = getReviewBannerModel({ runState: 'needs_review', reviewKind: 'question', isOnline: true, canDismiss: true });
  assert.equal(mQ.text, '有待选择的问题');
  assert.equal(mQ.showLocate, true);
  assert.equal(mQ.showTerminal, false);
  assert.equal(mQ.showDismiss, false);

  // 3. permission_hook
  const mPerm = getReviewBannerModel({ runState: 'needs_review', reviewKind: 'permission_hook', isOnline: true, isAStudio: false, canDismiss: true });
  assert.equal(mPerm.text, '终端正在等待权限审批（请在终端确认）');
  assert.equal(mPerm.showLocate, false);
  assert.equal(mPerm.showTerminal, true);
  assert.equal(mPerm.showDismiss, true);
  assert.equal(mPerm.dismissLabel, '标为空闲');

  // 4. plan_review (online vs history read-only)
  const mPlan = getReviewBannerModel({ runState: 'needs_review', reviewKind: 'plan_review', isOnline: true, isAStudio: false, canDismiss: true });
  assert.equal(mPlan.text, '等待计划审批');
  assert.equal(mPlan.showLocate, true);
  assert.equal(mPlan.showTerminal, true);
  assert.equal(mPlan.showDismiss, true);
  assert.equal(mPlan.dismissLabel, '标为空闲');

  const mPlanHist = getReviewBannerModel({ runState: 'needs_review', reviewKind: 'plan_review', isOnline: false, canDismiss: false });
  assert.equal(mPlanHist.showLocate, true);
  assert.equal(mPlanHist.showTerminal, false);
  assert.equal(mPlanHist.showDismiss, false);

  // 5. decision_text
  const mDec = getReviewBannerModel({ runState: 'needs_review', reviewKind: 'decision_text', isOnline: true, canDismiss: true });
  assert.equal(mDec.text, '系统识别到回复可能需你决策');
  assert.equal(mDec.showLocate, true);
  assert.equal(mDec.showTerminal, false);
  assert.equal(mDec.showDismiss, true);
  assert.equal(mDec.dismissLabel, '无需确认');

  // Render HTML checks: buttons, monochrome SVG, zero bare emoji, zero forbidden words
  const emojiRe = /[\u{1F300}-\u{1FAFF}\u2600-\u27BF]/u;
  for (const m of [mAuth, mQ, mPerm, mPlan, mDec]) {
    const html = renderChatReviewBannerHtml(m);
    assert.ok(html.includes('chat-review-banner-inner kind-' + m.kind));
    assert.ok(html.includes('<svg'));
    assert.equal(emojiRe.test(html), false, 'review banner must contain zero bare color emojis');
    assert.equal(html.includes('待确认'), false, 'review banner must not use forbidden 待确认 wording');
    assert.equal(html.includes('出错'), false, 'review banner must not use forbidden 出错 wording');
  }
  const decHtml = renderChatReviewBannerHtml(mDec);
  assert.ok(decHtml.includes('data-review-act="locate"') && decHtml.includes('定位消息'));
  assert.ok(decHtml.includes('data-review-act="dismiss"') && decHtml.includes('无需确认'));
  assert.equal(decHtml.includes('data-review-act="terminal"'), false);

  const planHtml = renderChatReviewBannerHtml(mPlan);
  assert.ok(planHtml.includes('data-review-act="locate"'));
  assert.ok(planHtml.includes('data-review-act="terminal"') && planHtml.includes('打开终端'));
  assert.ok(planHtml.includes('data-review-act="dismiss"') && planHtml.includes('标为空闲'));
});

test('REQ-3e11-571: WS disconnect isolation, focus-review button + chatTitleWrap exclusion, dashboard state attr, and copywriting redline', () => {
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
  const htmlSrc = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  const cssSrc = fs.readFileSync(path.join(__dirname, 'styles.css'), 'utf8');

  // 1. Copywriting redline across entire app.js (including comments)
  assert.equal(appSrc.includes('待确认'), false, 'app.js must NEVER contain 待确认 (even in comments)');
  assert.equal(appSrc.includes('出错'), false, 'app.js must NEVER contain 出错 (even in comments)');

  // 2. WS disconnected state stays non-clickable <span> (no data-act="focus-review")
  assert.ok(
    appSrc.includes(`<span class="status-badge header-state-pill needs_review"><span class="badge-dot" aria-hidden="true"></span><span>连接重连中</span></span>`),
    'WS disconnect state must remain non-clickable <span> without focus-review'
  );
  // Real needs_review renders clickable button with data-act="focus-review"
  assert.ok(
    appSrc.includes('<button type="button" class="status-badge header-state-pill needs_review is-clickable" data-act="focus-review"'),
    'real needs_review must render clickable focus-review button'
  );

  // 3. chatTitleWrap.onclick excludes [data-act="focus-review"] and calls stopPropagation + focusPendingReviewTarget(true)
  const titleWrapIdx = appSrc.indexOf('chatTitleWrap.onclick = e =>');
  const titleWrapSlice = appSrc.slice(titleWrapIdx, titleWrapIdx + 650);
  assert.ok(titleWrapSlice.includes('[data-act="focus-review"]'), 'chatTitleWrap must whitelist [data-act="focus-review"]');
  assert.ok(titleWrapSlice.includes('e.stopPropagation();') && titleWrapSlice.includes('focusPendingReviewTarget(true);'));

  // 4. Header dismiss button deduped when banner shows dismiss
  assert.ok(
    appSrc.includes('const bannerHasDismiss = Boolean(model && model.showDismiss);')
    && appSrc.includes("btnChatDismissState.classList.toggle('hidden', !canDismissActive || bannerHasDismiss);"),
    'header dismiss button must hide when review banner already renders dismiss action'
  );

  // 5. index.html mounts #chatReviewBanner between #fedTurnBanner and #chatBody
  const fedIdx = htmlSrc.indexOf('id="fedTurnBanner"');
  const revIdx = htmlSrc.indexOf('id="chatReviewBanner"');
  const bodyIdx = htmlSrc.indexOf('id="chatBody"');
  assert.ok(fedIdx > 0 && revIdx > fedIdx && bodyIdx > revIdx, '#chatReviewBanner must sit below #fedTurnBanner and above #chatBody');

  // 6. wave3_panels.js Command Dashboard urgent row emits data-dash-open-state for needs_review auto-focus
  const dashHtml = renderCommandDashboardHtml({
    host: { name: 'DevPC', connected: true, connState: 'ok' },
    tabs: [{
      wt_pid: 2001,
      conversation_id: 'conv-urgent-1',
      has_agy: true,
      run_state: 'needs_review',
      state_reason: '计划审批',
      title: '审批会话'
    }],
    conversations: [],
    recentLaunches: []
  });
  assert.ok(dashHtml.includes('data-dash-open-state="needs_review"'));

  // 7. styles.css defines review banner tokens, 44px mobile touch target, and pulse animation
  assert.ok(cssSrc.includes('--review-banner-bg:') && cssSrc.includes('.chat-review-banner-inner'));
  assert.ok(cssSrc.includes('.is-review-pulse') && cssSrc.includes('@keyframes reviewTargetPulse'));
  assert.ok(cssSrc.includes('.review-banner-btn') && cssSrc.includes('min-height: 44px;'));
});

test('REQ-3e11-578: viewport overlap visibility handles tall messages, dedups header dismiss toggle, and guards non-needs_review partial frames', () => {
  const viewport = { top: 0, bottom: 600, height: 600 };

  // 1. Tall message taller than viewport with >= 45% viewport overlap (500 >= 270) -> visible in place
  assert.equal(
    isElementRectVisibleInViewport({ top: -400, bottom: 500, height: 900 }, viewport),
    true
  );
  // Tall message showing only a thin corner (50 < 270) -> not visible
  assert.equal(
    isElementRectVisibleInViewport({ top: 550, bottom: 1400, height: 850 }, viewport),
    false
  );
  // Exact boundary (270 >= 270 -> true; 269 < 270 -> false)
  assert.equal(
    isElementRectVisibleInViewport({ top: -530, bottom: 270, height: 800 }, viewport),
    true
  );
  assert.equal(
    isElementRectVisibleInViewport({ top: -531, bottom: 269, height: 800 }, viewport),
    false
  );
  // Zero / invalid height -> false
  assert.equal(isElementRectVisibleInViewport({ top: 100, bottom: 100, height: 0 }, viewport), false);
  assert.equal(isElementRectVisibleInViewport({ top: 100, bottom: 200, height: 100 }, { top: 0, bottom: 0, height: 0 }), false);
  assert.equal(isElementRectVisibleInViewport(null, viewport), false);
  // Normal short message fully inside viewport -> true
  assert.equal(
    isElementRectVisibleInViewport({ top: 120, bottom: 200, height: 80 }, viewport),
    true
  );

  // 2. app.js delegates viewport check to isElementRectVisibleInViewport and removes duplicate renderChatHeader dismiss toggle
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
  assert.ok(appSrc.includes('return isElementRectVisibleInViewport('));
  const toggleMatches = appSrc.match(/btnChatDismissState\.classList\.toggle\('hidden', !canDismissActive \|\| bannerHasDismiss\);/g) || [];
  assert.equal(toggleMatches.length, 1, 'dismiss button dedup toggle must exist only once inside renderReviewBanner');

  // 3. store.js mergeChatFrame guards reviewKind/reviewTargetSeq when frame omits run_state under non-needs_review state
  const store = createInitialStore();
  const a = store.active;
  a.conversationId = 'conv-p2-guard';
  a.runState = 'idle';
  a.reviewKind = 'decision_text';
  a.reviewTargetSeq = 42;
  mergeChatFrame(a, {
    type: 'tail',
    conversation_id: 'conv-p2-guard',
    review_kind: 'plan_review',
    review_target_seq: 99,
    items: []
  });
  assert.equal(a.runState, 'idle');
  assert.equal(a.reviewKind, '');
  assert.equal(a.reviewTargetSeq, 0);

  // Under active needs_review, partial frame without run_state may still update review metadata
  a.runState = 'needs_review';
  mergeChatFrame(a, {
    type: 'tail',
    conversation_id: 'conv-p2-guard',
    review_kind: 'plan_review',
    review_target_seq: 99,
    items: []
  });
  assert.equal(a.reviewKind, 'plan_review');
  assert.equal(a.reviewTargetSeq, 99);
});

test('C1: promptsMatch and reconcileOptimisticPrompts reconcile human prompts merged with peer PING/REQ lines without false matches', () => {
  const human51 = '请先帮我排查一下刚刚那条人类消息为什么会被合并，然后顺便确认一下前端重复气泡的问题，先不要直接提交代码';
  assert.ok(human51.length < 64 && human51.length >= 45, 'test prompt must be shorter than 64-char truncation threshold');

  // 1. Trailing [PING ...] merged after human prompt
  const mergedTrailing = human51 + '\n[PING REQ-1827-13] 当前进展如何，是否阻塞？';
  assert.equal(promptsMatch(human51, mergedTrailing), true);

  // 2. Leading [PING ...] merged before human prompt
  const mergedLeading = '[PING REQ-1827-13] 当前进展如何，是否阻塞？\n' + human51;
  assert.equal(promptsMatch(human51, mergedLeading), true);

  // 3. Multi-line human prompt merged with [PING ...] (and whitespace variation)
  const multiHuman = '第一行：先看 agy_queue.go\n第二行：再看 store.js';
  assert.equal(
    promptsMatch(multiHuman, '[PING REQ-1827-13] 进展？\n第一行：先看  agy_queue.go\n第二行：再看 store.js'),
    true
  );

  // 4. ConPTY punctuation drop (missing em-dash) inside a merged line (>= 8 symbol-stripped chars)
  const punctHuman = '排查方案——确认 S1 与 S2 根因并补单测';
  assert.equal(
    promptsMatch(punctHuman, '[PING REQ-1827-13] 确认进展\n排查方案确认 S1 与 S2 根因并补单测'),
    true
  );

  // 5. Short reply ("好") merged with a peer protocol line reconciles, but NEVER false-matches unrelated multi-line docs
  assert.equal(promptsMatch('好', '[PING REQ-1827-13] 进展？\n好'), true);
  assert.equal(promptsMatch('好', '第一行需求说明\n好\n第三行总结'), false);
  assert.equal(promptsMatch('1', '选项列表：\n1\n2'), false);
  assert.equal(promptsMatch('ok', '步骤一\nok\n步骤二'), false);

  // 6. Substring inside a longer line must NOT false-match (must respect newline segment boundary)
  assert.equal(promptsMatch('不要直接提交代码', '说明文档\n请不要直接提交代码到主分支'), false);

  // 7. Pass 1a: immediate reconciliation for active sent prompt when CLI merged [PING ...] before or after
  const store1 = createInitialStore();
  const a1 = store1.active;
  a1.conversationId = 'conv-c1-pass1a';
  a1.initialized = true;
  a1.items = [{ seq: 10, role: 'assistant', content: '上一轮完成' }];
  const nowMs = Date.now();
  const opt1 = createOptimisticPrompt(a1, human51, '', nowMs);
  opt1.status = 'sent';
  opt1.sentAt = nowMs;
  a1.optimistic = [opt1];

  a1.items.push({ seq: 11, role: 'user', content: mergedLeading, created_at: new Date(nowMs + 1000).toISOString() });
  const changed1 = reconcileOptimisticPrompts(a1, { runState: 'running', nowMs: nowMs + 2000, allowTimeout: true });
  assert.equal(changed1, true);
  assert.equal(a1.optimistic.length, 0, 'Pass 1a must immediately reconcile merged leading-PING prompt');

  // 8. Pass 1b: self-heal an optimistic prompt that already degraded to unconfirmed before merged item arrived
  const store2 = createInitialStore();
  const a2 = store2.active;
  a2.conversationId = 'conv-c1-pass1b';
  a2.initialized = true;
  a2.items = [{ seq: 20, role: 'assistant', content: '上一轮完成' }];
  const opt2 = createOptimisticPrompt(a2, human51, '', nowMs);
  opt2.status = 'unconfirmed';
  opt2.sentAt = nowMs;
  opt2.error = '终端未确认收到该消息，请检查终端状态或点击重发';
  a2.optimistic = [opt2];

  a2.items.push({ seq: 21, role: 'user', content: mergedTrailing, created_at: new Date(nowMs + 13000).toISOString() });
  const changed2 = reconcileOptimisticPrompts(a2, { runState: 'idle', nowMs: nowMs + 14000, allowTimeout: true });
  assert.equal(changed2, true);
  assert.equal(a2.optimistic.length, 0, 'Pass 1b must self-heal unconfirmed bubble once merged user item appears');

  // 9. Performance guard: 400-line adversarial non-matching multi-line document + 120-line opt must complete in < 30ms
  const bigRealLines = [];
  for (let i = 0; i < 400; i++) {
    bigRealLines.push(`日志行_${i}——包含大量中英文与符号：abc_def_ghi_jkl_mno_${i}`);
  }
  const bigOptLines = [];
  for (let i = 0; i < 120; i++) {
    bigOptLines.push(`日志行_${i}——包含大量中英文与符号：abc_def_ghi_jkl_mno_${i}`);
  }
  bigOptLines[119] = '不匹配的尾行——触发完整滑窗遍历与符号预处理校验';
  const bigReal = bigRealLines.join('\n');
  const bigOpt = bigOptLines.join('\n');
  const t0 = performance.now();
  const matchedBig = promptsMatch(bigOpt, bigReal);
  const elapsedMs = performance.now() - t0;
  assert.equal(matchedBig, false);
  assert.ok(elapsedMs < 30, `400-line adversarial promptsMatch took ${elapsedMs.toFixed(2)}ms (want < 30ms)`);
});

test('RT3-Stage2: sidebar single-slot banner, inline member chip, dual-side folded roundtable cards, meeting room wiring, and CSS AA tokens', async () => {
  const { buildMessageNodeSpecs } = await import('./components.js');
  const htmlSrc = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
  const cssSrc = fs.readFileSync(path.join(__dirname, 'styles.css'), 'utf8');

  // 1. index.html exact slot placements
  const attnIdx = htmlSrc.indexOf('id="attentionBar"');
  const rtBannerIdx = htmlSrc.indexOf('id="sidebarRoundtableBanner"');
  const sbListIdx = htmlSrc.indexOf('id="sidebarList"');
  assert.ok(attnIdx > 0 && rtBannerIdx > attnIdx && sbListIdx > rtBannerIdx, '#sidebarRoundtableBanner must sit between #attentionBar and #sidebarList');
  assert.ok(htmlSrc.includes('id="btnChatRoundtableBadge"'), '#chatPillsRow must contain #btnChatRoundtableBadge');
  const stepIdx = htmlSrc.indexOf('id="rtStepperBar"');
  const seatIdx = htmlSrc.indexOf('id="roundtableSeatBar"');
  const queueIdx = htmlSrc.indexOf('id="rtQueueStatusSlot"');
  const speakIdx = htmlSrc.indexOf('id="roundtableSpeakingBar"');
  assert.ok(stepIdx > 0 && seatIdx > stepIdx, '#rtStepperBar must sit above #roundtableSeatBar');
  assert.ok(queueIdx > 0 && speakIdx > queueIdx, '#rtQueueStatusSlot must sit above #roundtableSpeakingBar');

  // 2. components.js renderSidebarHtml single-slot omitRoundtableList + inline member chip preserving primary urgent badge
  const store = createInitialStore();
  store.tabs = [
    {
      wt_pid: 201,
      conversation_id: 'aaaa1111-0000',
      has_agy: true,
      run_state: 'needs_review',
      title: '架构师会话',
      role: { role_id: 'arch', badge: '架构', color: 'indigo' },
      in_roundtable: true,
      active_roundtable_id: 'rt_stage2',
      roundtable_topic: '手机端字体方案',
      roundtable_round: 2,
      roundtable_max_rounds: 3,
      roundtable_seat_state: 'speaking',
      last_active_at: Date.now()
    }
  ];
  store.roundtables = [
    { roundtable_id: 'rt_stage2', topic: '手机端字体方案', status: 'RUNNING', current_round: 2, max_rounds: 3, seats: [{ seat_id: 's1' }, { seat_id: 's2' }] },
    { roundtable_id: 'rt_stage2_b', topic: '并发重构评审', status: 'RUNNING', current_round: 1, max_rounds: 3, seats: [{ seat_id: 's1' }, { seat_id: 's2' }] }
  ];
  const singleSlotSidebarHtml = renderSidebarHtml(store, { omitRoundtableList: true });
  assert.ok(!singleSlotSidebarHtml.includes('rt-sidebar-card'), 'single-slot sidebar mode must NOT stack legacy roundtable cards in #sidebarList');
  assert.ok(singleSlotSidebarHtml.includes('class="rt-member-chip"'), 'participating member must display inline 会议中 chip');
  assert.ok(singleSlotSidebarHtml.includes('data-rt-chip-act="open" data-rt-id="rt_stage2"'));
  assert.ok(singleSlotSidebarHtml.includes('status-badge needs_review'), 'primary 待处理 badge must NOT be replaced by 会议中 chip');

  // 3. components.js buildMessageNodeSpecs folds both user dispatch & assistant reply into theme-roundtable cards
  store.active.conversationId = 'aaaa1111-0000';
  store.active.boundPid = 201;
  store.active.initialized = true;
  store.active.items = [
    {
      seq: 1,
      role: 'user',
      content: '[RT-8398F71F-R1-S1] 【圆桌会议】\n议题：手机端字体档位方案\n请独立发表观点',
      roundtable_meta: {
        roundtable_id: 'rt_8398f71f',
        topic: '手机端字体档位方案',
        round: 1,
        max_rounds: 3,
        phase_label: '独立观点',
        kind: 'prompt',
        collapsed_by_default: true
      }
    },
    {
      seq: 2,
      role: 'assistant',
      content: '[DONE RT-8398F71F-R1-S1]\n建议提供紧凑/标准/大字三档，正文底线守住 13sp。',
      roundtable_meta: {
        roundtable_id: 'rt_8398f71f',
        topic: '手机端字体档位方案',
        round: 1,
        max_rounds: 3,
        phase_label: '独立观点',
        kind: 'reply',
        collapsed_by_default: true
      }
    },
    {
      seq: 3,
      role: 'user',
      content: '普通人类消息：顺便帮我看下测试结果'
    }
  ];
  const collapsedSpec = buildMessageNodeSpecs(store, new Map());
  const collapsedHtml = collapsedSpec.nodes.map(n => n.renderHtml()).join('\n');
  assert.equal((collapsedHtml.match(/peer-proto-card theme-roundtable/g) || []).length, 2, 'both user dispatch and assistant reply must fold into theme-roundtable cards');
  assert.ok(!collapsedHtml.includes('RT-8398F71F-R1-S1'), 'folded personal chat cards must leak zero machine tracking tokens');
  assert.ok(collapsedHtml.includes('data-open-roundtable-id="rt_8398f71f"'), 'folded card must include 进入圆桌 deep-link');
  assert.equal((collapsedHtml.match(/class="msg-row user"/g) || []).length, 1, 'only the real human prompt renders as .msg-row.user');

  // Expanding via expandedRoundtableMsgs toggles is-expanded
  store.ui.expandedRoundtableMsgs.add('proto_2');
  const expandedSpec = buildMessageNodeSpecs(store, new Map());
  const expandedHtml = expandedSpec.nodes.map(n => n.renderHtml()).join('\n');
  assert.ok(expandedHtml.includes('peer-proto-card theme-roundtable is-expanded'));

  // 4. app.js wiring guards & redlines
  assert.ok(appSrc.includes('resetHostRoundtableState(store, data.host_name)'), 'host switch must reset roundtable watermarks');
  assert.ok(appSrc.includes('renderSidebarHtml(store, { omitRoundtableList: true })'), 'app.js must enforce single-slot sidebar banner');
  assert.ok(appSrc.includes('renderRoundtableStepperHtml(rt)'), 'app.js must wire 3-step stepper bar');
  assert.ok(appSrc.includes('renderRoundtableQueueStatusBarHtml(rt)'), 'app.js must wire queue status bar');
  assert.ok(appSrc.includes('buildRoundtableFullMinutesMarkdown(rt)'), 'app.js must wire copy-full-minutes');
  assert.ok(appSrc.includes('handleRoundtableDecisionAction('), 'app.js must wire decision actions');
  assert.ok(appSrc.includes('ROUNDTABLE_DEFAULT_ROUNDS'), 'launch modal must default to ROUNDTABLE_DEFAULT_ROUNDS (3)');
  const openRtIdx = appSrc.indexOf('closest(\'[data-open-roundtable-id]\')');
  const protoHeadIdx = appSrc.indexOf('closest(\'.peer-proto-header, .peer-proto-rt-peek');
  assert.ok(openRtIdx > 0 && protoHeadIdx > openRtIdx, '[data-open-roundtable-id] must be intercepted BEFORE .peer-proto-header/.peer-proto-footer');
  assert.equal(appSrc.includes('待确认'), false);
  assert.equal(appSrc.includes('出错'), false);
  assert.equal(appSrc.includes('扇出'), false);

  // 5. styles.css Roundtable 3.0 tokens & selectors
  for (const needle of [
    '--rt3-indigo-fg:',
    '--rt3-done-fg:',
    '--rt3-vote-gap-bg:',
    '.rt-home-banner',
    '.rt-member-chip::after',
    '.rt-stepper-bar',
    '.rt-queue-status-bar',
    '.rt-vote-bar-gap',
    '.rt-disputed-card',
    '.peer-proto-card.theme-roundtable'
  ]) {
    assert.ok(cssSrc.includes(needle), 'styles.css missing required RT3 rule/token: ' + needle);
  }
});

test('RT3-Stage2-REWORK: mergeActiveRoundtableOverview clears stale precomputed fields, preserves DONE for unread banner, and includeQueueBar=false avoids duplicate stream status DOM', async () => {
  const {
    mergeActiveRoundtableOverview,
    computeHomeRoundtableBannerState,
    renderSidebarRoundtableBannerHtml,
    renderRoundtableMessagesHtml
  } = await import('./wave3_panels.js');
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
  const nowMs = Date.now();

  // (a) Precomputed overview from GET /api/agy/conversations merged with fresh WS frame (new seats/speak_queue/active_speaker_seat_id)
  const prevOverview = {
    roundtable_id: 'rt_live_merge',
    topic: '实时队列刷新验证',
    status: 'RUNNING',
    current_round: 1,
    max_rounds: 3,
    seat_count: 4,
    speaking_alias: '架构师',
    queued_count: 2,
    thinking_count: 1,
    updated_at_ms: nowMs - 5000
  };
  const wsRunningFrame = {
    roundtable_id: 'rt_live_merge',
    status: 'RUNNING',
    current_round: 2,
    max_rounds: 3,
    active_speaker_seat_id: 's2',
    speak_queue: ['s3'],
    seats: [
      { seat_id: 's1', alias: '架构师', state: 'replied' },
      { seat_id: 's2', alias: 'UI设计', state: 'speaking' },
      { seat_id: 's3', alias: '后端开发', state: 'queued_to_speak' },
      { seat_id: 's4', alias: '测试', state: 'thinking' }
    ],
    updated_at_ms: nowMs - 1000
  };
  const mergedRunning = mergeActiveRoundtableOverview(prevOverview, wsRunningFrame);
  assert.equal('speaking_alias' in mergedRunning, false, 'stale precomputed speaking_alias must be cleared');
  assert.equal('queued_count' in mergedRunning, false, 'stale precomputed queued_count must be cleared');
  assert.equal('thinking_count' in mergedRunning, false, 'stale precomputed thinking_count must be cleared');

  const runningBanner = computeHomeRoundtableBannerState({ overviews: [mergedRunning], nowMs });
  assert.equal(runningBanner.visible, true);
  assert.equal(runningBanner.mode, 'active');
  assert.equal(runningBanner.primary.speaking_alias, 'UI设计', 'banner must recompute active speaker from fresh seats');
  assert.equal(runningBanner.primary.queued_count, 1);
  assert.equal(runningBanner.primary.thinking_count, 1);
  assert.match(runningBanner.queueSummaryText, /@UI设计 正在发言/);
  assert.match(runningBanner.queueSummaryText, /1 人排队/);
  assert.match(runningBanner.queueSummaryText, /1 人思考中/);

  // (b) Background WS DONE preserves updated overview with fresh summary_card -> immediate emerald done_unread banner
  const wsDoneFrame = {
    roundtable_id: 'rt_live_merge',
    status: 'DONE',
    current_round: 3,
    max_rounds: 3,
    summary_card: {
      agreed_items: [{ proposal_id: 'P1', topic: '采用三档字号', outcome: 'agreed', approve_count: 4, total_voters: 4 }],
      disputed_items: [{ proposal_id: 'P2', topic: '紧凑档下限', outcome: 'disputed', approve_count: 2, reject_count: 1, reserve_count: 1, total_voters: 4 }]
    },
    updated_at_ms: nowMs
  };
  const mergedDone = mergeActiveRoundtableOverview(mergedRunning, wsDoneFrame);
  assert.equal('speaking_alias' in mergedDone, false);
  assert.equal('agreed_count' in mergedDone, false);
  const doneBanner = computeHomeRoundtableBannerState({ overviews: [mergedDone], seenMap: {}, dismissedMap: {}, nowMs });
  assert.equal(doneBanner.visible, true);
  assert.equal(doneBanner.mode, 'done_unread', 'DONE background roundtable must immediately trigger emerald unread conclusion banner');
  assert.match(doneBanner.queueSummaryText, /达成一致 1 项/);
  assert.match(doneBanner.queueSummaryText, /争议待拍板 1 项/);
  const doneBannerHtml = renderSidebarRoundtableBannerHtml(doneBanner);
  assert.ok(doneBannerHtml.includes('tone-done'));

  // STOPPED / TIMED_OUT must not trigger done_unread banner
  const mergedStopped = mergeActiveRoundtableOverview(mergedRunning, { status: 'STOPPED', updated_at_ms: nowMs });
  const stoppedBanner = computeHomeRoundtableBannerState({ overviews: [mergedStopped], nowMs });
  assert.equal(stoppedBanner.visible, false);
  const mergedTimeout = mergeActiveRoundtableOverview(mergedRunning, { status: 'TIMED_OUT', updated_at_ms: nowMs });
  const timeoutBanner = computeHomeRoundtableBannerState({ overviews: [mergedTimeout], nowMs });
  assert.equal(timeoutBanner.visible, false);

  // (c) includeQueueBar: false omits duplicate in-stream .rt-queue-status-bar and .rt-converging-pill
  const liveV3Rt = {
    schema_version: 3,
    roundtable_id: 'rt_dedup_bar',
    topic: '去重验证',
    status: 'RUNNING',
    current_round: 1,
    max_rounds: 3,
    active_speaker_seat_id: 's1',
    speak_queue: ['s2'],
    seats: [
      { seat_id: 's1', alias: '架构师', color_slot: 'indigo', state: 'speaking' },
      { seat_id: 's2', alias: 'UI设计', color_slot: 'sky', state: 'queued_to_speak' }
    ],
    messages: []
  };
  const withQueueHtml = renderRoundtableMessagesHtml(liveV3Rt);
  const withoutQueueHtml = renderRoundtableMessagesHtml(liveV3Rt, { includeQueueBar: false });
  assert.ok(withQueueHtml.includes('class="rt-queue-status-bar"'), 'default includeQueueBar=true must keep backward compatibility');
  assert.ok(!withoutQueueHtml.includes('class="rt-queue-status-bar"'), 'includeQueueBar=false must omit duplicate in-stream queue status bar');

  const convRt = { ...liveV3Rt, status: 'CONVERGING', round_phase: 'converging' };
  assert.ok(renderRoundtableMessagesHtml(convRt).includes('class="rt-converging-pill"'));
  assert.ok(!renderRoundtableMessagesHtml(convRt, { includeQueueBar: false }).includes('class="rt-converging-pill"'));

  // app.js wiring guards
  assert.ok(appSrc.includes('mergeActiveRoundtableOverview('), 'app.js must use mergeActiveRoundtableOverview');
  assert.ok(appSrc.includes('includeQueueBar: false'), 'app.js renderRoundtableStreamDom must pass includeQueueBar: false');
  assert.ok(appSrc.includes("syncClearTabsForEndedRoundtable(id, 'DONE')"), 'handleRoundtableUpdatedEvent must pass DONE status so activeRoundtables preserves DONE overview');
});
