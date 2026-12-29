// Frontend state store, ConversationOrderStabilizer, and Chat frame merge engine.

const LS_THEME = 'ifly_theme';
const LS_DYN_SORT = 'ifly_dynamic_sort';
const LS_SEND_MODE = 'ifly_send_mode'; // 'enter' | 'ctrl_enter'
const LS_HIDDEN_HIST = 'ifly_hidden_history_v1';
const LS_RECENT_LAUNCH = 'ifly_recent_launch_v1';

function readLS(key, fallback) {
  try {
    const v = localStorage.getItem(key);
    return v === null ? fallback : v;
  } catch {
    return fallback;
  }
}

function writeLS(key, val) {
  try { localStorage.setItem(key, val); } catch {}
}

function readJsonLS(key, fallback) {
  try {
    const v = localStorage.getItem(key);
    return v ? JSON.parse(v) : fallback;
  } catch {
    return fallback;
  }
}

export function normalizePromptText(text) {
  return String(text || '').replace(/\r\n/g, '\n').replace(/\s+/g, ' ').trim();
}

export function setBoundedMap(map, key, val, limit = 200) {
  if (!map.has(key) && map.size >= limit) {
    const oldestKey = map.keys().next().value;
    if (oldestKey !== undefined) map.delete(oldestKey);
  }
  map.set(key, val);
}

export function effectiveActivityMs(lastActiveAt, updatedAt) {
  if (lastActiveAt && Number(lastActiveAt) > 0) {
    const n = Number(lastActiveAt);
    return n < 1e12 ? n * 1000 : n;
  }
  if (updatedAt) {
    const parsed = Date.parse(updatedAt);
    if (Number.isFinite(parsed)) return parsed;
  }
  return 0;
}

// Replicates Android ConversationOrderStabilizer:
// Static mode (default): pinned first (pinned_at DESC), active tabs by started_at ASC (matches desktop WT order),
// history conversations anchored to initial load order with newly closed conversations prepended.
export class ConversationOrderStabilizer {
  constructor() {
    this.tabOrderAnchor = new Map(); // pid -> index
    this.tabNextSeq = 1;
    this.histAnchor = new Map(); // convId -> rank (smaller = higher)
    this.histInitDone = false;
    this.histNewRank = -1;
  }

  sortTabs(tabs, dynamicSort) {
    const list = (tabs || []).slice();
    for (const t of list) {
      const k = String(t.wt_pid);
      if (!this.tabOrderAnchor.has(k)) {
        this.tabOrderAnchor.set(k, this.tabNextSeq++);
      }
    }
    list.sort((a, b) => {
      if (!!a.pinned !== !!b.pinned) return a.pinned ? -1 : 1;
      if (a.pinned && b.pinned) {
        const dp = (b.pinned_at || 0) - (a.pinned_at || 0);
        if (dp !== 0) return dp;
      }
      if (dynamicSort) {
        const da = effectiveActivityMs(b.last_active_at, b.updated_at) - effectiveActivityMs(a.last_active_at, a.updated_at);
        if (da !== 0) return da;
      } else {
        const sa = Number(a.started_at || 0);
        const sb = Number(b.started_at || 0);
        if (sa > 0 && sb > 0 && sa !== sb) return sa - sb;
        const ia = this.tabOrderAnchor.get(String(a.wt_pid)) || 0;
        const ib = this.tabOrderAnchor.get(String(b.wt_pid)) || 0;
        if (ia !== ib) return ia - ib;
      }
      return (a.wt_pid || 0) - (b.wt_pid || 0);
    });
    return list;
  }

  sortHistory(convs, dynamicSort) {
    const list = (convs || []).filter(c => !(c.bound_pid > 0)).slice();
    if (!this.histInitDone && list.length > 0) {
      const initSorted = list.slice().sort((a, b) =>
        effectiveActivityMs(b.last_active_at, b.updated_at) - effectiveActivityMs(a.last_active_at, a.updated_at)
      );
      initSorted.forEach((c, idx) => this.histAnchor.set(c.conversation_id, idx + 1));
      this.histInitDone = true;
    } else {
      for (const c of list) {
        if (!this.histAnchor.has(c.conversation_id)) {
          this.histAnchor.set(c.conversation_id, this.histNewRank--);
        }
      }
    }
    list.sort((a, b) => {
      if (!!a.pinned !== !!b.pinned) return a.pinned ? -1 : 1;
      if (a.pinned && b.pinned) {
        const dp = (b.pinned_at || 0) - (a.pinned_at || 0);
        if (dp !== 0) return dp;
      }
      if (dynamicSort) {
        const da = effectiveActivityMs(b.last_active_at, b.updated_at) - effectiveActivityMs(a.last_active_at, a.updated_at);
        if (da !== 0) return da;
      } else {
        const ra = this.histAnchor.get(a.conversation_id) || 0;
        const rb = this.histAnchor.get(b.conversation_id) || 0;
        if (ra !== rb) return ra - rb;
      }
      return String(a.conversation_id).localeCompare(String(b.conversation_id));
    });
    return list;
  }
}

