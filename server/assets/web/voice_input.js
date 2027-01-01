// Zero-dependency Web Voice Dictation, AI Polish Preview & Single-Step Draft Undo Engine (v1.2.0 W2-C).
// Strictly aligned 1:1 with:
//   - v1_2_0_wave2_voice_contracts.md (backend HTTP/SSE contract)
//   - v1_2_0_wave2_voice_ui_design.md v1.1 (WCAG 2.1 AA dual-theme UI & 24x24 monochrome SVGs)

export const VOICE_STT_MAX_SEC = 60;
export const VOICE_STT_WARN_SEC = 50;
export const VOICE_STT_MAX_BYTES = 5 * 1024 * 1024; // 5 MiB strict backend cap
export const VOICE_STT_TIMEOUT_MS = 28000;
export const VOICE_POLISH_TIMEOUT_MS = 30000;
export const VOICE_POLISH_LONG_WAIT_MS = 3000;
export const VOICE_POLISH_MIN_RUNES = 15;
export const VOICE_POLISH_POST_DICTATE_MIN_RUNES = 10;
export const VOICE_POLISH_MAX_RUNES = 2000;
export const VOICE_POLISH_MAX_DRAFT_BYTES = 8 * 1024;
export const VOICE_PTT_HOLD_MS = 220;
export const VOICE_POST_DICTATE_PULSE_MS = 3000;
export const VOICE_UNDO_TTL_MS = 10 * 60 * 1000; // 10 min TTL matching backend
export const VOICE_POLISH_STYLES = ['structured', 'concise', 'revise'];

const PREFERRED_AUDIO_MIMES = [
  'audio/webm;codecs=opus',
  'audio/webm',
  'audio/ogg;codecs=opus',
  'audio/mp4'
];

// Exact 24x24 monochrome SVG icons from v1_2_0_wave2_voice_ui_design.md §5 (zero bare color emojis).
export const VOICE_SVG_MIC = '<svg class="voice-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3a3 3 0 0 0-3 3v6a3 3 0 0 0 6 0V6a3 3 0 0 0-3-3Z"/><path d="M19 10v2a7 7 0 0 1-14 0v-2"/><path d="M12 19v3"/><path d="M8.5 22h7"/></svg>';
export const VOICE_SVG_MIC_OFF = '<svg class="voice-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9 9v3a3 3 0 0 0 5.12 2.12"/><path d="M15 9.34V6a3 3 0 0 0-5.94-.6"/><path d="M17 16.95A7 7 0 0 1 5 12v-2"/><path d="M19 10v2a7 7 0 0 1-.11 1.23"/><path d="M12 19v3"/><path d="M3 3l18 18"/></svg>';
export const VOICE_SVG_POLISH = '<svg class="voice-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3l1.9 5.1L19 10l-5.1 1.9L12 17l-1.9-5.1L5 10l5.1-1.9L12 3Z"/><path d="M19 15l.9 2.1L22 18l-2.1.9L19 21l-.9-2.1L16 18l2.1-.9L19 15Z"/></svg>';
export const VOICE_SVG_UNDO = '<svg class="voice-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9 14L4 9l5-5"/><path d="M4 9h10.5a5.5 5.5 0 0 1 0 11H11"/></svg>';
export const VOICE_SVG_WARN = '<svg class="voice-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0z"/><line x1="12" y1="9" x2="12" y2="13"/><line x1="12" y1="17" x2="12.01" y2="17"/></svg>';
export const VOICE_SVG_SPIN = '<svg class="voice-svg voice-svg-spin" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" aria-hidden="true"><path d="M21 12a9 9 0 1 1-6.219-8.56"/></svg>';
export const VOICE_SVG_BOLT = '<svg class="voice-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M13 2L3 14h9l-1 8 10-12h-9l1-8z"/></svg>';

export function getVoicePolishLoadingHint(style = 'structured', longWait = false) {
  const isConcise = style === 'concise';
  if (longWait) {
    return isConcise
      ? '正在进一步凝练表达，请稍候…'
      : '内容较丰富，正在完善细节与约束…';
  }
  return isConcise
    ? '正在精简冗余表达并提炼要点…'
    : '正在提炼关键信息并梳理结构…';
}

// Normalize full-width Chinese slash '／' (U+FF0F) at input start to ASCII '/' for command triggers.
export function normalizeLeadingSlashInput(text) {
  const s = String(text == null ? '' : text);
  if (s.startsWith('\uFF0F')) {
    return '/' + s.slice(1);
  }
  return s;
}

export function computeComposerRunModeState({
  isRunning = false,
  hasContent = false,
  busy = false,
  dictating = false,
  mode = 'queue'
} = {}) {
  const normalizedMode = isRunning && mode === 'steer' ? 'steer' : 'queue';
  const visible = Boolean(isRunning && hasContent && !busy && !dictating);
  return {
    visible,
    mode: visible ? normalizedMode : 'queue'
  };
}

