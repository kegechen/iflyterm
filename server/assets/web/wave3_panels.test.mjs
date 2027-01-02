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
  ROUNDTABLE_DEFAULT_ROUNDS,
  ROUNDTABLE_V3_CREATE_MAX_ROUNDS,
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
  isRoundtableV3,
  computeHomeRoundtableBannerState,
  renderSidebarRoundtableBannerHtml,
  buildMemberRoundtableChipModel,
  computeRoundtableAgendaProgress,
  renderRoundtableStepperHtml,
  computeRoundtableSpeakQueue,
  renderRoundtableQueueStatusBarHtml,
  resolveRoundtableR2Meta,
  resolveRoundtableVoteBadges,
  computeLiveRoundtableVoteTallies,
  renderRoundtableVoteTallyHtml,
  buildRoundtableConclusionPartition,
  stripRoundtableMachineNoise,
  formatRoundtableSpeakOrder,
  formatRoundtableSpeakClock,
  formatRoundtableThinkingSec,
  filterRoundtableMessagesBySeat,
  buildRoundtableFullMinutesMarkdown,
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
  // 1. Draft validation (local defaults max_rounds=3 in 1..4, auto_advance/auto_converge=true; remote web enforces <=2 seats, <=1 round, auto=false)
  assert.equal(ROUNDTABLE_DEFAULT_ROUNDS, 3);
  assert.equal(ROUNDTABLE_V3_CREATE_MAX_ROUNDS, 4);
  assert.equal(validateRoundtableDraft({ topic: '评审', selectors: ['@A'], maxRounds: 2 }).ok, false);
  assert.equal(validateRoundtableDraft({ topic: '评审', selectors: ['@A', '@B', '@C', '@D', '@E', '@F'], maxRounds: 2 }).ok, false);
  assert.equal(validateRoundtableDraft({ topic: '评审', selectors: ['@A', '@B'], maxRounds: 5 }).ok, false);
  const okDefaultDraft = validateRoundtableDraft({ topic: '三轮默认评审', selectors: ['@架构师', '@安全官'] });
  assert.equal(okDefaultDraft.ok, true);
  assert.equal(okDefaultDraft.payload.max_rounds, 3);
  assert.equal(validateRoundtableDraft({ topic: '四轮上限评审', selectors: ['@A', '@B'], maxRounds: 4 }).ok, true);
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

test('RT3-1: api.js fetchRoundtables query compatibility & v3 pagination/status/include_messages params', async () => {
  const { fetchRoundtables } = await import('./api.js');
  const origFetch = globalThis.fetch;
  const origWindow = globalThis.window;
  const capturedUrls = [];
  globalThis.fetch = async (url) => {
    capturedUrls.push(String(url));
    return {
      ok: true,
      status: 200,
      text: async () => JSON.stringify({ ok: true, roundtables: [], total: 0, active_count: 0, history_count: 0, has_more: false })
    };
  };
  try {
    await fetchRoundtables({ active: false, limit: 20 });
    await fetchRoundtables({ active: true, limit: 10 });
    await fetchRoundtables({ status: 'history', offset: 30, limit: 30, includeMessages: true });
    assert.equal(capturedUrls[0], '/api/collab/roundtables?status=all&limit=20');
    assert.equal(capturedUrls[1], '/api/collab/roundtables?status=active&active=1&limit=10');
    assert.equal(capturedUrls[2], '/api/collab/roundtables?status=history&offset=30&limit=30&include_messages=1');
  } finally {
    globalThis.fetch = origFetch;
    if (origWindow === undefined) delete globalThis.window;
  }
});

test('RT3-2: store.js per-host watermarks (server updated_at_ms priority), host reset isolation, and WS explicit in_roundtable=false clear', async () => {
  const {
    createInitialStore,
    markRoundtableSummarySeen,
    dismissDoneRoundtableBanner,
    resetHostRoundtableState,
    mergeChatFrame
  } = await import('./store.js');

  const memLS = new Map();
  const origLS = globalThis.localStorage;
  globalThis.localStorage = {
    getItem: k => (memLS.has(k) ? memLS.get(k) : null),
    setItem: (k, v) => { memLS.set(k, String(v)); },
    removeItem: k => { memLS.delete(k); }
  };
  try {
    const store = createInitialStore();
    store.host.name = 'Host-Alpha';
    resetHostRoundtableState(store);
    assert.deepEqual(store.activeRoundtables, []);
    assert.deepEqual(store.roundtableSeenSummary, {});
    assert.deepEqual(store.roundtableDismissedDone, {});

    // Server updated_at_ms takes strict priority over local Date.now() to prevent clock skew bugs
    const seenWm = markRoundtableSummarySeen(store, 'rt_alpha1', 1700000005000);
    assert.equal(seenWm, 1700000005000);
    assert.equal(store.roundtableSeenSummary.rt_alpha1, 1700000005000);
    // Monotonic guard: older timestamp must NOT regress stored watermark
    assert.equal(markRoundtableSummarySeen(store, 'rt_alpha1', 1700000001000), 1700000005000);

    const disWm = dismissDoneRoundtableBanner(store, 'rt_alpha2', 1700000009000);
    assert.equal(disWm, 1700000009000);
    assert.equal(store.roundtableDismissedDone.rt_alpha2, 1700000009000);

    // Switch host -> clears activeRoundtables/roundtables/activeRoundtable and isolates watermarks
    store.activeRoundtables = [{ roundtable_id: 'rt_alpha1', status: 'RUNNING' }];
    store.active.inRoundtable = true;
    store.active.activeRoundtableId = 'rt_alpha1';
    store.host.name = 'Host-Beta';
    resetHostRoundtableState(store);
    assert.deepEqual(store.activeRoundtables, []);
    assert.deepEqual(store.roundtableSeenSummary, {});
    assert.deepEqual(store.roundtableDismissedDone, {});
    assert.equal(store.active.inRoundtable, false);
    assert.equal(store.active.activeRoundtableId, '');

    // Switch back to Host-Alpha -> restores Host-Alpha watermarks from localStorage
    store.host.name = 'Host-Alpha';
    resetHostRoundtableState(store);
    assert.equal(store.roundtableSeenSummary.rt_alpha1, 1700000005000);
    assert.equal(store.roundtableDismissedDone.rt_alpha2, 1700000009000);

    // mergeChatFrame syncs roundtable membership & clears cleanly on explicit in_roundtable === false or /clear or conv switch
    const active = store.active;
    mergeChatFrame(active, {
      type: 'snapshot',
      conversation_id: 'conv_1',
      bound_pid: 101,
      in_roundtable: true,
      active_roundtable_id: 'rt_live1',
      active_roundtable_count: 2,
      roundtable_topic: '字体档位方案',
      roundtable_round: 2,
      roundtable_max_rounds: 3,
      roundtable_phase: 'cross_debate',
      roundtable_seat_state: 'speaking',
      items: []
    });
    assert.equal(active.inRoundtable, true);
    assert.equal(active.activeRoundtableId, 'rt_live1');
    assert.equal(active.activeRoundtableCount, 2);
    assert.equal(active.roundtableTopic, '字体档位方案');
    assert.equal(active.roundtableRound, 2);
    assert.equal(active.roundtableMaxRounds, 3);
    assert.equal(active.roundtablePhase, 'cross_debate');
    assert.equal(active.roundtableSeatState, 'speaking');

    // Explicit WS in_roundtable === false immediately clears ALL roundtable fields
    mergeChatFrame(active, {
      type: 'tail',
      conversation_id: 'conv_1',
      in_roundtable: false,
      items: []
    });
    assert.equal(active.inRoundtable, false);
    assert.equal(active.activeRoundtableId, '');
    assert.equal(active.activeRoundtableCount, 0);
    assert.equal(active.roundtableTopic, '');
    assert.equal(active.roundtableRound, 0);
    assert.equal(active.roundtableMaxRounds, 0);
    assert.equal(active.roundtablePhase, '');
    assert.equal(active.roundtableSeatState, '');

    // Switching conversation without roundtable fields also clears stale membership
    mergeChatFrame(active, {
      type: 'tail',
      conversation_id: 'conv_1',
      in_roundtable: true,
      active_roundtable_id: 'rt_live2',
      roundtable_topic: '并发方案',
      items: []
    });
    assert.equal(active.inRoundtable, true);
    mergeChatFrame(active, {
      type: 'snapshot',
      conversation_id: 'conv_2',
      items: []
    });
    assert.equal(active.inRoundtable, false);
    assert.equal(active.activeRoundtableId, '');

    // /clear snapshot resets membership
    mergeChatFrame(active, {
      type: 'tail',
      conversation_id: 'conv_2',
      in_roundtable: true,
      active_roundtable_id: 'rt_live3',
      items: []
    });
    mergeChatFrame(active, {
      type: 'snapshot',
      conversation_id: '',
      items: []
    });
    assert.equal(active.inRoundtable, false);
    assert.equal(active.activeRoundtableId, '');
  } finally {
    if (origLS === undefined) delete globalThis.localStorage;
    else globalThis.localStorage = origLS;
  }
});