export function createInitialStore() {
  const hiddenArr = readJsonLS(LS_HIDDEN_HIST, []);
  return {
    prefs: {
      theme: readLS(LS_THEME, 'system'), // system | light | dark
      dynamicSort: readLS(LS_DYN_SORT, '0') === '1',
      sendMode: readLS(LS_SEND_MODE, 'enter') // enter | ctrl_enter
    },
    host: {
      os: '',
      name: 'iFlyTerm',
      version: '',
      connected: true,
      localDesktop: false
    },
    stabilizer: new ConversationOrderStabilizer(),
    tabs: [],
    conversations: [],
    hiddenHistory: new Set(Array.isArray(hiddenArr) ? hiddenArr : []),
    historyVisibleLimit: 8,
    recentLaunches: readJsonLS(LS_RECENT_LAUNCH, []),

    globalSearch: {
      query: '',
      loading: false,
      hits: [],
      supported: true
    },

    // Active chat state
    active: {
      conversationId: '',
      rootConversationId: '', // non-empty when viewing a side subagent/btw session
      rootBoundPid: 0, // main session's live wt_pid preserved while viewing a side session
      sideLabel: '',
      boundPid: 0,
      provider: '',
      title: '',
      cwd: '',
      team: null,
      runState: 'idle',
      stateReason: '',
      stateSeq: 0,
      items: [],
      hasMore: false,
      totalCount: 0,
      loadingMore: false,
      loadedOlder: false,
      queuedPrompts: [],
      draftText: '',
      draftUpdatedAt: 0,
      pendingQuestion: null,
      pendingAuthPrompt: null,
      context: null,
      runningTasksCount: 0,
      runningSubagentsCount: 0,
      activeTimers: [],
      activeTimersLoaded: false,
      wsStatus: 'idle', // idle | connecting | open | closed | error
      optimistic: [], // { localId, text, norm, mode, status: 'sending'|'sent'|'unconfirmed'|'failed', createdAt, error }
      highlightSeq: 0,
      pendingSearchQuery: ''
    },

    // UI transient state preserved across WS updates
    ui: {
      expandedThinkings: new Set(),
      expandedTools: new Set(),
      expandedToolFullOutput: new Set(),
      queueCollapsed: false,
      questionDrafts: new Map(), // questionId -> [{ selectedIndices: Set, useOther, otherText }]
      pendingImages: [], // { id, file, objectUrl }
      pendingLocalPaths: [], // { id, path, name, is_dir, size }
      pendingQuotes: new Map(), // sessionKey -> { seq, role, text, isSelection }
      uploadingImages: false,
      inChatSearchOpen: false,
      inChatSearchQuery: '',
      inChatSearchMatches: [], // active <mark> elements
      inChatSearchIdx: -1
    }
  };
}

export function persistPrefs(store) {
  writeLS(LS_THEME, store.prefs.theme);
  writeLS(LS_DYN_SORT, store.prefs.dynamicSort ? '1' : '0');
  writeLS(LS_SEND_MODE, store.prefs.sendMode);
}

export function persistHiddenHistory(store) {
  writeLS(LS_HIDDEN_HIST, JSON.stringify(Array.from(store.hiddenHistory).slice(-200)));
}

export function recordRecentLaunch(store, command, args) {
  const cmd = String(command || '').trim();
  const arg = String(args || '').trim();
  if (!cmd) return;
  const entry = { command: cmd, args: arg };
  const key = cmd + '||' + arg;
  store.recentLaunches = [
    entry,
    ...store.recentLaunches.filter(x => (x.command + '||' + (x.args || '')) !== key)
  ].slice(0, 5);
  writeLS(LS_RECENT_LAUNCH, JSON.stringify(store.recentLaunches));
}

export function applyTheme(themePref) {
  const dark = themePref === 'dark' ||
    (themePref !== 'light' && window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches);
  document.documentElement.setAttribute('data-theme', dark ? 'dark' : 'light');
}