export function renderComposerRunModeBarHtml({ visible = false, mode = 'queue' } = {}) {
  if (!visible) return '';
  const isSteer = mode === 'steer';
  const statusLabel = isSteer ? 'AI 运行中 · 立即插话引导' : 'AI 运行中 · 发送方式';
  return '<div class="composer-run-mode-inner">'
    + '<span class="composer-run-mode-status">'
    + '<span class="composer-run-mode-dot" aria-hidden="true"></span>'
    + '<span class="composer-run-mode-label">' + escapeVoiceHtml(statusLabel) + '</span>'
    + '</span>'
    + '<div class="composer-run-mode-seg" role="radiogroup" aria-label="AI 运行中发送方式">'
    + '<button type="button" class="composer-run-mode-opt' + (!isSteer ? ' active is-queue' : '') + '" data-run-send-mode="queue" role="radio" aria-checked="' + (!isSteer ? 'true' : 'false') + '" title="加入待发送队列，当前轮次完成后自动发送">排队</button>'
    + '<button type="button" class="composer-run-mode-opt' + (isSteer ? ' active is-steer' : '') + '" data-run-send-mode="steer" role="radio" aria-checked="' + (isSteer ? 'true' : 'false') + '" title="立即插话引导当前轮次 (Alt+M)">' + VOICE_SVG_BOLT + '<span>引导</span></button>'
    + '</div>'
    + '</div>';
}

export function escapeVoiceHtml(str) {
  return String(str == null ? '' : str)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

// Accurate Unicode code-point count aligned with Go utf8.RuneCountInString.
export function countUnicodeRunes(str) {
  const s = String(str == null ? '' : str);
  let count = 0;
  for (let i = 0; i < s.length; i++) {
    const code = s.charCodeAt(i);
    if (code >= 0xd800 && code <= 0xdbff && i + 1 < s.length) {
      const next = s.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) i++;
    }
    count++;
  }
  return count;
}

export function utf8ByteLength(str) {
  const s = String(str == null ? '' : str);
  if (typeof TextEncoder !== 'undefined') {
    return new TextEncoder().encode(s).length;
  }
  let bytes = 0;
  for (let i = 0; i < s.length; i++) {
    const code = s.codePointAt(i);
    if (code > 0xffff) i++;
    if (code <= 0x7f) bytes += 1;
    else if (code <= 0x7ff) bytes += 2;
    else if (code <= 0xffff) bytes += 3;
    else bytes += 4;
  }
  return bytes;
}

export function isSecureAudioContext(loc = typeof location !== 'undefined' ? location : null) {
  if (!loc) return false;
  if (typeof globalThis !== 'undefined' && globalThis.isSecureContext === true) return true;
  const proto = String(loc.protocol || '').toLowerCase();
  if (proto === 'https:') return true;
  const host = String(loc.hostname || '').toLowerCase();
  return host === 'localhost' || host === '127.0.0.1' || host === '::1' || host === '[::1]';
}

export function detectBrowserVoiceCapabilities(win = typeof window !== 'undefined' ? window : null) {
  if (!win) {
    return { isSecure: false, hasWebSpeech: false, hasMediaRecorder: false, preferredMime: '' };
  }
  const isSecure = isSecureAudioContext(win.location);
  const SpeechCtor = win.SpeechRecognition || win.webkitSpeechRecognition || null;
  const hasWebSpeech = isSecure && typeof SpeechCtor === 'function';
  const nav = win.navigator || {};
  const hasGetUserMedia = !!(nav.mediaDevices && typeof nav.mediaDevices.getUserMedia === 'function');
  const MR = win.MediaRecorder;
  let preferredMime = '';
  if (typeof MR === 'function') {
    if (typeof MR.isTypeSupported === 'function') {
      for (const m of PREFERRED_AUDIO_MIMES) {
        try {
          if (MR.isTypeSupported(m)) {
            preferredMime = m;
            break;
          }
        } catch {}
      }
    }
    if (!preferredMime) preferredMime = 'audio/webm';
  }
  const hasMediaRecorder = isSecure && hasGetUserMedia && typeof MR === 'function';
  return { isSecure, hasWebSpeech, hasMediaRecorder, preferredMime };
}

export function normalizeVoiceStatus(raw) {
  if (!raw || typeof raw !== 'object') {
    return { sttEnabled: false, sttProvider: '', polishEnabled: false, loaded: false };
  }
  return {
    sttEnabled: Boolean(raw.stt_enabled),
    sttProvider: String(raw.stt_provider || '').trim(),
    polishEnabled: Boolean(raw.polish_enabled),
    loaded: true
  };
}

export function computeVoiceUiAvailability(voiceStatus, browserCaps) {
  const st = voiceStatus || { sttEnabled: false, polishEnabled: false };
  const caps = browserCaps || { isSecure: false, hasWebSpeech: false, hasMediaRecorder: false };
  let dictateMode = 'none';
  if (caps.isSecure && caps.hasWebSpeech) {
    dictateMode = 'webspeech';
  } else if (st.sttEnabled && caps.isSecure && caps.hasMediaRecorder) {
    dictateMode = 'media_recorder';
  }
  return {
    showDictate: dictateMode !== 'none',
    dictateMode,
    canFallbackMediaRecorder: Boolean(st.sttEnabled && caps.isSecure && caps.hasMediaRecorder),
    showPolishBase: Boolean(st.polishEnabled)
  };
}

