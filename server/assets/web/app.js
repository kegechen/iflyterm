// Main application controller for iFlyTerm Web Chat (M1).

import {
  fetchConversations,
  fetchHostMetrics,
  fetchChat,
  sendChat,
  submitAnswer,
  createNewChat,
  resumeChat,
  closeSession,
  openSessionInDesktopTerminal,
  setPin,
  dismissSessionState,
  updateTitle,
  setSessionAlias,
  fetchRolePresets,
  fetchSessionRole,
  saveSessionRole,
  fetchAutoRetryConfig,
  updateAutoRetryConfig,
  fetchServerUpdateChannel,
  setServerUpdateChannel,
  mapUpdateChannelError,
  searchGlobal,
  fetchCommands,
  completeFsPath,
  uploadImage,
  pickLocalPaths,
  readClipboardLocalPaths,
  statLocalPaths,
  fileDownloadUrl,
  fileInlineUrl,
  headFile,
  fetchFileBlob,
  queueAdd,
  queueUpdate,
  queueDelete,
  saveDraft,
  deleteDraft,
  fetchVoiceStatus,
  polishVoiceDraft,
  transcribeVoiceAudio,
  undoVoiceDraft,
  authSubmit,
  authCancel,
  authOAuthCallback,
  fetchAStudioStatus,
  createAStudioWechatQR,
  pollAStudioWechatQR,
  selectAStudioDevice,
  fetchAStudioModels,
  updateAStudioSettings,
  createAStudioSession,
  logoutAStudio,
  launchAStudioApp,
  streamBtwAsk,
  ChatSocket,
  fetchFedHosts,
  sendFedMessage,
  fetchDoctor,
  runDoctorFix,
  fetchDoctorBundle,
  createRoundtable,
  fetchRoundtables,
  fetchRoundtableDetail,
  advanceRoundtableNext,
  convergeRoundtable,
  stopRoundtable,
  interjectRoundtable,
  retryRoundtableSeat,
  fetchFedApprovals,
  decideFedApproval,
  setRemoteWebApiState,
  probeRemoteWebSession,
  logoutRemoteWebSession
} from './api.js';
import {
  W3_SVG_DOCTOR_SHIELD,
  W3_SVG_ROUNDTABLE,
  W3_SVG_ROUNDTABLE_STOP,
  isStatusFilterMatch,
  renderCommandDashboardHtml,
  normalizeDoctorReport,
  isDoctorFixAllowedInMode,
  mapDoctorError,
  renderDoctorModalBodyHtml,
  renderDoctorModalFooterHtml,
  validateRoundtableDraft,
  ROUNDTABLE_MAX_SEATS,
  ROUNDTABLE_MAX_ROUNDS,
  ROUNDTABLE_DEFAULT_ROUNDS,
  ROUNDTABLE_V3_CREATE_MAX_ROUNDS,
  ROUNDTABLE_REMOTE_WEB_MAX_SEATS,
  ROUNDTABLE_REMOTE_WEB_MAX_ROUNDS,
  ROUNDTABLE_INTERJECT_MAX_BYTES,
  extractRoundtableMentionCandidates,
  extractRoundtableTargetSeats,
  formatRoundtableCountdown,
  formatRoundtableElapsed,
  getRoundtablePhaseMeta,
  mergeActiveRoundtableOverview,
  computeHomeRoundtableBannerState,
  renderSidebarRoundtableBannerHtml,
  renderRoundtableHeaderPhaseHtml,
  renderRoundtableStepperHtml,
  renderRoundtableSeatBarHtml,
  renderRoundtableQueueStatusBarHtml,
  renderRoundtableMessagesHtml,
  renderRoundtableSpeakingBarHtml,
  renderRoundtableDockCtrlHtml,
  renderRoundtableDockNoticeHtml,
  renderRoundtableDockMentionPickerHtml,
  getRoundtableInterjectGuard,
  isRoundtableBusinessNotFound,
  mapRoundtableInterjectError,
  buildRoundtableAdoptDraft,
  buildRoundtableSummaryMarkdown,
  buildRoundtableFullMinutesMarkdown,
  buildRoundtableDivergencePrompt,
  stripRoundtableMachineNoise,
  mergeRoundtableUpdateFrame,
  extractTableMatrixFromEl,
  serializeTableMatrixToCsv,
  serializeTableMatrixToMarkdown,
  formatThinkingElapsedSec,
  formatFedApprovalCountdown,
  mapFedApprovalDecideError
} from './wave3_panels.js';
import {
  REMOTE_WEB_LOGIN_LOGGED_OUT_URL,
  REMOTE_WEB_LOGIN_EXPIRED_URL,
  REMOTE_WEB_RESTRICTED_HINT,
  REMOTE_WEB_SVG_ICONS,
  buildRemoteWebBadgeModel,
  buildRemoteWebPopoverHtml,
  buildRemoteWebOfflineBannerText,
  shouldAllowRemoteFullPoll,
  isRemoteLogoutAlreadyEndedError
} from './remote_web.js';
import {
  parseSequenceDiagram,
  layoutSequenceDiagram,
  renderSequenceDiagramSvg,
  exportSequenceSvgBlob,
  exportSequencePngBlob
} from './sequence_diagram.js';
import {
  NAV_DOCK_IDLE_FADE_MS,
  NAV_JUMP_BADGE_HOLD_MS,
  NAV_JUMP_TOP_OFFSET_PX,
  NAV_ANCHOR_REF_OFFSET_PX,
  parseAgentProtocolMessage,
  isRoundtableProtocolItem,
  loadNavDockSide,
  saveNavDockSide,
  evaluateChatScrollVisibility,
  shouldShowFloatingUserNavPill,
  pickOlderUserOffsetTarget,
  computeUserMessageNavState,
  formatUserJumpBadge,
  shouldHandleNavShortcut
} from './agent_protocol.js';
import {
  describeFedHostStatus,
  matchPairedCrossHost,
  parseDirectCrossHostCommand,
  renderFedExposurePillHtml,
  renderActiveFedTurnBannerHtml,
  renderFedInlineSlotHtml,
  buildFedErrorRecoveryCard,
  formatFedRedactionsCompact,
  openFedHubModal,
  openFedExposureModal,
  getCachedRemoteFedSessions,
  triggerFedForceTakeover,
  pollFedJobRecord,
  cancelFedJobRecord,
  FED_SVG_GLOBE,
  FED_SVG_WARN
} from './fed.js';
import {
  createInitialStore,
  applyHostUpdateChannelFields,
  persistPrefs,
  setShowRoleFilterBarPref,
  persistHiddenHistory,
  persistAStudioPromoted,
  persistAStudioFolderOpen,
  markRoundtableSummarySeen,
  dismissDoneRoundtableBanner,
  resetHostRoundtableState,
  isAStudioItem,
  recordRecentLaunch,
  applyTheme,
  mergeChatFrame,
  normalizePromptText,
  createOptimisticPrompt,
  reconcileOptimisticPrompts,
  OPTIMISTIC_RECONCILE_DELAY_MS,
  OPTIMISTIC_RUNNING_GRACE_MS,
  isElementRectVisibleInViewport,
  setBoundedMap,
  saveChatSnapshotCache,
  getChatSnapshotCache,
  deleteChatSnapshotCache,
  deleteChatSnapshotCacheByPrefix,
  clearChatSnapshotCache
} from './store.js';
import {
  renderSidebarHtml,
  renderAttentionBarHtml,
  renderRoleFilterBarHtml,
  collectRoleFilterEntries,
  renderRoleFilterAllChipHtml,
  renderRoleFilterChipHtml,
  renderRoleFilterMoreBtnHtml,
  renderRoleFilterPopoverHtml,
  providerBadgeHtml,
  ROLE_COLORS,
  ROLE_COLOR_LABELS,
  normalizeRoleColor,
  roleBadgeText,
  buildRoleTooltip,
  renderRolePillInnerHtml,
  cleanDisplayTitle,
  runStateBadge,
  getAtSuggestStateRank,
  isHardBlockStateReason,
  deriveReviewKind,
  resolveReviewTargetSeq,
  getReviewBannerModel,
  renderChatReviewBannerHtml,
  formatTimerCountdown,
  formatTimerConditionLabel,
  formatTaskElapsed,
  taskKindBadgeMeta,
  formatClockWithSeconds,
  renderHostStatusPopoverHtml,
  renderUpdateChannelSettingControlHtml,
  UI_SVG_PIN,
  UI_SVG_LOCK,
  UI_SVG_BOLT,
  UI_SVG_CLOCK,
  UI_SVG_FOLDER,
  UI_SVG_FILE,
  UI_SVG_IMAGE,
  UI_SVG_WARN,
  UI_SVG_RUN,
  UI_SVG_TAG,
  UI_SVG_USER,
  UI_SVG_CHAT,
  UI_SVG_SEARCH,
  UI_SVG_SPARKLE,
  UI_SVG_BOT,
  buildDisplayEntries,
  buildMessageNodeSpecs,
  renderPendingQuestionHtml,
  renderPendingAuthHtml,
  renderQueueTrayHtml,
  renderSuggestTrayHtml,
  isAuthPromptExpired,
  teamColor,
  teamColorVars,
  resolvePeerAlias,
  resolvePeerLabel
} from './components.js';
import {
  escapeHtml,
  renderMarkdown,
  SELECTION_NOISE_SELECTOR,
  extractSelectionMarkdown,
  shortConvId,
  middleTruncatePath,
  formatFileSize,
  formatShortClock,
  sanitizeQuoteExcerpt,
  buildQuotedPrompt,
  parseUserMessageMeta,
  isImageFilePath,
  isBinaryFilePath
} from './markdown.js';
import { InlineTerminalController } from './inline_term.js';
import { FilePreviewController, MonitorPanelController, openCommandPalette, contextUsageLevel } from './workbench.js';
import {
  SessionFilesController,
  SF_SVG_SESSION_FILES,
  computeAroundSeqBannerState
} from './session_files.js';
import { openShareModal } from './share.js';
import {
  ROLE_PROMPT_MAX_RUNES,
  ROLE_EXTRA_MAX_RUNES,
  validateRoleTextLimits,
  formatRoleLimitExceededMessage
} from './role_validation.js';
import {
  VOICE_POLISH_TIMEOUT_MS,
  VOICE_POLISH_LONG_WAIT_MS,
  VOICE_PTT_HOLD_MS,
  VOICE_POST_DICTATE_PULSE_MS,
  VOICE_POLISH_POST_DICTATE_MIN_RUNES,
  VOICE_SVG_POLISH,
  VOICE_SVG_SPIN,
  VOICE_SVG_BOLT,
  countUnicodeRunes,
  normalizeLeadingSlashInput,
  computeComposerRunModeState,
  renderComposerRunModeBarHtml,
  detectBrowserVoiceCapabilities,
  normalizeVoiceStatus,
  computeVoiceUiAvailability,
  evaluatePolishEligibility,
  insertTextAtCursor,
  mapVoiceApiError,
  createVoiceUndoManager,
  renderVoiceDictationBarHtml,
  renderVoicePolishPreviewHtml,
  renderVoiceUndoBarHtml,
  WebVoiceDictationController
} from './voice_input.js';

const store = createInitialStore();
const fileSizeCache = new Map();
const commandsCache = new Map(); // provider|cwd -> { at, commands }

const BUILTIN_BTW_COMMAND = {
  command: '/btw',
  name: 'btw',
  title: '旁路提问',
  description: '不打断主线，浮层快速旁路问答',
  category: 'builtin',
  source: 'app',
  needs_args: true
};

const BUILTIN_FALLBACK_COMMANDS = [
  BUILTIN_BTW_COMMAND,
  { command: '/clear', name: 'clear', description: '清空当前对话上下文开始新会话', category: 'builtin', confirm: true },
  { command: '/compact', name: 'compact', description: '压缩当前对话上下文', category: 'builtin' },
  { command: '/model', name: 'model', description: '切换模型（打开交互终端）', category: 'builtin', interactive_tui: true },
  { command: '/resume', name: 'resume', description: '切换历史会话（打开交互终端）', category: 'builtin', interactive_tui: true },
  { command: '/rename', name: 'rename', description: '重命名当前对话标题', category: 'builtin' },
  { command: '/plan', name: 'plan', description: '进入规划模式', category: 'builtin' },
  { command: '/help', name: 'help', description: '查看可用命令帮助', category: 'builtin' }
];
const PURE_SHELLS = new Set(['pwsh', 'powershell', 'cmd', 'bash', 'zsh', 'sh', 'fish']);

const FALLBACK_ROLE_PRESETS = {
  presets: [
    {
      role_id: 'coordinator',
      name: '话事人（调度者）',
      badge: '话事人',
      color: 'amber',
      prompt: '你担任当前团队的话事人（调度者），负责拆分目标、分配任务、跟踪进度与汇总验收，避免直接替执行成员大段改代码。',
      supports_guard_write: true,
      default_enforcement: 'prompt_only'
    },
    {
      role_id: 'architect',
      name: '架构师',
      badge: '架构师',
      color: 'indigo',
      prompt: '你担任架构师，负责技术方案设计、接口契约评审、边界与风险把控，优先输出清晰可落地的设计文档与约束。',
      supports_guard_write: true,
      default_enforcement: 'prompt_only'
    },
    {
      role_id: 'reviewer',
      name: '独立评审官',
      badge: '评审官',
      color: 'emerald',
      prompt: '你担任独立评审官，客观审视变更正确性、边界条件、安全与测试充分性，发现问题直接给出证据与修复建议。',
      supports_guard_write: true,
      default_enforcement: 'prompt_only'
    },
    {
      role_id: 'engineer',
      name: '研发工程师',
      badge: '研发',
      color: 'sky',
      prompt: '你担任研发工程师，按既定接口契约与仓库规范高质量完成代码实现与自测验证。',
      supports_guard_write: false,
      default_enforcement: 'prompt_only'
    },
    {
      role_id: 'custom',
      name: '自定义角色',
      badge: '自定义',
      color: 'slate',
      prompt: '',
      supports_guard_write: true,
      default_enforcement: 'prompt_only'
    }
  ],
  colors: ROLE_COLORS.slice(),
  cli_support: { agy: 'hook', claude: 'hook', codex: 'send_compat', pi: 'send_compat', astudio: 'send_compat' }
};

let rolePresetsInFlight = null;
let roleModalOpenSeq = 0;

async function ensureRolePresets(force = false) {
  if (!force && store.rolePresets && Array.isArray(store.rolePresets.presets) && store.rolePresets.presets.length > 0) {
    return store.rolePresets;
  }
  if (!force && rolePresetsInFlight) return rolePresetsInFlight;
  rolePresetsInFlight = (async () => {
    try {
      const resp = await fetchRolePresets();
      if (resp && Array.isArray(resp.presets) && resp.presets.length > 0) {
        store.rolePresets = {
          presets: resp.presets,
          colors: ROLE_COLORS.slice(),
          cli_support: (resp.cli_support && typeof resp.cli_support === 'object')
            ? resp.cli_support
            : FALLBACK_ROLE_PRESETS.cli_support
        };
        return store.rolePresets;
      }
    } catch {}
    return store.rolePresets || FALLBACK_ROLE_PRESETS;
  })();
  try {
    return await rolePresetsInFlight;
  } finally {
    rolePresetsInFlight = null;
  }
}

function roleSummarySig(r) {
  if (!r || typeof r !== 'object') return '';
  return [
    r.role_id || '',
    r.name || '',
    r.badge || '',
    r.color || '',
    r.enforcement || '',
    r.has_extra_constraints ? '1' : '0',
    r.has_custom_prompt ? '1' : '0',
    Number(r.rev || 0)
  ].join('|');
}

function runeCount(str) {
  return Array.from(String(str || '')).length;
}

function truncateRunes(str, max) {
  const chars = Array.from(String(str || ''));
  return chars.length > max ? chars.slice(0, max).join('') : chars.join('');
}

function normalizeTaskInlineText(raw) {
  return String(raw || '').replace(/\s+/g, ' ').trim();
}

function truncateTaskBadgeText(raw, maxRunes = 28) {
  const clean = normalizeTaskInlineText(raw);
  if (!clean) return '';
  const chars = Array.from(clean);
  if (chars.length <= maxRunes) return clean;
  return chars.slice(0, maxRunes).join('') + '…';
}

function buildTaskBadgeView(activeTasks, nowMs = Date.now()) {
  if (!Array.isArray(activeTasks) || activeTasks.length === 0) return null;
  const primaryTask = activeTasks[0] || {};
  const tMeta = taskKindBadgeMeta(primaryTask);
  const elapsedText = formatTaskElapsed(primaryTask.started_at, nowMs);
  const elapsedAttr = primaryTask.started_at
    ? (' data-task-started-at="' + escapeHtml(primaryTask.started_at) + '"')
    : '';
  const stageClean = normalizeTaskInlineText(primaryTask.stage);
  const descClean = normalizeTaskInlineText(primaryTask.description);
  const stageCandidate = (stageClean && stageClean !== tMeta.label) ? stageClean : '';
  const descCandidate = truncateTaskBadgeText(descClean, 28);
  const subtext = stageCandidate || ((descCandidate && descCandidate !== tMeta.label) ? descCandidate : '');
  const stageText = subtext ? (' · ' + subtext) : '';
  const cntSuffix = activeTasks.length > 1 ? (' ×' + activeTasks.length) : '';
  const html = '<span aria-hidden="true">' + tMeta.icon + '</span>'
    + '<span>' + escapeHtml(tMeta.label) + '</span>'
    + (stageText ? '<span class="task-chip-stage">' + escapeHtml(stageText) + '</span>' : '')
    + (elapsedText ? ('<span class="task-chip-cd"' + elapsedAttr + '>' + escapeHtml(elapsedText) + '</span>') : '')
    + (cntSuffix ? '<span>' + escapeHtml(cntSuffix) + '</span>' : '')
    + '<span aria-hidden="true">▾</span>';

  const titleParts = [];
  const pushTitle = part => {
    if (part && !titleParts.includes(part)) titleParts.push(part);
  };
  pushTitle(tMeta.label);
  pushTitle(descClean);
  pushTitle(stageClean);
  if (activeTasks.length > 1) pushTitle('共 ' + activeTasks.length + ' 个活跃后台任务');
  const title = titleParts.length
    ? (titleParts.join(' · ') + ' · 点击查看详情')
    : '点击查看当前会话活跃后台任务';

  const ariaParts = [];
  const pushAria = part => {
    if (part && !ariaParts.includes(part)) ariaParts.push(part);
  };
  pushAria(tMeta.label);
  pushAria(subtext);
  if (elapsedText) pushAria('已运行 ' + elapsedText);
  if (activeTasks.length > 1) pushAria('共 ' + activeTasks.length + ' 个活跃任务');
  const ariaLabel = ariaParts.join('，') || '当前会话活跃后台任务';

  return { html, title, ariaLabel, subtext };
}

function buildTasksPopoverHtml(tasks, { cid = '', pid = 0, nowMs = Date.now() } = {}) {
  if (!Array.isArray(tasks) || tasks.length === 0) return '';
  let html = '<div class="popover-label">活跃后台任务 (' + tasks.length + ')</div>'
    + '<div class="timer-pop-list">';
  for (const t of tasks) {
    if (!t) continue;
    const meta = taskKindBadgeMeta(t);
    const elapsed = formatTaskElapsed(t.started_at, nowMs);
    const elapsedAttr = t.started_at
      ? (' data-task-started-at="' + escapeHtml(t.started_at) + '" data-task-prefix="已运行 "')
      : '';
    const startedClock = t.started_at ? formatShortClock(t.started_at) : '';
    const metaParts = [
      t.task_id || '',
      startedClock ? ('启动于 ' + startedClock) : '',
      t.log_bytes > 0 ? ('日志 ' + formatFileSize(t.log_bytes)) : ''
    ].filter(Boolean);
    const descText = normalizeTaskInlineText(t.description) || normalizeTaskInlineText(t.task_id) || '后台任务';
    const stageText = normalizeTaskInlineText(t.stage);
    const showStage = Boolean(stageText && stageText !== descText);
    html += '<div class="timer-pop-item">'
      + '<div class="timer-pop-head">'
      + '<span class="task-pop-badge">' + meta.icon + ' ' + escapeHtml(meta.label) + '</span>'
      + (elapsed ? ('<span class="task-pop-cd"' + elapsedAttr + '>' + escapeHtml('已运行 ' + elapsed) + '</span>') : '')
      + '</div>'
      + '<div class="timer-pop-desc">' + escapeHtml(descText) + '</div>'
      + (showStage ? '<div class="task-pop-stage">' + escapeHtml(stageText) + '</div>' : '')
      + (metaParts.length ? '<div class="timer-pop-meta">' + escapeHtml(metaParts.join(' · ')) + '</div>' : '')
      + '</div>';
  }
  html += '</div>';
  if (cid || pid > 0) {
    html += '<div class="popover-sep"></div>'
      + '<button type="button" class="popover-item" data-timer-monitor-cid="' + escapeHtml(cid) + '" data-timer-monitor-pid="' + Number(pid || 0) + '">在任务面板查看详情</button>';
  }
  return html;
}

function inferCliKey(provider, conversationId = '') {
  const p = String(provider || '').trim().toLowerCase();
  if (p === 'agy-desktop' || p === 'agy') return 'agy';
  if (p === 'claude' || p === 'codex' || p === 'pi' || p === 'astudio') return p;
  const cid = String(conversationId || '').trim().toLowerCase();
  if (cid.startsWith('claude:')) return 'claude';
  if (cid.startsWith('codex:')) return 'codex';
  if (cid.startsWith('pi:')) return 'pi';
  if (cid.startsWith('astudio:')) return 'astudio';
  if (cid.startsWith('agy-desktop:') || cid) return 'agy';
  return '';
}

function syncSessionRoleState({ conversationId = '', pid = 0, summary = null } = {}) {
  const normPid = Number(pid || 0);
  const nextSummary = summary || null;
  for (const t of store.tabs) {
    if ((conversationId && t.conversation_id === conversationId) || (normPid > 0 && Number(t.wt_pid || 0) === normPid)) {
      t.role = nextSummary;
    }
  }
  for (const c of store.conversations) {
    if (conversationId && c.conversation_id === conversationId) {
      c.role = nextSummary;
    }
  }
  const a = store.active;
  if (!a.rootConversationId) {
    const matchActive = (conversationId && a.conversationId === conversationId)
      || (normPid > 0 && Number(a.boundPid || 0) === normPid);
    if (matchActive) {
      a.role = nextSummary;
    }
  }
  renderSidebar();
  if (!pureTermMode) renderChatHeader();
}

function buildAliasByConvIdMap() {
  const m = new Map();
  const put = (cid, alias) => {
    if (!cid) return;
    const clean = String(alias || '').trim();
    m.set(cid, clean);
    const sc = shortConvId(cid);
    if (sc) m.set(sc, clean);
  };
  for (const c of (store.conversations || [])) {
    if (c && c.conversation_id) put(c.conversation_id, c.alias);
  }
  for (const t of (store.tabs || [])) {
    if (t && t.conversation_id) put(t.conversation_id, t.alias);
  }
  return m;
}

function syncSessionAliasState({
  conversationId = '',
  pid = 0,
  alias = '',
  clearOwnerCid = '',
  clearOwnerPid = 0
} = {}) {
  const normPid = Number(pid || 0);
  const nextAlias = String(alias || '').trim();
  const normOwnerPid = Number(clearOwnerPid || 0);

  if (clearOwnerCid || normOwnerPid > 0) {
    for (const t of store.tabs) {
      if ((clearOwnerCid && t.conversation_id === clearOwnerCid) || (normOwnerPid > 0 && Number(t.wt_pid || 0) === normOwnerPid)) {
        t.alias = '';
      }
    }
    for (const c of store.conversations) {
      if (clearOwnerCid && c.conversation_id === clearOwnerCid) {
        c.alias = '';
      }
    }
  }
  if (nextAlias) {
    const lowNext = nextAlias.toLowerCase();
    for (const t of store.tabs) {
      const sameTarget = (conversationId && t.conversation_id === conversationId)
        || (normPid > 0 && Number(t.wt_pid || 0) === normPid);
      if (!sameTarget && String(t.alias || '').trim().toLowerCase() === lowNext) {
        t.alias = '';
      }
    }
    for (const c of store.conversations) {
      const sameTarget = conversationId && c.conversation_id === conversationId;
      if (!sameTarget && String(c.alias || '').trim().toLowerCase() === lowNext) {
        c.alias = '';
      }
    }
  }

  let blankAliasChanged = false;
  for (const t of store.tabs) {
    if ((conversationId && t.conversation_id === conversationId) || (normPid > 0 && Number(t.wt_pid || 0) === normPid)) {
      t.alias = nextAlias;
      if (!t.conversation_id) {
        if (nextAlias) {
          t.mention_label = '';
        } else {
          blankAliasChanged = true;
        }
      }
    }
  }
  for (const c of store.conversations) {
    if (conversationId && c.conversation_id === conversationId) {
      c.alias = nextAlias;
    }
  }
  const a = store.active;
  if (!a.rootConversationId) {
    const matchActive = (conversationId && a.conversationId === conversationId)
      || (normPid > 0 && Number(a.boundPid || 0) === normPid);
    if (matchActive) {
      a.alias = nextAlias;
    } else if ((clearOwnerCid && a.conversationId === clearOwnerCid) || (normOwnerPid > 0 && Number(a.boundPid || 0) === normOwnerPid)) {
      a.alias = '';
    }
  }
  renderSidebar();
  if (!pureTermMode) renderChatHeader();
  if (blankAliasChanged) {
    refreshConversationsList(false, { tabsOnly: true });
  }
}

// DOM refs
const $ = id => document.getElementById(id);
const hostOsBadge = $('hostOsBadge');
const hostNameEl = $('hostName');
const hostBetaBadge = $('hostBetaBadge');
const hostSubEl = $('hostSub');
const connDot = $('connDot');
const globalSearchInput = $('globalSearchInput');
const btnClearGlobalSearch = $('btnClearGlobalSearch');
const roleFilterBar = $('roleFilterBar');
const attentionBar = $('attentionBar');
const sidebarRoundtableBanner = $('sidebarRoundtableBanner');
const sidebarList = $('sidebarList');
const hostBlock = $('hostBlock');
const btnRemoteWebBadge = $('btnRemoteWebBadge');
const btnSidebarFedPill = $('btnSidebarFedPill');
const remoteOfflineBanner = $('remoteOfflineBanner');
const remoteExpiredRoot = $('remoteExpiredRoot');
const btnNewChat = $('btnNewChat');
const btnSidebarTerminal = $('btnSidebarTerminal');
const btnGlobalMore = $('btnGlobalMore');

const appShellEl = $('appShell');
const btnMobileBack = $('btnMobileBack');
const btnToggleSidebar = $('btnToggleSidebar');
const btnQuickPalette = $('btnQuickPalette');
const sidebarEl = $('sidebar');
const resizerLeft = $('resizerLeft');
const resizerRight = $('resizerRight');
const workbenchBackdrop = $('workbenchBackdrop');
const workbenchEl = $('workbench');
const wbFilesTabBtn = workbenchEl ? workbenchEl.querySelector('[data-wb-tab="files"]') : null;
const wbTermTabBtn = workbenchEl ? workbenchEl.querySelector('[data-wb-tab="term"]') : null;
const btnWbMobileBack = $('btnWbMobileBack');
const btnWbToggleSidebar = $('btnWbToggleSidebar');
const wbPureTitleWrap = $('wbPureTitleWrap');
const wbPureTitle = $('wbPureTitle');
const wbPureSub = $('wbPureSub');
const btnWbSwitchToChat = $('btnWbSwitchToChat');
const btnCloseWorkbench = $('btnCloseWorkbench');
const wbPaneFiles = $('wbPaneFiles');
const wbPaneTerm = $('wbPaneTerm');
const wbPaneMonitor = $('wbPaneMonitor');
const wbPanePreview = $('wbPanePreview');
const wbFilesMount = $('wbFilesMount');
const wbTermStatus = $('wbTermStatus');
const wbTermMount = $('wbTermMount');
const btnWbFontDec = $('btnWbFontDec');
const btnWbFontInc = $('btnWbFontInc');
const btnWbRefit = $('btnWbRefit');
const btnWbFitMode = $('btnWbFitMode');
const btnWbRO = $('btnWbRO');
const btnWbFullscreen = $('btnWbFullscreen');
const wbMonitorMount = $('wbMonitorMount');
const wbPreviewMount = $('wbPreviewMount');
const chatMainEl = $('chatMain');
const pendingCardsEl = $('pendingCards');
const chatFooterEl = $('chatFooter');
const chatTitleWrap = $('chatTitleWrap');
const chatProviderIconEl = $('chatProviderIcon');
const chatTitleEl = $('chatTitle');
const chatPinIconEl = $('chatPinIcon');
const chatSubtitleEl = $('chatSubtitle');
const chatSubtitleLeftEl = $('chatSubtitleLeft');
const chatCtxBadgeEl = $('chatCtxBadge');
const btnChatDismissState = $('btnChatDismissState');
const chatPillsRowEl = $('chatPillsRow');
const btnChatRoleBadge = $('btnChatRoleBadge');
const btnChatRoundtableBadge = $('btnChatRoundtableBadge');
const btnChatFedBadge = $('btnChatFedBadge');
const fedTurnBanner = $('fedTurnBanner');
const chatReviewBanner = $('chatReviewBanner');
const aroundSeqBanner = $('aroundSeqBanner');
const fedAlertSlot = $('fedAlertSlot');
const btnChatAliasBadge = $('btnChatAliasBadge');
if (globalSearchInput) {
  globalSearchInput.placeholder = '搜索标题、别名或 #短码…';
}
const btnChatTeamBadge = $('btnChatTeamBadge');
const btnChatTaskBadge = $('btnChatTaskBadge');
const btnChatTimerBadge = $('btnChatTimerBadge');
const btnChatTerminal = $('btnChatTerminal');
const btnChatFiles = $('btnChatFiles');
const btnChatMonitor = $('btnChatMonitor');
const monitorBadge = $('monitorBadge');
const btnChatMore = $('btnChatMore');

const chatSearchBar = $('chatSearchBar');
const chatSearchInput = $('chatSearchInput');
const chatSearchCount = $('chatSearchCount');
const btnSearchPrev = $('btnSearchPrev');
const btnSearchNext = $('btnSearchNext');
const btnSearchClose = $('btnSearchClose');

const chatBodyEl = $('chatBody');
const chatMessages = $('chatMessages');
const chatNavDock = $('chatNavDock');
const chatNavDropHint = $('chatNavDropHint');
const chatNavJumpBadge = $('chatNavJumpBadge');
const chatNavUserPill = $('chatNavUserPill');
const btnNavUserPrev = $('btnNavUserPrev');
const btnNavUserNext = $('btnNavUserNext');
const btnNavDockFlip = $('btnNavDockFlip');
const btnScrollBottom = $('btnScrollBottom');
const selectionActionBar = $('selectionActionBar');
const btnSelectionQuote = $('btnSelectionQuote');
const selectionActionSep = $('selectionActionSep');
const btnSelectionShare = $('btnSelectionShare');
const authPromptSlot = $('authPromptSlot');
const questionSlot = $('questionSlot');

const barResume = $('barResume');
const btnResumeNow = $('btnResumeNow');
const btnResumeCustom = $('btnResumeCustom');
const barSideSession = $('barSideSession');
const sideSessionLabel = $('sideSessionLabel');
const btnReturnMainSession = $('btnReturnMainSession');

const composerWrap = $('composerWrap');
const queueTray = $('queueTray');
const suggestTray = $('suggestTray');
const composerCard = $('composerCard');
const composerRunModeBar = $('composerRunModeBar');
const quotePreviewBar = $('quotePreviewBar');
const voiceDictationBar = $('voiceDictationBar');
const voicePolishPreview = $('voicePolishPreview');
const voiceUndoBar = $('voiceUndoBar');
const attachStrip = $('attachStrip');
const composerInput = $('composerInput');
const imageFileInput = $('imageFileInput');
const btnLocalAdd = $('btnLocalAdd');
const btnPickImage = $('btnPickImage');
const btnInsertAt = $('btnInsertAt');
const btnVoiceDictate = $('btnVoiceDictate');
const btnPolishDraft = $('btnPolishDraft');
const composerHint = $('composerHint');
const btnSendAction = $('btnSendAction');

let composerRunSendMode = 'queue'; // 'queue' | 'steer' (S1-b single-shot steer, auto-resets to 'queue')

const popoverRoot = $('popoverRoot');
const modalRoot = $('modalRoot');
const confirmRoot = $('confirmRoot');
const lightboxRoot = $('lightboxRoot');
const toastRoot = $('toastRoot');

const MAX_LIGHTBOX_IMAGE_BYTES = 20 * 1024 * 1024; // 20 MiB cap for lightbox preview
const STREAM_RENDER_THROTTLE_MS = 80;
const MAX_LOCAL_PATHS = 20;
const MAX_PENDING_QUOTES = 100;
const MAX_PENDING_ATTACHMENTS = 16;
const DEFAULT_LOCAL_PATHS_PROMPT = '请读取并查看上述路径内容。';

function isLocalHostClient() {
  const h = (location && location.hostname) ? location.hostname.toLowerCase() : '';
  return h === '127.0.0.1' || h === 'localhost' || h === '::1' || h === '[::1]';
}

function canUseLocalPaths() {
  return isLocalHostClient() && !!store.host.localDesktop;
}

function syncLocalDesktopUi() {
  const localMode = canUseLocalPaths();
  if (btnLocalAdd) btnLocalAdd.classList.toggle('hidden', !localMode);
  if (btnPickImage) btnPickImage.classList.toggle('hidden', localMode);
  if (composerInput) {
    composerInput.placeholder = localMode
      ? '输入消息...（/ 命令，@ 提及会话或路径，Ctrl+V 可零上传直引本机文件/目录路径）'
      : '输入消息...（/ 命令，@ 提及会话或路径，支持粘贴/拖拽图片）';
  }
}

let selectionQuoteDraft = null;

const lightboxState = {
  open: false,
  items: [], // [{ path, name }]
  index: 0,
  scale: 1,
  tx: 0,
  ty: 0,
  natW: 0,
  natH: 0,
  fitW: 0,
  fitH: 0,
  blobUrl: '',
  abortCtrl: null,
  dragging: false,
  dragMoved: false,
  dragDownOnStage: false,
  dragStartX: 0,
  dragStartY: 0,
  dragBaseTx: 0,
  dragBaseTy: 0
};
let followBottom = true;
let fabIdleTimer = null;
let draftSyncTimer = null;
let draftSyncSeq = 0;
let draftAbortCtrl = null;
let draftPendingClear = false;
let lastClearedDraftNorm = '';
let lastClearedDraftAt = 0;
let localDraftDirty = false;
let globalSearchTimer = null;
let convPollTimer = null;
let convPollCount = 0;
let convRefreshSeq = 0;
let lastTabSig = '';
let lastSidebarHtml = '';
let lastRoleFilterHtml = '';
let lastAttentionHtml = '';
const attentionCycleIdx = { needs_review: -1, error: -1 };
const dismissingStateKeys = new Set();
let lastGapBackfillAt = 0;
let activeSocketGen = 0;
let openSessionSeq = 0;
let suppressDraftSync = false;
let workbenchOpen = false;
let workbenchTab = 'term'; // 'term' | 'monitor' | 'preview'
let pureTermMode = false;
let frameRenderTimer = null;
let frameRenderRaf = 0;
let lastFrameRenderAt = 0;
let pendingFrameRender = null;
let authExpireTimer = null;
let optimisticReconcileTimer = null;
let reconcilingOptimistic = false;
let primaryActionInFlight = false;
const retryingOptIds = new Set();

const inlineTerm = new InlineTerminalController({
  mountEl: wbTermMount,
  statusEl: wbTermStatus,
  fitBtn: btnWbFitMode,
  roBtn: btnWbRO,
  onAuthPrompt(ap) {
    if (!ap || !ap.prompt_id || isAuthPromptExpired(ap)) return;
    const cur = store.active.pendingAuthPrompt;
    if (
      !cur ||
      cur.prompt_id !== ap.prompt_id ||
      (cur.echo_state || '') !== (ap.echo_state || '') ||
      cur.kind !== ap.kind
    ) {
      store.active.pendingAuthPrompt = ap;
      renderPendingCards();
    }
  }
});

const filePreview = new FilePreviewController({
  mountEl: wbPreviewMount,
  onCopy: copyText
});

const monitorPanel = new MonitorPanelController({
  mountEl: wbMonitorMount,
  onCopy: copyText,
  onRender: () => syncTimerCountdownTicker(),
  onOpenSubSession({ conversationId, isMain, title }) {
    const mainPid = store.active.rootBoundPid || store.active.boundPid;
    const rootCid = store.active.rootConversationId || store.active.conversationId;
    if (isMain) {
      if (!store.active.rootConversationId && store.active.conversationId === conversationId) return;
      openConversation({ conversationId, pid: mainPid });
    } else {
      if (store.active.rootConversationId && store.active.conversationId === conversationId) return;
      openConversation({
        conversationId,
        pid: 0,
        rootConversationId: rootCid,
        rootBoundPid: mainPid,
        sideLabel: title
      });
    }
  },
  onPreviewFile(path) {
    openWorkbench('preview', { filePath: path });
  }
});

let workbenchReturnFocusEl = null;
let jumpMessageReqGen = 0;

const sessionFilesPanel = new SessionFilesController({
  mountEl: wbFilesMount,
  onOpenImage(filePath, galleryPaths) {
    openImageLightbox(filePath, galleryPaths);
  },
  onPreviewFile(filePath) {
    openWorkbench('preview', { filePath, fromFiles: true });
  },
  onLocateSeq(seq) {
    if (window.innerWidth <= 1120 && workbenchOpen && !pureTermMode) {
      closeWorkbench({ restoreFocus: false });
    }
    jumpToMessageSeq(seq);
  },
  onToast: showToast,
  getSessionGen: () => openSessionSeq
});

function isAStudioVirtualPid(pid) {
  const n = Number(pid || 0);
  return n >= 0x7F000000 && n <= 0x7FFFFFFF;
}

function isActiveAStudioSession() {
  const a = store.active;
  return a.provider === 'astudio'
    || String(a.conversationId || '').toLowerCase().startsWith('astudio:')
    || String(a.rootConversationId || '').toLowerCase().startsWith('astudio:')
    || isAStudioVirtualPid(a.boundPid || 0);
}

function activeTerminalPid() {
  if (isActiveAStudioSession()) return 0;
  const a = store.active;
  const pid = a.boundPid || a.rootBoundPid || 0;
  return isAStudioVirtualPid(pid) ? 0 : pid;
}

function isFocusInTerminal() {
  const el = document.activeElement;
  return !!(el && el.closest && el.closest('#wbTermMount, .xterm'));
}

function buildTabTitlePrefix(activeRunState = '') {
  let reviewCnt = 0;
  let errorCnt = 0;
  for (const t of store.tabs) {
    if (!t.has_agy && t.run_state !== 'needs_review' && t.run_state !== 'error') continue;
    if (t.run_state === 'needs_review') reviewCnt++;
    else if (t.run_state === 'error') errorCnt++;
  }
  if (reviewCnt > 0 && errorCnt > 0) return '(' + reviewCnt + '待处理·' + errorCnt + '异常) ';
  if (reviewCnt > 0) return '(' + reviewCnt + '待处理) ';
  if (errorCnt > 0) return '(' + errorCnt + '异常) ';
  if (activeRunState === 'running') return '⟳ ';
  return '';
}

function updateDocumentTitle(customTitle = '') {
  if (store.activeRoundtable && store.activeRoundtable.roundtable_id) {
    const rt = store.activeRoundtable;
    const cleanRtTitle = stripRoundtableMachineNoise(cleanDisplayTitle(rt.topic || '')) || '多模型圆桌讨论';
    document.title = '圆桌 · ' + cleanRtTitle + ' - iFlyTerm';
    return;
  }
  const a = store.active;
  const hasSession = !!(a.conversationId || a.boundPid > 0);
  const prefix = buildTabTitlePrefix(hasSession ? a.runState : '');
  if (customTitle) {
    document.title = prefix + cleanDisplayTitle(customTitle) + ' - iFlyTerm';
    return;
  }
  if (!hasSession) {
    document.title = prefix + 'iFlyTerm 对话';
    return;
  }
  document.title = prefix + (cleanDisplayTitle(a.title) || 'iFlyTerm') + ' - iFlyTerm';
}

function syncPureTerminalHeader(tab, { confirmedGone = false } = {}) {
  if (!pureTermMode) return;
  const pid = store.active.boundPid || 0;
  const title = cleanDisplayTitle((tab && tab.title) || store.active.title) || ('终端 #' + pid);
  if (tab) {
    store.active.runState = tab.run_state || 'idle';
    store.active.stateReason = tab.state_reason || '';
    store.active.stateSeq = Number(tab.state_seq || 0);
  }
  const parts = [];
  const curRunState = (tab && tab.run_state) || store.active.runState || 'idle';
  const curReason = String((tab && tab.state_reason) || store.active.stateReason || '').trim();
  if (curRunState === 'needs_review' || curRunState === 'error' || curRunState === 'waiting') {
    const b = runStateBadge(curRunState, true, false);
    parts.push(curReason ? (b.label + ' · ' + curReason) : b.label);
  }
  if (pid > 0) parts.push('PID ' + pid);
  if (tab && tab.cwd) parts.push(tab.cwd);
  else if (confirmedGone && pid > 0) parts.push('终端已关闭');
  else if (store.active.cwd) parts.push(store.active.cwd);
  wbPureTitle.textContent = title;
  wbPureSub.textContent = parts.join(' · ');
  const canSwitchToChat = !!(tab && tab.has_agy);
  btnWbSwitchToChat.classList.toggle('hidden', !canSwitchToChat);
  if (canSwitchToChat) {
    btnWbSwitchToChat.dataset.convId = tab.conversation_id || '';
    btnWbSwitchToChat.dataset.pid = String(tab.wt_pid || pid);
  }
  updateDocumentTitle(title);
}

function exitPureTerminalMode({ keepWorkbench = false } = {}) {
  if (!pureTermMode) return;
  pureTermMode = false;
  appShellEl.classList.remove('pure-term-mode');
  wbPureTitleWrap.classList.add('hidden');
  btnWbMobileBack.classList.add('hidden');
  btnWbToggleSidebar.classList.add('hidden');
  btnWbSwitchToChat.classList.add('hidden');
  // Restore pendingCards slot back into chatMain right above chatFooter.
  if (pendingCardsEl && chatMainEl && chatFooterEl && pendingCardsEl.parentElement !== chatMainEl) {
    chatMainEl.insertBefore(pendingCardsEl, chatFooterEl);
  }
  if (!keepWorkbench) {
    closeWorkbench();
  }
}

function stashActiveChatSnapshot() {
  if (store.activeRoundtable && store.activeRoundtable.roundtable_id) {
    return;
  }
  const a = store.active;
  if (
    !a ||
    !a.conversationId ||
    !a.initialized ||
    a.snapshotCacheInvalidated ||
    (a.windowMode === 'around_seq' && a.hasMoreNewer) ||
    store.hiddenHistory.has(a.conversationId) ||
    !Array.isArray(a.items) ||
    a.items.length === 0
  ) {
    return;
  }
  if (!isChatMessagesVisible()) {
    // Container is hidden (e.g. mobile list view with display:none -> clientHeight === 0).
    // Never overwrite previously captured real scrollState with polluted { atBottom: true, scrollTop: 0 }.
    return;
  }
  const scrollState = { atBottom: followBottom || isNearBottom(), scrollTop: chatMessages.scrollTop };
  saveChatSnapshotCache(store, a, scrollState);
}

function invalidateAStudioSnapshotCaches() {
  deleteChatSnapshotCacheByPrefix(store, 'astudio:');
  if (store.active && String(store.active.conversationId || '').toLowerCase().startsWith('astudio:')) {
    store.active.snapshotCacheInvalidated = true;
  }
}

function leavePureTerminalToWelcome() {
  stashActiveChatSnapshot();
  closeBtwDrawer();
  stashActivePendingAttachments();
  exitPureTerminalMode();
  const a = store.active;
  a.conversationId = '';
  a.rootConversationId = '';
  a.rootBoundPid = 0;
  a.sideLabel = '';
  a.boundPid = 0;
  a.title = '';
  a.alias = '';
  a.provider = '';
  a.cwd = '';
  a.runState = 'idle';
  a.stateReason = '';
  a.stateSeq = 0;
  a.reviewKind = '';
  a.reviewTargetSeq = 0;
  a.pendingFocusReview = false;
  a.autoFocusedReviewKey = '';
  a.items = [];
  a.hasMore = false;
  a.windowMode = 'tail';
  a.anchorSeq = 0;
  a.hasMoreNewer = false;
  a.loadedOlder = false;
  a.loadingMore = false;
  a.queuedPrompts = [];
  a.pendingQuestion = null;
  a.pendingAuthPrompt = null;
  a.context = null;
  a.team = null;
  a.role = null;
  a.runningTasksCount = 0;
  a.runningSubagentsCount = 0;
  a.activeTimers = [];
  a.activeTimersLoaded = false;
  a.activeTasks = [];
  a.activeTasksLoaded = false;
  a.planSteps = [];
  store.ui.planStepsCollapsed = false;
  a.fedExposure = null;
  a.activeFedTurn = null;
  a.fedStateLoaded = false;
  a.inRoundtable = false;
  a.activeRoundtableId = '';
  a.activeRoundtableCount = 0;
  a.roundtableTopic = '';
  a.roundtableRound = 0;
  a.roundtableMaxRounds = 0;
  a.roundtablePhase = '';
  a.roundtableSeatState = '';
  store.fed.inlineAlert = null;
  renderFedInlineSlot();
  cancelOptimisticReconcile();
  retryingOptIds.clear();
  a.initialized = false;
  a.snapshotCacheInvalidated = false;
  a.optimistic = [];
  if (a.reconciledUserSeqs instanceof Set) a.reconciledUserSeqs.clear();
  a.highlightSeq = 0;
  a.wsStatus = 'idle';
  hideSelectionQuoteFab();
  document.body.classList.remove('mobile-chat-open');
  syncUrl('', 0);
  renderSidebar();
  renderChatHeader();
  renderMessages();
  renderPendingCards();
  renderAroundSeqBanner();
  renderFooterMode();
}

function openPureTerminal(pid, tabHint = null) {
  const numPid = Number(pid || 0);
  if (numPid <= 0) return;
  stashActiveChatSnapshot();
  exitRoundtableView({ skipRender: true });
  cleanupVoiceTransientOnSessionChange({ clearUndo: true });
  openSessionSeq++;
  closeBtwDrawer();
  cancelPendingDraftSync();
  draftPendingClear = false;
  lastClearedDraftNorm = '';
  lastClearedDraftAt = 0;
  cancelScheduledFrameRender();
  chatSocket.disconnect();
  closeSuggest();
  closePopover();
  hideSelectionQuoteFab();
  stashActivePendingAttachments();
  closeInChatSearch({ skipRender: true });

  const tab = tabHint || store.tabs.find(t => t.wt_pid === numPid) || null;
  const a = store.active;
  a.conversationId = '';
  a.rootConversationId = '';
  a.rootBoundPid = 0;
  a.sideLabel = '';
  a.boundPid = numPid;
  a.title = (tab && tab.title) || ('终端 #' + numPid);
  a.alias = '';
  a.provider = '';
  a.cwd = (tab && tab.cwd) || '';
  a.runState = (tab && tab.run_state) || 'idle';
  a.stateReason = (tab && tab.state_reason) || '';
  a.stateSeq = Number((tab && tab.state_seq) || 0);
  a.reviewKind = (tab && tab.review_kind) || '';
  a.reviewTargetSeq = Number((tab && tab.review_target_seq) || 0);
  a.pendingFocusReview = false;
  a.autoFocusedReviewKey = '';
  a.items = [];
  a.hasMore = false;
  a.windowMode = 'tail';
  a.anchorSeq = 0;
  a.hasMoreNewer = false;
  a.loadedOlder = false;
  a.loadingMore = false;
  a.queuedPrompts = [];
  a.pendingQuestion = null;
  a.pendingAuthPrompt = null;
  a.context = null;
  a.team = null;
  a.role = null;
  a.runningTasksCount = 0;
  a.runningSubagentsCount = 0;
  a.activeTimers = [];
  a.activeTimersLoaded = false;
  a.activeTasks = [];
  a.activeTasksLoaded = false;
  a.planSteps = [];
  store.ui.planStepsCollapsed = false;
  a.fedExposure = null;
  a.activeFedTurn = null;
  a.fedStateLoaded = false;
  a.inRoundtable = false;
  a.activeRoundtableId = '';
  a.activeRoundtableCount = 0;
  a.roundtableTopic = '';
  a.roundtableRound = 0;
  a.roundtableMaxRounds = 0;
  a.roundtablePhase = '';
  a.roundtableSeatState = '';
  store.fed.inlineAlert = null;
  renderFedInlineSlot();
  cancelOptimisticReconcile();
  retryingOptIds.clear();
  a.initialized = false;
  a.snapshotCacheInvalidated = false;
  a.optimistic = [];
  if (a.reconciledUserSeqs instanceof Set) a.reconciledUserSeqs.clear();
  a.highlightSeq = 0;
  a.wsStatus = 'idle';

  pureTermMode = true;
  appShellEl.classList.add('pure-term-mode');
  wbPureTitleWrap.classList.remove('hidden');
  btnWbMobileBack.classList.remove('hidden');
  btnWbToggleSidebar.classList.remove('hidden');
  // Move pendingCards into wbPaneTerm so AskPass/sudo prompts remain visible in pure terminal mode.
  if (pendingCardsEl && wbPaneTerm && pendingCardsEl.parentElement !== wbPaneTerm) {
    wbPaneTerm.insertBefore(pendingCardsEl, wbTermMount);
  }
  syncPureTerminalHeader(tab);
  renderPendingCards();
  sessionFilesPanel.resetForSessionChange();
  renderAroundSeqBanner();

  document.body.classList.add('mobile-chat-open');
  syncUrl('', numPid);
  renderSidebar();
  openWorkbench('term');
  requestAnimationFrame(() => {
    if (pureTermMode && workbenchOpen && workbenchTab === 'term') {
      inlineTerm.applyResize(false, 40);
    }
  });
}

function openWorkbench(tab, opts = {}) {
  workbenchOpen = true;
  workbenchTab = pureTermMode ? 'term' : (tab || workbenchTab);
  if (opts && opts.returnFocusEl) {
    workbenchReturnFocusEl = opts.returnFocusEl;
  }
  workbenchEl.classList.remove('hidden');
  if (workbenchBackdrop) workbenchBackdrop.classList.toggle('hidden', pureTermMode);
  resizerRight.classList.toggle('hidden', pureTermMode);

  workbenchEl.querySelectorAll('[data-wb-tab]').forEach(b => {
    b.classList.toggle('active', b.dataset.wbTab === workbenchTab);
  });
  if (wbPaneFiles) wbPaneFiles.classList.toggle('hidden', workbenchTab !== 'files');
  wbPaneTerm.classList.toggle('hidden', workbenchTab !== 'term');
  wbPaneMonitor.classList.toggle('hidden', workbenchTab !== 'monitor');
  wbPanePreview.classList.toggle('hidden', workbenchTab !== 'preview');
  if (btnChatFiles) {
    btnChatFiles.classList.toggle('active', workbenchOpen && workbenchTab === 'files');
  }

  if (workbenchTab === 'term') {
    monitorPanel.stop();
    sessionFilesPanel.stop();
    inlineTerm.attach(activeTerminalPid());
  } else {
    // Always restore host terminal size & close inline WS when leaving term tab
    inlineTerm.detach();
    if (workbenchTab === 'files') {
      monitorPanel.stop();
      sessionFilesPanel.start(() => ({
        conversationId: store.active.conversationId,
        boundPid: store.active.rootConversationId ? 0 : store.active.boundPid
      }));
    } else if (workbenchTab === 'monitor') {
      sessionFilesPanel.stop();
      monitorPanel.start(() => ({
        conversationId: store.active.conversationId,
        rootConversationId: store.active.rootConversationId || store.active.conversationId,
        boundPid: store.active.rootBoundPid || store.active.boundPid,
        title: store.active.title
      }));
    } else {
      monitorPanel.stop();
      sessionFilesPanel.stop();
      const previewOpts = opts && opts.fromFiles
        ? { backLabel: '会话文件', onBack: () => openWorkbench('files') }
        : { preserveBack: !(opts && opts.filePath) };
      if (opts.filePath) {
        filePreview.open(opts.filePath, previewOpts);
      } else if (!filePreview.currentPath) {
        filePreview.open('', previewOpts);
      }
    }
  }
  syncTimerCountdownTicker();
  clampPanelWidths();
}

function closeWorkbench({ restoreFocus = false } = {}) {
  if (pureTermMode) return;
  workbenchOpen = false;
  inlineTerm.detach();
  monitorPanel.stop();
  sessionFilesPanel.stop();
  filePreview.clearBlob();
  workbenchEl.classList.add('hidden');
  if (workbenchBackdrop) workbenchBackdrop.classList.add('hidden');
  resizerRight.classList.add('hidden');
  if (btnChatFiles) btnChatFiles.classList.remove('active');
  const focusBack = restoreFocus ? workbenchReturnFocusEl : null;
  workbenchReturnFocusEl = null;
  if (focusBack && focusBack.isConnected && !focusBack.classList.contains('hidden') && typeof focusBack.focus === 'function') {
    try { focusBack.focus({ preventScroll: true }); } catch {}
  }
  syncTimerCountdownTicker();
  clampPanelWidths();
}

function toggleSidebarCollapsed() {
  if (window.innerWidth < 768) return;
  const collapsed = sidebarEl.classList.toggle('collapsed');
  resizerLeft.classList.toggle('hidden', collapsed);
  clampPanelWidths();
}

const RESIZER_MIN_SIDEBAR = 268;
const RESIZER_MAX_SIDEBAR = 480;
const RESIZER_MIN_WORKBENCH = 320;
const RESIZER_MAX_WORKBENCH = 820;
const RESIZER_MIN_CHAT_MAIN = 360;
const RESIZER_BAR_W = 5;

function readCssPx(prop, fallback) {
  const raw = document.documentElement.style.getPropertyValue(prop);
  const parsed = parseInt(raw, 10);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : fallback;
}

function clampPanelWidths({ preferredSidebar = null, preferredWorkbench = null } = {}) {
  const vw = window.innerWidth;
  if (vw < 768 || pureTermMode) return;
  const rootStyle = document.documentElement.style;
  const sidebarVisible = !sidebarEl.classList.contains('collapsed');
  const workbenchDocked = workbenchOpen && vw > 1120;
  const resizerSpace = (sidebarVisible ? RESIZER_BAR_W : 0) + (workbenchDocked ? RESIZER_BAR_W : 0);
  const avail = Math.max(0, vw - RESIZER_MIN_CHAT_MAIN - resizerSpace);

  let sw = preferredSidebar !== null ? preferredSidebar : readCssPx('--sidebar-w', sidebarEl.offsetWidth || 320);
  let ww = preferredWorkbench !== null ? preferredWorkbench : readCssPx('--workbench-w', workbenchEl.offsetWidth || 440);

  const wbMaxCap = Math.min(RESIZER_MAX_WORKBENCH, Math.floor(vw * 0.65));

  if (sidebarVisible && !workbenchDocked) {
    const maxS = Math.max(RESIZER_MIN_SIDEBAR, Math.min(RESIZER_MAX_SIDEBAR, avail));
    sw = Math.max(RESIZER_MIN_SIDEBAR, Math.min(maxS, sw));
    rootStyle.setProperty('--sidebar-w', Math.round(sw) + 'px');
  } else if (!sidebarVisible && workbenchDocked) {
    const maxW = Math.max(RESIZER_MIN_WORKBENCH, Math.min(wbMaxCap, avail));
    ww = Math.max(RESIZER_MIN_WORKBENCH, Math.min(maxW, ww));
    rootStyle.setProperty('--workbench-w', Math.round(ww) + 'px');
  } else if (sidebarVisible && workbenchDocked) {
    sw = Math.max(RESIZER_MIN_SIDEBAR, Math.min(RESIZER_MAX_SIDEBAR, sw));
    ww = Math.max(RESIZER_MIN_WORKBENCH, Math.min(wbMaxCap, ww));
    if (preferredSidebar !== null) {
      const maxS = Math.max(RESIZER_MIN_SIDEBAR, Math.min(RESIZER_MAX_SIDEBAR, avail - RESIZER_MIN_WORKBENCH));
      sw = Math.max(RESIZER_MIN_SIDEBAR, Math.min(maxS, sw));
      if (sw + ww > avail) {
        ww = Math.max(RESIZER_MIN_WORKBENCH, Math.min(wbMaxCap, avail - sw));
      }
    } else if (preferredWorkbench !== null) {
      const maxW = Math.max(RESIZER_MIN_WORKBENCH, Math.min(wbMaxCap, avail - RESIZER_MIN_SIDEBAR));
      ww = Math.max(RESIZER_MIN_WORKBENCH, Math.min(maxW, ww));
      if (sw + ww > avail) {
        sw = Math.max(RESIZER_MIN_SIDEBAR, Math.min(RESIZER_MAX_SIDEBAR, avail - ww));
      }
    } else if (sw + ww > avail) {
      ww = Math.max(RESIZER_MIN_WORKBENCH, avail - sw);
      if (sw + ww > avail) {
        sw = Math.max(RESIZER_MIN_SIDEBAR, avail - ww);
      }
    }
    rootStyle.setProperty('--sidebar-w', Math.round(sw) + 'px');
    rootStyle.setProperty('--workbench-w', Math.round(ww) + 'px');
  }
  renderSidebarFedPill();
}

function initResizers() {
  const rootStyle = document.documentElement.style;
  try {
    const sw = Number(localStorage.getItem('ifly_sidebar_w') || '0');
    if (sw >= RESIZER_MIN_SIDEBAR && sw <= RESIZER_MAX_SIDEBAR) rootStyle.setProperty('--sidebar-w', sw + 'px');
    const ww = Number(localStorage.getItem('ifly_workbench_w') || '0');
    if (ww >= RESIZER_MIN_WORKBENCH && ww <= RESIZER_MAX_WORKBENCH) rootStyle.setProperty('--workbench-w', ww + 'px');
  } catch {}
  clampPanelWidths();

  const bindDrag = (handle, onMove, onEnd) => {
    handle.addEventListener('pointerdown', e => {
      e.preventDefault();
      handle.classList.add('dragging');
      handle.setPointerCapture(e.pointerId);
      const move = ev => onMove(ev);
      const up = () => {
        handle.classList.remove('dragging');
        handle.removeEventListener('pointermove', move);
        handle.removeEventListener('pointerup', up);
        handle.removeEventListener('pointercancel', up);
        onEnd && onEnd();
      };
      handle.addEventListener('pointermove', move);
      handle.addEventListener('pointerup', up);
      handle.addEventListener('pointercancel', up);
    });
  };
  bindDrag(
    resizerLeft,
    ev => {
      clampPanelWidths({ preferredSidebar: ev.clientX });
    },
    () => {
      try { localStorage.setItem('ifly_sidebar_w', String(sidebarEl.offsetWidth)); } catch {}
      if (workbenchOpen && workbenchTab === 'term') inlineTerm.applyResize(false, 40);
    }
  );
  bindDrag(
    resizerRight,
    ev => {
      clampPanelWidths({ preferredWorkbench: window.innerWidth - ev.clientX });
    },
    () => {
      try { localStorage.setItem('ifly_workbench_w', String(workbenchEl.offsetWidth)); } catch {}
      if (workbenchOpen && workbenchTab === 'term') inlineTerm.applyResize(false, 40);
    }
  );

  let resizeRaf = 0;
  window.addEventListener('resize', () => {
    if (resizeRaf) return;
    resizeRaf = requestAnimationFrame(() => {
      resizeRaf = 0;
      clampPanelWidths();
      if (workbenchOpen && workbenchTab === 'term') inlineTerm.applyResize(false, 40);
    });
  });
}

function triggerQuickPalette() {
  if (!modalRoot.classList.contains('hidden') || modalTrapHandler || typeof modalRoot._shareClose === 'function') closeModal();
  const paletteStore = {
    ...store,
    stabilizer: {
      sortTabs: (tabs, dyn) => store.stabilizer.sortTabs(tabs, dyn),
      sortHistory: (convs, dyn) => {
        const sorted = store.stabilizer.sortHistory(convs, dyn);
        if (!store.roundtablesSupported) return sorted;
        const rtAll = collectRoundtableBannerOverviews();
        const rtActiveCnt = rtAll.filter(r => {
          const st = String((r && r.status) || '').toUpperCase();
          return st === 'RUNNING' || st === 'CONVERGING';
        }).length;
        const rtHint = rtActiveCnt > 0
          ? ('进行中 ' + rtActiveCnt + ' 场 · 共 ' + rtAll.length + ' 场记录')
          : (rtAll.length > 0 ? ('共 ' + rtAll.length + ' 场记录，支持完整回看与纪要导出') : '查看进行中与历史圆桌讨论、纪要与投票结论');
        return [{
          _isRoundtableHubCmd: true,
          conversation_id: '',
          pinned: false,
          title: '圆桌会议记录 / 回看历史圆桌',
          provider: '圆桌',
          preview: rtHint
        }, ...sorted];
      }
    }
  };
  openCommandPalette({
    rootEl: modalRoot,
    store: paletteStore,
    actions: {
      newChat: () => openLaunchModal({ isResume: false }),
      toggleTerm: () => {
        if (pureTermMode) return;
        if (isActiveAStudioSession()) {
          showToast('AStudio 远控会话无本地终端视图');
          return;
        }
        if (window.innerWidth < 768) openTerminalUrl(activeTerminalPid());
        else if (workbenchOpen && workbenchTab === 'term') closeWorkbench();
        else openWorkbench('term');
      },
      openMonitor: () => {
        if (pureTermMode) {
          showToast('当前为空终端，启动 AI 对话后可查看任务面板');
          return;
        }
        openWorkbench('monitor');
      },
      toggleSidebar: toggleSidebarCollapsed,
      toggleTheme: () => {
        const curDark = document.documentElement.getAttribute('data-theme') === 'dark';
        store.prefs.theme = curDark ? 'light' : 'dark';
        persistPrefs(store);
        applyTheme(store.prefs.theme);
        refreshSequenceCardsTheme();
        showToast('已切换为' + (curDark ? '浅色主题' : '深色主题'));
      },
      toggleSort: () => {
        store.prefs.dynamicSort = !store.prefs.dynamicSort;
        persistPrefs(store);
        renderSidebar();
        showToast(store.prefs.dynamicSort ? '已切为动态排序' : '已切为静态排序');
      },
      openTab: t => {
        if (!t.has_agy) openPureTerminal(t.wt_pid, t);
        else openConversation({
          conversationId: t.conversation_id || '',
          pid: t.wt_pid || 0,
          focusReview: t.run_state === 'needs_review'
        });
      },
      openHistory: c => {
        if (c && c._isRoundtableHubCmd) {
          openRoundtableHubModal();
          return;
        }
        openConversation({ conversationId: c.conversation_id, pid: 0 });
      }
    }
  });
}

const suggestState = {
  open: false,
  mode: '', // 'slash' | 'at'
  atTab: 'session', // 'session' | 'file'
  tokenStart: 0,
  tokenEnd: 0,
  items: [],
  activeIndex: 0,
  title: '',
  emptyText: ''
};

// Toast helper
function clearToasts() {
  if (toastRoot) toastRoot.innerHTML = '';
}

function showToast(msg, ms = 2400) {
  const el = document.createElement('div');
  el.className = 'toast-item';
  el.textContent = msg;
  toastRoot.appendChild(el);
  setTimeout(() => el.remove(), ms);
}

const copiedBtnTimers = new WeakMap();
function flashCopiedBtn(btn, doneText = '✓ 已复制', ms = 1500) {
  if (!btn || !(btn instanceof HTMLElement) || !btn.isConnected) return;
  const prevTimer = copiedBtnTimers.get(btn);
  if (prevTimer) clearTimeout(prevTimer);
  if (btn.dataset.origCopyLabel === undefined) {
    btn.dataset.origCopyLabel = btn.textContent || '';
  }
  btn.textContent = doneText;
  btn.classList.add('copied');
  const tid = setTimeout(() => {
    copiedBtnTimers.delete(btn);
    if (!btn.isConnected) return;
    if (btn.dataset.origCopyLabel !== undefined) {
      btn.textContent = btn.dataset.origCopyLabel;
      delete btn.dataset.origCopyLabel;
    }
    btn.classList.remove('copied');
  }, ms);
  copiedBtnTimers.set(btn, tid);
}

async function copyText(text, label = '已复制到剪贴板', triggerBtn = null) {
  try {
    await navigator.clipboard.writeText(text);
    showToast(label);
    if (triggerBtn) flashCopiedBtn(triggerBtn);
  } catch {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    try {
      const ok = document.execCommand('copy');
      if (ok) {
        showToast(label);
        if (triggerBtn) flashCopiedBtn(triggerBtn);
      } else {
        showToast('复制失败');
      }
    } catch { showToast('复制失败'); }
    ta.remove();
  }
}

// URL sync
function syncUrl(convId, pid) {
  const sp = new URLSearchParams();
  if (convId) sp.set('conv', convId);
  if (pid > 0) sp.set('pid', String(pid));
  const qs = sp.toString();
  const next = qs ? ('/?' + qs) : '/';
  if (location.pathname + location.search !== next) {
    try { history.replaceState(null, '', next); } catch {}
  }
}

function openTerminalUrl(pid) {
  inlineTerm.detach();
  const url = pid > 0 ? ('/terminal?pid=' + encodeURIComponent(String(pid))) : '/terminal';
  location.href = url;
}

// Scroll & FAB helpers
function isChatMessagesVisible() {
  return Boolean(chatMessages && chatMessages.clientHeight > 0);
}

function hasActiveChatOrRoundtable() {
  return Boolean(
    (store.active && (store.active.conversationId || store.active.boundPid > 0))
    || (store.activeRoundtable && store.activeRoundtable.roundtable_id)
  );
}

function getChatScrollVisibility() {
  return evaluateChatScrollVisibility({
    clientHeight: chatMessages ? chatMessages.clientHeight : 0,
    scrollHeight: chatMessages ? chatMessages.scrollHeight : 0,
    scrollTop: chatMessages ? chatMessages.scrollTop : 0,
    followBottom
  });
}

function isNearBottom() {
  return getChatScrollVisibility().nearBottom;
}

function scrollToBottom() {
  followBottom = true;
  if (!isChatMessagesVisible()) return;
  chatMessages.scrollTop = chatMessages.scrollHeight;
  updateScrollFab(false);
}

function scheduleNavDockIdleFade() {
  if (fabIdleTimer) { clearTimeout(fabIdleTimer); fabIdleTimer = null; }
  if (!chatNavDock || chatNavDock.classList.contains('hidden') || navDockInteracting) return;
  fabIdleTimer = setTimeout(() => {
    fabIdleTimer = null;
    if (chatNavDock && !chatNavDock.classList.contains('hidden') && !navDockInteracting) {
      chatNavDock.classList.add('idle-dim');
    }
  }, NAV_DOCK_IDLE_FADE_MS);
}

function updateScrollFab(visible, { skipUserNavSync = false } = {}) {
  if (!isChatMessagesVisible()) return;
  if (!hasActiveChatOrRoundtable() || (chatMessages && chatMessages.dataset.mode === 'empty')) {
    if (fabIdleTimer) { clearTimeout(fabIdleTimer); fabIdleTimer = null; }
    if (btnScrollBottom) {
      btnScrollBottom.classList.remove('visible');
      btnScrollBottom.classList.add('hidden');
    }
    if (chatNavUserPill) chatNavUserPill.classList.add('hidden');
    if (chatNavDock) {
      chatNavDock.classList.add('hidden');
      chatNavDock.classList.remove('idle-dim');
    }
    return;
  }
  if (fabIdleTimer) { clearTimeout(fabIdleTimer); fabIdleTimer = null; }
  const showBottom = Boolean(visible);
  if (btnScrollBottom) {
    btnScrollBottom.classList.toggle('visible', showBottom);
    btnScrollBottom.classList.toggle('hidden', !showBottom);
  }
  const showUserNav = skipUserNavSync
    ? Boolean(chatNavUserPill && !chatNavUserPill.classList.contains('hidden'))
    : syncUserMessageNavPill();
  const anyVisible = showBottom || showUserNav;
  if (!chatNavDock) return;
  if (!anyVisible) {
    chatNavDock.classList.add('hidden');
    chatNavDock.classList.remove('idle-dim');
    return;
  }
  chatNavDock.classList.remove('hidden', 'idle-dim');
  scheduleNavDockIdleFade();
}

// --- Unified Floating Chat Nav Dock (User Message Jump + Left/Right Flip, §2) ---

let navDockSide = loadNavDockSide();
let navDockInteracting = false;
let navJumpBadgeTimer = null;
let navJumpBadgeHideTimer = null;
let navPulseTimer = null;
let navPulseTargetEl = null;
let navJumpTargetTop = 0;
let navJumpPendingUntil = 0;
let navJumpPendingTimer = null;
let navJumpLoadingOlder = false;
let navJumpLoadOlderSeq = 0;
let chatScrollFabSyncRaf = 0;
let chatScrollFabSyncTimer = null;

function clearNavJumpPending({ resync = false } = {}) {
  navJumpPendingUntil = 0;
  navJumpTargetTop = 0;
  if (navJumpPendingTimer) {
    clearTimeout(navJumpPendingTimer);
    navJumpPendingTimer = null;
  }
  if (resync && isChatMessagesVisible()) {
    updateScrollFab(isInAroundSeqHistory() || !isNearBottom());
  }
}

function scheduleChatScrollFabSync({ debounceMs = 0 } = {}) {
  if (!hasActiveChatOrRoundtable() || !isChatMessagesVisible()) return;
  const flush = () => {
    chatScrollFabSyncRaf = 0;
    if (!hasActiveChatOrRoundtable() || !isChatMessagesVisible()) return;
    updateScrollFab(isInAroundSeqHistory() || !isNearBottom());
  };
  if (debounceMs > 0) {
    if (chatScrollFabSyncTimer) clearTimeout(chatScrollFabSyncTimer);
    chatScrollFabSyncTimer = setTimeout(() => {
      chatScrollFabSyncTimer = null;
      if (!chatScrollFabSyncRaf) {
        chatScrollFabSyncRaf = requestAnimationFrame(flush);
      }
    }, debounceMs);
    return;
  }
  if (!chatScrollFabSyncRaf) {
    chatScrollFabSyncRaf = requestAnimationFrame(flush);
  }
}

function resetFloatingNavTransientState() {
  clearNavJumpPending();
  navJumpLoadOlderSeq++;
  navJumpLoadingOlder = false;
  if (chatScrollFabSyncTimer) { clearTimeout(chatScrollFabSyncTimer); chatScrollFabSyncTimer = null; }
  if (chatScrollFabSyncRaf) { cancelAnimationFrame(chatScrollFabSyncRaf); chatScrollFabSyncRaf = 0; }
  if (navJumpBadgeTimer) { clearTimeout(navJumpBadgeTimer); navJumpBadgeTimer = null; }
  if (navJumpBadgeHideTimer) { clearTimeout(navJumpBadgeHideTimer); navJumpBadgeHideTimer = null; }
  if (chatNavJumpBadge) {
    chatNavJumpBadge.classList.remove('visible');
    chatNavJumpBadge.classList.add('hidden');
  }
  if (navPulseTimer) { clearTimeout(navPulseTimer); navPulseTimer = null; }
  if (navPulseTargetEl) {
    navPulseTargetEl.classList.remove('jump-user-pulse');
    navPulseTargetEl = null;
  }
}

function prefersReducedMotion() {
  return typeof window !== 'undefined'
    && typeof window.matchMedia === 'function'
    && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
}

function hasOlderChatHistoryForNav() {
  return Boolean(
    store.active
    && store.active.hasMore
    && chatMessages
    && chatMessages.dataset.mode !== 'empty'
    && chatMessages.dataset.mode !== 'roundtable'
  );
}

function collectVisibleUserOffsets() {
  if (!isChatMessagesVisible()) return [];
  const rows = chatMessages.querySelectorAll('.msg-row.user');
  if (!rows.length) return [];
  const boxTop = chatMessages.getBoundingClientRect().top;
  const baseScroll = chatMessages.scrollTop;
  const itemBySeq = new Map();
  for (const it of (store.active && Array.isArray(store.active.items) ? store.active.items : [])) {
    if (it && Number(it.seq || 0) > 0) itemBySeq.set(Number(it.seq), it);
  }
  const list = [];
  for (let i = 0; i < rows.length; i++) {
    const el = rows[i];
    const seq = Number(el.dataset && el.dataset.seq ? el.dataset.seq : 0);
    const item = seq > 0 ? (itemBySeq.get(seq) || null) : null;
    if (item && isRoundtableProtocolItem(item)) continue;
    const top = Math.round(el.getBoundingClientRect().top - boxTop + baseScroll);
    list.push({ index: i, seq, top, el, item });
  }
  return list;
}

function syncUserMessageNavPill() {
  if (!chatNavUserPill || !chatMessages) return false;
  const vis = getChatScrollVisibility();
  if (!vis.visible) {
    return !chatNavUserPill.classList.contains('hidden');
  }
  const hasMore = hasOlderChatHistoryForNav();
  const offsets = collectVisibleUserOffsets();
  const effectiveScrollTop = Date.now() < navJumpPendingUntil ? navJumpTargetTop : chatMessages.scrollTop;
  const navState = computeUserMessageNavState(offsets, effectiveScrollTop, NAV_ANCHOR_REF_OFFSET_PX, {
    hasMore,
    maxScrollTop: vis.maxScrollTop
  });
  const showUserNav = shouldShowFloatingUserNavPill(navState, {
    scrollable: vis.scrollable,
    hasMore
  });
  chatNavUserPill.classList.toggle('hidden', !showUserNav);
  if (showUserNav) {
    const canPrev = navState.canJumpPrev && !navJumpLoadingOlder;
    const canNext = navState.canJumpNext;
    if (btnNavUserPrev) {
      btnNavUserPrev.disabled = !canPrev;
      btnNavUserPrev.setAttribute('aria-disabled', canPrev ? 'false' : 'true');
    }
    if (btnNavUserNext) {
      btnNavUserNext.disabled = !canNext;
      btnNavUserNext.setAttribute('aria-disabled', canNext ? 'false' : 'true');
    }
  }
  return showUserNav;
}

function showNavJumpBadge(label) {
  if (!chatNavJumpBadge || !label) return;
  if (navJumpBadgeTimer) { clearTimeout(navJumpBadgeTimer); navJumpBadgeTimer = null; }
  if (navJumpBadgeHideTimer) { clearTimeout(navJumpBadgeHideTimer); navJumpBadgeHideTimer = null; }
  chatNavJumpBadge.textContent = label;
  const wasHidden = chatNavJumpBadge.classList.contains('hidden');
  chatNavJumpBadge.classList.remove('hidden');
  if (wasHidden && !prefersReducedMotion()) {
    chatNavJumpBadge.classList.remove('visible');
    requestAnimationFrame(() => {
      if (chatNavJumpBadge && !chatNavJumpBadge.classList.contains('hidden')) {
        chatNavJumpBadge.classList.add('visible');
      }
    });
  } else {
    chatNavJumpBadge.classList.add('visible');
  }
  navJumpBadgeTimer = setTimeout(() => {
    navJumpBadgeTimer = null;
    if (!chatNavJumpBadge) return;
    chatNavJumpBadge.classList.remove('visible');
    if (prefersReducedMotion()) {
      chatNavJumpBadge.classList.add('hidden');
    } else {
      navJumpBadgeHideTimer = setTimeout(() => {
        navJumpBadgeHideTimer = null;
        if (chatNavJumpBadge && !chatNavJumpBadge.classList.contains('visible')) {
          chatNavJumpBadge.classList.add('hidden');
        }
      }, 180);
    }
  }, NAV_JUMP_BADGE_HOLD_MS);
}

function pulseJumpedUserBubble(rowEl) {
  if (navPulseTimer) { clearTimeout(navPulseTimer); navPulseTimer = null; }
  if (navPulseTargetEl) {
    navPulseTargetEl.classList.remove('jump-user-pulse');
    navPulseTargetEl = null;
  }
  if (!rowEl) return;
  navPulseTargetEl = rowEl;
  // Force reflow so rapid consecutive jumps restart the 1.2s outline pulse cleanly
  void rowEl.offsetWidth;
  rowEl.classList.add('jump-user-pulse');
  navPulseTimer = setTimeout(() => {
    navPulseTimer = null;
    if (navPulseTargetEl) {
      navPulseTargetEl.classList.remove('jump-user-pulse');
      navPulseTargetEl = null;
    }
  }, 1200);
}

function scrollToUserNavTarget(target, offsets) {
  if (!isChatMessagesVisible() || !target || !target.el) return;
  const vis = getChatScrollVisibility();
  const hasMore = hasOlderChatHistoryForNav();
  const destTop = Math.min(vis.maxScrollTop, Math.max(0, target.top - NAV_JUMP_TOP_OFFSET_PX));
  const reduced = prefersReducedMotion();
  if (navJumpPendingTimer) { clearTimeout(navJumpPendingTimer); navJumpPendingTimer = null; }
  if (!reduced) {
    navJumpTargetTop = destTop;
    navJumpPendingUntil = Date.now() + 450;
    navJumpPendingTimer = setTimeout(() => {
      navJumpPendingTimer = null;
      navJumpPendingUntil = 0;
      navJumpTargetTop = 0;
      if (isChatMessagesVisible()) {
        updateScrollFab(isInAroundSeqHistory() || !isNearBottom());
      }
    }, 460);
  } else {
    navJumpTargetTop = 0;
    navJumpPendingUntil = 0;
  }
  chatMessages.scrollTo({
    top: destTop,
    behavior: reduced ? 'auto' : 'smooth'
  });
  const total = Array.isArray(offsets) ? offsets.length : 0;
  showNavJumpBadge(formatUserJumpBadge(target.ordinal, total));
  pulseJumpedUserBubble(target.el);
  const afterState = computeUserMessageNavState(offsets, destTop, NAV_ANCHOR_REF_OFFSET_PX, {
    hasMore,
    maxScrollTop: vis.maxScrollTop
  });
  const showAfter = shouldShowFloatingUserNavPill(afterState, {
    scrollable: vis.scrollable,
    hasMore
  });
  if (chatNavUserPill) {
    chatNavUserPill.classList.toggle('hidden', !showAfter);
  }
  if (showAfter) {
    if (btnNavUserPrev) {
      const canPrev = afterState.canJumpPrev && !navJumpLoadingOlder;
      btnNavUserPrev.disabled = !canPrev;
      btnNavUserPrev.setAttribute('aria-disabled', canPrev ? 'false' : 'true');
    }
    if (btnNavUserNext) {
      btnNavUserNext.disabled = !afterState.canJumpNext;
      btnNavUserNext.setAttribute('aria-disabled', afterState.canJumpNext ? 'false' : 'true');
    }
  }
  updateScrollFab(isInAroundSeqHistory() || !isNearBottom(), { skipUserNavSync: true });
}

async function jumpUserMessage(direction) {
  if (!isChatMessagesVisible()) return;
  const vis = getChatScrollVisibility();
  const hasMore = hasOlderChatHistoryForNav();
  const offsets = collectVisibleUserOffsets();
  const baseTop = Date.now() < navJumpPendingUntil ? navJumpTargetTop : chatMessages.scrollTop;
  const navState = computeUserMessageNavState(offsets, baseTop, NAV_ANCHOR_REF_OFFSET_PX, {
    hasMore,
    maxScrollTop: vis.maxScrollTop
  });
  if (!shouldShowFloatingUserNavPill(navState, { scrollable: vis.scrollable, hasMore })) return;
  const target = direction < 0 ? navState.prevTarget : navState.nextTarget;
  if (!target || !target.el) {
    if (direction < 0 && navState.canLoadOlderPrev) {
      if (navJumpLoadingOlder) return;
      navJumpLoadingOlder = true;
      const reqToken = ++navJumpLoadOlderSeq;
      const reqOpenSeq = openSessionSeq;
      const reqGen = activeSocketGen;
      const reqJumpId = jumpMessageReqGen;
      const prevFirstSeq = Number((offsets[0] && (offsets[0].seq || (offsets[0].item && offsets[0].item.seq))) || 0);
      const prevCount = offsets.length;
      clearNavJumpPending();
      if (btnNavUserPrev) {
        btnNavUserPrev.disabled = true;
        btnNavUserPrev.setAttribute('aria-disabled', 'true');
      }
      let jumped = false;
      try {
        let picked = null;
        let nextOffsets = offsets;
        let totalAdded = 0;
        let lastLoadOk = true;
        const maxPages = 3;
        for (let attempt = 0; attempt < maxPages; attempt++) {
          if (!hasOlderChatHistoryForNav()) break;
          const res = await loadOlderMessages();
          if (
            reqToken !== navJumpLoadOlderSeq
            || reqOpenSeq !== openSessionSeq
            || reqGen !== activeSocketGen
            || reqJumpId !== jumpMessageReqGen
          ) {
            return;
          }
          if (!isChatMessagesVisible()) return;
          const loadOk = Boolean(res && res.ok);
          const added = Number((res && res.added) || 0);
          lastLoadOk = loadOk;
          if (!loadOk || added <= 0) break;
          totalAdded += added;
          nextOffsets = collectVisibleUserOffsets();
          picked = pickOlderUserOffsetTarget(nextOffsets, { prevFirstSeq, prevCount });
          if (picked && picked.el) break;
        }
        if (
          reqToken !== navJumpLoadOlderSeq
          || reqOpenSeq !== openSessionSeq
          || reqGen !== activeSocketGen
          || reqJumpId !== jumpMessageReqGen
        ) {
          return;
        }
        if (picked && picked.el) {
          jumped = true;
          navJumpLoadingOlder = false;
          scrollToUserNavTarget(picked, nextOffsets);
          return;
        }
        if (totalAdded > 0 && hasOlderChatHistoryForNav()) {
          showNavJumpBadge('已加载更早记录，可再点继续');
        } else if (lastLoadOk && !hasOlderChatHistoryForNav() && nextOffsets.length > 0) {
          showNavJumpBadge('已到最早消息 (1/' + nextOffsets.length + ')');
        }
      } finally {
        if (reqToken === navJumpLoadOlderSeq) {
          navJumpLoadingOlder = false;
          if (
            !jumped
            && reqOpenSeq === openSessionSeq
            && reqGen === activeSocketGen
            && reqJumpId === jumpMessageReqGen
            && isChatMessagesVisible()
          ) {
            updateScrollFab(isInAroundSeqHistory() || !isNearBottom());
          }
        }
      }
      return;
    }
    if (direction < 0 && navState.total > 0) {
      showNavJumpBadge('已到当前最早 (1/' + navState.total + ')');
    }
    updateScrollFab(isInAroundSeqHistory() || !isNearBottom());
    return;
  }
  scrollToUserNavTarget(target, offsets);
}

function applyNavDockSide(side, { animate = false, announce = false } = {}) {
  const prevRect = (animate && chatNavDock && !chatNavDock.classList.contains('hidden'))
    ? chatNavDock.getBoundingClientRect()
    : null;
  navDockSide = saveNavDockSide(side);
  if (chatNavDock) {
    chatNavDock.classList.toggle('dock-left', navDockSide === 'left');
    chatNavDock.classList.toggle('dock-right', navDockSide === 'right');
    chatNavDock.dataset.dockSide = navDockSide;
  }
  if (chatNavDropHint) {
    chatNavDropHint.classList.toggle('dock-left', navDockSide === 'right');
    chatNavDropHint.classList.toggle('dock-right', navDockSide === 'left');
  }
  if (btnNavDockFlip) {
    const flipLabel = navDockSide === 'right' ? '切换悬浮导航到左侧' : '切换悬浮导航到右侧';
    btnNavDockFlip.title = flipLabel;
    btnNavDockFlip.setAttribute('aria-label', flipLabel);
  }
  if (prevRect && chatNavDock && !prefersReducedMotion()) {
    const nextRect = chatNavDock.getBoundingClientRect();
    const dx = prevRect.left - nextRect.left;
    if (Math.abs(dx) > 4) {
      chatNavDock.style.transition = 'none';
      chatNavDock.style.transform = 'translateX(' + Math.round(dx) + 'px)';
      void chatNavDock.offsetWidth;
      chatNavDock.style.transition = 'transform 220ms cubic-bezier(0.22, 1, 0.36, 1), opacity 0.2s ease';
      chatNavDock.style.transform = 'translateX(0)';
      setTimeout(() => {
        if (chatNavDock) {
          chatNavDock.style.transition = '';
          chatNavDock.style.transform = '';
        }
      }, 240);
    }
  }
  if (announce) {
    showToast(navDockSide === 'left' ? '悬浮导航已切换至左侧停靠' : '悬浮导航已切换至右侧停靠');
  }
}

function flipNavDockSide(announce = false) {
  applyNavDockSide(navDockSide === 'right' ? 'left' : 'right', { animate: true, announce });
}

function initFloatingNavDock() {
  applyNavDockSide(navDockSide, { animate: false, announce: false });
  if (btnNavUserPrev) btnNavUserPrev.onclick = () => jumpUserMessage(-1);
  if (btnNavUserNext) btnNavUserNext.onclick = () => jumpUserMessage(+1);
  if (btnNavDockFlip) btnNavDockFlip.onclick = () => flipNavDockSide(true);
  if (!chatNavDock) return;

  const setInteracting = active => {
    navDockInteracting = active;
    if (active) {
      if (fabIdleTimer) { clearTimeout(fabIdleTimer); fabIdleTimer = null; }
      chatNavDock.classList.remove('idle-dim');
    } else {
      scheduleNavDockIdleFade();
    }
  };
  chatNavDock.addEventListener('pointerenter', () => setInteracting(true));
  chatNavDock.addEventListener('pointerleave', () => {
    if (!chatNavDock.contains(document.activeElement)) setInteracting(false);
  });
  chatNavDock.addEventListener('focusin', () => setInteracting(true));
  chatNavDock.addEventListener('focusout', () => {
    setTimeout(() => {
      if (chatNavDock && !chatNavDock.contains(document.activeElement) && !chatNavDock.matches(':hover')) {
        setInteracting(false);
      }
    }, 0);
  });

  chatNavDock.addEventListener('contextmenu', e => {
    e.preventDefault();
    flipNavDockSide(true);
  });

  // Strict horizontal swipe on dock (Y axis locked; threshold |dx|>28 && |dx|>|dy|*1.5 toward opposite edge)
  let swipeDown = false;
  let swipeActive = false;
  let swipeCrossed = false;
  let swipeStartX = 0;
  let swipeStartY = 0;
  let swipePointerId = null;
  let suppressDockClickUntil = 0;

  chatNavDock.addEventListener('click', e => {
    if (Date.now() < suppressDockClickUntil) {
      e.preventDefault();
      e.stopPropagation();
    }
  }, true);

  chatNavDock.addEventListener('pointerdown', e => {
    if (e.button !== 0) return;
    swipeDown = true;
    swipeActive = false;
    swipeCrossed = false;
    swipeStartX = e.clientX;
    swipeStartY = e.clientY;
    swipePointerId = e.pointerId;
  });
  chatNavDock.addEventListener('pointermove', e => {
    if (!swipeDown || e.pointerId !== swipePointerId) return;
    const dx = e.clientX - swipeStartX;
    const dy = e.clientY - swipeStartY;
    const towardOpposite = (navDockSide === 'right' && dx < 0) || (navDockSide === 'left' && dx > 0);
    if (!swipeActive && Math.abs(dx) > 10 && Math.abs(dx) > Math.abs(dy) * 1.5 && towardOpposite) {
      swipeActive = true;
      try { chatNavDock.setPointerCapture(e.pointerId); } catch {}
    }
    if (swipeActive) {
      const clamped = Math.max(-48, Math.min(48, dx));
      chatNavDock.style.transform = 'translateX(' + Math.round(clamped) + 'px)';
      const crossed = Math.abs(dx) > 28 && towardOpposite;
      if (crossed !== swipeCrossed) {
        swipeCrossed = crossed;
        if (chatNavDropHint) chatNavDropHint.classList.toggle('hidden', !crossed);
      }
    }
  });
  const endDockSwipe = e => {
    if (!swipeDown || (swipePointerId !== null && e.pointerId !== swipePointerId)) return;
    const wasSwiping = swipeActive;
    const shouldFlip = swipeActive && swipeCrossed && e.type === 'pointerup';
    swipeDown = false;
    swipeActive = false;
    swipeCrossed = false;
    swipePointerId = null;
    if (wasSwiping) {
      suppressDockClickUntil = Date.now() + 300;
    }
    if (chatNavDropHint) chatNavDropHint.classList.add('hidden');
    chatNavDock.style.transform = '';
    try { chatNavDock.releasePointerCapture(e.pointerId); } catch {}
    if (shouldFlip) {
      flipNavDockSide(true);
    }
  };
  chatNavDock.addEventListener('pointerup', endDockSwipe);
  chatNavDock.addEventListener('pointercancel', endDockSwipe);

  if (chatMessages) {
    const cancelPendingNavJumpOnUserInput = () => {
      if (navJumpPendingUntil > 0 || navJumpPendingTimer) {
        clearNavJumpPending({ resync: true });
      }
    };
    chatMessages.addEventListener('wheel', cancelPendingNavJumpOnUserInput, { passive: true });
    chatMessages.addEventListener('touchstart', cancelPendingNavJumpOnUserInput, { passive: true });
    chatMessages.addEventListener('pointerdown', cancelPendingNavJumpOnUserInput, { passive: true });

    // Capture lazy-loaded image expansion inside chat stream to refresh floating nav without re-rendering
    chatMessages.addEventListener('load', e => {
      const target = e && e.target;
      if (!target || target.tagName !== 'IMG') return;
      if (!isChatMessagesVisible() || !hasActiveChatOrRoundtable()) return;
      scheduleChatScrollFabSync({ debounceMs: 50 });
    }, true);

    if (typeof ResizeObserver === 'function') {
      let lastObservedW = -1;
      let lastObservedH = -1;
      const chatMessagesResizeObserver = new ResizeObserver(() => {
        if (!chatMessages) return;
        const w = chatMessages.clientWidth;
        const h = chatMessages.clientHeight;
        if (w === lastObservedW && h === lastObservedH) return;
        lastObservedW = w;
        lastObservedH = h;
        if (h > 0 && hasActiveChatOrRoundtable()) {
          scheduleChatScrollFabSync({ debounceMs: 60 });
        }
      });
      chatMessagesResizeObserver.observe(chatMessages);
    }
  }
}

// Renderers
let sidebarLoadedOnce = false;

const hostStatusPopState = {
  open: false,
  abortCtrl: null,
  timeoutId: null,
  cooldownUntil: 0,
  cooldownTimer: null,
  metrics: {
    status: 'idle', // idle | loading | ready | error
    data: null,
    error: '',
    unsupported: false,
    fetchedAt: 0
  }
};

function resolveHostConnState() {
  if (typeof navigator !== 'undefined' && navigator.onLine === false) return 'offline';
  if (remoteWebState && remoteWebState.active && remoteWebState.offline503) return 'offline';
  const st = store.host.connState || (store.host.connected ? 'ok' : 'error');
  if (st === 'connecting' || st === 'offline' || st === 'error') return st;
  if (!store.host.connected) return 'error';
  return (remoteWebState && remoteWebState.active) ? 'relay' : 'direct';
}

function renderHostHeader() {
  hostOsBadge.textContent = store.host.os ? store.host.os.toUpperCase() : 'PC';
  hostNameEl.textContent = store.host.name || 'iFlyTerm';
  if (hostBetaBadge) {
    hostBetaBadge.classList.toggle('hidden', store.host.updateChannel !== 'beta');
  }
  const activeCount = store.tabs.filter(t => t.has_agy).length;
  const verDisp = store.host.version
    ? ((/^v/i.test(store.host.version) ? store.host.version : 'v' + store.host.version) + ' · ')
    : '';
  const compactSub = verDisp
    + activeCount + ' 活跃 · ' + store.conversations.length + ' 历史';
  hostSubEl.textContent = compactSub;
  hostSubEl.title = verDisp + activeCount + ' 个活跃对话 · ' + store.conversations.length + ' 条历史';
  const cState = resolveHostConnState();
  connDot.className = 'conn-dot ' + cState;
  const connTextMap = {
    direct: '已直连 · 点击查看主机状态与实时负载',
    relay: '中转已连接 · 点击查看主机状态与实时负载',
    ok: '已连接 · 点击查看主机状态与实时负载',
    connecting: '正在连接主机…',
    offline: '主机离线或网络已断开',
    error: '连接异常，正在重试'
  };
  const connText = connTextMap[cState] || connTextMap.error;
  connDot.title = connText;
  connDot.setAttribute('aria-label', connText);
  if (hostStatusPopState.open) {
    refreshHostStatusPopoverDom();
  }
}

function abortHostMetricsFetch() {
  if (hostStatusPopState.timeoutId) {
    clearTimeout(hostStatusPopState.timeoutId);
    hostStatusPopState.timeoutId = null;
  }
  if (hostStatusPopState.abortCtrl) {
    try { hostStatusPopState.abortCtrl.abort(); } catch {}
    hostStatusPopState.abortCtrl = null;
  }
}

function closeHostStatusPopoverCleanup() {
  hostStatusPopState.open = false;
  abortHostMetricsFetch();
  if (hostStatusPopState.cooldownTimer) {
    clearTimeout(hostStatusPopState.cooldownTimer);
    hostStatusPopState.cooldownTimer = null;
  }
}

function buildCurrentHostStatusPopoverHtml() {
  const activeCount = store.tabs.filter(t => t.has_agy).length;
  return renderHostStatusPopoverHtml({
    connState: resolveHostConnState(),
    host: store.host,
    activeCount,
    historyCount: store.conversations.length,
    wsStatus: store.active.wsStatus || 'idle',
    isRemoteWeb: Boolean(remoteWebState && remoteWebState.active),
    remoteSession: remoteWebState ? remoteWebState.session : null,
    metricsState: hostStatusPopState.metrics,
    refreshCooldown: Date.now() < hostStatusPopState.cooldownUntil
  });
}

function refreshHostStatusPopoverDom() {
  if (!hostStatusPopState.open) return;
  const menu = popoverRoot ? popoverRoot.querySelector('.popover-menu.host-status-popover') : null;
  if (!menu) return;
  const activeEl = document.activeElement;
  const hadFocusInside = !!(activeEl && menu.contains(activeEl));
  const focusedHostAct = (hadFocusInside && activeEl.dataset) ? (activeEl.dataset.hostPop || '') : '';
  const focusedSummary = hadFocusInside && activeEl.tagName === 'SUMMARY';
  const openDetails = menu.querySelector('details.host-pop-details');
  const wasDetailsOpen = !!(openDetails && openDetails.open);
  menu.innerHTML = buildCurrentHostStatusPopoverHtml();
  if (wasDetailsOpen) {
    const nextDetails = menu.querySelector('details.host-pop-details');
    if (nextDetails) nextDetails.open = true;
  }
  if (hadFocusInside) {
    let targetFocus = null;
    if (focusedHostAct) {
      targetFocus = menu.querySelector('[data-host-pop="' + focusedHostAct + '"]:not(:disabled)');
    } else if (focusedSummary) {
      targetFocus = menu.querySelector('details.host-pop-details summary');
    }
    if (!targetFocus) targetFocus = menu;
    try {
      if (targetFocus === menu && !menu.hasAttribute('tabindex')) menu.setAttribute('tabindex', '-1');
      targetFocus.focus({ preventScroll: true });
    } catch {}
  }
}

async function fetchHostMetricsOnDemand({ manual = false } = {}) {
  if (!hostStatusPopState.open) return;
  const curConn = resolveHostConnState();
  if (curConn !== 'direct' && curConn !== 'relay' && curConn !== 'ok') {
    refreshHostStatusPopoverDom();
    return;
  }
  const now = Date.now();
  if (manual && now < hostStatusPopState.cooldownUntil) return;
  if (manual) {
    hostStatusPopState.cooldownUntil = now + 2000;
    if (hostStatusPopState.cooldownTimer) clearTimeout(hostStatusPopState.cooldownTimer);
    hostStatusPopState.cooldownTimer = setTimeout(() => {
      hostStatusPopState.cooldownTimer = null;
      refreshHostStatusPopoverDom();
    }, 2050);
  }
  abortHostMetricsFetch();
  const ac = new AbortController();
  hostStatusPopState.abortCtrl = ac;
  hostStatusPopState.metrics = {
    ...hostStatusPopState.metrics,
    status: 'loading',
    error: '',
    unsupported: false
  };
  refreshHostStatusPopoverDom();

  hostStatusPopState.timeoutId = setTimeout(() => {
    hostStatusPopState.timeoutId = null;
    try { ac.abort(); } catch {}
  }, 4000);

  try {
    const data = await fetchHostMetrics({ signal: ac.signal });
    if (hostStatusPopState.abortCtrl !== ac || !hostStatusPopState.open) return;
    if (hostStatusPopState.timeoutId) {
      clearTimeout(hostStatusPopState.timeoutId);
      hostStatusPopState.timeoutId = null;
    }
    hostStatusPopState.abortCtrl = null;
    hostStatusPopState.metrics = {
      status: 'ready',
      data: data || null,
      error: '',
      unsupported: false,
      fetchedAt: Date.now()
    };
    refreshHostStatusPopoverDom();
  } catch (err) {
    if (hostStatusPopState.abortCtrl !== ac || !hostStatusPopState.open) return;
    if (hostStatusPopState.timeoutId) {
      clearTimeout(hostStatusPopState.timeoutId);
      hostStatusPopState.timeoutId = null;
    }
    hostStatusPopState.abortCtrl = null;
    const status = err && typeof err.status === 'number' ? err.status : 0;
    const isUnsupported = status === 404 || status === 501;
    const isAbort = err && err.name === 'AbortError';
    hostStatusPopState.metrics = {
      status: 'error',
      data: hostStatusPopState.metrics.data,
      error: isAbort ? '获取主机指标超时，请重试' : ((err && err.message) || '获取主机指标失败'),
      unsupported: isUnsupported,
      fetchedAt: hostStatusPopState.metrics.fetchedAt
    };
    refreshHostStatusPopoverDom();
  }
}

function openHostDiagnosticsModal() {
  const cState = resolveHostConnState();
  const m = hostStatusPopState.metrics;
  const diagObj = {
    captured_at: formatClockWithSeconds(Date.now()),
    connection_state: cState,
    remote_web: Boolean(remoteWebState && remoteWebState.active),
    host: {
      name: store.host.name,
      os: store.host.os,
      version: store.host.version,
      last_checked_at: store.host.lastCheckedAt ? formatClockWithSeconds(store.host.lastCheckedAt) : '',
      last_error: store.host.lastError || ''
    },
    active_session: {
      conversation_id: store.active.conversationId || '',
      bound_pid: store.active.boundPid || 0,
      ws_status: store.active.wsStatus || 'idle',
      run_state: store.active.runState || 'idle',
      main_run_state: store.active.mainRunState || store.active.runState || 'idle',
      waiting_timers: store.active.waitingTimers || 0
    },
    metrics: m.data || { status: m.status, error: m.error || '', unsupported: !!m.unsupported }
  };
  const diagText = JSON.stringify(diagObj, null, 2);
  openModal({
    title: '连接与主机诊断日志',
    bodyHtml: '<div class="field-group"><label class="field-label">当前状态快照（不含任何凭据或私钥）</label>'
      + '<pre class="tool-pre" style="max-height:360px;overflow:auto;user-select:text">' + escapeHtml(diagText) + '</pre></div>',
    footHtml: '<button type="button" class="btn-secondary" id="btnDiagCopy">复制诊断信息</button>'
      + '<button type="button" class="btn-primary" id="btnDiagClose">关闭</button>',
    onMount() {
      const btnCopy = $('btnDiagCopy');
      const btnClose = $('btnDiagClose');
      if (btnCopy) btnCopy.onclick = () => copyText(diagText, '已复制诊断快照');
      if (btnClose) btnClose.onclick = closeModal;
    }
  });
}

function openHostStatusPopover() {
  if (!hostBlock) return;
  hostStatusPopState.open = true;
  openPopover(hostBlock, buildCurrentHostStatusPopoverHtml(), {
    menuClass: 'host-status-popover',
    align: 'left',
    returnFocusEl: hostBlock,
    onClose: closeHostStatusPopoverCleanup
  });
  const menu = popoverRoot ? popoverRoot.querySelector('.popover-menu.host-status-popover') : null;
  if (menu) {
    menu.setAttribute('tabindex', '-1');
    try { menu.focus({ preventScroll: true }); } catch {}
  }
  fetchHostMetricsOnDemand({ manual: false });
}

window.addEventListener('offline', () => renderHostHeader());
window.addEventListener('online', () => {
  if (store.host.connState === 'offline') store.host.connState = 'connecting';
  renderHostHeader();
  refreshConversationsList(false, { tabsOnly: true });
});

const ROLE_FILTER_GAP_PX = 5;
const roleFilterLayout = {
  entries: [],
  activeKey: '',
  overflowCount: 0,
  lastSig: '',
  lastObservedWidth: -1,
  ro: null,
  rafId: 0,
  measuring: false
};

function getRoleFilterMoreBtn() {
  return roleFilterBar ? roleFilterBar.querySelector('[data-role-more]') : null;
}

function syncRoleFilterMoreButtonUi(expanded) {
  const btn = getRoleFilterMoreBtn();
  if (!btn) return;
  btn.classList.toggle('open', !!expanded);
  btn.setAttribute('aria-expanded', expanded ? 'true' : 'false');
  const arrow = btn.querySelector('.role-filter-more-arrow');
  if (arrow) arrow.textContent = expanded ? '▴' : '▾';
}

function openRoleFilterPopover(anchorBtn) {
  if (!anchorBtn || !roleFilterLayout.entries.length || roleFilterLayout.overflowCount <= 0) return;
  const html = renderRoleFilterPopoverHtml(roleFilterLayout.entries, {
    activeKey: roleFilterLayout.activeKey,
    overflowCount: roleFilterLayout.overflowCount
  });
  if (!html) return;
  openPopover(anchorBtn, html, {
    menuClass: 'role-filter-popover',
    align: 'right',
    returnFocusEl: () => getRoleFilterMoreBtn(),
    onClose() {
      activeRoleFilterPopoverOpen = false;
      syncRoleFilterMoreButtonUi(false);
    }
  });
  activeRoleFilterPopoverOpen = true;
  syncRoleFilterMoreButtonUi(true);
}

function packRoleFilterOrder(orderIndices, widths, budget, gap) {
  const visible = [];
  let used = 0;
  for (let i = 0; i < orderIndices.length; i++) {
    const idx = orderIndices[i];
    const need = gap + widths[idx];
    if (used + need <= budget) {
      visible.push(idx);
      used += need;
    } else {
      break;
    }
  }
  return visible;
}

function renderRoleFilterBar({ force = false } = {}) {
  if (!roleFilterBar || roleFilterLayout.measuring) return;
  const barEnabled = Boolean(store.prefs && store.prefs.showRoleFilterBar);
  const entries = barEnabled ? collectRoleFilterEntries(store) : [];
  if (!barEnabled || entries.length === 0) {
    if (store.roleFilter) store.roleFilter = '';
    if (activeRoleFilterPopoverOpen) closePopover();
    roleFilterLayout.entries = [];
    roleFilterLayout.activeKey = '';
    roleFilterLayout.overflowCount = 0;
    roleFilterLayout.lastSig = '';
    roleFilterLayout.lastObservedWidth = -1;
    if (lastRoleFilterHtml !== '') {
      lastRoleFilterHtml = '';
      roleFilterBar.innerHTML = '';
    }
    roleFilterBar.classList.add('hidden');
    return;
  }

  const activeKey = entries.some(e => e.key === store.roleFilter) ? store.roleFilter : '';
  if (store.roleFilter && !activeKey) {
    store.roleFilter = '';
  }
  roleFilterBar.classList.remove('hidden');

  const cs = window.getComputedStyle ? window.getComputedStyle(roleFilterBar) : null;
  const barPadX = cs
    ? (parseFloat(cs.paddingLeft || '0') + parseFloat(cs.paddingRight || '0'))
    : 20;
  const contentWidth = Math.floor(roleFilterBar.clientWidth - barPadX);
  // .role-filter-inner keeps 2px horizontal padding on each side (4px total) so focus-visible rings are not clipped.
  const containerWidth = Math.floor(contentWidth - 4);
  const isMobile = window.innerWidth <= 767;
  const dataSig = entries.map(e => e.key + ':' + e.badge + ':' + e.name + ':' + e.color + ':' + e.count).join('||');
  const layoutSig = containerWidth + '|' + (isMobile ? 'm' : 'd') + '|' + activeKey + '|' + dataSig;

  if (!force && layoutSig === roleFilterLayout.lastSig) return;

  roleFilterLayout.entries = entries;
  roleFilterLayout.activeKey = activeKey;

  if (containerWidth <= 0) {
    if (activeRoleFilterPopoverOpen) closePopover();
    const fallbackHtml = renderRoleFilterBarHtml(store, {
      visibleEntries: entries,
      overflowCount: 0,
      expanded: false
    });
    if (fallbackHtml !== lastRoleFilterHtml) {
      lastRoleFilterHtml = fallbackHtml;
      roleFilterBar.innerHTML = fallbackHtml;
    }
    roleFilterLayout.overflowCount = 0;
    roleFilterLayout.lastSig = layoutSig;
    roleFilterLayout.lastObservedWidth = Math.max(0, contentWidth);
    return;
  }

  roleFilterLayout.measuring = true;
  try {
    const measureHtml = '<div class="role-filter-inner">'
      + renderRoleFilterAllChipHtml({ active: !activeKey })
      + entries.map(ent => renderRoleFilterChipHtml(ent, { active: activeKey === ent.key })).join('')
      + (entries.length > 1 ? renderRoleFilterMoreBtnHtml(entries.length, { expanded: false }) : '')
      + '</div>';
    roleFilterBar.innerHTML = measureHtml;

    const inner = roleFilterBar.firstElementChild;
    const allBtn = inner ? inner.querySelector('.role-filter-all') : null;
    const sampleMoreBtn = inner ? inner.querySelector('[data-role-more]') : null;
    const allW = allBtn ? Math.ceil(allBtn.getBoundingClientRect().width) : 42;
    const sampleMoreW = sampleMoreBtn ? Math.ceil(sampleMoreBtn.getBoundingClientRect().width) : 44;

    let chipMaxW;
    if (entries.length === 1) {
      chipMaxW = Math.max(68, Math.min(116, Math.floor(containerWidth - allW - ROLE_FILTER_GAP_PX)));
    } else {
      const fixedW = allW + sampleMoreW + 2 * ROLE_FILTER_GAP_PX;
      const avail = containerWidth - fixedW;
      chipMaxW = Math.max(68, Math.min(116, Math.floor((avail - ROLE_FILTER_GAP_PX) / 2)));
    }
    if (inner) {
      inner.style.setProperty('--role-chip-max-w', chipMaxW + 'px');
    }

    const chipEls = inner ? Array.from(inner.querySelectorAll('.role-filter-item')) : [];
    const widths = chipEls.map(el => Math.ceil(el.getBoundingClientRect().width));

    let totalWithoutMore = allW;
    for (let i = 0; i < widths.length; i++) {
      totalWithoutMore += ROLE_FILTER_GAP_PX + widths[i];
    }

    let visibleEntries;
    let overflowCount = 0;
    if (entries.length === 1 || totalWithoutMore <= containerWidth) {
      visibleEntries = entries;
      overflowCount = 0;
    } else {
      const baseOrder = entries.map((_, i) => i);
      const budget = containerWidth - allW - ROLE_FILTER_GAP_PX - sampleMoreW;
      let visibleIdx = packRoleFilterOrder(baseOrder, widths, budget, ROLE_FILTER_GAP_PX);

      // Selected role must never disappear: promote to slot #2 (right after "全部") if folded.
      if (activeKey) {
        const activeIdx = entries.findIndex(e => e.key === activeKey);
        if (activeIdx >= 0 && !visibleIdx.includes(activeIdx)) {
          const promotedOrder = [activeIdx, ...baseOrder.filter(i => i !== activeIdx)];
          visibleIdx = packRoleFilterOrder(promotedOrder, widths, budget, ROLE_FILTER_GAP_PX);
          if (!visibleIdx.includes(activeIdx)) {
            visibleIdx = [activeIdx];
          }
        }
      }
      visibleEntries = visibleIdx.map(i => entries[i]);
      overflowCount = Math.max(0, entries.length - visibleEntries.length);
    }

    const shouldKeepPopover = activeRoleFilterPopoverOpen && overflowCount > 0;
    const finalHtml = renderRoleFilterBarHtml(store, {
      visibleEntries,
      overflowCount,
      expanded: shouldKeepPopover,
      chipMaxWidth: chipMaxW
    });
    roleFilterBar.innerHTML = finalHtml;
    lastRoleFilterHtml = finalHtml;
    roleFilterLayout.overflowCount = overflowCount;
    roleFilterLayout.lastSig = layoutSig;
    roleFilterLayout.lastObservedWidth = contentWidth;

    if (activeRoleFilterPopoverOpen) {
      if (overflowCount === 0) {
        closePopover();
      } else {
        const activeMenu = $('activePopoverMenu');
        if (activeMenu && activeMenu.classList.contains('role-filter-popover')) {
          activeMenu.innerHTML = renderRoleFilterPopoverHtml(entries, {
            activeKey,
            overflowCount
          });
          const moreBtn = getRoleFilterMoreBtn();
          if (moreBtn) {
            positionPopoverMenu(activeMenu, moreBtn, { align: 'right' });
          }
        }
      }
    }
  } finally {
    roleFilterLayout.measuring = false;
  }
}

function scheduleRoleFilterLayout(force = false) {
  if (roleFilterLayout.rafId) return;
  roleFilterLayout.rafId = requestAnimationFrame(() => {
    roleFilterLayout.rafId = 0;
    renderRoleFilterBar({ force });
  });
}

function initRoleFilterObserver() {
  if (!roleFilterBar || roleFilterLayout.ro) return;
  if (typeof ResizeObserver === 'function') {
    const ro = new ResizeObserver(entries => {
      if (roleFilterLayout.measuring) return;
      const entry = entries && entries[0];
      const w = entry ? Math.floor(entry.contentRect.width) : Math.floor(roleFilterBar.clientWidth);
      if (w <= 0) {
        roleFilterLayout.lastObservedWidth = 0;
        if (activeRoleFilterPopoverOpen) closePopover();
        return;
      }
      if (w !== roleFilterLayout.lastObservedWidth) {
        scheduleRoleFilterLayout(false);
      }
    });
    ro.observe(roleFilterBar);
    roleFilterLayout.ro = ro;
    window.addEventListener('pagehide', () => {
      if (roleFilterLayout.rafId) {
        cancelAnimationFrame(roleFilterLayout.rafId);
        roleFilterLayout.rafId = 0;
      }
      if (roleFilterLayout.ro) {
        roleFilterLayout.ro.disconnect();
        roleFilterLayout.ro = null;
      }
    }, { once: true });
  } else {
    window.addEventListener('resize', () => scheduleRoleFilterLayout(false));
  }
}

function renderAttentionBar() {
  if (!attentionBar) return;
  const html = renderAttentionBarHtml(store);
  if (html === lastAttentionHtml) return;
  lastAttentionHtml = html;
  attentionBar.innerHTML = html;
  attentionBar.classList.toggle('hidden', !html);
}

let lastSidebarRtBannerHtml = '';

function collectRoundtableBannerOverviews() {
  const byId = new Map();
  const pushItem = (raw, preferCountFields = false) => {
    if (!raw || !raw.roundtable_id) return;
    const id = String(raw.roundtable_id).trim();
    if (!id) return;
    const prev = byId.get(id);
    if (!prev) {
      byId.set(id, { ...raw });
      return;
    }
    const prevTs = Number(prev.updated_at_ms || 0);
    const nextTs = Number(raw.updated_at_ms || 0);
    const prevSeq = Number(prev.event_seq || 0);
    const nextSeq = Number(raw.event_seq || 0);
    const nextNewer = (nextSeq > 0 && prevSeq > 0) ? (nextSeq >= prevSeq) : (nextTs >= prevTs);
    if (nextNewer) {
      byId.set(id, mergeActiveRoundtableOverview(prev, raw));
    } else if (preferCountFields && (raw.speaking_alias || raw.queued_count !== undefined || raw.thinking_count !== undefined)) {
      byId.set(id, {
        ...prev,
        speaking_alias: raw.speaking_alias || prev.speaking_alias || '',
        queued_count: raw.queued_count !== undefined ? raw.queued_count : prev.queued_count,
        thinking_count: raw.thinking_count !== undefined ? raw.thinking_count : prev.thinking_count
      });
    }
  };
  for (const r of (Array.isArray(store.roundtables) ? store.roundtables : [])) pushItem(r, false);
  for (const r of (Array.isArray(store.activeRoundtables) ? store.activeRoundtables : [])) pushItem(r, true);
  return Array.from(byId.values());
}

function renderSidebarRoundtableBanner() {
  if (!sidebarRoundtableBanner) return;
  const overviews = collectRoundtableBannerOverviews();
  const bannerState = computeHomeRoundtableBannerState({
    overviews,
    seenMap: store.roundtableSeenSummary,
    dismissedMap: store.roundtableDismissedDone
  });
  const html = renderSidebarRoundtableBannerHtml(bannerState);
  if (html === lastSidebarRtBannerHtml) return;
  lastSidebarRtBannerHtml = html;
  sidebarRoundtableBanner.innerHTML = html;
  sidebarRoundtableBanner.classList.toggle('hidden', !html);
}

function renderSidebar() {
  renderRoleFilterBar();
  renderAttentionBar();
  renderSidebarRoundtableBanner();
  const html = renderSidebarHtml(store, { omitRoundtableList: true });
  if (html !== lastSidebarHtml) {
    lastSidebarHtml = html;
    sidebarList.innerHTML = html;
  }
  syncTimerCountdownTicker();
  if (!pureTermMode) updateDocumentTitle();
}

function renderChatHeader() {
  if (store.activeRoundtable && store.activeRoundtable.roundtable_id) {
    const rt = store.activeRoundtable;
    if (chatProviderIconEl) {
      chatProviderIconEl.classList.add('hidden');
      chatProviderIconEl.innerHTML = '';
    }
    const seatCnt = Array.isArray(rt.seats) ? rt.seats.length : 0;
    const cleanRtTopic = stripRoundtableMachineNoise(rt.topic || '') || '多模型圆桌讨论';
    chatTitleEl.textContent = cleanRtTopic + (seatCnt > 0 ? (' (' + seatCnt + ')') : '');
    if (chatPinIconEl) chatPinIconEl.classList.add('hidden');
    const modeText = rt.mode === 'brainstorm' ? '头脑风暴' : '只读评审';
    const curRound = Math.max(1, Number(rt.current_round || 1));
    const maxRounds = Math.max(1, Number(rt.max_rounds || ROUNDTABLE_DEFAULT_ROUNDS));
    const subText = modeText + ' · 第 ' + curRound + '/' + maxRounds + ' 轮';
    if (chatSubtitleLeftEl) {
      chatSubtitleLeftEl.innerHTML = '<span class="chat-subtitle-meta">' + escapeHtml(subText) + '</span>';
    } else if (chatSubtitleEl) {
      chatSubtitleEl.textContent = subText;
    }
    if (rtHeaderPhaseSlot) {
      rtHeaderPhaseSlot.innerHTML = renderRoundtableHeaderPhaseHtml(rt);
      rtHeaderPhaseSlot.classList.remove('hidden');
    }
    if (chatCtxBadgeEl) {
      chatCtxBadgeEl.className = 'chat-ctx-badge hidden';
      chatCtxBadgeEl.textContent = '';
    }
    if (btnChatDismissState) btnChatDismissState.classList.add('hidden');
    if (chatSubtitleEl) chatSubtitleEl.className = 'chat-subtitle';
    if (chatPillsRowEl) chatPillsRowEl.classList.add('hidden');
    if (btnChatAliasBadge) {
      btnChatAliasBadge.className = 'alias-header-btn hidden';
      btnChatAliasBadge.textContent = '';
      btnChatAliasBadge.dataset.shortOnly = '';
    }
    if (btnChatRoleBadge) {
      btnChatRoleBadge.className = 'role-header-btn hidden';
      btnChatRoleBadge.innerHTML = '';
    }
    if (btnChatRoundtableBadge) {
      btnChatRoundtableBadge.className = 'rt-header-chip hidden';
      btnChatRoundtableBadge.innerHTML = '';
      btnChatRoundtableBadge.dataset.rtId = '';
    }
    if (btnChatFedBadge) {
      btnChatFedBadge.className = 'fed-header-btn hidden';
      btnChatFedBadge.innerHTML = '';
    }
    if (fedTurnBanner) {
      fedTurnBanner.classList.add('hidden');
      fedTurnBanner.innerHTML = '';
    }
    if (chatReviewBanner) {
      chatReviewBanner.classList.add('hidden');
      chatReviewBanner.innerHTML = '';
      chatReviewBanner.dataset.reviewKind = '';
    }
    btnChatTaskBadge.classList.add('hidden');
    btnChatTaskBadge.innerHTML = '';
    btnChatTaskBadge.title = '点击查看当前会话活跃后台任务';
    btnChatTaskBadge.removeAttribute('aria-label');
    btnChatTimerBadge.classList.add('hidden');
    btnChatTimerBadge.innerHTML = '';
    btnChatTeamBadge.classList.add('hidden');
    btnChatTerminal.classList.add('hidden');
    if (btnChatFiles) {
      btnChatFiles.classList.add('hidden');
      btnChatFiles.classList.remove('active');
    }
    btnChatMore.classList.add('hidden');
    btnChatMonitor.classList.add('hidden');
    syncTimerCountdownTicker();
    updateDocumentTitle();
    return;
  }
  if (rtHeaderPhaseSlot) {
    rtHeaderPhaseSlot.innerHTML = '';
    rtHeaderPhaseSlot.classList.add('hidden');
  }
  btnChatMore.classList.remove('hidden');

  const a = store.active;
  const hasSession = !!(a.conversationId || a.boundPid > 0);
  if (!hasSession) {
    if (chatProviderIconEl) {
      chatProviderIconEl.classList.add('hidden');
      chatProviderIconEl.innerHTML = '';
    }
    chatTitleEl.textContent = '选择一个会话开始对话';
    if (chatPinIconEl) chatPinIconEl.classList.add('hidden');
    if (chatSubtitleLeftEl) {
      chatSubtitleLeftEl.innerHTML = '<span class="chat-subtitle-meta">默认静态排序 · 支持跨端草稿与实时同步</span>';
    } else if (chatSubtitleEl) {
      chatSubtitleEl.textContent = '默认静态排序 · 支持跨端草稿与实时同步';
    }
    if (chatCtxBadgeEl) {
      chatCtxBadgeEl.className = 'chat-ctx-badge hidden';
      chatCtxBadgeEl.textContent = '';
    }
    if (btnChatDismissState) btnChatDismissState.classList.add('hidden');
    if (chatSubtitleEl) chatSubtitleEl.className = 'chat-subtitle';
    if (chatPillsRowEl) chatPillsRowEl.classList.add('hidden');
    if (btnChatAliasBadge) {
      btnChatAliasBadge.className = 'alias-header-btn hidden';
      btnChatAliasBadge.textContent = '';
      btnChatAliasBadge.dataset.shortOnly = '';
    }
    if (btnChatRoleBadge) {
      btnChatRoleBadge.className = 'role-header-btn hidden';
      btnChatRoleBadge.innerHTML = '';
    }
    if (btnChatRoundtableBadge) {
      btnChatRoundtableBadge.className = 'rt-header-chip hidden';
      btnChatRoundtableBadge.innerHTML = '';
      btnChatRoundtableBadge.dataset.rtId = '';
    }
    if (btnChatFedBadge) {
      btnChatFedBadge.className = 'fed-header-btn hidden';
      btnChatFedBadge.innerHTML = '';
    }
    if (fedTurnBanner) {
      fedTurnBanner.classList.add('hidden');
      fedTurnBanner.innerHTML = '';
    }
    if (chatReviewBanner) {
      chatReviewBanner.classList.add('hidden');
      chatReviewBanner.innerHTML = '';
      chatReviewBanner.dataset.reviewKind = '';
    }
    btnChatTaskBadge.classList.add('hidden');
    btnChatTaskBadge.innerHTML = '';
    btnChatTaskBadge.title = '点击查看当前会话活跃后台任务';
    btnChatTaskBadge.removeAttribute('aria-label');
    btnChatTimerBadge.classList.add('hidden');
    btnChatTimerBadge.innerHTML = '';
    btnChatTeamBadge.classList.add('hidden');
    btnChatTerminal.classList.remove('hidden');
    if (wbTermTabBtn) wbTermTabBtn.classList.remove('hidden');
    if (btnChatFiles) {
      btnChatFiles.classList.add('hidden');
      btnChatFiles.classList.remove('active');
    }
    if (wbFilesTabBtn) wbFilesTabBtn.classList.add('hidden');
    btnChatMonitor.classList.add('hidden');
    syncTimerCountdownTicker();
    updateDocumentTitle();
    return;
  }

  const tab = store.tabs.find(t => (a.conversationId && t.conversation_id === a.conversationId) || (a.boundPid > 0 && t.wt_pid === a.boundPid));
  const hist = !tab && a.conversationId ? store.conversations.find(c => c.conversation_id === a.conversationId) : null;
  if (chatProviderIconEl) {
    const effProvider = a.provider || (tab && tab.provider) || (hist && hist.provider) || inferCliKey('', a.conversationId);
    const provHtml = providerBadgeHtml(effProvider, { size: 18, extraClass: 'chat-header-prov-icon' });
    if (provHtml) {
      chatProviderIconEl.innerHTML = provHtml;
      chatProviderIconEl.classList.remove('hidden');
    } else {
      chatProviderIconEl.innerHTML = '';
      chatProviderIconEl.classList.add('hidden');
    }
  }
  chatTitleEl.textContent = cleanDisplayTitle(a.title) || shortConvId(a.conversationId) || '新对话';
  if (chatPinIconEl) {
    const isPinned = !!((tab && tab.pinned) || (hist && hist.pinned));
    chatPinIconEl.classList.toggle('hidden', !isPinned || !!a.rootConversationId);
  }

  // Resolve active tasks / timers first for conditional dedup (Redline #1)
  const activeTasks = a.activeTasksLoaded
    ? (Array.isArray(a.activeTasks) ? a.activeTasks : [])
    : (tab && Array.isArray(tab.active_tasks) ? tab.active_tasks : []);
  const activeTimers = a.activeTimersLoaded
    ? (Array.isArray(a.activeTimers) ? a.activeTimers : [])
    : (tab && Array.isArray(tab.active_timers) ? tab.active_timers : []);

  let statePillHtml = '';
  const metaTextParts = [];
  const metaTitleParts = [];
  if (a.wsStatus === 'closed' || a.wsStatus === 'error') {
    statePillHtml = '<span class="status-badge header-state-pill needs_review"><span class="badge-dot" aria-hidden="true"></span><span>连接重连中</span></span>';
  } else if (a.rootConversationId) {
    statePillHtml = '<span class="status-badge header-state-pill history"><span>子会话 · 只读</span></span>';
  } else if (a.boundPid <= 0) {
    statePillHtml = '<span class="status-badge header-state-pill history"><span>历史只读</span></span>';
  } else {
    const badge = runStateBadge(a.runState, true, false);
    const reason = String(a.stateReason || '').trim();
    const suppressTimerReason = activeTimers.length > 0 && /定时等待/.test(reason);
    const suppressTaskReason = activeTasks.length > 0 && /后台任务/.test(reason);
    const effReason = (suppressTimerReason || suppressTaskReason) ? '' : reason;
    const stateText = effReason ? (badge.label + ' · ' + effReason) : badge.label;
    const pillTitle = reason ? (badge.label + ' · ' + reason) : badge.label;
    if (a.runState === 'needs_review') {
      statePillHtml = '<button type="button" class="status-badge header-state-pill needs_review is-clickable" data-act="focus-review" title="' + escapeHtml(pillTitle + ' · 点击定位待处理项') + '">'
        + '<span class="badge-dot" aria-hidden="true"></span>'
        + '<span>' + escapeHtml(stateText) + '</span></button>';
    } else {
      statePillHtml = '<span class="status-badge header-state-pill ' + badge.cls + '" title="' + escapeHtml(pillTitle) + '">'
        + '<span class="badge-dot" aria-hidden="true"></span>'
        + '<span>' + escapeHtml(stateText) + '</span></span>';
    }
  }
  if (a.runningSubagentsCount > 0) {
    const sTxt = a.runningSubagentsCount + ' 个子Agent';
    metaTextParts.push(sTxt);
    metaTitleParts.push(sTxt);
  }
  if (a.runningTasksCount > 0 && activeTasks.length === 0) {
    const tTxt = a.runningTasksCount + ' 个后台任务';
    metaTextParts.push(tTxt);
    metaTitleParts.push(tTxt);
  }
  if (a.cwd) {
    metaTextParts.push(middleTruncatePath(a.cwd, 38));
    metaTitleParts.push(a.cwd);
  }

  const metaSpanHtml = metaTextParts.length > 0
    ? '<span class="chat-subtitle-meta" title="' + escapeHtml(metaTitleParts.join(' · ')) + '">' + escapeHtml(metaTextParts.join(' · ')) + '</span>'
    : '';
  if (chatSubtitleLeftEl) {
    chatSubtitleLeftEl.innerHTML = statePillHtml + metaSpanHtml;
  } else if (chatSubtitleEl) {
    chatSubtitleEl.innerHTML = statePillHtml + metaSpanHtml;
  }

  if (chatCtxBadgeEl) {
    if (a.context && a.context.context_limit > 0) {
      const rawPct = Number(a.context.context_percent || 0);
      const pct = Number.isFinite(rawPct) ? Math.min(100, Math.max(0, Math.round(rawPct))) : 0;
      const lvl = contextUsageLevel(rawPct);
      const ctxTip = (a.context.context_used || 0).toLocaleString() + ' / ' + (a.context.context_limit || 0).toLocaleString() + ' tokens · 点击查看上下文与任务面板';
      chatCtxBadgeEl.className = 'chat-ctx-badge ctx-' + lvl;
      chatCtxBadgeEl.textContent = 'Ctx ' + pct + '%';
      chatCtxBadgeEl.title = ctxTip;
    } else {
      chatCtxBadgeEl.className = 'chat-ctx-badge hidden';
      chatCtxBadgeEl.textContent = '';
    }
  }
  renderReviewBanner();

  if (chatSubtitleEl) {
    chatSubtitleEl.className = 'chat-subtitle'
      + (a.wsStatus === 'closed' || a.wsStatus === 'error' ? ' warn'
        : (a.runState === 'error' ? ' error'
          : (a.runState === 'needs_review' ? ' review'
            : (a.runState === 'waiting' ? ' waiting'
              : (a.runState === 'running' ? ' running' : '')))));
  }

  // Row 3 pills: Role -> @Alias|#Short -> Fed -> Timer -> Task -> Team (no empty "+ 别名" / "+ 角色" placeholders)
  let anyPillVisible = false;
  if (btnChatRoleBadge) {
    if (a.rootConversationId) {
      btnChatRoleBadge.className = 'role-header-btn hidden';
      btnChatRoleBadge.innerHTML = '';
    } else {
      const curRole = a.role || (tab && tab.role) || (hist && hist.role) || null;
      const badgeText = roleBadgeText(curRole);
      if (badgeText) {
        const col = normalizeRoleColor(curRole.color);
        btnChatRoleBadge.className = 'role-header-btn role-pill role-color-' + col;
        btnChatRoleBadge.innerHTML = renderRolePillInnerHtml(curRole);
        btnChatRoleBadge.title = buildRoleTooltip(curRole, { interactive: true });
        anyPillVisible = true;
      } else {
        btnChatRoleBadge.className = 'role-header-btn hidden';
        btnChatRoleBadge.innerHTML = '';
      }
    }
  }

  if (btnChatRoundtableBadge) {
    const inRt = !a.rootConversationId && Boolean(a.inRoundtable && a.activeRoundtableId);
    if (inRt) {
      const rCur = Math.max(0, Number(a.roundtableRound || 0));
      const rMax = Math.max(0, Number(a.roundtableMaxRounds || 0));
      const pillLabel = rCur > 0
        ? ('会议中 · 第 ' + rCur + (rMax > 0 ? ('/' + rMax) : '') + ' 轮 ›')
        : '会议中 · 进入圆桌 ›';
      const cleanRtTopic = stripRoundtableMachineNoise(a.roundtableTopic || '');
      btnChatRoundtableBadge.className = 'rt-header-chip';
      btnChatRoundtableBadge.dataset.rtId = a.activeRoundtableId;
      btnChatRoundtableBadge.innerHTML = '<span class="rt-header-chip-dot" aria-hidden="true"></span>'
        + '<span>' + escapeHtml(pillLabel) + '</span>';
      btnChatRoundtableBadge.title = '正在参与圆桌会议' + (cleanRtTopic ? (' · ' + cleanRtTopic) : '') + '，点击直达圆桌';
      anyPillVisible = true;
    } else {
      btnChatRoundtableBadge.className = 'rt-header-chip hidden';
      btnChatRoundtableBadge.innerHTML = '';
      btnChatRoundtableBadge.dataset.rtId = '';
    }
  }

  if (btnChatAliasBadge) {
    if (a.rootConversationId) {
      btnChatAliasBadge.className = 'alias-header-btn hidden';
      btnChatAliasBadge.innerHTML = '';
      btnChatAliasBadge.dataset.shortOnly = '';
    } else {
      const curAlias = String(a.alias || (tab && tab.alias) || (hist && hist.alias) || '').trim();
      const short = shortConvId(a.conversationId);
      if (curAlias) {
        btnChatAliasBadge.className = 'alias-header-btn alias-pill';
        btnChatAliasBadge.dataset.shortOnly = '';
        btnChatAliasBadge.innerHTML = '<span class="alias-pill-text">' + escapeHtml('@' + curAlias) + '</span>'
          + (short ? '<span class="alias-pill-code">' + escapeHtml(short) + '</span>' : '');
        btnChatAliasBadge.title = '会话别名 @' + curAlias + (short ? (' (' + short + ')') : '') + ' · 点击修改名称与别名';
        anyPillVisible = true;
      } else if (short) {
        btnChatAliasBadge.className = 'alias-header-btn short-only';
        btnChatAliasBadge.dataset.shortOnly = short;
        btnChatAliasBadge.textContent = short;
        btnChatAliasBadge.title = '点击复制会话短码 ' + short;
        anyPillVisible = true;
      } else {
        btnChatAliasBadge.className = 'alias-header-btn hidden';
        btnChatAliasBadge.innerHTML = '';
        btnChatAliasBadge.dataset.shortOnly = '';
      }
    }
  }

  renderFedHeaderAndBanner(tab);
  if (btnChatFedBadge && !btnChatFedBadge.classList.contains('hidden')) {
    anyPillVisible = true;
  }

  if (activeTasks.length > 0) {
    const taskView = buildTaskBadgeView(activeTasks);
    btnChatTaskBadge.innerHTML = taskView.html;
    btnChatTaskBadge.title = taskView.title;
    btnChatTaskBadge.setAttribute('aria-label', taskView.ariaLabel);
    btnChatTaskBadge.classList.remove('hidden');
    anyPillVisible = true;
  } else {
    btnChatTaskBadge.classList.add('hidden');
    btnChatTaskBadge.innerHTML = '';
    btnChatTaskBadge.title = '点击查看当前会话活跃后台任务';
    btnChatTaskBadge.removeAttribute('aria-label');
    maybeCloseStaleTaskPopover(a.conversationId, a.boundPid, []);
  }
  if (activeTimers.length > 0) {
    const primary = activeTimers[0];
    const cdText = formatTimerCountdown(primary);
    const fireAttr = (!primary.cron_expression && primary.fire_at) ? (' data-timer-fire-at="' + escapeHtml(primary.fire_at) + '"') : '';
    const cntSuffix = activeTimers.length > 1 ? (' ×' + activeTimers.length) : '';
    btnChatTimerBadge.innerHTML = '<span aria-hidden="true">' + UI_SVG_CLOCK + '</span>'
      + '<span' + fireAttr + '>' + escapeHtml(cdText) + '</span>'
      + (cntSuffix ? '<span>' + escapeHtml(cntSuffix) + '</span>' : '')
      + '<span aria-hidden="true">▾</span>';
    btnChatTimerBadge.classList.remove('hidden');
    anyPillVisible = true;
  } else {
    btnChatTimerBadge.classList.add('hidden');
    btnChatTimerBadge.innerHTML = '';
    maybeCloseStaleTimerPopover(a.conversationId, a.boundPid, []);
  }
  syncTimerCountdownTicker();

  a.team = tab ? tab.team : null;
  if (a.team && a.team.member_count >= 2) {
    const aliasMap = buildAliasByConvIdMap();
    const selfCid = a.conversationId || '';
    const selfShort = selfCid ? shortConvId(selfCid) : '';
    let peers = [];
    if (Array.isArray(a.team.members) && a.team.members.length > 0) {
      const others = a.team.members.filter(m => m && m.conversation_id !== selfCid && (!selfShort || m.short_id !== selfShort));
      const directOthers = others.filter(m => m.direct);
      peers = directOthers.length > 0 ? directOthers : others;
    } else {
      peers = a.team.direct_peers && a.team.direct_peers.length ? a.team.direct_peers : (a.team.peers || []);
    }
    const first = peers.length ? resolvePeerLabel(peers[0], aliasMap, a.team) : ('×' + a.team.member_count);
    const vars = teamColorVars(a.team.color_index);
    btnChatTeamBadge.innerHTML = UI_SVG_BOLT + '<span>' + escapeHtml(
      peers.length > 1
        ? ('与 ' + first + ' 等 ' + peers.length + ' 个协同')
        : ('与 ' + first + ' 协同')
    ) + '</span><span aria-hidden="true">▾</span>';
    btnChatTeamBadge.style.color = vars.color;
    btnChatTeamBadge.style.background = vars.bg;
    btnChatTeamBadge.classList.remove('hidden');
    anyPillVisible = true;
  } else {
    btnChatTeamBadge.classList.add('hidden');
  }

  if (chatPillsRowEl) {
    chatPillsRowEl.classList.toggle('hidden', !anyPillVisible);
  }

  // Hide raw terminal entry on AStudio virtual-PID sessions (no local PTY)
  const isAst = isActiveAStudioSession();
  btnChatTerminal.classList.toggle('hidden', isAst);
  if (wbTermTabBtn) wbTermTabBtn.classList.toggle('hidden', isAst);
  if (isAst && workbenchOpen && workbenchTab === 'term' && !pureTermMode) {
    openWorkbench('monitor');
  }

  // Session Files Hub button (fixed visible whenever active session has a conversationId)
  const hasConvId = Boolean(a.conversationId);
  if (btnChatFiles) {
    btnChatFiles.classList.toggle('hidden', !hasConvId);
    btnChatFiles.disabled = !hasConvId;
    btnChatFiles.classList.toggle('active', hasConvId && workbenchOpen && workbenchTab === 'files');
  }
  if (wbFilesTabBtn) {
    wbFilesTabBtn.classList.toggle('hidden', !hasConvId);
  }
  if (!hasConvId && workbenchOpen && workbenchTab === 'files' && !pureTermMode) {
    openWorkbench('monitor');
  }

  // Monitor badge (show whenever a conversation OR bound active PID is selected)
  const bgTotal = (a.runningTasksCount || 0) + (a.runningSubagentsCount || 0);
  btnChatMonitor.classList.toggle('hidden', !hasSession);
  btnChatMonitor.classList.toggle('active', bgTotal > 0);
  if (bgTotal > 0) {
    monitorBadge.textContent = bgTotal > 9 ? '9+' : String(bgTotal);
    monitorBadge.classList.remove('hidden');
  } else {
    monitorBadge.classList.add('hidden');
  }

  // Dynamic browser tab title
  updateDocumentTitle();
}

function hydrateDeliverableSizes(roots = [chatMessages]) {
  for (const root of roots) {
    if (!root || !root.querySelectorAll) continue;
    root.querySelectorAll('[data-file-card]').forEach(card => {
      const p = card.dataset.fileCard;
      if (!p) return;
      const existing = fileSizeCache.get(p);
      if (existing !== undefined) {
        if (existing > 0) {
          const nameEl = card.querySelector('.file-card-name');
          if (nameEl && !nameEl.textContent.includes('·')) {
            nameEl.textContent = nameEl.textContent + ' · ' + formatFileSize(existing);
          }
        }
        return;
      }
      setBoundedMap(fileSizeCache, p, -2, 200); // inflight sentinel
      headFile(p).then(info => {
        if (info && info.size >= 0) {
          setBoundedMap(fileSizeCache, p, info.size, 200);
          const szText = ' · ' + formatFileSize(info.size);
          chatMessages.querySelectorAll('[data-file-card]').forEach(c => {
            if (c.dataset.fileCard !== p) return;
            const nameEl = c.querySelector('.file-card-name');
            if (nameEl && !nameEl.textContent.includes('·')) {
              nameEl.textContent = nameEl.textContent + szText;
            }
          });
        } else {
          setBoundedMap(fileSizeCache, p, -1, 200);
        }
      }).catch(() => setBoundedMap(fileSizeCache, p, -1, 200));
    });
  }
}

function parseSingleElement(html) {
  const tpl = document.createElement('template');
  tpl.innerHTML = html.trim();
  return tpl.content.firstElementChild;
}

function cancelScheduledFrameRender() {
  if (frameRenderTimer) {
    clearTimeout(frameRenderTimer);
    frameRenderTimer = null;
  }
  if (frameRenderRaf) {
    cancelAnimationFrame(frameRenderRaf);
    frameRenderRaf = 0;
  }
  pendingFrameRender = null;
}

function patchMessagesDom() {
  if (store.activeRoundtable && store.activeRoundtable.roundtable_id) {
    renderRoundtableStreamDom();
    return;
  }
  const spec = buildMessageNodeSpecs(store, fileSizeCache);
  const sessTag = String(openSessionSeq);
  if (spec.emptyMode) {
    const dashHtml = renderCommandDashboardHtml(store, {
      isRemoteWeb: remoteWebState.active,
      connState: resolveHostConnState()
    });
    if (chatMessages.dataset.mode !== 'empty' || chatMessages.dataset.sessionSeq !== sessTag || chatMessages.dataset.dashSig !== dashHtml) {
      chatMessages.innerHTML = dashHtml;
      chatMessages.dataset.mode = 'empty';
      chatMessages.dataset.sessionSeq = sessTag;
      chatMessages.dataset.dashSig = dashHtml;
    }
    return;
  }
  delete chatMessages.dataset.dashSig;

  let inner = chatMessages.firstElementChild;
  if (
    chatMessages.dataset.mode !== 'list' ||
    chatMessages.dataset.sessionSeq !== sessTag ||
    !inner ||
    !inner.classList.contains('chat-messages-inner')
  ) {
    inner = document.createElement('div');
    inner.className = 'chat-messages-inner';
    chatMessages.innerHTML = '';
    chatMessages.appendChild(inner);
    chatMessages.dataset.mode = 'list';
    chatMessages.dataset.sessionSeq = sessTag;
  }

  const existing = new Map();
  for (const child of Array.from(inner.children)) {
    const k = child.dataset && child.dataset.msgKey;
    if (k) existing.set(k, child);
    else child.remove();
  }

  const nextKeys = new Set(spec.nodes.map(n => n.key));
  for (const [k, oldEl] of existing.entries()) {
    if (!nextKeys.has(k)) {
      oldEl.remove();
      existing.delete(k);
    }
  }

  const dirtyNodes = [];

  for (let idx = 0; idx < spec.nodes.length; idx++) {
    const ns = spec.nodes[idx];
    let el = existing.get(ns.key);
    if (el && el.dataset.renderSig === ns.sig) {
      // Unchanged node: preserve DOM, text selection, scrollbars & images.
    } else {
      const nextEl = parseSingleElement(ns.renderHtml());
      if (!nextEl) continue;
      nextEl.dataset.msgKey = ns.key;
      nextEl.dataset.renderSig = ns.sig;
      if (el) {
        inner.replaceChild(nextEl, el);
      } else {
        inner.insertBefore(nextEl, inner.children[idx] || null);
      }
      el = nextEl;
      dirtyNodes.push(nextEl);
    }
    const curAtIdx = inner.children[idx];
    if (curAtIdx !== el) {
      inner.insertBefore(el, curAtIdx || null);
    }
  }

  if (dirtyNodes.length > 0) {
    hydrateDeliverableSizes(dirtyNodes);
  }
}

function isInAroundSeqHistory() {
  return Boolean(store.active && store.active.windowMode === 'around_seq' && store.active.hasMoreNewer);
}

function renderMessages({ preserveScroll = false, scrollToSeq = 0, skipSearchMarkUpdate = false } = {}) {
  const prevTop = chatMessages.scrollTop;
  const prevHeight = chatMessages.scrollHeight;
  const inHistory = isInAroundSeqHistory();
  if (inHistory) followBottom = false;
  const shouldFollow = !preserveScroll && !scrollToSeq && !inHistory && followBottom;

  if (activeSearchMarks.length > 0) {
    clearChatSearchMarks();
  }

  patchMessagesDom();
  syncAllSequenceCards();
  syncAllTableCards();
  syncTimerCountdownTicker();

  if (!skipSearchMarkUpdate && store.ui.inChatSearchOpen && activeSearchTerms.length > 0) {
    applyChatSearchMarks(activeSearchTerms);
    store.ui.inChatSearchMatches = activeSearchMarks;
    if (activeSearchMarks.length > 0) {
      const clamped = activeSearchMarkIdx >= 0
        ? Math.min(activeSearchMarkIdx, activeSearchMarks.length - 1)
        : activeSearchMarks.length - 1;
      markActiveSearchOccurrence(clamped, { scroll: false });
      store.ui.inChatSearchIdx = activeSearchMarkIdx;
    } else {
      activeSearchMarkIdx = -1;
      store.ui.inChatSearchIdx = -1;
      chatSearchCount.textContent = '0/0';
    }
  }

  if (scrollToSeq > 0) {
    const target = chatMessages.querySelector('.tool-entry[data-seq="' + scrollToSeq + '"]')
      || chatMessages.querySelector('.msg-row[data-seq="' + scrollToSeq + '"]');
    if (target) {
      target.scrollIntoView({ block: 'center', behavior: 'smooth' });
      followBottom = inHistory ? false : isNearBottom();
      updateScrollFab(inHistory || !followBottom);
      return;
    }
  }
  if (preserveScroll) {
    if (isChatMessagesVisible()) {
      const delta = chatMessages.scrollHeight - prevHeight;
      if (delta > 0) {
        chatMessages.scrollTop = prevTop + delta;
        if (Date.now() < navJumpPendingUntil) {
          navJumpTargetTop += delta;
        }
      } else {
        chatMessages.scrollTop = prevTop;
      }
    }
  } else if (shouldFollow) {
    scrollToBottom();
  }
  updateScrollFab(inHistory || !isNearBottom());
}

function activatePendingSearchIfReady() {
  if (!store.active.pendingSearchQuery || !store.active.highlightSeq) return false;
  if (!store.active.items.some(x => x.seq === store.active.highlightSeq)) return false;
  const pq = store.active.pendingSearchQuery;
  const hitSeq = store.active.highlightSeq;
  store.active.pendingSearchQuery = '';
  store.active.highlightSeq = 0;
  store.ui.inChatSearchOpen = true;
  chatSearchBar.classList.remove('hidden');
  chatSearchInput.value = pq;
  runInChatSearch(0, { preferredSeq: hitSeq, multiTerm: true });
  return true;
}

function flushScheduledFrameRender() {
  frameRenderRaf = 0;
  const req = pendingFrameRender;
  pendingFrameRender = null;
  if (!req || req.gen !== activeSocketGen) return;
  lastFrameRenderAt = performance.now();
  renderChatHeader();
  if (activatePendingSearchIfReady()) {
    renderPendingCards();
    renderFooterMode();
    return;
  }
  const effectiveScrollSeq = store.ui.inChatSearchOpen ? 0 : req.scrollToSeq;
  if (effectiveScrollSeq > 0 && store.active.items.some(x => x.seq === effectiveScrollSeq)) {
    expandToolGroupContainingSeq(effectiveScrollSeq);
  }
  renderMessages({ scrollToSeq: effectiveScrollSeq });
  if (store.active.highlightSeq && store.active.items.some(x => x.seq === store.active.highlightSeq)) {
    const hitSeq = store.active.highlightSeq;
    setTimeout(() => {
      if (req.gen === activeSocketGen && !store.ui.inChatSearchOpen && store.active.highlightSeq === hitSeq) {
        store.active.highlightSeq = 0;
        renderMessages({ preserveScroll: true });
      }
    }, 1600);
  }
  renderPendingCards();
  renderFooterMode();
  if (store.active.pendingFocusReview && store.active.initialized) {
    store.active.pendingFocusReview = false;
    if (!store.ui.inChatSearchOpen && !(store.active.highlightSeq > 0) && !store.active.pendingSearchQuery) {
      focusPendingReviewTarget(false);
    }
  }
}

function scheduleFrameRender(gen, { scrollToSeq = 0, immediate = false } = {}) {
  const prevSeq = pendingFrameRender ? pendingFrameRender.scrollToSeq : 0;
  pendingFrameRender = {
    gen,
    scrollToSeq: scrollToSeq || prevSeq
  };
  const queueRaf = () => {
    if (!frameRenderRaf) {
      frameRenderRaf = requestAnimationFrame(flushScheduledFrameRender);
    }
  };
  if (immediate) {
    if (frameRenderTimer) { clearTimeout(frameRenderTimer); frameRenderTimer = null; }
    queueRaf();
    return;
  }
  const elapsed = performance.now() - lastFrameRenderAt;
  if (elapsed >= STREAM_RENDER_THROTTLE_MS) {
    if (frameRenderTimer) { clearTimeout(frameRenderTimer); frameRenderTimer = null; }
    queueRaf();
  } else if (!frameRenderTimer) {
    frameRenderTimer = setTimeout(() => {
      frameRenderTimer = null;
      queueRaf();
    }, Math.max(16, STREAM_RENDER_THROTTLE_MS - elapsed));
  }
}

function renderPendingCards() {
  if (store.activeRoundtable && store.activeRoundtable.roundtable_id) {
    if (authExpireTimer) {
      clearTimeout(authExpireTimer);
      authExpireTimer = null;
    }
    if (authPromptSlot.innerHTML) {
      authPromptSlot.innerHTML = '';
      authPromptSlot.dataset.renderedId = '';
    }
    if (questionSlot.innerHTML) {
      questionSlot.innerHTML = '';
      questionSlot.dataset.renderedId = '';
    }
    renderReviewBanner();
    return;
  }
  if (authExpireTimer) {
    clearTimeout(authExpireTimer);
    authExpireTimer = null;
  }
  if (store.active.pendingAuthPrompt && isAuthPromptExpired(store.active.pendingAuthPrompt)) {
    store.active.pendingAuthPrompt = null;
  }
  const curAuth = store.active.pendingAuthPrompt;
  if (curAuth && Number(curAuth.expires_at_ms || 0) > Date.now()) {
    const remain = Math.min(2147483647, Number(curAuth.expires_at_ms) - Date.now() + 50);
    authExpireTimer = setTimeout(() => {
      authExpireTimer = null;
      renderPendingCards();
    }, remain);
  }

  // Preserve focused textarea selection in question card if unchanged
  const authHtml = renderPendingAuthHtml(store);
  const prevAuthId = authPromptSlot.dataset.renderedId || '';
  const curAuthSig = (curAuth && authHtml)
    ? (curAuth.prompt_id + ':' + curAuth.kind + ':' + (curAuth.echo_state || '') + ':' + (curAuth.expires_at_ms || 0))
    : '';
  if (curAuthSig !== prevAuthId) {
    authPromptSlot.innerHTML = authHtml;
    authPromptSlot.dataset.renderedId = curAuthSig;
  }

  const qHtml = renderPendingQuestionHtml(store);
  const curQ = store.active.pendingQuestion;
  const curQSig = curQ ? (curQ.id + ':' + curQ.seq) : '';
  if (curQSig !== (questionSlot.dataset.renderedId || '')) {
    questionSlot.innerHTML = qHtml;
    questionSlot.dataset.renderedId = curQSig;
  }
  renderReviewBanner();
}

function rerenderQuestionCardForce() {
  questionSlot.innerHTML = renderPendingQuestionHtml(store);
}

function renderFooterMode() {
  if (store.activeRoundtable && store.activeRoundtable.roundtable_id) {
    barResume.classList.add('hidden');
    barSideSession.classList.add('hidden');
    composerWrap.classList.add('hidden');
    composerRunSendMode = 'queue';
    if (composerRunModeBar) {
      composerRunModeBar.classList.add('hidden');
      composerRunModeBar.innerHTML = '';
    }
    return;
  }
  const a = store.active;
  const hasSession = !!(a.conversationId || a.boundPid > 0);
  if (!hasSession) {
    barResume.classList.add('hidden');
    barSideSession.classList.add('hidden');
    composerWrap.classList.add('hidden');
    return;
  }
  if (a.rootConversationId) {
    barResume.classList.add('hidden');
    composerWrap.classList.add('hidden');
    sideSessionLabel.textContent = '正在查看只读子会话：' + (a.sideLabel || shortConvId(a.conversationId));
    barSideSession.classList.remove('hidden');
    return;
  }
  barSideSession.classList.add('hidden');
  if (a.boundPid <= 0) {
    composerWrap.classList.add('hidden');
    barResume.classList.remove('hidden');
    renderResumeBar();
  } else {
    barResume.classList.add('hidden');
    composerWrap.classList.remove('hidden');
  }
  renderQueueTray();
  renderQuotePreviewBar();
  renderAttachStrip();
  syncLocalDesktopUi();
  updateComposerButtons();
}

// =========================================================================
// Module A: Session Resume Metadata (CWD + Launch Command/Args) Helpers & Bar
// =========================================================================

const RESUME_SOURCE_LABELS = {
  manual: '手动锁定（已保存为该会话默认）',
  hook: 'CLI Hook 上报',
  transcript: '会话记录（Transcript）解析',
  api: '上次启动/恢复 API 参数',
  env: '环境变量（IFLYTERM_LAUNCH_CMD）',
  proc_tree: '原终端进程树识别',
  tab: '终端工作目录（OSC 9;9）',
  '': '系统默认'
};

const RESUME_CWD_PROBE_TTL_MS = 30000;
const RESUME_CWD_PROBE_ERR_BACKOFF_MS = 10000;
const MAX_RESUME_CWD_CACHE = 128;
const resumeCwdExistsCache = new Map(); // normPath -> { exists: boolean, failed?: boolean, at: number }
const resumeCwdProbeInFlight = new Set();
let resumeNowSubmitting = false;

function containsSensitiveLaunchSecret(rawText = '') {
  const s = String(rawText || '');
  if (!s) return false;
  if (/(?:^|[^a-z0-9])(api[_-]?key|token|secret|passwd|password|auth(?:orization)?|credential|cookie|private[_-]?key)\s*[:=]/i.test(s)) {
    return true;
  }
  return /(?:\bsk-|\bghp_|\bgho_|\bgithub_pat_|\bAIza|\bAKIA[0-9A-Z]{16}\b|\bASIA[0-9A-Z]{16}\b|\bxox[baprs]-|\bglpat-|\bhf_|\bnpm_|\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,})/.test(s)
    || /\b(?:Bearer\s+\S{6,}|Basic\s+[A-Za-z0-9+/=]{8,})/i.test(s);
}

function normalizeResumeProvider(provider = '', conversationId = '') {
  const p = String(provider || '').trim().toLowerCase();
  if (p === 'agy-desktop' || p === 'agy') return 'agy';
  if (p === 'claude' || p === 'codex' || p === 'pi' || p === 'astudio') return p;
  const cid = String(conversationId || '').trim().toLowerCase();
  if (cid.startsWith('claude:')) return 'claude';
  if (cid.startsWith('codex:')) return 'codex';
  if (cid.startsWith('pi:')) return 'pi';
  if (cid.startsWith('astudio:')) return 'astudio';
  if (cid.startsWith('agy-desktop:')) return 'agy';
  return 'agy';
}

function defaultCmdForResumeProvider(provider) {
  switch (normalizeResumeProvider(provider)) {
    case 'claude': return 'claude';
    case 'codex': return 'codex';
    case 'pi': return 'pi';
    default: return 'agy';
  }
}

function getResumePresetsForProvider(provider) {
  switch (normalizeResumeProvider(provider)) {
    case 'claude': return ['claude'];
    case 'codex': return ['codex'];
    case 'pi': return ['pi'];
    default: return ['agy', 'agxy', 'agx'];
  }
}

function inferLaunchProviderFromCmd(rawCmd = '') {
  const trimmed = String(rawCmd || '').trim();
  if (!trimmed) return '';
  const firstToken = trimmed.split(/\s+/)[0].replace(/^["']|["']$/g, '');
  const base = firstToken
    .replace(/^.*[/\\]/, '')
    .replace(/\.(?:exe|cmd|bat|ps1|mjs|cjs|js)$/i, '')
    .toLowerCase();
  if (!base) return '';
  if (base === 'agy' || base === 'agx' || base === 'agxy' || base === 'antigravity') return 'agy';
  if (base === 'claude') return 'claude';
  if (base === 'codex') return 'codex';
  if (base === 'pi') return 'pi';
  if (base === 'astudio') return 'astudio';
  if (PURE_SHELLS.has(base)) return 'shell';
  return '';
}

function isLaunchCmdCompatibleWithProvider(rawCmd = '', targetProvider = 'agy') {
  const trimmed = String(rawCmd || '').trim();
  if (!trimmed) return true;
  const inferred = inferLaunchProviderFromCmd(trimmed);
  if (inferred === 'shell' || inferred === 'astudio') return false;
  if (inferred && inferred !== normalizeResumeProvider(targetProvider)) return false;
  return true;
}

function stripConvIdPrefix(conversationId = '') {
  const cid = String(conversationId || '').trim();
  const idx = cid.indexOf(':');
  if (idx > 0) {
    const prefix = cid.slice(0, idx).toLowerCase();
    if (prefix === 'claude' || prefix === 'codex' || prefix === 'pi' || prefix === 'agy-desktop' || prefix === 'astudio') {
      return cid.slice(idx + 1);
    }
  }
  return cid;
}

function buildResumePreviewCommand(targetProvider, conversationId, command, args) {
  const prov = normalizeResumeProvider(targetProvider, conversationId);
  const rawId = stripConvIdPrefix(conversationId) || '<session>';
  const baseCmd = String(command || '').trim() || defaultCmdForResumeProvider(prov);
  const extraArgs = String(args || '').trim();
  let full = extraArgs ? (baseCmd + ' ' + extraArgs) : baseCmd;
  const low = ' ' + full.toLowerCase() + ' ';
  if (prov === 'claude') {
    if (!low.includes(' --resume') && !low.includes(' -r ')) {
      full += ' --resume ' + rawId;
    }
  } else if (prov === 'codex') {
    if (!low.includes(' resume ')) {
      full += ' resume ' + rawId;
    }
  } else if (prov === 'pi') {
    if (!low.includes(' --session')) {
      full += ' --session ' + rawId;
    }
  } else {
    if (!low.includes(' --conversation') && !low.includes(' --resume') && !low.includes(' -r ')) {
      full += ' --conversation ' + rawId;
    }
  }
  return full;
}

function hasSkipPermissionsFlag(command = '', args = '') {
  const combined = (String(command || '') + ' ' + String(args || '')).toLowerCase();
  return /(?:^|\s)(?:--dangerously-skip-permissions|--dangerously-bypass-approvals-and-sandbox|--yolo|--full-auto|--approval-mode(?:=|\s+)never|--ask-for-approval(?:=|\s+)never|-a\s+never|--sandbox(?:=|\s+)danger-full-access)(?:\s|$)/.test(combined);
}

function normalizeComparableDir(dirPath = '') {
  let s = String(dirPath || '').trim();
  if (!s) return '';
  s = s.replace(/\\/g, '/');
  if (s.length > 1 && !/^[a-zA-Z]:\/$/.test(s)) {
    s = s.replace(/\/+$/, '');
  }
  if (/^[a-zA-Z]:/.test(s)) s = s.toLowerCase();
  return s;
}

function sameNormalizedDir(a = '', b = '') {
  const na = normalizeComparableDir(a);
  const nb = normalizeComparableDir(b);
  return !!na && na === nb;
}

function extractResumeMeta(obj) {
  if (!obj || typeof obj !== 'object') return null;
  const src = (obj.meta && typeof obj.meta === 'object') ? { ...obj.meta, ...obj } : obj;
  const hasAny =
    src.resume_cwd !== undefined ||
    src.resume_cwd_source !== undefined ||
    src.resume_cmd !== undefined ||
    src.resume_args !== undefined ||
    src.resume_args_list !== undefined ||
    src.resume_cmd_source !== undefined ||
    src.resume_locked !== undefined ||
    src.resume_cwd_exists !== undefined ||
    src.resume_cwd_missing !== undefined;
  if (!hasAny) return null;
  const argsList = Array.isArray(src.resume_args_list)
    ? src.resume_args_list.map(x => String(x || '')).filter(Boolean)
    : null;
  const argsStr = src.resume_args !== undefined
    ? String(src.resume_args || '').trim()
    : (argsList ? argsList.join(' ').trim() : '');
  const cwdSource = String(src.resume_cwd_source || '').trim();
  const cmdSource = String(src.resume_cmd_source || '').trim();
  const locked = src.resume_locked !== undefined
    ? !!src.resume_locked
    : (cwdSource === 'manual' || cmdSource === 'manual');
  return {
    resume_cwd: String(src.resume_cwd || '').trim(),
    resume_cwd_source: cwdSource,
    resume_cmd: String(src.resume_cmd || '').trim(),
    resume_args: argsStr,
    resume_args_list: argsList || (argsStr ? argsStr.split(/\s+/).filter(Boolean) : []),
    resume_cmd_source: cmdSource,
    resume_locked: locked,
    resume_cwd_missing: src.resume_cwd_missing === true || src.resume_cwd_exists === false,
    resume_cwd_exists_known: src.resume_cwd_missing !== undefined || src.resume_cwd_exists !== undefined
  };
}

function applyResumeMetaToRecord(rec, meta) {
  if (!rec || !meta) return;
  rec.resume_cwd = meta.resume_cwd;
  rec.resume_cwd_source = meta.resume_cwd_source;
  rec.resume_cmd = meta.resume_cmd;
  rec.resume_args = meta.resume_args;
  rec.resume_args_list = meta.resume_args_list;
  rec.resume_cmd_source = meta.resume_cmd_source;
  rec.resume_locked = meta.resume_locked;
  if (meta.resume_cwd_exists_known) {
    rec.resume_cwd_missing = meta.resume_cwd_missing;
    rec.resume_cwd_exists = !meta.resume_cwd_missing;
  }
  if (meta.resume_cwd && !rec.cwd) {
    rec.cwd = meta.resume_cwd;
  }
}

function clearResumeMetaOnRecord(rec) {
  if (!rec) return;
  delete rec.resume_cwd;
  delete rec.resume_cwd_source;
  delete rec.resume_cmd;
  delete rec.resume_args;
  delete rec.resume_args_list;
  delete rec.resume_cmd_source;
  delete rec.resume_locked;
}

function syncResumeMetaFromSource(sourceObj, { conversationId = '', isSide = false, allowEmptyClear = false } = {}) {
  if (isSide) return;
  const meta = extractResumeMeta(sourceObj);
  const cid = conversationId || (sourceObj && sourceObj.conversation_id) || store.active.conversationId || '';
  if (!meta) {
    if (!allowEmptyClear) return;
    if (cid && store.active.conversationId === cid && !store.active.rootConversationId) {
      store.active.resumeMeta = null;
    }
    if (cid) {
      const conv = store.conversations.find(c => c.conversation_id === cid);
      if (conv) clearResumeMetaOnRecord(conv);
      const tab = store.tabs.find(t => t.conversation_id === cid);
      if (tab) clearResumeMetaOnRecord(tab);
    }
    return;
  }
  if (cid && store.active.conversationId === cid && !store.active.rootConversationId) {
    store.active.resumeMeta = meta;
    if (meta.resume_cwd && !store.active.cwd) {
      store.active.cwd = meta.resume_cwd;
    }
  }
  if (cid) {
    const conv = store.conversations.find(c => c.conversation_id === cid);
    if (conv) applyResumeMetaToRecord(conv, meta);
    const tab = store.tabs.find(t => t.conversation_id === cid);
    if (tab) applyResumeMetaToRecord(tab, meta);
  }
}

function getResumeMetaForConversation(conversationId = '') {
  const cid = conversationId || store.active.conversationId || '';
  if (cid && cid === store.active.conversationId && store.active.resumeMeta) {
    return store.active.resumeMeta;
  }
  const tab = cid ? store.tabs.find(t => t.conversation_id === cid) : null;
  const fromTab = extractResumeMeta(tab);
  if (fromTab) return fromTab;
  const hist = cid ? store.conversations.find(c => c.conversation_id === cid) : null;
  const fromHist = extractResumeMeta(hist);
  if (fromHist) return fromHist;
  return {
    resume_cwd: (tab && tab.cwd) || (hist && hist.cwd) || (cid === store.active.conversationId ? store.active.cwd : '') || '',
    resume_cwd_source: '',
    resume_cmd: '',
    resume_args: '',
    resume_args_list: [],
    resume_cmd_source: '',
    resume_locked: false,
    resume_cwd_missing: false,
    resume_cwd_exists_known: false
  };
}

function findCompatibleFallbackLaunch(targetProvider) {
  const prov = normalizeResumeProvider(targetProvider);
  const list = Array.isArray(store.recentLaunches) ? store.recentLaunches : [];
  for (const item of list) {
    if (!item || !item.command) continue;
    if (isLaunchCmdCompatibleWithProvider(item.command, prov)) {
      return { command: String(item.command).trim(), args: String(item.args || '').trim() };
    }
  }
  return { command: '', args: '' };
}

function resolveResumeSourceBadge(meta) {
  const locked = !!(meta && (meta.resume_locked || meta.resume_cmd_source === 'manual' || meta.resume_cwd_source === 'manual'));
  if (locked) {
    return { kind: 'locked', label: '已锁定' };
  }
  const hasAuto = !!(meta && (meta.resume_cmd_source || meta.resume_cwd_source));
  if (hasAuto) {
    return { kind: 'auto', label: '自动识别' };
  }
  return { kind: 'default', label: '系统默认' };
}

function describeFineResumeSource(src) {
  const key = String(src || '').trim().toLowerCase();
  return RESUME_SOURCE_LABELS[key] || (key ? ('来源：' + key) : RESUME_SOURCE_LABELS['']);
}

function buildResumeSourceTooltip(meta) {
  const cmdSrc = describeFineResumeSource(meta && meta.resume_cmd_source);
  const cwdSrc = describeFineResumeSource(meta && meta.resume_cwd_source);
  return '命令来源：' + cmdSrc + ' · 目录来源：' + cwdSrc;
}

function renderResumeSourceBadgeHtml(kind, label, tooltip = '') {
  const cls = kind === 'locked' ? 'is-locked' : (kind === 'auto' ? 'is-auto' : 'is-default');
  let iconHtml = '';
  if (kind === 'locked') {
    iconHtml = '<svg class="resume-lock-svg" viewBox="0 0 16 16" width="12" height="12" aria-hidden="true">'
      + '<path fill="currentColor" d="M11.5 7H11V5a3 3 0 0 0-6 0v2h-.5A1.5 1.5 0 0 0 3 8.5v4A1.5 1.5 0 0 0 4.5 14h7a1.5 1.5 0 0 0 1.5-1.5v-4A1.5 1.5 0 0 0 11.5 7zM6.5 5a1.5 1.5 0 0 1 3 0v2h-3V5z"/>'
      + '</svg>';
  } else if (kind === 'auto') {
    iconHtml = '<span class="resume-auto-dot" aria-hidden="true"></span>';
  }
  return '<span class="resume-source-badge ' + cls + '" title="' + escapeHtml(tooltip || label) + '">'
    + iconHtml + '<span>' + escapeHtml(label) + '</span></span>';
}

function markResumeCwdMissing(dirPath) {
  const norm = normalizeComparableDir(dirPath);
  if (!norm) return;
  setBoundedMap(resumeCwdExistsCache, norm, { exists: false, failed: false, at: Date.now() }, MAX_RESUME_CWD_CACHE);
}

function isResumeCwdMissing(dirPath, meta = null) {
  if (meta && meta.resume_cwd_exists_known) {
    return !!meta.resume_cwd_missing;
  }
  const norm = normalizeComparableDir(dirPath);
  if (!norm) return false;
  const cached = resumeCwdExistsCache.get(norm);
  if (cached && !cached.failed && (Date.now() - cached.at) < RESUME_CWD_PROBE_TTL_MS) {
    return !cached.exists;
  }
  return false;
}

function probeResumeCwdExists(dirPath, meta = null) {
  if (!dirPath) return;
  if (meta && meta.resume_cwd_exists_known) return;
  const trimmed = String(dirPath || '').trim();
  const isAbs = /^[a-zA-Z]:[/\\]/.test(trimmed) || trimmed.startsWith('/');
  if (!isAbs) return;
  const norm = normalizeComparableDir(trimmed);
  if (!norm) return;
  const cached = resumeCwdExistsCache.get(norm);
  if (cached) {
    const ttl = cached.failed ? RESUME_CWD_PROBE_ERR_BACKOFF_MS : RESUME_CWD_PROBE_TTL_MS;
    if ((Date.now() - cached.at) < ttl) return;
  }
  if (resumeCwdProbeInFlight.has(norm)) return;
  resumeCwdProbeInFlight.add(norm);

  let queryPath = trimmed.replace(/[/\\]+$/, '');
  if (/^[a-zA-Z]:$/.test(queryPath)) queryPath += '\\';
  if (!queryPath) queryPath = '/';

  completeFsPath(queryPath, 'dir', 1)
    .then(resp => {
      if (!resp) return;
      const baseDir = String(resp.base_dir || '');
      const exists = sameNormalizedDir(baseDir, queryPath);
      setBoundedMap(resumeCwdExistsCache, norm, { exists, failed: false, at: Date.now() }, MAX_RESUME_CWD_CACHE);
      if (!barResume.classList.contains('hidden')) {
        renderResumeBar();
      }
    })
    .catch(() => {
      setBoundedMap(resumeCwdExistsCache, norm, { exists: true, failed: true, at: Date.now() }, MAX_RESUME_CWD_CACHE);
    })
    .finally(() => {
      resumeCwdProbeInFlight.delete(norm);
    });
}

function handleResumeResponseFeedback(resp, { fallbackCid = '', savedOrCleared = false, cleared = false } = {}) {
  if (!resp) return;
  const nextCid = resp.conversation_id || fallbackCid || '';
  syncResumeMetaFromSource(resp, { conversationId: nextCid, isSide: false, allowEmptyClear: cleared });
  if (resp.cwd_fallback) {
    if (resp.orig_cwd) markResumeCwdMissing(resp.orig_cwd);
    const origText = resp.orig_cwd ? ('（' + middleTruncatePath(resp.orig_cwd, 34) + '）') : '';
    const fbDir = resp.cwd ? ('：' + middleTruncatePath(resp.cwd, 34)) : '';
    showToast('原目录不存在' + origText + '，已回退默认目录' + fbDir, 3800);
    return;
  }
  if (resp.reused) {
    showToast(savedOrCleared ? '已更新恢复配置并切换到活跃会话' : '已切换到活跃会话');
    return;
  }
  showToast('正在恢复对话...');
}

function renderResumeBar() {
  const a = store.active;
  const cid = a.conversationId || '';
  const infoEl = barResume.querySelector('.mode-bar-text');
  if (!infoEl) return;

  barResume.classList.add('resume-bar');
  infoEl.classList.add('resume-bar-info');

  const isAStudio = isAStudioItem({ provider: a.provider, conversation_id: cid });
  if (isAStudio) {
    const sig = 'astudio|' + cid + '|' + (resumeNowSubmitting ? 1 : 0);
    if (barResume.dataset.renderSig === sig) return;
    barResume.dataset.renderSig = sig;
    btnResumeCustom.classList.add('hidden');
    btnResumeNow.disabled = resumeNowSubmitting;
    btnResumeNow.textContent = resumeNowSubmitting ? '恢复中…' : '一键恢复 (AStudio)';
    infoEl.innerHTML = '<div class="resume-bar-row-cmd">'
      + '<span class="resume-astudio-hint">当前为 AStudio 历史会话，点击一键恢复重新载入并继续对话</span>'
      + '</div>';
    return;
  }

  btnResumeCustom.classList.remove('hidden');
  const prov = normalizeResumeProvider(a.provider, cid);
  const meta = getResumeMetaForConversation(cid);
  const memCmd = meta.resume_cmd || '';
  const memArgs = meta.resume_args || '';
  const fb = findCompatibleFallbackLaunch(prov);
  const defaultCmd = defaultCmdForResumeProvider(prov);
  const displayCmd = memCmd || fb.command || defaultCmd;
  const displayArgs = memCmd ? memArgs : (fb.command ? fb.args : '');
  const fullCmdText = displayArgs ? (displayCmd + ' ' + displayArgs) : displayCmd;
  const displayCwd = meta.resume_cwd || a.cwd || '';

  const cwdMissing = isResumeCwdMissing(displayCwd, meta);
  const skipPerm = hasSkipPermissionsFlag(displayCmd, displayArgs);
  const badge = resolveResumeSourceBadge(meta);
  const badgeTip = buildResumeSourceTooltip(meta);
  const btnCmdLabel = memCmd || fb.command || '';
  const btnLabel = resumeNowSubmitting
    ? '恢复中…'
    : (btnCmdLabel ? ('一键恢复 (' + btnCmdLabel + ')') : '一键恢复');

  const sig = [
    cid, prov, badge.kind, badgeTip, fullCmdText,
    skipPerm ? 1 : 0, displayCwd, cwdMissing ? 1 : 0,
    btnLabel, resumeNowSubmitting ? 1 : 0
  ].join('|');
  if (barResume.dataset.renderSig === sig) return;
  barResume.dataset.renderSig = sig;
  probeResumeCwdExists(displayCwd, meta);

  btnResumeNow.disabled = resumeNowSubmitting;
  btnResumeNow.textContent = btnLabel;
  btnResumeCustom.disabled = resumeNowSubmitting;

  const dirSvg = '<svg class="resume-dir-svg" viewBox="0 0 16 16" width="13" height="13" aria-hidden="true">'
    + '<path fill="currentColor" d="M1.75 3A1.75 1.75 0 0 0 0 4.75v7.5C0 13.216.784 14 1.75 14h12.5A1.75 1.75 0 0 0 16 12.25v-6.5A1.75 1.75 0 0 0 14.25 4H7.5a.25.25 0 0 1-.2-.1l-.9-1.2C6.07 2.26 5.55 2 5 2H1.75z"/>'
    + '</svg>';

  const cmdRowHtml = '<div class="resume-bar-row-cmd">'
    + renderResumeSourceBadgeHtml(badge.kind, badge.label, badgeTip)
    + '<code class="resume-cmd-pill" title="' + escapeHtml(fullCmdText) + '">' + escapeHtml(fullCmdText) + '</code>'
    + (skipPerm
      ? '<span class="resume-warn-pill" title="启动参数包含跳过权限确认标志，恢复后工具审批可能自动放行">跳过权限模式</span>'
      : '')
    + '</div>';

  const cwdText = displayCwd ? middleTruncatePath(displayCwd, 48) : '默认工作目录';
  const cwdTitle = displayCwd || '服务端默认工作目录';
  const cwdRowHtml = '<div class="resume-bar-row-cwd">'
    + dirSvg
    + '<span class="resume-cwd-text' + (displayCwd ? '' : ' is-placeholder') + '" title="' + escapeHtml(cwdTitle) + '">'
    + escapeHtml(cwdText)
    + '</span>'
    + (cwdMissing
      ? '<span class="resume-warn-pill" title="原工作目录已不存在，一键恢复将自动回退到系统默认目录">目录不存在，将回退默认</span>'
      : '')
    + '</div>';

  infoEl.innerHTML = cmdRowHtml + cwdRowHtml;
}

function activeQuoteSessionKey() {
  const a = store.active;
  if (pureTermMode || a.rootConversationId) return '';
  if (a.conversationId) return 'cid:' + a.conversationId;
  if (a.boundPid > 0) return 'pid:' + a.boundPid;
  return '';
}

function getActivePendingQuote() {
  const key = activeQuoteSessionKey();
  return key ? (store.ui.pendingQuotes.get(key) || null) : null;
}

function setActivePendingQuote(quote) {
  const key = activeQuoteSessionKey();
  if (!key) return;
  if (!quote) {
    store.ui.pendingQuotes.delete(key);
  } else {
    setBoundedMap(store.ui.pendingQuotes, key, quote, MAX_PENDING_QUOTES);
  }
  renderQuotePreviewBar();
}

function clearActivePendingQuote() {
  const key = activeQuoteSessionKey();
  if (key) store.ui.pendingQuotes.delete(key);
  renderQuotePreviewBar();
}

function hideSelectionQuoteFab() {
  if (selectionQuoteTimer) {
    clearTimeout(selectionQuoteTimer);
    selectionQuoteTimer = null;
  }
  selectionQuoteDraft = null;
  if (selectionActionBar) {
    selectionActionBar.classList.add('hidden');
    selectionActionBar.classList.remove('below');
  }
}

function renderQuotePreviewBar() {
  if (!quotePreviewBar) return;
  const q = getActivePendingQuote();
  if (!q) {
    quotePreviewBar.classList.add('hidden');
    quotePreviewBar.innerHTML = '';
    return;
  }
  const roleLabel = (q.role === 'user' || q.role === '你')
    ? '你'
    : ((q.role && q.role !== 'assistant') ? q.role : 'AI 助手');
  const seqTag = q.seq > 0 ? (' #' + Number(q.seq)) : '';
  const excerptTag = q.isSelection ? '<span class="quote-excerpt-tag">节选</span>' : '';
  const previewText = String(q.text || '').replace(/\s+/g, ' ').trim();
  quotePreviewBar.classList.remove('hidden');
  quotePreviewBar.innerHTML = ''
    + '<button type="button" class="quote-preview-body" data-act="jump-pending-quote" title="' + (q.seq > 0 ? ('点击定位原消息 #' + Number(q.seq)) : '当前引用预览') + '">'
    + '<span class="quote-preview-head"><span>引用 ' + escapeHtml(roleLabel) + escapeHtml(seqTag) + '</span>' + excerptTag + '</span>'
    + '<span class="quote-preview-text">' + escapeHtml(previewText) + '</span>'
    + '</button>'
    + '<button type="button" class="quote-preview-close" data-act="clear-quote" title="取消引用 (Esc)" aria-label="取消引用">×</button>';
}

function isActiveComposerSession(reqOpenSeq) {
  return reqOpenSeq === openSessionSeq
    && store.active.boundPid > 0
    && !store.active.rootConversationId
    && !pureTermMode;
}

function insertPlainTextIntoComposer(text) {
  const s = String(text || '');
  if (!s) return;
  const start = Number.isFinite(composerInput.selectionStart) ? composerInput.selectionStart : composerInput.value.length;
  const end = Number.isFinite(composerInput.selectionEnd) ? composerInput.selectionEnd : start;
  const cur = composerInput.value;
  composerInput.value = cur.slice(0, start) + s + cur.slice(end);
  const caret = start + s.length;
  try { composerInput.setSelectionRange(caret, caret); } catch {}
  autoGrowComposer();
  updateComposerButtons();
  scheduleDraftSync();
  composerInput.focus();
}

function refillComposerFromSerializedMessage(serializedText) {
  const raw = String(serializedText || '');
  const meta = parseUserMessageMeta(raw);
  if (meta.quote) {
    setActivePendingQuote({
      seq: meta.quote.seq,
      role: meta.quote.role === '你' ? 'user' : 'assistant',
      text: meta.quote.text,
      isSelection: false
    });
  } else {
    clearActivePendingQuote();
  }
  if (meta.localPaths.length > 0) {
    clearPendingLocalPaths();
    addLocalPathEntries(meta.localPaths.map(lp => ({
      path: lp.path,
      name: lp.name,
      is_dir: !!lp.isDir,
      size: 0
    })));
  } else {
    clearPendingLocalPaths();
  }
  const imgPrefixLines = meta.images.map(p => '[附图路径: ' + p + ']');
  const textParts = [...imgPrefixLines];
  if (meta.cleanText) textParts.push(meta.cleanText);
  const hasAnyMeta = !!(meta.isVoice || meta.quote || meta.images.length || meta.localPaths.length);
  composerInput.value = textParts.length > 0 ? textParts.join('\n') : (hasAnyMeta ? '' : raw);
  autoGrowComposer();
  updateComposerButtons();
  scheduleDraftSync();
  composerInput.focus();
}

function startQuoteFromMessage(seq, overrideText = '', isSelection = false) {
  const a = store.active;
  if (a.rootConversationId) {
    showToast('只读子会话不支持发送回复');
    return;
  }
  if (a.boundPid <= 0) {
    showToast('请先恢复该历史对话后再引用回复');
    return;
  }
  const it = (a.items || []).find(x => x.seq === seq);
  if (!it) return;
  let srcText = overrideText;
  if (!srcText) {
    if (it.role === 'user') {
      const meta = parseUserMessageMeta(it.content || '');
      if (meta.cleanText) {
        srcText = meta.cleanText;
      } else {
        const fallbacks = [];
        for (const p of meta.images) {
          const base = String(p || '').replace(/^.*[/\\]/, '') || p;
          fallbacks.push('[图片] ' + base);
        }
        for (const lp of meta.localPaths) {
          fallbacks.push((lp.isDir ? '[本地目录] ' : '[本地路径] ') + (lp.name || lp.path));
        }
        srcText = fallbacks.join('\n');
      }
    } else {
      srcText = it.content || '';
    }
  }
  const excerpt = sanitizeQuoteExcerpt(srcText, !!isSelection);
  if (!excerpt) {
    showToast('该消息暂无可引用文本');
    return;
  }
  setActivePendingQuote({
    seq: Number(it.seq || 0),
    role: it.role === 'user' ? 'user' : 'assistant',
    text: excerpt,
    isSelection: !!isSelection
  });
  hideSelectionQuoteFab();
  composerInput.focus();
}

function renderAroundSeqBanner() {
  if (!aroundSeqBanner) return;
  const st = computeAroundSeqBannerState(store.active);
  if (!st.visible) {
    aroundSeqBanner.classList.add('hidden');
    aroundSeqBanner.innerHTML = '';
    return;
  }
  aroundSeqBanner.classList.remove('hidden');
  aroundSeqBanner.innerHTML = '<div class="around-seq-inner">'
    + '<span class="around-seq-text">' + escapeHtml(st.text) + '</span>'
    + '<button type="button" class="around-seq-btn" id="btnReturnLatestWindow">回到最新</button>'
    + '</div>';
  const backBtn = aroundSeqBanner.querySelector('#btnReturnLatestWindow');
  if (backBtn) {
    backBtn.onclick = () => returnToLatestWindow(backBtn);
  }
}

async function returnToLatestWindow(triggerBtn = null, { reconnectWs = true } = {}) {
  const a = store.active;
  if (!a.conversationId && !(a.boundPid > 0)) {
    a.windowMode = 'tail';
    a.anchorSeq = 0;
    a.hasMoreNewer = false;
    renderAroundSeqBanner();
    return;
  }
  const reqOpenSeq = openSessionSeq;
  const reqJumpId = ++jumpMessageReqGen;
  if (triggerBtn) triggerBtn.disabled = true;
  try {
    const snap = await fetchChat({
      conversationId: a.conversationId,
      pid: a.rootConversationId ? 0 : a.boundPid,
      limit: 25
    });
    if (reqOpenSeq !== openSessionSeq || reqJumpId !== jumpMessageReqGen) return;
    if (snap) {
      mergeChatFrame(store.active, { ...snap, type: 'snapshot', forceTailReset: true });
    } else {
      store.active.windowMode = 'tail';
      store.active.anchorSeq = 0;
      store.active.hasMoreNewer = false;
    }
    followBottom = true;
    renderAroundSeqBanner();
    renderMessages();
    if (reconnectWs) {
      chatSocket.connect({
        conversationId: store.active.conversationId,
        pid: store.active.rootConversationId ? 0 : store.active.boundPid,
        limit: 25
      });
    }
  } catch (err) {
    if (reqOpenSeq === openSessionSeq && reqJumpId === jumpMessageReqGen) {
      if (!reconnectWs) {
        // When auto-exiting history window for sending a new message, clear stale deep-history items
        // and reconnect WS so live tail snapshot repopulates without gaps or deep-history leftovers.
        store.active.windowMode = 'tail';
        store.active.anchorSeq = 0;
        store.active.hasMoreNewer = false;
        store.active.items = [];
        store.active.loadedOlder = false;
        store.active.hasMore = false;
        followBottom = true;
        renderAroundSeqBanner();
        renderMessages();
        chatSocket.connect({
          conversationId: store.active.conversationId,
          pid: store.active.rootConversationId ? 0 : store.active.boundPid,
          limit: 25
        });
      } else {
        showToast('返回最新消息失败：' + (err && err.message ? err.message : '请求失败'));
      }
    }
  } finally {
    if (triggerBtn && triggerBtn.isConnected) triggerBtn.disabled = false;
  }
}

async function jumpToMessageSeq(seq) {
  const targetSeq = Math.trunc(Number(seq || 0));
  if (targetSeq <= 0) return;
  const a = store.active;
  const reqOpenSeq = openSessionSeq;
  const reqJumpId = ++jumpMessageReqGen;
  const gen = activeSocketGen;

  const flashAndScroll = () => {
    a.highlightSeq = targetSeq;
    expandToolGroupContainingSeq(targetSeq);
    if (store.ui.expandedProtocols) {
      store.ui.expandedProtocols.add('proto_' + targetSeq);
    }
    if (store.ui.expandedRoundtableMsgs) {
      store.ui.expandedRoundtableMsgs.add('proto_' + targetSeq);
    }
    followBottom = false;
    renderAroundSeqBanner();
    renderMessages({ scrollToSeq: targetSeq });
    setTimeout(() => {
      if (reqOpenSeq === openSessionSeq && gen === activeSocketGen && !store.ui.inChatSearchOpen && store.active.highlightSeq === targetSeq) {
        store.active.highlightSeq = 0;
        renderMessages({ preserveScroll: true });
      }
    }, 1600);
  };

  if ((a.items || []).some(x => x.seq === targetSeq)) {
    flashAndScroll();
    return;
  }
  if (!a.conversationId) {
    showToast('无法定位原消息');
    return;
  }

  const maxKnownSeq = a.items.length > 0 ? Number(a.items[a.items.length - 1].seq || 0) : Number(a.totalCount || 0);
  const preferAroundSeq = (a.windowMode === 'around_seq')
    || (maxKnownSeq > 0 && (maxKnownSeq - targetSeq) > 260)
    || (Number(a.totalCount || 0) > 300 && (Number(a.totalCount || 0) - targetSeq) > 260);
  const pidArg = a.rootConversationId ? 0 : a.boundPid;

  try {
    let snap = null;
    if (preferAroundSeq) {
      snap = await fetchChat({
        conversationId: a.conversationId,
        pid: pidArg,
        aroundSeq: targetSeq,
        limit: 40
      });
    } else {
      snap = await fetchChat({
        conversationId: a.conversationId,
        pid: pidArg,
        includeSeq: targetSeq,
        limit: 40
      });
      if (reqOpenSeq !== openSessionSeq || reqJumpId !== jumpMessageReqGen) return;
      const hitInTail = snap && Array.isArray(snap.items) && snap.items.some(x => x.seq === targetSeq);
      if (!hitInTail) {
        snap = await fetchChat({
          conversationId: a.conversationId,
          pid: pidArg,
          aroundSeq: targetSeq,
          limit: 40
        });
      }
    }
    if (reqOpenSeq !== openSessionSeq || reqJumpId !== jumpMessageReqGen || !snap) return;

    if (snap.window_mode === 'around_seq') {
      mergeChatFrame(store.active, { ...snap, type: 'around_seq' });
    } else if (snap.window_mode === 'tail' || store.active.windowMode === 'around_seq') {
      mergeChatFrame(store.active, { ...snap, type: 'snapshot', forceTailReset: true });
    } else {
      mergeChatFrame(store.active, { ...snap, type: 'page' });
      store.active.loadedOlder = true;
    }
    renderAroundSeqBanner();
    if ((store.active.items || []).some(x => x.seq === targetSeq)) {
      flashAndScroll();
    } else {
      showToast('原消息 #' + targetSeq + ' 未找到或已被清理');
    }
  } catch (err) {
    if (reqOpenSeq === openSessionSeq && reqJumpId === jumpMessageReqGen) {
      showToast('定位原消息失败：' + (err && err.message ? err.message : '请求失败'));
    }
  }
}

async function jumpToQuotedSeq(seq) {
  return jumpToMessageSeq(seq);
}

function computeActiveReviewBannerState() {
  const a = store.active;
  const inRoundtable = Boolean(store.activeRoundtable && store.activeRoundtable.roundtable_id);
  const hasSession = Boolean(a.conversationId || a.boundPid > 0);
  if (inRoundtable || !hasSession) {
    return { canDismissActive: false, model: null };
  }
  const isSide = Boolean(a.rootConversationId);
  const wsDisconnected = a.wsStatus === 'closed' || a.wsStatus === 'error';
  const isOnline = a.boundPid > 0;
  const reason = String(a.stateReason || '').trim();
  const hasLiveAuth = Boolean(a.pendingAuthPrompt && a.pendingAuthPrompt.prompt_id && !isAuthPromptExpired(a.pendingAuthPrompt));
  const hasRawQuestion = Boolean(a.pendingQuestion && Array.isArray(a.pendingQuestion.questions) && a.pendingQuestion.questions.length > 0);
  const hasLiveQuestion = Boolean(hasRawQuestion && isOnline && !isSide);
  const canDismissActive = !wsDisconnected && !isSide && isOnline
    && a.runState === 'needs_review'
    && !hasLiveAuth
    && !isHardBlockStateReason(reason);
  const model = getReviewBannerModel({
    runState: a.runState,
    reviewKind: a.reviewKind,
    stateReason: reason,
    hasPendingAuth: Boolean(hasLiveAuth || a.hasPendingAuth),
    hasPendingQuestion: hasRawQuestion,
    hasVisibleAuthCard: Boolean(hasLiveAuth && !isSide),
    hasVisibleQuestionCard: hasLiveQuestion,
    isSide,
    isOnline,
    isAStudio: isActiveAStudioSession(),
    canDismiss: canDismissActive,
    wsDisconnected
  });
  return { canDismissActive, model };
}

function renderReviewBanner() {
  const { canDismissActive, model } = computeActiveReviewBannerState();
  if (chatReviewBanner) {
    const html = renderChatReviewBannerHtml(model);
    if (!html) {
      chatReviewBanner.classList.add('hidden');
      chatReviewBanner.innerHTML = '';
      chatReviewBanner.dataset.reviewKind = '';
    } else {
      chatReviewBanner.classList.remove('hidden');
      chatReviewBanner.dataset.reviewKind = model.kind || '';
      if (chatReviewBanner.innerHTML !== html) {
        chatReviewBanner.innerHTML = html;
      }
    }
  }
  if (btnChatDismissState) {
    const bannerHasDismiss = Boolean(model && model.showDismiss);
    if (chatReviewBanner) {
      btnChatDismissState.classList.toggle('hidden', !canDismissActive || bannerHasDismiss);
    } else {
      btnChatDismissState.classList.toggle('hidden', !canDismissActive);
    }
  }
  return model;
}

function pulseReviewElement(el) {
  if (!el || !el.classList) return;
  el.classList.remove('is-review-pulse');
  void el.offsetWidth;
  el.classList.add('is-review-pulse');
  setTimeout(() => {
    if (el && el.classList) el.classList.remove('is-review-pulse');
  }, 1500);
}

function isMessageElementVisibleInViewport(el) {
  if (!el || !chatMessages) return false;
  return isElementRectVisibleInViewport(
    el.getBoundingClientRect(),
    chatMessages.getBoundingClientRect()
  );
}

function locateReviewMessageSeq(targetSeq, userInitiated, bannerInnerEl) {
  const seq = Math.trunc(Number(targetSeq || 0));
  if (seq > 0) {
    const existingEl = chatMessages
      ? (chatMessages.querySelector('.tool-entry[data-seq="' + seq + '"]')
        || chatMessages.querySelector('.msg-row[data-seq="' + seq + '"]'))
      : null;
    if (existingEl && isMessageElementVisibleInViewport(existingEl)) {
      pulseReviewElement(existingEl);
      return;
    }
    jumpToMessageSeq(seq);
    return;
  }
  if (bannerInnerEl) {
    pulseReviewElement(bannerInnerEl);
  }
  if (userInitiated) {
    showToast('请查看上方待处理引导条或最新回复');
  }
}

function focusPendingReviewTarget(userInitiated = false) {
  const a = store.active;
  if (store.activeRoundtable && store.activeRoundtable.roundtable_id) return;
  if (a.rootConversationId) return;
  if (a.wsStatus === 'closed' || a.wsStatus === 'error') return;
  if (a.runState !== 'needs_review') return;
  if (!userInitiated && (a.highlightSeq > 0 || a.pendingSearchQuery || store.ui.inChatSearchOpen)) {
    return;
  }
  const hasLiveAuth = Boolean(a.pendingAuthPrompt && a.pendingAuthPrompt.prompt_id && !isAuthPromptExpired(a.pendingAuthPrompt));
  const hasRawQuestion = Boolean(a.pendingQuestion && Array.isArray(a.pendingQuestion.questions) && a.pendingQuestion.questions.length > 0);
  const kind = deriveReviewKind(a.runState, a.reviewKind, a.stateReason, Boolean(hasLiveAuth || a.hasPendingAuth), hasRawQuestion);
  if (!kind) return;

  const reviewKey = (a.conversationId || ('pid:' + a.boundPid))
    + '|' + Number(a.stateSeq || 0)
    + '|' + kind
    + '|' + Number(a.reviewTargetSeq || 0);
  if (!userInitiated && a.autoFocusedReviewKey === reviewKey) return;
  a.autoFocusedReviewKey = reviewKey;

  const authCardEl = authPromptSlot ? authPromptSlot.querySelector('.pending-card') : null;
  const qCardEl = questionSlot ? questionSlot.querySelector('.pending-card') : null;
  const bannerInnerEl = (chatReviewBanner && !chatReviewBanner.classList.contains('hidden'))
    ? (chatReviewBanner.querySelector('.chat-review-banner-inner') || chatReviewBanner)
    : null;

  if (kind === 'auth_prompt') {
    if (authCardEl) {
      authCardEl.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
      pulseReviewElement(authCardEl);
    } else if (bannerInnerEl) {
      pulseReviewElement(bannerInnerEl);
    } else if (userInitiated) {
      showToast('终端正在等待身份或目录确认');
    }
    return;
  }

  if (kind === 'question') {
    if (qCardEl) {
      qCardEl.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
      pulseReviewElement(qCardEl);
      return;
    }
    const targetSeq = resolveReviewTargetSeq(a.items, kind, a.reviewTargetSeq);
    locateReviewMessageSeq(targetSeq, userInitiated, bannerInnerEl);
    return;
  }

  if (kind === 'permission_hook') {
    if (bannerInnerEl) {
      pulseReviewElement(bannerInnerEl);
    }
    if (userInitiated) {
      if (a.boundPid > 0 && !isActiveAStudioSession()) {
        showToast('终端正在等待权限审批，请点击「打开终端」处理');
      } else {
        showToast('当前会话正在等待权限审批');
      }
    }
    return;
  }

  if (kind === 'plan_review' || kind === 'decision_text') {
    const targetSeq = resolveReviewTargetSeq(a.items, kind, a.reviewTargetSeq);
    locateReviewMessageSeq(targetSeq, userInitiated, bannerInnerEl);
  }
}

function renderQueueTray() {
  const html = renderQueueTrayHtml(store);
  if (!html) {
    queueTray.classList.add('hidden');
    queueTray.innerHTML = '';
  } else {
    queueTray.classList.remove('hidden');
    queueTray.innerHTML = html;
  }
}

function renderAttachStrip() {
  const imgs = store.ui.pendingImages;
  const localPaths = store.ui.pendingLocalPaths;
  if (!imgs.length && !localPaths.length) {
    attachStrip.classList.add('hidden');
    attachStrip.innerHTML = '';
    return;
  }
  attachStrip.classList.remove('hidden');
  const imgHtml = imgs.map(img =>
    '<div class="attach-thumb" data-preview-img="' + escapeHtml(img.id) + '" role="button" tabindex="0" title="点击预览图片">'
    + '<img src="' + escapeHtml(img.objectUrl) + '" alt="' + escapeHtml((img.file && img.file.name) || '待上传图片') + '">'
    + '<button type="button" class="attach-remove" data-remove-img="' + escapeHtml(img.id) + '" title="移除">×</button>'
    + '</div>'
  ).join('');
  const pathHtml = localPaths.map(lp => {
    const isImg = !lp.is_dir && isImageFilePath(lp.path);
    const icon = lp.is_dir ? UI_SVG_FOLDER : (isImg ? UI_SVG_IMAGE : UI_SVG_FILE);
    const sub = lp.is_dir ? '本机目录' : (lp.size > 0 ? formatFileSize(lp.size) : '本机文件');
    return '<div class="attach-local-chip' + (isImg ? ' clickable' : '') + '"'
      + (isImg ? (' data-preview-local-img="' + escapeHtml(lp.path) + '" role="button" tabindex="0"') : '')
      + ' title="' + escapeHtml((isImg ? '点击预览图片 · ' : '') + lp.path) + '">'
      + '<span class="attach-local-chip-icon" aria-hidden="true">' + icon + '</span>'
      + '<span class="attach-local-chip-meta">'
      + '<span class="attach-local-chip-name">' + escapeHtml(lp.name || lp.path) + '</span>'
      + '<span class="attach-local-chip-path">' + escapeHtml(sub + ' · ' + lp.path) + '</span>'
      + '</span>'
      + '<button type="button" class="attach-local-remove" data-remove-local-path="' + escapeHtml(lp.id) + '" title="移除路径">×</button>'
      + '</div>';
  }).join('');
  attachStrip.innerHTML = imgHtml + pathHtml;
}

function getActiveMainRunState(a = store.active) {
  if (!a) return 'idle';
  return a.mainRunState || a.runState || 'idle';
}

function updateComposerButtons() {
  const hasContent = composerInput.value.trim().length > 0
    || store.ui.pendingImages.length > 0
    || store.ui.pendingLocalPaths.length > 0;
  const isRunning = getActiveMainRunState(store.active) === 'running';
  const bgActive = !isRunning && (store.active.runState === 'running' || store.active.runState === 'waiting' || store.active.runningSubagentsCount > 0 || store.active.waitingTimers > 0);
  const busy = store.ui.uploadingImages;
  const dictating = !!(typeof voiceDictationCtrl !== 'undefined' && voiceDictationCtrl && voiceDictationCtrl.isActive());

  if (!isRunning || !hasContent) {
    composerRunSendMode = 'queue';
  }
  const runModeState = computeComposerRunModeState({
    isRunning,
    hasContent,
    busy,
    dictating,
    mode: composerRunSendMode
  });

  if (composerRunModeBar) {
    const barHtml = renderComposerRunModeBarHtml(runModeState);
    composerRunModeBar.classList.toggle('hidden', !barHtml);
    if (composerRunModeBar.innerHTML !== barHtml) {
      composerRunModeBar.innerHTML = barHtml;
    }
  }

  const baseShortcutHint = store.prefs.sendMode === 'ctrl_enter' ? 'Ctrl+Enter 发送 · Enter 换行' : 'Enter 发送 · Shift+Enter 换行';
  composerHint.textContent = busy
    ? '正在上传图片...'
    : (dictating
      ? '语音听写进行中，完成后可发送'
      : (bgActive ? ('后台运行中 · 可直接发送 · ' + baseShortcutHint) : baseShortcutHint));

  if (typeof syncVoiceToolbarUi === 'function') syncVoiceToolbarUi();

  if (busy || dictating) {
    btnSendAction.className = 'send-btn disabled';
    btnSendAction.disabled = true;
    btnSendAction.title = dictating ? '语音听写进行中，完成后可发送' : '正在上传图片...';
    btnSendAction.setAttribute('aria-label', btnSendAction.title);
    btnSendAction.innerHTML = '<svg viewBox="0 0 24 24"><path d="M4 12l1.41 1.41L11 7.83V20h2V7.83l5.58 5.59L20 12l-8-8-8 8z"/></svg>';
    return;
  }

  if (isRunning && !hasContent) {
    btnSendAction.className = 'send-btn stop';
    btnSendAction.disabled = false;
    btnSendAction.title = '停止当前执行 (Ctrl+C)';
    btnSendAction.setAttribute('aria-label', '停止当前执行');
    btnSendAction.innerHTML = '<svg viewBox="0 0 24 24"><rect x="6" y="6" width="12" height="12" rx="2"/></svg>';
    return;
  }

  if (isRunning && hasContent) {
    if (runModeState.mode === 'steer') {
      btnSendAction.className = 'send-btn mode-pill mode-steer';
      btnSendAction.disabled = false;
      btnSendAction.title = '立即插话引导当前轮次 (Alt+M)';
      btnSendAction.setAttribute('aria-label', '立即插话引导当前轮次');
      btnSendAction.innerHTML = VOICE_SVG_BOLT + '<span>引导</span>';
    } else {
      btnSendAction.className = 'send-btn mode-pill mode-queue';
      btnSendAction.disabled = false;
      btnSendAction.title = '加入待发送队列（运行完成后自动发送）';
      btnSendAction.setAttribute('aria-label', '加入待发送队列');
      btnSendAction.innerHTML = '<span>排队</span>';
    }
    return;
  }

  btnSendAction.innerHTML = '<svg viewBox="0 0 24 24"><path d="M4 12l1.41 1.41L11 7.83V20h2V7.83l5.58 5.59L20 12l-8-8-8 8z"/></svg>';
  if (hasContent) {
    btnSendAction.className = 'send-btn';
    btnSendAction.disabled = false;
    btnSendAction.title = '发送消息';
    btnSendAction.setAttribute('aria-label', '发送消息');
  } else {
    btnSendAction.className = 'send-btn disabled';
    btnSendAction.disabled = true;
    btnSendAction.title = '输入内容后发送';
    btnSendAction.setAttribute('aria-label', '输入内容后发送');
  }
}

function autoGrowComposer() {
  composerInput.style.height = 'auto';
  composerInput.style.height = Math.min(180, Math.max(24, composerInput.scrollHeight)) + 'px';
}

// Draft sync
function cancelPendingDraftSync() {
  if (draftSyncTimer) {
    clearTimeout(draftSyncTimer);
    draftSyncTimer = null;
  }
  if (draftAbortCtrl) {
    try { draftAbortCtrl.abort(); } catch {}
    draftAbortCtrl = null;
  }
  draftSyncSeq++;
  localDraftDirty = false;
}

function clearCachedSessionDraft(cid, pid, serverTs = 0) {
  for (const t of store.tabs) {
    if ((cid && t.conversation_id === cid) || (pid > 0 && t.wt_pid === pid)) {
      t.draft_text = '';
      if (serverTs > Number(t.draft_updated_at || 0)) t.draft_updated_at = serverTs;
    }
  }
  for (const c of store.conversations) {
    if (cid && c.conversation_id === cid) {
      c.draft_text = '';
      if (serverTs > Number(c.draft_updated_at || 0)) c.draft_updated_at = serverTs;
    }
  }
}

function clearDraftLocallyAndRemote(sentRawText = '') {
  const a = store.active;
  const cid = a.conversationId;
  const pid = a.boundPid;
  cancelPendingDraftSync();
  const clearSeq = draftSyncSeq;
  suppressDraftSync = true;
  composerInput.value = '';
  autoGrowComposer();
  suppressDraftSync = false;
  a.draftText = '';
  draftPendingClear = true;
  lastClearedDraftNorm = normalizePromptText(sentRawText);
  lastClearedDraftAt = Date.now();
  clearCachedSessionDraft(cid, pid, 0);
  if (typeof dismissVoiceUndoState === 'function') {
    dismissVoiceUndoState();
  }
  if (typeof clearPolishPostDictatePulse === 'function') {
    clearPolishPostDictatePulse();
  }
  updateComposerButtons();

  if (pid <= 0 && !cid) {
    draftPendingClear = false;
    return;
  }
  deleteDraft({ pid, conversationId: cid }).then(resp => {
    if (clearSeq !== draftSyncSeq) return;
    const serverTs = Number((resp && resp.draft_updated_at) || 0);
    clearCachedSessionDraft(cid, pid, serverTs);
    if (store.active.boundPid === pid && store.active.conversationId === cid) {
      store.active.draftText = '';
      if (serverTs > (store.active.draftUpdatedAt || 0)) {
        store.active.draftUpdatedAt = serverTs;
      }
    }
  }).catch(() => {}).finally(() => {
    if (clearSeq === draftSyncSeq) {
      draftPendingClear = false;
    }
  });
}

function scheduleDraftSync() {
  if (suppressDraftSync) return;
  const a = store.active;
  if (a.boundPid <= 0 || a.rootConversationId) return;
  if (draftSyncTimer) clearTimeout(draftSyncTimer);
  if (draftAbortCtrl) {
    try { draftAbortCtrl.abort(); } catch {}
    draftAbortCtrl = null;
  }
  draftPendingClear = false;
  localDraftDirty = true;
  const seq = ++draftSyncSeq;
  const text = composerInput.value;
  if (text) lastClearedDraftNorm = '';
  const cid = a.conversationId;
  const pid = a.boundPid;
  draftSyncTimer = setTimeout(() => {
    draftSyncTimer = null;
    if (seq !== draftSyncSeq) return;
    const ac = new AbortController();
    draftAbortCtrl = ac;
    const req = !text
      ? deleteDraft({ pid, conversationId: cid, signal: ac.signal })
      : saveDraft({ pid, conversationId: cid, text, signal: ac.signal });
    req.then(resp => {
      if (draftAbortCtrl === ac) draftAbortCtrl = null;
      if (seq !== draftSyncSeq) return;
      localDraftDirty = false;
      if (store.active.boundPid === pid && store.active.conversationId === cid) {
        store.active.draftText = text;
        if (resp && Number(resp.draft_updated_at || 0) > (store.active.draftUpdatedAt || 0)) {
          store.active.draftUpdatedAt = Number(resp.draft_updated_at);
        }
      }
    }).catch(() => {
      if (draftAbortCtrl === ac) draftAbortCtrl = null;
      if (seq === draftSyncSeq) localDraftDirty = false;
    });
  }, 400);
}

// Bounded tracker for in-flight WS sendPrompt requests with 10s HTTP fallback (paired with server client_msg_id dedup).
const MAX_PENDING_WS_SENDS = 64;
const WS_SEND_FALLBACK_TIMEOUT_MS = 10000;
const pendingWsSends = new Map(); // localId -> { timer, gen, pid, conversationId, finalText, mode, opt }

function clearPendingWsSend(localId) {
  const rec = pendingWsSends.get(localId);
  if (!rec) return null;
  if (rec.timer) clearTimeout(rec.timer);
  pendingWsSends.delete(localId);
  return rec;
}

function clearAllPendingWsSends({ fallbackToHttp = false, matchGen = -1 } = {}) {
  const entries = Array.from(pendingWsSends.entries());
  for (const [id, rec] of entries) {
    if (rec.timer) clearTimeout(rec.timer);
    pendingWsSends.delete(id);
    if (fallbackToHttp && (matchGen < 0 || rec.gen === matchGen) && rec.gen === activeSocketGen) {
      const still = store.active.optimistic.find(x => x.localId === id && x.status === 'sending');
      if (still) {
        sendPromptViaHttpFallback(still, rec.gen, rec.pid, rec.conversationId, rec.finalText, rec.mode);
      }
    }
  }
}

function handlePromptSendFailure(localId, errMsg = '发送失败') {
  clearPendingWsSend(localId);
  const msg = String(errMsg || '发送失败').trim();
  const hitIdx = localId ? store.active.optimistic.findIndex(x => x.localId === localId) : -1;
  if (hitIdx >= 0) {
    const failedOpt = store.active.optimistic[hitIdx];
    if (failedOpt.status !== 'sending') return;
    if (!composerInput.value.trim() && failedOpt.text) {
      store.active.optimistic.splice(hitIdx, 1);
      refillComposerFromSerializedMessage(failedOpt.text);
      autoGrowComposer();
      updateComposerButtons();
      scheduleDraftSync();
    } else {
      failedOpt.status = 'failed';
      failedOpt.error = msg;
    }
    renderMessages({ preserveScroll: !followBottom });
  }
  showToast('发送失败：' + msg);
}

// WebSocket instance
const chatSocket = new ChatSocket({
  onGen(gen) {
    clearAllPendingWsSends();
    activeSocketGen = gen;
  },
  onStatus(st, gen) {
    if (gen !== activeSocketGen) return;
    store.active.wsStatus = st;
    if (st === 'closed' || st === 'error') {
      clearAllPendingWsSends({ fallbackToHttp: true, matchGen: gen });
    }
    renderChatHeader();
  },
  onFrame(frame, gen) {
    if (gen !== activeSocketGen) return;
    if (frame && frame.type === 'roundtable_updated') {
      handleRoundtableUpdatedEvent(frame);
      return;
    }
    // Handle WS client_msg_id send_ack / send_error frames before full frame merge.
    if (frame && frame.type === 'send_ack') {
      const mid = String(frame.client_msg_id || '').trim();
      if (mid) {
        clearPendingWsSend(mid);
        const hit = store.active.optimistic.find(x => x.localId === mid);
        if (hit && hit.status === 'sending') {
          hit.status = 'sent';
          hit.sentAt = Date.now();
          reconcileOptimisticPrompts(store.active, {
            runState: getActiveMainRunState(store.active),
            nowMs: hit.sentAt,
            allowTimeout: false
          });
          if (store.active.optimistic.some(x => x.status === 'sent')) {
            scheduleOptimisticReconcile(gen);
          } else {
            cancelOptimisticReconcile();
          }
          renderMessages({ preserveScroll: !followBottom });
        }
      }
      return;
    }
    if (frame && frame.type === 'send_error') {
      const mid = String(frame.client_msg_id || '').trim();
      const errMsg = String(frame.error || frame.message || '消息发送失败').trim();
      handlePromptSendFailure(mid, errMsg);
      return;
    }
    if (frame && !store.active.rootConversationId && (frame.type === 'draft_updated' || frame.draft_undo_available !== undefined || frame.undo_available !== undefined)) {
      const undoFlag = frame.draft_undo_available !== undefined ? frame.draft_undo_available : frame.undo_available;
      if (undoFlag !== undefined) {
        voiceUndoManager.markServerUndo(getActiveVoiceSessionKey(), Boolean(undoFlag));
        renderVoiceUndoBar();
      }
      if (frame.type === 'draft_updated' && typeof frame.draft_text === 'string') {
        const isEditingLocally = localDraftDirty || !!draftSyncTimer;
        if (!isEditingLocally && composerInput.value !== frame.draft_text) {
          suppressDraftSync = true;
          composerInput.value = frame.draft_text;
          store.active.draftText = frame.draft_text;
          autoGrowComposer();
          updateComposerButtons();
          suppressDraftSync = false;
        }
        return;
      }
    }
    const prevCid = store.active.conversationId || '';
    const prevPid = Number(store.active.boundPid || 0);
    const prevDraftText = store.active.draftText || '';
    const prevDraftUpdatedAt = Number(store.active.draftUpdatedAt || 0);
    const res = mergeChatFrame(store.active, frame);
    const isSide = !!store.active.rootConversationId;
    if (res.cleared || res.convSwitched) {
      store.active.resumeMeta = null;
    }
    syncResumeMetaFromSource(frame, {
      conversationId: store.active.conversationId,
      isSide,
      allowEmptyClear: frame.type === 'snapshot' || frame.type === 'tail'
    });

    // Sync active main session's real-time 5-state, active timers, active tasks, role, alias & roundtable membership back into store.tabs
    // so sidebar badges, top attention bar, and browser tab title update immediately without waiting for poll.
    if (!isSide && (
      frame.run_state !== undefined ||
      frame.role !== undefined ||
      frame.alias !== undefined ||
      Array.isArray(frame.active_timers) ||
      Array.isArray(frame.active_tasks) ||
      frame.in_roundtable !== undefined ||
      frame.active_roundtable_id !== undefined
    )) {
      const targetCid = store.active.conversationId || '';
      const targetPid = Number(store.active.boundPid || 0);
      let tabUpdated = false;
      for (const t of store.tabs) {
        if ((targetCid && t.conversation_id === targetCid) || (targetPid > 0 && Number(t.wt_pid || 0) === targetPid)) {
          if (frame.run_state !== undefined) {
            const nextSt = store.active.runState || 'idle';
            const nextRs = store.active.stateReason || '';
            const nextSq = Number(store.active.stateSeq || 0);
            const nextRk = store.active.reviewKind || '';
            const nextRts = Number(store.active.reviewTargetSeq || 0);
            if (
              t.run_state !== nextSt ||
              (t.state_reason || '') !== nextRs ||
              Number(t.state_seq || 0) !== nextSq ||
              (t.review_kind || '') !== nextRk ||
              Number(t.review_target_seq || 0) !== nextRts
            ) {
              t.run_state = nextSt;
              t.state_reason = nextRs;
              t.state_seq = nextSq;
              t.review_kind = nextRk;
              t.review_target_seq = nextRts;
              tabUpdated = true;
            }
          }
          if (frame.role !== undefined) {
            const nextRole = store.active.role || null;
            if (roleSummarySig(t.role) !== roleSummarySig(nextRole)) {
              t.role = nextRole;
              tabUpdated = true;
            }
          }
          if (frame.alias !== undefined) {
            const nextAlias = String(store.active.alias || '').trim();
            if (String(t.alias || '').trim() !== nextAlias) {
              t.alias = nextAlias;
              tabUpdated = true;
            }
          }
          if (Array.isArray(frame.active_timers)) {
            const nextTimers = store.active.activeTimers || [];
            if (timersSignature(t.active_timers) !== timersSignature(nextTimers)) {
              t.active_timers = nextTimers;
              tabUpdated = true;
            }
          }
          if (Array.isArray(frame.active_tasks)) {
            const nextTasks = store.active.activeTasks || [];
            if (tasksSignature(t.active_tasks) !== tasksSignature(nextTasks)) {
              t.active_tasks = nextTasks;
              tabUpdated = true;
            }
          }
          if (frame.in_roundtable !== undefined || frame.active_roundtable_id !== undefined) {
            const nextInRt = frame.in_roundtable === false ? false : Boolean(store.active.inRoundtable);
            const nextRtId = nextInRt ? String(store.active.activeRoundtableId || '') : '';
            const nextRtCount = nextInRt ? Math.max(0, Math.trunc(Number(store.active.activeRoundtableCount || 0))) : 0;
            const nextRtTopic = nextInRt ? String(store.active.roundtableTopic || '') : '';
            const nextRtRound = nextInRt ? Math.max(0, Math.trunc(Number(store.active.roundtableRound || 0))) : 0;
            const nextRtMaxRounds = nextInRt ? Math.max(0, Math.trunc(Number(store.active.roundtableMaxRounds || 0))) : 0;
            const nextRtPhase = nextInRt ? String(store.active.roundtablePhase || '') : '';
            const nextRtSeatState = nextInRt ? String(store.active.roundtableSeatState || '') : '';
            if (
              Boolean(t.in_roundtable) !== nextInRt ||
              String(t.active_roundtable_id || '') !== nextRtId ||
              Math.max(0, Math.trunc(Number(t.active_roundtable_count || 0))) !== nextRtCount ||
              String(t.roundtable_topic || '') !== nextRtTopic ||
              Math.max(0, Math.trunc(Number(t.roundtable_round || 0))) !== nextRtRound ||
              Math.max(0, Math.trunc(Number(t.roundtable_max_rounds || 0))) !== nextRtMaxRounds ||
              String(t.roundtable_phase || '') !== nextRtPhase ||
              String(t.roundtable_seat_state || '') !== nextRtSeatState
            ) {
              t.in_roundtable = nextInRt;
              t.active_roundtable_id = nextRtId;
              t.active_roundtable_count = nextRtCount;
              t.roundtable_topic = nextRtTopic;
              t.roundtable_round = nextRtRound;
              t.roundtable_max_rounds = nextRtMaxRounds;
              t.roundtable_phase = nextRtPhase;
              t.roundtable_seat_state = nextRtSeatState;
              tabUpdated = true;
            }
          }
          break;
        }
      }
      if ((frame.role !== undefined || frame.alias !== undefined) && targetCid) {
        for (const c of store.conversations) {
          if (c.conversation_id === targetCid) {
            if (frame.role !== undefined && roleSummarySig(c.role) !== roleSummarySig(store.active.role)) {
              c.role = store.active.role || null;
              tabUpdated = true;
            }
            if (frame.alias !== undefined) {
              const nextAlias = String(store.active.alias || '').trim();
              if (String(c.alias || '').trim() !== nextAlias) {
                c.alias = nextAlias;
                tabUpdated = true;
              }
            }
            break;
          }
        }
      }
      if (Array.isArray(frame.active_timers)) {
        maybeCloseStaleTimerPopover(targetCid, targetPid, store.active.activeTimers || []);
      }
      if (Array.isArray(frame.active_tasks)) {
        maybeCloseStaleTaskPopover(targetCid, targetPid, store.active.activeTasks || []);
      }
      if (tabUpdated) {
        renderSidebar();
        refreshOpenAtSuggestIfNeeded();
      }
    }

    if (res.promoted && !isSide && prevPid > 0 && store.active.conversationId) {
      const oldPidKey = 'pid:' + prevPid;
      const newCidKey = 'cid:' + store.active.conversationId;
      if (store.ui.pendingQuotes.has(oldPidKey) && !store.ui.pendingQuotes.has(newCidKey)) {
        const migrated = store.ui.pendingQuotes.get(oldPidKey);
        store.ui.pendingQuotes.delete(oldPidKey);
        setBoundedMap(store.ui.pendingQuotes, newCidKey, migrated, MAX_PENDING_QUOTES);
      }
      migratePendingAttachmentKey(oldPidKey, newCidKey);
      migrateBtwCacheKey(prevPid, store.active.conversationId);
    }

    if (res.cleared || res.convSwitched) {
      clearAllPendingWsSends();
      const prevVoiceKey = prevCid ? ('cid:' + prevCid) : (prevPid > 0 ? ('pid:' + prevPid) : '');
      if (prevVoiceKey) {
        dismissVoiceUndoState(prevVoiceKey);
      }
      cleanupVoiceTransientOnSessionChange({ clearUndo: true });
      closeBtwDrawer();
      resetFloatingNavTransientState();
      store.ui.expandedThinkings.clear();
      if (store.ui.expandedProtocols) store.ui.expandedProtocols.clear();
      if (store.ui.expandedRoundtableMsgs) store.ui.expandedRoundtableMsgs.clear();
      store.ui.expandedTools.clear();
      store.ui.expandedToolFullOutput.clear();
      store.ui.planStepsCollapsed = false;
      hideSelectionQuoteFab();
      if (res.cleared) {
        if (!isSide) openSessionSeq++;
        store.active.snapshotCacheInvalidated = false;
        if (prevCid) {
          deleteChatSnapshotCache(store, prevCid);
          store.ui.pendingQuotes.delete('cid:' + prevCid);
          deletePendingAttachmentKey('cid:' + prevCid);
        }
        if (prevPid > 0) {
          store.ui.pendingQuotes.delete('pid:' + prevPid);
          deletePendingAttachmentKey('pid:' + prevPid);
          btwSessionCache.delete('pid:' + prevPid);
        }
        if (store.active.boundPid > 0) {
          store.ui.pendingQuotes.delete('pid:' + store.active.boundPid);
          deletePendingAttachmentKey('pid:' + store.active.boundPid);
          btwSessionCache.delete('pid:' + store.active.boundPid);
        }
        clearPendingImages({ skipSidebar: true });
        clearPendingLocalPaths({ skipSidebar: true });
        renderSidebar();
      } else if (res.convSwitched && !isSide) {
        openSessionSeq++;
        store.active.snapshotCacheInvalidated = false;
        const prevAttKey = prevCid ? ('cid:' + prevCid) : (prevPid > 0 ? ('pid:' + prevPid) : '');
        stashActivePendingAttachments(prevAttKey);
        restoreActivePendingAttachments();
        renderSidebar();
      }
    }

    if (res.promoted || res.cleared || res.pidChanged || res.convSwitched) {
      chatSocket.updateTarget({
        conversationId: store.active.conversationId,
        pid: isSide ? 0 : store.active.boundPid
      });
      if (!isSide) {
        syncUrl(store.active.conversationId, store.active.boundPid);
      }
      if (res.pidChanged && !isSide && workbenchOpen && workbenchTab === 'term') {
        inlineTerm.attach(activeTerminalPid());
      }
      if (workbenchOpen && workbenchTab === 'monitor') {
        monitorPanel.resetForSessionChange();
      }
      sessionFilesPanel.resetForSessionChange();
      renderAroundSeqBanner();
      if (res.promoted && !isSide && composerInput.value) {
        scheduleDraftSync();
      }
      refreshConversationsList(false, { tabsOnly: false });
    }

    // Apply cross-device draft sync on both snapshot & tail frames when server draft_updated_at is strictly newer
    if (!isSide && frame.draft_text !== undefined) {
      const nextDraft = frame.draft_text || '';
      const incomingAt = Number(frame.draft_updated_at || 0);
      const isEditingLocally = localDraftDirty || !!draftSyncTimer || (document.activeElement === composerInput && composerInput.value !== prevDraftText);
      const isStaleJustSentEcho = !!nextDraft && (
        draftPendingClear ||
        (!!lastClearedDraftNorm && (Date.now() - lastClearedDraftAt < 6000) && normalizePromptText(nextDraft) === lastClearedDraftNorm)
      );
      const isStrictlyNewer = incomingAt > prevDraftUpdatedAt;
      const isInitialFallback = frame.type === 'snapshot' && prevDraftUpdatedAt === 0 && incomingAt === 0 && !composerInput.value && !!nextDraft;
      if (isStaleJustSentEcho) {
        // Keep active draft state cleared so a racing in-flight saveDraft WS frame never revives sent text.
        store.active.draftText = '';
      } else if (!isEditingLocally && (isStrictlyNewer || isInitialFallback)) {
        if (composerInput.value !== nextDraft) {
          suppressDraftSync = true;
          composerInput.value = nextDraft;
          autoGrowComposer();
          updateComposerButtons();
          suppressDraftSync = false;
        }
      }
    }

    if (res.promoted && store.active.conversationId) {
      store.active.snapshotCacheInvalidated = false;
    }

    if (frame.type === 'snapshot' || frame.type === 'tail') {
      const inHistoryWindow = store.active.windowMode === 'around_seq' && store.active.hasMoreNewer;
      if (!inHistoryWindow && store.active.conversationId && store.active.initialized) {
        if (store.active.items.length > 0) {
          stashActiveChatSnapshot();
        } else if (frame.type === 'snapshot') {
          deleteChatSnapshotCache(store, store.active.conversationId);
        }
      }
    }

    const immediate = frame.type === 'snapshot' || res.promoted || res.cleared || res.convSwitched;
    if (res.cleared || res.convSwitched) {
      cancelOptimisticReconcile();
      retryingOptIds.clear();
    } else if (store.active.optimistic.some(x => x.status === 'sent')) {
      scheduleOptimisticReconcile(gen);
    } else {
      cancelOptimisticReconcile();
    }
    scheduleFrameRender(gen, { scrollToSeq: store.ui.inChatSearchOpen ? 0 : store.active.highlightSeq, immediate });

    // Gap backfill protection if WS tail skipped seqs
    if (res.needsGapBackfill && Date.now() - lastGapBackfillAt > 1500) {
      lastGapBackfillAt = Date.now();
      const backfillOpenSeq = openSessionSeq;
      const backfillCid = store.active.conversationId || '';
      fetchChat({
        conversationId: backfillCid,
        pid: isSide ? 0 : store.active.boundPid,
        limit: 60
      }).then(snap => {
        if (
          gen !== activeSocketGen ||
          backfillOpenSeq !== openSessionSeq ||
          (store.active.conversationId || '') !== backfillCid ||
          !snap
        ) {
          return;
        }
        mergeChatFrame(store.active, { ...snap, type: 'snapshot' });
        syncResumeMetaFromSource(snap, { conversationId: store.active.conversationId, isSide });
        if (store.active.items.length > 0) {
          stashActiveChatSnapshot();
        } else if (backfillCid) {
          deleteChatSnapshotCache(store, backfillCid);
        }
        renderMessages({ preserveScroll: !followBottom });
      }).catch(() => {});
    }
  }
});

// Select & open a conversation
async function openConversation({
  conversationId = '',
  pid = 0,
  includeSeq = 0,
  searchQuery = '',
  focusReview = false,
  rootConversationId = '',
  rootBoundPid = 0,
  sideLabel = ''
}) {
  stashActiveChatSnapshot();
  exitRoundtableView({ skipRender: true });
  const openSeq = ++openSessionSeq;
  cleanupVoiceTransientOnSessionChange({ clearUndo: true });
  closeBtwDrawer();
  stashActivePendingAttachments();
  exitPureTerminalMode();
  cancelPendingDraftSync();
  draftPendingClear = false;
  lastClearedDraftNorm = '';
  lastClearedDraftAt = 0;
  cancelScheduledFrameRender();
  chatSocket.disconnect();
  closeSuggest();
  closePopover();
  hideSelectionQuoteFab();
  resetFloatingNavTransientState();
  store.ui.expandedThinkings.clear();
  store.ui?.thinkingTimers?.clear?.();
  if (store.ui.expandedProtocols) store.ui.expandedProtocols.clear();
  if (store.ui.expandedRoundtableMsgs) store.ui.expandedRoundtableMsgs.clear();
  store.ui.expandedTools.clear();
  store.ui.expandedToolFullOutput.clear();
  closeInChatSearch({ skipRender: true });
  const isSide = !!rootConversationId;
  const a = store.active;
  a.conversationId = conversationId;
  a.rootConversationId = rootConversationId;
  a.rootBoundPid = isSide ? Number(rootBoundPid || 0) : 0;
  a.sideLabel = isSide ? sideLabel : '';
  // Side sessions (subagent / btw) MUST NOT bind the main terminal pid; otherwise
  // /ws/agy/chat and /api/agy/chat resolve the live tab back to the main session.
  a.boundPid = isSide ? 0 : Number(pid || 0);
  a.items = [];
  a.hasMore = false;
  a.windowMode = 'tail';
  a.anchorSeq = 0;
  a.hasMoreNewer = false;
  a.loadedOlder = false;
  a.loadingMore = false;
  a.queuedPrompts = [];
  a.pendingQuestion = null;
  a.pendingAuthPrompt = null;
  a.context = null;
  a.runningTasksCount = 0;
  a.runningSubagentsCount = 0;
  a.activeTimers = [];
  a.activeTimersLoaded = false;
  a.activeTasks = [];
  a.activeTasksLoaded = false;
  a.planSteps = [];
  store.ui.planStepsCollapsed = false;
  a.fedExposure = null;
  a.activeFedTurn = null;
  a.fedStateLoaded = false;
  a.inRoundtable = false;
  a.activeRoundtableId = '';
  a.activeRoundtableCount = 0;
  a.roundtableTopic = '';
  a.roundtableRound = 0;
  a.roundtableMaxRounds = 0;
  a.roundtablePhase = '';
  a.roundtableSeatState = '';
  store.fed.inlineAlert = null;
  renderFedInlineSlot();
  cancelOptimisticReconcile();
  retryingOptIds.clear();
  a.initialized = false;
  a.snapshotCacheInvalidated = false;
  a.optimistic = [];
  if (a.reconciledUserSeqs instanceof Set) a.reconciledUserSeqs.clear();
  a.highlightSeq = Number(includeSeq || 0);
  a.pendingSearchQuery = (searchQuery && Number(includeSeq || 0) > 0) ? String(searchQuery).trim() : '';
  a.pendingFocusReview = Boolean(focusReview && !isSide && !(Number(includeSeq || 0) > 0) && !String(searchQuery || '').trim());
  a.autoFocusedReviewKey = '';
  a.wsStatus = 'connecting';
  followBottom = !includeSeq;

  // Fill metadata from cached list immediately for snappy header
  let tab = null;
  let hist = null;
  if (isSide) {
    const rootTab = store.tabs.find(t =>
      (rootConversationId && t.conversation_id === rootConversationId) ||
      (a.rootBoundPid > 0 && t.wt_pid === a.rootBoundPid)
    );
    a.title = sideLabel || shortConvId(conversationId) || '子会话';
    a.provider = (rootTab && rootTab.provider) || '';
    a.cwd = (rootTab && rootTab.cwd) || '';
    a.resumeMeta = null;
    a.runState = 'idle';
    a.mainRunState = 'idle';
    a.waitingTimers = 0;
    a.hasPendingAuth = false;
    a.stateReason = '';
    a.stateSeq = 0;
    a.reviewKind = '';
    a.reviewTargetSeq = 0;
    a.role = null;
    a.alias = '';
  } else {
    tab = store.tabs.find(t => (conversationId && t.conversation_id === conversationId) || (pid > 0 && t.wt_pid === pid));
    hist = store.conversations.find(c => conversationId && c.conversation_id === conversationId);
    if (tab) {
      a.title = tab.title || '新对话';
      a.provider = tab.provider || '';
      a.cwd = tab.cwd || tab.resume_cwd || (hist && (hist.resume_cwd || hist.cwd)) || '';
      a.resumeMeta = extractResumeMeta(tab) || extractResumeMeta(hist) || null;
      a.runState = tab.run_state || 'idle';
      a.mainRunState = tab.main_run_state || tab.run_state || 'idle';
      a.waitingTimers = Number(tab.waiting_timers || 0);
      a.hasPendingAuth = Boolean(tab.has_pending_auth);
      a.stateReason = tab.state_reason || '';
      a.stateSeq = Number(tab.state_seq || 0);
      a.reviewKind = tab.review_kind || '';
      a.reviewTargetSeq = Number(tab.review_target_seq || 0);
      a.role = tab.role || (hist && hist.role) || null;
      a.alias = String(tab.alias || (hist && hist.alias) || '').trim();
      if (tab.in_roundtable === true && tab.active_roundtable_id) {
        a.inRoundtable = true;
        a.activeRoundtableId = String(tab.active_roundtable_id || '');
        a.activeRoundtableCount = Math.max(1, Number(tab.active_roundtable_count || 1));
        a.roundtableTopic = String(tab.roundtable_topic || '');
        a.roundtableRound = Number(tab.roundtable_round || 0);
        a.roundtableMaxRounds = Number(tab.roundtable_max_rounds || 0);
        a.roundtablePhase = String(tab.roundtable_phase || '');
        a.roundtableSeatState = String(tab.roundtable_seat_state || '');
      }
      if (!a.conversationId && tab.conversation_id) a.conversationId = tab.conversation_id;
      if (!a.boundPid && tab.wt_pid) a.boundPid = tab.wt_pid;
    } else if (hist) {
      a.title = hist.title || shortConvId(conversationId) || '历史对话';
      a.provider = hist.provider || '';
      a.cwd = hist.resume_cwd || hist.cwd || '';
      a.resumeMeta = extractResumeMeta(hist) || null;
      a.runState = hist.run_state || 'idle';
      a.mainRunState = hist.main_run_state || hist.run_state || 'idle';
      a.waitingTimers = 0;
      a.hasPendingAuth = false;
      a.stateReason = hist.state_reason || '';
      a.stateSeq = Number(hist.state_seq || 0);
      a.reviewKind = hist.review_kind || '';
      a.reviewTargetSeq = Number(hist.review_target_seq || 0);
      a.role = hist.role || null;
      a.alias = String(hist.alias || '').trim();
      if (!a.boundPid && hist.bound_pid) a.boundPid = hist.bound_pid;
    } else {
      a.title = shortConvId(conversationId) || '新对话';
      a.provider = '';
      a.cwd = '';
      a.resumeMeta = null;
      a.runState = 'idle';
      a.mainRunState = 'idle';
      a.waitingTimers = 0;
      a.hasPendingAuth = false;
      a.stateReason = '';
      a.stateSeq = 0;
      a.reviewKind = '';
      a.reviewTargetSeq = 0;
      a.role = null;
      a.alias = '';
    }
  }

  // 0ms SWR snapshot hydration: restore cached last screen immediately on convId hit to skip loading skeleton.
  // Skip SWR tail hydration when jumping to a specific search hit (includeSeq > 0) so viewport never flashes to tail.
  let restoredScroll = null;
  const cachedSnap = (!includeSeq && a.conversationId) ? getChatSnapshotCache(store, a.conversationId) : null;
  if (cachedSnap && cachedSnap.conversationId === a.conversationId && cachedSnap.items.length > 0) {
    a.items = cachedSnap.items;
    a.hasMore = !!cachedSnap.hasMore;
    a.totalCount = Number(cachedSnap.totalCount || a.items.length);
    if (!a.title && cachedSnap.title) a.title = cachedSnap.title;
    if (!a.provider && cachedSnap.provider) a.provider = cachedSnap.provider;
    if (!a.cwd && cachedSnap.cwd) a.cwd = cachedSnap.cwd;
    if (cachedSnap.context) a.context = cachedSnap.context;
    if (!tab && !hist && cachedSnap.runState) {
      a.runState = cachedSnap.runState;
      a.mainRunState = cachedSnap.mainRunState || cachedSnap.runState;
      a.stateReason = cachedSnap.stateReason || '';
      a.reviewKind = cachedSnap.reviewKind || '';
      a.reviewTargetSeq = Number(cachedSnap.reviewTargetSeq || 0);
    }
    a.initialized = true;
    followBottom = !!cachedSnap.atBottom;
    restoredScroll = { atBottom: !!cachedSnap.atBottom, scrollTop: cachedSnap.scrollTop };
  }

  // Clear local composer & restore server draft if available
  const initialDraft = isSide ? '' : ((tab && tab.draft_text) || (hist && hist.draft_text) || '');
  a.draftText = initialDraft;
  a.draftUpdatedAt = isSide ? 0 : Number((tab && tab.draft_updated_at) || (hist && hist.draft_updated_at) || 0);
  suppressDraftSync = true;
  composerInput.value = initialDraft;
  autoGrowComposer();
  suppressDraftSync = false;
  renderVoiceUndoBar();
  syncVoiceToolbarUi();
  restoreActivePendingAttachments();

  document.body.classList.add('mobile-chat-open');
  if (!isSide) syncUrl(a.conversationId, a.boundPid);
  renderSidebar();
  renderChatHeader();
  renderMessages();
  let needsDeferredScrollRestore = false;
  if (restoredScroll && !restoredScroll.atBottom && chatMessages) {
    if (isChatMessagesVisible()) {
      const maxTop = Math.max(0, chatMessages.scrollHeight - chatMessages.clientHeight);
      if (maxTop > 0) {
        chatMessages.scrollTop = Math.min(maxTop, Math.max(0, restoredScroll.scrollTop));
        followBottom = isNearBottom();
        updateScrollFab(isInAroundSeqHistory() || !followBottom);
      } else {
        needsDeferredScrollRestore = true;
      }
    } else {
      needsDeferredScrollRestore = true;
    }
  }
  requestAnimationFrame(() => {
    if (openSeq !== openSessionSeq || !isChatMessagesVisible()) return;
    if (needsDeferredScrollRestore && restoredScroll && !restoredScroll.atBottom) {
      const maxTop = Math.max(0, chatMessages.scrollHeight - chatMessages.clientHeight);
      chatMessages.scrollTop = Math.min(maxTop, Math.max(0, restoredScroll.scrollTop));
      followBottom = isInAroundSeqHistory() ? false : isNearBottom();
    }
    updateScrollFab(isInAroundSeqHistory() || !isNearBottom());
  });
  renderPendingCards();
  renderAroundSeqBanner();
  renderFooterMode();

  // Sync workbench if open (always restore previous terminal size before re-attaching)
  sessionFilesPanel.resetForSessionChange();
  if (workbenchOpen) {
    if (workbenchTab === 'term') {
      inlineTerm.attach(activeTerminalPid());
    } else if (workbenchTab === 'monitor') {
      monitorPanel.resetForSessionChange();
    }
  }

  // When jumping to a specific search hit seq, fetch context first before opening WS
  // so WS initial snapshot doesn't flash the viewport back to the bottom.
  if (includeSeq > 0 && a.conversationId) {
    try {
      const snap = await fetchChat({ conversationId: a.conversationId, pid: isSide ? 0 : a.boundPid, includeSeq, limit: 40 });
      if (openSeq !== openSessionSeq) return;
      if (snap) {
        mergeChatFrame(store.active, { ...snap, type: 'page' });
        syncResumeMetaFromSource(snap, { conversationId: store.active.conversationId, isSide });
        if (!isSide && store.active.boundPid <= 0) renderResumeBar();
        store.active.loadedOlder = true;
        if (!activatePendingSearchIfReady()) {
          expandToolGroupContainingSeq(includeSeq);
          renderMessages({ scrollToSeq: includeSeq });
        }
      }
    } catch {}
    if (openSeq !== openSessionSeq) return;
  }

  chatSocket.connect({
    conversationId: a.conversationId,
    pid: isSide ? 0 : a.boundPid,
    limit: 25
  });
}

let activeLoadOlderPromise = null;

async function loadOlderMessages() {
  const a = store.active;
  if (!a.hasMore || a.items.length === 0) return { ok: false, added: 0 };
  if (a.loadingMore) {
    if (activeLoadOlderPromise) return activeLoadOlderPromise;
    return { ok: false, added: 0 };
  }
  a.loadingMore = true;
  const gen = activeSocketGen;
  const reqOpenSeq = openSessionSeq;
  const reqJumpId = jumpMessageReqGen;
  const beforeCount = a.items.length;
  const beforeOldestSeq = Number((a.items[0] && a.items[0].seq) || 0);
  renderMessages({ preserveScroll: true });
  const run = (async () => {
    let ok = false;
    let added = 0;
    try {
      const oldestSeq = a.items[0].seq;
      const page = await fetchChat({
        conversationId: a.conversationId,
        pid: a.rootConversationId ? 0 : a.boundPid,
        beforeSeq: oldestSeq,
        limit: 30
      });
      if (gen !== activeSocketGen || reqOpenSeq !== openSessionSeq || reqJumpId !== jumpMessageReqGen) {
        return { ok: false, added: 0 };
      }
      if (page) {
        mergeChatFrame(a, { ...page, type: 'page' });
        ok = true;
        const afterOldestSeq = Number((a.items[0] && a.items[0].seq) || 0);
        const countDelta = Math.max(0, a.items.length - beforeCount);
        added = countDelta > 0
          ? countDelta
          : (beforeOldestSeq > 0 && afterOldestSeq > 0 && afterOldestSeq < beforeOldestSeq ? 1 : 0);
      }
    } catch (e) {
      if (reqOpenSeq === openSessionSeq && reqJumpId === jumpMessageReqGen) {
        showToast('加载更早消息失败：' + e.message);
      }
    } finally {
      if (activeLoadOlderPromise === run) activeLoadOlderPromise = null;
      if (reqOpenSeq === openSessionSeq) {
        a.loadingMore = false;
        if (gen === activeSocketGen && reqJumpId === jumpMessageReqGen) {
          renderMessages({ preserveScroll: true });
        }
      }
    }
    return { ok, added };
  })();
  activeLoadOlderPromise = run;
  return run;
}

// Refresh conversation list
async function refreshConversationsList(isInitial = false, { tabsOnly = false } = {}) {
  const reqSeq = ++convRefreshSeq;
  try {
    const data = await fetchConversations(tabsOnly);
    if (reqSeq !== convRefreshSeq || !data) return;
    if (data.host_os) store.host.os = data.host_os;
    if (data.host_name) {
      const prevHostName = store.host.name;
      const isHostChanged = Boolean(prevHostName && prevHostName !== data.host_name);
      if (prevHostName && prevHostName !== 'iFlyTerm' && prevHostName !== data.host_name) {
        clearChatSnapshotCache(store);
        store.active.snapshotCacheInvalidated = true;
        store.host.updateChannel = 'stable';
        store.host.updateChannelLocked = false;
        store.host.updateChannelUpdatedBy = '';
        exitRoundtableView({ skipRender: true });
      }
      store.host.name = data.host_name;
      if (isHostChanged) {
        rtHostEpoch++;
        for (const k of Array.from(rtPendingGapBackfill.keys())) {
          clearRoundtableGapBackfill(k);
        }
        resetHostRoundtableState(store, data.host_name);
        rtSelectedSeatId = '';
        rtLastEventSeqById.clear();
        rtThinkingSinceBySeat.clear();
        lastSidebarRtBannerHtml = '';
      }
    }
    if (Array.isArray(data.active_roundtables)) {
      store.activeRoundtables = data.active_roundtables;
    }
    if (data.server_version) store.host.version = data.server_version;
    if (data.local_desktop !== undefined) store.host.localDesktop = !!data.local_desktop;
    if (data.astudio_available !== undefined) store.host.astudioAvailable = !!data.astudio_available;
    applyHostUpdateChannelFields(store.host, data);
    store.host.connected = true;
    store.host.connState = 'ok';
    store.host.lastError = '';
    store.host.lastCheckedAt = Date.now();
    syncLocalDesktopUi();
    const prevTabsByPid = new Map(store.tabs.filter(t => Number(t.wt_pid || 0) > 0).map(t => [Number(t.wt_pid), t]));
    const incomingTabs = Array.isArray(data.tabs) ? data.tabs : [];
    if (tabsOnly && store.tabs.length > 0) {
      // /api/agy/conversations?tabs_only=1 omits pinned/pinned_at/team/preview/updated_at/draft fields
      // (and on legacy servers without tabs_state_hydrated also omits transcript state / active_timers / active_tasks).
      // Preserve only omitted fields onto fresh `nt` when the tab still represents the same session,
      // avoiding stale omitempty resurrection on /clear or cross-session leakage on the same PID.
      const serverHydratedTabs = !!data.tabs_state_hydrated;
      const prevByPid = prevTabsByPid;
      const prevByCid = new Map(store.tabs.filter(t => t.conversation_id).map(t => [t.conversation_id, t]));
      store.tabs = incomingTabs.map(nt => {
        const pid = Number(nt.wt_pid || 0);
        const prevPidTab = pid > 0 ? prevByPid.get(pid) : null;
        const sameConvOnPid = !!(prevPidTab && (
          (!nt.conversation_id && !prevPidTab.conversation_id) ||
          (nt.conversation_id && (!prevPidTab.conversation_id || prevPidTab.conversation_id === nt.conversation_id))
        ));
        const prev = (nt.conversation_id && prevByCid.get(nt.conversation_id)) || (sameConvOnPid ? prevPidTab : null);
        if (!prev) return nt;
        const hasHydratedState = serverHydratedTabs || Number(nt.state_seq || 0) > 0;
        const preserveTranscriptState = !hasHydratedState &&
          (nt.run_state === 'idle' || !nt.run_state) &&
          Number(prev.state_seq || 0) > 0 &&
          (prev.run_state === 'running' || prev.run_state === 'needs_review' || prev.run_state === 'error' || prev.run_state === 'waiting');
        const useFreshResumeMeta = serverHydratedTabs || !!extractResumeMeta(nt);
        return {
          ...nt,
          run_state: preserveTranscriptState ? prev.run_state : nt.run_state,
          state_reason: preserveTranscriptState ? (prev.state_reason || '') : (nt.state_reason || ''),
          state_seq: preserveTranscriptState ? Number(prev.state_seq || 0) : Number(nt.state_seq || 0),
          pinned: nt.pinned !== undefined ? nt.pinned : prev.pinned,
          pinned_at: nt.pinned_at !== undefined ? nt.pinned_at : prev.pinned_at,
          team: nt.team !== undefined ? nt.team : prev.team,
          role: nt.role !== undefined ? nt.role : prev.role,
          alias: nt.alias || '',
          mention_label: nt.mention_label || '',
          active_timers: nt.active_timers !== undefined ? nt.active_timers : (hasHydratedState ? [] : prev.active_timers),
          active_tasks: nt.active_tasks !== undefined ? nt.active_tasks : (hasHydratedState ? [] : prev.active_tasks),
          preview: nt.preview || prev.preview || '',
          updated_at: nt.updated_at || prev.updated_at || '',
          draft_text: nt.draft_text !== undefined ? nt.draft_text : prev.draft_text,
          draft_updated_at: nt.draft_updated_at !== undefined ? nt.draft_updated_at : prev.draft_updated_at,
          resume_cwd: useFreshResumeMeta ? nt.resume_cwd : prev.resume_cwd,
          resume_cwd_source: useFreshResumeMeta ? nt.resume_cwd_source : prev.resume_cwd_source,
          resume_cmd: useFreshResumeMeta ? nt.resume_cmd : prev.resume_cmd,
          resume_args: useFreshResumeMeta ? nt.resume_args : prev.resume_args,
          resume_args_list: useFreshResumeMeta ? nt.resume_args_list : prev.resume_args_list,
          resume_cmd_source: useFreshResumeMeta ? nt.resume_cmd_source : prev.resume_cmd_source,
          resume_locked: useFreshResumeMeta ? !!nt.resume_locked : !!prev.resume_locked
        };
      });
    } else {
      store.tabs = incomingTabs;
    }
    reconcilePendingAttachmentPidKeys(prevTabsByPid, store.tabs);
    refreshOpenAtSuggestIfNeeded();
    if (!tabsOnly) {
      store.conversations = Array.isArray(data.conversations) ? data.conversations : [];
    }

    const nextTabSig = store.tabs
      .map(t => (t.wt_pid || 0) + ':' + (t.conversation_id || '') + ':' + (t.has_agy ? 1 : 0))
      .sort()
      .join('|');
    const tabsChanged = !!lastTabSig && nextTabSig !== lastTabSig;
    lastTabSig = nextTabSig;

    // Sync active cwd/team if open
    if (pureTermMode && store.active.boundPid > 0) {
      const t = store.tabs.find(x => x.wt_pid === store.active.boundPid) || null;
      if (t) {
        store.active.title = t.title || store.active.title;
        store.active.cwd = t.cwd || store.active.cwd;
      }
      syncPureTerminalHeader(t, { confirmedGone: !t });
    } else {
      const lookupCid = store.active.rootConversationId || store.active.conversationId;
      const lookupPid = store.active.rootBoundPid || store.active.boundPid;
      if (lookupCid || lookupPid > 0) {
        const t = store.tabs.find(x =>
          (lookupCid && x.conversation_id === lookupCid) ||
          (lookupPid > 0 && x.wt_pid === lookupPid)
        );
        if (t) {
          store.active.cwd = t.cwd || t.resume_cwd || store.active.cwd;
          store.active.team = store.active.rootConversationId ? null : (t.team || null);
          if (!store.active.rootConversationId && (!tabsOnly || t.role !== undefined)) {
            store.active.role = t.role || null;
          }
          if (!store.active.rootConversationId) {
            store.active.alias = String(t.alias || '').trim();
            if (t.in_roundtable === true && t.active_roundtable_id) {
              store.active.inRoundtable = true;
              store.active.activeRoundtableId = String(t.active_roundtable_id || '');
              store.active.activeRoundtableCount = Math.max(1, Number(t.active_roundtable_count || 1));
              store.active.roundtableTopic = String(t.roundtable_topic || '');
              store.active.roundtableRound = Number(t.roundtable_round || 0);
              store.active.roundtableMaxRounds = Number(t.roundtable_max_rounds || 0);
              store.active.roundtablePhase = String(t.roundtable_phase || '');
              store.active.roundtableSeatState = String(t.roundtable_seat_state || '');
            } else if (t.in_roundtable === false || Array.isArray(data.active_roundtables)) {
              store.active.inRoundtable = false;
              store.active.activeRoundtableId = '';
              store.active.activeRoundtableCount = 0;
              store.active.roundtableTopic = '';
              store.active.roundtableRound = 0;
              store.active.roundtableMaxRounds = 0;
              store.active.roundtablePhase = '';
              store.active.roundtableSeatState = '';
            }
            const rm = extractResumeMeta(t);
            if (!tabsOnly || !!data.tabs_state_hydrated) store.active.resumeMeta = rm || null;
            else if (rm) store.active.resumeMeta = rm;
          }
        } else if (!store.active.rootConversationId && lookupCid && !tabsOnly) {
          const hist = store.conversations.find(c => c.conversation_id === lookupCid);
          if (hist) {
            store.active.role = hist.role || null;
            store.active.alias = String(hist.alias || '').trim();
            store.active.cwd = hist.resume_cwd || hist.cwd || '';
            store.active.resumeMeta = extractResumeMeta(hist) || null;
          }
        }
      }
    }
    sidebarLoadedOnce = true;
    renderHostHeader();
    renderSidebar();
    if (!pureTermMode) {
      renderChatHeader();
      if (!store.active.conversationId && store.active.boundPid <= 0 && !store.activeRoundtable) {
        patchMessagesDom();
      }
      if (store.active.conversationId && store.active.boundPid <= 0 && !store.active.rootConversationId) {
        renderResumeBar();
      }
    }
    pollWave3BackgroundPanels({ tabsOnly });
    if (activeTimerPopoverKey) {
      const popTab = store.tabs.find(t =>
        (activeTimerPopoverKey.cid && t.conversation_id === activeTimerPopoverKey.cid) ||
        (activeTimerPopoverKey.pid > 0 && Number(t.wt_pid || 0) === activeTimerPopoverKey.pid)
      );
      if (!popTab || !Array.isArray(popTab.active_timers) || popTab.active_timers.length === 0) {
        closePopover();
      }
    }
    if (activeTaskPopoverKey) {
      const popTab = store.tabs.find(t =>
        (activeTaskPopoverKey.cid && t.conversation_id === activeTaskPopoverKey.cid) ||
        (activeTaskPopoverKey.pid > 0 && Number(t.wt_pid || 0) === activeTaskPopoverKey.pid)
      );
      if (!popTab || !Array.isArray(popTab.active_tasks) || popTab.active_tasks.length === 0) {
        closePopover();
      }
    }

    if (tabsOnly && tabsChanged && shouldAllowRemoteFullPoll(
      remoteWebState.active,
      document.hidden,
      Date.now(),
      remoteWebState.lastUserInputAt
    )) {
      refreshConversationsList(false, { tabsOnly: false });
    }

    if (isInitial) {
      const sp = new URLSearchParams(location.search);
      const qConv = (sp.get('conv') || '').trim();
      const qPid = Number(sp.get('pid') || '0');
      if (qConv || qPid > 0) {
        const matchedTab = store.tabs.find(t => (qConv && t.conversation_id === qConv) || (qPid > 0 && t.wt_pid === qPid));
        if (matchedTab && !matchedTab.has_agy && !qConv) {
          // Pure shell pid passed from /terminal or deep link: keep sidebar selected & show terminal only on the right.
          openPureTerminal(matchedTab.wt_pid, matchedTab);
          return;
        }
        if (!matchedTab && qPid > 0 && !qConv) {
          // Stale/closed terminal PID: fall back gracefully instead of opening a broken chat socket.
          syncUrl('', 0);
          showToast('目标终端已关闭，已切换到会话列表');
        } else {
          await openConversation({ conversationId: qConv, pid: qPid });
          return;
        }
      }
      if (window.innerWidth >= 768) {
        // On desktop, auto-select the top active non-folded agy conversation (falling back to folded AStudio, history, or pure terminal)
        const sortedAgy = store.stabilizer.sortTabs(store.tabs, store.prefs.dynamicSort).filter(t => t.has_agy);
        const primaryAgy = sortedAgy.filter(t => !isAStudioItem(t) || store.astudioPromoted.has(t.conversation_id));
        const pickAgy = primaryAgy.length > 0 ? primaryAgy[0] : sortedAgy[0];
        if (pickAgy) {
          await openConversation({ conversationId: pickAgy.conversation_id, pid: pickAgy.wt_pid });
        } else {
          const sortedHist = store.stabilizer.sortHistory(store.conversations, store.prefs.dynamicSort);
          if (sortedHist.length > 0) {
            await openConversation({ conversationId: sortedHist[0].conversation_id, pid: 0 });
          } else {
            const sortedOther = store.stabilizer.sortTabs(store.tabs, store.prefs.dynamicSort).filter(t => !t.has_agy);
            if (sortedOther.length > 0) {
              openPureTerminal(sortedOther[0].wt_pid, sortedOther[0]);
            }
          }
        }
      }
    }
  } catch (err) {
    if (reqSeq !== convRefreshSeq) return;
    store.host.connected = false;
    store.host.connState = (typeof navigator !== 'undefined' && navigator.onLine === false) ? 'offline' : 'error';
    store.host.lastError = (err && err.message) ? err.message : '网络连接异常';
    store.host.lastCheckedAt = Date.now();
    renderHostHeader();
    if (!sidebarLoadedOnce) {
      const errMsg = (err && err.message) ? err.message : '网络连接异常';
      lastSidebarHtml = '';
      sidebarList.innerHTML = '<div class="state-error-card sidebar-error-card" role="alert">'
        + '<div class="state-error-title">会话列表加载失败</div>'
        + '<div class="state-error-msg">' + escapeHtml(errMsg) + '</div>'
        + '<button type="button" class="btn-secondary" data-act="retry-sidebar">重试</button>'
        + '</div>';
    }
  }
}

function scheduleNextPoll() {
  if (convPollTimer) clearTimeout(convPollTimer);
  if (remoteWebState.expired401) return;
  const interval = document.hidden ? 20000 : 4000;
  convPollTimer = setTimeout(async () => {
    if (remoteWebState.expired401) return;
    convPollCount++;
    const allowFull = shouldAllowRemoteFullPoll(
      remoteWebState.active,
      document.hidden,
      Date.now(),
      remoteWebState.lastUserInputAt
    );
    const needFull = (convPollCount % 5 === 0) && allowFull;
    await refreshConversationsList(false, { tabsOnly: !needFull });
    scheduleNextPoll();
  }, interval);
}

// Sending & Queue & Steer & Images & Local Paths
function revokeAttachmentImages(images, keepUrls = null) {
  for (const img of (images || [])) {
    if (!img || !img.objectUrl) continue;
    if (keepUrls && keepUrls.has(img.objectUrl)) continue;
    try { URL.revokeObjectURL(img.objectUrl); } catch {}
  }
}

function collectLiveImageUrls() {
  const urls = new Set();
  for (const img of store.ui.pendingImages) {
    if (img && img.objectUrl) urls.add(img.objectUrl);
  }
  return urls;
}

function deletePendingAttachmentKey(key) {
  if (!key || !store.ui.pendingAttachments.has(key)) return;
  const entry = store.ui.pendingAttachments.get(key);
  store.ui.pendingAttachments.delete(key);
  if (entry && entry.images && entry.images.length) {
    revokeAttachmentImages(entry.images, collectLiveImageUrls());
  }
}

function migratePendingAttachmentKey(oldKey, newKey) {
  if (!oldKey || !newKey || oldKey === newKey) return;
  if (!store.ui.pendingAttachments.has(oldKey)) return;
  const entry = store.ui.pendingAttachments.get(oldKey);
  store.ui.pendingAttachments.delete(oldKey);
  if (store.ui.pendingAttachments.has(newKey)) {
    if (entry && entry.images && entry.images.length) {
      revokeAttachmentImages(entry.images, collectLiveImageUrls());
    }
    return;
  }
  store.ui.pendingAttachments.set(newKey, entry);
}

function setBoundedPendingAttachments(key, entry) {
  if (!key) return;
  const map = store.ui.pendingAttachments;
  if (map.has(key)) {
    const prev = map.get(key);
    map.delete(key);
    if (prev && prev.images && prev.images.length) {
      const keep = collectLiveImageUrls();
      for (const img of (entry.images || [])) {
        if (img && img.objectUrl) keep.add(img.objectUrl);
      }
      revokeAttachmentImages(prev.images, keep);
    }
  }
  map.set(key, entry);
  while (map.size > MAX_PENDING_ATTACHMENTS) {
    const oldestKey = map.keys().next().value;
    if (oldestKey === undefined || oldestKey === key) break;
    const evicted = map.get(oldestKey);
    map.delete(oldestKey);
    if (evicted && evicted.images && evicted.images.length) {
      revokeAttachmentImages(evicted.images, collectLiveImageUrls());
    }
  }
}

function stashActivePendingAttachments(explicitKey = null) {
  const key = explicitKey !== null ? explicitKey : activeQuoteSessionKey();
  if (lightboxState.open && lightboxState.items.some(x => !!x.objectUrl)) {
    closeLightbox();
  }
  const hasImgs = store.ui.pendingImages.length > 0;
  const hasPaths = store.ui.pendingLocalPaths.length > 0;
  if (key && (hasImgs || hasPaths)) {
    setBoundedPendingAttachments(key, {
      images: store.ui.pendingImages.slice(),
      localPaths: store.ui.pendingLocalPaths.slice()
    });
    // Detach active arrays WITHOUT revoking objectUrls now owned by pendingAttachments.
    store.ui.pendingImages = [];
    store.ui.pendingLocalPaths = [];
    renderAttachStrip();
    updateComposerButtons();
    return;
  }
  if (key) deletePendingAttachmentKey(key);
  if (hasImgs) {
    revokeAttachmentImages(store.ui.pendingImages);
    store.ui.pendingImages = [];
  }
  if (hasPaths) {
    store.ui.pendingLocalPaths = [];
  }
  renderAttachStrip();
  updateComposerButtons();
}

function reconcilePendingAttachmentPidKeys(prevTabsByPid, nextTabs) {
  if (!store.ui.pendingAttachments || store.ui.pendingAttachments.size === 0) return;
  const nextPids = new Set();
  for (const nt of (nextTabs || [])) {
    const pid = Number(nt.wt_pid || 0);
    if (pid <= 0) continue;
    nextPids.add(pid);
    const prevTab = prevTabsByPid ? prevTabsByPid.get(pid) : null;
    if (!prevTab) continue;
    const prevCid = prevTab.conversation_id || '';
    const nextCid = nt.conversation_id || '';
    if (!prevCid && nextCid) {
      migratePendingAttachmentKey('pid:' + pid, 'cid:' + nextCid);
    } else if (prevCid && prevCid !== nextCid) {
      deletePendingAttachmentKey('pid:' + pid);
    }
  }
  if (prevTabsByPid) {
    for (const pid of prevTabsByPid.keys()) {
      if (!nextPids.has(pid)) {
        deletePendingAttachmentKey('pid:' + pid);
      }
    }
  }
}

function restoreActivePendingAttachments() {
  const map = store.ui.pendingAttachments;
  const key = activeQuoteSessionKey();
  const entry = key ? map.get(key) : null;
  if (entry) {
    map.delete(key);
    store.ui.pendingImages = Array.isArray(entry.images) ? entry.images : [];
    store.ui.pendingLocalPaths = Array.isArray(entry.localPaths) ? entry.localPaths : [];
  } else {
    store.ui.pendingImages = [];
    store.ui.pendingLocalPaths = [];
  }
  renderAttachStrip();
  updateComposerButtons();
}

function clearPendingImages({ skipSidebar = false } = {}) {
  if (lightboxState.open && lightboxState.items.some(x => !!x.objectUrl)) {
    closeLightbox();
  }
  let changed = store.ui.pendingImages.length > 0;
  revokeAttachmentImages(store.ui.pendingImages);
  store.ui.pendingImages = [];
  const key = activeQuoteSessionKey();
  if (key && store.ui.pendingAttachments.has(key)) {
    const entry = store.ui.pendingAttachments.get(key);
    if (entry && entry.images && entry.images.length) {
      revokeAttachmentImages(entry.images);
      entry.images = [];
      changed = true;
    }
    if (!entry || ((!entry.images || !entry.images.length) && (!entry.localPaths || !entry.localPaths.length))) {
      store.ui.pendingAttachments.delete(key);
    }
  }
  renderAttachStrip();
  updateComposerButtons();
  if (changed && !skipSidebar) renderSidebar();
}

function normalizeLocalPathKey(rawPath) {
  let s = String(rawPath || '').trim();
  if (!s) return '';
  const isWin = (store.host.os || '').toLowerCase() === 'windows' || /^[a-zA-Z]:[/\\]/.test(s) || s.includes('\\');
  if (isWin) {
    s = s.replace(/\//g, '\\');
    if (s.length > 3) s = s.replace(/\\+$/, '');
    return s.toLowerCase();
  }
  if (s.length > 1) s = s.replace(/\/+$/, '');
  return s;
}

function clearPendingLocalPaths({ skipSidebar = false } = {}) {
  let changed = store.ui.pendingLocalPaths.length > 0;
  const key = activeQuoteSessionKey();
  if (key && store.ui.pendingAttachments.has(key)) {
    const entry = store.ui.pendingAttachments.get(key);
    if (entry && entry.localPaths && entry.localPaths.length) {
      entry.localPaths = [];
      changed = true;
    }
    if (!entry || ((!entry.images || !entry.images.length) && (!entry.localPaths || !entry.localPaths.length))) {
      store.ui.pendingAttachments.delete(key);
    }
  }
  if (store.ui.pendingLocalPaths.length) {
    store.ui.pendingLocalPaths = [];
    renderAttachStrip();
    updateComposerButtons();
  }
  if (changed && !skipSidebar) renderSidebar();
}

function addLocalPathEntries(entries) {
  const list = Array.isArray(entries) ? entries : [];
  if (!list.length) return 0;
  const existingKeys = new Set(store.ui.pendingLocalPaths.map(x => normalizeLocalPathKey(x.path)));
  let added = 0;
  let capped = false;
  for (const item of list) {
    if (!item || !item.path) continue;
    const key = normalizeLocalPathKey(item.path);
    if (!key || existingKeys.has(key)) continue;
    if (store.ui.pendingLocalPaths.length >= MAX_LOCAL_PATHS) {
      capped = true;
      break;
    }
    existingKeys.add(key);
    const cleanPath = String(item.path).trim();
    const fallbackName = cleanPath.replace(/[/\\]+$/, '').replace(/^.*[/\\]/, '') || cleanPath;
    store.ui.pendingLocalPaths.push({
      id: 'lp_' + Date.now() + '_' + Math.random().toString(36).slice(2, 7),
      path: cleanPath,
      name: item.name || fallbackName,
      is_dir: !!item.is_dir,
      size: Number(item.size || 0)
    });
    added++;
  }
  if (added > 0) {
    renderAttachStrip();
    updateComposerButtons();
    renderSidebar();
  }
  if (capped) {
    showToast('最多同时附加 ' + MAX_LOCAL_PATHS + ' 个本机路径');
  }
  return added;
}

async function handleLocalPick(mode) {
  if (!canUseLocalPaths()) {
    showToast('当前非本机直连桌面模式，无法使用零上传路径选择');
    return;
  }
  const reqOpenSeq = openSessionSeq;
  try {
    const resp = await pickLocalPaths(mode, store.active.cwd || '');
    if (!isActiveComposerSession(reqOpenSeq)) return;
    if (!resp || resp.cancelled) return;
    const added = addLocalPathEntries(resp.paths || []);
    if (added > 0) {
      showToast('已直引 ' + added + ' 个本机' + (mode === 'folder' ? '目录' : '文件') + '路径（零上传）');
      composerInput.focus();
    } else if (Array.isArray(resp.paths) && resp.paths.length > 0) {
      showToast('所选路径已在待发送列表中');
    }
  } catch (err) {
    if (!isActiveComposerSession(reqOpenSeq)) return;
    if (err && err.status === 409) {
      showToast('本机选择窗口已打开，请先完成或取消当前选择');
    } else if (err && err.status === 501) {
      showToast('当前宿主机未检测到系统文件选择对话框');
    } else {
      showToast('打开本机选择框失败：' + ((err && err.message) || '未知错误'));
    }
  }
}

function decodeFileUriToPath(uri) {
  const s = String(uri || '').trim();
  if (!/^file:\/\//i.test(s)) return '';
  try {
    const withoutScheme = s.replace(/^file:\/\//i, '');
    let pathPart = withoutScheme;
    if (/^localhost\//i.test(pathPart)) {
      pathPart = pathPart.slice('localhost'.length);
    } else if (!pathPart.startsWith('/')) {
      // Reject remote UNC host in file://server/share
      return '';
    }
    let decoded = decodeURIComponent(pathPart);
    if (/^\/[a-zA-Z]:/.test(decoded)) {
      return decoded.slice(1).replace(/\//g, '\\');
    }
    return decoded;
  } catch {
    return '';
  }
}

function extractDropLocalPathCandidates(uriList, plainText) {
  const candidates = [];
  const seen = new Set();
  const pushCand = p => {
    const t = String(p || '').trim();
    if (!t || /^\\\\|^\/\//.test(t)) return;
    if (!(/^([a-zA-Z]:[/\\]|\/[^/])/.test(t))) return;
    const k = normalizeLocalPathKey(t);
    if (!k || seen.has(k)) return;
    seen.add(k);
    candidates.push(t);
  };
  if (uriList) {
    for (const ln of String(uriList).split(/\r?\n/)) {
      const t = ln.trim();
      if (!t || t.startsWith('#')) continue;
      const p = decodeFileUriToPath(t);
      if (p) pushCand(p);
    }
  }
  if (!candidates.length && plainText) {
    for (const ln of String(plainText).split(/\r?\n/)) {
      let t = ln.trim();
      if (!t || /^https?:\/\//i.test(t)) continue;
      if (/^file:\/\//i.test(t)) {
        const p = decodeFileUriToPath(t);
        if (p) pushCand(p);
        continue;
      }
      if ((t.startsWith('"') && t.endsWith('"')) || (t.startsWith("'") && t.endsWith("'"))) {
        t = t.slice(1, -1).trim();
      }
      pushCand(t);
    }
  }
  return candidates.slice(0, 50);
}

function addImageFiles(fileList) {
  let added = 0;
  for (const file of Array.from(fileList || [])) {
    if (!/^image\/(png|jpeg|webp|gif)$/i.test(file.type)) {
      showToast('仅支持 PNG / JPEG / WEBP / GIF 图片');
      continue;
    }
    if (file.size > 15 * 1024 * 1024) {
      showToast('单张图片不能超过 15 MB');
      continue;
    }
    store.ui.pendingImages.push({
      id: 'img_' + Date.now() + '_' + Math.random().toString(36).slice(2, 7),
      file,
      objectUrl: URL.createObjectURL(file)
    });
    added++;
  }
  renderAttachStrip();
  updateComposerButtons();
  if (added > 0) renderSidebar();
}

async function buildFinalPromptWithUploads(rawText, pendingQuote = null, reqOpenSeq = null) {
  const imgs = store.ui.pendingImages.slice();
  const localPaths = store.ui.pendingLocalPaths.slice();
  const imgLines = [];
  if (imgs.length > 0) {
    store.ui.uploadingImages = true;
    updateComposerButtons();
    try {
      for (let i = 0; i < imgs.length; i++) {
        if (reqOpenSeq !== null && !isActiveComposerSession(reqOpenSeq)) return null;
        composerHint.textContent = '正在上传图片 (' + (i + 1) + '/' + imgs.length + ')...';
        const up = await uploadImage(imgs[i].file);
        if (reqOpenSeq !== null && !isActiveComposerSession(reqOpenSeq)) return null;
        if (up && up.path) imgLines.push('[附图路径: ' + up.path + ']');
      }
    } finally {
      store.ui.uploadingImages = false;
      updateComposerButtons();
    }
  }

  const localPathLines = localPaths.map(lp => (lp.is_dir ? '[本地目录: ' : '[本地路径: ') + lp.path + ']');
  let body = String(rawText || '').trim();
  if (!body && localPathLines.length > 0) {
    body = DEFAULT_LOCAL_PATHS_PROMPT;
  }

  const bodyParts = [...imgLines, ...localPathLines];
  if (body) bodyParts.push(body);
  const innerBody = bodyParts.join('\n');
  if (pendingQuote) {
    return buildQuotedPrompt(pendingQuote, innerBody);
  }
  return innerBody;
}

function cancelOptimisticReconcile() {
  if (optimisticReconcileTimer) {
    clearTimeout(optimisticReconcileTimer);
    optimisticReconcileTimer = null;
  }
  reconcilingOptimistic = false;
}

function scheduleOptimisticReconcile(gen) {
  if (optimisticReconcileTimer) {
    clearTimeout(optimisticReconcileTimer);
    optimisticReconcileTimer = null;
  }
  if (gen !== activeSocketGen) return;
  const sentOpts = store.active.optimistic.filter(x => x.status === 'sent');
  if (sentOpts.length === 0) return;
  const timeoutMs = getActiveMainRunState(store.active) === 'running'
    ? OPTIMISTIC_RUNNING_GRACE_MS
    : OPTIMISTIC_RECONCILE_DELAY_MS;
  const now = Date.now();
  let earliest = Infinity;
  for (const op of sentOpts) {
    const base = op.sentAt > 0 ? op.sentAt : op.createdAt;
    const target = base + timeoutMs;
    if (target < earliest) earliest = target;
  }
  const delayMs = Math.max(500, earliest - now);
  optimisticReconcileTimer = setTimeout(() => {
    optimisticReconcileTimer = null;
    reconcileOptimisticNow(gen);
  }, delayMs);
}

async function reconcileOptimisticNow(gen) {
  if (gen !== activeSocketGen) return;
  const a = store.active;
  if (!a.optimistic.some(x => x.status === 'sent')) return;
  if (reconcilingOptimistic) return;
  const isSide = !!a.rootConversationId;
  const targetCid = a.conversationId || '';
  const targetPid = isSide ? 0 : Number(a.boundPid || 0);
  if (!targetCid && targetPid <= 0) {
    reconcileOptimisticPrompts(a, { runState: getActiveMainRunState(a), nowMs: Date.now(), allowTimeout: true });
    renderMessages({ preserveScroll: !followBottom });
    if (a.optimistic.some(x => x.status === 'sent')) scheduleOptimisticReconcile(gen);
    return;
  }

  reconcilingOptimistic = true;
  try {
    const snap = await fetchChat({
      conversationId: targetCid,
      pid: targetPid,
      limit: 25
    });
    if (gen !== activeSocketGen) return;
    if (snap) {
      mergeChatFrame(store.active, { ...snap, type: 'snapshot' });
    } else {
      reconcileOptimisticPrompts(store.active, { runState: getActiveMainRunState(store.active), nowMs: Date.now(), allowTimeout: true });
    }
    renderMessages({ preserveScroll: !followBottom });
  } catch {
    if (gen !== activeSocketGen) return;
    reconcileOptimisticPrompts(store.active, { runState: getActiveMainRunState(store.active), nowMs: Date.now(), allowTimeout: true });
    renderMessages({ preserveScroll: !followBottom });
  } finally {
    if (gen === activeSocketGen) {
      reconcilingOptimistic = false;
      if (store.active.optimistic.some(x => x.status === 'sent')) {
        scheduleOptimisticReconcile(gen);
      }
    }
  }
}

async function sendPromptViaHttpFallback(opt, gen, pid, conversationId, finalText, mode = '') {
  clearPendingWsSend(opt.localId);
  try {
    const resp = await sendChat({
      pid,
      conversationId,
      text: finalText,
      mode,
      clientMsgId: opt.localId
    });
    if (gen !== activeSocketGen) return;
    const still = store.active.optimistic.find(x => x.localId === opt.localId);
    if (!still) {
      // Already reconciled by a fast WS frame before HTTP send response returned.
      renderMessages({ preserveScroll: !followBottom });
      return;
    }
    if (still.status !== 'sending') return;
    if (resp && resp.dropped) {
      handlePromptSendFailure(opt.localId, resp.drop_reason || '终端未能投递');
      return;
    }
    still.status = 'sent';
    still.sentAt = Date.now();
    reconcileOptimisticPrompts(store.active, {
      runState: getActiveMainRunState(store.active),
      nowMs: still.sentAt,
      allowTimeout: false
    });
    if (store.active.optimistic.some(x => x.status === 'sent')) {
      scheduleOptimisticReconcile(gen);
    } else {
      cancelOptimisticReconcile();
    }
    renderMessages();
  } catch (e) {
    if (gen !== activeSocketGen) return;
    handlePromptSendFailure(opt.localId, (e && e.message) || '发送失败');
  }
}

async function sendPromptNow(finalText, mode = '') {
  const a = store.active;
  const reqOpenSeq = openSessionSeq;
  if (isInAroundSeqHistory()) {
    await returnToLatestWindow(null, { reconnectWs: false });
    if (reqOpenSeq !== openSessionSeq || isInAroundSeqHistory()) return;
  }
  const gen = activeSocketGen;
  const pid = a.boundPid;
  const conversationId = a.conversationId;
  const now = Date.now();
  const norm = normalizePromptText(finalText);
  // Prevent accidental double-send while an identical prompt is still in flight.
  if (norm && a.optimistic.some(op => op.status === 'sending' && op.norm === norm && (now - op.createdAt) < 2000)) {
    return;
  }
  const opt = createOptimisticPrompt(a, finalText, mode, now);
  a.optimistic.push(opt);
  followBottom = true;
  renderMessages();

  // Prefer live Chat WS sendPrompt (with client_msg_id send_ack/send_error) when target matches;
  // automatically fall back to HTTP sendChat after 10s with the exact same client_msg_id (dedup-safe).
  const wsTarget = chatSocket && chatSocket.target;
  const wsReady = !!(chatSocket && chatSocket.ws && chatSocket.ws.readyState === WebSocket.OPEN && wsTarget
    && (!wsTarget.conversationId || wsTarget.conversationId === conversationId)
    && (!wsTarget.pid || wsTarget.pid === pid));
  if (wsReady && chatSocket.sendPrompt({ clientMsgId: opt.localId, text: finalText, mode })) {
    if (pendingWsSends.size >= MAX_PENDING_WS_SENDS) {
      const oldestKey = pendingWsSends.keys().next().value;
      if (oldestKey !== undefined) clearPendingWsSend(oldestKey);
    }
    const timer = setTimeout(() => {
      const rec = clearPendingWsSend(opt.localId);
      if (!rec || rec.gen !== activeSocketGen) return;
      const still = store.active.optimistic.find(x => x.localId === opt.localId && x.status === 'sending');
      if (still) {
        sendPromptViaHttpFallback(still, rec.gen, rec.pid, rec.conversationId, rec.finalText, rec.mode);
      }
    }, WS_SEND_FALLBACK_TIMEOUT_MS);
    pendingWsSends.set(opt.localId, { timer, gen, pid, conversationId, finalText, mode, opt });
    return;
  }

  await sendPromptViaHttpFallback(opt, gen, pid, conversationId, finalText, mode);
}

async function handlePrimaryAction(forceMode = '') {
  if (store.activeRoundtable && store.activeRoundtable.roundtable_id) return;
  if (voiceDictationCtrl && voiceDictationCtrl.isActive()) return;
  const a = store.active;
  if (primaryActionInFlight || a.rootConversationId) return;

  const rawText = composerInput.value.trim();
  const cmdText = normalizeLeadingSlashInput(rawText);
  const hasImgs = store.ui.pendingImages.length > 0;
  const hasLocalPaths = store.ui.pendingLocalPaths.length > 0;
  const pendingQuote = getActivePendingQuote();
  const hasQuote = !!pendingQuote;
  const hasRichMeta = hasImgs || hasLocalPaths || hasQuote;

  // Highest-priority /btw interception: bypasses isRunning queueing and boundPid <= 0 read-only restriction.
  if (!hasRichMeta && /^\/btw(?:$|\s[\s\S]*)/i.test(cmdText) && (a.conversationId || a.boundPid > 0)) {
    const btwQuestion = cmdText.replace(/^\/btw\s*/i, '').trim();
    clearDraftLocallyAndRemote(rawText);
    closeSuggest();
    openBtwDrawer({ initialQuestion: btwQuestion });
    return;
  }

  if (a.boundPid <= 0 || store.ui.uploadingImages) return;

  const hasSendable = rawText.length > 0 || hasImgs || hasLocalPaths;
  const isRunning = getActiveMainRunState(a) === 'running';

  // Block sending if an active (non-expired) directory trust confirmation card is pending
  if (a.pendingAuthPrompt && isAuthPromptExpired(a.pendingAuthPrompt)) {
    a.pendingAuthPrompt = null;
    renderPendingCards();
  }
  if (
    a.pendingAuthPrompt &&
    a.pendingAuthPrompt.kind === 'tui_confirm' &&
    !isAuthPromptExpired(a.pendingAuthPrompt) &&
    (hasSendable || forceMode)
  ) {
    showToast('请先处理上方的目录信任确认卡');
    return;
  }

  // Running + empty -> Stop (Ctrl+C)
  if (!forceMode && isRunning && !hasSendable) {
    primaryActionInFlight = true;
    try {
      await sendChat({ pid: a.boundPid, conversationId: a.conversationId, control: 'ctrl_c' });
      showToast('已发送中断信号 (Ctrl+C)');
    } catch (e) {
      showToast('中断失败：' + e.message);
    } finally {
      primaryActionInFlight = false;
    }
    return;
  }

  if (!hasSendable) return;

  // Direct cross-host send when prompt begins with verified `@<paired_host>/<session> <text>` (no attachments).
  if (!hasRichMeta && !forceMode) {
    const directFed = parseDirectCrossHostCommand(rawText, store.fed.hosts);
    if (directFed) {
      await dispatchDirectCrossHostSend(directFed, { queueIfBusy: false, tier: 'read_only' });
      return;
    }
  }

  // Handle /rename directly via title modal (skip when attaching images/local paths/quote)
  if (!hasRichMeta && /^\/rename\b/i.test(cmdText)) {
    const arg = cmdText.replace(/^\/rename\s*/i, '').trim();
    if (arg && a.conversationId) {
      primaryActionInFlight = true;
      try {
        await updateTitle({ conversationId: a.conversationId, title: arg });
        clearDraftLocallyAndRemote(rawText);
        showToast('已更新标题');
        refreshConversationsList(false, { tabsOnly: false });
      } catch (e) {
        showToast('修改失败：' + e.message);
      } finally {
        primaryActionInFlight = false;
      }
      return;
    }
    openTitleModal();
    return;
  }

  // Confirm dangerous slash commands (/clear, /new, /exit), including when a quote is attached.
  const isDangerSlashCmd = !hasImgs && !hasLocalPaths && /^\/(clear|new|exit)\b/i.test(cmdText);
  if (isDangerSlashCmd) {
    const cmdName = cmdText.split(/\s+/)[0];
    const ok = await openConfirmDialog({
      title: '确认执行命令',
      message: '确认执行命令 ' + cmdName + ' 吗？',
      confirmText: '确认执行',
      danger: true
    });
    if (!ok) return;
    if (/^\/clear\b/i.test(cmdText) && a.conversationId) {
      deleteChatSnapshotCache(store, a.conversationId);
      a.snapshotCacheInvalidated = true;
    }
  }

  const isBareInteractive = !hasRichMeta && /^\/(model|resume|config)\s*$/i.test(cmdText);
  const effectivePromptText = (!hasImgs && !hasLocalPaths && rawText.startsWith('\uFF0F') && /^\/[a-zA-Z0-9_-]+/.test(cmdText))
    ? cmdText
    : rawText;
  const effectiveMode = forceMode || (isRunning && composerRunSendMode === 'steer' ? 'steer' : '');
  const reqOpenSeq = openSessionSeq;
  const savedLocalPaths = store.ui.pendingLocalPaths.slice();

  // Hold re-entrancy lock across async upload/build until composer is cleared and dispatch starts,
  // preventing rapid double-click / Enter bursts from submitting the same prompt twice.
  primaryActionInFlight = true;
  let finalText;
  try {
    try {
      finalText = await buildFinalPromptWithUploads(effectivePromptText, pendingQuote, reqOpenSeq);
    } catch (e) {
      if (isActiveComposerSession(reqOpenSeq)) {
        showToast('图片上传失败：' + e.message);
      }
      return;
    }
    if (finalText === null || !isActiveComposerSession(reqOpenSeq)) return;

    clearDraftLocallyAndRemote(rawText);
    clearPendingImages({ skipSidebar: true });
    clearPendingLocalPaths({ skipSidebar: true });
    clearActivePendingQuote();
    closeSuggest();
    if (effectiveMode === 'steer') {
      composerRunSendMode = 'queue';
    }
    updateComposerButtons();
    renderSidebar();

    if (effectiveMode === 'steer') {
      const steerPromise = sendPromptNow(finalText, 'steer');
      primaryActionInFlight = false;
      await steerPromise;
      return;
    }
    if (isRunning && effectiveMode !== 'direct') {
      try {
        const resp = await queueAdd({ pid: a.boundPid, conversationId: a.conversationId, text: finalText });
        if (!isActiveComposerSession(reqOpenSeq)) return;
        if (resp && Array.isArray(resp.queued_prompts)) {
          a.queuedPrompts = resp.queued_prompts;
          renderQueueTray();
        }
        showToast('已加入待发送队列');
      } catch (e) {
        if (!isActiveComposerSession(reqOpenSeq)) return;
        showToast('入队失败：' + e.message);
        refillComposerFromSerializedMessage(finalText);
        if (pendingQuote) setActivePendingQuote(pendingQuote);
        if (savedLocalPaths.length) {
          clearPendingLocalPaths();
          addLocalPathEntries(savedLocalPaths);
        }
        autoGrowComposer();
        updateComposerButtons();
        scheduleDraftSync();
      }
      return;
    }

    const sendPromise = sendPromptNow(finalText, '');
    primaryActionInFlight = false;
    await sendPromise;
    const termPid = activeTerminalPid();
    if (isBareInteractive && isActiveComposerSession(reqOpenSeq) && termPid > 0) {
      if (window.innerWidth >= 768) {
        showToast('已发送交互命令，已在右侧打开实时终端');
        openWorkbench('term');
      } else {
        showToast('已发送交互命令，正在切至终端界面...');
        setTimeout(() => openTerminalUrl(termPid), 350);
      }
    }
  } finally {
    primaryActionInFlight = false;
  }
}

// Slash (/) and Mention (@) completion
function cancelFedStage2Suggest() {
  if (fedStage2DebounceTimer) {
    clearTimeout(fedStage2DebounceTimer);
    fedStage2DebounceTimer = null;
  }
  fedStage2ReqSeq++;
  suggestState.fedStage2 = null;
}

function closeSuggest() {
  cancelFedStage2Suggest();
  suggestState.open = false;
  suggestState.atTab = 'session';
  suggestState.items = [];
  suggestTray.classList.add('hidden');
  suggestTray.innerHTML = '';
}

function renderSuggest() {
  if (!suggestState.open) {
    suggestTray.classList.add('hidden');
    return;
  }
  suggestTray.innerHTML = renderSuggestTrayHtml(suggestState);
  suggestTray.classList.remove('hidden');
  const activeEl = suggestTray.querySelector('.suggest-item.active');
  if (activeEl && typeof activeEl.scrollIntoView === 'function') {
    activeEl.scrollIntoView({ block: 'nearest' });
  }
}

function ensureBuiltinBtwCommand(list) {
  const arr = Array.isArray(list) ? list : [];
  if (arr.some(c => c && String(c.command || '').toLowerCase() === '/btw')) return arr;
  return [BUILTIN_BTW_COMMAND, ...arr];
}

async function getCommandsForActive() {
  const prov = store.active.provider || 'agy';
  const cwd = store.active.cwd || '';
  const key = prov + '|' + cwd;
  const cached = commandsCache.get(key);
  if (cached && Date.now() - cached.at < 60000) return cached.commands;
  try {
    const resp = await fetchCommands(prov, cwd, false);
    const rawCmds = (resp && Array.isArray(resp.commands) && resp.commands.length) ? resp.commands : BUILTIN_FALLBACK_COMMANDS;
    const cmds = ensureBuiltinBtwCommand(rawCmds);
    setBoundedMap(commandsCache, key, { at: Date.now(), commands: cmds }, 200);
    return cmds;
  } catch {
    return BUILTIN_FALLBACK_COMMANDS;
  }
}

async function updateSuggestFromInput() {
  const val = composerInput.value;
  const pos = composerInput.selectionStart || 0;
  const before = val.slice(0, pos);
  const normalizedBefore = normalizeLeadingSlashInput(before);

  // 1. Slash command completion (must start at beginning of input; supports ASCII '/' and full-width '／')
  if (normalizedBefore.startsWith('/') && !normalizedBefore.includes('\n')) {
    const parts = normalizedBefore.split(/\s+/);
    const cmds = await getCommandsForActive();
    if (parts.length === 1) {
      const q = parts[0].toLowerCase();
      const matched = cmds.filter(c =>
        (c.command || '').toLowerCase().includes(q) || (c.description || '').toLowerCase().includes(q)
      ).slice(0, 20);
      suggestState.open = true;
      suggestState.mode = 'slash';
      suggestState.tokenStart = 0;
      suggestState.tokenEnd = pos;
      suggestState.title = '斜杠命令与 Skill（↑↓ 选择，Tab/Enter 补全）';
      suggestState.emptyText = '无匹配命令';
      suggestState.activeIndex = 0;
      suggestState.items = matched.map(c => ({
        label: c.command,
        desc: c.description || c.title || '',
        badge: c.category === 'skill' ? 'Skill' : (c.interactive_tui ? 'TUI' : '命令'),
        insert: c.command + (c.needs_args || (c.args && c.args.length) ? ' ' : ''),
        raw: c
      }));
      renderSuggest();
      return;
    }
    // Stage 2 / Stage 3 argument completion
    const cmdObj = cmds.find(c => (c.command || '').toLowerCase() === parts[0].toLowerCase());
    if (cmdObj && Array.isArray(cmdObj.args) && cmdObj.args.length > 0) {
      let opts = cmdObj.args;
      let prefixText = parts[0] + ' ';
      let argQuery = parts[1] || '';
      if (parts.length >= 3) {
        const sub = opts.find(o => o.value.toLowerCase() === parts[1].toLowerCase());
        if (sub && Array.isArray(sub.next_args) && sub.next_args.length > 0) {
          opts = sub.next_args;
          prefixText = parts[0] + ' ' + parts[1] + ' ';
          argQuery = parts[2] || '';
        } else {
          closeSuggest();
          return;
        }
      }
      const lowArg = argQuery.toLowerCase();
      const matchedArgs = opts.filter(o =>
        o.value.toLowerCase().includes(lowArg) || (o.description || '').toLowerCase().includes(lowArg)
      ).slice(0, 20);
      suggestState.open = true;
      suggestState.mode = 'slash';
      suggestState.tokenStart = 0;
      suggestState.tokenEnd = pos;
      suggestState.title = cmdObj.command + ' 参数补全';
      suggestState.emptyText = '无匹配参数';
      suggestState.activeIndex = 0;
      suggestState.items = matchedArgs.map(o => ({
        label: o.value,
        desc: o.description || o.title || '',
        badge: o.next_args && o.next_args.length ? '子项' : '参数',
        insert: prefixText + o.value + ' '
      }));
      renderSuggest();
      return;
    }
    closeSuggest();
    return;
  }

  // 2. @ Mention (active sessions OR host file paths)
  const atMatch = /(?:^|\s)@([^\s@]*)$/.exec(before);
  if (atMatch) {
    const query = atMatch[1] || '';
    const tokenStart = pos - query.length - 1;
    suggestState.open = true;
    suggestState.mode = 'at';
    suggestState.tokenStart = tokenStart;
    suggestState.tokenEnd = pos;

    // Auto-switch to file tab when query clearly looks like a path
    if (/^([/\\.]|[a-zA-Z]:[/\\])/.test(query)) {
      suggestState.atTab = 'file';
    }
    await populateAtSuggest(query);
    return;
  }

  closeSuggest();
}

async function populateAtSuggest(query) {
  if (suggestState.atTab === 'file') {
    cancelFedStage2Suggest();
    const cwd = store.active.cwd || '';
    let absQ = query;
    if (!query) {
      absQ = cwd;
    } else if (!/^([a-zA-Z]:[/\\]|\/)/.test(query) && cwd) {
      const sep = cwd.includes('\\') ? '\\' : '/';
      const cleanRel = query.replace(/^\.[/\\]/, '');
      absQ = cwd.replace(/[/\\]+$/, '') + sep + cleanRel;
    }
    try {
      const resp = await completeFsPath(absQ, 'all', 25);
      const entries = (resp && Array.isArray(resp.entries)) ? resp.entries : [];
      suggestState.title = '电脑路径补全 · ' + (resp && resp.base_dir ? resp.base_dir : cwd || '~');
      suggestState.emptyText = '该目录下无匹配文件';
      suggestState.activeIndex = 0;
      suggestState.items = entries.map(e => ({
        label: e.name,
        desc: e.path,
        badge: e.is_dir ? '目录' : formatFileSize(e.size),
        insert: e.path + (e.is_dir ? (resp.sep || '/') : ' '),
        keepOpen: !!e.is_dir
      }));
      renderSuggest();
    } catch {
      suggestState.items = [];
      suggestState.emptyText = '路径补全暂不可用';
      renderSuggest();
    }
    return;
  }

  // Active agent sessions prioritized by alias/mentionLabel match > shortId match > title match, then urgency.
  // Stage 2 cross-host completion when query contains '/': ONLY triggers if left segment matches a locally paired host
  // (zero false positives on npm packages like @types/node or @babel/core).
  const slashIdx = String(query || '').indexOf('/');
  if (slashIdx >= 0) {
    const seg1 = String(query || '').slice(0, slashIdx);
    const seg2 = String(query || '').slice(slashIdx + 1).trim().toLowerCase();
    const matchedHost = matchPairedCrossHost(seg1, store.fed.hosts);
    if (!matchedHost || store.fed.lockdown) {
      closeSuggest();
      return;
    }
    await populateFedStage2Suggest(matchedHost, seg2, false);
    return;
  }
  cancelFedStage2Suggest();

  // Brand-new unprompted live Agent tabs (has_agy && !conversation_id) are included via their
  // title-derived mention_label (never raw PIDs).
  // Equal-relevance tie-breaker prioritizes idle Agents first: idle(0) -> waiting(1) -> running(2) -> needs_review(3) -> error(4).
  const rawQ = String(query || '').trim().toLowerCase();
  const cleanQ = rawQ.replace(/^[@#]+/, '');
  const activeCid = String(store.active.rootConversationId || store.active.conversationId || '');
  const activePid = Number(store.active.rootBoundPid || store.active.boundPid || 0);
  const RESERVED_ALIASES = new Set(['all', 'self', 'here', 'everyone', 'list', 'set', 'show', 'get', 'clear']);
  const GENERIC_SHELL_TITLES = new Set([
    'pwsh', 'powershell', 'windows powershell', 'cmd', 'command prompt',
    'bash', 'zsh', 'sh', 'fish', 'dash', 'ksh', 'tcsh',
    'wt', 'windows terminal', 'mintty', 'terminal'
  ]);

  const isGenericBlankTitle = raw => {
    let s = cleanDisplayTitle(raw || '').toLowerCase()
      .replace(/^(administrator|管理员):\s*/i, '')
      .trim()
      .replace(/^-+/, '');
    if (!s) return true;
    const base = s.replace(/[\\/]+$/, '').split(/[\\/]/).pop() || s;
    const noExe = base.replace(/\.exe$/i, '');
    return GENERIC_SHELL_TITLES.has(noExe) || GENERIC_SHELL_TITLES.has(s.replace(/\.exe$/i, ''));
  };

  const fallbackBlankMentionLabel = t => {
    const provMap = { agy: 'AGY', antigravity: 'AGY', 'agy-desktop': 'AGY', claude: 'Claude', codex: 'Codex', pi: 'Pi' };
    const cleanRaw = raw => {
      let s = cleanDisplayTitle(raw || '');
      if (!s) return '';
      if (/^[a-zA-Z]:[\\/]/.test(s) || s.startsWith('/') || s.startsWith('~/') || s.includes('\\')) {
        const parts = s.replace(/[\\/]+$/, '').split(/[\\/]/);
        s = parts[parts.length - 1] || s;
      }
      const out = [];
      let pendingSep = false;
      let lastAscii = false;
      for (const ch of s) {
        const isAllowed = /[\p{L}\p{N}_-]/u.test(ch);
        if (isAllowed) {
          const isAscii = ch.codePointAt(0) < 0x80;
          if (pendingSep && out.length > 0 && lastAscii && isAscii && out[out.length - 1] !== '-' && out[out.length - 1] !== '_') {
            if (out.length + 2 > 16) break;
            out.push('-');
          } else if (out.length >= 16) {
            break;
          }
          out.push(ch);
          pendingSep = false;
          lastAscii = isAscii;
          if (out.length >= 16) break;
        } else if (out.length > 0) {
          pendingSep = true;
        }
      }
      const norm = out.join('').replace(/^[-_]+|[-_]+$/g, '');
      if (!norm || /^\d+$/.test(norm) || /^[0-9a-f]{4}$/i.test(norm) || RESERVED_ALIASES.has(norm.toLowerCase())) {
        return '';
      }
      return norm;
    };
    if (!isGenericBlankTitle(t.title)) {
      const fromTitle = cleanRaw(t.title);
      if (fromTitle) return fromTitle;
    }
    const fromCwd = cleanRaw(t.cwd);
    if (fromCwd) return fromCwd;
    return provMap[String(t.provider || '').toLowerCase()] || '新会话';
  };

  const getBlankMentionLabel = t => {
    if (t.conversation_id || String(t.alias || '').trim()) return '';
    return String(t.mention_label || '').trim() || fallbackBlankMentionLabel(t);
  };

  const matchScore = t => {
    const aliasLow = String(t.alias || '').trim().toLowerCase();
    const mentionLow = getBlankMentionLabel(t).toLowerCase();
    const sc = shortConvId(t.conversation_id).toLowerCase();
    const scBare = sc.replace(/^#/, '');
    const titleLow = String(t.title || '').toLowerCase();
    const cwdLow = String(t.cwd || '').toLowerCase();
    if (!cleanQ) {
      return 0;
    }
    if (aliasLow && (aliasLow === cleanQ || aliasLow.startsWith(cleanQ))) return 0;
    if (mentionLow && !rawQ.startsWith('#') && (mentionLow === cleanQ || mentionLow.startsWith(cleanQ))) return 0;
    if (aliasLow && aliasLow.includes(cleanQ)) return 1;
    if (mentionLow && !rawQ.startsWith('#') && mentionLow.includes(cleanQ)) return 1;
    if (sc && (sc.includes(rawQ) || scBare.includes(cleanQ))) return 2;
    if (titleLow.includes(cleanQ)) return 3;
    if (cwdLow.includes(cleanQ)) return 4;
    return -1;
  };

  const candidates = store.tabs
    .filter(t => {
      if (!t.has_agy) return false;
      const cid = String(t.conversation_id || '');
      const pid = Number(t.wt_pid || 0);
      if (!cid) {
        if (pid <= 0 || isAStudioVirtualPid(pid) || String(t.provider || '').toLowerCase() === 'astudio') {
          return false;
        }
      }
      if (cid && activeCid && cid === activeCid) return false;
      if (activePid > 0 && pid > 0 && pid === activePid) return false;
      return true;
    })
    .map(t => ({ tab: t, score: matchScore(t) }))
    .filter(x => x.score >= 0)
    .sort((a, b) => {
      if (a.score !== b.score) return a.score - b.score;
      const stateDiff = getAtSuggestStateRank(a.tab.run_state) - getAtSuggestStateRank(b.tab.run_state);
      if (stateDiff !== 0) return stateDiff;
      const aAlias = String(a.tab.alias || '').trim() ? 0 : 1;
      const bAlias = String(b.tab.alias || '').trim() ? 0 : 1;
      if (aAlias !== bAlias) return aAlias - bAlias;
      const aConv = a.tab.conversation_id ? 0 : 1;
      const bConv = b.tab.conversation_id ? 0 : 1;
      return aConv - bConv;
    })
    .map(x => x.tab);

  const localItems = candidates.map(t => {
    const isBlank = !t.conversation_id;
    const sc = shortConvId(t.conversation_id);
    const alias = String(t.alias || '').trim();
    const mentionLabel = isBlank ? getBlankMentionLabel(t) : '';
    const title = cleanDisplayTitle(t.title) || mentionLabel || '新对话';
    const shortId = sc || (alias ? '待对话' : ('@' + mentionLabel));
    const desc = isBlank
      ? ('待首轮对话' + (t.cwd ? (' · ' + t.cwd) : ''))
      : (t.cwd || ('PID ' + t.wt_pid));
    const insert = alias
      ? ('@' + alias + ' ')
      : (sc ? ('@' + sc + ' ') : ('@' + mentionLabel + ' '));
    return {
      kind: 'session',
      groupLabel: (store.fed.hosts && store.fed.hosts.length > 0) ? '本机会话' : '',
      conversationId: t.conversation_id || '',
      wtPid: Number(t.wt_pid || 0),
      alias,
      shortId,
      title,
      role: t.role || null,
      runState: t.run_state || 'idle',
      label: (alias ? ('@' + alias + ' · ') : '') + shortId + ' · ' + title,
      desc,
      insert
    };
  });

  // Group 2: Locally paired cross-host peers (only when pairedHosts.length > 0)
  const fedHostItems = [];
  const pairedHosts = Array.isArray(store.fed.hosts) ? store.fed.hosts : [];
  for (const h of pairedHosts) {
    if (!h || !h.handle) continue;
    const hLow = String(h.handle).toLowerCase();
    const lLow = String(h.host_label || '').toLowerCase();
    const nLow = String(h.node_id || '').toLowerCase();
    if (cleanQ && !hLow.includes(cleanQ) && !lLow.includes(cleanQ) && !nLow.startsWith(cleanQ)) continue;
    const st = describeFedHostStatus(h);
    fedHostItems.push({
      kind: 'fed_host',
      groupLabel: '跨机主机（已配对）',
      groupBadge: store.fed.lockdown ? '急停生效中' : '',
      handle: h.handle,
      hostLabel: h.host_label || '',
      dotCls: st.dotCls,
      statusCls: st.cls,
      statusLabel: st.shortLabel,
      disabled: !!store.fed.lockdown,
      insert: '@' + h.handle + '/',
      keepOpen: true
    });
  }

  suggestState.title = pairedHosts.length > 0
    ? '提及活跃会话或跨机主机（@host/alias）'
    : '提及活跃会话（匹配 @别名 / #短码 / 标题）';
  suggestState.emptyText = '当前无匹配会话或已配对主机';
  suggestState.activeIndex = 0;
  suggestState.items = [...localItems, ...fedHostItems];
  renderSuggest();
}

function refreshOpenAtSuggestIfNeeded() {
  if (!suggestState.open || suggestState.mode !== 'at' || suggestState.atTab !== 'session' || suggestState.fedStage2) {
    return;
  }
  let changed = false;
  for (const it of suggestState.items) {
    if (!it || it.kind !== 'session') continue;
    const tab = store.tabs.find(t =>
      (it.conversationId && t.conversation_id === it.conversationId) ||
      (it.wtPid > 0 && Number(t.wt_pid || 0) === it.wtPid)
    );
    if (!tab) continue;
    const nextState = tab.run_state || 'idle';
    if (it.runState !== nextState) {
      it.runState = nextState;
      changed = true;
    }
    const nextRole = tab.role || null;
    if (roleSummarySig(it.role) !== roleSummarySig(nextRole)) {
      it.role = nextRole;
      changed = true;
    }
  }
  if (changed) renderSuggest();
}

function applySuggestItem(idx) {
  const it = suggestState.items[idx];
  if (!it || it.disabled) return;
  const val = composerInput.value;
  const next = val.slice(0, suggestState.tokenStart) + it.insert + val.slice(suggestState.tokenEnd);
  composerInput.value = next;
  const caret = suggestState.tokenStart + it.insert.length;
  composerInput.setSelectionRange(caret, caret);
  autoGrowComposer();
  updateComposerButtons();
  scheduleDraftSync();
  composerInput.focus();
  if (it.keepOpen) {
    updateSuggestFromInput();
  } else {
    closeSuggest();
  }
}

// Hybrid /btw Side-Channel Drawer (in-memory LRU cache, max 8 sessions, max 6 turns history)
const MAX_BTW_SESSIONS = 8;
const MAX_BTW_HISTORY_TURNS = 6;
const MAX_BTW_STORED_TURNS = 20;
const btwSessionCache = new Map(); // key ("conv:<cid>" | "pid:<pid>") -> { key, conversationId, pid, meta, turns }
let btwDrawerEl = null;
let btwOpen = false;
let btwActiveKey = '';
let btwAbortCtrl = null;
let btwStreamSeq = 0;
let btwRenderRaf = 0;
let btwComposing = false;
let btwAutoScroll = true;

function btwSessionKeyFor(conversationId = '', pid = 0) {
  const cid = String(conversationId || '').trim();
  if (cid) return 'conv:' + cid;
  const nPid = Number(pid || 0);
  if (nPid > 0) return 'pid:' + nPid;
  return '';
}

function getOrCreateBtwSession({ conversationId = '', pid = 0 } = {}) {
  const key = btwSessionKeyFor(conversationId, pid);
  if (!key) return null;
  let entry = btwSessionCache.get(key);
  if (entry) {
    btwSessionCache.delete(key);
    if (conversationId) entry.conversationId = conversationId;
    if (pid > 0) entry.pid = Number(pid);
    btwSessionCache.set(key, entry);
    return entry;
  }
  while (btwSessionCache.size >= MAX_BTW_SESSIONS) {
    const oldestKey = btwSessionCache.keys().next().value;
    if (oldestKey === undefined) break;
    btwSessionCache.delete(oldestKey);
  }
  entry = {
    key,
    conversationId: String(conversationId || '').trim(),
    pid: Number(pid || 0),
    meta: null,
    turns: []
  };
  btwSessionCache.set(key, entry);
  return entry;
}

function migrateBtwCacheKey(oldPid, newConversationId) {
  const oldKey = btwSessionKeyFor('', oldPid);
  const newKey = btwSessionKeyFor(newConversationId, 0);
  if (!oldKey || !newKey || oldKey === newKey) return;
  const existing = btwSessionCache.get(oldKey);
  if (!existing) return;
  btwSessionCache.delete(oldKey);
  existing.key = newKey;
  existing.conversationId = newConversationId;
  if (!btwSessionCache.has(newKey)) {
    btwSessionCache.set(newKey, existing);
  }
  if (btwActiveKey === oldKey) {
    btwActiveKey = newKey;
  }
}

function isBtwDrawerOpen() {
  return btwOpen && !!btwDrawerEl && !btwDrawerEl.classList.contains('hidden');
}

function ensureBtwDrawerEl() {
  if (btwDrawerEl) return btwDrawerEl;
  const el = document.createElement('div');
  el.id = 'btwDrawerRoot';
  el.className = 'btw-drawer hidden';
  el.setAttribute('role', 'dialog');
  el.setAttribute('aria-label', '旁路提问 /btw');
  el.innerHTML = ''
    + '<div class="btw-card">'
    + '<div class="btw-head">'
    + '<div class="btw-head-left">'
    + '<span class="btw-title">旁路提问<code>/btw</code></span>'
    + '<span class="btw-mode-badge hidden" id="btwModeBadge"></span>'
    + '</div>'
    + '<div class="btw-head-actions">'
    + '<button type="button" class="mini-btn" id="btnBtwClear" title="清空当前会话的旁路记录">清空</button>'
    + '<button type="button" class="mini-btn" id="btnBtwClose" title="关闭 (Esc)" aria-label="关闭旁路提问">×</button>'
    + '</div>'
    + '</div>'
    + '<div class="btw-fallback-note hidden" id="btwFallbackNote">原生响应超时，已切旁路回答</div>'
    + '<div class="btw-messages" id="btwMessages"></div>'
    + '<div class="btw-footer">'
    + '<textarea class="btw-input" id="btwInput" rows="1" placeholder="输入旁路问题...（Enter 发送，Shift+Enter 换行）"></textarea>'
    + '<button type="button" class="btw-send-btn" id="btnBtwAction">发送</button>'
    + '</div>'
    + '</div>';
  document.body.appendChild(el);
  btwDrawerEl = el;

  const msgEl = el.querySelector('#btwMessages');
  const inputEl = el.querySelector('#btwInput');
  const actionBtn = el.querySelector('#btnBtwAction');
  const clearBtn = el.querySelector('#btnBtwClear');
  const closeBtn = el.querySelector('#btnBtwClose');

  const autoGrowBtwInput = () => {
    inputEl.style.height = 'auto';
    inputEl.style.height = Math.min(120, Math.max(36, inputEl.scrollHeight)) + 'px';
  };

  msgEl.addEventListener('scroll', () => {
    btwAutoScroll = (msgEl.scrollHeight - msgEl.clientHeight - msgEl.scrollTop) <= 48;
  });

  msgEl.onclick = e => {
    const copyCodeBtn = e.target.closest('[data-act="copy-code"]');
    if (copyCodeBtn) {
      const codeEl = copyCodeBtn.closest('.md-code-card')?.querySelector('pre code');
      if (codeEl) copyText(codeEl.textContent || '', '已复制代码', copyCodeBtn);
      return;
    }
    const actBtn = e.target.closest('[data-btw-act]');
    if (!actBtn) return;
    const act = actBtn.dataset.btwAct;
    const turnId = actBtn.dataset.btwTurn || '';
    const entry = btwActiveKey ? btwSessionCache.get(btwActiveKey) : null;
    if (!entry) return;
    const turn = entry.turns.find(t => t.id === turnId);
    if (!turn) return;

    if (act === 'copy') {
      if (turn.answer) copyText(turn.answer, '已复制', actBtn);
    } else if (act === 'quote') {
      if (!turn.answer) return;
      setActivePendingQuote({
        seq: 0,
        role: 'AI 助手（/btw）',
        text: turn.answer,
        isSelection: false
      });
      closeBtwDrawer();
      if (store.active.boundPid > 0 && !store.active.rootConversationId) {
        composerInput.focus();
      } else {
        showToast('已暂存引用，恢复会话后可发送');
      }
    } else if (act === 'retry') {
      if (btwAbortCtrl) return;
      const q = turn.question;
      entry.turns = entry.turns.filter(t => t.id !== turnId);
      submitBtwQuestion(q);
    }
  };

  inputEl.addEventListener('compositionstart', () => { btwComposing = true; });
  inputEl.addEventListener('compositionend', () => {
    btwComposing = false;
    autoGrowBtwInput();
    syncBtwFooterControls();
  });
  inputEl.oninput = e => {
    if (e && e.isComposing) return;
    autoGrowBtwInput();
    syncBtwFooterControls();
  };
  inputEl.onkeydown = e => {
    if (e.isComposing || e.keyCode === 229 || btwComposing) return;
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      if (btwAbortCtrl) return;
      const q = inputEl.value.trim();
      if (!q) return;
      inputEl.value = '';
      autoGrowBtwInput();
      submitBtwQuestion(q);
    } else if (e.key === 'Escape') {
      e.preventDefault();
      closeBtwDrawer();
    }
  };

  actionBtn.onclick = () => {
    if (btwAbortCtrl) {
      abortBtwStream();
      return;
    }
    const q = inputEl.value.trim();
    if (!q) return;
    inputEl.value = '';
    autoGrowBtwInput();
    submitBtwQuestion(q);
  };

  clearBtn.onclick = () => {
    abortBtwStream();
    const entry = btwActiveKey ? btwSessionCache.get(btwActiveKey) : null;
    if (entry) {
      entry.turns = [];
      entry.meta = null;
    }
    renderBtwDrawer();
    inputEl.focus();
  };

  closeBtn.onclick = () => closeBtwDrawer();
  return el;
}

function syncBtwFooterControls() {
  if (!btwDrawerEl) return;
  const inputEl = btwDrawerEl.querySelector('#btwInput');
  const actionBtn = btwDrawerEl.querySelector('#btnBtwAction');
  const clearBtn = btwDrawerEl.querySelector('#btnBtwClear');
  const entry = btwActiveKey ? btwSessionCache.get(btwActiveKey) : null;
  const isStreaming = !!btwAbortCtrl;
  if (actionBtn) {
    if (isStreaming) {
      actionBtn.textContent = '停止';
      actionBtn.classList.add('stop');
      actionBtn.disabled = false;
    } else {
      actionBtn.textContent = '发送';
      actionBtn.classList.remove('stop');
      actionBtn.disabled = !inputEl || !inputEl.value.trim();
    }
  }
  if (clearBtn) {
    clearBtn.disabled = !entry || (entry.turns.length === 0 && !entry.meta);
  }
}

function scheduleBtwRender() {
  if (btwRenderRaf) return;
  btwRenderRaf = requestAnimationFrame(() => {
    btwRenderRaf = 0;
    renderBtwDrawer();
  });
}

function renderBtwDrawer() {
  if (!btwDrawerEl || !btwOpen) return;
  const badgeEl = btwDrawerEl.querySelector('#btwModeBadge');
  const fallbackEl = btwDrawerEl.querySelector('#btwFallbackNote');
  const msgEl = btwDrawerEl.querySelector('#btwMessages');
  const entry = btwActiveKey ? btwSessionCache.get(btwActiveKey) : null;
  const meta = entry && entry.meta;
  const isStreaming = !!btwAbortCtrl;

  if (badgeEl) {
    if (meta && (meta.mode === 'native_agy' || meta.mode === 'native')) {
      badgeEl.className = 'btw-mode-badge native';
      badgeEl.innerHTML = UI_SVG_BOLT + '<span>原生 /btw</span>';
      badgeEl.title = '原生 /btw 旁路透传';
    } else if (meta && meta.mode) {
      const eng = String(meta.engine || '').trim();
      badgeEl.className = 'btw-mode-badge sidecar';
      badgeEl.innerHTML = UI_SVG_CHAT + '<span>旁路问答' + escapeHtml(eng ? (' · ' + eng) : '') + '</span>';
      badgeEl.title = eng ? ('通用旁路问答引擎：' + eng) : '通用旁路问答';
    } else if (isStreaming) {
      badgeEl.className = 'btw-mode-badge pending';
      badgeEl.innerHTML = UI_SVG_RUN + '<span>连接中...</span>';
      badgeEl.title = '正在建立旁路问答流';
    } else {
      badgeEl.className = 'btw-mode-badge hidden';
      badgeEl.textContent = '';
    }
  }
  if (fallbackEl) {
    const fbReason = (meta && meta.fallback_reason) || '';
    if (fbReason === 'native_timeout') {
      fallbackEl.textContent = '原生响应超时，已切旁路回答';
      fallbackEl.classList.remove('hidden');
    } else if (fbReason === 'native_send_failed') {
      fallbackEl.textContent = '原生指令发送失败，已切旁路回答';
      fallbackEl.classList.remove('hidden');
    } else {
      fallbackEl.classList.add('hidden');
    }
  }

  const turns = (entry && entry.turns) || [];
  if (turns.length === 0) {
    msgEl.innerHTML = '<div class="btw-empty">'
      + '<div class="btw-empty-title">不打断主线 · 随时旁路提问</div>'
      + '<div>针对当前会话上下文快速提问，不写入主对话历史、不触发队列阻塞；支持最多 6 轮追问、一键复制或引用到主输入框。</div>'
      + '</div>';
  } else {
    msgEl.innerHTML = turns.map(t => {
      const isTurnStreaming = t.status === 'streaming';
      const hasAnswer = !!(t.answer && t.answer.trim());
      let bodyHtml = '';
      if (hasAnswer) {
        bodyHtml = '<div class="btw-a-body md-body">' + renderMarkdown(t.answer)
          + (isTurnStreaming ? '<span class="btw-cursor" aria-hidden="true"></span>' : '')
          + '</div>';
      } else if (isTurnStreaming) {
        bodyHtml = '<div class="btw-a-body"><span class="btw-thinking-hint">正在思考...</span><span class="btw-cursor" aria-hidden="true"></span></div>';
      }
      if (t.status === 'stopped') {
        bodyHtml += '<div class="btw-stopped-tag">' + (hasAnswer ? '已停止生成（已保留当前内容）' : '已停止生成') + '</div>';
      }
      if (t.status === 'error') {
        bodyHtml += '<div class="btw-err-box">'
          + '<span>' + escapeHtml(t.error || '旁路问答失败，请稍后重试') + '</span>'
          + '<button type="button" class="mini-btn" data-btw-act="retry" data-btw-turn="' + escapeHtml(t.id) + '">重试</button>'
          + '</div>';
      }
      let actionsHtml = '';
      if (!isTurnStreaming && hasAnswer) {
        actionsHtml = '<div class="btw-a-actions">'
          + '<button type="button" class="btw-act-btn" data-btw-act="copy" data-btw-turn="' + escapeHtml(t.id) + '">复制</button>'
          + '<button type="button" class="btw-act-btn" data-btw-act="quote" data-btw-turn="' + escapeHtml(t.id) + '">引用到主输入框</button>'
          + '</div>';
      }
      return '<div class="btw-turn" data-btw-turn-id="' + escapeHtml(t.id) + '">'
        + '<div class="btw-q-row"><div class="btw-q-bubble">' + escapeHtml(t.question) + '</div></div>'
        + '<div class="btw-a-card">' + bodyHtml + actionsHtml + '</div>'
        + '</div>';
    }).join('');
    if (btwAutoScroll) {
      msgEl.scrollTop = msgEl.scrollHeight;
    }
    requestAnimationFrame(() => syncAllSequenceCards(msgEl));
  }
  syncBtwFooterControls();
}

function abortBtwStream() {
  btwStreamSeq++;
  if (btwRenderRaf) {
    cancelAnimationFrame(btwRenderRaf);
    btwRenderRaf = 0;
  }
  if (btwAbortCtrl) {
    const ctrl = btwAbortCtrl;
    btwAbortCtrl = null;
    try { ctrl.abort(); } catch {}
  }
  const entry = btwActiveKey ? btwSessionCache.get(btwActiveKey) : null;
  if (entry) {
    for (const t of entry.turns) {
      if (t.status === 'streaming') {
        t.status = 'stopped';
      }
    }
  }
  if (btwOpen) renderBtwDrawer();
}

function closeBtwDrawer() {
  abortBtwStream();
  btwOpen = false;
  if (btwDrawerEl) {
    btwDrawerEl.classList.add('hidden');
  }
}

function openBtwDrawer({ initialQuestion = '' } = {}) {
  const a = store.active;
  const targetCid = a.rootConversationId ? '' : (a.conversationId || '');
  const targetPid = a.rootConversationId ? 0 : Number(a.boundPid || 0);
  if (!targetCid && targetPid <= 0) {
    showToast('请先选择一个会话');
    return;
  }
  const entry = getOrCreateBtwSession({ conversationId: targetCid, pid: targetPid });
  if (!entry) return;
  if (btwActiveKey && btwActiveKey !== entry.key) {
    abortBtwStream();
  }
  btwActiveKey = entry.key;
  const el = ensureBtwDrawerEl();
  btwOpen = true;
  btwAutoScroll = true;
  el.classList.remove('hidden');
  renderBtwDrawer();

  const q = String(initialQuestion || '').trim();
  if (q) {
    submitBtwQuestion(q);
  } else {
    const inputEl = el.querySelector('#btwInput');
    if (inputEl) {
      requestAnimationFrame(() => inputEl.focus());
    }
  }
}

async function submitBtwQuestion(question) {
  const q = String(question || '').trim();
  if (!q) return;
  const a = store.active;
  const targetCid = a.rootConversationId ? '' : (a.conversationId || '');
  const targetPid = a.rootConversationId ? 0 : Number(a.boundPid || 0);
  const entry = getOrCreateBtwSession({ conversationId: targetCid, pid: targetPid });
  if (!entry) return;

  abortBtwStream();
  btwActiveKey = entry.key;

  // Build up to 6 recent completed turns as side-channel context (never touches main transcript)
  const completed = entry.turns
    .filter(t => (t.status === 'done' || t.status === 'stopped') && t.answer && t.answer.trim())
    .slice(-MAX_BTW_HISTORY_TURNS);
  const history = [];
  for (const t of completed) {
    history.push({ role: 'user', content: t.question });
    history.push({ role: 'assistant', content: t.answer });
  }

  const turn = {
    id: 'btw_' + Date.now() + '_' + Math.random().toString(36).slice(2, 6),
    question: q,
    answer: '',
    status: 'streaming',
    error: '',
    meta: null
  };
  entry.turns.push(turn);
  if (entry.turns.length > MAX_BTW_STORED_TURNS) {
    entry.turns.splice(0, entry.turns.length - MAX_BTW_STORED_TURNS);
  }
  btwAutoScroll = true;

  const ctrl = new AbortController();
  btwAbortCtrl = ctrl;
  const seq = ++btwStreamSeq;
  renderBtwDrawer();

  try {
    await streamBtwAsk({
      conversationId: entry.conversationId,
      pid: entry.pid,
      question: q,
      preferMode: '',
      history,
      signal: ctrl.signal,
      onMeta(meta) {
        if (seq !== btwStreamSeq) return;
        entry.meta = meta || null;
        turn.meta = meta || null;
        scheduleBtwRender();
      },
      onDelta(data) {
        if (seq !== btwStreamSeq) return;
        const piece = (data && typeof data.text === 'string')
          ? data.text
          : ((data && typeof data.delta === 'string') ? data.delta : '');
        if (piece) {
          turn.answer += piece;
          scheduleBtwRender();
        }
      },
      onDone(data) {
        if (seq !== btwStreamSeq) return;
        if (data && typeof data === 'object') {
          if (data.mode || data.engine || data.fallback_reason) {
            entry.meta = { ...(entry.meta || {}), ...data };
            turn.meta = entry.meta;
          }
          const finalText = (typeof data.full_text === 'string' && data.full_text)
            ? data.full_text
            : ((typeof data.text === 'string' && data.text) ? data.text : '');
          if (finalText && (!turn.answer || finalText.length > turn.answer.length)) {
            turn.answer = finalText;
          }
        }
        if (turn.status === 'streaming') {
          turn.status = 'done';
        }
      },
      onError(err) {
        if (seq !== btwStreamSeq) return;
        turn.status = 'error';
        turn.error = (err && err.message) ? err.message : '旁路问答失败';
      }
    });
    if (seq !== btwStreamSeq) return;
    if (turn.status === 'streaming') {
      turn.status = 'done';
    }
  } catch (err) {
    if (seq !== btwStreamSeq) return;
    if (err && err.name === 'AbortError') {
      if (turn.status === 'streaming') turn.status = 'stopped';
    } else if (turn.status !== 'error') {
      turn.status = 'error';
      turn.error = (err && err.message) ? err.message : '旁路问答请求失败';
    }
  } finally {
    if (seq === btwStreamSeq) {
      btwAbortCtrl = null;
      if (btwRenderRaf) {
        cancelAnimationFrame(btwRenderRaf);
        btwRenderRaf = 0;
      }
      if (btwOpen) {
        renderBtwDrawer();
        const inputEl = btwDrawerEl && btwDrawerEl.querySelector('#btwInput');
        if (inputEl && turn.status !== 'streaming') {
          inputEl.focus();
        }
      }
    }
  }
}

// Popover & Modals
let activeCardMenuTarget = null;
let activeTimerPopoverKey = null;
let activeTaskPopoverKey = null;
let activePopoverOnClose = null;
let activePopoverReturnFocusEl = null;
let activeRoleFilterPopoverOpen = false;

function closePopover({ restoreFocus = false } = {}) {
  activeCardMenuTarget = null;
  activeTimerPopoverKey = null;
  activeTaskPopoverKey = null;
  const onClose = activePopoverOnClose;
  const returnFocusEl = activePopoverReturnFocusEl;
  activePopoverOnClose = null;
  activePopoverReturnFocusEl = null;
  popoverRoot.classList.add('hidden');
  popoverRoot.innerHTML = '';
  if (typeof onClose === 'function') {
    try { onClose(); } catch {}
  }
  if (restoreFocus && returnFocusEl) {
    let target = returnFocusEl;
    if (typeof returnFocusEl === 'function') {
      try { target = returnFocusEl(); } catch { target = null; }
    }
    if (target && target.isConnected && typeof target.focus === 'function') {
      try { target.focus(); } catch {}
    }
  }
  syncTimerCountdownTicker();
}

function positionPopoverMenu(menu, anchorEl, opts = {}) {
  if (!menu) return;
  const mw = menu.offsetWidth || 220;
  const mh = menu.offsetHeight || 200;
  let left;
  let top;
  if (anchorEl && typeof anchorEl.getBoundingClientRect === 'function') {
    const rect = anchorEl.getBoundingClientRect();
    const rawLeft = opts.align === 'left' ? rect.left : (rect.right - mw);
    left = Math.min(window.innerWidth - mw - 10, Math.max(10, rawLeft));
    top = rect.bottom + 6;
    if (opts.preferAbove || top + mh > window.innerHeight - 10) {
      const aboveTop = rect.top - mh - 6;
      if (aboveTop >= 10) {
        top = aboveTop;
      } else {
        top = Math.max(10, window.innerHeight - mh - 10);
      }
    }
  } else {
    const px = Number((anchorEl && anchorEl.x) || 12);
    const py = Number((anchorEl && anchorEl.y) || 12);
    left = Math.min(window.innerWidth - mw - 10, Math.max(10, px));
    top = Math.min(window.innerHeight - mh - 10, Math.max(10, py));
  }
  menu.style.left = left + 'px';
  menu.style.top = top + 'px';
}

function openPopover(anchorEl, html, opts = {}) {
  const prevOnClose = activePopoverOnClose;
  activePopoverOnClose = null;
  activePopoverReturnFocusEl = null;
  if (typeof prevOnClose === 'function') {
    try { prevOnClose(); } catch {}
  }
  activeCardMenuTarget = null;
  activeTimerPopoverKey = null;
  activeTaskPopoverKey = null;
  activePopoverOnClose = typeof opts.onClose === 'function' ? opts.onClose : null;
  activePopoverReturnFocusEl = opts.returnFocusEl || null;
  const menuCls = opts.menuClass ? ('popover-menu ' + escapeHtml(opts.menuClass)) : 'popover-menu';
  popoverRoot.innerHTML = '<div class="' + menuCls + '" id="activePopoverMenu">' + html + '</div>';
  popoverRoot.classList.remove('hidden');
  const menu = $('activePopoverMenu');
  positionPopoverMenu(menu, anchorEl, opts);
}

function openConvCardMenu(card, anchorOrPoint) {
  if (!card) return;
  const cid = card.dataset.cid || '';
  const pid = Number(card.dataset.pid || '0');
  const kind = card.dataset.kind || '';
  const pinned = card.dataset.pinned === '1';
  const isHistory = kind === 'history';
  const isTermOnly = kind === 'other';
  const isAStudio = String(cid).toLowerCase().startsWith('astudio:');
  const isPromotedAStudio = isAStudio && store.astudioPromoted.has(cid);
  const tab = !isHistory ? (store.tabs.find(t => (cid && t.conversation_id === cid) || (pid > 0 && Number(t.wt_pid || 0) === pid)) || null) : null;
  const hist = isHistory && cid ? (store.conversations.find(c => c.conversation_id === cid) || null) : null;
  const cardAlias = String((tab && tab.alias) || (hist && hist.alias) || '').trim();
  const cardShort = shortConvId(cid);
  const stateReason = String((tab && tab.state_reason) || '').trim();
  const stateSeq = Number((tab && tab.state_seq) || card.dataset.stateSeq || 0);
  const canDismiss = !isHistory && tab && tab.run_state === 'needs_review' && !isHardBlockStateReason(stateReason);

  let html = '<button type="button" class="popover-item" data-card-pop="pin">'
    + '<span class="pop-item-label">' + UI_SVG_PIN + '<span>' + (pinned ? '取消置顶' : '置顶对话') + '</span></span></button>';
  if (canDismiss) {
    html += '<button type="button" class="popover-item" data-card-pop="dismiss-state"><span>标为空闲</span></button>';
  }
  if (isAStudio && !pinned) {
    html += '<button type="button" class="popover-item" data-card-pop="' + (isPromotedAStudio ? 'astudio-demote' : 'astudio-promote') + '">'
      + '<span class="pop-item-label">' + (isPromotedAStudio ? (UI_SVG_FOLDER + '<span>收回到 AStudio 历史</span>') : '<span>↗ 移出到主列表</span>') + '</span></button>';
  }
  if (!isTermOnly) {
    html += '<button type="button" class="popover-item" data-card-pop="alias"><span class="pop-item-label">' + UI_SVG_TAG + '<span>名称与别名</span></span></button>';
    html += '<button type="button" class="popover-item" data-card-pop="role"><span class="pop-item-label">' + UI_SVG_USER + '<span>设置角色</span></span></button>';
    if (!isHistory) {
      if (remoteWebState.active) {
        html += '<button type="button" class="popover-item is-restricted-disabled" disabled title="' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '">'
          + '<span>跨机接入设置</span><span class="popover-sub-hint">' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '</span></button>';
      } else {
        html += '<button type="button" class="popover-item" data-card-pop="fed-expose"><span>跨机接入设置</span></button>';
      }
    }
    if (cardAlias) {
      html += '<button type="button" class="popover-item" data-card-pop="copy-alias"><span>复制别名 ' + escapeHtml('@' + cardAlias) + '</span></button>';
    } else if (cardShort) {
      html += '<button type="button" class="popover-item" data-card-pop="copy-short"><span>复制短码 ' + escapeHtml(cardShort) + '</span></button>';
    }
    if (isAStudio) {
      html += '<button type="button" class="popover-item" data-card-pop="astudio-model"><span>切换 AStudio 模型 / 权限</span></button>';
    }
    html += '<button type="button" class="popover-item" data-card-pop="monitor"><span>查看该会话任务</span></button>'
      + '<button type="button" class="popover-item" data-card-pop="new-tab"><span>↗ 在新标签页打开</span></button>';
  }
  if (!isHistory && pid > 0 && !isAStudio) {
    const isWinHost = String((store.host && store.host.os) || '').toLowerCase() === 'windows';
    if (isWinHost) {
      const label = (tab && tab.headless) ? '在电脑终端显示（后台）' : '在电脑终端显示';
      if (remoteWebState.active) {
        html += '<button type="button" class="popover-item is-restricted-disabled" disabled title="' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '">'
          + '<span>' + label + '</span><span class="popover-sub-hint">' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '</span></button>';
      } else {
        html += '<button type="button" class="popover-item" data-card-pop="open-desktop"><span>' + label + '</span></button>';
      }
    }
    html += '<div class="popover-sep"></div>'
      + '<button type="button" class="popover-item danger" data-card-pop="close-tab"><span>× 关闭电脑终端标签</span></button>';
  } else if (isHistory && cid) {
    html += '<div class="popover-sep"></div>'
      + '<button type="button" class="popover-item" data-card-pop="hide-hist"><span>标记完成并收起</span></button>';
  }
  openPopover(anchorOrPoint, html);
  activeCardMenuTarget = { cid, pid, kind, pinned, alias: cardAlias, short: cardShort, stateSeq };
}

async function runConvCardAction(act, ctx) {
  if (!act || !ctx) return;
  const { cid, pid, pinned, alias, short, stateSeq } = ctx;
  if (act === 'pin') {
    const nextPin = !pinned;
    try {
      await setPin({ conversationId: cid, pid, pinned: nextPin });
      await refreshConversationsList(false);
      showToast(nextPin ? '已置顶' : '已取消置顶');
    } catch (err) { showToast('置顶失败：' + err.message); }
  } else if (act === 'dismiss-state') {
    await handleDismissState({ conversationId: cid, wtPid: pid, seq: stateSeq || 0 });
  } else if (act === 'copy-alias' && alias) {
    copyText('@' + alias, '已复制会话别名 @' + alias);
  } else if (act === 'copy-short' && short) {
    copyText(short, '已复制会话短码 ' + short);
  } else if (act === 'astudio-promote' && cid) {
    store.astudioPromoted.add(cid);
    persistAStudioPromoted(store);
    renderSidebar();
    showToast('已移出到主列表');
  } else if (act === 'astudio-demote' && cid) {
    store.astudioPromoted.delete(cid);
    persistAStudioPromoted(store);
    renderSidebar();
    showToast('已收回到 AStudio 历史');
  } else if (act === 'astudio-model' && cid) {
    openAStudioModelModal(cid);
  } else if (act === 'alias') {
    openTitleModalForTarget({ conversationId: cid, pid, focusField: 'alias' });
  } else if (act === 'role') {
    openRoleModalForTarget({ conversationId: cid, pid });
  } else if (act === 'fed-expose') {
    openFedExposureForTarget({ conversationId: cid, pid });
  } else if (act === 'monitor') {
    await openConversation({ conversationId: cid, pid, includeSeq: 0 });
    if (!workbenchOpen || workbenchTab !== 'monitor') {
      openWorkbench('monitor');
    }
  } else if (act === 'new-tab') {
    const sp = new URLSearchParams();
    if (cid) sp.set('conv', cid);
    if (pid > 0) sp.set('pid', String(pid));
    window.open('/?' + sp.toString(), '_blank', 'noopener');
  } else if (act === 'open-desktop' && pid > 0) {
    try {
      await openSessionInDesktopTerminal(pid);
      showToast('已在电脑终端中打开（关闭标签不影响后台会话）');
    } catch (err) { showToast('打开电脑终端失败：' + err.message); }
  } else if (act === 'close-tab' && pid > 0) {
    const ok = await openConfirmDialog({
      title: '关闭电脑终端标签',
      message: '确认关闭电脑终端标签 (PID ' + pid + ') 吗？\n\n仅结束终端进程，对话历史记录会完整保留。',
      confirmText: '关闭终端',
      danger: true
    });
    if (!ok) return;
    try {
      await closeSession(pid);
      deletePendingAttachmentKey('pid:' + pid);
      showToast('已关闭终端标签');
      if (pureTermMode && store.active.boundPid === pid) {
        leavePureTerminalToWelcome();
      }
      await refreshConversationsList(false);
    } catch (err) { showToast('关闭失败：' + err.message); }
  } else if (act === 'hide-hist' && cid) {
    store.hiddenHistory.add(cid);
    persistHiddenHistory(store);
    deleteChatSnapshotCache(store, cid);
    if (store.active.conversationId === cid) {
      store.active.snapshotCacheInvalidated = true;
    }
    renderSidebar();
    showToast('已收起该历史对话');
  }
}

let modalPrevFocusEl = null;
let modalTrapHandler = null;
let confirmPrevFocusEl = null;
let confirmTrapHandler = null;
let confirmResolver = null;

function closeConfirmDialog(result = false) {
  if (confirmTrapHandler && confirmRoot) {
    confirmRoot.removeEventListener('keydown', confirmTrapHandler);
    confirmTrapHandler = null;
  }
  if (confirmRoot) {
    confirmRoot.classList.add('hidden');
    confirmRoot.innerHTML = '';
    confirmRoot.onclick = null;
  }
  const resolver = confirmResolver;
  confirmResolver = null;
  const prev = confirmPrevFocusEl;
  confirmPrevFocusEl = null;
  if (prev && prev.isConnected && typeof prev.focus === 'function') {
    try { prev.focus(); } catch {}
  }
  if (resolver) resolver(!!result);
}

function openConfirmDialog({
  title = '请确认',
  message = '',
  confirmText = '确认',
  cancelText = '取消',
  danger = false
}) {
  if (!confirmRoot) return Promise.resolve(false);
  if (confirmResolver) closeConfirmDialog(false);
  confirmPrevFocusEl = document.activeElement;
  return new Promise(resolve => {
    confirmResolver = resolve;
    const confirmBtnCls = danger ? 'btn-danger-solid' : 'btn-primary';
    confirmRoot.innerHTML = '<div class="modal-card confirm-card" role="alertdialog" aria-modal="true" aria-labelledby="confirmTitleText" aria-describedby="confirmMsgText" tabindex="-1">'
      + '<div class="modal-head"><span id="confirmTitleText">' + escapeHtml(title) + '</span>'
      + '<button type="button" class="mini-btn" id="btnCloseConfirm" aria-label="关闭确认弹窗">×</button></div>'
      + '<div class="modal-body"><div class="confirm-msg" id="confirmMsgText">' + escapeHtml(message) + '</div></div>'
      + '<div class="modal-foot">'
      + '<button type="button" class="btn-secondary" id="btnConfirmCancel">' + escapeHtml(cancelText) + '</button>'
      + '<button type="button" class="' + confirmBtnCls + '" id="btnConfirmOk">' + escapeHtml(confirmText) + '</button>'
      + '</div></div>';
    confirmRoot.classList.remove('hidden');

    const btnClose = confirmRoot.querySelector('#btnCloseConfirm');
    const btnCancel = confirmRoot.querySelector('#btnConfirmCancel');
    const btnOk = confirmRoot.querySelector('#btnConfirmOk');
    const dialog = confirmRoot.querySelector('.confirm-card');
    if (btnClose) btnClose.onclick = () => closeConfirmDialog(false);
    if (btnCancel) btnCancel.onclick = () => closeConfirmDialog(false);
    if (btnOk) btnOk.onclick = () => closeConfirmDialog(true);
    confirmRoot.onclick = e => {
      if (e.target === confirmRoot) closeConfirmDialog(false);
    };

    confirmTrapHandler = e => {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        closeConfirmDialog(false);
        return;
      }
      if (e.key !== 'Tab') return;
      const focusables = getFocusableElements(dialog || confirmRoot);
      if (!focusables.length) {
        e.preventDefault();
        if (dialog) dialog.focus();
        return;
      }
      const first = focusables[0];
      const last = focusables[focusables.length - 1];
      if (e.shiftKey && (document.activeElement === first || !(dialog || confirmRoot).contains(document.activeElement))) {
        e.preventDefault();
        last.focus();
      } else if (!e.shiftKey && (document.activeElement === last || !(dialog || confirmRoot).contains(document.activeElement))) {
        e.preventDefault();
        first.focus();
      }
    };
    confirmRoot.addEventListener('keydown', confirmTrapHandler);

    if (danger && btnCancel) btnCancel.focus();
    else if (btnOk) btnOk.focus();
    else if (dialog) dialog.focus();
  });
}

function getFocusableElements(container) {
  if (!container) return [];
  const sel = 'button:not([disabled]), [href], input:not([disabled]):not([type="hidden"]), textarea:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])';
  return Array.from(container.querySelectorAll(sel)).filter(el => el.offsetParent !== null && !el.closest('.hidden'));
}

function closeModal() {
  if (modalTrapHandler) {
    modalRoot.removeEventListener('keydown', modalTrapHandler);
    modalTrapHandler = null;
  }
  if (typeof modalRoot._shareClose === 'function') {
    const fn = modalRoot._shareClose;
    modalRoot._shareClose = null;
    try { fn(); } catch {}
  }
  modalRoot.classList.add('hidden');
  modalRoot.innerHTML = '';
  const prev = modalPrevFocusEl;
  modalPrevFocusEl = null;
  if (prev && prev.isConnected && typeof prev.focus === 'function') {
    try { prev.focus(); } catch {}
  }
}

function openModal({ title, subtitle = '', bodyHtml, footHtml = '', wide = false, cardClass = '', footClass = '', returnFocusEl = null, onMount = null }) {
  clearToasts();
  if (popoverRoot && !popoverRoot.classList.contains('hidden')) {
    closePopover();
  }
  const wasHidden = modalRoot.classList.contains('hidden');
  const savedPrev = returnFocusEl || (wasHidden ? document.activeElement : modalPrevFocusEl);
  if (typeof modalRoot._shareClose === 'function' || modalTrapHandler) {
    modalPrevFocusEl = null;
    closeModal();
  }
  modalPrevFocusEl = savedPrev;
  const cardClasses = ['modal-card'];
  if (wide) cardClasses.push('wide');
  if (cardClass) cardClasses.push(cardClass);
  const footClasses = ['modal-foot'];
  if (footClass) footClasses.push(footClass);
  const headTitleHtml = subtitle
    ? '<div class="modal-head-stack"><span id="modalTitleText">' + escapeHtml(title) + '</span>'
      + '<span class="modal-head-sub">' + escapeHtml(subtitle) + '</span></div>'
    : '<span id="modalTitleText">' + escapeHtml(title) + '</span>';
  modalRoot.innerHTML = '<div class="' + cardClasses.join(' ') + '" role="dialog" aria-modal="true" aria-labelledby="modalTitleText" tabindex="-1">'
    + '<div class="modal-head">' + headTitleHtml
    + '<button type="button" class="mini-btn" id="btnCloseModal" aria-label="关闭弹窗">×</button></div>'
    + '<div class="modal-body">' + bodyHtml + '</div>'
    + (footHtml ? '<div class="' + footClasses.join(' ') + '">' + footHtml + '</div>' : '')
    + '</div>';
  modalRoot.classList.remove('hidden');
  $('btnCloseModal').onclick = closeModal;

  modalTrapHandler = e => {
    if (e.key !== 'Tab') return;
    const dialog = modalRoot.querySelector('.modal-card') || modalRoot;
    const focusables = getFocusableElements(dialog);
    if (!focusables.length) {
      e.preventDefault();
      dialog.focus();
      return;
    }
    const first = focusables[0];
    const last = focusables[focusables.length - 1];
    if (e.shiftKey && (document.activeElement === first || !dialog.contains(document.activeElement))) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && (document.activeElement === last || !dialog.contains(document.activeElement))) {
      e.preventDefault();
      first.focus();
    }
  };
  modalRoot.addEventListener('keydown', modalTrapHandler);

  if (onMount) onMount(modalRoot);
  if (!modalRoot.contains(document.activeElement)) {
    const dialog = modalRoot.querySelector('.modal-card') || modalRoot;
    const focusables = getFocusableElements(dialog);
    if (focusables.length) focusables[0].focus();
    else dialog.focus();
  }
}

// Lightbox with zoom/pan, multi-image gallery switching, localhost-aware actions, and strict Blob URL lifecycle.
function revokeLightboxBlob() {
  if (lightboxState.abortCtrl) {
    try { lightboxState.abortCtrl.abort(); } catch {}
    lightboxState.abortCtrl = null;
  }
  if (lightboxState.blobUrl) {
    try { URL.revokeObjectURL(lightboxState.blobUrl); } catch {}
    lightboxState.blobUrl = '';
  }
}

let lightboxPrevFocusEl = null;
let lightboxTrapHandler = null;
let lightboxResizeHandler = null;

function bindLightboxFocusTrap() {
  if (lightboxTrapHandler) {
    lightboxRoot.removeEventListener('keydown', lightboxTrapHandler);
    lightboxTrapHandler = null;
  }
  if (lightboxResizeHandler) {
    window.removeEventListener('resize', lightboxResizeHandler);
    lightboxResizeHandler = null;
  }
  lightboxResizeHandler = () => {
    if (!lightboxState.open || !lightboxState.natW) return;
    computeLightboxFitSize();
    lightboxState.scale = Math.min(getLightboxMaxScale(), lightboxState.scale);
    if (lightboxState.scale <= 1.01) {
      lightboxState.tx = 0;
      lightboxState.ty = 0;
    }
    applyLightboxTransform();
  };
  window.addEventListener('resize', lightboxResizeHandler);
  lightboxRoot.setAttribute('role', 'dialog');
  lightboxRoot.setAttribute('aria-modal', 'true');
  lightboxRoot.setAttribute('aria-label', '图片预览');
  lightboxRoot.setAttribute('tabindex', '-1');

  lightboxTrapHandler = e => {
    if (e.key !== 'Tab') return;
    const focusables = getFocusableElements(lightboxRoot);
    if (!focusables.length) {
      e.preventDefault();
      lightboxRoot.focus();
      return;
    }
    const first = focusables[0];
    const last = focusables[focusables.length - 1];
    if (e.shiftKey && (document.activeElement === first || !lightboxRoot.contains(document.activeElement))) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && (document.activeElement === last || !lightboxRoot.contains(document.activeElement))) {
      e.preventDefault();
      first.focus();
    }
  };
  lightboxRoot.addEventListener('keydown', lightboxTrapHandler);

  const initFocus = lightboxRoot.querySelector('#btnCloseLightbox')
    || lightboxRoot.querySelector('#lbCloseTop')
    || getFocusableElements(lightboxRoot)[0]
    || lightboxRoot;
  if (initFocus && typeof initFocus.focus === 'function') {
    try { initFocus.focus(); } catch {}
  }
}

function closeLightbox({ restoreFocus = true } = {}) {
  revokeLightboxBlob();
  if (lightboxTrapHandler) {
    lightboxRoot.removeEventListener('keydown', lightboxTrapHandler);
    lightboxTrapHandler = null;
  }
  if (lightboxResizeHandler) {
    window.removeEventListener('resize', lightboxResizeHandler);
    lightboxResizeHandler = null;
  }
  lightboxState.open = false;
  lightboxState.kind = 'image';
  lightboxState.items = [];
  lightboxState.index = 0;
  lightboxState.scale = 1;
  lightboxState.tx = 0;
  lightboxState.ty = 0;
  lightboxState.natW = 0;
  lightboxState.natH = 0;
  lightboxState.fitW = 0;
  lightboxState.fitH = 0;
  lightboxState.dragging = false;
  lightboxState.dragDownOnStage = false;
  lightboxState.seqSource = '';
  lightboxState.seqDiagram = null;
  lightboxState.seqLayout = null;
  lightboxState.seqIsDark = false;
  lightboxState.seqThemeManual = false;
  lightboxState.seqView = 'diagram';
  lightboxState.seqExportBusy = false;
  lightboxRoot.classList.add('hidden');
  lightboxRoot.removeAttribute('role');
  lightboxRoot.removeAttribute('aria-modal');
  lightboxRoot.removeAttribute('aria-label');
  lightboxRoot.removeAttribute('tabindex');
  lightboxRoot.innerHTML = '';
  if (restoreFocus) {
    const prev = lightboxPrevFocusEl;
    lightboxPrevFocusEl = null;
    if (prev && prev.isConnected && typeof prev.focus === 'function') {
      try { prev.focus(); } catch {}
    }
  }
}

function computeLightboxFitSize() {
  const stage = lightboxRoot.querySelector('#lbStage');
  const natW = lightboxState.natW;
  const natH = lightboxState.natH;
  if (!stage || !natW || !natH) {
    lightboxState.fitW = 0;
    lightboxState.fitH = 0;
    return;
  }
  const cs = window.getComputedStyle(stage);
  const padX = (parseFloat(cs.paddingLeft) || 0) + (parseFloat(cs.paddingRight) || 0);
  const padY = (parseFloat(cs.paddingTop) || 0) + (parseFloat(cs.paddingBottom) || 0);
  const availW = Math.max(64, stage.clientWidth - padX);
  const availH = Math.max(64, stage.clientHeight - padY);
  const ratio = Math.min(1, availW / natW, availH / natH);
  lightboxState.fitW = Math.max(1, natW * ratio);
  lightboxState.fitH = Math.max(1, natH * ratio);
}

function getLightboxMaxScale() {
  if (lightboxState.kind === 'sequence') {
    return 6;
  }
  const natW = lightboxState.natW;
  const fitW = lightboxState.fitW;
  const actual = (natW > 0 && fitW > 0) ? (natW / fitW) : 1;
  return Math.min(24, Math.max(8, actual * 3));
}

function applyLightboxTransform() {
  const targetEl = lightboxState.kind === 'sequence'
    ? lightboxRoot.querySelector('#lbSeqFrame')
    : lightboxRoot.querySelector('#lbImg');
  const stage = lightboxRoot.querySelector('#lbStage');
  const pctBtn = lightboxRoot.querySelector('#lbZoomPct');
  const actualBtn = lightboxRoot.querySelector('#lbZoomActual');
  const zoomed = lightboxState.scale > 1.01;
  if (targetEl) {
    if (lightboxState.fitW > 0 && lightboxState.fitH > 0) {
      const dispW = Math.max(1, Math.round(lightboxState.fitW * lightboxState.scale));
      const dispH = Math.max(1, Math.round(lightboxState.fitH * lightboxState.scale));
      targetEl.style.width = dispW + 'px';
      targetEl.style.height = dispH + 'px';
    } else {
      targetEl.style.width = '';
      targetEl.style.height = '';
    }
    // Use layout dimensions for crisp native-pixel/vector scaling and translate-only for panning,
    // avoiding Chromium/Edge GPU-layer upscaling blur from transform: scale().
    targetEl.style.transform = (lightboxState.tx !== 0 || lightboxState.ty !== 0)
      ? ('translate(' + Math.round(lightboxState.tx) + 'px, ' + Math.round(lightboxState.ty) + 'px)')
      : 'none';
    targetEl.classList.toggle('zoomed', zoomed);
  }
  if (stage) {
    stage.classList.toggle('zoomed', zoomed);
    stage.classList.toggle('dragging', lightboxState.dragging);
  }
  if (pctBtn) {
    pctBtn.textContent = Math.round(lightboxState.scale * 100) + '%';
  }
  if (actualBtn) {
    const target = (lightboxState.natW > 0 && lightboxState.fitW > 0)
      ? (lightboxState.natW / lightboxState.fitW)
      : 1;
    const atActual = target > 1.05 && Math.abs(lightboxState.scale - target) < Math.max(0.08, target * 0.04);
    actualBtn.classList.toggle('active', atActual);
  }
}

function resetLightboxTransform() {
  lightboxState.scale = 1;
  lightboxState.tx = 0;
  lightboxState.ty = 0;
  applyLightboxTransform();
}

function setLightboxZoom(nextScale, pivotClientX = null, pivotClientY = null) {
  const maxScale = getLightboxMaxScale();
  const clamped = Math.min(maxScale, Math.max(0.25, nextScale));
  const stage = lightboxRoot.querySelector('#lbStage');
  const prevScale = lightboxState.scale;
  if (stage && pivotClientX !== null && pivotClientY !== null && clamped > 1.01) {
    const rect = stage.getBoundingClientRect();
    const ox = pivotClientX - (rect.left + rect.width / 2);
    const oy = pivotClientY - (rect.top + rect.height / 2);
    const ratio = clamped / prevScale;
    lightboxState.tx = ox - (ox - lightboxState.tx) * ratio;
    lightboxState.ty = oy - (oy - lightboxState.ty) * ratio;
  }
  lightboxState.scale = clamped;
  if (clamped <= 1.01) {
    lightboxState.tx = 0;
    lightboxState.ty = 0;
  }
  applyLightboxTransform();
}

function zoomLightboxBy(factor, pivotClientX = null, pivotClientY = null) {
  setLightboxZoom(lightboxState.scale * factor, pivotClientX, pivotClientY);
}

function toggleLightboxActualSize() {
  const targetEl = lightboxState.kind === 'sequence'
    ? lightboxRoot.querySelector('#lbSeqFrame')
    : lightboxRoot.querySelector('#lbImg');
  if (!targetEl || !lightboxState.natW) return;
  if (!lightboxState.fitW) computeLightboxFitSize();
  const fitW = lightboxState.fitW || lightboxState.natW;
  const target = fitW > 0 ? (lightboxState.natW / fitW) : 1;
  if (Math.abs(lightboxState.scale - target) < Math.max(0.08, target * 0.04) || target <= 1.05) {
    resetLightboxTransform();
  } else {
    setLightboxZoom(Math.min(getLightboxMaxScale(), target));
  }
}

function stepLightbox(delta) {
  if (!lightboxState.open || lightboxState.items.length <= 1) return;
  const next = lightboxState.index + delta;
  if (next < 0 || next >= lightboxState.items.length) return;
  loadLightboxIndex(next);
}

function collectConversationImages(clickedPath) {
  const list = [];
  const seen = new Set();
  const add = p => {
    const trimmed = String(p || '').trim();
    if (!trimmed) return;
    const key = trimmed.toLowerCase();
    if (seen.has(key)) return;
    seen.add(key);
    list.push({ path: trimmed, name: trimmed.replace(/^.*[/\\]/, '') });
  };
  chatMessages.querySelectorAll('[data-file-path]').forEach(el => {
    const p = el.dataset.filePath;
    if (p && (el.dataset.act === 'open-image' || isImageFilePath(p))) {
      add(p);
    }
  });
  add(clickedPath);
  const idx = list.findIndex(x => x.path.toLowerCase() === String(clickedPath || '').trim().toLowerCase());
  return { items: list, index: idx >= 0 ? idx : 0 };
}

function renderLightboxShell() {
  const multi = lightboxState.items.length > 1;
  const isLocal = isLocalHostClient();
  const hasServerPath = lightboxState.items.some(x => !!x.path);
  lightboxRoot.innerHTML = ''
    + '<button type="button" class="lb-close-top" id="lbCloseTop" title="关闭 (Esc)">×</button>'
    + (multi ? '<button type="button" class="lb-nav lb-prev" id="lbPrev" title="上一张 (←)">‹</button>' : '')
    + (multi ? '<button type="button" class="lb-nav lb-next" id="lbNext" title="下一张 (→)">›</button>' : '')
    + '<div class="lightbox-stage" id="lbStage">'
    + '<div class="lightbox-status" id="lbStatus">正在加载图片...</div>'
    + '<img class="lightbox-img hidden" id="lbImg" draggable="false" alt="预览">'
    + '</div>'
    + '<div class="lightbox-bar" id="lbBar">'
    + '<div class="lb-meta">'
    + (multi ? '<span class="lb-counter" id="lbCounter">1 / ' + lightboxState.items.length + '</span>' : '')
    + '<span class="lb-name" id="lbName"></span>'
    + '<span class="lb-dim" id="lbDim"></span>'
    + '</div>'
    + '<div class="lb-zoom-group">'
    + '<button type="button" class="lb-btn" id="lbZoomOut" title="缩小 (-)">−</button>'
    + '<button type="button" class="lb-btn lb-pct" id="lbZoomPct" title="重置缩放 (0)">100%</button>'
    + '<button type="button" class="lb-btn" id="lbZoomIn" title="放大 (+)">+</button>'
    + '<button type="button" class="lb-btn" id="lbZoomActual" title="1:1 原尺寸 / 适应屏幕">1:1</button>'
    + '</div>'
    + '<div class="lb-actions">'
    + (hasServerPath
      ? ('<a class="lb-btn" id="lbOpenRaw" style="text-decoration:none" href="#" target="_blank" rel="noopener noreferrer" title="在新标签页以浏览器原生模式查看原图">新标签原图</a>'
        + (isLocal
          ? '<button type="button" class="lb-btn" id="lbCopyPath" title="复制本地文件路径">复制路径</button>'
          : '<a class="lb-btn" id="lbDownload" style="text-decoration:none" href="#" download>下载原图</a>'))
      : '')
    + '<button type="button" class="lb-btn primary" id="btnCloseLightbox">关闭</button>'
    + '</div>'
    + '</div>';

  const stage = lightboxRoot.querySelector('#lbStage');
  const img = lightboxRoot.querySelector('#lbImg');
  lightboxRoot.querySelector('#lbCloseTop').onclick = closeLightbox;
  lightboxRoot.querySelector('#btnCloseLightbox').onclick = closeLightbox;
  lightboxRoot.querySelector('#lbZoomOut').onclick = () => zoomLightboxBy(0.8);
  lightboxRoot.querySelector('#lbZoomIn').onclick = () => zoomLightboxBy(1.25);
  lightboxRoot.querySelector('#lbZoomPct').onclick = resetLightboxTransform;
  lightboxRoot.querySelector('#lbZoomActual').onclick = toggleLightboxActualSize;
  const prevBtn = lightboxRoot.querySelector('#lbPrev');
  const nextBtn = lightboxRoot.querySelector('#lbNext');
  if (prevBtn) prevBtn.onclick = () => stepLightbox(-1);
  if (nextBtn) nextBtn.onclick = () => stepLightbox(1);
  const copyPathBtn = lightboxRoot.querySelector('#lbCopyPath');
  if (copyPathBtn) {
    copyPathBtn.onclick = () => {
      const cur = lightboxState.items[lightboxState.index];
      if (cur) copyText(cur.path, '已复制图片路径');
    };
  }

  // Wheel zoom around cursor
  stage.addEventListener('wheel', e => {
    if (!lightboxState.open || img.classList.contains('hidden')) return;
    e.preventDefault();
    const factor = e.deltaY < 0 ? 1.18 : (1 / 1.18);
    zoomLightboxBy(factor, e.clientX, e.clientY);
  }, { passive: false });

  // Double-click toggles fit (100%) <-> native 1:1 (or 250% for small images)
  img.addEventListener('dblclick', e => {
    e.stopPropagation();
    if (lightboxState.scale > 1.05) {
      resetLightboxTransform();
    } else {
      const actual = (lightboxState.natW > 0 && lightboxState.fitW > 0)
        ? (lightboxState.natW / lightboxState.fitW)
        : 2.5;
      const target = actual > 1.35 ? actual : 2.5;
      setLightboxZoom(Math.min(getLightboxMaxScale(), target), e.clientX, e.clientY);
    }
  });

  // Pointer drag: pan when zoomed in, or swipe prev/next when at 1x
  stage.addEventListener('pointerdown', e => {
    if (e.button !== 0) return;
    if (e.target !== img && e.target !== stage) return;
    lightboxState.dragging = true;
    lightboxState.dragMoved = false;
    lightboxState.dragDownOnStage = (e.target === stage);
    lightboxState.dragStartX = e.clientX;
    lightboxState.dragStartY = e.clientY;
    lightboxState.dragBaseTx = lightboxState.tx;
    lightboxState.dragBaseTy = lightboxState.ty;
    applyLightboxTransform();
  });
  stage.addEventListener('pointermove', e => {
    if (!lightboxState.dragging) return;
    const dx = e.clientX - lightboxState.dragStartX;
    const dy = e.clientY - lightboxState.dragStartY;
    if (!lightboxState.dragMoved && (Math.abs(dx) > 4 || Math.abs(dy) > 4)) {
      lightboxState.dragMoved = true;
      // Defer pointer capture until actual drag starts so native img dblclick works in Chromium/Edge.
      try { stage.setPointerCapture(e.pointerId); } catch {}
    }
    if (lightboxState.scale > 1.01) {
      lightboxState.tx = lightboxState.dragBaseTx + dx;
      lightboxState.ty = lightboxState.dragBaseTy + dy;
      applyLightboxTransform();
    }
  });
  const endDrag = e => {
    if (!lightboxState.dragging) return;
    const dx = e.clientX - lightboxState.dragStartX;
    const wasMoved = lightboxState.dragMoved;
    const downOnStage = lightboxState.dragDownOnStage;
    lightboxState.dragging = false;
    lightboxState.dragDownOnStage = false;
    try { stage.releasePointerCapture(e.pointerId); } catch {}
    applyLightboxTransform();
    if (lightboxState.scale <= 1.01 && lightboxState.items.length > 1 && Math.abs(dx) > 65) {
      stepLightbox(dx < 0 ? 1 : -1);
      return;
    }
    if (!wasMoved && downOnStage) {
      closeLightbox();
    }
  };
  stage.addEventListener('pointerup', endDrag);
  stage.addEventListener('pointercancel', () => {
    lightboxState.dragging = false;
    lightboxState.dragDownOnStage = false;
    applyLightboxTransform();
  });
}

async function loadLightboxIndex(idx) {
  if (!lightboxState.open) return;
  const item = lightboxState.items[idx];
  if (!item) return;
  lightboxState.index = idx;
  lightboxState.natW = 0;
  lightboxState.natH = 0;
  lightboxState.fitW = 0;
  lightboxState.fitH = 0;
  resetLightboxTransform();
  revokeLightboxBlob();

  const statusEl = lightboxRoot.querySelector('#lbStatus');
  const imgEl = lightboxRoot.querySelector('#lbImg');
  const nameEl = lightboxRoot.querySelector('#lbName');
  const dimEl = lightboxRoot.querySelector('#lbDim');
  const counterEl = lightboxRoot.querySelector('#lbCounter');
  const prevBtn = lightboxRoot.querySelector('#lbPrev');
  const nextBtn = lightboxRoot.querySelector('#lbNext');
  const dlLink = lightboxRoot.querySelector('#lbDownload');
  const openRawLink = lightboxRoot.querySelector('#lbOpenRaw');

  if (nameEl) {
    nameEl.textContent = item.name;
    nameEl.title = item.path || item.name;
  }
  if (dimEl) dimEl.textContent = '';
  if (counterEl) counterEl.textContent = (idx + 1) + ' / ' + lightboxState.items.length;
  if (prevBtn) prevBtn.disabled = idx <= 0;
  if (nextBtn) nextBtn.disabled = idx >= lightboxState.items.length - 1;
  if (dlLink) dlLink.href = item.path ? fileDownloadUrl(item.path) : '#';
  if (openRawLink) {
    openRawLink.href = item.path ? fileInlineUrl(item.path) : '#';
    openRawLink.classList.toggle('hidden', !item.path);
  }
  if (imgEl) {
    imgEl.classList.add('hidden');
    imgEl.style.width = '';
    imgEl.style.height = '';
    imgEl.removeAttribute('src');
  }

  // Pending composer attachment: render its live in-memory objectUrl directly without
  // assigning lightboxState.blobUrl (so closing/stepping never revokes the thumbnail's URL).
  if (item.objectUrl) {
    const borrowedUrl = item.objectUrl;
    const itemSize = Number(item.size || 0);
    if (imgEl) {
      imgEl.onload = () => {
        if (!lightboxState.open || lightboxState.index !== idx || imgEl.src !== borrowedUrl) return;
        lightboxState.natW = imgEl.naturalWidth || 0;
        lightboxState.natH = imgEl.naturalHeight || 0;
        computeLightboxFitSize();
        applyLightboxTransform();
        imgEl.classList.remove('hidden');
        if (statusEl) statusEl.classList.add('hidden');
        if (dimEl && lightboxState.natW && lightboxState.natH) {
          dimEl.textContent = lightboxState.natW + '×' + lightboxState.natH
            + (itemSize > 0 ? (' · ' + formatFileSize(itemSize)) : '');
        }
      };
      imgEl.onerror = () => {
        if (!lightboxState.open || lightboxState.index !== idx) return;
        imgEl.classList.add('hidden');
        if (statusEl) {
          statusEl.classList.remove('hidden');
          statusEl.textContent = '待发送图片无法预览，请重新粘贴或选择图片。';
        }
      };
      imgEl.src = borrowedUrl;
    }
    return;
  }

  if (statusEl) {
    statusEl.classList.remove('hidden');
    statusEl.textContent = '正在加载图片...';
  }

  const ac = new AbortController();
  lightboxState.abortCtrl = ac;
  try {
    const meta = await headFile(item.path).catch(() => null);
    if (lightboxState.abortCtrl !== ac || !lightboxState.open) return;
    if (meta && meta.size > MAX_LIGHTBOX_IMAGE_BYTES) {
      if (statusEl) {
        statusEl.textContent = '图片体积较大（' + formatFileSize(meta.size) + '），超过 20 MB 站内预览上限'
          + (isLocalHostClient() ? '，可点击下方「复制路径」在本机直接打开。' : '，请点击下方「下载原图」查看。');
      }
      return;
    }
    const blob = await fetchFileBlob(item.path, ac.signal);
    if (lightboxState.abortCtrl !== ac || !lightboxState.open) return;
    const url = URL.createObjectURL(blob);
    lightboxState.blobUrl = url;
    if (imgEl) {
      imgEl.onload = () => {
        if (lightboxState.blobUrl !== url || !lightboxState.open) return;
        lightboxState.natW = imgEl.naturalWidth || 0;
        lightboxState.natH = imgEl.naturalHeight || 0;
        computeLightboxFitSize();
        applyLightboxTransform();
        imgEl.classList.remove('hidden');
        if (statusEl) statusEl.classList.add('hidden');
        if (dimEl && lightboxState.natW && lightboxState.natH) {
          dimEl.textContent = lightboxState.natW + '×' + lightboxState.natH
            + (meta && meta.size > 0 ? (' · ' + formatFileSize(meta.size)) : '');
        }
      };
      imgEl.onerror = () => {
        if (lightboxState.blobUrl !== url || !lightboxState.open) return;
        imgEl.classList.add('hidden');
        if (statusEl) {
          statusEl.classList.remove('hidden');
          statusEl.textContent = '图片无法解码，可能文件已损坏或格式不受支持。';
        }
      };
      imgEl.src = url;
    }
  } catch (e) {
    if (e && e.name === 'AbortError') return;
    if (lightboxState.abortCtrl !== ac || !lightboxState.open) return;
    if (statusEl) {
      statusEl.classList.remove('hidden');
      statusEl.textContent = '图片加载失败：' + ((e && e.message) || String(e || '未知错误'));
    }
  }
}

function openImageLightbox(filePath, explicitList = null) {
  const savedPrev = lightboxState.open ? lightboxPrevFocusEl : document.activeElement;
  closeLightbox({ restoreFocus: false });
  const gallery = explicitList && explicitList.length
    ? {
        items: explicitList.map(p => ({ path: p, name: p.replace(/^.*[/\\]/, '') })),
        index: Math.max(0, explicitList.findIndex(p => p.toLowerCase() === String(filePath || '').toLowerCase()))
      }
    : collectConversationImages(filePath);
  if (!gallery.items.length) return;
  lightboxPrevFocusEl = savedPrev;
  lightboxState.open = true;
  lightboxState.items = gallery.items;
  lightboxState.index = gallery.index;
  renderLightboxShell();
  lightboxRoot.classList.remove('hidden');
  bindLightboxFocusTrap();
  loadLightboxIndex(gallery.index);
}

function openPendingImageLightbox(imgId) {
  const imgs = store.ui.pendingImages;
  if (!imgs.length) return;
  const savedPrev = lightboxState.open ? lightboxPrevFocusEl : document.activeElement;
  closeLightbox({ restoreFocus: false });
  const items = imgs.map((img, i) => ({
    id: img.id,
    objectUrl: img.objectUrl,
    path: '',
    name: (img.file && img.file.name) || ('待发送图片 ' + (i + 1)),
    size: (img.file && img.file.size) || 0
  }));
  const idx = Math.max(0, items.findIndex(x => x.id === imgId));
  lightboxPrevFocusEl = savedPrev;
  lightboxState.open = true;
  lightboxState.kind = 'image';
  lightboxState.items = items;
  lightboxState.index = idx;
  renderLightboxShell();
  lightboxRoot.classList.remove('hidden');
  bindLightboxFocusTrap();
  loadLightboxIndex(idx);
}

// --- Native Sequence Diagram Inline Sync, Theme Sync & Fullscreen Lightbox (§2 & §4.1) ---

function isCurrentDocDark() {
  return document.documentElement.getAttribute('data-theme') === 'dark';
}

function syncSequenceScrollShadows(viewport) {
  if (!viewport) return;
  const stage = viewport.closest('.md-seq-stage');
  if (!stage) return;
  const canScroll = viewport.scrollWidth > viewport.clientWidth + 2;
  const left = stage.querySelector('.md-seq-shadow-left');
  const right = stage.querySelector('.md-seq-shadow-right');
  if (left) left.classList.toggle('visible', canScroll && viewport.scrollLeft > 2);
  if (right) right.classList.toggle('visible', canScroll && (viewport.scrollLeft + viewport.clientWidth < viewport.scrollWidth - 2));
}

function syncAllSequenceCards(root = document) {
  if (!root || typeof root.querySelectorAll !== 'function') return;
  root.querySelectorAll('.md-seq-viewport').forEach(vp => syncSequenceScrollShadows(vp));
}

function handleSequenceCardClick(e) {
  const targetEl = e && e.target;
  if (!targetEl || typeof targetEl.closest !== 'function') return false;

  const seqTabBtn = targetEl.closest('.md-seq-tab[data-seq-tab]');
  if (seqTabBtn) {
    const card = seqTabBtn.closest('.md-seq-card');
    const target = seqTabBtn.getAttribute('data-seq-tab');
    if (card && target) {
      card.setAttribute('data-seq-view', target);
      card.querySelectorAll('.md-seq-tab[data-seq-tab]').forEach(b => {
        const act = b === seqTabBtn;
        b.classList.toggle('active', act);
        b.setAttribute('aria-selected', act ? 'true' : 'false');
      });
      const stageEl = card.querySelector('.md-seq-stage');
      const srcWrap = card.querySelector('.md-seq-source-wrap');
      if (stageEl) stageEl.hidden = target !== 'diagram';
      if (srcWrap) srcWrap.hidden = target !== 'source';
      if (target === 'diagram') {
        const vp = card.querySelector('.md-seq-viewport');
        if (vp) syncSequenceScrollShadows(vp);
      }
    }
    return true;
  }

  const seqCopyBtn = targetEl.closest('.md-seq-copy-btn');
  if (seqCopyBtn) {
    const card = seqCopyBtn.closest('.md-seq-card');
    const src = card ? (card.getAttribute('data-mermaid-src') || '') : '';
    if (src) copyText(src, '已复制时序图源码', seqCopyBtn);
    return true;
  }

  const toggleSeqCardCollapse = card => {
    const vp = card && card.querySelector('.md-seq-viewport');
    const expandBtn = card && card.querySelector('.md-seq-expand-bar');
    if (!card || !vp || !expandBtn) return false;
    const expanded = expandBtn.getAttribute('data-seq-expanded') === 'true';
    const next = !expanded;
    const steps = card.getAttribute('data-seq-steps') || '';
    expandBtn.setAttribute('data-seq-expanded', next ? 'true' : 'false');
    card.classList.toggle('is-collapsed', !next);
    vp.style.maxHeight = next ? 'none' : '460px';
    expandBtn.textContent = next ? '收起 ▴\uFE0E' : ('展开完整时序图（共 ' + steps + ' 步） ▾\uFE0E');
    syncSequenceScrollShadows(vp);
    return true;
  };

  const seqExpandBtn = targetEl.closest('.md-seq-expand-bar');
  if (seqExpandBtn) {
    const card = seqExpandBtn.closest('.md-seq-card');
    if (card) toggleSeqCardCollapse(card);
    return true;
  }

  const seqFsBtn = targetEl.closest('.md-seq-fullscreen-btn');
  if (seqFsBtn) {
    const card = seqFsBtn.closest('.md-seq-card');
    const src = card ? (card.getAttribute('data-mermaid-src') || '') : '';
    if (src) openSequenceLightbox(src, seqFsBtn);
    return true;
  }

  const seqCollapsibleHeader = targetEl.closest('.md-seq-header[data-seq-collapsible="true"]');
  if (seqCollapsibleHeader && !targetEl.closest('.md-seq-actions, button, a, input')) {
    const card = seqCollapsibleHeader.closest('.md-seq-card');
    if (card && card.getAttribute('data-seq-view') !== 'source' && toggleSeqCardCollapse(card)) {
      return true;
    }
  }

  return false;
}

function makeResponsiveVectorSvg(svgHtml) {
  return String(svgHtml || '').replace(
    /<svg\b([^>]*)>/,
    (m, attrs) => '<svg' + attrs.replace(/\s+(?:width|height)="[^"]*"/g, '') + ' width="100%" height="100%">'
  );
}

function updateSequenceLightboxSvg() {
  if (!lightboxState.open || lightboxState.kind !== 'sequence' || !lightboxState.seqLayout) return;
  const frame = lightboxRoot.querySelector('#lbSeqFrame');
  const themeBtn = lightboxRoot.querySelector('#lbSeqTheme');
  if (frame) {
    const svgHtml = renderSequenceDiagramSvg(lightboxState.seqLayout, { isDark: lightboxState.seqIsDark });
    frame.innerHTML = makeResponsiveVectorSvg(svgHtml);
    frame.classList.toggle('dark', lightboxState.seqIsDark);
    frame.classList.toggle('light', !lightboxState.seqIsDark);
  }
  if (themeBtn) {
    themeBtn.textContent = lightboxState.seqIsDark ? '浅色底' : '深色底';
    themeBtn.title = lightboxState.seqIsDark ? '切换为浅色画布（便于白底导图贴进文档）' : '切换为深色画布';
  }
}

function refreshSequenceCardsTheme() {
  const isDark = isCurrentDocDark();
  document.querySelectorAll('.md-seq-card[data-seq-state="ready"]').forEach(card => {
    const src = card.getAttribute('data-mermaid-src') || '';
    const host = card.querySelector('.md-seq-svg-host');
    if (!src || !host) return;
    const parsed = parseSequenceDiagram(src, { closed: true });
    if (!parsed.ok) return;
    const layout = layoutSequenceDiagram(parsed.diagram);
    host.innerHTML = renderSequenceDiagramSvg(layout, { isDark });
    const vp = card.querySelector('.md-seq-viewport');
    if (vp) syncSequenceScrollShadows(vp);
  });
  if (lightboxState.open && lightboxState.kind === 'sequence' && !lightboxState.seqThemeManual) {
    lightboxState.seqIsDark = isDark;
    updateSequenceLightboxSvg();
  }
  if (chatMessages && chatMessages.querySelector('.peer-proto-card')) {
    renderMessages({ preserveScroll: true });
  }
}

function downloadSequenceBlob(blob, filename) {
  if (!blob) return;
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => { try { URL.revokeObjectURL(url); } catch {} }, 4000);
}

function openSequenceLightbox(source, triggerEl = null) {
  const rawSrc = String(source || '');
  const parsed = parseSequenceDiagram(rawSrc, { closed: true });
  if (!parsed.ok) {
    showToast(parsed.errorMessage || '无法预览该时序图');
    return;
  }
  const layout = layoutSequenceDiagram(parsed.diagram);
  const savedPrev = lightboxState.open ? lightboxPrevFocusEl : (triggerEl || document.activeElement);
  closeLightbox({ restoreFocus: false });

  lightboxPrevFocusEl = savedPrev;
  lightboxState.open = true;
  lightboxState.kind = 'sequence';
  lightboxState.seqSource = rawSrc;
  lightboxState.seqDiagram = parsed.diagram;
  lightboxState.seqLayout = layout;
  lightboxState.seqIsDark = isCurrentDocDark();
  lightboxState.seqThemeManual = false;
  lightboxState.seqView = 'diagram';
  lightboxState.seqExportBusy = false;
  lightboxState.natW = layout.width;
  lightboxState.natH = layout.height;
  lightboxState.scale = 1;
  lightboxState.tx = 0;
  lightboxState.ty = 0;

  const pCount = parsed.diagram.participantCount;
  const sCount = parsed.diagram.stepCount;
  const metaText = '时序图 · ' + pCount + ' 参与者 · ' + sCount + ' 步';

  lightboxRoot.innerHTML = ''
    + '<button type="button" class="lb-close-top" id="lbCloseTop" title="关闭 (Esc)" aria-label="关闭全屏预览">×</button>'
    + '<div class="lightbox-stage lb-seq-stage" id="lbStage">'
      + '<div class="lb-seq-frame ' + (lightboxState.seqIsDark ? 'dark' : 'light') + '" id="lbSeqFrame"></div>'
      + '<div class="lb-seq-source-panel hidden" id="lbSeqSourcePanel">'
        + '<pre class="lb-seq-source-pre"><code>' + escapeHtml(rawSrc) + '</code></pre>'
      + '</div>'
    + '</div>'
    + '<div class="lightbox-bar" id="lbBar">'
      + '<div class="lb-meta">'
        + '<span class="lb-name">' + escapeHtml(metaText) + '</span>'
        + '<span class="lb-dim tabular">' + Math.round(layout.width) + '×' + Math.round(layout.height) + '</span>'
      + '</div>'
      + '<div class="lb-zoom-group" id="lbSeqZoomGroup">'
        + '<button type="button" class="lb-btn" id="lbZoomOut" title="缩小 (-)">−</button>'
        + '<button type="button" class="lb-btn lb-pct" id="lbZoomPct" title="适应屏幕 (0)">100%</button>'
        + '<button type="button" class="lb-btn" id="lbZoomIn" title="放大 (+)">+</button>'
        + '<button type="button" class="lb-btn" id="lbZoomActual" title="1:1 原始尺寸 / 适应屏幕 (1)">1:1</button>'
      + '</div>'
      + '<div class="lb-actions">'
        + '<button type="button" class="lb-btn" id="lbSeqTheme">' + (lightboxState.seqIsDark ? '浅色底' : '深色底') + '</button>'
        + '<button type="button" class="lb-btn" id="lbSeqView" title="在矢量图与源码之间切换">源码</button>'
        + '<button type="button" class="lb-btn" id="lbSeqCopy">复制源码</button>'
        + '<button type="button" class="lb-btn" id="lbSeqDlSvg">下载 SVG</button>'
        + '<button type="button" class="lb-btn" id="lbSeqDlPng">下载 PNG</button>'
        + '<button type="button" class="lb-btn primary" id="btnCloseLightbox">关闭</button>'
      + '</div>'
    + '</div>';

  lightboxRoot.classList.remove('hidden');
  bindLightboxFocusTrap();
  lightboxRoot.setAttribute('aria-label', '时序图全屏预览');
  updateSequenceLightboxSvg();

  const stage = lightboxRoot.querySelector('#lbStage');
  const frame = lightboxRoot.querySelector('#lbSeqFrame');
  const srcPanel = lightboxRoot.querySelector('#lbSeqSourcePanel');
  const zoomGroup = lightboxRoot.querySelector('#lbSeqZoomGroup');
  const viewBtn = lightboxRoot.querySelector('#lbSeqView');
  const themeBtn = lightboxRoot.querySelector('#lbSeqTheme');
  const copyBtn = lightboxRoot.querySelector('#lbSeqCopy');
  const dlSvgBtn = lightboxRoot.querySelector('#lbSeqDlSvg');
  const dlPngBtn = lightboxRoot.querySelector('#lbSeqDlPng');

  computeLightboxFitSize();
  applyLightboxTransform();

  lightboxRoot.querySelector('#lbCloseTop').onclick = () => closeLightbox();
  lightboxRoot.querySelector('#btnCloseLightbox').onclick = () => closeLightbox();
  lightboxRoot.querySelector('#lbZoomOut').onclick = () => zoomLightboxBy(1 / 1.18);
  lightboxRoot.querySelector('#lbZoomIn').onclick = () => zoomLightboxBy(1.18);
  lightboxRoot.querySelector('#lbZoomPct').onclick = resetLightboxTransform;
  lightboxRoot.querySelector('#lbZoomActual').onclick = toggleLightboxActualSize;

  if (themeBtn) {
    themeBtn.onclick = () => {
      lightboxState.seqIsDark = !lightboxState.seqIsDark;
      lightboxState.seqThemeManual = true;
      updateSequenceLightboxSvg();
    };
  }
  if (viewBtn) {
    viewBtn.onclick = () => {
      const nextSrc = lightboxState.seqView !== 'source';
      lightboxState.seqView = nextSrc ? 'source' : 'diagram';
      if (frame) frame.classList.toggle('hidden', nextSrc);
      if (srcPanel) srcPanel.classList.toggle('hidden', !nextSrc);
      if (zoomGroup) zoomGroup.classList.toggle('hidden', nextSrc);
      viewBtn.textContent = nextSrc ? '图表' : '源码';
      viewBtn.classList.toggle('active', nextSrc);
      if (!nextSrc) {
        computeLightboxFitSize();
        applyLightboxTransform();
      }
    };
  }
  if (copyBtn) {
    copyBtn.onclick = () => copyText(lightboxState.seqSource, '已复制时序图源码', copyBtn);
  }
  if (dlSvgBtn) {
    dlSvgBtn.onclick = () => {
      const blob = exportSequenceSvgBlob(lightboxState.seqDiagram, { isDark: lightboxState.seqIsDark });
      if (!blob) {
        showToast('导出 SVG 失败');
        return;
      }
      downloadSequenceBlob(blob, 'iflyterm-sequence-' + (lightboxState.seqIsDark ? 'dark' : 'light') + '.svg');
      showToast('已下载 SVG 时序图');
    };
  }
  if (dlPngBtn) {
    dlPngBtn.onclick = async () => {
      if (lightboxState.seqExportBusy) return;
      lightboxState.seqExportBusy = true;
      dlPngBtn.disabled = true;
      const origTxt = dlPngBtn.textContent;
      dlPngBtn.textContent = '导出中...';
      try {
        const blob = await exportSequencePngBlob(lightboxState.seqDiagram, { isDark: lightboxState.seqIsDark, scale: 2 });
        if (!blob) throw new Error('画布渲染失败');
        downloadSequenceBlob(blob, 'iflyterm-sequence-' + (lightboxState.seqIsDark ? 'dark' : 'light') + '@2x.png');
        showToast('已下载 2x 高清 PNG');
      } catch (err) {
        showToast('导出 PNG 失败：' + ((err && err.message) || '未知错误'));
      } finally {
        lightboxState.seqExportBusy = false;
        if (dlPngBtn.isConnected) {
          dlPngBtn.disabled = false;
          dlPngBtn.textContent = origTxt;
        }
      }
    };
  }

  // Wheel zoom around cursor (0.25x ~ 6.0x)
  stage.addEventListener('wheel', e => {
    if (!lightboxState.open || lightboxState.kind !== 'sequence' || lightboxState.seqView !== 'diagram') return;
    e.preventDefault();
    const factor = e.deltaY < 0 ? 1.18 : (1 / 1.18);
    zoomLightboxBy(factor, e.clientX, e.clientY);
  }, { passive: false });

  // Double-click toggles Fit <-> 1:1 (or 2.0x for smaller diagrams) around click pivot
  frame.addEventListener('dblclick', e => {
    e.stopPropagation();
    if (lightboxState.scale > 1.05) {
      resetLightboxTransform();
    } else {
      const actual = (lightboxState.natW > 0 && lightboxState.fitW > 0)
        ? (lightboxState.natW / lightboxState.fitW)
        : 2.0;
      const target = actual > 1.35 ? actual : 2.0;
      setLightboxZoom(Math.min(getLightboxMaxScale(), target), e.clientX, e.clientY);
    }
  });

  // Pointer drag panning + two-finger pinch zoom (defer setPointerCapture until 4px move to protect dblclick)
  const activePointers = new Map();
  let pinchBaseDist = 0;
  let pinchBaseScale = 1;
  let wasPinching = false;

  const getPinchMetrics = () => {
    const pts = Array.from(activePointers.values());
    if (pts.length < 2) return null;
    const dx = pts[1].x - pts[0].x;
    const dy = pts[1].y - pts[0].y;
    return {
      dist: Math.hypot(dx, dy),
      midX: (pts[0].x + pts[1].x) * 0.5,
      midY: (pts[0].y + pts[1].y) * 0.5
    };
  };

  stage.addEventListener('pointerdown', e => {
    if (e.button !== 0 || lightboxState.seqView !== 'diagram') return;
    if (e.target !== stage && !frame.contains(e.target)) return;
    activePointers.set(e.pointerId, { x: e.clientX, y: e.clientY });
    if (activePointers.size >= 2) {
      const m = getPinchMetrics();
      if (m && m.dist > 4) {
        pinchBaseDist = m.dist;
        pinchBaseScale = lightboxState.scale;
        wasPinching = true;
        lightboxState.dragging = false;
        lightboxState.dragDownOnStage = false;
      }
      try { stage.setPointerCapture(e.pointerId); } catch {}
      applyLightboxTransform();
      return;
    }
    wasPinching = false;
    lightboxState.dragging = true;
    lightboxState.dragMoved = false;
    lightboxState.dragDownOnStage = (e.target === stage);
    lightboxState.dragStartX = e.clientX;
    lightboxState.dragStartY = e.clientY;
    lightboxState.dragBaseTx = lightboxState.tx;
    lightboxState.dragBaseTy = lightboxState.ty;
    applyLightboxTransform();
  });
  stage.addEventListener('pointermove', e => {
    if (activePointers.has(e.pointerId)) {
      activePointers.set(e.pointerId, { x: e.clientX, y: e.clientY });
    }
    if (activePointers.size >= 2 && pinchBaseDist > 4 && lightboxState.seqView === 'diagram') {
      const m = getPinchMetrics();
      if (m && m.dist > 4) {
        const nextScale = pinchBaseScale * (m.dist / pinchBaseDist);
        setLightboxZoom(nextScale, m.midX, m.midY);
      }
      return;
    }
    if (!lightboxState.dragging) return;
    const dx = e.clientX - lightboxState.dragStartX;
    const dy = e.clientY - lightboxState.dragStartY;
    if (!lightboxState.dragMoved && (Math.abs(dx) > 4 || Math.abs(dy) > 4)) {
      lightboxState.dragMoved = true;
      try { stage.setPointerCapture(e.pointerId); } catch {}
    }
    if (lightboxState.scale > 1.01) {
      lightboxState.tx = lightboxState.dragBaseTx + dx;
      lightboxState.ty = lightboxState.dragBaseTy + dy;
      applyLightboxTransform();
    }
  });
  const endSeqDrag = e => {
    activePointers.delete(e.pointerId);
    try { stage.releasePointerCapture(e.pointerId); } catch {}
    if (wasPinching) {
      if (activePointers.size < 2) {
        pinchBaseDist = 0;
        if (activePointers.size === 0) wasPinching = false;
      }
      lightboxState.dragging = false;
      lightboxState.dragDownOnStage = false;
      applyLightboxTransform();
      return;
    }
    if (!lightboxState.dragging) return;
    const wasMoved = lightboxState.dragMoved;
    const downOnStage = lightboxState.dragDownOnStage;
    lightboxState.dragging = false;
    lightboxState.dragDownOnStage = false;
    applyLightboxTransform();
    if (!wasMoved && downOnStage && lightboxState.scale <= 1.01) {
      closeLightbox();
    }
  };
  const cancelSeqDrag = e => {
    activePointers.delete(e.pointerId);
    try { stage.releasePointerCapture(e.pointerId); } catch {}
    if (activePointers.size < 2) {
      pinchBaseDist = 0;
      if (activePointers.size === 0) wasPinching = false;
    }
    lightboxState.dragging = false;
    lightboxState.dragMoved = false;
    lightboxState.dragDownOnStage = false;
    applyLightboxTransform();
  };
  stage.addEventListener('pointerup', endSeqDrag);
  stage.addEventListener('pointercancel', cancelSeqDrag);
}

function isAStudioUiAvailable() {
  if (store.host.astudioAvailable) return true;
  return (store.tabs || []).some(isAStudioItem) || (store.conversations || []).some(isAStudioItem);
}

// Custom Resume Modal (Module A: per-session CWD & launch command/args memory)
function openCustomResumeModal({ conversationId = '', defaultCwd = '' } = {}) {
  const cid = String(conversationId || store.active.conversationId || '').trim();
  if (!cid) return;
  const tab = store.tabs.find(t => t.conversation_id === cid) || null;
  const hist = store.conversations.find(c => c.conversation_id === cid) || null;
  const rawProv = (tab && tab.provider) || (hist && hist.provider) || (cid === store.active.conversationId ? store.active.provider : '') || '';
  if (isAStudioItem({ provider: rawProv, conversation_id: cid })) return;

  const targetProv = normalizeResumeProvider(rawProv, cid);
  const defaultProvCmd = defaultCmdForResumeProvider(targetProv);
  const meta = getResumeMetaForConversation(cid);
  const initialLocked = !!(meta && (meta.resume_locked || meta.resume_cmd_source === 'manual' || meta.resume_cwd_source === 'manual'));
  const origSessionCwd = (meta && meta.resume_cwd) || (tab && tab.cwd) || (hist && hist.cwd) || (cid === store.active.conversationId ? store.active.cwd : '') || '';
  const nonLockedHistCwd = (hist && hist.cwd && !sameNormalizedDir(hist.cwd, meta && meta.resume_cwd)) ? hist.cwd : '';
  const compatFallback = findCompatibleFallbackLaunch(targetProv);

  const hasServerCmd = !!(meta && meta.resume_cmd);
  const initCmd = hasServerCmd
    ? meta.resume_cmd
    : (compatFallback.command || defaultProvCmd);
  const initArgs = hasServerCmd
    ? (meta.resume_args || '')
    : (compatFallback.command ? compatFallback.args : '');
  const initCwd = String(defaultCwd || origSessionCwd || '').trim();

  const presets = getResumePresetsForProvider(targetProv);
  const PRESET_ICONS = {
    agy: '/assets/web/icons/agy.svg',
    agxy: '/assets/web/icons/agy.svg',
    agx: '/assets/web/icons/agy.svg',
    claude: '/assets/web/icons/claude.svg',
    codex: '/assets/web/icons/codex.svg',
    pi: '/assets/web/icons/pi.svg'
  };
  const presetSet = new Set(presets.map(p => p.toLowerCase()));
  const compatRecent = (Array.isArray(store.recentLaunches) ? store.recentLaunches : [])
    .filter(r => r && r.command && isLaunchCmdCompatibleWithProvider(r.command, targetProv))
    .filter(r => {
      const cmdLow = String(r.command || '').trim().toLowerCase();
      const argsTrim = String(r.args || '').trim();
      return !(presetSet.has(cmdLow) && !argsTrim);
    })
    .slice(0, 3);

  const renderPresetChip = p => {
    const iconSrc = Object.prototype.hasOwnProperty.call(PRESET_ICONS, p) ? PRESET_ICONS[p] : '';
    const iconHtml = iconSrc
      ? '<img class="prov-icon chip-prov-icon" src="' + iconSrc + '" alt="" aria-hidden="true" width="14" height="14" decoding="async">'
      : '';
    return '<button type="button" class="chip-btn resume-preset-chip" data-preset="' + escapeHtml(p) + '" aria-pressed="false">'
      + iconHtml
      + '<span>' + escapeHtml(p) + '</span>'
      + '<span class="resume-chip-check" aria-hidden="true">✓</span>'
      + '</button>';
  };

  const recentChipsHtml = compatRecent.map((r, i) => {
    const label = r.command + (r.args ? (' ' + r.args) : '');
    return '<button type="button" class="chip-btn resume-recent-chip" data-recent-idx="' + i + '" title="' + escapeHtml(label) + '">'
      + '最近: ' + escapeHtml(label) + '</button>';
  }).join('');

  const bodyHtml = ''
    + '<div class="resume-summary-bar" id="resumeSummaryBar">'
    + '<div class="resume-summary-left" id="resumeSummaryLeft"></div>'
    + '<button type="button" class="btn-reset-default hidden" id="btnResetResumeDefault" title="还原为自动识别或系统默认配置（提交后清除锁定）">恢复系统默认</button>'
    + '</div>'
    + '<div class="field-group">'
    + '<label class="field-label">快捷恢复命令（已按 Provider: ' + escapeHtml(targetProv) + ' 过滤兼容项）</label>'
    + '<div class="chip-row" id="launchPresetRow">'
    + presets.map(renderPresetChip).join('')
    + recentChipsHtml
    + '</div>'
    + '</div>'
    + '<div class="resume-cmd-fields">'
    + '<div class="field-group resume-cmd-col"><label class="field-label" for="launchCmdInput">启动命令</label>'
    + '<input class="field-input mono-input" id="launchCmdInput" value="' + escapeHtml(initCmd) + '" autocomplete="off" spellcheck="false"></div>'
    + '<div class="field-group resume-args-col"><label class="field-label" for="launchArgsInput">附加参数（可选）</label>'
    + '<input class="field-input mono-input" id="launchArgsInput" value="' + escapeHtml(initArgs) + '" placeholder="如 --model ... 或 --dangerously-skip-permissions" autocomplete="off" spellcheck="false"></div>'
    + '</div>'
    + '<div class="field-group">'
    + '<label class="field-label" for="launchCwdInput">工作目录</label>'
    + '<input class="field-input mono-input" id="launchCwdInput" value="' + escapeHtml(initCwd) + '" placeholder="输入或点选电脑目录..." autocomplete="off" spellcheck="false">'
    + '<div class="chip-row" id="launchQuickDirs" style="margin-top:4px"></div>'
    + '<div class="resume-risk-note hidden" id="launchCwdMissingWarn">' + UI_SVG_WARN + ' 当前记录的工作目录可能已不存在，可点选其他目录或恢复默认。</div>'
    + '<div class="fs-list" id="launchFsList"><div class="empty-hint" style="padding:10px">加载目录中...</div></div>'
    + '</div>'
    + '<label class="resume-lock-card" id="resumeLockCard" for="launchSaveDefaultChk">'
    + '<input type="checkbox" id="launchSaveDefaultChk"' + (initialLocked ? ' checked' : '') + ' aria-describedby="launchSaveDefaultHint">'
    + '<span class="resume-lock-copy">'
    + '<span class="resume-lock-title">保存为该会话默认（下次一键恢复沿用此目录与命令）</span>'
    + '<span class="resume-lock-hint" id="launchSaveDefaultHint">临时修改不自动勾选防误锁；仅会话原为「已锁定」时默认勾选</span>'
    + '</span>'
    + '</label>'
    + '<div class="auth-warn hidden" id="launchConflictWarn" role="alert"></div>'
    + '<div class="auth-warn hidden" id="launchHomeWarn">' + UI_SVG_WARN + ' 当前工作目录为用户主目录，启动 claude / codex 可能会触发目录信任提示。</div>'
    + '<div class="resume-risk-note hidden" id="launchSkipPermWarn">' + UI_SVG_WARN + ' 已启用跳过权限确认参数，恢复后将自动跳过工具审批确认。</div>'
    + '<div class="cmd-preview-box resume-cmd-preview" id="launchCmdPreview" aria-label="恢复命令实时预览"></div>';

  const footHtml = ''
    + '<span class="resume-draft-pill hidden" id="launchDraftClearHint" role="status">草稿态：点「恢复对话」后将解除默认锁定并按系统默认恢复</span>'
    + '<div class="resume-foot-actions">'
    + '<button type="button" class="btn-secondary" id="btnCancelLaunch">取消</button>'
    + '<button type="button" class="btn-primary" id="btnConfirmLaunch">恢复对话</button>'
    + '</div>';

  openModal({
    title: '自定义恢复对话',
    subtitle: '为当前 ' + targetProv + ' 会话指定工作目录与启动参数',
    bodyHtml,
    footHtml,
    cardClass: 'resume-modal-card',
    footClass: 'resume-modal-foot',
    onMount() {
      const cmdInput = $('launchCmdInput');
      const argsInput = $('launchArgsInput');
      const cwdInput = $('launchCwdInput');
      const fsList = $('launchFsList');
      const quickDirs = $('launchQuickDirs');
      const summaryLeft = $('resumeSummaryLeft');
      const resetBtn = $('btnResetResumeDefault');
      const lockCard = $('resumeLockCard');
      const saveDefaultChk = $('launchSaveDefaultChk');
      const conflictWarn = $('launchConflictWarn');
      const homeWarn = $('launchHomeWarn');
      const skipPermWarn = $('launchSkipPermWarn');
      const cwdMissingWarn = $('launchCwdMissingWarn');
      const draftClearHint = $('launchDraftClearHint');
      const preview = $('launchCmdPreview');
      const confirmBtn = $('btnConfirmLaunch');

      let fsTimer = null;
      let homeDir = '';
      let serverDefaultCwd = '';
      let modalClosed = false;
      let fsLoadSeq = 0;
      let submitting = false;
      let pendingClearLock = false;
      let editedAfterReset = false;

      const prevClose = modalRoot._shareClose;
      modalRoot._shareClose = () => {
        modalClosed = true;
        if (fsTimer) { clearTimeout(fsTimer); fsTimer = null; }
        if (typeof prevClose === 'function') prevClose();
      };

      const computeResetTarget = () => {
        const hasAutoCmd = !!(meta && meta.resume_cmd && meta.resume_cmd_source && meta.resume_cmd_source !== 'manual');
        const hasAutoCwd = !!(meta && meta.resume_cwd && meta.resume_cwd_source && meta.resume_cwd_source !== 'manual');
        const cmd = hasAutoCmd ? meta.resume_cmd : defaultProvCmd;
        const args = hasAutoCmd ? (meta.resume_args || '') : '';
        const cwd = hasAutoCwd ? meta.resume_cwd : (nonLockedHistCwd || serverDefaultCwd || '');
        const badgeKind = (hasAutoCmd || hasAutoCwd) ? 'auto' : 'default';
        return { cmd, args, cwd, badgeKind };
      };

      const isFormDirty = () => {
        const curCmd = cmdInput.value.trim();
        const curArgs = argsInput.value.trim();
        const curCwd = cwdInput.value.trim();
        if (curCmd !== initCmd) return true;
        if (curArgs !== initArgs) return true;
        if (normalizeComparableDir(curCwd) !== normalizeComparableDir(initCwd)) return true;
        return false;
      };

      const renderSummaryAndDraftState = isConflict => {
        const origBadge = resolveResumeSourceBadge(meta);
        const origTooltip = buildResumeSourceTooltip(meta);
        const resetTarget = computeResetTarget();

        let badgeKind = origBadge.kind;
        let badgeLabel = origBadge.label;
        let badgeTip = origTooltip;
        let summaryDesc = '';

        if (pendingClearLock) {
          badgeKind = resetTarget.badgeKind;
          badgeLabel = badgeKind === 'auto' ? '自动识别' : '系统默认';
          badgeTip = '已切为还原默认草稿态，点击「恢复对话」后将解除默认锁定';
          summaryDesc = editedAfterReset
            ? '已标记清除旧锁定；本次将使用当前表单参数恢复'
            : '已还原为默认配置，点击「恢复对话」后清除锁定';
        } else if (origBadge.kind === 'locked') {
          summaryDesc = '当前使用该会话保存的专属恢复配置';
        } else if (origBadge.kind === 'auto') {
          summaryDesc = '自动识别自原终端会话配置';
        } else {
          summaryDesc = '当前使用 ' + targetProv + ' 系统默认配置';
        }

        if (summaryLeft) {
          summaryLeft.innerHTML = renderResumeSourceBadgeHtml(badgeKind, badgeLabel, badgeTip)
            + '<span class="resume-summary-desc">' + escapeHtml(summaryDesc) + '</span>';
        }

        const dirty = isFormDirty();
        const showReset = !pendingClearLock
          ? (initialLocked || dirty)
          : editedAfterReset;
        if (resetBtn) {
          resetBtn.classList.toggle('hidden', !showReset && !pendingClearLock);
          if (pendingClearLock && !editedAfterReset) {
            resetBtn.disabled = true;
            resetBtn.textContent = '已还原默认';
          } else {
            resetBtn.disabled = submitting;
            resetBtn.textContent = '恢复系统默认';
          }
        }

        if (draftClearHint) {
          draftClearHint.classList.toggle('hidden', !pendingClearLock);
        }

        if (saveDefaultChk && lockCard) {
          saveDefaultChk.disabled = submitting || isConflict;
          if (isConflict && saveDefaultChk.checked) {
            saveDefaultChk.checked = false;
          }
          lockCard.classList.toggle('is-disabled', isConflict);
        }
      };

      const renderQuickDirChips = (resp = null) => {
        const curCwd = cwdInput.value.trim();
        const qChips = [];
        if (origSessionCwd) {
          qChips.push({ label: '原会话目录', path: origSessionCwd, isOrig: true });
        }
        if (resp && resp.parent_dir) qChips.push({ label: '↑ 上级', path: resp.parent_dir });
        if (resp && resp.default_cwd) qChips.push({ label: '默认目录', path: resp.default_cwd });
        if (resp && resp.home_dir) qChips.push({ label: '主目录 ~', path: resp.home_dir });

        quickDirs.innerHTML = qChips.map(x => {
          const isAct = sameNormalizedDir(curCwd, x.path);
          const cls = 'chip-btn' + (x.isOrig ? ' orig-dir-chip' : '') + (isAct ? ' active' : '');
          return '<button type="button" class="' + cls + '" data-qdir="' + escapeHtml(x.path) + '" title="' + escapeHtml(x.path) + '" aria-pressed="' + (isAct ? 'true' : 'false') + '">'
            + escapeHtml(x.label) + '</button>';
        }).join('');
        quickDirs.querySelectorAll('[data-qdir]').forEach(b => {
          b.onclick = () => {
            if (submitting) return;
            cwdInput.value = b.dataset.qdir;
            if (pendingClearLock) editedAfterReset = true;
            updatePreview();
            loadDirs(b.dataset.qdir);
          };
        });
      };

      let lastFsResp = null;

      const updatePreview = () => {
        const rawCmd = cmdInput.value.trim();
        const effectiveCmd = rawCmd || defaultProvCmd;
        const lowCmd = effectiveCmd.toLowerCase();
        const extraArgs = argsInput.value.trim();
        const curCwd = cwdInput.value.trim();

        const presetRow = $('launchPresetRow');
        if (presetRow) {
          presetRow.querySelectorAll('[data-preset]').forEach(btn => {
            const matched = btn.dataset.preset.toLowerCase() === lowCmd;
            btn.classList.toggle('active', matched);
            btn.setAttribute('aria-pressed', matched ? 'true' : 'false');
          });
        }

        const isConflict = !!rawCmd && !isLaunchCmdCompatibleWithProvider(rawCmd, targetProv);
        if (conflictWarn) {
          if (isConflict) {
            const inferred = inferLaunchProviderFromCmd(rawCmd);
            conflictWarn.textContent = inferred === 'shell'
              ? '恢复对话需要兼容 ' + targetProv + ' 的启动命令，不能直接使用纯 Shell（' + rawCmd + '）。'
              : '启动命令 "' + rawCmd + '" 与当前 ' + targetProv + ' 会话不兼容，不可保存为该会话默认。';
            conflictWarn.classList.remove('hidden');
          } else {
            conflictWarn.classList.add('hidden');
          }
        }

        const isHome = !!(homeDir && curCwd && sameNormalizedDir(curCwd, homeDir));
        if (homeWarn) {
          homeWarn.classList.toggle('hidden', !((targetProv === 'claude' || targetProv === 'codex') && isHome));
        }

        if (skipPermWarn) {
          skipPermWarn.classList.toggle('hidden', !hasSkipPermissionsFlag(effectiveCmd, extraArgs));
        }

        if (cwdMissingWarn) {
          const curMissing = !!curCwd && isResumeCwdMissing(curCwd, sameNormalizedDir(curCwd, meta && meta.resume_cwd) ? meta : null);
          cwdMissingWarn.classList.toggle('hidden', !curMissing);
        }

        if (confirmBtn && !submitting) {
          confirmBtn.textContent = '恢复对话';
          confirmBtn.disabled = isConflict;
        }

        renderSummaryAndDraftState(isConflict);
        renderQuickDirChips(lastFsResp);

        const previewDir = curCwd || '(系统默认目录)';
        const fullCmd = buildResumePreviewCommand(targetProv, cid, effectiveCmd, extraArgs);
        preview.innerHTML = '<div class="resume-preview-head">[恢复 ' + escapeHtml(shortConvId(cid)) + '] ' + escapeHtml(previewDir) + '</div>'
          + '<div class="resume-preview-cmd">&gt; ' + escapeHtml(fullCmd) + '</div>';
      };

      const loadDirs = async q => {
        const myFsSeq = ++fsLoadSeq;
        try {
          const resp = await completeFsPath(q, 'dir', 30);
          if (!resp || modalClosed || myFsSeq !== fsLoadSeq) return;
          lastFsResp = resp;
          homeDir = resp.home_dir || homeDir;
          serverDefaultCwd = resp.default_cwd || serverDefaultCwd;
          const entries = resp.entries || [];
          fsList.innerHTML = entries.length
            ? entries.map(e => '<button type="button" class="fs-row" data-dir="' + escapeHtml(e.path) + '"><span title="' + escapeHtml(e.name) + '">' + UI_SVG_FOLDER + ' ' + escapeHtml(e.name) + '</span><span style="color:var(--text-muted);font-size:11px" title="' + escapeHtml(e.path) + '">' + escapeHtml(e.path) + '</span></button>').join('')
            : '<div class="empty-hint" style="padding:10px">无匹配子目录</div>';
          fsList.querySelectorAll('[data-dir]').forEach(row => {
            row.onclick = () => {
              if (submitting) return;
              cwdInput.value = row.dataset.dir;
              if (pendingClearLock) editedAfterReset = true;
              updatePreview();
              loadDirs(row.dataset.dir);
            };
          });
          updatePreview();
        } catch {
          if (!modalClosed && myFsSeq === fsLoadSeq) {
            fsList.innerHTML = '<div class="empty-hint" style="padding:10px">目录补全暂不可用</div>';
          }
        }
      };

      $('launchPresetRow').querySelectorAll('[data-preset]').forEach(btn => {
        btn.onclick = () => {
          if (submitting) return;
          cmdInput.value = btn.dataset.preset;
          if (pendingClearLock) editedAfterReset = true;
          updatePreview();
        };
      });
      $('launchPresetRow').querySelectorAll('[data-recent-idx]').forEach(btn => {
        btn.onclick = () => {
          if (submitting) return;
          const item = compatRecent[Number(btn.dataset.recentIdx)];
          if (!item) return;
          cmdInput.value = item.command || '';
          argsInput.value = item.args || '';
          if (pendingClearLock) editedAfterReset = true;
          updatePreview();
        };
      });

      if (resetBtn) {
        resetBtn.onclick = () => {
          if (submitting) return;
          const target = computeResetTarget();
          // P1-A1: Only enter clear-lock draft state when the session was originally locked;
          // for unlocked sessions, merely restore clean form values without sending clear_default.
          pendingClearLock = initialLocked;
          editedAfterReset = false;
          if (saveDefaultChk) saveDefaultChk.checked = false;
          cmdInput.value = target.cmd;
          argsInput.value = target.args;
          cwdInput.value = target.cwd;
          updatePreview();
          loadDirs(cwdInput.value.trim());
        };
      }

      if (saveDefaultChk) {
        saveDefaultChk.onchange = () => {
          if (saveDefaultChk.checked) {
            pendingClearLock = false;
            editedAfterReset = false;
          }
          updatePreview();
        };
      }

      cmdInput.oninput = () => {
        if (pendingClearLock) editedAfterReset = true;
        updatePreview();
      };
      argsInput.oninput = () => {
        if (pendingClearLock) editedAfterReset = true;
        updatePreview();
      };
      cwdInput.oninput = () => {
        if (pendingClearLock) editedAfterReset = true;
        updatePreview();
        if (fsTimer) clearTimeout(fsTimer);
        fsTimer = setTimeout(() => loadDirs(cwdInput.value.trim()), 200);
      };

      $('btnCancelLaunch').onclick = closeModal;
      confirmBtn.onclick = async () => {
        if (submitting) return;
        const command = cmdInput.value.trim();
        const args = argsInput.value.trim();
        const cwd = cwdInput.value.trim();
        if (command && !isLaunchCmdCompatibleWithProvider(command, targetProv)) {
          showToast('当前启动命令与 ' + targetProv + ' 会话不兼容，请修改后再恢复');
          return;
        }
        const clearDefault = pendingClearLock;
        const saveAsDefault = !clearDefault && !!(saveDefaultChk && saveDefaultChk.checked && !saveDefaultChk.disabled);
        const useClearedServerDefaults = clearDefault && !editedAfterReset;

        submitting = true;
        confirmBtn.disabled = true;
        confirmBtn.textContent = '恢复中…';
        if (resetBtn) resetBtn.disabled = true;
        if (saveDefaultChk) saveDefaultChk.disabled = true;

        try {
          const resp = await resumeChat({
            conversationId: cid,
            cwd: useClearedServerDefaults ? '' : cwd,
            command: useClearedServerDefaults ? '' : command,
            args: useClearedServerDefaults ? '' : args,
            fallbackCommand: clearDefault ? '' : compatFallback.command,
            fallbackArgs: clearDefault ? '' : compatFallback.args,
            saveAsDefault,
            clearDefault
          });
          if (!useClearedServerDefaults) {
            const recCmd = String((resp && resp.resume_cmd) || command || '').trim();
            const recArgs = String((resp && resp.resume_cmd) ? (resp.resume_args || '') : args).trim();
            if (recCmd && !containsSensitiveLaunchSecret(recCmd + ' ' + recArgs)) {
              recordRecentLaunch(store, recCmd, recArgs);
            }
          }
          if (!modalClosed) closeModal();
          handleResumeResponseFeedback(resp, {
            fallbackCid: cid,
            savedOrCleared: saveAsDefault || clearDefault,
            cleared: clearDefault
          });
          await refreshConversationsList(false);
          const nextCid = (resp && resp.conversation_id) || cid;
          await openConversation({ conversationId: nextCid, pid: (resp && resp.wt_pid) || 0 });
        } catch (e) {
          submitting = false;
          if (!modalClosed) updatePreview();
          showToast('恢复失败：' + e.message);
        }
      };

      updatePreview();
      loadDirs(cwdInput.value.trim());
    }
  });
}

// New Chat / Custom Resume Modal with /api/fs/complete?mode=dir and unified AStudio creation
function openLaunchModal({ isResume = false, conversationId = '', defaultCwd = '', defaultPreset = '', defaultArgs = '' } = {}) {
  if (isResume) {
    return openCustomResumeModal({ conversationId, defaultCwd });
  }
  const isWin = (store.host.os || '').toLowerCase() === 'windows';
  const normDefault = String(defaultPreset || '').trim().toLowerCase();
  const showAStudio = !isResume && (isAStudioUiAvailable() || normDefault === 'astudio');
  const presets = isResume
    ? (isWin ? ['agy', 'claude', 'codex', 'pi', 'pwsh'] : ['agy', 'claude', 'codex', 'pi', 'zsh', 'bash'])
    : (isWin
      ? (showAStudio ? ['agy', 'claude', 'codex', 'pi', 'astudio', 'pwsh'] : ['agy', 'claude', 'codex', 'pi', 'pwsh'])
      : (showAStudio ? ['agy', 'claude', 'codex', 'pi', 'astudio', 'zsh', 'bash'] : ['agy', 'claude', 'codex', 'pi', 'zsh', 'bash']));
  const PRESET_ICONS = {
    agy: '/assets/web/icons/agy.svg',
    claude: '/assets/web/icons/claude.svg',
    codex: '/assets/web/icons/codex.svg',
    pi: '/assets/web/icons/pi.svg',
    astudio: '/assets/web/icons/astudio.svg'
  };
  const activeProv = store.active.provider === 'agy-desktop' ? 'agy' : (store.active.provider || 'agy');
  const initCmd = isResume ? activeProv : (presets.includes(normDefault) ? normDefault : 'agy');
  const initCwd = defaultCwd || store.active.cwd || '';

  const renderPresetChip = p => {
    const iconSrc = Object.prototype.hasOwnProperty.call(PRESET_ICONS, p) ? PRESET_ICONS[p] : '';
    const iconHtml = iconSrc
      ? '<img class="prov-icon chip-prov-icon" src="' + iconSrc + '" alt="" aria-hidden="true" width="14" height="14" decoding="async">'
      : '';
    return '<button type="button" class="chip-btn' + (p === initCmd ? ' active' : '') + '" data-preset="' + p + '">' + iconHtml + '<span>' + p + '</span></button>';
  };

  const bodyHtml = (!isResume
      ? '<div class="launch-mode-tabs" id="launchModeTabs" role="tablist" aria-label="新建对话模式">'
        + '<button type="button" class="launch-mode-tab active" data-launch-mode="single" role="tab" aria-selected="true">单 Agent</button>'
        + '<button type="button" class="launch-mode-tab" data-launch-mode="roundtable" role="tab" aria-selected="false">' + W3_SVG_ROUNDTABLE + '<span>圆桌讨论</span></button>'
        + '</div>'
      : '')
    + '<div id="launchSingleModeWrap">'
    + '<div class="field-group"><label class="field-label">快捷启动预设</label>'
    + '<div class="chip-row" id="launchPresetRow">'
    + presets.map(renderPresetChip).join('')
    + '</div></div>'
    + '<div id="launchLocalSection" class="launch-section-stack">'
    + (store.recentLaunches.length && !isResume
      ? '<div class="field-group"><label class="field-label">最近常用组合</label><div class="chip-row" id="recentLaunchRow">'
        + store.recentLaunches.map((r, i) => '<button type="button" class="chip-btn" data-recent="' + i + '">' + escapeHtml(r.command + (r.args ? ' ' + r.args : '')) + '</button>').join('')
        + '</div></div>'
      : '')
    + '<div style="display:flex;gap:8px">'
    + '<div class="field-group" style="flex:1"><label class="field-label">启动命令</label><input class="field-input" id="launchCmdInput" value="' + escapeHtml(initCmd) + '"></div>'
    + '<div class="field-group" style="flex:1.4"><label class="field-label">附加参数（可选）</label><input class="field-input" id="launchArgsInput" value="' + escapeHtml(defaultArgs || '') + '" placeholder="如 --model ..."></div>'
    + '</div>'
    + '<div class="field-group"><label class="field-label">工作目录</label>'
    + '<input class="field-input" id="launchCwdInput" value="' + escapeHtml(initCwd) + '" placeholder="输入或点选电脑目录...">'
    + '<div class="chip-row" id="launchQuickDirs" style="margin-top:4px"></div>'
    + '<div class="fs-list" id="launchFsList"><div class="empty-hint" style="padding:10px">加载目录中...</div></div>'
    + '</div>'
    + '</div>'
    + (!isResume
      ? '<div id="launchAStudioSection" class="hidden">'
        + '<div id="launchAStudioStatus" class="empty-hint" style="padding:10px">正在读取 AStudio 远控状态...</div>'
        + '<div id="launchAStudioFields" class="launch-section-stack hidden">'
        + '<div style="display:grid;grid-template-columns:minmax(0,1fr) minmax(0,1fr);gap:8px">'
        + '<div class="field-group" style="margin-bottom:0"><label class="field-label">模型</label><select class="field-input" id="launchAStudioModel"><option value="">沿用默认</option></select></div>'
        + '<div class="field-group" style="margin-bottom:0"><label class="field-label">推理强度</label><select class="field-input" id="launchAStudioEffort"><option value="">沿用默认</option></select></div>'
        + '<div class="field-group" style="margin-bottom:0"><label class="field-label">AStudio 项目</label><select class="field-input" id="launchAStudioProject"><option value="">默认日常会话</option></select></div>'
        + '<div class="field-group" style="margin-bottom:0"><label class="field-label">权限模式</label><select class="field-input" id="launchAStudioPerm">'
        + '<option value="">沿用默认</option>'
        + '<option value="approval-required">操作前确认</option>'
        + '<option value="auto">自动</option>'
        + '<option value="full-access">完全访问</option>'
        + '</select></div>'
        + '</div>'
        + '<div class="field-group"><label class="field-label">首条任务 / 指令</label>'
        + '<textarea class="field-textarea" id="launchAStudioPrompt" rows="3" placeholder="输入首条任务或评审指令，直接发起 AStudio 会话..."></textarea>'
        + '</div>'
        + '</div>'
        + '</div>'
      : '')
    + (!isResume
      ? '<div class="field-group" id="launchRoleGroup"><label class="field-label">初始角色（可选）</label>'
        + '<div class="role-preset-row" id="launchRoleRow"></div>'
        + '</div>'
      : '')
    + '<div class="auth-warn hidden" id="launchHomeWarn">' + UI_SVG_WARN + ' 当前工作目录为用户主目录，启动 claude / codex 可能会触发目录信任提示。</div>'
    + '<div class="cmd-preview-box" id="launchCmdPreview"></div>'
    + '</div>'
    + (!isResume
      ? '<div id="launchRoundtableWrap" class="launch-rt-wrap hidden">'
        + '<div class="field-group"><label class="field-label">'
        + (remoteWebState.active
          ? '选择 2 位活跃席位（公网网页限 2 席 1 轮，仅对已在线 AI 终端开放）'
          : '选择 2~5 位活跃席位（仅对已在线 AI 终端开放）')
        + '</label>'
        + '<div class="launch-rt-seats" id="launchRtSeats"></div></div>'
        + '<div class="field-group"><label class="field-label">圆桌讨论议题</label>'
        + '<textarea class="field-textarea" id="launchRtTopic" rows="3" placeholder="例如：评审本次重构方案是否存在并发竞态或回归风险…"></textarea></div>'
        + '<div class="launch-rt-opts-row">'
        + '<div class="field-group" style="flex:1;margin-bottom:0"><label class="field-label">讨论模式</label>'
        + '<div class="chip-row" id="launchRtModeRow">'
        + '<button type="button" class="chip-btn active" data-rt-mode="review">只读评审（默认）</button>'
        + '<button type="button" class="chip-btn" data-rt-mode="brainstorm">头脑风暴</button>'
        + '</div></div>'
        + '<div class="field-group" style="margin-bottom:0"><label class="field-label">轮次上限</label>'
        + '<div class="chip-row" id="launchRtRoundsRow">'
        + '<button type="button" class="chip-btn' + (remoteWebState.active ? ' active' : '') + '" data-rt-rounds="1">1 轮</button>'
        + '<button type="button" class="chip-btn" data-rt-rounds="2"' + (remoteWebState.active ? ' disabled title="公网网页会话最多支持 1 轮"' : '') + '>2 轮</button>'
        + '<button type="button" class="chip-btn' + (remoteWebState.active ? '' : ' active') + '" data-rt-rounds="3"' + (remoteWebState.active ? ' disabled title="公网网页会话最多支持 1 轮"' : '') + '>3 轮（默认）</button>'
        + '<button type="button" class="chip-btn" data-rt-rounds="4"' + (remoteWebState.active ? ' disabled title="公网网页会话最多支持 1 轮"' : '') + '>4 轮</button>'
        + '</div></div>'
        + '</div>'
        + '<div class="launch-rt-hint">'
        + (remoteWebState.active
          ? '公网临时网页仅支持发起最多 2 席 1 轮只读评审与查看进度；群内插话、提前总结、单席重试与停止操作请在桌面端或手机 App 执行。'
          : '默认开启 3 轮固定议程（① 独立观点 → ② 互评表态 → ③ 投票表决并自动收敛结论）；退回首页不中断会议，群内随时可插话、@点名或点击「停止」急停。')
        + '</div>'
        + '</div>'
      : '');

  const footHtml = '<button type="button" class="btn-secondary" id="btnCancelLaunch">取消</button>'
    + '<button type="button" class="btn-primary" id="btnConfirmLaunch">' + (isResume ? '恢复对话' : '启动新建') + '</button>';

  openModal({
    title: isResume ? '自定义恢复对话' : '新建对话 / 终端',
    bodyHtml,
    footHtml,
    onMount() {
      const cmdInput = $('launchCmdInput');
      const argsInput = $('launchArgsInput');
      const cwdInput = $('launchCwdInput');
      const fsList = $('launchFsList');
      const quickDirs = $('launchQuickDirs');
      const homeWarn = $('launchHomeWarn');
      const preview = $('launchCmdPreview');
      const localSection = $('launchLocalSection');
      const astudioSection = $('launchAStudioSection');
      const astudioStatusEl = $('launchAStudioStatus');
      const astudioFieldsEl = $('launchAStudioFields');
      const astudioModelSel = $('launchAStudioModel');
      const astudioEffortSel = $('launchAStudioEffort');
      const astudioProjectSel = $('launchAStudioProject');
      const astudioPermSel = $('launchAStudioPerm');
      const astudioPromptEl = $('launchAStudioPrompt');
      const confirmBtn = $('btnConfirmLaunch');
      const launchRoleGroup = $('launchRoleGroup');
      const launchRoleRow = $('launchRoleRow');
      const launchSingleModeWrap = $('launchSingleModeWrap');
      const launchRoundtableWrap = $('launchRoundtableWrap');
      const launchModeTabs = $('launchModeTabs');
      const launchRtSeatsEl = $('launchRtSeats');
      const launchRtTopicEl = $('launchRtTopic');
      let launchTabMode = 'single'; // 'single' | 'roundtable'
      const isRemoteWebLaunch = Boolean(remoteWebState.active);
      const rtSeatCap = isRemoteWebLaunch ? ROUNDTABLE_REMOTE_WEB_MAX_SEATS : ROUNDTABLE_MAX_SEATS;
      const rtRoundCap = isRemoteWebLaunch ? ROUNDTABLE_REMOTE_WEB_MAX_ROUNDS : ROUNDTABLE_V3_CREATE_MAX_ROUNDS;
      let rtMode = 'review';
      let rtMaxRounds = isRemoteWebLaunch ? ROUNDTABLE_REMOTE_WEB_MAX_ROUNDS : ROUNDTABLE_DEFAULT_ROUNDS;
      const rtSelectedSelectors = new Set();
      let fsTimer = null;
      let homeDir = '';
      let selectedLaunchRole = null;
      let modalClosed = false;
      let dirsLoaded = false;
      let fsLoadSeq = 0;
      let submitting = false;
      let astudioLoadSeq = 0;
      let astudioState = { loading: false, loaded: false, ready: false, models: [], settings: null };
      const prevClose = modalRoot._shareClose;
      modalRoot._shareClose = () => {
        modalClosed = true;
        if (fsTimer) { clearTimeout(fsTimer); fsTimer = null; }
        if (typeof prevClose === 'function') prevClose();
      };

      const isAStudioSelected = () => !isResume && cmdInput.value.trim().toLowerCase() === 'astudio';

      const syncAStudioEfforts = () => {
        if (!astudioEffortSel || !astudioModelSel) return;
        const chosenId = astudioModelSel.value || (astudioState.settings && astudioState.settings.model_id) || '';
        const mod = astudioState.models.find(m => m.model_id === chosenId);
        const efforts = (mod && Array.isArray(mod.reasoning_efforts)) ? mod.reasoning_efforts : [];
        if (efforts.length === 0) {
          astudioEffortSel.innerHTML = '<option value="">沿用默认</option>';
          return;
        }
        astudioEffortSel.innerHTML = '<option value="">沿用默认</option>'
          + efforts.map(ef => '<option value="' + escapeHtml(ef) + '">' + escapeHtml(ef) + '</option>').join('');
      };
      if (astudioModelSel) astudioModelSel.onchange = syncAStudioEfforts;

      const loadAStudioLaunchMeta = async (force = false) => {
        if (isResume || astudioState.loading || (astudioState.loaded && !force)) return;
        astudioState.loading = true;
        if (force) {
          astudioState.loaded = false;
          astudioState.ready = false;
        }
        const mySeq = ++astudioLoadSeq;
        if (astudioStatusEl) {
          astudioStatusEl.classList.remove('hidden');
          astudioStatusEl.innerHTML = '正在读取 AStudio 远控状态与可用模型...';
        }
        if (astudioFieldsEl) astudioFieldsEl.classList.add('hidden');
        try {
          const st = await fetchAStudioStatus(force);
          if (modalClosed || mySeq !== astudioLoadSeq || !isAStudioSelected()) return;
          if (!st || !st.signed_in) {
            astudioState.loaded = true;
            astudioState.ready = false;
            openAStudioModal({
              onAuthenticated: () => openLaunchModal({ isResume: false, defaultPreset: 'astudio' })
            });
            return;
          }
          if (!st.connected || !st.desktop_online) {
            astudioState.loaded = true;
            astudioState.ready = false;
            if (astudioStatusEl) {
              const localOutdated = !!(st.local_installed && st.local_version && !st.local_version_supported);
              const localStopped = !!(st.local_installed && !localOutdated && !st.local_running);
              const offlineMsg = localOutdated
                ? ('本机 AStudio 版本为 ' + escapeHtml(st.local_version) + '，远程控制需要 3.8.6 及以上版本，请先升级 AStudio。')
                : (localStopped
                  ? '本机已安装 AStudio，但当前尚未启动。'
                  : 'AStudio 桌面端当前未在线，请确认电脑端已开启远程控制。');
              astudioStatusEl.innerHTML = '<div id="launchAStudioOfflineHint" style="margin-bottom:8px">' + offlineMsg + '</div>'
                + '<div style="display:flex;gap:8px;justify-content:center;flex-wrap:wrap">'
                + (st.can_launch
                  ? (remoteWebState.active
                    ? '<button type="button" class="btn-secondary is-restricted-disabled" disabled title="' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '">启动本机 AStudio（' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '）</button>'
                    : '<button type="button" class="btn-primary" id="btnLaunchStartAStudio">启动本机 AStudio</button>')
                  : '')
                + '<button type="button" class="btn-secondary" id="btnLaunchRefreshAStudio">刷新状态</button>'
                + '<button type="button" class="btn-secondary" id="btnLaunchOpenAStudioCfg">AStudio 绑定管理</button>'
                + '</div>';
              const startBtn = $('btnLaunchStartAStudio');
              if (startBtn) {
                startBtn.onclick = async () => {
                  startBtn.disabled = true;
                  startBtn.textContent = '正在启动...';
                  const hintEl = $('launchAStudioOfflineHint');
                  if (hintEl) hintEl.textContent = '正在启动本机 AStudio 并等待桌面端上线...';
                  try {
                    await launchAStudioApp();
                    showToast('已启动本机 AStudio，等待桌面端上线');
                    for (let i = 0; i < 8; i++) {
                      if (modalClosed || mySeq !== astudioLoadSeq || !isAStudioSelected()) return;
                      await new Promise(r => setTimeout(r, 1500));
                      if (modalClosed || mySeq !== astudioLoadSeq || !isAStudioSelected()) return;
                      try {
                        const curSt = await fetchAStudioStatus(true);
                        if (modalClosed || mySeq !== astudioLoadSeq || !isAStudioSelected()) return;
                        if (curSt && curSt.connected && curSt.desktop_online) {
                          await loadAStudioLaunchMeta(true);
                          return;
                        }
                      } catch {}
                    }
                    if (!modalClosed && mySeq === astudioLoadSeq && isAStudioSelected()) {
                      const h = $('launchAStudioOfflineHint');
                      if (h) h.textContent = '已触发启动 AStudio，桌面端仍在上线中（若未开启远程控制，请在桌面端打开后点刷新）。';
                      startBtn.disabled = false;
                      startBtn.textContent = '重新启动 AStudio';
                    }
                  } catch (lerr) {
                    if (!modalClosed && mySeq === astudioLoadSeq && isAStudioSelected()) {
                      showToast('启动失败：' + lerr.message);
                      startBtn.disabled = false;
                      startBtn.textContent = '启动本机 AStudio';
                    }
                  }
                };
              }
              const cfgBtn = $('btnLaunchOpenAStudioCfg');
              if (cfgBtn) cfgBtn.onclick = () => openAStudioModal({
                onAuthenticated: () => openLaunchModal({ isResume: false, defaultPreset: 'astudio' })
              });
              const refBtn = $('btnLaunchRefreshAStudio');
              if (refBtn) refBtn.onclick = () => loadAStudioLaunchMeta(true);
            }
            updatePreview();
            return;
          }
          const meta = await fetchAStudioModels('');
          if (modalClosed || mySeq !== astudioLoadSeq || !isAStudioSelected()) return;
          astudioState.loaded = true;
          astudioState.ready = true;
          astudioState.models = Array.isArray(meta.models) ? meta.models : [];
          astudioState.settings = meta.settings || null;
          if (astudioStatusEl) astudioStatusEl.classList.add('hidden');
          if (astudioFieldsEl) astudioFieldsEl.classList.remove('hidden');
          if (astudioModelSel) {
            const curId = (meta.settings && meta.settings.model_id) || '';
            astudioModelSel.innerHTML = '<option value="">沿用当前默认</option>'
              + astudioState.models.filter(m => !m.disabled).map(m => {
                const grp = m.group && m.group !== 'builtin' ? ' [' + m.group + ']' : '';
                const isCur = m.model_id === curId ? ' (默认)' : '';
                return '<option value="' + escapeHtml(m.model_id) + '">' + escapeHtml((m.name || m.model_id) + grp + isCur) + '</option>';
              }).join('');
          }
          syncAStudioEfforts();
          if (astudioProjectSel && Array.isArray(meta.projects)) {
            astudioProjectSel.innerHTML = '<option value="">默认日常会话</option>'
              + meta.projects.map(p => '<option value="' + escapeHtml(p.id) + '">' + escapeHtml(p.title || p.workspace_root || p.id) + '</option>').join('');
          }
          if (astudioPermSel && Array.isArray(meta.permission_modes) && meta.permission_modes.length) {
            astudioPermSel.innerHTML = '<option value="">沿用默认</option>'
              + meta.permission_modes.map(pm => '<option value="' + escapeHtml(pm.value) + '">' + escapeHtml(pm.label || pm.value) + '</option>').join('');
          }
          updatePreview();
        } catch (err) {
          if (modalClosed || mySeq !== astudioLoadSeq) return;
          astudioState.loaded = false;
          astudioState.ready = false;
          if (astudioStatusEl) {
            astudioStatusEl.innerHTML = '<div style="color:var(--danger-text);margin-bottom:8px">加载 AStudio 信息失败：' + escapeHtml(err.message) + '</div>'
              + '<button type="button" class="btn-secondary" id="btnLaunchRetryAStudio">重试</button>';
            const retryBtn = $('btnLaunchRetryAStudio');
            if (retryBtn) retryBtn.onclick = () => loadAStudioLaunchMeta(true);
          }
          updatePreview();
        } finally {
          if (mySeq === astudioLoadSeq) astudioState.loading = false;
        }
      };

      const renderLaunchRoles = presetData => {
        if (!launchRoleRow || isResume) return;
        const list = ((presetData && presetData.presets) || FALLBACK_ROLE_PRESETS.presets)
          .filter(p => p && p.role_id && p.role_id !== 'custom');
        const activeId = selectedLaunchRole ? selectedLaunchRole.role_id : '';
        launchRoleRow.innerHTML = '<button type="button" class="role-preset-chip' + (!activeId ? ' active' : '') + '" data-launch-role="">无角色</button>'
          + list.map(p => {
            const col = normalizeRoleColor(p.color);
            const isAct = activeId === p.role_id;
            return '<button type="button" class="role-preset-chip role-color-' + col + (isAct ? ' active' : '') + '" data-launch-role="' + escapeHtml(p.role_id) + '">'
              + '<span class="role-preset-dot" aria-hidden="true"></span>'
              + '<span>' + escapeHtml(p.badge || p.name || p.role_id) + '</span>'
              + '</button>';
          }).join('');
        launchRoleRow.querySelectorAll('[data-launch-role]').forEach(btn => {
          btn.onclick = () => {
            const rid = btn.dataset.launchRole || '';
            selectedLaunchRole = rid ? (list.find(p => p.role_id === rid) || null) : null;
            renderLaunchRoles(presetData);
          };
        });
      };
      if (!isResume) {
        renderLaunchRoles(store.rolePresets || FALLBACK_ROLE_PRESETS);
        ensureRolePresets().then(data => { if (!modalClosed) renderLaunchRoles(data); }).catch(() => {});
      }

      const updatePreview = () => {
        const c = cmdInput.value.trim() || 'agy';
        const lowCmd = c.toLowerCase();
        const presetRow = $('launchPresetRow');
        if (presetRow) {
          presetRow.querySelectorAll('[data-preset]').forEach(btn => {
            btn.classList.toggle('active', btn.dataset.preset === lowCmd);
          });
        }
        const astudioMode = isAStudioSelected();
        if (localSection) localSection.classList.toggle('hidden', astudioMode);
        if (astudioSection) astudioSection.classList.toggle('hidden', !astudioMode);
        if (preview) preview.classList.toggle('hidden', astudioMode);
        if (astudioMode) {
          homeWarn.classList.add('hidden');
          if (launchRoleGroup) launchRoleGroup.classList.remove('hidden');
          if (confirmBtn && !submitting) {
            confirmBtn.textContent = '创建并发送';
            confirmBtn.disabled = !astudioState.ready;
          }
          if (!astudioState.loaded && !astudioState.loading) {
            loadAStudioLaunchMeta();
          }
          return;
        }
        if (confirmBtn && !submitting) {
          confirmBtn.textContent = isResume ? '恢复对话' : '启动新建';
          confirmBtn.disabled = false;
        }
        if (!dirsLoaded) {
          dirsLoaded = true;
          loadDirs(cwdInput.value.trim());
        }
        const a = argsInput.value.trim();
        const d = cwdInput.value.trim() || '(默认目录)';
        preview.textContent = (isResume ? '[恢复 ' + shortConvId(conversationId) + '] ' : '')
          + d + ' > ' + c + (a ? ' ' + a : '');
        const isHome = homeDir && cwdInput.value.trim().replace(/[/\\]+$/, '').toLowerCase() === homeDir.replace(/[/\\]+$/, '').toLowerCase();
        homeWarn.classList.toggle('hidden', !((lowCmd === 'claude' || lowCmd === 'codex') && isHome));
        if (launchRoleGroup) {
          launchRoleGroup.classList.toggle('hidden', PURE_SHELLS.has(lowCmd));
        }
      };

      const loadDirs = async q => {
        const myFsSeq = ++fsLoadSeq;
        try {
          const resp = await completeFsPath(q, 'dir', 30);
          if (!resp || modalClosed || myFsSeq !== fsLoadSeq) return;
          homeDir = resp.home_dir || homeDir;
          const qChips = [];
          if (resp.parent_dir) qChips.push({ label: '↑ 上级目录', path: resp.parent_dir });
          if (resp.default_cwd) qChips.push({ label: '默认目录', path: resp.default_cwd });
          if (resp.home_dir) qChips.push({ label: '主目录 ~', path: resp.home_dir });
          quickDirs.innerHTML = qChips.map(x => '<button type="button" class="chip-btn" data-qdir="' + escapeHtml(x.path) + '">' + escapeHtml(x.label) + '</button>').join('');
          quickDirs.querySelectorAll('[data-qdir]').forEach(b => {
            b.onclick = () => { cwdInput.value = b.dataset.qdir; updatePreview(); loadDirs(b.dataset.qdir); };
          });
          const entries = resp.entries || [];
          fsList.innerHTML = entries.length
            ? entries.map(e => '<button type="button" class="fs-row" data-dir="' + escapeHtml(e.path) + '"><span title="' + escapeHtml(e.name) + '">' + UI_SVG_FOLDER + ' ' + escapeHtml(e.name) + '</span><span style="color:var(--text-muted);font-size:11px" title="' + escapeHtml(e.path) + '">' + escapeHtml(e.path) + '</span></button>').join('')
            : '<div class="empty-hint" style="padding:10px">无匹配子目录</div>';
          fsList.querySelectorAll('[data-dir]').forEach(row => {
            row.onclick = () => { cwdInput.value = row.dataset.dir; updatePreview(); loadDirs(row.dataset.dir); };
          });
          updatePreview();
        } catch {
          if (!modalClosed && myFsSeq === fsLoadSeq) fsList.innerHTML = '<div class="empty-hint" style="padding:10px">目录补全暂不可用</div>';
        }
      };

      $('launchPresetRow').querySelectorAll('[data-preset]').forEach(btn => {
        btn.onclick = () => {
          if (submitting) return;
          cmdInput.value = btn.dataset.preset;
          updatePreview();
        };
      });
      const recRow = $('recentLaunchRow');
      if (recRow) {
        recRow.querySelectorAll('[data-recent]').forEach(btn => {
          btn.onclick = () => {
            if (submitting) return;
            const r = store.recentLaunches[Number(btn.dataset.recent)];
            if (r) { cmdInput.value = r.command; argsInput.value = r.args || ''; updatePreview(); }
          };
        });
      }
      cmdInput.oninput = updatePreview;
      argsInput.oninput = updatePreview;
      cwdInput.oninput = () => {
        updatePreview();
        if (fsTimer) clearTimeout(fsTimer);
        fsTimer = setTimeout(() => loadDirs(cwdInput.value.trim()), 200);
      };
      $('btnCancelLaunch').onclick = closeModal;
      const liveRtTabs = (store.tabs || []).filter(t => t && t.has_agy && Number(t.wt_pid || 0) > 0);
      const renderLaunchRtSeats = () => {
        if (!launchRtSeatsEl) return;
        if (liveRtTabs.length < 2) {
          launchRtSeatsEl.innerHTML = '<div class="empty-hint" style="padding:10px">当前在线 AI 终端不足 2 个（已有 ' + liveRtTabs.length + ' 个），请先启动至少 2 个活跃对话后再开启圆桌。</div>';
          return;
        }
        launchRtSeatsEl.innerHTML = liveRtTabs.map(t => {
          const alias = String(t.alias || '').trim();
          const sc = shortConvId(t.conversation_id || '');
          const sel = alias ? ('@' + alias) : (sc ? ('@' + sc) : ('pid:' + t.wt_pid));
          const col = t.role ? normalizeRoleColor(t.role.color) : 'slate';
          const badge = t.role ? roleBadgeText(t.role) : '';
          const title = cleanDisplayTitle(t.title) || sc || ('PID ' + t.wt_pid);
          const isPicked = rtSelectedSelectors.has(sel);
          return '<button type="button" class="launch-rt-seat-chip role-color-' + col + (isPicked ? ' active' : '')
            + '" data-rt-seat="' + escapeHtml(sel) + '" aria-pressed="' + (isPicked ? 'true' : 'false') + '">'
            + '<span class="role-filter-dot" aria-hidden="true"></span>'
            + '<span class="launch-rt-seat-main">' + escapeHtml(alias ? ('@' + alias) : (sc || ('#' + t.wt_pid))) + '</span>'
            + (badge ? '<span class="launch-rt-seat-role">' + escapeHtml(badge) + '</span>' : '')
            + '<span class="launch-rt-seat-title">' + escapeHtml(title) + '</span>'
            + '</button>';
        }).join('');
        launchRtSeatsEl.querySelectorAll('[data-rt-seat]').forEach(chip => {
          chip.onclick = () => {
            const sel = chip.dataset.rtSeat || '';
            if (!sel) return;
            if (rtSelectedSelectors.has(sel)) {
              rtSelectedSelectors.delete(sel);
            } else {
              if (rtSelectedSelectors.size >= rtSeatCap) {
                showToast(isRemoteWebLaunch
                  ? ('公网网页会话最多选择 ' + rtSeatCap + ' 个圆桌席位')
                  : ('单场圆桌最多选择 ' + rtSeatCap + ' 个席位'));
                return;
              }
              rtSelectedSelectors.add(sel);
            }
            renderLaunchRtSeats();
          };
        });
      };
      if (launchModeTabs) {
        launchModeTabs.querySelectorAll('[data-launch-mode]').forEach(tabBtn => {
          tabBtn.onclick = () => {
            if (submitting) return;
            launchTabMode = tabBtn.dataset.launchMode === 'roundtable' ? 'roundtable' : 'single';
            launchModeTabs.querySelectorAll('[data-launch-mode]').forEach(b => {
              const act = b.dataset.launchMode === launchTabMode;
              b.classList.toggle('active', act);
              b.setAttribute('aria-selected', act ? 'true' : 'false');
            });
            if (launchSingleModeWrap) launchSingleModeWrap.classList.toggle('hidden', launchTabMode === 'roundtable');
            if (launchRoundtableWrap) launchRoundtableWrap.classList.toggle('hidden', launchTabMode !== 'roundtable');
            if (launchTabMode === 'roundtable') {
              renderLaunchRtSeats();
              if (confirmBtn) {
                confirmBtn.disabled = false;
                confirmBtn.textContent = '开启圆桌讨论';
              }
              if (launchRtTopicEl) launchRtTopicEl.focus();
            } else {
              updatePreview();
            }
          };
        });
      }
      const rtModeRow = $('launchRtModeRow');
      if (rtModeRow) {
        rtModeRow.querySelectorAll('[data-rt-mode]').forEach(b => {
          b.onclick = () => {
            rtMode = b.dataset.rtMode === 'brainstorm' ? 'brainstorm' : 'review';
            rtModeRow.querySelectorAll('[data-rt-mode]').forEach(x => x.classList.toggle('active', x.dataset.rtMode === rtMode));
          };
        });
      }
      const rtRoundsRow = $('launchRtRoundsRow');
      if (rtRoundsRow) {
        rtRoundsRow.querySelectorAll('[data-rt-rounds]').forEach(b => {
          b.onclick = () => {
            if (b.disabled) return;
            rtMaxRounds = Math.max(1, Math.min(rtRoundCap, Number(b.dataset.rtRounds || 1)));
            rtRoundsRow.querySelectorAll('[data-rt-rounds]').forEach(x => x.classList.toggle('active', Number(x.dataset.rtRounds) === rtMaxRounds));
          };
        });
      }
      $('btnConfirmLaunch').onclick = async () => {
        if (submitting) return;
        const btn = $('btnConfirmLaunch');
        if (launchTabMode === 'roundtable') {
          const check = validateRoundtableDraft({
            topic: launchRtTopicEl ? launchRtTopicEl.value : '',
            selectors: Array.from(rtSelectedSelectors),
            maxRounds: rtMaxRounds,
            mode: rtMode,
            isRemoteWeb: isRemoteWebLaunch
          });
          if (!check.ok) {
            showToast(check.error);
            if (launchRtTopicEl && !String(launchRtTopicEl.value || '').trim()) launchRtTopicEl.focus();
            return;
          }
          submitting = true;
          btn.disabled = true;
          btn.textContent = '开启中…';
          const reqEpoch = rtHostEpoch;
          try {
            const resp = await createRoundtable(check.payload);
            if (reqEpoch !== rtHostEpoch) return;
            const rt = (resp && resp.roundtable) || resp;
            closeModal();
            if (rt && rt.roundtable_id) {
              upsertRoundtableSummary(rt, { reqEpoch });
              await openRoundtableView(rt.roundtable_id, rt);
              showToast('已开启多模型圆桌讨论');
            }
          } catch (e) {
            if (reqEpoch !== rtHostEpoch) return;
            submitting = false;
            if (!modalClosed) {
              btn.disabled = false;
              btn.textContent = '开启圆桌讨论';
            }
            showToast('开启圆桌失败：' + (e && e.message ? e.message : '请求失败'));
          }
          return;
        }
        if (isAStudioSelected()) {
          if (!astudioState.ready) {
            showToast('请先完成 AStudio 远程控制登录并保持桌面端在线');
            return;
          }
          const txt = (astudioPromptEl?.value || '').trim();
          if (!txt) {
            showToast('请输入首条任务或评审指令');
            if (astudioPromptEl) astudioPromptEl.focus();
            return;
          }
          const roleId = selectedLaunchRole ? (selectedLaunchRole.role_id || '') : '';
          const modelId = (astudioModelSel?.value || '').trim();
          const reasoningEffort = (astudioEffortSel?.value || '').trim();
          const projectId = (astudioProjectSel?.value || '').trim();
          const permissionMode = (astudioPermSel?.value || '').trim();
          submitting = true;
          btn.disabled = true;
          btn.textContent = '创建中...';
          try {
            const res = await createAStudioSession({ text: txt, roleId, modelId, reasoningEffort, projectId, permissionMode });
            if (res && res.conversation_id) {
              store.astudioPromoted.add(res.conversation_id);
              persistAStudioPromoted(store);
            }
            closeModal();
            showToast('已创建 AStudio 对话');
            await refreshConversationsList(false);
            if (res && res.conversation_id) {
              await openConversation({ conversationId: res.conversation_id, pid: Number(res.wt_pid || 0) });
            }
          } catch (e) {
            submitting = false;
            if (!modalClosed) updatePreview();
            showToast('创建失败：' + e.message);
          }
          return;
        }
        const command = cmdInput.value.trim();
        const args = argsInput.value.trim();
        const cwd = cwdInput.value.trim();
        submitting = true;
        btn.disabled = true;
        btn.textContent = '启动中...';
        try {
          if (isResume) {
            const resp = await resumeChat({ conversationId, cwd, command, args });
            closeModal();
            showToast(resp.reused ? '已切换到已打开的会话' : '正在恢复对话...');
            await refreshConversationsList(false);
            const nextCid = (resp && resp.conversation_id) || conversationId;
            await openConversation({ conversationId: nextCid, pid: resp.wt_pid || 0 });
          } else {
            recordRecentLaunch(store, command, args);
            const isPure = PURE_SHELLS.has(command.toLowerCase());
            const roleOpts = (!isPure && selectedLaunchRole) ? {
              roleId: selectedLaunchRole.role_id || '',
              name: selectedLaunchRole.name || '',
              badge: selectedLaunchRole.badge || '',
              color: normalizeRoleColor(selectedLaunchRole.color),
              prompt: selectedLaunchRole.prompt || '',
              enforcement: selectedLaunchRole.default_enforcement || 'prompt_only'
            } : {};
            const resp = await createNewChat({ cwd, command, args, ...roleOpts });
            closeModal();
            if (PURE_SHELLS.has(command.toLowerCase())) {
              showToast('新终端已启动 (PID ' + resp.wt_pid + ')');
              await refreshConversationsList(false);
              const freshTab = store.tabs.find(t => t.wt_pid === resp.wt_pid) || {
                wt_pid: resp.wt_pid,
                title: command,
                cwd: resp.cwd || cwd || ''
              };
              openPureTerminal(resp.wt_pid, freshTab);
              return;
            }
            showToast('新对话已启动 (PID ' + resp.wt_pid + ')');
            await refreshConversationsList(false);
            await openConversation({ conversationId: '', pid: resp.wt_pid });
          }
        } catch (e) {
          submitting = false;
          if (!modalClosed) updatePreview();
          showToast('启动失败：' + e.message);
        }
      };

      updatePreview();
    }
  });
}

// Session Role Editor Modal
function openRoleModalForTarget({ conversationId = '', pid = 0 } = {}) {
  const normPid = Number(pid || 0);
  const tab = store.tabs.find(t =>
    (conversationId && t.conversation_id === conversationId) ||
    (normPid > 0 && Number(t.wt_pid || 0) === normPid)
  );
  const hist = !tab && conversationId
    ? store.conversations.find(c => c.conversation_id === conversationId)
    : null;
  const resolvedCid = conversationId || (tab && tab.conversation_id) || '';
  const resolvedPid = normPid || (tab && Number(tab.wt_pid || 0)) || (hist && Number(hist.bound_pid || 0)) || 0;
  const isCurrentActive = !store.active.rootConversationId && (
    (resolvedCid && store.active.conversationId === resolvedCid) ||
    (resolvedPid > 0 && Number(store.active.boundPid || 0) === resolvedPid)
  );
  const title = cleanDisplayTitle(
    (tab && tab.title) || (hist && hist.title) || (isCurrentActive ? store.active.title : '')
  ) || shortConvId(resolvedCid) || (resolvedPid > 0 ? ('终端 #' + resolvedPid) : '当前会话');
  const provider = (tab && tab.provider) || (hist && hist.provider) || (isCurrentActive ? store.active.provider : '') || '';
  const roleSummary = (isCurrentActive && store.active.role) || (tab && tab.role) || (hist && hist.role) || null;
  openRoleModal({
    conversationId: resolvedCid,
    pid: resolvedPid,
    title,
    provider,
    roleSummary
  });
}

async function openRoleModal({ conversationId = '', pid = 0, title = '', provider = '', roleSummary = null } = {}) {
  if (!conversationId && !(Number(pid || 0) > 0)) {
    showToast('请先选择一个会话');
    return;
  }
  const openSeq = ++roleModalOpenSeq;
  const presetBundle = await ensureRolePresets();
  if (openSeq !== roleModalOpenSeq) return;

  const presets = (presetBundle && Array.isArray(presetBundle.presets) && presetBundle.presets.length > 0)
    ? presetBundle.presets
    : FALLBACK_ROLE_PRESETS.presets;
  const colors = ROLE_COLORS.slice();
  const cliSupportMap = (presetBundle && presetBundle.cli_support) || FALLBACK_ROLE_PRESETS.cli_support;

  const cliKey = inferCliKey(provider, conversationId);
  const cliMode = cliKey ? (cliSupportMap[cliKey] || '') : '';
  let cliHintCls = 'neutral';
  let cliHintHtml = '<span>按当前 CLI 自动适配生效</span>';
  if (cliMode === 'hook') {
    cliHintCls = 'hook';
    cliHintHtml = UI_SVG_BOLT + '<span>Hook 原生实时生效</span>';
  } else if (cliMode === 'send_compat') {
    cliHintCls = 'compat';
    cliHintHtml = UI_SVG_CHAT + '<span>发消息时自动注入生效</span>';
  }

  const findPreset = rid => presets.find(p => p.role_id === rid) || null;
  const defaultPreset = presets[0] || FALLBACK_ROLE_PRESETS.presets[0];

  const hasExistingRole = !!(roleSummary && roleBadgeText(roleSummary));
  const initRoleId = (roleSummary && roleSummary.role_id) || defaultPreset.role_id || 'coordinator';
  const hasExtraHint = !!(roleSummary && roleSummary.has_extra_constraints);
  const hasCustomPromptHint = !!(roleSummary && roleSummary.has_custom_prompt);
  const state = {
    hasExistingRole,
    roleId: initRoleId,
    name: (roleSummary && roleSummary.name) || '',
    badge: (roleSummary && roleSummary.badge) || '',
    color: normalizeRoleColor((roleSummary && roleSummary.color) || defaultPreset.color),
    prompt: '',
    extraConstraints: '',
    enforcement: (roleSummary && roleSummary.enforcement) || 'prompt_only',
    hasExtraHint,
    hasCustomPromptHint,
    loadingDetail: hasExistingRole && (hasExtraHint || hasCustomPromptHint || initRoleId === 'custom'),
    loadDetailError: '',
    dirtyFields: new Set(),
    saving: false
  };

  const initPreset = findPreset(state.roleId) || defaultPreset;
  if (!findPreset(state.roleId)) {
    state.roleId = initPreset.role_id;
  }
  if (!state.name) state.name = initPreset.name || '';
  if (!state.badge) state.badge = initPreset.badge || '';
  if (!roleSummary) {
    state.color = normalizeRoleColor(initPreset.color);
    state.prompt = initPreset.prompt || '';
    state.enforcement = initPreset.default_enforcement || 'prompt_only';
  } else {
    state.prompt = state.roleId === 'custom' ? '' : (initPreset.prompt || '');
  }

  const subtitleLabel = title ? ('设置会话角色 · ' + title) : '设置会话角色';
  const bodyHtml = ''
    + '<div class="role-load-err-bar hidden" id="roleLoadErrBar">'
    + '<span id="roleLoadErrText">加载当前角色详情失败，为避免覆盖原约束请先重试</span>'
    + '<button type="button" class="btn-secondary" id="btnRetryRoleDetail" style="height:26px;padding:0 10px;font-size:12px">重试</button>'
    + '</div>'
    + '<div class="role-modal-top">'
    + '<div class="role-modal-preview-wrap">'
    + '<span class="role-modal-preview-label">徽标预览</span>'
    + '<span id="roleLivePreview"></span>'
    + '</div>'
    + '<span class="role-modal-cli-hint ' + cliHintCls + '" title="' + escapeHtml(cliKey ? ('当前 CLI: ' + cliKey) : '会话角色生效机制') + '">' + cliHintHtml + '</span>'
    + '</div>'
    + '<div class="field-group">'
    + '<label class="field-label">快捷切换角色预设</label>'
    + '<div class="role-preset-row" id="rolePresetRow">'
    + presets.map(p => {
      const col = normalizeRoleColor(p.color);
      return '<button type="button" class="role-preset-chip role-color-' + col + '" data-role-preset="' + escapeHtml(p.role_id) + '">'
        + '<span class="role-preset-dot" aria-hidden="true"></span>'
        + '<span>' + escapeHtml(p.badge || p.name || p.role_id) + '</span>'
        + '</button>';
    }).join('')
    + '</div>'
    + '</div>'
    + '<div class="role-badge-color-row">'
    + '<div class="field-group role-badge-col">'
    + '<div class="role-field-head"><label class="field-label" for="roleBadgeInput">徽标名（可自定义）</label><span class="role-field-meta" id="roleBadgeCount">0/12</span></div>'
    + '<input class="field-input" id="roleBadgeInput" maxlength="12" placeholder="如：话事人、总调度、Android评审">'
    + '</div>'
    + '<div class="field-group role-color-col">'
    + '<label class="field-label">徽标颜色</label>'
    + '<div class="role-color-dots" id="roleColorDots" role="group" aria-label="选择徽标颜色">'
    + colors.map(c => {
      const label = ROLE_COLOR_LABELS[c] || ROLE_COLOR_LABELS.slate;
      return '<button type="button" class="role-color-dot-btn role-color-' + c
        + '" data-role-color="' + c
        + '" title="' + escapeHtml(label)
        + '" aria-label="' + escapeHtml(label)
        + '" aria-pressed="false"><span class="role-color-swatch" aria-hidden="true"></span></button>';
    }).join('')
    + '</div>'
    + '</div>'
    + '</div>'
    + '<div class="field-group" id="rolePromptGroup">'
    + '<div class="role-field-head">'
    + '<label class="field-label" id="rolePromptLabel" for="rolePromptInput">角色职责与红线</label>'
    + '<span class="role-field-meta">'
    + '<button type="button" class="role-clear-mini hidden" id="btnResetRolePrompt">恢复默认</button>'
    + '<span id="rolePromptCount">0/' + ROLE_PROMPT_MAX_RUNES + '</span>'
    + '</span>'
    + '</div>'
    + '<textarea class="field-textarea role-prompt-textarea" id="rolePromptInput" rows="4" placeholder="描述该会话的核心职责、工作边界与禁止事项..."></textarea>'
    + '<div class="role-field-err hidden" id="rolePromptErr" role="alert"></div>'
    + '</div>'
    + '<div class="field-group">'
    + '<div class="role-field-head">'
    + '<label class="field-label" for="roleExtraInput">临时附加约束（可选）</label>'
    + '<span class="role-field-meta">'
    + '<button type="button" class="role-clear-mini hidden" id="btnClearRoleExtra">清空</button>'
    + '<span id="roleExtraCount">0/' + ROLE_EXTRA_MAX_RUNES + '</span>'
    + '</span>'
    + '</div>'
    + '<textarea class="field-textarea" id="roleExtraInput" rows="2" placeholder="如：今天只审不推代码；优先派子 Agent 实施"></textarea>'
    + '<div class="role-field-err hidden" id="roleExtraErr" role="alert"></div>'
    + '</div>'
    + '<div class="role-guard-box" id="roleGuardBox">'
    + '<div class="role-guard-info">'
    + '<div class="role-guard-title">' + UI_SVG_LOCK + ' 开启写代码硬拦截（Guard Write）</div>'
    + '<div class="role-guard-desc" id="roleGuardDesc">仅拦截仓库代码编辑工具，放行 scratch 与协同命令</div>'
    + (cliMode === 'send_compat'
      ? '<div class="role-guard-warn" id="roleGuardCliWarn">当前 CLI 走发消息自动注入模式，硬拦截在 agy / claude Hook 下强生效</div>'
      : '')
    + '</div>'
    + '<label class="role-switch" title="切换写代码硬拦截">'
    + '<input type="checkbox" id="roleGuardToggle">'
    + '<span class="role-switch-track"></span>'
    + '</label>'
    + '</div>';

  const footHtml = '<div class="role-modal-foot">'
    + '<button type="button" class="btn-danger-ghost' + (state.hasExistingRole ? '' : ' hidden') + '" id="btnClearSessionRole">清除角色</button>'
    + '<div class="role-modal-foot-right">'
    + '<button type="button" class="btn-secondary" id="btnCancelRole">取消</button>'
    + '<button type="button" class="btn-primary" id="btnSaveRole">保存生效</button>'
    + '</div>'
    + '</div>';

  openModal({
    title: subtitleLabel,
    bodyHtml,
    footHtml,
    onMount() {
      const previewEl = $('roleLivePreview');
      const presetRow = $('rolePresetRow');
      const badgeInput = $('roleBadgeInput');
      const badgeCount = $('roleBadgeCount');
      const colorDots = $('roleColorDots');
      const promptLabel = $('rolePromptLabel');
      const promptInput = $('rolePromptInput');
      const promptCount = $('rolePromptCount');
      const promptErr = $('rolePromptErr');
      const btnResetPrompt = $('btnResetRolePrompt');
      const extraInput = $('roleExtraInput');
      const extraCount = $('roleExtraCount');
      const extraErr = $('roleExtraErr');
      const btnClearExtra = $('btnClearRoleExtra');
      const guardBox = $('roleGuardBox');
      const guardDesc = $('roleGuardDesc');
      const guardToggle = $('roleGuardToggle');
      const btnClearRole = $('btnClearSessionRole');
      const btnCancel = $('btnCancelRole');
      const btnSave = $('btnSaveRole');

      let activeComposingEl = null;
      let customPromptDraft = state.roleId === 'custom' ? state.prompt : '';
      const savedPresetPrompts = new Map();
      const isSameModalOpen = () => openSeq === roleModalOpenSeq && !modalRoot.classList.contains('hidden');

      const syncUi = () => {
        const curPreset = findPreset(state.roleId) || defaultPreset;
        const isCustom = state.roleId === 'custom';
        const supportsGuard = curPreset ? curPreset.supports_guard_write !== false : true;
        if (!supportsGuard && state.enforcement === 'guard_write') {
          state.enforcement = 'prompt_only';
        }

        presetRow.querySelectorAll('[data-role-preset]').forEach(btn => {
          btn.classList.toggle('active', btn.dataset.rolePreset === state.roleId);
        });
        colorDots.querySelectorAll('[data-role-color]').forEach(btn => {
          const isAct = btn.dataset.roleColor === state.color;
          btn.classList.toggle('active', isAct);
          btn.setAttribute('aria-pressed', isAct ? 'true' : 'false');
          const swatch = btn.querySelector('.role-color-swatch');
          if (swatch) swatch.textContent = isAct ? '✓' : '';
        });

        if (activeComposingEl !== badgeInput && badgeInput.value !== state.badge) badgeInput.value = state.badge;
        badgeCount.textContent = runeCount(state.badge) + '/12';

        const limits = validateRoleTextLimits(state.prompt, state.extraConstraints);
        const hasLimitErr = !limits.ok;

        promptLabel.textContent = isCustom ? '角色职责与红线（必填）' : '角色职责与红线';
        if (activeComposingEl !== promptInput && promptInput.value !== state.prompt) {
          promptInput.value = state.prompt;
        }
        promptCount.textContent = limits.prompt.counterText;
        promptCount.classList.toggle('is-over-limit', limits.prompt.over);
        promptInput.classList.toggle('is-over-limit', limits.prompt.over);
        promptInput.setAttribute('aria-invalid', limits.prompt.over ? 'true' : 'false');
        if (promptErr) {
          promptErr.textContent = limits.prompt.errorText;
          promptErr.classList.toggle('hidden', !limits.prompt.over);
          if (limits.prompt.over) promptInput.setAttribute('aria-describedby', 'rolePromptErr');
          else promptInput.removeAttribute('aria-describedby');
        }
        const defaultPrompt = String((curPreset && curPreset.prompt) || '').trim();
        const canResetPrompt = !isCustom && state.prompt.trim() !== defaultPrompt;
        btnResetPrompt.classList.toggle('hidden', !canResetPrompt);

        if (activeComposingEl !== extraInput && extraInput.value !== state.extraConstraints) {
          extraInput.value = state.extraConstraints;
        }
        extraCount.textContent = limits.extra.counterText;
        extraCount.classList.toggle('is-over-limit', limits.extra.over);
        extraInput.classList.toggle('is-over-limit', limits.extra.over);
        extraInput.setAttribute('aria-invalid', limits.extra.over ? 'true' : 'false');
        if (extraErr) {
          extraErr.textContent = limits.extra.errorText;
          extraErr.classList.toggle('hidden', !limits.extra.over);
          if (limits.extra.over) extraInput.setAttribute('aria-describedby', 'roleExtraErr');
          else extraInput.removeAttribute('aria-describedby');
        }
        btnClearExtra.classList.toggle('hidden', !state.extraConstraints.trim());

        guardBox.classList.toggle('disabled', !supportsGuard);
        guardToggle.disabled = !supportsGuard;
        guardToggle.checked = supportsGuard && state.enforcement === 'guard_write';
        guardDesc.textContent = supportsGuard
          ? '仅拦截仓库代码编辑工具，放行 scratch 与协同命令'
          : '研发工程师默认允许正常编辑仓库代码，不启用写代码硬拦截';

        btnClearRole.classList.toggle('hidden', !state.hasExistingRole);
        const errBarEl = $('roleLoadErrBar');
        const errTxtEl = $('roleLoadErrText');
        if (errBarEl) {
          errBarEl.classList.toggle('hidden', !state.loadDetailError);
          if (errTxtEl && state.loadDetailError) errTxtEl.textContent = state.loadDetailError;
        }
        btnSave.disabled = state.saving || state.loadingDetail || Boolean(state.loadDetailError) || hasLimitErr;
        btnSave.title = hasLimitErr && limits.firstViolation ? limits.firstViolation.errorText : '';
        if (!state.saving) {
          btnSave.textContent = state.loadingDetail ? '加载中...' : (state.loadDetailError ? '请先重试加载' : '保存生效');
        }

        const previewRole = {
          role_id: state.roleId,
          name: state.name || state.badge,
          badge: state.badge.trim() || (curPreset && curPreset.badge) || '角色',
          color: state.color,
          enforcement: guardToggle.checked ? 'guard_write' : 'prompt_only',
          has_extra_constraints: !!state.extraConstraints.trim() || (!state.dirtyFields.has('extraConstraints') && state.hasExtraHint)
        };
        previewEl.className = 'role-pill role-color-' + normalizeRoleColor(previewRole.color);
        previewEl.innerHTML = renderRolePillInnerHtml(previewRole);
      };

      const setSaving = busy => {
        state.saving = busy;
        const limitInvalid = !validateRoleTextLimits(state.prompt, state.extraConstraints).ok;
        btnSave.disabled = busy || state.loadingDetail || Boolean(state.loadDetailError) || limitInvalid;
        btnCancel.disabled = busy;
        btnClearRole.disabled = busy;
      };

      presetRow.querySelectorAll('[data-role-preset]').forEach(btn => {
        btn.onclick = () => {
          const rid = btn.dataset.rolePreset;
          const p = findPreset(rid);
          if (!p) return;
          const prevRoleId = state.roleId;
          if (prevRoleId === p.role_id) return;
          if (prevRoleId === 'custom') {
            customPromptDraft = state.prompt;
          } else if (savedPresetPrompts.has(prevRoleId) || state.dirtyFields.has('prompt')) {
            savedPresetPrompts.set(prevRoleId, state.prompt);
          }
          state.dirtyFields.add('roleId');
          state.dirtyFields.add('name');
          state.dirtyFields.add('badge');
          state.dirtyFields.add('color');
          state.dirtyFields.add('prompt');
          state.roleId = p.role_id;
          state.name = p.name || p.badge || p.role_id;
          state.badge = p.badge || p.name || '';
          state.color = normalizeRoleColor(p.color);
          if (p.role_id === 'custom') {
            state.prompt = customPromptDraft;
          } else if (savedPresetPrompts.has(p.role_id)) {
            state.prompt = savedPresetPrompts.get(p.role_id);
          } else {
            state.prompt = p.prompt || '';
          }
          if (!p.supports_guard_write) {
            state.enforcement = 'prompt_only';
            state.dirtyFields.add('enforcement');
          } else if (state.enforcement !== 'guard_write') {
            state.enforcement = p.default_enforcement || 'prompt_only';
          }
          syncUi();
          if (p.role_id === 'custom') {
            promptInput.focus();
          } else {
            badgeInput.focus();
          }
        };
      });

      colorDots.querySelectorAll('[data-role-color]').forEach(btn => {
        btn.onclick = () => {
          state.dirtyFields.add('color');
          state.color = normalizeRoleColor(btn.dataset.roleColor);
          syncUi();
        };
      });

      const applyBadgeInput = () => {
        state.dirtyFields.add('badge');
        state.badge = truncateRunes(badgeInput.value, 12);
        syncUi();
      };
      const applyPromptInput = () => {
        state.dirtyFields.add('prompt');
        state.prompt = promptInput.value;
        if (state.roleId === 'custom') {
          customPromptDraft = state.prompt;
        }
        syncUi();
      };
      const applyExtraInput = () => {
        state.dirtyFields.add('extraConstraints');
        state.extraConstraints = extraInput.value;
        state.hasExtraHint = !!state.extraConstraints.trim();
        syncUi();
      };

      const bindImeSafeInput = (el, handler) => {
        el.addEventListener('compositionstart', () => { activeComposingEl = el; });
        el.addEventListener('compositionend', () => {
          if (activeComposingEl === el) activeComposingEl = null;
          handler();
        });
        el.oninput = e => {
          if (e && e.isComposing) return;
          handler();
        };
      };
      bindImeSafeInput(badgeInput, applyBadgeInput);
      bindImeSafeInput(promptInput, applyPromptInput);
      bindImeSafeInput(extraInput, applyExtraInput);

      btnResetPrompt.onclick = () => {
        const curPreset = findPreset(state.roleId);
        if (!curPreset || curPreset.role_id === 'custom') return;
        state.prompt = curPreset.prompt || '';
        savedPresetPrompts.delete(curPreset.role_id);
        state.dirtyFields.add('prompt');
        syncUi();
        promptInput.focus();
      };
      btnClearExtra.onclick = () => {
        state.dirtyFields.add('extraConstraints');
        state.extraConstraints = '';
        state.hasExtraHint = false;
        syncUi();
        extraInput.focus();
      };
      guardToggle.onchange = () => {
        state.dirtyFields.add('enforcement');
        state.enforcement = guardToggle.checked ? 'guard_write' : 'prompt_only';
        syncUi();
      };

      const submitSave = async () => {
        if (state.saving || state.loadingDetail || state.loadDetailError) return;
        if (promptInput && state.prompt !== promptInput.value) state.prompt = promptInput.value;
        if (extraInput && state.extraConstraints !== extraInput.value) state.extraConstraints = extraInput.value;
        const curPreset = findPreset(state.roleId) || defaultPreset;
        const badge = state.badge.trim();
        if (!badge) {
          showToast('请填写徽标名（1~12 字）');
          badgeInput.focus();
          return;
        }
        const isCustom = state.roleId === 'custom';
        const promptVal = state.prompt.trim();
        const extraVal = state.extraConstraints.trim();
        const limits = validateRoleTextLimits(state.prompt, state.extraConstraints);
        if (!promptVal || limits.prompt.count === 0) {
          showToast('请填写角色职责与红线（内置预设可点恢复默认）');
          promptInput.focus();
          return;
        }
        if (!limits.ok && limits.firstViolation) {
          syncUi();
          showToast(limits.firstViolation.errorText);
          (limits.firstViolation.field === 'prompt' ? promptInput : extraInput).focus();
          return;
        }
        const supportsGuard = curPreset ? curPreset.supports_guard_write !== false : true;
        const enforcement = (supportsGuard && state.enforcement === 'guard_write') ? 'guard_write' : 'prompt_only';
        const nameVal = isCustom ? badge : ((curPreset && curPreset.name) || badge);

        setSaving(true);
        btnSave.textContent = '保存中...';
        try {
          const resp = await saveSessionRole({
            conversationId,
            pid,
            roleId: state.roleId,
            name: nameVal,
            badge,
            color: normalizeRoleColor(state.color),
            prompt: promptVal,
            extraConstraints: extraVal,
            enforcement
          });
          const summary = (resp && resp.summary !== undefined)
            ? resp.summary
            : {
                role_id: state.roleId,
                name: nameVal,
                badge,
                color: normalizeRoleColor(state.color),
                enforcement,
                has_extra_constraints: !!extraVal,
                has_custom_prompt: !isCustom && promptVal !== String((curPreset && curPreset.prompt) || '').trim(),
                rev: (resp && resp.role && resp.role.rev) || 1
              };
          if (isSameModalOpen()) closeModal();
          syncSessionRoleState({ conversationId, pid, summary });
          showToast('角色已生效：' + badge);
        } catch (err) {
          const limitData = err && err.data && err.data.code === 'role_limit_exceeded' ? err.data : null;
          if (isSameModalOpen()) {
            setSaving(false);
            btnSave.textContent = '保存生效';
            if (limitData) {
              const isPromptField = limitData.field === 'prompt';
              const targetErrEl = isPromptField ? promptErr : extraErr;
              const targetErrId = isPromptField ? 'rolePromptErr' : 'roleExtraErr';
              const targetInput = isPromptField ? promptInput : extraInput;
              const targetCount = isPromptField ? promptCount : extraCount;
              const limitMsg = formatRoleLimitExceededMessage(limitData);
              if (targetErrEl) {
                targetErrEl.textContent = limitMsg;
                targetErrEl.classList.remove('hidden');
              }
              if (targetCount) {
                const maxR = Number(limitData.max_runes || (isPromptField ? ROLE_PROMPT_MAX_RUNES : ROLE_EXTRA_MAX_RUNES));
                const attR = Number(limitData.attempted_runes || 0);
                const ovR = Number(limitData.overflow_runes || Math.max(0, attR - maxR));
                if (attR > maxR) {
                  targetCount.textContent = attR + '/' + maxR + '（超出 ' + ovR + ' 字）';
                }
                targetCount.classList.add('is-over-limit');
              }
              if (targetInput) {
                targetInput.classList.add('is-over-limit');
                targetInput.setAttribute('aria-invalid', 'true');
                targetInput.setAttribute('aria-describedby', targetErrId);
                targetInput.focus();
              }
            }
          }
          showToast(limitData ? formatRoleLimitExceededMessage(limitData) : ('保存角色失败：' + err.message));
        }
      };

      btnSave.onclick = submitSave;
      btnCancel.onclick = closeModal;
      btnClearRole.onclick = async () => {
        if (state.saving) return;
        setSaving(true);
        btnClearRole.textContent = '清除中...';
        try {
          await saveSessionRole({ conversationId, pid, clear: true });
          if (isSameModalOpen()) closeModal();
          syncSessionRoleState({ conversationId, pid, summary: null });
          showToast('已清除该会话角色');
        } catch (err) {
          if (isSameModalOpen()) {
            setSaving(false);
            btnClearRole.textContent = '清除角色';
          }
          showToast('清除角色失败：' + err.message);
        }
      };

      const onKeySave = e => {
        if (e.isComposing || e.keyCode === 229) return;
        if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
          e.preventDefault();
          submitSave();
        }
      };
      badgeInput.onkeydown = onKeySave;
      promptInput.onkeydown = onKeySave;
      extraInput.onkeydown = onKeySave;

      syncUi();

      // Fetch authoritative full role details (prompt / extra_constraints / enforcement) in background.
      const fetchRoleDetail = () => {
        state.loadingDetail = true;
        state.loadDetailError = '';
        syncUi();
        fetchSessionRole({ conversationId, pid }).then(resp => {
          if (!isSameModalOpen()) return;
          const full = resp && resp.role;
          state.hasExistingRole = !!(full && roleBadgeText(full));
          if (full) {
            const matchedPreset = findPreset(full.role_id);
            const resolvedRoleId = matchedPreset ? matchedPreset.role_id : (full.role_id || 'custom');
            const resolvedPrompt = (typeof full.prompt === 'string' && full.prompt.trim())
              ? full.prompt
              : ((matchedPreset && matchedPreset.prompt) || '');
            if (resolvedRoleId === 'custom') {
              if (!customPromptDraft) customPromptDraft = resolvedPrompt;
            } else if (resolvedPrompt && resolvedPrompt.trim() !== String((matchedPreset && matchedPreset.prompt) || '').trim()) {
              if (!savedPresetPrompts.has(resolvedRoleId)) {
                savedPresetPrompts.set(resolvedRoleId, resolvedPrompt);
              }
            }
            if (!state.dirtyFields.has('roleId')) {
              state.roleId = resolvedRoleId;
            }
            if (!state.dirtyFields.has('name')) {
              state.name = full.name || (matchedPreset && matchedPreset.name) || full.badge || '';
            }
            if (!state.dirtyFields.has('badge')) {
              state.badge = truncateRunes(full.badge || (matchedPreset && matchedPreset.badge) || '', 12);
            }
            if (!state.dirtyFields.has('color')) {
              state.color = normalizeRoleColor(full.color || (matchedPreset && matchedPreset.color));
            }
            if (!state.dirtyFields.has('prompt') && !state.dirtyFields.has('roleId')) {
              state.prompt = resolvedPrompt;
            }
            if (!state.dirtyFields.has('extraConstraints')) {
              state.extraConstraints = typeof full.extra_constraints === 'string' ? full.extra_constraints : '';
              state.hasExtraHint = !!state.extraConstraints.trim();
            }
            if (!state.dirtyFields.has('enforcement')) {
              state.enforcement = full.enforcement === 'guard_write' ? 'guard_write' : 'prompt_only';
            }
          }
          state.loadDetailError = '';
        }).catch(err => {
          if (!isSameModalOpen()) return;
          if (state.hasExistingRole) {
            state.loadDetailError = '加载角色详情失败（' + ((err && err.message) || '网络异常') + '），为避免覆盖原约束请重试';
          }
        }).finally(() => {
          if (!isSameModalOpen()) return;
          state.loadingDetail = false;
          syncUi();
        });
      };
      const btnRetryRoleDetail = $('btnRetryRoleDetail');
      if (btnRetryRoleDetail) {
        btnRetryRoleDetail.onclick = () => fetchRoleDetail();
      }
      fetchRoleDetail();
    }
  });
}

// Two-in-one Name & Alias Modal (upgraded from Rename / Auto-title Modal)
const ALIAS_MAX_RUNES = 16;
const ALIAS_VALID_RE = /^[\p{L}\p{N}_-]{1,16}$/u;
const ALIAS_RESERVED_WORDS = new Set([
  'local', 'self', 'all', 'host', 'guest', 'everyone', 'here', 'system', 'root', 'admin', 'none', 'null',
  'list', 'set', 'show', 'get', 'clear'
]);
function validateSessionAliasLocal(raw) {
  const s = String(raw || '').trim();
  if (!s) return '';
  if (/^-/.test(s)) return '别名不能以连字符(-)开头（避免与命令行参数冲突）';
  if (!ALIAS_VALID_RE.test(s)) return '别名仅支持 1～16 位中英文、数字、下划线或连字符';
  if (!/[\p{L}\p{N}]/u.test(s)) return '别名至少需要包含 1 个字母或数字';
  if (/^\d+$/.test(s)) return '别名不能为纯数字，请包含至少一个字母或汉字';
  if (/^[0-9a-f]{4}$/i.test(s)) return '别名不能为 4 位十六进制短码，请换一个名称';
  if (ALIAS_RESERVED_WORDS.has(s.toLowerCase())) return '「' + s + '」为系统保留字，请换一个别名';
  return '';
}
let titleModalOpenSeq = 0;

function openTitleModalForTarget({ conversationId = '', pid = 0, focusField = 'alias' } = {}) {
  const normPid = Number(pid || 0);
  const tab = store.tabs.find(t =>
    (conversationId && t.conversation_id === conversationId) ||
    (normPid > 0 && Number(t.wt_pid || 0) === normPid)
  );
  const hist = !tab && conversationId
    ? store.conversations.find(c => c.conversation_id === conversationId)
    : null;
  const resolvedCid = conversationId || (tab && tab.conversation_id) || '';
  const resolvedPid = normPid || (tab && Number(tab.wt_pid || 0)) || (hist && Number(hist.bound_pid || 0)) || 0;
  const isCurrentActive = !store.active.rootConversationId && (
    (resolvedCid && store.active.conversationId === resolvedCid) ||
    (resolvedPid > 0 && Number(store.active.boundPid || 0) === resolvedPid)
  );
  const curTitle = cleanDisplayTitle(
    (isCurrentActive ? store.active.title : '') || (tab && tab.title) || (hist && hist.title) || ''
  );
  const curAlias = String(
    (isCurrentActive ? store.active.alias : '') || (tab && tab.alias) || (hist && hist.alias) || ''
  ).trim();
  openTitleModal({
    conversationId: resolvedCid,
    pid: resolvedPid,
    initialTitle: curTitle,
    initialAlias: curAlias,
    focusField
  });
}

function openTitleModal(opts = {}) {
  const a = store.active;
  const conversationId = opts.conversationId !== undefined ? String(opts.conversationId || '') : (a.conversationId || '');
  const pid = opts.pid !== undefined ? Number(opts.pid || 0) : Number(a.boundPid || 0);
  const hasConv = !!conversationId;
  if (!hasConv && pid <= 0) {
    showToast('请先选择一个会话');
    return;
  }
  const initialAlias = opts.initialAlias !== undefined ? String(opts.initialAlias || '').trim() : String(a.alias || '').trim();
  const initialTitle = opts.initialTitle !== undefined ? String(opts.initialTitle || '') : cleanDisplayTitle(a.title || '');
  const focusField = opts.focusField || 'alias';
  const short = shortConvId(conversationId) || (pid > 0 ? ('PID ' + pid) : '#xxxx');
  const openSeq = ++titleModalOpenSeq;

  const bodyHtml = ''
    + ((initialAlias || (short && short !== '#xxxx'))
      ? '<div class="alias-copy-row">'
        + (initialAlias
          ? '<button type="button" class="alias-copy-btn" id="btnCopyModalAlias">复制别名 ' + escapeHtml('@' + initialAlias) + '</button>'
          : '')
        + (short && short !== '#xxxx'
          ? '<button type="button" class="alias-copy-btn" id="btnCopyModalShort">复制短码 ' + escapeHtml(short) + '</button>'
          : '')
        + '</div>'
      : '')
    + '<div class="field-group">'
    + '<div class="role-field-head">'
    + '<label class="field-label" for="sessionAliasInput">会话别名（短代号，用于 @ 提及）</label>'
    + '<span class="role-field-meta" id="sessionAliasCount">0/16</span>'
    + '</div>'
    + '<div class="alias-input-row">'
    + '<input class="field-input" id="sessionAliasInput" maxlength="16" placeholder="如：话事人、安卓端、服务端" autocomplete="off" spellcheck="false">'
    + '<span class="alias-preview-slot" id="sessionAliasPreview"></span>'
    + '<button type="button" class="btn-secondary" id="btnClearAliasInput" style="height:36px;padding:0 11px">清空</button>'
    + '</div>'
    + '<div class="alias-help-text">1～16 字，支持中英文/数字/<code>_</code>/<code>-</code>，全局唯一，保留原 <code>' + escapeHtml(short) + '</code> 短码，<code>/clear</code> 自动延续</div>'
    + '<div class="alias-conflict-box hidden" id="aliasConflictBox">'
    + '<span class="alias-conflict-text" id="aliasConflictText"></span>'
    + '<button type="button" class="alias-takeover-btn" id="btnForceTransferAlias">迁移到当前会话</button>'
    + '</div>'
    + '</div>'
    + '<div class="alias-modal-sep"></div>'
    + '<div class="field-group">'
    + '<label class="field-label" for="renameTitleInput">会话标题（任务描述）</label>'
    + '<input class="field-input" id="renameTitleInput" value="' + escapeHtml(initialTitle) + '" placeholder="输入会话任务标题..."' + (hasConv ? '' : ' disabled') + '>'
    + (hasConv
      ? '<div class="title-action-chips">'
        + '<button type="button" class="btn-secondary" id="btnResetTitle" style="height:30px;padding:0 11px;font-size:12px">恢复默认</button>'
        + '<button type="button" class="btn-secondary" id="btnAutoTitle" style="height:30px;padding:0 11px;font-size:12px">' + UI_SVG_SPARKLE + ' AI 总结</button>'
        + '</div>'
      : '<div class="alias-title-disabled-hint">首条消息写入后可修改会话标题，会话别名现即可提前设置。</div>')
    + '</div>';

  const footHtml = '<button type="button" class="btn-secondary" id="btnCancelTitleModal">取消</button>'
    + '<button type="button" class="btn-primary" id="btnSaveTitle">保存生效</button>';

  openModal({
    title: '名称与别名',
    bodyHtml,
    footHtml,
    onMount() {
      const aliasInput = $('sessionAliasInput');
      const aliasCount = $('sessionAliasCount');
      const aliasPreview = $('sessionAliasPreview');
      const btnClearAlias = $('btnClearAliasInput');
      const conflictBox = $('aliasConflictBox');
      const conflictText = $('aliasConflictText');
      const btnTakeover = $('btnForceTransferAlias');
      const titleInput = $('renameTitleInput');
      const btnResetTitle = $('btnResetTitle');
      const btnAutoTitle = $('btnAutoTitle');
      const btnCopyModalAlias = $('btnCopyModalAlias');
      const btnCopyModalShort = $('btnCopyModalShort');
      const btnCancel = $('btnCancelTitleModal');
      const btnSave = $('btnSaveTitle');

      if (btnCopyModalAlias) {
        btnCopyModalAlias.onclick = () => {
          const cur = (state.alias.trim() || baselineAlias);
          if (cur) copyText('@' + cur, '已复制会话别名 @' + cur);
        };
      }
      if (btnCopyModalShort && short && short !== '#xxxx') {
        btnCopyModalShort.onclick = () => copyText(short, '已复制会话短码 ' + short);
      }

      let baselineAlias = initialAlias;
      let baselineTitle = initialTitle;
      const state = {
        alias: initialAlias,
        title: initialTitle,
        saving: false,
        conflict: null
      };
      let composingEl = null;
      const isSameOpen = () => openSeq === titleModalOpenSeq && !modalRoot.classList.contains('hidden');

      const syncUi = () => {
        if (composingEl !== aliasInput && aliasInput.value !== state.alias) {
          aliasInput.value = state.alias;
        }
        const trimmedAlias = state.alias.trim();
        aliasCount.textContent = runeCount(state.alias) + '/' + ALIAS_MAX_RUNES;
        if (trimmedAlias) {
          aliasPreview.innerHTML = '<span class="alias-pill"><span class="alias-pill-text">' + escapeHtml('@' + trimmedAlias) + '</span></span>';
        } else {
          aliasPreview.innerHTML = '<span class="alias-preview-empty">未设别名</span>';
        }
        btnClearAlias.disabled = state.saving || !state.alias;
        btnSave.disabled = state.saving;
        btnCancel.disabled = state.saving;
        if (btnResetTitle) btnResetTitle.disabled = state.saving;
        if (btnAutoTitle) btnAutoTitle.disabled = state.saving;
        if (btnTakeover) btnTakeover.disabled = state.saving;

        if (state.conflict) {
          const c = state.conflict;
          const ownerTag = c.owner_short_id || (c.owner_pid > 0 ? ('PID ' + c.owner_pid) : '另一会话');
          const ownerKind = c.owner_active ? '活跃会话' : '历史会话';
          const ownerTitlePart = c.owner_title ? ('（' + c.owner_title + '）') : '';
          conflictText.textContent = '别名「' + (c.alias || trimmedAlias) + '」正被' + ownerKind + ' ' + ownerTag + ownerTitlePart + ' 占用';
          conflictBox.classList.remove('hidden');
        } else {
          conflictBox.classList.add('hidden');
        }
      };

      const applyAliasInput = () => {
        const cleaned = truncateRunes(aliasInput.value.replace(/^@+/, ''), ALIAS_MAX_RUNES);
        state.alias = cleaned;
        state.conflict = null;
        syncUi();
      };
      aliasInput.addEventListener('compositionstart', () => { composingEl = aliasInput; });
      aliasInput.addEventListener('compositionend', () => {
        if (composingEl === aliasInput) composingEl = null;
        applyAliasInput();
      });
      aliasInput.oninput = e => {
        if (e && e.isComposing) return;
        applyAliasInput();
      };

      btnClearAlias.onclick = () => {
        state.alias = '';
        state.conflict = null;
        syncUi();
        aliasInput.focus();
      };

      const saveAll = async ({ forceTransfer = false } = {}) => {
        if (state.saving) return;
        const nextAlias = state.alias.trim();
        const nextTitle = hasConv ? titleInput.value.trim() : baselineTitle;
        const aliasChanged = nextAlias !== baselineAlias;
        const titleChanged = hasConv && nextTitle !== baselineTitle;

        if (aliasChanged && nextAlias) {
          const localErr = validateSessionAliasLocal(nextAlias);
          if (localErr) {
            showToast(localErr);
            aliasInput.focus();
            return;
          }
        }
        if (!aliasChanged && !titleChanged) {
          closeModal();
          return;
        }

        state.saving = true;
        btnSave.textContent = '保存中...';
        syncUi();
        try {
          if (aliasChanged) {
            const resp = await setSessionAlias({
              conversationId,
              pid,
              alias: nextAlias,
              clear: !nextAlias,
              forceTransfer
            });
            const savedAlias = (resp && resp.alias !== undefined) ? String(resp.alias || '').trim() : nextAlias;
            const tf = (resp && resp.transferred_from && typeof resp.transferred_from === 'object') ? resp.transferred_from : null;
            baselineAlias = savedAlias;
            syncSessionAliasState({
              conversationId,
              pid,
              alias: savedAlias,
              clearOwnerCid: (tf && (tf.conversation_id || tf.conv_id)) || (state.conflict && state.conflict.owner_conversation_id) || '',
              clearOwnerPid: Number((tf && (tf.wt_pid || tf.pid)) || (state.conflict && state.conflict.owner_pid) || 0)
            });
            state.conflict = null;
          }
          if (titleChanged) {
            const resp = nextTitle
              ? await updateTitle({ conversationId, title: nextTitle })
              : await updateTitle({ conversationId, mode: 'reset' });
            const finalTitle = (resp && resp.title) || nextTitle;
            baselineTitle = finalTitle;
            if (!store.active.rootConversationId && store.active.conversationId === conversationId) {
              store.active.title = finalTitle;
            }
          }
          if (isSameOpen()) closeModal();
          renderChatHeader();
          refreshConversationsList(false);
          if (aliasChanged && titleChanged) showToast('名称与别名已保存');
          else if (aliasChanged) showToast(nextAlias ? ('别名已设为 @' + nextAlias) : '已清除会话别名');
          else showToast(nextTitle ? '标题已更新' : '已恢复默认标题');
        } catch (err) {
          if (isSameOpen()) {
            state.saving = false;
            btnSave.textContent = '保存生效';
            if (err && (err.status === 409 || err.code === 'alias_conflict')) {
              const d = (err.data && typeof err.data === 'object') ? err.data : {};
              state.conflict = {
                alias: nextAlias,
                owner_short_id: d.owner_short_id || '',
                owner_title: d.owner_title || '',
                owner_pid: Number(d.owner_pid || 0),
                owner_active: !!d.owner_active,
                owner_conversation_id: d.owner_conv_id || d.owner_conversation_id || ''
              };
              syncUi();
              return;
            }
            syncUi();
          }
          showToast('保存失败：' + err.message);
        }
      };

      const applyTitleAction = async mode => {
        if (state.saving || !hasConv) return;
        state.saving = true;
        syncUi();
        try {
          const resp = await updateTitle({ conversationId, mode });
          if (resp && resp.title) {
            baselineTitle = resp.title;
            if (!store.active.rootConversationId && store.active.conversationId === conversationId) {
              store.active.title = resp.title;
            }
            if (isSameOpen()) {
              titleInput.value = resp.title;
            }
          }
          if (isSameOpen()) {
            state.saving = false;
            syncUi();
          }
          renderChatHeader();
          refreshConversationsList(false);
          showToast(mode === 'auto' ? '已自动填充总结标题（可继续修改或点保存）' : '已恢复默认标题');
        } catch (err) {
          if (isSameOpen()) {
            state.saving = false;
            syncUi();
          }
          showToast('更新标题失败：' + err.message);
        }
      };

      btnSave.onclick = () => saveAll({ forceTransfer: false });
      btnCancel.onclick = closeModal;
      if (btnTakeover) btnTakeover.onclick = () => saveAll({ forceTransfer: true });
      if (btnAutoTitle) btnAutoTitle.onclick = () => applyTitleAction('auto');
      if (btnResetTitle) btnResetTitle.onclick = () => applyTitleAction('reset');

      const onEnterSave = e => {
        if (e.isComposing || e.keyCode === 229) return;
        if (e.key === 'Enter') {
          e.preventDefault();
          saveAll({ forceTransfer: false });
        }
      };
      aliasInput.onkeydown = onEnterSave;
      titleInput.onkeydown = onEnterSave;

      syncUi();
      if (focusField === 'title' && hasConv) {
        titleInput.focus();
        titleInput.select();
      } else {
        aliasInput.focus();
        aliasInput.select();
      }
    }
  });
}

// AStudio Remote Control Login & Unbind Modal (2-step flow when signed out)
function openAStudioModal({ onAuthenticated = null } = {}) {
  let pollTimer = null;
  let pollSeq = 0;
  let renderSeq = 0;
  let closed = false;
  const stopPoll = () => {
    pollSeq++;
    if (pollTimer) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
  };
  openModal({
    title: 'AStudio 远程控制',
    bodyHtml: '<div id="astudioModalBody"><div class="empty-hint" style="padding:12px">正在读取 AStudio 状态...</div></div>',
    footHtml: '<button type="button" class="btn-secondary" id="btnCloseAStudio">关闭</button>',
    onMount() {
      const wrap = $('astudioModalBody');
      const closeBtn = $('btnCloseAStudio');
      const prevClose = modalRoot._shareClose;
      const cleanup = () => {
        closed = true;
        stopPoll();
        if (typeof prevClose === 'function') prevClose();
      };
      modalRoot._shareClose = cleanup;
      closeBtn.onclick = () => closeModal();

      const renderStatus = async (refresh = false) => {
        stopPoll();
        const myRenderSeq = ++renderSeq;
        try {
          const st = await fetchAStudioStatus(refresh);
          if (closed || myRenderSeq !== renderSeq) return;

          if (!st.signed_in) {
            const localOutdated = !!(st.local_installed && st.local_version && !st.local_version_supported);
            const localStoppedNotice = localOutdated
              ? '<div class="auth-warn" style="margin-bottom:10px">'
                + '检测到本机 AStudio 版本为 ' + escapeHtml(st.local_version) + '，远程控制需要 3.8.6 及以上版本，请先升级 AStudio。'
                + '</div>'
              : ((st.local_installed && !st.local_running)
                ? '<div class="auth-warn" style="margin-bottom:10px;display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">'
                  + '<span>检测到本机 AStudio 尚未启动，请先启动并在桌面端开启远程控制。</span>'
                  + (st.can_launch
                    ? (remoteWebState.active
                      ? '<button type="button" class="btn-secondary is-restricted-disabled" disabled title="' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '">启动本机 AStudio（' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '）</button>'
                      : '<button type="button" class="btn-secondary" id="btnAStudioStartLocal">启动本机 AStudio</button>')
                    : '')
                  + '</div>'
                : '');
            wrap.innerHTML = ''
              + '<div style="display:flex;align-items:center;gap:8px;margin-bottom:12px">'
              + '<span class="status-badge idle">未登录</span>'
              + '<span style="font-size:12px;opacity:.75">两步完成接入：填链接（可选）→ 微信扫码</span>'
              + '</div>'
              + localStoppedNotice
              + (st.last_error ? '<div style="color:var(--danger-text);font-size:12px;margin-bottom:10px">' + escapeHtml(st.last_error) + '</div>' : '')
              + '<div class="field-group"><label class="field-label">1. 输入 AStudio 远控链接（可选，留空自动匹配在线桌面端）</label>'
              + '<input class="field-input" id="astudioTargetInput" value="' + escapeHtml(st.target_device_id || '') + '" placeholder="https://astudio.xf-yun.com/r/device-.../">'
              + '</div>'
              + '<div class="field-group"><label class="field-label">2. 微信扫码登录</label>'
              + '<div id="astudioQrBox"></div>'
              + '</div>'
              + '<div style="display:flex;gap:8px;margin-top:12px">'
              + '<button type="button" class="btn-primary" id="btnAStudioQr">微信扫码登录</button>'
              + '</div>';

            const startLocalSignedOutBtn = $('btnAStudioStartLocal');
            if (startLocalSignedOutBtn) {
              startLocalSignedOutBtn.onclick = async () => {
                const seq = pollSeq;
                startLocalSignedOutBtn.disabled = true;
                startLocalSignedOutBtn.textContent = '正在启动...';
                try {
                  await launchAStudioApp();
                  showToast('已启动本机 AStudio');
                  await new Promise(r => setTimeout(r, 2000));
                  if (!closed && myRenderSeq === renderSeq && seq === pollSeq) await renderStatus(true);
                } catch (lerr) {
                  if (!closed && myRenderSeq === renderSeq && seq === pollSeq) {
                    showToast('启动失败：' + lerr.message);
                    startLocalSignedOutBtn.disabled = false;
                    startLocalSignedOutBtn.textContent = '启动本机 AStudio';
                  }
                }
              };
            }

            let savedTargetId = (st.target_device_id || '').trim();
            const startWechatQrLogin = async () => {
              stopPoll();
              const seq = pollSeq;
              const qrBtnEl = $('btnAStudioQr');
              if (qrBtnEl) qrBtnEl.disabled = true;
              const qrBox = $('astudioQrBox');
              if (qrBox) {
                qrBox.innerHTML = '<div class="empty-hint" style="padding:8px">正在生成微信登录二维码...</div>';
              }
              try {
                const pendingRaw = ($('astudioTargetInput')?.value || '').trim();
                if (pendingRaw && pendingRaw !== savedTargetId) {
                  try {
                    const selRes = await selectAStudioDevice({ remoteUrl: pendingRaw });
                    invalidateAStudioSnapshotCaches();
                    if (closed || seq !== pollSeq) return;
                    if (selRes && selRes.target_device_id) {
                      savedTargetId = selRes.target_device_id;
                    }
                  } catch (bindErr) {
                    if (closed || seq !== pollSeq) return;
                    const errBox = $('astudioQrBox');
                    if (errBox) {
                      errBox.innerHTML = '<div style="color:var(--danger-text);font-size:12px">远控链接格式无效：' + escapeHtml(bindErr.message) + '</div>';
                    }
                    return;
                  }
                }
                const qr = await createAStudioWechatQR();
                if (closed || seq !== pollSeq) return;
                const liveQrBox = $('astudioQrBox');
                if (!liveQrBox) return;
                const safeDataUrl = (typeof qr.image_data_url === 'string' && /^data:image\/(png|jpeg|jpg|webp|gif);base64,/i.test(qr.image_data_url)) ? qr.image_data_url : '';
                const safeImgUrl = (typeof qr.image_url === 'string' && /^https:\/\//i.test(qr.image_url)) ? qr.image_url : '';
                const imgHtml = safeDataUrl
                  ? '<img src="' + escapeHtml(safeDataUrl) + '" alt="微信扫码登录" style="width:180px;height:180px;border-radius:8px;background:#fff;padding:6px;display:inline-block">'
                  : (safeImgUrl
                    ? '<a href="' + escapeHtml(safeImgUrl) + '" target="_blank" rel="noopener noreferrer">点击打开微信扫码二维码</a>'
                    : '<div style="color:var(--danger-text);font-size:12px">二维码链接不可用，请重试</div>');
                const fallbackLink = safeDataUrl && safeImgUrl
                  ? '<div style="margin-top:4px"><a href="' + escapeHtml(safeImgUrl) + '" target="_blank" rel="noopener noreferrer" style="font-size:12px;opacity:.75">若二维码未显示，点此新窗口打开</a></div>'
                  : '';
                liveQrBox.innerHTML = '<div style="text-align:center">' + imgHtml + fallbackLink
                  + '<div id="astudioQrHint" style="font-size:12px;opacity:.8;margin-top:6px">请使用微信扫码确认登录（60秒内有效）</div>'
                  + '<div id="astudioAccChoices" style="margin-top:8px"></div></div>';
                const liveBtnAfter = $('btnAStudioQr');
                if (liveBtnAfter) liveBtnAfter.textContent = '重新获取二维码';

                const deadline = Date.now() + Number(qr.expires_in_ms || 60000);
                const doPoll = async (accountId = '') => {
                  if (closed || seq !== pollSeq) return;
                  if (!accountId && Date.now() > deadline) {
                    const h = $('astudioQrHint');
                    if (h) h.textContent = '二维码已过期，请重新点击获取';
                    return;
                  }
                  try {
                    const pr = await pollAStudioWechatQR(qr.fd, accountId);
                    if (closed || seq !== pollSeq) return;
                    if (pr.status === 'pending') {
                      pollTimer = setTimeout(() => doPoll(''), 2000);
                    } else if (pr.status === 'unbound') {
                      const h = $('astudioQrHint');
                      if (h) h.textContent = '该微信尚未绑定 Astron 账号，请先在 AStudio 中绑定。';
                    } else if (pr.status === 'select_account' && Array.isArray(pr.accounts)) {
                      const h = $('astudioQrHint');
                      if (h) h.textContent = '扫码成功，请选择要登录的 Astron 账号：';
                      const box = $('astudioAccChoices');
                      if (box) {
                        box.innerHTML = pr.accounts.map(a => '<button type="button" class="btn-secondary" style="margin:4px" data-astudio-acc="' + escapeHtml(a.account_id) + '">'
                          + escapeHtml(a.username || a.account_id) + '</button>').join('');
                        box.querySelectorAll('[data-astudio-acc]').forEach(ab => {
                          ab.onclick = () => {
                            box.querySelectorAll('[data-astudio-acc]').forEach(b => { b.disabled = true; });
                            doPoll(ab.dataset.astudioAcc);
                          };
                        });
                      }
                    } else if (pr.status === 'authenticated') {
                      const latestRaw = ($('astudioTargetInput')?.value || '').trim();
                      if (latestRaw && latestRaw !== savedTargetId) {
                        try {
                          await selectAStudioDevice({ remoteUrl: latestRaw });
                          invalidateAStudioSnapshotCaches();
                        } catch {}
                      }
                      if (closed || seq !== pollSeq) return;
                      showToast('AStudio 登录成功');
                      const h = $('astudioQrHint');
                      if (h) h.textContent = '登录成功，正在连接桌面端...';
                      // Briefly wait for the background Cross-Dispatch WS handshake to settle before switching views.
                      for (let i = 0; i < 6; i++) {
                        if (closed || seq !== pollSeq) return;
                        try {
                          const curSt = await fetchAStudioStatus(false);
                          if (curSt && curSt.connected && curSt.desktop_online) break;
                        } catch {}
                        await new Promise(r => setTimeout(r, 400));
                      }
                      if (closed || seq !== pollSeq) return;
                      await refreshConversationsList(false);
                      if (closed || seq !== pollSeq) return;
                      if (typeof onAuthenticated === 'function') {
                        onAuthenticated();
                      } else {
                        await renderStatus(true);
                      }
                    }
                  } catch (perr) {
                    if (closed || seq !== pollSeq) return;
                    const h = $('astudioQrHint');
                    if (h) h.textContent = '登录轮询失败：' + perr.message;
                    const box = $('astudioAccChoices');
                    if (box) box.querySelectorAll('[data-astudio-acc]').forEach(b => { b.disabled = false; });
                  }
                };
                pollTimer = setTimeout(() => doPoll(''), 2000);
              } catch (err) {
                if (closed || seq !== pollSeq) return;
                const liveQrBox = $('astudioQrBox');
                if (liveQrBox) {
                  liveQrBox.innerHTML = '<div style="color:var(--danger-text);font-size:12px">获取二维码失败：' + escapeHtml(err.message) + '</div>';
                }
              } finally {
                if (!closed && seq === pollSeq) {
                  const liveBtn = $('btnAStudioQr');
                  if (liveBtn) liveBtn.disabled = false;
                }
              }
            };

            const qrBtn = $('btnAStudioQr');
            if (qrBtn) qrBtn.onclick = () => startWechatQrLogin();
            return;
          }

          const localOutdatedSignedIn = !!(st.local_installed && st.local_version && !st.local_version_supported);
          const localStoppedSignedIn = !!(st.local_installed && !localOutdatedSignedIn && !st.local_running);
          const badge = st.connected && st.desktop_online
            ? '<span class="status-badge running">已连接 · 桌面在线</span>'
            : (localOutdatedSignedIn
              ? '<span class="status-badge waiting">已登录 · 本机 AStudio 低于 3.8.6</span>'
              : (localStoppedSignedIn
                ? '<span class="status-badge waiting">已登录 · 本机 AStudio 未启动</span>'
                : '<span class="status-badge waiting">已登录 · 等待桌面在线</span>'));
          const devName = st.target_device_name || st.target_device_id || '';
          const devicesHtml = Array.isArray(st.devices) && st.devices.length > 1
            ? '<div class="field-group"><label class="field-label">切换 AStudio 桌面设备</label><div class="fs-list">'
              + st.devices.map(d => {
                const active = d.device_id === st.target_device_id;
                const tag = (d.online ? '在线' : '离线') + (d.remote_enabled ? ' · 远控已开' : ' · 远控未开');
                return '<button type="button" class="fs-row" data-astudio-dev="' + escapeHtml(d.device_id) + '" data-astudio-name="' + escapeHtml(d.name || '') + '">'
                  + '<span>' + (active ? '✓ ' : '') + escapeHtml(d.name || d.device_id) + '</span>'
                  + '<span style="margin-left:auto;opacity:.7;font-size:12px">' + escapeHtml(tag) + '</span></button>';
              }).join('') + '</div></div>'
            : '';
          const signedInOutdatedNotice = (!st.connected || !st.desktop_online) && localOutdatedSignedIn
            ? '<div class="auth-warn" style="margin-bottom:10px">'
              + '检测到本机 AStudio 版本为 ' + escapeHtml(st.local_version) + '，远程控制需要 3.8.6 及以上版本，请先升级 AStudio。'
              + '</div>'
            : '';
          wrap.innerHTML = ''
            + '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-bottom:12px">' + badge
            + '<span style="font-size:12px;opacity:.8">'
            + escapeHtml(st.display_name || st.uid || '')
            + (devName ? ' · ' + escapeHtml(devName) : '')
            + ' · 会话 ' + Number(st.session_count || 0)
            + '</span></div>'
            + signedInOutdatedNotice
            + (st.last_error ? '<div style="color:var(--danger-text);font-size:12px;margin-bottom:10px">' + escapeHtml(st.last_error) + '</div>' : '')
            + devicesHtml
            + '<div style="display:flex;gap:8px;flex-wrap:wrap;margin-top:12px">'
            + (st.connected && st.desktop_online
              ? '<button type="button" class="btn-primary" id="btnAStudioNew">新建 AStudio 对话</button>'
              : (st.can_launch
                ? (remoteWebState.active
                  ? '<button type="button" class="btn-secondary is-restricted-disabled" disabled title="' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '">启动本机 AStudio（' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '）</button>'
                  : '<button type="button" class="btn-primary" id="btnAStudioStartLocal">启动本机 AStudio</button>')
                  + '<button type="button" class="btn-secondary" id="btnAStudioRefresh">刷新连接状态</button>'
                : '<button type="button" class="btn-secondary" id="btnAStudioRefresh">刷新连接状态</button>'))
            + '<button type="button" class="btn-secondary" id="btnAStudioLogout">解除绑定并退出</button>'
            + '</div>';

          wrap.querySelectorAll('[data-astudio-dev]').forEach(btn => {
            btn.onclick = async () => {
              renderSeq++;
              try {
                await selectAStudioDevice({ deviceId: btn.dataset.astudioDev, name: btn.dataset.astudioName });
                invalidateAStudioSnapshotCaches();
                showToast('已切换 AStudio 设备');
                await renderStatus(false);
                await refreshConversationsList(false);
              } catch (err) {
                showToast('切换失败：' + err.message);
              }
            };
          });

          const newBtn = $('btnAStudioNew');
          if (newBtn) {
            newBtn.onclick = () => openLaunchModal({ isResume: false, defaultPreset: 'astudio' });
          }

          const startLocalBtn = $('btnAStudioStartLocal');
          if (startLocalBtn) {
            startLocalBtn.onclick = async () => {
              startLocalBtn.disabled = true;
              startLocalBtn.textContent = '正在启动...';
              try {
                await launchAStudioApp();
                showToast('已启动本机 AStudio，等待桌面端上线');
                for (let i = 0; i < 8; i++) {
                  if (closed || myRenderSeq !== renderSeq) return;
                  await new Promise(r => setTimeout(r, 1500));
                  if (closed || myRenderSeq !== renderSeq) return;
                  try {
                    const curSt = await fetchAStudioStatus(true);
                    if (curSt && curSt.connected && curSt.desktop_online) {
                      await refreshConversationsList(false);
                      if (closed || myRenderSeq !== renderSeq) return;
                      if (typeof onAuthenticated === 'function') {
                        onAuthenticated();
                      } else {
                        await renderStatus(false);
                      }
                      return;
                    }
                  } catch {}
                }
                if (!closed && myRenderSeq === renderSeq) {
                  await renderStatus(true);
                }
              } catch (lerr) {
                if (!closed && myRenderSeq === renderSeq) {
                  showToast('启动失败：' + lerr.message);
                  startLocalBtn.disabled = false;
                  startLocalBtn.textContent = '启动本机 AStudio';
                }
              }
            };
          }

          const refBtn = $('btnAStudioRefresh');
          if (refBtn) refBtn.onclick = () => renderStatus(true);

          const outBtn = $('btnAStudioLogout');
          if (outBtn) {
            outBtn.onclick = async () => {
              const ok = await openConfirmDialog({
                title: '解除 AStudio 绑定',
                message: '确认解除 AStudio 绑定并退出当前账号吗？',
                confirmText: '解除绑定',
                danger: true
              });
              if (!ok) return;
              const outSeq = ++renderSeq;
              outBtn.disabled = true;
              try {
                await logoutAStudio();
                clearChatSnapshotCache(store);
                store.active.snapshotCacheInvalidated = true;
                showToast('已解除 AStudio 绑定');
                await renderStatus(false);
                await refreshConversationsList(false);
              } catch (err) {
                if (!closed && outSeq === renderSeq) outBtn.disabled = false;
                showToast('解除绑定失败：' + err.message);
              }
            };
          }
        } catch (err) {
          if (closed || myRenderSeq !== renderSeq) return;
          wrap.innerHTML = '<div style="color:var(--danger-text);font-size:12px">读取状态失败：' + escapeHtml(err.message) + '</div>';
        }
      };

      renderStatus(false);
    }
  });
}

function openAStudioModelModal(conversationId) {
  let closed = false;
  openModal({
    title: '切换 AStudio 模型与权限',
    bodyHtml: '<div id="astudioModelModalBody"><div class="empty-hint" style="padding:12px">正在拉取桌面端可用模型...</div></div>',
    footHtml: '<button type="button" class="btn-secondary" id="btnCancelAStudioModel">取消</button>'
      + '<button type="button" class="btn-primary" id="btnSaveAStudioModel" disabled>应用设置</button>',
    onMount() {
      const wrap = $('astudioModelModalBody');
      const cancelBtn = $('btnCancelAStudioModel');
      const saveBtn = $('btnSaveAStudioModel');
      const prevClose = modalRoot._shareClose;
      modalRoot._shareClose = () => {
        closed = true;
        if (typeof prevClose === 'function') prevClose();
      };
      cancelBtn.onclick = () => closeModal();

      fetchAStudioModels(conversationId).then(meta => {
        if (closed) return;
        const models = Array.isArray(meta.models) ? meta.models : [];
        const cur = meta.settings || {};
        const perms = Array.isArray(meta.permission_modes) && meta.permission_modes.length
          ? meta.permission_modes
          : [
            { value: 'approval-required', label: '操作前确认' },
            { value: 'auto', label: '自动' },
            { value: 'full-access', label: '完全访问' }
          ];
        wrap.innerHTML = ''
          + '<div class="field-group"><label class="field-label">当前会话模型</label>'
          + '<select class="field-input" id="astudioEditModel">'
          + models.map(m => {
            const grp = m.group && m.group !== 'builtin' ? ' [' + m.group + ']' : '';
            const dis = m.disabled ? ' disabled' : '';
            const sel = m.model_id === cur.model_id ? ' selected' : '';
            return '<option value="' + escapeHtml(m.model_id) + '"' + sel + dis + '>'
              + escapeHtml((m.name || m.model_id) + grp + (m.disabled ? '（不可用）' : '')) + '</option>';
          }).join('')
          + '</select></div>'
          + '<div class="field-group" id="astudioEffortGroup"><label class="field-label">推理强度</label>'
          + '<select class="field-input" id="astudioEditEffort"></select></div>'
          + '<div class="field-group"><label class="field-label">权限模式</label>'
          + '<select class="field-input" id="astudioEditPerm">'
          + perms.map(p => '<option value="' + escapeHtml(p.value) + '"' + (p.value === cur.permission_mode ? ' selected' : '') + '>'
            + escapeHtml(p.label || p.value) + '</option>').join('')
          + '</select></div>';

        const selModel = $('astudioEditModel');
        const selEffort = $('astudioEditEffort');
        const effortGroup = $('astudioEffortGroup');
        const syncEffortOptions = () => {
          const picked = models.find(m => m.model_id === selModel.value);
          const list = picked && Array.isArray(picked.reasoning_efforts) ? picked.reasoning_efforts : [];
          if (!list.length) {
            effortGroup.classList.add('hidden');
            selEffort.innerHTML = '';
            return;
          }
          effortGroup.classList.remove('hidden');
          const defVal = (picked.model_id === cur.model_id && cur.reasoning_effort) || picked.default_reasoning_effort || list[0];
          selEffort.innerHTML = list.map(ev => '<option value="' + escapeHtml(ev) + '"' + (ev === defVal ? ' selected' : '') + '>'
            + escapeHtml(ev) + '</option>').join('');
        };
        selModel.onchange = syncEffortOptions;
        syncEffortOptions();
        saveBtn.disabled = false;

        saveBtn.onclick = async () => {
          const nextModel = selModel.value || '';
          const nextEffort = effortGroup.classList.contains('hidden') ? '' : (selEffort.value || '');
          const nextPerm = ($('astudioEditPerm')?.value || '');
          const modelChanged = nextModel !== cur.model_id;
          const sendModel = modelChanged ? nextModel : '';
          const sendEffort = nextEffort && (modelChanged || nextEffort !== cur.reasoning_effort) ? nextEffort : '';
          const sendPerm = nextPerm && nextPerm !== cur.permission_mode ? nextPerm : '';
          if (!sendModel && !sendEffort && !sendPerm) {
            showToast('未修改设置');
            closeModal();
            return;
          }
          saveBtn.disabled = true;
          try {
            await updateAStudioSettings({
              conversationId,
              modelId: sendModel,
              reasoningEffort: sendEffort,
              permissionMode: sendPerm
            });
            showToast('已更新 AStudio 会话模型与权限');
            closeModal();
          } catch (err) {
            if (!closed) saveBtn.disabled = false;
            showToast('更新失败：' + err.message);
          }
        };
      }).catch(err => {
        if (closed) return;
        wrap.innerHTML = '<div style="color:var(--danger-text);font-size:12px">读取模型列表失败：' + escapeHtml(err.message) + '</div>';
      });
    }
  });
}

function openDownloadFileModal() {
  const initQ = store.active.cwd || '';
  openModal({
    title: '下载电脑文件',
    bodyHtml: '<div class="field-group"><label class="field-label">电脑文件路径</label>'
      + '<input class="field-input" id="dlPathInput" value="' + escapeHtml(initQ) + '" placeholder="输入目录或文件绝对路径...">'
      + '<div class="dl-inline-error hidden" id="dlPathError" role="alert"></div>'
      + '<div class="fs-list" id="dlFsList"><div class="empty-hint" style="padding:10px">加载中...</div></div></div>',
    footHtml: '<button type="button" class="btn-secondary" id="btnCancelDl">关闭</button>'
      + '<button type="button" class="btn-primary" id="btnConfirmDl">下载文件</button>',
    onMount() {
      const inp = $('dlPathInput');
      const errEl = $('dlPathError');
      const list = $('dlFsList');
      const btnDl = $('btnConfirmDl');
      let t = null;
      let selectedIsDir = false;
      let lastEntries = [];
      let lastBaseDir = '';

      const normPath = p => String(p || '').trim().replace(/\\/g, '/').replace(/\/+$/, '').toLowerCase();
      const setDlError = msg => {
        if (!errEl) return;
        errEl.textContent = msg || '';
        errEl.classList.toggle('hidden', !msg);
        if (inp) inp.classList.toggle('input-invalid', !!msg);
      };

      const load = async q => {
        try {
          const resp = await completeFsPath(q, 'all', 40);
          const entries = (resp && resp.entries) || [];
          lastEntries = entries;
          lastBaseDir = (resp && resp.base_dir) ? String(resp.base_dir) : '';
          list.innerHTML = entries.length
            ? entries.map(e => '<button type="button" class="fs-row" data-path="' + escapeHtml(e.path) + '" data-dir="' + (e.is_dir ? '1' : '0') + '">'
              + '<span>' + (e.is_dir ? UI_SVG_FOLDER : UI_SVG_FILE) + ' ' + escapeHtml(e.name) + '</span>'
              + '<span style="color:var(--text-muted);font-size:11px">' + (e.is_dir ? '目录' : formatFileSize(e.size)) + '</span></button>').join('')
            : '<div class="empty-hint" style="padding:10px">无匹配条目</div>';
          list.querySelectorAll('.fs-row').forEach(r => {
            r.onclick = () => {
              inp.value = r.dataset.path;
              if (r.dataset.dir === '1') {
                selectedIsDir = true;
                setDlError('当前选择的是目录，请继续点选目录内的具体文件');
                load(r.dataset.path);
              } else {
                selectedIsDir = false;
                setDlError('');
              }
            };
          });
        } catch {
          list.innerHTML = '<div class="empty-hint" style="padding:10px">路径浏览暂不可用</div>';
        }
      };
      inp.oninput = () => {
        selectedIsDir = false;
        setDlError('');
        if (t) clearTimeout(t);
        t = setTimeout(() => load(inp.value.trim()), 200);
      };
      $('btnCancelDl').onclick = closeModal;
      btnDl.onclick = async () => {
        const p = inp.value.trim();
        if (!p) {
          setDlError('请输入要下载的文件路径');
          inp.focus();
          return;
        }
        const normP = normPath(p);
        const matchedEntry = lastEntries.find(e => normPath(e.path) === normP);
        let isDir = selectedIsDir
          || /[\\/]$/.test(p)
          || !!(matchedEntry && matchedEntry.is_dir)
          || (!!lastBaseDir && normPath(lastBaseDir) === normP && (!matchedEntry || matchedEntry.is_dir));
        if (!isDir && !matchedEntry) {
          btnDl.disabled = true;
          try {
            const check = await completeFsPath(p, 'all', 10);
            const cEntries = (check && check.entries) || [];
            const cMatch = cEntries.find(e => normPath(e.path) === normP);
            if ((cMatch && cMatch.is_dir) || (check && check.base_dir && normPath(check.base_dir) === normP && !cMatch)) {
              isDir = true;
            }
          } catch {} finally {
            btnDl.disabled = false;
          }
          if (!inp.isConnected) return;
        }
        if (isDir) {
          setDlError('目录不可直接下载，请点选或输入具体文件路径');
          showToast('目录不可直接下载，请选择具体文件');
          inp.focus();
          return;
        }
        setDlError('');
        const a = document.createElement('a');
        a.href = fileDownloadUrl(p);
        a.download = '';
        document.body.appendChild(a);
        a.click();
        a.remove();
      };
      load(initQ);
    }
  });
}

// Settings Modal
function openSettingsModal() {
  const roleBarOn = Boolean(store.prefs && store.prefs.showRoleFilterBar);
  openModal({
    title: '偏好设置',
    bodyHtml: '<div class="setting-section-title">本机浏览器偏好</div>'
      + '<div class="setting-row"><div><div>外观主题</div><div class="setting-desc">与手机端色板保持一致</div></div>'
      + '<div class="chip-row" id="setThemeRow">'
      + [['system', '跟随系统'], ['light', '浅色'], ['dark', '深色']].map(([v, l]) =>
        '<button type="button" class="chip-btn' + (store.prefs.theme === v ? ' active' : '') + '" data-theme-v="' + v + '">' + l + '</button>').join('')
      + '</div></div>'
      + '<div class="setting-row"><div><div>显示顶部角色筛选栏</div><div class="setting-desc">在会话列表顶部按角色快速筛选会话（默认关闭）</div></div>'
      + '<label class="setting-switch" for="chkShowRoleFilterBar">'
      + '<input type="checkbox" id="chkShowRoleFilterBar"' + (roleBarOn ? ' checked' : '') + '>'
      + '<span id="lblShowRoleFilterBar">' + (roleBarOn ? '已开启' : '已关闭') + '</span>'
      + '</label></div>'
      + '<div class="setting-row"><div><div>动态更新会话顺序</div><div class="setting-desc">关闭时保持与电脑终端标签页一致的静态顺序（推荐）</div></div>'
      + '<button type="button" class="btn-secondary" id="btnToggleDynSort">' + (store.prefs.dynamicSort ? '已开启' : '已关闭') + '</button></div>'
      + '<div class="setting-row"><div><div>发送快捷键</div><div class="setting-desc">选择输入区发送消息的按键方式</div></div>'
      + '<div class="chip-row" id="setSendModeRow">'
      + [['enter', 'Enter 发送'], ['ctrl_enter', 'Ctrl+Enter 发送']].map(([v, l]) =>
        '<button type="button" class="chip-btn' + (store.prefs.sendMode === v ? ' active' : '') + '" data-send-v="' + v + '">' + l + '</button>').join('')
      + '</div></div>'
      + '<div class="setting-section-title">电脑端配置</div>'
      + '<div class="setting-row" style="flex-direction:column;align-items:stretch;gap:8px">'
      + '<div style="display:flex;align-items:center;justify-content:space-between;gap:12px">'
      + '<div><div>失败自动续跑（自动发“继续”）</div><div class="setting-desc" id="autoRetryDesc">读取电脑端配置中...</div></div>'
      + '<button type="button" class="btn-secondary" id="btnToggleAutoRetry" disabled>加载中</button>'
      + '</div>'
      + '<div id="autoRetryParams" class="hidden" style="display:flex;flex-direction:column;gap:8px;padding-top:4px">'
      + '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">'
      + '<span class="setting-desc">最大连续次数</span>'
      + '<div class="chip-row" id="autoRetryMaxRow">'
      + [1, 2, 3, 5].map(v => '<button type="button" class="chip-btn" data-ar-max="' + v + '">' + v + ' 次</button>').join('')
      + '</div></div>'
      + '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">'
      + '<span class="setting-desc">首轮等待延迟</span>'
      + '<div class="chip-row" id="autoRetryDelayRow">'
      + [5, 10, 15, 30].map(v => '<button type="button" class="chip-btn" data-ar-delay="' + v + '">' + v + 's</button>').join('')
      + '</div></div>'
      + '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">'
      + '<span class="setting-desc">发后冷却间隔</span>'
      + '<div class="chip-row" id="autoRetryCoolRow">'
      + [10, 15, 30, 60].map(v => '<button type="button" class="chip-btn" data-ar-cool="' + v + '">' + v + 's</button>').join('')
      + '</div></div>'
      + '</div></div>'
      + '<div class="setting-row update-channel-row">'
      + '<div class="update-channel-info"><div>电脑端更新通道</div><div class="setting-desc" id="updateChannelDesc">读取电脑端更新通道配置中…</div></div>'
      + '<div class="update-channel-ctrl" id="updateChannelCtrl"><span class="update-channel-badge is-stable">加载中</span></div>'
      + '</div>',
    footHtml: '<button type="button" class="btn-primary" id="btnCloseSettings">完成</button>',
    onMount() {
      $('setThemeRow').querySelectorAll('[data-theme-v]').forEach(btn => {
        btn.onclick = () => {
          store.prefs.theme = btn.dataset.themeV;
          persistPrefs(store);
          applyTheme(store.prefs.theme);
          refreshSequenceCardsTheme();
          $('setThemeRow').querySelectorAll('.chip-btn').forEach(x => x.classList.toggle('active', x === btn));
        };
      });
      $('btnToggleDynSort').onclick = e => {
        store.prefs.dynamicSort = !store.prefs.dynamicSort;
        persistPrefs(store);
        e.currentTarget.textContent = store.prefs.dynamicSort ? '已开启' : '已关闭';
        renderSidebar();
      };
      const chkRoleBar = $('chkShowRoleFilterBar');
      const lblRoleBar = $('lblShowRoleFilterBar');
      if (chkRoleBar) {
        chkRoleBar.onchange = () => {
          const next = setShowRoleFilterBarPref(store, chkRoleBar.checked);
          if (lblRoleBar) lblRoleBar.textContent = next ? '已开启' : '已关闭';
          if (!next && activeRoleFilterPopoverOpen) closePopover();
          renderSidebar();
        };
      }
      $('setSendModeRow').querySelectorAll('[data-send-v]').forEach(btn => {
        btn.onclick = () => {
          store.prefs.sendMode = btn.dataset.sendV;
          persistPrefs(store);
          updateComposerButtons();
          $('setSendModeRow').querySelectorAll('.chip-btn').forEach(x => x.classList.toggle('active', x === btn));
        };
      });

      const arBtn = $('btnToggleAutoRetry');
      const arDesc = $('autoRetryDesc');
      const arParams = $('autoRetryParams');
      const arMaxRow = $('autoRetryMaxRow');
      const arDelayRow = $('autoRetryDelayRow');
      const arCoolRow = $('autoRetryCoolRow');
      const allArChips = () => [
        ...arMaxRow.querySelectorAll('[data-ar-max]'),
        ...arDelayRow.querySelectorAll('[data-ar-delay]'),
        ...arCoolRow.querySelectorAll('[data-ar-cool]')
      ];
      let arCfg = null;
      let arSaving = false;
      const renderAutoRetryUi = () => {
        if (!arCfg || !arBtn.isConnected) return;
        const effectiveOn = !!arCfg.enabled && !arCfg.env_forced_off;
        arBtn.disabled = arSaving || !!arCfg.env_forced_off;
        arBtn.textContent = arCfg.env_forced_off ? '环境变量禁用' : (effectiveOn ? '已开启' : '已关闭');
        arDesc.textContent = arCfg.env_forced_off
          ? '当前已被本机环境变量关闭自动重试'
          : (effectiveOn
            ? '仅在 agy 空闲且遇 POST 失败时触发：最多 ' + arCfg.max_attempts + ' 次，首轮 ' + arCfg.base_delay_sec + 's，冷却 ' + arCfg.cooldown_sec + 's'
            : '已关闭，遇到请求失败后不再自动向终端发送“继续”');
        arParams.classList.toggle('hidden', !effectiveOn);
        arMaxRow.querySelectorAll('[data-ar-max]').forEach(b => {
          b.classList.toggle('active', Number(b.dataset.arMax) === Number(arCfg.max_attempts));
          b.disabled = arSaving || !effectiveOn;
        });
        arDelayRow.querySelectorAll('[data-ar-delay]').forEach(b => {
          b.classList.toggle('active', Number(b.dataset.arDelay) === Number(arCfg.base_delay_sec));
          b.disabled = arSaving || !effectiveOn;
        });
        arCoolRow.querySelectorAll('[data-ar-cool]').forEach(b => {
          b.classList.toggle('active', Number(b.dataset.arCool) === Number(arCfg.cooldown_sec));
          b.disabled = arSaving || !effectiveOn;
        });
      };
      const patchAutoRetry = async patch => {
        if (arSaving || !arCfg || arCfg.env_forced_off) return;
        arSaving = true;
        arBtn.disabled = true;
        allArChips().forEach(b => { b.disabled = true; });
        try {
          const saved = await updateAutoRetryConfig(patch);
          arCfg = saved;
          if (!arBtn.isConnected) return;
          showToast(saved.env_forced_off ? '电脑端已被环境变量强制禁用' : (saved.enabled ? '自动续跑配置已生效' : '已关闭失败自动续跑'));
        } catch (e) {
          if (arBtn.isConnected) showToast('保存失败：' + e.message);
        } finally {
          arSaving = false;
          renderAutoRetryUi();
        }
      };
      arBtn.onclick = () => {
        if (!arCfg || arCfg.env_forced_off || arSaving) return;
        patchAutoRetry({ enabled: !arCfg.enabled });
      };
      arMaxRow.querySelectorAll('[data-ar-max]').forEach(b => {
        b.onclick = () => {
          const v = Number(b.dataset.arMax);
          if (arCfg && !arSaving && Number(arCfg.max_attempts) !== v) patchAutoRetry({ max_attempts: v });
        };
      });
      arDelayRow.querySelectorAll('[data-ar-delay]').forEach(b => {
        b.onclick = () => {
          const v = Number(b.dataset.arDelay);
          if (arCfg && !arSaving && Number(arCfg.base_delay_sec) !== v) patchAutoRetry({ base_delay_sec: v });
        };
      });
      arCoolRow.querySelectorAll('[data-ar-cool]').forEach(b => {
        b.onclick = () => {
          const v = Number(b.dataset.arCool);
          if (arCfg && !arSaving && Number(arCfg.cooldown_sec) !== v) patchAutoRetry({ cooldown_sec: v });
        };
      });
      fetchAutoRetryConfig().then(cfg => {
        arCfg = cfg;
        renderAutoRetryUi();
      }).catch(() => {
        if (!arBtn.isConnected) return;
        arBtn.disabled = true;
        arBtn.textContent = '不可用';
        arDesc.textContent = '当前电脑端版本不支持在线配置自动续跑';
      });

      const ucDesc = $('updateChannelDesc');
      const ucCtrl = $('updateChannelCtrl');
      const ucAbort = new AbortController();
      const prevShareClose = modalRoot._shareClose;
      modalRoot._shareClose = () => {
        try { ucAbort.abort(); } catch {}
        if (typeof prevShareClose === 'function') {
          try { prevShareClose(); } catch {}
        }
      };
      const isRemoteWeb = Boolean(remoteWebState && remoteWebState.active);
      const ucState = {
        channel: store.host.updateChannel || 'stable',
        locked: Boolean(store.host.updateChannelLocked),
        updatedBy: store.host.updateChannelUpdatedBy || '',
        version: store.host.version || '',
        loading: true,
        saving: false,
        unsupported: false,
        forbidden: false
      };
      const renderUpdateChannelUi = () => {
        if (!ucDesc || !ucCtrl || !ucCtrl.isConnected) return;
        const view = renderUpdateChannelSettingControlHtml({
          channel: ucState.channel,
          locked: ucState.locked,
          isRemoteWeb,
          localDesktop: Boolean(store.host.localDesktop),
          unsupported: ucState.unsupported,
          forbidden: ucState.forbidden,
          loading: ucState.loading,
          saving: ucState.saving,
          version: ucState.version || store.host.version || '',
          updatedBy: ucState.updatedBy
        });
        ucDesc.textContent = view.descText;
        ucCtrl.innerHTML = view.controlHtml;
        ucCtrl.querySelectorAll('[data-uc-val]').forEach(btn => {
          btn.onclick = async () => {
            if (ucState.saving || ucState.locked || ucState.unsupported || ucState.forbidden || isRemoteWeb || !store.host.localDesktop) {
              return;
            }
            const nextChan = btn.dataset.ucVal === 'beta' ? 'beta' : 'stable';
            if (nextChan === ucState.channel) return;
            ucState.saving = true;
            renderUpdateChannelUi();
            try {
              const saved = await setServerUpdateChannel(nextChan, {
                triggerCheck: true,
                source: 'web_ui',
                signal: ucAbort.signal
              });
              if (ucAbort.signal.aborted) return;
              applyHostUpdateChannelFields(store.host, {
                channel: nextChan,
                updated_by: 'web_ui',
                ...(saved && typeof saved === 'object' ? saved : {})
              });
              if (saved && saved.current_version) store.host.version = saved.current_version;
              ucState.channel = store.host.updateChannel;
              ucState.locked = store.host.updateChannelLocked;
              ucState.updatedBy = store.host.updateChannelUpdatedBy;
              ucState.version = store.host.version;
              renderHostHeader();
              if (ucCtrl.isConnected) {
                showToast(ucState.channel === 'beta'
                  ? '电脑端已切换为体验版（Beta）通道，正在后台检查更新'
                  : '电脑端已切回正式版通道，当前版本不会降级');
              }
            } catch (err) {
              if (ucAbort.signal.aborted || !ucCtrl.isConnected) return;
              const mapped = mapUpdateChannelError(err);
              if (mapped.locked) {
                ucState.locked = true;
                store.host.updateChannelLocked = true;
                if (mapped.channel) {
                  ucState.channel = mapped.channel;
                  store.host.updateChannel = mapped.channel;
                  renderHostHeader();
                }
              } else if (mapped.unsupported) {
                ucState.unsupported = true;
              } else if (mapped.kind === 'forbidden') {
                ucState.forbidden = true;
              }
              showToast(mapped.message);
            } finally {
              ucState.saving = false;
              renderUpdateChannelUi();
            }
          };
        });
      };
      fetchServerUpdateChannel({ signal: ucAbort.signal }).then(info => {
        if (ucAbort.signal.aborted || !ucCtrl || !ucCtrl.isConnected) return;
        applyHostUpdateChannelFields(store.host, info);
        if (info && info.current_version) store.host.version = info.current_version;
        ucState.channel = store.host.updateChannel;
        ucState.locked = store.host.updateChannelLocked;
        ucState.updatedBy = store.host.updateChannelUpdatedBy;
        ucState.version = store.host.version;
        ucState.loading = false;
        renderHostHeader();
        renderUpdateChannelUi();
      }).catch(err => {
        if (ucAbort.signal.aborted || !ucCtrl || !ucCtrl.isConnected) return;
        ucState.loading = false;
        const mapped = mapUpdateChannelError(err);
        if (mapped.unsupported) {
          ucState.unsupported = true;
        } else if (mapped.locked) {
          ucState.locked = true;
          store.host.updateChannelLocked = true;
          if (mapped.channel) {
            ucState.channel = mapped.channel;
            store.host.updateChannel = mapped.channel;
            renderHostHeader();
          }
        } else if (mapped.kind === 'forbidden') {
          ucState.forbidden = true;
        }
        renderUpdateChannelUi();
      });

      $('btnCloseSettings').onclick = closeModal;
    }
  });
}

// In-chat search (Chrome-style: auto-expand tools/thinking/truncated outputs + character <mark> stepping)
const MAX_SEARCH_MARKS = 1500;
const MAX_SEARCH_AUTO_EXPAND_TOOLS = 25;
const MAX_SEARCH_AUTO_EXPAND_FULL_OUT = 10;
const MAX_SEARCH_AUTO_EXPAND_PROTOCOLS = 25;
const SEARCH_SKIP_SELECTOR = 'script, style, textarea, input, mark, svg, [hidden], .peer-proto-footnotes:not([open]), .md-seq-header, .md-seq-expand-bar, .peer-proto-header, .peer-proto-footer, .msg-footer-bar, .tool-group-footer, .thinking-peek, .thinking-actions, .load-more-row, .time-divider, .thinking-toggle, .tool-group-header, .md-code-head, .md-table-head, .md-table-bar, .file-card-actions, .opt-status, button.mini-btn';

let activeSearchTerms = [];
let activeSearchMarks = [];
let activeSearchMarksCapped = false;
let activeSearchMarkIdx = -1;
let inChatSearchComposing = false;
let inChatSearchDebounceTimer = null;

function cancelInChatSearchDebounce() {
  if (inChatSearchDebounceTimer) {
    clearTimeout(inChatSearchDebounceTimer);
    inChatSearchDebounceTimer = null;
  }
}

function scheduleInChatSearch() {
  cancelInChatSearchDebounce();
  if (!chatSearchInput.value.trim()) {
    runInChatSearch(0);
    return;
  }
  inChatSearchDebounceTimer = setTimeout(() => {
    inChatSearchDebounceTimer = null;
    if (store.ui.inChatSearchOpen && !inChatSearchComposing) {
      runInChatSearch(0);
    }
  }, 150);
}

function escapeSearchRegex(str) {
  return String(str).replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

function parseChatSearchTerms(rawQuery, multiTerm = false) {
  const trimmed = String(rawQuery || '').trim();
  if (!trimmed) return [];
  if (!multiTerm || !/\s/.test(trimmed)) return [trimmed];
  const seen = new Set();
  const parts = [];
  for (const raw of trimmed.split(/\s+/)) {
    const low = raw.toLowerCase();
    if (!low || seen.has(low)) continue;
    seen.add(low);
    parts.push(raw);
    if (parts.length >= 8) break;
  }
  parts.sort((a, b) => b.length - a.length);
  return parts;
}

function textMatchesAnyLowerTerm(text, lowerTerms) {
  if (!text || lowerTerms.length === 0) return false;
  const low = String(text).toLowerCase();
  for (const t of lowerTerms) {
    if (low.includes(t)) return true;
  }
  return false;
}

function flattenGroupTools(group) {
  const allTools = [];
  for (const it of group.items) {
    if (Array.isArray(it.tools) && it.tools.length > 0) {
      for (const t of it.tools) {
        allTools.push({ seq: it.seq, thinking: it.thinking || '', ...t });
      }
    } else {
      allTools.push({
        seq: it.seq,
        name: 'tool',
        summary: (it.content || '').slice(0, 80),
        args_preview: '',
        output_preview: it.content || '',
        status: it.status || 'done',
        thinking: it.thinking || ''
      });
    }
  }
  return allTools;
}

function expandToolGroupContainingSeq(seq) {
  if (!seq) return false;
  const entries = buildDisplayEntries(store.active.items);
  for (const entry of entries) {
    if (entry.kind === 'tool_group' && entry.items.some(x => x.seq === seq)) {
      if (!store.ui.expandedTools.has(entry.key)) {
        store.ui.expandedTools.add(entry.key);
        return true;
      }
      return false;
    }
  }
  return false;
}

function expandContainersForChatSearch(terms, { preferredSeq = 0 } = {}) {
  const lowerTerms = terms.map(t => t.toLowerCase()).filter(Boolean);
  if (lowerTerms.length === 0) return;

  const entries = buildDisplayEntries(store.active.items);
  const fullOutLookback = Math.max(100, ...lowerTerms.map(t => t.length));
  let expandedGroupsCount = 0;
  let expandedFullOutCount = 0;
  let expandedProtocolsCount = 0;
  if (!store.ui.expandedProtocols) store.ui.expandedProtocols = new Set();

  const processEntry = (entry, forceExpand) => {
    if (entry.kind === 'tool_group') {
      const allTools = flattenGroupTools(entry);
      let groupMatched = false;
      const fullOutKeys = [];
      for (let idx = 0; idx < allTools.length; idx++) {
        const t = allTools[idx];
        const rawOut = String(t.output_preview || '');
        const matched = textMatchesAnyLowerTerm(t.name, lowerTerms)
          || textMatchesAnyLowerTerm(t.summary, lowerTerms)
          || textMatchesAnyLowerTerm(t.thinking, lowerTerms)
          || textMatchesAnyLowerTerm(t.args_preview, lowerTerms)
          || textMatchesAnyLowerTerm(rawOut, lowerTerms);
        if (matched) {
          groupMatched = true;
          if (rawOut.length > 8000 && textMatchesAnyLowerTerm(rawOut.slice(Math.max(0, 8000 - fullOutLookback)), lowerTerms)) {
            fullOutKeys.push(entry.key + '_' + idx);
          }
        }
      }
      if (!groupMatched && !forceExpand) return;
      const alreadyOpen = store.ui.expandedTools.has(entry.key);
      if (alreadyOpen || forceExpand || expandedGroupsCount < MAX_SEARCH_AUTO_EXPAND_TOOLS) {
        if (!alreadyOpen) {
          store.ui.expandedTools.add(entry.key);
          expandedGroupsCount++;
        }
        for (const outKey of fullOutKeys) {
          if (!store.ui.expandedToolFullOutput.has(outKey) && (forceExpand || expandedFullOutCount < MAX_SEARCH_AUTO_EXPAND_FULL_OUT)) {
            store.ui.expandedToolFullOutput.add(outKey);
            expandedFullOutCount++;
          }
        }
      }
      return;
    }
    if (entry.kind === 'msg') {
      const it = entry.item;
      if (it.thinking && textMatchesAnyLowerTerm(it.thinking, lowerTerms)) {
        store.ui.expandedThinkings.add('th_' + it.seq);
      }
      if (it.role === 'user' && it.content && (forceExpand || textMatchesAnyLowerTerm(it.content, lowerTerms))) {
        const protoKey = 'proto_' + it.seq;
        if (!store.ui.expandedProtocols.has(protoKey) && (forceExpand || expandedProtocolsCount < MAX_SEARCH_AUTO_EXPAND_PROTOCOLS)) {
          const parsedMeta = parseUserMessageMeta(it.content);
          const isPlainProto = !parsedMeta.isVoice
            && !parsedMeta.quote
            && parsedMeta.images.length === 0
            && parsedMeta.localPaths.length === 0;
          if (isPlainProto) {
            const proto = parseAgentProtocolMessage({ role: 'user', text: it.content });
            if (proto) {
              store.ui.expandedProtocols.add(protoKey);
              expandedProtocolsCount++;
            }
          }
        }
      }
    }
  };

  // First guarantee the preferredSeq container (e.g. from global search jump) is expanded.
  if (preferredSeq > 0) {
    for (const entry of entries) {
      const isPreferred = (entry.kind === 'tool_group' && entry.items.some(x => x.seq === preferredSeq))
        || (entry.kind === 'msg' && entry.item.seq === preferredSeq);
      if (isPreferred) {
        processEntry(entry, true);
        break;
      }
    }
  }

  // Scan newest to oldest so the most recent matching tool groups are prioritized under cap.
  for (let i = entries.length - 1; i >= 0; i--) {
    processEntry(entries[i], false);
  }
}

function clearChatSearchMarks(root = chatMessages) {
  const marks = Array.from(root.querySelectorAll('mark.search-mark'));
  if (marks.length > 0) {
    const parents = new Set();
    for (const m of marks) {
      const p = m.parentNode;
      if (!p) continue;
      p.replaceChild(document.createTextNode(m.textContent || ''), m);
      parents.add(p);
    }
    for (const p of parents) {
      p.normalize();
    }
  }
  activeSearchMarks = [];
  activeSearchMarksCapped = false;
  store.ui.inChatSearchMatches = [];
}

function applyChatSearchMarks(terms) {
  clearChatSearchMarks();
  if (!terms || terms.length === 0) return [];
  const escaped = terms.map(escapeSearchRegex).filter(Boolean);
  if (escaped.length === 0) return [];
  const re = new RegExp(escaped.join('|'), 'gi');

  const walker = document.createTreeWalker(chatMessages, NodeFilter.SHOW_TEXT, {
    acceptNode(node) {
      const val = node.nodeValue;
      if (!val || !val.trim()) return NodeFilter.FILTER_REJECT;
      const el = node.parentElement;
      if (!el || el.closest(SEARCH_SKIP_SELECTOR)) return NodeFilter.FILTER_REJECT;
      re.lastIndex = 0;
      return re.test(val) ? NodeFilter.FILTER_ACCEPT : NodeFilter.FILTER_REJECT;
    }
  });

  const textNodes = [];
  let cur;
  while ((cur = walker.nextNode())) {
    textNodes.push(cur);
  }

  const marks = [];
  let capped = false;
  for (const node of textNodes) {
    if (marks.length >= MAX_SEARCH_MARKS) {
      capped = true;
      break;
    }
    const text = node.nodeValue || '';
    re.lastIndex = 0;
    const frag = document.createDocumentFragment();
    let lastIdx = 0;
    let m;
    while ((m = re.exec(text)) !== null) {
      if (m[0].length === 0) {
        re.lastIndex++;
        continue;
      }
      if (marks.length >= MAX_SEARCH_MARKS) {
        capped = true;
        break;
      }
      if (m.index > lastIdx) {
        frag.appendChild(document.createTextNode(text.slice(lastIdx, m.index)));
      }
      const markEl = document.createElement('mark');
      markEl.className = 'search-mark';
      markEl.textContent = m[0];
      frag.appendChild(markEl);
      marks.push(markEl);
      lastIdx = m.index + m[0].length;
    }
    if (lastIdx > 0) {
      if (lastIdx < text.length) {
        frag.appendChild(document.createTextNode(text.slice(lastIdx)));
      }
      if (node.parentNode) {
        node.parentNode.replaceChild(frag, node);
      }
    }
  }

  activeSearchMarks = marks;
  activeSearchMarksCapped = capped;
  return marks;
}

function markActiveSearchOccurrence(idx, { scroll = true, smooth = true } = {}) {
  const len = activeSearchMarks.length;
  if (len === 0) {
    activeSearchMarkIdx = -1;
    chatSearchCount.textContent = '0/0';
    return;
  }
  if (activeSearchMarkIdx >= 0 && activeSearchMarkIdx < len && activeSearchMarks[activeSearchMarkIdx]) {
    activeSearchMarks[activeSearchMarkIdx].classList.remove('current');
  }
  const nextIdx = ((idx % len) + len) % len;
  activeSearchMarkIdx = nextIdx;
  const mark = activeSearchMarks[nextIdx];
  mark.classList.add('current');
  chatSearchCount.textContent = (nextIdx + 1) + '/' + len + (activeSearchMarksCapped ? '+' : '');
  if (scroll) {
    mark.scrollIntoView({ block: 'center', inline: 'nearest', behavior: smooth ? 'smooth' : 'auto' });
    followBottom = isNearBottom();
    updateScrollFab(!followBottom);
  }
}

function findFirstMarkIndexForSeq(seq) {
  if (!seq || activeSearchMarks.length === 0) return -1;
  for (let i = 0; i < activeSearchMarks.length; i++) {
    const owner = activeSearchMarks[i].closest('[data-seq]');
    if (owner && Number(owner.dataset.seq || '0') === seq) {
      return i;
    }
  }
  return -1;
}

function openInChatSearch() {
  store.ui.inChatSearchOpen = true;
  chatSearchBar.classList.remove('hidden');
  chatSearchInput.focus();
  chatSearchInput.select();
  if (chatSearchInput.value.trim()) {
    runInChatSearch(0);
  }
}

function closeInChatSearch({ skipRender = false } = {}) {
  cancelInChatSearchDebounce();
  inChatSearchComposing = false;
  store.ui.inChatSearchOpen = false;
  store.ui.inChatSearchQuery = '';
  store.ui.inChatSearchMatches = [];
  store.ui.inChatSearchIdx = -1;
  activeSearchTerms = [];
  activeSearchMarkIdx = -1;
  chatSearchInput.value = '';
  chatSearchCount.textContent = '0/0';
  chatSearchBar.classList.add('hidden');
  store.active.highlightSeq = 0;
  store.active.pendingSearchQuery = '';
  clearChatSearchMarks();
  if (!skipRender) renderMessages({ preserveScroll: true });
}

function runInChatSearch(dir = 0, { preferredSeq = 0, multiTerm = false } = {}) {
  cancelInChatSearchDebounce();
  const raw = chatSearchInput.value.trim();
  if (!raw) {
    store.ui.inChatSearchQuery = '';
    store.ui.inChatSearchMatches = [];
    store.ui.inChatSearchIdx = -1;
    activeSearchTerms = [];
    activeSearchMarkIdx = -1;
    store.active.highlightSeq = 0;
    chatSearchCount.textContent = '0/0';
    clearChatSearchMarks();
    renderMessages({ preserveScroll: true, skipSearchMarkUpdate: true });
    return;
  }

  // Fast path: stepping prev/next when marks for this query are already mounted.
  if (
    dir !== 0 &&
    !preferredSeq &&
    store.ui.inChatSearchQuery === raw &&
    activeSearchMarks.length > 0 &&
    activeSearchMarks[0].isConnected
  ) {
    markActiveSearchOccurrence(activeSearchMarkIdx + dir, { scroll: true, smooth: true });
    store.ui.inChatSearchIdx = activeSearchMarkIdx;
    return;
  }

  const queryChanged = store.ui.inChatSearchQuery !== raw;
  store.ui.inChatSearchQuery = raw;
  if (queryChanged) {
    activeSearchMarkIdx = -1;
  }
  store.active.highlightSeq = 0;

  // Prefer exact full-phrase matching first (Chrome Ctrl+F semantics); fall back to
  // multi-term split when global search jump phrase isn't contiguous (or preferredSeq missed).
  let terms = parseChatSearchTerms(raw, false);
  expandContainersForChatSearch(terms, { preferredSeq });
  renderMessages({ preserveScroll: true, skipSearchMarkUpdate: true });
  applyChatSearchMarks(terms);

  if (
    (activeSearchMarks.length === 0 || (preferredSeq > 0 && findFirstMarkIndexForSeq(preferredSeq) < 0)) &&
    multiTerm &&
    /\s/.test(raw)
  ) {
    terms = parseChatSearchTerms(raw, true);
    expandContainersForChatSearch(terms, { preferredSeq });
    renderMessages({ preserveScroll: true, skipSearchMarkUpdate: true });
    applyChatSearchMarks(terms);
  }

  activeSearchTerms = terms;
  store.ui.inChatSearchMatches = activeSearchMarks;
  if (activeSearchMarks.length === 0) {
    activeSearchMarkIdx = -1;
    store.ui.inChatSearchIdx = -1;
    chatSearchCount.textContent = '0/0';
    if (preferredSeq > 0) {
      const target = chatMessages.querySelector('.tool-entry[data-seq="' + preferredSeq + '"]')
        || chatMessages.querySelector('.msg-row[data-seq="' + preferredSeq + '"]');
      if (target) {
        target.scrollIntoView({ block: 'center', behavior: 'smooth' });
      }
    }
    return;
  }

  if (preferredSeq > 0) {
    const seqIdx = findFirstMarkIndexForSeq(preferredSeq);
    if (seqIdx >= 0) {
      markActiveSearchOccurrence(seqIdx, { scroll: true, smooth: true });
      store.ui.inChatSearchIdx = activeSearchMarkIdx;
      return;
    }
    // Preferred seq wasn't highlighted (e.g. beyond MAX_SEARCH_MARKS cap): show marks without
    // yanking viewport away from preferredSeq, and scroll directly to the target seq node.
    markActiveSearchOccurrence(activeSearchMarks.length - 1, { scroll: false });
    store.ui.inChatSearchIdx = activeSearchMarkIdx;
    const target = chatMessages.querySelector('.tool-entry[data-seq="' + preferredSeq + '"]')
      || chatMessages.querySelector('.msg-row[data-seq="' + preferredSeq + '"]');
    if (target) {
      target.scrollIntoView({ block: 'center', behavior: 'smooth' });
      followBottom = isNearBottom();
      updateScrollFab(!followBottom);
    }
    return;
  }

  const targetIdx = (dir === 0 || queryChanged || activeSearchMarkIdx < 0)
    ? (activeSearchMarks.length - 1)
    : (activeSearchMarkIdx + dir);

  markActiveSearchOccurrence(targetIdx, { scroll: true, smooth: true });
  store.ui.inChatSearchIdx = activeSearchMarkIdx;
}

// Event Wiring
btnNewChat.onclick = () => openLaunchModal({ isResume: false });
btnSidebarTerminal.onclick = () => openTerminalUrl(activeTerminalPid());
btnChatTerminal.onclick = () => {
  if (isActiveAStudioSession()) return;
  if (window.innerWidth < 768) {
    openTerminalUrl(activeTerminalPid());
  } else if (workbenchOpen && workbenchTab === 'term') {
    closeWorkbench();
  } else {
    openWorkbench('term');
  }
};
btnChatMonitor.onclick = () => {
  if (workbenchOpen && workbenchTab === 'monitor') closeWorkbench();
  else openWorkbench('monitor');
};
if (btnChatFiles) {
  btnChatFiles.onclick = () => {
    if (!store.active.conversationId) return;
    if (workbenchOpen && workbenchTab === 'files') closeWorkbench();
    else openWorkbench('files', { returnFocusEl: btnChatFiles });
  };
}
async function handleDismissState({ conversationId = '', wtPid = 0, seq = 0, triggerBtn = null }) {
  const lockKey = conversationId ? ('cid:' + conversationId) : (wtPid > 0 ? ('pid:' + wtPid) : '');
  if (lockKey && dismissingStateKeys.has(lockKey)) return;
  if (lockKey) dismissingStateKeys.add(lockKey);
  if (triggerBtn) triggerBtn.disabled = true;
  try {
    const res = await dismissSessionState({ conversationId, wtPid, seq });
    const nextState = (res && res.run_state) || 'idle';
    const nextReason = (res && res.state_reason) || '';
    const nextSeq = Number((res && res.state_seq) || seq || 0);
    const nextReviewKind = nextState === 'needs_review' ? String((res && res.review_kind) || '').trim() : '';
    const nextReviewTargetSeq = nextState === 'needs_review' ? Math.max(0, Math.trunc(Number((res && res.review_target_seq) || 0))) : 0;
    const a = store.active;
    if ((conversationId && a.conversationId === conversationId) || (wtPid > 0 && a.boundPid === wtPid)) {
      a.runState = nextState;
      a.stateReason = nextReason;
      a.reviewKind = nextReviewKind;
      a.reviewTargetSeq = nextReviewTargetSeq;
      if (nextSeq > 0) a.stateSeq = nextSeq;
      renderChatHeader();
    }
    for (const t of store.tabs) {
      if ((conversationId && t.conversation_id === conversationId) || (wtPid > 0 && Number(t.wt_pid || 0) === wtPid)) {
        t.run_state = nextState;
        t.state_reason = nextReason;
        t.review_kind = nextReviewKind;
        t.review_target_seq = nextReviewTargetSeq;
        if (nextSeq > 0) t.state_seq = nextSeq;
        break;
      }
    }
    renderSidebar();
    refreshOpenAtSuggestIfNeeded();
    await refreshConversationsList(false);
    if (nextState === 'needs_review' && nextReason) {
      showToast('当前存在待处理的「' + nextReason + '」，请先完成确认');
    } else {
      showToast('已标记为空闲');
    }
  } catch (err) {
    showToast('标为空闲失败：' + err.message);
  } finally {
    if (lockKey) dismissingStateKeys.delete(lockKey);
    if (triggerBtn) triggerBtn.disabled = false;
  }
}

if (hostBlock) {
  hostBlock.onclick = e => {
    if (e.target && e.target.closest && e.target.closest('#btnRemoteWebBadge, #btnSidebarFedPill')) return;
    openHostStatusPopover();
  };
  hostBlock.onkeydown = e => {
    if (e.key !== 'Enter' && e.key !== ' ') return;
    if (e.target && e.target.closest && e.target.closest('#btnRemoteWebBadge, #btnSidebarFedPill')) return;
    e.preventDefault();
    openHostStatusPopover();
  };
}

chatTitleWrap.onclick = e => {
  const focusReviewBtn = e.target && e.target.closest && e.target.closest('[data-act="focus-review"]');
  if (focusReviewBtn) {
    e.stopPropagation();
    focusPendingReviewTarget(true);
    return;
  }
  if (e.target && e.target.closest && e.target.closest('#btnChatAliasBadge, #btnChatRoleBadge, #btnChatRoundtableBadge, #btnChatFedBadge, #btnChatTaskBadge, #btnChatTimerBadge, #btnChatTeamBadge, #chatCtxBadge, #btnChatDismissState, [data-act="focus-review"]')) return;
  const a = store.active;
  if (a.rootConversationId || (store.activeRoundtable && store.activeRoundtable.roundtable_id)) return;
  if (a.conversationId || a.boundPid > 0) {
    openTitleModalForTarget({ conversationId: a.conversationId, pid: a.boundPid, focusField: 'title' });
  }
};
if (chatReviewBanner) {
  chatReviewBanner.onclick = e => {
    const actBtn = e.target && e.target.closest && e.target.closest('[data-review-act]');
    if (!actBtn) return;
    const act = actBtn.dataset.reviewAct;
    const a = store.active;
    if (act === 'locate') {
      focusPendingReviewTarget(true);
    } else if (act === 'terminal') {
      if (a.boundPid <= 0 || isActiveAStudioSession()) return;
      if (window.innerWidth < 768) {
        openTerminalUrl(activeTerminalPid());
      } else if (!workbenchOpen || workbenchTab !== 'term') {
        openWorkbench('term');
      }
    } else if (act === 'dismiss') {
      handleDismissState({
        conversationId: a.conversationId,
        wtPid: a.boundPid,
        seq: a.stateSeq || (a.items.length ? a.items[a.items.length - 1].seq : 0),
        triggerBtn: actBtn
      });
    }
  };
}
chatTitleWrap.onkeydown = e => {
  if (e.isComposing || e.keyCode === 229) return;
  if (e.key !== 'Enter' && e.key !== ' ') return;
  if (e.target !== chatTitleWrap) return;
  e.preventDefault();
  chatTitleWrap.onclick(e);
};
if (chatCtxBadgeEl) {
  chatCtxBadgeEl.onclick = e => {
    e.stopPropagation();
    if (!(store.active.conversationId || store.active.boundPid > 0)) return;
    monitorPanel.subTab = 'context';
    if (!workbenchOpen || workbenchTab !== 'monitor') {
      openWorkbench('monitor');
    } else {
      monitorPanel.render();
    }
  };
}
if (btnChatDismissState) {
  btnChatDismissState.onclick = e => {
    e.stopPropagation();
    const a = store.active;
    handleDismissState({
      conversationId: a.conversationId,
      wtPid: a.boundPid,
      seq: a.stateSeq || (a.items.length ? a.items[a.items.length - 1].seq : 0),
      triggerBtn: btnChatDismissState
    });
  };
}
btnToggleSidebar.onclick = toggleSidebarCollapsed;
btnQuickPalette.onclick = triggerQuickPalette;
btnCloseWorkbench.onclick = () => closeWorkbench({ restoreFocus: true });
if (workbenchBackdrop) {
  workbenchBackdrop.onclick = closeWorkbench;
}
if (btnWbMobileBack) {
  btnWbMobileBack.onclick = () => { leavePureTerminalToWelcome(); };
}
if (btnWbToggleSidebar) {
  btnWbToggleSidebar.onclick = toggleSidebarCollapsed;
}
if (btnWbSwitchToChat) {
  btnWbSwitchToChat.onclick = () => {
    const cid = btnWbSwitchToChat.dataset.convId || '';
    const pid = Number(btnWbSwitchToChat.dataset.pid || store.active.boundPid || 0);
    if (cid || pid > 0) {
      openConversation({ conversationId: cid, pid });
    }
  };
}
if (btnWbFontDec) btnWbFontDec.onclick = () => inlineTerm.adjustFontSize(-1);
if (btnWbFontInc) btnWbFontInc.onclick = () => inlineTerm.adjustFontSize(1);
if (btnWbRefit) btnWbRefit.onclick = () => inlineTerm.refit();
btnWbFitMode.onclick = () => inlineTerm.toggleFitMode();
btnWbRO.onclick = () => inlineTerm.toggleReadOnly();
btnWbFullscreen.onclick = () => openTerminalUrl(activeTerminalPid());
workbenchEl.querySelectorAll('[data-wb-tab]').forEach(btn => {
  btn.onclick = () => openWorkbench(btn.dataset.wbTab);
});
function triggerFileDownload(filePath) {
  if (!filePath) return;
  const a = document.createElement('a');
  a.href = fileDownloadUrl(filePath);
  a.download = '';
  document.body.appendChild(a);
  a.click();
  a.remove();
  const baseName = filePath.replace(/^.*[/\\]/, '');
  showToast('正在下载 ' + (baseName || '文件'));
}

wbPreviewMount.onclick = e => {
  if (e.target.closest('a[download]')) return;
  const f = e.target.closest('[data-file-path]');
  if (f && f.dataset.filePath) {
    const p = f.dataset.filePath;
    if (isImageFilePath(p)) {
      openImageLightbox(p);
    } else if (isBinaryFilePath(p)) {
      triggerFileDownload(p);
    } else {
      filePreview.open(p);
    }
    return;
  }
  const copyCodeBtn = e.target.closest('[data-act="copy-code"]');
  if (copyCodeBtn) {
    const codeEl = copyCodeBtn.closest('.md-code-card')?.querySelector('pre code');
    if (codeEl) copyText(codeEl.textContent || '', '已复制代码', copyCodeBtn);
  }
};
btnMobileBack.onclick = () => {
  stashActiveChatSnapshot();
  document.body.classList.remove('mobile-chat-open');
};
btnReturnMainSession.onclick = () => {
  if (store.active.rootConversationId) {
    openConversation({
      conversationId: store.active.rootConversationId,
      pid: store.active.rootBoundPid || store.active.boundPid
    });
  }
};

btnGlobalMore.onclick = () => {
  const rtList = collectRoundtableBannerOverviews();
  const rtActiveCount = rtList.filter(r => {
    const st = String((r && r.status) || '').toUpperCase();
    return st === 'RUNNING' || st === 'CONVERGING';
  }).length;
  const rtSub = rtActiveCount > 0
    ? ('（进行中 ' + rtActiveCount + ' 场）')
    : (rtList.length > 0 ? ('（' + rtList.length + ' 场）') : '');
  const rtHubItemHtml = store.roundtablesSupported
    ? '<button type="button" class="popover-item" data-pop="roundtable-hub"><span class="pop-item-label">'
      + W3_SVG_ROUNDTABLE + '<span>圆桌会议记录' + escapeHtml(rtSub) + '</span></span></button>'
    : '';
  const fedSub = store.fed.lockdown
    ? '（急停生效中）'
    : (store.fed.hosts.length > 0 ? ('（' + store.fed.hosts.length + ' 台已配对）') : '');
  const fedItemHtml = remoteWebState.active
    ? '<button type="button" class="popover-item has-sub-hint" data-pop="fed-hub"><span>跨主机协同与互信' + escapeHtml(fedSub) + '</span><span class="popover-sub-hint">策略修改' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '</span></button>'
    : '<button type="button" class="popover-item" data-pop="fed-hub">跨主机协同与互信' + escapeHtml(fedSub) + '</button>';
  const remoteLogoutHtml = remoteWebState.active
    ? '<div class="popover-sep"></div>'
      + '<button type="button" class="popover-item danger" data-pop="remote-web-logout">退出中转网页登录</button>'
    : '';
  openPopover(btnGlobalMore, ''
    + rtHubItemHtml
    + fedItemHtml
    + '<button type="button" class="popover-item" data-pop="doctor">系统健康自检与自愈</button>'
    + '<button type="button" class="popover-item" data-pop="settings">偏好设置（主题 / 排序 / 快捷键）</button>'
    + (isAStudioUiAvailable() ? '<button type="button" class="popover-item" data-pop="astudio">AStudio 远程控制（扫码登录 / 设备）</button>' : '')
    + '<button type="button" class="popover-item" data-pop="download-file">下载电脑文件</button>'
    + '<button type="button" class="popover-item" data-pop="refresh">刷新会话列表</button>'
    + '<div class="popover-sep"></div>'
    + '<button type="button" class="popover-item" data-pop="open-term">打开全屏终端视图</button>'
    + remoteLogoutHtml);
};

function resolveShareMeta() {
  const a = store.active;
  const rawTitle = String(a.title || '').trim();
  const cleanTitle = (rawTitle === '新对话' || rawTitle === '加载中...') ? '' : rawTitle;
  let provider = a.provider || '';
  if (!provider && a.conversationId) {
    if (a.conversationId.startsWith('agy-desktop:')) provider = 'agy-desktop';
    else if (a.conversationId.startsWith('claude:')) provider = 'claude';
    else if (a.conversationId.startsWith('codex:')) provider = 'codex';
    else if (a.conversationId.startsWith('pi:')) provider = 'pi';
    else if (a.conversationId.startsWith('astudio:')) provider = 'astudio';
    else provider = 'agy';
  }
  return { sessionTitle: cleanTitle, provider };
}

function findPrecedingUserQuestion(targetSeq) {
  const items = store.active.items || [];
  let idx = items.findIndex(x => x.seq === targetSeq);
  if (idx < 0) return '';
  for (let i = idx - 1; i >= 0; i--) {
    if (items[i].role === 'user') {
      const { cleanText } = parseUserMessageMeta(items[i].content || '');
      if (cleanText.trim()) return cleanText.trim();
    }
  }
  return '';
}

function openShareForMessage(seq) {
  const it = (store.active.items || []).find(x => x.seq === seq);
  if (!it || !(it.content || '').trim()) {
    showToast('当前消息暂无可分享正文');
    return;
  }
  const { sessionTitle, provider } = resolveShareMeta();
  const tsLabel = formatShortClock(it.created_at) || '';
  const isUser = it.role === 'user';
  const fullMd = isUser ? (parseUserMessageMeta(it.content || '').cleanText || it.content) : it.content;
  const questionText = isUser ? '' : findPrecedingUserQuestion(seq);
  closeModal();
  openShareModal({
    rootEl: modalRoot,
    mode: 'single',
    singlePayload: {
      answerMarkdown: fullMd,
      fullAnswerMarkdown: fullMd,
      isSelection: false,
      questionText,
      sessionTitle,
      provider,
      timestampLabel: tsLabel
    },
    onCopyText: copyText,
    onToast: showToast
  });
}

function openShareForSelection(seq, selectedMd) {
  const trimmed = String(selectedMd || '').trim();
  if (!trimmed) {
    showToast('未提取到可分享的选中内容');
    return;
  }
  const it = (store.active.items || []).find(x => x.seq === seq);
  const { sessionTitle, provider } = resolveShareMeta();
  const tsLabel = it ? (formatShortClock(it.created_at) || '') : '';
  const isUser = !!(it && it.role === 'user');
  const fullMd = it
    ? (isUser ? (parseUserMessageMeta(it.content || '').cleanText || it.content || '') : (it.content || ''))
    : '';
  const questionText = isUser ? '' : findPrecedingUserQuestion(seq);
  closeModal();
  openShareModal({
    rootEl: modalRoot,
    mode: 'single',
    singlePayload: {
      answerMarkdown: trimmed,
      fullAnswerMarkdown: fullMd,
      isSelection: true,
      questionText,
      sessionTitle,
      provider,
      timestampLabel: tsLabel
    },
    onCopyText: copyText,
    onToast: showToast
  });
}

function openShareForSession() {
  const items = store.active.items || [];
  const turns = [];
  for (const it of items) {
    if (it.role === 'user') {
      const { cleanText } = parseUserMessageMeta(it.content || '');
      if (cleanText.trim()) {
        turns.push({ role: 'user', seq: it.seq, clock: formatShortClock(it.created_at), content: cleanText.trim() });
      }
    } else if (it.role === 'assistant' && !(Array.isArray(it.tools) && it.tools.length > 0 && !(it.content || '').trim())) {
      const txt = String(it.content || '').trim();
      if (txt) {
        turns.push({ role: 'assistant', seq: it.seq, model: it.model || '', clock: formatShortClock(it.created_at), content: txt });
      }
    }
  }
  if (!turns.length) {
    showToast('当前会话暂无可分享文本消息');
    return;
  }
  const { sessionTitle, provider } = resolveShareMeta();
  const lastClock = turns[turns.length - 1].clock || '';
  closeModal();
  openShareModal({
    rootEl: modalRoot,
    mode: 'session',
    sessionPayload: {
      turns,
      sessionTitle,
      provider,
      timestampLabel: lastClock
    },
    onCopyText: copyText,
    onToast: showToast
  });
}

btnChatMore.onclick = () => {
  const a = store.active;
  const hasConv = !!a.conversationId;
  const hasPid = a.boundPid > 0;
  let html = '';
  if (remoteWebState.active && remoteWebState.session) {
    const rwModel = buildRemoteWebBadgeModel(remoteWebState.session);
    const pillCls = rwModel.isTemp ? 'remote-web-pill temp' : 'remote-web-pill trusted';
    html += '<div class="remote-web-menu-card">'
      + '<div class="remote-web-menu-row">'
        + '<span class="' + pillCls + '">' + rwModel.iconSvg + '<span>' + escapeHtml(rwModel.label) + '</span></span>'
        + '<span class="remote-web-menu-rem tabular">剩余 ' + escapeHtml(rwModel.remainingText) + '</span>'
      + '</div>'
      + '<button type="button" class="popover-item danger" data-pop="remote-web-logout">退出中转网页登录</button>'
      + '</div><div class="popover-sep"></div>';
  }
  if (hasConv || hasPid) {
    html += '<div class="popover-label">' + (a.rootConversationId ? '当前子会话' : '当前会话') + '</div>';
    if (hasConv) {
      html += '<button type="button" class="popover-item" data-pop="session-files"><span class="pop-item-label">' + SF_SVG_SESSION_FILES + '<span>会话文件</span></span></button>';
      html += '<button type="button" class="popover-item" data-pop="chat-search"><span class="pop-item-label">' + UI_SVG_SEARCH + '<span>搜索本会话消息</span></span></button>';
    }
    if (!a.rootConversationId) {
      const curTab = store.tabs.find(t => (a.conversationId && t.conversation_id === a.conversationId) || (a.boundPid > 0 && t.wt_pid === a.boundPid));
      const curHist = !curTab && a.conversationId ? store.conversations.find(c => c.conversation_id === a.conversationId) : null;
      const curPinned = !!((curTab && curTab.pinned) || (curHist && curHist.pinned));
      html += '<button type="button" class="popover-item" data-pop="pin"><span class="pop-item-label">' + UI_SVG_PIN + '<span>' + (curPinned ? '取消置顶' : '置顶会话') + '</span></span></button>';
      html += '<button type="button" class="popover-item" data-pop="btw"><span class="pop-item-label">' + UI_SVG_CHAT + '<span>旁路提问 (/btw)</span></span></button>';
      html += '<button type="button" class="popover-item" data-pop="rename"><span class="pop-item-label">' + UI_SVG_TAG + '<span>名称与别名</span></span></button>';
      html += '<button type="button" class="popover-item" data-pop="role"><span class="pop-item-label">' + UI_SVG_USER + '<span>设置会话角色</span></span></button>';
      if (hasPid) {
        const expLabel = (a.fedExposure && a.fedExposure.active) ? '（已开启）' : '（未开启）';
        if (remoteWebState.active) {
          html += '<button type="button" class="popover-item is-restricted-disabled" disabled title="' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '">'
            + '<span>跨机接入设置' + expLabel + '</span><span class="popover-sub-hint">' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '</span></button>';
        } else {
          html += '<button type="button" class="popover-item" data-pop="fed-expose">跨机接入设置' + expLabel + '</button>';
        }
      }
      if (a.provider === 'astudio' || (a.conversationId && a.conversationId.startsWith('astudio:'))) {
        html += '<button type="button" class="popover-item" data-pop="astudio-model"><span class="pop-item-label">' + UI_SVG_BOT + '<span>切换 AStudio 模型 / 权限</span></span></button>';
      }
    }
    if (hasConv) {
      html += '<button type="button" class="popover-item" data-pop="share-session">分享 / 导出当前会话</button>';
    }
  }
  html += '<div class="popover-sep"></div>'
    + '<button type="button" class="popover-item" data-pop="download-file">下载电脑文件</button>'
    + '<button type="button" class="popover-item" data-pop="settings">外观与偏好设置</button>';
  openPopover(btnChatMore, html);
};

if (btnChatAliasBadge) {
  btnChatAliasBadge.onclick = e => {
    e.stopPropagation();
    const a = store.active;
    if (a.rootConversationId) return;
    const shortOnly = btnChatAliasBadge.dataset.shortOnly || '';
    if (shortOnly) {
      copyText(shortOnly, '已复制会话短码 ' + shortOnly);
      return;
    }
    openTitleModalForTarget({ conversationId: a.conversationId, pid: a.boundPid, focusField: 'alias' });
  };
}

if (btnChatRoleBadge) {
  btnChatRoleBadge.onclick = e => {
    e.stopPropagation();
    const a = store.active;
    if (a.rootConversationId) return;
    openRoleModalForTarget({ conversationId: a.conversationId, pid: a.boundPid });
  };
}

function openTeamPopover(anchorEl, team, selfCid = '') {
  if (!anchorEl || !team) return;
  const selfShort = selfCid ? shortConvId(selfCid) : '';
  const aliasMap = buildAliasByConvIdMap();

  const items = [];
  if (Array.isArray(team.members) && team.members.length > 0) {
    for (const m of team.members) {
      if (!m) continue;
      const mCid = String(m.conversation_id || '').trim();
      const mShort = String(m.short_id || (mCid ? shortConvId(mCid) : '')).trim();
      if ((selfCid && mCid === selfCid) || (selfShort && mShort === selfShort)) continue;
      const t = store.tabs.find(x =>
        (mCid && x.conversation_id === mCid) ||
        (mShort && x.conversation_id && shortConvId(x.conversation_id) === mShort)
      );
      const histPeer = !t ? store.conversations.find(x =>
        (mCid && x.conversation_id === mCid) ||
        (mShort && x.conversation_id && shortConvId(x.conversation_id) === mShort)
      ) : null;
      const resolvedCid = mCid || (t && t.conversation_id) || (histPeer && histPeer.conversation_id) || '';
      const resolvedPid = Number((t && t.wt_pid) || m.wt_pid || 0);
      const sc = mShort || shortConvId(resolvedCid);
      const peerAlias = resolvePeerAlias(m, aliasMap, team);
      const peerTitle = cleanDisplayTitle((t && t.title) || m.title || (histPeer && histPeer.title) || '') || '会话';
      items.push({ cid: resolvedCid, pid: resolvedPid, sc, peerAlias, peerTitle });
    }
  } else {
    const rawPeers = (team.peers && team.peers.length ? team.peers : (team.direct_peers || []))
      .filter(ref => ref && ref !== selfCid && ref !== selfShort);
    for (const ref of rawPeers) {
      const t = store.tabs.find(x =>
        x.conversation_id === ref ||
        (x.conversation_id && shortConvId(x.conversation_id) === ref)
      );
      const histPeer = !t ? store.conversations.find(x =>
        x.conversation_id === ref ||
        (x.conversation_id && shortConvId(x.conversation_id) === ref)
      ) : null;
      const resolvedCid = (t && t.conversation_id) || (histPeer && histPeer.conversation_id) || (String(ref).startsWith('#') ? '' : String(ref));
      const resolvedPid = Number((t && t.wt_pid) || 0);
      const sc = String(ref).startsWith('#') ? String(ref) : shortConvId(resolvedCid);
      const peerAlias = resolvePeerAlias(ref, aliasMap, team);
      const peerTitle = cleanDisplayTitle((t && t.title) || (histPeer && histPeer.title) || '') || '会话';
      items.push({ cid: resolvedCid, pid: resolvedPid, sc, peerAlias, peerTitle });
    }
  }

  let html = '<div class="popover-label">协同会话成员 (' + (team.member_count || items.length + 1) + ')</div>';
  for (const it of items) {
    const mentionToken = it.peerAlias || it.sc;
    const peerMainHtml = it.peerAlias
      ? ('<span style="display:inline-flex;align-items:center;gap:5px;min-width:0">'
        + '<span class="alias-pill"><span class="alias-pill-text">' + escapeHtml('@' + it.peerAlias) + '</span></span>'
        + (it.sc ? '<span class="conv-short-code">' + escapeHtml(it.sc) + '</span>' : '')
        + '<span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap">' + escapeHtml(it.peerTitle) + '</span>'
        + '</span>')
      : ('<span>' + escapeHtml((it.sc ? (it.sc + ' · ') : '') + it.peerTitle) + '</span>');
    html += '<button type="button" class="popover-item" data-team-open="' + escapeHtml(it.cid) + '" data-team-pid="' + it.pid + '">'
      + peerMainHtml
      + '<span style="color:var(--text-muted);font-size:11px;flex-shrink:0">切换</span></button>'
      + '<button type="button" class="popover-item" data-team-mention="' + escapeHtml(mentionToken) + '">在输入框插入 @' + escapeHtml(mentionToken) + '</button>';
  }
  openPopover(anchorEl, html);
}

if (btnChatRoundtableBadge) {
  btnChatRoundtableBadge.onclick = async e => {
    e.stopPropagation();
    const rtId = (btnChatRoundtableBadge.dataset && btnChatRoundtableBadge.dataset.rtId)
      || (store.active && store.active.activeRoundtableId)
      || '';
    if (rtId) await openRoundtableView(rtId);
  };
}

btnChatTeamBadge.onclick = e => {
  e.stopPropagation();
  openTeamPopover(btnChatTeamBadge, store.active.team, store.active.conversationId || '');
};

let timerCountdownTicker = null;

function timersSignature(list) {
  if (!Array.isArray(list) || list.length === 0) return '';
  return list.map(t => (t.task_id || '') + '|' + (t.fire_at || '') + '|' + (t.cron_expression || '') + '|' + (t.timer_condition || '')).join(';');
}

function tasksSignature(list) {
  if (!Array.isArray(list) || list.length === 0) return '';
  return list.map(t => (t.task_id || '') + '|' + (t.kind || '') + '|' + (t.stage || '') + '|' + (t.started_at || '')).join(';');
}

function maybeCloseStaleTimerPopover(cid, pid, timers) {
  if (!activeTimerPopoverKey) return;
  if (Array.isArray(timers) && timers.length > 0) return;
  const normPid = Number(pid || 0);
  const matches = (activeTimerPopoverKey.cid && cid && activeTimerPopoverKey.cid === cid)
    || (activeTimerPopoverKey.pid > 0 && normPid > 0 && activeTimerPopoverKey.pid === normPid);
  if (matches) {
    closePopover();
  }
}

function maybeCloseStaleTaskPopover(cid, pid, tasks) {
  if (!activeTaskPopoverKey) return;
  if (Array.isArray(tasks) && tasks.length > 0) return;
  const normPid = Number(pid || 0);
  const matches = (activeTaskPopoverKey.cid && cid && activeTaskPopoverKey.cid === cid)
    || (activeTaskPopoverKey.pid > 0 && normPid > 0 && activeTaskPopoverKey.pid === normPid);
  if (matches) {
    closePopover();
  }
}

function getVisibleCountdownNodes() {
  const all = document.querySelectorAll('[data-timer-fire-at], [data-task-started-at], [data-rt-deadline], [data-rt-think-since], [data-fed-ap-exp], [data-thinking-started-at]');
  const visible = [];
  for (const el of all) {
    if (!el.closest('.hidden')) visible.push(el);
  }
  return visible;
}

function updateLiveTimerCountdowns() {
  if (document.hidden) return;
  const nodes = getVisibleCountdownNodes();
  if (nodes.length === 0) {
    if (timerCountdownTicker) {
      clearInterval(timerCountdownTicker);
      timerCountdownTicker = null;
    }
    return;
  }
  const nowMs = Date.now();
  for (const el of nodes) {
    const thinkStarted = el.getAttribute('data-thinking-started-at');
    if (thinkStarted) {
      const dur = formatThinkingElapsedSec(Number(thinkStarted), nowMs);
      const nextText = '思考中' + (dur ? (' ' + dur) : '…');
      if (el.textContent !== nextText) el.textContent = nextText;
      continue;
    }
    const rtThinkSince = el.getAttribute('data-rt-think-since');
    if (rtThinkSince) {
      const elapsed = formatRoundtableElapsed(Number(rtThinkSince), nowMs);
      if (el.textContent !== elapsed) el.textContent = elapsed;
      continue;
    }
    const rtDeadline = el.getAttribute('data-rt-deadline');
    if (rtDeadline) {
      const cd = formatRoundtableCountdown(Number(rtDeadline), nowMs);
      const rt = store.activeRoundtable;
      if (rt && cd) {
        const nextText = ' · ' + cd;
        if (el.textContent !== nextText) el.textContent = nextText;
      }
      continue;
    }
    const fedApExp = el.getAttribute('data-fed-ap-exp');
    if (fedApExp) {
      const cd = formatFedApprovalCountdown(Number(fedApExp), nowMs);
      const nextText = cd.expired ? '已过期' : ('剩余 ' + cd.text);
      if (el.textContent !== nextText) el.textContent = nextText;
      el.classList.toggle('urgent', !!cd.urgent);
      if (cd.expired) {
        const card = el.closest('.fed-approval-card');
        if (card) {
          card.querySelectorAll('.fed-ap-btn').forEach(b => { b.disabled = true; });
        }
      }
      continue;
    }
    const fireAt = el.getAttribute('data-timer-fire-at');
    if (fireAt) {
      const prefix = el.getAttribute('data-timer-prefix') || '';
      const nextText = prefix + formatTimerCountdown({ fire_at: fireAt }, nowMs);
      if (el.textContent !== nextText) {
        el.textContent = nextText;
      }
      continue;
    }
    const startedAt = el.getAttribute('data-task-started-at');
    if (startedAt) {
      const prefix = el.getAttribute('data-task-prefix') || '';
      const elapsed = formatTaskElapsed(startedAt, nowMs);
      if (elapsed) {
        const nextText = prefix + elapsed;
        if (el.textContent !== nextText) {
          el.textContent = nextText;
        }
      }
    }
  }
}

function syncTimerCountdownTicker() {
  if (document.hidden) {
    if (timerCountdownTicker) {
      clearInterval(timerCountdownTicker);
      timerCountdownTicker = null;
    }
    return;
  }
  const hasAny = getVisibleCountdownNodes().length > 0;
  if (hasAny && !timerCountdownTicker) {
    timerCountdownTicker = setInterval(updateLiveTimerCountdowns, 1000);
  } else if (!hasAny && timerCountdownTicker) {
    clearInterval(timerCountdownTicker);
    timerCountdownTicker = null;
  }
}

function openTimersPopover(anchorEl, timers, { cid = '', pid = 0 } = {}) {
  if (!anchorEl || !Array.isArray(timers) || timers.length === 0) return;
  const nowMs = Date.now();
  let html = '<div class="popover-label">活跃定时任务 (' + timers.length + ')</div>'
    + '<div class="timer-pop-list">';
  for (const t of timers) {
    const isCron = !!t.cron_expression;
    const cdVal = formatTimerCountdown(t, nowMs);
    const cdPrefix = isCron ? '周期 ' : '剩余 ';
    const fireAttr = (!isCron && t.fire_at)
      ? (' data-timer-fire-at="' + escapeHtml(t.fire_at) + '" data-timer-prefix="' + escapeHtml(cdPrefix) + '"')
      : '';
    const tagText = t.is_daemon ? '常驻' : (isCron ? '循环' : '一次性');
    const startedClock = t.started_at ? formatShortClock(t.started_at) : '';
    const condLabel = formatTimerConditionLabel(t.timer_condition);
    const metaText = [startedClock ? ('创建于 ' + startedClock) : '', condLabel].filter(Boolean).join(' · ');
    html += '<div class="timer-pop-item">'
      + '<div class="timer-pop-head">'
      + '<span class="timer-pop-cd"' + fireAttr + '>' + escapeHtml(cdPrefix + cdVal) + '</span>'
      + '<span class="timer-pop-tag">' + escapeHtml(tagText) + '</span>'
      + '</div>'
      + '<div class="timer-pop-desc">' + escapeHtml(t.description || t.task_id || '定时任务') + '</div>'
      + (metaText ? '<div class="timer-pop-meta">' + escapeHtml(metaText) + '</div>' : '')
      + '</div>';
  }
  html += '</div>';
  if (cid || pid > 0) {
    html += '<div class="popover-sep"></div>'
      + '<button type="button" class="popover-item" data-timer-monitor-cid="' + escapeHtml(cid) + '" data-timer-monitor-pid="' + Number(pid || 0) + '">在任务面板查看详情</button>';
  }
  openPopover(anchorEl, html, { menuClass: 'timer-popover-menu', align: 'left' });
  activeTimerPopoverKey = { cid: cid || '', pid: Number(pid || 0) };
  syncTimerCountdownTicker();
}

function openTasksPopover(anchorEl, tasks, { cid = '', pid = 0 } = {}) {
  if (!anchorEl || !Array.isArray(tasks) || tasks.length === 0) return;
  const html = buildTasksPopoverHtml(tasks, { cid, pid, nowMs: Date.now() });
  openPopover(anchorEl, html, { menuClass: 'timer-popover-menu', align: 'left' });
  activeTaskPopoverKey = { cid: cid || '', pid: Number(pid || 0) };
  syncTimerCountdownTicker();
}

btnChatTaskBadge.onclick = e => {
  e.stopPropagation();
  const a = store.active;
  const tab = store.tabs.find(t => (a.conversationId && t.conversation_id === a.conversationId) || (a.boundPid > 0 && t.wt_pid === a.boundPid));
  const tasks = a.activeTasksLoaded
    ? (Array.isArray(a.activeTasks) ? a.activeTasks : [])
    : (tab && Array.isArray(tab.active_tasks) ? tab.active_tasks : []);
  openTasksPopover(btnChatTaskBadge, tasks, { cid: a.conversationId, pid: a.boundPid });
};

btnChatTimerBadge.onclick = e => {
  e.stopPropagation();
  const a = store.active;
  const tab = store.tabs.find(t => (a.conversationId && t.conversation_id === a.conversationId) || (a.boundPid > 0 && t.wt_pid === a.boundPid));
  const timers = a.activeTimersLoaded
    ? (Array.isArray(a.activeTimers) ? a.activeTimers : [])
    : (tab && Array.isArray(tab.active_timers) ? tab.active_timers : []);
  openTimersPopover(btnChatTimerBadge, timers, { cid: a.conversationId, pid: a.boundPid });
};

popoverRoot.onclick = async e => {
  if (e.target === popoverRoot) { closePopover(); return; }
  const btn = e.target.closest('button');
  if (!btn || btn.disabled) return;
  const hostPopAct = btn.dataset.hostPop;
  if (hostPopAct) {
    if (hostPopAct === 'refresh-metrics') {
      fetchHostMetricsOnDemand({ manual: true });
      return;
    }
    if (hostPopAct === 'refresh-all') {
      refreshConversationsList(false, { tabsOnly: false });
      fetchHostMetricsOnDemand({ manual: true });
      return;
    }
    if (hostPopAct === 'doctor') {
      closePopover();
      openDoctorModal({ autoRefresh: false, returnFocusEl: hostBlock });
      return;
    }
    if (hostPopAct === 'diag') {
      closePopover();
      openHostDiagnosticsModal();
      return;
    }
  }
  const rolePopClear = btn.dataset.rolePopClear;
  const rolePopFilter = btn.dataset.rolePopFilter;
  const pop = btn.dataset.pop;
  const cardPop = btn.dataset.cardPop;
  const cardCtx = activeCardMenuTarget;
  const teamOpen = btn.dataset.teamOpen;
  const teamMention = btn.dataset.teamMention;
  const timerMonitorCid = btn.dataset.timerMonitorCid;
  const timerMonitorPid = Number(btn.dataset.timerMonitorPid || '0');
  closePopover();

  if (rolePopClear) {
    store.roleFilter = '';
    store.astudioFolderFilterCollapsed = false;
    renderSidebar();
    return;
  }
  if (rolePopFilter !== undefined) {
    store.roleFilter = (rolePopFilter && store.roleFilter === rolePopFilter) ? '' : rolePopFilter;
    store.astudioFolderFilterCollapsed = false;
    renderSidebar();
    return;
  }

  if (timerMonitorCid || timerMonitorPid > 0) {
    const sameOpen = !store.active.rootConversationId && (
      (timerMonitorCid && store.active.conversationId === timerMonitorCid)
      || (!timerMonitorCid && timerMonitorPid > 0 && store.active.boundPid === timerMonitorPid)
    );
    if (!sameOpen) {
      await openConversation({ conversationId: timerMonitorCid || '', pid: timerMonitorPid, includeSeq: 0 });
    }
    const alreadyMonitor = workbenchOpen && workbenchTab === 'monitor';
    monitorPanel.subTab = 'tasks';
    if (!alreadyMonitor) {
      openWorkbench('monitor');
    } else {
      monitorPanel.render();
      if (!monitorPanel.lastRbuildLoaded && !monitorPanel.loadingBuilds) {
        monitorPanel.refresh(true, false);
      }
    }
    return;
  }

  if (cardPop && cardCtx) {
    await runConvCardAction(cardPop, cardCtx);
    return;
  }

  if (teamOpen) {
    openConversation({ conversationId: teamOpen, pid: Number(btn.dataset.teamPid || 0) });
    return;
  }
  if (teamMention) {
    composerInput.value = (composerInput.value ? composerInput.value + ' ' : '') + '@' + teamMention + ' ';
    composerInput.focus();
    autoGrowComposer();
    updateComposerButtons();
    scheduleDraftSync();
    return;
  }
  if (pop === 'settings') openSettingsModal();
  else if (pop === 'roundtable-hub') openRoundtableHubModal(btnGlobalMore);
  else if (pop === 'doctor') openDoctorModal({ autoRefresh: false, returnFocusEl: btnGlobalMore });
  else if (pop === 'fed-hub') openFedHubEntry();
  else if (pop === 'fed-expose') openFedExposureForTarget({ conversationId: store.active.conversationId, pid: store.active.boundPid });
  else if (pop === 'astudio') openAStudioModal();
  else if (pop === 'download-file') openDownloadFileModal();
  else if (pop === 'refresh') { await refreshConversationsList(false); showToast('已刷新'); }
  else if (pop === 'open-term') openTerminalUrl(activeTerminalPid());
  else if (pop === 'copy-short') copyText(shortConvId(store.active.conversationId), '已复制会话编号');
  else if (pop === 'copy-alias' && store.active.alias) copyText('@' + store.active.alias, '已复制会话别名');
  else if (pop === 'btw') openBtwDrawer();
  else if (pop === 'pin') {
    const a = store.active;
    if (!a.rootConversationId && (a.conversationId || a.boundPid > 0)) {
      const curTab = store.tabs.find(t => (a.conversationId && t.conversation_id === a.conversationId) || (a.boundPid > 0 && t.wt_pid === a.boundPid));
      const curHist = !curTab && a.conversationId ? store.conversations.find(c => c.conversation_id === a.conversationId) : null;
      const nextPin = !((curTab && curTab.pinned) || (curHist && curHist.pinned));
      try {
        await setPin({ conversationId: a.conversationId, pid: a.boundPid, pinned: nextPin });
        await refreshConversationsList(false);
        renderChatHeader();
        showToast(nextPin ? '已置顶' : '已取消置顶');
      } catch (err) {
        showToast('置顶失败：' + err.message);
      }
    }
  }
  else if (pop === 'role') openRoleModalForTarget({ conversationId: store.active.conversationId, pid: store.active.boundPid });
  else if (pop === 'astudio-model') openAStudioModelModal(store.active.conversationId);
  else if (pop === 'share-session') openShareForSession();
  else if (pop === 'rename') openTitleModalForTarget({ conversationId: store.active.conversationId, pid: store.active.boundPid, focusField: 'alias' });
  else if (pop === 'chat-search') openInChatSearch();
  else if (pop === 'session-files') {
    if (store.active.conversationId) openWorkbench('files', { returnFocusEl: btnChatFiles });
  }
  else if (pop === 'monitor') openWorkbench('monitor');
  else if (pop === 'local-pick-files') handleLocalPick('files');
  else if (pop === 'local-pick-folder') handleLocalPick('folder');
  else if (pop === 'local-upload-image') imageFileInput.click();
  else if (pop === 'remote-web-logout') triggerRemoteWebLogout();
};

popoverRoot.oncontextmenu = e => {
  e.preventDefault();
  closePopover();
  const under = document.elementFromPoint(e.clientX, e.clientY);
  const nextCard = under && under.closest ? under.closest('.conv-card') : null;
  if (nextCard) {
    openConvCardMenu(nextCard, { x: e.clientX, y: e.clientY });
  }
};

modalRoot.onclick = e => { if (e.target === modalRoot) closeModal(); };
lightboxRoot.onclick = e => { if (e.target === lightboxRoot) closeLightbox(); };

// Global Search
globalSearchInput.oninput = () => {
  const q = globalSearchInput.value.trim();
  store.globalSearch.query = q;
  store.astudioFolderFilterCollapsed = false;
  btnClearGlobalSearch.classList.toggle('hidden', !q);
  renderSidebar();

  if (globalSearchTimer) clearTimeout(globalSearchTimer);
  const needRemote = q.length >= 2 || /[^\x00-\x7f]/.test(q);
  if (!needRemote) {
    store.globalSearch.hits = [];
    store.globalSearch.loading = false;
    return;
  }
  store.globalSearch.loading = true;
  renderSidebar();
  globalSearchTimer = setTimeout(async () => {
    try {
      const resp = await searchGlobal(q, 30);
      if (store.globalSearch.query !== q) return;
      store.globalSearch.hits = (resp && Array.isArray(resp.hits)) ? resp.hits : [];
    } catch {
      if (store.globalSearch.query !== q) return;
      store.globalSearch.hits = [];
    } finally {
      if (store.globalSearch.query === q) {
        store.globalSearch.loading = false;
        renderSidebar();
      }
    }
  }, 300);
};
btnClearGlobalSearch.onclick = () => {
  globalSearchInput.value = '';
  store.globalSearch.query = '';
  store.astudioFolderFilterCollapsed = false;
  store.globalSearch.hits = [];
  store.globalSearch.loading = false;
  btnClearGlobalSearch.classList.add('hidden');
  renderSidebar();
};

if (roleFilterBar) {
  roleFilterBar.onclick = e => {
    const moreBtn = e.target.closest('[data-role-more]');
    if (moreBtn) {
      if (activeRoleFilterPopoverOpen) {
        closePopover({ restoreFocus: true });
      } else {
        openRoleFilterPopover(moreBtn);
      }
      return;
    }
    const chip = e.target.closest('[data-role-filter]');
    if (!chip) return;
    if (activeRoleFilterPopoverOpen) closePopover();
    const nextKey = chip.dataset.roleFilter || '';
    store.roleFilter = (nextKey && store.roleFilter === nextKey) ? '' : nextKey;
    store.astudioFolderFilterCollapsed = false;
    renderSidebar();
  };
}

if (attentionBar) {
  attentionBar.onclick = e => {
    const clearBtn = e.target.closest('[data-attn-clear]');
    if (clearBtn) {
      store.statusFilter = '';
      store.astudioFolderFilterCollapsed = false;
      renderSidebar();
      return;
    }
    const chip = e.target.closest('[data-attn-state]');
    if (!chip) return;
    const targetState = chip.dataset.attnState || '';
    if (targetState !== 'needs_review' && targetState !== 'running' && targetState !== 'error') return;
    // Toggle 4-state orthogonal filter (stacks cleanly with store.roleFilter & globalSearch)
    store.statusFilter = store.statusFilter === targetState ? '' : targetState;
    store.astudioFolderFilterCollapsed = false;
    renderSidebar();
    if (sidebarList) sidebarList.scrollTop = 0;
  };
}

// Sidebar single-slot roundtable banner click delegation
if (sidebarRoundtableBanner) {
  sidebarRoundtableBanner.onclick = async e => {
    const actBtn = e.target.closest('[data-rt-banner-act]');
    if (!actBtn) return;
    const act = actBtn.dataset.rtBannerAct || '';
    const rtId = actBtn.dataset.rtId || '';
    const updatedAtMs = Number(actBtn.dataset.rtUpdatedAt || '0');
    if (act === 'dismiss') {
      e.stopPropagation();
      if (rtId) {
        dismissDoneRoundtableBanner(store, rtId, updatedAtMs);
        lastSidebarRtBannerHtml = '';
        renderSidebarRoundtableBanner();
      }
      return;
    }
    if (act === 'hub') {
      e.stopPropagation();
      openRoundtableHubModal(actBtn);
      return;
    }
    if (act === 'open' && rtId) {
      const wrap = actBtn.closest('.rt-home-banner');
      if (wrap && wrap.dataset.rtBannerMode === 'done_unread') {
        markRoundtableSummarySeen(store, rtId, updatedAtMs);
        lastSidebarRtBannerHtml = '';
        renderSidebarRoundtableBanner();
      }
      await openRoundtableView(rtId);
    }
  };
}

// Sidebar click delegation
sidebarList.onclick = async e => {
  const rtChipBtn = e.target.closest('[data-rt-chip-act="open"]');
  if (rtChipBtn) {
    e.stopPropagation();
    const rtId = rtChipBtn.dataset.rtId || '';
    if (rtId) await openRoundtableView(rtId);
    return;
  }

  const openRtBtn = e.target.closest('[data-open-rt]');
  if (openRtBtn) {
    const rtId = openRtBtn.dataset.openRt || '';
    if (rtId) await openRoundtableView(rtId);
    return;
  }

  const toggleBtn = e.target.closest('[data-act]');
  if (toggleBtn) {
    const act = toggleBtn.dataset.act;
    if (act === 'clear-sidebar-filters') {
      globalSearchInput.value = '';
      store.globalSearch.query = '';
      store.globalSearch.hits = [];
      store.globalSearch.loading = false;
      store.roleFilter = '';
      store.statusFilter = '';
      store.astudioFolderFilterCollapsed = false;
      btnClearGlobalSearch.classList.add('hidden');
      renderSidebar();
      return;
    }
    if (act === 'toggle-astudio-folder') {
      const isFiltered = Boolean((store.globalSearch.query || '').trim() || store.roleFilter || store.statusFilter);
      if (isFiltered) {
        store.astudioFolderFilterCollapsed = !store.astudioFolderFilterCollapsed;
      } else {
        store.astudioFolderOpen = !store.astudioFolderOpen;
        persistAStudioFolderOpen(store);
      }
      renderSidebar();
      return;
    }
    if (act === 'retry-sidebar') {
      lastSidebarHtml = '';
      sidebarList.innerHTML = '<div class="empty-hint">正在加载会话列表...</div>';
      refreshConversationsList(true);
      return;
    }
    if (act === 'expand-history') store.historyVisibleLimit += 12;
    else if (act === 'collapse-history') store.historyVisibleLimit = 8;
    renderSidebar();
    return;
  }

  const card = e.target.closest('.conv-card');
  if (!card) return;
  const cid = card.dataset.cid || '';
  const pid = Number(card.dataset.pid || '0');
  const kind = card.dataset.kind;
  const includeSeq = Number(card.dataset.includeSeq || '0');

  const actBtn = e.target.closest('[data-card-act]');
  if (actBtn) {
    e.stopPropagation();
    const act = actBtn.dataset.cardAct;
    if (act === 'dismiss-state') {
      const seq = Number(card.dataset.stateSeq || '0');
      await handleDismissState({ conversationId: cid, wtPid: pid, seq, triggerBtn: actBtn });
    } else if (act === 'alias') {
      openTitleModalForTarget({ conversationId: cid, pid, focusField: 'alias' });
    } else if (act === 'role') {
      openRoleModalForTarget({ conversationId: cid, pid });
    } else if (act === 'fed') {
      openFedExposureForTarget({ conversationId: cid, pid });
    } else if (act === 'tasks') {
      const tab = store.tabs.find(t => (cid && t.conversation_id === cid) || (pid > 0 && t.wt_pid === pid));
      const tasks = (tab && Array.isArray(tab.active_tasks)) ? tab.active_tasks : [];
      openTasksPopover(actBtn, tasks, { cid, pid });
    } else if (act === 'timers') {
      const tab = store.tabs.find(t => (cid && t.conversation_id === cid) || (pid > 0 && t.wt_pid === pid));
      const timers = (tab && Array.isArray(tab.active_timers)) ? tab.active_timers : [];
      openTimersPopover(actBtn, timers, { cid, pid });
    } else if (act === 'team') {
      const tab = store.tabs.find(t => (cid && t.conversation_id === cid) || (pid > 0 && t.wt_pid === pid));
      if (tab && tab.team && tab.team.member_count >= 2) {
        openTeamPopover(actBtn, tab.team, cid);
      }
    } else if (act === 'menu') {
      openConvCardMenu(card, actBtn);
    }
    return;
  }

  if (kind === 'other' && pid > 0) {
    openPureTerminal(pid);
    return;
  }
  const searchQuery = (store.globalSearch.query || '').trim();
  const focusReview = card.dataset.runState === 'needs_review' && !(includeSeq > 0) && !searchQuery;
  openConversation({ conversationId: cid, pid, includeSeq, searchQuery, focusReview });
};

sidebarList.addEventListener('keydown', e => {
  if (e.isComposing || e.keyCode === 229) return;
  if (e.key !== 'Enter' && e.key !== ' ') return;
  const card = e.target;
  if (!card || !card.classList || !card.classList.contains('conv-card')) return;
  e.preventDefault();
  const cid = card.dataset.cid || '';
  const pid = Number(card.dataset.pid || '0');
  const kind = card.dataset.kind;
  const includeSeq = Number(card.dataset.includeSeq || '0');
  if (kind === 'other' && pid > 0) {
    openPureTerminal(pid);
    return;
  }
  const searchQuery = (store.globalSearch.query || '').trim();
  const focusReview = card.dataset.runState === 'needs_review' && !(includeSeq > 0) && !searchQuery;
  openConversation({ conversationId: cid, pid, includeSeq, searchQuery, focusReview });
});

sidebarList.oncontextmenu = e => {
  const card = e.target.closest('.conv-card');
  if (!card) return;
  e.preventDefault();
  const anchor = (e.clientX === 0 && e.clientY === 0)
    ? (card.querySelector('.conv-menu-btn') || card)
    : { x: e.clientX, y: e.clientY };
  openConvCardMenu(card, anchor);
};

// Graceful fallback when a lazy thumbnail image fails to load (CSP-compliant, no inline onerror)
chatMessages.addEventListener('error', e => {
  const target = e.target;
  if (target && target.classList && target.classList.contains('img-thumb-img')) {
    const frame = target.closest('.img-thumb-frame');
    if (frame) frame.classList.add('broken');
  }
}, true);

// Messages click delegation
chatMessages.onclick = async e => {
  if (e.target.closest('a[download]')) return;

  // W3-A: Live Command Dashboard interactions (only active when no session is selected)
  const dashActBtn = e.target.closest('[data-dash-act]');
  if (dashActBtn) {
    const da = dashActBtn.dataset.dashAct;
    if (da === 'open-host-pop') { openHostStatusPopover(); return; }
    if (da === 'new-chat') { openLaunchModal(); return; }
    if (da === 'quick-palette') { openQuickPalette(); return; }
    if (da === 'open-doctor') { openDoctorModal({ autoRefresh: false }); return; }
    if (da === 'view-all-urgent') {
      store.statusFilter = 'urgent';
      store.roleFilter = '';
      renderSidebar();
      if (sidebarList) sidebarList.scrollTop = 0;
      if (window.innerWidth < 768) document.body.classList.remove('mobile-chat-open');
      return;
    }
  }
  const dashFilterBtn = e.target.closest('[data-dash-filter]');
  if (dashFilterBtn) {
    const key = dashFilterBtn.dataset.dashFilter || '';
    const wasSame = store.statusFilter === key;
    store.statusFilter = (key === 'online' || wasSame) ? '' : key;
    renderSidebar();
    if (sidebarList) sidebarList.scrollTop = 0;
    if (key !== 'online' && !wasSame) {
      const firstMatch = (store.tabs || []).find(t => isStatusFilterMatch(t, key));
      if (firstMatch) {
        if (!firstMatch.has_agy && firstMatch.wt_pid > 0) openPureTerminal(firstMatch.wt_pid, firstMatch);
        else openConversation({
          conversationId: firstMatch.conversation_id || '',
          pid: firstMatch.wt_pid || 0,
          focusReview: firstMatch.run_state === 'needs_review'
        });
      }
    }
    return;
  }
  const dashOpenBtn = e.target.closest('[data-dash-open-cid], [data-dash-open-pid]');
  if (dashOpenBtn) {
    const cid = dashOpenBtn.dataset.dashOpenCid || '';
    const pid = Number(dashOpenBtn.dataset.dashOpenPid || '0');
    const kind = dashOpenBtn.dataset.dashOpenKind || 'agy';
    const focusReview = dashOpenBtn.dataset.dashOpenState === 'needs_review';
    if (kind === 'other' && pid > 0) openPureTerminal(pid);
    else openConversation({ conversationId: cid, pid, focusReview });
    return;
  }
  const dashWsBtn = e.target.closest('[data-dash-launch-cwd]');
  if (dashWsBtn) {
    const cwd = dashWsBtn.dataset.dashLaunchCwd || '';
    const prov = dashWsBtn.dataset.dashLaunchProvider || '';
    const args = dashWsBtn.dataset.dashLaunchArgs || '';
    const preset = prov === 'agy-desktop' ? 'agy' : prov;
    openLaunchModal({ defaultCwd: cwd, defaultPreset: preset, defaultArgs: args });
    return;
  }

  // W3-C: Roundtable summary card & decision actions inside chatMessages
  const rtDecisionBtn = e.target.closest('[data-rt-decision-act]');
  if (rtDecisionBtn) {
    await handleRoundtableDecisionAction(rtDecisionBtn.dataset.rtDecisionAct, rtDecisionBtn);
    return;
  }

  const rtActBtn = e.target.closest('[data-rt-act]');
  if (rtActBtn) {
    await handleRoundtableAction(rtActBtn.dataset.rtAct, rtActBtn);
    return;
  }

  const fileEl = e.target.closest('[data-file-path]');
  if (fileEl && fileEl.dataset.filePath && fileEl.dataset.act !== 'open-image') {
    const p = fileEl.dataset.filePath;
    if (isImageFilePath(p)) {
      openImageLightbox(p);
    } else if (isBinaryFilePath(p)) {
      triggerFileDownload(p);
    } else {
      openWorkbench('preview', { filePath: p });
    }
    return;
  }

  const openRtCardBtn = e.target.closest('[data-open-roundtable-id]');
  if (openRtCardBtn) {
    e.stopPropagation();
    const rtId = openRtCardBtn.getAttribute('data-open-roundtable-id') || '';
    const row = openRtCardBtn.closest('.peer-proto-row');
    const protoKey = row && row.dataset ? row.dataset.protoKey : '';
    if (rtId) {
      await openRoundtableFromCard(rtId, protoKey);
    }
    return;
  }

  const protoCopyRawBtn = e.target.closest('.peer-proto-copy-raw');
  if (protoCopyRawBtn) {
    const row = protoCopyRawBtn.closest('.peer-proto-row');
    const seq = Number(row && row.dataset ? row.dataset.seq : 0);
    const it = seq > 0 ? (store.active.items || []).find(x => x.seq === seq) : null;
    if (it && it.content) {
      copyText(it.content, '已复制协议原文', protoCopyRawBtn);
    }
    return;
  }

  const protoHeaderBtn = e.target.closest('.peer-proto-header, .peer-proto-rt-peek[data-proto-peek], .peer-proto-collapse-btn, .peer-proto-footer');
  if (protoHeaderBtn) {
    if (protoHeaderBtn.classList.contains('peer-proto-footer') && e.target.closest('button, a, input, [data-copy-path], [data-open-roundtable-id], .peer-proto-footer-actions')) {
      return;
    }
    const row = protoHeaderBtn.closest('.peer-proto-row');
    const protoKey = row && row.dataset ? row.dataset.protoKey : '';
    if (protoKey) {
      const isBottomCollapse = protoHeaderBtn.classList.contains('peer-proto-collapse-btn') || protoHeaderBtn.classList.contains('peer-proto-footer');
      const isPeekExpand = protoHeaderBtn.classList.contains('peer-proto-rt-peek');
      const prevScrollTop = chatMessages.scrollTop;
      const boxTop = chatMessages.getBoundingClientRect().top;
      const prevRowTop = row.getBoundingClientRect().top;
      if (!store.ui.expandedProtocols) store.ui.expandedProtocols = new Set();
      if (!store.ui.expandedRoundtableMsgs) store.ui.expandedRoundtableMsgs = new Set();
      const wasExpanded = store.ui.expandedProtocols.has(protoKey) || store.ui.expandedRoundtableMsgs.has(protoKey);
      const nextExpanded = isBottomCollapse ? false : (isPeekExpand ? true : !wasExpanded);
      if (nextExpanded) {
        store.ui.expandedProtocols.add(protoKey);
        if (row.classList.contains('is-roundtable-proto')) store.ui.expandedRoundtableMsgs.add(protoKey);
      } else {
        store.ui.expandedProtocols.delete(protoKey);
        store.ui.expandedRoundtableMsgs.delete(protoKey);
      }
      followBottom = false;
      renderMessages({ preserveScroll: false });
      const updatedRow = chatMessages.querySelector('.peer-proto-row[data-proto-key="' + protoKey + '"]');
      if (updatedRow) {
        if (isBottomCollapse && prevRowTop < boxTop) {
          const updatedTop = updatedRow.getBoundingClientRect().top;
          chatMessages.scrollTop = Math.max(0, chatMessages.scrollTop + Math.round(updatedTop - boxTop) - NAV_JUMP_TOP_OFFSET_PX);
        } else {
          const delta = Math.round(updatedRow.getBoundingClientRect().top - prevRowTop);
          chatMessages.scrollTop = Math.max(0, chatMessages.scrollTop + delta);
        }
      } else {
        chatMessages.scrollTop = prevScrollTop;
      }
      followBottom = isNearBottom();
      updateScrollFab(!followBottom);
    }
    return;
  }

  const protoPathPill = e.target.closest('.peer-proto-path-pill[data-copy-path]');
  if (protoPathPill) {
    const p = protoPathPill.getAttribute('data-copy-path') || '';
    if (p) copyText(p, '已复制路径', protoPathPill);
    return;
  }

  // .md-seq-* interactions are delegated globally on document (covers #chatMessages, #btwMessages, and workbench .md preview)
  if (e.target.closest('.md-seq-tab[data-seq-tab], .md-seq-copy-btn, .md-seq-expand-bar, .md-seq-fullscreen-btn')) {
    return;
  }

  const btn = e.target.closest('[data-act]');
  if (!btn) return;
  const act = btn.dataset.act;

  if (act === 'load-more') { loadOlderMessages(); return; }
  if (act === 'open-image') { openImageLightbox(btn.dataset.filePath); return; }
  if (act === 'copy-code') {
    const codeEl = btn.closest('.md-code-card')?.querySelector('pre code');
    if (codeEl) copyText(codeEl.textContent || '', '已复制代码', btn);
    return;
  }
  if (act === 'copy-table') {
    const card = btn.closest('.md-table-card');
    if (card) copyText(card.dataset.tableMd || '', '已复制 Markdown 表格', btn);
    return;
  }
  if (act === 'expand-table') {
    const card = btn.closest('.md-table-card');
    if (card) openTableLightbox(card, btn);
    return;
  }
  if (act === 'toggle-plan-steps') {
    store.ui.planStepsCollapsed = !store.ui.planStepsCollapsed;
    renderMessages({ preserveScroll: true });
    return;
  }
  if (act === 'toggle-thinking') {
    const k = btn.dataset.key;
    if (store.ui.expandedThinkings.has(k)) store.ui.expandedThinkings.delete(k);
    else store.ui.expandedThinkings.add(k);
    renderMessages({ preserveScroll: true });
    return;
  }
  if (act === 'copy-thinking') {
    const seq = Number(btn.dataset.seq);
    const it = store.active.items.find(x => x.seq === seq);
    if (it && it.thinking) copyText(it.thinking, '已复制思考过程', btn);
    return;
  }
  if (act === 'toggle-tool') {
    const k = btn.dataset.key;
    if (store.ui.expandedTools.has(k)) store.ui.expandedTools.delete(k);
    else store.ui.expandedTools.add(k);
    renderMessages({ preserveScroll: true });
    return;
  }
  if (act === 'expand-tool-out') {
    store.ui.expandedToolFullOutput.add(btn.dataset.key);
    renderMessages({ preserveScroll: true });
    return;
  }
  if (act === 'copy-tool-group') {
    const card = btn.closest('.tool-group-card');
    if (card) copyText(card.innerText || '', '已复制工具详情', btn);
    return;
  }
  if (act === 'copy-local-path') {
    const p = btn.dataset.localPath || '';
    if (p) copyText(p, '已复制本地路径');
    return;
  }
  if (act === 'jump-quote') {
    jumpToQuotedSeq(Number(btn.dataset.quoteSeq || '0'));
    return;
  }
  if (act === 'quote-msg') {
    startQuoteFromMessage(Number(btn.dataset.seq || '0'));
    return;
  }
  if (act === 'copy-msg') {
    const seq = Number(btn.dataset.seq);
    const it = store.active.items.find(x => x.seq === seq);
    if (it) {
      let toCopy = it.content || '';
      if (it.role === 'user') {
        const meta = parseUserMessageMeta(it.content || '');
        toCopy = meta.cleanText || (meta.isVoice ? '' : (it.content || ''));
      }
      copyText(toCopy, '已复制消息', btn);
    }
    return;
  }
  if (act === 'share-msg') {
    openShareForMessage(Number(btn.dataset.seq));
    return;
  }
  if (act === 'refill-msg') {
    if (store.active.rootConversationId) {
      showToast('只读子会话不支持重新填入');
      return;
    }
    if (store.active.boundPid <= 0) {
      showToast('请先恢复该历史对话后再重新填入');
      return;
    }
    const seq = Number(btn.dataset.seq);
    const it = store.active.items.find(x => x.seq === seq);
    if (it && it.content) {
      refillComposerFromSerializedMessage(it.content);
    }
    return;
  }
  if (act === 'retry-opt' || act === 'edit-opt' || act === 'drop-opt') {
    const id = btn.dataset.optId;
    const idx = store.active.optimistic.findIndex(x => x.localId === id);
    if (idx < 0) return;
    const op = store.active.optimistic[idx];
    if (act === 'retry-opt' && op.status === 'unconfirmed') {
      if (retryingOptIds.has(id)) return;
      if (store.active.boundPid <= 0 || store.active.rootConversationId) {
        showToast('当前会话不可发送消息');
        return;
      }
      const gen = activeSocketGen;
      const targetCid = store.active.conversationId || '';
      const targetPid = Number(store.active.boundPid || 0);
      retryingOptIds.add(id);
      op.verifying = true;
      renderMessages({ preserveScroll: !followBottom });
      (async () => {
        let verifyFailed = false;
        let sessionReset = false;
        try {
          if (targetCid || targetPid > 0) {
            const snap = await fetchChat({ conversationId: targetCid, pid: targetPid, limit: 25 });
            if (gen !== activeSocketGen) return;
            if (snap) {
              const mres = mergeChatFrame(store.active, { ...snap, type: 'snapshot' });
              sessionReset = !!(mres.cleared || mres.convSwitched);
            }
          }
        } catch {
          verifyFailed = true;
        } finally {
          retryingOptIds.delete(id);
        }
        if (gen !== activeSocketGen) return;
        const stillIdx = store.active.optimistic.findIndex(x => x.localId === id);
        if (verifyFailed) {
          if (stillIdx >= 0) store.active.optimistic[stillIdx].verifying = false;
          renderMessages({ preserveScroll: !followBottom });
          showToast('核验终端状态失败，请检查网络后重试');
          return;
        }
        if (stillIdx < 0) {
          renderMessages({ preserveScroll: !followBottom });
          showToast(sessionReset ? '会话已重置，未重复发送' : '检测到终端已收到该消息，已同步（未重复发送）');
          return;
        }
        const curOp = store.active.optimistic[stillIdx];
        curOp.verifying = false;
        if (store.active.boundPid <= 0 || store.active.rootConversationId) {
          renderMessages({ preserveScroll: !followBottom });
          showToast('终端已断开，无法重发');
          return;
        }
        store.active.optimistic.splice(stillIdx, 1);
        renderMessages();
        sendPromptNow(curOp.text, curOp.mode);
      })();
      return;
    }
    if (act === 'retry-opt' && (store.active.boundPid <= 0 || store.active.rootConversationId)) {
      showToast('当前会话不可发送消息');
      return;
    }
    store.active.optimistic.splice(idx, 1);
    if (store.active.optimistic.length === 0) {
      if (store.active.reconciledUserSeqs instanceof Set) store.active.reconciledUserSeqs.clear();
      cancelOptimisticReconcile();
    }
    renderMessages();
    if (act === 'retry-opt') {
      sendPromptNow(op.text, op.mode);
    } else if (act === 'edit-opt') {
      refillComposerFromSerializedMessage(op.text || '');
    }
  }
};

// Scroll listener (auto load older near top + FAB)
chatMessages.addEventListener('keydown', e => {
  if (e.isComposing || e.keyCode === 229) return;
  if (e.key !== 'Enter' && e.key !== ' ') return;
  const peek = e.target && e.target.closest ? e.target.closest('.peer-proto-rt-peek[data-proto-peek]') : null;
  if (!peek) return;
  e.preventDefault();
  peek.click();
});

chatMessages.addEventListener('scroll', () => {
  if (!isChatMessagesVisible()) return;
  hideSelectionQuoteFab();
  const inHistory = isInAroundSeqHistory();
  const near = isNearBottom();
  followBottom = inHistory ? false : near;
  updateScrollFab(inHistory || !near);
  if (chatMessages.scrollTop < 80 && store.active.hasMore && !store.active.loadingMore && store.active.items.length > 0) {
    loadOlderMessages();
  }
}, { passive: true });
btnScrollBottom.onclick = () => {
  if (isInAroundSeqHistory()) returnToLatestWindow();
  else scrollToBottom();
};

// Selection dual-action floating capsule (Quote + Share Selection) inside #chatMessages
function updateSelectionQuoteFab() {
  if (!selectionActionBar || !chatBodyEl) return;
  if (pureTermMode) {
    hideSelectionQuoteFab();
    return;
  }
  const a = store.active;
  const canQuote = a.boundPid > 0 && !a.rootConversationId;

  const sel = window.getSelection ? window.getSelection() : null;
  if (!sel || sel.isCollapsed || sel.rangeCount === 0) {
    hideSelectionQuoteFab();
    return;
  }
  const selectedText = sel.toString().trim();
  if (selectedText.length < 2) {
    hideSelectionQuoteFab();
    return;
  }
  const anchorEl = sel.anchorNode && (sel.anchorNode.nodeType === 1 ? sel.anchorNode : sel.anchorNode.parentElement);
  const focusEl = sel.focusNode && (sel.focusNode.nodeType === 1 ? sel.focusNode : sel.focusNode.parentElement);
  if (!anchorEl || !focusEl) {
    hideSelectionQuoteFab();
    return;
  }
  const rowA = anchorEl.closest('.msg-row[data-seq]');
  const rowB = focusEl.closest('.msg-row[data-seq]');
  if (!rowA || rowA !== rowB || !chatMessages.contains(rowA)) {
    hideSelectionQuoteFab();
    return;
  }
  if (
    rowA.classList.contains('system') ||
    rowA.dataset.toolGroupKey ||
    anchorEl.closest('.msg-footer-bar') ||
    focusEl.closest('.msg-footer-bar') ||
    (anchorEl.closest(SELECTION_NOISE_SELECTOR) && focusEl.closest(SELECTION_NOISE_SELECTOR))
  ) {
    hideSelectionQuoteFab();
    return;
  }
  const seq = Number(rowA.dataset.seq || '0');
  if (seq <= 0) {
    hideSelectionQuoteFab();
    return;
  }
  const range = sel.getRangeAt(0);
  const rect = range.getBoundingClientRect();
  if (!rect || (rect.width === 0 && rect.height === 0)) {
    hideSelectionQuoteFab();
    return;
  }

  if (btnSelectionQuote) btnSelectionQuote.classList.toggle('hidden', !canQuote);
  if (selectionActionSep) selectionActionSep.classList.toggle('hidden', !canQuote);

  // Reveal offscreen-measured bar before computing horizontal clamp so offsetWidth reflects actual single/dual layout.
  selectionActionBar.classList.remove('hidden');
  const bodyRect = chatBodyEl.getBoundingClientRect();
  const barW = selectionActionBar.offsetWidth || (canQuote ? 176 : 108);
  const barH = selectionActionBar.offsetHeight || 34;
  const halfW = Math.ceil(barW / 2) + 8;
  const rawLeft = rect.left + rect.width / 2 - bodyRect.left;
  const minLeft = Math.min(halfW, bodyRect.width / 2);
  const maxLeft = Math.max(minLeft, bodyRect.width - halfW);
  const clampedLeft = Math.max(minLeft, Math.min(maxLeft, rawLeft));

  const gap = 8;
  const isTouchNarrow = window.innerWidth < 768
    || (typeof window.matchMedia === 'function' && window.matchMedia('(pointer: coarse)').matches);
  const topThreshold = barH + gap + (isTouchNarrow ? 52 : 6);
  const spaceAboveBody = rect.top - bodyRect.top;
  const spaceBelowBody = bodyRect.bottom - rect.bottom;
  const viewportTopTight = rect.top < (isTouchNarrow ? 104 : 56);
  const placeBelow = (spaceAboveBody < topThreshold || viewportTopTight)
    && (spaceBelowBody >= barH + gap || spaceBelowBody > spaceAboveBody);

  let clampedTop;
  if (placeBelow) {
    const rawBottomTop = rect.bottom - bodyRect.top + gap;
    const maxTop = Math.max(8, bodyRect.height - barH - 8);
    clampedTop = Math.max(8, Math.min(maxTop, rawBottomTop));
  } else {
    const rawTop = rect.top - bodyRect.top - gap;
    clampedTop = Math.max(barH + 6, Math.min(bodyRect.height - 12, rawTop));
  }

  selectionQuoteDraft = {
    seq,
    text: selectedText,
    rowEl: rowA,
    range: typeof range.cloneRange === 'function' ? range.cloneRange() : range
  };
  selectionActionBar.classList.toggle('below', placeBelow);
  selectionActionBar.style.left = Math.round(clampedLeft) + 'px';
  selectionActionBar.style.top = Math.round(clampedTop) + 'px';
}

let selectionQuoteTimer = null;
let selectionBarTouchGuardUntil = 0;

document.addEventListener('mouseup', e => {
  if (e && selectionActionBar && e.target && selectionActionBar.contains(e.target)) return;
  requestAnimationFrame(updateSelectionQuoteFab);
});
document.addEventListener('selectionchange', () => {
  if (selectionQuoteTimer) {
    clearTimeout(selectionQuoteTimer);
    selectionQuoteTimer = null;
  }
  const sel = window.getSelection ? window.getSelection() : null;
  if (!sel || sel.isCollapsed || sel.toString().trim().length < 2) {
    if (Date.now() < selectionBarTouchGuardUntil) return;
    if (selectionQuoteDraft) hideSelectionQuoteFab();
    return;
  }
  if (pureTermMode) return;
  selectionQuoteTimer = setTimeout(() => {
    selectionQuoteTimer = null;
    updateSelectionQuoteFab();
  }, 200);
});
if (selectionActionBar) {
  const armSelectionBarTouchGuard = () => {
    selectionBarTouchGuardUntil = Date.now() + 320;
  };
  selectionActionBar.addEventListener('mousedown', e => {
    armSelectionBarTouchGuard();
    e.preventDefault();
  });
  selectionActionBar.addEventListener('pointerdown', armSelectionBarTouchGuard, { passive: true });
  selectionActionBar.addEventListener('touchstart', armSelectionBarTouchGuard, { passive: true });
}
if (btnSelectionQuote) {
  btnSelectionQuote.onclick = () => {
    const draft = selectionQuoteDraft;
    if (!draft) return;
    const a = store.active;
    if (a.boundPid <= 0 || a.rootConversationId) return;
    startQuoteFromMessage(draft.seq, draft.text, true);
    try {
      const sel = window.getSelection ? window.getSelection() : null;
      if (sel) sel.removeAllRanges();
    } catch {}
    hideSelectionQuoteFab();
  };
}
if (btnSelectionShare) {
  btnSelectionShare.onclick = () => {
    const draft = selectionQuoteDraft;
    if (!draft) return;
    let activeRange = draft.range;
    try {
      const sel = window.getSelection ? window.getSelection() : null;
      if (sel && !sel.isCollapsed && sel.rangeCount > 0) {
        const liveRange = sel.getRangeAt(0);
        if (!draft.rowEl || draft.rowEl.contains(liveRange.commonAncestorContainer)) {
          activeRange = liveRange;
        }
      }
    } catch {}
    const selectedMd = extractSelectionMarkdown(activeRange, draft.rowEl);
    try {
      const sel = window.getSelection ? window.getSelection() : null;
      if (sel) sel.removeAllRanges();
    } catch {}
    hideSelectionQuoteFab();
    openShareForSelection(draft.seq, selectedMd);
  };
}
if (quotePreviewBar) {
  quotePreviewBar.onclick = e => {
    const clearBtn = e.target.closest('[data-act="clear-quote"]');
    if (clearBtn) {
      clearActivePendingQuote();
      composerInput.focus();
      return;
    }
    const jumpBtn = e.target.closest('[data-act="jump-pending-quote"]');
    if (jumpBtn) {
      const q = getActivePendingQuote();
      if (q && q.seq > 0) jumpToQuotedSeq(q.seq);
    }
  };
}

// Pending Question events
questionSlot.onclick = async e => {
  const btn = e.target.closest('[data-q-act]');
  if (!btn) return;
  const act = btn.dataset.qAct;
  const pq = store.active.pendingQuestion;
  if (!pq) return;

  if (act === 'skip') {
    try {
      await sendChat({ pid: store.active.boundPid, conversationId: store.active.conversationId, control: 'esc' });
      showToast('已跳过问答 (Esc)');
    } catch (err) { showToast('操作失败：' + err.message); }
    return;
  }
  const qid = btn.dataset.qid;
  const drafts = store.ui.questionDrafts.get(qid);
  if (!drafts) return;

  if (act === 'toggle-opt') {
    const qi = Number(btn.dataset.qi);
    const oi = Number(btn.dataset.oi);
    const multi = !!pq.questions[qi].is_multi_select;
    const d = drafts[qi];
    if (multi) {
      if (d.selected.has(oi)) d.selected.delete(oi);
      else d.selected.add(oi);
    } else {
      d.selected.clear();
      d.selected.add(oi);
      d.useOther = false;
    }
    rerenderQuestionCardForce();
    return;
  }
  if (act === 'toggle-other') {
    const qi = Number(btn.dataset.qi);
    const multi = !!pq.questions[qi].is_multi_select;
    const d = drafts[qi];
    if (!multi) d.selected.clear();
    d.useOther = !d.useOther;
    rerenderQuestionCardForce();
    return;
  }
  if (act === 'submit') {
    btn.disabled = true;
    const answers = drafts.map(d => ({
      selected_indices: Array.from(d.selected).sort((a, b) => a - b),
      use_other: !!d.useOther,
      other_text: d.otherText || ''
    }));
    try {
      await submitAnswer({ pid: store.active.boundPid, conversationId: store.active.conversationId, answers });
      store.ui.questionDrafts.delete(qid);
      showToast('已提交回答');
    } catch (err) {
      btn.disabled = false;
      showToast('提交失败：' + err.message);
    }
  }
};
questionSlot.oninput = e => {
  const ta = e.target.closest('[data-q-other]');
  if (!ta) return;
  const drafts = store.ui.questionDrafts.get(ta.dataset.qOther);
  const qi = Number(ta.dataset.qi);
  if (drafts && drafts[qi]) {
    drafts[qi].otherText = ta.value;
    const submitBtn = questionSlot.querySelector('[data-q-act="submit"]');
    if (submitBtn) {
      const valid = drafts.every(d => d.selected.size > 0 || (d.useOther && d.otherText.trim().length > 0));
      submitBtn.disabled = !valid;
    }
  }
};

// Pending Auth Prompt events (all 4 kinds)
authPromptSlot.onclick = async e => {
  const btn = e.target.closest('[data-auth-act]');
  if (!btn || btn.disabled) return;
  const card = btn.closest('.auth-card');
  if (!card) return;
  const promptId = card.dataset.authId;
  const wtPid = Number(card.dataset.authPid || store.active.boundPid);
  const act = btn.dataset.authAct;

  if (act === 'toggle-pwd') {
    const inp = btn.previousElementSibling;
    if (inp) {
      const show = inp.type === 'password';
      inp.type = show ? 'text' : 'password';
      btn.textContent = show ? '隐藏' : '显示';
    }
    return;
  }
  if (act === 'copy-code') {
    copyText(btn.dataset.code || '', '已复制设备码', btn);
    return;
  }

  if (card.dataset.inflight === '1') return;
  const setAuthCardBusy = busy => {
    card.dataset.inflight = busy ? '1' : '0';
    card.querySelectorAll('[data-auth-act]').forEach(el => {
      const a = el.dataset.authAct;
      if (a === 'toggle-pwd' || a === 'copy-code') return;
      el.disabled = busy;
    });
  };

  if (act === 'cancel' || act === 'cancel-ctrlc') {
    setAuthCardBusy(true);
    try {
      await authCancel({ promptId, wtPid, sendCtrlC: act === 'cancel-ctrlc' });
      store.active.pendingAuthPrompt = null;
      renderPendingCards();
      showToast('已取消该认证提示');
    } catch (err) {
      showToast('取消失败：' + err.message);
    } finally {
      if (card.isConnected) setAuthCardBusy(false);
    }
    return;
  }
  if (act === 'tui-choice') {
    setAuthCardBusy(true);
    try {
      await authSubmit({
        promptId,
        wtPid,
        manualMode: false,
        confirmEchoOn: true,
        values: { option_key: btn.dataset.choice }
      });
      store.active.pendingAuthPrompt = null;
      renderPendingCards();
      showToast('已发送确认选择');
    } catch (err) {
      showToast('操作失败：' + err.message);
    } finally {
      if (card.isConnected) setAuthCardBusy(false);
    }
    return;
  }
  if (act === 'oauth-submit') {
    const inp = card.querySelector('#oauthCallbackInput');
    const errEl = card.querySelector('.auth-inline-error');
    const cbUrl = inp ? inp.value.trim() : '';
    if (!cbUrl) {
      if (errEl) {
        errEl.textContent = '请先粘贴授权完成后的回调地址';
        errEl.classList.remove('hidden');
      }
      if (inp) {
        inp.classList.add('input-invalid');
        inp.focus();
      }
      return;
    }
    if (errEl) { errEl.textContent = ''; errEl.classList.add('hidden'); }
    if (inp) inp.classList.remove('input-invalid');
    setAuthCardBusy(true);
    try {
      const resp = await authOAuthCallback({ promptId, wtPid, callbackUrl: cbUrl });
      store.active.pendingAuthPrompt = null;
      renderPendingCards();
      showToast((resp && resp.message) || 'OAuth 回调已转发');
    } catch (err) {
      showToast('转发失败：' + err.message);
    } finally {
      if (card.isConnected) setAuthCardBusy(false);
    }
    return;
  }
  if (act === 'submit-secret') {
    const inputs = Array.from(card.querySelectorAll('.auth-field-input'));
    const errEl = card.querySelector('.auth-inline-error');
    const values = {};
    let firstMissing = null;
    let firstMissingLabel = '';
    let hasRequiredFlag = false;
    let nonEmptyCount = 0;
    for (const inp of inputs) {
      inp.classList.remove('input-invalid');
      const val = inp.value;
      values[inp.dataset.fieldKey] = val;
      if (val.trim()) nonEmptyCount++;
      if (inp.dataset.required === '1') {
        hasRequiredFlag = true;
        if (!val.trim() && !firstMissing) {
          firstMissing = inp;
          firstMissingLabel = inp.dataset.fieldLabel || inp.dataset.fieldKey || '凭据';
        }
      }
    }
    if (!firstMissing && !hasRequiredFlag && inputs.length > 0 && nonEmptyCount === 0) {
      firstMissing = inputs[0];
      firstMissingLabel = inputs[0].dataset.fieldLabel || inputs[0].dataset.fieldKey || '凭据';
    }
    if (firstMissing) {
      firstMissing.classList.add('input-invalid');
      firstMissing.focus();
      if (errEl) {
        errEl.textContent = '请填写必填项：' + firstMissingLabel;
        errEl.classList.remove('hidden');
      }
      return;
    }
    if (errEl) {
      errEl.textContent = '';
      errEl.classList.add('hidden');
    }
    let confirmEchoOn = false;
    if (btn.dataset.echoWarn === '1') {
      const ok = await openConfirmDialog({
        title: '终端回显安全提醒',
        message: '当前终端未确认关闭回显，提交的内容可能会短暂显示在电脑终端屏幕上。\n\n确认继续提交吗？',
        confirmText: '仍要提交',
        danger: true
      });
      if (!ok) return;
      confirmEchoOn = true;
    }
    setAuthCardBusy(true);
    const doSubmit = async confirmFlag => {
      await authSubmit({ promptId, wtPid, manualMode: false, confirmEchoOn: confirmFlag, values });
      store.active.pendingAuthPrompt = null;
      renderPendingCards();
      showToast('凭据已通过安全通道提交');
    };
    try {
      await doSubmit(confirmEchoOn);
    } catch (err) {
      if (err.status === 409 && err.code === 'echo_confirm_required') {
        const ok = await openConfirmDialog({
          title: '终端回显安全提醒',
          message: '服务端检测到终端回显可能开启，确认仍要安全提交吗？',
          confirmText: '确认提交',
          danger: true
        });
        if (ok) {
          try { await doSubmit(true); } catch (e2) { showToast('提交失败：' + e2.message); }
        }
      } else {
        showToast('提交失败：' + err.message);
      }
    } finally {
      if (card.isConnected) setAuthCardBusy(false);
    }
  }
};

authPromptSlot.addEventListener('input', e => {
  const inp = e.target;
  if (!inp || (!inp.classList.contains('auth-field-input') && inp.id !== 'oauthCallbackInput')) return;
  inp.classList.remove('input-invalid');
  const card = inp.closest('.auth-card');
  const errEl = card && card.querySelector('.auth-inline-error');
  if (errEl) {
    errEl.textContent = '';
    errEl.classList.add('hidden');
  }
});

// Queue Tray events (with inflight lock against duplicate clicks)
let queueActionInFlight = false;

function setQueueTrayBusy(busy) {
  queueTray.querySelectorAll('[data-qtray-act]').forEach(b => {
    if (b.dataset.qtrayAct !== 'toggle') b.disabled = !!busy;
  });
}

async function steerQueuedPrompt(qid) {
  if (!qid || queueActionInFlight) return;
  const a = store.active;
  queueActionInFlight = true;
  setQueueTrayBusy(true);
  try {
    const resp = await queueUpdate({ pid: a.boundPid, conversationId: a.conversationId, id: qid, steerNow: true });
    if (resp && Array.isArray(resp.queued_prompts)) a.queuedPrompts = resp.queued_prompts;
    renderQueueTray();
    showToast('已立即引导发送');
  } catch (err) {
    showToast('引导发送失败：' + err.message);
  } finally {
    queueActionInFlight = false;
    setQueueTrayBusy(false);
  }
}

queueTray.onclick = async e => {
  const btn = e.target.closest('[data-qtray-act]');
  if (!btn || btn.disabled) return;
  if (btn.classList.contains('queue-head') && e.target.closest('button, a, input, .queue-head-btns')) return;
  const act = btn.dataset.qtrayAct;
  const qid = btn.dataset.qid || '';
  const a = store.active;
  if (act === 'toggle') {
    store.ui.queueCollapsed = !store.ui.queueCollapsed;
    renderQueueTray();
    return;
  }
  if (queueActionInFlight) return;
  if (act === 'clear') {
    const ok = await openConfirmDialog({
      title: '清空待发送队列',
      message: '确认清空全部待发送队列吗？',
      confirmText: '清空队列',
      danger: true
    });
    if (!ok || queueActionInFlight) return;
    queueActionInFlight = true;
    setQueueTrayBusy(true);
    try {
      const resp = await queueDelete({ pid: a.boundPid, conversationId: a.conversationId, clearAll: true });
      a.queuedPrompts = (resp && resp.queued_prompts) || [];
      renderQueueTray();
      showToast('已清空队列');
    } catch (err) {
      showToast('清空失败：' + err.message);
    } finally {
      queueActionInFlight = false;
      setQueueTrayBusy(false);
    }
    return;
  }
  if (act === 'steer') {
    await steerQueuedPrompt(qid);
    return;
  }
  if (act === 'edit' || act === 'del') {
    const item = (a.queuedPrompts || []).find(x => x.id === qid);
    queueActionInFlight = true;
    setQueueTrayBusy(true);
    try {
      const resp = await queueDelete({ pid: a.boundPid, conversationId: a.conversationId, id: qid });
      if (resp && Array.isArray(resp.queued_prompts)) a.queuedPrompts = resp.queued_prompts;
      renderQueueTray();
      if (act === 'edit' && item) {
        refillComposerFromSerializedMessage(item.text || '');
      }
    } catch (err) {
      showToast('操作失败：' + err.message);
    } finally {
      queueActionInFlight = false;
      setQueueTrayBusy(false);
    }
  }
};

// Suggest Tray events
suggestTray.onclick = e => {
  const fedBackBtn = e.target.closest('[data-sug-fed-back]');
  if (fedBackBtn) {
    const val = composerInput.value;
    const before = val.slice(0, suggestState.tokenEnd);
    const slashPos = before.lastIndexOf('/');
    if (slashPos >= suggestState.tokenStart) {
      composerInput.value = val.slice(0, slashPos) + val.slice(suggestState.tokenEnd);
      composerInput.setSelectionRange(slashPos, slashPos);
      updateSuggestFromInput();
      composerInput.focus();
    }
    return;
  }
  const fedRefreshBtn = e.target.closest('[data-sug-fed-refresh]');
  if (fedRefreshBtn) {
    const h = matchPairedCrossHost(fedRefreshBtn.dataset.sugFedRefresh, store.fed.hosts);
    if (h) populateFedStage2Suggest(h, '', true);
    composerInput.focus();
    return;
  }
  const tabBtn = e.target.closest('[data-sug-tab]');
  if (tabBtn) {
    suggestState.atTab = tabBtn.dataset.sugTab;
    updateSuggestFromInput();
    composerInput.focus();
    return;
  }
  const itemBtn = e.target.closest('[data-sug-idx]');
  if (itemBtn && !itemBtn.disabled) {
    applySuggestItem(Number(itemBtn.dataset.sugIdx));
  }
};

// Resume buttons
btnResumeNow.onclick = async () => {
  const cid = store.active.conversationId;
  if (!cid || resumeNowSubmitting) return;
  const prov = normalizeResumeProvider(store.active.provider, cid);
  const isAStudio = isAStudioItem({ provider: store.active.provider, conversation_id: cid });
  const fb = isAStudio ? { command: '', args: '' } : findCompatibleFallbackLaunch(prov);
  resumeNowSubmitting = true;
  renderResumeBar();
  try {
    const resp = await resumeChat({
      conversationId: cid,
      cwd: '',
      command: '',
      args: '',
      fallbackCommand: fb.command,
      fallbackArgs: fb.args
    });
    handleResumeResponseFeedback(resp, { fallbackCid: cid });
    await refreshConversationsList(false);
    const nextCid = (resp && resp.conversation_id) || cid;
    await openConversation({ conversationId: nextCid, pid: (resp && resp.wt_pid) || 0 });
  } catch (e) {
    showToast('恢复失败：' + e.message);
  } finally {
    resumeNowSubmitting = false;
    if (!barResume.classList.contains('hidden')) {
      renderResumeBar();
    } else {
      btnResumeNow.disabled = false;
      btnResumeCustom.disabled = false;
    }
  }
};
btnResumeCustom.onclick = () => {
  const cid = store.active.conversationId;
  if (!cid || resumeNowSubmitting) return;
  if (isAStudioItem({ provider: store.active.provider, conversation_id: cid })) return;
  openLaunchModal({ isResume: true, conversationId: cid });
};

// Composer events
composerInput.addEventListener('input', () => {
  autoGrowComposer();
  if (!composerInput.value.trim() && !(voiceDictationCtrl && voiceDictationCtrl.isActive())) {
    const voiceKey = getActiveVoiceSessionKey();
    if (voiceKey && (voiceUndoBusy || voiceUndoManager.getState(voiceKey))) {
      dismissVoiceUndoState(voiceKey);
    }
  }
  updateComposerButtons();
  scheduleDraftSync();
  updateSuggestFromInput();
  updateRoundtableMentionHint();
});

composerInput.addEventListener('keydown', e => {
  if (e.isComposing || e.keyCode === 229) return;
  if (suggestState.open && suggestState.items.length > 0) {
    const stepEnabledSuggest = delta => {
      const len = suggestState.items.length;
      for (let i = 1; i <= len; i++) {
        const cand = (suggestState.activeIndex + delta * i + len * 2) % len;
        if (suggestState.items[cand] && !suggestState.items[cand].disabled) {
          suggestState.activeIndex = cand;
          return;
        }
      }
    };
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      stepEnabledSuggest(1);
      renderSuggest();
      return;
    }
    if (e.key === 'ArrowUp') {
      e.preventDefault();
      stepEnabledSuggest(-1);
      renderSuggest();
      return;
    }
    if (e.key === 'Tab' || (e.key === 'Enter' && !e.shiftKey && !e.ctrlKey && !e.metaKey)) {
      e.preventDefault();
      applySuggestItem(suggestState.activeIndex);
      return;
    }
    if (e.key === 'Escape') {
      e.preventDefault();
      closeSuggest();
      return;
    }
  } else if (e.key === 'Escape' && voiceDictationCtrl.isActive()) {
    e.preventDefault();
    voiceDictationCtrl.cancel();
    composerInput.focus();
    return;
  } else if (e.key === 'Escape' && voicePolishState.open) {
    e.preventDefault();
    closeVoicePolishPreview({ restoreFocus: true });
    return;
  } else if (e.key === 'Escape' && getActivePendingQuote()) {
    e.preventDefault();
    clearActivePendingQuote();
    return;
  }

  if (e.key === 'Enter') {
    const wantSend = store.prefs.sendMode === 'ctrl_enter'
      ? (e.ctrlKey || e.metaKey)
      : (!e.shiftKey && !e.ctrlKey && !e.metaKey && !e.altKey);
    if (wantSend) {
      e.preventDefault();
      handlePrimaryAction();
    }
  }
});

composerInput.addEventListener('paste', e => {
  const cd = e.clipboardData;
  if (!cd) return;
  const plainText = cd.getData('text/plain') || '';
  const items = Array.from(cd.items || []);
  const fileItems = items.filter(it => it.kind === 'file');
  const imgFiles = [];
  for (const it of fileItems) {
    if (/^image\//i.test(it.type)) {
      const f = it.getAsFile();
      if (f) imgFiles.push(f);
    }
  }

  // Never intercept ordinary plain text paste.
  if (plainText !== '' && fileItems.length === 0) {
    return;
  }

  if (canUseLocalPaths() && (fileItems.length > 0 || !plainText)) {
    e.preventDefault();
    const reqOpenSeq = openSessionSeq;
    readClipboardLocalPaths().then(resp => {
      if (!isActiveComposerSession(reqOpenSeq)) return;
      const paths = (resp && Array.isArray(resp.paths)) ? resp.paths : [];
      if (paths.length > 0) {
        const added = addLocalPathEntries(paths);
        if (added > 0) {
          showToast('已直引 ' + added + ' 个本机路径（零上传）');
        } else {
          showToast('剪贴板路径已在待发送列表中');
        }
        return;
      }
      if (imgFiles.length > 0) {
        addImageFiles(imgFiles);
      } else if (fileItems.length > 0) {
        showToast('未能读取剪贴板中的本机文件路径（已跳过上传），请点击「+」选择文件或目录。');
      }
    }).catch(() => {
      if (!isActiveComposerSession(reqOpenSeq)) return;
      if (imgFiles.length > 0) {
        addImageFiles(imgFiles);
      } else if (fileItems.length > 0) {
        showToast('未能读取剪贴板中的本机文件路径（已跳过上传），请点击「+」选择文件或目录。');
      }
    });
    return;
  }

  if (imgFiles.length > 0) {
    e.preventDefault();
    addImageFiles(imgFiles);
  }
});

// Drag & drop onto composer card (zero-upload path resolution on local desktop; image upload remotely)
composerCard.addEventListener('dragover', e => {
  const types = Array.from((e.dataTransfer && e.dataTransfer.types) || []);
  const hasRelevant = types.includes('Files') || (canUseLocalPaths() && (types.includes('text/uri-list') || types.includes('text/plain')));
  if (hasRelevant) {
    e.preventDefault();
    composerCard.classList.add('drag-over');
  }
});
composerCard.addEventListener('dragleave', () => composerCard.classList.remove('drag-over'));
composerCard.addEventListener('drop', e => {
  composerCard.classList.remove('drag-over');
  const dt = e.dataTransfer;
  if (!dt) return;
  const hasFiles = !!(dt.files && dt.files.length > 0);
  if (!canUseLocalPaths()) {
    if (hasFiles) {
      e.preventDefault();
      addImageFiles(dt.files);
    }
    return;
  }

  const uriList = dt.getData('text/uri-list') || '';
  const plain = dt.getData('text/plain') || '';
  const candidates = extractDropLocalPathCandidates(uriList, plain);
  if (candidates.length > 0) {
    e.preventDefault();
    const reqOpenSeq = openSessionSeq;
    statLocalPaths(candidates).then(resp => {
      if (!isActiveComposerSession(reqOpenSeq)) return;
      const valid = (resp && Array.isArray(resp.paths)) ? resp.paths : [];
      if (valid.length > 0) {
        const added = addLocalPathEntries(valid);
        if (added > 0) {
          showToast('已直引 ' + added + ' 个本机路径（零上传）');
        } else {
          showToast('拖入的路径已在待发送列表中');
        }
      } else if (hasFiles) {
        showToast('浏览器安全限制无法读取拖拽的本机路径（已跳过上传）。请在资源管理器 Ctrl+C 后直接 Ctrl+V 粘贴路径，或点击「+」选择文件/目录。', 4200);
      } else if (plain) {
        insertPlainTextIntoComposer(plain);
      }
    }).catch(() => {
      if (!isActiveComposerSession(reqOpenSeq)) return;
      if (hasFiles) {
        showToast('浏览器安全限制无法读取拖拽的本机路径（已跳过上传）。请在资源管理器 Ctrl+C 后直接 Ctrl+V 粘贴路径，或点击「+」选择文件/目录。', 4200);
      } else if (plain) {
        insertPlainTextIntoComposer(plain);
      }
    });
    return;
  }

  if (hasFiles) {
    e.preventDefault();
    showToast('浏览器安全限制无法读取拖拽的本机路径（已跳过上传）。请在资源管理器 Ctrl+C 后直接 Ctrl+V 粘贴路径，或点击「+」选择文件/目录。', 4200);
  }
});

attachStrip.onclick = e => {
  const rmImg = e.target.closest('[data-remove-img]');
  if (rmImg) {
    if (store.ui.uploadingImages) return;
    const idx = store.ui.pendingImages.findIndex(x => x.id === rmImg.dataset.removeImg);
    if (idx >= 0) {
      if (lightboxState.open && lightboxState.items.some(x => x.id === rmImg.dataset.removeImg)) {
        closeLightbox();
      }
      try { URL.revokeObjectURL(store.ui.pendingImages[idx].objectUrl); } catch {}
      store.ui.pendingImages.splice(idx, 1);
      renderAttachStrip();
      updateComposerButtons();
      renderSidebar();
    }
    return;
  }
  const rmPath = e.target.closest('[data-remove-local-path]');
  if (rmPath) {
    if (store.ui.uploadingImages) return;
    const idx = store.ui.pendingLocalPaths.findIndex(x => x.id === rmPath.dataset.removeLocalPath);
    if (idx >= 0) {
      store.ui.pendingLocalPaths.splice(idx, 1);
      renderAttachStrip();
      updateComposerButtons();
      renderSidebar();
    }
    return;
  }
  const prevImg = e.target.closest('[data-preview-img]');
  if (prevImg) {
    openPendingImageLightbox(prevImg.dataset.previewImg);
    return;
  }
  const prevLocal = e.target.closest('[data-preview-local-img]');
  if (prevLocal) {
    const p = prevLocal.dataset.previewLocalImg;
    const localImgs = store.ui.pendingLocalPaths
      .filter(lp => !lp.is_dir && isImageFilePath(lp.path))
      .map(lp => lp.path);
    openImageLightbox(p, localImgs.length ? localImgs : [p]);
  }
};

attachStrip.onkeydown = e => {
  if (e.key !== 'Enter' && e.key !== ' ') return;
  if (e.target.closest('button')) return;
  const prevImg = e.target.closest('[data-preview-img]');
  if (prevImg) {
    e.preventDefault();
    openPendingImageLightbox(prevImg.dataset.previewImg);
    return;
  }
  const prevLocal = e.target.closest('[data-preview-local-img]');
  if (prevLocal) {
    e.preventDefault();
    const p = prevLocal.dataset.previewLocalImg;
    const localImgs = store.ui.pendingLocalPaths
      .filter(lp => !lp.is_dir && isImageFilePath(lp.path))
      .map(lp => lp.path);
    openImageLightbox(p, localImgs.length ? localImgs : [p]);
  }
};

if (btnLocalAdd) {
  btnLocalAdd.onclick = () => {
    const localItemsHtml = remoteWebState.active
      ? '<button type="button" class="popover-item is-restricted-disabled" disabled title="' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '">'
          + '<span class="pop-item-label">' + UI_SVG_FILE + '<span>选择本机文件（直引路径）</span></span><span class="popover-sub-hint">' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '</span></button>'
        + '<button type="button" class="popover-item is-restricted-disabled" disabled title="' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '">'
          + '<span class="pop-item-label">' + UI_SVG_FOLDER + '<span>选择本机目录（直引路径）</span></span><span class="popover-sub-hint">' + escapeHtml(REMOTE_WEB_RESTRICTED_HINT) + '</span></button>'
      : '<button type="button" class="popover-item" data-pop="local-pick-files"><span class="pop-item-label">' + UI_SVG_FILE + '<span>选择本机文件（直引路径）</span></span></button>'
        + '<button type="button" class="popover-item" data-pop="local-pick-folder"><span class="pop-item-label">' + UI_SVG_FOLDER + '<span>选择本机目录（直引路径）</span></span></button>';
    openPopover(
      btnLocalAdd,
      localItemsHtml
        + '<div class="popover-sep"></div>'
        + '<button type="button" class="popover-item" data-pop="local-upload-image"><span class="pop-item-label">' + UI_SVG_IMAGE + '<span>上传图片附件</span></span></button>',
      { align: 'left', preferAbove: true }
    );
  };
}
btnPickImage.onclick = () => imageFileInput.click();
imageFileInput.onchange = () => {
  if (imageFileInput.files && imageFileInput.files.length) {
    addImageFiles(imageFileInput.files);
    imageFileInput.value = '';
  }
};
btnInsertAt.onclick = () => {
  const pos = composerInput.selectionStart || composerInput.value.length;
  const before = composerInput.value.slice(0, pos);
  const pad = before && !/\s$/.test(before) ? ' @' : '@';
  composerInput.value = before + pad + composerInput.value.slice(pos);
  const nextPos = pos + pad.length;
  composerInput.focus();
  composerInput.setSelectionRange(nextPos, nextPos);
  suggestState.atTab = 'session';
  autoGrowComposer();
  updateSuggestFromInput();
};
if (composerRunModeBar) {
  composerRunModeBar.onclick = e => {
    const opt = e.target.closest('[data-run-send-mode]');
    if (!opt) return;
    const nextMode = opt.dataset.runSendMode === 'steer' ? 'steer' : 'queue';
    if (composerRunSendMode !== nextMode) {
      composerRunSendMode = nextMode;
      updateComposerButtons();
    }
    if (composerInput) composerInput.focus();
  };
}
btnSendAction.onclick = () => handlePrimaryAction('');

// In-chat search events
chatSearchInput.addEventListener('compositionstart', () => { inChatSearchComposing = true; });
chatSearchInput.addEventListener('compositionend', () => {
  inChatSearchComposing = false;
  scheduleInChatSearch();
});
chatSearchInput.oninput = () => {
  if (inChatSearchComposing) return;
  scheduleInChatSearch();
};
chatSearchInput.onkeydown = e => {
  if (e.isComposing || e.keyCode === 229 || inChatSearchComposing) return;
  if (e.key === 'Enter') { e.preventDefault(); runInChatSearch(e.shiftKey ? -1 : 1); }
  else if (e.key === 'Escape') { e.preventDefault(); closeInChatSearch(); }
};
btnSearchPrev.onclick = () => runInChatSearch(-1);
btnSearchNext.onclick = () => runInChatSearch(1);
btnSearchClose.onclick = () => closeInChatSearch();

// Keyboard shortcuts (strictly isolated: NEVER hijack Ctrl+K/B/F/J when focus is inside xterm!)
window.addEventListener('keydown', e => {
  if (e.isComposing || e.keyCode === 229) return;
  if (remoteWebState.expired401) {
    const goBtn = $('btnRemoteBackToLogin');
    if (e.key === 'Tab') {
      e.preventDefault();
      if (goBtn) goBtn.focus();
      return;
    }
    if (e.key === 'Escape' || e.ctrlKey || e.metaKey || e.altKey) {
      e.preventDefault();
      e.stopPropagation();
      if (goBtn && remoteExpiredRoot && !remoteExpiredRoot.contains(document.activeElement)) {
        goBtn.focus();
      }
      return;
    }
    return;
  }
  if (remoteWebState.logoutInFlight) {
    if (e.key === 'Escape' || e.key === 'Tab' || e.ctrlKey || e.metaKey || e.altKey) {
      e.preventDefault();
      e.stopPropagation();
    }
    return;
  }
  if (lightboxState.open) {
    if (e.key === 'Escape') { e.preventDefault(); closeLightbox(); return; }
    if (e.key === 'Tab' && !lightboxRoot.contains(document.activeElement)) {
      e.preventDefault();
      const focusables = getFocusableElements(lightboxRoot);
      if (focusables.length) (e.shiftKey ? focusables[focusables.length - 1] : focusables[0]).focus();
      else lightboxRoot.focus();
      return;
    }
    if (lightboxState.kind === 'table') return;
    if (lightboxState.kind === 'sequence' && lightboxState.seqView === 'source') return;
    if (e.key === 'ArrowLeft' && lightboxState.kind !== 'sequence') { e.preventDefault(); stepLightbox(-1); return; }
    if (e.key === 'ArrowRight' && lightboxState.kind !== 'sequence') { e.preventDefault(); stepLightbox(1); return; }
    if (e.key === '+' || e.key === '=') { e.preventDefault(); zoomLightboxBy(1.18); return; }
    if (e.key === '-' || e.key === '_') { e.preventDefault(); zoomLightboxBy(1 / 1.18); return; }
    if (e.key === '0') { e.preventDefault(); resetLightboxTransform(); return; }
    if (e.key === '1') { e.preventDefault(); toggleLightboxActualSize(); return; }
    return;
  }
  if (e.key === 'Escape') {
    if (!lightboxRoot.classList.contains('hidden')) { e.preventDefault(); closeLightbox(); return; }
    if (confirmRoot && !confirmRoot.classList.contains('hidden')) { e.preventDefault(); closeConfirmDialog(false); return; }
    if (!modalRoot.classList.contains('hidden')) {
      e.preventDefault();
      closeModal();
      if (popoverRoot && !popoverRoot.classList.contains('hidden')) closePopover();
      return;
    }
    if (!popoverRoot.classList.contains('hidden')) { e.preventDefault(); closePopover({ restoreFocus: true }); return; }
    if (isBtwDrawerOpen()) { closeBtwDrawer(); return; }
    if (store.ui.inChatSearchOpen) { closeInChatSearch(); return; }
    if (voiceDictationCtrl.isActive()) { voiceDictationCtrl.cancel(); composerInput.focus(); return; }
    if (voicePolishState.open) { closeVoicePolishPreview({ restoreFocus: true }); return; }
    if (!suggestState.open && getActivePendingQuote()) { clearActivePendingQuote(); return; }
    if (workbenchOpen && workbenchTab === 'files' && !pureTermMode) {
      if (sessionFilesPanel.handleEscape()) return;
      if (window.innerWidth <= 1120 || (workbenchEl && workbenchEl.contains(document.activeElement))) {
        closeWorkbench({ restoreFocus: true });
        return;
      }
    }
    if (window.innerWidth <= 1120 && workbenchOpen && !pureTermMode) { closeWorkbench({ restoreFocus: true }); return; }
    return;
  }
  if (isFocusInTerminal()) return;
  if (confirmRoot && !confirmRoot.classList.contains('hidden')) return;
  if (!modalRoot.classList.contains('hidden')) {
    if (e.key === 'Tab' && !modalRoot.contains(document.activeElement)) {
      e.preventDefault();
      const dialog = modalRoot.querySelector('.modal-card') || modalRoot;
      const focusables = getFocusableElements(dialog);
      if (focusables.length) (e.shiftKey ? focusables[focusables.length - 1] : focusables[0]).focus();
      else dialog.focus();
    }
    return;
  }
  const activeEl = document.activeElement;
  const activeTag = activeEl && activeEl.tagName ? activeEl.tagName.toUpperCase() : '';
  const inEditableInput = activeTag === 'INPUT' || activeTag === 'TEXTAREA' || activeTag === 'SELECT' || !!(activeEl && activeEl.isContentEditable);
  if (!inEditableInput && !pureTermMode && shouldHandleNavShortcut(e, {
    inTerminal: false,
    modalOpen: false,
    lightboxOpen: lightboxState.open
  })) {
    e.preventDefault();
    jumpUserMessage(e.key === 'ArrowUp' ? -1 : +1);
    return;
  }
  if (e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey && e.key.toLowerCase() === 'p') {
    if (!pureTermMode && !store.active.rootConversationId && !composerWrap.classList.contains('hidden')) {
      const elig = evaluatePolishEligibility(composerInput.value, {
        polishEnabled: voiceStatusState.polishEnabled,
        justDictated: voicePolishState.justDictated
      });
      if (elig.visible && elig.enabled) {
        e.preventDefault();
        triggerVoicePolish(voicePolishState.style || 'structured');
        return;
      }
    }
    return;
  }
  if (e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey && e.key.toLowerCase() === 'm') {
    if (!pureTermMode && !(store.activeRoundtable && store.activeRoundtable.roundtable_id) && store.active.boundPid > 0) {
      const isRunning = getActiveMainRunState(store.active) === 'running';
      const hasContent = composerInput.value.trim().length > 0
        || store.ui.pendingImages.length > 0
        || store.ui.pendingLocalPaths.length > 0;
      const dictating = !!(voiceDictationCtrl && voiceDictationCtrl.isActive());
      if (isRunning && hasContent && !store.ui.uploadingImages && !dictating) {
        e.preventDefault();
        handlePrimaryAction('steer');
        return;
      }
      if (Array.isArray(store.active.queuedPrompts) && store.active.queuedPrompts.length > 0 && !queueActionInFlight) {
        e.preventDefault();
        steerQueuedPrompt(store.active.queuedPrompts[0].id);
        return;
      }
    }
    return;
  }
  if (!(e.ctrlKey || e.metaKey)) return;
  const k = e.key.toLowerCase();
  if (k === 'k') {
    e.preventDefault();
    triggerQuickPalette();
  } else if (k === 'j' && !pureTermMode) {
    e.preventDefault();
    if (isActiveAStudioSession()) return;
    if (window.innerWidth < 768) openTerminalUrl(activeTerminalPid());
    else if (workbenchOpen && workbenchTab === 'term') closeWorkbench();
    else openWorkbench('term');
  } else if (k === 'b' && !e.shiftKey) {
    e.preventDefault();
    toggleSidebarCollapsed();
  } else if (k === 'f' && !pureTermMode && (store.active.conversationId || store.active.boundPid > 0)) {
    e.preventDefault();
    openInChatSearch();
  }
});

// React to system dark mode change when theme === 'system'
if (window.matchMedia) {
  window.matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => {
    if (store.prefs.theme === 'system') {
      applyTheme('system');
      refreshSequenceCardsTheme();
    }
  });
}

// Global delegated interactions & scroll shadows for all inline sequenceDiagram cards
// (covers #chatMessages, #btwMessages drawer, and workbench .md preview)
document.addEventListener('click', e => {
  handleSequenceCardClick(e);
});
document.addEventListener('scroll', e => {
  if (e.target && e.target.classList && e.target.classList.contains('md-seq-viewport')) {
    syncSequenceScrollShadows(e.target);
  }
}, { capture: true, passive: true });
let seqShadowResizeTimer = null;
window.addEventListener('resize', () => {
  if (seqShadowResizeTimer) clearTimeout(seqShadowResizeTimer);
  seqShadowResizeTimer = setTimeout(() => {
    syncAllSequenceCards();
    if (isChatMessagesVisible()) {
      updateScrollFab(isInAroundSeqHistory() || !isNearBottom());
    }
  }, 120);
});

document.addEventListener('visibilitychange', () => {
  if (document.hidden) {
    if (typeof clearVoicePttState === 'function') clearVoicePttState();
    if (voiceDictationCtrl && voiceDictationCtrl.isActive()) {
      voiceDictationCtrl.cancel();
    }
    if (timerCountdownTicker) {
      clearInterval(timerCountdownTicker);
      timerCountdownTicker = null;
    }
  } else {
    if (remoteWebState.expired401) return;
    updateLiveTimerCountdowns();
    syncTimerCountdownTicker();
    requestAnimationFrame(() => {
      if (!document.hidden && isChatMessagesVisible()) {
        updateScrollFab(isInAroundSeqHistory() || !isNearBottom());
      }
    });
    const tabsOnlyOnVis = !shouldAllowRemoteFullPoll(
      remoteWebState.active,
      document.hidden,
      Date.now(),
      remoteWebState.lastUserInputAt
    );
    refreshConversationsList(false, { tabsOnly: tabsOnlyOnVis });
    scheduleNextPoll();
  }
});

// --- Remote Web (Relay QR Login M3) Thin Integration ---

const REMOTE_USER_ACTIVITY_EVENTS = ['pointerdown', 'keydown', 'wheel', 'touchstart'];
const remoteWebState = {
  active: false,
  session: null,
  offline503: false,
  offlineCountdown: 5,
  offlineTimer: null,
  badgeTicker: null,
  expired401: false,
  logoutInFlight: false,
  lastRestrictedToastAt: 0,
  lastUserInputAt: Date.now(),
  userActivityBound: false
};

function onRemoteUserActivity() {
  remoteWebState.lastUserInputAt = Date.now();
}

function bindRemoteUserActivityListeners() {
  if (remoteWebState.userActivityBound) return;
  remoteWebState.userActivityBound = true;
  remoteWebState.lastUserInputAt = Date.now();
  for (const evName of REMOTE_USER_ACTIVITY_EVENTS) {
    window.addEventListener(evName, onRemoteUserActivity, { passive: true });
  }
}

function unbindRemoteUserActivityListeners() {
  if (!remoteWebState.userActivityBound) return;
  remoteWebState.userActivityBound = false;
  for (const evName of REMOTE_USER_ACTIVITY_EVENTS) {
    window.removeEventListener(evName, onRemoteUserActivity);
  }
}

function haltRemoteWebAllBackgroundWork() {
  remoteWebState.expired401 = true;
  remoteWebState.offline503 = false;
  stopRemoteOfflineTimer();
  unbindRemoteUserActivityListeners();
  chatSocket.halt();
  if (convPollTimer) {
    clearTimeout(convPollTimer);
    convPollTimer = null;
  }
  if (timerCountdownTicker) {
    clearInterval(timerCountdownTicker);
    timerCountdownTicker = null;
  }
  if (remoteWebState.badgeTicker) {
    clearInterval(remoteWebState.badgeTicker);
    remoteWebState.badgeTicker = null;
  }
}

function renderRemoteWebBadge() {
  if (!btnRemoteWebBadge) return;
  if (!remoteWebState.active || !remoteWebState.session) {
    btnRemoteWebBadge.className = 'remote-web-badge hidden';
    btnRemoteWebBadge.innerHTML = '';
    return;
  }
  const model = buildRemoteWebBadgeModel(remoteWebState.session);
  btnRemoteWebBadge.className = 'remote-web-badge ' + model.variant;
  btnRemoteWebBadge.innerHTML = model.iconSvg + '<span>' + escapeHtml(model.label) + '</span>';
  btnRemoteWebBadge.title = model.title;
  btnRemoteWebBadge.setAttribute('aria-label', model.title);
}

function stopRemoteOfflineTimer() {
  if (remoteWebState.offlineTimer) {
    clearInterval(remoteWebState.offlineTimer);
    remoteWebState.offlineTimer = null;
  }
}

function renderRemoteOfflineBanner() {
  if (!remoteOfflineBanner) return;
  if (!remoteWebState.active || !remoteWebState.offline503 || remoteWebState.expired401) {
    remoteOfflineBanner.classList.add('hidden');
    remoteOfflineBanner.innerHTML = '';
    return;
  }
  const msg = buildRemoteWebOfflineBannerText(remoteWebState.session);
  const cd = Math.max(1, remoteWebState.offlineCountdown);
  remoteOfflineBanner.innerHTML = ''
    + '<div class="remote-offline-banner-inner">'
      + '<span class="remote-offline-icon">' + REMOTE_WEB_SVG_ICONS.offlineWarn + '</span>'
      + '<span class="remote-offline-msg">' + escapeHtml(msg) + '</span>'
      + '<span class="remote-offline-cd tabular" id="remoteOfflineCd">' + cd + 's 后重试...</span>'
      + '<button type="button" class="remote-offline-retry-btn" id="btnRemoteOfflineRetry">立即重试</button>'
      + '<button type="button" class="remote-offline-retry-btn" id="btnRemoteOfflineDoctor">诊断修复</button>'
    + '</div>';
  remoteOfflineBanner.classList.remove('hidden');
  const doctorBtn = $('btnRemoteOfflineDoctor');
  if (doctorBtn) {
    doctorBtn.onclick = () => openDoctorModal({ autoRefresh: true, returnFocusEl: doctorBtn });
  }
  const retryBtn = $('btnRemoteOfflineRetry');
  if (retryBtn) {
    retryBtn.onclick = () => {
      remoteWebState.offlineCountdown = 5;
      const cdEl = $('remoteOfflineCd');
      if (cdEl) cdEl.textContent = '正在重试...';
      retryBtn.disabled = true;
      refreshConversationsList(false).finally(() => {
        retryBtn.disabled = false;
      });
      if (store.active.conversationId || store.active.boundPid > 0) {
        chatSocket.connect({
          conversationId: store.active.conversationId || '',
          pid: store.active.boundPid || 0,
          limit: 25
        });
      }
    };
  }
}

function handleRemoteWebOffline503() {
  if (!remoteWebState.active || remoteWebState.expired401) return;
  if (!remoteWebState.offline503) {
    remoteWebState.offline503 = true;
    remoteWebState.offlineCountdown = 5;
    renderRemoteOfflineBanner();
    renderHostHeader();
    stopRemoteOfflineTimer();
    remoteWebState.offlineTimer = setInterval(() => {
      if (!remoteWebState.offline503 || remoteWebState.expired401) {
        stopRemoteOfflineTimer();
        return;
      }
      remoteWebState.offlineCountdown -= 1;
      if (remoteWebState.offlineCountdown <= 0) {
        remoteWebState.offlineCountdown = 5;
        if (!document.hidden) {
          refreshConversationsList(false, { tabsOnly: true });
        }
      }
      const cdEl = $('remoteOfflineCd');
      if (cdEl) cdEl.textContent = remoteWebState.offlineCountdown + 's 后重试...';
    }, 1000);
  }
}

function handleRemoteWebRecovered() {
  if (!remoteWebState.offline503) return;
  remoteWebState.offline503 = false;
  stopRemoteOfflineTimer();
  renderRemoteOfflineBanner();
  renderHostHeader();
  showToast('已重新连接目标电脑');
}

function handleRemoteWebRestricted(message) {
  const now = Date.now();
  if (now - remoteWebState.lastRestrictedToastAt < 1800) return;
  remoteWebState.lastRestrictedToastAt = now;
  showToast(message);
}

function handleRemoteWebExpired() {
  if (!remoteWebState.active || remoteWebState.expired401) return;
  haltRemoteWebAllBackgroundWork();
  renderRemoteOfflineBanner();
  closePopover();
  closeModal();
  closeConfirmDialog(false);

  if (!remoteExpiredRoot) {
    location.replace(REMOTE_WEB_LOGIN_EXPIRED_URL);
    return;
  }
  remoteExpiredRoot.innerHTML = ''
    + '<div class="remote-expired-card" role="alertdialog" aria-modal="true" aria-labelledby="remoteExpiredTitle" aria-describedby="remoteExpiredDesc" tabindex="-1">'
      + '<div class="remote-expired-icon">' + REMOTE_WEB_SVG_ICONS.expiredLock + '</div>'
      + '<h2 class="remote-expired-title" id="remoteExpiredTitle">中转网页登录已失效</h2>'
      + '<p class="remote-expired-desc" id="remoteExpiredDesc">当前会话可能已过期、长时间无操作自动登出，或已在手机/电脑端下线。本浏览器缓存与凭证已清理。</p>'
      + '<button type="button" class="btn-primary remote-expired-btn" id="btnRemoteBackToLogin">返回扫码登录</button>'
    + '</div>';
  remoteExpiredRoot.classList.remove('hidden');
  const goBtn = $('btnRemoteBackToLogin');
  if (goBtn) {
    goBtn.onclick = () => { location.replace(REMOTE_WEB_LOGIN_EXPIRED_URL); };
    goBtn.focus();
  }
}

function triggerRemoteWebLogout() {
  if (!remoteWebState.active || remoteWebState.logoutInFlight) return;
  closePopover();
  if (!confirmRoot) return;
  if (confirmResolver) closeConfirmDialog(false);
  confirmPrevFocusEl = document.activeElement;
  const pcName = (remoteWebState.session && remoteWebState.session.pcName) || '目标电脑';
  const msg = '退出将立即断开与「' + pcName + '」的中转连接，并自动清理当前浏览器的登录状态与本地缓存（适用于公用电脑安全离场）。';

  confirmRoot.innerHTML = '<div class="modal-card confirm-card" role="alertdialog" aria-modal="true" aria-labelledby="confirmTitleText" aria-describedby="confirmMsgText" tabindex="-1">'
    + '<div class="modal-head"><span id="confirmTitleText">退出中转网页登录？</span>'
    + '<button type="button" class="mini-btn" id="btnCloseConfirm" aria-label="关闭确认弹窗">×</button></div>'
    + '<div class="modal-body"><div class="confirm-msg" id="confirmMsgText">' + escapeHtml(msg) + '</div></div>'
    + '<div class="modal-foot">'
    + '<button type="button" class="btn-secondary" id="btnConfirmCancel">取消</button>'
    + '<button type="button" class="btn-danger-solid" id="btnConfirmOk">确认退出并清理</button>'
    + '</div></div>';
  confirmRoot.classList.remove('hidden');

  const btnClose = confirmRoot.querySelector('#btnCloseConfirm');
  const btnCancel = confirmRoot.querySelector('#btnConfirmCancel');
  const btnOk = confirmRoot.querySelector('#btnConfirmOk');
  const dialog = confirmRoot.querySelector('.confirm-card');

  const dismissIfIdle = () => {
    if (remoteWebState.logoutInFlight) return;
    closeConfirmDialog(false);
  };
  if (btnClose) btnClose.onclick = dismissIfIdle;
  if (btnCancel) btnCancel.onclick = dismissIfIdle;
  confirmRoot.onclick = e => {
    if (e.target === confirmRoot) dismissIfIdle();
  };
  confirmTrapHandler = e => {
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      dismissIfIdle();
      return;
    }
    if (e.key === 'Tab') {
      const focusables = dialog ? getFocusableElements(dialog) : [];
      if (focusables.length === 0) {
        e.preventDefault();
        if (dialog) dialog.focus();
        return;
      }
      const first = focusables[0];
      const last = focusables[focusables.length - 1];
      if (e.shiftKey) {
        if (document.activeElement === first || !dialog.contains(document.activeElement)) {
          e.preventDefault();
          last.focus();
        }
      } else {
        if (document.activeElement === last || !dialog.contains(document.activeElement)) {
          e.preventDefault();
          first.focus();
        }
      }
    }
  };
  confirmRoot.addEventListener('keydown', confirmTrapHandler);

  if (btnOk) {
    btnOk.onclick = async () => {
      if (remoteWebState.logoutInFlight) return;
      remoteWebState.logoutInFlight = true;
      btnOk.disabled = true;
      btnOk.textContent = '正在退出...';
      if (btnCancel) btnCancel.disabled = true;
      if (btnClose) btnClose.disabled = true;
      if (dialog) dialog.focus();
      try {
        await logoutRemoteWebSession();
        haltRemoteWebAllBackgroundWork();
        location.replace(REMOTE_WEB_LOGIN_LOGGED_OUT_URL);
      } catch (err) {
        const errCode = (err && (err.code || (err.data && err.data.code))) || '';
        if (isRemoteLogoutAlreadyEndedError(err && err.status, errCode)) {
          haltRemoteWebAllBackgroundWork();
          location.replace(REMOTE_WEB_LOGIN_LOGGED_OUT_URL);
          return;
        }
        remoteWebState.logoutInFlight = false;
        btnOk.disabled = false;
        btnOk.textContent = '确认退出并清理';
        if (btnCancel) btnCancel.disabled = false;
        if (btnClose) btnClose.disabled = false;
        showToast('退出失败：' + ((err && err.message) || '网络异常'));
      }
    };
  }
  if (btnCancel) btnCancel.focus();
  else if (dialog) dialog.focus();
}

if (btnRemoteWebBadge) {
  btnRemoteWebBadge.onclick = e => {
    e.stopPropagation();
    if (!remoteWebState.active || !remoteWebState.session) return;
    openPopover(btnRemoteWebBadge, buildRemoteWebPopoverHtml(remoteWebState.session, escapeHtml), {
      align: 'left',
      returnFocusEl: btnRemoteWebBadge,
      menuClass: 'remote-web-popover-menu'
    });
  };
}

async function initRemoteWebSession() {
  const probe = await probeRemoteWebSession();
  if (!probe || !probe.session) {
    // Local direct mode (404 / non-ok): zero DOM mutations, zero popups, zero error toasts.
    return;
  }
  remoteWebState.active = true;
  remoteWebState.session = probe.session;
  bindRemoteUserActivityListeners();
  setRemoteWebApiState({
    active: true,
    onUnauthorized: handleRemoteWebExpired,
    onServiceUnavailable: handleRemoteWebOffline503,
    onServiceRecovered: handleRemoteWebRecovered,
    onRestricted: handleRemoteWebRestricted
  });
  renderRemoteWebBadge();
  if (remoteWebState.badgeTicker) clearInterval(remoteWebState.badgeTicker);
  remoteWebState.badgeTicker = setInterval(() => {
    if (!remoteWebState.active || remoteWebState.expired401) return;
    renderRemoteWebBadge();
  }, 30000);
}

// --- Wave 2 Web Voice Dictation, AI Polish Preview & Single-Step Undo (W2-C) ---

let voiceStatusState = normalizeVoiceStatus(null);
const browserVoiceCaps = detectBrowserVoiceCapabilities(typeof window !== 'undefined' ? window : null);
const voiceUndoManager = createVoiceUndoManager();
let voiceUndoBusy = false;
let voiceUndoReqSeq = 0;

function dismissVoiceUndoState(explicitKey = null) {
  voiceUndoReqSeq++;
  voiceUndoBusy = false;
  const key = explicitKey !== null ? explicitKey : getActiveVoiceSessionKey();
  if (key && typeof voiceUndoManager !== 'undefined' && voiceUndoManager) {
    voiceUndoManager.clear(key);
  }
  renderVoiceUndoBar();
}

const voicePolishState = {
  open: false,
  loading: false,
  longWait: false,
  style: 'structured',
  rawText: '',
  polishedText: '',
  correctedTerms: [],
  showRaw: false,
  error: '',
  canRetry: false,
  abortCtrl: null,
  timeoutId: null,
  longWaitTimer: null,
  cooldownUntil: 0,
  cooldownTimer: null,
  pulseTimer: null,
  justDictated: false
};

function getActiveVoiceSessionKey() {
  const a = store.active;
  if (!a || a.rootConversationId) return '';
  if (a.conversationId) return 'cid:' + a.conversationId;
  if (a.boundPid > 0) return 'pid:' + a.boundPid;
  return 'draft:global';
}

function renderVoiceDictationBar() {
  if (!voiceDictationBar) return;
  const html = renderVoiceDictationBarHtml(voiceDictationCtrl.state);
  voiceDictationBar.innerHTML = html;
  voiceDictationBar.classList.toggle('hidden', !html);
}

function renderVoicePolishPreview() {
  if (!voicePolishPreview) return;
  if (!voicePolishState.open) {
    voicePolishPreview.classList.add('hidden');
    voicePolishPreview.innerHTML = '';
    return;
  }
  voicePolishPreview.innerHTML = renderVoicePolishPreviewHtml(voicePolishState);
  voicePolishPreview.classList.remove('hidden');
}

function renderVoiceUndoBar() {
  if (!voiceUndoBar) return;
  const key = getActiveVoiceSessionKey();
  const st = key ? voiceUndoManager.getState(key) : null;
  if (!st) {
    voiceUndoBar.classList.add('hidden');
    voiceUndoBar.innerHTML = '';
    return;
  }
  voiceUndoBar.innerHTML = renderVoiceUndoBarHtml({ ...st, busy: voiceUndoBusy });
  voiceUndoBar.classList.remove('hidden');
}

function abortVoicePolishRequest() {
  if (voicePolishState.timeoutId) {
    clearTimeout(voicePolishState.timeoutId);
    voicePolishState.timeoutId = null;
  }
  if (voicePolishState.longWaitTimer) {
    clearTimeout(voicePolishState.longWaitTimer);
    voicePolishState.longWaitTimer = null;
  }
  voicePolishState.longWait = false;
  if (voicePolishState.abortCtrl) {
    try { voicePolishState.abortCtrl.abort(); } catch {}
    voicePolishState.abortCtrl = null;
  }
}

function closeVoicePolishPreview({ restoreFocus = false } = {}) {
  abortVoicePolishRequest();
  voicePolishState.open = false;
  voicePolishState.loading = false;
  voicePolishState.longWait = false;
  voicePolishState.error = '';
  voicePolishState.canRetry = false;
  voicePolishState.showRaw = false;
  renderVoicePolishPreview();
  syncVoiceToolbarUi();
  if (restoreFocus && composerInput && composerInput.isConnected) {
    composerInput.focus();
  }
}

function clearPolishPostDictatePulse() {
  if (voicePolishState.pulseTimer) {
    clearTimeout(voicePolishState.pulseTimer);
    voicePolishState.pulseTimer = null;
  }
  voicePolishState.justDictated = false;
  if (btnPolishDraft) btnPolishDraft.classList.remove('is-pulsing');
}

function triggerPolishPostDictatePulse() {
  clearPolishPostDictatePulse();
  if (!voiceStatusState.polishEnabled) return;
  voicePolishState.justDictated = true;
  syncVoiceToolbarUi();
  if (btnPolishDraft && !btnPolishDraft.classList.contains('hidden')) {
    btnPolishDraft.classList.add('is-pulsing');
  }
  voicePolishState.pulseTimer = setTimeout(() => {
    voicePolishState.pulseTimer = null;
    if (btnPolishDraft) btnPolishDraft.classList.remove('is-pulsing');
    // Stop pulsing after 3s without immediately hiding the chip for 10..14-rune post-dictation drafts.
  }, VOICE_POST_DICTATE_PULSE_MS);
}

function syncVoiceToolbarUi() {
  const avail = computeVoiceUiAvailability(voiceStatusState, browserVoiceCaps);
  if (btnVoiceDictate) {
    btnVoiceDictate.classList.toggle('hidden', !avail.showDictate);
    const rec = voiceDictationCtrl && voiceDictationCtrl.state.phase === 'recording';
    btnVoiceDictate.classList.toggle('is-recording', rec);
    btnVoiceDictate.setAttribute('aria-pressed', rec ? 'true' : 'false');
    btnVoiceDictate.title = rec
      ? '正在语音听写，点击完成（Esc 取消）'
      : '语音听写（点击开始/停止，长按松手结束）';
  }
  if (btnPolishDraft) {
    const elig = evaluatePolishEligibility(composerInput ? composerInput.value : '', {
      polishEnabled: avail.showPolishBase,
      justDictated: voicePolishState.justDictated
    });
    const inCooldown = Date.now() < voicePolishState.cooldownUntil;
    const hideWhileDictating = !!(voiceDictationCtrl && voiceDictationCtrl.isActive());
    const showChip = !hideWhileDictating && (elig.visible || voicePolishState.loading);
    btnPolishDraft.classList.toggle('hidden', !showChip);
    if (showChip) {
      btnPolishDraft.disabled = voicePolishState.loading || !elig.enabled || inCooldown;
      if (voicePolishState.loading) {
        btnPolishDraft.innerHTML = VOICE_SVG_SPIN + '<span class="voice-polish-chip-label">整理中…</span>';
        btnPolishDraft.title = '正在整理需求，请稍候';
      } else if (elig.tooLong) {
        btnPolishDraft.innerHTML = VOICE_SVG_POLISH + '<span class="voice-polish-chip-label">超 2000 字</span>';
        btnPolishDraft.title = elig.reason;
        btnPolishDraft.setAttribute('aria-label', elig.reason);
      } else if (inCooldown) {
        const rem = Math.max(1, Math.ceil((voicePolishState.cooldownUntil - Date.now()) / 1000));
        btnPolishDraft.innerHTML = VOICE_SVG_POLISH + '<span class="voice-polish-chip-label">冷却 ' + rem + ' 秒</span>';
        btnPolishDraft.title = '操作过于频繁，请 ' + rem + ' 秒后重试';
      } else {
        btnPolishDraft.innerHTML = VOICE_SVG_POLISH + '<span class="voice-polish-chip-label">整理需求</span>';
        btnPolishDraft.title = 'AI 整理需求（精简冗余表达并结构化，Alt+P）';
      }
    }
  }
}

let voiceDictatePrevPhase = 'idle';
let voiceDictateAccumRunes = 0;

const voicePttState = {
  timer: null,
  engaged: false,
  suppressNextClick: false,
  suppressResetTimer: null,
  activePointerId: null,
  startY: 0,
  cancelPreview: false,
  preDictateDraft: null
};

function releaseVoicePttCapture(pointerId) {
  const pid = pointerId !== undefined ? pointerId : voicePttState.activePointerId;
  if (btnVoiceDictate && pid !== null && pid !== undefined) {
    try {
      if (typeof btnVoiceDictate.hasPointerCapture === 'function' && btnVoiceDictate.hasPointerCapture(pid)) {
        btnVoiceDictate.releasePointerCapture(pid);
      }
    } catch {}
  }
  voicePttState.activePointerId = null;
}

function clearVoicePttState() {
  if (voicePttState.timer) {
    clearTimeout(voicePttState.timer);
    voicePttState.timer = null;
  }
  if (voicePttState.suppressResetTimer) {
    clearTimeout(voicePttState.suppressResetTimer);
    voicePttState.suppressResetTimer = null;
  }
  releaseVoicePttCapture();
  voicePttState.engaged = false;
  voicePttState.suppressNextClick = false;
  voicePttState.startY = 0;
  voicePttState.cancelPreview = false;
  voicePttState.preDictateDraft = null;
}

const voiceDictationCtrl = new WebVoiceDictationController({
  win: typeof window !== 'undefined' ? window : null,
  transcribeFn: transcribeVoiceAudio,
  getFocusPid: () => (store.active && store.active.boundPid) || 0,
  onStateChange(nextState) {
    const prevPhase = voiceDictatePrevPhase;
    const nextPhase = (nextState && nextState.phase) || 'idle';
    voiceDictatePrevPhase = nextPhase;
    if (prevPhase !== 'recording' && nextPhase === 'recording') {
      voiceDictateAccumRunes = 0;
    }
    renderVoiceDictationBar();
    updateComposerButtons();
    if ((prevPhase === 'recording' || prevPhase === 'transcribing') && nextPhase === 'idle') {
      if (voiceDictateAccumRunes >= VOICE_POLISH_POST_DICTATE_MIN_RUNES) {
        triggerPolishPostDictatePulse();
      }
      voiceDictateAccumRunes = 0;
    }
  },
  onCommitText(chunk, meta = {}) {
    if (!chunk || !composerInput) return;
    const start = composerInput.selectionStart;
    const end = composerInput.selectionEnd;
    const res = insertTextAtCursor(composerInput.value, start, end, chunk);
    composerInput.value = res.text;
    try { composerInput.setSelectionRange(res.cursorPos, res.cursorPos); } catch {}
    voiceDictateAccumRunes += countUnicodeRunes(String(chunk).trim());
    autoGrowComposer();
    updateComposerButtons();
    scheduleDraftSync();
    // MediaRecorder emits idle immediately before committing its single final transcript.
    if (meta && meta.completed && voiceDictationCtrl.state.phase === 'idle') {
      if (voiceDictateAccumRunes >= VOICE_POLISH_POST_DICTATE_MIN_RUNES) {
        triggerPolishPostDictatePulse();
      }
      voiceDictateAccumRunes = 0;
    }
  }
});

function cleanupVoiceTransientOnSessionChange({ clearUndo = false } = {}) {
  composerRunSendMode = 'queue';
  clearVoicePttState();
  voiceDictateAccumRunes = 0;
  if (voiceDictationCtrl && voiceDictationCtrl.state.phase !== 'idle') {
    voiceDictationCtrl.cancel();
  }
  closeVoicePolishPreview({ restoreFocus: false });
  clearPolishPostDictatePulse();
  if (clearUndo) {
    dismissVoiceUndoState();
  } else {
    renderVoiceUndoBar();
  }
}

async function triggerVoicePolish(requestedStyle = 'structured', { useCurrentRaw = false } = {}) {
  if (!voiceStatusState.polishEnabled) return;
  const now = Date.now();
  if (now < voicePolishState.cooldownUntil) {
    const rem = Math.max(1, Math.ceil((voicePolishState.cooldownUntil - now) / 1000));
    showToast('操作过于频繁，请 ' + rem + ' 秒后重试');
    return;
  }
  const rawText = (useCurrentRaw && voicePolishState.rawText)
    ? voicePolishState.rawText
    : String((composerInput && composerInput.value) || '').trim();
  const elig = evaluatePolishEligibility(rawText, {
    polishEnabled: voiceStatusState.polishEnabled,
    justDictated: voicePolishState.justDictated || useCurrentRaw
  });
  if (!elig.visible || !elig.enabled) {
    if (elig.tooLong) showToast(elig.reason);
    return;
  }

  // Mutual exclusion with active dictation and stale draft-undo banner
  if (voiceDictationCtrl.isActive()) {
    voiceDictationCtrl.cancel();
  }
  const polishUndoKey = getActiveVoiceSessionKey();
  if (polishUndoKey && (voiceUndoBusy || voiceUndoManager.getState(polishUndoKey))) {
    dismissVoiceUndoState(polishUndoKey);
  }
  clearPolishPostDictatePulse();
  abortVoicePolishRequest();

  const style = requestedStyle === 'concise' ? 'concise' : 'structured';
  const ac = new AbortController();
  voicePolishState.open = true;
  voicePolishState.loading = true;
  voicePolishState.longWait = false;
  voicePolishState.style = style;
  voicePolishState.rawText = rawText;
  voicePolishState.error = '';
  voicePolishState.canRetry = false;
  voicePolishState.abortCtrl = ac;
  voicePolishState.longWaitTimer = setTimeout(() => {
    voicePolishState.longWaitTimer = null;
    if (voicePolishState.abortCtrl === ac && voicePolishState.loading && voicePolishState.open) {
      voicePolishState.longWait = true;
      renderVoicePolishPreview();
    }
  }, VOICE_POLISH_LONG_WAIT_MS);
  voicePolishState.timeoutId = setTimeout(() => {
    voicePolishState.timeoutId = null;
    try { ac.abort(); } catch {}
  }, VOICE_POLISH_TIMEOUT_MS);

  renderVoicePolishPreview();
  syncVoiceToolbarUi();

  const a = store.active;
  try {
    const resp = await polishVoiceDraft({
      rawText,
      wtPid: (a && a.boundPid) || 0,
      conversationId: (a && a.conversationId) || '',
      style,
      signal: ac.signal
    });
    if (voicePolishState.abortCtrl !== ac) return;
    abortVoicePolishRequest();
    voicePolishState.loading = false;
    const polished = String((resp && resp.polished_text) || '').trim();
    if (!polished || polished === rawText) {
      closeVoicePolishPreview({ restoreFocus: true });
      showToast('当前表述已较清晰，无需调整');
      return;
    }
    voicePolishState.polishedText = polished;
    voicePolishState.correctedTerms = Array.isArray(resp && resp.corrected_terms) ? resp.corrected_terms : [];
    renderVoicePolishPreview();
    syncVoiceToolbarUi();
  } catch (err) {
    if (voicePolishState.abortCtrl !== ac) return;
    abortVoicePolishRequest();
    voicePolishState.loading = false;
    const mapped = mapVoiceApiError(err, 'polish');
    if (mapped.hidePolish) {
      voiceStatusState.polishEnabled = false;
      closeVoicePolishPreview({ restoreFocus: true });
      showToast(mapped.message);
      return;
    }
    if (mapped.retryAfterSec > 0) {
      voicePolishState.cooldownUntil = Date.now() + mapped.retryAfterSec * 1000;
      if (voicePolishState.cooldownTimer) clearInterval(voicePolishState.cooldownTimer);
      voicePolishState.cooldownTimer = setInterval(() => {
        if (Date.now() >= voicePolishState.cooldownUntil) {
          clearInterval(voicePolishState.cooldownTimer);
          voicePolishState.cooldownTimer = null;
        }
        syncVoiceToolbarUi();
      }, 1000);
    }
    if (mapped.code === 'forbidden_command') {
      closeVoicePolishPreview({ restoreFocus: true });
      showToast(mapped.message);
      return;
    }
    voicePolishState.error = mapped.message;
    voicePolishState.canRetry = mapped.canRetry;
    renderVoicePolishPreview();
    syncVoiceToolbarUi();
  }
}

async function triggerDraftUndo() {
  if (voiceUndoBusy) return;
  const key = getActiveVoiceSessionKey();
  const st = key ? voiceUndoManager.getState(key) : null;
  if (!st) {
    renderVoiceUndoBar();
    return;
  }
  const preferServer = st.source === 'server' && st.serverAvailable;
  if (st.hasLocal && !preferServer) {
    const prev = voiceUndoManager.consumeLocal(key);
    if (prev !== null && composerInput) {
      composerInput.value = prev;
      autoGrowComposer();
      updateComposerButtons();
      scheduleDraftSync();
      composerInput.focus();
      showToast('已恢复整理前原文');
    }
    renderVoiceUndoBar();
    return;
  }
  if (st.serverAvailable) {
    const reqOpenSeq = openSessionSeq;
    const reqUndoSeq = ++voiceUndoReqSeq;
    voiceUndoBusy = true;
    renderVoiceUndoBar();
    try {
      const a = store.active;
      const resp = await undoVoiceDraft({
        pid: (a && a.boundPid) || 0,
        conversationId: (a && a.conversationId) || ''
      });
      if (reqUndoSeq !== voiceUndoReqSeq || reqOpenSeq !== openSessionSeq || getActiveVoiceSessionKey() !== key) return;
      voiceUndoManager.clearServer(key);
      if (resp && typeof resp.draft_text === 'string' && composerInput) {
        suppressDraftSync = true;
        composerInput.value = resp.draft_text;
        store.active.draftText = resp.draft_text;
        if (Number(resp.draft_updated_at || 0) > 0) {
          store.active.draftUpdatedAt = Number(resp.draft_updated_at);
        }
        autoGrowComposer();
        updateComposerButtons();
        suppressDraftSync = false;
      }
      showToast('已撤销最近一次语音草稿更新');
    } catch (err) {
      const mapped = mapVoiceApiError(err, 'undo');
      if (reqUndoSeq !== voiceUndoReqSeq || reqOpenSeq !== openSessionSeq || getActiveVoiceSessionKey() !== key) return;
      if (mapped.code === 'no_undo_snapshot') {
        voiceUndoManager.clearServer(key);
      } else {
        showToast('撤销失败：' + mapped.message);
      }
    } finally {
      if (reqUndoSeq === voiceUndoReqSeq) {
        voiceUndoBusy = false;
        renderVoiceUndoBar();
      }
    }
  }
}

async function initVoiceCapabilities() {
  try {
    const raw = await fetchVoiceStatus();
    voiceStatusState = normalizeVoiceStatus(raw);
  } catch {
    // 404 on older servers or network hiccup: degrade silently with zero error toast.
    voiceStatusState = normalizeVoiceStatus(null);
  }
  syncVoiceToolbarUi();
}

// Dictation button: supports both click toggle and long-press PTT (>= 220ms) with pointer capture.
if (btnVoiceDictate) {
  const startDictateNow = isPtt => {
    const avail = computeVoiceUiAvailability(voiceStatusState, browserVoiceCaps);
    if (!avail.showDictate) return;
    if (voicePolishState.open) closeVoicePolishPreview({ restoreFocus: false });
    const dictUndoKey = getActiveVoiceSessionKey();
    if (dictUndoKey && (voiceUndoBusy || voiceUndoManager.getState(dictUndoKey))) {
      dismissVoiceUndoState(dictUndoKey);
    }
    voiceDictationCtrl.start({
      mode: avail.dictateMode,
      isPtt,
      canFallbackMedia: avail.canFallbackMediaRecorder
    });
  };

  const armSuppressClickReset = () => {
    if (voicePttState.suppressResetTimer) clearTimeout(voicePttState.suppressResetTimer);
    voicePttState.suppressResetTimer = setTimeout(() => {
      voicePttState.suppressResetTimer = null;
      voicePttState.suppressNextClick = false;
    }, 120);
  };

  btnVoiceDictate.addEventListener('pointerdown', e => {
    if (e.button !== undefined && e.button !== 0) return;
    clearVoicePttState();
    if (voiceDictationCtrl.isActive()) return;
    voicePttState.activePointerId = e.pointerId;
    voicePttState.startY = Number(e.clientY || 0);
    voicePttState.cancelPreview = false;
    voicePttState.preDictateDraft = composerInput ? composerInput.value : '';
    try { btnVoiceDictate.setPointerCapture(e.pointerId); } catch {}
    voicePttState.timer = setTimeout(() => {
      voicePttState.timer = null;
      voicePttState.engaged = true;
      voicePttState.suppressNextClick = true;
      startDictateNow(true);
    }, VOICE_PTT_HOLD_MS);
  });

  btnVoiceDictate.addEventListener('pointermove', e => {
    if (!voicePttState.engaged) return;
    if (voicePttState.activePointerId !== null && e.pointerId !== voicePttState.activePointerId) return;
    const deltaY = voicePttState.startY - Number(e.clientY || 0);
    const shouldCancel = deltaY > 48;
    if (voicePttState.cancelPreview !== shouldCancel) {
      voicePttState.cancelPreview = shouldCancel;
      voiceDictationCtrl.setCancelPreview(shouldCancel);
    }
  });

  const endPointerHold = (e, cancelled = false) => {
    if (voicePttState.activePointerId !== null && e && e.pointerId !== undefined && e.pointerId !== voicePttState.activePointerId) {
      return;
    }
    const wasCancelPreview = voicePttState.cancelPreview;
    const savedDraft = voicePttState.preDictateDraft;
    releaseVoicePttCapture(e && e.pointerId);
    if (voicePttState.timer) {
      clearTimeout(voicePttState.timer);
      voicePttState.timer = null;
    }
    voicePttState.cancelPreview = false;
    voicePttState.preDictateDraft = null;
    if (voicePttState.engaged) {
      voicePttState.engaged = false;
      const shouldCancel = cancelled || wasCancelPreview;
      if (!shouldCancel && voiceDictationCtrl.state.phase === 'recording') {
        voiceDictationCtrl.stop();
      } else {
        // Cancels both cancelled/slid-up PTT holds and in-flight async getUserMedia before phase reaches 'recording'.
        voiceDictationCtrl.cancel();
        let restoredDraft = false;
        if (shouldCancel && savedDraft !== null && composerInput && composerInput.value !== savedDraft) {
          composerInput.value = savedDraft;
          autoGrowComposer();
          updateComposerButtons();
          scheduleDraftSync();
          restoredDraft = true;
        }
        if (wasCancelPreview || restoredDraft) showToast('已取消本次语音并恢复草稿');
      }
      armSuppressClickReset();
    }
  };
  btnVoiceDictate.addEventListener('pointerup', e => endPointerHold(e, false));
  btnVoiceDictate.addEventListener('pointercancel', e => endPointerHold(e, true));
  btnVoiceDictate.addEventListener('lostpointercapture', e => endPointerHold(e, true));

  btnVoiceDictate.onclick = () => {
    if (voicePttState.suppressNextClick) {
      voicePttState.suppressNextClick = false;
      if (voicePttState.suppressResetTimer) {
        clearTimeout(voicePttState.suppressResetTimer);
        voicePttState.suppressResetTimer = null;
      }
      return;
    }
    if (voiceDictationCtrl.state.phase === 'recording') {
      voiceDictationCtrl.stop();
    } else if (voiceDictationCtrl.state.phase === 'transcribing') {
      voiceDictationCtrl.cancel();
    } else {
      startDictateNow(false);
    }
  };
}

if (btnPolishDraft) {
  btnPolishDraft.onclick = () => {
    triggerVoicePolish(voicePolishState.style || 'structured');
  };
}

if (voiceDictationBar) {
  voiceDictationBar.onclick = e => {
    const btn = e.target.closest('[data-voice-act]');
    if (!btn) return;
    const act = btn.dataset.voiceAct;
    if (act === 'stop-dictate') {
      voiceDictationCtrl.stop();
    } else if (act === 'cancel-dictate') {
      voiceDictationCtrl.cancel();
      if (composerInput) composerInput.focus();
    } else if (act === 'retry-dictate') {
      voiceDictationCtrl.retryLast();
    } else if (act === 'open-doctor') {
      openDoctorModal({ autoRefresh: true, returnFocusEl: btn });
    }
  };
}

if (voicePolishPreview) {
  voicePolishPreview.onclick = async e => {
    const styleBtn = e.target.closest('[data-polish-style]');
    if (styleBtn && !styleBtn.disabled) {
      const nextStyle = styleBtn.dataset.polishStyle;
      if (nextStyle && nextStyle !== voicePolishState.style) {
        triggerVoicePolish(nextStyle, { useCurrentRaw: true });
      }
      return;
    }
    const actBtn = e.target.closest('[data-polish-act]');
    if (!actBtn) return;
    const act = actBtn.dataset.polishAct;
    if (act === 'toggle-raw') {
      voicePolishState.showRaw = !voicePolishState.showRaw;
      renderVoicePolishPreview();
    } else if (act === 'keep' || act === 'cancel-loading') {
      closeVoicePolishPreview({ restoreFocus: true });
    } else if (act === 'retry') {
      triggerVoicePolish(voicePolishState.style || 'structured', { useCurrentRaw: true });
    } else if (act === 'replace') {
      const polished = voicePolishState.polishedText;
      if (polished && composerInput) {
        const prevText = composerInput.value;
        const key = getActiveVoiceSessionKey();
        if (key) voiceUndoManager.recordLocal(key, prevText, { label: '已替换为整理后的需求' });
        composerInput.value = polished;
        autoGrowComposer();
        updateComposerButtons();
        scheduleDraftSync();
        renderVoiceUndoBar();
      }
      closeVoicePolishPreview({ restoreFocus: true });
    }
  };
}

if (voiceUndoBar) {
  voiceUndoBar.onclick = e => {
    const btn = e.target.closest('[data-voice-undo]');
    if (!btn) return;
    const act = btn.dataset.voiceUndo;
    if (act === 'undo') {
      triggerDraftUndo();
    } else if (act === 'dismiss') {
      dismissVoiceUndoState();
    }
  };
}

window.addEventListener('pagehide', () => {
  clearVoicePttState();
  if (voiceDictationCtrl && voiceDictationCtrl.isActive()) {
    voiceDictationCtrl.cancel();
  }
});

// Bootstrap
applyTheme(store.prefs.theme);
initResizers();
initRoleFilterObserver();
initFloatingNavDock();
updateComposerButtons();
initRemoteWebSession()
  .catch(() => {})
  .finally(() => {
    if (remoteWebState.expired401) return;
    initVoiceCapabilities().catch(() => {});
    ensureRolePresets().catch(() => {});
    refreshFedHosts().catch(() => {});
    refreshConversationsList(true).then(() => scheduleNextPoll());
  });


// --- Cross-Host Agent Federation Controller Glue (M3 Web UI) ---

let fedStage2DebounceTimer = null;
let fedStage2ReqSeq = 0;

function renderSidebarFedPill() {
  if (!btnSidebarFedPill) return;
  if (store.fed.lockdown) {
    btnSidebarFedPill.className = 'sidebar-fed-pill lockdown';
    btnSidebarFedPill.innerHTML = FED_SVG_WARN + '<span>跨机已急停</span>';
    btnSidebarFedPill.title = '跨机全局急停生效中，点击前往联邦管理解除';
    return;
  }
  const cnt = (store.fed.hosts || []).length;
  if (cnt > 0) {
    const isNarrow = sidebarEl && sidebarEl.offsetWidth > 0 && sidebarEl.offsetWidth < 292;
    btnSidebarFedPill.className = 'sidebar-fed-pill' + (isNarrow ? ' narrow-hide' : '');
    btnSidebarFedPill.innerHTML = FED_SVG_GLOBE + '<span>跨机 ' + cnt + '</span>';
    btnSidebarFedPill.title = '已配对 ' + cnt + ' 台主机，点击管理跨主机协同与互信';
    return;
  }
  btnSidebarFedPill.className = 'sidebar-fed-pill hidden';
  btnSidebarFedPill.innerHTML = '';
}

async function refreshFedHosts() {
  try {
    const resp = await fetchFedHosts();
    store.fed.hosts = Array.isArray(resp && resp.hosts) ? resp.hosts : [];
    store.fed.lockdown = !!(resp && resp.lockdown);
    store.fed.lockdownAtMs = Number((resp && resp.lockdown_at_ms) || 0);
    store.fed.lockdownReason = String((resp && resp.lockdown_reason) || '');
    store.fed.selfNodeId = String((resp && resp.self_node_id) || '');
    store.fed.selfHostLabel = String((resp && resp.self_host_label) || '');
    store.fed.loaded = true;
    store.fed.loadedAt = Date.now();
    renderSidebarFedPill();
    if (store.fed.hosts.length > 0) {
      refreshFedApprovals();
    }
  } catch {
    // Graceful no-op when relay/federation is disabled on this daemon.
  }
}

function renderFedInlineSlot() {
  if (!fedAlertSlot) return;
  fedAlertSlot.innerHTML = renderFedInlineSlotHtml(store, {
    isRemoteWeb: Boolean(remoteWebState.active)
  });
}

function renderFedHeaderAndBanner(tab) {
  const a = store.active;
  const curExp = a.fedStateLoaded ? a.fedExposure : ((tab && tab.fed_exposure) || null);
  const curTurn = a.fedStateLoaded ? a.activeFedTurn : ((tab && tab.active_fed_turn) || null);

  if (btnChatFedBadge) {
    const pillHtml = (!a.rootConversationId && curExp && curExp.active)
      ? renderFedExposurePillHtml(curExp, { clickable: false, headerMode: true })
      : '';
    if (pillHtml) {
      btnChatFedBadge.className = 'fed-header-btn';
      btnChatFedBadge.innerHTML = pillHtml;
    } else {
      btnChatFedBadge.className = 'fed-header-btn hidden';
      btnChatFedBadge.innerHTML = '';
    }
  }
  if (fedTurnBanner) {
    const bannerHtml = (!a.rootConversationId && curTurn && curTurn.req_id)
      ? renderActiveFedTurnBannerHtml(curTurn)
      : '';
    if (bannerHtml) {
      fedTurnBanner.innerHTML = bannerHtml;
      fedTurnBanner.classList.remove('hidden');
    } else {
      fedTurnBanner.innerHTML = '';
      fedTurnBanner.classList.add('hidden');
    }
  }
  renderFedInlineSlot();
}

function openFedHubEntry(opts = {}) {
  openFedHubModal({
    store,
    openModal,
    openConfirmDialog,
    copyText,
    showToast,
    onHostsUpdated: () => {
      renderSidebarFedPill();
      renderSidebar();
    },
    initialTab: opts.initialTab || 'hosts',
    initialAuditFilter: opts.initialAuditFilter || null
  });
}

function openFedExposureForTarget({ conversationId = '', pid = 0 } = {}) {
  const tab = store.tabs.find(t => (conversationId && t.conversation_id === conversationId) || (pid > 0 && t.wt_pid === pid)) || null;
  const isAct = (!conversationId && pid > 0 && store.active.boundPid === pid) || (conversationId && store.active.conversationId === conversationId);
  const target = {
    conversationId: conversationId || (tab && tab.conversation_id) || '',
    pid: pid || (tab && tab.wt_pid) || 0,
    alias: (tab && tab.alias) || (isAct ? store.active.alias : ''),
    provider: (tab && tab.provider) || (isAct ? store.active.provider : 'agy'),
    cwd: (tab && tab.cwd) || (isAct ? store.active.cwd : ''),
    fedExposure: isAct
      ? (store.active.fedStateLoaded ? store.active.fedExposure : ((tab && tab.fed_exposure) || null))
      : ((tab && tab.fed_exposure) || null)
  };
  openFedExposureModal({
    store,
    target,
    openModal,
    closeModal,
    openConfirmDialog,
    copyText,
    showToast,
    onExposureChanged: async () => {
      await refreshConversationsList(false);
      renderChatHeader();
      renderFedInlineSlot();
    },
    onOpenAudit: () => openFedHubEntry({ initialTab: 'audit' })
  });
}

async function populateFedStage2Suggest(host, sessQuery, forceRefresh) {
  const seq = ++fedStage2ReqSeq;
  const st = describeFedHostStatus(host);
  suggestState.fedStage2 = {
    handle: host.handle,
    transport: st.shortLabel,
    loading: true,
    error: ''
  };
  suggestState.items = [];
  suggestState.emptyText = '@' + host.handle + ' 当前暂无开启跨机接入的会话（需在目标会话中手动开启）';
  renderSuggest();

  if (fedStage2DebounceTimer) clearTimeout(fedStage2DebounceTimer);
  const runFetch = async () => {
    const ent = await getCachedRemoteFedSessions(store, host.handle, forceRefresh);
    if (seq !== fedStage2ReqSeq || !suggestState.open) return;
    const trLabel = ent.transport || st.shortLabel;
    suggestState.fedStage2 = {
      handle: host.handle,
      transport: trLabel,
      loading: false,
      error: ent.error || ''
    };
    const lowQ = String(sessQuery || '').trim().toLowerCase().replace(/^[@#]+/, '');
    const sessions = Array.isArray(ent.sessions) ? ent.sessions : [];
    const filtered = sessions
      .filter(s => {
        if (!lowQ) return true;
        const hay = [s.alias, s.short_code, s.title, s.workspace_name, s.session_key].filter(Boolean).join(' ').toLowerCase();
        return hay.includes(lowQ);
      })
      .sort((a, b) => getAtSuggestStateRank(a.run_state) - getAtSuggestStateRank(b.run_state));
    suggestState.activeIndex = 0;
    suggestState.items = filtered.map(s => {
      const refSeg = s.alias ? s.alias : (s.short_code ? ('#' + s.short_code) : s.session_key);
      const refLabel = '@' + host.handle + '/' + refSeg;
      const desc = [s.title, s.workspace_name].filter(Boolean).join(' · ');
      return {
        kind: 'fed_session',
        refLabel,
        runState: s.run_state || '',
        tier: s.tier || 'read_only',
        unsafeSoft: !!s.unsafe_soft_cli,
        roleBadge: s.role_badge || '',
        desc,
        insert: refLabel + ' ',
        keepOpen: false
      };
    });
    renderSuggest();
  };

  if (forceRefresh) {
    await runFetch();
  } else {
    fedStage2DebounceTimer = setTimeout(() => { runFetch(); }, 150);
  }
}

async function dispatchDirectCrossHostSend(cmd, { queueIfBusy = false, tier = 'read_only' } = {}) {
  if (!cmd || !cmd.body) return;
  const a = store.active;
  primaryActionInFlight = true;
  store.fed.inlineAlert = null;
  renderFedInlineSlot();
  try {
    const resp = await sendFedMessage({
      target: cmd.target,
      text: cmd.body,
      kind: 'req',
      tier,
      queueIfBusy,
      sourceWtPid: a.boundPid || 0,
      sourceSession: a.conversationId ? ('conv:' + a.conversationId) : ''
    });
    // Preserve draft on failure; clear ONLY on accepted delivery.
    clearDraftLocallyAndRemote(composerInput.value);
    closeSuggest();
    const job = {
      reqId: resp.req_id,
      target: cmd.target,
      hostHandle: cmd.hostHandle,
      state: resp.queued ? 'QUEUED' : (resp.state || 'OPEN'),
      transport: resp.transport || '',
      redactions: resp.redaction_summary || null,
      resultBody: '',
      expanded: false,
      createdAtMs: Date.now(),
      elapsedSec: 0
    };
    store.fed.recentJobs = [job, ...(store.fed.recentJobs || []).filter(j => j.reqId !== job.reqId)].slice(0, 6);
    renderFedInlineSlot();
    showToast(resp.queued ? ('已加入对端队列：' + cmd.target) : ('已发送跨机请求：' + resp.req_id));
  } catch (err) {
    // Draft is preserved untouched in composerInput!
    store.fed.inlineAlert = buildFedErrorRecoveryCard(err, { cmd, target: cmd.target, tier });
    renderFedInlineSlot();
  } finally {
    primaryActionInFlight = false;
  }
}

if (btnSidebarFedPill) {
  btnSidebarFedPill.onclick = e => {
    e.stopPropagation();
    openFedHubEntry();
  };
}
if (btnChatFedBadge) {
  btnChatFedBadge.onclick = e => {
    e.stopPropagation();
    if (store.active.rootConversationId) return;
    openFedExposureForTarget({ conversationId: store.active.conversationId, pid: store.active.boundPid });
  };
}
if (fedTurnBanner) {
  fedTurnBanner.onclick = async e => {
    const btn = e.target.closest('[data-fed-act="takeover"]');
    if (!btn) return;
    await triggerFedForceTakeover({
      wtPid: store.active.boundPid,
      openConfirmDialog,
      showToast,
      store,
      onDone: async () => {
        store.active.activeFedTurn = null;
        renderChatHeader();
        await refreshConversationsList(false);
      }
    });
    renderFedInlineSlot();
  };
}
if (fedAlertSlot) {
  fedAlertSlot.onclick = async e => {
    const apBtn = e.target.closest('[data-fed-ap-act]');
    if (apBtn) {
      await handleFedApprovalAction(apBtn);
      return;
    }

    const alertBtn = e.target.closest('[data-fed-alert-act]');
    if (alertBtn) {
      const act = alertBtn.dataset.fedAlertAct;
      const curAlert = store.fed.inlineAlert;
      if (act === 'dismiss') {
        store.fed.inlineAlert = null;
        renderFedInlineSlot();
      } else if (act === 'reload-page') {
        location.reload();
      } else if (act === 'copy-hook-install') {
        await copyText('iflyterm hook install', '已复制 iflyterm hook install');
      } else if (act === 'focus-composer') {
        composerInput.focus();
      } else if (act === 'open-fed-hub') {
        openFedHubEntry();
      } else if (act === 'queue-busy' && curAlert && curAlert.retryContext && curAlert.retryContext.cmd) {
        await dispatchDirectCrossHostSend(curAlert.retryContext.cmd, { queueIfBusy: true, tier: curAlert.retryContext.tier || 'read_only' });
      } else if (act === 'retry-send' && curAlert && curAlert.retryContext && curAlert.retryContext.cmd) {
        await dispatchDirectCrossHostSend(curAlert.retryContext.cmd, { queueIfBusy: false, tier: curAlert.retryContext.tier || 'read_only' });
      } else if (act === 'retry-readonly' && curAlert && curAlert.retryContext && curAlert.retryContext.cmd) {
        await dispatchDirectCrossHostSend(curAlert.retryContext.cmd, { queueIfBusy: false, tier: 'read_only' });
      }
      return;
    }

    const jobBtn = e.target.closest('[data-fed-job-act]');
    if (jobBtn) {
      if (jobBtn.classList.contains('fed-job-row') && e.target.closest('button, a, input, .fed-job-actions')) {
        return;
      }
      const act = jobBtn.dataset.fedJobAct;
      const reqId = jobBtn.dataset.reqId || '';
      const job = (store.fed.recentJobs || []).find(j => j.reqId === reqId);
      if (act === 'poll') {
        try {
          await pollFedJobRecord(store, reqId);
          renderFedInlineSlot();
        } catch (err) {
          showToast('查询失败：' + err.message);
        }
      } else if (act === 'cancel') {
        try {
          await cancelFedJobRecord(store, reqId);
          renderFedInlineSlot();
          showToast('已取消跨机任务 ' + reqId);
        } catch (err) {
          showToast('取消失败：' + err.message);
        }
      } else if (act === 'copy-result' && job && job.resultBody) {
        await copyText(job.resultBody, '已复制脱敏结果');
      } else if (act === 'toggle-result' && job) {
        job.expanded = !job.expanded;
        renderFedInlineSlot();
      } else if (act === 'redactions' && job) {
        const info = formatFedRedactionsCompact(job.redactions);
        const body = info.items.map(it => '<div class="popover-label">' + escapeHtml(it.label + ' × ' + it.count) + '</div>').join('')
          + '<div class="popover-sep"></div><div class="popover-label">为防二次泄露，此处仅展示脱敏类别与数量，不记录原始明文。</div>';
        openPopover(jobBtn, body);
      } else if (act === 'dismiss-job') {
        store.fed.recentJobs = (store.fed.recentJobs || []).filter(j => j.reqId !== reqId);
        renderFedInlineSlot();
      }
    }
  };
}

// ============================================================================
// Wave 3 Controllers (W3-B Doctor Modal, W3-C Roundtable, W3-D Table Lightbox & Fed M3.5)
// ============================================================================

const rtHeaderPhaseSlot = $('rtHeaderPhaseSlot');
const rtStepperBar = $('rtStepperBar');
const roundtableSeatBar = $('roundtableSeatBar');
const rtQueueStatusSlot = $('rtQueueStatusSlot');
const roundtableSpeakingBar = $('roundtableSpeakingBar');
const roundtableMentionHint = $('roundtableMentionHint');

// --- W3-B: 5-Item One-Click Health Doctor & Self-Heal Modal ---

function openDoctorModal({ autoRefresh = false, returnFocusEl = null } = {}) {
  let closed = false;
  let reqSeq = 0;
  const state = {
    loading: true,
    fixingActionId: '',
    copyingBundle: false,
    error: '',
    unsupported: false,
    report: null,
    fixResults: null,
    expandedIds: new Set(),
    isTempWeb: Boolean(remoteWebState.active),
    omitFooter: true
  };

  let bodyEl = null;
  let footEl = null;
  let headRefreshBtn = null;

  const renderBody = () => {
    if (closed || !bodyEl) return;
    const dialog = modalRoot.querySelector('.doctor-modal-card');
    const activeEl = document.activeElement;
    const hadFocusInBody = !!(activeEl && (bodyEl.contains(activeEl) || (footEl && footEl.contains(activeEl))));
    const prevAct = (hadFocusInBody && activeEl.dataset) ? (activeEl.dataset.docAct || '') : '';
    const prevCheckId = (hadFocusInBody && activeEl.dataset) ? (activeEl.dataset.checkId || '') : '';
    const prevActionId = (hadFocusInBody && activeEl.dataset) ? (activeEl.dataset.actionId || '') : '';

    bodyEl.innerHTML = renderDoctorModalBodyHtml(state);
    if (footEl) {
      footEl.innerHTML = renderDoctorModalFooterHtml(state);
    }
    if (headRefreshBtn) {
      headRefreshBtn.disabled = state.loading || Boolean(state.fixingActionId);
      headRefreshBtn.textContent = state.loading ? '检测中…' : '重新检测';
    }
    if (hadFocusInBody) {
      let nextTarget = null;
      if (prevAct) {
        const scope = dialog || modalRoot;
        if (prevCheckId) nextTarget = scope.querySelector('[data-doc-act="' + prevAct + '"][data-check-id="' + prevCheckId + '"]:not(:disabled)');
        else if (prevActionId) nextTarget = scope.querySelector('[data-doc-act="' + prevAct + '"][data-action-id="' + prevActionId + '"]:not(:disabled)');
        else nextTarget = scope.querySelector('[data-doc-act="' + prevAct + '"]:not(:disabled)');
      }
      if (!nextTarget && dialog) nextTarget = dialog;
      if (nextTarget && typeof nextTarget.focus === 'function') {
        try { nextTarget.focus({ preventScroll: true }); } catch {}
      }
    }
  };

  const runCheck = async (refresh = false) => {
    const seq = ++reqSeq;
    state.loading = true;
    state.error = '';
    if (refresh) state.fixResults = null;
    renderBody();
    try {
      const raw = await fetchDoctor({ refresh });
      if (closed || seq !== reqSeq) return;
      state.unsupported = false;
      state.report = normalizeDoctorReport(raw);
    } catch (err) {
      if (closed || seq !== reqSeq) return;
      const mapped = mapDoctorError(err);
      if (mapped.code === 'unsupported') state.unsupported = true;
      state.error = mapped.message;
    } finally {
      if (!closed && seq === reqSeq) {
        state.loading = false;
        renderBody();
      }
    }
  };

  const executeFix = async (actionIds, { confirmHighImpact = false, busyKey = '' } = {}) => {
    if (state.fixingActionId) return;
    state.fixingActionId = busyKey || (actionIds[0] || 'all_safe');
    state.error = '';
    renderBody();
    try {
      const resp = await runDoctorFix({ actionIds, confirmHighImpact });
      if (closed) return;
      if (resp && resp.report) {
        state.report = normalizeDoctorReport(resp.report);
      }
      state.fixResults = Array.isArray(resp && resp.results) ? resp.results : null;
      const okCnt = (state.fixResults || []).filter(r => r && r.ok).length;
      if (okCnt > 0) showToast('已完成 ' + okCnt + ' 项安全自愈');
    } catch (err) {
      if (closed) return;
      const mapped = mapDoctorError(err);
      state.error = mapped.message;
    } finally {
      if (!closed) {
        state.fixingActionId = '';
        renderBody();
      }
    }
  };

  const handleDoctorActionClick = async e => {
    const btn = e.target.closest('[data-doc-act]');
    if (!btn || btn.disabled) return;
    const act = btn.dataset.docAct;
    if (act === 'close') { closeModal(); return; }
    if (act === 'refresh') { await runCheck(true); return; }
    if (act === 'toggle-detail') {
      const cid = btn.dataset.checkId || '';
      if (!cid) return;
      if (state.expandedIds.has(cid)) state.expandedIds.delete(cid);
      else state.expandedIds.add(cid);
      renderBody();
      return;
    }
    if (act === 'fix-one') {
      const actionId = btn.dataset.actionId || '';
      const risk = btn.dataset.fixRisk || 'safe';
      const label = btn.dataset.fixLabel || '执行修复';
      if (!actionId) return;
      if (risk === 'confirm') {
        const ok = await openConfirmDialog({
          title: '确认执行高影响自愈动作？',
          message: '即将执行「' + label + '」。此操作可能短暂中断本机 Web 守护进程或重建计划任务，不影响已打开的终端进程。确认继续？',
          confirmText: '确认执行',
          cancelText: '取消',
          danger: true
        });
        if (!ok || closed) return;
        await executeFix([actionId], { confirmHighImpact: true, busyKey: actionId });
      } else {
        await executeFix([actionId], { confirmHighImpact: false, busyKey: actionId });
      }
      return;
    }
    if (act === 'fix-all-safe') {
      if (state.isTempWeb) {
        const allowedIds = (state.report && Array.isArray(state.report.checks) ? state.report.checks : [])
          .filter(c => c && c.fixable && c.status !== 'ok' && c.fix_risk !== 'confirm' && c.fix_action_id && isDoctorFixAllowedInMode(c.fix_action_id, { isTempWeb: true }))
          .map(c => c.fix_action_id);
        if (allowedIds.length === 0) {
          showToast('临时公网网页模式下无可自动执行的安全修复项');
          return;
        }
        await executeFix(allowedIds, { confirmHighImpact: false, busyKey: 'all_safe' });
      } else {
        await executeFix(['all_safe'], { confirmHighImpact: false, busyKey: 'all_safe' });
      }
      return;
    }
    if (act === 'copy-bundle') {
      if (state.copyingBundle) return;
      state.copyingBundle = true;
      renderBody();
      try {
        const txt = await fetchDoctorBundle({ format: 'text' });
        if (closed) return;
        await copyText(String(txt || ''), '已复制脱敏诊断报告（已隐藏敏感信息）');
      } catch (err) {
        if (!closed) {
          const mapped = mapDoctorError(err);
          state.error = mapped.message;
        }
      } finally {
        if (!closed) {
          state.copyingBundle = false;
          renderBody();
        }
      }
    }
  };

  openModal({
    title: '系统健康自检与自愈',
    subtitle: '5 项核心链路体检 · 100% 脱敏诊断包',
    cardClass: 'doctor-modal-card',
    footClass: 'doc-modal-foot',
    returnFocusEl,
    bodyHtml: '<div id="doctorModalBody" class="doc-modal-body"></div>',
    footHtml: '<div id="doctorModalFoot" class="doc-modal-foot-inner"></div>',
    onMount() {
      bodyEl = $('doctorModalBody');
      footEl = $('doctorModalFoot');
      const modalHead = modalRoot.querySelector('.doctor-modal-card .modal-head');
      const closeBtn = modalRoot.querySelector('#btnCloseModal');
      if (modalHead && closeBtn) {
        headRefreshBtn = document.createElement('button');
        headRefreshBtn.type = 'button';
        headRefreshBtn.className = 'mini-btn doc-head-refresh-btn';
        headRefreshBtn.textContent = '重新检测';
        headRefreshBtn.onclick = () => runCheck(true);
        modalHead.insertBefore(headRefreshBtn, closeBtn);
      }
      const prevClose = modalRoot._shareClose;
      modalRoot._shareClose = () => {
        closed = true;
        if (typeof prevClose === 'function') prevClose();
      };
      if (bodyEl) bodyEl.onclick = handleDoctorActionClick;
      if (footEl) footEl.onclick = handleDoctorActionClick;
      runCheck(Boolean(autoRefresh));
    }
  });
}

// --- W3-D: Wide Table Dynamic Scroll Shadows & #lightboxRoot Fullscreen Table Viewer ---

function syncTableCardScrollShadow(card) {
  if (!card) return;
  const scrollEl = card.querySelector('.md-table-scroll');
  if (!scrollEl) return;
  const maxScroll = Math.max(0, scrollEl.scrollWidth - scrollEl.clientWidth);
  const isOverflow = maxScroll > 4;
  card.classList.toggle('is-overflow', isOverflow);
  const expandBtn = card.querySelector('.md-table-expand-btn');
  if (expandBtn) {
    const colCnt = Number(card.dataset.tableCols || '0');
    expandBtn.classList.toggle('is-auto-hidden', !(isOverflow || colCnt >= 4));
  }
  const left = scrollEl.scrollLeft;
  card.classList.toggle('has-shadow-left', isOverflow && left > 2);
  card.classList.toggle('has-shadow-right', isOverflow && left < maxScroll - 2);
}

function syncAllTableCards(root = chatMessages) {
  if (!root || !root.querySelectorAll) return;
  root.querySelectorAll('.md-table-card').forEach(card => {
    const scrollEl = card.querySelector('.md-table-scroll');
    if (scrollEl && !scrollEl.dataset.w3ScrollBound) {
      scrollEl.dataset.w3ScrollBound = '1';
      scrollEl.addEventListener('scroll', () => syncTableCardScrollShadow(card), { passive: true });
    }
    syncTableCardScrollShadow(card);
  });
}

window.addEventListener('resize', () => {
  syncAllTableCards(chatMessages);
}, { passive: true });

function downloadBlobFile(blob, filename) {
  if (!blob) return;
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => { try { URL.revokeObjectURL(url); } catch {} }, 4000);
}

function openTableLightbox(cardEl, triggerEl = null) {
  if (!cardEl) return;
  const origTable = cardEl.querySelector('.md-table-scroll table');
  if (!origTable) return;
  const matrix = extractTableMatrixFromEl(origTable);
  const rawMd = cardEl.dataset.tableMd || serializeTableMatrixToMarkdown(matrix.headers, matrix.rows);
  const savedPrev = lightboxState.open ? lightboxPrevFocusEl : (triggerEl || document.activeElement);
  closeLightbox({ restoreFocus: false });

  lightboxPrevFocusEl = savedPrev;
  lightboxState.open = true;
  lightboxState.kind = 'table';

  const rowCnt = matrix.rows.length;
  const colCnt = matrix.headers.length;
  let freezeCol1 = false;

  lightboxRoot.innerHTML = ''
    + '<button type="button" class="lb-close-top" id="lbCloseTop" title="关闭 (Esc)" aria-label="关闭宽表格全屏视图">×</button>'
    + '<div class="lightbox-stage lb-table-stage" id="lbStage">'
      + '<div class="lb-table-sheet" id="lbTableSheet"></div>'
    + '</div>'
    + '<div class="lightbox-bar" id="lbBar">'
      + '<div class="lb-meta">'
        + '<span class="lb-name">宽表格全屏视图</span>'
        + '<span class="lb-dim tabular">' + rowCnt + ' 行 × ' + colCnt + ' 列</span>'
      + '</div>'
      + '<div class="lb-actions">'
        + '<button type="button" class="lb-btn" id="lbTblFreeze" aria-pressed="false" title="冻结第一列方便横向对照">冻结首列</button>'
        + '<button type="button" class="lb-btn" id="lbTblCopyMd">复制 Markdown</button>'
        + '<button type="button" class="lb-btn" id="lbTblExportCsv">导出 CSV</button>'
        + '<button type="button" class="lb-btn primary" id="btnCloseLightbox">关闭</button>'
      + '</div>'
    + '</div>';

  const sheet = lightboxRoot.querySelector('#lbTableSheet');
  if (sheet) {
    const cloned = origTable.cloneNode(true);
    cloned.querySelectorAll('mark.search-mark').forEach(mk => {
      const txt = document.createTextNode(mk.textContent || '');
      mk.replaceWith(txt);
    });
    cloned.normalize();
    cloned.classList.add('lb-wide-table');
    sheet.appendChild(cloned);
  }

  lightboxRoot.classList.remove('hidden');
  bindLightboxFocusTrap();
  lightboxRoot.setAttribute('aria-label', 'Markdown 宽表格全屏查看');

  const stage = lightboxRoot.querySelector('#lbStage');
  if (stage) {
    stage.onclick = ev => {
      if (ev.target === stage) closeLightbox();
    };
  }
  lightboxRoot.querySelector('#lbCloseTop').onclick = () => closeLightbox();
  lightboxRoot.querySelector('#btnCloseLightbox').onclick = () => closeLightbox();
  const freezeBtn = lightboxRoot.querySelector('#lbTblFreeze');
  if (freezeBtn && sheet) {
    freezeBtn.onclick = () => {
      freezeCol1 = !freezeCol1;
      sheet.classList.toggle('is-freeze-col1', freezeCol1);
      freezeBtn.classList.toggle('active', freezeCol1);
      freezeBtn.setAttribute('aria-pressed', freezeCol1 ? 'true' : 'false');
    };
  }
  const copyMdBtn = lightboxRoot.querySelector('#lbTblCopyMd');
  if (copyMdBtn) {
    copyMdBtn.onclick = () => copyText(rawMd, '已复制 Markdown 表格', copyMdBtn);
  }
  const exportCsvBtn = lightboxRoot.querySelector('#lbTblExportCsv');
  if (exportCsvBtn) {
    exportCsvBtn.onclick = () => {
      const csv = '\uFEFF' + serializeTableMatrixToCsv(matrix.headers, matrix.rows);
      const blob = new Blob([csv], { type: 'text/csv;charset=utf-8' });
      const ts = new Date().toISOString().replace(/[:.]/g, '-').slice(0, 19);
      downloadBlobFile(blob, 'iflyterm-table-' + ts + '.csv');
      showToast('已导出 CSV 文件');
    };
  }
}

// --- W3-C: Roundtable 2.0 Group Chat Multi-Model Meeting Room UI ---

const rtInFlightIds = new Set();
const rtPendingGapBackfill = new Map();
const RT_GAP_BACKFILL_MAX_RETRIES = 3;
let rtMentionMode = 'review';
let rtMentionDismissedText = '';
let rtOpenSeq = 0;
let rtHostEpoch = 0;
let rtInterjectDraft = '';
let rtMentionPickerOpen = false;
let rtSelectedSeatId = '';
const rtLastEventSeqById = new Map();
const rtThinkingSinceBySeat = new Map();

function syncClearTabsForEndedRoundtable(rtId, endedStatus = '') {
  const id = String(rtId || '').trim();
  if (!id) return;
  const stUpper = String(endedStatus || '').trim().toUpperCase();
  let changed = false;
  for (const t of (store.tabs || [])) {
    if (!t) continue;
    if (String(t.active_roundtable_id || '') === id) {
      t.in_roundtable = false;
      t.active_roundtable_id = '';
      t.active_roundtable_count = 0;
      t.roundtable_topic = '';
      t.roundtable_round = 0;
      t.roundtable_max_rounds = 0;
      t.roundtable_phase = '';
      t.roundtable_seat_state = '';
      changed = true;
    }
  }
  if (store.active && store.active.activeRoundtableId === id) {
    store.active.inRoundtable = false;
    store.active.activeRoundtableId = '';
    store.active.activeRoundtableCount = 0;
    store.active.roundtableTopic = '';
    store.active.roundtableRound = 0;
    store.active.roundtableMaxRounds = 0;
    store.active.roundtablePhase = '';
    store.active.roundtableSeatState = '';
    changed = true;
  }
  // Remove STOPPED / TIMED_OUT from activeRoundtables; keep DONE so unread emerald banner pops immediately.
  if ((stUpper === 'STOPPED' || stUpper === 'TIMED_OUT') && Array.isArray(store.activeRoundtables)) {
    const nextActive = store.activeRoundtables.filter(r => r && String(r.roundtable_id || '') !== id);
    if (nextActive.length !== store.activeRoundtables.length) {
      store.activeRoundtables = nextActive;
      changed = true;
    }
  }
  if (changed) {
    lastSidebarRtBannerHtml = '';
    renderSidebar();
    if (!pureTermMode && !store.activeRoundtable) renderChatHeader();
  }
}

function openRoundtableHubModal(triggerEl = null) {
  const renderListHtml = (items, loading = false) => {
    const list = Array.isArray(items) ? items : [];
    const activeItems = list.filter(r => {
      const st = String((r && r.status) || '').toUpperCase();
      return st === 'RUNNING' || st === 'CONVERGING';
    });
    const histItems = list.filter(r => {
      const st = String((r && r.status) || '').toUpperCase();
      return st !== 'RUNNING' && st !== 'CONVERGING';
    });
    const renderRow = r => {
      const id = String((r && r.roundtable_id) || '').trim();
      const st = String((r && r.status) || 'RUNNING').toUpperCase();
      const cleanTopic = stripRoundtableMachineNoise((r && r.topic) || '') || '多模型圆桌讨论';
      const curRound = Math.max(1, Number((r && r.current_round) || 1));
      const maxRounds = Math.max(curRound, Number((r && r.max_rounds) || ROUNDTABLE_DEFAULT_ROUNDS));
      const seatCnt = Math.max(0, Number((r && r.seat_count) || (Array.isArray(r && r.seats) ? r.seats.length : 0)));
      const isLive = st === 'RUNNING' || st === 'CONVERGING';
      const statusLabel = st === 'RUNNING'
        ? ('进行中 · 第 ' + curRound + '/' + maxRounds + ' 轮')
        : (st === 'CONVERGING' ? '收敛中' : (st === 'DONE' ? '已达成结论' : (st === 'STOPPED' ? '已停止' : '部分超时')));
      const statusCls = isLive ? 'is-live' : (st === 'DONE' ? 'is-done' : (st === 'STOPPED' ? 'is-stopped' : 'is-warn'));
      const metaParts = ['共 ' + curRound + ' 轮'];
      if (seatCnt > 0) metaParts.push(seatCnt + ' 位成员');
      if (r && r.updated_at_ms) metaParts.push(formatClockWithSeconds(r.updated_at_ms));
      let sumLine = '';
      const sc = r && r.summary_card && typeof r.summary_card === 'object' ? r.summary_card : null;
      if (sc) {
        if (Array.isArray(sc.agreed_items) && sc.agreed_items.length > 0) {
          sumLine = '达成一致 ' + sc.agreed_items.length + ' 项'
            + (Array.isArray(sc.disputed_items) && sc.disputed_items.length > 0 ? (' · 争议待拍板 ' + sc.disputed_items.length + ' 项') : '');
        } else if (Array.isArray(sc.consensus) && sc.consensus.length > 0) {
          sumLine = stripRoundtableMachineNoise(String(sc.consensus[0] || ''));
        }
      } else if (isLive && r && r.speaking_alias) {
        sumLine = '@' + String(r.speaking_alias).replace(/^@+/, '') + ' 正在发言';
      }
      return '<button type="button" class="rt-hub-card' + (isLive ? ' is-live' : '') + '" data-hub-open-rt="' + escapeHtml(id) + '">'
        + '<span class="rt-hub-card-top">'
        + '<span class="rt-hub-card-ico" aria-hidden="true">' + W3_SVG_ROUNDTABLE + '</span>'
        + '<span class="rt-hub-card-title">' + escapeHtml(cleanTopic) + '</span>'
        + '<span class="rt-hub-badge ' + statusCls + ' tabular">' + escapeHtml(statusLabel) + '</span>'
        + '</span>'
        + '<span class="rt-hub-card-meta tabular">' + escapeHtml(metaParts.join(' · ')) + '</span>'
        + (sumLine ? '<span class="rt-hub-card-summary">' + escapeHtml(sumLine) + '</span>' : '')
        + '</button>';
    };

    if (loading && list.length === 0) {
      return '<div class="empty-hint" style="padding:18px">正在加载圆桌会议列表…</div>';
    }
    if (list.length === 0) {
      return '<div class="empty-hint" style="padding:18px">暂无进行中或历史圆桌记录，点击下方按钮发起一场圆桌讨论。</div>';
    }
    let out = '<div class="rt-hub-modal-list">';
    if (activeItems.length > 0) {
      out += '<div class="rt-hub-section-title">进行中的圆桌（' + activeItems.length + '）</div>'
        + activeItems.map(renderRow).join('');
    }
    if (histItems.length > 0) {
      out += '<div class="rt-hub-section-title">历史圆桌回看（' + histItems.length + '）</div>'
        + histItems.map(renderRow).join('');
    }
    out += '</div>';
    return out;
  };

  const initialList = collectRoundtableBannerOverviews();
  openModal({
    title: '圆桌会议列表',
    subtitle: '点击任意场次直接进入会议室或完整回看',
    returnFocusEl: triggerEl || null,
    bodyHtml: '<div id="rtHubModalBody">' + renderListHtml(initialList, true) + '</div>',
    footHtml: '<button type="button" class="btn-secondary" id="btnRtHubClose">关闭</button>'
      + '<button type="button" class="btn-primary" id="btnRtHubNew">发起新圆桌</button>',
    onMount() {
      let closed = false;
      const prevClose = modalRoot._shareClose;
      modalRoot._shareClose = () => {
        closed = true;
        if (typeof prevClose === 'function') prevClose();
      };
      const bodyEl = $('rtHubModalBody');
      const bindClicks = () => {
        if (!bodyEl) return;
        bodyEl.querySelectorAll('[data-hub-open-rt]').forEach(btn => {
          btn.onclick = async () => {
            const rtId = btn.dataset.hubOpenRt || '';
            closeModal();
            if (rtId) await openRoundtableView(rtId);
          };
        });
      };
      bindClicks();
      const closeBtn = $('btnRtHubClose');
      if (closeBtn) closeBtn.onclick = () => closeModal();
      const newBtn = $('btnRtHubNew');
      if (newBtn) {
        newBtn.onclick = () => {
          closeModal();
          openLaunchModal({ isResume: false });
          requestAnimationFrame(() => {
            const rtTab = modalRoot && modalRoot.querySelector('[data-launch-mode="roundtable"]');
            if (rtTab) rtTab.click();
          });
        };
      }
      const reqEpoch = rtHostEpoch;
      fetchRoundtables({ status: 'all', limit: 30 }).then(resp => {
        if (closed || reqEpoch !== rtHostEpoch) return;
        const fresh = Array.isArray(resp && resp.roundtables) ? resp.roundtables : [];
        if (fresh.length > 0) {
          const prevById = new Map((store.roundtables || []).filter(r => r && r.roundtable_id).map(r => [r.roundtable_id, r]));
          store.roundtables = fresh.slice(0, 30).map(item => {
            if (!item || !item.roundtable_id) return item;
            const prev = prevById.get(item.roundtable_id);
            if (prev && Array.isArray(prev.messages) && prev.messages.length > 0 && (!Array.isArray(item.messages) || item.messages.length === 0)) {
              return { ...prev, ...item, messages: prev.messages };
            }
            return item;
          });
          renderSidebarRoundtableBanner();
        }
        if (bodyEl) {
          bodyEl.innerHTML = renderListHtml(collectRoundtableBannerOverviews(), false);
          bindClicks();
        }
      }).catch(() => {
        if (!closed && reqEpoch === rtHostEpoch && bodyEl) {
          bodyEl.innerHTML = renderListHtml(collectRoundtableBannerOverviews(), false);
          bindClicks();
        }
      });
    }
  });
}

function isRoundtableInFlight(id) {
  return Boolean(id && rtInFlightIds.has(String(id)));
}

function clearRoundtableGapBackfill(id) {
  const key = String(id || '').trim();
  if (!key) return;
  const entry = rtPendingGapBackfill.get(key);
  if (entry && entry.timerId) {
    clearTimeout(entry.timerId);
  }
  rtPendingGapBackfill.delete(key);
}

function scheduleRoundtableGapBackfill(id, { immediate = false } = {}) {
  const key = String(id || '').trim();
  if (!key) return;
  let entry = rtPendingGapBackfill.get(key);
  if (!entry) {
    entry = { retries: 0, timerId: null, inFlight: false, needsRetryAfterFlight: false };
    rtPendingGapBackfill.set(key, entry);
  }
  if (entry.inFlight) {
    entry.needsRetryAfterFlight = true;
    return;
  }
  const runBackfill = async () => {
    const curEntry = rtPendingGapBackfill.get(key);
    if (!curEntry) return;
    curEntry.timerId = null;
    if (!store.activeRoundtable || store.activeRoundtable.roundtable_id !== key) {
      clearRoundtableGapBackfill(key);
      return;
    }
    curEntry.inFlight = true;
    curEntry.needsRetryAfterFlight = false;
    const reqEpoch = rtHostEpoch;
    try {
      const resp = await fetchRoundtableDetail(key);
      if (reqEpoch !== rtHostEpoch) {
        clearRoundtableGapBackfill(key);
        return;
      }
      const rt = (resp && resp.roundtable) || resp;
      if (!store.activeRoundtable || store.activeRoundtable.roundtable_id !== key) {
        clearRoundtableGapBackfill(key);
        return;
      }
      const latestTracked = Number(rtLastEventSeqById.get(key) || 0);
      const detailSeq = Number((rt && rt.event_seq) || 0);
      const isStaleDetail = detailSeq > 0 && latestTracked > 0 && detailSeq < latestTracked;
      if (rt && rt.roundtable_id && !isStaleDetail) {
        applyActiveRoundtableSnapshot(rt, { expectedId: key, reqEpoch });
        if (!curEntry.needsRetryAfterFlight) {
          clearRoundtableGapBackfill(key);
          return;
        }
      }
      if ((isStaleDetail || curEntry.needsRetryAfterFlight) && curEntry.retries < RT_GAP_BACKFILL_MAX_RETRIES) {
        curEntry.retries += 1;
        const delayMs = 350 * curEntry.retries;
        curEntry.timerId = setTimeout(runBackfill, delayMs);
      } else {
        clearRoundtableGapBackfill(key);
      }
    } catch {
      if (reqEpoch !== rtHostEpoch) {
        clearRoundtableGapBackfill(key);
        return;
      }
      const e2 = rtPendingGapBackfill.get(key);
      if (e2 && store.activeRoundtable && store.activeRoundtable.roundtable_id === key && e2.retries < RT_GAP_BACKFILL_MAX_RETRIES) {
        e2.retries += 1;
        e2.timerId = setTimeout(runBackfill, 350 * e2.retries);
      } else {
        clearRoundtableGapBackfill(key);
      }
    } finally {
      const e3 = rtPendingGapBackfill.get(key);
      if (e3) e3.inFlight = false;
    }
  };
  if (entry.timerId) {
    clearTimeout(entry.timerId);
    entry.timerId = null;
  }
  if (immediate) {
    runBackfill();
  } else {
    entry.timerId = setTimeout(runBackfill, 250);
  }
}

function recordRoundtableThinkingAnchors(rt) {
  if (!rt || !rt.roundtable_id) return;
  const id = String(rt.roundtable_id);
  const curRound = Math.max(1, Number(rt.current_round || 1));
  const seats = Array.isArray(rt.seats) ? rt.seats : [];
  const activeKeys = new Set();
  const nowMs = Date.now();
  if (String(rt.status || '').toUpperCase() === 'RUNNING') {
    for (const s of seats) {
      if (!s || String(s.state || '').toLowerCase() !== 'thinking') continue;
      const key = id + ':' + curRound + ':' + String(s.seat_id || s.alias || '');
      activeKeys.add(key);
      if (!rtThinkingSinceBySeat.has(key)) {
        const anchor = Number(s.thinking_started_at_ms || 0) || nowMs;
        rtThinkingSinceBySeat.set(key, anchor);
      }
    }
  }
  for (const k of Array.from(rtThinkingSinceBySeat.keys())) {
    if (k.startsWith(id + ':') && !activeKeys.has(k)) {
      rtThinkingSinceBySeat.delete(k);
    }
  }
}

function upsertRoundtableSummary(rt, { reqEpoch = null } = {}) {
  if (reqEpoch !== null && reqEpoch !== rtHostEpoch) return false;
  if (!rt || !rt.roundtable_id) return false;
  const id = String(rt.roundtable_id);
  const incomingSeq = Number(rt.event_seq || 0);
  const prevTracked = Number(rtLastEventSeqById.get(id) || 0);
  if (incomingSeq > 0 && prevTracked > 0 && incomingSeq < prevTracked) {
    return false;
  }
  if (incomingSeq > prevTracked) {
    rtLastEventSeqById.set(id, incomingSeq);
  }
  const list = Array.isArray(store.roundtables) ? store.roundtables.slice() : [];
  const idx = list.findIndex(x => x && x.roundtable_id === id);
  if (idx >= 0) {
    const existing = list[idx];
    const existingSeq = Number(existing.event_seq || 0);
    if (incomingSeq > 0 && existingSeq > 0 && incomingSeq < existingSeq) {
      return false;
    }
    const merged = { ...existing, ...rt };
    if (Array.isArray(existing.messages) && existing.messages.length > 0 && (!Array.isArray(rt.messages) || (incomingSeq > 0 && incomingSeq === existingSeq && rt.messages.length === 0))) {
      merged.messages = existing.messages;
    }
    list[idx] = merged;
  } else {
    list.unshift(rt);
  }
  store.roundtables = list.slice(0, 20);
  const stUpper = String(rt.status || '').toUpperCase();
  if (!Array.isArray(store.activeRoundtables)) store.activeRoundtables = [];
  if (stUpper === 'RUNNING' || stUpper === 'CONVERGING' || stUpper === 'DONE') {
    const aIdx = store.activeRoundtables.findIndex(x => x && x.roundtable_id === id);
    const mergedOv = mergeActiveRoundtableOverview(aIdx >= 0 ? store.activeRoundtables[aIdx] : null, rt);
    if (aIdx >= 0) store.activeRoundtables[aIdx] = mergedOv;
    else store.activeRoundtables.unshift(mergedOv);
  } else if (stUpper === 'STOPPED' || stUpper === 'TIMED_OUT') {
    store.activeRoundtables = store.activeRoundtables.filter(x => x && x.roundtable_id !== id);
  }
  lastSidebarRtBannerHtml = '';
  renderSidebar();
  return true;
}

// Unified monotonic snapshot guard: updates sidebar cache safely and applies to active view
// ONLY if host epoch matches, still viewing expectedId, and snapshot event_seq has not regressed.
function applyActiveRoundtableSnapshot(rt, { expectedId = '', forceDock = false, scrollBottom = false, reqEpoch = null } = {}) {
  if (reqEpoch !== null && reqEpoch !== rtHostEpoch) return false;
  if (!rt || !rt.roundtable_id) return false;
  const id = String(rt.roundtable_id);
  const targetId = String(expectedId || id);
  const incomingSeq = Number(rt.event_seq || 0);
  const latestTracked = Number(rtLastEventSeqById.get(id) || 0);
  if (incomingSeq > 0 && latestTracked > 0 && incomingSeq < latestTracked) {
    return false;
  }
  const accepted = upsertRoundtableSummary(rt, { reqEpoch });
  if (!accepted) return false;
  if (!store.activeRoundtable || store.activeRoundtable.roundtable_id !== targetId || id !== targetId) {
    return false;
  }
  const activeSeq = Number(store.activeRoundtable.event_seq || 0);
  if (incomingSeq > 0 && activeSeq > 0 && incomingSeq < activeSeq) {
    return false;
  }
  store.activeRoundtable = rt;
  if (String(rt.status || '').toUpperCase() === 'DONE') {
    markRoundtableSummarySeen(store, id, rt.updated_at_ms);
    lastSidebarRtBannerHtml = '';
    renderSidebarRoundtableBanner();
  }
  const rtStatusUpper = String(rt.status || '').toUpperCase();
  if (rtStatusUpper === 'DONE' || rtStatusUpper === 'STOPPED' || rtStatusUpper === 'TIMED_OUT') {
    syncClearTabsForEndedRoundtable(id, rtStatusUpper);
  }
  renderRoundtableBars({ forceDock });
  renderRoundtableStreamDom();
  if (scrollBottom) scrollToBottom();
  return true;
}

function buildRoundtableStreamSig(rt, isDark) {
  const seatsSig = Array.isArray(rt.seats)
    ? rt.seats.map(s => s ? (String(s.seat_id || '') + ':' + String(s.state || '') + ':' + Number(s.speak_order || 0) + ':' + String(s.error_reason || '')) : '').join(',')
    : '';
  const queueSig = Array.isArray(rt.speak_queue) ? rt.speak_queue.join(',') : '';
  const sum = rt.summary_card;
  const sumSig = sum
    ? ('S:' + (Array.isArray(sum.consensus) ? sum.consensus.length : 0)
      + ':' + (Array.isArray(sum.dissents) ? sum.dissents.length : 0)
      + ':' + (Array.isArray(sum.divergences) ? sum.divergences.length : 0)
      + ':' + (Array.isArray(sum.vote_tally) ? sum.vote_tally.length : 0)
      + ':' + (Array.isArray(sum.agreed_items) ? sum.agreed_items.length : 0)
      + ':' + (Array.isArray(sum.disputed_items) ? sum.disputed_items.length : 0)
      + ':' + (Array.isArray(sum.rejected_items) ? sum.rejected_items.length : 0)
      + ':' + (Array.isArray(sum.decisions_needed)
        ? sum.decisions_needed.length
        : (Array.isArray(sum.decisions_for_user) ? sum.decisions_for_user.length : 0)))
    : 'N';
  return 'rt3|' + rt.roundtable_id
    + '|' + String(rt.status || '')
    + '|' + String(rt.round_phase || '')
    + '|' + Number(rt.current_round || 1)
    + '|' + Number(rt.interject_count || 0)
    + '|' + Number(rt.event_seq || 0)
    + '|' + Number(rt.updated_at_ms || 0)
    + '|' + String(rt.active_speaker_seat_id || '')
    + '|' + queueSig
    + '|' + (Array.isArray(rt.vote_proposals) ? rt.vote_proposals.length : 0)
    + '|' + rtSelectedSeatId
    + '|' + (isDark ? 'D' : 'L')
    + '|' + (Array.isArray(rt.messages) ? rt.messages.length : 0)
    + '|' + seatsSig
    + '|' + sumSig;
}

function renderRoundtableStreamDom() {
  const rt = store.activeRoundtable;
  if (!rt || !rt.roundtable_id) return;
  recordRoundtableThinkingAnchors(rt);
  const isDark = isCurrentDocDark();
  const sig = buildRoundtableStreamSig(rt, isDark);
  if (chatMessages.dataset.mode !== 'roundtable' || chatMessages.dataset.rtSig !== sig) {
    const keepBottom = isNearBottom();
    const prevTop = chatMessages.scrollTop;
    const html = renderRoundtableMessagesHtml(rt, {
      isDark,
      isRemoteWeb: Boolean(remoteWebState.active),
      thinkingSinceBySeat: rtThinkingSinceBySeat,
      selectedSeatId: rtSelectedSeatId,
      includeQueueBar: false
    });
    chatMessages.innerHTML = html;
    chatMessages.dataset.mode = 'roundtable';
    chatMessages.dataset.rtSig = sig;
    syncAllSequenceCards();
    syncAllTableCards();
    if (keepBottom) scrollToBottom();
    else {
      chatMessages.scrollTop = prevTop;
      updateScrollFab(!isNearBottom());
    }
  } else if (isChatMessagesVisible()) {
    updateScrollFab(!isNearBottom());
  }
  syncTimerCountdownTicker();
}

function syncRoundtableInterjectInputSizing(ta) {
  if (!ta) return;
  ta.style.height = 'auto';
  ta.style.height = Math.min(112, Math.max(36, ta.scrollHeight)) + 'px';
}

function updateRoundtableSendButtonState() {
  const rt = store.activeRoundtable;
  if (!rt || !roundtableSpeakingBar) return;
  const sendBtn = roundtableSpeakingBar.querySelector('#btnRtInterjectSend');
  if (!sendBtn) return;
  const guard = getRoundtableInterjectGuard(rt, { isRemoteWeb: Boolean(remoteWebState.active) });
  const disabled = !guard.canSend || isRoundtableInFlight(rt.roundtable_id) || !rtInterjectDraft.trim();
  sendBtn.disabled = disabled;
  sendBtn.classList.toggle('disabled', disabled);
}

function insertRoundtableSeatMention(alias) {
  const clean = String(alias || '').replace(/^@+/, '').trim();
  if (!clean) return;
  const token = '@' + clean + ' ';
  const ta = roundtableSpeakingBar ? roundtableSpeakingBar.querySelector('#rtInterjectInput') : null;
  if (ta) {
    const curVal = String(ta.value || '');
    const start = typeof ta.selectionStart === 'number' ? ta.selectionStart : curVal.length;
    const end = typeof ta.selectionEnd === 'number' ? ta.selectionEnd : curVal.length;
    let before = curVal.slice(0, start);
    const after = curVal.slice(end);
    // Replace a lone trailing '@' just typed by the user
    if (/(?:^|\s)@$/.test(before)) {
      before = before.replace(/@$/, '');
    } else if (before && !/\s$/.test(before)) {
      before += ' ';
    }
    const nextVal = before + token + after;
    ta.value = nextVal;
    rtInterjectDraft = nextVal;
    const caret = before.length + token.length;
    rtMentionPickerOpen = false;
    renderRoundtableBars();
    ta.focus();
    try { ta.setSelectionRange(caret, caret); } catch { /* noop */ }
    syncRoundtableInterjectInputSizing(ta);
    updateRoundtableSendButtonState();
  } else {
    rtInterjectDraft = (rtInterjectDraft ? (rtInterjectDraft.trimEnd() + ' ') : '') + token;
    rtMentionPickerOpen = false;
    renderRoundtableBars();
  }
}

function patchRoundtableDockInPlace(rt, { isRemoteWeb = false } = {}) {
  if (!roundtableSpeakingBar || !rt || !rt.roundtable_id) return;
  const rtId = String(rt.roundtable_id);
  const existingDock = roundtableSpeakingBar.querySelector('.rt-bottom-dock');
  const existingTa = roundtableSpeakingBar.querySelector('#rtInterjectInput');
  const mountedId = existingDock ? String(existingDock.dataset.rtDockId || '') : '';

  // Mount full dock skeleton ONLY on first mount or roundtable switch so #rtInterjectInput is never destroyed during IME.
  if (!existingDock || !existingTa || mountedId !== rtId) {
    const dockHtml = renderRoundtableSpeakingBarHtml(rt, {
      nowMs: Date.now(),
      isRemoteWeb,
      draft: rtInterjectDraft,
      sending: isRoundtableInFlight(rtId),
      mentionOpen: rtMentionPickerOpen
    });
    roundtableSpeakingBar.innerHTML = dockHtml;
    roundtableSpeakingBar.dataset.rtDockId = rtId;
    roundtableSpeakingBar.classList.toggle('hidden', !dockHtml);
    const mountedTa = roundtableSpeakingBar.querySelector('#rtInterjectInput');
    if (mountedTa) syncRoundtableInterjectInputSizing(mountedTa);
    return;
  }

  // Same roundtable: patch only slot containers & attributes in-place, preserving #rtInterjectInput DOM node and IME state.
  const guard = getRoundtableInterjectGuard(rt, { isRemoteWeb });
  existingDock.dataset.rtInterjectMode = guard.mode;

  const ctrlSlot = existingDock.querySelector('[data-rt-slot="ctrl"]');
  if (ctrlSlot) {
    const nextCtrlHtml = renderRoundtableDockCtrlHtml(rt, { nowMs: Date.now(), isRemoteWeb });
    if (ctrlSlot.dataset.sig !== nextCtrlHtml) {
      ctrlSlot.innerHTML = nextCtrlHtml;
      ctrlSlot.dataset.sig = nextCtrlHtml;
    }
  }

  const noticeSlot = existingDock.querySelector('[data-rt-slot="notice"]');
  if (noticeSlot) {
    const nextNoticeHtml = renderRoundtableDockNoticeHtml(rt, { isRemoteWeb });
    if (noticeSlot.dataset.sig !== nextNoticeHtml) {
      noticeSlot.innerHTML = nextNoticeHtml;
      noticeSlot.dataset.sig = nextNoticeHtml;
    }
    noticeSlot.classList.toggle('hidden', !nextNoticeHtml);
  }

  const mentionSlot = existingDock.querySelector('[data-rt-slot="mention"]');
  if (mentionSlot) {
    const nextMentionHtml = renderRoundtableDockMentionPickerHtml(rt, { mentionOpen: rtMentionPickerOpen });
    if (mentionSlot.dataset.sig !== nextMentionHtml) {
      mentionSlot.innerHTML = nextMentionHtml;
      mentionSlot.dataset.sig = nextMentionHtml;
    }
  }

  const box = existingDock.querySelector('.rt-interject-box');
  if (box) box.classList.toggle('is-disabled', !guard.canSend);

  const atBtn = existingDock.querySelector('.rt-at-btn');
  if (atBtn) atBtn.disabled = !guard.canSend;

  if (existingTa.disabled !== !guard.canSend) existingTa.disabled = !guard.canSend;
  if (existingTa.placeholder !== guard.placeholder) existingTa.placeholder = guard.placeholder;
  rtInterjectDraft = existingTa.value;

  const sendBtn = existingDock.querySelector('#btnRtInterjectSend');
  if (sendBtn) {
    const disabled = !guard.canSend || isRoundtableInFlight(rtId) || !rtInterjectDraft.trim();
    sendBtn.disabled = disabled;
    sendBtn.classList.toggle('disabled', disabled);
    if (sendBtn.title !== guard.sendLabel) sendBtn.title = guard.sendLabel;
    if (sendBtn.getAttribute('aria-label') !== guard.sendLabel) sendBtn.setAttribute('aria-label', guard.sendLabel);
  }
  roundtableSpeakingBar.classList.remove('hidden');
}

function renderRoundtableBars({ forceDock = false } = {}) {
  const rt = store.activeRoundtable;
  const active = Boolean(rt && rt.roundtable_id);
  const isRemoteWeb = Boolean(remoteWebState.active);
  if (rtStepperBar) {
    const stepHtml = active ? renderRoundtableStepperHtml(rt) : '';
    if (rtStepperBar.dataset.rtStepSig !== stepHtml) {
      rtStepperBar.innerHTML = stepHtml;
      rtStepperBar.dataset.rtStepSig = stepHtml;
    }
    rtStepperBar.classList.toggle('hidden', !stepHtml);
  }
  if (roundtableSeatBar) {
    const seatHtml = active
      ? renderRoundtableSeatBarHtml(rt, { nowMs: Date.now(), selectedSeatId: rtSelectedSeatId })
      : '';
    if (roundtableSeatBar.dataset.rtSeatSig !== seatHtml) {
      roundtableSeatBar.innerHTML = seatHtml;
      roundtableSeatBar.dataset.rtSeatSig = seatHtml;
    }
    roundtableSeatBar.classList.toggle('hidden', !seatHtml);
  }
  if (rtQueueStatusSlot) {
    const queueHtml = active ? renderRoundtableQueueStatusBarHtml(rt) : '';
    if (rtQueueStatusSlot.dataset.rtQueueSig !== queueHtml) {
      rtQueueStatusSlot.innerHTML = queueHtml;
      rtQueueStatusSlot.dataset.rtQueueSig = queueHtml;
    }
    rtQueueStatusSlot.classList.toggle('hidden', !queueHtml);
  }
  if (roundtableSpeakingBar) {
    if (!active) {
      roundtableSpeakingBar.innerHTML = '';
      roundtableSpeakingBar.classList.add('hidden');
      delete roundtableSpeakingBar.dataset.rtDockId;
    } else {
      if (forceDock) {
        // Clear slot sig caches to ensure in-place slots refresh immediately without recreating #rtInterjectInput.
        roundtableSpeakingBar.querySelectorAll('[data-rt-slot]').forEach(el => { delete el.dataset.sig; });
      }
      patchRoundtableDockInPlace(rt, { isRemoteWeb });
    }
  }
  if (active) {
    renderChatHeader();
  }
  syncTimerCountdownTicker();
}

async function openRoundtableFromCard(roundtableId, fallbackProtoKey = '') {
  const id = String(roundtableId || '').trim();
  if (!id) return;
  const res = await openRoundtableView(id, null, { fallbackProtoKey });
  if (res && res.notFound && fallbackProtoKey) {
    if (!store.ui.expandedProtocols) store.ui.expandedProtocols = new Set();
    if (!store.ui.expandedRoundtableMsgs) store.ui.expandedRoundtableMsgs = new Set();
    store.ui.expandedProtocols.add(fallbackProtoKey);
    store.ui.expandedRoundtableMsgs.add(fallbackProtoKey);
    renderMessages({ preserveScroll: true });
  }
}

async function openRoundtableView(roundtableId, initialRt = null, { fallbackProtoKey = '' } = {}) {
  const id = String(roundtableId || '').trim();
  if (!id) return { ok: false, notFound: false };
  const seq = ++rtOpenSeq;
  const reqEpoch = rtHostEpoch;
  const prevId = String((store.activeRoundtable && store.activeRoundtable.roundtable_id) || '');
  if (prevId && prevId !== id) {
    clearRoundtableGapBackfill(prevId);
  }
  cleanupVoiceTransientOnSessionChange({ clearUndo: true });
  exitPureTerminalMode();
  closePopover();
  rtInterjectDraft = '';
  rtMentionPickerOpen = false;
  rtSelectedSeatId = '';
  if (initialRt && initialRt.roundtable_id === id) {
    store.activeRoundtable = initialRt;
  } else {
    const found = (store.roundtables || []).find(r => r && r.roundtable_id === id)
      || (store.activeRoundtables || []).find(r => r && r.roundtable_id === id)
      || { roundtable_id: id, topic: '正在加载圆桌…', seats: [], messages: [] };
    store.activeRoundtable = found;
  }
  if (String((store.activeRoundtable && store.activeRoundtable.status) || '').toUpperCase() === 'DONE') {
    markRoundtableSummarySeen(store, id, store.activeRoundtable.updated_at_ms);
    lastSidebarRtBannerHtml = '';
  }
  recordRoundtableThinkingAnchors(store.activeRoundtable);
  document.body.classList.add('mobile-chat-open');
  renderSidebar();
  renderChatHeader();
  renderPendingCards();
  renderFooterMode();
  renderRoundtableBars({ forceDock: true });
  renderRoundtableStreamDom();
  try {
    const resp = await fetchRoundtableDetail(id);
    if (seq !== rtOpenSeq || reqEpoch !== rtHostEpoch) return { ok: false, notFound: false };
    const rt = (resp && resp.roundtable) || resp;
    if (rt && rt.roundtable_id) {
      applyActiveRoundtableSnapshot(rt, { expectedId: id, reqEpoch });
      return { ok: true, notFound: false };
    }
    return { ok: true, notFound: false };
  } catch (err) {
    if (seq === rtOpenSeq && reqEpoch === rtHostEpoch) {
      const isNotFound = Number(err && err.status) === 404;
      if (isNotFound && fallbackProtoKey) {
        exitRoundtableView({ skipRender: false });
        showToast('该圆桌记录已过期或不存在，已为你就地展开圆桌消息');
        return { ok: false, notFound: true };
      }
      showToast('加载圆桌详情失败：' + (err && err.message ? err.message : '请求失败'));
      return { ok: false, notFound: isNotFound };
    }
    return { ok: false, notFound: false };
  }
}

function exitRoundtableView({ skipRender = false } = {}) {
  rtOpenSeq++;
  if (!store.activeRoundtable) return;
  const oldId = String(store.activeRoundtable.roundtable_id || '');
  store.activeRoundtable = null;
  rtInterjectDraft = '';
  rtMentionPickerOpen = false;
  rtSelectedSeatId = '';
  if (oldId) {
    clearRoundtableGapBackfill(oldId);
    for (const k of Array.from(rtThinkingSinceBySeat.keys())) {
      if (k.startsWith(oldId + ':')) rtThinkingSinceBySeat.delete(k);
    }
  }
  delete chatMessages.dataset.rtSig;
  if (rtHeaderPhaseSlot) {
    rtHeaderPhaseSlot.innerHTML = '';
    rtHeaderPhaseSlot.classList.add('hidden');
  }
  if (rtStepperBar) {
    rtStepperBar.innerHTML = '';
    rtStepperBar.classList.add('hidden');
    delete rtStepperBar.dataset.rtStepSig;
  }
  if (roundtableSeatBar) {
    roundtableSeatBar.innerHTML = '';
    roundtableSeatBar.classList.add('hidden');
    delete roundtableSeatBar.dataset.rtSeatSig;
  }
  if (rtQueueStatusSlot) {
    rtQueueStatusSlot.innerHTML = '';
    rtQueueStatusSlot.classList.add('hidden');
    delete rtQueueStatusSlot.dataset.rtQueueSig;
  }
  if (roundtableSpeakingBar) {
    roundtableSpeakingBar.innerHTML = '';
    roundtableSpeakingBar.classList.add('hidden');
    delete roundtableSpeakingBar.dataset.rtDockId;
  }
  if (!skipRender) {
    renderSidebar();
    renderChatHeader();
    renderPendingCards();
    renderFooterMode();
    renderMessages({ preserveScroll: false });
  }
  syncTimerCountdownTicker();
}

async function submitRoundtableInterject({
  overrideContent = null,
  overrideTargetSeats = null,
  overrideTriggerRound = null,
  fallbackNextOn404 = false
} = {}) {
  const rt = store.activeRoundtable;
  if (!rt || !rt.roundtable_id) return;
  const reqRtId = String(rt.roundtable_id);
  if (isRoundtableInFlight(reqRtId)) return;
  const isRemoteWeb = Boolean(remoteWebState.active);
  const guard = getRoundtableInterjectGuard(rt, { isRemoteWeb });
  if (!guard.canSend) {
    showToast(guard.reason || '当前阶段暂不允许插话');
    return;
  }
  const ta = roundtableSpeakingBar ? roundtableSpeakingBar.querySelector('#rtInterjectInput') : null;
  const rawContent = overrideContent !== null
    ? String(overrideContent)
    : String(ta ? ta.value : rtInterjectDraft);
  const content = rawContent.trim();
  if (!content) {
    showToast('请输入要发送到群里的内容');
    if (ta) ta.focus();
    return;
  }
  const byteLen = new TextEncoder().encode(content).length;
  if (byteLen > ROUNDTABLE_INTERJECT_MAX_BYTES) {
    showToast('插话内容超出 4096 字节上限，请精简后再发送');
    return;
  }
  const triggerRound = overrideTriggerRound !== null
    ? (guard.triggerRound && Boolean(overrideTriggerRound))
    : guard.triggerRound;
  const targetSeats = Array.isArray(overrideTargetSeats)
    ? overrideTargetSeats
    : extractRoundtableTargetSeats(content, rt.seats || []);

  rtInFlightIds.add(reqRtId);
  rtMentionPickerOpen = false;
  renderRoundtableBars();
  const reqEpoch = rtHostEpoch;
  try {
    const resp = await interjectRoundtable(reqRtId, {
      content,
      targetSeats,
      triggerRound,
      autoConverge: !isRemoteWeb
    });
    if (reqEpoch !== rtHostEpoch) return;
    const stillSameRt = Boolean(store.activeRoundtable && store.activeRoundtable.roundtable_id === reqRtId);
    if (overrideContent === null && stillSameRt) {
      rtInterjectDraft = '';
      const curTa = roundtableSpeakingBar ? roundtableSpeakingBar.querySelector('#rtInterjectInput') : null;
      if (curTa) {
        curTa.value = '';
        syncRoundtableInterjectInputSizing(curTa);
      }
    }
    const nextRt = (resp && resp.roundtable) || null;
    if (nextRt && nextRt.roundtable_id) {
      applyActiveRoundtableSnapshot(nextRt, { expectedId: reqRtId, forceDock: true, scrollBottom: true, reqEpoch });
    } else if (resp && resp.message && stillSameRt) {
      const msgs = Array.isArray(store.activeRoundtable.messages) ? store.activeRoundtable.messages.slice() : [];
      if (!msgs.some(m => m && m.msg_id && m.msg_id === resp.message.msg_id)) {
        msgs.push(resp.message);
      }
      store.activeRoundtable = { ...store.activeRoundtable, messages: msgs, updated_at_ms: Date.now() };
      renderRoundtableBars({ forceDock: true });
      renderRoundtableStreamDom();
      scrollToBottom();
    }
    if (stillSameRt) {
      if (triggerRound) {
        const targetTip = targetSeats.length > 0 ? ('已向 @' + targetSeats.join('、@') + ' 发起追问') : '已发送插话并开启新一轮讨论';
        showToast(targetTip);
      } else {
        showToast('已将补充内容发送到群聊');
      }
    }
  } catch (err) {
    if (reqEpoch !== rtHostEpoch) return;
    if (fallbackNextOn404 && Number(err && err.status) === 404 && !isRoundtableBusinessNotFound(err)) {
      try {
        const resp = await advanceRoundtableNext(reqRtId);
        if (reqEpoch !== rtHostEpoch) return;
        const nextRt = (resp && resp.roundtable) || resp;
        if (nextRt && nextRt.roundtable_id) {
          applyActiveRoundtableSnapshot(nextRt, { expectedId: reqRtId, forceDock: true, reqEpoch });
        }
        if (store.activeRoundtable && store.activeRoundtable.roundtable_id === reqRtId) {
          showToast('已进入下一轮互评');
        }
        return;
      } catch (nextErr) {
        if (reqEpoch === rtHostEpoch && store.activeRoundtable && store.activeRoundtable.roundtable_id === reqRtId) {
          showToast('推进下一轮失败：' + (nextErr && nextErr.message ? nextErr.message : '请求失败'));
        }
        return;
      }
    }
    if (store.activeRoundtable && store.activeRoundtable.roundtable_id === reqRtId) {
      const mapped = mapRoundtableInterjectError(err);
      showToast(mapped.message);
    }
  } finally {
    rtInFlightIds.delete(reqRtId);
    if (reqEpoch === rtHostEpoch && store.activeRoundtable && store.activeRoundtable.roundtable_id === reqRtId) {
      renderRoundtableBars();
    }
  }
}

async function handleRoundtableDecisionAction(decisionAct, triggerEl = null) {
  const rt = store.activeRoundtable;
  if (!rt || !rt.roundtable_id) return;
  const topic = stripRoundtableMachineNoise((triggerEl && triggerEl.dataset && triggerEl.dataset.proposalTopic) || rt.topic || '') || '该争议议案';
  const rawTargets = (triggerEl && triggerEl.dataset && triggerEl.dataset.targetAliases) || '';
  const targetAliases = rawTargets.split(',').map(s => s.replace(/^@+/, '').trim()).filter(Boolean);
  const prefillInterject = (text, toastMsg) => {
    rtInterjectDraft = text;
    const ta = roundtableSpeakingBar ? roundtableSpeakingBar.querySelector('#rtInterjectInput') : null;
    if (ta && !ta.disabled) {
      ta.value = text;
      syncRoundtableInterjectInputSizing(ta);
      updateRoundtableSendButtonState();
      ta.focus();
      try { ta.setSelectionRange(text.length, text.length); } catch { /* noop */ }
      if (toastMsg) showToast(toastMsg);
      return true;
    }
    return false;
  };

  if (decisionAct === 'adopt') {
    const adoptText = '【圆桌拍板采纳】关于「' + topic + '」：采纳多数意见，按此结论执行。';
    exitRoundtableView({ skipRender: false });
    const canFillComposer = Boolean(
      composerInput
      && composerWrap
      && !composerWrap.classList.contains('hidden')
      && store.active.boundPid > 0
      && !store.active.rootConversationId
    );
    if (canFillComposer) {
      composerInput.value = adoptText;
      autoGrowComposer();
      updateComposerButtons();
      composerInput.focus();
      scheduleDraftSync();
      showToast('已将拍板结论填入主会话输入框，发送即可执行');
    } else {
      await copyText(adoptText, '已复制拍板结论，可粘贴到在线会话执行', triggerEl);
    }
    return;
  }

  if (decisionAct === 'followup') {
    if (remoteWebState.active) {
      showToast('公网临时网页仅支持只读查看，定向追问请在桌面端或手机 App 操作');
      return;
    }
    const mentionPrefix = targetAliases.length > 0 ? (targetAliases.map(a => '@' + a).join(' ') + ' ') : '';
    const prompt = mentionPrefix + '针对争议项「' + topic + '」，请补充关键论据与可落地折中方案：';
    if (!prefillInterject(prompt, '已在底栏预填分歧追问，补充细节后即可发送')) {
      await copyText(prompt, '已复制分歧追问草稿', triggerEl);
    }
    return;
  }

  if (decisionAct === 'reject') {
    const rejectText = '【圆桌拍板否决】关于「' + topic + '」：暂不采纳此方案，请按其余达成一致项推进。';
    if (remoteWebState.active) {
      await copyText(rejectText, '已复制否决决定文本', triggerEl);
      return;
    }
    if (!prefillInterject(rejectText, '已在底栏预填否决决定，发送即可写入圆桌纪要')) {
      await copyText(rejectText, '已复制否决决定文本', triggerEl);
    }
  }
}

async function handleRoundtableAction(act, triggerEl = null) {
  const rt = store.activeRoundtable;
  if (!rt || !rt.roundtable_id) return;
  const id = rt.roundtable_id;

  if (act === 'exit') {
    exitRoundtableView({ skipRender: false });
    return;
  }
  if (act === 'filter-seat') {
    const seatId = (triggerEl && triggerEl.dataset && (triggerEl.dataset.seatId || triggerEl.dataset.seatAlias)) || '';
    if (!seatId) return;
    rtSelectedSeatId = (rtSelectedSeatId === seatId) ? '' : seatId;
    renderRoundtableBars();
    renderRoundtableStreamDom();
    return;
  }
  if (act === 'clear-seat-filter') {
    if (!rtSelectedSeatId) return;
    rtSelectedSeatId = '';
    renderRoundtableBars();
    renderRoundtableStreamDom();
    return;
  }
  if (act === 'copy-full-minutes') {
    const md = buildRoundtableFullMinutesMarkdown(rt);
    if (!md) {
      showToast('暂无可复制的圆桌完整纪要');
      return;
    }
    await copyText(md, '已复制完整圆桌纪要 Markdown', triggerEl);
    return;
  }
  if (act === 'toggle-mention-picker') {
    rtMentionPickerOpen = !rtMentionPickerOpen;
    renderRoundtableBars({ forceDock: true });
    return;
  }
  if (act === 'pick-mention') {
    const alias = (triggerEl && triggerEl.dataset && triggerEl.dataset.seatAlias) || '';
    insertRoundtableSeatMention(alias);
    return;
  }
  if (act === 'mention-seat') {
    const seatId = (triggerEl && triggerEl.dataset && triggerEl.dataset.seatId) || '';
    const alias = (triggerEl && triggerEl.dataset && triggerEl.dataset.seatAlias) || '';
    const seats = Array.isArray(rt.seats) ? rt.seats : [];
    const seat = seats.find(s => s && ((seatId && s.seat_id === seatId) || (alias && (s.alias === alias || s.short_code === alias)))) || null;
    const mentionName = (seat && (seat.alias || seat.short_code || seat.seat_id)) || alias;
    if (mentionName) {
      insertRoundtableSeatMention(mentionName);
    }
    return;
  }
  if (act === 'send-interject') {
    await submitRoundtableInterject();
    return;
  }
  if (act === 'copy-summary') {
    const md = buildRoundtableSummaryMarkdown(rt);
    if (!md) {
      showToast('暂无可复制的圆桌结论');
      return;
    }
    await copyText(md, '已复制圆桌讨论结论 Markdown', triggerEl);
    return;
  }
  if (act === 'adopt-summary') {
    const draft = buildRoundtableAdoptDraft(rt);
    if (!draft) {
      showToast('暂无可采纳的圆桌共识摘要');
      return;
    }
    exitRoundtableView({ skipRender: false });
    const canFillComposer = Boolean(
      composerInput
      && composerWrap
      && !composerWrap.classList.contains('hidden')
      && store.active.boundPid > 0
      && !store.active.rootConversationId
    );
    if (canFillComposer) {
      composerInput.value = draft;
      autoGrowComposer();
      updateComposerButtons();
      composerInput.focus();
      scheduleDraftSync();
      showToast('已将圆桌共识填入输入框，确认后即可派发执行');
    } else {
      await copyText(draft, '已复制圆桌共识，请切换到在线会话粘贴执行');
    }
    return;
  }
  if (act === 'followup-seat') {
    const seatId = (triggerEl && triggerEl.dataset && triggerEl.dataset.seatId) || '';
    const alias = (triggerEl && triggerEl.dataset && triggerEl.dataset.seatAlias) || '';
    const seats = Array.isArray(rt.seats) ? rt.seats : [];
    const seat = seats.find(s => s && ((seatId && s.seat_id === seatId) || (alias && s.alias === alias))) || null;
    const targetSeatId = (seat && seat.seat_id) || seatId || alias;
    const targetName = (seat && (seat.alias || seat.seat_id)) || alias || seatId;
    if (!targetSeatId) return;
    if (remoteWebState.active) {
      showToast('公网临时网页仅支持只读查看，定向追问请在桌面端或手机 App 操作');
      return;
    }
    const guard = getRoundtableInterjectGuard(rt, { isRemoteWeb: false });
    if (!guard.canSend || !guard.triggerRound) {
      showToast(guard.reason || '当前状态暂不可发起定向追问');
      return;
    }
    await submitRoundtableInterject({
      overrideContent: '请 @' + targetName + ' 就本轮议题补充你的观点与建议',
      overrideTargetSeats: [targetSeatId],
      overrideTriggerRound: true
    });
    return;
  }
  if (act === 'retry-seat') {
    const seatId = (triggerEl && triggerEl.dataset && triggerEl.dataset.seatId) || '';
    const alias = (triggerEl && triggerEl.dataset && triggerEl.dataset.seatAlias) || '';
    const seats = Array.isArray(rt.seats) ? rt.seats : [];
    const seat = seats.find(s => s && ((seatId && s.seat_id === seatId) || (alias && s.alias === alias))) || null;
    const selector = (seat && seat.seat_id) || seatId || alias;
    const targetName = (seat && (seat.alias || seat.seat_id)) || alias || seatId;
    if (!selector) return;
    if (remoteWebState.active) {
      showToast('公网临时网页会话不支持单席重试派发，请在桌面端或手机 App 操作');
      return;
    }
    const curStatus = String(rt.status || '').toUpperCase();
    if (curStatus === 'CONVERGING') {
      showToast('圆桌正在汇总共识与分歧，请稍候完成后再操作');
      return;
    }
    if (curStatus === 'DONE') {
      await handleRoundtableAction('followup-seat', triggerEl);
      return;
    }
    if (isRoundtableInFlight(id)) return;
    rtInFlightIds.add(id);
    renderRoundtableBars();
    const reqEpoch = rtHostEpoch;
    let fallbackFollowup = false;
    try {
      const resp = await retryRoundtableSeat(id, selector);
      if (reqEpoch !== rtHostEpoch) return;
      const nextRt = (resp && resp.roundtable) || resp;
      if (nextRt && nextRt.roundtable_id) {
        applyActiveRoundtableSnapshot(nextRt, { expectedId: id, forceDock: true, reqEpoch });
      }
      if (store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
        showToast('已重新向 @' + targetName + ' 派发本轮发言指令');
      }
    } catch (err) {
      if (reqEpoch !== rtHostEpoch) return;
      if (Number(err && err.status) === 404 && !isRoundtableBusinessNotFound(err)) {
        const guard = getRoundtableInterjectGuard(rt, { isRemoteWeb: false });
        if (guard.canSend && guard.triggerRound) {
          fallbackFollowup = true;
        } else if (store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
          insertRoundtableSeatMention(targetName);
          showToast('当前服务端暂不支持单席直连重试，已在底栏为你预填 @' + targetName);
        }
      } else if (store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
        const mapped = mapRoundtableInterjectError(err);
        showToast(mapped.message);
      }
    } finally {
      rtInFlightIds.delete(id);
      if (reqEpoch === rtHostEpoch && store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
        renderRoundtableBars();
      }
    }
    if (fallbackFollowup && reqEpoch === rtHostEpoch) {
      await submitRoundtableInterject({
        overrideContent: '请 @' + targetName + ' 就本轮议题补充你的观点与建议',
        overrideTargetSeats: [selector],
        overrideTriggerRound: true
      });
    }
    return;
  }
  if (act === 'discuss-divergence') {
    const guard = getRoundtableInterjectGuard(rt, { isRemoteWeb: Boolean(remoteWebState.active) });
    if (!guard.canSend || !guard.triggerRound) {
      showToast(guard.reason || '当前暂不可开启新一轮分歧讨论');
      return;
    }
    const prompt = buildRoundtableDivergencePrompt(rt);
    await submitRoundtableInterject({
      overrideContent: prompt,
      overrideTargetSeats: [],
      overrideTriggerRound: true,
      fallbackNextOn404: true
    });
    return;
  }
  if (isRoundtableInFlight(id)) return;

  if (act === 'next') {
    if (remoteWebState.active) {
      showToast('公网临时网页会话不支持推进下一轮，请在桌面端或手机 App 操作');
      return;
    }
    const status = String(rt.status || 'RUNNING').toUpperCase();
    const curRound = Math.max(1, Number(rt.current_round || 1));
    const maxRounds = Math.max(1, Number(rt.max_rounds || 2));
    if (status !== 'RUNNING' || curRound >= maxRounds) {
      const prompt = buildRoundtableDivergencePrompt(rt);
      await submitRoundtableInterject({
        overrideContent: prompt,
        overrideTargetSeats: [],
        overrideTriggerRound: true,
        fallbackNextOn404: false
      });
      return;
    }
    rtInFlightIds.add(id);
    renderRoundtableBars();
    const reqEpoch = rtHostEpoch;
    try {
      const resp = await advanceRoundtableNext(id);
      if (reqEpoch !== rtHostEpoch) return;
      const nextRt = (resp && resp.roundtable) || resp;
      if (nextRt && nextRt.roundtable_id) {
        applyActiveRoundtableSnapshot(nextRt, { expectedId: id, forceDock: true, reqEpoch });
      }
      if (store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
        showToast('已进入下一轮互评交锋');
      }
    } catch (err) {
      if (reqEpoch === rtHostEpoch && store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
        showToast('推进下一轮失败：' + (err && err.message ? err.message : '请求失败'));
      }
    } finally {
      rtInFlightIds.delete(id);
      if (reqEpoch === rtHostEpoch && store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
        renderRoundtableBars();
      }
    }
    return;
  }
  if (act === 'converge') {
    if (remoteWebState.active) {
      showToast('公网临时网页会话不支持触发总结收敛，请在桌面端或手机 App 操作');
      return;
    }
    rtInFlightIds.add(id);
    renderRoundtableBars();
    const reqEpoch = rtHostEpoch;
    try {
      const resp = await convergeRoundtable(id);
      if (reqEpoch !== rtHostEpoch) return;
      const nextRt = (resp && resp.roundtable) || resp;
      if (nextRt && nextRt.roundtable_id) {
        applyActiveRoundtableSnapshot(nextRt, { expectedId: id, forceDock: true, reqEpoch });
      }
      if (store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
        showToast('已生成圆桌讨论结论卡');
      }
    } catch (err) {
      if (reqEpoch === rtHostEpoch && store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
        showToast('总结共识失败：' + (err && err.message ? err.message : '请求失败'));
      }
    } finally {
      rtInFlightIds.delete(id);
      if (reqEpoch === rtHostEpoch && store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
        renderRoundtableBars();
      }
    }
    return;
  }
  if (act === 'stop') {
    if (remoteWebState.active) {
      showToast('公网临时网页会话不支持停止圆桌讨论，请在桌面端或手机 App 操作');
      return;
    }
    const hasLocalThinking = Array.isArray(rt.seats) && rt.seats.some(s => s && s.state === 'thinking' && !s.host_handle);
    const stopBodyHtml = hasLocalThinking
      ? '<div class="field-group">'
        + '<label class="rt-stop-ctrlc-opt"><input type="checkbox" id="chkRtStopCtrlC"><span>同时向仍在思考的本机席位发送 Ctrl+C 中断</span></label>'
        + '</div>'
      : '<div class="field-group"><div class="field-hint">停止后将立即中止本场圆桌讨论并清理全部待发排队消息。</div></div>';
    const choice = await new Promise(resolve => {
      openModal({
        title: '停止圆桌讨论',
        subtitle: '立即停止本场圆桌并清理待发排队消息',
        returnFocusEl: triggerEl || null,
        bodyHtml: stopBodyHtml,
        footHtml: '<button type="button" class="btn-secondary" id="btnCancelRtStop">取消</button>'
          + '<button type="button" class="btn-danger" id="btnConfirmRtStop">立即停止</button>',
        onMount() {
          let settled = false;
          const finish = val => {
            if (settled) return;
            settled = true;
            resolve(val);
          };
          const prevClose = modalRoot._shareClose;
          modalRoot._shareClose = () => {
            if (typeof prevClose === 'function') prevClose();
            finish(null);
          };
          const cancelBtn = $('btnCancelRtStop');
          const okBtn = $('btnConfirmRtStop');
          if (cancelBtn) cancelBtn.onclick = () => { finish(null); closeModal(); };
          if (okBtn) okBtn.onclick = () => {
            const chk = $('chkRtStopCtrlC');
            const withCtrlC = Boolean(hasLocalThinking && chk && chk.checked);
            finish({ sendCtrlC: withCtrlC });
            closeModal();
          };
        }
      });
    });
    if (!choice) return;
    if (isRoundtableInFlight(id)) return;
    const sendCtrlC = Boolean(choice.sendCtrlC);
    rtInFlightIds.add(id);
    renderRoundtableBars();
    const reqEpoch = rtHostEpoch;
    try {
      const resp = await stopRoundtable(id, { sendCtrlC });
      if (reqEpoch !== rtHostEpoch) return;
      const nextRt = (resp && resp.roundtable) || resp;
      if (nextRt && nextRt.roundtable_id) {
        applyActiveRoundtableSnapshot(nextRt, { expectedId: id, forceDock: true, reqEpoch });
      }
      if (store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
        showToast(sendCtrlC ? '已停止讨论并向本机思考席位发送 Ctrl+C' : '已停止讨论并清理待发排队消息');
      }
    } catch (err) {
      if (reqEpoch === rtHostEpoch && store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
        showToast('停止失败：' + (err && err.message ? err.message : '请求失败'));
      }
    } finally {
      rtInFlightIds.delete(id);
      if (reqEpoch === rtHostEpoch && store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
        renderRoundtableBars();
      }
    }
  }
}

if (rtHeaderPhaseSlot) {
  rtHeaderPhaseSlot.onclick = async e => {
    const btn = e.target.closest('[data-rt-act]');
    if (!btn) return;
    await handleRoundtableAction(btn.dataset.rtAct, btn);
  };
}
if (roundtableSeatBar) {
  roundtableSeatBar.onclick = async e => {
    const btn = e.target.closest('[data-rt-act]');
    if (!btn) return;
    await handleRoundtableAction(btn.dataset.rtAct, btn);
  };
}
if (roundtableSpeakingBar) {
  roundtableSpeakingBar.onclick = async e => {
    const btn = e.target.closest('[data-rt-act]');
    if (!btn) return;
    await handleRoundtableAction(btn.dataset.rtAct, btn);
  };
  roundtableSpeakingBar.addEventListener('input', e => {
    const ta = e.target && e.target.id === 'rtInterjectInput' ? e.target : null;
    if (!ta) return;
    rtInterjectDraft = ta.value;
    syncRoundtableInterjectInputSizing(ta);
    updateRoundtableSendButtonState();
    if (e.isComposing) return;
    const pos = typeof ta.selectionStart === 'number' ? ta.selectionStart : ta.value.length;
    const before = ta.value.slice(0, pos);
    if (/(?:^|\s)@$/.test(before) && !rtMentionPickerOpen) {
      rtMentionPickerOpen = true;
      renderRoundtableBars();
    }
  });
  roundtableSpeakingBar.addEventListener('keydown', e => {
    const ta = e.target && e.target.id === 'rtInterjectInput' ? e.target : null;
    if (!ta) return;
    if (e.key === 'Escape' && rtMentionPickerOpen) {
      e.preventDefault();
      rtMentionPickerOpen = false;
      renderRoundtableBars();
      return;
    }
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      submitRoundtableInterject();
    }
  });
}

function updateRoundtableMentionHint() {
  if (!roundtableMentionHint) return;
  if (!store.roundtablesSupported || store.activeRoundtable) {
    roundtableMentionHint.classList.add('hidden');
    roundtableMentionHint.innerHTML = '';
    return;
  }
  const text = String(composerInput ? composerInput.value : '');
  if (rtMentionDismissedText && rtMentionDismissedText === text) {
    return;
  }
  const cands = extractRoundtableMentionCandidates(text, store);
  if (cands.length < 2) {
    roundtableMentionHint.classList.add('hidden');
    roundtableMentionHint.innerHTML = '';
    rtMentionDismissedText = '';
    return;
  }
  const isRemoteWeb = Boolean(remoteWebState.active);
  const effectiveCands = isRemoteWeb ? cands.slice(0, ROUNDTABLE_REMOTE_WEB_MAX_SEATS) : cands;
  const names = effectiveCands.map(c => c.selector).join(' · ');
  const limitLabel = isRemoteWeb ? '公网网页限 2 席 1 轮' : '默认 3 轮固定议程与投票收敛';
  roundtableMentionHint.innerHTML = '<div class="rt-mention-inner">'
    + '<span class="rt-mention-msg">' + W3_SVG_ROUNDTABLE
    + '<span>检测到 <strong>' + effectiveCands.length + '</strong> 位协作者（' + escapeHtml(names) + '），可开启群聊式圆桌讨论（' + limitLabel + '）</span></span>'
    + '<div class="rt-mention-actions">'
    + '<button type="button" class="mini-btn' + (rtMentionMode === 'review' ? ' active' : '') + '" data-rt-hint="mode-review">只读评审</button>'
    + '<button type="button" class="mini-btn' + (rtMentionMode === 'brainstorm' ? ' active' : '') + '" data-rt-hint="mode-brainstorm">头脑风暴</button>'
    + '<button type="button" class="btn-primary sm" data-rt-hint="launch">发起圆桌</button>'
    + '<button type="button" class="mini-btn" data-rt-hint="dismiss" aria-label="忽略提示">×</button>'
    + '</div></div>';
  roundtableMentionHint.classList.remove('hidden');
}

if (roundtableMentionHint) {
  roundtableMentionHint.onclick = async e => {
    const btn = e.target.closest('[data-rt-hint]');
    if (!btn) return;
    const act = btn.dataset.rtHint;
    if (act === 'mode-review') {
      rtMentionMode = 'review';
      updateRoundtableMentionHint();
      return;
    }
    if (act === 'mode-brainstorm') {
      rtMentionMode = 'brainstorm';
      updateRoundtableMentionHint();
      return;
    }
    if (act === 'dismiss') {
      rtMentionDismissedText = String(composerInput ? composerInput.value : '');
      roundtableMentionHint.classList.add('hidden');
      return;
    }
    if (act === 'launch') {
      const isRemoteWeb = Boolean(remoteWebState.active);
      const rawText = String(composerInput ? composerInput.value : '').trim();
      const cands = extractRoundtableMentionCandidates(rawText, store);
      const effectiveCands = isRemoteWeb ? cands.slice(0, ROUNDTABLE_REMOTE_WEB_MAX_SEATS) : cands;
      const check = validateRoundtableDraft({
        topic: rawText,
        selectors: effectiveCands.map(c => c.selector),
        maxRounds: isRemoteWeb ? ROUNDTABLE_REMOTE_WEB_MAX_ROUNDS : ROUNDTABLE_DEFAULT_ROUNDS,
        mode: rtMentionMode,
        isRemoteWeb
      });
      if (!check.ok) {
        showToast(check.error);
        return;
      }
      btn.disabled = true;
      const reqEpoch = rtHostEpoch;
      try {
        const resp = await createRoundtable(check.payload);
        if (reqEpoch !== rtHostEpoch) return;
        const rt = (resp && resp.roundtable) || resp;
        clearDraftLocallyAndRemote(rawText);
        roundtableMentionHint.classList.add('hidden');
        if (rt && rt.roundtable_id) {
          upsertRoundtableSummary(rt, { reqEpoch });
          await openRoundtableView(rt.roundtable_id, rt);
          showToast('已发起多模型圆桌讨论');
        }
      } catch (err) {
        if (reqEpoch !== rtHostEpoch) return;
        btn.disabled = false;
        showToast('发起圆桌失败：' + (err && err.message ? err.message : '请求失败'));
      }
    }
  };
}

function handleRoundtableUpdatedEvent(frame) {
  const id = String((frame && frame.roundtable_id) || '').trim();
  if (!id) return;
  const prevSeq = Number(rtLastEventSeqById.get(id) || 0);
  const incomingSeq = Number((frame && frame.event_seq) || 0);
  if (incomingSeq > 0 && prevSeq > 0 && incomingSeq <= prevSeq) {
    return;
  }

  const existing = (store.roundtables || []).find(r => r && r.roundtable_id === id);
  if (existing) {
    if (frame.status) existing.status = frame.status;
    if (frame.round_phase !== undefined) existing.round_phase = frame.round_phase;
    if (frame.current_round !== undefined) existing.current_round = Number(frame.current_round);
    if (frame.max_rounds !== undefined) existing.max_rounds = Number(frame.max_rounds);
    if (frame.updated_at_ms !== undefined) existing.updated_at_ms = Number(frame.updated_at_ms);
    if (Array.isArray(frame.seats)) existing.seats = frame.seats;
    if (Array.isArray(frame.speak_queue)) existing.speak_queue = frame.speak_queue.slice();
    if (frame.active_speaker_seat_id !== undefined) existing.active_speaker_seat_id = String(frame.active_speaker_seat_id || '');
    if (frame.summary_card && typeof frame.summary_card === 'object') existing.summary_card = frame.summary_card;
    if (incomingSeq > 0) existing.event_seq = incomingSeq;
    renderSidebar();
  }
  const nextStatusUpper = String((frame && frame.status) || '').toUpperCase();
  if (nextStatusUpper === 'RUNNING' || nextStatusUpper === 'CONVERGING' || nextStatusUpper === 'DONE') {
    if (!Array.isArray(store.activeRoundtables)) store.activeRoundtables = [];
    const ovIdx = store.activeRoundtables.findIndex(r => r && r.roundtable_id === id);
    const prevOv = ovIdx >= 0 ? store.activeRoundtables[ovIdx] : (existing || null);
    const incomingPatch = {
      roundtable_id: id,
      status: nextStatusUpper,
      updated_at_ms: Number(frame.updated_at_ms || Date.now()),
      ...(frame.topic !== undefined && String(frame.topic).trim() ? { topic: String(frame.topic) } : {}),
      ...(frame.round_phase !== undefined ? { round_phase: frame.round_phase } : {}),
      ...(frame.current_round !== undefined ? { current_round: Number(frame.current_round) } : {}),
      ...(frame.max_rounds !== undefined ? { max_rounds: Number(frame.max_rounds) } : {}),
      ...(incomingSeq > 0 ? { event_seq: incomingSeq } : {}),
      ...(Array.isArray(frame.seats) ? { seats: frame.seats, seat_count: frame.seats.length } : {}),
      ...(Array.isArray(frame.speak_queue) ? { speak_queue: frame.speak_queue.slice() } : {}),
      ...(frame.active_speaker_seat_id !== undefined ? { active_speaker_seat_id: String(frame.active_speaker_seat_id || '') } : {}),
      ...(frame.summary_card && typeof frame.summary_card === 'object' ? { summary_card: frame.summary_card } : {})
    };
    const mergedOv = mergeActiveRoundtableOverview(prevOv, incomingPatch);
    if (ovIdx >= 0) store.activeRoundtables[ovIdx] = mergedOv;
    else store.activeRoundtables.unshift(mergedOv);
    lastSidebarRtBannerHtml = '';
    if (nextStatusUpper === 'DONE') {
      syncClearTabsForEndedRoundtable(id, 'DONE');
    }
    renderSidebarRoundtableBanner();
  } else if (nextStatusUpper === 'STOPPED' || nextStatusUpper === 'TIMED_OUT') {
    syncClearTabsForEndedRoundtable(id, nextStatusUpper);
  }

  if (store.activeRoundtable && store.activeRoundtable.roundtable_id === id) {
    const merged = mergeRoundtableUpdateFrame(store.activeRoundtable, frame, prevSeq);
    if (!merged.applied) return;
    if (merged.nextEventSeq > 0) rtLastEventSeqById.set(id, merged.nextEventSeq);
    applyActiveRoundtableSnapshot(merged.nextRt, { expectedId: id });
    if (merged.needsDetailSync) {
      scheduleRoundtableGapBackfill(id, { immediate: true });
    } else if (rtPendingGapBackfill.has(id)) {
      scheduleRoundtableGapBackfill(id, { immediate: false });
    }
  } else if (incomingSeq > 0) {
    rtLastEventSeqById.set(id, incomingSeq);
  }
}

// --- W3-D: Federation M3.5 One-Time action_hash Approval Tickets ---

async function refreshFedApprovals() {
  if (!store.fed || !store.fed.approvalsSupported) return;
  const hasFedActivity = (Array.isArray(store.fed.hosts) && store.fed.hosts.length > 0) || Boolean(store.active && store.active.activeFedTurn);
  if (!hasFedActivity) return;
  try {
    const resp = await fetchFedApprovals();
    const list = Array.isArray(resp && resp.approvals) ? resp.approvals : (Array.isArray(resp) ? resp : []);
    store.fed.approvals = list;
    const nowMs = Date.now();
    const validIds = new Set(list.map(a => a && a.approval_id ? String(a.approval_id) : '').filter(Boolean));
    for (const [oldId, fb] of Array.from(store.fed.approvalFeedbackById.entries())) {
      if (validIds.has(oldId)) continue;
      const keepApproved = fb && fb.kind === 'approved' && Number(fb.expiresAtMs || 0) > nowMs;
      if (!keepApproved) store.fed.approvalFeedbackById.delete(oldId);
    }
    for (const oldId of Array.from(store.fed.approvalExpandedCmdIds.values())) {
      if (!validIds.has(oldId)) store.fed.approvalExpandedCmdIds.delete(oldId);
    }
    renderFedInlineSlot();
    syncTimerCountdownTicker();
  } catch (err) {
    if (err && err.status === 404) {
      store.fed.approvalsSupported = false;
    }
  }
}

async function handleFedApprovalAction(btn) {
  const act = btn.dataset.fedApAct || '';
  const id = btn.dataset.approvalId || '';
  const expectedActionHash = btn.dataset.actionHash || '';
  if (!id) return;

  if (act === 'toggle-cmd') {
    if (store.fed.approvalExpandedCmdIds.has(id)) store.fed.approvalExpandedCmdIds.delete(id);
    else store.fed.approvalExpandedCmdIds.add(id);
    renderFedInlineSlot();
    return;
  }
  if (act !== 'approve' && act !== 'deny') return;
  if (remoteWebState.active) {
    showToast('公网网页仅支持只读查看，请在手机 App 或本机桌面端批复');
    return;
  }
  if (store.fed.approvalDecidingIds.has(id)) return;

  store.fed.approvalDecidingIds.add(id);
  store.fed.approvalFeedbackById.delete(id);
  renderFedInlineSlot();

  try {
    const origAp = (store.fed.approvals || []).find(a => a && String(a.approval_id) === String(id)) || null;
    const decideResp = await decideFedApproval({ approvalId: id, decision: act, expectedActionHash });
    const nowMs = Date.now();
    const rawTtlSec = Number((decideResp && decideResp.ticket_ttl_sec) || 0);
    const rawExpMs = Number((decideResp && decideResp.ticket_expires_at_ms) || 0);
    const ticketExpMs = rawExpMs > nowMs
      ? rawExpMs
      : (rawTtlSec > 0 ? (nowMs + rawTtlSec * 1000) : (nowMs + 120000));
    const displayTtlSec = rawTtlSec > 0
      ? Math.round(rawTtlSec)
      : Math.max(1, Math.round((ticketExpMs - nowMs) / 1000));
    store.fed.approvalFeedbackById.set(id, {
      kind: act === 'approve' ? 'approved' : 'denied',
      message: act === 'approve'
        ? ('已签发一次性票据（' + displayTtlSec + 's 有效），等待远端重试完全一致命令')
        : '已拒绝本次跨机命令执行',
      expiresAtMs: act === 'approve' ? ticketExpMs : 0,
      fromHostHandle: (origAp && origAp.from_host_handle) || '',
      reqId: (origAp && origAp.req_id) || '',
      actionHash: expectedActionHash || (origAp && origAp.action_hash) || '',
      commandPreview: (origAp && origAp.command_preview) || ''
    });
    renderFedInlineSlot();
    if (act === 'deny') {
      setTimeout(() => {
        store.fed.approvals = (store.fed.approvals || []).filter(a => a && a.approval_id !== id);
        renderFedInlineSlot();
      }, 2000);
    }
  } catch (err) {
    const mapped = mapFedApprovalDecideError(err);
    store.fed.approvalFeedbackById.set(id, {
      kind: 'error',
      isLoopbackBlocked: mapped.isLoopbackBlocked,
      message: mapped.message
    });
    renderFedInlineSlot();
  } finally {
    store.fed.approvalDecidingIds.delete(id);
    renderFedInlineSlot();
  }
}

// Gentle Wave 3 poll piggybacked onto existing refreshConversationsList (no extra timer, 404-safe).
let w3LastBgPollAt = 0;
function pollWave3BackgroundPanels({ tabsOnly = false } = {}) {
  if (document.hidden || remoteWebState.expired401) return;
  const now = Date.now();
  if (tabsOnly && now - w3LastBgPollAt < 8000 && !store.activeRoundtable) return;
  w3LastBgPollAt = now;

  if (store.roundtablesSupported) {
    const reqEpoch = rtHostEpoch;
    const activeRt = store.activeRoundtable;
    const activeId = (activeRt && activeRt.roundtable_id) ? String(activeRt.roundtable_id) : '';
    const activeStatus = String((activeRt && activeRt.status) || '').toUpperCase();
    const shouldPollActiveDetail = Boolean(activeId && (activeStatus === 'RUNNING' || activeStatus === 'CONVERGING'));

    // P0-1: Always poll active roundtable detail for both RUNNING and CONVERGING even if it left active=1 list
    // upon transitioning to DONE / STOPPED / TIMED_OUT, preventing UI from freezing in "正在汇总".
    if (shouldPollActiveDetail) {
      fetchRoundtableDetail(activeId).then(detailResp => {
        if (reqEpoch !== rtHostEpoch) return;
        const rt = (detailResp && detailResp.roundtable) || detailResp;
        if (rt && rt.roundtable_id) {
          applyActiveRoundtableSnapshot(rt, { expectedId: activeId, reqEpoch });
        }
      }).catch(() => {});
    }

    fetchRoundtables({ active: false, limit: 20 }).then(resp => {
      if (reqEpoch !== rtHostEpoch) return;
      const rawList = Array.isArray(resp && resp.roundtables) ? resp.roundtables : [];
      const prevById = new Map((store.roundtables || []).filter(r => r && r.roundtable_id).map(r => [r.roundtable_id, r]));
      const list = rawList.map(item => {
        if (!item || !item.roundtable_id) return item;
        const id = String(item.roundtable_id);
        const itemSeq = Number(item.event_seq || 0);
        const prev = prevById.get(id);
        const prevSeq = Number((prev && prev.event_seq) || 0);
        const trackedSeq = Math.max(Number(rtLastEventSeqById.get(id) || 0), prevSeq);
        if (itemSeq > 0 && trackedSeq > 0 && itemSeq < trackedSeq && prev) {
          return prev;
        }
        if (itemSeq > trackedSeq) rtLastEventSeqById.set(id, itemSeq);
        if (prev && Array.isArray(prev.messages) && prev.messages.length > 0) {
          const sameSeq = itemSeq > 0 && prevSeq > 0 && itemSeq === prevSeq;
          if (!Array.isArray(item.messages) || (sameSeq && item.messages.length === 0)) {
            return { ...prev, ...item, messages: prev.messages };
          }
        }
        return item;
      });
      const curOpen = store.activeRoundtable;
      if (curOpen && curOpen.roundtable_id && !list.some(r => r && r.roundtable_id === curOpen.roundtable_id)) {
        list.unshift(curOpen);
      }
      const rtPriority = r => {
        const st = String((r && r.status) || '').toUpperCase();
        return (st === 'RUNNING' || st === 'CONVERGING') ? 0 : 1;
      };
      list.sort((a, b) => (rtPriority(a) - rtPriority(b)) || (Number((b && b.updated_at_ms) || 0) - Number((a && a.updated_at_ms) || 0)));
      const prevSig = JSON.stringify((store.roundtables || []).map(r => [r.roundtable_id, r.status, r.current_round, r.event_seq, r.updated_at_ms]));
      const nextSig = JSON.stringify(list.map(r => [r.roundtable_id, r.status, r.current_round, r.event_seq, r.updated_at_ms]));
      if (prevSig !== nextSig) {
        store.roundtables = list.slice(0, 20);
        renderSidebar();
      }
    }).catch(err => {
      if (reqEpoch !== rtHostEpoch) return;
      if (err && err.status === 404) store.roundtablesSupported = false;
    });
  }

  refreshFedApprovals();
}