// Merge incoming WS / REST frame into store.active.
// Handles:
// 1. pid-only promotion ("" -> non-empty conversation_id)
// 2. /clear reset (non-empty -> "" snapshot)
// 3. tail merge while preserving older paginated items + gap detection (needsGapBackfill)
// 4. optimistic bubble reconciliation
export function mergeChatFrame(active, frame) {
  const prevCid = active.conversationId || '';
  const nextCid = frame.conversation_id || '';
  const prevPid = active.boundPid || 0;
  const nextPid = Number(frame.bound_pid || 0);

  let promoted = false;
  let cleared = false;
  let needsGapBackfill = false;

  if (!prevCid && nextCid) {
    promoted = true;
  } else if (prevCid && !nextCid && frame.type === 'snapshot') {
    cleared = true;
  }

  active.conversationId = nextCid;
  if (frame.bound_pid !== undefined) active.boundPid = nextPid;
  if (frame.provider !== undefined) active.provider = frame.provider || active.provider;
  if (frame.title !== undefined && frame.title !== '') {
    if (!active.rootConversationId || !active.sideLabel) {
      active.title = frame.title;
    }
  } else if (cleared) active.title = '新对话';
  if (frame.run_state !== undefined) {
    active.runState = frame.run_state || 'idle';
    active.stateReason = frame.state_reason || '';
  } else if (frame.state_reason !== undefined) {
    active.stateReason = frame.state_reason || '';
  }
  if (frame.state_seq !== undefined || frame.last_seq !== undefined) {
    active.stateSeq = Number(frame.state_seq || frame.last_seq || 0);
  }
  if (cleared) {
    active.stateReason = '';
    active.stateSeq = 0;
  }
  if (frame.total_count !== undefined) active.totalCount = Number(frame.total_count || 0);
  if (Array.isArray(frame.queued_prompts)) active.queuedPrompts = frame.queued_prompts;
  if (frame.draft_text !== undefined) {
    const incomingAt = Number(frame.draft_updated_at || 0);
    if (incomingAt >= (active.draftUpdatedAt || 0) || frame.type === 'snapshot' || cleared || (prevCid && nextCid && prevCid !== nextCid)) {
      active.draftText = frame.draft_text || '';
      active.draftUpdatedAt = incomingAt;
    }
  }
  if (frame.pending_question !== undefined) active.pendingQuestion = frame.pending_question || null;
  if (frame.pending_auth_prompt !== undefined) active.pendingAuthPrompt = frame.pending_auth_prompt || null;
  if (frame.context !== undefined) active.context = frame.context || null;
  if (frame.running_tasks_count !== undefined) active.runningTasksCount = Number(frame.running_tasks_count || 0);
  if (frame.running_subagents_count !== undefined) active.runningSubagentsCount = Number(frame.running_subagents_count || 0);
  if (Array.isArray(frame.active_timers)) {
    active.activeTimers = frame.active_timers;
    active.activeTimersLoaded = true;
  } else if (cleared) {
    active.activeTimers = [];
    active.activeTimersLoaded = false;
  }

  const incoming = Array.isArray(frame.items) ? frame.items : [];
  const convSwitched = prevCid && nextCid && prevCid !== nextCid;

  if (cleared || convSwitched) {
    active.items = incoming.slice();
    active.hasMore = !!frame.has_more;
    active.loadedOlder = false;
    if (convSwitched) active.optimistic = [];
  } else if (frame.type === 'page') {
    // Prepended older history page
    const bySeq = new Map();
    for (const it of incoming) bySeq.set(it.seq, it);
    for (const it of active.items) bySeq.set(it.seq, it);
    active.items = Array.from(bySeq.values()).sort((a, b) => a.seq - b.seq);
    active.hasMore = !!frame.has_more;
    active.loadedOlder = true;
  } else if (frame.type === 'snapshot') {
    if (!active.loadedOlder || active.items.length === 0) {
      active.items = incoming.slice();
      active.hasMore = !!frame.has_more;
    } else if (incoming.length > 0) {
      const minIn = incoming[0].seq;
      const bySeq = new Map();
      for (const it of active.items) {
        if (it.seq < minIn) bySeq.set(it.seq, it);
      }
      for (const it of incoming) bySeq.set(it.seq, it);
      active.items = Array.from(bySeq.values()).sort((a, b) => a.seq - b.seq);
    }
  } else if (frame.type === 'tail') {
    if (active.items.length === 0) {
      active.items = incoming.slice();
      active.hasMore = !!frame.has_more;
    } else if (incoming.length > 0) {
      const localMax = active.items[active.items.length - 1].seq;
      const minIn = incoming[0].seq;
      if (minIn > localMax + 1) {
        needsGapBackfill = true;
      }
      const bySeq = new Map();
      for (const it of active.items) bySeq.set(it.seq, it);
      for (const it of incoming) bySeq.set(it.seq, it);
      active.items = Array.from(bySeq.values()).sort((a, b) => a.seq - b.seq);
    }
  }

  // Reconcile optimistic user bubbles against confirmed server user items
  if (active.optimistic.length > 0) {
    const recentUserNorms = new Set();
    const tailUsers = active.items.slice(-20);
    for (const it of tailUsers) {
      if (it.role === 'user') {
        recentUserNorms.add(normalizePromptText(it.content));
      }
    }
    const now = Date.now();
    active.optimistic = active.optimistic.filter(op => {
      if (recentUserNorms.has(op.norm)) return false;
      if (op.status === 'sent' && now - op.createdAt > 25000) {
        op.status = 'unconfirmed';
      }
      return true;
    });
  }

  return {
    promoted,
    cleared,
    convSwitched,
    pidChanged: prevPid !== nextPid,
    needsGapBackfill
  };
}