export function evaluatePolishEligibility(text, { polishEnabled = false, justDictated = false } = {}) {
  const trimmed = String(text == null ? '' : text).trim();
  const runeCount = countUnicodeRunes(trimmed);
  if (!polishEnabled) {
    return { visible: false, enabled: false, runeCount, tooLong: false, reason: '' };
  }
  const minRunes = justDictated ? VOICE_POLISH_POST_DICTATE_MIN_RUNES : VOICE_POLISH_MIN_RUNES;
  if (runeCount < minRunes) {
    return { visible: false, enabled: false, runeCount, tooLong: false, reason: '' };
  }
  if (runeCount > VOICE_POLISH_MAX_RUNES) {
    return {
      visible: true,
      enabled: false,
      runeCount,
      tooLong: true,
      reason: '内容超出 ' + VOICE_POLISH_MAX_RUNES + ' 字上限（当前 ' + runeCount + ' 字），请精简后再整理'
    };
  }
  return { visible: true, enabled: true, runeCount, tooLong: false, reason: '' };
}

export function formatDictationTimer(elapsedSec, { maxSec = VOICE_STT_MAX_SEC, warnSec = VOICE_STT_WARN_SEC, hasMaxCap = true } = {}) {
  const sec = Math.max(0, Math.floor(Number(elapsedSec || 0)));
  const remainingSec = hasMaxCap ? Math.max(0, maxSec - sec) : -1;
  const isAmberWarn = hasMaxCap && sec >= warnSec;
  if (isAmberWarn) {
    return {
      label: '剩余 ' + remainingSec + 's',
      isAmberWarn: true,
      remainingSec
    };
  }
  const mm = String(Math.floor(sec / 60)).padStart(2, '0');
  const ss = String(sec % 60).padStart(2, '0');
  return {
    label: mm + ':' + ss,
    isAmberWarn: false,
    remainingSec
  };
}

export function validateAudioBlobForStt(blob, maxBytes = VOICE_STT_MAX_BYTES) {
  if (!blob || typeof blob.size !== 'number' || blob.size <= 0) {
    return { ok: false, code: 'empty_audio', message: '未检测到有效录音内容，请重试' };
  }
  if (blob.size > maxBytes) {
    const mb = (maxBytes / (1024 * 1024)).toFixed(0);
    return { ok: false, code: 'audio_too_large', message: '录音文件超过 ' + mb + ' MB 上限，请分段听写' };
  }
  return { ok: true, code: '', message: '' };
}

export function insertTextAtCursor(currentText, selStart, selEnd, insertedText) {
  const base = String(currentText == null ? '' : currentText);
  const add = String(insertedText == null ? '' : insertedText);
  const len = base.length;
  const start = Number.isFinite(selStart) ? Math.max(0, Math.min(len, Math.trunc(selStart))) : len;
  const end = Number.isFinite(selEnd) ? Math.max(start, Math.min(len, Math.trunc(selEnd))) : start;
  const nextText = base.slice(0, start) + add + base.slice(end);
  return {
    text: nextText,
    cursorPos: start + add.length
  };
}

export function mapVoiceApiError(err, kind = 'polish') {
  const status = err && typeof err.status === 'number' ? err.status : 0;
  const data = (err && err.data && typeof err.data === 'object') ? err.data : {};
  const code = String((err && err.code) || data.code || '').trim().toLowerCase();
  const isAbort = Boolean(err && (err.name === 'AbortError' || code === 'timeout'));
  const retryAfterSec = Math.max(0, Math.ceil(Number(data.retry_after_sec || 0)));

  if (code === 'forbidden_command' || status === 422) {
    return {
      code: code || 'forbidden_command',
      message: '整理结果包含受限重置命令，已自动拦截，原内容未改动',
      hidePolish: false,
      retryAfterSec: 0,
      canRetry: false
    };
  }
  if (code === 'rate_limited' || status === 429) {
    const waitHint = retryAfterSec > 0 ? ('请 ' + retryAfterSec + ' 秒后重试') : '请稍后重试';
    return {
      code: 'rate_limited',
      message: (kind === 'stt' ? '听写请求过于频繁，' : '操作过于频繁，') + waitHint,
      hidePolish: false,
      retryAfterSec: retryAfterSec || 10,
      canRetry: true
    };
  }
  if (code === 'voice_llm_unavailable' || (status === 503 && kind === 'polish')) {
    return {
      code: 'voice_llm_unavailable',
      message: '电脑端暂未配置需求整理模型，已保留原内容',
      hidePolish: true,
      retryAfterSec: 0,
      canRetry: false
    };
  }
  if (status === 504 || code === 'upstream_timeout' || isAbort) {
    return {
      code: 'upstream_timeout',
      message: kind === 'stt'
        ? '云端转写超时，请重试或改用键盘输入'
        : '需求整理超时，已保留原内容，请重试',
      hidePolish: false,
      retryAfterSec: 0,
      canRetry: true
    };
  }
  if (code === 'invalid_audio_format') {
    return {
      code: 'invalid_audio_format',
      message: '录音格式不被服务端支持，请检查麦克风或更换浏览器',
      hidePolish: false,
      retryAfterSec: 0,
      canRetry: false
    };
  }
  if (code === 'input_too_long') {
    return {
      code: 'input_too_long',
      message: '内容超出 2000 字上限，请精简后再整理',
      hidePolish: false,
      retryAfterSec: 0,
      canRetry: false
    };
  }
  if (code === 'no_undo_snapshot' || (status === 404 && kind === 'undo')) {
    return {
      code: 'no_undo_snapshot',
      message: '没有可撤销的近期草稿快照',
      hidePolish: false,
      retryAfterSec: 0,
      canRetry: false
    };
  }
  const fallbackMsg = (err && err.message) ? String(err.message) : (kind === 'stt' ? '语音转写失败' : '需求整理失败');
  return {
    code: code || ('http_' + status),
    message: fallbackMsg,
    hidePolish: false,
    retryAfterSec: 0,
    canRetry: true
  };
}

