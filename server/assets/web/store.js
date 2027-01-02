// Frontend state store, ConversationOrderStabilizer, and Chat frame merge engine.

const LS_THEME = 'ifly_theme';
const LS_DYN_SORT = 'ifly_dynamic_sort';
const LS_SEND_MODE = 'ifly_send_mode'; // 'enter' | 'ctrl_enter'
const LS_SHOW_ROLE_FILTER_BAR = 'ifly_show_role_filter_bar'; // '0' | '1' (default hidden)
const LS_HIDDEN_HIST = 'ifly_hidden_history_v1';
const LS_RECENT_LAUNCH = 'ifly_recent_launch_v1';
const LS_ASTUDIO_PROMOTED = 'ifly_astudio_promoted_v1';
const LS_ASTUDIO_FOLDER_OPEN = 'ifly_astudio_folder_open_v1';
const LS_RT_SEEN_SUMMARY = 'ifly_rt_seen_summary_v1';
const LS_RT_DISMISSED_DONE = 'ifly_rt_dismissed_done_v1';
const RT_WATERMARK_MAX_PER_HOST = 120;
const RT_WATERMARK_MAX_HOSTS = 20;

function normalizeRoundtableHostKey(storeOrHostName) {
  let raw = '';
  if (typeof storeOrHostName === 'string') {
    raw = storeOrHostName;
  } else if (storeOrHostName && typeof storeOrHostName === 'object') {
    raw = (storeOrHostName.host && storeOrHostName.host.name) || '';
  }
  const norm = String(raw || '').trim().toLowerCase();
  return norm || 'default';
}

function sanitizeWatermarkMap(raw) {
  const out = {};
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return out;
  for (const [k, v] of Object.entries(raw)) {
    const id = String(k || '').trim();
    const num = Math.trunc(Number(v || 0));
    if (id && Number.isFinite(num) && num > 0) {
      out[id] = num;
    }
  }
  return out;
}

function pruneWatermarkMap(mapObj, maxEntries = RT_WATERMARK_MAX_PER_HOST) {
  const entries = Object.entries(sanitizeWatermarkMap(mapObj));
  if (entries.length <= maxEntries) {
    return Object.fromEntries(entries);
  }
  entries.sort((a, b) => (b[1] - a[1]) || a[0].localeCompare(b[0]));
  return Object.fromEntries(entries.slice(0, maxEntries));
}

function loadHostRoundtableWatermarkMap(lsKey, hostKey) {
  const allHosts = readJsonLS(lsKey, null);
  if (!allHosts || typeof allHosts !== 'object' || Array.isArray(allHosts)) return {};
  return sanitizeWatermarkMap(allHosts[hostKey]);
}

function persistHostRoundtableWatermarkMap(lsKey, hostKey, mapObj) {
  const prevAll = readJsonLS(lsKey, null);
  const nextAll = (prevAll && typeof prevAll === 'object' && !Array.isArray(prevAll)) ? { ...prevAll } : {};
  nextAll[hostKey] = pruneWatermarkMap(mapObj, RT_WATERMARK_MAX_PER_HOST);
  const hostKeys = Object.keys(nextAll);
  if (hostKeys.length > RT_WATERMARK_MAX_HOSTS) {
    for (const oldKey of hostKeys.slice(0, hostKeys.length - RT_WATERMARK_MAX_HOSTS)) {
      if (oldKey !== hostKey) delete nextAll[oldKey];
    }
  }
  writeLS(lsKey, JSON.stringify(nextAll));
}

function resolveWatermarkTimestamp(updatedAtMs) {
  const serverMs = Number(updatedAtMs);
  if (Number.isFinite(serverMs) && serverMs > 0) {
    return Math.trunc(serverMs);
  }
  return Date.now();
}

function clearActiveRoundtableFields(active) {
  if (!active || typeof active !== 'object') return;
  active.inRoundtable = false;
  active.activeRoundtableId = '';
  active.activeRoundtableCount = 0;
  active.roundtableTopic = '';
  active.roundtableRound = 0;
  active.roundtableMaxRounds = 0;
  active.roundtablePhase = '';
  active.roundtableSeatState = '';
}

export function isAStudioItem(item) {
  if (!item) return false;
  if (item.provider === 'astudio') return true;
  return String(item.conversation_id || '').toLowerCase().startsWith('astudio:');
}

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

