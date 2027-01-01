import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  W3_SVG_CMD_DASHBOARD,
  W3_SVG_CMD_WORKSPACE,
  W3_SVG_DOCTOR_SHIELD,
  W3_SVG_DOCTOR_PASS,
  W3_SVG_DOCTOR_WARN,
  W3_SVG_DOCTOR_FAIL,
  W3_SVG_ROUNDTABLE,
  W3_SVG_ROUNDTABLE_STOP,
  W3_SVG_TABLE_EXPAND,
  W3_SVG_FED_BRIDGE,
  computeStatusFilterCounts,
  isStatusFilterMatch,
  renderFourStateAttentionBarHtml,
  computeCommandDashboardModel,
  renderCommandDashboardHtml,
  DOCTOR_CHECK_ORDER,
  normalizeDoctorReport,
  countSafeFixableChecks,
  mapDoctorError,
  renderDoctorModalBodyHtml,
  renderDoctorModalFooterHtml,
  validateRoundtableDraft,
  extractRoundtableMentionCandidates,
  renderRoundtableSeatBarHtml,
  renderRoundtableSpeakingBarHtml,
  renderRoundtableMessagesHtml,
  renderRoundtableSummaryCardHtml,
  buildRoundtableAdoptDraft,
  categorizeToolName,
  buildToolGroupThreeSegmentSummary,
  sortToolsErrorsFirst,
  formatThinkingDurationSec,
  formatThinkingElapsedSec,
  extractThinkingPeekText,
  serializeTableMatrixToCsv,
  serializeTableMatrixToMarkdown,
  formatFedApprovalCountdown,
  mapFedApprovalDecideError,
  renderFedApprovalsHtml
} from './wave3_panels.js';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

test('W3-A: 4-state attention bar hides completely when counts are zero and supports orthogonal toggle', () => {
  const emptyStore = {
    tabs: [{ wt_pid: 1, has_agy: true, run_state: 'idle' }],
    statusFilter: ''
  };
  assert.equal(renderFourStateAttentionBarHtml(emptyStore), '');

  const busyStore = {
    tabs: [
      { wt_pid: 1, has_agy: true, run_state: 'needs_review' },
      { wt_pid: 2, has_agy: true, run_state: 'running' },
      { wt_pid: 3, has_agy: true, run_state: 'running' },
      { wt_pid: 4, has_agy: true, run_state: 'error' },
      { wt_pid: 5, has_agy: false, run_state: 'idle' }
    ],
    statusFilter: 'running'
  };
  const counts = computeStatusFilterCounts(busyStore.tabs);
  assert.deepEqual(counts, { needs_review: 1, running: 2, error: 1, online: 5 });
  assert.equal(isStatusFilterMatch(busyStore.tabs[1], 'running'), true);
  assert.equal(isStatusFilterMatch(busyStore.tabs[0], 'running'), false);
  // P1-3: 'urgent' filter matches both needs_review and error
  assert.equal(isStatusFilterMatch(busyStore.tabs[0], 'urgent'), true);
  assert.equal(isStatusFilterMatch(busyStore.tabs[3], 'urgent'), true);
  assert.equal(isStatusFilterMatch(busyStore.tabs[1], 'urgent'), false);
  const urgentBarHtml = renderFourStateAttentionBarHtml({ ...busyStore, statusFilter: 'urgent' });
  assert.match(urgentBarHtml, /data-attn-clear="1"/);

  const html = renderFourStateAttentionBarHtml(busyStore);
  assert.match(html, /待处理.*1/);
  assert.match(html, /运行中.*2/);
  assert.match(html, /异常.*1/);
  assert.match(html, /data-attn-clear="1"/);
  assert.match(html, /attention-chip running active/);
});