// Single-step draft undo manager (local polish replace + remote SSE draft_updated.undo_available).
export function createVoiceUndoManager({ ttlMs = VOICE_UNDO_TTL_MS } = {}) {
  const bySession = new Map(); // sessionKey -> { localPrev, source, label, expiresAt, serverAvailable }
  const pruneIfExpired = (key, nowMs) => {
    const ent = bySession.get(key);
    if (!ent) return null;
    if (ent.expiresAt > 0 && nowMs > ent.expiresAt) {
      bySession.delete(key);
      return null;
    }
    return ent;
  };
  return {
    recordLocal(sessionKey, previousText, { label = '已替换为整理后的需求', nowMs = Date.now() } = {}) {
      if (!sessionKey) return;
      bySession.set(sessionKey, {
        localPrev: String(previousText == null ? '' : previousText),
        hasLocal: true,
        serverAvailable: false,
        source: 'local',
        label,
        expiresAt: nowMs + ttlMs
      });
    },
    markServerUndo(sessionKey, available, { label = '语音助手已更新草稿', nowMs = Date.now() } = {}) {
      if (!sessionKey) return;
      if (!available) {
        const cur = bySession.get(sessionKey);
        if (cur) {
          cur.serverAvailable = false;
          if (!cur.hasLocal) bySession.delete(sessionKey);
        }
        return;
      }
      const cur = pruneIfExpired(sessionKey, nowMs);
      bySession.set(sessionKey, {
        localPrev: cur && cur.hasLocal ? cur.localPrev : '',
        hasLocal: Boolean(cur && cur.hasLocal),
        serverAvailable: true,
        source: 'server',
        label,
        expiresAt: nowMs + ttlMs
      });
    },
    getState(sessionKey, nowMs = Date.now()) {
      const ent = pruneIfExpired(sessionKey, nowMs);
      if (!ent || (!ent.hasLocal && !ent.serverAvailable)) return null;
      return { ...ent };
    },
    consumeLocal(sessionKey, nowMs = Date.now()) {
      const ent = pruneIfExpired(sessionKey, nowMs);
      if (!ent || !ent.hasLocal) return null;
      const prev = ent.localPrev;
      ent.hasLocal = false;
      ent.localPrev = '';
      if (!ent.serverAvailable) bySession.delete(sessionKey);
      return prev;
    },
    clearServer(sessionKey) {
      const ent = bySession.get(sessionKey);
      if (!ent) return;
      ent.serverAvailable = false;
      if (!ent.hasLocal) bySession.delete(sessionKey);
    },
    clear(sessionKey) {
      if (sessionKey) bySession.delete(sessionKey);
      else bySession.clear();
    }
  };
}

