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
  W3_SVG_ROUNDTABLE_SEND,
  W3_SVG_ROUNDTABLE_COPY,
  W3_SVG_ROUNDTABLE_RETRY,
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
  extractRoundtableTargetSeats,
  formatRoundtableElapsed,
  getRoundtablePhaseMeta,
  getRoundtableSeatStateMeta,
  renderRoundtableHeaderPhaseHtml,
  renderRoundtableSeatBarHtml,
  renderRoundtableSpeakingBarHtml,
  renderRoundtableDockCtrlHtml,
  renderRoundtableDockNoticeHtml,
  renderRoundtableDockMentionPickerHtml,
  renderRoundtableMessagesHtml,
  renderRoundtableSummaryCardHtml,
  getRoundtableInterjectGuard,
  isRoundtableBusinessNotFound,
  mapRoundtableInterjectError,
  stripRoundtableDoneReceiptPrefix,
  deriveRoundtableMessageMeta,
  buildRoundtableAdoptDraft,
  buildRoundtableSummaryMarkdown,
  buildRoundtableDivergencePrompt,
  mergeRoundtableUpdateFrame,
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

test('W3-C: Roundtable 2.0 draft validation, 5-state phase pills, 7-state avatars, stances, three-segment summary, interject guards, and event_seq dedup', () => {
  // 1. Draft validation (local defaults auto_advance/auto_converge=true; remote web enforces <=2 seats, <=1 round, auto=false)
  assert.equal(validateRoundtableDraft({ topic: '评审', selectors: ['@A'], maxRounds: 2 }).ok, false);
  assert.equal(validateRoundtableDraft({ topic: '评审', selectors: ['@A', '@B', '@C', '@D', '@E', '@F'], maxRounds: 2 }).ok, false);
  assert.equal(validateRoundtableDraft({ topic: '评审', selectors: ['@A', '@B'], maxRounds: 4 }).ok, false);
  const okDraft = validateRoundtableDraft({ topic: '评审状态机', selectors: ['@架构师', '@架构师', '@安全官'], maxRounds: 2, mode: 'review' });
  assert.equal(okDraft.ok, true);
  assert.deepEqual(okDraft.payload.selectors, ['@架构师', '@安全官']);
  assert.equal(okDraft.payload.max_rounds, 2);
  assert.equal(okDraft.payload.auto_advance, true);
  assert.equal(okDraft.payload.auto_converge, true);

  assert.equal(validateRoundtableDraft({ topic: '评审', selectors: ['@A', '@B', '@C'], maxRounds: 1, isRemoteWeb: true }).ok, false);
  assert.equal(validateRoundtableDraft({ topic: '评审', selectors: ['@A', '@B'], maxRounds: 2, isRemoteWeb: true }).ok, false);
  const okRemoteDraft = validateRoundtableDraft({ topic: '评审', selectors: ['@A', '@B'], maxRounds: 1, isRemoteWeb: true });
  assert.equal(okRemoteDraft.ok, true);
  assert.equal(okRemoteDraft.payload.max_rounds, 1);
  assert.equal(okRemoteDraft.payload.auto_advance, false);
  assert.equal(okRemoteDraft.payload.auto_converge, false);

  const mockStore = {
    tabs: [
      { wt_pid: 101, has_agy: true, conversation_id: '7693abcd-0000', alias: '架构师', role: { badge: '架构师', color: 'indigo' } },
      { wt_pid: 102, has_agy: true, conversation_id: '3e11abcd-0000', alias: '老A', role: { badge: '统筹', color: 'amber' } }
    ]
  };
  const cands = extractRoundtableMentionCandidates('请 @架构师 和 @老A 评审这个并发改动', mockStore);
  assert.equal(cands.length, 2);

  // 2. 5-state phase pills (+ STOPPED / TIMED_OUT + legacy v1 fallback without round_phase)
  assert.equal(getRoundtablePhaseMeta({ status: 'RUNNING', round_phase: 'initial_opinions', current_round: 1 }).label, '第 1 轮 · 各抒己见');
  assert.equal(getRoundtablePhaseMeta({ status: 'RUNNING', round_phase: 'cross_debate', current_round: 2 }).label, '第 2 轮 · 互评交锋');
  assert.equal(getRoundtablePhaseMeta({ status: 'RUNNING', round_phase: 'followup', current_round: 3 }).label, '第 3 轮 · 追问续聊');
  assert.equal(getRoundtablePhaseMeta({ status: 'CONVERGING' }).label, '正在收敛结论…');
  assert.equal(getRoundtablePhaseMeta({ status: 'DONE' }).label, '已收敛 · 待你决策');
  assert.equal(getRoundtablePhaseMeta({ status: 'STOPPED' }).label, '已暂停');
  assert.equal(getRoundtablePhaseMeta({ status: 'TIMED_OUT' }).label, '部分超时');
  // Legacy v1 fallback (no round_phase)
  assert.equal(getRoundtablePhaseMeta({ status: 'RUNNING', current_round: 2 }).tone, 'cross_debate');
  const headerPhaseHtml = renderRoundtableHeaderPhaseHtml({ roundtable_id: 'rt_p1', status: 'RUNNING', round_phase: 'cross_debate', current_round: 2 });
  assert.match(headerPhaseHtml, /第 2 轮 · 互评交锋/);
  assert.match(headerPhaseHtml, /data-rt-act="exit"/);

  // 3. 7-state seat avatar chips
  const all7Seats = [
    { seat_id: 's1', alias: '架构师', role_badge: '架构师', color_slot: 'indigo', state: 'replied', provider: 'claude', reply_count: 2 },
    { seat_id: 's2', alias: '安全官', role_badge: '安全官', color_slot: 'coral', state: 'thinking', host_handle: 'mac-mini', provider: 'codex' },
    { seat_id: 's3', alias: '后端开发', color_slot: 'emerald', state: 'queued', provider: 'agy' },
    { seat_id: 's4', alias: '运维专家', color_slot: 'sky', state: 'failed', error_reason: '目标会话忙碌' },
    { seat_id: 's5', alias: '测试工程师', color_slot: 'amber', state: 'timed_out' },
    { seat_id: 's6', alias: '产品', color_slot: 'violet', state: 'skipped' },
    { seat_id: 's7', alias: '前端', color_slot: 'teal', state: 'pending' }
  ];
  for (const st of ['replied', 'thinking', 'queued', 'failed', 'timed_out', 'skipped', 'pending']) {
    assert.equal(getRoundtableSeatStateMeta({ state: st }).state, st);
  }

  const nowMs = Date.now();
  const rt = {
    roundtable_id: 'rt_test02',
    topic: '评审 <script>alert(1)</script> 并发锁',
    mode: 'review',
    status: 'RUNNING',
    round_phase: 'cross_debate',
    current_round: 2,
    max_rounds: 2,
    round_deadline_ms: nowMs + 95000,
    seats: all7Seats,
    messages: [
      { msg_id: 'm1', round: 1, seat_id: 's1', alias: '架构师', role_badge: '架构师', color_slot: 'indigo', kind: 'opinion', content: '建议数据库唯一索引加 5 秒 Redis 键防瞬时风暴' },
      {
        msg_id: 'm2',
        round: 2,
        seat_id: 's2',
        alias: '安全官',
        role_badge: '安全官',
        color_slot: 'coral',
        kind: 'rebuttal',
        content: '同意唯一索引兜底',
        structured_sections: {
          agrees: ['认同 @架构师 的唯一索引兜底方案'],
          disagrees: ['反对 @架构师 一期上 Redis，当前 QPS 不高保留意见'],
          additions: ['入口须先验签再查库']
        }
      },
      { msg_id: 'm3', round: 2, seat_id: 's3', alias: '后端开发', color_slot: 'emerald', kind: 'rebuttal', content: '纯文本降级发言，不含结构化分段' },
      { msg_id: 'm4', round: 2, kind: 'user_interject', content: '补充背景：<img src=x onerror=alert(1)>优先简单稳定' },
      { msg_id: 'm5', round: 1, kind: 'summary', content: '第 1 轮历史小结保留在时间线' },
      { msg_id: 'm6', round: 2, kind: 'summary', content: '当前轮重复摘要文本' },
      { msg_id: 'm7', round: 2, kind: 'system', content: '@运维专家 第 2 轮投递失败' }
    ],
    summary_card: {
      consensus: ['数据库唯一索引 + 状态机条件更新'],
      dissents: [
        { seat: '@架构师', color_slot: 'indigo', point: '是否一期引入 5 秒 Redis', reason: '担心大促重试风暴' }
      ],
      divergences: [
        {
          point: '超时阈值设定',
          positions: [
            { seat: '@安全官', color_slot: 'coral', stance: '严格 120s' }
          ]
        }
      ],
      decisions_needed: ['确认是否暂不上 Redis'],
      recommended_next_action: '先落地 DB 唯一索引并加监控',
      generated_by: 'rule_fallback'
    }
  };

  const seatHtml = renderRoundtableSeatBarHtml(rt, nowMs);
  assert.match(seatHtml, /rt-avatar sm role-color-indigo/);
  assert.match(seatHtml, /rt-avatar-dot state-queued/);
  assert.match(seatHtml, /rt-avatar-dot state-thinking/);
  assert.match(seatHtml, /rt-avatar-dot state-replied/);
  assert.match(seatHtml, /rt-avatar-dot state-failed/);
  assert.match(seatHtml, /rt-avatar-dot state-timed_out/);
  assert.match(seatHtml, /rt-avatar-dot state-skipped/);
  assert.match(seatHtml, /rt-avatar-dot state-pending/);
  assert.match(seatHtml, /@mac-mini/);

  // 4. Stance badges + structured sections + legacy plain-text degradation + quote bar
  const m1Meta = deriveRoundtableMessageMeta(rt.messages[0], rt);
  assert.equal(m1Meta.badges[0].cls, 'opening');
  const m2Meta = deriveRoundtableMessageMeta(rt.messages[1], rt);
  assert.equal(m2Meta.hasSections, true);
  assert.ok(m2Meta.badges.some(b => b.cls === 'agree' && b.label.includes('@架构师')));
  assert.ok(m2Meta.badges.some(b => b.cls === 'disagree' && b.label.includes('@架构师')));
  assert.ok(m2Meta.badges.some(b => b.cls === 'reserve'));
  assert.ok(m2Meta.quote && m2Meta.quote.target === '@架构师');
  const m3Meta = deriveRoundtableMessageMeta(rt.messages[2], rt);
  assert.equal(m3Meta.hasSections, false);
  assert.equal(m3Meta.badges[0].cls, 'supplement');
  // Explicit stance override
  const explicitMeta = deriveRoundtableMessageMeta({ kind: 'rebuttal', round: 2, stance: 'agree', reply_to_alias: '架构师', content: '赞同' }, rt);
  assert.equal(explicitMeta.badges[0].label, '认同 @架构师');

  // 5. Group chat stream rendering: bubbles, thinking timer, queued, failed retry, user blue bubble, XSS, summary card
  const sinceMap = new Map([['rt_test02:2:s2', nowMs - 14000]]);
  assert.equal(formatRoundtableElapsed(nowMs - 14000, nowMs), '00:14');
  const msgHtml = renderRoundtableMessagesHtml(rt, { nowMs, thinkingSinceBySeat: sinceMap });
  assert.ok(!msgHtml.includes('<script>alert(1)'), 'must escape topic XSS');
  assert.ok(!msgHtml.includes('<img src=x'), 'must escape user interject XSS');
  assert.match(msgHtml, /第 1 轮 · 各抒己见/);
  assert.match(msgHtml, /第 2 轮 · 互评交锋/);
  assert.match(msgHtml, /rt-bubble is-user/);
  assert.match(msgHtml, /rt-bubble is-thinking/);
  assert.match(msgHtml, /data-rt-think-since=/);
  assert.match(msgHtml, /00:14/);
  assert.match(msgHtml, /rt-bubble is-queued/);
  assert.match(msgHtml, /rt-bubble is-failed/);
  assert.match(msgHtml, /data-rt-act="retry-seat"/);
  assert.match(msgHtml, /重试此席/);
  assert.match(msgHtml, /第 1 轮历史小结保留在时间线/, 'historical round summary must remain visible');
  assert.ok(!msgHtml.includes('当前轮重复摘要文本'), 'duplicate current-round summary text must be skipped when summary_card exists');

  // 6. Three-segment summary card (dissents + v1 divergences + actions + markdown export)
  const doneRt = { ...rt, status: 'DONE', seats: [{ seat_id: 's1', alias: '架构师', state: 'replied' }] };
  const sumHtml = renderRoundtableSummaryCardHtml(doneRt);
  assert.match(sumHtml, /1\. 达成共识（统一结论）/);
  assert.match(sumHtml, /2\. 保留意见与分歧/);
  assert.match(sumHtml, /3\. 待你决策/);
  assert.match(sumHtml, /是否一期引入 5 秒 Redis/);
  assert.match(sumHtml, /超时阈值设定/);
  assert.match(sumHtml, /就分歧再聊一轮/);
  assert.match(sumHtml, /采纳共识并执行/);
  assert.match(sumHtml, /复制结论/);
  assert.match(sumHtml, /规则要点提取/);

  const adopt = buildRoundtableAdoptDraft(doneRt);
  assert.match(adopt, /数据库唯一索引/);
  assert.match(adopt, /先落地 DB 唯一索引并加监控/);
  const fullMd = buildRoundtableSummaryMarkdown(doneRt);
  assert.match(fullMd, /## 1\. 达成共识/);
  assert.match(fullMd, /## 2\. 保留意见与分歧/);
  assert.match(fullMd, /## 3\. 待你决策/);
  const divPrompt = buildRoundtableDivergencePrompt(doneRt);
  assert.match(divPrompt, /是否一期引入 5 秒 Redis/);

  // 7. Bottom dock + interject guard (RUNNING thinking -> trigger_round=false; DONE -> trigger_round=true; 6 rounds / 4 interjects / Temp Web / CONVERGING)
  const busyGuard = getRoundtableInterjectGuard(rt, { isRemoteWeb: false });
  assert.equal(busyGuard.canSend, true);
  assert.equal(busyGuard.triggerRound, false, 'RUNNING with thinking/queued seats must auto-switch to trigger_round=false to prevent 409');
  const convGuard = getRoundtableInterjectGuard({ ...rt, status: 'CONVERGING' }, { isRemoteWeb: false });
  assert.equal(convGuard.canSend, false);
  const doneGuard = getRoundtableInterjectGuard(doneRt, { isRemoteWeb: false });
  assert.equal(doneGuard.canSend, true);
  assert.equal(doneGuard.triggerRound, true);
  const roundCapGuard = getRoundtableInterjectGuard({ ...doneRt, current_round: 6 }, { isRemoteWeb: false });
  assert.equal(roundCapGuard.triggerRound, false);
  assert.equal(roundCapGuard.limitReached, true);
  const interjectCapGuard = getRoundtableInterjectGuard({ ...doneRt, interject_count: 4 }, { isRemoteWeb: false });
  assert.equal(interjectCapGuard.triggerRound, false);
  assert.equal(interjectCapGuard.limitReached, true);
  const tempWebGuard = getRoundtableInterjectGuard(doneRt, { isRemoteWeb: true });
  assert.equal(tempWebGuard.triggerRound, false);

  assert.deepEqual(extractRoundtableTargetSeats('请 @架构师 和 @安全官 评估', all7Seats), ['架构师', '安全官']);
  assert.deepEqual(extractRoundtableTargetSeats('@全员 请看下最新结论', all7Seats), []);

  assert.equal(mapRoundtableInterjectError({ status: 409, data: { code: 'round_in_progress' } }).code, 'round_in_progress');
  assert.equal(mapRoundtableInterjectError({ status: 409, data: { code: 'already_converging' } }).code, 'already_converging');
  assert.equal(mapRoundtableInterjectError({ status: 409, data: { code: 'interject_limit_reached' } }).code, 'interject_limit_reached');
  assert.equal(mapRoundtableInterjectError({ status: 409, data: { code: 'seat_not_retryable' } }).code, 'seat_not_retryable');
  assert.equal(mapRoundtableInterjectError({ status: 403, data: { code: 'forbidden_in_temp_web' } }).code, 'forbidden_in_temp_web');
  assert.equal(mapRoundtableInterjectError({ status: 429, data: { code: 'interject_limit_exceeded' } }).code, 'interject_limit_exceeded');
  assert.equal(mapRoundtableInterjectError({ status: 404 }).code, 'unsupported');
  // Remote web hides retry-seat button on failed seat bubble
  const remoteMsgHtml = renderRoundtableMessagesHtml(rt, { nowMs, isRemoteWeb: true });
  assert.ok(!remoteMsgHtml.includes('data-rt-act="retry-seat"'), 'remote web must hide retry-seat dispatch button');

  const dockHtml = renderRoundtableSpeakingBarHtml(rt, { nowMs, isRemoteWeb: false, draft: 'hello', mentionOpen: true });
  assert.match(dockHtml, /data-rt-dock-id="rt_test02"/);
  assert.match(dockHtml, /data-rt-slot="ctrl"/);
  assert.match(dockHtml, /data-rt-slot="notice"/);
  assert.match(dockHtml, /data-rt-slot="mention"/);
  assert.match(dockHtml, /提前总结/);
  assert.match(dockHtml, /停止/);
  assert.match(dockHtml, /rt-mention-picker/);
  assert.match(dockHtml, /@全员/);
  assert.match(dockHtml, /rtInterjectInput/);
  assert.match(renderRoundtableDockCtrlHtml(rt, { nowMs }), /提前总结/);
  assert.match(renderRoundtableDockNoticeHtml(rt, { isRemoteWeb: false }), /自动切换为仅补充发言模式/);
  assert.equal(renderRoundtableDockMentionPickerHtml(rt, { mentionOpen: false }), '');
  assert.match(renderRoundtableDockMentionPickerHtml(rt, { mentionOpen: true }), /@全员/);

  // 8. WS roundtable_updated incremental merge + event_seq dedup + gap detection + v1 fallback
  const baseRt = {
    roundtable_id: 'rt_seq',
    status: 'RUNNING',
    current_round: 1,
    event_seq: 5,
    seats: [{ seat_id: 's1', alias: '架构师', state: 'thinking' }],
    messages: [{ msg_id: 'm1', round: 1, kind: 'opinion', content: 'old' }]
  };
  const staleRes = mergeRoundtableUpdateFrame(baseRt, { roundtable_id: 'rt_seq', event_seq: 5, status: 'DONE' }, 5);
  assert.equal(staleRes.applied, false, 'duplicate or older event_seq must be dropped');
  const freshRes = mergeRoundtableUpdateFrame(baseRt, {
    roundtable_id: 'rt_seq',
    event_seq: 6,
    status: 'RUNNING',
    round_phase: 'cross_debate',
    current_round: 2,
    seats: [{ seat_id: 's1', alias: '架构师', state: 'replied' }],
    latest_message: { msg_id: 'm2', round: 2, kind: 'rebuttal', content: 'new' }
  }, 5);
  assert.equal(freshRes.applied, true);
  assert.equal(freshRes.nextEventSeq, 6);
  assert.equal(freshRes.needsDetailSync, false);
  assert.equal(freshRes.nextRt.messages.length, 2);
  assert.equal(freshRes.nextRt.round_phase, 'cross_debate');
  // Gap in event_seq (5 -> 7) must trigger needsDetailSync even if latest_message is present
  const gapRes = mergeRoundtableUpdateFrame(baseRt, {
    roundtable_id: 'rt_seq',
    event_seq: 7,
    status: 'RUNNING',
    seats: [{ seat_id: 's1', alias: '架构师', state: 'replied' }],
    latest_message: { msg_id: 'm3', round: 2, kind: 'rebuttal', content: 'after gap' }
  }, 5);
  assert.equal(gapRes.applied, true);
  assert.equal(gapRes.nextEventSeq, 7);
  assert.equal(gapRes.needsDetailSync, true, 'event_seq gap must request detail sync to prevent missed replies');
  // Legacy v1 frame without event_seq/latest_message still merges status and requests detail sync
  const legacyRes = mergeRoundtableUpdateFrame(baseRt, { roundtable_id: 'rt_seq', status: 'DONE', current_round: 2 }, 0);
  assert.equal(legacyRes.applied, true);
  assert.equal(legacyRes.needsDetailSync, true);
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

test('Wave 3 Hygiene: all monochrome 24x24 SVGs are valid and touched Web files contain zero bare color emojis', () => {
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
    W3_SVG_FED_BRIDGE,
    W3_SVG_ROUNDTABLE_SEND,
    W3_SVG_ROUNDTABLE_COPY,
    W3_SVG_ROUNDTABLE_RETRY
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

test('REQ-3e11-582 REWORK guards: IME-safe in-place dock patching, monotonic active snapshot guard, 44px mobile seat chip, and copywriting redline', () => {
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
  const cssSrc = fs.readFileSync(path.join(__dirname, 'styles.css'), 'utf8');

  // 1. IME-safe in-place dock patching (only mounts skeleton on first mount or roundtable_id switch)
  assert.match(appSrc, /function patchRoundtableDockInPlace\(/);
  assert.match(appSrc, /if \(!existingDock \|\| !existingTa \|\| mountedId !== rtId\)/);
  assert.match(appSrc, /existingDock\.querySelector\('\[data-rt-slot="ctrl"\]'\)/);
  assert.match(appSrc, /existingDock\.querySelector\('\[data-rt-slot="notice"\]'\)/);
  assert.match(appSrc, /existingDock\.querySelector\('\[data-rt-slot="mention"\]'\)/);
  assert.match(appSrc, /if \(e\.isComposing\) return;/);

  // 2. Unified monotonic snapshot guard across all async read/write callbacks
  assert.match(appSrc, /function applyActiveRoundtableSnapshot\(/);
  const guardCalls = appSrc.match(/applyActiveRoundtableSnapshot\(/g) || [];
  assert.ok(guardCalls.length >= 9, 'applyActiveRoundtableSnapshot must guard open/poll/ws and all 5 write callbacks, got ' + guardCalls.length);

  // 3. Mobile 767px touch target includes .rt-seat-chip >= 44px
  assert.match(cssSrc, /@media \(max-width: 767px\)\s*\{[\s\S]*?\.rt-seat-chip,[\s\S]*?min-height:\s*44px;/);

  // 4. Copywriting redline across entire app.js (including comments)
  assert.equal(appSrc.includes('待确认'), false, 'app.js must NEVER contain 待确认');
  assert.equal(appSrc.includes('出错'), false, 'app.js must NEVER contain 出错');
});

test('REQ-3e11-585 UI audit P1-1..P1-4 & P2 regressions: zero 扇出, busy canNext guard, remote web ctrl gating, 44px avatar hit target, universal stop modal', () => {
  const wave3Src = fs.readFileSync(path.join(__dirname, 'wave3_panels.js'), 'utf8');
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
  const cssSrc = fs.readFileSync(path.join(__dirname, 'styles.css'), 'utf8');

  // P1-1: Zero internal jargon 「扇出」 in Web UI source & remote guard text
  assert.equal(wave3Src.includes('扇出'), false, 'wave3_panels.js must not contain internal jargon 扇出');
  assert.equal(appSrc.includes('扇出'), false, 'app.js must not contain internal jargon 扇出');
  assert.equal(cssSrc.includes('扇出'), false, 'styles.css must not contain internal jargon 扇出');
  const remoteGuard = getRoundtableInterjectGuard({ roundtable_id: 'rt_r1', status: 'DONE', seats: [{ state: 'replied' }] }, { isRemoteWeb: true });
  assert.equal(remoteGuard.canSend, false);
  assert.equal(remoteGuard.triggerRound, false);
  assert.equal(remoteGuard.mode, 'remote_readonly');
  assert.ok(!remoteGuard.placeholder.includes('扇出'));
  assert.ok(!remoteGuard.reason.includes('扇出'));

  // P1-2: RUNNING with busy seats (thinking/queued) hides 再聊一轮 to prevent 409; settled round shows it
  const runningBusyRt = {
    roundtable_id: 'rt_busy',
    status: 'RUNNING',
    current_round: 1,
    max_rounds: 2,
    seats: [
      { seat_id: 's1', alias: '架构师', state: 'replied' },
      { seat_id: 's2', alias: '安全官', state: 'thinking' }
    ]
  };
  const busyCtrlHtml = renderRoundtableDockCtrlHtml(runningBusyRt, { isRemoteWeb: false });
  assert.ok(!busyCtrlHtml.includes('data-rt-act="next"'), 'canNext must be hidden while seats are thinking/queued');
  assert.match(busyCtrlHtml, /data-rt-act="converge"/);
  assert.match(busyCtrlHtml, /data-rt-act="stop"/);

  const runningSettledRt = {
    ...runningBusyRt,
    seats: [
      { seat_id: 's1', alias: '架构师', state: 'replied' },
      { seat_id: 's2', alias: '安全官', state: 'replied' }
    ]
  };
  const settledCtrlHtml = renderRoundtableDockCtrlHtml(runningSettledRt, { isRemoteWeb: false });
  assert.match(settledCtrlHtml, /data-rt-act="next"/, 'canNext must show once all seats settled and curRound < maxRounds');

  // P1-4: Remote Web hides canConverge & canStop & canNext write controls
  const remoteCtrlHtml = renderRoundtableDockCtrlHtml(runningSettledRt, { isRemoteWeb: true });
  assert.ok(!remoteCtrlHtml.includes('data-rt-act="converge"'), 'remote web must hide converge button');
  assert.ok(!remoteCtrlHtml.includes('data-rt-act="stop"'), 'remote web must hide stop button');
  assert.ok(!remoteCtrlHtml.includes('data-rt-act="next"'), 'remote web must hide next button');

  // P1-3: Mobile 767px expands clickable bubble avatar button.rt-avatar.md hit target to 44x44px via ::after inset:-6px
  assert.match(cssSrc, /@media \(max-width: 767px\)\s*\{[\s\S]*?button\.rt-avatar\.md\s*\{[\s\S]*?position:\s*relative;[\s\S]*?button\.rt-avatar\.md::after\s*\{[\s\S]*?inset:\s*-6px;/);

  // P1-4 (app.js): stop action always opens confirmation modal (not gated behind if (hasLocalThinking))
  const stopIdx = appSrc.indexOf("if (act === 'stop')");
  assert.ok(stopIdx > 0);
  const stopBlock = appSrc.slice(stopIdx, stopIdx + 2200);
  assert.ok(!/if\s*\(\s*hasLocalThinking\s*\)\s*\{\s*const choice = await new Promise/.test(stopBlock), 'stop modal must not be gated behind if (hasLocalThinking)');
  assert.match(stopBlock, /openModal\(\{\s*title:\s*'停止圆桌讨论'/);
  assert.match(stopBlock, /const withCtrlC = Boolean\(hasLocalThinking && chk && chk\.checked\);/);

  // P2-1..P2-4 checks: skipped chip dashed high-contrast (no opacity: 0.55), decisions_for_user fallback, R{n} round badge
  assert.ok(!/\.rt-seat-chip\.state-skipped\s*\{\s*opacity:\s*0\.55/.test(cssSrc), 'skipped chip must not use low-contrast opacity: 0.55');
  assert.match(cssSrc, /\.rt-seat-chip\.state-skipped\s*\{[\s\S]*?border-style:\s*dashed;/);
  const aliasCardHtml = renderRoundtableSummaryCardHtml({
    roundtable_id: 'rt_alias',
    status: 'DONE',
    current_round: 2,
    seats: [{ seat_id: 's1', alias: '架构师', state: 'replied' }],
    summary_card: {
      consensus: ['统一结论'],
      decisions_for_user: ['兼容别名决策项']
    }
  });
  assert.match(aliasCardHtml, /兼容别名决策项/);
  const rBadgeMsgHtml = renderRoundtableMessagesHtml({
    roundtable_id: 'rt_rb',
    status: 'RUNNING',
    current_round: 2,
    seats: [{ seat_id: 's1', alias: '架构师', color_slot: 'indigo', state: 'replied' }],
    messages: [{ msg_id: 'm1', round: 2, seat_id: 's1', alias: '架构师', color_slot: 'indigo', kind: 'rebuttal', content: '测试轮次徽标' }]
  });
  assert.match(rBadgeMsgHtml, /<span class="rt-voice-round tabular">R2<\/span>/);
});

test('REQ-3e11-589 P0-1 + P1-1..P1-5 + Temp Web regressions: converging poll, tuple disagreement dedup, state machine 409 fixes, gap backfill, business 404, unified lock & exit seq', () => {
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');

  // P0-1: pollWave3BackgroundPanels polls detail for both RUNNING and CONVERGING independently of active=1 list
  const pollIdx = appSrc.indexOf('function pollWave3BackgroundPanels(');
  assert.ok(pollIdx > 0);
  const pollBlock = appSrc.slice(pollIdx, pollIdx + 1800);
  assert.match(pollBlock, /activeStatus === 'RUNNING' \|\| activeStatus === 'CONVERGING'/);
  assert.ok(
    pollBlock.indexOf('fetchRoundtableDetail(activeId)') < pollBlock.indexOf('fetchRoundtables({ active: false'),
    'active detail poll must not depend on roundtable list fetch'
  );

  // P1-1: Summary card merges dissents & divergences by normalized (point, seat, stance/reason) without swallowing other seats on same point
  const mergedCardRt = {
    roundtable_id: 'rt_merge_div',
    status: 'DONE',
    current_round: 2,
    seats: [
      { seat_id: 's1', alias: '架构师', state: 'replied' },
      { seat_id: 's2', alias: '后端开发', state: 'replied' }
    ],
    summary_card: {
      consensus: ['使用数据库唯一索引'],
      dissents: [
        { seat: '@架构师', color_slot: 'indigo', point: '是否引入 Redis', reason: '保留 5 秒防重层' }
      ],
      divergences: [
        {
          point: '是否引入 Redis',
          positions: [
            { seat: '架构师', color_slot: 'indigo', stance: '保留 5 秒防重层' }, // exact duplicate tuple -> deduped
            { seat: '@后端开发', color_slot: 'emerald', stance: '一期直连 DB 更稳' } // same point, different seat -> MUST be preserved!
          ]
        }
      ],
      decisions_needed: ['决定是否引入 Redis']
    }
  };
  const mergedCardHtml = renderRoundtableSummaryCardHtml(mergedCardRt);
  assert.match(mergedCardHtml, /@架构师 · 保留意见/);
  assert.match(mergedCardHtml, /@后端开发/);
  assert.match(mergedCardHtml, /一期直连 DB 更稳/, 'must NOT swallow another seat position on the same divergence point');
  const dupMatches = mergedCardHtml.match(/保留 5 秒防重层/g) || [];
  assert.equal(dupMatches.length, 1, 'exact (point, seat, stance/reason) duplicate must be deduplicated');
  const mergedMd = buildRoundtableSummaryMarkdown(mergedCardRt);
  assert.match(mergedMd, /一期直连 DB 更稳/);
  assert.equal((mergedMd.match(/保留 5 秒防重层/g) || []).length, 1);

  // P1-2: canConverge excludes STOPPED; pending seat is busy + renders placeholder; CONVERGING hides retry; DONE switches to followup-seat
  const stoppedCtrl = renderRoundtableDockCtrlHtml({
    roundtable_id: 'rt_st',
    status: 'STOPPED',
    current_round: 1,
    max_rounds: 2,
    seats: [{ seat_id: 's1', alias: '架构师', state: 'replied' }]
  }, { isRemoteWeb: false });
  assert.ok(!stoppedCtrl.includes('data-rt-act="converge"'), 'STOPPED roundtable must hide converge button to avoid 409');

  const pendingRt = {
    roundtable_id: 'rt_pend',
    status: 'RUNNING',
    current_round: 1,
    max_rounds: 2,
    seats: [
      { seat_id: 's1', alias: '架构师', state: 'replied' },
      { seat_id: 's2', alias: '安全官', color_slot: 'coral', state: 'pending' }
    ],
    messages: []
  };
  assert.equal(getRoundtableSeatStateMeta({ state: 'pending' }).isBusy, true);
  assert.equal(getRoundtableInterjectGuard(pendingRt).triggerRound, false, 'pending seat must switch interject to trigger_round=false');
  assert.ok(!renderRoundtableDockCtrlHtml(pendingRt).includes('data-rt-act="next"'), 'pending seat must hide 再聊一轮');
  const pendingHtml = renderRoundtableMessagesHtml(pendingRt);
  assert.match(pendingHtml, /is-pending/);
  assert.match(pendingHtml, /正在准备派发本轮发言指令/);

  const failedSeats = [{ seat_id: 's1', alias: '运维专家', color_slot: 'sky', state: 'failed', error_reason: '离线' }];
  const convFailedHtml = renderRoundtableMessagesHtml({ roundtable_id: 'rt_cf', status: 'CONVERGING', current_round: 1, seats: failedSeats, messages: [] });
  assert.ok(!convFailedHtml.includes('data-rt-act="retry-seat"') && !convFailedHtml.includes('data-rt-act="followup-seat"'), 'CONVERGING must hide retry/followup button');
  const doneFailedHtml = renderRoundtableMessagesHtml({ roundtable_id: 'rt_df', status: 'DONE', current_round: 2, seats: failedSeats, messages: [] });
  assert.match(doneFailedHtml, /data-rt-act="followup-seat"/, 'DONE failed seat must switch to targeted followup-seat');
  assert.match(doneFailedHtml, /单独追问此席/);
  assert.ok(!doneFailedHtml.includes('data-rt-act="retry-seat"'), 'DONE failed seat must NOT call /retry');
  const doneFailedRemoteHtml = renderRoundtableMessagesHtml({ roundtable_id: 'rt_df', status: 'DONE', current_round: 2, seats: failedSeats, messages: [] }, { isRemoteWeb: true });
  assert.ok(!doneFailedRemoteHtml.includes('data-rt-act="followup-seat"'), 'Remote Web must hide followup-seat');

  // P1-3: Per-roundtable gap backfill with retry cap & cleanup
  assert.match(appSrc, /const rtPendingGapBackfill = new Map\(\);/);
  assert.match(appSrc, /function scheduleRoundtableGapBackfill\(/);
  assert.match(appSrc, /RT_GAP_BACKFILL_MAX_RETRIES/);
  assert.match(appSrc, /clearRoundtableGapBackfill\(/);

  // P1-4: Business 404 (not_found / seat_not_found) vs unsupported 404/405
  const bizRtNotFound = { status: 404, data: { code: 'not_found', error: '未找到指定圆桌会话' } };
  const bizSeatNotFound = { status: 404, data: { code: 'seat_not_found', error: '未找到指定圆桌席位' } };
  const legacyNotFound = { status: 404, message: '404 page not found' };
  const legacy405 = { status: 405, message: 'Method Not Allowed' };
  assert.equal(isRoundtableBusinessNotFound(bizRtNotFound), true);
  assert.equal(isRoundtableBusinessNotFound(bizSeatNotFound), true);
  assert.equal(isRoundtableBusinessNotFound(legacyNotFound), false);
  assert.equal(mapRoundtableInterjectError(bizRtNotFound).code, 'not_found');
  assert.equal(mapRoundtableInterjectError(bizRtNotFound).message, '未找到指定圆桌会话');
  assert.equal(mapRoundtableInterjectError(bizSeatNotFound).code, 'seat_not_found');
  assert.equal(mapRoundtableInterjectError(bizSeatNotFound).message, '未找到指定圆桌席位');
  assert.equal(mapRoundtableInterjectError(legacyNotFound).code, 'unsupported');
  assert.equal(mapRoundtableInterjectError(legacy405).code, 'unsupported');
  assert.match(appSrc, /!isRoundtableBusinessNotFound\(err\)/);

  // P1-5: Unified per-room rtInFlightIds Set (no split rtActionInFlight/rtInterjectSending) & exitRoundtableView rtOpenSeq++
  assert.equal(appSrc.includes('rtActionInFlight'), false, 'split lock rtActionInFlight must be removed');
  assert.equal(appSrc.includes('rtInterjectSending'), false, 'split lock rtInterjectSending must be removed');
  assert.match(appSrc, /const rtInFlightIds = new Set\(\);/);
  const exitIdx = appSrc.indexOf('function exitRoundtableView(');
  assert.ok(exitIdx > 0);
  const exitHead = appSrc.slice(exitIdx, exitIdx + 240);
  assert.match(exitHead, /function exitRoundtableView\([^)]*\)\s*\{\s*rtOpenSeq\+\+;/);
  assert.match(appSrc.slice(exitIdx, exitIdx + 600), /clearRoundtableGapBackfill\(oldId\)/);

  // Temp Web copywriting alignment: launch hint must not claim remote web can click 停止
  const hintIdx = appSrc.indexOf('class="launch-rt-hint"');
  assert.ok(hintIdx > 0);
  const hintSlice = appSrc.slice(hintIdx, hintIdx + 360);
  assert.match(hintSlice, /公网临时网页仅支持发起最多 2 席 1 轮只读评审/);
  assert.ok(!hintSlice.includes('任意时刻可点击「停止」立即急停'), 'Temp Web hint must not conflict with hidden stop button');
});

test('REQ-3e11-597 P1-RT2-WEB-DONE-INVISIBLE & P2 [DONE RT-...] prefix stripping regressions', () => {
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');

  // P1: pollWave3BackgroundPanels must call fetchRoundtables({ active: false, ... }) and never active: true
  const pollIdx = appSrc.indexOf('function pollWave3BackgroundPanels(');
  assert.ok(pollIdx > 0);
  const pollBlock = appSrc.slice(pollIdx, pollIdx + 2200);
  assert.match(pollBlock, /fetchRoundtables\(\{\s*active:\s*false\b/);
  assert.ok(!/fetchRoundtables\(\{\s*active:\s*true\b/.test(appSrc), 'app.js must NOT filter out DONE/STOPPED roundtables with active: true');

  // P2: Display-only [DONE RT-...] receipt prefix stripping (newline, inline, tag-only fallback, stance parsing, XSS, immutability)
  assert.equal(
    stripRoundtableDoneReceiptPrefix('[DONE RT-8398f71f-R1-S1]\n核心立场：建议先落 DB 唯一索引'),
    '核心立场：建议先落 DB 唯一索引'
  );
  assert.equal(
    stripRoundtableDoneReceiptPrefix('[DONE RT-8398f71f-R1-S1] 同行正文结论'),
    '同行正文结论'
  );
  assert.equal(
    stripRoundtableDoneReceiptPrefix('[DONE RT-8398f71f-R1-S1]   \n'),
    '[DONE RT-8398f71f-R1-S1]   \n',
    'tag-only message must fall back to original text instead of empty bubble'
  );

  const origMsg = {
    msg_id: 'm_done1',
    round: 2,
    seat_id: 's2',
    alias: '安全官',
    color_slot: 'coral',
    kind: 'rebuttal',
    content: '[DONE RT-8398f71f-R2-S2]\n【认同】赞同 @架构师 的唯一索引方案 <img src=x onerror=alert(1)>'
  };
  const rt = {
    roundtable_id: 'rt_done_strip',
    status: 'DONE',
    current_round: 2,
    seats: [
      { seat_id: 's1', alias: '架构师', color_slot: 'indigo', state: 'replied' },
      { seat_id: 's2', alias: '安全官', color_slot: 'coral', state: 'replied' }
    ],
    messages: [
      { msg_id: 'm_r1', round: 1, seat_id: 's1', alias: '架构师', color_slot: 'indigo', kind: 'opinion', content: '[DONE RT-8398f71f-R1-S1]\n唯一索引兜底' },
      origMsg,
      { msg_id: 'm_only', round: 2, seat_id: 's1', alias: '架构师', color_slot: 'indigo', kind: 'rebuttal', content: '[DONE RT-8398f71f-R2-S1]' }
    ]
  };
  const meta = deriveRoundtableMessageMeta(origMsg, rt);
  assert.ok(meta.badges.some(b => b.cls === 'agree' && b.label === '认同 @架构师'), 'stance parsing must still work after stripping receipt prefix');
  const html = renderRoundtableMessagesHtml(rt);
  assert.ok(!html.includes('[DONE RT-8398f71f-R2-S2]'), 'rendered bubble must strip [DONE RT-...] prefix when body exists');
  assert.ok(!html.includes('[DONE RT-8398f71f-R1-S1]'), 'rendered R1 bubble & quote must strip [DONE RT-...] prefix');
  assert.match(html, /\[DONE RT-8398f71f-R2-S1\]/, 'tag-only message must still render original text');
  assert.ok(!html.includes('<img src=x'), 'must preserve 100% XSS escaping');
  assert.equal(origMsg.content.startsWith('[DONE RT-8398f71f-R2-S2]'), true, 'original message object must NOT be mutated');
});
