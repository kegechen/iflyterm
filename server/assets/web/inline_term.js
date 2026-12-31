// Dockable inline xterm.js terminal pane for Desktop Split-View (M2).
// Safety & desktop-protection invariants:
// 1. Mounts directly in DOM (no iframe; preserves X-Frame-Options: DENY & CSP frame-ancestors 'none').
// 2. Strips auto-generated terminal query replies via termAutoReplyRe before forwarding to PTY.
// 3. Never sends PTY resize before receiving server 'info' frame; defaults to host-locked width.
// 4. Always sends 'restore_size' on hide/tab-switch/session-switch/fullscreen/pagehide.
// 5. Uses DOM renderer (no WebGL context exhaustion across repeated open/close cycles).
// 6. Polls /api/agy/auth/pending?pid= while open to cover pure-terminal AskPass prompts.

import { authPending } from './api.js';

const TERM_AUTO_REPLY_RE = /\x1b\[\??[0-9;]*\$y|\x1b\[[?>=][0-9;]*c|\x1b\[\??[0-9]+;[0-9]+R|\x1b\[\?[0-9]+u|\x1bP[^\x1b]*\x1b\\|\x1b\](?:4;\d+|1[0-9]);rgb:[^\x07\x1b]*(?:\x07|\x1b\\)/g;
const ENC = new TextEncoder();
const LS_INLINE_TERM_FONT = 'ifly_inline_term_font_size_v1';
const RECONNECT_BACKOFF_MS = [1000, 2000, 4000, 8000, 15000];

function readInlineFontSize() {
  try {
    const v = Number(localStorage.getItem(LS_INLINE_TERM_FONT));
    if (Number.isFinite(v) && v >= 9 && v <= 22) return Math.round(v);
  } catch {}
  return 13;
}

const TERM_THEME = {
  background: '#0c0c0c',
  foreground: '#e6edf3',
  cursor: '#e6edf3',
  selectionBackground: 'rgba(56, 189, 248, 0.35)',
  black: '#0c0c0c',
  red: '#e74856',
  green: '#16c60c',
  yellow: '#f9f1a5',
  blue: '#3b78ff',
  magenta: '#b4009e',
  cyan: '#61d6d6',
  white: '#cccccc',
  brightBlack: '#767676',
  brightRed: '#f14c4c',
  brightGreen: '#23d18b',
  brightYellow: '#f5f543',
  brightBlue: '#58a6ff',
  brightMagenta: '#d670d6',
  brightCyan: '#29b8db',
  brightWhite: '#f2f2f2'
};

let xtermLoaderPromise = null;
function ensureXtermCss() {
  if (document.querySelector('link[data-xterm-css]')) return;
  const lnk = document.createElement('link');
  lnk.rel = 'stylesheet';
  lnk.href = '/assets/xterm/xterm.css';
  lnk.setAttribute('data-xterm-css', '1');
  lnk.onerror = () => {
    try { lnk.remove(); } catch {}
  };
  document.head.appendChild(lnk);
}

function loadScriptOnce(src, checkReady, attempt) {
  if (checkReady()) return Promise.resolve();
  return new Promise((res, rej) => {
    const s = document.createElement('script');
    const url = attempt > 0
      ? (src + (src.includes('?') ? '&' : '?') + '_r=' + Date.now() + '_' + attempt)
      : src;
    let settled = false;
    const finish = (ok, err) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      s.onload = null;
      s.onerror = null;
      if (!ok) {
        try { s.remove(); } catch {}
        rej(err);
        return;
      }
      if (!checkReady()) {
        try { s.remove(); } catch {}
        rej(new Error('加载 ' + src + ' 后初始化异常'));
        return;
      }
      res();
    };
    const timer = setTimeout(() => {
      finish(false, new Error('加载 ' + src + ' 超时'));
    }, 12000);
    s.async = true;
    s.onload = () => finish(true);
    s.onerror = () => finish(false, new Error('加载 ' + src + ' 失败'));
    s.src = url;
    document.head.appendChild(s);
  });
}

async function loadScriptWithRetry(src, checkReady, delaysMs = [350, 900]) {
  let lastErr = null;
  for (let attempt = 0; attempt <= delaysMs.length; attempt++) {
    try {
      await loadScriptOnce(src, checkReady, attempt);
      return;
    } catch (err) {
      lastErr = err;
      if (attempt < delaysMs.length) {
        await new Promise(r => setTimeout(r, delaysMs[attempt]));
      }
    }
  }
  throw lastErr || new Error('加载 ' + src + ' 失败');
}

function ensureXtermLoaded() {
  ensureXtermCss();
  const hasTerm = () => typeof window.Terminal === 'function';
  const hasFit = () => !!window.FitAddon && typeof window.FitAddon.FitAddon === 'function';
  if (hasTerm() && hasFit()) {
    return Promise.resolve();
  }
  if (xtermLoaderPromise) return xtermLoaderPromise;
  xtermLoaderPromise = (async () => {
    await loadScriptWithRetry('/assets/xterm/xterm.js', hasTerm);
    await loadScriptWithRetry('/assets/xterm/addon-fit.js', hasFit);
  })().finally(() => {
    xtermLoaderPromise = null;
  });
  return xtermLoaderPromise;
}

export class InlineTerminalController {
  constructor({ mountEl, statusEl, fitBtn, roBtn, onAuthPrompt }) {
    this.mountEl = mountEl;
    this.statusEl = statusEl;
    this.fitBtn = fitBtn;
    this.roBtn = roBtn;
    this.onAuthPrompt = onAuthPrompt;

    this.pid = 0;
    this.term = null;
    this.fitAddon = null;
    this.ws = null;
    this.resizeObs = null;
    this.reconnectTimer = null;
    this.authPollTimer = null;
    this.ptyResizeTimer = null;
    this.gen = 0;

    this.readOnly = false;
    this.infoReceived = false;
    this.hostHeadless = false;
    this.hostCols = 0;
    this.hostRows = 0;
    this.fitLocalWidth = false; // always default host-locked for desktop safety
    this.userFitPref = null;
    this.lastCols = 0;
    this.lastRows = 0;
    this.lastSeq = 0;
    this.reconnectAttempt = 0;
    this.sessionGone = false;
    this.fontSize = readInlineFontSize();

    this._onPageHide = () => this.releaseSizeOnly();
    this._onVisibilityChange = () => {
      if (document.hidden || this.sessionGone || !this.pid || !this.term) return;
      if (!this.ws || this.ws.readyState === WebSocket.CLOSED) {
        this._connectWs(this.gen, true);
      }
    };
    window.addEventListener('pagehide', this._onPageHide);
    document.addEventListener('visibilitychange', this._onVisibilityChange);
  }

  isOpen() {
    return this.pid > 0 && !!this.term;
  }

  isHostLocked() {
    if (this.hostHeadless) return false;
    return !this.fitLocalWidth;
  }

  setStatus(text, cls = '') {
    if (!this.statusEl) return;
    this.statusEl.textContent = text;
    this.statusEl.className = 'wb-term-status' + (cls ? ' ' + cls : '');
  }

  updateControlButtons() {
    if (this.roBtn) {
      this.roBtn.textContent = this.readOnly ? '只读中' : '交互中';
      this.roBtn.classList.toggle('active', this.readOnly);
    }
    if (this.fitBtn) {
      if (!this.infoReceived) {
        this.fitBtn.textContent = '电脑宽';
        this.fitBtn.disabled = true;
        this.fitBtn.classList.remove('active');
      } else if (this.hostHeadless) {
        this.fitBtn.textContent = '自适应';
        this.fitBtn.disabled = true;
        this.fitBtn.classList.remove('active');
      } else {
        const locked = this.isHostLocked();
        this.fitBtn.disabled = this.readOnly && locked;
        this.fitBtn.textContent = locked ? '电脑宽' : '适配本屏';
        this.fitBtn.classList.toggle('active', !locked);
      }
    }
  }

  toggleReadOnly() {
    this.readOnly = !this.readOnly;
    if (this.readOnly && !this.hostHeadless && this.fitLocalWidth) {
      this.fitLocalWidth = false;
      this.releaseSizeOnly();
      this.applyResize(false);
    }
    if (this.ws && this.ws.readyState === WebSocket.OPEN) {
      try { this.ws.send(JSON.stringify({ type: 'readonly', value: this.readOnly })); } catch {}
      this.setStatus(this.readOnly ? '● 只读中' : '● 已连接', this.readOnly ? 'warn' : 'ok');
    }
    this.updateControlButtons();
  }

  toggleFitMode() {
    if (!this.infoReceived || this.hostHeadless) return;
    const next = !this.fitLocalWidth;
    if (next && this.readOnly) {
      this.setStatus('只读中无法调整宽度', 'warn');
      return;
    }
    this.fitLocalWidth = next;
    this.userFitPref = next;
    if (!next) {
      this.lastCols = 0;
      this.lastRows = 0;
      this.releaseSizeOnly();
      this.setStatus(this.readOnly ? '● 只读中' : '● 锁定电脑宽', this.readOnly ? 'warn' : 'ok');
    } else {
      this.setStatus('● 已适配本屏', 'warn');
    }
    this.applyResize(next);
  }

  setFontSize(nextPx) {
    const clamped = Math.max(9, Math.min(22, Math.round(Number(nextPx) || this.fontSize)));
    if (clamped === this.fontSize) return this.fontSize;
    this.fontSize = clamped;
    try { localStorage.setItem(LS_INLINE_TERM_FONT, String(clamped)); } catch {}
    if (this.term) {
      this.term.options.fontSize = clamped;
      this.applyResize(false, 40);
    }
    return this.fontSize;
  }

  adjustFontSize(delta) {
    return this.setFontSize(this.fontSize + Number(delta || 0));
  }

  refit() {
    if (!this.term) return false;
    try { this.term.write('\x1b[?2026l\x1b[0m'); } catch {}
    this.applyResize(true, 0);
    try { this.term.refresh(0, Math.max(0, this.term.rows - 1)); } catch {}
    return true;
  }

  releaseSizeOnly() {
    if (this.ptyResizeTimer) {
      clearTimeout(this.ptyResizeTimer);
      this.ptyResizeTimer = null;
    }
    if (this.ws && this.ws.readyState === WebSocket.OPEN) {
      try { this.ws.send(JSON.stringify({ type: 'restore_size' })); } catch {}
    }
  }

  sendPtyResizeNow(force = false) {
    if (this.readOnly || this.isHostLocked() || !this.term || !this.infoReceived) return;
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) return;
    const cols = this.term.cols;
    const rows = this.term.rows;
    if ((force || cols !== this.lastCols || rows !== this.lastRows) && cols > 0 && rows > 0) {
      try {
        this.ws.send(JSON.stringify({
          type: 'resize',
          cols,
          rows,
          force: !this.hostHeadless
        }));
        this.lastCols = cols;
        this.lastRows = rows;
      } catch {}
    }
  }

  applyResize(forceSend = false, debounceMs = 0) {
    if (!this.term || !this.mountEl) return;
    const locked = this.isHostLocked();
    this.mountEl.classList.toggle('host-locked', locked);
    this.updateControlButtons();

    if (locked) {
      if (this.ptyResizeTimer) { clearTimeout(this.ptyResizeTimer); this.ptyResizeTimer = null; }
      if (this.hostCols > 0 && this.hostRows > 0 && (this.term.cols !== this.hostCols || this.term.rows !== this.hostRows)) {
        try { this.term.resize(this.hostCols, this.hostRows); } catch {}
      }
      return;
    }

    if (this.mountEl.clientWidth < 40 || this.mountEl.clientHeight < 30) return;
    try { this.fitAddon.fit(); } catch {}
    if (debounceMs > 0 && !forceSend) {
      if (this.ptyResizeTimer) clearTimeout(this.ptyResizeTimer);
      this.ptyResizeTimer = setTimeout(() => {
        this.ptyResizeTimer = null;
        this.sendPtyResizeNow(false);
      }, debounceMs);
    } else {
      this.sendPtyResizeNow(forceSend);
    }
  }

  async attach(pid) {
    pid = Number(pid || 0);
    if (pid <= 0) {
      this.detach();
      this.setStatus('当前会话未绑定活跃终端', 'warn');
      this.mountEl.innerHTML = '<div class="empty-hint" style="color:#94a3b8;padding:36px 16px">当前为历史对话，恢复对话后即可在此查看实时终端</div>';
      return;
    }
    if (this.pid === pid && this.term && this.ws && this.ws.readyState <= WebSocket.OPEN) {
      this.applyResize(false);
      return;
    }

    this.detach();
    const gen = ++this.gen;
    this.pid = pid;
    this.infoReceived = false;
    this.hostHeadless = false;
    this.hostCols = 0;
    this.hostRows = 0;
    this.fitLocalWidth = false;
    this.userFitPref = null;
    this.lastCols = 0;
    this.lastRows = 0;
    this.lastSeq = 0;
    this.reconnectAttempt = 0;
    this.sessionGone = false;
    this.setStatus('加载终端引擎...', 'warn');
    this.updateControlButtons();
    if (!this.term) {
      this.mountEl.innerHTML = '<div class="empty-hint" style="color:#94a3b8;padding:36px 16px">正在加载终端引擎...</div>';
    }

    try {
      await ensureXtermLoaded();
    } catch (e) {
      if (gen !== this.gen) return;
      this.setStatus('终端脚本加载失败', 'err');
      this.mountEl.innerHTML = '';
      const errWrap = document.createElement('div');
      errWrap.className = 'empty-hint';
      errWrap.style.display = 'flex';
      errWrap.style.flexDirection = 'column';
      errWrap.style.alignItems = 'center';
      errWrap.style.gap = '10px';
      const errMsg = document.createElement('div');
      errMsg.style.color = '#f87171';
      errMsg.textContent = e && e.message ? e.message : '终端脚本加载失败';
      const retryBtn = document.createElement('button');
      retryBtn.type = 'button';
      retryBtn.className = 'mini-btn';
      retryBtn.textContent = '重试加载';
      retryBtn.onclick = () => {
        if (gen !== this.gen) return;
        retryBtn.disabled = true;
        this.attach(pid);
      };
      errWrap.appendChild(errMsg);
      errWrap.appendChild(retryBtn);
      this.mountEl.appendChild(errWrap);
      return;
    }
    if (gen !== this.gen) return;

    this.mountEl.innerHTML = '';
    const term = new window.Terminal({
      fontFamily: "'Cascadia Mono', 'Cascadia Code', 'JetBrains Mono', Consolas, 'Microsoft YaHei', monospace",
      fontSize: this.fontSize,
      lineHeight: 1.15,
      cursorBlink: true,
      scrollback: 6000,
      scrollOnUserInput: true,
      theme: TERM_THEME
    });
    const fitAddon = new window.FitAddon.FitAddon();
    term.loadAddon(fitAddon);
    term.open(this.mountEl);
    this.term = term;
    this.fitAddon = fitAddon;

    term.onData(data => {
      if (gen !== this.gen || this.readOnly) return;
      const cleaned = data.indexOf('\x1b') >= 0 ? data.replace(TERM_AUTO_REPLY_RE, '') : data;
      if (!cleaned) return;
      if (this.ws && this.ws.readyState === WebSocket.OPEN) {
        try { this.ws.send(ENC.encode(cleaned)); } catch {}
      }
    });

    if (typeof ResizeObserver !== 'undefined') {
      this.resizeObs = new ResizeObserver(() => {
        if (gen === this.gen) this.applyResize(false, 80);
      });
      this.resizeObs.observe(this.mountEl);
    }

    this._connectWs(gen, false);
    this._startAuthPoll(gen, pid);
  }

  _startAuthPoll(gen, pid) {
    if (this.authPollTimer) clearInterval(this.authPollTimer);
    const poll = () => {
      if (gen !== this.gen || this.sessionGone || document.hidden) return;
      authPending(pid).then(resp => {
        if (gen !== this.gen || this.sessionGone) return;
        if (resp && resp.pending_auth_prompt && this.onAuthPrompt) {
          this.onAuthPrompt(resp.pending_auth_prompt);
        }
      }).catch(err => {
        if (gen !== this.gen) return;
        if (err && err.status === 404) {
          this._markSessionGone(gen);
        }
      });
    };
    poll();
    this.authPollTimer = setInterval(poll, 3000);
  }

  _markSessionGone(gen) {
    if (gen !== this.gen || this.sessionGone) return;
    this.sessionGone = true;
    if (this.reconnectTimer) { clearTimeout(this.reconnectTimer); this.reconnectTimer = null; }
    if (this.authPollTimer) { clearInterval(this.authPollTimer); this.authPollTimer = null; }
    this.setStatus('终端会话已结束', 'warn');
  }

  async _probeSessionStillAlive(gen, pid) {
    try {
      const res = await fetch('/api/sessions', { credentials: 'same-origin', cache: 'no-store' });
      if (gen !== this.gen) return true;
      if (res.status === 404) return false;
      if (!res.ok) return true;
      const list = await res.json().catch(() => null);
      if (!Array.isArray(list)) return true;
      return list.some(s => Number(s && s.pid) === Number(pid));
    } catch {
      return true;
    }
  }

  _connectWs(gen, isReconnect) {
    if (gen !== this.gen || !this.pid || this.sessionGone) return;
    if (this.reconnectTimer) { clearTimeout(this.reconnectTimer); this.reconnectTimer = null; }
    if (this.ws) {
      const old = this.ws;
      this.ws = null;
      try { old.onclose = null; old.close(); } catch {}
    }
    this.infoReceived = false;
    const useDeltaSeq = isReconnect && this.lastSeq > 0;
    if (!useDeltaSeq && this.term) {
      this.term.reset();
    }
    this.setStatus(isReconnect ? '重连中...' : '连接中...', 'warn');
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const snap = useDeltaSeq
      ? ('&last_seq=' + encodeURIComponent(String(this.lastSeq)))
      : ('&snap_kb=' + (isReconnect ? '512' : '1024'));
    const url = proto + '//' + location.host + '/ws?pid=' + encodeURIComponent(String(this.pid))
      + '&readonly=' + (this.readOnly ? '1' : '0') + snap;

    const sock = new WebSocket(url);
    sock.binaryType = 'arraybuffer';
    this.ws = sock;

    sock.onopen = () => {
      if (gen !== this.gen || this.ws !== sock) return;
      this.reconnectAttempt = 0;
      this.setStatus(this.readOnly ? '● 只读中' : '● 已连接', this.readOnly ? 'warn' : 'ok');
      this.updateControlButtons();
    };
    sock.onmessage = ev => {
      if (gen !== this.gen || this.ws !== sock) return;
      if (ev.data instanceof ArrayBuffer) {
        if (this.term) this.term.write(new Uint8Array(ev.data));
      } else if (typeof ev.data === 'string') {
        try {
          const msg = JSON.parse(ev.data);
          if (typeof msg.seq === 'number' && msg.seq > this.lastSeq) {
            this.lastSeq = msg.seq;
          }
          if (msg.type === 'info' && msg.data) {
            this.infoReceived = true;
            this.hostHeadless = !!msg.data.headless;
            if (msg.data.cols > 0) this.hostCols = msg.data.cols;
            if (msg.data.rows > 0) this.hostRows = msg.data.rows;
            const infoSeq = Number(msg.data.current_seq || msg.data.last_seq || msg.data.seq || 0);
            if (Number.isFinite(infoSeq) && infoSeq > this.lastSeq) this.lastSeq = infoSeq;
            this.fitLocalWidth = this.hostHeadless
              ? true
              : (this.userFitPref !== null ? this.userFitPref : false);
            this.applyResize(!this.isHostLocked());
          } else if (msg.type === 'resync') {
            const rSeq = Number(msg.seq || msg.last_seq || 0);
            if (Number.isFinite(rSeq) && rSeq > 0) this.lastSeq = rSeq;
            if (this.term) {
              this.term.reset();
              this.term.write('\x1b[?2026l\x1b[0m');
              if (typeof msg.data_b64 === 'string' && msg.data_b64) {
                try {
                  const bin = atob(msg.data_b64);
                  const bytes = new Uint8Array(bin.length);
                  for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
                  this.term.write(bytes);
                } catch {
                  if (typeof msg.data === 'string' && msg.data) this.term.write(msg.data);
                }
              } else if (typeof msg.data === 'string' && msg.data) {
                this.term.write(msg.data);
              }
            }
          } else if (msg.type === 'seq') {
            if (typeof msg.last_seq === 'number' && msg.last_seq > this.lastSeq) {
              this.lastSeq = msg.last_seq;
            }
          } else if (msg.type === 'size' && msg.cols > 0 && msg.rows > 0) {
            this.hostCols = msg.cols;
            this.hostRows = msg.rows;
            if (!this.hostHeadless && this.fitLocalWidth) {
              this.fitLocalWidth = false;
              this.lastCols = 0;
              this.lastRows = 0;
              this.setStatus(this.readOnly ? '● 只读中' : '● 已锁定电脑宽', this.readOnly ? 'warn' : 'ok');
            }
            if (this.isHostLocked()) this.applyResize(false);
          }
        } catch {}
      }
    };
    sock.onerror = () => {
      if (gen !== this.gen || this.ws !== sock) return;
      this.setStatus('连接异常', 'err');
    };
    sock.onclose = async ev => {
      if (gen !== this.gen || this.ws !== sock) return;
      this.ws = null;
      const code = ev && typeof ev.code === 'number' ? ev.code : 1006;
      if (code === 1000 || code === 4004 || code === 4404) {
        this._markSessionGone(gen);
        return;
      }
      const alive = await this._probeSessionStillAlive(gen, this.pid);
      if (gen !== this.gen) return;
      if (!alive) {
        this._markSessionGone(gen);
        return;
      }
      if (document.hidden) {
        this.setStatus('已暂停（切回标签自动重连）', 'warn');
        return;
      }
      const idx = Math.min(this.reconnectAttempt, RECONNECT_BACKOFF_MS.length - 1);
      const delay = RECONNECT_BACKOFF_MS[idx];
      this.reconnectAttempt++;
      this.setStatus('已断开，' + Math.round(delay / 1000) + 's 后重连...', 'warn');
      this.reconnectTimer = setTimeout(() => {
        this.reconnectTimer = null;
        if (gen === this.gen && !this.sessionGone && !document.hidden) {
          this._connectWs(gen, true);
        }
      }, delay);
    };
  }

  detach() {
    this.gen++;
    this.releaseSizeOnly();
    if (this.reconnectTimer) { clearTimeout(this.reconnectTimer); this.reconnectTimer = null; }
    if (this.authPollTimer) { clearInterval(this.authPollTimer); this.authPollTimer = null; }
    if (this.ptyResizeTimer) { clearTimeout(this.ptyResizeTimer); this.ptyResizeTimer = null; }
    if (this.resizeObs) { try { this.resizeObs.disconnect(); } catch {} this.resizeObs = null; }
    if (this.ws) {
      const old = this.ws;
      this.ws = null;
      try { old.onclose = null; old.onerror = null; old.onmessage = null; old.close(); } catch {}
    }
    if (this.term) {
      try { this.term.dispose(); } catch {}
      this.term = null;
    }
    this.fitAddon = null;
    this.pid = 0;
    this.infoReceived = false;
    this.updateControlButtons();
  }
}