export function renderVoiceDictationBarHtml(state) {
  if (!state || state.phase === 'idle') return '';
  if (state.phase === 'perm_denied') {
    return '<div class="voice-dict-inner is-warn">'
      + '<span class="voice-dict-icon" aria-hidden="true">' + VOICE_SVG_MIC_OFF + '</span>'
      + '<span class="voice-dict-msg">需要麦克风权限以使用语音听写，请在浏览器地址栏允许麦克风访问</span>'
      + '<div class="voice-dict-actions">'
      + '<button type="button" class="voice-dict-btn" data-voice-act="retry-dictate">重试</button>'
      + '<button type="button" class="voice-dict-btn" data-voice-act="cancel-dictate">关闭</button>'
      + '</div></div>';
  }
  if (state.phase === 'error') {
    return '<div class="voice-dict-inner is-warn">'
      + '<span class="voice-dict-icon" aria-hidden="true">' + VOICE_SVG_WARN + '</span>'
      + '<span class="voice-dict-msg">' + escapeVoiceHtml(state.error || '语音听写失败') + '</span>'
      + '<div class="voice-dict-actions">'
      + (state.canRetry ? '<button type="button" class="voice-dict-btn primary" data-voice-act="retry-dictate">重试</button>' : '')
      + '<button type="button" class="voice-dict-btn" data-voice-act="open-doctor">诊断修复</button>'
      + '<button type="button" class="voice-dict-btn" data-voice-act="cancel-dictate">关闭</button>'
      + '</div></div>';
  }
  if (state.phase === 'transcribing') {
    return '<div class="voice-dict-inner is-transcribing">'
      + '<span class="voice-dict-icon" aria-hidden="true">' + VOICE_SVG_SPIN + '</span>'
      + '<span class="voice-dict-msg">正在转写语音内容…</span>'
      + '<div class="voice-dict-actions">'
      + '<button type="button" class="voice-dict-btn" data-voice-act="cancel-dictate">取消</button>'
      + '</div></div>';
  }
  // phase === 'recording'
  const isMedia = state.mode === 'media_recorder';
  const timer = formatDictationTimer(state.elapsedSec || 0, {
    maxSec: VOICE_STT_MAX_SEC,
    warnSec: VOICE_STT_WARN_SEC,
    hasMaxCap: isMedia
  });
  const sourceLabel = isMedia ? '云端转写' : '实时听写';
  const preview = String(state.interimText || '').trim();
  const isCancelPreview = Boolean(state.cancelPreview);
  return '<div class="voice-dict-inner is-recording'
    + (isCancelPreview ? ' is-cancel-preview' : (timer.isAmberWarn ? ' is-amber-warn' : '')) + '">'
    + '<span class="voice-rec-dot" aria-hidden="true"></span>'
    + '<span class="voice-rec-timer tabular">' + escapeVoiceHtml(timer.label) + '</span>'
    + '<span class="voice-rec-wave" aria-hidden="true"><i></i><i></i><i></i><i></i></span>'
    + '<span class="voice-rec-badge">' + escapeVoiceHtml(isCancelPreview ? '准备取消' : sourceLabel) + '</span>'
    + '<span class="voice-rec-preview" title="' + escapeVoiceHtml(preview) + '">'
    + escapeVoiceHtml(isCancelPreview
      ? '松开手指取消本次语音并恢复草稿'
      : (preview || (state.isPtt ? '按住说话，松手结束 · 上滑取消' : '正在聆听，请直接口述…')))
    + '</span>'
    + '<div class="voice-dict-actions">'
    + '<button type="button" class="voice-dict-btn" data-voice-act="cancel-dictate" title="丢弃本次录音 (Esc)">取消</button>'
    + '<button type="button" class="voice-dict-btn primary" data-voice-act="stop-dictate">完成</button>'
    + '</div></div>';
}

export function renderVoicePolishPreviewHtml(state) {
  if (!state || !state.open) return '';
  const style = state.style === 'concise' ? 'concise' : 'structured';
  const loading = Boolean(state.loading);
  const longWait = Boolean(state.longWait);
  const errMsg = String(state.error || '').trim();
  const terms = Array.isArray(state.correctedTerms)
    ? state.correctedTerms.map(t => String(t || '').trim()).filter(Boolean)
    : [];
  const showRaw = Boolean(state.showRaw);

  let html = '<div class="voice-polish-card">'
    + '<div class="voice-polish-head">'
    + '<span class="voice-polish-title">' + VOICE_SVG_POLISH + '<span>'
    + (loading ? '正在整理需求…' : (errMsg ? '整理未完成' : '需求已整理'))
    + '</span></span>'
    + '<div class="voice-polish-styles" role="group" aria-label="整理风格">'
    + '<button type="button" class="voice-style-btn' + (style === 'structured' ? ' active' : '') + '" data-polish-style="structured"' + (loading ? ' disabled' : '') + '>结构化</button>'
    + '<button type="button" class="voice-style-btn' + (style === 'concise' ? ' active' : '') + '" data-polish-style="concise"' + (loading ? ' disabled' : '') + '>精简</button>'
    + '</div>'
    + '<button type="button" class="voice-polish-raw-toggle" data-polish-act="toggle-raw" aria-expanded="' + (showRaw ? 'true' : 'false') + '">'
    + (showRaw ? '收起原文 ▴' : '查看原文 ▾')
    + '</button>'
    + '<button type="button" class="voice-polish-close" data-polish-act="keep" title="取消并保留原文 (Esc)" aria-label="取消并保留原文">×</button>'
    + '</div>';

  if (terms.length > 0 && !loading && !errMsg) {
    html += '<div class="voice-polish-terms" title="' + escapeVoiceHtml('已校准术语：' + terms.join('、')) + '">'
      + '已校准术语：' + terms.map(t => '<code>' + escapeVoiceHtml(t) + '</code>').join(' ')
      + '</div>';
  }

  if (showRaw && state.rawText) {
    html += '<div class="voice-polish-raw-box">'
      + '<div class="voice-polish-raw-label">整理前原文</div>'
      + '<div class="voice-polish-raw-text">' + escapeVoiceHtml(state.rawText) + '</div>'
      + '</div>';
  }

  if (loading) {
    html += '<div class="voice-polish-loading">'
      + VOICE_SVG_SPIN + '<span>' + escapeVoiceHtml(getVoicePolishLoadingHint(style, longWait)) + '</span>'
      + '<button type="button" class="voice-polish-btn secondary" data-polish-act="cancel-loading">取消</button>'
      + '</div>';
  } else if (errMsg) {
    html += '<div class="voice-polish-err" role="alert">'
      + '<span class="voice-polish-err-text">' + VOICE_SVG_WARN + '<span>' + escapeVoiceHtml(errMsg) + '</span></span>'
      + '<div class="voice-polish-err-acts">'
      + (state.canRetry ? '<button type="button" class="voice-polish-btn primary" data-polish-act="retry">重试</button>' : '')
      + '<button type="button" class="voice-polish-btn secondary" data-polish-act="keep">关闭</button>'
      + '</div></div>';
  } else {
    html += '<div class="voice-polish-body">' + escapeVoiceHtml(state.polishedText || '') + '</div>'
      + '<div class="voice-polish-foot">'
      + '<button type="button" class="voice-polish-btn secondary" data-polish-act="keep" title="取消并保留原文" aria-label="取消并保留原文">取消</button>'
      + '<button type="button" class="voice-polish-btn primary" data-polish-act="replace" title="采用整理结果替换输入框" aria-label="采用整理结果替换输入框">确定</button>'
      + '</div>';
  }

  html += '</div>';
  return html;
}

