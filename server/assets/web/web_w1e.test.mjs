import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { createInitialStore, mergeChatFrame } from './store.js';
import { buildQuotedPrompt, formatTimeDividerLabel } from './markdown.js';
import {
  formatMessageBubbleClock,
  formatClockWithSeconds,
  classifyMetricLevel,
  formatBytesGB,
  formatHostUptime,
  renderHostStatusPopoverHtml,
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