test('RT3-3: Home strict single-slot banner (0/1/2+/done_unread), mutually exclusive thinking_count vs queued_count, and inline member chip redline', () => {
  const nowMs = 1700000100000;

  // 0 active & 0 unread done -> completely hidden (0px)
  const emptyBanner = computeHomeRoundtableBannerState({ overviews: [], nowMs });
  assert.equal(emptyBanner.visible, false);
  assert.equal(emptyBanner.mode, 'none');
  assert.equal(renderSidebarRoundtableBannerHtml(emptyBanner), '');

  // 1 active roundtable: thinking_count (2) and queued_count (1) are strictly mutually exclusive, NEVER subtracted!
  const oneActive = computeHomeRoundtableBannerState({
    overviews: [
      {
        roundtable_id: 'rt_one',
        topic: '[RT-1234ABCD-R1-S1] 字体档位方案 <script>alert(1)</script>',
        status: 'RUNNING',
        current_round: 2,
        max_rounds: 3,
        round_phase: 'cross_debate',
        speaking_alias: '架构师',
        queued_count: 1,
        thinking_count: 2,
        seat_count: 4,
        updated_at_ms: nowMs - 2000
      }
    ],
    nowMs
  });
  assert.equal(oneActive.visible, true);
  assert.equal(oneActive.mode, 'active');
  assert.equal(oneActive.extraCount, 0);
  assert.equal(oneActive.roundLabel, '第 2/3 轮');
  assert.match(oneActive.queueSummaryText, /4 位成员/);
  assert.match(oneActive.queueSummaryText, /@架构师 正在发言/);
  assert.match(oneActive.queueSummaryText, /1 人排队/);
  assert.match(oneActive.queueSummaryText, /2 人思考中/, 'thinking_count must NOT subtract queued_count');

  const oneHtml = renderSidebarRoundtableBannerHtml(oneActive);
  assert.ok(!oneHtml.includes('<script>'), 'banner must escape XSS');
  assert.ok(!oneHtml.includes('RT-1234ABCD'), 'banner must strip machine IDs');
  assert.match(oneHtml, /data-rt-banner-act="open"/);
  assert.ok(!oneHtml.includes('data-rt-banner-act="hub"'), 'single active roundtable must not show +N 场');
  assert.equal(/[\u{1F300}-\u{1FAFF}]/u.test(oneHtml), false, 'banner must contain zero bare color emojis');

  // 2+ active + 1 DONE: STILL strictly single-slot with +1 场 badge, never stacked
  const multiActive = computeHomeRoundtableBannerState({
    overviews: [
      { roundtable_id: 'rt_old', topic: '旧圆桌', status: 'CONVERGING', current_round: 3, max_rounds: 3, seat_count: 3, updated_at_ms: nowMs - 5000 },
      { roundtable_id: 'rt_new', topic: '新圆桌', status: 'RUNNING', current_round: 1, max_rounds: 3, seat_count: 4, thinking_count: 3, queued_count: 0, updated_at_ms: nowMs - 1000 },
      { roundtable_id: 'rt_done', topic: '已完成圆桌', status: 'DONE', current_round: 3, max_rounds: 3, agreed_count: 2, updated_at_ms: nowMs - 500 }
    ],
    nowMs
  });
  assert.equal(multiActive.mode, 'active');
  assert.equal(multiActive.primary.roundtable_id, 'rt_new', 'RUNNING takes precedence over CONVERGING');
  assert.equal(multiActive.activeCount, 2);
  assert.equal(multiActive.extraCount, 1);
  const multiHtml = renderSidebarRoundtableBannerHtml(multiActive);
  assert.match(multiHtml, /data-rt-banner-act="hub"/);
  assert.match(multiHtml, /\+1 场/);
  assert.equal((multiHtml.match(/class="rt-home-banner/g) || []).length, 1, 'strict single-slot: only 1 banner allowed');

  // 0 active + 1 recent unread DONE -> emerald single-slot dismissible banner
  const doneOverview = {
    roundtable_id: 'rt_done1',
    topic: 'API 限流策略',
    status: 'DONE',
    current_round: 3,
    max_rounds: 3,
    agreed_count: 2,
    disputed_count: 1,
    updated_at_ms: nowMs - 60_000
  };
  const doneBanner = computeHomeRoundtableBannerState({ overviews: [doneOverview], nowMs });
  assert.equal(doneBanner.visible, true);
  assert.equal(doneBanner.mode, 'done_unread');
  assert.equal(doneBanner.dismissible, true);
  assert.match(doneBanner.queueSummaryText, /达成一致 2 项 · 争议待拍板 1 项/);
  const doneHtml = renderSidebarRoundtableBannerHtml(doneBanner);
  assert.match(doneHtml, /tone-done/);
  assert.match(doneHtml, /data-rt-banner-act="dismiss"/);
  assert.match(doneHtml, /查看结论 ›/);
  assert.equal(/[\u{1F300}-\u{1FAFF}]/u.test(doneHtml), false);

  // Marking seen or dismissed with >= updated_at_ms hides the done banner immediately
  assert.equal(
    computeHomeRoundtableBannerState({ overviews: [doneOverview], seenMap: { rt_done1: doneOverview.updated_at_ms }, nowMs }).visible,
    false
  );
  assert.equal(
    computeHomeRoundtableBannerState({ overviews: [doneOverview], dismissedMap: { rt_done1: doneOverview.updated_at_ms }, nowMs }).visible,
    false
  );
  // Done older than 10 min window does not pop unread banner
  assert.equal(
    computeHomeRoundtableBannerState({ overviews: [{ ...doneOverview, updated_at_ms: nowMs - 11 * 60 * 1000 }], nowMs }).visible,
    false
  );

  // Member inline roundtable chip respects primary urgent badge redline
  const urgentTabChip = buildMemberRoundtableChipModel({
    wt_pid: 101,
    run_state: 'needs_review',
    has_pending_auth: true,
    in_roundtable: true,
    active_roundtable_id: 'rt_one',
    active_roundtable_count: 2,
    roundtable_topic: '字体档位',
    roundtable_round: 2,
    roundtable_max_rounds: 3,
    roundtable_seat_state: 'queued_to_speak'
  });
  assert.equal(urgentTabChip.visible, true);
  assert.equal(urgentTabChip.label, '会议中(2)');
  assert.equal(urgentTabChip.seatStateLabel, '排队待发言');
  assert.equal(urgentTabChip.placement, 'inline_meta');
  assert.equal(urgentTabChip.yieldsToPrimaryBadge, true);
  assert.equal(urgentTabChip.hasUrgentPrimaryBadge, true);
  assert.equal(urgentTabChip.dataAttrs['data-rt-chip-act'], 'open');
  assert.equal(buildMemberRoundtableChipModel({ wt_pid: 102, in_roundtable: false }), null);
});

test('RT3-4: 3-step agenda stepper, preparing_vote guard/error, 4-state single-mic queue, single-line status bar, R2/R3 voting & conclusion partition, post-meeting review', () => {
  const baseTs = new Date(2027, 0, 2, 8, 12, 8).getTime();

  // 1. 3-step agenda stepper + preparing_vote guard & error mapping + legacy 2-round adaptation
  const prepRt = {
    roundtable_id: 'rt_v3_prep',
    schema_version: 3,
    topic: '手机端聊天字体档位方案',
    status: 'RUNNING',
    round_phase: 'preparing_vote',
    current_round: 2,
    max_rounds: 3,
    seats: [
      { seat_id: 's1', alias: '架构师', color_slot: 'indigo', state: 'replied' },
      { seat_id: 's2', alias: 'UI设计', color_slot: 'emerald', state: 'replied' }
    ]
  };
  const prepProg = computeRoundtableAgendaProgress(prepRt);
  assert.equal(prepProg.totalSteps, 3);
  assert.equal(prepProg.isPreparingVote, true);
  assert.deepEqual(prepProg.steps.map(s => s.state), ['done', 'done', 'preparing']);
  const prepStepHtml = renderRoundtableStepperHtml(prepRt);
  assert.match(prepStepHtml, /独立观点/);
  assert.match(prepStepHtml, /互评表态/);
  assert.match(prepStepHtml, /投票表决/);
  assert.match(prepStepHtml, /正在提炼第 3 轮投票议案/);

  const prepGuard = getRoundtableInterjectGuard(prepRt);
  assert.equal(prepGuard.canSend, false, 'preparing_vote must disable interject to prevent 409');
  assert.equal(prepGuard.mode, 'preparing_vote');
  assert.equal(mapRoundtableInterjectError({ status: 409, data: { code: 'proposal_preparing' } }).code, 'proposal_preparing');
  assert.ok(!renderRoundtableDockCtrlHtml(prepRt).includes('data-rt-act="next"'), 'preparing_vote must hide next button');

  // Legacy 2-round adaptation
  const legacy2Prog = computeRoundtableAgendaProgress({ roundtable_id: 'rt_v2', status: 'RUNNING', current_round: 2, max_rounds: 2, seats: [] });
  assert.equal(legacy2Prog.totalSteps, 2);

  // 2. 4-state single-mic queue invariant (even if anomalous data has 2 speaking seats, only 1 speaks!)
  const queueRt = {
    roundtable_id: 'rt_v3_q',
    schema_version: 3,
    topic: '单麦顺序发言测试',
    status: 'RUNNING',
    round_phase: 'cross_debate',
    current_round: 2,
    max_rounds: 3,
    active_speaker_seat_id: 's2',
    speak_queue: ['s3'],
    seats: [
      { seat_id: 's1', alias: '架构师', color_slot: 'indigo', state: 'replied', speak_order: 1 },
      { seat_id: 's2', alias: 'UI设计', color_slot: 'emerald', state: 'speaking' },
      { seat_id: 's3', alias: '后端开发', color_slot: 'sky', state: 'speaking' }, // anomalous second speaking -> must demote to queued_to_speak
      { seat_id: 's4', alias: '测试', color_slot: 'amber', state: 'thinking' }
    ],
    messages: [
      {
        msg_id: 'm1',
        round: 1,
        seat_id: 's1',
        alias: '架构师',
        role_badge: '架构',
        color_slot: 'indigo',
        kind: 'opinion',
        speak_order: 1,
        spoken_at_ms: baseTs,
        thinking_duration_ms: 8400,
        content: '[DONE RT-AABBCCDD-R1-S1]\n建议三档字体方案，正文下限 13sp。'
      }
    ]
  };
  const q = computeRoundtableSpeakQueue(queueRt);
  assert.equal(q.speakingSeat.seat_id, 's2');
  assert.equal(q.queuedSeats.length, 1);
  assert.equal(q.queuedSeats[0].seat_id, 's3');
  assert.equal(q.effectiveStateBySeatId.get('s3'), 'queued_to_speak');
  assert.equal(q.thinkingSeats.length, 1);
  assert.equal(q.thinkingSeats[0].seat_id, 's4');

  const seatBarHtml = renderRoundtableSeatBarHtml(queueRt);
  assert.match(seatBarHtml, /state-speaking/);
  assert.match(seatBarHtml, /发言中/);
  assert.match(seatBarHtml, /state-queued_to_speak/);
  assert.match(seatBarHtml, /排队 #1/);
  assert.match(seatBarHtml, /思考中/);

  const statusBarHtml = renderRoundtableQueueStatusBarHtml(queueRt);
  assert.match(statusBarHtml, /排队待发：#3 @后端开发/);
  assert.match(statusBarHtml, /思考中：@测试/);

  // v3 running stream renders ONLY 1 speaking highlight bubble + single-line status bar (NO multi is-thinking bubble spam!)
  const liveStreamHtml = renderRoundtableMessagesHtml(queueRt, { nowMs: baseTs + 30000 });
  assert.match(liveStreamHtml, /rt-bubble is-speaking/);
  assert.match(liveStreamHtml, /rt-queue-status-bar/);
  assert.ok(!liveStreamHtml.includes('rt-bubble is-thinking'), 'v3 must NOT spam thinking placeholder bubbles');
  assert.ok(!liveStreamHtml.includes('rt-id-tag'), 'visible topic card must NOT render rt-id-tag');
  assert.ok(!liveStreamHtml.replace(/<[^>]+>/g, '').includes('rt_v3_q'), 'visible stream text must NOT expose raw roundtable_id');
  assert.ok(!liveStreamHtml.includes('RT-AABBCCDD'), 'v3 stream must strip RT- machine tags');

  // 3. R2 stances + final_thought blue bar, R3 votes + 3-color vote tally bar with 2px gaps, conclusion partition
  const doneV3Rt = {
    roundtable_id: 'rt_v3_done',
    schema_version: 3,
    topic: '手机端聊天字体档位方案',
    mode: 'review',
    status: 'DONE',
    round_phase: 'completed',
    current_round: 3,
    max_rounds: 3,
    created_at_ms: baseTs,
    updated_at_ms: baseTs + 214_000,
    speak_queue: [],
    active_speaker_seat_id: '',
    vote_proposals: [
      { proposal_id: 'P1', title: '采用紧凑/标准/大字三档 + 1.35x 封顶' },
      { proposal_id: 'P2', title: '紧凑档正文下限 12sp' }
    ],
    seats: [
      { seat_id: 's1', alias: '架构师', role_badge: '架构', color_slot: 'indigo', state: 'replied' },
      { seat_id: 's2', alias: 'UI设计', role_badge: 'UI', color_slot: 'emerald', state: 'replied' },
      { seat_id: 's3', alias: '后端开发', role_badge: '研发', color_slot: 'sky', state: 'replied' }
    ],
    messages: [
      {
        msg_id: 'm_r1_1',
        round: 1,
        seat_id: 's1',
        alias: '架构师',
        role_badge: '架构',
        color_slot: 'indigo',
        kind: 'opinion',
        speak_order: 1,
        spoken_at_ms: baseTs + 8000,
        thinking_duration_ms: 6200,
        content: '建议提供紧凑/标准/大字三档，系统缩放叠加封顶 1.35x。'
      },
      {
        msg_id: 'm_r2_2',
        round: 2,
        seat_id: 's2',
        alias: 'UI设计',
        role_badge: 'UI',
        color_slot: 'emerald',
        kind: 'rebuttal',
        speak_order: 2,
        spoken_at_ms: baseTs + 75000,
        thinking_duration_ms: 11300,
        content: '赞同三档，但反对正文压到 12sp。',
        stances: [
          { target_seat: '架构师', position: 'support', reason: '1.35x 封顶可防按钮裁切' },
          { target_seat: '后端开发', position: 'oppose', reason: '中文正文 12sp 易粘连' }
        ],
        final_thought: '分层字号：正文 ≥13sp，等宽代码允许 11.5sp。'
      },
      {
        msg_id: 'm_r3_1',
        round: 3,
        seat_id: 's1',
        alias: '架构师',
        color_slot: 'indigo',
        kind: 'vote',
        speak_order: 1,
        spoken_at_ms: baseTs + 140000,
        thinking_duration_ms: 4900,
        content: '',
        votes: [
          { proposal_id: 'P1', title: '采用紧凑/标准/大字三档 + 1.35x 封顶', choice: 'approve', reason: '体验可控' },
          { proposal_id: 'P2', title: '紧凑档正文下限 12sp', choice: 'reject', reason: '低于可读基线' }
        ]
      },
      {
        msg_id: 'm_r3_2',
        round: 3,
        seat_id: 's2',
        alias: 'UI设计',
        color_slot: 'emerald',
        kind: 'vote',
        speak_order: 2,
        spoken_at_ms: baseTs + 150000,
        thinking_duration_ms: 5100,
        content: '',
        votes: [
          { proposal_id: 'P1', title: '采用紧凑/标准/大字三档 + 1.35x 封顶', choice: 'approve', reason: '符合无障碍标准' },
          { proposal_id: 'P2', title: '紧凑档正文下限 12sp', choice: 'reserve', reason: '仅代码区可考虑' }
        ]
      },
      {
        msg_id: 'm_r3_3',
        round: 3,
        seat_id: 's3',
        alias: '后端开发',
        color_slot: 'sky',
        kind: 'vote',
        speak_order: 3,
        spoken_at_ms: baseTs + 160000,
        thinking_duration_ms: 4500,
        content: '',
        votes: [
          { proposal_id: 'P1', title: '采用紧凑/标准/大字三档 + 1.35x 封顶', choice: 'approve', reason: '实现简洁' },
          { proposal_id: 'P2', title: '紧凑档正文下限 12sp', choice: 'approve', reason: '信息密度更高' }
        ]
      }
    ],
    summary_card: {
      generated_by: 'vote_tally',
      consensus: ['采用紧凑/标准/大字三档 + 1.35x 封顶'],
      recommended_next_action: '先落地 P1 三档字号，P2 由用户拍板后收尾',
      vote_tally: [
        {
          proposal_id: 'P1',
          topic: '采用紧凑/标准/大字三档 + 1.35x 封顶',
          approve_count: 3,
          reject_count: 0,
          reserve_count: 0,
          total_voters: 3,
          outcome: 'agreed',
          outcome_reason: 'unanimous',
          voters: [
            { seat_id: 's1', alias: '架构师', color_slot: 'indigo', choice: 'approve', reason: '体验可控' },
            { seat_id: 's2', alias: 'UI设计', color_slot: 'emerald', choice: 'approve', reason: '符合无障碍标准' },
            { seat_id: 's3', alias: '后端开发', color_slot: 'sky', choice: 'approve', reason: '实现简洁' }
          ]
        },
        {
          proposal_id: 'P2',
          topic: '紧凑档正文下限 12sp <img src=x onerror=alert(1)>',
          approve_count: 1,
          reject_count: 1,
          reserve_count: 1,
          total_voters: 3,
          outcome: 'disputed',
          outcome_reason: 'has_rejection',
          decision_prompt: '请拍板紧凑档正文下限采用 13sp 还是 12sp',
          voters: [
            { seat_id: 's1', alias: '架构师', color_slot: 'indigo', choice: 'reject', reason: '低于可读基线' },
            { seat_id: 's2', alias: 'UI设计', color_slot: 'emerald', choice: 'reserve', reason: '仅代码区可考虑' },
            { seat_id: 's3', alias: '后端开发', color_slot: 'sky', choice: 'approve', reason: '信息密度更高' }
          ]
        }
      ],
      agreed_items: [
        {
          proposal_id: 'P1',
          topic: '采用紧凑/标准/大字三档 + 1.35x 封顶',
          approve_count: 3,
          reject_count: 0,
          reserve_count: 0,
          total_voters: 3,
          outcome: 'agreed',
          outcome_reason: 'unanimous'
        }
      ],
      disputed_items: [
        {
          proposal_id: 'P2',
          topic: '紧凑档正文下限 12sp <img src=x onerror=alert(1)>',
          approve_count: 1,
          reject_count: 1,
          reserve_count: 1,
          total_voters: 3,
          outcome: 'disputed',
          outcome_reason: 'has_rejection',
          decision_prompt: '请拍板紧凑档正文下限采用 13sp 还是 12sp',
          voters: [
            { seat_id: 's1', alias: '架构师', color_slot: 'indigo', choice: 'reject', reason: '低于可读基线' },
            { seat_id: 's2', alias: 'UI设计', color_slot: 'emerald', choice: 'reserve', reason: '仅代码区可考虑' },
            { seat_id: 's3', alias: '后端开发', color_slot: 'sky', choice: 'approve', reason: '信息密度更高' }
          ]
        }
      ]
    }
  };

  // R2 meta
  const r2 = resolveRoundtableR2Meta(doneV3Rt.messages[1], doneV3Rt);
  assert.equal(r2.hasV3Stances, true);
  assert.equal(r2.stances.length, 2);
  assert.equal(r2.stances[0].label, '支持 @架构师');
  assert.equal(r2.stances[1].label, '反驳 @后端开发');
  assert.match(r2.finalThought, /分层字号/);

  // R3 vote badges (zero bare emojis)
  const vBadges = resolveRoundtableVoteBadges(doneV3Rt.messages[2]);
  assert.equal(vBadges.length, 2);
  assert.equal(vBadges[0].choice, 'approve');
  assert.equal(vBadges[0].label, '✓\uFE0E 赞成');
  assert.equal(vBadges[1].choice, 'reject');
  assert.equal(vBadges[1].label, '✕\uFE0E 反对');

  // Vote tally + 2px gap between adjacent non-zero segments
  const tallies = computeLiveRoundtableVoteTallies(doneV3Rt);
  assert.equal(tallies.isFinal, true);
  assert.equal(tallies.proposals.length, 2);
  const tallyHtml = renderRoundtableVoteTallyHtml(tallies);
  assert.ok(!tallyHtml.includes('<img src=x'), 'vote tally must escape XSS');
  assert.match(tallyHtml, /class="rt-vote-bar-gap" style="width:2px"/, 'multi-segment vote bar must insert 2px gap');
  assert.equal((tallyHtml.match(/class="rt-vote-bar-gap"/g) || []).length, 2, '3 non-zero segments in P2 must produce exactly 2 gaps (0 gaps for P1)');
  assert.equal(/[\u{1F300}-\u{1FAFF}]/u.test(tallyHtml), false);

  // Conclusion partition & summary card
  const part = buildRoundtableConclusionPartition(doneV3Rt);
  assert.equal(part.hasVotePartition, true);
  assert.equal(part.agreedItems.length, 1);
  assert.equal(part.disputedItems.length, 1);
  assert.deepEqual(part.disputedItems[0].suggestedTargetAliases, ['架构师', 'UI设计']);

  const doneStreamHtml = renderRoundtableMessagesHtml(doneV3Rt, { nowMs: baseTs + 220_000 });
  assert.match(doneStreamHtml, /rt-final-thought-bar/);
  assert.match(doneStreamHtml, /达成一致（可直接执行）/);
  assert.match(doneStreamHtml, /争议保留 · 待你拍板/);
  assert.match(doneStreamHtml, /data-rt-decision-act="adopt"/);
  assert.match(doneStreamHtml, /data-rt-decision-act="followup"/);
  assert.match(doneStreamHtml, /data-rt-decision-act="reject"/);
  assert.match(doneStreamHtml, /#1/);
  assert.match(doneStreamHtml, /08:12:16/);
  assert.match(doneStreamHtml, /思考 6s/);
  assert.ok(!doneStreamHtml.includes('<img src=x'), 'stream must escape XSS');
  assert.equal(/[\u{1F300}-\u{1FAFF}]/u.test(doneStreamHtml), false, 'v3 stream must have zero bare color emojis');

  // Post-meeting review: seat filter bar & message filter
  const reviewSeatBar = renderRoundtableSeatBarHtml(doneV3Rt, { selectedSeatId: 's2' });
  assert.match(reviewSeatBar, /data-rt-act="filter-seat"/);
  assert.match(reviewSeatBar, /is-selected/);
  assert.match(reviewSeatBar, /data-rt-act="clear-seat-filter"/);
  const filteredMsgs = filterRoundtableMessagesBySeat(doneV3Rt.messages, 's2');
  assert.equal(filteredMsgs.length, 2);
  assert.ok(filteredMsgs.every(m => m.seat_id === 's2'));

  // Machine noise stripping preserves fenced code blocks while cleaning RT-/RTFF/HTML comments/footers
  const noisyRaw = [
    '[DONE RT-8398F71F-R2-S2] 【iFlyTerm 多模型圆桌 · 第 2/3 轮】',
    '<!-- RT:8398F71F-R2-S2 -->',
    '[iFlyTerm 别名映射: @架构师=s1]',
    'RTFF-ABC123 真实业务观点：采用 13sp 正文下限。',
    '```js',
    'const sample = "[DONE RT-8398F71F-R2-S2]"; // code fence must stay untouched',
    '```',
    '回复首行请携带 [DONE RT-8398F71F-R2-S2] 以便圆桌自动归集。'
  ].join('\n');
  const cleaned = stripRoundtableMachineNoise(noisyRaw);
  assert.match(cleaned, /真实业务观点：采用 13sp 正文下限/);
  assert.match(cleaned, /const sample = "\[DONE RT-8398F71F-R2-S2\]"/, 'code block content must be preserved verbatim');
  assert.ok(!cleaned.includes('<!-- RT:'));
  assert.ok(!cleaned.includes('iFlyTerm 别名映射'));
  assert.ok(!cleaned.includes('以便圆桌自动归集'));
  assert.ok(!cleaned.includes('RTFF-ABC123'));

  // Formatting helpers
  assert.equal(formatRoundtableSpeakOrder(2), '#2');
  assert.equal(formatRoundtableSpeakOrder(0), '');
  assert.equal(formatRoundtableSpeakClock(baseTs), '08:12:08');
  assert.equal(formatRoundtableSpeakClock(baseTs, { refNowMs: baseTs + 2 * 86400_000 }), '01-02 08:12');
  assert.equal(formatRoundtableThinkingSec(8400), '思考 8s');
  assert.equal(formatRoundtableThinkingSec(65000), '思考 1m 5s');

  // Full Markdown minutes export: 0 machine strings
  const minutesMd = buildRoundtableFullMinutesMarkdown(doneV3Rt);
  assert.match(minutesMd, /# 圆桌会议纪要：手机端聊天字体档位方案/);
  assert.match(minutesMd, /### #1 @架构师（架构） · 08:12:16 · 思考 6s/);
  assert.match(minutesMd, /> \*\*最终想法\*\*：分层字号/);
  assert.match(minutesMd, /## 投票结果统计/);
  assert.match(minutesMd, /达成一致/);
  assert.match(minutesMd, /争议待拍板/);
  assert.ok(!minutesMd.includes('rt_v3_done'), 'minutes markdown must not expose raw roundtable_id');
  assert.ok(!/RT-[0-9A-Z]+-R\d+-S\d+/i.test(minutesMd), 'minutes markdown must contain zero RT- machine IDs');
  assert.ok(!/RTFF/i.test(minutesMd), 'minutes markdown must contain zero RTFF machine IDs');

  // mergeRoundtableUpdateFrame merges v3 fields & clears active_speaker_seat_id / speak_queue when explicitly empty
  const mergedV3 = mergeRoundtableUpdateFrame({
    roundtable_id: 'rt_v3_m',
    status: 'RUNNING',
    current_round: 2,
    event_seq: 10,
    active_speaker_seat_id: 's1',
    speak_queue: ['s2'],
    seats: [{ seat_id: 's1', state: 'speaking' }],
    messages: []
  }, {
    roundtable_id: 'rt_v3_m',
    schema_version: 3,
    event_seq: 11,
    status: 'RUNNING',
    round_phase: 'formal_vote',
    current_round: 3,
    active_speaker_seat_id: '',
    speak_queue: [],
    vote_proposals: [{ proposal_id: 'P1', title: '议案一' }],
    updated_at_ms: 1700000500000,
    seats: [{ seat_id: 's1', state: 'thinking' }]
  }, 10);
  assert.equal(mergedV3.applied, true);
  assert.equal(mergedV3.nextRt.schema_version, 3);
  assert.equal(mergedV3.nextRt.active_speaker_seat_id, '', 'explicit empty active_speaker_seat_id must clear previous speaker');
  assert.deepEqual(mergedV3.nextRt.speak_queue, [], 'explicit empty speak_queue must clear previous queue');
  assert.equal(mergedV3.nextRt.vote_proposals.length, 1);
  assert.equal(mergedV3.nextRt.updated_at_ms, 1700000500000);
});

test('RT3-5: P1-1 WS chatSocket.onFrame syncs roundtable membership into store.tabs & P1-2 refreshConversationsList clears omitempty undefined in_roundtable on v3 server', async () => {
  const { createInitialStore, mergeChatFrame } = await import('./store.js');
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');

  // --- P1-1: chatSocket.onFrame real-time roundtable sync into store.tabs ---
  const syncMarker = '// Sync active main session\'s real-time 5-state, active timers, active tasks, role, alias & roundtable membership back into store.tabs';
  const syncStart = appSrc.indexOf(syncMarker);
  assert.ok(syncStart > 0, 'must locate store.tabs real-time sync block in app.js');
  const syncEnd = appSrc.indexOf('if (res.promoted && !isSide', syncStart);
  assert.ok(syncEnd > syncStart, 'must locate end of store.tabs real-time sync block');
  const syncBlock = appSrc.slice(syncStart, syncEnd);

  assert.match(syncBlock, /frame\.in_roundtable !== undefined \|\|\s*frame\.active_roundtable_id !== undefined/);
  for (const field of [
    't.in_roundtable',
    't.active_roundtable_id',
    't.active_roundtable_count',
    't.roundtable_topic',
    't.roundtable_round',
    't.roundtable_max_rounds',
    't.roundtable_phase',
    't.roundtable_seat_state'
  ]) {
    assert.ok(syncBlock.includes(field), 'store.tabs sync block must update ' + field);
  }
  assert.match(syncBlock, /if \(tabUpdated\) \{\s*renderSidebar\(\);/);

  // Behavioral verification: execute the extracted real-time sync block against mergeChatFrame + store.tabs
  const runSyncBlock = new Function(
    'isSide',
    'frame',
    'store',
    'roleSummarySig',
    'timersSignature',
    'tasksSignature',
    'maybeCloseStaleTimerPopover',
    'maybeCloseStaleTaskPopover',
    'renderSidebar',
    'refreshOpenAtSuggestIfNeeded',
    syncBlock
  );
  const store = createInitialStore();
  store.tabs = [
    { wt_pid: 201, conversation_id: 'conv_rt_sync', has_agy: true, run_state: 'idle' }
  ];
  let sidebarRenderCount = 0;
  const dispatchFrame = (frame) => {
    mergeChatFrame(store.active, frame);
    runSyncBlock(
      false,
      frame,
      store,
      r => JSON.stringify(r || null),
      v => JSON.stringify(v || []),
      v => JSON.stringify(v || []),
      () => {},
      () => {},
      () => { sidebarRenderCount++; },
      () => {}
    );
  };

  // Join roundtable via WS frame -> store.tabs immediately reflects all 8 fields and triggers renderSidebar()
  dispatchFrame({
    type: 'tail',
    conversation_id: 'conv_rt_sync',
    bound_pid: 201,
    in_roundtable: true,
    active_roundtable_id: 'rt_p1_sync',
    active_roundtable_count: 2,
    roundtable_topic: '实时同步验证',
    roundtable_round: 2,
    roundtable_max_rounds: 3,
    roundtable_phase: 'cross_debate',
    roundtable_seat_state: 'speaking',
    items: []
  });
  assert.equal(sidebarRenderCount, 1);
  assert.equal(store.tabs[0].in_roundtable, true);
  assert.equal(store.tabs[0].active_roundtable_id, 'rt_p1_sync');
  assert.equal(store.tabs[0].active_roundtable_count, 2);
  assert.equal(store.tabs[0].roundtable_topic, '实时同步验证');
  assert.equal(store.tabs[0].roundtable_round, 2);
  assert.equal(store.tabs[0].roundtable_max_rounds, 3);
  assert.equal(store.tabs[0].roundtable_phase, 'cross_debate');
  assert.equal(store.tabs[0].roundtable_seat_state, 'speaking');

  // Idempotent duplicate frame must not trigger redundant renderSidebar()
  dispatchFrame({
    type: 'tail',
    conversation_id: 'conv_rt_sync',
    bound_pid: 201,
    in_roundtable: true,
    active_roundtable_id: 'rt_p1_sync',
    active_roundtable_count: 2,
    roundtable_topic: '实时同步验证',
    roundtable_round: 2,
    roundtable_max_rounds: 3,
    roundtable_phase: 'cross_debate',
    roundtable_seat_state: 'speaking',
    items: []
  });
  assert.equal(sidebarRenderCount, 1, 'identical roundtable fields must not re-render sidebar unnecessarily');

  // Explicit in_roundtable === false clears all 8 fields on store.tabs and triggers renderSidebar()
  dispatchFrame({
    type: 'tail',
    conversation_id: 'conv_rt_sync',
    bound_pid: 201,
    in_roundtable: false,
    items: []
  });
  assert.equal(sidebarRenderCount, 2);
  assert.equal(store.tabs[0].in_roundtable, false);
  assert.equal(store.tabs[0].active_roundtable_id, '');
  assert.equal(store.tabs[0].active_roundtable_count, 0);
  assert.equal(store.tabs[0].roundtable_topic, '');
  assert.equal(store.tabs[0].roundtable_round, 0);
  assert.equal(store.tabs[0].roundtable_max_rounds, 0);
  assert.equal(store.tabs[0].roundtable_phase, '');
  assert.equal(store.tabs[0].roundtable_seat_state, '');

  // --- P1-2: refreshConversationsList clears stale inRoundtable when v3 server omits in_roundtable via omitempty ---
  const pollRtStart = appSrc.indexOf('if (t.in_roundtable === true && t.active_roundtable_id)');
  assert.ok(pollRtStart > 0, 'must locate refreshConversationsList roundtable sync branch in app.js');
  const pollRtEnd = appSrc.indexOf('const rm = extractResumeMeta(t);', pollRtStart);
  assert.ok(pollRtEnd > pollRtStart, 'must locate end of refreshConversationsList roundtable sync branch');
  const pollRtBlock = appSrc.slice(pollRtStart, pollRtEnd);

  assert.match(pollRtBlock, /else if \(t\.in_roundtable === false \|\| Array\.isArray\(data\.active_roundtables\)\)/);

  const runPollRtBlock = new Function('store', 't', 'data', pollRtBlock);
  const pollStore = createInitialStore();

  // 1. Active roundtable populated from poll
  runPollRtBlock(
    pollStore,
    {
      in_roundtable: true,
      active_roundtable_id: 'rt_poll_1',
      active_roundtable_count: 1,
      roundtable_topic: '断网恢复议题',
      roundtable_round: 2,
      roundtable_max_rounds: 3,
      roundtable_phase: 'cross_debate',
      roundtable_seat_state: 'thinking'
    },
    { active_roundtables: [{ roundtable_id: 'rt_poll_1', status: 'RUNNING' }] }
  );
  assert.equal(pollStore.active.inRoundtable, true);
  assert.equal(pollStore.active.activeRoundtableId, 'rt_poll_1');

  // 2. Legacy server without active_roundtables array & omitted in_roundtable -> preserves backward compatibility
  runPollRtBlock(pollStore, { wt_pid: 201 }, {});
  assert.equal(pollStore.active.inRoundtable, true, 'legacy server without active_roundtables must not prematurely clear');
  assert.equal(pollStore.active.activeRoundtableId, 'rt_poll_1');

  // 3. v3 server returns active_roundtables array and omits in_roundtable (omitempty -> undefined) after roundtable ends -> clears all fields
  runPollRtBlock(pollStore, { wt_pid: 201 }, { active_roundtables: [] });
  assert.equal(pollStore.active.inRoundtable, false);
  assert.equal(pollStore.active.activeRoundtableId, '');
  assert.equal(pollStore.active.activeRoundtableCount, 0);
  assert.equal(pollStore.active.roundtableTopic, '');
  assert.equal(pollStore.active.roundtableRound, 0);
  assert.equal(pollStore.active.roundtableMaxRounds, 0);
  assert.equal(pollStore.active.roundtablePhase, '');
  assert.equal(pollStore.active.roundtableSeatState, '');
});

test('RT3-6: REQ-3e11-627 final P1-1 host epoch guard, P1-2 remoteWeb next guard, and P2-1 unconditional noise strip & prev.messages preservation', async () => {
  const { createInitialStore } = await import('./store.js');
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');

  // --- P1-1: rtHostEpoch declaration, increment on isHostChanged, and epoch checks across async callbacks ---
  assert.match(appSrc, /let rtHostEpoch = 0;/);
  const hostChangedIdx = appSrc.indexOf('if (isHostChanged) {');
  assert.ok(hostChangedIdx > 0, 'must locate isHostChanged block');
  const hostChangedBlock = appSrc.slice(hostChangedIdx, hostChangedIdx + 420);
  assert.match(hostChangedBlock, /rtHostEpoch\+\+;/, 'isHostChanged must increment rtHostEpoch');
  assert.match(hostChangedBlock, /clearRoundtableGapBackfill\(/, 'isHostChanged must clear pending gap backfill timers');

  const upsertStart = appSrc.indexOf('function upsertRoundtableSummary(');
  const applyStart = appSrc.indexOf('function applyActiveRoundtableSnapshot(');
  const buildSigStart = appSrc.indexOf('function buildRoundtableStreamSig(');
  assert.ok(upsertStart > 0 && applyStart > upsertStart && buildSigStart > applyStart);
  const upsertSrc = appSrc.slice(upsertStart, applyStart);
  const applySrc = appSrc.slice(applyStart, buildSigStart);
  assert.match(upsertSrc, /if \(reqEpoch !== null && reqEpoch !== rtHostEpoch\) return false;/);
  assert.match(applySrc, /if \(reqEpoch !== null && reqEpoch !== rtHostEpoch\) return false;/);
  assert.match(applySrc, /upsertRoundtableSummary\(rt,\s*\{\s*reqEpoch\s*\}\)/);

  const pollStart = appSrc.indexOf('function pollWave3BackgroundPanels(');
  assert.ok(pollStart > 0);
  const pollSrc = appSrc.slice(pollStart);
  assert.match(pollSrc, /const reqEpoch = rtHostEpoch;/);
  assert.ok((pollSrc.match(/if \(reqEpoch !== rtHostEpoch\) return;/g) || []).length >= 3, 'pollWave3BackgroundPanels must guard detail, list, and catch callbacks by reqEpoch');
  assert.match(pollSrc, /applyActiveRoundtableSnapshot\(rt,\s*\{\s*expectedId:\s*activeId,\s*reqEpoch\s*\}\)/);

  // Behavioral verification for P1-1 & P2-1 (list merge): execute extracted pollWave3BackgroundPanels with simulated host switch
  const runPollHarness = new Function(
    'initState',
    `
    let { store, document, remoteWebState, w3LastBgPollAt, rtHostEpoch, rtLastEventSeqById, fetchRoundtableDetail, fetchRoundtables, applyActiveRoundtableSnapshot, renderSidebar, refreshFedApprovals } = initState;
    ${pollSrc}
    return {
      poll: (opts) => pollWave3BackgroundPanels(opts),
      bumpHostEpoch: () => { rtHostEpoch++; return rtHostEpoch; },
      getSupported: () => store.roundtablesSupported
    };
    `
  );

  // Case 1: Host switches while old-host detail & list requests are in flight -> stale responses MUST be dropped
  let resolveOldDetail;
  let resolveOldList;
  let appliedSnapshots = 0;
  let sidebarRenders = 0;
  const storeSwitch = createInitialStore();
  storeSwitch.activeRoundtable = { roundtable_id: 'rt_hostA', status: 'RUNNING', event_seq: 1, messages: [{ msg_id: 'm1', content: 'A' }] };
  storeSwitch.roundtables = [{ roundtable_id: 'rt_hostB_existing', status: 'DONE', event_seq: 2 }];
  const harness1 = runPollHarness({
    store: storeSwitch,
    document: { hidden: false },
    remoteWebState: { expired401: false },
    w3LastBgPollAt: 0,
    rtHostEpoch: 1,
    rtLastEventSeqById: new Map(),
    fetchRoundtableDetail: () => new Promise(r => { resolveOldDetail = r; }),
    fetchRoundtables: () => new Promise(r => { resolveOldList = r; }),
    applyActiveRoundtableSnapshot: (rt, opts) => { appliedSnapshots++; return { rt, opts }; },
    renderSidebar: () => { sidebarRenders++; },
    refreshFedApprovals: () => {}
  });
  harness1.poll({ tabsOnly: false });
  // Simulate host change before promises resolve
  harness1.bumpHostEpoch();
  storeSwitch.activeRoundtable = null;
  storeSwitch.roundtables = [{ roundtable_id: 'rt_hostB_only', status: 'RUNNING', event_seq: 1 }];
  resolveOldDetail({ roundtable: { roundtable_id: 'rt_hostA', status: 'DONE', event_seq: 5 } });
  resolveOldList({ roundtables: [{ roundtable_id: 'rt_hostA', status: 'DONE', event_seq: 5 }] });
  await new Promise(r => setImmediate(r));
  assert.equal(appliedSnapshots, 0, 'stale host detail callback must be dropped after host epoch bump');
  assert.equal(sidebarRenders, 0, 'stale host list callback must not trigger sidebar render');
  assert.deepEqual(storeSwitch.roundtables.map(r => r.roundtable_id), ['rt_hostB_only'], 'stale host list must not overwrite new host roundtables');

  // Case 2 (P2-1): Same-host list poll returns summary without messages OR same event_seq with empty messages -> preserves prev.messages
  const cachedMsgs = [{ msg_id: 'm_cached_1', round: 1, content: '已缓存发言' }];
  const storeMerge = createInitialStore();
  storeMerge.roundtables = [
    { roundtable_id: 'rt_m1', status: 'RUNNING', current_round: 1, event_seq: 4, updated_at_ms: 1000, messages: cachedMsgs },
    { roundtable_id: 'rt_m2', status: 'RUNNING', current_round: 1, event_seq: 7, updated_at_ms: 1000, messages: cachedMsgs }
  ];
  const harness2 = runPollHarness({
    store: storeMerge,
    document: { hidden: false },
    remoteWebState: { expired401: false },
    w3LastBgPollAt: 0,
    rtHostEpoch: 2,
    rtLastEventSeqById: new Map(),
    fetchRoundtableDetail: async () => ({}),
    fetchRoundtables: async () => ({
      roundtables: [
        // Summary omitting messages array altogether (advanced event_seq 5)
        { roundtable_id: 'rt_m1', status: 'RUNNING', current_round: 2, event_seq: 5, updated_at_ms: 2000 },
        // Same event_seq 7 with empty messages array
        { roundtable_id: 'rt_m2', status: 'DONE', current_round: 2, event_seq: 7, updated_at_ms: 2100, messages: [] }
      ]
    }),
    applyActiveRoundtableSnapshot: () => true,
    renderSidebar: () => {},
    refreshFedApprovals: () => {}
  });
  harness2.poll({ tabsOnly: false });
  await new Promise(r => setImmediate(r));
  const mergedM1 = storeMerge.roundtables.find(r => r.roundtable_id === 'rt_m1');
  const mergedM2 = storeMerge.roundtables.find(r => r.roundtable_id === 'rt_m2');
  assert.ok(mergedM1 && mergedM1.current_round === 2, 'summary metadata must still update');
  assert.deepEqual(mergedM1.messages, cachedMsgs, 'summary without messages must preserve prev.messages');
  assert.ok(mergedM2 && mergedM2.status === 'DONE', 'same-seq summary metadata must update');
  assert.deepEqual(mergedM2.messages, cachedMsgs, 'same-seq empty messages summary must preserve prev.messages');

  // --- P1-2: handleRoundtableAction 'next' branch blocks remoteWebState.active ---
  const nextActIdx = appSrc.indexOf("if (act === 'next') {");
  assert.ok(nextActIdx > 0, 'must locate next action branch in handleRoundtableAction');
  const nextActHead = appSrc.slice(nextActIdx, nextActIdx + 240);
  assert.match(nextActHead, /if \(act === 'next'\) \{\s*if \(remoteWebState\.active\) \{\s*showToast\(/, 'next action must guard remoteWebState.active before advancing');
  assert.match(nextActHead, /return;\s*\}/);

  // --- P2-1: wave3_panels.js unconditionally strips machine noise even on legacy non-v3 roundtables while preserving fenced code & XSS escaping ---
  const legacyNoisyRt = {
    roundtable_id: 'rt_legacy_clean',
    topic: '[RT-ABCD1234-R1-S1] 非 v3 议题清洗 <script>alert(1)</script>',
    status: 'DONE',
    current_round: 2,
    max_rounds: 2,
    seats: [{ seat_id: 's1', alias: '架构师', color_slot: 'indigo', state: 'replied' }],
    messages: [
      {
        msg_id: 'm_sys',
        round: 1,
        kind: 'system',
        content: '<!-- RT:ABCD1234-R1-S1 --> RTFF-9988 系统提示文本'
      },
      {
        msg_id: 'm_usr',
        round: 1,
        kind: 'user_interject',
        content: '<!-- RT:USER --> 用户插话 <img src=x onerror=alert(1)>'
      },
      {
        msg_id: 'm_op',
        round: 1,
        seat_id: 's1',
        alias: '架构师',
        color_slot: 'indigo',
        kind: 'opinion',
        content: [
          '<!-- RT:ABCD1234-R1-S1 -->',
          '[iFlyTerm 别名映射: @架构师=s1]',
          'RTFF-7766 核心结论：采用最小改动方案 <svg/onload=alert(1)>',
          '```txt',
          'const keep = "RT-ABCD1234-R1-S1 RTFF-7766";',
          '```',
          '回复首行请携带 [DONE RT-ABCD1234-R1-S1] 以便圆桌自动归集。'
        ].join('\n')
      }
    ]
  };
  assert.equal(isRoundtableV3(legacyNoisyRt), false, 'test fixture must exercise non-v3 path');
  const legacyHtml = renderRoundtableMessagesHtml(legacyNoisyRt);
  assert.match(legacyHtml, /非 v3 议题清洗/);
  assert.match(legacyHtml, /系统提示文本/);
  assert.match(legacyHtml, /核心结论：采用最小改动方案/);
  assert.match(legacyHtml, /RT-ABCD1234-R1-S1 RTFF-7766/, 'fenced code block content must stay untouched');
  assert.ok(!legacyHtml.includes('<!-- RT:'), 'HTML RT comments must be stripped on non-v3 messages');
  assert.ok(!legacyHtml.includes('iFlyTerm 别名映射'), 'alias map lines must be stripped on non-v3 messages');
  assert.ok(!legacyHtml.includes('以便圆桌自动归集'), 'reply footer must be stripped on non-v3 messages');
  assert.ok(!legacyHtml.includes('RTFF-9988'), 'RTFF tokens outside code blocks must be stripped on non-v3 messages');
  assert.ok(!legacyHtml.includes('<script>alert(1)'), 'topic XSS must remain escaped');
  assert.ok(!legacyHtml.includes('<img src=x'), 'user XSS must remain escaped');
  assert.ok(!legacyHtml.includes('<svg/onload='), 'body XSS must remain escaped');
});

test('RT3-7: REQ-3e11-642 E2E fixes — P1 roundtable hub entry in #btnGlobalMore & Cmd+K, P2-1 .peer-proto-badge nowrap/shrink-0, P2-2 .conv-preview strips [DONE RT-...] machine tags', async () => {
  const { renderSidebarHtml } = await import('./components.js');
  const appSrc = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
  const cssSrc = fs.readFileSync(path.join(__dirname, 'styles.css'), 'utf8');

  // --- P1: #btnGlobalMore menu & Cmd+K command palette both wire openRoundtableHubModal() ---
  const globalMoreIdx = appSrc.indexOf('btnGlobalMore.onclick = () => {');
  assert.ok(globalMoreIdx > 0, 'must locate btnGlobalMore.onclick in app.js');
  const globalMoreBlock = appSrc.slice(globalMoreIdx, globalMoreIdx + 1600);
  assert.match(globalMoreBlock, /data-pop="roundtable-hub"/);
  assert.match(globalMoreBlock, /W3_SVG_ROUNDTABLE/);
  assert.match(globalMoreBlock, /圆桌会议记录/);
  assert.equal(/[\u{1F300}-\u{1FAFF}]/u.test(globalMoreBlock), false, '#btnGlobalMore menu must contain zero bare color emojis');
  assert.match(appSrc, /else if \(pop === 'roundtable-hub'\) openRoundtableHubModal\(btnGlobalMore\);/);

  const palIdx = appSrc.indexOf('function triggerQuickPalette() {');
  const palEnd = appSrc.indexOf('const suggestState =', palIdx);
  assert.ok(palIdx > 0 && palEnd > palIdx, 'must locate triggerQuickPalette in app.js');
  const palBlock = appSrc.slice(palIdx, palEnd);
  assert.match(palBlock, /圆桌会议记录 \/ 回看历史圆桌/);
  assert.match(palBlock, /_isRoundtableHubCmd:\s*true/);
  assert.match(palBlock, /if \(c && c\._isRoundtableHubCmd\)\s*\{\s*openRoundtableHubModal\(\);/);

  // --- P2-1: .peer-proto-badge prevents vertical flex squeezing ---
  const badgeIdx = cssSrc.indexOf('.peer-proto-badge {');
  assert.ok(badgeIdx > 0, 'must locate .peer-proto-badge rule in styles.css');
  const badgeRule = cssSrc.slice(badgeIdx, cssSrc.indexOf('}', badgeIdx) + 1);
  assert.match(badgeRule, /white-space:\s*nowrap;/);
  assert.match(badgeRule, /flex-shrink:\s*0;/);

  // --- P2-2: sidebar .conv-preview strips [DONE RT-...] / [REQ RT-...] / RT-<hex> machine tags & escapes XSS ---
  const sidebarStore = {
    globalSearch: { query: '', hits: [], loading: false },
    prefs: { dynamicSort: false },
    stabilizer: { sortTabs: list => list.slice(), sortHistory: list => list.slice() },
    tabs: [
      {
        wt_pid: 301,
        conversation_id: 'aaaa1111-0000',
        has_agy: true,
        run_state: 'idle',
        title: '成员甲',
        preview: '[DONE RT-FBA64556-R3-S1] 同意方案 A <img src=x onerror=alert(1)>',
        last_active_at: 3000
      },
      {
        wt_pid: 302,
        conversation_id: 'bbbb2222-0000',
        has_agy: true,
        run_state: 'idle',
        title: '成员乙',
        preview: '[DONE RT-FBA64556-R3-S2]',
        last_active_at: 2000
      },
      {
        wt_pid: 303,
        conversation_id: 'cccc3333-0000',
        has_agy: true,
        run_state: 'idle',
        title: '成员丙',
        preview: '[REQ RT-FBA64556-R2-S1] 【iFlyTerm 多模型圆桌 · 第 2/3 轮】\n请对上轮观点表态',
        last_active_at: 1000
      },
      {
        wt_pid: 304,
        conversation_id: 'dddd4444-0000',
        has_agy: true,
        run_state: 'idle',
        title: '普通成员',
        preview: '普通对话预览内容保持原样',
        last_active_at: 500
      }
    ],
    conversations: [],
    roundtables: [],
    active: { conversationId: '', boundPid: 0 },
    activeRoundtable: null,
    roleFilter: '',
    statusFilter: '',
    ui: { pendingAttachments: new Map() },
    hiddenHistory: new Set(),
    historyVisibleLimit: 8
  };

  const sbHtml = renderSidebarHtml(sidebarStore, { omitRoundtableList: true });
  assert.ok(!sbHtml.includes('RT-FBA64556'), 'sidebar .conv-preview must NOT leak RT-<hex> machine tags');
  assert.ok(!sbHtml.includes('[DONE RT-'), 'sidebar .conv-preview must strip [DONE RT-...] prefix');
  assert.ok(!sbHtml.includes('[REQ RT-'), 'sidebar .conv-preview must strip [REQ RT-...] prefix');
  assert.match(sbHtml, /<div class="conv-preview">同意方案 A &lt;img src=x onerror=alert\(1\)&gt;<\/div>/);
  assert.ok(!sbHtml.includes('<img src=x'), 'sidebar .conv-preview must escape XSS');
  assert.match(sbHtml, /<div class="conv-preview">圆桌会议发言<\/div>/, 'tag-only preview must gracefully fall back to 圆桌会议发言');
  assert.match(sbHtml, /<div class="conv-preview">请对上轮观点表态<\/div>/);
  assert.match(sbHtml, /<div class="conv-preview">普通对话预览内容保持原样<\/div>/);
});
