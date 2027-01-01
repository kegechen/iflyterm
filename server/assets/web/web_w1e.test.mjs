import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  createInitialStore,
  mergeChatFrame,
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
import { buildQuotedPrompt, formatTimeDividerLabel } from './markdown.js';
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
  buildMessageNodeSpecs
} from './components.js';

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