export function renderVoiceUndoBarHtml(undoState) {
  if (!undoState) return '';
  return '<div class="voice-undo-inner">'
    + '<span class="voice-undo-msg">' + VOICE_SVG_UNDO + '<span>' + escapeVoiceHtml(undoState.label || '已更新草稿') + '</span></span>'
    + '<div class="voice-undo-acts">'
    + '<button type="button" class="voice-undo-btn" data-voice-undo="undo"' + (undoState.busy ? ' disabled' : '') + '>'
    + (undoState.busy ? '撤销中…' : '撤销')
    + '</button>'
    + '<button type="button" class="voice-undo-dismiss" data-voice-undo="dismiss" title="关闭撤销条" aria-label="关闭撤销条">×</button>'
    + '</div></div>';
}

// Browser audio & Web Speech controller with strict track cleanup and 60s / 5MiB guards.
export class WebVoiceDictationController {
  constructor({
    win = typeof window !== 'undefined' ? window : null,
    transcribeFn = null,
    getFocusPid = () => 0,
    onStateChange = null,
    onCommitText = null
  } = {}) {
    this.win = win;
    this.transcribeFn = transcribeFn;
    this.getFocusPid = getFocusPid;
    this.onStateChange = onStateChange;
    this.onCommitText = onCommitText;

    this.state = {
      phase: 'idle', // idle | recording | transcribing | perm_denied | error
      mode: 'none', // webspeech | media_recorder
      elapsedSec: 0,
      interimText: '',
      isPtt: false,
      cancelPreview: false,
      error: '',
      canRetry: false
    };

    this._gen = 0;
    this._tickTimer = null;
    this._recognition = null;
    this._mediaRecorder = null;
    this._mediaStream = null;
    this._chunks = [];
    this._accumBytes = 0;
    this._abortCtrl = null;
    this._webSpeechCommitted = '';
    this._lastMode = 'none';
    this._lastCanFallbackMedia = false;
  }

  isActive() {
    return this.state.phase === 'recording' || this.state.phase === 'transcribing';
  }

  setCancelPreview(flag) {
    const next = Boolean(flag);
    if (this.state.cancelPreview === next) return;
    this._emit({ cancelPreview: next });
  }

  _emit(patch) {
    this.state = { ...this.state, ...patch };
    if (typeof this.onStateChange === 'function') {
      this.onStateChange({ ...this.state });
    }
  }

  _stopTimer() {
    if (this._tickTimer) {
      clearInterval(this._tickTimer);
      this._tickTimer = null;
    }
  }

  _releaseMediaResources() {
    if (this._mediaRecorder) {
      const mr = this._mediaRecorder;
      this._mediaRecorder = null;
      mr.ondataavailable = null;
      mr.onstop = null;
      mr.onerror = null;
      try {
        if (mr.state !== 'inactive') mr.stop();
      } catch {}
    }
    if (this._mediaStream) {
      const st = this._mediaStream;
      this._mediaStream = null;
      try {
        st.getTracks().forEach(t => { try { t.stop(); } catch {} });
      } catch {}
    }
    this._chunks = [];
    this._accumBytes = 0;
  }

  _releaseSpeechRecognition() {
    if (this._recognition) {
      const rec = this._recognition;
      this._recognition = null;
      rec.onresult = null;
      rec.onerror = null;
      rec.onend = null;
      try { rec.abort(); } catch {}
    }
  }

  _abortUpload() {
    if (this._abortCtrl) {
      try { this._abortCtrl.abort(); } catch {}
      this._abortCtrl = null;
    }
  }