export const OPTIMISTIC_CLOCK_SKEW_MS = 15000;
export const OPTIMISTIC_RECONCILE_DELAY_MS = 12000;
export const OPTIMISTIC_RUNNING_GRACE_MS = 22000;
export const CHAT_SNAPSHOT_CACHE_MAX = 16;
export const CHAT_SNAPSHOT_MAX_ITEMS = 25;
const TRUNCATION_MIN_PREFIX_CHARS = 64;
const SYMBOL_TOLERANT_MIN_CHARS = 8;
const MERGED_SEGMENT_MIN_CHARS = 6;
const UNINITIALIZED_TAIL_WINDOW = 40;
const PEER_INJECTION_PREFIX_RE = /^\[(?:REQ|ACK|DONE|PING|PROGRESS)\b/i;

export function normalizePromptForMatch(text) {
  const unified = String(text || '')
    .replace(/\r\n/g, '\n')
    .replace(/\r/g, '\n')
    .replace(/\x1b\[200~/g, '')
    .replace(/\x1b\[201~/g, '');
  let out = '';
  for (let i = 0; i < unified.length; i++) {
    const ch = unified[i];
    const code = unified.charCodeAt(i);
    if (code === 0x200B || code === 0x200C || code === 0x200D || code === 0xFEFF) continue;
    if (ch === '\n' || ch === '\t') {
      out += ch;
    } else if (code < 0x20 || code === 0x7F || (code >= 0x80 && code <= 0x9F)) {
      continue;
    } else {
      out += ch;
    }
  }
  return out.trim();
}

export function normalizePromptText(text) {
  return normalizePromptForMatch(text).replace(/\s+/g, ' ').trim();
}

function stripTrailingEllipsis(text) {
  let s = String(text || '').trimEnd();
  while (s.endsWith('...') || s.endsWith('…')) {
    s = s.endsWith('...') ? s.slice(0, -3).trimEnd() : s.slice(0, -1).trimEnd();
  }
  return s;
}

function stripSymbolsForMatch(text) {
  return String(text || '').replace(/[^\p{L}\p{N}]+/gu, '');
}

export function promptsMatch(optText, realContent) {
  const normOpt = normalizePromptForMatch(optText);
  const normReal = normalizePromptForMatch(realContent);
  if (!normOpt || !normReal) return false;
  if (normOpt === normReal) return true;
  const colOpt = normOpt.replace(/\s+/g, ' ').trim();
  const colReal = normReal.replace(/\s+/g, ' ').trim();
  if (colOpt && colOpt === colReal) return true;
  const trimOpt = stripTrailingEllipsis(colOpt);
  const trimReal = stripTrailingEllipsis(colReal);
  const minLen = Math.min(trimOpt.length, trimReal.length);
  if (minLen >= TRUNCATION_MIN_PREFIX_CHARS && (trimOpt.startsWith(trimReal) || trimReal.startsWith(trimOpt))) {
    return true;
  }
  // ConPTY / CLI paste layers occasionally drop non-ASCII punctuation such as em-dash (U+2014).
  // Compare letter+digit cores so missing punctuation reconciles immediately without false flashes.
  const symOpt = stripSymbolsForMatch(normOpt);
  const symReal = stripSymbolsForMatch(normReal);
  const minSymLen = Math.min(symOpt.length, symReal.length);
  if (minSymLen >= SYMBOL_TOLERANT_MIN_CHARS) {
    if (symOpt === symReal) return true;
    if (minSymLen >= TRUNCATION_MIN_PREFIX_CHARS && (symOpt.startsWith(symReal) || symReal.startsWith(symOpt))) {
      return true;
    }
  }
  // Multi-line CLI queue merge reconciliation: when the CLI merges a human prompt with another
  // queued prompt or peer protocol message via '\n' (e.g. "<human>\n[PING REQ-...]" or
  // "[PING REQ-...]\n<human>"), match exact newline-bounded segments while guarding against
  // short polite tokens (e.g. "好"/"1"/"ok") colliding with unrelated multi-line text.
  if (normReal.includes('\n')) {
    const realLines = normReal.split('\n').map(l => l.replace(/\s+/g, ' ').trim()).filter(Boolean);
    const realHasPeerLine = realLines.some(l => PEER_INJECTION_PREFIX_RE.test(l));
    if (normOpt.length >= MERGED_SEGMENT_MIN_CHARS || realHasPeerLine) {
      if (
        normReal.startsWith(normOpt + '\n') ||
        normReal.endsWith('\n' + normOpt) ||
        normReal.includes('\n' + normOpt + '\n')
      ) {
        return true;
      }
      const optLines = normOpt.split('\n').map(l => l.replace(/\s+/g, ' ').trim()).filter(Boolean);
      const segLen = optLines.length;
      const canSymMatch = symOpt.length >= SYMBOL_TOLERANT_MIN_CHARS;
      const realSymLines = canSymMatch ? realLines.map(stripSymbolsForMatch) : null;
      const optSymLines = canSymMatch ? optLines.map(stripSymbolsForMatch) : null;
      if (segLen > 0 && segLen <= realLines.length) {
        for (let i = 0; i <= realLines.length - segLen; i++) {
          let allEq = true;
          for (let j = 0; j < segLen; j++) {
            if (realLines[i + j] !== optLines[j]) {
              allEq = false;
              break;
            }
          }
          if (allEq) return true;
          if (canSymMatch) {
            let allSymEq = true;
            for (let j = 0; j < segLen; j++) {
              if (realSymLines[i + j] !== optSymLines[j]) {
                allSymEq = false;
                break;
              }
            }
            if (allSymEq) return true;
          }
        }
      }
      for (let i = 0; i < realLines.length; i++) {
        const ln = realLines[i];
        if (segLen !== 1) {
          if (colOpt && ln === colOpt) return true;
          if (canSymMatch && realSymLines[i] === symOpt) return true;
        }
        const trimLn = stripTrailingEllipsis(ln);
        const segMinLen = Math.min(trimOpt.length, trimLn.length);
        if (segMinLen >= TRUNCATION_MIN_PREFIX_CHARS && (trimOpt.startsWith(trimLn) || trimLn.startsWith(trimOpt))) {
          return true;
        }
      }
    }
  }
  return false;
}

function parseItemTimestampMs(createdAt) {
  if (!createdAt) return null;
  if (typeof createdAt === 'number' && Number.isFinite(createdAt) && createdAt > 0) {
    return createdAt < 1e12 ? createdAt * 1000 : createdAt;
  }
  const ms = Date.parse(String(createdAt));
  return Number.isFinite(ms) ? ms : null;
}

export function calibrateBaselineSeq(opt, items) {
  let baseline = -1;
  const list = Array.isArray(items) ? items : [];
  for (const item of list) {
    const ts = parseItemTimestampMs(item.created_at);
    if (ts !== null) {
      if (ts >= opt.createdAt - OPTIMISTIC_CLOCK_SKEW_MS) {
        break;
      }
    } else if (item.role === 'user' && promptsMatch(opt.text, item.content)) {
      break;
    }
    const seq = Number(item.seq);
    if (Number.isFinite(seq) && seq > baseline) {
      baseline = seq;
    }
  }
  return baseline;
}

function isCrossSessionInjectionMismatch(optText, realContent) {
  const normReal = normalizePromptForMatch(realContent);
  if (!PEER_INJECTION_PREFIX_RE.test(normReal)) return false;
  const normOpt = normalizePromptForMatch(optText);
  return !PEER_INJECTION_PREFIX_RE.test(normOpt);
}

function hasActivityAfterIndex(items, userIdx) {
  for (let i = userIdx + 1; i < items.length; i++) {
    const r = items[i] && items[i].role;
    if (r === 'assistant' || r === 'tool' || r === 'thinking') return true;
  }
  return false;
}

function findTextMatchSeq(opt, items, consumedSeqs) {
  if (opt.baselineKnown) {
    for (const item of items) {
      if (item.role !== 'user') continue;
      if (item.seq <= opt.baselineLastSeq) continue;
      if (consumedSeqs.has(item.seq)) continue;
      if (promptsMatch(opt.text, item.content)) return item.seq;
    }
    return null;
  }
  const startIdx = Math.max(0, items.length - UNINITIALIZED_TAIL_WINDOW);
  for (let i = startIdx; i < items.length; i++) {
    const item = items[i];
    if (item.role !== 'user') continue;
    if (consumedSeqs.has(item.seq)) continue;
    const ts = parseItemTimestampMs(item.created_at);
    if (ts !== null && ts < opt.createdAt - OPTIMISTIC_CLOCK_SKEW_MS) continue;
    if (promptsMatch(opt.text, item.content)) return item.seq;
  }
  return null;
}

export function createOptimisticPrompt(active, text, mode = '', nowMs = Date.now()) {
  const initialized = !!(active && active.initialized);
  let baselineLastSeq = -1;
  if (initialized && Array.isArray(active.items) && active.items.length > 0) {
    for (const it of active.items) {
      const s = Number(it.seq);
      if (Number.isFinite(s) && s > baselineLastSeq) baselineLastSeq = s;
    }
  }
  return {
    localId: 'opt_' + nowMs + '_' + Math.random().toString(36).slice(2, 6),
    text,
    norm: normalizePromptText(text),
    mode: mode || '',
    status: 'sending',
    createdAt: nowMs,
    sentAt: 0,
    error: '',
    baselineLastSeq,
    baselineKnown: initialized,
    verifying: false
  };
}

export function reconcileOptimisticPrompts(active, {
  runState = active.runState || 'idle',
  nowMs = Date.now(),
  reconcileDelayMs = OPTIMISTIC_RECONCILE_DELAY_MS,
  runningGraceMs = OPTIMISTIC_RUNNING_GRACE_MS,
  allowTimeout = true
} = {}) {
  if (!active || !Array.isArray(active.optimistic) || active.optimistic.length === 0) {
    if (active && active.reconciledUserSeqs instanceof Set) {
      active.reconciledUserSeqs.clear();
    }
    return false;
  }
  if (!(active.reconciledUserSeqs instanceof Set)) {
    active.reconciledUserSeqs = new Set();
  }
  const items = Array.isArray(active.items) ? active.items : [];
  const consumed = active.reconciledUserSeqs;

  if (active.initialized && (active.conversationId || items.length > 0)) {
    for (const opt of active.optimistic) {
      if (!opt.baselineKnown) {
        opt.baselineLastSeq = calibrateBaselineSeq(opt, items);
        opt.baselineKnown = true;
      }
    }
  }

  const removedIds = new Set();

  // Pass 1a: prioritize active (sending/sent) prompts for 1-to-1 text match.
  for (const opt of active.optimistic) {
    if (opt.status !== 'sending' && opt.status !== 'sent') continue;
    const matchedSeq = findTextMatchSeq(opt, items, consumed);
    if (matchedSeq !== null) {
      consumed.add(matchedSeq);
      removedIds.add(opt.localId);
    }
  }

  // Pass 1b: allow remaining unconsumed user items to self-heal stale unconfirmed prompts.
  for (const opt of active.optimistic) {
    if (opt.status !== 'unconfirmed' || removedIds.has(opt.localId)) continue;
    const matchedSeq = findTextMatchSeq(opt, items, consumed);
    if (matchedSeq !== null) {
      consumed.add(matchedSeq);
      removedIds.add(opt.localId);
    }
  }

  // Pass 2: sequence + subsequent assistant/tool activity fallback for sent prompts whose
  // CLI-expanded or terminal-mutated text diverged (e.g. /slash or @file expansion).
  // Deliberately scoped to status === 'sent' (matching Android) so a genuinely dropped
  // unconfirmed prompt is never falsely cleared by an unrelated later message typed in terminal.
  for (const opt of active.optimistic) {
    if (opt.status !== 'sent' || removedIds.has(opt.localId) || !opt.baselineKnown) continue;
    let fallbackSeq = null;
    for (let idx = 0; idx < items.length; idx++) {
      const item = items[idx];
      if (item.role !== 'user') continue;
      if (item.seq <= opt.baselineLastSeq) continue;
      if (consumed.has(item.seq)) continue;
      if (isCrossSessionInjectionMismatch(opt.text, item.content)) continue;
      if (hasActivityAfterIndex(items, idx)) {
        fallbackSeq = item.seq;
        break;
      }
    }
    if (fallbackSeq !== null) {
      consumed.add(fallbackSeq);
      removedIds.add(opt.localId);
    }
  }

  // Pass 3: remove matched prompts and apply timeout / unconfirmed transitions to survivors.
  let changed = removedIds.size > 0;
  const nextOptimistic = [];
  for (const opt of active.optimistic) {
    if (removedIds.has(opt.localId)) continue;
    if (allowTimeout && opt.status === 'sent') {
      const sentBase = opt.sentAt > 0 ? opt.sentAt : opt.createdAt;
      const elapsed = nowMs - sentBase;
      const normOpt = normalizePromptForMatch(opt.text);
      if (runState === 'running') {
        if (elapsed >= runningGraceMs) {
          changed = true;
          continue;
        }
      } else if (elapsed >= reconcileDelayMs) {
        if (normOpt.startsWith('/')) {
          changed = true;
          continue;
        }
        opt.status = 'unconfirmed';
        opt.error = '终端未确认收到该消息，请检查终端状态或点击重发';
        changed = true;
      }
    }
    nextOptimistic.push(opt);
  }
  active.optimistic = nextOptimistic;
  if (active.optimistic.length === 0) {
    consumed.clear();
  }
  return changed;
}

export function isElementRectVisibleInViewport(eRect, cRect, minRatio = 0.45) {
  if (!eRect || !cRect) return false;
  const eHeight = Number(eRect.height);
  const cHeight = Number(cRect.height);
  if (!Number.isFinite(eHeight) || !Number.isFinite(cHeight) || eHeight <= 0 || cHeight <= 0) {
    return false;
  }
  const eTop = Number(eRect.top);
  const eBottom = Number(eRect.bottom);
  const cTop = Number(cRect.top);
  const cBottom = Number(cRect.bottom);
  if (!Number.isFinite(eTop) || !Number.isFinite(eBottom) || !Number.isFinite(cTop) || !Number.isFinite(cBottom)) {
    return false;
  }
  const visibleH = Math.max(0, Math.min(eBottom, cBottom) - Math.max(eTop, cTop));
  return visibleH >= Math.min(eHeight, cHeight) * minRatio;
}

export function setBoundedMap(map, key, val, limit = 200) {
  if (!map.has(key) && map.size >= limit) {
    const oldestKey = map.keys().next().value;
    if (oldestKey !== undefined) map.delete(oldestKey);
  }
  map.set(key, val);
}

function cloneSnapshotItem(item) {
  if (!item || typeof item !== 'object') return item;
  const copy = { ...item };
  if (Array.isArray(item.tools)) {
    copy.tools = item.tools.map(t => (t && typeof t === 'object' ? { ...t } : t));
  }
  if (Array.isArray(item.files)) {
    copy.files = item.files.map(f => (f && typeof f === 'object' ? { ...f } : f));
  }
  if (Array.isArray(item.images)) {
    copy.images = item.images.slice();
  }
  if (Array.isArray(item.attachments)) {
    copy.attachments = item.attachments.map(a => (a && typeof a === 'object' ? { ...a } : a));
  }
  if (Array.isArray(item.questions)) {
    copy.questions = item.questions.map(q => {
      if (!q || typeof q !== 'object') return q;
      const qCopy = { ...q };
      if (Array.isArray(q.options)) {
        qCopy.options = q.options.map(opt => (opt && typeof opt === 'object' ? { ...opt } : opt));
      }
      return qCopy;
    });
  }
  return copy;
}

// Save up to the latest screen (25 items) of an initialized conversation into the bounded LRU SWR cache.
export function saveChatSnapshotCache(store, active, scrollState = null) {
  if (!store || !(store.chatSnapshotCache instanceof Map)) return false;
  if (!active || !active.conversationId || !active.initialized) return false;
  if (!Array.isArray(active.items) || active.items.length === 0) return false;

  const cid = String(active.conversationId);
  const sliced = active.items.length > CHAT_SNAPSHOT_MAX_ITEMS;
  const items = (sliced ? active.items.slice(-CHAT_SNAPSHOT_MAX_ITEMS) : active.items).map(cloneSnapshotItem);
  const entry = {
    conversationId: cid,
    items,
    hasMore: sliced ? true : !!active.hasMore,
    totalCount: Number(active.totalCount || items.length),
    title: active.title || '',
    provider: active.provider || '',
    cwd: active.cwd || '',
    context: active.context && typeof active.context === 'object' ? { ...active.context } : null,
    runState: active.runState || 'idle',
    mainRunState: active.mainRunState || active.runState || 'idle',
    stateReason: active.stateReason || '',
    reviewKind: active.reviewKind || '',
    reviewTargetSeq: Number(active.reviewTargetSeq || 0),
    // When truncated to the trailing 25 items, previous scrollTop belongs to a taller DOM coordinate space;
    // reset to atBottom=true, scrollTop=0 so re-opening never jumps into an arbitrary mid-offset.
    atBottom: sliced ? true : (scrollState ? !!scrollState.atBottom : true),
    scrollTop: sliced ? 0 : (scrollState && Number.isFinite(scrollState.scrollTop) ? Math.max(0, scrollState.scrollTop) : 0),
    cachedAt: Date.now()
  };

  const cache = store.chatSnapshotCache;
  if (cache.has(cid)) cache.delete(cid);
  while (cache.size >= CHAT_SNAPSHOT_CACHE_MAX) {
    const oldestKey = cache.keys().next().value;
    if (oldestKey === undefined) break;
    cache.delete(oldestKey);
  }
  cache.set(cid, entry);
  return true;
}

// Read an isolated snapshot from the bounded LRU SWR cache (strict convId match).
export function getChatSnapshotCache(store, convId) {
  if (!store || !(store.chatSnapshotCache instanceof Map)) return null;
  const cid = String(convId || '');
  if (!cid) return null;
  const cache = store.chatSnapshotCache;
  const entry = cache.get(cid);
  if (!entry || entry.conversationId !== cid || !Array.isArray(entry.items) || entry.items.length === 0) {
    return null;
  }
  // Refresh LRU recency
  cache.delete(cid);
  cache.set(cid, entry);
  return {
    ...entry,
    items: entry.items.map(cloneSnapshotItem),
    context: entry.context && typeof entry.context === 'object' ? { ...entry.context } : null
  };
}

export function deleteChatSnapshotCache(store, convId) {
  if (!store || !(store.chatSnapshotCache instanceof Map)) return false;
  const cid = String(convId || '');
  if (!cid) return false;
  return store.chatSnapshotCache.delete(cid);
}

export function deleteChatSnapshotCacheByPrefix(store, prefix) {
  if (!store || !(store.chatSnapshotCache instanceof Map)) return 0;
  const p = String(prefix || '').toLowerCase();
  if (!p) return 0;
  let removed = 0;
  for (const key of Array.from(store.chatSnapshotCache.keys())) {
    if (String(key).toLowerCase().startsWith(p)) {
      store.chatSnapshotCache.delete(key);
      removed++;
    }
  }
  return removed;
}

export function clearChatSnapshotCache(store) {
  if (!store || !(store.chatSnapshotCache instanceof Map)) return;
  store.chatSnapshotCache.clear();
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
  const promotedArr = readJsonLS(LS_ASTUDIO_PROMOTED, []);
  return {
    prefs: {
      theme: readLS(LS_THEME, 'system'), // system | light | dark
      dynamicSort: readLS(LS_DYN_SORT, '0') === '1',
      sendMode: readLS(LS_SEND_MODE, 'enter'), // enter | ctrl_enter
      showRoleFilterBar: readLS(LS_SHOW_ROLE_FILTER_BAR, '0') === '1'
    },
    host: {
      os: '',
      name: 'iFlyTerm',
      version: '',
      connected: true,
      connState: 'connecting', // ok | connecting | offline | error
      lastError: '',
      lastCheckedAt: 0,
      localDesktop: false,
      astudioAvailable: false,
      updateChannel: 'stable', // 'stable' | 'beta'
      updateChannelLocked: false,
      updateChannelUpdatedBy: ''
    },
    stabilizer: new ConversationOrderStabilizer(),
    chatSnapshotCache: new Map(), // convId -> bounded LRU SWR snapshot (max 16)
    tabs: [],
    conversations: [],
    hiddenHistory: new Set(Array.isArray(hiddenArr) ? hiddenArr : []),
    astudioPromoted: new Set(Array.isArray(promotedArr) ? promotedArr : []),
    astudioFolderOpen: readLS(LS_ASTUDIO_FOLDER_OPEN, '0') === '1',
    astudioFolderFilterCollapsed: false,
    historyVisibleLimit: 8,
    recentLaunches: readJsonLS(LS_RECENT_LAUNCH, []),
    rolePresets: null,
    roleFilter: '',
    statusFilter: '', // '' | 'needs_review' | 'running' | 'error'
    roundtables: [],
    activeRoundtables: [],
    activeRoundtable: null,
    roundtablesSupported: true,
    roundtableSeenSummary: loadHostRoundtableWatermarkMap(LS_RT_SEEN_SUMMARY, 'iflyterm'),
    roundtableDismissedDone: loadHostRoundtableWatermarkMap(LS_RT_DISMISSED_DONE, 'iflyterm'),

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
      alias: '',
      cwd: '',
      team: null,
      role: null,
      runState: 'idle',
      mainRunState: 'idle',
      waitingTimers: 0,
      hasPendingAuth: false,
      stateReason: '',
      stateSeq: 0,
      reviewKind: '',
      reviewTargetSeq: 0,
      pendingFocusReview: false,
      autoFocusedReviewKey: '',
      items: [],
      hasMore: false,
      windowMode: 'tail', // 'tail' | 'around_seq'
      anchorSeq: 0,
      hasMoreNewer: false,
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
      activeTasks: [],
      activeTasksLoaded: false,
      planSteps: [],
      fedExposure: null,
      activeFedTurn: null,
      fedStateLoaded: false,
      inRoundtable: false,
      activeRoundtableId: '',
      activeRoundtableCount: 0,
      roundtableTopic: '',
      roundtableRound: 0,
      roundtableMaxRounds: 0,
      roundtablePhase: '',
      roundtableSeatState: '',
      wsStatus: 'idle', // idle | connecting | open | closed | error
      initialized: false,
      snapshotCacheInvalidated: false,
      optimistic: [], // { localId, text, norm, mode, status: 'sending'|'sent'|'unconfirmed'|'failed', createdAt, sentAt, error, baselineLastSeq, baselineKnown, verifying }
      reconciledUserSeqs: new Set(),
      highlightSeq: 0,
      pendingSearchQuery: ''
    },

    // UI transient state preserved across WS updates
    ui: {
      expandedThinkings: new Set(),
      expandedProtocols: new Set(),
      expandedRoundtableMsgs: new Set(),
      expandedTools: new Set(),
      expandedToolFullOutput: new Set(),
      queueCollapsed: false,
      planStepsCollapsed: false,
      questionDrafts: new Map(), // questionId -> [{ selectedIndices: Set, useOther, otherText }]
      pendingImages: [], // { id, file, objectUrl }
      pendingLocalPaths: [], // { id, path, name, is_dir, size }
      pendingAttachments: new Map(), // sessionKey -> { images: [], localPaths: [] }
      pendingQuotes: new Map(), // sessionKey -> { seq, role, text, isSelection }
      uploadingImages: false,
      inChatSearchOpen: false,
      inChatSearchQuery: '',
      inChatSearchMatches: [], // active <mark> elements
      inChatSearchIdx: -1
    },

    // Cross-Host Agent Federation state (Phase 1, UI R1~R5)
    fed: {
      hosts: [],
      lockdown: false,
      lockdownAtMs: 0,
      lockdownReason: '',
      selfNodeId: '',
      selfHostLabel: '',
      loaded: false,
      loadedAt: 0,
      remoteSessionsCache: new Map(), // handle -> { at, transport, sessions, error }
      recentJobs: [], // recent outbound cross-host async jobs
      inlineAlert: null, // { tone, code, ruleId, title, detail, actions, retryPayload }
      approvals: [], // M3.5 pending one-time action_hash approval tickets
      approvalsSupported: true,
      approvalDecidingIds: new Set(),
      approvalFeedbackById: new Map(),
      approvalExpandedCmdIds: new Set()
    }
  };
}

export function normalizeUpdateChannel(raw) {
  return String(raw || '').trim().toLowerCase() === 'beta' ? 'beta' : 'stable';
}

export function applyHostUpdateChannelFields(host, data) {
  if (!host || !data || typeof data !== 'object') return;
  const rawChan = data.update_channel !== undefined ? data.update_channel : data.channel;
  if (rawChan !== undefined) {
    host.updateChannel = normalizeUpdateChannel(rawChan);
  }
  const rawLocked = data.update_channel_locked !== undefined ? data.update_channel_locked : data.locked_by_env;
  if (rawLocked !== undefined) {
    host.updateChannelLocked = Boolean(rawLocked);
  }
  const rawUpdatedBy = data.update_channel_updated_by !== undefined ? data.update_channel_updated_by : data.updated_by;
  if (rawUpdatedBy !== undefined) {
    host.updateChannelUpdatedBy = String(rawUpdatedBy || '').trim();
  }
}

export function persistPrefs(store) {
  writeLS(LS_THEME, store.prefs.theme);
  writeLS(LS_DYN_SORT, store.prefs.dynamicSort ? '1' : '0');
  writeLS(LS_SEND_MODE, store.prefs.sendMode);
  writeLS(LS_SHOW_ROLE_FILTER_BAR, store.prefs.showRoleFilterBar ? '1' : '0');
}

export function setShowRoleFilterBarPref(store, enabled) {
  if (!store || !store.prefs) return false;
  const next = Boolean(enabled);
  store.prefs.showRoleFilterBar = next;
  if (!next) {
    store.roleFilter = '';
    store.astudioFolderFilterCollapsed = false;
  }
  persistPrefs(store);
  return next;
}

export function persistHiddenHistory(store) {
  writeLS(LS_HIDDEN_HIST, JSON.stringify(Array.from(store.hiddenHistory).slice(-200)));
}

export function persistAStudioPromoted(store) {
  writeLS(LS_ASTUDIO_PROMOTED, JSON.stringify(Array.from(store.astudioPromoted).slice(-200)));
}

export function persistAStudioFolderOpen(store) {
  writeLS(LS_ASTUDIO_FOLDER_OPEN, store.astudioFolderOpen ? '1' : '0');
}

export function markRoundtableSummarySeen(store, rtId, updatedAtMs = 0) {
  const id = String(rtId || '').trim();
  if (!store || !id) return 0;
  const hostKey = normalizeRoundtableHostKey(store);
  const wm = resolveWatermarkTimestamp(updatedAtMs);
  if (!store.roundtableSeenSummary || typeof store.roundtableSeenSummary !== 'object') {
    store.roundtableSeenSummary = loadHostRoundtableWatermarkMap(LS_RT_SEEN_SUMMARY, hostKey);
  }
  const prev = Math.trunc(Number(store.roundtableSeenSummary[id] || 0));
  const nextWm = Math.max(prev > 0 ? prev : 0, wm);
  store.roundtableSeenSummary = pruneWatermarkMap({
    ...store.roundtableSeenSummary,
    [id]: nextWm
  });
  persistHostRoundtableWatermarkMap(LS_RT_SEEN_SUMMARY, hostKey, store.roundtableSeenSummary);
  return nextWm;
}

export function dismissDoneRoundtableBanner(store, rtId, updatedAtMs = 0) {
  const id = String(rtId || '').trim();
  if (!store || !id) return 0;
  const hostKey = normalizeRoundtableHostKey(store);
  const wm = resolveWatermarkTimestamp(updatedAtMs);
  if (!store.roundtableDismissedDone || typeof store.roundtableDismissedDone !== 'object') {
    store.roundtableDismissedDone = loadHostRoundtableWatermarkMap(LS_RT_DISMISSED_DONE, hostKey);
  }
  const prev = Math.trunc(Number(store.roundtableDismissedDone[id] || 0));
  const nextWm = Math.max(prev > 0 ? prev : 0, wm);
  store.roundtableDismissedDone = pruneWatermarkMap({
    ...store.roundtableDismissedDone,
    [id]: nextWm
  });
  persistHostRoundtableWatermarkMap(LS_RT_DISMISSED_DONE, hostKey, store.roundtableDismissedDone);
  return nextWm;
}

export function resetHostRoundtableState(store, nextHostName = '') {
  if (!store || typeof store !== 'object') return;
  const hostKey = normalizeRoundtableHostKey(nextHostName || store);
  store.activeRoundtables = [];
  store.roundtables = [];
  store.activeRoundtable = null;
  store.roundtableSeenSummary = loadHostRoundtableWatermarkMap(LS_RT_SEEN_SUMMARY, hostKey);
  store.roundtableDismissedDone = loadHostRoundtableWatermarkMap(LS_RT_DISMISSED_DONE, hostKey);
  if (store.active) {
    clearActiveRoundtableFields(store.active);
  }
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
    if (active.runState === 'needs_review') {
      active.reviewKind = String(frame.review_kind || '').trim();
      active.reviewTargetSeq = Math.max(0, Math.trunc(Number(frame.review_target_seq || 0)));
    } else {
      active.reviewKind = '';
      active.reviewTargetSeq = 0;
    }
  } else {
    if (frame.state_reason !== undefined) {
      active.stateReason = frame.state_reason || '';
    }
    if (active.runState === 'needs_review') {
      if (frame.review_kind !== undefined) {
        active.reviewKind = String(frame.review_kind || '').trim();
      }
      if (frame.review_target_seq !== undefined) {
        active.reviewTargetSeq = Math.max(0, Math.trunc(Number(frame.review_target_seq || 0)));
      }
    } else {
      active.reviewKind = '';
      active.reviewTargetSeq = 0;
    }
  }
  if (frame.main_run_state !== undefined && frame.main_run_state !== '') {
    active.mainRunState = frame.main_run_state;
  } else if (frame.run_state !== undefined) {
    // Legacy server fallback: when main_run_state is absent, inherit run_state.
    active.mainRunState = frame.run_state || 'idle';
  }
  if (frame.waiting_timers !== undefined) {
    active.waitingTimers = Math.max(0, Number(frame.waiting_timers || 0));
  }
  if (frame.has_pending_auth !== undefined) {
    active.hasPendingAuth = Boolean(frame.has_pending_auth);
  }
  if (frame.state_seq !== undefined || frame.last_seq !== undefined) {
    active.stateSeq = Number(frame.state_seq || frame.last_seq || 0);
  }
  if (cleared) {
    active.mainRunState = 'idle';
    active.waitingTimers = 0;
    active.hasPendingAuth = false;
    active.stateReason = '';
    active.stateSeq = 0;
    active.reviewKind = '';
    active.reviewTargetSeq = 0;
    active.pendingFocusReview = false;
    active.autoFocusedReviewKey = '';
  }
  if (frame.total_count !== undefined) active.totalCount = Number(frame.total_count || 0);
  if (Array.isArray(frame.queued_prompts)) active.queuedPrompts = frame.queued_prompts;
  if (frame.queue_status !== undefined) {
    active.queueStatus = frame.queue_status || null;
  } else if (cleared) {
    active.queueStatus = null;
  }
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
  if (frame.role !== undefined) active.role = frame.role || null;
  else if (cleared) active.role = null;
  if (frame.alias !== undefined) active.alias = String(frame.alias || '').trim();
  else if (prevCid && nextCid && prevCid !== nextCid) active.alias = '';
  if (frame.running_tasks_count !== undefined) active.runningTasksCount = Number(frame.running_tasks_count || 0);
  if (frame.running_subagents_count !== undefined) active.runningSubagentsCount = Number(frame.running_subagents_count || 0);
  if (Array.isArray(frame.active_timers)) {
    active.activeTimers = frame.active_timers;
    active.activeTimersLoaded = true;
  } else if (cleared) {
    active.activeTimers = [];
    active.activeTimersLoaded = false;
  }
  if (Array.isArray(frame.active_tasks)) {
    active.activeTasks = frame.active_tasks;
    active.activeTasksLoaded = true;
  } else if (cleared) {
    active.activeTasks = [];
    active.activeTasksLoaded = false;
  }
  if (Array.isArray(frame.plan_steps)) {
    active.planSteps = frame.plan_steps;
  } else if (cleared || (prevCid && nextCid && prevCid !== nextCid)) {
    active.planSteps = [];
  }
  if (frame.fed_exposure !== undefined) {
    active.fedExposure = frame.fed_exposure || null;
    active.fedStateLoaded = true;
  } else if (cleared) {
    active.fedExposure = null;
    active.fedStateLoaded = false;
  }
  if (frame.active_fed_turn !== undefined) {
    active.activeFedTurn = frame.active_fed_turn || null;
    active.fedStateLoaded = true;
  } else if (cleared) {
    active.activeFedTurn = null;
    active.fedStateLoaded = false;
  }

  const incoming = Array.isArray(frame.items) ? frame.items : [];
  const convSwitched = prevCid && nextCid && prevCid !== nextCid;

  // Roundtable 3.0 per-session membership sync with explicit WS in_roundtable === false clear.
  if (cleared || convSwitched) {
    clearActiveRoundtableFields(active);
  }
  if (frame.in_roundtable === false) {
    clearActiveRoundtableFields(active);
  } else if (frame.in_roundtable === true) {
    active.inRoundtable = true;
    if (frame.active_roundtable_id !== undefined) {
      active.activeRoundtableId = String(frame.active_roundtable_id || '').trim();
    }
    if (frame.active_roundtable_count !== undefined) {
      active.activeRoundtableCount = Math.max(0, Math.trunc(Number(frame.active_roundtable_count || 0)));
    } else if (active.activeRoundtableId && active.activeRoundtableCount <= 0) {
      active.activeRoundtableCount = 1;
    }
    if (frame.roundtable_topic !== undefined) {
      active.roundtableTopic = String(frame.roundtable_topic || '');
    }
    if (frame.roundtable_round !== undefined) {
      active.roundtableRound = Math.max(0, Math.trunc(Number(frame.roundtable_round || 0)));
    }
    if (frame.roundtable_max_rounds !== undefined) {
      active.roundtableMaxRounds = Math.max(0, Math.trunc(Number(frame.roundtable_max_rounds || 0)));
    }
    if (frame.roundtable_phase !== undefined) {
      active.roundtablePhase = String(frame.roundtable_phase || '');
    }
    if (frame.roundtable_seat_state !== undefined) {
      active.roundtableSeatState = String(frame.roundtable_seat_state || '');
    }
  } else if (frame.active_roundtable_id !== undefined) {
    const rtId = String(frame.active_roundtable_id || '').trim();
    if (!rtId) {
      clearActiveRoundtableFields(active);
    } else {
      active.inRoundtable = true;
      active.activeRoundtableId = rtId;
      if (frame.active_roundtable_count !== undefined) {
        active.activeRoundtableCount = Math.max(0, Math.trunc(Number(frame.active_roundtable_count || 0)));
      } else if (active.activeRoundtableCount <= 0) {
        active.activeRoundtableCount = 1;
      }
      if (frame.roundtable_topic !== undefined) active.roundtableTopic = String(frame.roundtable_topic || '');
      if (frame.roundtable_round !== undefined) active.roundtableRound = Math.max(0, Math.trunc(Number(frame.roundtable_round || 0)));
      if (frame.roundtable_max_rounds !== undefined) active.roundtableMaxRounds = Math.max(0, Math.trunc(Number(frame.roundtable_max_rounds || 0)));
      if (frame.roundtable_phase !== undefined) active.roundtablePhase = String(frame.roundtable_phase || '');
      if (frame.roundtable_seat_state !== undefined) active.roundtableSeatState = String(frame.roundtable_seat_state || '');
    }
  } else {
    if (frame.active_roundtable_count !== undefined) {
      active.activeRoundtableCount = Math.max(0, Math.trunc(Number(frame.active_roundtable_count || 0)));
    }
    if (frame.roundtable_topic !== undefined) active.roundtableTopic = String(frame.roundtable_topic || '');
    if (frame.roundtable_round !== undefined) active.roundtableRound = Math.max(0, Math.trunc(Number(frame.roundtable_round || 0)));
    if (frame.roundtable_max_rounds !== undefined) active.roundtableMaxRounds = Math.max(0, Math.trunc(Number(frame.roundtable_max_rounds || 0)));
    if (frame.roundtable_phase !== undefined) active.roundtablePhase = String(frame.roundtable_phase || '');
    if (frame.roundtable_seat_state !== undefined) active.roundtableSeatState = String(frame.roundtable_seat_state || '');
  }

  if (cleared || convSwitched) {
    active.items = incoming.slice();
    active.hasMore = !!frame.has_more;
    active.windowMode = 'tail';
    active.anchorSeq = 0;
    active.hasMoreNewer = false;
    active.loadedOlder = false;
    active.initialized = true;
    if (active.reconciledUserSeqs instanceof Set) {
      active.reconciledUserSeqs.clear();
    }
    if (convSwitched || cleared) {
      active.optimistic = [];
      active.autoFocusedReviewKey = '';
    }
  } else if (frame.type === 'around_seq') {
    // Centered deep-history window around a target seq (>300 messages back)
    active.items = incoming.slice().sort((a, b) => a.seq - b.seq);
    active.windowMode = 'around_seq';
    active.anchorSeq = Number(frame.anchor_seq || 0);
    active.hasMore = frame.has_more_older !== undefined ? !!frame.has_more_older : !!frame.has_more;
    active.hasMoreNewer = !!frame.has_more_newer;
    active.loadedOlder = true;
    active.initialized = true;
  } else if (frame.type === 'page') {
    // Prepended older history page
    const bySeq = new Map();
    for (const it of incoming) bySeq.set(it.seq, it);
    for (const it of active.items) bySeq.set(it.seq, it);
    active.items = Array.from(bySeq.values()).sort((a, b) => a.seq - b.seq);
    active.hasMore = frame.has_more_older !== undefined ? !!frame.has_more_older : !!frame.has_more;
    active.loadedOlder = true;
    active.initialized = true;
  } else if (active.windowMode === 'around_seq' && active.hasMoreNewer && !frame.forceTailReset) {
    // While browsing a centered deep-history window, preserve the history slice and
    // do not let live WS tail/snapshot frames overwrite or gap-backfill the viewport.
    active.initialized = true;
  } else if (frame.type === 'snapshot') {
    if (frame.forceTailReset) {
      active.windowMode = 'tail';
      active.anchorSeq = 0;
      active.hasMoreNewer = false;
      active.items = incoming.slice();
      active.hasMore = !!frame.has_more;
      active.loadedOlder = false;
    } else if (!active.loadedOlder || active.items.length === 0) {
      active.items = incoming.slice();
      active.hasMore = !!frame.has_more;
    } else if (incoming.length === 0 && Number(frame.total_count || 0) === 0) {
      // Server confirmed empty session; clear stale cached items instead of keeping ghosts.
      active.items = [];
      active.hasMore = false;
      active.loadedOlder = false;
    } else if (incoming.length > 0) {
      const minIn = incoming[0].seq;
      const bySeq = new Map();
      for (const it of active.items) {
        if (it.seq < minIn) bySeq.set(it.seq, it);
      }
      for (const it of incoming) bySeq.set(it.seq, it);
      active.items = Array.from(bySeq.values()).sort((a, b) => a.seq - b.seq);
    }
    active.initialized = true;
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
    active.initialized = true;
  }

  // Reconcile optimistic user bubbles against confirmed server user items.
  if (active.optimistic.length > 0) {
    reconcileOptimisticPrompts(active, {
      runState: active.mainRunState || active.runState || 'idle',
      nowMs: Date.now(),
      allowTimeout: frame.type !== 'page'
    });
  } else if (active.reconciledUserSeqs instanceof Set && active.reconciledUserSeqs.size > 0) {
    active.reconciledUserSeqs.clear();
  }

  return {
    promoted,
    cleared,
    convSwitched,
    pidChanged: prevPid !== nextPid,
    needsGapBackfill
  };
}