test('W3-A: Live Command Dashboard aggregates urgent queue (max 3 + overflow), workspaces (max 4), and escapes XSS', () => {
  const store = {
    host: { name: '<img src=x onerror=alert(1)>DevHost', connState: 'ok' },
    recentLaunches: [{ command: 'agx', args: '--fast' }],
    tabs: [
      { wt_pid: 11, conversation_id: 'aaaa1111-0000', has_agy: true, run_state: 'needs_review', alias: '架构师', title: '确认审批<script>', state_reason: '等待授权', cwd: '/workspace/proj-a', provider: 'agy', last_active_at: 5000 },
      { wt_pid: 12, conversation_id: 'bbbb2222-0000', has_agy: true, run_state: 'needs_review', title: '第二项待批', cwd: '/workspace/proj-b', provider: 'claude', last_active_at: 4000 },
      { wt_pid: 13, conversation_id: 'cccc3333-0000', has_agy: true, run_state: 'error', title: '构建报错', cwd: '/workspace/proj-c', provider: 'codex', last_active_at: 3000 },
      { wt_pid: 14, conversation_id: 'dddd4444-0000', has_agy: true, run_state: 'error', title: '第四项异常', cwd: '/workspace/proj-d', provider: 'pi', last_active_at: 2000 },
      { wt_pid: 15, conversation_id: 'eeee5555-0000', has_agy: true, run_state: 'running', title: '运行任务', cwd: '/workspace/proj-e', provider: 'agy', last_active_at: 1000 }
    ],
    conversations: []
  };
  const model = computeCommandDashboardModel(store);
  assert.equal(model.urgentAll.length, 4);
  assert.equal(model.urgentItems.length, 3);
  assert.equal(model.urgentOverflow, 1);
  assert.equal(model.workspaces.length, 4);
  assert.equal(model.workspaces[0].name, 'proj-a');

  const html = renderCommandDashboardHtml(store);
  assert.ok(!html.includes('<img src=x'), 'must escape host name XSS');
  assert.ok(!html.includes('<script>'), 'must escape title XSS');
  assert.match(html, /查看全部 4 条待处理/);
  assert.match(html, /proj-a/);
});

test('W3-B: Doctor report normalizes fixed 5-check order, filters safe/temp-web fixes, and escapes XSS', () => {
  const raw = {
    ok: true,
    overall_status: 'warn',
    app_version: 'v1.2.0',
    os: 'windows',
    arch: 'amd64',
    duration_ms: 312,
    checks: [
      { id: 'terminal_and_cache', title: '终端缓存', status: 'warn', summary: '1 僵尸会话', fixable: true, fix_action_id: 'prune_dead_sessions', fix_label: '清理僵尸', fix_risk: 'safe' },
      { id: 'daemon_runtime', title: '守护进程', status: 'error', summary: '需重启<svg/onload=alert(1)>', fixable: true, fix_action_id: 'restart_daemon_task', fix_label: '重启计划任务', fix_risk: 'confirm' },
      { id: 'hooks_and_guards', title: 'Hook 护栏', status: 'warn', summary: '1 死进程锁', fixable: true, fix_action_id: 'prune_stale_locks', fix_label: '清理残锁', fix_risk: 'safe' },
      { id: 'network_relay', title: '中转隧道', status: 'ok', summary: '已连通', fixable: false },
      { id: 'voice_pipeline', title: '语音链路', status: 'ok', summary: '正常', fixable: false }
    ]
  };
  const norm = normalizeDoctorReport(raw);
  assert.deepEqual(norm.checks.map(c => c.id), DOCTOR_CHECK_ORDER);
  // Local mode: prune_dead_sessions + prune_stale_locks are safe (2); restart_daemon_task is confirm (excluded).
  assert.equal(countSafeFixableChecks(norm, { isTempWeb: false }), 2);
  // Temp Web mode: only prune_stale_locks is allowed from the safe set (1).
  assert.equal(countSafeFixableChecks(norm, { isTempWeb: true }), 1);

  const htmlLocal = renderDoctorModalBodyHtml({ report: norm, isTempWeb: false });
  assert.ok(!htmlLocal.includes('<svg/onload='), 'must escape summary XSS');
  assert.match(htmlLocal, /一键自愈安全项（2 项）/);
  assert.match(htmlLocal, /复制脱敏诊断包/);

  const htmlTemp = renderDoctorModalBodyHtml({ report: norm, isTempWeb: true, omitFooter: true });
  assert.match(htmlTemp, /仅限本机或手机操作/);
  assert.match(htmlTemp, /1 项可一键修复/);
  assert.ok(!htmlTemp.includes('doc-footer-bar'));
  const footTemp = renderDoctorModalFooterHtml({ report: norm, isTempWeb: true });
  assert.match(footTemp, /一键自愈安全项（1 项）/);

  assert.equal(mapDoctorError({ status: 403, data: { code: 'forbidden_in_temp_web' } }).code, 'forbidden_in_temp_web');
  assert.equal(mapDoctorError({ status: 404 }).code, 'unsupported');
});