  cancel() {
    this._gen++;
    this._stopTimer();
    this._releaseSpeechRecognition();
    this._releaseMediaResources();
    this._abortUpload();
    this._emit({
      phase: 'idle',
      elapsedSec: 0,
      interimText: '',
      isPtt: false,
      cancelPreview: false,
      error: '',
      canRetry: false
    });
  }

  stop() {
    if (this.state.phase !== 'recording') return;
    if (this.state.mode === 'webspeech' && this._recognition) {
      try { this._recognition.stop(); } catch { this.cancel(); }
      return;
    }
    if (this.state.mode === 'media_recorder' && this._mediaRecorder) {
      this._stopTimer();
      try {
        if (this._mediaRecorder.state !== 'inactive') {
          this._mediaRecorder.stop();
        } else {
          this.cancel();
        }
      } catch {
        this.cancel();
      }
    }
  }

  async start({ mode = 'webspeech', isPtt = false, canFallbackMedia = false } = {}) {
    this.cancel();
    const gen = ++this._gen;
    this._lastMode = mode;
    this._lastCanFallbackMedia = canFallbackMedia;
    if (mode === 'webspeech') {
      this._startWebSpeech(gen, isPtt, canFallbackMedia);
    } else if (mode === 'media_recorder') {
      await this._startMediaRecorder(gen, isPtt);
    }
  }

  async retryLast() {
    if (this._lastMode && this._lastMode !== 'none') {
      await this.start({
        mode: this._lastMode,
        isPtt: false,
        canFallbackMedia: this._lastCanFallbackMedia
      });
    }
  }

  _startWebSpeech(gen, isPtt, canFallbackMedia) {
    const win = this.win;
    const Ctor = win && (win.SpeechRecognition || win.webkitSpeechRecognition);
    if (typeof Ctor !== 'function') {
      if (canFallbackMedia) {
        this._startMediaRecorder(gen, isPtt);
        return;
      }
      this._emit({ phase: 'error', error: '当前浏览器不支持原生听写', canRetry: false });
      return;
    }
    const rec = new Ctor();
    rec.lang = 'zh-CN';
    rec.continuous = true;
    rec.interimResults = true;
    rec.maxAlternatives = 1;
    this._recognition = rec;
    this._webSpeechCommitted = '';

    const startedAt = Date.now();
    this._emit({ phase: 'recording', mode: 'webspeech', elapsedSec: 0, interimText: '', isPtt, error: '', canRetry: false });
    this._tickTimer = setInterval(() => {
      if (gen !== this._gen) return;
      const elapsed = Math.floor((Date.now() - startedAt) / 1000);
      this._emit({ elapsedSec: elapsed });
    }, 500);

    rec.onresult = ev => {
      if (gen !== this._gen) return;
      let finalChunk = '';
      let interim = '';
      for (let i = ev.resultIndex || 0; i < ev.results.length; i++) {
        const res = ev.results[i];
        const transcript = (res && res[0] && res[0].transcript) ? String(res[0].transcript) : '';
        if (res && res.isFinal) finalChunk += transcript;
        else interim += transcript;
      }
      if (finalChunk) {
        this._webSpeechCommitted += finalChunk;
        if (typeof this.onCommitText === 'function') {
          this.onCommitText(finalChunk, { mode: 'webspeech', isFinalChunk: true });
        }
      }
      this._emit({ interimText: interim || finalChunk });
    };

    rec.onerror = ev => {
      if (gen !== this._gen) return;
      const code = String((ev && ev.error) || '').toLowerCase();
      this._stopTimer();
      this._releaseSpeechRecognition();
      if (code === 'not-allowed' || code === 'service-not-allowed') {
        if (code === 'service-not-allowed' && canFallbackMedia) {
          this._startMediaRecorder(gen, isPtt);
          return;
        }
        this._emit({ phase: 'perm_denied', error: '麦克风权限被拒绝', canRetry: true });
        return;
      }
      if (code === 'aborted') {
        this._emit({ phase: 'idle', elapsedSec: 0, interimText: '', error: '' });
        return;
      }
      if (code === 'network' && canFallbackMedia) {
        this._startMediaRecorder(gen, isPtt);
        return;
      }
      const msg = code === 'no-speech'
        ? '未检测到语音输入，请靠近麦克风重试'
        : (code === 'audio-capture' ? '未检测到可用麦克风设备' : '语音识别已中断，请重试');
      this._emit({ phase: 'error', error: msg, canRetry: true });
    };

    rec.onend = () => {
      if (gen !== this._gen) return;
      this._stopTimer();
      this._recognition = null;
      if (this.state.phase === 'recording') {
        this._emit({ phase: 'idle', elapsedSec: 0, interimText: '', isPtt: false, error: '' });
      }
    };

    try {
      rec.start();
    } catch {
      this._stopTimer();
      this._releaseSpeechRecognition();
      if (canFallbackMedia) {
        this._startMediaRecorder(gen, isPtt);
      } else {
        this._emit({ phase: 'error', error: '启动语音听写失败，请重试', canRetry: true });
      }
    }
  }

  async _startMediaRecorder(gen, isPtt) {
    const win = this.win;
    const caps = detectBrowserVoiceCapabilities(win);
    if (!caps.hasMediaRecorder) {
      this._emit({ phase: 'error', error: '当前浏览器不支持录音采集', canRetry: false });
      return;
    }
    let stream = null;
    try {
      stream = await win.navigator.mediaDevices.getUserMedia({ audio: true });
    } catch (err) {
      if (gen !== this._gen) return;
      const name = String((err && err.name) || '');
      if (name === 'NotAllowedError' || name === 'PermissionDeniedError') {
        this._emit({ phase: 'perm_denied', error: '麦克风权限被拒绝', canRetry: true });
      } else if (name === 'NotFoundError' || name === 'DevicesNotFoundError') {
        this._emit({ phase: 'error', error: '未检测到可用麦克风设备', canRetry: true });
      } else {
        this._emit({ phase: 'error', error: '无法打开麦克风，请检查设备连接后重试', canRetry: true });
      }
      return;
    }
    if (gen !== this._gen) {
      try { stream.getTracks().forEach(t => t.stop()); } catch {}
      return;
    }
    this._mediaStream = stream;
    this._chunks = [];
    this._accumBytes = 0;

    let mr = null;
    try {
      mr = caps.preferredMime
        ? new win.MediaRecorder(stream, { mimeType: caps.preferredMime })
        : new win.MediaRecorder(stream);
    } catch {
      mr = new win.MediaRecorder(stream);
    }
    this._mediaRecorder = mr;

    const startedAt = Date.now();
    this._emit({
      phase: 'recording',
      mode: 'media_recorder',
      elapsedSec: 0,
      interimText: '',
      isPtt,
      error: '',
      canRetry: false
    });

    this._tickTimer = setInterval(() => {
      if (gen !== this._gen) return;
      const elapsed = Math.floor((Date.now() - startedAt) / 1000);
      this._emit({ elapsedSec: elapsed });
      if (elapsed >= VOICE_STT_MAX_SEC) {
        this.stop();
      }
    }, 500);

    mr.ondataavailable = ev => {
      if (gen !== this._gen) return;
      if (ev && ev.data && ev.data.size > 0) {
        this._chunks.push(ev.data);
        this._accumBytes += ev.data.size;
        // Proactively stop recording before crossing the strict 5 MiB server limit.
        if (this._accumBytes >= VOICE_STT_MAX_BYTES - 128 * 1024) {
          this.stop();
        }
      }
    };

    mr.onerror = () => {
      if (gen !== this._gen) return;
      this._stopTimer();
      this._releaseMediaResources();
      this._emit({ phase: 'error', error: '录音过程中断，请重试', canRetry: true });
    };

    mr.onstop = async () => {
      if (gen !== this._gen) return;
      this._stopTimer();
      const chunks = this._chunks.slice();
      const mimeType = (mr && mr.mimeType) || caps.preferredMime || 'audio/webm';
      this._releaseMediaResources();

      const blob = new Blob(chunks, { type: mimeType });
      const check = validateAudioBlobForStt(blob);
      if (!check.ok) {
        this._emit({ phase: 'error', error: check.message, canRetry: true });
        return;
      }
      if (typeof this.transcribeFn !== 'function') {
        this._emit({ phase: 'error', error: '未配置云端语音转写服务', canRetry: false });
        return;
      }

      this._emit({ phase: 'transcribing', interimText: '', error: '' });
      const ac = new AbortController();
      this._abortCtrl = ac;
      const timer = setTimeout(() => { try { ac.abort(); } catch {} }, VOICE_STT_TIMEOUT_MS);
      const ext = mimeType.includes('ogg') ? 'ogg' : (mimeType.includes('mp4') ? 'm4a' : 'webm');

      try {
        const resp = await this.transcribeFn({
          blob,
          filename: 'dictation.' + ext,
          language: 'zh',
          focusWtPid: Number(this.getFocusPid ? this.getFocusPid() : 0) || 0,
          signal: ac.signal
        });
        clearTimeout(timer);
        if (gen !== this._gen) return;
        this._abortCtrl = null;
        const text = String((resp && resp.text) || '').trim();
        this._emit({ phase: 'idle', elapsedSec: 0, interimText: '', isPtt: false, error: '' });
        if (text && typeof this.onCommitText === 'function') {
          this.onCommitText(text, { mode: 'media_recorder', isFinalChunk: true, completed: true });
        } else if (!text) {
          this._emit({ phase: 'error', error: '未识别出有效文字，请靠近麦克风重试', canRetry: true });
        }
      } catch (err) {
        clearTimeout(timer);
        if (gen !== this._gen) return;
        this._abortCtrl = null;
        const mapped = mapVoiceApiError(err, 'stt');
        this._emit({ phase: 'error', error: mapped.message, canRetry: mapped.canRetry });
      }
    };

    try {
      mr.start(250);
    } catch {
      this._stopTimer();
      this._releaseMediaResources();
      this._emit({ phase: 'error', error: '启动录音失败，请检查麦克风权限', canRetry: true });
    }
  }
}