test('W3-C: Roundtable draft validation enforces 2..5 seats, 1..3 rounds, mention extraction, and XSS-safe multi-voice UI', () => {
  assert.equal(validateRoundtableDraft({ topic: '评审', selectors: ['@A'], maxRounds: 2 }).ok, false);
  assert.equal(validateRoundtableDraft({ topic: '评审', selectors: ['@A', '@B', '@C', '@D', '@E', '@F'], maxRounds: 2 }).ok, false);
  assert.equal(validateRoundtableDraft({ topic: '评审', selectors: ['@A', '@B'], maxRounds: 4 }).ok, false);
  const okDraft = validateRoundtableDraft({ topic: '评审状态机', selectors: ['@架构师', '@架构师', '@安全官'], maxRounds: 2, mode: 'review' });
  assert.equal(okDraft.ok, true);
  assert.deepEqual(okDraft.payload.selectors, ['@架构师', '@安全官']);
  assert.equal(okDraft.payload.max_rounds, 2);

  // P0-X1: Remote Web enforces <=2 seats and <=1 round for both temp & trust sessions
  assert.equal(validateRoundtableDraft({ topic: '评审', selectors: ['@A', '@B', '@C'], maxRounds: 1, isRemoteWeb: true }).ok, false);
  assert.equal(validateRoundtableDraft({ topic: '评审', selectors: ['@A', '@B'], maxRounds: 2, isRemoteWeb: true }).ok, false);
  const okRemoteDraft = validateRoundtableDraft({ topic: '评审', selectors: ['@A', '@B'], maxRounds: 1, isRemoteWeb: true });
  assert.equal(okRemoteDraft.ok, true);
  assert.equal(okRemoteDraft.payload.max_rounds, 1);

  const mockStore = {
    tabs: [
      { wt_pid: 101, has_agy: true, conversation_id: '7693abcd-0000', alias: '架构师', role: { badge: '架构师', color: 'indigo' } },
      { wt_pid: 102, has_agy: true, conversation_id: '3e11abcd-0000', alias: '老A', role: { badge: '统筹', color: 'amber' } }
    ]
  };
  const cands = extractRoundtableMentionCandidates('请 @架构师 和 @老A 评审这个并发改动', mockStore);
  assert.equal(cands.length, 2);

  const rt = {
    roundtable_id: 'rt_test01',
    topic: '评审 <script>alert(1)</script> 并发锁',
    mode: 'review',
    status: 'RUNNING',
    current_round: 1,
    max_rounds: 2,
    round_deadline_ms: Date.now() + 95000,
    seats: [
      { seat_id: 's1', alias: '架构师', role_badge: '架构师', color_slot: 'indigo', state: 'replied', reply_count: 1 },
      { seat_id: 's2', alias: '安全官', role_badge: '安全官', color_slot: 'coral', state: 'thinking', host_handle: 'mac-mini' }
    ],
    messages: [
      { msg_id: 'm1', round: 1, seat_id: 's1', alias: '架构师', role_badge: '架构师', color_slot: 'indigo', kind: 'opinion', content: '同意两阶段 **action_hash** 防 TOCTOU' },
      { msg_id: 'm2', round: 1, kind: 'system', content: '@安全官 正在核验中' },
      { msg_id: 'm3', round: 1, kind: 'summary', content: '后端自动收敛摘要文本' }
    ],
    summary_card: {
      consensus: ['一致同意采用 action_hash'],
      divergences: [{
        point: '首轮是否放行',
        positions: [
          { seat: '@架构师', color_slot: 'indigo', stance: '禁止首轮放行' },
          { seat: '@安全官', color_slot: 'coral', stance: '需二次确认' }
        ]
      }],
      decisions_needed: ['确认默认 180s 超时'],
      recommended_next_action: '锁定契约进入研发',
      generated_by: 'rule_fallback'
    }
  };

  const seatHtml = renderRoundtableSeatBarHtml(rt);
  assert.match(seatHtml, /第 1\/2 轮/);
  assert.match(seatHtml, /暂停全员/);
  assert.match(seatHtml, /总结共识/);
  assert.match(seatHtml, /@mac-mini/);

  const speakHtml = renderRoundtableSpeakingBarHtml(rt);
  assert.match(speakHtml, /@安全官 思考中/);
  assert.match(speakHtml, /@架构师 已回复/);

  const msgHtml = renderRoundtableMessagesHtml(rt);
  assert.ok(!msgHtml.includes('<script>alert(1)'), 'must escape roundtable topic XSS');
  assert.ok(!msgHtml.includes('>席位<'), 'P0-2: must skip kind=summary when summary_card exists');
  assert.ok(!msgHtml.includes('后端自动收敛摘要文本'), 'P0-2: duplicate summary message must not render');
  const msgHtmlNoCard = renderRoundtableMessagesHtml({ ...rt, summary_card: null });
  assert.match(msgHtmlNoCard, /rt-system-pill">后端自动收敛摘要文本/);
  assert.match(msgHtml, /role-color-indigo/);
  assert.match(msgHtml, /规则要点提取/);
  assert.match(msgHtml, /采纳共识并填入输入框/);

  const sumHtml = renderRoundtableSummaryCardHtml(rt);
  assert.match(sumHtml, /进入下一轮（第 2 轮）/);

  const adopt = buildRoundtableAdoptDraft(rt);
  assert.match(adopt, /一致同意采用 action_hash/);
  assert.match(adopt, /锁定契约进入研发/);
});

test('W3-D: Tool 3-segment summary, error-first sorting, Thinking peek, Table CSV/MD export, and Fed M3.5 approval card', () => {
  assert.equal(categorizeToolName('read_file'), 'read');
  assert.equal(categorizeToolName('edit_file'), 'edit');
  assert.equal(categorizeToolName('run_command'), 'cmd');
  assert.equal(categorizeToolName('custom_mcp_ping'), 'other');

  const tools = [
    { name: 'read_file', status: 'done' },
    { name: 'grep_search', status: 'done' },
    { name: 'edit_file', status: 'done' },
    { name: 'run_command', status: 'error', exit_code: 1 },
    { name: 'read_file', status: 'done' }
  ];
  const summary = buildToolGroupThreeSegmentSummary(tools);
  assert.equal(summary.text, '读文件 3 · 改代码 1 · 跑命令 1');
  assert.equal(summary.errCount, 1);
  assert.equal(summary.allSuccess, false);

  const sorted = sortToolsErrorsFirst(tools);
  assert.equal(sorted[0].tool.name, 'run_command');
  assert.equal(sorted[0].origIdx, 3);

  assert.equal(formatThinkingDurationSec({ thinking_ms: 14200 }), '14s');
  assert.equal(formatThinkingDurationSec({ duration_ms: 75000 }), '1m 15s');
  assert.equal(formatThinkingDurationSec({}, 9200), '9s');
  assert.equal(formatThinkingElapsedSec(10000, 16500), '6s');
  assert.equal(extractThinkingPeekText('l1\nl2\nl3\nl4\nl5', 3), 'l3\nl4\nl5');

  const csv = serializeTableMatrixToCsv(
    ['列A', '列,B', '公式1', '公式2', '公式3', '公式4', '前导Tab', '负数'],
    [['hello "world"', 'a\nb', '=CMD|\' /C calc\'!A0', '+1+1', '-cmd()', '@SUM(1,2)', '\t=1+2', '-42.5']]
  );
  assert.equal(
    csv,
    '列A,"列,B",公式1,公式2,公式3,公式4,前导Tab,负数\r\n"hello ""world""","a\nb",\'=CMD|\' /C calc\'!A0,\'+1+1,\'-cmd(),"\'@SUM(1,2)",\'\t=1+2,-42.5'
  );
  const md = serializeTableMatrixToMarkdown(['A', 'B'], [['1|2', '3']]);
  assert.equal(md, '| A | B |\n| --- | --- |\n| 1\\|2 | 3 |');

  const cd = formatFedApprovalCountdown(Date.now() + 25000);
  assert.equal(cd.expired, false);
  assert.equal(cd.urgent, true);

  const lbErr = mapFedApprovalDecideError({ status: 403, data: { code: 'forbidden_loopback_token' } });
  assert.equal(lbErr.isLoopbackBlocked, true);
  assert.match(lbErr.message, /手机 App/);

  // P1-X2: action_hash_mismatch vs turn_inactive vs ui_nonce_expired distinct error mapping
  const hashErr = mapFedApprovalDecideError({ status: 409, data: { code: 'action_hash_mismatch' } });
  assert.match(hashErr.message, /审批指纹/);
  const turnErr = mapFedApprovalDecideError({ status: 409, data: { code: 'turn_inactive' } });
  assert.match(turnErr.message, /受控回合已结束/);
  assert.ok(!turnErr.message.includes('审批指纹'), 'turn_inactive must not be mislabeled as hash mismatch');
  const nonceErr = mapFedApprovalDecideError({ status: 403, data: { code: 'ui_nonce_expired' } });
  assert.equal(nonceErr.needsReload, true);
  assert.match(nonceErr.message, /刷新页面/);

  const fbMap = new Map([['fa_12345678', { kind: 'error', isLoopbackBlocked: true, message: lbErr.message }]]);
  const apHtml = renderFedApprovalsHtml([
    {
      approval_id: 'fa_12345678',
      from_host_handle: 'linux-ci',
      req_id: 'REQ-99',
      action_hash: 'abcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890',
      command_preview: 'rm -rf <script>bad</script>',
      expires_at_ms: Date.now() + 120000
    }
  ], { feedbackById: fbMap });
  assert.ok(!apHtml.includes('<script>bad'), 'must escape command preview XSS');
  assert.match(apHtml, /#abcdef12/);
  assert.match(apHtml, /批准此单次执行/);
  assert.match(apHtml, /安全策略禁止普通本地令牌自审批/);

  // P0-X2: Remote Web renders approval cards as read-only without clickable approve/deny buttons
  const remoteApHtml = renderFedApprovalsHtml([
    {
      approval_id: 'fa_remote01',
      from_host_handle: 'linux-ci',
      req_id: 'REQ-100',
      action_hash: 'abcdef1234567890',
      command_preview: 'git status',
      expires_at_ms: Date.now() + 120000
    }
  ], { isRemoteWeb: true });
  assert.ok(!remoteApHtml.includes('data-fed-ap-act="approve"'), 'remote web must hide approve button');
  assert.ok(!remoteApHtml.includes('data-fed-ap-act="deny"'), 'remote web must hide deny button');
  assert.match(remoteApHtml, /公网网页仅支持只读查看/);

  // P1-10: Approved 120s one-time ticket banner persists even after server removes pending approval ID
  const retainedFb = new Map([['fa_ok99', {
    kind: 'approved',
    message: '已签发一次性票据（120s 有效），等待远端重试完全一致命令',
    expiresAtMs: Date.now() + 100000,
    fromHostHandle: 'mac-mini',
    reqId: 'REQ-88',
    actionHash: '1122334455667788',
    commandPreview: 'git push'
  }]]);
  const retainedHtml = renderFedApprovalsHtml([], { feedbackById: retainedFb });
  assert.match(retainedHtml, /已签发一次性票据（120s 有效）/);
  assert.match(retainedHtml, /@mac-mini/);
});

test('Wave 3 Hygiene: all 10 monochrome 24x24 SVGs are valid and touched Web files contain zero bare color emojis', () => {
  const icons = [
    W3_SVG_CMD_DASHBOARD,
    W3_SVG_CMD_WORKSPACE,
    W3_SVG_DOCTOR_SHIELD,
    W3_SVG_DOCTOR_PASS,
    W3_SVG_DOCTOR_WARN,
    W3_SVG_DOCTOR_FAIL,
    W3_SVG_ROUNDTABLE,
    W3_SVG_ROUNDTABLE_STOP,
    W3_SVG_TABLE_EXPAND,
    W3_SVG_FED_BRIDGE
  ];
  for (const svg of icons) {
    assert.match(svg, /^<svg\b[^>]*viewBox="0 0 24 24"[^>]*aria-hidden="true">/);
  }
  const colorEmojiRe = /[\u{1F300}-\u{1FAFF}]/u;
  for (const fname of ['wave3_panels.js', 'components.js', 'fed.js', 'api.js', 'store.js', 'index.html']) {
    const content = fs.readFileSync(path.join(__dirname, fname), 'utf8');
    assert.equal(colorEmojiRe.test(content), false, fname + ' must not contain bare color emojis');
  }
});

test('P1-W2: entering roundtable clears active highlight on regular session cards in sidebar', async () => {
  const { renderSidebarHtml } = await import('./components.js');
  const baseStore = {
    globalSearch: { query: '', hits: [], loading: false },
    prefs: { dynamicSort: false },
    stabilizer: { sortTabs: list => list.slice(), sortHistory: list => list.slice() },
    tabs: [
      { wt_pid: 101, conversation_id: 'aaaa1111-0000', has_agy: true, run_state: 'idle', title: '普通对话A', last_active_at: 2000 }
    ],
    conversations: [],
    roundtables: [
      { roundtable_id: 'rt_w2', topic: '架构圆桌', status: 'RUNNING', current_round: 1, max_rounds: 2, mode: 'review', seats: [{ seat_id: 's1' }, { seat_id: 's2' }] }
    ],
    active: { conversationId: 'aaaa1111-0000', boundPid: 101 },
    activeRoundtable: { roundtable_id: 'rt_w2' },
    roleFilter: '',
    statusFilter: '',
    ui: { pendingAttachments: new Map() },
    hiddenHistory: new Set(),
    historyVisibleLimit: 8
  };
  const rtHtml = renderSidebarHtml(baseStore);
  assert.match(rtHtml, /class="rt-sidebar-card selected"/, 'roundtable card must be highlighted');
  assert.ok(!/class="conv-card[^"]*selected/.test(rtHtml), 'regular session card must NOT stay highlighted in roundtable mode');

  const chatHtml = renderSidebarHtml({ ...baseStore, activeRoundtable: null });
  assert.ok(!/class="rt-sidebar-card selected"/.test(chatHtml), 'roundtable card must not be highlighted after exiting');
  assert.match(chatHtml, /class="conv-card[^"]*selected/, 'regular session card highlight must restore after exiting roundtable');
});
